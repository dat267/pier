package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dat267/pier/ai"
)

// Upstream agent-loop.ts exports runToolCall with the same validation and hook pipeline.
func TestRunToolCallPreservesReturnedErrorFlag(t *testing.T) {
	toolCall := ai.ToolCall{ID: "tc", Name: "error", Arguments: json.RawMessage(`{}`)}
	assistant := createAssistantMessage(ai.ContentList{toolCall}, ai.StopToolUse)
	tool := AgentTool{
		Name: "error", Parameters: json.RawMessage(`{"type":"object"}`),
		Execute: func(context.Context, string, json.RawMessage, func(AgentToolResult)) (AgentToolResult, error) {
			return AgentToolResult{IsError: true, Content: []ai.Content{ai.TextContent{Text: "reported error"}}}, nil
		},
	}
	outcome := RunToolCall(toolCall, RunToolCallOptions{
		Tools: []AgentTool{tool}, AssistantMessage: assistant,
	})
	if !outcome.IsError {
		t.Fatalf("tool result IsError = false, want true: %+v", outcome)
	}
}

// Upstream agent-loop.ts exports runToolCall with the same validation and hook pipeline.
func TestRunToolCallUsesHooksAndStreamsUpdates(t *testing.T) {
	var beforeCalled, afterCalled bool
	var updateText string
	toolCall := ai.ToolCall{ID: "tc", Name: "echo", Arguments: json.RawMessage(`{"text":"hello"}`)}
	assistant := createAssistantMessage(ai.ContentList{toolCall}, ai.StopToolUse)
	tool := AgentTool{
		Name: "echo", Parameters: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`),
		Execute: func(_ context.Context, _ string, args json.RawMessage, onUpdate func(AgentToolResult)) (AgentToolResult, error) {
			if string(args) != `{"text":"hello"}` {
				t.Fatalf("validated args = %s", args)
			}
			onUpdate(AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "working"}}})
			return AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "done"}}, Details: json.RawMessage(`{"original":true}`)}, nil
		},
	}
	outcome := RunToolCall(toolCall, RunToolCallOptions{
		Tools: []AgentTool{tool}, AssistantMessage: assistant,
		Context: AgentContext{Messages: []ai.Message{createUserMessage("prompt")}},
		Signal:  context.Background(),
		BeforeToolCall: func(_ context.Context, call *BeforeToolCallContext) (*BeforeToolCallResult, error) {
			beforeCalled = call.ToolCall.ID == "tc" && string(call.Args) == `{"text":"hello"}`
			return nil, nil
		},
		AfterToolCall: func(_ context.Context, call *AfterToolCallContext) (*AfterToolCallResult, error) {
			afterCalled = call.ToolCall.ID == "tc" && !call.IsError
			return &AfterToolCallResult{Content: []ai.Content{ai.TextContent{Text: "overridden"}}, HasContent: true}, nil
		},
		OnUpdate: func(result AgentToolResult) {
			updateText = result.Content[0].(ai.TextContent).Text
		},
	})
	if !beforeCalled || !afterCalled || updateText != "working" {
		t.Fatalf("hooks/update = before:%v after:%v update:%q", beforeCalled, afterCalled, updateText)
	}
	if outcome.ToolCall.ID != "tc" || outcome.IsError || outcome.Result.Content[0].(ai.TextContent).Text != "overridden" {
		t.Fatalf("outcome = %+v", outcome)
	}
}

// Reference: pi v1.10.0 (23b38e60d) packages/agent/src/agent-loop.ts
// runToolCall passes options.context to prepareToolCall and options.tools as a
// separate lookup list, so hooks see the caller's context unchanged. The port
// copied options.Tools into its hook context.
func TestRunToolCallHooksSeeCallerContextWithoutOptionsTools(t *testing.T) {
	hookTool := AgentTool{Name: "from-context", Parameters: json.RawMessage(`{"type":"object"}`)}
	runTool := AgentTool{
		Name: "run", Parameters: json.RawMessage(`{"type":"object"}`),
		Execute: func(context.Context, string, json.RawMessage, func(AgentToolResult)) (AgentToolResult, error) {
			return AgentToolResult{}, nil
		},
	}
	var beforeTools, afterTools []AgentTool
	RunToolCall(ai.ToolCall{ID: "tc", Name: "run", Arguments: json.RawMessage(`{}`)}, RunToolCallOptions{
		Tools:   []AgentTool{runTool},
		Context: AgentContext{Messages: []ai.Message{createUserMessage("prompt")}, Tools: []AgentTool{hookTool}},
		BeforeToolCall: func(_ context.Context, call *BeforeToolCallContext) (*BeforeToolCallResult, error) {
			beforeTools = call.Context.Tools
			return nil, nil
		},
		AfterToolCall: func(_ context.Context, call *AfterToolCallContext) (*AfterToolCallResult, error) {
			afterTools = call.Context.Tools
			return nil, nil
		},
	})
	if len(beforeTools) != 1 || beforeTools[0].Name != "from-context" {
		t.Fatalf("beforeToolCall context tools = %+v, want caller context tools", beforeTools)
	}
	if len(afterTools) != 1 || afterTools[0].Name != "from-context" {
		t.Fatalf("afterToolCall context tools = %+v, want caller context tools", afterTools)
	}
}

// pi v1.11.0 c97567e53 packages/agent/src/agent-loop.ts: a call naming a tool
// the loop does not have uses MissingToolError's text, else not found.
func TestRunToolCallUsesMissingToolError(t *testing.T) {
	assistant := createAssistantMessage(ai.ContentList{
		ai.ToolCall{ID: "a", Name: "hidden", Arguments: json.RawMessage(`{}`)},
		ai.ToolCall{ID: "b", Name: "missing", Arguments: json.RawMessage(`{}`)},
	}, ai.StopToolUse)
	options := RunToolCallOptions{
		Tools:            []AgentTool{{Name: "echo", Parameters: json.RawMessage(`{"type":"object"}`)}},
		AssistantMessage: assistant,
		MissingToolError: func(toolCall ai.ToolCall) *string {
			if toolCall.Name == "hidden" {
				message := "Call hidden from a script"
				return &message
			}
			return nil
		},
	}
	hidden := RunToolCall(assistant.Content[0].(ai.ToolCall), options)
	if !hidden.IsError || hidden.Result.Content[0].(ai.TextContent).Text != "Call hidden from a script" {
		t.Fatalf("hidden outcome = %+v", hidden)
	}
	missing := RunToolCall(assistant.Content[1].(ai.ToolCall), options)
	if !missing.IsError || missing.Result.Content[0].(ai.TextContent).Text != "Tool missing not found" {
		t.Fatalf("missing outcome = %+v", missing)
	}
}
