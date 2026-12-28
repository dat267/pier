package ai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for auth/oauth/openai-codex.ts.

// codexAccessToken builds a JWT-shaped token with the ChatGPT account claim.
func codexAccessToken(t *testing.T, accountID string) string {
	t.Helper()
	payload := map[string]any{
		OpenAICodexJWTPath: map[string]any{"chatgpt_account_id": accountID},
	}
	encoded, _ := json.Marshal(payload)
	// WHATWG base64url without padding, like the real tokens.
	segment := base64.RawURLEncoding.EncodeToString(encoded)
	return "header." + segment + ".signature"
}

func TestGetOpenAICodexAccountID(t *testing.T) {
	token := codexAccessToken(t, "acct_123")
	if got := GetOpenAICodexAccountID(token); got != "acct_123" {
		t.Fatalf("account id = %q", got)
	}
	// A token without the claim, a malformed token, and a non-JWT all yield "".
	other := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"x"}`))
	if got := GetOpenAICodexAccountID("h." + other + ".s"); got != "" {
		t.Fatalf("account id = %q", got)
	}
	if got := GetOpenAICodexAccountID("not-a-jwt"); got != "" {
		t.Fatalf("account id = %q", got)
	}
	if got := GetOpenAICodexAccountID("h.***.***.s"); got != "" {
		t.Fatalf("account id = %q", got)
	}
	// Standard base64 with padding is accepted too (WHATWG forgiving base64).
	standard := base64.StdEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"acct_pad"}}`))
	if got := GetOpenAICodexAccountID("h." + standard + ".s"); got != "acct_pad" {
		t.Fatalf("account id = %q", got)
	}
	// The reference calls atob(payload) directly. WHATWG forgiving-base64 skips
	// ASCII whitespace anywhere in the payload, which Go's StdEncoding rejects,
	// so the port normalizes that and the account id survives. It does not ignore
	// anything after the padding: "QQ==X" is an invalid character and atob
	// throws, so data after the padding must drop the account id here too (D630).
	claim := `{"https://api.openai.com/auth":{"chatgpt_account_id":"acct_pad"}}`
	padded := base64.StdEncoding.EncodeToString([]byte(claim))
	if !strings.HasSuffix(padded, "=") {
		t.Fatalf("the fixture must end in padding, got %q", padded)
	}
	if got := GetOpenAICodexAccountID("h." + padded + "garbage" + ".s"); got != "" {
		t.Fatalf("data after padding: account id = %q", got)
	}
	if got := GetOpenAICodexAccountID("h." + padded + "=" + ".s"); got != "" {
		t.Fatalf("excess padding: account id = %q", got)
	}
	if got := GetOpenAICodexAccountID("h." + padded + "\n" + ".s"); got != "acct_pad" {
		t.Fatalf("trailing newline: account id = %q", got)
	}
	if got := GetOpenAICodexAccountID("h." + padded[:4] + "\t" + padded[4:] + ".s"); got != "acct_pad" {
		t.Fatalf("embedded tab: account id = %q", got)
	}
}

