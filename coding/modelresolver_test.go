package coding

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

// Tests ported from packages/coding-agent/test/model-resolver.test.ts.

func testModel(id, name string, provider ai.ProviderId, reasoning bool) *ai.Model {
	return &ai.Model{
		ID:            id,
		Name:          name,
		API:           "anthropic-messages",
		Provider:      provider,
		BaseURL:       "https://example.invalid",
		Reasoning:     reasoning,
		Input:         []string{"text", "image"},
		ContextWindow: 128000,
		MaxTokens:     8192,
	}
}

func mockModels() []*ai.Model {
	return []*ai.Model{
		testModel("claude-sonnet-4-5", "Claude Sonnet 4.5", "anthropic", true),
		testModel("gpt-4o", "GPT-4o", "openai", false),
	}
}

func mockOpenRouterModels() []*ai.Model {
	return []*ai.Model{
		testModel("qwen/qwen3-coder:exacto", "Qwen3 Coder Exacto", "openrouter", true),
		testModel("openai/gpt-4o:extended", "GPT-4o Extended", "openrouter", false),
	}
}

func allMockModels() []*ai.Model {
	return append(mockModels(), mockOpenRouterModels()...)
}

// fakeRuntime is the per-test model runtime (upstream builds partial registry
// objects per test).
type fakeRuntime struct {
	models              []*ai.Model
	available           []*ai.Model
	configuredProviders map[string]bool
	providers           map[string]*ai.Provider
	getModelFn          func(provider, modelID string) *ai.Model
	refreshCalls        []string
	refreshContexts     []context.Context
	refreshFn           func(ctx context.Context, options *ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error)
}

func (r *fakeRuntime) GetProvider(providerID string) *ai.Provider {
	if r.providers == nil {
		return nil
	}
	return r.providers[providerID]
}

func (r *fakeRuntime) GetProviders() []*ai.Provider {
	ids := make([]string, 0, len(r.providers))
	for id := range r.providers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	providers := make([]*ai.Provider, 0, len(ids))
	for _, id := range ids {
		providers = append(providers, r.providers[id])
	}
	return providers
}

func (r *fakeRuntime) Refresh(ctx context.Context, options *ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error) {
	if options != nil {
		r.refreshCalls = append(r.refreshCalls, options.Providers...)
	}
	r.refreshContexts = append(r.refreshContexts, ctx)
	if r.refreshFn != nil {
		return r.refreshFn(ctx, options)
	}
	return ai.ModelsRefreshResult{Errors: map[string]error{}}, nil
}

// unsetEnvForTest removes name for the duration of the test and restores its
// previous state afterwards.
func unsetEnvForTest(t *testing.T, name string) {
	t.Helper()
	previous, wasSet := os.LookupEnv(name)
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if wasSet {
			if err := os.Setenv(name, previous); err != nil {
				t.Errorf("restore %s: %v", name, err)
			}
		} else if err := os.Unsetenv(name); err != nil {
			t.Errorf("unset %s: %v", name, err)
		}
	})
}

func (r *fakeRuntime) GetModels(providerID string) []*ai.Model {
	if providerID == "" {
		return r.models
	}
	var out []*ai.Model
	for _, model := range r.models {
		if model.Provider == providerID {
			out = append(out, model)
		}
	}
	return out
}

func (r *fakeRuntime) GetModel(providerID, modelID string) *ai.Model {
	if r.getModelFn != nil {
		return r.getModelFn(providerID, modelID)
	}
	for _, model := range r.models {
		if model.Provider == providerID && model.ID == modelID {
			return model
		}
	}
	return nil
}

func (r *fakeRuntime) GetAvailable(ctx context.Context, providerID string) ([]*ai.Model, error) {
	if r.available != nil {
		return r.available, nil
	}
	return r.models, nil
}

func (r *fakeRuntime) GetAvailableSnapshot() []*ai.Model {
	if r.available != nil {
		return r.available
	}
	return r.models
}

func (r *fakeRuntime) HasConfiguredAuth(providerID string) bool {
	return r.configuredProviders[providerID]
}

func TestResolveModelReference(t *testing.T) {
	models := allMockModels()
	resolve := func(text string) ModelReferenceResult {
		return ResolveModelReference(ModelReferenceRequest{Text: text, ThinkingSuffix: thinkingSuffixLenient, Fuzzy: true}, models, func(string) bool { return true })
	}

	// Exact match.
	result := resolve("claude-sonnet-4-5")
	if result.Status != "resolved" || result.Model.ID != "claude-sonnet-4-5" || result.HasThinking || result.Warning != "" {
		t.Fatalf("exact match = %+v", result)
	}
	// Partial match.
	result = resolve("sonnet")
	if result.Status != "resolved" || result.Model.ID != "claude-sonnet-4-5" {
		t.Fatalf("partial match = %+v", result)
	}
	// No match.
	if result = resolve("nonexistent"); result.Status != "not-found" {
		t.Fatalf("no match = %+v", result)
	}

	// Valid thinking levels.
	for _, level := range []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"} {
		result = resolve("sonnet:" + level)
		if result.Status != "resolved" || result.Model.ID != "claude-sonnet-4-5" ||
			!result.HasThinking || string(result.ThinkingLevel) != level || result.Warning != "" {
			t.Fatalf("sonnet:%s = %+v", level, result)
		}
	}

	// Invalid thinking levels warn and keep the model.
	result = resolve("sonnet:random")
	if result.Status != "resolved" || result.Model.ID != "claude-sonnet-4-5" || result.HasThinking {
		t.Fatalf("sonnet:random = %+v", result)
	}
	if want := `Invalid thinking level "random" in pattern "sonnet:random". Using default instead.`; result.Warning != want {
		t.Fatalf("warning = %q, want %q", result.Warning, want)
	}

	// Colons inside model ids.
	result = resolve("qwen/qwen3-coder:exacto")
	if result.Status != "resolved" || result.Model.ID != "qwen/qwen3-coder:exacto" || result.HasThinking || result.Warning != "" {
		t.Fatalf("qwen exacto = %+v", result)
	}
	result = resolve("openrouter/qwen/qwen3-coder:exacto")
	if result.Status != "resolved" || result.Model.ID != "qwen/qwen3-coder:exacto" || result.Model.Provider != "openrouter" {
		t.Fatalf("provider-prefixed exacto = %+v", result)
	}
	result = resolve("qwen/qwen3-coder:exacto:high")
	if result.Status != "resolved" || result.Model.ID != "qwen/qwen3-coder:exacto" || result.ThinkingLevel != ai.ThinkHigh {
		t.Fatalf("exacto:high = %+v", result)
	}
	result = resolve("openrouter/qwen/qwen3-coder:exacto:high")
	if result.Status != "resolved" || result.Model.Provider != "openrouter" || result.ThinkingLevel != ai.ThinkHigh {
		t.Fatalf("provider exacto:high = %+v", result)
	}
	result = resolve("openai/gpt-4o:extended")
	if result.Status != "resolved" || result.Model.ID != "openai/gpt-4o:extended" || result.HasThinking || result.Warning != "" {
		t.Fatalf("extended = %+v", result)
	}

	// Invalid suffixes after colons in model ids.
	result = resolve("qwen/qwen3-coder:exacto:random")
	if want := `Invalid thinking level "random" in pattern "qwen/qwen3-coder:exacto:random". Using default instead.`; result.Status != "resolved" || result.Model.ID != "qwen/qwen3-coder:exacto" || result.HasThinking ||
		result.Warning != want {
		t.Fatalf("exacto:random = %+v, want warning %q", result, want)
	}

	// An empty suffix is an invalid thinking level.
	result = resolve("sonnet:")
	if want := `Invalid thinking level "" in pattern "sonnet:". Using default instead.`; result.Status != "resolved" || result.Model.ID != "claude-sonnet-4-5" || result.Warning != want {
		t.Fatalf("sonnet: = %+v, want warning %q", result, want)
	}

	// strict mode (CLI --model) rejects an invalid suffix instead of stripping it.
	strict := ResolveModelReference(ModelReferenceRequest{Text: "gpt-4o:invalid", ThinkingSuffix: thinkingSuffixStrict, Fuzzy: true}, models, func(string) bool { return true })
	if strict.Status != "not-found" || strict.Warning != "" {
		t.Fatalf("strict invalid suffix = %+v", strict)
	}

	// "none" keeps a colon suffix part of the id.
	none := ResolveModelReference(ModelReferenceRequest{Text: "qwen/qwen3-coder:exacto", ThinkingSuffix: thinkingSuffixNone, Fuzzy: false}, models, func(string) bool { return true })
	if none.Status != "resolved" || none.HasThinking || none.Model.ID != "qwen/qwen3-coder:exacto" {
		t.Fatalf("none = %+v", none)
	}
}

