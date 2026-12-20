package claude_code

import (
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/providerbase"
)

func dashboardWidget() core.DashboardWidget {
	return providerbase.DefaultDashboard(
		providerbase.WithGaugePriority(
			"usage_five_hour", "usage_seven_day", "usage_seven_day_sonnet", "usage_seven_day_opus", "usage_seven_day_cowork",
		),
		providerbase.WithMetricLabels(map[string]string{
			"usage_five_hour":        "5-Hour Usage",
			"usage_seven_day":        "7-Day Usage",
			"usage_seven_day_sonnet": "7d Sonnet Usage",
			"usage_seven_day_opus":   "7d Opus Usage",
			"usage_seven_day_cowork": "7d Team Usage",
		}),
	)
}
