package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
)

type flowRequest struct {
	URL           string `json:"url"`
	Method        string `json:"method"`
	ContentType   string `json:"contentType"`
	Authorization string `json:"authorization"`
	Body          string `json:"body"`
}

type flowFixture struct {
	Registration map[string]struct {
		Input struct {
			ClientMetadata OAuthClientMetadata `json:"clientMetadata"`
			Scope          *string             `json:"scope"`
		} `json:"input"`
		Request flowRequest `json:"request"`
	} `json:"registration"`
	Authorization map[string]struct {
		Input struct {
			ClientInformation OAuthClientInformation       `json:"clientInformation"`
			RedirectURL       string                       `json:"redirectUrl"`
			Scope             *string                      `json:"scope"`
			State             *string                      `json:"state"`
			Resource          *string                      `json:"resource"`
			Metadata          *AuthorizationServerMetadata `json:"metadata"`
		} `json:"input"`
		AuthorizationURL string `json:"authorizationUrl"`
		VerifierLength   int    `json:"verifierLength"`
	} `json:"authorization"`
	Tokens map[string]struct {
		Input struct {
			Kind              string                       `json:"kind"`
			ClientInformation OAuthClientInformation       `json:"clientInformation"`
			Code              string                       `json:"code"`
			CodeVerifier      string                       `json:"codeVerifier"`
			RedirectURL       string                       `json:"redirectUrl"`
			RefreshToken      string                       `json:"refreshToken"`
			Metadata          *AuthorizationServerMetadata `json:"metadata"`
			Resource          *string                      `json:"resource"`
		} `json:"input"`
		Request flowRequest `json:"request"`
	} `json:"tokens"`
}

// loadFlowFixture reads the source-generated pinned request fixtures.
// Regenerate with
// node mcp/oauth/testdata/flow/generate.mjs ./pi > mcp/oauth/testdata/flow/golden.json
func loadFlowFixture(t *testing.T) flowFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/flow/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture flowFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Registration) == 0 || len(fixture.Authorization) == 0 || len(fixture.Tokens) == 0 {
		t.Fatal("fixture is empty")
	}
	return fixture
}

// capturingFetch records the request and answers with responseBody.
func capturingFetch(t *testing.T, requests *[]flowRequest, responseBody string) McpFetch {
	t.Helper()
	return func(_ context.Context, request *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatal(err)
		}
		*requests = append(*requests, flowRequest{
			URL:           request.URL.String(),
			Method:        request.Method,
			ContentType:   request.Header.Get("Content-Type"),
			Authorization: request.Header.Get("Authorization"),
			Body:          string(body),
		})
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(responseBody)),
			Header:     make(http.Header),
		}, nil
	}
}

func compareFlowRequest(t *testing.T, expected flowRequest, got flowRequest) {
	t.Helper()
	if got != expected {
		t.Errorf("request = %+v, want %+v", got, expected)
	}
}

