package ai

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests for auth/oauth/{pkce,device-code,oauth-page,anthropic}.ts.

func TestOAuthCallbackServer(t *testing.T) {
	server, err := StartOAuthCallbackServer("expected-state", AnthropicCallbackPort)
	if err != nil {
		t.Skipf("loopback callback port unavailable: %v", err)
	}
	defer server.Close()
	if server.RedirectURI != AnthropicRedirectURI {
		t.Fatalf("redirect uri = %s", server.RedirectURI)
	}

	// A successful callback serves the success page and settles the wait.
	go func() {
		response, err := http.Get(AnthropicRedirectURI + "?code=abc&state=expected-state")
		if err == nil {
			response.Body.Close()
		}
	}()
	result, ok := server.WaitForCode(context.Background())
	if !ok || result.Code != "abc" || result.State != "expected-state" {
		t.Fatalf("result = %+v ok = %v", result, ok)
	}
	// Release the fixed callback port before binding it again below.
	server.Close()

	// A state mismatch serves the failure page and does not settle.
	server2, err := StartOAuthCallbackServer("expected-2", AnthropicCallbackPort)
	if err != nil {
		t.Skipf("loopback callback port unavailable: %v", err)
	}
	defer server2.Close()
	response, err := http.Get(AnthropicRedirectURI + "?code=abc&state=wrong")
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, 4096)
	read, _ := response.Body.Read(body)
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body[:read]), "Authentication failed") {
		t.Fatalf("status = %d body = %q", response.StatusCode, body[:read])
	}
	server2.CancelWait()
	if _, ok := server2.WaitForCode(context.Background()); ok {
		t.Fatal("a cancelled wait must not report a code")
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/callback-server.ts finishes the
// wait with the authorization error, so a denied browser sign-in ends the
// login instead of leaving it hanging on the manual paste prompt.
func TestOAuthCallbackServerErrorSettlesTheWait(t *testing.T) {
	server, err := StartOAuthCallbackServer("expected-state", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	response, err := http.Get(server.RedirectURI + "?error=access_denied&error_description=The+user+denied&state=expected-state")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("error callback status = %d, want 400", response.StatusCode)
	}

	waited := make(chan bool, 1)
	go func() {
		_, ok := server.WaitForCode(context.Background())
		waited <- ok
	}()
	select {
	case ok := <-waited:
		if ok {
			t.Fatal("an error callback reported a code")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the error callback did not settle the wait")
	}
	if err := server.WaitError(); err == nil || err.Error() != "Anthropic authorization failed: The user denied" {
		t.Fatalf("WaitError = %v, want the authorization failure", err)
	}
}

// Matches pinned pi/packages/ai/src/auth/oauth/callback-server.ts, which aborts
// the concurrent manual prompt when a browser callback wins.
func TestLoginAnthropicCallbackUnblocksManualPrompt(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write([]byte(`{"access_token":"callback-access","refresh_token":"callback-refresh","expires_in":60}`))
	}))
	defer server.Close()

	promptStarted := make(chan struct{})
	promptRelease := make(chan struct{})
	promptReturned := make(chan struct{})
	authURL := make(chan string, 1)
	loginDone := make(chan error, 1)
	withTokenURL(t, server.URL, func() {
		go func() {
			_, err := LoginAnthropic(&AuthInteraction{
				Ctx: context.Background(),
				Prompt: func(prompt AuthPrompt) (string, error) {
					close(promptStarted)
					select {
					case <-prompt.Ctx.Done():
						close(promptReturned)
						return "", errors.New("prompt cancelled after callback")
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
			close(promptRelease)
			t.Fatal("manual prompt did not start")
		}
		loginURL := <-authURL
		parsed, err := url.Parse(loginURL)
		if err != nil {
			t.Fatal(err)
		}
		redirectURI, err := url.Parse(parsed.Query().Get("redirect_uri"))
		if err != nil {
			t.Fatal(err)
		}
		callbackURL := redirectURI.String() + "?code=browser-code&state=" + url.QueryEscape(parsed.Query().Get("state"))
		response, err := http.Get(callbackURL)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if err := <-loginDone; err != nil {
			t.Fatalf("LoginAnthropic: %v", err)
		}
		select {
		case <-promptReturned:
		case <-time.After(100 * time.Millisecond):
			close(promptRelease)
			<-promptReturned
			t.Fatal("browser callback returned without unblocking the manual prompt")
		}
	})
}

// withTokenURL points the Anthropic token endpoint at a test server.
func withTokenURL(t *testing.T, url string, run func()) {
	t.Helper()
	original := anthropicTokenURLValue
	anthropicTokenURLValue = url
	defer func() { anthropicTokenURLValue = original }()
	run()
}

// A server bound to port 0 has to advertise the port it actually got: that URI is
// what the browser is sent back to.
func TestOAuthCallbackServerAdvertisesTheBoundPort(t *testing.T) {
	server, err := StartOAuthCallbackServer("state", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	parsed, err := url.Parse(server.RedirectURI)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Hostname() != "localhost" || parsed.Path != "/callback" {
		t.Fatalf("redirect uri = %s", server.RedirectURI)
	}
	port := parsed.Port()
	if port == "" || port == "0" {
		t.Fatalf("redirect uri names no bound port: %s", server.RedirectURI)
	}

	// The advertised URI is the one that answers.
	go func() {
		response, err := http.Get(server.RedirectURI + "?code=abc&state=state")
		if err == nil {
			response.Body.Close()
		}
	}()
	result, ok := server.WaitForCode(context.Background())
	if !ok || result.Code != "abc" {
		t.Fatalf("result = %+v ok = %v", result, ok)
	}
}

// The preferred port keeps the callback forwardable into a container or over SSH, so
// the login only moves to a free port when it cannot be bound (#10571). The browser
// then comes back to the free port, which is why the redirect URI follows it.
func TestAnthropicCallbackServerFallsBackToAFreePort(t *testing.T) {
	blocker, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(AnthropicCallbackPort))
	if err != nil {
		t.Skipf("port %d is already in use, so this cannot be set up: %v", AnthropicCallbackPort, err)
	}
	defer blocker.Close()

	server := startAnthropicCallbackServer("state")
	if server == nil {
		t.Fatal("no callback server was started")
	}
	defer server.Close()
	if server.RedirectURI == AnthropicRedirectURI {
		t.Fatalf("the occupied port was advertised anyway: %s", server.RedirectURI)
	}
	go func() {
		response, err := http.Get(server.RedirectURI + "?code=fallback&state=state")
		if err == nil {
			response.Body.Close()
		}
	}()
	result, ok := server.WaitForCode(context.Background())
	if !ok || result.Code != "fallback" {
		t.Fatalf("result = %+v ok = %v", result, ok)
	}
}

// The callback servers listen on loopback, but any local process can connect and
// send nothing; without ReadHeaderTimeout that connection holds a handler
// goroutine and a file descriptor for as long as it likes (gosec G112).
func TestOAuthCallbackServerDropsAStalledConnection(t *testing.T) {
	previous := oauthCallbackReadHeaderTimeout
	oauthCallbackReadHeaderTimeout = 50 * time.Millisecond
	t.Cleanup(func() { oauthCallbackReadHeaderTimeout = previous })

	server, err := StartOAuthCallbackServer("state", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	parsed, err := url.Parse(server.RedirectURI)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", net.JoinHostPort(oauthCallbackHost(), parsed.Port()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("the server answered a connection that sent no request")
	} else {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			t.Fatalf("the server kept a stalled connection open for %v", 2*time.Second)
		}
	}
}

// oauthTestPortSeq varies the candidate port between tests in one process.
var oauthTestPortSeq atomic.Uint64

// useFreeOAuthCallbackPort gives one test its own loopback port through
// PI_OAUTH_CALLBACK_PORT. The isolated gate runs each test in its own process,
// several at a time, and the providers' fixed port (1455, shared by the Codex and
// ChatGPT flows) cannot be bound twice: without an override those processes open
// the port, take each other's callbacks and fail as if the flow had hung. The
// candidate comes from the PID instead of an ephemeral port, so two concurrent
// isolated processes do not race to receive the same just-closed port.
func useFreeOAuthCallbackPort(t *testing.T) {
	t.Helper()
	base := int64(os.Getpid())*97 + int64(oauthTestPortSeq.Add(1))*7919
	for attempt := int64(0); attempt < 200; attempt++ {
		port := int(10000 + (base+attempt*997)%20000)
		listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			continue
		}
		if err := listener.Close(); err != nil {
			t.Fatalf("release the callback port: %v", err)
		}
		t.Setenv("PI_OAUTH_CALLBACK_PORT", strconv.Itoa(port))
		return
	}
	t.Fatal("find a free callback port")
}

// The override changes both the bound port and the advertised redirect URI, which
// the provider echoes back.
func TestOAuthCallbackPortOverride(t *testing.T) {
	t.Setenv("PI_OAUTH_CALLBACK_PORT", "23456")
	if got := oauthCallbackPort(OpenAICodexCallbackPort); got != 23456 {
		t.Fatalf("port = %d, want the override", got)
	}
	if got := openAICodexRedirectURI(); got != "http://localhost:23456/auth/callback" {
		t.Fatalf("codex redirect = %q", got)
	}
	if got := OpenAIChatGPTRedirectURI(); got != "http://"+OpenAIChatGPTCallbackHost+":23456"+OpenAIChatGPTCallbackPath {
		t.Fatalf("chatgpt redirect = %q", got)
	}
	t.Setenv("PI_OAUTH_CALLBACK_PORT", "not-a-port")
	if got := oauthCallbackPort(OpenAICodexCallbackPort); got != OpenAICodexCallbackPort {
		t.Fatalf("port = %d, want the fixed port for an invalid override", got)
	}
	t.Setenv("PI_OAUTH_CALLBACK_PORT", "")
	if got := oauthCallbackPort(OpenAICodexCallbackPort); got != OpenAICodexCallbackPort {
		t.Fatalf("port = %d, want the fixed port when unset", got)
	}
}

// TestShutdownCallbackServerClosesAPreconnectedSocket pins D787. A browser may
// open a connection ahead of time (a preconnect, or a spare keep-alive socket)
// and never send a request on it. `http.Server.Shutdown` only stops accepting and
// then waits on connections it considers active; a connection with no request yet
// is neither idle nor active to it, so it is not closed and Shutdown runs out its
// whole deadline. Every login that leaves such a socket therefore stalled a full
// second on the way out (pi v1.8.0 268d21d13, auth/oauth/callback-server.ts).
//
// Closing the server right after the login finishes does not cut the callback
// page off: the response is handed to the kernel before the close. The page is
// read before the server is dropped: Close resets a connection that still has a
// read outstanding, so reading afterwards raced the teardown and failed with
// "unexpected EOF" (2 of 3 shuffled -race -count=40 -cpu=1,4 runs).
func TestShutdownCallbackServerClosesAPreconnectedSocket(t *testing.T) {
	page := "Signed in. You may now close this page."
	settled := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(page))
		close(settled)
	})
	server := newOAuthCallbackHTTPServer(mux)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	addr := listener.Addr().String()

	// The browser's spare connection: dialed, never used.
	spare, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer spare.Close()

	// The real callback request.
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("GET /callback?code=c&state=s HTTP/1.1\r\nHost: localhost\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	<-settled

	// The browser still gets the whole page. Read it before the teardown: a read
	// racing Close sees a reset, which is what the flake was.
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != page {
		t.Fatalf("callback page = %q, want %q", string(body), page)
	}

	// The login is done; closing must not wait on the unused socket.
	start := time.Now()
	shutdownCallbackServer(server)
	elapsed := time.Since(start)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("closing took %v with one preconnected socket; it must not wait for it", elapsed)
	}
}

