package copilot

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func float64Ptr(v float64) *float64 { return &v }

func TestSKULabel(t *testing.T) {
	tests := []struct {
		sku  string
		want string
	}{
		{"free_limited_copilot", "Free"},
		{"copilot_pro", "Pro"},
		{"copilot_pro_plus", "Pro+"},
		{"copilot_business", "Business"},
		{"copilot_enterprise", "Enterprise"},
		{"unknown_sku", "unknown_sku"},
	}
	for _, tt := range tests {
		got := skuLabel(tt.sku)
		if got != tt.want {
			t.Errorf("skuLabel(%q) = %q, want %q", tt.sku, got, tt.want)
		}
	}
}

func TestProviderID(t *testing.T) {
	p := New()
	if p.ID() != "copilot" {
		t.Errorf("ID() = %q, want %q", p.ID(), "copilot")
	}
}

func TestProviderDescribe(t *testing.T) {
	p := New()
	info := p.Describe()
	if info.Name != "GitHub Copilot" {
		t.Errorf("Name = %q, want %q", info.Name, "GitHub Copilot")
	}
	if len(info.Capabilities) == 0 {
		t.Error("expected non-empty Capabilities")
	}
}

func TestCopilotInternalUserParsing(t *testing.T) {
	body := `{
		"login": "testuser",
		"access_type_sku": "free_limited_copilot",
		"copilot_plan": "individual",
		"assigned_date": "2025-03-17T12:42:49+01:00",
		"chat_enabled": true,
		"is_mcp_enabled": true,
		"copilotignore_enabled": false,
		"restricted_telemetry": true,
		"can_signup_for_limited": false,
		"limited_user_subscribed_day": 17,
		"limited_user_reset_date": "2026-03-17",
		"endpoints": {
			"api": "https://api.individual.githubcopilot.com",
			"proxy": "https://proxy.individual.githubcopilot.com"
		},
		"organization_login_list": ["myorg"],
		"organization_list": [
			{"login": "myorg", "is_enterprise": false, "copilot_plan": "business"}
		],
		"limited_user_quotas": {
			"chat": 470,
			"completions": 3900
		},
		"monthly_quotas": {
			"chat": 500,
			"completions": 4000
		}
	}`

	var cu copilotInternalUser
	if err := unmarshalJSON(body, &cu); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}

	if cu.AccessTypeSKU != "free_limited_copilot" {
		t.Errorf("AccessTypeSKU = %q", cu.AccessTypeSKU)
	}
	if cu.CopilotPlan != "individual" {
		t.Errorf("CopilotPlan = %q", cu.CopilotPlan)
	}
	if !cu.ChatEnabled {
		t.Error("ChatEnabled should be true")
	}
	if !cu.MCPEnabled {
		t.Error("MCPEnabled should be true")
	}
	if cu.CopilotIgnoreEnabled {
		t.Error("CopilotIgnoreEnabled should be false")
	}
	if cu.LimitedUserResetDate != "2026-03-17" {
		t.Errorf("LimitedUserResetDate = %q", cu.LimitedUserResetDate)
	}
	if len(cu.OrganizationLoginList) != 1 || cu.OrganizationLoginList[0] != "myorg" {
		t.Errorf("OrganizationLoginList = %v", cu.OrganizationLoginList)
	}
	if len(cu.OrganizationList) != 1 || cu.OrganizationList[0].Login != "myorg" {
		t.Errorf("OrganizationList = %v", cu.OrganizationList)
	}
	if cu.Endpoints["api"] != "https://api.individual.githubcopilot.com" {
		t.Errorf("Endpoints[api] = %q", cu.Endpoints["api"])
	}
}

