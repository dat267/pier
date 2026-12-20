package interactive

import (
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// M37: assistant text, thinking, and provider error text are model/provider
// output, i.e. untrusted. A screen-clear or cursor-movement sequence from them
// must never reach the terminal, while the renderer's own styling still does.
const (
	unsafeClearScreen = "\x1b[2J"
	unsafeCursorHome  = "\x1b[H"
	unsafeClipboard   = "\x1b]52;c;c2VjcmV0\x07"
)

func TestAssistantTextCannotEmitTerminalControls(t *testing.T) {
	newRendererTestTheme(t)
	message := &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "test", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "hello" + unsafeClearScreen + "world" + unsafeCursorHome + unsafeClipboard}},
	}
	component := NewAssistantMessageComponent(message, false, nil, "", 0, nil)
	rendered := strings.Join(component.Render(80), "\n")
	for _, sequence := range []string{unsafeClearScreen, unsafeCursorHome, unsafeClipboard} {
		if strings.Contains(rendered, sequence) {
			t.Fatalf("untrusted control %q reached output: %q", sequence, rendered)
		}
	}
	if text := coding.StripAnsi(rendered); !strings.Contains(text, "helloworld") {
		t.Fatalf("assistant text lost: %q", text)
	}
}

func TestAssistantThinkingCannotEmitTerminalControls(t *testing.T) {
	newRendererTestTheme(t)
	message := &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "test", Model: "m",
		Content: ai.ContentList{
			ai.ThinkingContent{Thinking: "hmm" + unsafeClearScreen + "more"},
			ai.TextContent{Text: "answer"},
		},
	}
	component := NewAssistantMessageComponent(message, false, nil, "", 0, nil)
	rendered := strings.Join(component.Render(80), "\n")
	if strings.Contains(rendered, unsafeClearScreen) {
		t.Fatalf("thinking control reached output: %q", rendered)
	}
	if text := coding.StripAnsi(rendered); !strings.Contains(text, "hm") || !strings.Contains(text, "more") {
		t.Fatalf("thinking text lost: %q", text)
	}
}

func TestAssistantErrorMessageCannotEmitTerminalControls(t *testing.T) {
	newRendererTestTheme(t)
	errorMessage := "provider said" + unsafeClearScreen + "no"
	message := &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "test", Model: "m",
		StopReason: ai.StopError, ErrorMessage: &errorMessage,
	}
	component := NewAssistantMessageComponent(message, false, nil, "", 0, nil)
	rendered := strings.Join(component.Render(80), "\n")
	if strings.Contains(rendered, unsafeClearScreen) {
		t.Fatalf("error control reached output: %q", rendered)
	}
	if text := coding.StripAnsi(rendered); !strings.Contains(text, "provider saidno") {
		t.Fatalf("error text lost: %q", text)
	}
}

func TestChatErrorCannotEmitTerminalControls(t *testing.T) {
	newRendererTestTheme(t)
	chat := &tui.Container{}
	wiring := &RunWiring{Chat: chat, Display: &DisplayOptions{}}
	wiring.ShowChatError("failed" + unsafeClearScreen + "hard")
	rendered := strings.Join(chat.Render(80), "\n")
	if strings.Contains(rendered, unsafeClearScreen) {
		t.Fatalf("chat error control reached output: %q", rendered)
	}
	if text := coding.StripAnsi(rendered); !strings.Contains(text, "failedhard") {
		t.Fatalf("chat error text lost: %q", text)
	}
}

func TestStatusCannotEmitTerminalControls(t *testing.T) {
	newRendererTestTheme(t)
	renderer := NewTranscriptRenderer(&tui.Container{}, nil, nil, nil, nil)
	renderer.ShowStatus("working" + unsafeClearScreen + "now")
	rendered := strings.Join(renderer.Chat.Render(80), "\n")
	if strings.Contains(rendered, unsafeClearScreen) {
		t.Fatalf("status control reached output: %q", rendered)
	}
	if text := coding.StripAnsi(rendered); !strings.Contains(text, "workingnow") {
		t.Fatalf("status text lost: %q", text)
	}
}

