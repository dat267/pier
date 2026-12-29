package ai

import (
	ctxpkg "context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Tests for api/openai-codex-responses.ts (the SSE transport path).

func codexModel(baseURL string) *Model {
	return &Model{
		ID: "gpt-5.5", Name: "GPT-5.5", API: APIOpenAICodexResponses, Provider: "openai-codex",
		BaseURL: baseURL, Reasoning: true, Input: []string{"text", "image"},
		ContextWindow: 400000, MaxTokens: 128000,
		Cost: ModelCost{ModelCostRates: ModelCostRates{Input: 1.25, Output: 10, CacheRead: 0.125}},
	}
}

func codexToken(t *testing.T, accountID string) string {
	t.Helper()
	payload := map[string]any{
		OpenAICodexJWTPath: map[string]any{"chatgpt_account_id": accountID},
	}
	encoded, _ := json.Marshal(payload)
	return "header." + base64.RawURLEncoding.EncodeToString(encoded) + ".signature"
}

func TestExtractCodexAccountIDForRequests(t *testing.T) {
	token := codexToken(t, "acct-1")
	accountID, err := ExtractCodexAccountID(token)
	if err != nil || accountID != "acct-1" {
		t.Fatalf("account = %q err = %v", accountID, err)
	}
	if _, err := ExtractCodexAccountID("not-a-jwt"); err == nil ||
		err.Error() != "Failed to extract accountId from token" {
		t.Fatalf("err = %v", err)
	}
}

func TestCodexURLs(t *testing.T) {
	cases := map[string]string{
		"":                                      "https://chatgpt.com/backend-api/codex/responses",
		"\uFEFF":                                "https://chatgpt.com/backend-api/codex/responses",
		"https://chatgpt.com/backend-api":       "https://chatgpt.com/backend-api/codex/responses",
		"https://chatgpt.com/backend-api/":      "https://chatgpt.com/backend-api/codex/responses",
		"https://chatgpt.com/backend-api/codex": "https://chatgpt.com/backend-api/codex/responses",
		"https://chatgpt.com/backend-api/codex/responses": "https://chatgpt.com/backend-api/codex/responses",
		"https://proxy.example.com":                       "https://proxy.example.com/codex/responses",
	}
	for input, want := range cases {
		if got := ResolveCodexURL(input); got != want {
			t.Errorf("ResolveCodexURL(%q) = %q, want %q", input, got, want)
		}
	}
	if got := ResolveCodexWebSocketURL("https://chatgpt.com/backend-api"); got != "wss://chatgpt.com/backend-api/codex/responses" {
		t.Fatalf("websocket url = %s", got)
	}
	if got := ResolveCodexWebSocketURL("http://localhost:8080"); got != "ws://localhost:8080/codex/responses" {
		t.Fatalf("websocket url = %s", got)
	}
}

func TestCodexHeaders(t *testing.T) {
	headers := BuildCodexSSEHeaders(map[string]string{"x-model": "1"}, ProviderHeaders{"x-extra": new("2")}, "acct-1", "token-1", "session-1")
	expectations := map[string]string{
		"Authorization":       "Bearer token-1",
		"chatgpt-account-id":  "acct-1",
		"originator":          "pi",
		"OpenAI-Beta":         "responses=experimental",
		"accept":              "text/event-stream",
		"content-type":        "application/json",
		"session-id":          "session-1",
		"x-client-request-id": "session-1",
		"x-model":             "1",
		"x-extra":             "2",
	}
	for name, want := range expectations {
		if got := headers.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if headers.Get("User-Agent") == "" {
		t.Fatal("user agent missing")
	}
	// A model or caller header overrides the originator and User-Agent defaults,
	// while the auth header set after them still wins (upstream #10429).
	headers = BuildCodexSSEHeaders(
		map[string]string{"originator": "my-app", "User-Agent": "my-agent/1.0"},
		ProviderHeaders{"chatgpt-account-id": new("caller")}, "acct-2", "token-2", "")
	if got := headers.Get("originator"); got != "my-app" {
		t.Errorf("originator = %q, want my-app", got)
	}
	if got := headers.Get("User-Agent"); got != "my-agent/1.0" {
		t.Errorf("User-Agent = %q, want my-agent/1.0", got)
	}
	if got := headers.Get("chatgpt-account-id"); got != "acct-2" {
		t.Errorf("chatgpt-account-id = %q, want acct-2", got)
	}

	// A nil override deletes a caller-visible header, but the SSE headers set
	// after the overrides (accept/content-type, auth) still win.
	headers = BuildCodexSSEHeaders(map[string]string{"x-extra": "1"}, ProviderHeaders{"x-extra": nil}, "acct", "token", "")
	if headers.Get("x-extra") != "" {
		t.Fatalf("x-extra = %q", headers.Get("x-extra"))
	}
	if headers.Get("accept") != "text/event-stream" || headers.Get("content-type") != "application/json" {
		t.Fatalf("headers = %v", headers)
	}
	if headers.Get("session-id") != "" {
		t.Fatal("no session id must add no session headers")
	}
}

func TestCodexRetryClassification(t *testing.T) {
	// Terminal usage limits never retry.
	for _, text := range []string{
		`{"error":{"code":"GoUsageLimitError"}}`, "Monthly usage limit reached", "insufficient_quota", "out of budget",
	} {
		if IsCodexRetryableError(http.StatusTooManyRequests, text) {
			t.Errorf("%q must not be retryable", text)
		}
	}
	// Transient statuses retry.
	for _, status := range []int{429, 500, 502, 503, 504} {
		if !IsCodexRetryableError(status, "") {
			t.Errorf("status %d must be retryable", status)
		}
	}
	if IsCodexRetryableError(400, "bad request") {
		t.Fatal("400 must not be retryable")
	}
	if !IsCodexRetryableError(400, "connection refused") {
		t.Fatal("transport text must be retryable")
	}

	// JavaScript's /i folds ASCII only, so a long s (U+017F) is not an "s" for
	// either pattern. Go's (?i) folds it onto "s", which made "in\u017Fufficient_quota"
	// terminal and SUPPRESSED the retry, and "\u017Fervice unavailable" retryable
	// where the reference falls through to its default (D823).
	if IsCodexRetryableError(http.StatusTooManyRequests, "in\u017Fufficient_quota") != true {
		t.Error("a long s must not be read as a terminal quota error")
	}
	if IsCodexRetryableError(400, "\u017Fervice unavailable") != false {
		t.Error("a long s must not be read as a transient failure")
	}
	// Every other spelling still classifies the same way.
	for _, text := range []string{"INSuFFICIENT_QUOTA", "Insufficient_Quota", "SERVICE UNAVAILABLE", "Service-Unavailable"} {
		terminal := IsCodexTerminalRateLimitError(text)
		if terminal != strings.Contains(strings.ToLower(text), "insufficient_quota") {
			t.Errorf("%q terminal = %v", text, terminal)
		}
	}

	// Retry-after headers, including the millisecond variant and dates.
	headers := http.Header{}
	headers.Set("retry-after-ms", "1500")
	if delay, ok := GetCodexRetryAfterDelayMS(headers); !ok || delay != 1500*time.Millisecond {
		t.Fatalf("delay = %v ok = %v", delay, ok)
	}
	// The reference reads headers.get(...) !== null, so an empty retry-after-ms is
	// PRESENT and Number("") is 0: a real delay of zero that overrides the
	// backoff. A Go header map cannot tell present-and-empty from absent, so the
	// port must test for presence explicitly.
	headers = http.Header{}
	headers.Set("retry-after-ms", "")
	if delay, ok := GetCodexRetryAfterDelayMS(headers); !ok || delay != 0 {
		t.Fatalf("empty retry-after-ms: delay = %v ok = %v, want 0 and true", delay, ok)
	}
	// retry-after uses `if (!retryAfter) return undefined`, unlike retry-after-ms's
	// `!== null` check, so an empty retry-after is absent, not a zero delay.
	headers = http.Header{}
	headers.Set("retry-after", "")
	if _, ok := GetCodexRetryAfterDelayMS(headers); ok {
		t.Fatal("empty retry-after produced a delay, want absent")
	}
	headers = http.Header{}
	headers.Set("retry-after", "2")
	if delay, ok := GetCodexRetryAfterDelayMS(headers); !ok || delay != 2*time.Second {
		t.Fatalf("delay = %v", delay)
	}
	headers = http.Header{}
	headers.Set("retry-after", time.Now().Add(5*time.Second).UTC().Format(http.TimeFormat))
	if delay, ok := GetCodexRetryAfterDelayMS(headers); !ok || delay < 3*time.Second || delay > 6*time.Second {
		t.Fatalf("delay = %v", delay)
	}
	if _, ok := GetCodexRetryAfterDelayMS(http.Header{}); ok {
		t.Fatal("no header means no delay")
	}
	// Number() semantics: non-finite values and Go-only separators are absent,
	// so the next header (or the backoff) applies.
	for _, invalid := range []string{"Infinity", "-Infinity", "NaN", "1_0"} {
		headers = http.Header{}
		headers.Set("retry-after-ms", invalid)
		headers.Set("retry-after", "2")
		if delay, ok := GetCodexRetryAfterDelayMS(headers); !ok || delay != 2*time.Second {
			t.Fatalf("retry-after-ms %q: delay = %v ok = %v; want the retry-after fallback", invalid, delay, ok)
		}
		headers = http.Header{}
		headers.Set("retry-after", invalid)
		if _, ok := GetCodexRetryAfterDelayMS(headers); ok {
			t.Fatalf("retry-after %q: got a delay, want none", invalid)
		}
	}
	// A huge finite delay must exceed the cap rather than overflow negative.
	headers = http.Header{}
	headers.Set("retry-after", "1e300")
	delay, ok := GetCodexRetryAfterDelayMS(headers)
	if !ok {
		t.Fatal("huge delay should still be a server-provided delay")
	}
	if _, err := ValidateCodexRetryDelay(delay, nil); err == nil {
		t.Fatalf("huge delay %v bypassed the retry-delay cap", delay)
	}

	// The delay is bounded by maxRetryDelayMs.
	maxDelay := 1000
	if _, err := ValidateCodexRetryDelay(2*time.Second, &OpenAICodexResponsesOptions{
		MaxRetryDelayMs: &maxDelay,
	}); err == nil || !strings.Contains(err.Error(), "Server requested 2s retry delay (max: 1s)") {
		t.Fatalf("err = %v", err)
	}
	if _, err := ValidateCodexRetryDelay(2*time.Second, nil); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestParseCodexErrorResponse(t *testing.T) {
	// A usage-limit error becomes the friendly message.
	raw := `{"error":{"code":"usage_limit_reached","type":"usage","message":"limit hit","plan_type":"PLUS","resets_at":` +
		jsonNumber(time.Now().Unix()+600) + `}}`
	info := ParseCodexErrorResponse(http.StatusTooManyRequests, "Too Many Requests", raw)
	if info.FriendlyMessage == "" || !strings.Contains(info.FriendlyMessage, "usage limit (plus plan)") ||
		!strings.Contains(info.FriendlyMessage, "Try again in ~") {
		t.Fatalf("info = %+v", info)
	}
	// The error message wins for the plain message.
	if info.Message != "limit hit" {
		t.Fatalf("message = %q", info.Message)
	}
	// A non-usage error keeps the raw body.
	info = ParseCodexErrorResponse(http.StatusBadRequest, "Bad Request", `{"error":{"code":"invalid","message":"nope"}}`)
	if info.Message != "nope" || info.FriendlyMessage != "" {
		t.Fatalf("info = %+v", info)
	}
	// An unparsable body falls back to the text.
	info = ParseCodexErrorResponse(http.StatusBadGateway, "Bad Gateway", "upstream exploded")
	if !strings.Contains(info.Message, "upstream exploded") {
		t.Fatalf("info = %+v", info)
	}
}

// pi v1.4.0 openai-codex-responses.ts computes reset minutes with JavaScript
// Number arithmetic; a large finite reset timestamp must not wrap to zero.
func TestParseCodexErrorResponseLargeResetTimestampDoesNotWrap(t *testing.T) {
	info := ParseCodexErrorResponse(http.StatusTooManyRequests, "Too Many Requests", `{"error":{"code":"usage_limit_reached","resets_at":9223372036854775807}}`)
	if !strings.Contains(info.FriendlyMessage, "Try again in ~") || strings.Contains(info.FriendlyMessage, "Try again in ~0 min.") {
		t.Fatalf("friendly message = %q, want positive future reset delay", info.FriendlyMessage)
	}
}

// The reference's resets_at is `number`, and its `err.resets_at ? ... : undefined`
// branch runs for any non-zero JSON number. A fractional value is such a number,
// so it must still produce the friendly usage-limit message; decoding it as an
// int64 failed the whole body unmarshal, which dropped the friendly message and
// showed the raw JSON to the user instead.
func TestParseCodexErrorResponseFractionalResetTimestamp(t *testing.T) {
	resets := float64(time.Now().Unix()) + 600.5
	raw := `{"error":{"code":"usage_limit_reached","resets_at":` + strconv.FormatFloat(resets, 'f', -1, 64) + `}}`
	info := ParseCodexErrorResponse(http.StatusTooManyRequests, "Too Many Requests", raw)
	if !strings.Contains(info.FriendlyMessage, "Try again in ~") {
		t.Fatalf("friendly message = %q, want a reset estimate", info.FriendlyMessage)
	}
	if strings.HasPrefix(info.Message, "{") {
		t.Fatalf("message = %q, want the friendly text rather than the raw body", info.Message)
	}
}

func jsonNumber(value int64) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func TestCodexServiceTierPricing(t *testing.T) {
	if got := ResolveCodexServiceTier(new("default"), "flex"); got != "flex" {
		t.Fatalf("tier = %s", got)
	}
	if got := ResolveCodexServiceTier(new("default"), "auto"); got != "default" {
		t.Fatalf("tier = %s", got)
	}
	if got := ResolveCodexServiceTier(new("priority"), "flex"); got != "priority" {
		t.Fatalf("tier = %s", got)
	}
	if got := ResolveCodexServiceTier(nil, "flex"); got != "flex" {
		t.Fatalf("tier = %s", got)
	}
	if got := CodexServiceTierMultiplier(&Model{ID: "gpt-5.5"}, "priority"); got != 2.5 {
		t.Fatalf("multiplier = %v", got)
	}
	if got := CodexServiceTierMultiplier(&Model{ID: "other"}, "priority"); got != 2 {
		t.Fatalf("multiplier = %v", got)
	}
	if got := CodexServiceTierMultiplier(nil, "flex"); got != 0.5 {
		t.Fatalf("multiplier = %v", got)
	}
	if got := CodexServiceTierMultiplier(nil, ""); got != 1 {
		t.Fatalf("multiplier = %v", got)
	}
}

func TestBuildCodexRequestBody(t *testing.T) {
	model := codexModel("")
	context := TranscriptContext{Messages: []Message{
		&SystemMessage{Content: StringOrBlocks{Text: "be brief"}},
		&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
	}}
	body, err := BuildCodexRequestBody(model, context, &OpenAICodexResponsesOptions{
		ReasoningEffort: ThinkHigh, ReasoningSummary: "concise",
	}, "session-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if body["model"] != "gpt-5.5" || body["store"] != false || body["stream"] != true {
		t.Fatalf("body = %#v", body)
	}
	// The system message is a leading developer item, not top-level instructions:
	// from GPT-6.2 on the backend appends `instructions` after `input`, so every
	// new turn changed the prompt before the system prompt and it was never served
	// from the prompt cache (v1.6.0, #12273).
	if _, ok := body["instructions"]; ok {
		t.Fatalf("body still carries instructions: %#v", body["instructions"])
	}
	rawInput, _ := body["input"].(json.RawMessage)
	var messages []map[string]any
	if err := json.Unmarshal(rawInput, &messages); err != nil {
		t.Fatalf("input = %#v err = %v", body["input"], err)
	}
	if len(messages) != 2 || messages[0]["role"] != "developer" || messages[0]["content"] != "be brief" {
		t.Fatalf("input = %#v", messages)
	}
	if messages[1]["role"] != "user" {
		t.Fatalf("input = %#v", messages)
	}
	if text, _ := body["text"].(map[string]any); text["verbosity"] != "low" {
		t.Fatalf("text = %#v", body["text"])
	}
	include, _ := body["include"].([]any)
	if len(include) != 1 || include[0] != "reasoning.encrypted_content" {
		t.Fatalf("include = %#v", body["include"])
	}
	if body["prompt_cache_key"] != "session-1" || body["tool_choice"] != "auto" || body["parallel_tool_calls"] != true {
		t.Fatalf("body = %#v", body)
	}
	reasoning, _ := body["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" || reasoning["summary"] != "concise" {
		t.Fatalf("reasoning = %#v", reasoning)
	}

	// Without a system message the default instructions apply.
	body, err = BuildCodexRequestBody(model, TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := body["instructions"]; ok {
		t.Fatalf("body without a system message still carries instructions")
	}
	if body["prompt_cache_key"] != nil {
		t.Fatalf("body = %#v", body["prompt_cache_key"])
	}
	// The default reasoning effort comes from the model's off mapping.
	reasoning, _ = body["reasoning"].(map[string]any)
	if reasoning["effort"] != "none" {
		t.Fatalf("reasoning = %#v", reasoning)
	}
}

func TestStreamCodexResponsesSSE(t *testing.T) {
	var captured *http.Request
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		captured = request
		raw, _ := io.ReadAll(request.Body)
		_ = json.Unmarshal(raw, &body)
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		events := []string{
			`{"type":"response.created"}`,
			`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"m1","role":"assistant"}}`,
			`{"type":"response.output_text.delta","output_index":0,"delta":"Hel"}`,
			`{"type":"response.output_text.delta","output_index":0,"delta":"lo"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"m1","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Hello"}]}}`,
			`{"type":"response.done","response":{"id":"resp-1","status":"completed","end_turn":true,"output":[],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`,
		}
		for _, event := range events {
			_, _ = writer.Write([]byte("data: " + event + "\n\n"))
		}
		_, _ = writer.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	model := codexModel(server.URL)
	var providerEventTypes []string
	stream := StreamOpenAICodexResponses(model, TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
	}}, &OpenAICodexResponsesOptions{
		APIKey: codexToken(t, "acct-1"), SessionID: "session-1",
		OnProviderStreamEvent: func(data json.RawMessage, eventModel *Model) {
			var event struct {
				Type string `json:"type"`
			}
			if eventModel != model || json.Unmarshal(data, &event) != nil {
				t.Errorf("invalid provider callback data/model = %s/%p", data, eventModel)
				return
			}
			providerEventTypes = append(providerEventTypes, event.Type)
		},
		Transport:   "sse",
		ServiceTier: "flex",
	})
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.StopReason != StopStop {
		t.Fatalf("message = %+v", message)
	}
	wantProviderEventTypes := []string{
		"response.created", "response.output_item.added", "response.output_text.delta",
		"response.output_text.delta", "response.output_item.done", "response.done",
	}
	if !slices.Equal(providerEventTypes, wantProviderEventTypes) {
		t.Fatalf("provider event types = %v; want %v", providerEventTypes, wantProviderEventTypes)
	}
	if len(message.Content) != 1 {
		t.Fatalf("content = %+v", message.Content)
	}
	if text, ok := message.Content[0].(TextContent); !ok || text.Text != "Hello" {
		t.Fatalf("content = %+v", message.Content[0])
	}
	if message.EndTurn == nil || !*message.EndTurn {
		t.Fatalf("endTurn = %v", message.EndTurn)
	}
	if message.Usage.Input != 10 || message.Usage.Output != 5 || message.Usage.TotalTokens != 15 {
		t.Fatalf("usage = %+v", message.Usage)
	}
	// The flex tier halves the cost.
	if message.Usage.Cost.Input != 1.25*10/1e6*0.5 {
		t.Fatalf("cost = %+v", message.Usage.Cost)
	}
	// Headers and URL are the codex ones.
	if captured.Header.Get("chatgpt-account-id") != "acct-1" ||
		captured.Header.Get("OpenAI-Beta") != "responses=experimental" {
		t.Fatalf("headers = %v", captured.Header)
	}
	if !strings.HasSuffix(captured.URL.Path, "/codex/responses") {
		t.Fatalf("path = %s", captured.URL.Path)
	}
	if body["service_tier"] != "flex" {
		t.Fatalf("body = %#v", body["service_tier"])
	}
}

func TestStreamCodexResponsesErrors(t *testing.T) {
	model := codexModel("")

	// A missing API key fails early.
	stream := StreamOpenAICodexResponses(model, TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, nil)
	message, _ := stream.Result(ctxpkg.Background())
	if message.ErrorMessage == nil || !strings.Contains(*message.ErrorMessage, "No API key for provider: openai-codex") {
		t.Fatalf("message = %+v", message)
	}

	// Both websocket transports are rejected: upstream selects a WebSocket
	// path for either, so the port must not fall back to SSE silently.
	for _, transport := range []Transport{TransportWebsocket, TransportWebsocketCached} {
		stream = StreamOpenAICodexResponses(model, TranscriptContext{Messages: []Message{
			&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
		}}, &OpenAICodexResponsesOptions{
			APIKey:    codexToken(t, "acct"),
			Transport: transport,
		})
		message, _ = stream.Result(ctxpkg.Background())
		if message.ErrorMessage == nil || !strings.Contains(*message.ErrorMessage, "WebSocket transport is not supported") {
			t.Fatalf("%s message = %+v", transport, message)
		}
	}

	// A codex error event surfaces with the provider text alone.
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(`data: {"type":"error","code":"invalid_request","message":"bad input"}` + "\n\n"))
		_, _ = writer.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()
	stream = StreamOpenAICodexResponses(codexModel(server.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &OpenAICodexResponsesOptions{APIKey: codexToken(t, "acct")})
	message, _ = stream.Result(ctxpkg.Background())
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		!strings.Contains(*message.ErrorMessage, "Codex error: bad input") {
		t.Fatalf("message = %+v", message)
	}

	// An HTTP failure with a usage-limit body produces the friendly message.
	limitServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusTooManyRequests)
		_, _ = writer.Write([]byte(`{"error":{"code":"usage_limit_reached","plan_type":"PLUS"}}`))
	}))
	defer limitServer.Close()
	stream = StreamOpenAICodexResponses(codexModel(limitServer.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &OpenAICodexResponsesOptions{APIKey: codexToken(t, "acct")})
	message, _ = stream.Result(ctxpkg.Background())
	if message.ErrorMessage == nil || !strings.Contains(*message.ErrorMessage, "You have hit your ChatGPT usage limit (plus plan)") {
		t.Fatalf("message = %+v", message)
	}

	// A stream without a terminal event is an error.
	truncated := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(`data: {"type":"response.created"}` + "\n\n"))
	}))
	defer truncated.Close()
	stream = StreamOpenAICodexResponses(codexModel(truncated.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &OpenAICodexResponsesOptions{APIKey: codexToken(t, "acct")})
	message, _ = stream.Result(ctxpkg.Background())
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		!strings.Contains(*message.ErrorMessage, "before a terminal response event") {
		t.Fatalf("message = %+v", message)
	}
}

