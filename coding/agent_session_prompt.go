package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// Port of the prompt pipeline of core/agent-session.ts: prompt with streaming
// behaviors, skill/prompt-template expansion, pending-message flushing, model
// and auth validation, pre-send compaction, custom-message buffering,
// sendUserMessage, abort, and waitForIdle.
//
// D41: the extension input handlers, extension commands, and before-agent-start
// hooks are extension mechanics and omitted.

// PromptOptions configure a prompt submission.
type PromptOptions struct {
	// ExpandPromptTemplates expands /skill: and /template commands (default true).
	ExpandPromptTemplates *bool
	// StreamingBehavior queues the prompt when a run is active: "steer" or
	// "followUp". Without it, prompting during a run is an error.
	StreamingBehavior string
	// Images are image attachments (upstream ImageContent[]).
	Images []ai.ImageContent
	// Source labels the input origin ("interactive", "extension", "rpc").
	Source string
	// SessionID is the request's session id; warming restarts only from
	// session requests (compaction and summaries use their own routing ids).
	SessionID string
	// PreflightResult observes whether the prompt was queued/executed (true) or
	// dropped (false).
	PreflightResult func(ok bool)
	// OnAccepted reports "started" or "queued" after successful preflight.
	// Extensions are absent (D41), so "handled" is never produced.
	OnAccepted func(disposition string)
}

// InputSource names where user input came from.
type InputSource = string

const (
	InputSourceExtension InputSource = "extension"
)

// promptState is the session's prompt buffering state.
type promptState struct {
	mu sync.Mutex
	// pendingCustomMessages await the end of the current turn.
	// D226: a custom message that lands between a tool call and its result is
	// deferred here, so ConvertToLlm never turns it into a user message that
	// interrupts the tool flow.
	pendingCustomMessages []*ai.CustomMessage
	// pendingNextTurnMessages are injected with the next user prompt.
	pendingNextTurnMessages []ai.Message
	// runActive mirrors upstream's _isAgentRunActive.
	runActive bool
	// Run lifetime spans low-level agent runs, backoff and continuations.
	abortRequested bool
	runCancel      context.CancelFunc
	// idleWait resolves once the session becomes idle.
	idleWait chan struct{}
	// disposed is set by Dispose. It lives under the same lock as runActive
	// and runCancel, so a guarded run start (runAgentPromptUnlessDisposed)
	// and Dispose's mark-then-abort cannot interleave: either the start sees
	// the mark, or the abort sees the started run's cancel.
	disposed bool
	// navigating is set while NavigateTree replaces the branch. D438: it is
	// claimed and checked under this lock together with runActive, so a run
	// and a navigation never overlap.
	navigating bool
	// backgroundLaunching is set while an idle background notice is about to
	// start a run, so notices finishing in that window enqueue as a steering
	// batch with the first run's opening turn instead of starting or missing it.
	backgroundLaunching bool
}

// isDisposed reports whether Dispose has run.
func (s *AgentSession) isDisposed() bool {
	state := s.prompt()
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.disposed
}

func (s *AgentSession) prompt() *promptState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.promptState == nil {
		s.promptState = &promptState{}
	}
	return s.promptState
}

// cacheContextIsCurrent reports whether the live transcript still extends the
// warmed request's prefix by message identity (upstream cacheContextIsCurrent).
func (s *AgentSession) cacheContextIsCurrent() func() bool {
	return s.Agent.MessagePrefixIsCurrent(s.Model())
}

// GetCacheWarmingStatus reports the warmer's state.
func (s *AgentSession) GetCacheWarmingStatus() *CacheWarmingStatus {
	if s.CacheWarmer == nil {
		return nil
	}
	status := s.CacheWarmer.Status()
	return &status
}

// SetCacheWarmingMode persists the warming mode and reconciles the warmer.
func (s *AgentSession) SetCacheWarmingMode(mode CacheWarmingMode) {
	if s.control.Settings != nil {
		s.control.Settings.SetCacheWarmingMode(mode)
	}
	if s.CacheWarmer != nil {
		s.CacheWarmer.OnModeChanged()
	}
}

