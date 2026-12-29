package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// google-generative-ai tests keyed to upstream (google-generative-ai.ts +
// google-shared.ts).

func testGoogleModel() *Model {
	return &Model{
		ID: "gemini-2.5-flash", Name: "Gemini 2.5 Flash", API: APIGoogleGenerativeAI, Provider: "google",
		BaseURL:   "https://generativelanguage.googleapis.com/v1beta",
		Reasoning: true, Input: []string{"text", "image"},
		Cost:          ModelCost{ModelCostRates: ModelCostRates{Input: 0.3, Output: 2.5, CacheRead: 0.075}},
		ContextWindow: 1000000, MaxTokens: 65536,
	}
}

func TestGoogleThinkingLevelHelpers(t *testing.T) {
	// Gemini 3 models use the discrete level control.
	gemini3 := &Model{ID: "gemini-3-pro", Provider: "google", Reasoning: true}
	if !UsesGoogleThinkingLevel(gemini3) {
		t.Fatal("gemini-3-pro should use thinking levels")
	}
	if !UsesGoogleThinkingLevel(&Model{ID: "gemini-3.8-flash"}) ||
		!UsesGoogleThinkingLevel(&Model{ID: "gemini-4-argon"}) ||
		!UsesGoogleThinkingLevel(&Model{ID: "gemini-flash-latest"}) ||
		!UsesGoogleThinkingLevel(&Model{ID: "gemma-4-31b-it"}) {
		t.Fatal("pattern coverage")
	}
	if UsesGoogleThinkingLevel(testGoogleModel()) {
		t.Fatal("2.5-flash uses budgets, not levels")
	}
	// Reference: pi v1.10.0 (23b38e60d) api/google-shared.ts usesGoogleThinkingLevel
	// asks getGeminiMajorVersion, whose pattern admits a `-live-` segment
	// (`/gemini(?:-live)?-(\d+)/`), so a live model at major 4 or later uses the
	// discrete level control too. The port's own pattern required the digits right
	// after "gemini-", so a live Gemini 4 fell back to the token budget.
	for _, id := range []string{
		"gemini-live-4-flash",
		"randomprefix-gemini-live-4-argon",
		"gemini-10-pro",
	} {
		if !UsesGoogleThinkingLevel(&Model{ID: id}) {
			t.Fatalf("%s should use thinking levels", id)
		}
	}
	for _, id := range []string{"gemini-live-2.5-flash", "gemini-live-3.1-flash", "gemini", "gpt-4"} {
		if UsesGoogleThinkingLevel(&Model{ID: id}) {
			t.Fatalf("%s should use budgets", id)
		}
	}

	// thinkingLevelMap resolution, lowercased.
	model := &Model{ID: "gemini-3-pro", Provider: "google", Reasoning: true,
		ThinkingLevelMap: ThinkingLevelMap{ThinkMinimal: new("LOW")}}
	if level, err := ResolveGoogleThinkingLevel(model, ThinkMinimal); err != nil || level != "low" {
		t.Fatalf("resolved = %q, %v", level, err)
	}
	// Unsupported mapping errors.
	bad := &Model{ID: "m", Provider: "p", ThinkingLevelMap: ThinkingLevelMap{ThinkHigh: new("turbo")}}
	if _, err := ResolveGoogleThinkingLevel(bad, ThinkHigh); err == nil {
		t.Fatal("unsupported mapping must error")
	}

	// Budgets per model family.
	if budget := GetGoogleBudget(testGoogleModel(), ThinkMedium, nil); budget != 8192 {
		t.Fatalf("2.5-flash budget = %d", budget)
	}
	if budget := GetGoogleBudget(&Model{ID: "gemini-2.5-pro"}, ThinkHigh, nil); budget != 32768 {
		t.Fatalf("2.5-pro budget = %d", budget)
	}
	if budget := GetGoogleBudget(&Model{ID: "gemini-2.0-flash"}, ThinkHigh, nil); budget != -1 {
		t.Fatalf("unknown family budget = %d; want -1 (dynamic)", budget)
	}
	// Custom budgets win.
	custom := ThinkingBudgets{High: new(1234)}
	if budget := GetGoogleBudget(testGoogleModel(), ThinkHigh, &custom); budget != 1234 {
		t.Fatalf("custom budget = %d", budget)
	}

	// Tool call id requirements.
	if !RequiresToolCallID(&Model{ID: "claude-sonnet-4"}) || !RequiresToolCallID(&Model{ID: "gemini-3-pro"}) ||
		RequiresToolCallID(&Model{ID: "gemini-2.5-flash"}) || RequiresToolCallID(&Model{ID: "gemini-helium"}) {
		t.Fatal("tool call id requirements")
	}
	// Strict sampling only on Gemini 3+.
	if !SupportsGoogleStrictToolSampling(&Model{ID: "gemini-3.1-pro-preview"}) || SupportsGoogleStrictToolSampling(&Model{ID: "gemini-2.5-flash"}) {
		t.Fatal("strict sampling gate")
	}
}

