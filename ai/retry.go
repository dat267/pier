package ai

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of utils/provider-retry.ts (SDK-style provider request retry) and
// utils/retry.ts (agent-level assistant retry policy).

// ProviderError is an HTTP failure from a provider request, carrying the
// status and response headers the retry policy inspects.
type ProviderError struct {
	Status  int
	Headers http.Header
	Message string
	// Body carries the raw response body for error classification.
	Body string
	// Code carries a provider-specific error code when one is known (for
	// example an AWS modeled exception name such as "ThrottlingException",
	// which upstream reads from the SDK error's `name`).
	Code string
}

func (e *ProviderError) Error() string { return e.Message }

const defaultMaxRetryDelayMS = 60_000

var providerRetrySleep = func(ctx context.Context, delayMS int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(jsnum.TimeoutDuration(max(0, delayMS)))
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// parseHTTPDateLikeDateParse reads the HTTP-date forms JavaScript's Date.parse
// accepts. http.ParseTime alone is too narrow: it rejects RFC 1123 with an
// alphabetic or numeric zone other than GMT, so a server asking for a 20-minute
// wait was retried after the exponential fallback (D632). The codex adapter, the
// Copilot rate-limit wait and this header all reach the date form through
// Date.parse upstream.
func parseHTTPDateLikeDateParse(value string) (time.Time, error) {
	if at, err := http.ParseTime(value); err == nil {
		return at, nil
	}
	trimmed := strings.TrimSpace(value)
	for _, layout := range []string{
		time.RFC1123Z, // RFC 1123 with a numeric zone
		"Mon, 02 Jan 2006 15:04:05 MST",
		"Monday, 02 Jan 2006 15:04:05 MST",
		"Monday, 02-Jan-2006 15:04:05 MST", // RFC 850 with a four-digit year
		"Mon Jan _2 15:04:05 MST 2006",
	} {
		if at, err := time.Parse(layout, trimmed); err == nil {
			return at, nil
		}
	}
	// Date.parse reads "UT" and a trailing "Z" as UTC.
	for _, suffix := range []string{" UT", " Z"} {
		if strings.HasSuffix(trimmed, suffix) {
			if at, err := time.Parse(time.RFC1123, trimmed[:len(trimmed)-len(suffix)]+" GMT"); err == nil {
				return at, nil
			}
			if at, err := time.Parse("Mon Jan _2 15:04:05 MST 2006", trimmed[:len(trimmed)-len(suffix)]+" GMT"); err == nil {
				return at, nil
			}
		}
	}
	return time.Time{}, fmt.Errorf("unparseable HTTP date %q", value)
}

var jsParseFloatPrefix = regexp.MustCompile(`^[+-]?(?:Infinity|(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?)`)

func parseJSFloatPrefix(value string) (float64, bool) {
	value = strings.TrimLeftFunc(value, jsnum.Whitespace)
	prefix := jsParseFloatPrefix.FindString(value)
	if prefix == "" {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(prefix, 64)
	return parsed, err == nil
}

// isRetryableProviderError mirrors the pinned OpenAI/Anthropic SDK retry
// policy; review when either SDK is upgraded.
func isRetryableProviderError(err error) bool {
	// An exact match, not errors.AsType: a ModelsError wrapping a failed OAuth
	// refresh's ProviderError must not become retryable through its cause.
	pe, ok := err.(*ProviderError) // exact match, see above
	if !ok {
		if requestErr, ok := errors.AsType[*url.Error](err); ok {
			if errors.Is(requestErr.Err, context.Canceled) {
				return false
			}
			if errors.Is(requestErr.Err, context.DeadlineExceeded) || errors.Is(requestErr.Err, io.EOF) || errors.Is(requestErr.Err, io.ErrUnexpectedEOF) {
				return true
			}
			var networkErr net.Error
			return errors.As(requestErr.Err, &networkErr)
		}
		var networkErr net.Error
		return errors.As(err, &networkErr)
	}
	if pe.Headers != nil {
		switch pe.Headers.Get("x-should-retry") {
		case "true":
			return true
		case "false":
			return false
		}
	}
	if pe.Status == 0 {
		return true
	}
	return pe.Status == 408 || pe.Status == 409 || pe.Status == 429 || pe.Status >= 500
}

func validateServerRetryDelayMS(delayMS int64, maxRetryDelayMS *int, providerErrorMessage string) (int64, error) {
	maxDelay := int64(defaultMaxRetryDelayMS)
	if maxRetryDelayMS != nil {
		maxDelay = int64(*maxRetryDelayMS)
	}
	if maxDelay > 0 && delayMS > maxDelay {
		return 0, fmt.Errorf(
			"Server requested %ds retry delay (max: %ds). %s",
			int64(math.Ceil(float64(delayMS)/1000)), int64(math.Ceil(float64(maxDelay)/1000)),
			providerErrorMessage,
		)
	}
	return delayMS, nil
}

func validateServerRetryDelayFloat(delayMS float64, maxRetryDelayMS *int, providerErrorMessage string) (int64, error) {
	maxDelay := int64(defaultMaxRetryDelayMS)
	if maxRetryDelayMS != nil {
		maxDelay = int64(*maxRetryDelayMS)
	}
	if maxDelay > 0 && delayMS > float64(maxDelay) {
		requested := JSNumberToString(math.Ceil(delayMS / 1000))
		maxSeconds := int64(math.Ceil(float64(maxDelay) / 1000))
		return 0, fmt.Errorf("Server requested %ss retry delay (max: %ds). %s", requested, maxSeconds, providerErrorMessage)
	}
	if delayMS >= float64(math.MaxInt64) || delayMS < float64(math.MinInt64) || math.IsInf(delayMS, 0) {
		return 0, fmt.Errorf("Server requested an unrepresentable retry delay. %s", providerErrorMessage)
	}
	return validateServerRetryDelayMS(int64(delayMS), maxRetryDelayMS, providerErrorMessage)
}

// GetRetryDelayMS resolves the delay before the next retry attempt
// (port of getRetryDelayMs).
func GetRetryDelayMS(err *ProviderError, retryIndex int, maxRetryDelayMS *int) (int64, error) {
	if err.Headers != nil {
		// Number.isFinite, not a parse success: "NaN" and "Infinity" parse fine
		// and converting them to a delay would be garbage; the unparseable
		// value falls through to the exponential backoff (2bbfcca43).
		if v := err.Headers.Get("retry-after-ms"); v != "" {
			if f, ok := parseJSFloatPrefix(v); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return validateServerRetryDelayFloat(f, maxRetryDelayMS, err.Message)
			}
		}
		if v := err.Headers.Get("retry-after"); v != "" {
			if seconds, ok := parseJSFloatPrefix(v); ok && !math.IsNaN(seconds) && !math.IsInf(seconds, 0) {
				return validateServerRetryDelayFloat(seconds*1000, maxRetryDelayMS, err.Message)
			}
			if at, parseErr := parseHTTPDateLikeDateParse(v); parseErr == nil {
				delay := time.Until(at).Milliseconds()
				return validateServerRetryDelayMS(delay, maxRetryDelayMS, err.Message)
			}
		}
	}
	// min(0.5 * 2^retryIndex, 8) * 1000 * (1 - rand*0.25)
	exponential := math.Min(0.5*math.Pow(2, float64(retryIndex)), 8) * 1000
	return int64(exponential * (1 - rand.Float64()*0.25)), nil
}

// RetryProviderRequest reproduces the retry behavior used by the OpenAI and
// Anthropic SDKs while making the backoff sleep interruptible via ctx.
// Provider-requested delays above MaxRetryDelayMS fail immediately (60
// seconds by default); zero disables the cap.
func RetryProviderRequest(ctx context.Context, request func() (*http.Response, error), options *ProviderRetryOptions) (*http.Response, error) {
	maxRetries := 0
	if options != nil && options.MaxRetries != nil {
		maxRetries = *options.MaxRetries
	}
	retriesRemaining := maxRetries
	for {
		resp, err := request()
		if err == nil {
			return resp, nil
		}
		if ctxErr(ctx) != nil {
			return nil, ctxErr(ctx)
		}
		// Report each failed attempt that carried an HTTP status before the retry
		// decision (provider-retry.ts onErrorResponse, pi v1.7.0).
		if providerErr, ok := err.(*ProviderError); ok && providerErr.Status > 0 && options != nil && options.OnErrorResponse != nil {
			options.OnErrorResponse(ProviderResponse{Status: providerErr.Status, Headers: headersToRecord(providerErr.Headers)})
		}
		if retriesRemaining <= 0 || !isRetryableProviderError(err) {
			return nil, err
		}
		retryIndex := maxRetries - retriesRemaining
		retriesRemaining--
		retryError, isProviderError := err.(*ProviderError) // exact match, as isRetryableProviderError
		if !isProviderError {
			retryError = &ProviderError{Message: err.Error()}
		}
		delay, delayErr := GetRetryDelayMS(retryError, retryIndex, options.maxRetryDelayOrNil())
		if delayErr != nil {
			return nil, delayErr
		}
		if sleepErr := providerRetrySleep(ctx, delay); sleepErr != nil {
			return nil, sleepErr
		}
	}
}

// ProviderRetryOptions tune RetryProviderRequest.
type ProviderRetryOptions struct {
	MaxRetries      *int
	MaxRetryDelayMS *int
	// OnErrorResponse is called for each attempt that failed with an HTTP
	// status, before the retry decision.
	OnErrorResponse func(ProviderResponse)
}

func (o *ProviderRetryOptions) maxRetryDelayOrNil() *int {
	if o == nil {
		return nil
	}
	return o.MaxRetryDelayMS
}

// --- utils/retry.ts: agent-level assistant retry policy ---

// RetryPolicy is the bounded-retry policy for assistant calls.
type RetryPolicy struct {
	Enabled bool
	// MaxRetries is the max retry attempts (0 = no retries). The initial
	// call never counts as a retry.
	MaxRetries int
	// MaxRetriesRaw is the stored number as the reference keeps it, a
	// JavaScript Number. A fractional setting keeps its fraction, because
	// `_retryAttempt >= maxRetries` over a `2.7` allows an attempt that the
	// truncated `2` refuses. Zero when unset, where MaxRetries applies.
	MaxRetriesRaw float64
	// BaseDelayMS: per-attempt delay is BaseDelayMS * 2^(attempt-1) before jitter.
	BaseDelayMS int
	// MaxAgentDelayMS caps each computed delay; defaults to 60 seconds when
	// MaxAgentDelayMSSet is false.
	MaxAgentDelayMS int64
	// MaxAgentDelayMSSet marks a cap that was configured, so a zero or negative
	// value is honored as the reference's `maxAgentDelayMs ?? default` does.
	MaxAgentDelayMSSet bool
}

const DefaultMaxAgentRetryDelayMS = 60_000

// maxSafeInteger is JavaScript's Number.MAX_SAFE_INTEGER (2^53-1).
const maxSafeInteger = 1<<53 - 1

// RetryDelayMS computes the delay for an attempt (1-indexed). It mirrors the
// reference's `Math.min(Number.isSafeInteger(delay) ? delay :
// Number.MAX_SAFE_INTEGER, maxAgentDelayMs ?? default)`: a delay beyond the
// safe-integer range clamps to 2^53-1, and a configured zero or negative cap is
// honored rather than replaced by the default.
func RetryDelayMS(policy RetryPolicy, attempt int) int64 {
	delay := float64(policy.BaseDelayMS) * math.Pow(2, float64(max(0, attempt-1)))
	safeDelay := delay
	if !isSafeInteger(delay) {
		safeDelay = maxSafeInteger
	}
	// A non-zero cap is honored without the flag, as it always was; the flag is
	// what lets an explicit zero survive.
	capDelay := float64(DefaultMaxAgentRetryDelayMS)
	if policy.MaxAgentDelayMSSet || policy.MaxAgentDelayMS != 0 {
		capDelay = float64(policy.MaxAgentDelayMS)
	}
	return int64(math.Min(safeDelay, capDelay))
}

// isSafeInteger is Number.isSafeInteger: a finite integral value within
// ±(2^53-1).
func isSafeInteger(value float64) bool {
	return !math.IsInf(value, 0) && !math.IsNaN(value) && value == math.Trunc(value) &&
		value >= -maxSafeInteger && value <= maxSafeInteger
}

// RetryCallbacks are emitted by RetryAssistantCall around each retry.
type RetryCallbacks struct {
	// OnRetryScheduled fires before the backoff sleep of each retry (1-indexed).
	OnRetryScheduled func(attempt, maxAttempts int, delayMS int64, errorMessage string) error
	// OnRetryAttemptStart fires after the sleep, before the retried call.
	OnRetryAttemptStart func() error
	// OnRetryFinished fires once when the loop ends.
	OnRetryFinished func(success bool, attempt int, finalError string) error
}

// RetryAssistantCall runs a single assistant-producing call with bounded
// retry on transient errors (port of retryAssistantCall).
func RetryAssistantCall(
	ctx context.Context,
	produce func() (*AssistantMessage, error),
	policy *RetryPolicy,
	callbacks *RetryCallbacks,
) (*AssistantMessage, error) {
	maxAttempts := 0
	// maxRetries is the budget the reference compares against, kept as the
	// stored JavaScript Number: a fractional `2.7` allows three retries where
	// the truncated `2` allows two (utils/retry.ts retryAssistantCall, and
	// agent-session.ts:1272 for the turn retry).
	maxRetries := 0.0
	if policy != nil && policy.Enabled {
		maxRetries = policy.MaxRetriesRaw
		if maxRetries == 0 {
			maxRetries = float64(policy.MaxRetries)
		}
		maxAttempts = policy.MaxRetries
	}
	finish := func(success bool, attempt int, finalError string) error {
		if callbacks != nil && callbacks.OnRetryFinished != nil {
			return callbacks.OnRetryFinished(success, attempt, finalError)
		}
		return nil
	}

	attempt := 0
	lastRetry := -1
	var lastErrorMessage string
	for {
		response, err := produce()
		if err != nil {
			return nil, err
		}

		// Abort: terminal but not successful. Never retried.
		if response.StopReason == StopAborted {
			if lastRetry > 0 {
				if err := finish(false, lastRetry, ""); err != nil {
					return nil, err
				}
			}
			return response, nil
		}

		// Success: non-error responses return as-is.
		if response.StopReason != StopError {
			if lastRetry > 0 {
				if err := finish(true, lastRetry, ""); err != nil {
					return nil, err
				}
			}
			return response, nil
		}

		finalMessage := ""
		if response.ErrorMessage != nil {
			finalMessage = *response.ErrorMessage
		}
		// Non-retryable, or budget exhausted.
		if float64(attempt) >= maxRetries || !IsRetryableAssistantError(response) {
			if lastRetry > 0 {
				if err := finish(false, lastRetry, finalMessage); err != nil {
					return nil, err
				}
			}
			return response, nil
		}

		attempt++
		lastRetry = attempt
		lastErrorMessage = cmp.Or(finalMessage, "Unknown error")
		delayMS := RetryDelayMS(*policy, attempt)
		if callbacks != nil && callbacks.OnRetryScheduled != nil {
			if err := callbacks.OnRetryScheduled(attempt, maxAttempts, delayMS, lastErrorMessage); err != nil {
				return nil, err
			}
		}

		select {
		case <-time.After(jsnum.TimeoutDuration(delayMS)):
		case <-ctx.Done():
			// Aborts during backoff normalize to an aborted AssistantMessage.
			if err := finish(false, attempt, lastErrorMessage); err != nil {
				return nil, err
			}
			aborted := *response
			aborted.ErrorMessage = nil
			aborted.StopReason = StopAborted
			return &aborted, nil
		}
		if callbacks != nil && callbacks.OnRetryAttemptStart != nil {
			if err := callbacks.OnRetryAttemptStart(); err != nil {
				return nil, err
			}
		}
	}
}

// buildProviderErrorPattern joins the reference's /i patterns as one regexp.
// The reference regexes have no /s flag, so `.` excludes CR, U+2028 and U+2029
// as well as LF; Go's `.` only excludes LF, so translate the dots (leaving
// escapes and character classes alone).
//
// The `/i` flag is JavaScript's, which without /u folds ASCII only. Go's `(?i)`
// applies Unicode simple folding and maps U+017F (LONG S) onto `s`, so
// `inſufficient_quota` matched the non-retryable limit pattern here and made a
// billing error retryable where the reference does not (D742). ASCII letters
// are spelled out as `[sS]` pairs instead, the same way compileOverflowPattern
// translates its patterns. Character classes need the same treatment: `(?i)`
// made `[^a-z0-9]` exclude `Z` as well, so the class bodies are expanded too.
func buildProviderErrorPattern(patterns []string) *regexp.Regexp {
	var builder strings.Builder
	for index, pattern := range patterns {
		if index > 0 {
			builder.WriteByte('|')
		}
		inClass := false
		for position := 0; position < len(pattern); position++ {
			char := pattern[position]
			switch {
			case char == '\\' && position+1 < len(pattern):
				if pattern[position+1] == 's' {
					// JavaScript's `\s`, not RE2's ASCII-only one (D743).
					builder.WriteString(`[` + JSWhitespaceClass + `]`)
					position++
					continue
				}
				builder.WriteByte(char)
				position++
				builder.WriteByte(pattern[position])
			case char == '[' && !inClass:
				end := strings.IndexByte(pattern[position+1:], ']')
				if end < 0 {
					inClass = true
					builder.WriteByte(char)
					continue
				}
				body := pattern[position+1 : position+1+end]
				builder.WriteByte('[')
				builder.WriteString(ExpandASCIIFolding(body))
				builder.WriteByte(']')
				position += end + 1
			case char == '.' && !inClass:
				builder.WriteString(`[^\n\r\x{2028}\x{2029}]`)
			case !inClass && (char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'):
				builder.WriteByte('[')
				builder.WriteByte(char | 32)
				builder.WriteByte(char &^ 32)
				builder.WriteByte(']')
			default:
				builder.WriteByte(char)
			}
		}
	}
	return regexp.MustCompile(builder.String())
}

// ExpandASCIIFolding rewrites a character-class body so that it matches ASCII
// letters in both cases, which is what a JavaScript class under `/i` does.
// `^a-z0-9` becomes `^a-zA-Z0-9` and `a` becomes `aA`; escapes are left alone.
// Exported for the session-search regex compiler, which faces the same rule.
func ExpandASCIIFolding(body string) string {
	isLower := func(c byte) bool { return c >= 'a' && c <= 'z' }
	isUpper := func(c byte) bool { return c >= 'A' && c <= 'Z' }
	isLetter := func(c byte) bool { return isLower(c) || isUpper(c) }
	var out strings.Builder
	for index := 0; index < len(body); index++ {
		char := body[index]
		if char == '\\' && index+1 < len(body) {
			out.WriteByte(char)
			index++
			out.WriteByte(body[index])
			continue
		}
		if index+2 < len(body) && body[index+1] == '-' && isLetter(char) && isLetter(body[index+2]) &&
			(isLower(char) == isLower(body[index+2])) {
			out.WriteString(body[index : index+3])
			if isLower(char) {
				out.WriteString(strings.ToUpper(body[index : index+3])[:1] + "-" + strings.ToUpper(body[index+2:index+3]))
			} else {
				out.WriteString(strings.ToLower(body[index : index+3])[:1] + "-" + strings.ToLower(body[index+2:index+3]))
			}
			index += 2
			continue
		}
		if isLetter(char) {
			out.WriteByte(char)
			if isLower(char) {
				out.WriteByte(char - 32)
			} else {
				out.WriteByte(char + 32)
			}
			continue
		}
		out.WriteByte(char)
	}
	return out.String()
}

// Non-retryable provider limit errors (subscription/account limits, billing).
var nonRetryableProviderLimitErrorPattern = buildProviderErrorPattern([]string{
	`GoUsageLimitError`, `FreeUsageLimitError`,
	`Monthly usage limit reached`, `available balance`,
	`insufficient_quota`, `out of budget`, `quota exceeded`, `billing`,
	// Sign in with ChatGPT: the subscription's shared usage limit, which
	// resets after hours rather than seconds.
	`subscription_sharing_usage_limit_exceeded`,
	// Sign in with ChatGPT on a ChatGPT Business plan: a usage limit set by the
	// workspace admin. Only the admin can raise it (upstream v1.4.0 cedefc532).
	`subscription_sharing_workplace_individual_usage_limit_exceeded`,
	// Zhipu/Z.ai (open.bigmodel.cn) error code 1308: the plan's usage limit is
	// reached, sent as HTTP 429. It resets after hours, not seconds (pi v1.5.0
	// utils/retry.ts, #11537). Upstream writes a lookahead; RE2 has none, so the
	// boundary consumes one non-digit or the end of the message.
	`"code"\s*:\s*"?1308(?:[^0-9]|$)`,

	// Google AI Ultra plan: the monthly allowance shared by all plan models,
	// and a model the plan does not include (a 429 with a limit of zero). The
	// first is Google's own allowance text; the others are hints
	// google_interactions_errors.go adds to Google's text, which may read
	// "429 ... rate limit exceeded".
	`reached (?:your monthly|today's) .*?(?:allowance|limit)`,
	`Monthly Google AI Ultra allowance reached`,
	`is not available on the Google AI Ultra plan`,
})

// Retryable provider/transport errors.
var retryableProviderErrorPattern = buildProviderErrorPattern([]string{
	`overloaded`, `server_busy`, `servers are currently busy`, `currently experiencing high demand`, `model is at capacity`,
	// A request that waited too long in the provider's queue (retry.ts, v1.6.1).
	`admission ceiling`,
	`rate.?limit`,
	// OpenAI 429 `slow_down` (Codex) and Alibaba Qwen throttle wording (#12240).
	`rate increased too quickly`, `too many requests`,
	// FormatBedrockError's prefix for ThrottlingException. Bedrock reports both the
	// token and the request throttle as that one exception, and only the request
	// wording matched `too many requests`, so the token throttle was never retried
	// (#12573, pi v1.8.0 84975815b). Anchored: a message that merely quotes the
	// prefix mid-sentence is a validation error, not a throttle.
	`^throttling error:`,
	// A status code only when it stands alone: digits inside a request id or a
	// byte count are not a status code (upstream v1.4.0 6e491cfa9, #11057).
	// Upstream writes this with a lookbehind; RE2 has none, so the boundary is
	// matched by consuming it.
	`(?:^|[^a-z0-9])(?:429|500|502|503|504|520|524|525)(?:[^a-z0-9]|$)`,
	`service.?(?:is.?)?(?:temporarily.?)?unavailable`,
	// Gateway wording; "temporarily" is required (retry.ts, v1.6.1, #12227).
	`provider.?(?:is.?)?temporarily.?unavailable`, `server.?error`, `internal.?error`,
	`provider.?returned.?(?:an.?)?error`,
	// Anthropic's internal error event (retry.ts, v1.6.1).
	`"type"\s*:\s*"api_error"`, `exceeded request buffer limit while retrying upstream`,
	`unable to forward upstream`,
	// Other gateway upstream failures relayed as `response.failed` error codes
	// (upstream v1.4.0 698a2d23b, #10920).
	`upstream.?request.?failed`, `upstream_stream_read_error`, `stream was interrupted`, `http/?2 stream failed`,
	// The same gateway's SSE wording: `upstream_error: upstream SSE stream failed`
	// ended the turn because it matched neither of the two entries above
	// (pi v1.8.0 e67240c1f, utils/retry.ts, #12605).
	`upstream.?sse.?stream.?failed`,
	`network.?error`, `connection.?error`, `connection.?refused`, `connection.?lost`,
	`other side closed`, `fetch failed`,
	// A gateway mid-stream drop relayed as an Anthropic-style `api_error` event,
	// e.g. {"type":"error","error":{"type":"api_error","message":"Connection
	// closed."}} (retry.ts, v1.6.0, #12064).
	`connection.?closed`,
	// node-fetch system errors, e.g. the Google ADC OAuth token refresh used by
	// google-vertex. The reason is often empty (upstream v1.4.0 0fbdbd3f8, #10996).
	`request to \S+ failed, reason:`,
	`getaddrinfo`, `ENOTFOUND`, `EAI_AGAIN`,
	`upstream.?connect`, `reset before headers`, `socket hang up`, `socket connection was closed`,
	// OS-level socket aborts (D171): "software caused connection abort"
	// (ECONNABORTED — what Termux and Windows emit), "connection reset by peer"
	// (ECONNRESET), "broken pipe" (EPIPE) and "unexpected EOF" all mean what the
	// fetch and websocket phrasings above mean. Upstream's list omits them.
	`connection.?abort`, `connection.?reset`, `broken.?pipe`, `unexpected.?eof`,
	// Bare Node socket error codes, e.g. "read ECONNRESET", "write EPIPE" or
	// "connect ETIMEDOUT 1.2.3.4:443", which a transport can report without any
	// other wording (retry.ts, v1.6.0, #12128). ETIMEDOUT has no space, so the
	// `timed? out` phrasing above cannot match it. The RE2 form of upstream's
	// lookarounds consumes the boundary.
	`(?:^|[^a-z0-9_])(?:ECONNRESET|ECONNABORTED|ECONNREFUSED|ETIMEDOUT|EPIPE)(?:[^a-z0-9_]|$)`,
	`timed? out`, `timeout`, `terminated`,
	// Claude 5.6 and later output that never matched a strict schema. The
	// request is valid and a new attempt can succeed; Anthropic's adapter also
	// sends the session's preferred strict tools non-strict (pi v1.11.0
	// 0f4cef67b, utils/retry.ts).
	`schema_enforcement_failed`,
	`websocket.?closed`, `websocket.?error`,
	// Codex 60-minute WebSocket lifetime limit, as code or text (pi v1.10.0
	// 23b38e60d utils/retry.ts, #12124).
	`websocket.?connection.?limit.?reached`,
	`ended without`, `stream ended before message_stop`,
	`stream ended before a terminal response event`, `http2 request did not get a response`,
	// OpenRouter/Mistral `finish_reason: "error"` and OpenRouter wrappers (retry.ts, v1.6.1).
	`provider finish_reason: error`, `provider stopped with: error`,
	// Gemini's transient MALFORMED_RESPONSE stop on the native google-generative-ai
	// and google-vertex adapters (#12622, pi v1.8.0 db5ee1b18). Deliberately not a
	// bare "malformed": MALFORMED_FUNCTION_CALL is the model misusing a tool and
	// must stay non-retryable.
	`provider stopped with: malformed_response`,
	`returned an empty response`, `stopped before completing the response`,
	// Gateway mid-stream failures relayed as SSE `event: error` frames (#12227).
	`ended the response before it was complete`, `connection to the provider was reset`,
	`reported a failure while generating the response`,
	`repeat the request later`,
	// Codex CLI mid-stream disconnect relayed by proxies that wrap the Codex CLI,
	// e.g. "stream closed before response.completed" (upstream v1.4.0 29057ece3).
	`stream disconnected before completion`,
	// Magpie gateway relaying a dropped upstream Anthropic stream, e.g.
	// "Claude Code's stream from Anthropic was cut short after the reply had
	// begun" (upstream v1.5.2 b4afdddf, #11879).
	`cut short after the reply had begun`,
	// Go's net/http2 surfaces peer-reset streams as `stream error: stream ID N;
	// CODE; received from peer`. Retry that transport error like D171's socket
	// resets; Go's HTTP/2 wording has no upstream fetch/websocket equivalent.
	`stream error: stream ID`, `http2: server sent GOAWAY`,
	// Bedrock cancels a stalled HTTP/2 connection with this text (#10379).
	`pending stream has been canceled`,
	`retry delay`,
	`you can retry your request`, `try your request again`, `please retry your request`,
	// A gateway that rejects a request without a status or a retry hint, for
	// example "The request was rejected." relayed as an Anthropic api_error
	// event with no HTTP code. Nothing in the wording says the request is
	// malformed, so the port treats it like the retryable phrasings above; a
	// persistent rejection still exhausts the attempt budget.
	`request was rejected`, `request has been rejected`,
	`ResourceExhausted`,
	// Sign in with ChatGPT: usage or user data temporarily unavailable. Usage
	// failures can arrive mid-stream without an HTTP 503 in the message.
	`subscription_sharing_usage_unavailable`, `subscription_sharing_user_unavailable`,
})

// openDesignUpstreamErrorPattern matches the bare upstream_error code the
// OpenDesign Link gateway returns in its 400 envelope. OpenDesign's official
// client treats that code as retryable (D866).
var openDesignUpstreamErrorPattern = buildProviderErrorPattern([]string{`upstream_error`})

// IsRetryableAssistantError classifies whether a failed assistant message
// looks like a transient provider or transport error.
func IsRetryableAssistantError(message *AssistantMessage) bool {
	if message.StopReason != StopError || message.ErrorMessage == nil {
		return false
	}
	errorMessage := *message.ErrorMessage
	if nonRetryableProviderLimitErrorPattern.MatchString(errorMessage) {
		return false
	}
	if message.Provider == "opendesign" && openDesignUpstreamErrorPattern.MatchString(errorMessage) {
		return true
	}
	return retryableProviderErrorPattern.MatchString(errorMessage)
}

// FoldASCIIOnly rewrites a JavaScript `/i` pattern so RE2 matches the same
// spellings. Without `/u` JavaScript folds ASCII only, while Go's `(?i)`
// applies Unicode simple folding (U+017F onto "s"). Each ASCII letter becomes a
// `[sS]` pair and each character class body goes through ExpandASCIIFolding;
// escapes are copied verbatim, and an unclosed class is passed through so
// regexp.Compile still reports the syntax error the reference reports.
func FoldASCIIOnly(pattern string) string {
	var out strings.Builder
	for index := 0; index < len(pattern); index++ {
		char := pattern[index]
		switch {
		case char == '\\' && index+1 < len(pattern):
			out.WriteByte(char)
			index++
			out.WriteByte(pattern[index])
		case char == '(' && index+2 < len(pattern) && pattern[index+1] == '?' && strings.ContainsRune("smiU", rune(pattern[index+2])):
			// A RE2 inline flag group such as `(?s:.*)?`: copy it verbatim, or
			// the `s` would be rewritten into a `[sS]` character class.
			close := strings.IndexByte(pattern[index:], ':')
			if close < 0 {
				out.WriteByte(char)
				continue
			}
			out.WriteString(pattern[index : index+close+1])
			index += close
		case char == '[':
			end := strings.IndexByte(pattern[index+1:], ']')
			if end < 0 {
				out.WriteString(pattern[index:])
				return out.String()
			}
			out.WriteByte('[')
			out.WriteString(ExpandASCIIFolding(pattern[index+1 : index+1+end]))
			out.WriteByte(']')
			index += end + 1
		case char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z':
			out.WriteByte('[')
			out.WriteByte(char | 32)
			out.WriteByte(char &^ 32)
			out.WriteByte(']')
		default:
			out.WriteByte(char)
		}
	}
	return out.String()
}
