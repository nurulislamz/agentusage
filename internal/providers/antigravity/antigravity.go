// Package antigravity fetches Antigravity account quota from Google's
// Cloud Code internal API using each box's local OAuth token.
package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const (
	providerID       = "antigravity"
	defaultAccountID = "antigravity"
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
	fail := func(status core.Status, message, diagnostic, detail string) (core.UsageSnapshot, error) {
		snap.Status, snap.Message = status, message
		snap.SetDiagnostic(diagnostic, detail)
		return snap, nil
	}

	snap.SetAttribute("box", boxName(acct))
	statusFile := resolveStatusFilePath(acct)
	var sf quotaPayload
	if !shared.ReadJSON(statusFile, &sf) {
		sf, statusFile = quotaPayload{}, ""
	}
	setIdentity(&snap, sf)
	if model := acct.Hint("model", ""); model != "" {
		snap.SetAttribute("model", model)
		sf.Model.DisplayName = model
	}

	accessToken, tokenPath, refreshed, err := ensureAccessToken(ctx, acct, p.Client(), false)
	shared.SetNonEmpty(snap.Raw, map[string]string{
		"config_dir": configDir(acct), "status_file": statusFile, "oauth_token_file": tokenPath,
	})
	var authErr *AuthError
	switch {
	case errors.As(err, &authErr):
		snap.SetDiagnostic("setup", "Sign in to Antigravity so antigravity-oauth-token exists")
		return fail(core.StatusAuth, "Antigravity OAuth token unavailable", "auth_error", authErr.Message)
	case err != nil:
		return fail(core.StatusError, "Antigravity token renewal failed", "auth_error", err.Error())
	case refreshed:
		snap.Raw["oauth_status"] = "refreshed"
	default:
		snap.Raw["oauth_status"] = "valid"
	}

	baseURL := acct.Hint("quota_endpoint", defaultQuotaEndpoint)
	const rejected = "Antigravity quota API rejected credentials"
	summary, err := retrieveUserQuotaSummary(ctx, accessToken, baseURL, p.Client())
	var httpErr *shared.HTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusUnauthorized {
		// The stored expiry can lie: force one refresh, then retry once.
		if accessToken, _, _, err = ensureAccessToken(ctx, acct, p.Client(), true); err == nil {
			summary, err = retrieveUserQuotaSummary(ctx, accessToken, baseURL, p.Client())
		}
		if err != nil {
			return fail(core.StatusAuth, rejected, "quota_api_error", "HTTP 401: unauthorized on retry")
		}
		snap.Raw["oauth_status"] = "refreshed_after_401"
	}
	// Accounts without the Claude/GPT group get 403 from the summary but may
	// still have Gemini quotas from fetchAvailableModels.
	forbidden := err != nil && httpErr != nil && httpErr.StatusCode == http.StatusForbidden
	if err != nil && !forbidden {
		if httpErr != nil && httpErr.StatusCode == http.StatusTooManyRequests {
			if secs, _ := strconv.Atoi(httpErr.Header.Get("Retry-After")); secs > 0 {
				snap.SetDiagnostic("retry_after", (time.Duration(secs) * time.Second).String())
			}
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

	quotaSource := "retrieveUserQuotaSummary"
	if len(gemini) > 0 {
		quotaSource += "+fetchAvailableModels"
	}
	// The summary wins over buckets both endpoints report.
	maps.Copy(gemini, quotaMapFromSummary(summary))
	if len(gemini) == 0 {
		return fail(core.StatusError, "Antigravity quota API returned no buckets", "", "")
	}
	sf.Quota, sf.Product, sf.ReceivedAt = gemini, "antigravity", time.Now().UTC()
	projectSnapshot(&snap, sf)
	applyWeeklyResetMemory(&snap, weeklyResetCachePath(acct.ID), time.Now().UTC())
	snap.Raw["quota_api"] = fmt.Sprintf("ok (%d buckets)", len(sf.Quota))
	snap.Raw["quota_source"] = quotaSource
	return snap, nil
}

func resolveStatusFilePath(acct core.AccountConfig) string {
	if p := strings.TrimSpace(acct.Path("status_file", "")); p != "" {
		return p
	}
	stateDir, err := config.DefaultStateDir()
	if err != nil || stateDir == "" {
		return ""
	}
	for _, name := range []string{"antigravity-" + boxName(acct) + "-status.json", "antigravity-status.json"} {
		if _, err := os.Stat(filepath.Join(stateDir, name)); err == nil {
			return filepath.Join(stateDir, name)
		}
	}
	return ""
}

func projectSnapshot(snap *core.UsageSnapshot, payload quotaPayload) {
	snap.EnsureMaps()
	snap.SetAttribute("product", payload.Product)
	setIdentity(snap, payload)
	if payload.ReceivedAt.IsZero() {
		payload.ReceivedAt = time.Now()
	}
	snap.Timestamp = payload.ReceivedAt.UTC()
	snap.Status = statusFromQuota(snap, payload)
	projectQuotaMetrics(snap, payload)
	snap.Message = cmp.Or(snap.Message, "Antigravity quota")
}

func setIdentity(snap *core.UsageSnapshot, payload quotaPayload) {
	snap.SetAttribute("plan_tier", payload.PlanTier)
	snap.SetAttribute("account_email", payload.Email)
	snap.SetAttribute("model", cmp.Or(payload.Model.DisplayName, payload.Model.ID))
	snap.SetAttribute("model_id", payload.Model.ID)
}

// Gemini and Claude/GPT models draw on separate quota pools.
var (
	geminiPool = []string{"gemini"}
	claudePool = []string{"claude", "3p", "opus", "sonnet"}
)

// activePool is the pool the selected model draws on, or nil when unknown.
func activePool(snap *core.UsageSnapshot, payload quotaPayload) []string {
	model := strings.ToLower(core.FirstNonEmpty(payload.Model.DisplayName, snap.Attributes["model"], payload.Model.ID, snap.Attributes["model_id"]))
	switch {
	case shared.ContainsAny(model, geminiPool...):
		return geminiPool
	case shared.ContainsAny(model, claudePool...), strings.Contains(model, "gpt"):
		return claudePool
	}
	return nil
}

// overallQuota is the share left for the active model's pool. With no known
// model it is the healthier pool's, since either can still be used, or the
// worst bucket when the names match neither pool.
func overallQuota(snap *core.UsageSnapshot, payload quotaPayload) float64 {
	if pool := activePool(snap, payload); pool != nil {
		if remaining, ok := shared.WorstQuota(payload.Quota, pool...); ok {
			return remaining
		}
	}
	gemini, hasGemini := shared.WorstQuota(payload.Quota, geminiPool...)
	claude, hasClaude := shared.WorstQuota(payload.Quota, claudePool...)
	switch {
	case hasGemini && hasClaude:
		return max(gemini, claude)
	case hasGemini:
		return gemini
	case hasClaude:
		return claude
	}
	worst, _ := shared.WorstQuota(payload.Quota)
	return worst
}

func projectQuotaMetrics(snap *core.UsageSnapshot, payload quotaPayload) {
	now := time.Now().UTC()
	receivedAt := payload.ReceivedAt
	if receivedAt.IsZero() {
		receivedAt = now
	}
	pool := activePool(snap, payload)
	worst, worstName, worstActive := 2.0, "", false
	for _, name := range slices.Sorted(maps.Keys(payload.Quota)) {
		quota := payload.Quota[name]
		key, remaining, ok := shared.ApplyQuota(snap, name, quota, receivedAt, now)
		if !ok {
			continue
		}
		// Widgets know the third-party pool by its Claude name too.
		if window, isThirdParty := strings.CutPrefix(key, "quota_3p_"); isThirdParty && (window == "5h" || window == "weekly") {
			snap.Metrics["quota_claude_"+window] = snap.Metrics[key]
			shared.SetReset(snap, "quota_claude_"+window, snap.Resets[key])
		}
		active := pool == nil || shared.ContainsAny(strings.ToLower(name), pool...)
		if !quota.Disabled && ((active && !worstActive) || (active == worstActive && remaining < worst)) {
			worst, worstName, worstActive = remaining, name, active
		}
	}

	// fetchAvailableModels reports each model's binding (lowest) limit, so a
	// 5h report means the weekly fraction is at least as high: exact when 5h
	// is full, a conservative lower bound otherwise. No reset time is known.
	fiveHour, has5h := snap.Metrics["quota_gemini_5h"]
	if _, hasWeekly := snap.Metrics["quota_gemini_weekly"]; has5h && !hasWeekly {
		snap.Metrics["quota_gemini_weekly"] = shared.Percent(*fiveHour.Remaining, "7d")
		snap.SetDiagnostic("gemini_weekly", "derived from the 5h report (lower bound)")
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
		snap.Metrics["quota"] = shared.Percent(overallQuota(snap, payload)*100, "quota")
		shared.SetReset(snap, "quota", payload.Quota[worstName].ResetAt(receivedAt))
	}
}

func statusFromQuota(snap *core.UsageSnapshot, payload quotaPayload) core.Status {
	_, hasGemini := shared.WorstQuota(payload.Quota, geminiPool...)
	_, hasClaude := shared.WorstQuota(payload.Quota, claudePool...)
	_, hasActive := shared.WorstQuota(payload.Quota, activePool(snap, payload)...)
	if activePool(snap, payload) != nil && hasActive || hasGemini && hasClaude {
		return shared.FractionStatus(overallQuota(snap, payload))
	}
	// Without a usable pool to fall back on, any exhausted bucket counts.
	worst, _ := shared.WorstQuota(payload.Quota)
	return shared.FractionStatus(worst)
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
		snap.SetDiagnostic("gemini_weekly_reset", "unknown: Google reports it only while the weekly limit binds")
		return
	}
	shared.SetReset(snap, key, cached.GeminiWeeklyReset)
	snap.SetDiagnostic("gemini_weekly_reset", "last reported by Google")
}

// boxPings is one box's line of the agy-box ping log.
type boxPings struct {
	seconds  float64
	lastPing int64
	success  int
}

// readPingLog totals ~/.local/state/agentusage/agy-pings.log: ping counts by
// label set, and each box's latest ping.
func readPingLog() (counts map[string]int64, boxes map[string]boxPings) {
	counts, boxes = map[string]int64{}, map[string]boxPings{}
	home, _ := os.UserHomeDir()
	data, err := os.ReadFile(filepath.Join(home, ".local", "state", "agentusage", "agy-pings.log"))
	if home == "" || err != nil {
		return counts, boxes
	}
	for line := range strings.Lines(string(data)) {
		parts := strings.Fields(line)
		if len(parts) < 5 {
			continue
		}
		f := map[string]string{"box": "default", "account": "antigravity", "reason": "unknown", "status": "success"}
		for _, part := range parts[1:] {
			if k, v, ok := strings.Cut(part, "="); ok && v != "" {
				f[k] = v
			}
		}
		counts[fmt.Sprintf("box=%q,account_id=%q,reason=%q,status=%q", f["box"], f["account"], f["reason"], f["status"])]++
		b := boxes[f["box"]]
		ms, _ := strconv.ParseInt(f["duration_ms"], 10, 64)
		b.seconds = float64(ms) / 1000
		if at, _ := time.Parse(time.RFC3339, parts[0]); at.Unix() >= b.lastPing {
			b.lastPing, b.success = at.Unix(), 0
			if f["status"] == "success" {
				b.success = 1
			}
		}
		boxes[f["box"]] = b
	}
	return counts, boxes
}

// WritePrometheusMetrics serializes recorded agy-box pings to w in Prometheus format.
func WritePrometheusMetrics(w io.Writer) {
	counts, boxes := readPingLog()
	family := func(name, kind, help string) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	family("agy_box_pings_total", "counter", "Total count of agy-box ping invocations")
	for _, labels := range slices.Sorted(maps.Keys(counts)) {
		fmt.Fprintf(w, "agy_box_pings_total{%s} %d\n", labels, counts[labels])
	}
	names := slices.Sorted(maps.Keys(boxes))
	family("agy_box_ping_duration_seconds", "gauge", "Duration of last agy-box ping in seconds")
	for _, b := range names {
		fmt.Fprintf(w, "agy_box_ping_duration_seconds{box=%q} %.4f\n", b, boxes[b].seconds)
	}
	family("agy_box_last_ping_timestamp_seconds", "gauge", "Unix timestamp of last agy-box ping")
	for _, b := range names {
		if boxes[b].lastPing > 0 {
			fmt.Fprintf(w, "agy_box_last_ping_timestamp_seconds{box=%q} %d\n", b, boxes[b].lastPing)
		}
	}
	family("agy_box_last_ping_status", "gauge", "Status of last agy-box ping (1=success, 0=error)")
	for _, b := range names {
		if boxes[b].lastPing > 0 {
			fmt.Fprintf(w, "agy_box_last_ping_status{box=%q} %d\n", b, boxes[b].success)
		}
	}
}
