package interactive

import (
	"cmp"
	"context"
	"strings"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/internal/offloop"
	"github.com/dat267/pier/tui"
)

// Port of the selector wiring of src/modes/interactive/interactive-mode.ts
// (showSelector, disposeActiveSelector, the thinking/user-message/trust/tree
// selector constructors and their command handlers).
//
// Divergences: the fork/navigate/dialog collaborators are injected function
// values (D90); the extension dialogs (showExtensionSelector/Editor) are seams
// (D41).

// SelectorSession is the session surface the selector wiring needs.
type SelectorSession interface {
	ThinkingLevel() ai.ThinkingLevel
	GetAvailableThinkingLevels() []ai.ThinkingLevel
	SetThinkingLevel(level ai.ThinkingLevel, options ...coding.ModelMutationOptions)
	GetUserMessagesForForking() []coding.UserMessageFork
	NavigateTree(ctx context.Context, targetID string, options coding.NavigateTreeOptions) (*coding.NavigateTreeResult, error)
	IsStreaming() bool
	IsCompacting() bool
	Abort(ctx context.Context)
	AbortBranchSummary()
}

// SelectorSlot manages the editor-replacement selector slot (upstream
// showSelector/disposeActiveSelector).
type SelectorSlot struct {
	UI              tui.TUI
	EditorContainer *tui.Container
	Editor          tui.Component

	activeToken   *int
	activeDispose func()
	nextToken     int
}

// NewSelectorSlot creates the slot.
func NewSelectorSlot(ui tui.TUI, editorContainer *tui.Container, editor tui.Component) *SelectorSlot {
	return &SelectorSlot{UI: ui, EditorContainer: editorContainer, Editor: editor}
}

// CreatedSelector is a created selector.
type CreatedSelector struct {
	Component tui.Component
	Focus     tui.Component
	Dispose   func()
}

// DisposeActiveSelector disposes the active selector without restoring the
// editor.
func (s *SelectorSlot) DisposeActiveSelector() {
	dispose := s.activeDispose
	s.activeToken = nil
	s.activeDispose = nil
	if dispose != nil {
		dispose()
	}
}

// Show replaces the editor with a selector.
func (s *SelectorSlot) Show(create func(done func()) CreatedSelector) {
	token := s.nextToken
	s.nextToken++
	var dispose func()
	done := func() {
		if dispose != nil {
			dispose()
		}
		if s.activeToken == nil || *s.activeToken != token {
			return
		}
		s.activeToken = nil
		s.activeDispose = nil
		// The editor missed invalidations while the selector replaced it, such
		// as a theme change (pi v1.11.0 a8dce15a0 interactive-mode.ts).
		if s.Editor != nil {
			s.Editor.Invalidate()
		}
		if s.EditorContainer != nil {
			s.EditorContainer.Clear()
			if s.Editor != nil {
				s.EditorContainer.AddChild(s.Editor)
			}
		}
		if s.UI != nil && s.Editor != nil {
			s.UI.SetFocus(s.Editor)
		}
	}
	created := create(done)
	dispose = created.Dispose
	s.DisposeActiveSelector()
	s.activeToken = &token
	s.activeDispose = dispose
	if s.EditorContainer != nil {
		s.EditorContainer.Clear()
		s.EditorContainer.AddChild(created.Component)
	}
	if s.UI != nil && created.Focus != nil {
		s.UI.SetFocus(created.Focus)
	}
	if s.UI != nil {
		s.UI.RequestRender(false)
	}
}

// HasActiveSelector reports whether a selector is shown (test helper).
func (s *SelectorSlot) HasActiveSelector() bool { return s.activeToken != nil }

// ActiveSelectorComponent returns the shown component (test helper).
func (s *SelectorSlot) ActiveSelectorComponent() tui.Component {
	if s.EditorContainer == nil || len(s.EditorContainer.Children) == 0 {
		return nil
	}
	return s.EditorContainer.Children[0]
}

// SelectorForkResult is the runtime fork outcome.
type SelectorForkResult struct {
	Cancelled    bool
	SelectedText *string
}

