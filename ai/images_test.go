package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
)

// Tests for image-models.ts and api/openrouter-images.ts.

type captureImagesOptions struct{ apiKey string }

func (capture *captureImagesOptions) GenerateImages(_ *ImagesModel, _ ImagesContext, options *ImagesOptions) *AssistantImages {
	capture.apiKey = options.APIKey
	return &AssistantImages{}
}

type captureImagesRequest struct {
	model   *ImagesModel
	options *ImagesOptions
}

func (capture *captureImagesRequest) GenerateImages(model *ImagesModel, _ ImagesContext, options *ImagesOptions) *AssistantImages {
	capture.model = model
	copied := *options
	capture.options = &copied
	return &AssistantImages{}
}

func TestImagesModelsPreservesExplicitEmptyAPIKey(t *testing.T) {
	model := &ImagesModel{ID: "image", Provider: "provider", API: KnownImagesApiOpenRouter}
	capture := &captureImagesOptions{}
	registry := CreateImagesModels(&CreateModelsOptions{Credentials: staticCredentialStore("provider", "stored-key"), AuthContext: &fakeAuthContext{env: map[string]string{"IMAGE_KEY": "ambient-key"}}})
	registry.SetProvider(CreateImagesProvider(ImageProviderOptions{
		ID: "provider", Models: []*ImagesModel{model},
		Auth: ProviderAuth{APIKey: EnvApiKeyAuth("key", []string{"IMAGE_KEY"})}, API: capture,
	}))
	registry.GenerateImages(model, ImagesContext{}, &ImagesOptions{APIKey: "", APIKeySet: true})
	if capture.apiKey != "" {
		t.Fatalf("provider received API key %q, want explicit empty override", capture.apiKey)
	}
}

func TestImageCatalog(t *testing.T) {
	if err := ImageCatalogError(); err != nil {
		t.Fatalf("catalog error: %v", err)
	}
	providers := GetBuiltinImageProviders()
	// pi v1.7.0 lists Radius image models (pi-image API) in the catalog too; pier
	// ships no pi-image implementation (D872: codemode is out of scope).
	if len(providers) != 2 || providers[0] != "openrouter" || providers[1] != "radius" {
		t.Fatalf("providers = %#v", providers)
	}
	models := GetBuiltinImageModels("openrouter")
	if len(models) == 0 {
		t.Fatal("no image models")
	}
	model := models[0]
	if model.API != KnownImagesApiOpenRouter || model.Provider != "openrouter" ||
		model.BaseURL == "" || len(model.Input) == 0 || len(model.Output) == 0 {
		t.Fatalf("model = %+v", model)
	}
	if found := GetBuiltinImageModel("openrouter", model.ID); found == nil || found.ID != model.ID {
		t.Fatalf("lookup = %+v", found)
	}
	if GetBuiltinImageModel("openrouter", "missing") != nil {
		t.Fatal("unknown models must be nil")
	}
	if models := GetBuiltinImageModels("unknown"); models != nil {
		t.Fatalf("models = %+v", models)
	}
}

func TestImagesModelsRegistry(t *testing.T) {
	registry := CreateImagesModels(nil)
	static := CreateImagesProvider(ImageProviderOptions{
		ID: "static", Models: []*ImagesModel{{ID: "m1", Provider: "static", API: KnownImagesApiOpenRouter}},
		Auth: ProviderAuth{APIKey: EnvApiKeyAuth("Static key", []string{"STATIC_KEY"})},
		API:  OpenRouterImages{},
	})
	registry.SetProvider(static)
	if got := registry.GetProvider("static"); got == nil || got.Name != "static" {
		t.Fatalf("provider = %+v", got)
	}
	if len(registry.GetProviders()) != 1 {
		t.Fatalf("providers = %+v", registry.GetProviders())
	}
	if models := registry.GetModels("static"); len(models) != 1 {
		t.Fatalf("models = %+v", models)
	}
	if model := registry.GetModel("static", "m1"); model == nil {
		t.Fatal("model lookup failed")
	}
	if models := registry.GetModels("unknown"); len(models) != 0 {
		t.Fatalf("models = %+v", models)
	}
	// An empty provider id lists every registered provider's models.
	if models := registry.GetModels(""); len(models) != 1 {
		t.Fatalf("models = %+v", models)
	}
	registry.DeleteProvider("static")
	if registry.GetProvider("static") != nil {
		t.Fatal("delete failed")
	}
	registry.SetProvider(static)
	registry.ClearProviders()
	if len(registry.GetProviders()) != 0 {
		t.Fatal("clear failed")
	}
}

