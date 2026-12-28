package interactive

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// authTestSession implements AuthSession.
type authTestSession struct {
	runtime        *coding.ModelRuntime
	model          *ai.Model
	setModels      []*ai.Model
	setPersist     []bool
	sessionManager *coding.SessionManager
	setErr         error
}

func (s *authTestSession) ModelRuntime() *coding.ModelRuntime { return s.runtime }
func (s *authTestSession) Model() *ai.Model                   { return s.model }
func (s *authTestSession) SessionManager() *coding.SessionManager {
	return s.sessionManager
}
func (s *authTestSession) SetModel(_ context.Context, model *ai.Model, options coding.ModelMutationOptions) error {
	if s.setErr != nil {
		return s.setErr
	}
	s.model = model
	s.setModels = append(s.setModels, model)
	s.setPersist = append(s.setPersist, options.Persist)
	return nil
}

func (s *authTestSession) persistAt(index int) bool {
	if index >= len(s.setPersist) {
		return false
	}
	return s.setPersist[index]
}

func newAuthTestRuntime(t *testing.T) *coding.ModelRuntime {
	t.Helper()
	runtime, err := coding.CreateModelRuntime(coding.CreateModelRuntimeOptions{
		Credentials:       ai.NewInMemoryCredentialStore(),
		DisableModelsJSON: true,
	})
	if err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	return runtime
}

func newAuthTestWiring(t *testing.T) (*AuthWiring, *authTestSession) {
	t.Helper()
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	runtime := newAuthTestRuntime(t)
	session := &authTestSession{runtime: runtime, model: &ai.Model{Provider: "unknown", ID: "unknown", API: "unknown"}}
	screen := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	editorContainer := &tui.Container{}
	editor := NewCustomEditor(editorTestHost{}, tui.EditorTheme{}, NewAppKeybindingsManager(nil, ""), CustomEditorOptions{})
	editorContainer.AddChild(editor)
	wiring := &AuthWiring{
		Slot:            NewSelectorSlot(screen, editorContainer, editor),
		EditorContainer: editorContainer,
		Editor:          editor,
		UI:              screen,
		Session:         session,
		AuthPath:        "/tmp/auth.json",
	}
	return wiring, session
}

// TestAuthLoginProviderOptions covers the provider listing.
func TestAuthLoginProviderOptions(t *testing.T) {
	wiring, _ := newAuthTestWiring(t)

	all := wiring.GetLoginProviderOptions("")
	if len(all) == 0 {
		t.Fatal("no providers")
	}
	// Preferred partners first, then sorted by name.
	for i := 1; i < len(all); i++ {
		if coding.ComparePreferredProviders(all[i-1].ID, all[i-1].Name, all[i].ID, all[i].Name) > 0 {
			t.Fatalf("not sorted: %q > %q", all[i-1].Name, all[i].Name)
		}
	}
	// Filtering by auth type.
	for _, provider := range wiring.GetLoginProviderOptions("oauth") {
		if provider.AuthType != "oauth" {
			t.Fatalf("oauth filter returned %q", provider.AuthType)
		}
	}
	for _, provider := range wiring.GetLoginProviderOptions("api_key") {
		if provider.AuthType != "api_key" {
			t.Fatalf("api_key filter returned %q", provider.AuthType)
		}
	}
	// Every entry has a method and a non-empty id.
	for _, provider := range all {
		if provider.ID == "" || provider.Method == nil {
			t.Fatalf("bad provider %+v", provider)
		}
	}

	// The reference lookup matches ids and names case-insensitively.
	first := all[0]
	if matches := wiring.FindLoginProviderOptions(strings.ToUpper(first.ID)); len(matches) == 0 {
		t.Fatalf("no match for %q", first.ID)
	}
	if matches := wiring.FindLoginProviderOptions("  "); len(matches) != 0 {
		t.Fatalf("blank ref matched: %+v", matches)
	}
	if matches := wiring.FindLoginProviderOptions("nope-nope"); len(matches) != 0 {
		t.Fatalf("unknown ref matched: %+v", matches)
	}
}

// TestAuthLogoutProviderOptions covers the credential listing.
func TestAuthLogoutProviderOptions(t *testing.T) {
	wiring, _ := newAuthTestWiring(t)
	store := ai.NewInMemoryCredentialStore()
	runtime, err := coding.CreateModelRuntime(coding.CreateModelRuntimeOptions{
		Credentials: store, DisableModelsJSON: true,
	})
	if err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	session, ok := wiring.Session.(*authTestSession)
	if !ok {
		t.Fatalf("Session = %T, want *authTestSession", wiring.Session)
	}
	session.runtime = runtime

	// No credentials: empty list.
	options, err := wiring.GetLogoutProviderOptions(context.Background())
	if err != nil || len(options) != 0 {
		t.Fatalf("options = %+v, err = %v", options, err)
	}
}

// TestAuthLoginCommandRouting covers the command routing: a blank reference
// opens the authentication-method selector, and a reference with no match opens
// the provider list pre-filled with it (upstream's showLoginProviderSelector
// passes the reference as the initial search input).
func TestAuthLoginCommandRouting(t *testing.T) {
	wiring, _ := newAuthTestWiring(t)

	wiring.HandleLoginCommand(context.Background(), "")
	if !wiring.Slot.HasActiveSelector() {
		t.Fatal("a blank reference opened no selector")
	}
	active := wiring.Slot.ActiveSelectorComponent()
	if rendered := strings.Join(active.Render(80), "\n"); !strings.Contains(rendered, "Select authentication method") {
		t.Fatalf("a blank reference opened %T, want the authentication-method selector", active)
	}

	wiring.Slot.DisposeActiveSelector()
	wiring.HandleLoginCommand(context.Background(), "definitely-not-a-provider")
	providers, ok := wiring.Slot.ActiveSelectorComponent().(*OAuthSelectorComponent)
	if !ok {
		t.Fatalf("an unknown reference opened %T, want the provider list", wiring.Slot.ActiveSelectorComponent())
	}
	if got := providers.searchInput.Value(); got != "definitely-not-a-provider" {
		t.Fatalf("provider search = %q, want the reference as the initial search", got)
	}
}

