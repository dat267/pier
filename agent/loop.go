package agent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dat267/pier/ai"
)

// Port of packages/agent/src/agent-loop.ts.

// DefaultAgentIdentity attributes loop requests to pi. AgentLoopConfig.Identity
// overrides it field by field (upstream DEFAULT_AGENT_IDENTITY, v1.4.0;
// pi v1.11.0 aaf8155f3 adds the pi-agent-core client token).
var DefaultAgentIdentity = &ai.ClientIdentity{
	Attribution: ai.PIAttribution,
	Client:      "pi-agent-core", ClientSet: true,
}

// AgentEventSink receives loop events.
type AgentEventSink func(event AgentEvent) error

// AgentLoop starts an agent loop with new prompt messages. The prompt is
// added to the context and events are emitted for it. Returns a stream whose
// result is the new messages when agent_end fires.
func AgentLoop(
	ctx context.Context,
	prompts []ai.Message,
	context AgentContext,
	config *AgentLoopConfig,
	streamFn StreamFn,
) *ai.EventStream[AgentEvent, []ai.Message] {
	stream := ai.NewEventStream(
		func(event AgentEvent) bool { return event.Type == AgentEnd },
		func(event AgentEvent) []ai.Message {
			if event.Type == AgentEnd {
				return event.Messages
			}
			return nil
		},
	)
	go func() {
		messages := RunAgentLoop(ctx, prompts, context, config, func(event AgentEvent) error {
			stream.Push(event)
			return nil
		}, streamFn)
		stream.End(&messages)
	}()
	return stream
}

// AgentLoopContinue continues an agent loop from the current context without
// adding a new message; used for retries. The last context message must
// convert to a user or toolResult message via ConvertToLlm.
func AgentLoopContinue(
	ctx context.Context,
	context AgentContext,
	config *AgentLoopConfig,
	streamFn StreamFn,
) *ai.EventStream[AgentEvent, []ai.Message] {
	validateContinue(context)
	stream := ai.NewEventStream(
		func(event AgentEvent) bool { return event.Type == AgentEnd },
		func(event AgentEvent) []ai.Message {
			if event.Type == AgentEnd {
				return event.Messages
			}
			return nil
		},
	)
	go func() {
		messages := RunAgentLoopContinue(ctx, context, config, func(event AgentEvent) error {
			stream.Push(event)
			return nil
		}, streamFn)
		stream.End(&messages)
	}()
	return stream
}

func validateContinue(context AgentContext) {
	if len(context.Messages) == 0 {
		panic(errors.New("Cannot continue: no messages in context"))
	}
	if ai.RoleOf(context.Messages[len(context.Messages)-1]) == ai.RoleAssistant {
		panic(errors.New("Cannot continue from message role: assistant"))
	}
}

// RunAgentLoop runs the loop to completion synchronously (port of
// runAgentLoop).
func RunAgentLoop(
	ctx context.Context,
	prompts []ai.Message,
	context AgentContext,
	config *AgentLoopConfig,
	emit AgentEventSink,
	streamFn StreamFn,
) []ai.Message {
	initialMessages := declareToolChanges(context, prompts)
	newMessages := append([]ai.Message{}, initialMessages...)
	context.Messages = append(append([]ai.Message{}, context.Messages...), initialMessages...)

	mustEmit(emit, AgentEvent{Type: AgentStart})
	mustEmit(emit, AgentEvent{Type: TurnStart})
	for _, message := range initialMessages {
		mustEmit(emit, AgentEvent{Type: MessageStart, Message: message})
		mustEmit(emit, AgentEvent{Type: MessageEnd, Message: message})
	}

	runLoop(ctx, &context, &newMessages, config, emit, streamFn)
	return newMessages
}

// RunAgentLoopContinue runs a continuation to completion (port of
// runAgentLoopContinue).
func RunAgentLoopContinue(
	ctx context.Context,
	context AgentContext,
	config *AgentLoopConfig,
	emit AgentEventSink,
	streamFn StreamFn,
) []ai.Message {
	validateContinue(context)
	newMessages := []ai.Message{}
	mustEmit(emit, AgentEvent{Type: AgentStart})
	mustEmit(emit, AgentEvent{Type: TurnStart})
	runLoop(ctx, &context, &newMessages, config, emit, streamFn)
	return newMessages
}

func mustEmit(emit AgentEventSink, event AgentEvent) {
	if err := emit(event); err != nil {
		panic(err)
	}
}

