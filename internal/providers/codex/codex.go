package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const (
	defaultCodexConfigDir = ".codex"
	defaultChatGPTBaseURL = "https://chatgpt.com/backend-api"

	maxHTTPErrorBodySize = 256
)

var errLiveUsageAuth = errors.New("live usage auth failed")

type Provider struct {
	shared.Base
	creditHistoryMu sync.Mutex
	creditHistory   map[string][]creditUsageObservation
}

func New() *Provider {
	return &Provider{
		Base: shared.NewBase(core.ProviderSpec{
			ID: "codex",
			Info: core.ProviderInfo{
				Name:         "Codex",
				Capabilities: []string{"local_sessions", "live_usage_endpoint", "rate_limits", "credits", "burn_rate"},
				DocURL:       "https://github.com/openai/codex",
			},
			Auth: core.ProviderAuthSpec{
				Type: core.ProviderAuthTypeToken,
			},
			Setup: core.ProviderSetupSpec{
				Quickstart: []string{
					"Install Codex CLI and authenticate via `codex auth`.",
					"Ensure local Codex history/config paths are readable.",
				},
			},
			Dashboard: shared.Dashboard([]string{"codex_credit_percent_used", "rate_limit_primary", "rate_limit_secondary", "rate_limit_code_review_primary"}, map[string]string{
				"rate_limit_primary":               "5-Hour Quota",
				"rate_limit_secondary":             "Weekly Quota",
				"rate_limit_code_review_primary":   "Code Review Limit",
				"rate_limit_code_review_secondary": "Code Review Secondary",
				"plan_percent_used":                "Plan Used",
				"plan_auto_percent_used":           "Auto Used",
				"plan_api_percent_used":            "API Used",
				"composer_requests":                "Composer Req",
				"composer_context_pct":             "Avg Context",
				"codex_credit_limit":               "Credits Used",
				"codex_credit_percent_used":        "Credits Used %",
				"codex_credit_burn_rate":           "Credit Burn Rate",
				"codex_credit_runout_hours":        "Credit Runout",
			}),
		}),
		creditHistory: make(map[string][]creditUsageObservation),
	}
}

type authFile struct {
	AccountID string `json:"account_id"`
	Tokens    struct {
		AccessToken string `json:"access_token"`
		AccountID   string `json:"account_id"`
	} `json:"tokens"`
}

// readAuth loads auth.json, reporting whether it could be read.
func readAuth(acct core.AccountConfig, configDir string) (auth authFile, ok bool) {
	ok = shared.ReadJSON(acct.Hint("auth_file", filepath.Join(configDir, "auth.json")), &auth)
	return auth, ok
}

type usagePayload struct {
	AccountID string `json:"account_id"`
	Email     string `json:"email"`
	usageLimits
	RateLimitStatus *usageLimits `json:"rate_limit_status"`
}

// usageLimits appears at the top level of a usage response, nested under
// rate_limit_status, or both.
type usageLimits struct {
	PlanType             string                 `json:"plan_type"`
	RateLimit            *usageLimitDetails     `json:"rate_limit"`
	CodeReviewRateLimit  *usageLimitDetails     `json:"code_review_rate_limit"`
	AdditionalRateLimits []usageAdditionalLimit `json:"additional_rate_limits"`
	Credits              *usageCredits          `json:"credits"`
	IndividualLimit      *creditLimitDetails    `json:"individual_limit"`
	IndividualLimitV2    *creditLimitDetails    `json:"individualLimit"`
}

type usageLimitDetails struct {
	PrimaryWindow   *usageWindowInfo `json:"primary_window,omitempty"`
	SecondaryWindow *usageWindowInfo `json:"secondary_window,omitempty"`
	Primary         *usageWindowInfo `json:"primary,omitempty"`
	Secondary       *usageWindowInfo `json:"secondary,omitempty"`
}

type usageWindowInfo struct {
	UsedPercent        *float64 `json:"used_percent,omitempty"`
	RemainingPercent   *float64 `json:"remaining_percent,omitempty"`
	LimitWindowSeconds int      `json:"limit_window_seconds,omitempty"`
	WindowMinutes      int      `json:"window_minutes,omitempty"`
	ResetAt            int64    `json:"reset_at,omitempty"`
	ResetsAt           int64    `json:"resets_at,omitempty"`
	ResetAfterSeconds  int      `json:"reset_after_seconds,omitempty"`
}

type usageAdditionalLimit struct {
	LimitName      string             `json:"limit_name,omitempty"`
	MeteredFeature string             `json:"metered_feature,omitempty"`
	RateLimit      *usageLimitDetails `json:"rate_limit,omitempty"`
}

type usageCredits struct {
	HasCredits   bool `json:"has_credits"`
	HasCreditsV2 bool `json:"hasCredits,omitempty"`
	Unlimited    bool `json:"unlimited"`
	Balance      any  `json:"balance"`
}

