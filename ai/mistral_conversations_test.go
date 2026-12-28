package ai

import (
	ctxpkg "context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests for api/mistral-conversations.ts.

func TestMistralChunkedUnterminatedEventAllocationIsLinear(t *testing.T) {
	payload := []byte(strings.Repeat("x", 64*1024))
	reader := &chunkedReader{data: payload, chunkSize: 128}
	output := &AssistantMessage{}
	stream := NewAssistantMessageEventStream()

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := consumeMistralChatStream(ctxpkg.Background(), &Model{}, output, stream, reader, nil)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("consume stream: %v", err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("assembling a %d-byte unterminated event allocated %d bytes", len(payload), allocated)
	// The race detector adds allocator overhead here; keep headroom above it while
	// remaining below the repeated-prefix implementation's measured allocation.
	if allocated > uint64(len(payload))*128 {
		t.Fatalf("assembling a %d-byte event allocated %d bytes, want less than %d", len(payload), allocated, len(payload)*128)
	}
}

func TestMistralStreamBoundarySplitAcrossReads(t *testing.T) {
	body := []byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	output := &AssistantMessage{}
	err := consumeMistralChatStream(
		ctxpkg.Background(), &Model{}, output, NewAssistantMessageEventStream(),
		&chunkedReader{data: body, chunkSize: 7}, nil,
	)
	if err != nil {
		t.Fatalf("consume stream: %v", err)
	}
	if len(output.Content) != 1 {
		t.Fatalf("content = %+v, want one block", output.Content)
	}
	if text, ok := output.Content[0].(TextContent); !ok || text.Text != "ok" {
		t.Fatalf("text = %+v, want %q", output.Content[0], "ok")
	}
}

func mistralModel(baseURL string) *Model {
	return &Model{
		ID: "mistral-large-latest", API: "mistral-conversations", Provider: "mistral",
		BaseURL: baseURL, ContextWindow: 128000, MaxTokens: 8192,
	}
}

// helloUserContext is a one-message transcript the provider request tests send.
func helloUserContext() TranscriptContext {
	return TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
	}}
}

