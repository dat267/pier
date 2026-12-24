package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Tests for auth/oauth/openrouter.ts.

func TestParseOpenRouterAuthorizationInput(t *testing.T) {
	cases := []struct {
		input string
		code  string
		ok    bool
	}{
		{"", "", false},
		{"http://127.0.0.1:1234/oauth/callback/uuid?code=abc", "abc", true},
		{"http:///127.0.0.1:1234/oauth/callback/uuid?code=abc", "abc", true},
		{"?code=abc", "abc", true},
		{"code=abc", "abc", true},
		{"raw-code", "raw-code", true},
		{"http://127.0.0.1:1234/oauth/callback/uuid", "", false},
		{"  code=abc  ", "abc", true},
		{"\uFEFFcode=abc\uFEFF", "abc", true},
		// new URL() parses an absolute URL whatever its scheme, host or not, so
		// these read the code from the URL branch. Requiring a Host sent them to the
		// code= branch, which then found none.
		{"javascript:alert(1)?code=x", "x", true},
		{"file:///cb?code=f", "f", true},
		{"mailto:a?code=m", "m", true},
		// An absolute URL with no code and no "code=" is not a code at all.
		{"javascript:alert(1)", "", false},
	}
	for _, testCase := range cases {
		code, ok := ParseOpenRouterAuthorizationInput(testCase.input)
		if code != testCase.code || ok != testCase.ok {
			t.Errorf("ParseOpenRouterAuthorizationInput(%q) = %q/%v, want %q/%v",
				testCase.input, code, ok, testCase.code, testCase.ok)
		}
	}
}

func TestOpenRouterErrorDetail(t *testing.T) {
	cases := []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"error_description": "desc"}, "desc"},
		{map[string]any{"message": "msg"}, "msg"},
		{map[string]any{"error": "code"}, "code"},
		{map[string]any{"error": map[string]any{"message": "nested"}}, "nested"},
		{map[string]any{"error": map[string]any{"code": 1}}, ""},
		{map[string]any{}, ""},
	}
	for _, testCase := range cases {
		if got := openRouterErrorDetail(testCase.body); got != testCase.want {
			t.Errorf("openRouterErrorDetail(%#v) = %q, want %q", testCase.body, got, testCase.want)
		}
	}
}

