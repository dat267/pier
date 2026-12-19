package providers

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
)

// Tests for the thin provider factories (packages/ai/src/providers/*.ts).

func TestBuiltinProvidersCoverCatalogInOrder(t *testing.T) {
	providers := BuiltinProviders()
	unported := map[string]bool{}
	for _, id := range UnportedBuiltinProviderIDs {
		unported[id] = true
	}

	byID := map[string]*ai.Provider{}
	var order []string
	for _, provider := range providers {
		if byID[provider.ID] != nil {
			t.Fatalf("duplicate provider %s", provider.ID)
		}
		byID[provider.ID] = provider
		order = append(order, provider.ID)
	}
	if len(order) != len(BuiltinProviderIDs)-len(UnportedBuiltinProviderIDs) {
		t.Fatalf("provider count = %d, want %d", len(order), len(BuiltinProviderIDs)-len(UnportedBuiltinProviderIDs))
	}
	// The construction order follows the upstream list.
	expectedIndex := 0
	for _, id := range BuiltinProviderIDs {
		if unported[id] {
			continue
		}
		if order[expectedIndex] != id {
			t.Fatalf("provider %d = %s, want %s", expectedIndex, order[expectedIndex], id)
		}
		expectedIndex++
	}

	// Every catalog provider except the unported adapters and the one that
	// needs the app's own Google OAuth client is constructed.
	// pi v1.10.0 e456b5e5d providers/all.ts: google-ai-ultra is exported but
	// not in builtinProviders(), because Google approves each app's client.
	clientOnly := map[string]bool{"google-ai-ultra": true}
	for _, id := range ai.GetBuiltinProviders() {
		if clientOnly[id] {
			continue
		}
		if unported[id] {
			if byID[id] != nil {
				t.Fatalf("%s must be skipped until its adapter lands", id)
			}
			continue
		}
		if byID[id] == nil {
			t.Fatalf("catalog provider %s has no built-in factory", id)
		}
	}
}

// pi v1.4.0 at 4a080252 providers/all.ts includes typesafeProvider, whose
// classifier model and transport are defined by typesafe.ts and
// typesafe-system-one.ts.
func TestTypeSafeSystemOneBuiltInProvider(t *testing.T) {
	var provider *ai.Provider
	for _, candidate := range BuiltinProviders() {
		if candidate.ID == "typesafe" {
			provider = candidate
			break
		}
	}
	if provider == nil {
		t.Fatal("typesafe provider is missing from the built-in registry")
	}
	models := provider.GetClassifierModels()
	if len(models) != 1 || models[0].ID != "jev-latest" || models[0].API != "typesafe-system-one" {
		t.Fatalf("classifier models = %+v, want TypeSafe Jev System One model", models)
	}
	if provider.GetClassifierImplementations()["typesafe-system-one"] == nil {
		t.Fatal("typesafe-system-one classifier implementation is missing")
	}

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/systemone" {
			t.Errorf("path = %q, want /v1/systemone", request.URL.Path)
		}
		if request.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("authorization = %q", request.Header.Get("Authorization"))
		}
		var payload struct {
			Model     string                    `json:"model"`
			Questions map[string]map[string]any `json:"questions"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
		} else if payload.Model != models[0].ID || payload.Questions["approved"]["type"] != "noul" || payload.Questions["category"]["type"] != "choice" || payload.Questions["satisfaction"]["type"] != "score" {
			t.Errorf("payload = %+v", payload)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"answers":{"category":{"type":"choice","choice":"success","probabilities":{"success":0.9,"failure":0.1},"confidence":0.8},"satisfaction":{"type":"score","score":2,"confidence":0.7},"approved":{"type":"noul","noul":0.95}},"usage":{"input_tokens":10,"output_tokens":2}}`))
	}))
	defer server.Close()
	model := *models[0]
	model.BaseURL = server.URL + "/v1/"
	result := provider.Classify(&model, ai.ClassifierContext{
		State: []byte(`{"text":"hello"}`),
		Questions: []ai.ClassifierQuestion{
			{Name: "category", Type: "choice", Instructions: "Classify", Choices: []ai.ClassifierChoice{{Value: "success", Description: "Successful"}, {Value: "failure", Description: "Failed"}}},
			{Name: "satisfaction", Type: "score", Instructions: "Score", Levels: []string{"low", "neutral", "high"}},
			{Name: "approved", Type: "bool", Instructions: "Approve?", BoolCriteria: ai.ClassifierBoolCriteria{True: "yes", False: "no"}},
		},
	}, &ai.ClassifierOptions{APIKey: "secret"})
	if result.StopReason != ai.ClassifierStopStop || result.Answers["approved"].Probability == nil || *result.Answers["approved"].Probability != 0.95 {
		t.Fatalf("classification = %+v", result)
	}
	if result.Answers["category"].Choice != "success" || result.Answers["category"].Probabilities["failure"] != 0.1 || result.Answers["category"].Confidence == nil || *result.Answers["category"].Confidence != 0.8 {
		t.Fatalf("choice answer = %+v", result.Answers["category"])
	}
	if result.Answers["satisfaction"].Score == nil || *result.Answers["satisfaction"].Score != 2 || result.Answers["satisfaction"].Confidence == nil || *result.Answers["satisfaction"].Confidence != 0.7 {
		t.Fatalf("score answer = %+v", result.Answers["satisfaction"])
	}
	if result.Usage == nil || result.Usage.Input != 10 || result.Usage.Output != 2 {
		t.Fatalf("usage = %+v", result.Usage)
	}
}

