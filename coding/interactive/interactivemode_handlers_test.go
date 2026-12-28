package interactive

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"testing"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// handlerTestSession implements KeySession and SubmitSession.
type handlerTestSession struct {
	fakeQueue
	streaming          bool
	bashRunning        bool
	compacting         bool
	bashAborts         int
	abortCalls         int
	prompts            []string
	promptErr          error
	streamingBehaviors []string
	thinking           ai.ThinkingLevel
	// abortWaits counts the waits for idle. A test that sees it rise after an
	// Escape press knows the handler waited on the UI loop (D168).
	abortWaits int
}

func (s *handlerTestSession) Steer(ai.Message)    {}
func (s *handlerTestSession) FollowUp(ai.Message) {}
func (s *handlerTestSession) QueueWhileRunning(string, bool) bool {
	return false
}
func (s *handlerTestSession) Abort(context.Context) {
	s.abortCalls++
	s.abortWaits++
}

// AbortAsync is the loop-safe half of Abort: it signals without waiting.
func (s *handlerTestSession) AbortAsync() { s.abortCalls++ }
func (s *handlerTestSession) CycleThinkingLevel(coding.ModelMutationOptions) (ai.ThinkingLevel, bool) {
	return s.thinking, s.thinking != ""
}
func (s *handlerTestSession) CycleModel(context.Context, string, coding.ModelMutationOptions) (*coding.ModelCycleResult, error) {
	return nil, nil
}
func (s *handlerTestSession) ScopedModels() []coding.ScopedModel { return nil }
func (s *handlerTestSession) SupportsThinking() bool             { return true }
func (s *handlerTestSession) ThinkingLevel() ai.ThinkingLevel    { return s.thinking }

func (s *handlerTestSession) IsStreaming() bool   { return s.streaming }
func (s *handlerTestSession) IsBashRunning() bool { return s.bashRunning }
func (s *handlerTestSession) IsCompacting() bool  { return s.compacting }
func (s *handlerTestSession) AbortBash()          { s.bashAborts++ }
func (s *handlerTestSession) Prompt(_ context.Context, text string, options *coding.PromptOptions) error {
	s.prompts = append(s.prompts, text)
	behavior := ""
	if options != nil {
		behavior = options.StreamingBehavior
	}
	s.streamingBehaviors = append(s.streamingBehaviors, behavior)
	return s.promptErr
}

func newHandlerTestWiring(t *testing.T) (*KeyWiring, *SubmitWiring, *handlerTestSession, *CustomEditor) {
	t.Helper()
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	settings := coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{})
	editor := NewCustomEditor(editorTestHost{}, tui.EditorTheme{}, NewAppKeybindingsManager(nil, ""), CustomEditorOptions{})
	session := &handlerTestSession{}
	queue := NewQueueController(nil, session, settings, editor, &tui.Container{}, &tui.Container{})

	keys := &KeyWiring{Session: session, Editor: editor, Settings: settings, Queue: queue}
	submit := &SubmitWiring{Editor: editor, Session: session, Settings: settings, Queue: queue}
	return keys, submit, session, editor
}