// D342: the /session panel prints the stored session name, session file path
// and session id. They come from the session file or the user's path, so they
// must not reach the terminal raw even though upstream interpolates them.
func TestSessionInfoPanelCannotEmitTerminalControls(t *testing.T) {
	wiring, session, _ := newCommandTestWiring(t)
	wiring.SessionInfo.AppendSessionInfo("bad" + unsafeClearScreen + "name")
	session.stats.SessionFile = "/tmp/file" + unsafeCursorHome + ".jsonl"
	session.stats.SessionID = "id" + unsafeClipboard
	wiring.HandleSessionCommand(1000)
	rendered := strings.Join(wiring.Chat.Render(120), "\n")
	for _, sequence := range []string{unsafeClearScreen, unsafeCursorHome, unsafeClipboard} {
		if strings.Contains(rendered, sequence) {
			t.Fatalf("untrusted control %q reached output: %q", sequence, rendered)
		}
	}
	text := coding.StripAnsi(rendered)
	for _, expected := range []string{"badname", "/tmp/file.jsonl", "id"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("sanitized session panel lost %q: %q", expected, text)
		}
	}
}

// D342: the /tasks selector prints a tool name and output path that can come
// from an MCP server or user path, so it strips terminal controls.
func TestTasksSelectorCannotEmitTerminalControls(t *testing.T) {
	wiring, session, _ := newCommandTestWiring(t)
	now := time.Unix(1000, 0)
	session.backgroundCalls = []coding.BackgroundCall{{
		Handle: "bg-" + unsafeCursorHome, ToolCallID: "c1", ToolName: "tool" + unsafeClearScreen,
		OutputPath: "/tmp/" + unsafeClipboard + ".log", StartedAt: now,
	}}
	wiring.HandleTasksCommand(now)
	selector, ok := wiring.Slot.ActiveSelectorComponent().(*BackgroundTasksSelectorComponent)
	if !ok {
		t.Fatalf("active selector = %T", wiring.Slot.ActiveSelectorComponent())
	}
	rendered := strings.Join(selector.Render(120), "\n")
	for _, sequence := range []string{unsafeClearScreen, unsafeCursorHome, unsafeClipboard} {
		if strings.Contains(rendered, sequence) {
			t.Fatalf("untrusted control %q reached output: %q", sequence, rendered)
		}
	}
	text := coding.StripAnsi(rendered)
	for _, expected := range []string{"bg-", "tool", "/tmp/.log"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("sanitized tasks selector lost %q: %q", expected, text)
		}
	}
}

// D342: the session selector header prints status messages such as loader and
// delete errors, which can include a session path. They must not carry terminal
// control sequences even though upstream renders the message raw.
func TestSessionSelectorStatusCannotEmitTerminalControls(t *testing.T) {
	newRendererTestTheme(t)
	header := NewSessionSelectorHeader(SessionScopeCurrent, SortThreaded, NameFilterAll, nil)
	header.SetStatusMessage(&sessionStatusMessage{
		Type:    "error",
		Message: "Failed to load sessions: /tmp/bad" + unsafeClearScreen + "file" + unsafeClipboard,
	}, 0)
	rendered := strings.Join(header.Render(120), "\n")
	for _, sequence := range []string{unsafeClearScreen, unsafeClipboard} {
		if strings.Contains(rendered, sequence) {
			t.Fatalf("untrusted control %q reached header output: %q", sequence, rendered)
		}
	}
	if text := coding.StripAnsi(rendered); !strings.Contains(text, "Failed to load sessions: /tmp/badfile") {
		t.Fatalf("sanitized status lost text: %q", text)
	}
}

// D342: a skill block is parsed from line 1 of a user message, which can come
// from a session file, so its name and content are untrusted data like any
// other stored message text. The port rendered both verbatim (upstream does
// the same), so a crafted block could clear the screen or set the clipboard.
func TestSkillInvocationCannotEmitTerminalControls(t *testing.T) {
	newRendererTestTheme(t)
	component := NewSkillInvocationMessageComponent(
		"debug"+unsafeClearScreen+"skill",
		"step"+unsafeClipboard+"end",
		nil,
	)
	collapsed := strings.Join(component.Render(80), "\n")
	for _, sequence := range []string{unsafeClearScreen, unsafeClipboard} {
		if strings.Contains(collapsed, sequence) {
			t.Fatalf("collapsed skill control %q reached output: %q", sequence, collapsed)
		}
	}
	if text := coding.StripAnsi(collapsed); !strings.Contains(text, "debugskill") {
		t.Fatalf("collapsed skill name lost: %q", text)
	}
	component.SetExpanded(true)
	expanded := strings.Join(component.Render(80), "\n")
	for _, sequence := range []string{unsafeClearScreen, unsafeClipboard} {
		if strings.Contains(expanded, sequence) {
			t.Fatalf("expanded skill control %q reached output: %q", sequence, expanded)
		}
	}
	if text := coding.StripAnsi(expanded); !strings.Contains(text, "debugskill") || !strings.Contains(text, "step") || !strings.Contains(text, "end") {
		t.Fatalf("expanded skill text lost: %q", text)
	}
}
