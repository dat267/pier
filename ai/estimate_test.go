package ai

import (
	"encoding/json"
	"strings"
	"testing"
)

// charsPerToken fell from 4 to 3.5 in v1.1.0 (#10497), so the same text estimates a
// little higher and the request is given correspondingly less room for its reply. The
// rounding is upstream's Math.ceil(chars / CHARS_PER_TOKEN); the message, content and
// tool estimators all divide by the same ratio.
func TestTextTokenEstimateUsesThreeAndAHalfCharsPerToken(t *testing.T) {
	cases := []struct {
		name string
		text string
		want int
	}{
		{name: "empty", text: "", want: 0},
		{name: "one char", text: "a", want: 1},
		{name: "just under a token", text: "abc", want: 1},
		{name: "just over a token", text: "abcd", want: 2},
		{name: "exactly ten tokens", text: strings.Repeat("x", 35), want: 10},
		{name: "one char past ten", text: strings.Repeat("x", 36), want: 11},
		{name: "three runes", text: "日本語", want: 1},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := EstimateTextTokens(testCase.text); got != testCase.want {
				t.Fatalf("EstimateTextTokens(%q) = %d, want %d", testCase.text, got, testCase.want)
			}
		})
	}
}

// Reference: pi v1.4.0 packages/ai/src/utils/estimate.ts calculates usage
// totals with JavaScript Number addition, which rounds integers above 2^53.
func TestCalculateContextTokensUsesJSNumberRounding(t *testing.T) {
	const twoTo53 = int64(1 << 53)
	for name, usage := range map[string]Usage{
		"explicit total": {TotalTokens: twoTo53 + 1},
		"summed fields":  {Input: twoTo53, Output: 1},
	} {
		t.Run(name, func(t *testing.T) {
			if got := CalculateContextTokens(usage); got != int(twoTo53) {
				t.Fatalf("CalculateContextTokens(%+v) = %d; want JS-rounded %d", usage, got, twoTo53)
			}
		})
	}
}

func TestCalculateContextTokensSaturatesBeyondGoInt(t *testing.T) {
	maxInt64 := int64(^uint64(0) >> 1)
	maxInt := int(^uint(0) >> 1)
	if got := CalculateContextTokens(Usage{Input: maxInt64, Output: 1}); got != maxInt {
		t.Fatalf("CalculateContextTokens(max int64 + 1) = %d; want saturated %d", got, maxInt)
	}
}

func TestEstimateContextTokensUsesJSNumberAddition(t *testing.T) {
	const twoTo53 = int64(1 << 53)
	messages := []Message{
		&AssistantMessage{Usage: Usage{TotalTokens: twoTo53}, StopReason: StopStop, Timestamp: 1},
		&UserMessage{Content: StringOrBlocks{Text: "a"}, Timestamp: 2},
	}
	got := EstimateContextTokens(messages)
	if got.Tokens != int(twoTo53) || got.UsageTokens != int(twoTo53) || got.TrailingTokens != 1 || got.LastUsageIndex != 0 {
		t.Fatalf("EstimateContextTokens = %+v; want JS-rounded total %d with 1 trailing token", got, twoTo53)
	}
}

// A tool call's token estimate measures JSON.stringify(arguments).length, and
// JS string length is UTF-16 code units, not bytes. A multi-byte argument must
// not inflate the estimate (the ASCII fixture cannot distinguish the two).
func TestToolCallTokenEstimateMeasuresJSStringLength(t *testing.T) {
	raw := `{"text":"日本"}` // 13 UTF-16 code units, 17 bytes
	message := &AssistantMessage{Content: ContentList{ToolCall{Name: "echo", Arguments: json.RawMessage(raw)}}}
	// ceil((len("echo") + 13) / 3.5) = ceil(17 / 3.5) = 5; a byte count
	// (4 + 17 = 21) would give 6.
	if got := EstimateMessageTokens(message); got != 5 {
		t.Fatalf("EstimateMessageTokens = %d, want 5", got)
	}
}

// Reference: pi v1.6.0 utils/estimate.ts getLastAssistantUsageInfo tracks
// `latestPrefixTimestamp = Math.max(latestPrefixTimestamp, message.timestamp)`
// for every message, custom ones included. A compaction or branch summary that
// was created after an assistant response invalidates that response's usage, so
// the estimate stops reporting a total that no longer describes the prefix.
// pier read the timestamp only from the four built-in message types, so a custom
// message contributed 0 and the stale usage kept winning.
func TestStaleUsageAfterACustomMessageRecomputesTheWholeEstimate(t *testing.T) {
	// The summary sits before the response it followed: it was inserted at the
	// front of the prefix, so the response is older than the prefix it would
	// otherwise describe.
	messages := []Message{
		&CustomMessage{Role: "compactionSummary", Timestamp: 5000},
		&AssistantMessage{
			Content: ContentList{TextContent{Text: "old reply"}},
			Usage:   Usage{TotalTokens: 1000}, StopReason: StopStop, Timestamp: 1000,
		},
	}
	got := EstimateContextTokens(messages)
	if got.LastUsageIndex != -1 {
		t.Fatalf("LastUsageIndex = %d; usage from before the compaction still applies", got.LastUsageIndex)
	}
	if got.UsageTokens != 0 {
		t.Fatalf("UsageTokens = %d; want 0", got.UsageTokens)
	}
	if want := EstimateMessageTokens(messages[0]) + EstimateMessageTokens(messages[1]); got.Tokens != want {
		t.Fatalf("Tokens = %d, want the full estimate %d", got.Tokens, want)
	}
}

