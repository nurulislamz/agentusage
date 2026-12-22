package copilot

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

// Every fetch spawns several subprocesses, so results are reused for a while.
const (
	ttlVersion    = time.Hour
	ttlAuthStatus = 5 * time.Minute
	ttlSnapshot   = 2 * time.Minute // successful snapshots only
)

// cached is a value with the time it was obtained.
type cached[T any] struct {
	value T
	at    time.Time
}

func (c *cached[T]) fresh(ttl time.Duration) bool { return time.Since(c.at) < ttl }
func (c *cached[T]) set(v T)                      { c.value, c.at = v, time.Now() }

type versionInfo struct{ version, source string }

type authStatus struct {
	output string
	ok     bool
}

type Provider struct {
	shared.Base

	mu      sync.Mutex // held for the whole of Fetch; guards the caches
	snap    cached[core.UsageSnapshot]
	version cached[versionInfo]
	auth    cached[authStatus]
}

func New() *Provider {
	return &Provider{
		Base: shared.NewBase(core.ProviderSpec{
			ID: "copilot",
			Info: core.ProviderInfo{
				Name: "GitHub Copilot",
				Capabilities: []string{
					"quota_tracking", "plan_detection", "chat_quota",
					"completions_quota", "org_billing", "rate_limits",
				},
				DocURL: "https://docs.github.com/en/copilot",
			},
			Auth: core.ProviderAuthSpec{
				Type: core.ProviderAuthTypeCLI,
			},
			Setup: core.ProviderSetupSpec{
				Quickstart: []string{
					"Install GitHub CLI and run `gh auth login`.",
					"Ensure Copilot entitlement is enabled for the authenticated account.",
				},
			},
			Dashboard: shared.Dashboard([]string{"chat_quota", "completions_quota", "premium_interactions_quota"}, map[string]string{
				"premium_interactions_quota": "Premium Interactions",
			}),
		}),
	}
}

type ghUser struct {
	Login string `json:"login"`
	Name  string `json:"name"`
	Plan  struct {
		Name string `json:"name"`
	} `json:"plan"`
}

type copilotInternalUser struct {
	AccessTypeSKU         string                `json:"access_type_sku"`
	CopilotPlan           string                `json:"copilot_plan"`
	AssignedDate          string                `json:"assigned_date"`
	ChatEnabled           bool                  `json:"chat_enabled"`
	MCPEnabled            bool                  `json:"is_mcp_enabled"`
	CopilotIgnoreEnabled  bool                  `json:"copilotignore_enabled"`
	CodexAgentEnabled     bool                  `json:"codex_agent_enabled"`
	LimitedUserResetDate  string                `json:"limited_user_reset_date"`
	UsageResetDate        string                `json:"quota_reset_date"`
	UsageResetDateUTC     string                `json:"quota_reset_date_utc"`
	Endpoints             map[string]string     `json:"endpoints"`
	OrganizationLoginList []string              `json:"organization_login_list"`
	OrganizationList      []copilotOrgEntry     `json:"organization_list"`
	UsageSnapshots        copilotUsageSnapshots `json:"quota_snapshots"`
}

type copilotUsageSnapshots struct {
	Chat                *copilotUsageSnapshot `json:"chat"`
	Completions         *copilotUsageSnapshot `json:"completions"`
	PremiumInteractions *copilotUsageSnapshot `json:"premium_interactions"`
}

type copilotUsageSnapshot struct {
	Entitlement      *float64 `json:"entitlement"`
	OveragePermitted *bool    `json:"overage_permitted"`
	PercentRemaining *float64 `json:"percent_remaining"`
	UsageID          string   `json:"quota_id"`
	UsageRemaining   *float64 `json:"quota_remaining"`
	Remaining        *float64 `json:"remaining"`
	Unlimited        bool     `json:"unlimited"`
	TimestampUTC     string   `json:"timestamp_utc"`
}

