package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestRetryDelayFallsBackToExponentialOnUnparseableHeaders pins 2bbfcca43
// (#9571): a Retry-After value that parses to a non-finite number must fall
// through to the exponential backoff instead of returning an unusable delay
// (Go's ParseFloat accepts "NaN" and "Infinity" without error, and converting
// those to int64 is not a defined value).
// provider-retry.ts validates the finite JavaScript number before applying its delay cap.
func TestRetryDelayRejectsFiniteHeaderBeyondInt64(t *testing.T) {
	providerErr := &ProviderError{Message: "boom", Headers: http.Header{"Retry-After-Ms": []string{"1e100"}}}
	maxDelay := 60_000
	if _, err := GetRetryDelayMS(providerErr, 0, &maxDelay); err == nil {
		t.Fatal("expected a server-delay cap error for a finite oversized value")
	}
}

// provider-retry.ts uses Number.parseFloat, which accepts a numeric prefix.
func TestRetryDelayParsesNumericPrefixes(t *testing.T) {
	for _, testCase := range []struct {
		header string
		value  string
		want   int64
	}{
		{"Retry-After-Ms", "1250ms", 1250},
		{"Retry-After-Ms", "\u00a01250ms", 1250},
		{"Retry-After", "2.5 seconds", 2500},
	} {
		providerErr := &ProviderError{Message: "boom", Headers: http.Header{testCase.header: []string{testCase.value}}}
		got, err := GetRetryDelayMS(providerErr, 0, nil)
		if err != nil || got != testCase.want {
			t.Errorf("GetRetryDelayMS(%q) = %d, %v; want %d, nil", testCase.value, got, err, testCase.want)
		}
	}
}

// provider-retry.ts retries APIConnectionError instances with no HTTP status.
func TestRetryableNetworkErrorsMatchSDKConnectionErrors(t *testing.T) {
	err := &url.Error{Op: "Post", URL: "https://api.example/v1", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}
	if !isRetryableProviderError(err) {
		t.Fatal("network connection error is not retryable")
	}
	if isRetryableProviderError(errors.New("invalid request")) {
		t.Fatal("ordinary local error should not be retried")
	}
	badURL := &url.Error{Op: "Post", URL: "bad:", Err: errors.New("unsupported protocol scheme")}
	if isRetryableProviderError(badURL) {
		t.Fatal("invalid request URL should not be retried")
	}
}

// RetryProviderRequest retries network errors like the SDK's APIConnectionError.
func TestRetryProviderRequestRetriesConnectionErrors(t *testing.T) {
	previousSleep := providerRetrySleep
	providerRetrySleep = func(context.Context, int64) error { return nil }
	defer func() { providerRetrySleep = previousSleep }()

	maxRetries := 1
	attempts := 0
	response, err := RetryProviderRequest(context.Background(), func() (*http.Response, error) {
		attempts++
		if attempts == 1 {
			return nil, &url.Error{Op: "Post", URL: "https://api.example/v1", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}
		}
		return &http.Response{StatusCode: http.StatusOK}, nil
	}, &ProviderRetryOptions{MaxRetries: &maxRetries})
	if err != nil || response == nil || response.StatusCode != http.StatusOK || attempts != 2 {
		t.Fatalf("response = %v, err = %v, attempts = %d; want one retry and success", response, err, attempts)
	}
}

func TestRetryDelayFallsBackToExponentialOnUnparseableHeaders(t *testing.T) {
	cases := []struct {
		name   string
		header string
		value  string
	}{
		{"retry-after-ms NaN", "Retry-After-Ms", "NaN"},
		{"retry-after-ms Infinity", "Retry-After-Ms", "Infinity"},
		{"retry-after Infinity", "Retry-After", "Infinity"},
		{"retry-after NaN", "Retry-After", "NaN"},
	}
	for _, testCase := range cases {
		err := &ProviderError{Message: "boom", Headers: http.Header{testCase.header: []string{testCase.value}}}
		delay, delayErr := GetRetryDelayMS(err, 0, nil)
		if delayErr != nil {
			t.Fatalf("%s: %v", testCase.name, delayErr)
		}
		// retryIndex 0: min(0.5 * 2^0, 8) * 1000 * (1 - rand*0.25) in [375, 500].
		if delay < 375 || delay > 500 {
			t.Fatalf("%s: delay = %d ms, want the 375-500 ms exponential band", testCase.name, delay)
		}
	}
}