func TestMistralWirePayloadRenamesKeys(t *testing.T) {
	model := mistralModel("https://api.mistral.ai")
	maxTokens := 100
	temperature := 0.5
	payload, err := buildMistralChatPayload(model, helloUserContext(), helloUserContext().Messages, &MistralOptions{
		MaxTokens: &maxTokens, Temperature: &temperature,
		ToolChoice: "auto",
		PromptMode: "reasoning",
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := mistralWirePayload(payload)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["max_tokens"] != float64(100) {
		t.Fatalf("max_tokens = %#v", wire["max_tokens"])
	}
	if _, hasCamel := wire["maxTokens"]; hasCamel {
		t.Fatalf("camelCase key survived: %#v", wire)
	}
	if wire["prompt_mode"] != "reasoning" {
		t.Fatalf("prompt_mode = %#v", wire["prompt_mode"])
	}
	if wire["tool_choice"] != "auto" {
		t.Fatalf("tool_choice = %#v", wire["tool_choice"])
	}
	if wire["stream"] != true || wire["model"] != "mistral-large-latest" {
		t.Fatalf("wire = %#v", wire)
	}
	messages, _ := wire["messages"].([]any)
	if len(messages) != 1 {
		t.Fatalf("messages = %#v", wire["messages"])
	}
}

func TestMistralMessageConversion(t *testing.T) {
	// User text stays a string; images become data URLs when supported.
	messages := toMistralChatMessages([]Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}, true)
	if len(messages) != 1 || messages[0].Role != "user" || messages[0].Content != "hi" {
		t.Fatalf("messages = %+v", messages)
	}

	image := aiImageContent{"abc", "image/png"}
	messages = toMistralChatMessages([]Message{
		&UserMessage{Content: StringOrBlocks{Blocks: ContentList{TextContent{Text: "look"}, image.TextContent()}}, Timestamp: 1},
	}, true)
	content, ok := messages[0].Content.([]mistralContentChunk)
	if !ok || len(content) != 2 || content[1].ImageURL != "data:image/png;base64,abc" {
		t.Fatalf("content = %#v", messages[0].Content)
	}
	// Without image support the image is dropped and noted.
	messages = toMistralChatMessages([]Message{
		&UserMessage{Content: StringOrBlocks{Blocks: ContentList{image.TextContent()}}, Timestamp: 1},
	}, false)
	if messages[0].Content != "(image omitted: model does not support images)" {
		t.Fatalf("content = %#v", messages[0].Content)
	}

	// Assistant content keeps text/thinking and tool calls.
	assistant := &AssistantMessage{Content: ContentList{
		TextContent{Text: "answer"},
		ThinkingContent{Thinking: "reasoning"},
		ToolCall{ID: "call1", Name: "read", Arguments: json.RawMessage(`{"path":"a"}`)},
	}}
	messages = toMistralChatMessages([]Message{assistant}, false)
	if len(messages) != 1 || len(messages[0].ToolCalls) != 1 {
		t.Fatalf("messages = %+v", messages)
	}
	if messages[0].ToolCalls[0].Function.Name != "read" ||
		messages[0].ToolCalls[0].Function.Arguments != `{"path":"a"}` {
		t.Fatalf("tool call = %+v", messages[0].ToolCalls[0])
	}
	if messages[0].Prefix == nil || *messages[0].Prefix {
		t.Fatalf("prefix = %v", messages[0].Prefix)
	}
	parts, _ := messages[0].Content.([]mistralContentChunk)
	if len(parts) != 2 || parts[1].Type != "thinking" {
		t.Fatalf("content = %#v", messages[0].Content)
	}

	// Tool results get the upstream text forms.
	cases := []struct {
		text           string
		hasImages      bool
		supportsImages bool
		isError        bool
		want           string
	}{
		{"out", false, false, false, "out"},
		{"out", false, false, true, "[tool error] out"},
		{"", true, true, false, "(see attached image)"},
		{"", true, true, true, "[tool error] (see attached image)"},
		{"", true, false, false, "(image omitted: model does not support images)"},
		{"", true, false, true, "[tool error] (image omitted: model does not support images)"},
		{"", false, false, false, "(no tool output)"},
		{"\uFEFF", false, false, false, "(no tool output)"},
		{"", false, false, true, "[tool error] (no tool output)"},
		{"out", true, false, false, "out\n[tool image omitted: model does not support images]"},
	}
	for _, testCase := range cases {
		if got := buildMistralToolResultText(testCase.text, testCase.hasImages, testCase.supportsImages, testCase.isError); got != testCase.want {
			t.Errorf("buildMistralToolResultText(%q, %v, %v, %v) = %q, want %q", testCase.text, testCase.hasImages,
				testCase.supportsImages, testCase.isError, got, testCase.want)
		}
	}
}

// pi v1.10.0 (23b38e60d) packages/ai/src/api/mistral-conversations.ts:606-650
// reads each content item by its runtime type: a wrong-typed sibling or a
// non-string thinking part is ignored, and the valid text/thinking in the same
// item still streams. The port decoded the whole item into typed fields and
// skipped it on the first unmarshal error.
func TestMistralStreamContentChunkTolerantFields(t *testing.T) {
	cases := []struct {
		name       string
		content    string
		wantKind   string
		wantString string
	}{
		{
			name:       "wrong thinking field on text chunk",
			content:    `[{"type":"text","text":"hi","thinking":5}]`,
			wantKind:   "text",
			wantString: "hi",
		},
		{
			name:       "wrong text field on thinking chunk",
			content:    `[{"type":"thinking","thinking":[{"type":"text","text":"ok"}],"text":5}]`,
			wantKind:   "thinking",
			wantString: "ok",
		},
		{
			name:       "non-string thinking part is skipped",
			content:    `[{"type":"thinking","thinking":[{"type":"text","text":5},{"type":"text","text":"ok"}]}]`,
			wantKind:   "thinking",
			wantString: "ok",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := "data: " + `{"choices":[{"delta":{"content":` + tc.content + `}}]}` + "\n\n" +
				"data: " + `{"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
			output := &AssistantMessage{}
			if err := consumeMistralChatStream(ctxpkg.Background(), &Model{}, output, NewAssistantMessageEventStream(), strings.NewReader(body), nil); err != nil {
				t.Fatal(err)
			}
			if len(output.Content) != 1 {
				t.Fatalf("content = %+v, want one block", output.Content)
			}
			switch tc.wantKind {
			case "text":
				block, ok := output.Content[0].(TextContent)
				if !ok || block.Text != tc.wantString {
					t.Fatalf("content = %+v, want text %q", output.Content[0], tc.wantString)
				}
			case "thinking":
				block, ok := output.Content[0].(ThinkingContent)
				if !ok || block.Thinking != tc.wantString {
					t.Fatalf("content = %+v, want thinking %q", output.Content[0], tc.wantString)
				}
			}
		})
	}
}

// pi v1.10.0 (23b38e60d) packages/ai/src/api/mistral-conversations.ts:555-558
// uses `chunk.usage.total_tokens || input + output + cacheRead + cacheWrite`,
// so any non-zero total (including a negative count) replaces the sum.
func TestMistralUsageKeepsTruthyTotalTokens(t *testing.T) {
	server := sseServer(t, []string{
		"data: " + `{"id":"1","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":-3}}` + "\n\n",
		"data: " + `{"id":"1","choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}` + "\n\n",
		"data: [DONE]\n\n",
	}, nil)
	defer server.Close()
	message, err := StreamMistralConversations(mistralModel(server.URL), helloUserContext(), &MistralOptions{APIKey: "k"}).Result(ctxpkg.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopStop || message.Usage.TotalTokens != -3 {
		t.Fatalf("message = %+v, want totalTokens -3", message)
	}
}

// pi v1.10.0 (23b38e60d) packages/ai/src/api/mistral-conversations.ts:674-677
// builds argsDelta with `typeof arguments === "string" ? arguments :
// JSON.stringify(arguments || {})`, so falsy non-string arguments (false, 0,
// null) become "{}" rather than "false"/"0" and never trigger an argumentsError.
func TestMistralToolArgumentsFalsyNonStringBecomesEmptyObject(t *testing.T) {
	for _, raw := range []string{"false", "0"} {
		t.Run(raw, func(t *testing.T) {
			server := sseServer(t, []string{
				"data: " + `{"id":"1","choices":[{"delta":{"tool_calls":[{"id":"call_1","index":0,"function":{"name":"bash","arguments":` + raw + `}}]}}]}` + "\n\n",
				"data: " + `{"id":"1","choices":[{"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n",
				"data: [DONE]\n\n",
			}, nil)
			defer server.Close()
			stream := StreamMistralConversations(mistralModel(server.URL), helloUserContext(), &MistralOptions{APIKey: "k"})
			var delta string
			for {
				event, ok := stream.Next(ctxpkg.Background())
				if !ok {
					break
				}
				if event.Type == EventToolcallDelta {
					delta += event.Delta
				}
			}
			message, err := stream.Result(ctxpkg.Background())
			if err != nil {
				t.Fatal(err)
			}
			if delta != "{}" {
				t.Fatalf("delta = %q, want {}", delta)
			}
			if message.StopReason != StopToolUse || len(message.Content) != 1 {
				t.Fatalf("message = %+v", message)
			}
			call, ok := message.Content[0].(ToolCall)
			if !ok || string(call.Arguments) != "{}" || call.ArgumentsError != "" {
				t.Fatalf("toolCall = %+v, want arguments {} and no argumentsError", call)
			}
		})
	}
}

// pi v1.10.0 (23b38e60d) packages/ai/src/api/mistral-conversations.ts:322-335
// checks response.ok (statuses 200-299) before returning the stream, and then
// throws "Mistral response has no body" when fetch gives a null body (204/205),
// before the caller pushes its start event. A 3xx non-ok response is a
// MistralHttpError and the body is read into its message.
func TestMistralHTTPStatusAndBodyChecks(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		wantError   string
		wantStarted bool
	}{
		{
			name: "300 with body", status: 300, body: "choose",
			wantError: "Mistral API error (300): choose", wantStarted: false,
		},
		{
			name: "304 empty", status: 304,
			wantError: "Mistral API error (304): Not Modified", wantStarted: false,
		},
		{
			name: "204 no body", status: 204,
			wantError: "Mistral response has no body", wantStarted: false,
		},
		{
			name: "205 no body", status: 205,
			wantError: "Mistral response has no body", wantStarted: false,
		},
		{
			name: "201 empty stream", status: 201,
			wantError: "Mistral stream ended without a finish reason", wantStarted: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				if tc.body != "" {
					_, _ = w.Write([]byte(tc.body))
				}
			}))
			defer server.Close()
			stream := StreamMistralConversations(mistralModel(server.URL), helloUserContext(), &MistralOptions{APIKey: "k"})
			started := false
			for {
				event, ok := stream.Next(ctxpkg.Background())
				if !ok {
					break
				}
				if event.Type == EventStart {
					started = true
				}
			}
			message, err := stream.Result(ctxpkg.Background())
			if err != nil {
				t.Fatal(err)
			}
			if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != tc.wantError {
				t.Fatalf("message = %+v, want error %q", message, tc.wantError)
			}
			if started != tc.wantStarted {
				t.Fatalf("started = %v, want %v", started, tc.wantStarted)
			}
		})
	}
}

// pi v1.10.0 (23b38e60d) packages/ai/src/api/mistral-conversations.ts
// toChatMessages iterates content blocks by their runtime `type` field, so a
// user/assistant/tool-result content block held as a pointer in Go must convert
// the same way as the value block.
func TestMistralMessageConversionAcceptsPointerBlocks(t *testing.T) {
	image := &ImageContent{Data: "abc", MimeType: "image/png"}
	messages := toMistralChatMessages([]Message{
		&UserMessage{Content: StringOrBlocks{Blocks: ContentList{&TextContent{Text: "look"}, image}}, Timestamp: 1},
		&AssistantMessage{Content: ContentList{
			&TextContent{Text: "answer"},
			&ThinkingContent{Thinking: "reasoning"},
			&ToolCall{ID: "call1", Name: "read", Arguments: json.RawMessage(`{"path":"a"}`)},
		}},
		&ToolResultMessage{ToolCallID: "call1", ToolName: "read", Content: UserContentList{
			&TextContent{Text: "out"}, &ImageContent{Data: "abc", MimeType: "image/png"},
		}},
	}, true)
	if len(messages) != 3 {
		t.Fatalf("messages = %+v, want 3", messages)
	}
	userContent, ok := messages[0].Content.([]mistralContentChunk)
	if !ok || len(userContent) != 2 || userContent[0].Text != "look" ||
		userContent[1].ImageURL != "data:image/png;base64,abc" {
		t.Fatalf("user content = %#v", messages[0].Content)
	}
	assistantContent, ok := messages[1].Content.([]mistralContentChunk)
	if !ok || len(assistantContent) != 2 || len(messages[1].ToolCalls) != 1 ||
		messages[1].ToolCalls[0].Function.Name != "read" || messages[1].ToolCalls[0].Function.Arguments != `{"path":"a"}` {
		t.Fatalf("assistant message = %+v", messages[1])
	}
	toolContent, ok := messages[2].Content.([]mistralContentChunk)
	if !ok || len(toolContent) != 2 || toolContent[0].Text != "out" ||
		toolContent[1].ImageURL != "data:image/png;base64,abc" {
		t.Fatalf("tool content = %#v", messages[2].Content)
	}
}

// aiImageContent builds an ImageContent block.
type aiImageContent struct {
	data     string
	mimeType string
}

func (i aiImageContent) TextContent() ImageContent {
	return ImageContent{Data: i.data, MimeType: i.mimeType}
}

// Mirrors streamed text assembly in packages/ai/src/api/mistral-conversations.ts.
func TestMistralTextDeltasAvoidPrefixCopies(t *testing.T) {
	const chunks = 512
	delta := strings.Repeat("x", 128)
	output := &AssistantMessage{}
	stream := NewAssistantMessageEventStream()
	state := &mistralStreamState{}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range chunks {
		appendMistralText(output, stream, state, delta)
	}
	runtime.ReadMemStats(&after)

	want := strings.Repeat(delta, chunks)
	if len(output.Content) != 1 {
		t.Fatalf("content = %+v, want one text block", output.Content)
	}
	text, ok := output.Content[0].(TextContent)
	if !ok || text.Text != want {
		t.Fatalf("assembled text = %T length %d, want %d bytes", output.Content[0], len(text.Text), len(want))
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("assembling %d bytes of Mistral text deltas allocated %d bytes", len(want), allocated)
	if allocated > uint64(len(want))*16 {
		t.Fatalf("assembling %d bytes allocated %d bytes, want less than %d", len(want), allocated, len(want)*16)
	}
}

func TestMistralToolCallIDNormalization(t *testing.T) {
	normalize := newMistralToolCallIDNormalizer()
	// A 9-character alphanumeric id is preserved.
	if got := normalize("abc123XYZ"); got != "abc123XYZ" {
		t.Fatalf("id = %q", got)
	}
	// Longer ids are hashed to 9 alphanumeric characters and are stable.
	long := normalize("call_abcdefghijklmnop")
	if len(long) != mistralToolCallIDLength || !regexp.MustCompile(`^[a-zA-Z0-9]+$`).MatchString(long) {
		t.Fatalf("id = %q", long)
	}
	if again := normalize("call_abcdefghijklmnop"); again != long {
		t.Fatalf("unstable: %q vs %q", again, long)
	}
	// Distinct ids stay distinct.
	if other := normalize("call_zzzzzzzzzzzzzzz"); other == long {
		t.Fatalf("collision: %q", other)
	}
}

func TestMistralStreamClampsLargeCachedTokenUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = writer.Write([]byte("data: " + `{"choices":[{"finish_reason":"stop","delta":{}}],"usage":{"prompt_tokens":100,"completion_tokens":0,"total_tokens":100,"prompt_tokens_details":{"cached_tokens":1e308}}}` + "\n\n"))
		_, _ = writer.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	stream := StreamMistralConversations(mistralModel(server.URL), helloUserContext(), &MistralOptions{APIKey: "test-key"})
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.Usage.CacheRead != 100 || message.Usage.Input != 0 {
		t.Fatalf("usage = %+v, want all 100 prompt tokens cached", message.Usage)
	}
}

func TestMistralCachedTokensStopAtANonNumberKey(t *testing.T) {
	// api/mistral-conversations.ts getMistralCachedPromptTokens chains the keys
	// with `??`, which only skips null and undefined. A key that is present but
	// not a number (a string, a bool, an array) ends the chain's search and the
	// result is 0; it is not a reason to look at the next key. The port tested
	// each key with a float64 assertion and fell through, so "9" in
	// promptTokensDetails made it read prompt_tokens_details instead (D610).
	cases := []struct {
		name  string
		usage string
		want  int64
	}{
		{"a numeric string stops the chain", `{"promptTokensDetails":{"cachedTokens":"9"},"prompt_tokens_details":{"cached_tokens":7}}`, 0},
		{"a bool stops the chain", `{"promptTokensDetails":{"cachedTokens":true},"prompt_tokens_details":{"cached_tokens":7}}`, 0},
		{"an array stops the chain", `{"promptTokenDetails":{"cachedTokens":[]},"prompt_token_details":{"cached_tokens":8}}`, 0},
		{"an empty string stops the chain", `{"promptTokensDetails":{"cachedTokens":""},"numCachedTokens":5}`, 0},
		{"a string numCachedTokens stops the chain", `{"numCachedTokens":"4","num_cached_tokens":9}`, 0},
		{"a bool numCachedTokens stops the chain", `{"numCachedTokens":false,"num_cached_tokens":9}`, 0},
		{"null falls through", `{"promptTokensDetails":{"cachedTokens":null},"prompt_tokens_details":{"cached_tokens":7}}`, 7},
		{"a missing key falls through", `{"promptTokenDetails":{"cachedTokens":2},"prompt_token_details":{"cached_tokens":8}}`, 2},
		{"zero is a number and stops the chain", `{"promptTokensDetails":{"cachedTokens":0},"prompt_tokens_details":{"cached_tokens":7}}`, 0},
		{"a null container falls through", `{"promptTokensDetails":null,"num_cached_tokens":6}`, 6},
		{"an empty usage is zero", `{}`, 0},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			for _, promptTokens := range []int64{5, 10} {
				// The result is clamped to the prompt count, so a fixture value above
				// it reports the prompt count.
				want := min(promptTokens, testCase.want)
				if got := mistralCachedPromptTokens(json.RawMessage(testCase.usage), promptTokens); got != want {
					t.Fatalf("prompt=%d: got %d, want %d", promptTokens, got, want)
				}
			}
		})
	}
}

func TestMistralStreamEndToEnd(t *testing.T) {
	var captured *http.Request
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		captured = request
		raw, _ := io.ReadAll(request.Body)
		_ = json.Unmarshal(raw, &body)
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		events := []string{
			`{"id":"chunk-1","choices":[{"delta":{"content":"Hel"}}]}`,
			`{"choices":[{"delta":{"content":"lo"}}]}`,
			`{"choices":[{"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"think"}]}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"abc123XYZ","index":0,"function":{"name":"read","arguments":"{\"pa"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"read","arguments":"th\":\"a\"}"}}]}}]}`,
			`{"choices":[{"finish_reason":"tool_calls","delta":{}}],"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14,"prompt_tokens_details":{"cached_tokens":3}}}`,
		}
		for _, event := range events {
			_, _ = writer.Write([]byte("data: " + event + "\n\n"))
		}
		_, _ = writer.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	model := mistralModel(server.URL)
	var providerEventCount int
	stream := StreamMistralConversations(model, helloUserContext(), &MistralOptions{
		APIKey: "test-key", SessionID: "session-1",
		OnProviderStreamEvent: func(data json.RawMessage, eventModel *Model) {
			if eventModel != model || !json.Valid(data) {
				t.Errorf("provider callback data/model = %s/%p", data, eventModel)
			}
			providerEventCount++
		},
	})
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.StopReason != StopToolUse {
		t.Fatalf("stopReason = %s", message.StopReason)
	}
	if providerEventCount != 6 {
		t.Fatalf("provider callback count = %d; want 6", providerEventCount)
	}
	if message.ResponseID == nil || *message.ResponseID != "chunk-1" {
		t.Fatalf("responseId = %v", message.ResponseID)
	}
	// Text, thinking, and the tool call are assembled in order.
	if len(message.Content) != 3 {
		t.Fatalf("content = %+v", message.Content)
	}
	if text, ok := message.Content[0].(TextContent); !ok || text.Text != "Hello" {
		t.Fatalf("text = %+v", message.Content[0])
	}
	if thinking, ok := message.Content[1].(ThinkingContent); !ok || thinking.Thinking != "think" {
		t.Fatalf("thinking = %+v", message.Content[1])
	}
	call, ok := message.Content[2].(ToolCall)
	if !ok || call.ID != "abc123XYZ" || call.Name != "read" || string(call.Arguments) != `{"path":"a"}` {
		t.Fatalf("tool call = %+v", message.Content[2])
	}
	// Usage separates cached tokens from input.
	if message.Usage.Input != 7 || message.Usage.CacheRead != 3 || message.Usage.Output != 4 ||
		message.Usage.TotalTokens != 14 {
		t.Fatalf("usage = %+v", message.Usage)
	}

	// The request is authenticated and streams with the affinity header.
	if captured.Header.Get("authorization") != "Bearer test-key" {
		t.Fatalf("authorization = %q", captured.Header.Get("authorization"))
	}
	if captured.Header.Get("accept") != "text/event-stream" {
		t.Fatalf("accept = %q", captured.Header.Get("accept"))
	}
	if captured.Header.Get("x-affinity") != "session-1" {
		t.Fatalf("x-affinity = %q", captured.Header.Get("x-affinity"))
	}
	if !strings.HasSuffix(captured.URL.Path, "/v1/chat/completions") {
		t.Fatalf("path = %s", captured.URL.Path)
	}
	if body["prompt_cache_key"] != "session-1" {
		t.Fatalf("prompt_cache_key = %#v", body["prompt_cache_key"])
	}
}

// The settings timeout bounds silence, not the lifetime of the request: a
// stream whose gaps stay under it outlives it (D254). Mistral's own headers
// timer keeps upstream's headers-only message and scope.
func TestMistralActiveStreamOutlivesTheIdleTimeout(t *testing.T) {
	deltas := []string{"a", "b", "c", "d", "e"}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		flusher := writer.(http.Flusher)
		for _, delta := range deltas {
			_, _ = writer.Write([]byte(`data: {"choices":[{"delta":{"content":"` + delta + `"}}]}` + "\n\n"))
			flusher.Flush()
			time.Sleep(10 * time.Millisecond)
		}
		_, _ = writer.Write([]byte(`data: {"choices":[{"finish_reason":"stop","delta":{}}]}` + "\n\n"))
		_, _ = writer.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	// Five 10ms gaps total 50ms, well past the 30ms timeout.
	stream := StreamMistralConversations(mistralModel(server.URL), helloUserContext(), &MistralOptions{
		APIKey: "test", TimeoutMs: new(30),
	})
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.StopReason != StopStop || len(message.Content) != 1 {
		t.Fatalf("message = %+v", message)
	}
	if text, ok := message.Content[0].(TextContent); !ok || text.Text != "abcde" {
		t.Fatalf("content = %+v", message.Content)
	}
}

func TestMistralStreamErrors(t *testing.T) {
	// An HTTP failure is reported with the status and body.
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = writer.Write([]byte(`{"message":"invalid api key"}`))
	}))
	defer server.Close()

	model := mistralModel(server.URL)
	stream := StreamMistralConversations(model, helloUserContext(), &MistralOptions{
		APIKey: "bad",
	})
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		!strings.Contains(*message.ErrorMessage, "Mistral API error (401)") ||
		!strings.Contains(*message.ErrorMessage, "invalid api key") {
		t.Fatalf("message = %+v", message)
	}

	// A missing API key fails before the request.
	stream = StreamMistralConversations(model, helloUserContext(), &MistralOptions{})
	message, err = stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.ErrorMessage == nil || !strings.Contains(*message.ErrorMessage, "No API key for provider: mistral") {
		t.Fatalf("message = %+v", message)
	}

	// A malformed event is an error.
	badServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte("data: {\"unexpected\":true}\n\n"))
	}))
	defer badServer.Close()
	stream = StreamMistralConversations(mistralModel(badServer.URL), helloUserContext(), &MistralOptions{
		APIKey: "key",
	})
	message, err = stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.StopReason != StopError {
		t.Fatalf("message = %+v", message)
	}
}

