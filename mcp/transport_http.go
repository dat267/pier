package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/internal/jsnum"
	"github.com/dat267/pier/internal/whatwgurl"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/boundedio"
	"github.com/dat267/pier/mcp/protocol"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

// Streamable-HTTP tuning (upstream streamable-http.ts).
const (
	// maxErrorBodyBytes is MAX_ERROR_BODY_BYTES: a failed response's kept prefix
	// is a byte budget, decoded to text, not a character count.
	maxErrorBodyBytes          = 8 * 1024
	errorMessageBodyChars      = 500
	defaultReconnectInitialMs  = 1000
	defaultReconnectMaxMs      = 30000
	defaultReconnectMaxRetries = 5
	sessionDeleteTimeoutMs     = 1000
)

// SseEvent is one parsed server-sent event (upstream SseEvent).
type SseEvent struct {
	Event *string
	Data  string
	ID    *string
}

// ConsumeSseOptions configures the SSE parser (upstream ConsumeSseOptions).
type ConsumeSseOptions struct {
	MaxEventBytes int64
	// MaxEventBytesSet distinguishes an explicit zero limit from defaulting.
	MaxEventBytesSet bool
	// OnEvent is called for every complete event.
	OnEvent func(SseEvent)
	// OnID is called for every `id` field, including events without data
	// (for example resumption priming events).
	OnID func(id string)
	// OnRetry is called for every valid `retry` field, in milliseconds.
	OnRetry func(delayMs int64)
}

// ConsumeSseStream parses an SSE body (upstream consumeSseStream). Events
// streamed as many short `data:` lines without a terminating blank line
// cannot grow without bound: the byte budget counts the pending event's
// data including the line joins.
func ConsumeSseStream(body io.Reader, options ConsumeSseOptions) error {
	maxEventBytes := options.MaxEventBytes
	if maxEventBytes == 0 && !options.MaxEventBytesSet {
		maxEventBytes = DefaultMaxMessageBytes
	}
	reader := bufio.NewReader(unicode.UTF8BOM.NewDecoder().Reader(body))
	var eventName, eventId *string
	var dataLines []string
	var dataBytes int64

	dispatch := func() {
		if len(dataLines) == 0 {
			eventName, eventId = nil, nil
			return
		}
		data := strings.Join(dataLines, "\n")
		event := SseEvent{Data: data}
		if eventName != nil && *eventName != "" {
			event.Event = eventName
		}
		if eventId != nil && *eventId != "" {
			event.ID = eventId
		}
		options.OnEvent(event)
		eventName, eventId = nil, nil
		dataLines = nil
		dataBytes = 0
	}
	processLine := func(line string) error {
		if line == "" {
			dispatch()
			return nil
		}
		if strings.HasPrefix(line, ":") {
			return nil
		}
		field, value := line, ""
		if before, after, ok := strings.Cut(line, ":"); ok {
			field, value = before, strings.TrimPrefix(after, " ")
		}
		switch field {
		case "data":
			dataBytes += int64(len(value))
			if len(dataLines) > 0 {
				dataBytes++
			}
			if dataBytes > maxEventBytes {
				return fmt.Errorf("MCP SSE event exceeds %d bytes", maxEventBytes)
			}
			dataLines = append(dataLines, value)
		case "event":
			name := value
			eventName = &name
		case "id":
			if !strings.Contains(value, "\x00") {
				id := value
				eventId = &id
				if options.OnID != nil {
					options.OnID(id)
				}
			}
		case "retry":
			if retryDigits.MatchString(value) {
				delayMs, _ := strconv.ParseInt(value, 10, 64)
				if options.OnRetry != nil {
					options.OnRetry(delayMs)
				}
			}
		}
		return nil
	}

	var buffered strings.Builder
	// lineStart bounds the text not yet consumed, searchAt where the next
	// terminator search starts: a read does not rescan what it already scanned.
	searchAt := 0
	// skipLeadingLF drops the LF of a CRLF whose CR ended the previous read.
	skipLeadingLF := false
	// Read decoded chunks. The UTF-8 decoder retains incomplete sequences
	// across reads, while the line search works on the decoded UTF-8 bytes.
	chunk := make([]byte, 32*1024)
	for {
		n, err := reader.Read(chunk)
		if n > 0 {
			buffered.Write(chunk[:n])
		}
		pending := buffered.String()
		lineStart := 0
		if skipLeadingLF {
			skipLeadingLF = false
			if len(pending) > 0 && pending[0] == '\n' {
				lineStart = 1
			}
			searchAt = lineStart
		}
		for {
			// SSE lines end with CRLF, LF, or a lone CR.
			end := strings.IndexAny(pending[searchAt:], "\r\n")
			if end < 0 {
				break
			}
			end += searchAt
			if err := processLine(pending[lineStart:end]); err != nil {
				return err
			}
			lineStart = end + 1
			if pending[end] == '\r' {
				if lineStart < len(pending) {
					if pending[lineStart] == '\n' {
						lineStart++
					}
				} else {
					skipLeadingLF = true
				}
			}
			searchAt = lineStart
		}
		remaining := pending[lineStart:]
		if lineStart > 0 {
			buffered.Reset()
			buffered.WriteString(remaining)
		}
		// Only newly appended bytes can contain the next terminator. Retain the
		// old prefix without copying or scanning it again on every read.
		searchAt = len(remaining)
		if int64(len(remaining)) > maxEventBytes {
			return fmt.Errorf("MCP SSE event exceeds %d bytes", maxEventBytes)
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return err
		}
	}
	if buffered.Len() > 0 {
		if err := processLine(buffered.String()); err != nil {
			return err
		}
	}
	dispatch()
	return nil
}

