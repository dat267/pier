package interactive

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dat267/pier/ai"

	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

func newRunTestWiring(t *testing.T) *RunWiring {
	t.Helper()
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	appKeybindings := NewAppKeybindingsManager(nil, "")
	previous := tui.GetKeybindings()
	tui.SetKeybindings(appKeybindings.KeybindingsManager)
	t.Cleanup(func() { tui.SetKeybindings(previous) })

	screen := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	settings := coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{})
	startup := &StartupWiring{Settings: settings, Version: "1.0.0"}
	wiring := &RunWiring{
		Startup:         startup,
		UI:              screen,
		Settings:        settings,
		AppName:         "pi",
		Version:         "1.0.0",
		Chat:            &tui.Container{},
		HeaderContainer: &tui.Container{},
		Display:         &DisplayOptions{OutputPad: 1},
	}
	return wiring
}

// TestRunChatStatuses covers the error/warning chat lines.
func TestRunChatStatuses(t *testing.T) {
	wiring := newRunTestWiring(t)
	wiring.ShowChatError("boom")
	wiring.ShowChatWarning("careful")
	lines := strings.Join(wiring.Chat.Render(80), "\n")
	if !strings.Contains(lines, "Error: boom") || !strings.Contains(lines, "Warning: careful") {
		t.Fatalf("chat = %q", lines)
	}
	// ClearEditor empties the editor and requests a render.
	renders := 0
	wiring.RequestRender = func() { renders++ }
	value := "text"
	wiring.ClearEditor(func(text string) { value = text })
	if value != "" || renders != 1 {
		t.Fatalf("value = %q renders = %d", value, renders)
	}
}

// TestRunNotifications covers the update cards.
func TestRunNotifications(t *testing.T) {
	const page = "https://github.com/dat267/pier/releases/tag/v1.1.0"
	wiring := newRunTestWiring(t)
	wiring.ShowNewVersionNotification(LatestRelease{Version: "v1.1.0", URL: page}, false)
	lines := strings.Join(wiring.Chat.Render(80), "\n")
	if !strings.Contains(lines, "Update Available") || !strings.Contains(lines, "New version v1.1.0 is available") ||
		!strings.Contains(lines, page) {
		t.Fatalf("notification = %q", lines)
	}

	// Hyperlinks wrap the release page, which is where the notes live.
	linked := newRunTestWiring(t)
	linked.ShowNewVersionNotification(LatestRelease{Version: "1.1.0", URL: page}, true)
	if got := strings.Join(linked.Chat.Render(80), "\n"); !strings.Contains(got, "\x1b]8;;"+page) {
		t.Fatalf("hyperlink missing: %q", got)
	}

	// The card names `<app> update`, as upstream's does: the port has that
	// command, and it installs the release asset instead of running a package
	// manager (D174). A payload with no page URL falls back to the release list.
	version := newRunTestWiring(t)
	version.ShowNewVersionNotification(LatestRelease{Version: "1.1.0"}, false)
	got := strings.Join(version.Chat.Render(80), "\n")
	// The command is its own accent-coloured span, so the muted prefix and the
	// command are asserted separately.
	if !strings.Contains(got, "is available. Run ") || !strings.Contains(got, "pier update") {
		t.Fatalf("version card does not name the update command: %q", got)
	}
	if !strings.Contains(got, "https://github.com/dat267/pier/releases") {
		t.Fatalf("version card does not link this module's releases: %q", got)
	}
	if strings.Contains(got, "pi.dev") {
		t.Fatalf("version card links upstream's changelog: %q", got)
	}
}

// The new-version seam answers "is there a card to show", so a check that found
// nothing — offline, no newer release, or a failed request — must stay silent
// rather than render an empty card.
func TestVersionNotificationOnlyForARelease(t *testing.T) {
	if release, ok := versionNotification(nil); ok || release != nil {
		t.Fatalf("no release produced %+v, %v", release, ok)
	}
	release, ok := versionNotification(&coding.LatestRelease{Version: "v9.9.9"})
	if !ok || release == nil || release.Version != "v9.9.9" {
		t.Fatalf("release = %+v, %v", release, ok)
	}
}

