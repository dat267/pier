package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Port of packages/ai/test/google-interactions-replay.test.ts and the
// request-shape cases of google-interactions.test.ts (pi v1.10.0 e456b5e5d).
// The stream-level cases arrive with the streaming port.

func googleInteractionsTestModel() *Model {
	return &Model{
		ID: "gemini-4-hydrogen", Provider: "google-ai-ultra", API: APIGoogleInteractions,
		Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 65536,
	}
}

func googleInteractionsReplayContext(source AssistantMessage) TranscriptContext {
	return NormalizeContext(Context{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "Read a.py"}, Timestamp: 0},
		&source,
		&ToolResultMessage{
			ToolCallID: "call_1", ToolName: "read_file",
			Content: UserContentList{TextContent{Text: "x = 1"}},
		},
	}})
}

func googleInteractionsSentSteps(t *testing.T, model *Model, context TranscriptContext) []json.RawMessage {
	t.Helper()
	request := BuildGoogleInteractionsRequest(model, context, nil)
	encoded, err := MarshalJSON(request)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("request body: %v\n%s", err, encoded)
	}
	return body.Input
}

func TestGoogleInteractionsReplaySignedThoughtBeforeFunctionCall(t *testing.T) {
	model := googleInteractionsTestModel()
	signature := "c2lnbmF0dXJl"
	history := googleInteractionsReplayContext(AssistantMessage{
		API: APIGoogleInteractions, Provider: "google-ai-ultra", Model: model.ID,
		Content: ContentList{
			ThinkingContent{Thinking: "Read the file first.", ThinkingSignature: &signature},
			ToolCall{ID: "call_1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a.py"}`)},
		},
		StopReason: StopToolUse,
	})

	steps := googleInteractionsSentSteps(t, model, history)
	if len(steps) != 4 {
		t.Fatalf("steps = %d, want 4: %s", len(steps), steps)
	}
	if got, want := string(steps[1]), `{"type":"thought","signature":"c2lnbmF0dXJl","summary":[{"type":"text","text":"Read the file first."}]}`; got != want {
		t.Errorf("thought = %s, want %s", got, want)
	}
	if got, want := string(steps[2]), `{"type":"function_call","id":"call_1","name":"read_file","arguments":{"path":"a.py"}}`; got != want {
		t.Errorf("function_call = %s, want %s", got, want)
	}
	if got, want := string(steps[3]), `{"type":"function_result","call_id":"call_1","name":"read_file","result":"x = 1"}`; got != want {
		t.Errorf("function_result = %s, want %s", got, want)
	}
}

func TestGoogleInteractionsReplayMarksForeignFunctionCalls(t *testing.T) {
	model := googleInteractionsTestModel()
	history := googleInteractionsReplayContext(AssistantMessage{
		API: APIAnthropicMessages, Provider: "anthropic", Model: "claude-opus-5-5",
		Content: ContentList{
			ThinkingContent{Thinking: "Read the file first.", ThinkingSignature: new("c2lnbmF0dXJl")},
			ToolCall{ID: "call_1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a.py"}`)},
		},
		StopReason: StopToolUse,
	})

	steps := googleInteractionsSentSteps(t, model, history)
	if len(steps) != 4 {
		t.Fatalf("steps = %d, want 4: %s", len(steps), steps)
	}
	if got, want := string(steps[1]), `{"type":"thought","signature":"skip_thought_signature_validator"}`; got != want {
		t.Errorf("sentinel thought = %s, want %s", got, want)
	}
}

