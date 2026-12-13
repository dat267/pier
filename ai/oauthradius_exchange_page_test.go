package ai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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
				Ctx:    context.Background(),
				Prompt: func(AuthPrompt) (string, error) { return RadiusLoginBrowser, nil },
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
