package coding

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

// Round 114 tests: the remote catalog overlay, the bug-report zip archive, and
// the built-in slash commands.

// Keep the upstream classifier registration intact through Pier's catalog
// wrappers (pi v1.4.0 packages/ai/src/providers/openai.ts).
func TestRemoteCatalogWrappersPreserveClassifierCapabilities(t *testing.T) {
	classifier := &ai.Model{ID: "decision", API: ai.APIOpenAIDecisions, Provider: "openai", Type: "classifier"}
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "openai", Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "OpenAI"}},
		Models:          []*ai.Model{classifier},
		Classifiers:     map[string]ai.ProviderClassifier{ai.APIOpenAIDecisions: providerComposerTestClassifier{}},
		FilterAllModels: func(models []*ai.Model, _ *ai.Credential) []*ai.Model { return models },
		Single:          funcStreams{},
	})
	for name, provider := range map[string]*ai.Provider{
		"remote":       WithRemoteCatalog(base, "https://catalog.example", 0, false, nil),
		"personalized": WithPersonalizedCatalog(base, nil, "https://catalog.example", 0, false, nil),
	} {
		t.Run(name, func(t *testing.T) {
			if len(provider.GetClassifierModels()) != 1 || provider.FilterAllModels == nil {
				t.Fatalf("classifier models=%v filterAllModels=%v", provider.GetClassifierModels(), provider.FilterAllModels != nil)
			}
			result := provider.Classify(classifier, ai.ClassifierContext{}, nil)
			if result.StopReason != ai.ClassifierStopStop {
				t.Fatalf("classifier dispatch = %+v", result)
			}
		})
	}
}

// pi v1.10.0 23b38e60d core/remote-catalog-provider.ts withPersonalizedCatalog spreads the
// base provider, so a configured auth mode survives the catalog wrapper.
func TestPersonalizedCatalogPreservesBaseRefreshModelsAuth(t *testing.T) {
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "p", Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "key"}},
		RefreshModelsAuth: "configured", Single: funcStreams{},
	})
	wrapped := WithPersonalizedCatalog(base, nil, "https://catalog.example", 0, false, nil)
	if wrapped.RefreshModelsAuth != "configured" {
		t.Fatalf("RefreshModelsAuth = %q, want %q", wrapped.RefreshModelsAuth, "configured")
	}
}

// Reference: pi v1.11.0 1b602e5b5 packages/coding-agent/src/core/remote-catalog-provider.ts
// withRemoteCatalog and withPersonalizedCatalog forward getDefaultModelId.
func TestCatalogWrappersPreserveProviderDefaultRecommendation(t *testing.T) {
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "p", Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "key"}},
		GetDefaultModelID: func() string { return "account" },
		Single:            funcStreams{},
	})
	for name, wrapped := range map[string]*ai.Provider{
		"remote":       WithRemoteCatalog(base, "https://catalog.example", 0, false, nil),
		"personalized": WithPersonalizedCatalog(base, nil, "https://catalog.example", 0, false, nil),
	} {
		t.Run(name, func(t *testing.T) {
			if wrapped.GetDefaultModelID == nil {
				t.Fatal("GetDefaultModelID is nil")
			}
			if got := wrapped.GetDefaultModelID(); got != "account" {
				t.Fatalf("GetDefaultModelID = %q, want account", got)
			}
		})
	}
}

func catalogProvider(t *testing.T) *ai.Provider {
	t.Helper()
	return ai.CreateProvider(ai.CreateProviderOptions{
		ID: "anthropic", Name: "Anthropic", BaseURL: "https://api.anthropic.com",
		Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "key"}},
		Models: []*ai.Model{{
			ID: "builtin-model", Name: "Builtin", API: ai.APIAnthropicMessages, Provider: "anthropic",
			Input: []string{"text"}, ContextWindow: 200000, MaxTokens: 8192,
		}},
		Single: funcStreams{},
	})
}

