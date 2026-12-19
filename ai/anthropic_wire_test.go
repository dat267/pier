package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// Request-construction tests keyed to upstream's buildParams behavior
// (api/anthropic-messages.ts). Each expectation cites the upstream source
// path it verifies.

func TestBuildParamsBasicShape(t *testing.T) {
	model := testAnthropicModel()
	params := build(t, model, []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}, nil)

	if params.Model != "claude-opus-4-5" || !params.Stream || params.MaxTokens != 64000 {
		t.Fatalf("params = %+v", params)
	}
	if len(params.Messages) != 1 || params.Messages[0].Role != "user" {
		t.Fatalf("messages = %+v", params.Messages)
	}
	// No system prompt → no system param (upstream omits it).
	if params.System != nil {
		t.Fatalf("system = %s; want nil", params.System)
	}
	// No thinking without options (reasoning model, thinking not requested).
	if params.Thinking != nil {
		t.Fatalf("thinking = %+v; want nil", params.Thinking)
	}
}

func TestBuildParamsThinkingBudgetAndDisabled(t *testing.T) {
	model := testAnthropicModel()

	// Budget-based thinking.
	budget := 2048
	params := build(t, model, nil, &AnthropicOptions{ThinkingEnabled: new(true), ThinkingBudgetTokens: &budget})
	if params.Thinking == nil || params.Thinking.Type != "enabled" || *params.Thinking.BudgetTokens != 2048 {
		t.Fatalf("thinking = %+v", params.Thinking)
	}
	if params.Thinking.Display == nil || *params.Thinking.Display != ThinkingDisplaySummarized {
		t.Fatalf("display = %+v", params.Thinking.Display)
	}
	// Interleaved thinking beta for non-adaptive reasoning models.
	found := false
	for _, b := range params.Betas {
		if b == InterleavedThinkingBeta {
			found = true
		}
	}
	if !found {
		t.Fatalf("betas = %v", params.Betas)
	}
	// Temperature suppressed while thinking.
	if params.Temperature != nil {
		t.Fatal("temperature must be omitted with thinking enabled")
	}

	// Explicit thinking off → disabled block.
	params = build(t, model, nil, &AnthropicOptions{ThinkingEnabled: new(false)})
	if params.Thinking == nil || params.Thinking.Type != "disabled" {
		t.Fatalf("thinking = %+v", params.Thinking)
	}
}

func TestBuildParamsWithoutToolsSendsNoTools(t *testing.T) {
	model := testAnthropicModel()
	params := build(t, model, []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}, &AnthropicOptions{})

	if len(params.Tools) != 0 {
		t.Fatalf("tools = %+v", params.Tools)
	}
}

func TestBuildParamsToolsWithCacheControlOnLast(t *testing.T) {
	model := testAnthropicModel()
	tool := Tool{Name: "read_file", Description: "Reads a file", Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)}
	model2 := *model
	params := build(t, &model2, []Message{
		&SystemMessage{Content: StringOrBlocks{Text: "sys"}, ToolsAdded: []Tool{tool}, Timestamp: 0},
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}, nil)

	if len(params.Tools) != 1 {
		t.Fatalf("tools = %+v", params.Tools)
	}
	wire := params.Tools[0]
	if wire.Name != "read_file" || wire.Description != "Reads a file" {
		t.Fatalf("tool = %+v", wire)
	}
	// eager_input_streaming defaults true.
	if wire.EagerInputStreaming == nil || !*wire.EagerInputStreaming {
		t.Fatal("eager_input_streaming should default true")
	}
	// strict applies only to tools declaring constrainedSampling; a plain
	// tool is sent as-is with the legacy input_schema shape.
	if wire.Strict != nil {
		t.Fatalf("strict = %+v; want unset for plain tools", wire.Strict)
	}
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(wire.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	var required []string
	json.Unmarshal(schema["required"], &required)
	if len(required) != 1 || required[0] != "path" {
		t.Fatalf("required = %v", required)
	}
	if _, ok := schema["additionalProperties"]; ok {
		t.Fatalf("additionalProperties should be untouched: %s", schema["additionalProperties"])
	}
	// Cache breakpoint lands on the last tool.
	if wire.CacheControl == nil || wire.CacheControl.Type != "ephemeral" {
		t.Fatal("cache_control should be on the last tool")
	}
	// Conversation history cache breakpoint on the last user message block.
	var msgs []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(mustMarshalJSON(params.Messages), &msgs); err != nil {
		t.Fatal(err)
	}
	last := msgs[len(msgs)-1]
	if last.Role != "user" {
		t.Fatalf("last role = %s", last.Role)
	}
	var blocks []AnthropicContentBlock
	json.Unmarshal(last.Content, &blocks)
	if blocks[len(blocks)-1].CacheControl == nil {
		t.Fatal("history cache breakpoint missing on last user block")
	}
}

