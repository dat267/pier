package coding

import (
	ctxpkg "context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
)

// Round 99 tests: the model composer (models.json layers) and the api-provider
// registry.

type providerComposerTestClassifier struct{}

func (providerComposerTestClassifier) Classify(model *ai.Model, _ ai.ClassifierContext, _ *ai.ClassifierOptions) *ai.ClassifierResult {
	return &ai.ClassifierResult{API: model.API, Provider: model.Provider, Model: model.ID, StopReason: ai.ClassifierStopStop}
}

// Reference: pi v1.4.0 packages/ai/src/models.ts createProvider and
// packages/ai/src/providers/openai.ts classifier registration.
func TestComposeModelProviderPreservesClassifierModelsAndDispatch(t *testing.T) {
	classifier := &ai.Model{ID: "decision", API: ai.APIOpenAIDecisions, Provider: "openai", Type: "classifier"}
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "openai", Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "OpenAI"}},
		Models:          []*ai.Model{classifier},
		Classifiers:     map[string]ai.ProviderClassifier{ai.APIOpenAIDecisions: providerComposerTestClassifier{}},
		FilterAllModels: func(models []*ai.Model, _ *ai.Credential) []*ai.Model { return models },
	})
	composed, err := ComposeModelProvider("openai", base, &ModelConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if len(composed.GetClassifierModels()) != 1 || composed.FilterAllModels == nil {
		t.Fatalf("composed classifiers=%v filterAllModels=%v", composed.GetClassifierModels(), composed.FilterAllModels != nil)
	}
	result := composed.Classify(classifier, ai.ClassifierContext{}, nil)
	if result.StopReason != ai.ClassifierStopStop {
		t.Fatalf("classifier dispatch = %+v", result)
	}
}

// Reference: pi v1.11.0 1b602e5b5 packages/coding-agent/src/core/provider-composer.ts
// composeModelProvider keeps the base provider's default recommendation.
func TestComposeModelProviderPreservesProviderDefaultRecommendation(t *testing.T) {
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "native", Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "key"}},
		GetDefaultModelID: func() string { return "account" },
	})
	composed, err := ComposeModelProvider("native", base, &ModelConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if composed.GetDefaultModelID == nil {
		t.Fatal("GetDefaultModelID is nil")
	}
	if got := composed.GetDefaultModelID(); got != "account" {
		t.Fatalf("GetDefaultModelID = %q, want account", got)
	}
}

func TestAPIRegistryBuiltins(t *testing.T) {
	apis := []ai.Api{
		ai.APIAnthropicMessages, ai.APIOpenAICompletions, ai.APIOpenAIResponses,
		ai.APIOpenAICodexResponses, ai.APIAzureOpenAIResponses, ai.APIGoogleGenerativeAI,
		ai.APIGoogleVertex, ai.APIMistralConversations, ai.APIBedrockConverse, ai.APIPiMessages,
	}
	for _, api := range apis {
		if ai.GetAPIProvider(api) == nil {
			t.Fatalf("missing built-in implementation for %s", api)
		}
	}
	if ai.GetAPIProvider("not-an-api") != nil {
		t.Fatal("unknown api must have no provider")
	}

	// A mismatched api produces an error stream naming both apis.
	model := &ai.Model{ID: "m", API: ai.APIOpenAICompletions, Provider: "p"}
	stream := ai.GetAPIProvider(ai.APIAnthropicMessages).Stream(model, ai.TranscriptContext{}, nil)
	message, err := stream.Result(t.Context())
	if err != nil {
		t.Fatalf("mismatched api result: %v", err)
	}
	if message == nil || message.StopReason != ai.StopError || message.ErrorMessage == nil ||
		*message.ErrorMessage != "Mismatched api: openai-completions expected anthropic-messages" {
		t.Fatalf("message = %+v", message)
	}

	// Registration and unregistration by source id, without clobbering the
	// built-ins.
	sourceID := "test-source"
	ai.RegisterAPIProvider(ai.APIAnthropicMessages, funcStreams{}, sourceID)
	if ai.GetAPIProvider(ai.APIAnthropicMessages) == nil {
		t.Fatal("registration failed")
	}
	ai.UnregisterAPIProviders(sourceID)
	ai.ResetAPIProviders()
	if ai.GetAPIProvider(ai.APIAnthropicMessages) == nil {
		t.Fatal("built-in lost after reset")
	}
}

func loadConfig(t *testing.T, content string) *ModelConfig {
	t.Helper()
	path := filepath.Join(t.TempDir(), "models.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	config := LoadModelConfig(path)
	if err := config.GetError(); err != "" {
		t.Fatalf("config error = %s", err)
	}
	return config
}

func anthropicBaseModel() *ai.Model {
	return &ai.Model{
		ID: "builtin-model", Name: "Builtin", API: ai.APIAnthropicMessages, Provider: "anthropic",
		BaseURL: "https://api.anthropic.com", Input: []string{"text"},
		Cost:          ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}},
		ContextWindow: 200000, MaxTokens: 8192,
	}
}

func anthropicBaseProvider() *ai.Provider {
	return ai.CreateProvider(ai.CreateProviderOptions{
		ID: "anthropic", Name: "Anthropic", BaseURL: "https://api.anthropic.com",
		Auth:   ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "Anthropic API key"}},
		Models: []*ai.Model{anthropicBaseModel()},
		Single: funcStreams{},
	})
}

// Reference: pi v1.4.0 packages/coding-agent/src/core/provider-composer.ts
// only matches chat models when applying models.json entries and finding defaults.
func TestApplyModelsJSONMatchesChatWhenIDsOverlapClassifier(t *testing.T) {
	classifier := &ai.Model{ID: "same", Name: "Classifier", API: ai.APIOpenAIDecisions, Provider: "openai", BaseURL: "https://openai.test/v1", Type: "classifier"}
	chat := &ai.Model{ID: "same", Name: "Chat", API: ai.APIOpenAIResponses, Provider: "openai", BaseURL: "https://openai.test/v1", Type: "chat"}
	models, err := applyModelsJSON("openai", []*ai.Model{classifier, chat}, &ModelsJSONProvider{
		BaseURL: "https://configured.test/v1",
		Models:  []ModelsJSONModel{{ID: "same", Name: "Configured"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].Type != "classifier" || models[0].API != ai.APIOpenAIDecisions || models[1].Type != "" || models[1].API != ai.APIOpenAIResponses {
		t.Fatalf("models = %+v", models)
	}
}

// Reference: pi v1.4.0 packages/coding-agent/src/core/provider-composer.ts
// applies models.json modelOverrides only to chat models.
func TestComposeModelProviderAppliesOverridesOnlyToChat(t *testing.T) {
	classifier := &ai.Model{ID: "same", Name: "Classifier", API: ai.APIOpenAIDecisions, Provider: "openai", BaseURL: "https://openai.test/v1", Type: "classifier", ContextWindow: 922000}
	chat := &ai.Model{ID: "same", Name: "Chat", API: ai.APIOpenAIResponses, Provider: "openai", BaseURL: "https://openai.test/v1", Type: "chat", ContextWindow: 1000}
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "openai", Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "OpenAI"}}, Models: []*ai.Model{classifier, chat},
	})
	config := &ModelConfig{providers: map[string]ModelsJSONProvider{
		"openai": {ModelOverrides: map[string]ModelsJSONModelOverride{"same": {Name: "Configured"}}},
	}}
	provider, err := ComposeModelProvider("openai", base, config)
	if err != nil {
		t.Fatal(err)
	}
	models := provider.GetAllModels()
	if len(models) != 2 || models[0].Type != "classifier" || models[0].Name != "Classifier" || models[1].Type != "chat" || models[1].Name != "Configured" {
		t.Fatalf("models = %+v", models)
	}
}