// TestWriteCallbackPageFlushesBeforeReturning pins D857. The callback handlers
// write a page and then settle the login, and settling stops the server:
// OpenRouter's finish spawns stopListening, whose Close drops every connection.
// net/http buffers a handler's body, so a page that has not been flushed is lost
// and the browser gets "EOF" instead of the denial page (CI failed with
// `Get "…/denied?error=access_denied…": EOF`). The window is too narrow to race
// reliably on a quiet machine, so this pins the invariant instead: the writer
// must have been flushed by the time the page writer returns.
func TestWriteCallbackPageFlushesBeforeReturning(t *testing.T) {
	recorder := &flushRecordingRecorder{ResponseRecorder: httptest.NewRecorder()}
	writeCallbackPage(recorder, http.StatusBadRequest, "<p>denied</p>")
	if !recorder.flushed {
		t.Fatal("writeCallbackPage did not flush; a settle before the server flushes would drop the page")
	}
	if got := recorder.Body.String(); got != "<p>denied</p>" {
		t.Fatalf("body = %q", got)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache-control = %q, want no-store", got)
	}
}

// flushRecordingRecorder records whether Flush was called.
type flushRecordingRecorder struct {
	*httptest.ResponseRecorder
	flushed bool
}

func (r *flushRecordingRecorder) Flush() {
	r.flushed = true
	r.ResponseRecorder.Flush()
}