func TestBuildParamsToolResultPairingAndSyntheticResults(t *testing.T) {
	model := testAnthropicModel()
	messages := []Message{
		&UserMessage{Content: StringOrBlocks{Text: "run it"}, Timestamp: 1},
		&AssistantMessage{
			Content: ContentList{ToolCall{ID: "call-1", Name: "bash", Arguments: json.RawMessage(`{"cmd":"ls"}`)}},
			API:     APIAnthropicMessages, Provider: "anthropic", Model: "claude-opus-4-5",
			StopReason: StopToolUse, Timestamp: 2,
		},
		&AssistantMessage{ // errored turn must be dropped
			Content: ContentList{TextContent{Text: "partial"}}, API: APIAnthropicMessages,
			Provider: "anthropic", Model: "claude-opus-4-5", StopReason: StopError, Timestamp: 3,
		},
		&UserMessage{Content: StringOrBlocks{Text: "go on"}, Timestamp: 4},
	}
	params := build(t, model, messages, nil)

	// transformMessages synthesizes a tool result for the orphaned call.
	var roles []string
	for _, m := range params.Messages {
		roles = append(roles, m.Role)
	}
	// user, assistant(tool_use), user(tool_result), user("go on")
	if len(roles) != 4 || roles[0] != "user" || roles[1] != "assistant" || roles[2] != "user" || roles[3] != "user" {
		t.Fatalf("roles = %v", roles)
	}
	var trBlocks []AnthropicContentBlock
	json.Unmarshal(params.Messages[2].Content, &trBlocks)
	if len(trBlocks) != 1 || trBlocks[0].Type != "tool_result" || trBlocks[0].ToolUseID != "call-1" {
		t.Fatalf("tool_result = %+v", trBlocks)
	}
	if trBlocks[0].IsError == nil || !*trBlocks[0].IsError {
		t.Fatal("synthetic result should be an error")
	}
}

// Upstream v1.4.0 #10753: a managed-effort model that cannot turn thinking off
// (thinkingLevelMap.off === null) keeps adaptive thinking instead of sending
// disabled, while one that can sends disabled and no effort markers.
func TestAnthropicManagedEffortRespectsOffSupport(t *testing.T) {
	newModel := func(off *string, hasOff bool) *Model {
		model := &Model{
			ID: "claude-opus-5", API: APIAnthropicMessages, Provider: "anthropic",
			Reasoning: true, ThinkingLevelMap: map[ThinkingLevel]*string{},
			Compat: &ModelCompat{AnthropicMessages: &AnthropicMessagesCompat{SupportsMidConvoEffort: new(true)}},
		}
		if hasOff {
			model.ThinkingLevelMap[ThinkOff] = off
		}
		return model
	}
	ctx := NormalizeContext(Context{Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}}})
	disabled := false

	// off unsupported (explicit null): adaptive thinking, not disabled.
	unsupported := newModel(nil, true)
	params, err := BuildAnthropicParams(unsupported, ctx, false, &AnthropicOptions{ThinkingEnabled: &disabled})
	if err != nil {
		t.Fatal(err)
	}
	if params.Thinking == nil || params.Thinking.Type != "adaptive" {
		t.Fatalf("unsupported off thinking = %+v", params.Thinking)
	}

	// off supported (a non-nil mapping): disabled, and no effort markers.
	off := "none"
	supported := newModel(&off, true)
	params, err = BuildAnthropicParams(supported, ctx, false, &AnthropicOptions{ThinkingEnabled: &disabled})
	if err != nil {
		t.Fatal(err)
	}
	if params.Thinking == nil || params.Thinking.Type != "disabled" {
		t.Fatalf("supported off thinking = %+v", params.Thinking)
	}
}

func TestBuildParamsErrorToolResultImagesFollowToolResults(t *testing.T) {
	// Upstream v1.4.0 #10794 (api/anthropic-messages.ts convertMessages):
	// Anthropic rejects error tool results whose content is not all text, so the
	// images follow all tool results of the turn in the same user message, and
	// the result itself carries a note. Successful results keep images in place.
	model := testAnthropicModel()
	messages := []Message{
		&UserMessage{Content: StringOrBlocks{Text: "read it"}, Timestamp: 1},
		&AssistantMessage{
			Content: ContentList{ToolCall{ID: "call-1", Name: "read", Arguments: json.RawMessage(`{"path":"a.png"}`)}},
			API:     APIAnthropicMessages, Provider: "anthropic", Model: "claude-opus-4-5",
			StopReason: StopToolUse, Timestamp: 2,
		},
		&ToolResultMessage{
			ToolCallID: "call-1", ToolName: "read", IsError: true, Timestamp: 3,
			Content: UserContentList{
				TextContent{Text: "failed"},
				ImageContent{Data: "AAAA", MimeType: "image/png"},
			},
		},
		&AssistantMessage{
			Content: ContentList{ToolCall{ID: "call-2", Name: "read", Arguments: json.RawMessage(`{"path":"b.png"}`)}},
			API:     APIAnthropicMessages, Provider: "anthropic", Model: "claude-opus-4-5",
			StopReason: StopToolUse, Timestamp: 4,
		},
		&ToolResultMessage{
			ToolCallID: "call-2", ToolName: "read", IsError: false, Timestamp: 5,
			Content: UserContentList{
				TextContent{Text: "ok"},
				ImageContent{Data: "BBBB", MimeType: "image/png"},
			},
		},
	}
	params := build(t, model, messages, nil)
	results := map[string]AnthropicContentBlock{}
	var userBlocks []AnthropicContentBlock
	for _, m := range params.Messages {
		var blocks []AnthropicContentBlock
		if err := json.Unmarshal(m.Content, &blocks); err != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == "tool_result" {
				results[b.ToolUseID] = b
				if b.ToolUseID == "call-1" && m.Role == "user" {
					userBlocks = blocks
				}
			}
		}
	}

	errResult, ok := results["call-1"]
	if !ok {
		t.Fatal("error tool_result missing")
	}
	var errContent string
	if err := json.Unmarshal(errResult.Content, &errContent); err != nil {
		t.Fatalf("error tool result content is not a text string: %s", errResult.Content)
	}
	if !strings.Contains(errContent, "failed") ||
		!strings.Contains(errContent, "(image attached after the tool results)") {
		t.Fatalf("error tool result content = %q", errContent)
	}

	// The error image follows the last tool result of the turn, under a caption
	// that names the call.
	lastToolResultIndex := -1
	for index, b := range userBlocks {
		if b.Type == "tool_result" {
			lastToolResultIndex = index
		}
	}
	var caption string
	imageAfterResults := false
	for index := lastToolResultIndex + 1; index < len(userBlocks); index++ {
		switch userBlocks[index].Type {
		case "text":
			caption = userBlocks[index].Text
		case "image":
			if userBlocks[index].Source != nil && userBlocks[index].Source.Data == "AAAA" {
				imageAfterResults = true
			}
		}
	}
	if caption != "Images from the error result of tool call call-1 (read):" {
		t.Fatalf("caption = %q", caption)
	}
	if !imageAfterResults {
		t.Fatalf("error image did not follow the tool results: %+v", userBlocks)
	}

	okResult, ok := results["call-2"]
	if !ok {
		t.Fatal("successful tool_result missing")
	}
	var okBlocks []AnthropicContentBlock
	if err := json.Unmarshal(okResult.Content, &okBlocks); err != nil {
		t.Fatalf("successful tool result content is not blocks: %s", okResult.Content)
	}
	hasImage := false
	for _, b := range okBlocks {
		if b.Type == "image" {
			hasImage = true
		}
	}
	if !hasImage {
		t.Fatalf("successful tool result lost its image: %+v", okBlocks)
	}
}

