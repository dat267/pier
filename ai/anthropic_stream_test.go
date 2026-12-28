package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Streaming tests replicating the Anthropic SSE wire format (the same shapes
// upstream's mock-server tests replay).

func TestStreamAnthropicTextFlow(t *testing.T) {
	model := testAnthropicModel()
	model.BaseURL = "placeholder"
	events := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hel\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"lo\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	var capturedPath, capturedKey, capturedVersion, capturedBody string
	server := sseServer(t, events, func(r *http.Request, body []byte) {
		capturedPath = r.URL.String()
		capturedKey = r.Header.Get("X-Api-Key")
		capturedVersion = r.Header.Get("anthropic-version")
		capturedBody = string(body)
	})
	model.BaseURL = server.URL
	defer server.Close()

	var providerEventCount int
	stream := StreamAnthropic(model, NormalizeContext(Context{
		SystemPrompt: new("sys"),
		Messages:     []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &AnthropicOptions{
		APIKey: "test-key",
		OnProviderStreamEvent: func(data json.RawMessage, eventModel *Model) {
			if eventModel != model || !json.Valid(data) {
				t.Errorf("provider callback data/model = %s/%p", data, eventModel)
			}
			providerEventCount++
		}})

	var types []string
	var text string
	for {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		types = append(types, event.Type)
		if event.Type == EventTextDelta {
			text += event.Delta
		}
	}
	want := []string{"start", "text_start", "text_delta", "text_delta", "text_end", "done"}
	if len(types) != len(want) {
		t.Fatalf("events = %v; want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("events = %v; want %v", types, want)
		}
	}
	if text != "Hello" {
		t.Fatalf("text = %q", text)
	}

	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if msg.StopReason != StopStop || msg.ResponseID == nil || *msg.ResponseID != "msg_1" {
		t.Fatalf("message = %+v", msg)
	}
	if providerEventCount != 7 {
		t.Fatalf("provider callback count = %d; want 7", providerEventCount)
	}
	if msg.Usage.Input != 10 || msg.Usage.Output != 5 || msg.Usage.TotalTokens != 15 {
		t.Fatalf("usage = %+v", msg.Usage)
	}
	// Cost computed from catalog rates: input 10 * $5/M, output 5 * $25/M.
	if msg.Usage.Cost.Input != (5.0/1000000.0)*10.0 || msg.Usage.Cost.Output != (25.0/1000000.0)*5.0 {
		t.Fatalf("cost = %+v", msg.Usage.Cost)
	}

	// Request wire shape: SDK-compatible URL, headers, body keys.
	if capturedPath != "/v1/messages?beta=true" {
		t.Fatalf("path = %s", capturedPath)
	}
	if capturedKey != "test-key" {
		t.Fatalf("x-api-key = %q", capturedKey)
	}
	if capturedVersion != "2023-06-01" {
		t.Fatalf("anthropic-version = %q", capturedVersion)
	}
	var bodyMap map[string]json.RawMessage
	if err := json.Unmarshal([]byte(capturedBody), &bodyMap); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"model", "messages", "max_tokens", "stream", "system"} {
		if _, ok := bodyMap[key]; !ok {
			t.Fatalf("body missing %q: %s", key, capturedBody)
		}
	}
	if string(bodyMap["stream"]) != "true" {
		t.Fatalf("stream = %s", bodyMap["stream"])
	}
}

// Mirrors streaming text_block_delta assembly in
// packages/ai/src/api/anthropic-messages.ts.
func TestStreamAnthropicTextDeltasAllocateLinearly(t *testing.T) {
	const chunks = 512
	delta := strings.Repeat("x", 128)
	events := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
	}
	deltaEvent := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + delta + "\"}}\n\n"
	for range chunks {
		events = append(events, deltaEvent)
	}
	events = append(events,
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")

	model := testAnthropicModel()
	server := sseServer(t, events, nil)
	model.BaseURL = server.URL
	defer server.Close()
	transcript := NormalizeContext(Context{Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}}})
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	message, err := StreamAnthropic(model, transcript, &AnthropicOptions{APIKey: "test-key"}).Result(context.Background())
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("stream result: %v", err)
	}
	want := strings.Repeat(delta, chunks)
	if len(message.Content) != 1 {
		t.Fatalf("content = %+v, want one text block", message.Content)
	}
	if text, ok := message.Content[0].(TextContent); !ok || text.Text != want {
		t.Fatalf("text = %T length %d, want %d bytes", message.Content[0], len(text.Text), len(want))
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("streaming %d bytes of Anthropic text allocated %d bytes", len(want), allocated)
	// The race detector adds allocator overhead here; keep headroom above it
	// while staying below the repeated-prefix implementation's copy cost.
	if allocated > uint64(len(want))*128 {
		t.Fatalf("streaming %d bytes allocated %d bytes, want less than %d", len(want), allocated, len(want)*128)
	}
}