func TestExchangeOpenRouterAuthorizationCode(t *testing.T) {
	var captured map[string]string
	var capturedBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		raw, _ := io.ReadAll(request.Body)
		capturedBody = raw
		_ = json.Unmarshal(raw, &captured)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"key":"sk-or-permanent"}`))
	}))
	defer server.Close()

	withOpenRouterTokenURL(t, server.URL, func() {
		credential, err := ExchangeOpenRouterAuthorizationCode(context.Background(), "code-1", "verifier-1")
		if err != nil {
			t.Fatal(err)
		}
		if credential.Access != "sk-or-permanent" || credential.Refresh != "" {
			t.Fatalf("credential = %+v", credential)
		}
		// OpenRouter keys do not expire.
		if credential.Expires != 9007199254740991 {
			t.Fatalf("expires = %d", credential.Expires)
		}
		if captured["code"] != "code-1" || captured["code_verifier"] != "verifier-1" ||
			captured["code_challenge_method"] != "S256" {
			t.Fatalf("body = %#v", captured)
		}
		// The reference sends the keys in object-literal order
		// (oauth/openrouter.ts: `{ code, code_verifier, code_challenge_method }`).
		if want := `{"code":"code-1","code_verifier":"verifier-1","code_challenge_method":"S256"}`; string(capturedBody) != want {
			t.Fatalf("body bytes = %s, want %s", capturedBody, want)
		}
	})

	// Failure details come from the body.
	failServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = writer.Write([]byte(`{"error_description":"bad code"}`))
	}))
	defer failServer.Close()
	withOpenRouterTokenURL(t, failServer.URL, func() {
		_, err := ExchangeOpenRouterAuthorizationCode(context.Background(), "c", "v")
		if err == nil || err.Error() != "OpenRouter OAuth key exchange failed (HTTP 401): bad code" {
			t.Fatalf("err = %v", err)
		}
	})

	// A success without a key reports upstream's message.
	emptyServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"other":true}`))
	}))
	defer emptyServer.Close()
	withOpenRouterTokenURL(t, emptyServer.URL, func() {
		_, err := ExchangeOpenRouterAuthorizationCode(context.Background(), "c", "v")
		if err == nil || err.Error() != `OpenRouter OAuth response carries no "key"` {
			t.Fatalf("err = %v", err)
		}
	})

	// Invalid JSON on a success is an error.
	badJSON := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write([]byte("not json"))
	}))
	defer badJSON.Close()
	withOpenRouterTokenURL(t, badJSON.URL, func() {
		_, err := ExchangeOpenRouterAuthorizationCode(context.Background(), "c", "v")
		if err == nil || err.Error() != "OpenRouter OAuth returned invalid JSON" {
			t.Fatalf("err = %v", err)
		}
	})

	// A cancelled context reports the cancellation.
	cancelled := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"key":"k"}`))
	}))
	defer cancelled.Close()
	withOpenRouterTokenURL(t, cancelled.URL, func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := ExchangeOpenRouterAuthorizationCode(ctx, "c", "v"); err == nil ||
			err.Error() != "Login cancelled" {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestOpenRouterCallbackServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"key":"sk-from-callback"}`))
	}))
	defer server.Close()

	withOpenRouterTokenURL(t, server.URL, func() {
		callback, err := StartOpenRouterCallbackServer(context.Background(), "/oauth/callback/test", "verifier-1")
		if err != nil {
			t.Fatal(err)
		}
		defer callback.Close()
		if !strings.HasPrefix(callback.CallbackURL, "http://127.0.0.1:") {
			t.Fatalf("callback url = %s", callback.CallbackURL)
		}

		// A wrong path is refused (the method check is in
		// TestOpenRouterCallbackServerErrors).
		response, err := http.Get(strings.Replace(callback.CallbackURL, "/oauth/callback/test", "/other", 1))
		if err != nil {
			t.Fatal(err)
		}
		wrongPathBody, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound || !strings.Contains(string(wrongPathBody), "Callback route not found.") {
			t.Fatalf("wrong path status = %d body = %q", response.StatusCode, wrongPathBody)
		}

		// The real callback performs the exchange and settles.
		response, err = http.Get(callback.CallbackURL + "?code=abc")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "Signed in to OpenRouter") {
			t.Fatalf("status = %d body = %q", response.StatusCode, body)
		}
		credential, err := callback.WaitForCredential()
		if err != nil || credential == nil || credential.Access != "sk-from-callback" {
			t.Fatalf("credential = %+v err = %v", credential, err)
		}

		// Once the exchange settled, the one-shot server stops listening (the
		// 409 path only covers a callback while its exchange is in flight), so a
		// repeat request either cannot connect or is refused as already used.
		response, err = http.Get(callback.CallbackURL + "?code=abc")
		if err == nil {
			response.Body.Close()
			if response.StatusCode != http.StatusConflict {
				t.Fatalf("status = %d", response.StatusCode)
			}
		}
	})
}

func TestOpenRouterCallbackServerManualHandover(t *testing.T) {
	// Cancelling the wait hands over to manual entry with no credential.
	callback, err := StartOpenRouterCallbackServer(context.Background(), "/oauth/callback/manual", "verifier")
	if err != nil {
		t.Fatal(err)
	}
	defer callback.Close()
	go callback.CancelWait()
	credential, err := callback.WaitForCredential()
	if err != nil || credential != nil {
		t.Fatalf("credential = %+v err = %v", credential, err)
	}
	// Cancelling again is a no-op.
	callback.CancelWait()
}

