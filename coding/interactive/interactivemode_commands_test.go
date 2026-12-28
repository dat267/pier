package interactive

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/internal/offloop"
	"github.com/dat267/pier/tui"
)

// commandTestSession implements CommandSession.
type commandTestSession struct {
	streaming  bool
	compacting bool
	stats      *coding.SessionStats
	// statsBlock, when set, holds GetSessionStats (test seam: the panel's work).
	statsBlock           chan struct{}
	statsStarted         chan struct{}
	lastText             string
	name                 string
	exported             []string
	exportErr            error
	compacted            []string
	cacheStatus          *coding.CacheWarmingStatus
	runtime              *coding.ModelRuntime
	model                *ai.Model
	messages             []ai.Message
	backgroundCalls      []coding.BackgroundCall
	cancelBackgroundCall func(handle string) bool
}

func (s *commandTestSession) GetSessionStats() *coding.SessionStats {
	if s.statsStarted != nil {
		close(s.statsStarted)
	}
	if s.statsBlock != nil {
		<-s.statsBlock
	}
	return s.stats
}
func (s *commandTestSession) GetLastAssistantText() string { return s.lastText }
func (s *commandTestSession) SetSessionName(name string)   { s.name = name }
func (s *commandTestSession) ExportToJsonl(outputPath string) (string, error) {
	if s.exportErr != nil {
		return "", s.exportErr
	}
	s.exported = append(s.exported, outputPath)
	return outputPath, nil
}
func (s *commandTestSession) CompactSession(_ context.Context, instructions string) error {
	s.compacted = append(s.compacted, instructions)
	return nil
}
func (s *commandTestSession) GetCacheWarmingStatus() *coding.CacheWarmingStatus { return s.cacheStatus }
func (s *commandTestSession) Model() *ai.Model                                  { return s.model }
func (s *commandTestSession) Messages() []ai.Message                            { return s.messages }
func (s *commandTestSession) ModelRuntime() *coding.ModelRuntime                { return s.runtime }
func (s *commandTestSession) IsStreaming() bool                                 { return s.streaming }
func (s *commandTestSession) IsCompacting() bool                                { return s.compacting }
func (s *commandTestSession) BackgroundCalls() []coding.BackgroundCall          { return s.backgroundCalls }
func (s *commandTestSession) CancelBackgroundCall(handle string) bool {
	if s.cancelBackgroundCall != nil {
		return s.cancelBackgroundCall(handle)
	}
	return false
}

func newCommandTestWiring(t *testing.T) (*CommandWiring, *commandTestSession, *coding.SettingsManager) {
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

	runtime, err := coding.CreateModelRuntime(coding.CreateModelRuntimeOptions{
		Credentials: ai.NewInMemoryCredentialStore(), DisableModelsJSON: true,
	})
	if err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	settings := coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{})
	session := &commandTestSession{
		stats:   &coding.SessionStats{SessionID: "sess-1", TotalMessages: 3, UserMessages: 1, AssistantMessages: 1, ToolCalls: 1, ToolResults: 1},
		runtime: runtime,
	}
	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	editor := tui.NewText("editor", 0, 0, nil)
	editorContainer := &tui.Container{}
	editorContainer.AddChild(editor)
	wiring := &CommandWiring{
		Chat:        &tui.Container{},
		Settings:    settings,
		Session:     session,
		SessionInfo: manager,
		AppName:     "pi",
		Platform:    "linux",
		Slot:        NewSelectorSlot(nil, editorContainer, editor),
	}
	return wiring, session, settings
}

// TestCommandPathArgument covers the export/import path parsing.
func TestCommandPathArgument(t *testing.T) {
	cases := []struct {
		text    string
		command string
		want    string
		ok      bool
	}{
		{"/export", "/export", "", false},
		{"/export ", "/export", "", false},
		{"/export out.html", "/export", "out.html", true},
		{"/export   out.html  extra", "/export", "out.html", true},
		{`/export "my file.html"`, "/export", "my file.html", true},
		{`/export 'a.jsonl'`, "/export", "a.jsonl", true},
		{`/export "unclosed`, "/export", "", false},
		{"/import in.jsonl", "/import", "in.jsonl", true},
		{"/exportx", "/export", "", false},
		// trimStart and /\s/ are the JS whitespace set.
		{"/export \uFEFFout.html", "/export", "out.html", true},
		{"/export a\u00A0b.html", "/export", "a", true},
	}
	for _, testCase := range cases {
		got, ok := GetPathCommandArgument(testCase.text, testCase.command)
		if ok != testCase.ok || got != testCase.want {
			t.Errorf("%q -> %q,%v want %q,%v", testCase.text, got, ok, testCase.want, testCase.ok)
		}
	}
}