// runLoop is the logic shared by AgentLoop and AgentLoopContinue (port of
// runLoop).
func runLoop(
	ctx context.Context,
	initialContext *AgentContext,
	newMessages *[]ai.Message,
	initialConfig *AgentLoopConfig,
	emit AgentEventSink,
	streamFunction StreamFn,
) {
	currentContext := *initialContext
	config := *initialConfig
	var lastCompletedTurn *ShouldStopAfterTurnContext
	// Check for steering messages at start (user may have typed while waiting).
	var pendingMessages []ai.Message
	explicitContinuation := false
	if config.GetSteeringMessages != nil {
		var err error
		pendingMessages, err = config.GetSteeringMessages(ctx)
		if err != nil {
			panic(err)
		}
	}

	// Outer loop: continues when queued follow-up messages arrive after the
	// agent would stop.
	for {
		hasMoreToolCalls := true

		// Inner loop: process tool calls and steering messages.
		for hasMoreToolCalls || len(pendingMessages) > 0 {
			var preparedMessages []ai.Message
			if lastCompletedTurn != nil {
				if config.PrepareNextTurn != nil {
					nextTurnSnapshot, err := config.PrepareNextTurn(lastCompletedTurn)
					if err != nil {
						panic(err)
					}
					if nextTurnSnapshot != nil {
						if nextTurnSnapshot.Context != nil {
							currentContext = *nextTurnSnapshot.Context
						}
						preparedMessages = nextTurnSnapshot.Messages
						if nextTurnSnapshot.Model != nil {
							config.Model = nextTurnSnapshot.Model
						}
						if nextTurnSnapshot.HasThinkingLevel {
							if nextTurnSnapshot.ThinkingLevel == ai.ThinkOff {
								config.Reasoning = ""
							} else {
								config.Reasoning = nextTurnSnapshot.ThinkingLevel
							}
						}
					}
				}
				// Preparation can be long-running (e.g. compaction). Pick up
				// steering queued while it ran — but only poll again if the
				// earlier poll returned nothing (one-at-a-time mode would
				// otherwise deliver two messages in one turn).
				if len(pendingMessages) == 0 && config.GetSteeringMessages != nil {
					var err error
					pendingMessages, err = config.GetSteeringMessages(ctx)
					if err != nil {
						panic(err)
					}
				}
				mustEmit(emit, AgentEvent{Type: TurnStart})
			}

			// Process prepared and queued messages before the next assistant
			// response.
			batch := append(append([]ai.Message{}, preparedMessages...), pendingMessages...)
			for _, message := range declareToolChanges(currentContext, batch) {
				mustEmit(emit, AgentEvent{Type: MessageStart, Message: message})
				mustEmit(emit, AgentEvent{Type: MessageEnd, Message: message})
				currentContext.Messages = append(currentContext.Messages, message)
				*newMessages = append(*newMessages, message)
			}
			pendingMessages = nil

			var update *AgentRequestUpdate
			if config.PrepareRequest != nil {
				thinkingLevel := cmp.Or(config.Reasoning, ai.ThinkOff)
				request := &PrepareRequestContext{
					Context: currentContext, Model: config.Model, ThinkingLevel: thinkingLevel,
				}
				prepared, err := config.PrepareRequest(ctx, request)
				if err != nil {
					panic(err)
				}
				update = prepared
				if update != nil {
					if update.Context != nil {
						currentContext = *update.Context
					}
					if update.Model != nil {
						config.Model = update.Model
					}
					if update.HasThinkingLevel {
						if update.ThinkingLevel == ai.ThinkOff {
							config.Reasoning = ""
						} else {
							config.Reasoning = update.ThinkingLevel
						}
					}
				}
			}

			// A request-scoped override applies to this request only, so the run
			// keeps its own selection and the next request is prepared again.
			requestConfig := config
			if update != nil {
				if update.RequestModel != nil {
					requestConfig.Model = update.RequestModel
				}
				if update.HasRequestThinkingLevel {
					requestConfig.Reasoning = update.RequestThinkingLevel
					if requestConfig.Reasoning == ai.ThinkOff {
						requestConfig.Reasoning = ""
					}
				}
			}
			// Stream assistant response.
			message := streamAssistantResponse(ctx, &currentContext, &requestConfig, emit, streamFunction)
			*newMessages = append(*newMessages, message)

			if message.StopReason == ai.StopError || message.StopReason == ai.StopAborted {
				turn := &AgentTurnContext{
					Message: message, ToolResults: []ai.Message{},
					Context: currentContext, NewMessages: *newMessages,
				}
				if config.FinishTurn != nil {
					if _, err := config.FinishTurn(ctx, turn); err != nil {
						panic(err)
					}
				}
				mustEmit(emit, AgentEvent{Type: TurnEnd, Message: message, ToolResults: []ai.Message{}})
				mustEmit(emit, AgentEvent{Type: AgentEnd, Messages: *newMessages})
				return
			}

			// Check for tool calls.
			var toolCalls []ai.ToolCall
			for _, block := range message.Content {
				if tc, ok := toolCallBlock(block); ok {
					toolCalls = append(toolCalls, tc)
				}
			}

			var toolResults []ai.Message
			hasMoreToolCalls = false
			if len(toolCalls) > 0 {
				// A "length" stop means output was cut off by the token
				// limit: every tool call may carry truncated arguments. Fail
				// them all instead of executing potentially borked calls.
				var executedToolBatch executedToolCallBatch
				if message.StopReason == ai.StopLength {
					executedToolBatch = failToolCallsFromTruncatedMessage(toolCalls, emit)
				} else {
					executedToolBatch = executeToolCalls(ctx, &currentContext, message, &config, emit)
				}
				toolResults = append(toolResults, executedToolBatch.messages...)
				hasMoreToolCalls = !executedToolBatch.terminate

				for _, result := range toolResults {
					currentContext.Messages = append(currentContext.Messages, result)
					*newMessages = append(*newMessages, result)
				}
			}

			lastCompletedTurn = &AgentTurnContext{
				Message: message, ToolResults: toolResults,
				Context: currentContext, NewMessages: *newMessages,
			}
			var decision *AgentTurnDecision
			if config.FinishTurn != nil {
				var err error
				decision, err = config.FinishTurn(ctx, lastCompletedTurn)
				if err != nil {
					panic(err)
				}
			}
			mustEmit(emit, AgentEvent{Type: TurnEnd, Message: message, ToolResults: toolResults})

			if decision != nil && decision.Action == AgentTurnEnd {
				mustEmit(emit, AgentEvent{Type: AgentEnd, Messages: *newMessages})
				return
			}
			if config.FinishTurn == nil && config.ShouldStopAfterTurn != nil && config.ShouldStopAfterTurn(lastCompletedTurn) {
				mustEmit(emit, AgentEvent{Type: AgentEnd, Messages: *newMessages})
				return
			}

			explicitContinuation = decision != nil && decision.Action == AgentTurnContinue
			if config.GetSteeringMessages != nil {
				var err error
				pendingMessages, err = config.GetSteeringMessages(ctx)
				if err != nil {
					panic(err)
				}
			}
			if hasMoreToolCalls || len(pendingMessages) > 0 {
				explicitContinuation = false
			}
		}

		// Agent would stop here. Check for follow-up messages.
		var followUpMessages []ai.Message
		if config.GetFollowUpMessages != nil {
			var err error
			followUpMessages, err = config.GetFollowUpMessages(ctx)
			if err != nil {
				panic(err)
			}
		}
		if len(followUpMessages) > 0 {
			explicitContinuation = false
			pendingMessages = followUpMessages
			continue
		}
		if explicitContinuation {
			explicitContinuation = false
			continue
		}
		break
	}

	mustEmit(emit, AgentEvent{Type: AgentEnd, Messages: *newMessages})
}

