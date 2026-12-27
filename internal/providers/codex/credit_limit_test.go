package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestApplyCreditLimitDetails(t *testing.T) {
	snap := core.NewUsageSnapshot("codex", "test")
	resetAt := float64(1785542400)
	details := &creditLimitDetails{
		Limit:            "7500",
		Used:             "2572.3221212625504",
		RemainingPercent: float64(66),
		ResetsAt:         resetAt,
	}

	if !applyCreditLimitDetails(details, &snap) {
		t.Fatal("expected credit limit to be applied")
	}

	metric, ok := snap.Metrics["codex_credit_limit"]
	if !ok {
		t.Fatal("expected codex_credit_limit metric")
	}
	if metric.Limit == nil || *metric.Limit != 7500 {
		t.Fatalf("expected credit limit 7500, got %v", metric.Limit)
	}
	if metric.Used == nil || *metric.Used < 2572.32 || *metric.Used > 2572.33 {
		t.Fatalf("expected used credits around 2572.32, got %v", metric.Used)
	}
	if metric.Remaining == nil || *metric.Remaining < 4927.67 || *metric.Remaining > 4927.68 {
		t.Fatalf("expected remaining credits around 4927.68, got %v", metric.Remaining)
	}

	percent, ok := snap.Metrics["codex_credit_percent_used"]
	if !ok || percent.Used == nil || *percent.Used < 34.29 || *percent.Used > 34.30 {
		t.Fatalf("expected used percentage around 34.30, got %+v", percent)
	}
	if got := snap.Resets["codex_credit_limit"].Unix(); got != int64(resetAt) {
		t.Fatalf("expected reset %d, got %d", int64(resetAt), got)
	}
}

func TestApplyCodexCLIRateLimits(t *testing.T) {
	snap := core.NewUsageSnapshot("codex", "test")
	resultJSON := []byte(`{
		"rateLimits": {
			"credits": {"hasCredits": true, "unlimited": false, "balance": null},
			"individualLimit": {"limit": "7500", "used": "2572.3221212625504", "remainingPercent": 66, "resetsAt": 1785542400},
			"planType": "business"
		},
		"rateLimitsByLimitId": {}
	}`)
	var result codexCLIRateLimitsResult
	if err := json.Unmarshal(resultJSON, &result); err != nil {
		t.Fatal(err)
	}

	if !applyCodexCLIRateLimits(result, &snap) {
		t.Fatal("expected CLI rate limits to apply")
	}
	if snap.Attributes["plan_type"] != "business" {
		t.Fatalf("expected business plan, got %q", snap.Attributes["plan_type"])
	}
}

func TestFetchUsesCLIRateLimits(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "auth.json"), []byte(`{"tokens":{}}`), 0600); err != nil {
		t.Fatal(err)
	}

	previous := fetchCodexRateLimitsRPC
	defer func() { fetchCodexRateLimitsRPC = previous }()
	fetchCodexRateLimitsRPC = func(context.Context, core.AccountConfig, string) (codexCLIRateLimitsResult, error) {
		return codexCLIRateLimitsResult{
			RateLimitsV2: &codexCLIRateLimitsSnapshot{
				IndividualLimitV2: &creditLimitDetails{Limit: "7500", Used: "2500"},
				PlanTypeV2:        "business",
			},
		}, nil
	}

	p := New()
	snap, err := p.Fetch(context.Background(), core.AccountConfig{
		ID:       "codex-test",
		Provider: "codex",
		RuntimeHints: map[string]string{
			"config_dir": tmpDir,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	metric, ok := snap.Metrics["codex_credit_limit"]
	if !ok || metric.Used == nil || *metric.Used != 2500 {
		t.Fatalf("expected CLI credit metric, got %+v", metric)
	}
}

func TestApplyRateLimitStatusIncludesCreditQuota(t *testing.T) {
	p := New()
	used := 95.0
	snap := core.NewUsageSnapshot("codex", "test")
	snap.Metrics["codex_credit_percent_used"] = core.Metric{Used: &used, Unit: "%"}

	p.applyRateLimitStatus(&snap)
	if snap.Status != core.StatusNearLimit {
		t.Fatalf("expected near-limit status at 95%% credits used, got %s", snap.Status)
	}
}
