package coding

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// backgroundTestOutputPath returns a per-test output path function. The
// isolated CI job runs each test of a package in its own process at the same
// time, so a shared /tmp name would let parallel tests truncate or remove each
// other's file.
func backgroundTestOutputPath(t *testing.T) func(string) string {
	t.Helper()
	dir := t.TempDir()
	return func(toolCallID string) string {
		return filepath.Join(dir, toolCallID+".log")
	}
}

// A displaced call wakes the model exactly once, with one notice carrying the
// result. The session is idle when the call ends, so the notice starts a run
// itself: queued alone it would wait for the user's next message. It is an
// ordinary user message, so the transcript shape is the reference's.
func TestSessionWakesOncePerBackgroundCall(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	manager, dir := newTestSession(t)
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, StreamFn: stubStreamFn, ConvertToLlm: ConvertToLlm,
		Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		Tools: []agent.AgentTool{testTool("read")},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()

	handle := agent.ToolCallHandle{
		ID: "bg-1", ToolCallID: "c1", ToolName: "bash", OutputPath: "/tmp/out.log",
		Wait: func() agent.AgentToolResult {
			return agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "the slow output"}}}
		},
	}
	session.watchBackgroundCall(handle)

	notices := func() []string {
		var found []string
		for _, message := range session.Agent.State().Messages {
			if text := backgroundNoticeText(message); strings.Contains(text, "bg-1") {
				found = append(found, text)
			}
		}
		return found
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(notices()) == 0 {
		time.Sleep(time.Millisecond)
	}
	if err := session.WaitForIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	found := notices()
	if len(found) != 1 {
		t.Fatalf("an idle session ran %d notices, want exactly one", len(found))
	}
	for _, want := range []string{"bg-1", "bash", "the slow output"} {
		if !strings.Contains(found[0], want) {
			t.Errorf("the notice lacks %q: %q", want, found[0])
		}
	}
	// The run answered it, and nothing is left queued for a second wake-up.
	if last, ok := session.Agent.State().Messages[len(session.Agent.State().Messages)-1].(*ai.AssistantMessage); !ok || last.StopReason != ai.StopStop {
		t.Fatalf("the notice's run did not end with the model's reply")
	}
	time.Sleep(20 * time.Millisecond)
	if extra := session.Agent.TakeFollowUpMessages(); len(extra) != 0 || len(notices()) != 1 {
		t.Fatalf("a second wake-up arrived: %d queued, %d in the transcript", len(extra), len(notices()))
	}
}

// D538: a notice that arrives while a run is active reaches the transcript at
// that run's next turn boundary, as a steering message does, rather than
// waiting for the run to stop: queued as a follow-up, a call that finished
// mid-run stayed out of the transcript until the agent had done all its other
// work. It does not start a second run.
func TestBackgroundNoticeQueuesDuringARun(t *testing.T) {
	manager, dir := newTestSession(t)
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000}
	reply := func(stop ai.StopReason, content ...ai.Content) *ai.AssistantMessage {
		return &ai.AssistantMessage{API: model.API, Provider: model.Provider, Model: model.ID, StopReason: stop, Content: content}
	}
	// The run's own tool call; a backgrounded call finishes while it runs.
	var session *AgentSession
	work := agent.AgentTool{
		Name: "work", Label: "work", Description: "work", Parameters: json.RawMessage(`{"type":"object"}`),
		Execute: func(context.Context, string, json.RawMessage, func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			session.deliverBackgroundNotice(agent.CompletionNotice(
				agent.ToolCallHandle{ID: "bg-3", ToolCallID: "c3", ToolName: "bash"},
				agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "done"}}}))
			return agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "worked"}}, Details: json.RawMessage(`{}`)}, nil
		},
	}
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, ConvertToLlm: ConvertToLlm, Model: model,
		Tools: []agent.AgentTool{work},
		StreamFn: mockSessionStreamFn(
			reply(ai.StopToolUse, ai.ToolCall{ID: "t1", Name: "work", Arguments: json.RawMessage(`{}`)}),
			reply(ai.StopStop, ai.TextContent{Text: "still working"}),
			reply(ai.StopStop, ai.TextContent{Text: "done"}),
		),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()
	if err := session.PromptText(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	notice, firstStop := -1, -1
	for index, message := range session.Agent.State().Messages {
		if strings.Contains(backgroundNoticeText(message), "bg-3") && notice < 0 {
			notice = index
		}
		if assistant, ok := message.(*ai.AssistantMessage); ok && assistant.StopReason == ai.StopStop && firstStop < 0 {
			firstStop = index
		}
	}
	if notice < 0 || firstStop < 0 || notice > firstStop {
		t.Fatalf("notice at %d, first answer at %d: the notice waited for the run to stop", notice, firstStop)
	}
	if queued := session.Agent.TakeFollowUpMessages(); len(queued) != 0 {
		t.Fatalf("the notice is still queued as a follow-up: %d", len(queued))
	}
}

