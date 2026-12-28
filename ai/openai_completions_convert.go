package ai

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of api/openai-completions.ts conversion half: convertMessages,
// convertTools, parseChunkUsage, mapStopReason, BuildOpenAICompletionsParams.

// completionsToolSupport maps the completions compat flags to the transcript's
// tool-change mode: an addition-only transport can anchor later loads, anything
// else sends the current tool set.
func completionsToolSupport(compat ResolvedOpenAICompletionsCompat) TranscriptToolSupport {
	if compat.SupportsMidConvoSystemMessages && compat.SupportsMidConvoToolAdditions {
		return TranscriptToolSupportAdditions
	}
	return TranscriptToolSupportNone
}

// convertOpenAICompletionsMessages is ConvertOpenAICompletionsMessages for a
// caller that can report a failure. The converter reports an unusable grammar
// tool call with panic(err), the port's stand-in for the reference's throw, so
// the error is recovered here: BuildOpenAICompletionsParams promises an error
// and a library caller must not get a crash instead.
func convertOpenAICompletionsMessages(
	model *Model,
	context TranscriptContext,
	compat ResolvedOpenAICompletionsCompat,
	options *ConvertCompletionsMessagesOptions,
) (messages []OpenAIMessage, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if failure, ok := recovered.(error); ok {
				err = failure
			} else {
				err = JSRecoveredError(recovered)
			}
		}
	}()
	return ConvertOpenAICompletionsMessages(model, context, compat, options), nil
}