// normalizePromptImages runs prompt image attachments through ProcessImage so
// the request's resize profile applies (the imageAutoResize setting and the
// active model's image limits) and returns the per-image hints/omission notes.
// Port of AgentSession._normalizePromptImages; queueing paths (steer/follow-up)
// stay raw, matching upstream.
func (s *AgentSession) normalizePromptImages(images []ai.ImageContent) ([]ai.ImageContent, []string) {
	if len(images) == 0 {
		return nil, nil
	}
	autoResize := true
	if s.control.Settings != nil {
		autoResize = s.control.Settings.GetImageAutoResize()
	}
	// The resize profile comes from the model the request actually runs against
	// (upstream `_limitsModel()`), which under a virtual selection is the physical
	// model of the latest response (D710).
	resizeOptions := imageResizeOptionsFor(s.limitsModel())
	var normalized []ai.ImageContent
	var hints []string
	for _, image := range images {
		data, ok := DecodeImageBase64(image.Data)
		if !ok {
			// Upstream decodes base64 leniently; keep an undecodable block
			// rather than dropping it.
			normalized = append(normalized, image)
			continue
		}
		processed := ProcessImage(data, image.MimeType, &ProcessImageOptions{
			AutoResizeImages: &autoResize,
			ResizeOptions:    &resizeOptions,
		})
		if !processed.OK {
			hints = append(hints, processed.Message)
			continue
		}
		normalized = append(normalized, ai.ImageContent{Data: processed.Data, MimeType: processed.MimeType})
		hints = append(hints, processed.Hints...)
	}
	return normalized, hints
}

// Prompt submits text to the session, expanding skill commands and prompt
// templates and honoring the streaming behavior.
func (s *AgentSession) Prompt(ctx context.Context, text string, options *PromptOptions) error {
	if options == nil {
		options = &PromptOptions{}
	}
	expandTemplates := options.ExpandPromptTemplates == nil || *options.ExpandPromptTemplates
	preflight := func(ok bool) {
		if options.PreflightResult != nil {
			options.PreflightResult(ok)
		}
	}

	if s.IsCompacting() {
		preflight(false)
		return errors.New("Cannot submit a prompt while compaction is in progress. Wait for compaction to finish and retry.")
	}

	expandedText := text
	if expandTemplates {
		expandedText = s.expandSkillCommand(expandedText)
		expandedText = ExpandPromptTemplate(expandedText, s.PromptTemplates())
	}

	// While streaming, the prompt must be queued with an explicit behavior. A
	// behavior queues only while a run is active, decided under the run lock
	// (queueWhileRunActive); a run that ended meanwhile leaves the session
	// idle, and the prompt starts its own run below.
	if options.StreamingBehavior != "" {
		if s.queueWhileRunActive(queuedUserMessage(expandedText, options.Images), options.StreamingBehavior == "followUp") {
			preflight(true)
			if options.OnAccepted != nil {
				options.OnAccepted("queued")
			}
			return nil
		}
	} else if s.IsStreaming() {
		preflight(false)
		return errors.New("Agent is already processing. Specify streamingBehavior ('steer' or 'followUp') to queue the message.")
	}

	// Flush deferred messages before the new turn. D438: only while idle,
	// under the run-lifecycle lock; a run that started since the check above
	// delivers them at its end instead.
	s.flushDeferredIfIdle()

	if !s.HasModel() {
		preflight(false)
		return errors.New(FormatNoModelSelectedMessage())
	}
	if err := s.validateModelAuth(ctx); err != nil {
		preflight(false)
		return err
	}

	// Catch an aborted response before sending the new prompt.
	if last := s.findLastAssistantMessage(); last != nil {
		if err := s.checkCompaction(ctx, last, false); err != nil {
			preflight(false)
			return err
		}
	}

	// Build the prompt: the user message plus any pending next-turn messages.
	// The images are normalized before the message is built so the resize
	// profile of the model that will serve the request applies (upstream
	// normalizes after before_agent_start, whose hooks can pick the model).
	normalizedImages, imageHints := s.normalizePromptImages(options.Images)
	userText := expandedText
	if len(imageHints) > 0 {
		userText = expandedText + "\n\n" + strings.Join(imageHints, "\n")
	}
	userContent := ai.ContentList{ai.TextContent{Text: userText}}
	for _, image := range normalizedImages {
		userContent = append(userContent, image)
	}
	messages := []ai.Message{&ai.UserMessage{Content: ai.StringOrBlocks{Blocks: userContent}, Timestamp: time.Now().UnixMilli()}}
	nextTurn := s.takePendingNextTurnMessages()
	messages = append(messages, nextTurn...)
	// Install the prompt/tool loadout as a leading system message so the model
	// receives the built sections (upstream _preparePromptAndToolLoadout).
	if update := s.preparePromptAndToolLoadout(); update != nil {
		messages = append([]ai.Message{update}, messages...)
	}

	if s.CacheWarmer != nil && options.SessionID != "" && options.SessionID == s.SessionID() {
		requestOptions := &ai.SimpleStreamOptions{SessionID: options.SessionID}
		// Images ride in the user message; the warm request replays the same
		// context without them only when the model accepts it, so keep them.
		s.CacheWarmer.Start(CacheWarmRequest{
			Model: s.Model(), Context: ai.Context{Messages: messages}, Options: requestOptions,
		}, s.cacheContextIsCurrent())
	}
	started := false
	err := s.runAgentPrompt(ctx, messages, func() {
		started = true
		preflight(true)
		if options.OnAccepted != nil {
			options.OnAccepted("started")
		}
	})
	if !started {
		// Upstream refuses a busy prompt before taking the next-turn messages;
		// a prompt whose run did not start leaves them for the next one (D438).
		s.restorePendingNextTurnMessages(nextTurn)
	}
	if options.StreamingBehavior != "" && errors.Is(err, errRunAlreadyActive) {
		// D438: the session was idle at the queue check, but another caller's
		// run started before this one. A prompt with a behavior queues behind
		// that run, as it would have had the run started first, instead of
		// failing.
		return s.Prompt(ctx, text, options)
	}
	return err
}