// TestDecodeJWTMatchesAtobOnPadding pins decodeJWT to node's atob for every
// padding shape. Forgiving-base64 tolerates MISSING padding but not wrong
// padding, so extra padding, a length of 1 modulo 4, or any non-whitespace after
// the padding makes atob throw, and the reference's decodeJwt turns that into
// null. Each want was read from node's atob + JSON.parse (D630).
func TestDecodeJWTMatchesAtobOnPadding(t *testing.T) {
	standard := base64.StdEncoding.EncodeToString([]byte(`{"a":1}`))
	cases := []struct {
		name    string
		payload string
		wantNil bool
		wantKey float64
	}{
		{name: "missing padding", payload: strings.TrimRight(standard, "="), wantKey: 1},
		{name: "full padding", payload: standard, wantKey: 1},
		// The URL-safe alphabet is NOT accepted: atob's alphabet is strictly
		// A-Za-z0-9+/ plus "=", so "-" and "_" throw (D700). This payload's
		// base64url form happens to contain neither, so it decodes either way.
		{name: "base64url form that needs no url-safe char", payload: base64.RawURLEncoding.EncodeToString([]byte(`{"a":1}`)), wantKey: 1},
		{name: "url alphabet with a dash", payload: base64.RawURLEncoding.EncodeToString([]byte(`{"a":"??>>"}`)), wantNil: true},
		{name: "space after padding", payload: standard + " ", wantKey: 1},
		{name: "newline after padding", payload: standard + "\n", wantKey: 1},
		{name: "one extra equals", payload: standard + "=", wantNil: true},
		{name: "two extra equals", payload: standard + "==", wantNil: true},
		{name: "junk after padding", payload: standard + "garbage", wantNil: true},
		{name: "one character", payload: standard[:1], wantNil: true},
		{name: "three characters", payload: standard[:3], wantNil: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got := decodeJWT("h." + test.payload + ".s")
			if test.wantNil {
				if got != nil {
					t.Fatalf("payload %q decoded to %v; atob throws", test.payload, got)
				}
				return
			}
			if got == nil {
				t.Fatalf("payload %q decoded to nil; atob accepts it", test.payload)
			}
			if value, ok := got["a"].(float64); !ok || value != test.wantKey {
				t.Fatalf("payload %q decoded to %v", test.payload, got)
			}
		})
	}
}