func TestCopilotInternalUserParsing_UsageSnapshots(t *testing.T) {
	body := `{
		"login": "testuser",
		"access_type_sku": "free_limited_copilot",
		"copilot_plan": "individual",
		"quota_reset_date_utc": "2026-03-17T00:00:00Z",
		"quota_snapshots": {
			"chat": {
				"entitlement": 500,
				"quota_remaining": 470,
				"percent_remaining": 94,
				"quota_id": "chat",
				"timestamp_utc": "2026-02-21T00:00:00Z"
			},
			"completions": {
				"entitlement": 4000,
				"quota_remaining": 3900,
				"quota_id": "completions"
			},
			"premium_interactions": {
				"entitlement": 50,
				"remaining": 45,
				"quota_id": "premium"
			}
		}
	}`

	var cu copilotInternalUser
	if err := unmarshalJSON(body, &cu); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}

	if cu.UsageSnapshots == nil || cu.UsageSnapshots.Chat == nil {
		t.Fatal("expected chat quota snapshot")
	}
	if cu.UsageSnapshots.Chat.Entitlement == nil || *cu.UsageSnapshots.Chat.Entitlement != 500 {
		t.Fatalf("chat entitlement = %v, want 500", cu.UsageSnapshots.Chat.Entitlement)
	}
	if cu.UsageSnapshots.PremiumInteractions == nil || cu.UsageSnapshots.PremiumInteractions.Remaining == nil || *cu.UsageSnapshots.PremiumInteractions.Remaining != 45 {
		t.Fatalf("premium remaining = %v, want 45", cu.UsageSnapshots.PremiumInteractions)
	}
}

func TestApplyCopilotInternalUser_UsageSnapshotMetrics(t *testing.T) {
	p := New()
	cu := &copilotInternalUser{
		AccessTypeSKU:     "free_limited_copilot",
		CopilotPlan:       "individual",
		UsageResetDateUTC: "2026-03-17T00:00:00Z",
		UsageSnapshots: &copilotUsageSnapshots{
			Chat: &copilotUsageSnapshot{
				Entitlement:    float64Ptr(500),
				UsageRemaining: float64Ptr(470),
				UsageID:        "chat",
			},
			Completions: &copilotUsageSnapshot{
				Entitlement:    float64Ptr(4000),
				UsageRemaining: float64Ptr(3900),
				UsageID:        "completions",
			},
			PremiumInteractions: &copilotUsageSnapshot{
				Entitlement:      float64Ptr(50),
				Remaining:        float64Ptr(45),
				UsageID:          "premium",
				TimestampUTC:     "2026-02-21T00:00:00Z",
				OveragePermitted: boolPtr(true),
			},
		},
	}

	snap := &core.UsageSnapshot{
		Metrics: make(map[string]core.Metric),
		Resets:  make(map[string]time.Time),
		Raw:     make(map[string]string),
	}
	p.applyCopilotInternalUser(cu, snap)

	if m, ok := snap.Metrics["chat_quota"]; !ok || m.Used == nil || *m.Used != 30 {
		t.Fatalf("chat_quota used = %v, want 30", m.Used)
	}
	if m, ok := snap.Metrics["completions_quota"]; !ok || m.Remaining == nil || *m.Remaining != 3900 {
		t.Fatalf("completions_quota remaining = %v, want 3900", m.Remaining)
	}
	if m, ok := snap.Metrics["premium_interactions_quota"]; !ok || m.Limit == nil || *m.Limit != 50 {
		t.Fatalf("premium_interactions_quota limit = %v, want 50", m.Limit)
	}
	if _, ok := snap.Resets["quota_reset"]; !ok {
		t.Fatal("expected quota_reset")
	}
	if got := snap.Raw["premium_interactions_quota_overage_permitted"]; got != "true" {
		t.Fatalf("premium overage raw = %q, want true", got)
	}
}

func TestRateLimitParsing(t *testing.T) {
	body := `{
		"resources": {
			"core": {"limit": 5000, "remaining": 4990, "reset": 1740000000, "used": 10},
			"search": {"limit": 30, "remaining": 28, "reset": 1740000060, "used": 2},
			"graphql": {"limit": 5000, "remaining": 5000, "reset": 1740000000, "used": 0}
		}
	}`

	var rl ghRateLimit
	if err := unmarshalJSON(body, &rl); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}

	core := rl.Resources["core"]
	if core.Limit != 5000 {
		t.Errorf("core.Limit = %d, want 5000", core.Limit)
	}
	if core.Remaining != 4990 {
		t.Errorf("core.Remaining = %d, want 4990", core.Remaining)
	}
	if core.Used != 10 {
		t.Errorf("core.Used = %d, want 10", core.Used)
	}

	search := rl.Resources["search"]
	if search.Limit != 30 {
		t.Errorf("search.Limit = %d, want 30", search.Limit)
	}
}

