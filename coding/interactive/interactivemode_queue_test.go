package interactive

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// queueTestSession implements QueueSession.
type queueTestSession struct {
	fakeQueue

	prompted      []string
	steered       []string
	followed      []string
	abortCalls    int
	thinking      ai.ThinkingLevel
	promptErr     error
	streaming     bool
	compacting    bool
	promptOptions []*coding.PromptOptions
	cycleResult   *coding.ModelCycleResult
	scoped        []coding.ScopedModel
}

func (s *queueTestSession) ScopedModels() []coding.ScopedModel { return s.scoped }

func (s *queueTestSession) IsStreaming() bool  { return s.streaming }
func (s *queueTestSession) IsCompacting() bool { return s.compacting }

// fakeQueue is the steering/follow-up queue the fake sessions share: reads
// copy it, and ClearQueue counts the clear and returns what it removed.
type fakeQueue struct {
	steering []string
	followUp []string
	cleared  int
}

func (s *fakeQueue) GetSteeringMessages() []string { return append([]string{}, s.steering...) }
func (s *fakeQueue) GetFollowUpMessages() []string { return append([]string{}, s.followUp...) }
func (s *fakeQueue) ClearQueue() ([]string, []string) {
	s.cleared++
	steering, followUp := s.steering, s.followUp
	s.steering, s.followUp = nil, nil
	return steering, followUp
}
func (s *queueTestSession) Prompt(_ context.Context, text string, options *coding.PromptOptions) error {
	s.prompted = append(s.prompted, text)
	s.promptOptions = append(s.promptOptions, options)
	// The real session reports acceptance once the prompt's run is active (or
	// it queued); a refused prompt is never accepted.
	if s.promptErr == nil && options != nil && options.OnAccepted != nil {
		options.OnAccepted("started")
	}
	return s.promptErr
}
func (s *queueTestSession) Steer(message ai.Message) {
	if user, ok := message.(*ai.UserMessage); ok {
		s.steered = append(s.steered, user.Content.Text)
	}
}
func (s *queueTestSession) FollowUp(message ai.Message) {
	if user, ok := message.(*ai.UserMessage); ok {
		s.followed = append(s.followed, user.Content.Text)
	}
}

// QueueWhileRunning mirrors the session's queue-if-active half of Prompt: it
// takes the message only while a run is active.
func (s *queueTestSession) QueueWhileRunning(text string, followUp bool) bool {
	if !s.streaming {
		return false
	}
	if followUp {
		s.followed = append(s.followed, text)
		return true
	}
	s.steered = append(s.steered, text)
	return true
}
func (s *queueTestSession) Abort(context.Context) { s.abortCalls++ }
func (s *queueTestSession) AbortAsync()           { s.abortCalls++ }
func (s *queueTestSession) CycleThinkingLevel(coding.ModelMutationOptions) (ai.ThinkingLevel, bool) {
	return s.thinking, s.thinking != ""
}
func (s *queueTestSession) CycleModel(context.Context, string, coding.ModelMutationOptions) (*coding.ModelCycleResult, error) {
	return s.cycleResult, nil
}
func (s *queueTestSession) SupportsThinking() bool          { return true }
func (s *queueTestSession) ThinkingLevel() ai.ThinkingLevel { return s.thinking }

func newQueueTestController(t *testing.T) (*QueueController, *queueTestSession, *tui.Container) {
	t.Helper()
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	settings := coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{})
	editor := NewCustomEditor(editorTestHost{}, tui.EditorTheme{}, NewAppKeybindingsManager(nil, ""), CustomEditorOptions{})
	chat := &tui.Container{}
	pending := &tui.Container{}
	session := &queueTestSession{thinking: "high"}
	controller := NewQueueController(nil, session, settings, editor, chat, pending)
	return controller, session, pending
}

