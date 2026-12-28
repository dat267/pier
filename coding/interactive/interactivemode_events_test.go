package interactive

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// eventTestSession implements EventSession.
type eventTestSession struct {
	retryAttempt      int
	abortRetryCalls   int
	abortCompactCalls int
	thinking          ai.ThinkingLevel
}

func (s *eventTestSession) ThinkingLevel() ai.ThinkingLevel { return s.thinking }
func (s *eventTestSession) RetryAttempt() int               { return s.retryAttempt }
func (s *eventTestSession) AbortRetry()                     { s.abortRetryCalls++ }
func (s *eventTestSession) AbortCompaction()                { s.abortCompactCalls++ }
func (s *eventTestSession) IsStreaming() bool               { return false }

func newEventTestDispatcher(t *testing.T) (*EventDispatcher, *eventTestSession, *TranscriptRenderer, *InteractiveUIState) {
	t.Helper()
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	settings := coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{})
	chat := &tui.Container{}
	transcript := NewTranscriptRenderer(chat, nil, settings, nil, nil)
	screen := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	uiState := NewInteractiveUIState(screen)
	uiState.StatusContainer = &tui.Container{}
	session := &eventTestSession{}
	dispatcher := NewEventDispatcher(transcript, uiState, nil, settings, session, nil, nil)
	return dispatcher, session, transcript, uiState
}

func agentEvent(eventType string, message ai.Message) *agent.AgentEvent {
	return &agent.AgentEvent{Type: eventType, Message: message}
}

func eventTestArgs(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal event args %v: %v", value, err)
	}
	return encoded
}

// TestEventDispatcherLifecycle covers the agent/turn lifecycle events.
func TestEventDispatcherLifecycle(t *testing.T) {
	dispatcher, _, _, uiState := newEventTestDispatcher(t)

	initCalls := 0
	dispatcher.Init = func() { initCalls++ }
	progress := []bool{}
	dispatcher.TerminalProgress = func(active bool) { progress = append(progress, active) }

	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionAgentStart})
	if initCalls != 1 {
		t.Fatalf("init calls = %d", initCalls)
	}
	// A second event does not re-init.
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionAgentStart})
	if initCalls != 1 {
		t.Fatalf("init calls = %d", initCalls)
	}

	dispatcher.Settings.SetShowTerminalProgress(true)
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionTurnStart})
	if uiState.ActiveStatusIndicator == nil || uiState.ActiveStatusIndicator.IndicatorKind() != StatusWorking {
		t.Fatal("working indicator not shown")
	}
	uiState.WorkingVisible = false
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionTurnStart})
	if uiState.ActiveStatusIndicator != nil {
		t.Fatal("working indicator not cleared")
	}
	uiState.WorkingVisible = true

	settled := 0
	dispatcher.CheckShutdownRequested = func() { settled++ }
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionAgentSettled})
	if settled != 1 {
		t.Fatalf("settled = %d", settled)
	}

	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionAgentEnd})
	if got := progress; len(got) != 3 || got[0] != true || got[1] != true || got[2] != false {
		t.Fatalf("progress = %v", got)
	}
}

// TestEventDispatcherMessages covers the message lifecycle.
func TestEventDispatcherMessages(t *testing.T) {
	dispatcher, _, transcript, _ := newEventTestDispatcher(t)

	// User message start renders into the chat.
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type:  coding.SessionMessageStart,
		Agent: agentEvent("message_start", &ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}}),
	})
	if len(transcript.Chat.Children) != 1 {
		t.Fatalf("children = %d", len(transcript.Chat.Children))
	}

	// Assistant start creates the streaming component.
	assistant := &ai.AssistantMessage{Content: ai.ContentList{ai.TextContent{Text: "hi"}}, StopReason: ai.StopStop}
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type:  coding.SessionMessageStart,
		Agent: agentEvent("message_start", assistant),
	})
	if dispatcher.StreamingComponent() == nil {
		t.Fatal("streaming component missing")
	}
	if transcript.StreamingComponent != dispatcher.StreamingComponent() {
		t.Fatal("transcript streaming component not synced")
	}

	// A message update with a tool call adds a tool component.
	arguments := eventTestArgs(t, map[string]any{"command": "ls"})
	withTool := &ai.AssistantMessage{
		Content:    ai.ContentList{ai.TextContent{Text: "running"}, ai.ToolCall{ID: "t1", Name: "bash", Arguments: arguments}},
		StopReason: ai.StopStop,
	}
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type:  coding.SessionMessageUpdate,
		Agent: agentEvent("message_update", withTool),
	})
	if len(dispatcher.PendingTools()) != 1 {
		t.Fatalf("pending = %d", len(dispatcher.PendingTools()))
	}
	// A second update with different args reuses the component.
	moreArgs := eventTestArgs(t, map[string]any{"command": "ls -la"})
	updated := &ai.AssistantMessage{
		Content:    ai.ContentList{ai.ToolCall{ID: "t1", Name: "bash", Arguments: moreArgs}},
		StopReason: ai.StopStop,
	}
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type:  coding.SessionMessageUpdate,
		Agent: agentEvent("message_update", updated),
	})
	if len(dispatcher.PendingTools()) != 1 {
		t.Fatalf("pending after update = %d", len(dispatcher.PendingTools()))
	}

	// message_end clears the streaming state.
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type:  coding.SessionMessageEnd,
		Agent: agentEvent("message_end", updated),
	})
	if dispatcher.StreamingComponent() != nil {
		t.Fatal("streaming component not cleared")
	}
	// A successful stop keeps the tools pending until their result arrives
	// (upstream only marks the args complete).
	if len(dispatcher.PendingTools()) != 1 {
		t.Fatalf("pending after end = %d", len(dispatcher.PendingTools()))
	}
	lines := strings.Join(renderChat(t, transcript.Chat), "\n")
	if !strings.Contains(coding.StripAnsi(lines), "ls -la") {
		t.Fatalf("tool render = %q", lines)
	}

	// User message_end is ignored.
	before := len(transcript.Chat.Children)
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type:  coding.SessionMessageEnd,
		Agent: agentEvent("message_end", &ai.UserMessage{Content: ai.StringOrBlocks{Text: "x"}}),
	})
	if len(transcript.Chat.Children) != before {
		t.Fatal("user message_end changed the chat")
	}
}