// SelectorWiring wires the selector command handlers.
type SelectorWiring struct {
	Slot        *SelectorSlot
	Session     SelectorSession
	Settings    *coding.SettingsManager
	SessionInfo *coding.SessionManager

	// RuntimeFork forks the session at an entry (runtimeHost.fork). It reports
	// through onDone because writing the fork happens off the owner loop.
	RuntimeFork func(ctx context.Context, entryID string, atPosition bool, onDone func(*SelectorForkResult, error))
	// ShowStatus reports a status line.
	ShowStatus func(message string)
	// ShowError reports an error.
	ShowError func(message string)
	// CopyToClipboard copies text, returning (ok, message); the tree
	// selector's copy key uses it.
	CopyToClipboard func(text string) (bool, string)
	// UpdateEditorBorderColor refreshes the editor border.
	UpdateEditorBorderColor func()
	// AgentDir is the project trust store directory.
	AgentDir string
	// TerminalRows returns the terminal height.
	TerminalRows func() int
	// ShowExtensionSelector and ShowExtensionEditor are the extension dialogs
	// (seams; D41).
	ShowExtensionSelector func(ctx context.Context, title string, options []string) (string, bool)
	ShowExtensionEditor   func(ctx context.Context, title string) (string, bool)
	// ShowStatusIndicator/ShowTreeSelector are used by the tree navigation.
	ShowStatusIndicator func(kind StatusIndicatorKind)
	// RestoreQueuedMessagesToEditor restores the queue before an abort.
	RestoreQueuedMessagesToEditor func()
	// OnEditorText sets the editor text after a fork.
	OnEditorText func(text string)
	// RebuildChat re-renders the transcript after a branch navigation
	// (upstream chatContainer.clear() + renderInitialMessages()).
	RebuildChat func()
	// SetNavigatedEditorText puts a navigated point's message text in the editor
	// when the editor is empty (upstream's emptiness check lives by the editor).
	SetNavigatedEditorText func(text string)
	// FlushCompactionQueue drains queued compaction messages after a navigation
	// (upstream flushCompactionQueue({willRetry:false})).
	FlushCompactionQueue func()
	// ClearStatusIndicator tears the branch-summary indicator down when the
	// navigation finishes, however it finishes.
	ClearStatusIndicator func(kind StatusIndicatorKind)
	// AddChatSpacer separates the chat from the summary indicator the way
	// upstream's Spacer(1) does.
	AddChatSpacer func()
	// EditorEscapeHandler/SetEditorEscapeHandler save and restore the editor's
	// escape handler, so escape aborts a running branch summary.
	EditorEscapeHandler    func() func()
	SetEditorEscapeHandler func(handler func())
	// TreeQueue builds the session tree off the owner loop; TreeQueue or
	// PostToUI nil builds it synchronously (tests and embedders).
	TreeQueue *offloop.Queue
	// PostToUI delivers a built selector back to the owner loop.
	PostToUI func(func())
}

func (w *SelectorWiring) showStatus(message string) {
	if w.ShowStatus != nil {
		w.ShowStatus(message)
	}
}

func (w *SelectorWiring) showError(message string) {
	if w.ShowError != nil {
		w.ShowError(message)
	}
}

// ShowThinkingSelector opens the thinking-level selector.
func (w *SelectorWiring) ShowThinkingSelector() {
	w.Slot.Show(func(done func()) CreatedSelector {
		selectLevel := func(level ai.ThinkingLevel, persist bool) {
			w.SelectThinkingLevel(level, persist)
			done()
		}
		current := cmp.Or(w.Session.ThinkingLevel(), coding.DefaultThinkingLevel)
		defaultLevel := coding.DefaultThinkingLevel
		if w.Settings != nil {
			if value := w.Settings.GetDefaultThinkingLevel(); value != nil {
				defaultLevel = *value
			}
		}
		selector := NewThinkingSelectorComponent(current, w.Session.GetAvailableThinkingLevels(),
			func(level string) { selectLevel(level, false) },
			func() {
				done()
				if w.Slot.UI != nil {
					w.Slot.UI.RequestRender(false)
				}
			},
			func(level string) { selectLevel(level, true) },
			defaultLevel)
		return CreatedSelector{Component: selector, Focus: selector}
	})
}

