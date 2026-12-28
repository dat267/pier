package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/dat267/pier/ai"
)

// Port of packages/agent/src/agent.ts: the stateful wrapper around the
// low-level loop.

// AgentState is the public agent state.
type AgentState struct {
	// SystemPrompt is the current prompt, replayed from the transcript's
	// system messages (read-only).
	SystemPrompt string
	// Model is the active model for future turns.
	Model *ai.Model
	// ThinkingLevel is the requested reasoning level for future turns.
	ThinkingLevel ai.ThinkingLevel
	// Tools are the executable tools; differences from the transcript's
	// declarations are announced to the model before the next request.
	Tools []AgentTool
	// Messages is the conversation transcript.
	Messages []ai.Message
	// IsStreaming is true while the agent is processing a prompt or
	// continuation (until awaited agent_end listeners settle).
	IsStreaming bool
	// StreamingMessage is the partial assistant message for the current
	// streamed response, if any.
	StreamingMessage ai.Message
	// PendingToolCalls are the tool call ids currently executing.
	PendingToolCalls map[string]bool
	// ErrorMessage is from the most recent failed or aborted turn.
	ErrorMessage string
}

// AgentInitialState seeds a new Agent.
type AgentInitialState struct {
	SystemPrompt  string
	Model         *ai.Model
	ThinkingLevel ai.ThinkingLevel
	Tools         []AgentTool
	Messages      []ai.Message
}

// AgentOptions are Agent construction options.
type AgentOptions struct {
	InitialState     *AgentInitialState
	ConvertToLlm     func(messages []ai.Message) []ai.Message
	TransformContext func(ctx context.Context, messages []ai.Message) []ai.Message
	// StreamFn is required.
	StreamFn              StreamFn
	GetAPIKey             func(ctx context.Context, provider string) (string, error)
	OnPayload             func(payload json.RawMessage, model *ai.Model) json.RawMessage
	OnResponse            func(response ai.ProviderResponse, model *ai.Model)
	OnProviderStreamEvent func(data json.RawMessage, model *ai.Model)
	BeforeToolCall        func(ctx context.Context, context *BeforeToolCallContext) (*BeforeToolCallResult, error)
	AfterToolCall         func(ctx context.Context, context *AfterToolCallContext) (*AfterToolCallResult, error)
	MissingToolError      func(toolCall ai.ToolCall) *string
	PrepareRequest        func(ctx context.Context, request *PrepareRequestContext) (*AgentRequestUpdate, error)
	FinishTurn            func(ctx context.Context, turn *AgentTurnContext) (*AgentTurnDecision, error)
	// DeferFollowUp keeps queued user follow-ups for a later run. See
	// AgentLoopConfig.DeferFollowUp.
	DeferFollowUp func(message ai.Message) bool
	// BackgroundToolCalls reports how long a foreground tool call may run before
	// the harness moves it to the background. See Agent.BackgroundToolCalls.
	BackgroundToolCalls func() time.Duration
	// BackgroundOutputPath names a displaced call's output file.
	BackgroundOutputPath func(toolCallID string) string
	// ClaimBackgroundOutput marks that output file as in use until the returned
	// release runs, so a scratch sweep does not delete output the call still
	// names. Nil leaves the file unclaimed.
	ClaimBackgroundOutput func(path string) func()
	// OnToolBackgrounded is told about each displaced call.
	OnToolBackgrounded func(handle ToolCallHandle)
	// Deprecated: use FinishTurn.
	ShouldStopAfterTurn        func(ctx context.Context, turn *AgentTurnContext) bool
	PrepareNextTurn            func(ctx context.Context) (*AgentLoopTurnUpdate, error)
	PrepareNextTurnWithContext func(context.Context, *PrepareNextTurnContext) (*AgentLoopTurnUpdate, error)
	SteeringMode               QueueMode
	FollowUpMode               QueueMode
	// SessionID is forwarded to providers for cache-aware backends.
	SessionID string
	// Identity overrides DefaultAgentIdentity field by field.
	Identity *ai.ClientIdentity
	// ThinkingBudgets are forwarded to the stream function.
	ThinkingBudgets *ai.ThinkingBudgets
	// Transport is forwarded to the stream function.
	Transport ai.Transport
	// MaxRetryDelayMS caps provider-requested retry delays.
	MaxRetryDelayMS *int
	// ToolExecution is the strategy for multi-tool-call messages.
	ToolExecution ToolExecutionMode
}

// pendingMessageQueue is a mode-aware message queue.
type pendingMessageQueue struct {
	mu       sync.Mutex
	messages []ai.Message
	mode     QueueMode
	// gen counts changes to messages or mode. The defer predicate is caller
	// code, so drainDeferring and hasDeliverable decide on a snapshot with the
	// lock released and re-decide when gen moved meanwhile.
	gen uint64
}

