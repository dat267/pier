package ai

// Port of providers/openrouter-api.ts openRouterCost: OpenRouter prices arrive
// as per-token decimal strings and become pi's per-million rates.

import (
	"encoding/json"
	"testing"
)

func rawPrice(text string) json.RawMessage {
	raw, _ := json.Marshal(text)
	return raw
}

func TestOpenRouterPerMillionFollowsParseFloat(t *testing.T) {
	cases := []struct {
		raw      json.RawMessage
		fallback float64
		want     float64
	}{
		{rawPrice("0.000003"), 0, 3},
		{rawPrice("0.000001"), 0, 1},
		{rawPrice("0.0000005"), 0, 0.5},
		{rawPrice("1e-6"), 0, 1},
		// parseFloat stops at the first invalid character and keeps the prefix.
		{rawPrice("0.5abc"), 0, 500000},
		{rawPrice("1,5"), 0, 1_000_000},
		// parseFloat stops at "_", so "1_000000" is 1 per token, i.e. 1,000,000 per
		// million tokens. Go's fmt.Sscan accepts underscores BETWEEN DIGITS as
		// separators and read it as one million per token, squaring the error into
		// 1e12. This is a cost, not a label.
		{rawPrice("1_000000"), 0, 1_000_000},
		{rawPrice("1_0"), 0, 1_000_000},
		{rawPrice("0.000001_5"), 0, 1},
		// Leading and trailing whitespace is allowed.
		{rawPrice("  0.25  "), 0, 250000},
		// Negative prices (OpenRouter's router models report -1) and invalid
		// text keep the fallback.
		{rawPrice("-1"), 7, 7},
		{rawPrice("abc"), 7, 7},
		{rawPrice(""), 7, 7},
		{nil, 7, 7},
		{json.RawMessage("null"), 7, 7},
		// A JSON number is accepted as well.
		{json.RawMessage("0.000003"), 0, 3},
	}
	for _, test := range cases {
		if got := openRouterPerMillion(test.raw, test.fallback); got != test.want {
			t.Errorf("perMillion(%s, %v) = %v, want %v", test.raw, test.fallback, got, test.want)
		}
	}
}

// D485: the reference lets parseFloat overflow to Infinity, which JSON cannot
// represent and which would poison every later cost sum; the port keeps the
// fallback instead.
func TestOpenRouterPriceOverflowKeepsTheFallback(t *testing.T) {
	for _, raw := range []json.RawMessage{rawPrice("1e999"), rawPrice("Infinity"), rawPrice("-1e999")} {
		if got := openRouterPerMillion(raw, 4); got != 4 {
			t.Errorf("perMillion(%s, 4) = %v, want the fallback 4", raw, got)
		}
	}
}

// pi v1.10.0 (23b38e60d) providers/openrouter-api.ts perMillion multiplies the
// per-token price by 1e6 before rounding to six decimals with toFixed(6). The
// port multiplied by 1e6 twice before dividing, so a finite price large enough
// to overflow only the intermediate value reported +Inf instead of the
// reference's finite per-million rate.
func TestOpenRouterPerMillionKeepsHugeFinitePrices(t *testing.T) {
	for _, test := range []struct {
		price string
		want  float64
	}{
		{"1e297", 1e303},
		{"1e300", 1e306},
	} {
		if got := openRouterPerMillion(rawPrice(test.price), 4); got != test.want {
			t.Errorf("perMillion(%s) = %v, want %v", test.price, got, test.want)
		}
	}
}

func TestOpenRouterModelCostBuildsPromptTiers(t *testing.T) {
	pricing := openRouterPricing{
		Prompt:     rawPrice("0.000001"),
		Completion: rawPrice("0.000002"),
		Overrides: []openRouterPricingOverride{
			{MinPromptTokens: new(int64(1000)), Prompt: rawPrice("0.000002")},
			// No threshold: dropped.
			{Prompt: rawPrice("0.000003")},
			// Time-based pricing is skipped, since ModelCost cannot express it.
			{MinPromptTokens: new(int64(2000)), UTCStart: rawPrice("0")},
			// A missing rate keeps the base rate.
			{MinPromptTokens: new(int64(0)), Completion: rawPrice("0.000004")},
		},
	}
	cost := openRouterModelCost(pricing)
	if cost.Input != 1 || cost.Output != 2 || cost.CacheRead != 0 || cost.CacheWrite != 0 {
		t.Fatalf("base = %+v", cost.ModelCostRates)
	}
	if len(cost.Tiers) != 2 {
		t.Fatalf("tiers = %+v", cost.Tiers)
	}
	if cost.Tiers[0].InputTokensAbove != 1000 || cost.Tiers[0].Input != 2 || cost.Tiers[0].Output != 2 {
		t.Fatalf("first tier = %+v", cost.Tiers[0])
	}
	if cost.Tiers[1].InputTokensAbove != 0 || cost.Tiers[1].Input != 1 || cost.Tiers[1].Output != 4 {
		t.Fatalf("second tier = %+v", cost.Tiers[1])
	}
}

// D667: an explicit `min_prompt_tokens: null` selects a tier, it does not drop
// it. The reference tests `override.min_prompt_tokens === undefined`, so a wire
// `null` (which JSON.parse keeps as null) passes the guard and becomes a tier
// whose threshold JavaScript coerces to 0; every request then matches it, and
// `ModelCostTier.InputTokensAbove` records that as 0. Go decodes the field into a
// *int64, where null and absent are the same nil, so the port dropped the tier
// and charged the base rate instead.
//
// Reference: pi v1.5.2 (b4afdddf) providers/openrouter-api.ts openRouterCost.
func TestOpenRouterModelCostKeepsATierWithANullThreshold(t *testing.T) {
	// A raw decode, so the JSON spelling is what the production path sees.
	raw := []byte(`{"prompt":"0.000001","overrides":[{"min_prompt_tokens":null,"prompt":"0.000005"}]}`)
	var decoded openRouterPricing
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	cost := openRouterModelCost(decoded)
	if len(cost.Tiers) != 1 {
		t.Fatalf("tiers = %+v, want one tier for an explicit null threshold", cost.Tiers)
	}
	if cost.Tiers[0].InputTokensAbove != 0 || cost.Tiers[0].Input != 5 {
		t.Fatalf("tier = %+v, want threshold 0 and input 5", cost.Tiers[0])
	}
}
