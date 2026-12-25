// Package agent is a faithful Go port of @earendil-works/pi-agent-core
// (pi/packages/agent): the low-level agent loop and its event protocol.
//
// Ground truth: pi/packages/agent/src/{agent-loop.ts, types.ts} at the
// pinned upstream commit.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/dat267/pier/ai"
)

// Port of packages/agent/src/types.ts.

// StreamFn is the stream function used by the agent loop; Models.StreamSimple
// satisfies this shape. The loop passes a normalized transcript: the system
// prompt and tool declarations are carried by the transcript's system
// messages. It must not throw for request/model/runtime failures — failures
// are encoded in the returned stream.
type StreamFn func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream

var defaultStreamFn StreamFn

// SetDefaultStreamFn configures the fallback used by Agent and low-level
// loops when callers omit streamFn (port of stream-fn.ts).
func SetDefaultStreamFn(streamFn StreamFn) { defaultStreamFn = streamFn }

// GetDefaultStreamFn returns the configured fallback.
func GetDefaultStreamFn() (StreamFn, error) {
	if defaultStreamFn == nil {
		return nil, errors.New("No default stream function configured. Pass streamFn explicitly or call setDefaultStreamFn().")
	}
	return defaultStreamFn, nil
}

// ToolExecutionMode configures how tool calls from one assistant message run.
type ToolExecutionMode = string

const (
	// ToolExecutionSequential prepares, executes, and finalizes each tool
	// call before the next one starts.
	ToolExecutionSequential ToolExecutionMode = "sequential"
	// ToolExecutionParallel prepares sequentially, executes concurrently,
	// emits tool_execution_end in completion order, then emits tool-result
	// messages in assistant source order.
	ToolExecutionParallel ToolExecutionMode = "parallel"
)

// QueueMode controls how many queued user messages are injected at a drain
// point. (Unused by the low-level loop; part of the surface for Agent.)
type QueueMode = string

const (
	QueueModeAll        QueueMode = "all"
	QueueModeOneAtATime QueueMode = "one-at-a-time"
)

// AgentToolResult is the final or partial result produced by a tool. Upstream
// structuredContent and outputSchema are omitted with their codemode/extension
// consumer surface (D309).
type AgentToolResult struct {
	// Content is the text/image content returned to the model.
	Content []ai.Content
	// Details is arbitrary structured details for logs or UI rendering.
	Details json.RawMessage
	// Usage from the final tool execution itself, if available. Not used for
	// main LLM context accounting.
	Usage *ai.Usage
	// IsError reports failure without throwing; the loop preserves the result content and details.
	IsError bool
	// Terminate hints that the agent should stop after the current tool
	// batch. Early termination only happens when every finalized tool
	// result in the batch sets this to true.
	Terminate bool
}

// AgentTool is a tool definition used by the agent runtime. Execute throws
// (returns an error) on failure instead of encoding errors in content.
type AgentTool struct {
	Name        string
	Description string
	// Parameters is the tool's JSON Schema.
	Parameters json.RawMessage
	// Label is a human-readable label for UI display.
	Label string
	// PrepareArguments is an optional compatibility shim for raw tool-call
	// arguments before schema validation.
	PrepareArguments func(args json.RawMessage) json.RawMessage
	// Execute runs the tool call with ctx as the abort signal; onUpdate
	// streams partial results (calls after settle are ignored by the loop).
	Execute func(ctx context.Context, toolCallID string, params json.RawMessage, onUpdate func(AgentToolResult)) (AgentToolResult, error)
	// ExecutionMode overrides the per-run default.
	ExecutionMode ToolExecutionMode
	// ConstrainedSampling mirrors upstream AgentTool.constrainedSampling
	// (tool-definition-wrapper.ts); ToolDeclaration carries it to the model.
	ConstrainedSampling ai.ConstrainedSamplingValue
}

// ToolDeclaration projects the tool onto its ai.Tool declaration.
func (t AgentTool) ToolDeclaration() ai.Tool {
	return ai.Tool{Name: t.Name, Description: t.Description, Parameters: t.Parameters, ConstrainedSampling: t.ConstrainedSampling}
}

// AgentContext is the context snapshot passed into the low-level loop.
type AgentContext struct {
	// Messages is the transcript visible to the model.
	Messages []ai.Message
	// Tools are the tools available for execution in this run.
	Tools []AgentTool
}

// BeforeToolCallResult returned from BeforeToolCall: block:true prevents
// execution and emits an error tool result instead.
type BeforeToolCallResult struct {
	Block bool
	// Reason becomes the blocked result's text; a default is used when empty.
	Reason string
	// Terminate participates in the batch early-termination rule.
	Terminate bool
}

// AfterToolCallResult is the partial override returned from AfterToolCall.
// Merge is field-by-field; omitted fields keep executed values.
type AfterToolCallResult struct {
	Content    []ai.Content
	HasContent bool
	Details    json.RawMessage
	HasDetails bool
	IsError    *bool
	Usage      *ai.Usage
	Terminate  *bool
}

