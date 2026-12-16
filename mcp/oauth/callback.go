package oauth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// OAuthCallback is the browser-redirect payload (upstream OAuthCallback).
type OAuthCallback struct {
	Code  string
	State string
	// Iss is the `iss` parameter of the authorization response (RFC 9207),
	// when present.
	Iss *string
}

// OAuthCallbackPage is the outcome shown on the browser page (upstream
// OAuthCallbackPage).
type OAuthCallbackPage struct {
	OK      bool
	Message string
	Details *string
}

// OAuthCallbackServerOptions configure the local redirect listener (upstream
// OAuthCallbackServerOptions).
type OAuthCallbackServerOptions struct {
	// Host listens on this address. Default: 127.0.0.1.
	Host string
	// RedirectHost is the host name in redirectUrl, for example `localhost`
	// for a client registered with it while listening on 127.0.0.1.
	// Default: Host.
	RedirectHost string
	Port         int
	Path         string
	// ExtraPaths also receive the callback, for a server-specific path of a
	// redirect URI (upstream extraPaths).
	ExtraPaths []string
	// TimeoutMs bounds one pending callback. Default: 5 minutes.
	TimeoutMs int64
	// TimeoutMsSet distinguishes an explicit zero from the default.
	TimeoutMsSet bool
	// RenderPage renders the browser page as HTML; default is plain text.
	RenderPage func(page OAuthCallbackPage) string
}

// OAuthCallbackServer listens for the authorization redirect (upstream
// OAuthCallbackServer).
type OAuthCallbackServer struct {
	RedirectURL string
	server      *http.Server
	paths       []string
	timeoutMs   int64
	renderPage  func(OAuthCallbackPage) string

	mu      sync.Mutex
	pending map[string]*pendingCallback
}

// callbackReadHeaderTimeout bounds how long a redirect connection may take to
// send its request line and headers.
var callbackReadHeaderTimeout = 60 * time.Second

type pendingCallback struct {
	ch    chan callbackResult
	timer *time.Timer
	path  string
}

type callbackResult struct {
	callback OAuthCallback
	err      error
}

// ListenCallbackServer starts the local redirect listener (upstream
// OAuthCallbackServer.listen).
func ListenCallbackServer(ctx context.Context, options OAuthCallbackServerOptions) (*OAuthCallbackServer, error) {
	host := cmp.Or(options.Host, "127.0.0.1")
	redirectHost := cmp.Or(options.RedirectHost, host)
	path := cmp.Or(options.Path, "/callback")
	timeoutMs := options.TimeoutMs
	if timeoutMs == 0 && !options.TimeoutMsSet {
		timeoutMs = 5 * 60000
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(options.Port)))
	if err != nil {
		return nil, err
	}
	paths := append([]string{path}, options.ExtraPaths...)
	instance := &OAuthCallbackServer{
		paths:      paths,
		timeoutMs:  timeoutMs,
		renderPage: options.RenderPage,
		pending:    map[string]*pendingCallback{},
	}
	instance.RedirectURL = fmt.Sprintf("http://%s:%d%s", bracketHost(redirectHost), listener.Addr().(*net.TCPAddr).Port, path)
	// The redirect listener is loopback-only, but a local process can connect and
	// send nothing; without a header timeout it holds a handler goroutine and a
	// descriptor indefinitely (gosec G112). A var so a test can shorten it.
	instance.server = &http.Server{
		Handler:           http.HandlerFunc(instance.handle),
		ReadHeaderTimeout: callbackReadHeaderTimeout,
	}
	go func() {
		_ = instance.server.Serve(listener)
	}()
	return instance, nil
}

