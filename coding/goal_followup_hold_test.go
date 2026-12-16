package coding

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/goal"
)

// A queued follow-up waits for the goal: the goal's rounds run to completion,
// the agent answers them, and only then does the follow-up become its own run.
func TestGoalHoldsFollowUpsUntilItsFinalAnswer(t *testing.T) {
	manager, dir := newTestSession(t)
	model := &ai.Model{ID: "fixture", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 128}
	var session *AgentSession
	var prompts []string
	round := 0
	streamFn := func(m *ai.Model, transcript ai.TranscriptContext, _ *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		var text strings.Builder
		for _, message := range transcript.Messages {
			text.WriteString(extractTextContent(message))
			text.WriteString("\n")
		}
		prompts = append(prompts, text.String())
		round++
		if round == 2 {
			_, _ = session.GetToolDefinition("set_goal").Execute(context.Background(), "complete", json.RawMessage(`{"status":"complete"}`), nil)
		}
		return textReplyStream(m, "done")
	}
	var err error
	session, err = NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, Model: model, StreamFn: streamFn, Goal: true, ConvertToLlm: ConvertToLlm,
	})
	if err != nil {
		t.Fatal(err)
	}
	settled := 0
	session.Subscribe(func(event *SessionEvent) {
		if event.Type == SessionAgentSettled {
			settled++
		}
	})
	var pending []func(context.Context) error
	session.GoalController().SetStartWork(func(work func(context.Context) error) { pending = append(pending, work) })
	session.FollowUp(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "after the goal"}})
	session.GoalController().HandleCommand("set objective")
	if len(pending) != 1 {
		t.Fatalf("round reservations = %d, want 1", len(pending))
	}

	// Both rounds run to completion: the second one completes the goal, so the
	// follow-up is released as its own run afterwards.
	if err := pending[0](context.Background()); err != nil {
		t.Fatal(err)
	}
	if goalState := session.GoalController().Snapshot().Goal; goalState == nil || goalState.Phase != goal.PhaseComplete {
		t.Fatalf("goal = %+v, want complete", goalState)
	}
	if len(prompts) != 2 {
		t.Fatalf("model runs = %d, want the two goal rounds", len(prompts))
	}
	for _, prompt := range prompts {
		if strings.Contains(prompt, "after the goal") {
			t.Fatalf("follow-up ran before the goal finished: %q", prompt)
		}
	}
	if len(pending) != 2 {
		t.Fatalf("work after completion = %d, want the released follow-up run", len(pending))
	}
	if err := pending[1](context.Background()); err != nil {
		t.Fatal(err)
	}
	if queued := session.GetFollowUpMessages(); len(queued) != 0 {
		t.Fatalf("follow-ups after the released run = %v, want delivered", queued)
	}
	last := prompts[len(prompts)-1]
	if !strings.Contains(last, "after the goal") {
		t.Fatalf("last run prompt = %q, want the released follow-up", last)
	}
	// The goal chain settles once (its second round continues inside the run),
	// and the released follow-up settles as its own run. A release that bypasses
	// the session pipeline would emit no second settled event, leaving the UI
	// busy and skipping retries and compaction for that run.
	if settled != 2 {
		t.Fatalf("agent_settled events = %d, want 2", settled)
	}
}

// Without a host work slot (SDK, print), the released run must wait for the run
// in flight to settle; starting it from the agent-end callback would be
// rejected as "already processing" and the follow-up would be lost.
func TestGoalReleasedFollowUpsRunWithoutAHost(t *testing.T) {
	var session *AgentSession
	var prompts []string
	round := 0
	streamFn := func(m *ai.Model, transcript ai.TranscriptContext, _ *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		var text strings.Builder
		for _, message := range transcript.Messages {
			text.WriteString(extractTextContent(message))
			text.WriteString("\n")
		}
		prompts = append(prompts, text.String())
		round++
		if round == 2 {
			_, _ = session.GetToolDefinition("set_goal").Execute(context.Background(), "complete", json.RawMessage(`{"status":"complete"}`), nil)
		}
		return textReplyStream(m, "done")
	}
	session = newGoalSession(t, streamFn)
	settled := make(chan struct{}, 4)
	session.Subscribe(func(event *SessionEvent) {
		if event.Type == SessionAgentSettled {
			settled <- struct{}{}
		}
	})
	session.FollowUp(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "after the goal"}})
	// No SetStartWork: the release has to wait for the run to settle itself.
	session.GoalController().HandleCommand("set objective")
	deadline := time.After(5 * time.Second)
	for count := range 2 {
		select {
		case <-settled:
		case <-deadline:
			t.Fatalf("agent_settled events = %d, want the goal chain and the released run", count)
		}
	}
	last := prompts[len(prompts)-1]
	if !strings.Contains(last, "after the goal") {
		t.Fatalf("last run prompt = %q, want the released follow-up", last)
	}
}