// Reference: pi v1.11.0 dbbee5c8d packages/coding-agent/src/core/provider-composer.ts
// rawModelHeaders matches definitions by type and id, while override headers
// apply only from the map of that type and win last.
func TestModelsJSONHeadersOnlyApplyToChatWhenIDsOverlapClassifier(t *testing.T) {
	config := &ModelsJSONProvider{
		ModelOverrides: map[string]ModelsJSONModelOverride{"same": {Headers: map[string]string{"X-Configured": "override"}}},
		Models:         []ModelsJSONModel{{ID: "same", Headers: map[string]string{"X-Configured": "model"}}},
	}
	classifier := &ai.Model{ID: "same", Provider: "openai", API: ai.APIOpenAIDecisions, Type: "classifier"}
	chat := &ai.Model{ID: "same", Provider: "openai", API: ai.APIOpenAIResponses, Type: "chat"}
	classifierHeaders, err := ResolveConfiguredModelHeaders(classifier, config, nil)
	if err != nil || len(classifierHeaders) != 0 {
		t.Fatalf("classifier headers = %v, err = %v", classifierHeaders, err)
	}
	chatHeaders, err := ResolveConfiguredModelHeaders(chat, config, nil)
	if err != nil || chatHeaders["X-Configured"] != "override" {
		t.Fatalf("chat headers = %v, err = %v", chatHeaders, err)
	}
	config.Models = []ModelsJSONModel{{Type: "classifier", ID: "same", Headers: map[string]string{"X-Configured": "classifier-model"}}}
	classifierHeaders, err = ResolveConfiguredModelHeaders(classifier, config, nil)
	if err != nil || classifierHeaders["X-Configured"] != "classifier-model" {
		t.Fatalf("classifier definition headers = %v, err = %v", classifierHeaders, err)
	}
	chatHeaders, err = ResolveConfiguredModelHeaders(chat, config, nil)
	if err != nil || chatHeaders["X-Configured"] != "override" {
		t.Fatalf("chat headers after classifier definition = %v, err = %v", chatHeaders, err)
	}
}

func TestApplyModelsJSONCustomModels(t *testing.T) {
	config := &ModelsJSONProvider{
		BaseURL: "https://custom.example.com/v1",
		API:     ai.APIOpenAICompletions,
		Models: []ModelsJSONModel{
			{ID: "custom-model", Name: "Custom", SamplingParamsByThinkingLevel: map[string]map[string]any{"high": {"temperature": 0.8}}},
			{ID: "builtin-model", Name: "Replaced", ContextWindow: new(float64(1000))},
		},
	}
	models, err := applyModelsJSON("custom", []*ai.Model{anthropicBaseModel()}, config)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("models = %+v", models)
	}
	// The base model keeps its position but takes the provider baseUrl.
	base := models[0]
	if base.ID != "builtin-model" || base.Name != "Replaced" || base.ContextWindow != 1000 {
		t.Fatalf("base = %+v", base)
	}
	if base.BaseURL != "https://custom.example.com/v1" {
		t.Fatalf("baseUrl = %s", base.BaseURL)
	}
	// A custom model inherits defaults from the matching/default base model.
	custom := models[1]
	if custom.ID != "custom-model" || custom.Name != "Custom" || custom.API != ai.APIOpenAICompletions {
		t.Fatalf("custom = %+v", custom)
	}
	if custom.Provider != "custom" || custom.BaseURL != "https://custom.example.com/v1" {
		t.Fatalf("custom = %+v", custom)
	}
	// Defaults: reasoning false, input text, zero cost, 128k/16384.
	if custom.Reasoning || len(custom.Input) != 1 || custom.Input[0] != "text" {
		t.Fatalf("custom = %+v", custom)
	}
	if custom.ContextWindow != 128000 || custom.MaxTokens != 16384 {
		t.Fatalf("custom = %+v", custom)
	}
	// The custom model carries its per-level sampling parameters.
	if string(custom.SamplingParamsByThinkingLevel["high"]["temperature"]) != "0.8" {
		t.Fatalf("custom per-level = %+v", custom.SamplingParamsByThinkingLevel)
	}
	// The name falls back to the id.
	config = &ModelsJSONProvider{API: ai.APIOpenAICompletions, BaseURL: "https://x"}
	_, err = applyModelsJSON("p", nil, config)
	if err != nil {
		t.Fatal(err)
	}
	config.Models = []ModelsJSONModel{{ID: "no-name"}}
	models, err = applyModelsJSON("p", nil, config)
	if err != nil || len(models) != 1 || models[0].Name != "no-name" {
		t.Fatalf("models = %+v err = %v", models, err)
	}
}

func TestApplyModelsJSONErrors(t *testing.T) {
	// An empty config entry is rejected.
	if _, err := applyModelsJSON("p", nil, &ModelsJSONProvider{}); err == nil ||
		err.Error() != `Provider p: must specify "baseUrl", "headers", "compat", "modelOverrides", "imageModelOverrides", "classifierModelOverrides", or "models".` {
		t.Fatalf("err = %v", err)
	}
	// oauth requires a baseUrl.
	if _, err := applyModelsJSON("p", nil, &ModelsJSONProvider{OAuth: "radius"}); err == nil ||
		err.Error() != `Provider p: "baseUrl" is required when "oauth" is set.` {
		t.Fatalf("err = %v", err)
	}
	// A custom model needs an api.
	if _, err := applyModelsJSON("p", nil, &ModelsJSONProvider{Models: []ModelsJSONModel{{ID: "m"}}, BaseURL: "https://x"}); err == nil ||
		err.Error() != `Provider p, model m: no "api" specified. Set at provider or model level.` {
		t.Fatalf("err = %v", err)
	}
	// A custom model needs a baseUrl.
	if _, err := applyModelsJSON("p", nil, &ModelsJSONProvider{Models: []ModelsJSONModel{{ID: "m"}}, API: ai.APIOpenAICompletions}); err == nil ||
		err.Error() != `Provider p: "baseUrl" is required when defining custom models.` {
		t.Fatalf("err = %v", err)
	}
	// Positive contextWindow/maxTokens only.
	if _, err := applyModelsJSON("p", nil, &ModelsJSONProvider{API: ai.APIOpenAICompletions, BaseURL: "https://x",
		Models: []ModelsJSONModel{{ID: "m", ContextWindow: new(float64(0))}}}); err == nil ||
		err.Error() != "Provider p, model m: invalid contextWindow" {
		t.Fatalf("err = %v", err)
	}
	if _, err := applyModelsJSON("p", nil, &ModelsJSONProvider{API: ai.APIOpenAICompletions, BaseURL: "https://x",
		Models: []ModelsJSONModel{{ID: "m", MaxTokens: new(float64(-1))}}}); err == nil ||
		err.Error() != "Provider p, model m: invalid maxTokens" {
		t.Fatalf("err = %v", err)
	}
	// A radius oauth provider keeps the base urls.
	models, err := applyModelsJSON("radius", []*ai.Model{anthropicBaseModel()}, &ModelsJSONProvider{OAuth: "radius", BaseURL: "https://keep"})
	if err != nil || len(models) != 1 || models[0].BaseURL != "https://api.anthropic.com" {
		t.Fatalf("models = %+v err = %v", models, err)
	}
}