// declareToolChanges announces tool loadout changes to the model: the
// difference between the transcript's declared tools and the executable set
// becomes toolsAdded/toolsRemoved on a system message. A pending system
// message's tool fields are treated as intent and replaced with the delta;
// otherwise a new system message is inserted before the first non-system
// pending message.
func declareToolChanges(context AgentContext, pendingMessages []ai.Message) []ai.Message {
	systemIndex := -1
	for i, pendingMessage := range slices.Backward(pendingMessages) {
		if ai.RoleOf(pendingMessage) == ai.RoleSystem {
			systemIndex = i
			break
		}
	}
	var pending *ai.SystemMessage
	if systemIndex >= 0 {
		pending, _ = pendingMessages[systemIndex].(*ai.SystemMessage)
	}
	baseline := pendingMessages
	if pending != nil {
		baseline = append([]ai.Message{}, pendingMessages...)
		baseline[systemIndex] = withToolChanges(pending, ai.ToolStateChanges{})
	}

	var executableTools []ai.Tool
	for _, tool := range context.Tools {
		executableTools = append(executableTools, tool.ToolDeclaration())
	}
	declaredTools := ai.GetCurrentTools(append(append([]ai.Message{}, context.Messages...), baseline...))
	changes := ai.GetToolStateChanges(declaredTools, executableTools)
	unchanged := len(changes.ToolsAdded) == 0 && len(changes.ToolsRemoved) == 0

	if pending != nil {
		// Keep the caller's message object when it already declares no tool
		// changes.
		if unchanged && len(pending.ToolsAdded) == 0 && len(pending.ToolsRemoved) == 0 {
			return pendingMessages
		}
		updated := append([]ai.Message{}, baseline...)
		updated[systemIndex] = withToolChanges(pending, changes)
		return updated
	}
	if unchanged {
		return pendingMessages
	}
	update := withToolChanges(&ai.SystemMessage{Timestamp: time.Now().UnixMilli()}, changes)
	insertIndex := slices.IndexFunc(pendingMessages, func(message ai.Message) bool {
		return ai.RoleOf(message) != ai.RoleSystem
	})
	if insertIndex == -1 {
		insertIndex = len(pendingMessages)
	}
	out := append([]ai.Message{}, pendingMessages[:insertIndex]...)
	out = append(out, update)
	return append(out, pendingMessages[insertIndex:]...)
}

// withToolChanges copies a system message with its tool fields replaced;
// empty lists omit the field.
func withToolChanges(message *ai.SystemMessage, changes ai.ToolStateChanges) *ai.SystemMessage {
	out := message.Clone()
	out.ToolsAdded = nil
	out.ToolsRemoved = nil
	if len(changes.ToolsAdded) > 0 {
		out.ToolsAdded = changes.ToolsAdded
	}
	if len(changes.ToolsRemoved) > 0 {
		out.ToolsRemoved = changes.ToolsRemoved
	}
	return out
}