// HandleThinkingCommand handles `/thinking [level]`.
func (w *SelectorWiring) HandleThinkingCommand(searchTerm string) {
	availableLevels := w.Session.GetAvailableThinkingLevels()
	if searchTerm == "" {
		w.ShowThinkingSelector()
		return
	}
	normalized := ai.JSLower(ai.JSTrim(searchTerm))
	for _, level := range availableLevels {
		if ai.JSLower(level) == normalized {
			w.SelectThinkingLevel(level, false)
			return
		}
	}
	names := make([]string, 0, len(availableLevels))
	names = append(names, availableLevels...)
	w.showError("Unknown thinking level \"" + searchTerm + "\". Available levels: " + strings.Join(names, ", ") + ".")
}

// SelectThinkingLevel sets the thinking level.
func (w *SelectorWiring) SelectThinkingLevel(level ai.ThinkingLevel, persist bool) {
	w.Session.SetThinkingLevel(level, coding.ModelMutationOptions{Persist: persist})
	if w.UpdateEditorBorderColor != nil {
		w.UpdateEditorBorderColor()
	}
	if persist {
		w.showStatus("Default thinking level: " + level)
		return
	}
	w.showStatus("Thinking level: " + level)
}

// ShowUserMessageSelector opens the fork-from-message selector.
func (w *SelectorWiring) ShowUserMessageSelector(ctx context.Context) {
	userMessages := w.Session.GetUserMessagesForForking()
	if len(userMessages) == 0 {
		w.showStatus("No messages to fork from")
		return
	}
	initialSelectedID := ""
	if len(userMessages) > 0 {
		initialSelectedID = userMessages[len(userMessages)-1].EntryID
	}
	items := make([]UserMessageItem, 0, len(userMessages))
	for _, message := range userMessages {
		items = append(items, UserMessageItem{ID: message.EntryID, Text: message.Text})
	}
	w.Slot.Show(func(done func()) CreatedSelector {
		var post func(func())
		if w.Slot.UI != nil {
			post = w.Slot.UI.Post
		}
		selector := NewUserMessageSelectorComponent(items,
			func(entryID string) {
				done()
				if w.RuntimeFork == nil {
					return
				}
				// The fork is written off the owner loop; its result arrives here.
				w.RuntimeFork(ctx, entryID, false, w.applyForkResult)
			},
			func() {
				done()
				if w.Slot.UI != nil {
					w.Slot.UI.RequestRender(false)
				}
			},
			initialSelectedID, post)
		return CreatedSelector{Component: selector, Focus: selector.GetMessageList()}
	})
}

// applyForkResult reports a completed fork on the owner loop.
func (w *SelectorWiring) applyForkResult(result *SelectorForkResult, err error) {
	if err != nil {
		w.showError(err.Error())
		return
	}
	if result != nil && result.Cancelled {
		if w.Slot.UI != nil {
			w.Slot.UI.RequestRender(false)
		}
		return
	}
	if result != nil && w.OnEditorText != nil {
		selectedText := ""
		if result.SelectedText != nil {
			selectedText = *result.SelectedText
		}
		w.OnEditorText(selectedText)
	}
	w.showStatus("Forked to new session")
}

// ShowTrustSelector opens the project trust selector.
func (w *SelectorWiring) ShowTrustSelector() {
	if w.SessionInfo == nil {
		return
	}
	cwd := w.SessionInfo.GetCwd()
	store := coding.NewProjectTrustStore(w.AgentDir)
	savedDecision, err := store.ReadEntry(cwd)
	if err != nil {
		w.showError("Could not read project trust: " + err.Error())
		return
	}
	projectTrusted := true
	if w.Settings != nil {
		projectTrusted = w.Settings.IsProjectTrusted()
	}
	w.Slot.Show(func(done func()) CreatedSelector {
		selector := NewTrustSelectorComponent(TrustSelectorOptions{
			Cwd:            cwd,
			SavedDecision:  savedDecision,
			ProjectTrusted: projectTrusted,
			OnSelect: func(selection TrustSelection) {
				if err := store.SetMany(selection.Updates); err != nil {
					w.showError("Could not save project trust: " + err.Error())
					return
				}
				done()
				state := "untrusted"
				if selection.Trusted {
					state = "trusted"
				}
				w.showStatus("Saved trust decision: " + state + ". Restart " + coding.AppName + " for this to take effect.")
			},
			OnCancel: func() {
				done()
				if w.Slot.UI != nil {
					w.Slot.UI.RequestRender(false)
				}
			},
		})
		return CreatedSelector{Component: selector, Focus: selector}
	})
}

