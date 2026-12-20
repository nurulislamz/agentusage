package gemini_cli

import (
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/providerbase"
)

func dashboardWidget() core.DashboardWidget {
	return providerbase.DefaultDashboard(
		providerbase.WithGaugePriority("quota", "quota_pro", "quota_flash"),
		providerbase.WithMetricLabels(map[string]string{
			"quota":                  "Usage (Worst Model)",
			"quota_pro":              "Pro Usage",
			"quota_flash":            "Flash Usage",
			"quota_models_tracked":   "Tracked Usage Models",
			"quota_models_low":       "Low Usage Models",
			"quota_models_exhausted": "Exhausted Usage Models",
		}),
	)
}