// The request is stateless, keeps the system instruction and tools, and sends
// only the thinking level and max output tokens in generation_config.
func TestGoogleInteractionsRequestShape(t *testing.T) {
	model := googleInteractionsTestModel()
	level := ResolvedGoogleThinkingLevel(ThinkLow)
	maxTokens := 1000
	toolChoice := "auto"
	context := NormalizeContext(Context{
		SystemPrompt: new("Be brief."),
		Tools: []Tool{{
			Name: "read_file", Description: "Read a file",
			Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
		}},
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0}},
	})
	request := BuildGoogleInteractionsRequest(model, context, &GoogleInteractionsOptions{
		MaxTokens:     &maxTokens,
		ThinkingLevel: &level, ToolChoice: &toolChoice,
	})
	encoded, err := MarshalJSON(request)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model":"gemini-4-hydrogen","store":false,"stream":true,` +
		`"system_instruction":"Be brief.",` +
		`"tools":[{"type":"function","name":"read_file","description":"Read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}],` +
		`"generation_config":{"thinking_level":"low","thinking_summaries":"auto","max_output_tokens":1000,"tool_choice":"auto"},` +
		`"input":[{"type":"user_input","content":[{"type":"text","text":"Hi"}]}]}`
	if string(encoded) != want {
		t.Fatalf("request =\n%s\nwant\n%s", encoded, want)
	}
}

// tool_choice is only sent with tools, and generation_config is omitted when
// it would be empty.
func TestGoogleInteractionsRequestOmitsEmptyGenerationConfig(t *testing.T) {
	model := googleInteractionsTestModel()
	toolChoice := "none"
	context := NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0}},
	})
	request := BuildGoogleInteractionsRequest(model, context, &GoogleInteractionsOptions{ToolChoice: &toolChoice})
	encoded, err := MarshalJSON(request)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatal(err)
	}
	if _, present := body["generation_config"]; present {
		t.Errorf("generation_config present without thinking, max tokens or tools: %s", encoded)
	}
}

func googleInteractionsSSEServer(t *testing.T, frames []string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		for _, frame := range frames {
			_, _ = io.WriteString(w, frame)
		}
	}))
}

func googleInteractionsFrame(event string, payload string) string {
	return "event: " + event + "\ndata: " + payload + "\n\n"
}

func googleInteractionsTestHeaders() ProviderHeaders {
	bearer := "Bearer token"
	return ProviderHeaders{"Authorization": &bearer}
}