// TestQueuePendingDisplay covers the pending-message rendering.
func TestQueuePendingDisplay(t *testing.T) {
	controller, session, pending := newQueueTestController(t)

	// Empty queues render nothing.
	controller.UpdatePendingMessagesDisplay()
	if len(pending.Children) != 0 {
		t.Fatalf("children = %d", len(pending.Children))
	}

	session.steering = []string{"steer one"}
	session.followUp = []string{"follow two"}
	controller.QueueCompactionMessage("queued during compaction", "steer")

	steering, followUp := controller.GetAllQueuedMessages()
	if len(steering) != 2 || steering[0] != "steer one" || steering[1] != "queued during compaction" {
		t.Fatalf("steering = %v", steering)
	}
	if len(followUp) != 1 || followUp[0] != "follow two" {
		t.Fatalf("followUp = %v", followUp)
	}

	controller.UpdatePendingMessagesDisplay()
	// spacer + 2 steering + 1 follow-up + hint
	if len(pending.Children) != 5 {
		t.Fatalf("children = %d", len(pending.Children))
	}
	lines := strings.Join(pending.Render(80), "\n")
	if !strings.Contains(lines, "Steering: steer one") || !strings.Contains(lines, "Follow-up: follow two") ||
		!strings.Contains(lines, "to edit all queued messages") {
		t.Fatalf("pending render = %q", lines)
	}
	// The queued compaction message cleared the editor and was recorded in
	// history.
	if controller.Editor.GetText() != "" {
		t.Fatalf("editor text = %q", controller.Editor.GetText())
	}
	controller.Editor.HandleInput("\x1b[A")
	if controller.Editor.GetText() != "queued during compaction" {
		t.Fatalf("history = %q", controller.Editor.GetText())
	}
}

// TestQueueRestore covers restoring the queued messages into the editor.
func TestQueueRestore(t *testing.T) {
	controller, session, _ := newQueueTestController(t)
	statuses := []string{}
	controller.ShowStatus = func(message string) { statuses = append(statuses, message) }

	// Nothing queued: abort still runs.
	restored := controller.RestoreQueuedMessagesToEditor(true, "", false)
	if restored != 0 || session.abortCalls != 1 {
		t.Fatalf("restored = %d, aborts = %d", restored, session.abortCalls)
	}

	session.steering = []string{"one"}
	session.followUp = []string{"two"}
	controller.Editor.SetText("current draft")
	restored = controller.RestoreQueuedMessagesToEditor(false, "", false)
	if restored != 2 {
		t.Fatalf("restored = %d", restored)
	}
	if got := controller.Editor.GetText(); got != "one\n\ntwo\n\ncurrent draft" {
		t.Fatalf("editor = %q", got)
	}
	steering, followUp := controller.GetAllQueuedMessages()
	if len(steering) != 0 || len(followUp) != 0 {
		t.Fatal("queues not cleared")
	}

	// An explicit current text overrides the editor content.
	session.steering = []string{"x"}
	controller.Editor.SetText("ignored")
	controller.RestoreQueuedMessagesToEditor(false, "explicit", true)
	if got := controller.Editor.GetText(); got != "x\n\nexplicit" {
		t.Fatalf("editor = %q", got)
	}

	// Dequeue status messages.
	controller.HandleDequeue()
	controller.QueueCompactionMessage("later", "followUp")
	controller.HandleDequeue()
	if got := controller.Editor.GetText(); got != "later" {
		t.Fatalf("editor after dequeueing the compaction queue = %q, want later", got)
	}
	wantStatuses := []string{
		"No queued messages to restore",
		"Queued message for after compaction",
		"Restored 1 queued message to editor",
	}
	if !slices.Equal(statuses, wantStatuses) {
		t.Fatalf("statuses = %v, want %v", statuses, wantStatuses)
	}
}

