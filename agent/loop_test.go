package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

// Port of the core subset of packages/agent/test/agent-loop.test.ts.

func createModel() *ai.Model {
	return &ai.Model{
		ID: "mock", Name: "mock", API: "openai-responses", Provider: "openai",
		BaseURL: "https://example.invalid", Reasoning: false, Input: []string{"text"},
		Cost:          ai.ModelCost{ModelCostRates: ai.ModelCostRates{}},
		ContextWindow: 8192, MaxTokens: 2048,
	}
}

func createAssistantMessage(content ai.ContentList, stopReason ai.StopReason) *ai.AssistantMessage {
	if stopReason == "" {
		stopReason = ai.StopStop
	}
	return &ai.AssistantMessage{
		Content: content, API: "openai-responses", Provider: "openai", Model: "mock",
		StopReason: stopReason, Timestamp: time.Now().UnixMilli(),
	}
}

func createUserMessage(text string) *ai.UserMessage {
	return &ai.UserMessage{Content: ai.StringOrBlocks{Text: text}, Timestamp: time.Now().UnixMilli()}
}

// mockStreamFn builds a StreamFn that yields scripted assistant messages.
func mockStreamFn(responses ...*ai.AssistantMessage) (StreamFn, *int) {
	calls := 0
	var mu sync.Mutex
	return func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			mu.Lock()
			var response *ai.AssistantMessage
			if len(responses) > 0 {
				response = responses[0]
				responses = responses[1:]
			}
			calls++
			mu.Unlock()
			if response == nil {
				// Exhausted script: end with a plain stop (keeps the loop
				// from hanging on a mis-scripted test).
				response = createAssistantMessage(ai.ContentList{ai.TextContent{Text: "(script exhausted)"}}, ai.StopStop)
			}
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: response.StopReason, Message: response})
		}()
		return stream
	}, &calls
}

func drainAgentStream(t *testing.T, stream *ai.EventStream[AgentEvent, []ai.Message]) ([]AgentEvent, []ai.Message) {
	t.Helper()
	var events []AgentEvent
	for {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		events = append(events, event)
	}
	messages, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return events, messages
}

func TestAgentLoopEventSequence(t *testing.T) {
	streamFn, _ := mockStreamFn(createAssistantMessage(ai.ContentList{ai.TextContent{Text: "Hi there!"}}, ai.StopStop))
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: defaultConvertToLlm}

	stream := AgentLoop(nil, []ai.Message{createUserMessage("Hello")}, AgentContext{Tools: nil}, config, streamFn)
	events, messages := drainAgentStream(t, stream)

	if len(messages) != 2 || ai.RoleOf(messages[0]) != "user" || ai.RoleOf(messages[1]) != "assistant" {
		t.Fatalf("messages = %v", messageRoles(messages))
	}
	var eventTypes []string
	for _, e := range events {
		eventTypes = append(eventTypes, e.Type)
	}
	wantEvents := []string{AgentStart, TurnStart, MessageStart, MessageEnd, MessageStart, MessageEnd, TurnEnd, AgentEnd}
	if !slices.Equal(eventTypes, wantEvents) {
		t.Fatalf("events = %v, want %v", eventTypes, wantEvents)
	}
}

func messageRoles(messages []ai.Message) []string {
	var out []string
	for _, m := range messages {
		out = append(out, ai.RoleOf(m))
	}
	return out
}

func TestAgentLoopProviderContextFromTranscriptOnly(t *testing.T) {
	initialSystem := &ai.SystemMessage{Content: ai.StringOrBlocks{Text: "Transcript prompt"}, Timestamp: 1}
	var captured ai.TranscriptContext
	streamFn := func(model *ai.Model, providerContext ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		captured = providerContext
		stream := ai.NewAssistantMessageEventStream()
		stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop,
			Message: createAssistantMessage(ai.ContentList{ai.TextContent{Text: "done"}}, ai.StopStop)})
		return stream
	}
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: defaultConvertToLlm}
	stream := AgentLoop(nil, []ai.Message{initialSystem, createUserMessage("Hello")}, AgentContext{}, config, streamFn)
	drainAgentStream(t, stream)

	// The provider receives a transcript: no top-level prompt or tool fields.
	if fields := reflect.VisibleFields(reflect.TypeOf(captured)); len(fields) != 1 || fields[0].Name != "Messages" {
		t.Fatalf("transcript fields = %v, want only Messages", fields)
	}
	if captured.Messages[0] != ai.Message(initialSystem) {
		t.Fatal("transcript must carry the caller's system message first")
	}
}