// A release queued while the session is being disposed must not start a run on
// the closed session.
func TestGoalReleaseSkipsDisposedSession(t *testing.T) {
	manager, dir := newTestSession(t)
	model := &ai.Model{ID: "fixture", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 128}
	var session *AgentSession
	calls := 0
	round := 0
	streamFn := func(m *ai.Model, _ ai.TranscriptContext, _ *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		calls++
		round++
		if round == 2 {
			_, _ = session.GetToolDefinition("set_goal").Execute(context.Background(), "complete", json.RawMessage(`{"status":"complete"}`), nil)
		}
		return textReplyStream(m, "done")
	}
	var err error
	session, err = NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, Model: model, StreamFn: streamFn, Goal: true, ConvertToLlm: ConvertToLlm,
	})
	if err != nil {
		t.Fatal(err)
	}
	var pending []func(context.Context) error
	session.GoalController().SetStartWork(func(work func(context.Context) error) { pending = append(pending, work) })
	session.FollowUp(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "after the goal"}})
	session.GoalController().HandleCommand("set objective")
	if err := pending[0](context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("released work = %d, want 1", len(pending)-1)
	}
	session.Dispose()
	before := calls
	if err := pending[1](context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != before {
		t.Fatalf("disposed session ran %d extra model calls", calls-before)
	}
}

// Dispose marks the session disposed before its abort and cleanup steps, so a
// release the host runs while Dispose is still cleaning up (here: from a
// session resource cleanup) does not start a run either (D385). Upstream dispose
// (agent-session.ts, v1.5.0 f9a26365) is synchronous and cannot interleave.
func TestGoalReleaseDuringDisposeCleanupSkipsTheRun(t *testing.T) {
	manager, dir := newTestSession(t)
	model := &ai.Model{ID: "fixture", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 128}
	var session *AgentSession
	calls := 0
	streamFn := func(m *ai.Model, _ ai.TranscriptContext, _ *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		calls++
		if calls == 2 {
			_, _ = session.GetToolDefinition("set_goal").Execute(context.Background(), "complete", json.RawMessage(`{"status":"complete"}`), nil)
		}
		return textReplyStream(m, "done")
	}
	var err error
	session, err = NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, Model: model, StreamFn: streamFn, Goal: true, ConvertToLlm: ConvertToLlm,
	})
	if err != nil {
		t.Fatal(err)
	}
	var pending []func(context.Context) error
	session.GoalController().SetStartWork(func(work func(context.Context) error) { pending = append(pending, work) })
	session.FollowUp(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "after the goal"}})
	session.GoalController().HandleCommand("set objective")
	if err := pending[0](context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("released work = %d, want 1", len(pending)-1)
	}
	before := calls
	ran := false
	t.Cleanup(RegisterSessionResourceCleanup(func(string) {
		if ran {
			return
		}
		ran = true
		if err := pending[1](context.Background()); err != nil {
			t.Error(err)
		}
	}))
	session.Dispose()
	if !ran {
		t.Fatal("the resource cleanup did not run during Dispose")
	}
	if calls != before {
		t.Fatalf("release during Dispose ran %d extra model calls", calls-before)
	}
}