var retryDigits = regexp.MustCompile(`^\d+$`)

// StreamableHttpReconnectOptions configures reconnection of dropped SSE
// streams (upstream StreamableHttpReconnectOptions).
type StreamableHttpReconnectOptions struct {
	// InitialDelayMs delays the first reconnection attempt, unless the
	// server sent a `retry` field. Default: 1000.
	InitialDelayMs int64
	// InitialDelayMsSet distinguishes an explicit zero from the default.
	InitialDelayMsSet bool
	// MaxDelayMs bounds the exponential backoff. Default: 30000.
	MaxDelayMs int64
	// MaxDelayMsSet distinguishes an explicit zero from the default.
	MaxDelayMsSet bool
	// MaxRetries is the number of consecutive failed attempts before giving
	// up on a stream. Default: 5.
	MaxRetries int
	// MaxRetriesSet distinguishes an explicit zero from the default value.
	// Set it when MaxRetries is zero to disable reconnect attempts.
	MaxRetriesSet bool
}

// StreamableHttpTransportOptions configures the transport (upstream
// StreamableHttpTransportOptions).
type StreamableHttpTransportOptions struct {
	URL     string
	Headers map[string]string
	// Fetch replaces the HTTP client (upstream's fetch injection).
	Fetch           func(ctx context.Context, request *http.Request) (*http.Response, error)
	OpenGetStream   *bool
	MaxMessageBytes int64
	// MaxMessageBytesSet distinguishes an explicit zero limit from defaulting.
	MaxMessageBytesSet bool
	AuthProvider       AuthProvider
	Reconnect          *StreamableHttpReconnectOptions
}

// McpHttpError is an HTTP-level transport failure (upstream McpHttpError).
type McpHttpError struct {
	Status int
	Body   string
	Msg    string
}

func (e *McpHttpError) Error() string { return e.Msg }

// McpAuthRequiredError reports a 401 (upstream McpAuthRequiredError).
type McpAuthRequiredError struct {
	McpHttpError
	WWWAuthenticate string
}

// McpSessionExpiredError reports a session the server no longer knows
// (upstream McpSessionExpiredError).
type McpSessionExpiredError struct{ McpHttpError }

// AuthProvider supplies bearer credentials and reacts to a 401 (upstream
// AuthProvider).
type AuthProvider interface {
	// Token returns the current bearer token, if any.
	Token(ctx context.Context) (string, error)
	// OnUnauthorized reacts to a 401 (or step-up 403) once per request;
	// whatever credentials it leaves behind are retried.
	OnUnauthorized(ctx context.Context, info UnauthorizedInfo) error
}

// UnauthorizedInfo is the onUnauthorized payload (upstream's object).
type UnauthorizedInfo struct {
	Response  *http.Response
	ServerURL string
	Fetch     func(ctx context.Context, request *http.Request) (*http.Response, error)
	Token     string
}

// streamCursor tracks one SSE stream's resumption state (upstream
// StreamCursor).
type streamCursor struct {
	lastEventID *string
	retryMs     *int64
	received    bool
}

