package coding

import (
	ctxpkg "context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

// Round 100 tests: the ModelRuntime composition/availability/credential
// synchronization and ai.Models login/logout.

type memoryCredentialStore struct {
	mu        sync.Mutex
	entries   map[string]*ai.Credential
	modifyErr error
	deleteErr error
	listErr   error
	modifies  int
}

func newMemoryCredentialStore() *memoryCredentialStore {
	return &memoryCredentialStore{entries: map[string]*ai.Credential{}}
}

func (s *memoryCredentialStore) Read(ctx ctxpkg.Context, providerID string) (*ai.Credential, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries[providerID], nil
}

func (s *memoryCredentialStore) List(ctx ctxpkg.Context) ([]ai.CredentialInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listErr != nil {
		return nil, s.listErr
	}
	var out []ai.CredentialInfo
	for providerID, credential := range s.entries {
		out = append(out, ai.CredentialInfo{ProviderID: providerID, Type: credential.Type})
	}
	return out, nil
}

func (s *memoryCredentialStore) Modify(ctx ctxpkg.Context, providerID string, fn func(*ai.Credential) (*ai.Credential, error)) (*ai.Credential, error) {
	if s.modifyErr != nil {
		return nil, s.modifyErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.modifies++
	next, err := fn(s.entries[providerID])
	if err != nil {
		return nil, err
	}
	if next == nil {
		return s.entries[providerID], nil
	}
	s.entries[providerID] = next
	return next, nil
}

func (s *memoryCredentialStore) Delete(ctx ctxpkg.Context, providerID string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, providerID)
	return nil
}

func runtimeWithProviders(t *testing.T, providers ...*ai.Provider) *ModelRuntime {
	t.Helper()
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true,
		RefreshOnCreate:   new(false),
		Credentials:       newMemoryCredentialStore(),
		ModelsStore:       NewInMemoryCodingAgentModelsStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(providers) == 0 {
		return runtime
	}
	// Replace the whole provider set with the stubs so recomposition (for
	// example after a credential change) keeps them.
	runtime.defaults = map[string]*ai.Provider{}
	runtime.builtins = map[string]*ai.Provider{}
	for _, provider := range providers {
		runtime.defaults[provider.ID] = provider
		runtime.builtins[provider.ID] = provider
	}
	runtime.rebuildProviders()
	return runtime
}

func stubProvider(id string) *ai.Provider {
	return ai.CreateProvider(ai.CreateProviderOptions{
		ID: id, Name: id + " provider", BaseURL: "https://" + id + ".example.com",
		Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{
			Name: id + " key",
			Resolve: func(input ai.AuthResolveInput) (*ai.AuthResult, error) {
				if input.Credential == nil || input.Credential.Key == "" {
					return nil, nil
				}
				return &ai.AuthResult{
					Auth:   ai.ModelAuth{APIKey: input.Credential.Key},
					Env:    ai.ProviderEnv(input.Credential.Env),
					Source: "stored credential",
				}, nil
			},
		}},
		Models: []*ai.Model{{
			ID: id + "-model", Name: id + " model", API: ai.APIOpenAICompletions, Provider: id,
			BaseURL: "https://" + id + ".example.com", Input: []string{"text"},
			ContextWindow: 1000, MaxTokens: 100,
		}},
		Single: funcStreams{},
	})
}

