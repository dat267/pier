package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Tests for api/bedrock-converse-stream.ts (message conversion, request
// construction, and the streaming event fold).

func TestBedrockTextBlockUsesJavaScriptTrim(t *testing.T) {
	if block := bedrockNonBlankTextBlock("\uFEFF"); block != nil {
		t.Fatalf("BOM-only text block = %#v; want omitted", block)
	}
}

func TestBedrockModelPredicates(t *testing.T) {
	claude := &Model{ID: "anthropic.claude-sonnet-4-5-v1:0", Name: "Claude Sonnet 4.5"}
	if !IsAnthropicClaudeModel(claude) {
		t.Fatal("Claude models must be detected")
	}
	if IsAnthropicClaudeModel(&Model{ID: "amazon.nova-pro-v1:0", Name: "Nova Pro"}) {
		t.Fatal("Nova is not Claude")
	}
	// Adaptive thinking models.
	for _, id := range []string{"anthropic.claude-opus-4-6-v1", "us.anthropic.claude-sonnet-5", "anthropic.claude-fable-5"} {
		if !SupportsAdaptiveThinking(id, "") {
			t.Errorf("%s must support adaptive thinking", id)
		}
	}
	if SupportsAdaptiveThinking("anthropic.claude-sonnet-4-5-v1:0", "") {
		t.Fatal("Sonnet 4.5 is not adaptive")
	}
	// The name is checked too (inference-profile ARNs).
	if !SupportsAdaptiveThinking("arn:aws:bedrock:us-east-1:1:application-inference-profile/abc", "Claude Opus 4.8") {
		t.Fatal("the model name must be considered")
	}
	if !SupportsNativeXhighEffort(&Model{ID: "anthropic.claude-opus-4-8-v1"}) {
		t.Fatal("Opus 4.8 supports native xhigh")
	}
	if SupportsNativeXhighEffort(&Model{ID: "anthropic.claude-sonnet-4-5-v1:0"}) {
		t.Fatal("Sonnet 4.5 has no native xhigh")
	}

	// Prompt caching support matrix.
	caching := map[string]bool{
		"anthropic.claude-sonnet-4-5-v1:0":     true,
		"anthropic.claude-3-7-sonnet-20250219": true,
		"anthropic.claude-3-5-haiku-20241022":  true,
		"anthropic.claude-fable-5":             true,
		"amazon.nova-pro-v1:0":                 false,
	}
	for id, want := range caching {
		if got := SupportsBedrockPromptCaching(&Model{ID: id}, nil); got != want {
			t.Errorf("SupportsBedrockPromptCaching(%s) = %v, want %v", id, got, want)
		}
	}
	// The environment override enables cache points for inference profiles.
	profile := &Model{ID: "arn:aws:bedrock:us-east-1:1:application-inference-profile/abc"}
	if SupportsBedrockPromptCaching(profile, ProviderEnv{"AWS_BEDROCK_FORCE_CACHE": "1"}) != true {
		t.Fatal("AWS_BEDROCK_FORCE_CACHE must enable cache points")
	}
}

func TestBedrockThinkingFields(t *testing.T) {
	model := &Model{ID: "anthropic.claude-sonnet-4-5-v1:0", Name: "Claude Sonnet 4.5", Reasoning: true}
	options := &BedrockOptions{Reasoning: ThinkHigh}
	fields := BuildBedrockAdditionalModelRequestFields(model, options)
	thinking, _ := fields["thinking"].(map[string]any)
	if thinking["type"] != "enabled" || thinking["budget_tokens"] != 16384 || thinking["display"] != "summarized" {
		t.Fatalf("thinking = %#v", thinking)
	}
	// Custom budgets apply to token-based levels; xhigh/max clamp to high.
	options.ThinkingBudgets = &ThinkingBudgets{High: new(4096)}
	fields = BuildBedrockAdditionalModelRequestFields(model, options)
	thinking, _ = fields["thinking"].(map[string]any)
	if thinking["budget_tokens"] != 4096 {
		t.Fatalf("thinking = %#v", thinking)
	}
	options.Reasoning = ThinkMax
	fields = BuildBedrockAdditionalModelRequestFields(model, options)
	thinking, _ = fields["thinking"].(map[string]any)
	if thinking["budget_tokens"] != 4096 {
		t.Fatalf("xhigh/max must clamp to the high budget: %#v", thinking)
	}
	// Interleaved thinking adds the Anthropic beta.
	beta, _ := fields["anthropic_beta"].([]any)
	if len(beta) != 1 || beta[0] != "interleaved-thinking-2025-05-14" {
		t.Fatalf("beta = %#v", fields["anthropic_beta"])
	}
	options.InterleavedThinking = new(false)
	fields = BuildBedrockAdditionalModelRequestFields(model, options)
	if fields["anthropic_beta"] != nil {
		t.Fatalf("interleaved thinking was disabled: %#v", fields["anthropic_beta"])
	}

	// Adaptive models use effort instead of a budget.
	adaptive := &Model{ID: "anthropic.claude-opus-4-6-v1", Name: "Claude Opus 4.6", Reasoning: true}
	fields = BuildBedrockAdditionalModelRequestFields(adaptive, &BedrockOptions{Reasoning: ThinkMedium})
	thinking, _ = fields["thinking"].(map[string]any)
	if thinking["type"] != "adaptive" || thinking["budget_tokens"] != nil {
		t.Fatalf("thinking = %#v", thinking)
	}
	config, _ := fields["output_config"].(map[string]any)
	if config["effort"] != "medium" {
		t.Fatalf("output_config = %#v", config)
	}
	// GovCloud omits the display field.
	fields = BuildBedrockAdditionalModelRequestFields(adaptive, &BedrockOptions{
		Env: ProviderEnv{"AWS_REGION": "us-gov-west-1"}, Reasoning: ThinkHigh})
	thinking, _ = fields["thinking"].(map[string]any)
	if _, hasDisplay := thinking["display"]; hasDisplay {
		t.Fatalf("GovCloud must omit display: %#v", thinking)
	}
	// Opus 4.7 binds replayed thinking blocks so stale ones are dropped, and
	// sends the binding-controls beta; Opus 4.6 rejects both and GovCloud skips
	// them.
	bindingModel := &Model{ID: "anthropic.claude-opus-4-7-v1:0", Name: "Claude Opus 4.7", Reasoning: true}
	fields = BuildBedrockAdditionalModelRequestFields(bindingModel, &BedrockOptions{Reasoning: ThinkHigh})
	thinking, _ = fields["thinking"].(map[string]any)
	binding, _ := thinking["block_binding"].(map[string]any)
	if binding["prefix_mismatch_behavior"] != "drop_block" {
		t.Fatalf("block_binding = %#v", thinking["block_binding"])
	}
	beta, _ = fields["anthropic_beta"].([]any)
	if len(beta) != 1 || beta[0] != ThinkingBindingControlsBeta {
		t.Fatalf("beta = %#v", fields["anthropic_beta"])
	}
	if fields := BuildBedrockAdditionalModelRequestFields(adaptive, &BedrockOptions{Reasoning: ThinkHigh}); fields["anthropic_beta"] != nil {
		t.Fatalf("opus-4-6 must not send block binding: %#v", fields)
	}
	fields = BuildBedrockAdditionalModelRequestFields(bindingModel, &BedrockOptions{
		Env: ProviderEnv{"AWS_REGION": "us-gov-west-1"}, Reasoning: ThinkHigh})
	if fields["anthropic_beta"] != nil {
		t.Fatalf("GovCloud must skip block binding: %#v", fields)
	}

	// Unsupported non-Claude models and missing reasoning produce no fields.
	if fields := BuildBedrockAdditionalModelRequestFields(&Model{ID: "amazon.nova-pro-v1:0", Reasoning: true}, &BedrockOptions{Reasoning: ThinkHigh}); fields != nil {
		t.Fatalf("fields = %#v", fields)
	}
	if fields := BuildBedrockAdditionalModelRequestFields(model, &BedrockOptions{}); fields != nil {
		t.Fatalf("fields = %#v", fields)
	}
}

func TestBedrockOpenAIReasoningFields(t *testing.T) {
	openAILevels := []struct {
		level ThinkingLevel
		want  string
	}{
		{ThinkMinimal, "low"},
		{ThinkLow, "low"},
		{ThinkMedium, "medium"},
		{ThinkHigh, "high"},
		{ThinkXHigh, "xhigh"},
		{ThinkMax, "max"},
	}
	for _, id := range []string{"global.openai.gpt-6-sol", "global.openai.gpt-5.6-sol"} {
		model := &Model{ID: id, Reasoning: true}
		for _, testCase := range openAILevels {
			fields := BuildBedrockAdditionalModelRequestFields(model, &BedrockOptions{Reasoning: testCase.level})
			reasoning, _ := fields["reasoning"].(map[string]any)
			if len(fields) != 1 || reasoning["effort"] != testCase.want {
				t.Errorf("%s at %s: fields = %#v; want reasoning.effort %q", id, testCase.level, fields, testCase.want)
			}
		}
	}

	profile := &Model{
		ID:   "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/my-profile",
		Name: "GPT-6 Sol", Reasoning: true,
	}
	fields := BuildBedrockAdditionalModelRequestFields(profile, &BedrockOptions{Reasoning: ThinkMedium})
	reasoning, _ := fields["reasoning"].(map[string]any)
	if reasoning["effort"] != "medium" {
		t.Fatalf("name-matched fields = %#v; want reasoning.effort=medium", fields)
	}

	oss := &Model{ID: "openai.gpt-oss-120b-1:0", Reasoning: true}
	ossLevels := []struct {
		level ThinkingLevel
		want  string
	}{
		{ThinkMinimal, "low"}, {ThinkLow, "low"}, {ThinkMedium, "medium"},
		{ThinkHigh, "high"}, {ThinkXHigh, "high"}, {ThinkMax, "high"},
	}
	for _, testCase := range ossLevels {
		fields := BuildBedrockAdditionalModelRequestFields(oss, &BedrockOptions{Reasoning: testCase.level})
		if len(fields) != 1 || fields["reasoning_effort"] != testCase.want {
			t.Errorf("gpt-oss at %s: fields = %#v; want reasoning_effort %q", testCase.level, fields, testCase.want)
		}
	}

	customEffort := "custom"
	mapped := &Model{
		ID: "openai.gpt-5.6-sol", Reasoning: true,
		ThinkingLevelMap: ThinkingLevelMap{ThinkHigh: &customEffort},
	}
	fields = BuildBedrockAdditionalModelRequestFields(mapped, &BedrockOptions{Reasoning: ThinkHigh})
	reasoning, _ = fields["reasoning"].(map[string]any)
	if reasoning["effort"] != customEffort {
		t.Fatalf("model-mapped fields = %#v; want custom reasoning effort", fields)
	}
	if fields := BuildBedrockAdditionalModelRequestFields(&Model{ID: "openai.gpt-6-sol", Reasoning: true}, &BedrockOptions{}); fields != nil {
		t.Fatalf("reasoning-off fields = %#v; want nil", fields)
	}
}

func TestBedrockMessageConversion(t *testing.T) {
	model := bedrockTestModel("")

	// User text, images, and empty-content handling.
	image := ImageContent{MimeType: "image/png", Data: base64.StdEncoding.EncodeToString([]byte("png"))}
	messages, err := ConvertBedrockMessages(TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
		&UserMessage{Content: StringOrBlocks{Text: "   "}, Timestamp: 2},
		&UserMessage{Content: StringOrBlocks{Blocks: ContentList{image}}, Timestamp: 3},
	}}, model, CacheRetentionNone, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 3 {
		t.Fatalf("messages = %#v", messages)
	}
	first, _ := messages[0].(map[string]any)
	content, _ := first["content"].([]any)
	if first["role"] != "user" || len(content) != 1 {
		t.Fatalf("first = %#v", first)
	}
	// Blank text becomes the placeholder.
	second, _ := messages[1].(map[string]any)
	secondContent, _ := second["content"].([]any)
	if block, _ := secondContent[0].(map[string]any); block["text"] != "<empty>" {
		t.Fatalf("second = %#v", second)
	}
	// Images convert to the source/format shape.
	third, _ := messages[2].(map[string]any)
	imageContent, _ := third["content"].([]any)
	imageBlock, _ := imageContent[0].(map[string]any)
	source, _ := imageBlock["image"].(map[string]any)
	if source["format"] != "png" {
		t.Fatalf("image = %#v", imageBlock)
	}
	bytesValue, _ := source["source"].(map[string]any)["bytes"].([]byte)
	if string(bytesValue) != "png" {
		t.Fatalf("image bytes = %#v", bytesValue)
	}

	// Assistant text/tool-call/thinking, including redacted replay. The
	// assistant message must belong to the target model for signatures to
	// survive the shared transcript transform.
	signature := base64.StdEncoding.EncodeToString([]byte("sig-bytes"))
	assistantMessage := &AssistantMessage{
		Provider: model.Provider, API: model.API, Model: model.ID,
		Content: ContentList{
			TextContent{Text: "answer"},
			ThinkingContent{Thinking: "reasoning", ThinkingSignature: &signature},
			ThinkingContent{Thinking: "[Reasoning redacted]", Redacted: true, ThinkingSignature: &signature},
			ThinkingContent{Thinking: "   "},
			ToolCall{ID: "call-1", Name: "read", Arguments: json.RawMessage(`{"path":"a"}`)},
		},
	}
	messages, err = ConvertBedrockMessages(TranscriptContext{Messages: []Message{
		assistantMessage,
		// A matching tool result avoids the synthetic orphan result.
		&ToolResultMessage{ToolCallID: "call-1", ToolName: "read", Content: UserContentList{TextContent{Text: "done"}}},
		// An empty assistant message is skipped.
		&AssistantMessage{Provider: model.Provider, API: model.API, Model: model.ID},
	}}, model, CacheRetentionNone, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %#v", messages)
	}
	assistant, _ := messages[0].(map[string]any)
	blocks, _ := assistant["content"].([]any)
	if assistant["role"] != "assistant" || len(blocks) != 4 {
		t.Fatalf("assistant = %#v", assistant)
	}
	// The blank thinking block is dropped: text, signed thinking, redacted
	// reasoning, tool call.
	thinkingBlock, _ := blocks[1].(map[string]any)
	reasoningContent, _ := thinkingBlock["reasoningContent"].(map[string]any)
	reasoningText, _ := reasoningContent["reasoningText"].(map[string]any)
	if reasoningText["text"] != "reasoning" || reasoningText["signature"] != signature {
		t.Fatalf("thinking = %#v", thinkingBlock)
	}
	redactedBlock, _ := blocks[2].(map[string]any)
	redactedContent, _ := redactedBlock["reasoningContent"].(map[string]any)
	if string(redactedContent["redactedContent"].([]byte)) != "sig-bytes" {
		t.Fatalf("redacted = %#v", redactedBlock)
	}
	toolUseBlock, _ := blocks[3].(map[string]any)
	toolUse, _ := toolUseBlock["toolUse"].(map[string]any)
	if toolUse["toolUseId"] != "call-1" || toolUse["name"] != "read" {
		t.Fatalf("toolUse = %#v", toolUse)
	}

	// An assistant message from a different model has its thinking (signed and
	// redacted) dropped (the shared transcript transform, v1.4.0), and an
	// orphaned tool call gains a synthetic error result.
	foreign := &AssistantMessage{
		Provider: "anthropic", API: APIAnthropicMessages, Model: "claude-other",
		Content: ContentList{
			ThinkingContent{Thinking: "foreign reasoning", ThinkingSignature: &signature},
			ThinkingContent{Thinking: "[Reasoning redacted]", Redacted: true, ThinkingSignature: &signature},
			ToolCall{ID: "call-foreign", Name: "read", Arguments: json.RawMessage(`{}`)},
		},
	}
	messages, err = ConvertBedrockMessages(TranscriptContext{Messages: []Message{foreign}}, model, CacheRetentionNone, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %#v", messages)
	}
	assistant, _ = messages[0].(map[string]any)
	blocks, _ = assistant["content"].([]any)
	if len(blocks) != 1 {
		t.Fatalf("blocks = %#v", blocks)
	}
	if block, _ := blocks[0].(map[string]any); block["toolUse"] == nil {
		t.Fatalf("cross-model thinking was not dropped: %#v", blocks)
	}
	synthetic, _ := messages[1].(map[string]any)
	toolResults, _ := synthetic["content"].([]any)
	syntheticResult, _ := toolResults[0].(map[string]any)["toolResult"].(map[string]any)
	if synthetic["role"] != "user" || syntheticResult["status"] != "error" {
		t.Fatalf("synthetic = %#v", synthetic)
	}

	// A non-Claude model omits the signature.
	nova := &Model{ID: "amazon.nova-pro-v1:0", Name: "Nova Pro"}
	messages, err = ConvertBedrockMessages(TranscriptContext{Messages: []Message{
		&AssistantMessage{
			Provider: nova.Provider, API: nova.API, Model: nova.ID,
			Content: ContentList{ThinkingContent{Thinking: "reasoning", ThinkingSignature: &signature}},
		},
	}}, nova, CacheRetentionNone, nil)
	if err != nil {
		t.Fatal(err)
	}
	assistant, _ = messages[0].(map[string]any)
	blocks, _ = assistant["content"].([]any)
	thinkingBlock, _ = blocks[0].(map[string]any)
	reasoningContent, _ = thinkingBlock["reasoningContent"].(map[string]any)
	reasoningText, _ = reasoningContent["reasoningText"].(map[string]any)
	if _, hasSignature := reasoningText["signature"]; hasSignature {
		t.Fatalf("non-Claude models must omit the signature: %#v", reasoningText)
	}

	// A missing signature falls back to a plain text block for Claude (same model).
	messages, err = ConvertBedrockMessages(TranscriptContext{Messages: []Message{
		&AssistantMessage{
			Provider: model.Provider, API: model.API, Model: model.ID,
			Content: ContentList{ThinkingContent{Thinking: "reasoning"}},
		},
	}}, model, CacheRetentionNone, nil)
	if err != nil {
		t.Fatal(err)
	}
	assistant, _ = messages[0].(map[string]any)
	blocks, _ = assistant["content"].([]any)
	if block, _ := blocks[0].(map[string]any); block["text"] != "reasoning" {
		t.Fatalf("blocks = %#v", blocks)
	}

	// Consecutive tool results collapse into one user message.
	messages, err = ConvertBedrockMessages(TranscriptContext{Messages: []Message{
		&ToolResultMessage{ToolCallID: "c1", ToolName: "read", Content: UserContentList{TextContent{Text: "one"}}},
		&ToolResultMessage{ToolCallID: "c2", ToolName: "read", Content: UserContentList{TextContent{Text: "two"}}, IsError: true},
		&ToolResultMessage{ToolCallID: "c3", ToolName: "read", Content: UserContentList{}},
	}}, model, CacheRetentionNone, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 {
		t.Fatalf("messages = %#v", messages)
	}
	combined, _ := messages[0].(map[string]any)
	combinedResults, _ := combined["content"].([]any)
	if combined["role"] != "user" || len(combinedResults) != 3 {
		t.Fatalf("combined = %#v", combined)
	}
	firstResult, _ := combinedResults[0].(map[string]any)["toolResult"].(map[string]any)
	if firstResult["toolUseId"] != "c1" || firstResult["status"] != "success" {
		t.Fatalf("first = %#v", firstResult)
	}
	secondResult, _ := combinedResults[1].(map[string]any)["toolResult"].(map[string]any)
	if secondResult["status"] != "error" {
		t.Fatalf("second = %#v", secondResult)
	}
	// Empty tool content becomes the placeholder.
	thirdRaw, _ := combinedResults[2].(map[string]any)
	thirdResult, _ := thirdRaw["toolResult"].(map[string]any)
	emptyToolContent, _ := thirdResult["content"].([]any)
	if block, _ := emptyToolContent[0].(map[string]any); block["text"] != "<empty>" {
		t.Fatalf("third = %#v", thirdResult)
	}
}

func TestBedrockCachePoints(t *testing.T) {
	model := bedrockTestModel("")
	// A cache point is appended to the system prompt and the last user message.
	system := BuildBedrockSystemPrompt("be helpful", model, CacheRetentionShort, nil)
	if len(system) != 2 {
		t.Fatalf("system = %#v", system)
	}
	if point, _ := system[1].(map[string]any)["cachePoint"].(map[string]any); point["type"] != "default" {
		t.Fatalf("system = %#v", system)
	}
	// Long retention adds the 1h TTL.
	system = BuildBedrockSystemPrompt("be helpful", model, CacheRetentionLong, nil)
	point, _ := system[1].(map[string]any)["cachePoint"].(map[string]any)
	if point["ttl"] != "1h" {
		t.Fatalf("system = %#v", system)
	}
	// Retention "none" adds nothing, and no prompt means no blocks.
	if system := BuildBedrockSystemPrompt("be helpful", model, CacheRetentionNone, nil); len(system) != 1 {
		t.Fatalf("system = %#v", system)
	}
	if system := BuildBedrockSystemPrompt("", model, CacheRetentionShort, nil); system != nil {
		t.Fatalf("system = %#v", system)
	}

	messages, err := ConvertBedrockMessages(TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, model, CacheRetentionShort, nil)
	if err != nil {
		t.Fatal(err)
	}
	last, _ := messages[len(messages)-1].(map[string]any)
	content, _ := last["content"].([]any)
	if _, ok := content[len(content)-1].(map[string]any)["cachePoint"]; !ok {
		t.Fatalf("content = %#v", content)
	}
}

func TestBedrockToolConfigConversion(t *testing.T) {
	tool := Tool{Name: "read", Description: "Read a file", Parameters: json.RawMessage(`{"type":"object"}`)}
	convert := func(tools []Tool, choice, name string) map[string]any {
		t.Helper()
		config, _, err := convertBedrockToolConfigWithPreferred(tools, choice, name, false, false)
		if err != nil {
			t.Fatal(err)
		}
		return config
	}
	// toolChoice "none" disables the config entirely, as does an empty tool list.
	if config := convert([]Tool{tool}, "none", ""); config != nil {
		t.Fatalf("config = %#v", config)
	}
	if config := convert(nil, "auto", ""); config != nil {
		t.Fatalf("config = %#v", config)
	}
	config := convert([]Tool{tool}, "auto", "")
	tools, _ := config["tools"].([]any)
	spec, _ := tools[0].(map[string]any)["toolSpec"].(map[string]any)
	if spec["name"] != "read" || spec["inputSchema"] == nil {
		t.Fatalf("spec = %#v", spec)
	}
	choice, _ := config["toolChoice"].(map[string]any)
	if _, ok := choice["auto"]; !ok {
		t.Fatalf("choice = %#v", choice)
	}
	// A forced tool choice names the tool.
	config = convert([]Tool{tool}, "tool", "read")
	choice, _ = config["toolChoice"].(map[string]any)
	forced, _ := choice["tool"].(map[string]any)
	if forced["name"] != "read" {
		t.Fatalf("choice = %#v", config["toolChoice"])
	}
	// "any" and no choice at all.
	config = convert([]Tool{tool}, "any", "")
	choice, _ = config["toolChoice"].(map[string]any)
	if _, ok := choice["any"]; !ok {
		t.Fatalf("choice = %#v", choice)
	}
	config = convert([]Tool{tool}, "", "")
	if config["toolChoice"] != nil {
		t.Fatalf("config = %#v", config)
	}
}

// Upstream bedrock-converse-stream.ts replaces invalid ID characters per UTF-16 code unit.
func TestNormalizeBedrockToolCallIDAstral(t *testing.T) {
	if got := NormalizeBedrockToolCallID("id😀"); got != "id__" {
		t.Fatalf("astral id = %q; want id__", got)
	}
}

// Reference: pi v1.6.0 api/bedrock-converse-stream.ts isAnthropicClaudeModel
// checks the id only for "anthropic.claude" and "anthropic/claude", and checks
// "claude" in the *name* alone:
//
//	return id.includes("anthropic.claude") || id.includes("anthropic/claude") ||
//		name.includes("anthropic.claude") || name.includes("anthropic/claude") || name.includes("claude");
//
// pier folded all five tests over one value list, so it also accepted a bare
// "claude" inside the id. That widened SupportsBedrockThinkingSignature and
// SupportsBedrockPromptCaching for any Bedrock model id containing "claude"
// without the anthropic prefix, which the reference rejects.
func TestBedrockClaudeDetectionMatchesTheReferencePredicate(t *testing.T) {
	for _, tc := range []struct {
		id, name string
		want     bool
	}{
		{"anthropic.claude-sonnet-4-5", "Claude Sonnet 4.5", true},
		{"anthropic/claude-sonnet-4-5", "", true},
		{"arn:aws:bedrock:us-east-1:1:application-inference-profile/abc", "my claude proxy", true},
		// A bare "claude" in the id is not the reference's test.
		{"claude-sonnet-4-5", "Sonnet", false},
		{"claude-3-5-haiku", "", false},
		{"amazon.nova-pro-v1:0", "Nova Pro", false},
	} {
		got := IsAnthropicClaudeModel(&Model{ID: tc.id, Name: tc.name})
		if got != tc.want {
			t.Errorf("IsAnthropicClaudeModel(%q, %q) = %v, want %v", tc.id, tc.name, got, tc.want)
		}
	}
}

// TestBedrockLoginNotifiesBeforeAWSMethods pins upstream bedrockAuth.login
// (pi v1.6.0, faac5858, packages/ai/src/providers/amazon-bedrock.ts:15): the
// bearer token skips the credential notice, and every other method, including
// an unknown one before it fails, sees it once.
func TestBedrockLoginNotifiesBeforeAWSMethods(t *testing.T) {
	for _, tc := range []struct {
		method      string
		wantNotices int
		wantErr     string
		want        ApiKeyCredential
	}{
		{method: "bearer-token", want: ApiKeyCredential{Key: "answer"}},
		{method: "aws-profile", wantNotices: 1, want: ApiKeyCredential{Env: ProviderEnv{"AWS_PROFILE": "answer"}}},
		{method: "credential-chain", wantNotices: 1},
		{method: "sso", wantNotices: 1, wantErr: "Unknown Amazon Bedrock auth method: sso"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			notices := 0
			prompts := 0
			credential, err := BedrockAPIKeyAuth().Login(&AuthInteraction{
				Prompt: func(AuthPrompt) (string, error) {
					prompts++
					if prompts == 1 {
						return tc.method, nil
					}
					return "answer", nil
				},
				Notify: func(AuthEvent) { notices++ },
			})
			if notices != tc.wantNotices {
				t.Fatalf("notices = %d; want %d", notices, tc.wantNotices)
			}
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("err = %v; want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if credential.Key != tc.want.Key || credential.Env["AWS_PROFILE"] != tc.want.Env["AWS_PROFILE"] {
				t.Fatalf("credential = %#v; want %#v", credential, tc.want)
			}
		})
	}
}

