package interactive

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/internal/offloop"
	"github.com/dat267/pier/tui"
)

// Port of the login/logout wiring of
// src/modes/interactive/interactive-mode.ts (getLoginProviderOptions,
// getLogoutProviderOptions, findLoginProviderOptions, handleLoginCommand,
// startProviderLogin, showLoginAuthTypeSelector, showLoginProviderSelector,
// showOAuthSelector, showAuthSelect, showAuthPrompt, notifyAuthDialog,
// loginProvider, showLoginDialog, showApiKeyLoginDialog,
// completeProviderAuthentication, showAmbientAuthDialog).
//
// Divergences: the extension-selector dialog is a seam (D41) and the
// runtime/collaborators are injected (D90).

// AuthSession is the session surface the auth wiring needs.
type AuthSession interface {
	ModelRuntime() *coding.ModelRuntime
	Model() *ai.Model
	SessionManager() *coding.SessionManager
	SetModel(ctx context.Context, model *ai.Model, options coding.ModelMutationOptions) error
}

// authSessionHandleProvider lets the shared AppSession wrapper tell a login
// callback whether its embedded session was replaced; test sessions without it
// fall back to identity of the AuthSession value itself.
type authSessionHandleProvider interface {
	AuthSessionHandle() *coding.AgentSession
}

func authSessionHandle(session AuthSession) *coding.AgentSession {
	if provider, ok := session.(authSessionHandleProvider); ok {
		return provider.AuthSessionHandle()
	}
	return nil
}

// sameAuthSession reports whether the wiring still holds the captured session.
func sameAuthSession(current, captured AuthSession, capturedHandle *coding.AgentSession) bool {
	if current != captured {
		return false
	}
	currentHandle := authSessionHandle(current)
	if capturedHandle != nil || currentHandle != nil {
		return currentHandle == capturedHandle
	}
	return true
}

// AuthWiring wires the login/logout flows.
type AuthWiring struct {
	Slot            *SelectorSlot
	EditorContainer *tui.Container
	Editor          tui.Component
	UI              tui.TUI
	Session         AuthSession
	Settings        *coding.SettingsManager
	// D200: interactive dialogs inherit the mode-owned clipboard backend.
	CopyClipboard func(string, func(error))

	// ShowAuthSelect shows the select prompt (extension UI seam; D41).
	// ProgramStatus reports the login as blocked over OSC 7501 while it waits for the user.
	ProgramStatus *ProgramStatusReporter

	// ShowAuthSelect shows the select prompt (extension UI seam; D41).
	ShowAuthSelect func(dialog *LoginDialogComponent, prompt ai.AuthPrompt) (string, error)
	// ShowStatus/ShowError/ShowWarning report messages.
	ShowStatus  func(message string)
	ShowError   func(message string)
	ShowWarning func(message string)
	// UpdateAvailableProviderCount refreshes the footer provider count.
	UpdateAvailableProviderCount func()
	// UpdateEditorBorderColor refreshes the editor border.
	UpdateEditorBorderColor func()
	// OnAuthenticated runs the post-login hooks (subscription warning, eggs).
	OnAuthenticated func(model *ai.Model, hasModel bool)
	// RequestRender requests a render.
	RequestRender func()
	// AuthPath is the auth.json path shown in the statuses.
	AuthPath string
	// DocsPath is the docs directory (amazon-bedrock details).
	DocsPath string
	// Radius MCP configuration is read/written off-loop; the app drains writes
	// before shutdown and reloads only after an accepted update succeeds.
	AgentDir        string
	McpConfigQueue  *offloop.Queue
	OnMcpConfigured func(done func())
	// ScheduleTimer schedules the refresh timeout (test seam).
	ScheduleTimer func(ms int, fn func()) func()
	// OnPromptShown runs after a dialog prompt is created (test seam).
	OnPromptShown func()
}

func (w *AuthWiring) showStatus(message string) {
	if w.ShowStatus != nil {
		w.ShowStatus(message)
	}
}

func (w *AuthWiring) showError(message string) {
	if w.ShowError != nil {
		w.ShowError(message)
	}
}

func (w *AuthWiring) showWarning(message string) {
	if w.ShowWarning != nil {
		w.ShowWarning(message)
	}
}

func (w *AuthWiring) requestRender() {
	if w.RequestRender != nil {
		w.RequestRender()
	} else if w.UI != nil {
		w.UI.RequestRender(false)
	}
}

func (w *AuthWiring) restoreEditor() {
	if w.EditorContainer == nil {
		return
	}
	w.EditorContainer.Clear()
	if w.Editor != nil {
		w.EditorContainer.AddChild(w.Editor)
	}
	if w.UI != nil && w.Editor != nil {
		w.UI.SetFocus(w.Editor)
	}
	w.requestRender()
}

