package coding

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
)

// Round 98 tests: models.json loading and validation (core/model-config.ts) and
// stripJsonComments (utils/json.ts).

func TestStripJSONComments(t *testing.T) {
	cases := map[string]string{
		`{"a":1}`:                          `{"a":1}`,
		"{\"a\":1} // trailing":            `{"a":1} `,
		"{\n// leading\n\"a\":1\n}":        "{\n\n\"a\":1\n}",
		`{"url":"https://x//y"}`:           `{"url":"https://x//y"}`,
		`{"a":"// not a comment"}`:         `{"a":"// not a comment"}`,
		`{"a":"quote \" // still string"}`: `{"a":"quote \" // still string"}`,
		`{"a":[1,2,],}`:                    `{"a":[1,2]}`,
		"{\"a\":1,\n}":                     "{\"a\":1\n}",
		`{"a":","}`:                        `{"a":","}`,
		`{"a":",}"}`:                       `{"a":",}"}`,
	}
	for input, want := range cases {
		if got := StripJSONComments(input); got != want {
			t.Errorf("StripJSONComments(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestModelConfigLoad(t *testing.T) {
	// No path yields an empty config without error.
	empty := LoadModelConfig("")
	if empty.GetError() != "" || len(empty.GetProviderIDs()) != 0 {
		t.Fatalf("config = %+v", empty)
	}
	if provider := empty.GetProvider("anthropic"); provider != nil {
		t.Fatalf("provider = %+v", provider)
	}

	// A missing file is empty, not an error.
	missing := LoadModelConfig(filepath.Join(t.TempDir(), "models.json"))
	if missing.GetError() != "" || len(missing.GetProviderIDs()) != 0 {
		t.Fatalf("config = %+v", missing)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	content := `{
		// providers can be added here
		"providers": {
			"custom": {
				"name": "Custom",
				"baseUrl": "https://custom.example.com/v1",
				"apiKey": "$CUSTOM_KEY",
				"api": "openai-completions",
				"headers": { "X-Custom": "1", },
				"compat": { "supportsStore": false, "thinkingFormat": "qwen", "maxTokensField": "max_tokens" },
				"authHeader": true,
				"models": [
					{
						"id": "custom-model",
						"name": "Custom Model",
						"reasoning": true,
						"thinkingLevelMap": { "high": "high", "off": null },
						"input": ["text", "image"],
						"cost": { "input": 1, "output": 2, "cacheRead": 0.1, "cacheWrite": 0.2, "tiers": [ { "inputTokensAbove": 1000, "input": 3, "output": 4, "cacheRead": 0.3, "cacheWrite": 0.4 } ] },
						"contextWindow": 1000,
						"maxTokens": 100,
						"samplingParams": { "temperature": 0.5, "nested": { "a": 1 } },
						"headers": { "X-Model": "2" }
					}
				],
				"modelOverrides": {
					"builtin": { "name": "Override", "cost": { "input": 9 }, "contextWindow": 42 }
				}
			},
			"radius": { "oauth": "radius" }
		}
	}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	config := LoadModelConfig(path)
	if err := config.GetError(); err != "" {
		t.Fatalf("error = %s", err)
	}
	ids := config.GetProviderIDs()
	if !slices.Equal(ids, []string{"custom", "radius"}) {
		t.Fatalf("ids = %v, want [custom radius]", ids)
	}
	provider := config.GetProvider("custom")
	if provider == nil || provider.Name != "Custom" || provider.BaseURL != "https://custom.example.com/v1" ||
		provider.APIKey != "$CUSTOM_KEY" || provider.API != "openai-completions" {
		t.Fatalf("provider = %+v", provider)
	}
	if provider.Headers["X-Custom"] != "1" || provider.AuthHeader == nil || !*provider.AuthHeader {
		t.Fatalf("provider = %+v", provider)
	}
	if provider.Compat == nil || provider.Compat.SupportsStore == nil || *provider.Compat.SupportsStore ||
		provider.Compat.ThinkingFormat == nil || *provider.Compat.ThinkingFormat != "qwen" ||
		provider.Compat.MaxTokensField == nil || *provider.Compat.MaxTokensField != "max_tokens" {
		t.Fatalf("compat = %+v", provider.Compat)
	}
	if len(provider.Models) != 1 {
		t.Fatalf("models = %+v", provider.Models)
	}
	model := provider.Models[0]
	if model.ID != "custom-model" || model.Name != "Custom Model" || model.Reasoning == nil || !*model.Reasoning {
		t.Fatalf("model = %+v", model)
	}
	if !slices.Equal(model.Input, []string{"text", "image"}) || model.ContextWindow == nil || *model.ContextWindow != 1000 ||
		model.MaxTokens == nil || *model.MaxTokens != 100 {
		t.Fatalf("model = %+v", model)
	}
	if model.Cost == nil || model.Cost.Input != 1 || model.Cost.Output != 2 ||
		model.Cost.CacheRead != 0.1 || model.Cost.CacheWrite != 0.2 || len(model.Cost.Tiers) != 1 {
		t.Fatalf("cost = %+v", model.Cost)
	}
	tier := model.Cost.Tiers[0]
	if tier.InputTokensAbove != 1000 || tier.Input != 3 || tier.Output != 4 ||
		tier.CacheRead != 0.3 || tier.CacheWrite != 0.4 {
		t.Fatalf("cost tier = %+v", tier)
	}
	if model.Headers["X-Model"] != "2" {
		t.Fatalf("model headers = %v", model.Headers)
	}
	if model.ThinkingLevelMap[ai.ThinkOff] != nil {
		t.Fatal("off must be null")
	}
	if level := model.ThinkingLevelMap[ai.ThinkHigh]; level == nil || *level != "high" {
		t.Fatalf("thinkingLevelMap = %+v", model.ThinkingLevelMap)
	}
	if model.SamplingParams["temperature"] != 0.5 {
		t.Fatalf("samplingParams = %+v", model.SamplingParams)
	}
	nested, ok := model.SamplingParams["nested"].(map[string]any)
	if !ok || len(nested) != 1 || nested["a"] != float64(1) {
		t.Fatalf("nested samplingParams = %+v", model.SamplingParams["nested"])
	}
	override := provider.ModelOverrides["builtin"]
	if override.Name != "Override" || override.Cost == nil || override.Cost.Input == nil || *override.Cost.Input != 9 ||
		override.ContextWindow == nil || *override.ContextWindow != 42 {
		t.Fatalf("override = %+v", override)
	}
	radius := config.GetProvider("radius")
	if radius == nil || radius.OAuth != "radius" {
		t.Fatalf("radius = %+v", radius)
	}

	// The returned provider is a copy: mutating it leaves the config intact.
	provider.Name = "Mutated"
	if again := config.GetProvider("custom"); again.Name != "Custom" {
		t.Fatalf("config was mutated: %+v", again)
	}
	// GetProviderIDs returns a copy.
	ids[0] = "mutated"
	if got := config.GetProviderIDs(); got[0] != "custom" {
		t.Fatalf("GetProviderIDs returned the caller's slice: %q", got)
	}
}

// TestModelConfigProviderIDSortOrder pins JSON.parse's key ordering: an
// integer-like provider id leads in ascending numeric order, not file order
// (`getProviderIds()` is `[...this.providers.keys()]` over a Map built from
// JSON.parse, model-config.ts:213-215). D716.
func TestModelConfigProviderIDSortOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	content := `{ "providers": { "10": {}, "9": {}, "b": {}, "0": {} } }`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	config := LoadModelConfig(path)
	if err := config.GetError(); err != "" {
		t.Fatalf("error = %s", err)
	}
	if got, want := config.GetProviderIDs(), []string{"0", "9", "10", "b"}; !slices.Equal(got, want) {
		t.Fatalf("GetProviderIDs = %v, want %v", got, want)
	}
}

func TestModelConfigErrors(t *testing.T) {
	dir := t.TempDir()
	write := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(dir, "models.json")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// Parse failures keep the upstream prefix and file line.
	config := LoadModelConfig(write(t, "{ not json"))
	if !strings.HasPrefix(config.GetError(), "Failed to parse models.json: ") ||
		!strings.Contains(config.GetError(), "File: ") {
		t.Fatalf("error = %q", config.GetError())
	}
	if len(config.GetProviderIDs()) != 0 {
		t.Fatalf("ids = %v", config.GetProviderIDs())
	}

	// A JSON array is not an object.
	config = LoadModelConfig(write(t, "[]"))
	if !strings.Contains(config.GetError(), "Invalid models.json schema:\n  - root: Expected object") {
		t.Fatalf("error = %q", config.GetError())
	}

	// Missing providers.
	config = LoadModelConfig(write(t, "{}"))
	if !strings.Contains(config.GetError(), "- providers: Expected required property") {
		t.Fatalf("error = %q", config.GetError())
	}

	// A model without an id, plus a wrong-typed field.
	config = LoadModelConfig(write(t, `{"providers":{"p":{"models":[{"name":"x"}]}}}`))
	if !strings.Contains(config.GetError(), "- providers.p.models.0.id: Expected required property") {
		t.Fatalf("error = %q", config.GetError())
	}
	config = LoadModelConfig(write(t, `{"providers":{"p":{"authHeader":"yes"}}}`))
	if !strings.Contains(config.GetError(), "- providers.p.authHeader: Expected boolean") {
		t.Fatalf("error = %q", config.GetError())
	}
	// pi v1.10.0 23b38e60d providers/model-schema.ts ModelCostSchema declares
	// imageOutput as an optional number, so a string is a schema failure. Without
	// the check the file validated, the typed decode then failed and the whole
	// provider silently vanished while its id stayed in the order list.
	config = LoadModelConfig(write(t, `{"providers":{"p":{"models":[{"id":"m","cost":{"input":1,"output":2,"cacheRead":0,"cacheWrite":0,"imageOutput":"0.5"}}]}}}`))
	if !strings.Contains(config.GetError(), "- providers.p.models.0.cost.imageOutput: Expected number") {
		t.Fatalf("imageOutput error = %q", config.GetError())
	}
	if len(config.GetProviderIDs()) != 0 {
		t.Fatalf("ids = %v", config.GetProviderIDs())
	}
	config = LoadModelConfig(write(t, `{"providers":{"p":{"models":[{"id":""}]}}}`))
	if !strings.Contains(config.GetError(), "- providers.p.models.0.id: Expected string length greater or equal to 1") {
		t.Fatalf("error = %q", config.GetError())
	}
	config = LoadModelConfig(write(t, `{"providers":{"p":{"models":[{"id":"m","input":["pdf"]}]}}}`))
	if !strings.Contains(config.GetError(), "- providers.p.models.0.input.0: Expected union value") {
		t.Fatalf("error = %q", config.GetError())
	}
	config = LoadModelConfig(write(t, `{"providers":{"p":{"models":[{"id":"m","cost":{"input":1}}]}}}`))
	if !strings.Contains(config.GetError(), "- providers.p.models.0.cost.output: Expected required property") {
		t.Fatalf("error = %q", config.GetError())
	}
	// Override costs are partial.
	config = LoadModelConfig(write(t, `{"providers":{"p":{"modelOverrides":{"m":{"cost":{"input":1}}}}}}`))
	if config.GetError() != "" {
		t.Fatalf("error = %q", config.GetError())
	}
	partialCost := config.GetProvider("p").ModelOverrides["m"].Cost
	if partialCost == nil || partialCost.Input == nil || *partialCost.Input != 1 || partialCost.Output != nil {
		t.Fatalf("partial override cost = %+v", partialCost)
	}
	// Compat literal validation.
	config = LoadModelConfig(write(t, `{"providers":{"p":{"compat":{"thinkingFormat":"nope"}}}}`))
	if !strings.Contains(config.GetError(), "- providers.p.compat.thinkingFormat: Expected union value") {
		t.Fatalf("error = %q", config.GetError())
	}
	config = LoadModelConfig(write(t, `{"providers":{"p":{"compat":{"sessionAffinityFormat":"openrouter"}}}}`))
	if config.GetError() != "" {
		t.Fatalf("error = %q", config.GetError())
	}
	if affinity := config.GetProvider("p").Compat.SessionAffinityFormat; affinity == nil || *affinity != "openrouter" {
		t.Fatalf("sessionAffinityFormat = %v, want openrouter", affinity)
	}
	// Per-thinking-level sampling params: each level must be a record.
	config = LoadModelConfig(write(t, `{"providers":{"p":{"models":[{"id":"m","samplingParamsByThinkingLevel":{"low":{"top_p":0.5},"max":{"temperature":1}}}]}}}`))
	if config.GetError() != "" {
		t.Fatalf("error = %q", config.GetError())
	}
	byLevel := config.GetProvider("p").Models[0].SamplingParamsByThinkingLevel
	if byLevel["low"]["top_p"] != 0.5 || byLevel["max"]["temperature"] != float64(1) {
		t.Fatalf("samplingParamsByThinkingLevel = %+v", byLevel)
	}
	config = LoadModelConfig(write(t, `{"providers":{"p":{"models":[{"id":"m","samplingParamsByThinkingLevel":{"low":5}}]}}}`))
	if !strings.Contains(config.GetError(), "- providers.p.models.0.samplingParamsByThinkingLevel.low: Expected object") {
		t.Fatalf("error = %q", config.GetError())
	}
	// Unknown compat keys are allowed (typebox does not reject them).
	config = LoadModelConfig(write(t, `{"providers":{"p":{"compat":{"futureOption":true}}}}`))
	if config.GetError() != "" {
		t.Fatalf("error = %q", config.GetError())
	}
	// Unknown top-level keys are allowed too.
	config = LoadModelConfig(write(t, `{"providers":{},"extra":1}`))
	if config.GetError() != "" || len(config.GetProviderIDs()) != 0 {
		t.Fatalf("error = %q", config.GetError())
	}
	// Chat template kwargs: variable form, scalar form, invalid variable.
	config = LoadModelConfig(write(t, `{"providers":{"p":{"compat":{"chatTemplateKwargs":{"a":{"$var":"thinking.enabled","omitWhenOff":true},"b":1,"c":"x","d":null}}}}}`))
	if config.GetError() != "" {
		t.Fatalf("error = %q", config.GetError())
	}
	kwarg := config.GetProvider("p").Compat.ChatTemplateKwargs["a"]
	if kwarg.Variable == nil || kwarg.Variable.Var != "thinking.enabled" || kwarg.Variable.OmitWhenOff == nil || !*kwarg.Variable.OmitWhenOff {
		t.Fatalf("kwarg = %+v", kwarg)
	}
	long := config.GetProvider("p").Compat
	if long.ChatTemplateKwargs["b"].Scalar != float64(1) || long.ChatTemplateKwargs["c"].Scalar != "x" || long.ChatTemplateKwargs["d"].Scalar != nil {
		t.Fatalf("kwargs = %+v", long.ChatTemplateKwargs)
	}
	config = LoadModelConfig(write(t, `{"providers":{"p":{"compat":{"chatTemplateKwargs":{"a":{"$var":"nope"}}}}}}`))
	if !strings.Contains(config.GetError(), `- providers.p.compat.chatTemplateKwargs.a.$var: Expected union value`) {
		t.Fatalf("error = %q", config.GetError())
	}
	// Fallback models: maxItems and required fields.
	fallback := func(entries string) string {
		return `{"providers":{"p":{"models":[{"id":"m","compat":{"allowedFallbackModels":[` + entries + `]}}]}}}`
	}
	entry := `{"provider":"a","model":"b","cost":{"input":1,"output":2,"cacheRead":3,"cacheWrite":4}}`
	config = LoadModelConfig(write(t, fallback(entry)))
	if config.GetError() != "" {
		t.Fatalf("error = %q", config.GetError())
	}
	fallbacks := config.GetProvider("p").Models[0].Compat.AllowedFallbackModels
	if len(fallbacks) != 1 || fallbacks[0].Provider != "a" || fallbacks[0].Model != "b" ||
		fallbacks[0].Cost.Input != 1 || fallbacks[0].Cost.Output != 2 ||
		fallbacks[0].Cost.CacheRead != 3 || fallbacks[0].Cost.CacheWrite != 4 {
		t.Fatalf("allowedFallbackModels = %+v", fallbacks)
	}
	config = LoadModelConfig(write(t, fallback(entry+","+entry+","+entry+","+entry)))
	if !strings.Contains(config.GetError(), "Expected array length less or equal to 3") {
		t.Fatalf("error = %q", config.GetError())
	}
	config = LoadModelConfig(write(t, fallback(`{"provider":"a"}`)))
	if !strings.Contains(config.GetError(), "allowedFallbackModels.0.model: Expected required property") ||
		!strings.Contains(config.GetError(), "allowedFallbackModels.0.cost: Expected required property") {
		t.Fatalf("error = %q", config.GetError())
	}
	// OpenRouter routing validation.
	config = LoadModelConfig(write(t, `{"providers":{"p":{"models":[{"id":"m","compat":{"openRouterRouting":{"data_collection":"deny","max_price":{"prompt":1,"completion":"1"},"preferred_min_throughput":{"p50":1},"sort":{"by":"price","partition":null},"only":["a"],"zdr":true}}}]}}}`))
	if config.GetError() != "" {
		t.Fatalf("error = %q", config.GetError())
	}
	routing := config.GetProvider("p").Models[0].Compat.OpenRouterRouting
	if routing == nil || routing.DataCollection == nil || *routing.DataCollection != "deny" ||
		routing.Zdr == nil || !*routing.Zdr || !slices.Equal(routing.Only, []string{"a"}) ||
		routing.MaxPrice == nil || routing.PreferredMinThroughput == nil || routing.Sort == nil {
		t.Fatalf("openRouterRouting = %+v", routing)
	}
	config = LoadModelConfig(write(t, `{"providers":{"p":{"models":[{"id":"m","compat":{"openRouterRouting":{"zdr":"yes"}}}]}}}`))
	if !strings.Contains(config.GetError(), "compat.openRouterRouting.zdr: Expected boolean") {
		t.Fatalf("error = %q", config.GetError())
	}
	config = LoadModelConfig(write(t, `{"providers":{"p":{"models":[{"id":"m","compat":{"vercelGatewayRouting":{"only":["a",1]}}}]}}}`))
	if !strings.Contains(config.GetError(), "compat.vercelGatewayRouting.only.1: Expected string") {
		t.Fatalf("error = %q", config.GetError())
	}

	// The port preserves deterministic lexical paths with local messages for
	// pi 4a080252 core/model-config.ts's schema errors, including nested records.
	// The promptCache tiers are open in the schema, so unknown tier names are
	// skipped (TestLoadModelConfigIgnoresUnknownPromptCacheKeys).
	path := write(t, `{"providers":{"z":false,"a":{"headers":{"z":1,"a":1},"compat":{"chatTemplateKwargs":{"z":{"$var":"bad"},"a":{"$var":"bad"}}},"models":[{"id":"m","promptCache":{"z":0,"a":0}}],"modelOverrides":{"z":1,"a":1}}}}`)
	want := "Invalid models.json schema:\n" +
		"  - providers.a.headers.a: Expected string\n" +
		"  - providers.a.headers.z: Expected string\n" +
		"  - providers.a.compat.chatTemplateKwargs.a.$var: Expected union value\n" +
		"  - providers.a.compat.chatTemplateKwargs.z.$var: Expected union value\n" +
		"  - providers.a.modelOverrides.a: Expected object\n" +
		"  - providers.a.modelOverrides.z: Expected object\n" +
		"  - providers.z: Expected object\n\nFile: " + path
	if got := LoadModelConfig(path).GetError(); got != want {
		t.Fatalf("ordered schema error = %q, want %q", got, want)
	}

	// Load errors (a directory instead of a file).
	config = LoadModelConfig(dir)
	if !strings.HasPrefix(config.GetError(), "Failed to load models.json: ") {
		t.Fatalf("error = %q", config.GetError())
	}
}

// pi v1.10.0 23b38e60d providers/compat-schema.ts ChatTemplateKwargValueSchema
// accepts thinking.budget alongside thinking.enabled and thinking.effort.
func TestModelConfigAcceptsThinkingBudgetChatTemplateVar(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	content := `{"providers":{"p":{"compat":{"chatTemplateKwargs":{"a":{"$var":"thinking.budget","omitWhenOff":true}}}}}}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	config := LoadModelConfig(path)
	if err := config.GetError(); err != "" {
		t.Fatalf("thinking.budget chatTemplateKwargs rejected: %s", err)
	}
	provider := config.GetProvider("p")
	if provider == nil || provider.Compat == nil {
		t.Fatalf("provider = %+v", provider)
	}
	variable := provider.Compat.ChatTemplateKwargs["a"].Variable
	if variable == nil || variable.Var != "thinking.budget" || variable.OmitWhenOff == nil || !*variable.OmitWhenOff {
		t.Fatalf("kwarg a = %+v", provider.Compat.ChatTemplateKwargs["a"])
	}
}

// pi v1.11.0 (ab4f5645a) providers/compat-schema.ts GoogleCompatProperties
// accepts thinkingConfig level|budget and requiresToolCallId.
func TestModelConfigValidatesGoogleCompatFlags(t *testing.T) {
	load := func(t *testing.T, providerCompat string) *ModelConfig {
		t.Helper()
		path := filepath.Join(t.TempDir(), "models.json")
		content := `{"providers":{"p":{"api":"google-generative-ai",` + providerCompat + `}}}`
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadModelConfig(path)
	}
	for _, invalid := range []struct{ compat, path string }{
		{`"compat":{"thinkingConfig":"tokens"}`, "- providers.p.compat.thinkingConfig: Expected union value"},
		{`"compat":{"thinkingConfig":true}`, "- providers.p.compat.thinkingConfig: Expected union value"},
		{`"compat":{"requiresToolCallId":"yes"}`, "- providers.p.compat.requiresToolCallId: Expected boolean"},
	} {
		if message := load(t, invalid.compat).GetError(); !strings.Contains(message, invalid.path) {
			t.Fatalf("%s: error = %q, want %q", invalid.compat, message, invalid.path)
		}
	}
	for _, format := range []string{"level", "budget"} {
		config := load(t, `"compat":{"thinkingConfig":"`+format+`","requiresToolCallId":true}`)
		if message := config.GetError(); message != "" {
			t.Fatalf("%s: unexpected error %q", format, message)
		}
		compat := config.GetProvider("p").Compat
		if compat.ThinkingConfig == nil || *compat.ThinkingConfig != format ||
			compat.RequiresToolCallID == nil || !*compat.RequiresToolCallID {
			t.Fatalf("compat = %+v", compat)
		}
	}
}

// pi v1.10.0 23b38e60d core/model-config.ts ModelsConfigSchema declares
// $schema as an optional string; a wrong type is a schema error.
func TestModelConfigValidatesTopLevelSchemaProperty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	if err := os.WriteFile(path, []byte(`{"$schema":123,"providers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LoadModelConfig(path).GetError(); !strings.Contains(got, "- $schema: Expected string") {
		t.Fatalf("error = %q", got)
	}
}

func TestModelConfigPathOrderAndComments(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	// Comments, trailing commas, and a BOM are all stripped before parsing.
	content := "\uFEFF{\n  // comment\n  \"providers\": {\n    \"z\": {},\n    \"a\": {},\n    \"m\": {},\n  },\n}\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	config := LoadModelConfig(path)
	if err := config.GetError(); err != "" {
		t.Fatalf("error = %s", err)
	}
	if ids, want := config.GetProviderIDs(), []string{"z", "a", "m"}; !slices.Equal(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	if provider := config.GetProvider("a"); provider == nil {
		t.Fatal("provider a missing")
	}
}

// pi v1.5.2 b4afdddf packages/ai/src/providers/compat-schema.ts defines
// `thinkingTokenBudgetField` as a union of "thinking_token_budget",
// "thinking_budget" and "thinking_budget_tokens". Every compat field the port
// decodes must also be validated, or a value the reference refuses loads here.
func TestLoadModelConfigValidatesThinkingTokenBudgetField(t *testing.T) {
	load := func(t *testing.T, compat string) *ModelConfig {
		t.Helper()
		path := filepath.Join(t.TempDir(), "models.json")
		content := `{"providers": {"custom": {"api": "openai-completions", "models": [{"id": "m", "compat": ` + compat + `}]}}}`
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadModelConfig(path)
	}
	for _, invalid := range []string{`{"thinkingTokenBudgetField": 42}`, `{"thinkingTokenBudgetField": "thinking_budget_tokens_v2"}`} {
		if message := load(t, invalid).GetError(); !strings.Contains(message, "providers.custom.models.0.compat.thinkingTokenBudgetField") {
			t.Fatalf("%s: error = %q, want a thinkingTokenBudgetField path", invalid, message)
		}
	}
	for _, valid := range []struct{ compat, want string }{
		{`{"thinkingTokenBudgetField": "thinking_token_budget"}`, "thinking_token_budget"},
		{`{"thinkingTokenBudgetField": "thinking_budget"}`, "thinking_budget"},
		{`{"thinkingTokenBudgetField": "thinking_budget_tokens"}`, "thinking_budget_tokens"},
	} {
		config := load(t, valid.compat)
		if message := config.GetError(); message != "" {
			t.Fatalf("%s: unexpected error %q", valid.compat, message)
		}
		field := config.GetProvider("custom").Models[0].Compat.ThinkingTokenBudgetField
		if field == nil || *field != valid.want {
			t.Fatalf("%s: thinkingTokenBudgetField = %v, want %q", valid.compat, field, valid.want)
		}
	}
}

// pi v1.4.0 core/model-config.ts validates models.json with the typebox
// schema: contextWindow and maxTokens are numbers above zero (Type.Number
// exclusiveMinimum 0), every inputLimits counter is an integer of at least one,
// and jpegQuality is an integer from 1 to 100. Upstream rejects the whole file
// ("Invalid models.json schema") for values outside those bounds.
func TestLoadModelConfigEnforcesNumericRange(t *testing.T) {
	cases := []struct {
		name     string
		model    string
		wantErr  bool
		wantPath string
	}{
		{"contextWindow zero", `"contextWindow": 0`, true, "contextWindow"},
		{"contextWindow negative", `"contextWindow": -5`, true, "contextWindow"},
		{"contextWindow fractional control", `"contextWindow": 1.5`, false, ""},
		{"maxTokens zero", `"maxTokens": 0`, true, "maxTokens"},
		{"maxRequestBytes zero", `"inputLimits": {"maxRequestBytes": 0}`, true, "maxRequestBytes"},
		{"maxPerMessage negative", `"inputLimits": {"images": {"maxPerMessage": -1}}`, true, "maxPerMessage"},
		{"maxPerRequest fractional", `"inputLimits": {"images": {"maxPerRequest": 1.5}}`, true, "maxPerRequest"},
		{"resize maxWidth zero", `"inputLimits": {"images": {"resize": {"maxWidth": 0}}}`, true, "maxWidth"},
		{"resize maxBytes fractional", `"inputLimits": {"images": {"resize": {"maxBytes": 1.5}}}`, true, "maxBytes"},
		{"jpegQuality zero", `"inputLimits": {"images": {"resize": {"jpegQuality": 0}}}`, true, "jpegQuality"},
		{"jpegQuality above 100", `"inputLimits": {"images": {"resize": {"jpegQuality": 500}}}`, true, "jpegQuality"},
		{"jpegQuality 80 control", `"inputLimits": {"images": {"resize": {"jpegQuality": 80}}}`, false, ""},
		// JSON.parse turns a number outside float64 range into Infinity: an
		// unknown member is tolerated while a known numeric field fails the
		// schema's finite-number check at its own path.
		{"unknown future member 1e400", `"future": 1e400`, false, ""},
		{"contextWindow overflow", `"contextWindow": 1e400`, true, "contextWindow"},
		{
			"limits at their bounds control",
			`"inputLimits": {"maxRequestBytes": 1, "images": {"maxPerMessage": 1, "maxPerRequest": 1, ` +
				`"resize": {"maxWidth": 1, "maxHeight": 1, "maxBytes": 1, "jpegQuality": 100}}}`,
			false, "",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "models.json")
			content := `{"providers": {"custom": {"models": [{"id": "m", ` + test.model + `}]}}}`
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			message := LoadModelConfig(path).GetError()
			if test.wantErr {
				if message == "" {
					t.Fatalf("config loaded without an error for %s", test.model)
				}
				if !strings.Contains(message, test.wantPath) {
					t.Fatalf("error = %q, want it to name %s", message, test.wantPath)
				}
				return
			}
			if message != "" {
				t.Fatalf("control rejected: %s", message)
			}
		})
	}
}

// pi v1.5.2 (b4afdddf) reads samplingParams as a free-form Record and serializes it
// with JSON.stringify, whose enumeration puts array-index keys first in numeric order
// before the file's own key order (`Object.keys(JSON.parse('{"a":1,"2":2,"1":0}'))` is
// ["1","2","a"]). SamplingParamsOrder is pier-only but feeds the request body's key
// order, so it must use the same enumeration; it returned file order, which put a
// numeric-looking parameter last instead of first.
func TestModelConfigKeyOrderMatchesJavaScriptEnumeration(t *testing.T) {
	raw := `{"temperature":0.5,"top_p":0.9,"z":1,"a":2,"2":1,"1":0}`
	got := modelConfigObjectKeys([]byte(raw))
	want := []string{"1", "2", "temperature", "top_p", "z", "a"}
	if !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
}

// D746: compat-schema.ts spreads seven property blocks into the union. Three of
// its fields were missing from ModelsJSONCompat and from the compatFields
// validation table, so models.json could not set them at all:
//
//   - supportsReasoningReplay (BedrockCompatProperties, compat-schema.ts:543),
//     read at request time by bedrock-converse-stream.ts:1092 and by
//     ai/bedrock_converse.go:407;
//   - imageInput and sendImageOptInHeader (SystemOneCompatProperties,
//     compat-schema.ts:585,591), read by system-one-shared.ts:218.
//
// The typed decode dropped them silently: re-marshalling a compat that set them
// produced `{}`.
func TestModelConfigKeepsEveryCompatField(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	document := `{"providers":{"bedrock-provider":{
		"baseUrl":"https://bedrock.example.com",
		"models":[{"id":"kimi","api":"bedrock-converse-stream","compat":{"supportsStrictMode":true,"supportsReasoningReplay":false}}]
	},"one-provider":{
		"baseUrl":"https://one.example.com",
		"models":[{"id":"clf","api":"typesafe-system-one","compat":{"imageInput":"assets","sendImageOptInHeader":true}}]
	}}}`
	if err := os.WriteFile(path, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	config := LoadModelConfig(path)
	if message := config.GetError(); message != "" {
		t.Fatalf("load failed: %s", message)
	}

	bedrockCompat := config.GetProvider("bedrock-provider").Models[0].Compat
	if bedrockCompat.SupportsReasoningReplay == nil || *bedrockCompat.SupportsReasoningReplay {
		t.Fatalf("supportsReasoningReplay = %v, want an explicit false", bedrockCompat.SupportsReasoningReplay)
	}
	oneCompat := config.GetProvider("one-provider").Models[0].Compat
	if oneCompat.ImageInput == nil || *oneCompat.ImageInput != "assets" {
		t.Fatalf("imageInput = %v, want assets", oneCompat.ImageInput)
	}
	if oneCompat.SendImageOptInHeader == nil || !*oneCompat.SendImageOptInHeader {
		t.Fatalf("sendImageOptInHeader = %v, want true", oneCompat.SendImageOptInHeader)
	}

	// The fields must survive the round trip into the request-facing compat.
	bedrockModel := compatFromConfig(bedrockCompat, ai.APIBedrockConverse)
	if bedrockModel == nil || bedrockModel.Bedrock == nil || bedrockModel.Bedrock.SupportsReasoningReplay == nil {
		t.Fatalf("bedrock compat lost supportsReasoningReplay: %+v", bedrockModel)
	}
	oneModel := compatFromConfig(oneCompat, ai.APITypeSafeSystemOne)
	if oneModel == nil || oneModel.SystemOne == nil || oneModel.SystemOne.ImageInput == nil {
		t.Fatalf("system-one compat lost imageInput: %+v", oneModel)
	}
	// An invalid imageInput literal is rejected, like the other closed unions.
	document = `{"providers":{"p":{"baseUrl":"https://p.example.com","models":[{"id":"m","api":"typesafe-system-one","compat":{"imageInput":"nope"}}]}}}`
	if err := os.WriteFile(path, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	if message := LoadModelConfig(path).GetError(); !strings.Contains(message, "imageInput") {
		t.Fatalf("an unknown imageInput literal was accepted: %q", message)
	}
}

// TestLoadModelConfigStripsTheFileOnce counts the strip passes: the pin strips
// once and reads providers from the parsed object (core/model-config.ts:185),
// while this port keeps the file's provider order by scanning the text. Doing
// that scan on a fresh strip each time ran both regexes three times over the
// whole file — 320 ms per load of a 470 KB models.json against the reference's
// 22 ms, and 3.51 ms against 2.31 ms on a realistic 6 KB file (D808).
func TestLoadModelConfigStripsTheFileOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	content := `{"providers":{"b":{"api":"openai-completions","models":[{"id":"m"}]},` +
		`"a":{"api":"openai-completions","models":[{"id":"n"}]}}}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	before := stripJSONCommentsCalls.Load()
	config := LoadModelConfig(path)
	strips := stripJSONCommentsCalls.Load() - before
	if err := config.GetError(); err != "" {
		t.Fatalf("error = %s", err)
	}
	// File order is still preserved, which is what the extra scans exist for.
	if ids, want := config.GetProviderIDs(), []string{"b", "a"}; !slices.Equal(ids, want) {
		t.Fatalf("ids = %v, want the file order %v", ids, want)
	}
	if strips != 1 {
		t.Fatalf("LoadModelConfig stripped the file %d times, want 1 (D808)", strips)
	}
}

// pi v1.10.0 23b38e60d providers/model-schema.ts declares inputLimits, images
// and resize as optional objects. TypeBox rejects an explicit null member, so
// `"inputLimits": null`, `"images": null` and `"resize": null` are schema
// errors; the Go validator treated null as absent and loaded the file.
func TestLoadModelConfigRejectsNullInputLimits(t *testing.T) {
	cases := []struct {
		name  string
		model string
		path  string
	}{
		{"inputLimits null", `"inputLimits": null`, "inputLimits"},
		{"images null", `"inputLimits": {"images": null}`, "inputLimits.images"},
		{"resize null", `"inputLimits": {"images": {"resize": null}}`, "inputLimits.images.resize"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "models.json")
			content := `{"providers": {"p": {"models": [{"id": "m", ` + testCase.model + `}]}}}`
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			message := LoadModelConfig(path).GetError()
			if !strings.Contains(message, "providers.p.models.0."+testCase.path+": Expected object") {
				t.Fatalf("error = %q, want object error at %s", message, testCase.path)
			}
		})
	}
}

// pi v1.10.0 23b38e60d providers/model-schema.ts validates inputLimits
// counters with int(), which accepts any integral JSON number, so an oversized
// value such as 1e308 is a valid models.json value. The Go typed decode into
// int64 failed and LoadModelConfig silently dropped the provider while keeping
// its id in GetProviderIDs. Saturate the limit fields at the int64 bounds like
// the other models.json numbers (D512/D837) instead.
func TestLoadModelConfigSaturatesLargeInputLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	content := `{"providers":{"p":{
		"models":[{"id":"m","inputLimits":{"maxRequestBytes":1e308,"images":{"maxPerMessage":1e308,"maxPerRequest":1e308,"resize":{"maxWidth":1e308,"maxHeight":1e308,"maxBytes":1e308,"jpegQuality":100}}}}],
		"modelOverrides":{"m":{"inputLimits":{"images":{"resize":{"maxHeight":1e308}}}}}
	}}}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	config := LoadModelConfig(path)
	if message := config.GetError(); message != "" {
		t.Fatalf("error = %s", message)
	}
	provider := config.GetProvider("p")
	if provider == nil {
		t.Fatal("provider p was dropped while its id remained in GetProviderIDs")
	}
	maxInt := int64(^uint64(0) >> 1)
	limits := provider.Models[0].InputLimits
	if limits == nil || limits.MaxRequestBytes != maxInt || limits.Images == nil ||
		limits.Images.MaxPerMessage != maxInt || limits.Images.MaxPerRequest != maxInt ||
		limits.Images.Resize == nil || limits.Images.Resize.MaxWidth != maxInt ||
		limits.Images.Resize.MaxHeight != maxInt || limits.Images.Resize.MaxBytes != maxInt ||
		limits.Images.Resize.JPEGQuality != 100 {
		t.Fatalf("inputLimits = %+v", limits)
	}
	override := provider.ModelOverrides["m"].InputLimits
	if override == nil || override.Images == nil || override.Images.Resize == nil || override.Images.Resize.MaxHeight != maxInt {
		t.Fatalf("override inputLimits = %+v", override)
	}
}

// pi v1.10.0 23b38e60d providers/model-schema.ts builds thinkingLevelMap,
// promptCache and samplingParamsByThinkingLevel with openObject, so unknown
// properties with any value pass validation; ModelConfig keeps the provider
// after structuredClone. The Go typed decode failed on unknown non-number /
// non-string map entries and LoadModelConfig silently dropped the provider while
// keeping its id in GetProviderIDs.
func TestLoadModelConfigKeepsProviderWithOpenMapValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	content := `{"providers":{"p":{
		"models":[{
			"id":"m",
			"promptCache":{"short":60,"other":30,"bogus":"x","obj":{}},
			"thinkingLevelMap":{"high":"x","bogus":1,"obj":{}},
			"samplingParamsByThinkingLevel":{"high":{"a":1},"bogus":"x","other":5}
		}],
		"modelOverrides":{"m":{
			"promptCache":{"long":3600,"bogus":"x"},
			"thinkingLevelMap":{"low":"y","bogus":1},
			"samplingParamsByThinkingLevel":{"low":{"b":2},"bogus":"x"}
		}}
	}}}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	config := LoadModelConfig(path)
	if message := config.GetError(); message != "" {
		t.Fatalf("error = %s", message)
	}
	provider := config.GetProvider("p")
	if provider == nil {
		t.Fatal("provider p was dropped while its id remained in GetProviderIDs")
	}
	model := provider.Models[0]
	if model.PromptCache["short"] != 60 || model.PromptCache["other"] != 30 {
		t.Fatalf("model promptCache = %v", model.PromptCache)
	}
	if level := model.ThinkingLevelMap[ai.ThinkHigh]; level == nil || *level != "x" {
		t.Fatalf("model thinkingLevelMap = %v", model.ThinkingLevelMap)
	}
	if model.SamplingParamsByThinkingLevel["high"]["a"] != float64(1) {
		t.Fatalf("model samplingParamsByThinkingLevel = %v", model.SamplingParamsByThinkingLevel)
	}
	override := provider.ModelOverrides["m"]
	if override.PromptCache["long"] != 3600 {
		t.Fatalf("override promptCache = %v", override.PromptCache)
	}
	if level := override.ThinkingLevelMap[ai.ThinkLow]; level == nil || *level != "y" {
		t.Fatalf("override thinkingLevelMap = %v", override.ThinkingLevelMap)
	}
	if override.SamplingParamsByThinkingLevel["low"]["b"] != float64(2) {
		t.Fatalf("override samplingParamsByThinkingLevel = %v", override.SamplingParamsByThinkingLevel)
	}
}

// pi v1.10.0 23b38e60d core/model-config.ts builds the provider map from the
// parsed JSON object (`Object.entries(parsed.providers)`), where JSON.parse
// keeps the first position of a duplicated key and the last value, and
// integer-like keys still enumerate first. The raw key scan returned the
// duplicate twice, tripped the length fallback and sorted lexicographically
// ("10" before "2").
func TestModelConfigProviderIDOrderDeduplicatesRepeatedKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	content := `{"providers":{"b":{},"10":{"name":"one"},"10":{"name":"two"},"2":{}}}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	config := LoadModelConfig(path)
	if message := config.GetError(); message != "" {
		t.Fatalf("error = %s", message)
	}
	if got, want := config.GetProviderIDs(), []string{"2", "10", "b"}; !slices.Equal(got, want) {
		t.Fatalf("GetProviderIDs = %v, want %v", got, want)
	}
	if provider := config.GetProvider("10"); provider == nil || provider.Name != "two" {
		t.Fatalf("provider 10 = %+v, want name two", provider)
	}
}

// pi v1.11.0 dbbee5c8d core/model-config.ts models.schema.json: models entries
// are validated against the schema selected by their type, the override maps
// include the type-specific fields, and errors name the selected schema only.
func TestModelConfigValidatesTypedModelSchemas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	content := `{"providers":{"local":{
		"models":[
			{"type":"classifier","id":"jev","api":"typesafe-system-one"},
			{"type":"video","id":"clip"},
			{"type":null,"id":"nothing"},
			{"type":"image","id":"flux","api":"openrouter-images","output":["text"]}
		],
		"classifierModelOverrides":{"jev-latest":{"contextWindow":0}},
		"imageModelOverrides":{"flux":{"output":[]}}
	}}}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	errorText := LoadModelConfig(path).GetError()
	for _, want := range []string{
		"providers.local.models.0.contextWindow",
		`providers.local.models.1.type: must be "chat", "image" or "classifier"`,
		`providers.local.models.2.type: must be "chat", "image" or "classifier"`,
		"providers.local.models.3.output: Expected array to contain at least one matching value",
		"providers.local.classifierModelOverrides.jev-latest.contextWindow",
		"providers.local.imageModelOverrides.flux.output",
	} {
		if !strings.Contains(errorText, want) {
			t.Fatalf("error = %q, want %q", errorText, want)
		}
	}
	if strings.Contains(errorText, "anyOf") || strings.Contains(errorText, "constant") {
		t.Fatalf("error mentions another type schema: %q", errorText)
	}

	// The type schemas accept the fields of each type.
	valid := writeModelConfig(t, `{"providers":{"local":{
		"models":[
			{"id":"chat","reasoning":true,"contextWindow":1000,"maxTokens":100},
			{"type":"chat","id":"chat2"},
			{"type":"image","id":"flux","api":"openrouter-images","output":["text","image"]},
			{"type":"classifier","id":"jev","api":"typesafe-system-one","contextWindow":1000,"compat":{"imageInput":"images"}}
		],
		"imageModelOverrides":{"flux":{"output":["image"],"name":"Flux"}},
		"classifierModelOverrides":{"jev":{"contextWindow":2000,"compat":{"sendImageOptInHeader":false}}}
	}}}`)
	if err := LoadModelConfig(valid).GetError(); err != "" {
		t.Fatalf("valid config error = %s", err)
	}
}

func writeModelConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "models.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
