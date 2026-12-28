// Package antigravity fetches Antigravity account quota from Google's
// Cloud Code internal API using each box's local OAuth token.
package antigravity

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const (
	providerID        = "antigravity"
	defaultAccountID  = "antigravity"
	nearLimitFraction = 0.15
)

// Provider exposes Antigravity quota via retrieveUserQuotaSummary.
type Provider struct {
	shared.Base
}

// New returns the Antigravity provider.
func New() *Provider {
	return &Provider{
		Base: shared.NewBase(core.ProviderSpec{
			ID:   providerID,
			Name: "Antigravity CLI",
			Dashboard: core.DashboardWidget{
				{"quota_gemini_5h", "Gemini (5h Limit)"},
				{"quota_gemini_weekly", "Gemini (Weekly)"},
				{"quota_claude_5h", "Claude/Opus (5h Limit)"},
				{"quota_claude_weekly", "Claude/Opus (Weekly)"},
				{"quota_opus_sonnet_5h", "Opus/Sonnet (5h Limit)"},
				{"quota_opus_sonnet_weekly", "Opus/Sonnet (Weekly)"},
				{"quota_gemini", "Gemini Quota"},
				{"quota_claude", "Claude Quota"},
				{"quota_opus_sonnet", "Opus/Sonnet Quota"},
				{"quota_gemini_flash", "Gemini Flash"},
				{"quota_gemini_pro", "Gemini Pro"},
			},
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
	fail := func(status core.Status, message, diagnostic, detail string) (core.UsageSnapshot, error) {
		snap.Status, snap.Message = status, message
		snap.SetDiagnostic(diagnostic, detail)
		return snap, nil
	}

	var sf quotaPayload
	if model := acct.Hint("model", ""); model != "" {
		snap.SetAttribute("model", model)
		sf.Model.DisplayName = model
	}

	accessToken, err := ensureAccessToken(ctx, acct, p.Client(), false)
	var authErr *authError
	switch {
	case errors.As(err, &authErr):
		return fail(core.StatusAuth, "Antigravity OAuth token unavailable", "auth_error", authErr.Message)
	case err != nil:
		return fail(core.StatusError, "Antigravity token renewal failed", "auth_error", err.Error())
	}

	baseURL := acct.Hint("quota_endpoint", defaultQuotaEndpoint)
	const rejected = "Antigravity quota API rejected credentials"
	summary, err := retrieveUserQuotaSummary(ctx, accessToken, baseURL, p.Client())
	var httpErr *shared.HTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusUnauthorized {
		// The stored expiry can lie: force one refresh, then retry once.
		if accessToken, err = ensureAccessToken(ctx, acct, p.Client(), true); err == nil {
			summary, err = retrieveUserQuotaSummary(ctx, accessToken, baseURL, p.Client())
		}
		if err != nil {
			return fail(core.StatusAuth, rejected, "quota_api_error", "HTTP 401: unauthorized on retry")
		}
	}
	// Accounts without the Claude/GPT group get 403 from the summary but may
	// still have Gemini quotas from fetchAvailableModels.
	forbidden := err != nil && httpErr != nil && httpErr.StatusCode == http.StatusForbidden
	if err != nil && !forbidden {
		if httpErr != nil && httpErr.StatusCode == http.StatusTooManyRequests {
			return fail(core.StatusLimited, "Antigravity quota API rate limited", "quota_api_error", "HTTP 429: rate limited")
		}
		return fail(core.StatusError, "Antigravity quota API request failed", "quota_api_error", err.Error())
	}

	models, err := fetchAvailableModels(ctx, accessToken, baseURL, p.Client())
	if err != nil {
		snap.SetDiagnostic("models_api_error", err.Error())
	}
	gemini := geminiBuckets(models, time.Now())
	if forbidden && len(gemini) == 0 {
		return fail(core.StatusAuth, rejected, "quota_api_error", "HTTP 403: forbidden")
	}

	// The summary wins over buckets both endpoints report.
	maps.Copy(gemini, quotaMapFromSummary(summary))
	if len(gemini) == 0 {
		return fail(core.StatusError, "Antigravity quota API returned no buckets", "", "")
	}
	sf.Quota, sf.ReceivedAt = gemini, time.Now().UTC()
	projectSnapshot(&snap, sf)
	applyWeeklyResetMemory(&snap, weeklyResetCachePath(acct.ID), time.Now().UTC())
	return snap, nil
}

type quota struct {
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time,omitempty"`
	ResetInSeconds    *int64   `json:"reset_in_seconds,omitempty"`
	Disabled          bool     `json:"disabled,omitempty"`
}

func (q *quota) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] != '{' {
		return json.Unmarshal(data, &q.RemainingFraction)
	}
	type plain quota
	return json.Unmarshal(data, (*plain)(q))
}

func (q quota) resetAt(receivedAt time.Time) time.Time {
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(q.ResetTime)); err == nil {
		return t.UTC()
	}
	if q.ResetInSeconds != nil && *q.ResetInSeconds > 0 {
		return receivedAt.Add(time.Duration(*q.ResetInSeconds) * time.Second)
	}
	return time.Time{}
}

