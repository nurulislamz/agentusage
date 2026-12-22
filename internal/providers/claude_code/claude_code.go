package claude_code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

type Provider struct {
	shared.Base
	mu                  sync.Mutex
	usageAPICache       *usageResponse // last successful Usage API response
	usageAPICachedAt    time.Time      // when usageAPICache was fetched
	lastUsageAuthSource string         // name of the usageAuthSource that last succeeded; empty until a first success
}

func New() *Provider {
	return &Provider{
		Base: shared.NewBase(core.ProviderSpec{
			ID: "claude_code",
			Info: core.ProviderInfo{
				Name: "Claude Code CLI",
				Capabilities: []string{
					"account_info", "live_usage_endpoint", "rate_limits",
				},
				DocURL: "https://code.claude.com/",
			},
			Auth: core.ProviderAuthSpec{
				Type: core.ProviderAuthTypeLocal,
			},
			Setup: core.ProviderSetupSpec{
				Quickstart: []string{
					"Install Claude Code and authenticate in the CLI.",
					"Run `agentusage login claude` or ensure Claude Code account config is readable.",
				},
			},
			Dashboard: shared.Dashboard([]string{
				"usage_five_hour", "usage_seven_day", "usage_seven_day_sonnet", "usage_seven_day_opus", "usage_seven_day_cowork",
			}, map[string]string{
				"usage_five_hour":        "5-Hour Usage",
				"usage_seven_day":        "7-Day Usage",
				"usage_seven_day_sonnet": "7d Sonnet Usage",
				"usage_seven_day_opus":   "7d Opus Usage",
				"usage_seven_day_cowork": "7d Team Usage",
			}),
		}),
	}
}

type accountConfig struct {
	HasAvailableSubscription bool                       `json:"hasAvailableSubscription"`
	OAuthAccount             *oauthAcct                 `json:"oauthAccount"`
	S1MAccessCache           map[string]s1mAccess       `json:"s1mAccessCache"`
	ClaudeCodeFirstTokenDate string                     `json:"claudeCodeFirstTokenDate"`
	PenguinModeOrgEnabled    bool                       `json:"penguinModeOrgEnabled"`
	ClientDataCache          *clientDataCache           `json:"clientDataCache"`
	SkillUsage               map[string]skillUsageEntry `json:"skillUsage"`
	NumStartups              int                        `json:"numStartups"`
	InstallMethod            string                     `json:"installMethod"`
}

type oauthAcct struct {
	EmailAddress          string `json:"emailAddress"`
	OrganizationUUID      string `json:"organizationUuid"`
	HasExtraUsageEnabled  bool   `json:"hasExtraUsageEnabled"`
	BillingType           string `json:"billingType"`
	DisplayName           string `json:"displayName"`
	AccountCreatedAt      string `json:"accountCreatedAt"`
	SubscriptionCreatedAt string `json:"subscriptionCreatedAt"`
	OrganizationType      string `json:"organizationType"`
}

type s1mAccess struct {
	HasAccess bool `json:"hasAccess"`
}

type clientDataCache struct {
	Timestamp int64 `json:"timestamp"`
}

type skillUsageEntry struct {
	UsageCount int `json:"usageCount"`
}

// usageAPIMaxStaleness bounds how old the live quota may get between polls.
const usageAPIMaxStaleness = 60 * time.Second

// HasChanged reports whether the local account/credential files have been
// modified since the given time, or the live quota is due for a refresh.
func (p *Provider) HasChanged(acct core.AccountConfig, since time.Time) (bool, error) {
	home, _ := os.UserHomeDir()
	claudeDir := filepath.Join(home, ".claude")
	if override := acct.Hint("claude_dir", ""); override != "" {
		claudeDir = override
		home = filepath.Dir(claudeDir)
	}

	accountPath := acct.Path("account_config", filepath.Join(home, ".claude.json"))
	credsPath := filepath.Join(claudeDir, ".credentials.json")

	// The 5h/7d quota is remote and moves whenever Claude is used anywhere
	// (other machines, claude.ai), so cap how long local-file change
	// detection may hold back a refresh once an account is configured.
	if time.Since(since) >= usageAPIMaxStaleness {
		if _, err := os.Stat(accountPath); err == nil {
			return true, nil
		}
	}

	return shared.AnyPathModifiedAfter([]string{
		accountPath,
		credsPath,
	}, since), nil
}

