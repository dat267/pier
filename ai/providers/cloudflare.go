package providers

import (
	"context"
	"strings"

	"github.com/dat267/pier/ai"
)

// Port of providers/cloudflare-auth.ts, providers/cloudflare-stream.ts, and the
// endpoint constants in api/cloudflare.ts.

// Cloudflare endpoint constants.
const (

	// CloudflareAIGatewayAnthropicBaseURL is the Anthropic passthrough route.
	CloudflareAIGatewayAnthropicBaseURL = "https://gateway.ai.cloudflare.com/v1/{CLOUDFLARE_ACCOUNT_ID}/{CLOUDFLARE_GATEWAY_ID}/anthropic"
)

// Cloudflare env names.
const (
	CloudflareAPIKeyEnv    = "CLOUDFLARE_API_KEY"
	CloudflareAccountIDEnv = "CLOUDFLARE_ACCOUNT_ID"
	CloudflareGatewayIDEnv = "CLOUDFLARE_GATEWAY_ID"
)

// CloudflareAuthKind names the two Cloudflare providers.
type CloudflareAuthKind = string

const (
	CloudflareAuthWorkersAI CloudflareAuthKind = "workers-ai"
	CloudflareAuthAIGateway CloudflareAuthKind = "ai-gateway"
)

// cloudflareResolveValue merges one field: the credential value wins, then the
// ambient environment (upstream resolveValue's per-field merge, so a key-only
// credential still picks up the account id from the environment).
//
// The signal is checked only on the ambient path: upstream's resolveValue calls
// `if (fromCredential !== undefined) return fromCredential;` before its first
// throwIfAborted, so a complete credential resolves even after an abort (D666).
// A cancellation on that path is reported as the error, not as an absent value,
// because upstream's throwIfAborted raises it.
func cloudflareResolveValue(signal context.Context, name string, ctx ai.AuthContext, credential *ai.ApiKeyCredential) (string, bool, error) {
	if credential != nil {
		if name == CloudflareAPIKeyEnv && (credential.KeyPresent || credential.Key != "") {
			return credential.Key, true, nil
		}
		if credential.Env != nil {
			if value, ok := credential.Env[name]; ok {
				return value, true, nil
			}
		}
	}
	if err := ctxErrOf(signal); err != nil {
		return "", false, err
	}
	if ctx == nil {
		return "", false, nil
	}
	value, ok := ctx.Env(name)
	if err := ctxErrOf(signal); err != nil {
		return "", false, err
	}
	return value, ok, nil
}

// resolveCloudflareEnv resolves the API key plus the account/gateway ids
// (upstream resolveCloudflareEnv).
func resolveCloudflareEnv(signal context.Context, kind CloudflareAuthKind, ctx ai.AuthContext, credential *ai.ApiKeyCredential) (*ai.AuthResult, bool, error) {
	apiKey, hasKey, err := cloudflareResolveValue(signal, CloudflareAPIKeyEnv, ctx, credential)
	if err != nil {
		return nil, false, err
	}
	accountID, hasAccount, err := cloudflareResolveValue(signal, CloudflareAccountIDEnv, ctx, credential)
	if err != nil {
		return nil, false, err
	}
	gatewayID := ""
	hasGateway := true
	if kind == CloudflareAuthAIGateway {
		gatewayID, hasGateway, err = cloudflareResolveValue(signal, CloudflareGatewayIDEnv, ctx, credential)
		if err != nil {
			return nil, false, err
		}
	}
	if !hasKey || apiKey == "" || !hasAccount || accountID == "" || !hasGateway || (kind == CloudflareAuthAIGateway && gatewayID == "") {
		return nil, false, nil
	}

	env := ai.ProviderEnv{CloudflareAccountIDEnv: accountID}
	if gatewayID != "" {
		env[CloudflareGatewayIDEnv] = gatewayID
	}
	source := CloudflareAPIKeyEnv
	if credential != nil {
		source = "stored credential"
	}
	auth := ai.ModelAuth{}
	if kind == CloudflareAuthAIGateway {
		// The gateway authenticates with cf-aig-authorization; the SDK-style
		// placeholders are suppressed so a request header never overrides the
		// gateway's stored provider keys.
		bearer := "Bearer " + apiKey
		auth.Headers = ai.ProviderHeaders{
			"cf-aig-authorization": &bearer,
			"Authorization":        nil,
			"x-api-key":            nil,
		}
	} else {
		auth.APIKey = apiKey
	}
	return &ai.AuthResult{Auth: auth, Env: env, Source: source}, true, nil
}

// CloudflareWorkersAIAuth is the Workers AI auth (upstream
// cloudflareWorkersAIAuth).
func CloudflareWorkersAIAuth() *ai.ApiKeyAuth {
	return &ai.ApiKeyAuth{
		Name: "Cloudflare API key",
		Login: func(interaction *ai.AuthInteraction) (*ai.ApiKeyCredential, error) {
			key, err := interaction.Prompt(ai.AuthPrompt{Type: ai.AuthPromptSecret, Message: "Enter Cloudflare API key"})
			if err != nil {
				return nil, err
			}
			accountID, err := interaction.Prompt(ai.AuthPrompt{Type: ai.AuthPromptText, Message: "Enter Cloudflare account ID"})
			if err != nil {
				return nil, err
			}
			credential := ai.NewApiKeyCredential(key)
			credential.Env = ai.ProviderEnv{CloudflareAccountIDEnv: accountID}
			return credential, nil
		},
		Resolve: cloudflareResolver(CloudflareAuthWorkersAI),
	}
}

