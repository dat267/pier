package coding

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/jsnum"
)

// Port of core/model-config.ts: an immutable, credential-blind models.json
// snapshot, plus utils/json.ts (stripJsonComments).
//
// Upstream validates with typebox and reports typebox's message texts.
// The Go port reproduces the same schema (fields, types, required properties,
// minLength, maxItems, integer and numeric bounds, and literal unions) and
// upstream's error *paths*, but the message text is the Go port's own phrasing
// ("Expected string" and similar) rather than typebox's exact wording.

var (
	jsonStringOrCommentPattern = regexp.MustCompile(`"(?:\\.|[^"\\])*"|//[^\n]*`)
	// The trailing class reuses jsWhitespaceClass (prompttemplates.go): JavaScript's
	// \s covers the Unicode space separators and the byte order mark, RE2's does
	// not. A trailing comma followed by one of those is stripped by the pin and
	// would otherwise reach JSON.parse and reject the whole file (CR-068).
	jsonStringOrTrailingComma = regexp.MustCompile(`"(?:\\.|[^"\\])*"|,([` + jsWhitespaceClass + `]*[}\]])`)
)

// StripJSONComments removes `//` line comments and trailing commas from JSON,
// leaving string literals untouched (port of stripJsonComments).
// stripJSONCommentsCalls counts the strip passes a load makes, so a test can
// pin one pass instead of timing the regexes (D808).
var stripJSONCommentsCalls atomic.Int64

func StripJSONComments(input string) string {
	stripJSONCommentsCalls.Add(1)
	withoutComments := jsonStringOrCommentPattern.ReplaceAllStringFunc(input, func(match string) string {
		if strings.HasPrefix(match, `"`) {
			return match
		}
		return ""
	})
	return jsonStringOrTrailingComma.ReplaceAllStringFunc(withoutComments, func(match string) string {
		if strings.HasPrefix(match, `"`) {
			return match
		}
		// match is ",<whitespace><closing brace>"; keep the tail after the comma.
		_, after, ok := strings.Cut(match, ",")
		if !ok {
			return match
		}
		return after
	})
}

// ModelsJSONCostRates are the per-million-token rates.
type ModelsJSONCostRates struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
}

// ModelsJSONCostTier is a volume pricing tier.
type ModelsJSONCostTier struct {
	InputTokensAbove float64 `json:"inputTokensAbove"`
	ModelsJSONCostRates
}

// ModelsJSONCost is a model's pricing, optionally tiered.
//
// ImageOutput sits here rather than in ModelsJSONCostRates because the reference
// puts it on ModelCostSchema only: a tier's schema spreads
// ModelCostRatesProperties alone, so `cost.tiers[].imageOutput` is not a field.
type ModelsJSONCost struct {
	ModelsJSONCostRates
	ImageOutput *float64             `json:"imageOutput,omitempty"`
	Tiers       []ModelsJSONCostTier `json:"tiers,omitempty"`
}

// ModelsJSONCostOverride is a partial cost override.
type ModelsJSONCostOverride struct {
	Input       *float64             `json:"input,omitempty"`
	Output      *float64             `json:"output,omitempty"`
	CacheRead   *float64             `json:"cacheRead,omitempty"`
	CacheWrite  *float64             `json:"cacheWrite,omitempty"`
	ImageOutput *float64             `json:"imageOutput,omitempty"`
	Tiers       []ModelsJSONCostTier `json:"tiers,omitempty"`
}

// ModelsJSONChatTemplateVariable is a `{$var, omitWhenOff}` chat template kwarg.
type ModelsJSONChatTemplateVariable struct {
	Var         string `json:"$var"`
	OmitWhenOff *bool  `json:"omitWhenOff,omitempty"`
}

// ModelsJSONChatTemplateKwarg is a scalar or a variable reference.
type ModelsJSONChatTemplateKwarg struct {
	// Scalar holds string, float64, bool or nil for the scalar form.
	Scalar   any
	Variable *ModelsJSONChatTemplateVariable
}

