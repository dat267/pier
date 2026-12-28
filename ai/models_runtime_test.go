package ai

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"
)

// Port of the auth-resolution and models-runtime subset of
// packages/ai/test/providers.test.ts, plus calculateCost/thinking-level
// units from models.ts. Builtin-catalog cases (models.dev data) await the
// catalog port.

// A lazy setup failure stamps the message with the request start time, not the
// time the setup finally failed (upstream #10549, api/lazy.ts lazyStream).
func TestLazyStreamSetupErrorUsesRequestStartTime(t *testing.T) {
	model := &Model{API: APIOpenAICompletions, Provider: "test", ID: "test"}
	start := time.Now().UnixMilli()
	release := make(chan struct{})
	stream := LazyStream(model, func() (eventSource, error) {
		<-release
		return nil, errors.New("auth failed")
	})
	// Let the wall clock advance well past the request start before the setup
	// fails, so a timestamp taken at failure time cannot fall inside the
	// tolerance below.
	time.Sleep(50 * time.Millisecond)
	close(release)
	result, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != StopError || result.ErrorMessage == nil || *result.ErrorMessage != "auth failed" {
		t.Fatalf("result = %+v", result)
	}
	if result.Timestamp < start || result.Timestamp > start+10 {
		t.Fatalf("timestamp = %d; want the request start near %d", result.Timestamp, start)
	}
}

// Reference: pi v1.11.0 1b602e5b5 packages/ai/src/models.ts createProvider
// forwards getDefaultModelId.
func TestCreateProviderForwardsGetDefaultModelID(t *testing.T) {
	provider := CreateProvider(CreateProviderOptions{
		ID:                "custom",
		Auth:              ProviderAuth{APIKey: &ApiKeyAuth{Name: "key"}},
		Models:            []*Model{{ID: "model-a", Provider: "custom"}, {ID: "model-b", Provider: "custom"}},
		GetDefaultModelID: func() string { return "model-b" },
	})
	if provider.GetDefaultModelID == nil {
		t.Fatal("GetDefaultModelID is nil")
	}
	if got := provider.GetDefaultModelID(); got != "model-b" {
		t.Fatalf("GetDefaultModelID = %q, want model-b", got)
	}
}

// Reference: pi v1.4.0 packages/ai/src/models.ts createProvider.currentModels
// merges by both model type and ID, not ID alone.
func TestProviderDynamicModelsMergeByTypeAndID(t *testing.T) {
	chat := &Model{ID: "same-id", Provider: "p", API: APIOpenAIResponses, Type: "chat"}
	classifier := &Model{ID: "same-id", Provider: "p", API: APIOpenAIDecisions, Type: "classifier"}
	provider := CreateProvider(CreateProviderOptions{
		ID: "p", Auth: ProviderAuth{APIKey: &ApiKeyAuth{Name: "test"}}, Models: []*Model{chat},
		FetchModels: func(*RefreshModelsContext) ([]*Model, error) { return []*Model{classifier}, nil },
	})
	if err := provider.RefreshModels(&RefreshModelsContext{
		AllowNetwork: true, Ctx: context.Background(),
		Publish: func(publication ModelsPublication) bool {
			if publication.Update != nil {
				publication.Update()
			}
			return true
		},
	}); err != nil {
		t.Fatal(err)
	}
	all := provider.GetAllModels()
	if len(all) != 2 || len(provider.GetModels()) != 1 || len(provider.GetClassifierModels()) != 1 {
		t.Fatalf("all=%v chat=%v classifiers=%v", all, provider.GetModels(), provider.GetClassifierModels())
	}
}