// BeforeToolCallContext is passed to BeforeToolCall.
type BeforeToolCallContext struct {
	AssistantMessage *ai.AssistantMessage
	ToolCall         ai.ToolCall
	// Args are the validated arguments for the tool schema.
	Args    json.RawMessage
	Context AgentContext
}

// AfterToolCallContext is passed to AfterToolCall.
type AfterToolCallContext struct {
	AssistantMessage *ai.AssistantMessage
	ToolCall         ai.ToolCall
	Args             json.RawMessage
	Result           AgentToolResult
	IsError          bool
	Context          AgentContext
}

// AgentToolCallOutcome is a tool result after hooks have run.
type AgentToolCallOutcome struct {
	ToolCall ai.ToolCall
	Result   AgentToolResult
	IsError  bool
	// DurationMs is Execute time, rounded to milliseconds; nil when the tool did not run.
	DurationMs *int64
}

// RunToolCallOptions configures one tool call without loop events or transcript mutation.
type RunToolCallOptions struct {
	Tools            []AgentTool
	AssistantMessage *ai.AssistantMessage
	Context          AgentContext
	Signal           context.Context
	BeforeToolCall   func(ctx context.Context, context *BeforeToolCallContext) (*BeforeToolCallResult, error)
	AfterToolCall    func(ctx context.Context, context *AfterToolCallContext) (*AfterToolCallResult, error)
	MissingToolError func(toolCall ai.ToolCall) *string
	OnUpdate         func(result AgentToolResult)
}

// PrepareRequestContext is the runtime state immediately before a provider request.
type PrepareRequestContext struct {
	Context       AgentContext
	Model         *ai.Model
	ThinkingLevel ai.ThinkingLevel
}

// AgentRequestUpdate replaces runtime state for this and later requests in the run.
type AgentRequestUpdate struct {
	Context          *AgentContext
	Model            *ai.Model
	ThinkingLevel    ai.ThinkingLevel
	HasThinkingLevel bool
	// RequestModel, when set, is used only for the request that follows: the run's
	// selection stays as it is, so the next request is prepared again. Virtual
	// model routing needs that shape, because the selection names the virtual
	// model for the whole run and every request is routed separately.
	RequestModel *ai.Model
	// RequestThinkingLevel and HasRequestThinkingLevel do the same for the level
	// this one request records and sends.
	RequestThinkingLevel    ai.ThinkingLevel
	HasRequestThinkingLevel bool
}

// AgentTurnContext is passed to FinishTurn and legacy ShouldStopAfterTurn callbacks.
type AgentTurnContext struct {
	Message     *ai.AssistantMessage
	ToolResults []ai.Message
	Context     AgentContext
	// NewMessages are the messages this loop invocation returns if it exits
	// here (prompt runs include the initial prompts; continuation runs do
	// not include pre-existing context).
	NewMessages []ai.Message
}

// PrepareNextTurnContext is the context passed to PrepareNextTurn.
type PrepareNextTurnContext = AgentTurnContext

// ShouldStopAfterTurnContext remains as a source-compatible name for AgentTurnContext.
type ShouldStopAfterTurnContext = AgentTurnContext

// AgentTurnAction is the scheduling decision returned after a completed turn.
type AgentTurnAction string

const (
	AgentTurnContinue AgentTurnAction = "continue"
	AgentTurnEnd      AgentTurnAction = "end"
)

// AgentTurnDecision controls whether the run ends or requests one more provider turn.
type AgentTurnDecision struct {
	Action AgentTurnAction
}

// AgentLoopTurnUpdate is replacement runtime state before the next request.
type AgentLoopTurnUpdate struct {
	Context          *AgentContext
	Messages         []ai.Message
	Model            *ai.Model
	ThinkingLevel    ai.ThinkingLevel
	HasThinkingLevel bool
}

