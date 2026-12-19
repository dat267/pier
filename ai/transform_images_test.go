package ai

import (
	"encoding/json"
	"os"
	"testing"
)

// Reference: pi v1.5.0 (f9a26365), api/transform-messages.ts
// `downgradeUnsupportedImages`, reached through `transformMessages`. Each case
// pairs a message set with a target model whose `input` decides whether images
// survive, and compares a projection of the transformed messages: role, content
// block types with their text (so a placeholder shows), and a tool result's id.
//
// Regenerate: node --experimental-strip-types testdata/transform-images/generate.mjs ../pi > testdata/transform-images/golden.json
//
// The two *-unknown-block-non-vision cases cover D729: a block type this
// version does not know must survive a downgrade verbatim.
func TestTransformImageDowngradeMatchesReference(t *testing.T) {
	data, err := os.ReadFile("testdata/transform-images/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string            `json:"name"`
		Model    Model             `json:"model"`
		Messages []json.RawMessage `json:"messages"`
		Want     string            `json:"want"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 8 {
		t.Fatalf("fixture has %d cases, expected the full corpus", len(cases))
	}
	for _, testCase := range cases {
		t.Run(testCase.Name, func(t *testing.T) {
			var messages []Message
			for _, raw := range testCase.Messages {
				message, err := UnmarshalMessage(raw)
				if err != nil {
					t.Fatal(err)
				}
				messages = append(messages, message)
			}
			model := testCase.Model
			transformed := TransformMessages(messages, &model, nil)
			var want []map[string]any
			if err := json.Unmarshal([]byte(testCase.Want), &want); err != nil {
				t.Fatal(err)
			}
			gotJSON, err := json.Marshal(projectTransformed(transformed))
			if err != nil {
				t.Fatal(err)
			}
			wantJSON, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			if string(gotJSON) != string(wantJSON) {
				t.Fatalf("transformed = %s\nwant          %s", gotJSON, wantJSON)
			}
		})
	}
}

// projectTransformed matches the generator's projection: role, the tool result
// id, and each content block's type and text.
func projectTransformed(messages []Message) []map[string]any {
	out := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		entry := map[string]any{"role": RoleOf(message)}
		if result, ok := message.(*ToolResultMessage); ok {
			entry["toolCallId"] = result.ToolCallID
		}
		var blocks []map[string]any
		for _, content := range projectContent(message) {
			block := map[string]any{"type": content.kind, "text": content.text}
			blocks = append(blocks, block)
		}
		entry["content"] = blocks
		out = append(out, entry)
	}
	return out
}

// projectContent lists a message's blocks as type and text, which is all the
// reference projection keeps.
func projectContent(message Message) []struct{ kind, text string } {
	var out []struct{ kind, text string }
	add := func(kind, text string) { out = append(out, struct{ kind, text string }{kind, text}) }
	switch m := message.(type) {
	case *UserMessage:
		if m.Content.Blocks == nil {
			add("string", m.Content.Text)
			return out
		}
		for _, block := range m.Content.Blocks {
			switch b := block.(type) {
			case TextContent:
				add("text", b.Text)
			case ImageContent:
				add("image", "")
			case OpaqueContent:
				// The generator projects every non-text block as
				// {type: b.type, text: b.text ?? ""}, so an unknown block
				// keeps its discriminator. Omitting it here silently hid a
				// block the reference preserves (D729).
				add(string(b.Kind), "")
			}
		}
	case *ToolResultMessage:
		for _, block := range m.Content {
			switch b := block.(type) {
			case TextContent:
				add("text", b.Text)
			case ImageContent:
				add("image", "")
			case OpaqueContent:
				add(string(b.Kind), "")
			}
		}
	case *AssistantMessage:
		for _, block := range m.Content {
			switch b := block.(type) {
			case TextContent:
				add("text", b.Text)
			case ThinkingContent:
				add("thinking", b.Thinking)
			case ToolCall:
				add("toolCall", "")
			}
		}
	case *SystemMessage:
		add("string", m.Content.Text)
	}
	return out
}

// Reference: pi v1.10.0 23b38e60d api/transform-messages.ts and
// core/api/transform-messages.ts inspect message content blocks by type; Go
// callers can hold pointer blocks, including error tool results.
func TestTransformMessagesAcceptsPointerBlocks(t *testing.T) {
	user := &UserMessage{
		Timestamp: 1,
		Content: StringOrBlocks{Blocks: ContentList{
			&TextContent{Text: "see"},
			&ImageContent{Data: "abc", MimeType: "image/png"},
			&ImageContent{Data: "def", MimeType: "image/png"},
		}},
	}
	assistant := &AssistantMessage{
		Provider: "p", API: APIAnthropicMessages, Model: "old", StopReason: StopToolUse,
		Content: ContentList{
			&ThinkingContent{Thinking: "reason"},
			&TextContent{Text: "answer"},
			&ToolCall{ID: "long", Name: "read", Arguments: json.RawMessage(`{}`), ThoughtSignature: new("sig")},
		},
	}
	target := &Model{ID: "new", Provider: "p", API: APIAnthropicMessages, Input: []string{"text"}}
	out := TransformMessages([]Message{user, assistant}, target, func(id string, _ *Model, _ *AssistantMessage) string {
		return "norm-" + id
	})
	if len(out) != 3 {
		t.Fatalf("transformed messages = %d, want user, assistant and synthetic result", len(out))
	}
	userBlocks := out[0].(*UserMessage).Content.Blocks
	if len(userBlocks) != 2 {
		t.Fatalf("user blocks = %#v, want pointer text and image placeholder", userBlocks)
	}
	if text, _ := blockText(userBlocks[0]); text != "see" {
		t.Fatalf("user text = %q, want see", text)
	}
	if text, _ := blockText(userBlocks[1]); text != nonVisionUserImagePlaceholder {
		t.Fatalf("user placeholder = %q, want %q", text, nonVisionUserImagePlaceholder)
	}
	blocks := out[1].(*AssistantMessage).Content
	if len(blocks) != 2 {
		t.Fatalf("assistant blocks = %#v, want text and normalized tool call", blocks)
	}
	if text, ok := blockText(blocks[0]); !ok || text != "answer" {
		t.Fatalf("assistant text = %#v, want answer", blocks[0])
	}
	call, ok := toolCallOf(blocks[1])
	if !ok || call.ID != "norm-long" || call.ThoughtSignature != nil {
		t.Fatalf("assistant tool call = %#v, want normalized without signature", blocks[1])
	}
	synthetic, ok := out[2].(*ToolResultMessage)
	if !ok || synthetic.ToolCallID != "norm-long" || synthetic.ToolName != "read" || !synthetic.IsError {
		t.Fatalf("synthetic result = %#v", out[2])
	}
	if text, ok := blockText(synthetic.Content[0]); !ok || text != "No result provided" {
		t.Fatalf("synthetic text = %#v", synthetic.Content[0])
	}

	errorResult := &ToolResultMessage{
		ToolCallID: "c1", ToolName: "read", IsError: true, Timestamp: 2,
		Content: UserContentList{
			&TextContent{Text: "failed"},
			&ImageContent{Data: "abc", MimeType: "image/png"},
		},
	}
	split := SplitErrorToolResultImages(errorResult)
	if split == nil || len(split.Images) != 1 || split.Images[0].Data != "abc" {
		t.Fatalf("split error images = %#v, want one pointer image", split)
	}
	if len(split.Content) != 2 {
		t.Fatalf("split content = %#v, want text and placeholder", split.Content)
	}
	if text, _ := blockText(split.Content[1]); text != errorToolImagePlaceholder {
		t.Fatalf("split placeholder = %q, want %q", text, errorToolImagePlaceholder)
	}
}

func blockText(block Content) (string, bool) {
	switch b := block.(type) {
	case TextContent:
		return b.Text, true
	case *TextContent:
		if b != nil {
			return b.Text, true
		}
	}
	return "", false
}

func toolCallOf(block Content) (ToolCall, bool) {
	switch b := block.(type) {
	case ToolCall:
		return b, true
	case *ToolCall:
		if b != nil {
			return *b, true
		}
	}
	return ToolCall{}, false
}

// The provider converters switch on value content blocks; TransformMessages
// must normalize pointer blocks in user and tool-result content even when the
// model supports images (pi v1.10.0 23b38e60d api/transform-messages.ts
// passes plain content objects downstream).
func TestTransformMessagesNormalizesPointerBlocksForProviders(t *testing.T) {
	model := &Model{ID: "m", Provider: "p", API: APIAnthropicMessages, Input: []string{"text", "image"}}
	user := &UserMessage{
		Timestamp: 1,
		Content: StringOrBlocks{Blocks: ContentList{
			&TextContent{Text: "see"},
			&ImageContent{Data: "abc", MimeType: "image/png"},
		}},
	}
	tool := &ToolResultMessage{
		ToolCallID: "c1", ToolName: "read", Timestamp: 2,
		Content: UserContentList{&TextContent{Text: "done"}, &ImageContent{Data: "def", MimeType: "image/png"}},
	}
	out := TransformMessages([]Message{user, tool}, model, nil)
	for i, block := range out[0].(*UserMessage).Content.Blocks {
		if _, ok := block.(TextContent); !ok {
			if _, ok := block.(ImageContent); !ok {
				t.Fatalf("user block %d = %T, want value block", i, block)
			}
		}
	}
	for i, block := range out[1].(*ToolResultMessage).Content {
		if _, ok := block.(TextContent); !ok {
			if _, ok := block.(ImageContent); !ok {
				t.Fatalf("tool block %d = %T, want value block", i, block)
			}
		}
	}
}