// StreamableHttpTransport speaks the streamable HTTP MCP wire (upstream
// StreamableHttpTransport): JSON POSTs answered inline or over SSE, plus an
// optional server-to-client GET stream with resumption.
type StreamableHttpTransport struct {
	transportEvents
	options   StreamableHttpTransportOptions
	parsedURL *url.URL
	// requestURL is the WHATWG serialization requests are built from.
	requestURL string
	client     *http.Client

	mu      sync.Mutex
	stopCtx context.Context
	stop    context.CancelFunc
	started bool
	closed  bool
	// urlErr is the constructor's URL parse failure, reported by Start so a
	// malformed URL never reaches a request (upstream parses in its constructor).
	urlErr           error
	sessionID        string
	protocolVersion  string
	getStreamStarted bool
	// lastToken is the token the most recent request used, kept so Close can reuse it instead
	// of asking the auth provider again.
	lastToken string
}

// NewStreamableHttpTransport builds a transport; Start only validates.
func NewStreamableHttpTransport(options StreamableHttpTransportOptions) *StreamableHttpTransport {
	parsed, err := url.Parse(options.URL)
	stopCtx, stop := context.WithCancel(context.Background())
	requestURL := ""
	if err == nil {
		// streamable-http.ts holds `new URL(options.url)` and fetches it, so every
		// request carries the WHATWG serialization: the host lowercased and the
		// scheme's default port dropped. Keeping Go's parse result sent the
		// configured spelling in the Host header.
		requestURL = whatwgurl.Serialize(parsed)
	}
	t := &StreamableHttpTransport{
		options:    options,
		parsedURL:  parsed,
		requestURL: requestURL,
		urlErr:     err,
		client:     &http.Client{CheckRedirect: checkHttpRedirect},
		stopCtx:    stopCtx,
		stop:       stop,
	}
	return t
}

// checkHttpRedirect preserves net/http's ten-hop limit while matching Fetch's
// removal of authentication headers when a redirect changes origin.
func checkHttpRedirect(request *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	// net/http copies the initial headers again on every hop. Once an origin
	// changed, keep credentials stripped even if later hops stay on that new
	// origin. The history is bounded by the ten-hop limit above.
	for _, previous := range via {
		if !sameHttpOrigin(previous.URL, request.URL) {
			for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie", "Cookie2"} {
				request.Header.Del(name)
			}
			break
		}
	}
	return nil
}

func sameHttpOrigin(a, b *url.URL) bool {
	if !strings.EqualFold(a.Scheme, b.Scheme) || !strings.EqualFold(a.Hostname(), b.Hostname()) {
		return false
	}
	port := func(value *url.URL) string {
		if specified := value.Port(); specified != "" {
			if number, err := strconv.Atoi(specified); err == nil {
				return strconv.Itoa(number)
			}
			return specified
		}
		switch strings.ToLower(value.Scheme) {
		case "http":
			return "80"
		case "https":
			return "443"
		default:
			return ""
		}
	}
	return port(a) == port(b)
}

// SessionID returns the server-assigned session, once known.
func (t *StreamableHttpTransport) SessionID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessionID
}

// Start marks the transport open (the HTTP layer needs no setup).
func (t *StreamableHttpTransport) Start(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.urlErr != nil {
		return t.urlErr
	}
	if t.started {
		return errors.New("MCP Streamable HTTP transport already started")
	}
	if t.closed {
		return &protocol.McpConnectionClosedError{}
	}
	t.started = true
	return nil
}

// SetProtocolVersion stores the negotiated version for the header.
func (t *StreamableHttpTransport) SetProtocolVersion(version string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.protocolVersion = version
}