// pi v1.11.0 (968e93846) providers/amazon-bedrock.ts bedrockAuth.login checks
// signal.throwIfAborted before prompting and after the method prompt, before
// notifying or prompting again.
func TestBedrockLoginAbortsBeforePromptAndNotify(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	prompts, notices := 0, 0
	_, err := BedrockAPIKeyAuth().Login(&AuthInteraction{
		Ctx: ctx,
		Prompt: func(AuthPrompt) (string, error) {
			prompts++
			return "aws-profile", nil
		},
		Notify: func(AuthEvent) { notices++ },
	})
	if !errors.Is(err, context.Canceled) || prompts != 0 || notices != 0 {
		t.Fatalf("canceled login: err=%v prompts=%d notices=%d, want Canceled with no prompt or notice", err, prompts, notices)
	}

	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	prompts, notices = 0, 0
	_, err = BedrockAPIKeyAuth().Login(&AuthInteraction{
		Ctx: ctx,
		Prompt: func(AuthPrompt) (string, error) {
			prompts++
			if prompts == 1 {
				cancel()
				return "aws-profile", nil
			}
			return "answer", nil
		},
		Notify: func(AuthEvent) { notices++ },
	})
	if !errors.Is(err, context.Canceled) || prompts != 1 || notices != 0 {
		t.Fatalf("cancel after method prompt: err=%v prompts=%d notices=%d, want Canceled with one prompt and no notice", err, prompts, notices)
	}
}

