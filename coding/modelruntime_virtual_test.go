package coding

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
)

// pi v1.5.2 (b4afdddf), core/model-runtime.ts registerVirtualModel and
// resolveModel: a virtual model belongs to a provider, must not collide with a
// physical model, and routes each request to a physical catalog model that has
// credentials, clamping the thinking level to it.
func TestVirtualModelRegistrationAndRouting(t *testing.T) {
	tempAgentDir(t)
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		AuthPath:        filepath.Join(GetAgentDir(), "auth.json"),
		ModelsPath:      filepath.Join(GetAgentDir(), "models.json"),
		Credentials:     newMemoryCredentialStore(),
		RefreshOnCreate: new(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	physical := runtime.GetModels("anthropic")[0]
	target := &ai.Model{Provider: physical.Provider, ID: physical.ID}

	var requests []ModelRouteRequest
	definition := VirtualModelDefinition{
		Provider: "anthropic", ID: "router", Name: "Router",
		ThinkingLevels: []string{"off", "high"},
		Route: func(request ModelRouteRequest) (ModelRoute, error) {
			requests = append(requests, request)
			return ModelRoute{Model: target, ThinkingLevel: "max", State: json.RawMessage(`{"turn":1}`)}, nil
		},
	}
	if err := runtime.RegisterVirtualModel(definition); err != nil {
		t.Fatal(err)
	}
	if err := runtime.RegisterVirtualModel(VirtualModelDefinition{Provider: "anthropic", ID: physical.ID, Name: "collision", Route: definition.Route}); err == nil ||
		!strings.Contains(err.Error(), "conflicts with a physical model") {
		t.Fatalf("collision error = %v", err)
	}
	if err := runtime.RegisterVirtualModel(VirtualModelDefinition{Provider: " ", ID: "x", Route: definition.Route}); err == nil {
		t.Fatal("a blank provider must be rejected")
	}
	virtual := runtime.GetModel("anthropic", "router")
	if virtual == nil || !IsVirtualModel(virtual) {
		t.Fatalf("catalog entry = %+v, want the virtual model", virtual)
	}

	messages := []ai.Message{
		&ai.UserMessage{Content: ai.StringOrBlocks{Text: "first"}},
		&ai.AssistantMessage{Provider: physical.Provider, Model: physical.ID, StopReason: ai.StopStop},
	}
	// Without credentials the router's target is rejected.
	if _, err := runtime.ResolveVirtualModel(virtual, messages, VirtualModelResolveOptions{Reason: "user"}); err == nil ||
		!strings.Contains(err.Error(), "which has no credentials") {
		t.Fatalf("routing without credentials = %v", err)
	}
	if err := runtime.SetRuntimeAPIKey(ctx, physical.Provider, "synthetic-key"); err != nil {
		t.Fatal(err)
	}
	// The router runs before the target is checked, so the rejected attempt is
	// also on record.
	before := len(requests)
	route, err := runtime.ResolveVirtualModel(virtual, messages, VirtualModelResolveOptions{Reason: "user", State: json.RawMessage(`{"turn":0}`)})
	if err != nil {
		t.Fatal(err)
	}
	if route.Model == nil || route.Model.ID != physical.ID || IsVirtualModel(route.Model) {
		t.Fatalf("route model = %+v, want the physical catalog model", route.Model)
	}
	if route.ThinkingLevel != string(ai.ClampThinkingLevel(route.Model, ai.ThinkMax)) {
		t.Fatalf("level = %q, want the clamped level", route.ThinkingLevel)
	}
	if len(route.State) == 0 {
		t.Fatal("router state was dropped")
	}
	if len(requests) != before+1 {
		t.Fatalf("router calls = %d, want %d", len(requests), before+1)
	}
	routed := requests[before]
	if routed.Previous == nil || routed.Previous.Model.ID != physical.ID || routed.Previous.ThinkingLevel != nil {
		t.Fatalf("router previous = %+v, want the physical response", routed.Previous)
	}
	if string(routed.State) != `{"turn":0}` || routed.Reason != "user" {
		t.Fatalf("router request = %+v, want the branch state and reason", routed)
	}

	// A router that names a virtual or unknown model fails with the routed name.
	if err := runtime.RegisterVirtualModel(VirtualModelDefinition{
		Provider: "anthropic", ID: "bad", Name: "Bad",
		Route: func(ModelRouteRequest) (ModelRoute, error) {
			return ModelRoute{Model: virtual, ThinkingLevel: "off"}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.ResolveVirtualModel(runtime.GetModel("anthropic", "bad"), messages, VirtualModelResolveOptions{}); err == nil ||
		!strings.Contains(err.Error(), "is not a physical model") {
		t.Fatalf("virtual target = %v", err)
	}
	// D551: a router that returns no model never reaches the reference's
	// `route.model.provider`, which would be a TypeError there. The port rejects
	// it with a named error instead.
	if err := runtime.RegisterVirtualModel(VirtualModelDefinition{
		Provider: "anthropic", ID: "empty-router", Name: "Empty",
		Route: func(ModelRouteRequest) (ModelRoute, error) { return ModelRoute{}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.ResolveVirtualModel(runtime.GetModel("anthropic", "empty-router"), messages, VirtualModelResolveOptions{}); err == nil ||
		!strings.Contains(err.Error(), "routed to no model") {
		t.Fatalf("nil route = %v", err)
	}
	// The failed response of a retry reaches the router.
	failed := &ai.AssistantMessage{Provider: physical.Provider, Model: physical.ID, StopReason: ai.StopError}
	if _, err := runtime.ResolveVirtualModel(virtual, messages, VirtualModelResolveOptions{Reason: "retry", Failed: failed}); err != nil {
		t.Fatal(err)
	}
	last := requests[len(requests)-1]
	if last.Reason != "retry" || last.Failed == nil || last.Failed.Message != failed {
		t.Fatalf("retry request = %+v", last)
	}
}

// pi v1.10.0 23b38e60d core/model-runtime.ts registerVirtualModel rejects a
// blank provider and id with JavaScript trim(): U+FEFF is whitespace there and
// U+0085 is not. Go strings.TrimSpace has the opposite rules for both.
func TestVirtualModelRegistrationTrimsLikeJS(t *testing.T) {
	tempAgentDir(t)
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		AuthPath:        filepath.Join(GetAgentDir(), "auth.json"),
		ModelsPath:      filepath.Join(GetAgentDir(), "models.json"),
		Credentials:     newMemoryCredentialStore(),
		RefreshOnCreate: new(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	route := func(ModelRouteRequest) (ModelRoute, error) { return ModelRoute{}, nil }
	for _, testCase := range []struct {
		name, provider string
		wantErr        bool
	}{
		{"BOM is JavaScript whitespace", "\uFEFF", true},
		{"NEL is not JavaScript whitespace", "\u0085", false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			err := runtime.RegisterVirtualModel(VirtualModelDefinition{
				Provider: testCase.provider, ID: "trim-check", Route: route,
			})
			if testCase.wantErr && err == nil {
				t.Fatal("blank provider was accepted")
			}
			if !testCase.wantErr && err != nil {
				t.Fatalf("valid provider was rejected: %v", err)
			}
		})
	}
}

// A registered virtual model is listed in the provider's catalog after routing
// is removed again.
func TestVirtualModelUnregister(t *testing.T) {
	tempAgentDir(t)
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		AuthPath:        filepath.Join(GetAgentDir(), "auth.json"),
		ModelsPath:      filepath.Join(GetAgentDir(), "models.json"),
		Credentials:     newMemoryCredentialStore(),
		RefreshOnCreate: new(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	definition := VirtualModelDefinition{
		Provider: "router-only", ID: "only", Name: "Only",
		Route: func(ModelRouteRequest) (ModelRoute, error) { return ModelRoute{}, nil },
	}
	if err := runtime.RegisterVirtualModel(definition); err != nil {
		t.Fatal(err)
	}
	if model := runtime.GetModel("router-only", "only"); model == nil || !IsVirtualModel(model) {
		t.Fatalf("virtual-only provider entry = %+v", model)
	}
	if !runtime.HasConfiguredAuth("router-only") {
		t.Fatal("a virtual-only provider must count as configured")
	}
	runtime.UnregisterVirtualModel("router-only", "only")
	if model := runtime.GetModel("router-only", "only"); model != nil {
		t.Fatalf("unregistered model still listed: %+v", model)
	}
	if _, err := runtime.ResolveVirtualModel(&ai.Model{Provider: "router-only", ID: "only", API: VirtualModelAPI}, nil, VirtualModelResolveOptions{}); err == nil ||
		!strings.Contains(err.Error(), "is not registered") {
		t.Fatalf("resolve after unregister = %v", err)
	}
}

// A provider's virtual catalog keeps Map insertion order: updating an id keeps
// its slot, deleting removes it, and re-registering appends.
func TestVirtualModelsKeepRegistrationOrder(t *testing.T) {
	runtime := runtimeWithProviders(t, stubProvider("routers"))
	route := func(ModelRouteRequest) (ModelRoute, error) { return ModelRoute{}, nil }
	ids := func() string {
		var out []string
		for _, model := range runtime.GetModels("routers") {
			out = append(out, model.ID)
		}
		return strings.Join(out, ",")
	}
	for _, id := range []string{"zeta", "alpha"} {
		if err := runtime.RegisterVirtualModel(VirtualModelDefinition{Provider: "routers", ID: id, Name: id, Route: route}); err != nil {
			t.Fatal(err)
		}
	}
	if got := ids(); got != "routers-model,zeta,alpha" {
		t.Fatalf("registration order = %q, want zeta before alpha", got)
	}
	if err := runtime.RegisterVirtualModel(VirtualModelDefinition{Provider: "routers", ID: "zeta", Name: "Zeta 2", Route: route}); err != nil {
		t.Fatal(err)
	}
	if got := ids(); got != "routers-model,zeta,alpha" {
		t.Fatalf("after update = %q, want zeta to keep its slot", got)
	}
	runtime.UnregisterVirtualModel("routers", "zeta")
	if got := ids(); got != "routers-model,alpha" {
		t.Fatalf("after unregister = %q", got)
	}
	if err := runtime.RegisterVirtualModel(VirtualModelDefinition{Provider: "routers", ID: "zeta", Name: "zeta", Route: route}); err != nil {
		t.Fatal(err)
	}
	if got := ids(); got != "routers-model,alpha,zeta" {
		t.Fatalf("after re-register = %q, want zeta appended", got)
	}
}

// pi v1.10.0 23b38e60d core/model-runtime.ts streamSimple: a virtual model is
// routed for direct requests, clamps maxTokens to the routed model, replaces
// reasoning with the clamped route level, and forwards caller credentials only
// when the routed model stays on the virtual model's provider.
func TestVirtualModelStreamSimpleRoutesDirectRequests(t *testing.T) {
	ctx := context.Background()
	type simpleCall struct {
		model *ai.Model
		opts  *ai.SimpleStreamOptions
	}
	var calls []simpleCall
	makeProvider := func(id string, maxTokens int64) *ai.Provider {
		return ai.CreateProvider(ai.CreateProviderOptions{
			ID: id, Name: id + " provider", BaseURL: "https://" + id + ".example.com",
			Auth: ai.ProviderAuth{APIKey: &ai.ApiKeyAuth{
				Name: id + " key",
				Resolve: func(input ai.AuthResolveInput) (*ai.AuthResult, error) {
					if input.Credential == nil || input.Credential.Key == "" {
						return nil, nil
					}
					return &ai.AuthResult{Auth: ai.ModelAuth{APIKey: input.Credential.Key}, Source: "stored"}, nil
				},
			}},
			Models: []*ai.Model{{
				ID: id + "-physical", Name: id + " physical", API: ai.APIOpenAICompletions,
				Provider: id, BaseURL: "https://" + id + ".example.com", Input: []string{"text"},
				Reasoning: true, ContextWindow: 1000, MaxTokens: maxTokens,
			}},
			Single: funcStreams{streamSimple: func(model *ai.Model, _ ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
				cloned := *options
				calls = append(calls, simpleCall{model: model, opts: &cloned})
				stream := ai.NewAssistantMessageEventStream()
				msg := &ai.AssistantMessage{StopReason: ai.StopStop}
				stream.End(&msg)
				return stream
			}},
		})
	}
	runtime := runtimeWithProviders(t, makeProvider("alpha", 40), makeProvider("beta", 80))
	if err := runtime.SetRuntimeAPIKey(ctx, "alpha", "alpha-stored"); err != nil {
		t.Fatal(err)
	}
	if err := runtime.SetRuntimeAPIKey(ctx, "beta", "beta-stored"); err != nil {
		t.Fatal(err)
	}

	var requests []ModelRouteRequest
	target := "alpha"
	routeLevel := "max"
	if err := runtime.RegisterVirtualModel(VirtualModelDefinition{
		Provider: "alpha", ID: "router", Name: "Router",
		ThinkingLevels: []string{"off", "high"},
		Route: func(request ModelRouteRequest) (ModelRoute, error) {
			requests = append(requests, request)
			return ModelRoute{
				Model:         &ai.Model{Provider: target, ID: target + "-physical"},
				ThinkingLevel: routeLevel,
			}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	virtual := runtime.GetModel("alpha", "router")
	if virtual == nil || !IsVirtualModel(virtual) {
		t.Fatalf("virtual model = %+v", virtual)
	}
	maxTokens := 500
	headerValue := "caller"
	callerHeaders := ai.ProviderHeaders{"x-caller": &headerValue}
	callerEnv := ai.ProviderEnv{"CALLER": "1"}
	message, _ := runtime.StreamSimple(virtual, ai.Context{
		Messages: []ai.Message{&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hi"}}},
	}, &ai.ModelsSimpleStreamOptions{
		Reasoning: ai.ThinkHigh,
		APIKey:    "caller-key", APIKeySet: true, Headers: callerHeaders,
		Env: callerEnv, MaxTokens: &maxTokens}).Result(ctx)
	if message.StopReason != ai.StopStop {
		t.Fatalf("message = %+v", message)
	}
	if len(calls) != 1 || len(requests) != 1 {
		t.Fatalf("calls = %d, routes = %d; want one each", len(calls), len(requests))
	}
	if calls[0].model.ID != "alpha-physical" || calls[0].model.Provider != "alpha" {
		t.Fatalf("same-provider routed model = %+v", calls[0].model)
	}
	if calls[0].opts.MaxTokens == nil || *calls[0].opts.MaxTokens != 40 {
		t.Fatalf("maxTokens = %v, want clamped to 40", calls[0].opts.MaxTokens)
	}
	if calls[0].opts.Reasoning != ai.ThinkHigh {
		t.Fatalf("reasoning = %q, want routed level clamped to high", calls[0].opts.Reasoning)
	}
	if requests[0].Reason != "direct" || requests[0].ThinkingLevel != string(ai.ThinkHigh) {
		t.Fatalf("route request = %+v, want direct with caller reasoning", requests[0])
	}
	if calls[0].opts.APIKey != "caller-key" || calls[0].opts.Headers["x-caller"] == nil ||
		calls[0].opts.Env["CALLER"] != "1" {
		t.Fatalf("same-provider caller auth dropped: apiKey=%q headers=%v env=%v",
			calls[0].opts.APIKey, calls[0].opts.Headers, calls[0].opts.Env)
	}

	calls = nil
	target, routeLevel = "beta", "off"
	message, _ = runtime.StreamSimple(virtual, ai.Context{
		Messages: []ai.Message{&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hi"}}},
	}, &ai.ModelsSimpleStreamOptions{
		Reasoning: ai.ThinkHigh,
		APIKey:    "caller-key", APIKeySet: true, Headers: callerHeaders,
		Env: callerEnv, MaxTokens: &maxTokens}).Result(ctx)
	if message.StopReason != ai.StopStop {
		t.Fatalf("message = %+v", message)
	}
	if len(calls) != 1 || calls[0].model.ID != "beta-physical" || calls[0].model.Provider != "beta" {
		t.Fatalf("cross-provider routed model = %+v", calls)
	}
	if calls[0].opts.MaxTokens == nil || *calls[0].opts.MaxTokens != 80 {
		t.Fatalf("cross-provider maxTokens = %v, want clamped to 80", calls[0].opts.MaxTokens)
	}
	if calls[0].opts.Reasoning != "" {
		t.Fatalf("cross-provider reasoning = %q, want undefined/off", calls[0].opts.Reasoning)
	}
	if calls[0].opts.APIKey != "beta-stored" {
		t.Fatalf("cross-provider apiKey = %q, want beta's resolved credential, not caller's", calls[0].opts.APIKey)
	}
	if _, present := calls[0].opts.Headers["x-caller"]; present {
		t.Fatalf("cross-provider caller headers leaked: %+v", calls[0].opts.Headers)
	}
	if _, present := calls[0].opts.Env["CALLER"]; present {
		t.Fatalf("cross-provider caller env leaked: %+v", calls[0].opts.Env)
	}
}
