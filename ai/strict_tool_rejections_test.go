package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// pi v1.11.0 (0f4cef67b) api/strict-tool-rejections.ts (replacing v1.5.2
// api/strict-tool-limits.ts): once a session's strict tools are rejected by
// Claude, every later request of that session sends preferred strict tools
// non-strict at once, so the rejection is not repeated. Rejecting it again
// would also miss the prompt cache when strictness returns.

// forgetStrictToolRejections clears the process-wide latch for the test's session
// ids before and after it, so a rerun in the same process (-count=2) starts
// from a session that has not seen the rejection.
func forgetStrictToolRejections(t *testing.T, sessionIDs ...string) {
	t.Helper()
	forget := func() {
		for _, id := range sessionIDs {
			ResetStrictToolsRejected(id)
		}
	}
	forget()
	t.Cleanup(forget)
}

func strictLimitTool() Tool {
	return Tool{
		Name: "lookup", Description: "Look up a value",
		Parameters:          json.RawMessage(`{"type":"object","properties":{"value":{"type":"string"}},"required":["value"]}`),
		ConstrainedSampling: ConstrainedSamplingValue{Set: true, Config: &ConstrainedSamplingConfig{Type: "json_schema", Strict: "prefer"}},
	}
}

// anthropicStrictLimitServer rejects the first request of each call with the
// documented message and answers with an empty stream afterwards, recording
// whether each request declared the preferred tool strict.
func anthropicStrictLimitServer(t *testing.T) (*httptest.Server, func() (attempts int, strictFlags []bool), func()) {
	t.Helper()
	var mu sync.Mutex
	var flags []bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var payload struct {
			Tools []struct {
				Strict *bool `json:"strict"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
		}
		strict := len(payload.Tools) > 0 && payload.Tools[0].Strict != nil && *payload.Tools[0].Strict
		flags = append(flags, strict)
		// Reject exactly the requests that declare the tool strict, as Claude does.
		if strict {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"The compiled grammar is too large"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}))
	snapshot := func() (int, []bool) {
		mu.Lock()
		defer mu.Unlock()
		return len(flags), append([]bool(nil), flags...)
	}
	reset := func() {
		mu.Lock()
		defer mu.Unlock()
		flags = nil
	}
	return server, snapshot, reset
}

func TestStreamAnthropicSkipsPreferredStrictToolsForALatchedSession(t *testing.T) {
	forgetStrictToolRejections(t, "session-latched", "session-fresh")
	server, snapshot, reset := anthropicStrictLimitServer(t)
	defer server.Close()
	model := testAnthropicModel()
	model.BaseURL = server.URL
	transcript := NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1}},
		Tools:    []Tool{strictLimitTool()},
	})
	run := func(sessionID string) int {
		t.Helper()
		message, err := StreamAnthropic(model, transcript, &AnthropicOptions{APIKey: "test-key", SessionID: sessionID}).Result(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if message.StopReason != StopStop {
			text := ""
			if message.ErrorMessage != nil {
				text = *message.ErrorMessage
			}
			t.Fatalf("stop = %s (%s)", message.StopReason, text)
		}
		attempts, _ := snapshot()
		return attempts
	}

	// The first call is rejected and retried once without strict tools.
	if got := run("session-latched"); got != 2 {
		t.Fatalf("first call attempts = %d, want 2", got)
	}
	reset()
	// The same session starts without strict tools, so one request suffices.
	if got := run("session-latched"); got != 1 {
		t.Fatalf("second call of the same session attempts = %d, want 1", got)
	}
	if attempts, flags := snapshot(); attempts != 1 || flags[0] {
		t.Fatalf("second call sent strict=%v over %d requests", flags, attempts)
	}
	reset()
	// A session that never saw the rejection still tries strict tools first.
	if got := run("session-fresh"); got != 2 {
		t.Fatalf("fresh session attempts = %d, want 2", got)
	}
	if _, flags := snapshot(); len(flags) != 2 || !flags[0] {
		t.Fatalf("fresh session strict flags = %v", flags)
	}
}

func TestBedrockSkipsPreferredStrictToolsForALatchedSession(t *testing.T) {
	forgetStrictToolRejections(t, "bedrock-latched")
	frames := [][]byte{
		bedrockEventFrame("messageStart", map[string]any{"role": "assistant"}),
		bedrockEventFrame("contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": "ok"}}),
		bedrockEventFrame("contentBlockStop", map[string]any{"contentBlockIndex": 0}),
		bedrockEventFrame("messageStop", map[string]any{"stopReason": "end_turn"}),
	}
	var mu sync.Mutex
	var strictFlags []bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		raw, _ := io.ReadAll(request.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		strict := false
		if config, ok := body["toolConfig"].(map[string]any); ok {
			if tools, ok := config["tools"].([]any); ok && len(tools) > 0 {
				if spec, ok := tools[0].(map[string]any)["toolSpec"].(map[string]any); ok {
					strict = spec["strict"] == true
				}
			}
		}
		strictFlags = append(strictFlags, strict)
		if strict {
			writer.Header().Set("x-amzn-errortype", "ValidationException")
			writer.WriteHeader(http.StatusBadRequest)
			_, _ = writer.Write([]byte(`{"message":"Too many strict tools (20)"}`))
			return
		}
		writer.Header().Set("x-amzn-requestid", "req")
		writer.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		writer.WriteHeader(http.StatusOK)
		for _, frame := range frames {
			_, _ = writer.Write(frame)
		}
	}))
	defer server.Close()

	model := bedrockTestModel(server.URL)
	strictSupport := true
	model.Compat = &ModelCompat{Bedrock: &BedrockCompat{SupportsStrictMode: &strictSupport}}
	transcript := TranscriptContext{Messages: []Message{
		&SystemMessage{Content: StringOrBlocks{Text: "be helpful"}, ToolsAdded: []Tool{strictLimitTool()}},
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}
	run := func(sessionID string) int {
		t.Helper()
		message, err := StreamBedrockConverse(model, transcript, &BedrockOptions{
			BearerToken: "bearer-token",
			APIKey:      "bearer-token", SessionID: sessionID,
		}).Result(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if message.StopReason != StopStop {
			text := ""
			if message.ErrorMessage != nil {
				text = *message.ErrorMessage
			}
			t.Fatalf("stop = %s (%s)", message.StopReason, text)
		}
		mu.Lock()
		defer mu.Unlock()
		return len(strictFlags)
	}
	snapshot := func() []bool {
		mu.Lock()
		defer mu.Unlock()
		return append([]bool(nil), strictFlags...)
	}
	reset := func() {
		mu.Lock()
		defer mu.Unlock()
		strictFlags = nil
	}

	if got := run("bedrock-latched"); got != 2 {
		t.Fatalf("first call attempts = %d, want 2", got)
	}
	reset()
	if got := run("bedrock-latched"); got != 1 {
		t.Fatalf("second call of the same session attempts = %d, want 1", got)
	}
	if flags := snapshot(); len(flags) != 1 || flags[0] {
		t.Fatalf("second call strict flags = %v", flags)
	}
}

// The latch is per session, bounded, and cleared when a session ends
// (pi v1.11.0 0f4cef67b api/strict-tool-rejections.ts).
func TestStrictToolLimitsLatchIsBoundedAndClears(t *testing.T) {
	ResetStrictToolsRejected("")
	t.Cleanup(func() { ResetStrictToolsRejected("") })
	if HaveStrictToolsBeenRejected("") {
		t.Fatal("the empty session id must never latch")
	}
	MarkStrictToolsRejected("")
	if HaveStrictToolsBeenRejected("") {
		t.Fatal("marking the empty session id must do nothing")
	}

	MarkStrictToolsRejected("s1")
	if !HaveStrictToolsBeenRejected("s1") || HaveStrictToolsBeenRejected("s2") {
		t.Fatal("the latch is not per session")
	}
	ResetStrictToolsRejected("s1")
	if HaveStrictToolsBeenRejected("s1") {
		t.Fatal("ResetStrictToolsRejected kept the session")
	}

	// The cap drops the oldest session, so a library that never cleans up is
	// bounded rather than growing without limit.
	for index := 0; index <= maxSessionsWithRejectedStrictTools; index++ {
		MarkStrictToolsRejected("cap-" + strconv.Itoa(index))
	}
	if HaveStrictToolsBeenRejected("cap-0") {
		t.Fatal("the oldest session survived the cap")
	}
	if !HaveStrictToolsBeenRejected("cap-" + strconv.Itoa(maxSessionsWithRejectedStrictTools)) {
		t.Fatal("the newest session was dropped")
	}
	ResetStrictToolsRejected("")
	if HaveStrictToolsBeenRejected("cap-" + strconv.Itoa(maxSessionsWithRejectedStrictTools)) {
		t.Fatal("an empty reset kept a session")
	}
}

// pi v1.11.0 (0f4cef67b) api/strict-tool-rejections.ts: Claude 5.6 rejects
// strict schemas with keywords outside JSON Schema, and its
// schema_enforcement_failed stop reason is retryable and latches the session.
func TestStrictToolRejectionReasonsClassifyClaudeMessages(t *testing.T) {
	cases := []struct {
		message string
		want    string
	}{
		{"The compiled grammar is too large, which would cause performance issues.", "strict_tool_limits_exceeded"},
		{"Too many strict tools (32). The maximum number of strict tools supported is 20.", "strict_tool_limits_exceeded"},
		{"Schemas contains too many parameters with union types (480 parameters with type arrays or anyOf).", "strict_tool_limits_exceeded"},
		{"tools.create_ticket.input_schema: property 'x-order' at '#/properties/title' is not supported, because it is not a JSON Schema keyword. Remove it.", "strict_tool_schema_unsupported"},
		{"Invalid tool schema", ""},
	}
	for _, tc := range cases {
		if got := strictToolRejectionReason(tc.message); got != tc.want {
			t.Errorf("strictToolRejectionReason(%q) = %q, want %q", tc.message, got, tc.want)
		}
	}
}

// Provider envelopes carry the rejection message and the shared classifier
// chooses the diagnostic reason for both Anthropic and Bedrock (pi v1.11.0
// 0f4cef67b api/strict-tool-rejections.ts).
func TestStrictToolRejectionProviderEnvelopes(t *testing.T) {
	schemaMessage := "tools.create_ticket.input_schema: property 'x-order' at '#/properties/title' is not supported, because it is not a JSON Schema keyword. Remove it."
	bedrock := &ProviderError{Status: http.StatusBadRequest, Code: "ValidationException", Message: schemaMessage}
	if got := bedrockStrictToolRejectionReason(bedrock); got != strictToolSchemaUnsupported {
		t.Fatalf("bedrock reason = %q, want %q", got, strictToolSchemaUnsupported)
	}
	if got := bedrockStrictToolRejectionReason(&ProviderError{Status: http.StatusBadRequest, Code: "OtherException", Message: schemaMessage}); got != "" {
		t.Fatalf("bedrock wrong-code reason = %q, want empty", got)
	}
	anthropic := &ProviderError{Status: http.StatusBadRequest, Body: `{"type":"error","error":{"type":"invalid_request_error","message":"` + schemaMessage + `"}}`}
	if got := anthropicStrictToolRejectionReason(anthropic); got != strictToolSchemaUnsupported {
		t.Fatalf("anthropic reason = %q, want %q", got, strictToolSchemaUnsupported)
	}
	if got := anthropicStrictToolRejectionReason(&ProviderError{Status: http.StatusBadRequest, Body: `{"type":"error","error":{"type":"overloaded_error","message":"` + schemaMessage + `"}}`}); got != "" {
		t.Fatalf("anthropic wrong-type reason = %q, want empty", got)
	}
}

func TestStreamAnthropicRetriesPreferredToolsWithoutStrictAfterSchemaKeywordRejection(t *testing.T) {
	forgetStrictToolRejections(t, "session-schema-keyword")
	model := testAnthropicModel()
	transcript := NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1}},
		Tools:    []Tool{strictLimitTool()},
	})
	var mu sync.Mutex
	var strictFlags []bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var payload struct {
			Tools []struct {
				Strict *bool `json:"strict"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
		}
		strict := len(payload.Tools) > 0 && payload.Tools[0].Strict != nil && *payload.Tools[0].Strict
		strictFlags = append(strictFlags, strict)
		if strict {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"tools.create_ticket.input_schema: property 'x-order' at '#/properties/title' is not supported, because it is not a JSON Schema keyword. Remove it. Text for the model can go in 'description'."}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}))
	model.BaseURL = server.URL
	defer server.Close()

	message, err := StreamAnthropic(model, transcript, &AnthropicOptions{APIKey: "test-key", SessionID: "session-schema-keyword"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopStop {
		t.Fatalf("stop = %s", message.StopReason)
	}
	mu.Lock()
	flags := append([]bool(nil), strictFlags...)
	mu.Unlock()
	if len(flags) != 2 || !flags[0] || flags[1] {
		t.Fatalf("strict flags = %v, want [true false]", flags)
	}
	if len(message.Diagnostics) != 1 || message.Diagnostics[0].Type != "anthropic_strict_tools_fallback" || string(message.Diagnostics[0].Details) != `{"reason":"strict_tool_schema_unsupported"}` {
		t.Fatalf("diagnostics = %+v", message.Diagnostics)
	}
}

func TestStreamAnthropicSchemaEnforcementFailedIsRetryableAndLatchesStrictTools(t *testing.T) {
	forgetStrictToolRejections(t, "session-schema-enforcement")
	model := testAnthropicModel()
	preferred := strictLimitTool()
	required := strictLimitTool()
	required.Name = "required"
	required.ConstrainedSampling = ConstrainedSamplingValue{Set: true, Config: &ConstrainedSamplingConfig{Type: "json_schema", Strict: "require"}}
	transcript := NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1}},
		Tools:    []Tool{preferred, required},
	})
	success := func(stopReason string) string {
		return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"" + stopReason + "\"},\"usage\":{\"output_tokens\":1}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	}
	var mu sync.Mutex
	var strictPayloads [][2]bool
	attempt := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var payload struct {
			Tools []struct {
				Strict *bool `json:"strict"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
		}
		var flags [2]bool
		for i := 0; i < 2 && i < len(payload.Tools); i++ {
			flags[i] = payload.Tools[i].Strict != nil && *payload.Tools[i].Strict
		}
		strictPayloads = append(strictPayloads, flags)
		attempt++
		w.Header().Set("Content-Type", "text/event-stream")
		if attempt == 1 {
			_, _ = w.Write([]byte(success("schema_enforcement_failed")))
			return
		}
		_, _ = w.Write([]byte(success("end_turn")))
	}))
	model.BaseURL = server.URL
	defer server.Close()

	failed, err := StreamAnthropic(model, transcript, &AnthropicOptions{APIKey: "test-key", SessionID: "session-schema-enforcement"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if failed.StopReason != StopError || failed.RawStopReason == nil || *failed.RawStopReason != "schema_enforcement_failed" {
		t.Fatalf("failed stop=%s raw=%v", failed.StopReason, failed.RawStopReason)
	}
	if failed.ErrorMessage == nil || !strings.Contains(*failed.ErrorMessage, "schema_enforcement_failed") {
		t.Fatalf("error message = %v", failed.ErrorMessage)
	}
	if !IsRetryableAssistantError(failed) {
		t.Fatal("schema_enforcement_failed must be retryable")
	}
	if len(failed.Diagnostics) != 1 || failed.Diagnostics[0].Type != "anthropic_strict_tools_fallback" || failed.Diagnostics[0].Error != nil || string(failed.Diagnostics[0].Details) != `{"reason":"schema_enforcement_failed"}` {
		t.Fatalf("diagnostics = %+v", failed.Diagnostics)
	}
	retried, err := StreamAnthropic(model, transcript, &AnthropicOptions{APIKey: "test-key", SessionID: "session-schema-enforcement"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if retried.StopReason != StopStop {
		t.Fatalf("retried stop = %s", retried.StopReason)
	}
	mu.Lock()
	payloads := append([][2]bool(nil), strictPayloads...)
	mu.Unlock()
	want := [][2]bool{{true, true}, {false, true}}
	if len(payloads) != len(want) {
		t.Fatalf("strict payloads = %v, want %v", payloads, want)
	}
	for i := range want {
		if payloads[i] != want[i] {
			t.Fatalf("strict payloads = %v, want %v", payloads, want)
		}
	}
}

func TestStreamAnthropicSchemaEnforcementFailedKeepsRequiredStrictToolsStrict(t *testing.T) {
	forgetStrictToolRejections(t, "session-schema-required")
	model := testAnthropicModel()
	required := strictLimitTool()
	required.ConstrainedSampling = ConstrainedSamplingValue{Set: true, Config: &ConstrainedSamplingConfig{Type: "json_schema", Strict: "require"}}
	transcript := NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1}},
		Tools:    []Tool{required},
	})
	var mu sync.Mutex
	var strictFlags []bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var payload struct {
			Tools []struct {
				Strict *bool `json:"strict"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
		}
		strictFlags = append(strictFlags, len(payload.Tools) > 0 && payload.Tools[0].Strict != nil && *payload.Tools[0].Strict)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"schema_enforcement_failed\"},\"usage\":{\"output_tokens\":1}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}))
	model.BaseURL = server.URL
	defer server.Close()

	failed, err := StreamAnthropic(model, transcript, &AnthropicOptions{APIKey: "test-key", SessionID: "session-schema-required"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if failed.StopReason != StopError || !IsRetryableAssistantError(failed) {
		t.Fatalf("failed stop=%s retryable=%v", failed.StopReason, IsRetryableAssistantError(failed))
	}
	if len(failed.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v", failed.Diagnostics)
	}
	_, err = StreamAnthropic(model, transcript, &AnthropicOptions{APIKey: "test-key", SessionID: "session-schema-required"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	flags := append([]bool(nil), strictFlags...)
	mu.Unlock()
	if len(flags) != 2 || !flags[0] || !flags[1] {
		t.Fatalf("strict flags = %v, want [true true]", flags)
	}
}
