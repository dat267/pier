package ai

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Port of api/openai-responses.ts and api/openai-responses-shared.ts: the
// OpenAI Responses API (GPT-5 / o-series), the Codex-compatible request
// shapes, reasoning encrypted-content replay, custom (grammar) tools, and
// service-tier pricing.

// OpenAIResponsesOptions extends StreamOptions for the Responses API.
type OpenAIResponsesOptions struct {
	StreamOptions
	ReasoningEffort  ThinkingLevel   `json:"-"`
	ReasoningSummary string          `json:"-"` // "auto" | "detailed" | "concise" | ""
	ServiceTier      string          `json:"-"` // "flex" | "priority" | ...
	ToolChoice       json.RawMessage `json:"-"`
	// ResolveServiceTier lets a dialect adjust the tier precedence between the
	// request and the response (Codex prefers an explicit flex/priority
	// request over the response's "default"). Nil keeps the response tier.
	ResolveServiceTier func(responseTier *string, requestTier string) string
}

// toolCallProviders accept the `call_id|item_id` tool-call id form.
var openAIToolCallProviders = map[string]bool{
	"openai": true, "openai-codex": true, "opencode": true,
}

// openAIResponsesMinOutputTokens: the Responses API rejects lower caps
// (upstream issue #6265).
const openAIResponsesMinOutputTokens = 16

// ResolvedOpenAIResponsesCompat is the resolved Responses compat surface.
type ResolvedOpenAIResponsesCompat struct {
	SupportsDeveloperRole           bool
	SupportsMidConvoSystemMessages  bool
	SessionAffinityFormat           SessionAffinityFormat
	SupportsLongCacheRetention      bool
	PromptCacheKeyMode              string // "auto" | "enabled" | "disabled"
	SupportsStrictMode              bool
	SupportsOpenAIGrammarTools      bool
	SupportsAdditionalTools         bool
	SupportsToolSearch              bool
	SupportsExplicitPromptCacheMode bool
	SupportsMidConvoEffort          bool
	SupportsMaxOutputTokens         bool
}

// DetectOpenAIResponsesSessionAffinity: OpenRouter endpoints use their own
// header name.
func detectOpenAIResponsesSessionAffinity(model *Model) SessionAffinityFormat {
	if model.Provider == "openrouter" || strings.Contains(model.BaseURL, "openrouter.ai") {
		return SessionAffinityOpenRouter
	}
	return SessionAffinityOpenAI
}

// GetOpenAIResponsesCompat resolves the Responses compat surface.
func GetOpenAIResponsesCompat(model *Model) ResolvedOpenAIResponsesCompat {
	compat := ResolvedOpenAIResponsesCompat{
		SupportsDeveloperRole:      true,
		SupportsStrictMode:         model.API == APIAzureOpenAIResponses,
		SessionAffinityFormat:      detectOpenAIResponsesSessionAffinity(model),
		SupportsLongCacheRetention: true,
		SupportsMaxOutputTokens:    true,
		PromptCacheKeyMode:         "auto",
	}
	if model.Compat != nil && model.Compat.OpenAIResponses != nil {
		c := model.Compat.OpenAIResponses
		if c.SupportsDeveloperRole != nil {
			compat.SupportsDeveloperRole = *c.SupportsDeveloperRole
		}
		if c.SupportsMidConvoSystemMessages != nil {
			compat.SupportsMidConvoSystemMessages = *c.SupportsMidConvoSystemMessages
		}
		if c.SessionAffinityFormat != nil {
			compat.SessionAffinityFormat = *c.SessionAffinityFormat
		}
		if c.SupportsLongCacheRetention != nil {
			compat.SupportsLongCacheRetention = *c.SupportsLongCacheRetention
		}
		if c.PromptCacheKeyMode != nil {
			compat.PromptCacheKeyMode = *c.PromptCacheKeyMode
		}
		if c.SupportsStrictMode != nil {
			compat.SupportsStrictMode = *c.SupportsStrictMode
		}
		if c.SupportsOpenAIGrammarTools != nil {
			compat.SupportsOpenAIGrammarTools = *c.SupportsOpenAIGrammarTools
		}
		if c.SupportsAdditionalTools != nil {
			compat.SupportsAdditionalTools = *c.SupportsAdditionalTools
		}
		if c.SupportsToolSearch != nil {
			compat.SupportsToolSearch = *c.SupportsToolSearch
		}
		if c.SupportsExplicitPromptCacheMode != nil {
			compat.SupportsExplicitPromptCacheMode = *c.SupportsExplicitPromptCacheMode
		}
		if c.SupportsMidConvoEffort != nil {
			compat.SupportsMidConvoEffort = *c.SupportsMidConvoEffort
		}
		if c.SupportsMaxOutputTokens != nil {
			compat.SupportsMaxOutputTokens = *c.SupportsMaxOutputTokens
		}
	}
	return compat
}

