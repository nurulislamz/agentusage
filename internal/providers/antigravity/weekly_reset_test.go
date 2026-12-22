package antigravity

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

// TestMain keeps Fetch-based tests from writing reset memory into the real
// state directory.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "agentusage-antigravity-test")
	if err == nil {
		os.Setenv("XDG_STATE_HOME", dir)
	}
	code := m.Run()
	if dir != "" {
		os.RemoveAll(dir)
	}
	os.Exit(code)
}

func TestWeeklyResetMemory(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "acct-weekly-reset.json")
	weekly := now.Add(3 * 24 * time.Hour)

	newSnap := func() core.UsageSnapshot {
		s := core.NewUsageSnapshot("antigravity", "acct")
		s.Metrics["quota_gemini_weekly"] = core.Metric{Remaining: core.Float64Ptr(80)}
		return s
	}

	// Reported reset is remembered.
	s1 := newSnap()
	s1.Resets["quota_gemini_weekly"] = weekly
	applyWeeklyResetMemory(&s1, path, now)

	// A later fetch without the reset gets it back.
	s2 := newSnap()
	applyWeeklyResetMemory(&s2, path, now.Add(time.Hour))
	if got := s2.Resets["quota_gemini_weekly"]; !got.Equal(weekly) {
		t.Fatalf("reset = %v, want %v", got, weekly)
	}

	// Once the remembered reset passes it is no longer shown.
	s3 := newSnap()
	applyWeeklyResetMemory(&s3, path, weekly.Add(time.Minute))
	if _, ok := s3.Resets["quota_gemini_weekly"]; ok {
		t.Fatal("stale reset should not be reused")
	}
	if s3.Diagnostics["gemini_weekly_reset"] == "" {
		t.Fatal("missing unknown-reset diagnostic")
	}
}
