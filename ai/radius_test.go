package ai

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Tests for providers/radius-config.ts, providers/radius.ts, and
// auth/oauth/radius.ts.

func TestNormalizeRadiusGatewayURL(t *testing.T) {
	cases := map[string]string{
		"radius.pi.dev":          "https://radius.pi.dev",
		"https://radius.pi.dev":  "https://radius.pi.dev",
		"http://localhost:8080/": "http://localhost:8080",
		"HTTPS://example.com//":  "HTTPS://example.com",
	}
	for input, want := range cases {
		if got := NormalizeRadiusGatewayURL(input); got != want {
			t.Errorf("NormalizeRadiusGatewayURL(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRadiusGatewayConfigParsing(t *testing.T) {
	raw := map[string]any{
		"baseUrl":      "https://gateway.example",
		"defaultModel": "balanced",
		"models": []any{
			map[string]any{
				"id": "balanced", "name": "Balanced", "reasoning": true,
				"input":            []any{"text", "image"},
				"cost":             map[string]any{"input": 0.5, "output": 1.5, "cacheRead": 0.05, "cacheWrite": 0.6},
				"contextWindow":    float64(200000),
				"maxTokens":        float64(8192),
				"thinkingLevelMap": map[string]any{"high": "high", "off": nil},
			},
			// Invalid entries are dropped.
			map[string]any{"id": "broken"},
			"not an object",
		},
	}
	config := sanitizeRadiusGatewayConfig(raw)
	if config == nil {
		t.Fatal("config must parse")
	}
	if config.BaseURL != "https://gateway.example" || config.DefaultModel != "balanced" || len(config.Models) != 1 {
		t.Fatalf("config = %+v", config)
	}
	model := config.Models[0]
	if model.ID != "balanced" || !model.Reasoning || model.ContextWindow != 200000 || model.MaxTokens != 8192 {
		t.Fatalf("model = %+v", model)
	}
	if model.Cost.Input != 0.5 || model.Cost.Output != 1.5 {
		t.Fatalf("cost = %+v", model.Cost)
	}
	if level := model.ThinkingLevelMap["high"]; level == nil || *level != "high" {
		t.Fatalf("thinking map = %#v", model.ThinkingLevelMap)
	}
	if value, present := model.ThinkingLevelMap["off"]; !present || value != nil {
		t.Fatalf("thinking map = %#v", model.ThinkingLevelMap)
	}

	// A non-string recommendation is ignored, not a config error.
	ignoredDefault := sanitizeRadiusGatewayConfig(map[string]any{
		"baseUrl": "https://gateway.example", "models": []any{}, "defaultModel": float64(7),
	})
	if ignoredDefault == nil || ignoredDefault.DefaultModel != "" {
		t.Fatalf("numeric defaultModel = %+v, want empty", ignoredDefault)
	}

	// Invalid configs are rejected.
	for _, invalid := range []map[string]any{
		{"models": []any{}},
		{"baseUrl": "https://x"},
		{"baseUrl": 1, "models": []any{}},
	} {
		if sanitizeRadiusGatewayConfig(invalid) != nil {
			t.Errorf("expected nil for %#v", invalid)
		}
	}
}

// pi v1.4.0 providers/radius-config.ts preserves finite numeric model limits;
// int64-backed Go fields must not turn large positive values negative.
func TestRadiusGatewayConfigSaturatesLargeNumericFields(t *testing.T) {
	config := sanitizeRadiusGatewayConfig(map[string]any{
		"baseUrl": "https://gateway.example",
		"models": []any{map[string]any{
			"id": "m", "name": "M", "reasoning": false, "input": []any{"text"},
			"contextWindow": float64(1e308), "maxTokens": float64(1e308),
			"cost": map[string]any{"input": 1.0, "output": 1.0,
				"tiers": []any{map[string]any{"inputTokensAbove": float64(1e308), "input": 1.0}}},
		}},
	})
	if config == nil || len(config.Models) != 1 {
		t.Fatalf("config = %+v", config)
	}
	model := config.Models[0]
	if model.ContextWindow != int64(^uint64(0)>>1) || model.MaxTokens != int64(^uint64(0)>>1) ||
		len(model.Cost.Tiers) != 1 || model.Cost.Tiers[0].InputTokensAbove != int64(^uint64(0)>>1) {
		t.Fatalf("model = %+v, want positive numeric fields saturated at MaxInt64", model)
	}
}

func TestGetRadiusModelsPreservesCostTiers(t *testing.T) {
	// Pinned providers/radius-config.ts shallow-copies valid catalog models,
	// including the ModelCost tiers that downstream usage accounting applies.
	credential := &OAuthCredential{Extra: map[string]json.RawMessage{
		RadiusCredentialConfigKey: json.RawMessage(`{"baseUrl":"https://gateway.example","models":[{"id":"tiered","name":"Tiered","reasoning":false,"input":["text"],"cost":{"input":1,"output":2,"cacheRead":0.1,"cacheWrite":0,"tiers":[{"inputTokensAbove":100000,"input":0.5,"output":2.5,"cacheRead":0.05,"cacheWrite":0.625}]},"contextWindow":200000,"maxTokens":32000}]}`),
	}}
	models := GetRadiusModels("radius", credential)
	if len(models) != 1 {
		t.Fatalf("models = %+v", models)
	}
	cost := models[0].Cost
	if cost.Input != 1 || cost.Output != 2 || cost.CacheRead != 0.1 || cost.CacheWrite != 0 || len(cost.Tiers) != 1 {
		t.Fatalf("cost = %+v; want base rates and one request-wide tier", cost)
	}
	tier := cost.Tiers[0]
	if tier.InputTokensAbove != 100000 || tier.Input != 0.5 || tier.Output != 2.5 || tier.CacheRead != 0.05 || tier.CacheWrite != 0.625 {
		t.Fatalf("tier = %+v", tier)
	}
}

func TestGetRadiusModels(t *testing.T) {
	configJSON, _ := json.Marshal(map[string]any{
		"baseUrl": "https://gateway.example",
		"models": []any{map[string]any{
			"id": "balanced", "name": "Balanced", "reasoning": true, "input": []any{"text"},
			"cost": map[string]any{"input": 1, "output": 2}, "contextWindow": float64(1000), "maxTokens": float64(100),
		}},
	})
	credential := &OAuthCredential{
		Access: "token", Extra: map[string]json.RawMessage{RadiusCredentialConfigKey: configJSON}}
	models := GetRadiusModels("radius", credential)
	if len(models) != 1 {
		t.Fatalf("models = %+v", models)
	}
	model := models[0]
	if model.ID != "balanced" || model.Provider != "radius" || model.API != APIPiMessages ||
		model.BaseURL != "https://gateway.example" || !model.Reasoning {
		t.Fatalf("model = %+v", model)
	}
	if got := GetRadiusModels("radius", nil); len(got) != 0 {
		t.Fatalf("models = %+v", got)
	}
	// A malformed cached config yields nothing.
	bad := &OAuthCredential{
		Extra: map[string]json.RawMessage{RadiusCredentialConfigKey: json.RawMessage(`"nope"`)}}
	if got := GetRadiusModels("radius", bad); len(got) != 0 {
		t.Fatalf("models = %+v", got)
	}
}

func TestLoadRadiusGatewayConfig(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/config" {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		if request.Header.Get("authorization") != "Bearer api-key" {
			t.Errorf("authorization = %q", request.Header.Get("authorization"))
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"baseUrl":"https://gw","models":[{"id":"m","name":"M","reasoning":false,"input":["text"],"cost":{"input":1,"output":1},"contextWindow":1,"maxTokens":1}]}`))
	}))
	defer server.Close()

	config, err := LoadRadiusGatewayConfig(context.Background(), server.URL, "api-key")
	if err != nil {
		t.Fatal(err)
	}
	if config.BaseURL != "https://gw" || len(config.Models) != 1 {
		t.Fatalf("config = %+v", config)
	}

	// HTTP failures include the truncated body.
	failServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusInternalServerError)
		_, _ = writer.Write([]byte(strings.Repeat("x", 600)))
	}))
	defer failServer.Close()
	_, err = LoadRadiusGatewayConfig(context.Background(), failServer.URL, "")
	if err == nil || !strings.Contains(err.Error(), "Could not load Radius config from") ||
		!strings.Contains(err.Error(), "…") {
		t.Fatalf("err = %v", err)
	}

	// D867: malformed JSON reports the Go decoder error, not the invalid-config
	// message used for valid JSON with the wrong shape.
	badServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write([]byte("not json"))
	}))
	defer badServer.Close()
	if _, err := LoadRadiusGatewayConfig(context.Background(), badServer.URL, ""); err == nil ||
		!strings.Contains(err.Error(), "invalid character") || strings.Contains(err.Error(), "Invalid Radius config from") {
		t.Fatalf("err = %v", err)
	}

	// A number outside float64 range makes encoding/json reject the whole
	// document, where the reference's `response.json()` keeps an Infinity that
	// `sanitizeRadiusGatewayConfig` never reads (providers/radius-config.ts:184).
	// The catalogue must survive; the previous code reported it as invalid JSON.
	// D840.
	rangeServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"baseUrl":"https://gw","x_quota":1e400,"models":[{"id":"m","name":"M","reasoning":false,"input":["text"],"cost":{"input":1,"output":1},"contextWindow":1,"maxTokens":1}]}`))
	}))
	defer rangeServer.Close()
	config, err = LoadRadiusGatewayConfig(context.Background(), rangeServer.URL, "")
	if err != nil {
		t.Fatalf("an out-of-range field the port never reads discarded the catalogue: %v", err)
	}
	if config.BaseURL != "https://gw" || len(config.Models) != 1 {
		t.Fatalf("config = %+v", config)
	}
	// A field the port DOES read keeps the entry: the reference stores
	// `Infinity` and `jsnum.ToInt64` saturates it (D332), which is why this is
	// a saturation and not a dropped model.
	entryServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"baseUrl":"https://gw","models":[{"id":"m","name":"M","reasoning":false,"input":["text"],"cost":{"input":1,"output":1},"contextWindow":1e400,"maxTokens":1}]}`))
	}))
	defer entryServer.Close()
	config, err = LoadRadiusGatewayConfig(context.Background(), entryServer.URL, "")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(config.Models) != 1 || config.Models[0].ContextWindow != math.MaxInt64 {
		t.Fatalf("models = %+v, want one entry with a saturated contextWindow", config.Models)
	}
	// A stored credential's config takes the same decoder.
	credential := &OAuthCredential{Extra: map[string]json.RawMessage{
		RadiusCredentialConfigKey: json.RawMessage(`{"baseUrl":"https://stored","x_quota":1e400,"models":[{"id":"m","name":"M","reasoning":false,"input":["text"],"cost":{"input":1,"output":1},"contextWindow":1,"maxTokens":1}]}`),
	}}
	stored := GetRadiusCredentialConfig(credential)
	if stored == nil || stored.BaseURL != "https://stored" || len(stored.Models) != 1 {
		t.Fatalf("stored config = %+v, want the gateway config", stored)
	}
}

// Reference: pi v1.5.2 radius-config.ts loadRadiusGatewayConfig rejects
// `!response.ok`, so a 3xx is the load error with its body, not a config parse.
func TestLoadRadiusGatewayConfigRejectsNonOKStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusMultipleChoices)
		_, _ = writer.Write([]byte("choose"))
	}))
	defer server.Close()
	_, err := LoadRadiusGatewayConfig(context.Background(), server.URL, "")
	if err == nil || !strings.Contains(err.Error(), "Could not load Radius config from") ||
		!strings.Contains(err.Error(), "300") || !strings.Contains(err.Error(), "choose") {
		t.Fatalf("err = %v", err)
	}
}

// radius-config.ts truncateHttpBody uses JavaScript String.trim, length and slice.
func TestTruncateRadiusHTTPBodyUsesJavaScriptStringUnits(t *testing.T) {
	body := strings.Repeat("😀", 257)
	want := strings.Repeat("😀", 256) + "…"
	if got := truncateHTTPBody(body); got != want {
		t.Fatalf("truncated body has %d UTF-16 units; want %d", JSLength(got), JSLength(want))
	}
	if got := truncateHTTPBody("\uFEFFbody\uFEFF"); got != "body" {
		t.Fatalf("trimmed body = %q; want JavaScript-trimmed text", got)
	}
}

// Pinned radius.ts and radius-config.ts use new URL("/v1/...", gateway),
// which roots API endpoints at the gateway origin rather than beneath its path.
func TestRadiusEndpointsResolveFromGatewayOrigin(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		paths = append(paths, request.URL.Path)
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1/oauth":
			_, _ = writer.Write([]byte(`{"authorizationEndpoint":"https://auth.example/authorize"}`))
		case "/v1/oauth/token":
			_, _ = writer.Write([]byte(`{"access_token":"access","refresh_token":"refresh","expires_in":3600}`))
		case "/v1/oauth/device":
			_, _ = writer.Write([]byte(`{"device_code":"device","user_code":"user","verification_uri":"https://auth.example/device","expires_in":600}`))
		case "/v1/config":
			_, _ = writer.Write([]byte(`{"baseUrl":"https://api.example/v1","models":[]}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	gateway := server.URL + "/proxy/base"

	if _, err := LoadRadiusOAuthDiscovery(context.Background(), gateway); err != nil {
		t.Fatalf("load discovery: %v", err)
	}
	if _, err := RequestRadiusOAuthToken(context.Background(), gateway, map[string]string{"grant_type": "refresh_token"}); err != nil {
		t.Fatalf("request token: %v", err)
	}
	if _, err := RequestRadiusDeviceAuthorization(context.Background(), gateway); err != nil {
		t.Fatalf("request device authorization: %v", err)
	}
	if _, err := LoadRadiusGatewayConfig(context.Background(), gateway, ""); err != nil {
		t.Fatalf("load catalog: %v", err)
	}
	if !slices.Equal(paths, []string{"/v1/oauth", "/v1/oauth/token", "/v1/oauth/device", "/v1/config"}) {
		t.Fatalf("request paths = %q, want %q", paths, []string{"/v1/oauth", "/v1/oauth/token", "/v1/oauth/device", "/v1/config"})
	}
}

