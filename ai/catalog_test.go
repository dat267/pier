package ai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// catalogInitProbeEnv marks the child of TestCatalogIsNotDecodedAtPackageInit.
const catalogInitProbeEnv = "PIER_TEST_CATALOG_INIT_PROBE"

// Catalog tests. Ground truth: upstream's generated data (see catalog.go
// header for the regeneration procedure).

func TestCatalogLoadsEveryModel(t *testing.T) {
	if err := CatalogLoadError(); err != nil {
		t.Fatalf("catalog decode: %v", err)
	}
	n := BuiltinModelCount()
	// The catalog drifts as upstream regenerates; assert the known scale.
	if n < 1000 {
		t.Fatalf("builtin models = %d; want >= 1000", n)
	}
	providers := GetBuiltinProviders()
	if len(providers) < 30 {
		t.Fatalf("builtin providers = %d; want >= 30", len(providers))
	}
	for _, want := range []string{"anthropic", "openai", "google", "openrouter", "amazon-bedrock", "zai"} {
		found := false
		for _, p := range providers {
			if p == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("provider %q missing from catalog", want)
		}
	}
}

// Reference: pi v1.4.0 packages/ai/src/providers/openai.models.ts exposes the
// generated OPENAI_CLASSIFIER_MODELS catalog for openai-decisions.
func TestOpenAIClassifierCatalogIncludesDecisionsModel(t *testing.T) {
	model := GetBuiltinClassifierModel("openai", "gpt-6-luna")
	if model == nil {
		t.Fatal("openai classifier gpt-6-luna missing")
	}
	if model.Type != "classifier" || model.API != APIOpenAIDecisions || model.BaseURL != "https://api.openai.com/v1" {
		t.Fatalf("classifier model = %+v", model)
	}
	if model.Cost.Input != 0.1 || model.Cost.Tiers[0].InputTokensAbove != 272000 || model.ContextWindow != 922000 {
		t.Fatalf("classifier pricing/context = %+v, context %d", model.Cost, model.ContextWindow)
	}
}

func TestOpenRouterPlaceholderPricesAreZero(t *testing.T) {
	for _, modelID := range []string{"openrouter/auto", "openrouter/auto-beta", "typesafe/jev-router"} {
		model := GetBuiltinModel("openrouter", modelID)
		if model == nil {
			t.Fatalf("openrouter/%s missing", modelID)
		}
		if model.Cost.Input != 0 || model.Cost.Output != 0 {
			t.Errorf("%s placeholder cost = %+v, want zero rates", modelID, model.Cost)
		}
	}
}

// Reference: pi v1.5.0 f9a26365 packages/ai/catalog/providers/openai.ts and
// openai-codex.ts. GPT-6.1 Terra is in the 1.5.0 catalog with official pricing,
// tool search, mid-conversation effort, and a 500k Codex context window.
func TestCatalogIncludesGPT61Terra(t *testing.T) {
	for _, tc := range []struct {
		provider   string
		api        string
		context    int64
		maxTokens  int64
		tiers      bool
		minimal    string
		toolSearch bool
	}{
		{"openai", APIOpenAIResponses, 272000, 128000, true, "", true},
		{"azure", APIAzureOpenAIResponses, 1050000, 128000, true, "", false},
		{"openai-codex", APIOpenAICodexResponses, 500000, 128000, true, "low", true},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			m := GetBuiltinModel(tc.provider, "gpt-6.1-terra")
			if m == nil {
				t.Fatal("gpt-6.1-terra missing")
			}
			if string(m.API) != tc.api || m.Name != "GPT-6.1 Terra" || !m.Reasoning {
				t.Fatalf("model = %+v", m)
			}
			if m.ContextWindow != tc.context || m.MaxTokens != tc.maxTokens {
				t.Fatalf("context/max = %d/%d; want %d/%d", m.ContextWindow, m.MaxTokens, tc.context, tc.maxTokens)
			}
			if m.Cost.Input != 1 || m.Cost.Output != 5 || m.Cost.CacheRead != 0.05 || m.Cost.CacheWrite != 1.25 {
				t.Fatalf("cost = %+v", m.Cost)
			}
			if tc.tiers {
				if len(m.Cost.Tiers) != 1 || m.Cost.Tiers[0].InputTokensAbove != 272000 {
					t.Fatalf("cost tiers = %+v", m.Cost.Tiers)
				}
			} else if len(m.Cost.Tiers) != 0 {
				t.Fatalf("unexpected cost tiers = %+v", m.Cost.Tiers)
			}
			if off := m.ThinkingLevelMap["off"]; off == nil || *off != "none" {
				t.Fatalf("thinking levels = %+v", m.ThinkingLevelMap)
			}
			if minimal := m.ThinkingLevelMap["minimal"]; (minimal == nil) != (tc.minimal == "") || (minimal != nil && *minimal != tc.minimal) {
				t.Fatalf("minimal thinking = %v; want %q", minimal, tc.minimal)
			}
			if tc.toolSearch {
				if m.Compat == nil || m.Compat.OpenAIResponses == nil || m.Compat.OpenAIResponses.SupportsToolSearch == nil || !*m.Compat.OpenAIResponses.SupportsToolSearch {
					t.Fatalf("tool-search compat = %+v", m.Compat)
				}
			}
		})
	}
}