// TestEventDispatcherAbortedMessage covers the aborted/error synthesis.
func TestEventDispatcherAbortedMessage(t *testing.T) {
	dispatcher, session, transcript, _ := newEventTestDispatcher(t)
	session.retryAttempt = 3

	assistant := &ai.AssistantMessage{Content: ai.ContentList{}, StopReason: ai.StopStop}
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionMessageStart, Agent: agentEvent("message_start", assistant),
	})
	arguments := eventTestArgs(t, map[string]any{"command": "ls"})
	withTool := &ai.AssistantMessage{
		Content:    ai.ContentList{ai.ToolCall{ID: "t1", Name: "bash", Arguments: arguments}},
		StopReason: ai.StopAborted,
	}
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionMessageUpdate, Agent: agentEvent("message_update", withTool),
	})
	if len(dispatcher.PendingTools()) != 1 {
		t.Fatalf("pending = %d", len(dispatcher.PendingTools()))
	}
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionMessageEnd, Agent: agentEvent("message_end", withTool),
	})
	if len(dispatcher.PendingTools()) != 0 {
		t.Fatal("pending tools not cleared on abort")
	}
	lines := strings.Join(renderChat(t, transcript.Chat), "\n")
	if !strings.Contains(lines, "Aborted after 3 retry attempts") {
		t.Fatalf("aborted render = %q", lines)
	}

}

// TestEventDispatcherToolExecution covers the tool execution events.
func TestEventDispatcherToolExecution(t *testing.T) {
	dispatcher, _, transcript, _ := newEventTestDispatcher(t)

	arguments := eventTestArgs(t, map[string]any{"command": "ls"})
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionToolExecutionStart,
		Agent: &agent.AgentEvent{
			Type: "tool_execution_start", ToolCallID: "t1", ToolName: "bash", Args: arguments,
		},
	})
	if len(dispatcher.PendingTools()) != 1 {
		t.Fatalf("pending = %d", len(dispatcher.PendingTools()))
	}

	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionToolExecutionUpdate,
		Agent: &agent.AgentEvent{
			Type: "tool_execution_update", ToolCallID: "t1",
			PartialResult: agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "partial"}}},
		},
	})
	lines := strings.Join(renderChat(t, transcript.Chat), "\n")
	if !strings.Contains(lines, "partial") {
		t.Fatalf("partial render = %q", lines)
	}

	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionToolExecutionEnd,
		Agent: &agent.AgentEvent{
			Type: "tool_execution_end", ToolCallID: "t1",
			Result:  agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "done"}}},
			IsError: false,
		},
	})
	if len(dispatcher.PendingTools()) != 0 {
		t.Fatal("pending tools not cleared")
	}
	lines = strings.Join(renderChat(t, transcript.Chat), "\n")
	if !strings.Contains(lines, "done") {
		t.Fatalf("result render = %q", lines)
	}
}

// TestEventDispatcherEntryAppended covers the entry_appended routing.
func TestEventDispatcherEntryAppended(t *testing.T) {
	dispatcher, _, transcript, _ := newEventTestDispatcher(t)
	setAllNotices(dispatcher.Settings, true)

	// A custom entry without a renderer is skipped.
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionEntryAppended, Entry: &coding.SessionEntry{Type: "custom", CustomType: "note"},
	})
	if len(transcript.Chat.Children) != 0 {
		t.Fatal("custom entry rendered without a renderer")
	}

	// A cache-warm usage entry renders a line.
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type:  coding.SessionEntryAppended,
		Entry: &coding.SessionEntry{Type: "usage", Kind: "cache_warm", Usage: &ai.Usage{Input: 1}},
	})
	if len(transcript.Chat.Children) != 2 { // spacer + text
		t.Fatalf("children = %d", len(transcript.Chat.Children))
	}

	// A custom_message entry with display renders a message.
	display := true
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionEntryAppended,
		Entry: &coding.SessionEntry{
			Type: "custom_message", CustomType: "note", Display: &display,
			Content: json.RawMessage(`"hello"`), Timestamp: "2026-01-01T00:00:00.000Z",
		},
	})
	if len(transcript.Chat.Children) != 3 {
		t.Fatalf("custom_message not rendered: children = %d", len(transcript.Chat.Children))
	}

	// A custom_message entry without display is skipped.
	hidden := false
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionEntryAppended,
		Entry: &coding.SessionEntry{
			Type: "custom_message", CustomType: "note", Display: &hidden,
			Content: json.RawMessage(`"secret"`), Timestamp: "2026-01-01T00:00:00.000Z",
		},
	})
	if len(transcript.Chat.Children) != 3 {
		t.Fatalf("hidden custom_message rendered: children = %d", len(transcript.Chat.Children))
	}
}