func TestRadiusProviderRefresh(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"baseUrl":"https://gw","models":[{"id":"refreshed","name":"Refreshed","reasoning":true,"input":["text"],"cost":{"input":1,"output":2},"contextWindow":1000,"maxTokens":100}]}`))
	}))
	defer server.Close()

	provider := RadiusProvider(RadiusProviderOptions{Gateway: server.URL})
	if provider.ID != "radius" || provider.Name != "Radius" {
		t.Fatalf("provider = %s/%s", provider.ID, provider.Name)
	}
	// A custom gateway ships no static catalog, so the initial list is empty.
	if len(provider.GetModels()) != 0 {
		t.Fatalf("models = %+v", provider.GetModels())
	}
	// The OAuth auth is present alongside the API key auth.
	if provider.Auth.OAuth == nil || provider.Auth.OAuth.Name != "Radius" {
		t.Fatalf("auth = %+v", provider.Auth)
	}

	// Refreshing publishes the fetched catalogue through the update closure.
	err := provider.RefreshModels(&RefreshModelsContext{
		AllowNetwork: true,
		Ctx:          context.Background(),
		Credential:   &Credential{Type: CredentialAPIKey, APIKey: &ApiKeyCredential{Key: "api-key"}},
		Publish:      func(publication ModelsPublication) bool { publication.Update(); return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	models := provider.GetModels()
	if len(models) != 1 || models[0].ID != "refreshed" || models[0].API != APIPiMessages {
		ids := make([]string, 0, len(models))
		for _, model := range models {
			ids = append(ids, model.ID+"@"+model.BaseURL)
		}
		t.Fatalf("models = %#v", ids)
	}

	// A stored entry restores its models without a network refresh.
	restoreProvider := RadiusProvider(RadiusProviderOptions{Gateway: "https://gw"})
	storedModels := []*Model{{ID: "stored", Provider: "radius", API: APIPiMessages}}
	if err := restoreProvider.RefreshModels(&RefreshModelsContext{
		Stored:  &ModelsStoreEntry{Models: storedModels, Source: "https://gw"},
		Publish: func(publication ModelsPublication) bool { publication.Update(); return true },
	}); err != nil {
		t.Fatal(err)
	}
	if models := restoreProvider.GetModels(); len(models) != 1 || models[0].ID != "stored" {
		t.Fatalf("models = %+v", models)
	}

	// Without network access and without a stored entry nothing happens.
	emptyProvider := RadiusProvider(RadiusProviderOptions{Gateway: "https://gw"})
	if err := emptyProvider.RefreshModels(&RefreshModelsContext{
		Publish: func(ModelsPublication) bool { return true },
	}); err != nil {
		t.Fatal(err)
	}
	if models := emptyProvider.GetModels(); len(models) != 0 {
		t.Fatalf("models = %+v", models)
	}
}

// Upstream's radiusProvider ships the generated RADIUS_MODELS as the default
// gateway's cold-start catalog and drops it for custom gateways
// (packages/ai/src/providers/radius.ts, v1.1.0). A stored or fetched catalog
// replaces the baseline, including an empty one.
// Reference: pi v1.11.0 1fdd6b30f packages/ai/test/radius-provider.test.ts
// keeps the recommendation only for a successful authenticated refresh.
func TestRadiusProviderKeepsRecommendationOnlyAfterSuccessfulAuthenticatedRefresh(t *testing.T) {
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if fail.Load() {
			writer.WriteHeader(http.StatusInternalServerError)
			_, _ = writer.Write([]byte("unreachable"))
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"baseUrl":"https://gw","defaultModel":"organization-only","models":[{"id":"balanced","name":"Balanced","reasoning":false,"input":["text"],"cost":{"input":1,"output":2},"contextWindow":1000,"maxTokens":100},{"id":"organization-only","name":"Organization Only","reasoning":false,"input":["text"],"cost":{"input":1,"output":2},"contextWindow":1000,"maxTokens":100}]}`))
	}))
	defer server.Close()

	ctx := context.Background()
	credentials := NewInMemoryCredentialStore()
	for _, key := range []string{"first"} {
		_, err := credentials.Modify(ctx, "radius", func(*Credential) (*Credential, error) {
			return &Credential{Type: CredentialAPIKey, APIKey: &ApiKeyCredential{Key: key}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	models := CreateModels(&CreateModelsOptions{Credentials: credentials, ModelsStore: NewInMemoryModelsStore()})
	provider := RadiusProvider(RadiusProviderOptions{Gateway: server.URL})
	models.SetProvider(provider)

	result := models.Refresh(&ModelsRefreshOptions{})
	if result.Aborted || len(result.Errors) != 0 {
		t.Fatalf("refresh = %+v", result)
	}
	if provider.GetDefaultModelID == nil {
		t.Fatal("GetDefaultModelID is nil")
	}
	if got := provider.GetDefaultModelID(); got != "organization-only" {
		t.Fatalf("recommendation = %q, want organization-only", got)
	}

	allowNetwork := false
	result = models.Refresh(&ModelsRefreshOptions{AllowNetwork: &allowNetwork})
	if result.Aborted || len(result.Errors) != 0 {
		t.Fatalf("offline refresh = %+v", result)
	}
	if got := provider.GetDefaultModelID(); got != "" {
		t.Fatalf("offline recommendation = %q, want none", got)
	}
	if models.GetModel("radius", "organization-only") == nil {
		t.Fatal("offline refresh dropped the cached catalog")
	}

	result = models.Refresh(&ModelsRefreshOptions{})
	if result.Aborted || len(result.Errors) != 0 {
		t.Fatalf("second online refresh = %+v", result)
	}
	if got := provider.GetDefaultModelID(); got != "organization-only" {
		t.Fatalf("second recommendation = %q, want organization-only", got)
	}

	if _, err := credentials.Modify(ctx, "radius", func(*Credential) (*Credential, error) {
		return &Credential{Type: CredentialAPIKey, APIKey: &ApiKeyCredential{Key: "second"}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	result = models.Refresh(&ModelsRefreshOptions{})
	if _, failed := result.Errors["radius"]; !failed {
		t.Fatalf("failed refresh errors = %+v, want radius", result.Errors)
	}
	if got := provider.GetDefaultModelID(); got != "" {
		t.Fatalf("failed refresh recommendation = %q, want none", got)
	}
}

func TestRadiusProviderDefaultGatewayBaseline(t *testing.T) {
	provider := RadiusProvider(RadiusProviderOptions{})
	models := provider.GetModels()
	if len(models) == 0 {
		t.Fatal("default gateway must ship the generated baseline catalog")
	}
	first := models[0]
	if first.ID == "" {
		t.Fatalf("first baseline model has no id: %+v", first)
	}
	if first.Provider != "radius" || first.API != APIPiMessages {
		t.Fatalf("first baseline model = %+v", first)
	}

	// A custom provider id rewrites the baseline's provider field.
	renamed := RadiusProvider(RadiusProviderOptions{ID: "radius-dev"})
	for _, model := range renamed.GetModels() {
		if model.Provider != "radius-dev" {
			t.Fatalf("model %s provider = %s", model.ID, model.Provider)
		}
	}

	// A custom gateway has no baseline.
	custom := RadiusProvider(RadiusProviderOptions{Gateway: "http://localhost:8788"})
	if got := custom.GetModels(); len(got) != 0 {
		t.Fatalf("custom gateway models = %+v", got)
	}

	// A stored catalog replaces the baseline, including an empty one.
	stored := RadiusProvider(RadiusProviderOptions{})
	err := stored.RefreshModels(&RefreshModelsContext{
		Stored: &ModelsStoreEntry{Models: []*Model{{
			ID: "organization-only", Provider: "radius", API: APIPiMessages,
		}}, Source: "https://radius.pi.dev"},
		Publish: func(publication ModelsPublication) bool { publication.Update(); return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	restored := stored.GetModels()
	if len(restored) != 1 || restored[0].ID != "organization-only" {
		t.Fatalf("restored = %+v", restored)
	}

	empty := RadiusProvider(RadiusProviderOptions{})
	if err := empty.RefreshModels(&RefreshModelsContext{
		Stored:  &ModelsStoreEntry{Models: nil, Source: "https://radius.pi.dev"},
		Publish: func(publication ModelsPublication) bool { publication.Update(); return true },
	}); err != nil {
		t.Fatal(err)
	}
	if got := empty.GetModels(); len(got) != 0 {
		t.Fatalf("empty stored catalog must clear the baseline, got %+v", got)
	}
}

func TestRadiusOAuthDiscoveryAndToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1/oauth":
			_, _ = writer.Write([]byte(`{"authorizationEndpoint":"https://gw.example/oauth/authorize"}`))
		case "/v1/oauth/token":
			form := readForm(t, request)
			if form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "refresh-1" {
				t.Errorf("form = %v", form)
			}
			_, _ = writer.Write([]byte(`{"access_token":"access-1","refresh_token":"refresh-2","expires_in":3600,"scope":"gateway"}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	discovery, err := LoadRadiusOAuthDiscovery(context.Background(), server.URL)
	if err != nil || discovery.AuthorizationEndpoint != "https://gw.example/oauth/authorize" {
		t.Fatalf("discovery = %+v err = %v", discovery, err)
	}

	// A member the port never reads, outside float64 range, must not reject the
	// discovery document: the reference reads `await response.json()` (D840).
	rangeServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"authorizationEndpoint":"https://gw.example/oauth/authorize","x_quota":1e400}`))
	}))
	defer rangeServer.Close()
	discovery, err = LoadRadiusOAuthDiscovery(context.Background(), rangeServer.URL)
	if err != nil {
		t.Fatalf("an out-of-range field the port never reads rejected the discovery: %v", err)
	}
	if discovery.AuthorizationEndpoint != "https://gw.example/oauth/authorize" {
		t.Fatalf("discovery = %+v", discovery)
	}

	credential, err := RequestRadiusOAuthToken(context.Background(), server.URL, map[string]string{
		"grant_type": "refresh_token", "refresh_token": "refresh-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if credential.Access != "access-1" || credential.Refresh != "refresh-2" {
		t.Fatalf("credential = %+v", credential)
	}
	// The expiry keeps a one-minute skew.
	expected := nowMillisApprox() + 3600*1000 - radiusTokenSkewMS
	if diff := credential.Expires - expected; diff > 5000 || diff < -5000 {
		t.Fatalf("expires off by %d", diff)
	}
	var scope string
	_ = json.Unmarshal(credential.Extra["scope"], &scope)
	if scope != "gateway" {
		t.Fatalf("scope = %q", scope)
	}
	var gateway string
	_ = json.Unmarshal(credential.Extra[RadiusCredentialGatewayKey], &gateway)
	if gateway != server.URL {
		t.Fatalf("gateway = %q, want %q", gateway, server.URL)
	}

	// Invalid discovery is reported.
	badServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{}`))
	}))
	defer badServer.Close()
	if _, err := LoadRadiusOAuthDiscovery(context.Background(), badServer.URL); err == nil ||
		!strings.Contains(err.Error(), "Invalid Radius OAuth config from") {
		t.Fatalf("err = %v", err)
	}
}

func TestRadiusOAuthErrorParsing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusBadRequest)
		_, _ = writer.Write([]byte(`{"error":"invalid_grant","error_description":"expired"}`))
	}))
	defer server.Close()

	_, err := RequestRadiusOAuthToken(context.Background(), server.URL, map[string]string{"grant_type": "refresh_token"})
	if err == nil || err.Error() != "Radius OAuth token request failed: invalid_grant: expired" {
		t.Fatalf("err = %v", err)
	}
	coded, ok := errors.AsType[*radiusOAuthResponseError](err)
	if !ok || coded.Status != 400 || coded.OAuthError != "invalid_grant" {
		t.Fatalf("coded = %+v", coded)
	}

	// A non-JSON body becomes the description.
	plainServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusBadGateway)
		_, _ = writer.Write([]byte("upstream down"))
	}))
	defer plainServer.Close()
	_, err = RequestRadiusOAuthToken(context.Background(), plainServer.URL, map[string]string{})
	if err == nil || err.Error() != "Radius OAuth token request failed: upstream down" {
		t.Fatalf("err = %v", err)
	}

	// Raw whitespace response text is truthy upstream and is preserved.
	spaceServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusBadGateway)
		_, _ = writer.Write([]byte("  "))
	}))
	defer spaceServer.Close()
	_, err = RequestRadiusOAuthToken(context.Background(), spaceServer.URL, map[string]string{})
	if err == nil || err.Error() != "Radius OAuth token request failed:   " {
		t.Fatalf("whitespace response error = %q", err)
	}

	// A response without a body reports the status.
	emptyServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
	}))
	defer emptyServer.Close()
	_, err = RequestRadiusOAuthToken(context.Background(), emptyServer.URL, map[string]string{})
	if err == nil || err.Error() != "Radius OAuth token request failed: 401" {
		t.Fatalf("err = %v", err)
	}
}

func TestRadiusDeviceCodeLogin(t *testing.T) {
	fastDeviceCodeFlows(t)
	polls := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1/oauth/device":
			form := readForm(t, request)
			if form.Get("client_id") != RadiusOAuthClientID || form.Get("scope") != RadiusOAuthScope {
				t.Errorf("form = %v", form)
			}
			_, _ = writer.Write([]byte(`{"device_code":"dev","user_code":"CODE","verification_uri":"https://gw.example/device","verification_uri_complete":"https://gw.example/device?code=CODE","expires_in":600,"interval":1}`))
		case "/v1/oauth/token":
			polls++
			if polls == 1 {
				writer.WriteHeader(http.StatusBadRequest)
				_, _ = writer.Write([]byte(`{"error":"authorization_pending"}`))
				return
			}
			_, _ = writer.Write([]byte(`{"access_token":"access","refresh_token":"refresh","expires_in":60}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	var notified []AuthEvent
	credential, err := LoginRadiusWithDeviceCode(&AuthInteraction{
		Ctx:    context.Background(),
		Notify: func(event AuthEvent) { notified = append(notified, event) },
	}, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if credential.Access != "access" {
		t.Fatalf("credential = %+v", credential)
	}
	if len(notified) != 1 || notified[0].Type != AuthEventDeviceCode || notified[0].UserCode != "CODE" ||
		notified[0].VerificationURI != "https://gw.example/device" ||
		notified[0].VerificationURIComplete != "https://gw.example/device?code=CODE" || notified[0].IntervalSeconds != 1 {
		t.Fatalf("notified = %+v", notified)
	}

	// Failure codes map to upstream's messages.
	for _, testCase := range []struct{ code, want string }{
		{"expired_token", "Device authorization expired."},
		{"access_denied", "Device authorization was denied."},
	} {
		failServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			if request.URL.Path == "/v1/oauth/device" {
				_, _ = writer.Write([]byte(`{"device_code":"d","user_code":"u","verification_uri":"https://gw/device","expires_in":60,"interval":1}`))
				return
			}
			writer.WriteHeader(http.StatusBadRequest)
			_, _ = writer.Write([]byte(`{"error":"` + testCase.code + `"}`))
		}))
		_, err := LoginRadiusWithDeviceCode(&AuthInteraction{Ctx: context.Background()}, failServer.URL)
		failServer.Close()
		if err == nil || err.Error() != testCase.want {
			t.Errorf("%s: err = %v", testCase.code, err)
		}
	}

	// A device response missing fields is reported.
	missingServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_code":"d"}`))
	}))
	defer missingServer.Close()
	if _, err := RequestRadiusDeviceAuthorization(context.Background(), missingServer.URL); err == nil ||
		err.Error() != "Radius OAuth device authorization response is missing required fields" {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateRadiusOAuthDefinition(t *testing.T) {
	auth := CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: "radius.pi.dev/"})
	if auth.Name != "Radius" {
		t.Fatalf("auth = %+v", auth)
	}
	// An unknown sign-in method is reported.
	_, err := auth.Login(&AuthInteraction{
		Ctx:    context.Background(),
		Prompt: func(AuthPrompt) (string, error) { return "other", nil },
	})
	if err == nil || err.Error() != "Unknown Radius sign-in method: other" {
		t.Fatalf("err = %v", err)
	}
	// An empty answer is unknown too: radius.ts (b4afdddf) routes to the browser
	// only when loginMethod === "browser", so "" reaches the throw instead of
	// starting the discovery request and the loopback server.
	offline := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusNotFound)
	}))
	defer offline.Close()
	_, err = CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: offline.URL}).Login(&AuthInteraction{
		Ctx:    context.Background(),
		Prompt: func(AuthPrompt) (string, error) { return "", nil },
	})
	if err == nil || err.Error() != "Unknown Radius sign-in method: " {
		t.Fatalf("empty method err = %v", err)
	}
	modelAuth, err := auth.ToAuth(&OAuthCredential{Access: "access"})
	if err != nil || modelAuth.APIKey != "access" {
		t.Fatalf("model auth = %+v err = %v", modelAuth, err)
	}
	if _, err := auth.ToAuth(nil); err == nil {
		t.Fatal("nil credentials must be rejected")
	}
	if _, err := auth.Refresh(context.Background(), nil); err == nil {
		t.Fatal("nil credentials must be rejected on refresh")
	}
}