// A release racing Dispose either starts nothing or starts a run Dispose's
// abort reaches: the disposed check and the run start share one critical
// section with Dispose's mark-then-abort (D385). A model call that outlives
// Dispose uncancelled is the run nothing could stop.
func TestGoalReleaseRacingDisposeLeavesNoUnabortableRun(t *testing.T) {
	model := &ai.Model{ID: "fixture", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 128}
	const rounds = 20
	for round := range rounds {
		manager, dir := newTestSession(t)
		var session *AgentSession
		var calls atomic.Int32
		var unaborted atomic.Int32
		var released sync.WaitGroup
		streamFn := func(m *ai.Model, _ ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			call := calls.Add(1)
			if call == 2 {
				_, _ = session.GetToolDefinition("set_goal").Execute(context.Background(), "complete", json.RawMessage(`{"status":"complete"}`), nil)
			}
			stream := ai.NewAssistantMessageEventStream()
			done := &ai.AssistantMessage{
				API: m.API, Provider: m.Provider, Model: m.ID, StopReason: ai.StopStop,
				Content: ai.ContentList{ai.TextContent{Text: "done"}},
			}
			if call <= 2 {
				go stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: done})
				return stream
			}
			// The released run's call: it must be cancelled by Dispose.
			released.Go(func() {
				select {
				case <-options.Ctx.Done():
					aborted := &ai.AssistantMessage{API: m.API, Provider: m.Provider, Model: m.ID, StopReason: ai.StopAborted}
					stream.Push(ai.AssistantMessageEvent{Type: ai.EventError, Reason: ai.StopAborted, Error: aborted})
				case <-time.After(2 * time.Second):
					unaborted.Add(1)
					stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: done})
				}
			})
			return stream
		}
		var err error
		session, err = NewAgentSession(&SessionConfig{
			Cwd: dir, Sessions: manager, Model: model, StreamFn: streamFn, Goal: true, ConvertToLlm: ConvertToLlm,
		})
		if err != nil {
			t.Fatal(err)
		}
		var pending []func(context.Context) error
		session.GoalController().SetStartWork(func(work func(context.Context) error) { pending = append(pending, work) })
		session.FollowUp(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "after the goal"}})
		session.GoalController().HandleCommand("set objective")
		if err := pending[0](context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(pending) != 2 {
			t.Fatalf("released work = %d, want 1", len(pending)-1)
		}
		start := make(chan struct{})
		var group sync.WaitGroup
		group.Add(2)
		go func() {
			defer group.Done()
			<-start
			_ = pending[1](context.Background())
		}()
		go func() {
			defer group.Done()
			<-start
			// Stagger Dispose so some rounds land it while the release is
			// between its check and the run start.
			time.Sleep(time.Duration(round) * 25 * time.Microsecond)
			session.Dispose()
		}()
		close(start)
		group.Wait()
		released.Wait()
		if unaborted.Load() != 0 {
			t.Fatal("the released run's model call outlived Dispose uncancelled")
		}
	}
}

// A released follow-up run that finds another caller's run already started
// queues the follow-ups behind that run rather than failing "already
// processing" and dropping them (D438). Upstream has no goal hold; its
// follow-ups stay queued until a run takes them.
func TestGoalReleasedFollowUpsQueueBehindARunThatStartedFirst(t *testing.T) {
	var session *AgentSession
	var calls atomic.Int32
	interloperStarted := make(chan struct{})
	finishInterloper := make(chan struct{})
	var finishOnce sync.Once
	finish := func() { finishOnce.Do(func() { close(finishInterloper) }) }
	defer finish()
	streamFn := func(m *ai.Model, _ ai.TranscriptContext, _ *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		call := calls.Add(1)
		if call == 2 {
			_, _ = session.GetToolDefinition("set_goal").Execute(context.Background(), "complete", json.RawMessage(`{"status":"complete"}`), nil)
		}
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			if call == 3 {
				close(interloperStarted)
				<-finishInterloper
			}
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: &ai.AssistantMessage{
				API: m.API, Provider: m.Provider, Model: m.ID, StopReason: ai.StopStop,
				Content: ai.ContentList{ai.TextContent{Text: "done"}},
			}})
		}()
		return stream
	}
	session = newGoalSession(t, streamFn)
	defer session.Dispose()
	var pending []func(context.Context) error
	session.GoalController().SetStartWork(func(work func(context.Context) error) { pending = append(pending, work) })
	session.FollowUp(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "after the goal"}})
	session.GoalController().HandleCommand("set objective")
	if err := pending[0](context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("released work = %d, want 1", len(pending)-1)
	}

	// Another caller's run starts before the host runs the release.
	interloper := make(chan error, 1)
	go func() { interloper <- session.Prompt(context.Background(), "interloper", nil) }()
	select {
	case <-interloperStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the interloper run did not start")
	}
	if err := pending[1](context.Background()); err != nil {
		t.Fatalf("the released follow-up run failed: %v", err)
	}
	finish()
	select {
	case err := <-interloper:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the interloper run did not finish")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := session.WaitForIdle(ctx); err != nil {
		t.Fatal(err)
	}
	delivered := 0
	for _, message := range session.Agent.State().Messages {
		if user, ok := message.(*ai.UserMessage); ok && contentTextJoinedNoSep(user.Content) == "after the goal" {
			delivered++
		}
	}
	if delivered != 1 {
		t.Fatalf("the released follow-up reached the transcript %d times, want once", delivered)
	}
	if queued := session.GetFollowUpMessages(); len(queued) != 0 {
		t.Fatalf("follow-ups still displayed as queued: %v", queued)
	}
}