func TestStreamAnthropicToolUseWithPartialJSON(t *testing.T) {
	model := testAnthropicModel()
	events := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_2\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":8,\"output_tokens\":1}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"bash\",\"input\":{}}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"cmd\\\":\\\"ls\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\" -la\\\"}\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":9}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	server := sseServer(t, events, nil)
	model.BaseURL = server.URL
	defer server.Close()

	stream := StreamAnthropic(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "list"}, Timestamp: 1}},
	}), &AnthropicOptions{APIKey: "k"})

	var deltas []string
	var finalCall *ToolCall
	for {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		if event.Type == EventToolcallDelta {
			deltas = append(deltas, event.Delta)
		}
		if event.Type == EventToolcallEnd {
			finalCall = event.ToolCall
		}
	}
	if len(deltas) != 2 {
		t.Fatalf("deltas = %q", deltas)
	}
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if msg.StopReason != StopToolUse {
		t.Fatalf("stopReason = %s", msg.StopReason)
	}
	if finalCall == nil || finalCall.Name != "bash" || string(finalCall.Arguments) != `{"cmd":"ls -la"}` {
		t.Fatalf("toolCall = %+v", finalCall)
	}
	if rawStop := msg.RawStopReason; rawStop == nil || *rawStop != "tool_use" {
		t.Fatalf("rawStopReason = %v", msg.RawStopReason)
	}
}

func TestStreamAnthropicThinkingAndRedacted(t *testing.T) {
	model := testAnthropicModel()
	events := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"hmm\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"sig123\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"redacted_thinking\",\"data\":\"enc-payload\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	server := sseServer(t, events, nil)
	model.BaseURL = server.URL
	defer server.Close()

	stream := StreamAnthropic(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &AnthropicOptions{APIKey: "k"})

	var events0 []string
	for {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		events0 = append(events0, event.Type)
	}
	want := []string{"start", "thinking_start", "thinking_delta", "thinking_end", "thinking_start", "thinking_end", "done"}
	if len(events0) != len(want) {
		t.Fatalf("events = %v; want %v", events0, want)
	}
	msg, _ := stream.Result(context.Background())
	thinking := msg.Content[0].(ThinkingContent)
	if thinking.Thinking != "hmm" || thinking.ThinkingSignature == nil || *thinking.ThinkingSignature != "sig123" {
		t.Fatalf("thinking = %+v", thinking)
	}
	redacted := msg.Content[1].(ThinkingContent)
	if !redacted.Redacted || *redacted.ThinkingSignature != "enc-payload" || redacted.Thinking != "[Reasoning redacted]" {
		t.Fatalf("redacted = %+v", redacted)
	}
}

func TestStreamAnthropicAbort(t *testing.T) {
	model := testAnthropicModel()
	block := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n"))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-block
	}))
	model.BaseURL = server.URL
	defer server.Close()
	defer close(block)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := StreamAnthropic(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &AnthropicOptions{APIKey: "k", Ctx: ctx})

	// Wait for start, then abort.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		if event.Type == EventStart {
			cancel()
		}
	}
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if msg.StopReason != StopAborted {
		t.Fatalf("stopReason = %s; want aborted", msg.StopReason)
	}
}