func nowMillisApprox() int64 { return time.Now().UnixMilli() }

// pi v1.5.0 radius.ts routes the discovery authorization endpoint and the
// device verification URI through trustedHttpUrl: both are opened with the
// platform handler, which would also launch a file: or custom-scheme URL.
func TestRadiusOAuthRejectsUntrustedURLs(t *testing.T) {
	discoveryServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"authorizationEndpoint":"file:///etc/passwd"}`))
	}))
	defer discoveryServer.Close()
	if _, err := LoadRadiusOAuthDiscovery(context.Background(), discoveryServer.URL); err == nil ||
		!strings.Contains(err.Error(), "Invalid Radius OAuth config") {
		t.Fatalf("file: endpoint err = %v", err)
	}

	deviceServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_code":"device","user_code":"user","verification_uri":"javascript:alert(1)","expires_in":600}`))
	}))
	defer deviceServer.Close()
	if _, err := RequestRadiusDeviceAuthorization(context.Background(), deviceServer.URL); err == nil ||
		!strings.Contains(err.Error(), "Untrusted verification_uri") {
		t.Fatalf("javascript: verification err = %v", err)
	}

	// Controls: an http endpoint and verification URI are accepted, normalized.
	accepting := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1/oauth":
			_, _ = writer.Write([]byte(`{"authorizationEndpoint":"http://auth.example/authorize"}`))
		case "/v1/oauth/device":
			_, _ = writer.Write([]byte(`{"device_code":"device","user_code":"user","verification_uri":"http://auth.example/device","verification_uri_complete":"http://auth.example/device?code=user","expires_in":600}`))
		}
	}))
	defer accepting.Close()
	if discovery, err := LoadRadiusOAuthDiscovery(context.Background(), accepting.URL); err != nil || discovery.AuthorizationEndpoint != "http://auth.example/authorize" {
		t.Fatalf("http endpoint = %+v err = %v", discovery, err)
	}
	if device, err := RequestRadiusDeviceAuthorization(context.Background(), accepting.URL); err != nil ||
		device.VerificationURI != "http://auth.example/device" ||
		device.VerificationURIComplete != "http://auth.example/device?code=user" {
		t.Fatalf("http verification = %+v err = %v", device, err)
	}
	untrustedComplete := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_code":"device","user_code":"user","verification_uri":"https://auth.example/device","verification_uri_complete":"javascript:alert(2)","expires_in":600}`))
	}))
	defer untrustedComplete.Close()
	if device, err := RequestRadiusDeviceAuthorization(context.Background(), untrustedComplete.URL); err != nil ||
		device.VerificationURI != "https://auth.example/device" || device.VerificationURIComplete != "" {
		t.Fatalf("untrusted complete uri = %+v err = %v, want it omitted", device, err)
	}
}