func (q *pendingMessageQueue) enqueue(message ai.Message) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.messages = append(q.messages, message)
	q.gen++
}

// requeue puts messages taken from the queue back at its front, ahead of any
// queued since, so they keep their place.
func (q *pendingMessageQueue) requeue(messages []ai.Message) {
	if len(messages) == 0 {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.messages = append(slices.Clip(messages), q.messages...)
	q.gen++
}

func (q *pendingMessageQueue) hasItems() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.messages) > 0
}

// drainDeferring drains one (or all) messages that isDeferred does not hold,
// leaving deferred messages in place and in order.
//
// isDeferred is caller code, so it never runs under q.mu: the decision is made
// on a snapshot, and a queue change while it ran re-decides on the new state
// (ARCHITECTURE.md: caller-supplied predicates run outside the mutex and may
// reenter; a self-lock here hung the process).
func (q *pendingMessageQueue) drainDeferring(isDeferred func(ai.Message) bool) []ai.Message {
	if isDeferred == nil {
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.drainLocked()
	}
	for {
		q.mu.Lock()
		gen := q.gen
		snapshot := append([]ai.Message(nil), q.messages...)
		all := q.mode == QueueModeAll
		q.mu.Unlock()

		released := make([]bool, len(snapshot))
		count := 0
		for index, message := range snapshot {
			if isDeferred(message) {
				continue
			}
			released[index] = true
			count++
			if !all {
				break
			}
		}

		q.mu.Lock()
		if q.gen != gen {
			// The queue changed (an enqueue, another drain, a clear) while the
			// predicate ran: decide again on the current state.
			q.mu.Unlock()
			continue
		}
		if count == 0 {
			q.mu.Unlock()
			return nil
		}
		out := make([]ai.Message, 0, count)
		kept := make([]ai.Message, 0, len(snapshot)-count)
		for index, message := range snapshot {
			if released[index] {
				out = append(out, message)
				continue
			}
			kept = append(kept, message)
		}
		q.messages = kept
		q.gen++
		q.mu.Unlock()
		return out
	}
}

// hasDeliverable reports whether a message would survive the defer predicate.
// The predicate runs outside the lock, as in drainDeferring.
func (q *pendingMessageQueue) hasDeliverable(isDeferred func(ai.Message) bool) bool {
	if isDeferred == nil {
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.messages) > 0
	}
	for {
		q.mu.Lock()
		gen := q.gen
		snapshot := append([]ai.Message(nil), q.messages...)
		q.mu.Unlock()

		deliverable := slices.ContainsFunc(snapshot, func(message ai.Message) bool {
			return !isDeferred(message)
		})

		q.mu.Lock()
		unchanged := q.gen == gen
		q.mu.Unlock()
		if unchanged {
			return deliverable
		}
	}
}

// drainLocked is drain with the lock held.
func (q *pendingMessageQueue) drainLocked() []ai.Message {
	if q.mode == QueueModeAll {
		drained := q.messages
		q.messages = nil
		if len(drained) > 0 {
			q.gen++
		}
		return drained
	}
	if len(q.messages) == 0 {
		return nil
	}
	first := q.messages[0]
	q.messages[0] = nil
	q.messages = q.messages[1:]
	q.gen++
	return []ai.Message{first}
}

// takeAll removes every queued message regardless of the queue mode.
func (q *pendingMessageQueue) takeAll() []ai.Message {
	q.mu.Lock()
	defer q.mu.Unlock()
	messages := q.messages
	q.messages = nil
	if len(messages) > 0 {
		q.gen++
	}
	return messages
}

func (q *pendingMessageQueue) drain() []ai.Message {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.drainLocked()
}

func (q *pendingMessageQueue) clear() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.messages) > 0 {
		q.messages = nil
		q.gen++
	}
}

func (q *pendingMessageQueue) setMode(mode QueueMode) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.mode != mode {
		q.mode = mode
		q.gen++
	}
}

func (q *pendingMessageQueue) getMode() QueueMode {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.mode
}

type activeRun struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// Listener receives agent events. It runs in subscription order during the
// run settlement; the second argument is the active run's abort context.
type Listener func(ctx context.Context, event AgentEvent) error

