package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

func testOpenAIModel() *Model {
	return &Model{
		ID: "gpt-5", Name: "GPT-5", API: APIOpenAICompletions, Provider: "openai",
		BaseURL: "https://api.openai.com/v1", Reasoning: true, Input: []string{"text", "image"},
		Cost:          ModelCost{ModelCostRates: ModelCostRates{Input: 1.25, Output: 10, CacheRead: 0.125, CacheWrite: 0}},
		ContextWindow: 400000, MaxTokens: 128000,
	}
}

func TestStreamOpenAICompletionsTextAndToolFlow(t *testing.T) {
	var chunks []string
	chunkJSON := func(s string) string {
		return "data: " + s + "\n\n"
	}
	chunks = append(chunks,
		chunkJSON(`{"id":"chatcmpl-1","model":"gpt-5","choices":[{"index":0,"delta":{"role":"assistant","content":"He"},"finish_reason":null}]}`),
		chunkJSON(`{"id":"chatcmpl-1","model":"gpt-5","choices":[{"index":0,"delta":{"content":"llo"},"finish_reason":null}]}`),
		chunkJSON(`{"id":"chatcmpl-1","model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash","arguments":""}}]},"finish_reason":null}]}`),
		chunkJSON(`{"id":"chatcmpl-1","model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"cmd\":"}}]},"finish_reason":null}]}`),
		chunkJSON(`{"id":"chatcmpl-1","model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ls\"}"}}]},"finish_reason":null}]}`),
		chunkJSON(`{"id":"chatcmpl-1","model":"gpt-5","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`),
		"data: [DONE]\n\n",
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range chunks {
			_, _ = w.Write([]byte(c))
		}
	}))
	defer server.Close()

	model := testOpenAIModel()
	model.BaseURL = server.URL
	var providerEventCount int
	stream := StreamOpenAICompletions(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &OpenAICompletionsOptions{
		APIKey: "k",
		OnProviderStreamEvent: func(data json.RawMessage, eventModel *Model) {
			if eventModel != model || !json.Valid(data) {
				t.Errorf("provider callback data/model = %s/%p", data, eventModel)
			}
			providerEventCount++
		}})

	var types []string
	var text string
	var finalCall *ToolCall
	for {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		types = append(types, event.Type)
		if event.Type == EventTextDelta {
			text += event.Delta
		}
		if event.Type == EventToolcallEnd {
			finalCall = event.ToolCall
		}
	}
	if text != "Hello" {
		t.Fatalf("text = %q", text)
	}
	if finalCall == nil || finalCall.ID != "call_1" || finalCall.Name != "bash" || string(finalCall.Arguments) != `{"cmd":"ls"}` {
		t.Fatalf("toolCall = %+v", finalCall)
	}
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if msg.StopReason != StopToolUse || msg.ResponseID == nil || *msg.ResponseID != "chatcmpl-1" {
		t.Fatalf("message stopReason=%s responseId=%v", msg.StopReason, msg.ResponseID)
	}
	if msg.Usage.Input != 10 || msg.Usage.Output != 5 || msg.Usage.TotalTokens != 15 {
		t.Fatalf("usage = %+v", msg.Usage)
	}
	if providerEventCount != 6 {
		t.Fatalf("provider callback count = %d; want 6", providerEventCount)
	}
	// Ends with text_end and toolcall_end finishing blocks.
	if types[len(types)-1] != EventDone {
		t.Fatalf("last = %s", types[len(types)-1])
	}
}

// Mirrors streamed content accumulation in
// packages/ai/src/api/openai-completions.ts.
func TestStreamOpenAICompletionsTextDeltasAllocateLinearly(t *testing.T) {
	const chunksCount = 512
	delta := strings.Repeat("x", 128)
	chunks := make([]string, 0, chunksCount+2)
	for range chunksCount {
		chunks = append(chunks, "data: {\"choices\":[{\"delta\":{\"content\":\""+delta+"\"},\"finish_reason\":null}]}\n\n")
	}
	chunks = append(chunks, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n", "data: [DONE]\n\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, chunk := range chunks {
			_, _ = w.Write([]byte(chunk))
		}
	}))
	defer server.Close()

	model := testOpenAIModel()
	model.BaseURL = server.URL
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	message, err := StreamOpenAICompletions(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{
		APIKey: "k",
	}).Result(context.Background())
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("stream result: %v", err)
	}
	want := strings.Repeat(delta, chunksCount)
	if len(message.Content) != 1 {
		t.Fatalf("content = %+v, want one block", message.Content)
	}
	if text, ok := message.Content[0].(TextContent); !ok || text.Text != want {
		t.Fatalf("text = %T length %d, want %d bytes", message.Content[0], len(text.Text), len(want))
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("streaming %d bytes of OpenAI Completions text allocated %d bytes", len(want), allocated)
	// The race detector adds allocator overhead here; keep headroom above it
	// while staying below the repeated-prefix implementation's copy cost.
	if allocated > uint64(len(want))*128 {
		t.Fatalf("streaming %d bytes allocated %d bytes, want less than %d", len(want), allocated, len(want)*128)
	}
}

