package copilot

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nurulislamz/agentusage/internal/core"
)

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
	if premium.RemainingPercentage != 47.3 {
		t.Errorf("RemainingPercentage = %f, want 47.3", premium.RemainingPercentage)
	}
	if premium.ResetDate != "2026-03-01T00:00:00Z" {
		t.Errorf("ResetDate = %q, want %q", premium.ResetDate, "2026-03-01T00:00:00Z")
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