// Reference: pi v1.10.0 (23b38e60d) interactive-mode.ts handleLoginCommand
// checks `if (!providerRef)`, not a trim. JavaScript trim leaves U+0085, so a
// `/login` reference containing only U+0085 is a search term, not a blank.
func TestAuthLoginCommandKeepsJSWhitespaceReference(t *testing.T) {
	wiring, _ := newAuthTestWiring(t)
	defer wiring.Slot.DisposeActiveSelector()

	wiring.HandleLoginCommand(context.Background(), "\u0085")
	providers, ok := wiring.Slot.ActiveSelectorComponent().(*OAuthSelectorComponent)
	if !ok {
		t.Fatalf("U+0085 reference opened %T, want the provider list", wiring.Slot.ActiveSelectorComponent())
	}
	if got := providers.searchInput.Value(); got != "\u0085" {
		t.Fatalf("provider search = %q, want U+0085", got)
	}
}

// TestAuthShowAuthPrompt covers the prompt mapping.
func TestAuthShowAuthPrompt(t *testing.T) {
	wiring, _ := newAuthTestWiring(t)

	// Select prompts delegate to the extension selector seam.
	wiring.ShowAuthSelect = func(_ *LoginDialogComponent, prompt ai.AuthPrompt) (string, error) {
		if prompt.Type != ai.AuthPromptSelect {
			t.Fatalf("prompt type = %q", prompt.Type)
		}
		return "chosen", nil
	}
	dialog := NewLoginDialogComponent(nil, nil, "p", nil, "", "")
	value, err := wiring.ShowAuthPrompt(dialog, ai.AuthPrompt{Type: ai.AuthPromptSelect})
	if err != nil || value != "chosen" {
		t.Fatalf("value = %q, err = %v", value, err)
	}

	// Without the seam the select prompt cancels.
	wiring.ShowAuthSelect = nil
	if _, err := wiring.ShowAuthPrompt(dialog, ai.AuthPrompt{Type: ai.AuthPromptSelect}); err == nil {
		t.Fatal("expected cancellation")
	}

	// A manual-code prompt waits on the dialog; the seam signals when the
	// prompt is ready so the test can submit a value.
	wiring.ShowAuthSelect = nil
	promptReady := make(chan struct{}, 1)
	wiring.OnPromptShown = func() { promptReady <- struct{}{} }
	done := make(chan struct{})
	var gotValue string
	var gotErr error
	go func() {
		defer close(done)
		gotValue, gotErr = wiring.ShowAuthPrompt(dialog, ai.AuthPrompt{Type: ai.AuthPromptManualCode, Message: "code"})
	}()
	select {
	case <-promptReady:
	case <-time.After(2 * time.Second):
		dialog.cancel()
		t.Fatal("manual-code prompt was not shown")
	}
	dialog.input.SetValue("typed")
	dialog.HandleInput("\r")
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		dialog.cancel()
		t.Fatal("manual-code prompt did not return")
	}
	if gotErr != nil || gotValue != "typed" {
		t.Fatalf("value = %q, err = %v", gotValue, gotErr)
	}

	// An abort closes the prompt with the cancellation error.
	done = make(chan struct{})
	go func() {
		defer close(done)
		gotValue, gotErr = wiring.ShowAuthPrompt(dialog, ai.AuthPrompt{Type: ai.AuthPromptText, Message: "value"})
	}()
	select {
	case <-promptReady:
	case <-time.After(2 * time.Second):
		dialog.cancel()
		t.Fatal("text prompt was not shown")
	}
	dialog.cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("text prompt did not return after cancel")
	}
	if gotErr == nil {
		t.Fatalf("expected cancellation, got %q", gotValue)
	}

	// A concurrent browser callback cancels manual input without cancelling the
	// login dialog itself (upstream callback-server.ts's manualAbort signal).
	promptCtx, cancelPrompt := context.WithCancel(context.Background())
	defer cancelPrompt()
	dialog = NewLoginDialogComponent(nil, nil, "p", nil, "", "")
	done = make(chan struct{})
	go func() {
		defer close(done)
		gotValue, gotErr = wiring.ShowAuthPrompt(dialog, ai.AuthPrompt{
			Type: ai.AuthPromptManualCode, Message: "code", Ctx: promptCtx,
		})
	}()
	select {
	case <-promptReady:
	case <-time.After(2 * time.Second):
		cancelPrompt()
		t.Fatal("context-bound prompt was not shown")
	}
	cancelPrompt()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		dialog.cancel()
		t.Fatal("context-bound prompt did not return after context cancel")
	}
	if gotErr == nil {
		t.Fatalf("expected prompt-context cancellation, got %q", gotValue)
	}
}