func TestOpenAICodexAuthorizationFlow(t *testing.T) {
	flow, err := CreateOpenAICodexAuthorizationFlow("")
	if err != nil {
		t.Fatal(err)
	}
	if len(flow.Verifier) != 43 || len(flow.State) != 32 {
		t.Fatalf("flow = %+v", flow)
	}
	parsed, err := url.Parse(flow.URL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Host != "auth.openai.com" || parsed.Path != "/oauth/authorize" {
		t.Fatalf("url = %s", flow.URL)
	}
	query := parsed.Query()
	expectations := map[string]string{
		"response_type":              "code",
		"client_id":                  OpenAICodexClientID,
		"redirect_uri":               OpenAICodexRedirectURI,
		"scope":                      OpenAICodexScope,
		"code_challenge_method":      "S256",
		"state":                      flow.State,
		"id_token_add_organizations": "true",
		"codex_cli_simplified_flow":  "true",
		"originator":                 "pi",
	}
	for key, want := range expectations {
		if got := query.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if query.Get("code_challenge") == "" {
		t.Fatal("code_challenge missing")
	}
}

func TestLoginOpenAICodexUsesInteractionAgentName(t *testing.T) {
	var authURL string
	_, err := LoginOpenAICodex(&AuthInteraction{
		AgentName: "ExampleApp",
		Prompt: func(AuthPrompt) (string, error) {
			return "", fmt.Errorf("cancel login")
		},
		Notify: func(event AuthEvent) {
			if event.Type == AuthEventAuthURL {
				authURL = event.URL
			}
		},
	})
	if err == nil || err.Error() != "cancel login" {
		t.Fatalf("login error = %v; want prompt cancellation", err)
	}
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("authorization URL %q: %v", authURL, err)
	}
	if got := parsed.Query().Get("originator"); got != "ExampleApp" {
		t.Fatalf("originator = %q; want ExampleApp", got)
	}
}

func TestOpenAICodexTokenExchangeAndRefresh(t *testing.T) {
	var forms []url.Values
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		forms = append(forms, readForm(t, request))
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"` + codexAccessToken(t, "acct_1") + `","refresh_token":"refresh-1","expires_in":3600}`))
	}))
	defer server.Close()

	withCodexURLs(t, server.URL, func() {
		token, err := ExchangeOpenAICodexAuthorizationCode(context.Background(), "code", "verifier", OpenAICodexRedirectURI)
		if err != nil {
			t.Fatal(err)
		}
		if token.Refresh != "refresh-1" || token.Access == "" {
			t.Fatalf("token = %+v", token)
		}
		expected := forms[0]
		if expected.Get("grant_type") != "authorization_code" || expected.Get("code_verifier") != "verifier" ||
			expected.Get("client_id") != OpenAICodexClientID || expected.Get("redirect_uri") != OpenAICodexRedirectURI {
			t.Fatalf("form = %v", expected)
		}

		credential, err := OpenAICodexCredentialsFromToken(token)
		if err != nil {
			t.Fatal(err)
		}
		var accountID string
		_ = json.Unmarshal(credential.Extra["accountId"], &accountID)
		if accountID != "acct_1" {
			t.Fatalf("account = %q", accountID)
		}

		if _, err := RefreshOpenAICodexToken(context.Background(), "refresh-1"); err != nil {
			t.Fatal(err)
		}
		if forms[1].Get("grant_type") != "refresh_token" || forms[1].Get("refresh_token") != "refresh-1" {
			t.Fatalf("form = %v", forms[1])
		}
	})

	// A token without the account claim cannot produce a credential.
	if _, err := OpenAICodexCredentialsFromToken(&OpenAICodexTokenResponse{Access: "not-a-jwt", Refresh: "r"}); err == nil ||
		err.Error() != "Failed to extract accountId from token" {
		t.Fatalf("err = %v", err)
	}

	// Failure responses report the upstream message.
	failServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = writer.Write([]byte(`{"error":"invalid_grant"}`))
	}))
	defer failServer.Close()
	withCodexURLs(t, failServer.URL, func() {
		_, err := ExchangeOpenAICodexAuthorizationCode(context.Background(), "c", "v", OpenAICodexRedirectURI)
		if err == nil || !strings.HasPrefix(err.Error(), "OpenAI Codex token exchange failed (401): ") {
			t.Fatalf("err = %v", err)
		}
	})

	// Missing fields are reported with the operation name.
	missingServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"a"}`))
	}))
	defer missingServer.Close()
	withCodexURLs(t, missingServer.URL, func() {
		_, err := RefreshOpenAICodexToken(context.Background(), "r")
		if err == nil || !strings.Contains(err.Error(), "OpenAI Codex token refresh response missing fields") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestOpenAICodexDeviceAuthFlow(t *testing.T) {
	fastDeviceCodeFlows(t)
	polls := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			raw := readBody(t, request)
			if !strings.Contains(raw, OpenAICodexClientID) {
				t.Errorf("body = %s", raw)
			}
			_, _ = writer.Write([]byte(`{"device_auth_id":"device-1","user_code":"CODE","interval":"\uFEFF1\uFEFF"}`))
		case "/api/accounts/deviceauth/token":
			polls++
			if polls == 1 {
				writer.WriteHeader(http.StatusForbidden)
				return
			}
			if polls == 2 {
				writer.WriteHeader(http.StatusBadRequest)
				_, _ = writer.Write([]byte(`{"error":{"code":"deviceauth_authorization_pending"}}`))
				return
			}
			_, _ = writer.Write([]byte(`{"authorization_code":"auth-code","code_verifier":"auth-verifier"}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	withCodexURLs(t, server.URL, func() {
		device, err := StartOpenAICodexDeviceAuth(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		// The interval arrives as a string and is parsed.
		if device.DeviceAuthID != "device-1" || device.UserCode != "CODE" || device.IntervalSeconds != 1 {
			t.Fatalf("device = %+v", device)
		}
		result, err := PollOpenAICodexDeviceAuth(context.Background(), device)
		if err != nil {
			t.Fatal(err)
		}
		if result.AuthorizationCode != "auth-code" || result.CodeVerifier != "auth-verifier" {
			t.Fatalf("result = %+v", result)
		}
		if polls != 3 {
			t.Fatalf("polls = %d", polls)
		}
	})

	// A 404 on the user-code request reports the not-enabled message.
	notFound := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusNotFound)
	}))
	defer notFound.Close()
	withCodexURLs(t, notFound.URL, func() {
		_, err := StartOpenAICodexDeviceAuth(context.Background())
		if err == nil || !strings.HasPrefix(err.Error(), "OpenAI Codex device code login is not enabled") {
			t.Fatalf("err = %v", err)
		}
	})

	// An invalid response is rejected.
	invalid := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_auth_id":"d"}`))
	}))
	defer invalid.Close()
	withCodexURLs(t, invalid.URL, func() {
		_, err := StartOpenAICodexDeviceAuth(context.Background())
		if err == nil || !strings.HasPrefix(err.Error(), "Invalid OpenAI Codex device code response: ") {
			t.Fatalf("err = %v", err)
		}
	})
}

