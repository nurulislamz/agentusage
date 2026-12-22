package claude_code

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

type Provider struct {
	shared.Base
	mu         sync.Mutex     // held for the whole of readUsageAPI
	lastUsage  *usageResponse // last successful Usage API response
	lastAt     time.Time      // when lastUsage was fetched
	lastSource string         // the usageAuthSource it came from; cleared when that source fails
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
	HasAvailableSubscription bool       `json:"hasAvailableSubscription"`
	OAuthAccount             *oauthAcct `json:"oauthAccount"`
	S1MAccessCache           map[string]struct {
		HasAccess bool `json:"hasAccess"`
	} `json:"s1mAccessCache"`
	ClaudeCodeFirstTokenDate string `json:"claudeCodeFirstTokenDate"`
	PenguinModeOrgEnabled    bool   `json:"penguinModeOrgEnabled"`
	ClientDataCache          struct {
		Timestamp int64 `json:"timestamp"`
	} `json:"clientDataCache"`
	SkillUsage map[string]struct {
		UsageCount int `json:"usageCount"`
	} `json:"skillUsage"`
	NumStartups   int    `json:"numStartups"`
	InstallMethod string `json:"installMethod"`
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

// usageAPIMaxStaleness bounds how old the live quota may get between polls.
const usageAPIMaxStaleness = 60 * time.Second

// localPaths returns ~/.claude.json and ~/.claude/.credentials.json, or their
// equivalents beside the account's claude_dir.
func localPaths(acct core.AccountConfig) (account, creds string) {
	home, _ := os.UserHomeDir()
	claudeDir := acct.Hint("claude_dir", filepath.Join(home, ".claude"))
	return acct.Path("account_config", filepath.Join(filepath.Dir(claudeDir), ".claude.json")), filepath.Join(claudeDir, ".credentials.json")
}

// HasChanged reports whether the local account/credential files have been
// modified since the given time, or the live quota is due for a refresh.
func (p *Provider) HasChanged(acct core.AccountConfig, since time.Time) (bool, error) {
	accountPath, credsPath := localPaths(acct)
	// The 5h/7d quota is remote and moves whenever Claude is used anywhere
	// (other machines, claude.ai), so cap how long local-file change
	// detection may hold back a refresh once an account is configured.
	if time.Since(since) >= usageAPIMaxStaleness {
		if _, err := os.Stat(accountPath); err == nil {
			return true, nil
		}
	}
	return shared.AnyPathModifiedAfter([]string{accountPath, credsPath}, since), nil
}

func (p *Provider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(p.ID(), acct.ID)
	accountPath, _ := localPaths(acct)
	if err := readAccount(accountPath, &snap); err != nil {
		snap.Raw["account_error"] = err.Error()
		snap.Status = core.StatusError
		snap.Message = "No Claude Code stats data accessible"
		return snap, nil
	}
	snap.Status = core.StatusOK
	snap.Message = "Claude Code CLI"
	if snap.Raw["organization_uuid"] == "" {
		return snap, nil
	}
	err := p.readUsageAPI(ctx, &snap)
	if errors.Is(err, ErrAgentOAuthNotSignedIn) || errors.Is(err, ErrAgentOAuthSignInExpired) {
		snap.Message += " · live 5h/7d quota unavailable — run `agentusage login claude`"
	}
	return snap, nil
}

// usageAuthSource is one way of authenticating against the usage API. token
// resolves its credential; renew asks for a new one after the API refused it.
type usageAuthSource struct {
	name  string
	token func(ctx context.Context, renew bool) (string, error)
}

// usageAuthSources lists the auth sources in priority order: agentusage's own
// Claude sign-in first (it renews itself), then the Claude Code CLI's OAuth
// token.
var usageAuthSources = []usageAuthSource{
	{"agent-oauth", agentOAuthAccessToken},
	{"oauth", func(ctx context.Context, renew bool) (string, error) {
		if renew {
			if err := refreshClaudeCLIFunc(ctx); err != nil {
				return "", err
			}
		}
		return readClaudeCodeOAuthToken(ctx)
	}},
}

// isFatalUsageError reports a network failure or rate limit (429), after
// which another auth source would fare no better.
func isFatalUsageError(err error) bool {
	var httpErr *shared.HTTPError
	var netErr *url.Error
	return errors.As(err, &netErr) || (errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusTooManyRequests)
}

// readUsageAPI applies the live quota to snap. A source that has succeeded is
// used alone from then on; if it fails, the next call tries all of them
// again. When nothing works the last response is applied, marked as stale,
// and the failure is returned either way.
func (p *Provider) readUsageAPI(ctx context.Context, snap *core.UsageSnapshot) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var errs []error
	for _, src := range usageAuthSources {
		if p.lastSource != "" && p.lastSource != src.name {
			continue
		}
		usage, err := src.fetch(ctx)
		if err == nil {
			p.lastUsage, p.lastAt, p.lastSource = usage, time.Now(), src.name
			applyUsageResponse(usage, snap, time.Now())
			snap.Raw["usage_api_ok"] = "true"
			snap.Raw["usage_api_source"] = src.name
			return nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", src.name, err))
		if isFatalUsageError(err) {
			break
		}
	}
	p.lastSource = ""
	err := errors.Join(errs...)
	reason := "all usage API sources failed: " + strings.ReplaceAll(err.Error(), "\n", "; ")
	if p.lastUsage == nil {
		snap.Raw["usage_api_error"] = reason
		return err
	}
	applyUsageResponse(p.lastUsage, snap, time.Now())
	snap.Raw["usage_api_cached"] = "true"
	snap.Raw["usage_api_stale_reason"] = reason
	snap.SetDiagnostic(core.DiagnosticQuotaAsOf, p.lastAt.UTC().Format(time.RFC3339))
	return err
}

// fetch gets the usage, renewing the credential once if the API refuses it.
func (src usageAuthSource) fetch(ctx context.Context) (*usageResponse, error) {
	token, err := src.token(ctx, false)
	if err != nil {
		return nil, err
	}
	usage, err := fetchUsageAPI(ctx, token)
	var httpErr *shared.HTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusUnauthorized {
		token, renewErr := src.token(ctx, true)
		if renewErr != nil {
			return nil, fmt.Errorf("%w (renewal failed: %w)", err, renewErr)
		}
		return fetchUsageAPI(ctx, token)
	}
	return usage, err
}

func applyUsageResponse(usage *usageResponse, snap *core.UsageSnapshot, now time.Time) {
	for _, b := range []struct {
		key, window string
		showReset   bool
		bucket      *usageBucket
	}{
		{"usage_five_hour", "5h", true, usage.FiveHour},
		{"usage_seven_day", "7d", true, usage.SevenDay},
		{"usage_seven_day_sonnet", "7d-sonnet", false, usage.SevenDaySonnet},
		{"usage_seven_day_opus", "7d-opus", false, usage.SevenDayOpus},
		{"usage_seven_day_cowork", "7d-cowork", false, usage.SevenDayCowork},
	} {
		if b.bucket == nil {
			continue
		}
		used := b.bucket.Utilization
		if t, err := time.Parse(time.RFC3339, b.bucket.ResetsAt); err == nil {
			if !t.After(now) {
				// The window already rolled over (typically a cached
				// response that outlived its reset): report it as reset
				// rather than surfacing a timer that reads "expired".
				used = 0
			} else if b.showReset {
				snap.Resets[b.key] = t
			}
		}
		snap.Metrics[b.key] = shared.Gauge(used, 100, "%", b.window)
	}
}

func readAccount(path string, snap *core.UsageSnapshot) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading account config: %w", err)
	}
	var acct accountConfig
	if err := json.Unmarshal(data, &acct); err != nil {
		return fmt.Errorf("parsing account config: %w", err)
	}

	oauth := cmp.Or(acct.OAuthAccount, &oauthAcct{})
	plan := subscriptionPlan(acct)
	shared.SetNonEmpty(snap.Raw, map[string]string{
		"account_email":                oauth.EmailAddress,
		"account_name":                 oauth.DisplayName,
		"billing_type":                 oauth.BillingType,
		"account_created_at":           oauth.AccountCreatedAt,
		"subscription_created_at":      oauth.SubscriptionCreatedAt,
		"organization_uuid":            oauth.OrganizationUUID,
		"plan_type":                    plan,
		"claude_code_first_token_date": acct.ClaudeCodeFirstTokenDate,
		"install_method":               acct.InstallMethod,
		"skill_usage":                  summarizeSkills(acct),
	})
	snap.Raw["subscription"] = "active"
	if plan == "" {
		snap.Raw["subscription"] = "none"
	}
	snap.Raw["num_startups"] = strconv.Itoa(acct.NumStartups)
	if oauth.HasExtraUsageEnabled {
		snap.Raw["extra_usage_enabled"] = "true"
	}
	if acct.PenguinModeOrgEnabled {
		snap.Raw["penguin_mode_enabled"] = "true"
	}
	for orgID, access := range acct.S1MAccessCache {
		if access.HasAccess {
			snap.Raw["s1m_access_"+orgID[:min(len(orgID), 8)]] = "true"
		}
	}
	if ts := acct.ClientDataCache.Timestamp; ts > 0 {
		snap.Raw["client_data_cache_ts"] = strconv.FormatInt(ts, 10)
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

// summarizeSkills lists the six most used skills, e.g. "review 9, run 4, +3 more".
func summarizeSkills(acct accountConfig) string {
	names := slices.DeleteFunc(slices.Collect(maps.Keys(acct.SkillUsage)), func(name string) bool { return acct.SkillUsage[name].UsageCount <= 0 })
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(acct.SkillUsage[b].UsageCount, acct.SkillUsage[a].UsageCount), cmp.Compare(a, b))
	})
	var parts []string
	for _, name := range names[:min(len(names), 6)] {
		parts = append(parts, fmt.Sprintf("%s %d", strings.ReplaceAll(shared.SanitizeMetricName(name), "_", "-"), acct.SkillUsage[name].UsageCount))
	}
	if len(names) > 6 {
		parts = append(parts, fmt.Sprintf("+%d more", len(names)-6))
	}
	return strings.Join(parts, ", ")
}
