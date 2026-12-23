package ai

import (
	"bytes"
	"encoding/json"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of the Model half of types.ts: ModelCost, Model, and the per-API
// compat interfaces.

// ModelCostRates is $/million-token pricing.
type ModelCostRates struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
	// ImageOutput prices image output tokens for image models; nil prices them
	// at Output (pi v1.7.0 models.ts calculateCost).
	ImageOutput *float64 `json:"imageOutput,omitempty"`
}

// ModelCostTier is a request-wide pricing tier. The highest matching input
// threshold applies to the full request.
type ModelCostTier struct {
	ModelCostRates
	// InputTokensAbove: use this tier for requests whose total input usage
	// exceeds this token count.
	InputTokensAbove int64 `json:"inputTokensAbove"`
}

// ModelCost is a model's pricing with optional tiers.
type ModelCost struct {
	ModelCostRates
	Tiers []ModelCostTier `json:"tiers,omitempty"`
}

// OpenAICompletionsCompat holds compatibility settings for OpenAI-compatible
// completions APIs. Use it to override URL-based auto-detection for custom
// providers.
type OpenAICompletionsCompat struct {
	SupportsStore                               *bool                      `json:"supportsStore,omitempty"`
	SupportsDeveloperRole                       *bool                      `json:"supportsDeveloperRole,omitempty"`
	SupportsReasoningEffort                     *bool                      `json:"supportsReasoningEffort,omitempty"`
	SupportsUsageInStreaming                    *bool                      `json:"supportsUsageInStreaming,omitempty"`
	SupportsFinishReason                        *bool                      `json:"supportsFinishReason,omitempty"`
	MaxTokensField                              *string                    `json:"maxTokensField,omitempty"` // "max_completion_tokens" | "max_tokens"
	RequiresToolResultName                      *bool                      `json:"requiresToolResultName,omitempty"`
	RequiresAssistantAfterToolResult            *bool                      `json:"requiresAssistantAfterToolResult,omitempty"`
	RequiresNonNullAssistantContent             *bool                      `json:"requiresNonNullAssistantContent,omitempty"`
	RequiresToolsWithToolHistory                *bool                      `json:"requiresToolsWithToolHistory,omitempty"`
	RequiresThinkingAsText                      *bool                      `json:"requiresThinkingAsText,omitempty"`
	RequiresReasoningContentOnAssistantMessages *bool                      `json:"requiresReasoningContentOnAssistantMessages,omitempty"`
	ThinkingFormat                              *string                    `json:"thinkingFormat,omitempty"`
	ChatTemplateKwargs                          map[string]json.RawMessage `json:"chatTemplateKwargs,omitempty"`
	ChatTemplateArgs                            map[string]json.RawMessage `json:"chatTemplateArgs,omitempty"`
	OpenRouterRouting                           *OpenRouterRouting         `json:"openRouterRouting,omitempty"`
	VercelGatewayRouting                        *VercelGatewayRouting      `json:"vercelGatewayRouting,omitempty"`
	ZaiToolStream                               *bool                      `json:"zaiToolStream,omitempty"`
	ThinkingTokenBudgetField                    *string                    `json:"thinkingTokenBudgetField,omitempty"`
	SupportsThinkingTokenBudget                 *bool                      `json:"supportsThinkingTokenBudget,omitempty"`
	SupportsOpenAIGrammarTools                  *bool                      `json:"supportsOpenAIGrammarTools,omitempty"`
	SupportsMidConvoSystemMessages              *bool                      `json:"supportsMidConvoSystemMessages,omitempty"`
	SupportsMidConvoToolAdditions               *bool                      `json:"supportsMidConvoToolAdditions,omitempty"`
	SupportsStrictMode                          *bool                      `json:"supportsStrictMode,omitempty"`
	CacheControlFormat                          *string                    `json:"cacheControlFormat,omitempty"` // "anthropic"
	SendSessionAffinityHeaders                  *bool                      `json:"sendSessionAffinityHeaders,omitempty"`
	SessionAffinityFormat                       *SessionAffinityFormat     `json:"sessionAffinityFormat,omitempty"`
	SupportsLongCacheRetention                  *bool                      `json:"supportsLongCacheRetention,omitempty"`
	PromptCacheKeyMode                          *string                    `json:"promptCacheKeyMode,omitempty"` // "auto" | "enabled" | "disabled"
	VllmPriority                                *float64                   `json:"vllmPriority,omitempty"`
}