func TestStreamAnthropicSimpleMapping(t *testing.T) {
	// streamSimple: no reasoning → thinking disabled.
	model := testAnthropicModel()
	var captured map[string]json.RawMessage
	server := sseServer(t, []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}, func(r *http.Request, body []byte) {
		captured = map[string]json.RawMessage{}
		json.Unmarshal(body, &captured)
	})
	model.BaseURL = server.URL
	defer server.Close()

	stream := StreamAnthropicSimple(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &SimpleStreamOptions{APIKey: "k"})
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if msg.StopReason != StopStop {
		t.Fatalf("stopReason = %s", msg.StopReason)
	}
	if thinking, ok := captured["thinking"]; !ok || !strings.Contains(string(thinking), `"type":"disabled"`) {
		t.Fatalf("thinking = %s", captured["thinking"])
	}

	// Reasoning low → budget-based thinking with 2048 budget.
	stream = StreamAnthropicSimple(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &SimpleStreamOptions{APIKey: "k", Reasoning: ThinkLow})
	if _, err := stream.Result(context.Background()); err != nil {
		t.Fatal(err)
	}
	if thinking, ok := captured["thinking"]; !ok || !strings.Contains(string(thinking), `"budget_tokens":2048`) {
		t.Fatalf("thinking = %s", captured["thinking"])
	}
	// max_tokens = model cap (64000).
	if string(captured["max_tokens"]) != "64000" {
		t.Fatalf("max_tokens = %s", captured["max_tokens"])
	}
}

// pi v1.10.0 23b38e60d, api/anthropic-messages.ts:1390, 799, 1511: activeEffort
// is `options?.effort ?? "high"`, so a thinkingLevelMap entry of "" (D617)
// stays empty in the trailing effort marker, and the empty level is falsy when
// recording providerThinkingLevel on the reply.
func TestStreamAnthropicSimpleEmptyMappedEffortStaysEmpty(t *testing.T) {
	empty := ""
	model := testAnthropicModel()
	model.ThinkingLevelMap = ThinkingLevelMap{ThinkHigh: &empty}
	model.Compat.AnthropicMessages.ForceAdaptiveThinking = new(true)
	model.Compat.AnthropicMessages.SupportsMidConvoEffort = new(true)
	captured := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 0, 4096)
		buf := make([]byte, 1024)
		for {
			n, err := r.Body.Read(buf)
			body = append(body, buf[:n]...)
			if err != nil {
				break
			}
		}
		captured <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n"))
		_, _ = w.Write([]byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n"))
		_, _ = w.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}))
	defer server.Close()
	model.BaseURL = server.URL
	result, err := StreamAnthropicSimple(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &SimpleStreamOptions{APIKey: "k", Reasoning: ThinkHigh}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.ProviderThinkingLevel != nil {
		t.Fatalf("providerThinkingLevel = %q, want absent", *result.ProviderThinkingLevel)
	}
	var body struct {
		Messages []struct {
			Role         string `json:"role"`
			OutputConfig *struct {
				Effort string `json:"effort"`
			} `json:"output_config"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(<-captured, &body); err != nil {
		t.Fatal(err)
	}
	last := body.Messages[len(body.Messages)-1]
	if last.Role != "system" || last.OutputConfig == nil || last.OutputConfig.Effort != "" {
		t.Fatalf("last message = %+v, want system with empty effort", last)
	}
}

// pi v1.10.0 23b38e60d, api/anthropic-messages.ts:1121-1124: streamSimpleWith
// treats a configured Anthropic workload identity federation as resolved auth,
// just like stream, so it must not fail with "No API key for provider" before
// the request exchanges its token.
func TestStreamAnthropicSimpleUsesFederationAuth(t *testing.T) {
	captured := make(chan [2]string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == FederationTokenEndpoint {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"fed","token_type":"Bearer","expires_in":3600}`))
			return
		}
		select {
		case captured <- [2]string{r.Header.Get("Authorization"), r.Header.Get("X-Api-Key")}:
		default:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n"))
		_, _ = w.Write([]byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n"))
		_, _ = w.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}))
	defer server.Close()
	model := testAnthropicModel()
	model.BaseURL = server.URL
	env := ProviderEnv{
		AnthropicFederationRuleIDEnv:  "rule-" + t.Name(),
		AnthropicOrganizationIDEnv:    "org",
		AnthropicIdentityTokenFileEnv: writeIdentityToken(t, "jwt"),
	}
	stream := StreamAnthropicSimple(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &SimpleStreamOptions{Env: env})
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if msg.StopReason != StopStop {
		t.Fatalf("stopReason = %q, want stop", msg.StopReason)
	}
	select {
	case auth := <-captured:
		if auth[0] != "Bearer fed" || auth[1] != "" {
			t.Fatalf("authorization = %q, x-api-key = %q", auth[0], auth[1])
		}
	default:
		t.Fatal("the messages endpoint was not requested")
	}
}

