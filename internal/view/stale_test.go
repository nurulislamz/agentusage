package view

import (
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestBuildMarksStaleQuota(t *testing.T) {
	now := time.Now()
	build := func(status core.Status, age time.Duration) Account {
		snap := core.NewUsageSnapshot("claude_code", "acct")
		snap.Status = status
		snap.Message = "original"
		if age > 0 {
			snap.Diagnostics[core.DiagnosticQuotaAsOf] = now.Add(-age).UTC().Format(time.RFC3339)
		}
		return Build(snap, Options{Now: now})
	}

	a := build(core.StatusOK, 3*time.Hour+20*time.Minute+30*time.Second)
	if a.Badge != "STALE 3h 20m" || a.Tone != ToneWarn {
		t.Errorf("badge = %q (%s), want STALE 3h 20m (warn)", a.Badge, a.Tone)
	}
	if !strings.Contains(a.Message, "3h 20m old") || !strings.Contains(a.Message, "original") {
		t.Errorf("message = %q, want the age and the original text", a.Message)
	}
	for name, live := range map[string]Account{"live": build(core.StatusOK, 0), "one failed poll": build(core.StatusOK, time.Minute)} {
		if live.StaleFor != "" || live.Badge != "OK" || live.Message != "original" {
			t.Errorf("%s: marked stale: %+v", name, live)
		}
	}
	if a := build(core.StatusAuth, 3*time.Hour); a.Badge != "SIGN IN" {
		t.Errorf("auth badge = %q, want SIGN IN to win", a.Badge)
	}
}
