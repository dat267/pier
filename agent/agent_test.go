package agent

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/dat267/pier/ai"
)

// Port of the core subset of packages/agent/test/agent.test.ts.

func TestAgentDefaultState(t *testing.T) {
	agent, err := NewAgent(&AgentOptions{StreamFn: unusedStreamFn()})
	if err != nil {
		t.Fatal(err)
	}
	state := agent.State()
	if state.Model == nil || state.ThinkingLevel != ai.ThinkOff || state.Tools == nil ||
		state.Messages != nil || state.IsStreaming || state.StreamingMessage != nil ||
		state.PendingToolCalls == nil || len(state.PendingToolCalls) != 0 || state.ErrorMessage != "" {
		t.Fatalf("default state = %+v", state)
	}
}

// Reference: packages/agent/src/agent.ts constructor defaults convertToLlm to
// defaultConvertToLlm on the agent itself, not only when a loop snapshot is
// built. Callers read the public field directly.
func TestAgentDefaultsConvertToLlm(t *testing.T) {
	agent, err := NewAgent(&AgentOptions{StreamFn: unusedStreamFn()})
	if err != nil {
		t.Fatal(err)
	}
	if agent.ConvertToLlm == nil {
		t.Fatal("ConvertToLlm was left nil; want defaultConvertToLlm")
	}
	messages := []ai.Message{
		&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hi"}},
		&ai.CustomMessage{Role: "custom"},
	}
	if converted := agent.ConvertToLlm(messages); len(converted) != 1 {
		t.Fatalf("default ConvertToLlm = %d messages, want only the user message", len(converted))
	}
}

// TestAgentStateSystemPromptFollowsTheTranscript pins D813: upstream's
// agent.state.systemPrompt is a live getter over messages
// (packages/agent/src/agent.ts:90-92, v1.8.0), so it follows every transcript
// mutation. Pier stored it eagerly, refreshing only on message_end, and the HTML
// export reads the stored field (coding/interactive/exporthtml.go:718,728).
func TestAgentStateSystemPromptFollowsTheTranscript(t *testing.T) {
	newAgent := func(t *testing.T) *Agent {
		t.Helper()
		agent, err := NewAgent(&AgentOptions{StreamFn: unusedStreamFn()})
		if err != nil {
			t.Fatal(err)
		}
		return agent
	}
	system := &ai.SystemMessage{Content: ai.StringOrBlocks{Text: "You are a helpful assistant."}}

	t.Run("SetMessages", func(t *testing.T) {
		agent := newAgent(t)
		agent.SetMessages([]ai.Message{system})
		if got := agent.State().SystemPrompt; got != "You are a helpful assistant." {
			t.Fatalf("systemPrompt = %q, want the transcript's system message", got)
		}
	})

	t.Run("AppendMessages", func(t *testing.T) {
		agent := newAgent(t)
		agent.AppendMessages(system)
		if got := agent.State().SystemPrompt; got != "You are a helpful assistant." {
			t.Fatalf("systemPrompt = %q, want the transcript's system message", got)
		}
	})

	t.Run("SetMessages clearing", func(t *testing.T) {
		agent := newAgent(t)
		agent.SetMessages([]ai.Message{system})
		agent.SetMessages(nil)
		if got := agent.State().SystemPrompt; got != "" {
			t.Fatalf("systemPrompt = %q, want empty after the transcript was cleared", got)
		}
	})

	t.Run("Reset", func(t *testing.T) {
		agent := newAgent(t)
		agent.SetMessages([]ai.Message{
			system,
			&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hi"}},
		})
		if err := agent.Reset(); err != nil {
			t.Fatal(err)
		}
		if got := agent.State().SystemPrompt; got != "You are a helpful assistant." {
			t.Fatalf("systemPrompt = %q, want the retained baseline", got)
		}
	})
}

