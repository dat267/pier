package interactive

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/internal/offloop"
	"github.com/dat267/pier/tui"
)

// Port of the model/session selector wiring of
// src/modes/interactive/interactive-mode.ts (showModelSelector,
// showModelsSelector, showSessionSelector, handleResumeSession).
//
// Divergences: the runtime/session-switch collaborators are injected function
// values (D90); the refresh timeout is driven by a scheduler seam.

// ModelSession is the session surface the model selectors need.
type ModelSession interface {
	Model() *ai.Model
	ModelRuntime() ModelSelectorRuntime
	ScopedModels() []coding.ScopedModel
	SetModel(ctx context.Context, model *ai.Model, options coding.ModelMutationOptions) error
	SetScopedModels(models []coding.ScopedModel)
}

// ModelWiring builds and shows the model selectors.
type ModelWiring struct {
	Slot     *SelectorSlot
	Settings *coding.SettingsManager
	Session  ModelSession
	UI       tui.TUI

	// UpdateAvailableProviderCount refreshes the footer provider count.
	UpdateAvailableProviderCount func()
	// UpdateEditorBorderColor refreshes the editor border.
	UpdateEditorBorderColor func()
	// ShowStatus reports a status line.
	ShowStatus func(message string)
	// ShowError reports an error.
	ShowError func(message string)
	// ShowWarning reports a warning.
	ShowWarning func(message string)
	// OnModelSelected runs the post-selection hooks (subscription warning,
	// easter eggs).
	OnModelSelected func(model *ai.Model)
	// RequestRender requests a render.
	RequestRender func()
	// ScheduleTimer schedules the refresh timeout (test seam).
	ScheduleTimer func(ms int, fn func()) func()
	// RefreshTimeout overrides the 15-second /model catalog refresh ceiling
	// (test seam; zero keeps 15 seconds).
	RefreshTimeout time.Duration
}

// errModelRefreshTimeout is the cause attached to the /model refresh deadline,
// so a shorter inherited deadline is reported as an error, not as this timeout
// (D673).
var errModelRefreshTimeout = errors.New("model refresh timed out")

func (w *ModelWiring) showStatus(message string) {
	if w.ShowStatus != nil {
		w.ShowStatus(message)
	}
}

func (w *ModelWiring) showError(message string) {
	if w.ShowError != nil {
		w.ShowError(message)
	}
}

func (w *ModelWiring) showWarning(message string) {
	if w.ShowWarning != nil {
		w.ShowWarning(message)
	}
}

func (w *ModelWiring) requestRender() {
	if w.RequestRender != nil {
		w.RequestRender()
	} else if w.UI != nil {
		w.UI.RequestRender(false)
	}
}

// selectModel applies a chosen model and reports it (upstream selectModel).
func (w *ModelWiring) selectModel(ctx context.Context, model *ai.Model, persist bool) error {
	if err := w.Session.SetModel(ctx, model, coding.ModelMutationOptions{Persist: persist}); err != nil {
		return err
	}
	if w.UpdateAvailableProviderCount != nil {
		w.UpdateAvailableProviderCount()
	}
	if w.UpdateEditorBorderColor != nil {
		w.UpdateEditorBorderColor()
	}
	if persist {
		w.showStatus("Default model: " + model.Provider + "/" + model.ID)
	} else {
		w.showStatus("Model: " + model.ID)
	}
	if w.OnModelSelected != nil {
		w.OnModelSelected(model)
	}
	return nil
}

