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
	if a.Badge != "OK" || !strings.Contains(a.Summary, "62% left") {
		t.Errorf("badge/summary = %q / %q", a.Badge, a.Summary)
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

func TestBuildSpendingSectionAndHideCosts(t *testing.T) {
	s := claudeSnap()
	s.ProviderID = "codex" // Claude shows no breakdown sections
	a := Build(s, Options{Now: now})
	if !hasSection(a, "Spending") {
		t.Fatalf("missing Spending section: %+v", a.Sections)
	}
	hidden := Build(s, Options{Now: now, hideCostsGlobal: boolPtr(true)})
	if hasSection(hidden, "Spending") {
		t.Errorf("Spending shown with costs hidden")
	}
}

func TestClaudeShowsQuotaWithoutBreakdowns(t *testing.T) {
	s := claudeSnap()
	s.Metrics["tool_bash"] = core.Metric{Used: core.Float64Ptr(5), Unit: "calls"}
	s.Metrics["total_prompts"] = core.Metric{Used: core.Float64Ptr(9), Unit: "prompts"}
	a := Build(s, Options{Now: now})
	if len(a.Gauges) == 0 {
		t.Error("quota gauges missing")
	}
	for _, sec := range a.Sections {
		if sec.Title != "Resets" {
			t.Errorf("unexpected section %q", sec.Title)
		}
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
		formatTokens(606_800):                        "606.8k tok",
		formatDuration(9*24*time.Hour + 4*time.Hour): "9d 4h",
		formatDuration(64 * time.Minute):             "1h 4m",
		titleName("lang_css"):                        "Lang CSS",
		titleName("claude_code_cli"):                 "Claude Code CLI",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func hasSection(a Account, title string) bool {
	for _, s := range a.Sections {
		if s.Title == title {
			return true
		}
	}
	return false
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
	if a.NextReset().In != "30m" {
		t.Errorf("next reset = %+v", a.NextReset())
	}
}