// UnmarshalJSON decodes either the scalar or the variable form.
func (k *ModelsJSONChatTemplateKwarg) UnmarshalJSON(data []byte) error {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err == nil {
		if _, isObject := probe["$var"]; isObject {
			var variable ModelsJSONChatTemplateVariable
			if err := json.Unmarshal(data, &variable); err != nil {
				return err
			}
			k.Variable = &variable
			return nil
		}
		// An object without $var is not a valid scalar either; keep it opaque.
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		k.Scalar = value
		return nil
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	k.Scalar = value
	return nil
}

// MarshalJSON re-encodes the kwarg.
func (k ModelsJSONChatTemplateKwarg) MarshalJSON() ([]byte, error) {
	if k.Variable != nil {
		return ai.MarshalJSON(k.Variable)
	}
	return ai.MarshalJSON(k.Scalar)
}

// ModelsJSONOpenRouterRouting is the OpenRouter routing policy.
type ModelsJSONOpenRouterRouting struct {
	AllowFallbacks         *bool    `json:"allow_fallbacks,omitempty"`
	RequireParameters      *bool    `json:"require_parameters,omitempty"`
	DataCollection         *string  `json:"data_collection,omitempty"`
	Zdr                    *bool    `json:"zdr,omitempty"`
	EnforceDistillableText *bool    `json:"enforce_distillable_text,omitempty"`
	Order                  []string `json:"order,omitempty"`
	Only                   []string `json:"only,omitempty"`
	Ignore                 []string `json:"ignore,omitempty"`
	Quantizations          []string `json:"quantizations,omitempty"`
	Sort                   any      `json:"sort,omitempty"`
	MaxPrice               any      `json:"max_price,omitempty"`
	PreferredMinThroughput any      `json:"preferred_min_throughput,omitempty"`
	PreferredMaxLatency    any      `json:"preferred_max_latency,omitempty"`
}

// ModelsJSONVercelGatewayRouting is the Vercel AI Gateway routing policy.
type ModelsJSONVercelGatewayRouting struct {
	Only  []string `json:"only,omitempty"`
	Order []string `json:"order,omitempty"`
}

// ModelsJSONFallbackModel is an Anthropic fallback model entry.
type ModelsJSONFallbackModel struct {
	Provider string         `json:"provider"`
	Model    string         `json:"model"`
	Cost     ModelsJSONCost `json:"cost"`
}

// ModelsJSONCompat is the union of the three provider compat schemas.
type ModelsJSONCompat struct {
	// OpenAI Completions.
	SupportsStore                               *bool                                  `json:"supportsStore,omitempty"`
	SupportsDeveloperRole                       *bool                                  `json:"supportsDeveloperRole,omitempty"`
	SupportsReasoningEffort                     *bool                                  `json:"supportsReasoningEffort,omitempty"`
	SupportsUsageInStreaming                    *bool                                  `json:"supportsUsageInStreaming,omitempty"`
	SupportsFinishReason                        *bool                                  `json:"supportsFinishReason,omitempty"`
	MaxTokensField                              *string                                `json:"maxTokensField,omitempty"`
	RequiresToolResultName                      *bool                                  `json:"requiresToolResultName,omitempty"`
	RequiresAssistantAfterToolResult            *bool                                  `json:"requiresAssistantAfterToolResult,omitempty"`
	RequiresNonNullAssistantContent             *bool                                  `json:"requiresNonNullAssistantContent,omitempty"`
	RequiresToolsWithToolHistory                *bool                                  `json:"requiresToolsWithToolHistory,omitempty"`
	RequiresThinkingAsText                      *bool                                  `json:"requiresThinkingAsText,omitempty"`
	RequiresReasoningContentOnAssistantMessages *bool                                  `json:"requiresReasoningContentOnAssistantMessages,omitempty"`
	ThinkingFormat                              *string                                `json:"thinkingFormat,omitempty"`
	ZaiToolStream                               *bool                                  `json:"zaiToolStream,omitempty"`
	SupportsThinkingTokenBudget                 *bool                                  `json:"supportsThinkingTokenBudget,omitempty"`
	ThinkingTokenBudgetField                    *string                                `json:"thinkingTokenBudgetField,omitempty"`
	SupportsMidConvoSystemMessages              *bool                                  `json:"supportsMidConvoSystemMessages,omitempty"`
	SupportsMidConvoToolAdditions               *bool                                  `json:"supportsMidConvoToolAdditions,omitempty"`
	ChatTemplateKwargs                          map[string]ModelsJSONChatTemplateKwarg `json:"chatTemplateKwargs,omitempty"`
	ChatTemplateArgs                            map[string]ModelsJSONChatTemplateKwarg `json:"chatTemplateArgs,omitempty"`
	CacheControlFormat                          *string                                `json:"cacheControlFormat,omitempty"`
	OpenRouterRouting                           *ModelsJSONOpenRouterRouting           `json:"openRouterRouting,omitempty"`
	VercelGatewayRouting                        *ModelsJSONVercelGatewayRouting        `json:"vercelGatewayRouting,omitempty"`
	SupportsOpenAIGrammarTools                  *bool                                  `json:"supportsOpenAIGrammarTools,omitempty"`
	SupportsStrictMode                          *bool                                  `json:"supportsStrictMode,omitempty"`
	// Google Generative AI and Vertex (compat-schema.ts GoogleCompatProperties).
	ThinkingConfig             *string  `json:"thinkingConfig,omitempty"`
	RequiresToolCallID         *bool    `json:"requiresToolCallId,omitempty"`
	SendSessionAffinityHeaders *bool    `json:"sendSessionAffinityHeaders,omitempty"`
	SessionAffinityFormat      *string  `json:"sessionAffinityFormat,omitempty"`
	SupportsLongCacheRetention *bool    `json:"supportsLongCacheRetention,omitempty"`
	PromptCacheKeyMode         *string  `json:"promptCacheKeyMode,omitempty"`
	VLLMPriority               *float64 `json:"vllmPriority,omitempty"`
	// Bedrock (compat-schema.ts:543).
	SupportsReasoningReplay *bool `json:"supportsReasoningReplay,omitempty"`
	// System One (compat-schema.ts:585,591).
	ImageInput           *string `json:"imageInput,omitempty"`
	SendImageOptInHeader *bool   `json:"sendImageOptInHeader,omitempty"`
	// OpenAI Responses.
	SupportsMaxOutputTokens         *bool `json:"supportsMaxOutputTokens,omitempty"`
	SupportsAdditionalTools         *bool `json:"supportsAdditionalTools,omitempty"`
	SupportsToolSearch              *bool `json:"supportsToolSearch,omitempty"`
	SupportsExplicitPromptCacheMode *bool `json:"supportsExplicitPromptCacheMode,omitempty"`
	// Anthropic Messages.
	SupportsEagerToolInputStreaming *bool                     `json:"supportsEagerToolInputStreaming,omitempty"`
	SupportsCacheControlOnTools     *bool                     `json:"supportsCacheControlOnTools,omitempty"`
	SupportsTemperature             *bool                     `json:"supportsTemperature,omitempty"`
	ForceAdaptiveThinking           *bool                     `json:"forceAdaptiveThinking,omitempty"`
	AllowEmptySignature             *bool                     `json:"allowEmptySignature,omitempty"`
	SupportsStrictTools             *bool                     `json:"supportsStrictTools,omitempty"`
	SupportsMidConvoEffort          *bool                     `json:"supportsMidConvoEffort,omitempty"`
	SupportsMidConvoToolChanges     *bool                     `json:"supportsMidConvoToolChanges,omitempty"`
	SupportsMessageThreads          *bool                     `json:"supportsMessageThreads,omitempty"`
	AllowedFallbackModels           []ModelsJSONFallbackModel `json:"allowedFallbackModels,omitempty"`
}

// ModelsJSONPromptCache holds prompt-cache lifetimes in seconds per retention
// tier, as written in models.json.
type ModelsJSONPromptCache map[string]float64

// ModelsJSONModel is one model definition in models.json. Type selects the
// schema: absent or "chat" for chat models, "image", or "classifier".
type ModelsJSONModel struct {
	Type                               string                    `json:"type,omitempty"`
	ID                                 string                    `json:"id"`
	Name                               string                    `json:"name,omitempty"`
	API                                string                    `json:"api,omitempty"`
	BaseURL                            string                    `json:"baseUrl,omitempty"`
	Reasoning                          *bool                     `json:"reasoning,omitempty"`
	ThinkingLevelMap                   ai.ThinkingLevelMap       `json:"thinkingLevelMap,omitempty"`
	Input                              []string                  `json:"input,omitempty"`
	InputLimits                        *ai.ModelInputLimits      `json:"inputLimits,omitempty"`
	Cost                               *ModelsJSONCost           `json:"cost,omitempty"`
	Output                             []string                  `json:"output,omitempty"`
	PromptCache                        ModelsJSONPromptCache     `json:"promptCache,omitempty"`
	ContextWindow                      *float64                  `json:"contextWindow,omitempty"`
	MaxTokens                          *float64                  `json:"maxTokens,omitempty"`
	SamplingParams                     map[string]any            `json:"samplingParams,omitempty"`
	SamplingParamsOrder                []string                  `json:"-"`
	SamplingParamsByThinkingLevel      map[string]map[string]any `json:"samplingParamsByThinkingLevel,omitempty"`
	SamplingParamsByThinkingLevelOrder map[string][]string       `json:"-"`
	Headers                            map[string]string         `json:"headers,omitempty"`
	Compat                             *ModelsJSONCompat         `json:"compat,omitempty"`
}

// ModelsJSONModelOverride is a partial override of a built-in model.
type ModelsJSONModelOverride struct {
	Name                               string                    `json:"name,omitempty"`
	Reasoning                          *bool                     `json:"reasoning,omitempty"`
	ThinkingLevelMap                   ai.ThinkingLevelMap       `json:"thinkingLevelMap,omitempty"`
	Input                              []string                  `json:"input,omitempty"`
	InputLimits                        *ai.ModelInputLimits      `json:"inputLimits,omitempty"`
	Cost                               *ModelsJSONCostOverride   `json:"cost,omitempty"`
	PromptCache                        ModelsJSONPromptCache     `json:"promptCache,omitempty"`
	ContextWindow                      *float64                  `json:"contextWindow,omitempty"`
	MaxTokens                          *float64                  `json:"maxTokens,omitempty"`
	SamplingParams                     map[string]any            `json:"samplingParams,omitempty"`
	SamplingParamsOrder                []string                  `json:"-"`
	SamplingParamsByThinkingLevel      map[string]map[string]any `json:"samplingParamsByThinkingLevel,omitempty"`
	SamplingParamsByThinkingLevelOrder map[string][]string       `json:"-"`
	Headers                            map[string]string         `json:"headers,omitempty"`
	Compat                             *ModelsJSONCompat         `json:"compat,omitempty"`
}

// ModelsJSONImageModelOverride is a partial override of a built-in image model.
type ModelsJSONImageModelOverride struct {
	Name        string                  `json:"name,omitempty"`
	Input       []string                `json:"input,omitempty"`
	InputLimits *ai.ModelInputLimits    `json:"inputLimits,omitempty"`
	Cost        *ModelsJSONCostOverride `json:"cost,omitempty"`
	Headers     map[string]string       `json:"headers,omitempty"`
	Output      []string                `json:"output,omitempty"`
}

// ModelsJSONClassifierModelOverride is a partial override of a classifier model.
type ModelsJSONClassifierModelOverride struct {
	Name          string                  `json:"name,omitempty"`
	Input         []string                `json:"input,omitempty"`
	InputLimits   *ai.ModelInputLimits    `json:"inputLimits,omitempty"`
	Cost          *ModelsJSONCostOverride `json:"cost,omitempty"`
	Headers       map[string]string       `json:"headers,omitempty"`
	ContextWindow *float64                `json:"contextWindow,omitempty"`
	Compat        *ModelsJSONCompat       `json:"compat,omitempty"`
}

// ModelsJSONProvider is one provider entry in models.json.
type ModelsJSONProvider struct {
	Name                     string                                       `json:"name,omitempty"`
	BaseURL                  string                                       `json:"baseUrl,omitempty"`
	APIKey                   string                                       `json:"apiKey,omitempty"`
	API                      string                                       `json:"api,omitempty"`
	OAuth                    string                                       `json:"oauth,omitempty"`
	Headers                  map[string]string                            `json:"headers,omitempty"`
	Compat                   *ModelsJSONCompat                            `json:"compat,omitempty"`
	AuthHeader               *bool                                        `json:"authHeader,omitempty"`
	Models                   []ModelsJSONModel                            `json:"models,omitempty"`
	ModelOverrides           map[string]ModelsJSONModelOverride           `json:"modelOverrides,omitempty"`
	ImageModelOverrides      map[string]ModelsJSONImageModelOverride      `json:"imageModelOverrides,omitempty"`
	ClassifierModelOverrides map[string]ModelsJSONClassifierModelOverride `json:"classifierModelOverrides,omitempty"`
}

// ModelConfig is one immutable load of models.json.
type ModelConfig struct {
	providers map[string]ModelsJSONProvider
	order     []string
	err       string
}

// LoadModelConfig loads models.json. An empty path yields an empty config; a
// missing file yields an empty config with no error.
func LoadModelConfig(modelsJSONPath string) *ModelConfig {
	if modelsJSONPath == "" {
		return &ModelConfig{providers: map[string]ModelsJSONProvider{}}
	}
	path := NormalizePath(modelsJSONPath, PathInputOptions{})
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &ModelConfig{providers: map[string]ModelsJSONProvider{}}
		}
		return &ModelConfig{
			providers: map[string]ModelsJSONProvider{},
			err:       fmt.Sprintf("Failed to load models.json: %v\n\nFile: %s", err, path),
		}
	}

	// Strip once and reuse it (D808). The pin strips once and reads providers from
	// the parsed object (core/model-config.ts:185); this port keeps the file's
	// provider order by scanning the text, and doing that scan on a fresh strip
	// each time ran the two regexes three times over the whole file: 320 ms per
	// load of a 470 KB models.json against the reference's 22 ms.
	stripped := StripJSONComments(StripBom(string(raw)))

	parsed, parseErr := decodeModelsJSONDocument(stripped)
	if parseErr != nil {
		return &ModelConfig{
			providers: map[string]ModelsJSONProvider{},
			err:       fmt.Sprintf("Failed to parse models.json: %v\n\nFile: %s", parseErr, path),
		}
	}

	if validationErrors := validateModelsConfig(parsed); len(validationErrors) > 0 {
		lines := make([]string, 0, len(validationErrors))
		for _, validationError := range validationErrors {
			lines = append(lines, fmt.Sprintf("  - %s: %s", validationError.path, validationError.message))
		}
		message := cmp.Or(strings.Join(lines, "\n"), "Unknown schema error")
		return &ModelConfig{
			providers: map[string]ModelsJSONProvider{},
			err:       fmt.Sprintf("Invalid models.json schema:\n%s\n\nFile: %s", message, path),
		}
	}

	// Decode the validated document into typed providers, preserving the file
	// order for GetProviderIDs.
	object := parsed.(map[string]any)
	providersObject, _ := object["providers"].(map[string]any)
	order := make([]string, 0, len(providersObject))
	// JSON.parse hands back an ordinary object, so integer-like keys lead in
	// ascending order whatever their file position, and `[...map.keys()]` keeps
	// that order (D716).
	seenProviders := map[string]bool{}
	for _, name := range jsnum.ObjectKeyOrder(topLevelJSONOrder(stripped, "providers")) {
		if _, ok := providersObject[name]; ok && !seenProviders[name] {
			seenProviders[name] = true
			order = append(order, name)
		}
	}
	if len(order) != len(providersObject) {
		// Fall back to a sorted order when the raw scan is incomplete.
		order = order[:0]
		for name := range providersObject {
			order = append(order, name)
		}
		slices.Sort(order)
	}

	providers := make(map[string]ModelsJSONProvider, len(providersObject))
	providersRaw := modelConfigProperty([]byte(stripped), "providers")
	for providerID, rawProvider := range modelConfigRawObjectValues(providersRaw) {
		var provider ModelsJSONProvider
		if err := json.Unmarshal(rawProvider, &provider); err != nil {
			continue
		}
		providers[providerID] = provider
	}
	return &ModelConfig{providers: providers, order: order}
}