type copilotOrgEntry struct {
	Login        string `json:"login"`
	IsEnterprise bool   `json:"is_enterprise"`
	CopilotPlan  string `json:"copilot_plan"`
}

type ghRateLimit struct {
	Resources map[string]ghRateLimitResource `json:"resources"`
}

type ghRateLimitResource struct {
	Limit     int   `json:"limit"`
	Remaining int   `json:"remaining"`
	Reset     int64 `json:"reset"`
	Used      int   `json:"used"`
}

type orgBilling struct {
	SeatBreakdown struct {
		Total           int `json:"total"`
		ActiveThisCycle int `json:"active_this_cycle"`
	} `json:"seat_breakdown"`
	PlanType              string `json:"plan_type"`
	SeatManagementSetting string `json:"seat_management_setting"`
	PublicCodeSuggestions string `json:"public_code_suggestions"`
	IDEChat               string `json:"ide_chat"`
	PlatformChat          string `json:"platform_chat"`
	CLI                   string `json:"cli"`
}

type sessionEvent struct {
	Type string `json:"type"`
	Data struct {
		QuotaSnapshots map[string]struct {
			EntitlementRequests float64 `json:"entitlementRequests"`
			UsedRequests        float64 `json:"usedRequests"`
		} `json:"quotaSnapshots"`
	} `json:"data"`
}

// HasChanged reports whether Copilot's local session files have been modified since the given time.
func (p *Provider) HasChanged(acct core.AccountConfig, since time.Time) (bool, error) {
	dir := shared.ConfigDir(acct, ".copilot")
	return dir == "" || shared.AnyPathModifiedAfter([]string{filepath.Join(dir, "session-state")}, since), nil
}

func (p *Provider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.snap.fresh(ttlSnapshot) {
		return p.snap.value, nil
	}

	snap := core.NewUsageSnapshot(p.ID(), acct.ID)
	ghBinary, copilotBinary := resolveCopilotBinaries(acct)
	if ghBinary == "" && copilotBinary == "" {
		snap.Status = core.StatusError
		snap.Message = "neither gh nor copilot binary found in PATH"
		return snap, nil
	}

	version, err := p.detectVersion(ctx, ghBinary, copilotBinary)
	if err != nil {
		snap.Status = core.StatusError
		snap.Message = "copilot command not available"
		snap.Raw["copilot_version_error"] = err.Error()
		return snap, nil
	}
	snap.Raw["copilot_version"] = version.version
	snap.Raw["copilot_version_source"] = version.source

	var auth authStatus
	if ghBinary != "" {
		auth = p.checkAuth(ctx, ghBinary)
		snap.Raw["auth_status"] = strings.TrimSpace(auth.output)
		if !auth.ok {
			snap.Status = core.StatusAuth
			snap.Message = "not authenticated with GitHub"
			return snap, nil
		}
		fetchGitHubData(ctx, ghBinary, &snap)
	} else {
		snap.Raw["auth_status"] = "gh CLI unavailable; skipped GitHub API checks"
	}

	if dir := shared.ConfigDir(acct, ".copilot"); dir != "" {
		readLocalQuotaFallback(dir, &snap)
	}
	resolveStatus(&snap, auth.output)
	if snap.Status == core.StatusOK {
		p.snap.set(snap)
	}
	return snap, nil
}

func (p *Provider) detectVersion(ctx context.Context, ghBinary, copilotBinary string) (versionInfo, error) {
	if p.version.fresh(ttlVersion) {
		return p.version.value, nil
	}
	for _, c := range []struct {
		source, binary string
		args           []string
	}{
		{"gh copilot", ghBinary, []string{"copilot", "--version"}},
		{"copilot", copilotBinary, []string{"--version"}},
	} {
		if c.binary == "" {
			continue
		}
		if out, err := runGH(ctx, c.binary, c.args...); err == nil {
			p.version.set(versionInfo{strings.TrimSpace(out), c.source})
			return p.version.value, nil
		}
	}
	return versionInfo{}, errors.New("failed to resolve a working copilot version command")
}

