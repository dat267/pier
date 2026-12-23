package coding

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dat267/pier/internal/jsnum"

	"github.com/dat267/pier/ai"
)

// errAuthHeaderNeedsKey is the auth-header failure GetAPIKeyAndHeaders rewrites
// into a user-facing "No API key found for <provider>". A sentinel rather than a
// message comparison, so rewording the text cannot silently break the rewrite.
var errAuthHeaderNeedsKey = errors.New("authHeader requires a resolved API key")

// Port of the models.json layer of core/provider-composer.ts: composing
// built-in providers with models.json custom models, overrides, configured
// auth, and request headers.
//
// D41: the extension layer of upstream's composer (ProviderConfigInput,
// ExtensionOAuthConfig, registerProvider / streamSimple overrides) is extension
// mechanics and is out of scope for the port, so every function here takes only
// the models.json config. The behaviour of the remaining layers (base provider
// plus models.json) is ported in full. The ported compat union is the typed
// ai.ModelCompat, so merging decodes the merged flat object with the model's api
// (upstream merges flat objects that consumers interpret).

// AuthStatus is the auth configuration summary surfaced to the UI.
type AuthStatus struct {
	Configured bool
	// Source is one of "stored", "runtime", "environment", "fallback",
	// "models_json_key", "models_json_command".
	Source string
	Label  string
}

// nestedCompatKeys are the compat fields merged key-by-key rather than
// replaced wholesale.
var nestedCompatKeys = []string{"openRouterRouting", "vercelGatewayRouting", "chatTemplateKwargs", "chatTemplateArgs"}

// mergeCompatJSON merges a typed base compat with a flat models.json override
// and decodes the result for the model's api.
func mergeCompatJSON(api ai.Api, base *ai.ModelCompat, override *ModelsJSONCompat) (*ai.ModelCompat, error) {
	if override == nil {
		return base, nil
	}
	baseRaw := []byte{}
	if base != nil {
		encoded, err := ai.MarshalJSON(base)
		if err != nil {
			return nil, err
		}
		baseRaw = encoded
	}
	overrideRaw, err := ai.MarshalJSON(override)
	if err != nil {
		return nil, err
	}
	merged, err := mergeCompatObjects(baseRaw, overrideRaw)
	if err != nil {
		return nil, err
	}
	return ai.DecodeModelCompat(api, merged)
}

// mergeCompatObjects merges two flat compat objects, merging the nested objects
// key by key.
func mergeCompatObjects(baseRaw, overrideRaw []byte) ([]byte, error) {
	base := decodeCompatObject(baseRaw)
	override := decodeCompatObject(overrideRaw)
	for key, value := range override {
		if slices.Contains(nestedCompatKeys, key) {
			baseNested, baseIsObject := base[key].(map[string]any)
			overrideNested, overrideIsObject := value.(map[string]any)
			if baseIsObject || overrideIsObject {
				mergedNested := map[string]any{}
				maps.Copy(mergedNested, baseNested)
				maps.Copy(mergedNested, overrideNested)
				base[key] = mergedNested
				continue
			}
		}
		base[key] = value
	}
	return ai.MarshalJSON(base)
}