// GetLoginProviderOptions lists the login providers.
func (w *AuthWiring) GetLoginProviderOptions(authType string) []AuthSelectorProvider {
	var options []AuthSelectorProvider
	runtime := w.Session.ModelRuntime()
	for _, provider := range runtime.GetProviders() {
		authStatus := runtime.GetProviderAuthStatus(provider.ID)
		var status *ai.AuthCheck
		if authStatus.Configured {
			checkType := "api_key"
			if runtime.IsUsingOAuth(provider.ID) {
				checkType = "oauth"
			}
			source := authStatus.Source
			if authStatus.Label != "" {
				source = authStatus.Label
			}
			status = &ai.AuthCheck{Type: checkType, Source: source}
		}
		unresolved := !authStatus.Configured && authStatus.Source == "stored"
		subscription := provider.Auth.OAuth != nil && provider.Auth.OAuth.IsSubscription
		if (authType == "" || authType == "oauth") && provider.Auth.OAuth != nil {
			options = append(options, AuthSelectorProvider{
				ID: provider.ID, Name: provider.Name, AuthType: "oauth",
				Method: provider.Auth.OAuth, Status: status, Unresolved: unresolved, Subscription: &subscription,
			})
		}
		if (authType == "" || authType == "api_key") && provider.Auth.APIKey != nil {
			options = append(options, AuthSelectorProvider{
				ID: provider.ID, Name: provider.Name, AuthType: "api_key",
				Method: provider.Auth.APIKey, Status: status, Unresolved: unresolved, Subscription: &subscription,
			})
		}
	}
	// Preferred partners first, then by name (pi v1.5.2 preferred-providers.ts).
	sort.SliceStable(options, func(i int, j int) bool {
		return coding.ComparePreferredProviders(options[i].ID, options[i].Name, options[j].ID, options[j].Name) < 0
	})
	return options
}

// authCredentialTimeout bounds credential listing and removal on the logout
// path, like the reference's AbortSignal.timeout(15_000).
const authCredentialTimeout = 15 * time.Second

// GetLogoutProviderOptions lists the stored credentials.
func (w *AuthWiring) GetLogoutProviderOptions(ctx context.Context) ([]AuthSelectorProvider, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, authCredentialTimeout)
	defer cancel()
	credentials, err := w.Session.ModelRuntime().ListCredentials(ctx)
	if err != nil {
		return nil, err
	}
	runtime := w.Session.ModelRuntime()
	options := make([]AuthSelectorProvider, 0, len(credentials))
	for _, credential := range credentials {
		name := credential.ProviderID
		subscription := false
		if provider := runtime.GetProvider(credential.ProviderID); provider != nil {
			name = provider.Name
			subscription = provider.Auth.OAuth != nil && provider.Auth.OAuth.IsSubscription
		}
		options = append(options, AuthSelectorProvider{
			ID: credential.ProviderID, Name: name, AuthType: credential.Type,
			Status: &ai.AuthCheck{Type: credential.Type, Source: "stored credential"}, Subscription: &subscription,
		})
	}
	// The stable sort keeps a provider's account rows together and, like the
	// login list, puts preferred partners first (pi v1.5.2 preferred-providers.ts).
	sort.SliceStable(options, func(i int, j int) bool {
		return coding.ComparePreferredProviders(options[i].ID, options[i].Name, options[j].ID, options[j].Name) < 0
	})
	return options, nil
}

// FindLoginProviderOptions finds the providers matching a reference.
func (w *AuthWiring) FindLoginProviderOptions(providerRef string) []AuthSelectorProvider {
	normalized := ai.JSLower(ai.JSTrim(providerRef))
	if normalized == "" {
		return nil
	}
	var matches []AuthSelectorProvider
	for _, provider := range w.GetLoginProviderOptions("") {
		if ai.JSLower(provider.ID) == normalized || ai.JSLower(provider.Name) == normalized {
			matches = append(matches, provider)
		}
	}
	return matches
}

// HandleLoginCommand handles `/login [provider]`.
func (w *AuthWiring) HandleLoginCommand(ctx context.Context, providerRef string) {
	if providerRef == "" {
		w.ShowLoginAuthTypeSelector(ctx, nil)
		return
	}
	providerOptions := w.FindLoginProviderOptions(providerRef)
	if len(providerOptions) == 1 {
		w.StartProviderLogin(ctx, providerOptions[0])
		return
	}
	if len(providerOptions) > 1 {
		ids := map[string]bool{}
		for _, provider := range providerOptions {
			ids[provider.ID] = true
		}
		if len(ids) == 1 {
			w.ShowLoginAuthTypeSelector(ctx, providerOptions)
			return
		}
	}
	w.ShowLoginProviderSelector(ctx, "", providerRef)
}

// StartProviderLogin starts the provider's login flow.
func (w *AuthWiring) StartProviderLogin(ctx context.Context, providerOption AuthSelectorProvider) {
	w.startProviderLogin(ctx, providerOption, nil)
}

