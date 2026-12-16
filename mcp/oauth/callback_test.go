package oauth

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// callback.ts runs timeout and request handlers on one JS event loop. Go timer
// callbacks can run later, after the state has been replaced by a new waiter.
func TestStaleCallbackTimeoutDoesNotDeleteReplacementWaiter(t *testing.T) {
	const state = "same-state"
	oldEntry := &pendingCallback{ch: make(chan callbackResult, 1)}
	newEntry := &pendingCallback{ch: make(chan callbackResult, 1)}
	server := &OAuthCallbackServer{pending: map[string]*pendingCallback{state: newEntry}}

	server.expirePending(state, oldEntry)
	if server.pending[state] != newEntry {
		t.Fatal("stale timeout removed the replacement waiter")
	}
	select {
	case result := <-oldEntry.ch:
		t.Fatalf("stale timeout delivered %v to old waiter", result.err)
	default:
	}
}

// The redirect listener is loopback-only, but any local process can connect and
// send nothing. Without ReadHeaderTimeout that connection holds a handler
// goroutine and a descriptor for as long as it likes (gosec G112).
func TestCallbackServerDropsAStalledConnection(t *testing.T) {
	previous := callbackReadHeaderTimeout
	callbackReadHeaderTimeout = 50 * time.Millisecond
	t.Cleanup(func() { callbackReadHeaderTimeout = previous })

	server, err := ListenCallbackServer(context.Background(), OAuthCallbackServerOptions{Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close(context.Background()) }()
	parsed, err := url.Parse(server.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", parsed.Host)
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

// pi v1.4.0 callback.ts passes every positive timeout to setTimeout, which
// clamps delays above 2^31-1 to 1ms.
func TestCallbackWaitTimeoutUsesJavaScriptTimerRange(t *testing.T) {
	server, err := ListenCallbackServer(context.Background(), OAuthCallbackServerOptions{
		TimeoutMs: 1 << 31,
	})
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	closeServer := func() {
		if !closed {
			closed = true
			_ = server.Close(context.Background())
		}
	}
	t.Cleanup(closeServer)

	result := make(chan error, 1)
	go func() {
		_, err := server.WaitForCallback("timer-range")
		result <- err
	}()
	select {
	case err := <-result:
		if err == nil || err.Error() != "OAuth callback timed out" {
			t.Fatalf("callback result error = %v, want timeout", err)
		}
	case <-time.After(500 * time.Millisecond):
		closeServer()
		select {
		case <-result:
		case <-time.After(time.Second):
			t.Fatal("callback waiter remained blocked after server close")
		}
		t.Fatal("oversized timeout did not fire on the JavaScript timer schedule")
	}
}

// pi v1.4.0 callback.ts uses ?? for timeoutMs, so explicit zero reaches
// setTimeout and expires after its 1ms minimum rather than selecting 5 minutes.
func TestCallbackExplicitZeroTimeoutIsImmediate(t *testing.T) {
	server, err := ListenCallbackServer(context.Background(), OAuthCallbackServerOptions{TimeoutMs: 0, TimeoutMsSet: true})
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	closeServer := func() {
		if !closed {
			closed = true
			_ = server.Close(context.Background())
		}
	}
	t.Cleanup(closeServer)

	result := make(chan error, 1)
	go func() {
		_, err := server.WaitForCallback("zero-timeout")
		result <- err
	}()
	select {
	case err := <-result:
		if err == nil || err.Error() != "OAuth callback timed out" {
			t.Fatalf("callback error = %v, want timeout", err)
		}
	case <-time.After(500 * time.Millisecond):
		closeServer()
		select {
		case <-result:
		case <-time.After(time.Second):
			t.Fatal("callback waiter remained blocked after server close")
		}
		t.Fatal("explicit zero selected the callback default timeout")
	}
}

// pi v1.6.0 callback.ts plainText (line 29): an ok page is always the fixed
// completion sentence, and a failed page is `message` plus `details` when the
// server reported a description. Nothing asserted the page before.
func TestCallbackPagePlainText(t *testing.T) {
	const state = "page-state"
	server, err := ListenCallbackServer(context.Background(), OAuthCallbackServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close(context.Background()) })
	cases := []struct {
		name   string
		query  string
		path   string
		status int
		body   string
		// register starts a waiter for the shared state, and waitErr says the
		// redirect carries a failure the waiter must report.
		register bool
		waitErr  bool
	}{
		{
			name:     "ok",
			query:    "code=abc&state=" + state,
			status:   http.StatusOK,
			body:     "Authorization complete. You may close this window.",
			register: true,
		},
		{
			name:     "error with description",
			query:    "error=access_denied&error_description=User+denied+the+request&state=" + state,
			status:   http.StatusOK,
			body:     "Authorization failed. You may close this window.\n\nUser denied the request",
			register: true,
			waitErr:  true,
		},
		{
			name:     "error without description",
			query:    "error=access_denied&state=" + state,
			status:   http.StatusOK,
			body:     "Authorization failed. You may close this window.\n\naccess_denied",
			register: true,
			waitErr:  true,
		},
		{
			name:   "unknown state",
			query:  "code=abc&state=never-registered",
			status: http.StatusBadRequest,
			body:   "Invalid or expired OAuth state",
		},
		{
			name:   "wrong path",
			query:  "code=abc&state=" + state,
			path:   "/other",
			status: http.StatusNotFound,
			body:   "Not found",
		},
		// D768: callback.ts:132 reads `new URL(rawUrl, this.redirectUrl).pathname`,
		// which resolves "." and ".." segments (including their %2e spellings)
		// while parsing, so these all reach "/callback". The port compared
		// Go's raw EscapedPath and answered 404.
		{
			name:     "dot segment path",
			query:    "code=abc&state=" + state,
			path:     "/a/../callback",
			status:   http.StatusOK,
			body:     "Authorization complete. You may close this window.",
			register: true,
		},
		{
			name:     "single dot segment path",
			query:    "code=abc&state=" + state,
			path:     "/./callback",
			status:   http.StatusOK,
			body:     "Authorization complete. You may close this window.",
			register: true,
		},
		{
			name:     "encoded dot segment path",
			query:    "code=abc&state=" + state,
			path:     "/%2e/callback",
			status:   http.StatusOK,
			body:     "Authorization complete. You may close this window.",
			register: true,
		},
		// An escaped letter is NOT decoded: the reference's pathname keeps
		// "%62", so this stays a mismatch.
		{
			name:   "escaped letter is not a slash-decoded segment",
			query:  "code=abc&state=" + state,
			path:   "/call%62ack",
			status: http.StatusNotFound,
			body:   "Not found",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if testCase.register {
				waited := make(chan error, 1)
				go func() {
					_, err := server.WaitForCallback(state)
					waited <- err
				}()
				deadline := time.Now().Add(2 * time.Second)
				for !server.Pending(state) {
					if time.Now().After(deadline) {
						t.Fatal("waiter did not register")
					}
					time.Sleep(time.Millisecond)
				}
				defer func() {
					select {
					case err := <-waited:
						if !testCase.waitErr && err != nil {
							t.Errorf("callback result error = %v", err)
						}
						if testCase.waitErr && err == nil {
							t.Error("callback reported success for a failed authorization")
						}
					case <-time.After(2 * time.Second):
						t.Error("callback waiter did not receive the redirect")
					}
				}()
			}
			target := server.RedirectURL
			if testCase.path != "" {
				target = strings.TrimSuffix(target, "/callback") + testCase.path
			}
			response, err := http.Get(target + "?" + testCase.query)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != testCase.status {
				t.Fatalf("status = %d, want %d", response.StatusCode, testCase.status)
			}
			if got := string(body); got != testCase.body {
				t.Fatalf("body = %q, want %q", got, testCase.body)
			}
			if got := response.Header.Get("content-type"); got != "text/plain; charset=utf-8" {
				t.Fatalf("content-type = %q", got)
			}
		})
	}
}

// pi v1.10.0 packages/mcp/src/oauth/callback.ts handle (22444492a): a request
// target URL.canParse refuses answers 400 instead of throwing out of the
// handler. Go's HTTP server rejects the same target before handle runs, so the
// 400 and its body come from net/http (D861); the status line is the parity
// the upstream test pins.
func TestCallbackServerAnswers400ToARequestTargetThatIsNoURL(t *testing.T) {
	server, err := ListenCallbackServer(context.Background(), OAuthCallbackServerOptions{Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close(context.Background()) }()
	parsed, err := url.Parse(server.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "GET http://[ HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	status, rest, _ := strings.Cut(string(response), "\r\n")
	if status != "HTTP/1.1 400 Bad Request" {
		t.Fatalf("status = %q; response = %q", status, rest)
	}
}

// Reference: pi v1.10.0 (23b38e60d) packages/mcp/src/oauth/callback.ts handle:
// the browser page is written in the same handler turn as the pending result;
// a caller closes the server immediately after WaitForCallback returns. Go
// channels can wake that caller before the handler writes, truncating the page
// (the same class as D858).
func TestCallbackWaiterReturnsAfterThePageIsWritten(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server, err := ListenCallbackServer(context.Background(), OAuthCallbackServerOptions{
		RenderPage: func(OAuthCallbackPage) string {
			close(started)
			<-release
			return "<html>ok</html>"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close(context.Background()) }()

	result := make(chan error, 1)
	go func() {
		_, err := server.WaitForCallback("state")
		result <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for !server.Pending("state") {
		if time.Now().After(deadline) {
			t.Fatal("waiter did not register")
		}
		time.Sleep(time.Millisecond)
	}

	response := make(chan *http.Response, 1)
	go func() {
		got, err := http.Get(server.RedirectURL + "?code=c&state=state")
		if err != nil {
			response <- nil
			return
		}
		response <- got
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the page was not rendered")
	}

	early := false
	select {
	case <-result:
		early = true
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	got := <-response
	if got == nil {
		t.Fatal("no callback response")
	}
	body, readErr := io.ReadAll(got.Body)
	_ = got.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(body) != "<html>ok</html>" {
		t.Fatalf("body = %q", body)
	}
	if early {
		t.Fatal("WaitForCallback returned before the browser page was written")
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