func TestApplyModelOverride(t *testing.T) {
	base := anthropicBaseModel()
	base.ThinkingLevelMap = ai.ThinkingLevelMap{ai.ThinkLow: new("low")}
	base.SamplingParams = map[string]json.RawMessage{"temperature": json.RawMessage("0.1")}
	base.SamplingParamsByThinkingLevel = map[string]map[string]json.RawMessage{
		"high": {"temperature": json.RawMessage("0.8"), "top_p": json.RawMessage("0.9")},
	}
	base.Compat = &ai.ModelCompat{AnthropicMessages: &ai.AnthropicMessagesCompat{}}

	override := ModelsJSONModelOverride{
		Name:             "Overridden",
		Reasoning:        new(true),
		ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkHigh: new("high"), ai.ThinkLow: nil},
		Input:            []string{"text", "image"},
		Cost:             &ModelsJSONCostOverride{Input: new(float64(1)), Tiers: []ModelsJSONCostTier{{InputTokensAbove: 100, Input: 2, Output: 3, CacheRead: 4, CacheWrite: 5}}},
		ContextWindow:    new(float64(500)),
		MaxTokens:        new(float64(100)),
		SamplingParams:   map[string]any{"temperature": 0.7, "topP": 0.9},
		SamplingParamsByThinkingLevel: map[string]map[string]any{
			"high": {"temperature": 0.5},
			"low":  {"top_k": 20},
		},
		Compat: &ModelsJSONCompat{SupportsTemperature: new(true)},
	}
	updated, err := applyModelOverride(base, override)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Overridden" || !updated.Reasoning {
		t.Fatalf("override = %+v", updated)
	}
	if level := updated.ThinkingLevelMap[ai.ThinkHigh]; level == nil || *level != "high" {
		t.Fatalf("thinkingLevelMap = %+v", updated.ThinkingLevelMap)
	}
	if updated.ThinkingLevelMap[ai.ThinkLow] != nil {
		t.Fatal("low must be cleared by the override")
	}
	if len(updated.Input) != 2 || updated.ContextWindow != 500 || updated.MaxTokens != 100 {
		t.Fatalf("override = %+v", updated)
	}
	// The cost merges field by field and keeps unspecified rates.
	if updated.Cost.Input != 1 || updated.Cost.Output != 15 || updated.Cost.CacheRead != 0.3 || updated.Cost.CacheWrite != 3.75 {
		t.Fatalf("cost = %+v", updated.Cost)
	}
	if len(updated.Cost.Tiers) != 1 {
		t.Fatalf("tiers = %+v", updated.Cost.Tiers)
	}
	if tier := updated.Cost.Tiers[0]; tier.InputTokensAbove != 100 || tier.Input != 2 || tier.Output != 3 || tier.CacheRead != 4 || tier.CacheWrite != 5 {
		t.Fatalf("tier = %+v", tier)
	}
	// Sampling params merge, with the override winning.
	var temperature float64
	if err := json.Unmarshal(updated.SamplingParams["temperature"], &temperature); err != nil || temperature != 0.7 {
		t.Fatalf("temperature = %v err = %v", temperature, err)
	}
	if _, ok := updated.SamplingParams["topP"]; !ok {
		t.Fatalf("samplingParams = %+v", updated.SamplingParams)
	}
	// Per-level sampling params merge per level: the override's high entry
	// wins only its keys, the base's other high keys and the untouched base
	// levels survive, and the new low level is added.
	high := updated.SamplingParamsByThinkingLevel["high"]
	if string(high["temperature"]) != "0.5" || string(high["top_p"]) != "0.9" {
		t.Fatalf("high level = %+v", high)
	}
	if string(updated.SamplingParamsByThinkingLevel["low"]["top_k"]) != "20" {
		t.Fatalf("low level = %+v", updated.SamplingParamsByThinkingLevel["low"])
	}
	// Compat merges into the typed variant.
	if updated.Compat == nil || updated.Compat.AnthropicMessages == nil ||
		updated.Compat.AnthropicMessages.SupportsTemperature == nil || !*updated.Compat.AnthropicMessages.SupportsTemperature {
		t.Fatalf("compat = %+v", updated.Compat)
	}
	// The original model is untouched.
	if base.Name != "Builtin" || base.Cost.Input != 3 {
		t.Fatalf("base mutated: %+v", base)
	}
}

func TestMergeCompatNested(t *testing.T) {
	base := &ai.ModelCompat{OpenAICompletions: &ai.OpenAICompletionsCompat{
		SupportsStore: new(true),
		ChatTemplateKwargs: map[string]json.RawMessage{
			"a": json.RawMessage("1"), "b": json.RawMessage("2"),
		},
		OpenRouterRouting: &ai.OpenRouterRouting{Zdr: new(true)},
	}}
	override := &ModelsJSONCompat{
		SupportsStore:      new(false),
		ChatTemplateKwargs: map[string]ModelsJSONChatTemplateKwarg{"b": {Scalar: float64(20)}, "c": {Scalar: "x"}},
		OpenRouterRouting:  &ModelsJSONOpenRouterRouting{Zdr: new(false), Order: []string{"a"}},
	}
	merged, err := mergeCompatJSON(ai.APIOpenAICompletions, base, override)
	if err != nil {
		t.Fatal(err)
	}
	compat := merged.OpenAICompletions
	if compat == nil || compat.SupportsStore == nil || *compat.SupportsStore {
		t.Fatalf("compat = %+v", compat)
	}
	// Nested records merge key by key: base keys survive.
	if len(compat.ChatTemplateKwargs) != 3 || string(compat.ChatTemplateKwargs["a"]) != "1" {
		t.Fatalf("kwargs = %+v", compat.ChatTemplateKwargs)
	}
	routing := compat.OpenRouterRouting
	if routing == nil || routing.Zdr == nil || *routing.Zdr {
		t.Fatalf("routing = %+v", routing)
	}
	if len(routing.Order) != 1 || routing.Order[0] != "a" {
		t.Fatalf("routing = %+v", routing)
	}

	// A nil override returns the base pointer unchanged.
	if got, err := mergeCompatJSON(ai.APIOpenAICompletions, base, nil); err != nil || got != base {
		t.Fatalf("got = %+v err = %v", got, err)
	}
	// A nil base still decodes the override for the model's api.
	only, err := mergeCompatJSON(ai.APIAnthropicMessages, nil, &ModelsJSONCompat{
		ForceAdaptiveThinking: new(true),
	})
	if err != nil || only == nil || only.AnthropicMessages == nil || only.AnthropicMessages.ForceAdaptiveThinking == nil {
		t.Fatalf("only = %+v err = %v", only, err)
	}
}

func TestComposeModelOverridePreservesSamplingParamOrder(t *testing.T) {
	baseModel := &ai.Model{
		ID: "builtin", Name: "Builtin", API: ai.APIOpenAICompletions, Provider: "custom",
		BaseURL: "https://base.example.com/v1", Input: []string{"text"}, MaxTokens: 100,
		ContextWindow: 1000,
	}
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "custom", BaseURL: baseModel.BaseURL, Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "key"}},
		Models: []*ai.Model{baseModel},
	})
	config := loadConfig(t, `{"providers":{"custom":{"modelOverrides":{"builtin":{"samplingParams":{"top_k":5,"seed":1}}}}}}`)
	provider, err := ComposeModelProvider("custom", base, config)
	if err != nil {
		t.Fatal(err)
	}
	params, err := ai.BuildOpenAICompletionsParams(provider.GetModels()[0], ai.NormalizeContext(ai.Context{}), nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	got := string(encoded)
	if !strings.Contains(got, `"top_k"`) || !strings.Contains(got, `"seed"`) || strings.Index(got, `"top_k"`) > strings.Index(got, `"seed"`) {
		t.Fatalf("sampling parameter order = %s, want top_k before seed", got)
	}
}