// pi v1.10.0 e456b5e5d (api/google-interactions.ts stream/StepConverter): step
// events become one assistant message, and the interaction status maps to a
// stop reason.
func TestStreamGoogleInteractionsTurnsStepsIntoMessage(t *testing.T) {
	frames := []string{
		googleInteractionsFrame("step.start", `{"event_type":"step.start","index":0,"step":{"type":"thought"}}`),
		googleInteractionsFrame("step.delta", `{"event_type":"step.delta","index":0,"delta":{"type":"thought_summary","content":{"type":"text","text":"Need the file."}}}`),
		googleInteractionsFrame("step.delta", `{"event_type":"step.delta","index":0,"delta":{"type":"thought_signature","signature":"c2ln"}}`),
		googleInteractionsFrame("step.stop", `{"event_type":"step.stop","index":0}`),
		googleInteractionsFrame("step.start", `{"event_type":"step.start","index":1,"step":{"type":"model_output"}}`),
		googleInteractionsFrame("step.delta", `{"event_type":"step.delta","index":1,"delta":{"type":"text","text":"Reading it."}}`),
		googleInteractionsFrame("step.stop", `{"event_type":"step.stop","index":1}`),
		googleInteractionsFrame("step.start", `{"event_type":"step.start","index":2,"step":{"type":"function_call","id":"call_1","name":"read_file","arguments":{}}}`),
		googleInteractionsFrame("step.delta", `{"event_type":"step.delta","index":2,"delta":{"type":"arguments_delta","arguments":"{\"path\":"}}`),
		googleInteractionsFrame("step.delta", `{"event_type":"step.delta","index":2,"delta":{"type":"arguments_delta","arguments":"\"a.py\"}"}}`),
		googleInteractionsFrame("step.stop", `{"event_type":"step.stop","index":2}`),
		googleInteractionsFrame("interaction.completed", `{"event_type":"interaction.completed","interaction":{"status":"requires_action","usage":{"total_tokens":184,"total_input_tokens":114,"total_cached_tokens":10,"total_output_tokens":26,"total_thought_tokens":44}}}`),
		"event: done\ndata: [DONE]\n\n",
	}
	server := googleInteractionsSSEServer(t, frames)
	defer server.Close()
	model := googleInteractionsTestModel()
	model.BaseURL = server.URL

	message, err := StreamGoogleInteractions(model, googleInteractionsReplayContext(AssistantMessage{API: APIGoogleInteractions}), &GoogleInteractionsOptions{
		Headers: googleInteractionsTestHeaders(),
	}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.ErrorMessage != nil {
		t.Fatalf("stream failed: %s", *message.ErrorMessage)
	}

	want := ContentList{
		ThinkingContent{Thinking: "Need the file.", ThinkingSignature: new("c2ln")},
		TextContent{Text: "Reading it."},
		ToolCall{ID: "call_1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a.py"}`)},
	}
	encoded, _ := MarshalJSON(want)
	got, _ := MarshalJSON(message.Content)
	if string(got) != string(encoded) {
		t.Fatalf("content = %s, want %s", got, encoded)
	}
	if message.StopReason != StopToolUse {
		t.Errorf("stop reason = %q, want toolUse", message.StopReason)
	}
	if message.Usage.Input != 104 || message.Usage.CacheRead != 10 || message.Usage.Output != 70 ||
		message.Usage.Reasoning == nil || *message.Usage.Reasoning != 44 || message.Usage.TotalTokens != 184 {
		t.Errorf("usage = %+v", message.Usage)
	}
}

// pi v1.10.0 e456b5e5d: a stream that closes before interaction.completed is
// an interrupted turn, not a short answer.
func TestStreamGoogleInteractionsFailsBeforeCompleted(t *testing.T) {
	server := googleInteractionsSSEServer(t, []string{
		googleInteractionsFrame("step.start", `{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`),
		googleInteractionsFrame("step.delta", `{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"Partial"}}`),
	})
	defer server.Close()
	model := googleInteractionsTestModel()
	model.BaseURL = server.URL
	maxRetries := 0

	message, err := StreamGoogleInteractions(model, NormalizeContext(Context{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0},
	}}), &GoogleInteractionsOptions{
		Headers: googleInteractionsTestHeaders(), MaxRetries: &maxRetries,
	}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil || !strings.Contains(*message.ErrorMessage, "Google stream ended before interaction.completed") {
		t.Fatalf("message = %+v", message)
	}
}

// pi v1.10.0 e456b5e5d: streamSimple clamps the requested level to the model's
// support (Gemini 4 has no minimal) and sends only thinking level and the
// max-output ceiling in generation_config, never sampling settings.
func TestStreamGoogleInteractionsSimpleSendsThinkingLevel(t *testing.T) {
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	model := googleInteractionsTestModel()
	model.BaseURL = server.URL
	model.Reasoning = true
	model.ThinkingLevelMap = ThinkingLevelMap{ThinkMinimal: nil}
	maxRetries := 0
	temperature := 0.5

	full := &Tool{Name: "read_file", Description: "Read a file",
		Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)}
	message, err := StreamGoogleInteractionsSimple(model, NormalizeContext(Context{
		SystemPrompt: new("Be brief."),
		Tools:        []Tool{*full},
		Messages:     []Message{&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0}},
	}), &SimpleStreamOptions{
		Headers: googleInteractionsTestHeaders(), MaxRetries: &maxRetries, Temperature: &temperature,
		Reasoning: ThinkMinimal,
	}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.ErrorMessage == nil {
		t.Fatalf("stream did not surface the 500: %+v", message)
	}

	var sent struct {
		Model             string `json:"model"`
		Store             bool   `json:"store"`
		Stream            bool   `json:"stream"`
		SystemInstruction string `json:"system_instruction"`
		Tools             []struct {
			Type        string `json:"type"`
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"tools"`
		GenerationConfig map[string]json.RawMessage `json:"generation_config"`
	}
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatalf("request body: %v\n%s", err, body)
	}
	if sent.Model != "gemini-4-hydrogen" || sent.Store || !sent.Stream || sent.SystemInstruction != "Be brief." {
		t.Errorf("request shape = %+v", sent)
	}
	if len(sent.Tools) != 1 || sent.Tools[0].Type != "function" || sent.Tools[0].Name != "read_file" {
		t.Errorf("tools = %+v", sent.Tools)
	}
	if got := string(sent.GenerationConfig["thinking_level"]); got != `"low"` {
		t.Errorf("thinking_level = %s, want low", got)
	}
	if got := string(sent.GenerationConfig["thinking_summaries"]); got != `"auto"` {
		t.Errorf("thinking_summaries = %s, want auto", got)
	}
	if _, present := sent.GenerationConfig["temperature"]; present {
		t.Errorf("generation_config carries a sampling setting: %s", body)
	}
}