// pi v1.11.0 (968e93846) providers/amazon-bedrock.ts bedrockAuth.resolve uses
// `credential?.env?.AWS_PROFILE ?? (await env("AWS_PROFILE"))`, so a stored
// empty AWS_PROFILE short-circuits the ambient profile and does not resolve.
func TestBedrockAuthResolveStoredEmptyProfileDoesNotFallBackToAmbient(t *testing.T) {
	auth := BedrockAPIKeyAuth()
	result, err := auth.Resolve(AuthResolveInput{
		Ctx:        staticAuthContext{"AWS_PROFILE": "ambient"},
		Credential: &ApiKeyCredential{Env: ProviderEnv{"AWS_PROFILE": ""}},
	})
	if err != nil || result != nil {
		t.Fatalf("stored empty profile: result=%#v err=%v, want nil", result, err)
	}
	result, err = auth.Resolve(AuthResolveInput{
		Ctx:        staticAuthContext{"AWS_PROFILE": "ambient"},
		Credential: &ApiKeyCredential{Env: ProviderEnv{"OTHER": "kept"}},
	})
	if err != nil || result == nil || result.Source != "AWS_PROFILE" || result.Env["OTHER"] != "kept" {
		t.Fatalf("absent stored profile: result=%#v err=%v, want ambient profile with credential env", result, err)
	}
}