// TestEventDispatcherRetries covers the retry and summarization events.
func TestEventDispatcherRetries(t *testing.T) {
	dispatcher, session, _, uiState := newEventTestDispatcher(t)
	editor := NewCustomEditor(editorTestHost{}, tui.EditorTheme{}, NewAppKeybindingsManager(nil, ""), CustomEditorOptions{})
	dispatcher.Editor = editor
	baseEscape := func() {}
	editor.OnEscape = baseEscape

	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionAutoRetryStart, Attempt: 1, MaxAttempts: 3, DelayMS: 100})
	if uiState.ActiveStatusIndicator == nil || uiState.ActiveStatusIndicator.IndicatorKind() != StatusRetry {
		t.Fatal("retry indicator not shown")
	}
	editor.OnEscape()
	if session.abortRetryCalls != 1 {
		t.Fatalf("abort retry calls = %d", session.abortRetryCalls)
	}

	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionAutoRetryEnd, Attempt: 3, Success: false, ErrorMessage: "nope"})
	if uiState.ActiveStatusIndicator != nil {
		t.Fatal("retry indicator not cleared")
	}
	// The original escape handler is restored.
	restored := 0
	editor.OnEscape = func() { restored++ }
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionAutoRetryStart, Attempt: 1, MaxAttempts: 3})
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionAutoRetryEnd, Attempt: 1, Success: true})
	editor.OnEscape()
	if restored != 1 {
		t.Fatalf("restored handler calls = %d", restored)
	}

	// Summarization retry events drive the status indicators.
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionSummarizationRetryScheduled, Attempt: 1, MaxAttempts: 2, DelayMS: 50, ErrorMessage: "boom"})
	if uiState.ActiveStatusIndicator == nil || uiState.ActiveStatusIndicator.IndicatorKind() != StatusRetry {
		t.Fatal("summarization retry indicator not shown")
	}
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionSummarizationRetryAttemptStart, Source: "branchSummary"})
	if uiState.ActiveStatusIndicator == nil || uiState.ActiveStatusIndicator.IndicatorKind() != StatusBranchSummary {
		t.Fatalf("branch summary indicator = %v", uiState.ActiveStatusIndicator)
	}
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionSummarizationRetryAttemptStart, Source: "compaction", Reason: coding.CompactionThreshold})
	if uiState.ActiveStatusIndicator == nil || uiState.ActiveStatusIndicator.IndicatorKind() != StatusCompaction {
		t.Fatalf("compaction indicator = %v", uiState.ActiveStatusIndicator)
	}
	// summarization_retry_finished only clears a *retry* indicator; the
	// compaction/branch-summary indicator stays until its own end event
	// (upstream's kind filter behaves the same).
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionSummarizationRetryFinished})
	if uiState.ActiveStatusIndicator == nil || uiState.ActiveStatusIndicator.IndicatorKind() != StatusCompaction {
		t.Fatalf("indicator after finished = %v", uiState.ActiveStatusIndicator)
	}
}

// TestEventDispatcherWarningShowsWarning covers the session warning event
// added for the Radius PAYG overflow notice (pi v1.11.0 5262a58d0
// core/billing.ts handleBillingResponse).
func TestEventDispatcherWarningShowsWarning(t *testing.T) {
	dispatcher, _, _, _ := newEventTestDispatcher(t)
	var warnings []string
	dispatcher.ShowWarning = func(message string) { warnings = append(warnings, message) }

	const message = "Your Radius membership credits have been used up. This model is now using pay-as-you-go credits."
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionWarning, Warning: message})
	if len(warnings) != 1 || warnings[0] != message {
		t.Fatalf("warnings = %v, want [%q]", warnings, message)
	}
	// An empty warning is ignored.
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionWarning})
	if len(warnings) != 1 {
		t.Fatalf("empty warning was reported: %v", warnings)
	}
}

// TestEventDispatcherCompaction covers the compaction events.
func TestEventDispatcherCompaction(t *testing.T) {
	dispatcher, session, transcript, uiState := newEventTestDispatcher(t)
	editor := NewCustomEditor(editorTestHost{}, tui.EditorTheme{}, NewAppKeybindingsManager(nil, ""), CustomEditorOptions{})
	dispatcher.Editor = editor

	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionCompactionStart, Reason: coding.CompactionManual})
	if uiState.ActiveStatusIndicator == nil || uiState.ActiveStatusIndicator.IndicatorKind() != StatusCompaction {
		t.Fatal("compaction indicator not shown")
	}
	editor.OnEscape()
	if session.abortCompactCalls != 1 {
		t.Fatalf("abort compaction calls = %d", session.abortCompactCalls)
	}

	errors := []string{}
	dispatcher.ShowError = func(message string) { errors = append(errors, message) }
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionCompactionEnd, Reason: coding.CompactionManual, Aborted: true})
	if uiState.ActiveStatusIndicator != nil {
		t.Fatal("compaction indicator not cleared")
	}
	if len(errors) != 1 || errors[0] != "Compaction cancelled" {
		t.Fatalf("errors = %v", errors)
	}

	// Auto-compaction cancellation shows a status instead.
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionCompactionStart, Reason: coding.CompactionThreshold})
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionCompactionEnd, Reason: coding.CompactionThreshold, Aborted: true})
	lines := strings.Join(renderChat(t, transcript.Chat), "\n")
	if !strings.Contains(lines, "Auto-compaction cancelled") {
		t.Fatalf("status = %q", lines)
	}

	// An error message is rendered in the chat for auto-compaction.
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionCompactionStart, Reason: coding.CompactionOverflow})
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionCompactionEnd, Reason: coding.CompactionOverflow, ErrorMessage: "overflow failed"})
	lines = strings.Join(renderChat(t, transcript.Chat), "\n")
	if !strings.Contains(lines, "overflow failed") {
		t.Fatalf("error render = %q", lines)
	}

	// A successful compaction rebuilds the chat from the session context. The
	// context's first entry must be the latest compaction.
	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	manager.AppendMessage(ai.Message(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "old"}}))
	manager.AppendCompaction("earlier", "", 10, nil, false, nil)
	dispatcher.SessionInfo = manager
	dispatcher.Transcript.SessionInfo = manager
	flushed := []bool{}
	dispatcher.FlushCompactionQueue = func(willRetry bool) { flushed = append(flushed, willRetry) }
	borderUpdates := 0
	dispatcher.Transcript.UpdateEditorBorderColor = func() { borderUpdates++ }

	setAllNotices(dispatcher.Settings, true)
	// D406: the end event reports the run's measured duration.
	dispatcher.compactionStartedAt = time.Now().Add(-6*time.Minute - 18*time.Second)
	usage := ai.Usage{Input: 100, Cost: ai.UsageCost{Total: 0.5}}
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionCompactionEnd, Reason: coding.CompactionManual,
		Result: &coding.CompactionResult{Summary: "summarized", TokensBefore: 500, Usage: &usage},
	})
	if len(flushed) != 1 || flushed[0] {
		t.Fatalf("flushed = %v", flushed)
	}
	if borderUpdates != 1 {
		t.Fatalf("compaction rebuild must refresh the editor border, got %d updates", borderUpdates)
	}
	lines = strings.Join(renderChat(t, transcript.Chat), "\n")
	if !strings.Contains(lines, "[compaction]") || !strings.Contains(lines, "Compaction: ") {
		t.Fatalf("compaction render = %q", lines)
	}
	if !strings.Contains(lines, "Compaction: 6m 18s · ") && !strings.Contains(lines, "Compaction: 6m 19s · ") {
		t.Fatalf("compaction render carries no elapsed time: %q", lines)
	}
}