func TestImagesModelsRefresh(t *testing.T) {
	// A static provider refreshes as a no-op.
	registry := CreateImagesModels(nil)
	registry.SetProvider(CreateImagesProvider(ImageProviderOptions{
		ID: "static", Models: []*ImagesModel{}, API: OpenRouterImages{},
	}))
	if err := registry.Refresh("static"); err != nil {
		t.Fatal(err)
	}

	// A dynamic provider stores the refreshed list; concurrent calls share one
	// in-flight fetch.
	calls := 0
	dynamic := CreateImagesProvider(ImageProviderOptions{
		ID: "dynamic",
		RefreshModels: func() ([]*ImagesModel, error) {
			calls++
			return []*ImagesModel{{ID: "fresh", Provider: "dynamic", API: KnownImagesApiOpenRouter}}, nil
		},
		API: OpenRouterImages{},
	})
	if len(dynamic.GetModels()) != 0 {
		t.Fatal("a dynamic provider starts empty")
	}
	if err := dynamic.RefreshModels(); err != nil {
		t.Fatal(err)
	}
	if models := dynamic.GetModels(); len(models) != 1 || models[0].ID != "fresh" {
		t.Fatalf("models = %+v", models)
	}

	// A refresh failure keeps the previous list and surfaces as model_source.
	failing := CreateImagesProvider(ImageProviderOptions{
		ID: "failing",
		RefreshModels: func() ([]*ImagesModel, error) {
			return nil, errors.New("network down")
		},
		API: OpenRouterImages{},
	})
	failingRegistry := CreateImagesModels(nil)
	failingRegistry.SetProvider(failing)
	err := failingRegistry.Refresh("failing")
	var modelsErr *ModelsError
	if err == nil || !asModelsError(err, &modelsErr) || modelsErr.Code != "model_source" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(modelsErr.Error(), "Model refresh failed for failing") {
		t.Fatalf("err = %v", modelsErr)
	}
	// The all-providers refresh never fails.
	if err := failingRegistry.Refresh(""); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestImagesModelsGenerateImagesAuth(t *testing.T) {
	var captured *http.Request
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		captured = request
		raw, _ := io.ReadAll(request.Body)
		_ = json.Unmarshal(raw, &payload)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"id":"resp-1","choices":[{"message":{"content":"here you go","images":[{"image_url":"data:image/png;base64,QUJD"},{"image_url":{"url":"https://example.com/remote.png"}}]}}],"usage":{"prompt_tokens":100,"completion_tokens":200,"prompt_tokens_details":{"cached_tokens":30,"cache_write_tokens":10}}}`))
	}))
	defer server.Close()

	model := &ImagesModel{
		ID: "flux", Name: "FLUX", API: KnownImagesApiOpenRouterChat, Provider: "openrouter",
		BaseURL: server.URL, Input: []string{"text", "image"}, Output: []string{"image", "text"},
		Cost: ModelCost{Input: 1000000, Output: 2000000, CacheRead: 500000, CacheWrite: 2000000},
	}
	registry := CreateImagesModels(&CreateModelsOptions{Credentials: staticCredentialStore("openrouter", "stored-key")})
	registry.SetProvider(CreateImagesProvider(ImageProviderOptions{
		ID: "openrouter", Models: []*ImagesModel{model},
		Auth: ProviderAuth{APIKey: EnvApiKeyAuth("OpenRouter API key", []string{"OPENROUTER_API_KEY"})},
		API:  OpenRouterChatImages{},
	}))

	result := registry.GenerateImages(model, ImagesContext{Input: []ImagesInputContent{
		TextContent{Text: "a cat"},
		ImageContent{MimeType: "image/png", Data: "QUJD"},
	}}, nil)
	if result.StopReason != ImagesStopStop {
		t.Fatalf("result = %+v", result)
	}
	// Text plus the base64 data URL image; the remote URL is skipped.
	if len(result.Output) != 2 {
		t.Fatalf("output = %+v", result.Output)
	}
	if text, ok := result.Output[0].(TextContent); !ok || text.Text != "here you go" {
		t.Fatalf("output = %+v", result.Output[0])
	}
	if image, ok := result.Output[1].(ImageContent); !ok || image.MimeType != "image/png" || image.Data != "QUJD" {
		t.Fatalf("output = %+v", result.Output[1])
	}
	if result.ResponseID == nil || *result.ResponseID != "resp-1" {
		t.Fatalf("result = %+v", result)
	}
	// Usage separates cache write from cache read, and cost uses the model
	// pricing (per million tokens).
	if result.Usage == nil {
		t.Fatal("usage missing")
	}
	if result.Usage.Input != 70 || result.Usage.CacheRead != 20 || result.Usage.CacheWrite != 10 ||
		result.Usage.Output != 200 || result.Usage.TotalTokens != 300 {
		t.Fatalf("usage = %+v", result.Usage)
	}
	if result.Usage.Cost.Input != 70 || result.Usage.Cost.Output != 400 || result.Usage.Cost.CacheRead != 10 ||
		result.Usage.Cost.CacheWrite != 20 {
		t.Fatalf("cost = %+v", result.Usage.Cost)
	}
	if result.Usage.Cost.Total != result.Usage.Cost.Input+result.Usage.Cost.Output+result.Usage.Cost.CacheRead+result.Usage.Cost.CacheWrite {
		t.Fatalf("cost total = %+v", result.Usage.Cost)
	}

	// The stored credential's key is used and the request carries the protocol.
	if captured.Header.Get("Authorization") != "Bearer stored-key" {
		t.Fatalf("authorization = %q", captured.Header.Get("Authorization"))
	}
	if !strings.HasSuffix(captured.URL.Path, "/chat/completions") {
		t.Fatalf("path = %s", captured.URL.Path)
	}
	modalities, _ := payload["modalities"].([]any)
	if len(modalities) != 2 || modalities[0] != "image" || modalities[1] != "text" {
		t.Fatalf("modalities = %#v", payload["modalities"])
	}
	messages, _ := payload["messages"].([]any)
	if len(messages) != 1 {
		t.Fatalf("messages = %#v", payload["messages"])
	}
	message, _ := messages[0].(map[string]any)
	content, _ := message["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("content = %#v", content)
	}
	if part, ok := content[1].(map[string]any); !ok || part["type"] != "image_url" {
		t.Fatalf("content = %#v", content[1])
	}
	if payload["stream"] != false || payload["model"] != "flux" {
		t.Fatalf("payload = %#v", payload)
	}
}

func TestImagesModelsGenerateImagesErrors(t *testing.T) {
	model := &ImagesModel{ID: "flux", API: KnownImagesApiOpenRouterChat, Provider: "openrouter",
		BaseURL: "https://example.invalid", Output: []string{"image"}}

	// An unknown provider is reported as an error result, not a panic.
	registry := CreateImagesModels(nil)
	result := registry.GenerateImages(model, ImagesContext{}, nil)
	if result.StopReason != ImagesStopError || result.ErrorMessage == nil ||
		*result.ErrorMessage != "Unknown provider: openrouter" {
		t.Fatalf("result = %+v", result)
	}

	// A missing API key is reported by the API implementation.
	registry.SetProvider(CreateImagesProvider(ImageProviderOptions{ID: "openrouter", API: OpenRouterChatImages{}}))
	result = registry.GenerateImages(model, ImagesContext{}, nil)
	if result.StopReason != ImagesStopError || result.ErrorMessage == nil ||
		!strings.Contains(*result.ErrorMessage, "No API key for provider: openrouter") {
		t.Fatalf("result = %+v", result)
	}

	// An HTTP failure is reported with the provider error message.
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = writer.Write([]byte(`{"error":{"message":"bad key"}}`))
	}))
	defer server.Close()
	failing := *model
	failing.BaseURL = server.URL
	result = registry.GenerateImages(&failing, ImagesContext{}, &ImagesOptions{APIKey: "key"})
	if result.StopReason != ImagesStopError || result.ErrorMessage == nil ||
		!strings.Contains(*result.ErrorMessage, "401") {
		t.Fatalf("result = %+v", result)
	}

	// An aborted request is reported as aborted.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result = registry.GenerateImages(&failing, ImagesContext{}, &ImagesOptions{
		APIKey: "key", Ctx: ctx,
	})
	if result.StopReason != ImagesStopAborted {
		t.Fatalf("result = %+v", result)
	}
}

func TestOpenRouterImagesProviderFactory(t *testing.T) {
	provider := OpenRouterImagesProvider()
	if provider.ID != "openrouter" || provider.Name != "OpenRouter" {
		t.Fatalf("provider = %+v", provider)
	}
	if provider.Auth.APIKey == nil || provider.Auth.OAuth == nil {
		t.Fatalf("auth = %+v", provider.Auth)
	}
	if len(provider.GetModels()) == 0 {
		t.Fatal("no catalog models")
	}
	registry := BuiltinImagesModels(CreateImagesModels(nil))
	if len(registry.GetProviders()) != 1 || registry.GetProvider("openrouter") == nil {
		t.Fatalf("providers = %+v", registry.GetProviders())
	}
}

// pi v1.10.0 (23b38e60d), api/openrouter-images.ts and
// api/openrouter-chat-images.ts both build their parameters before
// postJsonRequest checks the API key, and a provider without an implementation
// for model.api reports a missing-image-api result.
func TestOpenRouterImagesProviderValidatesBeforeAuthAndDispatches(t *testing.T) {
	provider := OpenRouterImagesProvider()
	model := &ImagesModel{ID: "m", Provider: "openrouter", API: KnownImagesApiOpenRouter, BaseURL: "https://example.invalid"}
	result := provider.GenerateImages(model, ImagesContext{Input: []ImagesInputContent{
		ImageContent{MimeType: "image/png", Data: "QUJD"},
	}}, nil)
	if result.StopReason != ImagesStopError || result.ErrorMessage == nil ||
		*result.ErrorMessage != "Image generation request requires a text prompt" {
		t.Fatalf("prompt validation result = %+v", result)
	}
	result = provider.GenerateImages(model, ImagesContext{Input: []ImagesInputContent{TextContent{Text: "cat"}}}, nil)
	if result.StopReason != ImagesStopError || result.ErrorMessage == nil ||
		*result.ErrorMessage != "No API key for provider: openrouter" {
		t.Fatalf("missing key result = %+v", result)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result = provider.GenerateImages(model, ImagesContext{Input: []ImagesInputContent{TextContent{Text: "cat"}}},
		&ImagesOptions{Ctx: ctx})
	if result.StopReason != ImagesStopAborted {
		t.Fatalf("aborted result = %+v", result)
	}
	missing := provider.GenerateImages(&ImagesModel{ID: "m", Provider: "openrouter", API: "other"}, ImagesContext{}, nil)
	if missing.StopReason != ImagesStopError || missing.ErrorMessage == nil ||
		*missing.ErrorMessage != `Provider openrouter has no image generation implementation for "other"` {
		t.Fatalf("missing api result = %+v", missing)
	}
	encoded, err := MarshalJSON(missing)
	if err != nil {
		t.Fatal(err)
	}
	if want := `"stopReason":"error","errorMessage":"Provider openrouter has no image generation implementation for \"other\"","timestamp":`; !strings.Contains(string(encoded), want) {
		t.Fatalf("wrapper error order = %s", encoded)
	}
}

// pi v1.10.0 (23b38e60d), api/openrouter-images.ts and
// api/openrouter-chat-images.ts resolve the endpoint under the base URL after
// stripping trailing slashes.
func TestOpenRouterImagesEndpointTrailingSlash(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"QUJD","media_type":"image/png"}],"choices":[{"message":{"images":[{"image_url":"data:image/png;base64,QUJD"}]}}]}`))
	}))
	defer server.Close()
	model := &ImagesModel{ID: "m", Provider: "openrouter", API: KnownImagesApiOpenRouter,
		BaseURL: server.URL + "/api/v1///", Output: []string{"image"}}
	result := (OpenRouterImages{}).GenerateImages(model, ImagesContext{Input: []ImagesInputContent{
		TextContent{Text: "cat"},
	}}, &ImagesOptions{APIKey: "k"})
	if result.StopReason != ImagesStopStop {
		t.Fatalf("images result = %+v", result)
	}
	model.API = KnownImagesApiOpenRouterChat
	result = (OpenRouterChatImages{}).GenerateImages(model, ImagesContext{Input: []ImagesInputContent{
		TextContent{Text: "cat"},
	}}, &ImagesOptions{APIKey: "k"})
	if result.StopReason != ImagesStopStop {
		t.Fatalf("chat images result = %+v", result)
	}
	if !slices.Equal(paths, []string{"/api/v1/images", "/api/v1/chat/completions"}) {
		t.Fatalf("paths = %v", paths)
	}
}