func (w *AuthWiring) startProviderLogin(ctx context.Context, providerOption AuthSelectorProvider, onBack func()) {
	switch {
	case providerOption.AuthType == "oauth":
		w.showLoginDialog(ctx, providerOption.ID, providerOption.Name, onBack)
	case hasInteractiveLogin(providerOption.Method):
		w.showApiKeyLoginDialog(ctx, providerOption.ID, providerOption.Name, onBack)
	default:
		w.showAmbientAuthDialog(providerOption, onBack)
	}
}

func hasInteractiveLogin(method any) bool {
	switch typed := method.(type) {
	case *ai.ApiKeyAuth:
		return typed != nil && typed.Login != nil
	case ai.ApiKeyAuth:
		return typed.Login != nil
	}
	return false
}

// ShowLoginAuthTypeSelector shows the auth-type picker.
func (w *AuthWiring) ShowLoginAuthTypeSelector(ctx context.Context, providerOptions []AuthSelectorProvider) {
	var radiusOption *AuthSelectorProvider
	radiusText, radiusLabel := "", ""
	if providerOptions == nil {
		for _, provider := range w.GetLoginProviderOptions("oauth") {
			if provider.ID == "radius" {
				radiusOption = &provider
				radiusText = "Sign in with " + provider.Name
				radiusLabel = radiusText + formatAuthSelectorProviderStatus(provider)
				break
			}
		}
	}
	oauthLabel := "Sign in with an account"
	for _, provider := range providerOptions {
		if provider.AuthType != "oauth" {
			continue
		}
		if oauth, ok := provider.Method.(*ai.OAuthAuth); ok && oauth != nil && oauth.LoginLabel != "" {
			oauthLabel = oauth.LoginLabel
		}
	}
	apiKeyLabel := "Sign in with an API key"

	available := map[string]bool{}
	if providerOptions != nil {
		for _, provider := range providerOptions {
			available[provider.AuthType] = true
		}
	} else {
		available["oauth"] = true
		available["api_key"] = true
	}
	var options []string
	if available["oauth"] {
		options = append(options, oauthLabel)
	}
	if available["api_key"] {
		options = append(options, apiKeyLabel)
	}
	if radiusOption != nil {
		options = append(options, radiusLabel)
	}
	if len(options) == 0 {
		w.showStatus("No login methods available.")
		return
	}
	if providerOptions != nil && len(options) == 1 {
		w.StartProviderLogin(ctx, providerOptions[0])
		return
	}

	title := "Select authentication method:"
	if len(providerOptions) > 0 {
		title = "Select authentication method for " + providerOptions[0].Name + ":"
	}
	w.Slot.Show(func(done func()) CreatedSelector {
		onSelect := func(option string) {
			done()
			if radiusOption != nil && option == radiusLabel {
				w.startProviderLogin(ctx, *radiusOption, func() { w.ShowLoginAuthTypeSelector(ctx, nil) })
				return
			}
			authType := "api_key"
			if option == oauthLabel {
				authType = "oauth"
			}
			if providerOptions != nil {
				for _, provider := range providerOptions {
					if provider.AuthType == authType {
						w.startProviderLogin(ctx, provider, func() {
							w.ShowLoginAuthTypeSelector(ctx, providerOptions)
						})
						return
					}
				}
				return
			}
			w.ShowLoginProviderSelector(ctx, authType, "")
		}
		onCancel := func() {
			done()
			w.requestRender()
		}
		if radiusOption != nil {
			selector := newRadiusLoginMenu(title, options, radiusLabel, radiusText, onSelect, onCancel)
			return CreatedSelector{Component: selector, Focus: selector, Dispose: selector.Dispose}
		}
		selector := NewExtensionSelectorComponent(title, options, onSelect, onCancel)
		return CreatedSelector{Component: selector, Focus: selector, Dispose: selector.Dispose}
	})
}

// loginProviderEmptyMessage is the status for an empty login-provider list
// (upstream showLoginProviderSelector).
func loginProviderEmptyMessage(authType string) string {
	switch authType {
	case "oauth":
		return "No account providers available."
	case "api_key":
		return "No API key providers available."
	default:
		return "No login providers available."
	}
}

// ShowLoginProviderSelector shows the login provider list.
func (w *AuthWiring) ShowLoginProviderSelector(ctx context.Context, authType string, initialSearchInput string) {
	providerOptions := w.GetLoginProviderOptions(authType)
	if len(providerOptions) == 0 {
		w.showStatus(loginProviderEmptyMessage(authType))
		return
	}
	w.Slot.Show(func(done func()) CreatedSelector {
		selector := NewOAuthSelectorComponent("login", providerOptions,
			func(providerID string, selectedAuthType string) {
				done()
				for _, provider := range providerOptions {
					if provider.ID == providerID && provider.AuthType == selectedAuthType {
						w.startProviderLogin(ctx, provider, func() {
							w.ShowLoginProviderSelector(ctx, authType, initialSearchInput)
						})
						return
					}
				}
			},
			func() {
				done()
				if authType != "" {
					w.ShowLoginAuthTypeSelector(ctx, nil)
				} else {
					w.requestRender()
				}
			},
			initialSearchInput)
		return CreatedSelector{Component: selector, Focus: selector}
	})
}