// pi v1.11.0 (ab4f5645a) api/google-shared.ts usesGoogleThinkingLevel and
// requiresToolCallId: compat.thinkingConfig and compat.requiresToolCallId
// override the model ID fallback, including for IDs without a version.
func TestGoogleThinkingFlagsOverrideModelID(t *testing.T) {
	level, budget := "level", "budget"
	if !UsesGoogleThinkingLevel(&Model{ID: "gemini-helium", Compat: &ModelCompat{Google: &GoogleCompat{ThinkingConfig: &level}}}) {
		t.Error("compat thinkingConfig level must select thinking levels for gemini-helium")
	}
	if UsesGoogleThinkingLevel(&Model{ID: "gemini-4-argon", Compat: &ModelCompat{Google: &GoogleCompat{ThinkingConfig: &budget}}}) {
		t.Error("compat thinkingConfig budget must select token budgets for gemini-4-argon")
	}
	other := "other"
	if UsesGoogleThinkingLevel(&Model{ID: "gemini-3-pro", Compat: &ModelCompat{Google: &GoogleCompat{ThinkingConfig: &other}}}) {
		t.Error("only the literal level selects thinking levels")
	}

	requireID, noID := true, false
	helium := &Model{
		ID: "gemini-helium", Provider: "google",
		Compat: &ModelCompat{Google: &GoogleCompat{RequiresToolCallID: &requireID}},
	}
	if !RequiresToolCallID(helium) {
		t.Error("compat requiresToolCallId true must send tool call IDs for gemini-helium")
	}
	messages := []Message{
		&AssistantMessage{
			Content: ContentList{ToolCall{ID: "call|1", Name: "read", Arguments: json.RawMessage(`{}`)}},
			API:     APIGoogleGenerativeAI, Provider: "google", Model: "gemini-helium",
			StopReason: StopToolUse,
		},
		&ToolResultMessage{
			ToolCallID: "call|1", ToolName: "read",
			Content: UserContentList{TextContent{Text: "ok"}},
		},
	}
	contents, err := ConvertGoogleMessages(helium, TranscriptContext{Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	call := contents[0].Parts[0].FunctionCall
	if call == nil || call.ID != "call_1" {
		t.Fatalf("functionCall = %+v, want normalized id call_1", call)
	}
	response := contents[1].Parts[0].FunctionResponse
	if response == nil || response.ID != "call_1" {
		t.Fatalf("functionResponse = %+v, want normalized id call_1", response)
	}
	if RequiresToolCallID(&Model{ID: "gemini-4-argon", Compat: &ModelCompat{Google: &GoogleCompat{RequiresToolCallID: &noID}}}) {
		t.Error("compat requiresToolCallId false must drop tool call IDs for gemini-4-argon")
	}
}

// pi v1.11.0 (ab4f5645a) api/google-shared.ts: the simple stream chooses
// thinkingLevel or thinkingBudget from compat.thinkingConfig, not the model ID.
func TestGoogleSimpleStreamHonorsCompatThinkingConfig(t *testing.T) {
	level, budget := "level", "budget"
	high := 1234
	cases := []struct {
		name       string
		id         string
		format     string
		reasoning  ThinkingLevel
		mapValue   ThinkingLevelMap
		budgets    *ThinkingBudgets
		wantLevel  string
		wantBudget *int
	}{
		{name: "level on versionless id", id: "gemini-helium", format: level, reasoning: ThinkMinimal,
			mapValue: ThinkingLevelMap{ThinkMinimal: new("minimal")}, wantLevel: "MINIMAL"},
		{name: "budget on gemini 4", id: "gemini-4-argon", format: budget, reasoning: ThinkHigh,
			budgets: &ThinkingBudgets{High: &high}, wantBudget: &high},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var capture map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&capture); err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}` + "\n\n"))
			}))
			defer server.Close()
			model := &Model{
				ID: tc.id, API: APIGoogleGenerativeAI, Provider: "google", BaseURL: server.URL,
				Reasoning: true, MaxTokens: 4096, ContextWindow: 1000, ThinkingLevelMap: tc.mapValue,
				Compat: &ModelCompat{Google: &GoogleCompat{ThinkingConfig: &tc.format}},
			}
			stream := StreamGoogleGenerativeAISimple(model, TranscriptContext{Messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
			}}, &SimpleStreamOptions{APIKey: "k", Reasoning: tc.reasoning, ThinkingBudgets: tc.budgets})
			if _, err := stream.Result(context.Background()); err != nil {
				t.Fatal(err)
			}
			config, ok := capture["generationConfig"].(map[string]any)
			if !ok {
				t.Fatalf("captured = %#v", capture)
			}
			thinking, ok := config["thinkingConfig"].(map[string]any)
			if !ok {
				t.Fatalf("thinkingConfig = %#v", config["thinkingConfig"])
			}
			if tc.wantLevel != "" {
				if thinking["thinkingLevel"] != tc.wantLevel {
					t.Fatalf("thinkingLevel = %#v, want %s", thinking["thinkingLevel"], tc.wantLevel)
				}
				if _, present := thinking["thinkingBudget"]; present {
					t.Fatalf("thinkingBudget present with level: %#v", thinking)
				}
			}
			if tc.wantBudget != nil {
				if thinking["thinkingBudget"] != float64(*tc.wantBudget) {
					t.Fatalf("thinkingBudget = %#v, want %d", thinking["thinkingBudget"], *tc.wantBudget)
				}
				if _, present := thinking["thinkingLevel"]; present {
					t.Fatalf("thinkingLevel present with budget: %#v", thinking)
				}
			}
		})
	}
}

func TestGoogleThoughtSignatureRetention(t *testing.T) {
	// Valid base64 signature retained; invalid dropped.
	if got := resolveThoughtSignature(true, "c2lnbmF0dXJl"); got != "c2lnbmF0dXJl" {
		t.Fatalf("valid signature dropped: %q", got)
	}
	if got := resolveThoughtSignature(true, "not-base64!!"); got != "" {
		t.Fatalf("invalid signature kept: %q", got)
	}
	if got := resolveThoughtSignature(false, "c2lnbmF0dXJl"); got != "" {
		t.Fatalf("cross-model signature kept: %q", got)
	}
	// Length not a multiple of 4 is invalid.
	if got := resolveThoughtSignature(true, "abc"); got != "" {
		t.Fatalf("odd-length signature kept: %q", got)
	}
	// Streaming retention: keep the last non-empty value.
	incoming := "bmV3"
	if got := RetainThoughtSignature("b2xk", &incoming); got != "bmV3" {
		t.Fatalf("retain = %q", got)
	}
	if got := RetainThoughtSignature("b2xk", nil); got != "b2xk" {
		t.Fatalf("retain existing = %q", got)
	}
}

func TestConvertGoogleMessages(t *testing.T) {
	model := testGoogleModel()
	messages := []Message{
		&SystemMessage{Content: StringOrBlocks{Text: "be brief"}, Timestamp: 0},
		&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
		&AssistantMessage{
			Content: ContentList{
				ThinkingContent{Thinking: "pondering", ThinkingSignature: new("c2lnbmF0dXJl")},
				ToolCall{ID: "call_1", Name: "bash", Arguments: json.RawMessage(`{"cmd":"ls"}`)},
			},
			API: APIGoogleGenerativeAI, Provider: "google", Model: "gemini-2.5-flash",
			StopReason: StopToolUse, Timestamp: 2,
		},
		&ToolResultMessage{
			ToolCallID: "call_1", ToolName: "bash",
			Content: UserContentList{TextContent{Text: "out"}}, Timestamp: 3,
		},
	}
	contents, err := ConvertGoogleMessages(model, TranscriptContext{Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	// The leading system message is excluded (sent as systemInstruction).
	if len(contents) != 3 {
		t.Fatalf("contents = %d", len(contents))
	}
	if contents[0].Role != "user" || contents[1].Role != "model" || contents[2].Role != "user" {
		t.Fatalf("roles = %s/%s/%s", contents[0].Role, contents[1].Role, contents[2].Role)
	}
	// Same-model thinking stays a thought part with its signature.
	if len(contents[1].Parts) != 2 {
		t.Fatalf("model parts = %+v", contents[1].Parts)
	}
	thought := contents[1].Parts[0]
	if thought.Thought == nil || !*thought.Thought || thought.ThoughtSignature == nil || *thought.ThoughtSignature != "c2lnbmF0dXJl" {
		t.Fatalf("thought part = %+v", thought)
	}
	if contents[1].Parts[1].FunctionCall == nil || contents[1].Parts[1].FunctionCall.Name != "bash" {
		t.Fatalf("function call part = %+v", contents[1].Parts[1])
	}
	// Tool result → functionResponse with the output key.
	response := contents[2].Parts[0].FunctionResponse
	if response == nil || response.Name != "bash" || !strings.Contains(string(response.Response), `"output":"out"`) {
		t.Fatalf("function response = %+v", response)
	}

	// Consecutive tool results merge into one user turn.
	messages = append(messages, &ToolResultMessage{
		ToolCallID: "call_2", ToolName: "bash",
		Content: UserContentList{TextContent{Text: "out2"}}, Timestamp: 4,
	})
	contents, err = ConvertGoogleMessages(model, TranscriptContext{Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	last := contents[len(contents)-1]
	if last.Role != "user" || len(last.Parts) != 2 {
		t.Fatalf("merged turn = %+v", last)
	}
}

// Upstream google-shared.ts sanitizes IDs with a non-Unicode regex over UTF-16 code units.
func TestConvertGoogleMessagesNormalizesAstralToolCallIDLikeJavaScript(t *testing.T) {
	model := testGoogleModel()
	model.ID = "gemini-3-pro"
	messages := []Message{&AssistantMessage{
		Content: ContentList{ToolCall{ID: "call|item😀", Name: "read", Arguments: json.RawMessage(`{}`)}},
		API:     APIGoogleGenerativeAI, Provider: model.Provider, Model: "gemini-2.5-flash",
		StopReason: StopToolUse,
	}}
	contents, err := ConvertGoogleMessages(model, TranscriptContext{Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	got := contents[0].Parts[0].FunctionCall.ID
	if got != "call_item__" {
		t.Fatalf("normalized id = %q; want JS UTF-16 replacement result %q", got, "call_item__")
	}
}

func TestConvertGoogleMessagesCrossModelThinking(t *testing.T) {
	model := testGoogleModel()
	// Thinking from a DIFFERENT model is dropped entirely (v1.4.0 #11000), so an
	// assistant message that contains only thinking has no content left.
	messages := []Message{
		&AssistantMessage{
			Content: ContentList{
				ThinkingContent{Thinking: "other model reasoning", ThinkingSignature: new("c2lnbmF0dXJl")},
			},
			// A DIFFERENT model id: isSameProviderAndModel is false, so the
			// thinking cannot be replayed (google-shared.ts:286). Naming the
			// fixture's own model here made the test assert an impossible drop.
			API: APIGoogleGenerativeAI, Provider: "google", Model: "gemini-3-pro",
			StopReason: StopStop, Timestamp: 1,
		},
	}
	contents, err := ConvertGoogleMessages(model, TranscriptContext{Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	if len(contents) != 0 {
		t.Fatalf("cross-model thinking was not dropped: %+v", contents)
	}
}

// pi v1.10.0 23b38e60d api/google-shared.ts resolveGoogleThinkingLevel
// interpolates String(mapped) in the unsupported-level error: an absent map
// entry reads "undefined" and an explicit null reads "null".
func TestResolveGoogleThinkingLevelErrorNamesMissingAndNullMapping(t *testing.T) {
	cases := []struct {
		name     string
		mapValue ThinkingLevelMap
		want     string
	}{
		{name: "missing", want: "Unsupported Google thinking level mapping for p/m: off -> undefined"},
		{name: "null", mapValue: ThinkingLevelMap{ThinkOff: nil}, want: "Unsupported Google thinking level mapping for p/m: off -> null"},
		{name: "mapped", mapValue: ThinkingLevelMap{ThinkOff: new("turbo")}, want: "Unsupported Google thinking level mapping for p/m: off -> turbo"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model := &Model{ID: "m", Provider: "p", ThinkingLevelMap: tc.mapValue}
			_, err := ResolveGoogleThinkingLevel(model, ThinkOff)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

// pi v1.10.0 23b38e60d api/google-shared.ts
// getDisabledGoogleThinkingConfig throws when the clamped fallback maps to an
// unsupported Google level; the port caught the error and sent thinkingBudget 0.
func TestBuildGoogleParamsDisabledThinkingPropagatesResolveError(t *testing.T) {
	model := &Model{
		ID: "gemini-3-pro", Provider: "google", API: APIGoogleGenerativeAI, Reasoning: true,
		Input: []string{"text"},
		ThinkingLevelMap: ThinkingLevelMap{
			ThinkOff: nil, ThinkMinimal: nil, ThinkLow: new("turbo"),
		},
	}
	ctx := TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}
	_, err := BuildGoogleParams(model, ctx, &GoogleOptions{Thinking: &GoogleThinkingOption{Enabled: false}})
	want := "Unsupported Google thinking level mapping for google/gemini-3-pro: low -> turbo"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

// pi v1.10.0 23b38e60d api/google-shared.ts convertMessages spreads
// `...(requiresToolCallId(model.id) ? { id: block.id } : {})` for calls and
// responses, so an explicit empty tool id must stay on the wire.
func TestGoogleToolIDsKeepExplicitEmptyID(t *testing.T) {
	model := &Model{ID: "gemini-3-pro", Provider: "google", API: APIGoogleGenerativeAI, Input: []string{"text"}}
	messages := []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
		&AssistantMessage{
			Content: ContentList{ToolCall{ID: "", Name: "lookup", Arguments: json.RawMessage(`{}`)}},
			API:     APIGoogleGenerativeAI, Provider: "google", Model: "gemini-3-pro",
			StopReason: StopToolUse, Timestamp: 2,
		},
		&ToolResultMessage{
			ToolCallID: "", ToolName: "lookup",
			Content: UserContentList{TextContent{Text: "ok"}}, Timestamp: 3,
		},
	}
	contents, err := ConvertGoogleMessages(model, TranscriptContext{Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	params := &GoogleGenerateContentParams{Contents: contents}
	dev, err := marshalGoogleDeveloperRequest(params)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"functionCall":{"args":{},"id":"","name":"lookup"}`,
		`"functionResponse":{"name":"lookup","response":{"output":"ok"},"id":""}`,
	} {
		if !strings.Contains(string(dev), want) {
			t.Fatalf("developer body = %s, want %s", dev, want)
		}
	}
	vertex, err := marshalGoogleVertexRequest(params)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"functionCall":{"name":"lookup","args":{},"id":""}`,
		`"functionResponse":{"id":"","name":"lookup","response":{"output":"ok"}}`,
	} {
		if !strings.Contains(string(vertex), want) {
			t.Fatalf("vertex body = %s, want %s", vertex, want)
		}
	}
	payload, err := googleSDKPayload(model, params)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"functionCall":{"name":"lookup","args":{},"id":""}`,
		`"functionResponse":{"name":"lookup","response":{"output":"ok"},"id":""}`,
	} {
		if !strings.Contains(string(payload), want) {
			t.Fatalf("hook payload = %s, want %s", payload, want)
		}
	}
}