// ConvertOpenAICompletionsMessages converts a transcript to Chat Completions
// wire messages (port of convertMessages).
func ConvertOpenAICompletionsMessages(
	model *Model,
	context TranscriptContext,
	compat ResolvedOpenAICompletionsCompat,
	options *ConvertCompletionsMessagesOptions,
) []OpenAIMessage {
	normalizedContext := ResolveTranscript(context, compat.SupportsMidConvoSystemMessages)
	params := []OpenAIMessage{}

	normalizeToolCallID := func(id string) string {
		// Pipe-separated ids from the Responses API: {call_id}|{item_id}.
		if strings.Contains(id, "|") {
			separatorIndex := strings.Index(id, "|")
			callID := sanitizeID(id[:separatorIndex])
			itemID := sanitizeID(id[separatorIndex+1:])
			combinedID := callID
			if len(itemID) > 0 {
				combinedID = callID + "_" + itemID
			}
			if JSLength(combinedID) <= 40 {
				return combinedID
			}
			hash := ShortHash(id)[:8]
			prefix := JSSlice(callID, 0, max(1, 40-JSLength(hash)-1))
			return prefix + "_" + hash
		}
		if model.Provider == "openai" {
			if JSLength(id) > 40 {
				return JSSlice(id, 0, 40)
			}
			return id
		}
		return id
	}

	transformedMessages := TransformMessages(normalizedContext.Messages, model, func(id string, _ *Model, _ *AssistantMessage) string {
		return normalizeToolCallID(id)
	})
	transcriptTools := ResolveTranscriptTools(normalizedContext.Messages, completionsToolSupport(compat))
	instructionRole := "system"
	if model.Reasoning && compat.SupportsDeveloperRole {
		instructionRole = "developer"
	}

	lastRole := ""
	systemIndex := 0
	for i := 0; i < len(transformedMessages); i++ {
		msg := transformedMessages[i]
		// Some providers don't allow user messages directly after tool
		// results; bridge with a synthetic assistant message.
		if compat.RequiresAssistantAfterToolResult && lastRole == RoleToolResult && RoleOf(msg) == RoleUser {
			params = append(params, OpenAIMessage{
				Role:    "assistant",
				Content: mustMarshalJSON("I have processed the tool results."),
			})
		}

		switch m := msg.(type) {
		case *SystemMessage:
			// transformMessages keeps system messages in order, so their position
			// matches the transcript.
			addedTools := []Tool{}
			if systemIndex >= transcriptTools.FoldedSystemMessages {
				addedTools = m.ToolsAdded
			}
			systemIndex++
			if len(addedTools) > 0 {
				tools, err := ConvertOpenAICompletionsTools(addedTools, compat)
				if err != nil {
					panic(err)
				}
				// Kimi tool system message: role + tools, no content key.
				params = append(params, OpenAIMessage{Role: "system", Tools: tools})
			}
			text := ""
			if i == 0 {
				text = GetSystemMessageText(m)
			} else {
				text = RenderSystemMessageUpdate(m)
			}
			if len(text) > 0 {
				params = append(params, OpenAIMessage{
					Role:    instructionRole,
					Content: mustMarshalJSON(text),
				})
			}
		case *UserMessage:
			if m.Content.Blocks == nil {
				params = append(params, OpenAIMessage{
					Role:    "user",
					Content: mustMarshalJSON(m.Content.Text),
				})
			} else {
				var content []OpenAIContentPart
				for _, item := range m.Content.Blocks {
					switch b := item.(type) {
					case TextContent:
						// An empty text part is dropped, not sent as an empty string
						// (upstream #9797: a user message can carry an empty text block
						// beside an image).
						if b.Text == "" {
							continue
						}
						content = append(content, OpenAIContentPart{Type: "text", Text: b.Text})
					case ImageContent:
						content = append(content, OpenAIContentPart{Type: "image_url",
							ImageURL: &OpenAIImageURL{URL: "data:" + b.MimeType + ";base64," + b.Data}})
					}
				}
				if len(content) == 0 {
					continue
				}
				params = append(params, OpenAIMessage{Role: "user", Content: mustMarshalJSON(content)})
			}
		case *AssistantMessage:
			// Some providers don't accept null content, use empty string instead.
			content := openaiNull
			if compat.RequiresAssistantAfterToolResult || compat.RequiresNonNullAssistantContent {
				content = mustMarshalJSON("")
			}
			assistantMsg := OpenAIMessage{Role: "assistant", Content: content}

			var assistantTextParts []OpenAIContentPart
			for _, block := range m.Content {
				if tc, ok := block.(TextContent); ok && !JSTrimIsEmpty(tc.Text) {
					assistantTextParts = append(assistantTextParts, OpenAIContentPart{Type: "text", Text: tc.Text})
				}
			}
			var assistantText strings.Builder
			for _, part := range assistantTextParts {
				assistantText.WriteString(part.Text)
			}

			var thinkingBlocks []ThinkingContent
			var toolCalls []ToolCall
			for _, block := range m.Content {
				switch b := block.(type) {
				case ThinkingContent:
					thinkingBlocks = append(thinkingBlocks, b)
				case ToolCall:
					toolCalls = append(toolCalls, b)
				}
			}
			// The replay data of this message, resolved in the reference's order:
			// the first reasoning_details array, else the encrypted details on the
			// tool calls, else the latest Copilot reasoning_opaque, else the field
			// of the first thinking block with text (upstream
			// resolveReasoningReplay).
			signatures := make([]*completionsThinkingSignature, len(thinkingBlocks))
			for i, block := range thinkingBlocks {
				signatures[i] = decodeThinkingSignature(deref(block.ThinkingSignature))
			}
			preservedReasoningDetails := firstReasoningDetails(signatures)
			if preservedReasoningDetails == nil {
				for _, tc := range toolCalls {
					if detail := parseLegacyEncryptedReasoningDetailJSON(deref(tc.ThoughtSignature)); detail != nil {
						preservedReasoningDetails = append(preservedReasoningDetails, detail)
					}
				}
			}
			var preservedReasoningOpaque *completionsThinkingSignature
			replayedField := ""
			if preservedReasoningDetails == nil {
				for _, signature := range slices.Backward(signatures) {
					if signature != nil && signature.kind == "opaque" {
						preservedReasoningOpaque = signature
						break
					}
				}
			}
			if preservedReasoningDetails == nil && preservedReasoningOpaque == nil {
				for i, block := range thinkingBlocks {
					if !JSTrimIsEmpty(block.Thinking) {
						if signatures[i] != nil && signatures[i].kind == "field" {
							replayedField = signatures[i].field
						}
						break
					}
				}
			} else if preservedReasoningOpaque != nil {
				replayedField = preservedReasoningOpaque.field
			}

			var nonEmptyThinkingBlocks []ThinkingContent
			for _, block := range thinkingBlocks {
				if !JSTrimIsEmpty(block.Thinking) {
					nonEmptyThinkingBlocks = append(nonEmptyThinkingBlocks, block)
				}
			}
			if len(nonEmptyThinkingBlocks) > 0 {
				if compat.RequiresThinkingAsText {
					// Convert thinking blocks to plain text (no tags to avoid
					// model mimicking them).
					var texts []string
					for _, block := range nonEmptyThinkingBlocks {
						texts = append(texts, block.Thinking)
					}
					joined := strings.Join(texts, "\n\n")
					parts := append([]OpenAIContentPart{{Type: "text", Text: joined}}, assistantTextParts...)
					assistantMsg.Content = mustMarshalJSON(parts)
				} else {
					// Always send assistant content as a plain string.
					if assistantText.Len() > 0 {
						assistantMsg.Content = mustMarshalJSON(assistantText.String())
					}
					// reasoning_details is the structured alternative to a raw
					// reasoning field.
					if preservedReasoningDetails == nil {
						field := replayedField
						if model.Provider == "opencode-go" && field == "reasoning" {
							field = "reasoning_content"
						}
						if isOpenAICompletionsReasoningField(field) {
							var joined []string
							for _, block := range nonEmptyThinkingBlocks {
								joined = append(joined, block.Thinking)
							}
							value := strings.Join(joined, "\n")
							switch field {
							case "reasoning_content":
								assistantMsg.ReasoningContent = &value
							case "reasoning":
								assistantMsg.Reasoning = &value
							case "reasoning_text":
								assistantMsg.ReasoningText = &value
							}
						}
					}
				}
			} else if assistantText.Len() > 0 {
				assistantMsg.Content = mustMarshalJSON(assistantText.String())
			}

			for _, tc := range toolCalls {
				var customInputProperty string
				var isCustomTool bool
				if options != nil {
					customInputProperty, isCustomTool = options.GrammarToolInputProperties[tc.Name]
				}
				if isCustomTool {
					input, err := GetGrammarToolInput(tc.Name, tc.Arguments, customInputProperty)
					if err != nil {
						panic(err)
					}
					assistantMsg.ToolCalls = append(assistantMsg.ToolCalls, OpenAIToolCall{
						ID:     tc.ID,
						Type:   "custom",
						Custom: &OpenAICustom{Name: tc.Name, Input: input},
					})
					continue
				}
				assistantMsg.ToolCalls = append(assistantMsg.ToolCalls, OpenAIToolCall{
					ID:   tc.ID,
					Type: "function",
					Function: &OpenAIFunction{
						Name:      tc.Name,
						Arguments: string(mustMarshalJSON(tc.Arguments)),
					},
				})
			}
			if preservedReasoningDetails != nil {
				assistantMsg.ReasoningDetails = preservedReasoningDetails
			} else if preservedReasoningOpaque != nil {
				opaque := preservedReasoningOpaque.opaque
				assistantMsg.ReasoningOpaque = &opaque
			}
			if compat.RequiresReasoningContentOnAssistantMessages && model.Reasoning && assistantMsg.ReasoningContent == nil {
				empty := ""
				assistantMsg.ReasoningContent = &empty
			}
			// Skip assistant messages with no content and no tool calls
			// (aborted responses that got no content).
			hasContent := false
			if len(assistantMsg.Content) > 0 && string(assistantMsg.Content) != "null" {
				var s string
				if err := json.Unmarshal(assistantMsg.Content, &s); err == nil {
					hasContent = len(s) > 0
				} else {
					hasContent = len(assistantMsg.Content) > 0
				}
			}
			if !hasContent && len(assistantMsg.ToolCalls) == 0 {
				continue
			}
			params = append(params, assistantMsg)
		case *ToolResultMessage:
			var imageBlocks []OpenAIContentPart
			j := i
			for ; j < len(transformedMessages); j++ {
				toolMsg, ok := transformedMessages[j].(*ToolResultMessage)
				if !ok {
					break
				}
				var texts []string
				for _, block := range toolMsg.Content {
					if tc, ok := block.(TextContent); ok {
						texts = append(texts, tc.Text)
					}
				}
				textResult := strings.Join(texts, "\n")
				hasImages := false
				for _, block := range toolMsg.Content {
					if _, ok := block.(ImageContent); ok {
						hasImages = true
					}
				}
				// Always send tool result with text (or placeholder). Whitespace-only
				// text counts as empty: some providers reject it with a 400, which then
				// repeats on every request in the session (upstream 4dd2b149d, #8720).
				toolResultText := textResult
				if JSTrimIsEmpty(toolResultText) {
					if hasImages {
						toolResultText = "(see attached image)"
					} else {
						toolResultText = "(no tool output)"
					}
				}
				toolResultMsg := OpenAIMessage{
					Role:       "tool",
					Content:    mustMarshalJSON(toolResultText),
					ToolCallID: toolMsg.ToolCallID,
				}
				if compat.RequiresToolResultName && toolMsg.ToolName != "" {
					toolResultMsg.Name = toolMsg.ToolName
				}
				params = append(params, toolResultMsg)

				if hasImages {
					hasImageInput := false
					for _, input := range model.Input {
						if input == "image" {
							hasImageInput = true
						}
					}
					if hasImageInput {
						for _, block := range toolMsg.Content {
							if img, ok := block.(ImageContent); ok {
								imageBlocks = append(imageBlocks, OpenAIContentPart{Type: "image_url",
									ImageURL: &OpenAIImageURL{URL: "data:" + img.MimeType + ";base64," + img.Data}})
							}
						}
					}
				}
			}
			i = j - 1
			if len(imageBlocks) > 0 {
				if compat.RequiresAssistantAfterToolResult {
					params = append(params, OpenAIMessage{
						Role:    "assistant",
						Content: mustMarshalJSON("I have processed the tool results."),
					})
				}
				parts := append([]OpenAIContentPart{{Type: "text", Text: "Attached image(s) from tool result:"}}, imageBlocks...)
				params = append(params, OpenAIMessage{Role: "user", Content: mustMarshalJSON(parts)})
				lastRole = "user"
			} else {
				lastRole = RoleToolResult
			}
			continue
		}

		lastRole = RoleOf(msg)
	}
	return params
}