// ShowOAuthSelector shows the login/logout selector.
func (w *AuthWiring) ShowOAuthSelector(ctx context.Context, mode string) {
	if mode == "login" {
		w.ShowLoginAuthTypeSelector(ctx, nil)
		return
	}
	providerOptions, err := w.GetLogoutProviderOptions(ctx)
	if err != nil {
		w.showError("Could not read stored credentials: " + err.Error())
		return
	}
	if len(providerOptions) == 0 {
		w.showStatus("No stored credentials to remove. /logout only removes credentials saved by /login; environment variables and models.json config are unchanged.")
		return
	}
	w.Slot.Show(func(done func()) CreatedSelector {
		selector := NewOAuthSelectorComponent(mode, providerOptions,
			func(providerID string, _ string) {
				done()
				var providerOption *AuthSelectorProvider
				for index := range providerOptions {
					if providerOptions[index].ID == providerID {
						providerOption = &providerOptions[index]
						break
					}
				}
				if providerOption == nil {
					return
				}
				logoutCtx, cancel := context.WithTimeout(ctx, authCredentialTimeout)
				defer cancel()
				if err := w.Session.ModelRuntime().Logout(logoutCtx, providerOption.ID); err != nil {
					message := err.Error()
					if _, ok := errors.AsType[*coding.CredentialSynchronizationError](err); ok {
						w.showError("Credentials removed for " + providerOption.Name +
							", but local model state could not be synchronized: " + message)
					} else {
						w.showError("Logout failed: " + message)
					}
					return
				}
				if w.UpdateAvailableProviderCount != nil {
					w.UpdateAvailableProviderCount()
				}
				if providerOption.AuthType == "oauth" {
					w.showStatus("Logged out of " + providerOption.Name)
				} else {
					w.showStatus("Removed stored API key for " + providerOption.Name +
						". Environment variables and models.json config are unchanged.")
				}
			},
			func() {
				done()
				w.requestRender()
			},
			"")
		return CreatedSelector{Component: selector, Focus: selector}
	})
}

func (w *AuthWiring) showAuthSelect(dialog *LoginDialogComponent, prompt ai.AuthPrompt) (string, error) {
	var response <-chan LoginInputResult
	if dialog.providerID != "radius" {
		response = dialog.ShowSelect(prompt.Message, prompt.SelectOptions)
	} else {
		results := make(chan LoginInputResult, 1)
		response = results
		w.post(func() {
			labels := make([]string, 0, len(prompt.SelectOptions))
			for _, option := range prompt.SelectOptions {
				labels = append(labels, option.Label)
			}
			w.Slot.Show(func(done func()) CreatedSelector {
				finish := func(result LoginInputResult) {
					done()
					w.showDialog(dialog)
					results <- result
				}
				selector := NewExtensionSelectorComponent(prompt.Message, labels,
					func(label string) {
						for _, option := range prompt.SelectOptions {
							if option.Label == label && option.ID != "" {
								finish(LoginInputResult{Value: option.ID})
								return
							}
						}
						finish(LoginInputResult{Err: errLoginCancelled{}})
					},
					func() { finish(LoginInputResult{Err: errLoginCancelled{}}) },
					ExtensionSelectorOptions{Description: "Radius is a service crafted for Pi by the builders of Pi, Earendil Works"})
				return CreatedSelector{Component: selector, Focus: selector, Dispose: selector.Dispose}
			})
		})
	}
	select {
	case result := <-response:
		if result.Err != nil {
			return "", errLoginCancelled{}
		}
		return result.Value, nil
	case <-dialog.Aborted():
		return "", errLoginCancelled{}
	}
}

// ShowAuthPrompt maps an auth prompt onto the dialog.
func (w *AuthWiring) ShowAuthPrompt(dialog *LoginDialogComponent, prompt ai.AuthPrompt) (string, error) {
	var response <-chan LoginInputResult
	switch prompt.Type {
	case ai.AuthPromptSelect:
		if w.ShowAuthSelect != nil {
			return w.ShowAuthSelect(dialog, prompt)
		}
		return "", errLoginCancelled{}
	case ai.AuthPromptManualCode:
		response = dialog.ShowManualInput(prompt.Message)
	default:
		response = dialog.ShowPrompt(prompt.Message, prompt.Placeholder)
	}
	if w.OnPromptShown != nil {
		w.OnPromptShown()
	}
	var promptDone <-chan struct{}
	if prompt.Ctx != nil {
		promptDone = prompt.Ctx.Done()
	}
	select {
	case result := <-response:
		if result.Err != nil {
			return "", errLoginCancelled{}
		}
		return result.Value, nil
	case <-dialog.Aborted():
		return "", errLoginCancelled{}
	case <-promptDone:
		return "", errLoginCancelled{}
	}
}