// Reference: pi v1.11.0 968e93846 packages/ai/src/models.ts hasKnownModelType
// and withKnownModelTypes (lines 132-142). A dynamic catalog drops models of
// unknown types before publishing and persisting, and the stored entry handed
// to a refresh phase is filtered the same way, so a model from a newer release
// cannot leak into the runtime catalog.
func TestRefreshDropsModelsOfUnknownType(t *testing.T) {
	chat := &Model{ID: "chat", Provider: "p", API: APIAnthropicMessages, Type: "chat"}
	image := &Model{ID: "image", Provider: "p", API: KnownImagesApiOpenRouter, Type: "image"}
	future := &Model{ID: "future", Provider: "p", API: "future-api", Type: "embedding"}

	t.Run("fetched", func(t *testing.T) {
		provider := CreateProvider(CreateProviderOptions{
			ID: "p", Auth: ProviderAuth{}, Models: []*Model{chat},
			FetchModels: func(*RefreshModelsContext) ([]*Model, error) {
				return []*Model{image, future}, nil
			},
		})
		if err := provider.RefreshModels(&RefreshModelsContext{
			AllowNetwork: true, Ctx: context.Background(),
			Publish: func(publication ModelsPublication) bool {
				if publication.Update != nil {
					publication.Update()
				}
				return true
			},
		}); err != nil {
			t.Fatal(err)
		}
		all := provider.GetAllModels()
		if len(all) != 2 || all[0].ID != "chat" || all[1].ID != "image" {
			t.Fatalf("all models = %v, want only chat and image", all)
		}
	})

	t.Run("stored", func(t *testing.T) {
		store := NewInMemoryModelsStore()
		ctx := context.Background()
		if err := store.Write(ctx, "p", &ModelsStoreEntry{Models: []*Model{chat, future}}); err != nil {
			t.Fatal(err)
		}
		models := CreateModels(&CreateModelsOptions{ModelsStore: store})
		provider := CreateProvider(CreateProviderOptions{
			ID: "p", Auth: ProviderAuth{},
			FetchModels: func(*RefreshModelsContext) ([]*Model, error) { return nil, nil },
		})
		models.SetProvider(provider)
		allowNetwork := false
		result := models.Refresh(&ModelsRefreshOptions{AllowNetwork: &allowNetwork, Ctx: ctx})
		if len(result.Errors) != 0 || result.Aborted {
			t.Fatalf("refresh result = %+v", result)
		}
		all := provider.GetAllModels()
		if len(all) != 1 || all[0].ID != "chat" {
			t.Fatalf("restored models = %v, want only chat", all)
		}
	})

	t.Run("stored phase", func(t *testing.T) {
		store := NewInMemoryModelsStore()
		ctx := context.Background()
		if err := store.Write(ctx, "p", &ModelsStoreEntry{Models: []*Model{chat, future}}); err != nil {
			t.Fatal(err)
		}
		models := CreateModels(&CreateModelsOptions{ModelsStore: store})
		provider := CreateProvider(CreateProviderOptions{ID: "p", Auth: ProviderAuth{}})
		var seen []*Model
		provider.RefreshModels = func(refresh *RefreshModelsContext) error {
			if refresh.Stored != nil {
				seen = append([]*Model{}, refresh.Stored.Models...)
			}
			return nil
		}
		models.SetProvider(provider)
		allowNetwork := false
		if result := models.Refresh(&ModelsRefreshOptions{AllowNetwork: &allowNetwork, Ctx: ctx}); len(result.Errors) != 0 || result.Aborted {
			t.Fatalf("refresh result = %+v", result)
		}
		if len(seen) != 1 || seen[0].ID != "chat" {
			t.Fatalf("stored phase models = %v, want only chat", seen)
		}
	})
}

// Reference: pi v1.4.0 packages/ai/src/models.ts createProvider.classify.
func TestModelsClassifyReportsMissingClassifierApiImplementation(t *testing.T) {
	model := &Model{ID: "decision", API: APIOpenAIDecisions, Provider: "p", Type: "classifier"}
	provider := CreateProvider(CreateProviderOptions{
		ID: "p", Auth: ProviderAuth{APIKey: &ApiKeyAuth{Name: "test", Resolve: func(AuthResolveInput) (*AuthResult, error) {
			return &AuthResult{Auth: ModelAuth{}}, nil
		}}}, Models: []*Model{model},
		Classifiers: map[string]ProviderClassifier{"other-api": OpenAIDecisions{}},
	})
	models := CreateModels(nil)
	models.SetProvider(provider)
	result := models.Classify(model, ClassifierContext{}, nil)
	if result.StopReason != ClassifierStopError || result.ErrorMessage == nil || *result.ErrorMessage != `Provider p has no classifier implementation for "openai-decisions"` {
		t.Fatalf("result = %+v", result)
	}
}