func TestResolveModelScopeDiagnostics(t *testing.T) {
	result := ResolveModelScopeFromModels([]string{"sonnet:high", "gpt-4o:invalid", "missing"}, allMockModels())
	if len(result.ScopedModels) != 2 ||
		result.ScopedModels[0].Model.ID != "claude-sonnet-4-5" ||
		result.ScopedModels[1].Model.ID != "gpt-4o" {
		t.Fatalf("scoped = %+v", result.ScopedModels)
	}
	if !result.ScopedModels[0].HasThinking || result.ScopedModels[0].ThinkingLevel != ai.ThinkHigh {
		t.Fatalf("first scope = %+v", result.ScopedModels[0])
	}
	if result.ScopedModels[1].HasThinking {
		t.Fatalf("second scope = %+v", result.ScopedModels[1])
	}
	if len(result.Diagnostics) != 2 {
		t.Fatalf("diagnostics = %+v", result.Diagnostics)
	}
	wantFirst := `Invalid thinking level "invalid" in pattern "gpt-4o:invalid". Using default instead.`
	if result.Diagnostics[0].Code != "invalid-thinking-level" || result.Diagnostics[0].Message != wantFirst ||
		result.Diagnostics[0].Pattern != "gpt-4o:invalid" || result.Diagnostics[0].Type != "warning" {
		t.Fatalf("diagnostic 0 = %+v", result.Diagnostics[0])
	}
	if result.Diagnostics[1].Code != "no-match" || result.Diagnostics[1].Message != `No models match pattern "missing"` {
		t.Fatalf("diagnostic 1 = %+v", result.Diagnostics[1])
	}

	// A glob pattern with no match reports no-match.
	globResult := ResolveModelScopeFromModels([]string{"nothing*"}, allMockModels())
	if len(globResult.ScopedModels) != 0 || len(globResult.Diagnostics) != 1 ||
		globResult.Diagnostics[0].Code != "no-match" || globResult.Diagnostics[0].Type != "warning" ||
		globResult.Diagnostics[0].Pattern != "nothing*" || globResult.Diagnostics[0].Message != `No models match pattern "nothing*"` {
		t.Fatalf("glob result = %+v", globResult)
	}

	// Glob patterns match provider/model and bare ids (nocase), with an
	// optional thinking suffix; duplicates collapse.
	globResult = ResolveModelScopeFromModels([]string{"anthropic/*:high", "anthropic/claude-sonnet-4-5", "sonnet"}, allMockModels())
	if len(globResult.ScopedModels) != 1 || globResult.ScopedModels[0].Model.ID != "claude-sonnet-4-5" {
		t.Fatalf("glob scoped = %+v", globResult.ScopedModels)
	}
	if globResult.ScopedModels[0].ThinkingLevel != ai.ThinkHigh {
		t.Fatalf("glob thinking = %+v", globResult.ScopedModels[0])
	}
	// The bare-id form matches without requiring a provider prefix.
	globResult = ResolveModelScopeFromModels([]string{"*sonnet*"}, allMockModels())
	if len(globResult.ScopedModels) != 1 || globResult.ScopedModels[0].Model.ID != "claude-sonnet-4-5" {
		t.Fatalf("bare glob = %+v", globResult.ScopedModels)
	}

	// A bracketed model id resolves as an exact reference before glob matching.
	bracketed := testModel("bracketed-model[1m]", "Bracketed Model", "custom", true)
	withBracketed := append(allMockModels(), bracketed)
	globResult = ResolveModelScopeFromModels([]string{"custom/bracketed-model[1m]"}, withBracketed)
	if len(globResult.ScopedModels) != 1 || globResult.ScopedModels[0].Model.ID != "bracketed-model[1m]" ||
		len(globResult.Diagnostics) != 0 {
		t.Fatalf("bracketed = %+v", globResult)
	}
	globResult = ResolveModelScopeFromModels([]string{"custom/bracketed-model[1m]:high"}, withBracketed)
	if len(globResult.ScopedModels) != 1 || globResult.ScopedModels[0].ThinkingLevel != ai.ThinkHigh ||
		len(globResult.Diagnostics) != 0 {
		t.Fatalf("bracketed thinking = %+v", globResult)
	}
}