// TestCommandExportImport covers the export/import handlers.
func TestCommandExportImport(t *testing.T) {
	wiring, session, _ := newCommandTestWiring(t)
	statuses := []string{}
	errorsShown := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.ShowError = func(message string) { errorsShown = append(errorsShown, message) }

	// JSONL export.
	wiring.HandleExportCommand(context.Background(), "/export out.jsonl")
	if len(session.exported) != 1 || lastStatusMessage(t, statuses) != "Session exported to: out.jsonl" {
		t.Fatalf("exported = %v statuses = %v", session.exported, statuses)
	}
	// HTML export.
	wiring.Exporters = func() SessionExporters {
		return SessionExporters{HTML: func(outputPath string) (string, error) { return "out.html", nil }}
	}
	wiring.HandleExportCommand(context.Background(), "/export out.html")
	if lastStatusMessage(t, statuses) != "Session exported to: out.html" {
		t.Fatalf("statuses = %v", statuses)
	}
	// A failing export reports the error.
	wiring.Exporters = func() SessionExporters {
		return SessionExporters{HTML: func(string) (string, error) { return "", errors.New("nope") }}
	}
	wiring.HandleExportCommand(context.Background(), "/export bad.html")
	if got := lastStatusMessage(t, errorsShown); got != "Failed to export session: nope" {
		t.Fatalf("errors = %v, want %q", errorsShown, "Failed to export session: nope")
	}

	// Import without a path reports the usage error.
	wiring.HandleImportCommand(context.Background(), "/import")
	if lastStatusMessage(t, errorsShown) != "Usage: /import <path.jsonl>" {
		t.Fatalf("errors = %v", errorsShown)
	}
	// Pinned interactive-mode.ts treats a quoted empty argument like no path.
	emptyImportCalls := 0
	wiring.ImportFromJSONL = func(_ context.Context, _ string, _ string, onDone func(bool, error)) {
		emptyImportCalls++
		onDone(false, nil)
	}
	wiring.HandleImportCommand(context.Background(), `/import ""`)
	if emptyImportCalls != 0 || lastStatusMessage(t, errorsShown) != "Usage: /import <path.jsonl>" {
		t.Fatalf("empty import calls=%d errors=%v", emptyImportCalls, errorsShown)
	}
	// A declined confirm cancels.
	wiring.ShowExtensionConfirm = func(_ context.Context, _, _ string, onAnswer func(bool)) { onAnswer(false) }
	wiring.HandleImportCommand(context.Background(), "/import in.jsonl")
	if lastStatusMessage(t, statuses) != "Import cancelled" {
		t.Fatalf("statuses = %v", statuses)
	}
	// A successful import.
	imported := []string{}
	wiring.ShowExtensionConfirm = func(_ context.Context, _, _ string, onAnswer func(bool)) { onAnswer(true) }
	wiring.ImportFromJSONL = func(_ context.Context, path string, _ string, onDone func(bool, error)) {
		imported = append(imported, path)
		onDone(false, nil)
	}
	wiring.HandleImportCommand(context.Background(), "/import in.jsonl")
	if len(imported) != 1 || lastStatusMessage(t, statuses) != "Session imported from: in.jsonl" {
		t.Fatalf("imported = %v statuses = %v", imported, statuses)
	}
	// A missing-cwd error prompts and retries.
	wiring.ImportFromJSONL = func(_ context.Context, _ string, cwdOverride string, onDone func(bool, error)) {
		if cwdOverride == "" {
			onDone(false, &coding.MissingSessionCwdError{Issue: coding.SessionCwdIssue{
				SessionCwd: "/gone", FallbackCwd: "/here",
			}})
			return
		}
		onDone(false, nil)
	}
	wiring.PromptForMissingCwd = func(_ context.Context, _ coding.SessionCwdIssue, onAnswer func(coding.MissingSessionCwdChoice)) {
		onAnswer(coding.MissingSessionCwdContinue)
	}
	wiring.HandleImportCommand(context.Background(), "/import in.jsonl")
	if lastStatusMessage(t, statuses) != "Session imported from: in.jsonl" {
		t.Fatalf("statuses = %v", statuses)
	}
	// Forking the imported session into the current cwd switches to the fork
	// (upstream interactive-mode.ts handleImportCommand's fork case).
	forked := []string{}
	wiring.PromptForMissingCwd = func(_ context.Context, _ coding.SessionCwdIssue, onAnswer func(coding.MissingSessionCwdChoice)) {
		onAnswer(coding.MissingSessionCwdFork)
	}
	wiring.ForkIntoSession = func(_ context.Context, sourcePath string, cwd string, onDone func(*ForkedSessionResult, error)) {
		forked = append(forked, sourcePath+" -> "+cwd)
		onDone(&ForkedSessionResult{SessionID: "fork-1", Cwd: cwd}, nil)
	}
	wiring.HandleImportCommand(context.Background(), "/import in.jsonl")
	if len(forked) != 1 || forked[0] != "in.jsonl -> /here" {
		t.Fatalf("forked = %v", forked)
	}
	if lastStatusMessage(t, statuses) != "Forked into new session fork-1 in /here" {
		t.Fatalf("statuses = %v", statuses)
	}
	// A vetoed switch reports the import as cancelled and leaves no fork.
	wiring.ForkIntoSession = func(_ context.Context, _ string, _ string, onDone func(*ForkedSessionResult, error)) {
		onDone(&ForkedSessionResult{Cancelled: true}, nil)
	}
	wiring.HandleImportCommand(context.Background(), "/import in.jsonl")
	if lastStatusMessage(t, statuses) != "Import cancelled" {
		t.Fatalf("statuses = %v", statuses)
	}
	// Declining the prompt cancels the import.
	wiring.PromptForMissingCwd = func(_ context.Context, _ coding.SessionCwdIssue, onAnswer func(coding.MissingSessionCwdChoice)) {
		onAnswer(coding.MissingSessionCwdCancel)
	}
	wiring.HandleImportCommand(context.Background(), "/import in.jsonl")
	if lastStatusMessage(t, statuses) != "Import cancelled" {
		t.Fatalf("statuses = %v", statuses)
	}
	// A fork failure is fatal with the import prefix.
	fatal := []string{}
	wiring.HandleFatalRuntimeError = func(_ context.Context, prefix string, _ error) { fatal = append(fatal, prefix) }
	wiring.PromptForMissingCwd = func(_ context.Context, _ coding.SessionCwdIssue, onAnswer func(coding.MissingSessionCwdChoice)) {
		onAnswer(coding.MissingSessionCwdFork)
	}
	wiring.ForkIntoSession = func(_ context.Context, _ string, _ string, onDone func(*ForkedSessionResult, error)) {
		onDone(nil, errors.New("fork boom"))
	}
	wiring.HandleImportCommand(context.Background(), "/import in.jsonl")
	if len(fatal) != 1 || fatal[0] != "Failed to import session" {
		t.Fatalf("fatal = %v", fatal)
	}
}