// TestRetryDelayParsesHTTPDateFormsLikeDateParse pins the header's HTTP-date arm
// to JavaScript's Date.parse. Upstream reads the header with
// `Number.parseFloat(v)`, and when that is NaN (`String(v)` of NaN) falls to
// `Date.parse(v) - Date.now()`:
//
//	const seconds = Number.parseFloat(retryAfter);
//	const delayMs = Number.isNaN(seconds) ? Date.parse(retryAfter) - Date.now() : seconds * 1000;
//
// Date.parse accepts the RFC 1123, RFC 850 and asctime forms, and none of them
// begins with a digit, so all three reach that arm. Go's http.ParseTime rejects
// RFC 1123 with a numeric zone and asctime, and the port felt back to the
// exponential delay: a server asking for a 20-minute wait was retried after
// ~400 ms, or, for the two forms whose first token happens to parse, rejected
// with "Server requested 1200s retry delay" (D632).
func TestRetryDelayParsesHTTPDateFormsLikeDateParse(t *testing.T) {
	when := time.Now().Add(20 * time.Minute).UTC()
	layouts := []string{
		"Mon, 02 Jan 2006 15:04:05 MST",  // RFC 1123
		"Monday, 02-Jan-06 15:04:05 MST", // RFC 850
		"Mon Jan _2 15:04:05 2006",       // asctime
		"Mon, 02 Jan 2006 15:04:05 -0700",
	}
	noCap := 0
	for _, layout := range layouts {
		header := when.Format(layout)
		headers := http.Header{}
		headers.Set("Retry-After", header)
		delay, err := GetRetryDelayMS(&ProviderError{Message: "boom", Headers: headers}, 1, &noCap)
		if err != nil {
			t.Errorf("%s (%q): uncapped err = %v; want the 20-minute delay", layout, header, err)
			continue
		}
		if delay < 19*60*1000 || delay > 21*60*1000 {
			t.Errorf("%s (%q): delay = %d ms; want about 20 minutes", layout, header, delay)
		}
		// With the default cap the same date must report the cap. Do not pin
		// the rendered seconds: the parsed header has whole-second precision, so
		// any scheduler pause past the next second lowers the ceil by one.
		_, err = GetRetryDelayMS(&ProviderError{Message: "boom", Headers: headers}, 1, nil)
		if err == nil || !strings.Contains(err.Error(), "retry delay (max: 60s)") {
			t.Errorf("%s (%q): capped err = %v; want the default 60s cap", layout, header, err)
		}
	}
}

// Reference: pi v1.12.0 (145f6b3a1) utils/provider-retry.ts falls back to
// Date.parse for a non-numeric Retry-After. Date.parse trims leading U+FEFF
// and rejects a trailing U+0085; strings.TrimSpace is the opposite in both.
func TestRetryDelayHTTPDateTrimsLikeDateParse(t *testing.T) {
	when := time.Now().Add(20 * time.Minute).UTC()
	noCap := 0
	bom := http.Header{}
	bom.Set("Retry-After", "\uFEFF"+when.Format("Mon, 02 Jan 2006 15:04:05 MST"))
	delay, err := GetRetryDelayMS(&ProviderError{Message: "boom", Headers: bom}, 1, &noCap)
	if err != nil || delay < 19*60*1000 || delay > 21*60*1000 {
		t.Fatalf("BOM-prefixed HTTP date = %d, %v; want the parsed 20-minute delay", delay, err)
	}
	trailingNEL := http.Header{}
	trailingNEL.Set("Retry-After", when.Format("Mon, 02 Jan 2006 15:04:05 MST")+"\u0085")
	delay, err = GetRetryDelayMS(&ProviderError{Message: "boom", Headers: trailingNEL}, 0, nil)
	if err != nil || delay < 375 || delay > 500 {
		t.Fatalf("NEL-suffixed HTTP date = %d, %v; want the exponential fallback", delay, err)
	}
}

// Upstream interpolates Math.ceil(delayMs/1000) with String(number), so a large
// delay is not rendered in exponential notation.
func TestServerRetryDelayMessageUsesJSNumber(t *testing.T) {
	max := 1000
	_, err := validateServerRetryDelayFloat(1e9, &max, "boom")
	if err == nil || !strings.Contains(err.Error(), "Server requested 1000000s retry delay") {
		t.Fatalf("err = %v", err)
	}
}