// TestQueueFlush covers the compaction-queue flush paths.
func TestQueueFlush(t *testing.T) {
	controller, session, _ := newQueueTestController(t)

	// Empty queue: no-op.
	controller.SendCompactionQueue(context.Background(), controller.TakeCompactionQueue(), false)
	if len(session.prompted) != 0 {
		t.Fatalf("prompted = %v", session.prompted)
	}

	// willRetry queues everything through steer/followUp.
	controller.QueueCompactionMessage("steer me", "steer")
	controller.QueueCompactionMessage("follow me", "followUp")
	controller.SendCompactionQueue(context.Background(), controller.TakeCompactionQueue(), true)
	if len(session.steered) != 1 || session.steered[0] != "steer me" {
		t.Fatalf("steered = %v", session.steered)
	}
	if len(session.followed) != 1 || session.followed[0] != "follow me" {
		t.Fatalf("followed = %v", session.followed)
	}

	// The first non-extension message is prompted; the rest are queued.
	controller.QueueCompactionMessage("prompt me", "steer")
	controller.QueueCompactionMessage("then follow", "followUp")
	controller.SendCompactionQueue(context.Background(), controller.TakeCompactionQueue(), false)
	if len(session.prompted) != 1 || session.prompted[0] != "prompt me" {
		t.Fatalf("prompted = %v", session.prompted)
	}
	if len(session.followed) != 2 || session.followed[1] != "then follow" {
		t.Fatalf("followed = %v", session.followed)
	}

	// A prompt error restores the queue.
	session.promptErr = errors.New("boom")
	errorsShown := []string{}
	controller.ShowError = func(message string) { errorsShown = append(errorsShown, message) }
	controller.QueueCompactionMessage("failing", "steer")
	controller.SendCompactionQueue(context.Background(), controller.TakeCompactionQueue(), false)
	if len(errorsShown) != 1 || !strings.Contains(errorsShown[0], "Failed to send queued message: boom") {
		t.Fatalf("errors = %v", errorsShown)
	}
	if queued := controller.CompactionQueuedMessages(); len(queued) != 1 || queued[0].Text != "failing" {
		t.Fatalf("queue = %v", queued)
	}
}

// TestQueueToggles covers the expansion/thinking/border actions.
func TestQueueToggles(t *testing.T) {
	controller, _, _ := newQueueTestController(t)
	statuses := []string{}
	controller.ShowStatus = func(message string) { statuses = append(statuses, message) }

	// Tool expansion flips the state and the expandable children.
	chat := controller.Chat
	expandable := NewExpandableText(func() string { return "collapsed" }, func() string { return "expanded" }, false, 0, 0)
	chat.AddChild(expandable)
	expanded := false
	controller.ToggleToolOutputExpansion(&expanded, func(value bool) {
		controller.SetToolsExpanded(value, &expanded, nil, nil)
	})
	if !expanded {
		t.Fatal("not expanded")
	}
	lines := expandable.Render(20)
	if len(lines) != 1 || strings.TrimSpace(lines[0]) != "expanded" {
		t.Fatalf("expandable = %v", lines)
	}
	if want := []string{"Tool output: expanded"}; !slices.Equal(statuses, want) {
		t.Fatalf("statuses = %v, want %v", statuses, want)
	}

	// Thinking-block visibility.
	assistant := NewAssistantMessageComponent(nil, false, nil, "", 0, nil)
	chat.AddChild(assistant)
	hideThinking := false
	controller.ToggleThinkingBlockVisibility(&hideThinking)
	if !hideThinking {
		t.Fatal("thinking not hidden")
	}
	if !assistant.hideThinkingBlock {
		t.Fatal("assistant not updated")
	}
	if want := []string{"Tool output: expanded", "Thinking blocks: hidden"}; !slices.Equal(statuses, want) {
		t.Fatalf("statuses = %v, want %v", statuses, want)
	}
	if !controller.Settings.GetHideThinkingBlock() {
		t.Fatal("setting not persisted")
	}

	// Bash mode border color.
	controller.SetBashMode(true)
	if !controller.IsBashMode() || controller.Editor.BorderColor == nil {
		t.Fatal("bash mode not applied")
	}
	controller.SetBashMode(false)

	// Thinking level cycling.
	controller.CycleThinkingLevel()
	if want := []string{"Tool output: expanded", "Thinking blocks: hidden", "Thinking level: high"}; !slices.Equal(statuses, want) {
		t.Fatalf("statuses = %v, want %v", statuses, want)
	}
}

