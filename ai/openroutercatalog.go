package ai

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dat267/pier/internal/boundedio"
	"github.com/dat267/pier/internal/jsnum"
)

const openRouterDefaultBaseURL = "https://openrouter.ai/api/v1"
const openRouterUserModelsTimeout = 15 * time.Second

// openRouterCatalogBodyLimit bounds the successful model-list document. It is
// far above a real catalog (a few MB) and keeps a malicious or compromised
// endpoint from buffering without bound (D341).
const openRouterCatalogBodyLimit = 16 << 20

// PersonalizeOpenRouterCatalog narrows an OpenRouter catalog to the chat models
// available to the refreshing credential, using that key's model limits and prices.
// Non-chat models pass through unchanged. Unauthorized, forbidden, and unsupported
// endpoints fall back to the supplied catalog for proxies and older gateways.
func PersonalizeOpenRouterCatalog(catalog []*Model, refresh *RefreshModelsContext) ([]*Model, error) {
	if refresh == nil || refresh.Credential == nil {
		return catalog, nil
	}
	key := ""
	switch refresh.Credential.Type {
	case CredentialAPIKey:
		if refresh.Credential.APIKey != nil {
			key = refresh.Credential.APIKey.Key
		}
	case CredentialOAuth:
		if refresh.Credential.OAuth != nil {
			key = refresh.Credential.OAuth.Access
		}
	}
	if key == "" {
		return catalog, nil
	}

	baseURL := cmp.Or(strings.TrimRight(refresh.BaseURL, "/"), openRouterDefaultBaseURL)
	ctx := refresh.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, openRouterUserModelsTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/models/user", nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+key)
	response, err := doFetchRequest(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusNotFound {
		return catalog, nil
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("OpenRouter model list request failed: %d", response.StatusCode)
	}
	var body struct {
		Data json.RawMessage `json:"data"`
	}
	raw, err := boundedio.ReadAll(response.Body, openRouterCatalogBodyLimit)
	if err != nil {
		return nil, err
	}
	if !json.Valid(raw) {
		// D867: malformed JSON surfaces the Go decoder error, not the
		// invalid-response message used for valid JSON with the wrong shape.
		var rawMessage json.RawMessage
		return nil, json.Unmarshal(raw, &rawMessage)
	}
	if err := json.Unmarshal(raw, &body); err != nil || len(body.Data) == 0 || body.Data[0] != '[' {
		return nil, errors.New("Invalid OpenRouter model list response")
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(body.Data, &rows); err != nil {
		return nil, errors.New("Invalid OpenRouter model list response")
	}
	allowed := make(map[string]openRouterUserModel, len(rows))
	for _, row := range rows {
		if item, ok := parseOpenRouterUserModel(row); ok {
			allowed[item.ID] = item
		}
	}

	personalized := make([]*Model, 0, len(catalog))
	for _, model := range catalog {
		if model == nil {
			continue
		}
		if model.Type != "" && model.Type != "chat" {
			personalized = append(personalized, model)
			continue
		}
		item, ok := allowed[model.ID]
		if !ok {
			continue
		}
		copyModel := *model
		if item.TopProvider.ContextLength != 0 {
			copyModel.ContextWindow = item.TopProvider.ContextLength
		} else if item.ContextLength != 0 {
			copyModel.ContextWindow = item.ContextLength
		}
		if item.TopProvider.MaxCompletionTokens != 0 {
			copyModel.MaxTokens = item.TopProvider.MaxCompletionTokens
		}
		if item.PricingTruthy {
			copyModel.Cost = openRouterModelCost(*item.Pricing)
		}
		personalized = append(personalized, &copyModel)
	}
	return personalized, nil
}

type openRouterUserModel struct {
	ID            string
	ContextLength int64
	TopProvider   struct {
		ContextLength       int64
		MaxCompletionTokens int64
	}
	Pricing       *openRouterPricing
	PricingTruthy bool
}

// parseOpenRouterTruthyNumber reads one model limit the way the reference's
// `entry.top_provider?.context_length || entry.context_length` reads it: a
// non-zero finite number is truthy, while null, absent, non-numbers and zero
// fall back. Out-of-range JSON numbers saturate like the rest of the port.
func parseOpenRouterTruthyNumber(raw json.RawMessage) int64 {
	if len(raw) == 0 || isJSONNull(raw) {
		return 0
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0
	}
	value, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0
	}
	if value == 0 || math.IsNaN(value) {
		return 0
	}
	return jsnum.ToInt64(value)
}

// parseOpenRouterUserModel keeps every row with a string id, reading only the
// fields personalizeOpenRouterCatalog consumes from the JS object.
func parseOpenRouterUserModel(row json.RawMessage) (openRouterUserModel, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(row, &fields) != nil || fields == nil {
		return openRouterUserModel{}, false
	}
	idRaw, present := fields["id"]
	if !present {
		return openRouterUserModel{}, false
	}
	id, ok := classifierString(idRaw)
	if !ok {
		return openRouterUserModel{}, false
	}
	item := openRouterUserModel{ID: id}
	item.ContextLength = parseOpenRouterTruthyNumber(fields["context_length"])
	if raw, present := fields["top_provider"]; present {
		var top map[string]json.RawMessage
		if json.Unmarshal(raw, &top) == nil && top != nil {
			item.TopProvider.ContextLength = parseOpenRouterTruthyNumber(top["context_length"])
			item.TopProvider.MaxCompletionTokens = parseOpenRouterTruthyNumber(top["max_completion_tokens"])
		}
	}
	if raw, present := fields["pricing"]; present && jsJSONTruthy(raw) {
		item.PricingTruthy = true
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && trimmed[0] == '{' {
			var pricing openRouterPricing
			if json.Unmarshal(trimmed, &pricing) == nil {
				item.Pricing = &pricing
			}
		}
		if item.Pricing == nil {
			item.Pricing = &openRouterPricing{}
		}
	}
	return item, true
}

type openRouterPricing struct {
	Prompt          json.RawMessage             `json:"prompt"`
	Completion      json.RawMessage             `json:"completion"`
	InputCacheRead  json.RawMessage             `json:"input_cache_read"`
	InputCacheWrite json.RawMessage             `json:"input_cache_write"`
	Overrides       []openRouterPricingOverride `json:"overrides"`
}

type openRouterPricingOverride struct {
	// MinPromptTokens is a pointer so an absent key is distinguishable from a
	// present one, but JSON null decodes to the same nil, so MinPromptTokensSet
	// records that the key appeared at all: the reference keeps a tier for an
	// explicit null (D667).
	MinPromptTokens    *int64          `json:"min_prompt_tokens"`
	MinPromptTokensSet bool            `json:"-"`
	UTCStart           json.RawMessage `json:"utc_start"`
	UTCEnd             json.RawMessage `json:"utc_end"`
	UTCDays            json.RawMessage `json:"utc_days"`
	Prompt             json.RawMessage `json:"prompt"`
	Completion         json.RawMessage `json:"completion"`
	InputCacheRead     json.RawMessage `json:"input_cache_read"`
	InputCacheWrite    json.RawMessage `json:"input_cache_write"`
}

// UnmarshalJSON records whether min_prompt_tokens appeared, because a JSON null
// and an absent key both decode into a nil pointer otherwise (D667).
func (o *openRouterPricingOverride) UnmarshalJSON(data []byte) error {
	type alias openRouterPricingOverride
	var fields struct {
		alias
		MinPromptTokens json.RawMessage `json:"min_prompt_tokens"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*o = openRouterPricingOverride(fields.alias)
	o.MinPromptTokensSet = len(fields.MinPromptTokens) > 0
	if value := fields.MinPromptTokens; len(value) > 0 && string(value) != "null" {
		var threshold int64
		if err := json.Unmarshal(value, &threshold); err == nil {
			o.MinPromptTokens = &threshold
		} else {
			// A non-numeric value is not a usable threshold; the reference's
			// comparisons would be false for it too.
			o.MinPromptTokensSet = false
		}
	}
	return nil
}

// minPromptTokensPresent reports whether the wire carried the key at all. A
// non-nil pointer is a numeric threshold, and the set flag covers the explicit
// null UnmarshalJSON saw; a literal struct with a pointer is present too (D667).
func (o openRouterPricingOverride) minPromptTokensPresent() bool {
	return o.MinPromptTokensSet || o.MinPromptTokens != nil
}

func openRouterModelCost(pricing openRouterPricing) ModelCost {
	base := ModelCostRates{
		Input:      openRouterPerMillion(pricing.Prompt, 0),
		Output:     openRouterPerMillion(pricing.Completion, 0),
		CacheRead:  openRouterPerMillion(pricing.InputCacheRead, 0),
		CacheWrite: openRouterPerMillion(pricing.InputCacheWrite, 0),
	}
	cost := ModelCost{ModelCostRates: base}
	for _, override := range pricing.Overrides {
		// The reference requires min_prompt_tokens !== undefined and rejects the
		// three utc fields on !== undefined too, so a null threshold is kept
		// (its JavaScript comparisons coerce null to 0) and a null utc field
		// still skips the tier (D667).
		if !override.minPromptTokensPresent() || len(override.UTCStart) > 0 || len(override.UTCEnd) > 0 || len(override.UTCDays) > 0 {
			continue
		}
		var threshold int64
		if override.MinPromptTokens != nil {
			threshold = *override.MinPromptTokens
		}
		cost.Tiers = append(cost.Tiers, ModelCostTier{
			InputTokensAbove: threshold,
			Input:            openRouterPerMillion(override.Prompt, base.Input),
			Output:           openRouterPerMillion(override.Completion, base.Output),
			CacheRead:        openRouterPerMillion(override.InputCacheRead, base.CacheRead),
			CacheWrite:       openRouterPerMillion(override.InputCacheWrite, base.CacheWrite),
		})
	}
	return cost
}

func openRouterPerMillion(raw json.RawMessage, fallback float64) float64 {
	if len(raw) == 0 || string(raw) == "null" {
		return fallback
	}
	var value float64
	if raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return fallback
		}
		// Number.parseFloat, not fmt.Sscan: Sscan accepts underscores BETWEEN
		// DIGITS as separators, so "1_000000" parsed as one million where
		// parseFloat stops at the underscore and reads 1. That inflates a real
		// cost by a factor of a million.
		parsed, ok := parseJSFloatPrefix(text)
		if !ok {
			return fallback
		}
		value = parsed
	} else if err := json.Unmarshal(raw, &value); err != nil {
		return fallback
	}
	// A non-finite price would poison every cost sum and JSON writes it as null
	// (D485); keep the fallback instead.
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return fallback
	}
	perMillion := value * 1_000_000
	if math.IsInf(perMillion, 0) {
		// The reference's multiplication also overflows here, but D485 keeps
		// the fallback rather than storing +Inf.
		return fallback
	}
	// The reference rounds with toFixed(6), which has no fractional digits to
	// keep for a rate this large. Rounding via perMillion*1e6 would overflow
	// the intermediate even though the per-million rate itself is finite.
	if perMillion > math.MaxFloat64/1_000_000 {
		return perMillion
	}
	return math.Round(perMillion*1_000_000) / 1_000_000
}