// Status codes are only status codes when they stand alone. Upstream v1.4.0
// 6e491cfa9 (issue #11057): digits inside a request id or a byte count used to
// match "503"/"524" and made a permanent failure retryable.
func TestRetryableStatusCodesMatchOnlyStandaloneNumbers(t *testing.T) {
	retryable := []string{
		`{"error":{"message":"Internal server error"},"status":500}`,
		`upstream returned 503`,
		`Error: 429 Too Many Requests`,
		`503`,
		`got 524 from the gateway`,
		`code=502, message=bad gateway`,
	}
	for _, message := range retryable {
		if !IsRetryableAssistantError(errorAssistant(message)) {
			t.Fatalf("%q should be retryable", message)
		}
	}
	notRetryable := []string{
		`401 {"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"},"request_id":"req_011CU503xyz"}`,
		`400 image exceeds 5 MB maximum: 5316784 bytes > 5242880 bytes`,
		`400 model gpt-5.1 refuses the request`,
	}
	for _, message := range notRetryable {
		if IsRetryableAssistantError(errorAssistant(message)) {
			t.Fatalf("%q must not be retryable: the digits are not a status code", message)
		}
	}
}

// TestRetryableGoogleMalformedResponse pins D782. The native Google adapters map
// FinishReason.MALFORMED_RESPONSE to `Provider stopped with: MALFORMED_RESPONSE`,
// which matched no retryable pattern, so a transient malformed response was never
// retried (#12622, pi v1.8.0 db5ee1b18). MALFORMED_FUNCTION_CALL stays
// non-retryable: it is the model misusing a tool, not a transient failure.
func TestRetryableGoogleMalformedResponse(t *testing.T) {
	if !IsRetryableAssistantError(errorAssistant("Provider stopped with: MALFORMED_RESPONSE")) {
		t.Fatal("a transient MALFORMED_RESPONSE stop should be retried")
	}
	for _, message := range []string{
		"Provider stopped with: MALFORMED_FUNCTION_CALL",
		"Provider stopped with: SAFETY",
		"Provider stopped with: MISSING_THOUGHT_SIGNATURE",
	} {
		if IsRetryableAssistantError(errorAssistant(message)) {
			t.Fatalf("%q must not be retryable", message)
		}
	}
}

// TestRetryableBedrockThrottling pins D780. Bedrock reports both token and request
// throttles as `ThrottlingException`, rendered by FormatBedrockError with a
// "Throttling error:" prefix. `too many requests` already matched the request
// throttle, but the token throttle's "Too many tokens" matched nothing, so it was
// never retried (#12573, pi v1.8.0 84975815b).
func TestRetryableBedrockThrottling(t *testing.T) {
	for _, message := range []string{
		"Throttling error: Too many tokens, please wait before trying again.",
		"Throttling error: Too many requests, please wait before trying again.",
	} {
		if !IsRetryableAssistantError(errorAssistant(message)) {
			t.Fatalf("%q should be retryable", message)
		}
	}
	// The prefix must START the message: a validation error that merely quotes it
	// is not a throttle, and must not be retried.
	for _, message := range []string{
		"Validation error: unexpected Throttling error: prefix",
		"Throttling error is not how this message starts",
	} {
		if IsRetryableAssistantError(errorAssistant(message)) {
			t.Fatalf("%q must not be retryable", message)
		}
	}
}

// TestOpenDesignUpstreamErrorIsRetryable pins D866. OpenDesign's agent protocol
// marks upstream_error frames retryable (apps/daemon/src/agent-protocol/acp/rpc.ts:171)
// and its failure classifier lists the code among transient upstream failures
// (apps/daemon/src/run-failure-classification.ts:430, commit cf58d38).
// The gateway returns the bare 400 envelope "The request could not be
// completed", which pi's retryable pattern does not match.
func TestOpenDesignUpstreamErrorIsRetryable(t *testing.T) {
	message := `400: {"message":"[code=upstream_error] The request could not be completed.","type":"upstream_error","code":"upstream_error"}`
	text := message
	openDesign := &AssistantMessage{StopReason: StopError, Provider: "opendesign", ErrorMessage: &text}
	if !IsRetryableAssistantError(openDesign) {
		t.Fatalf("opendesign upstream_error must be retryable")
	}
	other := &AssistantMessage{StopReason: StopError, Provider: "openrouter", ErrorMessage: &text}
	if IsRetryableAssistantError(other) {
		t.Fatalf("another provider's plain upstream_error must keep pi's classification")
	}
}

// errorAssistant wraps a provider error message in a failed assistant message.
func errorAssistant(message string) *AssistantMessage {
	text := message
	return &AssistantMessage{StopReason: StopError, ErrorMessage: &text}
}