// decodeModelsJSONDocument decodes the stripped models.json the way JSON.parse
// does: an out-of-range number becomes the corresponding infinity instead of
// rejecting the whole document, while trailing text is still rejected.
func decodeModelsJSONDocument(content string) (any, error) {
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.UseNumber()
	var raw any
	if err := decoder.Decode(&raw); err != nil {
		return nil, err
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err != nil {
			return nil, err
		}
		if len(trailing) > 0 {
			return nil, fmt.Errorf("invalid character %q after top-level value", trailing[0])
		}
		return nil, fmt.Errorf("invalid character after top-level value")
	}
	return modelsJSONValue(raw), nil
}

func modelsJSONValue(value any) any {
	switch typed := value.(type) {
	case json.Number:
		number, _ := strconv.ParseFloat(string(typed), 64)
		return number
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = modelsJSONValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = modelsJSONValue(item)
		}
		return out
	}
	return value
}

// finiteJSONNumber reports a JSON number that is not Infinity or NaN, which
// TypeBox's Number.isFinite guard rejects.
func finiteJSONNumber(entry any) (float64, bool) {
	value, ok := entry.(float64)
	if !ok || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

// topLevelJSONOrder returns the key order of the nested object stored under a
// top-level key (used to keep the file's provider order, which Go maps lose).
func topLevelJSONOrder(content, key string) []string {
	decoder := json.NewDecoder(strings.NewReader(content))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil
	}
	for decoder.More() {
		nameToken, err := decoder.Token()
		if err != nil {
			return nil
		}
		name, ok := nameToken.(string)
		if !ok {
			return nil
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil
		}
		if name != key {
			continue
		}
		nested := json.NewDecoder(strings.NewReader(string(value)))
		nestedToken, err := nested.Token()
		if err != nil || nestedToken != json.Delim('{') {
			return nil
		}
		var order []string
		for nested.More() {
			nestedName, err := nested.Token()
			if err != nil {
				return order
			}
			if name, ok := nestedName.(string); ok {
				order = append(order, name)
			}
			var nestedValue json.RawMessage
			if err := nested.Decode(&nestedValue); err != nil {
				return order
			}
		}
		return order
	}
	return nil
}

