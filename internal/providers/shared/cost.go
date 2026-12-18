package shared

import (
	"context"
	"time"

	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/pricing"
)

// PriceLookupFunc resolves a model's price at a prompt context length.
type PriceLookupFunc func(ctx context.Context, model string, ctxLen int) (*pricing.Price, error)

// DefaultPriceLookup queries the shared dynamic pricing resolver.
func DefaultPriceLookup(ctx context.Context, model string, ctxLen int) (*pricing.Price, error) {
	return pricing.DefaultResolver().Lookup(ctx, model, ctxLen)
}

// priceLookupTimeout bounds a pricing query so a slow upstream cannot stall
// a Fetch.
const priceLookupTimeout = 2 * time.Second

// EstimateSubsetCacheCost prices one usage record for providers (Codex,
// Gemini CLI) whose cached tokens are a subset of input tokens, so only the
// uncached slice bills at the input rate. It returns 0 when the model has no
// known price. See issue #360.
func EstimateSubsetCacheCost(lookup PriceLookupFunc, model string, input, cached, output, reasoning int) float64 {
	ctx, cancel := context.WithTimeout(context.Background(), priceLookupTimeout)
	defer cancel()
	// input already includes the cached slice, so it is the real prompt size.
	p, err := lookup(ctx, model, input)
	if err != nil || p == nil {
		return 0
	}
	return pricing.Estimate(p, input, pricing.Usage{
		InputTokens:     max(0, input-cached),
		OutputTokens:    output,
		CacheReadTokens: cached,
		ReasoningTokens: reasoning,
	})
}

// EmitCostMetrics publishes per-model and aggregate cost metrics onto snap
// when anything was priced.
func EmitCostMetrics(snap *core.UsageSnapshot, window string, modelCost, dailyCost map[string]float64, totalCostUSD, todayCostUSD float64) {
	for name, cost := range modelCost {
		if cost > 0 {
			snap.Metrics["model_"+SanitizeMetricName(name)+"_cost_usd"] = core.Metric{Used: core.Float64Ptr(cost), Unit: "USD", Window: window}
		}
	}
	if totalCostUSD > 0 {
		snap.Metrics["total_cost_usd"] = core.Metric{Used: core.Float64Ptr(totalCostUSD), Unit: "USD", Window: window}
	}
	if todayCostUSD > 0 {
		snap.Metrics["today_cost"] = core.Metric{Used: core.Float64Ptr(todayCostUSD), Unit: "USD", Window: "today"}
	}
	if len(dailyCost) > 0 {
		snap.DailySeries["cost_usd"] = core.SortedTimePoints(dailyCost)
	}
}