// TestCommandCopy covers the copy handler.
func TestCommandCopy(t *testing.T) {
	wiring, session, _ := newCommandTestWiring(t)
	statuses := []string{}
	errorsShown := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.ShowError = func(message string) { errorsShown = append(errorsShown, message) }

	// No assistant text.
	wiring.HandleCopyCommand(false, false)
	if lastStatusMessage(t, errorsShown) != "No agent messages to copy yet." {
		t.Fatalf("errors = %v", errorsShown)
	}
	// A successful copy.
	session.lastText = "hello"
	copied := []string{}
	wiring.CopyToClipboard = func(text string) (bool, string) { copied = append(copied, text); return true, "" }
	wiring.HandleCopyCommand(false, false)
	if len(copied) != 1 || lastStatusMessage(t, statuses) != "Copied last agent message to clipboard" {
		t.Fatalf("copied = %v statuses = %v", copied, statuses)
	}
	// A failing copy reports the message.
	wiring.CopyToClipboard = func(string) (bool, string) { return false, "clipboard blocked" }
	wiring.HandleCopyCommand(false, false)
	if lastStatusMessage(t, errorsShown) != "clipboard blocked" {
		t.Fatalf("errors = %v", errorsShown)
	}
}

// TestCommandName covers the session-name command.
func TestCommandName(t *testing.T) {
	wiring, session, _ := newCommandTestWiring(t)
	warnings := []string{}
	wiring.ShowWarning = func(message string) { warnings = append(warnings, message) }

	// No name and no current name: usage warning.
	wiring.HandleNameCommand("/name")
	if lastStatusMessage(t, warnings) != "Usage: /name <name>" {
		t.Fatalf("warnings = %v", warnings)
	}
	// Setting a name renders the confirmation.
	wiring.HandleNameCommand("/name  my session ")
	if session.name != "my session" {
		t.Fatalf("name = %q", session.name)
	}
	lines := strings.Join(wiring.Chat.Render(80), "\n")
	if !strings.Contains(lines, "Session name set:") {
		t.Fatalf("chat = %q", lines)
	}
}

// TestCommandSessionInfo covers the session info panel.
func TestCommandSessionInfo(t *testing.T) {
	wiring, session, settings := newCommandTestWiring(t)
	settings.SetCacheWarmingMode("streaming")
	session.stats.SessionFile = "/tmp/sess.jsonl"
	session.stats.Tokens.Input = 100
	session.stats.Tokens.CacheRead = 300
	session.stats.Tokens.CacheWrite = 50
	session.stats.Tokens.Output = 40
	session.stats.Tokens.Total = 490
	session.stats.Cost = 0.5
	session.cacheStatus = &coding.CacheWarmingStatus{
		State: "scheduled",
		Decision: &coding.CacheWarmingDecision{
			EconomicsAvailable: true, WarmCost: 0.001, MissCost: 0.01,
		},
	}
	wiring.SessionInfo.AppendSessionInfo("my session")

	wiring.HandleSessionCommand(1000)
	lines := coding.StripAnsi(strings.Join(wiring.Chat.Render(120), "\n"))
	for _, expected := range []string{"Session Info", "Name: my session", "/tmp/sess.jsonl", "sess-1",
		"Total: 3", "User: 1", "Tools: 1 calls, 1 results", "Input: 450", "Cached: 300 (66.7%)",
		"Uncached: 150 (50 written to cache)", "Output: 40", "Cache Warming", "Mode: streaming",
		"Cache miss penalty: $0.010", "Refresh cost: $0.001", "Cost", "$0.500"} {
		if !strings.Contains(lines, expected) {
			t.Errorf("missing %q in:\n%s", expected, lines)
		}
	}
}