// NotifyAuthDialog maps an auth event onto the dialog.
func (w *AuthWiring) NotifyAuthDialog(dialog *LoginDialogComponent, event ai.AuthEvent) {
	switch event.Type {
	case ai.AuthEventAuthURL:
		dialog.ShowAuth(event.URL, event.Instructions)
	case ai.AuthEventDeviceCode:
		dialog.showDeviceCode(event.VerificationURI, event.UserCode,
			deviceCodeConfirmFlag(event.OpenBrowserOnConfirm),
			deviceCodeConfirmFlag(event.CopyCodeOnConfirm))
		dialog.ShowWaiting("Waiting for authentication...")
	case ai.AuthEventInfo:
		dialog.ShowInfo(event.Message, event.Links, false)
	default:
		dialog.ShowProgress(event.Message)
	}
}

// LoginProvider runs the runtime login for a dialog.
func (w *AuthWiring) LoginProvider(ctx context.Context, dialog *LoginDialogComponent, providerID string, method string) error {
	loginCtx := ctx
	if loginCtx == nil {
		loginCtx = context.Background()
	}
	if dialog != nil {
		var cancel context.CancelFunc
		loginCtx, cancel = context.WithCancel(loginCtx)
		defer cancel()
		go func() {
			select {
			case <-dialog.Aborted():
				cancel()
			case <-loginCtx.Done():
			}
		}()
	}
	interaction := &ai.AuthInteraction{
		Ctx:    loginCtx,
		Prompt: func(prompt ai.AuthPrompt) (string, error) { return w.ShowAuthPrompt(dialog, prompt) },
		Notify: func(event ai.AuthEvent) { w.NotifyAuthDialog(dialog, event) },
		GetDeviceID: func() string {
			if w.Settings == nil {
				return ""
			}
			return w.Settings.GetOrCreateDeviceID()
		},
	}
	_, err := w.Session.ModelRuntime().Login(providerID, method, interaction)
	return err
}

// post marshals a mutation from a login flow's goroutine onto the UI loop.
func (w *AuthWiring) post(fn func()) {
	if w.UI != nil {
		w.UI.Post(fn)
		return
	}
	fn()
}

// startLogin runs a login flow off the UI loop and posts its continuation back.
// This is D156: an inline login would wait on the dialog for input that only
// the blocked loop could deliver.
//
// The flow waits on the dialog for input, so running it on the loop would
// deadlock: the loop would sit inside the flow, unable to deliver the keystroke
// the flow is waiting for. Upstream awaits the flow inline, which its
// single-threaded runtime can afford; here the flow gets its own goroutine and
// touches the UI only through posted mutations (the dialog marshals its own).
// The continuation runs on the loop, because restoring the editor, reporting
// errors and synchronizing the model all mutate UI and session state.
func (w *AuthWiring) startLogin(ctx context.Context, dialog *LoginDialogComponent, providerID string, providerName string, authType string, previousModel *ai.Model, onBack func()) {
	// ProgramStatusReporter belongs to the UI owner, just like the dialog.
	// Report before dispatching work, then clear only on the completion post.
	if w.ProgramStatus != nil {
		w.ProgramStatus.SetBlocked("login", &BlockedStatus{
			Kind: tui.ProgramStatusKindAuth, Message: "Log in to " + providerName,
		})
	}
	go func() {
		err := w.LoginProvider(ctx, dialog, providerID, authType)
		w.post(func() {
			if w.ProgramStatus != nil {
				w.ProgramStatus.SetBlocked("login", nil)
			}
			w.restoreEditor()
			if err != nil {
				syncPrefix, failurePrefix := "Logged in to", "Failed to login to"
				if authType == "api_key" {
					syncPrefix, failurePrefix = "Saved API key for", "Failed to save API key for"
				}
				w.reportLoginError(err, providerName, syncPrefix, failurePrefix)
				// Return the user to the previous screen on ANY cancelled login,
				// including the bare context.Canceled the credential queue can
				// surface, not just the sentinel text.
				if (errors.Is(err, context.Canceled) || err.Error() == coding.AuthLoginCancelledMessage) && onBack != nil {
					onBack()
				}
				return
			}
			w.CompleteProviderAuthentication(ctx, providerID, providerName, authType, previousModel)
			if providerID == "radius" && authType == "oauth" {
				w.offerRadiusMcpServer(providerName)
			}
		})
	}()
}