func (p *Provider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	if strings.TrimSpace(acct.Provider) == "" {
		acct.Provider = p.ID()
	}
	snap := core.UsageSnapshot{
		ProviderID: p.ID(),
		AccountID:  acct.ID,
		Timestamp:  time.Now(),
		Status:     core.StatusOK,
		Metrics:    make(map[string]core.Metric),
		Raw:        make(map[string]string),
		Resets:     make(map[string]time.Time),
	}

	home, _ := os.UserHomeDir()
	if override := acct.Hint("claude_dir", ""); override != "" {
		home = filepath.Dir(override) // derive "home" from the override
	}

	accountPath := acct.Path("account_config", "")
	if accountPath == "" {
		accountPath = filepath.Join(home, ".claude.json")
	}

	var hasData bool

	if err := p.readAccount(accountPath, &snap); err != nil {
		snap.Raw["account_error"] = err.Error()
	} else {
		hasData = true
	}

	if orgUUID, ok := snap.Raw["organization_uuid"]; ok && orgUUID != "" {
		if err := p.readUsageAPI(ctx, orgUUID, &snap); err != nil {
			snap.Raw["usage_api_error"] = err.Error()
		} else {
			hasData = true
		}
	}

	if !hasData {
		snap.Status = core.StatusError
		snap.Message = "No Claude Code stats data accessible"
		return snap, nil
	}

	snap.Message = "Claude Code CLI"
	if snap.Raw["usage_api_ok"] != "true" && needsAgentLogin(snap.Raw["usage_api_error"]+snap.Raw["usage_api_stale_reason"]) {
		snap.Message = "Claude Code CLI · live 5h/7d quota unavailable — run `agentusage login claude`"
	}
	return snap, nil
}

// needsAgentLogin reports whether a usage-API failure is one that
// `agentusage login claude` would fix: no stored sign-in, or a dead one.
// Rate limits and outages don't qualify.
func needsAgentLogin(reason string) bool {
	return strings.Contains(reason, ErrAgentOAuthNotSignedIn.Error()) ||
		strings.Contains(reason, ErrAgentOAuthSignInExpired.Error())
}

// usageAuthSource is one way of authenticating against the usage API.
// prepare resolves credentials and, on success, returns the URL to call and
// a closure that applies auth headers to the request; it errs without
// making a request if the OAuth token isn't available.
type usageAuthSource struct {
	name    string
	prepare func() (url string, setAuth func(*http.Request), err error)
	// reauth, when set, renews the credential after the API refuses it (401)
	// and returns fresh auth headers for a single retry.
	reauth func() (setAuth func(*http.Request), err error)
}

// usageAuthSources lists the auth sources in priority order: agentusage's own
// Claude sign-in first (it renews itself), then the Claude Code CLI's OAuth
// token.
func (p *Provider) usageAuthSources(ctx context.Context) []usageAuthSource {
	return []usageAuthSource{
		{
			name: "agent-oauth",
			prepare: func() (string, func(*http.Request), error) {
				token, err := agentOAuthAccessToken(ctx, false)
				if err != nil {
					return "", nil, err
				}
				return oauthUsageURL, oauthAuthHeaders(token), nil
			},
			reauth: func() (func(*http.Request), error) {
				token, err := agentOAuthAccessToken(ctx, true)
				if err != nil {
					return nil, err
				}
				return oauthAuthHeaders(token), nil
			},
		},
		{
			name: "oauth",
			prepare: func() (string, func(*http.Request), error) {
				token, err := readClaudeCodeOAuthToken()
				if err != nil {
					return "", nil, err
				}
				return oauthUsageURL, oauthAuthHeaders(token), nil
			},
			reauth: func() (func(*http.Request), error) {
				if refreshClaudeCLIFunc != nil {
					if err := refreshClaudeCLIFunc(ctx); err != nil {
						return nil, err
					}
					token, err := readClaudeCodeOAuthToken()
					if err != nil {
						return nil, err
					}
					return oauthAuthHeaders(token), nil
				}
				return nil, errors.New("no claude CLI refresh helper")
			},
		},
	}
}