func TestResolveCliModelCases(t *testing.T) {
	runtime := &fakeRuntime{models: allMockModels()}

	// --model provider/id without --provider.
	result := ResolveCliModel(ResolveCliModelOptions{CLIModel: "openai/gpt-4o", ModelRuntime: runtime})
	if result.Error != "" || result.Model == nil || result.Model.Provider != "openai" || result.Model.ID != "gpt-4o" {
		t.Fatalf("provider/id = %+v", result)
	}
	// Fuzzy patterns within an explicit provider.
	result = ResolveCliModel(ResolveCliModelOptions{CLIProvider: "openai", CLIModel: "4o", ModelRuntime: runtime})
	if result.Error != "" || result.Model == nil || result.Model.ID != "gpt-4o" {
		t.Fatalf("fuzzy = %+v", result)
	}
	// pattern:thinking.
	result = ResolveCliModel(ResolveCliModelOptions{CLIModel: "sonnet:high", ModelRuntime: runtime})
	if result.Error != "" || result.Model == nil || result.Model.ID != "claude-sonnet-4-5" ||
		result.ThinkingLevel != ai.ThinkHigh || !result.HasThinking {
		t.Fatalf("thinking = %+v", result)
	}
	// Exact model ids win over provider inference (OpenRouter-style ids).
	result = ResolveCliModel(ResolveCliModelOptions{CLIModel: "openai/gpt-4o:extended", ModelRuntime: runtime})
	if result.Error != "" || result.Model == nil || result.Model.Provider != "openrouter" ||
		result.Model.ID != "openai/gpt-4o:extended" {
		t.Fatalf("openrouter id = %+v", result)
	}
	// An invalid suffix stays part of the id for an explicit provider.
	result = ResolveCliModel(ResolveCliModelOptions{CLIProvider: "openai", CLIModel: "gpt-4o:extended", ModelRuntime: runtime})
	if result.Error != "" || result.Model == nil || result.Model.Provider != "openai" || result.Model.ID != "gpt-4o:extended" {
		t.Fatalf("raw suffix = %+v", result)
	}
	// Custom model ids for explicit providers are not double-prefixed.
	result = ResolveCliModel(ResolveCliModelOptions{CLIProvider: "openrouter", CLIModel: "openrouter/openai/ghost-model", ModelRuntime: runtime})
	if result.Error != "" || result.Model == nil || result.Model.Provider != "openrouter" ||
		result.Model.ID != "openai/ghost-model" {
		t.Fatalf("custom id = %+v", result)
	}
	// No models available.
	result = ResolveCliModel(ResolveCliModelOptions{CLIProvider: "openai", CLIModel: "gpt-4o", ModelRuntime: &fakeRuntime{}})
	if want := "No models available. Check your installation or add models to models.json."; result.Model != nil || result.Error != want {
		t.Fatalf("no models = %+v, want error %q", result, want)
	}
	// Unknown provider.
	result = ResolveCliModel(ResolveCliModelOptions{CLIProvider: "nope", CLIModel: "x", ModelRuntime: runtime})
	if want := `Unknown provider "nope". Use --list-models to see available providers/models.`; result.Model != nil || result.Error != want {
		t.Fatalf("unknown provider = %+v, want error %q", result, want)
	}
	// An unparsable pattern reports the display form.
	result = ResolveCliModel(ResolveCliModelOptions{CLIModel: "ghost", ModelRuntime: runtime})
	if want := `Model "ghost" not found. Use --list-models to see available models.`; result.Model != nil || result.Error != want {
		t.Fatalf("not found = %+v, want error %q", result, want)
	}

	// Provider-prefixed fuzzy pattern.
	result = ResolveCliModel(ResolveCliModelOptions{CLIModel: "openrouter/qwen", ModelRuntime: runtime})
	if result.Error != "" || result.Model == nil || result.Model.Provider != "openrouter" ||
		result.Model.ID != "qwen/qwen3-coder:exacto" {
		t.Fatalf("provider fuzzy = %+v", result)
	}

	// Ambiguous bare exact ids need a unique authenticated provider.
	azure := testModel("gpt-5.6-sol", "GPT 5.6 Sol", "azure", false)
	codex := testModel("gpt-5.6-sol", "GPT 5.6 Sol", "openai-codex", false)
	ambiguous := &fakeRuntime{models: []*ai.Model{azure, codex}, configuredProviders: map[string]bool{"openai-codex": true}}
	result = ResolveCliModel(ResolveCliModelOptions{CLIModel: "gpt-5.6-sol", ModelRuntime: ambiguous})
	if result.Error != "" || result.Model == nil || result.Model.Provider != "openai-codex" {
		t.Fatalf("unique auth = %+v", result)
	}
	ambiguousBoth := &fakeRuntime{models: []*ai.Model{azure, codex}}
	result = ResolveCliModel(ResolveCliModelOptions{CLIModel: "gpt-5.6-sol", ModelRuntime: ambiguousBoth})
	if want := `Model "gpt-5.6-sol" is ambiguous across providers: azure/gpt-5.6-sol, openai-codex/gpt-5.6-sol. No matching provider is authenticated. Use --provider or provider/model.`; result.Model != nil || result.Error != want {
		t.Fatalf("ambiguous = %+v, want error %q", result, want)
	}

	// provider/model split wins over a gateway model whose id matches.
	zai := testModel("glm-5", "GLM-5", "zai", true)
	gateway := testModel("zai/glm-5", "GLM-5", "vercel-ai-gateway", true)
	split := &fakeRuntime{models: append(allMockModels(), zai, gateway), configuredProviders: map[string]bool{"zai": true, "vercel-ai-gateway": true}}
	result = ResolveCliModel(ResolveCliModelOptions{CLIModel: "zai/glm-5", ModelRuntime: split})
	if result.Error != "" || result.Model == nil || result.Model.Provider != "zai" || result.Model.ID != "glm-5" {
		t.Fatalf("split preference = %+v", result)
	}

	// A provider's rank decides among fuzzy matches: "qwen3.8" must pick the
	// preset, not the cached copies or the draft; reverse ID order alone would
	// pick the reverse-alphabetically last id (pi v1.10.0 93b64ba7f,
	// packages/coding-agent/src/core/model-resolver.ts bestFuzzyMatch).
	rank := func(model *ai.Model, value int) *ai.Model {
		model.Rank = &value
		return model
	}
	ranked := &fakeRuntime{models: append(allMockModels(),
		testModel("qwen3.8-27b", "Qwen3.8 27B", "llama.cpp", false),
		rank(testModel("unsloth/Qwen3.8-27B-GGUF:Q4_K_M", "Qwen3.8 27B", "llama.cpp", false), 2),
		rank(testModel("z-lab/Qwen3.8-27B-DFlash2-GGUF:Q4_K_M", "Qwen3.8 Draft", "llama.cpp", false), 3),
	)}
	for _, test := range []struct {
		name     string
		cliModel string
		provider ai.ProviderId
	}{
		{"rank decides fuzzy matches", "qwen3.8", ""},
		{"rank orders fuzzy matches inside an explicit provider", "27b", "llama.cpp"},
		{"rank orders a provider-prefixed match", "llama.cpp/27b", ""},
	} {
		result = ResolveCliModel(ResolveCliModelOptions{CLIProvider: test.provider, CLIModel: test.cliModel, ModelRuntime: ranked})
		if result.Error != "" || result.Model == nil || result.Model.ID != "qwen3.8-27b" {
			t.Fatalf("%s (%q) = %+v", test.name, test.cliModel, result)
		}
	}

	// An authenticated exact raw id beats an unauthenticated inferred provider.
	commandcode := testModel("xiaomi/mimo-v2.5-pro", "Xiaomi MiMo via Commandcode", "commandcode", false)
	xiaomi := testModel("mimo-v2.5-pro", "Xiaomi MiMo", "xiaomi", false)
	rawID := &fakeRuntime{
		models:              append(allMockModels(), commandcode, xiaomi),
		configuredProviders: map[string]bool{"commandcode": true},
	}
	result = ResolveCliModel(ResolveCliModelOptions{CLIModel: "xiaomi/mimo-v2.5-pro", ModelRuntime: rawID})
	if result.Error != "" || result.Model == nil || result.Model.Provider != "commandcode" ||
		result.Model.ID != "xiaomi/mimo-v2.5-pro" {
		t.Fatalf("raw id preference = %+v", result)
	}
}