// TestKeyWiringEscape covers the escape handler branches.
func TestKeyWiringEscape(t *testing.T) {
	keys, _, session, editor := newHandlerTestWiring(t)
	now := int64(1000)
	keys.SetupKeyHandlers(func() int64 { return now })

	// Streaming: restores the queue and aborts.
	session.streaming = true
	session.steering = []string{"queued"}
	editor.OnEscape()
	if session.abortCalls != 1 {
		t.Fatalf("abort calls = %d", session.abortCalls)
	}
	if editor.GetText() != "queued" {
		t.Fatalf("editor = %q", editor.GetText())
	}
	session.streaming = false

	// Bash running: aborts bash.
	session.bashRunning = true
	editor.OnEscape()
	if session.bashAborts != 1 {
		t.Fatalf("bash aborts = %d", session.bashAborts)
	}
	session.bashRunning = false

	// Bash mode: clears the editor and exits the mode.
	keys.Queue.SetBashMode(true)
	editor.SetText("!ls")
	editor.OnEscape()
	if editor.GetText() != "" || keys.Queue.IsBashMode() {
		t.Fatalf("bash mode not cleared: %q", editor.GetText())
	}

	// Double escape with an empty editor triggers the configured action.
	treeShown := 0
	keys.ShowTreeSelector = func() { treeShown++ }
	editor.SetText("")
	editor.OnEscape()
	if treeShown != 0 {
		t.Fatal("tree shown on the first escape")
	}
	now += 100
	editor.OnEscape()
	if treeShown != 1 {
		t.Fatalf("tree shown = %d", treeShown)
	}
	// The timestamp resets, so a third escape starts over.
	editor.OnEscape()
	if treeShown != 1 {
		t.Fatalf("tree shown = %d", treeShown)
	}

	// The fork action uses the user-message selector.
	keys.Settings.SetDoubleEscapeAction("fork")
	forkShown := 0
	keys.ShowUserMessageSelector = func() { forkShown++ }
	editor.SetText("")
	editor.OnEscape()
	now += 100
	editor.OnEscape()
	if forkShown != 1 {
		t.Fatalf("fork shown = %d", forkShown)
	}

	// "none" disables the action.
	keys.Settings.SetDoubleEscapeAction("none")
	editor.SetText("")
	editor.OnEscape()
	now += 100
	editor.OnEscape()
	if treeShown+forkShown != 2 {
		t.Fatal("action ran with none")
	}
}

// A nil clock seam still means the wall clock, as upstream's Date.now().
// Treating it as 0 made the first empty-editor Escape look like a second
// press (0 - 500ms initial stamp < 500) and ran the double-escape action.
func TestKeyWiringEscapeWithoutClockUsesWallTime(t *testing.T) {
	keys, _, _, editor := newHandlerTestWiring(t)
	keys.Settings.SetDoubleEscapeAction("tree")
	trees := 0
	keys.ShowTreeSelector = func() { trees++ }
	keys.SetupKeyHandlers(nil)
	editor.SetText("")
	editor.OnEscape()
	if trees != 0 {
		t.Fatalf("first Escape opened the tree selector %d times", trees)
	}
}

// TestEscapeHandlerDoesNotWaitForIdle pins D168: pressing Escape while a turn is
// streaming restores the queue into the editor and then aborts, and the abort
// must not wait for the session to go idle — this handler runs on the UI loop, so
// the wait froze every later keystroke for as long as the turn took to unwind
// (188 ms measured mid-turn).
func TestEscapeHandlerDoesNotWaitForIdle(t *testing.T) {
	keys, _, session, editor := newHandlerTestWiring(t)
	keys.SetupKeyHandlers(nil)
	session.streaming = true
	session.steering = []string{"queued"}

	editor.OnEscape()

	if session.abortCalls != 1 {
		t.Fatalf("abort calls = %d, want the abort signalled", session.abortCalls)
	}
	if session.abortWaits != 0 {
		t.Fatal("the escape handler waited for the session to go idle, which blocks the UI loop")
	}
	if got := editor.GetText(); got != "queued" {
		t.Fatalf("editor = %q, want the restored queue", got)
	}
}

