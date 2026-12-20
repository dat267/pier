package interactive

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// postTerminalInput delivers a terminal sequence to the loop.
func (a *App) postTerminalInput(data string) {
	select {
	case a.loopInputs <- data:
	case <-a.loopInputsClosed:
	}
}

// loopBeats reports the run loop's watchdog beat.
func (a *App) loopBeats() uint64 {
	if a.runner == nil {
		return 0
	}
	return a.runner.LoopBeats()
}

// TestAppComposition covers the interactive-mode object graph: construction,
// mounting, focus and the submit/key wiring.
func TestAppComposition(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	app.Init(context.Background())
	if len(app.ui.GetMountedRoots()) == 0 {
		t.Fatal("no mounted roots")
	}
	if app.ui.GetFocusedComponent() != app.defaultEditor {
		t.Fatal("editor not focused")
	}
	if !app.lifecycle.IsInitialized() {
		t.Fatal("lifecycle not marked initialized")
	}

	// A slash command routes through the submit handler into the chat. The
	// session panel is built off the loop and posted back to it (D159), so the
	// test plays the loop until it lands.
	app.submit.HandleSubmit(context.Background(), "/session")
	waitForConditionWithin(t, func() bool {
		app.ui.RenderNow(true)
		return strings.Contains(renderAppChat(app), "Session")
	}, 5*time.Second)

	// The key wiring installs the editor escape/action handlers.
	app.key.SetupKeyHandlers(func() int64 { return time.Now().UnixMilli() })
	if app.defaultEditor.OnEscape == nil {
		t.Fatal("escape handler not installed")
	}
	if len(app.defaultEditor.ActionHandlers) == 0 {
		t.Fatal("action handlers not installed")
	}
}

// pi v1.10.0 23b38e60d interactive-mode.ts checks process.platform === "win32"
// in handleHotkeysCommand and handleCtrlZ; the port takes process.platform
// through AppOptions.Platform, so NewApp must default it when the command does
// not pass one, or Windows sees an empty platform and Linux loses "linux".
func TestAppDefaultsPlatformFromRuntimeGOOS(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	want := runtime.GOOS
	if want == "windows" {
		want = "win32"
	}
	if app.commands.Platform != want {
		t.Fatalf("commands.Platform = %q, want %q", app.commands.Platform, want)
	}
	if app.lifecycle.options.Platform != want {
		t.Fatalf("lifecycle platform = %q, want %q", app.lifecycle.options.Platform, want)
	}
	if got := processPlatform("windows"); got != "win32" {
		t.Fatalf("processPlatform(windows) = %q, want win32", got)
	}
	if got := processPlatform("darwin"); got != "darwin" {
		t.Fatalf("processPlatform(darwin) = %q, want darwin", got)
	}
}

// TestAppEndToEndLoop drives the app's main input loop end to end: an input
// queued from the editor reaches the session and the transcript.
func TestAppEndToEndLoop(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("run loop did not exit on cleanup after cancellation")
		}
	})

	// These deadlines must cover a loaded 2-core runner: the whole package took
	// 63 s there and init missed 6 s (CI 36266574631), and 95 s on a loaded
	// 4-core box under the full race gate. The condition is still required; only
	// the poll window scales with the machine.
	waitForConditionWithin(t, func() bool { return app.lifecycle.IsInitialized() }, 45*time.Second)
	// Wait for the run loop to reach its first beat before queueing, so the input
	// is read from the loop's select rather than racing startup.
	waitForConditionWithin(t, func() bool { return app.runner != nil && app.runner.LoopBeats() > 0 }, 45*time.Second)
	app.startup.QueueUserInput("hello from the smoke test")

	// The loop forwards the input to the session; with no model the prompt
	// errors, but the user message is recorded before the model call.
	waitForConditionWithin(t, func() bool {
		var sawUser, sawAssistant bool
		for _, message := range app.session.Messages() {
			switch typed := message.(type) {
			case *ai.UserMessage:
				if ai.ContentText(typed.Content, "") == "hello from the smoke test" {
					sawUser = true
				}
			case *ai.AssistantMessage:
				if ai.ContentText(ai.StringOrBlocks{Blocks: typed.Content}, "") == "ack" {
					sawAssistant = true
				}
			}
		}
		return sawUser && sawAssistant
	}, 60*time.Second)

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("run loop did not exit after cancellation")
	}
}