// Reference: pi v1.10.0 (23b38e60d) api/anthropic-messages.ts getCacheControl
// returns no cacheControl for cacheRetention "none", which compaction uses with
// OAuth auth. System, tool and message block paths must all stay unmarked.
func TestBuildAnthropicOAuthCompactionOmitsCacheControl(t *testing.T) {
	system := "You are a test assistant."
	params, err := BuildAnthropicParams(testAnthropicModel(), NormalizeContext(Context{
		SystemPrompt: &system,
		Tools: []Tool{{
			Name: "read_file", Description: "Reads a file",
			Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
		}},
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Blocks: ContentList{TextContent{Text: "Summarize session"}}}, Timestamp: 1}},
	}), true, &AnthropicOptions{CacheRetention: CacheRetentionNone})
	if err != nil {
		t.Fatal(err)
	}
	if len(params.Tools) == 0 {
		t.Fatal("no tools were built")
	}
	for _, tool := range params.Tools {
		if tool.CacheControl != nil {
			t.Fatalf("OAuth tool contains cache_control: %+v", tool.CacheControl)
		}
	}
	var systemBlocks []AnthropicContentBlock
	if err := json.Unmarshal(params.System, &systemBlocks); err != nil {
		t.Fatalf("system = %s: %v", params.System, err)
	}
	if len(systemBlocks) == 0 {
		t.Fatal("no system blocks were built")
	}
	checkBlocks := func(where string, blocks []AnthropicContentBlock) {
		t.Helper()
		if len(blocks) == 0 {
			t.Fatalf("%s has no content blocks", where)
		}
		for _, block := range blocks {
			if block.CacheControl != nil {
				t.Fatalf("%s block contains cache_control: %+v", where, block.CacheControl)
			}
		}
	}
	checkBlocks("OAuth system", systemBlocks)
	messagesChecked := 0
	for _, message := range params.Messages {
		var blocks []AnthropicContentBlock
		if err := json.Unmarshal(message.Content, &blocks); err != nil {
			t.Fatalf("message content = %s: %v", message.Content, err)
		}
		checkBlocks("OAuth message", blocks)
		messagesChecked++
	}
	if messagesChecked == 0 {
		t.Fatal("no messages were built")
	}
}

func TestGetCacheControlRetention(t *testing.T) {
	// Default short.
	retention, cc := GetCacheControl(testAnthropicModel(), "", nil)
	if retention != CacheRetentionShort || cc == nil || cc.TTL != nil {
		t.Fatalf("short = %s/%+v", retention, cc)
	}
	// Long with support → ttl 1h.
	retention, cc = GetCacheControl(testAnthropicModel(), CacheRetentionLong, nil)
	if retention != CacheRetentionLong || cc == nil || cc.TTL == nil || *cc.TTL != "1h" {
		t.Fatalf("long = %s/%+v", retention, cc)
	}
	// None → no marker.
	retention, cc = GetCacheControl(testAnthropicModel(), CacheRetentionNone, nil)
	if retention != CacheRetentionNone || cc != nil {
		t.Fatalf("none = %s/%+v", retention, cc)
	}
	// PI_CACHE_RETENTION=long env fallback.
	retention, _ = GetCacheControl(testAnthropicModel(), "", ProviderEnv{"PI_CACHE_RETENTION": "long"})
	if retention != CacheRetentionLong {
		t.Fatalf("env long = %s", retention)
	}
}

