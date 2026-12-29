package ai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestOpenAIChatGPTAgentHostID pins the agent-host URI and its validation
// (upstream agentHostId).
func TestOpenAIChatGPTAgentHostID(t *testing.T) {
	hostID, err := openAIChatGPTAgentHostID("0190A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B")
	if err != nil || hostID != "urn:uuid:0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b" {
		t.Fatalf("hostID = %q, %v", hostID, err)
	}
	for _, invalid := range []string{"", "not-a-uuid", "0190a1b2c3d47e5f8a9b0c1d2e3f4a5b"} {
		if _, err := openAIChatGPTAgentHostID(invalid); err == nil {
			t.Fatalf("%q must be rejected", invalid)
		}
	}
}

// TestOpenAIChatGPTAuthorizationFlowURL pins the dynamic-client authorize URL.
func TestOpenAIChatGPTAuthorizationFlowURL(t *testing.T) {
	flow, err := CreateOpenAIChatGPTAuthorizationFlow("0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(flow.URL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	if query.Get("client_id") != OpenAIChatGPTDynamicClientID {
		t.Fatalf("client_id = %q", query.Get("client_id"))
	}
	if query.Get("agent_name_hint") != OpenAIChatGPTAgentNameHint {
		t.Fatalf("agent_name_hint = %q", query.Get("agent_name_hint"))
	}
	if query.Get("ext_agent_host_id") != "urn:uuid:0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b" {
		t.Fatalf("ext_agent_host_id = %q", query.Get("ext_agent_host_id"))
	}
	if query.Get("resource") != OpenAIChatGPTResource || query.Get("nonce") != flow.Nonce {
		t.Fatalf("resource/nonce = %q/%q", query.Get("resource"), query.Get("nonce"))
	}
	if !strings.Contains(query.Get("scope"), OpenAIChatGPTDirectTokenScope) {
		t.Fatalf("scope = %q", query.Get("scope"))
	}
	if query.Get("state") != flow.State {
		t.Fatalf("state = %q, want %q: %s", query.Get("state"), flow.State, flow.URL)
	}
	if query.Get("code_challenge") == "" || query.Get("code_challenge_method") != "S256" {
		t.Fatalf("code_challenge/method = %q/%q, want a PKCE challenge: %s",
			query.Get("code_challenge"), query.Get("code_challenge_method"), flow.URL)
	}
}