func TestCatalogAnthropicOpusSpotCheck(t *testing.T) {
	m := GetBuiltinModel("anthropic", "claude-opus-4-5")
	if m == nil {
		t.Fatal("anthropic/claude-opus-4-5 missing")
	}
	if m.API != APIAnthropicMessages || m.Provider != "anthropic" {
		t.Fatalf("api/provider = %s/%s", m.API, m.Provider)
	}
	if m.BaseURL != "https://api.anthropic.com" {
		t.Fatalf("baseUrl = %s", m.BaseURL)
	}
	if !m.Reasoning || m.ContextWindow != 200000 || m.MaxTokens != 64000 {
		t.Fatalf("model = %+v", m)
	}
	if m.Cost.Input != 5 || m.Cost.Output != 25 || m.Cost.CacheRead != 0.5 || m.Cost.CacheWrite != 6.25 {
		t.Fatalf("cost = %+v", m.Cost)
	}
	if len(m.Input) != 2 || m.Input[0] != "text" || m.Input[1] != "image" {
		t.Fatalf("input = %v", m.Input)
	}
	if m.Compat == nil || m.Compat.AnthropicMessages == nil || m.Compat.AnthropicMessages.SupportsStrictTools == nil || !*m.Compat.AnthropicMessages.SupportsStrictTools {
		t.Fatalf("compat = %+v", m.Compat)
	}
}

func TestCatalogCompatArmMatchesAPI(t *testing.T) {
	// Every model with a compat object must decode into exactly the arm
	// matching its api, and every arm must decode losslessly.
	loadCatalog()
	if catalogErr != nil {
		t.Fatal(catalogErr)
	}
	for providerID, apis := range catalog.Providers {
		for api, byID := range apis {
			for modelID := range byID {
				m := GetBuiltinModel(providerID, modelID)
				if m == nil {
					t.Fatalf("model %s/%s failed to load", providerID, modelID)
				}
				if m.API != api {
					t.Fatalf("%s/%s api = %s; want %s", providerID, modelID, m.API, api)
				}
				if m.Compat == nil {
					continue
				}
				arms := 0
				if m.Compat.OpenAICompletions != nil {
					arms++
				}
				if m.Compat.OpenAIResponses != nil {
					arms++
				}
				if m.Compat.AnthropicMessages != nil {
					arms++
				}
				if m.Compat.Bedrock != nil {
					arms++
				}
				if m.Compat.MistralConversations != nil {
					arms++
				}
				if m.Compat.Google != nil {
					arms++
				}
				if arms != 1 {
					t.Fatalf("%s/%s: %d compat arms set", providerID, modelID, arms)
				}
				switch api {
				case APIAnthropicMessages:
					if m.Compat.AnthropicMessages == nil {
						t.Fatalf("%s/%s: anthropic compat missing", providerID, modelID)
					}
				case APIOpenAICompletions:
					if m.Compat.OpenAICompletions == nil {
						t.Fatalf("%s/%s: completions compat missing", providerID, modelID)
					}
				case APIOpenAIResponses, APIAzureOpenAIResponses, APIOpenAICodexResponses:
					if m.Compat.OpenAIResponses == nil {
						t.Fatalf("%s/%s: responses compat missing", providerID, modelID)
					}
				case APIMistralConversations:
					if m.Compat.MistralConversations == nil {
						t.Fatalf("%s/%s: mistral compat missing", providerID, modelID)
					}
				case APIBedrockConverse:
					if m.Compat.Bedrock == nil {
						t.Fatalf("%s/%s: bedrock compat missing", providerID, modelID)
					}
				case APIGoogleGenerativeAI, APIGoogleVertex:
					if m.Compat.Google == nil {
						t.Fatalf("%s/%s: google compat missing", providerID, modelID)
					}
				}
			}
		}
	}
}