func TestStreamCodexResponsesRetries(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		attempts++
		if attempts == 1 {
			writer.Header().Set("retry-after-ms", "1")
			writer.WriteHeader(http.StatusServiceUnavailable)
			_, _ = writer.Write([]byte("overloaded"))
			return
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(`data: {"type":"response.done","response":{"status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}` + "\n\n"))
		_, _ = writer.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	retries := 1
	stream := StreamOpenAICodexResponses(codexModel(server.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &OpenAICodexResponsesOptions{
		APIKey: codexToken(t, "acct"), MaxRetries: &retries})
	message, _ := stream.Result(ctxpkg.Background())
	if message.StopReason != StopStop || attempts != 2 {
		t.Fatalf("message = %+v attempts = %d", message, attempts)
	}
}

func TestCodexProviderFactory(t *testing.T) {
	provider := OpenAICodexProvider()
	if provider.ID != "openai-codex" || provider.Name != "OpenAI Codex" {
		t.Fatalf("provider = %+v", provider)
	}
	if provider.BaseURL != defaultCodexBaseURL {
		t.Fatalf("baseURL = %s", provider.BaseURL)
	}
	// Codex is OAuth-only upstream.
	if provider.Auth.OAuth == nil || provider.Auth.APIKey != nil {
		t.Fatalf("auth = %+v", provider.Auth)
	}
	if len(provider.GetModels()) == 0 {
		t.Fatal("no catalog models")
	}
}

// Upstream api/openai-codex-responses.ts buildRequestBody (v1.5.0) sends the
// body in its object-literal member order, defaults strict mode on, and
// converts tools with strict: null, so a tool without constrained sampling
// sends "strict":null. Expected bytes come from upstream streamSimple's
// onPayload with the same model and context.
func TestCodexRequestBodyOrderAndNullStrict(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()
	model := codexModel(server.URL)
	model.Compat = &ModelCompat{OpenAIResponses: &OpenAIResponsesCompat{
		SupportsAdditionalTools: new(true), SupportsMidConvoSystemMessages: new(true),
	}}
	tool := Tool{Name: "lookup", Description: "Look up", Parameters: json.RawMessage(`{"type":"object","properties":{"z":{"type":"string"}},"required":["z"]}`)}
	messages := []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
		&SystemMessage{ToolsAdded: []Tool{tool}, Timestamp: 2},
	}
	zero, temperature := 0, 0.0
	var payload string
	options := &SimpleStreamOptions{}
	options.APIKey = codexToken(t, "acc")
	options.SessionID = "s1"
	options.Temperature = &temperature
	options.MaxRetries = &zero
	options.Env = ProviderEnv{}
	options.OnPayload = func(p json.RawMessage, _ *Model) json.RawMessage { payload = string(p); return nil }
	_, _ = StreamOpenAICodexResponsesSimple(model, TranscriptContext{Messages: messages}, options).Result(ctxpkg.Background())
	// The system prompt is a leading developer item, not top-level instructions
	// (v1.6.0, #12273).
	want := `{"model":"gpt-5.5","store":false,"stream":true,"input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]},{"type":"additional_tools","role":"developer","tools":[{"type":"function","name":"lookup","description":"Look up","parameters":{"type":"object","properties":{"z":{"type":"string"}},"required":["z"]},"strict":null}]}],"text":{"verbosity":"low"},"include":["reasoning.encrypted_content"],"prompt_cache_key":"s1","tool_choice":"auto","parallel_tool_calls":true,"temperature":0,"reasoning":{"effort":"none","summary":"auto"}}`
	if payload != want {
		t.Fatalf("payload =\n%s\nwant\n%s", payload, want)
	}
}

