package interactive

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// ctrl+g hands the prompt to $EDITOR and takes the result back: the editor owns
// the terminal while it runs, so the TUI is stopped and restarted around it
// (upstream handleOpenExternalEditor). The runner is stubbed — the real one would
// launch the developer's editor on a temp file (see stubExternalEditorRunner).
func TestExternalEditorWiring(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	// The handler resolves the command from the environment, so the stub can
	// assert which one reached the editor; VISUAL wins over EDITOR.
	t.Setenv("VISUAL", "visual-editor")
	t.Setenv("EDITOR", "env-editor")
	app.defaultEditor.SetText("the original prompt")

	commandLine := ""
	handedOver := ""
	stubExternalEditorRunner(t, func(command *exec.Cmd) error {
		commandLine = strings.Join(command.Args, " ")
		path := command.Args[len(command.Args)-1]
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		handedOver = string(data)
		return os.WriteFile(path, []byte("edited in the editor"), 0o644)
	})

	newKeyWiring(app).OnExternalEditor()

	if got := app.defaultEditor.GetText(); got != "edited in the editor" {
		t.Errorf("editor text = %q, want the edited content", got)
	}
	if handedOver != "the original prompt" {
		t.Errorf("editor received %q, want the prompt text", handedOver)
	}
	if !strings.Contains(commandLine, "visual-editor") {
		t.Errorf("editor command = %q, want the $VISUAL command", commandLine)
	}
}

// The login refresh is given a ceiling so a stalled provider cannot hang the
// flow; the returned function cancels it when the refresh finishes first.
func TestAuthScheduleTimerWiring(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	wiring := newAuthWiring(app)
	if wiring.ScheduleTimer == nil {
		t.Fatal("the auth wiring arms no timer, so the refresh has no ceiling")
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

// A tree label edit is recorded on the session, which is what makes it survive a
// reload and show up in the tree. This covers the handler; that the selector is
// given it (TreeSelectorOptions.OnLabelChange) is the one-line hookup beside it.
func TestTreeLabelChangeWiring(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	app.sessionMgr.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "a message to label"}})
	entries := app.sessionMgr.GetEntries()
	if len(entries) == 0 {
		t.Fatal("no entries")
	}
	entryID := entries[len(entries)-1].ID

	label := "the label"
	newSelectorWiring(app).handleTreeLabelChange(entryID, &label)

	if got := app.sessionMgr.GetLabel(entryID); got != label {
		t.Errorf("label = %q, want %q", got, label)
	}

	// Removing it is recorded too.
	newSelectorWiring(app).handleTreeLabelChange(entryID, nil)
	if got := app.sessionMgr.GetLabel(entryID); got != "" {
		t.Errorf("label after removal = %q, want it cleared", got)
	}
}

// The scrollbar row's side effect reaches the live transcript scroll view.
func TestFullscreenScrollbarWiring(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	app.Init(context.Background())

	wiring := newSettingsWiring(app)
	if wiring.ApplyFullscreenScrollbarSetting == nil {
		t.Fatal("the settings wiring cannot apply the scrollbar setting")
	}
	app.settings.SetFullscreenScrollbar("hidden")
	wiring.ApplyFullscreenScrollbarSetting()
	if got := app.transcriptScrollView.Scrollbar(); got != tui.ScrollbarHidden {
		t.Fatalf("transcript scrollbar = %q, want %q", got, tui.ScrollbarHidden)
	}
}

// selectorIn returns the dialog currently shown.
func selectorIn(t *testing.T, app *App) *ExtensionSelectorComponent {
	t.Helper()
	component := app.slot.ActiveSelectorComponent()
	selector, ok := component.(*ExtensionSelectorComponent)
	if !ok {
		t.Fatalf("dialog = %T, want the extension selector", component)
	}
	return selector
}