// Reference: pi v1.4.0 (4a080252) packages/ai/src/providers/all.ts and
// providers/{opencode,openrouter,typesafe,vercel-ai-gateway}.ts register these
// providers and their TypeSafe System One classifiers.
func TestSystemOneClassifierProvidersAreRegistered(t *testing.T) {
	byID := map[string]*ai.Provider{}
	for _, provider := range BuiltinProviders() {
		byID[provider.ID] = provider
	}
	for _, id := range []string{"opencode", "openrouter", "typesafe", "vercel-ai-gateway"} {
		provider := byID[id]
		if provider == nil {
			t.Fatalf("%s provider is missing", id)
		}
		if len(provider.GetClassifierModels()) == 0 {
			t.Errorf("%s has no built-in classifier models", id)
		}
		if provider.GetClassifierImplementations()[ai.APITypeSafeSystemOne] == nil {
			t.Errorf("%s has no TypeSafe System One implementation", id)
		}
	}
}

func TestBuiltinProviderSpecs(t *testing.T) {
	byID := map[string]*ai.Provider{}
	for _, provider := range BuiltinProviders() {
		byID[provider.ID] = provider
	}

	expected := map[string]struct{ name, baseURL string }{
		"anthropic":         {"Anthropic", "https://api.anthropic.com"},
		"google":            {"Google", "https://generativelanguage.googleapis.com/v1beta"},
		"openai":            {"OpenAI", "https://api.openai.com/v1"},
		"mistral":           {"Mistral", "https://api.mistral.ai"},
		"deepseek":          {"DeepSeek", "https://api.deepseek.com"},
		"groq":              {"Groq", "https://api.groq.com/openai/v1"},
		"cerebras":          {"Cerebras", "https://api.cerebras.ai/v1"},
		"xai":               {"xAI", "https://api.x.ai/v1"},
		"together":          {"Together", "https://api.together.ai/v1"},
		"baseten":           {"Baseten", "https://inference.baseten.co/v1"},
		"nvidia":            {"NVIDIA", "https://integrate.api.nvidia.com/v1"},
		"moonshotai":        {"Moonshot AI", "https://api.moonshot.ai/v1"},
		"moonshotai-cn":     {"Moonshot AI CN", "https://api.moonshot.cn/v1"},
		"minimax":           {"MiniMax", "https://api.minimax.io/anthropic"},
		"minimax-cn":        {"MiniMax CN", "https://api.minimaxi.com/anthropic"},
		"zai":               {"Z.AI", "https://api.z.ai/api/coding/paas/v4"},
		"zai-coding-cn":     {"Z.AI Coding CN", "https://open.bigmodel.cn/api/coding/paas/v4"},
		"openrouter":        {"OpenRouter", "https://openrouter.ai/api/v1"},
		"vercel-ai-gateway": {"Vercel AI Gateway", "https://ai-gateway.vercel.sh"},
		"kimi-coding":       {"Kimi For Coding", "https://api.kimi.com/coding/v1"},
		"fireworks":         {"Fireworks", "https://api.fireworks.ai/inference"},
		"huggingface":       {"Hugging Face", "https://router.huggingface.co/v1"},
		"github-copilot":    {"GitHub Copilot", "https://api.individual.githubcopilot.com"},
		// D755: qwen-token-plan.ts:8-12 spells the display and auth names with
		// "Team"; the port dropped it, so the model selector and the auth prompt
		// named a different product than the reference.
		"qwen-token-plan":               {"Qwen Token Plan Team", "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1"},
		"qwen-token-plan-cn":            {"Qwen Token Plan Team CN", "https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1"},
		"qwen-token-plan-individual":    {"Qwen Token Plan Individual", "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1"},
		"qwen-token-plan-individual-cn": {"Qwen Token Plan Individual CN", "https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1"},
	}
	for id, want := range expected {
		provider := byID[id]
		if provider == nil {
			t.Fatalf("%s missing", id)
		}
		if provider.Name != want.name {
			t.Errorf("%s name = %q, want %q", id, provider.Name, want.name)
		}
		if provider.BaseURL != want.baseURL {
			t.Errorf("%s baseUrl = %q, want %q", id, provider.BaseURL, want.baseURL)
		}
		if len(provider.GetModels()) == 0 {
			t.Errorf("%s has no catalog models", id)
		}
	}
	// Azure and Vertex resolve their base URL per request, and OpenCode's models
	// carry their own base URLs (upstream declares no baseUrl for them).
	for _, id := range []string{"azure", "google-vertex", "opencode", "opencode-go"} {
		if provider := byID[id]; provider == nil || provider.BaseURL != "" {
			t.Fatalf("%s baseUrl = %q, want empty", id, provider.BaseURL)
		}
	}
}

