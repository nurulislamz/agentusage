package cursor

import (
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/providerbase"
)

func dashboardWidget() core.DashboardWidget {
	return providerbase.DefaultDashboard(
		providerbase.WithGaugePriority(
			"plan_percent_used",
			"plan_auto_percent_used",
			"plan_api_percent_used",
			"quota",
			"team_budget",
		),
		providerbase.WithMetricLabels(map[string]string{
			"context_window":         "Context Window",
			"quota":                  "Cursor Quota",
			"total_input_tokens":     "Session Input",
			"plan_percent_used":      "Included",
			"plan_auto_percent_used": "Auto",
			"plan_api_percent_used":  "API",
		}),
	)
}
