package claude_code

import (
	"context"
	"math"
	"testing"

	"github.com/nurulislamz/agentusage/internal/pricing"
)

// TestEstimateCost_AppliesTierAbove200k locks in the cost-accuracy fix: the
// per-message context length must be forwarded to the pricing layer so the
// long-context tier override is applied instead of the base rate.
func TestEstimateCost_AppliesTierAbove200k(t *testing.T) {
	prev := priceLookup
	var gotCtxLen int
	aboveInput := 6.0
	priceLookup = func(_ context.Context, _ string, ctxLen int) (*pricing.Price, error) {
		gotCtxLen = ctxLen
		return &pricing.Price{
			Source:               pricing.SourceHardcoded,
			InputCostPerMillion:  3.0,
			OutputCostPerMillion: 15.0,
			Tiers: pricing.TierOverrides{
				Above200k: &pricing.TierRates{InputCostPerMillion: &aboveInput},
			},
		}, nil
	}
	t.Cleanup(func() { priceLookup = prev })

	u := &jsonlUsage{InputTokens: 250_000} // 250k context -> above 200k tier
	cost := estimateCost("claude-sonnet-4-5", u)

	if gotCtxLen != 250_000 {
		t.Fatalf("priceLookup received ctxLen=%d, want 250000", gotCtxLen)
	}
	want := 250_000 * aboveInput / 1_000_000 // 1.5 at the tier rate, not 0.75 at base
	if math.Abs(cost-want) > 1e-6 {
		t.Errorf("estimateCost = %.6f, want %.6f (tier rate)", cost, want)
	}
}

// TestEstimateCost_ContextLenIncludesCacheTokens verifies cache tokens count
// toward the tier threshold.
func TestEstimateCost_ContextLenIncludesCacheTokens(t *testing.T) {
	prev := priceLookup
	var gotCtxLen int
	priceLookup = func(_ context.Context, _ string, ctxLen int) (*pricing.Price, error) {
		gotCtxLen = ctxLen
		return &pricing.Price{Source: pricing.SourceHardcoded, InputCostPerMillion: 1}, nil
	}
	t.Cleanup(func() { priceLookup = prev })

	u := &jsonlUsage{InputTokens: 50_000, CacheReadInputTokens: 100_000, CacheCreationInputTokens: 80_000}
	_ = estimateCost("claude-sonnet-4-5", u)
	if want := 230_000; gotCtxLen != want {
		t.Errorf("ctxLen = %d, want %d (input+cacheRead+cacheCreate)", gotCtxLen, want)
	}
}