func TestOrgBillingParsing(t *testing.T) {
	body := `{
		"seat_breakdown": {
			"total": 25,
			"added_this_cycle": 2,
			"pending_cancellation": 1,
			"pending_invitation": 3,
			"active_this_cycle": 20,
			"inactive_this_cycle": 5
		},
		"plan_type": "business",
		"seat_management_setting": "assign_selected",
		"public_code_suggestions": "block",
		"ide_chat": "enabled",
		"platform_chat": "enabled",
		"cli": "enabled"
	}`

	var billing orgBilling
	if err := unmarshalJSON(body, &billing); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}

	if billing.PlanType != "business" {
		t.Errorf("PlanType = %q", billing.PlanType)
	}
	if billing.SeatBreakdown.Total != 25 {
		t.Errorf("Total seats = %d, want 25", billing.SeatBreakdown.Total)
	}
	if billing.SeatBreakdown.ActiveThisCycle != 20 {
		t.Errorf("ActiveThisCycle = %d, want 20", billing.SeatBreakdown.ActiveThisCycle)
	}
	if billing.IDEChat != "enabled" {
		t.Errorf("IDEChat = %q", billing.IDEChat)
	}
}

func TestSessionEventParsing(t *testing.T) {
	body := `{
		"type": "user.message",
		"id": "abc-123",
		"timestamp": "2026-02-20T01:07:59.350Z",
		"data": {"content": "hello"}
	}`

	var evt sessionEvent
	if err := unmarshalJSON(body, &evt); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}

	if evt.Type != "user.message" {
		t.Errorf("Type = %q", evt.Type)
	}
}

func TestParseCopilotTime(t *testing.T) {
	tests := []struct {
		input string
		year  int
	}{
		{"2026-02-20T01:07:59Z", 2026},
		{"2026-02-20T01:07:59.350Z", 2026},
		{"2026-02-20T01:07:59+01:00", 2026},
		{"2026-03-17", 2026},
		{"", 0},
		{"garbage", 0},
	}
	for _, tt := range tests {
		got := parseCopilotTime(tt.input)
		if tt.year == 0 && !got.IsZero() {
			t.Errorf("parseCopilotTime(%q) should be zero", tt.input)
		}
		if tt.year != 0 && got.Year() != tt.year {
			t.Errorf("parseCopilotTime(%q).Year() = %d, want %d", tt.input, got.Year(), tt.year)
		}
	}
}

func TestUsageStatusMessage(t *testing.T) {
	tests := []struct {
		name string
		raw  map[string]string
		want string
	}{
		{
			"with login and sku",
			map[string]string{"github_login": "user1", "access_type_sku": "free_limited_copilot"},
			"Copilot (user1) · Free",
		},
		{
			"with login and plan only",
			map[string]string{"github_login": "user1", "copilot_plan": "individual"},
			"Copilot (user1) · individual",
		},
		{
			"no login",
			map[string]string{"access_type_sku": "copilot_pro"},
			"Copilot · Pro",
		},
		{
			"minimal",
			map[string]string{},
			"Copilot",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snap := &core.UsageSnapshot{Raw: tt.raw}
			got := usageStatusMessage(snap)
			if got != tt.want {
				t.Errorf("usageStatusMessage() = %q, want %q", got, tt.want)
			}
		})
	}
}

func testCopilotAccount(binary, configDir, copilotBinary string) core.AccountConfig {
	acct := core.AccountConfig{
		ID:       "copilot",
		Provider: "copilot",
		Auth:     "cli",
		Binary:   binary,
	}
	if configDir == "" && copilotBinary == "" {
		return acct
	}
	acct.RuntimeHints = map[string]string{}
	if configDir != "" {
		acct.RuntimeHints["config_dir"] = configDir
		acct.SetHint("config_dir", configDir)
	}
	if copilotBinary != "" {
		acct.RuntimeHints["copilot_binary"] = copilotBinary
		acct.SetHint("copilot_binary", copilotBinary)
	}
	return acct
}

