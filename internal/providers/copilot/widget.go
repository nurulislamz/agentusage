package copilot

import (
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/providerbase"
)

func dashboardWidget() core.DashboardWidget {
	return providerbase.DefaultDashboard(
		providerbase.WithGaugePriority("chat_quota", "completions_quota", "premium_interactions_quota"),
		providerbase.WithMetricLabels(map[string]string{
			"premium_interactions_quota": "Premium Interactions",
		}),
	)
}