// Upstream api/anthropic-messages.ts (v1.5.0) keeps an openBlocks map keyed by
// the Anthropic block index: a stop closes the entry, so later deltas for it
// are ignored, and a new start on the same index replaces the entry. Deltas to
// a tool block after another block started must not reuse copied stream state.
func TestStreamAnthropicOpenBlocksFollowBlockIndex(t *testing.T) {
	ev := func(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }
	events := []string{
		ev("message_start", `{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-4-5","usage":{"input_tokens":1,"output_tokens":1}}}`),
		ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"a"}}`),
		ev("content_block_stop", `{"type":"content_block_stop","index":0}`),
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"late"}}`),
		ev("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}}`),
		ev("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"z\":"}}`),
		ev("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"thinking","thinking":""}}`),
		ev("content_block_start", `{"type":"content_block_start","index":3,"content_block":{"type":"text","text":""}}`),
		ev("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"q\"}"}}`),
		ev("content_block_stop", `{"type":"content_block_stop","index":1}`),
		ev("content_block_start", `{"type":"content_block_start","index":3,"content_block":{"type":"text","text":"b"}}`),
		ev("content_block_delta", `{"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":"c"}}`),
		ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`),
		ev("message_stop", `{"type":"message_stop"}`),
	}
	server := sseServer(t, events, nil)
	defer server.Close()
	model := testAnthropicModel()
	model.BaseURL = server.URL
	result, err := StreamAnthropic(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &AnthropicOptions{APIKey: "k"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != StopStop {
		t.Fatalf("stop = %s error = %v", result.StopReason, deref(result.ErrorMessage))
	}
	content, err := MarshalJSON(result.Content)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"type":"text","text":"a"},{"type":"toolCall","id":"toolu_1","name":"lookup","arguments":{"z":"q"}},{"type":"thinking","thinking":"","thinkingSignature":""},{"type":"text","text":""},{"type":"text","text":"bc"}]`
	if string(content) != want {
		t.Fatalf("content = %s\nwant %s", content, want)
	}
}

// pi v1.10.0 23b38e60d, api/anthropic-messages.ts:866-876 and 1010-1022:
// message_start only captures the four token counts, cache_creation and cost;
// output_tokens_details.thinking_tokens and the OpenRouter billing block are
// read from message_delta usage only.
func TestStreamAnthropicMessageStartUsageSetsOnlyStartFields(t *testing.T) {
	run := func(t *testing.T, model *Model, events []string) (*AssistantMessage, *AssistantMessage) {
		t.Helper()
		server := sseServer(t, events, nil)
		defer server.Close()
		model.BaseURL = server.URL
		stream := StreamAnthropic(model, NormalizeContext(Context{
			Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
		}), &AnthropicOptions{APIKey: "k"})
		var errMsg *AssistantMessage
		for {
			event, ok := stream.Next(context.Background())
			if !ok {
				break
			}
			if event.Type == EventError {
				errMsg = event.Error
			}
		}
		result, err := stream.Result(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return result, errMsg
	}

	t.Run("message_start thinking tokens are ignored", func(t *testing.T) {
		events := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1,\"output_tokens_details\":{\"thinking_tokens\":7}}}}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		}
		result, _ := run(t, testAnthropicModel(), events)
		if result.Usage.Reasoning != nil {
			t.Fatalf("reasoning = %d, want absent", *result.Usage.Reasoning)
		}
	})

	t.Run("message_delta thinking tokens are kept", func(t *testing.T) {
		events := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5,\"output_tokens_details\":{\"thinking_tokens\":3}}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		}
		result, _ := run(t, testAnthropicModel(), events)
		if result.Usage.Reasoning == nil || *result.Usage.Reasoning != 3 {
			t.Fatalf("reasoning = %v, want 3", result.Usage.Reasoning)
		}
	})

	t.Run("OpenRouter cost on message_start is not applied", func(t *testing.T) {
		events := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1,\"cost\":0.123,\"is_byok\":true,\"cost_details\":{\"upstream_inference_cost\":0.456}}}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		}
		model := testAnthropicModel()
		model.Provider = "openrouter"
		_, errMsg := run(t, model, events)
		if errMsg == nil {
			t.Fatal("expected an error event for the stream without a stop reason")
		}
		if errMsg.Usage.Cost.Total > 0.001 {
			t.Fatalf("cost total = %v, want the catalog estimate", errMsg.Usage.Cost.Total)
		}
		if errMsg.Usage.Cost.TotalFromProvider != nil && *errMsg.Usage.Cost.TotalFromProvider {
			t.Fatal("message_start reported cost marked totalFromProvider")
		}
	})
}

// pi v1.10.0 23b38e60d, api/anthropic-messages.ts:853-855 and 996-998:
// input_transformations replaces the pending list whenever Array.isArray is
// true, so an empty array in message_delta clears what message_start reported.
func TestStreamAnthropicInputTransformationsEmptyArrayClears(t *testing.T) {
	start := func(transformations string) string {
		if transformations == "" {
			return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n"
		}
		return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"input_transformations\":" + transformations + ",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n"
	}
	delta := func(transformations string) string {
		field := ""
		if transformations != "" {
			field = ",\"input_transformations\":" + transformations
		}
		return "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}" + field + "}\n\n"
	}
	stop := "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	one := `[{"type":"t","path":"p","reason":"r"}]`
	cases := []struct {
		name     string
		events   []string
		wantDiag bool
	}{
		{"empty delta clears start entry", []string{start(one), delta("[]"), stop}, false},
		{"absent delta keeps start entry", []string{start(one), delta(""), stop}, true},
		{"null delta keeps start entry", []string{start(one), delta("null"), stop}, true},
		{"entry delta replaces start entry", []string{start(one), delta(`[{"type":"u"}]`), stop}, true},
		{"delta entry without start", []string{start(""), delta(one), stop}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := sseServer(t, tc.events, nil)
			defer server.Close()
			model := testAnthropicModel()
			model.BaseURL = server.URL
			result, err := StreamAnthropic(model, NormalizeContext(Context{
				Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
			}), &AnthropicOptions{APIKey: "k"}).Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			hasDiag := slices.ContainsFunc(result.Diagnostics, func(d AssistantMessageDiagnostic) bool {
				return d.Type == "anthropic_input_transformations"
			})
			if hasDiag != tc.wantDiag {
				t.Fatalf("diagnostics = %+v, want anthropic_input_transformations present = %v", result.Diagnostics, tc.wantDiag)
			}
		})
	}
}

// pi v1.10.0 23b38e60d, api/anthropic-messages.ts:923-930: a tool_use block
// starts with `arguments: (event.content_block.input as Record) ?? {}`, so JSON
// null starts as an empty object, not as null arguments.
func TestStreamAnthropicToolUseStartInputNullDefaultsToObject(t *testing.T) {
	events := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t\",\"name\":\"tool\",\"input\":null}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"a\\\":1}\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":1}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	server := sseServer(t, events, nil)
	defer server.Close()
	model := testAnthropicModel()
	model.BaseURL = server.URL
	stream := StreamAnthropic(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &AnthropicOptions{APIKey: "k"})
	var startContent string
	for {
		event, ok := stream.NextSnapshot(context.Background())
		if !ok {
			break
		}
		if event.Type == EventToolcallStart {
			encoded, err := MarshalJSON(event.Partial.Content)
			if err != nil {
				t.Fatal(err)
			}
			startContent = string(encoded)
		}
	}
	if _, err := stream.Result(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := `[{"type":"toolCall","id":"t","name":"tool","arguments":{}}]`
	if startContent != want {
		t.Fatalf("toolcall_start content = %s\nwant %s", startContent, want)
	}
}

// TestUsageWireOrderAppendsSplitsAfterCost pins where the optional usage splits
// sit in the serialized message. In pi v1.7.0 (fb0fe823) every stream builds a
// usage literal with exactly input, output, cacheRead, cacheWrite, totalTokens,
// cost (api/anthropic-messages.ts:710-718 and the same literal in
// openai-completions.ts, openai-responses.ts, bedrock-converse-stream.ts,
// mistral-conversations.ts) and then assigns the splits onto that object:
//
//	output.usage.cacheWrite1h = ...
//	output.usage.reasoning = ...
//
// JS keeps an assigned key wherever it already sits and appends a new one, so
// both land AFTER `cost`. Running the pinned stream on the events below prints
// `["input","output","cacheRead","cacheWrite","totalTokens","cost",
// "cacheWrite1h","reasoning"]`. The port's struct declared both split fields
// before `totalTokens`, so a persisted message and every wire frame carrying it
// ordered the members differently. Google is the one exception, recorded as
// D642: its stream assigns a fresh literal with `reasoning` before
// `totalTokens`.
func TestUsageWireOrderAppendsSplitsAfterCost(t *testing.T) {
	model := testAnthropicModel()
	model.BaseURL = "placeholder"
	events := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":12,\"output_tokens\":1,\"cache_read_input_tokens\":7,\"cache_creation_input_tokens\":5,\"cache_creation\":{\"ephemeral_1h_input_tokens\":4},\"output_tokens_details\":{\"thinking_tokens\":3}}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":6,\"output_tokens_details\":{\"thinking_tokens\":3}}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	server := sseServer(t, events, func(r *http.Request, body []byte) {})
	defer server.Close()
	model.BaseURL = server.URL

	stream := StreamAnthropic(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &AnthropicOptions{APIKey: "test-key"})
	var usage Usage
	for {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		if event.Type == EventDone {
			usage = event.Message.Usage
		}
	}
	enc, err := MarshalJSON(usage)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"input", "output", "cacheRead", "cacheWrite", "totalTokens", "cost", "cacheWrite1h", "reasoning"}
	if got := jsonKeysInOrder(t, enc); !slices.Equal(got, want) {
		t.Fatalf("usage keys = %v\nwant        %v\njson: %s", got, want, enc)
	}
}