// TestAuthNotifyDialog covers the event mapping.
func TestAuthNotifyDialog(t *testing.T) {
	wiring, _ := newAuthTestWiring(t)
	dialog := NewLoginDialogComponent(nil, nil, "p", nil, "", "")
	check := func(event ai.AuthEvent, parts ...string) {
		t.Helper()
		wiring.NotifyAuthDialog(dialog, event)
		lines := strings.Join(dialog.Render(60), "\n")
		for _, part := range parts {
			if !strings.Contains(lines, part) {
				t.Fatalf("%s dialog render = %q, want %q", event.Type, lines, part)
			}
		}
	}
	check(ai.AuthEvent{Type: ai.AuthEventAuthURL, URL: "https://example.com", Instructions: "open"}, "https://example.com", "open")
	check(ai.AuthEvent{Type: ai.AuthEventDeviceCode, VerificationURI: "https://x", UserCode: "ABC"}, "https://x", "ABC")
	check(ai.AuthEvent{Type: ai.AuthEventInfo, Message: "info"}, "info")
	check(ai.AuthEvent{Type: ai.AuthEventProgress, Message: "working"}, "working")
}

// messageRecorder records messages from background goroutines.
type messageRecorder struct {
	mu       sync.Mutex
	messages []string
}

func (r *messageRecorder) add(message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages = append(r.messages, message)
}

func (r *messageRecorder) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.messages)
}

func (r *messageRecorder) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.messages) == 0 {
		return ""
	}
	return r.messages[len(r.messages)-1]
}

// TestAuthCompleteAuthentication covers the post-login model selection.
func TestAuthCompleteAuthentication(t *testing.T) {
	wiring, session := newAuthTestWiring(t)
	statuses := &messageRecorder{}
	errorsShown := &messageRecorder{}
	wiring.ShowStatus = statuses.add
	wiring.ShowError = errorsShown.add
	wiring.ShowWarning = func(string) {}
	wiring.ScheduleTimer = func(ms int, fn func()) func() { return func() {} }
	screen, ok := wiring.UI.(*tui.MainScreen)
	if !ok {
		t.Fatalf("UI = %T, want *tui.MainScreen", wiring.UI)
	}
	authenticated := []string{}
	wiring.OnAuthenticated = func(model *ai.Model, hasModel bool) {
		if hasModel {
			authenticated = append(authenticated, model.ID)
		} else {
			authenticated = append(authenticated, "<none>")
		}
	}

	// A known previous model skips the selection logic.
	session.model = &ai.Model{ID: "m", Provider: "anthropic"}
	wiring.CompleteProviderAuthentication(context.Background(), "anthropic", "Anthropic", "oauth", session.model)
	if want := "Logged in to Anthropic. Credentials saved to /tmp/auth.json"; statuses.len() != 1 || statuses.last() != want {
		t.Fatalf("statuses = %v, want %q", statuses.messages, want)
	}
	if len(authenticated) != 1 || authenticated[0] != "<none>" {
		t.Fatalf("authenticated = %v", authenticated)
	}

	// An unknown previous model with a provider default defers the selection
	// until the catalog refresh completes. Without a catalog the runtime
	// reports that no models are available.
	session.model = &ai.Model{Provider: "unknown", ID: "unknown", API: "unknown"}
	before := errorsShown.len()
	wiring.CompleteProviderAuthentication(context.Background(), "anthropic", "Anthropic", "api_key", session.model)
	waitForCondition(t, func() bool {
		screen.RenderNow(true)
		return errorsShown.len() > before
	})
	if want := "Saved API key for Anthropic, but no models are available for that provider. Use /model to select a model."; errorsShown.last() != want {
		t.Fatalf("errors = %v, want %q", errorsShown.messages, want)
	}
	if want := "Saved API key for Anthropic. Credentials saved to /tmp/auth.json"; statuses.last() != want {
		t.Fatalf("statuses = %v, want %q", statuses.messages, want)
	}

	// llama.cpp defers unconditionally (no provider default), so its guidance
	// arrives from the refresh callback rather than the call itself (D816).
	session.model = &ai.Model{Provider: "unknown", ID: "unknown", API: "unknown"}
	before = errorsShown.len()
	wiring.CompleteProviderAuthentication(context.Background(), "llama.cpp", "llama.cpp", "api_key", session.model)
	waitForCondition(t, func() bool {
		screen.RenderNow(true)
		return errorsShown.len() > before
	})
	if want := "Saved API key for llama.cpp. Credentials saved to /tmp/auth.json"; statuses.last() != want {
		t.Fatalf("statuses = %v, want %q", statuses.messages, want)
	}
	if want := "Saved API key for llama.cpp. No llama.cpp models are loaded. Use /llama to load a model, then /model to select it."; errorsShown.last() != want {
		t.Fatalf("errors = %v, want %q", errorsShown.messages, want)
	}

	// A provider without a configured default reports the guidance error
	// synchronously (no deferral).
	session.model = &ai.Model{Provider: "unknown", ID: "unknown", API: "unknown"}
	wiring.CompleteProviderAuthentication(context.Background(), "no-default-provider", "NoDefault", "api_key", session.model)
	if want := `Saved API key for NoDefault, but no default model is configured for provider "no-default-provider". Use /model to select a model.`; errorsShown.last() != want {
		t.Fatalf("errors = %v, want %q", errorsShown.messages, want)
	}
}