// Reference: pi v1.4.0 packages/ai/src/models.ts getAllAvailable() uses
// filterAllModels for credential-specific visibility across model types.
func TestModelsGetAvailableOfTypeUsesAllModelFilter(t *testing.T) {
	credentials := NewInMemoryCredentialStore()
	ctx := context.Background()
	writeCredential := func(credential *Credential) {
		t.Helper()
		if _, err := credentials.Modify(ctx, "openai", func(*Credential) (*Credential, error) { return credential, nil }); err != nil {
			t.Fatal(err)
		}
	}
	chat := &Model{ID: "gpt-6-luna", Provider: "openai", Type: "chat"}
	classifier := &Model{ID: "gpt-6-luna", Provider: "openai", Type: "classifier"}
	provider := CreateProvider(CreateProviderOptions{
		ID: "openai", Auth: ProviderAuth{APIKey: EnvApiKeyAuth("OpenAI", []string{"OPENAI_API_KEY"}), OAuth: &OAuthAuth{}},
		Models: []*Model{chat, classifier},
		FilterAllModels: func(models []*Model, credential *Credential) []*Model {
			if credential == nil || credential.Type != CredentialOAuth {
				return models
			}
			filtered := make([]*Model, 0, len(models))
			for _, model := range models {
				if model.Type != "classifier" {
					filtered = append(filtered, model)
				}
			}
			return filtered
		},
	})
	models := CreateModels(&CreateModelsOptions{Credentials: credentials, AuthContext: &fakeAuthContext{env: map[string]string{"OPENAI_API_KEY": "key"}}})
	models.SetProvider(provider)

	writeCredential(&Credential{Type: CredentialAPIKey, APIKey: &ApiKeyCredential{Key: "key"}})
	available, err := models.GetAvailableOfType(ctx, "classifier", "openai")
	if err != nil || len(available) != 1 || available[0] != classifier {
		t.Fatalf("API-key classifiers = %v, %v", available, err)
	}
	writeCredential(&Credential{Type: CredentialOAuth, OAuth: &OAuthCredential{Access: "chatgpt"}})
	available, err = models.GetAvailableOfType(ctx, "classifier", "openai")
	if err != nil || len(available) != 0 {
		t.Fatalf("OAuth classifiers = %v, %v", available, err)
	}
	all, err := models.GetAllAvailable(ctx, "openai")
	if err != nil || len(all) != 1 || all[0] != chat {
		t.Fatalf("OAuth all-model availability = %v, %v", all, err)
	}
}

func TestCalculateCostWithTiersAndLongCacheWrites(t *testing.T) {
	// Port of models.ts calculateCost: tier selection by total input usage
	// and Anthropic's 2x base input for 1h cache writes.
	model := &Model{
		Cost: ModelCost{ModelCostRates: ModelCostRates{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75},
			Tiers: []ModelCostTier{
				{Input: 2, Output: 10, CacheRead: 0.2, CacheWrite: 2.5, InputTokensAbove: 100000},
			}},
	}

	usage := Usage{Input: 200, CacheRead: 50, CacheWrite: 20}
	cost := CalculateCost(model, &usage)
	// Compare with upstream's exact runtime float math (variables, not
	// constants — Go folds constant expressions with exact arithmetic while
	// JS rounds at runtime). cacheWrite is (rate*short + input*2*long) / 1e6.
	in, read, write := 3.0, 0.3, 3.75
	if cost.Input != in/1000000.0*200.0 || cost.CacheRead != read/1000000.0*50.0 {
		t.Fatalf("base cost = %+v", cost)
	}
	// longWrite = 0 in the base case.
	if cost.CacheWrite != (write*20.0+in*2.0*0.0)/1000000.0 {
		t.Fatalf("base cacheWrite cost = %v", cost.CacheWrite)
	}
	// Tier applies when total input usage (input + cacheRead + cacheWrite = 270) exceeds 100k.
	large := Usage{Input: 150000, CacheRead: 0, CacheWrite: 0}
	cost = CalculateCost(model, &large)
	tierIn := 2.0
	if cost.Input != tierIn/1000000.0*150000.0 {
		t.Fatalf("tiered input cost = %v; want %v", cost.Input, tierIn/1000000.0*150000.0)
	}

	oneHour := int64(10)
	longWrite := Usage{Input: 100, CacheWrite: 30, CacheWrite1h: &oneHour}
	cost = CalculateCost(model, &longWrite)
	// shortWrite = 20 at 3.75, longWrite = 10 at 2x base input (3*2).
	want := (write*20.0 + in*2.0*10.0) / 1000000.0
	if cost.CacheWrite != want {
		t.Fatalf("cacheWrite cost = %v; want %v", cost.CacheWrite, want)
	}
}