// ShowLoginDialog runs an OAuth login.
func (w *AuthWiring) ShowLoginDialog(ctx context.Context, providerID string, providerName string) {
	w.showLoginDialog(ctx, providerID, providerName, nil)
}

func (w *AuthWiring) showLoginDialog(ctx context.Context, providerID string, providerName string, onBack func()) {
	previousModel := w.Session.Model()
	title := ""
	if provider := w.Session.ModelRuntime().GetProvider(providerID); provider != nil && provider.Auth.OAuth != nil {
		title = provider.Auth.OAuth.LoginLabel
	}
	dialog := w.newLoginDialog(providerID, providerName, title, func(bool, string) {})
	w.showDialog(dialog)
	w.startLogin(ctx, dialog, providerID, providerName, "oauth", previousModel, onBack)
}

// ShowApiKeyLoginDialog runs an API-key login.
func (w *AuthWiring) ShowApiKeyLoginDialog(ctx context.Context, providerID string, providerName string) {
	w.showApiKeyLoginDialog(ctx, providerID, providerName, nil)
}

func (w *AuthWiring) showApiKeyLoginDialog(ctx context.Context, providerID string, providerName string, onBack func()) {
	previousModel := w.Session.Model()
	dialog := w.newLoginDialog(providerID, providerName, "", func(bool, string) {})
	if providerID == "amazon-bedrock" {
		theme := ActiveTheme()
		docsPath := "providers.md"
		if w.DocsPath != "" {
			docsPath = w.DocsPath + "/providers.md"
		}
		dialog.ShowDetails([]string{
			theme.Fg("text", "You can also use an AWS profile, IAM keys, or role-based credentials."),
			theme.Fg("muted", "See:"),
			theme.Fg("accent", "  "+docsPath),
		})
	}
	w.showDialog(dialog)
	w.startLogin(ctx, dialog, providerID, providerName, "api_key", previousModel, onBack)
}

// offerRadiusMcpServer ports the post-OAuth offer in interactive-mode.ts.
// Only global config is considered; provider auth is forbidden in project config.
func (w *AuthWiring) offerRadiusMcpServer(providerName string) {
	if w.McpConfigQueue == nil {
		return
	}
	agentDir := w.AgentDir
	mcpPath := filepath.Join(agentDir, "mcp.json")
	w.McpConfigQueue.Go(func() {
		name, config := coding.PrepareRadiusMcpServerConfig(agentDir)
		if config == nil {
			return
		}
		w.post(func() {
			w.Slot.Show(func(done func()) CreatedSelector {
				selector := NewExtensionSelectorComponent(
					"Configure the "+providerName+" MCP for the best experience within Pi and to add web search?",
					[]string{"Yes", "No"},
					func(option string) {
						done()
						if option != "Yes" {
							return
						}
						w.McpConfigQueue.Go(func() {
							replaced, err := coding.AddMcpServerConfig(mcpPath, name, config)
							w.post(func() {
								if err != nil {
									w.showError("Could not update " + mcpPath + ": " + err.Error())
									return
								}
								verb := "Added"
								if replaced {
									verb = "Updated"
								}
								status := fmt.Sprintf("%s MCP server %q in %s using the %s login.", verb, name, mcpPath, providerName)
								if w.OnMcpConfigured != nil {
									w.OnMcpConfigured(func() { w.showStatus(status) })
								} else {
									w.showStatus(status)
								}
							})
						})
					},
					func() { done(); w.requestRender() })
				return CreatedSelector{Component: selector, Focus: selector, Dispose: selector.Dispose}
			})
		})
	})
}

func (w *AuthWiring) reportLoginError(err error, providerName string, syncPrefix string, failurePrefix string) {
	if _, ok := errors.AsType[*coding.CredentialSynchronizationError](err); ok {
		w.showError(syncPrefix + " " + providerName + ", but local model state could not be synchronized: " + err.Error())
		return
	}
	// A cancelled login is the user backing out, not a failure: the reference
	// throws Error("Login cancelled") when the prompt signal aborts
	// (interactive-mode.ts:6542). Login can surface that as the sentinel text OR
	// as the credential queue's bare context.Canceled, so both stay quiet.
	if errors.Is(err, context.Canceled) || err.Error() == coding.AuthLoginCancelledMessage {
		return
	}
	w.showError(failurePrefix + " " + providerName + ": " + err.Error())
}

func (w *AuthWiring) newLoginDialog(providerID, providerName, title string, onComplete func(bool, string)) *LoginDialogComponent {
	dialog := NewLoginDialogComponent(w.UI, w.post, providerID, onComplete, providerName, title)
	dialog.copyClipboard = w.CopyClipboard
	return dialog
}

