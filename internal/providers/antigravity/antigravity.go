// Package antigravity fetches Antigravity account quota from Google's
// Cloud Code internal API using each box's local OAuth token.
package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/providerbase"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
	"github.com/nurulislamz/agentusage/internal/telemetry"
)

const (
	providerID          = "antigravity"
	defaultAccountID    = "antigravity"
	defaultUsageWindow  = "session"
	quotaNearLimitRatio = 0.15
)

// Provider exposes Antigravity quota via retrieveUserQuotaSummary.
type Provider struct {
	providerbase.Base
}

// New returns the Antigravity provider.
func New() *Provider {
	return &Provider{
		Base: providerbase.New(core.ProviderSpec{
			ID: providerID,
			Info: core.ProviderInfo{
				Name:         "Antigravity CLI",
				Capabilities: []string{"local_config", "oauth", "quota"},
				DocURL:       "https://antigravity.google/docs/cli/reference",
			},
			Auth: core.ProviderAuthSpec{
				Type:             core.ProviderAuthTypeLocal,
				DefaultAccountID: defaultAccountID,
			},
			Setup: core.ProviderSetupSpec{
				DocsURL: "https://antigravity.google/docs/cli/reference",
				Quickstart: []string{
					"Install the Antigravity CLI (`agy`) and sign in.",
					"For multi-account boxes, use `agy-box add <name>` so ~/.agy-containers/<name> exists.",
					"OpenUsage reads antigravity-oauth-token and polls retrieveUserQuotaSummary.",
				},
			},
			Dashboard: dashboardWidget(),
		}),
	}
}

// DetailWidget keeps the provider's detail view focused on the generic usage
// sections. Antigravity's API path exposes quota buckets only.
func (p *Provider) DetailWidget() core.DetailWidget {
	return core.DefaultDetailWidget()
}

