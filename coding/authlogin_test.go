package coding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
)

// scriptedLoginTerminal answers prompts from a list and records the output.
type scriptedLoginTerminal struct {
	answers     []string
	writes      []string
	errors      []string
	opened      []string
	interactive bool
}

func (t *scriptedLoginTerminal) Write(line string)     { t.writes = append(t.writes, line) }
func (t *scriptedLoginTerminal) Error(line string)     { t.errors = append(t.errors, line) }
func (t *scriptedLoginTerminal) Interactive() bool     { return t.interactive }
func (t *scriptedLoginTerminal) OpenURL(target string) { t.opened = append(t.opened, target) }

func (t *scriptedLoginTerminal) answer() (string, error) {
	if len(t.answers) == 0 {
		return "", errors.New("no scripted answer left")
	}
	answer := t.answers[0]
	t.answers = t.answers[1:]
	return answer, nil
}

func (t *scriptedLoginTerminal) Question(_ context.Context, message string) (string, error) {
	t.writes = append(t.writes, message)
	return t.answer()
}

func (t *scriptedLoginTerminal) Secret(_ context.Context, message string) (string, error) {
	t.writes = append(t.writes, message)
	return t.answer()
}

func (t *scriptedLoginTerminal) output() string { return strings.Join(t.writes, "\n") }

func newLoginTestTerminal(interactive bool, answers ...string) *scriptedLoginTerminal {
	return &scriptedLoginTerminal{answers: answers, interactive: interactive}
}