// Send posts one message. A request is answered either inline (JSON body)
// or over an SSE response stream consumed in the background; notifications
// and responses are acknowledged with 202 and carry no reply.
func (t *StreamableHttpTransport) Send(ctx context.Context, message Message) error {
	t.mu.Lock()
	started, closed := t.started, t.closed
	t.mu.Unlock()
	if !started || closed {
		return &protocol.McpConnectionClosedError{}
	}
	body, err := ai.MarshalJSON(message)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	stopOnClose := context.AfterFunc(t.stopCtx, cancel)
	finish := func() { stopOnClose(); cancel() }
	finishOnReturn := true
	defer func() {
		if finishOnReturn {
			finish()
		}
	}()
	response, err := t.authorizedFetch(ctx, http.MethodPost, map[string]string{
		"accept":       "application/json, text/event-stream",
		"content-type": "application/json",
	}, body)
	if err != nil {
		return err
	}
	if err := t.checkResponse(response); err != nil {
		discardBody(response)
		return err
	}
	t.captureSession(response)

	request, isRequest := message.(*protocol.JsonRpcRequest)
	if !isRequest {
		discardBody(response)
		// The server-to-client stream may only open once the session is
		// initialized.
		if notification, ok := message.(*protocol.JsonRpcNotification); ok && notification.Method == "notifications/initialized" {
			t.startGetStream()
		}
		return nil
	}
	if response.StatusCode == http.StatusAccepted || response.StatusCode == http.StatusNoContent {
		discardBody(response)
		return &McpHttpError{Status: response.StatusCode, Msg: fmt.Sprintf("MCP server accepted request %s without a response", request.Method)}
	}
	switch contentType(response) {
	case "application/json":
		maxBytes := t.maxMessageBytes()
		data, readErr := boundedio.ReadAll(response.Body, maxBytes)
		_ = response.Body.Close()
		if readErr != nil {
			if errors.Is(readErr, boundedio.ErrTooLarge) {
				return fmt.Errorf("MCP JSON response exceeds %d bytes", maxBytes)
			}
			return readErr
		}
		var items []json.RawMessage
		text := decodeResponseBodyText(data, false)
		trimmed := []byte(trimJSONWhitespace(text))
		if len(trimmed) == 0 {
			// response.json() rejects an empty body; indexing data[0] panicked.
			return errors.New("MCP server returned an empty JSON body")
		}
		if trimmed[0] == '[' {
			if err := json.Unmarshal(trimmed, &items); err != nil {
				return err
			}
		} else {
			items = []json.RawMessage{trimmed}
		}
		for _, item := range items {
			decoded, err := decodeJSONValue(item)
			if err != nil {
				return err
			}
			if err := protocol.ParseJsonRpcMessage(decoded); err != nil {
				return err
			}
			concrete, err := protocol.DecodeMessage(item)
			if err != nil {
				return err
			}
			t.emitMessage(Message(concrete))
		}
		return nil
	case "text/event-stream":
		if response.Body != nil {
			// The response worker owns the request context after Send returns.
			finishOnReturn = false
			go func() {
				defer finish()
				t.consumeResponseStream(ctx, response.Body, request.ID)
			}()
			return nil
		}
	}
	discardBody(response)
	return &McpHttpError{Status: response.StatusCode, Msg: "Unsupported MCP response content type: " + contentTypeName(response)}
}

// Close aborts in-flight work, deletes the session, and emits close.
func (t *StreamableHttpTransport) Close(ctx context.Context) error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	sessionID := t.sessionID
	t.mu.Unlock()
	t.stop()
	if t.started && sessionID != "" {
		deleteCtx, cancel := context.WithTimeout(context.Background(), sessionDeleteTimeoutMs*time.Millisecond)
		// Reuse the token of the last request: asking the auth provider here may refresh over
		// the network before the session DELETE, delaying a close for no benefit (#10565).
		headers, _ := t.lastRequestHeaders()
		request, buildErr := http.NewRequestWithContext(deleteCtx, http.MethodDelete, t.requestURL, nil)
		if buildErr == nil {
			for key, value := range headers {
				request.Header.Set(key, value)
			}
			response, err := t.doFetch(deleteCtx, request)
			if err == nil {
				discardBody(response)
			}
		}
		cancel()
	}
	t.emitClose()
	return nil
}

// authorizedFetch fetches with auth headers; a 401 (or a 403 asking for
// more scope) is handed to the auth provider once, and the request is
// retried with whatever credentials it left behind.
func (t *StreamableHttpTransport) authorizedFetch(ctx context.Context, method string, extra map[string]string, body []byte) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		headers, token, err := t.headers(ctx, extra)
		if err != nil {
			return nil, err
		}
		// Token acquisition is shared, but a sender canceled while waiting must
		// not reach even an injected fetch that ignores the request context.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Pass the body to NewRequest so ContentLength is set: fetch sends a
		// Content-Length for a string body, while a Body assigned afterwards
		// would switch the request to chunked encoding.
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		request, err := http.NewRequestWithContext(ctx, method, t.requestURL, reader)
		if err != nil {
			return nil, err
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		response, err := t.doFetch(ctx, request)
		if err != nil {
			return nil, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			discardBody(response)
			return nil, ctxErr
		}
		if attempt > 0 || t.options.AuthProvider == nil || !needsAuthorization(response) {
			return response, nil
		}
		info := UnauthorizedInfo{Response: response, ServerURL: t.requestURL, Fetch: t.doFetch, Token: token}
		err = func() error {
			defer discardBody(response)
			return t.options.AuthProvider.OnUnauthorized(t.stopCtx, info)
		}()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if err == nil {
			continue
		}
		return nil, err
	}
}

