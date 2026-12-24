package interactive

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// modelTestSession implements ModelSession.
type modelTestSession struct {
	model      *ai.Model
	runtime    ModelSelectorRuntime
	scoped     []coding.ScopedModel
	setModels  []*ai.Model
	setPersist []bool
	setErr     error
}

func (s *modelTestSession) Model() *ai.Model                   { return s.model }
func (s *modelTestSession) ModelRuntime() ModelSelectorRuntime { return s.runtime }
func (s *modelTestSession) ScopedModels() []coding.ScopedModel { return s.scoped }
func (s *modelTestSession) SetModel(_ context.Context, model *ai.Model, options coding.ModelMutationOptions) error {
	s.model = model
	s.setModels = append(s.setModels, model)
	s.setPersist = append(s.setPersist, options.Persist)
	return s.setErr
}
func (s *modelTestSession) SetScopedModels(models []coding.ScopedModel) { s.scoped = models }

// modelTestRuntime implements ModelSelectorRuntime and ModelCatalogRuntime.
type modelTestRuntime struct {
	models         []*ai.Model
	refresh        func() (ai.ModelsRefreshResult, error)
	refreshContext func(context.Context) (ai.ModelsRefreshResult, error)
}

func (r *modelTestRuntime) GetAvailableSnapshot() []*ai.Model { return r.models }
func (r *modelTestRuntime) GetModel(providerID string, modelID string) *ai.Model {
	for _, model := range r.models {
		if model.Provider == providerID && model.ID == modelID {
			return model
		}
	}
	return nil
}
func (r *modelTestRuntime) GetError() string { return "" }
func (r *modelTestRuntime) Refresh(ctx context.Context, _ *coding.ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error) {
	if r.refreshContext != nil {
		return r.refreshContext(ctx)
	}
	if r.refresh != nil {
		return r.refresh()
	}
	<-ctx.Done()
	return ai.ModelsRefreshResult{Aborted: true}, ctx.Err()
}

func newModelTestWiring(t *testing.T, runtime *modelTestRuntime) (*ModelWiring, *modelTestSession, *coding.SettingsManager) {
	t.Helper()
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	screen := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	editorContainer := &tui.Container{}
	editor := NewCustomEditor(editorTestHost{}, tui.EditorTheme{}, NewAppKeybindingsManager(nil, ""), CustomEditorOptions{})
	editorContainer.AddChild(editor)
	settings := coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{})
	session := &modelTestSession{runtime: runtime, model: &ai.Model{ID: "a", Provider: "p"}}
	wiring := &ModelWiring{
		Slot:     NewSelectorSlot(screen, editorContainer, editor),
		Settings: settings,
		Session:  session,
		UI:       screen,
	}
	return wiring, session, settings
}

// TestModelSelectorWiring covers the single-model selector.
func TestModelSelectorWiring(t *testing.T) {
	runtime := &modelTestRuntime{models: []*ai.Model{{ID: "a", Provider: "p"}, {ID: "b", Provider: "p"}}}
	wiring, session, settings := newModelTestWiring(t, runtime)
	settings.SetDefaultProvider("p")
	settings.SetDefaultModel("b")
	statuses := []string{}
	errors := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.ShowError = func(message string) { errors = append(errors, message) }
	selected := []string{}
	wiring.OnModelSelected = func(model *ai.Model) { selected = append(selected, model.ID) }
	borderUpdates := 0
	wiring.UpdateEditorBorderColor = func() { borderUpdates++ }
	providerUpdates := 0
	wiring.UpdateAvailableProviderCount = func() { providerUpdates++ }

	wiring.ShowModelSelector(context.Background(), "b")
	if !wiring.Slot.HasActiveSelector() {
		t.Fatal("model selector not shown")
	}
	selector := wiring.Slot.ActiveSelectorComponent().(*ModelSelectorComponent)
	if selector.GetDefaultModelReference() == nil || selector.GetDefaultModelReference().ID != "b" {
		t.Fatalf("default model = %+v", selector.GetDefaultModelReference())
	}

	// Selecting (non-persist) switches the model and reports the status.
	selector.SelectModel(&ai.Model{ID: "b", Provider: "p"})
	if len(session.setModels) != 1 || session.setPersist[0] {
		t.Fatalf("set models = %v persist = %v", session.setModels, session.setPersist)
	}
	if lastStatusMessage(t, statuses) != "Model: b" {
		t.Fatalf("statuses = %v", statuses)
	}
	if borderUpdates != 1 || providerUpdates != 1 || len(selected) != 1 {
		t.Fatalf("border = %d, providers = %d, selected = %v", borderUpdates, providerUpdates, selected)
	}
	if wiring.Slot.HasActiveSelector() {
		t.Fatal("selector not closed after select")
	}

	// Selecting as default persists and reports the default status.
	wiring.ShowModelSelector(context.Background(), "")
	selector = wiring.Slot.ActiveSelectorComponent().(*ModelSelectorComponent)
	selector.SelectModelAsDefault(&ai.Model{ID: "a", Provider: "p"})
	if len(session.setPersist) != 2 || !session.setPersist[1] {
		t.Fatalf("persist = %v", session.setPersist)
	}
	if lastStatusMessage(t, statuses) != "Default model: p/a" {
		t.Fatalf("statuses = %v", statuses)
	}
	if len(errors) != 0 {
		t.Fatalf("errors = %v, want none for a selection that succeeded", errors)
	}
}