// Upstream's Codex buildRequestBody maps an explicit "none" level through
// thinkingLevelMap.off and falls back to "none" when the model has no off
// mapping (packages/ai/src/api/openai-codex-responses.ts:
// `options.reasoningEffort === "none" ? (model.thinkingLevelMap?.off ===
// undefined ? "none" : model.thinkingLevelMap.off) : ...`). The port kept the
// port-level name, so a model whose map has no off key sent
// `"effort":"off"`, an enum value the Codex backend rejects.
func TestCodexExplicitOffSendsNone(t *testing.T) {
	for _, tc := range []struct {
		name     string
		effort   ThinkingLevel
		mapping  ThinkingLevelMap
		want     string
		wantNone bool
	}{
		{
			name:    "port off without off mapping",
			effort:  ThinkOff,
			mapping: ThinkingLevelMap{ThinkMinimal: new("low"), ThinkXHigh: new("xhigh"), ThinkMax: new("max")},
			want:    "none",
		},
		{
			name:    "codex none uses off mapping",
			effort:  "none",
			mapping: ThinkingLevelMap{ThinkOff: new("turbo")},
			want:    "turbo",
		},
		{
			name:     "codex none with null off mapping omits reasoning",
			effort:   "none",
			mapping:  ThinkingLevelMap{ThinkOff: nil},
			wantNone: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &Model{
				ID: "gpt-5.6-sol", API: APIOpenAICodexResponses, Provider: "openai-codex", Reasoning: true,
				ThinkingLevelMap: tc.mapping,
			}
			body, err := BuildCodexRequestBody(model, TranscriptContext{Messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
			}}, &OpenAICodexResponsesOptions{ReasoningEffort: tc.effort}, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			reasoning, ok := body["reasoning"].(map[string]any)
			if tc.wantNone {
				if ok {
					t.Fatalf("reasoning = %#v, want omitted", reasoning)
				}
				return
			}
			if reasoning["effort"] != tc.want || reasoning["summary"] != "auto" {
				t.Fatalf("reasoning = %#v, want effort %q and summary auto", reasoning, tc.want)
			}
		})
	}
}

