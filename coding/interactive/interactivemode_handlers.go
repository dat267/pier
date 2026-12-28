package interactive

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of the key-handler wiring and the editor submit handler of
// src/modes/interactive/interactive-mode.ts (setupKeyHandlers,
// handleStartupSubmit, setupEditorSubmitHandler).
//
// Divergences: the command handlers and the clipboard/browser helpers are
// injected as function values (D90); the extension-command branch is absent
// (D41). D155: absent collaborators are never silently nil — each seam the
// wiring needs is assigned at composition time, so a feature cannot be disabled
// by an unset function field.

// KeySession is the session surface the key handlers need.
type KeySession interface {
	IsStreaming() bool
	IsBashRunning() bool
	AbortBash()
}

// KeyWiring wires the app keybindings onto the editor.
type KeyWiring struct {
	Session  KeySession
	Editor   *CustomEditor
	Settings *coding.SettingsManager
	UI       tui.TUI
	Queue    *QueueController

	// Action handlers.
	OnClear              func()
	OnExit               func()
	OnSuspend            func()
	OnThinkingCycle      func()
	OnModelCycleForward  func()
	OnModelCycleBackward func()
	OnModelSelect        func()
	OnToolsExpand        func()
	OnThinkingToggle     func()
	OnExternalEditor     func()
	OnCopy               func()
	OnFollowUp           func()
	OnDequeue            func()
	OnSessionNew         func()
	OnSessionTree        func()
	OnSessionFork        func()
	OnSessionResume      func()
	OnPasteImage         func()

	// ShowTreeSelector and ShowUserMessageSelector are used by the double-escape
	// action.
	ShowTreeSelector        func()
	ShowUserMessageSelector func()

	// PauseLoop holds the session's loop, if one is firing, and says so. Escape
	// is the user stopping what the loop asked for, so the loop must not start
	// another run unasked (D584).
	PauseLoop func()

	lastEscapeTimeMS int64
}

// SetupKeyHandlers registers the app action handlers and the editor callbacks.
func (w *KeyWiring) SetupKeyHandlers(nowMS func() int64) {
	if w.Editor == nil {
		return
	}
	w.Editor.OnEscape = func() { w.HandleEscape(nowMS) }

	register := func(action tui.Keybinding, handler func()) {
		if handler != nil {
			w.Editor.OnAction(action, handler)
		}
	}
	register("app.clear", w.OnClear)
	register("app.exit", w.OnExit)
	register("app.suspend", w.OnSuspend)
	register("app.thinking.cycle", w.OnThinkingCycle)
	register("app.model.cycleForward", w.OnModelCycleForward)
	register("app.model.cycleBackward", w.OnModelCycleBackward)
	register("app.model.select", w.OnModelSelect)
	register("app.tools.expand", w.OnToolsExpand)
	register("app.thinking.toggle", w.OnThinkingToggle)
	register("app.editor.external", w.OnExternalEditor)
	register("app.message.copy", w.OnCopy)
	register("app.message.followUp", w.OnFollowUp)
	register("app.message.dequeue", w.OnDequeue)
	register("app.session.new", w.OnSessionNew)
	register("app.session.tree", w.OnSessionTree)
	register("app.session.fork", w.OnSessionFork)
	register("app.session.resume", w.OnSessionResume)

	if w.OnExit != nil {
		w.Editor.OnCtrlD = w.OnExit
	}
	if w.OnPasteImage != nil {
		w.Editor.OnPasteImage = w.OnPasteImage
	}
	w.Editor.OnChange = func(text string) {
		if w.Queue != nil {
			w.Queue.SetBashMode(strings.HasPrefix(ai.JSTrimLeft(text), "!"))
		}
	}
}