func TestAssistantUsageDataParsing(t *testing.T) {
	body := `{
		"quotaSnapshots": {
			"premium_interactions": {
				"entitlementRequests": 300,
				"usedRequests": 158,
				"remainingPercentage": 47.3,
				"resetDate": "2026-03-01T00:00:00Z"
			}
		}
	}`

	var usage assistantUsageData
	if err := unmarshalJSON(body, &usage); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}

	if len(usage.QuotaSnapshots) != 1 {
		t.Fatalf("expected 1 quota snapshot, got %d", len(usage.QuotaSnapshots))
	}
	premium := usage.QuotaSnapshots["premium_interactions"]
	if premium.EntitlementRequests != 300 {
		t.Errorf("EntitlementRequests = %d, want 300", premium.EntitlementRequests)
	}
	if premium.UsedRequests != 158 {
		t.Errorf("UsedRequests = %d, want 158", premium.UsedRequests)
	}
}

func TestReadLocalQuotaFallback_SetsWhenMissing(t *testing.T) {
	p := New()
	copilotDir := filepath.Join(t.TempDir(), ".copilot")
	sessDir := filepath.Join(copilotDir, "session-state", "s1")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatalf("mkdir session dir: %v", err)
	}
	events := strings.Join([]string{
		`{"type":"assistant.usage","timestamp":"2026-02-25T10:05:00Z","data":{"quotaSnapshots":{"premium_interactions":{"entitlementRequests":300,"usedRequests":150,"remainingPercentage":50.0}}}}`,
		`{"type":"assistant.usage","timestamp":"2026-02-25T10:10:00Z","data":{"quotaSnapshots":{"premium_interactions":{"entitlementRequests":300,"usedRequests":158,"remainingPercentage":47.3}}}}`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(sessDir, "events.jsonl"), []byte(events), 0o644); err != nil {
		t.Fatalf("write events: %v", err)
	}

	snap := &core.UsageSnapshot{
		Metrics: make(map[string]core.Metric),
		Raw:     make(map[string]string),
	}
	p.readLocalQuotaFallback(copilotDir, snap)

	m, ok := snap.Metrics["premium_interactions_quota"]
	if !ok {
		t.Fatal("expected premium_interactions_quota metric from fallback")
	}
	if m.Limit == nil || *m.Limit != 300 || m.Used == nil || *m.Used != 158 || m.Remaining == nil || *m.Remaining != 142 {
		t.Fatalf("unexpected metric: %+v", m)
	}
}

func TestReadLocalQuotaFallback_DoesNotOverrideAPI(t *testing.T) {
	p := New()
	copilotDir := filepath.Join(t.TempDir(), ".copilot")
	sessDir := filepath.Join(copilotDir, "session-state", "s1")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatalf("mkdir session dir: %v", err)
	}
	events := `{"type":"assistant.usage","timestamp":"2026-02-25T10:10:00Z","data":{"quotaSnapshots":{"premium_interactions":{"entitlementRequests":300,"usedRequests":158}}}}`
	if err := os.WriteFile(filepath.Join(sessDir, "events.jsonl"), []byte(events), 0o644); err != nil {
		t.Fatalf("write events: %v", err)
	}

	snap := &core.UsageSnapshot{
		Metrics: map[string]core.Metric{
			"premium_interactions_quota": {
				Limit:     core.Float64Ptr(50),
				Used:      core.Float64Ptr(5),
				Remaining: core.Float64Ptr(45),
				Unit:      "requests",
				Window:    "month",
			},
		},
		Raw: make(map[string]string),
	}
	p.readLocalQuotaFallback(copilotDir, snap)

	m := snap.Metrics["premium_interactions_quota"]
	if m.Limit == nil || *m.Limit != 50 || m.Used == nil || *m.Used != 5 {
		t.Fatalf("fallback overwrote API metric: %+v", m)
	}
}

func TestDetectCopilotVersion_FallbackToStandalone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses shell scripts")
	}

	tmp := t.TempDir()
	ghBin := writeTestExe(t, tmp, "gh", `
if [ "$1" = "copilot" ] && [ "$2" = "--version" ]; then
  echo "gh: unknown command copilot" >&2
  exit 1
fi
exit 1
`)
	copilotBin := writeTestExe(t, tmp, "copilot", `
if [ "$1" = "--version" ]; then
  echo "copilot 1.2.3"
  exit 0
fi
exit 1
`)

	version, source, err := detectCopilotVersion(context.Background(), ghBin, copilotBin)
	if err != nil {
		t.Fatalf("detectCopilotVersion() error: %v", err)
	}
	if version != "copilot 1.2.3" {
		t.Fatalf("version = %q, want %q", version, "copilot 1.2.3")
	}
	if source != "copilot" {
		t.Fatalf("source = %q, want %q", source, "copilot")
	}
}