// CloudflareAIGatewayAuth is the AI Gateway auth (upstream
// cloudflareAIGatewayAuth).
func CloudflareAIGatewayAuth() *ai.ApiKeyAuth {
	return &ai.ApiKeyAuth{
		Name: "Cloudflare API key",
		Login: func(interaction *ai.AuthInteraction) (*ai.ApiKeyCredential, error) {
			key, err := interaction.Prompt(ai.AuthPrompt{Type: ai.AuthPromptSecret, Message: "Enter Cloudflare API key"})
			if err != nil {
				return nil, err
			}
			accountID, err := interaction.Prompt(ai.AuthPrompt{Type: ai.AuthPromptText, Message: "Enter Cloudflare account ID"})
			if err != nil {
				return nil, err
			}
			gatewayID, err := interaction.Prompt(ai.AuthPrompt{Type: ai.AuthPromptText, Message: "Enter Cloudflare AI Gateway ID"})
			if err != nil {
				return nil, err
			}
			credential := ai.NewApiKeyCredential(key)
			credential.Env = ai.ProviderEnv{
				CloudflareAccountIDEnv: accountID, CloudflareGatewayIDEnv: gatewayID,
			}
			return credential, nil
		},
		Resolve: cloudflareResolver(CloudflareAuthAIGateway),
	}
}

// cloudflareResolver is the Resolve of both Cloudflare auths: it resolves the
// kind's env and fails late on a cancelled context, like upstream, whose
// resolveValue checks the signal only on the ambient path and whose resolve has
// no entry check. An entry check here would fail a complete stored credential
// on an already-aborted signal that upstream resolves (D666).
func cloudflareResolver(kind CloudflareAuthKind) func(ai.AuthResolveInput) (*ai.AuthResult, error) {
	return func(input ai.AuthResolveInput) (*ai.AuthResult, error) {
		result, ok, err := resolveCloudflareEnv(input.Ctx2, kind, input.Ctx, input.Credential)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
		return result, nil
	}
}

// ResolveCloudflareModel materializes the account/gateway placeholders in a
// model's base URL from the resolved provider env (upstream
// resolveCloudflareModel).
func ResolveCloudflareModel(model *ai.Model, env ai.ProviderEnv) *ai.Model {
	if len(env) == 0 || model == nil {
		return model
	}
	// cloudflare-stream.ts uses `env[NAME] ?? "{NAME}"`, a NULLISH check: a member
	// that is present but empty substitutes the empty string, and only an absent
	// member keeps the marker. Requiring a non-empty value left the placeholder in
	// the URL and sent it to the API.
	baseURL := model.BaseURL
	if value, ok := env[CloudflareAccountIDEnv]; ok {
		baseURL = strings.ReplaceAll(baseURL, "{"+CloudflareAccountIDEnv+"}", value)
	}
	if value, ok := env[CloudflareGatewayIDEnv]; ok {
		baseURL = strings.ReplaceAll(baseURL, "{"+CloudflareGatewayIDEnv+"}", value)
	}
	if baseURL == model.BaseURL {
		return model
	}
	cloned := *model
	cloned.BaseURL = baseURL
	return &cloned
}

// CloudflareStreams wraps an API implementation so account/gateway placeholders
// materialize before dispatch (upstream cloudflareStreams).
func CloudflareStreams(streams ai.ProviderStreams) ai.ProviderStreams {
	return cloudflareStreams{inner: streams}
}

// CloudflareClassifier resolves account/gateway URL placeholders before a
// classifier request, matching upstream cloudflareClassifier.
func CloudflareClassifier(classifier ai.ProviderClassifier) ai.ProviderClassifier {
	return cloudflareClassifier{inner: classifier}
}

type cloudflareClassifier struct {
	inner ai.ProviderClassifier
}

func (c cloudflareClassifier) Classify(model *ai.Model, context ai.ClassifierContext, options *ai.ClassifierOptions) *ai.ClassifierResult {
	var env ai.ProviderEnv
	if options != nil {
		env = options.Env
	}
	return c.inner.Classify(ResolveCloudflareModel(model, env), context, options)
}

type cloudflareStreams struct {
	inner ai.ProviderStreams
}

func (s cloudflareStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	var env ai.ProviderEnv
	if options != nil {
		env = options.Env
	}
	return s.inner.Stream(ResolveCloudflareModel(model, env), context, options)
}

func (s cloudflareStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	var env ai.ProviderEnv
	if options != nil {
		env = options.Env
	}
	return s.inner.StreamSimple(ResolveCloudflareModel(model, env), context, options)
}

// CloudflareWorkersAIProvider builds the Workers AI provider (upstream
// cloudflareWorkersAIProvider).
func CloudflareWorkersAIProvider() *ai.Provider {
	return EnvAPIKeyProvider(EnvAPIKeyProviderSpec{
		ID: "cloudflare-workers-ai", Name: "Cloudflare Workers AI",
		Auth: CloudflareWorkersAIAuth(), Completions: true,
		WrapStreams: CloudflareStreams, CloudflareSystemOneClassifier: true,
	})
}

// CloudflareAIGatewayProvider builds the AI Gateway provider (upstream
// cloudflareAIGatewayProvider). The api map is pinned to all three APIs because
// the generated catalog's `workers-ai/*` entries appear and disappear over
// time.
func CloudflareAIGatewayProvider() *ai.Provider {
	return EnvAPIKeyProvider(EnvAPIKeyProviderSpec{
		ID: "cloudflare-ai-gateway", Name: "Cloudflare AI Gateway",
		Auth:      CloudflareAIGatewayAuth(),
		Anthropic: true, Completions: true, Responses: true,
		WrapStreams: CloudflareStreams,
	})
}