func TestStreamOpenAICompletionsReasoningFieldsAndDetails(t *testing.T) {
	chunks := []string{
		"data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"think\"},\"finish_reason\":null}]}",
		"data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_details\":[{\"type\":\"reasoning.text\",\"text\":\" more\"}]},\"finish_reason\":null}]}",
		"data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}",
		"data: [DONE]",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, c := range chunks {
			_, _ = w.Write([]byte(c + "\n\n"))
		}
	}))
	defer server.Close()

	model := testOpenAIModel()
	model.BaseURL = server.URL
	stream := StreamOpenAICompletions(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &OpenAICompletionsOptions{APIKey: "k"})
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The reasoning_content delta created a thinking block; reasoning_details
	// appended to it and serialize into the thinking signature at end.
	var found bool
	for _, block := range msg.Content {
		if tc, ok := block.(ThinkingContent); ok {
			found = true
			if tc.Thinking != "think" {
				t.Fatalf("thinking = %q", tc.Thinking)
			}
			if tc.ThinkingSignature == nil || !strings.Contains(*tc.ThinkingSignature, "reasoning.text") {
				t.Fatalf("signature = %v", tc.ThinkingSignature)
			}
		}
	}
	if !found {
		t.Fatalf("no thinking block: %+v", msg.Content)
	}
}

// A proxy such as LiteLLM can aggregate reasoning and the answer into one
// chunk; the thinking block must still precede the text block (#10926).
func TestStreamOpenAICompletionsReasoningPrecedesTextInOneChunk(t *testing.T) {
	chunks := []string{
		"data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"think\",\"content\":\"answer\"},\"finish_reason\":null}]}",
		"data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}",
		"data: [DONE]",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, c := range chunks {
			_, _ = w.Write([]byte(c + "\n\n"))
		}
	}))
	defer server.Close()

	model := testOpenAIModel()
	model.BaseURL = server.URL
	stream := StreamOpenAICompletions(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &OpenAICompletionsOptions{APIKey: "k"})
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.Content) != 2 {
		t.Fatalf("content = %+v", msg.Content)
	}
	if thinking, ok := msg.Content[0].(ThinkingContent); !ok || thinking.Thinking != "think" {
		t.Fatalf("content[0] = %#v", msg.Content[0])
	}
	if text, ok := msg.Content[1].(TextContent); !ok || text.Text != "answer" {
		t.Fatalf("content[1] = %#v", msg.Content[1])
	}
}