func TestCatalogGeneratedAt(t *testing.T) {
	ts := GetBuiltinModelDataGeneratedAt()
	if ts == nil {
		t.Fatal("generatedAt missing or unparsable")
	}
	if ts.IsZero() || ts.After(time.Now().Add(time.Hour)) {
		t.Fatalf("generatedAt implausible: %v", ts)
	}
}

func BenchmarkDecodeBuiltinCatalog(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := decodeCatalog(catalogData); err != nil {
			b.Fatal(err)
		}
	}
}

// The embedded catalog is 1.4 MB and must stay out of package init, because
// decoding there adds work to every process start, including `--version`, which
// never reads the catalog. BenchmarkDecodeBuiltinCatalog tracks the decode cost;
// TestCatalogDecodeAllocationBudget guards against per-model JSON round trips.
// A package-level var that called GetBuiltinModels
// (builtinCopilotModelIDs) put it back in init once and cost every start 49 ms.
//
// The probe needs an untouched process: every other test in this package decodes
// the catalog, and tests share one process. It re-executes the test binary with
// -test.run narrowed to just this test (the pattern ptywatch_test.go uses).
func TestCatalogIsNotDecodedAtPackageInit(t *testing.T) {
	if os.Getenv(catalogInitProbeEnv) == "1" {
		// Package init has run; -test.run filtered out every other test.
		if catalogModels != nil || catalogErr != nil {
			t.Fatalf("the catalog was decoded during package init; that cost lands on every process start")
		}
		return
	}

	var out bytes.Buffer
	cmd := exec.Command(os.Args[0], "-test.run=^TestCatalogIsNotDecodedAtPackageInit$")
	cmd.Env = append(os.Environ(), catalogInitProbeEnv+"=1")
	cmd.Stdout, cmd.Stderr = &out, &out
	// A start failure is environmental (a noexec temp dir, a sandbox), not a
	// regression, so it skips the way ptywatch_test.go skips an unavailable pty.
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot re-exec the test binary: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("a fresh process decoded the catalog during init: %v\n%s", err, out.String())
	}
}

