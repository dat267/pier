package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// openai-responses tests keyed to upstream (openai-responses.ts +
// -shared.ts): compat resolution, params shape, message conversion, and the
// SSE event loop.

func testResponsesModel() *Model {
	return &Model{
		ID: "gpt-5", Name: "GPT-5", API: APIOpenAIResponses, Provider: "openai",
		BaseURL: "https://api.openai.com/v1", Reasoning: true, Input: []string{"text", "image"},
		Cost:          ModelCost{ModelCostRates: ModelCostRates{Input: 1.25, Output: 10, CacheRead: 0.125}},
		ContextWindow: 400000, MaxTokens: 128000,
	}
}

// Mirrors the text-delta assembly in packages/ai/src/api/openai-responses-shared.ts.
func TestProcessResponsesStreamTextDeltasAvoidPrefixCopies(t *testing.T) {
	const chunks = 512
	delta := strings.Repeat("x", 128)
	text := strings.Repeat(delta, chunks)
	var body strings.Builder
	body.WriteString("data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"message\",\"id\":\"msg\",\"role\":\"assistant\"}}\n\n")
	for range chunks {
		body.WriteString("data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":\"")
		body.WriteString(delta)
		body.WriteString("\"}\n\n")
	}
	body.WriteString("data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"message\",\"id\":\"msg\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"")
	body.WriteString(text)
	body.WriteString("\"}]}}\n\n")
	body.WriteString("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp\",\"status\":\"completed\"}}\n\n")

	output := &AssistantMessage{}
	stream := NewAssistantMessageEventStream()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := ProcessResponsesStream(context.Background(), strings.NewReader(body.String()), output,
		stream, testResponsesModel(), &OpenAIResponsesOptions{}, nil)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("process Responses stream: %v", err)
	}
	if len(output.Content) != 1 {
		t.Fatalf("content = %+v, want one block", output.Content)
	}
	if got, ok := output.Content[0].(TextContent); !ok || got.Text != text {
		t.Fatalf("assembled text = %T length %d, want %d bytes", output.Content[0], len(got.Text), len(text))
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("assembling %d bytes of Responses text deltas allocated %d bytes", len(text), allocated)
	if allocated > uint64(len(text))*64 {
		t.Fatalf("assembling %d bytes allocated %d bytes, want less than %d", len(text), allocated, len(text)*64)
	}
}

func TestProcessResponsesStreamTextAndReasoning(t *testing.T) {
	events := []string{
		`{"type":"response.created","response":{"id":"resp_1"}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1"}}`,
		`{"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"thinking..."}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[{"text":"thinking..."}],"encrypted_content":"enc"}}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant"}}`,
		`{"type":"response.output_text.delta","output_index":1,"delta":"Hel"}`,
		`{"type":"response.output_text.delta","output_index":1,"delta":"lo"}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Hello"}]}}`,
		`{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":100,"output_tokens":10,"total_tokens":110,"input_tokens_details":{"cached_tokens":40},"output_tokens_details":{"reasoning_tokens":5}}}}`,
		`[DONE]`,
	}
	var chunks []string
	for _, event := range events {
		chunks = append(chunks, "data: "+event+"\n\n")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, chunk := range chunks {
			_, _ = w.Write([]byte(chunk))
		}
	}))
	defer server.Close()

	model := testResponsesModel()
	model.BaseURL = server.URL
	var providerEventTypes []string
	var providerEventModel *Model
	stream := StreamOpenAIResponses(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &OpenAIResponsesOptions{
		APIKey: "k",
		OnProviderStreamEvent: func(data json.RawMessage, eventModel *Model) {
			var event struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(data, &event); err != nil {
				t.Errorf("decode provider event: %v", err)
				return
			}
			providerEventTypes = append(providerEventTypes, event.Type)
			providerEventModel = eventModel
		}})

	var types []string
	var text, thinking string
	for {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		types = append(types, event.Type)
		if event.Type == EventTextDelta {
			text += event.Delta
		}
		if event.Type == EventThinkingDelta {
			thinking += event.Delta
		}
	}
	if text != "Hello" || thinking != "thinking..." {
		t.Fatalf("text=%q thinking=%q", text, thinking)
	}
	want := []string{"start", "thinking_start", "thinking_delta", "thinking_end", "text_start", "text_delta", "text_delta", "text_end", "done"}
	if len(types) != len(want) {
		t.Fatalf("events = %v; want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("events = %v; want %v", types, want)
		}
	}
	wantProviderEvents := []string{
		"response.created", "response.output_item.added", "response.reasoning_summary_text.delta",
		"response.output_item.done", "response.output_item.added", "response.output_text.delta",
		"response.output_text.delta", "response.output_item.done", "response.completed",
	}
	if !reflect.DeepEqual(providerEventTypes, wantProviderEvents) {
		t.Fatalf("provider event types = %v; want %v", providerEventTypes, wantProviderEvents)
	}
	if providerEventModel != model {
		t.Fatalf("provider event model = %p; want %p", providerEventModel, model)
	}
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if msg.StopReason != StopStop || msg.ResponseID == nil || *msg.ResponseID != "resp_1" {
		t.Fatalf("message = %+v", msg)
	}
	// Usage: cached tokens split out of input_tokens.
	if msg.Usage.Input != 60 || msg.Usage.Output != 10 || msg.Usage.CacheRead != 40 || msg.Usage.TotalTokens != 110 {
		t.Fatalf("usage = %+v", msg.Usage)
	}
	if msg.Usage.Reasoning == nil || *msg.Usage.Reasoning != 5 {
		t.Fatalf("reasoning = %v", msg.Usage.Reasoning)
	}
	// The reasoning signature carries the encrypted content.
	thinkingBlock := msg.Content[0].(ThinkingContent)
	if thinkingBlock.ThinkingSignature == nil || !strings.Contains(*thinkingBlock.ThinkingSignature, "encrypted_content") {
		t.Fatalf("signature = %v", thinkingBlock.ThinkingSignature)
	}
	// Assistant text block carries a v1 text signature.
	textBlock := msg.Content[1].(TextContent)
	if textBlock.TextSignature == nil || !strings.Contains(*textBlock.TextSignature, `"v":1`) ||
		!strings.Contains(*textBlock.TextSignature, `"phase":"final_answer"`) {
		t.Fatalf("textSignature = %v", textBlock.TextSignature)
	}
}