// streamAssistantResponse streams one assistant response. This is where
// AgentMessages get transformed to Messages for the LLM.
func streamAssistantResponse(
	ctx context.Context,
	context *AgentContext,
	config *AgentLoopConfig,
	emit AgentEventSink,
	streamFunction StreamFn,
) *ai.AssistantMessage {
	// Apply the context transform if configured.
	messages := context.Messages
	if config.TransformContext != nil {
		messages = config.TransformContext(ctx, messages)
	}

	// Convert to LLM-compatible messages.
	var llmMessages []ai.Message
	if config.ConvertToLlm != nil {
		llmMessages = config.ConvertToLlm(messages)
	} else {
		llmMessages = messages
	}
	llmContext := ai.NormalizeContext(ai.Context{Messages: llmMessages})

	// Resolve API key (important for expiring tokens).
	resolvedAPIKey := config.APIKey
	if config.GetAPIKey != nil {
		key, err := config.GetAPIKey(ctx, config.Model.Provider)
		if err != nil {
			failStreamAssistant(err)
		}
		if key != "" {
			resolvedAPIKey = key
		}
	}

	options := config.SimpleStreamOptions
	options.Identity = ai.MergeClientIdentity(DefaultAgentIdentity, config.Identity)
	options.APIKey = resolvedAPIKey
	options.Ctx = ctx
	response := streamFunction(config.Model, llmContext, &options)

	// The run context cancels provider work, not delivery of its terminal
	// message. Upstream's iterator and response.result() await abort cleanup;
	// abandoning them would leave this assistant open and start a second
	// failure message through handleRunFailure.
	settlementContext := backgroundContext()
	// Upstream wraps the stream result as
	// `Object.assign(await response.result(), { thinkingLevel: config.reasoning ?? "off" })`,
	// so the final message records the requested Pi thinking level.
	result := func() *ai.AssistantMessage {
		finalMessage, resultErr := response.Result(settlementContext)
		if resultErr != nil {
			failStreamAssistant(resultErr)
		}
		level := cmp.Or(config.Reasoning, ai.ThinkOff)
		finalMessage.ThinkingLevel = &level
		return finalMessage
	}
	var partialMessage *ai.AssistantMessage
	addedPartial := false

	for {
		event, ok := response.NextSnapshot(settlementContext)
		if !ok {
			break
		}
		switch event.Type {
		case ai.EventStart:
			partialMessage = event.Partial
			context.Messages = append(context.Messages, partialMessage)
			addedPartial = true
			// Upstream emits {...partialMessage}: snapshot message fields so
			// later provider cleanup cannot mutate a queued lifecycle event.
			snapshot := *partialMessage
			mustEmit(emit, AgentEvent{Type: MessageStart, Message: &snapshot})
		case ai.EventTextStart, ai.EventTextDelta, ai.EventTextEnd,
			ai.EventThinkingStart, ai.EventThinkingDelta, ai.EventThinkingEnd,
			ai.EventToolcallStart, ai.EventToolcallDelta, ai.EventToolcallEnd:
			if partialMessage != nil {
				partialMessage = event.Partial
				context.Messages[len(context.Messages)-1] = partialMessage
				inner := event
				snapshot := *partialMessage
				mustEmit(emit, AgentEvent{
					Type: MessageUpdate, AssistantMessageEvent: &inner, Message: &snapshot,
				})
			}
		case ai.EventDone, ai.EventError:
			finalMessage := result()
			if addedPartial {
				context.Messages[len(context.Messages)-1] = finalMessage
			} else {
				context.Messages = append(context.Messages, finalMessage)
			}
			if !addedPartial {
				snapshot := *finalMessage
				mustEmit(emit, AgentEvent{Type: MessageStart, Message: &snapshot})
			}
			mustEmit(emit, AgentEvent{Type: MessageEnd, Message: finalMessage})
			return finalMessage
		}
	}

	// Reaching this point means the stream ended without a done or error event,
	// so it has no result to await: upstream's `await response.result()`
	// resolves undefined and `Object.assign(undefined, ...)` throws. Waiting on
	// the result instead blocks the loop forever (the settlement context ignores
	// cancellation by design), so fail the run the way the providers describe
	// this case.
	failStreamAssistant(fmt.Errorf("%s stream ended without a terminal event", config.Model.Provider))
	return nil
}

// failStreamAssistant propagates stream result errors through the loop's
// panic-recovery contract (upstream throws).
func failStreamAssistant(err error) {
	if err != nil {
		panic(err)
	}
}

// failToolCallsFromTruncatedMessage fails all tool calls from an assistant
// message truncated by the output token limit: streamed arguments are
// finalized best-effort and may be silently incomplete — none are safe to
// execute.
func failToolCallsFromTruncatedMessage(toolCalls []ai.ToolCall, emit AgentEventSink) executedToolCallBatch {
	var messages []ai.Message
	for _, toolCall := range toolCalls {
		mustEmit(emit, AgentEvent{
			Type: ToolExecutionStart, ToolCallID: toolCall.ID, ToolName: toolCall.Name, Args: toolCall.Arguments,
		})
		finalized := finalizedToolCallOutcome{
			toolCall: toolCall,
			result:   createErrorToolResult(fmt.Sprintf("Tool call \"%s\" was not executed: the response hit the output token limit, so its arguments may be truncated. Re-issue the tool call with complete arguments.", toolCall.Name)),
			isError:  true,
		}
		emitToolExecutionEnd(finalized, emit)
		toolResultMessage := createToolResultMessage(finalized)
		emitToolResultMessage(toolResultMessage, emit)
		messages = append(messages, toolResultMessage)
	}
	return executedToolCallBatch{messages: messages, terminate: false}
}

// toolCallBlock returns the tool call a content block carries, for both the
// value and pointer Go representations of an assistant tool call.
func toolCallBlock(block ai.Content) (ai.ToolCall, bool) {
	switch call := block.(type) {
	case ai.ToolCall:
		return call, true
	case *ai.ToolCall:
		if call != nil {
			return *call, true
		}
	}
	return ai.ToolCall{}, false
}

// executedToolCallBatch is one round of tool execution.
type executedToolCallBatch struct {
	messages  []ai.Message
	terminate bool
}

// executeToolCalls dispatches to the sequential or parallel executor.
func executeToolCalls(
	ctx context.Context,
	currentContext *AgentContext,
	assistantMessage *ai.AssistantMessage,
	config *AgentLoopConfig,
	emit AgentEventSink,
) executedToolCallBatch {
	var toolCalls []ai.ToolCall
	for _, block := range assistantMessage.Content {
		if tc, ok := toolCallBlock(block); ok {
			toolCalls = append(toolCalls, tc)
		}
	}
	hasSequentialToolCall := false
	for _, tc := range toolCalls {
		for _, tool := range currentContext.Tools {
			if tool.Name == tc.Name && tool.ExecutionMode == ToolExecutionSequential {
				hasSequentialToolCall = true
			}
		}
	}
	if config.ToolExecution == ToolExecutionSequential || hasSequentialToolCall {
		return executeToolCallsSequential(ctx, currentContext, assistantMessage, toolCalls, config, emit)
	}
	return executeToolCallsParallel(ctx, currentContext, assistantMessage, toolCalls, config, emit)
}

