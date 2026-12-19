package interactive

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

func streamingAssistant(text string, stop ai.StopReason) *ai.AssistantMessage {
	return &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "test", Model: "m", StopReason: stop,
		Content: ai.ContentList{ai.TextContent{Text: text}},
	}
}

func markdownChildren(component *AssistantMessageComponent) []*tui.Markdown {
	var out []*tui.Markdown
	for _, child := range component.contentContainer.Children {
		if markdown, ok := child.(*tui.Markdown); ok {
			out = append(out, markdown)
		}
	}
	return out
}

// TestAssistantMessageReusesBlockComponents pins that an update mutates the
// existing block components; recreating them would drop the Markdown render
// cache that makes streaming cheap.
func TestAssistantMessageReusesBlockComponents(t *testing.T) {
	newRendererTestTheme(t)
	component := NewAssistantMessageComponent(streamingAssistant("first paragraph", ai.StopPending), false, nil, "", 0, nil)
	before := markdownChildren(component)
	if len(before) != 1 {
		t.Fatalf("markdown children = %d, want 1", len(before))
	}

	component.UpdateContent(streamingAssistant("first paragraph and more", ai.StopPending), true)
	after := markdownChildren(component)
	if len(after) != 1 {
		t.Fatalf("markdown children = %d, want 1", len(after))
	}
	if before[0] != after[0] {
		t.Fatal("the text block was rebuilt instead of reused")
	}
	if after[0].Text != "first paragraph and more" {
		t.Fatalf("reused markdown text = %q", after[0].Text)
	}
}

// TestAssistantMessageStreamingMatchesFreshBuild requires the incrementally
// updated component to render exactly like one built from scratch, over every
// prefix of a rich body.
func TestAssistantMessageStreamingMatchesFreshBuild(t *testing.T) {
	newRendererTestTheme(t)
	body := "# Heading\n\nIntro with **bold** and `code`.\n\n- one\n- two\n\n```go\nfunc f() int { return 1 }\n```\n\nA final paragraph that keeps growing."
	streaming := NewAssistantMessageComponent(nil, false, nil, "", 1, nil)
	for n := 1; n <= len(body); n++ {
		message := streamingAssistant(body[:n], ai.StopPending)
		streaming.UpdateContent(message, true)
		got := strings.Join(streaming.Render(60), "\n")

		fresh := NewAssistantMessageComponent(nil, false, nil, "", 1, nil)
		fresh.UpdateContent(message, true)
		want := strings.Join(fresh.Render(60), "\n")

		if got != want {
			t.Fatalf("prefix %d:\n got %q\nwant %q", n, got, want)
		}
	}
}

// TestAssistantMessageReuseReflectsOutputPad guards the mutable render inputs
// that a reused component must pick up again.
func TestAssistantMessageReuseReflectsOutputPad(t *testing.T) {
	newRendererTestTheme(t)
	component := NewAssistantMessageComponent(streamingAssistant("hello world", ai.StopStop), false, nil, "", 0, nil)
	component.SetOutputPad(3)
	lines := markdownChildren(component)[0].Render(40)
	found := false
	for _, line := range lines {
		if !strings.Contains(line, "hello world") {
			continue
		}
		found = true
		if !strings.HasPrefix(line, "   hello world") {
			t.Fatalf("padded line = %q, want three leading spaces", line)
		}
	}
	if !found {
		t.Fatalf("no content line in %q", lines)
	}
}

// TestAssistantMessageThinkingReuse covers the thinking run: hidden and
// visible variants stay correct across updates.
func TestAssistantMessageThinkingReuse(t *testing.T) {
	newRendererTestTheme(t)
	withThinking := func(thinking, text string) *ai.AssistantMessage {
		return &ai.AssistantMessage{
			API: ai.APIAnthropicMessages, Provider: "test", Model: "m", StopReason: ai.StopPending,
			Content: ai.ContentList{
				ai.ThinkingContent{Thinking: thinking},
				ai.TextContent{Text: text},
			},
		}
	}
	component := NewAssistantMessageComponent(withThinking("step one", "answer"), true, nil, "Thinking...", 0, nil)
	hidden := strings.Join(component.Render(60), "\n")
	if !strings.Contains(coding.StripAnsi(hidden), "Thinking...") {
		t.Fatalf("hidden thinking render = %q", hidden)
	}

	component.UpdateContent(withThinking("step one step two", "answer grows"), true)
	hidden = strings.Join(component.Render(60), "\n")
	if !strings.Contains(coding.StripAnsi(hidden), "Thinking...") {
		t.Fatalf("hidden thinking render after update = %q", hidden)
	}
	if !strings.Contains(coding.StripAnsi(hidden), "answer grows") {
		t.Fatalf("text after update = %q", hidden)
	}
}

// TestAssistantMessageUpdateReachesSkippingParent pins the chat's
// SkipUnchangedChildren contract for streaming: UpdateContent must bump the
// message revision, or the parent serves the previous frame's lines.
func TestAssistantMessageUpdateReachesSkippingParent(t *testing.T) {
	newRendererTestTheme(t)
	chat := &tui.Container{SkipUnchangedChildren: true}
	component := NewAssistantMessageComponent(streamingAssistant("first paragraph", ai.StopPending), false, nil, "", 0, nil)
	chat.AddChild(component)
	if rendered := strings.Join(chat.Render(80), "\n"); !strings.Contains(rendered, "first paragraph") {
		t.Fatalf("first render = %q", rendered)
	}
	component.UpdateContent(streamingAssistant("second paragraph", ai.StopPending), true)
	if rendered := strings.Join(chat.Render(80), "\n"); !strings.Contains(rendered, "second paragraph") {
		t.Fatalf("stale assistant lines after UpdateContent: %q", rendered)
	}
}