func TestAgentCustomInitialState(t *testing.T) {
	customModel := &ai.Model{ID: "gpt-4o-mini", Name: "gpt-4o-mini", API: "openai-responses", Provider: "openai"}
	agent, err := NewAgent(&AgentOptions{
		StreamFn: unusedStreamFn(),
		InitialState: &AgentInitialState{
			SystemPrompt: "You are a helpful assistant.", Model: customModel, ThinkingLevel: ai.ThinkLow,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	state := agent.State()
	if len(state.Messages) != 1 {
		t.Fatalf("messages = %v", messageRoles(state.Messages))
	}
	sys := state.Messages[0].(*ai.SystemMessage)
	if sys.Content.Text != "You are a helpful assistant." || sys.Timestamp != 0 {
		t.Fatalf("initial system = %+v", sys)
	}
	if state.Model != customModel || state.ThinkingLevel != ai.ThinkLow {
		t.Fatalf("model/thinking = %v/%v", state.Model, state.ThinkingLevel)
	}
}

func TestAgentInitialToolsDeclared(t *testing.T) {
	tool := makeTool("echo")
	agent, err := NewAgent(&AgentOptions{
		StreamFn:     unusedStreamFn(),
		InitialState: &AgentInitialState{SystemPrompt: "You are helpful.", Tools: []AgentTool{tool}},
	})
	if err != nil {
		t.Fatal(err)
	}
	initial := agent.State().Messages[0].(*ai.SystemMessage)
	if initial.Content.Text != "You are helpful." {
		t.Fatalf("content = %q", initial.Content.Text)
	}
	if len(initial.ToolsAdded) != 1 || initial.ToolsAdded[0].Name != "echo" {
		t.Fatalf("toolsAdded = %+v", initial.ToolsAdded)
	}
}

func TestAgentDeclaresToolLoadoutChanges(t *testing.T) {
	// Upstream: requests record the declared-tool delta per call.
	var mu sync.Mutex
	var requests [][]string
	streamFn := func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		mu.Lock()
		var entry []string
		for _, message := range context.Messages {
			if sys, ok := message.(*ai.SystemMessage); ok {
				added := "+"
				for _, tool := range sys.ToolsAdded {
					added += tool.Name + ","
				}
				removed := "-"
				for _, tool := range sys.ToolsRemoved {
					removed += tool.Name + ","
				}
				entry = append(entry, added, removed)
			}
		}
		requests = append(requests, entry)
		mu.Unlock()
		stream := ai.NewAssistantMessageEventStream()
		stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop,
			Message: createAssistantMessage(ai.ContentList{ai.TextContent{Text: "done"}}, ai.StopStop)})
		return stream
	}
	first, second := makeTool("first"), makeTool("second")
	agent, _ := NewAgent(&AgentOptions{
		InitialState: &AgentInitialState{SystemPrompt: "You are helpful.", Tools: []AgentTool{first}},
		StreamFn:     streamFn,
	})

	if err := agent.PromptText(context.Background(), "one"); err != nil {
		t.Fatal(err)
	}
	agent.SetTools([]AgentTool{second})
	if err := agent.PromptText(context.Background(), "two"); err != nil {
		t.Fatal(err)
	}
	if err := agent.PromptText(context.Background(), "three"); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 3 {
		t.Fatalf("requests = %v", requests)
	}
	// Upstream expectation: the first request carries the transcript's initial
	// declaration, the second announces the swap, and the third re-sends that
	// declaration unchanged. declareToolChanges only rewrites the system message
	// when the executable set differs from the declaration, so a later request
	// carries the recorded delta instead of a new one.
	want := [][]string{
		{"+first,", "-"},
		{"+first,", "-", "+second,", "-first,"},
		{"+first,", "-", "+second,", "-first,"},
	}
	for index := range want {
		if !slices.Equal(requests[index], want[index]) {
			t.Fatalf("requests[%d] = %v; want %v", index, requests[index], want[index])
		}
	}
	var updates []*ai.SystemMessage
	for _, m := range agent.State().Messages {
		if sys, ok := m.(*ai.SystemMessage); ok && len(sys.ToolsRemoved) > 0 {
			updates = append(updates, sys)
		}
	}
	if len(updates) != 1 {
		t.Fatalf("updates = %d", len(updates))
	}
	if len(updates[0].ToolsAdded) != 1 || updates[0].ToolsAdded[0].Name != "second" ||
		len(updates[0].ToolsRemoved) != 1 || updates[0].ToolsRemoved[0].Name != "first" {
		t.Fatalf("update = %+v", updates[0])
	}
	// The initial declaration carries no executable fields.
	initial := agent.State().Messages[0].(*ai.SystemMessage)
	if len(initial.ToolsAdded) != 1 || initial.ToolsAdded[0].Description != "first tool" {
		t.Fatalf("initial = %+v", initial.ToolsAdded)
	}
}