func newTestApp(t *testing.T) (*App, func()) {
	t.Helper()
	return newTestAppConfigured(t, false, nil)
}

// newTestAppPersisted is newTestApp with a session file, for commands that need
// one (handoff).
func newTestAppPersisted(t *testing.T) (*App, func()) {
	t.Helper()
	return newTestAppConfigured(t, true, nil)
}

// newTestAppConfigured builds a test app, with a session file when persist is
// set, and a hook that adjusts the
// settings and app options before NewApp composes the object graph.
//
// A setting the SESSION reads at creation (the goal feature, D496) must be in
// place before CreateAgentSession, so newTestAppSessionSettings exists for that.
// pi v1.10.0 (23b38e60d) packages/tui/src/components/editor.ts constructor
// clamps a stored autocompleteMaxVisible of 0 to the 3-item minimum. The app
// passes the settings getter straight into Go's zero-valued option, where 0
// means "omitted, use 5", so the SettingsManager path must clamp it first.
func TestAppClampsZeroAutocompleteMaxVisibleFromSettings(t *testing.T) {
	app, cleanup := newTestAppConfigured(t, false, func(_ *coding.SettingsManager, options *AppOptions) {
		agentDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(agentDir, "settings.json"),
			[]byte(`{"autocompleteMaxVisible":0}`), 0o600); err != nil {
			t.Fatal(err)
		}
		options.Settings = coding.NewSettingsManagerFromFiles(options.Cwd, agentDir, coding.SettingsManagerCreateOptions{})
	})
	defer cleanup()
	if got := app.defaultEditor.AutocompleteMaxVisible(); got != 3 {
		t.Fatalf("AutocompleteMaxVisible = %d, want 3 for stored zero", got)
	}
}

func newTestAppConfigured(t testing.TB, persist bool, configure func(*coding.SettingsManager, *AppOptions)) (*App, func()) {
	return newTestAppWithSessionSettings(t, persist, nil, configure)
}

// newTestAppWithSessionSettings is newTestAppConfigured with a hook that runs
// BEFORE the session is created, for settings the session reads at creation
// (the goal feature, D496, decides whether the controller exists at all).
func newTestAppWithSessionSettings(t testing.TB, persist bool, sessionSettings func(*coding.SettingsManager), configure func(*coding.SettingsManager, *AppOptions)) (*App, func()) {
	t.Helper()
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	dark := "dark"
	InitTheme(dark, false)

	appKeybindings := NewAppKeybindingsManager(nil, "")
	previous := tui.GetKeybindings()
	tui.SetKeybindings(appKeybindings.KeybindingsManager)
	t.Cleanup(func() { tui.SetKeybindings(previous) })

	dir := t.TempDir()
	refresh := false
	credentials := ai.NewInMemoryCredentialStore()
	if _, err := credentials.Modify(context.Background(), "anthropic", func(*ai.Credential) (*ai.Credential, error) {
		return &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "test-key"}}, nil
	}); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	runtime, err := coding.CreateModelRuntime(coding.CreateModelRuntimeOptions{
		Credentials: credentials, RefreshOnCreate: &refresh,
	})
	if err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	anthropicModels := runtime.GetModels("anthropic")
	if len(anthropicModels) == 0 {
		t.Fatal("no anthropic models in the catalog")
	}
	settings := coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{})
	sessions := coding.NewSessionManager(dir, &coding.SessionManagerOptions{Persist: &persist})
	fauxModel := anthropicModels[0]
	if sessionSettings != nil {
		sessionSettings(settings)
	}
	created, err := coding.CreateAgentSession(context.Background(), &coding.CreateAgentSessionOptions{
		Cwd: dir, AgentDir: dir, Model: fauxModel, StreamFn: ackStreamFn,
		SessionManager: sessions, ModelRuntime: runtime, SettingsManager: settings,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	appOptions := AppOptions{
		Cwd:                 dir,
		AgentDir:            dir,
		Terminal:            &fakeRendererTerminal{width: 80, height: 24},
		TuiMode:             "regular",
		Version:             "1.0.0",
		AppName:             "pi",
		QuietStartup:        coding.QuietStartupSetting{Enabled: true},
		Settings:            settings,
		Session:             created.Session,
		Runtime:             runtime,
		SessionMgr:          sessions,
		Keybindings:         appKeybindings,
		InitialThemeSetting: &dark,
		Exit:                func(int) {},
		RegisterSignal:      func(os.Signal, func()) func() { return func() {} },
	}
	if configure != nil {
		configure(settings, &appOptions)
	}
	app := NewApp(appOptions)

	cleanup := func() {
		app.lifecycle.UnregisterSignalHandlers()
	}
	// Close stops the app's workers (the footer's git watcher, the off-loop
	// queues) so a test cannot leave them running (internal/leakcheck).
	t.Cleanup(app.Close)
	return app, cleanup
}

// waitForConditionWithin polls until the condition holds or the deadline
// passes (a longer deadline than the shared helper for the end-to-end loop,
// which runs under heavy suite load).
func waitForConditionWithin(t *testing.T, condition func() bool, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	// A timeout is either genuine machine starvation or a stalled loop; the
	// dump makes the difference visible in CI output.
	buffer := make([]byte, 1<<20)
	t.Logf("goroutines at timeout:\n%s", buffer[:runtime.Stack(buffer, true)])
	t.Fatal("condition not met before timeout")
}

// waitForRenderQuiet waits until no paint has landed for quiet, then returns.
// Startup paints are not bounded by a fixed sleep: under load they can arrive
// later than any guess, and a test that measures paint counts afterwards would
// count them.
func waitForRenderQuiet(t *testing.T, ui tui.TUI, quiet time.Duration, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	last := ui.RenderCount()
	stableSince := time.Now()
	for time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		current := ui.RenderCount()
		if current != last {
			last = current
			stableSince = time.Now()
			continue
		}
		if time.Since(stableSince) >= quiet {
			return
		}
	}
	t.Fatalf("paints never settled for %s", quiet)
}

