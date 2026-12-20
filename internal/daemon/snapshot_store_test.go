package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestSnapshotStore_RoundTripAndMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "snapshots.json")
	store := NewSnapshotStore(path)

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load missing file error: %v", err)
	}
	if len(loaded) != 0 {
		t.Fatalf("expected empty map for missing file, got %d", len(loaded))
	}

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	rem := 72.5
	input := map[string]core.UsageSnapshot{
		"codex-mohammed": {
			ProviderID: "codex",
			AccountID:  "codex-mohammed",
			Timestamp:  now,
			Status:     core.StatusOK,
			Metrics: map[string]core.Metric{
				"rate_limit_primary": {Remaining: &rem, Unit: "%", Window: "5h"},
			},
			Attributes: map[string]string{"plan_type": "plus"},
		},
	}

	if err := store.Save(input, now); err != nil {
		t.Fatalf("Save error: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat saved file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("mode = %#o, want 0600", perm)
	}

	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load saved file error: %v", err)
	}
	snap, ok := got["codex-mohammed"]
	if !ok {
		t.Fatalf("missing codex-mohammed in loaded snapshots: %+v", got)
	}
	if snap.Status != core.StatusOK {
		t.Errorf("status = %q, want ok", snap.Status)
	}
	if snap.Attributes["plan_type"] != "plus" {
		t.Errorf("plan_type = %q, want plus", snap.Attributes["plan_type"])
	}
	if m := snap.Metrics["rate_limit_primary"]; m.Remaining == nil || *m.Remaining != 72.5 {
		t.Errorf("metric = %+v, want remaining 72.5", m)
	}
}

func TestSnapshotStore_CorruptFileReturnsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshots.json")
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSnapshotStore(path).Load(); err == nil {
		t.Fatal("expected error for corrupt snapshots.json")
	}
}