func TestOpenRouterCallbackServerErrors(t *testing.T) {
	// A denied authorization settles with an error and serves the failure page.
	callback, err := StartOpenRouterCallbackServer(context.Background(), "/oauth/callback/denied", "verifier")
	if err != nil {
		t.Fatal(err)
	}
	defer callback.Close()
	response, err := http.Get(callback.CallbackURL + "?error=access_denied&error_description=nope")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	// The reference's shared callback handler words every page, so OpenRouter
	// says "<provider> authorization failed." like the other providers
	// (auth/oauth/callback-server.ts: `\`${providerName} authorization failed.\``).
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "OpenRouter authorization failed.") {
		t.Fatalf("status = %d body = %q", response.StatusCode, body)
	}
	if !strings.Contains(string(body), "nope") {
		t.Fatalf("denied page dropped the description: %q", body)
	}
	// A callback that arrives while the exchange holds the claim is refused by
	// the shared wording (callback-server.ts: "This sign-in has already been
	// handled.").
	claimed, err := StartOpenRouterCallbackServer(context.Background(), "/oauth/callback/claimed", "verifier")
	if err != nil {
		t.Fatal(err)
	}
	defer claimed.Close()
	if !claimed.claim() {
		t.Fatal("claim() refused a fresh callback")
	}
	duplicate, err := http.Get(claimed.CallbackURL + "?code=again")
	if err != nil {
		t.Fatal(err)
	}
	duplicateBody, _ := io.ReadAll(duplicate.Body)
	duplicate.Body.Close()
	if duplicate.StatusCode != http.StatusConflict || !strings.Contains(string(duplicateBody), "This sign-in has already been handled.") {
		t.Fatalf("duplicate status = %d body = %q", duplicate.StatusCode, duplicateBody)
	}
	_, err = callback.WaitForCredential()
	if err == nil || err.Error() != "OpenRouter authorization failed: nope" {
		t.Fatalf("err = %v", err)
	}

	// A missing code serves a failure page but does not settle.
	callback2, err := StartOpenRouterCallbackServer(context.Background(), "/oauth/callback/nocode", "verifier")
	if err != nil {
		t.Fatal(err)
	}
	defer callback2.Close()
	response, err = http.Get(callback2.CallbackURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "Missing authorization code.") {
		t.Fatalf("status = %d body = %q", response.StatusCode, body)
	}
	// A non-GET request is not the callback route.
	post, err := http.Post(callback2.CallbackURL+"?code=x", "text/plain", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	postBody, _ := io.ReadAll(post.Body)
	post.Body.Close()
	if post.StatusCode != http.StatusNotFound || !strings.Contains(string(postBody), "Callback route not found.") {
		t.Fatalf("post status = %d body = %q", post.StatusCode, postBody)
	}
	// A failed exchange serves the shared "sign-in failed" page.
	failServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = writer.Write([]byte(`{"error_description":"bad code"}`))
	}))
	defer failServer.Close()
	withOpenRouterTokenURL(t, failServer.URL, func() {
		callback3, err := StartOpenRouterCallbackServer(context.Background(), "/oauth/callback/failed", "verifier")
		if err != nil {
			t.Fatal(err)
		}
		defer callback3.Close()
		exchanged, err := http.Get(callback3.CallbackURL + "?code=bad")
		if err != nil {
			t.Fatal(err)
		}
		exchangedBody, _ := io.ReadAll(exchanged.Body)
		exchanged.Body.Close()
		if exchanged.StatusCode != http.StatusBadGateway || !strings.Contains(string(exchangedBody), "OpenRouter sign-in failed.") {
			t.Fatalf("exchange status = %d body = %q", exchanged.StatusCode, exchangedBody)
		}
		if !strings.Contains(string(exchangedBody), "bad code") {
			t.Fatalf("exchange page dropped the detail: %q", exchangedBody)
		}
		if _, err := callback3.WaitForCredential(); err == nil {
			t.Fatal("failed exchange did not settle with an error")
		}
	})
	callback2.CancelWait()
	if credential, err := callback2.WaitForCredential(); credential != nil || err != nil {
		t.Fatalf("credential = %+v err = %v", credential, err)
	}
}