// OpenAIResponsesCompat holds compatibility settings for OpenAI Responses APIs.
type OpenAIResponsesCompat struct {
	SupportsDeveloperRole           *bool                  `json:"supportsDeveloperRole,omitempty"`
	SupportsMidConvoSystemMessages  *bool                  `json:"supportsMidConvoSystemMessages,omitempty"`
	SessionAffinityFormat           *SessionAffinityFormat `json:"sessionAffinityFormat,omitempty"`
	SupportsLongCacheRetention      *bool                  `json:"supportsLongCacheRetention,omitempty"`
	PromptCacheKeyMode              *string                `json:"promptCacheKeyMode,omitempty"` // "auto" | "enabled" | "disabled"
	SupportsStrictMode              *bool                  `json:"supportsStrictMode,omitempty"`
	SupportsOpenAIGrammarTools      *bool                  `json:"supportsOpenAIGrammarTools,omitempty"`
	SupportsAdditionalTools         *bool                  `json:"supportsAdditionalTools,omitempty"`
	SupportsToolSearch              *bool                  `json:"supportsToolSearch,omitempty"`
	SupportsExplicitPromptCacheMode *bool                  `json:"supportsExplicitPromptCacheMode,omitempty"`
	SupportsMidConvoEffort          *bool                  `json:"supportsMidConvoEffort,omitempty"`
	SupportsMaxOutputTokens         *bool                  `json:"supportsMaxOutputTokens,omitempty"`
	// SupportsReasoningEffort is inert for this API (only
	// openai-completions.ts reads it), but the catalog may declare it on a
	// responses model and the reference stringifies the whole compat object.
	SupportsReasoningEffort *bool `json:"supportsReasoningEffort,omitempty"`
}

// AnthropicAllowedFallbackModel names a model Anthropic accepts in
// `fallbacks` for server-side refusal fallback, with local pricing metadata.
type AnthropicAllowedFallbackModel struct {
	Provider ProviderId `json:"provider"`
	Model    string     `json:"model"`
	Cost     ModelCost  `json:"cost"`
}

// AnthropicMessagesCompat holds compatibility settings for Anthropic
// Messages-compatible APIs.
type AnthropicMessagesCompat struct {
	SupportsEagerToolInputStreaming *bool                           `json:"supportsEagerToolInputStreaming,omitempty"`
	SupportsLongCacheRetention      *bool                           `json:"supportsLongCacheRetention,omitempty"`
	SendSessionAffinityHeaders      *bool                           `json:"sendSessionAffinityHeaders,omitempty"`
	SessionAffinityFormat           *string                         `json:"sessionAffinityFormat,omitempty"` // "openrouter"
	SupportsCacheControlOnTools     *bool                           `json:"supportsCacheControlOnTools,omitempty"`
	SupportsTemperature             *bool                           `json:"supportsTemperature,omitempty"`
	ForceAdaptiveThinking           *bool                           `json:"forceAdaptiveThinking,omitempty"`
	AllowEmptySignature             *bool                           `json:"allowEmptySignature,omitempty"`
	SupportsStrictTools             *bool                           `json:"supportsStrictTools,omitempty"`
	SupportsMidConvoEffort          *bool                           `json:"supportsMidConvoEffort,omitempty"`
	SupportsMidConvoSystemMessages  *bool                           `json:"supportsMidConvoSystemMessages,omitempty"`
	SupportsMidConvoToolChanges     *bool                           `json:"supportsMidConvoToolChanges,omitempty"`
	SupportsMessageThreads          *bool                           `json:"supportsMessageThreads,omitempty"`
	AllowedFallbackModels           []AnthropicAllowedFallbackModel `json:"allowedFallbackModels,omitempty"`
}

// BedrockCompat holds compatibility settings for Amazon Bedrock models.
type BedrockCompat struct {
	SupportsStrictMode *bool `json:"supportsStrictMode,omitempty"`
	// SupportsReasoningReplay is false for models that fail when earlier
	// reasoning is sent back (Kimi K3); the reasoning is then dropped from
	// replayed assistant messages (compat-schema.ts, pi v1.7.0).
	SupportsReasoningReplay *bool `json:"supportsReasoningReplay,omitempty"`
}