// TestHandleFollowUpQueuesWhileStreaming covers alt+enter during a run: the
// editor text becomes a queued follow-up (streamingBehavior followUp), the
// editor is cleared, and the pending display is refreshed.
func TestHandleFollowUpQueuesWhileStreaming(t *testing.T) {
	controller, session, _ := newQueueTestController(t)
	session.streaming = true
	controller.Editor.SetText("  a queued follow-up  ")

	controller.HandleFollowUp(context.Background())

	if len(session.prompted) != 1 || session.prompted[0] != "a queued follow-up" {
		t.Fatalf("prompted = %v", session.prompted)
	}
	if len(session.promptOptions) != 1 || session.promptOptions[0] == nil ||
		session.promptOptions[0].StreamingBehavior != "followUp" {
		t.Fatalf("prompt options = %#v", session.promptOptions)
	}
	if controller.Editor.GetText() != "" {
		t.Fatalf("editor = %q; want cleared", controller.Editor.GetText())
	}
	if session.cleared != 0 {
		t.Fatal("queueing a follow-up must not clear the session queues")
	}
}

// TestHandleFollowUpSubmitsWhenIdle: with nothing running, alt+enter acts like
// Enter instead of queueing.
func TestHandleFollowUpSubmitsWhenIdle(t *testing.T) {
	controller, session, _ := newQueueTestController(t)
	submitted := ""
	controller.Editor.OnSubmit = func(text string) { submitted = text }
	controller.Editor.SetText("just submit me")

	controller.HandleFollowUp(context.Background())

	if submitted != "just submit me" {
		t.Fatalf("submitted = %q", submitted)
	}
	if len(session.prompted) != 0 {
		t.Fatalf("prompted = %v; want no queueing when idle", session.prompted)
	}
	if controller.Editor.GetText() != "" {
		t.Fatalf("editor = %q; want cleared", controller.Editor.GetText())
	}
}

// TestHandleFollowUpQueuesDuringCompaction: a compaction queues the follow-up
// for after it finishes (upstream queueCompactionMessage).
func TestHandleFollowUpQueuesDuringCompaction(t *testing.T) {
	controller, session, _ := newQueueTestController(t)
	session.compacting = true
	statuses := []string{}
	controller.ShowStatus = func(message string) { statuses = append(statuses, message) }
	controller.Editor.SetText("for after the compaction")

	controller.HandleFollowUp(context.Background())

	queued := controller.CompactionQueuedMessages()
	if len(queued) != 1 || queued[0].Text != "for after the compaction" || queued[0].Mode != "followUp" {
		t.Fatalf("queued = %#v", queued)
	}
	if len(session.prompted) != 0 {
		t.Fatalf("prompted = %v; want the compaction queue", session.prompted)
	}
	if len(statuses) != 1 || statuses[0] != "Queued message for after compaction" {
		t.Fatalf("statuses = %v", statuses)
	}
	if controller.Editor.GetText() != "" {
		t.Fatalf("editor = %q; want cleared", controller.Editor.GetText())
	}
}

// TestHandleFollowUpIgnoresEmptyText: whitespace-only input does nothing.
func TestHandleFollowUpIgnoresEmptyText(t *testing.T) {
	controller, session, _ := newQueueTestController(t)
	session.streaming = true
	controller.Editor.SetText("   \n  ")

	controller.HandleFollowUp(context.Background())

	if len(session.prompted) != 0 {
		t.Fatalf("prompted = %v", session.prompted)
	}
}