func TestAgentLoopCustomMessagesViaConvertToLlm(t *testing.T) {
	notification := &ai.CustomMessage{Role: "notification", Content: json.RawMessage(`"This is a notification"`), Timestamp: time.Now().UnixMilli()}
	var convertedRoles []string
	converter := func(messages []ai.Message) []ai.Message {
		var out []ai.Message
		for _, m := range messages {
			if ai.RoleOf(m) == "notification" {
				continue
			}
			convertedRoles = append(convertedRoles, ai.RoleOf(m))
			out = append(out, m)
		}
		return out
	}
	streamFn, _ := mockStreamFn(createAssistantMessage(ai.ContentList{ai.TextContent{Text: "Response"}}, ai.StopStop))
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: converter}

	stream := AgentLoop(nil, []ai.Message{createUserMessage("Hello")}, AgentContext{Messages: []ai.Message{notification}}, config, streamFn)
	drainAgentStream(t, stream)

	// The notification was filtered out; only the user message converted.
	if want := []string{"user"}; !slices.Equal(convertedRoles, want) {
		t.Fatalf("converted = %v, want %v", convertedRoles, want)
	}
}

func TestAgentLoopToolCallsAndResults(t *testing.T) {
	toolCalled := false
	tool := AgentTool{
		Name: "echo", Description: "echo", Parameters: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`),
		Label: "Echo",
		Execute: func(ctx context.Context, toolCallID string, params json.RawMessage, onUpdate func(AgentToolResult)) (AgentToolResult, error) {
			toolCalled = true
			var args map[string]any
			json.Unmarshal(params, &args)
			if args["text"] != "hi" {
				return AgentToolResult{}, fmt.Errorf("bad args: %s", params)
			}
			return AgentToolResult{
				Content: []ai.Content{ai.TextContent{Text: "echoed: hi"}},
				Details: json.RawMessage(`{"got":"hi"}`),
			}, nil
		},
	}
	assistant := createAssistantMessage(ai.ContentList{
		ai.ToolCall{ID: "tc1", Name: "echo", Arguments: json.RawMessage(`{"text":"hi"}`)},
	}, ai.StopToolUse)
	followUp := createAssistantMessage(ai.ContentList{ai.TextContent{Text: "done"}}, ai.StopStop)
	scripted, calls := mockStreamFn(assistant, followUp)
	var transcripts []ai.TranscriptContext
	streamFn := func(model *ai.Model, providerContext ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		transcripts = append(transcripts, providerContext)
		return scripted(model, providerContext, options)
	}

	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: defaultConvertToLlm}
	stream := AgentLoop(nil, []ai.Message{createUserMessage("run")}, AgentContext{Tools: []AgentTool{tool}}, config, streamFn)
	_, messages := drainAgentStream(t, stream)

	if !toolCalled {
		t.Fatal("tool not executed")
	}
	if *calls != 2 {
		t.Fatalf("stream calls = %d; want 2 (tool loop)", *calls)
	}
	// declareToolChanges emits a system message declaring the executable tools.
	if got, want := messageRoles(messages), []string{"system", "user", "assistant", "toolResult", "assistant"}; !slices.Equal(got, want) {
		t.Fatalf("messages = %v, want %v", got, want)
	}
	toolResult, ok := messages[3].(*ai.ToolResultMessage)
	if !ok || toolResult.ToolName != "echo" || toolResult.IsError {
		t.Fatalf("toolResult = %+v", messages[2])
	}
	if text := toolResult.Content[0].(ai.TextContent).Text; text != "echoed: hi" {
		t.Fatalf("tool text = %q", text)
	}
	// The second LLM call sees the tool result in its transcript.
	if len(transcripts) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(transcripts))
	}
	second := transcripts[1].Messages
	if len(second) == 0 {
		t.Fatal("the second request carried no transcript")
	}
	if last, ok := second[len(second)-1].(*ai.ToolResultMessage); !ok || last.ToolName != "echo" ||
		last.ToolCallID != "tc1" || last.IsError {
		t.Fatalf("second request ended with %#v, want the echo tool result", second[len(second)-1])
	}
}

func TestAgentLoopTruncatedToolCallsFail(t *testing.T) {
	assistant := createAssistantMessage(ai.ContentList{
		ai.ToolCall{ID: "tc1", Name: "echo", Arguments: json.RawMessage(`{"text":"hi"}`)},
	}, ai.StopLength)
	streamFn, _ := mockStreamFn(assistant)
	tool := AgentTool{
		Name: "echo", Description: "", Parameters: json.RawMessage(`{}`), Label: "echo",
		Execute: func(context.Context, string, json.RawMessage, func(AgentToolResult)) (AgentToolResult, error) {
			t.Fatal("tool must not execute on a truncated message")
			return AgentToolResult{}, nil
		},
	}
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: defaultConvertToLlm}
	stream := AgentLoop(nil, []ai.Message{createUserMessage("run")}, AgentContext{Tools: []AgentTool{tool}}, config, streamFn)
	events, messages := drainAgentStream(t, stream)

	toolResult := messages[3].(*ai.ToolResultMessage)
	if !toolResult.IsError {
		t.Fatal("truncated tool call must fail")
	}
	// The failure text explains the token limit.
	text := toolResult.Content[0].(ai.TextContent).Text
	if !strings.Contains(text, "output token limit") {
		t.Fatalf("text = %q", text)
	}
	// tool_execution_start/end still emitted.
	starts, ends := 0, 0
	for _, e := range events {
		if e.Type == ToolExecutionStart {
			starts++
		}
		if e.Type == ToolExecutionEnd {
			ends++
		}
	}
	if starts != 1 || ends != 1 {
		t.Fatalf("execution events = %d/%d", starts, ends)
	}
}

func TestAgentLoopParallelCompletionOrderVsSourceOrder(t *testing.T) {
	// Upstream: "should emit tool_execution_end in completion order but
	// persist tool results in source order".
	var mu sync.Mutex
	var endOrder []string
	slow := AgentTool{
		Name: "slow", Description: "", Parameters: json.RawMessage(`{}`), Label: "slow",
		Execute: func(context.Context, string, json.RawMessage, func(AgentToolResult)) (AgentToolResult, error) {
			time.Sleep(80 * time.Millisecond)
			mu.Lock()
			endOrder = append(endOrder, "slow")
			mu.Unlock()
			return AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "slow"}}, Details: json.RawMessage(`{}`)}, nil
		},
	}
	fast := AgentTool{
		Name: "fast", Description: "", Parameters: json.RawMessage(`{}`), Label: "fast",
		Execute: func(context.Context, string, json.RawMessage, func(AgentToolResult)) (AgentToolResult, error) {
			mu.Lock()
			endOrder = append(endOrder, "fast")
			mu.Unlock()
			return AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "fast"}}, Details: json.RawMessage(`{}`)}, nil
		},
	}
	assistant := createAssistantMessage(ai.ContentList{
		ai.ToolCall{ID: "s1", Name: "slow", Arguments: json.RawMessage(`{}`)},
		ai.ToolCall{ID: "f1", Name: "fast", Arguments: json.RawMessage(`{}`)},
	}, ai.StopToolUse)
	streamFn, _ := mockStreamFn(assistant, createAssistantMessage(ai.ContentList{ai.TextContent{Text: "ok"}}, ai.StopStop))
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: defaultConvertToLlm}
	stream := AgentLoop(nil, []ai.Message{createUserMessage("run")}, AgentContext{Tools: []AgentTool{slow, fast}}, config, streamFn)
	events, messages := drainAgentStream(t, stream)

	if want := []string{"fast", "slow"}; !slices.Equal(endOrder, want) {
		t.Fatalf("endOrder = %v; want %v", endOrder, want)
	}
	// Persisted tool results are in assistant source order: slow, fast.
	// (messages[2] is declareToolChanges' system message.)
	r1 := messages[3].(*ai.ToolResultMessage)
	r2 := messages[4].(*ai.ToolResultMessage)
	if r1.ToolName != "slow" || r2.ToolName != "fast" {
		t.Fatalf("source order = %s, %s", r1.ToolName, r2.ToolName)
	}
	// tool_execution_end events fired in completion order.
	var endEvents []string
	for _, e := range events {
		if e.Type == ToolExecutionEnd {
			endEvents = append(endEvents, e.ToolName)
		}
	}
	if want := []string{"fast", "slow"}; !slices.Equal(endEvents, want) {
		t.Fatalf("end events = %v; want %v (completion order)", endEvents, want)
	}
}

func TestAgentLoopSequentialForcedByExecutionMode(t *testing.T) {
	var mu sync.Mutex
	running := 0
	maxConcurrent := 0
	seqTool := AgentTool{
		Name: "seq", Description: "", Parameters: json.RawMessage(`{}`), Label: "seq",
		ExecutionMode: ToolExecutionSequential,
		Execute: func(context.Context, string, json.RawMessage, func(AgentToolResult)) (AgentToolResult, error) {
			mu.Lock()
			running++
			maxConcurrent = max(maxConcurrent, running)
			mu.Unlock()
			time.Sleep(30 * time.Millisecond)
			mu.Lock()
			running--
			mu.Unlock()
			return AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "x"}}, Details: json.RawMessage(`{}`)}, nil
		},
	}
	assistant := createAssistantMessage(ai.ContentList{
		ai.ToolCall{ID: "a", Name: "seq", Arguments: json.RawMessage(`{}`)},
		ai.ToolCall{ID: "b", Name: "seq", Arguments: json.RawMessage(`{}`)},
	}, ai.StopToolUse)
	streamFn, _ := mockStreamFn(assistant, createAssistantMessage(ai.ContentList{ai.TextContent{Text: "ok"}}, ai.StopStop))
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: defaultConvertToLlm}
	stream := AgentLoop(nil, []ai.Message{createUserMessage("run")}, AgentContext{Tools: []AgentTool{seqTool}}, config, streamFn)
	drainAgentStream(t, stream)
	if maxConcurrent != 1 {
		t.Fatalf("maxConcurrent = %d; want 1 (sequential)", maxConcurrent)
	}
}

func TestAgentLoopTerminateBatch(t *testing.T) {
	// All tools terminate → the loop stops after the batch.
	terminating := AgentTool{
		Name: "stop", Description: "", Parameters: json.RawMessage(`{}`), Label: "stop",
		Execute: func(context.Context, string, json.RawMessage, func(AgentToolResult)) (AgentToolResult, error) {
			return AgentToolResult{
				Content: []ai.Content{ai.TextContent{Text: "stopping"}}, Details: json.RawMessage(`{}`), Terminate: true,
			}, nil
		},
	}
	assistant := createAssistantMessage(ai.ContentList{
		ai.ToolCall{ID: "a", Name: "stop", Arguments: json.RawMessage(`{}`)},
	}, ai.StopToolUse)
	streamFn, calls := mockStreamFn(assistant)
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: defaultConvertToLlm}
	stream := AgentLoop(nil, []ai.Message{createUserMessage("run")}, AgentContext{Tools: []AgentTool{terminating}}, config, streamFn)
	events, _ := drainAgentStream(t, stream)
	if *calls != 1 {
		t.Fatalf("calls = %d; want 1 (terminated after batch)", *calls)
	}
	var agentEnds int
	for _, e := range events {
		if e.Type == AgentEnd {
			agentEnds++
		}
	}
	if agentEnds != 1 {
		t.Fatal("agent_end expected")
	}
}

func TestAgentLoopSteeringAndFollowUp(t *testing.T) {
	// Steering messages injected between turns; follow-ups continue the run.
	assistant1 := createAssistantMessage(ai.ContentList{ai.TextContent{Text: "first"}}, ai.StopStop)
	assistant2 := createAssistantMessage(ai.ContentList{ai.TextContent{Text: "second"}}, ai.StopStop)
	assistant3 := createAssistantMessage(ai.ContentList{ai.TextContent{Text: "third"}}, ai.StopStop)
	streamFn, calls := mockStreamFn(assistant1, assistant2, assistant3)

	steerings := [][]ai.Message{
		{createUserMessage("steer")},
		{createUserMessage("steer2")},
		nil,
	}
	followUps := [][]ai.Message{
		{createUserMessage("follow-up")},
		nil,
	}
	config := &AgentLoopConfig{
		Model: createModel(), ConvertToLlm: defaultConvertToLlm,
		GetSteeringMessages: func(ctx context.Context) ([]ai.Message, error) {
			if len(steerings) == 0 {
				return nil, nil
			}
			msgs := steerings[0]
			steerings = steerings[1:]
			return msgs, nil
		},
		GetFollowUpMessages: func(ctx context.Context) ([]ai.Message, error) {
			if len(followUps) == 0 {
				return nil, nil
			}
			msgs := followUps[0]
			followUps = followUps[1:]
			return msgs, nil
		},
	}
	stream := AgentLoop(nil, []ai.Message{createUserMessage("start")}, AgentContext{}, config, streamFn)
	events, messages := drainAgentStream(t, stream)

	if *calls != 3 {
		t.Fatalf("calls = %d; want 3 (steer + follow-up continue the run)", *calls)
	}
	// The loop polls steering AT START (upstream runLoop) and again after
	// each turn: user(start), user(steer), assistant, user(steer2),
	// assistant, user(follow-up), assistant.
	if got, want := messageRoles(messages), []string{"user", "user", "assistant", "user", "assistant", "user", "assistant"}; !slices.Equal(got, want) {
		t.Fatalf("messages = %v, want %v", got, want)
	}
	var agentEnds int
	for _, e := range events {
		if e.Type == AgentEnd {
			agentEnds++
		}
	}
	if agentEnds != 1 {
		t.Fatal("exactly one agent_end")
	}
}

func TestAgentLoopErrorTerminates(t *testing.T) {
	errored := createAssistantMessage(nil, ai.StopError)
	msgText := "provider down"
	errored.ErrorMessage = &msgText
	streamFn, calls := mockStreamFn(errored)
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: defaultConvertToLlm}
	stream := AgentLoop(nil, []ai.Message{createUserMessage("run")}, AgentContext{}, config, streamFn)
	events, messages := drainAgentStream(t, stream)
	if *calls != 1 || len(messages) != 2 {
		t.Fatalf("calls=%d messages=%v", *calls, messageRoles(messages))
	}
	var turnEnds, agentEnds int
	for _, e := range events {
		switch e.Type {
		case TurnEnd:
			turnEnds++
		case AgentEnd:
			agentEnds++
		}
	}
	if turnEnds != 1 || agentEnds != 1 {
		t.Fatalf("turnEnds=%d agentEnds=%d", turnEnds, agentEnds)
	}
}

func TestAgentLoopContinueValidation(t *testing.T) {
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: defaultConvertToLlm}
	streamFn, _ := mockStreamFn()

	// Empty context panics.
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic on empty context")
			}
		}()
		AgentLoopContinue(nil, AgentContext{}, config, streamFn)
	}()

	// Assistant-tail context panics.
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic on assistant tail")
			}
		}()
		AgentLoopContinue(nil, AgentContext{Messages: []ai.Message{
			createAssistantMessage(ai.ContentList{ai.TextContent{Text: "x"}}, ai.StopStop),
		}}, config, streamFn)
	}()
}

func TestAgentLoopContinueRunsFromContext(t *testing.T) {
	// Retry semantics: context already has the user message; the loop
	// continues without a prompt and without re-emitting it as a prompt run.
	streamFn, calls := mockStreamFn(createAssistantMessage(ai.ContentList{ai.TextContent{Text: "retry"}}, ai.StopStop))
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: defaultConvertToLlm}
	stream := AgentLoopContinue(nil, AgentContext{Messages: []ai.Message{createUserMessage("run")}}, config, streamFn)
	events, messages := drainAgentStream(t, stream)
	if *calls != 1 || len(messages) != 1 {
		t.Fatalf("calls=%d messages=%v", *calls, messageRoles(messages))
	}
	// No message events for the pre-existing context message.
	for _, e := range events {
		if e.Type == MessageStart && ai.RoleOf(e.Message) == "user" {
			t.Fatal("continue must not re-emit context messages")
		}
	}
}

// TestRunAgentLoopFailsWhenTheStreamEndsWithoutATerminalEvent pins pi v1.5.2
// (b4afdddf) packages/agent/src/agent-loop.ts streamAssistantResponse: after
// `for await (const event of response)` the loop awaits `response.result()`,
// which resolves undefined for a stream that ended with no done/error event, and
// `Object.assign(undefined, {...})` throws, so the run fails. The port awaited
// its result on a context that ignores cancellation, so a custom stream function
// that ends its stream empty blocked the loop forever instead of failing it.
func TestRunAgentLoopFailsWhenTheStreamEndsWithoutATerminalEvent(t *testing.T) {
	streamFn := func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		stream := ai.NewAssistantMessageEventStream()
		stream.End(nil)
		return stream
	}
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: defaultConvertToLlm}

	type outcome struct {
		messages []ai.Message
		panicked any
	}
	done := make(chan outcome, 1)
	go func() {
		var result outcome
		func() {
			defer func() { result.panicked = recover() }()
			result.messages = RunAgentLoop(
				context.Background(),
				[]ai.Message{createUserMessage("hello")},
				AgentContext{},
				config,
				func(AgentEvent) error { return nil },
				streamFn,
			)
		}()
		done <- result
	}()

	select {
	case result := <-done:
		if result.panicked == nil {
			t.Fatalf("a stream without a terminal event returned %d messages instead of failing", len(result.messages))
		}
		if message, ok := result.panicked.(error); !ok || !strings.Contains(message.Error(), "terminal") {
			t.Fatalf("failure = %v, want an error naming the missing terminal event", result.panicked)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the loop blocked on a stream that ended without a terminal event")
	}
}

// Go content lists allow a *ai.ToolCall wherever an ai.ToolCall is valid; the
// loop must dispatch both pointer and value tool-call blocks.
func TestRunAgentLoopExecutesPointerToolCalls(t *testing.T) {
	executed := 0
	tool := AgentTool{
		Name: "probe", Parameters: json.RawMessage(`{"type":"object"}`),
		Execute: func(context.Context, string, json.RawMessage, func(AgentToolResult)) (AgentToolResult, error) {
			executed++
			return AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "ok"}}}, nil
		},
	}
	assistant := createAssistantMessage(ai.ContentList{
		&ai.ToolCall{ID: "ptr", Name: "probe", Arguments: json.RawMessage(`{}`)},
	}, ai.StopToolUse)
	streamFn, _ := mockStreamFn(assistant, createAssistantMessage(ai.ContentList{ai.TextContent{Text: "done"}}, ai.StopStop))
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: func(messages []ai.Message) []ai.Message { return messages }}
	messages := RunAgentLoop(context.Background(), []ai.Message{createUserMessage("hi")}, AgentContext{Tools: []AgentTool{tool}}, config,
		func(AgentEvent) error { return nil }, streamFn)
	if executed != 1 {
		t.Fatalf("tool executed %d times, want 1", executed)
	}
	found := false
	for _, message := range messages {
		if result, ok := message.(*ai.ToolResultMessage); ok && result.ToolCallID == "ptr" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no tool result for the pointer tool call: %+v", messages)
	}
}

// Go content lists accept *ai.TextContent and *ai.ImageContent as well as the
// value forms; the tool result message must keep both.
func TestCreateToolResultMessageKeepsPointerContent(t *testing.T) {
	message := createToolResultMessage(finalizedToolCallOutcome{
		result: AgentToolResult{Content: []ai.Content{
			&ai.TextContent{Text: "hi"},
			&ai.ImageContent{Data: "AAAA", MimeType: "image/png"},
		}},
	})
	if len(message.Content) != 2 {
		t.Fatalf("tool result content = %#v, want the pointer text and image", message.Content)
	}
	if text, ok := message.Content[0].(ai.TextContent); !ok || text.Text != "hi" {
		t.Fatalf("content[0] = %#v, want text hi", message.Content[0])
	}
	if image, ok := message.Content[1].(ai.ImageContent); !ok || image.MimeType != "image/png" {
		t.Fatalf("content[1] = %#v, want image", message.Content[1])
	}
}

// Reference: pi v1.10.0 (23b38e60d) packages/agent/src/agent-loop.ts
// streamAssistantResponse emits message_start with a shallow copy of the final
// message when the stream sent done/error without a start event. The port passed
// the same pointer used for message_end and the transcript, so a listener that
// mutated the message_start event corrupted the stored assistant message.
func TestStreamAssistantWithoutStartSnapshotsMessageStart(t *testing.T) {
	final := createAssistantMessage(ai.ContentList{ai.TextContent{Text: "original"}}, ai.StopStop)
	streamFn := func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		stream := ai.NewAssistantMessageEventStream()
		stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: final})
		return stream
	}
	config := &AgentLoopConfig{Model: createModel(), ConvertToLlm: defaultConvertToLlm}
	messages := RunAgentLoop(context.Background(), []ai.Message{createUserMessage("hi")}, AgentContext{}, config, func(event AgentEvent) error {
		if event.Type == MessageStart {
			if assistant, ok := event.Message.(*ai.AssistantMessage); ok {
				assistant.Model = "mutated"
				assistant.Content = ai.ContentList{ai.TextContent{Text: "mutated"}}
			}
		}
		return nil
	}, streamFn)
	assistant, ok := messages[len(messages)-1].(*ai.AssistantMessage)
	if !ok {
		t.Fatalf("last message = %T, want assistant", messages[len(messages)-1])
	}
	if assistant.Model != "mock" || len(assistant.Content) != 1 ||
		assistant.Content[0].(ai.TextContent).Text != "original" {
		t.Fatalf("stored assistant was mutated through message_start: %+v", assistant)
	}
}