// GoogleCompat holds compatibility settings for the Google Generative AI and
// Vertex APIs (pi v1.6.1 compat-schema.ts GoogleCompat).
type GoogleCompat struct {
	// SupportsStrictMode overrides the model ID detection of Gemini 3+ strict
	// tools, e.g. for Gemini models served under IDs without the version.
	SupportsStrictMode *bool `json:"supportsStrictMode,omitempty"`
	// ThinkingConfig selects the thinking control: "level" for Gemini 3+ and
	// Gemma 4, "budget" for Gemini 2.5. Unset falls back to the model ID
	// (pi v1.11.0, ab4f5645a).
	ThinkingConfig *string `json:"thinkingConfig,omitempty"`
	// RequiresToolCallID overrides whether function calls and responses carry
	// the tool call ID. Unset falls back to the model ID (pi v1.11.0, ab4f5645a).
	RequiresToolCallID *bool `json:"requiresToolCallId,omitempty"`
}

// MistralConversationsCompat holds compatibility settings for the Mistral
// chat API.
type MistralConversationsCompat struct {
	SupportsMidConvoSystemMessages *bool `json:"supportsMidConvoSystemMessages,omitempty"`
	// SupportsStrictMode opts in to strict (schema-constrained) function tools.
	// Off by default: Mistral Large 4 can go silent for minutes before a strict
	// tool call (mistral-conversations.ts v1.6.0, #12148).
	SupportsStrictMode *bool `json:"supportsStrictMode,omitempty"`
}

// OpenRouterRouting is OpenRouter provider routing preferences, sent as the
// `provider` field in the request body.
type OpenRouterRouting struct {
	AllowFallbacks         *bool                      `json:"allow_fallbacks,omitempty"`
	RequireParameters      *bool                      `json:"require_parameters,omitempty"`
	DataCollection         *string                    `json:"data_collection,omitempty"` // "deny" | "allow"
	Zdr                    *bool                      `json:"zdr,omitempty"`
	EnforceDistillableText *bool                      `json:"enforce_distillable_text,omitempty"`
	Order                  []string                   `json:"order,omitempty"`
	Only                   []string                   `json:"only,omitempty"`
	Ignore                 []string                   `json:"ignore,omitempty"`
	Quantizations          []string                   `json:"quantizations,omitempty"`
	Sort                   json.RawMessage            `json:"sort,omitempty"` // string | { by, partition }
	MaxPrice               map[string]json.RawMessage `json:"max_price,omitempty"`
	PreferredMinThroughput json.RawMessage            `json:"preferred_min_throughput,omitempty"`
	PreferredMaxLatency    json.RawMessage            `json:"preferred_max_latency,omitempty"`
}

// VercelGatewayRouting is Vercel AI Gateway routing preferences.
type VercelGatewayRouting struct {
	Only  []string `json:"only,omitempty"`
	Order []string `json:"order,omitempty"`
}

// SystemOneCompat overrides image handling for a System One classifier model.
type SystemOneCompat struct {
	ImageInput           *string `json:"imageInput,omitempty"`
	SendImageOptInHeader *bool   `json:"sendImageOptInHeader,omitempty"`
}

// ModelCompat is the union of per-API compat settings; exactly one arm is
// populated, keyed by the model's API.
type ModelCompat struct {
	OpenAICompletions    *OpenAICompletionsCompat
	OpenAIResponses      *OpenAIResponsesCompat
	AnthropicMessages    *AnthropicMessagesCompat
	Bedrock              *BedrockCompat
	Google               *GoogleCompat
	MistralConversations *MistralConversationsCompat
	SystemOne            *SystemOneCompat
}

func (c ModelCompat) MarshalJSON() ([]byte, error) {
	switch {
	case c.OpenAICompletions != nil:
		return json.Marshal(c.OpenAICompletions)
	case c.OpenAIResponses != nil:
		return json.Marshal(c.OpenAIResponses)
	case c.AnthropicMessages != nil:
		return json.Marshal(c.AnthropicMessages)
	case c.Bedrock != nil:
		return json.Marshal(c.Bedrock)
	case c.Google != nil:
		return json.Marshal(c.Google)
	case c.MistralConversations != nil:
		return json.Marshal(c.MistralConversations)
	case c.SystemOne != nil:
		return json.Marshal(c.SystemOne)
	default:
		return []byte("null"), nil
	}
}

