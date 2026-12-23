package coding

import (
	ctxpkg "context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

// Round 100 tests: the ModelRuntime composition/availability/credential
// synchronization and ai.Models login/logout.

// pi v1.4.0 credential-print.ts passes minOAuthValidityMs when it is zero.
func TestModelRuntimeGetAuthPreservesExplicitZeroOAuthValidity(t *testing.T) {
	store := newMemoryCredentialStore()
	store.entries["p"] = &ai.Credential{Type: ai.CredentialOAuth, OAuth: &ai.OAuthCredential{
		Refresh: "r1", Access: "a1", Expires: time.Now().Add(time.Minute).UnixMilli()}}
	provider := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "p", Name: "P",
		Auth: ai.ProviderAuth{OAuth: &ai.OAuthAuth{
			Refresh: func(ctxpkg.Context, *ai.OAuthCredential) (*ai.OAuthCredential, error) {
				return &ai.OAuthCredential{
					Refresh: "r2", Access: "a2", Expires: time.Now().Add(4 * time.Minute).UnixMilli()}, nil
			},
			ToAuth: func(credential *ai.OAuthCredential) (*ai.ModelAuth, error) {
				return &ai.ModelAuth{APIKey: credential.Access}, nil
			},
		}},
	})
	models := ai.CreateModels(&ai.CreateModelsOptions{Credentials: store})
	models.SetProvider(provider)
	runtime := &ModelRuntime{models: models}
	zero := int64(0)
	_, err := runtime.GetAuth("p", &ModelRuntimeAuthOverrides{MinOAuthValidityMS: &zero})
	if err == nil || err.Error() != "OAuth refresh returned a token that expires too soon for p" {
		t.Fatalf("GetAuth error = %v, want too-soon error for explicit zero validity", err)
	}
}

// pi v1.4.0 packages/coding-agent/src/cli/auth-check.ts classifies refresh errors as invalid_state.
func TestCheckProviderAuthRefreshFailureIsInvalid(t *testing.T) {
	store := newMemoryCredentialStore()
	store.entries["p"] = &ai.Credential{Type: ai.CredentialOAuth, OAuth: &ai.OAuthCredential{
		Refresh: "r1", Access: "a1", Expires: time.Now().Add(time.Minute).UnixMilli()}}
	provider := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "p", Name: "P",
		Auth: ai.ProviderAuth{OAuth: &ai.OAuthAuth{
			Refresh: func(ctxpkg.Context, *ai.OAuthCredential) (*ai.OAuthCredential, error) {
				return nil, errors.New("refresh failed")
			},
			ToAuth: func(credential *ai.OAuthCredential) (*ai.ModelAuth, error) {
				return &ai.ModelAuth{APIKey: credential.Access}, nil
			},
		}},
	})
	models := ai.CreateModels(&ai.CreateModelsOptions{Credentials: store})
	models.SetProvider(provider)
	runtime := &ModelRuntime{models: models, config: &ModelConfig{}}
	providerID := "p"
	result, err := CheckProviderAuth(&Args{Provider: &providerID}, runtime, true)
	if err != nil {
		t.Fatalf("CheckProviderAuth error = %v, want classified result", err)
	}
	if result.Status != AuthCheckInvalid || result.Reason != AuthReasonInvalidState {
		t.Fatalf("CheckProviderAuth = %+v, want invalid_state", result)
	}
}