// Reference: pi v1.11.0 968e93846 packages/ai/src/api/openai-codex-responses.ts
// streamSimple sends off as effort "none" for reasoning models and
// buildRequestBody adds the default summary; packages/ai/test/
// openai-codex-stream.test.ts:1153 asserts both the body and providerThinkingLevel.
func TestCodexSimpleOffReasoningSendsNoneWithSummary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusBadRequest)
		_, _ = writer.Write([]byte("{}"))
	}))
	defer server.Close()
	model := codexModel(server.URL)
	model.Compat = &ModelCompat{OpenAIResponses: &OpenAIResponsesCompat{SupportsMidConvoEffort: new(true)}}
	model.ThinkingLevelMap = ThinkingLevelMap{ThinkOff: new("none")}
	var payload string
	options := &SimpleStreamOptions{}
	options.APIKey = codexToken(t, "acc")
	options.Env = ProviderEnv{}
	options.OnPayload = func(p json.RawMessage, _ *Model) json.RawMessage { payload = string(p); return nil }
	message, _ := StreamOpenAICodexResponsesSimple(model, TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, options).Result(ctxpkg.Background())
	if want := `"reasoning":{"effort":"none","summary":"auto"}`; !strings.Contains(payload, want) {
		t.Fatalf("payload = %s, want %s", payload, want)
	}
	if message.ProviderThinkingLevel == nil || *message.ProviderThinkingLevel != "none" {
		t.Fatalf("providerThinkingLevel = %v, want \"none\"", message.ProviderThinkingLevel)
	}
}