func TestGetSupportedAndClampThinkingLevels(t *testing.T) {
	// Port of models.ts getSupportedThinkingLevels/clampThinkingLevel.
	nonReasoning := &Model{Reasoning: false}
	if got := GetSupportedThinkingLevels(nonReasoning); len(got) != 1 || got[0] != ThinkOff {
		t.Fatalf("non-reasoning levels = %v", got)
	}

	// Reasoning without a map: all base levels, but xhigh/max require
	// explicit entries.
	plain := &Model{Reasoning: true}
	got := GetSupportedThinkingLevels(plain)
	want := []ModelThinkingLevel{"off", "minimal", "low", "medium", "high"}
	if !slices.Equal(got, want) {
		t.Fatalf("levels = %v; want %v", got, want)
	}

	// null marks a level unsupported.
	limited := &Model{Reasoning: true, ThinkingLevelMap: ThinkingLevelMap{
		ThinkMinimal: nil,
		ThinkXHigh:   new("xhigh"),
	}}
	got = GetSupportedThinkingLevels(limited)
	want = []ModelThinkingLevel{"off", "low", "medium", "high", "xhigh"}
	if !slices.Equal(got, want) {
		t.Fatalf("levels = %v; want %v", got, want)
	}

	// Clamping: requested unsupported level walks to the nearest support.
	// Upstream walks UP through levels first when clamping.
	if got := ClampThinkingLevel(limited, ThinkMinimal); got != ThinkLow {
		t.Fatalf("clamp(minimal) = %s; want low", got)
	}
	// max is unmapped; the walk down lands on the mapped xhigh.
	if got := ClampThinkingLevel(limited, ThinkMax); got != ThinkXHigh {
		t.Fatalf("clamp(max) = %s; want xhigh", got)
	}
	if got := ClampThinkingLevel(nonReasoning, ThinkHigh); got != ThinkOff {
		t.Fatalf("clamp(high) on non-reasoning = %s; want off", got)
	}
}

func TestModelsAreEqual(t *testing.T) {
	a := &Model{ID: "m", Provider: "p"}
	if !ModelsAreEqual(a, &Model{ID: "m", Provider: "p"}) {
		t.Fatal("equal models")
	}
	if ModelsAreEqual(a, &Model{ID: "m", Provider: "q"}) {
		t.Fatal("different provider")
	}
	if ModelsAreEqual(a, &Model{ID: "m", Provider: "p", Type: "classifier"}) {
		t.Fatal("different model type")
	}
	if !ModelsAreEqual(&Model{ID: "m", Provider: "p"}, &Model{ID: "m", Provider: "p", Type: "chat"}) {
		t.Fatal("an explicit chat type equals the default")
	}
	if ModelsAreEqual(nil, a) || ModelsAreEqual(a, nil) {
		t.Fatal("nil is never equal")
	}
}

func TestMergeHeadersCaseInsensitive(t *testing.T) {
	base := ProviderHeaders{"X-Api-Key": new("a"), "Keep": new("1")}
	override := ProviderHeaders{"x-api-key": new("b")}
	merged := MergeHeaders(base, override)
	if len(merged) != 2 {
		t.Fatalf("merged = %v", merged)
	}
	if v := merged["x-api-key"]; v == nil || *v != "b" {
		t.Fatalf("x-api-key = %v", merged["x-api-key"])
	}
	if merged["X-Api-Key"] != nil {
		t.Fatal("case-variant key should be replaced")
	}
	if v := merged["Keep"]; v == nil || *v != "1" {
		t.Fatalf("Keep = %v", merged["Keep"])
	}
	// nil deletes.
	merged = MergeHeaders(base, ProviderHeaders{"keep": nil})
	if _, ok := merged["Keep"]; ok {
		t.Fatal("nil override should delete")
	}
}

// A merge whose override carries two spellings of one header used to apply
// them in Go map order, so the surviving spelling (and its value) changed
// between runs. The keys are now visited in a fixed order, so the result is
// stable even though a Go map cannot carry the JSON document order the
// reference reads (D613).
func TestMergeHeadersIsDeterministicAcrossCaseSpellings(t *testing.T) {
	a, b := "a", "b"
	override := ProviderHeaders{"Anthropic-Beta": &b, "anthropic-beta": &a}
	first := MergeHeaders(nil, override)
	for attempt := range 200 {
		merged := MergeHeaders(nil, override)
		if len(merged) != len(first) {
			t.Fatalf("run %d kept %d keys, run 0 kept %d", attempt, len(merged), len(first))
		}
		for name, value := range first {
			got, ok := merged[name]
			if !ok || (got == nil) != (value == nil) || (got != nil && *got != *value) {
				t.Fatalf("run %d has %s = %v, run 0 had %v", attempt, name, got, value)
			}
		}
	}
	// One spelling survived, not both.
	if len(first) != 1 {
		t.Fatalf("merged %v, want exactly one spelling", first)
	}
}