// HasChanged reports whether the Codex sessions directory or config files have
// been modified since the given time.
func (p *Provider) HasChanged(acct core.AccountConfig, since time.Time) (bool, error) {
	configDir := shared.ConfigDir(acct, defaultCodexConfigDir)
	if configDir == "" {
		return true, nil
	}
	// Codex credit limits come from the authenticated remote/app-server
	// sources and can change without any local session file being modified.
	// Keep authenticated accounts polling so the dashboard can observe quota
	// deltas and build the burn-rate forecast.
	if _, err := os.Stat(acct.Hint("auth_file", filepath.Join(configDir, "auth.json"))); err == nil {
		return true, nil
	}
	return shared.AnyPathModifiedAfter([]string{
		acct.Hint("sessions_dir", filepath.Join(configDir, "sessions")),
		filepath.Join(configDir, "version.json"),
		filepath.Join(configDir, "auth.json"),
		filepath.Join(configDir, "config.toml"),
	}, since), nil
}

func (p *Provider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(p.ID(), acct.ID)
	snap.Status = core.StatusOK
	configDir := shared.ConfigDir(acct, defaultCodexConfigDir)
	if configDir == "" {
		snap.Status = core.StatusError
		snap.Message = "Cannot determine Codex config directory"
		return snap, nil
	}

	sessionErr := p.readLatestSession(acct.Hint("sessions_dir", filepath.Join(configDir, "sessions")), &snap)
	if sessionErr != nil {
		snap.Raw["session_error"] = sessionErr.Error()
	}
	hasLive, liveErr := p.fetchLiveUsage(ctx, acct, configDir, &snap)
	if liveErr != nil {
		snap.Raw["quota_api_error"] = liveErr.Error()
	}
	hasCLI, cliErr := p.fetchCLIRateLimits(ctx, acct, configDir, &snap)
	if cliErr != nil {
		snap.Raw["cli_rate_limits_error"] = cliErr.Error()
	}

	var version struct {
		LatestVersion string `json:"latest_version"`
	}
	shared.ReadJSON(filepath.Join(configDir, "version.json"), &version)
	shared.SetNonEmpty(snap.Raw, map[string]string{
		"cli_version":   version.LatestVersion,
		"account_email": acct.Hint("email", ""),
		"plan_type":     acct.Hint("plan_type", ""),
		"account_id":    acct.Hint("account_id", ""),
	})

	hasRemote, hasLocal := hasLive || hasCLI, sessionErr == nil
	if !hasRemote && !hasLocal {
		if box := acct.Hint("box_name", ""); box != "" {
			snap.Status = core.StatusAuth
			snap.Message = fmt.Sprintf("Codex auth required — run `codex-box %s` to sign in", box)
			snap.SetDiagnostic("setup", fmt.Sprintf("Run `codex-box %s` to authenticate inside the box", box))
		} else if errors.Is(liveErr, errLiveUsageAuth) {
			snap.Status = core.StatusAuth
			snap.Message = "Codex auth required — run `codex login`"
		} else {
			snap.Status = core.StatusUnknown
			snap.Message = "No Codex usage data found"
		}
		return snap, nil
	}

	p.applyCursorCompatibilityMetrics(&snap)
	p.applyCreditForecast(&snap, acct.ID)
	p.applyRateLimitStatus(&snap)
	switch {
	case hasRemote && hasLocal:
		snap.Message = "Codex live usage + local session data"
	case hasRemote:
		snap.Message = "Codex live usage data"
	default:
		snap.Message = "Codex CLI session data"
	}
	return snap, nil
}

func (p *Provider) applyRateLimitStatus(snap *core.UsageSnapshot) {
	worst := 0.0
	for key, metric := range snap.Metrics {
		if (strings.HasPrefix(key, "rate_limit_") || key == "codex_credit_percent_used") && metric.Unit == "%" && metric.Used != nil {
			worst = max(worst, *metric.Used)
		}
	}
	switch {
	case worst >= 100:
		snap.Status = core.StatusLimited
	case worst >= 90:
		snap.Status = core.StatusNearLimit
	default:
		snap.Status = core.StatusOK
	}
}

// applyCursorCompatibilityMetrics repeats the quotas under the metric names
// the Cursor tiles use.
func (p *Provider) applyCursorCompatibilityMetrics(snap *core.UsageSnapshot) {
	primary, hasPrimary := snap.Metrics["rate_limit_primary"]
	secondary, hasSecondary := snap.Metrics["rate_limit_secondary"]
	worst := primary
	if hasSecondary && (!hasPrimary || *secondary.Used > *primary.Used) {
		worst = secondary
	}
	if hasPrimary {
		snap.Metrics["plan_auto_percent_used"] = primary
	}
	if hasSecondary {
		snap.Metrics["plan_api_percent_used"] = secondary
	}
	if worst.Used != nil && *worst.Used > 0 {
		snap.Metrics["plan_percent_used"] = worst
	}
	if balance, ok := parseNumber(snap.Raw["credit_balance"]); ok {
		snap.Metrics["credit_balance"] = shared.Used(balance, "USD", "current")
	}
}

// parseNumber reads a JSON number or a numeric string such as "$1,234.50";
// Codex has used both for the same fields across versions.
func parseNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(v), "$"), ",", ""), 64)
		return f, err == nil
	}
	return 0, false
}
