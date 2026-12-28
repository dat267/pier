package oauth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// packages/mcp/src/oauth/flow.ts selects an explicit supported hint before
// applyClientAuthentication reports a missing client secret.
func TestSelectClientAuthMethodHonorsBasicHintWithoutSecret(t *testing.T) {
	hint := ClientAuthSecretBasic
	information := &OAuthClientInformationFull{
		ClientID:                "client",
		TokenEndpointAuthMethod: &hint,
	}
	if got := selectClientAuthMethod(information, nil); got != ClientAuthSecretBasic {
		t.Fatalf("auth method = %q; want explicit basic hint", got)
	}
	err := applyClientAuthentication(selectClientAuthMethod(information, nil), &information.OAuthClientInformation, map[string]string{}, nil)
	if err == nil || err.Error() != "client_secret_basic requires a client secret" {
		t.Fatalf("applyClientAuthentication error = %v; want missing-secret error", err)
	}
}

// packages/mcp/src/oauth/flow.ts uses truthy checks for optional URL parameters.
func TestStartAuthorizationOmitsEmptyOptionalParameters(t *testing.T) {
	empty := ""
	draft, err := StartAuthorization("https://auth.example", StartAuthorizationOptions{
		ClientInformation: &OAuthClientInformation{ClientID: "client"},
		RedirectURL:       "http://127.0.0.1/callback",
		State:             &empty,
		Scope:             &empty,
		Resource:          &empty,
	})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(draft.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"state", "scope", "resource"} {
		if parsed.Query().Has(key) {
			t.Errorf("query contains empty %q parameter", key)
		}
	}
}