// D870: /tasks refreshes its rows while open, cancels with x, and copies an
// output path with y; each action reports its result through the status line.
func TestCommandTasksCancelCopyAndRefresh(t *testing.T) {
	wiring, session, _ := newCommandTestWiring(t)
	statuses := []string{}
	warnings := []string{}
	errorsShown := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.ShowWarning = func(message string) { warnings = append(warnings, message) }
	wiring.ShowError = func(message string) { errorsShown = append(errorsShown, message) }
	now := time.Unix(1000, 0)
	session.backgroundCalls = []coding.BackgroundCall{
		{Handle: "bg-1", ToolCallID: "c1", ToolName: "bash",
			Arguments: json.RawMessage(`{"command":"sleep 30"}`), OutputPath: "/tmp/one.log", StartedAt: now.Add(-65 * time.Second)},
		{Handle: "bg-2", ToolCallID: "c2", ToolName: "github_search", StartedAt: now.Add(-time.Second)},
	}
	cancelled := []string{}
	session.cancelBackgroundCall = func(handle string) bool {
		cancelled = append(cancelled, handle)
		return true
	}
	copied := []string{}
	wiring.CopyToClipboard = func(text string) (bool, string) {
		copied = append(copied, text)
		return true, ""
	}
	renders := 0
	wiring.RequestRender = func() { renders++ }
	wiring.HandleTasksCommand()
	selector, ok := wiring.Slot.ActiveSelectorComponent().(*BackgroundTasksSelectorComponent)
	if !ok {
		t.Fatalf("active selector = %T", wiring.Slot.ActiveSelectorComponent())
	}
	rendered := coding.StripAnsi(strings.Join(selector.Render(120), "\n"))
	if !strings.Contains(rendered, "sleep 30") {
		t.Fatalf("tool summary missing from /tasks selector:\n%s", rendered)
	}
	narrow := coding.StripAnsi(strings.Join(selector.Render(66), "\n"))
	if !strings.Contains(narrow, "x cancel") || !strings.Contains(narrow, "y copy") || !strings.Contains(narrow, "close") {
		t.Fatalf("minimal action hints missing:\n%s", narrow)
	}
	if strings.Contains(narrow, "to scroll to the call") {
		t.Fatalf("hint line was not shortened:\n%s", narrow)
	}

	selector.HandleInput("x")
	if !slices.Equal(cancelled, []string{"bg-1"}) {
		t.Fatalf("cancelled = %v, want [bg-1]", cancelled)
	}
	if got := lastStatusMessage(t, statuses); got != "Cancelling background task bg-1…" {
		t.Fatalf("cancel status = %q", got)
	}
	if rendered := coding.StripAnsi(strings.Join(selector.Render(120), "\n")); !strings.Contains(rendered, "cancelling") {
		t.Fatalf("selector did not show cancelling:\n%s", rendered)
	}
	selector.HandleInput("y")
	if !slices.Equal(copied, []string{"/tmp/one.log"}) {
		t.Fatalf("copied = %v, want [/tmp/one.log]", copied)
	}
	if got := lastStatusMessage(t, statuses); got != "Copied background task output path to clipboard" {
		t.Fatalf("copy status = %q", got)
	}

	// The second call has no output path: y warns without touching the clipboard.
	selector.HandleInput("\x1b[B")
	selector.HandleInput("y")
	if len(copied) != 1 {
		t.Fatalf("copy with no path touched the clipboard: %v", copied)
	}
	if got := lastStatusMessage(t, warnings); got != "This background task has no output path." {
		t.Fatalf("missing-path warning = %q", got)
	}

	// A refresh from the session replaces the rows while the selector is open.
	session.backgroundCalls = []coding.BackgroundCall{{
		Handle: "bg-3", ToolCallID: "c3", ToolName: "bash",
		Arguments: json.RawMessage(`{"command":"make deploy"}`), StartedAt: now.Add(-time.Minute),
	}}
	renders = 0
	selector.AnimationFrame(now.Add(1500 * time.Millisecond))
	selector.AnimationTick()
	if renders != 1 {
		t.Fatalf("session refresh requested %d renders, want 1", renders)
	}
	rendered = coding.StripAnsi(strings.Join(selector.Render(120), "\n"))
	if !strings.Contains(rendered, "bg-3") || !strings.Contains(rendered, "make deploy") || strings.Contains(rendered, "bg-1") {
		t.Fatalf("selector did not refresh from the session:\n%s", rendered)
	}

	// A task that already stopped reports a warning instead of silently doing nothing.
	session.cancelBackgroundCall = func(string) bool { return false }
	selector.HandleInput("x")
	if got := lastStatusMessage(t, warnings); got != "Background task bg-3 is no longer running." {
		t.Fatalf("stale-cancel warning = %q", got)
	}

	// Clipboard failures surface the clipboard message.
	session.backgroundCalls = []coding.BackgroundCall{{
		Handle: "bg-4", ToolCallID: "c4", ToolName: "bash", OutputPath: "/tmp/four.log", StartedAt: now,
	}}
	selector.AnimationFrame(now.Add(2500 * time.Millisecond))
	selector.AnimationTick()
	wiring.CopyToClipboard = func(string) (bool, string) { return false, "Clipboard busy" }
	selector.HandleInput("y")
	if got := lastStatusMessage(t, errorsShown); got != "Clipboard busy" {
		t.Fatalf("clipboard error = %q", got)
	}
}

// D870: pi v1.10.0 23b38e60d core/slash-commands.ts has no /tasks command and
// its tool calls never move to the background (D538), so the selector that
// scrolls to an active tool call frame is pier-only.
func TestCommandTasks(t *testing.T) {
	wiring, session, _ := newCommandTestWiring(t)
	statuses := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	now := time.Unix(1000, 0)

	wiring.HandleTasksCommand()
	if got := lastStatusMessage(t, statuses); got != "No background tasks are running." {
		t.Fatalf("empty /tasks status = %q", got)
	}
	if wiring.Slot.HasActiveSelector() {
		t.Fatal("empty /tasks opened a selector")
	}

	session.backgroundCalls = []coding.BackgroundCall{
		{Handle: "bg-1a2b3c", ToolCallID: "c1", ToolName: "bash", OutputPath: "/tmp/pi-background-c1.log", StartedAt: now.Add(-65 * time.Second)},
		{Handle: "bg-2", ToolCallID: "c2", ToolName: "github_search", StartedAt: now.Add(-500 * time.Millisecond)},
	}
	scrolled := []string{}
	wiring.ScrollToBackgroundTask = func(toolCallID string) bool {
		scrolled = append(scrolled, toolCallID)
		return true
	}
	wiring.HandleTasksCommand()
	if !wiring.Slot.HasActiveSelector() {
		t.Fatal("/tasks did not open a selector")
	}
	selector, ok := wiring.Slot.ActiveSelectorComponent().(*BackgroundTasksSelectorComponent)
	if !ok {
		t.Fatalf("active selector = %T", wiring.Slot.ActiveSelectorComponent())
	}
	lines := coding.StripAnsi(strings.Join(selector.Render(120), "\n"))
	for _, expected := range []string{
		"Background Tasks", "bg-1a2b3c", "(bash)", "running",
		"/tmp/pi-background-c1.log", "bg-2", "(github_search)",
	} {
		if !strings.Contains(lines, expected) {
			t.Errorf("missing %q in:\n%s", expected, lines)
		}
	}
	if strings.Contains(lines, "running for") {
		t.Errorf("/tasks row still shows elapsed time:\n%s", lines)
	}
	selector.HandleInput("\x1b[B")
	selector.HandleInput("\r")
	if len(scrolled) != 1 || scrolled[0] != "c2" {
		t.Fatalf("scroll callback = %v, want [c2]", scrolled)
	}
	if wiring.Slot.HasActiveSelector() {
		t.Fatal("selecting a task left the selector open")
	}
}

