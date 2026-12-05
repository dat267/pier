package ai

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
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

// useFreeOAuthCallbackPort gives one test its own loopback port through
// PI_OAUTH_CALLBACK_PORT. The isolated gate runs each test in its own process,
// several at a time, and the providers' fixed port (1455, shared by the Codex and
// ChatGPT flows) cannot be bound twice: without an override those processes open
// the port, take each other's callbacks and fail as if the flow had hung.
func useFreeOAuthCallbackPort(t *testing.T) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free callback port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatalf("release the callback port: %v", err)
	}
	t.Setenv("PI_OAUTH_CALLBACK_PORT", strconv.Itoa(port))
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
// page off: the response is handed to the kernel before the close.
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

	// The login is done; closing must not wait on the unused socket.
	start := time.Now()
	shutdownCallbackServer(server)
	elapsed := time.Since(start)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("closing took %v with one preconnected socket; it must not wait for it", elapsed)
	}

	// The browser still gets the whole page.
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
}

// TestShutdownCallbackServerKeepsThePageASettleReleases pins D857: the callback
// handler writes the page and then settles the wait, and the settle releases the
// waiter that calls shutdownCallbackServer. Close alone (D787) dropped the
// connection with the page still in net/http's buffered writer, so the browser
// got "unexpected EOF" instead of the page: 86 to 99 of 500 runs under -cpu=1
// -race. writeCallbackPage flushes before the handler settles (D857).
func TestShutdownCallbackServerKeepsThePageASettleReleases(t *testing.T) {
	page := "Signed in. You may now close this page."
	for iteration := range 200 {
		settled := make(chan struct{})
		var once sync.Once
		mux := http.NewServeMux()
		mux.HandleFunc("/callback", func(writer http.ResponseWriter, request *http.Request) {
			// The production path: every callback handler renders through this.
			writeCallbackPage(writer, http.StatusOK, page)
			once.Do(func() { close(settled) })
		})
		server := newOAuthCallbackHTTPServer(mux)
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = server.Serve(listener) }()

		// The browser's spare connection, which Close must still drop promptly.
		spare, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		conn, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(conn, "GET /callback?code=c&state=s HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		<-settled
		// A busy runner preempts the handler here for free; yield to make the
		// window deterministic instead of hoping for it.
		runtime.Gosched()
		start := time.Now()
		shutdownCallbackServer(server)
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("iteration %d: closing took %v with a preconnected socket", iteration, elapsed)
		}

		response, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err == nil {
			var body []byte
			body, err = io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err == nil && string(body) != page {
				err = fmt.Errorf("page = %q, want %q", body, page)
			}
		}
		_ = spare.Close()
		_ = conn.Close()
		if err != nil {
			t.Fatalf("iteration %d: %v", iteration, err)
		}
	}
}