func TestThinSpecsMatchCatalogAPIs(t *testing.T) {
	// Every catalog model's api must be enabled by its spec, otherwise the
	// provider would dispatch to a missing implementation.
	for _, spec := range append(ThinProviderSpecs, EnvAPIKeyProviderSpec{
		ID: "google-vertex", Vertex: true,
	}, EnvAPIKeyProviderSpec{
		ID: "azure", Azure: true, Completions: true,
	}) {
		enabled := map[string]bool{}
		if spec.Anthropic {
			enabled[ai.APIAnthropicMessages] = true
		}
		if spec.Completions {
			enabled[ai.APIOpenAICompletions] = true
		}
		if spec.Responses {
			enabled[ai.APIOpenAIResponses] = true
		}
		if spec.Google {
			enabled[ai.APIGoogleGenerativeAI] = true
		}
		if spec.Mistral {
			enabled[ai.APIMistralConversations] = true
		}
		if spec.Vertex {
			enabled[ai.APIGoogleVertex] = true
		}
		if spec.Azure {
			enabled[ai.APIAzureOpenAIResponses] = true
		}
		for _, model := range ai.GetBuiltinModels(spec.ID) {
			if !enabled[model.API] {
				t.Errorf("%s: model %s uses api %s, which the spec does not enable", spec.ID, model.ID, model.API)
			}
		}
	}
}

func TestProviderDispatchPerAPI(t *testing.T) {
	// A mixed-API provider dispatches per model api; an api without an
	// implementation reports upstream's message.
	provider := EnvAPIKeyProvider(thinByID("opencode"))
	if provider == nil {
		t.Fatal("opencode provider missing")
	}
	models := provider.GetModels()
	if len(models) == 0 {
		t.Fatal("no opencode models")
	}
	seen := map[string]bool{}
	for _, model := range models {
		seen[model.API] = true
	}
	if len(seen) < 2 {
		t.Fatalf("expected a mixed-API provider, got %v", seen)
	}
	// A model whose api has no implementation is reported as such.
	unsupported := &ai.Model{ID: "ghost", API: "bedrock-converse-stream", Provider: "opencode"}
	stream := provider.StreamSimple(unsupported, ai.TranscriptContext{}, &ai.SimpleStreamOptions{})
	result, err := stream.Result(context.Background())
	if err != nil {
		t.Fatalf("the stream must resolve with an error message, not fail: %v", err)
	}
	if result.ErrorMessage == nil || !strings.Contains(*result.ErrorMessage, "no API implementation") {
		t.Fatalf("result = %+v", result)
	}
}