// Reference: pi v1.11.0 e700f9933
// packages/coding-agent/src/modes/interactive/components/compacted-history-notice.ts
// and interactive-mode.ts renderKeptEntriesBelowNotice: a live compaction
// redraws the chat under a notice that earlier messages are gone, and drops the
// notice when no kept entry is drawn.
func TestLiveCompactionMarksTopOfChat(t *testing.T) {
	dispatcher, _, transcript, _ := newEventTestDispatcher(t)
	chat := transcript.Chat

	keptMessage, err := ai.MarshalMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "kept message"}})
	if err != nil {
		t.Fatalf("marshal kept message: %v", err)
	}
	kept := coding.SessionEntry{
		Type: "message", ID: "kept", Timestamp: "2025-01-01T00:00:00Z",
		Message: keptMessage,
	}
	transcript.RenderKeptEntriesBelowNotice([]coding.SessionEntry{kept}, 987637)
	lines := chat.Render(200)
	visible := make([]string, len(lines))
	for index, line := range lines {
		visible[index] = coding.StripAnsi(line)
	}
	joined := strings.Join(visible, "\n")
	if !strings.Contains(joined, "[earlier messages compacted]") {
		t.Fatalf("missing compacted history label: %q", joined)
	}
	if !strings.Contains(joined, "Messages before this point (987,637 tokens) were compacted into the summary below. /tree shows the full history.") {
		t.Fatalf("missing compacted history notice: %q", joined)
	}
	if strings.Index(joined, "[earlier messages compacted]") > strings.Index(joined, "kept message") {
		t.Fatalf("notice rendered below the kept messages: %q", joined)
	}

	// Kept entries that render nothing leave no notice: the summary drawn next
	// already marks the top of the chat.
	chat.Clear()
	transcript.RenderKeptEntriesBelowNotice(nil, 987637)
	if len(chat.Children) != 0 {
		t.Fatalf("notice left above an empty kept window: %d children", len(chat.Children))
	}

	// A live compaction_end rebuild draws the notice above the kept entries and
	// the summary below them.
	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	manager.AppendMessage(ai.Message(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "old message"}}))
	keptID := manager.AppendMessage(ai.Message(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "kept message"}}))
	manager.AppendCompaction("summarized", keptID, 987637, nil, false, nil)
	dispatcher.SessionInfo = manager
	transcript.SessionInfo = manager
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionCompactionEnd, Reason: coding.CompactionManual,
		Result: &coding.CompactionResult{Summary: "summarized", TokensBefore: 987637},
	})
	lines = chat.Render(200)
	visible = make([]string, len(lines))
	for index, line := range lines {
		visible[index] = coding.StripAnsi(line)
	}
	joined = strings.Join(visible, "\n")
	noticeAt := strings.Index(joined, "[earlier messages compacted]")
	keptAt := strings.Index(joined, "kept message")
	summaryAt := strings.Index(joined, "[compaction]")
	if noticeAt < 0 || keptAt < 0 || summaryAt < 0 {
		t.Fatalf("live compaction render missing notice (%d), kept message (%d) or summary (%d): %q",
			noticeAt, keptAt, summaryAt, joined)
	}
	if !(noticeAt < keptAt && keptAt < summaryAt) {
		t.Fatalf("live compaction order is notice=%d kept=%d summary=%d: %q", noticeAt, keptAt, summaryAt, joined)
	}
}

// TestQueueUpdateRefreshesPendingBanner pins the steering-banner fix: when a
// queued steering/follow-up message is consumed by the turn, the session
// emits queue_update and the dispatcher must rebuild the pending-messages
// banner (upstream calls updatePendingMessagesDisplay). Without the hook the
// banner kept showing messages that were no longer queued.
func TestQueueUpdateRefreshesPendingBanner(t *testing.T) {
	dispatcher, _, _, _ := newEventTestDispatcher(t)

	refreshes := 0
	dispatcher.UpdatePendingMessagesDisplay = func() { refreshes++ }

	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionQueueUpdate})
	if refreshes != 1 {
		t.Fatalf("queue_update must refresh the pending banner, got %d refreshes", refreshes)
	}
}

// TestThinkingLevelReadsTheSessionState pins where the working indicator's
// border color comes from. Upstream reads session.thinkingLevel (defaulting to
// "off"); the port copied the whole session entry tree via SessionInfo
// GetEntries, discarded it, and always returned the empty level. SessionInfo is
// deliberately nil here: the answer must not depend on the entry tree.
func TestThinkingLevelReadsTheSessionState(t *testing.T) {
	dispatcher := &EventDispatcher{Session: &eventTestSession{thinking: "high"}}
	if got := dispatcher.thinkingLevel(); got != "high" {
		t.Fatalf("thinking level = %q; want high", got)
	}
	dispatcher.Session = &eventTestSession{}
	if got := dispatcher.thinkingLevel(); got != "off" {
		t.Fatalf("unset thinking level = %q; want off", got)
	}
	dispatcher.Session = nil
	if got := dispatcher.thinkingLevel(); got != "off" {
		t.Fatalf("missing session thinking level = %q; want off", got)
	}
}

// Upstream refreshes the terminal title on session_info_changed and the editor
// border color on thinking_level_changed.
func TestEventDispatcherTitleAndBorder(t *testing.T) {
	dispatcher := NewEventDispatcher(nil, nil, nil, nil, nil, nil, nil)
	titles, borders := 0, 0
	dispatcher.UpdateTerminalTitle = func() { titles++ }
	dispatcher.UpdateEditorBorderColor = func() { borders++ }
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionInfoChanged})
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionThinkingLevelChanged})
	if titles != 1 || borders != 1 {
		t.Fatalf("titles=%d borders=%d; want 1 and 1", titles, borders)
	}
}