// pi v1.10.0 e456b5e5d: timeoutMs covers only the wait for the response
// headers.
func TestStreamGoogleInteractionsHeaderTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	defer server.Close()
	model := googleInteractionsTestModel()
	model.BaseURL = server.URL
	timeout, maxRetries := 20, 0

	message, err := StreamGoogleInteractions(model, NormalizeContext(Context{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0},
	}}), &GoogleInteractionsOptions{
		Headers: googleInteractionsTestHeaders(), TimeoutMs: &timeout, MaxRetries: &maxRetries,
	}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil || !strings.Contains(*message.ErrorMessage, "Google response headers timed out after 20ms") {
		t.Fatalf("message = %+v", message)
	}
}

// pi v1.10.0 e456b5e5d (api/google-interactions-errors.ts stream cases): the
// monthly allowance and a model outside the plan are not retried at request or
// agent level; a per-minute 429 is retried and the answer streams.
func TestStreamGoogleInteractionsRetryPolicy(t *testing.T) {
	success := []string{
		googleInteractionsFrame("step.start", `{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`),
		googleInteractionsFrame("step.delta", `{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"hello"}}`),
		googleInteractionsFrame("step.stop", `{"event_type":"step.stop","index":0}`),
		googleInteractionsFrame("interaction.completed", `{"event_type":"interaction.completed","interaction":{"status":"completed"}}`),
	}
	run := func(t *testing.T, firstStatus int, firstBody string, firstHeaders map[string]string) (int, *AssistantMessage) {
		t.Helper()
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if calls == 1 {
				for name, value := range firstHeaders {
					w.Header().Set(name, value)
				}
				w.WriteHeader(firstStatus)
				_, _ = io.WriteString(w, firstBody)
				return
			}
			w.Header().Set("content-type", "text/event-stream")
			for _, frame := range success {
				_, _ = io.WriteString(w, frame)
			}
		}))
		defer server.Close()
		model := googleInteractionsTestModel()
		model.BaseURL = server.URL
		maxRetries := 2
		message, err := StreamGoogleInteractions(model, NormalizeContext(Context{Messages: []Message{
			&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0},
		}}), &GoogleInteractionsOptions{
			Headers: googleInteractionsTestHeaders(), MaxRetries: &maxRetries,
		}).Result(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return calls, message
	}

	calls, message := run(t, 429, googleUltraAllowanceBody, nil)
	if calls != 1 || message.StopReason != StopError || message.ErrorMessage == nil ||
		!strings.Contains(*message.ErrorMessage, googleUltraAllowanceMessage) {
		t.Fatalf("allowance: calls = %d, message = %+v", calls, message)
	}
	if IsRetryableAssistantError(message) {
		t.Error("the monthly allowance is retryable at agent level")
	}

	calls, message = run(t, 429, googleUltraZeroLimitBody, nil)
	if calls != 1 || message.ErrorMessage == nil || !strings.Contains(*message.ErrorMessage, "is not available on the Google AI Ultra plan") {
		t.Fatalf("zero limit: calls = %d, message = %+v", calls, message)
	}
	if IsRetryableAssistantError(message) {
		t.Error("a model outside the plan is retryable at agent level")
	}

	calls, message = run(t, 429, `{"error":{"message":"Too many requests."}}`, map[string]string{"retry-after": "0"})
	if calls != 2 || message.StopReason != StopStop {
		t.Fatalf("per-minute: calls = %d, message = %+v", calls, message)
	}
	if len(message.Content) != 1 || message.Content[0].(TextContent).Text != "hello" {
		t.Fatalf("per-minute content = %+v", message.Content)
	}
}

