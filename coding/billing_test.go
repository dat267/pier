package coding

import (
	"context"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

func billingTestSession(t *testing.T, model *ai.Model, runtime *ModelRuntime) *AgentSession {
	t.Helper()
	tempAgentDir(t)
	session, err := NewAgentSession(&SessionConfig{
		Cwd:      t.TempDir(),
		Model:    model,
		StreamFn: stubStreamFn,
		Sessions: NewSessionManager(t.TempDir(), nil),
		Control:  &AgentSessionControl{ModelRuntime: runtime},
	})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func subscriptionBillingRuntime(t *testing.T) *ModelRuntime {
	t.Helper()
	store := newMemoryCredentialStore()
	expires := time.Now().Add(time.Hour).UnixMilli()
	store.entries["sub"] = &ai.Credential{Type: ai.CredentialOAuth, OAuth: &ai.OAuthCredential{
		OAuthCredentials: ai.OAuthCredentials{Access: "a", Refresh: "r", Expires: expires},
	}}
	provider := ai.CreateProvider(ai.CreateProviderOptions{
		ID: "sub", Name: "sub",
		Auth: ai.ProviderAuth{OAuth: &ai.OAuthAuth{
			IsSubscription: true,
			ToAuth: func(credential *ai.OAuthCredential) (*ai.ModelAuth, error) {
				return &ai.ModelAuth{APIKey: credential.Access}, nil
			},
		}},
		Models: []*ai.Model{{ID: "m", Name: "m", API: ai.APIOpenAICompletions, Provider: "sub"}},
	})
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true, RefreshOnCreate: new(false),
		Credentials: store, ModelsStore: NewInMemoryCodingAgentModelsStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.defaults = map[string]*ai.Provider{"sub": provider}
	runtime.builtins = map[string]*ai.Provider{"sub": provider}
	runtime.rebuildProviders()
	if err := runtime.runAvailabilityRefresh(context.Background(), runtime.availabilitySeq, runtime.availabilityErrSeq); err != nil {
		t.Fatal(err)
	}
	return runtime
}

// TestGetBillingLabel ports pi v1.11.0 9bd17161e
// packages/coding-agent/src/core/billing.ts getBillingLabel (footer-width.test.ts
// subscription and Radius cases, adapted to pier's session label API, D141).
func TestGetBillingLabel(t *testing.T) {
	radiusModel := radiusBillingModel("radius", "balanced")
	radiusSession := billingTestSession(t, radiusModel, nil)
	if got := GetBillingLabel(radiusSession); got != "" {
		t.Fatalf("radius without response = %q, want empty", got)
	}
	HandleBillingResponse(radiusSession, radiusModel, ai.ProviderResponse{Status: 200, Headers: map[string]string{"x-radius-credit-pool": "plan"}})
	if got := GetBillingLabel(radiusSession); got != "(sub)" {
		t.Fatalf("radius plan label = %q, want (sub)", got)
	}
	HandleBillingResponse(radiusSession, radiusModel, ai.ProviderResponse{Status: 200, Headers: map[string]string{"x-radius-credit-pool": "payg"}})
	if got := GetBillingLabel(radiusSession); got != "(payg)" {
		t.Fatalf("radius payg label = %q, want (payg)", got)
	}

	// A non-Radius response clears the Radius label.
	otherModel := *radiusModel
	otherModel.API = ai.APIOpenAIResponses
	HandleBillingResponse(radiusSession, &otherModel, ai.ProviderResponse{Status: 200, Headers: map[string]string{}})
	if got := GetBillingLabel(radiusSession); got != "" {
		t.Fatalf("label after non-pi-messages response = %q, want empty", got)
	}

	// Kimi Coding is subscription-backed despite API-key authentication.
	kimi := &ai.Model{ID: "kimi-for-coding", API: ai.APIAnthropicMessages, Provider: "kimi-coding"}
	if got := GetBillingLabel(billingTestSession(t, kimi, nil)); got != "(sub)" {
		t.Fatalf("kimi-coding label = %q, want (sub)", got)
	}

	// A signed-in subscription OAuth provider reports (sub); an API-key provider
	// does not.
	subscription := subscriptionBillingRuntime(t)
	if !subscription.IsUsingSubscription("sub") {
		t.Fatal("test setup: sub should be subscription-backed")
	}
	subModel := &ai.Model{ID: "m", API: ai.APIOpenAICompletions, Provider: "sub"}
	if got := GetBillingLabel(billingTestSession(t, subModel, subscription)); got != "(sub)" {
		t.Fatalf("subscription OAuth label = %q, want (sub)", got)
	}
	apiKeyModel := &ai.Model{ID: "alpha-model", API: ai.APIOpenAICompletions, Provider: "alpha"}
	apiKeyRuntime := runtimeWithProviders(t, stubProvider("alpha"))
	if err := apiKeyRuntime.SetRuntimeAPIKey(context.Background(), "alpha", "sk-alpha"); err != nil {
		t.Fatal(err)
	}
	if err := apiKeyRuntime.runAvailabilityRefresh(context.Background(), apiKeyRuntime.availabilitySeq, apiKeyRuntime.availabilityErrSeq); err != nil {
		t.Fatal(err)
	}
	if got := GetBillingLabel(billingTestSession(t, apiKeyModel, apiKeyRuntime)); got != "" {
		t.Fatalf("API-key label = %q, want empty", got)
	}
}