func (w *AuthWiring) showDialog(dialog *LoginDialogComponent) {
	if w.EditorContainer == nil {
		return
	}
	w.EditorContainer.Clear()
	w.EditorContainer.AddChild(dialog)
	if w.UI != nil {
		w.UI.SetFocus(dialog)
	}
	w.requestRender()
}

// ShowAmbientAuthDialog shows the ambient-auth info dialog.
func (w *AuthWiring) ShowAmbientAuthDialog(providerOption AuthSelectorProvider) {
	w.showAmbientAuthDialog(providerOption, nil)
}

func (w *AuthWiring) showAmbientAuthDialog(providerOption AuthSelectorProvider, onBack func()) {
	dialog := w.newLoginDialog(providerOption.ID, providerOption.Name, providerOption.Name+" setup", func(bool, string) {
		w.restoreEditor()
		if onBack != nil {
			onBack()
		}
	})
	methodName := "Authentication"
	switch typed := providerOption.Method.(type) {
	case *ai.ApiKeyAuth:
		if typed != nil && typed.Name != "" {
			methodName = typed.Name
		}
	}
	dialog.ShowInfo(methodName+" is configured outside "+coding.AppName+".", nil, true)
	w.showDialog(dialog)
}

// CompleteProviderAuthentication finishes a login with model selection.
func (w *AuthWiring) CompleteProviderAuthentication(ctx context.Context, providerID string, providerName string, authType string, previousModel *ai.Model) {
	session := w.Session
	sessionHandle := authSessionHandle(session)
	runtime := session.ModelRuntime()
	actionLabel := "Saved API key for " + providerName
	if authType == "oauth" {
		actionLabel = "Logged in to " + providerName
		if provider := runtime.GetProvider(providerID); provider != nil && provider.Auth.OAuth != nil &&
			provider.Auth.OAuth.SignedInLabel != "" {
			actionLabel = provider.Auth.OAuth.SignedInLabel
		}
	}

	// The bundled catalog cannot tell us which model this account recommends.
	provider := runtime.GetProvider(providerID)
	accountDefault := provider != nil && provider.GetDefaultModelID != nil
	defaultModelID, hasDefaultProvider := coding.DefaultModelPerProvider[providerID]
	// The reference's disjunct: a llama.cpp catalog is loaded by the model
	// manager, not by a provider default, so it always defers. Concatenating it
	// with the default check made the guidance run before that refresh (D816).
	deferSelection := IsUnknownModel(previousModel) &&
		(providerID == "llama.cpp" ||
			(accountDefault && provider.RefreshModels != nil) ||
			(hasDefaultProvider &&
				!hasDefaultModelInSnapshot(runtime.GetAvailableSnapshot(), providerID)))

	finish := func() {
		var selectedModel *ai.Model
		selectionError := ""
		if IsUnknownModel(previousModel) {
			providerModels := modelsForProvider(runtime.GetAvailableSnapshot(), providerID)
			switch {
			case providerID == "llama.cpp":
				selectionError = LlamaCppPostLoginGuidance(actionLabel, len(providerModels))
			case !hasDefaultProvider && !accountDefault:
				selectionError = actionLabel + ", but no default model is configured for provider \"" + providerID +
					"\". Use /model to select a model."
			case len(providerModels) == 0:
				selectionError = actionLabel + ", but no models are available for that provider. Use /model to select a model."
			default:
				find := func(candidateProvider string, modelID string) *ai.Model {
					if candidateProvider != providerID {
						return nil
					}
					for _, model := range providerModels {
						if model.ID == modelID {
							return model
						}
					}
					return nil
				}
				if accountDefault {
					if manager := session.SessionManager(); manager != nil {
						previous := manager.BranchSelection(func(providerID, modelID string) *ai.Model {
							return runtime.GetModel(providerID, modelID)
						})
						if previous != nil {
							selectedModel = find(previous.Provider, previous.ModelID)
						}
					}
					if selectedModel == nil && w.Settings != nil {
						if savedProvider, savedModel := w.Settings.GetDefaultProvider(), w.Settings.GetDefaultModel(); savedProvider != nil && savedModel != nil {
							selectedModel = find(*savedProvider, *savedModel)
						}
					}
				}
				if selectedModel == nil {
					selectedModel = coding.FindProviderDefault(runtime, providerID, providerModels)
				}
				if selectedModel == nil && (accountDefault || providerID == "radius") {
					selectedModel = providerModels[0]
				}
				if selectedModel == nil {
					selectionError = actionLabel + ", but its default model \"" + defaultModelID +
						"\" is not available. Use /model to select a model."
				} else if err := session.SetModel(ctx, selectedModel, coding.ModelMutationOptions{Persist: !accountDefault}); err != nil {
					selectedModel = nil
					selectionError = actionLabel + ", but selecting its default model failed: " + err.Error() +
						". Use /model to select a model."
				}
			}
		}

		if w.UpdateAvailableProviderCount != nil {
			w.UpdateAvailableProviderCount()
		}
		if w.UpdateEditorBorderColor != nil {
			w.UpdateEditorBorderColor()
		}
		if selectedModel != nil {
			w.showStatus(actionLabel + ". Selected " + selectedModel.ID + ". Credentials saved to " + w.AuthPath)
			if w.OnAuthenticated != nil {
				w.OnAuthenticated(selectedModel, true)
			}
			return
		}
		w.showStatus(actionLabel + ". Credentials saved to " + w.AuthPath)
		if selectionError != "" {
			w.showError(selectionError)
		} else if w.OnAuthenticated != nil {
			w.OnAuthenticated(nil, false)
		}
	}

	if deferSelection {
		w.showStatus(actionLabel + ". Credentials saved to " + w.AuthPath + ". Refreshing model catalog…")
	} else {
		finish()
	}

	refreshCtx, cancel := context.WithCancel(ctx)
	var cancelTimer func()
	if w.ScheduleTimer != nil {
		cancelTimer = w.ScheduleTimer(15000, cancel)
	} else {
		cancelTimer = func() {}
	}
	go func() {
		defer cancel()
		result, err := runtime.Refresh(refreshCtx, &coding.ModelsRefreshCallOptions{Providers: []string{providerID}})
		cancelTimer()
		// The warning/status mutations are marshaled onto the UI side.
		w.UI.Post(func() {
			// A session replacement retires the runtime and aborts its refresh; that
			// is not a timeout (pi v1.11.0 7df308e0b interactive-mode.ts).
			if !sameAuthSession(w.Session, session, sessionHandle) {
				return
			}
			if err != nil {
				w.showWarning(actionLabel + ", but its model catalog could not be refreshed: " + err.Error())
				return
			}
			if result.Aborted {
				w.showWarning(actionLabel + ", but its model catalog refresh timed out; using cached models.")
			} else if len(result.Errors) > 0 {
				w.showWarning(actionLabel + ", but its model catalog could not be refreshed; using cached models.")
			}
			if deferSelection && w.Session.Model() == previousModel {
				finish()
			}
			if w.UpdateAvailableProviderCount != nil {
				w.UpdateAvailableProviderCount()
			}
			w.requestRender()
		})
	}()
}

