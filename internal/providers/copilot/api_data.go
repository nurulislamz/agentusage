package copilot

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

// fetchGitHubData adds what each GitHub endpoint returns; one that fails is
// skipped.
func fetchGitHubData(ctx context.Context, binary string, snap *core.UsageSnapshot) {
	var user ghUser
	if ghJSON(ctx, binary, "/user", &user) {
		shared.SetNonEmpty(snap.Raw, map[string]string{
			"github_login": user.Login,
			"github_name":  user.Name,
			"github_plan":  user.Plan.Name,
		})
	}
	var copilotUser copilotInternalUser
	if ghJSON(ctx, binary, "/copilot_internal/user", &copilotUser) {
		applyCopilotInternalUser(&copilotUser, snap)
	}
	var limits ghRateLimit
	if ghJSON(ctx, binary, "/rate_limit", &limits) {
		applyRateLimits(limits, snap)
	}
	for _, org := range copilotUser.OrganizationLoginList {
		var billing orgBilling
		if ghJSON(ctx, binary, "/orgs/"+org+"/copilot/billing", &billing) {
			applyOrgBilling(org, billing, snap)
		}
	}
}

func applyCopilotInternalUser(cu *copilotInternalUser, snap *core.UsageSnapshot) {
	snap.Raw["copilot_plan"] = cu.CopilotPlan
	snap.Raw["access_type_sku"] = cu.AccessTypeSKU
	if cu.CodexAgentEnabled {
		snap.Raw["codex_agent_enabled"] = "true"
	}
	var features []string
	for _, f := range []struct {
		name    string
		enabled bool
	}{{"chat", cu.ChatEnabled}, {"mcp", cu.MCPEnabled}, {"copilotignore", cu.CopilotIgnoreEnabled}} {
		if f.enabled {
			features = append(features, f.name)
		}
	}
	shared.SetNonEmpty(snap.Raw, map[string]string{
		"assigned_date":        cu.AssignedDate,
		"quota_reset_date":     cu.UsageResetDate,
		"quota_reset_date_utc": cu.UsageResetDateUTC,
		"features_enabled":     strings.Join(features, ", "),
		"api_endpoint":         cu.Endpoints["api"],
		"copilot_orgs":         strings.Join(cu.OrganizationLoginList, ", "),
	})
	for _, org := range cu.OrganizationList {
		snap.Raw["org_"+org.Login+"_plan"] = org.CopilotPlan
		if org.IsEnterprise {
			snap.Raw["org_"+org.Login+"_enterprise"] = "true"
		}
	}

	cu.UsageSnapshots.Chat.apply(snap, "chat_quota", "messages")
	cu.UsageSnapshots.Completions.apply(snap, "completions_quota", "completions")
	cu.UsageSnapshots.PremiumInteractions.apply(snap, "premium_interactions_quota", "requests")
	if at := cmp.Or(parseCopilotTime(cu.UsageResetDateUTC), parseCopilotTime(cu.UsageResetDate), parseCopilotTime(cu.LimitedUserResetDate)); !at.IsZero() {
		snap.Resets["quota_reset"] = at
	}
}

func (q *copilotUsageSnapshot) apply(snap *core.UsageSnapshot, key, unit string) {
	if q == nil {
		return
	}
	shared.SetNonEmpty(snap.Raw, map[string]string{key + "_id": q.UsageID})
	if q.OveragePermitted != nil {
		snap.Raw[key+"_overage_permitted"] = strconv.FormatBool(*q.OveragePermitted)
	}
	if q.Unlimited {
		snap.Raw[key+"_unlimited"] = "true"
		return
	}
	if t := parseCopilotTime(q.TimestampUTC); !t.IsZero() {
		snap.Resets[key+"_snapshot"] = t
	}
	remaining := cmp.Or(q.UsageRemaining, q.Remaining)
	switch {
	case q.Entitlement != nil && remaining != nil:
		used := max(*q.Entitlement-*remaining, 0)
		snap.Metrics[key] = core.Metric{Limit: q.Entitlement, Remaining: remaining, Used: &used, Unit: unit, Window: "month"}
	case q.PercentRemaining != nil && *q.PercentRemaining >= 0:
		snap.Metrics[key] = shared.Percent(min(*q.PercentRemaining, 100), "month")
	case remaining != nil:
		snap.Metrics[key] = shared.Used(*remaining, unit, "month")
	}
}

func applyRateLimits(limits ghRateLimit, snap *core.UsageSnapshot) {
	for _, resource := range []string{"core", "search", "graphql"} {
		res := limits.Resources[resource]
		if res.Limit == 0 {
			continue
		}
		limit, remaining, used := float64(res.Limit), float64(res.Remaining), float64(res.Used)
		if used == 0 && remaining >= 0 && remaining <= limit {
			used = limit - remaining
		}
		key := "gh_" + resource + "_rpm"
		snap.Metrics[key] = core.Metric{Limit: &limit, Remaining: &remaining, Used: &used, Unit: "requests", Window: "1h"}
		if res.Reset > 0 {
			snap.Resets[key+"_reset"] = time.Unix(res.Reset, 0)
		}
	}
}

func applyOrgBilling(org string, billing orgBilling, snap *core.UsageSnapshot) {
	prefix := "org_" + org + "_"
	snap.Raw[prefix+"billing_plan"] = billing.PlanType
	snap.Raw[prefix+"seat_mgmt"] = billing.SeatManagementSetting
	snap.Raw[prefix+"ide_chat"] = billing.IDEChat
	snap.Raw[prefix+"platform_chat"] = billing.PlatformChat
	snap.Raw[prefix+"cli"] = billing.CLI
	snap.Raw[prefix+"public_code"] = billing.PublicCodeSuggestions
	if billing.SeatBreakdown.Total > 0 {
		snap.Metrics[prefix+"seats"] = shared.Gauge(float64(billing.SeatBreakdown.ActiveThisCycle), float64(billing.SeatBreakdown.Total), "seats", "cycle")
	}
}

func parseCopilotTime(value string) time.Time {
	for _, layout := range []string{time.RFC3339, time.DateTime, time.DateOnly} {
		if t, err := time.Parse(layout, strings.TrimSpace(value)); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func runGH(ctx context.Context, binary string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return stdout.String() + stderr.String(), err
	}
	return stdout.String(), nil
}

func ghJSON(ctx context.Context, binary, endpoint string, out any) bool {
	body, err := runGH(ctx, binary, "api", "-H", "Cache-Control: no-cache", "-H", "Pragma: no-cache", endpoint)
	return err == nil && json.Unmarshal([]byte(body), out) == nil
}
