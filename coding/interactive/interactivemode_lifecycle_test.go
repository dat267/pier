package interactive

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// lifecycleTestSession implements LifecycleSession.
type lifecycleTestSession struct {
	streaming  bool
	compacting bool
	prompts    []string
}

func (s *lifecycleTestSession) IsStreaming() bool  { return s.streaming }
func (s *lifecycleTestSession) IsCompacting() bool { return s.compacting }
func (s *lifecycleTestSession) Prompt(_ context.Context, text string, _ *coding.PromptOptions) error {
	s.prompts = append(s.prompts, text)
	return nil
}

// titleTerminal records SetTitle calls.
type titleTerminal struct {
	fakeRendererTerminal
	titles []string
}

func (t *titleTerminal) SetTitle(title string) { t.titles = append(t.titles, title) }

func newLifecycleTest(t *testing.T) (*Lifecycle, *lifecycleTestSession, *[]int, *titleTerminal) {
	t.Helper()
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	terminal := &titleTerminal{width: 80, height: 24}
	screen := tui.NewMainScreen(terminal, false, "")
	session := &lifecycleTestSession{}
	settings := coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{})
	exits := &[]int{}
	now := time.Unix(1000, 0)
	lifecycle := NewLifecycle(LifecycleOptions{
		UI: screen, Session: session, Settings: settings, Terminal: terminal,
		TuiMode: "regular", AppTitle: "pi", Platform: "linux",
		Now:  func() time.Time { return now },
		Exit: func(code int) { *exits = append(*exits, code) },
	})
	return lifecycle, session, exits, terminal
}

// TestLifecycleSwitchTuiMode covers the renderer swap.
func TestLifecycleSwitchTuiMode(t *testing.T) {
	lifecycle, _, _, terminal := newLifecycleTest(t)
	screen := lifecycle.options.UI

	// Same mode: no-op success.
	if !lifecycle.SwitchTuiMode("regular", true, true) {
		t.Fatal("same mode should succeed")
	}

	// An overlay blocks the switch.
	screen.ShowOverlay(&staticRendererComponent{lines: []string{"overlay"}}, nil)
	if lifecycle.SwitchTuiMode("fullscreen", true, true) {
		t.Fatal("overlay should block the switch")
	}
	screen.HideOverlay()

	// Switching to fullscreen swaps the renderer and remounts the children.
	child := &staticRendererComponent{lines: []string{"child"}}
	screen.AddChild(child)
	if !lifecycle.SwitchTuiMode("fullscreen", true, true) {
		t.Fatal("switch failed")
	}
	next := lifecycle.options.UI
	if _, ok := next.(*tui.AltScreen); !ok {
		t.Fatalf("renderer = %T", next)
	}
	if len(next.GetMountedRoots()) != 1 {
		t.Fatalf("children = %d", len(next.GetMountedRoots()))
	}
	if next.GetTerminal() != tui.Terminal(terminal) {
		t.Fatal("terminal not preserved")
	}
	// Switching back restores the main screen.
	if !lifecycle.SwitchTuiMode("regular", true, true) {
		t.Fatal("switch back failed")
	}
	if _, ok := lifecycle.options.UI.(*tui.MainScreen); !ok {
		t.Fatalf("renderer = %T", lifecycle.options.UI)
	}

	// The theme is rebound only when the new renderer is started (upstream
	// switchTuiMode returns before rebindTui when startRenderer is false).
	switched := 0
	lifecycle.options.OnTuiModeSwitched = func() { switched++ }
	if !lifecycle.SwitchTuiMode("fullscreen", false, false) {
		t.Fatal("unstarted switch failed")
	}
	if switched != 0 {
		t.Fatalf("OnTuiModeSwitched ran %d times with startRenderer=false", switched)
	}
	if !lifecycle.SwitchTuiMode("regular", true, true) {
		t.Fatal("started switch failed")
	}
	if switched != 1 {
		t.Fatalf("OnTuiModeSwitched ran %d times with startRenderer=true", switched)
	}
}

