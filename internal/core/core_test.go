package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSetQuota(t *testing.T) {
	snap, reset := NewUsageSnapshot("p", "a"), time.Now()
	for left, want := range map[float64]float64{-5: 0, 30: 30, 120: 100} {
		snap.SetQuota("q", "5h", left, reset)
		if got := snap.Metrics["q"]; got != (Metric{Limit: 100, Used: 100 - want, Unit: "%", Window: "5h"}) {
			t.Errorf("%v%% left = %+v", left, got)
		}
	}
	snap.SetQuota("unknown reset", "5h", 1, time.Time{})
	if len(snap.Resets) != 1 || !snap.Resets["q"].Equal(reset) {
		t.Errorf("resets = %v", snap.Resets)
	}
}

func TestFirstNonEmpty(t *testing.T) {
	if got := FirstNonEmpty("", "  ", " keep ", "x"); got != "keep" {
		t.Errorf("got %q", got)
	}
	if got := FirstNonEmpty("", " "); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestWriteFileAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "state.json")
	for _, content := range []string{"old", "new"} {
		if err := WriteFileAtomic(path, []byte(content)); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(path, 0o644)
	}
	if err := WriteFileAtomic(path, []byte("last")); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	info, _ := os.Stat(path)
	entries, _ := os.ReadDir(filepath.Dir(path))
	if string(got) != "last" || info.Mode().Perm() != 0o600 || len(entries) != 1 {
		t.Errorf("content %q, mode %v, files %v", got, info.Mode(), entries)
	}
	if WriteFileAtomic(filepath.Join(path, "x"), nil) == nil || WriteFileAtomic(filepath.Dir(path), nil) == nil {
		t.Error("wrote below a file, or over a folder")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "..", ".*")); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
	if FileExists(filepath.Dir(path)) || !FileExists(path) || FileExists(path+"x") {
		t.Error("FileExists is wrong")
	}
}

func TestLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "lock")
	first, err := Lock(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := Lock(ctx, path); err != context.DeadlineExceeded {
		t.Fatalf("took a lock twice: %v", err)
	}
	time.AfterFunc(50*time.Millisecond, func() { first.Close() })
	second, err := Lock(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
}
