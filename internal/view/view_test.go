package view

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

// reading is a fresh OK snapshot with the given percentages left.
func reading(provider, id string, left map[string]float64) core.UsageSnapshot {
	snap := core.NewUsageSnapshot(provider, id)
	snap.Status = core.StatusOK
	for key, percent := range left {
		window := "5h"
		if strings.Contains(key, "seven") {
			window = "7d-opus"
		}
		snap.SetQuota(key, window, percent, time.Time{})
	}
	return snap
}

func TestGauges(t *testing.T) {
	cfg := config.DefaultConfig()
	snap := reading("claude_code", "me", map[string]float64{"usage_seven_day": 9.96, "usage_five_hour": 62.4, "other": 1})
	snap.SetAttribute("plan_type", "max 5x")
	snap.Resets["usage_five_hour"] = time.Now().Add(64*time.Minute + time.Second)
	a := Build(cfg, snap)
	if a.Key != "claude_code:me" || a.ProviderName != "Claude Code CLI" || a.Plan != "Max 5x" || len(a.Gauges) != 2 {
		t.Fatalf("%+v", a)
	}
	g, week := a.Gauges[0], a.Gauges[1]
	if g.Label != "Usage 5h" || g.Title != "Usage" || g.Window != "5h" || g.Caption != "62% left" || g.Percent != 62.4 || g.Tone != ToneOK || g.ResetIn != "1h 4m" {
		t.Errorf("5h gauge: %+v", g)
	}
	if week.Label != "Usage 7d" || week.Caption != "10% left" || week.Tone != ToneWarn || week.ResetIn != "" {
		t.Errorf("7d gauge: %+v", week)
	}

	cfg.Dashboard.UsageMode = config.UsageModeUsed
	cfg.UI.WarnThreshold, cfg.UI.CritThreshold = 0.7, 0.3
	a = Build(cfg, snap)
	if g := a.Gauges[0]; g.Caption != "38% used" || g.Percent != 100-62.4 || g.Tone != ToneWarn || a.Gauges[1].Tone != ToneCrit {
		t.Errorf("used mode with other thresholds: %+v", a.Gauges)
	}
	for p, want := range map[float64]string{0: "0%", 0.04: "0%", 2.25: "2.2%", 5: "5%", 9.96: "10%", 17.5: "18%", 100: "100%"} {
		if got := formatPercent(p); got != want {
			t.Errorf("formatPercent(%v) = %s, want %s", p, got, want)
		}
	}
}

func TestBadgeAndError(t *testing.T) {
	const five, week = "usage_five_hour", "usage_seven_day"
	for _, tc := range []struct {
		status core.Status
		left   map[string]float64
		stale  time.Duration
		badge  string
		tone   Tone
		err    string
	}{
		{core.StatusOK, map[string]float64{five: 50}, 0, "OK", ToneOK, ""},
		{core.StatusOK, nil, 0, "OK", ToneOK, ""},
		{core.StatusOK, map[string]float64{five: 50, week: 20}, 0, "LOW", ToneWarn, ""},
		{core.StatusNearLimit, nil, 0, "LOW", ToneWarn, ""},
		{core.StatusUnknown, nil, 0, "…", ToneDim, ""},
		{core.StatusAuth, nil, 0, "SIGN IN", ToneWarn, "boom again"},
		{core.StatusError, nil, 0, "ERROR", ToneCrit, "boom again"},
		{core.StatusLimited, map[string]float64{five: 40}, 0, "LIMIT", ToneCrit, "boom again"},
		{core.StatusLimited, map[string]float64{five: 0.4, week: 30}, 0, "USAGE 5H LIMIT", ToneCrit, "boom again"},
		{core.StatusLimited, map[string]float64{five: 0, week: 0}, 0, "USAGE 5H LIMIT", ToneCrit, ""},
		{core.StatusOK, map[string]float64{five: 50}, time.Minute, "OK", ToneOK, ""},
		{core.StatusOK, map[string]float64{five: 50}, 200*time.Minute + time.Second, "STALE 3h 20m", ToneWarn, "Quota numbers are 3h 20m old · boom again"},
		{core.StatusError, map[string]float64{five: 50}, 6*time.Minute + time.Second, "ERROR", ToneCrit, "Quota numbers are 6m old · boom again"},
		{core.StatusAuth, map[string]float64{five: 50}, time.Hour, "SIGN IN", ToneWarn, "Quota numbers are 1h 0m old · boom again"},
	} {
		snap := reading("claude_code", "me", tc.left)
		snap.Status, snap.Message = tc.status, "boom\n  again"
		snap.Stale, snap.Timestamp = tc.stale > 0, time.Now().Add(-tc.stale)
		if a := Build(config.DefaultConfig(), snap); a.Badge != tc.badge || a.Tone != tc.tone || a.Error != tc.err {
			t.Errorf("%s %v %s: badge %q (%s), error %q; want %q (%s), %q", tc.status, tc.left, tc.stale, a.Badge, a.Tone, a.Error, tc.badge, tc.tone, tc.err)
		}
	}
	snap := reading("x", "me", nil)
	snap.Status, snap.Message = core.StatusError, strings.Repeat("é", 500)
	if a := Build(config.DefaultConfig(), snap); len([]rune(a.Error)) != 160 || a.ProviderName != "x" {
		t.Errorf("a long error has %d characters, provider %q", len([]rune(a.Error)), a.ProviderName)
	}
	snap.Status, snap.Stale, snap.Message, snap.Timestamp = core.StatusOK, true, "", time.Now().Add(-26*time.Hour)
	if a := Build(config.DefaultConfig(), snap); a.Error != "Quota numbers are 1d 2h old" {
		t.Errorf("stale without a message: %q", a.Error)
	}
}

