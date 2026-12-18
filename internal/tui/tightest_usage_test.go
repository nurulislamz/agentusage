package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestClaudeHeadlineUsesTightestWindow(t *testing.T) {
	now := time.Now()
	snap := core.UsageSnapshot{
		ProviderID: "claude_code",
		Status:     core.StatusOK,
		Metrics: map[string]core.Metric{
			"usage_five_hour": {Used: core.Float64Ptr(0), Limit: core.Float64Ptr(100), Unit: "%"},
			"usage_seven_day": {Used: core.Float64Ptr(18), Limit: core.Float64Ptr(100), Unit: "%"},
		},
		Resets: map[string]time.Time{
			"usage_five_hour": now.Add(4 * time.Hour),
			"usage_seven_day": now.Add(6 * 24 * time.Hour),
		},
	}
	info := computeDisplayInfo(snap, core.DashboardWidget{}, false)
	if info.gaugePercent != 82 {
		t.Fatalf("gaugePercent = %v, want 82 (the 7d window is tighter)", info.gaugePercent)
	}
	if !strings.Contains(info.summary, "82") {
		t.Fatalf("summary = %q, want it to report 82%% remaining", info.summary)
	}
}

func TestTightestUsageRemaining_IgnoresElapsedWindows(t *testing.T) {
	now := time.Now()
	snap := core.UsageSnapshot{
		Metrics: map[string]core.Metric{
			"usage_five_hour": {Used: core.Float64Ptr(95)},
			"usage_seven_day": {Used: core.Float64Ptr(40)},
		},
		Resets: map[string]time.Time{
			"usage_five_hour": now.Add(-time.Minute), // window already reset
			"usage_seven_day": now.Add(time.Hour),
		},
	}
	got, ok := tightestUsageRemaining(snap, now, claudeQuotaKeys...)
	if !ok || got != 60 {
		t.Fatalf("tightestUsageRemaining = %v, %v; want 60, true", got, ok)
	}
}