// pi v1.7.0 bedrock-converse-stream.ts: families other than Claude and GPT send
// the thinkingLevelMap value as a flat reasoning_effort, including for off.
func TestBedrockFlatReasoningEffortForOtherFamilies(t *testing.T) {
	high, off := "high", "none"
	model := &Model{ID: "us.moonshotai.kimi-k3", Name: "Kimi K3", Reasoning: true,
		ThinkingLevelMap: map[ThinkingLevel]*string{ThinkHigh: &high, ThinkOff: &off}}
	got := BuildBedrockAdditionalModelRequestFields(model, &BedrockOptions{Reasoning: ThinkHigh})
	if got["reasoning_effort"] != "high" {
		t.Fatalf("high = %v", got)
	}
	got = BuildBedrockAdditionalModelRequestFields(model, &BedrockOptions{})
	if got["reasoning_effort"] != "none" {
		t.Fatalf("off = %v", got)
	}
}

// Reference: pi v1.7.0 (fb0fe823),
// packages/ai/src/api/bedrock-converse-stream.ts:1443-1460 createImageBlock
// decodes the payload with base64ToBytes, which is atob(). D698: WHATWG
// forgiving-base64 skips ASCII whitespace anywhere and tolerates MISSING
// padding, so an MCP image block or a provider data URL that omits padding is
// valid there. Go's StdEncoding rejects both, so those images failed to convert.
// D698 records the decoder both this and the JWT payload now share.
func TestBedrockImagePayloadDecodesLikeAtob(t *testing.T) {
	want := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}
	for _, testCase := range []struct{ name, data string }{
		{"standard", "AQIDBAUGBwgJCgsMDQ=="},
		{"missing padding tolerated by atob", "AQIDBAUGBwgJCgsMDQ"},
		{"embedded space skipped by atob", "AQID BAUGBwgJCgsMDQ=="},
		{"embedded tab and newline", "AQID\tBAUG\nBwgJCgsMDQ=="},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			block, err := createBedrockImageBlock("image/png", testCase.data)
			if err != nil {
				t.Fatalf("createBedrockImageBlock(%q): %v", testCase.data, err)
			}
			source, ok := block["source"].(map[string]any)
			if !ok {
				t.Fatalf("no source: %#v", block)
			}
			decoded, ok := source["bytes"].([]byte)
			if !ok {
				t.Fatalf("source bytes are %T", source["bytes"])
			}
			if !slices.Equal(decoded, want) {
				t.Fatalf("decoded %v, want %v", decoded, want)
			}
		})
	}
}