// flow.ts splits scopes with JavaScript /\\s+/, which treats BOM as whitespace.
func TestStartAuthorizationRecognizesOfflineAccessAroundBOM(t *testing.T) {
	scope := "\uFEFFoffline_access"
	draft, err := StartAuthorization("https://auth.example", StartAuthorizationOptions{
		ClientInformation: &OAuthClientInformation{ClientID: "client"},
		RedirectURL:       "http://127.0.0.1/callback",
		Scope:             &scope,
	})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(draft.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Query().Get("prompt") != "consent" {
		t.Fatalf("prompt = %q; want consent", parsed.Query().Get("prompt"))
	}
}

func TestWithScopeOmitsEmptyScope(t *testing.T) {
	empty := ""
	tokens := withScope(&OAuthTokens{AccessToken: "access"}, &empty)
	if tokens.Scope != nil {
		t.Fatalf("scope = %q; want nil for an empty requested scope", *tokens.Scope)
	}
}

// secureEndpoint must treat loopback hosts case-insensitively, like the WHATWG
// URL parser's lowercased hostname: HTTP is allowed on loopback only.
//
// D767: `url.hostname` is canonicalized, so every spelling WHATWG resolves to
// a loopback address is admitted, exactly as D707 required for
// isLoopbackRedirectUri (packages/mcp/src/config.ts:230-234).
func TestSecureEndpointLoopbackIsCaseInsensitive(t *testing.T) {
	for _, value := range []string{
		"http://localhost:8080/x", "http://LOCALHOST/x", "http://127.0.0.1/x", "http://[::1]/x",
		"http://127.1/x", "http://2130706433/x", "http://0x7f.0.0.1/x", "http://0177.0.0.1/x",
		"http://127.0.0.01/x", "http://[0:0:0:0:0:0:0:1]/x", "http://loc%61lhost/x",
	} {
		if _, err := secureEndpoint(value); err != nil {
			t.Errorf("secureEndpoint(%q) = %v, want allowed", value, err)
		}
	}
	// Near-misses that must stay refused (the D707 list).
	for _, value := range []string{
		"http://example.com/x", "http://127.0.0.2/x", "http://2130706434/x", "http://0x7f.0.0.2/x",
		"http://[::2]/x", "http://[0:0:0:0:0:0:0:2]/x", "http://sub.localhost/x", "http://localhost./x",
		"http://localhost.example.com/x", "http://4294967296/x",
		// D855: a `0o` prefix is not an octal IPv4 part. WHATWG's
		// parse_ipv4_number accepts decimal, `0x` hex and bare-leading-zero
		// octal only, so it throws on the whole host and the reference never
		// reaches this check; CanonicalizeHost read `0o177.0.0.1` as
		// 127.0.0.1 and admitted plain HTTP to a host the parser rejects.
		"http://0o177.0.0.1/x", "http://0O177.0.0.1/x", "http://0o127.0.0.1/x",
		"http://0o10.0.0.1/x", "http://0o17777777777/x",
	} {
		if _, err := secureEndpoint(value); err == nil {
			t.Errorf("secureEndpoint(%q) accepted a non-loopback HTTP URL", value)
		}
	}
}

// pi v1.5.2 (b4afdddf) packages/mcp/src/oauth/flow.ts selectClientAuthMethod, each
// branch: a supported hint wins when it is one of the three known methods and the
// server lists it (or lists nothing); otherwise a secret prefers basic, then post,
// then none, and a secretless client is none unless the server only offers post.
// The fixture set in testdata/token-auth does not cross these, so the branches are
// pinned here.
func TestSelectClientAuthMethodCrossesEveryBranch(t *testing.T) {
	secret := func(value string) *string { return &value }
	hint := func(value string) *string { return &value }
	for _, tc := range []struct {
		name      string
		secret    *string
		hint      *string
		supported []string
		want      string
	}{
		{"no secret, no hint, no support list", nil, nil, nil, ClientAuthNone},
		{"secret, no hint, no support list", secret("s"), nil, nil, ClientAuthSecretBasic},
		{"no secret, basic hint, no support list", nil, hint(ClientAuthSecretBasic), nil, ClientAuthSecretBasic},
		{"a hint the server does not list falls through", nil, hint(ClientAuthSecretBasic), []string{ClientAuthSecretPost}, ClientAuthNone},
		{"an unknown hint falls through", secret("s"), hint("bogus"), nil, ClientAuthSecretBasic},
		{"secret prefers basic when both are offered", secret("s"), nil, []string{ClientAuthSecretPost, ClientAuthSecretBasic}, ClientAuthSecretBasic},
		{"secret takes post when basic is absent", secret("s"), nil, []string{ClientAuthSecretPost}, ClientAuthSecretPost},
		{"secret takes none when only none is offered", secret("s"), nil, []string{ClientAuthNone}, ClientAuthNone},
		{"no secret takes none when the server offers it", nil, nil, []string{ClientAuthSecretBasic, ClientAuthNone}, ClientAuthNone},
		{"no secret with only post offered is none", nil, nil, []string{ClientAuthSecretPost}, ClientAuthNone},
		{"listed hint wins over the secret preference", secret("s"), hint(ClientAuthNone), []string{ClientAuthNone}, ClientAuthNone},
	} {
		information := &OAuthClientInformationFull{ClientID: "id", ClientSecret: tc.secret, TokenEndpointAuthMethod: tc.hint}
		if got := selectClientAuthMethod(information, tc.supported); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// parseHTTPURL is pier-only: the reference relies on the WHATWG URL parser
// (packages/mcp/src/oauth/flow.ts). Node's URL accepts port 65535 and rejects
// 65536, keeps an explicit 0, and repairs a missing or backslashed authority; the
// port must agree on each, because the value decides whether credentials are sent.
func TestParseHTTPURLMatchesWHATWGDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		in      string
		host    string
		port    string
		wantErr bool
	}{
		{in: "https://a.example:65535/", host: "a.example", port: "65535"},
		{in: "https://a.example:0/", host: "a.example", port: "0"},
		{in: "https://a.example:65536/", wantErr: true},
		{in: "https://a.example:99999/", wantErr: true},
		{in: "http:a.example/x", host: "a.example"},
		{"https:\\\\a.example\\x", "a.example", "", false},
		{in: "https://", wantErr: true},
		{in: "https:/", wantErr: true},
		{in: "https://:443/x", wantErr: true},
		{in: "ftp://a.example/", wantErr: true},
		// WHATWG percent-decodes the host once and then applies the forbidden
		// host code points, so `%41` is a legal `A` while `%2F`, `%00` and a
		// doubly-encoded `%2541` are refused. Go's url.Parse rejects every escape
		// in the authority, which made a legal host unparsable (D704).
		{in: "https://ex%41mple.test/", host: "example.test"},
		{in: "https://ex%2em%2e/", host: "ex.m."},
		{in: "https://ex%2Fmple.test/", wantErr: true},
		{in: "https://ex%00mple.test/", wantErr: true},
		{in: "https://ex%zz.test/", wantErr: true},
		{in: "https://ex%2541mple.test/", wantErr: true},
		// WHATWG decodes escapes only in the host, not in userinfo or the port:
		// these userinfo escapes are legal and the percent-encoded port is not.
		{in: "https://us%41er:pa%53s@a.example/", host: "a.example"},
		{in: "https://user%3Apass@a.example/", host: "a.example"},
		{in: "https://a.example:%31/", wantErr: true},
		// A host escape decodes as UTF-8: a valid sequence is kept (`%c3%a9` is
		// `é`), an invalid one is refused as WHATWG does (D704).
		{in: "https://ex%c3%a9.test/", host: "ex\u00e9.test"},
		{in: "https://ex%ffmple.test/", wantErr: true},
		{in: "https://ex%a0.test/", wantErr: true},
		// A special scheme treats backslashes as slashes and repairs any number
		// of missing slashes after the colon before decoding the host. A query
		// containing "://" and an escaped path separator must not be mistaken
		// for the authority (pi v1.10.0 23b38e60d flow.ts secureEndpoint uses
		// new URL).
		{in: "https://example.com\\path%41?x", host: "example.com"},
		{in: "https:example.com/foo?u=https://a%2Fb", host: "example.com"},
		{in: "https:ex%41mple.com/foo", host: "example.com"},
		{in: "http:\\\\ex%41mple.com\\foo?x=\\y", host: "example.com"},
	} {
		parsed, err := parseHTTPURL(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%q: got %v, want an error", tc.in, parsed)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if parsed.Hostname() != tc.host || parsed.Port() != tc.port {
			t.Errorf("%q: host %q port %q, want %q %q", tc.in, parsed.Hostname(), parsed.Port(), tc.host, tc.port)
		}
	}
}

// pi v1.5.2 (b4afdddf) packages/mcp/src/oauth/flow.ts deriveApplicationType applies
// MCP SEP-837: a custom scheme or a loopback http(s) URL identifies a native
// client, anything else is web. The repaired-authority and IPv6 forms go through
// parseHTTPURL, which is where they can differ from the reference's WHATWG parser.
func TestDeriveApplicationTypeFollowsSEP837(t *testing.T) {
	for _, tc := range []struct {
		redirectURIs []string
		want         string
	}{
		{[]string{"http://127.0.0.1/cb"}, "native"},
		{[]string{"http://localhost:1234/cb"}, "native"},
		{[]string{"http://[::1]/cb"}, "native"},
		{[]string{"http:\\\\localhost/cb"}, "native"},
		// D767: the parser canonicalizes these to 127.0.0.1 / [::1] before the
		// loopback comparison, so they are native, not web.
		{[]string{"http://127.1:8080/cb"}, "native"},
		{[]string{"http://2130706433:8080/cb"}, "native"},
		{[]string{"http://0x7f.0.0.1:8080/cb"}, "native"},
		{[]string{"http://0177.0.0.1:8080/cb"}, "native"},
		{[]string{"http://127.0.0.01:8080/cb"}, "native"},
		{[]string{"http://[0:0:0:0:0:0:0:1]:8080/cb"}, "native"},
		{[]string{"http://loc%61lhost:8080/cb"}, "native"},
		// A backslash in the authority/path is a slash for http(s), so the
		// loopback host is reached before the path.
		{[]string{"http://localhost\\cb"}, "native"},
		{[]string{"https://127.0.0.1\\cb"}, "native"},
		// Still web: a non-loopback address however it is spelled.
		{[]string{"http://127.0.0.2:8080/cb"}, "web"},
		{[]string{"http://2130706434:8080/cb"}, "web"},
		{[]string{"com.example.app:/cb"}, "native"},
		{[]string{"https://a.example/cb"}, "web"},
		{[]string{"https://a.example/cb", "http://127.0.0.1/cb"}, "native"},
		{nil, "web"},
		{[]string{""}, "web"},
	} {
		if got := deriveApplicationType(tc.redirectURIs); got != tc.want {
			t.Errorf("%v: got %q, want %q", tc.redirectURIs, got, tc.want)
		}
	}
}

// pi v1.5.2 (b4afdddf) packages/mcp/src/oauth/flow.ts withScope returns a new
// object when it sets the scope (`{ ...tokens, scope }`, flow.ts:319) and the
// input otherwise. The port mutated its argument, so a provider that hands back a
// pointer it still owns (as `own` does for a matching server URL) would see the
// stored token changed behind its back.
func TestWithScopeReturnsANewTokenRatherThanMutatingTheInput(t *testing.T) {
	requested := "read"
	input := &OAuthTokens{AccessToken: "a"}
	got := withScope(input, &requested)
	if input.Scope != nil {
		t.Fatalf("withScope mutated its argument: scope = %q", *input.Scope)
	}
	if got == input {
		t.Fatal("withScope returned the same pointer; the reference copies when it sets a scope")
	}
	if got.Scope == nil || *got.Scope != "read" {
		t.Fatalf("scope = %v, want read", got.Scope)
	}
	if got.AccessToken != "a" {
		t.Fatalf("access token = %q, want the copied value", got.AccessToken)
	}
	// Without a scope to set it returns the input unchanged, as the reference does.
	if again := withScope(input, nil); again != input {
		t.Fatal("withScope with no scope should return the input")
	}
	empty := ""
	if again := withScope(input, &empty); again != input {
		t.Fatal("withScope with an empty scope should return the input")
	}
}

// pi v1.7.0 (fb0fe823) packages/mcp/src/oauth/flow.ts:390-404 checks the code
// exchange's redirect URI before anything else, because another redirect URI
// also explains a client that is missing for the exchange:
//
//	if (options.authorizationCode && options.authorizationRedirectUrl !== undefined) {
//		if (redirectUrl !== options.authorizationRedirectUrl) {
//			throw new Error(`The code exchange would use the redirect URI ${redirectUrl}, but the authorization request used ${options.authorizationRedirectUrl}`);
//		}
//	}
//
// RFC 6749 section 4.1.3 requires the exchange to send the redirect URI the
// authorization request used. FlowOptions had no field for it, so pier silently
// exchanged with whatever the provider's current redirect URI was. Running the
// reference's authorizeMcp on the two redirect URIs below confirms both the
// rejection and the message.
func TestCodeExchangeRejectsAnotherRedirectURI(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/.well-known/oauth-authorization-server":
			_, _ = io.WriteString(writer, `{"issuer":"`+loopbackOrigin(request)+`/","authorization_endpoint":"`+
				loopbackOrigin(request)+`/authorize","token_endpoint":"`+loopbackOrigin(request)+
				`/token","response_types_supported":["code"]}`)
		default:
			_, _ = io.WriteString(writer, `{"access_token":"new","token_type":"Bearer"}`)
		}
	}))
	defer server.Close()
	provider := &recordingProvider{redirectURL: "http://127.0.0.1:1111/callback",
		client: &OAuthClientInformationFull{ClientID: "cid"}}
	// A different redirect URI than the authorization request used is refused
	// before the token endpoint is called.
	other := "http://127.0.0.1:2222/callback"
	_, err := AuthorizeMcp(context.Background(), provider, FlowOptions{
		ServerURL: server.URL + "/mcp", AuthorizationCode: "c1", AuthorizationRedirectURL: &other,
	})
	want := "The code exchange would use the redirect URI http://127.0.0.1:1111/callback, " +
		"but the authorization request used http://127.0.0.1:2222/callback"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if provider.tokenPosts != 0 {
		t.Fatalf("token endpoint was called %d times before the redirect URI check", provider.tokenPosts)
	}
	// The redirect check is before the missing-client error too, so a client
	// removed since the request reports the redirect mismatch, not "client
	// information is missing" (flow.ts:390-404).
	missingClient := &recordingProvider{redirectURL: "http://127.0.0.1:1111/callback"}
	_, err = AuthorizeMcp(context.Background(), missingClient, FlowOptions{
		ServerURL: server.URL + "/mcp", AuthorizationCode: "c1", AuthorizationRedirectURL: &other,
	})
	if err == nil || err.Error() != want {
		t.Fatalf("missing client error = %v, want the redirect URI error %q", err, want)
	}
	if missingClient.tokenPosts != 0 {
		t.Fatalf("missing client flow posted the token %d times", missingClient.tokenPosts)
	}
	// The same URI the provider uses is accepted.
	same := provider.redirectURL
	result, err := AuthorizeMcp(context.Background(), provider, FlowOptions{
		ServerURL: server.URL + "/mcp", AuthorizationCode: "c1", AuthorizationRedirectURL: &same,
	})
	if err != nil || result != ResultAuthorized {
		t.Fatalf("matching redirect URI = %q, %v; want AUTHORIZED", result, err)
	}
}