// Reference: pi v1.11.0 a777bd5ff auth/oauth/callback-server.ts
// authorizationCodeFromRedirect reads a pasted or caught redirect address,
// checking state, the provider's error and the code in that order.
func TestAuthorizationCodeFromRedirect(t *testing.T) {
	cases := []struct {
		name    string
		address string
		state   string
		want    string
		wantErr string
	}{
		{name: "code", address: "http://127.0.0.1:1456/oauth/callback?code=abc&state=s1", state: "s1", want: "abc"},
		{name: "trimmed", address: "  http://127.0.0.1:1456/oauth/callback?code=abc&state=s1 \n", state: "s1", want: "abc"},
		{name: "no state", address: "http://127.0.0.1:1456/oauth/callback?code=abc", state: "", want: "abc"},
		{name: "other scheme", address: "custom:?code=abc&state=s1", state: "s1", want: "abc"},
		{name: "state mismatch", address: "http://127.0.0.1:1456/oauth/callback?code=abc&state=other", state: "s1", wantErr: "State mismatch"},
		{name: "error", address: "http://127.0.0.1:1456/oauth/callback?error=access_denied&error_description=Denied&state=s1", state: "s1", wantErr: "Radius authorization failed: Denied"},
		{name: "error no description", address: "http://127.0.0.1:1456/oauth/callback?error=access_denied&state=s1", state: "s1", wantErr: "Radius authorization failed: access_denied"},
		{name: "error empty description", address: "http://127.0.0.1:1456/oauth/callback?error=access_denied&error_description=&state=s1", state: "s1", wantErr: "Radius authorization failed: "},
		{name: "missing code", address: "http://127.0.0.1:1456/oauth/callback?state=s1", state: "s1", wantErr: "Missing authorization code"},
		{name: "not a url", address: "pasted-code", state: "s1", wantErr: "Expected the full address from the browser's address bar"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := AuthorizationCodeFromRedirect(testCase.address, "Radius", testCase.state)
			if testCase.wantErr != "" {
				if err == nil || err.Error() != testCase.wantErr {
					t.Fatalf("err = %v, want %q", err, testCase.wantErr)
				}
				return
			}
			if err != nil || got != testCase.want {
				t.Fatalf("code = %q err = %v, want %q", got, err, testCase.want)
			}
		})
	}
}

