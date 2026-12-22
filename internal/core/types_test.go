package core

import (
	"testing"
	"time"
)

func float64Ptr(v float64) *float64 { return &v }

func TestMetricPercent(t *testing.T) {
	tests := []struct {
		name string
		m    Metric
		want float64
	}{
		{
			name: "remaining and limit",
			m:    Metric{Limit: float64Ptr(100), Remaining: float64Ptr(75), Unit: "requests", Window: "1m"},
			want: 75.0,
		},
		{
			name: "used and limit",
			m:    Metric{Limit: float64Ptr(1000), Used: float64Ptr(400), Unit: "tokens", Window: "1m"},
			want: 60.0,
		},
		{
			name: "no data",
			m:    Metric{Unit: "requests", Window: "1m"},
			want: -1,
		},
		{
			name: "zero limit",
			m:    Metric{Limit: float64Ptr(0), Remaining: float64Ptr(0), Unit: "requests", Window: "1m"},
			want: -1,
		},
		{
			name: "fully consumed",
			m:    Metric{Limit: float64Ptr(100), Remaining: float64Ptr(0), Unit: "requests", Window: "1m"},
			want: 0.0,
		},
		{
			name: "fully available",
			m:    Metric{Limit: float64Ptr(100), Remaining: float64Ptr(100), Unit: "requests", Window: "1m"},
			want: 100.0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.m.Percent()
			if got != tt.want {
				t.Errorf("Percent() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestUsageSnapshotDeepClone(t *testing.T) {
	original := UsageSnapshot{
		ProviderID: "test",
		AccountID:  "acct1",
		Status:     StatusOK,
		Metrics: map[string]Metric{
			"rpm": {Limit: float64Ptr(100), Remaining: float64Ptr(80), Used: float64Ptr(20), Unit: "requests", Window: "1m"},
			"tpm": {Limit: float64Ptr(10000), Used: float64Ptr(500), Unit: "tokens", Window: "1m"},
		},
		Resets:      map[string]time.Time{"rpm_reset": time.Now()},
		Attributes:  map[string]string{"plan": "pro"},
		Diagnostics: map[string]string{"note": "ok"},
		Raw:         map[string]string{"debug": "info"},
	}

	clone := original.DeepClone()

	// Mutate clone maps
	clone.Metrics["new_key"] = Metric{Unit: "test"}
	*clone.Metrics["rpm"].Used = 999
	clone.Attributes["plan"] = "free"
	clone.Diagnostics["note"] = "changed"
	clone.Raw["debug"] = "mutated"

	// Verify original is unchanged
	if len(original.Metrics) != 2 {
		t.Fatalf("original metrics count = %d, want 2", len(original.Metrics))
	}
	if _, ok := original.Metrics["new_key"]; ok {
		t.Fatal("original should not have new_key")
	}
	if *original.Metrics["rpm"].Used != 20 {
		t.Fatalf("original rpm.Used = %v, want 20", *original.Metrics["rpm"].Used)
	}
	if original.Attributes["plan"] != "pro" {
		t.Fatalf("original plan = %q, want pro", original.Attributes["plan"])
	}
	if original.Diagnostics["note"] != "ok" {
		t.Fatalf("original note = %q, want ok", original.Diagnostics["note"])
	}
	if original.Raw["debug"] != "info" {
		t.Fatalf("original debug = %q, want info", original.Raw["debug"])
	}
}

func TestDeepCloneSnapshots(t *testing.T) {
	snaps := map[string]UsageSnapshot{
		"a": {
			ProviderID: "test",
			Metrics:    map[string]Metric{"rpm": {Used: float64Ptr(10), Unit: "requests"}},
		},
	}

	cloned := DeepCloneSnapshots(snaps)

	// Mutate clone
	cloned["b"] = UsageSnapshot{ProviderID: "new"}
	*cloned["a"].Metrics["rpm"].Used = 999

	// Original unchanged
	if len(snaps) != 1 {
		t.Fatalf("original map len = %d, want 1", len(snaps))
	}
	if *snaps["a"].Metrics["rpm"].Used != 10 {
		t.Fatalf("original rpm.Used = %v, want 10", *snaps["a"].Metrics["rpm"].Used)
	}
}

func TestDeepCloneSnapshotsNil(t *testing.T) {
	if got := DeepCloneSnapshots(nil); got != nil {
		t.Fatalf("DeepCloneSnapshots(nil) = %v, want nil", got)
	}
}

func TestPrettifyMetricKey(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "override plan_percent_used",
			input: "plan_percent_used",
			want:  "Plan Used",
		},
		{
			name:  "override plan_total_spend_usd",
			input: "plan_total_spend_usd",
			want:  "Total Plan Spend",
		},
		{
			name:  "override spend_limit",
			input: "spend_limit",
			want:  "Spend Limit",
		},
		{
			name:  "override individual_spend",
			input: "individual_spend",
			want:  "Individual Spend",
		},
		{
			name:  "override context_window",
			input: "context_window",
			want:  "Context Window",
		},
		{
			name:  "single-letter segments",
			input: "a_b",
			want:  "A B",
		},
		{
			name:  "single letter single segment",
			input: "x",
			want:  "X",
		},
		{
			name:  "multibyte unicode uber_metric",
			input: "über_metric",
			want:  "Über Metric",
		},
		{
			name:  "multibyte unicode ecran_mode",
			input: "écran_mode",
			want:  "Écran Mode",
		},
		{
			name:  "acronym replacements RPM",
			input: "request_rpm",
			want:  "Request RPM",
		},
		{
			name:  "acronym replacements USD TPM RPD TPD API",
			input: "total_usd_tokens_tpm_rpd_tpd_api",
			want:  "Total USD Tokens TPM RPD TPD API",
		},
		{
			name:  "empty string",
			input: "",
			want:  "",
		},
		{
			name:  "consecutive underscores",
			input: "foo__bar",
			want:  "Foo  Bar",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := PrettifyMetricKey(tc.input)
			if got != tc.want {
				t.Errorf("PrettifyMetricKey(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestNormalizeMetricLabel(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "5h block replacement",
			input: "5h Block",
			want:  "Usage 5h",
		},
		{
			name:  "5-Hour Usage replacement",
			input: "5-Hour Usage",
			want:  "Usage 5h",
		},
		{
			name:  "5h usage replacement",
			input: "5h Usage",
			want:  "Usage 5h",
		},
		{
			name:  "7-day usage replacement",
			input: "7-Day Usage",
			want:  "Usage 7d",
		},
		{
			name:  "7d usage replacement",
			input: "7d Usage",
			want:  "Usage 7d",
		},
		{
			name:  "trimmed whitespace",
			input: "  5h Block  ",
			want:  "Usage 5h",
		},
		{
			name:  "empty string",
			input: "   ",
			want:  "",
		},
		{
			name:  "unchanged label",
			input: "Custom Metric",
			want:  "Custom Metric",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeMetricLabel(tc.input)
			if got != tc.want {
				t.Errorf("NormalizeMetricLabel(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestMetricLabel(t *testing.T) {
	widget := DashboardWidget{
		MetricLabelOverrides: map[string]string{
			"custom_key": "My Custom Label",
			"block_key":  "5h Block",
		},
	}

	if got := MetricLabel(widget, "custom_key"); got != "My Custom Label" {
		t.Errorf("MetricLabel override = %q, want %q", got, "My Custom Label")
	}

	if got := MetricLabel(widget, "block_key"); got != "Usage 5h" {
		t.Errorf("MetricLabel normalized override = %q, want %q", got, "Usage 5h")
	}

	if got := MetricLabel(widget, "requests_rpm"); got != "Requests RPM" {
		t.Errorf("MetricLabel fallback = %q, want %q", got, "Requests RPM")
	}
}

func TestMetricUsedPercent(t *testing.T) {
	limit := 100.0
	remaining := 60.0
	used := 40.0

	if got := MetricUsedPercent("rpm", Metric{Limit: &limit, Remaining: &remaining}); got != 40 {
		t.Fatalf("remaining form = %v, want 40", got)
	}
	if got := MetricUsedPercent("rpm", Metric{Limit: &limit, Used: &used}); got != 40 {
		t.Fatalf("used form = %v, want 40", got)
	}
	if got := MetricUsedPercent("quota", Metric{Unit: "%", Remaining: &remaining}); got != 40 {
		t.Fatalf("unit %% remaining = %v, want 40", got)
	}
	if got := MetricUsedPercent("context_window", Metric{Limit: &limit, Used: &used}); got != 40 {
		t.Fatalf("context_window with limit = %v, want 40", got)
	}
}

func TestInferStatusFromQuotaMetrics(t *testing.T) {
	okSnap := UsageSnapshot{
		Metrics: map[string]Metric{
			"quota_gemini_weekly": {Remaining: floatPtr(80)},
		},
	}
	if got, ok := InferStatusFromQuotaMetrics(okSnap); !ok || got != StatusOK {
		t.Fatalf("got %q ok=%v, want OK true", got, ok)
	}

	warnSnap := UsageSnapshot{
		Metrics: map[string]Metric{
			"quota_gemini_5h": {Remaining: floatPtr(10)},
		},
	}
	if got, ok := InferStatusFromQuotaMetrics(warnSnap); !ok || got != StatusNearLimit {
		t.Fatalf("got %q ok=%v, want NEAR_LIMIT true", got, ok)
	}

	limitedSnap := UsageSnapshot{
		Metrics: map[string]Metric{
			"quota_gemini_weekly": {Remaining: floatPtr(0)},
		},
	}
	if got, ok := InferStatusFromQuotaMetrics(limitedSnap); !ok || got != StatusLimited {
		t.Fatalf("got %q ok=%v, want LIMITED true", got, ok)
	}
}

func TestEffectiveStatus_PrefersExplicitStatus(t *testing.T) {
	snap := UsageSnapshot{
		Status: StatusAuth,
		Metrics: map[string]Metric{
			"quota_gemini_weekly": {Remaining: floatPtr(80)},
		},
	}
	if got := EffectiveStatus(snap); got != StatusAuth {
		t.Fatalf("got %q, want AUTH", got)
	}
}

func TestEffectiveStatus_InfersFromQuotaWhenUnknown(t *testing.T) {
	snap := UsageSnapshot{
		Status: StatusUnknown,
		Metrics: map[string]Metric{
			"quota_gemini_weekly": {Remaining: floatPtr(80)},
		},
	}
	if got := EffectiveStatus(snap); got != StatusOK {
		t.Fatalf("got %q, want OK", got)
	}
}

func TestEffectiveStatus_InfersFromQuotaWhenEmptyOrUnknown(t *testing.T) {
	snap := UsageSnapshot{
		Status: "",
		Metrics: map[string]Metric{
			"monthly_subscription": {
				Limit:     floatPtr(100),
				Used:      floatPtr(99.83),
				Remaining: floatPtr(0.17),
				Unit:      "percent",
				Window:    "month",
			},
		},
	}
	if got := EffectiveStatus(snap); got != StatusLimited {
		t.Fatalf("got %q, want LIMITED", got)
	}
}

func TestEffectiveStatus_IgnoresToolSuccessRate(t *testing.T) {
	snap := UsageSnapshot{
		Status: StatusOK,
		Metrics: map[string]Metric{
			"tool_success_rate": {Used: floatPtr(100), Unit: "%"},
		},
	}
	if got := EffectiveStatus(snap); got != StatusOK {
		t.Fatalf("got %q, want OK", got)
	}
}

func floatPtr(v float64) *float64 { return &v }

func ptrBool(b bool) *bool { return &b }

func TestResolveHideCosts_PerAccountWins(t *testing.T) {
	snap := UsageSnapshot{ProviderID: "claude_code", Raw: map[string]string{"subscription": "active"}}
	cases := []struct {
		name       string
		perAccount *bool
		global     *bool
		want       bool
	}{
		{"perAccount=false beats auto-hide", ptrBool(false), nil, false},
		{"perAccount=true beats global=false", ptrBool(true), ptrBool(false), true},
		{"perAccount=false beats global=true", ptrBool(false), ptrBool(true), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveHideCosts(snap, tc.perAccount, tc.global)
			if got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestResolveHideCosts_GlobalBeatsAuto(t *testing.T) {
	// Provider whose auto policy says "show" (openai) but global says "hide".
	snap := UsageSnapshot{ProviderID: "openai", Raw: map[string]string{}}
	got := ResolveHideCosts(snap, nil, ptrBool(true))
	if !got {
		t.Fatalf("global=true should hide costs for openai (auto would show)")
	}

	// Reverse: auto says "hide" (codex pro) but global says "show".
	snap2 := UsageSnapshot{ProviderID: "codex", Raw: map[string]string{"plan_type": "pro"}}
	got = ResolveHideCosts(snap2, nil, ptrBool(false))
	if got {
		t.Fatalf("global=false should show costs for codex pro (auto would hide)")
	}
}

func TestResolveHideCosts_AutoPolicy(t *testing.T) {
	cases := []struct {
		name string
		snap UsageSnapshot
		want bool
	}{
		// claude_code
		{"claude_code subscription active still shows estimates",
			UsageSnapshot{ProviderID: "claude_code", Raw: map[string]string{"subscription": "active"}}, false},
		{"claude_code subscription none shows",
			UsageSnapshot{ProviderID: "claude_code", Raw: map[string]string{"subscription": "none"}}, false},
		{"claude_code missing raw shows",
			UsageSnapshot{ProviderID: "claude_code", Raw: map[string]string{}}, false},
		{"claude_code nil raw shows",
			UsageSnapshot{ProviderID: "claude_code"}, false},

		// codex
		{"codex plus hides",
			UsageSnapshot{ProviderID: "codex", Raw: map[string]string{"plan_type": "plus"}}, true},
		{"codex pro hides",
			UsageSnapshot{ProviderID: "codex", Raw: map[string]string{"plan_type": "pro"}}, true},
		{"codex team hides",
			UsageSnapshot{ProviderID: "codex", Raw: map[string]string{"plan_type": "team"}}, true},
		{"codex enterprise hides",
			UsageSnapshot{ProviderID: "codex", Raw: map[string]string{"plan_type": "enterprise"}}, true},
		{"codex free shows",
			UsageSnapshot{ProviderID: "codex", Raw: map[string]string{"plan_type": "free"}}, false},
		{"codex unknown plan shows",
			UsageSnapshot{ProviderID: "codex", Raw: map[string]string{"plan_type": "weird"}}, false},

		// copilot
		{"copilot individual hides",
			UsageSnapshot{ProviderID: "copilot", Raw: map[string]string{"copilot_plan": "individual"}}, true},
		{"copilot business hides",
			UsageSnapshot{ProviderID: "copilot", Raw: map[string]string{"copilot_plan": "business"}}, true},
		{"copilot enterprise hides",
			UsageSnapshot{ProviderID: "copilot", Raw: map[string]string{"copilot_plan": "enterprise"}}, true},
		{"copilot free shows",
			UsageSnapshot{ProviderID: "copilot", Raw: map[string]string{"copilot_plan": "free"}}, false},

		// zai
		{"zai glm_coding_plan hides",
			UsageSnapshot{ProviderID: "zai", Raw: map[string]string{"plan_type": "glm_coding_plan"}}, true},
		{"zai contains glm_coding_plan hides",
			UsageSnapshot{ProviderID: "zai", Raw: map[string]string{"plan_type": "glm_coding_plan_v2"}}, true},
		{"zai other plan shows",
			UsageSnapshot{ProviderID: "zai", Raw: map[string]string{"plan_type": "payg"}}, false},

		// pay-as-you-go / unknown providers default to show
		{"openai shows", UsageSnapshot{ProviderID: "openai"}, false},
		{"anthropic shows", UsageSnapshot{ProviderID: "anthropic"}, false},
		{"openrouter shows", UsageSnapshot{ProviderID: "openrouter"}, false},
		{"gemini_api shows", UsageSnapshot{ProviderID: "gemini_api"}, false},
		{"mistral shows", UsageSnapshot{ProviderID: "mistral"}, false},
		{"groq shows", UsageSnapshot{ProviderID: "groq"}, false},
		{"deepseek shows", UsageSnapshot{ProviderID: "deepseek"}, false},
		{"xai shows", UsageSnapshot{ProviderID: "xai"}, false},
		{"alibaba_cloud shows", UsageSnapshot{ProviderID: "alibaba_cloud"}, false},
		{"ollama shows", UsageSnapshot{ProviderID: "ollama"}, false},
		{"aider shows", UsageSnapshot{ProviderID: "aider"}, false},
		{"moonshot-ai shows", UsageSnapshot{ProviderID: "moonshot-ai"}, false},
		{"perplexity shows", UsageSnapshot{ProviderID: "perplexity"}, false},
		{"truly unknown shows", UsageSnapshot{ProviderID: "newprovider123"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveHideCosts(tc.snap, nil, nil)
			if got != tc.want {
				t.Fatalf("ResolveHideCosts(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestResolveHideCosts_PlanCaseInsensitive(t *testing.T) {
	snap := UsageSnapshot{ProviderID: "codex", Raw: map[string]string{"plan_type": "PRO"}}
	if !ResolveHideCosts(snap, nil, nil) {
		t.Fatalf("expected uppercase PRO to hide costs")
	}
}