// staticCredentialStore wraps the in-memory store with one stored credential.
func staticCredentialStore(providerID, key string) CredentialStore {
	store := NewInMemoryCredentialStore()
	_, _ = store.Modify(context.Background(), providerID, func(*Credential) (*Credential, error) {
		return &Credential{Type: CredentialAPIKey, APIKey: &ApiKeyCredential{Key: key}}, nil
	})
	return store
}

// The image catalog comes from the same pi v1.5.0 generator output as the chat
// catalog (packages/ai/src/providers/data, IMAGE_MODELS entries). pi v1.10.0
// (23b38e60d) splits OpenRouter models across the /images and legacy
// chat-images APIs, so every entry must carry one of the two known APIs and
// both APIs must be represented.
func TestImageCatalogCarriesTheV150Refresh(t *testing.T) {
	model := GetBuiltinImageModel("openrouter", "sourceful/riverflow-v2.6-pro")
	if model == nil {
		t.Fatal("riverflow-v2.6-pro missing from the image catalog")
	}
	if model.Provider != "openrouter" || model.Name == "" {
		t.Fatalf("model = %+v", model)
	}
	if flux := GetBuiltinImageModel("openrouter", "black-forest-labs/flux-3-image"); flux == nil {
		t.Fatal("flux-3-image missing from the image catalog")
	}
	seen := map[string]int{}
	for _, candidate := range GetBuiltinImageModels("openrouter") {
		if candidate.Provider != "openrouter" ||
			(candidate.API != KnownImagesApiOpenRouter && candidate.API != KnownImagesApiOpenRouterChat) {
			t.Fatalf("entry %q = provider %q api %q", candidate.ID, candidate.Provider, candidate.API)
		}
		seen[candidate.API]++
	}
	if seen[KnownImagesApiOpenRouter] == 0 || seen[KnownImagesApiOpenRouterChat] == 0 {
		t.Fatalf("image APIs = %v, want both /images and chat-images models", seen)
	}
}