func TestBuildGoogleParams(t *testing.T) {
	model := testGoogleModel()
	tool := Tool{Name: "read_file", Description: "Reads", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}
	ctx := NormalizeContext(Context{
		SystemPrompt: new("sys"),
		Messages:     []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
		Tools:        []Tool{tool},
	})
	budget := 4096
	params, err := BuildGoogleParams(model, ctx, &GoogleOptions{
		Temperature: new(0.5),
		Thinking:    &GoogleThinkingOption{Enabled: true, BudgetTokens: &budget},
	})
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
	if !strings.Contains(string(probe["systemInstruction"]), `"text":"sys"`) {
		t.Fatalf("systemInstruction = %s", probe["systemInstruction"])
	}
	if !strings.Contains(string(probe["tools"]), `"parametersJsonSchema"`) {
		t.Fatalf("tools = %s", probe["tools"])
	}
	if !strings.Contains(string(probe["generationConfig"]), `"thinkingBudget":4096`) ||
		!strings.Contains(string(probe["generationConfig"]), `"includeThoughts":true`) {
		t.Fatalf("generationConfig = %s", probe["generationConfig"])
	}
	if !strings.Contains(string(probe["generationConfig"]), `"temperature":0.5`) {
		t.Fatalf("temperature missing: %s", probe["generationConfig"])
	}
}