// newGoalSession is a goal-enabled session on a fixture model that streams
// through streamFn.
func newGoalSession(t *testing.T, streamFn agent.StreamFn) *AgentSession {
	t.Helper()
	manager, dir := newTestSession(t)
	model := &ai.Model{ID: "fixture", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 128}
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, Model: model, StreamFn: streamFn, Goal: true, ConvertToLlm: ConvertToLlm,
	})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

// A run aborted while a tool call is in flight ends with the tool result, so
// its last assistant message still reports toolUse. The goal has to read the
// run's own abort flag: otherwise Escape during a tool call queues the next
// round, and the follow-ups the goal held start on their own instead of
// returning to the editor.
func TestGoalAbortDuringToolCallPausesAndKeepsFollowUpsQueued(t *testing.T) {
	manager, dir := newTestSession(t)
	model := &ai.Model{ID: "fixture", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 128}
	started := make(chan struct{})
	var startedOnce sync.Once
	tool := testTool("slow")
	tool.Execute = func(ctx context.Context, _ string, _ json.RawMessage, _ func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
		startedOnce.Do(func() { close(started) })
		<-ctx.Done()
		return agent.AgentToolResult{}, ctx.Err()
	}
	requests := 0
	streamFn := func(m *ai.Model, _ ai.TranscriptContext, _ *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		stream := ai.NewAssistantMessageEventStream()
		requests++
		if requests == 1 {
			go stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopToolUse, Message: &ai.AssistantMessage{
				API: m.API, Provider: m.Provider, Model: m.ID, StopReason: ai.StopToolUse,
				Content: ai.ContentList{ai.ToolCall{ID: "call-1", Name: "slow", Arguments: json.RawMessage(`{}`)}},
			}})
			return stream
		}
		go stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: &ai.AssistantMessage{
			API: m.API, Provider: m.Provider, Model: m.ID, StopReason: ai.StopStop,
			Content: ai.ContentList{ai.TextContent{Text: "done"}},
		}})
		return stream
	}
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, Model: model, StreamFn: streamFn, ConvertToLlm: ConvertToLlm,
		Tools: []agent.AgentTool{tool}, Goal: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()
	var pending []func(context.Context) error
	session.GoalController().SetStartWork(func(work func(context.Context) error) { pending = append(pending, work) })
	session.FollowUp(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "after the goal"}})
	session.GoalController().HandleCommand("set objective")
	if len(pending) != 1 {
		t.Fatalf("round reservations = %d, want 1", len(pending))
	}
	roundDone := make(chan error, 1)
	go func() { roundDone <- pending[0](context.Background()) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the slow tool did not start")
	}
	session.AbortAsync()
	select {
	case err := <-roundDone:
		if err != nil {
			t.Fatalf("round: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the aborted round did not return")
	}

	if snapshot := session.GoalController().Snapshot().Goal; snapshot == nil || snapshot.Phase != goal.PhasePaused {
		t.Fatalf("goal = %+v, want paused", snapshot)
	}
	if queued := session.PendingMessageCount(); queued != 1 {
		t.Fatalf("queued messages = %d, want the follow-up only", queued)
	}
	if len(pending) != 1 {
		t.Fatalf("scheduled work = %d, want no released run after the abort", len(pending))
	}
}
