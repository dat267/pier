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

// Reference: pi v1.5.2 (b4afdddf) auth/oauth/callback-server.ts sendPage sets
// cache-control: no-store, answers a claimed or settled sign-in with 409, ends
// the wait with a failure when the provider redirects with ?error=, and writes
// "Signed in to <provider>. You may now close this page." on success. The Codex
// and ChatGPT servers differed on all four. pi v1.11.0 cd55b232b makes the
// ChatGPT server write "Signed in to ChatGPT." as well.
func TestOAuthCallbackPagesMatchTheSharedServer(t *testing.T) {
	fetch := func(t *testing.T, target string) (*http.Response, string) {
		t.Helper()
		response, err := http.Get(target)
		if err != nil {
			t.Fatalf("GET %s: %v", target, err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		return response, string(body)
	}

	t.Run("codex success", func(t *testing.T) {
		useFreeOAuthCallbackPort(t)
		server := StartOpenAICodexCallbackServer("st-success")
		defer server.Close()
		response, body := fetch(t, openAICodexRedirectURI()+"?code=the-code&state=st-success")
		if response.StatusCode != http.StatusOK ||
			!strings.Contains(body, "Signed in to OpenAI. You may now close this page.") {
			t.Fatalf("status %d body %q", response.StatusCode, body)
		}
		if got := response.Header.Get("cache-control"); got != "no-store" {
			t.Fatalf("cache-control = %q", got)
		}
		if code, ok := server.WaitForCode(); !ok || code != "the-code" {
			t.Fatalf("code = %q ok = %v", code, ok)
		}
	})

	t.Run("codex denied authorization", func(t *testing.T) {
		useFreeOAuthCallbackPort(t)
		server := StartOpenAICodexCallbackServer("st-denied")
		defer server.Close()
		response, body := fetch(t, openAICodexRedirectURI()+
			"?error=access_denied&error_description=The+user+denied+the+request&state=st-denied")
		if response.StatusCode != http.StatusBadRequest ||
			!strings.Contains(body, "OpenAI authorization failed.") ||
			!strings.Contains(body, "The user denied the request") {
			t.Fatalf("status %d body %q", response.StatusCode, body)
		}
		if got := response.Header.Get("cache-control"); got != "no-store" {
			t.Fatalf("cache-control = %q", got)
		}
		if _, ok := server.WaitForCode(); ok {
			t.Fatal("the wait did not end with a failure")
		}
		if err := server.LastError(); err == nil || err.Error() != "OpenAI authorization failed: The user denied the request" {
			t.Fatalf("lastErr = %v", err)
		}
		replay, _ := fetch(t, openAICodexRedirectURI()+"?code=other&state=st-denied")
		if replay.StatusCode != http.StatusConflict {
			t.Fatalf("replay status = %d", replay.StatusCode)
		}
	})

	t.Run("chatgpt success", func(t *testing.T) {
		useFreeOAuthCallbackPort(t)
		server, err := StartOpenAIChatGPTCallbackServer("st-chatgpt")
		if err != nil {
			t.Skipf("the fixed callback port is unavailable: %v", err)
		}
		defer server.Close()
		response, body := fetch(t, OpenAIChatGPTRedirectURI()+"?code=the-code&state=st-chatgpt&client_id=oaiapp_x")
		if response.StatusCode != http.StatusOK ||
			!strings.Contains(body, "Signed in to ChatGPT. You may now close this page.") {
			t.Fatalf("status %d body %q", response.StatusCode, body)
		}
		if got := response.Header.Get("cache-control"); got != "no-store" {
			t.Fatalf("cache-control = %q", got)
		}
	})
}

// Reference: openai-codex.ts (b4afdddf) awaits the callback wait, whose
// rejection the login rethrows, so a denied authorization fails the login. The
// port fell through to the paste prompt and waited for input instead.
func TestLoginOpenAICodexFailsWhenTheBrowserDeniesAuthorization(t *testing.T) {
	useFreeOAuthCallbackPort(t)
	authorize := make(chan string, 1)
	promptStarted := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := LoginOpenAICodex(&AuthInteraction{
			Ctx: context.Background(),
			Prompt: func(prompt AuthPrompt) (string, error) {
				select {
				case <-promptStarted:
				default:
					close(promptStarted)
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
		done <- err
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
	target := openAICodexRedirectURI() + "?error=access_denied&error_description=Denied&state=" +
		url.QueryEscape(parsed.Query().Get("state"))
	response, getErr := http.Get(target)
	if getErr != nil {
		t.Fatalf("callback: %v", getErr)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()

	select {
	case loginErr := <-done:
		if loginErr == nil || loginErr.Error() != "OpenAI authorization failed: Denied" {
			t.Fatalf("login err = %v", loginErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the login did not fail after the denied authorization")
	}
}

// Reference: openai-chatgpt.ts:94-100 (fb0fe823) answers any path that is not
// CALLBACK_PATH with `sendHtml(response, 404, oauthErrorHtml("Callback route
// not found."))`, and it runs that handler for every request on the loopback
// port. The port registered only CALLBACK_PATH on an http.ServeMux, so a
// browser that asked for another path (a favicon, a stray probe) got Go's
// text/plain "404 page not found" instead of the page the reference renders
// (D650 is the row for that difference; this test is what reproduces it).
func TestChatGPTCallbackAnswersAnUnknownPathWithItsErrorPage(t *testing.T) {
	useFreeOAuthCallbackPort(t)
	server, err := StartOpenAIChatGPTCallbackServer("st-route")
	if err != nil {
		t.Skipf("the fixed callback port is unavailable: %v", err)
	}
	defer server.Close()
	defer server.CancelWait()

	base := OpenAIChatGPTRedirectURI()
	wrongPath := base[:len(base)-len(OpenAIChatGPTCallbackPath)] + "/not-the-callback"
	response, err := http.Get(wrongPath)
	if err != nil {
		t.Fatalf("GET %s: %v", wrongPath, err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()

	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.StatusCode)
	}
	if got := response.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want the rendered error page", got)
	}
	if !strings.Contains(string(body), "Callback route not found.") {
		t.Fatalf("body = %q, want the rendered %q page", body, "Callback route not found.")
	}
	// The reference serves this page before it reads the query, so the wait is
	// still outstanding and no result was delivered.
	if server.isSettled() {
		t.Fatal("a request for another path settled the callback")
	}
}

// Reference: openai-chatgpt.ts:139 (`requestToken`) reports
// `OpenAI OAuth token request failed (${status}): ${responseBody || response.statusText}`,
// and openai-codex.ts:125 (`readTokenResponse`) reports the same shape with
// `${text || response.statusText}`. Both therefore name the HTTP reason phrase
// when the endpoint sends no body, which is what a proxy or a rejected request
// with an empty payload produces.
//
// pier dropped that fallback in both readers: the ChatGPT flow left the message
// ending in "failed (500): " with nothing after it, and the Codex flow repeated
// the code ("failed (500): 500 Internal Server Error") because it fell back to
// `response.Status` instead of the reason phrase (D651 is that row).
func TestOpenAITokenErrorsNameTheReasonPhraseWithoutABody(t *testing.T) {
	t.Run("chatgpt", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer server.Close()
		previous := OpenAIChatGPTTokenURL
		OpenAIChatGPTTokenURL = server.URL
		defer func() { OpenAIChatGPTTokenURL = previous }()

		_, err := requestOpenAIChatGPTToken(context.Background(), url.Values{"grant_type": {"authorization_code"}})
		if err == nil {
			t.Fatal("an empty-bodied 500 was accepted")
		}
		if want := "OpenAI OAuth token request failed (500): Internal Server Error"; err.Error() != want {
			t.Fatalf("err = %q, want %q", err, want)
		}
	})

	t.Run("codex", func(t *testing.T) {
		response := &http.Response{
			StatusCode: http.StatusInternalServerError,
			Status:     "500 Internal Server Error",
			Body:       io.NopCloser(strings.NewReader("")),
		}
		_, err := ReadOpenAICodexTokenResponse(response, "exchange")
		if err == nil {
			t.Fatal("an empty-bodied 500 was accepted")
		}
		if want := "OpenAI Codex token exchange failed (500): Internal Server Error"; err.Error() != want {
			t.Fatalf("err = %q, want %q", err, want)
		}
	})

	// A body still wins over the reason phrase, and keeps its own bytes.
	t.Run("body wins", func(t *testing.T) {
		response := &http.Response{
			StatusCode: http.StatusBadGateway,
			Status:     "502 Bad Gateway",
			Body:       io.NopCloser(strings.NewReader("upstream said no")),
		}
		_, err := ReadOpenAICodexTokenResponse(response, "refresh")
		if err == nil || err.Error() != "OpenAI Codex token refresh failed (502): upstream said no" {
			t.Fatalf("err = %v", err)
		}
	})
}