// sanitizeID mirrors a JavaScript non-Unicode regex: an astral character's
// two UTF-16 code units each become an underscore.
func sanitizeID(id string) string {
	// Each UTF-16 unit outside [A-Za-z0-9_-] becomes "_", so an astral
	// character (two units) becomes two.
	var sanitized strings.Builder
	sanitized.Grow(len(id))
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-':
			sanitized.WriteByte(byte(r))
		case r >= 0x10000:
			sanitized.WriteString("__")
		default:
			sanitized.WriteByte('_')
		}
	}
	return sanitized.String()
}

func isOpenAICompletionsReasoningField(field string) bool {
	return field == "reasoning" || field == "reasoning_content" || field == "reasoning_text"
}

// ConvertCompletionsMessagesOptions carry per-call conversion inputs.
type ConvertCompletionsMessagesOptions struct {
	GrammarToolInputProperties map[string]string
}

// ConvertOpenAICompletionsTools converts tool declarations (port of
// convertTools).
func ConvertOpenAICompletionsTools(tools []Tool, compat ResolvedOpenAICompletionsCompat) ([]OpenAITool, error) {
	var out []OpenAITool
	for _, tool := range tools {
		grammar, err := ResolveGrammarConstrainedSampling(tool, compat.SupportsOpenAIGrammarTools)
		if err != nil {
			return nil, err
		}
		if grammar != nil {
			out = append(out, OpenAITool{
				Type: "custom",
				Custom: &OpenAICustomDef{
					Name:        tool.Name,
					Description: tool.Description,
					Format: &OpenAIGrammarFormat{
						Type: "grammar",
						Grammar: OpenAIGrammarDef{
							Syntax:     grammar.Format,
							Definition: grammar.Definition,
						},
					},
				},
			})
			continue
		}
		supportsStrictMode := compat.SupportsStrictMode
		strict, unset, err := ResolveJSONSchemaStrictSampling(tool, supportsStrictMode, nil)
		if err != nil {
			return nil, err
		}
		var strictField *bool
		if supportsStrictMode && !unset {
			strictField = new(strict)
		} else if supportsStrictMode {
			strictField = new(false)
		}
		out = append(out, OpenAITool{
			Type: "function",
			Function: &OpenAIFunctionDef{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  GetJSONSchemaToolParameters(tool, strict && !unset),
				Strict:      strictField,
			},
		})
	}
	return out, nil
}