func TestModelRuntimeCompositionAndSnapshot(t *testing.T) {
	ctx := ctxpkg.Background()
	runtime := runtimeWithProviders(t, stubProvider("alpha"), stubProvider("beta"))

	if len(runtime.GetProviders()) != 2 {
		t.Fatalf("providers = %+v", runtime.GetProviders())
	}
	if runtime.GetModels("") == nil || len(runtime.GetModels("alpha")) != 1 {
		t.Fatalf("models = %+v", runtime.GetModels(""))
	}
	if runtime.GetModel("alpha", "alpha-model") == nil || runtime.GetModel("alpha", "missing") != nil {
		t.Fatal("GetModel")
	}
	if runtime.HasConfiguredAuth("alpha") {
		t.Fatal("no auth configured")
	}
	status := runtime.GetProviderAuthStatus("alpha")
	if status.Configured || status.Source != "" {
		t.Fatalf("status = %+v", status)
	}

	// A runtime key makes the provider available and the status reports it.
	if err := runtime.SetRuntimeAPIKey(ctx, "alpha", "sk-alpha"); err != nil {
		t.Fatal(err)
	}
	if !runtime.HasConfiguredAuth("alpha") || runtime.HasConfiguredAuth("beta") {
		t.Fatal("configured auth after runtime key")
	}
	status = runtime.GetProviderAuthStatus("alpha")
	if !status.Configured || status.Source != "runtime" {
		t.Fatalf("status = %+v", status)
	}
	if runtime.IsUsingOAuth("alpha") {
		t.Fatal("api key is not oauth")
	}
	available := runtime.GetAvailableSnapshot()
	if len(available) != 1 || available[0].Provider != "alpha" {
		t.Fatalf("available = %+v", available)
	}
	available, err := runtime.GetAvailable(ctx, "")
	if err != nil || len(available) != 1 {
		t.Fatalf("available = %+v err = %v", available, err)
	}

	// Removing the key clears availability again.
	if err := runtime.RemoveRuntimeAPIKey(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	if runtime.HasConfiguredAuth("alpha") {
		t.Fatal("configured auth after removal")
	}
	status = runtime.GetProviderAuthStatus("alpha")
	if status.Configured {
		t.Fatalf("status = %+v", status)
	}
}

func TestModelRuntimeCredentialSyncFailure(t *testing.T) {
	ctx := ctxpkg.Background()
	store := newMemoryCredentialStore()
	// A provider that reports a composition failure: models.json needs baseUrl
	// but the provider has none, so composition throws.
	dir := t.TempDir()
	modelsPath := filepath.Join(dir, "models.json")
	if err := os.WriteFile(modelsPath, []byte(`{"providers":{"alpha":{"models":[{"id":"m"}]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		ModelsPath:      modelsPath,
		RefreshOnCreate: new(false),
		Credentials:     store,
	})
	if err != nil {
		t.Fatal(err)
	}
	// No base provider for "alpha": the models.json entry cannot resolve an
	// api, so composition fails.

	// Recomposition fails, so the credential change is committed but the
	// synchronization errors with the composition message.
	err = runtime.SetRuntimeAPIKey(ctx, "alpha", "sk-1")
	var syncErr *CredentialSynchronizationError
	if !errors.As(err, &syncErr) {
		t.Fatalf("err = %v", err)
	}
	if syncErr.ProviderID != "alpha" || syncErr.Operation != CredentialOperationSetRuntimeAPIKey {
		t.Fatalf("syncErr = %+v", syncErr)
	}
	if !strings.Contains(syncErr.Error(), `no "api" specified`) {
		t.Fatalf("syncErr = %v", syncErr)
	}
	if runtime.GetError() == "" || !strings.Contains(runtime.GetError(), `Provider "alpha"`) {
		t.Fatalf("error = %q", runtime.GetError())
	}
}

func TestModelRuntimeStreamCancellationReachesOAuthAuthResolution(t *testing.T) {
	store := newMemoryCredentialStore()
	store.entries["alpha"] = &ai.Credential{Type: ai.CredentialOAuth, OAuth: &ai.OAuthCredential{
		Access: "old", Refresh: "old-refresh", Expires: 0,
	}}
	ctx, cancel := ctxpkg.WithCancel(ctxpkg.Background())
	defer cancel()
	streamCalled := false
	oauth := &ai.OAuthAuth{
		Name: "test OAuth",
		Refresh: func(_ ctxpkg.Context, credential *ai.OAuthCredential) (*ai.OAuthCredential, error) {
			cancel()
			return &ai.OAuthCredential{
				Access: "new", Refresh: "new-refresh", Expires: time.Now().Add(time.Hour).UnixMilli()}, nil
		},
		ToAuth: func(credential *ai.OAuthCredential) (*ai.ModelAuth, error) {
			return &ai.ModelAuth{APIKey: credential.Access}, nil
		},
	}
	provider := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "alpha", Name: "alpha", Auth: ai.ProviderAuth{OAuth: oauth},
		Models: []*ai.Model{{ID: "alpha-model", API: ai.APIOpenAICompletions, Provider: "alpha"}},
		Single: funcStreams{stream: func(_ *ai.Model, _ ai.TranscriptContext, _ *ai.StreamOptions) *ai.AssistantMessageEventStream {
			streamCalled = true
			stream := ai.NewAssistantMessageEventStream()
			message := &ai.AssistantMessage{StopReason: ai.StopStop}
			stream.End(&message)
			return stream
		}},
	})
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true, RefreshOnCreate: new(false),
		Credentials: store, ModelsStore: NewInMemoryCodingAgentModelsStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.defaults = map[string]*ai.Provider{"alpha": provider}
	runtime.builtins = map[string]*ai.Provider{"alpha": provider}
	runtime.rebuildProviders()

	model := runtime.GetModel("alpha", "alpha-model")
	if model == nil {
		t.Fatal("model missing")
	}
	message, _ := runtime.Stream(model, ai.Context{}, &ai.ModelsStreamOptions{
		Ctx: ctx,
	}).Result(ctxpkg.Background())
	// A cancel during auth resolution is the abort it is, not a provider
	// failure: upstream's applyAuth throws the abort reason, and the setup
	// error derives reason "aborted" before writing it (D846). Asserting
	// StopError here pinned the pre-D846 behaviour and left the package red.
	if message.StopReason != ai.StopAborted || message.ErrorMessage == nil ||
		*message.ErrorMessage != ai.RequestAbortedMessage {
		t.Fatalf("message = %+v; want the canonical abort text", message)
	}
	if streamCalled {
		t.Fatal("provider stream ran after request context was cancelled during auth")
	}
	stored, err := store.Read(ctxpkg.Background(), "alpha")
	if err != nil || stored == nil || stored.OAuth.Refresh != "new-refresh" {
		t.Fatalf("rotated credential = %+v, err = %v", stored, err)
	}
}

func TestModelRuntimeStreamingRequiresAuth(t *testing.T) {
	ctx := ctxpkg.Background()
	runtime := runtimeWithProviders(t, stubProvider("alpha"))
	model := runtime.GetModel("alpha", "alpha-model")
	if model == nil {
		t.Fatal("model missing")
	}
	// No auth configured: streaming errors through the lazy stream.
	stream := runtime.Stream(model, ai.Context{}, &ai.ModelsStreamOptions{})
	message, _ := stream.Result(ctx)
	if message.StopReason != ai.StopError || message.ErrorMessage == nil ||
		*message.ErrorMessage != "Provider is not configured: alpha" {
		t.Fatalf("message = %+v, want exact not-configured error", message)
	}
	// An unknown provider fails too.
	unknown := &ai.Model{ID: "x", API: ai.APIOpenAICompletions, Provider: "nope"}
	stream = runtime.StreamSimple(unknown, ai.Context{}, nil)
	message, _ = stream.Result(ctx)
	if message.StopReason != ai.StopError || message.ErrorMessage == nil ||
		*message.ErrorMessage != "Unknown provider: nope" {
		t.Fatalf("message = %+v, want exact unknown-provider error", message)
	}
}

func TestModelRuntimeBaseURLOverride(t *testing.T) {
	runtime := runtimeWithProviders(t, stubProvider("alpha"))
	base := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "alpha", Name: "alpha", BaseURL: "https://orig.example.com",
		Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{
			Name: "alpha key",
			Resolve: func(input ai.AuthResolveInput) (*ai.AuthResult, error) {
				return &ai.AuthResult{
					Auth:   ai.ModelAuth{APIKey: "sk", BaseURL: "https://override.example.com"},
					Source: "test",
				}, nil
			},
		}},
		Models: []*ai.Model{{
			ID: "alpha-model", API: ai.APIOpenAICompletions, Provider: "alpha",
			BaseURL: "https://orig.example.com", Input: []string{"text"},
			ContextWindow: 1, MaxTokens: 1,
		}},
		Single: funcStreams{},
	})
	runtime.defaults["alpha"] = base
	runtime.builtins["alpha"] = base
	runtime.recomposeProvider("alpha")
	model := runtime.GetModel("alpha", "alpha-model")

	prepared, err := runtime.prepareStreamRequest(model, &ai.ModelsStreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Model.BaseURL != "https://override.example.com" {
		t.Fatalf("baseUrl = %s", prepared.Model.BaseURL)
	}
	if prepared.Options.APIKey != "sk" {
		t.Fatalf("apiKey = %s", prepared.Options.APIKey)
	}
	// The original model is untouched.
	if model.BaseURL != "https://orig.example.com" {
		t.Fatalf("model mutated: %+v", model)
	}
}

func TestCreateModelRuntimeDefaults(t *testing.T) {
	// modelsPath null disables models.json and uses the in-memory store.
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true,
		RefreshOnCreate:   new(false),
		Credentials:       newMemoryCredentialStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.modelsPath != "" {
		t.Fatalf("modelsPath = %q", runtime.modelsPath)
	}
	if len(runtime.GetModels("")) == 0 {
		t.Fatal("built-in models expected")
	}
	if runtime.GetError() != "" {
		t.Fatalf("error = %q", runtime.GetError())
	}

	// A models.json error surfaces through getError.
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	if err := os.WriteFile(path, []byte("{ bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken, err := CreateModelRuntime(CreateModelRuntimeOptions{
		ModelsPath:      path,
		RefreshOnCreate: new(false),
		Credentials:     newMemoryCredentialStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(broken.GetError(), "Failed to parse models.json:") {
		t.Fatalf("error = %q", broken.GetError())
	}
}

func TestModelRuntimeRadiusGateway(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	if err := os.WriteFile(path, []byte(`{"providers":{"radius-custom":{"oauth":"radius","baseUrl":"https://gw.example.com/v1"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		ModelsPath:      path,
		RefreshOnCreate: new(false),
		Credentials:     newMemoryCredentialStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	provider := runtime.GetProvider("radius-custom")
	if provider == nil || provider.Name != "radius-custom" {
		t.Fatalf("provider = %+v", provider)
	}
	if provider.Auth.OAuth == nil {
		t.Fatalf("radius provider must expose oauth: %+v", provider.Auth)
	}
	// The composed provider keeps the configured baseUrl; the gateway handed to
	// the Radius provider is the /v1-stripped form.
	if provider.BaseURL != "https://gw.example.com/v1" {
		t.Fatalf("baseUrl = %s", provider.BaseURL)
	}
}

// models.json is the agent dir's file, never the cwd's. Upstream resolves the
// agent dir once (`main.ts`) and its cwd-bound services carry it over unchanged,
// so switching sessions never changes which models.json is read. This pins the
// default path because the D160 writeup used to claim a per-project models.json,
// which does not exist upstream.
func TestModelRuntimeReadsModelsJSONFromTheAgentDir(t *testing.T) {
	agentDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	write := func(dir string) {
		t.Helper()
		content := `{"providers":{"custom":{"baseUrl":"https://custom.example.com/v1","api":"openai-completions",` +
			`"models":[{"id":"custom-model","name":"Custom Model"}]}}}`
		if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	no := false
	build := func() *ModelRuntime {
		t.Helper()
		runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
			RefreshOnCreate: &no, // no network, no catalog fetch
			Credentials:     newMemoryCredentialStore(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return runtime
	}

	// With no explicit path, the agent dir's file is the one that loads.
	write(agentDir)
	runtime := build()
	if runtime.GetProvider("custom") == nil || len(runtime.GetModels("custom")) == 0 {
		t.Fatalf("agent dir models.json not loaded; providers=%v", runtime.providerIDs())
	}

	// A models.json in the working directory is not consulted: the path follows
	// the agent dir alone, as upstream's does.
	cwd := t.TempDir()
	write(cwd)
	t.Chdir(cwd)
	if err := os.Remove(filepath.Join(agentDir, "models.json")); err != nil {
		t.Fatal(err)
	}
	if runtime := build(); runtime.GetProvider("custom") != nil {
		t.Fatalf("the cwd's models.json was loaded; providers=%v", runtime.providerIDs())
	}
}

// ModelRuntime.StreamSimple must forward the SimpleStreamOptions it was given.
// Dropping Reasoning meant the OpenAI Responses request never carried
// `reasoning.summary`, so the model returned an empty reasoning item and the
// transcript showed no thinking block.
func TestModelRuntimeStreamSimpleForwardsSimpleOptions(t *testing.T) {
	ctx := ctxpkg.Background()
	var got *ai.SimpleStreamOptions
	provider := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "alpha", Name: "alpha provider",
		Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{
			Name: "alpha key",
			Resolve: func(input ai.AuthResolveInput) (*ai.AuthResult, error) {
				return &ai.AuthResult{Auth: ai.ModelAuth{APIKey: "sk"}, Source: "test"}, nil
			},
		}},
		Models: []*ai.Model{{
			ID: "alpha-model", Name: "alpha model", API: ai.APIOpenAICompletions, Provider: "alpha",
			Input: []string{"text"}, ContextWindow: 1000, MaxTokens: 100,
		}},
		Single: funcStreams{streamSimple: func(_ *ai.Model, _ ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			got = options
			stream := ai.NewAssistantMessageEventStream()
			go func() {
				msg := &ai.AssistantMessage{StopReason: ai.StopStop, Usage: ai.Usage{Cost: ai.UsageCost{}}}
				stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: msg})
				stream.End(&msg)
			}()
			return stream
		}},
	})
	runtime := runtimeWithProviders(t, provider)
	model := runtime.GetModel("alpha", "alpha-model")
	if model == nil {
		t.Fatal("model missing")
	}
	toolChoice := ai.ToolChoice("required")
	highBudget := 4096
	budgets := &ai.ThinkingBudgets{High: &highBudget}
	_, _ = runtime.StreamSimple(model, ai.Context{}, &ai.ModelsSimpleStreamOptions{
		Reasoning:       ai.ThinkHigh,
		ToolChoice:      &toolChoice,
		ThinkingBudgets: budgets}).Result(ctx)

	if got == nil {
		t.Fatal("the provider's StreamSimple never ran")
	}
	if got.Reasoning != ai.ThinkHigh {
		t.Fatalf("Reasoning = %q, want %q", got.Reasoning, ai.ThinkHigh)
	}
	if got.ToolChoice == nil || *got.ToolChoice != toolChoice {
		t.Fatalf("ToolChoice = %v, want %q", got.ToolChoice, toolChoice)
	}
	if got.ThinkingBudgets == nil || got.ThinkingBudgets.High == nil || *got.ThinkingBudgets.High != 4096 {
		t.Fatalf("ThinkingBudgets = %+v, want high 4096", got.ThinkingBudgets)
	}
}

// ModelRuntime.Stream must apply the resolved credential and request transform
// exactly once over the merged headers, deleting an overridden request header,
// before the provider runs.
func TestModelRuntimeStreamAppliesResolvedAuthToProvider(t *testing.T) {
	ctx := ctxpkg.Background()
	var gotOptions *ai.StreamOptions
	provider := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "alpha", Name: "alpha provider",
		Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{
			Name: "alpha key",
			Resolve: func(input ai.AuthResolveInput) (*ai.AuthResult, error) {
				return &ai.AuthResult{Auth: ai.ModelAuth{
					APIKey:  "sk",
					Headers: ai.ProviderHeaders{"X-Auth": new("1"), "X-Delete": new("gone")},
				}, Source: "test"}, nil
			},
		}},
		Models: []*ai.Model{{
			ID: "alpha-model", Name: "alpha model", API: ai.APIOpenAICompletions, Provider: "alpha",
			Input: []string{"text"}, ContextWindow: 1000, MaxTokens: 100,
		}},
		Single: funcStreams{stream: func(_ *ai.Model, _ ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
			gotOptions = options
			stream := ai.NewAssistantMessageEventStream()
			go func() {
				msg := &ai.AssistantMessage{StopReason: ai.StopStop, Usage: ai.Usage{Cost: ai.UsageCost{}}}
				stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: msg})
				stream.End(&msg)
			}()
			return stream
		}},
	})
	runtime := runtimeWithProviders(t, provider)
	model := runtime.GetModel("alpha", "alpha-model")
	if model == nil {
		t.Fatal("model missing")
	}
	transformed := 0
	_, _ = runtime.Stream(model, ai.Context{}, &ai.ModelsStreamOptions{
		Headers: ai.ProviderHeaders{"X-Request": new("2"), "X-Delete": nil},
		TransformHeaders: func(headers ai.ProviderHeaders) ai.ProviderHeaders {
			transformed++
			out := ai.ProviderHeaders{}
			maps.Copy(out, headers)
			out["X-Transform"] = new("3")
			return out
		}}).Result(ctx)

	if gotOptions == nil {
		t.Fatal("the provider's Stream never ran")
	}
	if gotOptions.APIKey != "sk" {
		t.Fatalf("apiKey = %q, want resolved sk", gotOptions.APIKey)
	}
	if transformed != 1 {
		t.Fatalf("TransformHeaders ran %d times, want 1", transformed)
	}
	if gotOptions.TransformHeaders != nil {
		t.Fatal("TransformHeaders was not consumed before the provider ran")
	}
	if value := gotOptions.Headers["X-Delete"]; value != nil {
		t.Fatalf("X-Delete = %q, want the nil delete marker", *value)
	}
	for name, want := range map[string]string{"X-Auth": "1", "X-Request": "2", "X-Transform": "3"} {
		value := gotOptions.Headers[name]
		if value == nil || *value != want {
			t.Fatalf("header %s = %v, want %q", name, value, want)
		}
	}
}