// D584: Escape pauses a firing loop, whether it interrupts a run or lands on an
// idle, empty editor: the loop is the thing that asked for the run the user just
// stopped, so leaving it armed would start another one unasked. Escape that only
// leaves bash mode or merely sits in typed text is not an interrupt, so it
// pauses nothing.
func TestKeyWiringEscapePausesTheLoop(t *testing.T) {
	for _, tc := range []struct {
		name      string
		streaming bool
		text      string
		bashMode  bool
		wantPause bool
	}{
		{name: "interrupting a run", streaming: true, wantPause: true},
		{name: "idle with an empty editor", wantPause: true},
		{name: "idle with typed text", text: "half a message", wantPause: false},
		{name: "leaving bash mode", text: "!ls", bashMode: true, wantPause: false},
	} {
		keys, _, session, editor := newHandlerTestWiring(t)
		now := int64(1000)
		keys.SetupKeyHandlers(func() int64 { return now })
		pauses := 0
		keys.PauseLoop = func() { pauses++ }
		session.streaming = tc.streaming
		keys.Queue.SetBashMode(tc.bashMode)
		editor.SetText(tc.text)
		editor.OnEscape()
		if got := pauses > 0; got != tc.wantPause {
			t.Errorf("%s: paused=%v, want %v", tc.name, got, tc.wantPause)
		}
	}
}

// The real seam, not a stand-in: Escape pauses the app's own scheduler, so an
// interval loop stops firing after the user interrupts it. The notice is the
// pause command's, so Escape says what it did.
func TestAppEscapePausesTheArmedLoop(t *testing.T) {
	app, cleanup := newTestAppConfigured(t, false, func(settings *coding.SettingsManager, _ *AppOptions) {
		settings.SetLoopFeatureEnabled(true)
	})
	defer cleanup()
	keys := newKeyWiring(app)
	keys.Settings.SetDoubleEscapeAction("none")
	if _, err := app.loopScheduler.Add(1*60*1000000000, "poll the deploy", 0); err != nil {
		t.Fatal(err)
	}
	keys.HandleEscape(func() int64 { return 1000 })
	if app.loopScheduler.Active() {
		t.Fatal("Escape left the loop firing")
	}
	if job, ok := app.loopScheduler.Job(); !ok || !job.Paused {
		t.Fatalf("job = %+v (present %v), want the loop paused and kept", job, ok)
	}
	if got := app.transcript.lastStatusMessage; got != "The loop is paused. /loop resume starts it again." {
		t.Fatalf("status = %q, want the pause notice", got)
	}

	// A loop that is not firing is not reported: an idle Escape with no loop
	// must stay silent instead of answering "No loop is running." every press.
	app.loopScheduler.Clear()
	app.transcript.lastStatusMessage = ""
	keys.HandleEscape(func() int64 { return 2000 })
	if got := app.transcript.lastStatusMessage; got != "" {
		t.Fatalf("Escape with no loop reported %q", got)
	}
}