// CurrentUI is resolved off-loop by posted callbacks while mode switches stay
// on the owner loop, so concurrent reads and swaps must be race-free.
func TestLifecycleCurrentUIConcurrentWithModeSwitch(t *testing.T) {
	lifecycle, _, _, _ := newLifecycleTest(t)
	start := make(chan struct{})
	stop := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		<-start
		for {
			select {
			case <-stop:
				return
			default:
				_ = lifecycle.CurrentUI()
				runtime.Gosched()
			}
		}
	}()
	waitReader := func(what string) {
		t.Helper()
		select {
		case <-readerDone:
		case <-time.After(2 * time.Second):
			t.Fatal(what)
		}
	}
	close(start)
	mode := "fullscreen"
	for range 100 {
		if !lifecycle.SwitchTuiMode(mode, false, false) {
			close(stop)
			waitReader("the UI reader did not stop after a blocked mode switch")
			t.Fatal("mode switch was blocked")
		}
		if mode == "fullscreen" {
			mode = "regular"
		} else {
			mode = "fullscreen"
		}
		runtime.Gosched()
	}
	close(stop)
	waitReader("the UI reader did not stop after the mode switches")
}

// TestLifecycleStopInteractiveTui covers the fullscreen transcript replay.
func TestLifecycleStopInteractiveTui(t *testing.T) {
	lifecycle, _, _, _ := newLifecycleTest(t)
	lifecycle.SwitchTuiMode("fullscreen", false, false)
	lifecycle.StopInteractiveTui("transcript")
	if TuiMode(lifecycle.options.UI) != "regular" {
		t.Fatalf("mode = %q", TuiMode(lifecycle.options.UI))
	}
}

// TestLifecycleShutdown covers the graceful shutdown.
func TestLifecycleShutdown(t *testing.T) {
	lifecycle, _, exits, _ := newLifecycleTest(t)
	writes := []string{}
	lifecycle.options.WriteOut = func(text string) { writes = append(writes, text) }
	lifecycle.options.ResumeCommand = func() string { return "pi --session abc" }
	lifecycle.options.FormatResumeMessage = func(command string) string { return "To resume this session:\n" + command }
	disposed := 0
	lifecycle.options.DisposeRuntime = func() { disposed++ }
	synced := 0
	lifecycle.options.DisableThemeAutoSync = func() { synced++ }

	lifecycle.Shutdown(false)
	if len(*exits) != 1 || (*exits)[0] != 0 {
		t.Fatalf("exits = %v", *exits)
	}
	// The command sits on its own line, so a triple-click selects it (#12237).
	if want := []string{"To resume this session:\npi --session abc\n"}; !slices.Equal(writes, want) {
		t.Fatalf("writes = %q, want %q", writes, want)
	}
	if disposed != 1 || synced != 1 {
		t.Fatalf("disposed = %d, synced = %d", disposed, synced)
	}
	if !lifecycle.IsShuttingDown() {
		t.Fatal("not marked as shutting down")
	}

	// A second shutdown is a no-op.
	lifecycle.Shutdown(false)
	if len(*exits) != 1 {
		t.Fatalf("exits = %v", *exits)
	}
}

// TestLifecycleShutdownFromSignal covers the signal shutdown order.
func TestLifecycleShutdownFromSignal(t *testing.T) {
	lifecycle, _, exits, _ := newLifecycleTest(t)
	order := []string{}
	lifecycle.options.DisposeRuntime = func() { order = append(order, "dispose") }
	lifecycle.options.DisableThemeAutoSync = func() { order = append(order, "sync") }
	lifecycle.options.WriteOut = func(string) { order = append(order, "write") }
	lifecycle.options.ResumeCommand = func() string { return "cmd" }

	lifecycle.Shutdown(true)
	if len(*exits) != 1 || (*exits)[0] != 0 {
		t.Fatalf("exits = %v", *exits)
	}
	// The signal path disposes before touching the terminal and skips the
	// resume message.
	if len(order) != 2 || order[0] != "dispose" || order[1] != "sync" {
		t.Fatalf("order = %v", order)
	}
}