// DecodeModelCompat decodes a compat object for a known API. The catalog
// loader and generated data always know the model's api, so decoding is
// explicit rather than probed.
func DecodeModelCompat(api Api, data []byte) (*ModelCompat, error) {
	if len(data) == 0 || string(data) == "null" {
		return nil, nil
	}
	c := &ModelCompat{}
	var err error
	switch api {
	case APIAnthropicMessages:
		c.AnthropicMessages = new(AnthropicMessagesCompat)
		err = json.Unmarshal(data, c.AnthropicMessages)
	case APIOpenAICompletions:
		c.OpenAICompletions = new(OpenAICompletionsCompat)
		err = json.Unmarshal(data, c.OpenAICompletions)
	case APIOpenAIResponses, APIAzureOpenAIResponses, APIOpenAICodexResponses:
		c.OpenAIResponses = new(OpenAIResponsesCompat)
		err = json.Unmarshal(data, c.OpenAIResponses)
	case APIMistralConversations:
		c.MistralConversations = new(MistralConversationsCompat)
		err = json.Unmarshal(data, c.MistralConversations)
	case APIBedrockConverse:
		c.Bedrock = new(BedrockCompat)
		err = json.Unmarshal(data, c.Bedrock)
	case APIGoogleGenerativeAI, APIGoogleVertex:
		c.Google = new(GoogleCompat)
		err = json.Unmarshal(data, c.Google)
	case APITypeSafeSystemOne, APICloudflareWorkersAISystemOne:
		c.SystemOne = new(SystemOneCompat)
		err = json.Unmarshal(data, c.SystemOne)
	default:
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// UnmarshalJSON decodes a compat object when the API is unambiguous (used by
// generic JSON round-trips). Catalog loading uses DecodeModelCompat, which
// knows the model's api.
func (c *ModelCompat) UnmarshalJSON(data []byte) error {
	if len(data) == 0 || string(data) == "null" {
		return nil
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return err
	}
	has := func(k string) bool { _, ok := keys[k]; return ok }
	switch {
	case has("supportsEagerToolInputStreaming") || has("forceAdaptiveThinking") || has("allowedFallbackModels"):
		c.AnthropicMessages = new(AnthropicMessagesCompat)
		return json.Unmarshal(data, c.AnthropicMessages)
	case has("supportsStore") || has("maxTokensField") || has("thinkingFormat") || has("chatTemplateKwargs"):
		c.OpenAICompletions = new(OpenAICompletionsCompat)
		return json.Unmarshal(data, c.OpenAICompletions)
	case has("supportsAdditionalTools") || has("supportsToolSearch") || has("supportsExplicitPromptCacheMode") || has("supportsMaxOutputTokens"):
		c.OpenAIResponses = new(OpenAIResponsesCompat)
		return json.Unmarshal(data, c.OpenAIResponses)
	case len(keys) == 1 && has("supportsMidConvoSystemMessages"):
		c.MistralConversations = new(MistralConversationsCompat)
		return json.Unmarshal(data, c.MistralConversations)
	case has("imageInput") || has("sendImageOptInHeader"):
		c.SystemOne = new(SystemOneCompat)
		return json.Unmarshal(data, c.SystemOne)
	case has("thinkingConfig") || has("requiresToolCallId"):
		c.Google = new(GoogleCompat)
		return json.Unmarshal(data, c.Google)
	default:
		c.OpenAIResponses = new(OpenAIResponsesCompat)
		return json.Unmarshal(data, c.OpenAIResponses)
	}
}

// ModelPromptCache holds prompt cache lifetimes per retention tier (seconds).
type ModelPromptCache map[CacheRetention]int

// Model is the unified model descriptor.
// ModelInputLimits bound what a model accepts in one request (upstream
// ModelInputLimitsSchema). The embedded catalogue carries them for most builtin
// models; callers still fall back to their own defaults when a model leaves
// them unset.
type ModelInputLimits struct {
	MaxRequestBytes int64             `json:"maxRequestBytes,omitempty"`
	Images          *ModelImageLimits `json:"images,omitempty"`
}

// UnmarshalJSON saturates oversized JavaScript-number limits at the int64
// bounds, like Model.UnmarshalJSON does for the same catalog fields.
func (l *ModelInputLimits) UnmarshalJSON(data []byte) error {
	type inputLimitsAlias ModelInputLimits
	var decoded inputLimitsAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		saturated, ok := saturateModelNumbers(data)
		if !ok {
			return err
		}
		if err := json.Unmarshal(saturated, &decoded); err != nil {
			return err
		}
	}
	*l = ModelInputLimits(decoded)
	return nil
}

// ModelImageLimits bound image input for a model.
type ModelImageLimits struct {
	Resize        *ModelImageResize `json:"resize,omitempty"`
	MaxPerMessage int64             `json:"maxPerMessage,omitempty"`
	MaxPerRequest int64             `json:"maxPerRequest,omitempty"`
}

// ModelImageResize is the per-model inline-image resize contract (upstream
// ImageResizeSchema). Unset fields fall back to the caller's defaults, the way
// upstream spreads the object over DEFAULT_OPTIONS; so does a field set to 0,
// because the integer type cannot tell it from an absent field (D474).
type ModelImageResize struct {
	MaxWidth    int64 `json:"maxWidth,omitempty"`
	MaxHeight   int64 `json:"maxHeight,omitempty"`
	MaxBytes    int64 `json:"maxBytes,omitempty"`
	JPEGQuality int64 `json:"jpegQuality,omitempty"`
}

type Model struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	API      Api        `json:"api"`
	Provider ProviderId `json:"provider"`
	BaseURL  string     `json:"baseUrl"`
	// Reasoning reports whether the model supports thinking/reasoning.
	Reasoning        bool             `json:"reasoning"`
	ThinkingLevelMap ThinkingLevelMap `json:"thinkingLevelMap,omitempty"`
	Input            []string         `json:"input"` // "text" | "image"
	// Output lists the produced modalities of an image model ("text" | "image").
	Output        []string          `json:"output,omitempty"`
	InputLimits   *ModelInputLimits `json:"inputLimits,omitempty"`
	Cost          ModelCost         `json:"cost"`
	ContextWindow int64             `json:"contextWindow"`
	MaxTokens     int64             `json:"maxTokens"`
	// SamplingParams are default sampling parameters for this model. See
	// StreamOptions.SamplingParams; per-request keys override these.
	SamplingParams SamplingParams `json:"samplingParams,omitempty"`
	// SamplingParamsOrder retains JavaScript insertion order for samplingParams
	// loaded from JSON. Go map literals should set this explicitly when wire
	// member order matters.
	SamplingParamsOrder []string `json:"-"`
	// SamplingParamsByThinkingLevelOrder retains per-level JSON key order.
	SamplingParamsByThinkingLevelOrder map[ModelThinkingLevel][]string `json:"-"`
	// SamplingParamsByThinkingLevel overrides SamplingParams per effective
	// pi thinking level.
	SamplingParamsByThinkingLevel SamplingParamsByThinkingLevel `json:"samplingParamsByThinkingLevel,omitempty"`
	Headers                       map[string]string             `json:"headers,omitempty"`
	// Rank orders similar matches in model lists and fuzzy model lookups.
	// Lower sorts first; unset is 0 (upstream BaseModel.rank). One scale
	// across all providers, so lookups compare it between providers; providers
	// set it to demote secondary entries.
	Rank *int `json:"rank,omitempty"`
	// Label is a short note model lists show next to the model and match in
	// search, such as "preset" or "hf cache" (upstream BaseModel.label).
	Label *string `json:"label,omitempty"`
	// Compat holds compatibility overrides. If not set, auto-detected from
	// BaseURL.
	Compat *ModelCompat `json:"compat,omitempty"`
	// PromptCache holds the prompt-cache lifetimes per retention tier (seconds).
	// Unset when the provider's cache behavior is unknown; a missing tier means
	// the lifetime is unknown and pi does not warm such caches.
	PromptCache ModelPromptCache `json:"promptCache,omitempty"`
	// Type is the model type; absent means chat (upstream Model.type).
	Type string `json:"type,omitempty"`
	// Loaded records may be image models or carry fields this chat descriptor
	// does not expose. Keep immutable JSON provenance for lossless store clones
	// while still applying changes to the typed fields.
	jsonOriginal json.RawMessage
	jsonBaseline *orderedJSONFields
}

