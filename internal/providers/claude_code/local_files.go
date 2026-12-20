package claude_code

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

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
