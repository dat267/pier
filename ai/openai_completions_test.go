package ai

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestDetectOpenAICompletionsCompat(t *testing.T) {
	// OpenAI proper.
	compat := DetectOpenAICompletionsCompat(testOpenAIModel())
	if !compat.SupportsStore || !compat.SupportsDeveloperRole || !compat.SupportsReasoningEffort ||
		compat.MaxTokensField != "max_completion_tokens" || compat.ThinkingFormat != "openai" {
		t.Fatalf("openai compat = %+v", compat)
	}

	// DeepSeek: max_tokens field, deepseek thinking format, reasoning content required.
	ds := DetectOpenAICompletionsCompat(&Model{ID: "v3", Provider: "deepseek", BaseURL: "https://api.deepseek.com"})
	if ds.MaxTokensField != "max_tokens" || ds.ThinkingFormat != "deepseek" || !ds.RequiresReasoningContentOnAssistantMessages {
		t.Fatalf("deepseek compat = %+v", ds)
	}
	if ds.SupportsStore {
		t.Fatalf("deepseek non-standard = %+v", ds)
	}
	// DeepSeek keeps reasoning_effort support upstream (not in the exclusion list).
	if !ds.SupportsReasoningEffort {
		t.Fatalf("deepseek reasoning effort = %+v", ds)
	}

	// z.ai: zai format, no reasoning effort, no strict (upstream's detectCompat
	// leaves supportsStrictMode false for every provider).
	zai := DetectOpenAICompletionsCompat(&Model{ID: "glm", Provider: "zai", BaseURL: "https://api.z.ai/api/paas/v4"})
	if zai.ThinkingFormat != "zai" || zai.SupportsReasoningEffort || !zai.SupportsUsageInStreaming {
		t.Fatalf("zai compat = %+v", zai)
	}
	if zai.SupportsStrictMode {
		t.Fatalf("zai strict = %+v", zai)
	}

	// Moonshot: strict disabled.
	ms := DetectOpenAICompletionsCompat(&Model{ID: "kimi", Provider: "moonshotai", BaseURL: "https://api.moonshot.ai/v1"})
	if ms.SupportsStrictMode || ms.MaxTokensField != "max_tokens" {
		t.Fatalf("moonshot compat = %+v", ms)
	}

	// OpenRouter anthropic models: anthropic cache-control format. The developer
	// role stays off there: only OpenAI's own API gets it by default (v1.6.0,
	// #10741).
	or := DetectOpenAICompletionsCompat(&Model{ID: "anthropic/claude-opus-4-5", Provider: "openrouter", BaseURL: "https://openrouter.ai/api/v1"})
	if or.CacheControlFormat != "anthropic" || or.SupportsDeveloperRole || or.SessionAffinityFormat != SessionAffinityOpenRouter {
		t.Fatalf("openrouter compat = %+v", or)
	}

	// Explicit model.compat overrides detection.
	model := testOpenAIModel()
	model.Compat = &ModelCompat{OpenAICompletions: &OpenAICompletionsCompat{
		SupportsStore: new(false), MaxTokensField: new("max_tokens"),
	}}
	resolved := GetOpenAICompletionsCompat(model)
	if resolved.SupportsStore || resolved.MaxTokensField != "max_tokens" {
		t.Fatalf("override compat = %+v", resolved)
	}
	if !resolved.SupportsDeveloperRole {
		t.Fatal("non-overridden fields keep detected values")
	}
}