func TestResolveCliModelCustomFallback(t *testing.T) {
	neuralwatt := testModel("some-base-model", "Some Base Model", "neuralwatt", false)
	runtime := &fakeRuntime{models: append(allMockModels(), neuralwatt)}

	// The :thinking suffix must not leak into the custom model id.
	result := ResolveCliModel(ResolveCliModelOptions{CLIModel: "neuralwatt/zai-org/GLM-5.1-FP8:high", ModelRuntime: runtime})
	if result.Error != "" || result.Model == nil || result.Model.Provider != "neuralwatt" ||
		result.Model.ID != "zai-org/GLM-5.1-FP8" || !result.Model.Reasoning ||
		result.ThinkingLevel != ai.ThinkHigh || !result.HasThinking {
		t.Fatalf("fallback thinking = %+v", result)
	}
	if want := `Model "zai-org/GLM-5.1-FP8" not found for provider "neuralwatt". Using custom model id.`; result.Warning != want {
		t.Fatalf("warning = %q, want %q", result.Warning, want)
	}

	result = ResolveCliModel(ResolveCliModelOptions{CLIModel: "neuralwatt/zai-org/GLM-5.1-FP8", ModelRuntime: runtime})
	if result.Error != "" || result.Model == nil || result.Model.ID != "zai-org/GLM-5.1-FP8" || result.HasThinking {
		t.Fatalf("fallback plain = %+v", result)
	}

	for _, level := range []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"} {
		result = ResolveCliModel(ResolveCliModelOptions{CLIModel: "neuralwatt/zai-org/GLM-5.1-FP8:" + level, ModelRuntime: runtime})
		if result.Error != "" || result.Model == nil || result.Model.ID != "zai-org/GLM-5.1-FP8" ||
			string(result.ThinkingLevel) != level {
			t.Fatalf("fallback %s = %+v", level, result)
		}
	}

	// An invalid suffix stays in the id.
	result = ResolveCliModel(ResolveCliModelOptions{CLIModel: "neuralwatt/zai-org/GLM-5.1-FP8:banana", ModelRuntime: runtime})
	if result.Error != "" || result.Model == nil || result.Model.ID != "zai-org/GLM-5.1-FP8:banana" || result.HasThinking {
		t.Fatalf("fallback invalid = %+v", result)
	}

	// An explicit provider strips the suffix the same way.
	result = ResolveCliModel(ResolveCliModelOptions{CLIProvider: "neuralwatt", CLIModel: "zai-org/GLM-5.1-FP8:high", ModelRuntime: runtime})
	if result.Error != "" || result.Model == nil || result.Model.ID != "zai-org/GLM-5.1-FP8" ||
		result.ThinkingLevel != ai.ThinkHigh {
		t.Fatalf("explicit provider fallback = %+v", result)
	}

	// With explicit --thinking the suffix stays part of the id.
	result = ResolveCliModel(ResolveCliModelOptions{
		CLIModel:    "neuralwatt/zai-org/GLM-5.1-FP8:high",
		CLIThinking: ai.ThinkMedium, HasCLIThinking: true,
		ModelRuntime: runtime,
	})
	if result.Error != "" || result.Model == nil || result.Model.ID != "zai-org/GLM-5.1-FP8:high" || result.HasThinking {
		t.Fatalf("explicit thinking = %+v", result)
	}
}

func TestDefaultModelPerProviderTracksCurrentModels(t *testing.T) {
	// pi v1.5.2 (b4afdddf) core/model-resolver.ts defaultModelPerProvider, in
	// declaration order: the table is data the pin moves with its catalogs, so a
	// provider added there without a row leaves no model to select, and a stale id
	// pins the user to a superseded model.
	want := map[ai.ProviderId]string{
		"amazon-bedrock":                "us.anthropic.claude-opus-5-5",
		"ant-ling":                      "Ling-3.1-flash",
		"anthropic":                     "claude-opus-5-5",
		"openai":                        "gpt-6.2-sol",
		"azure":                         "gpt-6.2-sol",
		"openai-codex":                  "gpt-6.2-sol",
		"radius":                        "deepseek-v4.1-flash",
		"nvidia":                        "nvidia/nemotron-3.5-super-vl-120b-a12b",
		"deepseek":                      "deepseek-v4-pro",
		"google":                        "gemini-4-argon",
		"google-vertex":                 "gemini-4-argon",
		"google-ai-ultra":               "gemini-4-hydrogen",
		"github-copilot":                "gpt-6.1-sol",
		"openrouter":                    "moonshotai/kimi-k2.7-code",
		"vercel-ai-gateway":             "zai/glm-5.3",
		"xai":                           "grok-4.7",
		"groq":                          "openai/gpt-oss-120b",
		"cerebras":                      "gpt-oss-120b",
		"zai":                           "glm-5.3",
		"zai-coding-cn":                 "glm-5.3",
		"mistral":                       "mistral-medium-latest",
		"minimax":                       "MiniMax-M3",
		"minimax-cn":                    "MiniMax-M3",
		"moonshotai":                    "kimi-k2.7-code",
		"moonshotai-cn":                 "kimi-k2.7-code",
		"huggingface":                   "moonshotai/Kimi-K2.7-Code",
		"fireworks":                     "accounts/fireworks/models/kimi-k3",
		"together":                      "moonshotai/Kimi-K3",
		"baseten":                       "zai-org/GLM-5.3",
		"opencode":                      "kimi-k3.1-pro",
		"opencode-go":                   "kimi-k3.1-pro",
		"kimi-coding":                   "kimi-for-coding",
		"meta":                          "muse-spark-1.3",
		"cloudflare-workers-ai":         "@cf/zai-org/glm-5.3",
		"cloudflare-ai-gateway":         "workers-ai/@cf/zai-org/glm-5.3",
		"qwen-token-plan":               "qwen3.8-max",
		"qwen-token-plan-cn":            "qwen3.8-max",
		"qwen-token-plan-individual":    "qwen3.8-max",
		"qwen-token-plan-individual-cn": "qwen3.8-max",
		"xiaomi":                        "mimo-v2.6-pro",
		"xiaomi-token-plan-cn":          "mimo-v2.6-pro",
		"xiaomi-token-plan-ams":         "mimo-v2.6-pro",
		"xiaomi-token-plan-sgp":         "mimo-v2.6-pro",
	}
	if len(want) != len(DefaultModelPerProvider) {
		t.Fatalf("defaults have %d providers, want %d", len(DefaultModelPerProvider), len(want))
	}
	expectations := want
	for provider, want := range expectations {
		if got := DefaultModelPerProvider[provider]; got != want {
			t.Fatalf("%s default = %s, want %s", provider, got, want)
		}
	}
	wantOrder := []ai.ProviderId{
		"amazon-bedrock", "ant-ling", "anthropic", "openai", "azure", "openai-codex",
		"radius", "nvidia", "deepseek", "google", "google-vertex", "google-ai-ultra", "github-copilot",
		"openrouter",
		"vercel-ai-gateway", "xai", "groq", "cerebras", "zai", "zai-coding-cn", "mistral", "minimax",
		"minimax-cn", "moonshotai", "moonshotai-cn", "huggingface", "fireworks", "together", "baseten",
		"opencode", "opencode-go", "kimi-coding", "meta", "cloudflare-workers-ai", "cloudflare-ai-gateway",
		"qwen-token-plan", "qwen-token-plan-cn", "qwen-token-plan-individual",
		"qwen-token-plan-individual-cn", "xiaomi",
		"xiaomi-token-plan-cn", "xiaomi-token-plan-ams", "xiaomi-token-plan-sgp",
	}
	if !slices.Equal(DefaultProviderOrder, wantOrder) {
		t.Fatalf("provider order = %v, want %v", DefaultProviderOrder, wantOrder)
	}
	if len(DefaultModelPerProvider) != len(wantOrder) {
		t.Fatalf("defaults have %d providers, want %d", len(DefaultModelPerProvider), len(wantOrder))
	}
	for _, provider := range DefaultProviderOrder {
		if _, ok := DefaultModelPerProvider[provider]; !ok {
			t.Fatalf("provider order lists %s with no default", provider)
		}
	}
	// A default that the pinned catalog retired would silently resolve to the
	// provider's first model instead, so the table has to track the catalog it
	// ships with.
	for provider, modelID := range DefaultModelPerProvider {
		if provider == "radius" {
			// The Radius default is a gateway tier name, not a model id.
			continue
		}
		if ai.GetBuiltinModel(string(provider), modelID) == nil {
			t.Fatalf("%s default %q is not in the builtin catalog", provider, modelID)
		}
	}
}