func TestFetch_FallsBackToStandaloneCopilotWhenGHCopilotUnavailable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses shell scripts")
	}

	tmp := t.TempDir()
	configDir := filepath.Join(t.TempDir(), ".copilot")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}

	ghBin := writeTestExe(t, tmp, "gh", `
if [ "$1" = "copilot" ] && [ "$2" = "--version" ]; then
  echo "gh: unknown command copilot" >&2
  exit 1
fi
if [ "$1" = "auth" ] && [ "$2" = "status" ]; then
  echo "Logged in to github.com as octocat"
  exit 0
fi
if [ "$1" = "api" ]; then
  endpoint=""
  for arg in "$@"; do endpoint="$arg"; done
  case "$endpoint" in
    "/user")
      echo '{"login":"octocat","name":"Octo Cat","plan":{"name":"free"}}'
      exit 0
      ;;
    "/copilot_internal/user")
      echo '{"login":"octocat","access_type_sku":"copilot_pro","copilot_plan":"individual","chat_enabled":true,"is_mcp_enabled":false,"organization_login_list":[],"organization_list":[]}'
      exit 0
      ;;
    "/rate_limit")
      echo '{"resources":{"core":{"limit":5000,"remaining":4999,"reset":2000000000,"used":1}}}'
      exit 0
      ;;
  esac
fi
echo "unsupported gh args: $*" >&2
exit 1
`)

	copilotBin := writeTestExe(t, tmp, "copilot", `
if [ "$1" = "--version" ]; then
  echo "copilot 1.2.3"
  exit 0
fi
exit 1
`)

	p := New()
	snap, err := p.Fetch(context.Background(), testCopilotAccount(ghBin, configDir, copilotBin))
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}
	if snap.Status == core.StatusError || snap.Status == core.StatusAuth {
		t.Fatalf("Status = %q, want non-error/auth fallback", snap.Status)
	}
	if snap.Raw["copilot_version"] != "copilot 1.2.3" {
		t.Fatalf("copilot_version = %q, want %q", snap.Raw["copilot_version"], "copilot 1.2.3")
	}
	if snap.Raw["copilot_version_source"] != "copilot" {
		t.Fatalf("copilot_version_source = %q, want %q", snap.Raw["copilot_version_source"], "copilot")
	}
	if !strings.Contains(snap.Raw["auth_status"], "Logged in") {
		t.Fatalf("auth_status = %q, want GitHub auth output", snap.Raw["auth_status"])
	}
	if snap.Raw["github_login"] != "octocat" {
		t.Fatalf("github_login = %q, want %q", snap.Raw["github_login"], "octocat")
	}
}

func TestFetch_StandaloneCopilotWithoutGH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses shell scripts")
	}

	tmp := t.TempDir()
	configDir := filepath.Join(t.TempDir(), ".copilot")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}

	copilotBin := writeTestExe(t, tmp, "copilot", `
if [ "$1" = "--version" ]; then
  echo "copilot 2.0.0"
  exit 0
fi
exit 1
`)
	t.Setenv("PATH", tmp)

	p := New()
	snap, err := p.Fetch(context.Background(), testCopilotAccount(copilotBin, configDir, ""))
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}
	if snap.Status != core.StatusOK {
		t.Fatalf("Status = %q, want %q", snap.Status, core.StatusOK)
	}
	if snap.Raw["copilot_version"] != "copilot 2.0.0" {
		t.Fatalf("copilot_version = %q, want %q", snap.Raw["copilot_version"], "copilot 2.0.0")
	}
	if snap.Raw["copilot_version_source"] != "copilot" {
		t.Fatalf("copilot_version_source = %q, want %q", snap.Raw["copilot_version_source"], "copilot")
	}
	if !strings.Contains(snap.Raw["auth_status"], "skipped GitHub API checks") {
		t.Fatalf("auth_status = %q, want skipped GH API message", snap.Raw["auth_status"])
	}
}

func writeTestExe(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\n" + strings.TrimSpace(body) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write executable %s: %v", name, err)
	}
	return path
}

func unmarshalJSON(s string, v interface{}) error {
	return json.Unmarshal([]byte(s), v)
}

func boolPtr(v bool) *bool { return &v }