// A finished call whose complete arguments text is malformed keeps no parsed
// prefix; validation reports the raw text (#10944).
func TestStreamOpenAICompletionsMalformedFinalArguments(t *testing.T) {
	chunks := []string{
		`data: {"id":"c","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash","arguments":"{\"cmd\":"}}]},"finish_reason":null}]}`,
		`data: {"id":"c","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`data: [DONE]`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, c := range chunks {
			_, _ = w.Write([]byte(c + "\n\n"))
		}
	}))
	defer server.Close()

	model := testOpenAIModel()
	model.BaseURL = server.URL
	stream := StreamOpenAICompletions(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &OpenAICompletionsOptions{APIKey: "k"})
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.Content) != 1 {
		t.Fatalf("content = %+v", msg.Content)
	}
	call, ok := msg.Content[0].(ToolCall)
	if !ok {
		t.Fatalf("content[0] = %#v", msg.Content[0])
	}
	if string(call.Arguments) != `{}` {
		t.Fatalf("arguments = %s; want {}", call.Arguments)
	}
	if !strings.Contains(call.ArgumentsError, "Received arguments:") {
		t.Fatalf("argumentsError = %q", call.ArgumentsError)
	}
}

func TestStreamOpenAICompletionsErrorsAndFinishFallback(t *testing.T) {
	t.Run("missing key", func(t *testing.T) {
		model := testOpenAIModel()
		bomHeader := "\uFEFF"
		stream := StreamOpenAICompletionsSimple(model, NormalizeContext(Context{}), &SimpleStreamOptions{
			Headers: ProviderHeaders{"Authorization": &bomHeader},
		})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopError || *msg.ErrorMessage != "No API key for provider: openai" {
			t.Fatalf("message = %+v", msg)
		}
	})

	t.Run("finish_reason content_filter", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"content_filter\"}]}\n\ndata: [DONE]\n\n"))
		}))
		defer server.Close()
		model := testOpenAIModel()
		model.BaseURL = server.URL
		stream := StreamOpenAICompletions(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{APIKey: "k"})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopError || *msg.ErrorMessage != "Provider finish_reason: content_filter" {
			t.Fatalf("message = %+v", msg)
		}
	})

	// pi v1.10.0 (23b38e60d) api/openai-completions.ts:486 checks
	// `if (choice.finish_reason)`, so the literal string "null" is a truthy
	// unknown finish reason; the port treated it as absent.
	t.Run("finish_reason literal null string", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"null\"}]}\n\ndata: [DONE]\n\n"))
		}))
		defer server.Close()
		model := testOpenAIModel()
		model.BaseURL = server.URL
		stream := StreamOpenAICompletions(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{APIKey: "k"})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopError || msg.ErrorMessage == nil || *msg.ErrorMessage != "Provider finish_reason: null" {
			t.Fatalf("message = %+v", msg)
		}
		if msg.RawStopReason == nil || *msg.RawStopReason != "null" {
			t.Fatalf("rawStopReason = %v, want null", msg.RawStopReason)
		}
	})

	t.Run("no finish reason with supportsFinishReason errors", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[]}\n\n"))
		}))
		defer server.Close()
		model := testOpenAIModel()
		model.BaseURL = server.URL
		stream := StreamOpenAICompletions(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{APIKey: "k"})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopError || *msg.ErrorMessage != "Stream ended without finish_reason" {
			t.Fatalf("message = %+v", msg)
		}
	})

	t.Run("no finish reason without supportsFinishReason infers stop", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n"))
		}))
		defer server.Close()
		model := testOpenAIModel()
		model.BaseURL = server.URL
		model.Compat = &ModelCompat{OpenAICompletions: &OpenAICompletionsCompat{SupportsFinishReason: new(false)}}
		stream := StreamOpenAICompletions(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{APIKey: "k"})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopStop {
			t.Fatalf("stopReason = %s", msg.StopReason)
		}
	})
}

// Upstream api/openai-completions.ts ensureToolCallBlock (v1.5.0) only adds a
// later id on the same stream index as another lookup key; the block keeps
// the id it started with.
func TestStreamOpenAICompletionsToolCallKeepsFirstID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range []string{
			`{"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"run"}}]}}]}`,
			`{"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_2","function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
		} {
			_, _ = w.Write([]byte("data: " + c + "\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()
	model := testOpenAIModel()
	model.BaseURL = server.URL
	result, err := StreamOpenAICompletions(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &OpenAICompletionsOptions{APIKey: "k"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 1 {
		t.Fatalf("content = %+v", result.Content)
	}
	if call := result.Content[0].(ToolCall); call.ID != "call_1" {
		t.Fatalf("tool call id = %q, want call_1", call.ID)
	}
}

// Upstream builds Copilot's per-request headers inside stream()
// (packages/ai/src/api/openai-completions.ts createClient): X-Initiator marks
// the request user- or agent-initiated, Openai-Intent is always sent, and
// Copilot-Vision-Request is added when the transcript carries images. The port
// only applied them on the responses path.
func TestStreamOpenAICompletionsCopilotDynamicHeaders(t *testing.T) {
	chunks := "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	tests := []struct {
		name          string
		messages      []Message
		wantInitiator string
		wantVision    string
	}{
		{
			name: "agent initiated",
			messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
				&AssistantMessage{Content: []Content{TextContent{Text: "hello"}}, Timestamp: 2},
			},
			wantInitiator: "agent",
		},
		{
			name: "user initiated with image",
			messages: []Message{
				&UserMessage{Content: StringOrBlocks{Blocks: []Content{
					TextContent{Text: "look"},
					ImageContent{MimeType: "image/png", Data: "AAAA"},
				}}, Timestamp: 1},
			},
			wantInitiator: "user",
			wantVision:    "true",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := map[string]string{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for _, name := range []string{"X-Initiator", "Openai-Intent", "Copilot-Vision-Request"} {
					got[name] = r.Header.Get(name)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(chunks))
			}))
			defer server.Close()

			model := testOpenAIModel()
			model.Provider = "github-copilot"
			model.BaseURL = server.URL
			stream := StreamOpenAICompletions(model, NormalizeContext(Context{Messages: tt.messages}),
				&OpenAICompletionsOptions{APIKey: "copilot-token"})
			for {
				if _, ok := stream.Next(context.Background()); !ok {
					break
				}
			}
			msg, err := stream.Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if msg.StopReason != StopStop {
				t.Fatalf("stopReason = %s", msg.StopReason)
			}
			if got["X-Initiator"] != tt.wantInitiator {
				t.Fatalf("X-Initiator = %q, want %q", got["X-Initiator"], tt.wantInitiator)
			}
			if got["Openai-Intent"] != "conversation-edits" {
				t.Fatalf("Openai-Intent = %q, want conversation-edits", got["Openai-Intent"])
			}
			if got["Copilot-Vision-Request"] != tt.wantVision {
				t.Fatalf("Copilot-Vision-Request = %q, want %q", got["Copilot-Vision-Request"], tt.wantVision)
			}
		})
	}
}

// pi v1.5.2 (b4afdddf) api/openai-completions.ts runs the request hooks inside a
// try/catch that reports `error instanceof Error ? error.message : String(error)`.
// The port recovered the panic and formatted it with %v, so a hook that panics
// with an object reported Go syntax instead of "[object Object]".
func TestStreamOpenAICompletionsPayloadHookPanicRendersLikeJavaScript(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	model := testOpenAIModel()
	model.BaseURL = server.URL
	stream := StreamOpenAICompletions(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &OpenAICompletionsOptions{
		APIKey: "k",
		OnPayload: func(json.RawMessage, *Model) json.RawMessage {
			panic(map[string]any{"reason": "bad"})
		},
	})
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if msg.ErrorMessage == nil || !strings.Contains(*msg.ErrorMessage, "[object Object]") {
		t.Fatalf("stream error message = %v, want it to contain %q", msg.ErrorMessage, "[object Object]")
	}
}

// TestOpenAIChunkKeepsItsDeltaOnAWrongTypedSibling covers a streamed chunk. The
// reference skips only a chunk that is not an object (`typeof chunk !==
// "object"`); the SDK has already parsed it, so a wrong-typed member such as a
// numeric `model` is present and harmless. Decoding into the typed struct failed
// the whole chunk and lost its delta content. An array reports false here where
// the reference proceeds: `typeof [] === "object"`, but reading `id` and
// `choices` off an array yields nothing, so both contribute nothing to the
// stream.
func TestOpenAIChunkKeepsItsDeltaOnAWrongTypedSibling(t *testing.T) {
	for _, testCase := range []struct {
		name string
		wire string
		ok   bool
		text string
	}{
		{"well formed", `{"id":"1","choices":[{"delta":{"content":"hi"}}]}`, true, "hi"},
		{"numeric id", `{"id":1,"choices":[{"delta":{"content":"hi"}}]}`, true, "hi"},
		{"numeric model", `{"id":"1","model":2,"choices":[{"delta":{"content":"hi"}}]}`, true, "hi"},
		{"numeric finish_reason", `{"id":"1","choices":[{"finish_reason":2,"delta":{"content":"hi"}}]}`, true, "hi"},
		{"not an object", `[1,2]`, false, ""},
		{"null", `null`, false, ""},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var chunk openaiChunk
			if got := decodeMembersTolerant(json.RawMessage(testCase.wire), &chunk); got != testCase.ok {
				t.Fatalf("ok = %v, want %v", got, testCase.ok)
			}
			text := ""
			if len(chunk.Choices) > 0 && chunk.Choices[0].Delta.Content != nil {
				text = *chunk.Choices[0].Delta.Content
			}
			if text != testCase.text {
				t.Fatalf("content = %q, want %q", text, testCase.text)
			}
		})
	}
}

// TestStreamOpenAICompletionsKeepsAChunkWithAWrongTypedMember drives a chunk
// carrying a numeric `model` through the real stream. The reference skips only a
// chunk that is not an object, so the SDK-parsed value is harmless and its delta
// still applies; the typed decode failed the chunk and lost the text.
func TestStreamOpenAICompletionsKeepsAChunkWithAWrongTypedMember(t *testing.T) {
	chunks := []string{
		"data: " + `{"id":"c","model":"gpt-5","choices":[{"index":0,"delta":{"content":"He"}}]}` + "\n\n",
		"data: " + `{"id":"c","model":2,"choices":[{"index":0,"delta":{"content":"llo"}}]}` + "\n\n",
		"data: " + `{"id":"c","model":"gpt-5","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n",
		"data:",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range chunks {
			_, _ = w.Write([]byte(c))
		}
	}))
	defer server.Close()

	model := testOpenAIModel()
	model.BaseURL = server.URL
	stream := StreamOpenAICompletions(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &OpenAICompletionsOptions{APIKey: "k"})
	var text string
	for {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		if event.Type == EventTextDelta {
			text += event.Delta
		}
	}
	if text != "Hello" {
		t.Fatalf("text = %q, want the delta from the chunk with the numeric model", text)
	}
}

// TestStreamOpenAICompletionsOpenRouterNativeFinishReason pins D786. OpenRouter
// reports Gemini's transient MALFORMED_RESPONSE as finish_reason "stop" once
// reasoning has already streamed, keeping the real reason in
// native_finish_reason. Pier ignored that member, so the turn ended quietly with
// only a thinking block and nothing retried (pi v1.8.0 9b911b409 and 4bd98dd63,
// utils/openrouter-finish-reason.ts).
//
// The retry is narrowed to malformed_response: other empty stops (SAFETY, OTHER,
// insufficient_system_resource) are real refusals and must stay a plain stop, and
// a plain stop is retried by nothing.
func TestStreamOpenAICompletionsOpenRouterNativeFinishReason(t *testing.T) {
	run := func(native string, reasoningOnly bool) *AssistantMessage {
		t.Helper()
		events := []string{
			"data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning\":\"think\"}}]}\n\n",
			"data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\",\"native_finish_reason\":\"" + native + "\"}]}\n\n",
			"data: [DONE]\n\n",
		}
		if !reasoningOnly {
			events[0] = "data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"visible\"}}]}\n\n"
		}
		server := sseServer(t, events, nil)
		defer server.Close()
		model := testOpenAIModel()
		model.Provider = "openrouter"
		model.BaseURL = server.URL + "/v1"
		stream := StreamOpenAICompletions(model, NormalizeContext(Context{
			Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
		}), &OpenAICompletionsOptions{APIKey: "k"})
		for {
			if _, ok := stream.Next(context.Background()); !ok {
				break
			}
		}
		message, err := stream.Result(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return message
	}

	// Reasoning only, no visible output: a retryable error, and the retry pattern
	// recognises it.
	for _, native := range []string{"MALFORMED_RESPONSE", "malformed_response"} {
		message := run(native, true)
		if message.StopReason != StopError {
			t.Fatalf("%s: stop reason = %s, want error", native, message.StopReason)
		}
		if message.ErrorMessage == nil || *message.ErrorMessage != "OpenRouter returned an empty response (native_finish_reason: "+native+")" {
			t.Fatalf("%s: error = %v", native, message.ErrorMessage)
		}
		if !IsRetryableAssistantError(message) {
			t.Fatalf("%s: %q is not retryable", native, *message.ErrorMessage)
		}
		// The native reason is recorded for diagnostics.
		if message.RawStopReason == nil || *message.RawStopReason != "stop."+native {
			t.Fatalf("%s: raw stop reason = %v", native, message.RawStopReason)
		}
	}

	// Other native reasons stay a quiet stop: they are real refusals, not failures.
	for _, native := range []string{"SAFETY", "OTHER", "STOP", "end_turn"} {
		message := run(native, true)
		if message.StopReason != StopStop {
			t.Fatalf("%s: stop reason = %s, want stop", native, message.StopReason)
		}
		if message.ErrorMessage != nil {
			t.Fatalf("%s: error = %v, want none", native, message.ErrorMessage)
		}
		if message.RawStopReason == nil || *message.RawStopReason != "stop."+native {
			t.Fatalf("%s: raw stop reason = %v", native, message.RawStopReason)
		}
	}

	// Visible output means the turn was not empty, so nothing is flagged.
	message := run("MALFORMED_RESPONSE", false)
	if message.StopReason != StopStop {
		t.Fatalf("visible output: stop reason = %s, want stop", message.StopReason)
	}
}

// TestFlagOpenRouterEmptyStopLowercasesLikeJS pins D814: the reference compares
// with `nativeReason.toLowerCase() !== "malformed_response"`
// (utils/openrouter-finish-reason.ts:53, v1.8.0), not with a case-insensitive
// equality. Go's strings.EqualFold folds U+017F (LATIN SMALL LETTER LONG S) onto
// "s", while JavaScript's toLowerCase leaves it alone, so pier flagged
// "malformed_re\u017Fponse" as OpenRouter's transient failure and retried a stop
// the reference keeps.
// pi v1.10.0 (23b38e60d) api/openai-completions.ts:502-590 reads each delta
// member through runtime checks: a wrong-typed reasoning field, opaque value
// or reasoning_details container is ignored, while content and tool_calls in
// the same delta are still processed. The custom Go delta decoder failed the
// whole delta on any wrong-typed member and lost its content and tool calls.
func TestStreamOpenAICompletionsTolerantDeltaFields(t *testing.T) {
	cases := []struct {
		name      string
		events    []string
		wantStop  StopReason
		wantText  string
		wantCalls int
	}{
		{
			name: "numeric reasoning_content keeps content",
			events: []string{
				`data: {"id":"1","choices":[{"index":0,"delta":{"content":"hi","reasoning_content":5}}]}` + "\n\n",
				`data: {"id":"1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n",
				"data: [DONE]\n\n",
			},
			wantStop: StopStop, wantText: "hi",
		},
		{
			name: "numeric reasoning_opaque keeps content",
			events: []string{
				`data: {"id":"1","choices":[{"index":0,"delta":{"content":"ok","reasoning_opaque":123}}]}` + "\n\n",
				`data: {"id":"1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n",
				"data: [DONE]\n\n",
			},
			wantStop: StopStop, wantText: "ok",
		},
		{
			name: "object reasoning_details keeps content",
			events: []string{
				`data: {"id":"1","choices":[{"index":0,"delta":{"content":"ok","reasoning_details":{}}}]}` + "\n\n",
				`data: {"id":"1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n",
				"data: [DONE]\n\n",
			},
			wantStop: StopStop, wantText: "ok",
		},
		{
			name: "numeric content keeps tool call",
			events: []string{
				`data: {"id":"1","choices":[{"index":0,"delta":{"content":5,"tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash","arguments":"{}"}}]}}]}` + "\n\n",
				`data: {"id":"1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n",
				"data: [DONE]\n\n",
			},
			wantStop: StopToolUse, wantCalls: 1,
		},
		{
			name: "primitive delta still processes finish_reason",
			events: []string{
				`data: {"id":"1","choices":[{"index":0,"delta":"oops","finish_reason":"stop"}]}` + "\n\n",
				"data: [DONE]\n\n",
			},
			wantStop: StopStop,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := sseServer(t, tc.events, nil)
			defer server.Close()
			model := testOpenAIModel()
			model.BaseURL = server.URL + "/v1"
			message, err := StreamOpenAICompletions(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{APIKey: "k"}).Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if message.StopReason != tc.wantStop {
				t.Fatalf("stopReason = %s, want %s (error=%v)", message.StopReason, tc.wantStop, message.ErrorMessage)
			}
			text, calls := "", 0
			for _, block := range message.Content {
				switch b := block.(type) {
				case TextContent:
					text += b.Text
				case ToolCall:
					calls++
					if b.Name != "bash" || string(b.Arguments) != "{}" {
						t.Fatalf("toolCall = %+v", b)
					}
				}
			}
			if text != tc.wantText || calls != tc.wantCalls {
				t.Fatalf("text=%q calls=%d, want text=%q calls=%d", text, calls, tc.wantText, tc.wantCalls)
			}
		})
	}
}

// pi v1.10.0 (23b38e60d) api/openai-completions.ts:628-643 formats an HTTP
// ProviderError with status/body ("500: <error object>") and then reads
// (error as any)?.error?.metadata?.raw from the SDK APIError, appending its
// JavaScript String coercion when truthy and not already in the message. The
// port probed the provider error body for a wrapped `error` object with a
// strict string raw member, so it never appended an object or other non-string
// raw value and missed raw strings whose escaped form is not the raw string.
func TestStreamOpenAICompletionsHTTPErrorMetadataMatchesJS(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			"object raw",
			`{"error":{"message":"boom","metadata":{"raw":{"a":1}}}}`,
			"500: {\"message\":\"boom\",\"metadata\":{\"raw\":{\"a\":1}}}\n[object Object]",
		},
		{
			"array object raw",
			`{"error":{"message":"boom","metadata":{"raw":[{"a":1}]}}}`,
			"500: {\"message\":\"boom\",\"metadata\":{\"raw\":[{\"a\":1}]}}\n[object Object]",
		},
		{
			"array string null raw",
			`{"error":{"message":"boom","metadata":{"raw":["x",null]}}}`,
			"500: {\"message\":\"boom\",\"metadata\":{\"raw\":[\"x\",null]}}\nx,",
		},
		{
			"newline string raw",
			`{"error":{"message":"boom","metadata":{"raw":"a\nb"}}}`,
			"500: {\"message\":\"boom\",\"metadata\":{\"raw\":\"a\\nb\"}}\na\nb",
		},
		{
			"non-object metadata",
			`{"error":{"message":"boom","metadata":"text"}}`,
			"500: {\"message\":\"boom\",\"metadata\":\"text\"}",
		},
		{
			"number raw already present",
			`{"error":{"message":"boom","metadata":{"raw":123}}}`,
			"500: {\"message\":\"boom\",\"metadata\":{\"raw\":123}}",
		},
		{
			"true raw already present",
			`{"error":{"message":"boom","metadata":{"raw":true}}}`,
			"500: {\"message\":\"boom\",\"metadata\":{\"raw\":true}}",
		},
		{
			"null raw",
			`{"error":{"message":"boom","metadata":{"raw":null}}}`,
			"500: {\"message\":\"boom\",\"metadata\":{\"raw\":null}}",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			model := testOpenAIModel()
			model.BaseURL = server.URL + "/v1"
			message, err := StreamOpenAICompletions(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{APIKey: "k"}).Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != tc.want {
				t.Fatalf("stopReason=%s error=%v, want %q", message.StopReason, message.ErrorMessage, tc.want)
			}
		})
	}
}

// pi v1.10.0 (23b38e60d) api/openai-completions.ts:439-443 calls
// onProviderStreamEvent before its `if (!chunk || typeof chunk !== "object")
// continue` guard, and the OpenAI SDK yields every parsed JSON value except a
// chunk carrying a truthy error (which throws before yielding). The port
// skipped primitive and array chunks before invoking the hook.
func TestStreamOpenAICompletionsReportsEveryYieldedChunkToProviderHook(t *testing.T) {
	t.Run("non-object JSON values reach the hook", func(t *testing.T) {
		server := sseServer(t, []string{
			"data: 42\n\n",
			"data: null\n\n",
			"data: true\n\n",
			"data: false\n\n",
			"data: 0\n\n",
			"data: \"\"\n\n",
			"data: [1,2]\n\n",
			"data: \"hi\"\n\n",
			"data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"},\"finish_reason\":\"stop\"}]}\n\n",
			"data: [DONE]\n\n",
		}, nil)
		defer server.Close()
		var seen []string
		model := testOpenAIModel()
		model.BaseURL = server.URL + "/v1"
		message, err := StreamOpenAICompletions(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{
			APIKey: "k",
			OnProviderStreamEvent: func(data json.RawMessage, eventModel *Model) {
				if eventModel != model {
					t.Errorf("hook model = %p, want %p", eventModel, model)
				}
				seen = append(seen, string(data))
			},
		}).Result(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if message.StopReason != StopStop {
			t.Fatalf("stopReason = %s", message.StopReason)
		}
		want := []string{"42", "null", "true", "false", "0", `""`, "[1,2]", `"hi"`,
			`{"id":"1","choices":[{"index":0,"delta":{"content":"x"},"finish_reason":"stop"}]}`}
		if strings.Join(seen, "|") != strings.Join(want, "|") {
			t.Fatalf("hook saw %q, want %q", seen, want)
		}
	})

	t.Run("error chunk throws before the hook", func(t *testing.T) {
		server := sseServer(t, []string{"data: {\"error\":{\"message\":\"boom\"}}\n\n"}, nil)
		defer server.Close()
		calls := 0
		model := testOpenAIModel()
		model.BaseURL = server.URL + "/v1"
		message, err := StreamOpenAICompletions(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{
			APIKey:                "k",
			OnProviderStreamEvent: func(json.RawMessage, *Model) { calls++ },
		}).Result(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if calls != 0 || message.StopReason != StopError {
			t.Fatalf("calls=%d stopReason=%s", calls, message.StopReason)
		}
	})
}

// pi v1.10.0 (23b38e60d) openai/core/error.js APIError.makeMessage builds the
// streamed error text (error.message when truthy, else JSON.stringify(error)),
// and api/openai-completions.ts:637-643 appends
// String(error.error.metadata.raw) via JavaScript truthiness and template
// coercion. The port decoded metadata into strict Go string fields and dropped
// the message whenever metadata was another type.
func TestOpenAIStreamErrorMessageMatchesJS(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"message string", `{"message":"boom","metadata":{"raw":123}}`, "boom\n123"},
		{"non-object metadata", `{"message":"boom","metadata":"text"}`, "boom"},
		{"object raw", `{"message":"boom","metadata":{"raw":{"a":1}}}`, "boom\n[object Object]"},
		{"array raw", `{"message":"boom","metadata":{"raw":["x",null]}}`, "boom\nx,"},
		{"boolean raw", `{"message":"boom","metadata":{"raw":true}}`, "boom\ntrue"},
		{"zero raw", `{"message":"boom","metadata":{"raw":0}}`, "boom"},
		{"empty raw", `{"message":"boom","metadata":{"raw":""}}`, "boom"},
		{"null raw", `{"message":"boom","metadata":{"raw":null}}`, "boom"},
		{"duplicate raw", `{"message":"raw already","metadata":{"raw":"raw"}}`, "raw already"},
		{"message number", `{"message":123}`, "123"},
		{"message object", `{"message":{"x":1}}`, `{"x":1}`},
		{"message object integer keys", `{"message":{"2":"b","1":"a"}}`, `{"1":"a","2":"b"}`},
		{"error object fallback", `{"x":1}`, `{"x":1}`},
		{"error string", `"oops"`, `"oops"`},
		{"error number", `5`, "5"},
		{"error boolean", `true`, "true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := openAIStreamErrorMessage(json.RawMessage(tc.raw)); got != tc.want {
				t.Fatalf("openAIStreamErrorMessage(%s) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

// pi v1.10.0 (23b38e60d) api/openai-completions.ts reads native_finish_reason
// only when isOpenRouterModel(model), keeps the last value across chunks, and
// passes that stored value (not just the finishing chunk's) to
// applyOpenRouterNativeFinishReason (lines 465-480, 488-499). The port read the
// field for every provider and applied only a value on the finish_reason chunk.
func TestStreamOpenAICompletionsNativeFinishReasonOnlyForOpenRouter(t *testing.T) {
	run := func(provider string, events []string) *AssistantMessage {
		t.Helper()
		server := sseServer(t, events, nil)
		defer server.Close()
		model := testOpenAIModel()
		model.Provider = provider
		model.BaseURL = server.URL + "/v1"
		stream := StreamOpenAICompletions(model, NormalizeContext(Context{
			Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
		}), &OpenAICompletionsOptions{APIKey: "k"})
		for {
			if _, ok := stream.Next(context.Background()); !ok {
				break
			}
		}
		message, err := stream.Result(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return message
	}

	t.Run("non-OpenRouter ignores native_finish_reason", func(t *testing.T) {
		message := run("openai", []string{
			"data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning\":\"think\"}}]}\n\n",
			"data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\",\"native_finish_reason\":\"MALFORMED_RESPONSE\"}]}\n\n",
			"data: [DONE]\n\n",
		})
		if message.StopReason != StopStop || message.ErrorMessage != nil {
			t.Fatalf("stopReason=%s error=%v, want stop and no error", message.StopReason, message.ErrorMessage)
		}
		if message.RawStopReason == nil || *message.RawStopReason != "stop" {
			t.Fatalf("rawStopReason=%v, want stop", message.RawStopReason)
		}
	})

	t.Run("OpenRouter carries an earlier native_finish_reason to finish_reason", func(t *testing.T) {
		message := run("openrouter", []string{
			"data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning\":\"think\"},\"native_finish_reason\":\"MALFORMED_RESPONSE\"}]}\n\n",
			"data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n",
			"data: [DONE]\n\n",
		})
		if message.StopReason != StopError || message.ErrorMessage == nil ||
			*message.ErrorMessage != "OpenRouter returned an empty response (native_finish_reason: MALFORMED_RESPONSE)" {
			t.Fatalf("stopReason=%s error=%v", message.StopReason, message.ErrorMessage)
		}
		if message.RawStopReason == nil || *message.RawStopReason != "stop.MALFORMED_RESPONSE" {
			t.Fatalf("rawStopReason=%v, want stop.MALFORMED_RESPONSE", message.RawStopReason)
		}
	})
}

func TestFlagOpenRouterEmptyStopLowercasesLikeJS(t *testing.T) {
	message := func() *AssistantMessage {
		return &AssistantMessage{StopReason: StopStop, Content: ContentList{}}
	}
	cases := []struct {
		reason string
		want   StopReason
	}{
		{"malformed_response", StopError},
		{"MALFORMED_RESPONSE", StopError},
		{"Malformed_Response", StopError},
		{"malformed_re\u017Fponse", StopStop},
		{"malformed_re\u0130ponse", StopStop},
		{"MALFORMED_FUNCTION_CALL", StopStop},
	}
	for _, test := range cases {
		t.Run(test.reason, func(t *testing.T) {
			msg := message()
			flagOpenRouterEmptyStop(msg, test.reason)
			if msg.StopReason != test.want {
				t.Fatalf("stopReason = %v, want %v", msg.StopReason, test.want)
			}
			if test.want == StopError && (msg.ErrorMessage == nil || !strings.Contains(*msg.ErrorMessage, test.reason)) {
				t.Fatalf("errorMessage = %v, want it to name %q", msg.ErrorMessage, test.reason)
			}
		})
	}
}

// pi v1.10.0 (23b38e60d) utils/openrouter-finish-reason.ts:45 checks visible
// output with `block.text.trim().length > 0`. Go's strings.TrimSpace uses
// Unicode White_Space, which keeps U+FEFF and strips U+0085, while JavaScript's
// trim does the opposite (D814 uses the same JS whitespace set for other fields).
func TestFlagOpenRouterEmptyStopTrimsLikeJS(t *testing.T) {
	cases := []struct {
		name string
		text string
		want StopReason
	}{
		{"BOM only", "\uFEFF", StopError},
		{"NEL only", "\u0085", StopStop},
		{"NBSP only", "\u00A0", StopError},
		{"visible between BOMs", "\uFEFFok\uFEFF", StopStop},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := &AssistantMessage{StopReason: StopStop, Content: ContentList{TextContent{Text: tc.text}}}
			flagOpenRouterEmptyStop(msg, "MALFORMED_RESPONSE")
			if msg.StopReason != tc.want {
				t.Fatalf("stopReason = %v, want %v", msg.StopReason, tc.want)
			}
		})
	}
}

// Reference: pi v1.10.0 (23b38e60d) api/openai-completions.ts keeps the latest
// `reasoning_opaque` delta in memory and, when the thinking block is finalized,
// stores it next to the reasoning field in the block's signature as
// `{"field":"reasoning_text","reasoning_opaque":"..."}` (upstream #12505,
// commits ede8bdca0 and openai-completions-reasoning.ts encodeThinkingSignature).
// The port read neither the delta nor the signature, so the opaque state was
// dropped and a later request replayed the reasoning text without it.
func TestStreamOpenAICompletionsStoresReasoningOpaqueInTheSignature(t *testing.T) {
	chunks := []string{
		`{"choices":[{"index":0,"delta":{"reasoning_text":"think"}}]}`,
		`{"choices":[{"index":0,"delta":{"reasoning_opaque":"opaque-state"}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash","arguments":"{}"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`[DONE]`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range chunks {
			_, _ = w.Write([]byte("data: " + chunk + "\n\n"))
		}
	}))
	defer server.Close()

	model := testOpenAIModel()
	model.Provider = "github-copilot"
	model.BaseURL = server.URL
	stream := StreamOpenAICompletions(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &OpenAICompletionsOptions{APIKey: "k"})
	message, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var thinking *ThinkingContent
	for _, block := range message.Content {
		if value, ok := block.(ThinkingContent); ok {
			copy := value
			thinking = &copy
		}
	}
	if thinking == nil || thinking.Thinking != "think" {
		t.Fatalf("thinking = %+v", thinking)
	}
	want := `{"field":"reasoning_text","reasoning_opaque":"opaque-state"}`
	if thinking.ThinkingSignature == nil || *thinking.ThinkingSignature != want {
		t.Fatalf("signature = %v; want %s", thinking.ThinkingSignature, want)
	}
}

// Reference: pi v1.11.0 968e93846 api/openai-completions.ts uses the OpenAI
// SDK, which rejects every status outside 200-299 with APIError. The port
// checked only status >= 400, so a 304 entered the SSE loop and failed as an
// empty stream instead of "304 status code (no body)".
func TestStreamOpenAICompletionsRequires2xx(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()
	model := testOpenAIModel()
	model.BaseURL = server.URL
	retries := 0
	message, err := StreamOpenAICompletions(model, TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &OpenAICompletionsOptions{
		APIKey: "k", MaxRetries: &retries,
	}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := "304 status code (no body)"
	if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != want {
		t.Fatalf("stopReason=%q errorMessage=%v, want %q", message.StopReason, message.ErrorMessage, want)
	}
}

// Reference: pi v1.11.0 968e93846 api/openai-completions.ts guards the custom
// tool-call branch with `input.kind === "custom"`. A provider delta carrying
// both function and custom members creates a JSON-state block, so the custom
// input is ignored. The port dereferenced its nil custom input and failed the
// stream instead.
func TestStreamOpenAICompletionsIgnoresCustomInputOnAFunctionBlock(t *testing.T) {
	chunks := []string{
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"func","arguments":""},"custom":{"name":"cust","input":"x"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`[DONE]`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range chunks {
			_, _ = w.Write([]byte("data: " + chunk + "\n\n"))
		}
	}))
	defer server.Close()
	model := testOpenAIModel()
	model.BaseURL = server.URL
	message, err := StreamOpenAICompletions(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &OpenAICompletionsOptions{APIKey: "k"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopToolUse || message.ErrorMessage != nil {
		t.Fatalf("stopReason=%q errorMessage=%v, want toolUse", message.StopReason, message.ErrorMessage)
	}
	if len(message.Content) != 1 {
		t.Fatalf("content = %+v, want one tool call", message.Content)
	}
	call, ok := message.Content[0].(ToolCall)
	if !ok || call.ID != "c1" || call.Name != "func" || string(call.Arguments) != "{}" {
		t.Fatalf("tool call = %+v", message.Content[0])
	}
}

// Reference: pi v1.11.0 968e93846 api/openai-completions.ts only appends
// function arguments when the block's state is JSON (`input.kind === "json"`).
// Once a custom tool block exists, a later function arguments member must be
// ignored rather than replacing the custom arguments preview.
func TestStreamOpenAICompletionsIgnoresFunctionArgumentsOnACustomBlock(t *testing.T) {
	chunks := []string{
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","custom":{"name":"gram","input":"let x"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"bad\":1}"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`[DONE]`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range chunks {
			_, _ = w.Write([]byte("data: " + chunk + "\n\n"))
		}
	}))
	defer server.Close()
	model := testOpenAIModel()
	model.BaseURL = server.URL
	message, err := StreamOpenAICompletions(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &OpenAICompletionsOptions{APIKey: "k"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopToolUse || message.ErrorMessage != nil {
		t.Fatalf("stopReason=%q errorMessage=%v, want toolUse", message.StopReason, message.ErrorMessage)
	}
	if len(message.Content) != 1 {
		t.Fatalf("content = %+v, want one tool call", message.Content)
	}
	call, ok := message.Content[0].(ToolCall)
	if !ok || call.Name != "gram" || string(call.Arguments) != `{"input":"let x"}` {
		t.Fatalf("tool call = %+v", message.Content[0])
	}
}

// openai/core/streaming.mjs throws an APIError for `event: error` frames even
// without a top-level `error` member, choosing data.error if non-nullish and
// otherwise the whole data value, then APIError.makeMessage builds the text.
func TestStreamOpenAICompletionsNamedErrorEvent(t *testing.T) {
	for _, tc := range []struct{ name, event, want string }{
		{"message object", "event: error\ndata: {\"message\":\"oops\"}\n\n", "oops"},
		{"nested error metadata", "event: error\ndata: {\"error\":{\"message\":\"x\",\"metadata\":{\"raw\":\"R\"}}}\n\n", "x\nR"},
		{"null data", "event: error\ndata: null\n\n", "(no status code or body)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(tc.event))
			}))
			defer server.Close()
			model := testOpenAIModel()
			model.BaseURL = server.URL
			message, err := StreamOpenAICompletions(model, NormalizeContext(Context{
				Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
			}), &OpenAICompletionsOptions{APIKey: "k"}).Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != tc.want {
				t.Fatalf("message = %+v, want error %q", message, tc.want)
			}
		})
	}
}
