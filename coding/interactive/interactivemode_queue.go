package interactive

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of the queue/pending-message management and the small key actions of
// src/modes/interactive/interactive-mode.ts (getAllQueuedMessages,
// clearAllQueues, updatePendingMessagesDisplay, restoreQueuedMessagesToEditor,
// queueCompactionMessage, flushCompactionQueue, flushPendingBashComponents,
// the tool-output/thinking toggles and the editor border color).
//
// Divergences: the extension-command check is always false because extension
// mechanics are out of scope (D41).

// QueueSession is the session surface the queue controller needs.
type QueueSession interface {
	IsStreaming() bool
	IsCompacting() bool
	GetSteeringMessages() []string
	GetFollowUpMessages() []string
	ClearQueue() (steering []string, followUp []string)
	Prompt(ctx context.Context, text string, options *coding.PromptOptions) error
	Steer(message ai.Message)
	FollowUp(message ai.Message)
	// QueueWhileRunning queues text into an active run and reports whether one
	// took it, without starting a run (D860).
	QueueWhileRunning(text string, followUp bool) bool
	Abort(ctx context.Context)
	AbortAsync()
	CycleThinkingLevel(options coding.ModelMutationOptions) (ai.ThinkingLevel, bool)
	CycleModel(ctx context.Context, direction string, options coding.ModelMutationOptions) (*coding.ModelCycleResult, error)
	SupportsThinking() bool
	ThinkingLevel() ai.ThinkingLevel
	ScopedModels() []coding.ScopedModel
}

// QueueController manages the queued-message display and the editor actions.
type QueueController struct {
	UI            tui.TUI
	Session       QueueSession
	Settings      *coding.SettingsManager
	Editor        *CustomEditor
	Chat          *tui.Container
	PendingBash   []tui.Component
	PendingParent *tui.Container

	// ShowStatus reports a transient status line.
	ShowStatus func(message string)
	// ShowError reports an error.
	ShowError func(message string)
	// WarnAnthropic runs the subscription-auth warning check for a switched
	// model (upstream cycleModel).
	WarnAnthropic func(ctx context.Context, model *ai.Model)
	// ShowWarning reports a warning.
	ShowWarning func(message string)
	// RequestRender requests a render.
	RequestRender func()

	// deferredThinking holds the messages a visibility sweep has not rebuilt
	// yet, oldest-first; MaterializeThinkingChunk drains it.
	deferredThinking []*AssistantMessageComponent
	// pendingThinkingHide is the visibility those messages are waiting for.
	pendingThinkingHide bool

	// deferredTools holds the transcript cards a ctrl+o sweep has not rebuilt
	// yet, oldest-first; MaterializeToolChunk drains it.
	deferredTools []Expandable
	// pendingToolsExpanded is the expansion those cards are waiting for.
	pendingToolsExpanded bool

	// compactionQueuedMessages are the messages queued during compaction.
	compactionQueuedMessages []CompactionQueuedMessage

	isBashMode bool
}

// NewQueueController creates the controller.
func NewQueueController(ui tui.TUI, session QueueSession, settings *coding.SettingsManager, editor *CustomEditor, chat *tui.Container, pendingParent *tui.Container) *QueueController {
	return &QueueController{
		UI: ui, Session: session, Settings: settings, Editor: editor, Chat: chat, PendingParent: pendingParent,
	}
}

// ClearCompactionQueue drops the messages queued during a compaction without
// sending them (upstream resetting compactionQueuedMessages when a session is
// replaced: they belong to the session that is going away).
func (c *QueueController) ClearCompactionQueue() {
	c.compactionQueuedMessages = nil
}

// SetBashMode updates the bash-mode flag (drives the editor border color).
func (c *QueueController) SetBashMode(isBashMode bool) {
	if c.isBashMode == isBashMode {
		return
	}
	c.isBashMode = isBashMode
	c.UpdateEditorBorderColor()
}

// IsBashMode reports the bash-mode flag.
func (c *QueueController) IsBashMode() bool { return c.isBashMode }

// CompactionQueuedMessages returns the compaction queue (test helper).
func (c *QueueController) CompactionQueuedMessages() []CompactionQueuedMessage {
	return append([]CompactionQueuedMessage{}, c.compactionQueuedMessages...)
}

func (c *QueueController) requestRender() {
	if c.RequestRender != nil {
		c.RequestRender()
	} else if c.UI != nil {
		c.UI.RequestRender(false)
	}
}