// pi v1.10.0 e456b5e5d (api/google-interactions.ts stream): the retry closure
// reports every response through onResponse, successes included and final
// classified errors included.
func TestStreamGoogleInteractionsReportsTheResponse(t *testing.T) {
	server := googleInteractionsSSEServer(t, []string{
		googleInteractionsFrame("interaction.completed", `{"event_type":"interaction.completed","interaction":{"status":"completed"}}`),
	})
	defer server.Close()
	model := googleInteractionsTestModel()
	model.BaseURL = server.URL

	var responses []ProviderResponse
	message, err := StreamGoogleInteractions(model, NormalizeContext(Context{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0},
	}}), &GoogleInteractionsOptions{
		Headers:    googleInteractionsTestHeaders(),
		OnResponse: func(response ProviderResponse, _ *Model) { responses = append(responses, response) }}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopStop {
		t.Fatalf("stop reason = %q", message.StopReason)
	}
	if len(responses) != 1 || responses[0].Status != http.StatusOK {
		t.Fatalf("responses = %+v, want one 200", responses)
	}
}

// A final classified HTTP error is thrown after onResponse in the reference's
// retry closure, so the callback still sees the failed response.
func TestStreamGoogleInteractionsReportsAFinalErrorResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("content-type", "application/json")
		writer.WriteHeader(http.StatusTooManyRequests)
		_, _ = writer.Write([]byte(`{"error":{"message":"You've reached your monthly Google AI Ultra allowance in third-party apps."}}`))
	}))
	defer server.Close()
	model := googleInteractionsTestModel()
	model.BaseURL = server.URL

	var statuses []int
	message, err := StreamGoogleInteractions(model, NormalizeContext(Context{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0},
	}}), &GoogleInteractionsOptions{
		Headers: googleInteractionsTestHeaders(),
		OnResponse: func(response ProviderResponse, _ *Model) {
			statuses = append(statuses, response.Status)
		},
	}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopError {
		t.Fatalf("stop reason = %q, want error", message.StopReason)
	}
	if len(statuses) != 1 || statuses[0] != http.StatusTooManyRequests {
		t.Fatalf("onResponse statuses = %v, want [429]", statuses)
	}
}

// pi v1.10.0 e456b5e5d (api/google-interactions.ts stream): the loop stops at
// interaction.completed instead of reading until the body closes.
func TestStreamGoogleInteractionsStopsAtCompleted(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		for _, frame := range []string{
			googleInteractionsFrame("step.start", `{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`),
			googleInteractionsFrame("step.delta", `{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"Done"}}`),
			googleInteractionsFrame("step.stop", `{"event_type":"step.stop","index":0}`),
			googleInteractionsFrame("interaction.completed", `{"event_type":"interaction.completed","interaction":{"status":"completed"}}`),
		} {
			_, _ = io.WriteString(w, frame)
		}
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		// Keep the connection open: the next body read must never be needed.
		<-release
	}))
	defer server.Close()
	defer close(release)
	model := googleInteractionsTestModel()
	model.BaseURL = server.URL

	done := make(chan *AssistantMessage, 1)
	go func() {
		message, err := StreamGoogleInteractions(model, NormalizeContext(Context{Messages: []Message{
			&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0},
		}}), &GoogleInteractionsOptions{Headers: googleInteractionsTestHeaders()}).
			Result(context.Background())
		if err != nil {
			t.Error(err)
			done <- nil
			return
		}
		done <- message
	}()
	select {
	case message := <-done:
		if message == nil || message.StopReason != StopStop {
			t.Fatalf("message = %+v", message)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the stream waited for the body to close after interaction.completed")
	}
}