// HandleEscape implements the escape handler (interrupt, bash abort, bash-mode
// exit and the double-escape tree/fork action). The two branches that stop the
// agent's work also hold its loop (D584).
func (w *KeyWiring) HandleEscape(nowMS func() int64) {
	switch {
	case w.Session != nil && w.Session.IsStreaming():
		if w.Queue != nil {
			w.Queue.RestoreQueuedMessagesToEditor(true, "", false)
		}
		w.pauseLoopForEscape()
	case w.Session != nil && w.Session.IsBashRunning():
		w.Session.AbortBash()
		w.pauseLoopForEscape()
	case w.Queue != nil && w.Queue.IsBashMode():
		if w.Editor != nil {
			w.Editor.SetText("")
		}
		w.Queue.SetBashMode(false)
	case w.Editor != nil && ai.JSTrim(w.Editor.GetText()) == "":
		// An idle agent's Escape is not an interrupt, but a loop that is
		// between runs is still the thing to hold: Escape with nothing else to
		// do means "stop this".
		w.pauseLoopForEscape()
		if w.Settings == nil {
			return
		}
		action := w.Settings.GetDoubleEscapeAction()
		if action == "none" {
			return
		}
		now := time.Now().UnixMilli()
		if nowMS != nil {
			now = nowMS()
		}
		if now-w.lastEscapeTimeMS < 500 {
			if action == "tree" {
				if w.ShowTreeSelector != nil {
					w.ShowTreeSelector()
				}
			} else if w.ShowUserMessageSelector != nil {
				w.ShowUserMessageSelector()
			}
			w.lastEscapeTimeMS = 0
		} else {
			w.lastEscapeTimeMS = now
		}
	}
}

// pauseLoopForEscape holds a firing loop, which is what an Escape means when the
// user is stopping the work it asked for. A paused loop stays paused: pausing
// twice must not look like progress, and the notice would only repeat.
func (w *KeyWiring) pauseLoopForEscape() {
	if w.PauseLoop != nil {
		w.PauseLoop()
	}
}

// SubmitSession is the session surface the submit handler needs.
type SubmitSession interface {
	IsStreaming() bool
	IsCompacting() bool
	IsBashRunning() bool
	Prompt(ctx context.Context, text string, options *coding.PromptOptions) error
}

// SubmitHandlers are the slash-command handlers (injected; D90).
type SubmitHandlers struct {
	ShowSettingsSelector        func()
	ShowFeatureSettingsSelector func()
	ShowToolsSelector           func()
	ShowModelsSelector          func() error
	HandleModelCommand          func(searchTerm string) error
	HandleThinkingCommand       func(searchTerm string)
	HandleExportCommand         func(text string) error
	HandleImportCommand         func(text string) error
	HandleCopyCommand           func() error
	HandleNameCommand           func(text string)
	HandleSessionCommand        func()
	HandleChangelogCommand      func()
	HandleGoalCommand           func(args string)
	HandleLoopCommand           func(args string)
	HandleTasksCommand          func()
	HandleHotkeysCommand        func()
	ShowUserMessageSelector     func()
	HandleCloneCommand          func() error
	HandleTailCommand           func() error
	ShowTreeSelector            func()
	ShowTrustSelector           func()
	HandleLoginCommand          func(providerRef string) error
	ShowOAuthSelector           func(mode string)
	HandleClearCommand          func() error
	HandleCompactCommand        func(customInstructions string) error
	HandleReloadCommand         func() error
	HandleDebugCommand          func()
	HandleArminSaysHi           func()
	HandleDementedDelves        func()
	ShowSessionSelector         func()
	Shutdown                    func() error
	HandleBashCommand           func(command string, excludeFromContext bool) error
}

// SubmitWiring handles editor submissions.
type SubmitWiring struct {
	Editor   *CustomEditor
	Session  SubmitSession
	Settings *coding.SettingsManager
	Queue    *QueueController
	Handlers SubmitHandlers

	// OnInput receives the submitted text (nil queues into PendingUserInputs).
	OnInput func(text string)
	// PendingUserInputs collects the text when OnInput is nil.
	PendingUserInputs *[]string
	// ShowStatus reports a status line.
	ShowStatus func(message string)
	// ShowWarning reports a warning.
	ShowWarning func(message string)
	// ShowError reports an error.
	ShowError func(message string)
	// RequestRender requests a render.
	RequestRender func()

	// scheduled marks a /loop fire, which leaves the editor alone.
	scheduled bool
}

// HandleStartupSubmit shows the startup-in-progress status.
func (w *SubmitWiring) HandleStartupSubmit(text string) {
	if w.Editor != nil {
		w.Editor.SetText(text)
	}
	if w.ShowStatus != nil {
		w.ShowStatus("Startup is still in progress")
	}
}

