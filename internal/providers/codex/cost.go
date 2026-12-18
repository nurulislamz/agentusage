package codex

import (
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers/shared"
)

// priceLookup is swapped out by tests to inject pricing fixtures.
var priceLookup shared.PriceLookupFunc = shared.DefaultPriceLookup

// estimateUsageCost returns the USD cost of one usage delta, or 0 when the
// model has no known price.
func estimateUsageCost(model string, delta tokenUsage) float64 {
	if delta.TotalTokens <= 0 {
		return 0
	}
	return shared.EstimateSubsetCacheCost(priceLookup, model, delta.InputTokens, delta.CachedInputTokens, delta.OutputTokens, delta.ReasoningOutputTokens)
}

func emitCostMetrics(modelCost, dailyCost map[string]float64, totalCostUSD, todayCostUSD float64, snap *core.UsageSnapshot) {
	shared.EmitCostMetrics(snap, defaultUsageWindowLabel, modelCost, dailyCost, totalCostUSD, todayCostUSD)
}