// Reference: pi v1.10.0 23b38e60d api/google-interactions.ts convertMessages
// and convertContent always write the content object's literal members:
// `{type:"text", text}` keeps an empty text and `{type:"image", mime_type,
// data}` keeps empty strings. Go omitempty dropped them from the request.
func TestGoogleInteractionsRequestKeepsEmptyContentFields(t *testing.T) {
	model := googleInteractionsTestModel()
	context := NormalizeContext(Context{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: ""}, Timestamp: 1},
		&UserMessage{Content: StringOrBlocks{Blocks: ContentList{
			ImageContent{MimeType: "", Data: ""},
		}}, Timestamp: 2},
	}})
	request := BuildGoogleInteractionsRequest(model, context, nil)
	encoded, err := MarshalJSON(request)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model":"gemini-4-hydrogen","store":false,"stream":true,"input":[` +
		`{"type":"user_input","content":[{"type":"text","text":""}]},` +
		`{"type":"user_input","content":[{"type":"image","mime_type":"","data":""}]}]}`
	if string(encoded) != want {
		t.Fatalf("request = %s\nwant      %s", encoded, want)
	}
}

// Reference: pi v1.10.0 23b38e60d api/google-interactions.ts throws
// GoogleInteractionsResponseError, which deliberately has no `body` field
// ("so normalizeProviderError keeps the readable message"). The port gave
// ProviderError the raw response body, so formatProviderError replaced the
// classified message with "<status>: <raw JSON>".
func TestStreamGoogleInteractionsErrorMessageMatchesClassifier(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{400, `{"error":{"message":"bad input","code":"invalid_request"}}`, "400 bad input"},
		{500, `{"error":{"message":"boom"}}`, "500 boom"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-type", "application/json")
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		model := googleInteractionsTestModel()
		model.BaseURL = server.URL
		maxRetries := 0
		message, err := StreamGoogleInteractions(model, NormalizeContext(Context{Messages: []Message{
			&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0},
		}}), &GoogleInteractionsOptions{Headers: googleInteractionsTestHeaders(), MaxRetries: &maxRetries}).
			Result(context.Background())
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
		if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != tc.want {
			t.Fatalf("status %d: message = %+v, want %q", tc.status, message, tc.want)
		}
	}
}

// Reference: pi v1.10.0 23b38e60d api/google-interactions.ts checks
// `if (!res.ok)` (2xx only) before returning the SSE response. The port checked
// only status >= 400, so 300 parsed the body as a stream and 304 ended as an
// interrupted stream instead of the classified HTTP error.
func TestStreamGoogleInteractionsHTTPStatusRequires2xx(t *testing.T) {
	const completed = `data: {"event_type":"interaction.completed","interaction":{"status":"completed"}}` + "\n\n"
	for _, tc := range []struct {
		status int
		body   string
		want   string
		reason string
	}{
		{300, completed, `300 data: {"event_type":"interaction.completed","interaction":{"status":"completed"}}`, StopError},
		{304, "", "304", StopError},
		{201, completed, "", StopStop},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("content-type", "text/event-stream")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			model := googleInteractionsTestModel()
			model.BaseURL = server.URL
			var statuses []int
			message, err := StreamGoogleInteractions(model, NormalizeContext(Context{Messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0},
			}}), &GoogleInteractionsOptions{
				Headers: googleInteractionsTestHeaders(),
				OnResponse: func(response ProviderResponse, _ *Model) {
					statuses = append(statuses, response.Status)
				},
			}).Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if message.StopReason != tc.reason {
				t.Fatalf("stopReason = %q, want %q; error=%v", message.StopReason, tc.reason, message.ErrorMessage)
			}
			if tc.want != "" {
				if message.ErrorMessage == nil || *message.ErrorMessage != tc.want {
					got := "<nil>"
					if message.ErrorMessage != nil {
						got = *message.ErrorMessage
					}
					t.Fatalf("errorMessage = %q, want %q", got, tc.want)
				}
			}
			if len(statuses) != 1 || statuses[0] != tc.status {
				t.Fatalf("onResponse statuses = %v, want [%d]", statuses, tc.status)
			}
		})
	}
}