// HandleModelCommand selects an exact model match, or opens the selector with
// the search term (upstream handleModelCommand + findExactModelMatch).
func (w *ModelWiring) HandleModelCommand(ctx context.Context, searchTerm string) error {
	if searchTerm == "" {
		w.ShowModelSelector(ctx, "")
		return nil
	}
	scoped := w.Session.ScopedModels()
	cachedModels := w.Session.ModelRuntime().GetAvailableSnapshot()
	if len(scoped) > 0 {
		cachedModels = make([]*ai.Model, 0, len(scoped))
		for _, item := range scoped {
			cachedModels = append(cachedModels, item.Model)
		}
	}
	match := coding.FindExactModelReferenceMatch(searchTerm, cachedModels)
	if match == nil && len(scoped) == 0 {
		w.showStatus("Refreshing model catalogs…")
		timeout := w.RefreshTimeout
		if timeout <= 0 {
			timeout = 15 * time.Second
		}
		refreshCtx, cancel := context.WithTimeoutCause(ctx, timeout, errModelRefreshTimeout)
		result, err := RefreshModelCatalogs(refreshCtx, w.Session.ModelRuntime())
		// Snapshot the cause before cancel(): a 15-second timeout surfaces as
		// ctx.Err(), and the reference reports it as a timeout rather than as the
		// error's text (interactive-mode.ts findExactModelMatch's catch).
		//
		// Only this caller's own deadline counts as a timeout. The reference tests
		// `result.aborted && timedOut`, with `timedOut` set by its 15-second timer
		// alone; a refresh aborted for another reason (an inherited cancellation
		// or deadline, or a shared in-flight refresh cancelled by a different
		// waiter) is not a timeout, so it falls through to the provider-error
		// branch (D673).
		timedOut := errors.Is(context.Cause(refreshCtx), errModelRefreshTimeout)
		cancel()
		switch {
		case err != nil && timedOut:
			w.showWarning("Model refresh timed out; searching cached models.")
		case err != nil:
			w.showWarning("Could not refresh model catalogs: " + err.Error())
		case result.Aborted && timedOut:
			w.showWarning("Model refresh timed out; searching cached models.")
		case len(result.Errors) > 0:
			w.showWarning("Could not refresh " + strings.Join(errorProviders(result.Errors), ", ") + "; searching cached models.")
		}
		match = coding.FindExactModelReferenceMatch(searchTerm, w.Session.ModelRuntime().GetAvailableSnapshot())
	}
	if match == nil {
		w.ShowModelSelector(ctx, searchTerm)
		return nil
	}
	if err := w.selectModel(ctx, match, false); err != nil {
		w.showError(err.Error())
		return err
	}
	return nil
}

// ShowModelSelector opens the single-model selector.
func (w *ModelWiring) ShowModelSelector(ctx context.Context, initialSearchInput string) {
	w.Slot.Show(func(done func()) CreatedSelector {
		selectModel := func(model *ai.Model, persist bool) {
			if err := w.selectModel(ctx, model, persist); err != nil {
				done()
				w.showError(err.Error())
				return
			}
			done()
		}
		var defaultModel *DefaultModelReference
		if w.Settings != nil {
			provider := w.Settings.GetDefaultProvider()
			modelID := w.Settings.GetDefaultModel()
			if provider != nil && modelID != nil {
				defaultModel = &DefaultModelReference{Provider: *provider, ID: *modelID}
			}
		}
		runtime := w.Session.ModelRuntime()
		scopedItems := make([]ScopedModelItem, 0, len(w.Session.ScopedModels()))
		for _, scoped := range w.Session.ScopedModels() {
			scopedItems = append(scopedItems, ScopedModelItem{Model: scoped.Model, ThinkingLevel: scoped.ThinkingLevel})
		}
		selector := NewModelSelectorComponent(w.UI, w.UI.Post, w.Session.Model(), runtime, scopedItems,
			func(model *ai.Model) { selectModel(model, false) },
			func() {
				done()
				w.requestRender()
			},
			initialSearchInput,
			func(model *ai.Model) { selectModel(model, true) },
			defaultModel)
		return CreatedSelector{
			Component: selector, Focus: selector,
			Dispose: func() { selector.Dispose() },
		}
	})
}

// EnabledIdsFromPatterns resolves the configured model patterns.
func EnabledIdsFromPatterns(patterns []string, models []*ai.Model) *EnabledIds {
	if len(patterns) == 0 {
		return nil
	}
	resolved := coding.ResolveModelScopeFromModels(patterns, models)
	ids := make([]string, 0, len(resolved.ScopedModels))
	for _, scoped := range resolved.ScopedModels {
		ids = append(ids, scoped.Model.Provider+"/"+scoped.Model.ID)
	}
	for _, diagnostic := range resolved.Diagnostics {
		if diagnostic.Code == "no-match" && !slices.Contains(ids, diagnostic.Pattern) {
			ids = append(ids, diagnostic.Pattern)
		}
	}
	return &EnabledIds{IDs: ids}
}