// Tool results can carry images; the render payload keeps them (upstream
// getTextOutput reads text and image blocks).
func TestSortToolResultKeepsImages(t *testing.T) {
	result := sortToolResultFromAgent(agent.AgentToolResult{Content: []ai.Content{
		ai.TextContent{Text: "see"},
		ai.ImageContent{Data: "abc", MimeType: "image/png"},
	}})
	if len(result.Content) != 2 {
		t.Fatalf("content = %+v", result.Content)
	}
	if result.Content[1].Type != "image" || result.Content[1].MimeType != "image/png" || result.Content[1].Data != "abc" {
		t.Fatalf("image block = %+v", result.Content[1])
	}
}

// TestEventDispatcherUserMessageStartRefreshesPendingMessages covers the
// pending-message refresh on a user message_start (upstream addMessageToChat
// followed by updatePendingMessagesDisplay).
func TestEventDispatcherUserMessageStartRefreshesPendingMessages(t *testing.T) {
	dispatcher, _, _, _ := newEventTestDispatcher(t)
	calls := 0
	dispatcher.UpdatePendingMessagesDisplay = func() { calls++ }
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type:  coding.SessionMessageStart,
		Agent: agentEvent("message_start", &ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}}),
	})
	if calls != 1 {
		t.Fatalf("pending message updates = %d", calls)
	}
}

// The abort notice is a display string: the dispatcher must not write it onto
// the assistant message, which the agent and the session still own (the write
// raced with turn_end and could land in the persisted session file).
func TestAbortedMessageDisplayDoesNotMutateTheEventMessage(t *testing.T) {
	dispatcher, session, transcript, _ := newEventTestDispatcher(t)
	session.retryAttempt = 2

	started := &ai.AssistantMessage{Content: ai.ContentList{}, StopReason: ai.StopPending}
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionMessageStart, Agent: agentEvent("message_start", started),
	})

	aborted := &ai.AssistantMessage{
		Content:    ai.ContentList{ai.TextContent{Text: "stopped"}},
		StopReason: ai.StopAborted,
	}
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type: coding.SessionMessageEnd, Agent: agentEvent("message_end", aborted),
	})

	if aborted.ErrorMessage != nil {
		t.Fatalf("the dispatcher wrote %q onto the message it was given", *aborted.ErrorMessage)
	}
	lines := strings.Join(renderChat(t, transcript.Chat), "\n")
	if !strings.Contains(lines, "Aborted after 2 retry attempts") {
		t.Fatalf("aborted render = %q", lines)
	}
}

// D572: a run that dies mid tool call leaves a frame whose call never returned
// an outcome. The reason belongs to the run, not to the call's output, so the
// frame settles as failed with no output and the reason prints as an ordinary
// error line under it instead of reading like something the command printed.
func TestAFailedRunReportsItsErrorBesideTheToolFrame(t *testing.T) {
	ptrString := func(value string) *string { return &value }
	for _, testCase := range []struct {
		name    string
		reason  ai.StopReason
		message *string
		notice  string
	}{
		{"error", ai.StopError, ptrString("A service behind this endpoint returned an invalid response. Retry shortly."),
			"Error: A service behind this endpoint returned an invalid response. Retry shortly."},
		{"aborted", ai.StopAborted, nil, "Operation aborted"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			dispatcher, _, transcript, _ := newEventTestDispatcher(t)
			assistant := &ai.AssistantMessage{
				Content: ai.ContentList{
					ai.TextContent{Text: "checking"},
					ai.ToolCall{ID: "c1", Name: "bash", Arguments: json.RawMessage(`{"command":"ls"}`)},
				},
				StopReason:   testCase.reason,
				ErrorMessage: testCase.message,
			}
			dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionMessageStart, Agent: agentEvent("message_start", assistant)})
			// The stream died before the call ran, so nothing was pending.
			dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionMessageEnd, Agent: agentEvent("message_end", assistant)})

			if lines := strings.Join(renderChat(t, transcript.Chat), "\n"); !strings.Contains(lines, testCase.notice) {
				t.Fatalf("the run's failure is not an ordinary error line: %q", lines)
			}
			// The call the failed message carried still gets its frame, drawn
			// before the notice and settled as failed with no output.
			children := transcript.Chat.Children
			if len(children) != 4 {
				t.Fatalf("chat children = %d, want the message, tool frame, spacer and notice", len(children))
			}
			tool, ok := children[1].(*ToolExecutionComponent)
			if !ok || tool.result == nil || !tool.result.IsError {
				t.Fatalf("the failed call's frame = %#v", children[1])
			}
			if output := GetTextOutput(tool.result, false); output != "" {
				t.Fatalf("the run's error was put in the frame as output: %q", output)
			}
			if _, ok := children[3].(*ThemedText); !ok {
				t.Fatalf("the notice is not the transcript's last child: %T", children[3])
			}
		})
	}
}

// A displaced call's end event carries a handle, not an outcome: the dispatcher
// must keep the frame pending (so the call's later updates still land) and must
// not treat the handle as the result. A real end finalizes it.
func TestDispatcherKeepsABackgroundedFramePending(t *testing.T) {
	newRendererTestTheme(t)
	transcript := NewTranscriptRenderer(&tui.Container{}, nil, nil, nil, nil)
	dispatcher := NewEventDispatcher(transcript, nil, nil, nil, nil, nil, nil)
	component := NewToolExecutionComponent("bash", "c9", map[string]any{}, ToolExecutionOptions{},
		WithBuiltInRenderers("bash", nil), nil, "/tmp")
	component.MarkExecutionStarted()
	dispatcher.pendingTools["c9"] = component

	handle := json.RawMessage(`{"backgroundHandle":"bg-9","toolCallId":"c9","toolName":"bash","outputPath":"/tmp/x.log"}`)
	dispatcher.handleToolExecutionEnd(&coding.SessionEvent{Agent: &agent.AgentEvent{
		Type: agent.ToolExecutionEnd, ToolCallID: "c9", ToolName: "bash",
		Result: agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "moved"}}, Details: handle},
	}})
	if _, ok := dispatcher.pendingTools["c9"]; !ok {
		t.Fatal("a backgrounded call's frame was dropped, so its live output cannot land")
	}
	if !component.isPartial {
		t.Fatal("the handle was recorded as the frame's final result")
	}

	// The call's own stream keeps updating that frame.
	dispatcher.handleToolExecutionUpdate(&coding.SessionEvent{Agent: &agent.AgentEvent{
		Type: agent.ToolExecutionUpdate, ToolCallID: "c9", ToolName: "bash",
		PartialResult: agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "tick 1"}}},
	}})
	if !component.isPartial {
		t.Fatal("a live update finalized the frame")
	}

	// A real end finalizes and releases it.
	dispatcher.handleToolExecutionEnd(&coding.SessionEvent{Agent: &agent.AgentEvent{
		Type: agent.ToolExecutionEnd, ToolCallID: "c9", ToolName: "bash",
		Result: agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "done"}}},
	}})
	if _, ok := dispatcher.pendingTools["c9"]; ok {
		t.Fatal("a finished call's frame stayed pending")
	}
}