// Gateway and transport wording relayed by proxies is transient. Upstream
// v1.4.0: 29057ece3 (Codex CLI mid-stream disconnect), 698a2d23b (gateway
// upstream failures sent as response.failed codes, #10920) and 0fbdbd3f8
// (node-fetch system errors from the Vertex OAuth refresh, #10996).
func TestRetryableProviderErrorsMatchRelayedGatewayWording(t *testing.T) {
	retryable := []string{
		// 29057ece3
		"stream disconnected before completion: stream closed before response.completed",
		// 698a2d23b
		"upstream_error: Upstream request failed",
		"upstream_stream_read_error: read tcp 10.0.0.1:443: connection reset by peer",
		"stream was interrupted",
		"Upstream HTTP/2 stream failed",
		// e67240c1f: the same gateway's SSE wording. It matched neither the
		// request-failed nor the HTTP/2 entry, so an automatic retry ended the
		// turn instead (D794).
		"upstream_error: upstream SSE stream failed",
		"Upstream SSE stream failed",
		"upstream sse stream failed",
		// 0fbdbd3f8
		"request to https://oauth2.googleapis.com/token failed, reason:",
		"request to https://oauth2.googleapis.com/token failed, reason: connect ECONNREFUSED 127.0.0.1:9",
	}
	for _, message := range retryable {
		if !IsRetryableAssistantError(errorAssistant(message)) {
			t.Fatalf("%q should be retryable", message)
		}
	}
	// A request that merely failed is not a node-fetch transport failure.
	for _, message := range []string{
		"400 request to the model failed validation",
		"404 upstream request not found",
	} {
		if IsRetryableAssistantError(errorAssistant(message)) {
			t.Fatalf("%q must not be retryable", message)
		}
	}
}

// A gateway can reject a request without a status or a retry hint, relaying
// "The request was rejected." as an Anthropic api_error event. Nothing in that
// wording says the request is malformed, so it is retried like the other
// retryable phrasings; a persistent rejection exhausts the attempt budget.
// When the rejection does carry a 4xx, the transport classifier still declines
// it, because a stated status is authoritative.
func TestRejectedRequestIsRetryableWithoutAStatus(t *testing.T) {
	for _, message := range []string{
		"The request was rejected.",
		"Error: The request was rejected.",
		"The request has been rejected",
	} {
		if !IsRetryableAssistantError(errorAssistant(message)) {
			t.Fatalf("%q should be retryable", message)
		}
	}
	// A limit that happens to mention rejection is still a limit.
	if IsRetryableAssistantError(errorAssistant("insufficient_quota: the request was rejected")) {
		t.Fatal("a quota limit must not become retryable")
	}
	// A stated 4xx is authoritative and is not retried.
	for _, status := range []int{400, 401, 403, 404} {
		if isRetryableProviderError(&ProviderError{Status: status, Message: "The request was rejected."}) {
			t.Fatalf("status %d must not be retryable", status)
		}
	}
}

// A ChatGPT Business workspace limit is set by the workspace admin, so retrying
// it cannot succeed. Upstream v1.4.0 cedefc532 lists it with the subscription
// limits instead of leaving it to the retry policy.
func TestChatGPTWorkspaceLimitIsNotRetryable(t *testing.T) {
	// A limit that arrives with an otherwise retryable status must still be
	// treated as a limit, which is the ordering upstream relies on.
	message := errorAssistant("429 subscription_sharing_workplace_individual_usage_limit_exceeded usage limit reached")
	if IsRetryableAssistantError(message) {
		t.Fatal("a workspace usage limit must not be retried")
	}
	// The shared subscription limit stays non-retryable as before.
	if IsRetryableAssistantError(errorAssistant("429 subscription_sharing_usage_limit_exceeded rate limit")) {
		t.Fatal("a shared subscription limit must not be retried")
	}
}

// Zhipu/Z.ai (open.bigmodel.cn) sends its plan usage limit as HTTP 429 with
// error code 1308; it resets after hours, so a retry cannot succeed (pi v1.5.0
// utils/retry.ts).
func TestZhipuPlanLimitIsNotRetryable(t *testing.T) {
	message := errorAssistant(`429 {"error":{"code":1308,"message":"The usage limit for this plan has been reached."}}`)
	if IsRetryableAssistantError(message) {
		t.Fatal("a Zhipu plan usage limit must not be retried")
	}
	// The code must stand alone: another number containing 1308 is not the limit.
	if !IsRetryableAssistantError(errorAssistant(`500 {"error":{"code":13081,"message":"upstream server error"}}`)) {
		t.Fatal("a longer code must not match the 1308 pattern")
	}
}

