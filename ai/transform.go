package ai

import (
	"fmt"
	"time"
)

// Port of api/transform-messages.ts.

const (
	nonVisionUserImagePlaceholder = "(image omitted: model does not support images)"
	nonVisionToolImagePlaceholder = "(tool image omitted: model does not support images)"
	errorToolImagePlaceholder     = "(image attached after the tool results)"
)

// SplitErrorToolResult is an error tool result split into a text-only result
// and the images to send after the tool results (upstream SplitErrorToolResult).
type SplitErrorToolResult struct {
	// Content is the result content with each run of images replaced by a note.
	Content ContentList
	// Caption names the tool call, to send before Images.
	Caption string
	Images  []ImageContent
}

// SplitErrorToolResultImages splits the images out of an error tool result, for
// APIs that reject images in error results (Anthropic, and Claude on Bedrock).
// The caller sends Content as the tool result and Caption plus Images after all
// tool results of the turn, in the same user message. It returns nil for
// results that need no split (#10794).
func SplitErrorToolResultImages(msg *ToolResultMessage) *SplitErrorToolResult {
	if !msg.IsError {
		return nil
	}
	content := userToContentList(msg.Content)
	var images []ImageContent
	for _, block := range content {
		switch image := block.(type) {
		case ImageContent:
			images = append(images, image)
		case *ImageContent:
			if image != nil {
				images = append(images, *image)
			}
		}
	}
	if len(images) == 0 {
		return nil
	}
	return &SplitErrorToolResult{
		Content: replaceImagesWithPlaceholder(content, errorToolImagePlaceholder),
		Caption: fmt.Sprintf("Images from the error result of tool call %s (%s):", msg.ToolCallID, msg.ToolName),
		Images:  images,
	}
}

func contentListToUserContent(content ContentList) UserContentList {
	out := make(UserContentList, 0, len(content))
	for _, block := range content {
		if user, ok := block.(UserContent); ok {
			out = append(out, user)
		}
	}
	return out
}

// replaceImagesWithPlaceholder collapses image blocks to text placeholders,
// deduplicating consecutive placeholders (upstream semantics: a placeholder
// is emitted once per run of images). Every other block is appended unchanged:
// the reference's parameter is typed `(TextContent | ImageContent)[]`, so its
// `result.push(block)` never meets a third type, but this port's ContentList
// also carries OpaqueContent (D554), which a downgrade must leave verbatim
// rather than replacing with an empty text block (D729).
func replaceImagesWithPlaceholder(content ContentList, placeholder string) ContentList {
	result := make(ContentList, 0, len(content))
	previousWasPlaceholder := false
	for _, block := range content {
		if _, ok := block.(ImageContent); ok {
			if !previousWasPlaceholder {
				result = append(result, TextContent{Text: placeholder})
			}
			previousWasPlaceholder = true
			continue
		}
		if image, ok := block.(*ImageContent); ok {
			if image == nil {
				continue
			}
			if !previousWasPlaceholder {
				result = append(result, TextContent{Text: placeholder})
			}
			previousWasPlaceholder = true
			continue
		}
		switch text := block.(type) {
		case *TextContent:
			if text == nil {
				continue
			}
			block = TextContent{Text: text.Text}
		case *OpaqueContent:
			if text == nil {
				continue
			}
			block = *text
		}
		result = append(result, block)
		switch text := block.(type) {
		case TextContent:
			previousWasPlaceholder = text.Text == placeholder
		default:
			previousWasPlaceholder = false
		}
	}
	return result
}

func downgradeUnsupportedImages(messages []Message, model *Model) []Message {
	hasImageInput := false
	for _, input := range model.Input {
		if input == "image" {
			hasImageInput = true
		}
	}
	if hasImageInput {
		return messages
	}
	out := make([]Message, 0, len(messages))
	for _, msg := range messages {
		switch m := msg.(type) {
		case *UserMessage:
			if m.Content.Blocks != nil {
				cloned := *m
				cloned.Content = StringOrBlocks{Blocks: replaceImagesWithPlaceholder(m.Content.Blocks, nonVisionUserImagePlaceholder)}
				out = append(out, &cloned)
				continue
			}
		case *ToolResultMessage:
			cloned := *m
			placeholderBlocks := replaceImagesWithPlaceholder(userToContentList(m.Content), nonVisionToolImagePlaceholder)
			userContent := make(UserContentList, 0, len(placeholderBlocks))
			for _, b := range placeholderBlocks {
				if uc, ok := b.(UserContent); ok {
					userContent = append(userContent, uc)
				}
			}
			cloned.Content = userContent
			out = append(out, &cloned)
			continue
		}
		out = append(out, msg)
	}
	return out
}

