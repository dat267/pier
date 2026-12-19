package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPersonalizeOpenRouterCatalogRejectsMalformedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	_, err := PersonalizeOpenRouterCatalog([]*Model{{ID: "m"}}, &RefreshModelsContext{
		Credential: &Credential{Type: CredentialAPIKey, APIKey: &ApiKeyCredential{Key: "key"}},
		BaseURL:    server.URL, Ctx: context.Background(),
	})
	if err == nil || err.Error() != "Invalid OpenRouter model list response" {
		t.Fatalf("error = %v, want invalid model-list response", err)
	}
}

func TestPersonalizeOpenRouterCatalogUsesEmptyPricingObject(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"m","pricing":{}}]}`))
	}))
	defer server.Close()
	model := &Model{ID: "m", Provider: "openrouter", Cost: ModelCost{ModelCostRates: ModelCostRates{Input: 3, Output: 4}}}
	result, err := PersonalizeOpenRouterCatalog([]*Model{model}, &RefreshModelsContext{
		Credential: &Credential{Type: CredentialAPIKey, APIKey: &ApiKeyCredential{Key: "key"}},
		BaseURL:    server.URL, Ctx: context.Background(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 1 || result[0].Cost.Input != 0 || result[0].Cost.Output != 0 {
		t.Fatalf("personalized empty pricing = %+v", result)
	}
}

func TestPersonalizeOpenRouterCatalogKeepsNonChatAndFallsBackOnAuthErrors(t *testing.T) {
	chat := &Model{ID: "openrouter/auto", Provider: "openrouter", ContextWindow: 1000}
	image := &Model{ID: "openrouter/image", Provider: "openrouter", Type: "image"}
	catalog := []*Model{chat, image}

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			defer server.Close()
			result, err := PersonalizeOpenRouterCatalog(catalog, &RefreshModelsContext{
				Credential: &Credential{Type: CredentialAPIKey, APIKey: &ApiKeyCredential{Key: "key"}},
				BaseURL:    server.URL, Ctx: context.Background(),
			})
			if err != nil {
				t.Fatalf("personalize: %v", err)
			}
			if len(result) != 2 || result[0] != chat || result[1] != image {
				t.Fatalf("fallback catalog = %+v", result)
			}
		})
	}
}

// D867: malformed JSON reports encoding/json's decoder error, not the
// invalid-response message used for valid JSON with the wrong shape.
func TestPersonalizeOpenRouterCatalogMalformedJSONSurfacesDecoderError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`not json`))
	}))
	defer server.Close()
	_, err := PersonalizeOpenRouterCatalog([]*Model{{ID: "m"}}, &RefreshModelsContext{
		Credential: &Credential{Type: CredentialAPIKey, APIKey: &ApiKeyCredential{Key: "key"}},
		BaseURL:    server.URL, Ctx: context.Background(),
	})
	if err == nil || !strings.Contains(err.Error(), "invalid character") || strings.Contains(err.Error(), "Invalid OpenRouter model list response") {
		t.Fatalf("err = %v", err)
	}
}

// pi v1.10.0 23b38e60d providers/openrouter.ts reads entry.top_provider,
// entry.context_length and entry.pricing lazily with JavaScript truthiness;
// only an object with a string id is required to keep the entry.
func TestPersonalizeOpenRouterCatalogReadsEntryFieldsLazily(t *testing.T) {
	cases := []struct {
		name        string
		modelID     string
		body        string
		wantLen     int
		wantCost    float64
		wantContext int64
	}{
		{name: "non-object pricing is truthy", modelID: "m", body: `{"data":[{"id":"m","pricing":5}]}`, wantLen: 1, wantCost: 0, wantContext: 1000},
		{name: "empty string id matches", modelID: "", body: `{"data":[{"id":""}]}`, wantLen: 1, wantCost: 3, wantContext: 1000},
		{name: "negative context is truthy", modelID: "m", body: `{"data":[{"id":"m","context_length":-5}]}`, wantLen: 1, wantCost: 3, wantContext: -5},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			model := &Model{ID: test.modelID, Provider: "openrouter", ContextWindow: 1000, Cost: ModelCost{ModelCostRates: ModelCostRates{Input: 3, Output: 4}}}
			result, err := PersonalizeOpenRouterCatalog([]*Model{model}, &RefreshModelsContext{
				Credential: &Credential{Type: CredentialAPIKey, APIKey: &ApiKeyCredential{Key: "key"}},
				BaseURL:    server.URL, Ctx: context.Background(),
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(result) != test.wantLen {
				t.Fatalf("models = %+v, want %d", result, test.wantLen)
			}
			if len(result) == 1 && (result[0].Cost.Input != test.wantCost || result[0].ContextWindow != test.wantContext) {
				t.Fatalf("model = cost %v context %d, want cost %v context %d", result[0].Cost.Input, result[0].ContextWindow, test.wantCost, test.wantContext)
			}
		})
	}
}