// ParseChunkUsage maps a ChatCompletionChunk usage object to pi's Usage
// (port of parseChunkUsage).
func ParseChunkUsage(raw []byte, model *Model) Usage {
	// Counts decode as float64, not int64: the reference reads them with
	// JSON.parse, where 10.7 stays a number, while an int64 field rejects the
	// member's whole value and silently reports 0. Truncation happens once, at
	// the arithmetic, which is where the reference's own cast falls.
	var u struct {
		PromptTokens         *float64 `json:"prompt_tokens"`
		CompletionTokens     *float64 `json:"completion_tokens"`
		CachedTokens         *float64 `json:"cached_tokens"`
		PromptCacheHitTokens *float64 `json:"prompt_cache_hit_tokens"`
		PromptTokensDetails  *struct {
			CachedTokens     *float64 `json:"cached_tokens"`
			CacheWriteTokens *float64 `json:"cache_write_tokens"`
		} `json:"prompt_tokens_details"`
		CompletionTokensDetails *struct {
			ReasoningTokens *float64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
		// Some providers report the reasoning count at the top of usage instead of
		// inside completion_tokens_details (v1.6.0, #12110).
		ReasoningTokens *float64 `json:"reasoning_tokens"`
	}
	_ = json.Unmarshal(raw, &u)

	promptTokens := deref(u.PromptTokens)
	// The reference's `??` chain (:1471-1472) has no number test, unlike its
	// Mistral twin (mistral-conversations.ts:547), so a provider that sends
	// `cached_tokens: "9"` makes it emit `cacheRead: "9"` and string-concatenate
	// `totalTokens` into `"390"` — both typed `number` upstream. The port's typed
	// decode reports 0 instead. Recorded as D754; a malformed field from a
	// provider is not a reason to widen `Usage.CacheRead` to `any`.
	cacheReadTokens := int64(0)
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens != nil {
		cacheReadTokens = jsnum.ToInt64(*u.PromptTokensDetails.CachedTokens)
	} else if u.PromptCacheHitTokens != nil {
		cacheReadTokens = jsnum.ToInt64(*u.PromptCacheHitTokens)
	} else if u.CachedTokens != nil {
		cacheReadTokens = jsnum.ToInt64(*u.CachedTokens)
	}
	cacheWriteTokens := int64(0)
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CacheWriteTokens != nil {
		cacheWriteTokens = jsnum.ToInt64(*u.PromptTokensDetails.CacheWriteTokens)
	}
	input := jsnum.ToInt64(max(0, float64(promptTokens)-float64(cacheReadTokens)-float64(cacheWriteTokens)))
	outputTokens := jsnum.ToInt64(deref(u.CompletionTokens))
	usage := Usage{
		Input:       input,
		Output:      outputTokens,
		CacheRead:   cacheReadTokens,
		CacheWrite:  cacheWriteTokens,
		TotalTokens: jsnum.ToInt64(float64(input) + float64(outputTokens) + float64(cacheReadTokens) + float64(cacheWriteTokens)),
		Cost:        UsageCost{},
	}
	// Upstream always reports a numeric reasoning count
	// (`completion_tokens_details?.reasoning_tokens || 0`), so an absent block
	// still serializes "reasoning":0 in the assistant message.
	// `a || b || 0` is an OR chain, not a nullish one: a falsy 0 inside the
	// details block must fall through to the top-level count. That is the case
	// #12110 added the top-level fallback for, since Copilot reports 0 there and
	// the real count at the top (D701).
	reasoning := int64(0)
	if details := u.CompletionTokensDetails; details != nil && details.ReasoningTokens != nil && *details.ReasoningTokens != 0 {
		reasoning = jsnum.ToInt64(*details.ReasoningTokens)
	} else if u.ReasoningTokens != nil {
		reasoning = jsnum.ToInt64(*u.ReasoningTokens)
	}
	usage.Reasoning = &reasoning
	// The reference builds this usage as one literal with `reasoning` before
	// `totalTokens` (D642).
	usage = UsageWithSplitsBeforeTotal(usage)
	CalculateCost(model, &usage)
	if IsOpenRouterModel(model) {
		if accounting, ok := parseOpenRouterUsageAccounting(raw); ok {
			ApplyOpenRouterReportedCost(&usage, accounting)
		}
	}
	return usage
}

// MapOpenAICompletionsStopReason maps a finish_reason (port of mapStopReason).
func MapOpenAICompletionsStopReason(reason string) (stopReason StopReason, errorMessage string, err error) {
	switch reason {
	case "stop", "end":
		return StopStop, "", nil
	case "length":
		return StopLength, "", nil
	case "function_call", "tool_calls":
		return StopToolUse, "", nil
	case "content_filter":
		return StopError, "Provider finish_reason: content_filter", nil
	case "network_error":
		return StopError, "Provider finish_reason: network_error", nil
	default:
		return StopError, "Provider finish_reason: " + reason, nil
	}
}

// ResolveThinkingTokenBudgetField resolves the budget field name
// (port of resolveThinkingTokenBudgetField).
func ResolveThinkingTokenBudgetField(compat ResolvedOpenAICompletionsCompat) ThinkingTokenBudgetField {
	if compat.ThinkingTokenBudgetField != "" {
		return compat.ThinkingTokenBudgetField
	}
	if compat.SupportsThinkingTokenBudget {
		return ThinkingTokenBudgetVLLM
	}
	return ""
}

// BuildOpenAICompletionsParams builds the streaming request body
// (port of buildParams).
func BuildOpenAICompletionsParams(model *Model, context TranscriptContext, options *OpenAICompletionsOptions, compat *ResolvedOpenAICompletionsCompat, cacheRetention CacheRetention, grammarToolInputProperties map[string]string) (*OpenAICompletionsParams, error) {
	if options == nil {
		options = &OpenAICompletionsOptions{}
	}
	if compat == nil {
		resolved := GetOpenAICompletionsCompat(model)
		compat = &resolved
	}
	if cacheRetention == "" {
		cacheRetention = ResolveCacheRetention(options.CacheRetention, options.Env)
	}
	if grammarToolInputProperties == nil {
		grammarToolInputProperties = CreateGrammarToolInputProperties(GetDeclaredTools(context.Messages), compat.SupportsOpenAIGrammarTools)
	}
	transcriptTools := ResolveTranscriptTools(context.Messages, completionsToolSupport(*compat))
	messages, convertErr := convertOpenAICompletionsMessages(model, context, *compat, &ConvertCompletionsMessagesOptions{
		GrammarToolInputProperties: grammarToolInputProperties,
	})
	if convertErr != nil {
		return nil, convertErr
	}
	cacheControl := getOpenAICompatCacheControl(*compat, cacheRetention)

	params := &OpenAICompletionsParams{
		Model:    model.ID,
		Messages: messages,
		Stream:   true,
	}
	// promptCacheKeyMode gates the field: "disabled" never sends it, "enabled"
	// sends it whenever caching is active, and "auto" only to OpenAI or with
	// long cache retention support.
	supportsPromptCacheKey := compat.PromptCacheKeyMode == "enabled" ||
		(compat.PromptCacheKeyMode == "auto" &&
			(strings.Contains(model.BaseURL, "api.openai.com") ||
				(cacheRetention == CacheRetentionLong && compat.SupportsLongCacheRetention)))
	if cacheRetention != CacheRetentionNone && supportsPromptCacheKey {
		if options.SessionID != "" {
			clamped := ClampOpenAIPromptCacheKey(options.SessionID)
			params.PromptCacheKey = &clamped
		}
	}
	if cacheRetention == CacheRetentionLong && compat.SupportsLongCacheRetention {
		retention := "24h"
		params.PromptCacheRetention = &retention
	}
	if compat.SupportsUsageInStreaming {
		params.StreamOptions = &OpenAIStreamOptions{IncludeUsage: true}
	}
	if compat.SupportsStore {
		params.Store = new(false)
	}
	if options.MaxTokens != nil && *options.MaxTokens != 0 {
		if compat.MaxTokensField == "max_tokens" {
			params.MaxTokens = new(int64(*options.MaxTokens))
		} else {
			params.MaxCompletionTokens = new(int64(*options.MaxTokens))
		}
	}
	if options.Temperature != nil {
		params.Temperature = options.Temperature
	}
	if len(transcriptTools.RequestTools) > 0 {
		tools, err := ConvertOpenAICompletionsTools(transcriptTools.RequestTools, *compat)
		if err != nil {
			return nil, err
		}
		params.Tools = tools
		if compat.ZaiToolStream {
			params.ToolStream = new(true)
		}
	} else if compat.RequiresToolsWithToolHistory && hasOpenAIToolHistory(context.Messages) {
		// Some proxies in front of Anthropic (older LiteLLM) require the tools
		// param when the conversation has tool_calls/tool_results.
		params.Tools = []OpenAITool{}
	}
	if cacheControl != nil {
		applyOpenAIAnthropicCacheControl(messages, params.Tools, cacheControl)
	}
	if len(options.ToolChoice) > 0 {
		params.ToolChoice = options.ToolChoice
	}
	if compat.VllmPriority != nil {
		params.Priority = compat.VllmPriority
	}

	// Thinking format dispatch.
	if compat.ThinkingFormat == "zai" && model.Reasoning {
		if options.ReasoningEffort != "" {
			params.Thinking = &OpenAIThinkingParam{Type: "enabled", ClearThinking: new(false)}
		} else {
			params.Thinking = &OpenAIThinkingParam{Type: "disabled"}
		}
		if options.ReasoningEffort != "" && compat.SupportsReasoningEffort {
			effort := resolveLevelMapValue(model, options.ReasoningEffort, true)
			if effort != nil {
				params.ReasoningEffort = effort
			}
		}
	} else if compat.ThinkingFormat == "qwen" && model.Reasoning {
		params.EnableThinking = new(options.ReasoningEffort != "")
		if options.ReasoningEffort != "" && compat.SupportsReasoningEffort {
			params.ReasoningEffort = resolveLevelMapValueOrLevel(model, options.ReasoningEffort)
		}
	} else if compat.ThinkingFormat == "qwen-chat-template" && model.Reasoning {
		params.ChatTemplateKwargs = map[string]any{
			"enable_thinking":   options.ReasoningEffort != "",
			"preserve_thinking": true,
		}
	} else if compat.ThinkingFormat == "chat-template" && model.Reasoning {
		kwargs := buildChatTemplateValues(model, options, compat.ChatTemplateKwargs, resolveClampedThinkingBudget(model, options, params))
		if kwargs != nil {
			params.ChatTemplateKwargs = kwargs
		}
	} else if compat.ThinkingFormat == "baseten" && model.Reasoning {
		args := buildChatTemplateValues(model, options, compat.ChatTemplateArgs, resolveClampedThinkingBudget(model, options, params))
		if args != nil {
			params.ChatTemplateArgs = args
		}
		if compat.SupportsReasoningEffort {
			requested := options.ReasoningEffort
			var effort *string
			if requested != "" {
				effort = resolveLevelMapValue(model, requested, true)
			} else {
				// `mappedEffort === undefined ? requestedEffort : ...` with an
				// undefined requested effort at off: an absent off mapping
				// sends nothing, not the literal "off".
				effort = resolveLevelMapValue(model, ThinkOff, false)
			}
			if effort != nil {
				params.ReasoningEffort = effort
			}
		}
	} else if compat.ThinkingFormat == "deepseek" && model.Reasoning {
		if options.ReasoningEffort != "" {
			params.Thinking = &OpenAIThinkingParam{Type: "enabled"}
		} else if !thinkingLevelMapOffIsNull(model) {
			params.Thinking = &OpenAIThinkingParam{Type: "disabled"}
		}
		if options.ReasoningEffort != "" && compat.SupportsReasoningEffort {
			params.ReasoningEffort = resolveLevelMapValueOrLevel(model, options.ReasoningEffort)
		}
	} else if compat.ThinkingFormat == "openrouter" && model.Reasoning {
		if options.ReasoningEffort != "" {
			params.ReasoningObj = &OpenAIReasoningParam{Effort: resolveLevelMapValueOrLevel(model, options.ReasoningEffort)}
		} else if !thinkingLevelMapOffIsNull(model) {
			// Upstream sends `thinkingLevelMap?.off ?? "none"`: a missing off
			// mapping means "none", not the literal level name (CR-213).
			if mapped := resolveLevelMapValue(model, ThinkOff, false); mapped != nil {
				params.ReasoningObj = &OpenAIReasoningParam{Effort: mapped}
			} else {
				none := "none"
				params.ReasoningObj = &OpenAIReasoningParam{Effort: &none}
			}
		}
	} else if compat.ThinkingFormat == "together" && model.Reasoning {
		params.ReasoningObj = &OpenAIReasoningParam{Enabled: new(options.ReasoningEffort != "")}
		if options.ReasoningEffort != "" && compat.SupportsReasoningEffort {
			params.ReasoningEffort = resolveLevelMapValueOrLevel(model, options.ReasoningEffort)
		}
	} else if compat.ThinkingFormat == "string-thinking" && model.Reasoning {
		if options.ReasoningEffort != "" {
			// upstream: map?.[effort] ?? effort, so a null mapping sends the
			// requested level name rather than "none".
			level := options.ReasoningEffort
			if mapped := resolveLevelMapValueOrLevel(model, options.ReasoningEffort); mapped != nil {
				level = *mapped
			}
			params.ThinkingString = &level
		} else if !thinkingLevelMapOffIsNull(model) {
			none := resolveLevelMapValueOrNone(model, ThinkOff)
			params.ThinkingString = &none
		}
	} else if options.ReasoningEffort != "" && model.Reasoning && compat.SupportsReasoningEffort {
		params.ReasoningEffort = resolveLevelMapValueOrLevel(model, options.ReasoningEffort)
	} else if options.ReasoningEffort == "" && model.Reasoning && compat.SupportsReasoningEffort {
		if mapped, ok := model.ThinkingLevelMap[ThinkOff]; ok && mapped != nil {
			params.ReasoningEffort = mapped
		}
	}

	// Cap reasoning with a top-level budget field, independent of the
	// thinking format.
	if field := ResolveThinkingTokenBudgetField(*compat); field != "" {
		if budget := resolveClampedThinkingBudget(model, options, params); budget != nil {
			params.ThinkingTokenBudget = new(int64(*budget))
			params.ThinkingTokenBudgetField = field
		}
	}

	// OpenRouter provider routing preferences: the reference assigns the whole
	// property whenever model.compat.openRouterRouting is truthy, including an
	// explicit empty object (openai-completions.ts:906-908).
	if model.Compat != nil && model.Compat.OpenAICompletions != nil && model.Compat.OpenAICompletions.OpenRouterRouting != nil {
		params.ProviderRouting = mustMarshalJSON(model.Compat.OpenAICompletions.OpenRouterRouting)
	}
	// Vercel AI Gateway routing preferences: a JSON array is truthy in
	// JavaScript, so an explicit empty array is sent while an absent or null
	// member (nil slice) is not.
	if model.Compat != nil && model.Compat.OpenAICompletions != nil && model.Compat.OpenAICompletions.VercelGatewayRouting != nil {
		routing := model.Compat.OpenAICompletions.VercelGatewayRouting
		if routing.Only != nil || routing.Order != nil {
			gateway := map[string][]string{}
			if routing.Only != nil {
				gateway["only"] = routing.Only
			}
			if routing.Order != nil {
				gateway["order"] = routing.Order
			}
			params.ProviderOptions = mustMarshalJSON(map[string]any{"gateway": gateway})
		}
	}

	// Sampling params merged last so custom keys override the named fields,
	// with the thinking-level override between the model and the request.
	extras, extraOrder := ResolveSamplingParamsWithOrder(model, samplingThinkingLevel(options.ReasoningEffort), options.SamplingParams, options.SamplingParamsOrder)
	if len(extras) > 0 {
		params.SamplingExtras = extras
		params.SamplingExtraOrder = extraOrder
	}

	return params, nil
}

// resolveLevelMapValue maps a thinking level through thinkingLevelMap.
// fallbackToRequested: when nothing is mapped, return the requested level
// itself (upstream `?? options.reasoningEffort`).
func resolveLevelMapValue(model *Model, level ThinkingLevel, fallbackToRequested bool) *string {
	if mapped, ok := model.ThinkingLevelMap[level]; ok {
		if mapped != nil {
			return mapped
		}
		return nil // explicit null: unsupported
	}
	if fallbackToRequested && level != "" {
		return new(level)
	}
	return nil
}

// resolveLevelMapValueOrLevel mirrors upstream's `map?.[level] ?? level`: a
// missing mapping and an explicit null both fall back to the requested level
// name, because JavaScript's ?? treats null like undefined. That differs from
// resolveLevelMapValue, which names upstream's `map?.[level] === undefined`
// test and keeps null as "unsupported".
func resolveLevelMapValueOrLevel(model *Model, level ThinkingLevel) *string {
	if mapped, ok := model.ThinkingLevelMap[level]; ok && mapped != nil {
		return mapped
	}
	if level == "" {
		return nil
	}
	return new(level)
}

func resolveLevelMapValueOrNone(model *Model, level ThinkingLevel) string {
	if mapped, ok := model.ThinkingLevelMap[level]; ok && mapped != nil {
		return *mapped
	}
	return "none"
}

// thinkingLevelMapOffIsNull reports whether thinkingLevelMap.off === null
// (meaning disabled-thinking must NOT be sent).
func thinkingLevelMapOffIsNull(model *Model) bool {
	mapped, ok := model.ThinkingLevelMap[ThinkOff]
	return ok && mapped == nil
}

func hasOpenAIToolHistory(messages []Message) bool {
	for _, msg := range messages {
		switch m := msg.(type) {
		case *ToolResultMessage:
			return true
		case *AssistantMessage:
			for _, block := range m.Content {
				switch call := block.(type) {
				case ToolCall:
					return true
				case *ToolCall:
					if call != nil {
						return true
					}
				}
			}
		}
	}
	return false
}

func getOpenAICompatCacheControl(compat ResolvedOpenAICompletionsCompat, cacheRetention CacheRetention) *AnthropicCacheControl {
	if compat.CacheControlFormat != "anthropic" || cacheRetention == CacheRetentionNone {
		return nil
	}
	cc := &AnthropicCacheControl{Type: "ephemeral"}
	if cacheRetention == CacheRetentionLong && compat.SupportsLongCacheRetention {
		ttl := "1h"
		cc.TTL = &ttl
	}
	return cc
}

func applyOpenAIAnthropicCacheControl(messages []OpenAIMessage, tools []OpenAITool, cacheControl *AnthropicCacheControl) {
	// System prompt (first system/developer message).
	for i := range messages {
		if messages[i].Role == "system" || messages[i].Role == "developer" {
			addCacheControlToInstruction(&messages[i], cacheControl)
			break
		}
	}
	// Last tool.
	if len(tools) > 0 {
		tools[len(tools)-1].CacheControl = cacheControl
	}
	// Last user/assistant/tool message.
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" || messages[i].Role == "assistant" || messages[i].Role == "tool" {
			if addCacheControlToOpenAIMessage(&messages[i], cacheControl) {
				return
			}
		}
	}
}