// The startup checks run on their own goroutines, so whatever they render has to
// be built on the UI loop (upstream's checks run on its single-threaded event
// loop). Headless wirings have no loop and render inline.
func TestRunChecksRenderOnTheUILoop(t *testing.T) {
	wiring := newRunTestWiring(t)
	checked := make(chan struct{}, 1)
	wiring.CheckVersion = func(string) (*LatestRelease, bool) {
		select {
		case checked <- struct{}{}:
		default:
		}
		return &LatestRelease{Version: "v9.9.9"}, true
	}
	checkDone := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-checkDone:
		case <-time.After(2 * time.Second):
			t.Error("the version check goroutine did not exit")
		}
	})
	go func() {
		defer close(checkDone)
		wiring.notifyNewVersion(false)
	}()
	select {
	case <-checked:
	case <-time.After(2 * time.Second):
		t.Fatal("the version check never started")
	}
	// Posted, not rendered: the queue is only drained on the loop's next pass.
	rendered := func() string { return strings.Join(wiring.Chat.Render(80), "\n") }
	if strings.Contains(rendered(), "Update Available") {
		t.Fatal("the release card was rendered off the UI loop")
	}
	wiring.UI.RenderNow(true)
	// The post is enqueued by notifyNewVersion after CheckVersion (which is what
	// signalled `checked`) returns, so one pass can drain an empty queue and the
	// card land afterwards (CI runs 36266574631/36266816766). Keep painting until
	// it is picked up; the negative half above still pins no render before the
	// loop's render pass.
	waitForConditionWithin(t, func() bool {
		wiring.UI.RenderNow(true)
		return strings.Contains(rendered(), "Update Available")
	}, 5*time.Second)

	// Headless: no loop to post to, so the work runs where it is.
	headless := newRunTestWiring(t)
	headless.UI = nil
	headless.CheckVersion = func(string) (*LatestRelease, bool) {
		return &LatestRelease{Version: "v9.9.9"}, true
	}
	headless.notifyNewVersion(false)
	if !strings.Contains(strings.Join(headless.Chat.Render(80), "\n"), "Update Available") {
		t.Fatal("the headless wiring must render inline")
	}
}

func requireExpandableHeader(t *testing.T, component tui.Component) *ExpandableText {
	t.Helper()
	header, ok := component.(*ExpandableText)
	if !ok {
		t.Fatalf("startup header = %T, want *ExpandableText", component)
	}
	return header
}

// TestRunStartupHeader covers the header construction.
func TestRunStartupHeader(t *testing.T) {
	wiring := newRunTestWiring(t)
	expandable := requireExpandableHeader(t, wiring.BuildStartupHeader(nil))
	lines := coding.StripAnsi(strings.Join(expandable.Render(200), "\n"))
	if !strings.Contains(lines, "pi v1.0.0") || !strings.Contains(lines, "Press ctrl+o") ||
		!strings.Contains(lines, "ctrl+c/ctrl+d clear/exit") {
		t.Fatalf("compact header = %q", lines)
	}
	// Both header variants keep the keybinding hints and no upstream
	// onboarding line.
	if strings.Contains(lines, "can explain its own features") {
		t.Fatalf("compact header still has the onboarding line: %q", lines)
	}
	// quietStartup: "header" hides the startup details (upstream
	// shouldShowStartupDetails).
	wiring.QuietStartup = coding.QuietStartupSetting{Header: true}
	header := requireExpandableHeader(t, wiring.BuildStartupHeader(nil))
	lines = coding.StripAnsi(strings.Join(header.Render(200), "\n"))
	if strings.Contains(lines, "and loaded resources") {
		t.Fatalf("header claimed loaded resources with quietStartup header: %q", lines)
	}

	// Verbose expands the header.
	wiring.Verbose = true
	expanded := requireExpandableHeader(t, wiring.BuildStartupHeader(nil))
	lines = coding.StripAnsi(strings.Join(expanded.Render(200), "\n"))
	if !strings.Contains(lines, "to interrupt") || !strings.Contains(lines, "drop files") {
		t.Fatalf("expanded header = %q", lines)
	}
	if !strings.Contains(lines, "to paste files on macOS, images, or text") {
		t.Fatalf("expanded header missing the paste hint: %q", lines)
	}
	if strings.Contains(lines, "can explain its own features") {
		t.Fatalf("expanded header still has the onboarding line: %q", lines)
	}
	if !wiring.GetStartupExpansionState() {
		t.Fatal("expansion state")
	}
}

