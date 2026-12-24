package providers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	"github.com/dat267/pier/ai"
)

// TestExtensionProvidersRegistered covers the compiled-in extension providers:
// they register with their static catalogs and env API-key auth.
// commandCodeExcludedIDs are the ids the extension never surfaces
// (UNAVAILABLE_IDS + DOMINATED_IDS).
var commandCodeExcludedIDs = map[string]bool{
	"claude-sonnet-5-5":                   true,
	"claude-sonnet-5":                     true,
	"claude-sonnet-4-6":                   true,
	"claude-fable-5-2":                    true,
	"claude-fable-5-1":                    true,
	"claude-fable-5":                      true,
	"claude-opus-5-5":                     true,
	"claude-opus-5":                       true,
	"claude-opus-4-8":                     true,
	"claude-opus-4-7":                     true,
	"claude-haiku-5-5":                    true,
	"claude-haiku-4-5-20251001":           true,
	"gpt-6-astra":                         true,
	"gpt-6.2-astra":                       true,
	"gpt-6.2-sol":                         true,
	"gpt-6.1-sol":                         true,
	"gpt-6.1-terra":                       true,
	"gpt-6-sol":                           true,
	"gpt-6-luna":                          true,
	"gpt-5.6-terra":                       true,
	"gpt-5.5":                             true,
	"gpt-5.4":                             true,
	"gpt-5.3-codex":                       true,
	"gpt-5.4-mini":                        true,
	"google/gemini-3.6-flash":             true,
	"google/gemini-3.5-flash":             true,
	"google/gemini-3.5-flash-lite":        true,
	"google/gemini-3.1-flash-lite":        true,
	"google/gemini-4-argon":               true,
	"google/gemini-4-carbon":              true,
	"google/gemini-4-neon":                true,
	"sakana/fugu-ultra":                   true,
	"meta/muse-spark-1.1":                 true,
	"zai-org/GLM-5.2-Fast":                true,
	"MiniMaxAI/MiniMax-M2.7":              true,
	"zai-org/GLM-5":                       true,
	"zai-org/GLM-5.1":                     true,
	"zai-org/GLM-5.2":                     true,
	"gpt-5.6-sol":                         true,
	"moonshotai/Kimi-K2.5":                true,
	"moonshotai/Kimi-K2.7-Code":           true,
	"moonshotai/Kimi-K2.7-Code-Highspeed": true,
	"xiaomi/mimo-v2.5":                    true,
	"thinkingmachines/inkling":            true,
	"thinkingmachines/inkling-small":      true,
	"xai/grok-4.5":                        true,
	"MiniMaxAI/MiniMax-M2.5":              true,
	"stepfun/Step-3.5-Flash":              true,
	"meta/muse-spark-1.2":                 true,
	"meta/muse-spark-1.2-contributor":     true,
	"Qwen/Qwen3.6-Max-Preview":            true,
	"Qwen/Qwen3.6-Plus":                   true,
	"Qwen/Qwen3.7-Max":                    true,
	"Qwen/Qwen3.7-Plus":                   true,
	"Qwen/Qwen3.7-Flash":                  true,
	"Qwen/Qwen3.8-Max-0902":               true,
	"moonshotai/Kimi-K2.6":                true,
	"tencent/hy3-paid":                    true,
	"tencent/hy4":                         true,
	"tencent/hy4-flash":                   true,
	"meta/muse-ember":                     true,
}

func TestExtensionProvidersRegistered(t *testing.T) {
	providers := ExtensionProviders()
	if len(providers) != len(ExtensionProviderIDs) {
		t.Fatalf("providers = %d, want %d", len(providers), len(ExtensionProviderIDs))
	}
	byID := map[string]*ai.Provider{}
	for _, provider := range providers {
		byID[provider.ID] = provider
	}
	for _, id := range ExtensionProviderIDs {
		if _, ok := byID[id]; !ok {
			t.Fatalf("missing provider %q", id)
		}
	}
	hyper := byID["hyper"]
	if hyper == nil || hyper.Name != "Charm Hyper" || hyper.BaseURL != "https://hyper.charm.land/v1" {
		t.Fatalf("hyper = %+v", hyper)
	}
	if hyper.Auth.APIKey == nil {
		t.Fatalf("hyper auth = %+v", hyper.Auth)
	}
	commandCode := byID["commandcode"]
	if commandCode == nil || commandCode.Name != "Command Code" || commandCode.BaseURL != "https://api.commandcode.ai/provider/v1" {
		t.Fatalf("commandcode = %+v", commandCode)
	}
	openDesign := byID["opendesign"]
	if openDesign == nil || openDesign.Name != "OpenDesign" || openDesign.BaseURL != "https://amr-link.open-design.ai/v1" {
		t.Fatalf("opendesign = %+v", openDesign)
	}
	if openDesign.Auth.APIKey == nil {
		t.Fatalf("opendesign auth = %+v", openDesign.Auth)
	}
	if openDesign.RefreshModels == nil {
		t.Fatal("opendesign must refresh its /v1/models catalog")
	}
}