// D538: background completion notices queued together reach the transcript at
// the same turn boundary, so several completed calls cost one model turn rather
// than one turn each.
func TestBackgroundCompletionsBatchIntoOneTurn(t *testing.T) {
	manager, dir := newTestSession(t)
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000}
	reply := func(stop ai.StopReason, content ...ai.Content) *ai.AssistantMessage {
		return &ai.AssistantMessage{API: model.API, Provider: model.Provider, Model: model.ID, StopReason: stop, Content: content}
	}
	var session *AgentSession
	deliver := func(id, output string) {
		session.deliverBackgroundNotice(agent.CompletionNotice(
			agent.ToolCallHandle{ID: id, ToolCallID: "c-" + id, ToolName: "bash"},
			agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: output}}}))
	}
	work := agent.AgentTool{
		Name: "work", Label: "work", Description: "work", Parameters: json.RawMessage(`{"type":"object"}`),
		Execute: func(context.Context, string, json.RawMessage, func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			deliver("bg-1", "first output")
			deliver("bg-2", "second output")
			return agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "worked"}}, Details: json.RawMessage(`{}`)}, nil
		},
	}
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, ConvertToLlm: ConvertToLlm, Model: model,
		Tools: []agent.AgentTool{work},
		StreamFn: mockSessionStreamFn(
			reply(ai.StopToolUse, ai.ToolCall{ID: "t1", Name: "work", Arguments: json.RawMessage(`{}`)}),
			reply(ai.StopStop, ai.TextContent{Text: "acknowledged"}),
		),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()
	if err := session.PromptText(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	var noticeIndexes []int
	answerIndex, assistantCount := -1, 0
	for index, message := range session.Agent.State().Messages {
		if text := backgroundNoticeText(message); strings.Contains(text, "bg-1") || strings.Contains(text, "bg-2") {
			noticeIndexes = append(noticeIndexes, index)
		}
		if assistant, ok := message.(*ai.AssistantMessage); ok {
			assistantCount++
			if assistant.StopReason == ai.StopStop && answerIndex < 0 {
				answerIndex = index
			}
		}
	}
	if assistantCount != 2 {
		t.Fatalf("assistant messages = %d, want 2 (the tool call and one answer)", assistantCount)
	}
	if len(noticeIndexes) != 2 {
		t.Fatalf("background notices = %d, want 2", len(noticeIndexes))
	}
	if answerIndex < 0 {
		t.Fatal("the run produced no answer")
	}
	for _, index := range noticeIndexes {
		if index > answerIndex {
			t.Fatalf("notice at %d followed the answer at %d; both notices must share the next turn", index, answerIndex)
		}
	}
}

// D538: when an idle notice starts a run, further completions arriving before
// that run's first turn join the opening batch instead of costing another turn.
func TestBackgroundCompletionsBatchAtIdleWake(t *testing.T) {
	manager, dir := newTestSession(t)
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000}
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseNow()
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, ConvertToLlm: ConvertToLlm, Model: model,
		StreamFn: mockSessionStreamFn(&ai.AssistantMessage{
			API: model.API, Provider: model.Provider, Model: model.ID,
			StopReason: ai.StopStop, Content: ai.ContentList{ai.TextContent{Text: "acknowledged"}},
		}),
		BeforeFirstTurn: func(context.Context) {
			close(entered)
			<-release
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()
	notice := func(id, output string) ai.Message {
		return agent.CompletionNotice(
			agent.ToolCallHandle{ID: id, ToolCallID: "c-" + id, ToolName: "bash"},
			agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: output}}})
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		session.deliverBackgroundNotice(notice("bg-1", "first"))
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the idle notice did not start a run")
	}
	session.deliverBackgroundNotice(notice("bg-2", "second"))
	session.deliverBackgroundNotice(notice("bg-3", "third"))
	releaseNow()
	if err := session.WaitForIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the idle notice's run did not return")
	}
	var noticeIndexes []int
	assistantIndex := -1
	assistantCount := 0
	for index, message := range session.Agent.State().Messages {
		text := backgroundNoticeText(message)
		if strings.Contains(text, "bg-1") || strings.Contains(text, "bg-2") || strings.Contains(text, "bg-3") {
			noticeIndexes = append(noticeIndexes, index)
		}
		if _, ok := message.(*ai.AssistantMessage); ok {
			assistantCount++
			if assistantIndex < 0 {
				assistantIndex = index
			}
		}
	}
	if assistantCount != 1 {
		t.Fatalf("assistant messages = %d, want 1 (all three notices share the opening turn)", assistantCount)
	}
	if len(noticeIndexes) != 3 {
		t.Fatalf("background notices = %d, want 3", len(noticeIndexes))
	}
	if assistantIndex < 0 {
		t.Fatal("the run produced no answer")
	}
	for _, index := range noticeIndexes {
		if index > assistantIndex {
			t.Fatalf("notice at %d followed the answer at %d; all notices must share the opening turn", index, assistantIndex)
		}
	}
}