// D483: the image registry lists providers sorted by id, like the chat
// registry, because a Go map has no insertion order. The reference returns
// Array.from(this.providers.values()), i.e. registration order
// (image-models.ts getProviders).
func TestImagesModelsGetProvidersSortedByID(t *testing.T) {
	registry := CreateImagesModels(nil)
	ids := []string{"zhipu", "openai", "anthropic", "openrouter", "google", "qwen", "xai", "mistral",
		"deepseek", "moonshot", "alibaba", "baidu", "tencent", "nvidia", "cohere", "perplexity"}
	for _, id := range ids {
		registry.SetProvider(CreateImagesProvider(ImageProviderOptions{ID: id}))
	}
	providers := registry.GetProviders()
	if len(providers) != len(ids) {
		t.Fatalf("providers = %d, want %d", len(providers), len(ids))
	}
	for index := 1; index < len(providers); index++ {
		if providers[index-1].ID > providers[index].ID {
			t.Fatalf("providers out of order at %d: %q before %q", index, providers[index-1].ID, providers[index].ID)
		}
	}
}

// pi v1.5.2 (b4afdddf) utils/model-operations.ts imageErrorResult builds its
// result as a fresh literal with errorMessage before timestamp, while
// api/openrouter-images.ts mutates output.errorMessage after the literal that
// already carries timestamp. The wrapper's synthetic errors therefore order
// errorMessage before timestamp; a provider error keeps it last.
func TestImagesErrorResultKeyOrder(t *testing.T) {
	registry := CreateImagesModels(nil)
	result := registry.GenerateImages(&ImagesModel{ID: "image-1", Provider: "ghost", API: KnownImagesApiOpenRouter}, ImagesContext{}, nil)
	if result.StopReason != ImagesStopError || result.ErrorMessage == nil {
		t.Fatalf("result = %+v", result)
	}
	encoded, err := MarshalJSON(result)
	if err != nil {
		t.Fatal(err)
	}
	prefix := `{"api":"openrouter-images","provider":"ghost","model":"image-1","output":[],"stopReason":"error","errorMessage":"Unknown provider: ghost","timestamp":`
	if !strings.HasPrefix(string(encoded), prefix) {
		t.Fatalf("wrapper error order = %s", encoded)
	}

	// A provider error keeps timestamp before errorMessage.
	message := "boom"
	failed := &AssistantImages{
		API: KnownImagesApiOpenRouter, Provider: "ghost", Model: "image-1",
		Output: []ImagesOutputContent{}, StopReason: ImagesStopError,
		ErrorMessage: &message, Timestamp: 1,
	}
	encoded, err = MarshalJSON(failed)
	if err != nil {
		t.Fatal(err)
	}
	if want := `"stopReason":"error","timestamp":1,"errorMessage":"boom"}`; !strings.HasSuffix(string(encoded), want) {
		t.Fatalf("provider error order = %s", encoded)
	}
}