// The reference's missing-client error names both causes
// (flow.ts:399-401); the port stopped after the first clause.
func TestCodeExchangeMissingClientNamesBothCauses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"issuer":"`+loopbackOrigin(request)+`/","authorization_endpoint":"`+
			loopbackOrigin(request)+`/authorize","token_endpoint":"`+loopbackOrigin(request)+
			`/token","response_types_supported":["code"]}`)
	}))
	defer server.Close()
	provider := &recordingProvider{redirectURL: "http://127.0.0.1:1111/callback"}
	_, err := AuthorizeMcp(context.Background(), provider, FlowOptions{
		ServerURL: server.URL + "/mcp", AuthorizationCode: "c1",
	})
	want := "OAuth client information is missing during code exchange: " +
		"the authorization request's client was removed, or the client settings changed"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

// loopbackOrigin is the origin of the test server a request reached.
func loopbackOrigin(request *http.Request) string {
	return "http://" + request.Host
}

// recordingProvider is a minimal OAuthClientProvider with a settable redirect
// URI that counts token-endpoint posts.
type recordingProvider struct {
	redirectURL    string
	client         *OAuthClientInformationFull
	document       *OAuthClientMetadataDocument
	tokens         *OAuthTokens
	tokenPosts     int
	redirected     string
	metadata       OAuthClientMetadata
	discovery      *OAuthDiscoveryState
	savedDiscovery *OAuthDiscoveryState
}