// TestHyperCatalog covers the Charm Hyper catalog invariants.
func TestHyperCatalog(t *testing.T) {
	models := hyperModels()
	if len(models) != 19 {
		t.Fatalf("hyper models = %d, want 19", len(models))
	}
	byID := map[string]*ai.Model{}
	for _, model := range models {
		if model.Provider != "hyper" {
			t.Errorf("provider = %q", model.Provider)
		}
		if model.API != ai.APIOpenAICompletions {
			t.Errorf("%s api = %q", model.ID, model.API)
		}
		if model.BaseURL != "https://hyper.charm.land/v1" {
			t.Errorf("%s baseUrl = %q", model.ID, model.BaseURL)
		}
		byID[model.ID] = model
	}
	flash := byID["glm-5.3-flash"]
	if flash == nil {
		t.Fatal("glm-5.3-flash missing")
	}
	if flash.ContextWindow != 1_048_576 || flash.MaxTokens != 131_072 {
		t.Fatalf("glm-5.3-flash limits = %d/%d", flash.ContextWindow, flash.MaxTokens)
	}
	if flash.Cost.Input != 0.16332 || flash.Cost.CacheRead != 0.031575 {
		t.Fatalf("glm-5.3-flash cost = %+v", flash.Cost)
	}
	if len(flash.Input) != 2 || flash.Input[1] != "image" {
		t.Fatalf("glm-5.3-flash input = %v", flash.Input)
	}
	// The effort vocabulary maps onto pi's thinking levels.
	if flash.ThinkingLevelMap[ai.ThinkLow] == nil || flash.ThinkingLevelMap[ai.ThinkMedium] != nil {
		t.Fatalf("glm-5.3-flash thinkingLevelMap = %+v", flash.ThinkingLevelMap)
	}
	if flash.Compat == nil || flash.Compat.OpenAICompletions == nil ||
		flash.Compat.OpenAICompletions.ThinkingFormat == nil ||
		*flash.Compat.OpenAICompletions.ThinkingFormat != "deepseek" {
		t.Fatalf("glm-5.3-flash compat = %+v", flash.Compat)
	}
}

// TestCommandCodeCatalog covers the Command Code catalog and exclusions.
func TestCommandCodeCatalog(t *testing.T) {
	models := commandCodeModels()
	if len(models) != 43 {
		t.Fatalf("commandcode models = %d, want 43", len(models))
	}
	byID := map[string]*ai.Model{}
	for _, model := range models {
		if commandCodeExcludedIDs[model.ID] {
			t.Errorf("%s must be excluded", model.ID)
		}
		if model.Provider != "commandcode" {
			t.Errorf("provider = %q", model.Provider)
		}
		// The current source catalog excludes every Claude model, so every
		// remaining model uses openai-completions at the published /v1 URL.
		if model.API != ai.APIOpenAICompletions || model.BaseURL != "https://api.commandcode.ai/provider/v1" {
			t.Errorf("%s routing = %s %s", model.ID, model.API, model.BaseURL)
		}
		byID[model.ID] = model
	}
	openai := byID["deepseek/deepseek-v4-pro"]
	if openai == nil {
		t.Fatal("deepseek/deepseek-v4-pro missing")
	}
	// Unavailable and dominated ids stay out.
	for _, id := range []string{"claude-sonnet-5", "zai-org/GLM-5.2-Fast", "Qwen/Qwen3.7-Flash", "moonshotai/Kimi-K2.6"} {
		if byID[id] != nil {
			t.Errorf("%s must be excluded", id)
		}
	}
	// Effort mapping: an entry with efforts keeps them.
	if openai.ThinkingLevelMap[ai.ThinkHigh] == nil {
		t.Fatalf("efforts map = %+v", openai.ThinkingLevelMap)
	}
}

