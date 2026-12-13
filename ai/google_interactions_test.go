package ai

import (
	"encoding/json"
	"testing"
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
		StreamOptions: StreamOptions{MaxTokens: &maxTokens},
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
