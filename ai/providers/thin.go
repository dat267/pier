package providers

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"

	"github.com/dat267/pier/ai"
)

// Port of the thin provider factories in packages/ai/src/providers/*.ts.

// OpenCodeSessionHeader is OpenCode's required per-conversation routing header.
const OpenCodeSessionHeader = "x-opencode-session"

// EnvAPIKeyProviderSpec describes one env-API-key provider factory.
type EnvAPIKeyProviderSpec struct {
	ID      string
	Name    string
	BaseURL string
	// AuthName and EnvVars configure envApiKeyAuth.
	AuthName string
	EnvVars  []string
	// Anthropic/Completions/Responses/Google/Mistral select the API
	// implementations that exist in the port.
	Anthropic   bool
	Completions bool
	Responses   bool
	Google      bool
	Mistral     bool
	Vertex      bool
	Azure       bool
	// OpenCode wraps every implementation with the session header.
	OpenCode bool
	// SystemOneClassifier enables TypeSafe's structured-classification API.
	SystemOneClassifier bool
	// CloudflareSystemOneClassifier enables Workers AI's System One adapter.
	CloudflareSystemOneClassifier bool
	// Auth overrides the default env API-key auth (Cloudflare, Vertex).
	Auth *ai.ApiKeyAuth
	// WrapStreams wraps every implementation (Cloudflare placeholder
	// resolution).
	WrapStreams func(ai.ProviderStreams) ai.ProviderStreams
	// OAuth overrides the provider's OAuth auth (when a flow is ported).
	OAuth *ai.OAuthAuth
}

// EnvAPIKeyProvider builds one provider from a spec.
func EnvAPIKeyProvider(spec EnvAPIKeyProviderSpec) *ai.Provider {
	streams := map[ai.Api]ai.ProviderStreams{}
	if spec.Anthropic {
		streams[ai.APIAnthropicMessages] = anthropicMessagesStreams{}
	}
	if spec.Completions {
		streams[ai.APIOpenAICompletions] = openaiCompletionsStreams{}
	}
	if spec.Responses {
		streams[ai.APIOpenAIResponses] = openaiResponsesStreams{}
	}
	if spec.Google {
		streams[ai.APIGoogleGenerativeAI] = googleGenerativeAIStreams{}
	}
	if spec.Mistral {
		streams[ai.APIMistralConversations] = mistralConversationsStreams{}
	}
	if spec.Vertex {
		streams[ai.APIGoogleVertex] = googleVertexStreams{}
	}
	if spec.Azure {
		streams[ai.APIAzureOpenAIResponses] = azureOpenAIResponsesStreams{}
		// Azure also serves Foundry Chat Completions deployments, which need the same
		// endpoint and deployment resolution (upstream azureProvider wires both APIs).
		if completions, ok := streams[ai.APIOpenAICompletions]; ok {
			streams[ai.APIOpenAICompletions] = azureStreams{inner: completions}
		}
	}
	if spec.OpenCode {
		for api, implementation := range streams {
			streams[api] = WithOpenCodeSessionHeader(implementation)
		}
	}
	if spec.WrapStreams != nil {
		for api, implementation := range streams {
			streams[api] = spec.WrapStreams(implementation)
		}
	}
	authName := spec.AuthName
	if authName == "" {
		authName = spec.Name + " API key"
	}
	auth := ai.ProviderAuth{APIKey: ai.EnvApiKeyAuth(authName, spec.EnvVars)}
	if spec.Auth != nil {
		auth = ai.ProviderAuth{APIKey: spec.Auth}
	}
	switch spec.ID {
	case "xai":
		auth.OAuth = ai.XaiOAuth()
	case "kimi-coding":
		auth.OAuth = ai.KimiCodingOAuth()
	case "openrouter":
		auth.OAuth = ai.OpenRouterOAuth()
	case "openai-codex":
		auth.OAuth = ai.OpenAICodexOAuth()
	}
	if spec.OAuth != nil {
		auth.OAuth = spec.OAuth
	}
	models := ai.GetBuiltinModels(spec.ID)
	var images map[string]ai.ProviderImages
	if spec.ID == "openrouter" {
		// OpenRouter lists its generated image models next to chat and
		// classifier models and dispatches them through its two image APIs
		// (upstream providers/openrouter.ts).
		models = append(models, ai.GetBuiltinImageModels(spec.ID)...)
		images = map[string]ai.ProviderImages{
			ai.KnownImagesApiOpenRouter:     ai.OpenRouterImages{},
			ai.KnownImagesApiOpenRouterChat: ai.OpenRouterChatImages{},
		}
	}
	classifiers := map[string]ai.ProviderClassifier{}
	if spec.SystemOneClassifier {
		models = append(models, ai.GetBuiltinClassifierModels(spec.ID)...)
		classifiers[ai.APITypeSafeSystemOne] = ai.TypeSafeSystemOne{}
	}
	if spec.CloudflareSystemOneClassifier {
		models = append(models, ai.GetBuiltinClassifierModels(spec.ID)...)
		classifiers[ai.APICloudflareWorkersAISystemOne] = CloudflareClassifier(ai.CloudflareWorkersAISystemOne{})
	}
	options := ai.CreateProviderOptions{
		ID:          spec.ID,
		Name:        spec.Name,
		BaseURL:     spec.BaseURL,
		Auth:        auth,
		Models:      models,
		Classifiers: classifiers,
		Images:      images,
	}
	if len(streams) == 1 {
		for _, implementation := range streams {
			options.Single = implementation
		}
	} else {
		options.ByAPI = map[string]ai.ProviderStreams{}
		maps.Copy(options.ByAPI, streams)
	}
	return ai.CreateProvider(options)
}