func TestParseRemoteCatalog(t *testing.T) {
	// A bare array.
	models, err := ParseRemoteCatalog("p", []any{
		map[string]any{"id": "m1", "name": "One"},
		map[string]any{"name": "no id"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ID != "m1" || models[0].Name != "One" || models[0].Provider != "p" {
		t.Fatalf("models = %+v", models)
	}
	// An object with a models array.
	models, err = ParseRemoteCatalog("p", map[string]any{
		"models": []any{map[string]any{"id": "m2"}},
	})
	if err != nil || len(models) != 1 || models[0].ID != "m2" || models[0].Provider != "p" {
		t.Fatalf("models = %+v err = %v", models, err)
	}
	// An object whose values are models.
	models, err = ParseRemoteCatalog("p", map[string]any{
		"m3": map[string]any{"id": "m3"},
	})
	if err != nil || len(models) != 1 || models[0].ID != "m3" || models[0].Provider != "p" {
		t.Fatalf("models = %+v err = %v", models, err)
	}
	// Invalid payloads error.
	if _, err := ParseRemoteCatalog("p", "nope"); err == nil ||
		err.Error() != `Invalid model catalog for provider "p"` {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenRouterRefreshUsesTheKeySpecificModelCatalog(t *testing.T) {
	var userRequests int
	var userAuthorization string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/models/providers/openrouter":
			writer.Header().Set("Last-Modified", "Sat, 01 Jan 2033 00:00:00 GMT")
			_, _ = writer.Write([]byte(`[{"id":"openrouter/auto","name":"Auto","api":"openai-completions","input":["text"],"contextWindow":200000,"maxTokens":4096,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0}}]`))
		case "/api/v1/models/user":
			userRequests++
			userAuthorization = request.Header.Get("Authorization")
			_, _ = writer.Write([]byte(`{"data":[{"id":"openrouter/auto","context_length":8192,"top_provider":{"context_length":4096,"max_completion_tokens":2048},"pricing":{"prompt":"0.00001","completion":"0.00002","overrides":[{"min_prompt_tokens":10000,"prompt":"0.00003","completion":"0.00004"},{"min_prompt_tokens":20000,"utc_days":[],"prompt":"0.00005"}]}}]}`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	modelsPath := filepath.Join(dir, "models.json")
	if err := os.WriteFile(modelsPath, []byte(`{"providers":{"openrouter":{"baseUrl":"`+server.URL+`/api/v1"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	credentials := newMemoryCredentialStore()
	credentials.entries["openrouter"] = &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "user-key"}}
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		Credentials: credentials, ModelsPath: modelsPath, ModelsStore: NewInMemoryCodingAgentModelsStore(),
		CatalogBaseURL: server.URL, AllowModelNetwork: true, RefreshOnCreate: new(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	allowNetwork, force := true, true
	if _, err := runtime.Refresh(context.Background(), &ModelsRefreshCallOptions{
		Providers: []string{"openrouter"}, AllowNetwork: &allowNetwork, Force: &force,
	}); err != nil {
		t.Fatal(err)
	}
	models := runtime.GetModels("openrouter")
	if len(models) != 1 || models[0].ID != "openrouter/auto" {
		t.Fatalf("OpenRouter models = %d entries, want only the allowed router model", len(models))
	}
	model := models[0]
	if model.ContextWindow != 4096 || model.MaxTokens != 2048 || model.Cost.Input != 10 || model.Cost.Output != 20 ||
		len(model.Cost.Tiers) != 1 || model.Cost.Tiers[0].InputTokensAbove != 10000 ||
		model.Cost.Tiers[0].Input != 30 || model.Cost.Tiers[0].Output != 40 {
		t.Fatalf("personalized model limits/prices = %+v", model)
	}
	if userRequests != 1 || userAuthorization != "Bearer user-key" {
		t.Fatalf("user-model requests = %d authorization = %q", userRequests, userAuthorization)
	}
	allowNetwork = false
	if _, err := runtime.Refresh(context.Background(), &ModelsRefreshCallOptions{
		Providers: []string{"openrouter"}, AllowNetwork: &allowNetwork,
	}); err != nil {
		t.Fatal(err)
	}
	if offlineModels := runtime.GetModels("openrouter"); len(offlineModels) != 1 || offlineModels[0].ID != "openrouter/auto" || userRequests != 1 {
		t.Fatalf("offline personalized models = %+v, user-list requests = %d", offlineModels, userRequests)
	}
}

func TestMergeCatalogModelsKeepsSameIdAcrossModelTypes(t *testing.T) {
	chat := &ai.Model{ID: "shared", Type: "chat", Provider: "openrouter"}
	image := &ai.Model{ID: "shared", Type: "image", Provider: "openrouter"}
	got := mergeCatalogModels([]*ai.Model{chat}, []*ai.Model{image})
	if len(got) != 2 || got[0] != chat || got[1] != image {
		t.Fatalf("merged model types = %+v, want chat and image entries with the shared id", got)
	}
}

func TestRemoteCatalogOverlayAndRefresh(t *testing.T) {
	var requests []*http.Request
	etag := `"v1"`
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests = append(requests, request)
		if request.Header.Get("if-none-match") == etag {
			writer.WriteHeader(http.StatusNotModified)
			return
		}
		writer.Header().Set("etag", etag)
		writer.Header().Set("last-modified", "Mon, 02 Jan 2006 15:04:05 GMT")
		_, _ = writer.Write([]byte(`[{"id":"remote-model","name":"Remote","api":"anthropic-messages","provider":"anthropic","reasoning":false,"input":["text"],"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0},"contextWindow":1000,"maxTokens":100}]`))
	}))
	defer server.Close()

	store := NewInMemoryCodingAgentModelsStore()
	base := catalogProvider(t)
	// No local generated-at: any stored overlay applies.
	wrapped := WithRemoteCatalog(base, server.URL, 0, false, nil)

	if wrapped.RefreshModels == nil {
		t.Fatal("refresh must be set")
	}
	// Refresh with an empty store: restores nothing, then fetches.
	ctx := context.Background()
	var persistErr error
	if err := wrapped.RefreshModels(&ai.RefreshModelsContext{
		AllowNetwork: true, Ctx: ctx, Publish: func(p ai.ModelsPublication) bool {
			if p.Update != nil {
				p.Update()
			}
			if p.Persist != nil {
				persistErr = store.Write(ctx, "anthropic", p.Persist)
			}
			return true
		},
	}); err != nil {
		t.Fatal(err)
	}
	if persistErr != nil {
		t.Fatalf("persist remote catalog: %v", persistErr)
	}
	if len(requests) != 1 {
		t.Fatalf("requests = %d", len(requests))
	}
	if requests[0].URL.Path != "/api/models/providers/anthropic" {
		t.Fatalf("url = %s", requests[0].URL)
	}
	if requests[0].Header.Get("if-none-match") != "" {
		t.Fatal("no validator on the first fetch")
	}
	// The remote model is merged over the baseline.
	models := wrapped.GetModels()
	found := false
	for _, model := range models {
		if model.ID == "remote-model" {
			found = true
		}
	}
	if !found {
		t.Fatalf("models = %+v", models)
	}
	// The persisted entry carries the etag and timestamps.
	stored, readErr := store.Read(ctx, "anthropic")
	if readErr != nil {
		t.Fatalf("read stored catalog: %v", readErr)
	}
	if stored == nil || stored.Etag == nil || *stored.Etag != etag || stored.CheckedAt == nil {
		t.Fatalf("stored = %+v", stored)
	}

	// A refresh within the freshness window skips the network.
	requests = nil
	if err := wrapped.RefreshModels(&ai.RefreshModelsContext{
		AllowNetwork: true, Ctx: ctx, Stored: stored,
		Publish: func(p ai.ModelsPublication) bool { return true },
	}); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 0 {
		t.Fatalf("requests = %d", len(requests))
	}

	// Force bypasses the window; the etag yields a 304 that only moves the
	// freshness timestamp.
	force := true
	persistErr = nil
	if err := wrapped.RefreshModels(&ai.RefreshModelsContext{
		AllowNetwork: true, Ctx: ctx, Stored: stored, Force: &force,
		Publish: func(p ai.ModelsPublication) bool {
			if p.Persist != nil {
				persistErr = store.Write(ctx, "anthropic", p.Persist)
			}
			return true
		},
	}); err != nil {
		t.Fatal(err)
	}
	if persistErr != nil {
		t.Fatalf("persist revalidated catalog: %v", persistErr)
	}
	if len(requests) != 1 || requests[0].Header.Get("if-none-match") != etag {
		t.Fatalf("requests = %d", len(requests))
	}
	revalidated, readErr := store.Read(ctx, "anthropic")
	if readErr != nil {
		t.Fatalf("read revalidated catalog: %v", readErr)
	}
	// Same-millisecond fetches can produce equal timestamps.
	if revalidated == nil || revalidated.CheckedAt == nil || *revalidated.CheckedAt < *stored.CheckedAt {
		t.Fatalf("checkedAt must move: %+v", revalidated)
	}
	if len(revalidated.Models) != len(stored.Models) {
		t.Fatalf("304 must keep the stored models: %+v", revalidated)
	}
}

func TestRemoteCatalog404AndError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	store := NewInMemoryCodingAgentModelsStore()
	ctx := context.Background()
	// pi v1.4.0 retains the body while invalidating freshness and the validator.
	lastModified := int64(500)
	etag := `"old"`
	stored := &ai.ModelsStoreEntry{
		Models: []*ai.Model{{ID: "gone", Provider: "p"}}, CheckedAt: &lastModified,
		LastModified: &lastModified, Etag: &etag,
	}
	if err := store.Write(ctx, "p", stored); err != nil {
		t.Fatal(err)
	}

	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "p", Name: "p", Single: funcStreams{},
		Models: []*ai.Model{{ID: "base", Provider: "p"}},
	})
	wrapped := WithRemoteCatalog(base, server.URL, 0, false, nil)
	var persistErr error
	if err := wrapped.RefreshModels(&ai.RefreshModelsContext{
		AllowNetwork: true, Ctx: ctx, Stored: stored,
		Publish: func(p ai.ModelsPublication) bool {
			if p.Persist != nil {
				persistErr = store.Write(ctx, "p", p.Persist)
			}
			return true
		},
	}); err != nil {
		t.Fatal(err)
	}
	if persistErr != nil {
		t.Fatalf("persist cleared catalog: %v", persistErr)
	}
	cleared, readErr := store.Read(ctx, "p")
	if readErr != nil {
		t.Fatalf("read cleared catalog: %v", readErr)
	}
	// core/remote-catalog-provider.ts spreads stored, including its models array.
	if cleared == nil || len(cleared.Models) != 1 || cleared.Models[0].ID != "gone" || cleared.Etag != nil ||
		cleared.LastModified == nil || *cleared.LastModified != 0 {
		t.Fatalf("cleared = %+v", cleared)
	}

	// A transient failure keeps the cached body and validator, and errors.
	failing := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()
	if err := store.Write(ctx, "p", stored); err != nil {
		t.Fatal(err)
	}
	wrapped = WithRemoteCatalog(base, failing.URL, 0, false, nil)
	persistErr = nil
	err := wrapped.RefreshModels(&ai.RefreshModelsContext{
		AllowNetwork: true, Ctx: ctx, Stored: stored,
		Publish: func(p ai.ModelsPublication) bool {
			if p.Persist != nil {
				persistErr = store.Write(ctx, "p", p.Persist)
			}
			return true
		},
	})
	if err == nil || !strings.Contains(err.Error(), "Model catalog request failed for p: 500") {
		t.Fatalf("err = %v", err)
	}
	if persistErr != nil {
		t.Fatalf("persist failed catalog: %v", persistErr)
	}
	kept, readErr := store.Read(ctx, "p")
	if readErr != nil {
		t.Fatalf("read kept catalog: %v", readErr)
	}
	if kept == nil || kept.Etag == nil || *kept.Etag != etag || len(kept.Models) != 1 {
		t.Fatalf("kept = %+v", kept)
	}
	if kept.CheckedAt == nil || stored.CheckedAt == nil || *kept.CheckedAt == *stored.CheckedAt {
		t.Fatal("checkedAt must move on failures")
	}
}

func TestModelRuntimeRefreshesBuiltinRemoteCatalogs(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		if request.URL.Path != "/api/models/providers/anthropic" {
			http.NotFound(writer, request)
			return
		}
		writer.Header().Set("Last-Modified", "Sat, 01 Jan 2033 00:00:00 GMT")
		_, _ = writer.Write([]byte(`[{"id":"remote-claude","name":"Remote Claude","api":"anthropic-messages","baseUrl":"https://api.anthropic.com","input":["text"],"contextWindow":8192,"maxTokens":2048,"cost":{"input":1,"output":2,"cacheRead":0,"cacheWrite":0}}]`))
	}))
	defer server.Close()
	credentials := newMemoryCredentialStore()
	credentials.entries["anthropic"] = &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "anthropic-key"}}
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true, Credentials: credentials,
		ModelsStore: NewInMemoryCodingAgentModelsStore(), CatalogBaseURL: server.URL,
		AllowModelNetwork: true, RefreshOnCreate: new(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	allowNetwork, force := true, true
	result, err := runtime.Refresh(context.Background(), &ModelsRefreshCallOptions{
		Providers: []string{"anthropic"}, AllowNetwork: &allowNetwork, Force: &force,
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshErr := result.Errors["anthropic"]; refreshErr != nil {
		t.Fatalf("refresh error: %v", refreshErr)
	}
	if model := runtime.GetModel("anthropic", "remote-claude"); model == nil || model.ContextWindow != 8192 {
		t.Fatalf("remote model = %+v, want remote catalog overlay; requests=%d; err=%s", model, requests, runtime.GetError())
	}
}

// TestCreateModelRuntimeOfflineCreateLoadsTheStoreWithoutNetwork pins the
// mechanism D220 relies on: an interactive create runs the refresh with the
// network disabled, so it restores the persisted overlay without any request.
func TestCreateModelRuntimeOfflineCreateLoadsTheStoreWithoutNetwork(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		_, _ = writer.Write([]byte(`[{"id":"remote-model"}]`))
	}))
	defer server.Close()

	ctx := context.Background()
	store := NewInMemoryCodingAgentModelsStore()
	lastModified := int64(9_999_999_999_999) // newer than the embedded generated-at
	entry := &ai.ModelsStoreEntry{
		Models: []*ai.Model{{
			ID: "cached-model", Name: "Cached", API: ai.APIAnthropicMessages, Provider: "anthropic",
			Input: []string{"text"}, ContextWindow: 4096, MaxTokens: 1024,
		}},
		LastModified: &lastModified,
	}
	if err := store.Write(ctx, "anthropic", entry); err != nil {
		t.Fatal(err)
	}
	credentials := newMemoryCredentialStore()
	credentials.entries["anthropic"] = &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "anthropic-key"}}

	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true, Credentials: credentials,
		ModelsStore: store, CatalogBaseURL: server.URL,
		AllowModelNetwork: false, RefreshOnCreate: new(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	if requests != 0 {
		t.Fatalf("offline create must not fetch: requests=%d", requests)
	}
	if model := runtime.GetModel("anthropic", "cached-model"); model == nil || model.ContextWindow != 4096 {
		t.Fatalf("stored overlay not restored: %+v", model)
	}
}