func (p *Provider) checkAuth(ctx context.Context, ghBinary string) authStatus {
	if !p.auth.fresh(ttlAuthStatus) {
		out, err := runGH(ctx, ghBinary, "auth", "status")
		p.auth.set(authStatus{out, err == nil})
	}
	return p.auth.value
}

// resolveCopilotBinaries finds gh and the standalone copilot CLI; the
// account's configured binary may be either.
func resolveCopilotBinaries(acct core.AccountConfig) (gh, copilot string) {
	configured := strings.TrimSpace(acct.Binary)
	if base := strings.ToLower(filepath.Base(configured)); base == "gh" {
		return lookPath(configured, "gh"), lookPath(acct.Hint("copilot_binary", ""), "copilot")
	}
	return lookPath("gh"), lookPath(configured, acct.Hint("copilot_binary", ""), "copilot")
}

// lookPath is the first of the candidates that can be run, or "".
func lookPath(candidates ...string) string {
	for _, name := range candidates {
		if path, err := exec.LookPath(strings.TrimSpace(name)); err == nil {
			return path
		}
	}
	return ""
}

func resolveStatus(snap *core.UsageSnapshot, authOutput string) {
	if shared.ContainsAny(strings.ToLower(authOutput), "rate limit", "rate_limit") {
		snap.Status = core.StatusLimited
		snap.Message = "rate limited"
		return
	}
	worst := 100.0
	for _, key := range []string{"chat_quota", "completions_quota", "premium_interactions_quota"} {
		if pct := snap.Metrics[key].Percent(); pct >= 0 {
			worst = min(worst, pct)
		}
	}
	switch {
	case worst < 5:
		snap.Status = core.StatusLimited
	case worst < 20:
		snap.Status = core.StatusNearLimit
	default:
		snap.Status = core.StatusOK
	}
	snap.Message = usageStatusMessage(snap)
}

func usageStatusMessage(snap *core.UsageSnapshot) string {
	msg := "Copilot"
	if login := snap.Raw["github_login"]; login != "" {
		msg += " (" + login + ")"
	}
	if plan := cmp.Or(skuLabel(snap.Raw["access_type_sku"]), snap.Raw["copilot_plan"]); plan != "" {
		msg += " · " + plan
	}
	return msg
}

func skuLabel(sku string) string {
	switch {
	case strings.Contains(sku, "free"):
		return "Free"
	case strings.Contains(sku, "pro_plus") || strings.Contains(sku, "pro+"):
		return "Pro+"
	case strings.Contains(sku, "pro"):
		return "Pro"
	case strings.Contains(sku, "business"):
		return "Business"
	case strings.Contains(sku, "enterprise"):
		return "Enterprise"
	default:
		return sku
	}
}

// readLocalQuotaFallback takes the premium request quota from the CLI's
// session logs when the API gave none.
func readLocalQuotaFallback(copilotDir string, snap *core.UsageSnapshot) {
	const key = "premium_interactions_quota"
	if _, exists := snap.Metrics[key]; exists {
		return
	}
	paths, _ := filepath.Glob(filepath.Join(copilotDir, "session-state", "*", "events.jsonl"))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for line := range bytes.Lines(data) {
			var evt sessionEvent
			if !bytes.Contains(line, []byte("quotaSnapshots")) || json.Unmarshal(line, &evt) != nil || evt.Type != "assistant.usage" {
				continue
			}
			if q, ok := evt.Data.QuotaSnapshots["premium_interactions"]; ok {
				remaining := max(q.EntitlementRequests-q.UsedRequests, 0)
				snap.Metrics[key] = core.Metric{Limit: &q.EntitlementRequests, Used: &q.UsedRequests, Remaining: &remaining, Unit: "requests", Window: "billing-cycle"}
			}
		}
	}
}