// SessionTreeOpeningNotice is the status line /tree shows while the tree is
// being built (upstream has no equivalent: its build is synchronous).
const SessionTreeOpeningNotice = "Opening session tree…"

// ShowTreeSelector opens the session tree selector and handles navigation.
//
// Building the list decodes every entry's message, which on a long session is
// hundreds of milliseconds. The decode runs on TreeQueue when one is wired, and
// the selector is handed back with PostToUI, so the loop keeps painting; the
// synchronous path is what tests and embedders use.
func (w *SelectorWiring) ShowTreeSelector(ctx context.Context, initialSelectedID string, hasInitial bool) {
	if w.SessionInfo == nil {
		return
	}
	// Building the list decodes every entry, so the notice comes first: on a
	// long session the selector opens a moment later, and a silent /tree looks
	// like a dropped keystroke. It is cleared once the selector is on screen.
	w.showStatus(SessionTreeOpeningNotice)
	// Snapshot the session on the owner loop: the queued build must describe the
	// session /tree was issued on, not whatever the loop has switched to by the
	// time the worker runs.
	sessionInfo := w.SessionInfo
	realLeafID := sessionInfo.GetLeafID()
	terminalHeight := 40
	if w.TerminalRows != nil {
		terminalHeight = w.TerminalRows()
	}
	maxVisibleLines := max(5, terminalHeight/2)

	// The saved filter and the re-open selection are read on the owner loop with
	// the rest of the wiring, not inside the worker's build (D676).
	filterMode := FilterDefault
	if w.Settings != nil {
		if saved := w.Settings.GetTreeFilterMode(); saved != "" {
			filterMode = saved
		}
	}
	// initialSelectedID is what /tree re-opens on after a cancelled
	// summarization, so the picked entry stays selected (upstream
	// showTreeSelector(entryId)). nil falls back to the current leaf.
	var preselect *string
	if hasInitial && initialSelectedID != "" {
		preselect = &initialSelectedID
	}
	// build returns nil when the session has no entries.
	build := func() *TreeList {
		tree := sessionInfo.GetTree()
		if len(tree) == 0 {
			return nil
		}
		return NewTreeList(tree, realLeafID, maxVisibleLines, preselect, filterMode)
	}
	show := func(list *TreeList, empty bool) {
		w.showStatus("")
		w.Slot.Show(func(done func()) CreatedSelector {
			selector := NewTreeSelectorComponentWithList(list, empty,
				func(entryID string) {
					w.handleTreeSelection(ctx, done, entryID)
				},
				func() {
					done()
					if w.Slot.UI != nil {
						w.Slot.UI.RequestRender(false)
					}
				},
				TreeSelectorOptions{
					OnLabelChange: func(entryID string, label *string) {
						if _, err := w.SessionInfo.AppendLabelChange(entryID, label); err != nil {
							w.showError(err.Error())
						}
					},
				})
			selector.OnCopy = w.handleTreeCopy
			return CreatedSelector{Component: selector, Focus: selector}
		})
	}
	report := func(list *TreeList) {
		if list == nil {
			w.showStatus("No entries in session")
			return
		}
		show(list, false)
	}
	if w.TreeQueue == nil || w.PostToUI == nil {
		report(build())
		return
	}
	if !w.TreeQueue.GoLatestContext("session-tree", func(ctx context.Context) {
		list := build()
		if ctx.Err() != nil {
			return
		}
		w.PostToUI(func() {
			if ctx.Err() != nil {
				return
			}
			report(list)
		})
	}) {
		// The queue is stopped (shutdown), so the build will never run and the
		// notice would stay on screen. Clear it and say so.
		w.showStatus("")
	}
}

// handleTreeCopy copies the selected tree entry's text (upstream
// showTreeSelector selector.onCopy, pi v1.5.0 interactive-mode.ts).
func (w *SelectorWiring) handleTreeCopy(text string, hasText bool) {
	if !hasText || text == "" {
		w.showError("Selected entry has no text to copy")
		return
	}
	if w.CopyToClipboard == nil {
		w.showError("Clipboard is not available")
		return
	}
	if ok, message := w.CopyToClipboard(text); !ok {
		w.showError(message)
		return
	}
	w.showStatus("Copied selected message to clipboard")
}