// Reference: pi v1.10.0 23b38e60d openai-codex.ts startDeviceAuth reads
// response.json(); JSON.parse accepts an unrelated number outside float64
// range, while Number.isFinite rejects an infinite interval.
func TestOpenAICodexDeviceAuthToleratesOutOfRangeNumbers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_auth_id":"d","user_code":"U","interval":5,"extra":1e400}`))
	}))
	defer server.Close()
	withCodexURLs(t, server.URL, func() {
		device, err := StartOpenAICodexDeviceAuth(context.Background())
		if err != nil {
			t.Fatalf("device auth rejected: %v", err)
		}
		if device.DeviceAuthID != "d" || device.UserCode != "U" || device.IntervalSeconds != 5 {
			t.Fatalf("device = %+v", device)
		}
	})

	infinite := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_auth_id":"d","user_code":"U","interval":1e400}`))
	}))
	defer infinite.Close()
	withCodexURLs(t, infinite.URL, func() {
		_, err := StartOpenAICodexDeviceAuth(context.Background())
		if err == nil || !strings.HasPrefix(err.Error(), "Invalid OpenAI Codex device code response: ") {
			t.Fatalf("err = %v, want infinite interval rejected", err)
		}
	})

	fastDeviceCodeFlows(t)
	polls := 0
	tokenServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		if polls == 0 {
			polls++
			writer.WriteHeader(http.StatusBadRequest)
			_, _ = writer.Write([]byte(`{"error":{"code":"deviceauth_authorization_pending"},"extra":1e400}`))
			return
		}
		_, _ = writer.Write([]byte(`{"authorization_code":"a","code_verifier":"v"}`))
	}))
	defer tokenServer.Close()
	withCodexURLs(t, tokenServer.URL, func() {
		result, err := PollOpenAICodexDeviceAuth(context.Background(), &OpenAICodexDeviceAuthInfo{
			DeviceAuthID: "d", UserCode: "U", IntervalSeconds: 1,
		})
		if err != nil || result == nil || result.AuthorizationCode != "a" {
			t.Fatalf("result = %+v, %v", result, err)
		}
	})
}

