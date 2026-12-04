package coding

import (
	"testing"

	"github.com/dat267/pier/ai"
)

// credentialPrintProvider builds a stub provider with the given model ids.
func credentialPrintProvider(id string, modelIDs ...string) *ai.Provider {
	models := make([]*ai.Model, 0, len(modelIDs))
	for _, modelID := range modelIDs {
		models = append(models, &ai.Model{
			ID: modelID, Name: modelID, API: ai.APIOpenAICompletions, Provider: id,
			BaseURL: "https://" + id + ".example.com", Input: []string{"text"},
			ContextWindow: 1000, MaxTokens: 100,
		})
	}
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
		Models: models,
		Single: funcStreams{},
	})
}

// Upstream v1.4.0 #10913 (credential-print.test.ts): with only --model, a
// credential is printed only for providers whose catalog holds that model, so
// an uncatalogued id on another configured provider does not count as a match.
func TestResolveCredentialForPrintResolvesOnlyCatalogModels(t *testing.T) {
	store := newMemoryCredentialStore()
	store.entries["openai"] = &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "openai-test-key"}}
	store.entries["anthropic"] = &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "anthropic-test-key"}}
	runtime := runtimeWithCredentialPrintProviders(t, store,
		credentialPrintProvider("openai", "gpt-5.5"),
		credentialPrintProvider("anthropic", "claude-opus-5"),
	)

	model := "gpt-5.5"
	got, err := ResolveCredentialForPrint(&Args{Model: &model}, runtime, AuthCommandPrintAPIKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != "openai-test-key" {
		t.Fatalf("credential = %q; want the openai key", got)
	}
}

func runtimeWithCredentialPrintProviders(t *testing.T, store *memoryCredentialStore, providers ...*ai.Provider) *ModelRuntime {
	t.Helper()
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true,
		RefreshOnCreate:   new(false),
		Credentials:       store,
		ModelsStore:       NewInMemoryCodingAgentModelsStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.defaults = map[string]*ai.Provider{}
	runtime.builtins = map[string]*ai.Provider{}
	for _, provider := range providers {
		runtime.defaults[provider.ID] = provider
		runtime.builtins[provider.ID] = provider
	}
	runtime.rebuildProviders()
	return runtime
}

// TestResolveCredentialForPrintFindsAnEnvironmentKey pins D790. With only
// `--model`, the candidate providers were filtered to those with a credential
// stored in auth.json. A key from an environment variable such as OPENAI_API_KEY
// is not stored, so the provider was skipped and the command failed with
// `Model "..." not found`, while the same command with `--provider` printed the
// key fine (pi v1.8.0 e1efbcd64, cli/credential-print.ts).
//
// The stored-credential filter still decides the credential *type* for the later
// OAuth/api-key split, so a provider that is merely configured is not treated as
// OAuth.
func TestResolveCredentialForPrintFindsAnEnvironmentKey(t *testing.T) {
	store := newMemoryCredentialStore()
	runtime := runtimeWithCredentialPrintProviders(t, store,
		credentialPrintEnvProvider("openai", "gpt-5.5"),
	)
	runtime.queueAvailabilityRefresh(t.Context())
	// The key comes from the environment, so nothing is stored and
	// ListCredentials cannot see it, but the provider resolves auth anyway.
	if infos, err := runtime.ListCredentials(t.Context()); err != nil || len(infos) != 0 {
		t.Fatalf("stored credentials = %+v, %v; the key must not be stored", infos, err)
	}
	if !runtime.HasConfiguredAuth("openai") {
		t.Fatal("the provider is not configured; the fixture cannot reproduce the case")
	}

	model := "gpt-5.5"
	got, err := ResolveCredentialForPrint(&Args{Model: &model}, runtime, AuthCommandPrintAPIKey, nil)
	if err != nil {
		t.Fatalf("ResolveCredentialForPrint: %v", err)
	}
	if got != "env-openai-key" {
		t.Fatalf("credential = %q; want the environment key", got)
	}

	// print-bearer-token still skips a provider with no OAuth credential: the
	// loosened candidate filter must not make it print an api key.
	if got, err := ResolveCredentialForPrint(&Args{Model: &model}, runtime, AuthCommandPrintBearerToken, nil); err == nil || got != "" {
		t.Fatalf("bearer token = %q, %v; an api-key provider must be skipped", got, err)
	}

	// A bare id matching two configured providers still asks for --provider.
	second := runtimeWithCredentialPrintProviders(t, newMemoryCredentialStore(),
		credentialPrintEnvProvider("openai", "shared-model"),
		credentialPrintEnvProvider("anthropic", "shared-model"),
	)
	ambiguous := "shared-model"
	if _, err := ResolveCredentialForPrint(&Args{Model: &ambiguous}, second, AuthCommandPrintAPIKey, nil); err == nil {
		t.Fatal("an ambiguous bare model id must still ask for --provider")
	}
}

// credentialPrintEnvProvider is credentialPrintProvider with auth that resolves
// from the environment: the API key check passes without a stored credential.
func credentialPrintEnvProvider(id string, modelIDs ...string) *ai.Provider {
	provider := credentialPrintProvider(id, modelIDs...)
	provider.Auth.APIKey = &ai.ApiKeyAuth{
		Name: id + " environment key",
		Check: func(ai.AuthResolveInput) (*ai.AuthCheck, error) {
			return &ai.AuthCheck{Source: "OPENAI_API_KEY", Type: ai.AuthTypeAPIKey}, nil
		},
		Resolve: func(input ai.AuthResolveInput) (*ai.AuthResult, error) {
			return &ai.AuthResult{
				Auth:   ai.ModelAuth{APIKey: "env-" + id + "-key"},
				Source: "OPENAI_API_KEY",
			}, nil
		},
	}
	return provider
}