func TestFindInitialModelSelection(t *testing.T) {
	// Explicit provider + custom model id.
	runtime := &fakeRuntime{models: allMockModels()}
	result := FindInitialModel(FindInitialModelOptions{
		CLIProvider: "openrouter", CLIModel: "openrouter/openai/ghost-model", ModelRuntime: runtime,
	})
	if result.Model == nil || result.Model.Provider != "openrouter" || result.Model.ID != "openai/ghost-model" {
		t.Fatalf("explicit = %+v", result)
	}

	// The first scoped model wins with its thinking level.
	scopedRuntime := &fakeRuntime{}
	result = FindInitialModel(FindInitialModelOptions{
		ScopedModels: []ScopedModel{{Model: mockModels()[0], ThinkingLevel: ai.ThinkHigh, HasThinking: true}},
		ModelRuntime: scopedRuntime,
	})
	if result.Model == nil || result.Model.ID != "claude-sonnet-4-5" || result.ThinkingLevel != ai.ThinkHigh {
		t.Fatalf("scoped = %+v", result)
	}
	// Per-model thinking levels apply when the scope has none.
	result = FindInitialModel(FindInitialModelOptions{
		ScopedModels:        []ScopedModel{{Model: mockModels()[0]}},
		ModelThinkingLevels: map[string]ai.ThinkingLevel{"anthropic/claude-sonnet-4-5": ai.ThinkLow},
		ModelRuntime:        scopedRuntime,
	})
	if result.ThinkingLevel != ai.ThinkLow {
		t.Fatalf("per-model thinking = %+v", result)
	}
	// Continuing sessions skip the scoped list.
	result = FindInitialModel(FindInitialModelOptions{
		ScopedModels: []ScopedModel{{Model: mockModels()[0], ThinkingLevel: ai.ThinkHigh, HasThinking: true}},
		IsContinuing: true,
		ModelRuntime: &fakeRuntime{available: []*ai.Model{}},
	})
	if result.Model != nil {
		t.Fatalf("continuing = %+v", result)
	}

	// The saved default is used when its auth is configured.
	deepseek := testModel("deepseek-v4-flash", "DeepSeek V4 Flash", "deepseek", true)
	local := testModel("deepseek-v4-flash", "DeepSeek V4 Flash", "spark-two", true)
	defaultRuntime := &fakeRuntime{
		models:              []*ai.Model{deepseek},
		available:           []*ai.Model{local},
		configuredProviders: map[string]bool{"spark-two": true},
		getModelFn: func(provider, modelID string) *ai.Model {
			if provider == "deepseek" && modelID == "deepseek-v4-flash" {
				return deepseek
			}
			return nil
		},
	}
	result = FindInitialModel(FindInitialModelOptions{
		DefaultProvider: "deepseek", DefaultModelID: "deepseek-v4-flash", ModelRuntime: defaultRuntime,
	})
	if result.Model == nil || result.Model.Provider != "spark-two" {
		t.Fatalf("unauthenticated default = %+v", result)
	}

	// A known provider default wins over the first available model.
	aiGateway := testModel("anthropic/claude-opus-4-6", "Claude Opus 4.6", "vercel-ai-gateway", true)
	result = FindInitialModel(FindInitialModelOptions{
		ModelRuntime: &fakeRuntime{available: []*ai.Model{aiGateway}},
	})
	if result.Model == nil || result.Model.Provider != "vercel-ai-gateway" || result.Model.ID != "anthropic/claude-opus-4-6" {
		t.Fatalf("available default = %+v", result)
	}
	// No availability leaves the model unset with the default thinking level.
	result = FindInitialModel(FindInitialModelOptions{ModelRuntime: &fakeRuntime{available: []*ai.Model{}}})
	if result.Model != nil || result.ThinkingLevel != DefaultThinkingLevel {
		t.Fatalf("no models = %+v", result)
	}

	// An unresolvable explicit pair is reported instead of exiting the process.
	// (A custom id on a known provider resolves through the fallback path, so an
	// unknown provider is the error case.)
	result = FindInitialModel(FindInitialModelOptions{
		CLIProvider: "nope", CLIModel: "ghost",
		ModelRuntime: &fakeRuntime{models: allMockModels()},
	})
	if want := `Unknown provider "nope". Use --list-models to see available providers/models.`; result.Error != want {
		t.Fatalf("cli error = %+v, want %q", result, want)
	}
}

// Reference: pi v1.11.0 1b602e5b5 packages/coding-agent/src/core/model-resolver.ts
// findProviderDefault prefers an available account recommendation over the
// built-in default, silently ignoring a recommendation the snapshot lacks.
func TestFindProviderDefaultPrefersAvailableRecommendationOverBuiltin(t *testing.T) {
	defaultID := DefaultModelPerProvider["openai"]
	models := []*ai.Model{
		testModel("first", "First", "openai", false),
		testModel(defaultID, "Default", "openai", false),
		testModel("account", "Account", "openai", false),
	}
	for _, tc := range []struct {
		name        string
		recommended func() string
		want        string
	}{
		{name: "account", recommended: func() string { return "account" }, want: "account"},
		{name: "missing", recommended: func() string { return "missing" }, want: defaultID},
		{name: "undefined", recommended: func() string { return "" }, want: defaultID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &fakeRuntime{
				available: models,
				providers: map[string]*ai.Provider{
					"openai": {ID: "openai", GetDefaultModelID: tc.recommended},
				},
			}
			result := FindInitialModel(FindInitialModelOptions{ModelRuntime: runtime})
			if result.Model == nil || result.Model.ID != tc.want {
				t.Fatalf("model = %+v, want %s", result.Model, tc.want)
			}
		})
	}
}

// Reference: pi v1.11.0 1b602e5b5 packages/coding-agent/src/core/model-resolver.ts
// findProviderDefault treats a throwing getDefaultModelId like an absent one.
func TestFindProviderDefaultIgnoresThrowingGetter(t *testing.T) {
	defaultID := DefaultModelPerProvider["openai"]
	panicGetter := func() string { panic("private provider details") }
	for _, builtin := range []bool{true, false} {
		name := "custom"
		if builtin {
			name = "builtin"
		}
		t.Run(name, func(t *testing.T) {
			id := "usable"
			if builtin {
				id = defaultID
			}
			fallback := testModel(id, "Fallback", "openai", false)
			available := []*ai.Model{fallback}
			if builtin {
				available = []*ai.Model{testModel("first", "First", "openai", false), fallback}
			}
			runtime := &fakeRuntime{
				available: available,
				providers: map[string]*ai.Provider{
					"openai": {ID: "openai", GetDefaultModelID: panicGetter},
				},
			}
			result := FindInitialModel(FindInitialModelOptions{ModelRuntime: runtime})
			if result.Model != fallback {
				t.Fatalf("model = %+v, want fallback %s", result.Model, id)
			}
		})
	}
}

