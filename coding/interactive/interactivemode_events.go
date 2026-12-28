package interactive

import (
	"cmp"
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of the agent-session event handling of
// src/modes/interactive/interactive-mode.ts: subscribeToAgent + handleEvent.
//
// Divergences: the mode's collaborators are injected as function values
// (D90); extension-related events are absent because extension mechanics are
// out of scope (D41).

// EventSession is the session surface the dispatcher needs.
type EventSession interface {
	RetryAttempt() int
	AbortRetry()
	AbortCompaction()
	IsStreaming() bool
	ThinkingLevel() ai.ThinkingLevel
}

// EventDispatcher handles the session events for the interactive mode.
type EventDispatcher struct {
	MarkdownPreparation *tui.MarkdownPreparation
	Transcript          *TranscriptRenderer
	UIState             *InteractiveUIState
	Footer              *FooterComponent
	Settings            *coding.SettingsManager
	Session             EventSession
	SessionInfo         *coding.SessionManager
	Editor              *CustomEditor

	// TerminalProgress toggles the OSC 9;4 progress indicator.
	TerminalProgress func(active bool)
	// ProgramStatus folds one session event into the OSC 7501 program status.
	ProgramStatus func(event *coding.SessionEvent)
	// ReportProgramResumeIfNone reports the OSC 7577 resume command when
	// none is reported yet (on message_start and agent_settled, upstream).
	ReportProgramResumeIfNone func()
	// ShowError reports an error to the user.
	ShowError func(message string)
	// ShowWarning reports a warning to the user.
	ShowWarning func(message string)
	// UpdatePendingMessagesDisplay refreshes the queued steering/follow-up
	// banner. Runs on queue_update so consumed messages clear the banner
	// (upstream parity: updatePendingMessagesDisplay).
	UpdatePendingMessagesDisplay func()
	// UpdateTerminalTitle refreshes the terminal title on session_info_changed.
	UpdateTerminalTitle func()
	// UpdateEditorBorderColor refreshes the editor border on
	// thinking_level_changed.
	UpdateEditorBorderColor func()
	// FlushCompactionQueue drains the queued compaction messages. It is called
	// on the loop; the host takes the queue there and sends it via StartWork.
	FlushCompactionQueue func(willRetry bool)
	// ResetSweeps drops the expansion sweeps that targeted the transcript a
	// compaction rebuild replaces (M77).
	ResetSweeps func()
	// StartWork runs blocking work off the UI loop. The flush's send can start
	// a turn, so it must not run inside event application (which would stop
	// the loop from draining that turn's events). Nil runs inline (tests).
	StartWork func(fn func(context.Context) error)
	// CheckShutdownRequested handles a pending shutdown.
	CheckShutdownRequested func()
	// OnSettled runs after a run settles, so a notice held while it streamed can
	// be shown now (D580).
	OnSettled func()
	// Init initializes the mode on the first event.
	Init func()

	// Initialized reports whether init already ran.
	Initialized bool

	Display       *DisplayOptions
	MarkdownTheme *tui.MarkdownTheme
	Transformers  []MarkdownTransformer

	sessionGeneration  uint64
	messageGeneration  uint64
	streamingComponent *AssistantMessageComponent
	pendingTools       map[string]*ToolExecutionComponent

	retryEscapeHandler          func()
	hasRetryEscapeHandler       bool
	autoCompactionEscapeHandler func()
	hasAutoCompactionEscape     bool
	// compactionStartedAt is when the running compaction started, so its end
	// event can report the elapsed time (D406).
	compactionStartedAt time.Time
}

// NewEventDispatcher creates the dispatcher.
func NewEventDispatcher(transcript *TranscriptRenderer, uiState *InteractiveUIState, footer *FooterComponent, settings *coding.SettingsManager, session EventSession, sessionInfo *coding.SessionManager, editor *CustomEditor) *EventDispatcher {
	return &EventDispatcher{
		Transcript:   transcript,
		UIState:      uiState,
		Footer:       footer,
		Settings:     settings,
		Session:      session,
		SessionInfo:  sessionInfo,
		Editor:       editor,
		Display:      &DisplayOptions{},
		pendingTools: map[string]*ToolExecutionComponent{},
	}
}

// StreamingComponent returns the in-progress assistant component (test helper).
func (d *EventDispatcher) StreamingComponent() *AssistantMessageComponent {
	return d.streamingComponent
}

// PendingTools returns the pending tool components (test helper).
func (d *EventDispatcher) PendingTools() map[string]*ToolExecutionComponent { return d.pendingTools }

func (d *EventDispatcher) requestRender() {
	if d.Transcript != nil {
		d.Transcript.requestRender()
	}
}

// handleQueuedEvent rejects assistant partials from another stream (D196).
// A partial that overtakes its own start is also safe to discard: message_end
// carries the complete content. Direct HandleEvent callers retain upstream's
// ordered event contract.
func (d *EventDispatcher) handleQueuedEvent(event queuedSessionEvent) {
	// Zero marks local events queued before the first session binding.
	if event.sessionGeneration != 0 && event.sessionGeneration != d.sessionGeneration {
		return
	}
	if event.Type == coding.SessionMessageUpdate && event.messageGeneration != d.messageGeneration {
		return
	}
	if event.Type == coding.SessionMessageStart && event.Agent != nil {
		if _, ok := event.Agent.Message.(*ai.AssistantMessage); ok {
			d.messageGeneration = event.messageGeneration
		}
	}
	d.HandleEvent(event.SessionEvent)
}

// HandleEvent processes one session event.
func (d *EventDispatcher) HandleEvent(event *coding.SessionEvent) {
	if !d.Initialized {
		d.Initialized = true
		if d.Init != nil {
			d.Init()
		}
	}
	if d.Footer != nil {
		d.Footer.Invalidate()
	}

	if d.ProgramStatus != nil {
		d.ProgramStatus(event)
	}
	// The session file, and with it the resume command, appears when the
	// first prompt is written, which happens after its message_end reaches
	// listeners. The reply's message_start or the run's end sees it.
	if (event.Type == coding.SessionMessageStart || event.Type == coding.SessionAgentSettled) && d.ReportProgramResumeIfNone != nil {
		d.ReportProgramResumeIfNone()
	}

	switch event.Type {
	case coding.SessionAgentStart:
		// A retry, compaction continuation or queued follow-up starts another
		// agent run inside the same working period; the clock and tokens keep
		// counting until the session settles (D402).
		if d.UIState != nil && !d.UIState.WorkingClockRunning() {
			d.UIState.StartWorkingClock(workingClock())
		}
		// A backgrounded call outlives the run that started it, so its frame must
		// stay tracked across a new agent run; every other pending frame is
		// dropped with the previous run as upstream's pendingTools.clear().
		kept := map[string]*ToolExecutionComponent{}
		for callID, component := range d.pendingTools {
			if component != nil && component.IsBackgrounded() {
				kept[callID] = component
			}
		}
		d.pendingTools = kept
		if d.Transcript != nil {
			d.Transcript.goalActions = goalActionCards{}
		}
		if d.hasRetryEscapeHandler && d.Editor != nil {
			d.Editor.OnEscape = d.retryEscapeHandler
			d.retryEscapeHandler = nil
			d.hasRetryEscapeHandler = false
		}

	case coding.SessionTurnStart:
		if d.Settings != nil && d.Settings.GetShowTerminalProgress() && d.TerminalProgress != nil {
			d.TerminalProgress(true)
		}
		if d.UIState != nil {
			if d.UIState.WorkingVisible {
				if d.UIState.ActiveStatusIndicator == nil || d.UIState.ActiveStatusIndicator.IndicatorKind() != StatusWorking {
					d.UIState.ShowWorkingStatusIndicator(d.thinkingLevel())
				}
			} else {
				d.UIState.ClearStatusIndicator("", false)
			}
		}
		d.requestRender()

	case coding.SessionQueueUpdate:
		if d.UpdatePendingMessagesDisplay != nil {
			d.UpdatePendingMessagesDisplay()
		}
		d.requestRender()

	case coding.SessionEntryAppended:
		if event.Entry == nil {
			return
		}
		if event.Entry.Type == "custom" && d.Transcript != nil {
			d.Transcript.AddCustomEntryToChat(event.Entry)
			d.requestRender()
		} else if event.Entry.Type == "usage" && event.Entry.Kind == "cache_warm" && d.Transcript != nil {
			d.Transcript.AddCacheWarmingUsage(event.Entry)
			d.requestRender()
		} else if event.Entry.Type == "custom_message" && event.Entry.Display != nil && *event.Entry.Display && d.Transcript != nil {
			for _, message := range coding.SessionEntryToContextMessages(event.Entry) {
				d.Transcript.AddMessageToChat(message, true)
			}
			d.requestRender()
		}

	case coding.SessionInfoChanged:
		if d.UpdateTerminalTitle != nil {
			d.UpdateTerminalTitle()
		}
		if d.Footer != nil {
			d.Footer.Invalidate()
		}
		d.requestRender()

	case coding.SessionThinkingLevelChanged:
		if d.UpdateEditorBorderColor != nil {
			d.UpdateEditorBorderColor()
		}
		if d.Footer != nil {
			d.Footer.Invalidate()
		}

	case coding.SessionBackgroundCallFinished:
		// The call's process exited, so the divider has stopped counting it.
		// Finalize its frame in the same paint instead of waiting for the finish
		// notice, which a run steers to its next turn boundary (D859).
		if d.finalizeBackgroundFrame(event.ID, event.IsError) {
			d.requestRender()
		}

	case coding.SessionMessageStart:
		// A displaced call ends as a *message*, not as a tool_execution_end, so
		// its notice is what finalizes the frame it names (D538). Without this the
		// frame stays PARTIAL and ticks forever after the call has finished.
		if d.closeBackgroundFrameFromNotice(eventMessage(event)) {
			d.requestRender()
		}
		if d.UIState != nil {
			switch eventMessage(event).(type) {
			case *ai.AssistantMessage:
				d.UIState.StartWorkingMessageUsage()
			case *ai.UserMessage:
				// The released follow-up run continues the period its settle
				// reported (D385); anything else is a fresh prompt, which closes
				// a period left waiting (a goal paused while idle) first.
				if d.UIState.ConsumeWorkingContinuation() {
					break
				}
				if worked, tokens, ok := d.UIState.CloseIdleWorkingPeriod(); ok {
					if d.Transcript != nil {
						d.Transcript.AddWorkedFor(worked, tokens)
					}
					d.UIState.StartWorkingClock(workingClock())
				}
			}
		}
		d.handleMessageStart(event)

	case coding.SessionMessageUpdate:
		if assistant, ok := eventMessage(event).(*ai.AssistantMessage); ok && d.UIState != nil {
			d.UIState.SetWorkingMessageUsage(assistant.Usage)
		}
		d.handleMessageUpdate(event)

	case coding.SessionMessageEnd:
		if assistant, ok := eventMessage(event).(*ai.AssistantMessage); ok && d.UIState != nil {
			d.UIState.EndWorkingMessageUsage(assistant.Usage)
		}
		d.handleMessageEnd(event)

	case coding.SessionBashExecutionUpdate:
		// The bash execution callback handles the TUI output rendering.

	case coding.SessionToolExecutionStart:
		d.handleToolExecutionStart(event)

	case coding.SessionToolExecutionUpdate:
		d.handleToolExecutionUpdate(event)

	case coding.SessionToolExecutionEnd:
		d.handleToolExecutionEnd(event)

	case coding.SessionAgentEnd:
		if d.Transcript != nil {
			d.Transcript.goalActions = goalActionCards{}
		}
		if d.Settings != nil && d.Settings.GetShowTerminalProgress() && d.TerminalProgress != nil {
			d.TerminalProgress(false)
		}
		if d.UIState != nil {
			d.UIState.ClearStatusIndicator(StatusWorking, true)
		}
		if d.streamingComponent != nil && d.Transcript != nil {
			d.Transcript.Chat.RemoveChild(d.streamingComponent)
			d.streamingComponent = nil
		}

		// A run's end clears whatever frame it left behind, but dropping the map
		// alone left each of those components PARTIAL, so a shell frame kept
		// ticking forever (its clock runs while the result is final-less). Finalize
		// what can no longer change instead. A displaced call is the exception: it
		// outlives its run by design, so its frame stays tracked and ticking until
		// its own notice closes it (D538).
		d.finishOrphanedFrames()
		d.requestRender()

	case coding.SessionAgentSettled:
		if d.UIState != nil {
			if (event.GoalPursuing || event.FollowUpsPending) && !event.Aborted {
				// Another run belongs to this period: the goal's next round, or
				// the follow-ups the goal held (D385).
				d.UIState.PauseWorkingClock(workingClock())
				if event.FollowUpsPending {
					d.UIState.ContinueWorkingPeriodAcrossFollowUps()
				}
			} else if worked, tokens, ok := d.UIState.StopWorkingClock(workingClock()); ok && d.Transcript != nil {
				d.Transcript.AddWorkedFor(worked, tokens)
			}
		}
		if d.CheckShutdownRequested != nil {
			d.CheckShutdownRequested()
		}
		if d.OnSettled != nil {
			d.OnSettled()
		}

	case coding.SessionCompactionStart:
		d.handleCompactionStart(event)

	case coding.SessionCompactionEnd:
		d.handleCompactionEnd(event)

	case coding.SessionWarning:
		if d.ShowWarning != nil && event.Warning != "" {
			d.ShowWarning(event.Warning)
		}

	case coding.SessionAutoRetryStart:
		if d.Editor != nil {
			d.retryEscapeHandler = d.Editor.OnEscape
			d.hasRetryEscapeHandler = true
			d.Editor.OnEscape = func() {
				if d.Session != nil {
					d.Session.AbortRetry()
				}
			}
		}
		if d.UIState != nil {
			d.UIState.ShowStatusIndicator(NewRetryStatusIndicator(d.UIState.UI, event.Attempt, event.MaxAttempts, int(event.DelayMS)))
		}
		d.requestRender()

	case coding.SessionAutoRetryEnd:
		if d.hasRetryEscapeHandler && d.Editor != nil {
			d.Editor.OnEscape = d.retryEscapeHandler
			d.retryEscapeHandler = nil
			d.hasRetryEscapeHandler = false
		}
		if d.UIState != nil {
			d.UIState.ClearStatusIndicator(StatusRetry, true)
		}
		if !event.Success {
			if d.ShowError != nil {
				finalError := cmp.Or(event.ErrorMessage, "Unknown error")
				d.ShowError("Retry failed after " + strconv.Itoa(event.Attempt) + " attempts: " + finalError)
			}
		}
		d.requestRender()

	case coding.SessionSummarizationRetryScheduled:
		if d.ShowError != nil && event.ErrorMessage != "" {
			d.ShowError(event.ErrorMessage)
		}
		if d.UIState != nil {
			d.UIState.ShowStatusIndicator(NewRetryStatusIndicator(d.UIState.UI, event.Attempt, event.MaxAttempts, int(event.DelayMS)))
		}
		d.requestRender()

	case coding.SessionSummarizationRetryAttemptStart:
		if d.UIState != nil {
			d.UIState.ClearStatusIndicator(StatusRetry, true)
			if event.Source == "branchSummary" {
				d.UIState.ShowStatusIndicator(NewBranchSummaryStatusIndicator(d.UIState.UI))
			} else {
				d.UIState.ShowStatusIndicator(NewCompactionStatusIndicator(d.UIState.UI, event.Reason, d.UIState.EmbeddedStatusColorFn(d.thinkingLevel())))
			}
		}
		d.requestRender()

	case coding.SessionSummarizationRetryFinished:
		if d.UIState != nil {
			d.UIState.ClearStatusIndicator(StatusRetry, true)
		}
		d.requestRender()
	}
}

// thinkingLevel is the level the working status indicator colors its border
// with (upstream showWorkingStatusIndicator reads session.thinkingLevel,
// defaulting to "off"). It reads the live session state: it used to copy the
// whole session entry tree through SessionInfo and discard it, which cost 11 ms
// on the 19k-entry session at every turn start and always handed the border the
// empty level.
func (d *EventDispatcher) thinkingLevel() string {
	if d.Session == nil {
		return "off"
	}
	if level := d.Session.ThinkingLevel(); level != "" {
		return level
	}
	return "off"
}

func (d *EventDispatcher) handleMessageStart(event *coding.SessionEvent) {
	message := eventMessage(event)
	if message == nil {
		return
	}
	switch typed := message.(type) {
	case *ai.CustomMessage:
		if typed.Role == coding.RoleCustom && d.Transcript != nil {
			d.Transcript.AddMessageToChat(message, false)
			d.requestRender()
		}
	case *ai.UserMessage:
		if d.Transcript != nil {
			d.Transcript.AddMessageToChat(message, false)
			if d.UpdatePendingMessagesDisplay != nil {
				d.UpdatePendingMessagesDisplay()
			}
			d.requestRender()
		}
	case *ai.AssistantMessage:
		if d.Transcript == nil {
			return
		}
		d.streamingComponent = NewAssistantMessageComponent(nil, d.Display.HideThinkingBlock, d.MarkdownTheme,
			d.Display.HiddenThinkingLabel, d.Display.OutputPad, d.Transformers)
		d.streamingComponent.SetMarkdownPreparation(d.MarkdownPreparation)
		d.Transcript.Chat.AddChild(d.streamingComponent)
		d.Transcript.StreamingComponent = d.streamingComponent
		d.streamingComponent.UpdateContent(typed, true)
		d.requestRender()
	}
}

func (d *EventDispatcher) handleMessageUpdate(event *coding.SessionEvent) {
	message := eventMessage(event)
	assistant, ok := message.(*ai.AssistantMessage)
	if !ok || d.streamingComponent == nil {
		return
	}
	d.streamingComponent.UpdateContent(assistant, true)
	d.syncToolCallComponents(assistant)
	d.requestRender()
}

// syncToolCallComponents adds or updates the tool components for an assistant
// message's tool calls.
func (d *EventDispatcher) syncToolCallComponents(assistant *ai.AssistantMessage) {
	for _, content := range assistant.Content {
		var toolCall ai.ToolCall
		switch content := content.(type) {
		case ai.ToolCall:
			toolCall = content
		case *ai.ToolCall:
			if content == nil {
				continue
			}
			toolCall = *content
		default:
			continue
		}
		if existing, ok := d.pendingTools[toolCall.ID]; ok {
			existing.UpdateArgs(toolCall.Arguments)
			continue
		}
		component := d.newToolComponent(toolCall.Name, toolCall.ID, toolCall.Arguments)
		if component == nil {
			continue
		}
		d.pendingTools[toolCall.ID] = component
	}
}

func (d *EventDispatcher) newToolComponent(toolName string, toolCallID string, args any) *ToolExecutionComponent {
	if d.Transcript == nil {
		return nil
	}
	cwd := ""
	if d.SessionInfo != nil {
		cwd = d.SessionInfo.GetCwd()
	}
	component := newToolFrame(toolName, toolCallID, args, toolFrameOptions{
		Session: d.Transcript.Session, Settings: d.Settings, Display: d.Display,
		Prep: d.MarkdownPreparation, UI: d.Transcript.UI, Cwd: cwd,
	})
	d.Transcript.Chat.AddChild(component)
	return component
}

func (d *EventDispatcher) handleMessageEnd(event *coding.SessionEvent) {
	message := eventMessage(event)
	if _, ok := message.(*ai.UserMessage); ok {
		return
	}
	assistant, ok := message.(*ai.AssistantMessage)
	if !ok || d.streamingComponent == nil {
		return
	}
	// The abort notice is display-only. The message belongs to the agent and the
	// session, which read and persist it from another goroutine, so the notice
	// goes on a shallow copy instead of the event message.
	display := assistant
	if assistant.StopReason == ai.StopAborted {
		errorMessage := "Operation aborted"
		retryAttempt := 0
		if d.Session != nil {
			retryAttempt = d.Session.RetryAttempt()
		}
		if retryAttempt > 0 {
			suffix := "s"
			if retryAttempt == 1 {
				suffix = ""
			}
			errorMessage = "Aborted after " + strconv.Itoa(retryAttempt) + " retry attempt" + suffix
		}
		copied := *assistant
		copied.ErrorMessage = &errorMessage
		display = &copied
	}
	d.streamingComponent.UpdateContent(display, false)

	if notice := runEndNotice(display); notice != "" {
		// D572: the call never returned an outcome, so the reason is the run's
		// failure, not the call's output. Every tool call the failed message
		// carries still gets its frame, settled as failed with no output, and the
		// notice prints under them, like every other run failure. A replay draws
		// the same frames from the same message.
		d.syncToolCallComponents(assistant)
		kept := map[string]*ToolExecutionComponent{}
		for callID, component := range d.pendingTools {
			if component == nil {
				continue
			}
			if component.IsBackgrounded() {
				kept[callID] = component
				continue
			}
			component.UpdateResult(&SortToolResultContent{IsError: true}, false)
		}
		d.pendingTools = kept
		if d.Transcript != nil && assistantHasToolCalls(display) {
			d.Transcript.Chat.AddChild(tui.NewSpacer(1))
			d.Transcript.Chat.AddChild(NewThemedText(func() string {
				return ActiveTheme().Fg("error", notice)
			}, 1, 0))
		}
	} else {
		// The streamed arguments may still be partial (they update per delta);
		// the final message carries the complete values.
		d.syncToolCallComponents(assistant)
		for _, component := range d.pendingTools {
			component.SetArgsComplete()
		}
		if d.Transcript != nil {
			d.Transcript.MaybeShowThinkingDropNotice(assistant)
			d.Transcript.MaybeShowCacheMissNotice(assistant)
		}
	}
	d.streamingComponent = nil
	if d.Transcript != nil {
		d.Transcript.StreamingComponent = nil
	}
	if d.Footer != nil {
		d.Footer.Invalidate()
	}
	d.requestRender()
}

func (d *EventDispatcher) handleToolExecutionStart(event *coding.SessionEvent) {
	agentEvent := event.Agent
	if agentEvent == nil {
		return
	}
	component, ok := d.pendingTools[agentEvent.ToolCallID]
	if !ok {
		component = d.newToolComponent(agentEvent.ToolName, agentEvent.ToolCallID, agentEvent.Args)
		if component == nil {
			return
		}
		d.pendingTools[agentEvent.ToolCallID] = component
	} else {
		// A component created mid-stream may still hold partial arguments;
		// the execution-start event carries the final ones.
		component.UpdateArgs(agentEvent.Args)
	}
	component.MarkExecutionStarted()
	d.Transcript.goalActions.start(agentEvent.ToolName, agentEvent.ToolCallID, agentEvent.Args)
	d.requestRender()
}

func (d *EventDispatcher) handleToolExecutionUpdate(event *coding.SessionEvent) {
	agentEvent := event.Agent
	if agentEvent == nil {
		return
	}
	component, ok := d.pendingTools[agentEvent.ToolCallID]
	if !ok {
		return
	}
	result := sortToolResultFromAgent(agentEvent.PartialResult)
	result.IsError = false
	component.UpdateResult(result, true)
	d.requestRender()
}

func (d *EventDispatcher) handleToolExecutionEnd(event *coding.SessionEvent) {
	agentEvent := event.Agent
	if agentEvent == nil {
		return
	}
	component, ok := d.pendingTools[agentEvent.ToolCallID]
	if !ok {
		return
	}
	result := sortToolResultFromAgent(agentEvent.Result)
	result.IsError = agentEvent.IsError
	// A call moved to the background has not finished: the handle is a status,
	// not an outcome, and its text is written for the model. Keep the frame alive
	// so it keeps ticking and the displaced call's later updates still land (the
	// agent streams them through ToolExecutionUpdate), and let it keep rendering
	// its ordinary tool frame: the start notice says the call is running, so the
	// frame needs no line of its own. Its notice is what finalizes it, and the
	// duration it reports is the call's whole life, not its foreground part.
	if handle := backgroundHandleID(result); handle != "" {
		component.MarkBackgrounded(handle)
		d.requestRender()
		return
	}
	// The recorded execution time comes from the agent event (upstream #10549).
	component.SetResultDuration(agentEvent.DurationMs)
	component.UpdateResult(result, false)
	d.Transcript.goalActions.finish(agentEvent.ToolCallID, result, d.Transcript.Chat)
	delete(d.pendingTools, agentEvent.ToolCallID)
	d.requestRender()
}

func (d *EventDispatcher) handleCompactionStart(event *coding.SessionEvent) {
	if d.Settings != nil && d.Settings.GetShowTerminalProgress() && d.TerminalProgress != nil {
		d.TerminalProgress(true)
	}
	if d.Editor != nil {
		d.autoCompactionEscapeHandler = d.Editor.OnEscape
		d.hasAutoCompactionEscape = true
		d.Editor.OnEscape = func() {
			if d.Session != nil {
				d.Session.AbortCompaction()
			}
		}
	}
	if d.UIState != nil {
		d.UIState.ShowStatusIndicator(NewCompactionStatusIndicator(d.UIState.UI, event.Reason, d.UIState.EmbeddedStatusColorFn(d.thinkingLevel())))
	}
	d.compactionStartedAt = time.Now()
	d.requestRender()
}

func (d *EventDispatcher) handleCompactionEnd(event *coding.SessionEvent) {
	if d.Settings != nil && d.Settings.GetShowTerminalProgress() && d.TerminalProgress != nil {
		d.TerminalProgress(false)
	}
	if d.hasAutoCompactionEscape && d.Editor != nil {
		d.Editor.OnEscape = d.autoCompactionEscapeHandler
		d.autoCompactionEscapeHandler = nil
		d.hasAutoCompactionEscape = false
	}
	if d.UIState != nil {
		d.UIState.ClearStatusIndicator(StatusCompaction, true)
	}
	switch {
	case event.Aborted:
		if event.Reason == coding.CompactionManual {
			if d.ShowError != nil {
				d.ShowError("Compaction cancelled")
			}
		} else if d.Transcript != nil {
			d.Transcript.ShowStatus("Auto-compaction cancelled")
		}
	case event.Result != nil:
		if d.Transcript != nil && d.SessionInfo != nil {
			entries := d.SessionInfo.BuildContextEntriesForLeaf()
			if len(entries) > 0 && entries[0].Type == "compaction" {
				if d.ResetSweeps != nil {
					d.ResetSweeps()
				}
				d.Transcript.Chat.Clear()
				d.Transcript.RenderKeptEntriesBelowNotice(entries[1:], event.Result.TokensBefore)
				d.Transcript.AddMessageToChat(coding.CreateCompactionSummaryMessage(
					event.Result.Summary, event.Result.TokensBefore, time.Now().UnixMilli()), false)
				if event.Result.Usage != nil {
					notice := CompactionCostNotice{
						Type: "compaction_cost", Kind: "compaction", Usage: *event.Result.Usage,
					}
					// D406: the run's wall time, measured from its start event.
					if !d.compactionStartedAt.IsZero() {
						notice.Duration = time.Since(d.compactionStartedAt)
					}
					d.Transcript.AddCompactionCostNotice(notice)
				}
			}
		}
		if d.Footer != nil {
			d.Footer.Invalidate()
		}
	case event.ErrorMessage != "":
		if event.Reason == coding.CompactionManual {
			if d.ShowError != nil {
				d.ShowError(event.ErrorMessage)
			}
		} else if d.Transcript != nil {
			message := tui.SanitizeUntrustedText(event.ErrorMessage)
			d.Transcript.Chat.AddChild(tui.NewSpacer(1))
			d.Transcript.Chat.AddChild(NewThemedText(func() string {
				return ActiveTheme().Fg("error", message)
			}, 1, 0))
		}
	}
	// The run is over whether it produced a summary or not, so a later
	// compaction cannot inherit this start time (D406).
	d.compactionStartedAt = time.Time{}
	// The flush takes the queue here, on the loop that owns it, and sends it
	// through StartWork, off the loop, since a prompt blocks for its run.
	if d.FlushCompactionQueue != nil {
		d.FlushCompactionQueue(event.WillRetry)
	}
	d.requestRender()
}

// eventMessage extracts the message from a session event.
func eventMessage(event *coding.SessionEvent) ai.Message {
	if event.Agent == nil {
		return nil
	}
	return event.Agent.Message
}

// toolResultContentFromBlocks converts agent tool-result blocks into the render
// payload, keeping text and image blocks (upstream getTextOutput reads both).
func toolResultContentFromBlocks(blocks []ai.Content) []ToolResultContent {
	var content []ToolResultContent
	for _, block := range blocks {
		switch b := block.(type) {
		case ai.TextContent:
			content = append(content, ToolResultContent{Type: "text", Text: b.Text})
		case *ai.TextContent:
			if b != nil {
				content = append(content, ToolResultContent{Type: "text", Text: b.Text})
			}
		case ai.ImageContent:
			content = append(content, ToolResultContent{Type: "image", Data: b.Data, MimeType: b.MimeType})
		case *ai.ImageContent:
			if b != nil {
				content = append(content, ToolResultContent{Type: "image", Data: b.Data, MimeType: b.MimeType})
			}
		}
	}
	return content
}

// sortToolResultFromAgent converts an agent tool result into the render payload.
func sortToolResultFromAgent(result agent.AgentToolResult) *SortToolResultContent {
	converted := &SortToolResultContent{Content: toolResultContentFromBlocks(result.Content)}
	if result.Details != nil {
		converted.Details = result.Details
	}
	return converted
}

// workingClock reads the clock for the working timer (D402); tests pin it.
var workingClock = time.Now

// finishOrphanedFrames settles the pending frames a run left behind. A
// backgrounded call's frame is kept, because the call is still running and its
// notice is what settles it; every other frame is finalized so its clock stops.
func (d *EventDispatcher) finishOrphanedFrames() {
	for callID, component := range d.pendingTools {
		if component == nil {
			delete(d.pendingTools, callID)
			continue
		}
		if component.IsBackgrounded() {
			continue
		}
		// A frame that never got a result is finalized with an empty one, so its
		// clock stops rather than running on a result that will never arrive.
		result := component.result
		if result == nil {
			result = &SortToolResultContent{}
		}
		component.UpdateResult(result, false)
		delete(d.pendingTools, callID)
	}
}

// closeBackgroundFrameFromNotice finalizes the pending frame a background
// notice names, so a displaced call's frame stops ticking when the call ends
// instead of waiting for a tool_execution_end that never comes (D538). It does
// nothing for any other message, and nothing when the frame is already gone.
func (d *EventDispatcher) closeBackgroundFrameFromNotice(message ai.Message) bool {
	user, ok := message.(*ai.UserMessage)
	if !ok {
		return false
	}
	title, _, ok := agent.ParseCompletionNotice(user.Content.Text)
	if !ok {
		return false
	}
	// The start notice shares the header, so only the outcome arms close a frame:
	// the call is still running when it starts. The status follows the tool name's
	// closing paren, and a finished notice may add " in <duration>" after it, so
	// match the status as a prefix rather than the title's suffix.
	_, status, ok := strings.Cut(title, ") ")
	if !ok {
		return false
	}
	failed := strings.HasPrefix(status, "failed")
	if !failed && !strings.HasPrefix(status, "finished") {
		return false
	}
	handleID, _, _ := strings.Cut(title, " ")
	if handleID == "" {
		return false
	}
	return d.finalizeBackgroundFrame(handleID, failed)
}

// finalizeBackgroundFrame closes the pending frame a handle names, reporting
// whether one matched. The exit event and the finish notice both call it: the
// event fires when the process exits (a run steers the notice to its next turn
// boundary, so the frame used to tick on after the divider stopped counting the
// call, D859), and the notice covers a call whose event the host never saw.
func (d *EventDispatcher) finalizeBackgroundFrame(handleID string, failed bool) bool {
	for callID, component := range d.pendingTools {
		if component == nil || component.backgroundHandle != handleID {
			continue
		}
		component.FinalizeBackground(failed)
		delete(d.pendingTools, callID)
		return true
	}
	return false
}