func TestOpenCodeSessionHeaderWrapping(t *testing.T) {
	var captured *ai.StreamOptions
	recorder := &recordingStreams{onStream: func(options *ai.StreamOptions) { captured = options }}
	wrapped := WithOpenCodeSessionHeader(recorder)

	// A session id adds the routing header.
	wrapped.Stream(&ai.Model{}, ai.TranscriptContext{}, &ai.StreamOptions{SessionID: "session-1"})
	if captured == nil || captured.Headers == nil || captured.Headers[OpenCodeSessionHeader] == nil ||
		*captured.Headers[OpenCodeSessionHeader] != "session-1" {
		t.Fatalf("headers = %#v", captured)
	}
	// An explicit header (any case) is preserved and no duplicate is added.
	custom := "custom"
	wrapped.Stream(&ai.Model{}, ai.TranscriptContext{}, &ai.StreamOptions{
		SessionID: "session-1",
		Headers:   ai.ProviderHeaders{"X-OpenCode-Session": &custom},
	})
	if len(captured.Headers) != 1 || captured.Headers["X-OpenCode-Session"] == nil ||
		*captured.Headers["X-OpenCode-Session"] != "custom" {
		t.Fatalf("headers = %#v", captured.Headers)
	}
	// Without a session id nothing is added.
	wrapped.Stream(&ai.Model{}, ai.TranscriptContext{}, &ai.StreamOptions{})
	if captured.Headers != nil {
		t.Fatalf("headers = %#v", captured.Headers)
	}
	// The simple path forwards too.
	wrapped.StreamSimple(&ai.Model{}, ai.TranscriptContext{}, &ai.SimpleStreamOptions{
		SessionID: "session-2",
	})
	if captured == nil || captured.Headers == nil || *captured.Headers[OpenCodeSessionHeader] != "session-2" {
		t.Fatalf("headers = %#v", captured)
	}
}

type recordingStreams struct {
	onStream func(options *ai.StreamOptions)
}

func (r *recordingStreams) Stream(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
	if r.onStream != nil {
		r.onStream(options)
	}
	return ai.NewAssistantMessageEventStream()
}

func (r *recordingStreams) StreamSimple(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	if r.onStream != nil && options != nil {
		r.onStream(&options.StreamOptions)
	}
	return ai.NewAssistantMessageEventStream()
}

func TestGitHubCopilotModelFiltering(t *testing.T) {
	provider := GitHubCopilotProvider()
	models := provider.GetModels()
	if len(models) == 0 {
		t.Fatal("no copilot models")
	}
	// Without a credential every catalog model is offered.
	all := ai.ApplyProviderModelFilter(provider, models, nil)
	if len(all) != len(models) {
		t.Fatalf("filtered = %d, want %d", len(all), len(models))
	}
	// A non-OAuth credential is not filtered either.
	if got := ai.ApplyProviderModelFilter(provider, models, &ai.Credential{Type: ai.CredentialAPIKey}); len(got) != len(models) {
		t.Fatalf("api-key filtered = %d", len(got))
	}
	// An OAuth credential restricts models to the account's available ids.
	rawIDs, _ := json.Marshal([]string{models[0].ID})
	credential := &ai.Credential{Type: ai.CredentialOAuth, OAuth: &ai.OAuthCredential{
		Extra: map[string]json.RawMessage{"availableModelIds": rawIDs},
	}}
	filtered := ai.ApplyProviderModelFilter(provider, models, credential)
	if len(filtered) != 1 || filtered[0].ID != models[0].ID {
		t.Fatalf("filtered = %+v", filtered)
	}
	// A malformed list falls back to every model.
	bad := &ai.Credential{Type: ai.CredentialOAuth, OAuth: &ai.OAuthCredential{
		Extra: map[string]json.RawMessage{"availableModelIds": json.RawMessage(`"nope"`)},
	}}
	if got := ai.ApplyProviderModelFilter(provider, models, bad); len(got) != len(models) {
		t.Fatalf("malformed filtered = %d", len(got))
	}
	// A JSON null is not an array either. Upstream accountModelIds checks
	// Array.isArray(credential[key]) before reading the list (pi v1.10.0
	// 23b38e60d providers/github-copilot.ts); decoding null into a nil Go slice
	// used to produce an empty set and hide every model.
	nullList := &ai.Credential{Type: ai.CredentialOAuth, OAuth: &ai.OAuthCredential{
		Extra: map[string]json.RawMessage{"availableModelIds": json.RawMessage(`null`)},
	}}
	if got := ai.ApplyProviderModelFilter(provider, models, nullList); len(got) != len(models) {
		t.Fatalf("null list filtered = %d, want %d", len(got), len(models))
	}
}

