package copilot

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

// Default TTLs for the tiered cache. Binary paths and versions change rarely,
// so they use long TTLs.  The full snapshot uses a shorter TTL to keep data
// reasonably fresh while eliminating most subprocess spawns.
const (
	ttlBinaryResolution = 1 * time.Hour
	ttlVersion          = 1 * time.Hour
	ttlAuthStatus       = 5 * time.Minute
	ttlSnapshot         = 2 * time.Minute
)

// copilotAPICache holds cached results from CLI subprocess calls and API
// responses.  All fields are protected by Provider.cacheMu.
type copilotAPICache struct {
	// Binary resolution (1 hour TTL)
	ghBinary         string
	copilotBinary    string
	binaryResolvedAt time.Time

	// Version detection (1 hour TTL)
	version          string
	versionSource    string
	versionFetchedAt time.Time

	// Auth status (5 min TTL)
	authOK        bool
	authOutput    string
	authFetchedAt time.Time

	// Full snapshot cache for quick return (2 min TTL)
	lastSnap   core.UsageSnapshot
	lastSnapAt time.Time
}

type Provider struct {
	shared.Base

	cacheMu  sync.Mutex
	apiCache *copilotAPICache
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
	AccessTypeSKU         string            `json:"access_type_sku"`
	CopilotPlan           string            `json:"copilot_plan"`
	AssignedDate          string            `json:"assigned_date"`
	ChatEnabled           bool              `json:"chat_enabled"`
	MCPEnabled            bool              `json:"is_mcp_enabled"`
	CopilotIgnoreEnabled  bool              `json:"copilotignore_enabled"`
	CodexAgentEnabled     bool              `json:"codex_agent_enabled"`
	LimitedUserResetDate  string            `json:"limited_user_reset_date"`
	UsageResetDate        string            `json:"quota_reset_date"`
	UsageResetDateUTC     string            `json:"quota_reset_date_utc"`
	Endpoints             map[string]string `json:"endpoints"`
	OrganizationLoginList []string          `json:"organization_login_list"`

	UsageSnapshots *copilotUsageSnapshots `json:"quota_snapshots"`

	OrganizationList []copilotOrgEntry `json:"organization_list"`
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
	Unlimited        *bool    `json:"unlimited"`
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
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// HasChanged reports whether Copilot's local session files have been modified since the given time.
func (p *Provider) HasChanged(acct core.AccountConfig, since time.Time) (bool, error) {
	configDir := acct.Hint("config_dir", "")
	if configDir == "" {
		if home, _ := os.UserHomeDir(); home != "" {
			configDir = filepath.Join(home, ".copilot")
		}
	}
	if configDir == "" {
		return true, nil
	}
	return shared.AnyPathModifiedAfter([]string{
		filepath.Join(configDir, "session-state"),
	}, since), nil
}

func (p *Provider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	// Fast path: return cached snapshot if still fresh and successful.
	p.cacheMu.Lock()
	if p.apiCache != nil && time.Since(p.apiCache.lastSnapAt) < ttlSnapshot && p.apiCache.lastSnap.Status == core.StatusOK {
		snap := p.apiCache.lastSnap
		p.cacheMu.Unlock()
		return snap, nil
	}
	p.cacheMu.Unlock()

	ghBinary, copilotBinary := p.resolveAndCacheBinaries(acct)
	if ghBinary == "" && copilotBinary == "" {
		return core.UsageSnapshot{
			ProviderID: p.ID(),
			AccountID:  acct.ID,
			Timestamp:  time.Now(),
			Status:     core.StatusError,
			Message:    "neither gh nor copilot binary found in PATH",
		}, nil
	}

	snap := core.UsageSnapshot{
		ProviderID: p.ID(),
		AccountID:  acct.ID,
		Timestamp:  time.Now(),
		Metrics:    make(map[string]core.Metric),
		Resets:     make(map[string]time.Time),
		Raw:        make(map[string]string),
	}

	version, versionSource, err := p.detectAndCacheVersion(ctx, ghBinary, copilotBinary)
	if err != nil {
		snap.Status = core.StatusError
		snap.Message = "copilot command not available"
		if errMsg := strings.TrimSpace(err.Error()); errMsg != "" {
			snap.Raw["copilot_version_error"] = errMsg
		}
		return snap, nil
	}
	snap.Raw["copilot_version"] = version
	snap.Raw["copilot_version_source"] = versionSource

	authOutput := ""
	if ghBinary != "" {
		authOut, authOK := p.checkAndCacheAuth(ctx, ghBinary)
		authOutput = authOut
		snap.Raw["auth_status"] = strings.TrimSpace(authOutput)

		if !authOK {
			snap.Status = core.StatusAuth
			snap.Message = "not authenticated with GitHub"
			return snap, nil
		}

		p.fetchUserInfo(ctx, ghBinary, &snap)

		p.fetchCopilotInternalUser(ctx, ghBinary, &snap)

		p.fetchRateLimits(ctx, ghBinary, &snap)

		p.fetchOrgData(ctx, ghBinary, &snap)
	} else {
		snap.Raw["auth_status"] = "gh CLI unavailable; skipped GitHub API checks"
	}

	p.fetchLocalData(acct, &snap)

	p.resolveStatus(&snap, authOutput)

	// Cache successful snapshots for quick return on subsequent polls.
	if snap.Status == core.StatusOK {
		p.cacheMu.Lock()
		if p.apiCache == nil {
			p.apiCache = &copilotAPICache{}
		}
		p.apiCache.lastSnap = snap
		p.apiCache.lastSnapAt = time.Now()
		p.cacheMu.Unlock()
	}

	return snap, nil
}

// resolveAndCacheBinaries returns cached binary paths if the TTL has not expired,
// otherwise resolves them fresh and caches the result.
func (p *Provider) resolveAndCacheBinaries(acct core.AccountConfig) (string, string) {
	p.cacheMu.Lock()
	defer p.cacheMu.Unlock()

	if p.apiCache != nil && !p.apiCache.binaryResolvedAt.IsZero() && time.Since(p.apiCache.binaryResolvedAt) < ttlBinaryResolution {
		return p.apiCache.ghBinary, p.apiCache.copilotBinary
	}

	configuredBinary := strings.TrimSpace(acct.Binary)
	if configuredBinary == "" {
		configuredBinary = "gh"
	}
	gh, copilot := resolveCopilotBinaries(configuredBinary, acct)

	if p.apiCache == nil {
		p.apiCache = &copilotAPICache{}
	}
	p.apiCache.ghBinary = gh
	p.apiCache.copilotBinary = copilot
	p.apiCache.binaryResolvedAt = time.Now()
	return gh, copilot
}

// detectAndCacheVersion returns cached version info if the TTL has not expired,
// otherwise runs the version command and caches the result.
func (p *Provider) detectAndCacheVersion(ctx context.Context, ghBinary, copilotBinary string) (string, string, error) {
	p.cacheMu.Lock()
	if p.apiCache != nil && p.apiCache.version != "" && time.Since(p.apiCache.versionFetchedAt) < ttlVersion {
		v, src := p.apiCache.version, p.apiCache.versionSource
		p.cacheMu.Unlock()
		return v, src, nil
	}
	p.cacheMu.Unlock()

	version, source, err := detectCopilotVersion(ctx, ghBinary, copilotBinary)
	if err != nil {
		return "", "", err
	}

	p.cacheMu.Lock()
	if p.apiCache == nil {
		p.apiCache = &copilotAPICache{}
	}
	p.apiCache.version = version
	p.apiCache.versionSource = source
	p.apiCache.versionFetchedAt = time.Now()
	p.cacheMu.Unlock()

	return version, source, nil
}

// checkAndCacheAuth returns cached auth status if the TTL has not expired,
// otherwise runs `gh auth status` and caches the result.
func (p *Provider) checkAndCacheAuth(ctx context.Context, ghBinary string) (string, bool) {
	p.cacheMu.Lock()
	if p.apiCache != nil && !p.apiCache.authFetchedAt.IsZero() && time.Since(p.apiCache.authFetchedAt) < ttlAuthStatus {
		out, ok := p.apiCache.authOutput, p.apiCache.authOK
		p.cacheMu.Unlock()
		return out, ok
	}
	p.cacheMu.Unlock()

	authOut, authErr := runGH(ctx, ghBinary, "auth", "status")
	authOK := authErr == nil

	p.cacheMu.Lock()
	if p.apiCache == nil {
		p.apiCache = &copilotAPICache{}
	}
	p.apiCache.authOutput = authOut
	p.apiCache.authOK = authOK
	p.apiCache.authFetchedAt = time.Now()
	p.cacheMu.Unlock()

	return authOut, authOK
}

func resolveCopilotBinaries(configuredBinary string, acct core.AccountConfig) (string, string) {
	ghBinary := ""
	copilotBinary := ""

	if isGHCliBinary(configuredBinary) {
		ghBinary = resolveBinaryPath(configuredBinary)
	} else {
		copilotBinary = resolveBinaryPath(configuredBinary)
	}

	if ghBinary == "" {
		ghBinary = resolveBinaryPath("gh")
	}

	if copilotBinary == "" {
		copilotBinary = resolveBinaryPath(acct.Hint("copilot_binary", ""))
	}
	if copilotBinary == "" {
		copilotBinary = resolveBinaryPath("copilot")
	}

	return ghBinary, copilotBinary
}

func isGHCliBinary(binary string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(binary)))
	return base == "gh" || base == "gh.exe"
}