// oauthAuthHeaders builds the auth closure for the OAuth usage source: the
// Claude Code CLI's own bearer token. Kept separate from
// readClaudeCodeOAuthToken so the header scheme can be tested without a
// credentials file on disk.
func oauthAuthHeaders(token string) func(*http.Request) {
	return func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	}
}

// isFatalOAuthError returns true if the OAuth failure is a network error or
// rate limit (429), in which case trying another auth source is skipped.
func isFatalOAuthError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "API returned 429") ||
		strings.Contains(msg, "API request failed") ||
		strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "deadline exceeded")
}

// readUsageAPI resolves usage data through one of usageAuthSources. Once a
// source has succeeded, it's pinned (p.lastUsageAuthSource) and later calls
// go straight to it instead of re-probing every source on every poll; if the
// pinned source stops working, the pin is cleared so the next call re-scans
// all sources from scratch.
func (p *Provider) readUsageAPI(ctx context.Context, orgUUID string, snap *core.UsageSnapshot) error {
	sources := p.usageAuthSources(ctx)

	if pinned := p.getLastUsageAuthSource(); pinned != "" {
		reason := fmt.Sprintf("%s auth source (previously successful) failed", pinned)
		src, ok := findUsageAuthSource(sources, pinned)
		if ok {
			err := p.tryUsageAuthSource(ctx, src, snap)
			if err == nil {
				return nil
			}
			reason += ": " + err.Error()
			p.setLastUsageAuthSource("")
		}
		if p.applyCachedUsage(snap) {
			snap.Raw["usage_api_stale_reason"] = reason
			return nil
		}
		return fmt.Errorf("%s and no cached usage available", reason)
	}

	var errs []string
	for _, src := range sources {
		err := p.tryUsageAuthSource(ctx, src, snap)
		if err == nil {
			return nil
		}
		errs = append(errs, fmt.Sprintf("%s: %v", src.name, err))
		if (src.name == "oauth" || src.name == "agent-oauth") && isFatalOAuthError(err) {
			break
		}
	}

	reason := "all usage API sources failed: " + strings.Join(errs, "; ")
	if p.applyCachedUsage(snap) {
		snap.Raw["usage_api_stale_reason"] = reason
		return nil
	}
	return errors.New(reason)
}

func findUsageAuthSource(sources []usageAuthSource, name string) (usageAuthSource, bool) {
	for _, src := range sources {
		if src.name == name {
			return src, true
		}
	}
	return usageAuthSource{}, false
}

// tryUsageAuthSource attempts a single auth source. On success it applies
// the fetched usage to snap and pins the source for subsequent calls.
func (p *Provider) tryUsageAuthSource(ctx context.Context, src usageAuthSource, snap *core.UsageSnapshot) error {
	url, setAuth, err := src.prepare()
	if err != nil {
		return err
	}
	usage, err := fetchUsageAPIWithAuth(ctx, url, setAuth)
	if err != nil && src.reauth != nil && strings.Contains(err.Error(), "API returned 401") {
		rejected := err
		setAuth, err = src.reauth()
		if err != nil {
			return fmt.Errorf("%w (renewal failed: %v)", rejected, err)
		}
		usage, err = fetchUsageAPIWithAuth(ctx, url, setAuth)
	}
	if err != nil {
		return err
	}
	p.applyFetchedUsage(usage, snap, src.name)
	p.setLastUsageAuthSource(src.name)
	return nil
}

// applyFetchedUsage records a freshly fetched usage response as the shared
// cache and applies it to snap. source names which auth source produced it
// (e.g. "cookie", "oauth").
func (p *Provider) applyFetchedUsage(usage *usageResponse, snap *core.UsageSnapshot, source string) {
	p.setCachedUsage(usage)
	applyUsageResponse(usage, snap, time.Now())
	cacheFiveHourFromSnapshot(snap)
	snap.Raw["usage_api_ok"] = "true"
	snap.Raw["usage_api_source"] = source
}