// TestHandleDequeueRestoresQueuedMessages covers alt+up: the queued messages go
// back into the editor with a status line (upstream handleDequeue).
func TestHandleDequeueRestoresQueuedMessages(t *testing.T) {
	controller, session, _ := newQueueTestController(t)
	statuses := []string{}
	controller.ShowStatus = func(message string) { statuses = append(statuses, message) }
	session.steering = []string{"steer me"}
	session.followUp = []string{"follow me"}

	controller.HandleDequeue()

	if text, want := controller.Editor.GetText(), "steer me\n\nfollow me"; text != want {
		t.Fatalf("editor = %q, want %q", text, want)
	}
	if len(statuses) != 1 || statuses[0] != "Restored 2 queued messages to editor" {
		t.Fatalf("statuses = %v", statuses)
	}
}

// TestHandleDequeueWithoutQueuedMessages reports that there is nothing to
// restore.
func TestHandleDequeueWithoutQueuedMessages(t *testing.T) {
	controller, _, _ := newQueueTestController(t)
	statuses := []string{}
	controller.ShowStatus = func(message string) { statuses = append(statuses, message) }

	controller.HandleDequeue()

	if len(statuses) != 1 || statuses[0] != "No queued messages to restore" {
		t.Fatalf("statuses = %v", statuses)
	}
}

// CycleModel reports the model's display name when it has one, and says
// "in scope" when the model came from the scoped list (upstream cycleModel).
func TestCycleModelStatusText(t *testing.T) {
	controller, session, _ := newQueueTestController(t)
	statuses := []string{}
	controller.ShowStatus = func(m string) { statuses = append(statuses, m) }

	session.cycleResult = &coding.ModelCycleResult{
		Model: &ai.Model{Provider: "p", ID: "id", Name: "Pretty"}, ThinkingLevel: "off",
	}
	if _, err := controller.CycleModel(context.Background(), "forward"); err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0] != "Switched to Pretty" {
		t.Fatalf("statuses = %v", statuses)
	}

	// A model without a name falls back to its id.
	statuses = nil
	session.cycleResult = &coding.ModelCycleResult{
		Model: &ai.Model{Provider: "p", ID: "plain-id"}, ThinkingLevel: "off",
	}
	if _, err := controller.CycleModel(context.Background(), "forward"); err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0] != "Switched to plain-id" {
		t.Fatalf("statuses = %v", statuses)
	}

	// No next model with a scope says "in scope".
	statuses = nil
	session.cycleResult = nil
	session.scoped = []coding.ScopedModel{{Model: &ai.Model{Provider: "p", ID: "one"}}}
	if _, err := controller.CycleModel(context.Background(), "forward"); err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0] != "Only one model in scope" {
		t.Fatalf("statuses = %v", statuses)
	}
}

// CycleModel runs the subscription-auth warning check for the new model
// (upstream cycleModel's maybeWarnAboutAnthropicSubscriptionAuth(result.model)).
func TestCycleModelWarnsAnthropic(t *testing.T) {
	controller, session, _ := newQueueTestController(t)
	warned := make(chan string, 1)
	controller.WarnAnthropic = func(ctx context.Context, model *ai.Model) { warned <- model.ID }
	session.cycleResult = &coding.ModelCycleResult{
		Model: &ai.Model{Provider: "anthropic", ID: "claude"}, ThinkingLevel: "off",
	}
	if _, err := controller.CycleModel(context.Background(), "forward"); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-warned:
		if id != "claude" {
			t.Fatalf("warned = %q", id)
		}
	case <-time.After(time.Second):
		t.Fatal("the model switch did not run the Anthropic warning")
	}
}

// TestHandleDequeueRestoresAnExpandedPaste covers the editor text /dequeue
// merges the queue into. The reference reads `editor.getExpandedText?.() ??
// editor.getText()`; the port read GetText, which leaves a large bracketed paste
// collapsed to its `[paste #1 +41 lines]` marker, so the pasted body was lost
// and an inert marker took its place.
func TestHandleDequeueRestoresAnExpandedPaste(t *testing.T) {
	controller, session, _ := newQueueTestController(t)
	var pasted strings.Builder
	for range 40 {
		pasted.WriteString("pasted line\n")
	}
	controller.Editor.HandleInput("\x1b[200~" + pasted.String() + "\x1b[201~")
	if text := controller.Editor.GetText(); !strings.Contains(text, "[paste #") {
		t.Fatalf("the editor did not collapse the paste: %q", text)
	}
	session.steering = []string{"steer me"}

	controller.HandleDequeue()

	restored := controller.Editor.GetExpandedText()
	if !strings.Contains(restored, "pasted line") {
		t.Fatalf("the pasted body was not restored: %q", restored)
	}
	if strings.Contains(restored, "[paste #") {
		t.Fatalf("an inert paste marker was restored instead of the body: %q", restored)
	}
}

