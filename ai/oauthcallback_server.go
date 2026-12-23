package ai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// oauthCallbackReadHeaderTimeout bounds how long a callback connection may take
// to send its request line and headers. These servers listen on loopback, so the
// peer is a local process: without the bound it can connect and stall, holding a
// handler goroutine and a descriptor for as long as it likes (gosec G112). The
// pin runs these servers on Node, whose headersTimeout default is 60s, while a
// zero value in Go means no bound at all. A var so a test can shorten it.
var oauthCallbackReadHeaderTimeout = 60 * time.Second

// newOAuthCallbackHTTPServer builds one of the loopback callback servers with
// that bound in place.
func newOAuthCallbackHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{Handler: handler, ReadHeaderTimeout: oauthCallbackReadHeaderTimeout}
}

// oauthCallbackOutcome is the settle-once handoff a loopback callback server
// hands its waiter: the first of a result, a failure or a manual-entry cancel
// wins, and Wait reports it. The ChatGPT and Codex servers embed it.
type oauthCallbackOutcome[T any] struct {
	mu      sync.Mutex
	settled bool
	lastErr error
	result  chan T
	failure chan error
	done    chan struct{}
}

func newOAuthCallbackOutcome[T any]() oauthCallbackOutcome[T] {
	return oauthCallbackOutcome[T]{
		result:  make(chan T, 1),
		failure: make(chan error, 1),
		done:    make(chan struct{}),
	}
}

// claim marks the outcome settled, reporting false when it already was.
func (o *oauthCallbackOutcome[T]) claim() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.settled {
		return false
	}
	o.settled = true
	return true
}

func (o *oauthCallbackOutcome[T]) isSettled() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.settled
}

func (o *oauthCallbackOutcome[T]) settle(value T) {
	if o.claim() {
		o.deliver(value)
	}
}

func (o *oauthCallbackOutcome[T]) fail(err error) {
	if o.claim() {
		o.reject(err)
	}
}

// deliver reports a result after claim succeeded, for a server that claims
// before a slow exchange so a duplicate request is refused meanwhile.
func (o *oauthCallbackOutcome[T]) deliver(value T) {
	o.result <- value
	close(o.done)
}

// reject is deliver for a failure.
func (o *oauthCallbackOutcome[T]) reject(err error) {
	o.failure <- err
	close(o.done)
}

// CancelWait hands the login over to manual code entry.
func (o *oauthCallbackOutcome[T]) CancelWait() {
	if o.claim() {
		close(o.done)
	}
}

// wait blocks until the outcome settles and returns the result, or ok=false
// after a failure (kept for LastError) or a cancel.
func (o *oauthCallbackOutcome[T]) wait() (T, bool) {
	<-o.done
	var zero T
	select {
	case value := <-o.result:
		return value, true
	case err := <-o.failure:
		o.mu.Lock()
		o.lastErr = err
		o.mu.Unlock()
		return zero, false
	default:
		return zero, false
	}
}

// LastError returns the callback failure, when the wait ended because of one.
func (o *oauthCallbackOutcome[T]) LastError() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.lastErr
}

// writeCallbackPage renders a callback page and flushes it before returning. The
// handlers write a page and then settle the login, and settling stops the
// server: OpenRouter's finish spawns stopListening, whose Close drops every
// connection. net/http buffers a handler's body, so a page that had not been
// flushed was lost and the browser got "EOF" instead of the denial page (D857).
func writeCallbackPage(writer http.ResponseWriter, status int, body string) {
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.Header().Set("cache-control", "no-store")
	writer.WriteHeader(status)
	_, _ = writer.Write([]byte(body))
	if flusher, ok := writer.(http.Flusher); ok {
		flusher.Flush()
	}
}