// newAuthDefaultTestWiring builds a runtime with a configured openai
// credential and returns three non-default chat model ids for selection tests.
// The caller installs the provider recommendation and refresh hook.
func newAuthDefaultTestWiring(t *testing.T) (*AuthWiring, *authTestSession, *ai.Provider, []string) {
	t.Helper()
	t.Setenv("PI_OFFLINE", "1")
	wiring, session := newAuthTestWiring(t)
	store := ai.NewInMemoryCredentialStore()
	if _, err := store.Modify(context.Background(), "openai", func(*ai.Credential) (*ai.Credential, error) {
		return &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "sk-test"}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	refreshOnCreate := false
	runtime, err := coding.CreateModelRuntime(coding.CreateModelRuntimeOptions{
		Credentials: store, DisableModelsJSON: true, RefreshOnCreate: &refreshOnCreate,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { <-runtime.Dispose() })
	allowNetwork := false
	if _, err := runtime.Refresh(t.Context(), &coding.ModelsRefreshCallOptions{AllowNetwork: &allowNetwork}); err != nil {
		t.Fatal(err)
	}
	provider := runtime.GetProvider("openai")
	if provider == nil {
		t.Fatal("runtime has no openai provider")
	}
	session.runtime = runtime
	wiring.Settings = coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{})
	session.sessionManager = coding.NewSessionManager(t.TempDir(), &coding.SessionManagerOptions{Persist: new(false)})

	defaultID := coding.DefaultModelPerProvider["openai"]
	var ids []string
	for _, model := range runtime.GetModels("openai") {
		if model.ID != defaultID {
			ids = append(ids, model.ID)
		}
	}
	if len(ids) < 3 {
		t.Fatalf("openai catalog has too few non-default models: %v", ids)
	}
	return wiring, session, provider, ids
}

// Reference: pi v1.11.0 1b602e5b5 modes/interactive/interactive-mode.ts
// completeProviderAuthentication waits for an account default even when a
// bundled model is already available, and does not save the recommendation as
// a user preference.
func TestAuthCompleteAuthenticationWaitsForAccountDefault(t *testing.T) {
	wiring, session, provider, ids := newAuthDefaultTestWiring(t)
	recommendation := ids[0]
	var mu sync.Mutex
	recommended := ""
	provider.GetDefaultModelID = func() string {
		mu.Lock()
		defer mu.Unlock()
		return recommended
	}
	started := make(chan struct{})
	release := make(chan struct{})
	provider.RefreshModels = func(*ai.RefreshModelsContext) error {
		close(started)
		<-release
		mu.Lock()
		recommended = recommendation
		mu.Unlock()
		return nil
	}

	statuses := &messageRecorder{}
	errorsShown := &messageRecorder{}
	warnings := &messageRecorder{}
	wiring.ShowStatus = statuses.add
	wiring.ShowError = errorsShown.add
	wiring.ShowWarning = warnings.add
	wiring.ScheduleTimer = func(int, func()) func() { return func() {} }
	inline := &inlinePostUI{TUI: wiring.UI, posted: make(chan struct{}, 1)}
	wiring.UI = inline
	previous := &ai.Model{Provider: "unknown", ID: "unknown", API: "unknown"}
	session.model = previous

	wiring.CompleteProviderAuthentication(t.Context(), "openai", "OpenAI", "oauth", previous)
	if got := statuses.last(); !strings.Contains(got, "Refreshing model catalog") {
		t.Fatalf("status = %q, want deferred refresh", got)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("catalog refresh did not start")
	}
	if len(session.setModels) != 0 {
		t.Fatalf("selected before refresh settled: %v", session.setModels)
	}
	close(release)
	select {
	case <-inline.posted:
	case <-time.After(2 * time.Second):
		t.Fatal("catalog refresh callback did not run")
	}
	if len(session.setModels) != 1 || session.setModels[0].ID != recommendation {
		t.Fatalf("selected = %v, want %s", session.setModels, recommendation)
	}
	if session.persistAt(0) {
		t.Fatal("account recommendation was saved as a user preference")
	}
	if errorsShown.len() != 0 || warnings.len() != 0 {
		t.Fatalf("errors = %v, warnings = %v", errorsShown.messages, warnings.messages)
	}
}

// Reference: pi v1.11.0 1b602e5b5 modes/interactive/interactive-mode.ts
// completeProviderAuthentication honors a saved choice before the login
// recommendation, restores a session model that first becomes available, and
// ignores choices for another provider.
func TestAuthCompleteAuthenticationPrefersSessionAndSavedChoices(t *testing.T) {
	wiring, session, provider, ids := newAuthDefaultTestWiring(t)
	recommendedID, savedID, previousID := ids[0], ids[1], ids[2]
	provider.GetDefaultModelID = func() string { return recommendedID }
	provider.RefreshModels = func(*ai.RefreshModelsContext) error { return nil }

	run := func(t *testing.T, wantID string) {
		t.Helper()
		statuses := &messageRecorder{}
		errorsShown := &messageRecorder{}
		wiring.ShowStatus = statuses.add
		wiring.ShowError = errorsShown.add
		wiring.ShowWarning = func(string) {}
		wiring.ScheduleTimer = func(int, func()) func() { return func() {} }
		inline := &inlinePostUI{TUI: wiring.UI, posted: make(chan struct{}, 1)}
		wiring.UI = inline
		previous := &ai.Model{Provider: "unknown", ID: "unknown", API: "unknown"}
		session.model = previous
		session.setModels = nil
		session.setPersist = nil
		wiring.CompleteProviderAuthentication(t.Context(), "openai", "OpenAI", "oauth", previous)
		select {
		case <-inline.posted:
		case <-time.After(2 * time.Second):
			t.Fatal("catalog refresh callback did not run")
		}
		if errorsShown.len() != 0 {
			t.Fatalf("errors = %v", errorsShown.messages)
		}
		if len(session.setModels) != 1 || session.setModels[0].ID != wantID {
			t.Fatalf("selected = %v, want %s", session.setModels, wantID)
		}
		if session.persistAt(0) {
			t.Fatal("account default selection was persisted")
		}
	}

	t.Run("saved choice before recommendation", func(t *testing.T) {
		wiring.Settings.SetDefaultModelAndProvider("openai", savedID)
		run(t, savedID)
	})
	t.Run("session model before saved choice", func(t *testing.T) {
		wiring.Settings.SetDefaultModelAndProvider("openai", savedID)
		session.sessionManager = coding.NewSessionManager(t.TempDir(), &coding.SessionManagerOptions{Persist: new(false)})
		session.sessionManager.AppendModelChange("openai", previousID)
		run(t, previousID)
	})
	t.Run("choice for another provider is ignored", func(t *testing.T) {
		wiring.Settings.SetDefaultModelAndProvider("anthropic", "claude-opus-5-5")
		session.sessionManager = coding.NewSessionManager(t.TempDir(), &coding.SessionManagerOptions{Persist: new(false)})
		session.sessionManager.AppendModelChange("anthropic", "claude-opus-5-5")
		run(t, recommendedID)
	})
}

// pi v1.4.0 interactive-mode.ts showLoginProviderSelector words the empty list
// per auth type: account providers for OAuth, API key providers otherwise.
func TestLoginProviderEmptyMessagesMatchUpstream(t *testing.T) {
	for _, testCase := range []struct{ authType, want string }{
		{"oauth", "No account providers available."},
		{"api_key", "No API key providers available."},
		{"", "No login providers available."},
	} {
		if got := loginProviderEmptyMessage(testCase.authType); got != testCase.want {
			t.Fatalf("loginProviderEmptyMessage(%q) = %q, want %q", testCase.authType, got, testCase.want)
		}
	}
}

// pi v1.5.2 (b4afdddf) core/preferred-providers.ts compareProviders: the login
// and logout lists put the preferred partner providers first, in their order,
// then every other provider by name.
func TestAuthProviderOptionsPreferPartners(t *testing.T) {
	wiring, _ := newAuthTestWiring(t)
	options := wiring.GetLoginProviderOptions("")
	if len(options) < 2 {
		t.Fatalf("only %d providers", len(options))
	}
	seen := make([]string, 0, len(options))
	for _, option := range options {
		if len(seen) == 0 || seen[len(seen)-1] != option.ID {
			seen = append(seen, option.ID)
		}
	}
	// A provider with both auth methods contributes two adjacent rows.
	if len(seen) < 2 || seen[0] != "radius" || seen[1] != "openrouter" {
		t.Fatalf("login order starts with %v, want radius and openrouter first", seen[:min(len(seen), 5)])
	}
	var last *string
	for _, option := range options {
		if coding.IsPreferredProvider(option.ID) {
			continue
		}
		name := option.Name
		if last != nil && coding.ComparePreferredProviders("", *last, "", name) > 0 {
			t.Fatalf("remaining providers are not sorted by name: %q > %q", *last, name)
		}
		last = &name
	}
}

// A cancelled login must stay quiet, like the reference: upstream throws
// Error("Login cancelled") when the prompt signal aborts
// (interactive-mode.ts:6542), and the interactive flow treats that as the user
// backing out rather than a failure. Login can also return the bare
// context.Canceled from the credential queue's own select, which used to reach
// the user as "Failed to login to <provider>: context canceled".
func TestReportLoginErrorStaysQuietForACancelledLogin(t *testing.T) {
	var shown []string
	wiring := &AuthWiring{ShowError: func(message string) { shown = append(shown, message) }}
	for _, err := range []error{
		context.Canceled,
		errLoginCancelled{},
		fmt.Errorf("wrapped: %w", context.Canceled),
	} {
		shown = nil
		wiring.reportLoginError(err, "Anthropic", "Logged in to", "Failed to login to")
		if len(shown) != 0 {
			t.Fatalf("reportLoginError(%v) showed %q, want nothing", err, shown)
		}
	}
	// A real failure still reports.
	shown = nil
	wiring.reportLoginError(errors.New("boom"), "Anthropic", "Logged in to", "Failed to login to")
	if len(shown) != 1 || shown[0] != "Failed to login to Anthropic: boom" {
		t.Fatalf("real failure showed %q", shown)
	}
}

// TestAuthLlamaCppDefersSelectionUntilTheCatalogRefresh pins D816: upstream's
// deferSelection is
//
//	isUnknownModel(previousModel) &&
//	(isLlamaCpp || (hasDefaultModelProvider(providerId) && !snapshotHasDefault))
//
// (interactive-mode.ts:6422-6429, v1.8.0), so llama.cpp defers UNCONDITIONALLY
// because its catalog is loaded by the model manager, not a provider default.
// Pier's `HasDefaultModelProvider(providerID) && ...` is false for llama.cpp
// (it has no DefaultModelPerProvider entry), so the guidance ran before the
// refresh that could have filled the catalog.
func TestAuthLlamaCppDefersSelectionUntilTheCatalogRefresh(t *testing.T) {
	wiring, session := newAuthTestWiring(t)
	var statuses, errorsShown []string
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.ShowError = func(message string) { errorsShown = append(errorsShown, message) }
	wiring.ShowWarning = func(string) {}
	wiring.ScheduleTimer = func(int, func()) func() { return func() {} }
	wiring.OnAuthenticated = func(*ai.Model, bool) {}
	session.model = &ai.Model{Provider: "unknown", ID: "unknown", API: "unknown"}

	wiring.CompleteProviderAuthentication(t.Context(), "llama.cpp", "llama.cpp", "api_key", session.model)

	// The reference shows "Refreshing model catalog…" and only reports the
	// guidance from inside the refresh callback.
	deferred := false
	for _, message := range statuses {
		if strings.Contains(message, "Refreshing model catalog") {
			deferred = true
		}
	}
	if !deferred {
		t.Fatalf("statuses = %v, want the deferred refresh status", statuses)
	}
	for _, message := range errorsShown {
		if strings.Contains(message, "No llama.cpp models are loaded") {
			t.Fatalf("errors = %v, want the guidance deferred until the refresh settles", errorsShown)
		}
	}
}

// The login program status names the provider's display name; the reference
// reports `Log in to ${providerName}`, never the internal provider id.
//
// Reference: pi v1.10.0 (23b38e60d) modes/interactive/interactive-mode.ts:6690.
func TestLoginBlockedStatusNamesTheProvider(t *testing.T) {
	wiring, session := newAuthTestWiring(t)
	capture := &authStatusPostCapture{TUI: wiring.UI, posts: make(chan func(), 1)}
	wiring.UI = capture
	reporter, statuses := newProgramStatusReport(t, "fixture")
	wiring.ProgramStatus = reporter
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseLogin := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseLogin)
	provider := session.runtime.GetProvider("openai")
	provider.Auth.APIKey.Login = func(*ai.AuthInteraction) (*ai.ApiKeyCredential, error) {
		close(entered)
		<-release
		return nil, errors.New("synthetic login failure")
	}
	wiring.ShowApiKeyLoginDialog(context.Background(), "openai", "OpenAI")
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		releaseLogin()
		t.Fatal("API key login did not start")
	}
	blocked := lastStatus(t, statuses())
	releaseLogin()
	select {
	case apply := <-capture.posts:
		apply()
	case <-time.After(time.Second):
		t.Fatal("login did not post completion")
	}
	if blocked.State != tui.ProgramStatusBlocked || blocked.Kind != tui.ProgramStatusKindAuth {
		t.Fatalf("login status = %+v, want a blocked auth status", blocked)
	}
	if blocked.Message != "Log in to OpenAI" {
		t.Fatalf("login status message = %q, want the provider name", blocked.Message)
	}
}

