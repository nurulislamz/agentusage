package claude_code

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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
			ID:   "claude_code",
			Name: "Claude Code CLI",
			Dashboard: core.DashboardWidget{
				{"usage_five_hour", "Usage 5h"},
				{"usage_seven_day", "Usage 7d"},
				{"usage_seven_day_sonnet", "7d Sonnet Usage"},
				{"usage_seven_day_opus", "7d Opus Usage"},
				{"usage_seven_day_cowork", "7d Team Usage"},
			},
		}),
	}
}

// accountConfig is the part of ~/.claude.json that says who is signed in.
type accountConfig struct {
	HasAvailableSubscription bool `json:"hasAvailableSubscription"`
	OAuthAccount             struct {
		OrganizationUUID string `json:"organizationUuid"`
		OrganizationType string `json:"organizationType"`
		BillingType      string `json:"billingType"`
	} `json:"oauthAccount"`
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
	var cfg accountConfig
	if !shared.ReadJSON(accountPath, &cfg) {
		snap.Status = core.StatusError
		snap.Message = "No Claude Code stats data accessible"
		return snap, nil
	}
	snap.Status = core.StatusOK
	snap.Message = "Claude Code CLI"
	snap.SetAttribute("plan_type", cfg.plan())
	if cfg.OAuthAccount.OrganizationUUID == "" {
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
			return nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", src.name, err))
		if isFatalUsageError(err) {
			break
		}
	}
	p.lastSource = ""
	err := errors.Join(errs...)
	snap.SetDiagnostic("usage_api_error", strings.ReplaceAll(err.Error(), "\n", "; "))
	if p.lastUsage == nil {
		return err
	}
	applyUsageResponse(p.lastUsage, snap, time.Now())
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

// plan derives the Claude plan. Current Claude Code builds record it as
// organizationType ("claude_pro", "claude_max", ...) and billingType
// "stripe_subscription"; older builds wrote a hasAvailableSubscription flag.
func (c accountConfig) plan() string {
	billing := strings.ToLower(c.OAuthAccount.BillingType)
	if plan, ok := strings.CutPrefix(strings.ToLower(c.OAuthAccount.OrganizationType), "claude_"); ok && plan != "" {
		return plan
	}
	switch {
	case strings.Contains(billing, "subscription"):
		return "subscription"
	case c.HasAvailableSubscription && strings.HasPrefix(billing, "stripe"):
		return "pro"
	case c.HasAvailableSubscription:
		return "subscription"
	}
	return ""
}