// renderAppChat renders the chat without racing the app's loop: when the loop
// is running it executes the render on the loop goroutine (the containers are
// loop-owned since the container lock was removed); otherwise nothing else
// paints and the test renders directly.
func renderAppChat(app *App) string {
	done := make(chan []string, 1)
	app.ui.Post(func() {
		lines := app.chat.Render(80)
		select {
		case done <- lines:
		default:
		}
	})
	select {
	case lines := <-done:
		return coding.StripAnsi(strings.Join(lines, "\n"))
	case <-time.After(200 * time.Millisecond):
		// No loop consumer: render from the test goroutine.
		lines := app.chat.Render(80)
		return coding.StripAnsi(strings.Join(lines, "\n"))
	}
}

func (h *inputDeadlineHost) NextInputFlushDeadline() (time.Time, bool) {
	return h.buffer.PendingTimeout()
}

func (h *inputDeadlineHost) FlushPendingInput() {
	h.input = append(h.input, h.buffer.FlushExpired(time.Now())...)
}

// The composed app's resume message is the reference's two-line shape.
func TestAppResumeMessageIsTwoLines(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	message := app.lifecycle.options.FormatResumeMessage("pier --session abc")
	want := "\x1b[2mTo resume this session:\x1b[22m\npier --session abc"
	if message != want {
		t.Fatalf("resume message = %q, want %q", message, want)
	}
}

// pi v1.5.2 (b4afdddf) extensions/mcp/cli.ts:159-164 reads an `auth.provider` token
// through the model runtime and catches a missing or unrefreshable credential,
// returning undefined so the request goes out without an Authorization header and the
// server's 401 reports that sign-in is needed. The port returned the error, which failed
// the MCP connection before any request was sent.
func TestProviderTokenFailureSendsNoToken(t *testing.T) {
	failing := providerTokenStub{resolution: nil, err: errors.New("no credential")}
	if got, err := providerTokenFromRuntime(context.Background(), failing, "openai"); err != nil || got != "" {
		t.Fatalf("failed credential = %q err = %v, want an empty token and no error", got, err)
	}
	if got, err := providerTokenFromRuntime(context.Background(), providerTokenStub{}, "openai"); err != nil || got != "" {
		t.Fatalf("nil resolution = %q err = %v, want an empty token and no error", got, err)
	}
	ok := providerTokenStub{resolution: &ai.AuthResult{Auth: ai.ModelAuth{APIKey: "sk-1"}}}
	if got, err := providerTokenFromRuntime(context.Background(), ok, "openai"); err != nil || got != "sk-1" {
		t.Fatalf("resolved credential = %q err = %v, want sk-1", got, err)
	}
}