// Agent owns the current transcript, emits lifecycle events, executes tools,
// and exposes queueing APIs for steering and follow-up messages.
type Agent struct {
	mu    sync.Mutex
	state *AgentState

	listeners    map[*int]Listener
	listenerKeys []*int
	listenerMu   sync.Mutex

	steeringQueue      *pendingMessageQueue
	batchSteeringQueue *pendingMessageQueue
	followUpQueue      *pendingMessageQueue

	// Options surface (upstream public fields).
	ConvertToLlm          func(messages []ai.Message) []ai.Message
	TransformContext      func(ctx context.Context, messages []ai.Message) []ai.Message
	StreamFunction        StreamFn
	GetAPIKey             func(ctx context.Context, provider string) (string, error)
	OnPayload             func(payload json.RawMessage, model *ai.Model) json.RawMessage
	OnResponse            func(response ai.ProviderResponse, model *ai.Model)
	OnProviderStreamEvent func(data json.RawMessage, model *ai.Model)
	BeforeToolCall        func(ctx context.Context, context *BeforeToolCallContext) (*BeforeToolCallResult, error)
	AfterToolCall         func(ctx context.Context, context *AfterToolCallContext) (*AfterToolCallResult, error)
	MissingToolError      func(toolCall ai.ToolCall) *string
	PrepareRequest        func(ctx context.Context, request *PrepareRequestContext) (*AgentRequestUpdate, error)
	FinishTurn            func(ctx context.Context, turn *AgentTurnContext) (*AgentTurnDecision, error)
	// DeferFollowUp keeps queued user follow-ups for a later run.
	DeferFollowUp func(message ai.Message) bool
	// Deprecated: use FinishTurn.
	ShouldStopAfterTurn        func(ctx context.Context, turn *AgentTurnContext) bool
	PrepareNextTurn            func(ctx context.Context) (*AgentLoopTurnUpdate, error)
	PrepareNextTurnWithContext func(context.Context, *PrepareNextTurnContext) (*AgentLoopTurnUpdate, error)
	SessionID                  string
	Identity                   *ai.ClientIdentity
	ThinkingBudgets            *ai.ThinkingBudgets
	Transport                  ai.Transport
	MaxRetryDelayMS            *int
	ToolExecution              ToolExecutionMode

	// BackgroundToolCalls reports how long a foreground tool call may run before
	// the harness moves it to the background. Zero disables it.
	BackgroundToolCalls func() time.Duration
	// backgroundCalls owns the displaced calls. It is per Agent, so a close stops
	// them and a settled run does not.
	backgroundCalls *backgroundRegistry
	// BackgroundOutputPath names the file a displaced call's output goes to. A nil
	// one reports no path.
	BackgroundOutputPath func(toolCallID string) string
	// ClaimBackgroundOutput marks that file as in use for the call's lifetime, so
	// the host's scratch sweep cannot delete output the notice still names.
	ClaimBackgroundOutput func(path string) func()
	// OnToolBackgrounded is told about each displaced call, so the host can wake
	// the model once it ends.
	OnToolBackgrounded func(handle ToolCallHandle)

	activeRun *activeRun
}

// NewAgent builds an Agent.
func NewAgent(options *AgentOptions) (*Agent, error) {
	if options == nil {
		options = &AgentOptions{}
	}
	initial := options.InitialState
	tools := []AgentTool{}
	var initialMessages []ai.Message
	if initial != nil {
		tools = append([]AgentTool{}, initial.Tools...)
		initialMessages = append([]ai.Message{}, initial.Messages...)
	}
	var declarations []ai.Tool
	for _, tool := range tools {
		declarations = append(declarations, tool.ToolDeclaration())
	}
	prompt := ""
	if initial != nil {
		prompt = initial.SystemPrompt
	}
	initialSystemMessage := ai.CreateInitialSystemMessage(&prompt, declarations)
	if len(initialMessages) > 0 && ai.RoleOf(initialMessages[0]) != ai.RoleSystem && initialSystemMessage != nil {
		initialMessages = append([]ai.Message{initialSystemMessage}, initialMessages...)
	} else if len(initialMessages) == 0 && initialSystemMessage != nil {
		initialMessages = []ai.Message{initialSystemMessage}
	}

	model := (*ai.Model)(nil)
	thinkingLevel := ai.ThinkOff
	if initial != nil {
		model = initial.Model
		thinkingLevel = initial.ThinkingLevel
	}
	if model == nil {
		model = defaultModel()
	}

	state := &AgentState{
		Model:            model,
		ThinkingLevel:    thinkingLevel,
		Tools:            tools,
		Messages:         initialMessages,
		PendingToolCalls: map[string]bool{},
	}
	state.SystemPrompt = ai.GetCurrentSystemPrompt(state.Messages)

	streamFn := options.StreamFn
	if streamFn == nil {
		var err error
		streamFn, err = GetDefaultStreamFn()
		if err != nil {
			return nil, err
		}
	}

	steeringMode := cmp.Or(options.SteeringMode, QueueModeOneAtATime)
	followUpMode := cmp.Or(options.FollowUpMode, QueueModeOneAtATime)
	toolExecution := cmp.Or(options.ToolExecution, ToolExecutionParallel)
	transport := cmp.Or(options.Transport, ai.TransportAuto)
	convertToLlm := options.ConvertToLlm
	if convertToLlm == nil {
		convertToLlm = defaultConvertToLlm
	}

	return &Agent{
		state:                      state,
		listeners:                  map[*int]Listener{},
		steeringQueue:              &pendingMessageQueue{mode: steeringMode},
		batchSteeringQueue:         &pendingMessageQueue{mode: QueueModeAll},
		followUpQueue:              &pendingMessageQueue{mode: followUpMode},
		ConvertToLlm:               convertToLlm,
		TransformContext:           options.TransformContext,
		StreamFunction:             streamFn,
		GetAPIKey:                  options.GetAPIKey,
		OnPayload:                  options.OnPayload,
		OnResponse:                 options.OnResponse,
		OnProviderStreamEvent:      options.OnProviderStreamEvent,
		BeforeToolCall:             options.BeforeToolCall,
		AfterToolCall:              options.AfterToolCall,
		MissingToolError:           options.MissingToolError,
		PrepareRequest:             options.PrepareRequest,
		FinishTurn:                 options.FinishTurn,
		DeferFollowUp:              options.DeferFollowUp,
		ShouldStopAfterTurn:        options.ShouldStopAfterTurn,
		BackgroundToolCalls:        options.BackgroundToolCalls,
		BackgroundOutputPath:       options.BackgroundOutputPath,
		ClaimBackgroundOutput:      options.ClaimBackgroundOutput,
		OnToolBackgrounded:         options.OnToolBackgrounded,
		PrepareNextTurn:            options.PrepareNextTurn,
		PrepareNextTurnWithContext: options.PrepareNextTurnWithContext,
		SessionID:                  options.SessionID,
		Identity:                   options.Identity,
		ThinkingBudgets:            options.ThinkingBudgets,
		Transport:                  transport,
		MaxRetryDelayMS:            options.MaxRetryDelayMS,
		ToolExecution:              toolExecution,
	}, nil
}