func normalizeContentBlock(block Content) (Content, bool) {
	switch b := block.(type) {
	case *TextContent:
		if b == nil {
			return nil, true
		}
		return *b, true
	case *ThinkingContent:
		if b == nil {
			return nil, true
		}
		return *b, true
	case *ImageContent:
		if b == nil {
			return nil, true
		}
		return *b, true
	case *ToolCall:
		if b == nil {
			return nil, true
		}
		return *b, true
	case *OpaqueContent:
		if b == nil {
			return nil, true
		}
		return *b, true
	}
	return block, false
}

func normalizeContentBlocks(blocks ContentList) (ContentList, bool) {
	changed := false
	var out ContentList
	for i, block := range blocks {
		normalized, pointer := normalizeContentBlock(block)
		if pointer {
			if !changed {
				out = make(ContentList, 0, len(blocks))
				out = append(out, blocks[:i]...)
				changed = true
			}
			if normalized != nil {
				out = append(out, normalized)
			}
			continue
		}
		if changed {
			out = append(out, normalized)
		}
	}
	if !changed {
		return blocks, false
	}
	return out, true
}

func normalizeUserContentBlocks(blocks UserContentList) (UserContentList, bool) {
	changed := false
	var out UserContentList
	for i, block := range blocks {
		normalized, pointer := normalizeContentBlock(block)
		if pointer {
			if !changed {
				out = make(UserContentList, 0, len(blocks))
				out = append(out, blocks[:i]...)
				changed = true
			}
			if normalized != nil {
				if user, ok := normalized.(UserContent); ok {
					out = append(out, user)
				}
			}
			continue
		}
		if changed {
			if user, ok := normalized.(UserContent); ok {
				out = append(out, user)
			}
		}
	}
	if !changed {
		return blocks, false
	}
	return out, true
}

// normalizePointerContent replaces pointer content blocks with values so the
// value switches downstream see every block (upstream blocks are plain
// objects). It clones only messages that carry a pointer block.
func normalizePointerContent(messages []Message) []Message {
	var out []Message
	replace := func(index int, message Message) {
		if out == nil {
			out = make([]Message, len(messages))
			copy(out, messages)
		}
		out[index] = message
	}
	for i, message := range messages {
		switch m := message.(type) {
		case *SystemMessage:
			if blocks, changed := normalizeContentBlocks(m.Content.Blocks); changed {
				copied := *m
				copied.Content.Blocks = blocks
				replace(i, &copied)
			}
		case *UserMessage:
			if blocks, changed := normalizeContentBlocks(m.Content.Blocks); changed {
				copied := *m
				copied.Content.Blocks = blocks
				replace(i, &copied)
			}
		case *AssistantMessage:
			if blocks, changed := normalizeContentBlocks(m.Content); changed {
				copied := *m
				copied.Content = blocks
				replace(i, &copied)
			}
		case *ToolResultMessage:
			if blocks, changed := normalizeUserContentBlocks(m.Content); changed {
				copied := *m
				copied.Content = blocks
				replace(i, &copied)
			}
		}
	}
	if out == nil {
		return messages
	}
	return out
}

// ToolCallIDNormalizer normalizes tool call IDs for cross-provider
// compatibility (upstream's normalizeToolCallId argument).
type ToolCallIDNormalizer func(id string, model *Model, source *AssistantMessage) string