// ShowModelsSelector opens the scoped-models selector with a catalog refresh.
func (w *ModelWiring) ShowModelsSelector(ctx context.Context) {
	availableModels := w.Session.ModelRuntime().GetAvailableSnapshot()
	availableModelIDs := map[string]bool{}
	for _, model := range availableModels {
		availableModelIDs[model.Provider+"/"+model.ID] = true
	}
	var configuredPatterns []string
	if w.Settings != nil {
		configuredPatterns = w.Settings.GetEnabledModels()
	}
	sessionScopedModels := w.Session.ScopedModels()

	configuredEnabledIDs := func(models []*ai.Model) *EnabledIds {
		return EnabledIdsFromPatterns(configuredPatterns, models)
	}

	var currentEnabledIds *EnabledIds
	if len(sessionScopedModels) > 0 {
		ids := make([]string, 0, len(sessionScopedModels))
		for _, scoped := range sessionScopedModels {
			ids = append(ids, scoped.Model.Provider+"/"+scoped.Model.ID)
		}
		currentEnabledIds = &EnabledIds{IDs: ids}
	} else {
		currentEnabledIds = configuredEnabledIDs(availableModels)
	}
	selectionChanged := false

	updateSessionModels := func(enabledIds *EnabledIds) {
		if enabledIds == nil {
			currentEnabledIds = nil
		} else {
			copied := EnabledIds{All: enabledIds.All, IDs: append([]string{}, enabledIds.IDs...)}
			currentEnabledIds = &copied
		}
		hasEnabledAvailable := false
		allAvailableEnabled := enabledIds != nil
		if enabledIds != nil {
			for _, id := range enabledIds.IDs {
				if availableModelIDs[id] {
					hasEnabledAvailable = true
				}
			}
			for id := range availableModelIDs {
				if !slices.Contains(enabledIds.IDs, id) {
					allAvailableEnabled = false
				}
			}
		}
		if enabledIds != nil && hasEnabledAvailable && !allAvailableEnabled {
			resolved := coding.ResolveModelScopeFromModels(enabledIds.IDs, availableModels)
			scoped := make([]coding.ScopedModel, 0, len(resolved.ScopedModels))
			for _, item := range resolved.ScopedModels {
				scoped = append(scoped, coding.ScopedModel{Model: item.Model, ThinkingLevel: item.ThinkingLevel})
			}
			w.Session.SetScopedModels(scoped)
		} else {
			w.Session.SetScopedModels(nil)
		}
		if w.UpdateAvailableProviderCount != nil {
			w.UpdateAvailableProviderCount()
		}
		w.requestRender()
	}

	w.Slot.Show(func(done func()) CreatedSelector {
		var disposed, timedOut atomic.Bool
		refreshCtx, cancel := context.WithCancel(ctx)
		var cancelTimer func()
		if w.ScheduleTimer != nil {
			cancelTimer = w.ScheduleTimer(15000, func() {
				timedOut.Store(true)
				cancel()
			})
		}

		refreshStatus := "Refreshing model catalogs…"
		selector := NewScopedModelsSelectorComponent(ModelsConfig{
			AllModels: availableModels, EnabledModelIDs: currentEnabledIds, RefreshStatus: refreshStatus,
		}, ModelsCallbacks{
			OnChange: func(enabledIds EnabledIds) {
				selectionChanged = true
				copied := enabledIds
				updateSessionModels(&copied)
			},
			OnPersist: func(enabledIds EnabledIds) {
				// All enabled is the selector's null, which the settings store as
				// a removed member, not as an empty list: the pin's selector
				// collapses a full explicit list back to null
				// (scoped-models-selector.ts EnabledIds = string[] | null).
				allEnabled := enabledIds.All
				if !allEnabled && len(enabledIds.IDs) == len(availableModels) {
					allEnabled = true
					for _, id := range enabledIds.IDs {
						if !availableModelIDs[id] {
							allEnabled = false
							break
						}
					}
				}
				if allEnabled {
					w.Settings.SetEnabledModels(nil)
				} else {
					w.Settings.SetEnabledModels(append([]string{}, enabledIds.IDs...))
				}
				w.showStatus("Model selection saved to settings")
			},
			OnCancel: func() {
				done()
				w.requestRender()
			},
		})

		go func() {
			result, err := RefreshModelCatalogs(refreshCtx, w.Session.ModelRuntime())
			// Upstream clears the timeout in the refresh promise's `.finally`.
			if cancelTimer != nil {
				cancelTimer()
			}
			if disposed.Load() {
				return
			}
			var snapshot []*ai.Model
			if err == nil {
				snapshot = w.Session.ModelRuntime().GetAvailableSnapshot()
			}
			// Mutations of the selector and the captured state are marshaled
			// onto the UI side: serialized with renders and input.
			w.UI.Post(func() {
				if disposed.Load() {
					return
				}
				if err != nil {
					// Upstream's catch handler only reports the warning; it does
					// not reload models or re-scope the session.
					message := "Could not refresh model catalogs: " + err.Error()
					if timedOut.Load() {
						message = "Model refresh timed out; showing cached models."
					}
					selector.SetRefreshStatus(message, "warning")
					w.requestRender()
					return
				}
				availableModels = snapshot
				availableModelIDs = map[string]bool{}
				for _, model := range snapshot {
					availableModelIDs[model.Provider+"/"+model.ID] = true
				}
				if !selectionChanged && len(sessionScopedModels) == 0 {
					currentEnabledIds = configuredEnabledIDs(availableModels)
					selector.UpdateModels(availableModels, currentEnabledIds)
				} else {
					selector.UpdateModels(availableModels, nil)
				}
				if currentEnabledIds != nil {
					updateSessionModels(currentEnabledIds)
				}
				switch {
				case result.Aborted && timedOut.Load():
					selector.SetRefreshStatus("Model refresh timed out; showing cached models.", "warning")
				case len(result.Errors) > 0:
					selector.SetRefreshStatus("Could not refresh "+strings.Join(errorProviders(result.Errors), ", ")+"; showing cached models.", "warning")
				default:
					selector.SetRefreshStatus("Model catalogs refreshed.", "success")
				}
				w.requestRender()
			})
		}()

		return CreatedSelector{
			Component: selector, Focus: selector,
			Dispose: func() {
				disposed.Store(true)
				if cancelTimer != nil {
					cancelTimer()
				}
				cancel()
			},
		}
	})
}