// HandleSubmit processes one editor submission.
// HandleScheduledSubmit submits a /loop job's prompt (D537). It takes the
// same dispatch as typed input but leaves the editor alone: a fire is not the
// user's text, so it must not clear the draft they are writing or land in their
// history.
func (w *SubmitWiring) HandleScheduledSubmit(ctx context.Context, text string) {
	detached := *w
	detached.Editor = nil
	detached.scheduled = true
	detached.HandleSubmit(ctx, text)
}

func (w *SubmitWiring) HandleSubmit(ctx context.Context, text string) {
	text = ai.JSTrim(text)
	if text == "" {
		return
	}
	editor := w.Editor
	clearEditor := func() {
		if editor != nil {
			editor.SetText("")
		}
	}
	addHistory := func(value string) {
		if editor != nil {
			editor.AddToHistory(value)
		}
	}

	// Command dispatch (order matches upstream).
	switch {
	case text == "/settings":
		if w.Handlers.ShowSettingsSelector != nil {
			w.Handlers.ShowSettingsSelector()
		}
		clearEditor()
		return
	case text == "/scoped-models":
		clearEditor()
		if w.Handlers.ShowModelsSelector != nil {
			_ = w.Handlers.ShowModelsSelector()
		}
		return
	case text == "/model" || strings.HasPrefix(text, "/model "):
		searchTerm := ""
		if strings.HasPrefix(text, "/model ") {
			searchTerm = ai.JSTrim(text[len("/model "):])
		}
		clearEditor()
		if w.Handlers.HandleModelCommand != nil {
			_ = w.Handlers.HandleModelCommand(searchTerm)
		}
		return
	case text == "/thinking" || strings.HasPrefix(text, "/thinking "):
		searchTerm := ""
		if strings.HasPrefix(text, "/thinking ") {
			searchTerm = ai.JSTrim(text[len("/thinking "):])
		}
		clearEditor()
		if w.Handlers.HandleThinkingCommand != nil {
			w.Handlers.HandleThinkingCommand(searchTerm)
		}
		return
	case text == "/export" || strings.HasPrefix(text, "/export "):
		if w.Handlers.HandleExportCommand != nil {
			_ = w.Handlers.HandleExportCommand(text)
		}
		clearEditor()
		return
	case text == "/import" || strings.HasPrefix(text, "/import "):
		if w.Handlers.HandleImportCommand != nil {
			_ = w.Handlers.HandleImportCommand(text)
		}
		clearEditor()
		return
	case text == "/copy":
		if w.Handlers.HandleCopyCommand != nil {
			_ = w.Handlers.HandleCopyCommand()
		}
		clearEditor()
		return
	case text == "/name" || strings.HasPrefix(text, "/name "):
		if w.Handlers.HandleNameCommand != nil {
			w.Handlers.HandleNameCommand(text)
		}
		clearEditor()
		return
	case text == "/session":
		if w.Handlers.HandleSessionCommand != nil {
			w.Handlers.HandleSessionCommand()
		}
		clearEditor()
		return
	case text == "/changelog":
		if w.Handlers.HandleChangelogCommand != nil {
			w.Handlers.HandleChangelogCommand()
		}
		clearEditor()
		return
	case text == "/goal" || strings.HasPrefix(text, "/goal "):
		if w.Handlers.HandleGoalCommand != nil {
			w.Handlers.HandleGoalCommand(strings.TrimSpace(strings.TrimPrefix(text, "/goal")))
		}
		clearEditor()
		return
	case text == "/loop" || strings.HasPrefix(text, "/loop "):
		// A recurring or self-paced prompt for as long as the session is open.
		if w.Handlers.HandleLoopCommand != nil {
			w.Handlers.HandleLoopCommand(strings.TrimSpace(strings.TrimPrefix(text, "/loop")))
		}
		clearEditor()
		return
	case text == "/tasks":
		// D870: what the harness moved to the background is still running.
		if w.Handlers.HandleTasksCommand != nil {
			w.Handlers.HandleTasksCommand()
		}
		clearEditor()
		return
	case text == "/features":
		// D496: the pier-only feature toggles, without scanning /settings.
		if w.Handlers.ShowFeatureSettingsSelector != nil {
			w.Handlers.ShowFeatureSettingsSelector()
		}
		clearEditor()
		return
	case text == "/tools":
		// D496: the agent's tool set, toggled per tool.
		if w.Handlers.ShowToolsSelector != nil {
			w.Handlers.ShowToolsSelector()
		}
		clearEditor()
		return
	case text == "/hotkeys":
		if w.Handlers.HandleHotkeysCommand != nil {
			w.Handlers.HandleHotkeysCommand()
		}
		clearEditor()
		return
	case text == "/fork":
		if w.Handlers.ShowUserMessageSelector != nil {
			w.Handlers.ShowUserMessageSelector()
		}
		clearEditor()
		return
	case text == "/clone":
		clearEditor()
		if w.Handlers.HandleCloneCommand != nil {
			_ = w.Handlers.HandleCloneCommand()
		}
		return
	case text == "/tail":
		clearEditor()
		if w.Handlers.HandleTailCommand != nil {
			_ = w.Handlers.HandleTailCommand()
		}
		return
	case text == "/tree":
		if w.Handlers.ShowTreeSelector != nil {
			w.Handlers.ShowTreeSelector()
		}
		clearEditor()
		return
	case text == "/trust":
		if w.Handlers.ShowTrustSelector != nil {
			w.Handlers.ShowTrustSelector()
		}
		clearEditor()
		return
	case text == "/login" || strings.HasPrefix(text, "/login "):
		providerRef := ""
		if strings.HasPrefix(text, "/login ") {
			providerRef = ai.JSTrim(text[len("/login "):])
		}
		clearEditor()
		if w.Handlers.HandleLoginCommand != nil {
			_ = w.Handlers.HandleLoginCommand(providerRef)
		}
		return
	case text == "/logout":
		if w.Handlers.ShowOAuthSelector != nil {
			w.Handlers.ShowOAuthSelector("logout")
		}
		clearEditor()
		return
	case text == "/new":
		clearEditor()
		if w.Handlers.HandleClearCommand != nil {
			_ = w.Handlers.HandleClearCommand()
		}
		return
	case text == "/compact" || strings.HasPrefix(text, "/compact "):
		customInstructions := ""
		if strings.HasPrefix(text, "/compact ") {
			customInstructions = ai.JSTrim(text[len("/compact "):])
		}
		clearEditor()
		if w.Handlers.HandleCompactCommand != nil {
			_ = w.Handlers.HandleCompactCommand(customInstructions)
		}
		return
	case text == "/reload":
		clearEditor()
		if w.Handlers.HandleReloadCommand != nil {
			_ = w.Handlers.HandleReloadCommand()
		}
		return
	case text == "/debug":
		if w.Handlers.HandleDebugCommand != nil {
			w.Handlers.HandleDebugCommand()
		}
		clearEditor()
		return
	case text == "/arminsayshi":
		if w.Handlers.HandleArminSaysHi != nil {
			w.Handlers.HandleArminSaysHi()
		}
		clearEditor()
		return
	case text == "/dementedelves":
		if w.Handlers.HandleDementedDelves != nil {
			w.Handlers.HandleDementedDelves()
		}
		clearEditor()
		return
	case text == "/resume":
		if w.Handlers.ShowSessionSelector != nil {
			w.Handlers.ShowSessionSelector()
		}
		clearEditor()
		return
	case text == "/quit":
		clearEditor()
		if w.Handlers.Shutdown != nil {
			_ = w.Handlers.Shutdown()
		}
		return
	}

	// Bash commands.
	if strings.HasPrefix(text, "!") {
		isExcluded := strings.HasPrefix(text, "!!")
		command := ai.JSTrim(text[1:])
		if isExcluded {
			command = ai.JSTrim(text[2:])
		}
		if command != "" {
			if w.Session != nil && w.Session.IsBashRunning() {
				if w.ShowWarning != nil {
					// Upstream interpolates keyText("app.interrupt"), so a rebound
					// interrupt key is the one the warning names.
					w.ShowWarning("A bash command is already running. Press " + KeyText("app.interrupt") + " to cancel it first.")
				}
				if editor != nil {
					editor.SetText(text)
				}
				return
			}
			addHistory(text)
			if w.Handlers.HandleBashCommand != nil {
				_ = w.Handlers.HandleBashCommand(command, isExcluded)
			}
			if w.Queue != nil {
				w.Queue.SetBashMode(false)
			}
			return
		}
	}

	// Queue input during compaction: upstream queueCompactionMessage queues
	// the message (steer mode) for after compaction — the session rejects
	// prompts while compacting, so a raw Prompt would silently drop it.
	if w.Session != nil && w.Session.IsCompacting() {
		if w.Queue != nil {
			if w.scheduled {
				w.Queue.queueForCompaction(text, "followUp")
			} else {
				w.Queue.QueueCompactionMessage(text, "steer")
			}
			return
		}
		addHistory(text)
		clearEditor()
		_ = w.Session.Prompt(ctx, text, nil)
		return
	}

	// Streaming input steers the running turn.
	if w.Session != nil && w.Session.IsStreaming() {
		addHistory(text)
		clearEditor()
		// A /loop fire waits for the running turn (D537): a periodic prompt
		// steering into the work in progress would cut it off every interval.
		behavior := "steer"
		if w.scheduled {
			behavior = "followUp"
		}
		if err := w.Session.Prompt(ctx, text, &coding.PromptOptions{StreamingBehavior: behavior}); err != nil && w.ShowError != nil {
			// Upstream awaits the prompt without a handler, which surfaces as an
			// unhandled rejection; the port reports it, as the Alt+Enter
			// follow-up in QueueController does.
			w.ShowError(err.Error())
		}
		if w.Queue != nil {
			w.Queue.UpdatePendingMessagesDisplay()
		}
		if w.RequestRender != nil {
			w.RequestRender()
		}
		return
	}

	// Normal submission.
	if w.OnInput != nil {
		w.OnInput(text)
	} else if w.PendingUserInputs != nil {
		*w.PendingUserInputs = append(*w.PendingUserInputs, text)
	}
	addHistory(text)
}