// finalizedToolCallOutcome is one finalized call.
type finalizedToolCallOutcome struct {
	toolCall ai.ToolCall
	result   AgentToolResult
	isError  bool
	// durationMS is how long the call took; a call that never ran has none.
	durationMS *int64
}

func executeToolCallsSequential(
	ctx context.Context,
	currentContext *AgentContext,
	assistantMessage *ai.AssistantMessage,
	toolCalls []ai.ToolCall,
	config *AgentLoopConfig,
	emit AgentEventSink,
) executedToolCallBatch {
	var finalizedCalls []finalizedToolCallOutcome
	var messages []ai.Message

	for _, toolCall := range toolCalls {
		mustEmit(emit, AgentEvent{
			Type: ToolExecutionStart, ToolCallID: toolCall.ID, ToolName: toolCall.Name, Args: toolCall.Arguments,
		})

		preparation := prepareToolCall(ctx, currentContext, assistantMessage, toolCall, config)
		var finalized finalizedToolCallOutcome
		if preparation.immediate != nil {
			finalized = finalizedToolCallOutcome{
				toolCall: toolCall, result: preparation.immediate.result, isError: preparation.immediate.isError,
			}
		} else {
			executed := executePreparedToolCall(ctx, preparation.prepared, emit, config.backgroundPolicy)
			finalized = finalizeExecutedToolCall(ctx, currentContext, assistantMessage, preparation.prepared, executed, config)
		}

		emitToolExecutionEnd(finalized, emit)
		toolResultMessage := createToolResultMessage(finalized)
		emitToolResultMessage(toolResultMessage, emit)
		finalizedCalls = append(finalizedCalls, finalized)
		messages = append(messages, toolResultMessage)
	}

	return executedToolCallBatch{
		messages:  messages,
		terminate: shouldTerminateToolBatch(finalizedCalls),
	}
}

func executeToolCallsParallel(
	ctx context.Context,
	currentContext *AgentContext,
	assistantMessage *ai.AssistantMessage,
	toolCalls []ai.ToolCall,
	config *AgentLoopConfig,
	emit AgentEventSink,
) executedToolCallBatch {
	// Deferred calls run concurrently and each reports its tool_execution_end
	// when it finishes, but the sink is single-writer (AGENTS.md) and upstream's
	// synchronous emit never overlaps: every emission a worker makes goes through
	// one mutex, or two finishing tools call the caller's listener at the same
	// time.
	var emitMu sync.Mutex
	serializedEmit := func(event AgentEvent) error {
		emitMu.Lock()
		defer emitMu.Unlock()
		return emit(event)
	}

	// results holds every call's outcome in call order. An immediate outcome is
	// stored while preparing; a prepared call is stored by its worker.
	results := make([]finalizedToolCallOutcome, len(toolCalls))
	deferred := make(map[int]func() finalizedToolCallOutcome)

	for i, toolCall := range toolCalls {
		mustEmit(emit, AgentEvent{
			Type: ToolExecutionStart, ToolCallID: toolCall.ID, ToolName: toolCall.Name, Args: toolCall.Arguments,
		})

		preparation := prepareToolCall(ctx, currentContext, assistantMessage, toolCall, config)
		if preparation.immediate != nil {
			results[i] = finalizedToolCallOutcome{
				toolCall: toolCall, result: preparation.immediate.result, isError: preparation.immediate.isError,
			}
			emitToolExecutionEnd(results[i], emit)
			continue
		}

		prepared := preparation.prepared
		deferred[i] = func() finalizedToolCallOutcome {
			if ctxDone(ctx) {
				finalized := finalizedToolCallOutcome{
					toolCall: prepared.toolCall,
					result:   createErrorToolResult("Operation aborted"),
					isError:  true,
				}
				emitToolExecutionEnd(finalized, serializedEmit)
				return finalized
			}
			executed := executePreparedToolCall(ctx, prepared, serializedEmit, config.backgroundPolicy)
			finalized := finalizeExecutedToolCall(ctx, currentContext, assistantMessage, prepared, executed, config)
			emitToolExecutionEnd(finalized, serializedEmit)
			return finalized
		}
	}

	var wg sync.WaitGroup
	// A worker panic is re-raised on the loop goroutine after the workers settle:
	// the sequential executor's panics (an emit error, a hook) propagate there, so
	// the parallel path must reach the same run-failure contract instead of
	// killing the process from a worker goroutine.
	var workerPanic any
	var panicMu sync.Mutex
	for i, run := range deferred {
		wg.Add(1)
		go func(i int, run func() finalizedToolCallOutcome) {
			defer wg.Done()
			defer func() {
				if recovered := recover(); recovered != nil {
					panicMu.Lock()
					if workerPanic == nil {
						workerPanic = recovered
					}
					panicMu.Unlock()
				}
			}()
			results[i] = run()
		}(i, run)
	}
	wg.Wait()
	if workerPanic != nil {
		panic(workerPanic)
	}

	var messages []ai.Message
	for _, finalized := range results {
		toolResultMessage := createToolResultMessage(finalized)
		emitToolResultMessage(toolResultMessage, emit)
		messages = append(messages, toolResultMessage)
	}

	return executedToolCallBatch{
		messages:  messages,
		terminate: shouldTerminateToolBatch(results),
	}
}