// GetPromptCacheRetention: long retention without the explicit cache mode
// uses the 24h field.
func GetPromptCacheRetention(compat ResolvedOpenAIResponsesCompat, cacheRetention CacheRetention) string {
	if cacheRetention == CacheRetentionLong && compat.SupportsLongCacheRetention && !compat.SupportsExplicitPromptCacheMode {
		return "24h"
	}
	return ""
}

// GetPromptCacheOptions: GPT-5.6+ accepts prompt_cache_options instead.
func GetPromptCacheOptions(compat ResolvedOpenAIResponsesCompat, cacheRetention CacheRetention) *OpenAIPromptCacheOptions {
	if !compat.SupportsExplicitPromptCacheMode {
		return nil
	}
	if cacheRetention == CacheRetentionNone {
		return &OpenAIPromptCacheOptions{Mode: "explicit"}
	}
	if cacheRetention == CacheRetentionLong && compat.SupportsLongCacheRetention {
		return &OpenAIPromptCacheOptions{TTL: "30m"}
	}
	return nil
}

// OpenAIPromptCacheOptions is the prompt_cache_options request field.
type OpenAIPromptCacheOptions struct {
	Mode string `json:"mode,omitempty"` // "explicit"
	TTL  string `json:"ttl,omitempty"`  // "30m"
}

// OpenAIResponsesParams is the Responses streaming request body.
type OpenAIResponsesParams struct {
	Model                string                    `json:"model"`
	Input                json.RawMessage           `json:"input"`
	Stream               bool                      `json:"stream"`
	PromptCacheKey       *string                   `json:"prompt_cache_key,omitempty"`
	PromptCacheRetention *string                   `json:"prompt_cache_retention,omitempty"`
	PromptCacheOptions   *OpenAIPromptCacheOptions `json:"prompt_cache_options,omitempty"`
	Store                *bool                     `json:"store,omitempty"`
	MaxOutputTokens      *int64                    `json:"max_output_tokens,omitempty"`
	Temperature          *float64                  `json:"temperature,omitempty"`
	ServiceTier          *string                   `json:"service_tier,omitempty"`
	Tools                []OpenAIResponsesTool     `json:"tools,omitempty"`
	ToolChoice           json.RawMessage           `json:"tool_choice,omitempty"`
	Reasoning            *OpenAIResponsesReasoning `json:"reasoning,omitempty"`
	Include              []string                  `json:"include,omitempty"`
	// Sampling params merge last (key overrides).
	SamplingExtras     map[string]json.RawMessage `json:"-"`
	SamplingExtraOrder []string                   `json:"-"`
}

// OpenAIResponsesReasoning is the reasoning request field.
type OpenAIResponsesReasoning struct {
	Effort  string `json:"effort,omitempty"`
	Summary string `json:"summary,omitempty"`
}

// OpenAIResponsesTool is a function or custom (grammar) tool definition.
type OpenAIResponsesTool struct {
	Type         string               `json:"type"` // "function" | "custom"
	Name         string               `json:"name"`
	Description  string               `json:"description"`
	Parameters   json.RawMessage      `json:"parameters,omitempty"`
	Strict       *bool                `json:"strict,omitempty"`
	Format       *OpenAIGrammarFormat `json:"format,omitempty"`
	DeferLoading *bool                `json:"defer_loading,omitempty"`
	// StrictNull writes "strict":null, upstream's explicit null default
	// when Strict is unset.
	StrictNull bool `json:"-"`
}

// MarshalJSON keeps the existing Go format descriptor while emitting the flat
// Responses grammar shape. Chat Completions uses the nested descriptor instead.
func (tool OpenAIResponsesTool) MarshalJSON() ([]byte, error) {
	var format any
	if tool.Format != nil {
		format = struct {
			Type string `json:"type"`
			OpenAIGrammarDef
		}{tool.Format.Type, tool.Format.Grammar}
	}
	if tool.Type == "custom" {
		// convertResponsesTools builds the custom tool as
		// {type,name,description,format,defer_loading?}.
		return MarshalJSON(struct {
			Type         string `json:"type"`
			Name         string `json:"name"`
			Description  string `json:"description"`
			Format       any    `json:"format,omitempty"`
			DeferLoading *bool  `json:"defer_loading,omitempty"`
		}{tool.Type, tool.Name, tool.Description, format, tool.DeferLoading})
	}
	var strict json.RawMessage
	if tool.Strict != nil {
		strict = mustMarshalJSON(*tool.Strict)
	} else if tool.StrictNull {
		strict = json.RawMessage("null")
	}
	// The function tool object is built with defer_loading before strict is
	// assigned, so strict comes last when both are present.
	return MarshalJSON(struct {
		Type         string          `json:"type"`
		Name         string          `json:"name"`
		Description  string          `json:"description"`
		Parameters   json.RawMessage `json:"parameters,omitempty"`
		DeferLoading *bool           `json:"defer_loading,omitempty"`
		Strict       json.RawMessage `json:"strict,omitempty"`
	}{tool.Type, tool.Name, tool.Description, tool.Parameters, tool.DeferLoading, strict})
}