func TestComposeCustomModelPreservesSamplingParamOrder(t *testing.T) {
	config := loadConfig(t, `{"providers":{"custom":{"baseUrl":"https://proxy.example.com","api":"openai-completions","apiKey":"key","models":[{"id":"ordered","samplingParams":{"top_k":5,"seed":1}}]}}}`)
	provider, err := ComposeModelProvider("custom", nil, config)
	if err != nil {
		t.Fatal(err)
	}
	model := provider.GetModels()[0]
	params, err := ai.BuildOpenAICompletionsParams(model, ai.NormalizeContext(ai.Context{}), nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	got := string(encoded)
	if !strings.Contains(got, `"top_k"`) || !strings.Contains(got, `"seed"`) || strings.Index(got, `"top_k"`) > strings.Index(got, `"seed"`) {
		t.Fatalf("sampling parameter order = %s, want top_k before seed", got)
	}
}

func TestComposeModelProvider(t *testing.T) {
	config := loadConfig(t, `{"providers":{"anthropic":{
		"name":"Anthropic Custom",
		"baseUrl":"https://proxy.example.com",
		"headers":{"X-Provider":"1"},
		"models":[{"id":"custom","name":"Custom","api":"anthropic-messages","reasoning":true}],
		"modelOverrides":{"builtin-model":{"name":"Overridden"}}
	}}}`)
	provider, err := ComposeModelProvider("anthropic", anthropicBaseProvider(), config)
	if err != nil {
		t.Fatal(err)
	}
	if provider.ID != "anthropic" || provider.Name != "Anthropic Custom" || provider.BaseURL != "https://proxy.example.com" {
		t.Fatalf("provider = %+v", provider)
	}
	models := provider.GetModels()
	if len(models) != 2 {
		t.Fatalf("models = %+v", models)
	}
	if models[0].ID != "builtin-model" || models[0].Name != "Overridden" {
		t.Fatalf("override not applied: %+v", models[0])
	}
	if models[1].ID != "custom" || !models[1].Reasoning || models[1].BaseURL != "https://proxy.example.com" {
		t.Fatalf("custom model = %+v", models[1])
	}
	// The composed provider streams through the base for known apis and
	// through the api registry otherwise.
	if provider.Auth.APIKey == nil || provider.Auth.APIKey.Name != "Anthropic API key" {
		t.Fatalf("auth = %+v", provider.Auth)
	}

	// A provider with no auth at all is rejected.
	config = loadConfig(t, `{"providers":{"custom":{"baseUrl":"https://x","apiKey":"k"}}}`)
	provider, err = ComposeModelProvider("custom", nil, config)
	if err != nil {
		t.Fatal(err)
	}
	if provider.Auth.APIKey == nil || provider.Name != "custom" {
		t.Fatalf("provider = %+v", provider)
	}
	// The configured key resolves through the auth method.
	result, err := provider.Auth.APIKey.Resolve(ai.AuthResolveInput{Ctx: ai.DefaultAuthContext{}})
	if err != nil || result == nil || result.Auth.APIKey != "k" || result.Source != "configured API key" {
		t.Fatalf("result = %+v err = %v", result, err)
	}

	// A provider with no base and no models.json entry still gets the default
	// interactive API-key method (upstream fabricates one when no OAuth arm
	// exists), so composition succeeds.
	bare, err := ComposeModelProvider("unknown", nil, loadConfig(t, `{"providers":{}}`))
	if err != nil || bare.Auth.APIKey == nil || bare.Auth.APIKey.Name != "API key" {
		t.Fatalf("provider = %+v err = %v", bare, err)
	}
	// Structural errors surface at composition time.
	if _, err := ComposeModelProvider("bad", nil, loadConfig(t, `{"providers":{"bad":{"models":[{"id":"m"}]}}}`)); err == nil ||
		err.Error() != `Provider bad, model m: no "api" specified. Set at provider or model level.` {
		t.Fatalf("err = %v", err)
	}
}

func TestComposeModelProviderAuthHeader(t *testing.T) {
	config := loadConfig(t, `{"providers":{"anthropic":{"baseUrl":"https://x","authHeader":true}}}`)
	provider, err := ComposeModelProvider("anthropic", anthropicBaseProvider(), config)
	if err != nil {
		t.Fatal(err)
	}
	result, err := provider.Auth.APIKey.Resolve(ai.AuthResolveInput{
		Ctx:        ai.DefaultAuthContext{},
		Credential: &ai.ApiKeyCredential{Key: "sk-1"},
	})
	if err != nil || result == nil {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if result.Auth.Headers["Authorization"] == nil || *result.Auth.Headers["Authorization"] != "Bearer sk-1" {
		t.Fatalf("headers = %+v", result.Auth.Headers)
	}

	// With no base auth and no configured key there is nothing to resolve, so
	// resolution returns nothing rather than an error (upstream only throws
	// once a result exists).
	bare, err := ComposeModelProvider("anthropic", ai.CreateProvider(ai.CreateProviderOptions{
		ID: "anthropic", Models: nil, Auth: ai.ProviderAuth{},
	}), config)
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	if result, err := bare.Auth.APIKey.Resolve(ai.AuthResolveInput{Ctx: ai.DefaultAuthContext{}}); err != nil || result != nil {
		t.Fatalf("result = %+v err = %v", result, err)
	}

	// An authHeader with a result that has no api key fails.
	keyless := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "anthropic", Models: nil,
		Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{
			Name: "Keyless",
			Resolve: func(input ai.AuthResolveInput) (*ai.AuthResult, error) {
				return &ai.AuthResult{Auth: ai.ModelAuth{}, Source: "none"}, nil
			},
		}},
	})
	provider, err = ComposeModelProvider("anthropic", keyless, config)
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	_, resolveErr := provider.Auth.APIKey.Resolve(ai.AuthResolveInput{Ctx: ai.DefaultAuthContext{}})
	if resolveErr == nil || resolveErr.Error() != "authHeader requires a resolved API key" {
		t.Fatalf("err = %v", resolveErr)
	}
	// The message is the user-facing text; the REWRITE in GetAPIKeyAndHeaders
	// depends on errors.Is, so rewording the text must not break it.
	if !errors.Is(resolveErr, errAuthHeaderNeedsKey) {
		t.Fatal("the auth-header failure must match the sentinel, not just its text")
	}
}