func (c *QueueController) showStatus(message string) {
	if c.ShowStatus != nil {
		c.ShowStatus(message)
	}
}

func (c *QueueController) showError(message string) {
	if c.ShowError != nil {
		c.ShowError(message)
	}
}

// GetAllQueuedMessages returns the session queues plus the compaction queue.
func (c *QueueController) GetAllQueuedMessages() (steering []string, followUp []string) {
	steering = append(steering, c.Session.GetSteeringMessages()...)
	followUp = append(followUp, c.Session.GetFollowUpMessages()...)
	for _, message := range c.compactionQueuedMessages {
		if message.Mode == "steer" {
			steering = append(steering, message.Text)
		} else {
			followUp = append(followUp, message.Text)
		}
	}
	return steering, followUp
}

// ClearAllQueues clears both the session queues and the compaction queue.
func (c *QueueController) ClearAllQueues() (steering []string, followUp []string) {
	sessionSteering, sessionFollowUp := c.Session.ClearQueue()
	steering = append(steering, sessionSteering...)
	followUp = append(followUp, sessionFollowUp...)
	for _, message := range c.compactionQueuedMessages {
		if message.Mode == "steer" {
			steering = append(steering, message.Text)
		} else {
			followUp = append(followUp, message.Text)
		}
	}
	c.compactionQueuedMessages = nil
	return steering, followUp
}

// HandleFollowUp is the app.message.followUp action (alt+enter): queue the
// editor's text as a follow-up message while the agent streams, act like Enter
// when it is idle, and queue the message for after the compaction while one
// runs (port of handleFollowUp).
func (c *QueueController) HandleFollowUp(ctx context.Context) {
	text := ai.JSTrim(c.Editor.GetExpandedText())
	if text == "" {
		return
	}

	if c.Session.IsCompacting() {
		// Extension commands execute immediately upstream; extension mechanics
		// are out of scope (D41), so IsExtensionCommand is always false.
		if c.IsExtensionCommand(text) {
			c.Editor.AddToHistory(text)
			c.Editor.SetText("")
			_ = c.Session.Prompt(ctx, text, nil)
		} else {
			c.QueueCompactionMessage(text, "followUp")
		}
		return
	}

	if c.Session.IsStreaming() {
		c.Editor.AddToHistory(text)
		c.Editor.SetText("")
		if err := c.Session.Prompt(ctx, text, &coding.PromptOptions{StreamingBehavior: "followUp"}); err != nil {
			// Upstream awaits the prompt without a handler, which surfaces as an
			// unhandled rejection; the port reports it.
			c.showError(err.Error())
		}
		c.UpdatePendingMessagesDisplay()
		c.requestRender()
		return
	}

	// Nothing is running: alt+enter behaves like Enter.
	if c.Editor.OnSubmit != nil {
		c.Editor.SetText("")
		c.Editor.OnSubmit(text)
	}
}

// UpdatePendingMessagesDisplay re-renders the pending-message container.
func (c *QueueController) UpdatePendingMessagesDisplay() {
	if c.PendingParent == nil {
		return
	}
	theme := ActiveTheme()
	c.PendingParent.Clear()
	steering, followUp := c.GetAllQueuedMessages()
	if len(steering) == 0 && len(followUp) == 0 {
		return
	}
	c.PendingParent.AddChild(tui.NewSpacer(1))
	for _, message := range steering {
		c.PendingParent.AddChild(tui.NewTruncatedText(theme.Fg("dim", "Steering: "+message), 1, 0))
	}
	for _, message := range followUp {
		// A queued self-paced /loop run shows the user's prompt (D537).
		c.PendingParent.AddChild(tui.NewTruncatedText(theme.Fg("dim", "Follow-up: "+coding.LoopPromptWithoutNote(message)), 1, 0))
	}
	dequeueHint := KeyDisplayText("app.message.dequeue")
	c.PendingParent.AddChild(tui.NewTruncatedText(
		theme.Fg("dim", "↳ "+dequeueHint+" to edit all queued messages"), 1, 0))
}