// A 400 is an error even when the body parses: the status check comes first
// (radius.ts loadOAuthDiscovery).
func TestRadiusDiscoveryRejectsABadRequestWithAValidBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"issuer":"https://x"}`))
	}))
	defer server.Close()
	discovery, err := LoadRadiusOAuthDiscovery(context.Background(), server.URL+"/")
	if err == nil || discovery != nil {
		t.Fatalf("discovery = %+v, err = %v; want the status error", discovery, err)
	}
	if !strings.Contains(err.Error(), "400") {
		t.Fatalf("error = %v, want the status", err)
	}
}

// A cancelled context during the token request reports the cancellation, not a
// transport error (radius.ts requestOAuthToken's ctx check).
func TestRadiusTokenRequestReportsCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := RequestRadiusOAuthToken(ctx, server.URL+"/", map[string]string{"grant_type": "device_code"})
	if err == nil || !strings.Contains(err.Error(), "Login cancelled") {
		t.Fatalf("err = %v, want Login cancelled", err)
	}
}

// A token response without a scope yields no scope entry in the credential
// (radius.ts requestOAuthToken's `if (payload.scope)`).
func TestRadiusTokenWithoutScopeKeepsNoScopeEntry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"a","refresh_token":"r","expires_in":3600}`))
	}))
	defer server.Close()
	credential, err := RequestRadiusOAuthToken(context.Background(), server.URL+"/", map[string]string{"grant_type": "device_code"})
	if err != nil {
		t.Fatal(err)
	}
	if credential == nil || credential.Access != "a" {
		t.Fatalf("credential = %+v", credential)
	}
	if _, present := credential.Extra["scope"]; present {
		t.Fatalf("credential carries an empty scope: %+v", credential.Extra)
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/radius.ts readOAuthResponseError
// parses the body with JSON.parse and reads `data.error` inside try/catch:
// only JSON null throws (falling back to the raw text), while arrays and
// primitives leave the detail empty and overflowed numbers still parse.
func TestRadiusOAuthErrorParsingNonObjectAndOverflowJSON(t *testing.T) {
	for _, testCase := range []struct {
		name string
		body string
		want string
	}{
		{"null", "null", "Radius OAuth token request failed: null"},
		{"array", "[]", "Radius OAuth token request failed: 400"},
		{"string", `"oops"`, "Radius OAuth token request failed: 400"},
		{"number", "7", "Radius OAuth token request failed: 400"},
		{"overflow with error", `{"error":"invalid_grant","x":1e400,"error_description":"expired"}`, "Radius OAuth token request failed: invalid_grant: expired"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.WriteHeader(http.StatusBadRequest)
				_, _ = writer.Write([]byte(testCase.body))
			}))
			defer server.Close()
			_, err := RequestRadiusOAuthToken(context.Background(), server.URL, map[string]string{})
			if err == nil || err.Error() != testCase.want {
				t.Fatalf("err = %v, want %q", err, testCase.want)
			}
		})
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/callback-server.ts finish on the
// error query rejects wait with `${providerName} authorization failed: ${description}`,
// and radius.ts loginWithBrowser propagates that rejection. Settling with no
// error turned a provider denial into "OAuth callback did not complete.".
func TestRadiusCallbackServerDenialRejectsWait(t *testing.T) {
	useFreeOAuthCallbackPort(t)
	server := StartRadiusCallbackServer(context.Background(), "state", nil)
	defer server.Close()
	if server.unavailable {
		t.Skip("the callback port could not be bound")
	}
	response, err := http.Get(radiusRedirectURI() + "?error=access_denied&error_description=User%20refused&state=state")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", response.StatusCode)
	}
	_, waitErr := server.Wait()
	if waitErr == nil || waitErr.Error() != "Radius authorization failed: User refused" {
		t.Fatalf("Wait error = %v, want Radius authorization failed: User refused", waitErr)
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/radius.ts reads token and
// device responses with response.json() (JSON.parse), so an out-of-range
// number becomes Infinity instead of discarding the document (D840). The
// token's expired lifetime saturates as D304 records.
func TestRadiusOAuthResponsesTolerateOutOfRangeNumbers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1/oauth/token":
			_, _ = writer.Write([]byte(`{"access_token":"access-1","refresh_token":"refresh-2","expires_in":1e400,"scope":"gateway"}`))
		case "/v1/oauth/device":
			_, _ = writer.Write([]byte(`{"device_code":"device","user_code":"user","verification_uri":"https://gw.example/device","expires_in":600,"x_quota":1e400}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	credential, err := RequestRadiusOAuthToken(context.Background(), server.URL, map[string]string{"grant_type": "refresh_token"})
	if err != nil {
		t.Fatalf("token response with an out-of-range expires_in: %v", err)
	}
	if credential.Access != "access-1" || credential.Expires != math.MaxInt64 {
		t.Fatalf("credential = %+v, want access-1 with a saturated expiry", credential)
	}
	device, err := RequestRadiusDeviceAuthorization(context.Background(), server.URL)
	if err != nil {
		t.Fatalf("device response with an out-of-range unread field: %v", err)
	}
	if device.DeviceCode != "device" || device.ExpiresIn != 600 || device.VerificationURI != "https://gw.example/device" {
		t.Fatalf("device = %+v", device)
	}
}

// Reference: pi v1.11.0 a777bd5ff providers/radius-config.ts
// assertRadiusCredentialGateway and auth/oauth/radius.ts: a credential records
// its gateway origin and another gateway refuses it without sending its tokens.
func TestRadiusCredentialGatewayBinding(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mu.Lock()
		paths = append(paths, request.URL.Path)
		mu.Unlock()
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600}`))
	}))
	defer server.Close()
	oauth := CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: server.URL + "/"})
	wrong := &OAuthCredential{
		Access: "secret-access", Refresh: "secret-refresh", Expires: nowMillisApprox() + 60_000,
	}
	wrong.Extra = map[string]json.RawMessage{RadiusCredentialGatewayKey: json.RawMessage(`"https://other-radius.example"`)}
	wantErr := "This Radius sign-in is from https://other-radius.example, not " + server.URL + ". Sign in to Radius again."
	if _, err := oauth.Refresh(context.Background(), wrong); err == nil || err.Error() != wantErr {
		t.Fatalf("Refresh err = %v, want %q", err, wantErr)
	}
	if _, err := oauth.ToAuth(wrong); err == nil || err.Error() != wantErr || strings.Contains(err.Error(), "secret") {
		t.Fatalf("ToAuth err = %v, want %q", err, wantErr)
	}
	mu.Lock()
	seen := append([]string(nil), paths...)
	mu.Unlock()
	if len(seen) != 0 {
		t.Fatalf("wrong-gateway credential reached the gateway: %v", seen)
	}

	legacy := &OAuthCredential{Access: "old-access", Refresh: "old-refresh", Expires: 0}
	modelAuth, err := oauth.ToAuth(legacy)
	if err != nil || modelAuth.APIKey != "old-access" {
		t.Fatalf("legacy ToAuth = %+v, %v", modelAuth, err)
	}
	refreshed, err := oauth.Refresh(context.Background(), legacy)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Access != "new-access" || refreshed.Refresh != "new-refresh" {
		t.Fatalf("refreshed = %+v", refreshed)
	}
	var recorded string
	_ = json.Unmarshal(refreshed.Extra[RadiusCredentialGatewayKey], &recorded)
	if recorded != server.URL {
		t.Fatalf("refreshed gateway = %q, want %q", recorded, server.URL)
	}
}