// A displaced call ends as a message, not as a tool_execution_end, so its finish
// notice is what stops its frame. The start notice names the same handle and
// must leave the frame ticking; a notice for another handle must not touch it.
func TestBackgroundNoticeClosesItsFrame(t *testing.T) {
	newRendererTestTheme(t)
	transcript := NewTranscriptRenderer(&tui.Container{}, nil, nil, nil, nil)
	dispatcher := NewEventDispatcher(transcript, nil, nil, nil, nil, nil, nil)
	component := NewToolExecutionComponent("bash", "c9", map[string]any{}, ToolExecutionOptions{},
		WithBuiltInRenderers("bash", nil), nil, "/tmp")
	component.MarkExecutionStarted()
	dispatcher.pendingTools["c9"] = component

	// The handle arrives as a status and the frame stays live.
	details := json.RawMessage(`{"backgroundHandle":"bg-9","toolCallId":"c9","toolName":"bash","outputPath":"/tmp/x.log"}`)
	dispatcher.handleToolExecutionEnd(&coding.SessionEvent{Agent: &agent.AgentEvent{
		Type: agent.ToolExecutionEnd, ToolCallID: "c9", ToolName: "bash",
		Result: agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "moved"}}, Details: details},
	}})
	if _, ok := dispatcher.pendingTools["c9"]; !ok {
		t.Fatal("the frame was released before the call finished")
	}

	noticeFor := func(text string) *coding.SessionEvent {
		return &coding.SessionEvent{Type: coding.SessionMessageStart, Agent: &agent.AgentEvent{
			Message: &ai.UserMessage{Content: ai.StringOrBlocks{Text: text}},
		}}
	}
	// Another call's notice must not touch this frame.
	if dispatcher.closeBackgroundFrameFromNotice(&ai.UserMessage{Content: ai.StringOrBlocks{
		Text: agent.StartedNotice(agent.ToolCallHandle{ID: "bg-other", ToolName: "bash"}).(*ai.UserMessage).Content.Text,
	}}) {
		t.Fatal("a notice for another handle closed this frame")
	}
	if _, ok := dispatcher.pendingTools["c9"]; !ok {
		t.Fatal("another call's notice released this frame")
	}

	// The start notice leaves it ticking.
	startText := agent.StartedNotice(agent.ToolCallHandle{ID: "bg-9", ToolName: "bash", OutputPath: "/tmp/x.log"}).(*ai.UserMessage).Content.Text
	if dispatcher.closeBackgroundFrameFromNotice(&ai.UserMessage{Content: ai.StringOrBlocks{Text: startText}}) {
		t.Fatal("the start notice stopped the frame")
	}
	if again, _ := component.AnimationFrame(time.Now()); !again {
		t.Fatal("the frame stopped ticking while the call was still running")
	}

	// The finish notice finalizes and releases it. A real handle records its start,
	// so the notice also states how long the call took ("… finished in 1m 30s");
	// the status is then no longer the title's suffix, which must not stop it
	// matching.
	finish := agent.CompletionNotice(agent.ToolCallHandle{ID: "bg-9", ToolName: "bash", OutputPath: "/tmp/x.log",
		StartedAt: time.Now().Add(-90 * time.Second)},
		agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "done"}}})
	event := noticeFor(finish.(*ai.UserMessage).Content.Text)
	event.Agent.Message = finish
	dispatcher.HandleEvent(event)
	if _, ok := dispatcher.pendingTools["c9"]; ok {
		t.Fatal("the finish notice did not release the frame")
	}
	if again, _ := component.AnimationFrame(time.Now()); again {
		t.Fatal("the frame kept ticking after the call finished")
	}
}

// A run's end used to drop the pending map without finalizing, leaving each
// component PARTIAL; a shell frame ticks while its result is partial or absent,
// so an abandoned frame ticked forever (D538 fix for the 7m18s frame). A run end
// must stop every frame it can no longer update, while a displaced call, which
// outlives its run, keeps ticking until its own notice closes it.
func TestAgentEndStopsOrphanedFramesButKeepsABackgroundedOne(t *testing.T) {
	newRendererTestTheme(t)
	transcript := NewTranscriptRenderer(&tui.Container{}, nil, nil, nil, nil)
	dispatcher := NewEventDispatcher(transcript, nil, nil, nil, nil, nil, nil)

	plain := NewToolExecutionComponent("bash", "c1", map[string]any{}, ToolExecutionOptions{},
		WithBuiltInRenderers("bash", nil), nil, "/tmp")
	plain.MarkExecutionStarted()
	dispatcher.pendingTools["c1"] = plain

	displaced := NewToolExecutionComponent("bash", "c2", map[string]any{}, ToolExecutionOptions{},
		WithBuiltInRenderers("bash", nil), nil, "/tmp")
	displaced.MarkExecutionStarted()
	dispatcher.pendingTools["c2"] = displaced
	dispatcher.handleToolExecutionEnd(&coding.SessionEvent{Agent: &agent.AgentEvent{
		Type: agent.ToolExecutionEnd, ToolCallID: "c2", ToolName: "bash",
		Result: agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "moved"}},
			Details: json.RawMessage(`{"backgroundHandle":"bg-2","toolCallId":"c2","toolName":"bash","outputPath":"/tmp/y.log"}`)},
	}})
	if again, _ := displaced.AnimationFrame(time.Now()); !again {
		t.Fatal("the displaced frame was not ticking before the run ended")
	}

	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionAgentEnd})

	if again, _ := plain.AnimationFrame(time.Now()); again {
		t.Fatal("an abandoned frame kept ticking after its run ended")
	}
	if again, _ := displaced.AnimationFrame(time.Now()); !again {
		t.Fatal("a displaced call's frame stopped with the run that started it, though the call is still running")
	}
	if _, ok := dispatcher.pendingTools["c2"]; !ok {
		t.Fatal("the displaced frame is no longer tracked, so live updates and its notice reach nothing")
	}
}