// MarshalJSON preserves loaded fields and member order while applying typed
// edits. Sampling order survives JSON-based model-store clones (upstream
// models-store.ts uses structuredClone).
func (m Model) MarshalJSON() ([]byte, error) {
	fields, err := m.marshalJSONFields()
	if err != nil {
		return nil, err
	}
	if m.jsonOriginal == nil {
		return fields.marshal()
	}
	original, err := decodeOrderedJSONFields(m.jsonOriginal)
	if err != nil {
		return nil, err
	}
	for _, key := range fields.keys {
		before, present := m.jsonBaseline.raw(key)
		after := fields.values[key]
		if !present || !bytes.Equal(before, after) {
			original.set(key, after)
		}
	}
	for _, key := range m.jsonBaseline.keys {
		if _, present := fields.raw(key); !present {
			original.remove(key)
		}
	}
	return original.marshal()
}

func (m Model) marshalJSONFields() (*orderedJSONFields, error) {
	type modelAlias Model
	encoded, err := MarshalJSON(modelAlias(m))
	if err != nil {
		return nil, err
	}
	fields, err := decodeOrderedJSONFields(encoded)
	if err != nil {
		return nil, err
	}
	if len(m.SamplingParams) > 0 {
		params, err := marshalModelSamplingParams(m.SamplingParams, m.SamplingParamsOrder)
		if err != nil {
			return nil, err
		}
		fields.set("samplingParams", params)
	}
	if len(m.SamplingParamsByThinkingLevel) > 0 {
		levels := make(map[ModelThinkingLevel]json.RawMessage, len(m.SamplingParamsByThinkingLevel))
		for level, params := range m.SamplingParamsByThinkingLevel {
			levels[level], err = marshalModelSamplingParams(params, m.SamplingParamsByThinkingLevelOrder[level])
			if err != nil {
				return nil, err
			}
		}
		if err := fields.setAny("samplingParamsByThinkingLevel", levels); err != nil {
			return nil, err
		}
	}
	return fields, nil
}