// TestUsageWireOrderWritesSplitsBeforeTotal pins the other shape (D642): the
// producers that build the whole usage record as one literal put the splits
// before `totalTokens`. The pinned Google stream prints
// `["input","output","cacheRead","cacheWrite","reasoning","totalTokens","cost"]`
// (api/google-generative-ai.ts:242-257), the OpenAI Completions literal does the
// same (openai-completions.ts:1489-1497), and the OpenRouter image literal puts
// `imageOutput` right after `reasoning` (openrouter-images.ts:245-258).
func TestUsageWireOrderWritesSplitsBeforeTotal(t *testing.T) {
	reasoning, imageOutput := int64(3), int64(4)
	cases := []struct {
		name  string
		usage Usage
		want  []string
	}{
		{
			name:  "a single-literal producer",
			usage: UsageWithSplitsBeforeTotal(Usage{Input: 10, Output: 9, CacheRead: 2, TotalTokens: 19, Reasoning: &reasoning}),
			want:  []string{"input", "output", "cacheRead", "cacheWrite", "reasoning", "totalTokens", "cost"},
		},
		{
			name:  "with an image split",
			usage: UsageWithSplitsBeforeTotal(Usage{Input: 1, Output: 2, TotalTokens: 3, Reasoning: &reasoning, ImageOutput: &imageOutput}),
			want:  []string{"input", "output", "cacheRead", "cacheWrite", "reasoning", "imageOutput", "totalTokens", "cost"},
		},
		{
			name:  "unmarked keeps the assignment shape",
			usage: Usage{Input: 1, Output: 2, TotalTokens: 3, Reasoning: &reasoning, CacheWrite1h: &imageOutput},
			want:  []string{"input", "output", "cacheRead", "cacheWrite", "totalTokens", "cost", "cacheWrite1h", "reasoning"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			enc, err := MarshalJSON(tc.usage)
			if err != nil {
				t.Fatal(err)
			}
			if got := jsonKeysInOrder(t, enc); !slices.Equal(got, tc.want) {
				t.Fatalf("keys = %v\nwant   %v\njson: %s", got, tc.want, enc)
			}
		})
	}
}