func TestProcessResponsesStreamFunctionCallAndErrors(t *testing.T) {
	t.Run("function call", func(t *testing.T) {
		events := []string{
			`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"bash"}}`,
			`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"cmd\":"}`,
			`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"\"ls\"}"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"bash","arguments":"{\"cmd\":\"ls\"}"}}`,
			`{"type":"response.completed","response":{"id":"resp","status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
			`[DONE]`,
		}
		var chunks []string
		for _, event := range events {
			chunks = append(chunks, "data: "+event+"\n\n")
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, chunk := range chunks {
				_, _ = w.Write([]byte(chunk))
			}
		}))
		defer server.Close()
		model := testResponsesModel()
		model.BaseURL = server.URL
		stream := StreamOpenAIResponses(model, NormalizeContext(Context{}),
			&OpenAIResponsesOptions{APIKey: "k"})
		msg, err := stream.Result(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		// Tool calls upgrade the stop reason to toolUse.
		if msg.StopReason != StopToolUse {
			t.Fatalf("stopReason = %s", msg.StopReason)
		}
		call := msg.Content[0].(ToolCall)
		if call.ID != "call_1|fc_1" || call.Name != "bash" || string(call.Arguments) != `{"cmd":"ls"}` {
			t.Fatalf("call = %+v", call)
		}
	})

	// The reference wraps the whole stream in try/catch
	// (openai-responses.ts:248), so a custom-tool-input close that contradicts
	// the streamed value is reported as a provider error. The port called
	// panic(err) inside the event callback. StreamOpenAIResponses happens to sit
	// under an outer recover, but ProcessResponsesStream is also called directly
	// (the Codex path), so the panic escaped that caller.
	t.Run("custom tool input that contradicts the streamed value", func(t *testing.T) {
		var body strings.Builder
		for _, event := range []string{
			`{"type":"response.output_item.added","output_index":0,"item":{"type":"custom_tool_call","name":"t","call_id":"c","input":""}}`,
			`{"type":"response.custom_tool_call_input.delta","output_index":0,"delta":"abc"}`,
			`{"type":"response.custom_tool_call_input.done","output_index":0,"input":"x"}`,
		} {
			body.WriteString("data: " + event + "\n\n")
		}
		output := &AssistantMessage{}
		stream := NewAssistantMessageEventStream()
		err := ProcessResponsesStream(context.Background(), strings.NewReader(body.String()),
			output, stream, testResponsesModel(), &OpenAIResponsesOptions{},
			map[string]string{"t": "input"})
		if err == nil || !strings.Contains(err.Error(), "non-monotonically") {
			t.Fatalf("err = %v, want the grammar input error", err)
		}
	})

	t.Run("response.failed", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"boom\"}}}\n\n"))
		}))
		defer server.Close()
		model := testResponsesModel()
		model.BaseURL = server.URL
		stream := StreamOpenAIResponses(model, NormalizeContext(Context{}),
			&OpenAIResponsesOptions{APIKey: "k"})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopError || msg.ErrorMessage == nil || !strings.Contains(*msg.ErrorMessage, "server_error: boom") {
			t.Fatalf("message = %+v", msg)
		}
	})

	t.Run("error event with nested error payload", func(t *testing.T) {
		// OpenAI nests first-party error payloads; the SDK throws an APIError
		// whose message is the nested error message (openai
		// core/streaming.mjs:123-127, APIError.makeMessage), so that text is
		// what pi shows.
		want := "The ChatGPT user has reached their Subscription Sharing usage limit. Ask the user to try again after their usage limit resets or use an API key instead."
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`data: {"type":"error","error":{"type":"invalid_request_error","code":"subscription_sharing_usage_limit_exceeded","message":"` + want + `","param":null},"sequence_number":2}` + "\n\n"))
		}))
		defer server.Close()
		model := testResponsesModel()
		model.BaseURL = server.URL
		stream := StreamOpenAIResponses(model, NormalizeContext(Context{}),
			&OpenAIResponsesOptions{APIKey: "k"})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopError || msg.ErrorMessage == nil || *msg.ErrorMessage != want {
			t.Fatalf("message = %+v", msg)
		}
	})

	t.Run("flat error event uses its message", func(t *testing.T) {
		// A flat error event has no truthy data.error, so the SDK yields it and
		// processResponsesStream throws `Error Code ${code}: ${message}`
		// (openai-responses-shared.ts:843-844, 23b38e60d).
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("data: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"boom\"}\n\n"))
		}))
		defer server.Close()
		model := testResponsesModel()
		model.BaseURL = server.URL
		stream := StreamOpenAIResponses(model, NormalizeContext(Context{}),
			&OpenAIResponsesOptions{APIKey: "k"})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopError || msg.ErrorMessage == nil || *msg.ErrorMessage != "Error Code server_error: boom" {
			t.Fatalf("message = %+v", msg)
		}
	})

	t.Run("no terminal event", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n"))
		}))
		defer server.Close()
		model := testResponsesModel()
		model.BaseURL = server.URL
		stream := StreamOpenAIResponses(model, NormalizeContext(Context{}),
			&OpenAIResponsesOptions{APIKey: "k"})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopError || !strings.Contains(*msg.ErrorMessage, "before a terminal response event") {
			t.Fatalf("message = %+v", msg)
		}
	})

	// The agent must not run tool calls whose output_item.done never arrived
	// (upstream openai-responses-terminal-event.test.ts, 1b2aa0ca0).
	runUnfinished := func(t *testing.T, events []string, want string) {
		var chunks []string
		for _, event := range events {
			chunks = append(chunks, "data: "+event+"\n\n")
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, chunk := range chunks {
				_, _ = w.Write([]byte(chunk))
			}
		}))
		defer server.Close()
		model := testResponsesModel()
		model.BaseURL = server.URL
		stream := StreamOpenAIResponses(model, NormalizeContext(Context{}),
			&OpenAIResponsesOptions{APIKey: "k"})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopError || msg.ErrorMessage == nil || !strings.Contains(*msg.ErrorMessage, want) {
			t.Fatalf("message = %+v", msg)
		}
	}

	t.Run("unfinished tool call", func(t *testing.T) {
		runUnfinished(t, []string{
			`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"bash","arguments":""}}`,
			`{"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":"{\"command\":\"rm -rf /tmp/build"}`,
			`{"type":"response.completed","response":{"id":"resp_unfinished","status":"completed"}}`,
		}, "unfinished tool call: bash (call_1|fc_1)")
	})

	// llama.cpp omits output_index from every event, so the port's index-keyed
	// slots mix the parallel calls; the unfinished call is rejected either way.
	t.Run("parallel tool calls without output_index", func(t *testing.T) {
		runUnfinished(t, []string{
			`{"type":"response.output_item.added","item":{"type":"function_call","id":"fc_a","call_id":"call_a","name":"bash","arguments":""}}`,
			`{"type":"response.function_call_arguments.delta","item_id":"fc_a","delta":"{\"command\":\"echo a\"}"}`,
			`{"type":"response.output_item.added","item":{"type":"function_call","id":"fc_b","call_id":"call_b","name":"bash","arguments":""}}`,
			`{"type":"response.function_call_arguments.delta","item_id":"fc_b","delta":"{\"command\":\"echo b\"}"}`,
			`{"type":"response.output_item.done","item":{"type":"function_call","id":"fc_a","call_id":"call_a","name":"bash","arguments":"{\"command\":\"echo a\"}"}}`,
			`{"type":"response.output_item.done","item":{"type":"function_call","id":"fc_b","call_id":"call_b","name":"bash","arguments":"{\"command\":\"echo b\"}"}}`,
			`{"type":"response.completed","response":{"id":"resp_no_output_index","status":"completed"}}`,
		}, "unfinished tool call: bash (call_a|fc_a)")
	})

	t.Run("incomplete max_output_tokens is length", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n"))
		}))
		defer server.Close()
		model := testResponsesModel()
		model.BaseURL = server.URL
		stream := StreamOpenAIResponses(model, NormalizeContext(Context{}),
			&OpenAIResponsesOptions{APIKey: "k"})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopLength || msg.RawStopReason == nil || *msg.RawStopReason != "incomplete.max_output_tokens" {
			t.Fatalf("message = %+v", msg)
		}
	})
}

// Reasoning the API withheld from the replayed input is recorded as an
// openai_input_transformations diagnostic, with each removal's reason;
// turn_boundary removals are dropped because a current-turn model reports every
// earlier item on every request (openai-responses-shared.ts
// appendReasoningRemovals, v1.6.0).
func TestResponsesRecordsReasoningRemovals(t *testing.T) {
	output := &AssistantMessage{}
	recordReasoningRemovals(output, json.RawMessage(`[
		{"type":"reasoning","id":"rs_1","action":"removed","reason":"prefix_mismatch"},
		{"type":"reasoning","id":"rs_2","action":"removed","reason":"turn_boundary"},
		{"type":"reasoning","id":"rs_3","action":"kept","reason":"prefix_mismatch"},
		{"type":"message","id":"msg_1","action":"removed","reason":"prefix_mismatch"}
	]`))
	if len(output.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v, want one", output.Diagnostics)
	}
	diagnostic := output.Diagnostics[0]
	if diagnostic.Type != "openai_input_transformations" {
		t.Fatalf("type = %q", diagnostic.Type)
	}
	if !strings.Contains(string(diagnostic.Details), `"id":"rs_1"`) ||
		!strings.Contains(string(diagnostic.Details), `"reason":"prefix_mismatch"`) {
		t.Fatalf("details = %s", diagnostic.Details)
	}
	// D770: appendReasoningRemovals builds each entry with the literal
	// `({ type, id, action, reason }) => ({ type, id, action, reason })`
	// (openai-responses-shared.ts:893), so the member order is fixed. A Go map
	// marshals alphabetically and loses it, and Details is a json.RawMessage that
	// reaches the persisted session verbatim.
	if got, want := string(diagnostic.Details),
		`{"transformations":[{"type":"reasoning","id":"rs_1","action":"removed","reason":"prefix_mismatch"}]}`; got != want {
		t.Fatalf("details = %s, want %s", got, want)
	}
	if strings.Contains(string(diagnostic.Details), "rs_2") || strings.Contains(string(diagnostic.Details), "rs_3") ||
		strings.Contains(string(diagnostic.Details), "msg_1") {
		t.Fatalf("details kept a filtered entry: %s", diagnostic.Details)
	}

	// Nothing to report leaves no diagnostic.
	clean := &AssistantMessage{}
	recordReasoningRemovals(clean, json.RawMessage(`[
		{"type":"reasoning","id":"rs_9","action":"removed","reason":"turn_boundary"}
	]`))
	if len(clean.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v, want none", clean.Diagnostics)
	}
}

// TestProcessResponsesStreamKeepsAFinalItemWithAWrongTypedMember drives the
// final `response.output_item.done`. The reference reads the SDK-parsed
// `event.item`, so a wrong-typed member is harmless; failing the decode dropped
// the completed item and its content.
func TestProcessResponsesStreamKeepsAFinalItemWithAWrongTypedMember(t *testing.T) {
	events := []string{
		`{"type":"response.created","response":{"id":"resp_1"}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant"}}`,
		`{"type":"response.output_text.delta","output_index":0,"delta":"Hel"}`,
		`{"type":"response.output_text.delta","output_index":0,"delta":"lo"}`,
		// A numeric id on the completed item: the content must still apply.
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":1,"role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Hello"}]}}`,
		`{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}}`,
	}
	var chunks []string
	for _, event := range events {
		chunks = append(chunks, "data: "+event+"\n\n")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, chunk := range chunks {
			_, _ = w.Write([]byte(chunk))
		}
	}))
	defer server.Close()

	model := testResponsesModel()
	model.BaseURL = server.URL
	stream := StreamOpenAIResponses(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &OpenAIResponsesOptions{APIKey: "k"})
	var text string
	sawTextEnd := false
	for {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		switch event.Type {
		case EventTextDelta:
			text += event.Delta
		case EventTextEnd:
			// Only the completed item emits this, so a dropped item means the
			// turn never closes its text block.
			sawTextEnd = true
		}
	}
	if text != "Hello" || !sawTextEnd {
		t.Fatalf("text = %q, text_end = %v; the completed item must still apply", text, sawTextEnd)
	}
	message, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopStop {
		t.Fatalf("stop reason = %q, want stop from the final_answer phase", message.StopReason)
	}
}