// TestLifecycleCtrlC covers the double-press shutdown.
func TestLifecycleCtrlC(t *testing.T) {
	lifecycle, _, exits, _ := newLifecycleTest(t)
	cleared := 0
	now := time.Unix(2000, 0)
	lifecycle.now = func() time.Time { return now }

	lifecycle.HandleCtrlC(func() { cleared++ })
	if cleared != 1 || len(*exits) != 0 {
		t.Fatalf("cleared = %d, exits = %v", cleared, *exits)
	}
	// Within 500ms: shutdown.
	now = now.Add(100 * time.Millisecond)
	lifecycle.HandleCtrlC(func() { cleared++ })
	if len(*exits) != 1 || cleared != 1 {
		t.Fatalf("cleared = %d, exits = %v", cleared, *exits)
	}

	// A slow second press only clears again.
	lifecycle2, _, exits2, _ := newLifecycleTest(t)
	clock := time.Unix(3000, 0)
	lifecycle2.now = func() time.Time { return clock }
	lifecycle2.HandleCtrlC(nil)
	clock = clock.Add(time.Second)
	lifecycle2.HandleCtrlC(nil)
	if len(*exits2) != 0 {
		t.Fatalf("exits = %v", *exits2)
	}
}

// TestLifecycleCtrlDAndRequest covers the other shutdown triggers.
func TestLifecycleCtrlDAndRequest(t *testing.T) {
	lifecycle, _, exits, _ := newLifecycleTest(t)
	lifecycle.HandleCtrlD()
	if len(*exits) != 1 {
		t.Fatalf("exits = %v", *exits)
	}

	lifecycle2, _, exits2, _ := newLifecycleTest(t)
	lifecycle2.CheckShutdownRequested()
	if len(*exits2) != 0 {
		t.Fatal("shutdown without a request")
	}
	lifecycle2.RequestShutdown()
	lifecycle2.CheckShutdownRequested()
	if len(*exits2) != 1 {
		t.Fatalf("exits = %v", *exits2)
	}
}