// Reference: pi v1.11.0 1b602e5b5 packages/coding-agent/src/core/model-resolver.ts
// findInitialModel checks a recommendation against the credential-filtered
// available snapshot, then falls back to the first available model.
func TestFindInitialModelChecksRecommendationAgainstAvailableSnapshot(t *testing.T) {
	for _, recommended := range []string{"restricted", "allowed"} {
		t.Run(recommended, func(t *testing.T) {
			available := []*ai.Model{
				testModel("first", "First", "gateway", false),
				testModel("allowed", "Allowed", "gateway", false),
			}
			runtime := &fakeRuntime{
				available: available,
				providers: map[string]*ai.Provider{
					"gateway": {ID: "gateway", GetDefaultModelID: func() string { return recommended }},
				},
			}
			result := FindInitialModel(FindInitialModelOptions{ModelRuntime: runtime})
			want := "first"
			if recommended == "allowed" {
				want = "allowed"
			}
			if result.Model == nil || result.Model.ID != want {
				t.Fatalf("model = %+v, want %s", result.Model, want)
			}
		})
	}
}

// Reference: pi v1.11.0 1b602e5b5 packages/coding-agent/src/core/model-resolver.ts
// findInitialModel preserves built-in provider priority, then considers custom
// providers in catalog order.
func TestFindInitialModelPreservesBuiltinPriorityThenCustomCatalogOrder(t *testing.T) {
	custom := testModel("team-default", "Team", "gateway", false)
	builtin := testModel(DefaultModelPerProvider["openai"], "Default", "openai", false)
	runtime := &fakeRuntime{
		available: []*ai.Model{custom, builtin},
		providers: map[string]*ai.Provider{
			"gateway": {ID: "gateway", GetDefaultModelID: func() string { return "team-default" }},
		},
	}
	result := FindInitialModel(FindInitialModelOptions{ModelRuntime: runtime})
	if result.Model != builtin {
		t.Fatalf("model = %+v, want the built-in default %s", result.Model, builtin.ID)
	}

	other := testModel("other", "Other", "other-gateway", false)
	customRuntime := &fakeRuntime{
		available: []*ai.Model{custom, other},
		providers: map[string]*ai.Provider{
			"gateway":       {ID: "gateway", GetDefaultModelID: func() string { return "team-default" }},
			"other-gateway": {ID: "other-gateway", GetDefaultModelID: func() string { return "other" }},
		},
	}
	result = FindInitialModel(FindInitialModelOptions{ModelRuntime: customRuntime})
	if result.Model != custom {
		t.Fatalf("model = %+v, want the first custom provider's recommendation", result.Model)
	}
}

// Reference: pi v1.11.0 1fdd6b30f packages/coding-agent/src/core/model-resolver.ts
// findInitialModel discovers a configured dynamic provider's recommendation
// only while online and authenticated.
func TestFindInitialModelDiscoversConfiguredProviderRecommendation(t *testing.T) {
	t.Run("online", func(t *testing.T) {
		unsetEnvForTest(t, "PI_OFFLINE")
		recommended := ""
		provider := &ai.Provider{
			ID: "gateway", Name: "Gateway",
			GetDefaultModelID: func() string { return recommended },
			RefreshModels:     func(*ai.RefreshModelsContext) error { return nil },
		}
		var runtime *fakeRuntime
		runtime = &fakeRuntime{
			configuredProviders: map[string]bool{"gateway": true},
			providers:           map[string]*ai.Provider{"gateway": provider},
			refreshFn: func(ctx context.Context, options *ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error) {
				if options == nil || !slices.Equal(options.Providers, []string{"gateway"}) {
					t.Errorf("refresh options = %+v, want gateway", options)
				}
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > 5*time.Second || time.Until(deadline) < 4*time.Second {
					t.Errorf("discovery deadline = %v (ok=%v), want about 5s", deadline, ok)
				}
				recommended = "account"
				runtime.available = []*ai.Model{
					testModel("first", "First", "gateway", false),
					testModel("account", "Account", "gateway", false),
				}
				runtime.models = runtime.available
				return ai.ModelsRefreshResult{Errors: map[string]error{}}, nil
			},
		}
		result := FindInitialModel(FindInitialModelOptions{ModelRuntime: runtime})
		if result.Model == nil || result.Model.ID != "account" || result.FallbackMessage != "" {
			t.Fatalf("result = %+v", result)
		}
		if len(runtime.refreshCalls) != 1 || runtime.refreshCalls[0] != "gateway" {
			t.Fatalf("refresh calls = %v, want [gateway]", runtime.refreshCalls)
		}
	})

	t.Run("offline", func(t *testing.T) {
		t.Setenv("PI_OFFLINE", "1")
		provider := &ai.Provider{
			ID: "gateway", Name: "Gateway",
			GetDefaultModelID: func() string { return "" },
			RefreshModels:     func(*ai.RefreshModelsContext) error { return nil },
		}
		runtime := &fakeRuntime{
			configuredProviders: map[string]bool{"gateway": true},
			providers:           map[string]*ai.Provider{"gateway": provider},
		}
		result := FindInitialModel(FindInitialModelOptions{ModelRuntime: runtime})
		if result.Model != nil || len(runtime.refreshCalls) != 0 {
			t.Fatalf("result = %+v, refresh calls = %v", result, runtime.refreshCalls)
		}
	})

	t.Run("unauthenticated", func(t *testing.T) {
		unsetEnvForTest(t, "PI_OFFLINE")
		provider := &ai.Provider{
			ID: "gateway", Name: "Gateway",
			GetDefaultModelID: func() string { return "" },
			RefreshModels:     func(*ai.RefreshModelsContext) error { return nil },
		}
		runtime := &fakeRuntime{providers: map[string]*ai.Provider{"gateway": provider}}
		result := FindInitialModel(FindInitialModelOptions{ModelRuntime: runtime})
		if result.Model != nil || len(runtime.refreshCalls) != 0 {
			t.Fatalf("result = %+v, refresh calls = %v", result, runtime.refreshCalls)
		}
	})
}

// Reference: pi v1.11.0 1fdd6b30f packages/coding-agent/src/core/model-resolver.ts
// shares one deadline and one attempt per provider across session restoration,
// saved preferences and automatic selection.
func TestFindInitialModelSharesOneDiscoveryDeadlineAcrossRestoreAndSelection(t *testing.T) {
	unsetEnvForTest(t, "PI_OFFLINE")
	recommended := ""
	alpha := &ai.Provider{
		ID: "alpha", Name: "Alpha",
		GetDefaultModelID: func() string { return recommended },
		RefreshModels:     func(*ai.RefreshModelsContext) error { return nil },
	}
	beta := &ai.Provider{
		ID: "beta", Name: "Beta",
		GetDefaultModelID: func() string { return recommended },
		RefreshModels:     func(*ai.RefreshModelsContext) error { return nil },
	}
	var runtime *fakeRuntime
	runtime = &fakeRuntime{
		configuredProviders: map[string]bool{"alpha": true, "beta": true},
		providers:           map[string]*ai.Provider{"alpha": alpha, "beta": beta},
		refreshFn: func(ctx context.Context, options *ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error) {
			if options == nil || len(options.Providers) != 1 {
				t.Fatalf("refresh options = %+v", options)
			}
			switch options.Providers[0] {
			case "alpha":
				// A failed restoration refresh still returns no model; the
				// pending beta provider is discovered with the same deadline.
				return ai.ModelsRefreshResult{Errors: map[string]error{}}, nil
			case "beta":
				recommended = "team-default"
				runtime.available = []*ai.Model{testModel("team-default", "Team", "beta", false)}
				runtime.models = runtime.available
				return ai.ModelsRefreshResult{Errors: map[string]error{}}, nil
			default:
				t.Fatalf("unexpected refresh provider %q", options.Providers[0])
			}
			return ai.ModelsRefreshResult{Errors: map[string]error{}}, nil
		},
	}
	result := FindInitialModel(FindInitialModelOptions{
		SessionModel: &ModelRouteSelection{Provider: "alpha", ModelID: "gone"},
		ModelRuntime: runtime,
	})
	if result.Model == nil || result.Model.Provider != "beta" || result.Model.ID != "team-default" {
		t.Fatalf("model = %+v, want beta/team-default", result.Model)
	}
	if result.FallbackMessage != "Could not restore model alpha/gone." {
		t.Fatalf("fallback = %q", result.FallbackMessage)
	}
	if !slices.Equal(runtime.refreshCalls, []string{"alpha", "beta"}) {
		t.Fatalf("refresh calls = %v, want alpha then beta", runtime.refreshCalls)
	}
	if len(runtime.refreshContexts) != 2 {
		t.Fatalf("refresh contexts = %d, want 2", len(runtime.refreshContexts))
	}
	first, firstOK := runtime.refreshContexts[0].Deadline()
	second, secondOK := runtime.refreshContexts[1].Deadline()
	if !firstOK || !secondOK || !first.Equal(second) {
		t.Fatalf("deadlines = %v (%v), %v (%v); want the same shared deadline", first, firstOK, second, secondOK)
	}
}

