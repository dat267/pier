package oauth

import (
	"context"
	"encoding/json"
	"math"
	"testing"
)

// pi v1.4.0 (4a080252), oauth/provider.ts defaults redirect_uris with ??,
// not an array-length check: an explicit [] remains empty.
func TestMcpOAuthProviderPreservesEmptyRedirectURIs(t *testing.T) {
	options := McpOAuthProviderOptions{
		ServerURL: "https://example.invalid/mcp", RedirectURL: "http://127.0.0.1/callback",
	}
	control := NewMcpOAuthProvider(options).ClientMetadata().RedirectURIs
	if len(control) != 1 || control[0] != options.RedirectURL {
		t.Fatalf("absent redirect URIs did not receive the default: %v", control)
	}
	options.ClientMetadata.RedirectURIs = []string{}
	got := NewMcpOAuthProvider(options).ClientMetadata().RedirectURIs
	if got == nil || len(got) != 0 {
		t.Fatalf("explicit empty redirect URIs were defaulted: %v", got)
	}
}

// pi v1.4.0 (4a080252), oauth/provider.ts MemoryOAuthStateStore uses
// structuredClone on both save and load, including nested discovery documents.
func TestMemoryOAuthStateStoreIsolatesDiscoveryDocuments(t *testing.T) {
	for _, mutation := range []string{"saved-input", "loaded-result"} {
		t.Run(mutation, func(t *testing.T) {
			registration := "https://auth.example.invalid/register"
			supported := true
			state := &McpOAuthState{
				ServerURL: "https://example.invalid/mcp",
				Discovery: &OAuthDiscoveryState{
					AuthorizationServerMetadata: &AuthorizationServerMetadata{
						AuthorizationEndpoint:             "https://auth.example.invalid/authorize",
						RegistrationEndpoint:              &registration,
						ResponseTypesSupported:            []string{"code"},
						ClientIDMetadataDocumentSupported: &supported,
						Extra:                             map[string]json.RawMessage{"note": json.RawMessage(`"original"`)},
					},
					ResourceMetadata: &OAuthProtectedResourceMetadata{
						Resource:             "https://example.invalid/mcp",
						AuthorizationServers: []string{"https://auth.example.invalid"},
						Extra:                map[string]json.RawMessage{"note": json.RawMessage(`"original"`)},
					},
				},
			}
			store := &MemoryOAuthStateStore{}
			if err := store.Save(context.Background(), state); err != nil {
				t.Fatal(err)
			}
			if mutation == "loaded-result" {
				var err error
				state, err = store.Load(context.Background())
				if err != nil {
					t.Fatal(err)
				}
			}
			auth := state.Discovery.AuthorizationServerMetadata
			auth.AuthorizationEndpoint = "changed"
			*auth.RegistrationEndpoint = "changed"
			auth.ResponseTypesSupported[0] = "changed"
			*auth.ClientIDMetadataDocumentSupported = false
			auth.Extra["note"][1] = 'x'
			resource := state.Discovery.ResourceMetadata
			resource.Resource = "changed"
			resource.AuthorizationServers[0] = "changed"
			resource.Extra["note"][1] = 'x'

			saved, err := store.Load(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			auth = saved.Discovery.AuthorizationServerMetadata
			if auth.AuthorizationEndpoint != "https://auth.example.invalid/authorize" ||
				*auth.RegistrationEndpoint != "https://auth.example.invalid/register" ||
				auth.ResponseTypesSupported[0] != "code" || !*auth.ClientIDMetadataDocumentSupported ||
				string(auth.Extra["note"]) != `"original"` {
				t.Error("authorization-server discovery document aliases caller-owned data")
			}
			resource = saved.Discovery.ResourceMetadata
			if resource.Resource != "https://example.invalid/mcp" ||
				resource.AuthorizationServers[0] != "https://auth.example.invalid" ||
				string(resource.Extra["note"]) != `"original"` {
				t.Error("protected-resource discovery document aliases caller-owned data")
			}
		})
	}
}

// pi v1.4.0 mcp/src/oauth/provider.ts computes Date.now() + expires_in * 1000;
// the stored int64 timestamp must preserve a far-future expiry instead of wrapping.
func TestMcpOAuthProviderSaturatesLargeTokenExpiry(t *testing.T) {
	store := &MemoryOAuthStateStore{}
	provider := NewMcpOAuthProvider(McpOAuthProviderOptions{
		ServerURL: "https://example.invalid/mcp", RedirectURL: "http://127.0.0.1/callback", Store: store,
		OnRedirect: func(context.Context, string) error { return nil },
	})
	expiresIn := float64(1e16)
	if err := provider.SaveTokens(context.Background(), &OAuthTokens{AccessToken: "token", ExpiresIn: &expiresIn}); err != nil {
		t.Fatal(err)
	}
	state, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if state.TokensExpireAt == nil || *state.TokensExpireAt != math.MaxInt64 {
		t.Fatalf("tokensExpireAt = %v, want saturated far-future expiry", state.TokensExpireAt)
	}
}

// provider.ts canonicalizes serverUrl with String(new URL(...)) before binding state.
func TestMcpOAuthProviderBindsStateToCanonicalServerURL(t *testing.T) {
	store := &MemoryOAuthStateStore{}
	options := McpOAuthProviderOptions{
		RedirectURL: "http://127.0.0.1/callback",
		Store:       store,
		OnRedirect:  func(context.Context, string) error { return nil },
	}
	options.ServerURL = "https://EXAMPLE.com:443/mcp"
	first := NewMcpOAuthProvider(options)
	if err := first.SaveTokens(context.Background(), &OAuthTokens{AccessToken: "access"}); err != nil {
		t.Fatal(err)
	}

	options.ServerURL = "https://example.com/mcp"
	second := NewMcpOAuthProvider(options)
	tokens, err := second.Tokens(context.Background())
	if err != nil || tokens == nil || tokens.AccessToken != "access" {
		t.Fatalf("tokens = %+v, err = %v; want canonical URL to share stored state", tokens, err)
	}
}

// seedingStore hands out one prepared state and records what the provider saves.
type seedingStore struct {
	state *McpOAuthState
}

func (s *seedingStore) Load(context.Context) (*McpOAuthState, error) { return s.state, nil }

func (s *seedingStore) Save(_ context.Context, state *McpOAuthState) error {
	s.state = state
	return nil
}

// pi v1.5.2 packages/mcp/src/oauth/provider.ts state() tests the stored value
// for truthiness (`if (existing)`), so a stored empty oauthState is replaced by
// a fresh one; returning "" leaves the authorization request without its CSRF
// state.
func TestStateReplacesAnEmptyStoredState(t *testing.T) {
	const serverURL = "https://mcp.example.invalid/"
	empty := ""
	store := &seedingStore{state: &McpOAuthState{ServerURL: serverURL, OAuthState: &empty}}
	provider := NewMcpOAuthProvider(McpOAuthProviderOptions{
		ServerURL:   serverURL,
		RedirectURL: "http://127.0.0.1:33418/callback",
		Store:       store,
	})
	state, err := provider.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(state) != 64 {
		t.Fatalf("state = %q, want a generated 64-character value", state)
	}
	if store.state.OAuthState == nil || *store.state.OAuthState != state {
		t.Fatalf("saved state = %v, want %q", store.state.OAuthState, state)
	}
	// Control: a stored non-empty state is reused rather than regenerated.
	again, err := provider.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if again != state {
		t.Fatalf("second state = %q, want the stored %q", again, state)
	}
}

// pi v1.10.0 23b38e60d provider.ts:126 codeVerifier() tests the stored value for
// truthiness (`if (!verifier)`), so an empty stored verifier is reported as
// missing. Returning ("", nil) let the code exchange send `code_verifier=` with
// no value, which the authorization server rejects as a PKCE failure.
func TestCodeVerifierTreatsAnEmptyStoredVerifierAsMissing(t *testing.T) {
	const serverURL = "https://mcp.example.invalid/"
	empty := ""
	store := &seedingStore{state: &McpOAuthState{ServerURL: serverURL, CodeVerifier: &empty}}
	provider := NewMcpOAuthProvider(McpOAuthProviderOptions{
		ServerURL:   serverURL,
		RedirectURL: "http://127.0.0.1:33418/callback",
		Store:       store,
	})
	if _, err := provider.CodeVerifier(context.Background()); err == nil {
		t.Fatal("CodeVerifier = nil error, want the missing-verifier error")
	}
}

// The reference keys its state with String(new URL(serverUrl)), whose WHATWG
// parser removes "." and ".." path segments. canonicalMcpServerURL must do the
// same, or two spellings of one server URL keep separate credential state.
func TestCanonicalMcpServerURLMatchesNewURL(t *testing.T) {
	for _, tc := range []struct{ server, want string }{
		{"https://example.test/mcp", "https://example.test/mcp"},
		{"https://EXAMPLE.test/mcp", "https://example.test/mcp"},
		{"https://example.test:443/mcp", "https://example.test/mcp"},
		{"http://example.test:80/mcp", "http://example.test/mcp"},
		{"https://example.test", "https://example.test/"},
		{"https://example.test:8443/mcp", "https://example.test:8443/mcp"},
		{"HTTPS://Example.Test/MCP", "https://example.test/MCP"},
		{"https://user:pass@example.test/mcp", "https://user:pass@example.test/mcp"},
		{"https://example.test/mcp?q=1", "https://example.test/mcp?q=1"},
		{"https://example.test/mcp#f", "https://example.test/mcp#f"},
		{"http://[::1]:8080/mcp", "http://[::1]:8080/mcp"},
		{"https://example.test/%7euser", "https://example.test/%7euser"},
		// `new URL` removes dot segments while it parses the path.
		{"https://example.test/a/../b", "https://example.test/b"},
		// `new URL` also normalizes the HOST: an IPv4 address in any of its
		// legacy spellings collapses to dotted-quad, a percent-encoded host is
		// decoded, and a non-ASCII host is IDNA-encoded to its A-label. All
		// three define "the same server" for the credential store, so a
		// spelling pier cannot normalize keeps separate tokens for one server
		// (D703; D543 for the path half).
		{"http://127.0.0.1:8080/mcp", "http://127.0.0.1:8080/mcp"},
		{"http://2130706433:8080/mcp", "http://127.0.0.1:8080/mcp"},
		{"http://0x7f.0.0.1:8080/mcp", "http://127.0.0.1:8080/mcp"},
		{"http://0177.0.0.1:8080/mcp", "http://127.0.0.1:8080/mcp"},
		// A zero-padded default port is the same port to WHATWG: `new URL`
		// parses the digits, sees 443, and drops it. Go keeps the spelling, so
		// Port() never equals "443" and the port survived into the credential
		// key (D848).
		{"https://example.test:0443/mcp", "https://example.test/mcp"},
		{"https://example.test:00443/mcp", "https://example.test/mcp"},
		{"http://example.test:080/mcp", "http://example.test/mcp"},
		// A non-default port is serialized as its numeric value too, so
		// zero-padded spellings key as one server like `new URL`.
		{"https://example.test:08443/mcp", "https://example.test:8443/mcp"},
		{"http://example.test:0000/mcp", "http://example.test:0/mcp"},
		// WHATWG's parse_ipv4_number accepts only decimal, `0x` hex and a
		// leading-zero octal; there is no `0o` form. `0o10` is therefore a
		// DOMAIN NAME, not the address 0.0.0.8, and `new URL` keeps it.
		// parseIPv4Part read the `0o` prefix as octal, so one server spelled
		// this way keyed the credential store under a bogus address (D847).
		{"https://0o10/mcp", "https://0o10/mcp"},
		{"https://0O10/mcp", "https://0o10/mcp"},
		{"https://1.0o10/mcp", "https://1.0o10/mcp"},
		{"https://\u00e9.example.test/", "https://xn--9ca.example.test/"},
		// An IPv6 literal is compressed to RFC 5952 form, so `[0:0:0:0:0:0:0:1]`
		// and `[::1]` are one server; a mapped address uses hex groups.
		{"http://[0:0:0:0:0:0:0:1]/", "http://[::1]/"},
		{"http://[::ffff:127.0.0.1]:443/", "http://[::ffff:7f00:1]:443/"},
		{"http://[1:2:3:4:5:6:7:8]/", "http://[1:2:3:4:5:6:7:8]/"},
		{"https://example.test/a/./b", "https://example.test/a/b"},
		{"https://example.test/a/b/../..", "https://example.test/"},
	} {
		if got := canonicalMcpServerURL(tc.server); got != tc.want {
			t.Errorf("canonicalMcpServerURL(%q) = %q, want %q (String(new URL(...)))", tc.server, got, tc.want)
		}
	}
	// An unparsable value has no `new URL` counterpart and is kept.
	if got := canonicalMcpServerURL("not a url"); got != "not a url" {
		t.Errorf("unparsable = %q, want the input", got)
	}
}