// pi v1.4.0 utils/retry.ts builds JavaScript regexes without /s, so `.` does
// not match CR, U+2028 or U+2029 (Go's `.` only excludes LF).
func TestRetryableErrorPatternUsesJavaScriptDot(t *testing.T) {
	for _, text := range []string{"rate\rlimit", "rate\u2028limit", "rate\u2029limit", "rate\nlimit"} {
		message := &AssistantMessage{StopReason: StopError, ErrorMessage: &text}
		if IsRetryableAssistantError(message) {
			t.Errorf("%q must not be retryable", text)
		}
	}
	message := &AssistantMessage{StopReason: StopError, ErrorMessage: new("rate limit")}
	if !IsRetryableAssistantError(message) {
		t.Fatal("ASCII rate limit must stay retryable")
	}
}

// Reference: pi v1.5.0 (f9a26365), utils/retry.ts `isRetryableAssistantError`,
// with every expectation produced by running it. The corpus holds each needle
// the reference's retryable and non-retryable pattern lists document, the texts
// that must stay non-retryable because they are subscription, quota or billing
// exhaustion rather than a transient throttle, the status-code boundary cases
// the reference writes with a lookbehind (the port emulates it with consuming
// character classes, so `429x`, `x429`, `429123` and `1500` must stay
// non-retryable), and a deterministic token soup around the same pieces.
//
// Regenerate: node --experimental-strip-types testdata/retry-classify/generate.mjs ../pi > testdata/retry-classify/golden.json
func TestRetryClassificationMatchesReference(t *testing.T) {
	data, err := os.ReadFile("testdata/retry-classify/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		ErrorMessage string `json:"errorMessage"`
		Want         bool   `json:"want"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 400 {
		t.Fatalf("fixture has %d cases, expected the full corpus", len(cases))
	}
	for _, testCase := range cases {
		text := testCase.ErrorMessage
		message := &AssistantMessage{Provider: "openai", Model: "m", StopReason: StopError, ErrorMessage: &text}
		if got := IsRetryableAssistantError(message); got != testCase.Want {
			t.Errorf("%q = %v, want %v", text, got, testCase.Want)
		}
	}
	// A message without an error text is never retryable, whatever its stop reason.
	for _, stopReason := range []string{StopStop, StopLength, StopAborted} {
		if IsRetryableAssistantError(&AssistantMessage{StopReason: stopReason}) {
			t.Errorf("stop reason %q without an error message is retryable", stopReason)
		}
	}
}

// A transport that reports only a Node socket error code is retryable:
// "read ECONNRESET", "write EPIPE", "connect ETIMEDOUT 1.2.3.4:443"
// (utils/retry.ts, v1.6.0, #12128). ETIMEDOUT has no space, so the "timed out"
// phrasing cannot match it.
func TestRetryableProviderErrorMatchesBareSocketCodes(t *testing.T) {
	retryable := func(message string) bool {
		return IsRetryableAssistantError(&AssistantMessage{StopReason: StopError, ErrorMessage: &message})
	}
	for _, message := range []string{
		"read ECONNRESET",
		"write EPIPE",
		"connect ETIMEDOUT 140.82.113.3:443",
		"connect ECONNREFUSED 127.0.0.1:443",
		"read ECONNABORTED",
	} {
		if !retryable(message) {
			t.Errorf("%q is not retryable", message)
		}
	}
	// The code must stand alone: a word that merely contains it is not a code.
	for _, message := range []string{"ECONNRESETTING the pool", "not_ECONNRESET"} {
		if retryable(message) {
			t.Errorf("%q must not be retryable", message)
		}
	}
}

// A gateway mid-stream drop relayed as an Anthropic-style `api_error` event is
// retryable: {"type":"error","error":{"type":"api_error","message":"Connection
// closed."}} (retry.ts, v1.6.0, #12064).
func TestRetryableProviderErrorMatchesConnectionClosed(t *testing.T) {
	message := "Connection closed."
	if !IsRetryableAssistantError(&AssistantMessage{StopReason: StopError, ErrorMessage: &message}) {
		t.Fatalf("%q is not retryable", message)
	}
}

// pi v1.6.1 utils/retry.ts added these retryable phrasings (#12240, #12227,
// #10487) and Cloudflare's 525.
func TestRetryablePhrasingsFromV161(t *testing.T) {
	for _, text := range []string{
		"waited 73.4s in queue, reaching this model's admission ceiling of 60s",
		"rate increased too quickly",
		"The provider is temporarily unavailable. Retry shortly.",
		`{"type":"error","error":{"type":"api_error","message":"x"}}`,
		"Provider finish_reason: error",
		"Provider returned an empty response",
		"The provider ended the response before it was complete.",
		"Unable to process request. Repeat the request later.",
		"HTTP 525",
	} {
		message := text
		if !IsRetryableAssistantError(&AssistantMessage{StopReason: StopError, ErrorMessage: &message}) {
			t.Errorf("%q was not retryable", text)
		}
	}
}

// pi v1.7.0 provider-retry.ts onErrorResponse: each attempt that failed with an
// HTTP status is reported before the retry decision.
func TestRetryProviderRequestReportsErrorResponses(t *testing.T) {
	var statuses []int
	attempts := 0
	maxRetries := 1
	_, err := RetryProviderRequest(context.Background(), func() (*http.Response, error) {
		attempts++
		return nil, &ProviderError{Status: 503, Message: "overloaded"}
	}, &ProviderRetryOptions{MaxRetries: &maxRetries, OnErrorResponse: func(response ProviderResponse) {
		statuses = append(statuses, response.Status)
	}})
	if err == nil || attempts != 2 || !slices.Equal(statuses, []int{503, 503}) {
		t.Fatalf("attempts = %d, statuses = %v, err = %v", attempts, statuses, err)
	}
}

// D742: utils/retry.ts:4 builds its patterns with `new RegExp(..., "i")`, and
// JavaScript's `i` flag without /u folds ASCII only. Go's `(?i)` maps U+017F
// (LONG S) onto `s`, so `inſufficient_quota` matched the non-retryable limit
// pattern here and a billing error became retryable where the reference refuses.
func TestProviderErrorPatternsFoldASCIIOnly(t *testing.T) {
	for _, message := range []string{
		"in\u017fufficient_quota",
		"subscription_\u017fharing_usage_limit_exceeded",
	} {
		if nonRetryableProviderLimitErrorPattern.MatchString(message) {
			t.Fatalf("%q must not match the non-retryable limit pattern", message)
		}
	}
	// ASCII case still folds both ways.
	for _, message := range []string{"INSUFFICIENT_QUOTA", "Quota Exceeded", "BILLING", "quota exceeded with \u017ftrange casing"} {
		if !nonRetryableProviderLimitErrorPattern.MatchString(message) {
			t.Fatalf("%q should still match", message)
		}
	}
	if !retryableProviderErrorPattern.MatchString("OVERLOADED") {
		t.Fatal("OVERLOADED should still be retryable")
	}
}

// D743 continues: utils/retry.ts:4 builds its patterns with
// `new RegExp(..., "i")`, and the Zhipu 1308 and Anthropic api_error sources use
// `\s`. JavaScript's `\s` includes the Unicode spaces; Go's is ASCII only, so a
// relayed body with a NO-BREAK SPACE around the colon matched neither pattern.
func TestProviderErrorPatternsUseJavaScriptWhitespace(t *testing.T) {
	if !nonRetryableProviderLimitErrorPattern.MatchString("{\"code\"\u00a0:\u00a01308}") {
		t.Fatal("a NO-BREAK SPACE around the Zhipu 1308 code should still match")
	}
	if !retryableProviderErrorPattern.MatchString("\"type\"\u00a0:\u00a0\"api_error\"") {
		t.Fatal("a NO-BREAK SPACE around api_error should still be retryable")
	}
	// An ASCII-only class member must not have been widened: `[^0-9]` stays.
	if !nonRetryableProviderLimitErrorPattern.MatchString(`{"code":1308}`) {
		t.Fatal("the plain form should still match")
	}
}

// pi v1.10.0 23b38e60d utils/retry.ts #12124: the Codex 60-minute WebSocket
// lifetime limit is recoverable on a fresh connection, as the error code or
// human text, while a generic connection limit is not retryable.
func TestRetryableWebSocketConnectionLimit(t *testing.T) {
	for _, message := range []string{
		"Codex error: Responses websocket connection limit reached (60 minutes). Create a new websocket connection to continue.",
		"Codex error: websocket_connection_limit_reached",
	} {
		if !IsRetryableAssistantError(errorAssistant(message)) {
			t.Errorf("%q must be retryable", message)
		}
	}
	if IsRetryableAssistantError(errorAssistant("connection limit reached")) {
		t.Error("a generic connection limit must not be retryable")
	}
}