type preparedToolCallValue struct {
	toolCall ai.ToolCall
	tool     *AgentTool
	args     json.RawMessage
}

type immediateToolCallOutcome struct {
	result  AgentToolResult
	isError bool
}

type prepareOutcome struct {
	prepared  *preparedToolCallValue
	immediate *immediateToolCallOutcome
}

func shouldTerminateToolBatch(finalizedCalls []finalizedToolCallOutcome) bool {
	if len(finalizedCalls) == 0 {
		return false
	}
	for _, finalized := range finalizedCalls {
		if !finalized.result.Terminate {
			return false
		}
	}
	return true
}

func prepareToolCallArguments(tool *AgentTool, toolCall ai.ToolCall) ai.ToolCall {
	if tool.PrepareArguments == nil {
		return toolCall
	}
	toolCall.Arguments = tool.PrepareArguments(toolCall.Arguments)
	return toolCall
}

func prepareToolCall(
	ctx context.Context,
	currentContext *AgentContext,
	assistantMessage *ai.AssistantMessage,
	toolCall ai.ToolCall,
	config *AgentLoopConfig,
) prepareOutcome {
	return prepareToolCallWithTools(ctx, currentContext, currentContext.Tools, assistantMessage, toolCall, config)
}

func prepareToolCallWithTools(
	ctx context.Context,
	currentContext *AgentContext,
	tools []AgentTool,
	assistantMessage *ai.AssistantMessage,
	toolCall ai.ToolCall,
	config *AgentLoopConfig,
) prepareOutcome {
	// Once aborted, the reference skips the lookup, validation and the hooks, so
	// an unknown tool is also answered "Operation aborted" (agent-loop.ts
	// prepareToolCall, #9986).
	if ctxDone(ctx) {
		return prepareOutcome{immediate: &immediateToolCallOutcome{
			result: createErrorToolResult("Operation aborted"), isError: true,
		}}
	}
	var tool *AgentTool
	for i := range tools {
		if tools[i].Name == toolCall.Name {
			tool = &tools[i]
			break
		}
	}
	if tool == nil {
		message := fmt.Sprintf("Tool %s not found", toolCall.Name)
		if config != nil && config.MissingToolError != nil {
			if custom := config.MissingToolError(toolCall); custom != nil {
				message = *custom
			}
		}
		return prepareOutcome{immediate: &immediateToolCallOutcome{
			result: createErrorToolResult(message), isError: true,
		}}
	}

	// Preparation is caller code (a tool's prepareArguments shim, beforeToolCall)
	// and upstream wraps it in try/catch: a throw becomes a tool error result, so
	// the batch continues. Without this a panic escapes the loop and fails the
	// whole run.
	var outcome prepareOutcome
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				outcome = prepareOutcome{immediate: &immediateToolCallOutcome{
					result: createErrorToolResult(panicMessage(recovered)), isError: true,
				}}
			}
		}()
		outcome = prepareToolCallUnprotected(ctx, currentContext, assistantMessage, toolCall, tool, config)
	}()
	return outcome
}

// panicMessage renders a recovered panic the way upstream renders a thrown
// value (`error.message` for an Error, `String(error)` otherwise).
func panicMessage(recovered any) string {
	if err, ok := recovered.(error); ok {
		return err.Error()
	}
	return ai.JSValueToString(recovered)
}

func prepareToolCallUnprotected(
	ctx context.Context,
	currentContext *AgentContext,
	assistantMessage *ai.AssistantMessage,
	toolCall ai.ToolCall,
	tool *AgentTool,
	config *AgentLoopConfig,
) prepareOutcome {
	preparedCall := prepareToolCallArguments(tool, toolCall)
	validatedArgs, err := ai.ValidateToolArguments(ai.Tool{
		Name: tool.Name, Description: tool.Description, Parameters: tool.Parameters,
	}, preparedCall)
	if err != nil {
		return prepareOutcome{immediate: &immediateToolCallOutcome{
			result: createErrorToolResult(err.Error()), isError: true,
		}}
	}

	if config.BeforeToolCall != nil {
		beforeResult, berr := config.BeforeToolCall(ctx, &BeforeToolCallContext{
			AssistantMessage: assistantMessage,
			ToolCall:         toolCall,
			Args:             validatedArgs,
			Context:          *currentContext,
		})
		if berr != nil {
			return prepareOutcome{immediate: &immediateToolCallOutcome{
				result: createErrorToolResult(berr.Error()), isError: true,
			}}
		}
		if ctxDone(ctx) {
			return prepareOutcome{immediate: &immediateToolCallOutcome{
				result: createErrorToolResult("Operation aborted"), isError: true,
			}}
		}
		if beforeResult != nil && beforeResult.Block {
			reason := cmp.Or(beforeResult.Reason, "Tool execution was blocked")
			result := createErrorToolResult(reason)
			if beforeResult.Terminate {
				result.Terminate = true
			}
			return prepareOutcome{immediate: &immediateToolCallOutcome{result: result, isError: true}}
		}
	}
	return prepareOutcome{prepared: &preparedToolCallValue{toolCall: toolCall, tool: tool, args: validatedArgs}}
}