// pi v1.4.0 (4a080252), models.ts createProvider's refreshModels awaits
// fetchModels and propagates its failure. The retained Go image-provider
// wrapper coalesces refresh calls: every waiter must observe that failure.
func TestImagesProviderSharesRefreshFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		failure := errors.New("catalog unavailable")
		calls := 0
		provider := CreateImagesProvider(ImageProviderOptions{
			ID: "test-images",
			RefreshModels: func() ([]*ImagesModel, error) {
				calls++
				close(started)
				<-release
				return nil, failure
			},
			API: OpenRouterImages{},
		})
		results := make(chan error, 2)
		go func() { results <- provider.RefreshModels() }()
		<-started
		go func() { results <- provider.RefreshModels() }()
		synctest.Wait()
		close(release)
		for range 2 {
			if err := <-results; !errors.Is(err, failure) {
				t.Errorf("shared refresh error = %v; want %v", err, failure)
			}
		}
		if calls != 1 {
			t.Errorf("shared refresh fetched %d times; want 1", calls)
		}
	})
}

// TestDecodeImagesModelKeepsTheMembersThatFit covers a corrupt catalogue entry.
// The reference spreads a parsed JSON object into its model, so a member of the
// wrong type is carried along and only its own reader fails. The port decoded
// into a typed struct, so one bad member failed the whole entry, and
// loadImageCatalog then returned before setting its models, which dropped the
// entire image catalogue rather than one model.
func TestDecodeImagesModelKeepsTheMembersThatFit(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		raw    string
		input  int
		output int
	}{
		{"well formed", `{"id":"m1","input":["text"],"output":["image"]}`, 1, 1},
		{"string input", `{"id":"m1","input":"text","output":["image"]}`, 0, 1},
		{"string output", `{"id":"m1","input":["text"],"output":"image"}`, 1, 0},
		{"numeric input", `{"id":"m1","input":5,"output":["image"]}`, 0, 1},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			model, err := decodeImagesModel(json.RawMessage(testCase.raw))
			if err != nil {
				t.Fatalf("decodeImagesModel = %v", err)
			}
			if model.ID != "m1" {
				t.Fatalf("id = %q, want the sibling to survive", model.ID)
			}
			if len(model.Input) != testCase.input || len(model.Output) != testCase.output {
				t.Fatalf("input=%v output=%v, want %d and %d members", model.Input, model.Output, testCase.input, testCase.output)
			}
		})
	}
	// A non-object entry is still an error, not an empty model.
	if _, err := decodeImagesModel(json.RawMessage(`[1,2]`)); err == nil {
		t.Fatal("a non-object entry must report an error")
	}
}