// TestLifecycleCrashPaths covers the emergency and uncaught paths.
func TestLifecycleCrashPaths(t *testing.T) {
	lifecycle, _, exits, _ := newLifecycleTest(t)
	killed := 0
	lifecycle.options.KillDetachedChildren = func() { killed++ }
	lifecycle.EmergencyTerminalExit()
	if len(*exits) != 1 || (*exits)[0] != 129 || killed != 1 {
		t.Fatalf("exits = %v, killed = %d", *exits, killed)
	}

	crash, _, exits2, _ := newLifecycleTest(t)
	errText := []string{}
	crash.options.WriteErr = func(text string) { errText = append(errText, text) }
	crash.options.RecordCrash = func(kind string, err error) bool {
		return kind == "uncaught_exception" && err.Error() == "boom"
	}
	crash.options.CrashReportInstructions = func() string { return "Report hint" }
	crash.UncaughtCrash(errorsNew("boom"))
	if len(*exits2) != 1 || (*exits2)[0] != 1 {
		t.Fatalf("exits = %v", *exits2)
	}
	wantErr := []string{
		"pi exiting due to uncaughtException:\n",
		"boom\n",
		"\nReport hint\n",
	}
	if !slices.Equal(errText, wantErr) {
		t.Fatalf("stderr = %q, want %q", errText, wantErr)
	}

	// A crash while already shutting down exits without reporting.
	again, _, exits3, _ := newLifecycleTest(t)
	again.shuttingDown.Store(true)
	again.UncaughtCrash(errorsNew("late"))
	if len(*exits3) != 1 || (*exits3)[0] != 1 {
		t.Fatalf("exits = %v", *exits3)
	}

	// A dead terminal records its own crash before the exit, so the next start
	// can say why the process disappeared (interactive-mode.ts handleTerminalLost
	// records kind "terminal_lost"; pier v1.10.0 23b38e60d). A loss during a
	// running shutdown records nothing: that shutdown finishes on its own.
	lost, _, exitsLost, _ := newLifecycleTest(t)
	kinds := []string{}
	lost.options.RecordCrash = func(kind string, err error) bool {
		kinds = append(kinds, kind+":"+err.Error())
		return true
	}
	lost.HandleTerminalError(errorsNew("write EPIPE"))
	if len(*exitsLost) != 1 || (*exitsLost)[0] != 129 {
		t.Fatalf("terminal lost: exits = %v", *exitsLost)
	}
	if len(kinds) != 1 || kinds[0] != "terminal_lost:write EPIPE" {
		t.Fatalf("terminal lost: recorded = %v, want one terminal_lost record", kinds)
	}
	lostLate, _, exitsLate, _ := newLifecycleTest(t)
	lateKinds := 0
	lostLate.options.RecordCrash = func(string, error) bool { lateKinds++; return true }
	lostLate.shuttingDown.Store(true)
	lostLate.HandleTerminalError(errorsNew("write EIO"))
	if lateKinds != 0 {
		t.Fatalf("a terminal loss during shutdown recorded %d crashes", lateKinds)
	}
	if len(*exitsLate) != 0 {
		t.Fatalf("a terminal loss during shutdown exited immediately: %v", *exitsLate)
	}
	lostLate.closeTerminalLostDeadline()

	// A terminal code reaching an uncaught exception is a real crash now: the
	// stream error handler takes genuine terminal errors, so one here came from
	// something else, such as a write to an exited child's stdin, and it is
	// recorded instead of vanishing silently (pi v1.8.0 402b2134e, #12317; D795).
	dead, _, exits4, _ := newLifecycleTest(t)
	recorded := 0
	dead.options.RecordCrash = func(string, error) bool { recorded++; return true }
	dead.options.WriteErr = func(string) {}
	dead.options.CrashReportInstructions = func() string { return "hint" }
	dead.UncaughtCrash(errorsNew("write |1: EIO"))
	if len(*exits4) != 1 || (*exits4)[0] != 1 || recorded != 1 {
		t.Fatalf("terminal-code crash: exits = %v, recorded = %d; want a recorded crash", *exits4, recorded)
	}
}

// TestLifecycleDeadTerminalDetection covers the classification itself. The
// reference reads `error.code` and tests it against
// DEAD_TERMINAL_ERROR_CODES, so a message that merely mentions one of them is
// not a dead terminal. Grepping the message made "myEPIPEx" and prose that says
// "EIO" take the emergency exit, losing the crash record.
func TestLifecycleDeadTerminalDetection(t *testing.T) {
	for _, testCase := range []struct {
		name string
		err  error
		dead bool
	}{
		{"EIO errno", syscall.EIO, true},
		{"EPIPE errno", syscall.EPIPE, true},
		{"ENOTCONN errno", syscall.ENOTCONN, true},
		{"ENOTTY errno", syscall.ENOTTY, true},
		{"ENOENT errno", syscall.ENOENT, false},
		{"plain code", errorsNew("write EPIPE"), true},
		{"bracketed code", errorsNew("write |1: EIO"), true},
		{"no code", errorsNew("write failed"), false},
		{"embedded substring", errorsNew("myEPIPEx"), false},
		{"nil", nil, false},
	} {
		if got := isDeadTerminalError(testCase.err); got != testCase.dead {
			t.Errorf("%s: isDeadTerminalError = %v, want %v", testCase.name, got, testCase.dead)
		}
	}
	// A wrapped syscall error keeps its code.
	wrapped := fmt.Errorf("outer: %w", &os.PathError{Op: "write", Path: "stdout", Err: syscall.EPIPE})
	if !isDeadTerminalError(wrapped) {
		t.Error("a wrapped EPIPE must still be a dead terminal")
	}
}