// queuedUserMessage builds the user message a queued prompt delivers.
func queuedUserMessage(text string, images []ai.ImageContent) *ai.UserMessage {
	content := ai.ContentList{ai.TextContent{Text: text}}
	for _, image := range images {
		content = append(content, image)
	}
	return &ai.UserMessage{Content: ai.StringOrBlocks{Blocks: content}, Timestamp: time.Now().UnixMilli()}
}

// normalizeQueuedMessageImages replaces a queued user message's images in place
// with normalized ones, appending hints to its text (upstream
// _normalizeQueuedMessageImages).
func (s *AgentSession) normalizeQueuedMessageImages(message *ai.UserMessage) {
	if message.Content.Blocks == nil {
		return
	}
	blocks := message.Content.Blocks
	if len(blocks) == 0 {
		return
	}
	var firstText string
	switch first := blocks[0].(type) {
	case ai.TextContent:
		firstText = first.Text
	case *ai.TextContent:
		if first == nil {
			return
		}
		firstText = first.Text
	default:
		return
	}
	images := make([]ai.ImageContent, 0)
	rest := make(ai.ContentList, 0, len(blocks)-1)
	for _, block := range blocks[1:] {
		switch image := block.(type) {
		case ai.ImageContent:
			images = append(images, image)
		case *ai.ImageContent:
			if image != nil {
				images = append(images, *image)
			}
		default:
			rest = append(rest, block)
		}
	}
	normalized, hints := s.normalizePromptImages(images)
	text := firstText
	if len(hints) > 0 {
		text = text + "\n\n" + strings.Join(hints, "\n")
	}
	content := make(ai.ContentList, 0, 1+len(rest)+len(normalized))
	content = append(content, ai.TextContent{Text: text})
	content = append(content, rest...)
	for _, image := range normalized {
		content = append(content, image)
	}
	message.Content = ai.StringOrBlocks{Blocks: content}
}