// shutdownCallbackServer stops a callback server, when one was started,
// allowing in-flight responses a second to finish and then dropping whatever is
// left.
//
// Shutdown alone is not enough. A browser may open a connection ahead of time (a
// preconnect, or a spare keep-alive socket) and never send a request on it; such a
// connection is neither idle nor active to Shutdown, so it is not closed and the
// call runs out its whole deadline. That stalled every login by a second on the
// way out, and the leftover connection stayed attached to the old server, so a
// second login on the same fixed port could have its callback answered by the
// first with "State mismatch." (pi v1.8.0 268d21d13, #12724).
//
// Close after Shutdown drops those connections. It does not truncate the callback
// page: the handler has already written the response, so the bytes are handed to
// the kernel before the close (pinned by the test).
func shutdownCallbackServer(server *http.Server) {
	if server == nil {
		return
	}
	// Stop accepting, then drop the connections, including any that never sent a
	// request. Close is what makes this prompt; Shutdown before it would already
	// be blocking on the very connection that has to go.
	_ = server.Close()
}

// AppOAuthRedirectOptions configure an app's redirect catcher (upstream
// AppOAuthRedirectOptions).
type AppOAuthRedirectOptions[T any] struct {
	// ProviderName is used in error messages, for example "Radius".
	ProviderName string
	Accepts      AuthRedirectAccepts
	// State is the expected state parameter; nil when the provider sends none.
	State *string
	// Complete finishes the sign-in with the code and the app's redirect URI.
	Complete func(code, redirectURI string) (T, error)
}

type caughtOAuthOutcome[T any] struct {
	value    T
	hasValue bool
	err      error
}

// CaughtOAuthRedirect is a redirect the app catches for a login flow. It
// behaves as a callback server, so a pasted redirect URL can race it.
type CaughtOAuthRedirect[T any] struct {
	redirectURI string
	ctx         context.Context
	stop        context.CancelFunc

	mu      sync.Mutex
	claimed bool
	settled bool
	outcome caughtOAuthOutcome[T]
	done    chan struct{}
}

// CatchOAuthRedirectInApp asks the app to catch the browser's redirect
// (AuthInteraction.CatchRedirect). It returns nil when the app has no catcher
// or cannot catch this request; the flow then starts its own callback server.
// The request's context aborts once the flow no longer waits: the redirect was
// handled, the code was pasted, or the login ended.
func CatchOAuthRedirectInApp[T any](interaction *AuthInteraction, options AppOAuthRedirectOptions[T]) (*CaughtOAuthRedirect[T], error) {
	if interaction == nil || interaction.CatchRedirect == nil {
		return nil, nil
	}
	ctx := interaction.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	stopCtx, stop := context.WithCancel(ctx)
	state := ""
	if options.State != nil {
		state = *options.State
	}
	redirect, err := interaction.CatchRedirect(AuthRedirectRequest{Accepts: options.Accepts, State: options.State, Ctx: stopCtx})
	if err != nil {
		stop()
		return nil, err
	}
	if redirect == nil {
		stop()
		return nil, nil
	}
	caught := &CaughtOAuthRedirect[T]{
		redirectURI: redirect.URI,
		ctx:         ctx,
		stop:        stop,
		done:        make(chan struct{}),
	}
	go func() {
		address, waitErr := redirect.Wait()
		if waitErr != nil {
			caught.settle(caughtOAuthOutcome[T]{err: mapCaughtWaitError(ctx, stopCtx, waitErr)})
			return
		}
		caught.mu.Lock()
		caught.claimed = true
		caught.mu.Unlock()
		code, codeErr := AuthorizationCodeFromRedirect(address, options.ProviderName, state)
		if codeErr != nil {
			caught.settle(caughtOAuthOutcome[T]{err: codeErr})
			return
		}
		if options.Complete == nil {
			caught.settle(caughtOAuthOutcome[T]{err: errors.New("OAuth redirect did not complete")})
			return
		}
		value, completeErr := options.Complete(code, redirect.URI)
		if completeErr != nil {
			caught.settle(caughtOAuthOutcome[T]{err: completeErr})
			return
		}
		caught.settle(caughtOAuthOutcome[T]{value: value, hasValue: true})
	}()
	go func() {
		select {
		case <-ctx.Done():
			caught.settle(caughtOAuthOutcome[T]{err: errLoginCancelled})
		case <-stopCtx.Done():
			if ctx.Err() != nil {
				caught.settle(caughtOAuthOutcome[T]{err: errLoginCancelled})
			} else {
				caught.settle(caughtOAuthOutcome[T]{err: errors.New("OAuth redirect closed")})
			}
		case <-caught.done:
		}
	}()
	return caught, nil
}