type providerTokenStub struct {
	resolution *ai.AuthResult
	err        error
}

func (s providerTokenStub) GetAuth(string, *coding.ModelRuntimeAuthOverrides) (*ai.AuthResult, error) {
	return s.resolution, s.err
}

// ackStreamFn answers every prompt with a done Anthropic-API "ack" message.
func ackStreamFn(model *ai.Model, _ ai.TranscriptContext, _ *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	stream := ai.NewAssistantMessageEventStream()
	go func() {
		message := &ai.AssistantMessage{
			API: ai.APIAnthropicMessages, Provider: model.Provider, Model: model.ID,
			Content: ai.ContentList{ai.TextContent{Text: "ack"}}, StopReason: ai.StopStop,
		}
		stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: message})
	}()
	return stream
}

// The primary session is built by the command before the app exists, so it has
// no scheduler when it is created. The app must adopt it, or the scheduling tools
// are never registered and /tools cannot show them.
func TestAppAdoptsLoopSchedulerOnThePrimarySession(t *testing.T) {
	// The loop feature is opt-in (D496), and this test is about its scheduler.
	app, cleanup := newTestAppConfigured(t, false, func(settings *coding.SettingsManager, _ *AppOptions) {
		settings.SetLoopFeatureEnabled(true)
	})
	defer cleanup()
	if app.loopScheduler == nil {
		t.Fatal("the app has no loop scheduler")
	}
	registered := map[string]bool{}
	for _, name := range app.session.ToolNames() {
		registered[name] = true
	}
	active := map[string]bool{}
	for _, name := range app.session.GetActiveToolNames() {
		active[name] = true
	}
	for _, name := range []string{"get_loop", "set_loop"} {
		if !registered[name] {
			t.Errorf("%s is not registered, so /tools cannot list it", name)
		}
		if !active[name] {
			t.Errorf("%s is registered but not active, so the agent cannot call it", name)
		}
	}
	// Rendered, not just registered: /tools reads the same registry, so a row
	// that is missing there is what the user actually fails to see.
	selector := NewToolSettingsSelector(app.settingsW.toolToggles(), func(string, bool) {}, func() {})
	rendered := strings.Join(selector.Render(100), "\n")
	for _, name := range []string{"get_loop", "set_loop"} {
		if !strings.Contains(rendered, name) {
			t.Errorf("/tools does not render %s:\n%s", name, rendered)
		}
	}
}

// A session whose loop feature is off registers no scheduling tools at all, so
// /tools does not offer a tool the feature would refuse to honour.
func TestAppSkipsLoopToolsWhenTheFeatureIsOff(t *testing.T) {
	app, cleanup := newTestAppConfigured(t, false, func(settings *coding.SettingsManager, options *AppOptions) {
		settings.SetLoopFeatureEnabled(false)
	})
	defer cleanup()
	for _, name := range app.session.ToolNames() {
		if name == "set_loop" || name == "get_loop" {
			t.Fatalf("%s is registered although the loop feature is off", name)
		}
	}
}

// The loop feature is opt-in, so the first toggle in /features turns it on. A
// session built while it was off has no scheduler and registered no scheduling
// tools, so enabling the row has to hand the session the app's scheduler: it
// stored the setting and applied it to the session, which returned early with
// nothing to register, and /tools stayed without the loop tool
// while /loop reported itself enabled (D537).
func TestEnablingTheLoopFeatureInFeaturesAddsTheTools(t *testing.T) {
	app, cleanup := newTestAppConfigured(t, false, func(settings *coding.SettingsManager, options *AppOptions) {
		settings.SetLoopFeatureEnabled(false)
	})
	defer cleanup()
	app.settingsW.HandleFeatureChange("loop-feature", "true")

	registered := map[string]bool{}
	for _, name := range app.session.ToolNames() {
		registered[name] = true
	}
	active := map[string]bool{}
	for _, name := range app.session.GetActiveToolNames() {
		active[name] = true
	}
	if !app.settings.GetLoopFeatureEnabled() {
		t.Fatal("the toggle did not persist")
	}
	for _, name := range []string{"get_loop", "set_loop"} {
		if !registered[name] {
			t.Errorf("%s is not registered after enabling the feature, so /tools cannot list it", name)
		}
		if !active[name] {
			t.Errorf("%s is registered but not active, so the agent cannot call it", name)
		}
	}
	// The agent's own scheduler must be the app's, or a job armed through the tool
	// fires on a calendar nobody reads (the same rule as the startup adoption).
	if got := app.session.AgentSession.LoopScheduler(); got != app.loopScheduler {
		t.Fatalf("the session kept scheduler %p, want the app's %p", got, app.loopScheduler)
	}
}