// SessionWiring builds and shows the session selector.
type SessionWiring struct {
	Slot        *SelectorSlot
	Settings    *coding.SettingsManager
	SessionInfo *coding.SessionManager
	UI          tui.TUI
	Keybindings *tui.KeybindingsManager

	// SwitchSession resumes a session (runtimeHost.switchSession). It reports
	// through onDone because the session file is read off the owner loop.
	SwitchSession func(ctx context.Context, sessionPath string, cwdOverride string, onDone func(*SessionSwitchResult, error))
	// RenameQueue/PostToUI run a rename's file work off the owner loop; nil
	// keeps it synchronous (tests and embedders).
	RenameQueue *offloop.Queue
	PostToUI    func(func())
	// PromptForMissingCwd resolves a missing-cwd error.
	PromptForMissingCwd func(ctx context.Context, issue coding.SessionCwdIssue, onAnswer func(choice coding.MissingSessionCwdChoice))
	// ForkIntoSession forks a session whose stored cwd is gone into cwd and
	// switches to the fork (upstream switchToForkedSession).
	ForkIntoSession func(ctx context.Context, sourcePath string, cwd string, onDone func(*ForkedSessionResult, error))
	// ShowStatus reports a status line.
	ShowStatus func(message string)
	// ShowError reports an error.
	ShowError func(message string)
	// HandleFatalRuntimeError reports a fatal runtime error and shuts down
	// (upstream handleFatalRuntimeError).
	HandleFatalRuntimeError func(ctx context.Context, prefix string, err error)
	// Shutdown stops the mode.
	Shutdown func()
	// RequestRender requests a render.
	RequestRender func()
	// ClearStatusIndicator clears the active indicator.
	ClearStatusIndicator func()
}

// SessionSwitchResult is the runtime session-switch outcome.
type SessionSwitchResult struct {
	Cancelled bool
}

func (w *SessionWiring) showStatus(message string) {
	if w.ShowStatus != nil {
		w.ShowStatus(message)
	}
}

func (w *SessionWiring) showError(message string) {
	if w.ShowError != nil {
		w.ShowError(message)
	}
}

func (w *SessionWiring) requestRender() {
	if w.RequestRender != nil {
		w.RequestRender()
	} else if w.UI != nil {
		w.UI.RequestRender(false)
	}
}