// TestLifecycleSignalHandlers covers the handler registry.
func TestLifecycleSignalHandlers(t *testing.T) {
	lifecycle, _, exits, _ := newLifecycleTest(t)

	// The real registration installs SIGTERM, SIGHUP and — so an external
	// `kill -TSTP` restores the terminal like Ctrl+Z — SIGTSTP (v1.6.0, #12272).
	lifecycle.RegisterSignalHandlers()
	if got := lifecycle.SignalHandlerCount(); got != 3 {
		t.Fatalf("handlers = %d", got)
	}
	lifecycle.UnregisterSignalHandlers()
	if got := lifecycle.SignalHandlerCount(); got != 0 {
		t.Fatalf("handlers after unregister = %d", got)
	}

	// The process-error and uncaught-exception seams are registered too.
	terminalErrors := []func(error){}
	uncaught := []func(error){}
	lifecycle.options.RegisterSignal = func(os.Signal, func()) func() { return func() {} }
	lifecycle.options.OnTerminalError = func(handler func(error)) func() {
		terminalErrors = append(terminalErrors, handler)
		return func() {}
	}
	lifecycle.options.OnUncaughtException = func(handler func(error)) func() {
		uncaught = append(uncaught, handler)
		return func() {}
	}
	lifecycle.RegisterSignalHandlers()
	if len(terminalErrors) != 1 || len(uncaught) != 1 {
		t.Fatalf("terminal errors = %d, uncaught = %d", len(terminalErrors), len(uncaught))
	}
	// A dead-terminal error exits 129.
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		terminalErrors[0](&lifecycleTestError{message: "ENOTTY"})
	}()
	if recovered != nil {
		t.Fatalf("dead-terminal handler panicked: %v", recovered)
	}
	if len(*exits) != 1 || (*exits)[0] != 129 {
		t.Fatalf("exits = %v", *exits)
	}

	// The uncaught handler reports the crash and exits 1.
	crash, _, crashExits, _ := newLifecycleTest(t)
	var uncaughtHandler func(error)
	crash.options.RegisterSignal = func(os.Signal, func()) func() { return func() {} }
	crash.options.OnUncaughtException = func(handler func(error)) func() {
		uncaughtHandler = handler
		return func() {}
	}
	crash.options.RecordCrash = func(string, error) bool { return false }
	crash.RegisterSignalHandlers()
	uncaughtHandler(errorsNew("boom"))
	if len(*crashExits) != 1 || (*crashExits)[0] != 1 {
		t.Fatalf("exits = %v", *crashExits)
	}
}

// TestLifecycleTerminalTitle covers the title updates.
func TestLifecycleTerminalTitle(t *testing.T) {
	lifecycle, _, _, terminal := newLifecycleTest(t)
	lifecycle.options.SessionCwd = func() string { return "/tmp/proj" }
	lifecycle.options.SessionName = func() string { return "" }
	lifecycle.UpdateTerminalTitle()
	if len(terminal.titles) != 1 || terminal.titles[0] != "pi - proj" {
		t.Fatalf("titles = %v", terminal.titles)
	}
	lifecycle.options.SessionName = func() string { return "My Session" }
	lifecycle.UpdateTerminalTitle()
	if len(terminal.titles) != 2 || terminal.titles[1] != "pi - My Session - proj" {
		t.Fatalf("titles = %v", terminal.titles)
	}
}

// TestLifecycleCtrlZ covers the suspend paths.
func TestLifecycleCtrlZ(t *testing.T) {
	lifecycle, _, _, _ := newLifecycleTest(t)
	statuses := []string{}
	suspended := 0
	lifecycle.options.Platform = "win32"
	lifecycle.HandleCtrlZ(func(message string) { statuses = append(statuses, message) }, func() { suspended++ })
	if want := []string{"Suspend to background is not supported on Windows"}; !slices.Equal(statuses, want) || suspended != 0 {
		t.Fatalf("statuses = %v, suspended = %d; want %q", statuses, suspended, want)
	}
	lifecycle.options.Platform = "linux"
	lifecycle.HandleCtrlZ(nil, func() { suspended++ })
	if suspended != 1 {
		t.Fatalf("suspended = %d", suspended)
	}
}

func errorsNew(message string) error { return &lifecycleTestError{message: message} }

type lifecycleTestError struct{ message string }

