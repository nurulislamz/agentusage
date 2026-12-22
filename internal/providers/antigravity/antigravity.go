// Package antigravity fetches Antigravity account quota from Google's
// Cloud Code internal API using each box's local OAuth token.
package antigravity

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const (
	providerID          = "antigravity"
	defaultAccountID    = "antigravity"
	quotaNearLimitRatio = 0.15
)

// Provider exposes Antigravity quota via retrieveUserQuotaSummary.
type Provider struct {
	shared.Base
}

// New returns the Antigravity provider.
func New() *Provider {
	return &Provider{
		Base: shared.NewBase(core.ProviderSpec{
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
			Dashboard: shared.Dashboard([]string{
				"quota_gemini_5h",
				"quota_gemini_weekly",
				"quota_claude_5h",
				"quota_claude_weekly",
				"quota_opus_sonnet_5h",
				"quota_opus_sonnet_weekly",
				"quota_gemini",
				"quota_claude",
				"quota_opus_sonnet",
				"quota_gemini_flash",
				"quota_gemini_pro",
			}, map[string]string{
				"quota_gemini_5h":          "Gemini (5h Limit)",
				"quota_gemini_weekly":      "Gemini (Weekly)",
				"quota_gemini":             "Gemini Quota",
				"quota_gemini_flash":       "Gemini Flash",
				"quota_gemini_pro":         "Gemini Pro",
				"quota_claude_5h":          "Claude/Opus (5h Limit)",
				"quota_claude_weekly":      "Claude/Opus (Weekly)",
				"quota_3p_5h":              "Claude/3P (5h Limit)",
				"quota_3p_weekly":          "Claude/3P (Weekly)",
				"quota_3p":                 "Claude/3P Quota",
				"quota_opus_sonnet_5h":     "Opus/Sonnet (5h Limit)",
				"quota_opus_sonnet_weekly": "Opus/Sonnet (Weekly)",
				"quota_claude":             "Claude Quota",
				"quota_opus_sonnet":        "Opus/Sonnet Quota",
				"quota":                    "Overall Quota",
			}),
		}),
	}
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
	applyWeeklyResetMemory(&snap, weeklyResetCachePath(acct.ID), time.Now().UTC())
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
	stateDir, err := config.DefaultStateDir()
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

func projectQuotaMetrics(snap *core.UsageSnapshot, payload quotaPayload) {
	keys := slices.Sorted(maps.Keys(payload.Quota))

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
		remaining := min(max(*quota.RemainingFraction, 0), 1)
		cleanName := shared.SanitizeMetricName(name)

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
		cleanName := shared.SanitizeMetricName(name)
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
		fraction := min(max(*quota.RemainingFraction, 0), 1)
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
		fraction := min(max(*quota.RemainingFraction, 0), 1)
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

// fetchAvailableModels reports only each model's binding limit, so while the
// Gemini 5h window binds the weekly reset time is not returned at all. We
// remember the last weekly reset seen for each account and reuse it while it
// is still in the future.

type weeklyResetCache struct {
	GeminiWeeklyReset time.Time `json:"gemini_weekly_reset"`
}

func weeklyResetCachePath(acctID string) string {
	stateDir, err := config.DefaultStateDir()
	if err != nil || strings.TrimSpace(stateDir) == "" || strings.TrimSpace(acctID) == "" {
		return ""
	}
	name := strings.NewReplacer("/", "_", "\\", "_").Replace(acctID)
	return filepath.Join(stateDir, fmt.Sprintf("%s-weekly-reset.json", name))
}

func loadWeeklyResetCache(path string) (weeklyResetCache, bool) {
	if path == "" {
		return weeklyResetCache{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return weeklyResetCache{}, false
	}
	var c weeklyResetCache
	if json.Unmarshal(data, &c) != nil || c.GeminiWeeklyReset.IsZero() {
		return weeklyResetCache{}, false
	}
	return c, true
}

func saveWeeklyResetCache(path string, c weeklyResetCache) {
	if path == "" {
		return
	}
	data, err := json.Marshal(c)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = core.WriteFileAtomic(path, data)
}

// applyWeeklyResetMemory stores a reported Gemini weekly reset, or fills a
// missing one from the last reported value when it has not yet passed.
func applyWeeklyResetMemory(snap *core.UsageSnapshot, path string, now time.Time) {
	if snap == nil || path == "" {
		return
	}
	if _, ok := snap.Metrics["quota_gemini_weekly"]; !ok {
		return
	}
	if reset, ok := snap.Resets["quota_gemini_weekly"]; ok && !reset.IsZero() {
		saveWeeklyResetCache(path, weeklyResetCache{GeminiWeeklyReset: reset.UTC()})
		return
	}
	cached, ok := loadWeeklyResetCache(path)
	if !ok || !cached.GeminiWeeklyReset.After(now) {
		snap.SetDiagnostic("gemini_weekly_reset", "unknown: Google reports it only while the weekly limit binds")
		return
	}
	snap.Resets["quota_gemini_weekly"] = cached.GeminiWeeklyReset
	snap.Resets["quota_gemini_weekly_reset"] = cached.GeminiWeeklyReset
	snap.SetDiagnostic("gemini_weekly_reset", "last reported by Google")
}

type pingMetricsState struct {
	mu           sync.RWMutex
	pingsByLabel map[string]int64
	durations    map[string]float64
	lastPingTime map[string]int64
	lastStatus   map[string]int
}

var pingMetrics = &pingMetricsState{
	pingsByLabel: make(map[string]int64),
	durations:    make(map[string]float64),
	lastPingTime: make(map[string]int64),
	lastStatus:   make(map[string]int),
}

func syncFromDiskLog(pings map[string]int64, durations map[string]float64, lastTimes map[string]int64, lastStatus map[string]int) {
	home, _ := os.UserHomeDir()
	if home == "" {
		return
	}
	logFile := filepath.Join(home, ".local", "state", "agentusage", "agy-pings.log")
	f, err := os.Open(logFile)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 5 {
			continue
		}
		tsStr := parts[0]
		parsedTs, _ := time.Parse(time.RFC3339, tsStr)

		var box, acct, reason, status string
		var durationMs int64
		for _, part := range parts[1:] {
			if strings.HasPrefix(part, "box=") {
				box = strings.TrimPrefix(part, "box=")
			} else if strings.HasPrefix(part, "account=") {
				acct = strings.TrimPrefix(part, "account=")
			} else if strings.HasPrefix(part, "reason=") {
				reason = strings.TrimPrefix(part, "reason=")
			} else if strings.HasPrefix(part, "status=") {
				status = strings.TrimPrefix(part, "status=")
			} else if strings.HasPrefix(part, "duration_ms=") {
				fmt.Sscanf(strings.TrimPrefix(part, "duration_ms="), "%d", &durationMs)
			}
		}
		if box == "" {
			box = "default"
		}
		if acct == "" {
			acct = "antigravity"
		}
		if reason == "" {
			reason = "unknown"
		}
		if status == "" {
			status = "success"
		}
		statusVal := 0
		if status == "success" {
			statusVal = 1
		}

		key := fmt.Sprintf("%s|%s|%s|%s", box, acct, reason, status)
		pings[key]++
		durations[box] = float64(durationMs) / 1000.0
		if parsedTs.Unix() >= lastTimes[box] {
			lastTimes[box] = parsedTs.Unix()
			lastStatus[box] = statusVal
		}
	}
}

// WritePrometheusMetrics serializes recorded agy-box metrics to w in Prometheus format.
func WritePrometheusMetrics(w io.Writer) {
	// Replay from persistent log to merge metrics across processes
	pings := make(map[string]int64)
	durations := make(map[string]float64)
	lastTimes := make(map[string]int64)
	lastStatuses := make(map[string]int)

	syncFromDiskLog(pings, durations, lastTimes, lastStatuses)

	pingMetrics.mu.RLock()
	// Merge in-memory metrics (takes precedence for recent live counts if file wasn't written)
	for k, v := range pingMetrics.pingsByLabel {
		if _, exists := pings[k]; !exists {
			pings[k] = v
		}
	}
	for b, d := range pingMetrics.durations {
		durations[b] = d
	}
	for b, t := range pingMetrics.lastPingTime {
		if t >= lastTimes[b] {
			lastTimes[b] = t
			lastStatuses[b] = pingMetrics.lastStatus[b]
		}
	}
	pingMetrics.mu.RUnlock()

	fmt.Fprintln(w, "# HELP agy_box_pings_total Total count of agy-box ping invocations")
	fmt.Fprintln(w, "# TYPE agy_box_pings_total counter")
	keys := slices.Sorted(maps.Keys(pings))
	for _, k := range keys {
		parts := strings.Split(k, "|")
		if len(parts) == 4 {
			fmt.Fprintf(w, "agy_box_pings_total{box=%q,account_id=%q,reason=%q,status=%q} %d\n",
				parts[0], parts[1], parts[2], parts[3], pings[k])
		}
	}

	fmt.Fprintln(w, "# HELP agy_box_ping_duration_seconds Duration of last agy-box ping in seconds")
	fmt.Fprintln(w, "# TYPE agy_box_ping_duration_seconds gauge")
	boxes := slices.Sorted(maps.Keys(durations))
	for _, b := range boxes {
		fmt.Fprintf(w, "agy_box_ping_duration_seconds{box=%q} %.4f\n", b, durations[b])
	}

	fmt.Fprintln(w, "# HELP agy_box_last_ping_timestamp_seconds Unix timestamp of last agy-box ping")
	fmt.Fprintln(w, "# TYPE agy_box_last_ping_timestamp_seconds gauge")
	for _, b := range boxes {
		if ts, ok := lastTimes[b]; ok && ts > 0 {
			fmt.Fprintf(w, "agy_box_last_ping_timestamp_seconds{box=%q} %d\n", b, ts)
		}
	}

	fmt.Fprintln(w, "# HELP agy_box_last_ping_status Status of last agy-box ping (1=success, 0=error)")
	fmt.Fprintln(w, "# TYPE agy_box_last_ping_status gauge")
	for _, b := range boxes {
		if st, ok := lastStatuses[b]; ok {
			fmt.Fprintf(w, "agy_box_last_ping_status{box=%q} %d\n", b, st)
		}
	}
}