// TestRunStartupHeaderVersionLabel pins the logo's version prefix. The build
// stamps the git tag (`v0.0.21`), which already carries the `v` that upstream's
// package version does not, so the header must not render `vv0.0.21`.
func TestRunStartupHeaderVersionLabel(t *testing.T) {
	wiring := newRunTestWiring(t)
	wiring.Version = "v0.0.21"
	header := requireExpandableHeader(t, wiring.BuildStartupHeader(nil))
	lines := coding.StripAnsi(strings.Join(header.Render(200), "\n"))
	if !strings.Contains(lines, "pi v0.0.21") {
		t.Fatalf("tagged version header = %q", lines)
	}
	if strings.Contains(lines, "vv0.0.21") {
		t.Fatalf("header doubled the version prefix = %q", lines)
	}
}

// TestRunInit covers the init orchestration order.
func TestRunInit(t *testing.T) {
	wiring := newRunTestWiring(t)
	order := []string{}
	wiring.SetupKeyHandlers = func() { order = append(order, "keys") }
	wiring.SetupSubmitHandler = func() { order = append(order, "submit") }
	wiring.RebindSession = func(context.Context) error { order = append(order, "rebind"); return nil }
	wiring.RenderInitialMessages = func() { order = append(order, "messages") }
	wiring.LoadHighlightLanguages = func() error { return nil }
	var themeChanged func()
	wiring.OnThemeChange = func(callback func()) func() {
		order = append(order, "theme")
		themeChanged = callback
		return func() {}
	}
	borderUpdates := 0
	wiring.UpdateEditorBorderColor = func() { borderUpdates++ }
	dispatcher := NewEventDispatcher(nil, nil, nil, nil, nil, nil, nil)
	wiring.Events = dispatcher

	wiring.Init(context.Background(), nil, func() { order = append(order, "signals") },
		func() { order = append(order, "mount") }, coding.QuietStartupSetting{})

	if !wiring.initialized {
		t.Fatal("not initialized")
	}
	want := []string{"signals", "mount", "theme", "keys", "submit", "rebind", "messages"}
	if !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	if len(wiring.HeaderContainer.Children) != 3 {
		t.Fatalf("header children = %d", len(wiring.HeaderContainer.Children))
	}
	// A second init is a no-op.
	wiring.Init(context.Background(), nil, nil, nil, coding.QuietStartupSetting{})
	if !slices.Equal(order, want) {
		t.Fatalf("order after second init = %v, want %v", order, want)
	}
	// The dispatcher must be marked initialized during startup (upstream sets
	// isInitialized inside init, before events flow): otherwise the
	// first-event fallback re-runs init mid-session — RenderInitialMessages
	// re-rendered the whole transcript without clearing, duplicating every
	// message after the user's first submission.
	if !dispatcher.Initialized {
		t.Fatal("dispatcher not marked initialized during startup init")
	}
	// upstream interactive-mode.ts init onThemeChange: invalidate, refresh the
	// editor border color (bash/thinking colors change with the theme), render.
	if themeChanged == nil {
		t.Fatal("theme watcher callback was not registered")
	}
	themeChanged()
	if borderUpdates != 1 {
		t.Fatalf("theme change border updates = %d, want 1", borderUpdates)
	}
}

