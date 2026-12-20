package openrouter

import (
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/providerbase"
)

func dashboardWidget() core.DashboardWidget {
	return providerbase.DefaultDashboard(
		providerbase.WithGaugePriority("credit_balance", "credits"),
		providerbase.WithMetricLabels(map[string]string{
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
	)
}