// inlinePostUI runs UI.Post callbacks inline and signals when one ran, so a
// test can wait for a background refresh callback to finish.
type inlinePostUI struct {
	tui.TUI
	posted chan struct{}
}

func (u *inlinePostUI) Post(fn func()) {
	fn()
	u.posted <- struct{}{}
}

// Reference: pi v1.11.0 968e93846 interactive-mode.ts
// completeProviderAuthentication runs maybeWarnAboutAnthropicSubscriptionAuth
// after a completed login. newAuthWiring's OnAuthenticated was a no-op, so a
// user who logged in to an Anthropic subscription key never saw the warning
// until a later model cycle or a restart.
func TestAuthOnAuthenticatedRunsSubscriptionWarning(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	credentials := ai.NewInMemoryCredentialStore()
	if _, err := credentials.Modify(context.Background(), "anthropic", func(*ai.Credential) (*ai.Credential, error) {
		return &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "sk-ant-oat01-test"}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	runtime, err := coding.CreateModelRuntime(coding.CreateModelRuntimeOptions{
		Credentials: credentials, DisableModelsJSON: true,
	})
	if err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	model := &ai.Model{Provider: "anthropic", ID: "m"}
	app.startup.Session = &startupTestSession{runtime: runtime, model: model}
	warnings := make(chan string, 1)
	app.startup.ShowWarning = func(message string) {
		select {
		case warnings <- message:
		default:
		}
	}

	newAuthWiring(app).OnAuthenticated(model, true)
	select {
	case got := <-warnings:
		if got != AnthropicSubscriptionAuthWarning {
			t.Fatalf("warning = %q, want %q", got, AnthropicSubscriptionAuthWarning)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("login did not check the Anthropic subscription warning")
	}
}

// Reference: pi v1.10.0 (23b38e60d) modes/interactive/interactive-mode.ts
// completeProviderAuthentication uses the OAuth provider's signedInLabel for
// statuses and errors before falling back to "Logged in to <name>".
func TestCompleteProviderAuthenticationUsesSignedInLabel(t *testing.T) {
	wiring, session := newAuthTestWiring(t)
	provider := session.runtime.GetProvider("openai")
	if provider == nil || provider.Auth.OAuth == nil {
		t.Fatal("runtime has no openai OAuth provider")
	}
	previous := provider.Auth.OAuth.SignedInLabel
	provider.Auth.OAuth.SignedInLabel = "ChatGPT account connected"
	t.Cleanup(func() { provider.Auth.OAuth.SignedInLabel = previous })

	inline := &inlinePostUI{TUI: wiring.UI, posted: make(chan struct{}, 1)}
	wiring.UI = inline
	statuses := &messageRecorder{}
	wiring.ShowStatus = statuses.add
	wiring.ShowError = func(string) {}
	wiring.ShowWarning = func(string) {}
	wiring.ScheduleTimer = func(int, func()) func() { return func() {} }

	previousModel := &ai.Model{Provider: "openai", ID: "gpt-5"}
	session.model = previousModel
	wiring.CompleteProviderAuthentication(context.Background(), "openai", "OpenAI", "oauth", previousModel)
	select {
	case <-inline.posted:
	case <-time.After(2 * time.Second):
		t.Fatal("catalog refresh callback did not run")
	}
	if got, want := statuses.last(), "ChatGPT account connected. Credentials saved to /tmp/auth.json"; got != want {
		t.Fatalf("status = %q, want %q", got, want)
	}
}

// Reference: pi v1.10.0 (23b38e60d) modes/interactive/interactive-mode.ts
// showLoginDialog passes provider.auth.oauth.loginLabel as the dialog title
// override, so provider wording such as "Sign in with ChatGPT" replaces the
// generic "Login to <provider>".
func TestLoginDialogTitleUsesProviderLoginLabel(t *testing.T) {
	wiring, session := newAuthTestWiring(t)
	provider := session.runtime.GetProvider("openai")
	if provider == nil || provider.Auth.OAuth == nil {
		t.Fatal("runtime has no openai OAuth provider")
	}
	previousLogin := provider.Auth.OAuth.Login
	entered := make(chan struct{})
	provider.Auth.OAuth.Login = func(interaction *ai.AuthInteraction) (*ai.OAuthCredential, error) {
		close(entered)
		<-interaction.Ctx.Done()
		return nil, interaction.Ctx.Err()
	}
	t.Cleanup(func() { provider.Auth.OAuth.Login = previousLogin })

	inline := &inlinePostUI{TUI: wiring.UI, posted: make(chan struct{}, 1)}
	wiring.UI = inline
	wiring.ShowWarning = func(string) {}
	wiring.ShowError = func(string) {}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wiring.ShowLoginDialog(ctx, "openai", "OpenAI")
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("login flow did not start")
	}
	if len(wiring.EditorContainer.Children) == 0 {
		t.Fatal("login dialog was not mounted")
	}
	dialog, ok := wiring.EditorContainer.Children[0].(*LoginDialogComponent)
	if !ok {
		t.Fatalf("mounted child is %T, want *LoginDialogComponent", wiring.EditorContainer.Children[0])
	}
	rendered := strings.Join(dialog.Render(120), "\n")
	if !strings.Contains(rendered, "Sign in with ChatGPT") {
		t.Fatalf("dialog title missing provider login label: %q", rendered)
	}
	cancel()
	select {
	case <-inline.posted:
	case <-time.After(time.Second):
		t.Fatal("login completion was not posted after context cancellation")
	}
}

// Reference: pi v1.10.0 (23b38e60d) modes/interactive/interactive-mode.ts
// loginProvider passes dialog.signal as the runtime login signal, so pressing
// Escape cancels the pending OAuth flow instead of leaving it polling.
func TestLoginDialogCancelCancelsTheLoginFlow(t *testing.T) {
	wiring, session := newAuthTestWiring(t)
	provider := session.runtime.GetProvider("openai")
	if provider == nil || provider.Auth.OAuth == nil {
		t.Fatal("runtime has no openai OAuth provider")
	}
	previousLogin := provider.Auth.OAuth.Login
	entered := make(chan struct{})
	aborted := make(chan error, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	provider.Auth.OAuth.Login = func(interaction *ai.AuthInteraction) (*ai.OAuthCredential, error) {
		close(entered)
		select {
		case <-interaction.Ctx.Done():
			aborted <- interaction.Ctx.Err()
			return nil, interaction.Ctx.Err()
		case <-release:
			aborted <- nil
			return nil, errors.New("released")
		}
	}
	t.Cleanup(func() { provider.Auth.OAuth.Login = previousLogin })

	inline := &inlinePostUI{TUI: wiring.UI, posted: make(chan struct{}, 1)}
	wiring.UI = inline
	wiring.ShowWarning = func(string) {}
	wiring.ShowError = func(string) {}
	ctx := t.Context()
	wiring.ShowLoginDialog(ctx, "openai", "OpenAI")
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("login flow did not start")
	}
	if len(wiring.EditorContainer.Children) == 0 {
		t.Fatal("login dialog was not mounted")
	}
	dialog, ok := wiring.EditorContainer.Children[0].(*LoginDialogComponent)
	if !ok {
		t.Fatalf("mounted child is %T, want *LoginDialogComponent", wiring.EditorContainer.Children[0])
	}
	dialog.HandleInput("\x1b")
	select {
	case err := <-aborted:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("login flow context cancel error = %v, want context.Canceled", err)
		}
	case <-time.After(250 * time.Millisecond):
		unblock()
		select {
		case <-inline.posted:
		case <-time.After(time.Second):
		}
		t.Fatal("dialog cancel did not cancel the login flow context")
	}
	select {
	case <-inline.posted:
	case <-time.After(time.Second):
		t.Fatal("login completion was not posted after cancellation")
	}
}