// TestModelSelectorError covers the failing set-model path.
func TestModelSelectorError(t *testing.T) {
	runtime := &modelTestRuntime{models: []*ai.Model{{ID: "a", Provider: "p"}}}
	wiring, session, _ := newModelTestWiring(t, runtime)
	session.setErr = errors.New("boom")
	errorsShown := []string{}
	wiring.ShowError = func(message string) { errorsShown = append(errorsShown, message) }
	wiring.ShowModelSelector(context.Background(), "")
	selector := wiring.Slot.ActiveSelectorComponent().(*ModelSelectorComponent)
	selector.SelectModel(&ai.Model{ID: "a", Provider: "p"})
	if len(errorsShown) != 1 || errorsShown[0] != "boom" {
		t.Fatalf("errors = %v", errorsShown)
	}
	if wiring.Slot.HasActiveSelector() {
		t.Fatal("selector not closed on error")
	}
}

// TestScopedModelsWiring covers the scoped-models selector and refresh.
func TestScopedModelsWiring(t *testing.T) {
	models := []*ai.Model{{ID: "a", Provider: "p"}, {ID: "b", Provider: "p"}}
	runtime := &modelTestRuntime{models: models, refresh: func() (ai.ModelsRefreshResult, error) {
		return ai.ModelsRefreshResult{}, nil
	}}
	wiring, session, settings := newModelTestWiring(t, runtime)
	settings.SetEnabledModels([]string{"p/a"})
	statuses := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	// The selector's refresh debounce only re-arms itself, so the seam is a no-op.
	wiring.ScheduleTimer = func(int, func()) func() { return func() {} }

	wiring.ShowModelsSelector(context.Background())
	if !wiring.Slot.HasActiveSelector() {
		t.Fatal("scoped selector not shown")
	}
	selector := wiring.Slot.ActiveSelectorComponent().(*ScopedModelsSelectorComponent)
	if enabled := selector.EnabledIDs(); len(enabled.IDs) != 1 || enabled.IDs[0] != "p/a" {
		t.Fatalf("enabled = %+v", enabled)
	}
	// The refresh goroutine completes; the result is marshaled onto the UI
	// side and drains on the next render, which this test paints itself.
	waitForCondition(t, func() bool {
		wiring.UI.(*tui.MainScreen).RenderNow(true)
		return selector.RefreshStatus() == "Model catalogs refreshed."
	})

	// Persisting a subset writes the settings.
	selector.PersistEnabled(EnabledIds{IDs: []string{"p/a"}})
	if patterns := settings.GetEnabledModels(); len(patterns) != 1 || patterns[0] != "p/a" {
		t.Fatalf("patterns = %v", patterns)
	}
	if lastStatusMessage(t, statuses) != "Model selection saved to settings" {
		t.Fatalf("statuses = %v", statuses)
	}

	// Persisting "all enabled" removes the member: the pin's selector reports
	// null for it and setEnabledModels(undefined) deletes the key
	// (scoped-models-selector.ts EnabledIds = string[] | null,
	// interactive-mode.ts onPersist). Writing [] instead leaves a settings file
	// that reads like "no models enabled".
	selector.PersistEnabled(EnabledIds{All: true})
	if patterns := settings.GetEnabledModels(); patterns != nil {
		t.Fatalf("persisting all models wrote %#v, want the member removed", patterns)
	}

	// Changing the selection scopes the session.
	selector.ChangeEnabled(EnabledIds{IDs: []string{"p/a"}})
	if len(session.scoped) != 1 || session.scoped[0].Model.ID != "a" {
		t.Fatalf("scoped = %+v", session.scoped)
	}
	// All-enabled clears the scope.
	selector.ChangeEnabled(EnabledIds{IDs: []string{"p/a", "p/b"}})
	if len(session.scoped) != 0 {
		t.Fatalf("scoped = %+v", session.scoped)
	}
	// Persisting all-enabled clears the patterns.
	selector.PersistEnabled(EnabledIds{IDs: []string{"p/a", "p/b"}})
	if patterns := settings.GetEnabledModels(); len(patterns) != 0 {
		t.Fatalf("patterns = %v", patterns)
	}
}