func TestAgentResetRestoresBaseline(t *testing.T) {
	agent, _ := NewAgent(&AgentOptions{
		StreamFn:     unusedStreamFn(),
		InitialState: &AgentInitialState{SystemPrompt: "base", Tools: []AgentTool{makeTool("echo")}},
	})
	if err := agent.PromptText(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if err := agent.Reset(); err != nil {
		t.Fatal(err)
	}
	messages := agent.State().Messages
	if len(messages) != 1 || ai.RoleOf(messages[0]) != "system" {
		t.Fatalf("after reset = %v", messageRoles(messages))
	}
	sys := messages[0].(*ai.SystemMessage)
	if sys.Content.Text != "base" || len(sys.ToolsAdded) != 1 {
		t.Fatalf("baseline = %+v", sys)
	}
}

// D312: Go snapshots listeners before dispatch; an unsubscribe from an earlier
// callback takes effect on the next event. Upstream iterates its live Set, so
// removing a later listener during dispatch skips it for the current event.
func TestAgentUnsubscribeDuringDispatchUsesListenerSnapshot(t *testing.T) {
	agent, err := NewAgent(&AgentOptions{StreamFn: unusedStreamFn()})
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	var unsubscribeSecond func()
	agent.Subscribe(func(_ context.Context, event AgentEvent) error {
		if event.Type == TurnStart {
			seen = append(seen, "first")
			unsubscribeSecond()
		}
		return nil
	})
	unsubscribeSecond = agent.Subscribe(func(_ context.Context, event AgentEvent) error {
		if event.Type == TurnStart {
			seen = append(seen, "second")
		}
		return nil
	})
	if err := agent.processEvents(context.Background(), AgentEvent{Type: TurnStart}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"first", "second"}; !slices.Equal(seen, want) {
		t.Fatalf("listeners invoked = %v, want snapshot order %v", seen, want)
	}
}

func TestAgentSubscribeAndLifecycle(t *testing.T) {
	streamFn, _ := mockStreamFn(createAssistantMessage(ai.ContentList{ai.TextContent{Text: "reply"}}, ai.StopStop))
	agent, _ := NewAgent(&AgentOptions{StreamFn: streamFn})

	var mu sync.Mutex
	var events []string
	cancel := agent.Subscribe(func(ctx context.Context, event AgentEvent) error {
		mu.Lock()
		events = append(events, event.Type)
		mu.Unlock()
		return nil
	})
	defer cancel()

	if err := agent.PromptText(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	wantEvents := []string{AgentStart, TurnStart, MessageStart, MessageEnd, MessageStart, MessageEnd, TurnEnd, AgentEnd}
	if !slices.Equal(events, wantEvents) {
		t.Fatalf("events = %v, want %v", events, wantEvents)
	}
	// isStreaming false after settle.
	if agent.State().IsStreaming {
		t.Fatal("agent should be idle")
	}
	// Transcript grew with the assistant reply.
	if got, want := messageRoles(agent.State().Messages), []string{"user", "assistant"}; !slices.Equal(got, want) {
		t.Fatalf("transcript = %v, want %v", got, want)
	}
}

func TestAgentQueuesAndModes(t *testing.T) {
	streamFn, calls := mockStreamFn(
		createAssistantMessage(ai.ContentList{ai.TextContent{Text: "1"}}, ai.StopStop),
		createAssistantMessage(ai.ContentList{ai.TextContent{Text: "2"}}, ai.StopStop),
	)
	agent, _ := NewAgent(&AgentOptions{StreamFn: streamFn})

	agent.Steer(createUserMessage("steer-me"))
	if !agent.HasQueuedMessages() {
		t.Fatal("queue should have items")
	}
	// Queued steering is not yet in the transcript.
	if len(agent.State().Messages) != 0 {
		t.Fatal("queued message must not leak into state")
	}
	// The loop's AT-START steering poll injects it before the first response,
	// so one prompt run + one steering message = one LLM call.
	if err := agent.PromptText(context.Background(), "start"); err != nil {
		t.Fatal(err)
	}
	if agent.HasQueuedMessages() {
		t.Fatal("steering should have been drained")
	}
	if *calls != 1 {
		t.Fatalf("calls = %d; want 1", *calls)
	}

	// one-at-a-time: two queued steers drain one per poll.
	agent.Steer(createUserMessage("s1"))
	agent.Steer(createUserMessage("s2"))
	if agent.steeringQueue.getMode() != QueueModeOneAtATime {
		t.Fatal("default steering mode is one-at-a-time")
	}
	agent.SetSteeringMode(QueueModeAll)
	if agent.steeringQueue.getMode() != QueueModeAll {
		t.Fatal("mode setter failed")
	}
	agent.ClearAllQueues()
	if agent.HasQueuedMessages() {
		t.Fatal("queues should be cleared")
	}
}

// Pier-only batch steering (D538): messages queued together enter the transcript in
// one turn even when the steering mode is one-at-a-time, while a regular
// steering message still drains at its own boundary.
func TestAgentSteerBatchDrainsTogether(t *testing.T) {
	streamFn, calls := mockStreamFn(
		createAssistantMessage(ai.ContentList{ai.TextContent{Text: "one"}}, ai.StopStop),
		createAssistantMessage(ai.ContentList{ai.TextContent{Text: "two"}}, ai.StopStop),
	)
	a, err := NewAgent(&AgentOptions{StreamFn: streamFn})
	if err != nil {
		t.Fatal(err)
	}
	a.Steer(createUserMessage("single-1"))
	a.Steer(createUserMessage("single-2"))
	a.SteerBatch(createUserMessage("batch-1"), createUserMessage("batch-2"))
	if err := a.PromptText(context.Background(), "start"); err != nil {
		t.Fatal(err)
	}
	if *calls != 2 {
		t.Fatalf("model calls = %d, want 2 (the batch joins the first boundary, then the second single steer)", *calls)
	}
	var users []string
	for _, message := range a.State().Messages {
		if _, ok := message.(*ai.UserMessage); ok {
			users = append(users, messageText(message))
		}
	}
	want := []string{"start", "single-1", "batch-1", "batch-2", "single-2"}
	if !slices.Equal(users, want) {
		t.Fatalf("user messages = %q, want %q", users, want)
	}
}

func TestAgentSteerBatchClearsWithSteeringQueue(t *testing.T) {
	a, err := NewAgent(&AgentOptions{StreamFn: unusedStreamFn()})
	if err != nil {
		t.Fatal(err)
	}
	a.SteerBatch(createUserMessage("batch"))
	if !a.HasQueuedMessages() || !a.HasDeliverableMessages() {
		t.Fatal("batch steering is not reported as queued")
	}
	a.ClearSteeringQueue()
	if a.HasQueuedMessages() || a.HasDeliverableMessages() {
		t.Fatal("ClearSteeringQueue left batch steering queued")
	}
}

func TestAgentContinueFromAssistantTail(t *testing.T) {
	// continue() with an assistant tail drains steering first.
	streamFn, calls := mockStreamFn(createAssistantMessage(ai.ContentList{ai.TextContent{Text: "r"}}, ai.StopStop))
	agent, _ := NewAgent(&AgentOptions{StreamFn: streamFn})

	// Seed transcript with an assistant tail via a prompt run.
	if err := agent.PromptText(context.Background(), "start"); err != nil {
		t.Fatal(err)
	}
	agent.Steer(createUserMessage("queued"))
	if err := agent.Continue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if *calls != 2 {
		t.Fatalf("calls = %d; want 2", *calls)
	}
	// user(start), assistant, user(queued steer), assistant(reply).
	if got, want := messageRoles(agent.State().Messages), []string{"user", "assistant", "user", "assistant"}; !slices.Equal(got, want) {
		t.Fatalf("transcript = %v, want %v", got, want)
	}
	// A second continue with empty queues errors.
	if err := agent.Continue(context.Background()); err == nil ||
		err.Error() != "Cannot continue from message role: assistant" {
		t.Fatalf("continue error = %v", err)
	}
}

func TestAgentDoublePromptErrors(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	slowFn := func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			<-block
			msg := createAssistantMessage(ai.ContentList{ai.TextContent{Text: "slow"}}, ai.StopStop)
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: msg})
		}()
		return stream
	}
	agent, _ := NewAgent(&AgentOptions{StreamFn: slowFn})

	runErr := make(chan error, 1)
	go func() { runErr <- agent.PromptText(context.Background(), "first") }()
	time.Sleep(20 * time.Millisecond)

	// agent.ts:385 names the caller's methods in lowerCamel and the reference's
	// own test pins that string, so a user pasting this error needs that spelling
	// rather than pier's exported Go names.
	if err := agent.PromptText(context.Background(), "second"); err == nil ||
		err.Error() != "Agent is already processing a prompt. Use steer() or followUp() to queue messages, or wait for completion." {
		t.Fatalf("double prompt error = %v", err)
	}
	if err := agent.Reset(); err == nil {
		t.Fatal("reset during processing must error")
	}
	if err := agent.Continue(context.Background()); err == nil {
		t.Fatal("continue during processing must error")
	}
}