// Fetch loads a usable OAuth token for the account, calls
// retrieveUserQuotaSummary, and projects quota metrics into a snapshot.
func (p *Provider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	snap := core.NewUsageSnapshot(p.ID(), acct.ID)
	if err := ctx.Err(); err != nil {
		return snap, err
	}

	if dir := configDir(acct); dir != "" {
		snap.Raw["config_dir"] = dir
	}
	if box := boxName(acct); box != "" {
		snap.SetAttribute("box", box)
	}
	statusFile := resolveStatusFilePath(acct)
	sf, hasStatus := loadStatusFile(statusFile)
	if hasStatus {
		snap.Raw["status_file"] = statusFile
		if sf.Model.DisplayName != "" {
			snap.SetAttribute("model", sf.Model.DisplayName)
		} else if sf.Model.ID != "" {
			snap.SetAttribute("model", sf.Model.ID)
		}
		if sf.Model.ID != "" {
			snap.SetAttribute("model_id", sf.Model.ID)
		}
		if sf.Email != "" {
			snap.SetAttribute("account_email", sf.Email)
		}
		if sf.PlanTier != "" {
			snap.SetAttribute("plan_tier", sf.PlanTier)
		}
	}
	if model := acct.Hint("model", ""); model != "" {
		snap.SetAttribute("model", model)
		sf.Model.DisplayName = model
	}

	accessToken, tokenPath, tokenRefreshed, err := ensureAccessToken(ctx, acct, p.Client(), false)
	if tokenPath != "" {
		snap.Raw["oauth_token_file"] = tokenPath
	}
	if err != nil {
		var authErr *AuthError
		if errors.As(err, &authErr) {
			snap.Status = core.StatusAuth
			snap.Message = "Antigravity OAuth token unavailable"
			snap.SetDiagnostic("auth_error", authErr.Message)
			snap.SetDiagnostic("setup", "Sign in to Antigravity so antigravity-oauth-token exists")
		} else {
			snap.Status = core.StatusError
			snap.Message = "Antigravity token renewal failed"
			snap.SetDiagnostic("auth_error", err.Error())
		}
		return snap, nil
	}
	if tokenRefreshed {
		snap.Raw["oauth_status"] = "refreshed"
	} else {
		snap.Raw["oauth_status"] = "valid"
	}

	baseURL := strings.TrimSpace(acct.Hint("quota_endpoint", defaultQuotaEndpoint))
	var gemini map[string]quotaBucketState
	geminiLoaded := false
	loadGemini := func(token string) {
		geminiLoaded = true
		if models, mErr := fetchAvailableModels(ctx, token, baseURL, p.Client()); mErr == nil {
			gemini = geminiBuckets(models, time.Now())
		} else {
			snap.SetDiagnostic("models_api_error", mErr.Error())
		}
	}
	summary, err := retrieveUserQuotaSummary(ctx, accessToken, baseURL, p.Client())
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			if apiErr.IsUnauthorized() {
				// Quota 401: force refresh even if stored expiry is in the future; retry quota once.
				retriedSummary, newToken, retryErr := retryAfterAuth401(ctx, acct, baseURL, p.Client(), &snap)
				if retryErr == nil {
					accessToken = newToken
					summary = retriedSummary
					err = nil
				} else {
					snap.Status = core.StatusAuth
					snap.Message = "Antigravity quota API rejected credentials"
					snap.SetDiagnostic("quota_api_error", "HTTP 401: unauthorized on retry")
					return snap, nil
				}
			} else if apiErr.IsForbidden() {
				// Accounts without the Claude/GPT group get 403 from the summary
				// but may still have Gemini quotas from fetchAvailableModels.
				loadGemini(accessToken)
				if len(gemini) > 0 {
					summary, err = quotaSummaryResponse{}, nil
				} else {
					// Quota 403: classify as authorization failure without repeatedly refreshing.
					snap.Status = core.StatusAuth
					snap.Message = "Antigravity quota API rejected credentials"
					snap.SetDiagnostic("quota_api_error", "HTTP 403: forbidden")
					return snap, nil
				}
			} else if apiErr.IsRateLimited() {
				// Quota 429: StatusLimited, respect retry timing; no token refresh.
				snap.Status = core.StatusLimited
				snap.Message = "Antigravity quota API rate limited"
				if apiErr.RetryAfter > 0 {
					snap.SetDiagnostic("retry_after", apiErr.RetryAfter.String())
				}
				snap.SetDiagnostic("quota_api_error", "HTTP 429: rate limited")
				return snap, nil
			}
		}
	}

	if err != nil {
		snap.Status = core.StatusError
		snap.Message = "Antigravity quota API request failed"
		snap.SetDiagnostic("quota_api_error", err.Error())
		return snap, nil
	}

	if !geminiLoaded {
		loadGemini(accessToken)
	}
	payload := quotaPayload{
		Model:      sf.Model,
		Quota:      mergeBuckets(quotaMapFromSummary(summary), gemini),
		ReceivedAt: time.Now().UTC(),
		Product:    "antigravity",
		PlanTier:   sf.PlanTier,
		Email:      sf.Email,
	}
	if len(payload.Quota) == 0 {
		snap.Status = core.StatusError
		snap.Message = "Antigravity quota API returned no buckets"
		return snap, nil
	}

	projectSnapshot(&snap, payload)
	snap.Raw["quota_api"] = fmt.Sprintf("ok (%d buckets)", len(payload.Quota))
	snap.Raw["quota_source"] = "retrieveUserQuotaSummary"
	if len(gemini) > 0 {
		snap.Raw["quota_source"] += "+fetchAvailableModels"
	}
	return snap, nil
}

// mergeBuckets adds extra buckets that the summary did not already report.
func mergeBuckets(base, extra map[string]quotaBucketState) map[string]quotaBucketState {
	for k, v := range extra {
		if _, ok := base[k]; !ok {
			base[k] = v
		}
	}
	return base
}

func resolveStatusFilePath(acct core.AccountConfig) string {
	if p := strings.TrimSpace(acct.Path("status_file", "")); p != "" {
		return p
	}
	stateDir, err := telemetry.DefaultStateDir()
	if err != nil || strings.TrimSpace(stateDir) == "" {
		return ""
	}
	if box := boxName(acct); box != "" {
		candidate := filepath.Join(stateDir, fmt.Sprintf("antigravity-%s-status.json", box))
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	candidate := filepath.Join(stateDir, "antigravity-status.json")
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}
	return ""
}