// capturingStreams records the options a Models request reaches the provider
// with (the ai-layer counterpart of the coding ModelRuntime contract tests).
type capturingStreams struct {
	stream       func(*Model, TranscriptContext, *StreamOptions) *AssistantMessageEventStream
	streamSimple func(*Model, TranscriptContext, *SimpleStreamOptions) *AssistantMessageEventStream
}

func (c capturingStreams) StreamSimple(m *Model, t TranscriptContext, o *SimpleStreamOptions) *AssistantMessageEventStream {
	return c.streamSimple(m, t, o)
}

func doneStream() *AssistantMessageEventStream {
	stream := NewAssistantMessageEventStream()
	go func() {
		msg := &AssistantMessage{StopReason: StopStop, Usage: Usage{Cost: UsageCost{}}}
		stream.Push(AssistantMessageEvent{Type: EventDone, Reason: StopStop, Message: msg})
		stream.End(&msg)
	}()
	return stream
}

// Reference: pi v1.4.0, packages/ai/src/models.ts getModels filters the
// provider's all-type catalog to chat models. Image and classifier models have
// separate model accessors.
func TestProviderGetModelsReturnsChatTypesOnly(t *testing.T) {
	provider := CreateProvider(CreateProviderOptions{
		ID: "test",
		Models: []*Model{
			{ID: "chat", Type: "chat"},
			{ID: "legacy"},
			{ID: "image", Type: "image"},
			{ID: "classifier", Type: "classifier"},
		},
	})
	var got []string
	for _, model := range provider.GetModels() {
		got = append(got, model.ID)
	}
	want := []string{"chat", "legacy"}
	if !slices.Equal(got, want) {
		t.Fatalf("Provider.GetModels() = %v, want chat models %v", got, want)
	}
}

// Models.StreamSimple must resolve auth into the provider request and forward
// the simple options (reasoning, tool choice, budgets) unchanged, applying the
// header transform exactly once.
func TestModelsStreamSimpleAppliesResolvedAuthAndSimpleOptions(t *testing.T) {
	models := CreateModels(&CreateModelsOptions{Credentials: NewInMemoryCredentialStore()})
	var gotModel *Model
	var gotSimple *SimpleStreamOptions
	provider := CreateProvider(CreateProviderOptions{
		ID: "p",
		Auth: ProviderAuth{APIKey: &ApiKeyAuth{Name: "p", Resolve: func(AuthResolveInput) (*AuthResult, error) {
			return &AuthResult{Auth: ModelAuth{
				APIKey:  "sk",
				Headers: ProviderHeaders{"X-Auth": new("1")},
			}, Source: "test"}, nil
		}}},
		Models: []*Model{{ID: "m", Name: "m", Provider: "p", API: APIOpenAICompletions, Input: []string{"text"}, ContextWindow: 1000, MaxTokens: 100}},
		Single: capturingStreams{streamSimple: func(m *Model, _ TranscriptContext, o *SimpleStreamOptions) *AssistantMessageEventStream {
			gotModel, gotSimple = m, o
			return doneStream()
		}},
	})
	models.SetProvider(provider)
	model := models.GetModel("p", "m")
	if model == nil {
		t.Fatal("model missing")
	}
	toolChoice := ToolChoice("required")
	highBudget := 4096
	transformed := 0
	_, err := models.StreamSimple(model, Context{}, &ModelsSimpleStreamOptions{
		TransformHeaders: func(headers ProviderHeaders) ProviderHeaders {
			transformed++
			out := ProviderHeaders{}
			maps.Copy(out, headers)
			out["X-Transform"] = new("2")
			return out
		},
		Reasoning:       ThinkHigh,
		ToolChoice:      &toolChoice,
		ThinkingBudgets: &ThinkingBudgets{High: &highBudget}}).Result(bgCtx())
	if err != nil {
		t.Fatal(err)
	}
	if gotSimple == nil || gotModel == nil {
		t.Fatal("the provider's StreamSimple never ran")
	}
	if gotSimple.APIKey != "sk" {
		t.Fatalf("apiKey = %q, want resolved sk", gotSimple.APIKey)
	}
	if transformed != 1 {
		t.Fatalf("TransformHeaders ran %d times, want 1", transformed)
	}
	if gotSimple.TransformHeaders != nil {
		t.Fatal("TransformHeaders was not consumed before the provider ran")
	}
	if value := gotSimple.Headers["X-Auth"]; value == nil || *value != "1" {
		t.Fatalf("X-Auth = %v, want 1", value)
	}
	if value := gotSimple.Headers["X-Transform"]; value == nil || *value != "2" {
		t.Fatalf("X-Transform = %v, want 2", value)
	}
	if gotSimple.Reasoning != ThinkHigh {
		t.Fatalf("Reasoning = %q, want %q", gotSimple.Reasoning, ThinkHigh)
	}
	if gotSimple.ToolChoice == nil || *gotSimple.ToolChoice != toolChoice {
		t.Fatalf("ToolChoice = %v, want %q", gotSimple.ToolChoice, toolChoice)
	}
	if gotSimple.ThinkingBudgets == nil || gotSimple.ThinkingBudgets.High == nil || *gotSimple.ThinkingBudgets.High != 4096 {
		t.Fatalf("ThinkingBudgets = %+v, want high 4096", gotSimple.ThinkingBudgets)
	}
}