// Reference: pi v1.10.0 (23b38e60d) interactive-mode.ts showModelsSelector
// clears the 15-second timeout in the refresh promise's `.finally` when the
// refresh settles. The port only cleared it when the selector disposed, so a
// finished refresh left the timer armed until the selector closed.
func TestScopedModelsRefreshClearsTimeoutWhenSettled(t *testing.T) {
	runtime := &modelTestRuntime{
		models:  []*ai.Model{{ID: "a", Provider: "p"}},
		refresh: func() (ai.ModelsRefreshResult, error) { return ai.ModelsRefreshResult{}, nil },
	}
	wiring, _, _ := newModelTestWiring(t, runtime)
	cancelled := 0
	wiring.ScheduleTimer = func(int, func()) func() {
		return func() { cancelled++ }
	}

	wiring.ShowModelsSelector(context.Background())
	selector := wiring.Slot.ActiveSelectorComponent().(*ScopedModelsSelectorComponent)
	waitForCondition(t, func() bool {
		wiring.UI.(*tui.MainScreen).RenderNow(true)
		return selector.RefreshStatus() == "Model catalogs refreshed."
	})
	if cancelled != 1 {
		t.Fatalf("timeout cleared %d times after the refresh settled, want 1", cancelled)
	}
}

// Reference: pi v1.10.0 (23b38e60d) interactive-mode.ts showModelsSelector's
// refresh promise `.catch` only sets the warning status and requests a render;
// it does not take a new snapshot, update the selector's models, or call
// updateSessionModels. The port handled an error in the success path and
// re-scoped the session even though the refresh failed.
func TestScopedModelsRefreshErrorLeavesSessionUnchanged(t *testing.T) {
	models := []*ai.Model{{ID: "a", Provider: "p"}, {ID: "b", Provider: "p"}}
	runtime := &modelTestRuntime{models: models, refresh: func() (ai.ModelsRefreshResult, error) {
		return ai.ModelsRefreshResult{}, errors.New("offline")
	}}
	wiring, session, settings := newModelTestWiring(t, runtime)
	settings.SetEnabledModels([]string{"p/a"})
	wiring.ScheduleTimer = func(int, func()) func() { return func() {} }

	wiring.ShowModelsSelector(context.Background())
	selector := wiring.Slot.ActiveSelectorComponent().(*ScopedModelsSelectorComponent)
	waitForCondition(t, func() bool {
		wiring.UI.(*tui.MainScreen).RenderNow(true)
		return selector.RefreshStatus() == "Could not refresh model catalogs: offline"
	})
	if len(session.scoped) != 0 {
		t.Fatalf("failed refresh changed the scoped models: %+v", session.scoped)
	}
}