// TestRunInitQuiet covers the silenced header.
func TestRunInitQuiet(t *testing.T) {
	wiring := newRunTestWiring(t)
	wiring.Init(context.Background(), nil, nil, nil, coding.QuietStartupSetting{Enabled: true})
	if len(wiring.HeaderContainer.Children) != 1 {
		t.Fatalf("header children = %d", len(wiring.HeaderContainer.Children))
	}
	if lines := wiring.HeaderContainer.Render(80); len(lines) != 0 && strings.TrimSpace(strings.Join(lines, "")) != "" {
		t.Fatalf("quiet header = %v", lines)
	}
}

// TestRunLoop covers the run orchestration and main loop.
func TestRunLoop(t *testing.T) {
	wiring := newRunTestWiring(t)
	// The startup wiring's input queue feeds the loop. Prompts run on the
	// loop's work goroutine (stage 1), so the recorder is test-guarded.
	var promptsMu sync.Mutex
	prompts := []string{}
	recordedPrompts := func() []string {
		promptsMu.Lock()
		defer promptsMu.Unlock()
		return append([]string{}, prompts...)
	}
	wiring.Prompt = func(_ context.Context, text string, images []ai.ImageContent) error {
		promptsMu.Lock()
		defer promptsMu.Unlock()
		prompts = append(prompts, text)
		return nil
	}
	diagnostics := []StartupDiagnostic{{Type: "error", Message: "diag-error"}, {Type: "warning", Message: "diag-warn"}, {Type: "info", Message: "diag-info"}}
	wiring.TakeCrash = func() *coding.CrashRecord { return &coding.CrashRecord{Timestamp: "2026-01-01", Message: "kaboom"} }
	statuses := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }

	ctx, cancel := context.WithCancel(context.Background())
	// The submission channel is buffered, so the loop picks this up in order
	// after the seeded initial messages.
	wiring.Startup.QueueUserInput("loop input")
	stop := make(chan struct{})
	canceled := make(chan struct{})
	go func() {
		defer close(canceled)
		deadline := time.Now().Add(5 * time.Second)
		for len(recordedPrompts()) < 3 && time.Now().Before(deadline) {
			select {
			case <-stop:
				cancel()
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
		cancel()
	}()
	defer func() {
		close(stop)
		select {
		case <-canceled:
		case <-time.After(time.Second):
			t.Error("the prompt recorder goroutine did not exit")
		}
	}()
	wiring.Run(ctx, InitOptions{QuietStartup: coding.QuietStartupSetting{Enabled: true}}, RunOptions{
		Offline:              true,
		StartupDiagnostics:   diagnostics,
		MigratedProviders:    []string{"p"},
		ModelsJSONError:      "bad json",
		ModelFallbackMessage: "fallback",
		InitialMessage:       "initial",
		InitialMessages:      []string{"second"},
	})

	prompts = recordedPrompts()
	if len(prompts) != 3 || prompts[0] != "initial" || prompts[1] != "second" || prompts[2] != "loop input" {
		t.Fatalf("prompts = %v", prompts)
	}
	chat := strings.Join(wiring.Chat.Render(100), "\n")
	for _, expected := range []string{"Error: diag-error", "Warning: diag-warn",
		"Migrated credentials", "models.json error: bad json", "fallback", "crashed on 2026-01-01"} {
		if !strings.Contains(chat, expected) {
			t.Fatalf("chat missing %q: %q", expected, chat)
		}
	}
	// The info diagnostic goes through the status callback.
	foundInfo := false
	for _, status := range statuses {
		if status == "diag-info" {
			foundInfo = true
		}
	}
	if !foundInfo {
		t.Fatalf("statuses = %v", statuses)
	}
}

// TestCrashNoticeText covers the startup crash notice. A terminal loss is not a
// crash: the reference says the terminal went away and points at /resume, while
// only a real crash names the issue tracker (interactive-mode.ts
// handleTerminalLost and D258).
func TestCrashNoticeText(t *testing.T) {
	report := " Open an issue at " + coding.PortRepositoryURL + "/issues to report it."
	crashed := crashNoticeText("pier", &coding.CrashRecord{Timestamp: "2026-01-01", Kind: coding.CrashKindUncaughtException, Message: "kaboom"}, "")
	wantCrashed := "pier crashed on 2026-01-01 (kaboom)." + report
	if crashed != wantCrashed {
		t.Fatalf("crash notice = %q, want %q", crashed, wantCrashed)
	}
	withLog := crashNoticeText("pier", &coding.CrashRecord{Timestamp: "2026-01-01", Kind: coding.CrashKindUncaughtException, Message: "kaboom"}, "/tmp/crash.log")
	wantWithLog := "pier crashed on 2026-01-01 (kaboom). The details are in /tmp/crash.log;" + report
	if withLog != wantWithLog {
		t.Fatalf("crash notice with log = %q, want %q", withLog, wantWithLog)
	}
	lost := crashNoticeText("pier", &coding.CrashRecord{Timestamp: "2026-01-01", Kind: coding.CrashKindTerminalLost, Message: "write EPIPE"}, "")
	want := "pier exited on 2026-01-01 because its terminal went away (write EPIPE). Use /resume to continue that session."
	if lost != want {
		t.Fatalf("terminal-lost notice = %q, want %q", lost, want)
	}
}

// animationProbe is a leaf that always requests an animation frame.
type animationProbe struct {
	tui.Component
	frames int
}

func (a *animationProbe) AnimationFrame(time.Time) (bool, time.Duration) {
	a.frames++
	return true, time.Second
}
func (a *animationProbe) Render(int) []string { return nil }
func (a *animationProbe) Invalidate()         {}

// TestAnimationWalkReachesARunningToolInTheLayout pins that the loop's
// animation scan reaches a component under the fullscreen layout (VStack ->
// ScrollView -> DocumentContainer -> Chat), so the elapsed timer arms.
func TestAnimationWalkReachesARunningToolInTheLayout(t *testing.T) {
	wiring := newRunTestWiring(t)
	probe := &animationProbe{}
	wiring.Chat.AddChild(probe)

	document := &tui.Container{}
	document.AddChild(wiring.Chat)
	transcript := tui.NewScrollView(document, tui.ScrollViewOptions{Follow: "end", Primary: true})
	root := tui.NewVStack(nil, tui.StackOptions{})
	root.AddChild(transcript)

	screen := tui.NewAltScreen(&fakeRendererTerminal{width: 80, height: 24}, false, t.TempDir(), tui.AltScreenOptions{})
	screen.SetLayoutRoot(root)
	wiring.UI = screen

	schedule := newLoopSchedule(runLoopHost{wiring}, wiring.renderUI)
	defer schedule.close()

	if ch := schedule.arm(); ch == nil || schedule.deadline.IsZero() {
		t.Fatalf("animation not armed: ch=%v deadline=%v (probe frames=%d)", ch, schedule.deadline, probe.frames)
	}
	if probe.frames == 0 {
		t.Fatal("animation probe was not visited")
	}
}

// idleBeatHost stubs the loop seam without a renderer.
type idleBeatHost struct {
	w *RunWiring
}

func (h idleBeatHost) NextAnimation() (bool, time.Duration) { return false, 0 }
func (h idleBeatHost) NextInputFlushDeadline() (time.Time, bool) {
	return time.Time{}, false
}
func (h idleBeatHost) FlushPendingInput() {}
func (h idleBeatHost) RenderTicks() <-chan struct{} {
	return nil
}
func (h idleBeatHost) TakeRenderRequest() (content, view bool) { return false, false }
func (h idleBeatHost) HasPendingBeatWork() bool {
	return h.w.PendingBeatWork != nil && h.w.PendingBeatWork()
}

// TestScheduleKeepsTickingWhileBeatWorkPending pins that the loop arms a
// wake-up while a beat's work is pending (deferred transcript chunks, the
// thinking sweep): with no animation and no input the select below has no
// other wake-up, so a resumed session's replay would never materialize.
func TestScheduleKeepsTickingWhileBeatWorkPending(t *testing.T) {
	wiring := newRunTestWiring(t)
	wiring.PendingBeatWork = func() bool { return true }
	schedule := newLoopSchedule(idleBeatHost{wiring}, func() {})
	defer schedule.close()
	if ch := schedule.arm(); ch == nil || schedule.deadline.IsZero() {
		t.Fatal("pending beat work did not arm a wake-up")
	}
	// Without pending work the loop may sleep; nothing must arm.
	wiringPending := wiring.PendingBeatWork
	wiring.PendingBeatWork = func() bool { return false }
	schedule.deadline = time.Time{}
	schedule.animationTimer.Stop()
	schedule.scanValid = false
	if ch := schedule.arm(); ch != nil {
		t.Fatalf("idle loop armed anyway: %v", ch)
	}
	wiring.PendingBeatWork = wiringPending
}

// TestRunLoopInputPaintsDuringContinuousEvents keeps both event channels ready
// while a keystroke requests a frame. Another keystroke cancels the run, so the
// public input/render boundary also observes loop progress under that traffic.
func TestRunLoopInputPaintsDuringContinuousEvents(t *testing.T) {
	wiring := newRunTestWiring(t)
	dispatcher, _, _, _ := newEventTestDispatcher(t)
	queue := newSessionEventQueue()
	defer queue.Close()
	wiring.Events = dispatcher
	wiring.SessionEvents = queue.Events()
	wiring.PartialEvents = queue.Partials()
	inputs := make(chan string, 2)
	wiring.InputEvents = inputs
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	queue.SetContext(ctx)
	lossless, partial := 0, 0
	dispatcher.CheckShutdownRequested = func() {
		lossless++
		if lossless < 1000 && ctx.Err() == nil {
			queue.enqueue(&coding.SessionEvent{Type: coding.SessionAgentSettled})
		}
	}
	wiring.OnPartialEventApplied = func() {
		partial++
		if partial < 1000 && ctx.Err() == nil {
			queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageUpdate})
		}
	}
	screen, ok := wiring.UI.(*tui.MainScreen)
	if !ok {
		t.Fatalf("UI = %T, want *tui.MainScreen", wiring.UI)
	}
	typed := ""
	screen.AddInputListener(func(data string) tui.TuiInputListenerResult {
		typed += data
		if data == "a" {
			queue.enqueue(&coding.SessionEvent{Type: coding.SessionAgentSettled})
			queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageUpdate})
			screen.RequestRender(false)
		} else {
			cancel()
		}
		return tui.TuiInputListenerResult{Consume: true}
	})
	paintedAt := 0
	screen.DoRender = func() {
		if paintedAt == 0 {
			paintedAt = lossless + partial
			inputs <- "b"
		}
	}
	inputs <- "a"
	wiring.runLoop(ctx, nil, nil)
	if paintedAt == 0 || paintedAt > 64 {
		t.Fatalf("first input painted after %d events, want between 1 and 64", paintedAt)
	}
	if typed != "ab" || ctx.Err() != context.Canceled {
		t.Fatalf("input/cancellation stalled: typed=%q error=%v", typed, ctx.Err())
	}
	if wiring.LoopBeats() < 2 {
		t.Fatal("loop did not resume its watchdog beats")
	}
}