// mistral-conversations.ts formatMistralError calls String.trim on the body.
func TestMistralErrorFormattingUsesJavaScriptTrim(t *testing.T) {
	formatted := FormatMistralError(&ProviderError{Status: 429, Body: "\uFEFFbody\uFEFF"})
	if formatted != "Mistral API error (429): body" {
		t.Fatalf("formatted = %q; want JavaScript-trimmed body", formatted)
	}
}

// mistral-conversations.ts truncateErrorText slices and counts JavaScript string units.
func TestMistralErrorFormattingCountsUTF16Units(t *testing.T) {
	body := strings.Repeat("😀", maxMistralErrorBodyChars/2+1)
	formatted := FormatMistralError(&ProviderError{Status: 429, Body: body})
	want := "Mistral API error (429): " + strings.Repeat("😀", maxMistralErrorBodyChars/2) + "... [truncated 2 chars]"
	if formatted != want {
		t.Fatalf("formatted length = %d; want UTF-16 truncation suffix and boundary", len(formatted))
	}
}

func TestMistralErrorFormatting(t *testing.T) {
	long := strings.Repeat("x", maxMistralErrorBodyChars+50)
	formatted := FormatMistralError(&ProviderError{Status: 429, Body: long})
	if !strings.HasPrefix(formatted, "Mistral API error (429): ") ||
		!strings.Contains(formatted, "[truncated 50 chars]") {
		t.Fatalf("formatted = %q", formatted)
	}
	// Without a body the status and message are used.
	formatted = FormatMistralError(&ProviderError{Status: 500, Message: "boom"})
	if formatted != "Mistral API error (500): boom" {
		t.Fatalf("formatted = %q", formatted)
	}
	if got := FormatMistralError(io.EOF); got != "EOF" {
		t.Fatalf("formatted = %q", got)
	}
}