// handleTreeLabelChange records a label edit on the session (upstream
// onLabelChange).
func (w *SelectorWiring) handleTreeLabelChange(entryID string, label *string) {
	if w.SessionInfo == nil {
		return
	}
	if _, err := w.SessionInfo.AppendLabelChange(entryID, label); err != nil {
		w.showError(err.Error())
	}
}

func (w *SelectorWiring) handleTreeSelection(ctx context.Context, done func(), entryID string) {
	// Selecting the leaf is a no-op only when the leaf stays the leaf: a user or
	// custom message moves it to the parent and puts its text back in the editor,
	// which is how the tree re-sends an earlier prompt
	// (interactive-mode.ts showTreeSelector, resolveTreeNavigationTarget).
	if w.SessionInfo != nil && w.SessionInfo.GetLeafID() != nil && *w.SessionInfo.GetLeafID() == entryID {
		entry := w.SessionInfo.GetEntry(entryID)
		if entry == nil || coding.TreeNavigationTarget(entry).NewLeafID == entryID {
			done()
			w.showStatus("Already at this point")
			return
		}
	}

	done() // Close the selector first.

	wantsSummary := false
	customInstructions := ""
	// The summarization dialog is part of the extension UI surface; when it is
	// not wired the port skips the prompt (equivalent to the skip-prompt
	// setting, D155).
	promptForSummary := w.ShowExtensionSelector != nil
	if w.Settings != nil && w.Settings.GetBranchSummarySkipPrompt() {
		promptForSummary = false
	}
	if promptForSummary {
		for {
			choice, ok := w.showExtensionSelector(ctx, "Summarize branch?", []string{
				"No summary", "Summarize", "Summarize with custom prompt",
			})
			if !ok {
				// Escape: re-show the tree selector with the same selection.
				w.ShowTreeSelector(ctx, entryID, true)
				return
			}
			wantsSummary = choice != "No summary"
			if choice == "Summarize with custom prompt" {
				instructions, ok := w.showExtensionEditor(ctx, "Custom summarization instructions")
				if !ok {
					continue
				}
				customInstructions = instructions
			}
			break
		}
	}

	if w.Session.IsStreaming() {
		if w.RestoreQueuedMessagesToEditor != nil {
			w.RestoreQueuedMessagesToEditor()
		}
		w.Session.Abort(ctx)
	}
	if w.Session.IsCompacting() {
		w.showError("Wait for the current compaction or tree navigation to finish before navigating the session tree.")
		return
	}

	showingSummaryIndicator := false
	restoreEscapeHandler := func() {}
	if wantsSummary {
		// Escape aborts the summary while it runs, and a spacer plus the indicator
		// say so; all of it is torn down below however the navigation ends
		// (upstream interactive-mode.ts, handleTreeSelection's try/finally).
		if w.EditorEscapeHandler != nil && w.SetEditorEscapeHandler != nil {
			previous := w.EditorEscapeHandler()
			w.SetEditorEscapeHandler(func() { w.Session.AbortBranchSummary() })
			restoreEscapeHandler = func() { w.SetEditorEscapeHandler(previous) }
		}
		if w.AddChatSpacer != nil {
			w.AddChatSpacer()
		}
		if w.ShowStatusIndicator != nil {
			w.ShowStatusIndicator(StatusBranchSummary)
		}
		showingSummaryIndicator = true
		if w.Slot.UI != nil {
			w.Slot.UI.RequestRender(false)
		}
	}
	defer func() {
		if showingSummaryIndicator && w.ClearStatusIndicator != nil {
			w.ClearStatusIndicator(StatusBranchSummary)
		}
		restoreEscapeHandler()
	}()

	result, err := w.Session.NavigateTree(ctx, entryID, coding.NavigateTreeOptions{
		Summarize: wantsSummary, CustomInstructions: customInstructions,
	})
	if err != nil {
		w.showError(err.Error())
		return
	}
	if result == nil {
		return
	}
	if result.Aborted {
		w.showStatus("Branch summarization cancelled")
		w.ShowTreeSelector(ctx, entryID, true)
		return
	}
	if result.Cancelled {
		w.showStatus("Navigation cancelled")
		return
	}

	// The leaf moved, so the screen has to follow it: upstream clears the chat
	// container and re-renders the transcript from the new context, then offers
	// the navigated point's message text and drains queued compaction messages
	// (interactive-mode.ts, handleTreeSelection). Without this the transcript on
	// screen kept describing the branch the user just left.
	if w.RebuildChat != nil {
		w.RebuildChat()
	}
	if result.EditorText != "" && w.SetNavigatedEditorText != nil {
		w.SetNavigatedEditorText(result.EditorText)
	}
	w.showStatus("Navigated to selected point")
	if w.FlushCompactionQueue != nil {
		w.FlushCompactionQueue()
	}
}