// TestSessionSelectorWiring covers the resume selector.
func TestSessionSelectorWiring(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	screen := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	editorContainer := &tui.Container{}
	editor := NewCustomEditor(editorTestHost{}, tui.EditorTheme{}, NewAppKeybindingsManager(nil, ""), CustomEditorOptions{})
	editorContainer.AddChild(editor)
	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	wiring := &SessionWiring{
		Slot:        NewSelectorSlot(screen, editorContainer, editor),
		SessionInfo: manager,
		UI:          screen,
	}
	statuses := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.ClearStatusIndicator = func() {}

	resumed := []string{}
	wiring.SwitchSession = func(_ context.Context, sessionPath string, cwdOverride string, onDone func(*SessionSwitchResult, error)) {
		resumed = append(resumed, sessionPath)
		onDone(&SessionSwitchResult{}, nil)
	}
	wiring.ShowSessionSelector()
	if !wiring.Slot.HasActiveSelector() {
		t.Fatal("session selector not shown")
	}
	selector := wiring.Slot.ActiveSelectorComponent().(*SessionSelectorComponent)
	selector.GetSessionList().OnSelect("session-a")
	if len(resumed) != 1 || resumed[0] != "session-a" {
		t.Fatalf("resumed = %v", resumed)
	}
	if lastStatusMessage(t, statuses) != "Resumed session" {
		t.Fatalf("statuses = %v", statuses)
	}

	// A cancelled switch reports nothing.
	wiring.SwitchSession = func(_ context.Context, _ string, _ string, onDone func(*SessionSwitchResult, error)) {
		onDone(&SessionSwitchResult{Cancelled: true}, nil)
	}
	wiring.HandleResumeSession(context.Background(), "session-b")

	// A missing-cwd error can be resolved by prompting.
	wiring.SwitchSession = func(_ context.Context, _ string, cwdOverride string, onDone func(*SessionSwitchResult, error)) {
		if cwdOverride == "" {
			onDone(nil, &coding.MissingSessionCwdError{Issue: coding.SessionCwdIssue{
				SessionCwd: "/gone", FallbackCwd: "/here",
			}})
			return
		}
		onDone(&SessionSwitchResult{}, nil)
	}
	wiring.PromptForMissingCwd = func(_ context.Context, _ coding.SessionCwdIssue, onAnswer func(coding.MissingSessionCwdChoice)) {
		onAnswer(coding.MissingSessionCwdContinue)
	}
	wiring.HandleResumeSession(context.Background(), "session-c")
	// pi v1.5.2 (b4afdddf) interactive-mode.ts handleResumeSession names the cwd:
	// "Resumed session in ${error.issue.fallbackCwd}".
	if lastStatusMessage(t, statuses) != "Resumed session in /here" {
		t.Fatalf("statuses = %v", statuses)
	}
	// Forking into the current cwd switches to the fork and names it.
	forked := []string{}
	wiring.PromptForMissingCwd = func(_ context.Context, _ coding.SessionCwdIssue, onAnswer func(coding.MissingSessionCwdChoice)) {
		onAnswer(coding.MissingSessionCwdFork)
	}
	wiring.ForkIntoSession = func(_ context.Context, sourcePath string, cwd string, onDone func(*ForkedSessionResult, error)) {
		forked = append(forked, sourcePath+" -> "+cwd)
		onDone(&ForkedSessionResult{SessionID: "fork-1", Cwd: cwd}, nil)
	}
	wiring.HandleResumeSession(context.Background(), "session-f")
	if len(forked) != 1 || forked[0] != "session-f -> /here" {
		t.Fatalf("forked = %v", forked)
	}
	if lastStatusMessage(t, statuses) != "Forked into new session fork-1 in /here" {
		t.Fatalf("statuses = %v", statuses)
	}
	// A vetoed switch reports nothing, like upstream's fork case.
	before := len(statuses)
	wiring.ForkIntoSession = func(_ context.Context, _ string, _ string, onDone func(*ForkedSessionResult, error)) {
		onDone(&ForkedSessionResult{Cancelled: true}, nil)
	}
	wiring.HandleResumeSession(context.Background(), "session-g")
	if len(statuses) != before {
		t.Fatalf("statuses = %v", statuses)
	}
	// A fork failure is fatal with the resume prefix.
	fatalForks := 0
	wiring.HandleFatalRuntimeError = func(_ context.Context, prefix string, _ error) {
		if prefix == "Failed to resume session" {
			fatalForks++
		}
	}
	wiring.ForkIntoSession = func(_ context.Context, _ string, _ string, onDone func(*ForkedSessionResult, error)) {
		onDone(nil, errors.New("fork boom"))
	}
	wiring.HandleResumeSession(context.Background(), "session-h")
	if fatalForks != 1 {
		t.Fatalf("fatal forks = %d, want 1", fatalForks)
	}
	// Declining the prompt cancels.
	wiring.PromptForMissingCwd = func(_ context.Context, _ coding.SessionCwdIssue, onAnswer func(coding.MissingSessionCwdChoice)) {
		onAnswer(coding.MissingSessionCwdCancel)
	}
	wiring.HandleResumeSession(context.Background(), "session-d")
	if lastStatusMessage(t, statuses) != "Resume cancelled" {
		t.Fatalf("statuses = %v", statuses)
	}
	// Any other switch error is fatal (upstream handleFatalRuntimeError).
	fatal := []string{}
	wiring.HandleFatalRuntimeError = func(_ context.Context, prefix string, err error) { fatal = append(fatal, prefix) }
	wiring.SwitchSession = func(_ context.Context, _ string, _ string, onDone func(*SessionSwitchResult, error)) {
		onDone(nil, errors.New("boom"))
	}
	wiring.HandleResumeSession(context.Background(), "session-e")
	if len(fatal) != 1 || fatal[0] != "Failed to resume session" {
		t.Fatalf("fatal = %v", fatal)
	}
}

