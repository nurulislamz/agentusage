package claude_code

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestProvider_ID(t *testing.T) {
	p := New()
	if p.ID() != "claude_code" {
		t.Errorf("Expected ID 'claude_code', got %q", p.ID())
	}
}

func TestProvider_Fetch_WithAccountFile(t *testing.T) {
	tmpDir := t.TempDir()
	accountPath := filepath.Join(tmpDir, ".claude.json")
	acctData := `{"hasAvailableSubscription": true, "oauthAccount": {"organizationType": "claude_max"}}`
	if err := os.WriteFile(accountPath, []byte(acctData), 0644); err != nil {
		t.Fatal(err)
	}

	p := New()
	snap, err := p.Fetch(context.Background(), testClaudeAccount("test-claude", accountPath))
	if err != nil {
		t.Fatalf("Fetch failed: %v", err)
	}

	if snap.Status != core.StatusOK {
		t.Errorf("Expected StatusOK, got %v (message: %s)", snap.Status, snap.Message)
	}
	if got := snap.Attributes["plan_type"]; got != "max" {
		t.Errorf("plan_type = %q, want max", got)
	}
}

func TestProvider_Fetch_NoData(t *testing.T) {
	tmpDir := t.TempDir()
	p := New()
	snap, err := p.Fetch(
		context.Background(),
		testClaudeAccountWithDir(
			"test-claude",
			filepath.Join(tmpDir, "nonexistent-account.json"),
			filepath.Join(tmpDir, ".claude"),
		),
	)
	if err != nil {
		t.Fatalf("Fetch should not error, got: %v", err)
	}

	if snap.Status != core.StatusError {
		t.Errorf("Expected StatusError when no data, got %v", snap.Status)
	}
}

func TestAccountPlan(t *testing.T) {
	for body, want := range map[string]string{
		`{"hasAvailableSubscription": true, "oauthAccount": {"billingType": "stripe"}}`:              "pro",
		`{"hasAvailableSubscription": true, "oauthAccount": {"billingType": "manual"}}`:              "subscription",
		`{"hasAvailableSubscription": true}`:                                                         "subscription",
		`{"hasAvailableSubscription": false, "oauthAccount": {"emailAddress": "x@y.com"}}`:           "",
		`{"oauthAccount": {"billingType": "stripe_subscription"}}`:                                   "subscription",
		`{"oauthAccount": {"billingType": "stripe_subscription", "organizationType": "claude_pro"}}`: "pro",
	} {
		var cfg accountConfig
		if err := json.Unmarshal([]byte(body), &cfg); err != nil {
			t.Fatal(err)
		}
		if got := cfg.plan(); got != want {
			t.Errorf("plan(%s) = %q, want %q", body, got, want)
		}
	}
}

func TestApplyUsageResponse_ClampsExpiredBucketToZero(t *testing.T) {
	now := time.Date(2026, 2, 20, 20, 0, 0, 0, time.UTC)
	past := now.Add(-10 * time.Second).Format(time.RFC3339)
	future := now.Add(6 * time.Hour).Format(time.RFC3339)

	snap := core.UsageSnapshot{
		Metrics: make(map[string]core.Metric),
		Resets:  make(map[string]time.Time),
	}
	usage := &usageResponse{
		FiveHour: &usageBucket{
			Utilization: 100,
			ResetsAt:    past,
		},
		SevenDay: &usageBucket{
			Utilization: 88,
			ResetsAt:    future,
		},
	}

	applyUsageResponse(usage, &snap, now)

	fh, ok := snap.Metrics["usage_five_hour"]
	if !ok || fh.Used == nil {
		t.Fatalf("missing usage_five_hour metric")
	}
	if *fh.Used != 0 {
		t.Fatalf("expected usage_five_hour to be clamped to 0, got %.1f", *fh.Used)
	}

	sd, ok := snap.Metrics["usage_seven_day"]
	if !ok || sd.Used == nil {
		t.Fatalf("missing usage_seven_day metric")
	}
	if *sd.Used != 88 {
		t.Fatalf("expected usage_seven_day to stay at 88, got %.1f", *sd.Used)
	}
}

func TestApplyUsageResponse_KeepsFutureBucketValue(t *testing.T) {
	now := time.Date(2026, 2, 20, 20, 0, 0, 0, time.UTC)
	future := now.Add(2 * time.Hour).Format(time.RFC3339)

	snap := core.UsageSnapshot{
		Metrics: make(map[string]core.Metric),
		Resets:  make(map[string]time.Time),
	}
	usage := &usageResponse{
		FiveHour: &usageBucket{
			Utilization: 73,
			ResetsAt:    future,
		},
	}

	applyUsageResponse(usage, &snap, now)

	fh, ok := snap.Metrics["usage_five_hour"]
	if !ok || fh.Used == nil {
		t.Fatalf("missing usage_five_hour metric")
	}
	if *fh.Used != 73 {
		t.Fatalf("expected usage_five_hour to remain 73, got %.1f", *fh.Used)
	}
}

func TestMain(m *testing.M) {
	refreshClaudeCLIFunc = func(_ context.Context) error {
		return errors.New("cli refresh disabled in tests")
	}
	// Never read (or renew) the developer's real agentusage Claude sign-in.
	credsDir, err := os.MkdirTemp("", "claude-code-agent-oauth-")
	if err != nil {
		panic(err)
	}
	agentOAuthCredsPath = func() string { return filepath.Join(credsDir, "credentials.json") }
	code := m.Run()
	_ = os.RemoveAll(credsDir)
	os.Exit(code)
}

func testClaudeAccount(id, accountPath string) core.AccountConfig {
	acct := core.AccountConfig{ID: id}
	if accountPath != "" {
		acct.SetPath("account_config", accountPath)
	}
	return acct
}

func testClaudeAccountWithDir(id, accountPath, claudeDir string) core.AccountConfig {
	acct := testClaudeAccount(id, accountPath)
	acct.SetHint("claude_dir", claudeDir)
	return acct
}