func TestResets(t *testing.T) {
	now := time.Now().Truncate(time.Minute).Add(time.Minute) // so that nothing straddles two minutes
	snap := reading("claude_code", "me", map[string]float64{"usage_five_hour": 50, "usage_seven_day": 50, "extra_limit": 5})
	snap.Metrics["monthly_limit"] = core.Metric{Window: "monthly"}
	snap.Resets = map[string]time.Time{
		"usage_five_hour": now.Add(2 * time.Hour),
		"usage_seven_day": now.Add(9*24*time.Hour + 4*time.Hour),
		"monthly_limit":   now.Add(40 * 24 * time.Hour),
		"same_as_5h":      now.Add(2*time.Hour + time.Second),
		"extra_limit":     now.Add(30 * time.Minute),
		"some_cycle":      now.Add(3 * time.Hour),
	}
	var got []string
	for _, r := range Build(config.DefaultConfig(), snap).Resets {
		got = append(got, fmt.Sprintf("%s|%s|%s|%v", r.Label, r.Title, strings.Fields(r.In)[0], r.Urgent))
	}
	want := "5h|extra limit|30m|true, 5h|Usage 5h|2h|false, some cycle|some cycle|3h|false, 7d|Usage 7d|9d|false, 30d|monthly limit|40d|false"
	if strings.Join(got, ", ") != want {
		t.Errorf("resets:\n%s\nwant\n%s", strings.Join(got, ", "), want)
	}
}

func TestAccountsOrderAndFilter(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Dashboard.Providers = []config.DashboardProviderConfig{{AccountID: "x2", Enabled: true}, {AccountID: "c2", Enabled: true}, {AccountID: "gone"}}
	cfg.Dashboard.ProviderOrder = []string{"nothing", "cursor"}
	var snaps []core.UsageSnapshot
	for _, id := range []string{"a1", "x1", "gone", "c1", "x2", "c2", "a2"} {
		provider := map[byte]string{'a': "antigravity", 'c': "cursor", 'x': "codex", 'g': "codex"}[id[0]]
		snaps = append(snaps, reading(provider, id, nil))
	}
	ids := func(accounts []Account) string {
		var out []string
		for _, a := range accounts {
			out = append(out, a.AccountID)
		}
		return strings.Join(out, " ")
	}
	all := Accounts(cfg, snaps)
	if got := ids(all); got != "c2 c1 x2 x1 a1 a2" {
		t.Errorf("order: %s", got)
	}
	for query, want := range map[string]string{"": "c2 c1 x2 x1 a1 a2", " X1 ": "x1", "cursor ide": "c2 c1", "ok": "c2 c1 x2 x1 a1 a2", "none": ""} {
		if got := ids(Filter(all, query)); got != want {
			t.Errorf("filter %q: %s, want %s", query, got, want)
		}
	}
}

func TestAges(t *testing.T) {
	if got := (Account{}).UpdatedAgo(); got != "" {
		t.Errorf("UpdatedAgo without a reading = %q", got)
	}
	for age, want := range map[time.Duration]string{
		-time.Minute:                "0 seconds ago",
		10100 * time.Millisecond:    "10 seconds ago",
		time.Minute + time.Second:   "1 minute ago",
		4*time.Minute + time.Second: "4 minutes ago",
		80 * time.Minute:            "1 hour ago",
		50 * time.Hour:              "2 days ago",
	} {
		if got := (Account{UpdatedAt: time.Now().Add(-age)}).UpdatedAgo(); got != want {
			t.Errorf("UpdatedAgo after %s = %q, want %q", age, got, want)
		}
	}
	for d, want := range map[time.Duration]string{0: "<1m", 59 * time.Second: "<1m", time.Minute: "1m", 64 * time.Minute: "1h 4m", 220 * time.Hour: "9d 4h"} {
		if got := FormatDuration(d); got != want {
			t.Errorf("FormatDuration(%s) = %q, want %q", d, got, want)
		}
	}
}
