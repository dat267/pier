package providers

import (
	"github.com/dat267/pier/ai"
)

// Port of providers/google.ts (Generative AI API).

const googleBaseURL = "https://generativelanguage.googleapis.com/v1beta"

// googleStreams adapts the google-generative-ai implementation.
type googleStreams struct{}

func (googleStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	opts := &ai.GoogleOptions{StreamOptions: derefStreamOptions(options)}
	return ai.StreamGoogleGenerativeAI(model, context, opts)
}

func (googleStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamGoogleGenerativeAISimple(model, context, options)
}

// GoogleProvider builds the built-in Google provider (port of googleProvider).
// API keys resolve from GEMINI_API_KEY only, which is the single name
// google.ts:11 lists and env-api-keys.ts:95 maps; the port also accepted
// GOOGLE_GENERATIVE_AI_API_KEY, which the reference never reads.
func GoogleProvider() *ai.Provider {
	return ai.CreateProvider(ai.CreateProviderOptions{
		ID:      "google",
		Name:    "Google",
		BaseURL: googleBaseURL,
		Auth: ai.ProviderAuth{APIKey: ai.EnvApiKeyAuth("Gemini API key",
			[]string{"GEMINI_API_KEY"})},
		Models: ai.GetBuiltinModels("google"),
		Single: googleStreams{},
	})
}

// googleInteractionsStreams adapts the google-interactions implementation.
type googleInteractionsStreams struct{}

func (googleInteractionsStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamGoogleInteractions(model, context, &ai.GoogleInteractionsOptions{
		StreamOptions: derefStreamOptions(options),
	})
}

func (googleInteractionsStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamGoogleInteractionsSimple(model, context, options)
}

// GoogleAIUltraProvider builds the Google AI Ultra plan provider (port of
// googleAiUltraProvider). It is not part of BuiltinProviders(): the OAuth login
// needs the app's own Google client, so the app registers the provider itself.
// The client is kept for the OAuth flow the login wiring installs.
func GoogleAIUltraProvider(client ai.GoogleAIUltraClient) *ai.Provider {
	_ = client
	return ai.CreateProvider(ai.CreateProviderOptions{
		ID:      "google-ai-ultra",
		Name:    "Google AI Ultra plan",
		BaseURL: googleBaseURL,
		Auth: ai.ProviderAuth{OAuth: &ai.OAuthAuth{
			Name:           "Google AI Ultra plan",
			IsSubscription: true,
			LoginLabel:     "Sign in with Google (AI Ultra)",
			SignedInLabel:  "Google AI Ultra plan connected",
		}},
		Models: ai.GetBuiltinModels("google-ai-ultra"),
		Single: googleInteractionsStreams{},
	})
}