func TestOpenAICodexLoginMethods(t *testing.T) {
	var tokenResponses []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		if request.URL.Path == "/oauth/token" {
			form := readForm(t, request)
			if form.Get("redirect_uri") == openAICodexDeviceRedirectURI {
				tokenResponses = append(tokenResponses, "device")
			} else {
				tokenResponses = append(tokenResponses, "browser")
			}
			_, _ = writer.Write([]byte(`{"access_token":"` + codexAccessToken(t, "acct_login") + `","refresh_token":"r","expires_in":60}`))
			return
		}
		switch request.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			_, _ = writer.Write([]byte(`{"device_auth_id":"d","user_code":"U","interval":1}`))
		case "/api/accounts/deviceauth/token":
			_, _ = writer.Write([]byte(`{"authorization_code":"c","code_verifier":"v"}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	withCodexURLs(t, server.URL, func() {
		// The select prompt routes to each login method.
		var notified []AuthEvent
		credential, err := OpenAICodexOAuth().Login(&AuthInteraction{
			Ctx: context.Background(),
			Prompt: func(prompt AuthPrompt) (string, error) {
				if prompt.Type == AuthPromptSelect {
					if prompt.Default != OpenAICodexBrowserLogin {
						t.Fatalf("select prompt = %+v", prompt)
					}
					return OpenAICodexDeviceCodeLogin, nil
				}
				return "code#state", nil
			},
			Notify: func(event AuthEvent) { notified = append(notified, event) },
		})
		if err != nil {
			t.Fatal(err)
		}
		if credential.Access == "" || len(notified) != 1 || notified[0].Type != AuthEventDeviceCode ||
			notified[0].VerificationURI != openAICodexDeviceVerifyURL || notified[0].ExpiresSeconds != OpenAICodexDeviceTTLSec {
			t.Fatalf("credential = %+v notified = %+v", credential, notified)
		}
		if len(tokenResponses) != 1 || tokenResponses[0] != "device" {
			t.Fatalf("token responses = %#v", tokenResponses)
		}

		// An unknown method is reported.
		_, err = OpenAICodexOAuth().Login(&AuthInteraction{
			Ctx:    context.Background(),
			Prompt: func(AuthPrompt) (string, error) { return "nope", nil },
		})
		if err == nil || err.Error() != "Unknown OpenAI Codex login method: nope" {
			t.Fatalf("err = %v", err)
		}

		// An empty select answer is unknown too: openai-codex.ts (b4afdddf)
		// routes to the browser only when method === "browser", so "" falls to
		// the throw rather than becoming the default.
		_, err = OpenAICodexOAuth().Login(&AuthInteraction{
			Ctx:    context.Background(),
			Prompt: func(AuthPrompt) (string, error) { return "", nil },
		})
		if err == nil || err.Error() != "Unknown OpenAI Codex login method: " {
			t.Fatalf("empty method err = %v", err)
		}
	})
}

func TestOpenAICodexOAuthDefinition(t *testing.T) {
	auth := OpenAICodexOAuth()
	if auth.Name != "OpenAI (ChatGPT Plus/Pro)" || !auth.IsSubscription {
		t.Fatalf("auth = %+v", auth)
	}
	credential := &OAuthCredential{Access: "access-token", Refresh: "refresh-token"}
	modelAuth, err := auth.ToAuth(credential)
	if err != nil || modelAuth.APIKey != "access-token" {
		t.Fatalf("model auth = %+v err = %v", modelAuth, err)
	}
	if _, err := auth.ToAuth(nil); err == nil {
		t.Fatal("nil credentials must be rejected")
	}
}

func readBody(t *testing.T, request *http.Request) string {
	t.Helper()
	raw, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(raw)
}

// withCodexURLs points the Codex endpoints at a test server.
func withCodexURLs(t *testing.T, base string, run func()) {
	t.Helper()
	originals := []*string{
		&openAICodexAuthorizeURL, &openAICodexTokenURL, &openAICodexDeviceUserCodeURL,
		&openAICodexDeviceTokenURL, &openAICodexDeviceVerifyURL,
	}
	originalValues := make([]string, len(originals))
	for index, target := range originals {
		originalValues[index] = *target
	}
	openAICodexAuthorizeURL = base + "/oauth/authorize"
	openAICodexTokenURL = base + "/oauth/token"
	openAICodexDeviceUserCodeURL = base + "/api/accounts/deviceauth/usercode"
	openAICodexDeviceTokenURL = base + "/api/accounts/deviceauth/token"
	openAICodexDeviceVerifyURL = base + "/codex/device"
	defer func() {
		for index, target := range originals {
			*target = originalValues[index]
		}
	}()
	run()
}

// Matches pinned pi/packages/ai/src/auth/oauth/callback-server.ts, which aborts
// the concurrent manual prompt when a browser callback wins.
func TestLoginOpenAICodexCallbackUnblocksManualPrompt(t *testing.T) {
	host := oauthCallbackHost()
	listener, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, OpenAICodexCallbackPort))
	if err != nil {
		t.Skipf("port %d is not free: %v", OpenAICodexCallbackPort, err)
	}
	listener.Close()

	tokenServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = fmt.Fprintf(writer, `{"access_token":%q,"refresh_token":"refresh","expires_in":3600}`,
			codexAccessToken(t, "acct_callback"))
	}))
	defer tokenServer.Close()
	previousTokenURL := openAICodexTokenURL
	openAICodexTokenURL = tokenServer.URL
	defer func() { openAICodexTokenURL = previousTokenURL }()

	promptStarted := make(chan struct{})
	promptReturned := make(chan struct{})
	authURL := make(chan string, 1)
	loginDone := make(chan error, 1)
	go func() {
		_, loginErr := LoginOpenAICodex(&AuthInteraction{
			Ctx: context.Background(),
			Prompt: func(prompt AuthPrompt) (string, error) {
				close(promptStarted)
				<-prompt.Ctx.Done()
				close(promptReturned)
				return "", errors.New("prompt cancelled after callback")
			},
			Notify: func(event AuthEvent) {
				if event.Type == AuthEventAuthURL {
					authURL <- event.URL
				}
			},
		})
		loginDone <- loginErr
	}()
	select {
	case <-promptStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("manual prompt did not start")
	}
	loginURL, err := url.Parse(<-authURL)
	if err != nil {
		t.Fatal(err)
	}
	callbackURL := fmt.Sprintf("http://localhost:%d/auth/callback?code=browser-code&state=%s",
		OpenAICodexCallbackPort, url.QueryEscape(loginURL.Query().Get("state")))
	response, err := http.Get(callbackURL)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if err := <-loginDone; err != nil {
		t.Fatalf("LoginOpenAICodex: %v", err)
	}
	select {
	case <-promptReturned:
	case <-time.After(time.Second):
		t.Fatal("browser callback returned without unblocking the manual prompt")
	}
}

// TestOpenAICodexCallbackPortInUse pins the paste fallback: the fixed port is
// shared with the Codex CLI, so when it is held the server reports no callback
// and the login falls back to the pasted redirect URL (openai-codex.ts).
func TestOpenAICodexCallbackPortInUse(t *testing.T) {
	useFreeOAuthCallbackPort(t)
	host := oauthCallbackHost()
	port := oauthCallbackPort(OpenAICodexCallbackPort)
	listener, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, port))
	if err != nil {
		t.Skipf("port %d is not free: %v", port, err)
	}
	defer listener.Close()
	server := StartOpenAICodexCallbackServer("state")
	defer server.Close()
	if code, ok := server.WaitForCode(); ok || code != "" {
		t.Fatalf("a held port must fall back to manual input: %q, %v", code, ok)
	}
}

// Reference: pi v1.6.0 auth/oauth/openai-codex.ts reads the device-code interval
// as `typeof json?.interval === "string" ? Number(json.interval.trim()) : json?.interval`
// and then rejects anything that is not a finite number >= 0. Number() accepts a
// radix prefix (`Number("0x10") === 16`) and rejects a numeric separator, while
// strconv.ParseFloat does the opposite: pier rejected "0x10" and accepted "1_0".
func TestOpenAICodexDeviceIntervalUsesNumber(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		want     float64
		rejected bool
	}{
		{`"5"`, 5, false},
		{`" 5 "`, 5, false},
		{`"0x10"`, 16, false},
		{`"1e1"`, 10, false},
		{`5`, 5, false},
		// D759: the reference keeps the raw JavaScript number, so 1.9 seconds stays
		// fractional and the poll loop floors 1.9*1000 = 1900 ms; the port truncated
		// it to 1 before the multiply.
		{`1.9`, 1.9, false},
		{`"1_0"`, 0, true}, // Number("1_0") is NaN
		{`"abc"`, 0, true},
		// Number.isFinite rejects the Infinity and NaN that Number() produces
		// for these strings; jsnum.Number already applies that gate, so pin it.
		{`"Infinity"`, 0, true},
		{`"1e400"`, 0, true},
		{`"NaN"`, 0, true},
		{`-1`, 0, true},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{"device_auth_id":"id","user_code":"CODE","interval":` + tc.raw + `}`))
		}))
		defer server.Close()
		withCodexURLs(t, server.URL, func() {
			device, err := StartOpenAICodexDeviceAuth(context.Background())
			if tc.rejected {
				if err == nil {
					t.Fatalf("interval %s accepted as %v, want rejected", tc.raw, device.IntervalSeconds)
				}
				return
			}
			if err != nil {
				t.Fatalf("interval %s: %v", tc.raw, err)
			}
			if device.IntervalSeconds != tc.want {
				t.Fatalf("interval %s = %v, want %v", tc.raw, device.IntervalSeconds, tc.want)
			}
		})
	}
}