func (p *recordingProvider) RedirectURL() string                 { return p.redirectURL }
func (p *recordingProvider) ClientMetadata() OAuthClientMetadata { return p.metadata }
func (p *recordingProvider) ClientMetadataDocument(*AuthorizationServerMetadata) *OAuthClientMetadataDocument {
	return p.document
}
func (p *recordingProvider) State(context.Context) (string, error) { return "state", nil }
func (p *recordingProvider) ClientInformation(context.Context) (*OAuthClientInformationFull, error) {
	return p.client, nil
}
func (p *recordingProvider) SaveClientInformation(_ context.Context, information *OAuthClientInformationFull) error {
	p.client = information
	return nil
}
func (p *recordingProvider) Tokens(context.Context) (*OAuthTokens, error) { return p.tokens, nil }
func (p *recordingProvider) SaveTokens(_ context.Context, tokens *OAuthTokens) error {
	p.tokens = tokens
	return nil
}
func (p *recordingProvider) RedirectToAuthorization(_ context.Context, url string) error {
	p.redirected = url
	return nil
}
func (p *recordingProvider) SaveCodeVerifier(context.Context, string) error { return nil }
func (p *recordingProvider) CodeVerifier(context.Context) (string, error) {
	return "verifier", nil
}
func (p *recordingProvider) AddClientAuthentication() AddClientAuthentication { return nil }
func (p *recordingProvider) InvalidateCredentials(context.Context, string) error {
	return nil
}
func (p *recordingProvider) SaveDiscoveryState(_ context.Context, state *OAuthDiscoveryState) error {
	p.savedDiscovery = state
	return nil
}
func (p *recordingProvider) DiscoveryState(context.Context) (*OAuthDiscoveryState, error) {
	return p.discovery, nil
}