func TestRemoteCatalogStaleOverlayIgnored(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write([]byte(`[{"id":"remote"}]`))
	}))
	defer server.Close()
	ctx := context.Background()
	// A local generated-at newer than the stored overlay ignores the overlay.
	lastModified := int64(100)
	generatedAt := int64(200)
	stored := &ai.ModelsStoreEntry{Models: []*ai.Model{{ID: "stale", Provider: "p"}}, LastModified: &lastModified}
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "p", Name: "p", Single: funcStreams{},
		Models: []*ai.Model{{ID: "base", Provider: "p"}},
	})
	wrapped := WithRemoteCatalog(base, server.URL, generatedAt, true, nil)
	if err := wrapped.RefreshModels(&ai.RefreshModelsContext{
		AllowNetwork: false, Ctx: ctx, Stored: stored,
		Publish: func(p ai.ModelsPublication) bool {
			if p.Update != nil {
				p.Update()
			}
			return true
		},
	}); err != nil {
		t.Fatal(err)
	}
	for _, model := range wrapped.GetModels() {
		if model.ID == "stale" {
			t.Fatal("stale overlay must not apply")
		}
	}
}

func TestBuiltinSlashCommands(t *testing.T) {
	names := make([]string, 0, len(BuiltinSlashCommands))
	for _, command := range BuiltinSlashCommands {
		names = append(names, command.Name)
		if command.Description == "" {
			t.Errorf("%s must have a description", command.Name)
		}
	}
	want := []string{
		"settings", "model", "tree", "thinking", "scoped-models", "export", "import", "copy", "name", "session",
		"changelog", "goal", "features", "tools", "loop", "tasks", "hotkeys", "fork", "clone", "tail", "trust",
		"login", "logout", "new", "compact", "resume", "reload", "quit",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("commands = %v, want %v", names, want)
	}
	for _, command := range BuiltinSlashCommands {
		if command.Name == "permissions" {
			t.Fatal("permissions is extension-owned in pi, not a built-in command")
		}
	}
	if got := BuiltinSlashCommands[len(BuiltinSlashCommands)-1].Description; got != "Quit "+AppName {
		t.Fatalf("quit description = %q, want %q", got, "Quit "+AppName)
	}
}