func TestConfiguredHeadersAndStatus(t *testing.T) {
	t.Setenv("CUSTOM_TOKEN", "resolved")
	config := &ModelsJSONProvider{
		APIKey:  "$CUSTOM_TOKEN",
		Headers: map[string]string{"X-Provider": "$CUSTOM_TOKEN"},
		Models: []ModelsJSONModel{{
			ID: "m", Headers: map[string]string{"X-Model": "static"},
		}},
		ModelOverrides: map[string]ModelsJSONModelOverride{
			"m": {Headers: map[string]string{"X-Override": "static"}},
		},
	}
	model := &ai.Model{ID: "m", Provider: "custom", Headers: map[string]string{"X-Base": "static"}}
	// Per-model headers are the model override plus the definition's headers;
	// provider-level headers are applied by the auth path instead.
	headers, err := ResolveConfiguredModelHeaders(model, config, nil)
	if err != nil {
		t.Fatal(err)
	}
	if headers["X-Model"] != "static" || headers["X-Override"] != "static" {
		t.Fatalf("headers = %+v", headers)
	}
	if _, ok := headers["X-Provider"]; ok {
		t.Fatalf("provider headers must not be in the model headers: %+v", headers)
	}

	requestConfig, err := ResolveCompatibilityRequestConfig(model, config)
	if err != nil {
		t.Fatal(err)
	}
	if derefString(requestConfig.Headers["X-Base"]) != "static" || derefString(requestConfig.Headers["X-Model"]) != "static" ||
		derefString(requestConfig.Headers["X-Provider"]) != "resolved" {
		t.Fatalf("headers = %+v", requestConfig.Headers)
	}

	status := ConfiguredRequestAuthStatus(config)
	if status == nil || !status.Configured || status.Source != "environment" || status.Label != "CUSTOM_TOKEN" {
		t.Fatalf("status = %+v", status)
	}
	if status := ConfiguredRequestAuthStatus(&ModelsJSONProvider{APIKey: "sk-literal"}); status == nil ||
		status.Source != "models_json_key" {
		t.Fatalf("status = %+v", status)
	}
	if status := ConfiguredRequestAuthStatus(&ModelsJSONProvider{APIKey: "!printf k"}); status == nil ||
		status.Source != "models_json_command" {
		t.Fatalf("status = %+v", status)
	}
	t.Setenv("CUSTOM_TOKEN", "")
	if err := os.Unsetenv("CUSTOM_TOKEN"); err != nil {
		t.Fatalf("unset CUSTOM_TOKEN: %v", err)
	}
	if status := ConfiguredRequestAuthStatus(config); status == nil || status.Configured {
		t.Fatalf("status = %+v", status)
	}
	if status := ConfiguredRequestAuthStatus(nil); status != nil {
		t.Fatalf("status = %+v", status)
	}
}

// pi v1.5.2 b4afdddf core/provider-composer.ts findModelDefaults only considers
// chat models: a provider whose models are all classifiers gives a custom model
// no defaults, so a definition without "api" is an error instead of silently
// borrowing the classifier's API.
func TestComposeModelProviderCustomModelDefaultsStayChatOnly(t *testing.T) {
	classifier := &ai.Model{ID: "decision", API: ai.APIOpenAIDecisions, Provider: "openai", Type: "classifier"}
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "openai", Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "OpenAI"}},
		Models: []*ai.Model{classifier},
	})
	config := &ModelsJSONProvider{Models: []ModelsJSONModel{{ID: "custom"}}}
	_, err := applyModelsJSON("openai", baseModels(base), config)
	if err == nil || err.Error() != `Provider openai, model custom: no "api" specified. Set at provider or model level.` {
		t.Fatalf("err = %v, want the missing-api error", err)
	}
}

// pi v1.11.0 dbbee5c8d core/provider-composer.ts rawModelHeaders uses
// findLast by type and id, so the last definition of a duplicated id supplies
// the headers (the last one also builds the model).
func TestResolveConfiguredModelHeadersUsesTheFirstDefinition(t *testing.T) {
	model := &ai.Model{ID: "shared", API: ai.APIOpenAICompletions, Provider: "custom"}
	config := &ModelsJSONProvider{Models: []ModelsJSONModel{
		{ID: "shared", Headers: map[string]string{"X-Trace": "first", "X-Extra": "first"}},
		{ID: "shared", Headers: map[string]string{"X-Trace": "second"}},
	}}
	headers, err := ResolveConfiguredModelHeaders(model, config, nil)
	if err != nil {
		t.Fatal(err)
	}
	if headers["X-Trace"] != "second" {
		t.Fatalf("X-Trace = %q, want the last definition's value", headers["X-Trace"])
	}
	if _, ok := headers["X-Extra"]; ok {
		t.Fatalf("headers = %v, want only the last definition's headers", headers)
	}
}

// D484: upstream compat.ts throws when no implementation is registered for a
// model's api; the port returns an error stream with the same message.
func TestComposeModelProviderMissingAPIProviderStreamsError(t *testing.T) {
	config := loadConfig(t, `{"providers":{"custom":{"baseUrl":"https://x","apiKey":"k","models":[{"id":"m","name":"M","api":"pi-virtual-nope"}]}}}`)
	provider, err := ComposeModelProvider("custom", nil, config)
	if err != nil {
		t.Fatal(err)
	}
	model := provider.GetModels()[0]
	stream := provider.Stream(model, ai.TranscriptContext{}, nil)
	message, err := stream.Result(t.Context())
	if err != nil || message == nil || message.StopReason != ai.StopError || message.ErrorMessage == nil {
		t.Fatalf("message = %+v, err = %v", message, err)
	}
	if *message.ErrorMessage != "No API provider registered for api: pi-virtual-nope" {
		t.Fatalf("error = %q", *message.ErrorMessage)
	}
}

// pi v1.5.2 (b4afdddf) packages/coding-agent/src/core/provider-matching.ts trims with
// String.prototype.trim, whose set differs from Go's strings.TrimSpace in two
// directions: JavaScript trims a leading BOM (U+FEFF) and does not trim U+0085
// (NEL). `FindMatchingProviders` used TrimSpace, so "/ login" with a BOM-prefixed
// provider failed to match and a NEL-prefixed one matched when it should not.
func TestFindMatchingProvidersTrimsLikeJavaScript(t *testing.T) {
	provider := &ai.Provider{ID: "openai", Name: "OpenAI"}
	providers := []*ai.Provider{provider}
	for _, tc := range []struct {
		ref  string
		want int
	}{
		{"openai", 1},
		{" openai ", 1},
		{"OPENAI", 1},
		{"\ufeffopenai", 1},
		{"\u0085openai", 0},
		{"", 0},
		{"   ", 0},
	} {
		if got := len(FindMatchingProviders(providers, tc.ref)); got != tc.want {
			t.Errorf("FindMatchingProviders(%q) = %d matches, want %d", tc.ref, got, tc.want)
		}
	}
}

// pi v1.7.0 (fb0fe823) packages/coding-agent/src/core/provider-matching.ts
// normalizes with `providerRef.trim().toLowerCase()`. JavaScript toLowerCase is
// the FULL case mapping, not Go's simple one: "ΑΣ" lowers to "ας" (final sigma,
// U+03C2) there and to "ασ" here, and "İstanbul" lowers to two code points
// ("i" + U+0307) there and to one ("i") here. `FindMatchingProviders` used
// strings.ToLower, so `pi auth login ας` and `/login i̇stanbul` found no provider
// while the reference opened the login for it. D518 already routes model
// matching through ai.JSLower for the same reason.
func TestFindMatchingProvidersLowersLikeJavaScript(t *testing.T) {
	greek := &ai.Provider{ID: "greek", Name: "ΑΣ"}
	turkish := &ai.Provider{ID: "turkish", Name: "İstanbul"}
	providers := []*ai.Provider{greek, turkish}
	for _, tc := range []struct {
		ref  string
		want string
	}{
		{"ΑΣ", "greek"},
		{"ας", "greek"}, // full mapping: final sigma in a word-final position
		{"ασ", ""},      // strings.ToLower's simple mapping, not the reference's
		{"İstanbul", "turkish"},
		{"i̇stanbul", "turkish"}, // "i" + U+0307, the full mapping of U+0130
		{"istanbul", ""},         // simple mapping only
		{" GREEK ", "greek"},     // the id still matches through the trim
	} {
		matches := FindMatchingProviders(providers, tc.ref)
		got := ""
		if len(matches) == 1 {
			got = matches[0].ID
		} else if len(matches) > 1 {
			t.Fatalf("FindMatchingProviders(%q) matched %d providers, want at most 1", tc.ref, len(matches))
		}
		if got != tc.want {
			t.Errorf("FindMatchingProviders(%q) matched %q, want %q", tc.ref, got, tc.want)
		}
	}
}