func defaultModel() *ai.Model {
	return &ai.Model{
		ID: "unknown", Name: "unknown", API: "unknown", Provider: "unknown",
		Reasoning: false, ContextWindow: 0, MaxTokens: 0,
	}
}

func defaultConvertToLlm(messages []ai.Message) []ai.Message {
	var out []ai.Message
	for _, message := range messages {
		switch ai.RoleOf(message) {
		case ai.RoleSystem, ai.RoleUser, ai.RoleAssistant, ai.RoleToolResult:
			out = append(out, message)
		}
	}
	return out
}

// Subscribe adds a listener; the returned func unsubscribes.
func (a *Agent) Subscribe(listener Listener) func() {
	a.listenerMu.Lock()
	defer a.listenerMu.Unlock()
	key := new(int)
	a.listeners[key] = listener
	a.listenerKeys = append(a.listenerKeys, key)
	return func() {
		a.listenerMu.Lock()
		defer a.listenerMu.Unlock()
		delete(a.listeners, key)
		for i, k := range a.listenerKeys {
			if k == key {
				a.listenerKeys = append(a.listenerKeys[:i], a.listenerKeys[i+1:]...)
				break
			}
		}
	}
}

// State reads the current state snapshot.
func (a *Agent) State() AgentState {
	a.mu.Lock()
	defer a.mu.Unlock()
	snapshot := *a.state
	snapshot.PendingToolCalls = maps.Clone(a.state.PendingToolCalls)
	// Clip the capacity: a caller appending to the snapshot then gets its own
	// array instead of writing into spare slots the agent or another caller
	// also appends into.
	snapshot.Messages = slices.Clip(a.state.Messages)
	return snapshot
}

// SetTools replaces the executable tools (copied).
func (a *Agent) SetTools(tools []AgentTool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Tools = append([]AgentTool{}, tools...)
}

// AppendMessages appends to the transcript in one step. A caller that read
// State().Messages and later called SetMessages would drop whatever was
// appended in between (a run's starting prompt, another caller's append).
func (a *Agent) AppendMessages(messages ...ai.Message) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Messages = append(slices.Clip(a.state.Messages), messages...)
	a.refreshSystemPromptLocked()
}

// SetMessages replaces the transcript (copied).
func (a *Agent) SetMessages(messages []ai.Message) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Messages = append([]ai.Message{}, messages...)
	a.refreshSystemPromptLocked()
}

// refreshSystemPromptLocked replays the current prompt from the transcript, as
// upstream's live systemPrompt getter does (packages/agent/src/agent.ts:90-92).
// Every transcript mutation refreshes it, so State().SystemPrompt is never
// stale for the readers that do not re-derive it (the HTML export,
// coding/interactive/exporthtml.go:718).
func (a *Agent) refreshSystemPromptLocked() {
	a.state.SystemPrompt = ai.GetCurrentSystemPrompt(a.state.Messages)
}

