package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
}

func New() *Provider {
	return &Provider{
		Base: shared.NewBase(core.ProviderSpec{
			ID:   "codex",
			Name: "Codex",
			Dashboard: core.DashboardWidget{
				{"codex_credit_percent_used", "Credits Used %"},
				{"rate_limit_primary", "5-Hour Quota"},
				{"rate_limit_secondary", "Weekly Quota"},
				{"rate_limit_code_review_primary", "Code Review Limit"},
			},
		}),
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

func codexConfigDir(acct core.AccountConfig) string {
	if dir := acct.Hint("config_dir", ""); dir != "" {
		return dir
	}
	if home, _ := os.UserHomeDir(); home != "" {
		return filepath.Join(home, defaultCodexConfigDir)
	}
	return ""
}

// HasChanged reports whether the Codex sessions directory or config files have
// been modified since the given time.
func (p *Provider) HasChanged(acct core.AccountConfig, since time.Time) (bool, error) {
	configDir := codexConfigDir(acct)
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
	configDir := codexConfigDir(acct)
	if configDir == "" {
		snap.Status = core.StatusError
		snap.Message = "Cannot determine Codex config directory"
		return snap, nil
	}

	sessionErr := p.readLatestSession(acct.Hint("sessions_dir", filepath.Join(configDir, "sessions")), &snap)
	if sessionErr != nil {
		snap.SetDiagnostic("session_error", sessionErr.Error())
	}
	hasLive, liveErr := p.fetchLiveUsage(ctx, acct, configDir, &snap)
	if liveErr != nil {
		snap.SetDiagnostic("quota_api_error", liveErr.Error())
	}
	hasCLI, cliErr := p.fetchCLIRateLimits(ctx, acct, configDir, &snap)
	if cliErr != nil {
		snap.SetDiagnostic("cli_rate_limits_error", cliErr.Error())
	}

	snap.SetAttribute("plan_type", acct.Hint("plan_type", ""))

	hasRemote, hasLocal := hasLive || hasCLI, sessionErr == nil
	if !hasRemote && !hasLocal {
		if box := acct.Hint("box_name", ""); box != "" {
			snap.Status = core.StatusAuth
			snap.Message = fmt.Sprintf("Codex auth required — run `codex-box %s` to sign in", box)
		} else if errors.Is(liveErr, errLiveUsageAuth) {
			snap.Status = core.StatusAuth
			snap.Message = "Codex auth required — run `codex login`"
		} else {
			snap.Status = core.StatusUnknown
			snap.Message = "No Codex usage data found"
		}
		return snap, nil
	}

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