func decodeCompatObject(raw []byte) map[string]any {
	out := map[string]any{}
	if len(raw) == 0 || string(raw) == "null" {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}

// mergeInputLimits merges a models.json inputLimits override over the model's
// limits the way upstream mergeInputLimits does: a shallow spread at the top
// level, a shallow spread of images, and a shallow spread of images.resize. A
// block that sets one key therefore keeps the rest of the model's limits.
//
// A zero value means absent: every field in the schema has a minimum of 1, so an
// explicit zero cannot clear a limit.
func mergeInputLimits(base, override *ai.ModelInputLimits) *ai.ModelInputLimits {
	if override == nil {
		return base
	}
	merged := ai.ModelInputLimits{}
	if base != nil {
		merged = *base
	}
	if override.MaxRequestBytes != 0 {
		merged.MaxRequestBytes = override.MaxRequestBytes
	}
	if override.Images != nil {
		images := ai.ModelImageLimits{}
		if merged.Images != nil {
			images = *merged.Images
		}
		if override.Images.MaxPerMessage != 0 {
			images.MaxPerMessage = override.Images.MaxPerMessage
		}
		if override.Images.MaxPerRequest != 0 {
			images.MaxPerRequest = override.Images.MaxPerRequest
		}
		if override.Images.Resize != nil {
			resize := ai.ModelImageResize{}
			if images.Resize != nil {
				resize = *images.Resize
			}
			if override.Images.Resize.MaxWidth != 0 {
				resize.MaxWidth = override.Images.Resize.MaxWidth
			}
			if override.Images.Resize.MaxHeight != 0 {
				resize.MaxHeight = override.Images.Resize.MaxHeight
			}
			if override.Images.Resize.MaxBytes != 0 {
				resize.MaxBytes = override.Images.Resize.MaxBytes
			}
			if override.Images.Resize.JPEGQuality != 0 {
				resize.JPEGQuality = override.Images.Resize.JPEGQuality
			}
			resizeCopy := resize
			images.Resize = &resizeCopy
		}
		imagesCopy := images
		merged.Images = &imagesCopy
	}
	return &merged
}

// applySharedOverride applies the fields every model type's override carries.
func applySharedOverride(updated *ai.Model, name string, input []string, inputLimits *ai.ModelInputLimits, costOverride *ModelsJSONCostOverride) {
	if name != "" {
		updated.Name = name
	}
	if input != nil {
		updated.Input = append([]string{}, input...)
	}
	if inputLimits != nil {
		updated.InputLimits = mergeInputLimits(updated.InputLimits, inputLimits)
	}
	if costOverride != nil {
		cost := updated.Cost
		if costOverride.Input != nil {
			cost.Input = *costOverride.Input
		}
		if costOverride.Output != nil {
			cost.Output = *costOverride.Output
		}
		if costOverride.CacheRead != nil {
			cost.CacheRead = *costOverride.CacheRead
		}
		if costOverride.CacheWrite != nil {
			cost.CacheWrite = *costOverride.CacheWrite
		}
		if costOverride.ImageOutput != nil {
			cost.ImageOutput = costOverride.ImageOutput
		}
		if costOverride.Tiers != nil {
			cost.Tiers = costTiersFromJSON(costOverride.Tiers)
		}
		updated.Cost = cost
	}
}

// systemOneCompat keeps only the System One compat fields a classifier model
// or provider compat contributes (provider-composer.ts systemOneCompat).
func systemOneCompat(config *ModelsJSONCompat) *ModelsJSONCompat {
	if config == nil || (config.ImageInput == nil && config.SendImageOptInHeader == nil) {
		return nil
	}
	return &ModelsJSONCompat{ImageInput: config.ImageInput, SendImageOptInHeader: config.SendImageOptInHeader}
}

// applyModelsJSONModelOverride applies the override map matching the model's type.
func applyModelsJSONModelOverride(model *ai.Model, config *ModelsJSONProvider) (*ai.Model, error) {
	if config == nil {
		return model, nil
	}
	switch ai.GetModelType(model) {
	case "image":
		if override, ok := config.ImageModelOverrides[model.ID]; ok {
			return applyImageModelOverride(model, override)
		}
	case "classifier":
		if override, ok := config.ClassifierModelOverrides[model.ID]; ok {
			return applyClassifierModelOverride(model, override)
		}
	default:
		if override, ok := config.ModelOverrides[model.ID]; ok {
			return applyModelOverride(model, override)
		}
	}
	return model, nil
}

func applyImageModelOverride(model *ai.Model, override ModelsJSONImageModelOverride) (*ai.Model, error) {
	updated := *model
	applySharedOverride(&updated, override.Name, override.Input, override.InputLimits, override.Cost)
	if override.Output != nil {
		updated.Output = append([]string{}, override.Output...)
	}
	return &updated, nil
}

func applyClassifierModelOverride(model *ai.Model, override ModelsJSONClassifierModelOverride) (*ai.Model, error) {
	updated := *model
	applySharedOverride(&updated, override.Name, override.Input, override.InputLimits, override.Cost)
	if override.ContextWindow != nil {
		updated.ContextWindow = jsnum.ToInt64(*override.ContextWindow)
	}
	// Classifier compat is always the System One shape, whatever the classifier api.
	compat, err := mergeCompatJSON(ai.APITypeSafeSystemOne, model.Compat, override.Compat)
	if err != nil {
		return nil, err
	}
	updated.Compat = compat
	return &updated, nil
}

// applyModelOverride applies a models.json chat model override to a base model.
func applyModelOverride(model *ai.Model, override ModelsJSONModelOverride) (*ai.Model, error) {
	updated := *model
	applySharedOverride(&updated, override.Name, override.Input, override.InputLimits, override.Cost)
	if override.Reasoning != nil {
		updated.Reasoning = *override.Reasoning
	}
	if override.ThinkingLevelMap != nil {
		merged := ai.ThinkingLevelMap{}
		maps.Copy(merged, model.ThinkingLevelMap)
		maps.Copy(merged, override.ThinkingLevelMap)
		updated.ThinkingLevelMap = merged
	}
	if override.PromptCache != nil {
		merged := ai.ModelPromptCache{}
		maps.Copy(merged, model.PromptCache)
		maps.Copy(merged, promptCacheFromJSON(override.PromptCache))
		updated.PromptCache = merged
	}
	if override.ContextWindow != nil {
		updated.ContextWindow = jsnum.ToInt64(*override.ContextWindow)
	}
	if override.MaxTokens != nil {
		updated.MaxTokens = jsnum.ToInt64(*override.MaxTokens)
	}
	if override.SamplingParams != nil {
		merged := map[string]json.RawMessage{}
		maps.Copy(merged, model.SamplingParams)
		for key, value := range override.SamplingParams {
			encoded, err := ai.MarshalJSON(value)
			if err != nil {
				continue
			}
			merged[key] = encoded
		}
		updated.SamplingParams = merged
		updated.SamplingParamsOrder = mergeOrderedSamplingKeys(model.SamplingParamsOrder, override.SamplingParamsOrder)
	}
	updated.SamplingParamsByThinkingLevel = mergeSamplingParamsByThinkingLevel(model.SamplingParamsByThinkingLevel, override.SamplingParamsByThinkingLevel)
	updated.SamplingParamsByThinkingLevelOrder = mergeSamplingParamsOrders(model.SamplingParamsByThinkingLevelOrder, override.SamplingParamsByThinkingLevelOrder)
	compat, err := mergeCompatJSON(model.API, model.Compat, override.Compat)
	if err != nil {
		return nil, err
	}
	updated.Compat = compat
	return &updated, nil
}

// promptCacheFromJSON converts the seconds-per-tier map of models.json into
// the model's prompt-cache lifetimes.
func promptCacheFromJSON(values ModelsJSONPromptCache) ai.ModelPromptCache {
	if len(values) == 0 {
		return nil
	}
	out := make(ai.ModelPromptCache, len(values))
	for retention, seconds := range values {
		out[retention] = jsnum.ToInt(seconds)
	}
	return out
}

func costTiersFromJSON(tiers []ModelsJSONCostTier) []ai.ModelCostTier {
	if len(tiers) == 0 {
		return nil
	}
	out := make([]ai.ModelCostTier, 0, len(tiers))
	for _, tier := range tiers {
		out = append(out, ai.ModelCostTier{
			InputTokensAbove: jsnum.ToInt64(tier.InputTokensAbove),
			Input:            tier.Input, Output: tier.Output,
			CacheRead: tier.CacheRead, CacheWrite: tier.CacheWrite,
		})
	}
	return out
}

// modelFromJSON builds one custom model from a models.json definition. models
// are the provider's models so far, used for defaults and non-chat replacement
// (upstream provider-composer.ts modelFromJson).
func modelFromJSON(providerID string, definition ModelsJSONModel, providerConfig ModelsJSONProvider, models []*ai.Model) (*ai.Model, error) {
	modelType := cmp.Or(definition.Type, "chat")
	if modelType == "image" || modelType == "classifier" {
		var replaced *ai.Model
		for _, model := range models {
			if ai.GetModelType(model) == modelType && model.ID == definition.ID {
				replaced = model
				break
			}
		}
		api := definition.API
		if api == "" && replaced != nil {
			api = replaced.API
		}
		if api == "" {
			return nil, fmt.Errorf(`Provider %s, model %s: no "api" specified. Set it on the %s model.`, providerID, definition.ID, modelType)
		}
		if err := checkAPIType(providerID, definition.ID, modelType, api); err != nil {
			return nil, err
		}
		baseURL := definition.BaseURL
		if baseURL == "" {
			baseURL = providerConfig.BaseURL
		}
		if baseURL == "" && replaced != nil {
			baseURL = replaced.BaseURL
		}
		if baseURL == "" {
			return nil, fmt.Errorf(`Provider %s, model %s: no "baseUrl" specified. Set it on the model or the provider.`, providerID, definition.ID)
		}
		shared := sharedModelDefinition(providerID, definition, baseURL)
		if modelType == "image" {
			output := definition.Output
			if output == nil {
				output = []string{"image"}
			}
			shared.Type = "image"
			shared.API = api
			shared.Output = append([]string{}, output...)
			return shared, nil
		}
		providerCompat := systemOneCompat(providerConfig.Compat)
		compat, err := mergeCompatJSON(ai.APITypeSafeSystemOne,
			compatFromConfig(providerCompat, ai.APITypeSafeSystemOne), definition.Compat)
		if err != nil {
			return nil, err
		}
		shared.Type = "classifier"
		shared.API = api
		if definition.ContextWindow != nil {
			shared.ContextWindow = jsnum.ToInt64(*definition.ContextWindow)
		}
		shared.Compat = compat
		return shared, nil
	}

	defAPI := definition.API
	if defAPI == "" {
		defAPI = providerConfig.API
	}
	defaults := findModelDefaults(models, "chat", definition.ID, defAPI)
	api := defAPI
	if api == "" && defaults != nil {
		api = defaults.API
	}
	if api == "" {
		return nil, fmt.Errorf(`Provider %s, model %s: no "api" specified. Set at provider or model level.`, providerID, definition.ID)
	}
	if err := checkAPIType(providerID, definition.ID, "chat", api); err != nil {
		return nil, err
	}
	baseURL := definition.BaseURL
	if baseURL == "" {
		baseURL = providerConfig.BaseURL
	}
	if baseURL == "" && defaults != nil {
		baseURL = defaults.BaseURL
	}
	if baseURL == "" {
		return nil, fmt.Errorf(`Provider %s: "baseUrl" is required when defining custom models.`, providerID)
	}
	if definition.ContextWindow != nil && *definition.ContextWindow <= 0 {
		return nil, fmt.Errorf("Provider %s, model %s: invalid contextWindow", providerID, definition.ID)
	}
	if definition.MaxTokens != nil && *definition.MaxTokens <= 0 {
		return nil, fmt.Errorf("Provider %s, model %s: invalid maxTokens", providerID, definition.ID)
	}

	model := sharedModelDefinition(providerID, definition, baseURL)
	model.API = api
	model.Reasoning = false
	if definition.Reasoning != nil {
		model.Reasoning = *definition.Reasoning
	}
	model.ThinkingLevelMap = definition.ThinkingLevelMap
	model.PromptCache = promptCacheFromJSON(definition.PromptCache)
	model.ContextWindow = 128000
	if definition.ContextWindow != nil {
		model.ContextWindow = jsnum.ToInt64(*definition.ContextWindow)
	}
	model.MaxTokens = 16384
	if definition.MaxTokens != nil {
		model.MaxTokens = jsnum.ToInt64(*definition.MaxTokens)
	}
	model.SamplingParams = encodeSamplingParams(definition.SamplingParams)
	model.SamplingParamsOrder = definition.SamplingParamsOrder
	model.SamplingParamsByThinkingLevel = samplingParamsByThinkingLevel(definition.SamplingParamsByThinkingLevel)
	model.SamplingParamsByThinkingLevelOrder = samplingParamsOrderByThinkingLevel(definition.SamplingParamsByThinkingLevelOrder)
	compat, err := mergeCompatJSON(api, compatFromConfig(providerConfig.Compat, api), definition.Compat)
	if err != nil {
		return nil, err
	}
	model.Compat = compat
	return model, nil
}

// sharedModelDefinition builds the fields every model definition carries.
func sharedModelDefinition(providerID string, definition ModelsJSONModel, baseURL string) *ai.Model {
	name := definition.Name
	if name == "" {
		name = definition.ID
	}
	input := definition.Input
	if input == nil {
		input = []string{"text"}
	}
	var cost ai.ModelCost
	if definition.Cost != nil {
		cost = ai.ModelCost{
			Input: definition.Cost.Input, Output: definition.Cost.Output,
			CacheRead: definition.Cost.CacheRead, CacheWrite: definition.Cost.CacheWrite,
			ImageOutput: definition.Cost.ImageOutput}
		cost.Tiers = costTiersFromJSON(definition.Cost.Tiers)
	}
	return &ai.Model{
		ID:          definition.ID,
		Name:        name,
		Provider:    providerID,
		BaseURL:     baseURL,
		Input:       append([]string{}, input...),
		InputLimits: definition.InputLimits,
		Cost:        cost,
		Headers:     nil,
	}
}

// encodeSamplingParams encodes a JSON sampling-params object.
func encodeSamplingParams(params map[string]any) map[string]json.RawMessage {
	if len(params) == 0 {
		return nil
	}
	encoded := map[string]json.RawMessage{}
	for key, value := range params {
		raw, err := ai.MarshalJSON(value)
		if err != nil {
			continue
		}
		encoded[key] = raw
	}
	if len(encoded) == 0 {
		return nil
	}
	return encoded
}

// mergeSamplingParamsOrders merges two per-level sampling-key orders, keeping
// the base order and appending each override's new keys after it.
func mergeSamplingParamsOrders(base, override map[string][]string) map[ai.ModelThinkingLevel][]string {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	merged := make(map[ai.ModelThinkingLevel][]string, len(base)+len(override))
	for level, keys := range base {
		merged[level] = append([]string(nil), keys...)
	}
	for level, keys := range override {
		key := level
		merged[key] = mergeOrderedSamplingKeys(merged[key], keys)
	}
	return merged
}

func mergeOrderedSamplingKeys(base, override []string) []string {
	seen := make(map[string]bool, len(base)+len(override))
	merged := make([]string, 0, len(base)+len(override))
	for _, keys := range [][]string{base, override} {
		for _, key := range keys {
			if !seen[key] {
				seen[key] = true
				merged = append(merged, key)
			}
		}
	}
	return merged
}

func samplingParamsOrderByThinkingLevel(input map[string][]string) map[ai.ModelThinkingLevel][]string {
	if len(input) == 0 {
		return nil
	}
	out := make(map[ai.ModelThinkingLevel][]string, len(input))
	for level, keys := range input {
		out[level] = append([]string(nil), keys...)
	}
	return out
}

// samplingParamsByThinkingLevel decodes a JSON per-level sampling-params
// object.
func samplingParamsByThinkingLevel(raw map[string]map[string]any) map[string]map[string]json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	out := map[string]map[string]json.RawMessage{}
	for level, params := range raw {
		if encoded := encodeSamplingParams(params); encoded != nil {
			out[level] = encoded
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// mergeSamplingParamsByThinkingLevel merges an override per level (upstream
// mergeSamplingParamsByThinkingLevel). A nil override passes the base through.
func mergeSamplingParamsByThinkingLevel(base map[string]map[string]json.RawMessage, override map[string]map[string]any) map[string]map[string]json.RawMessage {
	if override == nil {
		return base
	}
	merged := map[string]map[string]json.RawMessage{}
	maps.Copy(merged, base)
	for _, level := range []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"} {
		params, ok := override[level]
		if !ok {
			continue
		}
		inner := map[string]json.RawMessage{}
		maps.Copy(inner, base[level])
		for key, value := range params {
			encoded, err := ai.MarshalJSON(value)
			if err != nil {
				continue
			}
			inner[key] = encoded
		}
		merged[level] = inner
	}
	return merged
}

// compatFromConfig decodes a provider-level compat for an api.
func compatFromConfig(compat *ModelsJSONCompat, api ai.Api) *ai.ModelCompat {
	if compat == nil {
		return nil
	}
	encoded, err := ai.MarshalJSON(compat)
	if err != nil {
		return nil
	}
	decoded, err := ai.DecodeModelCompat(api, encoded)
	if err != nil {
		return nil
	}
	return decoded
}

// findModelDefaults picks the baseline model of one type used as the default
// source for a new definition (upstream findModelDefaults).
func findModelDefaults(models []*ai.Model, modelType, modelID, api string) *ai.Model {
	for _, model := range models {
		if ai.GetModelType(model) == modelType && model.ID == modelID {
			return model
		}
	}
	if api != "" {
		for _, model := range models {
			if ai.GetModelType(model) == modelType && model.API == api {
				return model
			}
		}
	}
	if modelType == "chat" {
		for _, model := range models {
			if ai.GetModelType(model) == "chat" && model.API == ai.APIOpenAICompletions {
				return model
			}
		}
	}
	for _, model := range models {
		if ai.GetModelType(model) == modelType {
			return model
		}
	}
	return nil
}

// checkAPIType rejects a model whose api is a built-in API of another model
// type (upstream provider-composer.ts checkApiType). No type is inferred from
// the api.
func checkAPIType(providerID, modelID, modelType, api string) error {
	implementsFor := func(candidate string) bool {
		switch candidate {
		case "chat":
			return ai.GetAPIProvider(api) != nil
		case "image":
			return ai.GetImagesAPIProvider(api) != nil
		default:
			return ai.GetClassifierAPIProvider(api) != nil
		}
	}
	if implementsFor(modelType) {
		return nil
	}
	for _, otherType := range []string{"chat", "image", "classifier"} {
		if otherType == modelType || !implementsFor(otherType) {
			continue
		}
		article := "a"
		if otherType == "image" {
			article = "an"
		}
		hint := fmt.Sprintf(`Set "type": "%s"`, otherType)
		if otherType == "chat" {
			hint = `Remove "type" or set it to "chat"`
		}
		return fmt.Errorf(`Provider %s, model %s: "%s" is %s %s API. %s.`, providerID, modelID, api, article, otherType, hint)
	}
	return nil
}

// applyModelsJSON composes the base models with the models.json config.
func applyModelsJSON(providerID string, baseModels []*ai.Model, config *ModelsJSONProvider) ([]*ai.Model, error) {
	if config == nil {
		return append([]*ai.Model{}, baseModels...), nil
	}
	if config.OAuth != "" && config.BaseURL == "" {
		return nil, fmt.Errorf(`Provider %s: "baseUrl" is required when "oauth" is set.`, providerID)
	}
	hasOverrides := len(config.ModelOverrides) > 0 || len(config.ImageModelOverrides) > 0 || len(config.ClassifierModelOverrides) > 0
	// headers and compat count when the key is present, even as an empty object:
	// upstream tests `!config.headers`, and an object is truthy in JavaScript, so
	// `"headers": {}` specifies the provider instead of leaving it empty.
	hasHeaders := config.Headers != nil
	hasCompat := config.Compat != nil
	if len(config.Models) == 0 && config.BaseURL == "" && !hasHeaders && !hasCompat &&
		!hasOverrides && config.APIKey == "" && config.OAuth == "" && config.AuthHeader == nil {
		return nil, fmt.Errorf(`Provider %s: must specify "baseUrl", "headers", "compat", "modelOverrides", "imageModelOverrides", "classifierModelOverrides", or "models".`, providerID)
	}

	models := make([]*ai.Model, 0, len(baseModels)+len(config.Models))
	for _, model := range baseModels {
		updated := *model
		if config.OAuth != "radius" && config.BaseURL != "" {
			updated.BaseURL = config.BaseURL
		}
		switch ai.GetModelType(model) {
		case "chat":
			compat, err := mergeCompatJSON(model.API, model.Compat, config.Compat)
			if err != nil {
				return nil, err
			}
			updated.Compat = compat
		case "classifier":
			// Classifier models read only System One compat, even when their
			// classifier api is not a System One service.
			compat, err := mergeCompatJSON(ai.APITypeSafeSystemOne, model.Compat, systemOneCompat(config.Compat))
			if err != nil {
				return nil, err
			}
			updated.Compat = compat
		}
		models = append(models, &updated)
	}
	for _, definition := range config.Models {
		modelType := cmp.Or(definition.Type, "chat")
		existingIndex := slices.IndexFunc(models, func(model *ai.Model) bool {
			return ai.GetModelType(model) == modelType && model.ID == definition.ID
		})
		model, err := modelFromJSON(providerID, definition, *config, models)
		if err != nil {
			return nil, err
		}
		if existingIndex >= 0 {
			models[existingIndex] = model
		} else {
			models = append(models, model)
		}
	}
	return models, nil
}

// configuredAPIKey is the models.json configured key.
func configuredAPIKey(config *ModelsJSONProvider) string {
	if config == nil {
		return ""
	}
	return config.APIKey
}

// configuredHeaders are the models.json provider headers.
func configuredHeaders(config *ModelsJSONProvider) map[string]string {
	if config == nil || len(config.Headers) == 0 {
		return nil
	}
	out := map[string]string{}
	maps.Copy(out, config.Headers)
	return out
}

// configContextEnv resolves the environment values a config value references.
func configContextEnv(values []string, ctx ai.AuthContext, explicit map[string]string) map[string]string {
	env := map[string]string{}
	maps.Copy(env, explicit)
	seen := map[string]bool{}
	for _, value := range values {
		for _, name := range GetConfigValueEnvVarNames(value) {
			if seen[name] {
				continue
			}
			seen[name] = true
			if _, ok := env[name]; ok {
				continue
			}
			if resolved, ok := ctx.Env(name); ok {
				env[name] = resolved
			}
		}
	}
	if len(env) == 0 {
		return nil
	}
	return env
}

// composeAPIKeyAuth composes the api-key auth method for a provider from the
// base provider and models.json config.
func composeAPIKeyAuth(providerID string, base *ai.Provider, config *ModelsJSONProvider) *ai.ApiKeyAuth {
	var inherited *ai.ApiKeyAuth
	var baseOAuth *ai.OAuthAuth
	if base != nil {
		inherited = base.Auth.APIKey
		baseOAuth = base.Auth.OAuth
	}
	rawKey := configuredAPIKey(config)
	// OAuth-only providers get no fabricated API-key login method.
	if inherited == nil && rawKey == "" && baseOAuth != nil {
		return nil
	}
	rawHeaders := configuredHeaders(config)
	authHeader := config != nil && config.AuthHeader != nil && *config.AuthHeader

	name := "API key"
	if inherited != nil && inherited.Name != "" {
		name = inherited.Name
	}
	auth := &ai.ApiKeyAuth{Name: name}
	if inherited != nil {
		auth.Login = inherited.Login
	}
	if auth.Login == nil {
		auth.Login = func(interaction *ai.AuthInteraction) (*ai.ApiKeyCredential, error) {
			key, err := interaction.Prompt(ai.AuthPrompt{Type: ai.AuthPromptSecret, Message: "Enter API key"})
			if err != nil {
				return nil, err
			}
			return ai.NewApiKeyCredential(key), nil
		}
	}

	auth.Check = func(input ai.AuthResolveInput) (*ai.AuthCheck, error) {
		if input.Credential != nil {
			if inherited != nil && inherited.Check != nil {
				return inherited.Check(input)
			}
			if input.Credential.Key != "" {
				return &ai.AuthCheck{Type: ai.AuthTypeAPIKey, Source: "stored credential"}, nil
			}
			if inherited != nil && inherited.Resolve != nil {
				resolved, err := inherited.Resolve(input)
				if err != nil || resolved == nil {
					return nil, err
				}
				return &ai.AuthCheck{Type: ai.AuthTypeAPIKey, Source: resolved.Source}, nil
			}
			return nil, nil
		}
		if rawKey != "" {
			if IsCommandConfigValue(rawKey) {
				return &ai.AuthCheck{Type: ai.AuthTypeAPIKey, Source: "configured API key"}, nil
			}
			for _, name := range GetConfigValueEnvVarNames(rawKey) {
				if _, ok := input.Ctx.Env(name); !ok {
					return nil, nil
				}
			}
			return &ai.AuthCheck{Type: ai.AuthTypeAPIKey, Source: "configured API key"}, nil
		}
		if inherited != nil && inherited.Check != nil {
			return inherited.Check(input)
		}
		if inherited != nil && inherited.Resolve != nil {
			resolved, err := inherited.Resolve(input)
			if err != nil || resolved == nil {
				return nil, err
			}
			return &ai.AuthCheck{Type: ai.AuthTypeAPIKey, Source: resolved.Source}, nil
		}
		return nil, nil
	}

	auth.Resolve = func(input ai.AuthResolveInput) (*ai.AuthResult, error) {
		var result *ai.AuthResult
		switch {
		case input.Credential != nil:
			if inherited != nil && inherited.Resolve != nil {
				resolved, err := inherited.Resolve(input)
				if err != nil {
					return nil, err
				}
				result = resolved
			} else if input.Credential.Key != "" {
				result = &ai.AuthResult{
					Auth:   ai.ModelAuth{APIKey: input.Credential.Key},
					Env:    input.Credential.Env,
					Source: "stored credential",
				}
			}
		case rawKey != "":
			env := configContextEnv([]string{rawKey}, input.Ctx, nil)
			key, err := ResolveConfigValueOrThrow(rawKey, fmt.Sprintf(`API key for provider "%s"`, providerID), env)
			if err != nil {
				return nil, err
			}
			if inherited != nil && inherited.Resolve != nil {
				resolved, err := inherited.Resolve(ai.AuthResolveInput{
					Ctx: input.Ctx, Ctx2: input.Ctx2,
					Credential: &ai.ApiKeyCredential{Key: key},
				})
				if err != nil {
					return nil, err
				}
				result = resolved
			} else {
				result = &ai.AuthResult{Auth: ai.ModelAuth{APIKey: key}, Source: "configured API key"}
			}
		default:
			if inherited != nil && inherited.Resolve != nil {
				resolved, err := inherited.Resolve(input)
				if err != nil {
					return nil, err
				}
				result = resolved
			}
		}
		if result == nil {
			return nil, nil
		}
		explicitEnv := map[string]string{}
		if input.Credential != nil {
			maps.Copy(explicitEnv, input.Credential.Env)
		}
		maps.Copy(explicitEnv, result.Env)
		values := make([]string, 0, len(rawHeaders))
		for _, value := range rawHeaders {
			values = append(values, value)
		}
		headerEnv := configContextEnv(values, input.Ctx, explicitEnv)
		headers, err := ResolveHeadersOrThrow(rawHeaders, fmt.Sprintf(`provider "%s"`, providerID), headerEnv)
		if err != nil {
			return nil, err
		}
		withAuth, err := withConfiguredAuth(result.Auth, headers, authHeader)
		if err != nil {
			return nil, err
		}
		return &ai.AuthResult{Auth: withAuth, Env: result.Env, Source: result.Source}, nil
	}
	return auth
}

// withConfiguredAuth merges configured headers into resolved request auth and
// applies the auth-header option.
func withConfiguredAuth(auth ai.ModelAuth, headers map[string]string, authHeader bool) (ai.ModelAuth, error) {
	var merged ai.ProviderHeaders
	if auth.Headers != nil || len(headers) > 0 {
		merged = ai.ProviderHeaders{}
		maps.Copy(merged, auth.Headers)
		for key, value := range headers {
			copied := value
			merged[key] = &copied
		}
	}
	if authHeader {
		if auth.APIKey == "" {
			return ai.ModelAuth{}, errAuthHeaderNeedsKey
		}
		if merged == nil {
			merged = ai.ProviderHeaders{}
		}
		authorization := "Bearer " + auth.APIKey
		merged["Authorization"] = &authorization
	}
	return ai.ModelAuth{APIKey: auth.APIKey, Headers: merged, BaseURL: auth.BaseURL}, nil
}

// composeOAuthAuth returns the provider's OAuth auth method with models.json
// headers and the auth-header option applied to derived request auth.
func composeOAuthAuth(providerID string, base *ai.Provider, config *ModelsJSONProvider) *ai.OAuthAuth {
	if base == nil || base.Auth.OAuth == nil {
		return nil
	}
	oauth := base.Auth.OAuth
	rawHeaders := configuredHeaders(config)
	authHeader := config != nil && config.AuthHeader != nil && *config.AuthHeader
	composed := *oauth
	inner := oauth.ToAuth
	composed.ToAuth = func(credential *ai.OAuthCredential) (*ai.ModelAuth, error) {
		auth := ai.ModelAuth{}
		if inner != nil {
			derived, err := inner(credential)
			if err != nil {
				return nil, err
			}
			if derived != nil {
				auth = *derived
			}
		}
		env := oauthCredentialEnv(credential)
		headers, err := ResolveHeadersOrThrow(rawHeaders, fmt.Sprintf(`provider "%s"`, providerID), env)
		if err != nil {
			return nil, err
		}
		result, err := withConfiguredAuth(auth, headers, authHeader)
		if err != nil {
			return nil, err
		}
		return &result, nil
	}
	return &composed
}

// rawModelHeaders gathers the configured headers for one model. Definitions
// match by type and id, the last definition wins, and override headers apply
// last (upstream provider-composer.ts rawModelHeaders, pi v1.11.0 dbbee5c8d).
func rawModelHeaders(model *ai.Model, config *ModelsJSONProvider) map[string]string {
	if config == nil {
		return nil
	}
	modelType := ai.GetModelType(model)
	headers := map[string]string{}
	for index := len(config.Models) - 1; index >= 0; index-- {
		definition := config.Models[index]
		if cmp.Or(definition.Type, "chat") == modelType && definition.ID == model.ID {
			maps.Copy(headers, definition.Headers)
			break
		}
	}
	switch modelType {
	case "image":
		if override, ok := config.ImageModelOverrides[model.ID]; ok {
			maps.Copy(headers, override.Headers)
		}
	case "classifier":
		if override, ok := config.ClassifierModelOverrides[model.ID]; ok {
			maps.Copy(headers, override.Headers)
		}
	default:
		if override, ok := config.ModelOverrides[model.ID]; ok {
			maps.Copy(headers, override.Headers)
		}
	}
	if len(headers) == 0 {
		return nil
	}
	return headers
}

// ComposeModelProvider composes the built-in and models.json layers without
// reading credentials.
func ComposeModelProvider(providerID string, base *ai.Provider, modelConfig *ModelConfig) (*ai.Provider, error) {
	config := modelConfig.GetProvider(providerID)

	// Validate eagerly so registration reports structural errors immediately.
	if _, err := applyModelsJSON(providerID, baseModels(base), config); err != nil {
		return nil, err
	}
	getModels := func() []*ai.Model {
		models, err := applyModelsJSON(providerID, baseModels(base), config)
		if err != nil {
			return nil
		}
		out := make([]*ai.Model, 0, len(models))
		for _, model := range models {
			applied, err := applyModelsJSONModelOverride(model, config)
			if err != nil {
				continue
			}
			out = append(out, applied)
		}
		return out
	}

	apiKey := composeAPIKeyAuth(providerID, base, config)
	oauth := composeOAuthAuth(providerID, base, config)
	if apiKey == nil && oauth == nil {
		return nil, fmt.Errorf("Provider %s: no authentication method configured.", providerID)
	}

	name := providerID
	switch {
	case config != nil && config.Name != "":
		name = config.Name
	case base != nil && base.Name != "":
		name = base.Name
	}
	baseURL := ""
	if base != nil {
		baseURL = base.BaseURL
	}
	if config != nil && config.BaseURL != "" {
		baseURL = config.BaseURL
	}

	baseImplements := func(provider *ai.Provider, model *ai.Model) bool {
		if provider == nil {
			return false
		}
		modelType := ai.GetModelType(model)
		listed := provider.ChatApis
		switch modelType {
		case "image":
			listed = provider.ImageApis
		case "classifier":
			listed = provider.ClassifierApis
		}
		if slices.Contains(listed, model.API) {
			return true
		}
		for _, entry := range provider.GetAllModels() {
			if ai.GetModelType(entry) == modelType && entry.API == model.API {
				return true
			}
		}
		return false
	}
	streamWith := func(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions, simple bool, simpleOptions *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		if base != nil && baseImplements(base, model) {
			if simple {
				return base.StreamSimple(model, context, simpleOptions)
			}
			return base.Stream(model, context, options)
		}
		api := ai.GetAPIProvider(model.API)
		if api == nil {
			// upstream resolveApiProvider throws here; the port streams an
			// error with the same message (D484).
			return ai.ErrorStreamForModel(model, ai.ErrCodeProvider, fmt.Sprintf("No API provider registered for api: %s", model.API))
		}
		if simple {
			return api.StreamSimple(model, context, simpleOptions)
		}
		return api.Stream(model, context, options)
	}

	var headers ai.ProviderHeaders
	if base != nil {
		headers = base.Headers
	}
	streams := funcStreams{
		stream: func(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
			return streamWith(model, context, options, false, nil)
		},
		streamSimple: func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return streamWith(model, context, nil, true, options)
		},
	}
	var implementation ai.ProviderStreams = streams
	if base != nil && base.HasDeferred() {
		implementation = funcStreamsWithDeferred{funcStreams: streams, base: base}
	}

	classifiers := map[string]ai.ProviderClassifier{}
	if base != nil {
		maps.Copy(classifiers, base.GetClassifierImplementations())
	}
	images := map[string]ai.ProviderImages{}
	if base != nil {
		maps.Copy(images, base.GetImageImplementations())
	}
	modelTypeIndex := map[string]bool{}
	for _, model := range getModels() {
		modelTypeIndex[ai.GetModelType(model)] = true
	}
	for _, model := range getModels() {
		switch ai.GetModelType(model) {
		case "classifier":
			if classifiers[model.API] != nil {
				continue
			}
			if base != nil && baseImplements(base, model) {
				classifiers[model.API] = baseClassifierDelegate{base: base}
			} else if implementation := ai.GetClassifierAPIProvider(model.API); implementation != nil {
				classifiers[model.API] = implementation
			} else {
				classifiers[model.API] = missingClassifierImplementation{providerID: providerID, api: model.API}
			}
		case "image":
			if images[model.API] != nil {
				continue
			}
			if base != nil && baseImplements(base, model) {
				images[model.API] = baseImagesDelegate{base: base}
			} else if implementation := ai.GetImagesAPIProvider(model.API); implementation != nil {
				images[model.API] = implementation
			} else {
				images[model.API] = missingImagesImplementation{providerID: providerID, api: model.API}
			}
		}
	}
	if len(classifiers) == 0 {
		classifiers = nil
	}
	if len(images) == 0 {
		images = nil
	}
	enableClassification := modelTypeIndex["classifier"] || (base != nil && base.SupportsClassification())
	enableImageGeneration := modelTypeIndex["image"] || (base != nil && base.SupportsImageGeneration())
	provider := ai.CreateProvider(ai.CreateProviderOptions{
		ID:                    providerID,
		Name:                  name,
		BaseURL:               baseURL,
		Headers:               headers,
		Auth:                  ai.ProviderAuth{APIKey: apiKey, OAuth: oauth},
		ModelsGetter:          getModels,
		Classifiers:           classifiers,
		Images:                images,
		EnableClassification:  enableClassification,
		EnableImageGeneration: enableImageGeneration,
		Single:                implementation,
	})
	if base != nil {
		provider.RefreshModels = base.RefreshModels
		provider.RefreshModelsAuth = base.RefreshModelsAuth
		provider.FilterModels = base.FilterModels
		provider.FilterAllModels = base.FilterAllModels
		// The Go composer has no extension getter yet (D41); keep the base's
		// recommendation (pi v1.11.0 1b602e5b5 provider-composer.ts).
		provider.GetDefaultModelID = base.GetDefaultModelID
	}
	return provider, nil
}

// funcStreams adapts two functions to ai.ProviderStreams.
type funcStreams struct {
	stream       func(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream
	streamSimple func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream
}

func (f funcStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	return f.stream(model, context, options)
}

func (f funcStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	return f.streamSimple(model, context, options)
}

// funcStreamsWithDeferred delegates deferred responses to the base provider so
// the composed provider keeps that capability.
type funcStreamsWithDeferred struct {
	funcStreams
	base *ai.Provider
}

func (f funcStreamsWithDeferred) FetchDeferred(model *ai.Model, handle *ai.DeferredHandle, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	return f.base.FetchDeferred(model, handle, options)
}

func (f funcStreamsWithDeferred) CancelDeferred(model *ai.Model, handle *ai.DeferredHandle, options *ai.StreamOptions) error {
	return f.base.CancelDeferred(model, handle, options)
}

type baseClassifierDelegate struct{ base *ai.Provider }

func (d baseClassifierDelegate) Classify(model *ai.Model, context ai.ClassifierContext, options *ai.ClassifierOptions) *ai.ClassifierResult {
	return d.base.Classify(model, context, options)
}

type baseImagesDelegate struct{ base *ai.Provider }

func (d baseImagesDelegate) GenerateImages(model *ai.ImagesModel, context ai.ImagesContext, options *ai.ImagesOptions) *ai.AssistantImages {
	return d.base.GenerateImages(model, context, options)
}

// missingClassifierImplementation and missingImagesImplementation report the
// composer's unimplemented-api error, matching provider-composer.ts.
type missingClassifierImplementation struct{ providerID, api string }

func (d missingClassifierImplementation) Classify(model *ai.Model, _ ai.ClassifierContext, _ *ai.ClassifierOptions) *ai.ClassifierResult {
	return ai.ClassifierErrorResult(model, fmt.Errorf(`Provider %s has no classifier implementation for "%s"`, d.providerID, d.api), nil)
}

type missingImagesImplementation struct{ providerID, api string }

func (d missingImagesImplementation) GenerateImages(model *ai.ImagesModel, _ ai.ImagesContext, _ *ai.ImagesOptions) *ai.AssistantImages {
	return ai.ImageErrorResult(model, fmt.Errorf(`Provider %s has no image implementation for "%s"`, d.providerID, d.api), nil)
}

func baseModels(base *ai.Provider) []*ai.Model {
	if base == nil {
		return nil
	}
	return base.GetAllModels()
}

// ResolveConfiguredModelHeaders resolves the configured headers for one model.
func ResolveConfiguredModelHeaders(model *ai.Model, config *ModelsJSONProvider, env map[string]string) (map[string]string, error) {
	return ResolveHeadersOrThrow(rawModelHeaders(model, config), fmt.Sprintf(`model "%s/%s"`, model.Provider, model.ID), env)
}

// CompatibilityRequestConfig is the compatibility-path request configuration.
type CompatibilityRequestConfig struct {
	Headers    ai.ProviderHeaders
	AuthHeader bool
}

// ResolveCompatibilityRequestConfig resolves the headers used when a request
// runs without resolved auth.
func ResolveCompatibilityRequestConfig(model *ai.Model, config *ModelsJSONProvider) (CompatibilityRequestConfig, error) {
	combined := map[string]string{}
	maps.Copy(combined, configuredHeaders(config))
	maps.Copy(combined, rawModelHeaders(model, config))
	configured, err := ResolveHeadersOrThrow(combined, fmt.Sprintf(`model "%s/%s"`, model.Provider, model.ID), nil)
	if err != nil {
		return CompatibilityRequestConfig{}, err
	}
	var headers ai.ProviderHeaders
	if model.Headers != nil || configured != nil {
		headers = ai.ProviderHeaders{}
		for key, value := range model.Headers {
			copied := value
			headers[key] = &copied
		}
		for key, value := range configured {
			copied := value
			headers[key] = &copied
		}
	}
	return CompatibilityRequestConfig{
		Headers:    headers,
		AuthHeader: config != nil && config.AuthHeader != nil && *config.AuthHeader,
	}, nil
}

// ConfiguredRequestAuthStatus reports how a provider's configured key is
// satisfied.
func ConfiguredRequestAuthStatus(config *ModelsJSONProvider) *AuthStatus {
	value := configuredAPIKey(config)
	if value == "" {
		return nil
	}
	if IsCommandConfigValue(value) {
		return &AuthStatus{Configured: true, Source: "models_json_command"}
	}
	names := GetConfigValueEnvVarNames(value)
	if len(names) > 0 {
		if IsConfigValueConfigured(value, nil) {
			return &AuthStatus{Configured: true, Source: "environment", Label: strings.Join(names, ", ")}
		}
		return &AuthStatus{Configured: false}
	}
	return &AuthStatus{Configured: true, Source: "models_json_key"}
}

// oauthCredentialEnv reads the credential-scoped environment values stored on
// an OAuth credential (upstream credential.env).
func oauthCredentialEnv(credential *ai.OAuthCredential) map[string]string {
	if credential == nil || len(credential.Extra) == 0 {
		return nil
	}
	raw, ok := credential.Extra["env"]
	if !ok || len(raw) == 0 {
		return nil
	}
	var env map[string]string
	if err := json.Unmarshal(raw, &env); err != nil || len(env) == 0 {
		return nil
	}
	return env
}
