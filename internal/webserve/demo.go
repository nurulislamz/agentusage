package webserve

import (
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

// demoWindow is one made-up quota window.
type demoWindow struct {
	key     string
	used    float64 // percent
	window  string
	resetIn time.Duration
}

const day = 24 * time.Hour

func demoSnapshots(now time.Time) []core.UsageSnapshot {
	snaps := []core.UsageSnapshot{
		demoAccount(now, "cursor", "cursor-ide", "Pro",
			demoWindow{"plan_percent_used", 17.25, "month", 11*day + 17*time.Hour},
			demoWindow{"plan_auto_percent_used", 12, "month", 11*day + 17*time.Hour},
			demoWindow{"plan_api_percent_used", 48, "month", 11*day + 17*time.Hour}),
		demoAccount(now, "claude_code", "claude-code", "Max 5",
			demoWindow{"usage_five_hour", 38, "rolling-5h", 2*time.Hour + 15*time.Minute},
			demoWindow{"usage_seven_day", 54, "rolling-7d", 4*day + time.Hour}),
		demoAccount(now, "copilot", "copilot", "Individual",
			demoWindow{"premium_interactions_quota", 62, "month", 6 * day}),
		demoAccount(now, "gemini_cli", "gemini-cli", "Standard",
			demoWindow{"quota_pro", 85, "1d", 9 * time.Hour},
			demoWindow{"quota_flash", 20, "1d", 9 * time.Hour}),
		demoAccount(now, "opencode", "opencode-pro", "Pro",
			demoWindow{"rolling_usage", 15, "rolling-5h", 2*time.Hour + 30*time.Minute},
			demoWindow{"weekly_usage", 28, "7d", 3*day + 12*time.Hour},
			demoWindow{"monthly_usage_pct", 40, "month", 18*day + 6*time.Hour}),
		demoAccount(now, "command_code", "command-code", "GOAT",
			demoWindow{"five_hour_usage", 0, "5h", 4 * time.Hour},
			demoWindow{"weekly_usage", 20, "7d", 3 * day},
			demoWindow{"monthly_subscription", 51.2, "month", 15 * day}),
		demoAccount(now, "codex", "codex-cli", "Plus",
			demoWindow{"rate_limit_primary", 97, "5h", 48 * time.Minute},
			demoWindow{"rate_limit_secondary", 31, "7d", 5*day + 2*time.Hour}),
	}

	openrouter := demoAccount(now, "openrouter", "openrouter", "")
	used, limit, left := 15.80, 50.0, 34.20
	openrouter.Metrics["credit_balance"] = core.Metric{Used: &used, Limit: &limit, Remaining: &left, Unit: "USD", Window: "current"}

	expired := demoAccount(now, "codex", "codex-work", "Team")
	expired.Status = core.StatusAuth
	expired.Message = "Sign-in expired. Run codex login."
	return append(snaps, openrouter, expired)
}

func demoAccount(now time.Time, provider, account, plan string, windows ...demoWindow) core.UsageSnapshot {
	snap := core.NewUsageSnapshot(provider, account)
	snap.Timestamp = now
	snap.Status = core.StatusOK
	if plan != "" {
		snap.Attributes["plan_type"] = plan
	}
	for _, w := range windows {
		used, limit, left := w.used, 100.0, 100-w.used
		snap.Metrics[w.key] = core.Metric{Used: &used, Limit: &limit, Remaining: &left, Unit: "%", Window: w.window}
		snap.Resets[w.key] = now.Add(w.resetIn)
	}
	return snap
}