// TestOAuthRegistrationRequestMatchesUpstream pins the dynamic-registration
// body: reference member order, application_type in place and a truthy scope.
func TestOAuthRegistrationRequestMatchesUpstream(t *testing.T) {
	fixture := loadFlowFixture(t)
	for name, test := range fixture.Registration {
		t.Run(name, func(t *testing.T) {
			var requests []flowRequest
			fetch := capturingFetch(t, &requests, `{"client_id":"cid","redirect_uris":["http://127.0.0.1:33418/callback"]}`)
			_, err := RegisterClient(context.Background(), "https://auth.example.com", RegisterClientOptions{
				ClientMetadata: test.Input.ClientMetadata,
				Scope:          test.Input.Scope,
				Fetch:          fetch,
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(requests) != 1 {
				t.Fatalf("requests = %d, want 1", len(requests))
			}
			compareFlowRequest(t, test.Request, requests[0])
		})
	}
}

// pi v1.10.0 23b38e60d flow.ts:215,259,181 fetch and open a `URL`, so every
// request and the authorization URL carry the WHATWG serialization: the host is
// lowercased and normalized and the scheme's default port dropped. The port built
// them from `url.URL.String()`, so a document spelling such as
// `HTTPS://AUTH.EXAMPLE:443` reached the wire, and the browser, unchanged.
func TestOAuthFlowURLsUseTheWHATWGSerialization(t *testing.T) {
	metadata := &AuthorizationServerMetadata{
		TokenEndpoint:          "HTTPS://AUTH.EXAMPLE:443/token",
		RegistrationEndpoint:   ptrTo("HTTPS://AUTH.EXAMPLE:443/register"),
		AuthorizationEndpoint:  "HTTPS://AUTH.EXAMPLE:443/authorize",
		ResponseTypesSupported: []string{"code"},
	}
	t.Run("token", func(t *testing.T) {
		var requests []flowRequest
		fetch := capturingFetch(t, &requests, `{"access_token":"at","token_type":"Bearer"}`)
		if _, err := ExchangeAuthorizationCode(context.Background(), "https://auth.example", ExchangeOptions{
			TokenRequestOptions: TokenRequestOptions{
				Metadata:          metadata,
				ClientInformation: &OAuthClientInformationFull{OAuthClientInformation: OAuthClientInformation{ClientID: "cid"}},
				Fetch:             fetch,
			},
			Code: "c", CodeVerifier: "v", RedirectURL: "http://127.0.0.1/cb",
		}); err != nil {
			t.Fatal(err)
		}
		if len(requests) != 1 || requests[0].URL != "https://auth.example/token" {
			t.Fatalf("token request URL = %v, want https://auth.example/token", requests)
		}
	})
	t.Run("registration", func(t *testing.T) {
		var requests []flowRequest
		fetch := capturingFetch(t, &requests, `{"client_id":"cid"}`)
		if _, err := RegisterClient(context.Background(), "https://auth.example", RegisterClientOptions{
			Metadata:       metadata,
			ClientMetadata: OAuthClientMetadata{RedirectURIs: []string{"http://127.0.0.1/cb"}},
			Fetch:          fetch,
		}); err != nil {
			t.Fatal(err)
		}
		if len(requests) != 1 || requests[0].URL != "https://auth.example/register" {
			t.Fatalf("registration request URL = %v, want https://auth.example/register", requests)
		}
	})
	t.Run("authorization", func(t *testing.T) {
		draft, err := StartAuthorization("https://auth.example", StartAuthorizationOptions{
			Metadata:          metadata,
			ClientInformation: &OAuthClientInformation{ClientID: "cid"},
			RedirectURL:       "http://127.0.0.1/cb",
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(draft.AuthorizationURL, "https://auth.example/authorize?") {
			t.Errorf("authorization URL = %q, want the https://auth.example/authorize prefix", draft.AuthorizationURL)
		}
	})
}

func ptrTo(value string) *string { return &value }

var challengePattern = regexp.MustCompile(`code_challenge=[^&]+`)

// TestOAuthAuthorizationURLMatchesUpstream pins the authorization query's
// assignment order and form escaping (the random challenge is masked).
func TestOAuthAuthorizationURLMatchesUpstream(t *testing.T) {
	fixture := loadFlowFixture(t)
	for name, test := range fixture.Authorization {
		t.Run(name, func(t *testing.T) {
			draft, err := StartAuthorization("https://auth.example.com", StartAuthorizationOptions{
				ClientInformation: &test.Input.ClientInformation,
				RedirectURL:       test.Input.RedirectURL,
				Scope:             test.Input.Scope,
				State:             test.Input.State,
				Resource:          test.Input.Resource,
				Metadata:          test.Input.Metadata,
			})
			if err != nil {
				t.Fatal(err)
			}
			got := challengePattern.ReplaceAllString(draft.AuthorizationURL, "code_challenge=<x>")
			if got != test.AuthorizationURL {
				t.Errorf("authorization URL = %q, want %q", got, test.AuthorizationURL)
			}
			if len(draft.CodeVerifier) != test.VerifierLength {
				t.Errorf("verifier length = %d, want %d", len(draft.CodeVerifier), test.VerifierLength)
			}
		})
	}
}

// TestOAuthTokenRequestMatchesUpstream pins the token form body order and
// client authentication.
func TestOAuthTokenRequestMatchesUpstream(t *testing.T) {
	fixture := loadFlowFixture(t)
	for name, test := range fixture.Tokens {
		t.Run(name, func(t *testing.T) {
			var requests []flowRequest
			fetch := capturingFetch(t, &requests, `{"access_token":"at","token_type":"Bearer","expires_in":3600}`)
			options := TokenRequestOptions{
				Metadata:          test.Input.Metadata,
				ClientInformation: &OAuthClientInformationFull{OAuthClientInformation: test.Input.ClientInformation},
				Resource:          test.Input.Resource,
				Fetch:             fetch,
			}
			var err error
			if test.Input.Kind == "exchange" {
				_, err = ExchangeAuthorizationCode(context.Background(), "https://auth.example.com", ExchangeOptions{
					TokenRequestOptions: options,
					Code:                test.Input.Code,
					CodeVerifier:        test.Input.CodeVerifier,
					RedirectURL:         test.Input.RedirectURL,
				})
			} else {
				_, err = RefreshAuthorization(context.Background(), "https://auth.example.com", RefreshOptions{
					TokenRequestOptions: options,
					RefreshToken:        test.Input.RefreshToken,
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(requests) != 1 {
				t.Fatalf("requests = %d, want 1", len(requests))
			}
			compareFlowRequest(t, test.Request, requests[0])
		})
	}
}

var _ = fmt.Sprintf

// pi v1.5.2 (9ffd27cf) packages/mcp/src/oauth/flow.ts startAuthorization
// rejects an authorization endpoint that is not http(s): callers open the URL
// with the platform handler, which also launches files and custom protocols.
// parseAuthorizationServerMetadata already filters those endpoints, but the
// exported StartAuthorization also takes hand-built metadata.
func TestStartAuthorizationRejectsNonHTTPEndpoint(t *testing.T) {
	for _, endpoint := range []string{"file://attacker.example/share/x.exe", "search-ms:query=x", "ms-msdt:/id"} {
		t.Run(endpoint, func(t *testing.T) {
			metadata := &AuthorizationServerMetadata{
				Issuer:                 "https://auth.example.com",
				AuthorizationEndpoint:  endpoint,
				TokenEndpoint:          "https://auth.example.com/token",
				ResponseTypesSupported: []string{"code"},
			}
			_, err := StartAuthorization("https://auth.example.com", StartAuthorizationOptions{
				Metadata:          metadata,
				ClientInformation: &OAuthClientInformation{ClientID: "client"},
				RedirectURL:       "http://127.0.0.1:33418/callback",
			})
			if err == nil {
				t.Fatalf("StartAuthorization accepted %q", endpoint)
			}
			if !strings.Contains(err.Error(), "Invalid authorization endpoint") {
				t.Fatalf("error = %v, want an invalid authorization endpoint error", err)
			}
		})
	}
	// Control: plain HTTP is allowed, as upstream's isHttpUrl accepts it.
	metadata := &AuthorizationServerMetadata{
		Issuer:                 "https://auth.example.com",
		AuthorizationEndpoint:  "http://auth.example.com/authorize",
		TokenEndpoint:          "https://auth.example.com/token",
		ResponseTypesSupported: []string{"code"},
	}
	draft, err := StartAuthorization("https://auth.example.com", StartAuthorizationOptions{
		Metadata:          metadata,
		ClientInformation: &OAuthClientInformation{ClientID: "client"},
		RedirectURL:       "http://127.0.0.1:33418/callback",
	})
	if err != nil {
		t.Fatalf("http endpoint rejected: %v", err)
	}
	if !strings.HasPrefix(draft.AuthorizationURL, "http://auth.example.com/authorize?") {
		t.Fatalf("authorization URL = %q", draft.AuthorizationURL)
	}
}
