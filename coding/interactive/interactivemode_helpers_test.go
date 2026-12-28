package interactive

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

func newHelpersTestWiring(t *testing.T) (*TrustCrashWiring, *coding.SettingsManager, *coding.SessionManager) {
	t.Helper()
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	settings := coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{})
	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	wiring := &TrustCrashWiring{
		Chat:        &tui.Container{},
		Settings:    settings,
		SessionInfo: manager,
		AppName:     "pi",
		AgentDir:    t.TempDir(),
		Display:     &DisplayOptions{},
	}
	return wiring, settings, manager
}

// TestTrustWarning covers the project-trust warning.
func TestTrustWarning(t *testing.T) {
	wiring, _, _ := newHelpersTestWiring(t)
	// A trusted project renders nothing.
	wiring.RenderProjectTrustWarningIfNeeded()
	if len(wiring.Chat.Children) != 0 {
		t.Fatal("warning rendered for a trusted project")
	}

	// An untrusted project without trust-requiring resources renders nothing.
	untrusted := coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{
		ProjectTrusted: new(false),
	})
	wiring.Settings = untrusted
	wiring.RenderProjectTrustWarningIfNeeded()
	if len(wiring.Chat.Children) != 0 {
		t.Fatal("warning rendered without trust-requiring resources")
	}
}

// TestCrashHelpers covers the crash recording and instructions.
func TestCrashHelpers(t *testing.T) {
	wiring, _, _ := newHelpersTestWiring(t)
	wiring.SessionFile = func() string { return "" }

	// The port has no /bug flow (D41), so the hint names the issue tracker and
	// the recorded crash log instead of a command that does not exist.
	logPath := coding.GetCrashLogPath(wiring.AgentDir)
	wantInstructions := "To report this crash: open an issue at " + coding.PortRepositoryURL + "/issues and attach " + logPath + "."
	for _, sessionFile := range []string{"", "/tmp/sess.jsonl"} {
		wiring.SessionFile = func() string { return sessionFile }
		instructions := wiring.CrashReportInstructions()
		if instructions != wantInstructions {
			t.Fatalf("instructions with session %q = %q, want %q", sessionFile, instructions, wantInstructions)
		}
		if strings.Contains(instructions, "/bug") {
			t.Fatalf("crash instructions name the removed /bug command: %q", instructions)
		}
	}

	// A recorded crash writes a record.
	if !wiring.RecordCrash("fatal_error", errors.New("boom")) {
		t.Fatal("crash not recorded")
	}
	if !wiring.RecordCrash("uncaught_exception", errors.New("boom2")) {
		t.Fatal("crash not recorded")
	}

}

// TestFatalRuntimeError covers the fatal error path.
func TestFatalRuntimeError(t *testing.T) {
	wiring, _, _ := newHelpersTestWiring(t)
	errorsShown := []string{}
	wiring.ShowError = func(message string) { errorsShown = append(errorsShown, message) }
	stoppedWatcher := 0
	wiring.StopThemeWatcher = func() { stoppedWatcher++ }
	stopped := ""
	wiring.Stop = func(output string) { stopped = output }
	exitCode := -1
	wiring.Exit = func(code int) { exitCode = code }

	wiring.HandleFatalRuntimeError(context.Background(), "Failed to resume session", errors.New("boom"))
	if len(errorsShown) != 1 || errorsShown[0] != "Failed to resume session: boom" {
		t.Fatalf("errors = %v", errorsShown)
	}
	if stoppedWatcher != 1 || stopped != "transcript" || exitCode != 1 {
		t.Fatalf("watcher = %d, stop = %q, exit = %d", stoppedWatcher, stopped, exitCode)
	}
	lines := coding.StripAnsi(strings.Join(wiring.Chat.Render(100), "\n"))
	if !strings.Contains(lines, "To report this crash: open an issue at "+coding.PortRepositoryURL+"/issues") {
		t.Fatalf("chat = %q", lines)
	}
}