// D538/D859: a backgrounded call outlives the run that started it, and its
// frame must stay tracked across a new agent run (a user prompt while the call
// is still running) so the finish event or notice can finalize it. Upstream's
// agent_start clears pendingTools, which dropped the displaced frame and let it
// tick forever.
func TestAgentStartKeepsBackgroundedFramePending(t *testing.T) {
	newRendererTestTheme(t)
	transcript := NewTranscriptRenderer(&tui.Container{}, nil, nil, nil, nil)
	dispatcher := NewEventDispatcher(transcript, nil, nil, nil, nil, nil, nil)

	plain := NewToolExecutionComponent("bash", "c1", map[string]any{}, ToolExecutionOptions{},
		WithBuiltInRenderers("bash", nil), nil, "/tmp")
	plain.MarkExecutionStarted()
	dispatcher.pendingTools["c1"] = plain
	backgrounded := NewToolExecutionComponent("bash", "c2", map[string]any{}, ToolExecutionOptions{},
		WithBuiltInRenderers("bash", nil), nil, "/tmp")
	backgrounded.MarkExecutionStarted()
	dispatcher.pendingTools["c2"] = backgrounded
	dispatcher.handleToolExecutionEnd(&coding.SessionEvent{Agent: &agent.AgentEvent{
		Type: agent.ToolExecutionEnd, ToolCallID: "c2", ToolName: "bash",
		Result: agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "moved"}},
			Details: json.RawMessage(`{"backgroundHandle":"bg-2","toolCallId":"c2","toolName":"bash","outputPath":"/tmp/y.log"}`)},
	}})

	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionAgentStart})

	if _, ok := dispatcher.pendingTools["c1"]; ok {
		t.Fatal("a plain pending tool survived agent_start")
	}
	if _, ok := dispatcher.pendingTools["c2"]; !ok {
		t.Fatal("agent_start dropped the backgrounded frame")
	}
	// A failed assistant message finalizes its own tool frames, not a
	// backgrounded call from an earlier run.
	dispatcher.streamingComponent = NewAssistantMessageComponent(nil, false, nil, "", 0, nil)
	errorText := "failed"
	failed := &ai.AssistantMessage{
		StopReason: ai.StopError, ErrorMessage: &errorText,
		Content: ai.ContentList{ai.ToolCall{ID: "c3", Name: "bash", Arguments: json.RawMessage(`{}`)}},
	}
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionMessageEnd, Agent: &agent.AgentEvent{Message: failed}})
	if _, ok := dispatcher.pendingTools["c2"]; !ok {
		t.Fatal("a failed assistant message dropped the backgrounded frame")
	}
	if _, ok := dispatcher.pendingTools["c3"]; ok {
		t.Fatal("the failed message's own tool frame stayed pending")
	}
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionBackgroundCallFinished, ID: "bg-2"})
	if _, ok := dispatcher.pendingTools["c2"]; ok {
		t.Fatal("the background finish event could not finalize the frame")
	}
	if need, _ := backgrounded.AnimationFrame(time.Now()); need {
		t.Fatal("the backgrounded frame kept ticking after finishing")
	}
}

// TestBackgroundCallFinishedEventClosesTheFrame covers the desync D859 records:
// the editor divider counts running calls from the registry, which drops the
// count the moment the process exits, while the frame waited for the finish
// notice. During a run that notice is steered to the next turn boundary, so the
// divider said "0 background" while the frame still ticked. The session now
// emits background_call_finished when the call's Wait returns, and the frame
// finalizes then: one paint, "Took", no further animation.
func TestBackgroundCallFinishedEventClosesTheFrame(t *testing.T) {
	newRendererTestTheme(t)
	transcript := NewTranscriptRenderer(&tui.Container{}, nil, nil, nil, nil)
	dispatcher := NewEventDispatcher(transcript, nil, nil, nil, nil, nil, nil)
	component := NewToolExecutionComponent("bash", "c9", map[string]any{}, ToolExecutionOptions{},
		WithBuiltInRenderers("bash", nil), nil, "/tmp")
	component.MarkExecutionStarted()
	dispatcher.pendingTools["c9"] = component

	// The handle arrives as a status and the frame stays live.
	details := json.RawMessage(`{"backgroundHandle":"bg-9","toolCallId":"c9","toolName":"bash","outputPath":"/tmp/x.log"}`)
	dispatcher.handleToolExecutionEnd(&coding.SessionEvent{Agent: &agent.AgentEvent{
		Type: agent.ToolExecutionEnd, ToolCallID: "c9", ToolName: "bash",
		Result: agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "moved"}}, Details: details},
	}})
	if _, ok := dispatcher.pendingTools["c9"]; !ok {
		t.Fatal("the frame was released before the call finished")
	}

	// The call's process exits: the divider count drops now, so the frame must
	// stop now too, without waiting for the notice that reaches the transcript.
	dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionBackgroundCallFinished, ID: "bg-9"})
	if _, ok := dispatcher.pendingTools["c9"]; ok {
		t.Fatal("the finished event left the frame pending; the divider and frame disagree")
	}
	if component.isPartial {
		t.Fatal("the frame stayed partial after the call finished")
	}
	if need, _ := component.AnimationFrame(time.Now()); need {
		t.Fatal("the finalized frame still asked for animation frames")
	}
	rendered := strings.Join(component.Render(80), "\n")
	if !strings.Contains(rendered, "Took") {
		t.Fatalf("frame does not show a final duration:\n%s", rendered)
	}

	// The notice that arrives later must not revive or re-release the frame.
	notice := agent.CompletionNotice(agent.ToolCallHandle{ID: "bg-9", ToolCallID: "c9", ToolName: "bash"},
		agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "done"}}})
	if dispatcher.closeBackgroundFrameFromNotice(notice) {
		t.Fatal("the notice finalized a frame the finished event already closed")
	}
}