// Reference: pi v1.11.0 1fdd6b30f packages/coding-agent/src/core/model-resolver.ts
// restores a resumed session model before the saved default and reuses that
// one discovery for both.
func TestFindInitialModelRestoresSessionBeforeSavedDefault(t *testing.T) {
	unsetEnvForTest(t, "PI_OFFLINE")
	recommended := ""
	provider := &ai.Provider{
		ID: "radius-dev", Name: "radius-dev",
		GetDefaultModelID: func() string { return recommended },
		RefreshModels:     func(*ai.RefreshModelsContext) error { return nil },
	}
	var runtime *fakeRuntime
	runtime = &fakeRuntime{
		configuredProviders: map[string]bool{"radius-dev": true},
		providers:           map[string]*ai.Provider{"radius-dev": provider},
		refreshFn: func(context.Context, *ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error) {
			recommended = "recommended"
			runtime.available = []*ai.Model{
				testModel("first", "First", "radius-dev", false),
				testModel("recommended", "Recommended", "radius-dev", false),
				testModel("previous", "Previous", "radius-dev", false),
			}
			runtime.models = runtime.available
			return ai.ModelsRefreshResult{Errors: map[string]error{}}, nil
		},
	}
	result := FindInitialModel(FindInitialModelOptions{
		SessionModel:    &ModelRouteSelection{Provider: "radius-dev", ModelID: "previous"},
		DefaultProvider: "radius-dev", DefaultModelID: "first",
		ModelRuntime: runtime,
	})
	if result.Model == nil || result.Model.ID != "previous" || result.FallbackMessage != "" {
		t.Fatalf("restored = %+v, want previous without warning", result)
	}
	if len(runtime.refreshCalls) != 1 || runtime.refreshCalls[0] != "radius-dev" {
		t.Fatalf("refresh calls = %v, want one radius-dev call", runtime.refreshCalls)
	}

	runtime.refreshCalls = nil
	runtime.available = nil
	runtime.models = nil
	recommended = ""
	result = FindInitialModel(FindInitialModelOptions{
		SessionModel:    &ModelRouteSelection{Provider: "radius-dev", ModelID: "gone"},
		DefaultProvider: "radius-dev", DefaultModelID: "first",
		ModelRuntime: runtime,
	})
	if result.Model == nil || result.Model.ID != "first" ||
		result.FallbackMessage != "Could not restore model radius-dev/gone." {
		t.Fatalf("fallback = %+v, want first with restore warning", result)
	}
	if len(runtime.refreshCalls) != 1 || runtime.refreshCalls[0] != "radius-dev" {
		t.Fatalf("fallback refresh calls = %v, want one radius-dev call", runtime.refreshCalls)
	}
}

// Reference: pi v1.11.0 1fdd6b30f packages/coding-agent/src/core/model-resolver.ts
// reports an aborted discovery as a timeout and a provider failure as a
// refresh warning.
func TestFindInitialModelReportsDiscoveryFailureWarnings(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result ai.ModelsRefreshResult
		want   string
	}{
		{name: "timeout", result: ai.ModelsRefreshResult{Aborted: true, Errors: map[string]error{}}, want: "The Radius Custom model catalog refresh timed out."},
		{name: "error", result: ai.ModelsRefreshResult{Errors: map[string]error{"gateway": errors.New("unreachable")}}, want: "Could not refresh the Radius Custom model catalog."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unsetEnvForTest(t, "PI_OFFLINE")
			provider := &ai.Provider{
				ID: "gateway", Name: "Radius Custom",
				GetDefaultModelID: func() string { return "" },
				RefreshModels:     func(*ai.RefreshModelsContext) error { return nil },
			}
			runtime := &fakeRuntime{
				configuredProviders: map[string]bool{"gateway": true},
				providers:           map[string]*ai.Provider{"gateway": provider},
				refreshFn: func(context.Context, *ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error) {
					return tc.result, nil
				},
			}
			result := FindInitialModel(FindInitialModelOptions{ModelRuntime: runtime})
			if result.Model != nil || result.FallbackMessage != tc.want {
				t.Fatalf("result = %+v, want warning %q", result, tc.want)
			}
		})
	}
}

func TestMatchGlobSemantics(t *testing.T) {
	cases := []struct {
		pattern string
		value   string
		want    bool
	}{
		{"*sonnet*", "claude-sonnet-4-5", true},
		{"*sonnet*", "anthropic/claude-sonnet-4-5", false}, // "*" does not cross "/"
		// minimatch treats `**` as a globstar only as a whole segment, so this
		// remains unmatched here just as it does upstream.
		{"**sonnet**", "anthropic/claude-sonnet-4-5", false},
		{"**/claude-sonnet-4-5", "anthropic/claude-sonnet-4-5", true},
		{"**/*sonnet*", "anthropic/claude-sonnet-4-5", true},
		{"anthropic/*", "anthropic/claude-sonnet-4-5", true},
		{"anthropic/*", "openai/gpt-4o", false},
		{"?pt-4o", "gpt-4o", true},
		{"?pt-4o", "gpt-4o-extra", false},
		{"gpt-4[ao]", "gpt-4o", true},
		{"gpt-4[!o]", "gpt-4o", false},
		{"{gpt-4o,sonnet}", "gpt-4o", true},
		{"{gpt-4o,sonnet}", "sonnet", true},
		{"{gpt-4o,sonnet}", "other", false},
		{"GPT-4O", "gpt-4o", true}, // nocase
	}
	for _, testCase := range cases {
		if got := MatchGlob(testCase.pattern, testCase.value, true); got != testCase.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", testCase.pattern, testCase.value, got, testCase.want)
		}
	}
}

func TestIsAliasAndThinkingLevels(t *testing.T) {
	if !IsAlias("claude-sonnet-4-5") || !IsAlias("claude-sonnet-4-5-latest") {
		t.Fatal("aliases must be detected")
	}
	if IsAlias("claude-sonnet-4-5-20250929") {
		t.Fatal("dated versions are not aliases")
	}
	if !IsAlias("claude-sonnet-4-5-2025092") {
		t.Fatal("a non-8-digit suffix is not a date")
	}
	for _, level := range ThinkingLevelOptions {
		if !IsValidThinkingLevel(string(level)) {
			t.Fatalf("level %s must be valid", level)
		}
	}
	if IsValidThinkingLevel("banana") {
		t.Fatal("unknown levels are invalid")
	}
	if DefaultThinkingLevel != ai.ThinkMedium {
		t.Fatalf("default thinking level = %s", DefaultThinkingLevel)
	}
}