// MessagePrefixIsCurrent captures the current transcript prefix and returns a
// predicate for cache warming (core/sdk.ts cacheContextIsCurrent). Messages are
// append-only between SetMessages calls, which replace the backing slice, so
// retaining this read-only prefix needs no copy or session projection.
func (a *Agent) MessagePrefixIsCurrent(requestModel *ai.Model) func() bool {
	a.mu.Lock()
	prefix := slices.Clip(a.state.Messages)
	a.mu.Unlock()
	return func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if !ai.ModelsAreEqual(a.state.Model, requestModel) || len(a.state.Messages) < len(prefix) {
			return false
		}
		for index, message := range prefix {
			if a.state.Messages[index] != message {
				return false
			}
		}
		return true
	}
}

// SetModel updates the active model.
func (a *Agent) SetModel(model *ai.Model) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Model = model
}

// SetThinkingLevel updates the requested reasoning level.
func (a *Agent) SetThinkingLevel(level ai.ThinkingLevel) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.ThinkingLevel = level
}

// SteeringMode controls how queued steering messages are drained.
func (a *Agent) SteeringMode() QueueMode { return a.steeringQueue.getMode() }

// SetSteeringMode sets the steering drain mode.
func (a *Agent) SetSteeringMode(mode QueueMode) { a.steeringQueue.setMode(mode) }

// FollowUpMode controls how queued follow-up messages are drained.
func (a *Agent) FollowUpMode() QueueMode { return a.followUpQueue.getMode() }

// SetFollowUpMode sets the follow-up drain mode.
func (a *Agent) SetFollowUpMode(mode QueueMode) { a.followUpQueue.setMode(mode) }

// Steer queues a message to be injected after the current assistant turn.
func (a *Agent) Steer(message ai.Message) { a.steeringQueue.enqueue(message) }

// SteerBatch queues messages that drain together at the next steering
// boundary in one turn, regardless of SteeringMode. Regular Steer messages keep
// their mode's one-at-a-time behavior; a batch joins the boundary after the
// regular message drained there.
func (a *Agent) SteerBatch(messages ...ai.Message) {
	for _, message := range messages {
		a.batchSteeringQueue.enqueue(message)
	}
}

// drainSteeringMessages drains the steering boundary: the regular steering
// queue respects its mode, and every queued batch message joins that boundary.
func (a *Agent) drainSteeringMessages() []ai.Message {
	batch := a.batchSteeringQueue.takeAll()
	regular := a.steeringQueue.drain()
	if len(batch) == 0 {
		return regular
	}
	if len(regular) == 0 {
		return batch
	}
	return slices.Concat(regular, batch)
}

// FollowUp queues a message to run only after the agent would otherwise stop.
func (a *Agent) FollowUp(message ai.Message) { a.followUpQueue.enqueue(message) }

// ClearSteeringQueue removes all queued steering messages, including batches.
func (a *Agent) ClearSteeringQueue() {
	a.steeringQueue.clear()
	a.batchSteeringQueue.clear()
}

// TakeFollowUpMessages removes and returns every queued follow-up message.
func (a *Agent) TakeFollowUpMessages() []ai.Message { return a.followUpQueue.takeAll() }

// ReleaseFollowUpMessages removes and returns the follow-ups the queue mode
// admits: one message in one-at-a-time mode (the default), every message in all
// mode. It ignores DeferFollowUp, because its caller releases the queue only
// once the reason for holding it is gone; the messages it leaves behind are
// then delivered by that run's stop boundary, one turn at a time.
func (a *Agent) ReleaseFollowUpMessages() []ai.Message { return a.followUpQueue.drain() }

// RequeueFollowUpMessages puts released follow-ups back at the front of the
// follow-up queue, for a caller whose release could not start its run.
func (a *Agent) RequeueFollowUpMessages(messages []ai.Message) { a.followUpQueue.requeue(messages) }

// ClearFollowUpQueue removes all queued follow-up messages.
func (a *Agent) ClearFollowUpQueue() { a.followUpQueue.clear() }

// ClearAllQueues removes all queued steering and follow-up messages.
func (a *Agent) ClearAllQueues() {
	a.ClearSteeringQueue()
	a.ClearFollowUpQueue()
}

// takeFollowUps drains one follow-up (or all, per the queue mode), skipping
// messages the caller defers. Deferred messages keep their place for a later
// run.
func (a *Agent) takeFollowUps() []ai.Message {
	a.mu.Lock()
	deferFollow := a.DeferFollowUp
	a.mu.Unlock()
	return a.followUpQueue.drainDeferring(deferFollow)
}

// HasDeliverableMessages reports whether a queue holds input the current run
// may receive: steering always counts, follow-ups only when not deferred.
func (a *Agent) HasDeliverableMessages() bool {
	a.mu.Lock()
	deferFollow := a.DeferFollowUp
	a.mu.Unlock()
	return a.steeringQueue.hasItems() || a.batchSteeringQueue.hasItems() || a.followUpQueue.hasDeliverable(deferFollow)
}