func addCacheControlToInstruction(message *OpenAIMessage, cacheControl *AnthropicCacheControl) bool {
	return addCacheControlToOpenAIMessage(message, cacheControl)
}

func addCacheControlToOpenAIMessage(message *OpenAIMessage, cacheControl *AnthropicCacheControl) bool {
	// String content: convert to a parts array with the marker.
	var text string
	if err := json.Unmarshal(message.Content, &text); err == nil {
		if len(text) == 0 {
			return false
		}
		message.Content = mustMarshalJSON([]OpenAIContentPart{{
			Type: "text", Text: text, CacheControl: cacheControl,
		}})
		return true
	}
	// Parts array: mark the last text part.
	var parts []OpenAIContentPart
	if err := json.Unmarshal(message.Content, &parts); err != nil {
		return false
	}
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i].Type == "text" {
			parts[i].CacheControl = cacheControl
			message.Content = mustMarshalJSON(parts)
			return true
		}
	}
	return false
}

// completionsThinkingSignature is a decoded thinking-block signature: the
// kind it names and its payload (upstream CompletionsThinkingSignature in
// api/openai-completions-reasoning.ts).
type completionsThinkingSignature struct {
	kind    string // "field", "details" or "opaque"
	field   string // "field" and "opaque": the reasoning field name
	details []json.RawMessage
	opaque  string
}