func TestModelsLoginLogout(t *testing.T) {
	ctx := ctxpkg.Background()
	store := newMemoryCredentialStore()
	var prompted []string
	modelProvider := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "p", Name: "P", Models: nil,
		Auth: ai.ProviderAuth{
			APIKey: &ai.ApiKeyAuth{
				Login: func(interaction *ai.AuthInteraction) (*ai.ApiKeyCredential, error) {
					key, err := interaction.Prompt(ai.AuthPrompt{Type: ai.AuthPromptSecret, Message: "Enter API key"})
					if err != nil {
						return nil, err
					}
					prompted = append(prompted, key)
					return &ai.ApiKeyCredential{Key: key, Env: ai.ProviderEnv{"REGION": "eu"}}, nil
				},
			},
			OAuth: &ai.OAuthAuth{
				Name: "P OAuth",
				Login: func(interaction *ai.AuthInteraction) (*ai.OAuthCredential, error) {
					return &ai.OAuthCredential{
						Access: "access-1", Refresh: "refresh-1", Expires: 1}, nil
				},
			},
		},
	})
	models := ai.CreateModels(&ai.CreateModelsOptions{Credentials: store})
	models.SetProvider(modelProvider)

	credential, err := models.Login("p", ai.AuthTypeAPIKey, &ai.AuthInteraction{
		Ctx: ctx,
		Prompt: func(prompt ai.AuthPrompt) (string, error) {
			return "sk-entered", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if credential.APIKey == nil || credential.APIKey.Key != "sk-entered" || credential.APIKey.Env["REGION"] != "eu" {
		t.Fatalf("credential = %+v", credential)
	}
	if len(prompted) != 1 || prompted[0] != "sk-entered" {
		t.Fatalf("prompted = %v", prompted)
	}
	stored, err := store.Read(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	if stored == nil || stored.APIKey.Key != "sk-entered" {
		t.Fatalf("stored = %+v", stored)
	}

	// OAuth login stores an OAuth credential.
	credential, err = models.Login("p", ai.AuthTypeOAuth, &ai.AuthInteraction{Ctx: ctx})
	if err != nil || credential.Type != ai.CredentialOAuth || credential.OAuth.Access != "access-1" {
		t.Fatalf("credential = %+v err = %v", credential, err)
	}
	stored, err = store.Read(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	if stored == nil || stored.Type != ai.CredentialOAuth {
		t.Fatalf("stored = %+v", stored)
	}

	// An unknown provider, a method without login, and store failures error.
	if _, err := models.Login("nope", ai.AuthTypeAPIKey, &ai.AuthInteraction{Ctx: ctx}); err == nil ||
		err.Error() != "Unknown provider: nope" {
		t.Fatalf("err = %v", err)
	}
	noLogin := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "nologin", Name: "No Login", Models: nil,
		Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{Name: "env only"}},
	})
	models.SetProvider(noLogin)
	if _, err := models.Login("nologin", ai.AuthTypeAPIKey, &ai.AuthInteraction{Ctx: ctx}); err == nil ||
		err.Error() != "No Login does not support api_key login" {
		t.Fatalf("err = %v", err)
	}
	if _, err := models.Login("nologin", ai.AuthTypeOAuth, &ai.AuthInteraction{Ctx: ctx}); err == nil ||
		err.Error() != "No Login does not support oauth login" {
		t.Fatalf("err = %v", err)
	}

	store.modifyErr = errors.New("disk full")
	if _, err := models.Login("p", ai.AuthTypeAPIKey, &ai.AuthInteraction{
		Ctx:    ctx,
		Prompt: func(ai.AuthPrompt) (string, error) { return "k", nil },
	}); err == nil || !strings.Contains(err.Error(), "Credential store modify failed for p") {
		t.Fatalf("err = %v", err)
	}
	store.modifyErr = nil

	// A cancelled context aborts before the mutation.
	cancelled, cancel := ctxpkg.WithCancel(ctx)
	cancel()
	if _, err := models.Login("p", ai.AuthTypeAPIKey, &ai.AuthInteraction{Ctx: cancelled}); !errors.Is(err, ctxpkg.Canceled) {
		t.Fatalf("err = %v", err)
	}

	// Logout deletes; store failures wrap.
	if err := models.Logout(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	stored, err = store.Read(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	if stored != nil {
		t.Fatalf("stored = %+v", stored)
	}
	store.deleteErr = errors.New("locked")
	if err := models.Logout(ctx, "p"); err == nil || !strings.Contains(err.Error(), "Credential store delete failed for p") {
		t.Fatalf("err = %v", err)
	}
	store.deleteErr = nil
}

func TestModelRuntimeGetAuthForModelHeaders(t *testing.T) {
	dir := t.TempDir()
	modelsPath := filepath.Join(dir, "models.json")
	if err := os.WriteFile(modelsPath, []byte(`{"providers":{"alpha":{
		"baseUrl":"https://beta.example.com",
		"headers":{"X-Provider":"p"},
		"models":[{"id":"alpha-model","headers":{"X-Model":"m"}}]
	}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		ModelsPath:      modelsPath,
		RefreshOnCreate: new(false),
		Credentials:     newMemoryCredentialStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	stub := stubProvider("alpha")
	runtime.defaults["alpha"] = stub
	runtime.builtins["alpha"] = stub
	runtime.recomposeProvider("alpha")

	model := runtime.GetModel("alpha", "alpha-model")
	if model == nil {
		t.Fatal("model missing")
	}
	// Provider headers are not part of the model header set; the model's own
	// headers are.
	resolution, err := runtime.GetAuthForModel(model, &ModelRuntimeAuthOverrides{APIKey: "sk-1"})
	if err != nil || resolution == nil {
		t.Fatalf("resolution = %+v err = %v", resolution, err)
	}
	if resolution.Auth.APIKey != "sk-1" || resolution.Auth.Headers["X-Model"] == nil ||
		*resolution.Auth.Headers["X-Model"] != "m" {
		t.Fatalf("resolution = %+v", resolution)
	}
	// Provider headers arrive through the composed auth path (upstream merges
	// them in composeApiKeyAuth), while model headers are merged here.
	if resolution.Auth.Headers["X-Provider"] == nil || *resolution.Auth.Headers["X-Provider"] != "p" {
		t.Fatalf("provider headers missing: %+v", resolution.Auth.Headers)
	}
}

// Reference: pi v1.7.0 fb0fe823 core/model-runtime.ts getError iterates
// `this.compositionErrors`, a Map that rebuildProviders fills by walking
// providerIds() and that composeProvider maintains with delete+set, so the
// joined text lists providers in composition order and is stable across calls.
// The port joined a Go map, whose order is random, so the same failures
// produced one of three orderings over 40 runs and the selector's stored error
// text changed between refreshes that found the same problems (D619).
func TestModelRuntimeGetErrorListsProvidersDeterministically(t *testing.T) {
	runtime := &ModelRuntime{
		config:            LoadModelConfig(""),
		compositionErrors: map[string]string{},
	}
	runtime.compositionErrors["zeta"] = "z failed"
	runtime.compositionErrors["alpha"] = "a failed"
	runtime.compositionErrors["mike"] = "m failed"
	// An error recorded outside a rebuild has no position, so the fallback order
	// is sorted by provider and the text is still the same on every call.
	want := "Provider \"alpha\": a failed\n\nProvider \"mike\": m failed\n\nProvider \"zeta\": z failed"
	for run := range 60 {
		if got := runtime.GetError(); got != want {
			t.Fatalf("run %d: GetError() = %q, want %q", run, got, want)
		}
	}

	// A rebuild records the order it composed in, which is the models.json
	// declaration order; the text follows it.
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	body := `{"providers":{
		"zprov":{"models":[{"id":"m1","api":"openai-completions"}]},
		"aprov":{"models":[{"id":"m2","api":"openai-completions"}]},
		"mprov":{"models":[{"id":"m3","api":"openai-completions"}]}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var rebuilt string
	for run := range 20 {
		built, err := CreateModelRuntime(CreateModelRuntimeOptions{
			ModelsPath:      path,
			RefreshOnCreate: new(bool),
			ModelsStore:     NewInMemoryCodingAgentModelsStore(),
		})
		if err != nil {
			t.Fatal(err)
		}
		text := built.GetError()
		if text == "" {
			t.Fatal("the broken providers should record a composition error")
		}
		if run == 0 {
			rebuilt = text
			continue
		}
		if text != rebuilt {
			t.Fatalf("run %d: GetError() = %q, first build was %q", run, text, rebuilt)
		}
	}
	zpos := strings.Index(rebuilt, "zprov")
	apos := strings.Index(rebuilt, "aprov")
	mpos := strings.Index(rebuilt, "mprov")
	if zpos < 0 || apos < 0 || mpos < 0 || !(zpos < apos && apos < mpos) {
		t.Fatalf("GetError() = %q, want zprov, aprov, mprov in declaration order", rebuilt)
	}
}

// pi v1.10.0 23b38e60d core/model-runtime.ts runAvailabilityRefresh awaits a
// Promise.all of getAvailable, checkAuth and credentials.list; any provider
// error rejects that await, leaves the previous snapshot untouched and
// queueAvailabilityRefresh records the error. The Go port ignored per-provider
// errors, replaced the snapshot with empty auth and returned success.
type providerReadErrorStore struct {
	*memoryCredentialStore
	providerID string
	err        error
}

func (s *providerReadErrorStore) Read(ctx ctxpkg.Context, providerID string) (*ai.Credential, error) {
	if s.providerID == providerID && s.err != nil {
		return nil, s.err
	}
	return s.memoryCredentialStore.Read(ctx, providerID)
}

func TestModelRuntimeProviderAvailabilityErrorKeepsSnapshot(t *testing.T) {
	store := &providerReadErrorStore{memoryCredentialStore: newMemoryCredentialStore()}
	if _, err := store.Modify(ctxpkg.Background(), "alpha", func(*ai.Credential) (*ai.Credential, error) {
		return &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "sk-1"}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true,
		RefreshOnCreate:   new(false),
		Credentials:       store,
		ModelsStore:       NewInMemoryCodingAgentModelsStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	stub := stubProvider("alpha")
	runtime.defaults = map[string]*ai.Provider{"alpha": stub}
	runtime.builtins = map[string]*ai.Provider{"alpha": stub}
	runtime.recomposeProvider("alpha")
	runtime.queueAvailabilityRefresh(ctxpkg.Background())
	before := runtime.GetAvailableSnapshot()
	if len(before) != 1 {
		t.Fatalf("fixture available = %+v", before)
	}
	store.providerID, store.err = "alpha", errors.New("credential read failed")

	available, err := runtime.GetAvailable(ctxpkg.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "credential read failed") {
		t.Fatalf("GetAvailable error = %v, want the credential read failure", err)
	}
	if len(available) != 0 {
		t.Fatalf("failed refresh returned models: %+v", available)
	}
	if after := runtime.GetAvailableSnapshot(); len(after) != len(before) {
		t.Fatalf("failed refresh replaced the snapshot: %d -> %d", len(before), len(after))
	}
	if message := runtime.GetError(); !strings.HasPrefix(message, "Availability refresh: ") ||
		!strings.Contains(message, "credential read failed") {
		t.Fatalf("GetError() = %q, want the recorded availability error", message)
	}
}

// pi v1.10.0 23b38e60d core/model-runtime.ts providerIds() includes
// `...this.virtualModels.keys()`, so a full rebuild keeps a provider that only
// a registered virtual model defines. The Go provider list omitted virtual
// providers, and a full Refresh dropped the provider and its virtual model.
func TestModelRuntimeRefreshKeepsVirtualOnlyProvider(t *testing.T) {
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true,
		RefreshOnCreate:   new(false),
		Credentials:       newMemoryCredentialStore(),
		ModelsStore:       NewInMemoryCodingAgentModelsStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.defaults = map[string]*ai.Provider{}
	runtime.builtins = map[string]*ai.Provider{}
	runtime.models.ReplaceProviders(nil)
	if err := runtime.RegisterVirtualModel(VirtualModelDefinition{
		Provider: "router-only", ID: "only", Name: "Only",
		Route: func(ModelRouteRequest) (ModelRoute, error) { return ModelRoute{}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	if runtime.GetProvider("router-only") == nil || runtime.GetModel("router-only", "only") == nil {
		t.Fatal("fixture lost the virtual-only provider before refresh")
	}
	allowNetwork := false
	if _, err := runtime.Refresh(ctxpkg.Background(), &ModelsRefreshCallOptions{AllowNetwork: &allowNetwork}); err != nil {
		t.Fatal(err)
	}
	if runtime.GetProvider("router-only") == nil || runtime.GetModel("router-only", "only") == nil {
		t.Fatal("full refresh dropped the virtual-only provider")
	}
}

// pi v1.10.0 23b38e60d core/model-runtime.ts treats options.providers as
// truthy: an explicit empty array takes the partial-provider path, refreshes
// no providers and runs no availability pass. The Go port tested len > 0,
// conflated an explicit empty slice with omitted providers and ran a full
// rebuild plus availability refresh.
func TestModelRuntimeRefreshEmptyProviderListDoesNotRefreshAvailability(t *testing.T) {
	alpha := stubProvider("alpha")
	var checks atomic.Int32
	original := alpha.Auth.APIKey
	alpha.Auth.APIKey = &ai.ApiKeyAuth{
		Name:    original.Name,
		Resolve: original.Resolve,
		Check: func(ai.AuthResolveInput) (*ai.AuthCheck, error) {
			checks.Add(1)
			return nil, nil
		},
	}
	runtime := runtimeWithProviders(t, alpha)
	allowNetwork := false
	if _, err := runtime.Refresh(ctxpkg.Background(), &ModelsRefreshCallOptions{
		Providers: []string{}, AllowNetwork: &allowNetwork,
	}); err != nil {
		t.Fatal(err)
	}
	if got := checks.Load(); got != 0 {
		t.Fatalf("availability check ran %d times for an explicit empty provider list, want 0", got)
	}
}

func modelRuntimeSyncTestModel(providerID, id string, contextWindow int64) *ai.Model {
	return &ai.Model{
		ID: id, Name: id, API: ai.APIOpenAICompletions, Provider: providerID,
		BaseURL: "https://example.test/v1", Input: []string{"text"},
		ContextWindow: contextWindow, MaxTokens: 100,
	}
}

func modelRuntimeSyncTestProvider(id string, getModels func() []*ai.Model, check func(ai.AuthResolveInput) (*ai.AuthCheck, error)) *ai.Provider {
	auth := &ai.ApiKeyAuth{
		Name: "API key",
		Login: func(*ai.AuthInteraction) (*ai.ApiKeyCredential, error) {
			return &ai.ApiKeyCredential{Key: id + "-key"}, nil
		},
		Check: check,
		Resolve: func(input ai.AuthResolveInput) (*ai.AuthResult, error) {
			if input.Credential == nil || input.Credential.Key == "" {
				return nil, nil
			}
			return &ai.AuthResult{
				Auth:   ai.ModelAuth{APIKey: input.Credential.Key},
				Source: "stored",
			}, nil
		},
	}
	if check == nil {
		auth.Check = func(input ai.AuthResolveInput) (*ai.AuthCheck, error) {
			if input.Credential == nil || input.Credential.Key == "" {
				return nil, nil
			}
			return &ai.AuthCheck{Source: "stored", Type: ai.AuthTypeAPIKey}, nil
		}
	}
	return ai.CreateProvider(ai.CreateProviderOptions{
		ID: id, Name: id, Auth: ai.ProviderAuth{APIKey: auth},
		ModelsGetter: getModels,
		Single:       funcStreams{},
	})
}

func modelRuntimeInstallSyncTestProviders(t *testing.T, runtime *ModelRuntime, providers ...*ai.Provider) {
	t.Helper()
	runtime.defaults = map[string]*ai.Provider{}
	runtime.builtins = map[string]*ai.Provider{}
	for _, provider := range providers {
		runtime.defaults[provider.ID] = provider
		runtime.builtins[provider.ID] = provider
	}
	runtime.models.ReplaceProviders(nil)
	runtime.rebuildProviders()
}

// pi v1.11.0 4a3cb6112 (d88ca8666) core/model-runtime.ts: a scoped refresh
// keeps the last filtered snapshot for other providers until the scoped check
// succeeds, so a provider's credential filter holds during refresh, cancellation
// and login.
// Upstream test: model-runtime-credential-sync.test.ts
// "preserves another credential's model filter during %s".
func TestModelRuntimeScopedRefreshPreservesModelFilter(t *testing.T) {
	for _, operation := range []string{"refresh", "cancel", "login"} {
		t.Run(operation, func(t *testing.T) {
			store := newMemoryCredentialStore()
			store.entries["target"] = &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "target-key"}}
			store.entries["restricted"] = &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "limited"}}

			runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
				DisableModelsJSON: true,
				RefreshOnCreate:   new(false),
				Credentials:       store,
				ModelsStore:       NewInMemoryCodingAgentModelsStore(),
			})
			if err != nil {
				t.Fatal(err)
			}
			visibleIDs := func() []string {
				var ids []string
				for _, model := range runtime.GetAvailableSnapshot() {
					if model.Provider == "restricted" {
						ids = append(ids, model.ID)
					}
				}
				return ids
			}

			restricted := modelRuntimeSyncTestProvider("restricted", func() []*ai.Model {
				return []*ai.Model{
					modelRuntimeSyncTestModel("restricted", "dynamic", 1000),
					modelRuntimeSyncTestModel("restricted", "excluded", 1000),
				}
			}, nil)
			restricted.FilterModels = func(models []*ai.Model, credential *ai.Credential) []*ai.Model {
				if credential != nil && credential.Type == ai.CredentialAPIKey &&
					credential.APIKey != nil && credential.APIKey.Key == "limited" {
					return models[:1]
				}
				return models
			}

			ctx, cancel := ctxpkg.WithCancel(ctxpkg.Background())
			defer cancel()
			var duringRefresh []string
			target := modelRuntimeSyncTestProvider("target", func() []*ai.Model {
				return []*ai.Model{modelRuntimeSyncTestModel("target", "dynamic", 1000)}
			}, nil)
			target.RefreshModels = func(refresh *ai.RefreshModelsContext) error {
				if !refresh.AllowNetwork {
					return nil
				}
				duringRefresh = visibleIDs()
				if operation == "cancel" {
					cancel()
				}
				return nil
			}
			modelRuntimeInstallSyncTestProviders(t, runtime, restricted, target)

			allowNetwork := false
			if _, err := runtime.Refresh(ctxpkg.Background(), &ModelsRefreshCallOptions{AllowNetwork: &allowNetwork}); err != nil {
				t.Fatal(err)
			}
			if got := visibleIDs(); len(got) != 1 || got[0] != "dynamic" {
				t.Fatalf("initial visible restricted models = %v, want [dynamic]", got)
			}

			if operation == "login" {
				if _, err := runtime.Login("target", ai.AuthTypeAPIKey, &ai.AuthInteraction{
					Prompt: func(ai.AuthPrompt) (string, error) { return "unused", nil },
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				allowNetwork = true
				result, err := runtime.Refresh(ctx, &ModelsRefreshCallOptions{
					Providers: []string{"target"}, AllowNetwork: &allowNetwork,
				})
				if err != nil {
					t.Fatal(err)
				}
				if result.Aborted != (operation == "cancel") {
					t.Fatalf("refresh aborted = %v, want %v", result.Aborted, operation == "cancel")
				}
				if len(duringRefresh) != 1 || duringRefresh[0] != "dynamic" {
					t.Fatalf("visible during refresh = %v, want [dynamic]", duringRefresh)
				}
			}
			if got := visibleIDs(); len(got) != 1 || got[0] != "dynamic" {
				t.Fatalf("visible restricted models after %s = %v, want [dynamic]", operation, got)
			}
		})
	}
}

// pi v1.11.0 4a3cb6112 core/model-runtime.ts filteredCatalog keeps eligibility
// by provider and ID against the current catalog: a retained model uses its
// latest definition, a removed one disappears, and a new one waits for the
// credential check. A cancelled check does not roll catalog changes back.
// Upstream test: model-runtime-credential-sync.test.ts
// "reports cancellation that occurs during provider-scoped availability".
func TestModelRuntimeScopedRefreshDropsStaleModels(t *testing.T) {
	store := newMemoryCredentialStore()
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true,
		RefreshOnCreate:   new(false),
		Credentials:       store,
		ModelsStore:       NewInMemoryCodingAgentModelsStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	const providerID = "cancelled-availability"
	var catalog []*ai.Model
	catalog = []*ai.Model{
		modelRuntimeSyncTestModel(providerID, "dynamic", 1000),
		modelRuntimeSyncTestModel(providerID, "removed", 1000),
	}
	var blockAvailability bool
	started := make(chan struct{})
	var startedOnce atomic.Bool
	provider := modelRuntimeSyncTestProvider(providerID, func() []*ai.Model {
		return catalog
	}, func(input ai.AuthResolveInput) (*ai.AuthCheck, error) {
		if blockAvailability {
			if startedOnce.CompareAndSwap(false, true) {
				close(started)
			}
			<-input.Ctx2.Done()
			return nil, input.Ctx2.Err()
		}
		if input.Credential == nil || input.Credential.Key == "" {
			return nil, nil
		}
		return &ai.AuthCheck{Source: "stored", Type: ai.AuthTypeAPIKey}, nil
	})
	provider.RefreshModels = func(refresh *ai.RefreshModelsContext) error {
		if !blockAvailability {
			return nil
		}
		refresh.Publish(ai.ModelsPublication{Update: func() {
			catalog = []*ai.Model{
				modelRuntimeSyncTestModel(providerID, "dynamic", 2000),
				modelRuntimeSyncTestModel(providerID, "added", 1000),
			}
		}})
		return nil
	}
	modelRuntimeInstallSyncTestProviders(t, runtime, provider)
	allowNetwork := false
	if _, err := runtime.Refresh(ctxpkg.Background(), &ModelsRefreshCallOptions{
		Providers: []string{providerID}, AllowNetwork: &allowNetwork,
	}); err != nil {
		t.Fatal(err)
	}
	if err := runtime.SetRuntimeAPIKey(ctxpkg.Background(), providerID, "key"); err != nil {
		t.Fatal(err)
	}
	visible := func() []*ai.Model {
		var out []*ai.Model
		for _, model := range runtime.GetAvailableSnapshot() {
			if model.Provider == providerID {
				out = append(out, model)
			}
		}
		return out
	}
	if got := visible(); len(got) != 2 || got[0].ID != "dynamic" || got[1].ID != "removed" {
		t.Fatalf("initial visible models = %+v, want dynamic and removed", got)
	}

	blockAvailability = true
	ctx, cancel := ctxpkg.WithCancel(ctxpkg.Background())
	done := make(chan error, 1)
	resultCh := make(chan bool, 1)
	go func() {
		result, err := runtime.Refresh(ctx, &ModelsRefreshCallOptions{
			Providers: []string{providerID}, AllowNetwork: &allowNetwork,
		})
		done <- err
		resultCh <- result.Aborted
	}()
	<-started
	got := visible()
	if len(got) != 1 || got[0].ID != "dynamic" || got[0].ContextWindow != 2000 {
		cancel()
		<-done
		<-resultCh
		t.Fatalf("visible while check is pending = %+v, want only dynamic with contextWindow 2000", got)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if aborted := <-resultCh; !aborted {
		t.Fatal("refresh aborted = false, want true")
	}
	got = visible()
	if len(got) != 1 || got[0].ID != "dynamic" || got[0].ContextWindow != 2000 {
		t.Fatalf("visible after cancellation = %+v, want only dynamic with contextWindow 2000", got)
	}
}