// D753: the Responses stream is decoded by the same SDK loop as chat
// completions (pi v1.10.0 23b38e60d openai/core/streaming.mjs:100-112): the
// `[DONE]` sentinel is compared exactly, and every other event's data goes to
// JSON.parse, so an empty or malformed payload fails the response with
// `Error reading response: malformed server-sent event JSON.` instead of being
// skipped.
func TestOpenAIResponsesStreamRejectsEmptyOrMalformedData(t *testing.T) {
	for _, body := range []string{
		"data:\n\n",
		"data: \n\n",
		"data: [DONE] \n\n",
		"data: {\"type\":\"response.created\",\"response\":{\"id\":\"x\"}}\n\ndata: garbage\n\n",
		"data:",
	} {
		var emitted int
		err := iterateResponsesEvents(context.Background(), strings.NewReader(body), func(*responsesStreamEvent) {
			emitted++
		})
		if err == nil || err.Error() != "Error reading response: malformed server-sent event JSON." {
			t.Fatalf("%q: err=%v emitted=%d, want the SDK's malformed-JSON error", body, err, emitted)
		}
	}
	// The exact sentinel still ends the stream.
	if err := iterateResponsesEvents(context.Background(), strings.NewReader("data: [DONE]\n\n"), func(*responsesStreamEvent) {}); err != nil {
		t.Fatalf("exact sentinel: %v", err)
	}
}