// mistral-conversations.ts drops text and thinking blocks whose trim() is empty.
// readMistralEvents trims the decoded SSE data with String.trim before
// parseMistralEvent, so a BOM-only data payload becomes empty.
func TestParseMistralEventTreatsBOMOnlyDataAsEmpty(t *testing.T) {
	event, done, err := parseMistralEvent(JSTrim("\uFEFF"))
	if err != nil || done || event != nil {
		t.Fatalf("event = %+v, done = %v, err = %v; want empty event", event, done, err)
	}
}

func TestMistralConversionDropsJavaScriptWhitespaceOnlyBlocks(t *testing.T) {
	messages := toMistralChatMessages([]Message{&AssistantMessage{
		Content: ContentList{TextContent{Text: "\uFEFF"}, ThinkingContent{Thinking: "\uFEFF"}},
	}}, false)
	if len(messages) != 0 {
		t.Fatalf("messages = %+v; want whitespace-only assistant message omitted", messages)
	}
}

func TestMistralReasoningEffortMapping(t *testing.T) {
	high := "high"
	model := &Model{ID: "mistral-large-latest", Reasoning: true, ThinkingLevelMap: ThinkingLevelMap{"high": &high}}
	if got := mapMistralReasoningEffort(model, ThinkHigh); got != "high" {
		t.Fatalf("effort = %q", got)
	}
	// The map falls back to high when the level is unmapped.
	if got := mapMistralReasoningEffort(&Model{}, ThinkLow); got != "high" {
		t.Fatalf("effort = %q", got)
	}
}