func TestMapGoogleStopReasonAndToolChoice(t *testing.T) {
	mapped := func(reason string) StopReason {
		stop, err := MapGoogleStopReason(reason)
		if err != nil {
			t.Fatalf("%s: %v", reason, err)
		}
		return stop
	}
	if mapped("STOP") != StopStop || mapped("MAX_TOKENS") != StopLength {
		t.Fatal("basic mapping")
	}
	// D782: the full SDK error enum. `MISSING_THOUGHT_SIGNATURE`, `MALFORMED_RESPONSE`,
	// `ESCALATION`, `PUP_LIMITED_DISABLED` and `MODEL_ARMOR` were missing from the
	// switch, so pier returned "Unhandled stop reason" and aborted the stream where
	// the reference records the reason and reports StopError (#12622).
	for _, safety := range []string{
		"SAFETY", "RECITATION", "MALFORMED_FUNCTION_CALL", "NO_IMAGE",
		"MISSING_THOUGHT_SIGNATURE", "MALFORMED_RESPONSE", "ESCALATION",
		"PUP_LIMITED_DISABLED", "MODEL_ARMOR",
		"BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT",
		"IMAGE_RECITATION", "IMAGE_OTHER", "FINISH_REASON_UNSPECIFIED", "OTHER", "LANGUAGE",
		"UNEXPECTED_TOOL_CALL", "TOO_MANY_TOOL_CALLS",
	} {
		if mapped(safety) != StopError {
			t.Fatalf("%s should map to error", safety)
		}
	}
	// Upstream google-shared.ts mapStopReason (v1.5.0) throws outside the SDK enum.
	if _, err := MapGoogleStopReason("NEW_THING"); err == nil || err.Error() != "Unhandled stop reason: NEW_THING" {
		t.Fatalf("unknown reason error = %v", err)
	}
	if MapGoogleToolChoice("any") != "ANY" || MapGoogleToolChoice("none") != "NONE" || MapGoogleToolChoice("auto") != "AUTO" {
		t.Fatal("tool choice mapping")
	}
	// Strict tools force VALIDATED mode; explicit none/any win.
	strictTool := Tool{Name: "t", Description: "", Parameters: json.RawMessage(`{"type":"object","properties":{}}`),
		ConstrainedSampling: ConstrainedSamplingValue{Set: true, Config: &ConstrainedSamplingConfig{Type: "json_schema", Strict: "prefer"}}}
	plainTool := Tool{Name: "p", Description: "", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}
	if mode := ResolveGoogleFunctionCallingMode([]Tool{strictTool}, "", true); mode != "VALIDATED" {
		t.Fatalf("strict mode = %q", mode)
	}
	if mode := ResolveGoogleFunctionCallingMode([]Tool{plainTool}, "", true); mode != "" {
		t.Fatalf("plain mode = %q", mode)
	}
	if mode := ResolveGoogleFunctionCallingMode([]Tool{strictTool}, "none", true); mode != "NONE" {
		t.Fatalf("none mode = %q", mode)
	}
}