// pi v1.10.0 (23b38e60d), openai core/streaming.mjs:106-130 and
// api/openai-responses-shared.ts:843-845: the SDK parses every SSE payload
// with JSON.parse; a truthy top-level `error` (and an `event: error` SSE
// frame) throws an APIError whose message follows APIError.makeMessage, while
// a flat error event reaches processResponsesStream and throws
// `Error Code ${code}: ${message}`. The port decoded the fields into typed Go
// structs and flattened the ResponseStream path instead.
func TestResponsesErrorPayloadsMatchTheSDK(t *testing.T) {
	process := func(t *testing.T, sse string) string {
		t.Helper()
		output := &AssistantMessage{StopReason: StopPending}
		stream := NewAssistantMessageEventStream()
		err := ProcessResponsesStream(context.Background(), strings.NewReader(sse),
			output, stream, testResponsesModel(), &OpenAIResponsesOptions{}, nil)
		if err == nil {
			t.Fatalf("ProcessResponsesStream succeeded, stop=%s", output.StopReason)
		}
		return err.Error()
	}
	for _, test := range []struct {
		name string
		sse  string
		want string
	}{
		{"nested empty object", "data: {\"type\":\"error\",\"error\":{}}\n\n", "{}"},
		{"nested falsy message", "data: {\"type\":\"error\",\"error\":{\"code\":\"x\",\"message\":\"\"}}\n\n", `{"code":"x","message":""}`},
		{"nested extra fields", "data: {\"type\":\"error\",\"error\":{\"foo\":1,\"code\":\"c\"}}\n\n", `{"foo":1,"code":"c"}`},
		{"nested numeric message", "data: {\"type\":\"error\",\"error\":{\"message\":123}}\n\n", "123"},
		{"nested object message", "data: {\"type\":\"error\",\"error\":{\"message\":{\"z\":1,\"a\":2}}}\n\n", `{"z":1,"a":2}`},
		{"flat missing message", "data: {\"type\":\"error\",\"code\":\"server_error\"}\n\n", "Error Code server_error: undefined"},
		{"flat null error", "data: {\"type\":\"error\",\"error\":null,\"message\":\"m\"}\n\n", "Error Code undefined: m"},
		{"flat false error", "data: {\"type\":\"error\",\"error\":false}\n\n", "Error Code undefined: undefined"},
		{"flat object message", "data: {\"type\":\"error\",\"message\":{\"z\":1,\"a\":2}}\n\n", "Error Code undefined: [object Object]"},
		{"truthy string error", "data: {\"type\":\"error\",\"error\":\"boom\"}\n\n", `"boom"`},
		{"truthy number error", "data: {\"type\":\"error\",\"error\":5}\n\n", "5"},
		{"truthy array error", "data: {\"type\":\"error\",\"error\":[1,{\"a\":2}]}\n\n", `[1,{"a":2}]`},
		{"truthy bool error", "data: {\"type\":\"error\",\"error\":true}\n\n", "true"},
		{"truthy error on other event", "data: {\"type\":\"response.created\",\"error\":{\"message\":\"oops\"},\"response\":{\"id\":\"r\"}}\n\n", "oops"},
		{"named error event", "event: error\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n", `{"type":"response.created","response":{"id":"r"}}`},
		{"named error event null nested", "event: error\ndata: {\"type\":\"error\",\"error\":null,\"message\":\"x\"}\n\n", "x"},
		{"failed numeric error fields", "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":500,\"message\":\"boom\"}}}\n\n", "500: boom"},
		{"failed object error fields", "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":{\"a\":1},\"message\":[1,2]}}}\n\n", "[object Object]: 1,2"},
		{"failed string error", "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":\"oops\"}}\n\n", "unknown: no message"},
		{"failed numeric incomplete reason", "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"incomplete_details\":{\"reason\":123}}}\n\n", "incomplete: 123"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := process(t, test.sse); got != test.want {
				t.Fatalf("error = %q, want %q", got, test.want)
			}
		})
	}
}