// TestOpenDesignCatalog pins the compiled-in OpenDesign catalogue to the
// official client's cloud snapshot: every model is served over
// openai-completions at https://amr-link.open-design.ai/v1, not the stale
// Anthropic route. The context window is context_length (matching pi's
// opendesign extension catalog.ts, where deepseek-v4.1-flash-1214 is 1M), not
// the lower metadata.context_budget client budget; output uses output_budget.
func TestOpenDesignCatalog(t *testing.T) {
	rawModels, err := os.ReadFile("testdata/opendesign/models.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Data []struct {
			ID                  string `json:"id"`
			ContextLength       int64  `json:"context_length"`
			MaxCompletionTokens int64  `json:"max_completion_tokens"`
			SupportsReasoning   bool   `json:"supports_reasoning"`
			Architecture        struct {
				InputModalities []string `json:"input_modalities"`
			} `json:"architecture"`
			Metadata struct {
				ContextBudget int64 `json:"context_budget"`
				OutputBudget  int64 `json:"output_budget"`
			} `json:"metadata"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawModels, &catalog); err != nil {
		t.Fatal(err)
	}
	rawPrices, err := os.ReadFile("testdata/opendesign/prices.json")
	if err != nil {
		t.Fatal(err)
	}
	var prices struct {
		Data []struct {
			Model   string `json:"model"`
			Pricing struct {
				Input      float64 `json:"input"`
				Output     float64 `json:"output"`
				CacheRead  float64 `json:"cacheRead"`
				CacheWrite float64 `json:"cacheWrite"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawPrices, &prices); err != nil {
		t.Fatal(err)
	}
	rates := map[string]ai.ModelCostRates{}
	for _, entry := range prices.Data {
		rates[entry.Model] = ai.ModelCostRates{
			Input: entry.Pricing.Input, Output: entry.Pricing.Output,
			CacheRead: entry.Pricing.CacheRead, CacheWrite: entry.Pricing.CacheWrite,
		}
	}

	models := openDesignModels()
	if len(models) != len(catalog.Data) || len(models) != 19 {
		t.Fatalf("opendesign models = %d, want %d from the live snapshot", len(models), len(catalog.Data))
	}
	byID := map[string]*ai.Model{}
	for _, model := range models {
		if model.Provider != "opendesign" {
			t.Errorf("%s provider = %q", model.ID, model.Provider)
		}
		if model.Name != model.ID {
			t.Errorf("%s name = %q, want the official client's raw id", model.ID, model.Name)
		}
		if model.API != ai.APIOpenAICompletions || model.BaseURL != openDesignBaseURL {
			t.Errorf("%s routing = %s %s, want openai-completions %s", model.ID, model.API, model.BaseURL, openDesignBaseURL)
		}
		if model.Compat == nil || model.Compat.AnthropicMessages != nil {
			t.Errorf("%s compat = %+v, want OpenAI completions only", model.ID, model.Compat)
		}
		compat := ai.GetOpenAICompletionsCompat(model)
		if compat.SupportsStore || compat.SupportsDeveloperRole || compat.MaxTokensField != "max_tokens" {
			t.Errorf("%s compat = %+v, want no store/developer role and max_tokens", model.ID, compat)
		}
		if compat.SupportsReasoningEffort != model.Reasoning {
			t.Errorf("%s supportsReasoningEffort = %v, reasoning = %v", model.ID, compat.SupportsReasoningEffort, model.Reasoning)
		}
		if model.Headers["X-AMR-Client-Source"] != "standalone" || model.Headers["X-AMR-Request-Role"] != "primary" {
			t.Errorf("%s headers = %v, want the official client's AMR headers", model.ID, model.Headers)
		}
		byID[model.ID] = model
	}
	for _, entry := range catalog.Data {
		model := byID[entry.ID]
		if model == nil {
			t.Errorf("model %q missing", entry.ID)
			continue
		}
		wantContext := entry.ContextLength
		if wantContext <= 0 {
			wantContext = entry.Metadata.ContextBudget
		}
		wantMax := entry.Metadata.OutputBudget
		if wantMax <= 0 {
			wantMax = entry.MaxCompletionTokens
		}
		if wantMax <= 0 {
			wantMax = openDesignDefaultOutputTokens
		}
		if model.ContextWindow != wantContext || model.MaxTokens != wantMax {
			t.Errorf("%s limits = %d/%d, want %d/%d", entry.ID, model.ContextWindow, model.MaxTokens, wantContext, wantMax)
		}
		if model.Reasoning != entry.SupportsReasoning {
			t.Errorf("%s reasoning = %v, want %v", entry.ID, model.Reasoning, entry.SupportsReasoning)
		}
		wantInput := []string{"text"}
		if slices.Contains(entry.Architecture.InputModalities, "image") {
			wantInput = append(wantInput, "image")
		}
		if !slices.Equal(model.Input, wantInput) {
			t.Errorf("%s input = %v, want %v", entry.ID, model.Input, wantInput)
		}
		wantCost := rates[entry.ID]
		if model.Cost.ModelCostRates != wantCost {
			t.Errorf("%s cost = %+v, want %+v", entry.ID, model.Cost.ModelCostRates, wantCost)
		}
	}
	for id := range byID {
		found := false
		for _, entry := range catalog.Data {
			if entry.ID == id {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("model %q has no live snapshot entry", id)
		}
	}

	flash := byID["deepseek-v4.1-flash"]
	if flash == nil || flash.ContextWindow != 1_048_000 || flash.MaxTokens != 128_000 {
		t.Fatalf("deepseek-v4.1-flash = %+v", flash)
	}
	if !slices.Equal(ai.GetSupportedThinkingLevels(flash), []ai.ModelThinkingLevel{ai.ThinkLow, ai.ThinkHigh, ai.ThinkMax}) {
		t.Fatalf("deepseek-v4.1-flash thinking levels = %v", ai.GetSupportedThinkingLevels(flash))
	}
	gpt := byID["gpt-6-luna"]
	if gpt == nil || !slices.Equal(ai.GetSupportedThinkingLevels(gpt), []ai.ModelThinkingLevel{ai.ThinkLow, ai.ThinkMedium, ai.ThinkHigh, ai.ThinkXHigh, ai.ThinkMax}) {
		t.Fatalf("gpt-6-luna thinking levels = %v", ai.GetSupportedThinkingLevels(gpt))
	}
	flash1214 := byID["deepseek-v4.1-flash-1214"]
	if flash1214 == nil || flash1214.ContextWindow != 1_048_000 || flash1214.MaxTokens != 32_000 {
		t.Fatalf("deepseek-v4.1-flash-1214 = %+v", flash1214)
	}
	claude := byID["claude-haiku-5.5"]
	if claude == nil || claude.API != ai.APIOpenAICompletions || claude.ContextWindow != 1_000_000 || claude.MaxTokens != 128_000 {
		t.Fatalf("claude-haiku-5.5 = %+v", claude)
	}
	magi := byID["magi-2"]
	if magi == nil || magi.ContextWindow != 0 || magi.MaxTokens != 128_000 || magi.Reasoning {
		t.Fatalf("magi-2 = %+v", magi)
	}
	if !slices.Equal(ai.GetSupportedThinkingLevels(magi), []ai.ModelThinkingLevel{ai.ThinkOff}) {
		t.Fatalf("magi-2 thinking levels = %v", ai.GetSupportedThinkingLevels(magi))
	}
}

// TestOpenDesignModelsFetchFromCloud checks the runtime refresh that mirrors
// the official client's GET https://amr-link.open-design.ai/v1/models.
func TestOpenDesignModelsFetchFromCloud(t *testing.T) {
	fixture, err := os.ReadFile("testdata/opendesign/models.json")
	if err != nil {
		t.Fatal(err)
	}
	newRefresh := func(baseURL string) *ai.RefreshModelsContext {
		return &ai.RefreshModelsContext{
			Credential:   &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "test-key"}},
			BaseURL:      baseURL,
			AllowNetwork: true,
			Ctx:          context.Background(),
			Publish:      func(ai.ModelsPublication) bool { return true },
		}
	}
	t.Run("snapshot matches compiled catalogue", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
				t.Errorf("request = %s %s, want GET /v1/models", r.Method, r.URL.Path)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
				t.Errorf("Authorization = %q", got)
			}
			if got := r.Header.Get("X-AMR-Client-Source"); got != "standalone" {
				t.Errorf("X-AMR-Client-Source = %q", got)
			}
			if got := r.Header.Get("X-AMR-Request-Role"); got != "primary" {
				t.Errorf("X-AMR-Request-Role = %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(fixture)
		}))
		defer server.Close()
		got, err := fetchOpenDesignModels(newRefresh(server.URL + "/v1"))
		if err != nil {
			t.Fatal(err)
		}
		gotJSON, err := ai.MarshalJSON(got)
		if err != nil {
			t.Fatal(err)
		}
		wantJSON, err := ai.MarshalJSON(openDesignModels())
		if err != nil {
			t.Fatal(err)
		}
		if string(gotJSON) != string(wantJSON) {
			t.Fatalf("fetched catalogue differs from the compiled snapshot:\ngot  %s\nwant %s", gotJSON, wantJSON)
		}
	})
	t.Run("stored overlay does not restore stale limits", func(t *testing.T) {
		provider := OpenDesignProvider()
		stale := &ai.ModelsStoreEntry{
			CheckedAt: new(int64(1)),
			Models: []*ai.Model{{
				ID: "deepseek-v4.1-flash-1214", Name: "deepseek-v4.1-flash-1214",
				API: ai.APIOpenAICompletions, Provider: "opendesign", BaseURL: openDesignBaseURL,
				ContextWindow: 232_000, MaxTokens: 32_000, Input: []string{"text", "image"},
			}},
		}
		if err := provider.RefreshModels(&ai.RefreshModelsContext{
			Stored:       stale,
			AllowNetwork: false,
			Ctx:          context.Background(),
			Publish: func(publication ai.ModelsPublication) bool {
				if publication.Update != nil {
					publication.Update()
				}
				return true
			},
		}); err != nil {
			t.Fatal(err)
		}
		var got *ai.Model
		for _, model := range provider.GetModels() {
			if model.ID == "deepseek-v4.1-flash-1214" {
				got = model
				break
			}
		}
		if got == nil || got.ContextWindow != 1_048_000 {
			t.Fatalf("restored stale catalog = %+v, want compiled 1M context window", got)
		}
	})
	t.Run("live context lengths and new models update the catalogue", func(t *testing.T) {
		body := `{"object":"list","data":[` +
			`{"id":"deepseek-v4.1-flash-1214","context_length":1048000,"max_completion_tokens":32000,"supports_reasoning":true,"architecture":{"input_modalities":["text","image"]},"metadata":{"context_budget":240000,"output_budget":40000}},` +
			`{"id":"new-model","context_length":100000,"supports_reasoning":false,"architecture":{"input_modalities":["text"]},"metadata":{}}` +
			`]}`
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}))
		defer server.Close()
		got, err := fetchOpenDesignModels(newRefresh(server.URL + "/v1"))
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 {
			t.Fatalf("fetched %d models, want 2", len(got))
		}
		updated := got[0]
		if updated.ID != "deepseek-v4.1-flash-1214" || updated.ContextWindow != 1_048_000 || updated.MaxTokens != 40_000 {
			t.Fatalf("updated = %+v", updated)
		}
		if updated.Cost.ModelCostRates != (ai.ModelCostRates{Input: 0.3, Output: 1.2, CacheRead: 0.006}) {
			t.Fatalf("updated cost = %+v", updated.Cost.ModelCostRates)
		}
		fresh := got[1]
		if fresh.ID != "new-model" || fresh.ContextWindow != 100_000 || fresh.MaxTokens != openDesignDefaultOutputTokens || fresh.Reasoning {
			t.Fatalf("new model = %+v", fresh)
		}
		if fresh.Cost.ModelCostRates != (ai.ModelCostRates{}) {
			t.Fatalf("new model cost = %+v", fresh.Cost.ModelCostRates)
		}
		if fresh.Headers["X-AMR-Request-Role"] != "primary" || fresh.API != ai.APIOpenAICompletions || fresh.BaseURL != openDesignBaseURL {
			t.Fatalf("new model routing/headers = %+v", fresh)
		}
	})
	t.Run("error status fails the refresh", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "bad key", http.StatusUnauthorized)
		}))
		defer server.Close()
		if _, err := fetchOpenDesignModels(newRefresh(server.URL + "/v1")); err == nil {
			t.Fatal("expected an error for status 401")
		}
	})
}