// TestRunLoopMaterializesPendingWorkWhileIdle runs the loop without input and
// without any animation; the beat must keep running (draining a resumed
// session's deferred transcript) instead of parking forever after the first
// one.
func TestRunLoopMaterializesPendingWorkWhileIdle(t *testing.T) {
	wiring := newRunTestWiring(t)
	beats := int32(0)
	wiring.PendingBeatWork = func() bool { return atomic.LoadInt32(&beats) < 3 }
	wiring.OnBeat = func() { atomic.AddInt32(&beats, 1) }
	wiring.Events = nil
	// Run returns without a prompt handler; the loop is what is under test.
	wiring.Prompt = func(context.Context, string, []ai.ImageContent) error { return nil }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if atomic.LoadInt32(&beats) >= 3 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	wiring.Run(ctx, InitOptions{QuietStartup: coding.QuietStartupSetting{Enabled: true}, Mount: func() {}}, RunOptions{Offline: true})
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the cancellation goroutine did not exit")
	}
	if ctx.Err() == nil {
		t.Fatal("the loop returned before its context was cancelled")
	}
	if got := atomic.LoadInt32(&beats); got < 3 {
		t.Fatalf("loop ran %d beats, wanted >=3; the loop parked after the first", got)
	}
}

// Upstream getModelScopeNotice shows the configured scoped models and the
// cycle key while startup details are visible, and hides them for
// quietStartup: header/true (pi v1.5.0 interactive-mode.ts).
func TestRunStartupHeaderModelScope(t *testing.T) {
	wiring := newRunTestWiring(t)
	scoped := []coding.ScopedModel{
		{Model: &ai.Model{ID: "gpt-5"}, ThinkingLevel: ai.ThinkHigh, HasThinking: true},
		{Model: &ai.Model{ID: "claude"}},
	}
	lines := coding.StripAnsi(strings.Join(wiring.BuildStartupHeader(scoped).Render(200), "\n"))
	if !strings.Contains(lines, "Model scope: gpt-5:high, claude") {
		t.Fatalf("header missing the model scope: %q", lines)
	}
	if !strings.Contains(lines, "to cycle") {
		t.Fatalf("header missing the cycle hint: %q", lines)
	}
	wiring.QuietStartup = coding.QuietStartupSetting{Header: true}
	lines = coding.StripAnsi(strings.Join(wiring.BuildStartupHeader(scoped).Render(200), "\n"))
	if strings.Contains(lines, "Model scope:") {
		t.Fatalf("quiet header still shows the model scope: %q", lines)
	}
}