// Reference: pi v1.10.0 (23b38e60d) models.ts generateImages throws
// `Provider ${model.provider} does not support image generation` when the
// provider has no implementation and turns that into an error AssistantImages.
// The port called the nil implementation and panicked, which takes the caller
// down instead of returning a result like every other image failure.
func TestImagesModelsReportsAProviderWithoutAnImplementation(t *testing.T) {
	model := &ImagesModel{ID: "flux", API: KnownImagesApiOpenRouter, Provider: "openrouter",
		BaseURL: "https://example.invalid", Output: []string{"image"}}
	registry := CreateImagesModels(nil)
	registry.SetProvider(CreateImagesProvider(ImageProviderOptions{ID: "openrouter"}))
	result := registry.GenerateImages(model, ImagesContext{}, nil)
	if result.StopReason != ImagesStopError || result.ErrorMessage == nil ||
		*result.ErrorMessage != "Provider openrouter does not support image generation" {
		t.Fatalf("result = %+v", result)
	}
}

// pi v1.10.0 23b38e60d models.ts generateImages routes through applyAuth:
// it merges session, auth, model and request headers case-insensitively, runs
// transformHeaders once over the merged set, and drops transformHeaders before
// the provider. Pier merged headers without model/session fields and ignored
// transformHeaders.
func TestImagesModelsAppliesAuthHeadersSessionAndTransform(t *testing.T) {
	model := &ImagesModel{
		ID: "m", Provider: "opencode-go", API: KnownImagesApiOpenRouter,
		BaseURL: "https://images.example.invalid", Headers: map[string]string{"x-model": "from-model"},
	}
	capture := &captureImagesRequest{}
	registry := CreateImagesModels(nil)
	registry.SetProvider(CreateImagesProvider(ImageProviderOptions{
		ID: "opencode-go",
		Auth: ProviderAuth{APIKey: &ApiKeyAuth{
			Name: "key",
			Resolve: func(AuthResolveInput) (*AuthResult, error) {
				return &AuthResult{Auth: ModelAuth{
					APIKey: "key", Headers: ProviderHeaders{"x-auth": new("from-auth"), "x-removed": new("base")},
				}}, nil
			},
		}},
		Models: []*ImagesModel{model},
		API:    capture,
	}))
	var transformedInput ProviderHeaders
	result := registry.GenerateImages(model, ImagesContext{}, &ImagesOptions{
		SessionID: "sess-1",
		Headers:   ProviderHeaders{"x-request": new("from-request"), "x-model": new("from-request"), "X-ReMoVeD": nil},
		TransformHeaders: func(headers ProviderHeaders) ProviderHeaders {
			transformedInput = headers
			return MergeHeaders(headers, ProviderHeaders{"x-transformed": new("done")})
		},
	})
	if result.StopReason == ImagesStopError {
		t.Fatalf("generate error: %v", result.ErrorMessage)
	}
	if capture.options == nil {
		t.Fatal("provider GenerateImages was not called")
	}
	for name, want := range map[string]string{
		"x-opencode-session": "sess-1", "x-auth": "from-auth", "x-model": "from-request",
		"x-request": "from-request", "x-transformed": "done",
	} {
		if got := capture.options.Headers[name]; got == nil || *got != want {
			t.Fatalf("captured header %s = %v, want %q (headers=%v)", name, got, want, capture.options.Headers)
		}
	}
	if _, present := capture.options.Headers["x-removed"]; present {
		t.Fatalf("deleted x-removed leaked: %v", capture.options.Headers)
	}
	if transformedInput["x-opencode-session"] == nil || transformedInput["x-auth"] == nil ||
		transformedInput["x-model"] == nil || transformedInput["x-removed"] != nil {
		t.Fatalf("transform input = %v, want merged session/auth/model/request headers with x-removed deleted", transformedInput)
	}
	if capture.options.TransformHeaders != nil {
		t.Fatal("transformHeaders must not reach the provider")
	}
}