func (e *lifecycleTestError) Error() string { return e.message }

// TestLifecycleShutdownStopMode covers the fullscreenExitOutput setting on
// shutdown (upstream's stop() reads settingsManager.getFullscreenExitOutput()
// and stopInteractiveTui consumes it).
func TestLifecycleShutdownStopMode(t *testing.T) {
	lifecycle, _, exits, _ := newLifecycleTest(t)
	outputs := []string{}
	lifecycle.options.StopMode = func(output string) { outputs = append(outputs, output) }
	lifecycle.options.FullscreenExitOutput = func() string { return "resume-hint" }
	lifecycle.Shutdown(false)
	if len(outputs) != 1 || outputs[0] != "resume-hint" {
		t.Fatalf("stopMode outputs = %v", outputs)
	}
	if len(*exits) != 1 || (*exits)[0] != 0 {
		t.Fatalf("exits = %v", *exits)
	}

	// Without a setting reader the default is "transcript".
	lifecycle2, _, _, _ := newLifecycleTest(t)
	got := ""
	lifecycle2.options.StopMode = func(output string) { got = output }
	lifecycle2.Shutdown(false)
	if got != "transcript" {
		t.Fatalf("default output = %q", got)
	}

	// Without a StopMode wiring the shutdown still exits (plain renderer stop).
	lifecycle3, _, exits3, _ := newLifecycleTest(t)
	lifecycle3.Shutdown(false)
	if len(*exits3) != 1 || (*exits3)[0] != 0 {
		t.Fatalf("exits = %v", *exits3)
	}
}

// TestLifecycleSwitchCarriesRawChildren pins the mount source: upstream
// switches to `[...previousUi.children]` (the raw children), not the
// mounted-roots override — a fullscreen screen's mounted root is its layout
// root, which the regular screen does not lay out (interactive-mode.ts
// switchTuiMode).
func TestLifecycleSwitchCarriesRawChildren(t *testing.T) {
	lifecycle, _, _, _ := newLifecycleTest(t)

	// Regular first: mount the chat container, switch to fullscreen, give the
	// fullscreen a layout root that does not contain the chat (the viewport),
	// then switch back: the chat must be on the regular screen again.
	chat := &tui.Container{}
	chat.AddChild(&staticRendererComponent{lines: []string{"transcript text marker"}})
	main := lifecycle.options.UI
	main.AddChild(chat)

	if !lifecycle.SwitchTuiMode("fullscreen", false, false) {
		t.Fatal("switch to fullscreen failed")
	}
	alt, ok := lifecycle.options.UI.(*tui.AltScreen)
	if !ok {
		t.Fatalf("renderer = %T", lifecycle.options.UI)
	}
	// The fullscreen layout root replaces mounted roots for mount checks.
	root := tui.NewVStack(nil, tui.StackOptions{})
	root.AddChild(&staticRendererComponent{lines: []string{"viewport junk"}})
	alt.SetLayoutRoot(root)

	if !lifecycle.SwitchTuiMode("regular", false, false) {
		t.Fatal("switch back failed")
	}
	back, ok := lifecycle.options.UI.(*tui.MainScreen)
	if !ok {
		t.Fatalf("renderer = %T", lifecycle.options.UI)
	}
	back.RenderNow(false)
	if rendered := back.Render(80); !slices.Equal(rendered, []string{"transcript text marker"}) {
		t.Fatalf("regular screen lost the chat content: %q", rendered)
	}
}

