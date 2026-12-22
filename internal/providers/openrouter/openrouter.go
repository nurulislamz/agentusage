package openrouter

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

const defaultBaseURL = "https://openrouter.ai/api/v1"

type keyResponse struct {
	Data keyData `json:"data"`
}

type keyData struct {
	Label              string    `json:"label"`
	Name               string    `json:"name"`
	Usage              float64   `json:"usage"`
	Limit              *float64  `json:"limit"`
	LimitRemaining     *float64  `json:"limit_remaining"`
	UsageDaily         *float64  `json:"usage_daily"`
	UsageWeekly        *float64  `json:"usage_weekly"`
	UsageMonthly       *float64  `json:"usage_monthly"`
	ByokUsage          *float64  `json:"byok_usage"`
	ByokUsageInference *float64  `json:"byok_usage_inference"`
	ByokUsageDaily     *float64  `json:"byok_usage_daily"`
	ByokUsageWeekly    *float64  `json:"byok_usage_weekly"`
	ByokUsageMonthly   *float64  `json:"byok_usage_monthly"`
	IsFreeTier         bool      `json:"is_free_tier"`
	IsManagementKey    bool      `json:"is_management_key"`
	IsProvisioningKey  bool      `json:"is_provisioning_key"`
	IncludeByokInLimit bool      `json:"include_byok_in_limit"`
	LimitReset         string    `json:"limit_reset"`
	ExpiresAt          string    `json:"expires_at"`
	RateLimit          rateLimit `json:"rate_limit"`
}

type creditsDetailResponse struct {
	Data struct {
		TotalCredits     float64  `json:"total_credits"`
		TotalUsage       float64  `json:"total_usage"`
		RemainingBalance *float64 `json:"remaining_balance"`
	} `json:"data"`
}

type rateLimit struct {
	Requests int    `json:"requests"`
	Interval string `json:"interval"`
	Note     string `json:"note"`
}

type keysResponse struct {
	Data []keyListEntry `json:"data"`
}