// A whole-set rebuild must publish the set in one step. Upstream clears the provider map
// and then adds the providers back one at a time, so a reader that lands in that window
// sees a provider that exists as missing, and `checkAuth` answers "not configured" for a
// provider whose credential is stored. That surfaces as a spurious "No API key found"
// at the first prompt, which is how this was found: TestSubmitFromEditorReachesSession
// failed on CI with that message after a `rebuildProviders` raced the prompt.
func TestRebuildProvidersPublishesTheWholeSet(t *testing.T) {
	runtime := runtimeWithProviders(t, stubProvider("alpha"), stubProvider("beta"))
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				runtime.rebuildProviders()
			}
		}
	}()
	for iteration := range 2000 {
		for _, id := range []string{"alpha", "beta"} {
			if runtime.models.GetProvider(id) == nil {
				close(stop)
				<-done
				t.Fatalf("a rebuild made provider %q disappear (iteration %d)", id, iteration)
			}
		}
	}
	close(stop)
	<-done
}

// The pinned core/model-runtime.ts schedules this deadline with setTimeout;
// Node clamps delays above 2^31-1ms to 1ms (D254).
func TestCreateModelRuntimeClampsLargeRefreshTimeoutLikeNode(t *testing.T) {
	previous, wasSet := os.LookupEnv("PI_OFFLINE")
	if err := os.Unsetenv("PI_OFFLINE"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if wasSet {
			if err := os.Setenv("PI_OFFLINE", previous); err != nil {
				t.Errorf("restore PI_OFFLINE: %v", err)
			}
		} else if err := os.Unsetenv("PI_OFFLINE"); err != nil {
			t.Errorf("unset PI_OFFLINE: %v", err)
		}
	})

	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		<-request.Context().Done()
	}))
	defer server.Close()

	parent, cancel := ctxpkg.WithCancel(ctxpkg.Background())
	defer cancel()
	timeoutMS := int64(2_147_483_648) // Node setTimeout clamps this to 1ms.
	credentials := newMemoryCredentialStore()
	credentials.entries["anthropic"] = &ai.Credential{
		Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "local-test-key"},
	}
	done := make(chan error, 1)
	go func() {
		_, err := CreateModelRuntime(CreateModelRuntimeOptions{
			Credentials: credentials, ModelsStore: NewInMemoryCodingAgentModelsStore(),
			DisableModelsJSON: true, AllowModelNetwork: true, CatalogBaseURL: server.URL,
			ModelRefreshTimeoutMS: &timeoutMS, Signal: parent, RefreshOnCreate: new(true),
		})
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("CreateModelRuntime() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("runtime creation did not stop after parent cancellation")
		}
		t.Fatal("large model refresh timeout did not clamp to Node's 1ms timer")
	}
}