// Reference: pi v1.11.0 a777bd5ff providers/radius.ts and models-store.ts:
// the provider records the gateway origin with a fetched catalog, restores
// only the same gateway's catalog, and refuses another gateway's credential.
func TestRadiusProviderCatalogSourceAndGatewayRefusal(t *testing.T) {
	var requests atomic.Int64
	gatewayA := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"baseUrl":"https://radius-a.example/v1","models":[{"id":"balanced","name":"Balanced","reasoning":false,"input":["text"],"cost":{"input":1,"output":2},"contextWindow":1000,"maxTokens":100}]}`))
	}))
	defer gatewayA.Close()
	ctx := context.Background()

	t.Run("records and restores only the same gateway catalog", func(t *testing.T) {
		store := NewInMemoryModelsStore()
		credentials := NewInMemoryCredentialStore()
		if _, err := credentials.Modify(ctx, "radius", func(*Credential) (*Credential, error) {
			return &Credential{Type: CredentialAPIKey, APIKey: &ApiKeyCredential{Key: "radius-key"}}, nil
		}); err != nil {
			t.Fatal(err)
		}
		atA := CreateModels(&CreateModelsOptions{Credentials: credentials, ModelsStore: store})
		atA.SetProvider(RadiusProvider(RadiusProviderOptions{Gateway: gatewayA.URL + "/"}))
		result := atA.Refresh(&ModelsRefreshOptions{Providers: []string{"radius"}})
		if result.Aborted || len(result.Errors) != 0 {
			t.Fatalf("refresh A = %+v", result)
		}
		entry, err := store.Read(ctx, "radius")
		if err != nil || entry == nil {
			t.Fatalf("stored entry = %+v err = %v", entry, err)
		}
		if entry.Source != gatewayA.URL {
			t.Fatalf("stored source = %q, want %q", entry.Source, gatewayA.URL)
		}

		atB := CreateModels(&CreateModelsOptions{Credentials: credentials, ModelsStore: store})
		atB.SetProvider(RadiusProvider(RadiusProviderOptions{Gateway: "https://radius-b.example"}))
		allowNetwork := false
		if result := atB.Refresh(&ModelsRefreshOptions{Providers: []string{"radius"}, AllowNetwork: &allowNetwork}); result.Aborted || len(result.Errors) != 0 {
			t.Fatalf("offline refresh B = %+v", result)
		}
		if got := atB.GetProvider("radius").GetAllModels(); len(got) != 0 {
			t.Fatalf("gateway B restored gateway A's catalog: %+v", got)
		}

		atAAgain := CreateModels(&CreateModelsOptions{Credentials: credentials, ModelsStore: store})
		atAAgain.SetProvider(RadiusProvider(RadiusProviderOptions{Gateway: gatewayA.URL}))
		if result := atAAgain.Refresh(&ModelsRefreshOptions{Providers: []string{"radius"}, AllowNetwork: &allowNetwork}); result.Aborted || len(result.Errors) != 0 {
			t.Fatalf("offline refresh A = %+v", result)
		}
		models := atAAgain.GetProvider("radius").GetModels()
		if len(models) != 1 || models[0].ID != "balanced" {
			t.Fatalf("gateway A models = %+v", models)
		}
	})

	t.Run("discards a catalog cached without its gateway", func(t *testing.T) {
		store := NewInMemoryModelsStore()
		if err := store.Write(ctx, "radius", &ModelsStoreEntry{Models: []*Model{{
			ID: "old", Provider: "radius", API: APIPiMessages, BaseURL: "https://radius.example/v1",
		}}}); err != nil {
			t.Fatal(err)
		}
		models := CreateModels(&CreateModelsOptions{ModelsStore: store})
		models.SetProvider(RadiusProvider(RadiusProviderOptions{Gateway: "https://radius.example"}))
		allowNetwork := false
		if result := models.Refresh(&ModelsRefreshOptions{Providers: []string{"radius"}, AllowNetwork: &allowNetwork}); result.Aborted || len(result.Errors) != 0 {
			t.Fatalf("refresh = %+v", result)
		}
		if got := models.GetProvider("radius").GetAllModels(); len(got) != 0 {
			t.Fatalf("unmarked catalog restored: %+v", got)
		}
	})

	t.Run("refuses a catalog refresh with another gateway credential", func(t *testing.T) {
		before := requests.Load()
		credentials := NewInMemoryCredentialStore()
		if _, err := credentials.Modify(ctx, "radius", func(*Credential) (*Credential, error) {
			oauth := &OAuthCredential{Access: "secret-access", Refresh: "secret-refresh", Expires: nowMillisApprox() + 60*60_000}
			oauth.Extra = map[string]json.RawMessage{RadiusCredentialGatewayKey: json.RawMessage(`"https://other-radius.example"`)}
			return &Credential{Type: CredentialOAuth, OAuth: oauth}, nil
		}); err != nil {
			t.Fatal(err)
		}
		models := CreateModels(&CreateModelsOptions{Credentials: credentials, ModelsStore: NewInMemoryModelsStore()})
		models.SetProvider(RadiusProvider(RadiusProviderOptions{Gateway: gatewayA.URL}))
		result := models.Refresh(&ModelsRefreshOptions{Providers: []string{"radius"}})
		refreshErr := result.Errors["radius"]
		modelsErr, ok := errors.AsType[*ModelsError](refreshErr)
		if !ok || modelsErr.Code != ErrCodeOAuth {
			t.Fatalf("refresh error = %#v, want ModelsError oauth", refreshErr)
		}
		if !strings.Contains(modelsErr.Message, "Sign in to Radius again") || strings.Contains(modelsErr.Message, "secret") {
			t.Fatalf("refresh error message = %q", modelsErr.Message)
		}
		if requests.Load() != before {
			t.Fatalf("gateway fetch count changed from %d to %d", before, requests.Load())
		}
	})
}

// Reference: pi v1.11.0 72e6db45a packages/ai/test/radius-provider.test.ts:
// a credential from before the ModelsStore carries its catalog in
// gatewayConfig with no gateway, so nothing restores offline; the first online
// refresh stores the catalog with its gateway.
func TestRadiusProviderDiscardsLegacyCredentialCatalog(t *testing.T) {
	var fetches muCounter
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/config" {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		fetches.inc()
		if request.Header.Get("authorization") != "Bearer legacy-access" {
			t.Errorf("authorization = %q", request.Header.Get("authorization"))
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"baseUrl":"https://radius.example/v1","models":[{"id":"balanced","name":"Balanced","reasoning":false,"input":["text"],"cost":{"input":1,"output":2},"contextWindow":1000,"maxTokens":100}]}`))
	}))
	defer server.Close()
	ctx := context.Background()
	credentials := NewInMemoryCredentialStore()
	configJSON := json.RawMessage(`{"baseUrl":"https://radius.example/v1","models":[{"id":"legacy","name":"Legacy","reasoning":false,"input":["text"],"cost":{"input":1,"output":2},"contextWindow":1000,"maxTokens":100}]}`)
	if _, err := credentials.Modify(ctx, "radius", func(*Credential) (*Credential, error) {
		legacy := &OAuthCredential{Access: "legacy-access", Refresh: "legacy-refresh", Expires: nowMillisApprox() + 60*60_000}
		legacy.Extra = map[string]json.RawMessage{RadiusCredentialConfigKey: configJSON}
		return &Credential{Type: CredentialOAuth, OAuth: legacy}, nil
	}); err != nil {
		t.Fatal(err)
	}
	store := NewInMemoryModelsStore()
	models := CreateModels(&CreateModelsOptions{Credentials: credentials, ModelsStore: store})
	models.SetProvider(RadiusProvider(RadiusProviderOptions{Gateway: server.URL}))
	allowNetwork := false
	if result := models.Refresh(&ModelsRefreshOptions{Providers: []string{"radius"}, AllowNetwork: &allowNetwork}); result.Aborted || len(result.Errors) != 0 {
		t.Fatalf("offline refresh = %+v", result)
	}
	if got := models.GetProvider("radius").GetAllModels(); len(got) != 0 {
		t.Fatalf("legacy catalog restored offline: %+v", got)
	}
	if entry, err := store.Read(ctx, "radius"); err != nil || entry != nil {
		t.Fatalf("offline store entry = %+v err = %v", entry, err)
	}
	result := models.Refresh(&ModelsRefreshOptions{Providers: []string{"radius"}})
	if result.Aborted || len(result.Errors) != 0 {
		t.Fatalf("online refresh = %+v", result)
	}
	got := models.GetProvider("radius").GetModels()
	if len(got) != 1 || got[0].ID != "balanced" {
		t.Fatalf("models = %+v", got)
	}
	entry, err := store.Read(ctx, "radius")
	if err != nil || entry == nil || entry.Source != server.URL {
		t.Fatalf("stored entry = %+v err = %v", entry, err)
	}
	if fetches.get() != 1 {
		t.Fatalf("fetches = %d, want 1", fetches.get())
	}
}

type muCounter struct {
	mu sync.Mutex
	n  int
}

func (c *muCounter) inc() {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
}

func (c *muCounter) get() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}