func marshalModelSamplingParams(params SamplingParams, order []string) ([]byte, error) {
	if params == nil {
		return []byte("null"), nil
	}
	var fields orderedJSONFields
	for _, key := range orderedSamplingKeys(params, order) {
		if err := fields.setAny(key, params[key]); err != nil {
			return nil, err
		}
	}
	return fields.marshal()
}

// modelNumberFields are the Model members the port stores as int64 but the
// reference keeps as JavaScript numbers.
var modelNumberFields = []string{
	"contextWindow", "maxTokens", "maxRequestBytes", "maxPerMessage",
	"maxPerRequest", "maxWidth", "maxHeight", "maxBytes", "jpegQuality",
}

// saturateModelNumbers rewrites a model object's overflowing numeric members to
// the int64 bounds so the standard decoder can read it. It reports false when
// there is nothing to change, leaving the caller's original error in place.
func saturateModelNumbers(data []byte) ([]byte, bool) {
	if trimmed := bytes.TrimSpace(data); len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	changed := false
	out := make([]byte, 0, len(data))
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	out = append(out, '{')
	first := true
	for dec.More() {
		keyToken, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := keyToken.(string)
		if !ok {
			return nil, false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, false
		}
		value := raw
		if !slices.Contains(modelNumberFields, key) &&
			(key == "inputLimits" || key == "images" || key == "resize") {
			if nested, ok := saturateModelNumbers(raw); ok {
				value = nested
				changed = true
			}
		}
		if slices.Contains(modelNumberFields, key) {
			// D837: the reference stores every limit as a JavaScript number, so
			// any numeric spelling JSON admits is a loadable model there. The
			// standard int64 decoder rejects a fraction, a negative zero and an
			// exponent form, so the text is rewritten whenever an int64 cannot
			// read it back unchanged. Parse with a wide mantissa: SetString's
			// default 64-bit mantissa rounds -9223372036854775808.5 to exactly
			// MinInt64 and hides the fraction.
			if number, _, parseErr := big.ParseFloat(string(raw), 10, 200, big.ToNearestEven); parseErr == nil {
				asFloat, _ := number.Float64()
				if needsSaturation(raw, number, asFloat) {
					clamped := strconv.FormatInt(jsnum.ToInt64(asFloat), 10)
					value = json.RawMessage(clamped)
					changed = true
				}
			}
		}
		encodedKey, err := MarshalJSON(key)
		if err != nil {
			return nil, false
		}
		if !first {
			out = append(out, ',')
		}
		first = false
		out = append(out, encodedKey...)
		out = append(out, ':')
		out = append(out, value...)
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	out = append(out, '}')
	if !changed {
		return nil, false
	}
	return out, true
}

// fitsInt64 reports whether an integer-valued number is inside the int64 range.
// The comparison is exact: converting to float64 first rounds a value one below
// MinInt64 UP to exactly MinInt64, which would accept text the int64 decoder
// still rejects.
func fitsInt64(value *big.Float) bool {
	asFloat, _ := value.Float64()
	if math.IsInf(asFloat, 0) {
		return false
	}
	// big.Float compares across precisions exactly, so the decimal bounds are
	// parsed at the same precision as the value.
	lower, _, err := big.ParseFloat("-9223372036854775808", 10, value.Prec(), big.ToNearestEven)
	if err != nil {
		return false
	}
	upper, _, err := big.ParseFloat("9223372036854775808", 10, value.Prec(), big.ToNearestEven)
	if err != nil {
		return false
	}
	return value.Cmp(lower) >= 0 && value.Cmp(upper) < 0
}

func (m *Model) UnmarshalJSON(data []byte) error {
	type modelAlias Model
	var decoded modelAlias
	wire := struct {
		*modelAlias
		Compat json.RawMessage `json:"compat"`
	}{modelAlias: &decoded}
	if err := json.Unmarshal(data, &wire); err != nil {
		// A catalog is JSON parsed by the reference, where every number is a
		// float64, so a limit above int64 max is a valid model there and the
		// port failed the whole store instead. Retry with those fields saturated
		// at the int64 bounds, the same coercion jsnum.ToInt64 applies on the
		// other catalog paths.
		saturated, ok := saturateModelNumbers(data)
		if !ok {
			return err
		}
		if err := json.Unmarshal(saturated, &wire); err != nil {
			return err
		}
		data = saturated
	}
	compat, err := DecodeModelCompat(decoded.API, wire.Compat)
	if err != nil {
		return err
	}
	decoded.Compat = compat
	*m = Model(decoded)
	m.captureSamplingParamOrder(data)
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '{' {
		m.jsonOriginal = append(json.RawMessage(nil), data...)
		m.jsonBaseline, err = m.marshalJSONFields()
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *Model) captureSamplingParamOrder(data []byte) {
	m.SamplingParamsOrder = jsonObjectPropertyKeys(data, "samplingParams")
	if raw := jsonObjectProperty(data, "samplingParamsByThinkingLevel"); len(raw) > 0 {
		var levels map[string]json.RawMessage
		if err := json.Unmarshal(raw, &levels); err == nil {
			m.SamplingParamsByThinkingLevelOrder = make(map[ModelThinkingLevel][]string, len(levels))
			for level, params := range levels {
				m.SamplingParamsByThinkingLevelOrder[level] = directJSONObjectKeys(params)
			}
		}
	}
}

func jsonObjectProperty(data []byte, property string) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(data))
	if _, err := dec.Token(); err != nil {
		return nil
	}
	var found json.RawMessage
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil
		}
		key, ok := token.(string)
		if !ok {
			return nil
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil
		}
		if key == property {
			found = value
		}
	}
	return found
}

func jsonObjectPropertyKeys(data []byte, property string) []string {
	return directJSONObjectKeys(jsonObjectProperty(data, property))
}

func directJSONObjectKeys(data []byte) []string {
	dec := json.NewDecoder(bytes.NewReader(data))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	var keys []string
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil
		}
		key, ok := token.(string)
		if !ok {
			return nil
		}
		keys = append(keys, key)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil
		}
	}
	return jsnum.ObjectKeyOrder(keys)
}

// needsSaturation reports whether a catalog number's text must be rewritten for
// the int64 decoder. The reference keeps these as float64, so a value only has
// to survive as the nearest int64 (D837).
func needsSaturation(raw json.RawMessage, number *big.Float, asFloat float64) bool {
	if math.IsInf(asFloat, 0) {
		return true
	}
	// A fraction or an exponent spelling (`1e18`, `-0.0`) never decodes as an
	// int, even when the value is integral and in range. This also covers a
	// signed zero, whose only such spellings carry a `.` or an exponent.
	return strings.ContainsAny(string(raw), ".eE") || !fitsInt64(number)
}