// D745: provider-composer.ts:190-198 builds the overridden cost as
// `{ input: override.cost.input ?? model.cost.input, ..., imageOutput:
// override.cost.imageOutput ?? model.cost.imageOutput, tiers: ... }`.
// ModelsJSONCostOverride had no imageOutput field, so a models.json
// `cost.imageOutput` override was silently dropped and an image model kept its
// base rate — the field is real (ai/models.go ImageOutput, priced per image
// token in usage-totals.ts:43-44).
func TestApplyModelOverrideKeepsImageOutputCost(t *testing.T) {
	base := &ai.Model{
		ID:   "img",
		API:  ai.APIAnthropicMessages,
		Cost: ai.ModelCost{Input: 1, Output: 2, ImageOutput: new(float64(40))},
	}
	updated, err := applyModelOverride(base, ModelsJSONModelOverride{
		Cost: &ModelsJSONCostOverride{Output: new(float64(3)), ImageOutput: new(float64(55))},
	})
	if err != nil {
		t.Fatal(err)
	}
	// A stated rate replaces the base one; an unstated sibling keeps it.
	if updated.Cost.ImageOutput == nil || *updated.Cost.ImageOutput != 55 {
		t.Fatalf("imageOutput = %v, want 55", updated.Cost.ImageOutput)
	}
	if updated.Cost.Output != 3 || updated.Cost.Input != 1 {
		t.Fatalf("cost = %+v, want output 3 and input 1", updated.Cost)
	}
	// Omitting the override keeps the base image rate.
	kept, err := applyModelOverride(base, ModelsJSONModelOverride{
		Cost: &ModelsJSONCostOverride{Input: new(float64(9))},
	})
	if err != nil {
		t.Fatal(err)
	}
	if kept.Cost.ImageOutput == nil || *kept.Cost.ImageOutput != 40 {
		t.Fatalf("imageOutput = %v, want the base 40", kept.Cost.ImageOutput)
	}
	// The base model must not be mutated.
	if base.Cost.ImageOutput == nil || *base.Cost.ImageOutput != 40 {
		t.Fatal("the base model was mutated")
	}
}