// validateModelAuth checks that the selected model's provider has usable auth.
func (s *AgentSession) validateModelAuth(ctx context.Context) error {
	if s.control.ModelRuntime == nil {
		return nil
	}
	runtime := s.control.ModelRuntime
	model := s.Model()
	if runtime.HasConfiguredAuth(model.Provider) {
		return nil
	}
	if check, err := runtime.CheckAuth(ctx, model.Provider); err == nil && check != nil {
		return nil
	}
	if runtime.IsUsingOAuth(model.Provider) {
		return fmt.Errorf("Authentication failed for \"%s\". Credentials may have expired or network is unavailable. Run '/login %s' to re-authenticate.",
			model.Provider, model.Provider)
	}
	return errors.New(FormatNoAPIKeyFoundMessage(model.Provider))
}

// runAgentPrompt runs one agent prompt with the run-active flag and idle
// resolution.
func (s *AgentSession) runAgentPrompt(ctx context.Context, messages []ai.Message, onStarted ...func()) error {
	return s.startAgentPrompt(ctx, messages, false, onStarted...)
}

// runAgentPromptUnlessDisposed is runAgentPrompt for work the host runs later
// (released follow-ups): it starts nothing once Dispose has marked the
// session, checking in the same critical section that installs the run.
func (s *AgentSession) runAgentPromptUnlessDisposed(ctx context.Context, messages []ai.Message) error {
	return s.startAgentPrompt(ctx, messages, true)
}

func (s *AgentSession) startAgentPrompt(ctx context.Context, messages []ai.Message, unlessDisposed bool, onStarted ...func()) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	state := s.prompt()
	state.mu.Lock()
	// A background-notice start waiting on this lock either loses to this run
	// or queues behind it once the lock is released.
	state.backgroundLaunching = false
	if unlessDisposed && state.disposed {
		state.mu.Unlock()
		return nil
	}
	// D438: a start that lost the race with another (both saw the session idle)
	// fails the way the agent would, without touching the winner's run flag,
	// cancel or idle state: clearing them on its way out would make the
	// session look idle between the winner's agent runs.
	if state.runActive {
		state.mu.Unlock()
		return errRunAlreadyActive
	}
	if state.navigating {
		state.mu.Unlock()
		return errors.New("Cannot submit a prompt while compaction is in progress. Wait for compaction to finish and retry.")
	}
	state.abortRequested = false
	state.runCancel = cancel
	state.runActive = true
	state.mu.Unlock()
	// The hold latch is per run: a goal active during this run keeps user
	// follow-ups queued through its post-run continuation. A run that starts
	// consumes the pending release this flag reported.
	s.goalHeldThisRun.Store(false)
	s.followUpReleasePending.Store(false)
	// Preparation and user callbacks (onStarted, the pre-turn hook) can panic.
	// Upstream's _startRun catch still clears the run flag and releases idle
	// waiters; without this, one panic wedges the session in streaming.
	defer func() {
		if recovered := recover(); recovered != nil {
			s.releaseRunAfterPanic()
			panic(recovered)
		}
	}()
	for _, notify := range onStarted {
		notify()
	}
	// The run records the live selection so a resume restores it (pi v1.5.2
	// _recordSelection).
	s.recordSelection()
	// The once-per-session pre-turn hook (upstream before_agent_start): the
	// MCP first-prompt wait installs here, so the first request carries the
	// tools that connected in time. The first turn is recorded even when no
	// hook is installed, so a hook installed later never runs.
	s.firstTurnOnce.Do(func() {
		s.mu.Lock()
		s.firstTurnRan = true
		hook := s.beforeFirstTurn
		s.mu.Unlock()
		if hook != nil {
			hook(ctx)
		}
	})

	err := s.Agent.PromptMessages(ctx, messages)
	var aborted bool
	var lateCustom []*ai.CustomMessage
	for {
		if err == nil {
			// Post-run continuation: auto-retry, then queued continuations
			// (upstream's _runAgentPrompt loop).
			err = s.runPostRunLoop(ctx)
		}

		// Settlement still belongs to this run: upstream flushes pending
		// messages and notifies the cache warmer before _emitAgentSettled
		// clears the run flag, so a new prompt cannot start while the old run
		// is appending context.
		s.FlushPendingBashMessages()
		s.FlushPendingCustomMessages()
		if s.CacheWarmer != nil {
			s.CacheWarmer.OnAgentSettled()
		}
		var ended bool
		ended, aborted, lateCustom = s.endRun(state, err == nil && ctx.Err() == nil)
		if ended {
			break
		}
		// A message was queued after the post-run loop's last check; the run
		// takes it instead of ending (D438). The next request restarts cache
		// warming, so the settle notification above is superseded.
		err = s.Agent.Continue(ctx)
	}
	for _, message := range lateCustom {
		s.emitCustomMessage(message)
	}
	// Upstream _emitAgentSettled uses the run abort flag, including backoff.
	s.emit(&SessionEvent{
		Type: SessionAgentSettled, Aborted: aborted,
		GoalPursuing:     goalPursuing(s.GoalController()),
		FollowUpsPending: s.followUpReleasePending.Load(),
	})
	s.resolveIdleWaitIfIdle()
	return err
}