// ownerCheckUI records whether renderer mutations arrive through Post, the
// only entry point tui.TUI documents as safe for a producer goroutine.
type ownerCheckUI struct {
	tui.TUI
	inPost      atomic.Bool
	posts       atomic.Int32
	offLoop     atomic.Int32
	invalidated chan struct{}
}

func (u *ownerCheckUI) Post(fn func()) {
	u.inPost.Store(true)
	defer u.inPost.Store(false)
	u.posts.Add(1)
	fn()
}

func (u *ownerCheckUI) Invalidate() {
	if !u.inPost.Load() {
		u.offLoop.Add(1)
	}
	u.TUI.Invalidate()
	select {
	case u.invalidated <- struct{}{}:
	default:
	}
}

// A background loader must invalidate the component tree through Post: an
// invalidation walks the mounted components and drops their render caches,
// which belong to the owner loop (tui.TUI.Post, AGENTS.md "UI ownership").
func TestHighlightLanguageLoadInvalidatesOnTheOwnerLoop(t *testing.T) {
	wiring := newRunTestWiring(t)
	ui := &ownerCheckUI{TUI: wiring.UI, invalidated: make(chan struct{}, 1)}
	wiring.UI = ui
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseLoader := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseLoader()
	wiring.LoadHighlightLanguages = func() error {
		close(started)
		<-release
		return nil
	}
	wiring.Init(context.Background(), nil, nil, nil, coding.QuietStartupSetting{})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the highlight loader did not start")
	}
	releaseLoader()
	select {
	case <-ui.invalidated:
	case <-time.After(2 * time.Second):
		t.Fatal("the loader did not invalidate the tree")
	}
	if got := ui.offLoop.Load(); got != 0 {
		t.Fatalf("%d renderer invalidations ran off the owner loop", got)
	}
	if ui.posts.Load() == 0 {
		t.Fatal("the loader ran no work through Post")
	}
}