// The native dialogs the confirm seams use (upstream reaches the same steps
// through its extension UI).
func TestAppConfirmDialogs(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	t.Run("confirm yes", func(t *testing.T) {
		var answer bool
		answered := false
		app.askConfirm("Title", "Message", func(confirmed bool) { answer, answered = confirmed, true })
		selectorIn(t, app).HandleInput("\r")
		if !answered || !answer {
			t.Errorf("answered=%v answer=%v", answered, answer)
		}
		if app.slot.HasActiveSelector() {
			t.Error("the dialog stayed up after an answer")
		}
	})

	t.Run("confirm no", func(t *testing.T) {
		var answer bool
		app.askConfirm("Title", "Message", func(confirmed bool) { answer = confirmed })
		selector := selectorIn(t, app)
		selector.HandleInput("\x1b[B") // move to No
		selector.HandleInput("\r")
		if answer {
			t.Error("No was reported as yes")
		}
	})

	t.Run("dismissal means no", func(t *testing.T) {
		answered := false
		answer := true
		app.askConfirm("Title", "Message", func(confirmed bool) { answer, answered = confirmed, true })
		selectorIn(t, app).HandleInput("\x1b")
		if !answered || answer {
			t.Errorf("answered=%v answer=%v, want a reported no", answered, answer)
		}
	})

	t.Run("missing cwd continue", func(t *testing.T) {
		issue := coding.SessionCwdIssue{SessionCwd: "/gone", FallbackCwd: "/fallback"}
		var choice coding.MissingSessionCwdChoice = -1
		app.askMissingSessionCwd(issue, func(answer coding.MissingSessionCwdChoice) { choice = answer })
		selectorIn(t, app).HandleInput("\r")
		if choice != coding.MissingSessionCwdContinue {
			t.Errorf("choice = %v, want continue", choice)
		}
	})

	t.Run("missing cwd fork", func(t *testing.T) {
		issue := coding.SessionCwdIssue{SessionCwd: "/gone", FallbackCwd: "/fallback"}
		var choice coding.MissingSessionCwdChoice = -1
		app.askMissingSessionCwd(issue, func(answer coding.MissingSessionCwdChoice) { choice = answer })
		selector := selectorIn(t, app)
		selector.HandleInput("\x1b[B") // move to Fork
		selector.HandleInput("\r")
		if choice != coding.MissingSessionCwdFork {
			t.Errorf("choice = %v, want fork", choice)
		}
	})

	t.Run("missing cwd cancel", func(t *testing.T) {
		issue := coding.SessionCwdIssue{SessionCwd: "/gone", FallbackCwd: "/fallback"}
		var choice coding.MissingSessionCwdChoice = -1
		app.askMissingSessionCwd(issue, func(answer coding.MissingSessionCwdChoice) { choice = answer })
		selector := selectorIn(t, app)
		selector.HandleInput("\x1b[B") // move to Fork
		selector.HandleInput("\x1b[B") // move to Cancel
		selector.HandleInput("\r")
		if choice != coding.MissingSessionCwdCancel {
			t.Errorf("choice = %v, want cancel", choice)
		}
	})

	// Dismissing the dialog takes the same path as choosing Cancel: upstream's
	// switch has `case undefined:` -> "Resume cancelled", so no answer is a
	// cancellation and never a resume (interactive-mode.ts:6061-6063). A label
	// that matched nothing can only be this dismissal, because every option
	// label is a non-empty sprintf of the fallback path.
	t.Run("missing cwd dismissal cancels", func(t *testing.T) {
		issue := coding.SessionCwdIssue{SessionCwd: "/gone", FallbackCwd: "/fallback"}
		var choice coding.MissingSessionCwdChoice = -1
		answered := false
		app.askMissingSessionCwd(issue, func(answer coding.MissingSessionCwdChoice) { choice, answered = answer, true })
		selectorIn(t, app).HandleInput("\x1b")
		if !answered || choice != coding.MissingSessionCwdCancel {
			t.Errorf("answered=%v choice=%v, want a reported cancel", answered, choice)
		}
		if app.slot.HasActiveSelector() {
			t.Error("the dialog stayed up after a dismissal")
		}
	})
}