// RestoreQueuedMessagesToEditor moves the queued messages into the editor.
func (c *QueueController) RestoreQueuedMessagesToEditor(abort bool, currentText string, hasCurrentText bool) int {
	steering, followUp := c.ClearAllQueues()
	allQueued := append([]string{}, steering...)
	// The editor gets the prompt the user wrote, not a /loop run's note for
	// the model (D537).
	for _, message := range followUp {
		allQueued = append(allQueued, coding.LoopPromptWithoutNote(message))
	}
	if len(allQueued) == 0 {
		c.UpdatePendingMessagesDisplay()
		if abort {
			c.Session.AbortAsync()
		}
		return 0
	}
	queuedText := strings.Join(allQueued, "\n\n")
	// The reference reads `editor.getExpandedText?.() ?? editor.getText()`, so a
	// collapsed paste travels as the pasted body rather than as its
	// `[paste #1 +41 lines]` marker.
	editorText := c.Editor.GetExpandedText()
	if hasCurrentText {
		editorText = currentText
	}
	parts := []string{}
	if ai.JSTrim(queuedText) != "" {
		parts = append(parts, queuedText)
	}
	if ai.JSTrim(editorText) != "" {
		parts = append(parts, editorText)
	}
	c.Editor.SetText(strings.Join(parts, "\n\n"))
	c.UpdatePendingMessagesDisplay()
	if abort {
		// The queue is restored above, so nothing here waits for the turn to
		// unwind: this runs on the UI loop (D168).
		c.Session.AbortAsync()
	}
	return len(allQueued)
}

// QueueCompactionMessage queues a message for after compaction.
func (c *QueueController) QueueCompactionMessage(text string, mode string) {
	if c.Editor != nil {
		c.Editor.AddToHistory(text)
		c.Editor.SetText("")
	}
	c.queueForCompaction(text, mode)
}

// queueForCompaction queues text for after compaction without touching the
// editor, for a prompt the user did not type (a /loop fire, D537).
func (c *QueueController) queueForCompaction(text string, mode string) {
	c.compactionQueuedMessages = append(c.compactionQueuedMessages, CompactionQueuedMessage{Text: text, Mode: mode})
	c.UpdatePendingMessagesDisplay()
	c.showStatus("Queued message for after compaction")
}

// IsExtensionCommand reports whether the text is an extension command
// (always false: extension mechanics are out of scope, D41).
func (c *QueueController) IsExtensionCommand(text string) bool { return false }

// FlushCompactionQueueOnLoop releases the compaction queue on the UI loop, which
// owns it, and reports the messages that still need a run of their own. A run
// that is still active takes them here, so the enqueue happens before the agent
// loop polls steering for the next boundary; handing every send to a work
// goroutine landed after that poll, and the message then waited for the next run
// the way a follow-up does (D860). The caller sends a non-empty result off the
// loop, since a prompt with no run active blocks for the run it starts.
func (c *QueueController) FlushCompactionQueueOnLoop(willRetry bool) []CompactionQueuedMessage {
	queued := c.TakeCompactionQueue()
	if len(queued) == 0 {
		return nil
	}
	if c.QueueIntoRun(queued) {
		return nil
	}
	return c.TakeCompactionQueue()
}

// TakeCompactionQueue empties the compaction queue and refreshes the pending
// display. It runs on the UI loop, which owns the queue and the display.
func (c *QueueController) TakeCompactionQueue() []CompactionQueuedMessage {
	if len(c.compactionQueuedMessages) == 0 {
		return nil
	}
	queuedMessages := append([]CompactionQueuedMessage{}, c.compactionQueuedMessages...)
	c.compactionQueuedMessages = nil
	c.UpdatePendingMessagesDisplay()
	return queuedMessages
}

// onLoop runs a UI update on the loop: posted when the controller has a UI
// (the send runs on a work goroutine, D168), inline otherwise.
func (c *QueueController) onLoop(update func()) {
	if c.UI != nil {
		c.UI.Post(update)
		return
	}
	update()
}

// QueueIntoRun queues taken compaction messages into a run that is still
// active, on the caller's goroutine (the UI loop), and reports whether it did.
// The event handler takes the queue on the loop inside compaction_end, so this
// enqueue lands before the agent loop polls steering for the next boundary; the
// work-goroutine path landed after that poll, and the message then waited for
// the next run, the way a follow-up does (D860). A message no run took is put
// back for the caller to send with a prompt of its own, and a run that ended
// mid-loop leaves only the untaken tail behind.
func (c *QueueController) QueueIntoRun(queued []CompactionQueuedMessage) bool {
	taken := 0
	for _, message := range queued {
		if !c.Session.QueueWhileRunning(message.Text, message.Mode == "followUp") {
			break
		}
		taken++
	}
	if taken < len(queued) {
		c.compactionQueuedMessages = append(append([]CompactionQueuedMessage{}, queued[taken:]...), c.compactionQueuedMessages...)
	}
	c.UpdatePendingMessagesDisplay()
	return taken == len(queued)
}