// GetProvider returns the provider config, or nil when unknown. The returned
// value is a copy: the config is immutable.
func (c *ModelConfig) GetProvider(providerID string) *ModelsJSONProvider {
	provider, ok := c.providers[providerID]
	if !ok {
		return nil
	}
	return &provider
}

// GetProviderIDs returns the provider ids in file order.
func (c *ModelConfig) GetProviderIDs() []string {
	return append([]string{}, c.order...)
}

// GetError returns the load/validation error, if any.
func (c *ModelConfig) GetError() string {
	return c.err
}

// validationError is one schema failure.
type validationError struct {
	path    string
	message string
}

// validateModelsConfig validates the parsed document against the schema and
// returns every failure with an upstream-style path.
func validateModelsConfig(parsed any) []validationError {
	root, ok := parsed.(map[string]any)
	if !ok {
		return []validationError{{path: "root", message: expectedMessage("object")}}
	}
	var errors []validationError
	if schema, ok := root["$schema"]; ok {
		if _, ok := schema.(string); !ok {
			errors = append(errors, validationError{path: "$schema", message: expectedMessage("string")})
		}
	}
	providers, ok := root["providers"]
	if !ok {
		errors = append(errors, validationError{path: "providers", message: "Expected required property"})
		return errors
	}
	providersObject, ok := providers.(map[string]any)
	if !ok {
		errors = append(errors, validationError{path: "providers", message: expectedMessage("object")})
		return errors
	}
	for _, providerID := range slices.Sorted(maps.Keys(providersObject)) {
		validateProvider(providersObject[providerID], "providers."+providerID, &errors)
	}
	return errors
}

func validateProvider(value any, path string, errors *[]validationError) {
	provider, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path, message: expectedMessage("object")})
		return
	}
	validateOptionalString(provider, "name", path, errors)
	validateOptionalString(provider, "baseUrl", path, errors)
	validateOptionalString(provider, "apiKey", path, errors)
	validateOptionalString(provider, "api", path, errors)
	validateLiteral(provider, "oauth", []string{"radius"}, path, errors)
	validateStringRecord(provider, "headers", path, errors)
	if compat, ok := provider["compat"]; ok {
		validateCompat(compat, path+".compat", errors)
	}
	validateOptionalBool(provider, "authHeader", path, errors)
	if models, ok := provider["models"]; ok {
		list, ok := models.([]any)
		if !ok {
			*errors = append(*errors, validationError{path: path + ".models", message: expectedMessage("array")})
		} else {
			for index, model := range list {
				validateModelDefinition(model, fmt.Sprintf("%s.models.%d", path, index), errors)
			}
		}
	}
	if overrides, ok := provider["modelOverrides"]; ok {
		overrideObject, ok := overrides.(map[string]any)
		if !ok {
			*errors = append(*errors, validationError{path: path + ".modelOverrides", message: expectedMessage("object")})
		} else {
			for _, name := range slices.Sorted(maps.Keys(overrideObject)) {
				validateModelOverride(overrideObject[name], fmt.Sprintf("%s.modelOverrides.%s", path, name), errors)
			}
		}
	}
	if overrides, ok := provider["imageModelOverrides"]; ok {
		overrideObject, ok := overrides.(map[string]any)
		if !ok {
			*errors = append(*errors, validationError{path: path + ".imageModelOverrides", message: expectedMessage("object")})
		} else {
			for _, name := range slices.Sorted(maps.Keys(overrideObject)) {
				validateImageModelOverride(overrideObject[name], fmt.Sprintf("%s.imageModelOverrides.%s", path, name), errors)
			}
		}
	}
	if overrides, ok := provider["classifierModelOverrides"]; ok {
		overrideObject, ok := overrides.(map[string]any)
		if !ok {
			*errors = append(*errors, validationError{path: path + ".classifierModelOverrides", message: expectedMessage("object")})
		} else {
			for _, name := range slices.Sorted(maps.Keys(overrideObject)) {
				validateClassifierModelOverride(overrideObject[name], fmt.Sprintf("%s.classifierModelOverrides.%s", path, name), errors)
			}
		}
	}
}