// TestKeyWiringActions covers the app action registration.
func TestKeyWiringActions(t *testing.T) {
	keys, _, _, editor := newHandlerTestWiring(t)
	actions := map[string]int{}
	keys.OnClear = func() { actions["clear"]++ }
	keys.OnExit = func() { actions["exit"]++ }
	keys.OnSuspend = func() { actions["suspend"]++ }
	keys.OnThinkingCycle = func() { actions["thinking"]++ }
	keys.OnModelCycleForward = func() { actions["forward"]++ }
	keys.OnToolsExpand = func() { actions["tools"]++ }
	keys.SetupKeyHandlers(nil)

	// The ctrl+c binding maps to app.clear.
	editor.HandleInput("\x03")
	if actions["clear"] != 1 {
		t.Fatalf("actions = %v", actions)
	}
	// ctrl+d maps to app.exit via OnCtrlD.
	editor.HandleInput("\x04")
	if actions["exit"] != 1 {
		t.Fatalf("actions = %v", actions)
	}
	// Reference: pi v1.7.0 (fb0fe823),
	// modes/interactive/components/custom-editor.ts:128-135 only exits when the
	// editor is empty; with text it falls through to the editor, where the key
	// is tui.editor.deleteCharForward. The cursor sits at offset 0 after SetText,
	// so nothing is to its right and the text is unchanged — the point is that
	// the app did not exit.
	editor.SetText("draft")
	editor.HandleInput("\x04")
	if actions["exit"] != 1 {
		t.Fatalf("ctrl+d with text exited: actions = %v", actions)
	}
	editor.SetText("")
	// ctrl+z suspends. Windows leaves app.suspend unbound (there is no SIGTSTP),
	// so the binding is asserted only where it exists.
	if runtime.GOOS != "windows" {
		editor.HandleInput("\x1a")
		if actions["suspend"] != 1 {
			t.Fatalf("actions = %v", actions)
		}
	}
	// ctrl+o toggles tools.
	editor.HandleInput("\x0f")
	if actions["tools"] != 1 {
		t.Fatalf("actions = %v", actions)
	}
	// ctrl+t toggles thinking.
	keys.OnThinkingToggle = func() { actions["thinkingToggle"]++ }
	keys.SetupKeyHandlers(nil)
	editor.HandleInput("\x14")
	if actions["thinkingToggle"] != 1 {
		t.Fatalf("actions = %v", actions)
	}
	// alt+enter queues a follow-up (app.message.followUp) and alt+up restores
	// the queued messages (app.message.dequeue); both reached the editor before
	// they were wired, so the key never did anything.
	keys.OnFollowUp = func() { actions["followUp"]++ }
	keys.OnDequeue = func() { actions["dequeue"]++ }
	keys.SetupKeyHandlers(nil)
	// The follow-up and dequeue bindings are platform-keyed (upstream
	// keybindings.ts: ctrl+q / alt+q where windowsKeybindings, alt+enter / alt+up
	// otherwise), so drive the binding this platform actually defines.
	followUpInput, dequeueInput := "\x1b\r", "\x1bp"
	if runtime.GOOS == "windows" {
		followUpInput, dequeueInput = "\x11", "\x1bq"
	}
	editor.HandleInput(followUpInput)
	if actions["followUp"] != 1 {
		t.Fatalf("the follow-up key did not reach OnFollowUp: %v", actions)
	}
	editor.HandleInput(dequeueInput)
	if actions["dequeue"] != 1 {
		t.Fatalf("the dequeue key did not reach OnDequeue: %v", actions)
	}
	// The onChange handler toggles bash mode.
	editor.SetText("!ls")
	editor.HandleInput("x")
	if !keys.Queue.IsBashMode() {
		t.Fatal("bash mode not detected from the editor text")
	}
}