// Reference: pi v1.10.0 23b38e60d api/google-interactions.ts checks
// `if (!response.body) throw new Error(`${model.provider} response has no body`)`
// after the fetch before pushing the start event. Go's HTTP body for 204/205
// is an empty reader rather than nil, so the port pushed start and reported
// "Google stream ended before interaction.completed".
func TestStreamGoogleInteractionsNoBodyStatuses(t *testing.T) {
	for _, status := range []int{204, 205} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
			}))
			defer server.Close()
			model := googleInteractionsTestModel()
			model.BaseURL = server.URL
			stream := StreamGoogleInteractions(model, NormalizeContext(Context{Messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0},
			}}), &GoogleInteractionsOptions{Headers: googleInteractionsTestHeaders()})
			message, err := stream.Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if message.StopReason != StopError || message.ErrorMessage == nil ||
				*message.ErrorMessage != "google-ai-ultra response has no body" {
				t.Fatalf("message = %+v", message)
			}
			var events []string
			for {
				event, ok := stream.Next(context.Background())
				if !ok {
					break
				}
				events = append(events, event.Type)
			}
			if len(events) != 1 || events[0] != EventError {
				t.Fatalf("events = %v, want [error]", events)
			}
		})
	}
}

// Reference: pi v1.10.0 23b38e60d api/google-interactions.ts readSseEvents
// parses each event with strict JSON.parse(data). The port used
// ParseJSONWithRepair, so a malformed event such as a bad string escape was
// repaired and streamed instead of failing the turn.
func TestStreamGoogleInteractionsRejectsMalformedJSONEvent(t *testing.T) {
	frames := []string{
		googleInteractionsFrame("step.start", `{"event_type":"step.start","index":0,"step":{"type":"model_output","name":"bad\q"}}`),
		googleInteractionsFrame("step.delta", `{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"done"}}`),
		googleInteractionsFrame("interaction.completed", `{"event_type":"interaction.completed","interaction":{"status":"completed"}}`),
	}
	server := googleInteractionsSSEServer(t, frames)
	defer server.Close()
	model := googleInteractionsTestModel()
	model.BaseURL = server.URL
	message, err := StreamGoogleInteractions(model, NormalizeContext(Context{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0},
	}}), &GoogleInteractionsOptions{Headers: googleInteractionsTestHeaders()}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil {
		t.Fatalf("stopReason = %q, message = %+v; want malformed event error", message.StopReason, message)
	}
	if len(message.Content) != 0 {
		t.Fatalf("malformed event still produced content: %+v", message.Content)
	}
}

// Reference: pi v1.11.0 968e93846 api/google-interactions.ts StepConverter
// throws new Error(event.error?.message ?? "Google stream error"). An error
// event carrying an empty string message must keep "", not fall back to the
// generic text.
func TestStreamGoogleInteractionsKeepsAnEmptyErrorMessage(t *testing.T) {
	frames := []string{
		googleInteractionsFrame("error", `{"event_type":"error","index":0,"error":{"message":""}}`),
	}
	server := googleInteractionsSSEServer(t, frames)
	defer server.Close()
	model := googleInteractionsTestModel()
	model.BaseURL = server.URL
	message, err := StreamGoogleInteractions(model, NormalizeContext(Context{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "Hi"}, Timestamp: 0},
	}}), &GoogleInteractionsOptions{Headers: googleInteractionsTestHeaders()}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != "" {
		t.Fatalf("stopReason = %q, errorMessage = %v; want error with empty message", message.StopReason, message.ErrorMessage)
	}
}