// decodeThinkingSignature decodes a stored signature. The formats are the ones
// every earlier session may hold, so all three stay readable.
func decodeThinkingSignature(signature string) *completionsThinkingSignature {
	if signature == "" {
		return nil
	}
	if isOpenAICompletionsReasoningField(signature) {
		return &completionsThinkingSignature{kind: "field", field: signature}
	}
	switch signature[0] {
	case '[':
		var list []json.RawMessage
		if json.Unmarshal([]byte(signature), &list) != nil || len(list) == 0 {
			return nil
		}
		for _, detail := range list {
			if !isOpenAIReasoningDetail(detail) {
				return nil
			}
		}
		return &completionsThinkingSignature{kind: "details", details: list}
	case '{':
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(signature), &fields) != nil || fields == nil {
			return nil
		}
		opaqueRaw, ok := fields["reasoning_opaque"]
		if !ok {
			return nil
		}
		var opaque string
		if json.Unmarshal(opaqueRaw, &opaque) != nil || opaque == "" {
			return nil
		}
		fieldRaw, hasField := fields["field"]
		if !hasField {
			return &completionsThinkingSignature{kind: "opaque", opaque: opaque}
		}
		var field string
		if json.Unmarshal(fieldRaw, &field) != nil || !isOpenAICompletionsReasoningField(field) {
			return nil
		}
		return &completionsThinkingSignature{kind: "opaque", field: field, opaque: opaque}
	}
	return nil
}