// D730: an assistant content block whose type this version does not know keeps
// contributing its weight to the estimate, as the reference's final `else`
// branch does (it reads `name` and `arguments` off any block that is neither
// text nor thinking).
//
// Reference: pi v1.7.0 (fb0fe823), packages/ai/src/utils/estimate.ts:60-68.
// `estimateMessageTokens` walks every block and its last arm is
// `chars += block.name.length + safeJsonStringify(block.arguments).length`, so
// an unknown block is counted like a tool call rather than skipped. The port's
// `switch` had cases only for TextContent, ThinkingContent and ToolCall, so an
// OpaqueContent (D554) added zero and a transcript holding one was estimated
// short.
//
// Test: TestEstimateMessageTokensCountsAnUnknownAssistantBlock
func TestEstimateMessageTokensCountsAnUnknownAssistantBlock(t *testing.T) {
	message, err := UnmarshalMessage(json.RawMessage(`{"role":"assistant","provider":"p","api":"x","model":"m","content":[{"type":"futureBlock","name":"abc","arguments":{"a":1}},{"type":"text","text":"hello"}],"stopReason":"stop","timestamp":1}`))
	if err != nil {
		t.Fatal(err)
	}
	assistant, ok := message.(*AssistantMessage)
	if !ok {
		t.Fatalf("message = %T, want *AssistantMessage", message)
	}
	if _, ok := assistant.Content[0].(OpaqueContent); !ok {
		t.Fatalf("first block = %T, want OpaqueContent", assistant.Content[0])
	}
	// name "abc" (3) + {"a":1} (7) + "hello" (5) = 15 chars; ceil(15/3.5) = 5.
	if got := EstimateMessageTokens(assistant); got != 5 {
		t.Fatalf("EstimateMessageTokens = %d, want 5", got)
	}
}

// D730, the toolCall half: a call whose `arguments` member is absent from the
// stored line weighs the word "undefined", not "null". The reference reads the
// member as `undefined` and `safeJsonStringify` returns
// `JSON.stringify(value) ?? "undefined"`, which are six characters apart, so a
// missing and an explicit null `arguments` estimate differently.
func TestEstimateMessageTokensDistinguishesAnAbsentArgumentsMember(t *testing.T) {
	decode := func(raw string) *AssistantMessage {
		t.Helper()
		message, err := UnmarshalMessage(json.RawMessage(raw))
		if err != nil {
			t.Fatal(err)
		}
		return message.(*AssistantMessage)
	}
	// "read" (4) + "undefined" (9) = 13 chars; ceil(13/3.5) = 4.
	absent := decode(`{"role":"assistant","provider":"p","api":"x","model":"m","content":[{"type":"toolCall","id":"c","name":"read"}],"stopReason":"stop","timestamp":1}`)
	if got := EstimateMessageTokens(absent); got != 4 {
		t.Fatalf("absent arguments = %d, want 4", got)
	}
	// "read" (4) + "null" (4) = 8 chars; ceil(8/3.5) = 3.
	present := decode(`{"role":"assistant","provider":"p","api":"x","model":"m","content":[{"type":"toolCall","id":"c","name":"read","arguments":null}],"stopReason":"stop","timestamp":1}`)
	if got := EstimateMessageTokens(present); got != 3 {
		t.Fatalf("null arguments = %d, want 3", got)
	}
}

// Reference: pi v1.10.0 (23b38e60d) utils/estimate.ts
// estimateTextAndImageContentChars. Its loop weighs `block.type === "text"`
// cases by their length and *everything else* as ESTIMATED_IMAGE_CHARS, so a
// block type the port does not know counts like an image for a user message and
// a tool result. The port's switch had no else arm and counted such a block as
// nothing, which under-reported the context percentage that drives compaction.
func TestEstimateMessageTokensCountsAnUnknownUserBlockAsAnImage(t *testing.T) {
	for _, raw := range []string{
		`{"role":"user","content":[{"type":"futureBlock","x":1}],"timestamp":1}`,
		`{"role":"toolResult","toolCallId":"c","toolName":"t","content":[{"type":"futureBlock"}],"isError":false,"timestamp":1}`,
	} {
		message, err := UnmarshalMessage(json.RawMessage(raw))
		if err != nil {
			t.Fatal(err)
		}
		// 4800 estimated image chars; ceil(4800/3.5) = 1372.
		if got := EstimateMessageTokens(message); got != 1372 {
			t.Errorf("EstimateMessageTokens(%s) = %d, want 1372", raw, got)
		}
	}
	// A text block still weighs its own length: "hello" = 5 chars, ceil(5/3.5) = 2.
	message, err := UnmarshalMessage(json.RawMessage(`{"role":"user","content":[{"type":"text","text":"hello"}],"timestamp":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := EstimateMessageTokens(message); got != 2 {
		t.Fatalf("text block = %d, want 2", got)
	}
}

// Reference: pi v1.10.0 (23b38e60d) utils/estimate.ts estimateMessageTokens
// weighs assistant content by block fields (text/thinking/toolCall). Go callers
// can pass pointers to the content structs, as the user-content arm already
// supports; pointer assistant blocks must weigh the same as values rather than
// falling into the unknown-block arm.
func TestEstimateMessageTokensCountsPointerAssistantBlocks(t *testing.T) {
	values := &AssistantMessage{Content: ContentList{
		TextContent{Text: "hello"},
		ThinkingContent{Thinking: "plan"},
		ToolCall{Name: "echo", Arguments: json.RawMessage(`{"a":1}`)},
	}}
	pointers := &AssistantMessage{Content: ContentList{
		&TextContent{Text: "hello"},
		&ThinkingContent{Thinking: "plan"},
		&ToolCall{Name: "echo", Arguments: json.RawMessage(`{"a":1}`)},
	}}
	if got, want := EstimateMessageTokens(pointers), EstimateMessageTokens(values); got != want {
		t.Fatalf("pointer blocks = %d, value blocks = %d; want equal", got, want)
	}
}