// Reference: pi v1.11.0 968e93846 interactive-mode.ts
// handleFatalRuntimeError stops with "transcript" explicitly, so the crash
// transcript is replayed in fullscreen even when fullscreenExitOutput is
// "resume-hint". The port's wiring ignored the output argument and read the
// setting instead.
func TestFatalRuntimeErrorStopReplaysTranscript(t *testing.T) {
	app, cleanup := newTestAppB(t)
	defer cleanup()
	app.settings.SetFullscreenExitOutput("resume-hint")
	newTrustCrashWiring(app).Stop("transcript")
	if _, ok := app.lifecycle.CurrentUI().(*tui.MainScreen); !ok {
		t.Fatalf("after fatal stop the renderer = %T, want MainScreen", app.lifecycle.CurrentUI())
	}
}

// TestPromptForMissingCwd covers the missing-cwd prompt.
func TestPromptForMissingCwd(t *testing.T) {
	wiring, _, _ := newHelpersTestWiring(t)
	issue := coding.SessionCwdIssue{SessionCwd: "/gone", FallbackCwd: "/tmp/fallback"}

	// Without the dialog seam the prompt cancels.
	var choice coding.MissingSessionCwdChoice = -1
	wiring.PromptForMissingSessionCwd(context.Background(), issue, func(answer coding.MissingSessionCwdChoice) {
		choice = answer
	})
	if choice != coding.MissingSessionCwdCancel {
		t.Fatalf("choice = %v, want cancel", choice)
	}
	wiring.ShowExtensionConfirm = func(_ context.Context, _, _ string, onAnswer func(bool)) { onAnswer(true) }
	wiring.PromptForMissingSessionCwd(context.Background(), issue, func(answer coding.MissingSessionCwdChoice) {
		choice = answer
	})
	if choice != coding.MissingSessionCwdContinue {
		t.Fatalf("choice = %v, want continue", choice)
	}
	// A declined confirm cancels.
	wiring.ShowExtensionConfirm = func(_ context.Context, _, _ string, onAnswer func(bool)) { onAnswer(false) }
	wiring.PromptForMissingSessionCwd(context.Background(), issue, func(answer coding.MissingSessionCwdChoice) {
		choice = answer
	})
	if choice != coding.MissingSessionCwdCancel {
		t.Fatalf("choice = %v, want cancel", choice)
	}
}

// TestImplicitProjectTrust covers the implicit trust save.
func TestImplicitProjectTrust(t *testing.T) {
	wiring, _, manager := newHelpersTestWiring(t)
	// A different cwd does nothing.
	if wiring.MaybeSaveImplicitProjectTrustAfterReload("/other") {
		t.Fatal("saved for a different cwd")
	}
	// The current cwd is trusted and has no trust-requiring resources.
	if wiring.MaybeSaveImplicitProjectTrustAfterReload(manager.GetCwd()) {
		t.Fatal("saved without trust-requiring resources")
	}
}

// autocompleteTestSession implements AutocompleteSession.
type autocompleteTestSession struct {
	scoped    []coding.ScopedModel
	runtime   *coding.ModelRuntime
	levels    []ai.ThinkingLevel
	templates []coding.PromptTemplate
}

func (s *autocompleteTestSession) ScopedModels() []coding.ScopedModel { return s.scoped }
func (s *autocompleteTestSession) ModelRuntime() *coding.ModelRuntime { return s.runtime }
func (s *autocompleteTestSession) GetAvailableThinkingLevels() []ai.ThinkingLevel {
	return s.levels
}
func (s *autocompleteTestSession) PromptTemplates() []coding.PromptTemplate { return s.templates }

// providerRecordingEditor stands in for an active editor that is not the
// default one and records the provider Setup installs on it.
type providerRecordingEditor struct {
	tui.Component
	provider tui.AutocompleteProvider
}

func (e *providerRecordingEditor) SetAutocompleteProvider(provider tui.AutocompleteProvider) {
	e.provider = provider
}