// TestMergeCatalogModels pins mergeCatalogModels' semantics and its cost:
// remote entries replace the baseline entry at its original position, new ids
// append, and the merge is linear (upstream mergeModels was a findIndex per
// remote model, quadratic in catalog size; c34f2d6ad). The upstream merge keys
// by `type\0id`; the port is a chat-only catalog, so the type component is
// constant and id keying is equivalent.
func TestMergeCatalogModels(t *testing.T) {
	build := func(count int) []*ai.Model {
		models := make([]*ai.Model, 0, count)
		for i := range count {
			models = append(models, &ai.Model{ID: fmt.Sprintf("m%d", i), Provider: "p"})
		}
		return models
	}

	baseline := build(10)
	dynamic := []*ai.Model{
		{ID: "m3", Provider: "p"},     // replaces in place
		{ID: "remote", Provider: "p"}, // appends
	}
	merged := mergeCatalogModels(baseline, dynamic)
	if len(merged) != 11 {
		t.Fatalf("merged = %d models, want 11", len(merged))
	}
	if merged[3].ID != "m3" {
		t.Fatalf("replacement landed at %d (%s), want in place at 3", 3, merged[3].ID)
	}
	if merged[10].ID != "remote" {
		t.Fatalf("new id landed at %d (%s), want appended at 10", 10, merged[10].ID)
	}
	// A duplicate inside the baseline keeps the first position and the last value.
	dup := mergeCatalogModels([]*ai.Model{{ID: "a", Provider: "p"}, {ID: "a", Provider: "p", Name: "second"}}, nil)
	if len(dup) != 1 || dup[0].Name != "second" {
		t.Fatalf("baseline duplicate = %+v", dup)
	}

	// The lookup must be linear: the findIndex-per-model version costs ~2e9
	// comparisons at this fixture size, far past the bound; the map version
	// takes tens of milliseconds. (Quadratic time allocates nothing, so this
	// probe is wall clock, not AllocsPerRun.)
	prefixed := func(count int, prefix string) []*ai.Model {
		models := make([]*ai.Model, 0, count)
		for i := range count {
			models = append(models, &ai.Model{ID: prefix + strconv.Itoa(i), Provider: "p"})
		}
		return models
	}
	big, additions := build(100000), prefixed(20000, "r")
	start := time.Now()
	mergedBig := mergeCatalogModels(big, additions)
	elapsed := time.Since(start)
	if len(mergedBig) != len(big)+len(additions) {
		t.Fatalf("merged = %d models, want %d", len(mergedBig), len(big)+len(additions))
	}
	if elapsed > time.Second {
		t.Fatalf("merge of 120k models took %v; the id lookup is not linear", elapsed)
	}
}