// D872: pier ships no pi-image implementation (codemode is out of scope), so
// the image API registry holds only the two OpenRouter implementations.
func TestImageCatalogDoesNotRegisterUnportedPiImage(t *testing.T) {
	if GetImagesAPIProvider(ImagesApi("pi-image")) != nil {
		t.Fatal("pi-image is registered although pier ships no implementation")
	}
}

// D484: a mismatched api returns an error result instead of throwing.
// pi v1.11.0 dbbee5c8d images-api-registry.ts: registration by api and source
// id, built-in APIs, and mismatch.
func TestImagesAPIRegistryRegistrationAndMismatch(t *testing.T) {
	api := ImagesApi("test-images-api")
	implementation := &captureImagesRequest{}
	RegisterImagesAPIProvider(api, implementation, "test-source")
	t.Cleanup(func() {
		UnregisterImagesAPIProviders("test-source")
		if GetImagesAPIProvider(api) != nil {
			t.Errorf("unregister left api %q registered", api)
		}
	})
	registered := GetImagesAPIProvider(api)
	if registered == nil {
		t.Fatal("registered images api is missing")
	}
	model := &ImagesModel{ID: "m", Provider: "p", API: api, Type: "image"}
	result := registered.GenerateImages(model, ImagesContext{}, &ImagesOptions{})
	if result == nil || implementation.model == nil || implementation.model.ID != "m" {
		t.Fatalf("registered generate = %+v, captured = %+v", result, implementation.model)
	}
	mismatch := registered.GenerateImages(&ImagesModel{ID: "m", Provider: "p", API: "other", Type: "image"}, ImagesContext{}, nil)
	if mismatch.StopReason != ImagesStopError || mismatch.ErrorMessage == nil ||
		*mismatch.ErrorMessage != "Mismatched api: other expected test-images-api" {
		t.Fatalf("mismatch result = %+v", mismatch)
	}
	for _, builtin := range []ImagesApi{KnownImagesApiOpenRouter, KnownImagesApiOpenRouterChat} {
		if GetImagesAPIProvider(builtin) == nil {
			t.Errorf("built-in images api %q is not registered", builtin)
		}
	}
}
