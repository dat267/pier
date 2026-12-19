package ai

import (
	"encoding/json"
	"math"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of utils/estimate.ts.

const (
	// charsPerToken is 3.5 since upstream v1.1.0 (#10497): estimating fewer characters
	// per token leaves the request more room for a reply, which is where context-limit
	// failures were coming from.
	charsPerToken       = 3.5
	estimatedImageChars = 4800
)

// ContextUsageEstimate is the context size estimate.
type ContextUsageEstimate struct {
	// Tokens is the estimated total context tokens.
	Tokens int
	// UsageTokens is from the most recent applicable assistant usage block.
	UsageTokens int
	// TrailingTokens is estimated tokens after that usage block.
	TrailingTokens int
	// D319: LastUsageIndex is the applicable message index, or -1 when none exists,
	// instead of upstream's nullable index.
	LastUsageIndex int
}

// CalculateContextTokens of a usage block.
func CalculateContextTokens(usage Usage) int {
	if usage.TotalTokens != 0 {
		return jsnum.ToInt(float64(usage.TotalTokens))
	}
	total := float64(usage.Input) + float64(usage.Output) + float64(usage.CacheRead) + float64(usage.CacheWrite)
	return jsnum.ToInt(total)
}

// safeJSONStringify is the reference's safeJsonStringify. `JSON.stringify`
// returns undefined for a value it cannot represent (and the reference's
// `?? "undefined"` turns that into the word), so a nil here is spelled the same
// way rather than marshalling to "null": the two differ in length, and this
// feeds a character count.
func safeJSONStringify(v any) string {
	// A nil json.RawMessage inside an `any` is not interface-nil, and marshals
	// to "null"; a JSON null and a missing member are the same Go value here,
	// so both spell the reference's `JSON.stringify(undefined) ?? "undefined"`.
	if v == nil {
		return "undefined"
	}
	if raw, ok := v.(json.RawMessage); ok && len(raw) == 0 {
		return "undefined"
	}
	enc, err := MarshalJSON(v)
	if err != nil {
		return "[unserializable]"
	}
	return string(enc)
}

// opaqueToolCallWeight reads the `name` and `arguments` members an unknown
// block carries, which the reference reads off the block object directly. An
// absent member stays nil so safeJSONStringify reports it the way `JSON.
// stringify(undefined)` does.
func opaqueToolCallWeight(block Content) (name string, arguments any) {
	var opaque OpaqueContent
	switch b := block.(type) {
	case OpaqueContent:
		opaque = b
	case *OpaqueContent:
		if b == nil {
			return "", nil
		}
		opaque = *b
	default:
		return "", nil
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(opaque.Raw, &members) != nil {
		return "", nil
	}
	if raw, ok := members["name"]; ok {
		if json.Unmarshal(raw, &name) != nil {
			name = ""
		}
	}
	if raw, ok := members["arguments"]; ok {
		return name, json.RawMessage(raw)
	}
	return name, nil
}

// EstimateTextTokens of a text.
func EstimateTextTokens(text string) int {
	return ceilDiv(JSLength(text), charsPerToken)
}

// ceilDiv rounds a character count up to whole tokens, matching upstream's
// Math.ceil(chars / CHARS_PER_TOKEN).
func ceilDiv(chars int, perToken float64) int {
	return int(math.Ceil(float64(chars) / perToken))
}

// estimateTextAndImageContentChars of user/tool-result content.
func estimateTextAndImageContentChars(content StringOrBlocks) int {
	if content.Blocks == nil {
		return JSLength(content.Text)
	}
	chars := 0
	for _, block := range content.Blocks {
		switch b := block.(type) {
		case TextContent:
			chars += JSLength(b.Text)
		case *TextContent:
			// The reference tests `block.type === "text"`, so a pointer to a
			// text block is text too.
			if b != nil {
				chars += JSLength(b.Text)
			}
		case nil:
			// No upstream counterpart (its loop would throw); a hand-built list
			// can still hold one, and it weighs nothing.
		default:
			// The reference's else arm: anything that is not text weighs as an
			// image, an unknown block type included (same rule as D730 for the
			// assistant arm).
			chars += estimatedImageChars
		}
	}
	return chars
}

// EstimateTextAndImageContentTokens of user/tool-result content.
func EstimateTextAndImageContentTokens(content StringOrBlocks) int {
	return ceilDiv(estimateTextAndImageContentChars(content), charsPerToken)
}

// EstimateMessageTokens of one transcript message.
func EstimateMessageTokens(message Message) int {
	switch m := message.(type) {
	case *SystemMessage:
		tokens := EstimateTextTokens(GetSystemMessageText(m))
		tokens += estimateToolsTokens(m.ToolsAdded)
		tokens += estimateToolsTokens(m.ToolsRemoved)
		return tokens
	case *UserMessage:
		return EstimateTextAndImageContentTokens(m.Content)
	case *ToolResultMessage:
		return EstimateTextAndImageContentTokens(StringOrBlocks{Blocks: userToContentList(m.Content)})
	case *AssistantMessage:
		chars := 0
		for _, block := range m.Content {
			switch b := block.(type) {
			case TextContent:
				chars += JSLength(b.Text)
			case *TextContent:
				if b != nil {
					chars += JSLength(b.Text)
				}
			case ThinkingContent:
				chars += JSLength(b.Thinking)
			case *ThinkingContent:
				if b != nil {
					chars += JSLength(b.Thinking)
				}
			case ToolCall:
				chars += JSLength(b.Name) + JSLength(safeJSONStringify(b.Arguments))
			case *ToolCall:
				if b != nil {
					chars += JSLength(b.Name) + JSLength(safeJSONStringify(b.Arguments))
				}
			default:
				// The reference's last arm is a bare `else`, so any block that is
				// neither text nor thinking is weighed as a tool call, an unknown
				// type included (D730). OpaqueContent keeps the block's own bytes,
				// so read the two members from there.
				name, arguments := opaqueToolCallWeight(block)
				chars += JSLength(name) + JSLength(safeJSONStringify(arguments))
			}
		}
		return ceilDiv(chars, charsPerToken)
	default:
		return 0
	}
}

func userToContentList(content UserContentList) ContentList {
	out := make(ContentList, 0, len(content))
	for _, c := range content {
		out = append(out, c)
	}
	return out
}

// estimateToolsTokens of tool declarations or references (upstream
// JSON.stringifies either shape).
func estimateToolsTokens(tools any) int {
	switch v := tools.(type) {
	case []Tool:
		if len(v) == 0 {
			return 0
		}
		return EstimateTextTokens(safeJSONStringify(v))
	case []ToolReference:
		if len(v) == 0 {
			return 0
		}
		return EstimateTextTokens(safeJSONStringify(v))
	default:
		return 0
	}
}

// getLastAssistantUsageInfo finds the most recent applicable assistant usage:
// a newer prefix message after the response (e.g. a compaction summary)
// invalidates its usage.
func getLastAssistantUsageInfo(messages []Message) (Usage, int) {
	latestPrefixTimestamp := math.Inf(-1)
	var usage Usage
	index := -1
	for i, message := range messages {
		if assistant, ok := message.(*AssistantMessage); ok {
			usageAppliesToPrefix := float64(assistant.Timestamp) >= latestPrefixTimestamp
			if usageAppliesToPrefix &&
				assistant.StopReason != StopAborted &&
				assistant.StopReason != StopError &&
				CalculateContextTokens(assistant.Usage) > 0 {
				usage = assistant.Usage
				index = i
			}
		}
		ts := messageTimestamp(message)
		if float64(ts) > latestPrefixTimestamp {
			latestPrefixTimestamp = float64(ts)
		}
	}
	return usage, index
}

// messageTimestamp is the message's timestamp for the prefix check. Custom
// messages count too: upstream reads `message.timestamp` off every member of
// AgentMessage, and a compaction or branch summary created after a response is
// exactly what must invalidate that response's usage.
func messageTimestamp(m Message) int64 {
	switch v := m.(type) {
	case *SystemMessage:
		return v.Timestamp
	case *UserMessage:
		return v.Timestamp
	case *AssistantMessage:
		return v.Timestamp
	case *ToolResultMessage:
		return v.Timestamp
	case *CustomMessage:
		return v.Timestamp
	default:
		return 0
	}
}

// EstimateContextTokens estimates the total context tokens of a transcript.
func EstimateContextTokens(messages []Message) ContextUsageEstimate {
	usage, index := getLastAssistantUsageInfo(messages)
	if index >= 0 {
		usageTokens := CalculateContextTokens(usage)
		trailingNumber := 0.0
		for i := index + 1; i < len(messages); i++ {
			trailingNumber += float64(EstimateMessageTokens(messages[i]))
		}
		trailing := jsnum.ToInt(trailingNumber)
		return ContextUsageEstimate{
			Tokens: jsnum.ToInt(float64(usageTokens) + trailingNumber), UsageTokens: usageTokens,
			TrailingTokens: trailing, LastUsageIndex: index,
		}
	}
	tokenNumber := 0.0
	for _, message := range messages {
		tokenNumber += float64(EstimateMessageTokens(message))
	}
	tokens := jsnum.ToInt(tokenNumber)
	return ContextUsageEstimate{Tokens: tokens, UsageTokens: 0, TrailingTokens: tokens, LastUsageIndex: -1}
}