func TestMistralStopReasonMapping(t *testing.T) {
	cases := []struct {
		reason string
		want   StopReason
		error  string
	}{
		{"", StopStop, ""},
		{"stop", StopStop, ""},
		{"length", StopLength, ""},
		{"model_length", StopLength, ""},
		{"tool_calls", StopToolUse, ""},
		{"error", StopError, "Provider stopped with: error"},
		{"mystery", StopError, "Provider stopped with: mystery"},
	}
	for _, testCase := range cases {
		reason, message := mapMistralStopReason(testCase.reason)
		if reason != testCase.want || message != testCase.error {
			t.Errorf("mapMistralStopReason(%q) = %s/%q, want %s/%q", testCase.reason, reason, message, testCase.want, testCase.error)
		}
	}
}

// Mistral ends a transient server failure with finish_reason "error", and the
// sender retries it through the shared "provider stopped with: error" pattern
// (pi v1.7.0 utils/retry.ts, #10487); an unmapped reason stays fatal.
func TestMistralFinishReasonErrorIsRetryable(t *testing.T) {
	reason, message := mapMistralStopReason("error")
	if reason != StopError || message != "Provider stopped with: error" {
		t.Fatalf("error: %v %q", reason, message)
	}
	retryable := &AssistantMessage{StopReason: reason, ErrorMessage: &message}
	if !IsRetryableAssistantError(retryable) {
		t.Error("a Mistral finish_reason error was not retried")
	}
	reason, message = mapMistralStopReason("unmapped_error")
	if reason != StopError {
		t.Fatalf("unmapped_error: %v", reason)
	}
	fatal := &AssistantMessage{StopReason: reason, ErrorMessage: &message}
	if IsRetryableAssistantError(fatal) {
		t.Error("an unmapped Mistral stop reason was retried")
	}
}