func TestBuiltinModelsRegistration(t *testing.T) {
	models := BuiltinModels(ai.CreateModels(nil))
	registered := map[string]bool{}
	for _, provider := range models.GetProviders() {
		registered[provider.ID] = true
	}
	for _, provider := range BuiltinProviders() {
		if !registered[provider.ID] {
			t.Fatalf("%s was not registered", provider.ID)
		}
	}
	if len(registered) != len(BuiltinProviders()) {
		t.Fatalf("registered = %d, providers = %d", len(registered), len(BuiltinProviders()))
	}
	// A catalog model resolves through the registry.
	catalogModels := ai.GetBuiltinModels("deepseek")
	if len(catalogModels) == 0 {
		t.Fatal("no deepseek catalog models")
	}
	want := catalogModels[0]
	if model := models.GetModel("deepseek", want.ID); model == nil || model.Provider != "deepseek" {
		t.Fatalf("model = %+v, want %s", model, want.ID)
	}
}

// pi v1.5.2 (b4afdddf) providers/qwen-token-plan.ts:12-15 and its CN and Individual
// siblings each list two env vars, a plan-specific one before the shared one:
// ["QWEN_TOKEN_PLAN_TEAM_API_KEY", "QWEN_TOKEN_PLAN_API_KEY"] and so on. The thin spec
// passed only the shared name, so a user whose key sat in the team-specific variable was
// not authenticated.
func TestQwenThinProvidersReadBothEnvVars(t *testing.T) {
	for _, tc := range []struct {
		id     string
		spec   string
		shared string
	}{
		{"qwen-token-plan", "QWEN_TOKEN_PLAN_TEAM_API_KEY", "QWEN_TOKEN_PLAN_API_KEY"},
		{"qwen-token-plan-cn", "QWEN_TOKEN_PLAN_TEAM_CN_API_KEY", "QWEN_TOKEN_PLAN_CN_API_KEY"},
		{"qwen-token-plan-individual", "QWEN_TOKEN_PLAN_INDIVIDUAL_API_KEY", "QWEN_TOKEN_PLAN_API_KEY"},
		{"qwen-token-plan-individual-cn", "QWEN_TOKEN_PLAN_INDIVIDUAL_CN_API_KEY", "QWEN_TOKEN_PLAN_CN_API_KEY"},
	} {
		var spec EnvAPIKeyProviderSpec
		for _, candidate := range ThinProviderSpecs {
			if candidate.ID == tc.id {
				spec = candidate
				break
			}
		}
		if spec.ID == "" {
			t.Fatalf("%s: no spec", tc.id)
		}
		provider := EnvAPIKeyProvider(spec)
		if provider.Auth.APIKey == nil {
			t.Fatalf("%s: no api-key auth", tc.id)
		}
		// The plan-specific name resolves first.
		resolved, err := provider.Auth.APIKey.Resolve(ai.AuthResolveInput{Ctx: thinAuthCtx{tc.spec: "k"}})
		if err != nil || resolved == nil || resolved.Source != tc.spec {
			t.Errorf("%s: %s -> %v, want that as the source", tc.id, tc.spec, resolved)
		}
		// And the shared name still resolves when the plan one is unset.
		shared, err := provider.Auth.APIKey.Resolve(ai.AuthResolveInput{Ctx: thinAuthCtx{tc.shared: "k"}})
		if err != nil || shared == nil || shared.Source != tc.shared {
			t.Errorf("%s: %s -> %v, want that as the source", tc.id, tc.shared, shared)
		}
	}
}