// TestAutocompleteAssembly covers the base provider assembly.
func TestAutocompleteAssembly(t *testing.T) {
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
	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	session := &autocompleteTestSession{
		runtime: runtime,
		levels:  []ai.ThinkingLevel{"off", "medium", "high"},
		templates: []coding.PromptTemplate{
			{Name: "review", Description: "Review the diff", ArgumentHint: "<path>",
				SourceInfo: coding.SourceInfo{Source: "local", Scope: coding.SourceScopeUser}},
		},
	}
	editor := NewCustomEditor(editorTestHost{}, tui.EditorTheme{}, appKeybindings, CustomEditorOptions{})
	wiring := &AutocompleteWiring{
		Session:       session,
		Settings:      settings,
		SessionInfo:   manager,
		DefaultEditor: editor,
		Editor:        editor,
		LoginProviders: func() []AuthSelectorProvider {
			return []AuthSelectorProvider{{ID: "anthropic", Name: "Anthropic", AuthType: "api_key"}}
		},
		Skills: func() []SkillCommand {
			return []SkillCommand{{Name: "debug", Description: "Debug things", FilePath: "/skills/debug",
				SourceInfo: coding.SourceInfo{Source: "npm:pkg", Scope: coding.SourceScopeProject}}}
		},
	}
	settings.SetEnableSkillCommands(true)

	provider := wiring.CreateBaseAutocompleteProvider()
	if provider == nil {
		t.Fatal("no provider")
	}
	combined, ok := provider.(*tui.CombinedAutocompleteProvider)
	if !ok {
		t.Fatalf("provider = %T", provider)
	}
	// The provider suggests built-in commands, templates and skills.
	suggestions := combined.GetSuggestions(context.Background(), []string{"/"}, 0, 1, false)
	names := map[string]bool{}
	if suggestions != nil {
		for _, item := range suggestions.Items {
			names[item.Value] = true
		}
	}
	for _, expected := range []string{"model", "thinking", "login", "review", "skill:debug"} {
		if !names[expected] {
			t.Errorf("missing command %q in %v", expected, names)
		}
	}
	// Descriptions carry the source tag.
	descriptions := map[string]string{}
	if suggestions != nil {
		for _, item := range suggestions.Items {
			descriptions[item.Value] = item.Description
		}
	}
	if descriptions["review"] != "<path> — [u] Review the diff" {
		t.Errorf("review description = %q", descriptions["review"])
	}
	if descriptions["skill:debug"] != "[p:npm:pkg] Debug things" {
		t.Errorf("skill description = %q", descriptions["skill:debug"])
	}
	// The skill command map is recorded.
	commands := wiring.SkillCommands()
	if commands["skill:debug"] != "/skills/debug" {
		t.Fatalf("skill commands = %v", commands)
	}

	// Setup installs the provider on the default editor and on an active editor
	// that is a different component (Setup's second branch).
	active := &providerRecordingEditor{Component: editor}
	wiring.Editor = active
	wiring.SetupAutocompleteProvider()
	if wiring.Provider() == nil {
		t.Fatal("provider not installed")
	}
	if active.provider == nil || active.provider != wiring.Provider() {
		t.Fatalf("active editor provider = %v, want the installed one", active.provider)
	}

	// Disabling skill commands removes them.
	settings.SetEnableSkillCommands(false)
	disabled := wiring.CreateBaseAutocompleteProvider().(*tui.CombinedAutocompleteProvider)
	disabledSuggestions := disabled.GetSuggestions(context.Background(), []string{"/skill"}, 0, 6, false)
	if disabledSuggestions != nil {
		for _, item := range disabledSuggestions.Items {
			if strings.HasPrefix(item.Value, "skill:") {
				t.Fatalf("skill command present while disabled: %v", item)
			}
		}
	}
}

