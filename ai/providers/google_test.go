package providers

import (
	"slices"
	"testing"

	"github.com/dat267/pier/ai"
)

type googleAuthCtx map[string]string

func (c googleAuthCtx) Env(name string) (string, bool) { v, ok := c[name]; return v, ok }
func (c googleAuthCtx) FileExists(string) bool         { return false }

// pi v1.5.2 (b4afdddf) providers/google.ts:11 lists exactly one env var for the
// Gemini key, and env-api-keys.ts:95 maps the provider to that same name. The port
// also accepted GOOGLE_GENERATIVE_AI_API_KEY, which the reference never reads, so a
// user with only that variable set was authenticated here and refused there.
func TestGoogleProviderUsesOnlyTheReferenceEnvVar(t *testing.T) {
	provider := GoogleProvider()
	if provider == nil || provider.Auth.APIKey == nil {
		t.Fatal("no api-key auth")
	}
	resolved, err := provider.Auth.APIKey.Resolve(ai.AuthResolveInput{Ctx: googleAuthCtx{"GEMINI_API_KEY": "k"}})
	if err != nil || resolved == nil {
		t.Fatalf("GEMINI_API_KEY must resolve: %v", err)
	}
	if resolved.Source != "GEMINI_API_KEY" {
		t.Fatalf("source = %q", resolved.Source)
	}
	extra, err := provider.Auth.APIKey.Resolve(ai.AuthResolveInput{Ctx: googleAuthCtx{"GOOGLE_GENERATIVE_AI_API_KEY": "k"}})
	if err != nil {
		t.Fatal(err)
	}
	if extra != nil {
		t.Fatalf("GOOGLE_GENERATIVE_AI_API_KEY resolved as %q, but the reference does not accept it", extra.Source)
	}
}

// pi v1.10.0 e456b5e5d (providers/google-ai-ultra.ts): the Google AI Ultra
// plan provider signs in with an app-supplied Google client, ships the fixed
// plan model list, and stays out of builtinProviders().
func TestGoogleAIUltraProvider(t *testing.T) {
	client := ai.GoogleAIUltraClient{ClientID: "client-id", ClientSecret: "client-secret"}
	provider := GoogleAIUltraProvider(client)
	if provider.ID != "google-ai-ultra" || provider.Name != "Google AI Ultra plan" {
		t.Fatalf("provider = %s %q", provider.ID, provider.Name)
	}
	if provider.BaseURL != "https://generativelanguage.googleapis.com/v1beta" {
		t.Fatalf("baseURL = %q", provider.BaseURL)
	}
	oauth := provider.Auth.OAuth
	if oauth == nil {
		t.Fatal("provider has no OAuth auth")
	}
	if oauth.Name != "Google AI Ultra plan" || !oauth.IsSubscription ||
		oauth.LoginLabel != "Sign in with Google (AI Ultra)" ||
		oauth.SignedInLabel != "Google AI Ultra plan connected" {
		t.Fatalf("oauth = %+v", oauth)
	}

	// pi v1.11.0 a2f9e2d7d catalog/providers/google-ai-ultra.ts adds Gemini
	// Helium and drops the 4 from the Hydrogen, Neon and Carbon display names.
	models := provider.GetModels()
	if len(models) != 5 {
		t.Fatalf("models = %d, want 5: %v", len(models), models)
	}
	ids := make([]string, len(models))
	for i, model := range models {
		ids[i] = model.ID
		if model.API != ai.APIGoogleInteractions || model.Provider != "google-ai-ultra" {
			t.Errorf("model %s = api %q provider %q", model.ID, model.API, model.Provider)
		}
		if !model.Reasoning || model.ContextWindow != 1048576 || model.MaxTokens != 65536 {
			t.Errorf("model %s = %+v", model.ID, model)
		}
		if model.Cost.Input != 0 || model.Cost.Output != 0 {
			t.Errorf("model %s costs %+v, want a plan-covered zero cost", model.ID, model.Cost)
		}
		if model.InputLimits == nil || model.InputLimits.MaxRequestBytes != 100*1024*1024 ||
			model.InputLimits.Images == nil || model.InputLimits.Images.MaxPerRequest != 3600 {
			t.Errorf("model %s limits = %+v", model.ID, model.InputLimits)
		}
	}
	// The generated catalog is keyed by id, so the order is lexical
	// (upstream GOOGLE_AI_ULTRA_MODELS is Object.values of the generated data).
	wantIDs := []string{"gemini-3.5-flash-lite", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon", "gemini-helium"}
	if !slices.Equal(ids, wantIDs) {
		t.Errorf("model IDs = %v, want %v", ids, wantIDs)
	}
	wantNames := map[string]string{
		"gemini-3.5-flash-lite": "Gemini 3.5 Flash-Lite",
		"gemini-4-carbon":       "Gemini Carbon",
		"gemini-4-hydrogen":     "Gemini Hydrogen",
		"gemini-4-neon":         "Gemini Neon",
		"gemini-helium":         "Gemini Helium",
	}
	for _, model := range models {
		if model.Name != wantNames[model.ID] {
			t.Errorf("model %s name = %q, want %q", model.ID, model.Name, wantNames[model.ID])
		}
	}

	for _, builtin := range BuiltinProviders() {
		if builtin.ID == "google-ai-ultra" {
			t.Fatal("google-ai-ultra must not be a built-in provider: it needs the app's own Google client")
		}
	}
}
