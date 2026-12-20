package antigravity

import (
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/providerbase"
)

func dashboardWidget() core.DashboardWidget {
	return providerbase.DefaultDashboard(
		providerbase.WithGaugePriority(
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
		),
		providerbase.WithMetricLabels(map[string]string{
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
	)
}