type keyListEntry struct {
	Hash         string  `json:"hash"`
	Name         string  `json:"name"`
	Label        string  `json:"label"`
	Disabled     bool    `json:"disabled"`
	Usage        float64 `json:"usage"`
	UsageDaily   float64 `json:"usage_daily"`
	UsageWeekly  float64 `json:"usage_weekly"`
	UsageMonthly float64 `json:"usage_monthly"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    *string `json:"updated_at"`
}

type Provider struct {
	shared.Base
}

func New() *Provider {
	return &Provider{
		Base: shared.NewBase(core.ProviderSpec{
			ID: "openrouter",
			Info: core.ProviderInfo{
				Name:         "OpenRouter",
				Capabilities: []string{"key_endpoint", "credits_endpoint", "activity_endpoint", "generation_stats", "per_model_breakdown", "headers"},
				DocURL:       "https://openrouter.ai/docs/api-reference/api-keys/get-current-key",
			},
			Auth: core.ProviderAuthSpec{
				Type:             core.ProviderAuthTypeAPIKey,
				APIKeyEnv:        "OPENROUTER_API_KEY",
				DefaultAccountID: "openrouter",
			},
			Setup: core.ProviderSetupSpec{
				Quickstart: []string{"Set OPENROUTER_API_KEY to a valid OpenRouter API key."},
			},
			Dashboard: shared.Dashboard([]string{"credit_balance", "credits"}, map[string]string{
				"usage_daily":     "Today Usage",
				"usage_weekly":    "This Week",
				"usage_monthly":   "This Month",
				"byok_usage":      "BYOK Total",
				"byok_daily":      "BYOK Today",
				"byok_weekly":     "BYOK This Week",
				"byok_monthly":    "BYOK This Month",
				"today_byok_cost": "Today BYOK Cost",
				"keys_total":      "Keys Total",
				"keys_active":     "Keys Active",
				"keys_disabled":   "Keys Disabled",
				"limit_remaining": "Limit Remaining",
			}),
		}),
	}
}

func (p *Provider) Fetch(ctx context.Context, acct core.AccountConfig) (core.UsageSnapshot, error) {
	apiKey, authSnap := shared.RequireAPIKey(acct, p.ID())
	if authSnap != nil {
		return *authSnap, nil
	}

	baseURL := shared.ResolveBaseURL(acct, defaultBaseURL)
	snap := core.NewUsageSnapshot(p.ID(), acct.ID)

	if err := p.fetchAuthKey(ctx, baseURL, apiKey, &snap); err != nil {
		snap.Status = core.StatusError
		snap.Message = fmt.Sprintf("auth/key error: %v", err)
		return snap, nil
	}

	if err := p.fetchCreditsDetail(ctx, baseURL, apiKey, &snap); err != nil {
		snap.Raw["credits_detail_error"] = err.Error()
	}

	if snap.Raw["is_management_key"] == "true" {
		if err := p.fetchKeysMeta(ctx, baseURL, apiKey, &snap); err != nil {
			snap.Raw["keys_error"] = err.Error()
		}
	}

	return snap, nil
}

func (p *Provider) fetchAuthKey(ctx context.Context, baseURL, apiKey string, snap *core.UsageSnapshot) error {
	for _, endpoint := range []string{"/key", "/auth/key"} {
		var keyResp keyResponse
		status, header, err := shared.FetchJSON(ctx, baseURL+endpoint, apiKey, &keyResp, p.Client())
		if status == 0 {
			return fmt.Errorf("openrouter: %w", err)
		}
		snap.Raw = shared.RedactHeaders(header)
		switch {
		case status == http.StatusNotFound && endpoint == "/key":
			continue
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			shared.ApplyStatusFromCode(status, snap, "")
			return nil
		case status != http.StatusOK:
			return err
		case err != nil:
			snap.Status = core.StatusError
			snap.Message = "failed to parse key response"
			return nil
		}

		applyKeyData(&keyResp.Data, snap)
		shared.ApplyRateLimitGroup(header, snap, "rpm_headers", "requests", "1m",
			"x-ratelimit-limit-requests", "x-ratelimit-remaining-requests", "x-ratelimit-reset-requests")
		shared.ApplyRateLimitGroup(header, snap, "tpm_headers", "tokens", "1m",
			"x-ratelimit-limit-tokens", "x-ratelimit-remaining-tokens", "x-ratelimit-reset-tokens")
		return nil
	}
	return errors.New("openrouter: key endpoint not available (HTTP 404)")
}

func applyKeyData(data *keyData, snap *core.UsageSnapshot) {
	usage := data.Usage
	remaining := data.LimitRemaining
	if remaining == nil && data.Limit != nil {
		remaining = core.Float64Ptr(*data.Limit - usage)
	}
	credits := shared.Used(usage, "USD", "lifetime")
	if data.Limit != nil {
		credits.Limit, credits.Remaining = data.Limit, remaining
	}
	snap.Metrics["credits"] = credits

	for _, m := range []struct {
		key, window string
		value       *float64
	}{
		{"limit_remaining", "current_period", remaining},
		{"usage_daily", "1d", data.UsageDaily},
		{"usage_weekly", "7d", data.UsageWeekly},
		{"usage_monthly", "30d", data.UsageMonthly},
	} {
		if m.value != nil {
			snap.Metrics[m.key] = shared.Used(*m.value, "USD", m.window)
		}
	}
	for _, m := range []struct {
		key, window string
		value       *float64
	}{
		{"byok_usage", "lifetime", data.ByokUsage},
		{"byok_daily", "1d", data.ByokUsageDaily},
		{"byok_weekly", "7d", data.ByokUsageWeekly},
		{"byok_monthly", "30d", data.ByokUsageMonthly},
		{"today_byok_cost", "1d", data.ByokUsageInference},
	} {
		if m.value != nil && *m.value > 0 {
			snap.Metrics[m.key] = shared.Used(*m.value, "USD", m.window)
			snap.Raw["byok_in_use"] = "true"
		}
	}
	if data.RateLimit.Requests > 0 {
		rl := float64(data.RateLimit.Requests)
		snap.Metrics["rpm"] = core.Metric{Limit: &rl, Unit: "requests", Window: data.RateLimit.Interval}
	}

	tier, keyType := "paid", "standard"
	if data.IsFreeTier {
		tier = "free"
	}
	if data.IsManagementKey {
		keyType = "management"
	} else if data.IsProvisioningKey {
		keyType = "provisioning"
	}
	shared.SetNonEmpty(snap.Raw, map[string]string{
		"key_label":             cmp.Or(data.Label, data.Name),
		"tier":                  tier,
		"key_type":              keyType,
		"is_free_tier":          strconv.FormatBool(data.IsFreeTier),
		"is_management_key":     strconv.FormatBool(data.IsManagementKey),
		"is_provisioning_key":   strconv.FormatBool(data.IsProvisioningKey),
		"include_byok_in_limit": strconv.FormatBool(data.IncludeByokInLimit),
		"rate_limit_note":       data.RateLimit.Note,
		"limit_reset":           data.LimitReset,
		"expires_at":            data.ExpiresAt,
	})
	for key, raw := range map[string]string{"limit_reset": data.LimitReset, "key_expires": data.ExpiresAt} {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			snap.Resets[key] = t
		}
	}

	snap.Status = core.StatusOK
	snap.Message = fmt.Sprintf("$%.4f used", usage)
	if data.Limit != nil {
		snap.Message += fmt.Sprintf(" / $%.2f limit", *data.Limit)
	}
}

func (p *Provider) fetchCreditsDetail(ctx context.Context, baseURL, apiKey string, snap *core.UsageSnapshot) error {
	var detail creditsDetailResponse
	if _, _, err := shared.FetchJSON(ctx, baseURL+"/credits", apiKey, &detail, p.Client()); err != nil {
		return err
	}
	total, used := detail.Data.TotalCredits, detail.Data.TotalUsage
	remaining := total - used
	if detail.Data.RemainingBalance != nil {
		remaining = *detail.Data.RemainingBalance
	}
	if total > 0 || used > 0 || remaining > 0 {
		snap.Metrics["credit_balance"] = core.Metric{Limit: &total, Used: &used, Remaining: &remaining, Unit: "USD", Window: "lifetime"}
		snap.Message = fmt.Sprintf("$%.4f used", used)
		if total > 0 {
			snap.Message += fmt.Sprintf(" / $%.2f credits", total)
		}
	}
	return nil
}

// fetchKeysMeta lists every key a management key can see, and totals their
// usage into the account's usage metrics.
func (p *Provider) fetchKeysMeta(ctx context.Context, baseURL, apiKey string, snap *core.UsageSnapshot) error {
	const pageSize, maxPages = 100, 20
	var keys []keyListEntry
	for range maxPages {
		var page keysResponse
		status, _, err := shared.FetchJSON(ctx, fmt.Sprintf("%s/keys?include_disabled=true&offset=%d", baseURL, len(keys)), apiKey, &page, p.Client())
		if status == http.StatusForbidden {
			return nil
		}
		if err != nil {
			return fmt.Errorf("openrouter: listing keys: %w", err)
		}
		keys = append(keys, page.Data...)
		if len(page.Data) < pageSize {
			break
		}
	}

	var active int
	var total, daily, weekly, monthly float64
	var current *keyListEntry
	for i, key := range keys {
		if !key.Disabled {
			active++
		}
		if current == nil && key.Label == snap.Raw["key_label"] {
			current = &keys[i]
		}
		total += key.Usage
		daily += key.UsageDaily
		weekly += key.UsageWeekly
		monthly += key.UsageMonthly
	}
	for name, n := range map[string]int{"keys_total": len(keys), "keys_active": active, "keys_disabled": len(keys) - active} {
		snap.Raw[name] = strconv.Itoa(n)
		if n > 0 || name != "keys_disabled" {
			snap.Metrics[name] = shared.Used(float64(n), "keys", "account")
		}
	}

	if snap.Raw["key_label"] == "" {
		return nil
	}
	if current == nil {
		snap.Raw["key_lookup"] = "not_in_keys_list"
		return nil
	}
	updated := ""
	if current.UpdatedAt != nil {
		updated = *current.UpdatedAt
	}
	shared.SetNonEmpty(snap.Raw, map[string]string{
		"key_name":        current.Name,
		"key_disabled":    strconv.FormatBool(current.Disabled),
		"key_created_at":  current.CreatedAt,
		"key_updated_at":  updated,
		"key_hash_prefix": current.Hash[:min(len(current.Hash), 12)],
	})

	for _, m := range []struct {
		key, window string
		value       float64
	}{
		{"credits", "lifetime", total},
		{"usage_daily", "1d", daily},
		{"usage_weekly", "7d", weekly},
		{"usage_monthly", "30d", monthly},
	} {
		if m.value > 0 {
			snap.Metrics[m.key] = shared.Used(m.value, "USD", m.window)
		}
	}
	return nil
}