// TestRunOfflineEnvironmentSkipsCatalogRefresh pins upstream run()'s
// `if (!process.env.PI_OFFLINE)` guard around the catalog refresh
// (interactive-mode.ts, pi v1.10.0 23b38e60d). The port's RunOptions.Offline
// field only carries the CLI flag, so an environment-only offline mode still
// launched the refresh.
func TestRunOfflineEnvironmentSkipsCatalogRefresh(t *testing.T) {
	t.Setenv("PI_OFFLINE", "1")
	wiring := newRunTestWiring(t)
	wiring.Startup = nil
	wiring.Prompt = nil
	refreshed := make(chan struct{}, 1)
	wiring.RefreshModelCatalogs = func(context.Context) error {
		refreshed <- struct{}{}
		return nil
	}
	wiring.Run(context.Background(), InitOptions{QuietStartup: coding.QuietStartupSetting{Enabled: true}}, RunOptions{})
	select {
	case <-refreshed:
		t.Fatal("catalog refresh ran while PI_OFFLINE is set")
	case <-time.After(100 * time.Millisecond):
	}
}

// TestRunCatalogRefreshHasFifteenSecondTimeout pins upstream run()'s
// AbortController timeout of 15_000 ms around refreshModelCatalogs
// (interactive-mode.ts, pi v1.10.0 23b38e60d). The port derived only a
// cancellable context, so a hung refresh never aborted.
func TestRunCatalogRefreshHasFifteenSecondTimeout(t *testing.T) {
	t.Setenv("PI_OFFLINE", "")
	wiring := newRunTestWiring(t)
	wiring.Startup = nil
	wiring.Prompt = nil
	deadlineCh := make(chan time.Time, 1)
	returned := make(chan struct{})
	wiring.RefreshModelCatalogs = func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok {
			close(returned)
			return nil
		}
		deadlineCh <- deadline
		<-ctx.Done()
		close(returned)
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wiring.Run(ctx, InitOptions{QuietStartup: coding.QuietStartupSetting{Enabled: true}}, RunOptions{})
	select {
	case deadline := <-deadlineCh:
		remaining := time.Until(deadline)
		if remaining < 14*time.Second || remaining > 16*time.Second {
			t.Fatalf("refresh timeout deadline is %v, want about 15s", remaining)
		}
	case <-returned:
		t.Fatal("catalog refresh context has no deadline")
	case <-time.After(time.Second):
		t.Fatal("catalog refresh did not start")
	}
	cancel()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("catalog refresh did not stop on cancellation")
	}
}