// HasQueuedMessages reports whether either queue still holds messages.
func (a *Agent) HasQueuedMessages() bool {
	return a.steeringQueue.hasItems() || a.batchSteeringQueue.hasItems() || a.followUpQueue.hasItems()
}

// Abort cancels the current run, if one is active.
func (a *Agent) Abort() {
	a.mu.Lock()
	run := a.activeRun
	a.mu.Unlock()
	if run != nil {
		run.cancel()
	}
}

// WaitForIdle resolves when the current run and all awaited listeners have
// finished.
func (a *Agent) WaitForIdle(ctx context.Context) error {
	a.mu.Lock()
	run := a.activeRun
	a.mu.Unlock()
	if run == nil {
		return nil
	}
	select {
	case <-run.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Reset clears conversation state and queues while retaining the replayed
// prompt/tool baseline.
func (a *Agent) Reset() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.activeRun != nil {
		return errors.New("Agent is already processing. Wait for completion before resetting.")
	}
	if baseline := ai.GetCurrentSystemMessage(a.state.Messages); baseline != nil {
		a.state.Messages = []ai.Message{baseline}
	} else {
		a.state.Messages = nil
	}
	a.state.IsStreaming = false
	a.state.StreamingMessage = nil
	a.state.PendingToolCalls = map[string]bool{}
	a.state.ErrorMessage = ""
	a.refreshSystemPromptLocked()
	a.followUpQueue.clear()
	a.steeringQueue.clear()
	a.batchSteeringQueue.clear()
	return nil
}

// PromptText starts a new prompt from text (plus optional images).
func (a *Agent) PromptText(ctx context.Context, input string, images ...ai.ImageContent) error {
	content := []ai.Content{ai.TextContent{Text: input}}
	for _, img := range images {
		content = append(content, img)
	}
	message := &ai.UserMessage{Content: ai.StringOrBlocks{Blocks: content}, Timestamp: time.Now().UnixMilli()}
	return a.runPromptMessages(ctx, []ai.Message{message}, false)
}

// PromptMessages starts a new prompt from a message batch.
func (a *Agent) PromptMessages(ctx context.Context, messages []ai.Message) error {
	return a.runPromptMessages(ctx, messages, false)
}

// Continue continues from the current transcript. The last message must be a
// user or tool-result message (an assistant tail drains steering/follow-up
// queues first).
func (a *Agent) Continue(ctx context.Context) error {
	a.mu.Lock()
	if a.activeRun != nil {
		a.mu.Unlock()
		return errors.New("Agent is already processing. Wait for completion before continuing.")
	}
	messages := a.state.Messages
	if len(messages) == 0 {
		a.mu.Unlock()
		return errors.New("No messages to continue from")
	}
	allSystem := true
	for _, message := range messages {
		if ai.RoleOf(message) != ai.RoleSystem {
			allSystem = false
		}
	}
	if allSystem {
		a.mu.Unlock()
		return errors.New("No messages to continue from")
	}
	lastMessage := messages[len(messages)-1]
	a.mu.Unlock()

	if ai.RoleOf(lastMessage) == ai.RoleAssistant {
		queuedSteering := a.drainSteeringMessages()
		if len(queuedSteering) > 0 {
			return a.runPromptMessages(ctx, queuedSteering, true)
		}
		if queuedFollowUps := a.takeFollowUps(); len(queuedFollowUps) > 0 {
			return a.runPromptMessages(ctx, queuedFollowUps, false)
		}
		return errors.New("Cannot continue from message role: assistant")
	}

	a.mu.Lock()
	if a.activeRun != nil {
		a.mu.Unlock()
		return errors.New("Agent is already processing.")
	}
	a.mu.Unlock()
	return a.runWithLifecycle(ctx, func(ctx context.Context) error {
		RunAgentLoopContinue(ctx, a.createContextSnapshot(), a.createLoopConfig(false), sinkOf(a), a.StreamFunction)
		return nil
	})
}

func (a *Agent) runPromptMessages(ctx context.Context, messages []ai.Message, skipInitialSteeringPoll bool) error {
	a.mu.Lock()
	if a.activeRun != nil {
		a.mu.Unlock()
		return errors.New("Agent is already processing a prompt. Use steer() or followUp() to queue messages, or wait for completion.")
	}
	a.mu.Unlock()
	return a.runWithLifecycle(ctx, func(ctx context.Context) error {
		RunAgentLoop(ctx, messages, a.createContextSnapshot(), a.createLoopConfig(skipInitialSteeringPoll), sinkOf(a), a.StreamFunction)
		return nil
	})
}

func (a *Agent) createContextSnapshot() AgentContext {
	a.mu.Lock()
	defer a.mu.Unlock()
	return AgentContext{
		Messages: append([]ai.Message{}, a.state.Messages...),
		Tools:    append([]AgentTool{}, a.state.Tools...),
	}
}

// SetTransport changes the transport used by subsequent agent turns.
func (a *Agent) SetTransport(transport ai.Transport) {
	a.mu.Lock()
	a.Transport = transport
	a.mu.Unlock()
}

func (a *Agent) createLoopConfig(skipInitialSteeringPoll bool) *AgentLoopConfig {
	a.mu.Lock()
	state := *a.state
	transport := a.Transport
	a.mu.Unlock()
	reasoning := state.ThinkingLevel
	if reasoning == ai.ThinkOff {
		reasoning = ""
	}
	config := &AgentLoopConfig{
		SessionID:             a.SessionID,
		Identity:              a.Identity,
		Transport:             transport,
		MaxRetryDelayMs:       a.MaxRetryDelayMS,
		OnPayload:             a.OnPayload,
		OnResponse:            a.OnResponse,
		OnProviderStreamEvent: a.OnProviderStreamEvent,
		Reasoning:             reasoning,
		Model:                 state.Model,
		ConvertToLlm:          a.ConvertToLlm,
		TransformContext:      a.TransformContext,
		GetAPIKey:             a.GetAPIKey,
		ToolExecution:         a.ToolExecution,
	}
	if a.ThinkingBudgets != nil {
		config.ThinkingBudgets = a.ThinkingBudgets
	}
	// Upstream agent.ts createLoopConfig copies prepareRequest and finishTurn
	// into the config, so the run keeps the hooks it started with; the
	// closures capture them for the same reason (and so the loop never reads
	// the public fields while a caller may assign them).
	if prepareRequest := a.PrepareRequest; prepareRequest != nil {
		config.PrepareRequest = func(ctx context.Context, request *PrepareRequestContext) (*AgentRequestUpdate, error) {
			return prepareRequest(a.runContext(), request)
		}
	}
	if finishTurn := a.FinishTurn; finishTurn != nil {
		config.FinishTurn = func(ctx context.Context, turn *AgentTurnContext) (*AgentTurnDecision, error) {
			return finishTurn(a.runContext(), turn)
		}
	}
	if shouldStop := a.ShouldStopAfterTurn; shouldStop != nil {
		config.ShouldStopAfterTurn = func(turn *AgentTurnContext) bool {
			return shouldStop(a.runContext(), turn)
		}
	}
	if a.PrepareNextTurnWithContext != nil || a.PrepareNextTurn != nil {
		config.PrepareNextTurn = func(context *ShouldStopAfterTurnContext) (*AgentLoopTurnUpdate, error) {
			if a.PrepareNextTurnWithContext != nil {
				return a.PrepareNextTurnWithContext(a.runContext(), context)
			}
			return a.PrepareNextTurn(a.runContext())
		}
	}
	// The tool-call hooks take the loop's own context, so they are forwarded
	// as they are. Without this they are stored on the Agent and silently
	// dropped, leaving every call ungated.
	config.BeforeToolCall = a.BeforeToolCall
	config.AfterToolCall = a.AfterToolCall
	config.MissingToolError = a.MissingToolError
	// The backgrounding decision is the harness's, resolved once per run. With no
	// threshold the policy stays nil and every call runs to completion, which is
	// the reference's behaviour.
	if a.BackgroundToolCalls != nil {
		if threshold := a.BackgroundToolCalls(); threshold > 0 {
			// The registry is the Agent's, shared by every run, so a displaced
			// call outlives the run that started it. It is closed only by
			// CloseBackgroundCalls, which the session calls when it is disposed.
			config.backgroundPolicy = &backgroundPolicy{
				threshold:   threshold,
				registry:    a.backgroundRegistry(),
				outputPath:  a.BackgroundOutputPath,
				onRegister:  a.OnToolBackgrounded,
				claimOutput: a.ClaimBackgroundOutput,
				nextID:      newBackgroundHandleID,
			}
		}
	}
	skipPoll := skipInitialSteeringPoll
	config.GetSteeringMessages = func(ctx context.Context) ([]ai.Message, error) {
		// The first poll after a queued-steering continuation is suppressed
		// (upstream's skipInitialSteeringPoll local flag).
		if skipPoll {
			skipPoll = false
			return nil, nil
		}
		return a.drainSteeringMessages(), nil
	}
	config.GetFollowUpMessages = func(ctx context.Context) ([]ai.Message, error) {
		return a.takeFollowUps(), nil
	}
	if a.ConvertToLlm == nil {
		config.ConvertToLlm = defaultConvertToLlm
	}
	return config
}

func (a *Agent) runContext() context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.activeRun == nil {
		return nil
	}
	return a.activeRun.ctx
}