// replaceAgentMessagesFromSession reloads the agent transcript from the
// session's current branch (after a compaction or a tree navigation). D438:
// the read and the replace are one step under the lock idle appends take, so
// a message appended in between is not persisted but dropped from the agent.
func (s *AgentSession) replaceAgentMessagesFromSession() SessionContext {
	state := s.prompt()
	state.mu.Lock()
	defer state.mu.Unlock()
	sessionContext := s.Sessions.Projection()
	s.Agent.SetMessages(sessionContext.Messages)
	return sessionContext
}

// flushDeferredIfIdle delivers deferred bash and custom messages when no run
// is active, deciding and appending under the run-lifecycle lock.
func (s *AgentSession) flushDeferredIfIdle() {
	state := s.prompt()
	custom := s.flushDeferredWhileIdle(state)
	for _, message := range custom {
		s.emitCustomMessage(message)
	}
}

// endRun clears the run flag and delivers what was deferred to the run after
// its own flushes, before a new run can start. The session-file writes those
// appends held are made once the lock is released; the flush is
// deferred, so a panic part-way through the appends still writes the entries
// already accepted.
//
// When canContinue holds and a deliverable message was queued after the
// post-run loop's last check, endRun leaves the run active and reports
// ended false, so the run continues and takes it. Queueing checks the run
// flag under the same lock (queueWhileRunActive), so a message queued for
// this run is either seen here or finds the session idle.
func (s *AgentSession) endRun(state *promptState, canContinue bool) (ended, aborted bool, lateCustom []*ai.CustomMessage) {
	defer s.Sessions.FlushHeldWrites()
	state.mu.Lock()
	defer state.mu.Unlock()
	if canContinue && !state.abortRequested && s.Agent.HasDeliverableMessages() {
		return false, false, nil
	}
	ended = true
	state.runActive = false
	state.runCancel = nil
	return ended, state.abortRequested, s.flushDeferredLocked(state)
}

// flushDeferredWhileIdle appends the deferred messages unless a run is
// active, and returns the custom ones to emit. Held writes as in endRun.
func (s *AgentSession) flushDeferredWhileIdle(state *promptState) []*ai.CustomMessage {
	defer s.Sessions.FlushHeldWrites()
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.runActive || s.Agent.State().IsStreaming {
		return nil
	}
	return s.flushDeferredLocked(state)
}

// appendCustomMessageWhileIdle appends the message unless a run is active, in
// which case the run takes it at its end; it reports whether it appended.
// Held writes as in endRun.
func (s *AgentSession) appendCustomMessageWhileIdle(state *promptState, message *ai.CustomMessage) bool {
	defer s.Sessions.FlushHeldWrites()
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.runActive || s.Agent.State().IsStreaming {
		state.pendingCustomMessages = append(state.pendingCustomMessages, message)
		return false
	}
	s.appendCustomMessageEntry(message, true)
	return true
}

// flushDeferredLocked appends the bash and custom messages deferred to the
// run and returns the custom ones for the caller to emit after unlocking.
// The caller holds state.mu and calls Sessions.FlushHeldWrites after
// unlocking: the appends leave their synchronous file writes for it.
func (s *AgentSession) flushDeferredLocked(state *promptState) []*ai.CustomMessage {
	s.bashMu.Lock()
	bash := s.pendingBashMessages
	s.pendingBashMessages = nil
	s.bashMu.Unlock()
	for _, message := range bash {
		s.appendBashMessageHeld(message)
	}
	custom := state.pendingCustomMessages
	state.pendingCustomMessages = nil
	for _, message := range custom {
		s.appendCustomMessageEntry(message, true)
	}
	return custom
}