// SendCompactionQueue sends messages TakeCompactionQueue took (port of the
// sending half of flushCompactionQueue). Prompting blocks for the run, so the
// host calls it off the loop; its queue and display updates go back to the
// loop through onLoop.
func (c *QueueController) SendCompactionQueue(ctx context.Context, queuedMessages []CompactionQueuedMessage, willRetry bool) {
	if len(queuedMessages) == 0 {
		return
	}
	restoreQueue := func(err error) {
		c.Session.ClearQueue()
		c.onLoop(func() {
			c.compactionQueuedMessages = queuedMessages
			c.UpdatePendingMessagesDisplay()
			suffix := ""
			if len(queuedMessages) > 1 {
				suffix = "s"
			}
			c.showError("Failed to send queued message" + suffix + ": " + err.Error())
		})
	}

	if willRetry {
		for _, message := range queuedMessages {
			if c.IsExtensionCommand(message.Text) {
				_ = c.Session.Prompt(ctx, message.Text, nil)
			} else if message.Mode == "followUp" {
				c.Session.FollowUp(userMessage(message.Text))
			} else {
				c.Session.Steer(userMessage(message.Text))
			}
		}
		c.onLoop(c.UpdatePendingMessagesDisplay)
		return
	}

	firstPromptIndex := slices.IndexFunc(queuedMessages, func(message CompactionQueuedMessage) bool {
		return !c.IsExtensionCommand(message.Text)
	})
	if firstPromptIndex == -1 {
		for _, message := range queuedMessages {
			_ = c.Session.Prompt(ctx, message.Text, nil)
		}
		return
	}

	preCommands := queuedMessages[:firstPromptIndex]
	firstPrompt := queuedMessages[firstPromptIndex]
	rest := queuedMessages[firstPromptIndex+1:]

	for _, message := range preCommands {
		_ = c.Session.Prompt(ctx, message.Text, nil)
	}

	// Upstream starts the first prompt without awaiting it and queues the rest
	// into that run. The port's Prompt returns only when its run ends, so the
	// rest are queued once the prompt is accepted (its run active, or the
	// prompt queued behind one); queued after the run, nothing would take them.
	err := c.Session.Prompt(ctx, firstPrompt.Text, &coding.PromptOptions{
		StreamingBehavior: firstPrompt.Mode,
		OnAccepted:        func(string) { c.queueCompactionRest(ctx, rest) },
	})
	if err != nil {
		// Upstream's rejection handler clears the session queue and restores every
		// queued message, so each lives in the restored queue once (D323): a
		// refused prompt queued none of the rest, and a run that failed after
		// taking the prompt has its queued rest cleared here.
		restoreQueue(err)
		return
	}
	c.onLoop(c.UpdatePendingMessagesDisplay)
}

// queueCompactionRest queues the messages after the first post-compaction
// prompt into its run.
func (c *QueueController) queueCompactionRest(ctx context.Context, rest []CompactionQueuedMessage) {
	for _, message := range rest {
		if c.IsExtensionCommand(message.Text) {
			_ = c.Session.Prompt(ctx, message.Text, nil)
		} else if message.Mode == "followUp" {
			c.Session.FollowUp(userMessage(message.Text))
		} else {
			c.Session.Steer(userMessage(message.Text))
		}
	}
}

// FlushPendingBashComponents moves pending bash components into the chat.
func (c *QueueController) FlushPendingBashComponents() {
	for _, component := range c.PendingBash {
		if c.PendingParent != nil {
			c.PendingParent.RemoveChild(component)
		}
		if c.Chat != nil {
			c.Chat.AddChild(component)
		}
	}
	c.PendingBash = nil
}

// HandleDequeue restores the queued messages and reports the outcome.
func (c *QueueController) HandleDequeue() {
	restored := c.RestoreQueuedMessagesToEditor(false, "", false)
	if restored == 0 {
		c.showStatus("No queued messages to restore")
		return
	}
	suffix := ""
	if restored > 1 {
		suffix = "s"
	}
	c.showStatus("Restored " + strconv.Itoa(restored) + " queued message" + suffix + " to editor")
}