// TestPrefixAutocompleteDescription covers the source tag (upstream
// getAutocompleteSourceTag + prefixAutocompleteDescription).
func TestPrefixAutocompleteDescription(t *testing.T) {
	if got := PrefixAutocompleteDescription("desc", nil); got != "desc" {
		t.Fatalf("nil source = %q", got)
	}
	// Built-in sources are untagged.
	builtin := coding.SourceInfo{Source: "builtin", Scope: coding.SourceScopeUser}
	if got := PrefixAutocompleteDescription("desc", &builtin); got != "desc" {
		t.Fatalf("builtin = %q", got)
	}
	// A local user source tags with the scope prefix.
	user := coding.SourceInfo{Source: "local", Scope: coding.SourceScopeUser}
	if got := PrefixAutocompleteDescription("desc", &user); got != "[u] desc" {
		t.Fatalf("user = %q", got)
	}
	// An empty description keeps the tag.
	project := coding.SourceInfo{Source: "npm:pkg", Scope: coding.SourceScopeProject}
	if got := PrefixAutocompleteDescription("", &project); got != "[p:npm:pkg]" {
		t.Fatalf("empty desc = %q", got)
	}
	// Reference: pi v1.10.0 (23b38e60d) interactive-mode.ts uses source.trim(),
	// which strips U+FEFF (so the npm tag survives) and keeps U+0085 (so a
	// prefixed U+0085 is not trimmed into npm:).
	bom := coding.SourceInfo{Source: "\uFEFFnpm:pkg", Scope: coding.SourceScopeUser}
	if got := PrefixAutocompleteDescription("desc", &bom); got != "[u:npm:pkg] desc" {
		t.Fatalf("BOM-prefixed npm source = %q", got)
	}
	nel := coding.SourceInfo{Source: "\u0085npm:pkg", Scope: coding.SourceScopeUser}
	if got := PrefixAutocompleteDescription("desc", &nel); got != "[u] desc" {
		t.Fatalf("NEL-prefixed npm source = %q", got)
	}
}

// Reference: pi v1.10.0 (23b38e60d) modes/interactive/interactive-mode.ts
// renderProjectTrustWarningIfNeeded and handleFatalRuntimeError render their
// notices with ThemedText, so a theme change recolors them.
func TestTrustAndCrashNoticesFollowThemeChanges(t *testing.T) {
	t.Run("trust warning", func(t *testing.T) {
		wiring, _, _ := newHelpersTestWiring(t)
		cwd := t.TempDir()
		if err := os.MkdirAll(filepath.Join(cwd, ".pi", "skills"), 0o700); err != nil {
			t.Fatal(err)
		}
		wiring.SessionInfo = coding.NewSessionManager(cwd, &coding.SessionManagerOptions{Persist: new(false)})
		wiring.Settings = coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{
			ProjectTrusted: new(false),
		})
		wiring.RenderProjectTrustWarningIfNeeded()
		dark, _, _ := strings.Cut(ActiveTheme().Fg("warning", "x"), "x")
		before := strings.Join(wiring.Chat.Render(160), "\n")
		if !strings.Contains(before, dark+"This project is not trusted.") {
			t.Fatalf("dark trust warning missing %q: %q", dark, before)
		}
		InitTheme("light", false)
		light, _, _ := strings.Cut(ActiveTheme().Fg("warning", "x"), "x")
		wiring.Chat.Invalidate()
		after := strings.Join(wiring.Chat.Render(160), "\n")
		if !strings.Contains(after, light+"This project is not trusted.") {
			t.Fatalf("light trust warning missing %q: %q", light, after)
		}
	})

	t.Run("crash hint", func(t *testing.T) {
		wiring, _, _ := newHelpersTestWiring(t)
		wiring.ShowError = func(string) {}
		wiring.Exit = func(int) {}
		wiring.SessionFile = func() string { return "" }
		wiring.HandleFatalRuntimeError(context.Background(), "fatal", errors.New("boom"))
		dark, _, _ := strings.Cut(ActiveTheme().Fg("muted", "x"), "x")
		before := strings.Join(wiring.Chat.Render(160), "\n")
		if !strings.Contains(before, dark+"To report this crash:") {
			t.Fatalf("dark crash hint missing %q: %q", dark, before)
		}
		InitTheme("light", false)
		light, _, _ := strings.Cut(ActiveTheme().Fg("muted", "x"), "x")
		wiring.Chat.Invalidate()
		after := strings.Join(wiring.Chat.Render(160), "\n")
		if !strings.Contains(after, light+"To report this crash:") {
			t.Fatalf("light crash hint missing %q: %q", light, after)
		}
	})
}