// newKeyWiring assembles the KeyWiring (port of the corresponding InteractiveMode wiring).
func newKeyWiring(app *App) *KeyWiring {
	wiring := &KeyWiring{
		Session: app.session,
		Editor:  app.defaultEditor,
		OnPasteImage: func() {
			// Upstream handleClipboardPaste pastes copied file paths first, then a
			// clipboard image, then text. Control-character paths are rejected,
			// bash mode shell-quotes the paths, and a path gets a space next to
			// non-whitespace text. The clipboard read runs a subprocess with up to
			// a 5s timeout per paste command, so it happens off the loop and the
			// insert marshals back; the in-flight flag drops overlapping pastes
			// instead of interleaving their inserts.
			app.pasteQueue.GoCoalescedContext("paste", func(ctx context.Context) {
				if ctx.Err() != nil {
					return
				}
				fail := func(err error) {
					message := "Failed to paste from clipboard: " + err.Error()
					app.ui.Post(func() {
						if ctx.Err() != nil {
							return
						}
						app.showError(message)
					})
				}
				paths, err := app.readClipboardFilePaths(ctx)
				if err != nil {
					if ctx.Err() == nil {
						fail(err)
					}
					return
				}
				if len(paths) > 0 {
					app.ui.Post(func() {
						if ctx.Err() != nil {
							return
						}
						pasted, errMessage := app.clipboardPathPaste(paths)
						if errMessage != "" {
							app.showError("Failed to paste from clipboard: " + errMessage)
							return
						}
						app.defaultEditor.InsertTextAtCursor(pasted)
						app.ui.RequestRender(false)
					})
					return
				}
				imagePath, err := app.readClipboardImagePath(ctx)
				if err != nil {
					if ctx.Err() == nil {
						fail(err)
					}
					return
				}
				if imagePath != "" {
					app.ui.Post(func() {
						if ctx.Err() != nil {
							return
						}
						app.defaultEditor.InsertTextAtCursor(imagePath)
						app.ui.RequestRender(false)
					})
					return
				}
				text, err := readClipboardTextContext(ctx)
				if ctx.Err() != nil {
					return
				}
				if err != nil {
					fail(err)
					return
				}
				if text == "" {
					return
				}
				app.ui.Post(func() {
					if ctx.Err() != nil {
						return
					}
					app.defaultEditor.InsertTextAtCursor(text)
					app.ui.RequestRender(false)
				})
			})
		},
		Settings: app.settings,
		UI:       app.ui,
		Queue:    app.queue,
		OnExit:   func() { app.lifecycle.Shutdown(false) },
		OnSuspend: func() {
			app.lifecycle.HandleCtrlZ(func(message string) { app.transcript.ShowStatus(message) }, nil)
		},
		OnThinkingCycle:      func() { app.queue.CycleThinkingLevel() },
		OnModelCycleForward:  func() { _, _ = app.queue.CycleModel(context.Background(), "forward") },
		OnModelCycleBackward: func() { _, _ = app.queue.CycleModel(context.Background(), "backward") },
		OnModelSelect:        func() { app.models.ShowModelSelector(context.Background(), "") },
		OnToolsExpand: func() {
			expanded := app.display.ToolOutputExpanded
			app.queue.ToggleToolOutputExpansion(&expanded, func(value bool) {
				app.queue.SetToolsExpanded(value, &app.display.ToolOutputExpanded, app.uiState.BuiltInHeader, app.loadedResourcesContainer)
			})
		},
		// ctrl+shift+e: hand the prompt to $EDITOR. The editor owns the terminal
		// while it runs, so the TUI is stopped and restarted around it
		// (upstream handleOpenExternalEditor; pi v1.11.0 68caa28ec).
		OnExternalEditor: func() {
			// Upstream `editor.getExpandedText?.() ?? editor.getText()`: the
			// editor receives the expanded paste, not its marker.
			content := app.defaultEditor.GetExpandedText()
			// The fullscreen transcript dump replaces the main screen saved when
			// switching modes.
			if TuiMode(app.ui) == "fullscreen" {
				app.lifecycle.mainScreenState = nil
			}
			stopForExternalEditor(app.ui)
			result := EditInExternalEditor(ExternalEditorOptions{
				Command: app.settings.GetExternalEditorCommand(),
				Content: content,
			})
			app.ui.Start()
			if result.Status == "complete" {
				app.defaultEditor.SetText(result.Content)
			} else if result.Message != "" {
				app.transcript.ShowStatus(result.Message)
			}
			app.ui.RequestRender(true)
		},
		// app.message.copy: copy the selection or the last assistant message
		// (upstream handleCopyCommand({flashConfirmation: true, preferSelection: true})).
		OnCopy: func() { app.commands.HandleCopyCommand(true, true) },
		OnThinkingToggle: func() {
			// Pass the live display flag, not a copy: it is what the next toggle
			// reads, so a copy left it stale and the second press re-derived the
			// same state — the setting stuck after one press.
			app.queue.ToggleThinkingBlockVisibility(&app.display.HideThinkingBlock)
		},
		OnFollowUp:      func() { app.queue.HandleFollowUp(context.Background()) },
		OnDequeue:       app.queue.HandleDequeue,
		OnSessionTree:   func() { app.selectors.ShowTreeSelector(context.Background(), "", false) },
		OnSessionFork:   func() { app.selectors.ShowUserMessageSelector(context.Background()) },
		OnSessionResume: app.sessions.ShowSessionSelector,
		// Upstream binds app.session.new to handleClearCommand: the status
		// indicator is cleared and a failure is fatal, not a warning.
		OnSessionNew:            func() { app.commands.HandleClearCommand(context.Background()) },
		ShowTreeSelector:        func() { app.selectors.ShowTreeSelector(context.Background(), "", false) },
		ShowUserMessageSelector: func() { app.selectors.ShowUserMessageSelector(context.Background()) },
		// Only a firing loop is held: /loop pause on an absent or already
		// paused loop would answer "No loop is running." on every Escape
		// press, so the guard is here rather than in the command.
		PauseLoop: func() {
			if app.loopScheduler != nil && app.loopScheduler.Active() {
				app.commands.HandleLoopCommand("pause")
			}
		},
	}
	wiring.OnClear = func() { app.lifecycle.HandleCtrlC(func() { app.defaultEditor.SetText("") }) }
	return wiring
}

