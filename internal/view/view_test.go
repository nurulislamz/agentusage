package view

import (
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

var now = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

func claudeSnap() core.UsageSnapshot {
	s := core.NewUsageSnapshot("claude_code", "claude-code")
	s.Status = core.StatusOK
	s.Timestamp = now
	s.Metrics = map[string]core.Metric{
		"usage_five_hour": {Used: core.Float64Ptr(38), Limit: core.Float64Ptr(100), Remaining: core.Float64Ptr(62), Unit: "%", Window: "rolling-5h"},
		"today_api_cost":  {Used: core.Float64Ptr(9.2), Unit: "USD", Window: "today"},
	}
	return s
}

func TestBuildGaugeRemainingAndUsedModes(t *testing.T) {
	a := Build(claudeSnap(), Options{Now: now})
	g, ok := a.Tightest()
	if !ok {
		t.Fatalf("no gauge: %+v", a)
	}
	if g.Caption != "62% left" || g.Percent != 62 || g.Tone != ToneOK {
		t.Errorf("remaining gauge = %+v", g)
	}
	used := Build(claudeSnap(), Options{Now: now, UsedMode: true}).Gauges[0]
	if used.Caption != "38% used" || used.Percent != 38 {
		t.Errorf("used gauge = %+v", used)
	}
	if a.Badge != "OK" || a.Error != "" {
		t.Errorf("badge/error = %q / %q", a.Badge, a.Error)
	}
}

func TestBuildGaugeToneFollowsThresholds(t *testing.T) {
	s := claudeSnap()
	s.Metrics["usage_five_hour"] = core.Metric{Used: core.Float64Ptr(97), Limit: core.Float64Ptr(100), Unit: "%"}
	g := Build(s, Options{Now: now}).Gauges[0]
	if g.Tone != ToneCrit {
		t.Errorf("3%% left tone = %q, want crit", g.Tone)
	}
}

func TestBadgeForAuthAndError(t *testing.T) {
	s := core.NewUsageSnapshot("openai", "o1")
	s.Status = core.StatusAuth
	if b := Build(s, Options{Now: now}).Badge; b != "SIGN IN" {
		t.Errorf("auth badge = %q", b)
	}
	s.Status = core.StatusError
	a := Build(s, Options{Now: now})
	if a.Badge != "ERROR" || a.Tone != ToneCrit {
		t.Errorf("error badge = %q tone %q", a.Badge, a.Tone)
	}
}

func TestOrderByProvider(t *testing.T) {
	in := []Account{{ProviderID: "a", AccountID: "a1"}, {ProviderID: "b", AccountID: "b1"}, {ProviderID: "a", AccountID: "a2"}, {ProviderID: "c", AccountID: "c1"}}
	var ids []string
	for _, a := range OrderByProvider(in, []string{"c", "b"}) {
		ids = append(ids, a.AccountID)
	}
	if got := strings.Join(ids, ","); got != "c1,b1,a1,a2" {
		t.Errorf("order = %s", got)
	}
}

func TestFormatHelpers(t *testing.T) {
	cases := map[string]string{
		formatDuration(9*24*time.Hour + 4*time.Hour): "9d 4h",
		formatDuration(64 * time.Minute):             "1h 4m",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func boolPtr(b bool) *bool { return &b }

func TestResetsAreShortLabelledSortedAndDeduped(t *testing.T) {
	s := claudeSnap()
	s.Resets = map[string]time.Time{
		"usage_five_hour":   now.Add(2 * time.Hour),
		"billing_cycle_end": now.Add(9 * 24 * time.Hour),
		"plan_percent_used": now.Add(9 * 24 * time.Hour), // same cycle, another key
		"billing_block":     now.Add(30 * time.Minute),
	}
	a := Build(s, Options{Now: now})
	var got []string
	for _, r := range a.Resets {
		got = append(got, r.Label+" "+r.In)
	}
	want := "5h 30m,5h 2h 0m,30d 9d 0h"
	if strings.Join(got, ",") != want {
		t.Errorf("resets = %v, want %s", got, want)
	}
	if !a.Resets[0].Urgent {
		t.Errorf("30m reset should be urgent")
	}
}

func TestUpdatedAgo(t *testing.T) {
	for age, want := range map[time.Duration]string{
		-time.Minute:                          "0 seconds ago",
		10*time.Second + 100*time.Millisecond: "10 seconds ago",
		time.Minute + time.Second:             "1 minute ago",
		4*time.Minute + time.Second:           "4 minutes ago",
		80 * time.Minute:                      "1 hour ago",
		50 * time.Hour:                        "2 days ago",
	} {
		if got := (Account{UpdatedAt: time.Now().Add(-age)}).UpdatedAgo(); got != want {
			t.Errorf("UpdatedAgo after %s = %q, want %q", age, got, want)
		}
	}
}

func TestBalanceShownUnlessCostsHidden(t *testing.T) {
	s := core.NewUsageSnapshot("deepseek", "ds")
	s.Status = core.StatusOK
	s.Metrics = map[string]core.Metric{"total_balance": {Remaining: core.Float64Ptr(42.5), Unit: "CNY"}}
	if got := Build(s, Options{Now: now}).Balance; got != "42.50 CNY" {
		t.Errorf("balance = %q", got)
	}
	if got := Build(s, Options{Now: now, hideCostsGlobal: boolPtr(true)}).Balance; got != "" {
		t.Errorf("balance shown with costs hidden: %q", got)
	}
}

func TestErrorOnlyWhenAccountNeedsAttention(t *testing.T) {
	for status, want := range map[core.Status]string{
		core.StatusOK: "", core.StatusNearLimit: "", core.StatusUnknown: "",
		core.StatusError: "boom again", core.StatusAuth: "boom again", core.StatusLimited: "boom again",
	} {
		s := core.NewUsageSnapshot("codex", "c")
		s.Status, s.Message = status, "boom\n  again"
		if got := Build(s, Options{Now: now}).Error; got != want {
			t.Errorf("%s: error = %q, want %q", status, got, want)
		}
	}
	s := core.NewUsageSnapshot("codex", "c")
	s.Status, s.Message = core.StatusError, strings.Repeat("é", 500)
	if got := Build(s, Options{Now: now}).Error; len([]rune(got)) != maxErrorLen {
		t.Errorf("long error is %d runes, want %d", len([]rune(got)), maxErrorLen)
	}
}

func TestLimitMessageHiddenWhenGaugeShowsIt(t *testing.T) {
	now := time.Now()
	s := core.NewUsageSnapshot("cursor", "cursor")
	s.Timestamp, s.Status, s.Message = now, core.StatusLimited, "Monthly usage has been hit"
	for used, want := range map[float64]string{100: "", 40: s.Message} {
		s.Metrics["plan_api_percent_used"] = core.Metric{Used: core.Float64Ptr(used), Limit: core.Float64Ptr(100), Unit: "%"}
		if got := Build(s, Options{Now: now}).Error; got != want {
			t.Errorf("%v%% used: error = %q, want %q", used, got, want)
		}
	}
}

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
	if !strings.Contains(a.Error, "3h 20m old") || !strings.Contains(a.Error, "original") {
		t.Errorf("error = %q, want the age and the original text", a.Error)
	}
	for name, live := range map[string]Account{"live": build(core.StatusOK, 0), "one failed poll": build(core.StatusOK, time.Minute)} {
		if live.StaleFor != "" || live.Badge != "OK" || live.Error != "" {
			t.Errorf("%s: marked stale: %+v", name, live)
		}
	}
	if a := build(core.StatusAuth, 3*time.Hour); a.Badge != "SIGN IN" {
		t.Errorf("auth badge = %q, want SIGN IN to win", a.Badge)
	}
}
