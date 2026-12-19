package ai

import (
	"encoding/json"
	"testing"
)

// Request-construction tests keyed to upstream's buildParams behavior
// (api/anthropic-messages.ts). Each expectation cites the upstream source
// path it verifies.

func testAnthropicModel() *Model {
	return &Model{
		ID: "claude-opus-4-5", Name: "Claude Opus 4.5", API: APIAnthropicMessages, Provider: "anthropic",
		BaseURL: "https://api.anthropic.com", Reasoning: true, Input: []string{"text", "image"},
		Cost:          ModelCost{ModelCostRates: ModelCostRates{Input: 5, Output: 25, CacheRead: 0.5, CacheWrite: 6.25}},
		ContextWindow: 200000, MaxTokens: 64000,
		Compat: &ModelCompat{AnthropicMessages: &AnthropicMessagesCompat{SupportsStrictTools: new(true)}},
	}
}

func build(t *testing.T, model *Model, messages []Message, options *AnthropicOptions) *AnthropicMessageCreateParams {
	t.Helper()
	params, err := BuildAnthropicParams(model, NormalizeContext(Context{Messages: messages}), false, options)
	if err != nil {
		t.Fatal(err)
	}
	return params
}

// Go callers may hold content blocks as pointers while upstream switches on
// plain objects; the Anthropic converters must accept both forms.
func TestAnthropicConversionAcceptsPointerContentBlocks(t *testing.T) {
	t.Run("content blocks", func(t *testing.T) {
		valueOnlyText := StringOrBlocks{Blocks: ContentList{TextContent{Text: "hello"}, TextContent{Text: "world"}}}
		pointerOnlyText := StringOrBlocks{Blocks: ContentList{&TextContent{Text: "hello"}, &TextContent{Text: "world"}}}
		if got, want := string(ConvertAnthropicContentBlocks(pointerOnlyText)), string(ConvertAnthropicContentBlocks(valueOnlyText)); got != want {
			t.Fatalf("text-only pointer blocks = %s, want %s", got, want)
		}
		valueMixed := StringOrBlocks{Blocks: ContentList{
			TextContent{Text: "look"},
			ImageContent{MimeType: "image/png", Data: "AA=="},
		}}
		pointerMixed := StringOrBlocks{Blocks: ContentList{
			&TextContent{Text: "look"},
			&ImageContent{MimeType: "image/png", Data: "AA=="},
		}}
		if got, want := string(ConvertAnthropicContentBlocks(pointerMixed)), string(ConvertAnthropicContentBlocks(valueMixed)); got != want {
			t.Fatalf("mixed pointer blocks = %s, want %s", got, want)
		}
		valueImage := StringOrBlocks{Blocks: ContentList{ImageContent{MimeType: "image/png", Data: "AA=="}}}
		pointerImage := StringOrBlocks{Blocks: ContentList{&ImageContent{MimeType: "image/png", Data: "AA=="}}}
		if got, want := string(ConvertAnthropicContentBlocks(pointerImage)), string(ConvertAnthropicContentBlocks(valueImage)); got != want {
			t.Fatalf("image-only pointer blocks = %s, want %s", got, want)
		}
	})
	t.Run("messages", func(t *testing.T) {
		sig := "sig"
		build := func(pointer bool) []Message {
			userText := func(s string) UserContent {
				if pointer {
					return &TextContent{Text: s}
				}
				return TextContent{Text: s}
			}
			userImage := func() UserContent {
				if pointer {
					return &ImageContent{MimeType: "image/png", Data: "AA=="}
				}
				return ImageContent{MimeType: "image/png", Data: "AA=="}
			}
			text := func(s string) Content {
				if pointer {
					return &TextContent{Text: s}
				}
				return TextContent{Text: s}
			}
			thinking := func() Content {
				if pointer {
					return &ThinkingContent{Thinking: "plan", ThinkingSignature: &sig}
				}
				return ThinkingContent{Thinking: "plan", ThinkingSignature: &sig}
			}
			call := func() Content {
				if pointer {
					return &ToolCall{ID: "call_1", Name: "lookup", Arguments: json.RawMessage(`{"q":"x"}`)}
				}
				return ToolCall{ID: "call_1", Name: "lookup", Arguments: json.RawMessage(`{"q":"x"}`)}
			}
			return []Message{
				&UserMessage{Content: StringOrBlocks{Blocks: ContentList{userText("hi"), userImage()}}},
				&AssistantMessage{Content: ContentList{thinking(), text("answer"), call()}},
				&ToolResultMessage{ToolCallID: "call_1", ToolName: "lookup", Content: UserContentList{userText("found")}},
			}
		}
		convert := func(pointer bool) string {
			converted, err := ConvertAnthropicMessages(build(pointer), false, nil, false, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := MarshalJSON(converted.Messages)
			if err != nil {
				t.Fatal(err)
			}
			return string(encoded)
		}
		if got, want := convert(true), convert(false); got != want {
			t.Fatalf("pointer messages = %s\nwant value %s", got, want)
		}
	})
}

// pi v1.10.0 23b38e60d, api/anthropic-messages.ts:1674-1679: a replayed
// toolCall uses `input: block.arguments ?? {}`, so JSON null becomes an empty
// object rather than null.
func TestConvertAnthropicMessagesNullToolArgumentsBecomeObject(t *testing.T) {
	converted, err := ConvertAnthropicMessages([]Message{
		&AssistantMessage{Content: ContentList{
			ToolCall{ID: "t", Name: "tool", Arguments: json.RawMessage("null")},
		}},
	}, false, nil, false, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(converted.Messages) != 1 {
		t.Fatalf("messages = %+v", converted.Messages)
	}
	want := `[{"type":"tool_use","id":"t","name":"tool","input":{}}]`
	if got := string(converted.Messages[0].Content); got != want {
		t.Fatalf("content = %s, want %s", got, want)
	}
}

// pi v1.10.0 23b38e60d, api/anthropic-messages.ts:178-201: with an image
// present, convertContentBlocks keeps every block and serializes a text block
// with its text member even when the string is empty.
func TestAnthropicContentBlocksPreservesEmptyTextBesideImage(t *testing.T) {
	got := ConvertAnthropicContentBlocks(StringOrBlocks{Blocks: ContentList{
		TextContent{Text: ""},
		ImageContent{MimeType: "image/png", Data: "AA=="},
	}})
	want := `[{"type":"text","text":""},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}]`
	if string(got) != want {
		t.Fatalf("content = %s\nwant %s", got, want)
	}
}

func TestConvertAnthropicMessagesThinkingReplay(t *testing.T) {
	sig := "encrypted-signature"
	emptySig := ""
	messages := []Message{
		&AssistantMessage{
			Content: ContentList{
				ThinkingContent{Thinking: "deliberation", ThinkingSignature: &sig},
				ThinkingContent{Thinking: "unsigned thinking"},
				TextContent{Text: "answer"},
			},
			API: APIAnthropicMessages, Provider: "anthropic", Model: "claude-opus-4-5",
			StopReason: StopStop, Timestamp: 1,
		},
	}
	converted, err := ConvertAnthropicMessages(messages, false, nil, false, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var blocks []AnthropicContentBlock
	if err := json.Unmarshal(converted.Messages[0].Content, &blocks); err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 3 {
		t.Fatalf("blocks = %+v", blocks)
	}
	if blocks[0].Type != "thinking" || deref(blocks[0].Thinking) != "deliberation" || *blocks[0].Signature != sig {
		t.Fatalf("block 0 = %+v", blocks[0])
	}
	// Unsigned thinking converts to text for replay; the text block follows.
	if blocks[1].Type != "text" || blocks[1].Text != "unsigned thinking" {
		t.Fatalf("block 1 = %+v", blocks[1])
	}
	if blocks[2].Type != "text" || blocks[2].Text != "answer" {
		t.Fatalf("block 2 = %+v", blocks[2])
	}

	// allowEmptySignature preserves the block with an empty signature.
	converted, err = ConvertAnthropicMessages([]Message{
		&AssistantMessage{
			Content: ContentList{ThinkingContent{Thinking: "unsigned", ThinkingSignature: &emptySig}},
			API:     APIAnthropicMessages, Provider: "anthropic", Model: "m",
			StopReason: StopStop, Timestamp: 1,
		},
	}, false, nil, true, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var emptySigBlocks []AnthropicContentBlock
	if err := json.Unmarshal(converted.Messages[0].Content, &emptySigBlocks); err != nil {
		t.Fatal(err)
	}
	if len(emptySigBlocks) != 1 || emptySigBlocks[0].Type != "thinking" || emptySigBlocks[0].Signature == nil || *emptySigBlocks[0].Signature != "" {
		t.Fatalf("allowEmptySignature blocks = %+v", emptySigBlocks)
	}
}

func TestNormalizeAnthropicToolCallID(t *testing.T) {
	// Upstream anthropic-messages.ts uses a non-Unicode regex over UTF-16 code units.
	if got := NormalizeAnthropicToolCallID("id😀"); got != "id__" {
		t.Fatalf("astral id = %q; want id__", got)
	}
	// OpenAI Responses ids are 450+ chars with special characters.
	long := "resp|abc$def"
	for range 100 {
		long += "|xyz"
	}
	got := NormalizeAnthropicToolCallID(long)
	if len(got) > 64 {
		t.Fatalf("len = %d", len(got))
	}
	for _, c := range got {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			t.Fatalf("char %q in %q", c, got)
		}
	}
}

func TestMapAnthropicStopReason(t *testing.T) {
	cases := map[string]StopReason{
		"end_turn": StopStop, "max_tokens": StopLength, "tool_use": StopToolUse,
		"pause_turn": StopStop, "stop_sequence": StopStop,
	}
	for in, want := range cases {
		got, _, err := MapAnthropicStopReason(in, "")
		if err != nil || got != want {
			t.Fatalf("%s = %s, %v; want %s", in, got, err, want)
		}
	}
	got, msg, err := MapAnthropicStopReason("refusal", "cannot comply")
	if err != nil || got != StopError || msg != "cannot comply" {
		t.Fatalf("refusal = %s/%s/%v", got, msg, err)
	}
	_, msg, _ = MapAnthropicStopReason("refusal", "")
	if msg != "The model refused to complete the request" {
		t.Fatalf("default refusal message = %q", msg)
	}
	got, msg, _ = MapAnthropicStopReason("sensitive", "")
	if got != StopError || msg != "Provider stopped with: sensitive" {
		t.Fatalf("sensitive = %s/%s", got, msg)
	}
	if _, _, err := MapAnthropicStopReason("mystery", ""); err == nil {
		t.Fatal("unknown stop reason must error")
	}
}

func TestClaudeCodeToolNaming(t *testing.T) {
	// OAuth requests map names to CC canonical casing both ways.
	if got := toClaudeCodeName("read"); got != "Read" {
		t.Fatalf("toCC(read) = %q", got)
	}
	if got := fromClaudeCodeName("Read", []Tool{{Name: "read"}}); got != "read" {
		t.Fatalf("fromCC(Read) = %q", got)
	}
	if got := toClaudeCodeName("my_tool"); got != "my_tool" {
		t.Fatalf("unmatched = %q", got)
	}
}

// Upstream api/anthropic-messages.ts convertMessages (v1.5.0) always sets
// `thinking` on a signed thinking block and `data` on a redacted one, so an
// empty thought or an empty redacted payload still sends the key.
func TestConvertAnthropicMessagesKeepsEmptyThinkingAndData(t *testing.T) {
	sig, empty := "sigA", ""
	params := build(t, testAnthropicModel(), []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
		&AssistantMessage{
			API: APIAnthropicMessages, Provider: "anthropic", Model: "claude-opus-4-5", StopReason: StopStop,
			Content: ContentList{
				ThinkingContent{Thinking: "", ThinkingSignature: &sig},
				ThinkingContent{Thinking: "", ThinkingSignature: &empty, Redacted: true},
			},
		},
	}, nil)
	body, err := MarshalJSON(params.Messages[1])
	if err != nil {
		t.Fatal(err)
	}
	want := `{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"sigA"},{"type":"redacted_thinking","data":""}]}`
	if string(body) != want {
		t.Fatalf("assistant = %s\nwant %s", body, want)
	}
}

// A short id is returned unchanged: the 64-character cut is the only
// transformation, so an id below it must not be sliced (upstream
// anthropic-messages.ts normalizes ids without truncating short ones).
func TestNormalizeAnthropicToolCallIDKeepsShortIDs(t *testing.T) {
	for _, id := range []string{"abc", "call_1", "a-b_c"} {
		if got := NormalizeAnthropicToolCallID(id); got != id {
			t.Fatalf("NormalizeAnthropicToolCallID(%q) = %q, want it unchanged", id, got)
		}
	}
}

// D750: anthropic-messages.ts:138-146 folds tool names with JavaScript's
// `toLowerCase`, which maps U+0130 (LATIN CAPITAL I WITH DOT ABOVE) to "i" plus
// U+0307. Go's strings.ToLower folds it to a single "i", so "Wİdget" and
// "widget" compare equal here and not upstream. The resolved name becomes
// ToolCall.Name, which selects the tool, so a false match dispatches the model's
// call to the wrong tool.
func TestClaudeCodeToolNamesFoldLikeJavaScript(t *testing.T) {
	tools := []Tool{{Name: "W\u0130dget"}, {Name: "other"}}
	// A name that differs from the registered one by the U+0130 fold must NOT
	// match: JavaScript leaves it unchanged.
	if got := fromClaudeCodeName("widget", tools); got != "widget" {
		t.Fatalf("fromClaudeCodeName(%q) = %q, want it unchanged", "widget", got)
	}
	// An exact match still resolves, and ASCII case differences still fold.
	if got := fromClaudeCodeName("W\u0130dget", tools); got != "W\u0130dget" {
		t.Fatalf("an exact name did not resolve: %q", got)
	}
	if got := fromClaudeCodeName("OTHER", tools); got != "other" {
		t.Fatalf("ASCII case folding broke: %q", got)
	}
	// The fixed CC list is ASCII, so its lookup is unaffected either way.
	if got := toClaudeCodeName("read"); got != "Read" {
		t.Fatalf("toClaudeCodeName(read) = %q", got)
	}
	if got := toClaudeCodeName("READ"); got != "Read" {
		t.Fatalf("toClaudeCodeName(READ) = %q", got)
	}
}

// Reference: pi v1.10.0 (23b38e60d) api/anthropic-messages.ts convertMessages
// holds a later system message back and flushes it only in front of an
// assistant message that produces blocks: "Assistant messages that convert to
// no blocks are dropped, so holding past them keeps an update from landing
// before a user message (#11091)." Flushing before the block check put the
// update ahead of the user message that follows the dropped assistant turn.
func TestConvertAnthropicMessagesHoldsAnUpdatePastADroppedAssistant(t *testing.T) {
	messages := []Message{
		&UserMessage{Content: StringOrBlocks{Text: "first"}, Timestamp: 1},
		&SystemMessage{Content: StringOrBlocks{Text: "tools changed"}, Timestamp: 2},
		&AssistantMessage{
			// Only empty text: the message converts to no blocks and is dropped.
			Content:    ContentList{TextContent{Text: "  "}},
			API:        APIAnthropicMessages,
			Provider:   "anthropic",
			Model:      "claude-opus-4-5",
			StopReason: StopStop,
			Timestamp:  3,
		},
		&UserMessage{Content: StringOrBlocks{Text: "second"}, Timestamp: 4},
	}
	converted, err := ConvertAnthropicMessages(messages, false, nil, false, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, message := range converted.Messages {
		roles = append(roles, message.Role)
	}
	want := []string{"user", "user", "system"}
	if len(roles) != len(want) {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
	for index, role := range want {
		if roles[index] != role {
			t.Fatalf("roles = %v, want %v", roles, want)
		}
	}
	var second string
	if err := json.Unmarshal(converted.Messages[1].Content, &second); err != nil || second != "second" {
		t.Fatalf("second message = %s (%v)", converted.Messages[1].Content, err)
	}
	var blocks []AnthropicContentBlock
	if err := json.Unmarshal(converted.Messages[2].Content, &blocks); err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 1 || blocks[0].Text != "tools changed" {
		t.Fatalf("held update = %+v", blocks)
	}
}