func validateModelDefinition(value any, path string, errors *[]validationError) {
	model, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path, message: expectedMessage("object")})
		return
	}
	selected := "chat"
	if rawType, ok := model["type"]; ok {
		text, isString := rawType.(string)
		if !isString || (text != "chat" && text != "image" && text != "classifier") {
			*errors = append(*errors, validationError{path: path + ".type", message: `must be "chat", "image" or "classifier"`})
			return
		}
		selected = text
	}
	validateRequiredModelID(model, path, errors)
	validateOptionalString(model, "name", path, errors)
	validateOptionalString(model, "api", path, errors)
	validateOptionalString(model, "baseUrl", path, errors)
	switch selected {
	case "chat":
		validateModelFields(model, path, true, errors)
	case "image":
		validateSharedModelFields(model, path, true, errors)
		validateModelOutput(model, path, errors)
	case "classifier":
		validateSharedModelFields(model, path, true, errors)
		if _, ok := model["contextWindow"]; !ok {
			*errors = append(*errors, validationError{path: path + ".contextWindow", message: "Expected required property"})
		} else {
			validatePositiveNumber(model, "contextWindow", path, errors)
		}
		if compat, ok := model["compat"]; ok {
			validateSystemOneCompat(compat, path+".compat", errors)
		}
	}
}

func validateRequiredModelID(model map[string]any, path string, errors *[]validationError) {
	if id, ok := model["id"]; !ok {
		*errors = append(*errors, validationError{path: path + ".id", message: "Expected required property"})
	} else if text, ok := id.(string); !ok {
		*errors = append(*errors, validationError{path: path + ".id", message: expectedMessage("string")})
	} else if text == "" {
		*errors = append(*errors, validationError{path: path + ".id", message: minLengthMessage(1)})
	}
}

// validateSharedModelFields validates the fields every model type carries.
func validateSharedModelFields(model map[string]any, path string, ratesRequired bool, errors *[]validationError) {
	validateInputList(model, path, errors)
	validateInputLimits(model, path, errors)
	if cost, ok := model["cost"]; ok {
		validateCost(cost, path+".cost", ratesRequired, errors)
	}
	validateStringRecord(model, "headers", path, errors)
}

// validateModelOutput checks an image model's output modalities: "text" or
// "image", with at least one "image" when present.
func validateModelOutput(model map[string]any, path string, errors *[]validationError) {
	value, ok := model["output"]
	if !ok {
		return
	}
	list, ok := value.([]any)
	if !ok {
		*errors = append(*errors, validationError{path: path + ".output", message: expectedMessage("array")})
		return
	}
	hasImage := false
	for index, entry := range list {
		text, ok := entry.(string)
		if !ok || (text != "text" && text != "image") {
			*errors = append(*errors, validationError{
				path:    fmt.Sprintf("%s.output.%d", path, index),
				message: "Expected union value",
			})
			continue
		}
		if text == "image" {
			hasImage = true
		}
	}
	if !hasImage {
		*errors = append(*errors, validationError{path: path + ".output", message: "Expected array to contain at least one matching value"})
	}
}

func validateModelOverride(value any, path string, errors *[]validationError) {
	model, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path, message: expectedMessage("object")})
		return
	}
	validateOptionalString(model, "name", path, errors)
	validateModelFields(model, path, false, errors)
}

func validateImageModelOverride(value any, path string, errors *[]validationError) {
	model, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path, message: expectedMessage("object")})
		return
	}
	validateOptionalString(model, "name", path, errors)
	validateSharedModelFields(model, path, false, errors)
	validateModelOutput(model, path, errors)
}

func validateClassifierModelOverride(value any, path string, errors *[]validationError) {
	model, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path, message: expectedMessage("object")})
		return
	}
	validateOptionalString(model, "name", path, errors)
	validateSharedModelFields(model, path, false, errors)
	validatePositiveNumber(model, "contextWindow", path, errors)
	if compat, ok := model["compat"]; ok {
		validateSystemOneCompat(compat, path+".compat", errors)
	}
}

// validateModelFields preserves the shared field order; override cost rates are optional.
func validateModelFields(model map[string]any, path string, ratesRequired bool, errors *[]validationError) {
	validateOptionalBool(model, "reasoning", path, errors)
	validateThinkingLevelMap(model, path, errors)
	validateInputList(model, path, errors)
	validateInputLimits(model, path, errors)
	validatePromptCache(model, path, errors)
	if cost, ok := model["cost"]; ok {
		validateCost(cost, path+".cost", ratesRequired, errors)
	}
	validatePositiveNumber(model, "contextWindow", path, errors)
	validatePositiveNumber(model, "maxTokens", path, errors)
	validateUnknownRecord(model, "samplingParams", path, errors)
	validateSamplingParamsByThinkingLevel(model, path, errors)
	validateStringRecord(model, "headers", path, errors)
	if compat, ok := model["compat"]; ok {
		validateCompat(compat, path+".compat", errors)
	}
}

// validateInputLimits checks the inputLimits block's shape: maxRequestBytes and
// the images counters are positive integers, and images.resize carries positive
// integers with jpegQuality also bounded above by 100.
func validateInputLimits(record map[string]any, path string, errors *[]validationError) {
	value, ok := record["inputLimits"]
	if !ok {
		return
	}
	limits, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path + ".inputLimits", message: expectedMessage("object")})
		return
	}
	validateIntegerRange(limits, "maxRequestBytes", path+".inputLimits", 0, errors)
	imagesValue, ok := limits["images"]
	if !ok {
		return
	}
	images, ok := imagesValue.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path + ".inputLimits.images", message: expectedMessage("object")})
		return
	}
	validateIntegerRange(images, "maxPerMessage", path+".inputLimits.images", 0, errors)
	validateIntegerRange(images, "maxPerRequest", path+".inputLimits.images", 0, errors)
	resizeValue, ok := images["resize"]
	if !ok {
		return
	}
	resize, ok := resizeValue.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path + ".inputLimits.images.resize", message: expectedMessage("object")})
		return
	}
	resizePath := path + ".inputLimits.images.resize"
	validateIntegerRange(resize, "maxWidth", resizePath, 0, errors)
	validateIntegerRange(resize, "maxHeight", resizePath, 0, errors)
	validateIntegerRange(resize, "maxBytes", resizePath, 0, errors)
	validateIntegerRange(resize, "jpegQuality", resizePath, 100, errors)
}

// validatePromptCache checks the promptCache block: an object whose tier values
// are numbers above zero (Type.Number with exclusiveMinimum 0 per tier).
func validatePromptCache(record map[string]any, path string, errors *[]validationError) {
	value, ok := record["promptCache"]
	if !ok {
		return
	}
	cache, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path + ".promptCache", message: expectedMessage("object")})
		return
	}
	// The schema is open: only the two retention tiers are checked, and an
	// unknown key is left alone (upstream openObject).
	for _, name := range []string{"short", "long"} {
		entry, ok := cache[name]
		if !ok {
			continue
		}
		seconds, ok := finiteJSONNumber(entry)
		if !ok {
			*errors = append(*errors, validationError{path: path + ".promptCache." + name, message: expectedMessage("number")})
			continue
		}
		if !(seconds > 0) {
			*errors = append(*errors, validationError{
				path:    path + ".promptCache." + name,
				message: "Expected number to be greater than 0",
			})
		}
	}
}