// applyCachedUsage applies the last cached usage response to snap, if any,
// reporting whether a cached value was available.
func (p *Provider) applyCachedUsage(snap *core.UsageSnapshot) bool {
	cached, fetchedAt := p.getCachedUsage()
	if cached == nil {
		return false
	}
	applyUsageResponse(cached, snap, time.Now())
	snap.Raw["usage_api_cached"] = "true"
	if snap.Diagnostics == nil {
		snap.Diagnostics = make(map[string]string)
	}
	snap.Diagnostics[core.DiagnosticQuotaAsOf] = fetchedAt.UTC().Format(time.RFC3339)
	return true
}

// cacheFiveHourFromSnapshot persists the freshly-resolved 5h usage % to the
// shared disk cache. Surfaces that render under a tight time budget (the tmux
// status bar, the statusline) cannot afford the slow live usage fetch, so any
// full fetch — most importantly the daemon's 30s poll — warms this fallback
// for them. Best-effort: a missing metric or unwritable cache is ignored.
func cacheFiveHourFromSnapshot(snap *core.UsageSnapshot) {
	if snap == nil {
		return
	}
	if m, ok := snap.Metrics["usage_five_hour"]; ok && m.Used != nil {
		WriteFiveHourCache(*m.Used)
	}
}

func (p *Provider) getCachedUsage() (*usageResponse, time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.usageAPICache, p.usageAPICachedAt
}

func (p *Provider) setCachedUsage(u *usageResponse) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.usageAPICache, p.usageAPICachedAt = u, time.Now()
}

func (p *Provider) getLastUsageAuthSource() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastUsageAuthSource
}

func (p *Provider) setLastUsageAuthSource(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastUsageAuthSource = name
}

func applyUsageResponse(usage *usageResponse, snap *core.UsageSnapshot, now time.Time) {
	applyUsageBucket := func(metricKey, window, resetKey string, bucket *usageBucket) {
		if bucket == nil {
			return
		}

		util := bucket.Utilization
		limit := float64(100)
		if t, ok := parseReset(bucket.ResetsAt); ok {
			if !t.After(now) {
				// The window already rolled over (typically a cached
				// response that outlived its reset): report it as reset
				// rather than surfacing a timer that reads "expired".
				util = 0
			} else if resetKey != "" {
				snap.Resets[resetKey] = t
			}
		}

		snap.Metrics[metricKey] = core.Metric{
			Used:   &util,
			Limit:  &limit,
			Unit:   "%",
			Window: window,
		}
	}

	applyUsageBucket("usage_five_hour", "5h", "usage_five_hour", usage.FiveHour)
	applyUsageBucket("usage_seven_day", "7d", "usage_seven_day", usage.SevenDay)
	applyUsageBucket("usage_seven_day_sonnet", "7d-sonnet", "", usage.SevenDaySonnet)
	applyUsageBucket("usage_seven_day_opus", "7d-opus", "", usage.SevenDayOpus)
	applyUsageBucket("usage_seven_day_cowork", "7d-cowork", "", usage.SevenDayCowork)
}