func resolveBinaryPath(binary string) string {
	binary = strings.TrimSpace(binary)
	if binary == "" {
		return ""
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return ""
	}
	return path
}

func detectCopilotVersion(ctx context.Context, ghBinary, copilotBinary string) (string, string, error) {
	if ghBinary != "" {
		if out, err := runGH(ctx, ghBinary, "copilot", "--version"); err == nil {
			return strings.TrimSpace(out), "gh copilot", nil
		}
	}

	if copilotBinary != "" {
		if out, err := runGH(ctx, copilotBinary, "--version"); err == nil {
			return strings.TrimSpace(out), "copilot", nil
		}
	}

	return "", "", fmt.Errorf("failed to resolve a working copilot version command")
}

func (p *Provider) fetchLocalData(acct core.AccountConfig, snap *core.UsageSnapshot) {
	if dir := strings.TrimSpace(acct.Hint("config_dir", "")); dir != "" {
		p.readLocalQuotaFallback(dir, snap)
		return
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	p.readLocalQuotaFallback(filepath.Join(home, ".copilot"), snap)
}

func (p *Provider) resolveStatus(snap *core.UsageSnapshot, authOutput string) {
	lower := strings.ToLower(authOutput)
	if strings.Contains(lower, "rate limit") || strings.Contains(lower, "rate_limit") {
		snap.Status = core.StatusLimited
		snap.Message = "rate limited"
		return
	}

	for key, m := range snap.Metrics {
		pct := m.Percent()
		isUsageMetric := key == "chat_quota" || key == "completions_quota" || key == "premium_interactions_quota"
		if pct >= 0 && pct < 5 && isUsageMetric {
			snap.Status = core.StatusLimited
			snap.Message = usageStatusMessage(snap)
			return
		}
		if pct >= 0 && pct < 20 && isUsageMetric {
			snap.Status = core.StatusNearLimit
			snap.Message = usageStatusMessage(snap)
			return
		}
	}

	if snap.Status == "" {
		snap.Status = core.StatusOK
		snap.Message = usageStatusMessage(snap)
	}
}

func usageStatusMessage(snap *core.UsageSnapshot) string {
	parts := []string{}

	login := snap.Raw["github_login"]
	if login != "" {
		parts = append(parts, fmt.Sprintf("Copilot (%s)", login))
	} else {
		parts = append(parts, "Copilot")
	}

	sku := snap.Raw["access_type_sku"]
	plan := snap.Raw["copilot_plan"]
	if sku != "" {
		parts = append(parts, skuLabel(sku))
	} else if plan != "" {
		parts = append(parts, plan)
	}

	return strings.Join(parts, " · ")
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

func firstNonNilFloat(values ...*float64) *float64 {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

func firstFloat(v *float64) float64 {
	if v == nil {
		return -1
	}
	return *v
}

func clampPercent(v float64) float64 {
	if v < 0 {
		return -1
	}
	if v > 100 {
		return 100
	}
	return v
}

func (p *Provider) readLocalQuotaFallback(copilotDir string, snap *core.UsageSnapshot) {
	if _, exists := snap.Metrics["premium_interactions_quota"]; exists {
		return
	}

	sessionDir := filepath.Join(copilotDir, "session-state")
	entries, err := os.ReadDir(sessionDir)
	if err != nil {
		return
	}

	var latestQuotaSnapshots map[string]quotaSnapshotEntry

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		evtData, err := os.ReadFile(filepath.Join(sessionDir, entry.Name(), "events.jsonl"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(evtData), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var evt sessionEvent
			if json.Unmarshal([]byte(line), &evt) != nil || evt.Type != "assistant.usage" {
				continue
			}
			var usage assistantUsageData
			if json.Unmarshal(evt.Data, &usage) == nil && len(usage.QuotaSnapshots) > 0 {
				latestQuotaSnapshots = usage.QuotaSnapshots
			}
		}
	}

	if qs, ok := latestQuotaSnapshots["premium_interactions"]; ok {
		entitlement := float64(qs.EntitlementRequests)
		used := float64(qs.UsedRequests)
		remaining := entitlement - used
		if remaining < 0 {
			remaining = 0
		}
		snap.Metrics["premium_interactions_quota"] = core.Metric{
			Limit:     &entitlement,
			Used:      core.Float64Ptr(used),
			Remaining: core.Float64Ptr(remaining),
			Unit:      "requests",
			Window:    "billing-cycle",
		}
	}
}

type quotaSnapshotEntry struct {
	EntitlementRequests int `json:"entitlementRequests"`
	UsedRequests        int `json:"usedRequests"`
}

type assistantUsageData struct {
	QuotaSnapshots map[string]quotaSnapshotEntry `json:"quotaSnapshots"`
}
