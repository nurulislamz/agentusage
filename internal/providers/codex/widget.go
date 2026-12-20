package codex

import (
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/providerbase"
)

func dashboardWidget() core.DashboardWidget {
	return providerbase.DefaultDashboard(
		providerbase.WithGaugePriority("codex_credit_percent_used", "rate_limit_primary", "rate_limit_secondary", "rate_limit_code_review_primary"),
		providerbase.WithMetricLabels(map[string]string{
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
	)
}