// pi v1.10.0 23b38e60d interactive-mode.ts handleHotkeysCommand has a separate
// `tui.select.cancel` row ("Cancel autocomplete") and gives `app.interrupt` the
// action "Abort streaming or running bash command".
func TestCommandHotkeys(t *testing.T) {
	wiring, _, _ := newCommandTestWiring(t)
	wiring.HandleHotkeysCommand()
	lines := coding.StripAnsi(strings.Join(wiring.Chat.Render(120), "\n"))
	for _, expected := range []string{"Keyboard Shortcuts", "Navigation", "Editing", "Other",
		"Move cursor / browse history", "Send message", "Slash commands",
		"Paste files on macOS, images, or text from clipboard",
		"Cancel autocomplete", "Abort streaming or running bash command"} {
		if !strings.Contains(lines, expected) {
			t.Errorf("missing %q in:\n%s", expected, lines)
		}
	}
	if strings.Contains(lines, "Cancel autocomplete / abort streaming") {
		t.Errorf("interrupt row still merges the cancel action:\n%s", lines)
	}
}

// pi v1.10.0 23b38e60d interactive-mode.ts builds these command labels through
// ThemedText, so a theme switch recolors them. A plain tui.Text keeps the old
// theme's escape codes.
func TestCommandLabelsFollowThemeChanges(t *testing.T) {
	fgCode := func(color string) string {
		return strings.SplitN(ActiveTheme().Fg(color, "x"), "x", 2)[0]
	}
	render := func(chat *tui.Container) string {
		return strings.Join(chat.Render(120), "\n")
	}

	t.Run("hotkeys", func(t *testing.T) {
		wiring, _, _ := newCommandTestWiring(t)
		wiring.HandleHotkeysCommand()
		if got := render(wiring.Chat); !strings.Contains(got, fgCode("accent")+"Keyboard Shortcuts") {
			t.Fatalf("dark title missing accent color: %q", got)
		}
		InitTheme("light", false)
		wiring.Chat.Invalidate()
		if got := render(wiring.Chat); !strings.Contains(got, fgCode("accent")+"Keyboard Shortcuts") {
			t.Fatalf("light title kept the old color: %q", got)
		}
	})

	t.Run("name", func(t *testing.T) {
		wiring, _, _ := newCommandTestWiring(t)
		wiring.HandleNameCommand("/name my session")
		if got := render(wiring.Chat); !strings.Contains(got, fgCode("dim")+"Session name set:") {
			t.Fatalf("dark name confirmation missing dim color: %q", got)
		}
		InitTheme("light", false)
		wiring.Chat.Invalidate()
		if got := render(wiring.Chat); !strings.Contains(got, fgCode("dim")+"Session name set:") {
			t.Fatalf("light name confirmation kept the old color: %q", got)
		}
	})

	t.Run("changelog", func(t *testing.T) {
		wiring, _, _ := newCommandTestWiring(t)
		wiring.HandleChangelogCommand()
		if got := render(wiring.Chat); !strings.Contains(got, fgCode("accent")+"What's New") {
			t.Fatalf("dark changelog title missing accent color: %q", got)
		}
		InitTheme("light", false)
		wiring.Chat.Invalidate()
		if got := render(wiring.Chat); !strings.Contains(got, fgCode("accent")+"What's New") {
			t.Fatalf("light changelog title kept the old color: %q", got)
		}
	})

	t.Run("clear", func(t *testing.T) {
		wiring, _, _ := newCommandTestWiring(t)
		wiring.NewSession = func(context.Context) (bool, error) { return false, nil }
		wiring.HandleClearCommand(context.Background())
		if got := render(wiring.Chat); !strings.Contains(got, fgCode("accent")+"✓ New session started") {
			t.Fatalf("dark clear confirmation missing accent color: %q", got)
		}
		InitTheme("light", false)
		wiring.Chat.Invalidate()
		if got := render(wiring.Chat); !strings.Contains(got, fgCode("accent")+"✓ New session started") {
			t.Fatalf("light clear confirmation kept the old color: %q", got)
		}
	})

	t.Run("debug", func(t *testing.T) {
		wiring, _, _ := newCommandTestWiring(t)
		wiring.UI = tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
		wiring.WriteDebugLog = func(string) error { return nil }
		wiring.HandleDebugCommand("now")
		if got := render(wiring.Chat); !strings.Contains(got, fgCode("accent")+"✓ Debug log written") {
			t.Fatalf("dark debug confirmation missing accent color: %q", got)
		}
		InitTheme("light", false)
		wiring.Chat.Invalidate()
		if got := render(wiring.Chat); !strings.Contains(got, fgCode("accent")+"✓ Debug log written") {
			t.Fatalf("light debug confirmation kept the old color: %q", got)
		}
	})

	t.Run("session info", func(t *testing.T) {
		wiring, _, _ := newCommandTestWiring(t)
		wiring.HandleSessionCommand(1000)
		if got := render(wiring.Chat); !strings.Contains(got, fgCode("dim")+"File:") {
			t.Fatalf("dark session panel missing dim label: %q", got)
		}
		InitTheme("light", false)
		wiring.Chat.Invalidate()
		if got := render(wiring.Chat); !strings.Contains(got, fgCode("dim")+"File:") {
			t.Fatalf("light session panel kept the old color: %q", got)
		}
	})

	t.Run("reload box", func(t *testing.T) {
		wiring, _, _ := newCommandTestWiring(t)
		wiring.EditorContainer = &tui.Container{}
		wiring.Editor = tui.NewText("editor", 0, 0, nil)
		wiring.ShowError = func(string) {}
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseReload := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(releaseReload)
		wiring.ReloadNow = func() (string, string, bool, error) {
			close(entered)
			<-release
			return "", "", false, errors.New("stop")
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			wiring.HandleReloadCommand()
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			releaseReload()
			t.Fatal("reload command did not enter ReloadNow")
		}
		if got := render(wiring.EditorContainer); !strings.Contains(got, fgCode("muted")+"Reloading "+reloadedItems) {
			t.Fatalf("dark reload box missing muted color: %q", got)
		}
		InitTheme("light", false)
		wiring.EditorContainer.Invalidate()
		if got := render(wiring.EditorContainer); !strings.Contains(got, fgCode("muted")+"Reloading "+reloadedItems) {
			t.Fatalf("light reload box kept the old color: %q", got)
		}
		releaseReload()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("reload command did not return after releasing ReloadNow")
		}
	})
}