// toolUpdateDispatcher delivers tool_execution_update events to the sink in
// order from one consumer goroutine. The tool never blocks on a slow sink. Go
// serializes synchronous callbacks per invocation to preserve the single-writer
// contract; upstream starts each update promise inline and awaits them together
// (D311).
type toolUpdateDispatcher struct {
	mu      sync.Mutex
	cond    *sync.Cond
	pending []AgentEvent
	err     error
	closed  bool
	done    chan struct{}
}

func newToolUpdateDispatcher(emit AgentEventSink) *toolUpdateDispatcher {
	dispatcher := &toolUpdateDispatcher{done: make(chan struct{})}
	dispatcher.cond = sync.NewCond(&dispatcher.mu)
	go dispatcher.run(emit)
	return dispatcher
}

func (d *toolUpdateDispatcher) run(emit AgentEventSink) {
	defer close(d.done)
	for {
		d.mu.Lock()
		for len(d.pending) == 0 && !d.closed {
			d.cond.Wait()
		}
		if len(d.pending) == 0 {
			d.mu.Unlock()
			return
		}
		event := d.pending[0]
		d.pending[0] = AgentEvent{}
		d.pending = d.pending[1:]
		d.mu.Unlock()
		d.deliver(emit, event)
	}
}

func (d *toolUpdateDispatcher) deliver(emit AgentEventSink, event AgentEvent) {
	defer func() {
		if recovered := recover(); recovered != nil {
			d.recordError(errors.New(panicMessage(recovered)))
		}
	}()
	if err := emit(event); err != nil {
		d.recordError(err)
	}
}

func (d *toolUpdateDispatcher) recordError(err error) {
	d.mu.Lock()
	if d.err == nil {
		d.err = err
	}
	d.mu.Unlock()
}

// send queues one update. A tool that keeps emitting after Execute returned is
// ignored, matching upstream's acceptingUpdates guard.
func (d *toolUpdateDispatcher) send(event AgentEvent) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.pending = append(d.pending, event)
	d.cond.Signal()
	d.mu.Unlock()
}