func TestOpenRouterAuthorizeURL(t *testing.T) {
	authURL := OpenRouterAuthorizeURL("http://127.0.0.1:5555/oauth/callback/x", "challenge-1")
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Host != "openrouter.ai" || parsed.Path != "/auth" {
		t.Fatalf("url = %s", authURL)
	}
	query := parsed.Query()
	if query.Get("callback_url") != "http://127.0.0.1:5555/oauth/callback/x" ||
		query.Get("code_challenge") != "challenge-1" ||
		query.Get("code_challenge_method") != "S256" {
		t.Fatalf("query = %v", query)
	}
}

func TestLoginOpenRouterManualPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"key":"sk-manual"}`))
	}))
	defer server.Close()

	withOpenRouterTokenURL(t, server.URL, func() {
		var notified []AuthEvent
		credential, err := LoginOpenRouter(&AuthInteraction{
			Ctx: context.Background(),
			Prompt: func(prompt AuthPrompt) (string, error) {
				if prompt.Type != AuthPromptManualCode {
					t.Errorf("prompt type = %s", prompt.Type)
				}
				return "code=manual-code", nil
			},
			Notify: func(event AuthEvent) { notified = append(notified, event) },
		})
		if err != nil {
			t.Fatal(err)
		}
		if credential.Access != "sk-manual" {
			t.Fatalf("credential = %+v", credential)
		}
		// A progress event announcing the callback URL, the auth URL, and the
		// exchange progress.
		if len(notified) != 3 || notified[0].Type != AuthEventProgress ||
			!strings.Contains(notified[0].Message, "Listening for OpenRouter OAuth callback") ||
			notified[1].Type != AuthEventAuthURL || notified[2].Type != AuthEventProgress {
			t.Fatalf("notifications = %+v", notified)
		}
	})

	// Without a code the flow reports upstream's message.
	withOpenRouterTokenURL(t, server.URL, func() {
		_, err := LoginOpenRouter(&AuthInteraction{
			Ctx:    context.Background(),
			Prompt: func(AuthPrompt) (string, error) { return "   ", nil },
		})
		if err == nil || err.Error() != "Missing authorization code" {
			t.Fatalf("err = %v", err)
		}
	})
}

// Matches pinned pi/packages/ai/src/auth/oauth/callback-server.ts, which aborts
// the concurrent manual prompt when a browser callback wins.
func TestLoginOpenRouterCallbackUnblocksManualPrompt(t *testing.T) {
	tokenServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"key":"sk-callback"}`))
	}))
	defer tokenServer.Close()

	promptStarted := make(chan struct{})
	promptReturned := make(chan struct{})
	authURL := make(chan string, 1)
	loginDone := make(chan error, 1)
	withOpenRouterTokenURL(t, tokenServer.URL, func() {
		go func() {
			_, err := LoginOpenRouter(&AuthInteraction{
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
			loginDone <- err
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
		callbackURL, err := url.Parse(loginURL.Query().Get("callback_url"))
		if err != nil {
			t.Fatal(err)
		}
		callbackURL.RawQuery = url.Values{"code": {"browser-code"}}.Encode()
		response, err := http.Get(callbackURL.String())
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if err := <-loginDone; err != nil {
			t.Fatalf("LoginOpenRouter: %v", err)
		}
		select {
		case <-promptReturned:
		case <-time.After(time.Second):
			t.Fatal("browser callback returned without unblocking the manual prompt")
		}
	})
}

// Matches pinned callback-server.ts: callback settlement cancels the manual prompt,
// including when the server reports an authorization error.
func TestLoginOpenRouterCallbackErrorUnblocksManualPrompt(t *testing.T) {
	promptStarted := make(chan struct{})
	promptReturned := make(chan struct{})
	promptRelease := make(chan struct{})
	var releaseOnce sync.Once
	releasePrompt := func() { releaseOnce.Do(func() { close(promptRelease) }) }
	defer releasePrompt()
	authURL := make(chan string, 1)
	loginDone := make(chan error, 1)
	go func() {
		_, err := LoginOpenRouter(&AuthInteraction{
			Ctx: context.Background(),
			Prompt: func(prompt AuthPrompt) (string, error) {
				close(promptStarted)
				select {
				case <-prompt.Ctx.Done():
					close(promptReturned)
					return "", errors.New("prompt cancelled after callback error")
				case <-promptRelease:
					close(promptReturned)
					return "", errors.New("prompt was not cancelled")
				}
			},
			Notify: func(event AuthEvent) {
				if event.Type == AuthEventAuthURL {
					authURL <- event.URL
				}
			},
		})
		loginDone <- err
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
	callbackURL, err := url.Parse(loginURL.Query().Get("callback_url"))
	if err != nil {
		t.Fatal(err)
	}
	callbackURL.RawQuery = url.Values{"error": {"access_denied"}}.Encode()
	response, err := http.Get(callbackURL.String())
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if err := <-loginDone; err == nil || !strings.Contains(err.Error(), "OpenRouter authorization failed") {
		t.Fatalf("LoginOpenRouter error = %v", err)
	}
	select {
	case <-promptReturned:
	case <-time.After(time.Second):
		releasePrompt()
		<-promptReturned
		t.Fatal("callback error returned without unblocking the manual prompt")
	}
}

func TestOpenRouterOAuthDefinition(t *testing.T) {
	auth := OpenRouterOAuth()
	if auth.Name != "OpenRouter OAuth" || auth.LoginLabel != "Sign in with OpenRouter" || auth.IsSubscription {
		t.Fatalf("auth = %+v", auth)
	}
	credential := &OAuthCredential{Access: "sk-key"}
	refreshed, err := auth.Refresh(context.Background(), credential)
	if err != nil || refreshed != credential {
		t.Fatalf("refresh = %+v err = %v", refreshed, err)
	}
	modelAuth, err := auth.ToAuth(credential)
	if err != nil || modelAuth.APIKey != "sk-key" {
		t.Fatalf("model auth = %+v err = %v", modelAuth, err)
	}
	if _, err := auth.ToAuth(nil); err == nil {
		t.Fatal("nil credentials must be rejected")
	}
}

// withOpenRouterTokenURL points the key exchange at a test server.
func withOpenRouterTokenURL(t *testing.T, url string, run func()) {
	t.Helper()
	original := openRouterTokenURLValue
	openRouterTokenURLValue = url
	defer func() { openRouterTokenURLValue = original }()
	run()
}

// A completed callback answers the browser and settles the wait at once.
// Upstream auth/oauth/callback-server.ts (pi v1.5.0 f9a26365) finish only
// settles; the server closes later from the login's finally. Shutting the
// server down inside the handler made Shutdown wait out its whole timeout for
// the handler's own connection, delaying the page and the credential by 1s.
func TestOpenRouterCallbackSettlesWithoutWaitingForShutdown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"key":"sk-fast"}`))
	}))
	defer server.Close()
	withOpenRouterTokenURL(t, server.URL, func() {
		callback, err := StartOpenRouterCallbackServer(context.Background(), "/oauth/callback/fast", "verifier")
		if err != nil {
			t.Fatal(err)
		}
		defer callback.Close()
		start := time.Now()
		response, err := http.Get(callback.CallbackURL + "?code=abc")
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		credential, err := callback.WaitForCredential()
		if err != nil || credential == nil || credential.Access != "sk-fast" {
			t.Fatalf("credential = %+v, err = %v", credential, err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("callback took %v to answer and settle, want well under the 1s shutdown timeout", elapsed)
		}
	})
}

// Reference: pi v1.7.0 auth/oauth/callback-server.ts checks `claimed || settled`
// and sets `claimed = true` with no await between, so concurrent callbacks
// cannot both run `complete`. Go handlers run concurrently, so the check and
// the claim must be one step.
func TestOpenRouterCallbackServerExchangesConcurrentCallbacksOnce(t *testing.T) {
	var exchanges atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		exchanges.Add(1)
		time.Sleep(20 * time.Millisecond)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"key":"sk-once"}`))
	}))
	defer server.Close()

	withOpenRouterTokenURL(t, server.URL, func() {
		callback, err := StartOpenRouterCallbackServer(context.Background(), "/oauth/callback/once", "verifier")
		if err != nil {
			t.Fatal(err)
		}
		defer callback.Close()
		start := make(chan struct{})
		var wait sync.WaitGroup
		for range 16 {
			wait.Go(func() {
				<-start
				if response, err := http.Get(callback.CallbackURL + "?code=abc"); err == nil {
					_, _ = io.Copy(io.Discard, response.Body)
					_ = response.Body.Close()
				}
			})
		}
		close(start)
		wait.Wait()
		if got := exchanges.Load(); got != 1 {
			t.Fatalf("code exchanges = %d, want 1", got)
		}
	})
}