// Reference: pi v1.7.0 (fb0fe823), auth/oauth/openai-codex.ts calls
// atob(payload). D700: WHATWG forgiving-base64's alphabet is strictly
// A-Za-z0-9+/ plus "=", so "-" and "_" are invalid characters and atob THROWS
// on them. The port mapped the base64url alphabet onto the standard one, so a
// payload the reference refuses to read still decoded, and a 21,554-case
// differential against node's atob found exactly the 12 inputs containing "-"
// or "_" where the two disagreed (every other shape matched). D700 records it.
func TestAtobDecodeRejectsTheURLSafeAlphabet(t *testing.T) {
	// Real payloads whose base64url form contains a URL-safe character. atob
	// throws on each, so the account id must not survive.
	for _, plain := range []string{`{"a":"??>>"}`, `{"a":"~~~"}`, "{\"tag\":\"\u00ff\u00ff\"}"} {
		urlSafe := base64.RawURLEncoding.EncodeToString([]byte(plain))
		if !strings.ContainsAny(urlSafe, "-_") {
			t.Fatalf("fixture %q has no URL-safe character: %q", plain, urlSafe)
		}
		if _, ok := atobDecode(urlSafe); ok {
			t.Fatalf("atobDecode(%q) decoded; atob throws on the URL-safe alphabet", urlSafe)
		}
	}
	// The standard alphabet, including "+" and "/", still decodes; "-" and "_"
	// do not.
	for _, testCase := range []struct {
		payload string
		ok      bool
	}{
		{"AA+A", true},
		{"AA/A", true},
		{"AA-A", false},
		{"AA_A", false},
	} {
		if _, ok := atobDecode(testCase.payload); ok != testCase.ok {
			t.Fatalf("atobDecode(%q) ok = %v, want %v", testCase.payload, ok, testCase.ok)
		}
	}
	// A token whose JWT payload is URL-safe must not yield an account id. The
	// account id "acct_>" makes the encoded claim contain "-", so atob throws.
	claim := `{"https://api.openai.com/auth":{"chatgpt_account_id":"acct_>"}}`
	urlPayload := base64.RawURLEncoding.EncodeToString([]byte(claim))
	if !strings.ContainsAny(urlPayload, "-_") {
		t.Fatalf("this claim has no URL-safe character: %q", urlPayload)
	}
	if got := GetOpenAICodexAccountID("h." + urlPayload + ".s"); got != "" {
		t.Fatalf("URL-safe payload: account id = %q, want empty because atob throws", got)
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/callback-server.ts close()
// rejects a pending wait. The shared outcome needs the same release here.
func TestOpenAICodexCallbackServerCloseUnblocksWait(t *testing.T) {
	useFreeOAuthCallbackPort(t)
	server := StartOpenAICodexCallbackServer("state")
	if server.unavailable {
		t.Fatal("the free callback port could not be bound")
	}
	defer server.Close()

	waited := make(chan bool, 1)
	go func() {
		_, ok := server.WaitForCode()
		waited <- ok
	}()
	server.Close()
	select {
	case ok := <-waited:
		if ok {
			t.Fatal("Close returned a code for a wait that never received a callback")
		}
	case <-time.After(time.Second):
		t.Fatal("Close left WaitForCode blocked")
	}
}

// Cancelling the login context must release LoginOpenAICodex even when the
// manual prompt never settles: both the callback wait and the manual read
// race ctx.Done, as the ChatGPT flow now does (H17).
func TestLoginOpenAICodexCancelReleasesWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	release := make(chan struct{})
	defer func() { close(release) }()
	var enteredOnce sync.Once
	interaction := &AuthInteraction{
		Ctx: ctx,
		Prompt: func(AuthPrompt) (string, error) {
			enteredOnce.Do(func() { close(entered) })
			<-release
			return "", errors.New("prompt released")
		},
	}
	done := make(chan error, 1)
	go func() {
		_, err := LoginOpenAICodex(interaction)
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