// Upstream's Codex event mapper throws a CodexApiError carrying the provider
// text alone: `Codex error: ${message || code || JSON}` for an `error` event and
// `message || "Codex response failed"` for `response.failed`
// (packages/ai/src/api/openai-codex-responses.ts mapCodexEvents). That error has
// no status or body, so formatProviderError returns the message unchanged. The
// port rewrote both events into a `response.failed` whose shared processor
// prefixes `<code>: `, so users saw "invalid_request: Codex error: bad input".
func TestCodexStreamErrorsKeepUpstreamText(t *testing.T) {
	tests := []struct {
		name  string
		event string
		want  string
	}{
		{
			name:  "error event",
			event: `{"type":"error","code":"invalid_request","message":"bad input"}`,
			want:  "Codex error: bad input",
		},
		{
			name:  "failed response",
			event: `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"boom"}}}`,
			want:  "boom",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "text/event-stream")
				writer.WriteHeader(http.StatusOK)
				_, _ = writer.Write([]byte("data: " + tt.event + "\n\n"))
				_, _ = writer.Write([]byte("data: [DONE]\n\n"))
			}))
			defer server.Close()
			stream := StreamOpenAICodexResponses(codexModel(server.URL), TranscriptContext{Messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
			}}, &OpenAICodexResponsesOptions{APIKey: codexToken(t, "acct")})
			message, _ := stream.Result(ctxpkg.Background())
			if message.StopReason != StopError || message.ErrorMessage == nil {
				t.Fatalf("message = %+v", message)
			}
			if *message.ErrorMessage != tt.want {
				t.Fatalf("errorMessage = %q, want %q", *message.ErrorMessage, tt.want)
			}
		})
	}
}