func TestGetEnvApiKey(t *testing.T) {
	// Simple providers: single env var.
	if got := GetEnvApiKey("deepseek", ProviderEnv{"DEEPSEEK_API_KEY": "k"}); got != "k" {
		t.Fatalf("deepseek = %q", got)
	}
	if got := GetEnvApiKey("deepseek", ProviderEnv{}); got != "" {
		t.Fatalf("unset deepseek = %q", got)
	}

	// pi v1.5.2 (b4afdddf) env-api-keys.ts maps the CN individual token plan to
	// QWEN_TOKEN_PLAN_CN_API_KEY, while the global individual plan uses the same
	// variable as qwen-token-plan.
	if got := GetEnvApiKey("qwen-token-plan-individual-cn", ProviderEnv{"QWEN_TOKEN_PLAN_CN_API_KEY": "cn"}); got != "cn" {
		t.Fatalf("qwen-token-plan-individual-cn = %q, want the CN key", got)
	}
	if got := GetEnvApiKey("qwen-token-plan-individual-cn", ProviderEnv{"QWEN_TOKEN_PLAN_API_KEY": "global"}); got != "" {
		t.Fatalf("qwen-token-plan-individual-cn picked the global key: %q", got)
	}
	if got := GetEnvApiKey("qwen-token-plan-individual", ProviderEnv{"QWEN_TOKEN_PLAN_API_KEY": "global"}); got != "global" {
		t.Fatalf("qwen-token-plan-individual = %q", got)
	}

	// TypeSafe resolves from TYPESAFE_API_KEY (pi v1.5.2 env-api-keys.ts).
	if got := GetEnvApiKey("typesafe", ProviderEnv{"TYPESAFE_API_KEY": "t"}); got != "t" {
		t.Fatalf("typesafe = %q", got)
	}
	if got := FindEnvKeys("typesafe", ProviderEnv{"TYPESAFE_API_KEY": "t"}); len(got) != 1 || got[0] != "TYPESAFE_API_KEY" {
		t.Fatalf("typesafe keys = %v", got)
	}

	// Meta resolves from META_API_KEY.
	if got := GetEnvApiKey("meta", ProviderEnv{"META_API_KEY": "m"}); got != "m" {
		t.Fatalf("meta = %q", got)
	}

	// Anthropic: AUTH_TOKEN participates in discovery but is skipped for the
	// key; OAUTH_TOKEN and API_KEY resolve.
	if got := GetEnvApiKey("anthropic", ProviderEnv{AnthropicAuthTokenEnv: "tok"}); got != "" {
		t.Fatalf("anthropic auth token must not resolve as api key, got %q", got)
	}
	if got := GetEnvApiKey("anthropic", ProviderEnv{AnthropicAuthTokenEnv: "tok", AnthropicOAuthTokenEnv: "o", AnthropicAPIKeyEnv: "k"}); got != "o" {
		t.Fatalf("anthropic precedence = %q; want oauth token first", got)
	}
	if got := GetEnvApiKey("anthropic", ProviderEnv{AnthropicAPIKeyEnv: "k"}); got != "k" {
		t.Fatalf("anthropic api key = %q", got)
	}

	// Scoped env beats the process environment.
	t.Setenv("DEEPSEEK_API_KEY", "process")
	if got := GetEnvApiKey("deepseek", ProviderEnv{"DEEPSEEK_API_KEY": "scoped"}); got != "scoped" {
		t.Fatalf("scoped = %q", got)
	}
	if got := GetEnvApiKey("deepseek", ProviderEnv{}); got != "process" {
		t.Fatalf("process fallback = %q", got)
	}

	// google-vertex: ADC + project + location. ADC file presence is
	// environment-dependent: machines logged into gcloud report the ambient
	// branch as authenticated, so the no-ADC expectation only holds without one.
	if !hasVertexAdcCredentials(ProviderEnv{}) {
		if got := GetEnvApiKey("google-vertex", ProviderEnv{
			"GOOGLE_CLOUD_PROJECT":  "p",
			"GOOGLE_CLOUD_LOCATION": "l",
		}); got != "" {
			t.Fatalf("vertex without ADC = %q", got)
		}
	}

	// amazon-bedrock: standard IAM keys.
	if got := GetEnvApiKey("amazon-bedrock", ProviderEnv{
		"AWS_ACCESS_KEY_ID":     "id",
		"AWS_SECRET_ACCESS_KEY": "secret",
	}); got != "<authenticated>" {
		t.Fatalf("bedrock IAM = %q", got)
	}
	if got := GetEnvApiKey("amazon-bedrock", ProviderEnv{"AWS_PROFILE": "default"}); got != "<authenticated>" {
		t.Fatalf("bedrock profile = %q", got)
	}
	if got := GetEnvApiKey("amazon-bedrock", ProviderEnv{"AWS_ACCESS_KEY_ID": "id"}); got != "" {
		t.Fatalf("bedrock partial IAM = %q", got)
	}
}

// TestCloudflareGatewayClaudeIDsAreDashed pins the Cloudflare AI Gateway
// Anthropic passthrough IDs: the gateway forwards the model ID to Anthropic
// unchanged, which rejects the dotted models.dev versions (c10bfb0d7).
func TestCloudflareGatewayClaudeIDsAreDashed(t *testing.T) {
	for _, id := range []string{
		"claude-opus-5-5", "claude-opus-5-6", "claude-sonnet-4-6", "claude-fable-5-1",
		"claude-haiku-4-5", "claude-opus-4-6",
	} {
		if model := GetBuiltinModel("cloudflare-ai-gateway", id); model == nil {
			t.Errorf("missing dashed Cloudflare gateway model %q", id)
		}
	}
	for _, id := range []string{"claude-opus-5.5", "claude-fable-5.1", "claude-haiku-4.5"} {
		if model := GetBuiltinModel("cloudflare-ai-gateway", id); model != nil {
			t.Errorf("dotted Cloudflare gateway model %q must not exist", id)
		}
	}
}