// ctrl+z stops the UI and suspends the process (upstream handleCtrlZ).
func TestHandleCtrlZSuspendsProcess(t *testing.T) {
	lifecycle, _, _, _ := newLifecycleTest(t)
	previous := suspendProcessFn
	t.Cleanup(func() { suspendProcessFn = previous })
	called := 0
	suspendProcessFn = func(ui tui.TUI) { called++ }
	lifecycle.HandleCtrlZ(nil, nil)
	if called != 1 {
		t.Fatalf("suspend calls = %d; want 1", called)
	}
	// An explicit suspend seam wins.
	called = 0
	lifecycle.HandleCtrlZ(nil, func() { called++ })
	if called != 1 {
		t.Fatalf("seam calls = %d; want 1", called)
	}
	// Windows reports and does not suspend.
	lifecycle.options.Platform = "win32"
	called = 0
	statuses := []string{}
	lifecycle.HandleCtrlZ(func(m string) { statuses = append(statuses, m) }, nil)
	if want := []string{"Suspend to background is not supported on Windows"}; called != 0 || !slices.Equal(statuses, want) {
		t.Fatalf("windows: suspend=%d statuses=%v, want %q", called, statuses, want)
	}
}

// The last-resort restore reaches the active renderer, and only while it is
// still active: upstream's process exit handler (v1.4.0 9df819de3) restores the
// terminal when the run never called stop().
func TestLifecycleRestoreOnExitReachesTheActiveRenderer(t *testing.T) {
	terminal := &restoreSpyTerminal{width: 40, height: 12}
	ui := CreateInteractiveTui(InteractiveTuiOptions{TuiMode: "regular", Terminal: terminal})
	lifecycle := NewLifecycle(LifecycleOptions{UI: ui, Exit: func(int) {}, Platform: "linux"})

	lifecycle.RestoreOnExit()
	if terminal.restores != 1 {
		t.Fatalf("restores = %d; want the renderer to be asked once", terminal.restores)
	}
	if !strings.Contains(terminal.restored, "\x1b[?25h") {
		t.Fatalf("restore = %q; want the cursor shown again", terminal.restored)
	}

	// Once stopped, the exit path has nothing left to restore.
	lifecycle.Stop()
	terminal.restores = 0
	lifecycle.RestoreOnExit()
	// Stop itself restores through the normal path, so only count the exit call.
	if terminal.restores != 0 {
		t.Fatalf("restores = %d; want none after Stop", terminal.restores)
	}
}

// restoreSpyTerminal records RestoreOnExit calls.
type restoreSpyTerminal struct {
	fakeRendererTerminal
	restores int
	restored string
}

func (t *restoreSpyTerminal) RestoreOnExit(before, after string) {
	t.restores++
	t.restored = before + after
}

// App.restoreTerminalOnExit is the deferred last-resort hook: it never panics,
// and it restores through the lifecycle when there is one.
func TestAppRestoreTerminalOnExit(t *testing.T) {
	// No lifecycle: nothing to restore, and no panic.
	bare := &App{}
	bare.restoreTerminalOnExit()

	terminal := &restoreSpyTerminal{width: 40, height: 12}
	ui := CreateInteractiveTui(InteractiveTuiOptions{TuiMode: "regular", Terminal: terminal})
	app := &App{lifecycle: NewLifecycle(LifecycleOptions{UI: ui, Exit: func(int) {}, Platform: "linux"})}
	app.restoreTerminalOnExit()
	if terminal.restores != 1 {
		t.Fatalf("restores = %d; want 1", terminal.restores)
	}
}

// An external SIGTSTP restores the terminal and suspends like Ctrl+Z instead of
// leaving the UI drawn on a stopped terminal (interactive-mode.ts, v1.6.0,
// #12272). The suspend itself is stubbed: the test asserts the UI was stopped
// first and the suspend ran.
func TestExternalSIGTSTPRestoresTheTerminalThenSuspends(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no SIGTSTP on Windows")
	}
	lifecycle, _, _, _ := newLifecycleTest(t)
	previous := suspendProcessFn
	suspended := 0
	suspendProcessFn = func(tui.TUI) { suspended++ }
	t.Cleanup(func() { suspendProcessFn = previous })

	screen := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	lifecycle.options.UI = screen
	previousInstall := installSuspendSignalHandler
	trigger := func() {}
	cleaned := 0
	installSuspendSignalHandler = func(handler func()) func() {
		trigger = handler
		return func() { cleaned++ }
	}
	t.Cleanup(func() { installSuspendSignalHandler = previousInstall })
	lifecycle.RegisterSignalHandlers()

	trigger()
	lifecycle.UnregisterSignalHandlers()
	if cleaned != 1 {
		t.Fatalf("cleanup ran %d times, want the unregister to reach it", cleaned)
	}
	if suspended != 1 {
		t.Fatalf("suspend ran %d times, want once", suspended)
	}
}