// Upstream openai-completions.ts buildParams accepts omitted options.
func TestBuildOpenAICompletionsParamsAcceptsNilOptions(t *testing.T) {
	model := testOpenAIModel()
	params, err := BuildOpenAICompletionsParams(model, NormalizeContext(Context{}), nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if params == nil || params.Model != model.ID || !params.Stream {
		t.Fatalf("params = %+v", params)
	}
}

// Upstream buildParams omits maxTokens when its JavaScript value is falsy.
func TestBuildOpenAICompletionsParamsOmitsZeroMaxTokens(t *testing.T) {
	zero := 0
	params, err := BuildOpenAICompletionsParams(testOpenAIModel(), NormalizeContext(Context{}),
		&OpenAICompletionsOptions{MaxTokens: &zero}, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if params.MaxTokens != nil || params.MaxCompletionTokens != nil {
		t.Fatalf("zero maxTokens emitted: %+v", params)
	}
}

// openai-prompt-cache.ts keeps an omitted sessionId as an omitted cache key.
func TestBuildOpenAICompletionsParamsOmitsEmptyPromptCacheKey(t *testing.T) {
	params, err := BuildOpenAICompletionsParams(testOpenAIModel(), NormalizeContext(Context{}),
		&OpenAICompletionsOptions{}, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if params.PromptCacheKey != nil {
		t.Fatalf("prompt cache key = %q; want omitted", *params.PromptCacheKey)
	}
}

func TestBuildOpenAICompletionsParamsShape(t *testing.T) {
	model := testOpenAIModel()
	tool := Tool{Name: "read_file", Description: "Reads", Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)}
	ctx := NormalizeContext(Context{
		SystemPrompt: new("sys"),
		Messages:     []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
		Tools:        []Tool{tool},
	})
	params, err := BuildOpenAICompletionsParams(model, ctx, &OpenAICompletionsOptions{
		SessionID: "sess", MaxTokens: new(4000), Temperature: new(0.3),
		ReasoningEffort: ThinkLow,
	}, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := MarshalJSON(params)
	if err != nil {
		t.Fatal(err)
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(enc, &probe); err != nil {
		t.Fatal(err)
	}
	// OpenAI endpoint + retention != none → prompt_cache_key from sessionId.
	if string(probe["prompt_cache_key"]) != `"sess"` {
		t.Fatalf("prompt_cache_key = %s", probe["prompt_cache_key"])
	}
	if string(probe["stream"]) != "true" {
		t.Fatal("stream must be true")
	}
	if _, ok := probe["stream_options"]; !ok {
		t.Fatal("stream_options.include_usage expected")
	}
	if string(probe["max_completion_tokens"]) != "4000" {
		t.Fatalf("max_completion_tokens = %s", probe["max_completion_tokens"])
	}
	if string(probe["temperature"]) != "0.3" {
		t.Fatalf("temperature = %s", probe["temperature"])
	}
	if string(probe["reasoning_effort"]) != `"low"` {
		t.Fatalf("reasoning_effort = %s", probe["reasoning_effort"])
	}
	var tools []OpenAITool
	if err := json.Unmarshal(probe["tools"], &tools); err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Function == nil || tools[0].Function.Name != "read_file" {
		t.Fatalf("tools = %+v", tools)
	}
	// Upstream's detectCompat leaves supportsStrictMode false, so no strict field
	// is sent for a plain tool (convertTools spreads it only when
	// supportsStrictMode !== false).
	if tools[0].Function.Strict != nil {
		t.Fatalf("strict = %+v; want omitted for a plain tool", tools[0].Function.Strict)
	}
	var messages []OpenAIMessage
	if err := json.Unmarshal(probe["messages"], &messages); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0].Role != "developer" {
		t.Fatalf("messages[0] = %+v", messages[0])
	}
}

func TestBuildOpenAICompletionsParamsSamplingExtrasOverride(t *testing.T) {
	model := testOpenAIModel()
	params, err := BuildOpenAICompletionsParams(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{
		Temperature:    new(0.5),
		SamplingParams: map[string]json.RawMessage{"temperature": json.RawMessage("0.1"), "top_k": json.RawMessage("40")},
	}, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := MarshalJSON(params)
	if err != nil {
		t.Fatal(err)
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(enc, &probe); err != nil {
		t.Fatal(err)
	}
	if string(probe["temperature"]) != "0.1" {
		t.Fatalf("sampling override = %s", probe["temperature"])
	}
	if string(probe["top_k"]) != "40" {
		t.Fatalf("top_k = %s", probe["top_k"])
	}
}

func TestConvertOpenAICompletionsMessagesAssistantShapes(t *testing.T) {
	model := testOpenAIModel()
	compat := DetectOpenAICompletionsCompat(model)

	// Assistant with tool calls: content null + tool_calls with stringified args.
	messages := []Message{
		&UserMessage{Content: StringOrBlocks{Text: "run"}, Timestamp: 1},
		&AssistantMessage{
			Content: ContentList{ToolCall{ID: "c1", Name: "bash", Arguments: json.RawMessage(`{"cmd":"ls"}`)}},
			API:     APIOpenAICompletions, Provider: "openai", Model: "gpt-5",
			StopReason: StopToolUse, Timestamp: 2,
		},
		&ToolResultMessage{
			ToolCallID: "c1", ToolName: "bash",
			Content: UserContentList{TextContent{Text: "out"}}, Timestamp: 3,
		},
	}
	params := ConvertOpenAICompletionsMessages(model, TranscriptContext{Messages: messages}, compat, nil)
	if len(params) != 3 {
		t.Fatalf("params = %+v", params)
	}
	// assistant: content null, tool_calls present.
	if string(params[1].Content) != "null" {
		t.Fatalf("assistant content = %s; want null", params[1].Content)
	}
	if len(params[1].ToolCalls) != 1 || params[1].ToolCalls[0].ID != "c1" ||
		params[1].ToolCalls[0].Function.Arguments != `{"cmd":"ls"}` {
		t.Fatalf("tool_calls = %+v", params[1].ToolCalls)
	}
	// tool result.
	if params[2].Role != "tool" || params[2].ToolCallID != "c1" {
		t.Fatalf("tool message = %+v", params[2])
	}
	var toolText string
	json.Unmarshal(params[2].Content, &toolText)
	if toolText != "out" {
		t.Fatalf("tool content = %q", toolText)
	}

	// Thinking blocks with reasoning_content signature replay.
	messages = []Message{
		&AssistantMessage{
			Content: ContentList{
				ThinkingContent{Thinking: "thought", ThinkingSignature: new("reasoning_content")},
				TextContent{Text: "answer"},
			},
			API: APIOpenAICompletions, Provider: "openai", Model: "gpt-5",
			StopReason: StopStop, Timestamp: 1,
		},
	}
	params = ConvertOpenAICompletionsMessages(model, TranscriptContext{Messages: messages}, compat, nil)
	if len(params) != 1 || params[0].ReasoningContent == nil || *params[0].ReasoningContent != "thought" {
		t.Fatalf("reasoning replay = %+v", params[0])
	}
	var text string
	json.Unmarshal(params[0].Content, &text)
	if text != "answer" {
		t.Fatalf("content = %q", text)
	}

	// requiresThinkingAsText converts thinking to text parts.
	model2 := *model
	model2.Compat = &ModelCompat{OpenAICompletions: &OpenAICompletionsCompat{RequiresThinkingAsText: new(true)}}
	compat2 := GetOpenAICompletionsCompat(&model2)
	params = ConvertOpenAICompletionsMessages(&model2, TranscriptContext{Messages: messages}, compat2, nil)
	var parts []OpenAIContentPart
	json.Unmarshal(params[0].Content, &parts)
	if len(parts) != 2 || parts[0].Text != "thought" || parts[1].Text != "answer" {
		t.Fatalf("thinking-as-text = %+v", parts)
	}
}

func TestShortHash(t *testing.T) {
	// Deterministic and short.
	a := ShortHash("hello world")
	b := ShortHash("hello world")
	if a != b || len(a) < 4 {
		t.Fatalf("hash = %q", a)
	}
	if ShortHash("x") == ShortHash("y") {
		t.Fatal("different inputs should hash differently")
	}
}

// Regression for upstream #9797 (pinned v0.87.1): a user message whose text
// part is empty must keep only its image part, not an empty text part.
func TestConvertOpenAICompletionsMessagesOmitsEmptyTextParts(t *testing.T) {
	model := testOpenAIModel()
	compat := DetectOpenAICompletionsCompat(model)
	messages := []Message{
		&UserMessage{
			Content: StringOrBlocks{Blocks: ContentList{
				TextContent{Text: ""},
				ImageContent{Data: "ZmFrZQ==", MimeType: "image/png"},
			}},
			Timestamp: 1,
		},
	}
	params := ConvertOpenAICompletionsMessages(model, TranscriptContext{Messages: messages}, compat, nil)
	if len(params) != 1 || params[0].Role != "user" {
		t.Fatalf("params = %+v", params)
	}
	var parts []OpenAIContentPart
	if err := json.Unmarshal(params[0].Content, &parts); err != nil {
		t.Fatal(err)
	}
	if len(parts) != 1 || parts[0].Type != "image_url" || parts[0].ImageURL == nil ||
		parts[0].ImageURL.URL != "data:image/png;base64,ZmFrZQ==" {
		t.Fatalf("content parts = %+v", parts)
	}
}

// TestAppendOpenAIReasoningDetailPreservesKeyOrder covers the reasoning-details
// merge (port of appendOpenAIReasoningDetail): the merged object keeps each
// member's position like a JS object, copied members append in source order, and
// a member assigned undefined is dropped, because the merged payload is stored
// as the thinking signature and replayed to the provider.
func TestAppendOpenAIReasoningDetailPreservesKeyOrder(t *testing.T) {
	cases := []struct {
		name string
		last string
		next string
		want string
	}{
		{
			name: "text merge keeps positions and appends the copied id",
			last: `{"type":"reasoning.text","text":"a","signature":"s","index":1}`,
			next: `{"extra":true,"type":"reasoning.text","text":"b","id":"x"}`,
			want: `{"type":"reasoning.text","text":"ab","signature":"s","index":1,"id":"x"}`,
		},
		{
			name: "empty signature is filled in place",
			last: `{"type":"reasoning.text","text":"a","signature":""}`,
			next: `{"type":"reasoning.text","text":"b","signature":"sig"}`,
			want: `{"type":"reasoning.text","text":"ab","signature":"sig"}`,
		},
		{
			name: "summary merge appends the copied index",
			last: `{"type":"reasoning.summary","summary":"a"}`,
			next: `{"type":"reasoning.summary","summary":"b","index":2}`,
			want: `{"type":"reasoning.summary","summary":"ab","index":2}`,
		},
		{
			name: "null index is replaced like ??=",
			last: `{"type":"reasoning.summary","index":null,"summary":"a"}`,
			next: `{"type":"reasoning.summary","summary":"b","index":7}`,
			want: `{"type":"reasoning.summary","index":7,"summary":"ab"}`,
		},
		{
			// pi v1.10.0 (23b38e60d) api/openai-completions-reasoning.ts:169
			// only runs `lastDetail.signature ||= detail.signature` when
			// `detail.signature` is truthy, so a present empty signature stays.
			name: "a falsy signature with no source signature is kept",
			last: `{"type":"reasoning.text","text":"a","signature":""}`,
			next: `{"type":"reasoning.text","text":"b"}`,
			want: `{"type":"reasoning.text","text":"ab","signature":""}`,
		},
		{
			name: "an empty source signature does not add a member",
			last: `{"type":"reasoning.text","text":"a"}`,
			next: `{"type":"reasoning.text","text":"b","signature":""}`,
			want: `{"type":"reasoning.text","text":"ab"}`,
		},
		{
			// D781: upstream only merges deltas of the same entry. Two text deltas
			// carrying different explicit indices are separate entries, so they stay
			// discrete instead of collapsing into one.
			name: "different explicit indices stay discrete",
			last: `{"type":"reasoning.text","text":"aa","index":0}`,
			next: `{"type":"reasoning.text","text":"bb","index":1}`,
			want: `{"type":"reasoning.text","text":"aa","index":0},{"type":"reasoning.text","text":"bb","index":1}`,
		},
		{
			name: "different summary indices stay discrete",
			last: `{"type":"reasoning.summary","summary":"aa","index":0}`,
			next: `{"type":"reasoning.summary","summary":"bb","index":1}`,
			want: `{"type":"reasoning.summary","summary":"aa","index":0},{"type":"reasoning.summary","summary":"bb","index":1}`,
		},
		{
			name: "different types append unchanged",
			last: `{"type":"reasoning.text","text":"a"}`,
			next: `{"type":"reasoning.summary","summary":"b"}`,
			want: `{"type":"reasoning.text","text":"a"},{"type":"reasoning.summary","summary":"b"}`,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			merged := appendOpenAIReasoningDetail(
				[]json.RawMessage{json.RawMessage(testCase.last)}, json.RawMessage(testCase.next))
			encoded, err := MarshalJSON(merged)
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != "["+testCase.want+"]" {
				t.Fatalf("merged = %s, want [%s]", encoded, testCase.want)
			}
		})
	}
}

// detectCompat in upstream openai-completions.ts sets supportsStrictMode false
// ("OpenAI compatibility alone does not imply strict JSON-schema tool support"),
// so the detected value is false for every provider; only an explicit
// model.compat.supportsStrictMode opts in.
func TestDetectOpenAICompletionsCompatStrictModeMatchesUpstream(t *testing.T) {
	for _, model := range []*Model{
		testOpenAIModel(),
		{ID: "glm", Provider: "zai", BaseURL: "https://api.z.ai/api/paas/v4"},
		{ID: "kimi", Provider: "moonshotai", BaseURL: "https://api.moonshot.ai/v1"},
	} {
		if got := DetectOpenAICompletionsCompat(model); got.SupportsStrictMode {
			t.Errorf("%s: SupportsStrictMode = true; upstream detection is always false", model.Provider)
		}
	}
}

// A whitespace-only tool result is empty as far as the provider is concerned.
// Upstream v1.4.0 4dd2b149d (issue #8720): some providers reject whitespace-only
// tool content with a 400, and the failure then repeats on every request in the
// session, so a bare "\r\n" from bash uses the empty-output placeholder.
func TestConvertOpenAICompletionsWhitespaceToolResultUsesPlaceholder(t *testing.T) {
	model := testOpenAIModel()
	compat := DetectOpenAICompletionsCompat(model)
	for _, text := range []string{"", " ", "\r\n", "\n\n\t ", "\u00A0", "\uFEFF"} {
		messages := []Message{
			&UserMessage{Content: StringOrBlocks{Text: "run"}, Timestamp: 1},
			&AssistantMessage{
				Content: ContentList{ToolCall{ID: "c1", Name: "bash", Arguments: json.RawMessage(`{"cmd":"ls"}`)}},
				API:     APIOpenAICompletions, Provider: "openai", Model: "gpt-5",
				StopReason: StopToolUse, Timestamp: 2,
			},
			&ToolResultMessage{ToolCallID: "c1", ToolName: "bash", Content: UserContentList{TextContent{Text: text}}, Timestamp: 3},
		}
		params := ConvertOpenAICompletionsMessages(model, TranscriptContext{Messages: messages}, compat, nil)
		var toolText string
		if err := json.Unmarshal(params[2].Content, &toolText); err != nil {
			t.Fatalf("tool content for %q: %v", text, err)
		}
		if toolText != "(no tool output)" {
			t.Fatalf("tool content for %q = %q; want the empty-output placeholder", text, toolText)
		}
	}
}

// A provider may report reasoning tokens at the top of `usage` instead of inside
// `completion_tokens_details`; the count is read from either place
// (openai-completions.ts convertUsage, v1.6.0, #12110).
func TestOpenAICompletionsReadsTopLevelReasoningTokens(t *testing.T) {
	model := testOpenAIModel()
	cases := []struct {
		name string
		raw  string
		want int64
	}{
		{"details", `{"prompt_tokens":10,"completion_tokens":20,"completion_tokens_details":{"reasoning_tokens":7}}`, 7},
		{"top level", `{"prompt_tokens":10,"completion_tokens":20,"reasoning_tokens":5}`, 5},
		{"details wins", `{"prompt_tokens":10,"completion_tokens":20,"reasoning_tokens":5,"completion_tokens_details":{"reasoning_tokens":7}}`, 7},
		// Reference: pi v1.7.0 (fb0fe823), openai-completions.ts:1494 selects with
		// `completion_tokens_details?.reasoning_tokens || rawUsage.reasoning_tokens
		// || 0`, an OR chain, so a falsy 0 inside the details block falls through to
		// the top-level count. This is exactly the Copilot case #12110 added the
		// top-level fallback for: it reports 0 there and the real count at the top.
		// D701: a nullish check took the 0 and reported no reasoning at all.
		{"details zero falls through", `{"prompt_tokens":10,"completion_tokens":20,"reasoning_tokens":5,"completion_tokens_details":{"reasoning_tokens":0}}`, 5},
		{"neither", `{"prompt_tokens":10,"completion_tokens":20}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			usage := ParseChunkUsage([]byte(tc.raw), model)
			if usage.Reasoning == nil || *usage.Reasoning != tc.want {
				t.Fatalf("reasoning = %v, want %d", usage.Reasoning, tc.want)
			}
		})
	}
}

// pi v1.7.0 openai-completions.ts: Ant Ling uses the DeepSeek thinking toggle,
// and a models.json thinkingFormat "ant-ling" is a deprecated alias for it.
func TestAntLingThinkingFormatIsDeepSeek(t *testing.T) {
	model := &Model{ID: "Ling-3.1-flash", Provider: "ant-ling", BaseURL: "https://api.ant-ling.com/v1", API: APIOpenAICompletions}
	if got := GetOpenAICompletionsCompat(model).ThinkingFormat; got != "deepseek" {
		t.Fatalf("detected = %q", got)
	}
	alias := "ant-ling"
	model.Compat = &ModelCompat{OpenAICompletions: &OpenAICompletionsCompat{ThinkingFormat: &alias}}
	if got := GetOpenAICompletionsCompat(model).ThinkingFormat; got != "deepseek" {
		t.Fatalf("alias = %q", got)
	}
}

// TestBuildOpenAICompletionsParamsKeepsTheCacheKeySlots pins where a sampling
// parameter that overrides one of the literal's own members lands. In pi v1.7.0
// (fb0fe823) api/openai-completions.ts the request literal is
//
//	{ model, messages, stream,
//	  prompt_cache_key: ... : undefined,
//	  prompt_cache_retention: ... : undefined }
//
// so both cache members are always declared, in that order, and
// `Object.assign(params, samplingParams)` at the end only changes their values.
// A sampling extra named `prompt_cache_key` or `prompt_cache_retention` therefore
// keeps position 4 or 5 instead of moving to the end. `JSON.stringify` still
// omits whichever of the two stays `undefined`, so only the set member reaches
// the wire. The port built the object from the set members only, so the extra
// landed last, with `stream_options` and `store` before it.
func TestBuildOpenAICompletionsParamsKeepsTheCacheKeySlots(t *testing.T) {
	cases := []struct {
		name     string
		extras   map[string]json.RawMessage
		session  string
		wantKeys []string
	}{
		{
			name:     "only the key",
			extras:   map[string]json.RawMessage{"prompt_cache_key": json.RawMessage(`"k"`)},
			wantKeys: []string{"model", "messages", "stream", "prompt_cache_key", "stream_options", "store"},
		},
		{
			name:     "only the retention",
			extras:   map[string]json.RawMessage{"prompt_cache_retention": json.RawMessage(`"r"`)},
			wantKeys: []string{"model", "messages", "stream", "prompt_cache_retention", "stream_options", "store"},
		},
		{
			name: "both, retention first",
			extras: map[string]json.RawMessage{
				"prompt_cache_retention": json.RawMessage(`"r"`),
				"prompt_cache_key":       json.RawMessage(`"k"`),
			},
			wantKeys: []string{"model", "messages", "stream", "prompt_cache_key", "prompt_cache_retention", "stream_options", "store"},
		},
		{
			name:     "key overrides a real session id",
			extras:   map[string]json.RawMessage{"prompt_cache_key": json.RawMessage(`"k"`)},
			session:  "sess",
			wantKeys: []string{"model", "messages", "stream", "prompt_cache_key", "stream_options", "store"},
		},
		{
			name:     "an unrelated extra still lands last",
			extras:   map[string]json.RawMessage{"max_tokens": json.RawMessage(`5`)},
			wantKeys: []string{"model", "messages", "stream", "stream_options", "store", "max_tokens"},
		},
		{
			name:     "model keeps position 1",
			extras:   map[string]json.RawMessage{"model": json.RawMessage(`"o"`)},
			wantKeys: []string{"model", "messages", "stream", "stream_options", "store"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model := testOpenAIModel()
			params, err := BuildOpenAICompletionsParams(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{
				SessionID:      tc.session,
				SamplingParams: tc.extras,
			}, nil, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			enc, err := MarshalJSON(params)
			if err != nil {
				t.Fatal(err)
			}
			if got := jsonKeysInOrder(t, enc); !slices.Equal(got, tc.wantKeys) {
				t.Fatalf("keys = %v\nwant   %v\njson: %s", got, tc.wantKeys, enc)
			}
		})
	}
}

// jsonKeysInOrder returns the top-level member names of one JSON object in wire
// order.
func jsonKeysInOrder(t *testing.T, data []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not an object: %s", data)
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		key, ok := tok.(string)
		if !ok {
			t.Fatalf("not a key: %v", tok)
		}
		keys = append(keys, key)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

// TestParseOpenAIReasoningDetailNormalizesSignatureOnly pins D781. OpenRouter and
// Bifrost send Claude's final signature chunk as a `reasoning.text` delta with no
// `text` member at all. Split into its own validating entry point by upstream
// (pi v1.8.0 a9ee7a358, parseOpenAIReasoningDetail), which returns the delta with
// `text: ""` so the signature survives validation instead of being dropped.
func TestParseOpenAIReasoningDetailNormalizesSignatureOnly(t *testing.T) {
	// The normalized form keeps every original member in place and appends text,
	// like a JS object spread followed by `text: ""`.
	normalized := parseOpenAIReasoningDetail(json.RawMessage(`{"type":"reasoning.text","signature":"c2ln","index":0}`))
	if normalized == nil {
		t.Fatal("a signature-only reasoning.text delta was dropped; its signature is lost")
	}
	encoded, err := MarshalJSON(normalized)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"type":"reasoning.text","signature":"c2ln","index":0,"text":""}`; string(encoded) != want {
		t.Fatalf("normalized = %s, want %s", encoded, want)
	}

	// A well-formed delta passes through unchanged.
	valid := json.RawMessage(`{"type":"reasoning.text","text":"hi","signature":"c2ln"}`)
	if got := parseOpenAIReasoningDetail(valid); got == nil || string(got) != string(valid) {
		t.Fatalf("valid delta = %s, want it unchanged", got)
	}

	// The normalization is narrow: no signature, or a non-text type, stays invalid.
	for _, raw := range []string{
		`{"type":"reasoning.text","index":0}`,
		`{"type":"reasoning.text","signature":"","index":0}`,
		`{"type":"reasoning.text","text":null,"signature":"","index":0}`,
		`{"type":"reasoning.summary","signature":"c2ln","index":0}`,
		`{"type":"reasoning.text","signature":7,"index":0}`,
	} {
		if parseOpenAIReasoningDetail(json.RawMessage(raw)) != nil {
			t.Errorf("%s must not normalize", raw)
		}
	}
}

// Reference: pi v1.10.0 (23b38e60d) api/openai-completions-reasoning.ts
// decodeThinkingSignature accepts a `{field?, reasoning_opaque}` object, and
// resolveReasoningReplay replays it as reasoning_opaque next to the reasoning
// field's text, or alone when it arrived without text (upstream #12505,
// openai-completions.ts). The port decoded only the field and details kinds, so
// a stored opaque signature was replayed as no reasoning at all.
func TestConvertOpenAICompletionsMessagesReplaysReasoningOpaque(t *testing.T) {
	model := testOpenAIModel()
	model.Provider = "github-copilot"
	compat := DetectOpenAICompletionsCompat(model)

	// Text and opaque together: both are replayed.
	opaqueWithText := new(`{"field":"reasoning_text","reasoning_opaque":"opaque-state"}`)
	messages := []Message{&AssistantMessage{
		Content: ContentList{
			ThinkingContent{Thinking: "think", ThinkingSignature: opaqueWithText},
			TextContent{Text: "answer"},
		},
		API: APIOpenAICompletions, Provider: "github-copilot", Model: "gpt-5",
		StopReason: StopStop, Timestamp: 1,
	}}
	params := ConvertOpenAICompletionsMessages(model, TranscriptContext{Messages: messages}, compat, nil)
	if len(params) != 1 {
		t.Fatalf("params = %+v", params)
	}
	assistant := params[0]
	if assistant.ReasoningText == nil || *assistant.ReasoningText != "think" {
		t.Fatalf("reasoning_text = %v", assistant.ReasoningText)
	}
	if assistant.ReasoningOpaque == nil || *assistant.ReasoningOpaque != "opaque-state" {
		t.Fatalf("reasoning_opaque = %v", assistant.ReasoningOpaque)
	}
	encoded, err := MarshalJSON(assistant)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"reasoning_opaque":"opaque-state"`) {
		t.Fatalf("wire = %s", encoded)
	}

	// Opaque without text: replayed alone, with no reasoning field.
	opaqueOnly := new(`{"reasoning_opaque":"only-state"}`)
	messages = []Message{&AssistantMessage{
		Content: ContentList{
			ThinkingContent{Thinking: "", ThinkingSignature: opaqueOnly},
			TextContent{Text: "answer"},
		},
		API: APIOpenAICompletions, Provider: "github-copilot", Model: "gpt-5",
		StopReason: StopStop, Timestamp: 1,
	}}
	params = ConvertOpenAICompletionsMessages(model, TranscriptContext{Messages: messages}, compat, nil)
	if len(params) != 1 {
		t.Fatalf("params = %+v", params)
	}
	assistant = params[0]
	if assistant.ReasoningOpaque == nil || *assistant.ReasoningOpaque != "only-state" {
		t.Fatalf("reasoning_opaque = %v", assistant.ReasoningOpaque)
	}
	if assistant.ReasoningText != nil || assistant.ReasoningContent != nil || assistant.Reasoning != nil {
		t.Fatalf("unexpected reasoning field: %s", mustMarshalJSON(assistant))
	}
}

// Reference: pi v1.10.0 (23b38e60d) api/openai-completions.ts:906-908 assigns
// `params.provider = model.compat.openRouterRouting` whenever the compat
// property is truthy, so an explicit empty object sends `"provider":{}` while
// an absent or null routing sends no provider member. The port skipped the
// empty object because it compared its serialization to "{}".
func TestOpenAICompletionsSendsConfiguredProviderRouting(t *testing.T) {
	build := func(routing *OpenRouterRouting) map[string]json.RawMessage {
		model := testOpenAIModel()
		model.Compat = &ModelCompat{OpenAICompletions: &OpenAICompletionsCompat{OpenRouterRouting: routing}}
		params, err := BuildOpenAICompletionsParams(model, TranscriptContext{Messages: []Message{
			&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
		}}, nil, nil, CacheRetentionNone, nil)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := MarshalJSON(params)
		if err != nil {
			t.Fatal(err)
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &members); err != nil {
			t.Fatal(err)
		}
		return members
	}

	if members := build(nil); members["provider"] != nil {
		t.Fatalf("absent routing sent provider = %s", members["provider"])
	}
	if members := build(&OpenRouterRouting{}); string(members["provider"]) != `{}` {
		t.Fatalf("empty routing provider = %s, want {}", members["provider"])
	}
	members := build(&OpenRouterRouting{RequireParameters: new(true)})
	if string(members["provider"]) != `{"require_parameters":true}` {
		t.Fatalf("provider = %s", members["provider"])
	}
}

// pi v1.10.0 (23b38e60d) packages/ai/src/api/openai-completions.ts:912-925:
// a JSON array is truthy in JavaScript, so vercelGatewayRouting only/order
// set to [] sends providerOptions.gateway with that empty array, while absent
// or null members send no providerOptions at all.
func TestOpenAICompletionsVercelGatewayRoutingKeepsEmptyArrays(t *testing.T) {
	build := func(routing *VercelGatewayRouting) json.RawMessage {
		t.Helper()
		model := testOpenAIModel()
		model.Compat = &ModelCompat{OpenAICompletions: &OpenAICompletionsCompat{VercelGatewayRouting: routing}}
		params, err := BuildOpenAICompletionsParams(model, TranscriptContext{Messages: []Message{
			&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
		}}, nil, nil, CacheRetentionNone, nil)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := MarshalJSON(params)
		if err != nil {
			t.Fatal(err)
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &members); err != nil {
			t.Fatal(err)
		}
		return members["providerOptions"]
	}
	for _, tc := range []struct {
		name    string
		routing *VercelGatewayRouting
		want    string
	}{
		{"only empty", &VercelGatewayRouting{Only: []string{}}, `{"gateway":{"only":[]}}`},
		{"order empty", &VercelGatewayRouting{Order: []string{}}, `{"gateway":{"order":[]}}`},
		{"both empty", &VercelGatewayRouting{Only: []string{}, Order: []string{}}, `{"gateway":{"only":[],"order":[]}}`},
		{"nil members", &VercelGatewayRouting{}, ""},
		{"absent pointer", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := string(build(tc.routing))
			if tc.want == "" {
				if got != "" && got != "null" {
					t.Fatalf("providerOptions = %s, want absent", got)
				}
				return
			}
			if got != tc.want {
				t.Fatalf("providerOptions = %s, want %s", got, tc.want)
			}
		})
	}
}

// pi v1.10.0 (23b38e60d) packages/ai/src/api/openai-completions.ts:115-127:
// hasToolHistory checks an assistant block by block.type === "toolCall". Go
// callers can hold a *ai.ToolCall in the transcript, which must count too.
func TestOpenAICompletionsRequiresToolsWithPointerToolHistory(t *testing.T) {
	transcript := NormalizeContext(Context{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
		&AssistantMessage{Content: []Content{&ToolCall{ID: "call-1", Name: "lookup", Arguments: json.RawMessage(`{"value":"a"}`)}}, Timestamp: 2},
	}})
	model := v152CompletionsModel("https://example.test/v1", &OpenAICompletionsCompat{RequiresToolsWithToolHistory: new(true)})
	resolved := GetOpenAICompletionsCompat(model)
	params, err := BuildOpenAICompletionsParams(model, transcript, &OpenAICompletionsOptions{
		CacheRetention: CacheRetentionNone,
	}, &resolved, CacheRetentionNone, nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := MarshalJSON(params)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"tools":[]`) {
		t.Fatalf("tools not sent with pointer tool history: %s", encoded)
	}
}

// pi v1.10.0 (23b38e60d) packages/ai/src/api/openai-completions.ts:1173-1177:
// convertMessages calls convertTools for a system message's added tools without
// catching, so an invalid grammar tool throws out of message conversion. The
// port discarded that error and sent a system message with no tools.
func TestOpenAICompletionsRejectsInvalidAddedTool(t *testing.T) {
	model := testOpenAIModel()
	model.Compat = &ModelCompat{OpenAICompletions: &OpenAICompletionsCompat{
		SupportsOpenAIGrammarTools:     new(true),
		SupportsMidConvoSystemMessages: new(true),
		SupportsMidConvoToolAdditions:  new(true),
	}}
	bad := Tool{
		Name: "bad", Description: "bad grammar tool", Parameters: json.RawMessage(`{"type":"object"}`),
		ConstrainedSampling: ConstrainedSamplingValue{Set: true, Config: &ConstrainedSamplingConfig{
			Type: "grammar", Variants: map[string]string{"openai_lark": ""},
		}},
	}
	context := TranscriptContext{Messages: []Message{
		&SystemMessage{Content: StringOrBlocks{Text: "sys"}, Timestamp: 1},
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 2},
		&SystemMessage{Content: StringOrBlocks{Text: "more tools"}, ToolsAdded: []Tool{bad}, Timestamp: 3},
	}}
	_, err := BuildOpenAICompletionsParams(model, context, nil, nil, CacheRetentionNone, nil)
	if err == nil || !strings.Contains(err.Error(), "no supported grammar variant") {
		t.Fatalf("err = %v, want the invalid grammar tool error", err)
	}
}

// pi v1.10.0 (23b38e60d) packages/ai/src/api/openai-completions-reasoning.ts:203-214:
// decodeLegacyToolCallReasoningDetail returns the JSON.parse'd object, so the
// replay keeps the source member order and accepts an escaped spelling of the
// type string. The port compared the raw type token, dropped an escaped value,
// and re-serialized a Go map alphabetically.
func TestLegacyEncryptedReasoningDetailPreservesJSON(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`{"data":"x","type":"reasoning.encrypted","id":"r"}`, `{"data":"x","type":"reasoning.encrypted","id":"r"}`},
		{`{"type":"reasoning\u002eencrypted","id":"r","data":"x"}`, `{"type":"reasoning.encrypted","id":"r","data":"x"}`},
		{`{"type":"reasoning.encrypted","id":"r","data":"x","extra":1.0}`, `{"type":"reasoning.encrypted","id":"r","data":"x","extra":1}`},
	} {
		got := parseLegacyEncryptedReasoningDetailJSON(tc.input)
		if string(got) != tc.want {
			t.Fatalf("parse(%s) = %s, want %s", tc.input, got, tc.want)
		}
	}
}