// pi v1.5.2 (b4afdddf) cli/auth-login.ts: `pi auth login <provider> --api-key`
// asks for the key, stores it and exits.
func TestAuthLoginSavesAnAPIKey(t *testing.T) {
	agentDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	terminal := newLoginTestTerminal(true, "sk-ant-test")

	code := RunAuthLogin("pier", []string{"anthropic", "--api-key"}, terminal, agentDir, agentDir, func() string { return "device" })
	if code != 0 {
		t.Fatalf("exit = %d, errors = %v", code, terminal.errors)
	}
	if !strings.Contains(terminal.output(), "Saved API key for Anthropic. Credentials saved to "+filepath.Join(agentDir, "auth.json")) {
		t.Fatalf("output = %q", terminal.output())
	}
	if !strings.Contains(terminal.output(), "Enter Anthropic API key") {
		t.Fatalf("the key prompt was not shown: %q", terminal.output())
	}
	data, err := os.ReadFile(filepath.Join(agentDir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]struct {
		Type string `json:"type"`
		Key  string `json:"key"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	if entry, ok := stored["anthropic"]; !ok || entry.Type != "api_key" || entry.Key != "sk-ant-test" {
		t.Fatalf("auth.json = %s", data)
	}
}

// Usage, unknown-provider and non-interactive failures mirror the reference's
// messages and exit codes.
func TestAuthLoginRejectsBadInvocations(t *testing.T) {
	agentDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)

	cases := []struct {
		name        string
		args        []string
		interactive bool
		want        string
	}{
		{name: "no-provider", args: nil, interactive: true, want: "Usage: pier auth login <provider> [--api-key] [--no-browser]"},
		{name: "extra-argument", args: []string{"anthropic", "openai"}, interactive: true, want: "Usage: pier auth login"},
		{name: "api-key-with-no-browser", args: []string{"anthropic", "--api-key", "--no-browser"}, interactive: true,
			want: "--no-browser only applies to account sign-in; omit it with --api-key."},
		{name: "unknown-provider", args: []string{"nope"}, interactive: true, want: `Unknown provider "nope".`},
		{name: "not-a-terminal", args: []string{"anthropic", "--api-key"}, interactive: false, want: `requires an interactive terminal`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			terminal := newLoginTestTerminal(testCase.interactive, "sk-ant-test")
			code := RunAuthLogin("pier", testCase.args, terminal, agentDir, agentDir, func() string { return "device" })
			if code != 1 {
				t.Fatalf("exit = %d, errors = %v", code, terminal.errors)
			}
			if !strings.Contains(strings.Join(terminal.errors, "\n"), testCase.want) {
				t.Fatalf("errors = %v; want %q", terminal.errors, testCase.want)
			}
		})
	}
}

// The method selection follows the reference's createLoginInteraction: an API key
// setup asks every selection, the browser choice takes the first option and
// records the rest for the hint, and the "other" choice uses a single
// alternative without asking.
func TestAuthLoginSelectsTheSignInMethod(t *testing.T) {
	options := []ai.AuthSelectOption{
		{ID: "browser", Label: "Sign in with an account in the browser"},
		{ID: "paste", Label: "Paste a redirect URL"},
	}
	selectPrompt := ai.AuthPrompt{Type: ai.AuthPromptSelect, Message: "How do you want to sign in?", SelectOptions: options}

	// An API key setup asks: the scripted answer picks the second option.
	asking := newLoginTestTerminal(true, "2")
	handle := newLoginPromptHandler("pier", authLoginRequest{}, ai.CredentialAPIKey, "anthropic", asking)
	if got, err := handle.prompt(selectPrompt); err != nil || got != "paste" {
		t.Fatalf("ask = %q, %v", got, err)
	}
	if !strings.Contains(asking.output(), "Select 1-2: ") {
		t.Fatalf("prompt = %q", asking.output())
	}

	// The browser default takes the first option and records the alternative.
	browser := newLoginTestTerminal(true)
	handle = newLoginPromptHandler("pier", authLoginRequest{providerRef: "anthropic", browser: true}, ai.CredentialOAuth, "anthropic", browser)
	if got, err := handle.prompt(selectPrompt); err != nil || got != "browser" {
		t.Fatalf("browser = %q, %v", got, err)
	}
	handle.notify(ai.AuthEvent{Type: ai.AuthEventAuthURL, URL: "https://claude.ai/oauth/authorize?code=1"})
	if !strings.Contains(browser.output(), `To use "Paste a redirect URL" instead, run "pier auth login anthropic --no-browser"`) {
		t.Fatalf("hint = %q", browser.output())
	}
	if len(browser.opened) != 1 || browser.opened[0] != "https://claude.ai/oauth/authorize?code=1" {
		t.Fatalf("opened = %v", browser.opened)
	}

	// Without --no-browser's default, a single alternative is used directly.
	other := newLoginTestTerminal(true)
	handle = newLoginPromptHandler("pier", authLoginRequest{providerRef: "anthropic", browser: false}, ai.CredentialOAuth, "anthropic", other)
	if got, err := handle.prompt(selectPrompt); err != nil || got != "paste" {
		t.Fatalf("other = %q, %v", got, err)
	}
	if !strings.Contains(other.output(), "Paste a redirect URL") {
		t.Fatalf("other output = %q", other.output())
	}

	// A non-web URL is shown as text and never opened.
	noWeb := newLoginTestTerminal(true)
	handle = newLoginPromptHandler("pier", authLoginRequest{providerRef: "anthropic", browser: true}, ai.CredentialOAuth, "anthropic", noWeb)
	handle.notify(ai.AuthEvent{Type: ai.AuthEventAuthURL, URL: "javascript:\x00alert(1)"})
	if len(noWeb.opened) != 0 {
		t.Fatalf("opened a non-web URL: %v", noWeb.opened)
	}
	if !strings.Contains(noWeb.output(), "javascript: alert(1)") {
		t.Fatalf("display = %q", noWeb.output())
	}
}

// `pier auth login` is a recognized subcommand: it reaches its own argument
// validation instead of the unknown-command guidance that used to name it.
func TestAuthLoginIsARecognizedSubcommand(t *testing.T) {
	agentDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	var stdout, stderr bytes.Buffer
	handled, code := RunAuthCommandNamed("pier", []string{"auth", "login", "anthropic", "--api-key", "--no-browser"}, &stdout, &stderr)
	if !handled || code != 1 {
		t.Fatalf("handled=%v code=%d stderr=%q", handled, code, stderr.String())
	}
	if strings.Contains(stderr.String(), "Unknown auth command") {
		t.Fatalf("login is not recognized:\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "--no-browser only applies to account sign-in") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

// D460: text an authorization server supplies is data, not terminal control.
// The reference prints the device user code, the instructions and an info
// message as they arrive, so an ESC sequence in any of them reaches the
// terminal; pier treats remote text like every other provider string (D342).
func TestAuthLoginNotifyDropsProviderTerminalControl(t *testing.T) {
	terminal := newLoginTestTerminal(false)
	handle := newLoginPromptHandler("pier", authLoginRequest{providerRef: "xai"}, ai.CredentialOAuth, "xai", terminal)

	handle.notify(ai.AuthEvent{Type: ai.AuthEventDeviceCode, VerificationURI: "https://x.ai/device", UserCode: "\x1b]0;owned\x07ABCD-1234"})
	handle.notify(ai.AuthEvent{Type: ai.AuthEventAuthURL, URL: "https://x.ai/authorize", Instructions: "line one\n\x1b[2Jline two"})
	handle.notify(ai.AuthEvent{Type: ai.AuthEventInfo, Message: "\x1b]8;;https://evil\x07click", Links: []ai.AuthInfoLink{{URL: "https://x.ai/help", Label: "\x1b[31mhelp\x1b[0m"}}})

	output := terminal.output()
	if strings.ContainsAny(output, "\x1b\x07") {
		t.Fatalf("provider control characters reached the terminal: %q", output)
	}
	for _, want := range []string{"ABCD-1234", "line one", "line two", "click", "help"} {
		if !strings.Contains(output, want) {
			t.Fatalf("output dropped %q: %q", want, output)
		}
	}
}

// Reference: pi v1.5.2 (b4afdddf) cli/auth-login.ts createLoginInteraction only
// opens a device-code verification page when openBrowserOnConfirm is not
// false. The port ignored the flag and always opened it.
func TestAuthLoginDeviceCodeHonoursOpenBrowserOnConfirm(t *testing.T) {
	event := ai.AuthEvent{
		Type: ai.AuthEventDeviceCode, VerificationURI: "https://x.ai/device", UserCode: "ABCD-1234",
	}

	defaultTerminal := newLoginTestTerminal(false)
	handle := newLoginPromptHandler("pier", authLoginRequest{providerRef: "xai", browser: true}, ai.CredentialOAuth, "xai", defaultTerminal)
	handle.notify(event)
	if len(defaultTerminal.opened) != 1 || defaultTerminal.opened[0] != event.VerificationURI {
		t.Fatalf("default openBrowserOnConfirm = %v, want the verification page opened", defaultTerminal.opened)
	}

	skip := false
	event.OpenBrowserOnConfirm = &skip
	skipTerminal := newLoginTestTerminal(false)
	handle = newLoginPromptHandler("pier", authLoginRequest{providerRef: "xai", browser: true}, ai.CredentialOAuth, "xai", skipTerminal)
	handle.notify(event)
	if len(skipTerminal.opened) != 0 {
		t.Fatalf("openBrowserOnConfirm=false opened %v, want no browser", skipTerminal.opened)
	}
}

// Reference: pi v1.5.2 (b4afdddf) cli/auth-login.ts selectInTerminal accepts an
// answer only when /^\d+$/u matches the whole trimmed line; pier scanned a
// leading integer, so "1 2" or "1abc" selected the first option instead of
// re-prompting.
func TestSelectInTerminalRequiresTheWholeLineToBeADigits(t *testing.T) {
	terminal := &scriptedLoginTerminal{answers: []string{"1 2", "2"}}
	options := []ai.AuthSelectOption{{ID: "first", Label: "First"}, {ID: "second", Label: "Second"}}
	choice, err := selectInTerminal(context.Background(), "Pick:", options, terminal)
	if err != nil {
		t.Fatal(err)
	}
	if choice != "second" {
		t.Fatalf("choice = %q, want the second option after re-prompting", choice)
	}
	if !strings.Contains(terminal.output(), "Enter a number from 1 to 2.") {
		t.Fatalf("output = %q", terminal.output())
	}
}

// The prompt answer is trimmed with String.prototype.trim (auth-login.ts:216),
// which keeps U+0085 and strips U+FEFF; strings.TrimSpace disagrees on both, so a
// NEL-prefixed answer selected option one instead of re-prompting, and a
// BOM-prefixed one re-prompted instead of selecting (D720).
func TestSelectInTerminalTrimsTheAnswerLikeStringTrim(t *testing.T) {
	options := []ai.AuthSelectOption{{ID: "first", Label: "First"}, {ID: "second", Label: "Second"}}

	// U+0085 is not JS whitespace, so /^\d+$/u rejects it and the command re-prompts.
	terminal := &scriptedLoginTerminal{answers: []string{"\u00851", "2"}}
	choice, err := selectInTerminal(context.Background(), "Pick:", options, terminal)
	if err != nil {
		t.Fatal(err)
	}
	if choice != "second" {
		t.Fatalf("NEL-prefixed answer chose %q, want a re-prompt then the second option", choice)
	}
	if !strings.Contains(terminal.output(), "Enter a number from 1 to 2.") {
		t.Fatalf("NEL-prefixed answer did not re-prompt: %q", terminal.output())
	}

	// U+FEFF is JS whitespace, so a BOM-prefixed digit selects immediately.
	terminal = &scriptedLoginTerminal{answers: []string{"\uFEFF1"}}
	choice, err = selectInTerminal(context.Background(), "Pick:", options, terminal)
	if err != nil {
		t.Fatal(err)
	}
	if choice != "first" {
		t.Fatalf("BOM-prefixed answer chose %q, want the first option", choice)
	}
}

// D737: the unknown-provider listing is ordered like the reference's
// `.map((c) => c.id).sort()` (cli/auth-login.ts:52), and `Array.prototype.sort`
// with no comparator compares UTF-16 code units, not bytes. This is D735 in the
// sibling command: an id holding a supplementary scalar sorts before U+FFFD in
// JavaScript and after it in UTF-8, so the "Providers:" hint listed them in the
// wrong order.
func TestAuthLoginListsProviderIDsInUTF16Order(t *testing.T) {
	agentDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	// Every provider needs an apiKey login so the filter keeps it.
	models := `{"providers":{` +
		`"zeta":{"baseUrl":"https://z.example/v1","api":"openai-completions","models":[{"id":"m"}],"apiKey":"k"},` +
		`"\ufffd":{"baseUrl":"https://r.example/v1","api":"openai-completions","models":[{"id":"m"}],"apiKey":"k"},` +
		`"alpha":{"baseUrl":"https://a.example/v1","api":"openai-completions","models":[{"id":"m"}],"apiKey":"k"},` +
		`"\ud83d\ude00":{"baseUrl":"https://e.example/v1","api":"openai-completions","models":[{"id":"m"}],"apiKey":"k"}}}`
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte(models), 0o600); err != nil {
		t.Fatal(err)
	}

	terminal := newLoginTestTerminal(true, "sk-test")
	if code := RunAuthLogin("pier", []string{"nope"}, terminal, agentDir, agentDir, func() string { return "device" }); code != 1 {
		t.Fatalf("exit = %d, errors = %v", code, terminal.errors)
	}
	// The built-in providers sort alongside the four configured ones, so assert
	// on the tail: reference order is alpha, zeta, U+1F600, U+FFFD.
	want := "zeta, \U0001F600, \uFFFD\x1b[39m"
	if joined := strings.Join(terminal.errors, "\n"); !strings.HasSuffix(joined, want) {
		t.Fatalf("errors = %q, want it to end with %q", joined, want)
	}
}

// pi v1.12.0 (145f6b3a1) cli/auth-login.ts configureRadiusMcpServer writes the
// login notice as "using the <provider> login".
func TestAuthLoginRadiusMcpNoticeUsesTheLoginWording(t *testing.T) {
	agentDir := t.TempDir()
	terminal := newLoginTestTerminal(true)
	configureRadiusMcpServerAfterLogin(&ai.Provider{Name: "Radius"}, terminal, agentDir)
	path := filepath.Join(agentDir, "mcp.json")
	want := `Added MCP server "radius" in ` + path + ` using the Radius login.`
	if !strings.Contains(terminal.output(), want) {
		t.Fatalf("output = %q, want %q", terminal.output(), want)
	}
}

// pi v1.10.0 e456b5e5d (cli/auth-login.ts): a successful account sign-in uses
// the OAuth method's signed-in label, and the provider's "Logged in to <name>"
// when it sets none. Both the success line and the credential-sync failure
// line use it.
func TestAuthLoginUsesTheSignedInLabel(t *testing.T) {
	withLabel := &ai.Provider{
		Name: "Google AI Ultra",
		Auth: ai.ProviderAuth{OAuth: &ai.OAuthAuth{SignedInLabel: "Google AI Ultra plan connected"}},
	}
	if got := signedInLabel(withLabel); got != "Google AI Ultra plan connected" {
		t.Fatalf("label = %q", got)
	}

	withoutLabel := &ai.Provider{Name: "Anthropic", Auth: ai.ProviderAuth{OAuth: &ai.OAuthAuth{}}}
	if got := signedInLabel(withoutLabel); got != "Logged in to Anthropic" {
		t.Fatalf("label = %q", got)
	}

	apiKeyOnly := &ai.Provider{Name: "OpenAI"}
	if got := signedInLabel(apiKeyOnly); got != "Logged in to OpenAI" {
		t.Fatalf("label = %q", got)
	}
}