// AgentLoopConfig configures the loop. It embeds the SimpleStreamOptions
// passed to the stream function.
type AgentLoopConfig struct {
	ai.SimpleStreamOptions
	Model *ai.Model

	// ConvertToLlm maps AgentMessages to LLM messages before each call.
	// Must not return an error; filter or map unconvertible messages instead.
	ConvertToLlm func(messages []ai.Message) []ai.Message
	// TransformContext applies a context transform before ConvertToLlm.
	TransformContext func(ctx context.Context, messages []ai.Message) []ai.Message
	// GetAPIKey resolves an API key per call (expiring tokens).
	GetAPIKey func(ctx context.Context, provider string) (string, error)
	// PrepareRequest runs before every provider request, including the first.
	PrepareRequest func(ctx context.Context, request *PrepareRequestContext) (*AgentRequestUpdate, error)
	// FinishTurn runs after assistant and tool-result messages, before turn_end.
	// An end decision stops the run; continue requests one more provider turn.
	FinishTurn func(ctx context.Context, turn *AgentTurnContext) (*AgentTurnDecision, error)
	// ShouldStopAfterTurn is the legacy post-turn callback. FinishTurn supersedes it.
	ShouldStopAfterTurn func(context *AgentTurnContext) bool
	// PrepareNextTurn runs before the next turn when continuing.
	PrepareNextTurn func(context *PrepareNextTurnContext) (*AgentLoopTurnUpdate, error)
	// GetSteeringMessages returns mid-run steering messages.
	GetSteeringMessages func(ctx context.Context) ([]ai.Message, error)
	// GetFollowUpMessages returns post-run follow-up messages.
	GetFollowUpMessages func(ctx context.Context) ([]ai.Message, error)
	// DeferFollowUp reports whether a queued follow-up must stay queued for a
	// later run. While it returns true for a message, the stop boundary and
	// continuation paths skip it but still deliver the rest of the queue (an
	// active goal holds user follow-ups until its final answer).
	DeferFollowUp func(message ai.Message) bool
	// ToolExecution mode; default "parallel".
	ToolExecution ToolExecutionMode
	// BackgroundToolCalls, when set, is how long a foreground tool call may run
	// before the harness moves it to the background. On expiry the call keeps
	// running, the model receives a handle in place of a result, and
	// OnToolBackgrounded is told the handle. Zero or nil disables it, which is
	// the default: the policy is the harness's, never a tool's argument.
	//
	// This has no reference counterpart (the pinned agent loop runs every tool
	// call to completion), so see D538.
	BackgroundToolCalls func() time.Duration
	// OnToolBackgrounded reports a call the harness backgrounded, so the host can
	// wake the model when it ends. It runs on the tool's goroutine, not the owner
	// loop.
	OnToolBackgrounded func(handle ToolCallHandle)
	// backgroundPolicy is the resolved backgrounding decision for this run,
	// built from BackgroundToolCalls and OnToolBackgrounded. Nil runs every call
	// to completion.
	backgroundPolicy *backgroundPolicy
	// BeforeToolCall runs before execution, after validation.
	BeforeToolCall func(ctx context.Context, context *BeforeToolCallContext) (*BeforeToolCallResult, error)
	// AfterToolCall runs after execution, before the end events.
	AfterToolCall func(ctx context.Context, context *AfterToolCallContext) (*AfterToolCallResult, error)
	// MissingToolError gives the error text of a call naming a tool not in the
	// turn's tools; nil means the default `Tool <name> not found` (pi v1.11.0
	// c97567e53 agent-loop.ts).
	MissingToolError func(toolCall ai.ToolCall) *string
}

// ToolCallHandle names a tool call the harness moved to the background.
type ToolCallHandle struct {
	// ID is the background handle the model is told about.
	ID string
	// ToolCallID and ToolName identify the foreground call that was displaced.
	ToolCallID string
	ToolName   string
	// Arguments is the foreground call's raw JSON arguments, for host display.
	Arguments json.RawMessage
	// Cancelling reports that cancellation was requested for this call.
	Cancelling bool
	// OutputPath is the file the call's output is being written to.
	OutputPath string
	// StartedAt is when the call began, so a notice can say how long it took. The
	// zero time means unknown, and the notice then omits the duration.
	StartedAt time.Time
	// Done is the same completion wait as Wait: it blocks until the call ends
	// and returns its final result.
	Done func() AgentToolResult
	// Wait blocks until the call ends and returns its final result.
	Wait func() AgentToolResult
}

// AgentEventType discriminates agent events.
type AgentEventType = string

const (
	AgentStart          AgentEventType = "agent_start"
	AgentEnd            AgentEventType = "agent_end"
	TurnStart           AgentEventType = "turn_start"
	TurnEnd             AgentEventType = "turn_end"
	MessageStart        AgentEventType = "message_start"
	MessageUpdate       AgentEventType = "message_update"
	MessageEnd          AgentEventType = "message_end"
	ToolExecutionStart  AgentEventType = "tool_execution_start"
	ToolExecutionUpdate AgentEventType = "tool_execution_update"
	ToolExecutionEnd    AgentEventType = "tool_execution_end"
)

// AgentEvent is one event of the agent run protocol.
type AgentEvent struct {
	Type AgentEventType

	// Messages on agent_end.
	Messages []ai.Message

	// TurnEnd/message lifecycle payload (assistant message for turn_end;
	// any ai.Message for message_start/update/end).
	Message     ai.Message
	ToolResults []ai.Message
	// AssistantMessageEvent is message_update's inner assistant event.
	AssistantMessageEvent *ai.AssistantMessageEvent

	// tool execution lifecycle
	ToolCallID    string
	ToolName      string
	Args          json.RawMessage
	PartialResult AgentToolResult
	Result        AgentToolResult
	IsError       bool
	// DurationMs is how long a tool call took, in milliseconds; absent for a call that never
	// ran (upstream #10549).
	DurationMs *int64
}