func TestOpenAIChatGPTAuthorizationFlowUsesCustomAgentName(t *testing.T) {
	flow, err := CreateOpenAIChatGPTAuthorizationFlow("0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b", "ExampleApp")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(flow.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got := parsed.Query().Get("agent_name_hint"); got != "ExampleApp" {
		t.Fatalf("agent_name_hint = %q; want ExampleApp", got)
	}
}

// TestLoginOpenAIChatGPTRequiresDeviceID pins that a missing device id fails
// before the browser opens.
func TestLoginOpenAIChatGPTRequiresDeviceID(t *testing.T) {
	_, err := LoginOpenAIChatGPT(&AuthInteraction{})
	if err == nil || !strings.Contains(err.Error(), "requires a device ID") {
		t.Fatalf("err = %v", err)
	}
}

// TestParseOpenAIChatGPTAuthorizationInput pins the pasted-URL validation.
func TestParseOpenAIChatGPTAuthorizationInput(t *testing.T) {
	const state = "state-1"
	valid := "http://127.0.0.1:1455/auth/callback?code=abc&state=state-1&client_id=oaiapp_issued"
	result, err := ParseOpenAIChatGPTAuthorizationInput(valid, state)
	if err != nil || result.Code != "abc" || result.ClientID != "oaiapp_issued" {
		t.Fatalf("result = %+v, %v", result, err)
	}
	// WHATWG resolves dot segments before comparing, so a pasted URL that names
	// the callback through ".." is the callback URL. Go's url.Parse keeps the "..".
	viaDotDot := "http://127.0.0.1:1455/auth/../auth/callback?code=abc&state=state-1&client_id=oaiapp_issued"
	if result, err := ParseOpenAIChatGPTAuthorizationInput(viaDotDot, state); err != nil || result.Code != "abc" {
		t.Fatalf("dot segments: result = %+v, %v", result, err)
	}
	// Wrong origin or path, missing issued client id, and state mismatch fail.
	for _, invalid := range []string{
		"http://127.0.0.1:9999/auth/callback?code=abc&state=state-1&client_id=x",
		"https://attacker.example/auth/callback?code=abc&state=state-1&client_id=x",
		"http://127.0.0.1:1455/other?code=abc&state=state-1&client_id=x",
		valid[:strings.Index(valid, "&client_id")],
		"http://127.0.0.1:1455/auth/callback?code=abc&state=wrong&client_id=x",
	} {
		if _, err := ParseOpenAIChatGPTAuthorizationInput(invalid, state); err == nil {
			t.Fatalf("%q must be rejected", invalid)
		}
	}
}

func TestParseOpenAIChatGPTAuthorizationUsesJavaScriptTrim(t *testing.T) {
	const state = "state-1"
	callback := "http://127.0.0.1:1455/auth/callback?code=abc&state=state-1&client_id=%EF%BB%BFoaiapp_issued%EF%BB%BF"
	result, err := ParseOpenAIChatGPTAuthorizationInput("\uFEFF"+callback+"\uFEFF", state)
	if err != nil || result.Code != "abc" || result.ClientID != "oaiapp_issued" {
		t.Fatalf("result = %+v, %v; want BOM-trimmed OAuth values", result, err)
	}
}

// openai-chatgpt.ts rejects a stored clientId that is empty after String.trim.
func TestOpenAIChatGPTClientIDUsesJavaScriptTrim(t *testing.T) {
	if got := normalizeOpenAIChatGPTClientID("\uFEFF"); got != "" {
		t.Fatalf("BOM-only client ID = %q; want empty", got)
	}
	if got := normalizeOpenAIChatGPTClientID("\uFEFF client-id \uFEFF"); got != "client-id" {
		t.Fatalf("client ID = %q; want trimmed value", got)
	}
}

// openai-chatgpt.ts parses pasted callbacks with the WHATWG URL constructor.
func TestParseOpenAIChatGPTAuthorizationNormalizesSpecialSchemeURL(t *testing.T) {
	input := "http:///127.0.0.1:1455/auth/callback?code=abc&state=state-1&client_id=oaiapp_issued"
	result, err := ParseOpenAIChatGPTAuthorizationInput(input, "state-1")
	if err != nil || result.Code != "abc" || result.ClientID != "oaiapp_issued" {
		t.Fatalf("result = %+v, %v; want parsed WHATWG URL", result, err)
	}
}

// TestOpenAIChatGPTCredentialStoresClientIDAndScopes pins the credential's
// extra keys and their JSON round-trip.
func TestOpenAIChatGPTCredentialStoresClientIDAndScopes(t *testing.T) {
	expires := float64(3600)
	token := &openAIChatGPTTokenResponse{
		AccessToken: "access", RefreshToken: "refresh", IDToken: "id",
		Scope: OpenAIChatGPTScope, ExpiresIn: expires, HasExpiresInFlag: true,
	}
	credential, err := openAIChatGPTCredentialFromToken(token, "oaiapp_issued")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := MarshalJSON(&Credential{Type: CredentialOAuth, OAuth: credential})
	if err != nil {
		t.Fatal(err)
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &probe); err != nil {
		t.Fatal(err)
	}
	var clientID string
	if err := json.Unmarshal(probe["clientId"], &clientID); err != nil || clientID != "oaiapp_issued" {
		t.Fatalf("clientId = %s, %v", probe["clientId"], err)
	}
	var scopes []string
	if err := json.Unmarshal(probe["scopes"], &scopes); err != nil || !slices.Contains(scopes, OpenAIChatGPTDirectTokenScope) {
		t.Fatalf("scopes = %s, %v", probe["scopes"], err)
	}
	// A grant without the direct-token scope is rejected.
	token.Scope = "openid profile"
	if _, err := openAIChatGPTCredentialFromToken(token, "x"); err == nil {
		t.Fatal("a grant without the direct-token scope must fail")
	}
}

// Reference: pi v1.5.2 (b4afdddf) auth/oauth/openai-chatgpt.ts randomValue()
// returns randomBytes(32).toString("base64url") for both state and nonce; the
// port borrowed the Codex helper and sent 16 bytes as hex.
func TestOpenAIChatGPTStateAndNonceAreBase64URLOf32Bytes(t *testing.T) {
	flow, err := CreateOpenAIChatGPTAuthorizationFlow("11111111-2222-3333-4444-555555555555")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(flow.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"state", "nonce"} {
		value := parsed.Query().Get(name)
		decoded, decodeErr := base64.RawURLEncoding.DecodeString(value)
		if decodeErr != nil || len(decoded) != 32 {
			t.Fatalf("%s = %q decodes to %d bytes (err %v), want 32 bytes base64url", name, value, len(decoded), decodeErr)
		}
	}
	if parsed.Query().Get("state") != flow.State {
		t.Fatal("the flow's state does not match the authorize URL")
	}
}

// pi v1.5.2 (b4afdddf) auth/oauth/openai-chatgpt.ts startCallbackServer: a bind
// failure for an address already in use is reported as the port being taken by
// an unfinished login, not as a raw listen error, because the port is fixed. The
// predicate must recognize the real error rather than any bind failure.
func TestIsAddressInUseErrorRecognizesOnlyAnAddressInUse(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot bind a loopback listener: %v", err)
	}
	address := listener.Addr().String()
	defer listener.Close()

	_, busyErr := net.Listen("tcp", address)
	if busyErr == nil {
		t.Fatalf("second bind of %s unexpectedly succeeded", address)
	}
	if !isAddressInUseError(busyErr) {
		t.Fatalf("isAddressInUseError(%v) = false, want true for %s", busyErr, address)
	}
	if isAddressInUseError(nil) {
		t.Fatal("isAddressInUseError(nil) = true")
	}
	if isAddressInUseError(errors.New("some other bind failure")) {
		t.Fatal("a plain error is not an address-in-use failure")
	}
}