// Mirrors streamed text-block accumulation in
// packages/ai/src/api/google-generative-ai.ts.
func TestStreamGoogleTextDeltasAvoidPrefixCopies(t *testing.T) {
	const chunks = 512
	delta := strings.Repeat("x", 128)
	var body strings.Builder
	for index := range chunks {
		finish := ""
		if index == chunks-1 {
			finish = `,"finishReason":"STOP"`
		}
		body.WriteString(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"`)
		body.WriteString(delta)
		body.WriteString(`"}]}`)
		body.WriteString(finish)
		body.WriteString(`}]}`)
		body.WriteString("\n\n")
	}
	bodyText := body.String()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(bodyText))
	}))
	defer server.Close()

	model := testGoogleModel()
	model.BaseURL = server.URL
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	message, err := StreamGoogleGenerativeAI(model, NormalizeContext(Context{}), &GoogleOptions{
		APIKey: "k",
	}).Result(context.Background())
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("stream result: %v", err)
	}
	want := strings.Repeat(delta, chunks)
	if len(message.Content) != 1 {
		t.Fatalf("content = %+v, want one block", message.Content)
	}
	if text, ok := message.Content[0].(TextContent); !ok || text.Text != want {
		t.Fatalf("text = %T length %d, want %d bytes", message.Content[0], len(text.Text), len(want))
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("streaming %d bytes of Google text allocated %d bytes", len(want), allocated)
	// The race detector adds allocator overhead here; keep headroom above it
	// while staying below the repeated-prefix implementation's ~256x copy cost.
	if allocated > uint64(len(want))*128 {
		t.Fatalf("streaming %d bytes allocated %d bytes, want less than %d", len(want), allocated, len(want)*128)
	}
}

// Reference: pi v1.12.0 (145f6b3a1) @google/genai processStreamResponse trims a
// chunk's data with String.prototype.trim, which strips a leading U+FEFF and
// keeps a trailing U+0085; strings.TrimSpace does the opposite.
func TestStreamGoogleChunkDataUsesJavaScriptTrim(t *testing.T) {
	chunk := `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`
	for _, tc := range []struct {
		name    string
		payload string
		wantErr bool
	}{
		{name: "leading BOM", payload: "\uFEFF" + chunk},
		{name: "trailing NEL", payload: chunk + "\u0085", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("data: " + tc.payload + "\n\n"))
			}))
			defer server.Close()
			model := testGoogleModel()
			model.BaseURL = server.URL
			stream := StreamGoogleGenerativeAI(model, NormalizeContext(Context{}), &GoogleOptions{APIKey: "k"})
			msg, _ := stream.Result(context.Background())
			if tc.wantErr {
				if msg.StopReason != StopError {
					t.Fatalf("stopReason = %s, message = %+v; want a parse error", msg.StopReason, msg)
				}
				return
			}
			if msg.StopReason != StopStop || len(msg.Content) != 1 || msg.Content[0].(TextContent).Text != "ok" {
				t.Fatalf("message = %+v; want the parsed ok text", msg)
			}
		})
	}
}

func TestStreamGoogleGenerativeAI(t *testing.T) {
	chunks := []string{
		`{"responseId":"resp_1","candidates":[{"content":{"role":"model","parts":[{"text":"think","thought":true,"thoughtSignature":"c2lnbmF0dXJl"}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"ing","thought":true}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"Hello"}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"bash","args":{"cmd":"ls"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":10,"thoughtsTokenCount":5,"cachedContentTokenCount":40,"totalTokenCount":115}}`,
		`[DONE]`,
	}
	var chunksOut []string
	for _, chunk := range chunks {
		chunksOut = append(chunksOut, "data: "+chunk+"\n\n")
	}
	var capturedPath, capturedKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedKey = r.Header.Get("x-goog-api-key")
		for _, chunk := range chunksOut {
			_, _ = w.Write([]byte(chunk))
		}
	}))
	defer server.Close()

	model := testGoogleModel()
	model.BaseURL = server.URL
	var providerEventCount int
	stream := StreamGoogleGenerativeAI(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &GoogleOptions{
		APIKey: "k",
		OnProviderStreamEvent: func(data json.RawMessage, eventModel *Model) {
			if eventModel != model || !json.Valid(data) {
				t.Errorf("provider callback data/model = %s/%p", data, eventModel)
			}
			providerEventCount++
		}})

	var thinking, text string
	for {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		if event.Type == EventThinkingDelta {
			thinking += event.Delta
		}
		if event.Type == EventTextDelta {
			text += event.Delta
		}
	}
	if thinking != "thinking" || text != "Hello" {
		t.Fatalf("thinking=%q text=%q", thinking, text)
	}
	if capturedKey != "k" || !strings.Contains(capturedPath, ":streamGenerateContent") {
		t.Fatalf("request = %s key=%s", capturedPath, capturedKey)
	}
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Tool call upgrades STOP → toolUse.
	if msg.StopReason != StopToolUse {
		t.Fatalf("stopReason = %s", msg.StopReason)
	}
	if providerEventCount != 4 {
		t.Fatalf("provider callback count = %d; want 4", providerEventCount)
	}
	// Usage: input excludes cached tokens; output includes thoughts.
	if msg.Usage.Input != 60 || msg.Usage.Output != 15 || msg.Usage.CacheRead != 40 || msg.Usage.TotalTokens != 115 {
		t.Fatalf("usage = %+v", msg.Usage)
	}
	if msg.Usage.Reasoning == nil || *msg.Usage.Reasoning != 5 {
		t.Fatalf("reasoning = %v", msg.Usage.Reasoning)
	}
	// The thinking block retains its signature from the first delta.
	var thoughtPart *ThinkingContent
	for _, block := range msg.Content {
		if thinking, ok := block.(ThinkingContent); ok {
			copy := thinking
			thoughtPart = &copy
		}
	}
	if thoughtPart == nil || thoughtPart.ThinkingSignature == nil || *thoughtPart.ThinkingSignature != "c2lnbmF0dXJl" {
		t.Fatalf("thinking = %+v", thoughtPart)
	}
	// The stream started with the responseId.
	if msg.ResponseID == nil || *msg.ResponseID != "resp_1" {
		t.Fatalf("responseId = %v", msg.ResponseID)
	}
}

func TestStreamGoogleGenerativeAIErrors(t *testing.T) {
	t.Run("missing api key", func(t *testing.T) {
		stream := StreamGoogleGenerativeAI(testGoogleModel(), NormalizeContext(Context{}), &GoogleOptions{})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopError || *msg.ErrorMessage != "No API key for provider: google" {
			t.Fatalf("message = %+v", msg)
		}
	})
	t.Run("safety finish reason", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"x\"}]},\"finishReason\":\"SAFETY\"}]}\n\n"))
		}))
		defer server.Close()
		model := testGoogleModel()
		model.BaseURL = server.URL
		stream := StreamGoogleGenerativeAI(model, NormalizeContext(Context{}), &GoogleOptions{APIKey: "k"})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopError || !strings.Contains(*msg.ErrorMessage, "Provider stopped with: SAFETY") {
			t.Fatalf("message = %+v", msg)
		}
	})
	t.Run("no finish reason", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"x\"}]}}]}\n\n"))
		}))
		defer server.Close()
		model := testGoogleModel()
		model.BaseURL = server.URL
		stream := StreamGoogleGenerativeAI(model, NormalizeContext(Context{}), &GoogleOptions{APIKey: "k"})
		msg, _ := stream.Result(context.Background())
		if msg.StopReason != StopError || !strings.Contains(*msg.ErrorMessage, "without a finish reason") {
			t.Fatalf("message = %+v", msg)
		}
	})
}