// pi v1.10.0 23b38e60d core/model-runtime.ts stream/streamSimple/streamDeferred/
// cancelDeferred call assertChatModel before preparing the request: a
// classifier or image model never reaches a provider as a chat stream.
func TestModelRuntimeChatEntrypointsRejectNonChatModels(t *testing.T) {
	ctx := ctxpkg.Background()
	called := false
	provider := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "alpha", Name: "alpha provider", BaseURL: "https://alpha.example.com",
		Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{
			Name: "alpha key",
			Resolve: func(ai.AuthResolveInput) (*ai.AuthResult, error) {
				return &ai.AuthResult{Auth: ai.ModelAuth{APIKey: "sk"}, Source: "test"}, nil
			},
		}},
		Models: []*ai.Model{{
			ID: "alpha-model", Name: "alpha model", API: ai.APIOpenAICompletions, Provider: "alpha",
			Input: []string{"text"}, ContextWindow: 1000, MaxTokens: 100,
		}},
		Single: funcStreams{
			stream: func(*ai.Model, ai.TranscriptContext, *ai.StreamOptions) *ai.AssistantMessageEventStream {
				called = true
				stream := ai.NewAssistantMessageEventStream()
				msg := &ai.AssistantMessage{StopReason: ai.StopStop}
				stream.End(&msg)
				return stream
			},
			streamSimple: func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
				called = true
				stream := ai.NewAssistantMessageEventStream()
				msg := &ai.AssistantMessage{StopReason: ai.StopStop}
				stream.End(&msg)
				return stream
			},
		},
	})
	runtime := runtimeWithProviders(t, provider)
	for _, modelType := range []string{"classifier", "image"} {
		typed := &ai.Model{ID: "typed", API: ai.APIOpenAICompletions, Provider: "alpha", Type: modelType, Input: []string{"text"}}
		want := "Model alpha/typed is not a chat model"

		message, _ := runtime.Stream(typed, ai.Context{}, nil).Result(ctx)
		if message.StopReason != ai.StopError || message.ErrorMessage == nil || *message.ErrorMessage != want {
			t.Fatalf("%s Stream message = %+v, want %q", modelType, message, want)
		}
		message, _ = runtime.StreamSimple(typed, ai.Context{}, nil).Result(ctx)
		if message.StopReason != ai.StopError || message.ErrorMessage == nil || *message.ErrorMessage != want {
			t.Fatalf("%s StreamSimple message = %+v, want %q", modelType, message, want)
		}
		message, _ = runtime.StreamDeferred(typed, &ai.DeferredHandle{}, nil).Result(ctx)
		if message.StopReason != ai.StopError || message.ErrorMessage == nil || *message.ErrorMessage != want {
			t.Fatalf("%s StreamDeferred message = %+v, want %q", modelType, message, want)
		}
		if err := runtime.CancelDeferred(typed, &ai.DeferredHandle{}, nil); err == nil || err.Error() != want {
			t.Fatalf("%s CancelDeferred error = %v, want %q", modelType, err, want)
		}
	}
	if called {
		t.Fatal("a provider stream ran for a non-chat model")
	}
}