// The app must start its scheduler's timer loop. Without that a job is registered
// and listed by the loop tool but never fires, and every scheduler unit test still
// passes because they drive fireDue directly.
//
// The assertion is the scheduler's own running state rather than a real minute
// boundary: waiting for one made this test take 38 seconds, and the consequence
// being pinned is the started timer, not the clock's arithmetic.
func TestAppStartsTheLoopScheduler(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	if app.loopScheduler == nil {
		t.Fatal("the app has no loop scheduler")
	}
	if !app.loopScheduler.Running() {
		t.Fatal("the app created a scheduler but never started it, so no job can fire")
	}
	// Closing the app stops it, so a closed pier leaves no timer. Close nils the
	// field, so hold the pointer to ask afterwards. t.Cleanup(app.Close) is what
	// closes it, so call Close directly rather than relying on cleanup ordering.
	scheduler := app.loopScheduler
	app.Close()
	if scheduler.Running() {
		t.Fatal("closing the app left the scheduler running")
	}
}

// D576: the lower divider names an armed goal. The app reads it from the current
// session's controller at render time, so a session switch follows without
// rewiring, and a paused goal stops being named because nothing is pursuing it.
func TestAppShowsAnArmedGoalInTheLowerDivider(t *testing.T) {
	newRendererTestTheme(t)
	app, cleanup := newTestAppWithGoalFeature(t)
	defer cleanup()
	app.Init(context.Background())
	stop := startLoopApp(t, app)
	defer stop()

	// The editor is loop-owned, so the divider is rendered on the loop.
	divider := func() string {
		rendered := make(chan string, 1)
		app.ui.Post(func() {
			lines := app.defaultEditor.Render(80)
			if len(lines) == 0 {
				t.Error("editor rendered no lines")
				rendered <- ""
				return
			}
			rendered <- stripAnsiEscapes(lines[len(lines)-1])
		})
		select {
		case text := <-rendered:
			return text
		case <-time.After(2 * time.Second):
			t.Fatal("the divider render did not run on the loop")
			return ""
		}
	}
	submit := func(text string) {
		done := make(chan struct{})
		app.ui.Post(func() {
			defer close(done)
			app.submit.HandleSubmit(context.Background(), text)
		})
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("the submitted command did not run on the loop")
		}
	}

	if got := divider(); strings.Contains(got, "goal") {
		t.Fatalf("divider names a goal before one is set: %q", got)
	}
	submit("/goal set the maintenance pass ends green")
	waitForConditionWithin(t, app.goalArmed, 10*time.Second)
	if got := divider(); !strings.HasPrefix(got, "── goal ") {
		t.Fatalf("divider = %q, want it to name the armed goal", got)
	}
	submit("/goal pause")
	waitForConditionWithin(t, func() bool { return !app.goalArmed() }, 10*time.Second)
	if got := divider(); strings.Contains(got, "goal") {
		t.Fatalf("divider still names a paused goal: %q", got)
	}
}

// D578: the divider names a loop only while it is firing. A paused loop keeps
// its prompt and its slot, so it is still a loop the user can resume, but the
// divider reports what is running and /loop status is where "paused" shows.
func TestAppHidesAPausedLoopFromTheDivider(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	active := app.defaultEditor.LoopActive
	if active == nil {
		t.Fatal("the editor has no loop indicator")
	}
	if active() {
		t.Fatal("the divider names a loop before one is armed")
	}
	if _, err := app.loopScheduler.Add(time.Minute, "poll", 0); err != nil {
		t.Fatal(err)
	}
	if !active() {
		t.Fatal("the divider does not name a running loop")
	}
	if !app.loopScheduler.Pause() {
		t.Fatal("pause refused the running loop")
	}
	if active() {
		t.Fatal("the divider still names a paused loop")
	}
	if count := app.loopScheduler.Count(); count != 1 {
		t.Fatalf("loop count = %d, want the paused loop still armed", count)
	}
	if !app.loopScheduler.Resume() {
		t.Fatal("resume refused the paused loop")
	}
	if !active() {
		t.Fatal("the divider does not name a resumed loop")
	}
}