// deadlineCredentialStore records the deadlines of list and delete operations.
type deadlineCredentialStore struct {
	*ai.InMemoryCredentialStore
	mu             sync.Mutex
	listDeadline   time.Time
	deleteDeadline time.Time
}

func (s *deadlineCredentialStore) List(ctx context.Context) ([]ai.CredentialInfo, error) {
	deadline, _ := ctx.Deadline()
	s.mu.Lock()
	s.listDeadline = deadline
	s.mu.Unlock()
	return s.InMemoryCredentialStore.List(ctx)
}

func (s *deadlineCredentialStore) Delete(ctx context.Context, providerID string) error {
	deadline, _ := ctx.Deadline()
	s.mu.Lock()
	s.deleteDeadline = deadline
	s.mu.Unlock()
	return s.InMemoryCredentialStore.Delete(ctx, providerID)
}

func checkCredentialTimeoutDeadline(t *testing.T, name string, deadline time.Time) {
	t.Helper()
	if deadline.IsZero() {
		t.Fatalf("%s context has no deadline, want the 15s credential-operation timeout", name)
	}
	remaining := time.Until(deadline)
	if remaining < 14*time.Second || remaining > 16*time.Second {
		t.Fatalf("%s deadline is %v away, want about 15s", name, remaining)
	}
}