func runtimeWithModelsJSON(t *testing.T, content string) *ModelRuntime {
	t.Helper()
	path := filepath.Join(t.TempDir(), "models.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		ModelsPath:        path,
		AllowModelNetwork: false,
		RefreshOnCreate:   new(false),
		Credentials:       newMemoryCredentialStore(),
		ModelsStore:       NewInMemoryCodingAgentModelsStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { <-runtime.Dispose() })
	return runtime
}

// pi v1.11.0 dbbee5c8d test/model-runtime-classifiers.test.ts and
// test/model-runtime-images.test.ts: models.json declares chat, classifier and
// image models with per-type overrides, and ModelRuntime classifies and
// generates images with runtime-resolved auth and headers.
func TestModelRuntimeTypedModelsFromModelsJSON(t *testing.T) {
	ctx := ctxpkg.Background()
	type requestRecord struct {
		path, auth, classifierHeader, chatHeader string
	}
	var mu sync.Mutex
	var paths []string
	records := map[string]requestRecord{}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mu.Lock()
		paths = append(paths, request.URL.Path)
		records[request.URL.Path] = requestRecord{
			path:             request.URL.Path,
			auth:             request.Header.Get("Authorization"),
			classifierHeader: request.Header.Get("X-Classifier"),
			chatHeader:       request.Header.Get("X-Chat"),
		}
		mu.Unlock()
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/systemone":
			_, _ = writer.Write([]byte(`{"answers":{"approved":{"type":"noul","noul":0.8}}}`))
		case "/images":
			_, _ = writer.Write([]byte(`{"data":[{"b64_json":"aGk=","media_type":"image/png"}]}`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	runtime := runtimeWithModelsJSON(t, `{"providers":{"home":{
		"baseUrl":"`+server.URL+`",
		"api":"openai-completions",
		"apiKey":"home-key",
		"models":[
			{"id":"gemma4"},
			{"type":"classifier","id":"gemma4","api":"typesafe-system-one","contextWindow":32768},
			{"type":"image","id":"flux","api":"openrouter-images"}
		],
		"modelOverrides":{"gemma4":{"name":"Chat name","headers":{"X-Chat":"yes"}}},
		"classifierModelOverrides":{"gemma4":{
			"name":"Classifier name",
			"contextWindow":2000,
			"inputLimits":{"images":{"maxPerRequest":2}},
			"headers":{"X-Classifier":"yes"}
		}}
	}}}`)
	if errText := runtime.GetError(); errText != "" {
		t.Fatalf("runtime error = %s", errText)
	}
	chat := runtime.GetModel("home", "gemma4")
	if chat == nil || chat.Name != "Chat name" || chat.API != ai.APIOpenAICompletions {
		t.Fatalf("chat model = %+v", chat)
	}
	classifier := runtime.GetModelOfType("classifier", "home", "gemma4")
	if classifier == nil || classifier.Name != "Classifier name" || classifier.ContextWindow != 2000 ||
		classifier.InputLimits == nil || classifier.InputLimits.Images == nil || classifier.InputLimits.Images.MaxPerRequest != 2 {
		t.Fatalf("classifier model = %+v", classifier)
	}
	image := runtime.GetModelOfType("image", "home", "flux")
	if image == nil || image.Type != "image" || image.API != ai.KnownImagesApiOpenRouter {
		t.Fatalf("image model = %+v", image)
	}
	if got := runtime.GetModels("home"); len(got) != 1 || got[0].ID != "gemma4" || ai.GetModelType(got[0]) != "chat" {
		t.Fatalf("chat models = %+v", got)
	}
	if got := runtime.GetAllModels("home"); len(got) != 3 {
		t.Fatalf("all models = %+v", got)
	}
	if got := runtime.GetModelsOfType("classifier", "home"); len(got) != 1 || got[0].ID != "gemma4" {
		t.Fatalf("classifier models = %+v", got)
	}
	if got := runtime.GetModelsOfType("image", "home"); len(got) != 1 || got[0].ID != "flux" {
		t.Fatalf("image models = %+v", got)
	}
	availableClassifiers, err := runtime.GetAvailableOfType(ctx, "classifier", "home")
	if err != nil || len(availableClassifiers) != 1 || availableClassifiers[0].ID != "gemma4" {
		t.Fatalf("available classifiers = %+v, err = %v", availableClassifiers, err)
	}
	availableImages, err := runtime.GetAvailableOfType(ctx, "image", "home")
	if err != nil || len(availableImages) != 1 || availableImages[0].ID != "flux" {
		t.Fatalf("available images = %+v, err = %v", availableImages, err)
	}
	allAvailable, err := runtime.GetAllAvailable(ctx, "home")
	if err != nil || len(allAvailable) != 3 {
		t.Fatalf("all available = %+v, err = %v", allAvailable, err)
	}

	classifierContext := ai.ClassifierContext{
		State: []byte(`{"text":"Looks good"}`),
		Questions: []ai.ClassifierQuestion{{
			Name: "approved", Type: "bool", Instructions: "Does this express approval?",
			BoolCriteria: ai.ClassifierBoolCriteria{True: "Approval", False: "No approval"},
		}},
	}
	result := runtime.Classify(classifier, classifierContext, nil)
	if result.StopReason != ai.ClassifierStopStop || result.ErrorMessage != nil {
		t.Fatalf("classify result = %+v", result)
	}
	if answer := result.Answers["approved"]; answer.Type != "bool" || answer.Probability == nil || *answer.Probability != 0.8 {
		t.Fatalf("classify answer = %+v", answer)
	}
	imageResult := runtime.GenerateImages(image, ai.ImagesContext{Input: []ai.ImagesInputContent{ai.TextContent{Text: "a red circle"}}}, nil)
	if imageResult.StopReason != ai.ImagesStopStop || imageResult.ErrorMessage != nil || len(imageResult.Output) != 1 {
		t.Fatalf("image result = %+v", imageResult)
	}
	if output, ok := imageResult.Output[0].(ai.ImageContent); !ok || output.Data != "aGk=" || output.MimeType != "image/png" {
		t.Fatalf("image output = %#v", imageResult.Output)
	}
	mu.Lock()
	classifierRequest := records["/systemone"]
	imageRequest := records["/images"]
	gotPaths := append([]string(nil), paths...)
	mu.Unlock()
	if classifierRequest.auth != "Bearer home-key" || classifierRequest.classifierHeader != "yes" || classifierRequest.chatHeader != "" {
		t.Fatalf("classifier request = %+v", classifierRequest)
	}
	if imageRequest.auth != "Bearer home-key" || imageRequest.chatHeader != "" {
		t.Fatalf("image request = %+v", imageRequest)
	}
	if len(gotPaths) != 2 || gotPaths[0] != "/systemone" || gotPaths[1] != "/images" {
		t.Fatalf("request paths = %v", gotPaths)
	}

	// classifierModelOverrides apply to built-in classifier models too, and
	// modelOverrides stays chat-only.
	runtime = runtimeWithModelsJSON(t, `{"providers":{"typesafe":{
		"classifierModelOverrides":{"jev-latest":{"name":"Jev (renamed)","contextWindow":1234}},
		"modelOverrides":{"jev-latest":{"name":"Chat name"}}
	}}}`)
	if errText := runtime.GetError(); errText != "" {
		t.Fatalf("typesafe runtime error = %s", errText)
	}
	jev := runtime.GetModelOfType("classifier", "typesafe", "jev-latest")
	if jev == nil || jev.Name != "Jev (renamed)" || jev.ContextWindow != 1234 {
		t.Fatalf("overridden built-in classifier = %+v", jev)
	}
}

// pi v1.11.0 dbbee5c8d test/model-runtime-images.test.ts and
// test/model-runtime-classifiers.test.ts: built-in catalogs keep chat, image
// and classifier models separate and classify/generateImages use runtime auth.
func TestModelRuntimeListsBuiltInTypedModels(t *testing.T) {
	ctx := ctxpkg.Background()
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true,
		AllowModelNetwork: false,
		RefreshOnCreate:   new(false),
		Credentials:       newMemoryCredentialStore(),
		ModelsStore:       NewInMemoryCodingAgentModelsStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { <-runtime.Dispose() }()

	images := runtime.GetModelsOfType("image", "openrouter")
	if len(images) == 0 {
		t.Fatal("openrouter has no built-in image models")
	}
	for _, model := range runtime.GetModels("openrouter") {
		if ai.GetModelType(model) != "chat" {
			t.Fatalf("openrouter chat list contains %s model %s", ai.GetModelType(model), model.ID)
		}
	}
	classifiers := runtime.GetModelsOfType("classifier", "openrouter")
	if len(classifiers) == 0 {
		t.Fatal("openrouter has no built-in classifier models")
	}
	if got := runtime.GetModelOfType("image", "openrouter", images[0].ID); got == nil || got.ID != images[0].ID {
		t.Fatalf("GetModelOfType image = %+v", got)
	}
	sharedChat := runtime.GetModel("openrouter", "google/gemini-3-pro-image")
	sharedImage := runtime.GetModelOfType("image", "openrouter", "google/gemini-3-pro-image")
	if sharedChat == nil || sharedChat.API != ai.APIOpenAICompletions || ai.GetModelType(sharedChat) != "chat" {
		t.Fatalf("shared chat model = %+v", sharedChat)
	}
	if sharedImage == nil || sharedImage.Type != "image" {
		t.Fatalf("shared image model = %+v", sharedImage)
	}
	if len(runtime.GetAllModels("openrouter")) != len(runtime.GetModels("openrouter"))+len(images)+len(classifiers) {
		t.Fatalf("all models count mismatch: all=%d chat=%d image=%d classifier=%d",
			len(runtime.GetAllModels("openrouter")), len(runtime.GetModels("openrouter")), len(images), len(classifiers))
	}

	jev := runtime.GetModelOfType("classifier", "typesafe", "jev-latest")
	if jev == nil || jev.Type != "classifier" {
		t.Fatalf("typesafe jev = %+v", jev)
	}
	if runtime.GetModel("typesafe", "jev-latest") != nil {
		t.Fatal("classifier appeared in chat model lookup")
	}
	unconfigured := runtime.Classify(jev, ai.ClassifierContext{}, nil)
	if unconfigured.StopReason != ai.ClassifierStopError || unconfigured.ErrorMessage == nil ||
		!strings.Contains(*unconfigured.ErrorMessage, "not configured") {
		t.Fatalf("unconfigured classify = %+v", unconfigured)
	}
	if err := runtime.SetRuntimeAPIKey(ctx, "typesafe", "sk-typesafe"); err != nil {
		t.Fatal(err)
	}
	available, err := runtime.GetAvailableOfType(ctx, "classifier", "typesafe")
	if err != nil || len(available) != 1 || available[0].ID != "jev-latest" {
		t.Fatalf("available classifiers = %+v, err = %v", available, err)
	}
}

// pi v1.11.0 dbbee5c8d test/model-runtime-classifiers.test.ts: provider compat
// from models.json applies to built-in classifier models, so OpenRouter's
// state-image-urls imageInput reaches the System One request body.
func TestModelRuntimeAppliesProviderCompatToBuiltInClassifiers(t *testing.T) {
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		raw, _ := io.ReadAll(request.Body)
		body = string(raw)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"answers":{"approved":{"type":"noul","noul":0.9}}}`))
	}))
	defer server.Close()
	runtime := runtimeWithModelsJSON(t, `{"providers":{"typesafe":{
		"baseUrl":"`+server.URL+`",
		"apiKey":"secret",
		"compat":{"imageInput":"state-image-urls"}
	}}}`)
	if errText := runtime.GetError(); errText != "" {
		t.Fatalf("runtime error = %s", errText)
	}
	model := runtime.GetModelOfType("classifier", "typesafe", "jev-latest")
	if model == nil {
		t.Fatal("typesafe jev-latest is missing")
	}
	result := runtime.Classify(model, ai.ClassifierContext{
		State:  []byte(`{"text":"Looks good"}`),
		Images: []ai.ImageContent{{Data: "aGk=", MimeType: "image/png"}},
		Questions: []ai.ClassifierQuestion{{
			Name: "approved", Type: "bool", Instructions: "Does this express approval?",
			BoolCriteria: ai.ClassifierBoolCriteria{True: "Approval", False: "No approval"},
		}},
	}, nil)
	if result.StopReason != ai.ClassifierStopStop {
		t.Fatalf("classify result = %+v", result)
	}
	if !strings.Contains(body, `"image_url":{"url":"data:image/png;base64,aGk="}`) {
		t.Fatalf("classifier body did not use state-image-urls: %s", body)
	}
}

// pi v1.11.0 dbbee5c8d test/model-runtime-classifiers.test.ts: composition
// reports type/api errors and an unknown classifier api is never dispatched.
func TestModelRuntimeTypedModelCompositionErrors(t *testing.T) {
	cases := []struct {
		name, content, want string
	}{
		{
			name: "missing type on classifier api",
			content: `{"providers":{"home":{"baseUrl":"http://127.0.0.1:9/v1","apiKey":"k","models":[
				{"id":"my-jev","api":"typesafe-system-one"}
			]}}}`,
			want: `"typesafe-system-one" is a classifier API. Set "type": "classifier".`,
		},
		{
			name: "classifier on chat api",
			content: `{"providers":{"home":{"baseUrl":"http://127.0.0.1:9/v1","apiKey":"k","models":[
				{"type":"classifier","id":"chatty","api":"openai-completions","contextWindow":1000}
			]}}}`,
			want: `"openai-completions" is a chat API. Remove "type" or set it to "chat".`,
		},
		{
			name: "new classifier without api",
			content: `{"providers":{"typesafe":{"models":[
				{"type":"classifier","id":"jev-next","contextWindow":1000}
			]}}}`,
			want: `no "api" specified. Set it on the classifier model.`,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			runtime := runtimeWithModelsJSON(t, test.content)
			if errText := runtime.GetError(); !strings.Contains(errText, test.want) {
				t.Fatalf("runtime error = %q, want %q", errText, test.want)
			}
		})
	}

	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		requests++
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{}`))
	}))
	defer server.Close()
	runtime := runtimeWithModelsJSON(t, `{"providers":{"typesafe":{
		"baseUrl":"`+server.URL+`",
		"apiKey":"secret",
		"models":[{"type":"classifier","id":"typo","api":"openai-decision","contextWindow":1000}]
	}}}`)
	if errText := runtime.GetError(); errText != "" {
		t.Fatalf("runtime error = %s", errText)
	}
	model := runtime.GetModelOfType("classifier", "typesafe", "typo")
	if model == nil {
		t.Fatal("typo classifier is missing")
	}
	result := runtime.Classify(model, ai.ClassifierContext{}, nil)
	if result.ErrorMessage == nil || !strings.Contains(*result.ErrorMessage, `has no classifier implementation for "openai-decision"`) {
		t.Fatalf("unknown classifier result = %+v", result)
	}
	if requests != 0 {
		t.Fatalf("unknown classifier api dispatched %d requests", requests)
	}

	runtime = runtimeWithModelsJSON(t, `{"providers":{"typesafe":{
		"baseUrl":"https://x.test",
		"apiKey":"secret",
		"models":[{"type":"image","id":"flux","api":"openai-imagez"}]
	}}}`)
	if errText := runtime.GetError(); errText != "" {
		t.Fatalf("unknown image runtime error = %s", errText)
	}
	imageResult := runtime.GenerateImages(runtime.GetModelOfType("image", "typesafe", "flux"), ai.ImagesContext{}, nil)
	if imageResult.ErrorMessage == nil || !strings.Contains(*imageResult.ErrorMessage, `Provider typesafe has no image implementation for "openai-imagez"`) {
		t.Fatalf("unknown image api result = %+v", imageResult)
	}
	if requests != 0 {
		t.Fatalf("unknown image api dispatched %d requests", requests)
	}

	// Replacing a built-in classifier by type and id keeps its api and baseUrl.
	runtime = runtimeWithModelsJSON(t, `{"providers":{"typesafe":{"models":[
		{"type":"classifier","id":"jev-latest","name":"Jev (local)","contextWindow":1000}
	]}}}`)
	if errText := runtime.GetError(); errText != "" {
		t.Fatalf("replacement runtime error = %s", errText)
	}
	builtIn := ai.GetBuiltinClassifierModel("typesafe", "jev-latest")
	classifiers := runtime.GetModelsOfType("classifier", "typesafe")
	count := 0
	var replaced *ai.Model
	for _, model := range classifiers {
		if model.ID == "jev-latest" {
			count++
			replaced = model
		}
	}
	if count != 1 || replaced == nil || replaced.Name != "Jev (local)" || replaced.ContextWindow != 1000 ||
		replaced.API != builtIn.API || replaced.BaseURL != builtIn.BaseURL {
		t.Fatalf("replaced classifier = %+v (count %d)", replaced, count)
	}
}