// pi v1.4.0 refreshModels receives a required AbortSignal, so a Go caller that
// omits RefreshModelsContext.Ctx gets the wrappers' background fallback; the
// nil check must cover every use (it used to run after a direct Ctx.Err()).
func TestRemoteCatalogRefreshToleratesMissingContext(t *testing.T) {
	noPanic := func(t *testing.T) {
		if recovered := recover(); recovered != nil {
			t.Fatalf("refresh panicked on a missing context: %v", recovered)
		}
	}
	fetch := func(context.Context, *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`[]`))}, nil
	}
	base := catalogProvider(t)
	remote := WithRemoteCatalog(base, "https://catalog.invalid", 0, false, fetch)
	func() {
		defer noPanic(t)
		if err := remote.RefreshModels(&ai.RefreshModelsContext{
			AllowNetwork: true,
			Publish:      func(ai.ModelsPublication) bool { return true },
		}); err != nil {
			t.Fatalf("remote refresh: %v", err)
		}
	}()

	personalized := WithPersonalizedCatalog(catalogProvider(t),
		func(catalog []*ai.Model, _ *ai.RefreshModelsContext) ([]*ai.Model, error) { return catalog, nil },
		"https://catalog.invalid", 0, false, fetch)
	func() {
		defer noPanic(t)
		if err := personalized.RefreshModels(&ai.RefreshModelsContext{
			AllowNetwork: true,
			Publish:      func(ai.ModelsPublication) bool { return true },
		}); err != nil {
			t.Fatalf("personalized refresh: %v", err)
		}
	}()
}