func bracketHost(host string) string {
	if host != "" && host[0] != '[' && host[len(host)-1] != ']' && strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// WaitForCallback waits for the redirect carrying this state (upstream
// waitForCallback). With a path, a response on another allowed path is
// rejected, so a server-specific redirect URI can tell authorization servers
// apart (RFC 9700 section 4.4.2.2).
func (s *OAuthCallbackServer) WaitForCallback(state string, path ...string) (OAuthCallback, error) {
	expectedPath := ""
	if len(path) > 0 {
		expectedPath = path[0]
	}
	s.mu.Lock()
	if _, exists := s.pending[state]; exists {
		s.mu.Unlock()
		return OAuthCallback{}, errors.New("OAuth state is already pending")
	}
	entry := &pendingCallback{ch: make(chan callbackResult, 1), path: expectedPath}
	entry.timer = time.AfterFunc(jsnum.TimeoutDuration(s.timeoutMs), func() {
		s.expirePending(state, entry)
	})
	s.pending[state] = entry
	s.mu.Unlock()
	result := <-entry.ch
	return result.callback, result.err
}

// D247: Go timer callbacks can race a replacement waiter, unlike callback.ts's
// single-threaded event loop, so only a timer's own entry may be removed.
func (s *OAuthCallbackServer) expirePending(state string, entry *pendingCallback) {
	s.mu.Lock()
	if s.pending[state] != entry {
		s.mu.Unlock()
		return
	}
	delete(s.pending, state)
	s.mu.Unlock()
	entry.ch <- callbackResult{err: errors.New("OAuth callback timed out")}
}

// Pending reports whether a waiter is registered for the state. Tests use it
// to drive the redirect only after WaitForCallback has registered.
func (s *OAuthCallbackServer) Pending(state string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.pending[state]
	return ok
}

// Close rejects pending waits and stops the listener (upstream close).
func (s *OAuthCallbackServer) Close(ctx context.Context) error {
	s.mu.Lock()
	for state, entry := range s.pending {
		entry.timer.Stop()
		entry.ch <- callbackResult{err: errors.New("OAuth callback server closed")}
		delete(s.pending, state)
	}
	s.mu.Unlock()
	return s.server.Close()
}

// reply renders the browser page.
func (s *OAuthCallbackServer) reply(w http.ResponseWriter, status int, page OAuthCallbackPage) {
	if s.renderPage != nil {
		w.Header().Set("content-type", "text/html; charset=utf-8")
		w.Header().Set("cache-control", "no-store")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(s.renderPage(page)))
		flushCallbackResponse(w)
		return
	}
	details := ""
	if page.Details != nil {
		details = *page.Details
	}
	text := "Authorization complete. You may close this window."
	if !page.OK {
		text = page.Message
		if details != "" {
			text = page.Message + "\n\n" + details
		}
	}
	w.Header().Set("content-type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text))
	flushCallbackResponse(w)
}

// flushCallbackResponse hands the page to the kernel before the waiter is
// woken, so the Close that follows a completed login cannot truncate it.
func flushCallbackResponse(w http.ResponseWriter) {
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

// handle serves the redirect (upstream handle).
func (s *OAuthCallbackServer) handle(w http.ResponseWriter, r *http.Request) {
	parsed, err := url.Parse(r.URL.RequestURI())
	if err != nil {
		s.reply(w, http.StatusBadRequest, OAuthCallbackPage{OK: false, Message: "Invalid or expired OAuth state"})
		return
	}
	// callback.ts:132 reads `new URL(rawUrl, this.redirectUrl).pathname`, so the
	// path is the WHATWG serialization: escapes are retained but "." and ".."
	// segments (including their %2e spellings) are resolved while parsing, so
	// "/a/../callback" reaches "/callback" (D768).
	path := parsed.EscapedPath()
	if normalized := normalizeDotSegments(path); normalized != path {
		path = normalized
	}
	if !slices.Contains(s.paths, path) {
		s.reply(w, http.StatusNotFound, OAuthCallbackPage{OK: false, Message: "Not found"})
		return
	}
	state := parsed.Query().Get("state")
	s.mu.Lock()
	entry := s.pending[state]
	if state == "" || entry == nil {
		s.mu.Unlock()
		s.reply(w, http.StatusBadRequest, OAuthCallbackPage{OK: false, Message: "Invalid or expired OAuth state"})
		return
	}
	entry.timer.Stop()
	delete(s.pending, state)
	s.mu.Unlock()
	if entry.path != "" && path != entry.path {
		s.reply(w, http.StatusBadRequest, OAuthCallbackPage{OK: false, Message: "Unexpected redirect URI"})
		entry.ch <- callbackResult{err: errors.New("The authorization response arrived on another redirect URI")}
		return
	}
	if failure := parsed.Query().Get("error"); failure != "" {
		query := parsed.Query()
		description := query.Get("error_description")
		if !query.Has("error_description") {
			description = failure
		}
		s.reply(w, http.StatusOK, OAuthCallbackPage{
			OK:      false,
			Message: "Authorization failed. You may close this window.",
			Details: &description,
		})
		entry.ch <- callbackResult{err: errors.New(description)}
		return
	}
	code := parsed.Query().Get("code")
	if code == "" {
		s.reply(w, http.StatusBadRequest, OAuthCallbackPage{OK: false, Message: "Missing authorization code"})
		entry.ch <- callbackResult{err: errors.New("OAuth callback did not include an authorization code")}
		return
	}
	callback := OAuthCallback{Code: code, State: state}
	if iss := parsed.Query().Get("iss"); iss != "" {
		callback.Iss = &iss
	}
	s.reply(w, http.StatusOK, OAuthCallbackPage{OK: true, Message: "Authorization complete. You may close this window."})
	entry.ch <- callbackResult{callback: callback}
}