type thinAuthCtx map[string]string

func (c thinAuthCtx) Env(name string) (string, bool) { v, ok := c[name]; return v, ok }
func (c thinAuthCtx) FileExists(string) bool         { return false }

// TestGitHubCopilotGatesClassifiersOnTheirOwnList: the reference's
// githubCopilotProvider has both filterModels and filterAllModels. The second
// exists because decision models are never picker-enabled, so they never appear
// in availableModelIds: a classifier model is available only when the
// credential's availableClassifierModelIds lists it. Without that hook the port
// fell back to the chat list for every type, which left classifier models
// unfiltered and offered a model the account had not recorded.
// Reference: pi v1.7.0 fb0fe823, providers/github-copilot.ts filterAllModels and
// test/github-copilot-oauth.test.ts (D626).
func TestGitHubCopilotGatesClassifiersOnTheirOwnList(t *testing.T) {
	provider := GitHubCopilotProvider()
	all := provider.GetAllModels()
	credential := func(extra map[string]json.RawMessage) *ai.Credential {
		return &ai.Credential{Type: ai.CredentialOAuth, OAuth: &ai.OAuthCredential{Extra: extra}}
	}
	idsOf := func(models []*ai.Model) []string {
		out := make([]string, 0, len(models))
		for _, model := range models {
			out = append(out, model.ID)
		}
		return out
	}

	// The reference's own case: the login recorded one chat model and one
	// decision model, so only those two survive across both types.
	rawChat, _ := json.Marshal([]string{"claude-fable-5.1"})
	rawClassifiers, _ := json.Marshal([]string{"microsoft-decision-1"})
	got := provider.FilterAllModels(all, credential(map[string]json.RawMessage{
		"availableModelIds":           rawChat,
		"availableClassifierModelIds": rawClassifiers,
	}))
	if want := []string{"claude-fable-5.1", "microsoft-decision-1"}; !slices.Equal(idsOf(got), want) {
		t.Fatalf("filtered = %v, want %v", idsOf(got), want)
	}

	// A credential with no classifier list leaves the classifiers alone, the
	// way upstream's `!available ||` does; the chat list still applies.
	got = provider.FilterAllModels(all, credential(map[string]json.RawMessage{"availableModelIds": rawChat}))
	var classifiers int
	for _, model := range got {
		if model.Type == "classifier" {
			classifiers++
		}
	}
	if len(got) != 1+classifiers || classifiers == 0 {
		t.Fatalf("filtered = %v: the chat list must apply and the classifiers must stay", idsOf(got))
	}

	// No credential at all: nothing is filtered.
	if got := provider.FilterAllModels(all, nil); len(got) != len(all) {
		t.Fatalf("filtered without a credential = %d, want %d", len(got), len(all))
	}

	// D854: a list holding a JSON null is not a list of ids: upstream's
	// `ids.every((id) => typeof id === "string")` fails for the whole array, so
	// accountModelIds reports "no list" and neither type is filtered. Go's
	// `[]string` decode turns a null into "" and reports no error, which
	// narrowed the picker to nothing instead (D854).
	nullInList := json.RawMessage(`["claude-fable-5.1",null]`)
	got = provider.FilterAllModels(all, credential(map[string]json.RawMessage{"availableModelIds": nullInList}))
	if len(got) != len(all) {
		t.Fatalf("filtered on a null member = %d, want all %d unfiltered", len(got), len(all))
	}
	got = provider.FilterModels(all, credential(map[string]json.RawMessage{"availableModelIds": nullInList}))
	if len(got) != len(all) {
		t.Fatalf("chat filter on a null member = %d, want all %d unfiltered", len(got), len(all))
	}
}