// ShowSessionSelector opens the resume-session selector.
func (w *SessionWiring) ShowSessionSelector() {
	// Capture listing inputs on the owner. The loaders run off-loop, where
	// they must wait for accepted renames before reading their disk snapshot.
	cwd, sessionDir := w.SessionInfo.GetCwd(), w.SessionInfo.GetSessionDir()
	usesDefaultDir := w.SessionInfo.UsesDefaultSessionDir()
	writeQueue := w.SessionInfo.GetWriteQueue()
	currentLoader := func(ctx context.Context, onProgress SessionListProgress) ([]coding.SessionInfo, error) {
		if writeQueue != nil {
			writeQueue.Flush()
		}
		return coding.ListSessionsWithProgress(ctx, cwd, sessionDir, coding.SessionListProgress(onProgress))
	}
	allLoader := func(ctx context.Context, onProgress SessionListProgress) ([]coding.SessionInfo, error) {
		if writeQueue != nil {
			writeQueue.Flush()
		}
		if usesDefaultDir {
			return coding.ListAllSessionsWithProgress(ctx, "", coding.SessionListProgress(onProgress))
		}
		return coding.ListAllSessionsWithProgress(ctx, sessionDir, coding.SessionListProgress(onProgress))
	}
	w.Slot.Show(func(done func()) CreatedSelector {
		selector := NewSessionSelectorComponent(currentLoader, allLoader,
			func(sessionPath string) {
				done()
				w.HandleResumeSession(context.Background(), sessionPath)
			},
			func() {
				done()
				w.requestRender()
			},
			func() {
				if w.Shutdown != nil {
					w.Shutdown()
				}
			},
			func() { w.requestRender() },
			SessionSelectorOptions{
				Post:                   w.Slot.UI.Post,
				RenameSession:          w.renameSessionFile,
				ShowRenameHint:         new(true),
				Keybindings:            w.Keybindings,
				CurrentSessionFilePath: w.SessionInfo.GetSessionFile(),
			})
		return CreatedSelector{Component: selector, Focus: selector}
	})
}

// renameSessionFile appends a display name. Naming the active session stays
// inline (the append goes on the session write queue); naming another session
// opens its file, which runs off the owner loop.
func (w *SessionWiring) renameSessionFile(sessionPath string, currentName string, onDone func(error)) {
	next := ai.JSTrim(currentName)
	if next == "" {
		onDone(nil)
		return
	}
	// The active manager already owns this file's leaf chain and shares the
	// write queue. Opening a second manager here would append from a snapshot
	// that can miss writes still queued on the UI's session queue.
	if w.SessionInfo != nil && w.SessionInfo.GetSessionFile() != "" &&
		coding.PathsEqual(sessionPath, w.SessionInfo.GetSessionFile()) {
		w.SessionInfo.AppendSessionInfo(next)
		onDone(nil)
		return
	}
	// The active session's write queue is loop state: capture it here, so a
	// switch before the worker runs cannot hand the opened file the replacement
	// session's queue.
	writeQueue := w.SessionInfo.GetWriteQueue()
	runSessionFileWork(w.RenameQueue, w.PostToUI, sessionFileWorkKey+":rename",
		func(context.Context) (struct{}, error) {
			manager, err := coding.OpenSession(sessionPath, "", "")
			if err != nil {
				return struct{}{}, err
			}
			manager.SetWriteQueue(writeQueue)
			manager.AppendSessionInfo(next)
			return struct{}{}, nil
		},
		func(_ struct{}, err error) { onDone(err) })
}

// HandleResumeSession switches to another session.
func (w *SessionWiring) HandleResumeSession(ctx context.Context, sessionPath string) {
	if w.ClearStatusIndicator != nil {
		w.ClearStatusIndicator()
	}
	if w.SwitchSession == nil {
		return
	}

	// resumeWith switches and, when the session's stored cwd is gone, offers to
	// continue in the fallback before trying again — upstream's awaits as a
	// callback chain.
	var resumeWith func(cwdOverride string)
	resumeWith = func(cwdOverride string) {
		w.SwitchSession(ctx, sessionPath, cwdOverride, func(result *SessionSwitchResult, err error) {
			if err == nil {
				if result != nil && result.Cancelled {
					return
				}
				if cwdOverride == "" {
					w.showStatus("Resumed session")
					return
				}
				// The cwd is named, like upstream (handleResumeSession).
				w.showStatus("Resumed session in " + cwdOverride)
				return
			}
			var cwdErr *coding.MissingSessionCwdError
			if w.PromptForMissingCwd != nil && errors.As(err, &cwdErr) {
				w.PromptForMissingCwd(ctx, cwdErr.Issue, func(choice coding.MissingSessionCwdChoice) {
					switch choice {
					case coding.MissingSessionCwdContinue:
						resumeWith(cwdErr.Issue.FallbackCwd)
					case coding.MissingSessionCwdFork:
						w.forkResumeIntoSession(ctx, sessionPath, cwdErr.Issue.FallbackCwd)
					default:
						w.showStatus("Resume cancelled")
					}
				})
				return
			}
			if w.HandleFatalRuntimeError != nil {
				w.HandleFatalRuntimeError(ctx, "Failed to resume session", err)
				return
			}
			w.showError("Failed to resume session: " + err.Error())
		})
	}
	resumeWith("")
}

