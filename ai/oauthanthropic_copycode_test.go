package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Reference: pi v1.5.2 (b4afdddf) auth/oauth/anthropic.ts. `anthropicOAuth.login`
// first asks for a login method ("Browser login (default)" / "Copy code login
// (headless)"), and the headless path authorizes against
// COPY_CODE_REDIRECT_URI ("https://platform.claude.com/oauth/code/callback") and
// exchanges the pasted `code#state` with that same redirect URI. The port went
// straight to the browser flow, so a headless login was impossible.
func TestAnthropicOAuthOffersTheCopyCodeLogin(t *testing.T) {
	var tokenRequests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		raw, _ := io.ReadAll(request.Body)
		fields := map[string]any{}
		_ = json.Unmarshal(raw, &fields)
		tokenRequests = append(tokenRequests, fields)
		_, _ = writer.Write([]byte(`{"access_token":"a","refresh_token":"r","expires_in":3600}`))
	}))
	defer server.Close()

	previous := anthropicTokenURLValue
	anthropicTokenURLValue = server.URL
	defer func() { anthropicTokenURLValue = previous }()

	var notified []AuthEvent
	prompts := 0
	credential, err := AnthropicOAuth().Login(&AuthInteraction{
		Ctx: context.Background(),
		Prompt: func(prompt AuthPrompt) (string, error) {
			prompts++
			if prompt.Type == AuthPromptSelect {
				if prompt.Message != "Select Anthropic login method:" || len(prompt.SelectOptions) != 2 || prompt.Default != AnthropicBrowserLogin {
					t.Fatalf("select prompt = %+v", prompt)
				}
				return AnthropicCopyCodeLogin, nil
			}
			if prompt.Type != AuthPromptManualCode {
				t.Fatalf("prompt type = %q", prompt.Type)
			}
			// The headless path asks for the code Anthropic shows.
			if prompt.Placeholder != "code#state" {
				t.Fatalf("placeholder = %q, want code#state", prompt.Placeholder)
			}
			return "the-code#" + stateFromAuthorizeURL(t, notified), nil
		},
		Notify: func(event AuthEvent) { notified = append(notified, event) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if prompts != 2 {
		t.Fatalf("prompts = %d, want the method select and the code prompt", prompts)
	}
	if credential.Access != "a" || credential.Refresh != "r" {
		t.Fatalf("credential = %+v", credential)
	}
	if len(notified) != 2 || notified[0].Type != AuthEventAuthURL {
		t.Fatalf("notified = %+v", notified)
	}
	authorize, err := url.Parse(notified[0].URL)
	if err != nil {
		t.Fatal(err)
	}
	if got := authorize.Query().Get("redirect_uri"); got != AnthropicCopyCodeRedirectURI {
		t.Fatalf("authorize redirect_uri = %q, want %q", got, AnthropicCopyCodeRedirectURI)
	}
	state := authorize.Query().Get("state")
	if state == "" {
		t.Fatal("authorize URL has no state")
	}
	if len(tokenRequests) != 1 {
		t.Fatalf("token requests = %d", len(tokenRequests))
	}
	exchange := tokenRequests[0]
	if exchange["code"] != "the-code" || exchange["state"] != state {
		t.Fatalf("exchange = %+v", exchange)
	}
	if exchange["redirect_uri"] != AnthropicCopyCodeRedirectURI {
		t.Fatalf("exchange redirect_uri = %v, want %s", exchange["redirect_uri"], AnthropicCopyCodeRedirectURI)
	}
}

func stateFromAuthorizeURL(t *testing.T, notified []AuthEvent) string {
	t.Helper()
	if len(notified) == 0 || notified[0].Type != AuthEventAuthURL {
		t.Fatalf("no authorize URL: %+v", notified)
	}
	parsed, err := url.Parse(notified[0].URL)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Query().Get("state")
}

// The browser method stays the default and reports the loopback redirect URI.
func TestAnthropicOAuthBrowserLoginIsTheDefault(t *testing.T) {
	var notified []AuthEvent
	_, err := AnthropicOAuth().Login(&AuthInteraction{
		Ctx: context.Background(),
		Prompt: func(prompt AuthPrompt) (string, error) {
			if prompt.Type == AuthPromptSelect {
				return AnthropicBrowserLogin, nil
			}
			return "", context.Canceled
		},
		Notify: func(event AuthEvent) { notified = append(notified, event) },
	})
	if err == nil {
		t.Fatal("a cancelled manual prompt must fail the login")
	}
	if len(notified) == 0 || notified[0].Type != AuthEventAuthURL {
		t.Fatalf("notified = %+v", notified)
	}
	parsed, parseErr := url.Parse(notified[0].URL)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	if got := parsed.Query().Get("redirect_uri"); got != AnthropicRedirectURI && !strings.HasPrefix(got, "http://localhost:") {
		t.Fatalf("browser redirect_uri = %q", got)
	}
}

func TestAnthropicOAuthRejectsAnUnknownLoginMethod(t *testing.T) {
	_, err := AnthropicOAuth().Login(&AuthInteraction{
		Ctx:    context.Background(),
		Prompt: func(AuthPrompt) (string, error) { return "nope", nil },
	})
	if err == nil || err.Error() != "Unknown Anthropic login method: nope" {
		t.Fatalf("err = %v", err)
	}
}

// TestAnthropicCallbackServerAcceptsOnlyGetAndHandlesOnce pins the shared
// handler in pi v1.7.0 (fb0fe823) auth/oauth/callback-server.ts, which the
// Anthropic browser flow also uses: a non-GET request answers 404 "Callback
// route not found." before the code is read, and the `claimed || settled` check
// sits before the error branch, so any later callback answers 409 "This sign-in
// has already been handled."
//
// The port checked only the path and never tracked settlement, so a POSTed
// callback settled the wait and a second callback settled it again with a
// different code.
func TestAnthropicCallbackServerAcceptsOnlyGetAndHandlesOnce(t *testing.T) {
	server, err := StartOAuthCallbackServer("state", 0)
	if err != nil {
		t.Skipf("the callback port could not be bound: %v", err)
	}
	defer server.Close()
	base := strings.Replace(server.RedirectURI, "http://localhost", "http://"+oauthCallbackHost(), 1)

	settled := func() (OAuthAuthorizationInput, bool) {
		select {
		case value := <-server.result:
			return value, true
		default:
			return OAuthAuthorizationInput{}, false
		}
	}

	request, err := http.NewRequest(http.MethodPost, base+"?code=posted&state=state", strings.NewReader("code=posted&state=state"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("content-type", "application/x-www-form-urlencoded")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("POST status = %d, want %d", response.StatusCode, http.StatusNotFound)
	}
	if value, ok := settled(); ok {
		t.Fatalf("a POST settled the wait with %+v, want no settle", value)
	}

	get := func(query string) *http.Response {
		t.Helper()
		response, err := http.Get(base + query)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		return response
	}
	if status := get("?code=first&state=state").StatusCode; status != http.StatusOK {
		t.Fatalf("first GET status = %d, want %d", status, http.StatusOK)
	}
	if value, ok := settled(); !ok || value.Code != "first" {
		t.Fatalf("first GET settled with %+v (ok=%v), want code \"first\"", value, ok)
	}
	for _, query := range []string{"?code=second&state=state", "?error=denied&state=state"} {
		if status := get(query).StatusCode; status != http.StatusConflict {
			t.Fatalf("%s status = %d, want %d", query, status, http.StatusConflict)
		}
	}
	if value, ok := settled(); ok {
		t.Fatalf("a repeated callback settled the wait again with %+v", value)
	}
}

// pi v1.7.0 (fb0fe823) declares every OAuth token response as
// `{ ..., expires_in: number }` and computes
// `expires: Date.now() + expires_in * 1000 - skew` (auth/oauth/anthropic.ts:123-136,
// auth/oauth/radius.ts:121-131). `expires_in` is a JSON number, not an integer: a
// service that reports a fractional lifetime is valid there and yields the exact
// product. The port decoded it into `int64`, so encoding/json rejected the whole
// document and a successful exchange was reported as invalid JSON, discarding a
// token the server had just issued.
func TestOAuthTokenResponsesAcceptAFractionalExpiresIn(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"access_token":"at","refresh_token":"rt","expires_in":3600.5}`)
	}))
	defer server.Close()

	previous := anthropicTokenURLValue
	anthropicTokenURLValue = server.URL
	defer func() { anthropicTokenURLValue = previous }()

	before := time.Now().UnixMilli()
	credential, err := ExchangeAnthropicAuthorizationCode(context.Background(), "code", "state", "verifier", "redirect")
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if credential.Access != "at" || credential.Refresh != "rt" {
		t.Fatalf("credential = %+v", credential)
	}
	// The reference keeps the fraction: now + 3600500 - 300000.
	want := before + 3600_500 - 300_000
	if delta := credential.Expires - want; delta < -5_000 || delta > 5_000 {
		t.Fatalf("expires = %d, want about %d (delta %d)", credential.Expires, want, delta)
	}

	refreshed, err := RefreshAnthropicToken(context.Background(), "rt")
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if refreshed.Access != "at" {
		t.Fatalf("refreshed = %+v", refreshed)
	}
}

// Radius shares the shape (auth/oauth/radius.ts:121-131), so its token request is
// covered by the same regression.
func TestRadiusTokenAcceptsAFractionalExpiresIn(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"access_token":"at","refresh_token":"rt","expires_in":600.5,"scope":"s"}`)
	}))
	defer server.Close()

	before := time.Now().UnixMilli()
	credential, err := RequestRadiusOAuthToken(context.Background(), server.URL, map[string]string{"grant_type": "refresh_token"})
	if err != nil {
		t.Fatalf("radius token: %v", err)
	}
	if credential.Access != "at" || credential.Refresh != "rt" {
		t.Fatalf("credential = %+v", credential)
	}
	want := before + 600_500 - radiusTokenSkewMS
	if delta := credential.Expires - want; delta < -5_000 || delta > 5_000 {
		t.Fatalf("expires = %d, want about %d (delta %d)", credential.Expires, want, delta)
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/callback-server.ts close() calls
// finish({ error }), so a wait still pending is rejected. The port only shut
// the HTTP server down, leaving WaitForCode blocked until its context ended.
func TestAnthropicCallbackServerCloseUnblocksWait(t *testing.T) {
	server, err := StartOAuthCallbackServer("state", 0)
	if err != nil {
		t.Skipf("the callback port could not be bound: %v", err)
	}
	defer server.Close()

	waited := make(chan bool, 1)
	go func() {
		_, ok := server.WaitForCode(context.Background())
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