// Reference: pi v1.7.0 (fb0fe823),
// packages/ai/src/api/bedrock-converse-stream.ts:1468-1475 decodeRedactedContent
// calls base64ToBytes, which is atob: WHATWG forgiving-base64 skips ASCII
// whitespace and tolerates MISSING padding. D699: an unpadded signature decodes
// there, while Go's StdEncoding rejected it and decodeBedrockRedactedContent
// answered nil, silently dropping the encrypted reasoning block from the replay.
// D699 records the shared atob decoder.
func TestBedrockRedactedContentDecodesLikeAtob(t *testing.T) {
	want := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	for _, testCase := range []struct{ name, signature string }{
		{"standard padding", "AQIDBAUGBwgJCg=="},
		{"missing padding tolerated by atob", "AQIDBAUGBwgJCg"},
		{"embedded space skipped by atob", "AQIDBAUGBwgJ Cg=="},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			signature := testCase.signature
			decoded := decodeBedrockRedactedContent(&signature)
			if !slices.Equal(decoded, want) {
				t.Fatalf("decoded %v, want %v", decoded, want)
			}
		})
	}
	// A signature that is not base64 at all is still dropped, as upstream's
	// try/catch does.
	notBase64 := "!!!not-base64!!!"
	if decoded := decodeBedrockRedactedContent(&notBase64); decoded != nil {
		t.Fatalf("a non-base64 signature decoded to %v, want nil", decoded)
	}
}