func TestAnthropicOAuthSystemPrompt(t *testing.T) {
	model := testAnthropicModel()
	params, err := BuildAnthropicParams(model, NormalizeContext(Context{
		SystemPrompt: new("Be helpful."),
		Messages:     []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	var system []AnthropicContentBlock
	if err := json.Unmarshal(params.System, &system); err != nil {
		t.Fatal(err)
	}
	if len(system) != 2 {
		t.Fatalf("system = %+v", system)
	}
	if system[0].Text != "You are Claude Code, Anthropic's official CLI for Claude." {
		t.Fatalf("identity = %q", system[0].Text)
	}
	if system[1].Text != "Be helpful." {
		t.Fatalf("prompt = %q", system[1].Text)
	}
	// OAuth beta headers.
	for _, beta := range []string{"claude-code-20250219", "oauth-2025-04-20"} {
		if !slices.Contains(params.Betas, beta) {
			t.Fatalf("betas = %v, want %s", params.Betas, beta)
		}
	}
}

// TestAnthropicStrictToolSchema ports anthropic-strict-tool-schema.test.ts
// (295cc72b0): strict json_schema tools send the full input schema with
// strict: true, and "prefer" tools fall back to non-strict when the schema
// uses a keyword Anthropic strict mode rejects (#9953).
func TestAnthropicStrictToolSchema(t *testing.T) {
	build := func(t *testing.T, tool Tool) AnthropicTool {
		t.Helper()
		params, err := BuildAnthropicParams(testAnthropicModel(), NormalizeContext(Context{
			Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "Use the tool"}, Timestamp: 1}},
			Tools:    []Tool{tool},
		}), false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(params.Tools) != 1 {
			t.Fatalf("tools = %+v", params.Tools)
		}
		return params.Tools[0]
	}

	t.Run("only strict tools send the full schema", func(t *testing.T) {
		legacy := build(t, Tool{
			Name: "lookup", Description: "Look up a value",
			Parameters: json.RawMessage(`{"type":"object","properties":{"value":{"type":"string"}},"required":["value"],"additionalProperties":false,"title":"LookupInput"}`),
		})
		if legacy.Strict != nil {
			t.Fatalf("legacy strict = %v", *legacy.Strict)
		}
		if len(legacy.InputSchema) == 0 || string(legacy.InputSchema) == "null" {
			t.Fatalf("legacy input_schema = %s", legacy.InputSchema)
		}

		strict := build(t, Tool{
			Name: "lookup", Description: "Look up a value",
			Parameters: json.RawMessage(`{"type":"object","properties":{"value":{"type":"string"},"optional":{"type":"number"}},"required":["value","optional"],"title":"StrictLookupInput"}`),
			ConstrainedSampling: ConstrainedSamplingValue{Set: true,
				Config: &ConstrainedSamplingConfig{Type: "json_schema", Strict: "prefer"}},
		})
		if strict.Strict == nil || !*strict.Strict {
			t.Fatalf("strict = %+v", strict.Strict)
		}
	})
	t.Run("rejected keywords fall back to non-strict", func(t *testing.T) {
		parameters := []string{
			// minimum/maximum on an integer.
			`{"type":"object","properties":{"timeoutMs":{"type":"integer","minimum":1,"maximum":300000}},"required":["timeoutMs"]}`,
			// minItems above 1.
			`{"type":"object","properties":{"options":{"type":"object","properties":{"tags":{"type":"array","items":{"type":"string"},"minItems":2}}}},"required":["options"]}`,
			// A format Anthropic strict does not accept.
			`{"type":"object","properties":{"expression":{"type":"string","format":"regex"}},"required":["expression"]}`,
		}
		for _, parameter := range parameters {
			tool := build(t, Tool{
				Name: "lookup", Description: "Look up a value", Parameters: json.RawMessage(parameter),
				ConstrainedSampling: ConstrainedSamplingValue{Set: true,
					Config: &ConstrainedSamplingConfig{Type: "json_schema", Strict: "prefer"}},
			})
			if tool.Strict != nil {
				t.Fatalf("strict = %v for %s", *tool.Strict, parameter)
			}
		}
		// Accepted keywords keep strict mode.
		supported := build(t, Tool{
			Name: "lookup", Description: "Look up a value",
			Parameters: json.RawMessage(`{"type":"object","properties":{"code":{"type":"string","minLength":1,"maxLength":1000,"pattern":"^[a-z]+$"},"url":{"type":"string","format":"uri"},"tags":{"type":"array","items":{"type":"string"},"minItems":1}},"required":["code","url","tags"]}`),
			ConstrainedSampling: ConstrainedSamplingValue{Set: true,
				Config: &ConstrainedSamplingConfig{Type: "json_schema", Strict: "prefer"}},
		})
		if supported.Strict == nil || !*supported.Strict {
			t.Fatalf("supported strict = %+v", supported.Strict)
		}
	})
}

// Upstream api/anthropic-messages.ts buildParams (v1.5.0, e3bc05e87) sends a
// fixed top-level effort of "low" with per-message effort markers, and
// convertMessages starts from an empty array, so a context whose only user
// turn has no content still sends "messages":[].
func TestBuildParamsManagedEffortTopLevelLowAndEmptyMessages(t *testing.T) {
	model := &Model{
		ID: "claude-opus-5", API: APIAnthropicMessages, Provider: "anthropic", Reasoning: true,
		Compat: &ModelCompat{AnthropicMessages: &AnthropicMessagesCompat{SupportsMidConvoEffort: new(true)}},
	}
	enabled := true
	params := build(t, model, []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
		&AnthropicOptions{ThinkingEnabled: &enabled, Effort: AnthropicEffortMax})
	if params.OutputConfig == nil || params.OutputConfig.Effort != AnthropicEffortLow {
		t.Fatalf("top-level output_config = %+v, want low", params.OutputConfig)
	}
	last := params.Messages[len(params.Messages)-1]
	if last.OutputConfig == nil || last.OutputConfig.Effort != AnthropicEffortMax {
		t.Fatalf("active marker = %+v, want max", last.OutputConfig)
	}

	plain := build(t, testAnthropicModel(), []Message{&UserMessage{Content: StringOrBlocks{Blocks: ContentList{}}, Timestamp: 1}}, nil)
	body, err := MarshalJSON(plain)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"messages":[]`) {
		t.Fatalf("payload = %s, want \"messages\":[]", body)
	}
}

// pi v1.5.2 (b4afdddf, a05e3a077) api/anthropic-messages.ts reports Claude Code
// 2.1.322 in the OAuth user-agent.
func TestAnthropicOAuthClaudeCodeVersion(t *testing.T) {
	if claudeCodeVersion != "2.1.322" {
		t.Fatalf("claudeCodeVersion = %q, want 2.1.322", claudeCodeVersion)
	}
}

// Upstream blocks temperature whenever the model's compat marks managed effort
// (supportsMidConvoEffort === true), even with thinking disabled and no effort
// markers sent: api/anthropic-messages.ts buildParams tests the compat flag, not
// whether effort messages are emitted. The port tested the marker decision, so a
// managed-effort model with thinking off carried a temperature the reference
// never sends.
func TestAnthropicManagedEffortNeverSendsTemperature(t *testing.T) {
	off := "none"
	model := &Model{
		ID: "claude-opus-5", API: APIAnthropicMessages, Provider: "anthropic",
		Reasoning: true, ContextWindow: 200000, MaxTokens: 64000,
		ThinkingLevelMap: ThinkingLevelMap{ThinkOff: &off},
		Compat: &ModelCompat{AnthropicMessages: &AnthropicMessagesCompat{
			SupportsMidConvoEffort: new(true), SupportsTemperature: new(true),
		}},
	}
	disabled := false
	temperature := 0.3
	params := build(t, model, []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}, &AnthropicOptions{
		Temperature:     &temperature,
		ThinkingEnabled: &disabled,
	})
	if params.Thinking == nil || params.Thinking.Type != "disabled" {
		t.Fatalf("thinking = %+v, want disabled", params.Thinking)
	}
	if params.Temperature != nil {
		t.Fatalf("temperature = %v, want none for a managed-effort model", *params.Temperature)
	}
}

// A system message that renders to no text and carries no tool change produces
// no wire message, and certainly no empty text block: anthropic-messages.ts
// appends the content only when it is non-empty and the message only when it has
// blocks.
func TestAnthropicEmptySystemMessageProducesNoBlocks(t *testing.T) {
	model := &Model{Provider: "anthropic", ID: "claude-sonnet-4", API: APIAnthropicMessages, BaseURL: "https://api.anthropic.com", MaxTokens: 1024}
	context := TranscriptContext{Messages: []Message{
		&SystemMessage{Content: StringOrBlocks{Text: "base"}, Timestamp: 1},
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 2},
		// A later system message with nothing to say renders empty: no text
		// block and no wire message at all.
		&SystemMessage{Content: StringOrBlocks{Text: ""}, Timestamp: 3},
		&UserMessage{Content: StringOrBlocks{Text: "again"}, Timestamp: 4},
	}}
	params, err := BuildAnthropicParams(model, context, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := MarshalJSON(params)
	if err != nil {
		t.Fatal(err)
	}
	// The whole request is pinned: an empty text block or an empty system
	// entry changes these bytes (the base prompt carries cache_control because
	// it is the leading system block).
	want := `{"model":"claude-sonnet-4","messages":[{"role":"user","content":"hi"},{"role":"user","content":[{"type":"text","text":"again","cache_control":{"type":"ephemeral"}}]}],"max_tokens":1024,"stream":true,"system":[{"type":"text","text":"base","cache_control":{"type":"ephemeral"}}]}`
	if string(encoded) != want {
		t.Fatalf("request bytes differ\n got: %s\nwant: %s", encoded, want)
	}
}

// A non-strict tool schema keeps the root members that carry meaning: 1.6.0's
// convertTools copies `additionalProperties` (whatever its value) so the model
// learns whether extra arguments are allowed, plus `$defs` and `definitions` so
// property $refs still resolve (anthropic-messages.ts, #12100).
func TestAnthropicNonStrictSchemaKeepsRootMembers(t *testing.T) {
	params := json.RawMessage(`{"type":"object","properties":{"t":{"$ref":"#/$defs/T"}},"required":["t"],"additionalProperties":false,"$defs":{"T":{"type":"object","properties":{"path":{"type":"string"}}}}}`)
	legacy, err := legacyInputSchema(params)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Type                 string          `json:"type"`
		Properties           json.RawMessage `json:"properties"`
		Required             []string        `json:"required"`
		AdditionalProperties *bool           `json:"additionalProperties"`
		Defs                 json.RawMessage `json:"$defs"`
	}
	if err := json.Unmarshal(legacy, &decoded); err != nil {
		t.Fatalf("legacy schema: %v\n%s", err, legacy)
	}
	if decoded.AdditionalProperties == nil || *decoded.AdditionalProperties {
		t.Fatalf("additionalProperties = %v, want false kept:\n%s", decoded.AdditionalProperties, legacy)
	}
	if len(decoded.Defs) == 0 {
		t.Fatalf("$defs dropped:\n%s", legacy)
	}
	// A schema without the members omits them.
	plain, err := legacyInputSchema(json.RawMessage(`{"type":"object","properties":{},"required":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "additionalProperties") || strings.Contains(string(plain), "$defs") {
		t.Fatalf("plain schema carries an unused member:\n%s", plain)
	}
}

// pi v1.10.0 23b38e60d, api/anthropic-messages.ts:1491-1495: metadata is set
// whenever user_id is a string, so an empty string is kept and a number or null
// is ignored.
func TestBuildAnthropicParamsMetadataUsesTypeofString(t *testing.T) {
	model := testAnthropicModel()
	ctx := NormalizeContext(Context{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}})
	for _, tc := range []struct {
		name string
		raw  string
		want *string
	}{
		{"empty string kept", `""`, new("")},
		{"non-empty string kept", `"u1"`, new("u1")},
		{"null omitted", `null`, nil},
		{"number omitted", `5`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params, err := BuildAnthropicParams(model, ctx, false, &AnthropicOptions{
				Metadata: map[string]json.RawMessage{"user_id": json.RawMessage(tc.raw)},
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if params.Metadata != nil {
					t.Fatalf("metadata = %+v, want omitted", params.Metadata)
				}
				return
			}
			if params.Metadata == nil || params.Metadata.UserID != *tc.want {
				t.Fatalf("metadata = %+v, want user_id %q", params.Metadata, *tc.want)
			}
			if *tc.want == "" {
				encoded, err := MarshalJSON(params.Metadata)
				if err != nil {
					t.Fatal(err)
				}
				if string(encoded) != `{"user_id":""}` {
					t.Fatalf("metadata JSON = %s", encoded)
				}
			}
		})
	}
}

