package claude_code

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestSanitizeModelName(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"claude-opus-4-6", "claude_opus_4_6"},
		{"claude-opus-4-5-20251101", "claude_opus_4_5_20251101"},
		{"gpt-4.1-mini", "gpt_4_1_mini"},
		{"simple", "simple"},
	}
	for _, tt := range tests {
		got := sanitizeModelName(tt.input)
		if got != tt.expected {
			t.Errorf("sanitizeModelName(%q) = %q, want %q", tt.input, got, tt.expected)
		}
	}
}

func TestProvider_ID(t *testing.T) {
	p := New()
	if p.ID() != "claude_code" {
		t.Errorf("Expected ID 'claude_code', got %q", p.ID())
	}
}

func TestProvider_Describe(t *testing.T) {
	p := New()
	info := p.Describe()
	if info.Name != "Claude Code CLI" {
		t.Errorf("Expected name 'Claude Code CLI', got %q", info.Name)
	}
	if len(info.Capabilities) == 0 {
		t.Error("Expected non-empty capabilities")
	}
}

func TestProvider_Fetch_WithAccountFile(t *testing.T) {
	tmpDir := t.TempDir()
	accountPath := filepath.Join(tmpDir, ".claude.json")
	acctData := `{"hasAvailableSubscription": true, "oauthAccount": {"emailAddress": "test@example.com", "displayName": "Test"}}`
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
	if snap.Raw["account_email"] != "test@example.com" {
		t.Errorf("Expected email 'test@example.com', got %q", snap.Raw["account_email"])
	}
	if snap.Raw["subscription"] != "active" {
		t.Errorf("Expected subscription 'active', got %q", snap.Raw["subscription"])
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

func TestReadAccount_FullDetails(t *testing.T) {
	tmpDir := t.TempDir()
	accountPath := filepath.Join(tmpDir, ".claude.json")

	acctJSON := `{
		"hasAvailableSubscription": true,
		"oauthAccount": {
			"emailAddress": "user@corp.com",
			"displayName": "Test User",
			"billingType": "stripe",
			"hasExtraUsageEnabled": true,
			"organizationUuid": "org-abc123"
		},
		"numStartups": 42,
		"installMethod": "npm"
	}`
	if err := os.WriteFile(accountPath, []byte(acctJSON), 0644); err != nil {
		t.Fatal(err)
	}

	p := New()
	snap := core.UsageSnapshot{
		Metrics: make(map[string]core.Metric),
		Raw:     make(map[string]string),
	}

	err := p.readAccount(accountPath, &snap)
	if err != nil {
		t.Fatalf("readAccount failed: %v", err)
	}

	if snap.Raw["account_email"] != "user@corp.com" {
		t.Errorf("Expected email, got %q", snap.Raw["account_email"])
	}
	if snap.Raw["billing_type"] != "stripe" {
		t.Errorf("Expected billing_type 'stripe', got %q", snap.Raw["billing_type"])
	}
	if snap.Raw["extra_usage_enabled"] != "true" {
		t.Errorf("Expected extra_usage_enabled 'true', got %q", snap.Raw["extra_usage_enabled"])
	}
	if snap.Raw["subscription"] != "active" {
		t.Errorf("Expected subscription 'active', got %q", snap.Raw["subscription"])
	}
	if snap.Raw["num_startups"] != "42" {
		t.Errorf("Expected num_startups '42', got %q", snap.Raw["num_startups"])
	}
	if snap.Raw["install_method"] != "npm" {
		t.Errorf("Expected install_method 'npm', got %q", snap.Raw["install_method"])
	}
}

func TestReadAccount_PlanType(t *testing.T) {
	cases := []struct {
		name             string
		acctJSON         string
		wantSubscription string
		wantPlanType     string // empty means "must not be set"
	}{
		{
			name: "stripe subscription emits plan_type=pro",
			acctJSON: `{
				"hasAvailableSubscription": true,
				"oauthAccount": {"billingType": "stripe"}
			}`,
			wantSubscription: "active",
			wantPlanType:     "pro",
		},
		{
			name: "non-stripe subscription emits plan_type=subscription",
			acctJSON: `{
				"hasAvailableSubscription": true,
				"oauthAccount": {"billingType": "manual"}
			}`,
			wantSubscription: "active",
			wantPlanType:     "subscription",
		},
		{
			name: "subscription without oauthAccount emits plan_type=subscription",
			acctJSON: `{
				"hasAvailableSubscription": true
			}`,
			wantSubscription: "active",
			wantPlanType:     "subscription",
		},
		{
			name: "no subscription does not emit plan_type",
			acctJSON: `{
				"hasAvailableSubscription": false,
				"oauthAccount": {"emailAddress": "x@y.com"}
			}`,
			wantSubscription: "none",
			wantPlanType:     "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			accountPath := filepath.Join(tmpDir, ".claude.json")
			if err := os.WriteFile(accountPath, []byte(tc.acctJSON), 0644); err != nil {
				t.Fatal(err)
			}

			p := New()
			snap := core.UsageSnapshot{
				Metrics: make(map[string]core.Metric),
				Raw:     make(map[string]string),
			}
			if err := p.readAccount(accountPath, &snap); err != nil {
				t.Fatalf("readAccount failed: %v", err)
			}
			if snap.Raw["subscription"] != tc.wantSubscription {
				t.Errorf("subscription=%q want %q", snap.Raw["subscription"], tc.wantSubscription)
			}
			got, present := snap.Raw["plan_type"]
			if tc.wantPlanType == "" {
				if present {
					t.Errorf("expected plan_type to be unset, got %q", got)
				}
				return
			}
			if got != tc.wantPlanType {
				t.Errorf("plan_type=%q want %q", got, tc.wantPlanType)
			}
		})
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

func TestSubscriptionPlan(t *testing.T) {
	tests := []struct {
		name string
		acct accountConfig
		want string
	}{
		{"current pro", accountConfig{OAuthAccount: &oauthAcct{OrganizationType: "claude_pro", BillingType: "stripe_subscription"}}, "pro"},
		{"current max", accountConfig{OAuthAccount: &oauthAcct{OrganizationType: "claude_max"}}, "max"},
		{"billing only", accountConfig{OAuthAccount: &oauthAcct{BillingType: "stripe_subscription"}}, "subscription"},
		{"legacy flag stripe", accountConfig{HasAvailableSubscription: true, OAuthAccount: &oauthAcct{BillingType: "stripe"}}, "pro"},
		{"legacy flag other", accountConfig{HasAvailableSubscription: true}, "subscription"},
		{"api key user", accountConfig{OAuthAccount: &oauthAcct{}}, ""},
		{"empty", accountConfig{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := subscriptionPlan(tt.acct); got != tt.want {
				t.Fatalf("subscriptionPlan() = %q, want %q", got, tt.want)
			}
		})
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