// releaseRunAfterPanic unwinds a run whose preparation or callbacks panicked.
// It mirrors _startRun's catch: no agent_settled is emitted, but the run flag
// is cleared, deferred context is flushed and idle waiters are released.
func (s *AgentSession) releaseRunAfterPanic() {
	state := s.prompt()
	state.mu.Lock()
	active := state.runActive
	state.runActive = false
	state.runCancel = nil
	state.mu.Unlock()
	if active {
		s.flushDeferredIfIdle()
		if s.CacheWarmer != nil {
			s.CacheWarmer.OnAgentSettled()
		}
	}
	s.resolveIdleWaitIfIdle()
}

// findLastAssistantMessage returns the most recent assistant message.
func (s *AgentSession) findLastAssistantMessage() *ai.AssistantMessage {
	messages := s.Messages()
	for _, message := range slices.Backward(messages) {
		if assistant, ok := message.(*ai.AssistantMessage); ok {
			return assistant
		}
	}
	return nil
}

// checkCompaction runs the automatic compaction decision (upstream
// _checkCompaction; skipAbortedCheck=false is the pre-prompt check).
func (s *AgentSession) checkCompaction(ctx context.Context, message *ai.AssistantMessage, skipAbortedCheck bool) error {
	_, err := s.CheckCompaction(ctx, message, skipAbortedCheck)
	return err
}

// SendUserMessage sends a user message, optionally delivering it as a queued
// steer/follow-up message.
func (s *AgentSession) SendUserMessage(ctx context.Context, content any, deliverAs string) error {
	var text string
	var images []ai.ImageContent
	switch typed := content.(type) {
	case string:
		text = typed
	case ai.ContentList:
		var parts []string
		for _, block := range typed {
			switch value := block.(type) {
			case ai.TextContent:
				parts = append(parts, value.Text)
			case ai.ImageContent:
				images = append(images, value)
			}
		}
		text = strings.Join(parts, "\n")
	}
	expand := false
	return s.Prompt(ctx, text, &PromptOptions{
		ExpandPromptTemplates: &expand, StreamingBehavior: deliverAs, Images: images, Source: InputSourceExtension,
	})
}

// errRunAlreadyActive is a run start that lost to another caller's run (D438).
var errRunAlreadyActive = errors.New("Agent is already processing a prompt. Use steer() or followUp() to queue messages, or wait for completion.")

// SendMessageOptions configure SendMessage.
type SendMessageOptions struct {
	// TriggerTurn starts a turn for the message (default true).
	TriggerTurn *bool
	// DeliverAs queues as "steer" or "followUp" when a run is active;
	// "nextTurn" injects the message alongside the next prompt.
	DeliverAs string
	// unlessDisposed starts the turn only if Dispose has not marked the
	// session, checked where the run is installed (deferred goal rounds).
	unlessDisposed bool
}

// SendMessage injects a custom message into the conversation.
func (s *AgentSession) SendMessage(ctx context.Context, message *ai.CustomMessage, options *SendMessageOptions) error {
	if options == nil {
		options = &SendMessageOptions{}
	}
	triggerTurn := options.TriggerTurn == nil || *options.TriggerTurn
	if options.DeliverAs == "nextTurn" {
		s.QueueNextTurnMessage(message)
		return nil
	}

	state := s.prompt()
	switch {
	case !triggerTurn:
		// D438: "streaming, so defer to the run's end" and "idle, so append
		// now" are one decision under the run-lifecycle lock, like
		// recordBashResultAt. Deciding on an unlocked IsStreaming and queueing
		// afterwards strands the message when the run's final flush runs in
		// between. While streaming, appending would sit between a tool call
		// and its result, so the run takes the message at its end.
		if s.appendCustomMessageWhileIdle(state, message) {
			s.emitCustomMessage(message)
		}
		return nil
	default:
		// Upstream queues a turn-triggering message behind an active run and
		// otherwise starts one. Both are decided under the run lock
		// (queueWhileRunActive, startAgentPrompt), and a start that loses to a
		// run another caller started queues behind that run instead of failing,
		// so the message is never dropped (D438).
		followUp := options.DeliverAs == "followUp"
		for {
			if s.queueWhileRunActive(message, followUp) {
				return nil
			}
			err := s.startAgentPrompt(ctx, []ai.Message{message}, options.unlessDisposed)
			if !errors.Is(err, errRunAlreadyActive) {
				return err
			}
		}
	}
}