func TestCommandChangelog(t *testing.T) {
	wiring, _, _ := newCommandTestWiring(t)
	wiring.HandleChangelogCommand()
	lines := coding.StripAnsi(strings.Join(wiring.Chat.Render(120), "\n"))
	if !strings.Contains(lines, "What's New") {
		t.Errorf("missing the changelog title in:\n%s", lines)
	}
	if !strings.Contains(lines, "No changelog entries found.") && !strings.Contains(lines, "# Changelog") && !strings.Contains(lines, "##") {
		t.Errorf("no changelog content rendered:\n%s", lines)
	}
}

// TestCommandClearDebugEggs covers the remaining handlers.
func TestCommandClearDebugEggs(t *testing.T) {
	wiring, _, _ := newCommandTestWiring(t)
	errorsShown := []string{}
	wiring.ShowError = func(message string) { errorsShown = append(errorsShown, message) }
	wiring.ClearStatusIndicator = func() {}

	// New session.
	newSessions := 0
	wiring.NewSession = func(context.Context) (bool, error) { newSessions++; return false, nil }
	wiring.HandleClearCommand(context.Background())
	if newSessions != 1 {
		t.Fatalf("new sessions = %d", newSessions)
	}
	lines := coding.StripAnsi(strings.Join(wiring.Chat.Render(80), "\n"))
	if !strings.Contains(lines, "✓ New session started") {
		t.Fatalf("chat = %q", lines)
	}
	// A failing new session reports the error.
	wiring.NewSession = func(context.Context) (bool, error) { return false, errors.New("boom") }
	wiring.HandleClearCommand(context.Background())
	if got := lastStatusMessage(t, errorsShown); got != "Failed to create session: boom" {
		t.Fatalf("errors = %v, want %q", errorsShown, "Failed to create session: boom")
	}

	// Debug log.
	commandsScreen := tui.NewMainScreen(&fakeRendererTerminal{width: 40, height: 10}, false, "")
	wiring.UI = commandsScreen
	written := ""
	wiring.WriteDebugLog = func(content string) error { written = content; return nil }
	wiring.HandleDebugCommand("2026-01-01T00:00:00Z")
	if !strings.Contains(written, "Debug output at 2026-01-01T00:00:00Z") ||
		!strings.Contains(written, "Terminal: 40x10") ||
		!strings.Contains(written, "=== Agent messages (JSONL) ===") {
		t.Fatalf("debug log = %q", written)
	}

	// Easter eggs. D693: the pin removed daxnuts (v1.7.0, 1c1e9c0ef), so only
	// armin and the announcement remain.
	before := len(wiring.Chat.Children)
	wiring.HandleArminSaysHi(nil, 1)
	wiring.HandleDementedDelves()
	if len(wiring.Chat.Children) != before+4 {
		t.Fatalf("children = %d", len(wiring.Chat.Children))
	}

	// Compact.
	session := wiring.Session.(*commandTestSession)
	wiring.HandleCompactCommand(context.Background(), "focus")
	if len(session.compacted) != 1 || session.compacted[0] != "focus" {
		t.Fatalf("compacted = %v", session.compacted)
	}
}