// pi v1.10.0 23b38e60d api/bedrock-converse-stream.ts:357 compares
// messageStart.role with ConversationRole.ASSISTANT, so a payload that omits
// the role is rejected. The port only rejected a non-empty role that was not
// "assistant", so an absent role was accepted.
func TestBedrockMessageStartRequiresAssistantRole(t *testing.T) {
	stream := NewAssistantMessageEventStream()
	for _, payload := range []string{`{}`, `{"role":"user"}`, `{"role":null}`} {
		output := &AssistantMessage{}
		var blocks []*bedrockBlock
		if err := applyBedrockConverseEvent("messageStart", []byte(payload), &Model{}, output, stream, &blocks); err == nil {
			t.Fatalf("%s: messageStart without the assistant role was accepted", payload)
		}
	}
	output := &AssistantMessage{}
	var blocks []*bedrockBlock
	if err := applyBedrockConverseEvent("messageStart", []byte(`{"role":"assistant"}`), &Model{}, output, stream, &blocks); err != nil {
		t.Fatalf("assistant role: %v", err)
	}
}

// D545 in the Bedrock bearer-token login: the reference returns
// `{type:"api_key", key}` from the prompted token, so an empty token still
// persists `"key":""`.
//
// Reference: pi v1.10.0 (23b38e60d) providers/amazon-bedrock.ts login.
func TestBedrockBearerTokenLoginKeepsAnEmptyKeyMember(t *testing.T) {
	credential, err := BedrockAPIKeyAuth().Login(&AuthInteraction{
		Ctx: context.Background(),
		Prompt: func(prompt AuthPrompt) (string, error) {
			if prompt.Type == AuthPromptSelect {
				return "bearer-token", nil
			}
			return "", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := MarshalJSON(&Credential{Type: CredentialAPIKey, APIKey: credential})
	if err != nil {
		t.Fatal(err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatal(err)
	}
	key, ok := members["key"]
	if !ok {
		t.Fatalf("stored credential dropped the key member: %s", encoded)
	}
	if string(key) != `""` {
		t.Fatalf("key = %s, want an empty string", key)
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts
// convertMessages calls convertToolResultContent, whose createImageBlock throws
// on an unknown image MIME type or invalid base64. The port swallowed that error
// and sent the <empty> placeholder instead of failing before HTTP.
func TestBedrockToolResultImageErrorsFailConversion(t *testing.T) {
	model := &Model{ID: "anthropic.claude-sonnet-4-5-v1:0", Name: "Claude", Input: []string{"text", "image"}}
	for _, testCase := range []struct {
		mime, data, want string
	}{
		{"image/bmp", "AAAA", "Unknown image type: image/bmp"},
		{"image/png", "!!!", "Invalid base64 image data for image/png"},
	} {
		_, err := ConvertBedrockMessages(TranscriptContext{Messages: []Message{
			&ToolResultMessage{
				ToolCallID: "call-1", ToolName: "read",
				Content: UserContentList{ImageContent{MimeType: testCase.mime, Data: testCase.data}},
			},
		}}, model, CacheRetentionNone, nil)
		if err == nil || err.Error() != testCase.want {
			t.Errorf("mime %s data %q: err = %v, want %q", testCase.mime, testCase.data, err, testCase.want)
		}
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts:
// optionsProfile is only options.profile or options.env.AWS_PROFILE (scoped),
// so ambient AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY still win over an ambient
// AWS_PROFILE. The port promoted the ambient profile into optionsProfile and
// dropped the env credentials.
func TestBedrockAmbientProfileDoesNotDisplaceEnvCredentials(t *testing.T) {
	t.Setenv("AWS_PROFILE", "ambient")
	t.Setenv("AWS_ACCESS_KEY_ID", "ENVKEY")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "ENVSECRET")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "missing-config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "missing-credentials"))

	frames := [][]byte{bedrockEventFrame("messageStart", map[string]any{"role": "assistant"})}
	var captured http.Request
	server := bedrockTestServer(t, frames, &captured, nil)
	stream := StreamBedrockConverse(bedrockTestModel(server.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{Env: ProviderEnv{}})
	_, _ = stream.Result(context.Background())
	authorization := captured.Header.Get("Authorization")
	if !strings.Contains(authorization, "Credential=ENVKEY/") {
		t.Fatalf("authorization = %q; want the ambient env access key ENVKEY", authorization)
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts:
// hasAmbientConfiguredProfile is getProviderEnvValue("AWS_PROFILE") with no
// scoped env, so a scoped credential profile does not suppress an explicit
// standard endpoint. Its endpoint region therefore wins over the profile's
// configured region.
func TestBedrockScopedProfileDoesNotSuppressStandardEndpoint(t *testing.T) {
	for _, name := range []string{"AWS_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION"} {
		t.Setenv(name, "")
	}
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config")
	credentialsPath := filepath.Join(dir, "credentials")
	if err := os.WriteFile(configPath, []byte("[profile work]\nregion = eu-west-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialsPath, []byte("[work]\naws_access_key_id = PROFILEKEY\naws_secret_access_key = SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	var requestHost, authorization string
	body := bytes.Join([][]byte{
		bedrockEventFrame("messageStart", map[string]any{"role": "assistant"}),
		bedrockEventFrame("messageStop", map[string]any{"stopReason": "end_turn"}),
	}, nil)
	http.DefaultTransport = providerTimeoutTransport(func(request *http.Request) (*http.Response, error) {
		requestHost = request.URL.Host
		authorization = request.Header.Get("Authorization")
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header: http.Header{
				"Content-Type":     {"application/vnd.amazon.eventstream"},
				"X-Amzn-Requestid": {"req-1"},
			},
			Body:    io.NopCloser(bytes.NewReader(body)),
			Request: request,
		}, nil
	})
	model := bedrockTestModel("https://bedrock-runtime.us-west-2.amazonaws.com")
	stream := StreamBedrockConverse(model, TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{Env: ProviderEnv{
		"AWS_PROFILE": "work", "AWS_CONFIG_FILE": configPath, "AWS_SHARED_CREDENTIALS_FILE": credentialsPath,
	}})
	if _, err := stream.Result(context.Background()); err != nil {
		t.Fatal(err)
	}
	if requestHost != "bedrock-runtime.us-west-2.amazonaws.com" {
		t.Fatalf("host = %q; want the standard endpoint region", requestHost)
	}
	if !strings.Contains(authorization, "Credential=PROFILEKEY/") ||
		!strings.Contains(authorization, "/us-west-2/bedrock/aws4_request") {
		t.Fatalf("authorization = %q; want scoped profile key signed for the endpoint region", authorization)
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts calls
// options.onProviderStreamEvent for every SDK stream item before the modeled
// exception branches, so a throttling exception item { throttlingException } is
// forwarded before the stream fails. The port only forwarded :event-type events
// and skipped :message-type exception frames.
func TestBedrockProviderStreamEventForwardsExceptionItems(t *testing.T) {
	frames := [][]byte{
		bedrockEventFrame("messageStart", map[string]any{"role": "assistant"}),
		buildAWSEventStreamMessage(nil, map[string]any{
			":message-type":   "exception",
			":exception-type": "throttlingException",
			":content-type":   "application/json",
		}, []byte(`{"message":"rate exceeded"}`)),
	}
	server := bedrockTestServer(t, frames, nil, nil)
	var received []json.RawMessage
	stream := StreamBedrockConverse(bedrockTestModel(server.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{
		BearerToken: "token",
		OnProviderStreamEvent: func(data json.RawMessage, _ *Model) {
			received = append(received, append(json.RawMessage(nil), data...))
		},
	})
	message, _ := stream.Result(context.Background())
	if message.StopReason != StopError {
		t.Fatalf("stopReason = %q, want error", message.StopReason)
	}
	if len(received) != len(frames) {
		t.Fatalf("provider events = %d, want %d: %s", len(received), len(frames), received)
	}
	var exception map[string]json.RawMessage
	if err := json.Unmarshal(received[1], &exception); err != nil {
		t.Fatalf("exception event = %s: %v", received[1], err)
	}
	if _, ok := exception["throttlingException"]; !ok {
		t.Fatalf("exception event = %s, want the throttlingException member", received[1])
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts
// handleContentBlockDelta creates a thinking block with thinkingSignature: "",
// so a streamed thinking block without a signature serializes that member as
// the empty string. The port emitted a nil pointer and dropped the member.
func TestBedrockStreamedThinkingWithoutSignatureKeepsEmptySignature(t *testing.T) {
	frames := [][]byte{
		bedrockEventFrame("messageStart", map[string]any{"role": "assistant"}),
		bedrockEventFrame("contentBlockDelta", map[string]any{
			"contentBlockIndex": 0, "delta": map[string]any{"reasoningContent": map[string]any{"text": "think"}},
		}),
		bedrockEventFrame("contentBlockStop", map[string]any{"contentBlockIndex": 0}),
		bedrockEventFrame("messageStop", map[string]any{"stopReason": "end_turn"}),
	}
	server := bedrockTestServer(t, frames, nil, nil)
	stream := StreamBedrockConverse(bedrockTestModel(server.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{BearerToken: "token"})
	message, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopStop || len(message.Content) != 1 {
		t.Fatalf("message = %+v", message)
	}
	thinking, ok := message.Content[0].(ThinkingContent)
	if !ok || thinking.ThinkingSignature == nil || *thinking.ThinkingSignature != "" {
		t.Fatalf("thinking = %+v; want a present empty thinkingSignature", message.Content[0])
	}
	encoded, err := MarshalJSON(thinking)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"thinkingSignature":""`) {
		t.Fatalf("thinking JSON = %s, want the empty thinkingSignature member", encoded)
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts pushes
// a start event only inside the messageStart branch. The port also pushed one
// as soon as the HTTP response arrived, so the stream emitted two start events.
func TestBedrockStreamEmitsOneStartEvent(t *testing.T) {
	frames := [][]byte{
		bedrockEventFrame("messageStart", map[string]any{"role": "assistant"}),
		bedrockEventFrame("messageStop", map[string]any{"stopReason": "end_turn"}),
	}
	server := bedrockTestServer(t, frames, nil, nil)
	stream := StreamBedrockConverse(bedrockTestModel(server.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{BearerToken: "token"})
	starts := 0
	for {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		if event.Type == EventStart {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("start events = %d, want 1", starts)
	}
}

// Reference: pi v1.11.0 968e93846 @smithy/core HttpBindingProtocol
// deserializeResponse treats response.statusCode >= 300 as an HTTP error before
// any stream deserialization. The raw Go adapter only rejected >= 400, so a
// 300/304 response was handed to the event-stream reader instead of reporting
// the Bedrock failure.
func TestBedrockHTTPStatusRequiresBelow300(t *testing.T) {
	stubBedrockRetryHooks(t)
	for _, testCase := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"300 with message", 300, `{"message":"choose another"}`, "Unknown: choose another"},
		{"304 without body", 304, ``, "Unknown: UnknownError"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.WriteHeader(testCase.status)
				_, _ = writer.Write([]byte(testCase.body))
			}))
			defer server.Close()
			stream := StreamBedrockConverse(bedrockTestModel(server.URL), TranscriptContext{Messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
			}}, &BedrockOptions{BearerToken: "token"})
			message, _ := stream.Result(context.Background())
			if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != testCase.want {
				t.Fatalf("message = stop %q error %v, want error %q", message.StopReason, message.ErrorMessage, testCase.want)
			}
		})
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts
// attaches addResponseHeadersMiddleware at the deserialize step, which calls
// onResponse for failed HTTP responses before the SDK throws; the probe against
// a 500 endpoint reported onResponse. The port only called reportResponse after
// a successful status, so failed responses never reached the hook.
func TestBedrockOnResponseReportsFailedHTTPResponses(t *testing.T) {
	stubBedrockRetryHooks(t)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("x-amzn-requestid", "req-500")
		writer.WriteHeader(http.StatusInternalServerError)
		_, _ = writer.Write([]byte(`{"message":"boom"}`))
	}))
	defer server.Close()
	var statuses []int
	stream := StreamBedrockConverse(bedrockTestModel(server.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{
		BearerToken: "token",
		OnResponse: func(response ProviderResponse, _ *Model) {
			statuses = append(statuses, response.Status)
		},
	})
	message, _ := stream.Result(context.Background())
	if message.StopReason != StopError {
		t.Fatalf("message = %+v", message)
	}
	if !slices.Equal(statuses, []int{http.StatusInternalServerError, http.StatusInternalServerError, http.StatusInternalServerError}) {
		t.Fatalf("onResponse statuses = %v, want three 500 reports", statuses)
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts
// buildAdditionalModelRequestFields handles the Anthropic Claude branch before
// the OpenAI GPT branches, so a Claude model whose name also contains "gpt-"
// still gets Claude thinking fields rather than OpenAI reasoning fields.
func TestBedrockClaudeBranchWinsOverGPTSubstring(t *testing.T) {
	model := &Model{ID: "anthropic.claude-gpt-5", Name: "Claude GPT", Reasoning: true}
	fields := BuildBedrockAdditionalModelRequestFields(model, &BedrockOptions{Reasoning: ThinkHigh})
	if _, ok := fields["thinking"]; !ok {
		t.Fatalf("fields = %#v; want Claude thinking fields", fields)
	}
	if _, ok := fields["reasoning"]; ok {
		t.Fatalf("fields = %#v; got OpenAI reasoning fields for a Claude model", fields)
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts
// convertMessages checks `redactedContent?.length` before replaying a
// redacted thinking block. atob accepts a whitespace-only signature and
// returns an empty byte array, so the block is omitted rather than sent with
// an empty redactedContent payload.
func TestBedrockRedactedReplayRequiresDecodedBytes(t *testing.T) {
	model := bedrockTestModel("http://localhost")
	signature := " "
	messages, err := ConvertBedrockMessages(TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
		&AssistantMessage{
			Provider: model.Provider, API: model.API, Model: model.ID,
			Content: ContentList{ThinkingContent{
				Thinking: "[Reasoning redacted]", Redacted: true, ThinkingSignature: &signature,
			}},
		},
	}}, model, CacheRetentionNone, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 {
		t.Fatalf("messages = %#v, want only the user message", messages)
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts and
// @aws-sdk/client-bedrock-runtime: the REST-JSON error deserializer keeps a
// truthy JSON message value as it is, and formatBedrockError's template string
// coerces it with JavaScript String(). A falsy top-level message falls back to
// "UnknownError", while an array is truthy and joins its elements (null becomes
// an empty field) and an object coerces to "[object Object]".
func TestBedrockHTTPErrorMessageStringification(t *testing.T) {
	headers := http.Header{"X-Amzn-Errortype": []string{"ValidationException"}}
	for _, testCase := range []struct {
		body, want string
	}{
		{`{"message":[null,1]}`, ",1"},
		{`{"message":[1,null]}`, "1,"},
		{`{"message":[null]}`, ""},
		{`{"message":[]}`, ""},
		{`{"message":[false,0,"",[null],{"a":1}]}`, "false,0,,,[object Object]"},
		{`{"message":[1,[2,null],{"a":1},true,"x"]}`, "1,2,,[object Object],true,x"},
		{`{"message":{}}`, "[object Object]"},
		{`{"message":""}`, "UnknownError"},
		{`{"message":0}`, "UnknownError"},
		{`{"message":false}`, "UnknownError"},
		{`{"message":null}`, "UnknownError"},
	} {
		err := bedrockHTTPError(http.StatusBadRequest, headers, []byte(testCase.body))
		providerErr, ok := err.(*ProviderError)
		if !ok {
			t.Fatalf("%s: error = %T, want *ProviderError", testCase.body, err)
		}
		if providerErr.Message != testCase.want {
			t.Errorf("%s: message = %q, want %q", testCase.body, providerErr.Message, testCase.want)
		}
	}
}