// D580: a loop notice raised while the agent is busy waits for the run to
// settle, so the run's own status updates cannot replace it before the user
// reads it. A later notice replaces an earlier one: the queue reports the loop's
// current state, not a history.
func TestLoopNoticeQueueDefersUntilTheRunSettles(t *testing.T) {
	var shown []string
	show := func(message string) { shown = append(shown, message) }
	var queue loopNoticeQueue

	queue.raise("The loop is paused.", true, show)
	if len(shown) != 0 {
		t.Fatalf("a busy raise showed %q at once", shown)
	}
	queue.flush(show)
	if !slices.Equal(shown, []string{"The loop is paused."}) {
		t.Fatalf("after the settle = %q", shown)
	}
	// Nothing is shown twice, and an idle raise is immediate.
	queue.flush(show)
	if len(shown) != 1 {
		t.Fatalf("a second flush repeated the notice: %q", shown)
	}
	queue.raise("The loop resumes.", false, show)
	if !slices.Equal(shown, []string{"The loop is paused.", "The loop resumes."}) {
		t.Fatalf("an idle raise = %q", shown)
	}
	// Paused then resumed during one run: the settle reports the final state.
	queue.raise("The loop is paused.", true, show)
	queue.raise("The loop resumes.", true, show)
	queue.flush(show)
	var last string
	if len(shown) > 0 {
		last = shown[len(shown)-1]
	}
	if len(shown) != 3 || last != "The loop resumes." {
		t.Fatalf("the deferred notice = %q (shown %q), want the final state once", last, shown)
	}
}

// newTestAppWithGoalFeature builds a test app with the goal feature enabled
// before the session is created, which is when D496 decides whether the goal
// controller and its tools exist at all.
func newTestAppWithGoalFeature(t *testing.T) (*App, func()) {
	return newTestAppWithSessionSettings(t, false, func(settings *coding.SettingsManager) {
		settings.SetGoalFeatureEnabled(true)
	}, nil)
}

// D870: selecting a background task scrolls the fullscreen transcript to the
// frame that is still ticking for that tool call.
func TestAppScrollsToBackgroundTaskFrame(t *testing.T) {
	app, cleanup := newTestAppB(t)
	defer cleanup()
	screen, ok := app.lifecycle.CurrentUI().(*tui.AltScreen)
	if !ok {
		t.Fatalf("UI = %T", app.lifecycle.CurrentUI())
	}
	screen.Start()

	for range 40 {
		app.chat.AddChild(tui.NewText("before the background call", 0, 0, nil))
	}
	frame := NewToolExecutionComponent("bash", "call-bg", json.RawMessage(`{}`), ToolExecutionOptions{}, nil, app.ui, "")
	app.chat.AddChild(frame)
	for range 60 {
		app.chat.AddChild(tui.NewText("after the background call", 0, 0, nil))
	}
	app.events.pendingTools["call-bg"] = frame
	app.ui.RenderNow(false)

	want := 0
	_, chatLayout := app.chat.MouseLayout()
	for _, child := range chatLayout {
		if tui.SameComponent(child.Component, frame) {
			break
		}
		want += child.Height
	}
	_, documentLayout := app.documentContainer.MouseLayout()
	lastDocument := app.documentContainer.Children[len(app.documentContainer.Children)-1]
	for _, child := range documentLayout {
		if tui.SameComponent(child.Component, lastDocument) {
			break
		}
		want += child.Height
	}

	if !app.scrollToBackgroundTask("call-bg") {
		t.Fatal("scrollToBackgroundTask did not find the frame")
	}
	scroll := app.transcriptScrollView
	if got := scroll.ScrollTop(); got != want {
		t.Fatalf("ScrollTop = %d, want %d", got, want)
	}
	if scroll.IsFollowingEnd() {
		t.Fatal("scrolling to a background task left follow-end on")
	}
}