// A whitespace-only tool result counts as no text, so the function response
// carries the empty value (or the image placeholder) instead of the whitespace,
// which some providers reject. Upstream v1.4.0 4dd2b149d (issue #8720) changed
// google-shared.ts's hasText to `textResult.trim().length > 0`.
func TestConvertGoogleMessagesWhitespaceToolResultHasNoText(t *testing.T) {
	model := testGoogleModel()
	for _, text := range []string{"", " ", "\r\n", "\n\n\t ", "\u00A0", "\uFEFF"} {
		messages := []Message{&ToolResultMessage{
			ToolCallID: "call_1", ToolName: "bash",
			Content: UserContentList{TextContent{Text: text}}, Timestamp: 1,
		}}
		contents, err := ConvertGoogleMessages(model, TranscriptContext{Messages: messages})
		if err != nil {
			t.Fatal(err)
		}
		response := contents[0].Parts[0].FunctionResponse
		if response == nil || string(response.Response) != `{"output":""}` {
			t.Fatalf("function response for %q = %+v; want an empty output", text, response)
		}
	}
	// Visible text travels verbatim, surrounding whitespace included.
	messages := []Message{&ToolResultMessage{
		ToolCallID: "call_1", ToolName: "bash",
		Content: UserContentList{TextContent{Text: " \r\nout\r\n "}}, Timestamp: 1,
	}}
	contents, err := ConvertGoogleMessages(model, TranscriptContext{Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(contents[0].Parts[0].FunctionResponse.Response); got != `{"output":" \r\nout\r\n "}` {
		t.Fatalf("function response = %s; want the text verbatim", got)
	}
}

// Upstream gates a streamed part on `part.text !== undefined`
// (packages/ai/src/api/google-generative-ai.ts), so a part that carries only
// `thought: true` starts no block and emits no delta. The port also entered on
// the thought flag, which created an empty thinking block and a zero-length
// thinking_delta for such a part.
func TestStreamGoogleIgnoresThoughtOnlyPart(t *testing.T) {
	chunks := []string{
		`{"candidates":[{"content":{"role":"model","parts":[{"thought":true}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}]}`,
		`[DONE]`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, chunk := range chunks {
			_, _ = w.Write([]byte("data: " + chunk + "\n\n"))
		}
	}))
	defer server.Close()

	model := testGoogleModel()
	model.BaseURL = server.URL
	stream := StreamGoogleGenerativeAI(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &GoogleOptions{APIKey: "k"})

	var types []string
	for {
		event, ok := stream.Next(context.Background())
		if !ok {
			break
		}
		types = append(types, event.Type)
	}
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range msg.Content {
		if _, ok := block.(ThinkingContent); ok {
			t.Fatalf("content = %+v, want no thinking block", msg.Content)
		}
	}
	want := []string{"start", "text_start", "text_delta", "text_end", "done"}
	if !slices.Equal(types, want) {
		t.Fatalf("events = %v, want %v", types, want)
	}
}

// TestGooglePartKeepsItsContentOnAWrongTypedSibling covers a streamed response
// part. The reference reads an already-parsed SDK object, where a wrong-typed
// member stays as it arrived and is simply truthy or not, so the part and its
// text still reach the caller. The port decoded into a typed struct, and one bad
// member failed the whole part; the stream loop then drops a chunk it cannot
// decode, so the model's text or function call was lost with it.
func TestGooglePartKeepsItsContentOnAWrongTypedSibling(t *testing.T) {
	for _, testCase := range []struct {
		name string
		wire string
		text string
		call bool
	}{
		{"plain text", `{"text":"hello"}`, "hello", false},
		{"string thought", `{"text":"hello","thought":"notabool"}`, "hello", false},
		{"numeric signature", `{"text":"hello","thoughtSignature":123}`, "hello", false},
		{"numeric thought on a call", `{"functionCall":{"name":"f","args":{}},"thought":1}`, "", true},
		{"array signature on inline data", `{"inlineData":{"mimeType":"a","data":"b"},"thoughtSignature":[]}`, "", false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var part GooglePart
			if err := json.Unmarshal([]byte(testCase.wire), &part); err != nil {
				t.Fatalf("a wrong-typed member must not fail the part: %v", err)
			}
			if part.Text != testCase.text {
				t.Fatalf("Text = %q, want %q", part.Text, testCase.text)
			}
			if (part.FunctionCall != nil) != testCase.call {
				t.Fatalf("FunctionCall present = %v, want %v", part.FunctionCall != nil, testCase.call)
			}
		})
	}
	// A well-formed part is unchanged, including the presence flags the
	// thinking classification reads.
	var part GooglePart
	if err := json.Unmarshal([]byte(`{"text":"","thought":true}`), &part); err != nil {
		t.Fatal(err)
	}
	if !part.HasText() || part.Thought == nil || !*part.Thought {
		t.Fatalf("well-formed part changed: %+v", part)
	}
}