// TestCommandStop covers the stop teardown.
// pi v1.10.0 23b38e60d interactive-mode.ts stop() disables theme
// auto-sync after clearStatusIndicator and before clearing extension listeners.
func TestCommandStop(t *testing.T) {
	wiring, _, _ := newCommandTestWiring(t)
	calls := []string{}
	wiring.ClearStatusIndicator = func() { calls = append(calls, "status") }
	wiring.DisableThemeAutoSync = func() { calls = append(calls, "sync") }
	wiring.Stop("transcript",
		func() { calls = append(calls, "selector") },
		func() { calls = append(calls, "listeners") },
		func() { calls = append(calls, "footer") },
		func() { calls = append(calls, "footerData") },
		func() { calls = append(calls, "unsubscribe") },
		func(output string) { calls = append(calls, "stopTui:"+output) },
		func() { calls = append(calls, "signals") })
	want := []string{"selector", "status", "sync", "listeners", "footer", "footerData", "unsubscribe", "stopTui:transcript", "signals"}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

// /session computes its numbers from whole-session scans. On a 19k-entry
// session the cold scan was hundreds of milliseconds of JSON work, and computing
// it inline froze rendering and input for that long (upstream computes it
// inline; this port does not, D159). It is too slow for dispatch to wait on, so
// the panel is built off the UI loop and posted back to it.
func TestSessionCommandRunsTheScansOffTheUILoop(t *testing.T) {
	wiring, session, _ := newCommandTestWiring(t)
	screen := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	wiring.UI = screen
	for range 3 {
		wiring.SessionInfo.AppendMessage(ai.Message(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}}))
	}

	// The panel's work cannot finish until this is closed.
	session.statsBlock = make(chan struct{})

	panelOnScreen := func() bool {
		screen.RenderNow(true)
		return strings.Contains(coding.StripAnsi(strings.Join(wiring.Chat.Render(120), "\n")), "Session Info")
	}

	dispatched := make(chan struct{})
	go func() {
		defer close(dispatched)
		wiring.HandleSessionCommand(1000)
	}()
	select {
	case <-dispatched:
	case <-time.After(5 * time.Second):
		t.Fatal("HandleSessionCommand never returned: the panel is being computed on the UI loop")
	}

	// The panel's work is in flight over there and nothing has rendered yet.
	if panelOnScreen() {
		t.Fatal("the panel appeared before its work finished")
	}

	// Release it and play the loop: the posted panel lands.
	close(session.statsBlock)
	waitForCondition(t, panelOnScreen)
}

// A session switch while the panel scan runs must drop the old session's
// panel, the same way a superseded switch or fork callback is dropped: the
// worker captured the old session, and its Session Info must not land in the
// new session's transcript.
func TestSessionCommandDropsPanelAfterSessionSwitch(t *testing.T) {
	wiring, session, _ := newCommandTestWiring(t)
	ui := &postRecordUI{posts: make(chan func(), 1)}
	wiring.UI = ui
	session.statsBlock = make(chan struct{})
	session.statsStarted = make(chan struct{})

	wiring.HandleSessionCommand(1000)
	select {
	case <-session.statsStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("session panel scan never started")
	}

	wiring.Session = &commandTestSession{stats: &coding.SessionStats{SessionID: "sess-2"}}
	wiring.SessionInfo = coding.NewSessionManager("/tmp/other", &coding.SessionManagerOptions{Persist: new(false)})
	close(session.statsBlock)

	select {
	case fn := <-ui.posts:
		fn()
	case <-time.After(5 * time.Second):
		t.Fatal("session panel never reached the owner loop")
	}
	lines := coding.StripAnsi(strings.Join(wiring.Chat.Render(120), "\n"))
	if strings.Contains(lines, "Session Info") || strings.Contains(lines, "sess-1") {
		t.Fatalf("the previous session's panel landed after the switch:\n%s", lines)
	}
}

// Upstream strips `/name` followed by JS whitespace
// (`replace(/^\/name\s*/, "").trim()`), so a U+FEFF separator is dropped.
func TestCommandNameTrimsJSWhitespace(t *testing.T) {
	wiring, session, _ := newCommandTestWiring(t)
	wiring.ShowWarning = func(string) {}
	wiring.HandleNameCommand("/name\uFEFFmy session")
	if session.name != "my session" {
		t.Fatalf("name = %q", session.name)
	}
}

// Upstream shows the per-model cost breakdown when the single usage entry names
// a model other than the selected one (a single entry repeats the total).
func TestCommandSessionInfoShowsDifferentModelBreakdown(t *testing.T) {
	wiring, session, settings := newCommandTestWiring(t)
	settings.SetCacheWarmingMode("streaming")
	session.stats.Cost = 0.5
	session.model = &ai.Model{Provider: "openai", ID: "gpt"}
	wiring.SessionInfo.AppendUsage("cache_warm", "anthropic", "sonnet-4",
		ai.Usage{Cost: ai.UsageCost{Total: 0.25}}, "")

	wiring.HandleSessionCommand(1000)
	lines := coding.StripAnsi(strings.Join(wiring.Chat.Render(120), "\n"))
	if !strings.Contains(lines, "anthropic/sonnet-4:") {
		t.Fatalf("missing the different-model breakdown:\n%s", lines)
	}

	// The same entry under the selected model repeats the total and is omitted.
	wiring2, session2, settings2 := newCommandTestWiring(t)
	settings2.SetCacheWarmingMode("streaming")
	session2.stats.Cost = 0.5
	session2.model = &ai.Model{Provider: "anthropic", ID: "sonnet-4"}
	wiring2.SessionInfo.AppendUsage("cache_warm", "anthropic", "sonnet-4",
		ai.Usage{Cost: ai.UsageCost{Total: 0.25}}, "")
	wiring2.HandleSessionCommand(1000)
	lines2 := coding.StripAnsi(strings.Join(wiring2.Chat.Render(120), "\n"))
	if strings.Contains(lines2, "anthropic/sonnet-4:") {
		t.Fatalf("the selected model's breakdown should be omitted:\n%s", lines2)
	}
}

// Upstream writes the agent's context messages (session.messages), not the raw
// session entries.
func TestDebugLogWritesAgentMessages(t *testing.T) {
	wiring, session, _ := newCommandTestWiring(t)
	screen := tui.NewMainScreen(&fakeRendererTerminal{width: 40, height: 10}, false, "")
	wiring.UI = screen
	written := ""
	wiring.WriteDebugLog = func(content string) error { written = content; return nil }
	session.messages = []ai.Message{&ai.AssistantMessage{
		Provider: "p", Model: "m", Content: ai.ContentList{ai.TextContent{Text: "hello"}},
	}}
	wiring.SessionInfo.AppendUsage("note", "p", "m", ai.Usage{}, "")
	wiring.HandleDebugCommand("2026-01-01T00:00:00Z")
	if !strings.Contains(written, "hello") {
		t.Fatalf("debug log missing the agent message:\n%s", written)
	}
	if strings.Contains(written, `"type":"usage"`) {
		t.Fatalf("debug log wrote session entries:\n%s", written)
	}
}