// pi v1.4.0 (4a080252), agent.ts PendingMessageQueue.drain replaces the
// queue with messages.slice(drained.length), releasing consumed slots. Once
// the transcript is replaced too, the delivered message must be collectible.
func TestDrainedAgentQueuesReleaseDeliveredMessages(t *testing.T) {
	for _, followUp := range []bool{false, true} {
		for _, mode := range []QueueMode{QueueModeOneAtATime, QueueModeAll} {
			t.Run(fmt.Sprintf("followUp=%t/mode=%s", followUp, mode), func(t *testing.T) {
				a, err := NewAgent(&AgentOptions{StreamFn: unusedStreamFn(), SteeringMode: mode, FollowUpMode: mode})
				if err != nil {
					t.Fatal(err)
				}
				message := enqueueAgentRetentionMessage(a, followUp)
				if err := a.PromptText(context.Background(), "start"); err != nil {
					t.Fatal(err)
				}
				if a.HasQueuedMessages() {
					t.Fatal("run did not consume the queued message")
				}
				// Keeping it in the active transcript is legitimate. Replacing
				// that transcript must not leave an empty queue owning it.
				a.SetMessages(nil)
				runtime.GC()
				if message.Value() != nil {
					t.Fatal("empty queue retains a delivered message after transcript replacement")
				}
				runtime.KeepAlive(a)
			})
		}
	}
}