// TestRunDropsInitialImagesWithoutInitialMessage pins upstream run()'s
// truthiness guard `if (initialMessage)` before passing initialImages to the
// prompt (interactive-mode.ts, pi v1.10.0 23b38e60d). When the first CLI
// message argument is empty but later messages exist, upstream prompts the
// later messages without the @file images; the port attached them to the first
// remaining message.
func TestRunDropsInitialImagesWithoutInitialMessage(t *testing.T) {
	wiring := newRunTestWiring(t)
	var mu sync.Mutex
	var got []ai.ImageContent
	prompted := make(chan struct{})
	wiring.Prompt = func(_ context.Context, _ string, images []ai.ImageContent) error {
		mu.Lock()
		got = append([]ai.ImageContent(nil), images...)
		mu.Unlock()
		close(prompted)
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	canceled := make(chan struct{})
	go func() {
		defer close(canceled)
		select {
		case <-prompted:
		case <-time.After(2 * time.Second):
		}
		cancel()
	}()
	wiring.Run(ctx, InitOptions{QuietStartup: coding.QuietStartupSetting{Enabled: true}}, RunOptions{
		InitialMessages: []string{"second"},
		InitialImages:   []ai.ImageContent{{Data: "abc", MimeType: "image/png"}},
	})
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("prompt cancellation goroutine did not exit")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 0 {
		t.Fatalf("the first remaining message carried %d initial images", len(got))
	}
}