// Model references are compared with String.prototype.toLowerCase, whose Greek
// final-sigma rule makes "ΟΣ" equal to "ος" (Go's strings.ToLower yields "οσ").
func TestFindExactModelReferenceMatchUsesJSLower(t *testing.T) {
	model := testModel("\u03bf\u03c2", "Final Sigma", "anthropic", false) // ος
	if got := FindExactModelReferenceMatch("\u039f\u03a3", []*ai.Model{model}); got == nil {
		t.Fatal("JS toLowerCase should match ΟΣ to ος")
	}
}

// pi v1.5.0 model-resolver.ts splitProviderPrefix: provider ids may contain "/",
// so known ids are matched longest first.
func TestSplitProviderPrefixMatchesSlashProviders(t *testing.T) {
	models := []*ai.Model{
		{Provider: "openai", ID: "gpt-6.1-sol"},
		{Provider: "https://proxy.example/v1", ID: "m"},
	}
	if provider, model, ok := splitProviderPrefix("https://proxy.example/v1/m", models); !ok || provider != "https://proxy.example/v1" || model != "m" {
		t.Fatalf("slash provider = %q, %q, %v", provider, model, ok)
	}
	if provider, model, ok := splitProviderPrefix("openai/gpt-6.1-sol", models); !ok || provider != "openai" || model != "gpt-6.1-sol" {
		t.Fatalf("plain provider = %q, %q, %v", provider, model, ok)
	}
	if _, _, ok := splitProviderPrefix("unknown/model", models); ok {
		t.Fatal("unknown provider resolved")
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts bestFuzzyMatch sorts IDs with
// descending localeCompare. Match Node's default English/root collation.
func TestFuzzyModelAliasLocaleOrdering(t *testing.T) {
	for _, tc := range []struct {
		ids  []string
		want string
	}{
		{[]string{"model-2", "model_1"}, "model-2"},
		{[]string{"model-Z", "model-z"}, "model-Z"},
		// D257: root collation is deterministic even on a Swedish host,
		// whose Node localeCompare would place ä after z.
		{[]string{"model-ä", "model-z"}, "model-z"},
	} {
		models := []*ai.Model{{ID: tc.ids[0], Provider: "p"}, {ID: tc.ids[1], Provider: "p"}}
		got := ResolveModelReference(ModelReferenceRequest{Text: "model", Fuzzy: true, ThinkingSuffix: "none"}, models, func(string) bool { return true })
		if got.Model == nil || got.Model.ID != tc.want {
			t.Fatalf("ids=%v: %+v; want %s", tc.ids, got, tc.want)
		}
	}
}

// pi v1.6.0 (faac5858) core/model-resolver.ts sorts the providers of an
// ambiguous --models pattern, and the candidates of an ambiguous --model,
// with a.localeCompare(b); D257 maps that to root collation. Byte order put
// "Zai" first and "a-b" before "a_b". Both messages were read off the
// reference with the same five providers.
func TestAmbiguousModelListsUseLocaleOrdering(t *testing.T) {
	var models []*ai.Model
	for _, provider := range []string{"openai", "Zai", "anthropic", "a_b", "a-b"} {
		models = append(models, testModel("shared-model", "Shared Model", provider, true))
	}
	scope := ResolveModelScopeFromModels([]string{"shared-model"}, models)
	wantScope := `Pattern "shared-model" matches several providers: a_b, a-b, anthropic, openai, Zai. Use provider/id to choose one.`
	if len(scope.Diagnostics) != 1 || scope.Diagnostics[0].Message != wantScope {
		t.Fatalf("scope diagnostics = %+v, want %q", scope.Diagnostics, wantScope)
	}
	cli := ResolveCliModel(ResolveCliModelOptions{CLIModel: "shared-model", ModelRuntime: &fakeRuntime{models: models}})
	wantCLI := `Model "shared-model" is ambiguous across providers: a_b/shared-model, a-b/shared-model, anthropic/shared-model, openai/shared-model, Zai/shared-model. No matching provider is authenticated. Use --provider or provider/model.`
	if cli.Error != wantCLI {
		t.Fatalf("cli error = %q, want %q", cli.Error, wantCLI)
	}
}

// D752: pi v1.7.0 core/model-resolver.ts:136 skips a provider once a longer
// RAW id is already best (`best.provider.length >= provider.length`), not a
// longer trimmed prefix. A provider id whose padding makes it longer than a
// shorter neighbour therefore wins the slash split, and the neighbour's models
// become unreachable through `provider/model`.
func TestSplitProviderPrefixKeepsTheLongestRawProvider(t *testing.T) {
	models := []*ai.Model{
		{Provider: "ab", ID: "other"},
		{Provider: "  ab  ", ID: "x"},
	}
	// The reference picks the padded provider, so its model resolves.
	if provider, model, ok := splitProviderPrefix("ab/x", models); !ok || provider != "  ab  " || model != "x" {
		t.Fatalf("padded provider split = %q, %q, %v", provider, model, ok)
	}
	got := ResolveModelReference(ModelReferenceRequest{Text: "ab/x", ThinkingSuffix: "none"}, models, func(string) bool { return true })
	if got.Status != "resolved" || got.Model == nil || got.Model.ID != "x" {
		t.Fatalf("ab/x = %+v", got)
	}
	// And the raw-longer provider still wins a tie against a shorter one.
	tie := []*ai.Model{
		{Provider: "p", ID: "a"},
		{Provider: " p ", ID: "b"},
	}
	if provider, model, ok := splitProviderPrefix("p/b", tie); !ok || provider != " p " || model != "b" {
		t.Fatalf("tie split = %q, %q, %v", provider, model, ok)
	}
}

// TestDefaultModelPerProviderMatchesTheReference pins D797. Four providers kept a
// default the reference had already moved off: opencode still said kimi-k2.7-code
// where the reference says kimi-k3.1-pro, and openai, azure and openai-codex still
// said gpt-6.1-sol where it says gpt-6.2-sol. Both values of each pair are in
// pier's catalog, so nothing failed: a new user of that provider simply started on
// the older model, and only a stale default table said so (pi v1.8.0 a5b95c121,
// core/model-resolver.ts).
//
// The table above is a hand-maintained mirror of DefaultModelPerProvider, so a
// stale value there proves nothing; this test argues from the reference and from
// the catalog the default has to resolve against.
func TestDefaultModelPerProviderMatchesTheReference(t *testing.T) {
	// The same commit moved the three OpenAI-shaped providers to gpt-6.2-sol.
	want := map[string]string{
		"opencode":     "kimi-k3.1-pro",
		"openai":       "gpt-6.2-sol",
		"azure":        "gpt-6.2-sol",
		"openai-codex": "gpt-6.2-sol",
	}
	for provider, model := range want {
		if got := DefaultModelPerProvider[provider]; got != model {
			t.Fatalf("%s default = %q, want %q", provider, got, model)
		}
		// The default must exist in the generated catalog, or picking the provider
		// would fail to resolve. Asking the catalog is the check, not a second literal.
		if ai.GetBuiltinModel(provider, model) == nil {
			t.Fatalf("%s default %q is not in the catalog", provider, model)
		}
	}
}