// encodeOpaqueThinkingSignature writes Copilot's opaque replay data in the
// format decodeThinkingSignature reads, omitting an absent field.
func encodeOpaqueThinkingSignature(field, opaque string) string {
	var fields orderedJSONFields
	if field != "" {
		fields.setAny("field", field)
	}
	fields.setAny("reasoning_opaque", opaque)
	encoded, _ := fields.marshal()
	return string(encoded)
}

// firstReasoningDetails returns the details of the first signature that decodes
// as a reasoning_details array.
func firstReasoningDetails(signatures []*completionsThinkingSignature) []json.RawMessage {
	for _, signature := range signatures {
		if signature != nil && signature.kind == "details" {
			return signature.details
		}
	}
	return nil
}

// parseLegacyEncryptedReasoningDetailJSON parses a legacy encrypted reasoning
// detail from a tool-call thought signature, keeping the source member order
// and normalizing the string escapes the way JSON.parse/JSON.stringify do.
func parseLegacyEncryptedReasoningDetailJSON(signature string) json.RawMessage {
	if signature == "" {
		return nil
	}
	value, err := decodeOrderedJSON([]byte(signature))
	if err != nil || value.Object == nil || !isOpenAIReasoningDetail(json.RawMessage(signature)) {
		return nil
	}
	typeValue, hasType := value.Object.get("type")
	idValue, hasID := value.Object.get("id")
	dataValue, hasData := value.Object.get("data")
	if !hasType || !typeValue.IsString || typeValue.String != "reasoning.encrypted" ||
		!hasID || !idValue.IsString || idValue.String == "" ||
		!hasData || !dataValue.IsString || dataValue.String == "" {
		return nil
	}
	return encodeSchemaValue(value)
}

// parseOpenAIReasoningDetail validates a streamed reasoning_details delta and
// normalizes a signature-only `reasoning.text` delta to `text: ""`. OpenRouter and
// Bifrost send Claude's final signature chunk with no `text` member; the strict
// validator rejects it, which dropped the signature (pi v1.8.0 a9ee7a358,
// openai-completions-reasoning.ts). Returns nil when the delta is not usable.
func parseOpenAIReasoningDetail(raw json.RawMessage) json.RawMessage {
	if isOpenAIReasoningDetail(raw) {
		return raw
	}
	fields, err := decodeOrderedJSON(raw)
	if err != nil || fields.Object == nil {
		return nil
	}
	object := fields.Object
	// Narrow: only reasoning.text, only a present non-empty string signature, and
	// only when text is absent or null. The rest of the shape must already be valid,
	// which the common-field check below leaves to isOpenAIReasoningDetail's twin.
	if schemaString(object, "type") != "reasoning.text" {
		return nil
	}
	textRaw, hasText := object.get("text")
	if hasText && !textRaw.Null {
		return nil
	}
	// `typeof signature === "string" && signature.length > 0`.
	sigRaw, ok := object.get("signature")
	if !ok || !sigRaw.IsString || sigRaw.String == "" {
		return nil
	}
	// The common fields must pass the same checks a valid delta gets, so validate
	// the normalized shape with the strict validator rather than duplicating them.
	object.set("text", &schemaValue{IsString: true, String: ""})
	normalized := encodeSchemaValue(fields)
	if !isOpenAIReasoningDetail(normalized) {
		return nil
	}
	return normalized
}