func validateThinkingLevelMap(record map[string]any, path string, errors *[]validationError) {
	value, ok := record["thinkingLevelMap"]
	if !ok {
		return
	}
	levelObject, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path + ".thinkingLevelMap", message: expectedMessage("object")})
		return
	}
	for _, level := range []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"} {
		entry, ok := levelObject[level]
		if !ok {
			continue
		}
		if entry == nil {
			continue
		}
		if _, ok := entry.(string); !ok {
			*errors = append(*errors, validationError{
				path:    fmt.Sprintf("%s.thinkingLevelMap.%s", path, level),
				message: "Expected union value",
			})
		}
	}
}

func validateInputList(record map[string]any, path string, errors *[]validationError) {
	value, ok := record["input"]
	if !ok {
		return
	}
	list, ok := value.([]any)
	if !ok {
		*errors = append(*errors, validationError{path: path + ".input", message: expectedMessage("array")})
		return
	}
	for index, entry := range list {
		text, ok := entry.(string)
		if !ok || (text != "text" && text != "image") {
			*errors = append(*errors, validationError{
				path:    fmt.Sprintf("%s.input.%d", path, index),
				message: "Expected union value",
			})
		}
	}
}

func validateCost(value any, path string, ratesRequired bool, errors *[]validationError) {
	cost, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path, message: expectedMessage("object")})
		return
	}
	for _, field := range []string{"input", "output", "cacheRead", "cacheWrite"} {
		entry, ok := cost[field]
		if !ok {
			if ratesRequired {
				*errors = append(*errors, validationError{path: path + "." + field, message: "Expected required property"})
			}
			continue
		}
		if _, ok := finiteJSONNumber(entry); !ok {
			*errors = append(*errors, validationError{path: path + "." + field, message: expectedMessage("number")})
		}
	}
	if imageOutput, ok := cost["imageOutput"]; ok {
		if _, ok := finiteJSONNumber(imageOutput); !ok {
			*errors = append(*errors, validationError{path: path + ".imageOutput", message: expectedMessage("number")})
		}
	}
	if tiers, ok := cost["tiers"]; ok {
		list, ok := tiers.([]any)
		if !ok {
			*errors = append(*errors, validationError{path: path + ".tiers", message: expectedMessage("array")})
			return
		}
		for index, tier := range list {
			tierPath := fmt.Sprintf("%s.tiers.%d", path, index)
			tierObject, ok := tier.(map[string]any)
			if !ok {
				*errors = append(*errors, validationError{path: tierPath, message: expectedMessage("object")})
				continue
			}
			if _, ok := tierObject["inputTokensAbove"]; !ok {
				*errors = append(*errors, validationError{path: tierPath + ".inputTokensAbove", message: "Expected required property"})
			} else if _, ok := finiteJSONNumber(tierObject["inputTokensAbove"]); !ok {
				*errors = append(*errors, validationError{path: tierPath + ".inputTokensAbove", message: expectedMessage("number")})
			}
			for _, field := range []string{"input", "output", "cacheRead", "cacheWrite"} {
				entry, ok := tierObject[field]
				if !ok {
					*errors = append(*errors, validationError{path: tierPath + "." + field, message: "Expected required property"})
					continue
				}
				if _, ok := finiteJSONNumber(entry); !ok {
					*errors = append(*errors, validationError{path: tierPath + "." + field, message: expectedMessage("number")})
				}
			}
		}
	}
}

// compatFieldKind describes how a compat field is validated.
type compatFieldKind int

const (
	compatBool compatFieldKind = iota
	compatNumber
	compatLiteral
	compatChatTemplateRecord
	compatOpenRouterRouting
	compatVercelGatewayRouting
	compatFallbackModels
)

type compatField struct {
	name     string
	kind     compatFieldKind
	literals []string
}

// compatFields is the union of the three provider compat schemas.
var compatFields = []compatField{
	{name: "supportsStore", kind: compatBool},
	{name: "supportsDeveloperRole", kind: compatBool},
	{name: "supportsReasoningEffort", kind: compatBool},
	{name: "supportsUsageInStreaming", kind: compatBool},
	{name: "supportsFinishReason", kind: compatBool},
	{name: "maxTokensField", kind: compatLiteral, literals: []string{"max_completion_tokens", "max_tokens"}},
	{name: "requiresToolResultName", kind: compatBool},
	{name: "requiresAssistantAfterToolResult", kind: compatBool},
	{name: "requiresNonNullAssistantContent", kind: compatBool},
	{name: "requiresToolsWithToolHistory", kind: compatBool},
	{name: "requiresThinkingAsText", kind: compatBool},
	{name: "requiresReasoningContentOnAssistantMessages", kind: compatBool},
	{name: "thinkingFormat", kind: compatLiteral, literals: []string{
		"openai", "openrouter", "together", "baseten", "deepseek", "zai", "qwen",
		"chat-template", "qwen-chat-template", "string-thinking", "ant-ling",
	}},
	{name: "chatTemplateKwargs", kind: compatChatTemplateRecord},
	{name: "chatTemplateArgs", kind: compatChatTemplateRecord},
	{name: "cacheControlFormat", kind: compatLiteral, literals: []string{"anthropic"}},
	{name: "openRouterRouting", kind: compatOpenRouterRouting},
	{name: "vercelGatewayRouting", kind: compatVercelGatewayRouting},
	{name: "supportsOpenAIGrammarTools", kind: compatBool},
	{name: "supportsStrictMode", kind: compatBool},
	{name: "thinkingConfig", kind: compatLiteral, literals: []string{"level", "budget"}},
	{name: "requiresToolCallId", kind: compatBool},
	{name: "sendSessionAffinityHeaders", kind: compatBool},
	{name: "sessionAffinityFormat", kind: compatLiteral, literals: []string{"openai", "openai-nosession", "openrouter"}},
	{name: "supportsLongCacheRetention", kind: compatBool},
	{name: "promptCacheKeyMode", kind: compatLiteral, literals: []string{"auto", "enabled", "disabled"}},
	{name: "zaiToolStream", kind: compatBool},
	{name: "supportsThinkingTokenBudget", kind: compatBool},
	{name: "thinkingTokenBudgetField", kind: compatLiteral, literals: []string{
		"thinking_token_budget", "thinking_budget", "thinking_budget_tokens",
	}},
	{name: "supportsMidConvoSystemMessages", kind: compatBool},
	{name: "supportsMidConvoToolAdditions", kind: compatBool},
	{name: "supportsMidConvoToolChanges", kind: compatBool},
	{name: "supportsAdditionalTools", kind: compatBool},
	{name: "supportsToolSearch", kind: compatBool},
	{name: "supportsExplicitPromptCacheMode", kind: compatBool},
	{name: "vllmPriority", kind: compatNumber},
	{name: "supportsMaxOutputTokens", kind: compatBool},
	{name: "supportsEagerToolInputStreaming", kind: compatBool},
	{name: "supportsCacheControlOnTools", kind: compatBool},
	{name: "supportsTemperature", kind: compatBool},
	{name: "forceAdaptiveThinking", kind: compatBool},
	{name: "allowEmptySignature", kind: compatBool},
	{name: "supportsStrictTools", kind: compatBool},
	{name: "supportsMidConvoEffort", kind: compatBool},
	{name: "supportsMessageThreads", kind: compatBool},
	{name: "allowedFallbackModels", kind: compatFallbackModels},
	// BedrockCompatProperties (compat-schema.ts:543).
	{name: "supportsReasoningReplay", kind: compatBool},
	// SystemOneCompatProperties (compat-schema.ts:585,591).
	{name: "imageInput", kind: compatLiteral, literals: []string{"assets", "images", "state-image-urls"}},
	{name: "sendImageOptInHeader", kind: compatBool},
}