// close drains every queued update, stops accepting new ones, and reports the
// first delivery error.
func (d *toolUpdateDispatcher) close() error {
	d.mu.Lock()
	d.closed = true
	d.cond.Broadcast()
	d.mu.Unlock()
	<-d.done
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

// backgroundPolicy is the harness's backgrounding decision for one run: when to
// displace a call, where its output goes, and who hears about it. A nil policy
// runs every call to completion, which is the default and the reference's
// behaviour.
type backgroundPolicy struct {
	threshold  time.Duration
	registry   *backgroundRegistry
	outputPath backgroundOutputPath
	onRegister func(handle ToolCallHandle)
	// claimOutput marks a call's output file as in use and returns the release,
	// so the host's scratch sweep cannot delete output a running call still names.
	claimOutput func(path string) func()
	nextID      func() string
}

func executePreparedToolCall(ctx context.Context, prepared *preparedToolCallValue, emit AgentEventSink, policy *backgroundPolicy) executedToolCallOutcome {
	if policy != nil && policy.threshold > 0 {
		if outcome, backgrounded := executeWithBackground(ctx, prepared, emit, policy); backgrounded {
			return outcome
		}
	}
	updates := newToolUpdateDispatcher(emit)

	startedAt := time.Now()
	var result AgentToolResult
	var err error
	func() {
		// A panicking tool (or an onUpdate shim) is a tool error in upstream's
		// try/catch. In the parallel executor the call runs on a worker
		// goroutine, where an escaping panic would kill the process.
		defer func() {
			if recovered := recover(); recovered != nil {
				err = errors.New(panicMessage(recovered))
			}
		}()
		result, err = prepared.tool.Execute(ctx, prepared.toolCall.ID, prepared.args, func(partialResult AgentToolResult) {
			updates.send(AgentEvent{
				Type: ToolExecutionUpdate, ToolCallID: prepared.toolCall.ID,
				ToolName: prepared.toolCall.Name, Args: prepared.toolCall.Arguments,
				PartialResult: partialResult,
			})
		})
	}()
	// The measurement stops when Execute returns, before the update events drain, so a slow
	// emitter cannot inflate the tool's own time (upstream captures it at the same point).
	durationMS := roundDurationMilliseconds(time.Since(startedAt))
	if errFromUpdate := updates.close(); errFromUpdate != nil {
		// Upstream awaits the onUpdate promises; their rejection rejects the
		// tool call itself, so the agent wrapper treats it as a run failure.
		// Let the agent lifecycle recover this event-sink error instead of
		// rewriting it as a model-facing tool result.
		panic(errFromUpdate)
	}
	if err == nil {
		return executedToolCallOutcome{result: result, isError: result.IsError, durationMS: durationMS}
	}
	if ctxDone(ctx) && isContextError(err) {
		// A tool canceled with the run is the abort upstream cannot produce: its
		// tools take an AbortSignal, so no tool throws a context error. Report
		// the same result the loop gives a call it aborted before starting it
		// instead of Go's "context canceled" (D256).
		err = errors.New("Operation aborted")
	}
	return executedToolCallOutcome{result: createErrorToolResult(err.Error()), isError: true, durationMS: durationMS}
}

func roundDurationMilliseconds(elapsed time.Duration) int64 {
	return elapsed.Round(time.Millisecond).Milliseconds()
}

type executedToolCallOutcome struct {
	result  AgentToolResult
	isError bool
	// durationMS is how long Execute took, measured with a monotonic clock and excluding the
	// update-event drain and any hook (upstream #10549).
	durationMS int64
}

func finalizeExecutedToolCall(
	ctx context.Context,
	currentContext *AgentContext,
	assistantMessage *ai.AssistantMessage,
	prepared *preparedToolCallValue,
	executed executedToolCallOutcome,
	config *AgentLoopConfig,
) finalizedToolCallOutcome {
	result := executed.result
	isError := executed.isError

	if config.AfterToolCall != nil {
		var afterResult *AfterToolCallResult
		var err error
		func() {
			// A panicking hook is a tool error in upstream's try/catch. The call can
			// run on a parallel-executor worker goroutine, where an escaping panic
			// would kill the process.
			defer func() {
				if recovered := recover(); recovered != nil {
					err = errors.New(panicMessage(recovered))
				}
			}()
			afterResult, err = config.AfterToolCall(ctx, &AfterToolCallContext{
				AssistantMessage: assistantMessage,
				ToolCall:         prepared.toolCall,
				Args:             prepared.args,
				Result:           executed.result,
				IsError:          executed.isError,
				Context:          *currentContext,
			})
		}()
		if err != nil {
			return finalizedToolCallOutcome{
				toolCall: prepared.toolCall,
				result:   createErrorToolResult(err.Error()),
				isError:  true, durationMS: &executed.durationMS,
			}
		}
		if afterResult != nil {
			if afterResult.HasContent && afterResult.Content != nil {
				result.Content = afterResult.Content
			}
			if afterResult.HasDetails && len(afterResult.Details) > 0 && !bytes.Equal(bytes.TrimSpace(afterResult.Details), []byte("null")) {
				result.Details = afterResult.Details
			}
			if afterResult.Usage != nil {
				result.Usage = afterResult.Usage
			}
			if afterResult.Terminate != nil {
				result.Terminate = *afterResult.Terminate
			}
			if afterResult.IsError != nil {
				isError = *afterResult.IsError
			}
		}
	}

	return finalizedToolCallOutcome{
		toolCall: prepared.toolCall, result: result, isError: isError, durationMS: &executed.durationMS,
	}
}

func createErrorToolResult(message string) AgentToolResult {
	return AgentToolResult{
		Content: []ai.Content{ai.TextContent{Text: message}},
		Details: json.RawMessage("{}"),
	}
}

func emitToolExecutionEnd(finalized finalizedToolCallOutcome, emit AgentEventSink) {
	mustEmit(emit, AgentEvent{
		Type: ToolExecutionEnd, ToolCallID: finalized.toolCall.ID,
		ToolName: finalized.toolCall.Name, Result: finalized.result, IsError: finalized.isError,
		DurationMs: finalized.durationMS,
	})
}

func createToolResultMessage(finalized finalizedToolCallOutcome) *ai.ToolResultMessage {
	var content []ai.UserContent
	for _, block := range finalized.result.Content {
		switch b := block.(type) {
		case ai.TextContent:
			content = append(content, b)
		case *ai.TextContent:
			if b != nil {
				content = append(content, *b)
			}
		case ai.ImageContent:
			content = append(content, b)
		case *ai.ImageContent:
			if b != nil {
				content = append(content, *b)
			}
		}
	}
	if content == nil {
		content = ai.UserContentList{}
	}
	return &ai.ToolResultMessage{
		ToolCallID: finalized.toolCall.ID,
		ToolName:   finalized.toolCall.Name,
		DurationMs: finalized.durationMS,
		Content:    content,
		Details:    finalized.result.Details,
		Usage:      finalized.result.Usage,
		IsError:    finalized.isError,
		Timestamp:  time.Now().UnixMilli(),
	}
}

func emitToolResultMessage(toolResultMessage *ai.ToolResultMessage, emit AgentEventSink) {
	mustEmit(emit, AgentEvent{Type: MessageStart, Message: toolResultMessage})
	mustEmit(emit, AgentEvent{Type: MessageEnd, Message: toolResultMessage})
}

// isContextError reports whether a tool failure is the run's cancellation
// rather than the tool's own error.
func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func ctxDone(ctx context.Context) bool {
	return ctx != nil && ctx.Err() != nil
}

// RunToolCall runs one tool through preparation, validation, hooks and execution.
// It emits no loop events and does not append messages to the supplied context.
func RunToolCall(toolCall ai.ToolCall, options RunToolCallOptions) AgentToolCallOutcome {
	ctx := contextOrBackground(options.Signal)
	currentContext := options.Context
	config := &AgentLoopConfig{
		BeforeToolCall:   options.BeforeToolCall,
		AfterToolCall:    options.AfterToolCall,
		MissingToolError: options.MissingToolError,
	}
	preparation := prepareToolCallWithTools(ctx, &currentContext, options.Tools, options.AssistantMessage, toolCall, config)
	if preparation.immediate != nil {
		return AgentToolCallOutcome{
			ToolCall: toolCall, Result: preparation.immediate.result, IsError: preparation.immediate.isError,
		}
	}
	emitUpdate := func(event AgentEvent) error {
		if event.Type == ToolExecutionUpdate && options.OnUpdate != nil {
			options.OnUpdate(event.PartialResult)
		}
		return nil
	}
	executed := executePreparedToolCall(ctx, preparation.prepared, emitUpdate, nil)
	finalized := finalizeExecutedToolCall(
		ctx,
		&currentContext,
		options.AssistantMessage,
		preparation.prepared,
		executed,
		config,
	)
	return AgentToolCallOutcome{
		ToolCall: finalized.toolCall, Result: finalized.result, IsError: finalized.isError,
		DurationMs: finalized.durationMS,
	}
}