func parseReset(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func (p *Provider) readAccount(path string, snap *core.UsageSnapshot) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading account config: %w", err)
	}

	var acct accountConfig
	if err := json.Unmarshal(data, &acct); err != nil {
		return fmt.Errorf("parsing account config: %w", err)
	}

	if acct.OAuthAccount != nil {
		if acct.OAuthAccount.EmailAddress != "" {
			snap.Raw["account_email"] = acct.OAuthAccount.EmailAddress
		}
		if acct.OAuthAccount.DisplayName != "" {
			snap.Raw["account_name"] = acct.OAuthAccount.DisplayName
		}
		if acct.OAuthAccount.BillingType != "" {
			snap.Raw["billing_type"] = acct.OAuthAccount.BillingType
		}
		if acct.OAuthAccount.HasExtraUsageEnabled {
			snap.Raw["extra_usage_enabled"] = "true"
		}
		if acct.OAuthAccount.AccountCreatedAt != "" {
			snap.Raw["account_created_at"] = acct.OAuthAccount.AccountCreatedAt
		}
		if acct.OAuthAccount.SubscriptionCreatedAt != "" {
			snap.Raw["subscription_created_at"] = acct.OAuthAccount.SubscriptionCreatedAt
		}
		if acct.OAuthAccount.OrganizationUUID != "" {
			snap.Raw["organization_uuid"] = acct.OAuthAccount.OrganizationUUID
		}
	}

	if plan := subscriptionPlan(acct); plan != "" {
		snap.Raw["subscription"] = "active"
		snap.Raw["plan_type"] = plan
	} else {
		snap.Raw["subscription"] = "none"
	}

	if acct.ClaudeCodeFirstTokenDate != "" {
		snap.Raw["claude_code_first_token_date"] = acct.ClaudeCodeFirstTokenDate
	}

	if acct.PenguinModeOrgEnabled {
		snap.Raw["penguin_mode_enabled"] = "true"
	}

	for orgID, access := range acct.S1MAccessCache {
		if access.HasAccess {
			shortID := orgID
			if len(shortID) > 8 {
				shortID = shortID[:8]
			}
			snap.Raw[fmt.Sprintf("s1m_access_%s", shortID)] = "true"
		}
	}

	snap.Raw["num_startups"] = fmt.Sprintf("%d", acct.NumStartups)
	if acct.InstallMethod != "" {
		snap.Raw["install_method"] = acct.InstallMethod
	}
	if acct.ClientDataCache != nil && acct.ClientDataCache.Timestamp > 0 {
		snap.Raw["client_data_cache_ts"] = strconv.FormatInt(acct.ClientDataCache.Timestamp, 10)
	}
	if len(acct.SkillUsage) > 0 {
		counts := make(map[string]int, len(acct.SkillUsage))
		for skill, usage := range acct.SkillUsage {
			counts[sanitizeModelName(skill)] = usage.UsageCount
		}
		snap.Raw["skill_usage"] = summarizeCountMap(counts, 6)
	}

	return nil
}

// subscriptionPlan derives the Claude plan from ~/.claude.json. Current Claude
// Code builds record the plan as oauthAccount.organizationType ("claude_pro",
// "claude_max", ...) and billingType "stripe_subscription"; older builds wrote
// a top-level hasAvailableSubscription flag instead. Returns "" when the
// account has no subscription.
func subscriptionPlan(acct accountConfig) string {
	if o := acct.OAuthAccount; o != nil {
		if plan, ok := strings.CutPrefix(strings.ToLower(o.OrganizationType), "claude_"); ok && plan != "" {
			return plan
		}
		if strings.Contains(strings.ToLower(o.BillingType), "subscription") {
			return "subscription"
		}
	}
	if acct.HasAvailableSubscription {
		if acct.OAuthAccount != nil && strings.HasPrefix(acct.OAuthAccount.BillingType, "stripe") {
			return "pro"
		}
		return "subscription"
	}
	return ""
}

func sanitizeModelName(model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return "unknown"
	}

	result := make([]byte, 0, len(model))
	for _, c := range model {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			result = append(result, byte(c))
		} else {
			result = append(result, '_')
		}
	}

	out := strings.Trim(string(result), "_")
	if out == "" {
		return "unknown"
	}
	return out
}

func summarizeCountMap(values map[string]int, limit int) string {
	type entry struct {
		name  string
		value int
	}
	entries := make([]entry, 0, len(values))
	for name, value := range values {
		if value <= 0 {
			continue
		}
		entries = append(entries, entry{name: name, value: value})
	}
	if len(entries) == 0 {
		return ""
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].value == entries[j].value {
			return entries[i].name < entries[j].name
		}
		return entries[i].value > entries[j].value
	})
	if limit <= 0 || limit > len(entries) {
		limit = len(entries)
	}
	parts := make([]string, 0, limit+1)
	for i := 0; i < limit; i++ {
		name := strings.ReplaceAll(entries[i].name, "_", "-")
		parts = append(parts, fmt.Sprintf("%s %d", name, entries[i].value))
	}
	if len(entries) > limit {
		parts = append(parts, fmt.Sprintf("+%d more", len(entries)-limit))
	}
	return strings.Join(parts, ", ")
}