// A session-creation failure is fatal (upstream handleFatalRuntimeError), not a
// recoverable status message.
func TestClearCommandFatalError(t *testing.T) {
	wiring, _, _ := newCommandTestWiring(t)
	fatal := []string{}
	wiring.HandleFatalRuntimeError = func(ctx context.Context, prefix string, err error) {
		fatal = append(fatal, prefix)
	}
	wiring.NewSession = func(context.Context) (bool, error) { return false, errors.New("boom") }
	wiring.HandleClearCommand(context.Background())
	if len(fatal) != 1 || fatal[0] != "Failed to create session" {
		t.Fatalf("fatal = %v", fatal)
	}
}

// pi v1.4.0 interactive-mode.ts reverses parseChangelog's newest-first file
// order before rendering the /changelog transcript.
func TestCommandChangelogDisplaysOldestFirst(t *testing.T) {
	wiring, _, _ := newCommandTestWiring(t)
	dir := t.TempDir()
	coding.SetPackageDir(dir)
	defer coding.SetPackageDir("")
	changelog := "## [1.2.3] - 2026-01-01\n\n- New thing\n\n## [1.2.2] - 2025-12-01\n\n- Old thing\n"
	if err := os.WriteFile(filepath.Join(dir, "CHANGELOG.md"), []byte(changelog), 0o644); err != nil {
		t.Fatalf("write changelog: %v", err)
	}
	wiring.HandleChangelogCommand()
	lines := coding.StripAnsi(strings.Join(wiring.Chat.Render(120), "\n"))
	newIndex := strings.Index(lines, "New thing")
	oldIndex := strings.Index(lines, "Old thing")
	if newIndex < 0 || oldIndex < 0 || oldIndex > newIndex {
		t.Fatalf("changelog order: old=%d new=%d\n%s", oldIndex, newIndex, lines)
	}
}

// The session panel must describe the session /session was issued on. The panel
// worker reads w.SessionInfo and w.Session, which the owner loop rewrites on a
// switch, so building the panel from the live wiring mixed the dispatched
// session's stats with the replacement's name.
//
// AGENTS.md "UI ownership": workers run blocking work off-loop and never touch
// attached UI state; the owner loop is the only writer of the session wiring.
func TestSessionPanelUsesTheDispatchedSession(t *testing.T) {
	wiring, session, _ := newCommandTestWiring(t)
	wiring.SessionInfo.AppendSessionInfo("dispatched session")
	capture := &authStatusPostCapture{posts: make(chan func(), 1)}
	wiring.UI = capture
	wiring.RequestRender = func() {}
	session.statsBlock = make(chan struct{})

	wiring.HandleSessionCommand(0)
	// The owner loop switches sessions while the panel worker is parked in
	// GetSessionStats.
	replacement := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	wiring.SessionInfo = replacement
	close(session.statsBlock)

	var apply func()
	select {
	case apply = <-capture.posts:
	case <-time.After(5 * time.Second):
		t.Fatal("the panel never reached the owner loop")
	}
	apply()
	lines := coding.StripAnsi(strings.Join(wiring.Chat.Render(120), "\n"))
	if !strings.Contains(lines, "Name: dispatched session") {
		t.Fatalf("the panel does not describe the dispatched session:\n%s", lines)
	}
}

// TestExportClearsItsNoticeWhenTheQueueIsStopped covers the queued export's
// rejected submission: `GoLatestContext` reports false when the queue is
// stopped, and the "Exporting session…" notice would otherwise stay on the
// status line with no export ever written.
func TestExportClearsItsNoticeWhenTheQueueIsStopped(t *testing.T) {
	wiring, _, _ := newCommandTestWiring(t)
	statuses := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.Exporters = func() SessionExporters {
		return SessionExporters{HTML: func(string) (string, error) { return "out.html", nil }}
	}
	queue := offloop.New()
	queue.Stop()
	wiring.ExportQueue = queue
	wiring.PostToUI = func(fn func()) { fn() }

	wiring.HandleExportCommand(context.Background(), "/export out.html")

	if len(statuses) != 2 || statuses[0] != "Exporting session…" || statuses[1] != "" {
		t.Fatalf("statuses = %q, want the notice then a clear", statuses)
	}
}

// D496: with the goal feature off there is no controller, and `/goal` used to
// clear the editor and do nothing at all. It now says the feature is off and
// where to turn it on, as `/loop` does (D537).
func TestGoalCommandReportsDisabledFeature(t *testing.T) {
	var failure string
	var ran []string
	enabled := false
	wiring := &CommandWiring{
		RunGoalCommand: func(args string) bool {
			if !enabled {
				return false
			}
			ran = append(ran, args)
			return true
		},
		ShowStatus: func(string) {},
		ShowError:  func(message string) { failure = message },
	}
	wiring.HandleGoalCommand("ship the release")
	if failure != "The goal feature is off. Turn it on in /features." {
		t.Fatalf("a disabled /goal said %q", failure)
	}
	failure, enabled = "", true
	wiring.HandleGoalCommand("ship the release")
	if failure != "" || len(ran) != 1 || ran[0] != "ship the release" {
		t.Fatalf("an enabled /goal: failure %q, ran %q", failure, ran)
	}
}