type caughtRedirectResult struct {
	value    string
	hasValue bool
	err      error
}

// Reference: pi v1.11.0 a777bd5ff auth/oauth/callback-server.ts
// catchOAuthRedirectInApp races the app's caught redirect against cancel and
// the end of the request, aborting the request's signal once the flow stops
// waiting.
func TestCatchOAuthRedirectInApp(t *testing.T) {
	uri := "http://127.0.0.1:8080/auth/callback"
	t.Run("caught redirect completes", func(t *testing.T) {
		deliver := make(chan string, 1)
		var request AuthRedirectRequest
		interaction := &AuthInteraction{
			Ctx: context.Background(),
			CatchRedirect: func(got AuthRedirectRequest) (*AuthRedirect, error) {
				request = got
				return &AuthRedirect{URI: uri, Wait: func() (string, error) {
					select {
					case address := <-deliver:
						return address, nil
					case <-got.Ctx.Done():
						return "", got.Ctx.Err()
					}
				}}, nil
			},
		}
		state := "state-1"
		caught, err := CatchOAuthRedirectInApp(interaction, AppOAuthRedirectOptions[string]{
			ProviderName: "Radius",
			Accepts:      AuthRedirectAccepts{Type: AuthRedirectAcceptLoopback},
			State:        &state,
			Complete: func(code, redirectURI string) (string, error) {
				if code != "abc" || redirectURI != uri {
					t.Fatalf("complete = %q %q", code, redirectURI)
				}
				return "credential:" + code, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if caught.RedirectURI() != uri {
			t.Fatalf("redirect uri = %q", caught.RedirectURI())
		}
		if request.Accepts != (AuthRedirectAccepts{Type: AuthRedirectAcceptLoopback}) || request.State == nil || *request.State != state {
			t.Fatalf("request = %+v", request)
		}
		if request.Ctx.Err() != nil {
			t.Fatal("request signal aborted before the flow ended")
		}
		deliver <- uri + "?code=abc&state=state-1"
		value, ok, err := caught.Wait()
		if err != nil || !ok || value != "credential:abc" {
			t.Fatalf("wait = %q ok=%v err=%v", value, ok, err)
		}
		if request.Ctx.Err() == nil {
			t.Fatal("request signal was not aborted once the redirect was handled")
		}
		caught.Close()
	})

	t.Run("declined or missing catcher", func(t *testing.T) {
		caught, err := CatchOAuthRedirectInApp(&AuthInteraction{Ctx: context.Background()}, AppOAuthRedirectOptions[string]{
			ProviderName: "Radius", Accepts: AuthRedirectAccepts{Type: AuthRedirectAcceptLoopback},
			Complete: func(string, string) (string, error) { return "", nil },
		})
		if err != nil || caught != nil {
			t.Fatalf("without catcher = %v, %v", caught, err)
		}
		caught, err = CatchOAuthRedirectInApp(&AuthInteraction{
			Ctx:           context.Background(),
			CatchRedirect: func(AuthRedirectRequest) (*AuthRedirect, error) { return nil, nil },
		}, AppOAuthRedirectOptions[string]{
			ProviderName: "Radius", Accepts: AuthRedirectAccepts{Type: AuthRedirectAcceptLoopback},
			Complete: func(string, string) (string, error) { return "", nil },
		})
		if err != nil || caught != nil {
			t.Fatalf("declined catcher = %v, %v", caught, err)
		}
	})

	t.Run("cancel before redirect", func(t *testing.T) {
		var request AuthRedirectRequest
		interaction := &AuthInteraction{
			Ctx: context.Background(),
			CatchRedirect: func(got AuthRedirectRequest) (*AuthRedirect, error) {
				request = got
				return &AuthRedirect{URI: uri, Wait: func() (string, error) {
					<-got.Ctx.Done()
					return "", got.Ctx.Err()
				}}, nil
			},
		}
		caught, err := CatchOAuthRedirectInApp(interaction, AppOAuthRedirectOptions[string]{
			ProviderName: "Radius", Accepts: AuthRedirectAccepts{Type: AuthRedirectAcceptLoopback},
			Complete: func(string, string) (string, error) { return "unexpected", nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		caught.Cancel()
		value, ok, err := caught.Wait()
		if err != nil || ok || value != "" {
			t.Fatalf("wait = %q ok=%v err=%v, want cancelled", value, ok, err)
		}
		if request.Ctx.Err() == nil {
			t.Fatal("request signal not aborted on cancel")
		}
	})

	t.Run("close before redirect", func(t *testing.T) {
		var request AuthRedirectRequest
		interaction := &AuthInteraction{
			Ctx: context.Background(),
			CatchRedirect: func(got AuthRedirectRequest) (*AuthRedirect, error) {
				request = got
				return &AuthRedirect{URI: uri, Wait: func() (string, error) {
					<-got.Ctx.Done()
					return "", got.Ctx.Err()
				}}, nil
			},
		}
		caught, err := CatchOAuthRedirectInApp(interaction, AppOAuthRedirectOptions[string]{
			ProviderName: "Radius", Accepts: AuthRedirectAccepts{Type: AuthRedirectAcceptLoopback},
			Complete: func(string, string) (string, error) { return "unexpected", nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		caught.Close()
		_, _, waitErr := caught.Wait()
		if waitErr == nil || waitErr.Error() != "OAuth redirect closed" {
			t.Fatalf("wait err = %v, want OAuth redirect closed", waitErr)
		}
		if request.Ctx.Err() == nil {
			t.Fatal("request signal not aborted on close")
		}
	})

	t.Run("login cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var request AuthRedirectRequest
		interaction := &AuthInteraction{
			Ctx: ctx,
			CatchRedirect: func(got AuthRedirectRequest) (*AuthRedirect, error) {
				request = got
				return &AuthRedirect{URI: uri, Wait: func() (string, error) {
					<-got.Ctx.Done()
					return "", got.Ctx.Err()
				}}, nil
			},
		}
		caught, err := CatchOAuthRedirectInApp(interaction, AppOAuthRedirectOptions[string]{
			ProviderName: "Radius", Accepts: AuthRedirectAccepts{Type: AuthRedirectAcceptLoopback},
			Complete: func(string, string) (string, error) { return "unexpected", nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		_, _, waitErr := caught.Wait()
		if waitErr == nil || waitErr.Error() != "Login cancelled" {
			t.Fatalf("wait err = %v, want Login cancelled", waitErr)
		}
		if request.Ctx.Err() == nil {
			t.Fatal("request signal not aborted on login cancellation")
		}
		caught.Close()
	})

	t.Run("redirect wait failure propagates", func(t *testing.T) {
		interaction := &AuthInteraction{
			Ctx: context.Background(),
			CatchRedirect: func(got AuthRedirectRequest) (*AuthRedirect, error) {
				return &AuthRedirect{URI: uri, Wait: func() (string, error) {
					return "", errors.New("redirect dropped")
				}}, nil
			},
		}
		caught, err := CatchOAuthRedirectInApp(interaction, AppOAuthRedirectOptions[string]{
			ProviderName: "Radius", Accepts: AuthRedirectAccepts{Type: AuthRedirectAcceptLoopback},
			Complete: func(string, string) (string, error) { return "unexpected", nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _, waitErr := caught.Wait()
		if waitErr == nil || waitErr.Error() != "redirect dropped" {
			t.Fatalf("wait err = %v", waitErr)
		}
		caught.Close()
	})
}