func validateCompat(value any, path string, errors *[]validationError) {
	validateCompatFields(value, path, compatFields, errors)
}

func validateSystemOneCompat(value any, path string, errors *[]validationError) {
	fields := make([]compatField, 0, 2)
	for _, field := range compatFields {
		if field.name == "imageInput" || field.name == "sendImageOptInHeader" {
			fields = append(fields, field)
		}
	}
	validateCompatFields(value, path, fields, errors)
}

func validateCompatFields(value any, path string, fields []compatField, errors *[]validationError) {
	compat, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path, message: "Expected union value"})
		return
	}
	for _, field := range fields {
		entry, ok := compat[field.name]
		if !ok {
			continue
		}
		fieldPath := path + "." + field.name
		switch field.kind {
		case compatBool:
			if _, ok := entry.(bool); !ok {
				*errors = append(*errors, validationError{path: fieldPath, message: expectedMessage("boolean")})
			}
		case compatNumber:
			if _, ok := finiteJSONNumber(entry); !ok {
				*errors = append(*errors, validationError{path: fieldPath, message: expectedMessage("number")})
			}
		case compatLiteral:
			text, ok := entry.(string)
			if !ok || !slices.Contains(field.literals, text) {
				*errors = append(*errors, validationError{path: fieldPath, message: "Expected union value"})
			}
		case compatChatTemplateRecord:
			record, ok := entry.(map[string]any)
			if !ok {
				*errors = append(*errors, validationError{path: fieldPath, message: expectedMessage("object")})
				continue
			}
			for _, name := range slices.Sorted(maps.Keys(record)) {
				validateChatTemplateKwarg(record[name], fieldPath+"."+name, errors)
			}
		case compatOpenRouterRouting:
			validateOpenRouterRouting(entry, fieldPath, errors)
		case compatVercelGatewayRouting:
			validateVercelGatewayRouting(entry, fieldPath, errors)
		case compatFallbackModels:
			list, ok := entry.([]any)
			if !ok {
				*errors = append(*errors, validationError{path: fieldPath, message: expectedMessage("array")})
				continue
			}
			if len(list) > 3 {
				*errors = append(*errors, validationError{path: fieldPath, message: "Expected array length less or equal to 3"})
			}
			for index, item := range list {
				itemPath := fmt.Sprintf("%s.%d", fieldPath, index)
				object, ok := item.(map[string]any)
				if !ok {
					*errors = append(*errors, validationError{path: itemPath, message: expectedMessage("object")})
					continue
				}
				for _, required := range []string{"provider", "model"} {
					entry, ok := object[required]
					if !ok {
						*errors = append(*errors, validationError{path: itemPath + "." + required, message: "Expected required property"})
						continue
					}
					text, ok := entry.(string)
					if !ok {
						*errors = append(*errors, validationError{path: itemPath + "." + required, message: expectedMessage("string")})
					} else if text == "" {
						*errors = append(*errors, validationError{path: itemPath + "." + required, message: minLengthMessage(1)})
					}
				}
				cost, ok := object["cost"]
				if !ok {
					*errors = append(*errors, validationError{path: itemPath + ".cost", message: "Expected required property"})
				} else {
					validateCost(cost, itemPath+".cost", true, errors)
				}
			}
		}
	}
}

func validateChatTemplateKwarg(value any, path string, errors *[]validationError) {
	switch typed := value.(type) {
	case string, bool:
		return
	case float64:
		if !math.IsNaN(typed) && !math.IsInf(typed, 0) {
			return
		}
		*errors = append(*errors, validationError{path: path, message: "Expected union value"})
		return
	case nil:
		return
	case map[string]any:
		varRaw, ok := typed["$var"]
		if !ok {
			*errors = append(*errors, validationError{path: path, message: "Expected union value"})
			return
		}
		text, ok := varRaw.(string)
		if !ok || !slices.Contains([]string{"thinking.enabled", "thinking.effort", "thinking.budget"}, text) {
			*errors = append(*errors, validationError{path: path + ".$var", message: "Expected union value"})
		}
		if omit, ok := typed["omitWhenOff"]; ok {
			if _, ok := omit.(bool); !ok {
				*errors = append(*errors, validationError{path: path + ".omitWhenOff", message: expectedMessage("boolean")})
			}
		}
	default:
		*errors = append(*errors, validationError{path: path, message: "Expected union value"})
	}
}

// validateStringArrayMembers reports members that are present but are not an
// array of strings, using the shared path formatting.
func validateStringArrayMembers(routing map[string]any, names []string, path string, errors *[]validationError) {
	for _, name := range names {
		entry, ok := routing[name]
		if !ok {
			continue
		}
		list, ok := entry.([]any)
		if !ok {
			*errors = append(*errors, validationError{path: path + "." + name, message: expectedMessage("array")})
			continue
		}
		for index, item := range list {
			if _, ok := item.(string); !ok {
				*errors = append(*errors, validationError{
					path:    fmt.Sprintf("%s.%s.%d", path, name, index),
					message: expectedMessage("string"),
				})
			}
		}
	}
}