func (w *SelectorWiring) showExtensionSelector(ctx context.Context, title string, options []string) (string, bool) {
	if w.ShowExtensionSelector == nil {
		return "", false
	}
	return w.ShowExtensionSelector(ctx, title, options)
}

func (w *SelectorWiring) showExtensionEditor(ctx context.Context, title string) (string, bool) {
	if w.ShowExtensionEditor == nil {
		return "", false
	}
	return w.ShowExtensionEditor(ctx, title)
}

// newSelectorWiring assembles the SelectorWiring (port of the corresponding InteractiveMode wiring).
func newSelectorWiring(app *App) *SelectorWiring {
	return &SelectorWiring{
		Slot:                    app.slot,
		Session:                 app.session,
		Settings:                app.settings,
		SessionInfo:             app.sessionMgr,
		AgentDir:                app.options.AgentDir,
		ShowStatus:              func(message string) { app.transcript.ShowStatus(message) },
		ShowError:               func(message string) { app.showError(message) },
		CopyToClipboard:         app.copyToClipboardOffLoop,
		UpdateEditorBorderColor: func() { app.updateEditorBorderColor() },
		TreeQueue:               app.offloopGroup.Queue(),
		PostToUI:                func(fn func()) { app.ui.Post(fn) },
		TerminalRows:            func() int { return app.ui.GetTerminal().Rows() },
		ShowStatusIndicator: func(kind StatusIndicatorKind) {
			// The tree navigation is the only caller: it summarizes a branch and
			// reports that through the branch-summary indicator.
			if kind == StatusBranchSummary {
				app.uiState.ShowStatusIndicator(NewBranchSummaryStatusIndicator(app.ui))
			}
		},
		ClearStatusIndicator: func(kind StatusIndicatorKind) {
			app.uiState.ClearStatusIndicator(kind, true)
		},
		AddChatSpacer: func() { app.chat.AddChild(tui.NewSpacer(1)) },
		EditorEscapeHandler: func() func() {
			return app.defaultEditor.OnEscape
		},
		SetEditorEscapeHandler: func(handler func()) { app.defaultEditor.OnEscape = handler },
		RestoreQueuedMessagesToEditor: func() {
			text := app.defaultEditor.GetExpandedText()
			// Upstream restores without aborting here; handleTreeSelection then
			// awaits session.abort(), which does not cancel a user bash command.
			app.queue.RestoreQueuedMessagesToEditor(false, text, text != "")
		},
		OnEditorText: func(text string) { app.defaultEditor.SetText(text) },
		// After a branch navigation the transcript describes the branch that was
		// just left, so the chat is cleared and re-rendered from the new context
		// (upstream chatContainer.clear() + renderInitialMessages()).
		RebuildChat: func() {
			if app.startup != nil {
				app.startup.ClearChatAndRenderInitialMessages()
			}
		},
		SetNavigatedEditorText: func(text string) {
			// Upstream: result.editorText && !this.editor.getText().trim().
			if ai.JSTrim(app.defaultEditor.GetText()) == "" {
				app.defaultEditor.SetText(text)
			}
		},
		FlushCompactionQueue: func() {
			if queued := app.queue.FlushCompactionQueueOnLoop(false); len(queued) > 0 {
				startWork := app.events.StartWork
				startWork(func(ctx context.Context) error {
					app.queue.SendCompactionQueue(ctx, queued, false)
					return nil
				})
			}
		},
		// Forking from a message (the tree/user-message selector) goes through the
		// runtime fork, which /clone shares.
		RuntimeFork: app.forkAtEntryAsync,
	}
}