func mapCaughtWaitError(ctx, stopCtx context.Context, waitErr error) error {
	if ctx.Err() != nil {
		return errLoginCancelled
	}
	if stopCtx.Err() != nil {
		return errors.New("OAuth redirect closed")
	}
	return waitErr
}

// RedirectURI is the address the flow puts into the authorization request.
func (c *CaughtOAuthRedirect[T]) RedirectURI() string { return c.redirectURI }

func (c *CaughtOAuthRedirect[T]) settle(outcome caughtOAuthOutcome[T]) {
	c.mu.Lock()
	if c.settled {
		c.mu.Unlock()
		return
	}
	c.settled = true
	c.outcome = outcome
	c.mu.Unlock()
	// Abort the app's catcher before waking waiters, so they observe the closed
	// request signal.
	c.stop()
	c.mu.Lock()
	close(c.done)
	c.mu.Unlock()
}

// Cancel hands the login over to manual code entry. It does nothing once the
// caught redirect has arrived.
func (c *CaughtOAuthRedirect[T]) Cancel() {
	c.mu.Lock()
	if c.claimed || c.settled {
		c.mu.Unlock()
		return
	}
	c.settled = true
	c.outcome = caughtOAuthOutcome[T]{}
	c.mu.Unlock()
	c.stop()
	c.mu.Lock()
	close(c.done)
	c.mu.Unlock()
}

// Close stops the app's catcher; a pending wait fails with "OAuth redirect closed".
func (c *CaughtOAuthRedirect[T]) Close() {
	c.stop()
}

// Wait resolves with the caught redirect's result, no value after Cancel, or an
// error.
func (c *CaughtOAuthRedirect[T]) Wait() (T, bool, error) {
	<-c.done
	c.mu.Lock()
	outcome := c.outcome
	c.mu.Unlock()
	return outcome.value, outcome.hasValue, outcome.err
}

// AuthorizationCodeFromRedirect reads the authorization code in the address
// the browser was sent back to, caught by the app or pasted by the user. It
// reports an address in another state (when state is set), the provider's
// error, or a missing code.
func AuthorizationCodeFromRedirect(address, providerName, state string) (string, error) {
	value := JSTrim(address)
	parsed, ok := parseAbsoluteRedirectURL(value)
	if !ok {
		return "", errors.New("Expected the full address from the browser's address bar")
	}
	if state != "" && urlSearchParamsGet(parsed.RawQuery, "state") != state {
		return "", errors.New("State mismatch")
	}
	if providerError := urlSearchParamsGet(parsed.RawQuery, "error"); providerError != "" {
		description := providerError
		if urlSearchParamsHas(parsed.RawQuery, "error_description") {
			description = urlSearchParamsGet(parsed.RawQuery, "error_description")
		}
		return "", fmt.Errorf("%s authorization failed: %s", providerName, description)
	}
	code := urlSearchParamsGet(parsed.RawQuery, "code")
	if code == "" {
		return "", errMissingAuthorizationCode
	}
	return code, nil
}

// parseAbsoluteRedirectURL mirrors `new URL(value)`: special http(s) URLs are
// normalized and need a host; other schemes need a non-empty scheme.
func parseAbsoluteRedirectURL(value string) (*url.URL, bool) {
	if normalized, _, ok := normalizeOAuthHTTPURL(value); ok {
		return normalized, true
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" {
		return nil, false
	}
	if parsed.Scheme == "http" || parsed.Scheme == "https" {
		return nil, false
	}
	if strings.HasPrefix(value, "//") {
		return nil, false
	}
	return parsed, true
}