// TestSubmitCommandDispatch covers the slash-command chain.
func TestSubmitCommandDispatch(t *testing.T) {
	_, submit, _, editor := newHandlerTestWiring(t)
	calls := []string{}
	submit.Handlers.ShowSettingsSelector = func() { calls = append(calls, "settings") }
	submit.Handlers.ShowFeatureSettingsSelector = func() { calls = append(calls, "features") }
	submit.Handlers.ShowToolsSelector = func() { calls = append(calls, "tools") }
	submit.Handlers.HandleLoopCommand = func(args string) { calls = append(calls, "loop:"+args) }
	submit.Handlers.HandleTasksCommand = func() { calls = append(calls, "tasks") }
	submit.Handlers.HandleModelCommand = func(search string) error { calls = append(calls, "model:"+search); return nil }
	submit.Handlers.HandleThinkingCommand = func(search string) { calls = append(calls, "thinking:"+search) }
	submit.Handlers.HandleNameCommand = func(text string) { calls = append(calls, "name") }
	submit.Handlers.ShowTreeSelector = func() { calls = append(calls, "tree") }
	submit.Handlers.HandleLoginCommand = func(providerRef string) error { calls = append(calls, "login:"+providerRef); return nil }
	submit.Handlers.ShowOAuthSelector = func(mode string) { calls = append(calls, "oauth:"+mode) }
	submit.Handlers.HandleCompactCommand = func(instructions string) error { calls = append(calls, "compact:"+instructions); return nil }
	submit.Handlers.Shutdown = func() error { calls = append(calls, "quit"); return nil }

	inputs := []string{
		"/settings", "/features", "/tools", "/loop", "/loop 5m check", "/tasks", "/model", "/model gpt", "/thinking high",
		"/name", "/tree", "/login", "/login anthropic", "/logout", "/compact", "/compact now", "/quit",
	}
	for _, input := range inputs {
		editor.SetText(input)
		submit.HandleSubmit(context.Background(), input)
	}
	want := []string{
		"settings", "features", "tools", "loop:", "loop:5m check", "tasks", "model:", "model:gpt", "thinking:high",
		"name", "tree", "login:", "login:anthropic", "oauth:logout", "compact:", "compact:now", "quit",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	// The editor is cleared for every command.
	if editor.GetText() != "" {
		t.Fatalf("editor = %q", editor.GetText())
	}
}

// TestSubmitBashAndQueues covers the bash/compaction/streaming branches.
func TestSubmitBashAndQueues(t *testing.T) {
	keys, submit, session, editor := newHandlerTestWiring(t)
	bashCalls := []string{}
	submit.Handlers.HandleBashCommand = func(command string, exclude bool) error {
		suffix := ""
		if exclude {
			suffix = "!"
		}
		bashCalls = append(bashCalls, command+suffix)
		return nil
	}
	warnings := []string{}
	submit.ShowWarning = func(message string) { warnings = append(warnings, message) }
	submit.RequestRender = func() {}

	// Bash commands (normal and excluded).
	submit.HandleSubmit(context.Background(), "!ls -la")
	submit.HandleSubmit(context.Background(), "!!rm -rf /")
	if len(bashCalls) != 2 || bashCalls[0] != "ls -la" || bashCalls[1] != "rm -rf /!" {
		t.Fatalf("bash calls = %v", bashCalls)
	}

	// A running bash command warns and restores the text. The warning names the
	// key bound to app.interrupt (interactive-mode.ts keyText("app.interrupt")),
	// so a user who rebinds the interrupt key reads the key they actually press.
	session.bashRunning = true
	editor.SetText("")
	submit.HandleSubmit(context.Background(), "!pwd")
	if editor.GetText() != "!pwd" || len(bashCalls) != 2 {
		t.Fatalf("editor = %q, bash calls = %v", editor.GetText(), bashCalls)
	}
	wantWarning := "A bash command is already running. Press " + KeyText("app.interrupt") + " to cancel it first."
	if len(warnings) != 1 || warnings[0] != wantWarning {
		t.Fatalf("warnings = %v, want %q", warnings, wantWarning)
	}
	session.bashRunning = false

	// Compaction queues the message for after compaction (upstream
	// queueCompactionMessage, steer mode). A raw Prompt would be rejected by
	// the session while compaction is in progress and the message would be
	// silently dropped.
	session.compacting = true
	promptsBefore := len(session.prompts)
	submit.HandleSubmit(context.Background(), "during compaction")
	queued := keys.Queue.CompactionQueuedMessages()
	if len(queued) != 1 || queued[0].Text != "during compaction" || queued[0].Mode != "steer" {
		t.Fatalf("queued = %v", queued)
	}
	if len(session.prompts) != promptsBefore {
		t.Fatalf("prompts = %v (message must not be submitted while compacting)", session.prompts)
	}
	if editor.GetText() != "" {
		t.Fatalf("editor = %q", editor.GetText())
	}
	session.compacting = false

	// Streaming steers.
	session.streaming = true
	submit.HandleSubmit(context.Background(), "steer me")
	if want := []string{"steer"}; !slices.Equal(session.streamingBehaviors, want) {
		t.Fatalf("behaviors = %v, want %v", session.streamingBehaviors, want)
	}
	// A rejected steer is reported, not dropped. Upstream
	// interactive-mode.ts (v1.7.0) awaits prompt() with no handler (an
	// unhandled rejection); the port shows the error like the Alt+Enter
	// follow-up in QueueController.
	var shown []string
	submit.ShowError = func(message string) { shown = append(shown, message) }
	session.promptErr = errors.New("steer rejected")
	submit.HandleSubmit(context.Background(), "steer again")
	if len(shown) != 1 || shown[0] != "steer rejected" {
		t.Fatalf("shown = %v", shown)
	}
	if want := []string{"steer", "steer"}; !slices.Equal(session.streamingBehaviors, want) {
		t.Fatalf("behaviors = %v, want %v", session.streamingBehaviors, want)
	}
	session.promptErr = nil
	session.streaming = false

	// A normal submission calls OnInput and records history.
	var received []string
	submit.OnInput = func(text string) { received = append(received, text) }
	submit.HandleSubmit(context.Background(), "normal message")
	if len(received) != 1 || received[0] != "normal message" {
		t.Fatalf("received = %v", received)
	}
	editor.HandleInput("\x1b[A")
	if editor.GetText() != "normal message" {
		t.Fatalf("history = %q", editor.GetText())
	}

	// Without OnInput the text is queued.
	pending := []string{}
	submit.OnInput = nil
	submit.PendingUserInputs = &pending
	submit.HandleSubmit(context.Background(), "queued input")
	if len(pending) != 1 || pending[0] != "queued input" {
		t.Fatalf("pending = %v", pending)
	}
}

// TestSubmitStartup covers the startup submit.
func TestSubmitStartup(t *testing.T) {
	_, submit, _, editor := newHandlerTestWiring(t)
	statuses := []string{}
	submit.ShowStatus = func(message string) { statuses = append(statuses, message) }
	submit.HandleStartupSubmit("early text")
	if editor.GetText() != "early text" {
		t.Fatalf("editor = %q", editor.GetText())
	}
	if len(statuses) != 1 || statuses[0] != "Startup is still in progress" {
		t.Fatalf("statuses = %v", statuses)
	}
}

// TestSubmitEmpty covers the empty submission.
func TestSubmitEmpty(t *testing.T) {
	_, submit, session, _ := newHandlerTestWiring(t)
	submit.HandleSubmit(context.Background(), "   ")
	if len(session.prompts) != 0 {
		t.Fatal("empty submission prompted")
	}
}

// ctrl+t has to toggle the state the app actually renders from. The handler
// used to hand the toggle a copy of the display flag, so the second press read
// the stale value back and produced the same state again — the setting stuck
// after the first press instead of toggling.
func TestThinkingToggleRoundTrips(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	wiring := newKeyWiring(app)
	before := app.settings.GetHideThinkingBlock()
	if app.display.HideThinkingBlock != before {
		t.Fatalf("display %v and settings %v disagree before toggling", app.display.HideThinkingBlock, before)
	}

	wiring.OnThinkingToggle()
	if got := app.settings.GetHideThinkingBlock(); got == before {
		t.Errorf("the setting did not toggle: %v", got)
	}
	if app.display.HideThinkingBlock == before {
		t.Errorf("the live display state did not toggle: %v", app.display.HideThinkingBlock)
	}

	wiring.OnThinkingToggle()
	if got := app.settings.GetHideThinkingBlock(); got != before {
		t.Errorf("the second press did not toggle back: %v, want %v", got, before)
	}
	if app.display.HideThinkingBlock != before {
		t.Errorf("the live display state did not toggle back: %v", app.display.HideThinkingBlock)
	}
}

// The two toggles are separate keys and must not fight over the same switch.
func TestToolsExpandToggleRoundTrips(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	wiring := newKeyWiring(app)
	before := app.display.ToolOutputExpanded

	wiring.OnToolsExpand()
	if app.display.ToolOutputExpanded == before {
		t.Errorf("the display state did not toggle: %v", app.display.ToolOutputExpanded)
	}
	wiring.OnToolsExpand()
	if app.display.ToolOutputExpanded != before {
		t.Errorf("the second press did not toggle back: %v", app.display.ToolOutputExpanded)
	}
}

// Upstream trims the submission with String.trim, which keeps U+0085 (unlike
// strings.TrimSpace).
func TestSubmitKeepsJSWhitespace(t *testing.T) {
	_, submit, _, _ := newHandlerTestWiring(t)
	var received []string
	submit.OnInput = func(text string) { received = append(received, text) }
	submit.HandleSubmit(context.Background(), "\u0085message")
	if len(received) != 1 || received[0] != "\u0085message" {
		t.Fatalf("received = %v", received)
	}
}

// Upstream detects bash mode with text.trimStart(), so a U+FEFF prefix is
// ignored.
func TestBashModeTrimsLeadingJSSpace(t *testing.T) {
	keys, _, _, editor := newHandlerTestWiring(t)
	keys.SetupKeyHandlers(nil)
	editor.SetText("\uFEFF!ls")
	editor.HandleInput("x")
	if !keys.Queue.IsBashMode() {
		t.Fatal("bash mode not detected through a U+FEFF prefix")
	}
}

// SetupKeyHandlers installs the editor's Ctrl-D and paste-image hooks only when
// the wiring supplies them; inverting either nil check leaves the editor's hook
// unset, so the action silently does nothing.
func TestKeyWiringInstallsCtrlDAndPasteImage(t *testing.T) {
	keys, _, _, editor := newHandlerTestWiring(t)
	exits, pastes := 0, 0
	keys.OnExit = func() { exits++ }
	keys.OnPasteImage = func() { pastes++ }
	keys.SetupKeyHandlers(func() int64 { return 0 })
	if editor.OnCtrlD == nil {
		t.Fatal("OnCtrlD was not installed from OnExit")
	}
	if editor.OnPasteImage == nil {
		t.Fatal("OnPasteImage was not installed")
	}
	editor.OnCtrlD()
	editor.OnPasteImage()
	if exits != 1 || pastes != 1 {
		t.Fatalf("exits=%d pastes=%d, want each hook called once", exits, pastes)
	}
}

// D537: a /loop job fires through the submit path, but it is not the user's
// input. Submitted as typed text, a fire during a run cleared the draft the user
// was writing and added the prompt to the editor history on every fire.
func TestScheduledSubmitKeepsTheDraft(t *testing.T) {
	_, submit, session, editor := newHandlerTestWiring(t)
	var inputs []string
	submit.OnInput = func(text string) { inputs = append(inputs, text) }
	editor.AddToHistory("my earlier prompt")
	for _, streaming := range []bool{true, false} {
		session.streaming = streaming
		editor.SetText("half-typed draft")
		submit.HandleScheduledSubmit(context.Background(), "check the deploy")
		if got := editor.GetText(); got != "half-typed draft" {
			t.Fatalf("streaming=%v: the fire replaced the draft with %q", streaming, got)
		}
	}
	// It waits for the running turn instead of steering it: a periodic prompt
	// must not cut into the work in progress.
	if want := []string{"check the deploy"}; !slices.Equal(session.prompts, want) {
		t.Fatalf("prompts = %v, want %v", session.prompts, want)
	}
	if want := []string{"followUp"}; !slices.Equal(session.streamingBehaviors, want) {
		t.Fatalf("streaming behaviors = %v, want %v", session.streamingBehaviors, want)
	}
	if len(inputs) != 1 || inputs[0] != "check the deploy" {
		t.Fatalf("an idle fire = %q", inputs)
	}
	// During compaction the fire is queued for after it, still without
	// touching the draft.
	session.streaming, session.compacting = false, true
	editor.SetText("half-typed draft")
	submit.HandleScheduledSubmit(context.Background(), "check the deploy")
	if got := editor.GetText(); got != "half-typed draft" {
		t.Fatalf("a fire during compaction replaced the draft with %q", got)
	}
	if queued := submit.Queue.TakeCompactionQueue(); len(queued) != 1 || queued[0].Text != "check the deploy" || queued[0].Mode != "followUp" {
		t.Fatalf("compaction queue = %+v", queued)
	}
	editor.SetText("")
	editor.HandleInput("\x1b[A")
	if got := editor.GetText(); got != "my earlier prompt" {
		t.Fatalf("Up recalled %q, want the user's own prompt", got)
	}
}