// pi v1.4.0 remote-catalog-provider.ts evaluates Date.now() - checkedAt with
// JavaScript Number arithmetic; an int64 underflow must not make stale data fresh.
func TestRemoteCatalogMinimumCheckedAtTriggersRefresh(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	checkedAt, lastModified := int64(math.MinInt64), int64(1)
	stored := &ai.ModelsStoreEntry{
		Models:       []*ai.Model{{ID: "cached", Provider: "anthropic"}},
		CheckedAt:    &checkedAt,
		LastModified: &lastModified,
	}
	provider := WithRemoteCatalog(catalogProvider(t), server.URL, 0, false, nil)
	if err := provider.RefreshModels(&ai.RefreshModelsContext{
		AllowNetwork: true,
		Ctx:          context.Background(),
		Stored:       stored,
		Publish:      func(ai.ModelsPublication) bool { return true },
	}); err != nil {
		t.Fatal(err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want one revalidation for stale minimum checkedAt", requests)
	}
}

// pi v1.4.0 (4a080252), core/remote-catalog-provider.ts publishes an overlay
// through context.publish's update callback. Go model readers and refresh
// workers run concurrently, so wrapper overlays need the same synchronization
// as ai.CreateProvider's dynamic catalog. Publication callbacks may read models.
func TestCatalogWrapperRefreshSynchronizesReads(t *testing.T) {
	for _, personalized := range []bool{false, true} {
		t.Run(fmt.Sprintf("personalized=%t", personalized), func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			var startedOnce, releaseOnce sync.Once
			releaseFetch := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(releaseFetch)
			fetch := func(context.Context, *http.Request) (*http.Response, error) {
				startedOnce.Do(func() { close(started) })
				<-release
				return &http.Response{
					StatusCode: http.StatusOK, Header: make(http.Header),
					Body: io.NopCloser(strings.NewReader(`[{"id":"fresh","type":"image"}]`)),
				}, nil
			}
			base := ai.CreateProvider(ai.CreateProviderOptions{ID: "p"})
			provider := WithRemoteCatalog(base, "https://catalog.invalid", 0, false, fetch)
			if personalized {
				provider = WithPersonalizedCatalog(base, func(models []*ai.Model, _ *ai.RefreshModelsContext) ([]*ai.Model, error) {
					return models, nil
				}, "https://catalog.invalid", 0, false, fetch)
			}
			refreshDone := make(chan error, 1)
			go func() {
				refreshDone <- provider.RefreshModels(&ai.RefreshModelsContext{
					Ctx: context.Background(), AllowNetwork: true,
					Stored: &ai.ModelsStoreEntry{Models: []*ai.Model{{ID: "restored", Provider: "p"}}},
					Publish: func(publication ai.ModelsPublication) bool {
						if publication.Update != nil {
							publication.Update()
						}
						provider.GetAllModels() // reentrant publication control
						return true
					},
				})
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("refresh fetch did not start")
			}
			readDone := make(chan struct{})
			go func() {
				defer close(readDone)
				provider.GetAllModels()
			}()
			releaseFetch()
			var err error
			select {
			case err = <-refreshDone:
			case <-time.After(2 * time.Second):
				t.Fatal("refresh did not finish")
			}
			select {
			case <-readDone:
			case <-time.After(2 * time.Second):
				t.Fatal("concurrent model read did not finish")
			}
			if err != nil {
				t.Fatal(err)
			}
			models := provider.GetAllModels()
			if len(models) != 1 || models[0].ID != "fresh" || models[0].Type != "image" {
				t.Fatalf("refreshed models = %+v, want fresh image model", models)
			}
		})
	}
}