// ConvertResponsesToolsOptions tune tool conversion.
type ConvertResponsesToolsOptions struct {
	// Strict is the default strict flag (nil means false). StrictNull makes
	// the default upstream's explicit null instead.
	Strict                     *bool
	StrictNull                 bool
	SupportsStrictMode         bool
	SupportsOpenAIGrammarTools bool
	ToolSearchResult           bool
}

// ConvertResponsesTools converts tool declarations to Responses tools
// (port of convertResponsesTools).
func ConvertResponsesTools(tools []Tool, options *ConvertResponsesToolsOptions) ([]OpenAIResponsesTool, error) {
	if options == nil {
		options = &ConvertResponsesToolsOptions{SupportsStrictMode: true}
	}
	defaultStrict := false
	if options.Strict != nil {
		defaultStrict = *options.Strict
	}
	var out []OpenAIResponsesTool
	for _, tool := range tools {
		grammar, err := ResolveGrammarConstrainedSampling(tool, options.SupportsOpenAIGrammarTools)
		if err != nil {
			return nil, err
		}
		if grammar != nil {
			entry := OpenAIResponsesTool{
				Type: "custom", Name: tool.Name, Description: tool.Description,
				Format: &OpenAIGrammarFormat{
					Type:    "grammar",
					Grammar: OpenAIGrammarDef{Syntax: grammar.Format, Definition: grammar.Definition},
				},
			}
			if options.ToolSearchResult {
				entry.DeferLoading = new(true)
			}
			out = append(out, entry)
			continue
		}

		constrainedStrict, unset, err := ResolveJSONSchemaStrictSampling(tool, options.SupportsStrictMode, nil)
		if err != nil {
			return nil, err
		}
		strict := defaultStrict
		if !unset {
			strict = constrainedStrict
		}
		entry := OpenAIResponsesTool{
			Type: "function", Name: tool.Name, Description: tool.Description,
			Parameters: GetJSONSchemaToolParameters(tool, strict),
		}
		if options.ToolSearchResult {
			entry.DeferLoading = new(true)
		}
		if options.SupportsStrictMode {
			if unset && options.StrictNull {
				entry.StrictNull = true
			} else {
				entry.Strict = new(strict)
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

// EncodeTextSignatureV1 serializes the versioned text signature.
func EncodeTextSignatureV1(id string, phase string) string {
	signature := TextSignatureV1{V: 1, ID: id, Phase: phase}
	enc, _ := MarshalJSON(signature)
	return string(enc)
}

// ParseTextSignature decodes a text signature (v1 JSON or legacy string id).
func ParseTextSignature(signature string) *TextSignatureV1 {
	if signature == "" {
		return nil
	}
	if strings.HasPrefix(signature, "{") {
		// `typeof parsed.id === "string"` accepts the empty string, so a v1
		// payload with "id":"" parses to an empty id rather than falling back
		// to the whole signature. The replay site treats an empty id as "use
		// the generated one", so only the exported function's result differs
		// from a decoded value here (D620).
		var parsed struct {
			V     any `json:"v"`
			ID    any `json:"id"`
			Phase any `json:"phase"`
		}
		if err := json.Unmarshal(json.RawMessage(signature), &parsed); err == nil && jsonNumberIs(parsed.V, 1) {
			if id, ok := parsed.ID.(string); ok {
				if phase, ok := parsed.Phase.(string); ok && (phase == "commentary" || phase == "final_answer") {
					return &TextSignatureV1{V: 1, ID: id, Phase: phase}
				}
				return &TextSignatureV1{V: 1, ID: id}
			}
		}
	}
	return &TextSignatureV1{V: 1, ID: signature}
}

// jsonNumberIs reports whether a decoded JSON value is the number n, which is
// `parsed.v === 1` in the reference: JSON has one number type, so `1`, `1.0`
// and `1e0` all compare equal to 1.
func jsonNumberIs(value any, n float64) bool {
	switch typed := value.(type) {
	case float64:
		return typed == n
	case json.Number:
		parsed, err := typed.Float64()
		return err == nil && parsed == n
	}
	return false
}

// ConvertResponsesMessagesOptions tune message conversion.
type ConvertResponsesMessagesOptions struct {
	// ToolCallProviders overrides the dialects that accept the
	// `call_id|item_id` tool-call id form.
	ToolCallProviders              map[string]bool
	GrammarToolInputProperties     map[string]string
	SupportsMidConvoSystemMessages bool
	SupportsAdditionalTools        bool
	SupportsToolSearch             bool
	ToolOptions                    *ConvertResponsesToolsOptions
	// ConfigurationUpdateEffort, when set, sends the thinking level as
	// configuration_update items instead of a changing reasoning.effort: one
	// before every earlier reply with the level recorded on it
	// (providerThinkingLevel), and one at the end with this effort. Earlier
	// input therefore never changes, keeping the prompt cache.
	ConfigurationUpdateEffort string
	// EffortBaselineInitial picks the Codex baseline mode: the first effort that
	// would become a configuration_update item is reported as the request's
	// reasoning.effort instead, and consecutive equal efforts collapse. The
	// caller reads the baseline from convertResponsesMessages' second result.
	EffortBaselineInitial bool
}

// GetResponsesToolSupport says how a Responses transport expresses tool changes
// (upstream getResponsesToolSupport).
//
// `additional_tools` items accumulate: a later item adds tools and replaces
// same-name definitions from earlier items, but it cannot replace a top-level
// tool and cannot remove any tool. Like Codex, every tool is therefore declared
// in `additional_tools` items, starting with one at the head of the input, and
// removals are announced as text. Synthetic tool search can only add tools.
// Without mid-conversation system messages there is nothing to anchor.
func GetResponsesToolSupport(supportsMidConvoSystemMessages bool, supportsAdditionalTools bool, supportsToolSearch bool) TranscriptToolSupport {
	if supportsMidConvoSystemMessages && supportsAdditionalTools {
		return TranscriptToolSupportChanges
	}
	if supportsToolSearch {
		return TranscriptToolSupportAdditions
	}
	return TranscriptToolSupportNone
}

// incrementalToolsNotice precedes every additional_tools item after the first.
// Without it, models read the latest item as the complete tool set once a
// removal was announced; Codex precedes its incremental tool batches with the
// same guidance. Restating the tools that are still unavailable keeps smaller
// models from calling them again after later loads.
func incrementalToolsNotice(unavailable []string) string {
	notice := "This is an incremental tools update. Previously declared tools remain available unless explicitly marked unavailable. " +
		"A tool declared again here is available again, and its latest definition replaces the earlier one."
	if len(unavailable) > 0 {
		return notice + "\nStill unavailable: " + strings.Join(unavailable, ", ") + "."
	}
	return notice
}

// toolRemovalNotice announces the tools a later system message removed, since
// no wire item can remove a declared tool.
func toolRemovalNotice(names []string) string {
	var builder strings.Builder
	builder.WriteString("The following tools are no longer available. Do not call them:")
	for _, name := range names {
		builder.WriteString("\n- ")
		builder.WriteString(name)
	}
	return builder.String()
}

// configurationUpdateRequestEffort is the fixed reasoning.effort while
// configuration_update items carry the thinking level.
const configurationUpdateRequestEffort = "medium"

// isChatGPTSignInResponses: Sign in with ChatGPT rejects configuration_update
// items (upstream isChatGPTSignIn).
func isChatGPTSignInResponses(model *Model, apiKey string) bool {
	return model.Provider == "openai" && model.BaseURL == OpenAIChatGPTResource &&
		apiKey != "" && !strings.HasPrefix(apiKey, "sk-")
}

// getConfigurationUpdateEffort returns the effort to send in
// configuration_update items, or "" to send it as reasoning.effort.
func getConfigurationUpdateEffort(model *Model, options *OpenAIResponsesOptions, compat ResolvedOpenAIResponsesCompat) string {
	if !compat.SupportsMidConvoEffort || options == nil || options.ReasoningEffort == "" {
		return ""
	}
	if isChatGPTSignInResponses(model, options.APIKey) {
		return ""
	}
	if mapped, ok := model.ThinkingLevelMap[options.ReasoningEffort]; ok && mapped != nil {
		return *mapped
	}
	return options.ReasoningEffort
}

// normalizeResponsesIDPart sanitizes/truncates an id part (≤64 chars).
// splitToolCallID splits an id of the form "call|item|..." the way upstream
// destructures `const [callId, itemId] = id.split("|")`
// (api/openai-responses-shared.ts:215, :363): the call id is the first segment,
// the item id is the second, and any remaining segments are dropped.
func splitToolCallID(id string) (callID, itemID string) {
	first, rest, found := strings.Cut(id, "|")
	if !found {
		return first, ""
	}
	second, _, _ := strings.Cut(rest, "|")
	return first, second
}

func normalizeResponsesIDPart(part string) string {
	sanitized := sanitizeID(part)
	if JSLength(sanitized) > 64 {
		sanitized = JSSlice(sanitized, 0, 64)
	}
	return strings.TrimRight(sanitized, "_")
}

// ConvertResponsesMessages builds the Responses `input` array
// (port of convertResponsesMessages). Set ToolCallProviders to override the
// dialects that accept the `call_id|item_id` tool-call id form.
func ConvertResponsesMessages(model *Model, context TranscriptContext, options *ConvertResponsesMessagesOptions) (json.RawMessage, error) {
	input, _, err := convertResponsesMessages(model, context, options)
	return input, err
}

// convertResponsesMessages also reports the effort pinned as the request's
// reasoning.effort in the EffortBaselineInitial mode, nil when no level was
// pinned (upstream prepareResponsesPrompt's requestEffortBaseline).
func convertResponsesMessages(model *Model, context TranscriptContext, options *ConvertResponsesMessagesOptions) (json.RawMessage, *string, error) {
	if options == nil {
		options = &ConvertResponsesMessagesOptions{}
	}
	normalizedContext := ResolveTranscript(context, options.SupportsMidConvoSystemMessages)
	var messages []any

	providers := options.ToolCallProviders
	if providers == nil {
		providers = openAIToolCallProviders
	}
	normalizeToolCallID := func(id string, _ *Model, source *AssistantMessage) string {
		if !providers[model.Provider] {
			return normalizeResponsesIDPart(id)
		}
		if !strings.Contains(id, "|") {
			return normalizeResponsesIDPart(id)
		}
		callID, itemID := splitToolCallID(id)
		normalizedCallID := normalizeResponsesIDPart(callID)
		isForeignToolCall := source.Provider != model.Provider || source.API != model.API
		var normalizedItemID string
		if isForeignToolCall {
			normalizedItemID = normalizeResponsesIDPart("fc_" + ShortHash(itemID))
		} else {
			normalizedItemID = normalizeResponsesIDPart(itemID)
		}
		if !strings.HasPrefix(normalizedItemID, "fc_") {
			normalizedItemID = normalizeResponsesIDPart("fc_" + normalizedItemID)
		}
		return normalizedCallID + "|" + normalizedItemID
	}

	transformedMessages := TransformMessages(normalizedContext.Messages, model, normalizeToolCallID)
	compat := GetOpenAIResponsesCompat(model)
	instructionRole := "system"
	if model.Reasoning && compat.SupportsDeveloperRole {
		instructionRole = "developer"
	}
	toolSupport := GetResponsesToolSupport(
		options.SupportsMidConvoSystemMessages, options.SupportsAdditionalTools, options.SupportsToolSearch)
	transcriptTools := ResolveTranscriptTools(normalizedContext.Messages, toolSupport)
	// declaredAdditionalTools reports whether an additional_tools item was sent,
	// so every later one is preceded by the incremental notice.
	declaredAdditionalTools := false
	// unavailableTools are the tools announced as removed and not declared again
	// since, in announcement order (upstream keeps a Set's insertion order).
	var unavailableTools []string
	removeUnavailable := func(name string) {
		for i, existing := range unavailableTools {
			if existing == name {
				unavailableTools = append(unavailableTools[:i], unavailableTools[i+1:]...)
				return
			}
		}
	}

	appendSystemToolAdditions := func(message *aiSystemMessageAlias, seed string) error {
		tools := message.ToolsAdded
		for _, tool := range tools {
			removeUnavailable(tool.Name)
		}
		if len(tools) == 0 {
			return nil
		}
		if toolSupport == TranscriptToolSupportChanges {
			if declaredAdditionalTools {
				messages = append(messages, orderKeys(map[string]any{
					"role": instructionRole, "content": incrementalToolsNotice(unavailableTools),
				}, "role", "content"))
			}
			declaredAdditionalTools = true
			converted, err := ConvertResponsesTools(tools, options.ToolOptions)
			if err != nil {
				return err
			}
			item := map[string]any{"type": "additional_tools", "role": "developer", "tools": converted}
			messages = append(messages, orderKeys(item, "type", "role", "tools"))
			return nil
		}
		if toolSupport != TranscriptToolSupportAdditions {
			return nil
		}
		var names []string
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		callID := "pi_tool_load_" + ShortHash(seed+":"+strings.Join(names, ","))
		messages = append(messages, orderKeys(map[string]any{
			"type": "tool_search_call", "call_id": callID,
			"execution": "client", "status": "completed",
			"arguments": orderKeys(map[string]any{"query": strings.Join(names, " "), "limit": len(names)}, "query", "limit"),
		}, "type", "call_id", "execution", "status", "arguments"))
		searchOptions := ConvertResponsesToolsOptions{SupportsStrictMode: true}
		if options.ToolOptions != nil {
			searchOptions = *options.ToolOptions
		}
		searchOptions.ToolSearchResult = true
		converted, err := ConvertResponsesTools(tools, &searchOptions)
		if err != nil {
			return err
		}
		messages = append(messages, orderKeys(map[string]any{
			"type": "tool_search_output", "call_id": callID,
			"execution": "client", "status": "completed", "tools": converted,
		}, "type", "call_id", "execution", "status", "tools"))
		return nil
	}

	// requestEffortBaseline is the level pinned as the request's
	// reasoning.effort in the EffortBaselineInitial mode; havePreviousEffort
	// distinguishes an empty level from "no earlier item".
	var requestEffortBaseline *string
	previousEffort := ""
	havePreviousEffort := false
	pushConfigurationUpdate := func(effort string) {
		if options.EffortBaselineInitial {
			if havePreviousEffort && previousEffort == effort {
				return
			}
			previousEffort, havePreviousEffort = effort, true
			if requestEffortBaseline == nil {
				pinned := effort
				requestEffortBaseline = &pinned
				return
			}
		}
		messages = append(messages, orderKeys(map[string]any{
			"type":      "configuration_update",
			"reasoning": map[string]any{"effort": effort},
		}, "type", "reasoning"))
	}

	msgIndex := 0
	sourceIndex := 0
	systemIndex := 0
	for _, msg := range transformedMessages {
		isLeadingSystemMessage := sourceIndex == 0 && RoleOf(msg) == RoleSystem
		sourceIndex++

		switch m := msg.(type) {
		case *SystemMessage:
			// transformMessages keeps system messages in order, so their position
			// matches the transcript.
			anchorsToolChanges := systemIndex >= transcriptTools.FoldedSystemMessages
			systemIndex++
			if anchorsToolChanges {
				if err := appendSystemToolAdditions(m, "system:"+strconv.Itoa(msgIndex)); err != nil {
					return nil, nil, err
				}
			}
			{
				// The leading system message is an input item too: from GPT-6.2 on
				// the backend appends a top-level `instructions` after `input`, so
				// every new turn changed the prompt before the system prompt and it
				// was never served from the prompt cache (openai-codex-responses.ts,
				// v1.6.0, #12273).
				parts := []string{RenderSystemMessageUpdate(m)}
				if isLeadingSystemMessage {
					parts[0] = GetSystemMessageText(m)
				}
				if anchorsToolChanges {
					// A redefinition is a removal plus an addition of the same name;
					// only true removals are announced.
					added := map[string]bool{}
					for _, tool := range m.ToolsAdded {
						added[tool.Name] = true
					}
					var removed []string
					for _, tool := range m.ToolsRemoved {
						if !added[tool.Name] {
							removed = append(removed, tool.Name)
						}
					}
					if len(removed) > 0 {
						parts = append(parts, toolRemovalNotice(removed))
					}
					// Recorded after this message's additions, whose notice
					// precedes this removal notice.
					unavailableTools = append(unavailableTools, removed...)
				}
				var nonEmpty []string
				for _, part := range parts {
					if len(part) > 0 {
						nonEmpty = append(nonEmpty, part)
					}
				}
				text := strings.Join(nonEmpty, "\n\n")
				if len(text) > 0 {
					messages = append(messages, orderKeys(map[string]any{
						"role": instructionRole, "content": text,
					}, "role", "content"))
				}
			}
		case *UserMessage:
			if m.Content.Blocks == nil {
				messages = append(messages, orderKeys(map[string]any{
					"role":    "user",
					"content": []any{orderKeys(map[string]any{"type": "input_text", "text": m.Content.Text}, "type", "text")},
				}, "role", "content"))
			} else {
				var content []any
				for _, item := range m.Content.Blocks {
					switch b := item.(type) {
					case TextContent:
						content = append(content, orderKeys(map[string]any{
							"type": "input_text", "text": b.Text,
						}, "type", "text"))
					case ImageContent:
						content = append(content, orderKeys(map[string]any{
							"type": "input_image", "detail": "auto",
							"image_url": "data:" + b.MimeType + ";base64," + b.Data,
						}, "type", "detail", "image_url"))
					}
				}
				if len(content) == 0 {
					continue
				}
				messages = append(messages, orderKeys(map[string]any{
					"role": "user", "content": content,
				}, "role", "content"))
			}
		case *AssistantMessage:
			items, err := convertResponsesAssistantMessage(model, m, msgIndex, options)
			if err != nil {
				return nil, nil, err
			}
			if len(items) == 0 {
				continue
			}
			if options.ConfigurationUpdateEffort != "" && m.Provider == model.Provider && m.API == model.API &&
				m.Model == model.ID && m.ProviderThinkingLevel != nil {
				pushConfigurationUpdate(*m.ProviderThinkingLevel)
			}
			messages = append(messages, items...)
		case *ToolResultMessage:
			callID, _, _ := strings.Cut(m.ToolCallID, "|")
			output := convertResponsesToolResultOutput(model, m.Content)
			itemType := "function_call_output"
			if _, ok := options.GrammarToolInputProperties[m.ToolName]; ok {
				itemType = "custom_tool_call_output"
			}
			messages = append(messages, orderKeys(map[string]any{
				"type": itemType, "call_id": callID, "output": output,
			}, "type", "call_id", "output"))
		}
		if !isLeadingSystemMessage {
			msgIndex++
		}
	}
	if options.ConfigurationUpdateEffort != "" {
		pushConfigurationUpdate(options.ConfigurationUpdateEffort)
	}

	// The items were built with canonical primitives (ordered maps and the
	// assistant converter's MarshalJSON output), so emit the array directly.
	// Marshaling it through MarshalJSON canonicalized the whole transcript a
	// second time (M145).
	encoded := make([]byte, 0, 64*1024)
	encoded = append(encoded, '[')
	for index, item := range messages {
		if index > 0 {
			encoded = append(encoded, ',')
		}
		switch value := item.(type) {
		case *orderedMap:
			var err error
			encoded, err = value.appendJSON(encoded)
			if err != nil {
				return nil, nil, err
			}
		case json.RawMessage:
			canonical, err := canonicalJavaScriptJSON(value)
			if err != nil {
				return nil, nil, err
			}
			encoded = append(encoded, canonical...)
		default:
			itemJSON, err := MarshalJSON(value)
			if err != nil {
				return nil, nil, err
			}
			encoded = append(encoded, itemJSON...)
		}
	}
	encoded = append(encoded, ']')
	return encoded, requestEffortBaseline, nil
}

// aiSystemMessageAlias lets the tool-addition helper read ToolsAdded without
// importing the shared struct name.
type aiSystemMessageAlias = SystemMessage

// convertResponsesAssistantMessage projects assistant content into Responses
// output items (reasoning replay, message items with phases, tool calls).
func convertResponsesAssistantMessage(model *Model, m *AssistantMessage, msgIndex int, options *ConvertResponsesMessagesOptions) ([]any, error) {
	var output []any
	isSameProviderAndAPI := m.Provider == model.Provider && m.API == model.API
	isSameModel := isSameProviderAndAPI && m.Model == model.ID
	isDifferentModel := isSameProviderAndAPI && m.Model != model.ID
	textBlockIndex := 0

	for _, block := range m.Content {
		switch b := block.(type) {
		case ThinkingContent:
			if b.ThinkingSignature != nil && *b.ThinkingSignature != "" {
				// Reasoning items replay verbatim.
				output = append(output, json.RawMessage(*b.ThinkingSignature))
			}
		case TextContent:
			parsedSignature := ParseTextSignature(deref(b.TextSignature))
			fallbackMessageID := fmt.Sprintf("msg_pi_%d", msgIndex)
			if textBlockIndex > 0 {
				fallbackMessageID = fmt.Sprintf("msg_pi_%d_%d", msgIndex, textBlockIndex)
			}
			textBlockIndex++
			msgID := fallbackMessageID
			if parsedSignature != nil && parsedSignature.ID != "" {
				msgID = parsedSignature.ID
				if JSLength(msgID) > 64 {
					msgID = "msg_" + ShortHash(msgID)
				}
			}
			phase := ""
			if parsedSignature != nil {
				phase = parsedSignature.Phase
			}
			item := map[string]any{
				"type": "message", "role": "assistant",
				"content": []any{orderKeys(map[string]any{"type": "output_text", "text": b.Text, "annotations": []any{}}, "type", "text", "annotations")},
				"status":  "completed", "id": msgID,
			}
			keys := []string{"type", "role", "content", "status", "id"}
			if phase != "" {
				item["phase"] = phase
				keys = append(keys, "phase")
			}
			output = append(output, orderKeys(item, keys...))
		case ToolCall:
			callID, itemID := splitToolCallID(b.ID)
			customInputProperty, isCustomTool := options.GrammarToolInputProperties[b.Name]

			// Different-model messages omit the item id entirely to avoid pairing
			// validation. So do ids that do not match the replayed item type:
			// function_call ids must be fc_* and custom_tool_call ids must be
			// ctc_*. Foreign tool call ids are normalized to fc_*, and a call can
			// switch between the two types when grammar tool support differs
			// (bc2d8dc1c).
			itemIdPrefix := "fc_"
			if isCustomTool {
				itemIdPrefix = "ctc_"
			}
			if isDifferentModel || !strings.HasPrefix(itemID, itemIdPrefix) {
				itemID = ""
			}

			var item map[string]any
			var keys []string
			if isCustomTool {
				input, err := GetGrammarToolInput(b.Name, b.Arguments, customInputProperty)
				if err != nil {
					return nil, err
				}
				item = map[string]any{
					"type": "custom_tool_call", "call_id": callID, "name": b.Name,
					"status": "completed", "input": input,
				}
				// A replayed call states it completed (openai-responses-shared.ts,
				// pi v1.7.0).
				keys = []string{"type", "id", "call_id", "name", "status", "namespace", "input"}
			} else {
				item = map[string]any{
					"type": "function_call", "call_id": callID, "name": b.Name,
					"status": "completed", "arguments": string(mustMarshalJSON(b.Arguments)),
				}
				keys = []string{"type", "id", "call_id", "name", "status", "namespace", "arguments"}
			}
			if itemID != "" {
				item["id"] = itemID
			}
			if isSameModel && b.Namespace != nil {
				item["namespace"] = *b.Namespace
			}
			output = append(output, orderKeys(item, keys...))
		}
	}
	return output, nil
}

// convertResponsesToolResultOutput renders tool-result content.
func convertResponsesToolResultOutput(model *Model, content UserContentList) any {
	var textParts []string
	var images []ImageContent
	for _, block := range content {
		switch b := block.(type) {
		case TextContent:
			textParts = append(textParts, b.Text)
		case ImageContent:
			images = append(images, b)
		}
	}
	textResult := strings.Join(textParts, "\n")
	// Whitespace-only text counts as empty: some providers reject it with a 400,
	// which then repeats on every request (upstream 4dd2b149d, #8720).
	hasText := !JSTrimIsEmpty(textResult)
	hasImageInput := false
	for _, input := range model.Input {
		if input == "image" {
			hasImageInput = true
		}
	}

	if len(images) == 0 || !hasImageInput {
		switch {
		case hasText:
			return textResult
		case len(images) > 0:
			return "(see attached image)"
		default:
			return "(no tool output)"
		}
	}

	var output []any
	if hasText {
		output = append(output, orderKeys(map[string]any{
			"type": "input_text", "text": textResult,
		}, "type", "text"))
	}
	for _, image := range images {
		output = append(output, orderKeys(map[string]any{
			"type": "input_image", "detail": "auto",
			"image_url": "data:" + image.MimeType + ";base64," + image.Data,
		}, "type", "detail", "image_url"))
	}
	return output
}

// orderKeys builds a map whose MarshalJSON emits keys in the given order
// (Go maps sort, which would deviate from upstream key order).
func orderKeys(values map[string]any, keys ...string) *orderedMap {
	return orderedMapFromValues(keys, values)
}

// orderedMapFromValues pairs keys with their values in declaration order.
func orderedMapFromValues(keys []string, values map[string]any) *orderedMap {
	out := &orderedMap{keys: make([]string, 0, len(keys)), values: make([]any, 0, len(keys))}
	for _, key := range keys {
		if value, ok := values[key]; ok {
			out.keys = append(out.keys, key)
			out.values = append(out.values, value)
		}
	}
	return out
}

// orderedMap marshals its fields in declaration order. Parallel slices keep
// the common few-key object allocation to one backing array each instead of a
// map per message (M145).
type orderedMap struct {
	keys   []string
	values []any
}

func (o *orderedMap) MarshalJSON() ([]byte, error) {
	return o.appendJSON(nil)
}

// appendJSON emits the map's canonical bytes directly. Keys, strings, bools,
// integers, raw JSON, arrays of any, and nested ordered maps take allocation-
// free paths; other values keep the canonical MarshalJSON fallback. The
// Responses input builder nests these maps per message, and calling
// MarshalJSON for every key and value canonicalized each fragment separately
// (600k calls and 550 ms for a 40,000-message transcript).
func (o *orderedMap) appendJSON(buf []byte) (out []byte, err error) {
	buf = append(buf, '{')
	wrote := false
	for index, key := range o.keys {
		value := o.values[index]
		if wrote {
			buf = append(buf, ',')
		}
		wrote = true
		buf = appendCanonicalJSONString(buf, key)
		buf = append(buf, ':')
		buf, err = appendOrderedMapValue(buf, value)
		if err != nil {
			return nil, err
		}
	}
	return append(buf, '}'), nil
}

func appendOrderedMapValue(buf []byte, value any) ([]byte, error) {
	switch v := value.(type) {
	case nil:
		return append(buf, "null"...), nil
	case string:
		return appendCanonicalJSONString(buf, v), nil
	case bool:
		if v {
			return append(buf, "true"...), nil
		}
		return append(buf, "false"...), nil
	case int:
		return strconv.AppendInt(buf, int64(v), 10), nil
	case int64:
		return strconv.AppendInt(buf, v, 10), nil
	case json.RawMessage:
		canonical, err := canonicalJavaScriptJSON(v)
		if err != nil {
			return nil, err
		}
		return append(buf, canonical...), nil
	case *orderedMap:
		return v.appendJSON(buf)
	case []any:
		buf = append(buf, '[')
		for index, item := range v {
			if index > 0 {
				buf = append(buf, ',')
			}
			var err error
			buf, err = appendOrderedMapValue(buf, item)
			if err != nil {
				return nil, err
			}
		}
		return append(buf, ']'), nil
	default:
		encoded, err := MarshalJSON(value)
		if err != nil {
			return nil, err
		}
		return append(buf, encoded...), nil
	}
}