// google-shared.ts:182 returns geminiMajorVersion >= 3 when the version PARSED and
// true only when the regex found nothing. The port returned 0 for "no match" and
// treated 0 as unknown too, so a model whose id legitimately parses to major 0
// ("gemini-0", and any id beginning that way) reported multimodal support the
// reference denies, and its image tool results went out with an inline part the
// reference omits.
func TestGoogleMultimodalResponseDistinguishesVersionZero(t *testing.T) {
	if supportsMultimodalFunctionResponse("gemini-0") {
		t.Error("gemini-0 parses to major 0, so the reference reports no multimodal support")
	}
	// The unmatched case still defaults to support.
	if !supportsMultimodalFunctionResponse("gemini") {
		t.Error("a model id the pattern does not match must default to support")
	}
	if !supportsMultimodalFunctionResponse("x-gemini-3") {
		t.Error("an id the pattern does not match at the start must default to support")
	}
	// A digit run too large for int64 is still a MATCH: the reference parses it with
	// Number.parseInt, which yields a large float (1e20 for
	// "gemini-99999999999999999999"), and google-shared.ts:182-188 answers
	// `major >= 3` when the pattern matched. So a huge version reports multimodal
	// support, the same as any other 3+. The port's strconv.Atoi errored and took
	// that for "pattern did not match", which happens to reach the SAME answer via
	// the unmatched default — the two paths differ only for the sibling question
	// of whether the version parsed at all, which is why this is asserted through
	// getGeminiMajorVersion as well.
	// The observable difference is SupportsGoogleStrictToolSampling, which gates on
	// `matched && major >= 3` (google-shared.ts:462-466): with Atoi erroring it
	// answered false, and the reference answers true.
	for _, id := range []string{"gemini-99999999999999999999", "gemini-9223372036854775808"} {
		if major, matched := getGeminiMajorVersion(id); !matched || major < 3 {
			t.Errorf("%s: major = %d matched = %v, want a parsed version 3 or above", id, major, matched)
		}
		if !SupportsGoogleStrictToolSampling(&Model{ID: id}) {
			t.Errorf("%s parses to a version 3 or above, so strict tool sampling is supported", id)
		}
		if !supportsMultimodalFunctionResponse(id) {
			t.Errorf("%s parses to a version 3 or above, so the reference reports multimodal support", id)
		}
	}
}

// pi v1.7.0 google-shared.ts formatGooglePromptBlockError.
func TestGooglePromptBlockErrorFormat(t *testing.T) {
	got := googlePromptBlockError("Google", "SAFETY", "Blocked for safety", []string{"HARM_CATEGORY_X (HIGH)"})
	want := "Google prompt blocked: SAFETY. Blocked for safety. Safety rating: HARM_CATEGORY_X (HIGH)"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := googlePromptBlockError("Google Vertex", "", "", []string{"a", "b"}); got != "Google Vertex prompt blocked: unknown reason. Safety ratings: a, b" {
		t.Fatalf("got %q", got)
	}
}

// pi v1.6.1 google-shared.ts: a prefixed Gemini id still counts as Gemini 3+,
// and compat.supportsStrictMode overrides the id detection (#12321).
func TestGoogleStrictToolSamplingCompatAndPrefix(t *testing.T) {
	if !SupportsGoogleStrictToolSampling(&Model{ID: "vendor-gemini-4-argon"}) {
		t.Error("a prefixed Gemini 4 id must support strict tools")
	}
	off, on := false, true
	if SupportsGoogleStrictToolSampling(&Model{ID: "gemini-3-pro", Compat: &ModelCompat{Google: &GoogleCompat{SupportsStrictMode: &off}}}) {
		t.Error("compat false must override the id")
	}
	if !SupportsGoogleStrictToolSampling(&Model{ID: "custom", Compat: &ModelCompat{Google: &GoogleCompat{SupportsStrictMode: &on}}}) {
		t.Error("compat true must override the id")
	}
}

// pi v1.6.1 google-shared.ts (#12184): xhigh is a Google thinking level, and
// budget-based models use the high budget for it.
func TestGoogleXHighThinkingLevel(t *testing.T) {
	model := &Model{ID: "gemini-4-argon", Provider: "google"}
	level, err := ResolveGoogleThinkingLevel(model, ThinkXHigh)
	if err != nil || ToGoogleThinkingLevel(level) != GoogleThinkingXHigh {
		t.Fatalf("level = %q, err = %v", level, err)
	}
	pro := &Model{ID: "gemini-2.5-pro"}
	if got := GetGoogleBudget(pro, ThinkXHigh, nil); got != 32768 {
		t.Fatalf("xhigh budget = %d, want the high budget", got)
	}
}