func (a *Agent) runWithLifecycle(ctx context.Context, executor func(ctx context.Context) error) error {
	a.mu.Lock()
	if a.activeRun != nil {
		a.mu.Unlock()
		return errors.New("Agent is already processing.")
	}
	runCtx, cancel := context.WithCancel(contextOrBackground(ctx))
	run := &activeRun{ctx: runCtx, cancel: cancel, done: make(chan struct{})}
	a.activeRun = run
	a.state.IsStreaming = true
	a.state.StreamingMessage = nil
	a.state.ErrorMessage = ""
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.state.IsStreaming = false
		a.state.StreamingMessage = nil
		a.state.PendingToolCalls = map[string]bool{}
		// The run's context lives on activeRun, so clearing it here cannot
		// remove a newer run's context: a process-wide map keyed by the
		// agent could, when its Delete ran outside this critical section).
		a.activeRun = nil
		a.mu.Unlock()
		cancel()
		close(run.done)
	}()

	// Upstream: executor throws become rejected promises caught here, folded
	// into failure lifecycle events.
	err := func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				if failure, ok := r.(error); ok {
					err = failure
				} else {
					err = ai.JSRecoveredError(r)
				}
			}
		}()
		return executor(runCtx)
	}()
	if err != nil {
		return a.handleRunFailure(runCtx, err, ctxDone(runCtx))
	}
	return nil
}