// Upstream api/mistral-conversations.ts toChatMessages (v1.5.0) maps a user
// text block to { type: "text", text }, so an empty text block still sends
// "text":"".
func TestMistralUserTextChunkKeepsEmptyText(t *testing.T) {
	messages := toMistralChatMessages([]Message{
		&UserMessage{Content: StringOrBlocks{Blocks: ContentList{TextContent{Text: ""}}}, Timestamp: 1},
	}, true)
	body, err := MarshalJSON(messages)
	if err != nil {
		t.Fatal(err)
	}
	if want := `[{"role":"user","content":[{"type":"text","text":""}]}]`; string(body) != want {
		t.Fatalf("messages = %s\nwant %s", body, want)
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/mistral-conversations.ts
// readMistralEvents uses utils/sse.ts SseDecoder, whose decodeLine strips at
// most one ASCII space after `data:` and joins multiple data lines with "\n";
// only then does parseMistralEvent trim the whole joined payload. A U+00A0
// indent on a continuation data line is therefore interior invalid JSON, while
// a leading UTF-8 BOM is stripped by TextDecoder before the first event.
func TestMistralStreamUsesSharedSSEDecoder(t *testing.T) {
	t.Run("leading BOM", func(t *testing.T) {
		sse := "\xef\xbb\xbfdata: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sse))
		}))
		defer server.Close()
		stream := StreamMistralConversations(mistralModel(server.URL), helloUserContext(),
			&MistralOptions{APIKey: "test-key"})
		message, err := stream.Result(ctxpkg.Background())
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if message.StopReason != StopStop || len(message.Content) != 1 {
			t.Fatalf("message = %+v", message)
		}
		if text, ok := message.Content[0].(TextContent); !ok || text.Text != "hi" {
			t.Fatalf("content = %+v", message.Content)
		}
	})

	t.Run("interior non-breaking space", func(t *testing.T) {
		sse := "data: {\"choices\":[{\r\n" +
			"data:\u00a0\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\r\n\r\n" +
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\r\n\r\n" +
			"data: [DONE]\r\n\r\n"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sse))
		}))
		defer server.Close()
		stream := StreamMistralConversations(mistralModel(server.URL), helloUserContext(),
			&MistralOptions{APIKey: "test-key"})
		message, err := stream.Result(ctxpkg.Background())
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if message.StopReason != StopError || message.ErrorMessage == nil {
			t.Fatalf("message = %+v, want a JSON parse error", message)
		}
	})
}