// TestAnthropicInputTransformationDetailsKeepsAnEmptyString pins D771.
// anthropic-messages.ts:1044-1048 maps each entry with
// `{ type: t.type ?? undefined, path: t.path ?? undefined, reason: t.reason ?? undefined }`,
// and `??` drops only null/undefined. An empty string therefore survives into the
// persisted diagnostic, while a plain Go string field with `omitempty` erased it.
// The member order is also fixed, so a map would marshal it alphabetically (D770).
func TestAnthropicInputTransformationDetailsKeepsAnEmptyString(t *testing.T) {
	ptr := func(value string) *string { return &value }
	cases := []struct {
		name string
		in   anthropicInputTransformation
		want string
	}{
		{
			"an empty reason is kept",
			anthropicInputTransformation{Type: ptr("thinking"), Path: ptr("a"), Reason: ptr("")},
			`{"transformations":[{"type":"thinking","path":"a","reason":""}]}`,
		},
		{
			"an empty path is kept",
			anthropicInputTransformation{Type: ptr("thinking"), Path: ptr(""), Reason: ptr("x")},
			`{"transformations":[{"type":"thinking","path":"","reason":"x"}]}`,
		},
		{
			"a null reason is dropped",
			anthropicInputTransformation{Type: ptr("thinking"), Path: ptr("a")},
			`{"transformations":[{"type":"thinking","path":"a"}]}`,
		},
		{
			"a null path is dropped",
			anthropicInputTransformation{Type: ptr("thinking"), Reason: ptr("x")},
			`{"transformations":[{"type":"thinking","reason":"x"}]}`,
		},
		{
			"all three present keeps the reference order",
			anthropicInputTransformation{Type: ptr("thinking"), Path: ptr("messages.0.content.1"), Reason: ptr("prefix_binding_mismatch")},
			`{"transformations":[{"type":"thinking","path":"messages.0.content.1","reason":"prefix_binding_mismatch"}]}`,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := string(anthropicInputTransformationDetails([]anthropicInputTransformation{testCase.in})); got != testCase.want {
				t.Fatalf("details = %s, want %s", got, testCase.want)
			}
		})
	}
}

