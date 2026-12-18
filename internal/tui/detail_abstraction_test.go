package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
)

func TestRenderInfoSection_SplitsAttributesDiagnosticsRaw(t *testing.T) {
	snap := core.UsageSnapshot{
		ProviderID:  "test",
		AccountID:   "test",
		Timestamp:   time.Now(),
		Attributes:  map[string]string{"plan": "pro", "email": "test@example.com"},
		Diagnostics: map[string]string{"stale_data": "true"},
		Raw:         map[string]string{"api_version": "v2"},
	}

	var sb strings.Builder
	renderInfoSection(&sb, snap, core.DefaultDashboardWidget(), 80)
	out := sb.String()

	if !strings.Contains(out, "Attributes") {
		t.Error("expected Attributes section header")
	}
	if !strings.Contains(out, "Diagnostics") {
		t.Error("expected Diagnostics section header")
	}
	if !strings.Contains(out, "Raw Data") {
		t.Error("expected Raw Data section header")
	}
}

func TestRenderInfoSection_OnlyRaw(t *testing.T) {
	snap := core.UsageSnapshot{
		ProviderID: "test",
		AccountID:  "test",
		Timestamp:  time.Now(),
		Raw:        map[string]string{"key": "value"},
	}

	var sb strings.Builder
	renderInfoSection(&sb, snap, core.DefaultDashboardWidget(), 80)
	out := sb.String()

	if strings.Contains(out, "Attributes") {
		t.Error("should not show Attributes when empty")
	}
	if strings.Contains(out, "Diagnostics") {
		t.Error("should not show Diagnostics when empty")
	}
	if !strings.Contains(out, "Raw Data") {
		t.Error("expected Raw Data section")
	}
}

func TestRenderDetailContent_AtVariousWidths(t *testing.T) {
	snap := core.UsageSnapshot{
		ProviderID: "claude_code",
		AccountID:  "test",
		Timestamp:  time.Now(),
		Status:     core.StatusOK,
		Metrics: map[string]core.Metric{
			"plan_percent_used": {Used: core.Float64Ptr(60), Limit: core.Float64Ptr(100), Unit: "%"},
			"spend_limit":       {Used: core.Float64Ptr(45), Limit: core.Float64Ptr(100), Unit: "USD"},
		},
		ModelUsage: []core.ModelUsageRecord{
			{RawModelID: "opus-4", Canonical: "claude-opus-4", CostUSD: core.Float64Ptr(100), InputTokens: core.Float64Ptr(50000), OutputTokens: core.Float64Ptr(25000)},
		},
		DailySeries: map[string][]core.TimePoint{
			"cost": {
				{Date: "2026-02-18", Value: 5},
				{Date: "2026-02-19", Value: 8},
				{Date: "2026-02-20", Value: 12},
			},
		},
		Attributes: map[string]string{"plan": "pro"},
		Raw:        map[string]string{"version": "1.0"},
	}

	for _, width := range []int{40, 60, 80, 120} {
		out := RenderDetailContent(snap, time.Now(), width, 0.3, 0.1, 0, core.TimeWindowAll, false)
		if len(out) == 0 {
			t.Errorf("empty output at width %d", width)
		}
	}
}