// TestMistralNonArrayChoicesReportsTheReferenceMessage covers the guard after
// decode: upstream rejects a payload that is not a record or whose `choices` is
// not an array with "Invalid Mistral streaming event"
// (api/mistral-conversations.ts:494-496). Decoding into a typed slice instead
// surfaced Go's own unmarshal text, which named the internal struct
// (mistralCompletionEvent.choices of type []struct { ... }) in a user-facing
// error (D806).
func TestMistralNonArrayChoicesReportsTheReferenceMessage(t *testing.T) {
	bodies := map[string]string{
		"number":  `{"id":"c1","choices":0}`,
		"object":  `{"id":"c1","choices":{}}`,
		"string":  `{"id":"c1","choices":"x"}`,
		"missing": `{"id":"c1"}`,
	}
	for label, body := range bodies {
		t.Run(label, func(t *testing.T) {
			payload := "data: " + body + "\n\ndata: " +
				`{"id":"c1","choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "text/event-stream")
				_, _ = writer.Write([]byte(payload))
			}))
			defer server.Close()
			stream := StreamMistralConversations(mistralModel(server.URL), helloUserContext(),
				&MistralOptions{APIKey: "key"})
			message, err := stream.Result(ctxpkg.Background())
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if message.ErrorMessage == nil {
				t.Fatalf("message = %+v, want the malformed-event error", message)
			}
			if got, _, _ := strings.Cut(*message.ErrorMessage, "\n"); got != "Invalid Mistral streaming event" {
				t.Fatalf("error = %q, want the reference's message", got)
			}
		})
	}
	// An empty array is still an array: the event is valid and its absence of a
	// choice means no content, not an error.
	empty := "data: " + `{"id":"c1","choices":[]}` + "\n\ndata: " +
		`{"id":"c1","choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = writer.Write([]byte(empty))
	}))
	defer server.Close()
	stream := StreamMistralConversations(mistralModel(server.URL), helloUserContext(),
		&MistralOptions{APIKey: "key"})
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.StopReason != StopStop {
		t.Fatalf("message = %+v, want an accepted empty choice list", message)
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/mistral-conversations.ts
// buildChatPayload maps a forced tool choice whenever options.toolChoice is
// truthy; the port exposes that object as ToolChoiceFunction, which must be
// enough on its own to emit tool_choice {"type":"function",...}.
func TestMistralForcedToolChoiceFunctionIsSentWithoutASentinelChoice(t *testing.T) {
	model := mistralModel("https://api.mistral.ai")
	payload, err := buildMistralChatPayload(model, helloUserContext(), helloUserContext().Messages,
		&MistralOptions{ToolChoiceFunction: "lookup"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := mistralWirePayload(payload)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	choice, _ := wire["tool_choice"].(map[string]any)
	function, _ := choice["function"].(map[string]any)
	if choice["type"] != "function" || function["name"] != "lookup" {
		t.Fatalf("tool_choice = %#v, want forced lookup", wire["tool_choice"])
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/mistral-conversations.ts
// requestMistralStream throws MistralHttpError(status, body, response.statusText),
// whose message is statusText without the numeric status. FormatMistralError
// uses that message when the response body is empty.
func TestMistralErrorWithoutBodyUsesStatusText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	stream := StreamMistralConversations(mistralModel(server.URL), helloUserContext(), &MistralOptions{APIKey: "key"})
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		*message.ErrorMessage != "Mistral API error (500): Internal Server Error" {
		t.Fatalf("message = %+v", message)
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/mistral-conversations.ts
// requestMistralStream calls fetch once and never wraps it in retryProviderRequest;
// StreamOptions.maxRetries is ignored by this raw-fetch adapter.
func TestMistralDoesNotRetryProviderRequests(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if attempts.Add(1) == 1 {
			writer.WriteHeader(http.StatusTooManyRequests)
			_, _ = writer.Write([]byte("slow down"))
			return
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = writer.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer server.Close()
	maxRetries := 1
	options := &MistralOptions{APIKey: "key"}
	options.MaxRetries = &maxRetries
	stream := StreamMistralConversations(mistralModel(server.URL), helloUserContext(), options)
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", attempts.Load())
	}
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		!strings.Contains(*message.ErrorMessage, "Mistral API error (429)") {
		t.Fatalf("message = %+v", message)
	}
}

// Reference: pi v1.11.0 968e93846 api/mistral-conversations.ts consumeChatStream
// keys tool calls by `toolCall.index ?? callId`. The Map distinguishes a
// numeric index key from a string id, so an index-0 call and a no-index call
// whose id is "#0" are different blocks. The port encoded both as "#0".
func TestMistralStreamingToolCallIndexAndStringIDKeysStayDistinct(t *testing.T) {
	chunks := []string{
		`{"choices":[{"delta":{"tool_calls":[{"id":"call1","index":0,"function":{"name":"first","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"id":"#0","function":{"name":"second","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`[DONE]`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range chunks {
			_, _ = w.Write([]byte("data: " + chunk + "\n\n"))
		}
	}))
	defer server.Close()
	message, err := StreamMistralConversations(mistralModel(server.URL), helloUserContext(), &MistralOptions{APIKey: "test-key"}).
		Result(ctxpkg.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopToolUse {
		t.Fatalf("stopReason = %q, errorMessage = %v", message.StopReason, message.ErrorMessage)
	}
	var calls []ToolCall
	for _, block := range message.Content {
		if call, ok := block.(ToolCall); ok {
			calls = append(calls, call)
		}
	}
	if len(calls) != 2 || calls[0].ID != "call1" || calls[0].Name != "first" ||
		calls[1].ID != "#0" || calls[1].Name != "second" {
		t.Fatalf("tool calls = %+v, want call1/first and #0/second", calls)
	}
}

// Mistral's stream is parsed with JSON.parse, where an out-of-range number is
// ±Infinity: a sibling 1e400 must not discard the cached-token reads, and an
// infinite prompt count saturates like D367.
func TestMistralUsageToleratesOutOfRangeJSONNumbers(t *testing.T) {
	for _, tc := range []struct {
		name, usage                     string
		wantInput, wantCache, wantTotal int64
	}{
		{"sibling overflow", `"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"x":1e400,"prompt_tokens_details":{"cached_tokens":40}}`, 60, 40, 105},
		{"infinite prompt tokens", `"usage":{"prompt_tokens":1e400,"completion_tokens":5}`, math.MaxInt64, 0, math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"id":"c1","choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}],` + tc.usage + `}`
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "text/event-stream")
				_, _ = writer.Write([]byte("data: " + body + "\n\ndata: [DONE]\n\n"))
			}))
			defer server.Close()
			message, err := StreamMistralConversations(mistralModel(server.URL), helloUserContext(),
				&MistralOptions{APIKey: "key"}).Result(ctxpkg.Background())
			if err != nil {
				t.Fatal(err)
			}
			if message.StopReason != StopStop {
				t.Fatalf("message = %+v", message)
			}
			if message.Usage.Input != tc.wantInput || message.Usage.CacheRead != tc.wantCache || message.Usage.TotalTokens != tc.wantTotal {
				t.Fatalf("usage = %+v, want input %d cache %d total %d", message.Usage, tc.wantInput, tc.wantCache, tc.wantTotal)
			}
		})
	}
}