// D745 continues: ModelsJSONCostRates backs a model *definition* in models.json,
// and provider-composer.ts:244 passes `definition.cost` straight through as the
// model's cost. Without imageOutput in the rates struct, an image model declared
// in models.json with `cost.imageOutput` also lost the rate.
func TestModelFromJSONKeepsImageOutputCost(t *testing.T) {
	provider := ModelsJSONProvider{BaseURL: "https://p.example.com"}
	definition := ModelsJSONModel{
		ID:    "img",
		API:   "anthropic-messages",
		Cost:  &ModelsJSONCost{Input: 1, Output: 2, ImageOutput: new(float64(40))},
		Input: []string{"text"},
	}
	model, err := modelFromJSON("p", definition, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	if model.Cost.ImageOutput == nil || *model.Cost.ImageOutput != 40 {
		t.Fatalf("imageOutput = %v, want 40", model.Cost.ImageOutput)
	}
	// An absent rate stays nil rather than becoming a zero price.
	noImage := ModelsJSONModel{
		ID:    "txt",
		API:   "anthropic-messages",
		Cost:  &ModelsJSONCost{Input: 1, Output: 2},
		Input: []string{"text"},
	}
	plain, err := modelFromJSON("p", noImage, provider, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain.Cost.ImageOutput != nil {
		t.Fatalf("imageOutput = %v, want nil", plain.Cost.ImageOutput)
	}
}

// D545 in the composed api-key login: the reference's default login returns
// `{ type: "api_key", key: await interaction.prompt(...) }`, so an empty entry
// still persists `"key": ""` (models.ts composeApiKeyAuth).
//
// Reference: pi v1.10.0 (23b38e60d) models.ts.
func TestComposedAPIKeyLoginKeepsAnEmptyKeyMember(t *testing.T) {
	auth := composeAPIKeyAuth("p", nil, nil)
	if auth == nil || auth.Login == nil {
		t.Fatal("the composed api-key auth has no login")
	}
	credential, err := auth.Login(&ai.AuthInteraction{
		Ctx:    ctxpkg.Background(),
		Prompt: func(ai.AuthPrompt) (string, error) { return "", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := ai.MarshalJSON(&ai.Credential{Type: ai.CredentialAPIKey, APIKey: credential})
	if err != nil {
		t.Fatal(err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatal(err)
	}
	key, ok := members["key"]
	if !ok {
		t.Fatalf("stored credential dropped the key member: %s", encoded)
	}
	if string(key) != `""` {
		t.Fatalf("key = %s, want an empty string", key)
	}
}

// provider-composer.ts tests `!config.headers` and `!config.compat`, and an empty
// object is truthy in JavaScript, so a provider that sets either to {} counts as
// specified instead of being rejected as empty (pi v1.10.0 23b38e60d
// core/provider-composer.ts applyModelsJson).
func TestApplyModelsJSONAcceptsEmptyHeadersAndCompat(t *testing.T) {
	base := []*ai.Model{{ID: "m", API: ai.APIOpenAICompletions, Provider: "p", BaseURL: "https://base"}}
	for name, config := range map[string]*ModelsJSONProvider{
		"headers": {Headers: map[string]string{}},
		"compat":  {Compat: &ModelsJSONCompat{}},
	} {
		models, err := applyModelsJSON("p", base, config)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(models) != 1 || models[0].ID != "m" || models[0].BaseURL != "https://base" {
			t.Fatalf("%s: models = %+v", name, models)
		}
	}
}

// pi v1.10.0 23b38e60d core/provider-composer.ts sets the composed provider's
// refreshModelsAuth to base?.refreshModelsAuth when no extension hooks exist,
// so a pi.dev catalog wrapper keeps its "configured" auth mode after models.json
// layers are composed over it. The composed provider dropped the field and fell
// back to resolving a credential for network refreshes.
func TestComposeModelProviderPreservesBaseRefreshModelsAuth(t *testing.T) {
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID:                "openai",
		Auth:              ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "OpenAI"}},
		RefreshModelsAuth: "configured",
	})
	composed, err := ComposeModelProvider("openai", base, &ModelConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if composed.RefreshModelsAuth != "configured" {
		t.Fatalf("composed RefreshModelsAuth = %q, want %q", composed.RefreshModelsAuth, "configured")
	}
}

// pi v1.11.0 dbbee5c8d core/provider-composer.ts and pi-ai classifer/image
// registries: a models.json provider can declare chat, classifier and image
// models with the same id, and the composed provider dispatches the non-chat
// models through the built-in registries.
func TestComposeModelProviderDeclaresTypedModelsAndDispatchesRegistries(t *testing.T) {
	var classifierRequests, imageRequests int
	var classifierPath, imagePath, classifierAuth string
	var classifierHasOptIn bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/systemone":
			classifierRequests++
			classifierPath = request.URL.Path
			classifierAuth = request.Header.Get("Authorization")
			classifierHasOptIn = request.Header.Get("TypeSafe-Danger-Zone-Images") != ""
			_, _ = io.WriteString(writer, `{"answers":{"approved":{"type":"noul","noul":0.8}}}`)
		case "/images":
			imageRequests++
			imagePath = request.URL.Path
			_, _ = io.WriteString(writer, `{"data":[{"b64_json":"aGk=","media_type":"image/png"}]}`)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	config := loadConfig(t, `{"providers":{"home":{
		"baseUrl":"`+server.URL+`",
		"api":"openai-completions",
		"apiKey":"home-key",
		"models":[
			{"id":"gemma4"},
			{"type":"classifier","id":"gemma4","api":"typesafe-system-one","contextWindow":32768},
			{"type":"image","id":"flux","api":"openrouter-images"}
		]
	}}}`)
	provider, err := ComposeModelProvider("home", nil, config)
	if err != nil {
		t.Fatal(err)
	}
	if got := provider.GetModels(); len(got) != 1 || got[0].ID != "gemma4" || ai.GetModelType(got[0]) != "chat" || got[0].API != ai.APIOpenAICompletions {
		t.Fatalf("chat models = %+v", got)
	}
	classifier := findTypedModel(provider, "classifier", "gemma4")
	if classifier == nil || classifier.Type != "classifier" || classifier.API != ai.APITypeSafeSystemOne || classifier.ContextWindow != 32768 {
		t.Fatalf("classifier = %+v", classifier)
	}
	image := findTypedModel(provider, "image", "flux")
	if image == nil || image.Type != "image" || image.API != ai.KnownImagesApiOpenRouter ||
		!slices.Equal(image.Output, []string{"image"}) {
		t.Fatalf("image = %+v", image)
	}
	if len(provider.GetAllModels()) != 3 {
		t.Fatalf("all models = %+v", provider.GetAllModels())
	}

	context := ai.ClassifierContext{
		State: json.RawMessage(`{"text":"Looks good"}`),
		Questions: []ai.ClassifierQuestion{{
			Name: "approved", Type: "bool", Instructions: "Does this express approval?",
			BoolCriteria: ai.ClassifierBoolCriteria{True: "Approval", False: "No approval"},
		}},
	}
	result := provider.Classify(classifier, context, &ai.ClassifierOptions{StreamOptions: ai.StreamOptions{APIKey: "home-key"}})
	if result.StopReason != ai.ClassifierStopStop || result.ErrorMessage != nil {
		t.Fatalf("classify result = %+v", result)
	}
	probability := result.Answers["approved"].Probability
	if result.Answers["approved"].Type != "bool" || probability == nil || *probability != 0.8 {
		t.Fatalf("classify answers = %+v", result.Answers)
	}
	if classifierRequests != 1 || classifierPath != "/systemone" || classifierAuth != "Bearer home-key" || classifierHasOptIn {
		t.Fatalf("classifier request = count %d path %q auth %q opt-in %v", classifierRequests, classifierPath, classifierAuth, classifierHasOptIn)
	}

	imageResult := provider.GenerateImages(image, ai.ImagesContext{Input: []ai.ImagesInputContent{ai.TextContent{Text: "a red circle"}}}, &ai.ImagesOptions{StreamOptions: ai.StreamOptions{APIKey: "home-key"}})
	if imageResult.StopReason != ai.ImagesStopStop || imageResult.ErrorMessage != nil || len(imageResult.Output) != 1 {
		t.Fatalf("image result = %+v", imageResult)
	}
	if imageOutput, ok := imageResult.Output[0].(ai.ImageContent); !ok || imageOutput.Data != "aGk=" || imageOutput.MimeType != "image/png" {
		t.Fatalf("image output = %#v", imageResult.Output)
	}
	if imageRequests != 1 || imagePath != "/images" {
		t.Fatalf("image request = count %d path %q", imageRequests, imagePath)
	}
}

// pi v1.11.0 dbbee5c8d core/provider-composer.ts modelFromJson: non-chat
// entries need their own api (the provider api is chat-only), reject a
// built-in API of another type, and replacement by type/id keeps api/baseUrl.
func TestApplyModelsJSONTypedModelErrorsAndReplacement(t *testing.T) {
	cases := []struct {
		name   string
		config *ModelsJSONProvider
		want   string
	}{
		{
			name: "missing type on classifier api",
			config: &ModelsJSONProvider{BaseURL: "https://x.test", Models: []ModelsJSONModel{
				{ID: "my-jev", API: ai.APITypeSafeSystemOne},
			}},
			want: `Provider home, model my-jev: "typesafe-system-one" is a classifier API. Set "type": "classifier".`,
		},
		{
			name: "image on classifier api",
			config: &ModelsJSONProvider{BaseURL: "https://x.test", Models: []ModelsJSONModel{
				{Type: "image", ID: "flux", API: ai.APITypeSafeSystemOne},
			}},
			want: `Provider home, model flux: "typesafe-system-one" is a classifier API. Set "type": "classifier".`,
		},
		{
			name: "classifier on chat api",
			config: &ModelsJSONProvider{BaseURL: "https://x.test", Models: []ModelsJSONModel{
				{Type: "classifier", ID: "chatty", API: ai.APIOpenAICompletions, ContextWindow: new(float64(1000))},
			}},
			want: `Provider home, model chatty: "openai-completions" is a chat API. Remove "type" or set it to "chat".`,
		},
		{
			name: "new classifier without api",
			config: &ModelsJSONProvider{BaseURL: "https://x.test", Models: []ModelsJSONModel{
				{Type: "classifier", ID: "jev-next", ContextWindow: new(float64(1000))},
			}},
			want: `Provider home, model jev-next: no "api" specified. Set it on the classifier model.`,
		},
		{
			name: "new image without base url",
			config: &ModelsJSONProvider{Models: []ModelsJSONModel{
				{Type: "image", ID: "flux", API: ai.KnownImagesApiOpenRouter},
			}},
			want: `Provider home, model flux: no "baseUrl" specified. Set it on the model or the provider.`,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, err := applyModelsJSON("home", nil, test.config)
			if err == nil || err.Error() != test.want {
				t.Fatalf("err = %v, want %q", err, test.want)
			}
		})
	}

	builtIn := ai.GetBuiltinClassifierModel("typesafe", "jev-latest")
	if builtIn == nil {
		t.Fatal("typesafe jev-latest is missing from the catalog")
	}
	models, err := applyModelsJSON("typesafe", []*ai.Model{builtIn}, &ModelsJSONProvider{
		Models: []ModelsJSONModel{{Type: "classifier", ID: "jev-latest", Name: "Jev (local)", ContextWindow: new(float64(1000))}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ID != "jev-latest" || models[0].Name != "Jev (local)" ||
		models[0].API != builtIn.API || models[0].BaseURL != builtIn.BaseURL || models[0].ContextWindow != 1000 {
		t.Fatalf("replaced classifier = %+v", models)
	}

	// A classifier model gets only the System One fields of provider compat.
	classifier := &ai.Model{ID: "jev", API: ai.APITypeSafeSystemOne, Provider: "home", Type: "classifier", BaseURL: "https://x.test"}
	models, err = applyModelsJSON("home", []*ai.Model{classifier}, &ModelsJSONProvider{
		Compat: &ModelsJSONCompat{
			SupportsStore: new(false),
			ImageInput:    new("state-image-urls"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].Compat == nil || models[0].Compat.SystemOne == nil ||
		models[0].Compat.SystemOne.ImageInput == nil || *models[0].Compat.SystemOne.ImageInput != "state-image-urls" {
		t.Fatalf("classifier compat = %+v", models[0].Compat)
	}
	encoded, err := ai.MarshalJSON(models[0].Compat)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "supportsStore") {
		t.Fatalf("classifier compat = %s, want no chat compat fields", encoded)
	}
}

// pi v1.11.0 dbbee5c8d core/provider-composer.ts applyModelOverrides: the
// override map of each type applies independently to a shared id, and override
// headers apply after the model definition headers.
func TestComposeModelProviderAppliesTypedOverridesAndHeaderPrecedence(t *testing.T) {
	chat := &ai.Model{ID: "shared", Name: "Chat", API: ai.APIOpenAICompletions, Provider: "p", Type: "chat", BaseURL: "https://p.test"}
	image := &ai.Model{ID: "shared", Name: "Image", API: ai.KnownImagesApiOpenRouter, Provider: "p", Type: "image", BaseURL: "https://p.test", Input: []string{"text"}, Output: []string{"image"}}
	classifier := &ai.Model{ID: "shared", Name: "Classifier", API: ai.APITypeSafeSystemOne, Provider: "p", Type: "classifier", BaseURL: "https://p.test", Input: []string{"text"}}
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "p", Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "p"}},
		Models:      []*ai.Model{chat, image, classifier},
		Classifiers: map[string]ai.ProviderClassifier{ai.APITypeSafeSystemOne: providerComposerTestClassifier{}},
		Images:      map[string]ai.ProviderImages{ai.KnownImagesApiOpenRouter: registryTestImages{}},
		Single:      funcStreams{},
	})
	contextWindow := 2000
	config := loadConfig(t, `{"providers":{"p":{
		"models":[{"id":"shared","name":"Definition","headers":{"X-Route":"definition"}}],
		"modelOverrides":{"shared":{"name":"Renamed chat","headers":{"X-Route":"override"}}},
		"imageModelOverrides":{"shared":{"name":"Renamed image","output":["text","image"],"headers":{"X-Route":"image-override"}}},
		"classifierModelOverrides":{"shared":{"name":"Renamed classifier","contextWindow":2000,"inputLimits":{"images":{"maxPerRequest":2}},"headers":{"X-Route":"classifier-override"}}}
	}}}`)
	provider, err := ComposeModelProvider("p", base, config)
	if err != nil {
		t.Fatal(err)
	}
	gotChat := findTypedModel(provider, "chat", "shared")
	gotImage := findTypedModel(provider, "image", "shared")
	gotClassifier := findTypedModel(provider, "classifier", "shared")
	if gotChat == nil || gotChat.Name != "Renamed chat" || gotImage == nil || gotImage.Name != "Renamed image" ||
		!slices.Equal(gotImage.Output, []string{"text", "image"}) || gotClassifier == nil || gotClassifier.Name != "Renamed classifier" ||
		gotClassifier.ContextWindow != int64(contextWindow) || gotClassifier.InputLimits == nil || gotClassifier.InputLimits.Images == nil ||
		gotClassifier.InputLimits.Images.MaxPerRequest != 2 {
		t.Fatalf("overridden models = chat %+v image %+v classifier %+v", gotChat, gotImage, gotClassifier)
	}
	providerConfig := config.GetProvider("p")
	for _, entry := range []struct {
		kind string
		want string
	}{
		{"chat", "override"},
		{"image", "image-override"},
		{"classifier", "classifier-override"},
	} {
		var model *ai.Model
		switch entry.kind {
		case "chat":
			model = gotChat
		case "image":
			model = gotImage
		default:
			model = gotClassifier
		}
		headers, err := ResolveConfiguredModelHeaders(model, providerConfig, nil)
		if err != nil || headers["X-Route"] != entry.want {
			t.Fatalf("%s headers = %v, err = %v, want X-Route %q", entry.kind, headers, err, entry.want)
		}
	}
}

func findTypedModel(provider *ai.Provider, modelType, id string) *ai.Model {
	for _, model := range provider.GetModelsOfType(modelType) {
		if model.ID == id {
			return model
		}
	}
	return nil
}

type registryTestImages struct{}

func (registryTestImages) GenerateImages(model *ai.ImagesModel, _ ai.ImagesContext, _ *ai.ImagesOptions) *ai.AssistantImages {
	return &ai.AssistantImages{API: model.API, Provider: model.Provider, Model: model.ID, StopReason: ai.ImagesStopStop}
}

// pi v1.11.0 dbbee5c8d provider-composer.ts baseImplements: a base provider
// that declares a chat api serves a models.json custom model on that api even
// before its model list contains one.
func TestComposeModelProviderBaseAPIsRouteBeforeModelDiscovery(t *testing.T) {
	called := 0
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "native", Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "key"}},
		ByAPI: map[string]ai.ProviderStreams{
			ai.APIOpenAICompletions: funcStreams{
				stream: func(model *ai.Model, _ ai.TranscriptContext, _ *ai.StreamOptions) *ai.AssistantMessageEventStream {
					called++
					stream := ai.NewAssistantMessageEventStream()
					message := &ai.AssistantMessage{API: model.API, Provider: model.Provider, Model: model.ID, StopReason: ai.StopStop}
					stream.End(&message)
					return stream
				},
				streamSimple: func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
					return ai.NewAssistantMessageEventStream()
				},
			},
		},
	})
	if !slices.Equal(base.ChatApis, []string{ai.APIOpenAICompletions}) {
		t.Fatalf("base ChatApis = %v", base.ChatApis)
	}
	config := loadConfig(t, `{"providers":{"native":{"baseUrl":"http://127.0.0.1:9/v1","models":[{"id":"local","api":"openai-completions"}]}}}`)
	provider, err := ComposeModelProvider("native", base, config)
	if err != nil {
		t.Fatal(err)
	}
	stream := provider.Stream(findTypedModel(provider, "chat", "local"), ai.TranscriptContext{}, nil)
	if message, err := stream.Result(t.Context()); err != nil || message == nil || message.StopReason != ai.StopStop || called != 1 {
		t.Fatalf("stream = %+v err = %v called = %d", message, err, called)
	}
}

