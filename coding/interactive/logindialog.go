package interactive

import (
	"runtime"
	"slices"
	"sync"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of src/modes/interactive/components/login-dialog.ts: the login dialog
// that replaces the editor during the OAuth login flow.
//
// Divergences: prompts use result channels and browser opening stays on the
// login-flow goroutine, with the opener injected for platform wiring (D156).

// OpenBrowserFn opens a URL in the default browser.
type OpenBrowserFn func(url string)

// browserOpenerMu guards browserOpener: the login flow reads the opener on its
// own goroutine, so a test or embedder installing one mid-flow races the read
// (D540).
var (
	browserOpenerMu sync.RWMutex
	browserOpener   OpenBrowserFn = func(string) {}
)

// BrowserOpener is the installed browser opener (for tests).
func BrowserOpener() OpenBrowserFn {
	browserOpenerMu.RLock()
	defer browserOpenerMu.RUnlock()
	return browserOpener
}

// SetBrowserOpener installs the browser opener (D156).
func SetBrowserOpener(opener OpenBrowserFn) {
	if opener == nil {
		opener = func(string) {}
	}
	browserOpenerMu.Lock()
	browserOpener = opener
	browserOpenerMu.Unlock()
}

// openBrowser runs the installed opener under the read lock. The call itself runs
// outside the lock: it can exec and block, and holding the lock would stall a
// concurrent install for its whole lifetime.
func openBrowser(url string) {
	opener := BrowserOpener()
	opener(url)
}

// LoginInputResult is a login prompt outcome.
type LoginInputResult struct {
	Value string
	Err   error
}

// LoginDialogComponent is the login dialog.
type LoginDialogComponent struct {
	*tui.Container

	providerID       string
	contentContainer *tui.Container
	input            *tui.Input
	host             tui.RenderRequester
	post             func(func())
	copyClipboard    func(string, func(error))
	onComplete       func(success bool, message string)

	aborted chan struct{}
	pending chan LoginInputResult
	// selectList is the active select prompt's list; the dialog owns input
	// routing, so a select needs no focus switch.
	selectList *tui.SelectList
	// authUrl is the shown sign-in URL, which app.message.copy copies.
	authUrl *AuthUrlComponent
	// deviceCode is the pending Enter action for a device-code prompt.
	deviceCode *deviceCodeAction
	focused    bool
}

type deviceCodeAction struct {
	verificationURI      string
	userCode             string
	hint                 *tui.TruncatedText
	openBrowserOnConfirm bool
	copyCodeOnConfirm    bool
}

// clearDeviceCodeAction drops the pending action and the hint row it belonged
// to, so Enter cannot fire a device code whose panel is gone (upstream
// clearDeviceCodeAction removes the hint child).
func (c *LoginDialogComponent) clearDeviceCodeAction() {
	if c.deviceCode != nil && c.deviceCode.hint != nil {
		children := make([]tui.Component, 0, len(c.contentContainer.Children))
		for _, child := range c.contentContainer.Children {
			if child == tui.Component(c.deviceCode.hint) {
				continue
			}
			children = append(children, child)
		}
		c.contentContainer.Children = children
	}
	c.deviceCode = nil
}

// NewLoginDialogComponent creates the dialog. post marshals mutations from the
// login flow's goroutine onto the UI loop; a nil post applies them inline, for
// callers that drive the dialog from the loop themselves.
func NewLoginDialogComponent(host tui.RenderRequester, post func(func()), providerID string, onComplete func(success bool, message string), providerNameOverride string, titleOverride string) *LoginDialogComponent {
	theme := ActiveTheme()
	providerName := providerID
	if providerNameOverride != "" {
		providerName = providerNameOverride
	}
	title := "Login to " + providerName
	if titleOverride != "" {
		title = titleOverride
	}

	component := &LoginDialogComponent{
		Container:  &tui.Container{},
		providerID: providerID,
		host:       host,
		post:       post,
		onComplete: onComplete,
		aborted:    make(chan struct{}),
	}
	component.AddChild(NewDynamicBorder(nil))
	component.AddChild(tui.NewText(theme.Fg("accent", theme.Bold(title)), 1, 0, nil))
	component.contentContainer = &tui.Container{}
	component.AddChild(component.contentContainer)

	component.input = tui.NewInput(tui.InputOptions{})
	component.input.OnSubmit = func(value string) {
		if component.pending != nil {
			component.replaceInputWithSubmittedText(value)
			component.pending <- LoginInputResult{Value: value}
			component.pending = nil
		}
	}
	component.input.OnEscape = func() { component.cancel() }
	component.AddChild(NewDynamicBorder(nil))
	return component
}

// Aborted is closed when the login is cancelled (upstream's AbortSignal).
func (c *LoginDialogComponent) Aborted() <-chan struct{} { return c.aborted }

// runOnUI marshals a mutation onto the UI loop. The login flow runs on its own
// goroutine (it waits on the dialog for input, so running it on the loop would
// deadlock), which means every touch of the dialog tree — and of the fields the
// input handlers read, like pending and selectList — has to happen on the loop
// that renders the dialog and routes its keys.
func (c *LoginDialogComponent) runOnUI(fn func()) {
	if c.post != nil {
		c.post(fn)
		return
	}
	fn()
}

func (c *LoginDialogComponent) replaceInputWithSubmittedText(value string) {
	replaced := make([]tui.Component, 0, len(c.contentContainer.Children))
	for _, child := range c.contentContainer.Children {
		if child == tui.Component(c.input) {
			replaced = append(replaced, tui.NewText("> "+value, 0, 0, nil))
			continue
		}
		replaced = append(replaced, child)
	}
	c.contentContainer.Children = replaced
}

func (c *LoginDialogComponent) cancel() {
	c.clearDeviceCodeAction()
	select {
	case <-c.aborted:
	default:
		close(c.aborted)
	}
	if c.pending != nil {
		c.pending <- LoginInputResult{Err: errLoginCancelled{}}
		c.pending = nil
	}
	if c.onComplete != nil {
		c.onComplete(false, coding.AuthLoginCancelledMessage)
	}
}

// isAborted reports whether the login was cancelled (upstream this.signal.aborted).
func (c *LoginDialogComponent) isAborted() bool {
	select {
	case <-c.aborted:
		return true
	default:
		return false
	}
}

// errLoginCancelled is a prompt the user dismissed (upstream rejects with
// Error("Login cancelled")).
type errLoginCancelled struct{}

func (errLoginCancelled) Error() string { return coding.AuthLoginCancelledMessage }

// ShowAuth shows the authorization URL and instructions.
func (c *LoginDialogComponent) ShowAuth(url string, instructions string) {
	// Open only a normalized http(s) target: the platform URL handler would also
	// launch a file: URL or a custom protocol (pi v1.5.0 login-dialog.ts).
	// Opening the browser stays on the flow's goroutine: exec can block, and the
	// loop has to stay free to deliver input.
	target, isWebURL := coding.WebURL(url)
	if isWebURL {
		openBrowser(target)
	}
	displayURL := coding.DisplayURL(url)
	c.runOnUI(func() {
		theme := ActiveTheme()
		c.clearDeviceCodeAction()
		c.contentContainer.Clear()
		c.contentContainer.AddChild(tui.NewSpacer(1))
		c.authUrl = NewAuthUrlComponent(c.host, c.post, displayURL)
		c.authUrl.copyClipboard = c.copyClipboard
		c.contentContainer.AddChild(c.authUrl)

		if instructions != "" {
			c.contentContainer.AddChild(tui.NewSpacer(1))
			c.contentContainer.AddChild(tui.NewText(theme.Fg("warning", tui.SanitizeUntrustedText(instructions)), 1, 0, nil))
		}
		c.requestRender()
	})
}

// ShowDeviceCode shows the device-code verification URL and user code.
func (c *LoginDialogComponent) ShowDeviceCode(verificationURI string, userCode string) {
	c.showDeviceCode(verificationURI, userCode, true, true)
}

// showDeviceCode defaults omitted provider flags to true, matching upstream
// showDeviceCode's `?? true`.
func (c *LoginDialogComponent) showDeviceCode(verificationURI string, userCode string, openBrowserOnConfirm bool, copyCodeOnConfirm bool) {
	c.runOnUI(func() {
		theme := ActiveTheme()
		c.clearDeviceCodeAction()
		c.authUrl = nil
		c.contentContainer.Clear()
		c.contentContainer.AddChild(tui.NewSpacer(1))
		displayURL := coding.DisplayURL(verificationURI)
		c.contentContainer.AddChild(tui.NewText(theme.Fg("accent", webLink(displayURL, verificationURI)), 1, 0, nil))

		clickHint := "Ctrl+click to open"
		if runtime.GOOS == "darwin" {
			clickHint = "Cmd+click to open"
		}
		c.contentContainer.AddChild(tui.NewText(theme.Fg("dim", webLink(clickHint, verificationURI)), 1, 0, nil))
		c.contentContainer.AddChild(tui.NewSpacer(1))
		c.contentContainer.AddChild(tui.NewText(theme.Fg("warning", "Enter code: "+tui.SanitizeUntrustedText(userCode)), 1, 0, nil))
		if !c.isAborted() && (openBrowserOnConfirm || copyCodeOnConfirm) {
			actionLabel := "to copy code"
			if openBrowserOnConfirm {
				if copyCodeOnConfirm {
					actionLabel = "to open browser and copy code"
				} else {
					actionLabel = "to open browser"
				}
			}
			hint := tui.NewTruncatedText("("+KeyHint("tui.select.confirm", actionLabel)+")", 1, 0)
			c.contentContainer.AddChild(hint)
			c.deviceCode = &deviceCodeAction{
				verificationURI:      verificationURI,
				userCode:             userCode,
				hint:                 hint,
				openBrowserOnConfirm: openBrowserOnConfirm,
				copyCodeOnConfirm:    copyCodeOnConfirm,
			}
		}
		c.requestRender()
	})
}

// deviceCodeConfirmFlag resolves an optional upstream flag that defaults to true.
func deviceCodeConfirmFlag(flag *bool) bool {
	return flag == nil || *flag
}

// activateDeviceCode performs the device-code confirm action: copy the code,
// then open the verification page when it is a web URL (upstream
// activateDeviceCode).
func (c *LoginDialogComponent) activateDeviceCode(action *deviceCodeAction) {
	if action == nil {
		return
	}
	if action.copyCodeOnConfirm {
		c.setDeviceCodeStatus(action.hint, "Copying code...")
		copyClipboard := c.copyClipboard
		if copyClipboard == nil {
			copyClipboard = authURLCopier
		}
		copyClipboard(action.userCode, func(err error) {
			apply := func() {
				if err != nil {
					c.setDeviceCodeStatus(action.hint, "Copy code manually")
					return
				}
				c.setDeviceCodeStatus(action.hint, "Code copied to clipboard")
			}
			if c.post != nil {
				c.post(apply)
				return
			}
			apply()
		})
	} else {
		c.setDeviceCodeStatus(action.hint, "Browser open requested")
	}
	if !action.openBrowserOnConfirm {
		return
	}
	target, ok := coding.WebURL(action.verificationURI)
	if !ok {
		return
	}
	openBrowser(target)
}

func (c *LoginDialogComponent) setDeviceCodeStatus(hint *tui.TruncatedText, message string) {
	if hint == nil || c.isAborted() || !c.focused || !slices.Contains(c.contentContainer.Children, tui.Component(hint)) {
		return
	}
	hint.Text = ActiveTheme().Fg("dim", message)
	c.requestRender()
}

// ShowManualInput shows the manual code/URL entry prompt.
func (c *LoginDialogComponent) ShowManualInput(prompt string) <-chan LoginInputResult {
	results := make(chan LoginInputResult, 1)
	c.runOnUI(func() {
		theme := ActiveTheme()
		c.clearDeviceCodeAction()
		c.input.SetValue("")
		c.contentContainer.AddChild(tui.NewSpacer(1))
		c.contentContainer.AddChild(tui.NewText(theme.Fg("dim", prompt), 1, 0, nil))
		c.contentContainer.AddChild(c.input)
		c.contentContainer.AddChild(tui.NewText("("+KeyHint("tui.select.cancel", "to cancel")+")", 1, 0, nil))
		c.requestRender()
		c.pending = results
	})
	return results
}

// ShowPrompt shows a prompt and waits for input (content is appended, not
// cleared, so the authorization URL stays visible).
func (c *LoginDialogComponent) ShowPrompt(message string, placeholder string) <-chan LoginInputResult {
	results := make(chan LoginInputResult, 1)
	c.runOnUI(func() {
		theme := ActiveTheme()
		c.clearDeviceCodeAction()
		c.contentContainer.AddChild(tui.NewSpacer(1))
		c.contentContainer.AddChild(tui.NewText(theme.Fg("text", message), 1, 0, nil))
		if placeholder != "" {
			c.contentContainer.AddChild(tui.NewText(theme.Fg("dim", "e.g., "+placeholder), 1, 0, nil))
		}
		c.contentContainer.AddChild(c.input)
		c.contentContainer.AddChild(tui.NewText(
			"("+KeyHint("tui.select.cancel", "to cancel,")+" "+KeyHint("tui.select.confirm", "to submit")+")", 1, 0, nil))
		c.input.SetValue("")
		c.requestRender()
		c.pending = results
	})
	return results
}

// ShowSelect shows the prompt's options as a list and returns the chosen
// option's id (upstream's ui.select step: the Bedrock auth-method and profile
// prompts go through this), or an error when the login is cancelled.
func (c *LoginDialogComponent) ShowSelect(message string, options []ai.AuthSelectOption) <-chan LoginInputResult {
	items := make([]tui.SelectItem, 0, len(options))
	for _, option := range options {
		items = append(items, tui.SelectItem{
			Value: option.ID, Label: option.Label, Description: option.Description,
		})
	}
	visible := max(min(len(items), loginSelectVisibleRows), 1)
	results := make(chan LoginInputResult, 1)
	c.runOnUI(func() {
		theme := ActiveTheme()
		c.clearDeviceCodeAction()
		c.contentContainer.AddChild(tui.NewSpacer(1))
		c.contentContainer.AddChild(tui.NewText(theme.Fg("text", message), 1, 0, nil))

		list := tui.NewSelectList(items, visible, GetSelectListTheme(), loginSelectLayout)
		list.OnSelect = func(item tui.SelectItem) {
			c.selectList = nil
			select {
			case results <- LoginInputResult{Value: item.Value}:
			default:
			}
		}
		c.selectList = list
		c.contentContainer.AddChild(list)
		c.contentContainer.AddChild(tui.NewText(
			"("+KeyHint("tui.select.cancel", "to cancel,")+" "+KeyHint("tui.select.confirm", "to select")+")", 1, 0, nil))
		c.requestRender()
	})
	return results
}

// loginSelectLayout bounds the option column so a long description cannot push
// the labels off screen.
var loginSelectLayout = tui.SelectListLayoutOptions{
	MinPrimaryColumnWidth: 20,
	HasMin:                true,
	MaxPrimaryColumnWidth: 48,
	HasMax:                true,
}

// loginSelectVisibleRows is how many options the login list shows at once.
const loginSelectVisibleRows = 8

// ShowDetails replaces the content with informational lines.
func (c *LoginDialogComponent) ShowDetails(lines []string) {
	// Upstream clears the device-code action with the panel it belonged to, so
	// Enter cannot fire it once the details replaced the content.
	c.runOnUI(func() {
		c.clearDeviceCodeAction()
		c.authUrl = nil
		c.contentContainer.Clear()
		c.contentContainer.AddChild(tui.NewSpacer(1))
		for _, line := range lines {
			c.contentContainer.AddChild(tui.NewText(line, 1, 0, nil))
		}
		c.requestRender()
	})
}

// ShowInfo appends provider information and links.
func (c *LoginDialogComponent) ShowInfo(message string, links []ai.AuthInfoLink, showCloseHint bool) {
	c.runOnUI(func() {
		theme := ActiveTheme()
		c.contentContainer.AddChild(tui.NewSpacer(1))
		c.contentContainer.AddChild(tui.NewText(theme.Fg("text", tui.SanitizeUntrustedText(message)), 1, 0, nil))
		for _, link := range links {
			displayURL := coding.DisplayURL(link.URL)
			text := displayURL
			if link.Label != "" {
				text = tui.SanitizeUntrustedText(link.Label) + ": " + displayURL
			}
			c.contentContainer.AddChild(tui.NewText(theme.Fg("accent", webLink(text, link.URL)), 1, 0, nil))
		}
		if showCloseHint {
			c.contentContainer.AddChild(tui.NewSpacer(1))
			c.contentContainer.AddChild(tui.NewText("("+KeyHint("tui.select.cancel", "to close")+")", 1, 0, nil))
		}
		c.requestRender()
	})
}

// ShowWaiting appends a waiting message.
func (c *LoginDialogComponent) ShowWaiting(message string) {
	c.runOnUI(func() {
		theme := ActiveTheme()
		c.contentContainer.AddChild(tui.NewSpacer(1))
		c.contentContainer.AddChild(tui.NewText(theme.Fg("dim", message), 1, 0, nil))
		c.contentContainer.AddChild(tui.NewText("("+KeyHint("tui.select.cancel", "to cancel")+")", 1, 0, nil))
		c.requestRender()
	})
}

// ShowProgress appends a progress message.
func (c *LoginDialogComponent) ShowProgress(message string) {
	c.runOnUI(func() {
		c.contentContainer.AddChild(tui.NewText(ActiveTheme().Fg("dim", message), 1, 0, nil))
		c.requestRender()
	})
}

// HandleInput processes input.
func (c *LoginDialogComponent) HandleInput(data string) {
	kb := tui.GetKeybindings()
	if kb.Matches(data, "tui.select.cancel") {
		c.cancel()
		return
	}
	if c.selectList != nil {
		c.selectList.HandleInput(data)
		c.requestRender()
		return
	}
	if c.authUrl != nil && kb.Matches(data, "app.message.copy") {
		c.authUrl.Copy()
		return
	}
	if c.deviceCode != nil && c.pending == nil && c.focused && !c.isAborted() && kb.Matches(data, "tui.select.confirm") {
		action := c.deviceCode
		// Consume once so a repeated Enter cannot launch multiple browsers or
		// clipboard writes.
		c.deviceCode = nil
		c.activateDeviceCode(action)
		c.requestRender()
		return
	}
	c.input.HandleInput(data)
}

// Complete reports the login outcome.
func (c *LoginDialogComponent) Complete(success bool, message string) {
	if c.onComplete != nil {
		c.onComplete(success, message)
	}
}

// SetFocused implements Focusable.
func (c *LoginDialogComponent) SetFocused(focused bool) {
	c.focused = focused
	c.input.SetFocused(focused)
}

// IsFocused implements Focusable.
func (c *LoginDialogComponent) IsFocused() bool { return c.focused }

func (c *LoginDialogComponent) requestRender() {
	if c.host != nil {
		c.host.RequestRender(false)
	}
}

// ContentLines renders the content container (test helper).
func (c *LoginDialogComponent) ContentLines(width int) []string {
	return c.contentContainer.Render(width)
}

var (
	_ tui.Component = (*LoginDialogComponent)(nil)
	_ tui.Focusable = (*LoginDialogComponent)(nil)
)