// TestUserMessageUpdateReachesSkippingParent is the same for the user message.
func TestUserMessageUpdateReachesSkippingParent(t *testing.T) {
	newRendererTestTheme(t)
	chat := &tui.Container{SkipUnchangedChildren: true}
	component := NewUserMessageComponent("first prompt", nil, 0, nil)
	chat.AddChild(component)
	if rendered := strings.Join(chat.Render(80), "\n"); !strings.Contains(rendered, "first prompt") {
		t.Fatalf("first render = %q", rendered)
	}
	component.SetText("second prompt")
	if rendered := strings.Join(chat.Render(80), "\n"); !strings.Contains(rendered, "second prompt") {
		t.Fatalf("stale user lines after SetText: %q", rendered)
	}
}

// TestAssistantMessageStopNotices covers the truncation/abort/error notices,
// keyed to upstream (assistant-message.ts:245-264): a `length` stop always
// notices, an `aborted` or `error` stop only without a tool call, and the
// default texts are used when the message carries none.
func TestAssistantMessageStopNotices(t *testing.T) {
	newRendererTestTheme(t)
	text := func(s string) *string { return &s }
	for _, testCase := range []struct {
		name     string
		message  *ai.AssistantMessage
		contains string
	}{
		{"length", streamingAssistant("hi", ai.StopLength), "Response was truncated before completion."},
		{"aborted default", streamingAssistant("hi", ai.StopAborted), "Operation aborted"},
		{"aborted request message", &ai.AssistantMessage{
			Content: ai.ContentList{ai.TextContent{Text: "hi"}}, StopReason: ai.StopAborted,
			ErrorMessage: text("Request was aborted"),
		}, "Operation aborted"},
		{"aborted custom", &ai.AssistantMessage{
			Content: ai.ContentList{ai.TextContent{Text: "hi"}}, StopReason: ai.StopAborted,
			ErrorMessage: text("connection reset"),
		}, "connection reset"},
		{"error default", streamingAssistant("hi", ai.StopError), "Error: Unknown error"},
		{"error custom", &ai.AssistantMessage{
			Content: ai.ContentList{ai.TextContent{Text: "hi"}}, StopReason: ai.StopError,
			ErrorMessage: text("bad key"),
		}, "Error: bad key"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			component := NewAssistantMessageComponent(testCase.message, false, nil, "", 0, nil)
			lines := strings.Join(component.Render(60), "\n")
			if !strings.Contains(lines, testCase.contains) {
				t.Fatalf("notice %q missing from %q", testCase.contains, lines)
			}
		})
	}

	// A tool call suppresses the aborted/error notice but not the length one.
	tool := func(reason ai.StopReason) *ai.AssistantMessage {
		return &ai.AssistantMessage{
			Content:    ai.ContentList{ai.ToolCall{ID: "1", Name: "bash", Arguments: json.RawMessage(`{}`)}},
			StopReason: reason,
		}
	}
	for _, reason := range []ai.StopReason{ai.StopAborted, ai.StopError} {
		component := NewAssistantMessageComponent(tool(reason), false, nil, "", 0, nil)
		if lines := strings.Join(component.Render(60), "\n"); strings.Contains(lines, "aborted") || strings.Contains(lines, "Error:") {
			t.Fatalf("%v with a tool call must not notice: %q", reason, lines)
		}
	}
	lengthWithTool := NewAssistantMessageComponent(tool(ai.StopLength), false, nil, "", 0, nil)
	if lines := strings.Join(lengthWithTool.Render(60), "\n"); !strings.Contains(lines, "truncated before completion") {
		t.Fatalf("a length stop must notice even with a tool call: %q", lines)
	}
}

// Reference: pi v1.10.0 23b38e60d modes/interactive/components/assistant-message.ts
// inspects content blocks by type; Go callers can pass *ai.TextContent,
// *ai.ThinkingContent and *ai.ToolCall.
func TestAssistantMessageRendersPointerContentBlocks(t *testing.T) {
	newRendererTestTheme(t)
	message := &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "test", Model: "m", StopReason: ai.StopStop,
		Content: ai.ContentList{
			&ai.ThinkingContent{Thinking: "pointer thought"},
			&ai.TextContent{Text: "pointer answer"},
		},
	}
	component := NewAssistantMessageComponent(message, false, nil, "", 0, nil)
	rendered := coding.StripAnsi(strings.Join(component.Render(80), "\n"))
	if !strings.Contains(rendered, "pointer thought") || !strings.Contains(rendered, "pointer answer") {
		t.Fatalf("pointer blocks render = %q", rendered)
	}
	withTool := &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "test", Model: "m", StopReason: ai.StopError,
		ErrorMessage: new("boom"),
		Content: ai.ContentList{
			&ai.ToolCall{ID: "c1", Name: "read", Arguments: json.RawMessage(`{}`)},
		},
	}
	if !assistantHasToolCalls(withTool) {
		t.Fatal("assistantHasToolCalls missed a pointer tool call")
	}
	rendered = coding.StripAnsi(strings.Join(NewAssistantMessageComponent(withTool, false, nil, "", 0, nil).Render(80), "\n"))
	if strings.Contains(rendered, "Error:") {
		t.Fatalf("pointer tool call message rendered the run end notice: %q", rendered)
	}
}