func enqueueAgentRetentionMessage(a *Agent, followUp bool) weak.Pointer[ai.UserMessage] {
	message := createUserMessage(strings.Repeat("queued", 1024))
	if followUp {
		a.FollowUp(message)
	} else {
		a.Steer(message)
	}
	return weak.Make(message)
}

// Reference: pi v1.4.0 agent.ts state/processEvents run on one JS thread.
// A Go snapshot must not expose the map that later tool events mutate.
func TestStatePendingCallsSnapshotIsIndependent(t *testing.T) {
	a, err := NewAgent(&AgentOptions{StreamFn: unusedStreamFn()})
	if err != nil {
		t.Fatal(err)
	}
	var snapshot AgentState
	a.Subscribe(func(_ context.Context, e AgentEvent) error {
		if e.Type == ToolExecutionStart {
			snapshot = a.State()
		}
		return nil
	})
	if err := a.processEvents(context.Background(), AgentEvent{Type: ToolExecutionStart, ToolCallID: "call"}); err != nil {
		t.Fatal(err)
	}
	if err := a.processEvents(context.Background(), AgentEvent{Type: ToolExecutionEnd, ToolCallID: "call"}); err != nil {
		t.Fatal(err)
	}
	if !snapshot.PendingToolCalls["call"] {
		t.Fatal("tool end mutated the earlier snapshot")
	}
	delete(snapshot.PendingToolCalls, "call")
	if len(a.State().PendingToolCalls) != 0 {
		t.Fatal("unexpected active calls")
	}
}

// Reference: pi v1.10.0 (23b38e60d) packages/agent/src/agent.ts
// createMutableAgentState only unshifts the initial system message when
// createInitialSystemMessage returns one (utils/transcript.ts returns
// undefined for an empty prompt and no tools). The port unshifted a nil
// message whenever the first supplied message was not a system message.
func TestNewAgentDoesNotPrependANilSystemMessage(t *testing.T) {
	user := &ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}}
	a, err := NewAgent(&AgentOptions{
		InitialState: &AgentInitialState{SystemPrompt: "", Messages: []ai.Message{user}},
		StreamFn:     unusedStreamFn(),
	})
	if err != nil {
		t.Fatal(err)
	}
	messages := a.State().Messages
	if len(messages) != 1 || messages[0] == nil || ai.RoleOf(messages[0]) != ai.RoleUser {
		t.Fatalf("initial messages = %#v, want only the supplied user message", messages)
	}
}