// headers builds the request headers: static options, per-request extras,
// session and protocol headers, then the bearer token.
func (t *StreamableHttpTransport) headers(ctx context.Context, extra map[string]string) (map[string]string, string, error) {
	token := ""
	if t.options.AuthProvider != nil {
		var err error
		token, err = t.options.AuthProvider.Token(ctx)
		if err != nil {
			return nil, "", err
		}
		t.mu.Lock()
		t.lastToken = token
		t.mu.Unlock()
	}
	return t.buildHeaders(extra, token), token, nil
}

// buildHeaders mirrors upstream's buildHeaders: a case-insensitive header set,
// so session, protocol and auth values replace configured ones with the same
// name instead of sending both.
func (t *StreamableHttpTransport) buildHeaders(extra map[string]string, token string) map[string]string {
	headers := map[string]string{}
	for key, value := range t.options.Headers {
		setHeader(headers, key, value)
	}
	for key, value := range extra {
		setHeader(headers, key, value)
	}
	t.mu.Lock()
	sessionID, protocolVersion := t.sessionID, t.protocolVersion
	t.mu.Unlock()
	if sessionID != "" {
		setHeader(headers, "Mcp-Session-Id", sessionID)
	}
	if protocolVersion != "" {
		setHeader(headers, "MCP-Protocol-Version", protocolVersion)
	}
	if token != "" {
		setHeader(headers, "Authorization", "Bearer "+token)
	}
	return headers
}

// setHeader is Headers.set: one entry per name, matched case-insensitively.
func setHeader(headers map[string]string, name, value string) {
	for key := range headers {
		if key != name && strings.EqualFold(key, name) {
			delete(headers, key)
		}
	}
	headers[name] = value
}

// lastRequestHeaders builds the session DELETE headers from the token of the last request.
// Close uses it instead of headers(), whose Token() call may refresh over the network and
// delay closing a session that is going away anyway (upstream #10565).
func (t *StreamableHttpTransport) lastRequestHeaders() (map[string]string, string) {
	t.mu.Lock()
	token := t.lastToken
	t.mu.Unlock()
	return t.buildHeaders(nil, token), token
}

func (t *StreamableHttpTransport) doFetch(ctx context.Context, request *http.Request) (*http.Response, error) {
	if t.options.Fetch != nil {
		return t.options.Fetch(ctx, request)
	}
	return t.client.Do(request)
}

func (t *StreamableHttpTransport) captureSession(response *http.Response) {
	sessionID := response.Header.Get("mcp-session-id")
	if sessionID != "" {
		t.mu.Lock()
		t.sessionID = sessionID
		t.mu.Unlock()
	}
}

func (t *StreamableHttpTransport) checkResponse(response *http.Response) error {
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxErrorBodyBytes+1))
	_ = response.Body.Close()
	truncated := false
	if err != nil {
		raw = nil
	} else if len(raw) > maxErrorBodyBytes {
		truncated = true
		raw = raw[:maxErrorBodyBytes]
	}
	// streamable-http.ts keeps the first MAX_ERROR_BODY_BYTES of the response and
	// decodes only those with TextDecoder, so a multi-byte body keeps far fewer
	// characters than the byte cap suggests. A truncated body decodes with
	// { stream: true } and no final flush, so an incomplete trailing sequence is
	// dropped rather than replaced.
	text := decodeResponseBodyText(raw, truncated)
	if response.StatusCode == http.StatusUnauthorized {
		return &McpAuthRequiredError{
			Status: 401, Body: text, Msg: "MCP server requires authentication",
			WWWAuthenticate: response.Header.Get("www-authenticate"),
		}
	}
	t.mu.Lock()
	hasSession := t.sessionID != ""
	t.mu.Unlock()
	if response.StatusCode == http.StatusNotFound && hasSession {
		return &McpSessionExpiredError{Status: 404, Body: text, Msg: "MCP session expired"}
	}
	return &McpHttpError{Status: response.StatusCode, Body: text, Msg: describeHttpFailure(response.StatusCode, text)}
}