// Turning clear-on-shrink off drops the status container's idle line, unless an
// indicator is active (upstream clears it only when nothing is showing).
func TestClearStatusContainerIfIdleWiring(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	idle := &IdleStatus{}
	app.uiState.StatusContainer.AddChild(idle)
	callbacks := newSettingsWiring(app).BuildSettingsCallbacks(func() {}, func() {})
	callbacks.OnClearOnShrinkChange(false)
	if got := len(app.uiState.StatusContainer.Children); got != 0 {
		t.Errorf("status container still holds %d children", got)
	}

	// With an indicator up, the container is left alone.
	app.uiState.StatusContainer.AddChild(idle)
	indicator := NewWorkingStatusIndicator(app.uiState.UI, "Working...", nil, nil)
	app.uiState.ActiveStatusIndicator = indicator
	app.uiState.ClearStatusContainerIfIdle()
	if got := len(app.uiState.StatusContainer.Children); got != 1 {
		t.Errorf("status container lost its children while an indicator was active (%d)", got)
	}
	app.uiState.ActiveStatusIndicator = nil
	indicator.Dispose()
}

// ctrl+g failure must be visible, like upstream's showStatus(result.message);
// the port silently kept the prompt before this check.
func TestExternalEditorFailureShowsStatus(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	t.Setenv("VISUAL", "visual-editor")
	app.defaultEditor.SetText("the original prompt")
	stubExternalEditorRunner(t, func(*exec.Cmd) error { return errors.New("editor failed") })

	newKeyWiring(app).OnExternalEditor()

	if got := app.defaultEditor.GetText(); got != "the original prompt" {
		t.Fatalf("editor text = %q; a failed editor must not change it", got)
	}
	if !strings.Contains(app.transcript.lastStatusMessage, "Failed to launch external editor: visual-editor") {
		t.Fatalf("status = %q; want the launch failure", app.transcript.lastStatusMessage)
	}
}

// Reference: pi v1.11.0 (68caa28ec) interactive-mode.ts handleOpenExternalEditor
// in fullscreen mode: the full transcript is dumped before the editor starts and
// the stale main-screen render state is dropped so returning to fullscreen
// resumes with the edited prompt and only the terminal-height scrollback.
func TestExternalEditorFullscreenPrintsTranscriptAndClearsState(t *testing.T) {
	terminal := &recordingTerminal{fakeRendererTerminal: &fakeRendererTerminal{width: 70, height: 10}}
	app, cleanup := newTestAppConfigured(t, false, func(_ *coding.SettingsManager, options *AppOptions) {
		options.TuiMode = "fullscreen"
		options.Terminal = terminal
	})
	defer cleanup()
	defer app.ui.Stop(tui.TuiStopOptions{PreserveScreen: true})
	t.Setenv("VISUAL", "visual-editor")
	app.Init(context.Background())

	messages := make([]string, 30)
	for i := range messages {
		messages[i] = "message " + strconv.Itoa(i) + strings.Repeat(" ", 50)
	}
	app.chat.AddChild(tui.NewText(strings.Join(messages, "\n"), 0, 0, nil))
	app.defaultEditor.SetText("the original prompt")
	app.ui.Start()
	app.ui.RenderNow(true)
	app.lifecycle.mainScreenState = &tui.MainScreenRenderState{PreviousLines: []string{"stale"}}

	terminal.mu.Lock()
	terminal.writes = nil
	terminal.mu.Unlock()

	beforeLaunch := ""
	stubExternalEditorRunner(t, func(command *exec.Cmd) error {
		beforeLaunch = terminal.joinedWrites()
		return os.WriteFile(command.Args[len(command.Args)-1], []byte("edited in the editor"), 0o644)
	})
	app.key.OnExternalEditor()

	for _, message := range messages {
		if !strings.Contains(beforeLaunch, message) {
			t.Fatalf("full transcript missing %q before the editor started", message)
		}
	}
	if app.lifecycle.mainScreenState != nil {
		t.Fatal("fullscreen launch kept the stale main-screen render state")
	}
	if got := app.defaultEditor.GetText(); got != "edited in the editor" {
		t.Fatalf("editor text = %q, want the edited prompt", got)
	}
	app.ui.RenderNow(false)
	if !terminal.hasWrite("edited in the editor") {
		t.Fatal("resumed fullscreen did not paint the edited prompt")
	}
}