// encoding/json rejects a whole document holding a JSON number outside float64
// range, where JSON.parse keeps Infinity and the reference only rejects the
// member it reads (auth/oauth/openrouter.ts:81-86 catches the parse error,
// :101 reads `body.key`). A member the port never reads must not turn a
// successful key exchange into "invalid JSON" (D840).
func TestOpenRouterExchangeToleratesOutOfRangeNumbers(t *testing.T) {
	// A field neither side reads, out of range: the key still arrives.
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"key":"sk-or-permanent","x_quota":1e400}`))
	}))
	defer server.Close()
	withOpenRouterTokenURL(t, server.URL, func() {
		credential, err := ExchangeOpenRouterAuthorizationCode(context.Background(), "c", "v")
		if err != nil {
			t.Fatalf("an out-of-range field the port never reads discarded the key: %v", err)
		}
		if credential.Access != "sk-or-permanent" {
			t.Fatalf("access = %q, want the key", credential.Access)
		}
	})
	// A genuinely malformed document is still rejected.
	badServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`not json`))
	}))
	defer badServer.Close()
	withOpenRouterTokenURL(t, badServer.URL, func() {
		if _, err := ExchangeOpenRouterAuthorizationCode(context.Background(), "c", "v"); err == nil ||
			err.Error() != "OpenRouter OAuth returned invalid JSON" {
			t.Fatalf("err = %v, want the invalid-JSON error", err)
		}
	})
}

// A context that is cancelled between the server's entry check and its abort
// hook registration (the last Err call's result) must settle the wait as
// cancelled without a data race: the abort callback can run before the
// registration returns, and the teardown it starts must still see the hook it
// has to stop. Modelled with a first Err returning nil and Done closed, so the
// hook fires during startup every time.
type openRouterCancellingAtStartContext struct {
	calls atomic.Int32
	done  chan struct{}
}

func (c *openRouterCancellingAtStartContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *openRouterCancellingAtStartContext) Done() <-chan struct{}       { return c.done }
func (c *openRouterCancellingAtStartContext) Err() error {
	if c.calls.Add(1) == 1 {
		return nil
	}
	return context.Canceled
}
func (c *openRouterCancellingAtStartContext) Value(any) any { return nil }

// Reference: pi v1.10.0 23b38e60d auth/oauth/openrouter.ts loginOpenRouter
// cancels through the abort signal and settles the callback wait. Here the
// abort callback runs from a goroutine while Start still registers it, so the
// teardown fields it reads must be synchronized.
func TestOpenRouterCallbackServerCancelDuringStartIsRaceFree(t *testing.T) {
	done := make(chan struct{})
	close(done)
	ctx := &openRouterCancellingAtStartContext{done: done}
	server, err := StartOpenRouterCallbackServer(ctx, "/oauth/callback/probe", "verifier")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if _, waitErr := server.WaitForCredential(); !errors.Is(waitErr, errLoginCancelled) {
		t.Fatalf("waitErr = %v, want errLoginCancelled", waitErr)
	}
}