// decodeResponseBodyText decodes response bytes like readBodyText's
// TextDecoder: a leading UTF-8 BOM is stripped and malformed bytes become one
// U+FFFD per maximal subpart. A complete body flushes a trailing incomplete
// sequence as U+FFFD; a truncated body keeps streaming without a final flush,
// dropping the incomplete tail (upstream returns 2730 units for a capped CJK
// error body).
// trimJSONWhitespace removes the whitespace JSON.parse permits around a
// value: space, tab, LF and CR only (not Go's Unicode whitespace set).
func trimJSONWhitespace(text string) string {
	start, end := 0, len(text)
	for start < end && isJSONWhitespaceByte(text[start]) {
		start++
	}
	for end > start && isJSONWhitespaceByte(text[end-1]) {
		end--
	}
	return text[start:end]
}

func isJSONWhitespaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func decodeResponseBodyText(data []byte, truncated bool) string {
	decoder := unicode.UTF8BOM.NewDecoder()
	if !truncated {
		decoded, err := decoder.Bytes(data)
		if err != nil {
			return string(data)
		}
		return string(decoded)
	}
	dst := make([]byte, len(data)*3+3)
	nDst, _, err := decoder.Transform(dst, data, false)
	if err != nil && !errors.Is(err, transform.ErrShortSrc) {
		return string(data)
	}
	return string(dst[:nDst])
}

func describeHttpFailure(status int, body string) string {
	text := ai.JSTrim(body)
	snippet := text
	if ai.JSLength(text) > errorMessageBodyChars {
		snippet = ai.JSSlice(text, 0, errorMessageBodyChars-3) + "..."
	}
	message := fmt.Sprintf("MCP HTTP request failed with status %d", status)
	if snippet != "" {
		message += ": " + snippet
	}
	return message
}

func contentType(response *http.Response) string {
	mediaType, _, _ := strings.Cut(response.Header.Get("content-type"), ";")
	return strings.ToLower(ai.JSTrim(mediaType))
}

// contentTypeName renders the content type for an error message the way
// `type ?? "missing"` does (streamable-http.ts:327, :536). The header's presence
// matters: `??` falls back only for null/undefined, so a present-but-empty
// content-type renders as the empty string. Go's Header.Get cannot tell an
// absent header from an empty one, so the map is probed directly (D769).
func contentTypeName(response *http.Response) string {
	if _, present := response.Header["Content-Type"]; !present {
		return "missing"
	}
	return contentType(response)
}

// needsAuthorization: 401, or 403 with an `insufficient_scope` bearer
// challenge (step-up authorization).
func needsAuthorization(response *http.Response) bool {
	if response.StatusCode == http.StatusUnauthorized {
		return true
	}
	if response.StatusCode != http.StatusForbidden {
		return false
	}
	return insufficientScope.MatchString(response.Header.Get("www-authenticate"))
}

// insufficientScope is the reference's /(?:^|[\s,])error="?insufficient_scope"?/i.
// JavaScript's \s includes the Unicode space separators; RE2's does not, so the
// class comes from ai.JSWhitespaceClass (CR-069).
// D827: the reference's `/i` folds ASCII only, so the literal spells its case
// pairs out (D742's rule). Go's `(?i)` also folds U+017F onto "s", which read an
// unrelated challenge as a step-up request.
var insufficientScope = regexp.MustCompile(
	`(?:^|[` + ai.JSWhitespaceClass + `,])[eE][rR][rR][oO][rR]="?[iI][nN][sS][uU][fF][fF][iI][cC][iI][eE][nN][tT]_[sS][cC][oO][pP][eE]"?`)