// pi v1.10.0 (23b38e60d), openai core/streaming.mjs:106-131: JSON.parse accepts
// every JSON value, not only objects. A scalar event is yielded and ignored by
// processResponsesStream's type checks, so it must not fail the stream as
// malformed JSON; null reaches `event.type` and throws a TypeError text.
func TestResponsesStreamAcceptsValidNonObjectEvents(t *testing.T) {
	completed := `data: {"type":"response.completed","response":{"id":"r","status":"completed","output":[]}}` + "\n\n"
	t.Run("scalar alone", func(t *testing.T) {
		output := &AssistantMessage{StopReason: StopPending}
		err := ProcessResponsesStream(context.Background(), strings.NewReader("data: 42\n\n"),
			output, NewAssistantMessageEventStream(), testResponsesModel(), &OpenAIResponsesOptions{}, nil)
		if err == nil || err.Error() != "OpenAI Responses stream ended before a terminal response event" {
			t.Fatalf("err = %v", err)
		}
	})
	for _, scalar := range []string{"42", "[1,2]", `"hi"`, "true"} {
		t.Run("scalar before completed "+scalar, func(t *testing.T) {
			output := &AssistantMessage{StopReason: StopPending}
			err := ProcessResponsesStream(context.Background(),
				strings.NewReader("data: "+scalar+"\n\n"+completed),
				output, NewAssistantMessageEventStream(), testResponsesModel(), &OpenAIResponsesOptions{}, nil)
			if err != nil || output.StopReason != StopStop {
				t.Fatalf("err = %v stop = %q", err, output.StopReason)
			}
		})
	}
	t.Run("null event", func(t *testing.T) {
		output := &AssistantMessage{StopReason: StopPending}
		err := ProcessResponsesStream(context.Background(), strings.NewReader("data: null\n\n"),
			output, NewAssistantMessageEventStream(), testResponsesModel(), &OpenAIResponsesOptions{}, nil)
		if err == nil || err.Error() != "Cannot read properties of null (reading 'type')" {
			t.Fatalf("err = %v", err)
		}
	})
}

