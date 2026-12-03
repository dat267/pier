package providers

import (
	"context"
	"fmt"
	"time"

	"github.com/dat267/pier/ai"
)

// Port of providers/anthropic.ts (auth resolution and provider factory).
// The api implementation wires in when the HTTP/SSE layer lands.

const (
	anthropicBaseURL = "https://api.anthropic.com"
)

// AnthropicAPIKeyEnv, OAuth token and auth-token env names (env-api-keys.ts).
const (
	AnthropicAuthTokenEnv  = ai.AnthropicAuthTokenEnv
	AnthropicOAuthTokenEnv = ai.AnthropicOAuthTokenEnv
	AnthropicAPIKeyEnv     = ai.AnthropicAPIKeyEnv
)

// AnthropicAPIKeyAuth ports anthropicApiKeyAuth: stored credential wins,
// then ANTHROPIC_AUTH_TOKEN (as a Bearer header), then OAUTH_TOKEN, then
// API_KEY.
func AnthropicAPIKeyAuth() *ai.ApiKeyAuth {
	return &ai.ApiKeyAuth{
		Name: "Anthropic API key",
		Login: func(interaction *ai.AuthInteraction) (*ai.ApiKeyCredential, error) {
			if err := ctxErrOf(interaction.Ctx); err != nil {
				return nil, err
			}
			key, err := interaction.Prompt(ai.AuthPrompt{Type: ai.AuthPromptSecret, Message: "Enter Anthropic API key"})
			if err != nil {
				return nil, err
			}
			if err := ctxErrOf(interaction.Ctx); err != nil {
				return nil, err
			}
			return ai.NewApiKeyCredential(key), nil
		},
		Resolve: func(input ai.AuthResolveInput) (*ai.AuthResult, error) {
			if err := ctxErrOf(input.Ctx2); err != nil {
				return nil, err
			}
			if input.Credential != nil && input.Credential.Key != "" {
				return &ai.AuthResult{
					Auth:   ai.ModelAuth{APIKey: input.Credential.Key},
					Env:    input.Credential.Env,
					Source: "stored credential",
				}, nil
			}

			// Truthiness, like the reference's `if (authToken)`: an empty token
			// would otherwise send `Authorization: Bearer ` and shadow a real
			// API key behind it (D668).
			if authToken, ok := input.Ctx.Env(AnthropicAuthTokenEnv); ok && authToken != "" {
				if err := ctxErrOf(input.Ctx2); err != nil {
					return nil, err
				}
				return &ai.AuthResult{
					Auth:   ai.ModelAuth{Headers: ai.ProviderHeaders{"Authorization": new("Bearer " + authToken)}},
					Source: AnthropicAuthTokenEnv,
				}, nil
			}

			for _, envVar := range []string{AnthropicOAuthTokenEnv, AnthropicAPIKeyEnv} {
				apiKey, ok := input.Ctx.Env(envVar)
				if err := ctxErrOf(input.Ctx2); err != nil {
					return nil, err
				}
				// `if (apiKey)`: an empty variable falls through to the next one
				// (D668).
				if ok && apiKey != "" {
					return &ai.AuthResult{Auth: ai.ModelAuth{APIKey: apiKey}, Source: envVar}, nil
				}
			}

			// Workload identity federation (upstream anthropicApiKeyAuth): last in
			// line so keys and ANTHROPIC_AUTH_TOKEN keep winning, as in the SDK.
			// The ids are provider config rather than auth, so they travel in Env.
			federation := ai.ProviderEnv{}
			for _, envVar := range []string{
				ai.AnthropicFederationRuleIDEnv, ai.AnthropicOrganizationIDEnv, ai.AnthropicIdentityTokenFileEnv,
			} {
				value, ok := input.Ctx.Env(envVar)
				if err := ctxErrOf(input.Ctx2); err != nil {
					return nil, err
				}
				// The reference tests truthiness (`if (!value) return undefined`),
				// so an empty id abandons federation instead of satisfying it
				// with a value the SDK cannot exchange (D668).
				if !ok || value == "" {
					return nil, nil
				}
				federation[envVar] = value
			}
			for _, envVar := range []string{ai.AnthropicServiceAccountIDEnv, ai.AnthropicWorkspaceIDEnv} {
				value, ok := input.Ctx.Env(envVar)
				if err := ctxErrOf(input.Ctx2); err != nil {
					return nil, err
				}
				// Optional, and skipped when empty: the reference's `if (value)`
				// is truthiness (D668).
				if ok && value != "" {
					federation[envVar] = value
				}
			}
			return &ai.AuthResult{Env: federation, Source: "workload identity federation"}, nil
		},
	}
}

func ctxErrOf(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// anthropicStreams adapts the anthropic-messages implementation to
// ai.ProviderStreams.
type anthropicStreams struct{}

func (anthropicStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	anthropicOptions := &ai.AnthropicOptions{StreamOptions: derefStreamOptions(options)}
	return ai.StreamAnthropic(model, context, anthropicOptions)
}

func (anthropicStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamAnthropicSimple(model, context, options)
}

func (anthropicStreams) FetchDeferred(model *ai.Model, handle *ai.DeferredHandle, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	stream := ai.NewAssistantMessageEventStream()
	err := fmt.Errorf("Provider anthropic does not support deferred responses for \"%s\"", model.API)
	msgText := err.Error()
	msg := &ai.AssistantMessage{API: model.API, Provider: model.Provider, Model: model.ID,
		StopReason: ai.StopError, ErrorMessage: &msgText, Timestamp: time.Now().UnixMilli()}
	stream.Push(ai.AssistantMessageEvent{Type: ai.EventError, Reason: ai.StopError, Error: msg})
	stream.End(&msg)
	return stream
}

func derefStreamOptions(options *ai.StreamOptions) ai.StreamOptions {
	if options == nil {
		return ai.StreamOptions{}
	}
	return *options
}

// AnthropicProvider builds the built-in Anthropic provider with its catalog
// models (port of anthropicProvider). The api implementation argument
// completes the wiring; nil means the provider streams errors until the
// anthropic-messages implementation is registered.
func AnthropicProvider(streams ai.ProviderStreams) *ai.Provider {
	models := ai.GetBuiltinModels("anthropic")
	return ai.CreateProvider(ai.CreateProviderOptions{
		ID:      "anthropic",
		Name:    "Anthropic",
		BaseURL: anthropicBaseURL,
		Auth: ai.ProviderAuth{
			APIKey: AnthropicAPIKeyAuth(),
			// OAuth (Claude Pro/Max): the flow lives in the ai package, so the
			// provider holds it directly (upstream uses lazyOAuth for bundlers).
			OAuth: ai.AnthropicOAuth(),
		},
		Models: models,
		Single: func() ai.ProviderStreams {
			if streams != nil {
				return streams
			}
			return anthropicStreams{}
		}(),
	})
}