// A zero max retry delay disables the cap rather than forbidding every delay
// (stream.ts validates `maxDelay > 0 && delay > maxDelay`).
func TestCodexRetryDelayZeroMaxDisablesTheCap(t *testing.T) {
	zero := 0
	if _, err := ValidateCodexRetryDelay(time.Second, &OpenAICodexResponsesOptions{MaxRetryDelayMs: &zero}); err != nil {
		t.Fatalf("zero max delay rejected a delay: %v", err)
	}
	limit := 1000
	if _, err := ValidateCodexRetryDelay(2*time.Second, &OpenAICodexResponsesOptions{MaxRetryDelayMs: &limit}); err == nil {
		t.Fatal("a delay above the cap was accepted")
	}
	if got, err := ValidateCodexRetryDelay(time.Second, &OpenAICodexResponsesOptions{MaxRetryDelayMs: &limit}); err != nil || got != time.Second {
		t.Fatalf("delay at the cap = %v, %v; want accepted", got, err)
	}
}

// With mid-conversation effort support, a thinking level travels in
// configuration_update items and the request keeps a fixed effort, so a level
// change no longer rewrites reasoning.effort and the prompt cache survives
// (openai-codex-responses.ts getConfigurationUpdateEffort, v1.6.0, fcc33744b).
func TestCodexSendsMidConvoEffortAsConfigurationUpdates(t *testing.T) {
	model := codexModel("")
	on := true
	model.Compat = &ModelCompat{OpenAIResponses: &OpenAIResponsesCompat{SupportsMidConvoEffort: &on}}
	context := TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
		&AssistantMessage{API: APIOpenAICodexResponses, Provider: model.Provider, Model: model.ID,
			Content: ContentList{TextContent{Text: "hello"}}, StopReason: StopStop, Timestamp: 2,
			ProviderThinkingLevel: new(string("/high"))},
		&UserMessage{Content: StringOrBlocks{Text: "again"}, Timestamp: 3},
	}}
	// The earlier reply's level pins the request effort and the requested level
	// travels in an item (v1.10.0, #12361: on the Codex backend a fixed medium
	// plus a high update reasons less than request-level high).
	body, err := BuildCodexRequestBody(model, context, &OpenAICodexResponsesOptions{ReasoningEffort: ThinkLow}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	reasoning, _ := body["reasoning"].(map[string]any)
	if reasoning["effort"] != "/high" {
		t.Fatalf("reasoning = %#v, want the pinned earlier level", reasoning)
	}
	rawInput, _ := body["input"].(json.RawMessage)
	if !strings.Contains(string(rawInput), `"configuration_update"`) {
		t.Fatalf("input has no configuration_update item: %s", rawInput)
	}

	// Without the compat flag the level goes back into reasoning.effort.
	plain := codexModel("")
	body, err = BuildCodexRequestBody(plain, context, &OpenAICodexResponsesOptions{ReasoningEffort: ThinkHigh}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	reasoning, _ = body["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" {
		t.Fatalf("reasoning = %#v, want the requested level", reasoning)
	}
}

// The Responses API rejects max_output_tokens below 16, so a smaller request is
// clamped (openai-codex-responses.ts, v1.6.0, #6265).
func TestCodexClampsMaxOutputTokens(t *testing.T) {
	model := codexModel("")
	context := TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}
	body, err := BuildCodexRequestBody(model, context, &OpenAICodexResponsesOptions{
		MaxTokens: new(4),
	}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if body["max_output_tokens"] != 16 {
		t.Fatalf("max_output_tokens = %#v, want the 16 floor", body["max_output_tokens"])
	}
	// The reference tests `options?.maxTokens && ...`, so an explicit zero is
	// falsy and omits the field instead of becoming the 16 floor.
	body, err = BuildCodexRequestBody(model, context, &OpenAICodexResponsesOptions{
		MaxTokens: new(0),
	}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if value, present := body["max_output_tokens"]; present {
		t.Fatalf("zero maxTokens produced max_output_tokens = %#v, want omitted", value)
	}
}

// Reference: pi v1.6.0 api/openai-codex-responses.ts getRetryAfterDelayMs parses
// both headers with `Number(value)`, which accepts a hex, binary or octal prefix
// (`Number("0x10") === 16`). codexRetryHeaderNumber used strconv.ParseFloat,
// which rejects every radix prefix, so a `retry-after: 0x10` header was treated
// as absent and the retry fell back to the caller's delay instead of the
// server's 16 seconds.
func TestCodexRetryAfterAcceptsJavaScriptNumberForms(t *testing.T) {
	for _, tc := range []struct {
		header, value string
		wantMS        int64
	}{
		{"retry-after", "0x10", 16000},
		{"retry-after", "0X1f", 31000},
		{"retry-after", "0b101", 5000},
		{"retry-after", "0o17", 15000},
		{"retry-after", "1e3", 1000000},
		{"retry-after", " 2 ", 2000},
		{"retry-after-ms", "0x10", 16},
		// Number("") is 0 but an absent header is not 0; the empty case is below.
		{"retry-after", "1_0", -1}, // Number rejects numeric separators
	} {
		headers := http.Header{}
		headers.Set(tc.header, tc.value)
		delay, ok := GetCodexRetryAfterDelayMS(headers)
		if tc.wantMS < 0 {
			if ok {
				t.Fatalf("%s: %q accepted, want absent", tc.header, tc.value)
			}
			continue
		}
		if !ok {
			t.Fatalf("%s: %q not parsed", tc.header, tc.value)
		}
		if got := delay.Milliseconds(); got != tc.wantMS {
			t.Fatalf("%s: %q = %d ms, want %d", tc.header, tc.value, got, tc.wantMS)
		}
	}
	// Control: a non-numeric value is still absent.
	headers := http.Header{}
	headers.Set("retry-after", "soon")
	if _, ok := GetCodexRetryAfterDelayMS(headers); ok {
		t.Fatal("a non-numeric retry-after was accepted")
	}
	// The date form goes through Date.parse upstream, which reads a zone name
	// http.ParseTime does not know (D632).
	future := time.Now().Add(30 * time.Minute).UTC()
	headers = http.Header{}
	headers.Set("retry-after", future.Format("Mon, 02 Jan 2006 15:04:05 UTC"))
	delay, ok := GetCodexRetryAfterDelayMS(headers)
	if !ok {
		t.Fatal("an RFC 1123 date with a named zone was not parsed")
	}
	if delay < 29*time.Minute || delay > 31*time.Minute {
		t.Fatalf("delay = %v, want about 30 minutes", delay)
	}
}

// openai-codex-responses.ts:1632 tests the error code with
// /usage_limit_reached|usage_not_included|rate_limit_exceeded/i, which folds
// ASCII only, so a long s (U+017F) is not an "s" there. pier used Go's (?i),
// which folds it, so a code the reference does not recognize produced the
// friendly usage-limit message instead of the raw one (D825).
func TestCodexUsageLimitCodeFoldsASCIIOnly(t *testing.T) {
	// Only a long s where the reference would need an ASCII "s" diverges; the
	// trailing-s spellings do not match either engine.
	for _, code := range []string{"u\u017Fage_limit_reached", "u\u017Fage_not_included", "u\u017Fage_limit_reac\u017Fed"} {
		raw := `{"error":{"code":"` + code + `","message":"raw text"}}`
		info := ParseCodexErrorResponse(http.StatusBadRequest, "Bad Request", raw)
		if info.FriendlyMessage != "" {
			t.Errorf("%q produced the friendly message %q", code, info.FriendlyMessage)
		}
		if info.Message != "raw text" {
			t.Errorf("%q message = %q, want the raw text", code, info.Message)
		}
	}
	// The ASCII spellings keep the friendly message, so only the extra fold is gone.
	for _, code := range []string{"usage_limit_reached", "USAGE_LIMIT_REACHED", "rate_limit_exceeded", "usage_not_included"} {
		raw := `{"error":{"code":"` + code + `","message":"raw text"}}`
		if info := ParseCodexErrorResponse(http.StatusBadRequest, "Bad Request", raw); info.FriendlyMessage == "" {
			t.Errorf("%q lost the friendly message", code)
		}
	}
}

// Reference: pi v1.10.0 (23b38e60d) api/openai-codex-responses.ts builds the
// transcript with `effortBaseline: "initial"`: the first effort that would
// become a configuration_update item is pinned as the request's
// reasoning.effort instead, consecutive equal efforts collapse, and
// buildRequestBody sends `requestEffortBaseline ?? resolveReasoningEffort(...)`.
// The comment there records why: on the Codex backend, medium plus a high update
// can reason less than request-level high (#12361). The port had no baseline
// mode, so it emitted an item for the earliest reply and pinned the top-level
// effort to "medium".
func TestCodexPinsTheRequestEffortToTheInitialBaseline(t *testing.T) {
	model := codexModel("")
	model.Compat = &ModelCompat{OpenAIResponses: &OpenAIResponsesCompat{SupportsMidConvoEffort: new(true)}}
	high := "high"
	reply := func(level *string, text string, timestamp int64) *AssistantMessage {
		return &AssistantMessage{
			Content: ContentList{TextContent{Text: text}}, API: APIOpenAICodexResponses,
			Provider: "openai-codex", Model: "gpt-5.5", ProviderThinkingLevel: level,
			StopReason: StopStop, Timestamp: timestamp,
		}
	}
	inputItems := func(body map[string]any) []map[string]any {
		raw, _ := body["input"].(json.RawMessage)
		var items []map[string]any
		if err := json.Unmarshal(raw, &items); err != nil {
			t.Fatalf("input = %#v err = %v", body["input"], err)
		}
		return items
	}
	efforts := func(items []map[string]any) []string {
		var out []string
		for _, item := range items {
			if item["type"] != "configuration_update" {
				continue
			}
			reasoning, _ := item["reasoning"].(map[string]any)
			out = append(out, reasoning["effort"].(string))
		}
		return out
	}

	// One earlier reply at "high", then a "low" request: the earlier level pins
	// the request effort instead of becoming an item, so only the request's own
	// level is left as an item.
	context := TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
		reply(&high, "first", 2),
		&UserMessage{Content: StringOrBlocks{Text: "more"}, Timestamp: 3},
	}}
	body, err := BuildCodexRequestBody(model, context, &OpenAICodexResponsesOptions{ReasoningEffort: ThinkLow}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	reasoning, _ := body["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" {
		t.Fatalf("reasoning = %#v, want the initial baseline high", reasoning)
	}
	if got := efforts(inputItems(body)); len(got) != 1 || got[0] != "low" {
		t.Fatalf("configuration updates = %v, want [low]", got)
	}

	// Consecutive equal levels collapse, so a transcript that never changed
	// level sends no item at all.
	context = TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
		reply(&high, "first", 2),
		&UserMessage{Content: StringOrBlocks{Text: "more"}, Timestamp: 3},
		reply(&high, "second", 4),
		&UserMessage{Content: StringOrBlocks{Text: "again"}, Timestamp: 5},
	}}
	body, err = BuildCodexRequestBody(model, context, &OpenAICodexResponsesOptions{ReasoningEffort: ThinkHigh}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	reasoning, _ = body["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" {
		t.Fatalf("reasoning = %#v, want high", reasoning)
	}
	if got := efforts(inputItems(body)); len(got) != 0 {
		t.Fatalf("configuration updates = %v, want none", got)
	}
}

// Reference: pi v1.12.0 (145f6b3a1) api/openai-codex-responses.ts trims each
// Codex SSE event's data with String.prototype.trim before JSON.parse; the
// shared Responses iterator does not trim, because the OpenAI SDK does not.
func TestMapCodexSSEEventsTrimsDataLikeJavaScript(t *testing.T) {
	body := "data: \uFEFF{\"type\":\"response.done\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"output\":[]}}\n\n"
	mapped, err := mapCodexSSEEvents(strings.NewReader(body), &AssistantMessage{}, codexModel(""), nil)
	if err != nil {
		t.Fatalf("BOM-prefixed Codex SSE event: %v", err)
	}
	if !strings.Contains(string(mapped), `"type":"response.completed"`) {
		t.Fatalf("mapped = %s, want a completed response event", mapped)
	}
	trailingNEL := "data: {\"type\":\"response.done\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"output\":[]}}\u0085\n\n"
	if _, err := mapCodexSSEEvents(strings.NewReader(trailingNEL), &AssistantMessage{}, codexModel(""), nil); err == nil {
		t.Fatal("trailing U+0085 Codex SSE event parsed; JavaScript trim keeps U+0085")
	}
}

// Reference: pi v1.11.0 968e93846 api/openai-codex-responses.ts mapCodexEvents
// returns after the first terminal event and throws on an error event, and
// extractCodexEventError reads only string-typed members. The port kept
// reading after terminal/error events and unmarshalled typed string fields
// that lost a valid sibling when another field carried a different JSON type.
func TestStreamCodexResponsesStopsAtTerminalAndErrorEvents(t *testing.T) {
	serve := func(events ...string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.Header().Set("Content-Type", "text/event-stream")
			writer.WriteHeader(http.StatusOK)
			for _, event := range events {
				_, _ = writer.Write([]byte("data: " + event + "\n\n"))
			}
		}))
	}
	for _, tc := range []struct {
		name       string
		events     []string
		wantStop   StopReason
		wantErrMsg *string
	}{
		{
			name: "terminal stops later error",
			events: []string{
				`{"type":"response.done","response":{"id":"resp-1","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
				`{"type":"error","code":"late","message":"late failure"}`,
			},
			wantStop: StopStop,
		},
		{
			name:       "nested error message gets the Codex prefix",
			events:     []string{`{"type":"error","error":{"message":"boom"}}`},
			wantStop:   StopError,
			wantErrMsg: new("Codex error: boom"),
		},
		{
			name:       "numeric sibling keeps the string message",
			events:     []string{`{"type":"error","code":123,"message":"bad input"}`},
			wantStop:   StopError,
			wantErrMsg: new("Codex error: bad input"),
		},
		{
			name:       "top-level empty string message does not use the nested one",
			events:     []string{`{"type":"error","message":"","error":{"message":"inner"}}`},
			wantStop:   StopError,
			wantErrMsg: new(`Codex error: {"type":"error","message":"","error":{"message":"inner"}}`),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := serve(tc.events...)
			defer server.Close()
			stream := StreamOpenAICodexResponses(codexModel(server.URL), TranscriptContext{Messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
			}}, &OpenAICodexResponsesOptions{APIKey: codexToken(t, "acct")})
			message, _ := stream.Result(ctxpkg.Background())
			if message.StopReason != tc.wantStop {
				t.Fatalf("stopReason = %q, want %q (message = %+v)", message.StopReason, tc.wantStop, message)
			}
			if tc.wantErrMsg == nil {
				if message.ErrorMessage != nil {
					t.Fatalf("errorMessage = %q, want none", *message.ErrorMessage)
				}
			} else if message.ErrorMessage == nil || *message.ErrorMessage != *tc.wantErrMsg {
				t.Fatalf("errorMessage = %v, want %q", message.ErrorMessage, *tc.wantErrMsg)
			}
		})
	}
}

// Reference: pi v1.11.0 968e93846 api/openai-codex-responses.ts mapCodexEvents
// uses normalizeCodexStatus; a status outside the Codex set becomes undefined,
// which JSON.stringify omits, instead of a synthesized "completed".
func TestMapCodexEventsOmitsAnUnknownResponseStatus(t *testing.T) {
	for _, tc := range []struct {
		status     string
		wantStatus string
	}{
		{`"unexpected"`, ""},
		{`3`, ""},
		{`"incomplete"`, `"incomplete"`},
	} {
		body := `data: {"type":"response.done","response":{"id":"r","status":` + tc.status + `,"output":[]}}` + "\n\n"
		mapped, err := mapCodexSSEEvents(strings.NewReader(body), &AssistantMessage{}, codexModel(""), nil)
		if err != nil {
			t.Fatal(err)
		}
		line := strings.TrimSpace(strings.TrimPrefix(string(mapped), "data:"))
		var event struct {
			Type     string                     `json:"type"`
			Response map[string]json.RawMessage `json:"response"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("mapped event %q: %v", line, err)
		}
		if event.Type != "response.completed" {
			t.Fatalf("type = %q, want response.completed", event.Type)
		}
		gotStatus, present := event.Response["status"]
		if tc.wantStatus == "" {
			if present {
				t.Fatalf("status = %s, want omitted in %s", gotStatus, line)
			}
		} else if !present || string(gotStatus) != tc.wantStatus {
			t.Fatalf("status = %s present=%v, want %s in %s", gotStatus, present, tc.wantStatus, line)
		}
	}
}

// Reference: pi v1.11.0 968e93846 api/openai-codex-responses.ts checks
// `if (!response.ok)` (2xx only) after fetch. The port treated statuses below
// 400 as success, so a 304 reached the SSE loop and failed as a missing stop
// reason instead of reporting the HTTP status text.
func TestStreamCodexResponsesRequires2xx(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()
	retries := 0
	stream := StreamOpenAICodexResponses(codexModel(server.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &OpenAICodexResponsesOptions{
		APIKey: codexToken(t, "acct"), MaxRetries: &retries,
	})
	message, _ := stream.Result(ctxpkg.Background())
	if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != "Not Modified" {
		t.Fatalf("stopReason=%q errorMessage=%v, want Not Modified", message.StopReason, message.ErrorMessage)
	}
}