// AppendCustomMessage appends a custom message to the transcript and session.
func (s *AgentSession) AppendCustomMessage(message *ai.CustomMessage) {
	s.appendCustomMessageEntry(message, false)
	s.emitCustomMessage(message)
}

// appendCustomMessageEntry adds the message to the agent transcript and the
// session; it calls no listeners, so it may run under the prompt-state lock.
// Such a caller passes held and calls Sessions.FlushHeldWrites after
// unlocking, so the synchronous file write is not made under the lock.
func (s *AgentSession) appendCustomMessageEntry(message *ai.CustomMessage, held bool) {
	s.Agent.AppendMessages(message)
	customType, content, display, details := message.Role, message.Content, false, json.RawMessage(nil)
	var fields customMessageFields
	if err := json.Unmarshal(message.Content, &fields); err == nil && fields.CustomType != "" {
		customType, content, display, details = fields.CustomType, fields.Content, fields.Display, fields.Details
	}
	if held {
		s.Sessions.AppendCustomMessageEntryHeld(customType, content, display, details)
		return
	}
	s.Sessions.AppendCustomMessageEntry(customType, content, display, details)
}

// emitCustomMessage publishes an appended custom message to listeners.
func (s *AgentSession) emitCustomMessage(message *ai.CustomMessage) {
	// The custom entry is already persisted. Publish directly rather than
	// passing through handleAgentEvent, which would append it a second time.
	s.emit(&SessionEvent{Type: SessionMessageStart, Agent: &agent.AgentEvent{Type: agent.MessageStart, Message: message}})
	s.emit(&SessionEvent{Type: SessionMessageEnd, Agent: &agent.AgentEvent{Type: agent.MessageEnd, Message: message}})
}

// FlushPendingCustomMessages appends custom messages queued during a run.
func (s *AgentSession) FlushPendingCustomMessages() {
	state := s.prompt()
	state.mu.Lock()
	pending := state.pendingCustomMessages
	state.pendingCustomMessages = nil
	state.mu.Unlock()
	for _, message := range pending {
		s.AppendCustomMessage(message)
	}
}

// QueueNextTurnMessage queues a message injected alongside the next prompt.
func (s *AgentSession) QueueNextTurnMessage(message ai.Message) {
	state := s.prompt()
	state.mu.Lock()
	state.pendingNextTurnMessages = append(state.pendingNextTurnMessages, message)
	state.mu.Unlock()
}

// restorePendingNextTurnMessages puts back next-turn messages a prompt took
// but did not send, ahead of any queued since.
func (s *AgentSession) restorePendingNextTurnMessages(messages []ai.Message) {
	if len(messages) == 0 {
		return
	}
	state := s.prompt()
	state.mu.Lock()
	state.pendingNextTurnMessages = append(slices.Clip(messages), state.pendingNextTurnMessages...)
	state.mu.Unlock()
}

func (s *AgentSession) takePendingNextTurnMessages() []ai.Message {
	state := s.prompt()
	state.mu.Lock()
	defer state.mu.Unlock()
	pending := state.pendingNextTurnMessages
	state.pendingNextTurnMessages = nil
	return pending
}

// Abort aborts the current operation and waits for idle. Callers that need the
// session settled before they continue (session switch, tree navigation) use
// this; a caller on the UI loop must not, because the wait parks the loop (D168).
//
// Like upstream session.abort(), it stops the turn (agent run, retry,
// compaction, branch summary) but not a user bash command, which keeps running
// and reports when the turn ends; Dispose and AbortAsync abort bash too.
func (s *AgentSession) Abort(ctx context.Context) {
	s.abortAsync(false)
	_ = s.waitForSessionIdle(ctx)
}