// Reference: pi v1.10.0 (23b38e60d) modes/interactive/interactive-mode.ts
// compaction_end renders an auto-compaction error with ThemedText, so a theme
// change recolors it. The port's standalone run-failure notice (D572) follows
// the same rule.
func TestEventErrorNoticesFollowThemeChanges(t *testing.T) {
	fgCode := func(color string) string {
		return strings.SplitN(ActiveTheme().Fg(color, "x"), "x", 2)[0]
	}

	t.Run("compaction error", func(t *testing.T) {
		dispatcher, _, transcript, _ := newEventTestDispatcher(t)
		dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionCompactionStart, Reason: coding.CompactionOverflow})
		dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionCompactionEnd, Reason: coding.CompactionOverflow, ErrorMessage: "overflow failed"})
		before := strings.Join(renderChat(t, transcript.Chat), "\n")
		if !strings.Contains(before, fgCode("error")+"overflow failed") {
			t.Fatalf("dark compaction error missing error color: %q", before)
		}
		InitTheme("light", false)
		transcript.Chat.Invalidate()
		after := strings.Join(renderChat(t, transcript.Chat), "\n")
		if !strings.Contains(after, fgCode("error")+"overflow failed") {
			t.Fatalf("light compaction error kept old color: %q", after)
		}
	})

	t.Run("run failure notice", func(t *testing.T) {
		dispatcher, session, transcript, _ := newEventTestDispatcher(t)
		session.retryAttempt = 0
		started := &ai.AssistantMessage{Content: ai.ContentList{}, StopReason: ai.StopPending}
		dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionMessageStart, Agent: agentEvent("message_start", started)})
		message := "boom"
		failed := &ai.AssistantMessage{
			Content: ai.ContentList{
				ai.TextContent{Text: "checking"},
				ai.ToolCall{ID: "c1", Name: "bash", Arguments: json.RawMessage(`{"command":"ls"}`)},
			},
			StopReason: ai.StopError, ErrorMessage: &message,
		}
		dispatcher.HandleEvent(&coding.SessionEvent{Type: coding.SessionMessageEnd, Agent: agentEvent("message_end", failed)})
		before := strings.Join(renderChat(t, transcript.Chat), "\n")
		if !strings.Contains(before, fgCode("error")+"Error: boom") {
			t.Fatalf("dark run notice missing error color: %q", before)
		}
		InitTheme("light", false)
		transcript.Chat.Invalidate()
		after := strings.Join(renderChat(t, transcript.Chat), "\n")
		if !strings.Contains(after, fgCode("error")+"Error: boom") {
			t.Fatalf("light run notice kept old color: %q", after)
		}
	})

	t.Run("replayed run failure notice", func(t *testing.T) {
		_, _, transcript, _ := newEventTestDispatcher(t)
		message := "boom"
		failed := &ai.AssistantMessage{
			Content: ai.ContentList{
				ai.ToolCall{ID: "c1", Name: "bash", Arguments: json.RawMessage(`{"command":"ls"}`)},
			},
			StopReason: ai.StopError, ErrorMessage: &message,
		}
		transcript.RenderSessionItems([]RenderSessionItem{{Message: failed}}, false, false)
		before := strings.Join(renderChat(t, transcript.Chat), "\n")
		if !strings.Contains(before, fgCode("error")+"Error: boom") {
			t.Fatalf("dark replayed run notice missing error color: %q", before)
		}
		InitTheme("light", false)
		transcript.Chat.Invalidate()
		after := strings.Join(renderChat(t, transcript.Chat), "\n")
		if !strings.Contains(after, fgCode("error")+"Error: boom") {
			t.Fatalf("light replayed run notice kept old color: %q", after)
		}
	})
}

// Reference: pi v1.10.0 23b38e60d modes/interactive/interactive-mode.ts
// syncToolComponents and getTextOutput inspect content blocks by type; Go
// callers can pass *ai.ToolCall, *ai.TextContent and *ai.ImageContent.
func TestEventDispatcherAcceptsPointerContentBlocks(t *testing.T) {
	dispatcher, _, _, _ := newEventTestDispatcher(t)
	start := &ai.AssistantMessage{Content: ai.ContentList{&ai.TextContent{Text: "running"}}, StopReason: ai.StopPending}
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type:  coding.SessionMessageStart,
		Agent: agentEvent("message_start", start),
	})
	updated := &ai.AssistantMessage{
		Content: ai.ContentList{
			&ai.ToolCall{ID: "t1", Name: "bash", Arguments: eventTestArgs(t, map[string]any{"command": "ls"})},
		},
		StopReason: ai.StopPending,
	}
	dispatcher.HandleEvent(&coding.SessionEvent{
		Type:  coding.SessionMessageUpdate,
		Agent: agentEvent("message_update", updated),
	})
	if len(dispatcher.PendingTools()) != 1 {
		t.Fatalf("pending tools = %d, want one pointer tool call component", len(dispatcher.PendingTools()))
	}

	result := sortToolResultFromAgent(agent.AgentToolResult{Content: []ai.Content{
		&ai.TextContent{Text: "see"},
		&ai.ImageContent{Data: "abc", MimeType: "image/png"},
	}})
	if len(result.Content) != 2 || result.Content[0].Text != "see" || result.Content[1].Type != "image" || result.Content[1].MimeType != "image/png" {
		t.Fatalf("pointer tool result content = %+v", result.Content)
	}
}