// pi v1.10.0 23b38e60d, api/anthropic-messages.ts:1497-1503: tool_choice is
// only sent when options.toolChoice is truthy, so an empty string and null are
// omitted while a non-empty string becomes {type}.
func TestBuildAnthropicParamsToolChoiceSkipsFalsyValues(t *testing.T) {
	model := testAnthropicModel()
	ctx := NormalizeContext(Context{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}})
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"empty string omitted", `""`, ""},
		{"null omitted", `null`, ""},
		{"auto string", `"auto"`, `{"type":"auto"}`},
		{"tool object", `{"type":"tool","name":"lookup"}`, `{"type":"tool","name":"lookup"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			params, err := BuildAnthropicParams(model, ctx, false, &AnthropicOptions{ToolChoice: json.RawMessage(tc.raw)})
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if params.ToolChoice != nil {
					t.Fatalf("tool_choice = %+v, want omitted", params.ToolChoice)
				}
				return
			}
			encoded, err := MarshalJSON(params.ToolChoice)
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != tc.want {
				t.Fatalf("tool_choice = %s, want %s", encoded, tc.want)
			}
		})
	}
}

// pi v1.10.0 23b38e60d, api/anthropic-messages.ts:1834-1842: the non-strict
// legacy schema copies $schema between additionalProperties and $defs, and
// copies each optional member whenever it is not undefined, so an explicit
// null survives.
func TestAnthropicLegacyToolSchemaKeepsSchemaAndNullMembers(t *testing.T) {
	tools, err := ConvertAnthropicTools([]Tool{{
		Name: "x", Description: "d",
		Parameters: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}},"required":["a"],"additionalProperties":null,"$schema":"http://json-schema.org/draft-07/schema#","$defs":null,"definitions":{"D":{"type":"string"}}}`),
	}}, false, false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := MarshalJSON(tools)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"name":"x","description":"d","input_schema":{"type":"object","properties":{"a":{"type":"string"}},"required":["a"],"additionalProperties":null,"$schema":"http://json-schema.org/draft-07/schema#","$defs":null,"definitions":{"D":{"type":"string"}}}}]`
	if string(encoded) != want {
		t.Fatalf("tools = %s\nwant    %s", encoded, want)
	}
}

// Message threads are decided by the endpoint, not the provider id: a custom
// provider pointing at api.anthropic.com supports them, and the Anthropic
// provider pointed elsewhere does not (anthropic-messages.ts, v1.6.0, #12091).
func TestAnthropicMessageThreadsDefaultByEndpoint(t *testing.T) {
	cases := []struct {
		name     string
		provider string
		baseURL  string
		want     bool
	}{
		{"anthropic host", "anthropic", "https://api.anthropic.com", true},
		{"custom provider on the anthropic host", "my-gateway", "https://api.anthropic.com", true},
		{"anthropic provider elsewhere", "anthropic", "https://gateway.example.test", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			compat := GetAnthropicCompat(&Model{
				ID: "claude", Provider: tc.provider, API: APIAnthropicMessages, BaseURL: tc.baseURL,
			})
			if compat.SupportsMessageThreads != tc.want {
				t.Fatalf("supportsMessageThreads = %v, want %v", compat.SupportsMessageThreads, tc.want)
			}
		})
	}
	// An explicit compat value still wins.
	off := false
	compat := GetAnthropicCompat(&Model{
		ID: "claude", Provider: "anthropic", API: APIAnthropicMessages,
		BaseURL: "https://api.anthropic.com",
		Compat:  &ModelCompat{AnthropicMessages: &AnthropicMessagesCompat{SupportsMessageThreads: &off}},
	})
	if compat.SupportsMessageThreads {
		t.Fatal("an explicit false was ignored")
	}
}

// Reference: pi v1.7.0 fb0fe823 api/anthropic-messages.ts getBetaFeatures walks
// `[model.headers, options.headers]` with `Object.entries`, so when one headers
// object carries two spellings of `anthropic-beta` the last one in the JSON
// document wins. The port decodes headers into a Go map, which has no document
// order, so iterating it made the answer depend on map order: one config
// returned "a" on some runs, "b" on others. A tool argument's beta set must not
// flap between runs, so the port now visits the spellings in its own fixed
// order and the exact lower-case spelling wins (D613).
func TestGetBetaFeaturesResolvesAFoldedHeaderDeterministically(t *testing.T) {
	model := testAnthropicModel()
	first, second := "a", "b"
	for _, tc := range []struct {
		name    string
		headers ProviderHeaders
		want    []string
	}{
		{"one spelling", ProviderHeaders{"anthropic-beta": &first}, []string{"a"}},
		{"exact spelling beats a cased sibling", ProviderHeaders{"anthropic-beta": &first, "Anthropic-Beta": &second}, []string{"a"}},
		{"exact spelling beats an upper sibling", ProviderHeaders{"ANTHROPIC-BETA": &second, "anthropic-beta": &first}, []string{"a"}},
		{"exact spelling beats a nil sibling", ProviderHeaders{"anthropic-beta": &first, "Anthropic-Beta": nil}, []string{"a"}},
		{"a cased spelling still applies alone", ProviderHeaders{"Anthropic-Beta": &second}, []string{"b"}},
		{"a nil cased spelling suppresses alone", ProviderHeaders{"Anthropic-Beta": nil}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Whatever the rule, the answer must not depend on how Go iterates the
			// map: fifty runs agree.
			first := GetBetaFeatures(model, TranscriptContext{}, false, false, false, &AnthropicOptions{Headers: tc.headers})
			for attempt := range 50 {
				if got := GetBetaFeatures(model, TranscriptContext{}, false, false, false, &AnthropicOptions{Headers: tc.headers}); !slices.Equal(got, first) {
					t.Fatalf("run %d gave %v, run 0 gave %v", attempt, got, first)
				}
			}
			if !slices.Equal(first, tc.want) {
				t.Fatalf("GetBetaFeatures = %v, want %v", first, tc.want)
			}
		})
	}
}

// TestHasRequestAuthFoldsTheHeaderNameTheJavaScriptWay pins D761. Upstream
// hasHeader lowercases the header name with String.prototype.toLowerCase
// (anthropic-messages.ts:545-552), where U+0130 LATIN CAPITAL LETTER I WITH DOT
// ABOVE becomes "i" + U+0307 and therefore cannot match "authorization". Go's
// strings.ToLower folds it to a plain "i", so the port treated
// `AUTHOR<U+0130>ZATION: k` as a resolved auth header: the missing-key error was
// suppressed (anthropic-messages.ts:564) and Anthropic federation was disabled
// (`:593`), while the reference does neither.
func TestHasRequestAuthFoldsTheHeaderNameTheJavaScriptWay(t *testing.T) {
	value := "k"
	cases := []struct {
		name   string
		header string
		want   bool
	}{
		{"plain authorization", "Authorization", true},
		{"uppercased authorization", "AUTHORIZATION", true},
		{"plain x-api-key", "X-API-KEY", true},
		{"plain cf-aig-authorization", "cf-aig-authorization", true},
		{"unrelated header", "X-Other", false},
		// JS toLowerCase("İ") is "i̇" (i + U+0307), which is not "i".
		{"U+0130 in authorization", "AUTHOR\u0130ZATION", false},
		{"U+0130 inside authorization", "author\u0130zation", false},
		{"U+0130 in x-api-key", "x-ap\u0130-key", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			headers := ProviderHeaders{tc.header: &value}
			if got := hasRequestAuth("", headers); got != tc.want {
				t.Fatalf("hasRequestAuth(%q) = %v, want %v", tc.header, got, tc.want)
			}
		})
	}
	// An API key still short-circuits, as `!!apiKey` does.
	if !hasRequestAuth("key", ProviderHeaders{}) {
		t.Fatal("an API key must count as auth")
	}
	// A blank header value is not auth, however the name folds.
	blank := "   "
	if hasRequestAuth("", ProviderHeaders{"Authorization": &blank}) {
		t.Fatal("a whitespace-only header value must not count as auth")
	}
}

// TestGetClientAPIKeyFoldsTheHeaderNameTheJavaScriptWay pins D761 for the OpenAI
// Completions twin. openai-completions.ts:100-107 hasHeader folds the key with
// String.prototype.toLowerCase, so a U+0130 spelling does not match
// "authorization" and the missing-key error must stand (`:109-113`).
func TestGetClientAPIKeyFoldsTheHeaderNameTheJavaScriptWay(t *testing.T) {
	value := "Bearer x"
	cases := []struct {
		name   string
		header string
		want   string
	}{
		{"plain authorization", "Authorization", "unused"},
		{"uppercased authorization", "AUTHORIZATION", "unused"},
		{"plain cf-aig-authorization", "Cf-Aig-Authorization", "unused"},
		{"U+0130 in authorization", "AUTHOR\u0130ZATION", ""},
		{"U+0130 inside authorization", "author\u0130zation", ""},
		{"x-api-key is not auth here", "X-Api-Key", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := getClientAPIKey("openai", "", ProviderHeaders{tc.header: &value})
			if got != tc.want {
				t.Fatalf("getClientAPIKey(%q) = %q, want %q", tc.header, got, tc.want)
			}
			if tc.want == "" && (err == nil || err.Error() != "No API key for provider: openai") {
				t.Fatalf("getClientAPIKey(%q) err = %v", tc.header, err)
			}
		})
	}
	if got, err := getClientAPIKey("openai", "key", ProviderHeaders{}); got != "key" || err != nil {
		t.Fatalf("an API key must be returned as-is, got %q %v", got, err)
	}
}

// TestGetBetaFeaturesTrimsLikeJSTrim pins D810. Upstream splits a configured
// anthropic-beta header and maps `feature.trim()` over the parts
// (anthropic-messages.ts:1267-1276), which removes JavaScript's `\s` plus
// U+FEFF. Pier used strings.TrimSpace, whose set is unicode.IsSpace: it includes
// U+0085 (NEL) and excludes U+FEFF, so a NEL-wrapped feature was dropped and a
// BOM-wrapped one was kept with the BOM still attached — the beta set on the
// wire differed from the reference's for both.
func TestGetBetaFeaturesTrimsLikeJSTrim(t *testing.T) {
	model := testAnthropicModel()
	cases := []struct {
		name   string
		header string
		want   []string
	}{
		{"plain list", "a,b", []string{"a", "b"}},
		{"spaces", " a , b ", []string{"a", "b"}},
		{"empty parts", "a,,b", []string{"a", "b"}},
		{"only separators", ",", []string{}},
		{"only spaces", "  ", []string{}},
		// U+FEFF is in JavaScript's trim set but not in unicode.IsSpace.
		{"BOM-wrapped", "\uFEFFa\uFEFF,b", []string{"a", "b"}},
		{"BOM only", "\uFEFF", []string{}},
		// U+0085 is in unicode.IsSpace but not in JavaScript's trim set.
		{"NEL-wrapped", "\u0085a\u0085", []string{"\u0085a\u0085"}},
		{"NEL only", "\u0085", []string{"\u0085"}},
		{"NEL then comma", "\u0085,", []string{"\u0085"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			value := testCase.header
			got := GetBetaFeatures(model, TranscriptContext{}, false, false, false,
				&AnthropicOptions{Headers: ProviderHeaders{"anthropic-beta": &value}})
			if !slices.Equal(got, testCase.want) {
				t.Fatalf("GetBetaFeatures(%q) = %q, want %q", testCase.header, got, testCase.want)
			}
		})
	}
}

// pi v1.10.0 4377bdf8c (api/anthropic-messages.ts claudeCodeToolNames): with an
// OAuth token, the tool list and past tool calls go out under Claude Code's
// names unless the request or the provider settings turn it off, and the
// Claude Code identity line stays either way.
func TestAnthropicClaudeCodeToolNames(t *testing.T) {
	model := testAnthropicModel()
	transcript := func() TranscriptContext {
		return NormalizeContext(Context{
			Tools: []Tool{{Name: "read", Description: "Read a file", Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)}},
			Messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "Read a.txt"}, Timestamp: 1},
				&AssistantMessage{
					Content: ContentList{ToolCall{ID: "toolu_1", Name: "read", Arguments: json.RawMessage(`{"path":"a.txt"}`)}},
					API:     APIAnthropicMessages, Provider: "anthropic", Model: model.ID,
					StopReason: StopToolUse, Timestamp: 2,
				},
				&ToolResultMessage{
					ToolCallID: "toolu_1", ToolName: "read", Timestamp: 3,
					Content: UserContentList{TextContent{Text: "hello"}},
				},
			},
		})
	}
	sent := func(t *testing.T, params *AnthropicMessageCreateParams) (tools, calls []string) {
		t.Helper()
		for _, tool := range params.Tools {
			tools = append(tools, tool.Name)
		}
		for _, message := range params.Messages {
			var blocks []AnthropicContentBlock
			if err := json.Unmarshal(message.Content, &blocks); err != nil {
				continue
			}
			for _, block := range blocks {
				if block.Type == "tool_use" {
					calls = append(calls, block.Name)
				}
			}
		}
		return tools, calls
	}
	identity := func(t *testing.T, params *AnthropicMessageCreateParams) bool {
		t.Helper()
		var system []AnthropicContentBlock
		if err := json.Unmarshal(params.System, &system); err != nil {
			t.Fatalf("system = %s: %v", params.System, err)
		}
		for _, block := range system {
			if block.Text == "You are Claude Code, Anthropic's official CLI for Claude." {
				return true
			}
		}
		return false
	}

	for _, test := range []struct {
		name    string
		isOAuth bool
		option  *bool
		want    string
	}{
		{"oauth default renames", true, nil, "Read"},
		{"oauth request keeps names", true, new(false), "read"},
		{"oauth request renames explicitly", true, new(true), "Read"},
		{"api key never renames", false, new(true), "read"},
	} {
		t.Run(test.name, func(t *testing.T) {
			params, err := BuildAnthropicParams(model, transcript(), test.isOAuth, &AnthropicOptions{ClaudeCodeToolNames: test.option})
			if err != nil {
				t.Fatal(err)
			}
			tools, calls := sent(t, params)
			if !slices.Equal(tools, []string{test.want}) || !slices.Equal(calls, []string{test.want}) {
				t.Fatalf("tools = %v, past calls = %v, want %q for both", tools, calls, test.want)
			}
			if test.isOAuth && !identity(t, params) {
				t.Fatal("the Claude Code identity line is missing")
			}
		})
	}

	// Provider-level settings (upstream anthropicMessagesStreams) reach the
	// request as the same flag.
	success := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-opus-4-5\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	for _, test := range []struct {
		name     string
		settings AnthropicMessagesSettings
		want     string
	}{
		{"provider defaults to renaming", AnthropicMessagesSettings{}, "Read"},
		{"provider keeps names", AnthropicMessagesSettings{ClaudeCodeToolNames: new(false)}, "read"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var captured []byte
			server := sseServer(t, success, func(_ *http.Request, body []byte) { captured = body })
			defer server.Close()
			streamModel := testAnthropicModel()
			streamModel.BaseURL = server.URL
			message, err := AnthropicMessagesStreams(test.settings).
				Stream(streamModel, transcript(), &StreamOptions{APIKey: "sk-ant-oat-test"}).Result(context.Background())
			if err != nil || message.StopReason != StopStop {
				t.Fatalf("message = %+v; err = %v", message, err)
			}
			var payload struct {
				Tools    []struct{ Name string } `json:"tools"`
				Messages []struct {
					Content json.RawMessage `json:"content"`
				} `json:"messages"`
			}
			if err := json.Unmarshal(captured, &payload); err != nil {
				t.Fatalf("request body: %v", err)
			}
			if len(payload.Tools) != 1 || payload.Tools[0].Name != test.want {
				t.Fatalf("tools = %+v, want %q", payload.Tools, test.want)
			}
			calls := []string{}
			for _, m := range payload.Messages {
				var blocks []struct{ Type, Name string }
				if err := json.Unmarshal(m.Content, &blocks); err != nil {
					continue
				}
				for _, block := range blocks {
					if block.Type == "tool_use" {
						calls = append(calls, block.Name)
					}
				}
			}
			if !slices.Equal(calls, []string{test.want}) {
				t.Fatalf("past calls = %v, want %q", calls, test.want)
			}
		})
	}
}