// forkResumeIntoSession forks the resumed session into cwd and switches to the
// fork (upstream handleResumeSession's fork case): a vetoed switch shows
// nothing, like upstream's.
func (w *SessionWiring) forkResumeIntoSession(ctx context.Context, sourcePath string, cwd string) {
	if w.ForkIntoSession == nil {
		return
	}
	w.ForkIntoSession(ctx, sourcePath, cwd, func(forked *ForkedSessionResult, err error) {
		if err != nil {
			if w.HandleFatalRuntimeError != nil {
				w.HandleFatalRuntimeError(ctx, "Failed to resume session", err)
				return
			}
			w.showError("Failed to resume session: " + err.Error())
			return
		}
		if forked == nil || forked.Cancelled {
			return
		}
		w.showStatus(forked.Status())
	})
}

// newModelWiring assembles the ModelWiring (port of the corresponding InteractiveMode wiring).
func newModelWiring(app *App) *ModelWiring {
	return &ModelWiring{
		// The scoped-models catalog refresh gets a ceiling so a stalled provider
		// cannot leave the selector refreshing forever (upstream setTimeout).
		ScheduleTimer: func(ms int, fn func()) func() {
			timer := time.AfterFunc(time.Duration(ms)*time.Millisecond, fn)
			return func() { timer.Stop() }
		},
		Slot:                         app.slot,
		Settings:                     app.settings,
		Session:                      app.modelSession(),
		UI:                           app.ui,
		UpdateAvailableProviderCount: func() { app.startup.UpdateAvailableProviderCount() },
		UpdateEditorBorderColor:      func() { app.updateEditorBorderColor() },
		ShowStatus:                   func(message string) { app.transcript.ShowStatus(message) },
		ShowError:                    func(message string) { app.showError(message) },
		ShowWarning:                  func(message string) { app.showWarning(message) },
		OnModelSelected: func(model *ai.Model) {
			// Upstream maybeWarnAboutAnthropicSubscriptionAuth(model) on selection.
			if app.startup != nil {
				go app.startup.MaybeWarnAboutAnthropicSubscriptionAuth(context.Background(), model)
			}
			// D693: the pin dropped the daxnuts egg (v1.7.0, 1c1e9c0ef), so selecting
			// a model adds nothing to the chat.
		},
		RequestRender: func() { app.ui.RequestRender(false) },
	}
}

// newSessionWiring assembles the SessionWiring (port of the corresponding InteractiveMode wiring).
func newSessionWiring(app *App) *SessionWiring {
	return &SessionWiring{
		// The resume flow's missing-cwd prompt, same dialog as the import's.
		PromptForMissingCwd: func(ctx context.Context, issue coding.SessionCwdIssue, onAnswer func(coding.MissingSessionCwdChoice)) {
			app.askMissingSessionCwd(issue, onAnswer)
		},
		ForkIntoSession: app.forkIntoSessionAsync,
		Slot:            app.slot,
		Settings:        app.settings,
		SessionInfo:     app.sessionMgr,
		UI:              app.ui,
		Keybindings:     app.keybindings.KeybindingsManager,
		ShowStatus:      func(message string) { app.transcript.ShowStatus(message) },
		ShowError:       func(message string) { app.showError(message) },
		HandleFatalRuntimeError: func(ctx context.Context, prefix string, err error) {
			app.trust.HandleFatalRuntimeError(ctx, prefix, err)
		},
		Shutdown:             func() { app.lifecycle.Shutdown(false) },
		RequestRender:        func() { app.ui.RequestRender(false) },
		ClearStatusIndicator: func() { app.uiState.ClearStatusIndicator("", false) },
		SwitchSession:        app.switchSessionAsync,
		RenameQueue:          app.sessionQueue,
		PostToUI:             app.postToOwnerLoop}
}