// Reference: pi v1.10.0 23b38e60d flow.ts tokenRequest parses response.text()
// and registerClient parses response.json(); both strip a leading BOM before
// JSON.parse. Error text also comes from response.text(), without the BOM.
func TestOAuthFlowResponsesAcceptUTF8BOM(t *testing.T) {
	tokenFetch := func(context.Context, *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("\uFEFF" + `{"access_token":"at","token_type":"Bearer"}`)),
		}, nil
	}
	tokens, err := ExchangeAuthorizationCode(context.Background(), "https://auth.example", ExchangeOptions{
		ClientInformation: &OAuthClientInformationFull{ClientID: "client"},
		Fetch:             tokenFetch,
		Code:              "code", CodeVerifier: "verifier", RedirectURL: "http://127.0.0.1/callback",
	})
	if err != nil {
		t.Fatalf("BOM-prefixed token response rejected: %v", err)
	}
	if tokens.AccessToken != "at" || tokens.TokenType != "Bearer" {
		t.Fatalf("tokens = %+v", tokens)
	}

	endpoint := "https://auth.example/register"
	registerFetch := func(context.Context, *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("\uFEFF" + `{"client_id":"registered"}`)),
		}, nil
	}
	client, err := RegisterClient(context.Background(), "https://auth.example", RegisterClientOptions{
		Metadata: &AuthorizationServerMetadata{RegistrationEndpoint: &endpoint},
		ClientMetadata: OAuthClientMetadata{
			RedirectURIs: []string{"http://127.0.0.1/callback"},
		},
		Fetch: registerFetch,
	})
	if err != nil {
		t.Fatalf("BOM-prefixed registration response rejected: %v", err)
	}
	if client.ClientID != "registered" {
		t.Fatalf("client = %+v", client)
	}

	errorFetch := func(context.Context, *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Body:       io.NopCloser(strings.NewReader("\uFEFFplain failure")),
		}, nil
	}
	_, err = ExchangeAuthorizationCode(context.Background(), "https://auth.example", ExchangeOptions{
		ClientInformation: &OAuthClientInformationFull{ClientID: "client"},
		Fetch:             errorFetch,
		Code:              "code", CodeVerifier: "verifier", RedirectURL: "http://127.0.0.1/callback",
	})
	if err == nil || err.Error() != "HTTP 400: plain failure" {
		t.Fatalf("error response = %v, want the BOM-free HTTP 400 text", err)
	}
}