// TestGooglePartTextCoercesLikeJavaScript: the reference tests
// `part.text !== undefined` and then does `currentBlock.text += part.text`, so a
// text member of any JSON type is string-concatenated. The port decoded it into
// a Go string, where a non-string member fails the field and leaves "", so a
// null or numeric text vanished instead of reading "null" or "7". Reference:
// pi v1.7.0 fb0fe823, api/google-generative-ai.ts (D624).
func TestGooglePartTextCoercesLikeJavaScript(t *testing.T) {
	cases := []struct{ label, wire, want string }{
		{"string", `{"text":"a"}`, "a"},
		{"empty string", `{"text":""}`, ""},
		{"null", `{"text":null}`, "null"},
		{"number", `{"text":7}`, "7"},
		{"fraction", `{"text":7.5}`, "7.5"},
		{"true", `{"text":true}`, "true"},
		{"false", `{"text":false}`, "false"},
		{"array", `{"text":[1,2]}`, "1,2"},
		{"object", `{"text":{"a":1}}`, "[object Object]"},
		{"absent", `{}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			var part GooglePart
			if err := part.UnmarshalJSON([]byte(tc.wire)); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if part.Text != tc.want {
				t.Fatalf("Text = %q, want %q", part.Text, tc.want)
			}
		})
	}
	// A null text still opens a text block in the reference, since
	// `null !== undefined`.
	var nullPart GooglePart
	if err := nullPart.UnmarshalJSON([]byte(`{"text":null}`)); err != nil {
		t.Fatal(err)
	}
	if !nullPart.HasText() {
		t.Fatal("a null text member must count as present")
	}
}

// D750 continues: google-shared.ts:78 is `const id = model.id.toLowerCase()`.
// Go's strings.ToLower folds U+0130 to a single "i", so a model ID spelled
// "gemİni-3-pro" matched the gemini-3 ASCII pattern here and selected the
// discrete thinkingLevel control; JavaScript folds it to "i" + U+0307, which the
// pattern does not match, so the reference keeps the token thinkingBudget. The
// two send a different request shape.
func TestUsesGoogleThinkingLevelFoldsLikeJavaScript(t *testing.T) {
	if UsesGoogleThinkingLevel(&Model{ID: "gem\u0130ni-3-pro"}) {
		t.Fatal("a U+0130 model id must not fold onto the gemini-3 pattern")
	}
	if UsesGoogleThinkingLevel(&Model{ID: "GEM\u0130NI-3-PRO"}) {
		t.Fatal("a U+0130 model id must not fold onto the gemini-3 pattern")
	}
	// A trailing U+0130 still matches: the pattern is unanchored, and JavaScript
	// folds it to "i" + U+0307 after the already-matched "gemini-3-pro" prefix.
	if !UsesGoogleThinkingLevel(&Model{ID: "gemini-3-pro\u0130"}) {
		t.Fatal("a trailing U+0130 must still match the prefix")
	}
	// The plain spellings still take the level control.
	if !UsesGoogleThinkingLevel(&Model{ID: "gemini-3-pro"}) ||
		!UsesGoogleThinkingLevel(&Model{ID: "GEMINI-3-PRO"}) {
		t.Fatal("the ASCII spellings must still use thinkingLevel")
	}
}

// TestConvertGoogleMessagesKeepsAURLSafeThoughtSignature pins D777. A thought
// signature is a protobuf `bytes` field, and the proto3 JSON mapping accepts both
// standard and URL-safe base64, but pier's pattern was standard-only. A URL-safe
// signature from a Gemini-compatible host was therefore dropped, so the replayed
// functionCall went out unsigned and Gemini 3+ answered every follow-up with
// `400 INVALID_ARGUMENT` (pi v1.8.0 5531da4d6, google-shared.ts:199).
func TestConvertGoogleMessagesKeepsAURLSafeThoughtSignature(t *testing.T) {
	const urlSafeSignature = "AY89a18tFAnVDb0ig_7rIyoV"
	model := testGoogleModel()
	for _, signature := range []string{
		urlSafeSignature,
		"AY89a18tFAnVDb0ig/7rIyoV", // the standard-base64 twin
		"a-b_cd-_",                 // 8 chars with both URL-safe characters
	} {
		// The signature rides on the thinking part that precedes the call.
		messages := []Message{
			&UserMessage{Content: StringOrBlocks{Text: "run it"}, Timestamp: 1},
			&AssistantMessage{
				Content: ContentList{
					ThinkingContent{Thinking: "plan", ThinkingSignature: new(signature)},
					ToolCall{ID: "call_1", Name: "bash", Arguments: json.RawMessage(`{"cmd":"ls"}`)},
				},
				API: APIGoogleGenerativeAI, Provider: "google", Model: "gemini-2.5-flash",
				StopReason: StopToolUse, Timestamp: 2,
			},
		}
		contents, err := ConvertGoogleMessages(model, TranscriptContext{Messages: messages})
		if err != nil {
			t.Fatal(err)
		}
		var kept []string
		for _, content := range contents {
			for _, part := range content.Parts {
				if part.ThoughtSignature != nil {
					kept = append(kept, *part.ThoughtSignature)
				}
			}
		}
		if len(kept) != 1 || kept[0] != signature {
			t.Fatalf("signature %q replayed as %q; a dropped signature makes Gemini 3+ reject the follow-up", signature, kept)
		}
	}
}

// Reference: pi v1.10.0 (23b38e60d) keeps the Gemini SDK's
// throwIfStreamErrorChunk (@google/genai dist: a chunk parsed as a JSON object
// with an `error` object whose numeric code is 400..599 throws
// ApiError(`got status: ${status}. ${JSON.stringify(chunk)}`)), so a mid-stream
// error chunk reaches the caller as that message. The port skipped chunks it
// could not turn into candidates, so a server error mid-stream was reported as
// "Google stream ended without a finish reason", losing the provider's reason.
func TestStreamGoogleReportsAMidStreamErrorChunk(t *testing.T) {
	chunks := []string{
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]}}]}`,
		`{"error":{"code":503,"status":"UNAVAILABLE","message":"The model is overloaded."}}`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, chunk := range chunks {
			_, _ = w.Write([]byte("data: " + chunk + "\n\n"))
		}
	}))
	defer server.Close()

	model := testGoogleModel()
	model.BaseURL = server.URL
	stream := StreamGoogleGenerativeAI(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &GoogleOptions{APIKey: "k"})
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if msg.StopReason != StopError || msg.ErrorMessage == nil {
		t.Fatalf("message = %+v", msg)
	}
	want := `got status: UNAVAILABLE. {"error":{"code":503,"status":"UNAVAILABLE","message":"The model is overloaded."}}`
	if *msg.ErrorMessage != want {
		t.Fatalf("errorMessage =\n%s\nwant:\n%s", *msg.ErrorMessage, want)
	}
}

// Reference: pi v1.10.0 (23b38e60d) @google/genai throwIfStreamErrorChunk
// throws for any numeric code in [400, 600), fractional included; the port
// required an integral code, so a 503.5 error chunk fell through to the
// no-finish-reason failure instead of the ApiError message.
func TestStreamGoogleReportsAFractionalErrorChunkCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`data: {"error":{"code":503.5,"status":"UNAVAILABLE","message":"overloaded"}}` + "\n\n"))
	}))
	defer server.Close()

	model := testGoogleModel()
	model.BaseURL = server.URL
	stream := StreamGoogleGenerativeAI(model, NormalizeContext(Context{
		Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1}},
	}), &GoogleOptions{APIKey: "k"})
	msg, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if msg.StopReason != StopError || msg.ErrorMessage == nil {
		t.Fatalf("message = %+v", msg)
	}
	want := `got status: UNAVAILABLE. {"error":{"code":503.5,"status":"UNAVAILABLE","message":"overloaded"}}`
	if *msg.ErrorMessage != want {
		t.Fatalf("errorMessage =\n%s\nwant:\n%s", *msg.ErrorMessage, want)
	}
}

// @google/genai throwIfStreamErrorChunk interpolates errorJson.status into a
// template literal: null stays "null", an absent property is undefined, and
// JSON.parse's Infinity for 1e400 prints Infinity while JSON.stringify writes null.
func TestGoogleStreamErrorChunkFormatsStatusValues(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
	}{
		{"null status", `{"error":{"code":503,"status":null}}`,
			`got status: null. {"error":{"code":503,"status":null}}`},
		{"missing status", `{"error":{"code":503}}`,
			`got status: undefined. {"error":{"code":503}}`},
		{"infinite status", `{"error":{"code":503,"status":1e400}}`,
			`got status: Infinity. {"error":{"code":503,"status":null}}`},
	} {
		err := googleStreamErrorChunk(tc.raw)
		if err == nil || err.Error() != tc.want {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}