// AbortAsync aborts the current operation without waiting for the session to go
// idle. The wait in Abort is what the UI loop cannot afford: the Escape handler
// restores the queued messages, then aborts, so waiting there stalled every later
// keystroke for as long as the in-flight turn took to unwind — 188 ms measured
// mid-turn (`slow UI phase "raw-input" 188ms`, loop parked in waitForSessionIdle),
// which upstream never pays because awaiting a promise yields to its event loop
// (D168).
func (s *AgentSession) AbortAsync() { s.abortAsync(true) }

// AbortTurnAsync aborts the agent run, retry and compaction work without
// cancelling independently running user Bash commands (as RPC `abort` requires).
func (s *AgentSession) AbortTurnAsync() { s.abortAsync(false) }

func (s *AgentSession) abortAsync(abortBash bool) {
	state := s.prompt()
	state.mu.Lock()
	if state.runActive {
		state.abortRequested = true
	}
	cancel := state.runCancel
	state.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.AbortRetry()
	s.AbortCompaction()
	s.AbortBranchSummary()
	if abortBash {
		s.AbortBash()
	}
	s.Agent.Abort()
}

// waitForSessionIdle blocks until no agent run or compaction is active,
// resolving as soon as either finishes.
func (s *AgentSession) waitForSessionIdle(ctx context.Context) error {
	wait := s.registerIdleWait()
	if wait == nil {
		return nil
	}

	select {
	case <-wait:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// registerIdleWait installs the channel completion closes. Registration is
// separate from waitForSessionIdle's idle check so a completion between the
// two cannot be lost: the caller rechecks after registering.
func (s *AgentSession) registerIdleWait() chan struct{} {
	state := s.prompt()
	state.mu.Lock()
	if state.idleWait == nil {
		state.idleWait = make(chan struct{})
	}
	wait := state.idleWait
	state.mu.Unlock()
	// Recheck after publishing the channel. A completion that happened between
	// the caller's idle check and this registration would otherwise find no
	// waiter, and the channel below would never close.
	if s.IsIdle() {
		s.resolveIdleWaitIfIdle()
		return nil
	}
	return wait
}

// resolveIdleWaitIfIdle releases the idle waiters once nothing is active.
//
// Idleness is decided under the run-lifecycle lock, which waiters register
// under and a run start takes: deciding it before taking the lock let a run
// start in between, and the release then closed the channel a waiter for that
// new run had just joined.
func (s *AgentSession) resolveIdleWaitIfIdle() {
	state := s.prompt()
	state.mu.Lock()
	if state.runActive || s.Agent.State().IsStreaming || s.IsCompacting() {
		state.mu.Unlock()
		return
	}
	wait := state.idleWait
	state.idleWait = nil
	state.mu.Unlock()
	if wait != nil {
		close(wait)
	}
}

// expandSkillCommand expands a /skill:name command into its skill block.
func (s *AgentSession) expandSkillCommand(text string) string {
	if !strings.HasPrefix(text, "/skill:") {
		return text
	}
	spaceIndex := strings.Index(text, " ")
	skillName := text[len("/skill:"):]
	args := ""
	if spaceIndex != -1 {
		skillName = text[len("/skill:"):spaceIndex]
		args = ai.JSTrim(text[spaceIndex+1:])
	}

	var skill *Skill
	if options, ok := s.systemPromptOptionsSnapshot(); ok {
		for index := range options.Skills {
			if options.Skills[index].Name == skillName {
				skill = &options.Skills[index]
				break
			}
		}
	}
	if skill == nil {
		return text
	}
	content, err := os.ReadFile(skill.FilePath)
	if err != nil {
		return text
	}
	body := ai.JSTrim(StripFrontmatter(DecodeUTF8WithReplacement(content)))
	block := fmt.Sprintf("<skill name=\"%s\" location=\"%s\">\nReferences are relative to %s.\n\n%s\n</skill>",
		skill.Name, skill.FilePath, skill.BaseDir, body)
	if args != "" {
		return block + "\n\n" + args
	}
	return block
}

// goalPursuing reports whether the session's goal feature is holding a run; nil
// is not pursuing (D497).
func goalPursuing(controller *GoalController) bool {
	return controller != nil && controller.Pursuing()
}