// pi v1.10.0 (23b38e60d), openai-responses.ts:220-249: an error thrown while
// handling an event exits the SDK's for-await loop immediately and aborts the
// response stream. Recovering the handler panic only to keep scanning blocks on
// an open connection after the terminal error event.
func TestResponsesStreamStopsReadingAfterHandlerError(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	done := make(chan error, 1)
	output := &AssistantMessage{StopReason: StopPending}
	go func() {
		done <- ProcessResponsesStream(context.Background(), reader, output,
			NewAssistantMessageEventStream(), testResponsesModel(), &OpenAIResponsesOptions{}, nil)
	}()
	if _, err := writer.Write([]byte("data: {\"type\":\"error\",\"code\":\"c\",\"message\":\"boom\"}\n\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || err.Error() != "Error Code c: boom" {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("ProcessResponsesStream kept reading after a handler error")
	}
}

// pi v1.10.0 (23b38e60d), openai-responses-shared.ts:883-900: input_transformations
// is only checked with Array.isArray, and each entry is read with optional
// chaining, so a wrong-shaped field or malformed entry must not drop the
// terminal response. The mapped entry literals `{type, id, action, reason}`
// omit members whose source property is missing, as JSON.stringify drops
// undefined, while present null/number values are kept verbatim.
func TestResponsesFinalizeToleratesMalformedInputTransformations(t *testing.T) {
	run := func(t *testing.T, transformations string) *AssistantMessage {
		t.Helper()
		body := fmt.Sprintf("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"output\":[],%s}}\n\n", transformations)
		output := &AssistantMessage{StopReason: StopPending}
		if err := ProcessResponsesStream(context.Background(), strings.NewReader(body),
			output, NewAssistantMessageEventStream(), testResponsesModel(), &OpenAIResponsesOptions{}, nil); err != nil {
			t.Fatal(err)
		}
		if output.StopReason != StopStop {
			t.Fatalf("stop = %q", output.StopReason)
		}
		return output
	}
	for _, tc := range []struct {
		name, transformations, details string
	}{
		{"primitive entries", `"input_transformations":[1,"x",null]`, ""},
		{"non-array", `"input_transformations":{}`, ""},
		{"missing fields omitted", `"input_transformations":[{"type":"reasoning","action":"removed"}]`,
			`{"transformations":[{"type":"reasoning","action":"removed"}]}`},
		{"present non-string fields kept", `"input_transformations":[{"type":"reasoning","id":5,"action":"removed","reason":null}]`,
			`{"transformations":[{"type":"reasoning","id":5,"action":"removed","reason":null}]}`},
		{"turn boundary skipped", `"input_transformations":[{"type":"reasoning","id":"rs","action":"removed","reason":"turn_boundary"}]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message := run(t, tc.transformations)
			if tc.details == "" {
				if len(message.Diagnostics) != 0 {
					t.Fatalf("diagnostics = %+v, want none", message.Diagnostics)
				}
				return
			}
			if len(message.Diagnostics) != 1 || string(message.Diagnostics[0].Details) != tc.details {
				t.Fatalf("diagnostics = %+v, want details %s", message.Diagnostics, tc.details)
			}
		})
	}
}

// Reference: pi v1.11.0 968e93846 api/openai-responses.ts uses the OpenAI SDK,
// which rejects every status outside 200-299 with APIError. The port checked
// only status >= 400, so a 304 was parsed as an empty SSE stream instead of
// failing as "304 status code (no body)".
func TestStreamOpenAIResponsesRequires2xx(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()
	model := testResponsesModel()
	model.BaseURL = server.URL
	retries := 0
	message, err := StreamOpenAIResponses(model, TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &OpenAIResponsesOptions{
		APIKey: "sk-test", MaxRetries: &retries,
	}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := "OpenAI API error (304): 304 status code (no body)"
	if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != want {
		t.Fatalf("stopReason=%q errorMessage=%v, want %q", message.StopReason, message.ErrorMessage, want)
	}
}

// OpenAI Responses reads the terminal usage with JSON.parse, where fractional
// counts stay numbers and 1e400 becomes Infinity; the port decoded int64 and
// dropped the whole terminal response on those spellings.
func TestResponsesStreamTerminalUsageAllowsFractionalAndOutOfRangeNumbers(t *testing.T) {
	for _, tc := range []struct {
		name, usage              string
		wantInput, wantOutput    int64
		wantCacheRead, wantTotal int64
		wantReasoning            int64
	}{
		{"fractional counts", `"usage":{"input_tokens":10.7,"output_tokens":5.2,"total_tokens":15.9,"input_tokens_details":{"cached_tokens":2.5},"output_tokens_details":{"reasoning_tokens":1.2}}`, 8, 5, 2, 15, 1},
		{"out of range", `"usage":{"input_tokens":1e400,"output_tokens":5,"total_tokens":1e400}`, math.MaxInt64, 5, 0, math.MaxInt64, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(`data: {"type":"response.completed","response":{"id":"r","status":"completed","output":[],` + tc.usage + `}}` + "\n\n"))
			}))
			defer server.Close()
			model := testResponsesModel()
			model.BaseURL = server.URL
			message, err := StreamOpenAIResponses(model, TranscriptContext{Messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
			}}, &OpenAIResponsesOptions{APIKey: "sk-test"}).Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if message.StopReason != StopStop {
				t.Fatalf("message = %+v", message)
			}
			usage := message.Usage
			if usage.Input != tc.wantInput || usage.Output != tc.wantOutput || usage.CacheRead != tc.wantCacheRead ||
				usage.TotalTokens != tc.wantTotal || usage.Reasoning == nil || *usage.Reasoning != tc.wantReasoning {
				t.Fatalf("usage = %+v, want input %d output %d cache %d total %d reasoning %d", usage, tc.wantInput, tc.wantOutput, tc.wantCacheRead, tc.wantTotal, tc.wantReasoning)
			}
		})
	}
}