func loadStatusFile(path string) (quotaPayload, bool) {
	if strings.TrimSpace(path) == "" {
		return quotaPayload{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return quotaPayload{}, false
	}
	var p quotaPayload
	if err := json.Unmarshal(data, &p); err != nil {
		return quotaPayload{}, false
	}
	return p, true
}

func retryAfterAuth401(ctx context.Context, acct core.AccountConfig, baseURL string, client *http.Client, snap *core.UsageSnapshot) (quotaSummaryResponse, string, error) {
	newAccessToken, tokenPath, _, refreshErr := ensureAccessToken(ctx, acct, client, true)
	if refreshErr != nil {
		return quotaSummaryResponse{}, "", refreshErr
	}
	summary, err := retrieveUserQuotaSummary(ctx, newAccessToken, baseURL, client)
	if err != nil {
		return quotaSummaryResponse{}, "", err
	}
	snap.Raw["oauth_status"] = "refreshed_after_401"
	if tokenPath != "" {
		snap.Raw["oauth_token_file"] = tokenPath
	}
	return summary, newAccessToken, nil
}

func projectSnapshot(snap *core.UsageSnapshot, payload quotaPayload) {
	if snap == nil {
		return
	}

	if payload.Product != "" {
		snap.SetAttribute("product", payload.Product)
	}
	if payload.PlanTier != "" {
		snap.SetAttribute("plan_tier", payload.PlanTier)
	}
	if payload.Email != "" {
		snap.SetAttribute("account_email", payload.Email)
	}
	if payload.Model.DisplayName != "" {
		snap.SetAttribute("model", payload.Model.DisplayName)
	} else if payload.Model.ID != "" {
		snap.SetAttribute("model", payload.Model.ID)
	}
	if payload.Model.ID != "" {
		snap.SetAttribute("model_id", payload.Model.ID)
	}

	snap.Timestamp = payloadReceivedAt(payload)
	snap.Status = statusFromQuota(snap, payload)

	projectQuotaMetrics(snap, payload)

	if snap.Message == "" {
		snap.Message = "Antigravity quota"
	}
}

// Deprecated: EnrichSnapshots was historically used by presentations on manual refresh.
// Presentations now consume shared usage directly from the daemon.
// Retained as a retired compatibility wrapper for testing.
func (p *Provider) EnrichSnapshots(ctx context.Context, accounts []core.AccountConfig, snaps map[string]core.UsageSnapshot) {
	if p == nil {
		return
	}
	shared.EnrichSnapshotsWithFetch(ctx, providerID, p.Fetch, accounts, snaps, shared.OverlayLiveFetch)
}

func projectQuotaMetrics(snap *core.UsageSnapshot, payload quotaPayload) {
	keys := make([]string, 0, len(payload.Quota))
	for key := range payload.Quota {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	now := time.Now().UTC()
	receivedAt := payloadReceivedAt(payload)

	modelID := strings.TrimSpace(payload.Model.ID)
	modelName := strings.TrimSpace(payload.Model.DisplayName)
	if modelName == "" && snap != nil {
		modelName = snap.Attributes["model"]
	}
	if modelID == "" && snap != nil {
		modelID = snap.Attributes["model_id"]
	}
	if modelName == "" {
		modelName = modelID
	}
	modelLower := strings.ToLower(modelName)
	activePool := ""
	if strings.Contains(modelLower, "gemini") {
		activePool = "gemini"
	} else if strings.Contains(modelLower, "claude") || strings.Contains(modelLower, "sonnet") || strings.Contains(modelLower, "opus") || strings.Contains(modelLower, "3p") || strings.Contains(modelLower, "gpt") {
		activePool = "claude"
	}

	isForActivePool := func(name string) bool {
		lower := strings.ToLower(name)
		if activePool == "gemini" {
			return strings.Contains(lower, "gemini")
		}
		if activePool == "claude" {
			return strings.Contains(lower, "claude") || strings.Contains(lower, "3p") || strings.Contains(lower, "opus") || strings.Contains(lower, "sonnet")
		}
		return true
	}

	worst := 1.0
	worstName := ""
	found := false
	for _, name := range keys {
		quota := payload.Quota[name]
		if quota.RemainingFraction == nil {
			continue
		}
		remaining := clamp(*quota.RemainingFraction, 0, 1)
		cleanName := sanitizeMetricName(name)

		window := "quota"
		var period time.Duration
		if strings.Contains(cleanName, "5h") {
			window = "5h"
			period = 5 * time.Hour
		} else if strings.Contains(cleanName, "weekly") || strings.Contains(cleanName, "7d") {
			window = "7d"
			period = 7 * 24 * time.Hour
		}

		reset := quotaResetTime(quota, receivedAt)

		// If the quota reset timestamp is in the past, the reset event has already occurred.
		// Advance the reset timestamp by the window period until it represents the upcoming reset,
		// and reset the remaining fraction to 1.0 (100% remaining).
		if !reset.IsZero() && period > 0 && reset.Before(now) {
			for reset.Before(now) {
				reset = reset.Add(period)
			}
			remaining = 1.0
		}

		remainingPercent := remaining * 100

		metric := core.Metric{
			Limit:     core.Float64Ptr(100),
			Used:      core.Float64Ptr(100 - remainingPercent),
			Remaining: core.Float64Ptr(remainingPercent),
			Unit:      "%",
			Window:    window,
		}

		key := "quota_" + cleanName
		snap.Metrics[key] = metric

		if !reset.IsZero() {
			snap.Resets[key] = reset
			snap.Resets[key+"_reset"] = reset
		}

		// Alias 3p keys to claude keys for backward and cross-widget compatibility
		if cleanName == "3p_5h" {
			snap.Metrics["quota_claude_5h"] = metric
			if !reset.IsZero() {
				snap.Resets["quota_claude_5h"] = reset
				snap.Resets["quota_claude_5h_reset"] = reset
			}
		} else if cleanName == "3p_weekly" {
			snap.Metrics["quota_claude_weekly"] = metric
			if !reset.IsZero() {
				snap.Resets["quota_claude_weekly"] = reset
				snap.Resets["quota_claude_weekly_reset"] = reset
			}
		}

		if !quota.Disabled {
			if !found || (isForActivePool(name) && !isForActivePool(worstName)) || (isForActivePool(name) == isForActivePool(worstName) && remaining < worst) {
				worst = remaining
				worstName = name
				found = true
			}
		}
	}

	// Synthesize the weekly window if only 5h was emitted. fetchAvailableModels
	// reports each model's binding (lowest) limit, so a 5h report means the
	// weekly fraction is at least as high: exact when 5h is full, a
	// conservative lower bound otherwise. No reset time is known.
	if _, hasGeminiWk := snap.Metrics["quota_gemini_weekly"]; !hasGeminiWk {
		if g5, hasGemini5h := snap.Metrics["quota_gemini_5h"]; hasGemini5h && g5.Remaining != nil {
			rem := *g5.Remaining
			snap.Metrics["quota_gemini_weekly"] = core.Metric{
				Limit:     core.Float64Ptr(100),
				Used:      core.Float64Ptr(100 - rem),
				Remaining: core.Float64Ptr(rem),
				Unit:      "%",
				Window:    "7d",
			}
			snap.SetDiagnostic("gemini_weekly", "derived from the 5h report (lower bound)")
		}
	}

	// Synthesize 5h window if only weekly was emitted.
	if _, hasGemini5h := snap.Metrics["quota_gemini_5h"]; !hasGemini5h {
		if gWk, hasGeminiWk := snap.Metrics["quota_gemini_weekly"]; hasGeminiWk && gWk.Remaining != nil {
			rem := 100.0
			if *gWk.Remaining <= 0 {
				rem = 0.0
			}
			snap.Metrics["quota_gemini_5h"] = core.Metric{
				Limit:     core.Float64Ptr(100),
				Used:      core.Float64Ptr(100 - rem),
				Remaining: core.Float64Ptr(rem),
				Unit:      "%",
				Window:    "5h",
			}
		}
	}
	if _, hasClaude5h := snap.Metrics["quota_claude_5h"]; !hasClaude5h {
		if cWk, hasClaudeWk := snap.Metrics["quota_claude_weekly"]; hasClaudeWk && cWk.Remaining != nil {
			rem := 100.0
			if *cWk.Remaining <= 0 {
				rem = 0.0
			}
			snap.Metrics["quota_claude_5h"] = core.Metric{
				Limit:     core.Float64Ptr(100),
				Used:      core.Float64Ptr(100 - rem),
				Remaining: core.Float64Ptr(rem),
				Unit:      "%",
				Window:    "5h",
			}
			snap.Metrics["quota_3p_5h"] = snap.Metrics["quota_claude_5h"]
		}
	}

	if !found {
		return
	}

	var overallRemaining float64
	geminiRem, hasGemini := getPoolRemainingFraction(payload, "gemini")
	claudeRem, hasClaude := getPoolRemainingFraction(payload, "claude", "3p", "opus", "sonnet")

	if hasGemini && hasClaude {
		if activePool == "gemini" {
			overallRemaining = geminiRem
		} else if activePool == "claude" {
			overallRemaining = claudeRem
		} else {
			overallRemaining = math.Max(geminiRem, claudeRem)
		}
	} else if hasGemini {
		overallRemaining = geminiRem
	} else if hasClaude {
		overallRemaining = claudeRem
	} else if found {
		overallRemaining = worst
	} else {
		overallRemaining = 1.0
	}

	remainingPercent := overallRemaining * 100
	snap.Metrics["quota"] = core.Metric{
		Limit:     core.Float64Ptr(100),
		Used:      core.Float64Ptr(100 - remainingPercent),
		Remaining: core.Float64Ptr(remainingPercent),
		Unit:      "%",
		Window:    "quota",
	}
	if quota, ok := payload.Quota[worstName]; ok {
		if reset := quotaResetTime(quota, payloadReceivedAt(payload)); !reset.IsZero() {
			snap.Resets["quota"] = reset
			snap.Resets["quota_reset"] = reset
		}
	}
}

func getPoolRemainingFraction(payload quotaPayload, poolKeywords ...string) (float64, bool) {
	worst := 1.0
	found := false
	for name, quota := range payload.Quota {
		if quota.RemainingFraction == nil || quota.Disabled {
			continue
		}
		cleanName := strings.ToLower(sanitizeMetricName(name))
		matches := false
		for _, kw := range poolKeywords {
			if strings.Contains(cleanName, kw) {
				matches = true
				break
			}
		}
		if !matches {
			continue
		}
		fraction := clamp(*quota.RemainingFraction, 0, 1)
		if !found || fraction < worst {
			worst = fraction
			found = true
		}
	}
	return worst, found
}

func statusFromQuota(snap *core.UsageSnapshot, payload quotaPayload) core.Status {
	model := ""
	if snap != nil {
		model = strings.ToLower(snap.Attributes["model"])
		if model == "" {
			model = strings.ToLower(snap.Attributes["model_id"])
		}
	}
	if model == "" {
		model = strings.ToLower(payload.Model.DisplayName)
	}
	if model == "" {
		model = strings.ToLower(payload.Model.ID)
	}
	if strings.Contains(model, "gemini") {
		if rem, has := getPoolRemainingFraction(payload, "gemini"); has {
			if rem <= 0 {
				return core.StatusLimited
			}
			if rem < quotaNearLimitRatio {
				return core.StatusNearLimit
			}
			return core.StatusOK
		}
	} else if strings.Contains(model, "claude") || strings.Contains(model, "sonnet") || strings.Contains(model, "opus") || strings.Contains(model, "3p") || strings.Contains(model, "gpt") {
		if rem, has := getPoolRemainingFraction(payload, "claude", "3p", "opus", "sonnet"); has {
			if rem <= 0 {
				return core.StatusLimited
			}
			if rem < quotaNearLimitRatio {
				return core.StatusNearLimit
			}
			return core.StatusOK
		}
	}

	geminiRem, hasGemini := getPoolRemainingFraction(payload, "gemini")
	claudeRem, hasClaude := getPoolRemainingFraction(payload, "claude", "3p", "opus", "sonnet")

	if hasGemini && hasClaude {
		if geminiRem <= 0 && claudeRem <= 0 {
			return core.StatusLimited
		}
		if geminiRem < quotaNearLimitRatio && claudeRem < quotaNearLimitRatio {
			return core.StatusNearLimit
		}
		if (geminiRem <= 0 && claudeRem < quotaNearLimitRatio) || (claudeRem <= 0 && geminiRem < quotaNearLimitRatio) {
			return core.StatusNearLimit
		}
		return core.StatusOK
	}

	worst, ok := worstQuotaFraction(payload)
	if !ok {
		return core.StatusOK
	}
	if worst <= 0 {
		return core.StatusLimited
	}
	if worst < quotaNearLimitRatio {
		return core.StatusNearLimit
	}
	return core.StatusOK
}

func worstQuotaFraction(payload quotaPayload) (float64, bool) {
	worst := 1.0
	found := false
	for _, quota := range payload.Quota {
		if quota.RemainingFraction == nil || quota.Disabled {
			continue
		}
		fraction := clamp(*quota.RemainingFraction, 0, 1)
		if !found || fraction < worst {
			worst = fraction
			found = true
		}
	}
	return worst, found
}

func payloadReceivedAt(payload quotaPayload) time.Time {
	if !payload.ReceivedAt.IsZero() {
		return payload.ReceivedAt.UTC()
	}
	return time.Now().UTC()
}

func quotaResetTime(quota quotaBucketState, receivedAt time.Time) time.Time {
	if reset := strings.TrimSpace(quota.ResetTime); reset != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, reset); err == nil {
			return parsed.UTC()
		}
		if parsed, err := time.Parse(time.RFC3339, reset); err == nil {
			return parsed.UTC()
		}
	}
	if quota.ResetInSeconds != nil && *quota.ResetInSeconds > 0 {
		return receivedAt.Add(time.Duration(*quota.ResetInSeconds) * time.Second)
	}
	return time.Time{}
}

func clamp(value, min, max float64) float64 {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

func sanitizeMetricName(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var b strings.Builder
	lastUnderscore := false
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnderscore = false
			continue
		}
		if !lastUnderscore && b.Len() > 0 {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	return strings.Trim(b.String(), "_")
}