func hasDefaultModelInSnapshot(models []*ai.Model, providerID string) bool {
	defaultModelID, ok := coding.DefaultModelPerProvider[providerID]
	if !ok {
		return false
	}
	for _, model := range models {
		if model.Provider == providerID && model.ID == defaultModelID {
			return true
		}
	}
	return false
}

func modelsForProvider(models []*ai.Model, providerID string) []*ai.Model {
	var result []*ai.Model
	for _, model := range models {
		if model.Provider == providerID {
			result = append(result, model)
		}
	}
	return result
}

// newAuthWiring assembles the AuthWiring (port of the corresponding InteractiveMode wiring).
func newAuthWiring(app *App) *AuthWiring {
	wiring := &AuthWiring{
		// The model-catalog refresh after a login is given a ceiling so a stalled
		// provider cannot hang the flow (upstream scheduleTimer).
		ScheduleTimer: func(ms int, fn func()) func() {
			timer := time.AfterFunc(time.Duration(ms)*time.Millisecond, fn)
			return func() { timer.Stop() }
		},
		AgentDir:                     app.mcpAgentDir,
		McpConfigQueue:               app.offloopGroup.Queue(),
		OnMcpConfigured:              func(done func()) { app.commands.handleReloadCommand(done) },
		CopyClipboard:                app.copyClipboardAsync,
		Slot:                         app.slot,
		EditorContainer:              app.editorContainer,
		Editor:                       app.defaultEditor,
		UI:                           app.ui,
		Session:                      app.session,
		Settings:                     app.settings,
		ShowStatus:                   func(message string) { app.transcript.ShowStatus(message) },
		ShowError:                    func(message string) { app.showError(message) },
		ShowWarning:                  func(message string) { app.showWarning(message) },
		UpdateAvailableProviderCount: func() { app.startup.UpdateAvailableProviderCount() },
		UpdateEditorBorderColor:      func() { app.updateEditorBorderColor() },
		OnAuthenticated: func(model *ai.Model, hasModel bool) {
			// Upstream completeProviderAuthentication calls
			// maybeWarnAboutAnthropicSubscriptionAuth after login (D693 only
			// removed the daxnuts egg). A nil model falls back to the session's
			// current model, like upstream's no-argument call.
			if app.startup != nil {
				go app.startup.MaybeWarnAboutAnthropicSubscriptionAuth(context.Background(), model)
			}
			_ = hasModel
		},
		RequestRender: func() { app.ui.RequestRender(false) },
		AuthPath:      coding.GetAgentDir() + "/auth.json"}
	wiring.ShowAuthSelect = wiring.showAuthSelect
	return wiring
}