// newSubmitWiring assembles the SubmitWiring (port of the corresponding InteractiveMode wiring).
func newSubmitWiring(app *App) *SubmitWiring {
	return &SubmitWiring{
		Editor:        app.defaultEditor,
		Session:       app.session,
		Settings:      app.settings,
		Queue:         app.queue,
		OnInput:       app.startup.QueueUserInput,
		ShowStatus:    func(message string) { app.transcript.ShowStatus(message) },
		ShowWarning:   func(message string) { app.showWarning(message) },
		ShowError:     func(message string) { app.showError(message) },
		RequestRender: func() { app.ui.RequestRender(false) },
		Handlers: SubmitHandlers{
			ShowSettingsSelector:        app.settingsW.ShowSettingsSelector,
			ShowFeatureSettingsSelector: app.settingsW.ShowFeatureSettingsSelector,
			ShowToolsSelector:           app.settingsW.ShowToolsSelector,
			ShowModelsSelector:          func() error { app.models.ShowModelsSelector(context.Background()); return nil },
			HandleModelCommand: func(searchTerm string) error {
				return app.models.HandleModelCommand(context.Background(), searchTerm)
			},
			HandleThinkingCommand: app.selectors.HandleThinkingCommand,
			HandleExportCommand:   func(text string) error { app.commands.HandleExportCommand(context.Background(), text); return nil },
			HandleImportCommand:   func(text string) error { app.commands.HandleImportCommand(context.Background(), text); return nil },
			HandleCopyCommand:     func() error { app.commands.HandleCopyCommand(false, false); return nil },
			HandleNameCommand:     app.commands.HandleNameCommand,
			// `!command` from the editor. Upstream emits a user_bash extension event
			// first; extension mechanics are out of scope (D41), so the built-in
			// execution is the whole path. The command deliberately runs off the UI
			// loop — upstream does not await it either — and every component
			// mutation is posted back, because the renderer paints concurrently with
			// this goroutine.
			HandleBashCommand: func(command string, excludeFromContext bool) error {
				// The command belongs to the session that submitted it: a
				// switch can land before the worker starts, and
				// bindSessionManager swaps the embedded AgentSession pointer,
				// so snapshot the concrete session rather than the wrapper.
				session := app.session.AgentSession
				app.runDetached(func(ctx context.Context) error {
					// A `!` command is a manual shell tool call: it renders through
					// the shell tool's frame (D246) and joins the transcript before it
					// starts, like a model tool call.
					built := make(chan *ToolExecutionComponent, 1)
					app.ui.Post(func() {
						component := newToolFrame("bash", "user-bash-"+strconv.FormatInt(time.Now().UnixNano(), 10),
							map[string]any{"command": command}, toolFrameOptions{
								Session: app.session, Settings: app.settings, Display: app.display,
								Prep: app.transcript.MarkdownPreparation, UI: app.ui,
								Cwd: session.Sessions.GetCwd(), Manual: true,
							})
						component.MarkExecutionStarted()
						component.SetArgsComplete()
						// An initial partial result starts the elapsed label, even
						// for a command that prints nothing.
						component.UpdateResult(&SortToolResultContent{
							Content: []ToolResultContent{{Type: "text", Text: ""}},
						}, true)
						app.chat.AddChild(component)
						app.ui.RequestRender(false)
						built <- component
					})
					var component *ToolExecutionComponent
					select {
					case component = <-built:
					case <-ctx.Done():
						return ctx.Err()
					}

					accumulator := coding.NewOutputAccumulator(0, 0, "")
					result, err := session.ExecuteBash(ctx, command, func(chunk string) {
						_ = accumulator.Append([]byte(chunk))
						snapshot := accumulator.Snapshot(false)
						app.ui.Post(func() {
							component.UpdateResult(&SortToolResultContent{
								Content: []ToolResultContent{{Type: "text", Text: snapshot.Content}},
							}, true)
							app.ui.RequestRender(false)
						})
					}, &coding.ExecuteBashOptions{ExcludeFromContext: excludeFromContext})
					if err != nil {
						app.ui.Post(func() {
							component.UpdateResult(&SortToolResultContent{
								Content: []ToolResultContent{{Type: "text", Text: err.Error()}},
								IsError: true,
							}, false)
							app.showError("Bash command failed: " + err.Error())
						})
						return err
					}

					details := &coding.BashToolDetails{}
					if result.FullOutputPath != "" {
						path := result.FullOutputPath
						details.FullOutputPath = &path
					} else if result.FullOutputError != "" {
						failure := result.FullOutputError
						details.FullOutputError = &failure
					}
					isError := result.Cancelled || (result.ExitCode != nil && *result.ExitCode != 0)
					app.ui.Post(func() {
						// ExecuteBash recorded the result itself (upstream executeBash
						// calls recordBashResult), which is what puts it in the
						// transcript's replay and keeps the `!!` form out of the model's
						// context. Recording it here as well wrote every `!` run to the
						// session twice, and a reopened session rendered it twice.
						component.SetResultDuration(result.DurationMS)
						component.UpdateResult(&SortToolResultContent{
							Content: []ToolResultContent{{Type: "text", Text: result.Output}},
							Details: details,
							IsError: isError,
						}, false)
						app.ui.RequestRender(false)
					})
					return nil
				})
				return nil
			},
			HandleSessionCommand:   func() { app.commands.HandleSessionCommand(time.Now().UnixMilli()) },
			HandleChangelogCommand: app.commands.HandleChangelogCommand,
			HandleGoalCommand:      func(args string) { app.commands.HandleGoalCommand(args) },
			HandleLoopCommand: func(args string) {
				app.commands.HandleLoopCommand(args)
			},
			HandleTasksCommand:      func() { app.commands.HandleTasksCommand() },
			HandleHotkeysCommand:    app.commands.HandleHotkeysCommand,
			ShowUserMessageSelector: func() { app.selectors.ShowUserMessageSelector(context.Background()) },
			ShowTreeSelector:        func() { app.selectors.ShowTreeSelector(context.Background(), "", false) },
			ShowTrustSelector:       app.selectors.ShowTrustSelector,
			HandleLoginCommand: func(providerRef string) error {
				app.auth.HandleLoginCommand(context.Background(), providerRef)
				return nil
			},
			ShowOAuthSelector:  func(mode string) { app.auth.ShowOAuthSelector(context.Background(), mode) },
			HandleClearCommand: func() error { app.commands.HandleClearCommand(context.Background()); return nil },
			// `/clone` duplicates the session at the current position, through the
			// runtime fork (upstream handleCloneCommand).
			HandleCloneCommand: func() error {
				leafID := app.sessionMgr.GetLeafID()
				if leafID == nil || *leafID == "" {
					app.transcript.ShowStatus("Nothing to clone yet")
					return nil
				}
				// The fork is written off the owner loop; the outcome is applied
				// when it lands.
				app.forkAtEntryAsync(context.Background(), *leafID, true, func(result *SelectorForkResult, err error) {
					if err != nil {
						app.showError(err.Error())
						return
					}
					if result != nil && result.Cancelled {
						app.ui.RequestRender(false)
						return
					}
					app.transcript.ShowStatus("Cloned to new session")
				})
				return nil
			},
			// `/tail` starts a new session from the live context (D378).
			HandleTailCommand: func() error {
				app.tailSessionAsync(context.Background(), func(result *SessionSwitchResult, err error) {
					if err != nil {
						app.showError(err.Error())
						return
					}
					if result != nil && result.Cancelled {
						app.ui.RequestRender(false)
						return
					}
					app.transcript.ShowStatus("Started a new session from the live context · /resume for the previous one")
				})
				return nil
			},
			HandleCompactCommand: func(instructions string) error {
				// The indicator is UI state (loop side); the compaction itself
				// only emits session events. It runs detached, not through
				// RunWork's single slot: upstream session.compact() aborts the
				// active run and compacts immediately, while a queued work item
				// would leave a mid-run /compact inert until the turn finished
				// on its own.
				app.commands.ClearCompactionStatus()
				// As with `!`, resolve the command session on the loop: the
				// worker must compact the session the command was submitted
				// for, and bindSessionManager rewrites the wiring on a switch.
				session := app.commands.Session
				app.runDetached(func(ctx context.Context) error {
					_ = session.CompactSession(ctx, instructions)
					return nil
				})
				return nil
			},
			HandleReloadCommand:  func() error { app.commands.HandleReloadCommand(); return nil },
			HandleDebugCommand:   app.runDebugCommand,
			HandleArminSaysHi:    func() { app.commands.HandleArminSaysHi(app.ui, time.Now().UnixNano()) },
			HandleDementedDelves: app.commands.HandleDementedDelves,
			ShowSessionSelector:  app.sessions.ShowSessionSelector,
			Shutdown:             func() error { app.lifecycle.Shutdown(false); return nil },
		},
	}
}