// pi v1.11.0 dbbee5c8d provider-composer.ts: a chat-only provider gets neither
// image generation nor classification, and an unknown classifier api reports
// the missing implementation instead of dispatching to the base provider.
func TestComposeModelProviderNonChatSupportAndUnknownAPIs(t *testing.T) {
	anthropic, err := ComposeModelProvider("anthropic", anthropicBaseProvider(), loadConfig(t, `{"providers":{"anthropic":{"headers":{"X-Title":"pi"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if anthropic.SupportsImageGeneration() || anthropic.SupportsClassification() {
		t.Fatalf("chat-only provider supports non-chat operations: images=%v classify=%v",
			anthropic.SupportsImageGeneration(), anthropic.SupportsClassification())
	}
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "typesafe", Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "key"}},
		Models:      []*ai.Model{{ID: "jev", API: ai.APITypeSafeSystemOne, Provider: "typesafe", Type: "classifier", BaseURL: "https://typesafe.test"}},
		Classifiers: map[string]ai.ProviderClassifier{ai.APITypeSafeSystemOne: providerComposerTestClassifier{}},
	})
	provider, err := ComposeModelProvider("typesafe", base, loadConfig(t, `{"providers":{"typesafe":{"models":[
		{"type":"classifier","id":"typo","api":"openai-decision","baseUrl":"https://x.test","contextWindow":1000}
	]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	result := provider.Classify(findTypedModel(provider, "classifier", "typo"), ai.ClassifierContext{}, &ai.ClassifierOptions{StreamOptions: ai.StreamOptions{APIKey: "secret"}})
	if result.ErrorMessage == nil || !strings.Contains(*result.ErrorMessage, `has no classifier implementation for "openai-decision"`) {
		t.Fatalf("unknown classifier result = %+v", result)
	}
}