// lastStatusMessage returns the most recent status line, failing when the
// test action produced none instead of indexing an empty slice.
func lastStatusMessage(t *testing.T, statuses []string) string {
	t.Helper()
	if len(statuses) == 0 {
		t.Fatal("no status message was reported")
	}
	return statuses[len(statuses)-1]
}

// waitForCondition polls until the condition holds or the timeout elapses.
func waitForCondition(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}

// HandleModelCommand selects an exact match directly and opens the selector
// otherwise (upstream handleModelCommand + findExactModelMatch).
func TestHandleModelCommandSelectsExactMatch(t *testing.T) {
	runtime := &modelTestRuntime{
		models:  []*ai.Model{{ID: "a", Provider: "p"}, {ID: "b", Provider: "p"}},
		refresh: func() (ai.ModelsRefreshResult, error) { return ai.ModelsRefreshResult{}, nil },
	}
	wiring, session, _ := newModelTestWiring(t, runtime)
	statuses := []string{}
	wiring.ShowStatus = func(m string) { statuses = append(statuses, m) }
	selected := []string{}
	wiring.OnModelSelected = func(model *ai.Model) { selected = append(selected, model.ID) }

	if err := wiring.HandleModelCommand(context.Background(), "p/b"); err != nil {
		t.Fatal(err)
	}
	if len(session.setModels) != 1 || session.setModels[0].ID != "b" {
		t.Fatalf("setModels = %v", session.setModels)
	}
	if wiring.Slot.HasActiveSelector() {
		t.Fatal("an exact match must not open the selector")
	}
	if lastStatusMessage(t, statuses) != "Model: b" {
		t.Fatalf("statuses = %v", statuses)
	}
	if len(selected) != 1 || selected[0] != "b" {
		t.Fatalf("selected = %v", selected)
	}

	// A non-match opens the selector with the search term.
	if err := wiring.HandleModelCommand(context.Background(), "zzz"); err != nil {
		t.Fatal(err)
	}
	if !wiring.Slot.HasActiveSelector() {
		t.Fatal("a non-match should open the selector")
	}
}