func containsAny(s string, subs ...string) bool {
	return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(s, sub) })
}

func fractionStatus(remaining float64) core.Status {
	switch {
	case remaining <= 0:
		return core.StatusLimited
	case remaining < nearLimitFraction:
		return core.StatusNearLimit
	}
	return core.StatusOK
}

func worstQuota(quotas map[string]quota, keywords ...string) (worst float64, found bool) {
	worst = 1
	for name, q := range quotas {
		if q.RemainingFraction == nil || q.Disabled || (len(keywords) > 0 && !containsAny(shared.SanitizeMetricName(name), keywords...)) {
			continue
		}
		worst, found = min(worst, max(*q.RemainingFraction, 0)), true
	}
	return worst, found
}

func applyQuota(snap *core.UsageSnapshot, name string, q quota, receivedAt, now time.Time) (key string, remaining float64, ok bool) {
	if q.RemainingFraction == nil {
		return "", 0, false
	}
	remaining = min(max(*q.RemainingFraction, 0), 1)
	clean := shared.SanitizeMetricName(name)
	window, period := "quota", time.Duration(0)
	if strings.Contains(clean, "5h") {
		window, period = "5h", 5*time.Hour
	} else if containsAny(clean, "weekly", "7d") {
		window, period = "7d", 7*24*time.Hour
	}
	reset := q.resetAt(receivedAt)
	if !reset.IsZero() && period > 0 && reset.Before(now) {
		for reset.Before(now) {
			reset = reset.Add(period)
		}
		remaining = 1
	}
	key = "quota_" + clean
	snap.Metrics[key] = shared.Percent(remaining*100, window)
	if !reset.IsZero() {
		snap.Resets[key] = reset
	}
	return key, remaining, true
}

func projectSnapshot(snap *core.UsageSnapshot, payload quotaPayload) {
	snap.EnsureMaps()
	snap.SetAttribute("plan_tier", payload.PlanTier)
	snap.SetAttribute("model", cmp.Or(payload.Model.DisplayName, payload.Model.ID))
	if payload.ReceivedAt.IsZero() {
		payload.ReceivedAt = time.Now()
	}
	snap.Timestamp = payload.ReceivedAt.UTC()
	overall, status := evaluateQuota(snap, payload)
	snap.Status = status
	projectQuotaMetrics(snap, payload, overall)
	snap.Message = cmp.Or(snap.Message, "Antigravity quota")
}

// Gemini and Claude/GPT models draw on separate quota pools.
var (
	geminiPool = []string{"gemini"}
	claudePool = []string{"claude", "3p", "opus", "sonnet"}
)

// activePool is the pool the selected model draws on, or nil when unknown.
func activePool(snap *core.UsageSnapshot, payload quotaPayload) []string {
	model := strings.ToLower(core.FirstNonEmpty(payload.Model.DisplayName, snap.Attributes["model"], payload.Model.ID))
	switch {
	case containsAny(model, geminiPool...):
		return geminiPool
	case containsAny(model, claudePool...), strings.Contains(model, "gpt"):
		return claudePool
	}
	return nil
}