// Reference: pi v1.10.0 (23b38e60d) providers/baseten.ts and
// providers/opencode-go.ts each register `typesafe-system-one`, and their
// classifier catalogs ship models for it. The port's specs left the flag off, so
// those builtin classifier models were neither offered nor classifiable.
func TestProvidersOfferTheSystemOneClassifiersThePinDeclares(t *testing.T) {
	cases := map[string]string{
		"baseten":     "decision-models/baseten-bison-latest",
		"opencode-go": "jev-1.14",
	}
	providers := map[string]*ai.Provider{}
	for _, provider := range BuiltinProviders() {
		providers[provider.ID] = provider
	}
	for id, wantModel := range cases {
		provider, ok := providers[id]
		if !ok {
			t.Fatalf("provider %s is not built", id)
		}
		if _, ok := provider.GetClassifierImplementations()[ai.APITypeSafeSystemOne]; !ok {
			t.Errorf("%s has no typesafe-system-one classifier: %v", id, provider.GetClassifierImplementations())
		}
		var found bool
		for _, model := range provider.GetClassifierModels() {
			if model.ID == wantModel {
				found = true
			}
		}
		if !found {
			t.Errorf("%s offers no %s classifier model", id, wantModel)
		}
	}
}

type vertexProviderAuthCtx struct {
	env   map[string]string
	files map[string]bool
}

func (c vertexProviderAuthCtx) Env(name string) (string, bool) {
	v, ok := c.env[name]
	return v, ok
}

func (c vertexProviderAuthCtx) FileExists(path string) bool { return c.files[path] }

// pi v1.10.0 23b38e60d providers/google-vertex.ts vertexAuth and
// test/providers.test.ts "resolves vertex via ADC file plus project and
// location": Vertex resolves either an explicit API key or Application Default
// Credentials with project and location, not just GOOGLE_CLOUD_API_KEY.
func TestGoogleVertexAuthMatchesVertexADCResolution(t *testing.T) {
	auth := GoogleVertexProvider().Auth.APIKey
	if auth == nil {
		t.Fatal("google-vertex has no api-key auth")
	}
	adcPath := "~/.config/gcloud/application_default_credentials.json"

	resolved, err := auth.Resolve(ai.AuthResolveInput{Ctx: vertexProviderAuthCtx{
		env:   map[string]string{"GOOGLE_CLOUD_PROJECT": "proj", "GOOGLE_CLOUD_LOCATION": "us-central1"},
		files: map[string]bool{adcPath: true},
	}})
	if err != nil || resolved == nil {
		t.Fatalf("ADC resolve = %+v, %v; want a result", resolved, err)
	}
	if resolved.Auth.APIKey != "" {
		t.Errorf("ADC APIKey = %q, want empty", resolved.Auth.APIKey)
	}
	if resolved.Source != "gcloud application default credentials" {
		t.Errorf("ADC Source = %q, want gcloud application default credentials", resolved.Source)
	}

	// ADC without project or location is not configured.
	for name, env := range map[string]map[string]string{
		"no location": {"GOOGLE_CLOUD_PROJECT": "proj"},
		"no project":  {"GOOGLE_CLOUD_LOCATION": "us-central1"},
	} {
		resolved, err := auth.Resolve(ai.AuthResolveInput{Ctx: vertexProviderAuthCtx{
			env: env, files: map[string]bool{adcPath: true},
		}})
		if err != nil || resolved != nil {
			t.Errorf("%s: resolve = %+v, %v; want none", name, resolved, err)
		}
	}
	// GCLOUD_PROJECT is the project fallback, and an explicit credentials file
	// takes the place of the default ADC path.
	resolved, err = auth.Resolve(ai.AuthResolveInput{Ctx: vertexProviderAuthCtx{
		env: map[string]string{
			"GCLOUD_PROJECT":                 "proj",
			"GOOGLE_CLOUD_LOCATION":          "us-central1",
			"GOOGLE_APPLICATION_CREDENTIALS": "/tmp/adc.json",
		},
		files: map[string]bool{"/tmp/adc.json": true},
	}})
	if err != nil || resolved == nil {
		t.Fatalf("explicit ADC path resolve = %+v, %v; want a result", resolved, err)
	}

	// An explicit API key wins over ADC.
	resolved, err = auth.Resolve(ai.AuthResolveInput{Ctx: vertexProviderAuthCtx{
		env: map[string]string{
			"GOOGLE_CLOUD_API_KEY": "vertex-key", "GOOGLE_CLOUD_PROJECT": "proj", "GOOGLE_CLOUD_LOCATION": "us-central1",
		},
		files: map[string]bool{adcPath: true},
	}})
	if err != nil || resolved == nil || resolved.Auth.APIKey != "vertex-key" || resolved.Source != "GOOGLE_CLOUD_API_KEY" {
		t.Fatalf("explicit key resolve = %+v, %v; want GOOGLE_CLOUD_API_KEY vertex-key", resolved, err)
	}

	// A stored ADC credential keeps its env and source.
	storedEnv := ai.ProviderEnv{"GOOGLE_CLOUD_PROJECT": "proj", "GOOGLE_CLOUD_LOCATION": "us-central1"}
	resolved, err = auth.Resolve(ai.AuthResolveInput{
		Ctx:        vertexProviderAuthCtx{files: map[string]bool{adcPath: true}},
		Credential: &ai.ApiKeyCredential{Env: storedEnv},
	})
	if err != nil || resolved == nil {
		t.Fatalf("stored ADC resolve = %+v, %v; want a result", resolved, err)
	}
	if resolved.Source != "stored credential" || !maps.Equal(resolved.Env, storedEnv) {
		t.Errorf("stored ADC = %+v, want source stored credential and env %v", resolved, storedEnv)
	}

	// A present empty stored key (`??` in the reference) stops the env key
	// fallback rather than treating it as absent.
	resolved, err = auth.Resolve(ai.AuthResolveInput{
		Ctx:        vertexProviderAuthCtx{env: map[string]string{"GOOGLE_CLOUD_API_KEY": "env-key"}},
		Credential: &ai.ApiKeyCredential{KeyPresent: true},
	})
	if err != nil || resolved != nil {
		t.Errorf("empty stored key resolve = %+v, %v; want none", resolved, err)
	}
}