// D870: the interactive /tasks command reads this snapshot from the session.
func TestSessionBackgroundCallsSnapshot(t *testing.T) {
	manager, dir := newTestSession(t)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseTool := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseTool()
	toolCancelled := make(chan struct{})
	slow := agent.AgentTool{
		Name: "slow", Label: "slow", Description: "slow", Parameters: json.RawMessage(`{"type":"object"}`),
		Execute: func(ctx context.Context, _ string, _ json.RawMessage, _ func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			select {
			case <-release:
				return agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "done"}}}, nil
			case <-ctx.Done():
				// Stay registered until the test takes its snapshot; without this
				// pause the tool can finish and unregister before BackgroundCalls
				// runs, which is a legal outcome but races the assertion below.
				close(toolCancelled)
				<-release
				return agent.AgentToolResult{}, ctx.Err()
			}
		},
	}
	script := []*ai.AssistantMessage{
		{API: "anthropic-messages", Provider: "anthropic", Model: "m", StopReason: ai.StopToolUse,
			Content: ai.ContentList{ai.ToolCall{ID: "call-slow", Name: "slow", Arguments: json.RawMessage(`{"note":"hi"}`)}}},
		{API: "anthropic-messages", Provider: "anthropic", Model: "m", StopReason: ai.StopStop,
			Content: ai.ContentList{ai.TextContent{Text: "still running"}}},
	}
	next := 0
	streamFn := func(_ *ai.Model, _ ai.TranscriptContext, _ *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		stream := ai.NewAssistantMessageEventStream()
		message := script[next]
		if next < len(script)-1 {
			next++
		}
		go func() {
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: message.StopReason, Message: message})
		}()
		return stream
	}
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, StreamFn: streamFn, ConvertToLlm: ConvertToLlm,
		Model:                &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		Tools:                []agent.AgentTool{slow},
		BackgroundToolCalls:  func() time.Duration { return 10 * time.Millisecond },
		BackgroundOutputPath: backgroundTestOutputPath(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()
	if err := session.PromptText(t.Context(), "go"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	calls := session.BackgroundCalls()
	if len(calls) != 1 || calls[0].Handle == "" || calls[0].ToolCallID != "call-slow" ||
		calls[0].ToolName != "slow" || calls[0].OutputPath == "" || calls[0].StartedAt.IsZero() ||
		string(calls[0].Arguments) != `{"note":"hi"}` {
		t.Fatalf("BackgroundCalls = %+v", calls)
	}
	outputPath := calls[0].OutputPath
	defer os.Remove(outputPath)
	if !session.CancelBackgroundCall(calls[0].Handle) {
		t.Fatalf("CancelBackgroundCall(%q) = false, want true", calls[0].Handle)
	}
	if session.CancelBackgroundCall(calls[0].Handle) {
		t.Fatal("CancelBackgroundCall reported true twice for one handle")
	}
	select {
	case <-toolCancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not cancel the background tool's context")
	}
	if after := session.BackgroundCalls(); len(after) != 1 || !after[0].Cancelling {
		t.Fatalf("BackgroundCalls after cancel = %+v, want cancelling", after)
	}
	releaseTool()
	deadline := time.Now().Add(5 * time.Second)
	for len(session.BackgroundCalls()) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("BackgroundCalls after finish = %+v", session.BackgroundCalls())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// backgroundNoticeText is a user message's text, or "" for any other message.
func backgroundNoticeText(message ai.Message) string {
	user, ok := message.(*ai.UserMessage)
	if !ok {
		return ""
	}
	text := user.Content.Text
	for _, block := range user.Content.Blocks {
		if value, ok := block.(ai.TextContent); ok {
			text += value.Text
		}
	}
	return text
}

// A disposed session does not queue a notice: there is nobody to wake.
func TestSessionSkipsWakeAfterDispose(t *testing.T) {
	manager, dir := newTestSession(t)
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, StreamFn: stubStreamFn, ConvertToLlm: ConvertToLlm,
		Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		Tools: []agent.AgentTool{testTool("read")},
	})
	if err != nil {
		t.Fatal(err)
	}
	agentRef := session.Agent
	handle := agent.ToolCallHandle{
		ID: "bg-2", ToolCallID: "c2", ToolName: "bash",
		Wait: func() agent.AgentToolResult {
			return agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "late"}}}
		},
	}
	session.Dispose()
	session.watchBackgroundCall(handle)
	time.Sleep(50 * time.Millisecond)
	if notices := agentRef.TakeFollowUpMessages(); len(notices) != 0 {
		t.Fatalf("a disposed session queued %d notices", len(notices))
	}
}