// Reference: pi v1.10.0 (23b38e60d) modes/interactive/interactive-mode.ts
// getLogoutProviderOptions and showOAuthSelector bound listCredentials and
// logout with AbortSignal.timeout(15_000).
func TestAuthLogoutOperationsUseCredentialTimeout(t *testing.T) {
	wiring, session := newAuthTestWiring(t)
	store := &deadlineCredentialStore{InMemoryCredentialStore: ai.NewInMemoryCredentialStore()}
	if _, err := store.Modify(context.Background(), "openai", func(*ai.Credential) (*ai.Credential, error) {
		return &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "sk-test"}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	runtime, err := coding.CreateModelRuntime(coding.CreateModelRuntimeOptions{
		Credentials: store, DisableModelsJSON: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	session.runtime = runtime
	wiring.ShowStatus = func(string) {}
	wiring.ShowError = func(string) {}
	wiring.ShowWarning = func(string) {}

	options, err := wiring.GetLogoutProviderOptions(context.Background())
	if err != nil || len(options) != 1 {
		t.Fatalf("GetLogoutProviderOptions = %+v, %v", options, err)
	}
	store.mu.Lock()
	listDeadline := store.listDeadline
	store.mu.Unlock()
	checkCredentialTimeoutDeadline(t, "list", listDeadline)

	wiring.ShowOAuthSelector(context.Background(), "logout")
	active, ok := wiring.Slot.ActiveSelectorComponent().(*OAuthSelectorComponent)
	if !ok {
		t.Fatalf("active selector is %T, want *OAuthSelectorComponent", wiring.Slot.ActiveSelectorComponent())
	}
	active.onSelect("openai", "api_key")
	store.mu.Lock()
	deleteDeadline := store.deleteDeadline
	store.mu.Unlock()
	checkCredentialTimeoutDeadline(t, "delete", deleteDeadline)
}

// blockingRefreshStore holds the first credential read until release, so the
// post-login catalog refresh stays in flight while the test replaces the
// session.
type blockingRefreshStore struct {
	ai.CredentialStore
	once    sync.Once
	started chan struct{}
	release chan struct{}
}

func (s *blockingRefreshStore) Read(ctx context.Context, providerID string) (*ai.Credential, error) {
	s.once.Do(func() {
		close(s.started)
		<-s.release
	})
	return s.CredentialStore.Read(ctx, providerID)
}

// pi v1.11.0 7df308e0b modes/interactive/interactive-mode.ts
// completeProviderAuthentication: a refresh callback of a replaced session
// returns before reporting a timeout or touching the new session.
func TestCompleteProviderAuthenticationIgnoresReplacedSession(t *testing.T) {
	wiring, _ := newAuthTestWiring(t)
	store := &blockingRefreshStore{
		CredentialStore: ai.NewInMemoryCredentialStore(),
		started:         make(chan struct{}),
		release:         make(chan struct{}),
	}
	refresh := false
	runtime, err := coding.CreateModelRuntime(coding.CreateModelRuntimeOptions{
		Credentials: store, DisableModelsJSON: true, RefreshOnCreate: &refresh,
	})
	if err != nil {
		t.Fatal(err)
	}
	previousModel := &ai.Model{Provider: "unknown", ID: "unknown", API: "unknown"}
	makeSession := func() *coding.AgentSession {
		dir := t.TempDir()
		persist := false
		session, err := coding.NewAgentSession(&coding.SessionConfig{
			Cwd: dir, Model: previousModel,
			StreamFn: func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
				return nil
			},
			Sessions: coding.NewSessionManager(dir, &coding.SessionManagerOptions{Persist: &persist}),
			Control:  &coding.AgentSessionControl{ModelRuntime: runtime},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(session.Dispose)
		return session
	}
	shared := &AppSession{AgentSession: makeSession()}
	replacement := makeSession()
	wiring.Session = shared

	statuses := &messageRecorder{}
	warnings := &messageRecorder{}
	errorsShown := &messageRecorder{}
	wiring.ShowStatus = statuses.add
	wiring.ShowWarning = warnings.add
	wiring.ShowError = errorsShown.add
	wiring.ScheduleTimer = func(int, func()) func() { return func() {} }
	inline := &inlinePostUI{TUI: wiring.UI, posted: make(chan struct{}, 1)}
	wiring.UI = inline

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wiring.CompleteProviderAuthentication(ctx, "anthropic", "Anthropic", "oauth", previousModel)
	select {
	case <-store.started:
	case <-time.After(2 * time.Second):
		t.Fatal("catalog refresh did not start")
	}

	// The shared AppSession wrapper stays the same object; only its embedded
	// session is swapped, as bindSessionManager does on a replacement.
	shared.AgentSession = replacement
	cancel()
	close(store.release)
	select {
	case <-inline.posted:
	case <-time.After(2 * time.Second):
		t.Fatal("login refresh callback did not run")
	}
	if warnings.len() != 0 {
		t.Fatalf("replaced session warning = %q, want none", warnings.last())
	}
	if errorsShown.len() != 0 {
		t.Fatalf("replaced session error = %q, want none", errorsShown.last())
	}
	if statuses.len() != 1 {
		t.Fatalf("statuses = %v, want only the initial refreshing status", statuses.messages)
	}
}