// Ground truth: ~/.pi/agent/extensions/providers/{hyper,commandcode,opendesign}
// catalog.ts (the sources this file ports). They build models from
// a compact record whose compat object names only the fields that differ from
// detection:
//
//   - hyper's COMPAT_REASONING/COMPAT_NOREASON set supportsStore,
//     supportsReasoningEffort, thinkingFormat "deepseek" and maxTokensField,
//     and omit supportsDeveloperRole, so upstream's detectCompat applies. Since
//     v1.6.0 detection turns the developer role on only for OpenAI's own API
//     (#10741), and this provider's base URL is not it, the role stays off.
//   - commandcode's COMPAT_OPENAI_* set supportsStore, supportsDeveloperRole,
//     supportsReasoningEffort and maxTokensField, and omit thinkingFormat, so
//     detection applies: its base URL matches none of the special cases and
//     the format stays "openai".
//
// A compat field the extension leaves out must therefore stay out of the model,
// or the request body diverges from what the extension sends.
func TestExtensionProviderCompatMatchesTheExtensionCatalog(t *testing.T) {
	hyper := HyperProvider()
	for _, model := range hyper.GetModels() {
		compat := ai.GetOpenAICompletionsCompat(model)
		if compat.SupportsDeveloperRole {
			t.Errorf("%s: supportsDeveloperRole = true; the extension omits it and detection keeps it off outside api.openai.com", model.ID)
		}
		if compat.ThinkingFormat != "deepseek" {
			t.Errorf("%s: thinkingFormat = %q; the extension sets deepseek", model.ID, compat.ThinkingFormat)
		}
		if compat.SupportsStore {
			t.Errorf("%s: supportsStore = true; the extension sets false", model.ID)
		}
		if compat.MaxTokensField != "max_tokens" {
			t.Errorf("%s: maxTokensField = %q; the extension sets max_tokens", model.ID, compat.MaxTokensField)
		}
	}
	commandCode := CommandCodeProvider()
	for _, model := range commandCode.GetModels() {
		if model.API != ai.APIOpenAICompletions {
			continue
		}
		compat := ai.GetOpenAICompletionsCompat(model)
		if compat.ThinkingFormat != "openai" {
			t.Errorf("%s: thinkingFormat = %q; the extension omits it and detection keeps openai", model.ID, compat.ThinkingFormat)
		}
		if compat.SupportsDeveloperRole {
			t.Errorf("%s: supportsDeveloperRole = true; the extension sets false", model.ID)
		}
	}
	openDesign := OpenDesignProvider()
	for _, model := range openDesign.GetModels() {
		if model.API != ai.APIOpenAICompletions {
			t.Errorf("%s: api = %q; the official client uses openai-compatible for every model", model.ID, model.API)
		}
		compat := ai.GetOpenAICompletionsCompat(model)
		if compat.ThinkingFormat != "openai" {
			t.Errorf("%s: thinkingFormat = %q; detection keeps openai", model.ID, compat.ThinkingFormat)
		}
		if compat.SupportsStore || compat.SupportsDeveloperRole || compat.SupportsReasoningEffort != model.Reasoning || compat.MaxTokensField != "max_tokens" {
			t.Errorf("%s: compat = %+v; want store/developerRole off, reasoningEffort=%v and max_tokens", model.ID, compat, model.Reasoning)
		}
	}
}