// UpdateEditorBorderColor applies the bash/thinking border color.
func (c *QueueController) UpdateEditorBorderColor() {
	if c.Editor == nil {
		return
	}
	theme := ActiveTheme()
	if c.isBashMode {
		c.Editor.BorderColor = theme.GetBashModeBorderColor()
	} else {
		level := "off"
		if c.Session != nil {
			if current := c.Session.ThinkingLevel(); current != "" {
				level = current
			}
		}
		c.Editor.BorderColor = theme.GetThinkingBorderColor(level)
	}
	c.requestRender()
}

// CycleThinkingLevel advances the thinking level.
func (c *QueueController) CycleThinkingLevel() {
	level, ok := c.Session.CycleThinkingLevel(coding.ModelMutationOptions{})
	if !ok {
		c.showStatus("Current model does not support thinking")
		return
	}
	c.UpdateEditorBorderColor()
	c.showStatus("Thinking level: " + level)
}

// CycleModel switches to the next/previous model in scope.
func (c *QueueController) CycleModel(ctx context.Context, direction string) (*coding.ModelCycleResult, error) {
	result, err := c.Session.CycleModel(ctx, direction, coding.ModelMutationOptions{})
	if err != nil {
		c.showError(err.Error())
		return nil, err
	}
	if result == nil {
		message := "Only one model available"
		if len(c.Session.ScopedModels()) > 0 {
			message = "Only one model in scope"
		}
		c.showStatus(message)
		return nil, nil
	}
	c.UpdateEditorBorderColor()
	thinking := ""
	if result.Model != nil && result.Model.Reasoning && result.ThinkingLevel != "off" {
		thinking = " (thinking: " + result.ThinkingLevel + ")"
	}
	name := ""
	if result.Model != nil {
		name = result.Model.Name
		if name == "" {
			name = result.Model.ID
		}
	}
	c.showStatus("Switched to " + name + thinking)
	if c.WarnAnthropic != nil && result.Model != nil {
		go c.WarnAnthropic(ctx, result.Model)
	}
	return result, nil
}

// ToggleToolOutputExpansion flips the tool-output expansion state.
func (c *QueueController) ToggleToolOutputExpansion(expanded *bool, setExpanded func(bool)) {
	setExpanded(!*expanded)
}

// SetToolsExpanded updates the expansion state of the header and chat children.
//
// Rebuilding every card is the expensive half of ctrl+o: `SetExpanded` drops the
// card's render cache, so the next paint re-renders the whole transcript (137ms
// for 600 cards on a 200-line tool each — the same shape as ctrl+t before its
// sweep). Only the trailing window is rebuilt synchronously; the rest drains
// through MaterializeToolChunk on the loop beat.
func (c *QueueController) SetToolsExpanded(expanded bool, current *bool, header tui.Component, loadedResources *tui.Container) {
	if expanded == *current {
		return
	}
	*current = expanded
	if expandable, ok := IsExpandable(header); ok {
		expandable.SetExpanded(expanded)
	}
	if loadedResources != nil {
		for _, child := range loadedResources.Children {
			if expandable, ok := IsExpandable(child); ok {
				expandable.SetExpanded(expanded)
			}
		}
	}

	c.deferredTools = c.deferredTools[:0]
	c.pendingToolsExpanded = expanded
	if c.Chat != nil {
		remaining := toolSweepWindowComponents
		for _, child := range slices.Backward(c.Chat.Children) {
			expandable, ok := IsExpandable(child)
			if !ok {
				continue
			}
			if remaining > 0 {
				remaining--
				expandable.SetExpanded(expanded)
				continue
			}
			// Oldest-first once drained from the end, like the thinking sweep.
			c.deferredTools = append(c.deferredTools, expandable)
		}
	}
	state := "collapsed"
	if expanded {
		state = "expanded"
	}
	c.showStatus("Tool output: " + state)
	c.requestRender()
}

// MaterializeToolChunk applies the pending expansion to one small chunk of
// deferred cards and reports whether more remains. The chunk stays small for
// the same reason as the thinking sweep: the next paint renders every card it
// touches, so a large chunk would only move the freeze into that frame.
func (c *QueueController) MaterializeToolChunk() bool {
	if len(c.deferredTools) == 0 {
		return false
	}
	for n := 0; n < toolSweepChunkComponents && len(c.deferredTools) > 0; n++ {
		last := len(c.deferredTools) - 1
		card := c.deferredTools[last]
		c.deferredTools[last] = nil
		c.deferredTools = c.deferredTools[:last]
		card.SetExpanded(c.pendingToolsExpanded)
	}
	c.requestRender()
	return len(c.deferredTools) > 0
}

