package ai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Reference: pi v1.5.2 (b4afdddf) auth/oauth/radius.ts gives the callback
// server a complete hook that exchanges the code, so the browser sees
// "${providerName} sign-in failed." and the wait rejects when the exchange
// fails. Pier exchanged after the wait and had already answered the browser
// with the success page.
func TestRadiusBrowserLoginReportsAFailedExchangeOnTheBrowserPage(t *testing.T) {
	useFreeOAuthCallbackPort(t)
	gateway := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1/oauth":
			_, _ = writer.Write([]byte(`{"authorizationEndpoint":"http://` + request.Host + `/authorize"}`))
		case "/v1/oauth/token":
			writer.WriteHeader(http.StatusBadRequest)
			_, _ = writer.Write([]byte(`{"error":"invalid_grant","error_description":"code expired"}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gateway.Close()

	type loginResult struct {
		credential *OAuthCredential
		err        error
	}
	authorize := make(chan string, 1)
	done := make(chan loginResult, 1)
	go func() {
		credential, err := CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: gateway.URL}).Login(
			&AuthInteraction{
				Ctx: context.Background(),
				Prompt: func(prompt AuthPrompt) (string, error) {
					if prompt.Type == AuthPromptSelect {
						return RadiusLoginBrowser, nil
					}
					<-prompt.Ctx.Done()
					return "", prompt.Ctx.Err()
				},
				Notify: func(event AuthEvent) {
					if event.Type == AuthEventAuthURL {
						authorize <- event.URL
					}
				},
			})
		done <- loginResult{credential: credential, err: err}
	}()

	var authorizeURL string
	select {
	case authorizeURL = <-authorize:
	case <-time.After(5 * time.Second):
		t.Fatal("no authorize URL")
	}
	parsed, err := url.Parse(authorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Get(radiusRedirectURI() + "?code=the-code&state=" + url.QueryEscape(parsed.Query().Get("state")))
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusBadGateway ||
		!strings.Contains(string(body), "Radius sign-in failed.") ||
		!strings.Contains(string(body), "code expired") {
		t.Fatalf("callback page status %d body %q", response.StatusCode, string(body))
	}

	select {
	case result := <-done:
		if result.err == nil || !strings.Contains(result.err.Error(), "Radius OAuth token request failed: invalid_grant: code expired") {
			t.Fatalf("login = %+v, %v", result.credential, result.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the login did not finish")
	}
}

// Reference: pi v1.7.0 auth/oauth/callback-server.ts answers a second callback
// with 409 "This sign-in has already been handled." and never runs `complete`
// again, so a browser refresh cannot re-exchange the code.
func TestRadiusCallbackServerExchangesTheCodeOnce(t *testing.T) {
	useFreeOAuthCallbackPort(t)
	exchanges := 0
	server := StartRadiusCallbackServer(context.Background(), "state", func(string) (*OAuthCredential, error) {
		exchanges++
		return &OAuthCredential{}, nil
	})
	defer server.Close()
	if server.unavailable {
		t.Skip("the callback port could not be bound")
	}
	callback := radiusRedirectURI() + "?code=the-code&state=state"
	for i, want := range []int{http.StatusOK, http.StatusConflict} {
		response, err := http.Get(callback)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("callback %d status = %d, want %d", i+1, response.StatusCode, want)
		}
	}
	if exchanges != 1 {
		t.Fatalf("exchanges = %d, want 1", exchanges)
	}
}

// TestRadiusCallbackServerAcceptsOnlyGet pins the shared callback handler in
// pi v1.7.0 (fb0fe823) auth/oauth/callback-server.ts, which is the server the
// Radius flow gets: `if (request.method !== "GET" || url.pathname !==
// options.path)` answers 404 "Callback route not found." before the state and
// code are read, so a form-encoded POST never reaches the exchange. Every page
// it sends also carries `cache-control: no-store`, which pier's `sendPage` had
// dropped. Radius held its own handler and checked the path alone, so a POSTed
// code was exchanged and settled the login.
func TestRadiusCallbackServerAcceptsOnlyGet(t *testing.T) {
	useFreeOAuthCallbackPort(t)
	exchanges := 0
	server := StartRadiusCallbackServer(context.Background(), "state", func(string) (*OAuthCredential, error) {
		exchanges++
		return &OAuthCredential{}, nil
	})
	defer server.Close()
	if server.unavailable {
		t.Skip("the callback port could not be bound")
	}
	callback := radiusRedirectURI() + "?code=the-code&state=state"

	request, err := http.NewRequest(http.MethodPost, callback, strings.NewReader("code=the-code&state=state"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("content-type", "application/x-www-form-urlencoded")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("POST status = %d, want %d", response.StatusCode, http.StatusNotFound)
	}
	if !strings.Contains(string(body), "Callback route not found.") {
		t.Fatalf("POST body = %.80q, want the route-not-found page", body)
	}
	if got := response.Header.Get("cache-control"); got != "no-store" {
		t.Fatalf("POST cache-control = %q, want %q", got, "no-store")
	}
	if exchanges != 0 {
		t.Fatalf("exchanges = %d, want 0: a POST must not reach the exchange", exchanges)
	}

	// A GET still serves the page with the same header.
	response, err = http.Get(callback)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET status = %d, want %d", response.StatusCode, http.StatusOK)
	}
	if got := response.Header.Get("cache-control"); got != "no-store" {
		t.Fatalf("GET cache-control = %q, want %q", got, "no-store")
	}
	if exchanges != 1 {
		t.Fatalf("exchanges = %d, want 1", exchanges)
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/callback-server.ts builds the
// denial page as `oauthErrorHtml(`${providerName} authorization failed.`,
// description)` — the sentence names the provider and the provider's
// error_description goes to the details block. The Radius handler passed the
// description as the message and dropped the sentence.
func TestRadiusCallbackServerDenialPageNamesTheProvider(t *testing.T) {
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
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", response.StatusCode)
	}
	page := string(body)
	if !strings.Contains(page, "Radius authorization failed.") {
		t.Fatalf("page dropped the provider sentence: %q", page)
	}
	if !strings.Contains(page, "User refused") {
		t.Fatalf("page dropped the description: %q", page)
	}
	if strings.Contains(page, "<p>User refused</p>") {
		t.Fatalf("description rendered as the message instead of the details: %q", page)
	}
	// The shared handler words the state page "State mismatch." as well.
	mismatch, err := http.Get(radiusRedirectURI() + "?code=the-code&state=other")
	if err != nil {
		t.Fatal(err)
	}
	mismatchBody, _ := io.ReadAll(mismatch.Body)
	_ = mismatch.Body.Close()
	if mismatch.StatusCode != http.StatusBadRequest || !strings.Contains(string(mismatchBody), "State mismatch.") {
		t.Fatalf("state page = %d %q", mismatch.StatusCode, mismatchBody)
	}
	if strings.Contains(string(mismatchBody), "OAuth state mismatch.") {
		t.Fatalf("state page kept the port's own wording: %q", mismatchBody)
	}
}

// Reference: pi v1.11.0 a777bd5ff packages/ai/test/radius-oauth.test.ts.
// A stand-in Radius gateway recording each code exchange's form.
type radiusOAuthGatewayStub struct {
	server *httptest.Server
	mu     sync.Mutex
	forms  []url.Values
}

func newRadiusOAuthGatewayStub(t *testing.T) *radiusOAuthGatewayStub {
	t.Helper()
	stub := &radiusOAuthGatewayStub{}
	stub.server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1/oauth":
			_, _ = writer.Write([]byte(`{"authorizationEndpoint":"http://` + request.Host + `/authorize"}`))
		case "/v1/oauth/token":
			_ = request.ParseForm()
			form := url.Values{}
			for key, values := range request.Form {
				form[key] = append([]string(nil), values...)
			}
			stub.mu.Lock()
			stub.forms = append(stub.forms, form)
			stub.mu.Unlock()
			_, _ = writer.Write([]byte(`{"access_token":"access:` + form.Get("code") + `","refresh_token":"refresh","expires_in":3600}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

func (s *radiusOAuthGatewayStub) exchanges() []url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]url.Values(nil), s.forms...)
}

type radiusOAuthAppCatcher struct {
	uri      string
	decline  bool
	mu       sync.Mutex
	requests []AuthRedirectRequest
	caught   chan string
}

func newRadiusOAuthAppCatcher() *radiusOAuthAppCatcher {
	return &radiusOAuthAppCatcher{
		uri:    "http://127.0.0.1:8080/auth/callback",
		caught: make(chan string, 1),
	}
}

func (c *radiusOAuthAppCatcher) catch(request AuthRedirectRequest) (*AuthRedirect, error) {
	c.mu.Lock()
	c.requests = append(c.requests, request)
	c.mu.Unlock()
	if c.decline {
		return nil, nil
	}
	return &AuthRedirect{URI: c.uri, Wait: func() (string, error) {
		select {
		case address := <-c.caught:
			return address, nil
		case <-request.Ctx.Done():
			return "", request.Ctx.Err()
		}
	}}, nil
}

func (c *radiusOAuthAppCatcher) deliver(params url.Values) {
	c.caught <- c.uri + "?" + params.Encode()
}

func (c *radiusOAuthAppCatcher) recorded() []AuthRedirectRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]AuthRedirectRequest(nil), c.requests...)
}

func radiusAuthorizeParams(t *testing.T, events []AuthEvent) (redirectURI, state, authorizeURL string) {
	t.Helper()
	for _, event := range events {
		if event.Type != AuthEventAuthURL {
			continue
		}
		parsed, err := url.Parse(event.URL)
		if err != nil {
			t.Fatal(err)
		}
		return parsed.Query().Get("redirect_uri"), parsed.Query().Get("state"), event.URL
	}
	t.Fatal("no auth_url event")
	return "", "", ""
}

// Reference: pi v1.11.0 a777bd5ff auth/oauth/radius.ts loginWithBrowser uses
// the app's redirect catcher first when it has one.
func TestRadiusBrowserLoginUsesTheAppRedirectCatcher(t *testing.T) {
	gateway := newRadiusOAuthGatewayStub(t)
	app := newRadiusOAuthAppCatcher()
	var events []AuthEvent
	prompts := 0
	credential, err := CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: gateway.server.URL}).Login(&AuthInteraction{
		Ctx: context.Background(),
		Prompt: func(prompt AuthPrompt) (string, error) {
			if prompt.Type == AuthPromptSelect {
				return RadiusLoginBrowser, nil
			}
			prompts++
			<-prompt.Ctx.Done()
			return "", prompt.Ctx.Err()
		},
		CatchRedirect: app.catch,
		Notify: func(event AuthEvent) {
			events = append(events, event)
			if event.Type == AuthEventAuthURL {
				redirectURI, state, _ := radiusAuthorizeParams(t, events)
				if redirectURI != app.uri {
					t.Errorf("authorize redirect_uri = %q, want %q", redirectURI, app.uri)
				}
				app.deliver(url.Values{"code": {"app-code"}, "state": {state}})
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if credential.Access != "access:app-code" {
		t.Fatalf("credential = %+v", credential)
	}
	requests := app.recorded()
	if len(requests) != 1 {
		t.Fatalf("catch requests = %d, want 1", len(requests))
	}
	if requests[0].Accepts != (AuthRedirectAccepts{Type: AuthRedirectAcceptLoopback}) {
		t.Fatalf("accepts = %+v", requests[0].Accepts)
	}
	redirectURI, state, _ := radiusAuthorizeParams(t, events)
	if requests[0].State == nil || *requests[0].State != state || redirectURI != app.uri {
		t.Fatalf("state = %v redirect_uri = %q", requests[0].State, redirectURI)
	}
	if requests[0].Ctx.Err() == nil {
		t.Fatal("catcher request was not aborted after the redirect was handled")
	}
	for _, event := range events {
		if event.Type == AuthEventProgress && strings.HasPrefix(event.Message, "Listening") {
			t.Fatalf("flow listened itself despite the caught redirect: %+v", events)
		}
	}
	exchanges := gateway.exchanges()
	if len(exchanges) != 1 || exchanges[0].Get("redirect_uri") != app.uri {
		t.Fatalf("exchanges = %v", exchanges)
	}
	if _, present := credential.Extra[RadiusCredentialGatewayKey]; !present {
		t.Fatalf("credential has no gateway: %+v", credential.Extra)
	}
	_ = prompts
}

// Reference: pi v1.11.0 a777bd5ff packages/ai/test/radius-oauth.test.ts.
func TestRadiusBrowserLoginRefusesACaughtRedirectInAnotherState(t *testing.T) {
	gateway := newRadiusOAuthGatewayStub(t)
	app := newRadiusOAuthAppCatcher()
	var events []AuthEvent
	_, err := CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: gateway.server.URL}).Login(&AuthInteraction{
		Ctx: context.Background(),
		Prompt: func(prompt AuthPrompt) (string, error) {
			if prompt.Type == AuthPromptSelect {
				return RadiusLoginBrowser, nil
			}
			<-prompt.Ctx.Done()
			return "", prompt.Ctx.Err()
		},
		CatchRedirect: app.catch,
		Notify: func(event AuthEvent) {
			events = append(events, event)
			if event.Type == AuthEventAuthURL {
				app.deliver(url.Values{"code": {"app-code"}, "state": {"other"}})
			}
		},
	})
	if err == nil || err.Error() != "State mismatch" {
		t.Fatalf("err = %v, want State mismatch", err)
	}
	if exchanges := gateway.exchanges(); len(exchanges) != 0 {
		t.Fatalf("exchanges = %v", exchanges)
	}
	if requests := app.recorded(); len(requests) != 1 || requests[0].Ctx.Err() == nil {
		t.Fatalf("requests = %+v", requests)
	}
}

// Reference: pi v1.11.0 a777bd5ff auth/oauth/radius.ts listens itself when the
// app cannot catch the redirect, and falls back to a free port.
func TestRadiusBrowserLoginListensWhenAppCannotCatchAndFallsBackToFreePort(t *testing.T) {
	t.Run("declined catcher", func(t *testing.T) {
		useFreeOAuthCallbackPort(t)
		gateway := newRadiusOAuthGatewayStub(t)
		app := newRadiusOAuthAppCatcher()
		app.decline = true
		var events []AuthEvent
		var callbackStatus int
		credential, err := CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: gateway.server.URL}).Login(&AuthInteraction{
			Ctx: context.Background(),
			Prompt: func(prompt AuthPrompt) (string, error) {
				if prompt.Type == AuthPromptSelect {
					return RadiusLoginBrowser, nil
				}
				<-prompt.Ctx.Done()
				return "", prompt.Ctx.Err()
			},
			CatchRedirect: app.catch,
			Notify: func(event AuthEvent) {
				events = append(events, event)
				if event.Type != AuthEventAuthURL {
					return
				}
				redirectURI, state, _ := radiusAuthorizeParams(t, events)
				parsed, parseErr := url.Parse(redirectURI)
				if parseErr != nil || parsed.Hostname() != "127.0.0.1" || parsed.Path != RadiusCallbackPath {
					t.Errorf("redirect_uri = %q (%v)", redirectURI, parseErr)
				}
				response, getErr := http.Get(redirectURI + "?code=own-code&state=" + url.QueryEscape(state))
				if getErr != nil {
					t.Errorf("callback: %v", getErr)
					return
				}
				callbackStatus = response.StatusCode
				_ = response.Body.Close()
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if credential.Access != "access:own-code" {
			t.Fatalf("credential = %+v", credential)
		}
		if callbackStatus != http.StatusOK {
			t.Fatalf("callback status = %d", callbackStatus)
		}
		requests := app.recorded()
		if len(requests) != 1 || requests[0].Ctx.Err() == nil {
			t.Fatalf("requests = %+v", requests)
		}
		exchanges := gateway.exchanges()
		if len(exchanges) != 1 || exchanges[0].Get("redirect_uri") != radiusRedirectURI() {
			t.Fatalf("exchanges = %v", exchanges)
		}
	})

	t.Run("fixed port occupied", func(t *testing.T) {
		useFreeOAuthCallbackPort(t)
		occupied := oauthCallbackPort(RadiusCallbackPort)
		holdPort(t, radiusCallbackHost, occupied)
		gateway := newRadiusOAuthGatewayStub(t)
		var events []AuthEvent
		var callbackStatus int
		credential, err := CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: gateway.server.URL}).Login(&AuthInteraction{
			Ctx: context.Background(),
			Prompt: func(prompt AuthPrompt) (string, error) {
				if prompt.Type == AuthPromptSelect {
					return RadiusLoginBrowser, nil
				}
				<-prompt.Ctx.Done()
				return "", prompt.Ctx.Err()
			},
			Notify: func(event AuthEvent) {
				events = append(events, event)
				if event.Type != AuthEventAuthURL {
					return
				}
				redirectURI, state, _ := radiusAuthorizeParams(t, events)
				parsed, parseErr := url.Parse(redirectURI)
				if parseErr != nil || parsed.Port() == "" || parsed.Port() == itoa(occupied) {
					t.Errorf("redirect_uri = %q, want a free port instead of %d", redirectURI, occupied)
				}
				response, getErr := http.Get(redirectURI + "?code=fallback-code&state=" + url.QueryEscape(state))
				if getErr != nil {
					t.Errorf("callback: %v", getErr)
					return
				}
				callbackStatus = response.StatusCode
				_ = response.Body.Close()
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if credential.Access != "access:fallback-code" || callbackStatus != http.StatusOK {
			t.Fatalf("credential = %+v status = %d", credential, callbackStatus)
		}
	})
}

func itoa(value int) string {
	return strconv.Itoa(value)
}

// Reference: pi v1.11.0 a777bd5ff packages/ai/test/radius-oauth.test.ts.
func TestRadiusBrowserLoginPasteFallback(t *testing.T) {
	cases := []struct {
		name       string
		paste      func(redirectURI, state string) string
		wantErr    string
		exchanges  int
		wantAccess string
	}{
		{
			name: "other state",
			paste: func(redirectURI, state string) string {
				return redirectURI + "?code=pasted-code&state=other"
			},
			wantErr: "State mismatch",
		},
		{
			name:    "not a url",
			paste:   func(string, string) string { return "pasted-code" },
			wantErr: "Expected the full address from the browser's address bar",
		},
		{
			name: "provider error",
			paste: func(redirectURI, state string) string {
				return redirectURI + "?error=access_denied&error_description=denied&state=" + url.QueryEscape(state)
			},
			wantErr: "Radius authorization failed: denied",
		},
		{
			name: "success",
			paste: func(redirectURI, state string) string {
				return redirectURI + "?code=pasted-code&state=" + url.QueryEscape(state)
			},
			exchanges:  1,
			wantAccess: "access:pasted-code",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			useFreeOAuthCallbackPort(t)
			gateway := newRadiusOAuthGatewayStub(t)
			var events []AuthEvent
			credential, err := CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: gateway.server.URL}).Login(&AuthInteraction{
				Ctx: context.Background(),
				Prompt: func(prompt AuthPrompt) (string, error) {
					if prompt.Type == AuthPromptSelect {
						return RadiusLoginBrowser, nil
					}
					redirectURI, state, _ := radiusAuthorizeParams(t, events)
					return testCase.paste(redirectURI, state), nil
				},
				Notify: func(event AuthEvent) { events = append(events, event) },
			})
			if testCase.wantErr != "" {
				if err == nil || err.Error() != testCase.wantErr {
					t.Fatalf("err = %v, want %q", err, testCase.wantErr)
				}
			} else if err != nil || credential.Access != testCase.wantAccess {
				t.Fatalf("credential = %+v err = %v", credential, err)
			}
			exchanges := gateway.exchanges()
			if len(exchanges) != testCase.exchanges {
				t.Fatalf("exchanges = %v, want %d", exchanges, testCase.exchanges)
			}
			if testCase.exchanges > 0 {
				redirectURI, _, _ := radiusAuthorizeParams(t, events)
				if exchanges[0].Get("redirect_uri") != redirectURI {
					t.Fatalf("exchange redirect_uri = %q, want %q", exchanges[0].Get("redirect_uri"), redirectURI)
				}
			}
		})
	}
}

// Reference: pi v1.11.0 a777bd5ff packages/ai/test/radius-oauth.test.ts stops
// the app's catcher when the login is cancelled.
func TestRadiusBrowserLoginCancellationStopsTheAppCatcher(t *testing.T) {
	gateway := newRadiusOAuthGatewayStub(t)
	app := newRadiusOAuthAppCatcher()
	ctx, cancel := context.WithCancel(context.Background())
	var events []AuthEvent
	_, err := CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: gateway.server.URL}).Login(&AuthInteraction{
		Ctx: ctx,
		Prompt: func(prompt AuthPrompt) (string, error) {
			if prompt.Type == AuthPromptSelect {
				return RadiusLoginBrowser, nil
			}
			<-prompt.Ctx.Done()
			return "", prompt.Ctx.Err()
		},
		CatchRedirect: app.catch,
		Notify: func(event AuthEvent) {
			events = append(events, event)
			if event.Type == AuthEventAuthURL {
				cancel()
			}
		},
	})
	if err == nil || err.Error() != "Login cancelled" {
		t.Fatalf("err = %v, want Login cancelled", err)
	}
	requests := app.recorded()
	if len(requests) != 1 || requests[0].Ctx.Err() == nil {
		t.Fatalf("requests = %+v", requests)
	}
}

// Reference: pi v1.11.0 1d39ee368 auth/oauth/radius.ts names the app's product
// on the authorization request and the device flow.
func TestRadiusOAuthNamesTheProduct(t *testing.T) {
	var devices []url.Values
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1/oauth":
			_, _ = writer.Write([]byte(`{"authorizationEndpoint":"http://` + request.Host + `/authorize"}`))
		case "/v1/oauth/device":
			_ = request.ParseForm()
			mu.Lock()
			devices = append(devices, request.Form)
			mu.Unlock()
			writer.WriteHeader(http.StatusBadRequest)
			_, _ = writer.Write([]byte(`{"error":"invalid_request"}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	useFreeOAuthCallbackPort(t)
	oauth := CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: server.URL, Product: "pi-roam"})

	ctx, cancel := context.WithCancel(context.Background())
	var authorize *url.URL
	_, err := oauth.Login(&AuthInteraction{
		Ctx: ctx,
		Prompt: func(prompt AuthPrompt) (string, error) {
			if prompt.Type == AuthPromptSelect {
				return RadiusLoginBrowser, nil
			}
			<-prompt.Ctx.Done()
			return "", prompt.Ctx.Err()
		},
		Notify: func(event AuthEvent) {
			if event.Type != AuthEventAuthURL {
				return
			}
			authorize, _ = url.Parse(event.URL)
			cancel()
		},
	})
	if err == nil {
		t.Fatal("cancelled login succeeded")
	}
	if authorize == nil || authorize.Query().Get("product") != "pi-roam" {
		t.Fatalf("authorize = %v", authorize)
	}

	_, err = oauth.Login(&AuthInteraction{
		Ctx:    context.Background(),
		Prompt: func(AuthPrompt) (string, error) { return RadiusLoginDevice, nil },
	})
	if err == nil || !strings.Contains(err.Error(), "invalid_request") {
		t.Fatalf("device login err = %v", err)
	}
	mu.Lock()
	got := append([]url.Values(nil), devices...)
	mu.Unlock()
	if len(got) != 1 || got[0].Get("product") != "pi-roam" {
		t.Fatalf("device forms = %v", got)
	}

	// Without a product nothing changes.
	plain := CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: server.URL})
	_, _ = plain.Login(&AuthInteraction{
		Ctx:    context.Background(),
		Prompt: func(AuthPrompt) (string, error) { return RadiusLoginDevice, nil },
	})
	mu.Lock()
	got = append([]url.Values(nil), devices...)
	mu.Unlock()
	if len(got) != 2 || got[1].Has("product") {
		t.Fatalf("plain device form = %v", got)
	}
}

// Reference: pi v1.11.0 a777bd5ff packages/ai/test/radius-oauth.test.ts names
// the browser login its method choice's default.
func TestRadiusOAuthSelectPromptNamesTheDefault(t *testing.T) {
	var asked []AuthPrompt
	oauth := CreateRadiusOAuth(RadiusOAuthOptions{Name: "Radius", Gateway: "https://radius.example"})
	_, err := oauth.Login(&AuthInteraction{
		Ctx: context.Background(),
		Prompt: func(prompt AuthPrompt) (string, error) {
			asked = append(asked, prompt)
			return "", errors.New("Login cancelled")
		},
	})
	if err == nil || err.Error() != "Login cancelled" {
		t.Fatalf("err = %v", err)
	}
	if len(asked) != 1 || asked[0].Type != AuthPromptSelect || asked[0].Default != RadiusLoginBrowser ||
		len(asked[0].SelectOptions) != 2 || asked[0].SelectOptions[0].ID != RadiusLoginBrowser || asked[0].SelectOptions[1].ID != RadiusLoginDevice {
		t.Fatalf("asked = %+v", asked)
	}
}