// isTransientStatus: statuses worth retrying when a stream fails to
// (re)open.
func isTransientStatus(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

func discardBody(response *http.Response) {
	if response == nil || response.Body == nil {
		return
	}
	// Match Fetch body.cancel(): ignored bodies must not delay acknowledgment,
	// auth recovery, or shutdown while waiting for bytes we will never use.
	_ = response.Body.Close()
}

// maxMessageBytes resolves the per-message byte cap: the configured value, or
// DefaultMaxMessageBytes when the caller did not set one. An explicit zero stays
// zero (unbounded), matching the stdio transport's option.
func (t *StreamableHttpTransport) maxMessageBytes() int64 {
	if t.options.MaxMessageBytes == 0 && !t.options.MaxMessageBytesSet {
		return DefaultMaxMessageBytes
	}
	return t.options.MaxMessageBytes
}

// consumeSse parses one SSE stream, tracking resumption state.
func (t *StreamableHttpTransport) consumeSse(body io.ReadCloser, cursor *streamCursor, onMessage func(Message)) error {
	defer func() { _ = body.Close() }()
	maxEventBytes := t.maxMessageBytes()
	return ConsumeSseStream(body, ConsumeSseOptions{
		MaxEventBytes:    maxEventBytes,
		MaxEventBytesSet: true,
		OnID: func(id string) {
			cursor.lastEventID = &id
		},
		OnRetry: func(delayMs int64) {
			retry := delayMs
			cursor.retryMs = &retry
		},
		OnEvent: func(event SseEvent) {
			cursor.received = true
			// Events without data prime resumption; other event types are
			// not JSON-RPC.
			if ai.JSTrim(event.Data) == "" || (event.Event != nil && *event.Event != "message") {
				return
			}
			concrete, err := protocol.DecodeMessage([]byte(event.Data))
			if err != nil {
				t.emitError(err)
				return
			}
			if onMessage != nil {
				onMessage(concrete)
			}
			t.emitMessage(Message(concrete))
		},
	})
}

// consumeResponseStream reads the SSE stream answering one request. When
// the stream ends or breaks before the response arrives and the server
// assigned event IDs, resume it with GET and `Last-Event-ID`, as the server
// may close response streams at will. Otherwise only this request fails.
func (t *StreamableHttpTransport) consumeResponseStream(ctx context.Context, body io.ReadCloser, requestID protocol.JsonRpcId) {
	cursor := &streamCursor{}
	var answered bool
	onMessage := func(message Message) {
		if response, ok := message.(*protocol.JsonRpcResponse); ok && protocol.NormalizeOwnRequestID(response.ID).String() == requestID.String() {
			answered = true
		}
	}
	var stream = body
	var failure error
	for attempt := 0; ; {
		if stream != nil {
			if err := t.consumeSse(stream, cursor, onMessage); err != nil {
				failure = err
			} else {
				failure = nil
			}
		}
		t.mu.Lock()
		closed := t.closed
		t.mu.Unlock()
		// A cancelled request's stream ends here: the read fails with the
		// cancellation, which would otherwise count as a retryable network
		// failure and reopen the stream (streamable-http.ts checks
		// `signal?.aborted` the same way).
		if answered || closed || ctx.Err() != nil {
			return
		}
		if failure != nil && !t.isRetryable(failure) {
			break
		}
		if cursor.lastEventID == nil || attempt >= t.maxRetries() {
			break
		}
		if cursor.received {
			attempt = 0
		}
		cursor.received = false
		if !t.sleep(t.reconnectDelay(attempt, cursor.retryMs)) {
			return
		}
		// The sender may have cancelled while the reconnect waited.
		if ctx.Err() != nil {
			return
		}
		attempt++
		opened, err := t.openSseStream(cursor.lastEventID)
		if err != nil {
			failure = err
			if !t.isRetryable(err) {
				break
			}
			stream = nil
			continue
		}
		stream = opened
	}
	t.mu.Lock()
	closed := t.closed
	t.mu.Unlock()
	if closed {
		return
	}
	reason := "stream ended without a response"
	if failure != nil {
		reason = failure.Error()
	}
	t.emitMessage(Message(&protocol.JsonRpcResponse{
		JSONRPC: protocol.JSONRPCVersion,
		ID:      requestID,
		Error:   &protocol.JsonRpcErrorObject{Code: protocol.JSONRPCErrorCode.InternalError, Message: fmt.Sprintf("MCP response stream failed: %s", reason)},
	}))
}

// startGetStream opens the server-to-client GET stream once.
func (t *StreamableHttpTransport) startGetStream() {
	t.mu.Lock()
	if (t.options.OpenGetStream != nil && !*t.options.OpenGetStream) || t.getStreamStarted || t.closed {
		t.mu.Unlock()
		return
	}
	t.getStreamStarted = true
	t.mu.Unlock()
	go t.runGetStream()
}

// runGetStream keeps the server-to-client stream open, reconnecting with
// backoff when it drops.
func (t *StreamableHttpTransport) runGetStream() {
	cursor := &streamCursor{}
	for attempt := 0; ; {
		t.mu.Lock()
		closed := t.closed
		t.mu.Unlock()
		if closed {
			return
		}
		stream, err := t.openSseStream(cursor.lastEventID)
		if err != nil {
			t.mu.Lock()
			closed = t.closed
			t.mu.Unlock()
			if closed {
				return
			}
			if !t.isRetryable(err) {
				t.emitError(err)
				return
			}
		} else if stream == nil {
			// The server does not offer a GET stream.
			return
		} else {
			openedAt := time.Now()
			if err := t.consumeSse(stream, cursor, nil); err != nil {
				t.mu.Lock()
				closed = t.closed
				t.mu.Unlock()
				if closed {
					return
				}
				if !t.isRetryable(err) {
					t.emitError(err)
					return
				}
			} else if cursor.received || time.Since(openedAt).Milliseconds() > t.maxDelay() {
				// A stream that stayed up for a while counts as healthy, even if
				// it was idle. A broken stream skips this reset (upstream), so
				// repeated mid-flight failures still exhaust the retry budget.
				attempt = 0
			}
		}
		cursor.received = false
		if attempt >= t.maxRetries() {
			t.emitError(errors.New("MCP server-to-client stream dropped and could not be reopened"))
			return
		}
		if !t.sleep(t.reconnectDelay(attempt, cursor.retryMs)) {
			return
		}
		attempt++
	}
}

// openSseStream opens a GET SSE stream; nil means the server answered 405
// (no GET stream).
func (t *StreamableHttpTransport) openSseStream(lastEventID *string) (io.ReadCloser, error) {
	extra := map[string]string{"accept": "text/event-stream"}
	if lastEventID != nil {
		extra["last-event-id"] = *lastEventID
	}
	response, err := t.authorizedFetch(t.stopCtx, http.MethodGet, extra, nil)
	if err != nil {
		return nil, err
	}
	if response.StatusCode == http.StatusMethodNotAllowed {
		discardBody(response)
		return nil, nil
	}
	if err := t.checkResponse(response); err != nil {
		discardBody(response)
		return nil, err
	}
	t.captureSession(response)
	if contentType(response) != "text/event-stream" || response.Body == nil {
		discardBody(response)
		typeName := contentTypeName(response)
		return nil, &McpHttpError{Status: response.StatusCode, Msg: "Unsupported MCP GET response content type: " + typeName}
	}
	return response.Body, nil
}

// isRetryable: network failures and transient statuses are retried; auth,
// session, and protocol errors are not. Upstream treats fetch TypeErrors as
// network failures; in Go any non-McpHttpError from the HTTP client is one
// (D183).
func (t *StreamableHttpTransport) isRetryable(err error) bool {
	if httpErr, ok := errors.AsType[*McpHttpError](err); ok {
		return isTransientStatus(httpErr.Status)
	}
	if authErr, ok := errors.AsType[*McpAuthRequiredError](err); ok {
		return isTransientStatus(authErr.Status)
	}
	if sessionErr, ok := errors.AsType[*McpSessionExpiredError](err); ok {
		return isTransientStatus(sessionErr.Status)
	}
	return true
}

func (t *StreamableHttpTransport) reconnectDelay(attempt int, serverDelayMs *int64) int64 {
	if serverDelayMs != nil {
		return *serverDelayMs
	}
	initial := int64(defaultReconnectInitialMs)
	if t.options.Reconnect != nil && (t.options.Reconnect.InitialDelayMsSet || t.options.Reconnect.InitialDelayMs != 0) {
		initial = t.options.Reconnect.InitialDelayMs
	}
	delay := initial
	maxDelay := t.maxDelay()
	if delay > maxDelay {
		return maxDelay
	}
	for range attempt {
		if delay > 0 && delay > maxDelay/2 {
			return maxDelay
		}
		delay *= 2
	}
	return min(delay, maxDelay)
}

func (t *StreamableHttpTransport) maxDelay() int64 {
	if t.options.Reconnect != nil && (t.options.Reconnect.MaxDelayMsSet || t.options.Reconnect.MaxDelayMs != 0) {
		return t.options.Reconnect.MaxDelayMs
	}
	return defaultReconnectMaxMs
}

func (t *StreamableHttpTransport) maxRetries() int {
	if t.options.Reconnect != nil && (t.options.Reconnect.MaxRetriesSet || t.options.Reconnect.MaxRetries != 0) {
		return t.options.Reconnect.MaxRetries
	}
	return defaultReconnectMaxRetries
}

// sleep waits; false means the transport closed while waiting.
func (t *StreamableHttpTransport) sleep(ms int64) bool {
	// Match setTimeout's clamping instead of overflowing time.Duration or
	// sleeping for days on an untrusted SSE retry field.
	timer := time.NewTimer(jsnum.TimeoutDuration(ms))
	select {
	case <-timer.C:
		return true
	case <-t.stopCtx.Done():
		timer.Stop()
		return false
	}
}

// decodeJSONValue decodes a JSON payload for shape validation.
func decodeJSONValue(data []byte) (any, error) {
	var value any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	return value, nil
}