func validateOpenRouterRouting(value any, path string, errors *[]validationError) {
	routing, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path, message: expectedMessage("object")})
		return
	}
	for _, name := range []string{"allow_fallbacks", "require_parameters", "zdr", "enforce_distillable_text"} {
		if entry, ok := routing[name]; ok {
			if _, ok := entry.(bool); !ok {
				*errors = append(*errors, validationError{path: path + "." + name, message: expectedMessage("boolean")})
			}
		}
	}
	if entry, ok := routing["data_collection"]; ok {
		text, ok := entry.(string)
		if !ok || (text != "deny" && text != "allow") {
			*errors = append(*errors, validationError{path: path + ".data_collection", message: "Expected union value"})
		}
	}
	validateStringArrayMembers(routing, []string{"order", "only", "ignore", "quantizations"}, path, errors)
	if entry, ok := routing["sort"]; ok {
		switch typed := entry.(type) {
		case string:
		case map[string]any:
			if by, ok := typed["by"]; ok {
				if _, ok := by.(string); !ok {
					*errors = append(*errors, validationError{path: path + ".sort.by", message: expectedMessage("string")})
				}
			}
			if partition, ok := typed["partition"]; ok && partition != nil {
				if _, ok := partition.(string); !ok {
					*errors = append(*errors, validationError{path: path + ".sort.partition", message: "Expected union value"})
				}
			}
		default:
			*errors = append(*errors, validationError{path: path + ".sort", message: "Expected union value"})
		}
	}
	if entry, ok := routing["max_price"]; ok {
		price, ok := entry.(map[string]any)
		if !ok {
			*errors = append(*errors, validationError{path: path + ".max_price", message: expectedMessage("object")})
		} else {
			for _, name := range []string{"prompt", "completion", "image", "audio", "request"} {
				if value, ok := price[name]; ok {
					if _, isNumber := finiteJSONNumber(value); isNumber {
						continue
					}
					if _, isString := value.(string); isString {
						continue
					}
					*errors = append(*errors, validationError{path: path + ".max_price." + name, message: "Expected union value"})
				}
			}
		}
	}
	for _, name := range []string{"preferred_min_throughput", "preferred_max_latency"} {
		entry, ok := routing[name]
		if !ok {
			continue
		}
		if _, isNumber := finiteJSONNumber(entry); isNumber {
			continue
		}
		cutoffs, ok := entry.(map[string]any)
		if !ok {
			*errors = append(*errors, validationError{path: path + "." + name, message: "Expected union value"})
			continue
		}
		for _, percentile := range []string{"p50", "p75", "p90", "p99"} {
			if value, ok := cutoffs[percentile]; ok {
				if _, ok := finiteJSONNumber(value); !ok {
					*errors = append(*errors, validationError{
						path:    fmt.Sprintf("%s.%s.%s", path, name, percentile),
						message: expectedMessage("number"),
					})
				}
			}
		}
	}
}

func validateVercelGatewayRouting(value any, path string, errors *[]validationError) {
	routing, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path, message: expectedMessage("object")})
		return
	}
	validateStringArrayMembers(routing, []string{"only", "order"}, path, errors)
}

func validateOptionalString(record map[string]any, name, path string, errors *[]validationError) {
	entry, ok := record[name]
	if !ok {
		return
	}
	text, ok := entry.(string)
	if !ok {
		*errors = append(*errors, validationError{path: path + "." + name, message: expectedMessage("string")})
		return
	}
	if text == "" {
		*errors = append(*errors, validationError{path: path + "." + name, message: minLengthMessage(1)})
	}
}

func validateOptionalBool(record map[string]any, name, path string, errors *[]validationError) {
	entry, ok := record[name]
	if !ok {
		return
	}
	if _, ok := entry.(bool); !ok {
		*errors = append(*errors, validationError{path: path + "." + name, message: expectedMessage("boolean")})
	}
}

// validatePositiveNumber checks an optional number member above zero
// (Type.Number with exclusiveMinimum 0).
func validatePositiveNumber(record map[string]any, name, path string, errors *[]validationError) {
	entry, ok := record[name]
	if !ok {
		return
	}
	value, ok := finiteJSONNumber(entry)
	if !ok {
		*errors = append(*errors, validationError{path: path + "." + name, message: expectedMessage("number")})
		return
	}
	if !(value > 0) {
		*errors = append(*errors, validationError{path: path + "." + name, message: "Expected number to be greater than 0"})
	}
}

// validateIntegerRange checks an optional integer member within [minimum,
// maximum]; a zero maximum means the schema has no upper bound.
func validateIntegerRange(record map[string]any, name, path string, maximum float64, errors *[]validationError) {
	entry, ok := record[name]
	if !ok {
		return
	}
	value, ok := finiteJSONNumber(entry)
	if !ok || value != math.Trunc(value) {
		*errors = append(*errors, validationError{path: path + "." + name, message: expectedMessage("integer")})
		return
	}
	if value < 1 {
		*errors = append(*errors, validationError{
			path:    path + "." + name,
			message: "Expected number to be greater or equal to 1",
		})
		return
	}
	if maximum > 0 && value > maximum {
		*errors = append(*errors, validationError{
			path:    path + "." + name,
			message: fmt.Sprintf("Expected number to be less or equal to %d", int(maximum)),
		})
	}
}

func validateLiteral(record map[string]any, name string, literals []string, path string, errors *[]validationError) {
	entry, ok := record[name]
	if !ok {
		return
	}
	text, ok := entry.(string)
	if !ok || !slices.Contains(literals, text) {
		*errors = append(*errors, validationError{path: path + "." + name, message: "Expected union value"})
	}
}

func validateStringRecord(record map[string]any, name, path string, errors *[]validationError) {
	entry, ok := record[name]
	if !ok {
		return
	}
	object, ok := entry.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path + "." + name, message: expectedMessage("object")})
		return
	}
	for _, key := range slices.Sorted(maps.Keys(object)) {
		if _, ok := object[key].(string); !ok {
			*errors = append(*errors, validationError{
				path:    fmt.Sprintf("%s.%s.%s", path, name, key),
				message: expectedMessage("string"),
			})
		}
	}
}

func validateUnknownRecord(record map[string]any, name, path string, errors *[]validationError) {
	entry, ok := record[name]
	if !ok {
		return
	}
	if _, ok := entry.(map[string]any); !ok {
		*errors = append(*errors, validationError{path: path + "." + name, message: expectedMessage("object")})
	}
}

// validateSamplingParamsByThinkingLevel checks the per-level sampling-params
// object: each of the seven levels must be a record when present.
func validateSamplingParamsByThinkingLevel(record map[string]any, path string, errors *[]validationError) {
	value, ok := record["samplingParamsByThinkingLevel"]
	if !ok {
		return
	}
	levelObject, ok := value.(map[string]any)
	if !ok {
		*errors = append(*errors, validationError{path: path + ".samplingParamsByThinkingLevel", message: expectedMessage("object")})
		return
	}
	for _, level := range []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"} {
		entry, ok := levelObject[level]
		if !ok {
			continue
		}
		if _, ok := entry.(map[string]any); !ok {
			*errors = append(*errors, validationError{
				path:    fmt.Sprintf("%s.samplingParamsByThinkingLevel.%s", path, level),
				message: expectedMessage("object"),
			})
		}
	}
}

// Paths are reported in upstream's formatValidationPath format (dots between
// segments, "root" for the document), built directly by the validator.

func expectedMessage(kind string) string {
	return "Expected " + kind
}

func minLengthMessage(length int) string {
	return fmt.Sprintf("Expected string length greater or equal to %d", length)
}