// evaluateQuota returns the overall remaining share (0-1) and derived status.
// With an active model its pool governs both; with both pools present and no
// active model the healthier pool governs (since either can still be used);
// otherwise the worst bucket across all pools governs.
func evaluateQuota(snap *core.UsageSnapshot, payload quotaPayload) (float64, core.Status) {
	if pool := activePool(snap, payload); pool != nil {
		if remaining, ok := worstQuota(payload.Quota, pool...); ok {
			return remaining, fractionStatus(remaining)
		}
	}
	gemini, hasGemini := worstQuota(payload.Quota, geminiPool...)
	claude, hasClaude := worstQuota(payload.Quota, claudePool...)
	if hasGemini && hasClaude {
		best := max(gemini, claude)
		return best, fractionStatus(best)
	}
	worst, _ := worstQuota(payload.Quota)
	switch {
	case hasGemini:
		return gemini, fractionStatus(worst)
	case hasClaude:
		return claude, fractionStatus(worst)
	}
	return worst, fractionStatus(worst)
}

func projectQuotaMetrics(snap *core.UsageSnapshot, payload quotaPayload, overall float64) {
	now := time.Now().UTC()
	receivedAt := payload.ReceivedAt
	if receivedAt.IsZero() {
		receivedAt = now
	}
	pool := activePool(snap, payload)
	worst, worstName, worstActive := 2.0, "", false
	for _, name := range slices.Sorted(maps.Keys(payload.Quota)) {
		q := payload.Quota[name]
		key, remaining, ok := applyQuota(snap, name, q, receivedAt, now)
		if !ok {
			continue
		}
		// Widgets know the third-party pool by its Claude name too.
		if window, isThirdParty := strings.CutPrefix(key, "quota_3p_"); isThirdParty && (window == "5h" || window == "weekly") {
			snap.Metrics["quota_claude_"+window] = snap.Metrics[key]
			if !snap.Resets[key].IsZero() {
				snap.Resets["quota_claude_"+window] = snap.Resets[key]
			}
		}
		active := pool == nil || containsAny(strings.ToLower(name), pool...)
		if !q.Disabled && ((active && !worstActive) || (active == worstActive && remaining < worst)) {
			worst, worstName, worstActive = remaining, name, active
		}
	}

	// A weekly report alone means the 5h window is untouched, unless the
	// weekly quota is gone.
	for _, name := range []string{"quota_gemini", "quota_claude"} {
		weekly, hasWeekly := snap.Metrics[name+"_weekly"]
		if _, has5h := snap.Metrics[name+"_5h"]; !hasWeekly || has5h {
			continue
		}
		remaining := 100.0
		if *weekly.Remaining <= 0 {
			remaining = 0
		}
		snap.Metrics[name+"_5h"] = shared.Percent(remaining, "5h")
		if name == "quota_claude" {
			snap.Metrics["quota_3p_5h"] = snap.Metrics[name+"_5h"]
		}
	}

	if worstName != "" {
		snap.Metrics["quota"] = shared.Percent(overall*100, "quota")
		if reset := payload.Quota[worstName].resetAt(receivedAt); !reset.IsZero() {
			snap.Resets["quota"] = reset
		}
	}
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
	if err != nil || stateDir == "" || strings.TrimSpace(acctID) == "" {
		return ""
	}
	name := strings.NewReplacer("/", "_", "\\", "_").Replace(acctID)
	return filepath.Join(stateDir, name+"-weekly-reset.json")
}

// applyWeeklyResetMemory stores a reported Gemini weekly reset, or fills a
// missing one from the last reported value when it has not yet passed.
func applyWeeklyResetMemory(snap *core.UsageSnapshot, path string, now time.Time) {
	const key = "quota_gemini_weekly"
	if _, ok := snap.Metrics[key]; !ok || path == "" {
		return
	}
	if reset := snap.Resets[key]; !reset.IsZero() {
		if data, err := json.Marshal(weeklyResetCache{GeminiWeeklyReset: reset.UTC()}); err == nil {
			_ = os.MkdirAll(filepath.Dir(path), 0o755)
			_ = core.WriteFileAtomic(path, data)
		}
		return
	}
	var cached weeklyResetCache
	if !shared.ReadJSON(path, &cached) || !cached.GeminiWeeklyReset.After(now) {
		return
	}
	snap.Resets[key] = cached.GeminiWeeklyReset
}