// backgroundContext is context.Background for functions whose parameter named
// context shadows the package.
func backgroundContext() context.Context { return context.Background() }

func contextOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (a *Agent) handleRunFailure(ctx context.Context, err error, aborted bool) error {
	stopReason := ai.StopError
	if aborted {
		stopReason = ai.StopAborted
	}
	message := err.Error()
	if aborted && isContextError(err) {
		// Upstream throws Error("Request was aborted") when the run's signal is
		// aborted; the transcript maps that to "Operation aborted". A wrapped
		// context error counts, so Go's "context canceled" never reaches the
		// transcript (D256).
		message = ai.RequestAbortedMessage
	}
	failureMessage := &ai.AssistantMessage{
		Content:      []ai.Content{ai.TextContent{Text: ""}},
		API:          a.State().Model.API,
		Provider:     a.State().Model.Provider,
		Model:        a.State().Model.ID,
		StopReason:   stopReason,
		ErrorMessage: &message,
		Timestamp:    time.Now().UnixMilli(),
	}
	for _, event := range []AgentEvent{
		{Type: MessageStart, Message: failureMessage},
		{Type: MessageEnd, Message: failureMessage},
		{Type: TurnEnd, Message: failureMessage, ToolResults: []ai.Message{}},
		{Type: AgentEnd, Messages: []ai.Message{failureMessage}},
	} {
		if err := a.processEvents(ctx, event); err != nil {
			return err
		}
	}
	return nil
}

// processEvents reduces internal state for a loop event, then runs listeners
// in subscription order. agent_end only means no further loop events will be
// emitted; the run is idle after listeners settle and finishRun clears state.
func (a *Agent) processEvents(ctx context.Context, event AgentEvent) error {
	a.mu.Lock()
	switch event.Type {
	case MessageStart:
		a.state.StreamingMessage = event.Message
	case MessageUpdate:
		a.state.StreamingMessage = event.Message
	case MessageEnd:
		a.state.StreamingMessage = nil
		a.state.Messages = append(a.state.Messages, event.Message)
		a.refreshSystemPromptLocked()
	case ToolExecutionStart:
		a.state.PendingToolCalls[event.ToolCallID] = true
	case ToolExecutionEnd:
		delete(a.state.PendingToolCalls, event.ToolCallID)
	case TurnEnd:
		if msg, ok := event.Message.(*ai.AssistantMessage); ok && msg.ErrorMessage != nil {
			a.state.ErrorMessage = *msg.ErrorMessage
		}
	case AgentEnd:
		a.state.StreamingMessage = nil
	}
	a.mu.Unlock()

	if ctx == nil {
		a.mu.Lock()
		run := a.activeRun
		a.mu.Unlock()
		if run == nil {
			return errors.New("Agent listener invoked outside active run")
		}
	}

	a.listenerMu.Lock()
	keys := append([]*int{}, a.listenerKeys...)
	listeners := make([]Listener, 0, len(keys))
	for _, key := range keys {
		listeners = append(listeners, a.listeners[key])
	}
	a.listenerMu.Unlock()
	for _, listener := range listeners {
		if err := listener(ctx, event); err != nil {
			return err
		}
	}
	return nil
}

// sinkOf adapts processEvents to the AgentEventSink signature.
func sinkOf(a *Agent) AgentEventSink {
	return func(event AgentEvent) error {
		return a.processEvents(a.runContext(), event)
	}
}