// TransformMessages normalizes a transcript for a model: downgrades images
// for non-vision models, adjusts thinking blocks for cross-model replay,
// normalizes tool call IDs, and synthesizes tool results for orphaned calls.
func TransformMessages(messages []Message, model *Model, normalizeToolCallID ToolCallIDNormalizer) []Message {
	toolCallIDMap := map[string]string{}

	// Go callers may pass pointer content blocks; the reference objects have
	// no pointer distinction and the provider converters switch on values.
	messages = normalizePointerContent(messages)

	// First pass: per-message transformation.
	imageAware := downgradeUnsupportedImages(messages, model)
	transformed := make([]Message, 0, len(imageAware))
	for _, msg := range imageAware {
		switch m := msg.(type) {
		case *SystemMessage, *UserMessage:
			transformed = append(transformed, msg)
		case *ToolResultMessage:
			cloned := *m
			if normalized, ok := toolCallIDMap[m.ToolCallID]; ok && normalized != m.ToolCallID {
				cloned.ToolCallID = normalized
			}
			transformed = append(transformed, &cloned)
		case *AssistantMessage:
			cloned := *m
			isSameModel := m.Provider == model.Provider && m.API == model.API && m.Model == model.ID
			var transformedContent ContentList
			for _, block := range m.Content {
				switch b := block.(type) {
				case ThinkingContent:
					// Thinking from another model is dropped. Signatures and encrypted
					// reasoning are only valid for the model that produced them, and
					// sending readable thinking as plain text makes the new model treat
					// it as part of the visible reply (upstream #11000).
					if !isSameModel {
						continue
					}
					// Keep redacted and signed blocks even if the thinking text is empty
					// (OpenAI encrypted reasoning); they are needed for replay.
					if b.Redacted || (b.ThinkingSignature != nil && *b.ThinkingSignature != "") {
						transformedContent = append(transformedContent, b)
						continue
					}
					if b.Thinking == "" || JSTrimIsEmpty(b.Thinking) {
						continue
					}
					transformedContent = append(transformedContent, b)
				case TextContent:
					if isSameModel {
						transformedContent = append(transformedContent, b)
					} else {
						transformedContent = append(transformedContent, TextContent{Text: b.Text})
					}
				case ToolCall:
					normalized := b
					if !isSameModel && b.ThoughtSignature != nil && *b.ThoughtSignature != "" {
						normalized.ThoughtSignature = nil
					}
					if !isSameModel && normalizeToolCallID != nil {
						normalizedID := normalizeToolCallID(b.ID, model, m)
						if normalizedID != b.ID {
							toolCallIDMap[b.ID] = normalizedID
							normalized.ID = normalizedID
						}
					}
					transformedContent = append(transformedContent, normalized)
				default:
					transformedContent = append(transformedContent, block)
				}
			}
			cloned.Content = transformedContent
			transformed = append(transformed, &cloned)
		default:
			transformed = append(transformed, msg)
		}
	}

	// Second pass: insert synthetic empty tool results for orphaned tool
	// calls. System messages are transparent to tool-call accounting: one
	// landing between a tool call and its results is held back and emitted
	// after the results.
	var result []Message
	var pendingToolCalls []ToolCall
	existingToolResultIDs := map[string]bool{}
	var heldSystemMessages []Message
	closePendingToolCalls := func() {
		if len(pendingToolCalls) > 0 {
			for _, tc := range pendingToolCalls {
				if !existingToolResultIDs[tc.ID] {
					text := "No result provided"
					result = append(result, &ToolResultMessage{
						ToolCallID: tc.ID,
						ToolName:   tc.Name,
						Content:    UserContentList{TextContent{Text: text}},
						IsError:    true,
						Timestamp:  time.Now().UnixMilli(),
					})
				}
			}
			pendingToolCalls = nil
			existingToolResultIDs = map[string]bool{}
		}
		result = append(result, heldSystemMessages...)
		heldSystemMessages = nil
	}

	for _, msg := range transformed {
		switch m := msg.(type) {
		case *AssistantMessage:
			closePendingToolCalls()
			// Skip errored/aborted assistant messages entirely: incomplete
			// turns that shouldn't be replayed.
			if m.StopReason == StopError || m.StopReason == StopAborted {
				continue
			}
			var toolCalls []ToolCall
			for _, block := range m.Content {
				if tc, ok := block.(ToolCall); ok {
					toolCalls = append(toolCalls, tc)
				}
			}
			if len(toolCalls) > 0 {
				pendingToolCalls = toolCalls
				existingToolResultIDs = map[string]bool{}
			}
			result = append(result, msg)
		case *ToolResultMessage:
			existingToolResultIDs[m.ToolCallID] = true
			result = append(result, msg)
		case *SystemMessage:
			if len(pendingToolCalls) > 0 {
				heldSystemMessages = append(heldSystemMessages, msg)
			} else {
				result = append(result, msg)
			}
		case *UserMessage:
			closePendingToolCalls()
			result = append(result, msg)
		default:
			result = append(result, msg)
		}
	}
	closePendingToolCalls()
	return result
}