func TestGoogleVertexLoginPromptsForAuthMethod(t *testing.T) {
	auth := GoogleVertexProvider().Auth.APIKey
	if auth == nil || auth.Login == nil {
		t.Fatal("google-vertex has no login")
	}

	var prompts []ai.AuthPrompt
	answers := []string{"api-key", "vertex-key"}
	credential, err := auth.Login(&ai.AuthInteraction{Prompt: func(prompt ai.AuthPrompt) (string, error) {
		prompts = append(prompts, prompt)
		value := answers[0]
		answers = answers[1:]
		return value, nil
	}})
	if err != nil {
		t.Fatalf("api-key login: %v", err)
	}
	if credential == nil || credential.Key != "vertex-key" || !credential.KeyPresent {
		t.Fatalf("api-key credential = %+v", credential)
	}
	if len(prompts) != 2 || prompts[0].Type != ai.AuthPromptSelect || prompts[0].Message != "Select Google Vertex AI authentication method:" ||
		len(prompts[0].SelectOptions) != 3 || prompts[1].Type != ai.AuthPromptSecret || prompts[1].Message != "Enter Google Cloud API key" {
		t.Fatalf("api-key prompts = %+v", prompts)
	}

	answers = []string{"adc", "project-id", "us-central1"}
	var events []ai.AuthEvent
	credential, err = auth.Login(&ai.AuthInteraction{
		Prompt: func(prompt ai.AuthPrompt) (string, error) {
			value := answers[0]
			answers = answers[1:]
			return value, nil
		},
		Notify: func(event ai.AuthEvent) { events = append(events, event) },
	})
	if err != nil {
		t.Fatalf("ADC login: %v", err)
	}
	wantEnv := ai.ProviderEnv{"GOOGLE_CLOUD_PROJECT": "project-id", "GOOGLE_CLOUD_LOCATION": "us-central1"}
	if credential == nil || credential.KeyPresent || !maps.Equal(credential.Env, wantEnv) {
		t.Fatalf("ADC credential = %+v, want env %v without key", credential, wantEnv)
	}
	if len(events) != 1 || events[0].Type != ai.AuthEventInfo || len(events[0].Links) != 1 ||
		events[0].Links[0].Label != "Application Default Credentials" {
		t.Fatalf("ADC login events = %+v", events)
	}
}