// D483: the chat registry lists providers sorted by id. The reference returns
// Array.from(this.providers.values()), i.e. registration order (models.ts
// getProviders); a Go map has no order, so the port canonicalizes it.
func TestModelsGetProvidersSortedByID(t *testing.T) {
	registry := CreateModels(nil)
	ids := []string{"zhipu", "openai", "anthropic", "openrouter", "google", "qwen", "xai", "mistral",
		"deepseek", "moonshot", "alibaba", "baidu", "tencent", "nvidia", "cohere", "perplexity"}
	for _, id := range ids {
		registry.SetProvider(CreateProvider(CreateProviderOptions{ID: id}))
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

// pi v1.7.0 models.ts calculateCost prices image output tokens at
// cost.imageOutput; without the provider's split all output is image tokens.
func TestCalculateCostImageOutput(t *testing.T) {
	rate := 30.0
	model := &Model{Cost: ModelCost{ModelCostRates: ModelCostRates{Output: 10, ImageOutput: &rate}}}
	usage := &Usage{Output: 1000}
	CalculateCost(model, usage)
	if usage.Cost.Output != 0.03 {
		t.Fatalf("unsplit output cost = %v, want 0.03", usage.Cost.Output)
	}
	image := int64(400)
	usage = &Usage{Output: 1000, ImageOutput: &image}
	CalculateCost(model, usage)
	if want := (10.0*600 + 30.0*400) / 1000000; usage.Cost.Output != want {
		t.Fatalf("split output cost = %v, want %v", usage.Cost.Output, want)
	}
}

// TestCreateProviderMergesModelsOncePerPublish covers upstream #12311/#12366
// (pi v1.8.0, models.ts:1127): createProvider with fetchModels used to re-merge
// the baseline and fetched catalogs on every getModels() call with a findIndex
// per fetched model, so Models.getModel() was quadratic in catalog size. 300
// baseline + 5,000 fetched models took 8 ms for 100 lookups upstream after the
// fix, and seconds before it. This asserts the per-read merge is gone by
// comparing repeated reads against a single read (D800).
func TestCreateProviderMergesModelsOncePerPublish(t *testing.T) {
	baseline := make([]*Model, 300)
	for i := range baseline {
		baseline[i] = &Model{ID: "base-" + strconv.Itoa(i), Provider: "p", API: APIAnthropicMessages, Type: "chat"}
	}
	fetched := make([]*Model, 5000)
	for i := range fetched {
		fetched[i] = &Model{ID: "dyn-" + strconv.Itoa(i), Provider: "p", API: APIAnthropicMessages, Type: "chat"}
	}
	provider := CreateProvider(CreateProviderOptions{
		ID: "p", Auth: ProviderAuth{}, Models: baseline,
		FetchModels: func(*RefreshModelsContext) ([]*Model, error) { return fetched, nil },
	})
	ctx := &RefreshModelsContext{AllowNetwork: true, Ctx: context.Background(),
		Publish: func(pub ModelsPublication) bool {
			if pub.Update != nil {
				pub.Update()
			}
			return true
		}}
	if err := provider.RefreshModels(ctx); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got := len(provider.GetModels()); got != 5300 {
		t.Fatalf("models = %d, want 5300", got)
	}

	// A per-read merge is quadratic: 20 reads must not cost ~20x one read.
	start := time.Now()
	_ = provider.GetModels()
	one := time.Since(start)
	start = time.Now()
	for range 20 {
		_ = provider.GetModels()
	}
	twenty := time.Since(start)
	if twenty > 10*one+(20*time.Millisecond) {
		t.Fatalf("20 reads = %v, one read = %v: the catalog is re-merged per read", twenty, one)
	}
}

// TestCreateProviderGetterSeesTheCurrentBaseline covers a ModelsGetter that
// derives the baseline from another provider's catalog, which is how
// remoteCatalogProvider layers a persisted overlay onto the built-in models
// (coding/remotecatalog.go:291). The D800 cache must not serve a stale baseline:
// once the getter's answer changes, the read must change with it (D804).
func TestCreateProviderGetterSeesTheCurrentBaseline(t *testing.T) {
	base := []*Model{{ID: "base-1", Provider: "p", API: APIAnthropicMessages, Type: "chat"}}
	var overlay []*Model
	inner := CreateProvider(CreateProviderOptions{ID: "p", Auth: ProviderAuth{}, Models: base})
	outer := CreateProvider(CreateProviderOptions{
		ID: "p", Auth: ProviderAuth{},
		ModelsGetter: func() []*Model {
			return mergeCatalogModelsForTest(inner.GetAllModels(), overlay)
		},
	})

	if got := len(outer.GetAllModels()); got != 1 {
		t.Fatalf("models = %d, want the baseline alone", got)
	}
	overlay = []*Model{{ID: "remote-1", Provider: "p", API: APIAnthropicMessages, Type: "chat"}}
	if got := len(outer.GetAllModels()); got != 2 {
		t.Fatalf("models = %d after the overlay landed, want 2", got)
	}
	overlay = []*Model{{ID: "remote-2", Provider: "p", API: APIAnthropicMessages, Type: "chat"}}
	got := outer.GetAllModels()
	if len(got) != 2 || got[1].ID != "remote-2" {
		t.Fatalf("models = %d (%v) after the overlay changed, want base + remote-2", len(got), got)
	}
}

// mergeCatalogModelsForTest is the by-id overlay coding/remotecatalog.go applies.
func mergeCatalogModelsForTest(base, overlay []*Model) []*Model {
	merged := append([]*Model{}, base...)
	for _, model := range overlay {
		if index := slices.IndexFunc(merged, func(entry *Model) bool { return entry.ID == model.ID }); index >= 0 {
			merged[index] = model
			continue
		}
		merged = append(merged, model)
	}
	return merged
}

// pi v1.10.0 23b38e60d packages/ai/src/models.ts stream/streamSimple/
// streamDeferred/cancelDeferred call requireChatProvider before auth or
// provider dispatch: a classifier or image model fails with the chat-model
// error instead of reaching the provider implementation.
func TestModelsChatEntryPointsRejectNonChatModels(t *testing.T) {
	model := &Model{ID: "typed", Provider: "alpha", API: APIOpenAIResponses, Type: "classifier"}
	called := 0
	provider := CreateProvider(CreateProviderOptions{
		ID: "alpha", Auth: ProviderAuth{APIKey: EnvApiKeyAuth("test", []string{"TEST_KEY"})},
		Models: []*Model{model},
		Single: capturingStreams{
			stream: func(*Model, TranscriptContext, *StreamOptions) *AssistantMessageEventStream {
				called++
				return doneStream()
			},
			streamSimple: func(*Model, TranscriptContext, *SimpleStreamOptions) *AssistantMessageEventStream {
				called++
				return doneStream()
			},
		},
	})
	models := CreateModels(&CreateModelsOptions{AuthContext: &fakeAuthContext{env: map[string]string{"TEST_KEY": "key"}}})
	models.SetProvider(provider)
	const want = "Model alpha/typed is not a chat model"
	streams := map[string]func() *AssistantMessageEventStream{
		"stream":         func() *AssistantMessageEventStream { return models.Stream(model, Context{}, nil) },
		"streamSimple":   func() *AssistantMessageEventStream { return models.StreamSimple(model, Context{}, nil) },
		"streamDeferred": func() *AssistantMessageEventStream { return models.StreamDeferred(model, &DeferredHandle{}, nil) },
	}
	for name, run := range streams {
		result, err := run().Result(bgCtx())
		if err != nil {
			t.Fatalf("%s error = %v", name, err)
		}
		if result.StopReason != StopError || result.ErrorMessage == nil || *result.ErrorMessage != want {
			t.Errorf("%s result = %+v, want error %q", name, result, want)
		}
	}
	if err := models.CancelDeferred(model, &DeferredHandle{}, nil); err == nil || err.Error() != want {
		t.Errorf("CancelDeferred error = %v, want %q", err, want)
	}
	if called != 0 {
		t.Fatalf("provider chat implementation was called %d times for a non-chat model", called)
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/models.ts applyAuth calls
// transformHeaders(headers ?? {}), so a transform with no auth, session or
// request headers receives an empty mutable map rather than undefined.
func TestApplyResolvedAuthTransformReceivesEmptyHeadersMap(t *testing.T) {
	gotNil := false
	_, options := ApplyResolvedAuth(&Model{Provider: "p"}, ModelAuth{}, nil, StreamOptions{
		TransformHeaders: func(headers ProviderHeaders) ProviderHeaders {
			if headers == nil {
				gotNil = true
				headers = ProviderHeaders{}
			}
			headers["X-Transform"] = new("1")
			return headers
		},
	})
	if gotNil {
		t.Fatal("TransformHeaders received a nil map; upstream passes {}")
	}
	if value := options.Headers["X-Transform"]; value == nil || *value != "1" {
		t.Fatalf("X-Transform = %v, want 1", options.Headers["X-Transform"])
	}
}

// pi v1.11.0 7df308e0b packages/ai/src/models.ts checkProviderAuth resolves
// API-key auth with the credential already read: a second read could find an
// expired OAuth credential written meanwhile and refresh it, though checking
// auth must never refresh. Upstream test: models-runtime.test.ts "checks API
// key auth with the credential it read, without reading it again".
type readOnceCredentialStore struct {
	inner *InMemoryCredentialStore
	reads int
}

func (s *readOnceCredentialStore) Read(ctx context.Context, providerID string) (*Credential, error) {
	s.reads++
	if s.reads == 1 {
		return nil, nil
	}
	return s.inner.Read(ctx, providerID)
}

func (s *readOnceCredentialStore) List(ctx context.Context) ([]CredentialInfo, error) {
	return s.inner.List(ctx)
}

func (s *readOnceCredentialStore) Modify(ctx context.Context, providerID string, fn func(current *Credential) (*Credential, error)) (*Credential, error) {
	return s.inner.Modify(ctx, providerID, fn)
}

func (s *readOnceCredentialStore) Delete(ctx context.Context, providerID string) error {
	return s.inner.Delete(ctx, providerID)
}

func TestModelsCheckAuthUsesTheCredentialItReadWithoutRefreshing(t *testing.T) {
	ctx := context.Background()
	stored := NewInMemoryCredentialStore()
	if _, err := stored.Modify(ctx, "both", func(*Credential) (*Credential, error) {
		return &Credential{Type: CredentialOAuth, OAuth: &OAuthCredential{
			Access: "expired", Refresh: "refresh", Expires: 0,
		}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	credentials := &readOnceCredentialStore{inner: stored}
	refreshes := 0
	models := CreateModels(&CreateModelsOptions{
		Credentials: credentials,
		AuthContext: &fakeAuthContext{env: map[string]string{"ENV_KEY": "env-key"}},
	})
	models.SetProvider(&Provider{
		ID: "both",
		Auth: ProviderAuth{
			APIKey: &ApiKeyAuth{
				Name: "env key",
				Resolve: func(input AuthResolveInput) (*AuthResult, error) {
					if input.Credential != nil && input.Credential.Key != "" {
						return &AuthResult{Auth: ModelAuth{APIKey: input.Credential.Key}, Source: "stored"}, nil
					}
					if value, ok := input.Ctx.Env("ENV_KEY"); ok {
						return &AuthResult{Auth: ModelAuth{APIKey: value}, Source: "env"}, nil
					}
					return nil, nil
				},
			},
			OAuth: &OAuthAuth{
				Refresh: func(_ context.Context, credential *OAuthCredential) (*OAuthCredential, error) {
					refreshes++
					return credential, nil
				},
				ToAuth: func(credential *OAuthCredential) (*ModelAuth, error) {
					return &ModelAuth{APIKey: credential.Access}, nil
				},
			},
		},
	})

	check, err := models.CheckAuth(ctx, "both")
	if err != nil {
		t.Fatal(err)
	}
	if check == nil || check.Source != "env" || check.Type != AuthTypeAPIKey {
		t.Fatalf("checkAuth = %+v, want env api_key", check)
	}
	if credentials.reads != 1 {
		t.Fatalf("credential reads = %d, want 1", credentials.reads)
	}
	if refreshes != 0 {
		t.Fatalf("OAuth refreshes = %d, want 0", refreshes)
	}
}