// extensionCatalogEntry is one record of the extension's compact catalogue
// (~/.pi/agent/extensions/providers/{hyper,commandcode,opendesign}/catalog.ts).
type extensionCatalogEntry struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	Reasoning     bool           `json:"reasoning"`
	Vision        bool           `json:"vision"`
	Efforts       []string       `json:"efforts"`
	Cost          map[string]any `json:"cost"`
	ContextWindow int64          `json:"contextWindow"`
	MaxTokens     int64          `json:"maxTokens"`
}

func extensionCatalogRate(cost map[string]any, key string) float64 {
	if value, ok := cost[key].(float64); ok {
		return value
	}
	return -1
}

// TestExtensionCatalogMatchesTheSources pins both ported extension catalogues
// against the extension sources they were translated from, rather than against
// the pinned ./pi. The fixture holds the extracted CATALOG arrays and the
// UNAVAILABLE_IDS/DOMINATED_IDS union; the generators are recorded in
// testdata/extensions/README.md.
func TestExtensionCatalogMatchesTheSources(t *testing.T) {
	raw, err := os.ReadFile("testdata/extensions/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Catalogs map[string][]extensionCatalogEntry `json:"catalogs"`
		Excluded []string                           `json:"excluded"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	excluded := map[string]bool{}
	for _, id := range fixture.Excluded {
		excluded[id] = true
	}

	check := func(label string, want []extensionCatalogEntry, got []*ai.Model, skipExcluded bool) {
		wantByID := map[string]extensionCatalogEntry{}
		for _, entry := range want {
			if skipExcluded && excluded[entry.ID] {
				continue
			}
			wantByID[entry.ID] = entry
		}
		gotByID := map[string]*ai.Model{}
		for _, model := range got {
			gotByID[model.ID] = model
		}
		for id, entry := range wantByID {
			model := gotByID[id]
			if model == nil {
				t.Errorf("%s: model %q missing", label, id)
				continue
			}
			if model.Name != entry.Name || model.Reasoning != entry.Reasoning {
				t.Errorf("%s %q: name/reasoning = %q/%v, want %q/%v",
					label, id, model.Name, model.Reasoning, entry.Name, entry.Reasoning)
			}
			wantVision := 1
			if entry.Vision {
				wantVision = 2
			}
			if model.ContextWindow != entry.ContextWindow || model.MaxTokens != entry.MaxTokens || len(model.Input) != wantVision {
				t.Errorf("%s %q: window=%d maxTokens=%d input=%v, want %d/%d/%d modalities",
					label, id, model.ContextWindow, model.MaxTokens, model.Input,
					entry.ContextWindow, entry.MaxTokens, wantVision)
			}
			rates := model.Cost.ModelCostRates
			for _, pair := range []struct {
				name string
				got  float64
			}{{"input", rates.Input}, {"output", rates.Output}, {"cacheRead", rates.CacheRead}, {"cacheWrite", rates.CacheWrite}} {
				if want := extensionCatalogRate(entry.Cost, pair.name); pair.got != want {
					t.Errorf("%s %q: cost.%s = %v, want %v", label, id, pair.name, pair.got, want)
				}
			}
			if !entry.Reasoning {
				continue
			}
			// toModel maps each supported effort to itself and every other level
			// to null.
			for _, level := range []ai.ThinkingLevel{ai.ThinkOff, ai.ThinkMinimal, ai.ThinkLow, ai.ThinkMedium, ai.ThinkHigh, ai.ThinkXHigh, ai.ThinkMax} {
				var want *string
				for _, effort := range entry.Efforts {
					if effort == string(level) {
						value := string(level)
						want = &value
					}
				}
				got := model.ThinkingLevelMap[level]
				if (got == nil) != (want == nil) || (got != nil && want != nil && *got != *want) {
					t.Errorf("%s %q: thinkingLevelMap.%s = %v, want %v", label, id, level, got, want)
				}
			}
		}
		for id := range gotByID {
			if _, ok := wantByID[id]; !ok {
				t.Errorf("%s: model %q has no source entry", label, id)
			}
		}
	}
	check("hyper", fixture.Catalogs["hyper"], hyperModels(), false)
	check("commandcode", fixture.Catalogs["commandcode"], commandCodeModels(), true)

	// EXCLUDED_IDS is UNAVAILABLE_IDS plus DOMINATED_IDS, and nothing else.
	for id := range commandCodeExcludedIDs {
		if !excluded[id] {
			t.Errorf("commandCodeExcludedIDs lists %q, absent from the sources", id)
		}
	}
	for _, id := range fixture.Excluded {
		if !commandCodeExcludedIDs[id] {
			t.Errorf("the sources exclude %q, missing from commandCodeExcludedIDs", id)
		}
	}
}
