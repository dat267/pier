package ai

import (
	"net/http"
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