// pi v1.10.0 23b38e60d, api/anthropic-messages.ts:800-806 sends through the
// Anthropic SDK's `.asResponse()`, which throws APIError whenever
// `!response.ok` (status outside 200-299), so a 300/304 is an HTTP error rather
// than an SSE stream.
func TestStreamAnthropicHTTPStatusRequires2xx(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"300 with body", 300, "choose", "300 choose"},
		{"304 without body", 304, "", "304 status code (no body)"},
		{"201 accepted as success", 201, "", "Anthropic stream ended without a stop reason"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			model := testAnthropicModel()
			model.BaseURL = server.URL
			msg, _ := StreamAnthropic(model, NormalizeContext(Context{
				Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
			}), &AnthropicOptions{APIKey: "k"}).Result(context.Background())
			if msg.StopReason != StopError || msg.ErrorMessage == nil || *msg.ErrorMessage != tc.want {
				t.Fatalf("message = stop %q error %v, want error %q", msg.StopReason, deref(msg.ErrorMessage), tc.want)
			}
		})
	}
}

// pi v1.10.0 23b38e60d, api/anthropic-messages.ts:856-865:
// `model.compat?.allowedFallbackModels?.find(...)` uses the first entry whose
// provider and model match; later duplicates never override its cost.
func TestStreamAnthropicFallbackModelUsesFirstMatchingCost(t *testing.T) {
	events := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"fallback-x\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":0}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	server := sseServer(t, events, nil)
	defer server.Close()
	model := testAnthropicModel()
	model.BaseURL = server.URL
	model.Compat.AnthropicMessages.AllowedFallbackModels = []AnthropicAllowedFallbackModel{
		{Provider: "anthropic", Model: "fallback-x", Cost: ModelCost{ModelCostRates: ModelCostRates{Input: 100}}},
		{Provider: "anthropic", Model: "fallback-x", Cost: ModelCost{ModelCostRates: ModelCostRates{Input: 200}}},
	}
	result, err := StreamAnthropic(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &AnthropicOptions{APIKey: "k"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.ResponseModel == nil || *result.ResponseModel != "fallback-x" {
		t.Fatalf("responseModel = %v", result.ResponseModel)
	}
	if got, want := result.Usage.Cost.Input, 100.0/1000000.0; got != want {
		t.Fatalf("cost input = %v, want first fallback rate %v", got, want)
	}
}

// TestAnthropicAPIErrorMessageMatchesTheSDK pins D811. The pinned
// @anthropic-ai/sdk parses the body with JSON.parse and builds APIError's
// message in makeMessage (core/error.mjs:17-34): a truthy top-level `message`
// is used directly (JSON.stringify when not a string), else a truthy parsed
// body is re-serialized, else the raw response text (including whitespace) is
// used, and only an empty result becomes "<status> status code (no body)".
func TestAnthropicAPIErrorMessageMatchesTheSDK(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"empty", ``, `400 status code (no body)`},
		{"whitespace only", "  \n\t ", "400   \n\t "},
		// Falsy JSON values fall back to the raw response text.
		{"zero", `0`, `400 0`},
		{"false", `false`, `400 false`},
		{"null", `null`, `400 null`},
		{"empty string literal", `""`, `400 ""`},
		// Truthy ones are re-serialized.
		{"object", `{"error":{"type":"x","message":"m"}}`, `400 {"error":{"type":"x","message":"m"}}`},
		{"object with raw whitespace", `{ "error": {"type":"x", "message":"m"} }`, `400 {"error":{"type":"x","message":"m"}}`},
		{"array", `[]`, `400 []`},
		{"empty object", `{}`, `400 {}`},
		{"number one", `1`, `400 1`},
		{"string one", `"0"`, `400 "0"`},
		{"true", `true`, `400 true`},
		// A body that is not JSON keeps the raw response text.
		{"not json", `gateway down`, `400 gateway down`},
		{"not json keeps surrounding spaces", `  gateway down  `, "400   gateway down  "},
		// A truthy top-level message short-circuits the whole-body serialization.
		{"top-level string message", `{"message":"overloaded"}`, `400 overloaded`},
		{"top-level message with siblings", `{"type":"error","message":"overloaded"}`, `400 overloaded`},
		{"top-level non-string message", `{"message":{"code":7}}`, `400 {"code":7}`},
		{"top-level array message", `{"message":[1,"x"]}`, `400 [1,"x"]`},
		{"top-level numeric message", `{"message":123}`, `400 123`},
		{"top-level boolean message", `{"message":true}`, `400 true`},
		{"top-level duplicate message keeps last", `{"message":"m","message":"n"}`, `400 n`},
		// A falsy message falls through to the whole object.
		{"top-level falsy message false", `{"message":false}`, `400 {"message":false}`},
		{"top-level falsy message zero", `{"message":0}`, `400 {"message":0}`},
		{"top-level falsy message null", `{"message":null}`, `400 {"message":null}`},
		{"top-level falsy message empty", `{"message":""}`, `400 {"message":""}`},
		// Out-of-range numbers parse as Infinity and stringify as null.
		{"out-of-range number", `1e400`, `400 null`},
		{"out-of-range message", `{"message":1e400}`, `400 null`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := anthropicAPIErrorMessage(400, []byte(testCase.body)); got != testCase.want {
				t.Fatalf("anthropicAPIErrorMessage(%q) = %q, want %q", testCase.body, got, testCase.want)
			}
		})
	}
}