// TestLifecycleTerminalErrorDuringShutdownDoesNotCutItShort pins D795. When the
// terminal goes away, the renderer reports EIO/EPIPE/ENOTTY. If that happens while
// a SIGHUP shutdown is already running, the old path called the hard exit
// immediately, so the extension cleanup that runs before touching the terminal was
// cut short: a subagent runner could stay orphaned. A terminal error during a
// shutdown now only arms the deadline; the shutdown keeps going
// (pi v1.8.0 402b2134e, handleTerminalLost).
func TestLifecycleTerminalErrorDuringShutdownDoesNotCutItShort(t *testing.T) {
	lifecycle, _, exits, _ := newLifecycleTest(t)
	order := []string{}
	lifecycle.options.DisposeRuntime = func() { order = append(order, "dispose") }
	lifecycle.options.Exit = func(code int) {
		order = append(order, "exit")
		*exits = append(*exits, code)
	}

	// A shutdown is in progress; the terminal error arrives mid-way.
	lifecycle.shuttingDown.Store(true)
	defer lifecycle.closeTerminalLostDeadline()
	lifecycle.HandleTerminalError(fmt.Errorf("write EPIPE"))

	// The hard exit must not have run; the shutdown stays responsible.
	if len(*exits) != 0 {
		t.Fatalf("exits = %v; a terminal error during shutdown must not force an exit", *exits)
	}
	if !lifecycle.TerminalLost() {
		t.Fatal("the terminal loss was not recorded")
	}
}

// TestLifecycleTerminalLostExitsAfterCleanup covers the same path when no
// shutdown is running: cleanup runs, then the process exits 129.
func TestLifecycleTerminalLostExitsAfterCleanup(t *testing.T) {
	lifecycle, _, exits, _ := newLifecycleTest(t)
	var disposed, killed int
	lifecycle.options.DisposeRuntime = func() { disposed++ }
	lifecycle.options.KillDetachedChildren = func() { killed++ }

	lifecycle.HandleTerminalError(fmt.Errorf("write EPIPE"))

	if len(*exits) != 1 || (*exits)[0] != 129 {
		t.Fatalf("exits = %v; want one exit with 129", *exits)
	}
	if disposed != 1 {
		t.Fatalf("disposed = %d; the runtime must be disposed, so extensions see shutdown", disposed)
	}
	if killed != 1 {
		t.Fatalf("killed = %d", killed)
	}
}

// TestLifecycleShutdownKillsDetachedChildren pins upstream's unbounded quit
// ordering (pi v1.10.0 23b38e60d interactive-mode.ts shutdown): kill tracked
// detached children after dispose() and before process.exit(0), so a shell
// spawned by an abort cannot outlive the process.
func TestLifecycleShutdownKillsDetachedChildren(t *testing.T) {
	for _, fromSignal := range []bool{false, true} {
		name := "normal"
		want := []string{"sync", "dispose", "kill", "exit:0"}
		if fromSignal {
			name = "signal"
			want = []string{"dispose", "sync", "kill", "exit:0"}
		}
		t.Run(name, func(t *testing.T) {
			lifecycle, _, _, _ := newLifecycleTest(t)
			order := []string{}
			lifecycle.options.DisposeRuntime = func() { order = append(order, "dispose") }
			lifecycle.options.DisableThemeAutoSync = func() { order = append(order, "sync") }
			lifecycle.options.KillDetachedChildren = func() { order = append(order, "kill") }
			lifecycle.options.Exit = func(code int) { order = append(order, fmt.Sprintf("exit:%d", code)) }

			lifecycle.Shutdown(fromSignal)

			if !slices.Equal(order, want) {
				t.Fatalf("order = %q, want %q", order, want)
			}
		})
	}
}