// D734: the scope string is split on JavaScript's `\s`, not Go's Unicode space
// set. auth/oauth/openai-chatgpt.ts:169 is
// `scope.trim().split(/\s+/).filter(Boolean)`, and the two classes disagree on
// exactly two code points in opposite directions: U+0085 (NEL) is a separator to
// Go but not to JavaScript, and U+FEFF (BOM) is a separator to JavaScript but
// not to Go. `strings.Fields` used Go's set, so the stored `scopes` array
// differed and the direct-token-scope gate could pass a grant the reference
// rejects or reject one it accepts.
func TestOpenAIChatGPTCredentialSplitsScopesOnJavaScriptWhitespace(t *testing.T) {
	expires := float64(3600)
	for _, testCase := range []struct {
		name    string
		scope   string
		wantErr bool
		want    []string
	}{
		// U+FEFF is a JavaScript separator, so the scope survives and the
		// grant is accepted. strings.Fields kept it glued to "openid".
		{"BOM separates", "openid\ufeff" + OpenAIChatGPTDirectTokenScope, false,
			[]string{"openid", OpenAIChatGPTDirectTokenScope}},
		// U+0085 is not a JavaScript separator, so the scope is glued to
		// "openid" and the gate must reject the grant. strings.Fields split it
		// and accepted.
		{"NEL does not separate", "openid\u0085" + OpenAIChatGPTDirectTokenScope, true, nil},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			token := &openAIChatGPTTokenResponse{
				AccessToken: "access", RefreshToken: "refresh",
				Scope: testCase.scope, ExpiresIn: expires, HasExpiresInFlag: true,
			}
			credential, err := openAIChatGPTCredentialFromToken(token, "oaiapp")
			if testCase.wantErr {
				if err == nil {
					t.Fatalf("scope %q must be rejected", testCase.scope)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var scopes []string
			if err := json.Unmarshal(credential.Extra["scopes"], &scopes); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(scopes, testCase.want) {
				t.Fatalf("scopes = %q, want %q", scopes, testCase.want)
			}
		})
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/callback-server.ts close()
// rejects a pending wait. The shared outcome needs the same release here.
func TestOpenAIChatGPTCallbackServerCloseUnblocksWait(t *testing.T) {
	useFreeOAuthCallbackPort(t)
	server, err := StartOpenAIChatGPTCallbackServer("state")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	waited := make(chan bool, 1)
	go func() {
		_, ok := server.Wait()
		waited <- ok
	}()
	server.Close()
	select {
	case ok := <-waited:
		if ok {
			t.Fatal("Close returned a callback for a wait that never received one")
		}
	case <-time.After(time.Second):
		t.Fatal("Close left Wait blocked")
	}
}

func TestOpenAIChatGPTOAuthToAuthRejectsNilCredential(t *testing.T) {
	if _, err := OpenAIChatGPTOAuth().ToAuth(nil); !errors.Is(err, errCredentialRequired) {
		t.Fatalf("ToAuth(nil) err = %v, want errCredentialRequired", err)
	}
}

// Cancelling the login context must release LoginOpenAIChatGPT even when the
// manual prompt never returns: the callback wait races the context, as the
// Anthropic flow's WaitForCode(manualCtx) does.
func TestLoginOpenAIChatGPTCancelReleasesWait(t *testing.T) {
	useFreeOAuthCallbackPort(t)
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	release := make(chan struct{})
	defer func() { close(release) }()
	var enteredOnce sync.Once
	interaction := &AuthInteraction{
		Ctx:         ctx,
		GetDeviceID: func() string { return "123e4567-e89b-12d3-a456-426614174000" },
		Prompt: func(AuthPrompt) (string, error) {
			enteredOnce.Do(func() { close(entered) })
			<-release
			return "", errors.New("prompt released")
		},
	}
	done := make(chan error, 1)
	go func() {
		_, err := LoginOpenAIChatGPT(interaction)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the manual prompt was never entered")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, errLoginCancelled) {
			t.Fatalf("login err = %v, want Login cancelled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("login did not return after cancel")
	}
}

// Reference: pi v1.10.0 23b38e60d openai-chatgpt.ts requestToken reads
// response.json() and rejects a non-object value; JSON.parse rejects malformed
// JSON with the decoder error, which pier must surface rather than the shape
// message (D867). A wrongly typed member is ignored here and rejected by the
// token validation, not treated as a non-object.
func TestOpenAIChatGPTTokenResponseRequiresAnObject(t *testing.T) {
	previous := OpenAIChatGPTTokenURL
	defer func() { OpenAIChatGPTTokenURL = previous }()
	for _, tc := range []struct {
		name    string
		body    string
		wantErr bool
		syntax  bool
	}{
		{name: "object with wrong-typed member", body: `{"access_token":123,"refresh_token":"r"}`},
		{name: "null", body: `null`, wantErr: true},
		{name: "array", body: `[]`, wantErr: true},
		{name: "malformed", body: `{broken`, wantErr: true, syntax: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			OpenAIChatGPTTokenURL = server.URL
			token, err := requestOpenAIChatGPTToken(context.Background(), url.Values{"grant_type": {"authorization_code"}})
			if tc.syntax {
				if _, ok := errors.AsType[*json.SyntaxError](err); !ok {
					t.Fatalf("err = %v, want the JSON decoder's syntax error", err)
				}
				return
			}
			if tc.wantErr {
				if err == nil || err.Error() != "OpenAI OAuth token response must be an object" {
					t.Fatalf("err = %v, want the non-object error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("object response rejected: %v", err)
			}
			if token.AccessToken != "" || token.RefreshToken != "r" {
				t.Fatalf("token = %+v", token)
			}
		})
	}
}