// TestHandleModelCommandReportsATimeout covers the refresh that /model runs when
// no cached model matches. The refresh coordinator returns ctx.Err(), so a
// 15-second deadline arrives as "context deadline exceeded"; the reference's
// findExactModelMatch catch reports `timedOut ? "Model refresh timed out..."
// : "Could not refresh model catalogs: ..."`, and the port tested err != nil
// first with no deadline check, so the user saw the raw error text.
func TestHandleModelCommandReportsATimeout(t *testing.T) {
	var active atomic.Int32
	runtime := &modelTestRuntime{
		models: []*ai.Model{{ID: "a", Provider: "p"}},
	}
	runtime.refreshContext = func(ctx context.Context) (ai.ModelsRefreshResult, error) {
		active.Add(1)
		defer active.Add(-1)
		<-ctx.Done()
		return ai.ModelsRefreshResult{Aborted: true}, ctx.Err()
	}
	wiring, _, _ := newModelTestWiring(t, runtime)
	wiring.RefreshTimeout = 10 * time.Millisecond
	warnings := []string{}
	wiring.ShowWarning = func(message string) { warnings = append(warnings, message) }

	if err := wiring.HandleModelCommand(context.Background(), "zzz"); err != nil {
		t.Fatal(err)
	}
	// The timeout warning still opens the selector on the cached snapshot; its
	// own refresh must be cancelled so no worker outlives the test.
	wiring.Slot.DisposeActiveSelector()
	waitForCondition(t, func() bool { return active.Load() == 0 })
	if len(warnings) != 1 || warnings[0] != "Model refresh timed out; searching cached models." {
		t.Fatalf("warnings = %q, want the timeout message", warnings)
	}

	// A real failure that is not a deadline still reports the error's text.
	failing := &modelTestRuntime{
		models: []*ai.Model{{ID: "a", Provider: "p"}},
		refresh: func() (ai.ModelsRefreshResult, error) {
			return ai.ModelsRefreshResult{}, errors.New("catalog offline")
		},
	}
	failingWiring, _, _ := newModelTestWiring(t, failing)
	var got []string
	failingWiring.ShowWarning = func(message string) { got = append(got, message) }
	if err := failingWiring.HandleModelCommand(context.Background(), "zzz"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "Could not refresh model catalogs: catalog offline" {
		t.Fatalf("warnings = %q, want the error text", got)
	}
}

// D673: an aborted refresh is a timeout only when this caller's own deadline
// expired.
// Reference: pi v1.7.0 (fb0fe823) interactive-mode.ts:5516 tests
// `result.aborted && timedOut`, where `timedOut` is set only by the 15-second
// timer. The port folded `result.aborted` into `timedOut`, so a refresh aborted
// for any other reason (a parent context cancelled, or a shared in-flight
// refresh cancelled by another waiter) reported "Model refresh timed out" even
// though no deadline had passed. The reference then falls through to the
// `errors.size` branch, which reports nothing when there are no provider errors
// and the cached search simply continues.
func TestHandleModelCommandReportsOnlyItsOwnTimeout(t *testing.T) {
	// A live context, no deadline: the refresh reports an abort with no error.
	aborted := &modelTestRuntime{
		models:  []*ai.Model{{ID: "a", Provider: "p"}},
		refresh: func() (ai.ModelsRefreshResult, error) { return ai.ModelsRefreshResult{Aborted: true}, nil },
	}
	wiring, _, _ := newModelTestWiring(t, aborted)
	var warnings []string
	wiring.ShowWarning = func(message string) { warnings = append(warnings, message) }

	if err := wiring.HandleModelCommand(context.Background(), "zzz"); err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings = %q; want none, because no deadline expired", warnings)
	}

	// With provider errors it reports those, not a timeout.
	withErrors := &modelTestRuntime{
		models: []*ai.Model{{ID: "a", Provider: "p"}},
		refresh: func() (ai.ModelsRefreshResult, error) {
			return ai.ModelsRefreshResult{Aborted: true, Errors: map[string]error{"q": errors.New("offline")}}, nil
		},
	}
	errWiring, _, _ := newModelTestWiring(t, withErrors)
	var errWarnings []string
	errWiring.ShowWarning = func(message string) { errWarnings = append(errWarnings, message) }
	if err := errWiring.HandleModelCommand(context.Background(), "zzz"); err != nil {
		t.Fatal(err)
	}
	if len(errWarnings) != 1 || errWarnings[0] != "Could not refresh q; searching cached models." {
		t.Fatalf("warnings = %q; want the provider-error message", errWarnings)
	}

	// A shorter inherited deadline is the parent's cancellation, not this
	// caller's 15-second timeout: it reports the refresh error instead.
	expiredRuntime := &modelTestRuntime{
		models: []*ai.Model{{ID: "a", Provider: "p"}},
	}
	expiredWiring, _, _ := newModelTestWiring(t, expiredRuntime)
	var expiredWarnings []string
	expiredWiring.ShowWarning = func(message string) { expiredWarnings = append(expiredWarnings, message) }
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if err := expiredWiring.HandleModelCommand(expired, "zzz"); err != nil {
		t.Fatal(err)
	}
	expiredWiring.Slot.DisposeActiveSelector()
	if len(expiredWarnings) != 1 || expiredWarnings[0] != "Could not refresh model catalogs: context deadline exceeded" {
		t.Fatalf("warnings = %q; want the inherited deadline reported as an error", expiredWarnings)
	}
}

// The scoped-models refresh is given a 15s ceiling so a stalled provider
// cannot leave the selector refreshing forever; the returned function cancels
// the timer when the refresh settles first.
func TestModelScheduleTimerWiring(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	wiring := newModelWiring(app)
	if wiring.ScheduleTimer == nil {
		t.Fatal("the model wiring arms no timer, so the catalog refresh has no ceiling")
	}

	fired := make(chan struct{})
	cancel := wiring.ScheduleTimer(10, func() { close(fired) })
	select {
	case <-fired:
	case <-time.After(5 * time.Second):
		t.Fatal("the timer never fired")
	}
	cancel()

	cancelled := make(chan struct{})
	stop := wiring.ScheduleTimer(200, func() { close(cancelled) })
	stop()
	select {
	case <-cancelled:
		t.Error("a cancelled timer still fired")
	case <-time.After(400 * time.Millisecond):
	}
}