// D537: a self-paced /loop run that arrives during a run waits as a follow-up,
// carrying the note the model reads. The pending list shows the prompt alone,
// and restoring the queue into the editor gives the user their prompt, not the
// note.
func TestQueuedLoopRunHidesTheNote(t *testing.T) {
	controller, session, pending := newQueueTestController(t)
	session.followUp = []string{coding.LoopSelfPacedPrompt("check the deploy")}
	controller.UpdatePendingMessagesDisplay()
	var shown []string
	for _, child := range pending.Children {
		shown = append(shown, child.Render(200)...)
	}
	text := stripAnsiEscapes(strings.Join(shown, "\n"))
	if !strings.Contains(text, "Follow-up: check the deploy") || strings.Contains(text, "pace") {
		t.Fatalf("pending list = %q", text)
	}
	controller.RestoreQueuedMessagesToEditor(false, "", false)
	if got := controller.Editor.GetText(); got != "check the deploy" {
		t.Fatalf("restored %q into the editor", got)
	}
}

// TestFlushCompactionQueueOnLoopQueuesIntoTheActiveRun covers the report that a
// steering message typed during auto-compaction reached the model only after the
// turn ended. compaction_end is handled on the UI loop, and the release used to
// hand every send to a work goroutine: the enqueue then landed after the agent
// loop had already polled steering for that boundary, so the message waited for
// the next run the way a follow-up does. The loop-side release queues into the
// run that is still active, and leaves nothing for the work goroutine (D860).
func TestFlushCompactionQueueOnLoopQueuesIntoTheActiveRun(t *testing.T) {
	controller, session, _ := newQueueTestController(t)
	session.streaming = true

	controller.queueForCompaction("steer this", "steer")
	controller.queueForCompaction("follow this", "followUp")

	if remaining := controller.FlushCompactionQueueOnLoop(false); len(remaining) != 0 {
		t.Fatalf("an active run left %d messages for a work goroutine", len(remaining))
	}
	if len(session.steered) != 1 || session.steered[0] != "steer this" {
		t.Fatalf("steered = %v, want the steering message", session.steered)
	}
	if len(session.followed) != 1 || session.followed[0] != "follow this" {
		t.Fatalf("followed = %v, want the follow-up", session.followed)
	}
	if len(session.prompted) != 0 {
		t.Fatalf("prompted = %v; an active run must not be prompted anew", session.prompted)
	}
	if len(controller.CompactionQueuedMessages()) != 0 {
		t.Fatal("the compaction queue still holds messages a run took")
	}
}

// TestFlushCompactionQueueOnLoopLeavesAnIdleSessionToTheCaller pins the other
// half: with no run active nothing can take the messages, so they come back for
// the caller to send through a prompt of its own rather than being dropped.
func TestFlushCompactionQueueOnLoopLeavesAnIdleSessionToTheCaller(t *testing.T) {
	controller, session, _ := newQueueTestController(t)
	session.streaming = false
	controller.queueForCompaction("later", "steer")

	remaining := controller.FlushCompactionQueueOnLoop(false)
	if len(remaining) != 1 || remaining[0].Text != "later" {
		t.Fatalf("remaining = %v, want the message back for the caller", remaining)
	}
	if len(session.steered) != 0 || len(session.prompted) != 0 {
		t.Fatalf("steered = %v prompted = %v; an idle session must not take the message on the loop",
			session.steered, session.prompted)
	}
}