// isOpenAIReasoningDetail validates one reasoning detail object.
func isOpenAIReasoningDetail(raw json.RawMessage) bool {
	var candidate map[string]json.RawMessage
	if err := json.Unmarshal(raw, &candidate); err != nil {
		return false
	}
	// The reference's hasValidCommonReasoningDetailFields:
	//   (id === undefined || id === null || typeof id === "string") &&
	//   (format === undefined || typeof format === "string") &&
	//   (index === undefined || typeof index === "number")
	// so a null id is allowed and a null format or index is not. Decoding into a
	// Go value cannot express the difference: json.Unmarshal accepts null for a
	// string and leaves "" (and 0 for a number), so each key's shape is checked
	// before it is decoded (D621).
	isNullJSON := func(raw json.RawMessage) bool {
		return string(bytes.TrimSpace(raw)) == "null"
	}
	hasValidCommon := func() bool {
		if idRaw, ok := candidate["id"]; ok && !isNullJSON(idRaw) {
			var s string
			if json.Unmarshal(idRaw, &s) != nil {
				return false
			}
		}
		if formatRaw, ok := candidate["format"]; ok {
			if isNullJSON(formatRaw) {
				return false
			}
			var s string
			if json.Unmarshal(formatRaw, &s) != nil {
				return false
			}
		}
		if indexRaw, ok := candidate["index"]; ok {
			if isNullJSON(indexRaw) {
				return false
			}
			trimmed := bytes.TrimSpace(indexRaw)
			if len(trimmed) == 0 || (trimmed[0] != '-' && (trimmed[0] < '0' || trimmed[0] > '9')) {
				return false
			}
			// JSON.parse turns an out-of-range number into Infinity, which is
			// still typeof "number"; json.Number keeps the token without a
			// float64 range error.
			var number json.Number
			if json.Unmarshal(trimmed, &number) != nil {
				return false
			}
		}
		return true
	}
	typeRaw, hasType := candidate["type"]
	if !hasType {
		return false
	}
	var typ string
	if json.Unmarshal(typeRaw, &typ) != nil {
		return false
	}
	// The payload fields are checked with `typeof === "string"`, which a null is
	// not; decoding alone would accept it as "".
	isStringJSON := func(raw json.RawMessage) bool {
		if isNullJSON(raw) {
			return false
		}
		var s string
		return json.Unmarshal(raw, &s) == nil
	}
	switch typ {
	case "reasoning.summary":
		if summaryRaw, ok := candidate["summary"]; ok {
			return isStringJSON(summaryRaw) && hasValidCommon()
		}
		return false
	case "reasoning.encrypted":
		if dataRaw, ok := candidate["data"]; ok {
			return isStringJSON(dataRaw) && hasValidCommon()
		}
		return false
	case "reasoning.text":
		if textRaw, ok := candidate["text"]; ok {
			if !isStringJSON(textRaw) {
				return false
			}
			// signature: undefined, null, or a string.
			if sigRaw, ok := candidate["signature"]; ok && !isNullJSON(sigRaw) {
				var sig string
				if json.Unmarshal(sigRaw, &sig) != nil {
					return false
				}
			}
			return hasValidCommon()
		}
		return false
	default:
		return false
	}
}

// resolveClampedThinkingBudget resolves the thinking budget under the
// response ceiling (port of resolveClampedThinkingBudget).
func resolveClampedThinkingBudget(model *Model, options *OpenAICompletionsOptions, params *OpenAICompletionsParams) *int {
	if options.ReasoningEffort == "" || !model.Reasoning {
		return nil
	}
	var ceiling int64
	if params.MaxTokens != nil {
		ceiling = *params.MaxTokens
	} else if params.MaxCompletionTokens != nil {
		ceiling = *params.MaxCompletionTokens
	} else {
		ceiling = model.MaxTokens
	}
	budget := ClampThinkingBudgetToAnswerRoom(
		ThinkingBudgetForLevel(options.ReasoningEffort, options.ThinkingBudgets), int(ceiling))
	if budget > 0 {
		return &budget
	}
	return nil
}

// buildChatTemplateValues resolves $var placeholders in chat template values
// (port of buildChatTemplateValues).
func buildChatTemplateValues(model *Model, options *OpenAICompletionsOptions, values map[string]json.RawMessage, thinkingBudget *int) map[string]any {
	resolved := map[string]any{}
	for key, raw := range values {
		var value struct {
			Var         string `json:"$var"`
			OmitWhenOff bool   `json:"omitWhenOff"`
		}
		// The reference returns the value unchanged only when it is not an
		// object (`typeof value !== "object" || value === null`). A JSON object
		// AND a JSON array are both "object" to it, so an object without $var
		// and an array reach the reasoning-effort fallback instead of being sent
		// literally; an object decodes into value, an array does not, so both
		// are probed for object-ness.
		isObject := false
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 {
			isObject = trimmed[0] == '{' || trimmed[0] == '['
		}
		if isObject {
			_ = json.Unmarshal(raw, &value)
		}
		if !isObject {
			var literal any
			if err := json.Unmarshal(raw, &literal); err == nil {
				resolved[key] = literal
			}
			continue
		}
		reasoningEffort := options.ReasoningEffort
		if reasoningEffort == "" && value.OmitWhenOff {
			continue
		}
		switch value.Var {
		case "thinking.enabled":
			resolved[key] = reasoningEffort != ""
		case "thinking.budget":
			// undefined budget omits the key (upstream returns undefined).
			if thinkingBudget != nil {
				resolved[key] = *thinkingBudget
			}
		default:
			// `map?.[level] === undefined ? reasoningEffort : ...`: a missing
			// mapping falls back to the requested level name, but when the
			// request is off there is no level name (upstream's value is
			// undefined), so an absent or null off mapping omits the key
			// instead of sending the literal "off". An explicit empty-string
			// mapping is a string value and is sent as "".
			var effort *string
			if reasoningEffort != "" {
				effort = resolveLevelMapValue(model, reasoningEffort, true)
			} else {
				effort = resolveLevelMapValue(model, ThinkOff, false)
			}
			if effort != nil {
				resolved[key] = *effort
			}
		}
	}
	if len(resolved) == 0 {
		return nil
	}
	return resolved
}