const (
	// toolSweepWindowComponents is how many trailing cards a ctrl+o sweep
	// rebuilds synchronously: enough to cover the screen.
	toolSweepWindowComponents = 8
	// toolSweepChunkComponents is how many deferred cards are rebuilt per loop
	// beat.
	toolSweepChunkComponents = 8
)

// ResetSweeps drops any expansion sweep that has not finished. The deferred
// cards belong to the transcript that is being replaced, so a session switch,
// branch navigation, or compaction rebuild must not keep rebuilding them: the
// loop would drain orphans and repaint the new transcript once per beat (M77).
func (c *QueueController) ResetSweeps() {
	c.deferredTools = nil
	c.deferredThinking = nil
}

// HasToolChunk reports whether the ctrl+o sweep still has deferred cards (the
// loop's pending-work arm).
func (c *QueueController) HasToolChunk() bool {
	return len(c.deferredTools) > 0
}

// UpdateThinkingBlockVisibility re-renders the assistant messages.
//
// The sweep is the expensive half of ctrl+t: rebuilding a message drops its
// rendered cache, and the next paint re-renders it, so a transcript-wide sweep
// costs about half a millisecond per message with thinking in it — a visible
// freeze on a long session. Only the tail (what is on screen) is rebuilt here;
// the rest drains through MaterializeThinkingChunk on the loop beat, the same
// way a large session replay materialises (see TranscriptRenderer).
func (c *QueueController) UpdateThinkingBlockVisibility(hideThinkingBlock bool) {
	if c.Chat == nil {
		return
	}
	c.deferredThinking = c.deferredThinking[:0]
	c.pendingThinkingHide = hideThinkingBlock

	children := c.Chat.Children
	remaining := thinkingSweepWindowComponents
	for _, c0 := range slices.Backward(children) {
		assistant, ok := c0.(*AssistantMessageComponent)
		if !ok {
			continue
		}
		if remaining > 0 {
			remaining--
			assistant.SetHideThinkingBlock(hideThinkingBlock)
			continue
		}
		c.deferredThinking = append(c.deferredThinking, assistant)
	}
	c.requestRender()
}

// MaterializeThinkingChunk applies the pending visibility to one small chunk of
// deferred messages and reports whether more remains. The chunk is small because
// the next paint renders every message it touches: a large chunk would only move
// the freeze into that frame.
func (c *QueueController) MaterializeThinkingChunk() bool {
	if len(c.deferredThinking) == 0 {
		return false
	}
	for n := 0; n < thinkingSweepChunkComponents && len(c.deferredThinking) > 0; n++ {
		last := len(c.deferredThinking) - 1
		assistant := c.deferredThinking[last]
		c.deferredThinking[last] = nil
		c.deferredThinking = c.deferredThinking[:last]
		assistant.SetHideThinkingBlock(c.pendingThinkingHide)
	}
	c.requestRender()
	return len(c.deferredThinking) > 0
}

const (
	// thinkingSweepWindowComponents is how many trailing messages a visibility
	// sweep rebuilds synchronously: enough to cover the screen.
	thinkingSweepWindowComponents = 8
	// thinkingSweepChunkComponents is how many deferred messages are rebuilt per
	// loop beat.
	thinkingSweepChunkComponents = 8
)

// ToggleThinkingBlockVisibility flips the thinking-block visibility.
func (c *QueueController) ToggleThinkingBlockVisibility(hideThinkingBlock *bool) {
	*hideThinkingBlock = !*hideThinkingBlock
	if c.Settings != nil {
		c.Settings.SetHideThinkingBlock(*hideThinkingBlock)
	}
	c.UpdateThinkingBlockVisibility(*hideThinkingBlock)
	state := "visible"
	if *hideThinkingBlock {
		state = "hidden"
	}
	c.showStatus("Thinking blocks: " + state)
}

// userMessage wraps text in a user message.
func userMessage(text string) ai.Message {
	return &ai.UserMessage{Content: ai.StringOrBlocks{Text: text}}
}

// HasThinkingChunk reports whether the thinking sweep still has deferred
// messages (the loop's pending-work arm).
func (c *QueueController) HasThinkingChunk() bool {
	return len(c.deferredThinking) > 0
}