// Reference: pi v1.4.0 (4a080252), src/model-catalog.ts and
// src/providers/openai.models.ts import the generated JSON and flatten it
// without serializing every model again. Most generated descriptors have no
// sampling parameters. Count allocations, not elapsed time, to prevent repeated
// JSON passes from returning to the interactive startup path.
func TestCatalogDecodeAllocationBudget(t *testing.T) {
	const count = 64
	var input strings.Builder
	input.WriteString(`{"providers":{"test":{"openai-completions":{`)
	for i := range count {
		if i > 0 {
			input.WriteByte(',')
		}
		fmt.Fprintf(&input, `"model-%d":{"id":"model-%d","name":"Test model","provider":"test","baseUrl":"https://example.invalid/v1","reasoning":false,"input":["text","image"],"cost":{"input":1,"output":2,"cacheRead":0,"cacheWrite":0},"contextWindow":128000,"maxTokens":8192,"compat":{"supportsStore":false}}`, i, i)
	}
	input.WriteString(`}}}}`)
	data := []byte(input.String())
	// Warm JSON type metadata before measuring a single decode.
	if _, _, err := decodeCatalog(data); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, models, err := decodeCatalog(data)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if len(models["test"]) != count {
		t.Fatalf("decoded %d models, want %d", len(models["test"]), count)
	}
	allocations := after.Mallocs - before.Mallocs
	// Leave headroom above direct decoding for runtime variance, but exclude
	// the former raw-map round trip and unconditional sampling-order scans.
	if allocations > count*40 {
		t.Fatalf("decoding %d models allocated %d objects, want at most %d", count, allocations, count*40)
	}
}

// Reference: pi v1.5.0 (f9a26365) parses the generated catalog into plain
// objects and `JSON.stringify`s a model back to RPC clients (modes/rpc), so a
// model's `compat` object survives a round trip member for member and in
// catalog order. Pier decodes `compat` into per-API structs, which can drop a
// member it does not model; this test walks the generated catalog so a missing
// field fails loudly instead of vanishing from `get_state`/`set_model` output.
// The comparison is by member and value, not bytes: the catalog stores its
// object keys sorted, while pier emits the compat struct's field order.
func TestEveryCatalogModelCompatRoundTrips(t *testing.T) {
	raw, err := os.ReadFile("models_catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Providers map[string]map[string]map[string]json.RawMessage `json:"providers"`
	}
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for provider, apis := range catalog.Providers {
		for api, models := range apis {
			for id, modelRaw := range models {
				var probe struct {
					Compat json.RawMessage `json:"compat"`
				}
				if err := json.Unmarshal(modelRaw, &probe); err != nil {
					t.Fatalf("%s/%s/%s: %v", provider, api, id, err)
				}
				if len(probe.Compat) == 0 || string(probe.Compat) == "null" {
					continue
				}
				var model Model
				if err := json.Unmarshal(modelRaw, &model); err != nil {
					t.Fatalf("%s/%s/%s: %v", provider, api, id, err)
				}
				encoded, err := MarshalJSON(model.Compat)
				if err != nil {
					t.Fatalf("%s/%s/%s: %v", provider, api, id, err)
				}
				var catalogCompat, encodedCompat map[string]any
				if err := json.Unmarshal(probe.Compat, &catalogCompat); err != nil {
					t.Fatalf("%s/%s/%s: %v", provider, api, id, err)
				}
				if err := json.Unmarshal(encoded, &encodedCompat); err != nil {
					t.Fatalf("%s/%s/%s: %v", provider, api, id, err)
				}
				if !reflect.DeepEqual(catalogCompat, encodedCompat) {
					t.Errorf("%s/%s/%s compat = %s; catalog has %s", provider, api, id, encoded, probe.Compat)
				}
				checked++
			}
		}
	}
	if checked < 1000 {
		t.Fatalf("checked %d compat objects; the catalog should hold more", checked)
	}
}