// ThinProviderSpecs lists every provider whose factory is a base URL plus env
// API-key auth (upstream's per-provider *.ts factories).
var ThinProviderSpecs = []EnvAPIKeyProviderSpec{
	{ID: "ant-ling", Name: "Ant Ling", BaseURL: "https://api.ant-ling.com/v1", EnvVars: []string{"ANT_LING_API_KEY"}, Completions: true},
	{ID: "baseten", Name: "Baseten", BaseURL: "https://inference.baseten.co/v1", EnvVars: []string{"BASETEN_API_KEY"}, Completions: true, SystemOneClassifier: true},
	{ID: "cerebras", Name: "Cerebras", BaseURL: "https://api.cerebras.ai/v1", EnvVars: []string{"CEREBRAS_API_KEY"}, Completions: true},
	{ID: "deepseek", Name: "DeepSeek", BaseURL: "https://api.deepseek.com", EnvVars: []string{"DEEPSEEK_API_KEY"}, Completions: true},
	{ID: "fireworks", Name: "Fireworks", BaseURL: "https://api.fireworks.ai/inference", EnvVars: []string{"FIREWORKS_API_KEY"}, Anthropic: true, Completions: true},
	{ID: "groq", Name: "Groq", BaseURL: "https://api.groq.com/openai/v1", EnvVars: []string{"GROQ_API_KEY"}, Completions: true},
	{ID: "huggingface", Name: "Hugging Face", BaseURL: "https://router.huggingface.co/v1", AuthName: "Hugging Face token", EnvVars: []string{"HF_TOKEN"}, Completions: true},
	{ID: "kimi-coding", Name: "Kimi For Coding", BaseURL: "https://api.kimi.com/coding/v1", AuthName: "Kimi API key", EnvVars: []string{"KIMI_API_KEY"}, Completions: true},
	{ID: "minimax", Name: "MiniMax", BaseURL: "https://api.minimax.io/anthropic", EnvVars: []string{"MINIMAX_API_KEY"}, Anthropic: true},
	{ID: "minimax-cn", Name: "MiniMax CN", BaseURL: "https://api.minimaxi.com/anthropic", AuthName: "MiniMax CN API key", EnvVars: []string{"MINIMAX_CN_API_KEY"}, Anthropic: true},
	{ID: "mistral", Name: "Mistral", BaseURL: "https://api.mistral.ai", EnvVars: []string{"MISTRAL_API_KEY"}, Mistral: true},
	{ID: "moonshotai", Name: "Moonshot AI", BaseURL: "https://api.moonshot.ai/v1", EnvVars: []string{"MOONSHOT_API_KEY"}, Completions: true},
	{ID: "moonshotai-cn", Name: "Moonshot AI CN", BaseURL: "https://api.moonshot.cn/v1", AuthName: "Moonshot AI API key", EnvVars: []string{"MOONSHOT_API_KEY"}, Completions: true},
	{ID: "nvidia", Name: "NVIDIA", BaseURL: "https://integrate.api.nvidia.com/v1", EnvVars: []string{"NVIDIA_API_KEY"}, Completions: true},
	{ID: "opencode", Name: "OpenCode Zen", AuthName: "OpenCode API key", EnvVars: []string{"OPENCODE_API_KEY"}, Anthropic: true, Google: true, Completions: true, Responses: true, OpenCode: true, SystemOneClassifier: true},
	{ID: "opencode-go", Name: "OpenCode Go", AuthName: "OpenCode API key", EnvVars: []string{"OPENCODE_API_KEY"}, Anthropic: true, Google: true, Completions: true, Responses: true, OpenCode: true, SystemOneClassifier: true},
	{ID: "openrouter", Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1", EnvVars: []string{"OPENROUTER_API_KEY"}, Anthropic: true, Completions: true, SystemOneClassifier: true},
	{ID: "qwen-token-plan", Name: "Qwen Token Plan Team", BaseURL: "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1", EnvVars: []string{"QWEN_TOKEN_PLAN_TEAM_API_KEY", "QWEN_TOKEN_PLAN_API_KEY"}, Completions: true},
	{ID: "qwen-token-plan-cn", Name: "Qwen Token Plan Team CN", BaseURL: "https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1", AuthName: "Qwen Token Plan Team CN API key", EnvVars: []string{"QWEN_TOKEN_PLAN_TEAM_CN_API_KEY", "QWEN_TOKEN_PLAN_CN_API_KEY"}, Completions: true},
	{ID: "qwen-token-plan-individual", Name: "Qwen Token Plan Individual", BaseURL: "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1", AuthName: "Qwen Token Plan Individual API key", EnvVars: []string{"QWEN_TOKEN_PLAN_INDIVIDUAL_API_KEY", "QWEN_TOKEN_PLAN_API_KEY"}, Completions: true},
	{ID: "qwen-token-plan-individual-cn", Name: "Qwen Token Plan Individual CN", BaseURL: "https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1", AuthName: "Qwen Token Plan Individual CN API key", EnvVars: []string{"QWEN_TOKEN_PLAN_INDIVIDUAL_CN_API_KEY", "QWEN_TOKEN_PLAN_CN_API_KEY"}, Completions: true},
	{ID: "together", Name: "Together", BaseURL: "https://api.together.ai/v1", EnvVars: []string{"TOGETHER_API_KEY"}, Completions: true},
	{ID: "typesafe", Name: "TypeSafe", AuthName: "TypeSafe API key", EnvVars: []string{"TYPESAFE_API_KEY"}, SystemOneClassifier: true},
	{ID: "vercel-ai-gateway", Name: "Vercel AI Gateway", BaseURL: "https://ai-gateway.vercel.sh", AuthName: "Vercel AI Gateway API key", EnvVars: []string{"AI_GATEWAY_API_KEY"}, Anthropic: true, SystemOneClassifier: true},
	{ID: "xai", Name: "xAI", BaseURL: "https://api.x.ai/v1", EnvVars: []string{"XAI_API_KEY"}, Responses: true},
	{ID: "xiaomi", Name: "Xiaomi", BaseURL: "https://api.xiaomimimo.com/v1", EnvVars: []string{"XIAOMI_API_KEY"}, Completions: true},
	{ID: "xiaomi-token-plan-ams", Name: "Xiaomi Token Plan AMS", BaseURL: "https://token-plan-ams.xiaomimimo.com/v1", AuthName: "Xiaomi Token Plan AMS API key", EnvVars: []string{"XIAOMI_TOKEN_PLAN_AMS_API_KEY"}, Completions: true},
	{ID: "xiaomi-token-plan-cn", Name: "Xiaomi Token Plan CN", BaseURL: "https://token-plan-cn.xiaomimimo.com/v1", AuthName: "Xiaomi Token Plan CN API key", EnvVars: []string{"XIAOMI_TOKEN_PLAN_CN_API_KEY"}, Completions: true},
	{ID: "xiaomi-token-plan-sgp", Name: "Xiaomi Token Plan SGP", BaseURL: "https://token-plan-sgp.xiaomimimo.com/v1", AuthName: "Xiaomi Token Plan SGP API key", EnvVars: []string{"XIAOMI_TOKEN_PLAN_SGP_API_KEY"}, Completions: true},
	{ID: "zai", Name: "Z.AI", BaseURL: "https://api.z.ai/api/coding/paas/v4", EnvVars: []string{"ZAI_API_KEY"}, Completions: true},
	{ID: "zai-coding-cn", Name: "Z.AI Coding CN", BaseURL: "https://open.bigmodel.cn/api/coding/paas/v4", AuthName: "Z.AI Coding CN API key", EnvVars: []string{"ZAI_CODING_CN_API_KEY"}, Completions: true},
}

// WithOpenCodeSessionHeader adds OpenCode's routing header before dispatch
// (upstream withOpenCodeSessionHeader).
func WithOpenCodeSessionHeader(streams ai.ProviderStreams) ai.ProviderStreams {
	withSession := func(options *ai.StreamOptions) *ai.StreamOptions {
		if options == nil || options.SessionID == "" {
			return options
		}
		for name := range options.Headers {
			if equalFoldASCII(name, OpenCodeSessionHeader) {
				return options
			}
		}
		headers := ai.ProviderHeaders{}
		maps.Copy(headers, options.Headers)
		session := options.SessionID
		headers[OpenCodeSessionHeader] = &session
		cloned := *options
		cloned.Headers = headers
		return &cloned
	}
	return openCodeStreams{inner: streams, withSession: withSession}
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range len(a) {
		ca, cb := a[index], b[index]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// openCodeStreams wraps a provider's streams with the session header.
type openCodeStreams struct {
	inner       ai.ProviderStreams
	withSession func(*ai.StreamOptions) *ai.StreamOptions
}

func (s openCodeStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	return s.inner.Stream(model, context, s.withSession(options))
}

func (s openCodeStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	if options == nil {
		return s.inner.StreamSimple(model, context, nil)
	}
	cloned := *options
	cloned.StreamOptions = derefStreamOptions(s.withSession(&options.StreamOptions))
	return s.inner.StreamSimple(model, context, &cloned)
}

// MistralProvider builds the built-in Mistral provider.
func MistralProvider() *ai.Provider { return EnvAPIKeyProvider(thinByID("mistral")) }

// AzureProvider builds the built-in Azure provider.
func AzureProvider() *ai.Provider {
	return EnvAPIKeyProvider(EnvAPIKeyProviderSpec{
		ID: "azure", Name: "Azure", Azure: true, Completions: true,
		AuthName: "Azure OpenAI API key", EnvVars: []string{"AZURE_OPENAI_API_KEY"},
	})
}

const vertexDefaultADCPath = "~/.config/gcloud/application_default_credentials.json"

// vertexAPIKeyAuth ports providers/google-vertex.ts vertexAuth: an explicit
// API key or Application Default Credentials with project and location.
func vertexAPIKeyAuth() *ai.ApiKeyAuth {
	return &ai.ApiKeyAuth{
		Name: "Google Cloud credentials",
		Login: func(interaction *ai.AuthInteraction) (*ai.ApiKeyCredential, error) {
			if err := ctxErrOf(interaction.Ctx); err != nil {
				return nil, err
			}
			method, err := interaction.Prompt(ai.AuthPrompt{
				Type:    ai.AuthPromptSelect,
				Message: "Select Google Vertex AI authentication method:",
				SelectOptions: []ai.AuthSelectOption{
					{ID: "api-key", Label: "Google Cloud API key"},
					{ID: "adc", Label: "Application Default Credentials"},
					{ID: "service-account", Label: "Service account credentials file"},
				},
			})
			if err != nil {
				return nil, err
			}
			if err := ctxErrOf(interaction.Ctx); err != nil {
				return nil, err
			}
			if method == "api-key" {
				key, err := interaction.Prompt(ai.AuthPrompt{Type: ai.AuthPromptSecret, Message: "Enter Google Cloud API key"})
				if err != nil {
					return nil, err
				}
				return ai.NewApiKeyCredential(key), nil
			}
			if method != "adc" && method != "service-account" {
				return nil, errors.New("Unknown Google Vertex AI auth method: " + method)
			}
			message := "Run `gcloud auth application-default login`, then provide the project and location."
			if method == "service-account" {
				message = "Provide a service account credentials file, project, and location."
			}
			interaction.Notify(ai.AuthEvent{
				Type:    ai.AuthEventInfo,
				Message: message,
				Links: []ai.AuthInfoLink{{
					Label: "Application Default Credentials",
					URL:   "https://cloud.google.com/docs/authentication/provide-credentials-adc",
				}},
			})
			project, err := interaction.Prompt(ai.AuthPrompt{Type: ai.AuthPromptText, Message: "Enter Google Cloud project ID"})
			if err != nil {
				return nil, err
			}
			location, err := interaction.Prompt(ai.AuthPrompt{Type: ai.AuthPromptText, Message: "Enter Google Cloud location"})
			if err != nil {
				return nil, err
			}
			credentialsPath := ""
			if method == "service-account" {
				credentialsPath, err = interaction.Prompt(ai.AuthPrompt{Type: ai.AuthPromptText, Message: "Enter service account credentials file path"})
				if err != nil {
					return nil, err
				}
			}
			env := ai.ProviderEnv{
				"GOOGLE_CLOUD_PROJECT":  project,
				"GOOGLE_CLOUD_LOCATION": location,
			}
			if credentialsPath != "" {
				env["GOOGLE_APPLICATION_CREDENTIALS"] = credentialsPath
			}
			return &ai.ApiKeyCredential{Env: env, EnvPresent: true}, nil
		},
		Resolve: func(input ai.AuthResolveInput) (*ai.AuthResult, error) {
			env := func(name string) (string, bool, error) {
				if err := ctxErrOf(input.Ctx2); err != nil {
					return "", false, err
				}
				value, ok := input.Ctx.Env(name)
				if err := ctxErrOf(input.Ctx2); err != nil {
					return "", false, err
				}
				return value, ok && value != "", nil
			}

			var key string
			keyDefined := false
			if input.Credential != nil && (input.Credential.KeyPresent || input.Credential.Key != "") {
				key = input.Credential.Key
				keyDefined = true
			}
			if !keyDefined {
				var err error
				key, _, err = env("GOOGLE_CLOUD_API_KEY")
				if err != nil {
					return nil, err
				}
			}
			if key != "" {
				source := "GOOGLE_CLOUD_API_KEY"
				if input.Credential != nil && input.Credential.Key != "" {
					source = "stored credential"
				}
				return &ai.AuthResult{Auth: ai.ModelAuth{APIKey: key}, Source: source}, nil
			}

			var credEnv ai.ProviderEnv
			if input.Credential != nil {
				credEnv = input.Credential.Env
			}
			adcPath, adcPathSet := "", false
			if value, ok := credEnv["GOOGLE_APPLICATION_CREDENTIALS"]; ok {
				adcPath, adcPathSet = value, true
			} else {
				value, ok, err := env("GOOGLE_APPLICATION_CREDENTIALS")
				if err != nil {
					return nil, err
				}
				if ok {
					adcPath, adcPathSet = value, true
				}
			}
			if !adcPathSet {
				adcPath = vertexDefaultADCPath
			}
			if err := ctxErrOf(input.Ctx2); err != nil {
				return nil, err
			}
			hasCredentials := input.Ctx.FileExists(adcPath)
			if err := ctxErrOf(input.Ctx2); err != nil {
				return nil, err
			}

			var project string
			if value, ok := credEnv["GOOGLE_CLOUD_PROJECT"]; ok {
				project = value
			} else {
				value, ok, err := env("GOOGLE_CLOUD_PROJECT")
				if err != nil {
					return nil, err
				}
				if ok {
					project = value
				} else {
					value, ok, err = env("GCLOUD_PROJECT")
					if err != nil {
						return nil, err
					}
					if ok {
						project = value
					}
				}
			}
			var location string
			if value, ok := credEnv["GOOGLE_CLOUD_LOCATION"]; ok {
				location = value
			} else {
				value, ok, err := env("GOOGLE_CLOUD_LOCATION")
				if err != nil {
					return nil, err
				}
				if ok {
					location = value
				}
			}
			if hasCredentials && project != "" && location != "" {
				source := "gcloud application default credentials"
				if input.Credential != nil {
					source = "stored credential"
				}
				return &ai.AuthResult{
					Auth:   ai.ModelAuth{},
					Env:    credEnv,
					Source: source,
				}, nil
			}
			return nil, nil
		},
	}
}

// GoogleVertexProvider builds the built-in Vertex provider.
func GoogleVertexProvider() *ai.Provider {
	return EnvAPIKeyProvider(EnvAPIKeyProviderSpec{
		ID: "google-vertex", Name: "Google Vertex AI", Vertex: true,
		Auth: vertexAPIKeyAuth(),
	})
}

// GitHubCopilotProvider builds the built-in GitHub Copilot provider
// (upstream githubCopilotProvider). OAuth model filtering by the credential's
// available model ids is ported; the OAuth login flow is not.
// copilotV1Classifier adds the version prefix Copilot requires for its
// classifier APIs: it serves them at /v1/systemone and /v1/decisions while its
// chat APIs have no version prefix, and the login replaces the catalog base URL
// with the account's endpoint, so the prefix is added per request (pi v1.5.2
// providers/github-copilot.ts copilotV1).
type copilotV1Classifier struct {
	inner ai.ProviderClassifier
}

func (c copilotV1Classifier) Classify(model *ai.Model, classifierContext ai.ClassifierContext, options *ai.ClassifierOptions) *ai.ClassifierResult {
	if model != nil {
		copied := *model
		copied.BaseURL = strings.TrimRight(copied.BaseURL, "/") + "/v1"
		model = &copied
	}
	return c.inner.Classify(model, classifierContext, options)
}

func GitHubCopilotProvider() *ai.Provider {
	return ai.CreateProvider(ai.CreateProviderOptions{
		ID:      "github-copilot",
		Name:    "GitHub Copilot",
		BaseURL: "https://api.individual.githubcopilot.com",
		Auth: ai.ProviderAuth{
			APIKey: ai.EnvApiKeyAuth("GitHub Copilot token", []string{"COPILOT_GITHUB_TOKEN"}),
			OAuth:  ai.GitHubCopilotOAuth(),
		},
		// The classifier catalog ships the System One models Copilot serves; the
		// provider offers them alongside its chat models (pi v1.5.2 b4afdddf
		// providers/github-copilot.ts).
		Models: append(ai.GetBuiltinModels("github-copilot"), ai.GetBuiltinClassifierModels("github-copilot")...),
		Classifiers: map[string]ai.ProviderClassifier{
			ai.APIOpenAIDecisions:   copilotV1Classifier{inner: ai.OpenAIDecisions{}},
			ai.APITypeSafeSystemOne: copilotV1Classifier{inner: ai.TypeSafeSystemOne{}},
		},
		FilterModels: func(models []*ai.Model, credential *ai.Credential) []*ai.Model {
			available := copilotCredentialModelIDs(credential, ai.CopilotAvailableModelKey)
			if available == nil {
				return models
			}
			filtered := make([]*ai.Model, 0, len(models))
			for _, model := range models {
				if available[model.ID] {
					filtered = append(filtered, model)
				}
			}
			return filtered
		},
		// The reference's filterAllModels gates chat models on the picker list and
		// classifier models on their own list, because decision models are never
		// picker-enabled and so never appear in availableModelIds
		// (providers/github-copilot.ts). Without this, an account that recorded
		// one decision model was still offered every classifier the catalog
		// ships. A list the credential does not carry leaves that type
		// unfiltered, as upstream's `!available ||` does.
		FilterAllModels: func(models []*ai.Model, credential *ai.Credential) []*ai.Model {
			chat := copilotCredentialModelIDs(credential, ai.CopilotAvailableModelKey)
			classifiers := copilotCredentialModelIDs(credential, ai.CopilotAvailableClassifierModelKey)
			if chat == nil && classifiers == nil {
				return models
			}
			filtered := make([]*ai.Model, 0, len(models))
			for _, model := range models {
				available := chat
				if model.Type == "classifier" {
					available = classifiers
				}
				if available == nil || available[model.ID] {
					filtered = append(filtered, model)
				}
			}
			return filtered
		},
		ByAPI: map[string]ai.ProviderStreams{
			ai.APIAnthropicMessages: anthropicMessagesStreams{},
			ai.APIOpenAICompletions: openaiCompletionsStreams{},
			ai.APIOpenAIResponses:   openaiResponsesStreams{},
		},
	})
}

// OpenAICodexProvider builds the built-in Codex provider.
func OpenAICodexProvider() *ai.Provider { return ai.OpenAICodexProvider() }

// AmazonBedrockProvider builds the built-in Bedrock provider.
func AmazonBedrockProvider() *ai.Provider { return ai.AmazonBedrockProvider() }

// RadiusProvider builds the dynamic Radius gateway provider (upstream
// radiusProvider). Its pi-messages adapter is the ported
// `api/pi-messages.ts` implementation.
func RadiusProvider(gateway string) *ai.Provider {
	return ai.RadiusProvider(ai.RadiusProviderOptions{Gateway: gateway, Streams: piMessagesStreams{}})
}

// BuiltinProviderIDs is the upstream builtinProviders() order.
var BuiltinProviderIDs = []string{
	"amazon-bedrock", "ant-ling", "anthropic", "azure", "baseten", "cerebras",
	"cloudflare-ai-gateway", "cloudflare-workers-ai", "deepseek", "fireworks", "github-copilot",
	"google", "google-vertex", "groq", "huggingface", "kimi-coding", "meta", "minimax", "minimax-cn",
	"mistral", "moonshotai", "moonshotai-cn", "nvidia", "openai", "openai-codex", "opencode",
	"opencode-go", "openrouter", "qwen-token-plan", "qwen-token-plan-cn",
	"qwen-token-plan-individual", "qwen-token-plan-individual-cn", "radius", "together", "typesafe", "vercel-ai-gateway", "xai", "xiaomi",
	"xiaomi-token-plan-ams", "xiaomi-token-plan-cn", "xiaomi-token-plan-sgp", "zai", "zai-coding-cn",
}

// UnportedBuiltinProviderIDs lists built-in providers whose factories are not
// ported. Every upstream provider is now ported, so the list is empty; it stays
// so later gaps are recorded explicitly instead of silently.
var UnportedBuiltinProviderIDs = []string{}

// BuiltinProviders returns every built-in provider whose adapter is ported, in
// upstream order and freshly constructed (upstream builtinProviders).
func BuiltinProviders() []*ai.Provider {
	unported := map[string]bool{}
	for _, id := range UnportedBuiltinProviderIDs {
		unported[id] = true
	}
	var providers []*ai.Provider
	for _, id := range BuiltinProviderIDs {
		if unported[id] {
			continue
		}
		if provider := builtinProvider(id); provider != nil {
			providers = append(providers, provider)
		}
	}
	return providers
}

func builtinProvider(id string) *ai.Provider {
	switch id {
	case "radius":
		return RadiusProvider("")
	case "amazon-bedrock":
		return AmazonBedrockProvider()
	case "openai-codex":
		return OpenAICodexProvider()
	case "anthropic":
		return AnthropicProvider(anthropicMessagesStreams{})
	case "google":
		return GoogleProvider()
	case "google-vertex":
		return GoogleVertexProvider()
	case "openai":
		return OpenAIProvider()
	case "azure":
		return AzureProvider()
	case "github-copilot":
		return GitHubCopilotProvider()
	case "cloudflare-ai-gateway":
		return CloudflareAIGatewayProvider()
	case "cloudflare-workers-ai":
		return CloudflareWorkersAIProvider()
	case "mistral":
		return MistralProvider()
	case "meta":
		return MetaProvider()
	}
	spec := thinByID(id)
	if spec.ID == "" || spec.ID != id {
		return nil
	}
	return EnvAPIKeyProvider(spec)
}

// BuiltinModels builds a Models registry with every ported built-in provider
// registered (upstream builtinModels).
func BuiltinModels(models *ai.Models) *ai.Models {
	for _, provider := range BuiltinProviders() {
		models.SetProvider(provider)
	}
	return models
}

func thinByID(id string) EnvAPIKeyProviderSpec {
	for _, spec := range ThinProviderSpecs {
		if spec.ID == id {
			return spec
		}
	}
	return EnvAPIKeyProviderSpec{ID: id, Name: id}
}

// ─── API implementation adapters ─────────────────────────────────────────────

// anthropicMessagesStreams adapts the anthropic-messages implementation.
type anthropicMessagesStreams struct{}

func (anthropicMessagesStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamAnthropic(model, context, &ai.AnthropicOptions{StreamOptions: derefStreamOptions(options)})
}

func (anthropicMessagesStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamAnthropicSimple(model, context, options)
}

// googleGenerativeAIStreams adapts the google-generative-ai implementation.
type googleGenerativeAIStreams struct{}

func (googleGenerativeAIStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamGoogleGenerativeAI(model, context, &ai.GoogleOptions{StreamOptions: derefStreamOptions(options)})
}

func (googleGenerativeAIStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamGoogleGenerativeAISimple(model, context, options)
}

// mistralConversationsStreams adapts the mistral-conversations implementation.
type mistralConversationsStreams struct{}

func (mistralConversationsStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamMistralConversations(model, context, &ai.MistralOptions{StreamOptions: derefStreamOptions(options)})
}

func (mistralConversationsStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamMistralConversationsSimple(model, context, options)
}

// googleVertexStreams adapts the google-vertex implementation.
type googleVertexStreams struct{}

func (googleVertexStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamGoogleVertex(model, context, &ai.GoogleVertexOptions{
		StreamOptions: derefStreamOptions(options),
	})
}

func (googleVertexStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamGoogleVertexSimple(model, context, options)
}

// azureOpenAIResponsesStreams adapts the azure-openai-responses implementation.
type azureOpenAIResponsesStreams struct{}

func (azureOpenAIResponsesStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamAzureOpenAIResponses(model, context, &ai.AzureOpenAIResponsesOptions{
		StreamOptions: derefStreamOptions(options),
	})
}

func (azureOpenAIResponsesStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamAzureOpenAIResponsesSimple(model, context, options)
}

// jsonUnmarshalLenient decodes a credential extra field.
func jsonUnmarshalLenient(raw []byte, target any) error {
	if len(raw) == 0 {
		return errors.New("empty value")
	}
	return json.Unmarshal(raw, target)
}

// piMessagesStreams adapts the pi-messages implementation.
type piMessagesStreams struct{}

func (piMessagesStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamPiMessages(model, context, &ai.PiMessagesOptions{StreamOptions: derefStreamOptions(options)})
}

func (piMessagesStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	return ai.StreamPiMessagesSimple(model, context, options)
}

// copilotCredentialModelIDs reads one model-id list an OAuth login recorded in
// the credential's extra fields (upstream accountModelIds). It reports nil when
// there is no usable list, which both callers read as "no filter for this
// type", matching the reference's `!Array.isArray(...) || !every(string)` test.
func copilotCredentialModelIDs(credential *ai.Credential, key string) map[string]bool {
	if credential == nil || credential.Type != ai.CredentialOAuth || credential.OAuth == nil {
		return nil
	}
	raw, ok := credential.OAuth.Extra[key]
	if !ok {
		return nil
	}
	// Every member must be a JSON string, as upstream's
	// `ids.every((id) => typeof id === "string")` requires: one `null` or number
	// fails the whole array and means "no filter". Decoding straight into
	// []string accepted a null as "" and applied a filter the reference does not
	// (D854).
	var members []json.RawMessage
	if err := jsonUnmarshalLenient(raw, &members); err != nil {
		return nil
	}
	// A JSON null decodes into a nil slice without error. Upstream's
	// Array.isArray rejects it, so an explicit null must not become an empty
	// filter that hides every model.
	if members == nil {
		return nil
	}
	ids := make([]string, 0, len(members))
	for _, member := range members {
		var id string
		if len(member) == 0 || member[0] != '"' || json.Unmarshal(member, &id) != nil {
			return nil
		}
		ids = append(ids, id)
	}
	available := make(map[string]bool, len(ids))
	for _, id := range ids {
		available[id] = true
	}
	return available
}