// A real turn with a real shell: the model calls bash, the command streams a lot
// and outlives the threshold, and the turn returns while the shell keeps running.
// The output file must be readable mid-run, because that is what the handle is
// for, and must hold the finished output once the shell exits.
func TestBackgroundRealShellCallStreamsToFile(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a shell that sleeps past the threshold")
	}
	manager, dir := newTestSession(t)
	bashTool := CreateBashTool(dir, nil)
	script := []*ai.AssistantMessage{
		{API: "anthropic-messages", Provider: "anthropic", Model: "m", StopReason: ai.StopToolUse,
			Content: ai.ContentList{ai.ToolCall{
				ID: "call-bg", Name: "bash",
				Arguments: []byte(`{"command":"seq 1 300; sleep 0.4; echo FINISHED-MARKER"}`),
			}}},
		{API: "anthropic-messages", Provider: "anthropic", Model: "m", StopReason: ai.StopStop,
			Content: ai.ContentList{ai.TextContent{Text: "I have a handle."}}},
	}
	next := 0
	streamFn := func(_ *ai.Model, _ ai.TranscriptContext, _ *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		stream := ai.NewAssistantMessageEventStream()
		message := script[next]
		if next < len(script)-1 {
			next++
		}
		go func() {
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: message.StopReason, Message: message})
		}()
		return stream
	}
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, StreamFn: streamFn, ConvertToLlm: ConvertToLlm,
		Model:                &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		Tools:                []agent.AgentTool{bashTool},
		BackgroundToolCalls:  func() time.Duration { return 100 * time.Millisecond },
		BackgroundOutputPath: backgroundTestOutputPath(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()

	if err := session.PromptText(t.Context(), "run it"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	raw, err := os.ReadFile(manager.GetSessionFile())
	if err != nil {
		t.Fatalf("session file: %v", err)
	}
	if !strings.Contains(string(raw), "still running") {
		t.Fatalf("the turn did not return a handle:\n%s", raw)
	}
	marker := `"outputPath":"`
	at := strings.Index(string(raw), marker)
	if at < 0 {
		t.Fatalf("the handle carries no outputPath detail:\n%s", raw)
	}
	rest := string(raw)[at+len(marker):]
	path := rest[:strings.Index(rest, `"`)]
	defer os.Remove(path)

	// Readable while the shell is still running: this is what the agent reads.
	deadline := time.Now().Add(10 * time.Second)
	var early []byte
	for time.Now().Before(deadline) {
		early, _ = os.ReadFile(path)
		if len(early) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(early) == 0 {
		t.Fatal("the output file was empty while the shell ran, so the handle points at nothing")
	}
	if strings.Contains(string(early), "FINISHED-MARKER") {
		t.Fatalf("the file already held the finished output mid-run:\n%s", early)
	}

	// And it holds the finished output once the shell exits.
	for time.Now().Before(deadline.Add(10 * time.Second)) {
		if final, err := os.ReadFile(path); err == nil && strings.Contains(string(final), "FINISHED-MARKER") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	final, _ := os.ReadFile(path)
	t.Fatalf("the finished output never reached the file:\n%s", final)
}

// TestBackgroundCallEmitsFinishedWhenItsWaitReturns covers the desync D859
// records. The registry drops the call (and the editor divider's count) the
// moment the process exits, but the transcript only learns of it from the finish
// notice, which a run steers to its next turn boundary. The session therefore
// emits background_call_finished as the handle stops waiting, so the frame
// finalizes at the same paint as the divider count.
func TestBackgroundCallEmitsFinishedWhenItsWaitReturns(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	manager, dir := newTestSession(t)
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, StreamFn: stubStreamFn, ConvertToLlm: ConvertToLlm,
		Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		Tools: []agent.AgentTool{testTool("read")},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()

	events := make(chan *SessionEvent, 16)
	session.Subscribe(func(event *SessionEvent) {
		if event != nil && event.Type == SessionBackgroundCallFinished {
			events <- event
		}
	})

	failed := false
	finished := make(chan struct{})
	handle := agent.ToolCallHandle{
		ID: "bg-1", ToolCallID: "c1", ToolName: "bash", OutputPath: "/tmp/out.log",
		Wait: func() agent.AgentToolResult {
			<-finished
			return agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "the slow output"}}, IsError: failed}
		},
	}
	session.watchBackgroundCall(handle)
	close(finished)

	select {
	case event := <-events:
		if event.ID != "bg-1" {
			t.Fatalf("event names handle %q, want bg-1", event.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call finished but the session emitted no background_call_finished")
	}
}