// Reference: pi v1.10.0 23b38e60d flow.ts tokenRequest and registerClient parse
// with JSON.parse, which keeps a number outside float64 range as Infinity in an
// unrelated member; encoding/json rejects the whole document (D840's class).
func TestOAuthFlowResponsesTolerateOutOfRangeNumbers(t *testing.T) {
	tokenFetch := func(context.Context, *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"access_token":"at","token_type":"Bearer","big":1e400}`)),
		}, nil
	}
	tokens, err := ExchangeAuthorizationCode(context.Background(), "https://auth.example", ExchangeOptions{
		ClientInformation: &OAuthClientInformationFull{ClientID: "client"},
		Fetch:             tokenFetch,
		Code:              "code", CodeVerifier: "verifier", RedirectURL: "http://127.0.0.1/callback",
	})
	if err != nil || tokens == nil || tokens.AccessToken != "at" {
		t.Fatalf("token response = %+v, %v", tokens, err)
	}

	errorFetch := func(context.Context, *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Body:       io.NopCloser(strings.NewReader(`{"error":"invalid_client","big":1e400}`)),
		}, nil
	}
	_, err = ExchangeAuthorizationCode(context.Background(), "https://auth.example", ExchangeOptions{
		ClientInformation: &OAuthClientInformationFull{ClientID: "client"},
		Fetch:             errorFetch,
		Code:              "code", CodeVerifier: "verifier", RedirectURL: "http://127.0.0.1/callback",
	})
	if oauthErr, ok := err.(*OAuthError); !ok || oauthErr.Code != "invalid_client" {
		t.Fatalf("error response = %v, want OAuthError invalid_client", err)
	}

	endpoint := "https://auth.example/register"
	registerFetch := func(context.Context, *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"client_id":"registered","big":1e400}`)),
		}, nil
	}
	client, err := RegisterClient(context.Background(), "https://auth.example", RegisterClientOptions{
		Metadata: &AuthorizationServerMetadata{RegistrationEndpoint: &endpoint},
		ClientMetadata: OAuthClientMetadata{
			RedirectURIs: []string{"http://127.0.0.1/callback"},
		},
		Fetch: registerFetch,
	})
	if err != nil || client == nil || client.ClientID != "registered" {
		t.Fatalf("registration response = %+v, %v", client, err)
	}
}

// pi v1.10.0 23b38e60d flow.ts secureEndpoint constructs a new URL: for the
// special http(s) schemes a backslash before the query or fragment is a path
// separator, while backslashes inside the query and fragment stay literal, and
// a query's "://" never becomes the authority boundary. parseHTTPURL repaired
// missing slashes only after treating the whole string as a potential host.
func TestParseHTTPURLRepairsBackslashesAndKeepsQueryAndFragment(t *testing.T) {
	for _, tc := range []struct {
		in       string
		host     string
		path     string
		query    string
		fragment string
	}{
		{"https://example.com\\a?q=x\\y#f\\z", "example.com", "/a", "q=x\\y", "f\\z"},
		{"http:\\\\ex%41mple.com\\foo?x=\\y", "example.com", "/foo", "x=\\y", ""},
		{"https:example.com/foo?u=https://a%2Fb", "example.com", "/foo", "u=https://a%2Fb", ""},
		{"https:ex%41mple.com/foo", "example.com", "/foo", "", ""},
	} {
		parsed, err := parseHTTPURL(tc.in)
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if parsed.Hostname() != tc.host || parsed.EscapedPath() != tc.path || parsed.RawQuery != tc.query || parsed.Fragment != tc.fragment {
			t.Errorf("%q: host=%q path=%q query=%q fragment=%q; want %q %q %q %q",
				tc.in, parsed.Hostname(), parsed.EscapedPath(), parsed.RawQuery, parsed.Fragment,
				tc.host, tc.path, tc.query, tc.fragment)
		}
	}
}
