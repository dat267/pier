package ai

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of the streaming half of api/openai-responses.ts and
// openai-responses-shared.ts: the params builder, the SSE event loop, and
// streamSimple.

// BuildOpenAIResponsesParams builds the streaming request body
// (port of buildParams).
func BuildOpenAIResponsesParams(model *Model, context TranscriptContext, options *OpenAIResponsesOptions, compat *ResolvedOpenAIResponsesCompat, grammarToolInputProperties map[string]string) (*OpenAIResponsesParams, error) {
	return BuildOpenAIResponsesParamsWithProviders(model, context, options, compat, grammarToolInputProperties, nil)
}

// BuildOpenAIResponsesParamsWithProviders is BuildOpenAIResponsesParams with an
// explicit tool-call provider set.
func BuildOpenAIResponsesParamsWithProviders(
	model *Model,
	context TranscriptContext,
	options *OpenAIResponsesOptions,
	compat *ResolvedOpenAIResponsesCompat,
	grammarToolInputProperties map[string]string,
	toolCallProviders map[string]bool,
) (*OpenAIResponsesParams, error) {
	if options == nil {
		options = &OpenAIResponsesOptions{}
	}
	if compat == nil {
		resolved := GetOpenAIResponsesCompat(model)
		compat = &resolved
	}
	if grammarToolInputProperties == nil {
		grammarToolInputProperties = CreateGrammarToolInputProperties(
			GetDeclaredTools(context.Messages), compat.SupportsOpenAIGrammarTools)
	}
	transcriptTools := ResolveTranscriptTools(context.Messages, GetResponsesToolSupport(
		compat.SupportsMidConvoSystemMessages, compat.SupportsAdditionalTools, compat.SupportsToolSearch))
	toolOptions := &ConvertResponsesToolsOptions{
		SupportsStrictMode:         compat.SupportsStrictMode,
		SupportsOpenAIGrammarTools: compat.SupportsOpenAIGrammarTools,
	}
	input, err := ConvertResponsesMessages(model, context, &ConvertResponsesMessagesOptions{
		ToolCallProviders:              toolCallProviders,
		GrammarToolInputProperties:     grammarToolInputProperties,
		SupportsMidConvoSystemMessages: compat.SupportsMidConvoSystemMessages,
		SupportsAdditionalTools:        compat.SupportsAdditionalTools,
		SupportsToolSearch:             compat.SupportsToolSearch,
		ToolOptions:                    toolOptions,
		ConfigurationUpdateEffort:      getConfigurationUpdateEffort(model, options, *compat),
	})
	if err != nil {
		return nil, err
	}

	cacheRetention := ResolveCacheRetention(options.CacheRetention, options.Env)
	// Port of isChatGPTSignIn/buildParams: subscription tokens sent directly
	// to OpenAI reject cache controls, output-token caps, and temperature.
	omitUnsupportedFields := model.Provider == "openai" && model.BaseURL == OpenAIChatGPTResource &&
		options.APIKey != "" && !strings.HasPrefix(options.APIKey, "sk-")
	params := &OpenAIResponsesParams{
		Model:  model.ID,
		Input:  input,
		Stream: true,
		Store:  new(false),
	}
	// promptCacheKeyMode "disabled" never sends the key (v1.5.2
	// providers/compat-schema.ts); "auto" and "enabled" both send it whenever
	// caching is active on this API.
	if compat.PromptCacheKeyMode != "disabled" &&
		(cacheRetention != CacheRetentionNone || model.API == APIAzureOpenAIResponses) && options.SessionID != "" {
		clamped := ClampOpenAIPromptCacheKey(options.SessionID)
		params.PromptCacheKey = &clamped
	}
	if !omitUnsupportedFields && model.API != APIAzureOpenAIResponses {
		if retention := GetPromptCacheRetention(*compat, cacheRetention); retention != "" {
			params.PromptCacheRetention = &retention
		}
		params.PromptCacheOptions = GetPromptCacheOptions(*compat, cacheRetention)
	}

	if options.MaxTokens != nil && *options.MaxTokens != 0 && compat.SupportsMaxOutputTokens && !omitUnsupportedFields {
		tokens := int64(max(*options.MaxTokens, openAIResponsesMinOutputTokens))
		params.MaxOutputTokens = &tokens
	}
	if options.Temperature != nil && !omitUnsupportedFields {
		params.Temperature = options.Temperature
	}
	// The azure dialect has no service-tier option (azure-openai-responses.ts
	// declares AzureOpenAIResponsesOptions without one), so it never sends the
	// field even when a caller shares the responses options.
	if options.ServiceTier != "" && model.API != APIAzureOpenAIResponses {
		tier := options.ServiceTier
		params.ServiceTier = &tier
	}
	if len(transcriptTools.RequestTools) > 0 {
		converted, err := ConvertResponsesTools(transcriptTools.RequestTools, toolOptions)
		if err != nil {
			return nil, err
		}
		params.Tools = converted
	}
	if len(options.ToolChoice) > 0 {
		params.ToolChoice = options.ToolChoice
	}

	reasoningEffort := options.ReasoningEffort
	if reasoningEffort == "" && options.ReasoningSummary != "" {
		reasoningEffort = "medium"
	}
	if model.Reasoning {
		if reasoningEffort != "" {
			var requestedEffort string
			if options.ReasoningEffort != "" {
				if mapped, ok := model.ThinkingLevelMap[options.ReasoningEffort]; ok && mapped != nil {
					requestedEffort = *mapped
				} else {
					requestedEffort = options.ReasoningEffort
				}
			} else {
				requestedEffort = reasoningEffort
			}
			effort := requestedEffort
			if getConfigurationUpdateEffort(model, options, *compat) != "" {
				effort = configurationUpdateRequestEffort
			}
			summary := cmp.Or(options.ReasoningSummary, "auto")
			params.Reasoning = &OpenAIResponsesReasoning{Effort: effort, Summary: summary}
			params.Include = []string{"reasoning.encrypted_content"}
		} else if model.Provider != "github-copilot" {
			offMapped, hasOff := model.ThinkingLevelMap[ThinkOff]
			if !hasOff || offMapped != nil {
				effort := "none"
				if hasOff && offMapped != nil {
					effort = *offMapped
				}
				params.Reasoning = &OpenAIResponsesReasoning{Effort: effort}
			}
		}
		if model.Provider == "xai" {
			params.Include = []string{"reasoning.encrypted_content"}
		}
	}

	extras, extraOrder := ResolveSamplingParamsWithOrder(model, samplingThinkingLevel(reasoningEffort), options.SamplingParams, options.SamplingParamsOrder)
	if len(extras) > 0 {
		params.SamplingExtras = extras
		params.SamplingExtraOrder = extraOrder
	}
	return params, nil
}

// MarshalJSON emits upstream's key order plus sampling extras merged last.
// Members keep their first-assignment order, as in the params object literal.
func (p *OpenAIResponsesParams) MarshalJSON() ([]byte, error) {
	var fields orderedJSONFields
	set := fields.setAny
	if err := set("model", p.Model); err != nil {
		return nil, err
	}
	fields.set("input", p.Input)
	if err := set("stream", p.Stream); err != nil {
		return nil, err
	}
	if p.PromptCacheKey != nil {
		if err := set("prompt_cache_key", *p.PromptCacheKey); err != nil {
			return nil, err
		}
	}
	if p.PromptCacheRetention != nil {
		if err := set("prompt_cache_retention", *p.PromptCacheRetention); err != nil {
			return nil, err
		}
	}
	if p.PromptCacheOptions != nil {
		if err := set("prompt_cache_options", p.PromptCacheOptions); err != nil {
			return nil, err
		}
	}
	if p.Store != nil {
		if err := set("store", *p.Store); err != nil {
			return nil, err
		}
	}
	if p.MaxOutputTokens != nil {
		if err := set("max_output_tokens", *p.MaxOutputTokens); err != nil {
			return nil, err
		}
	}
	if p.Temperature != nil {
		if err := set("temperature", *p.Temperature); err != nil {
			return nil, err
		}
	}
	if p.ServiceTier != nil {
		if err := set("service_tier", *p.ServiceTier); err != nil {
			return nil, err
		}
	}
	if p.Tools != nil {
		if err := set("tools", p.Tools); err != nil {
			return nil, err
		}
	}
	if len(p.ToolChoice) > 0 {
		fields.set("tool_choice", p.ToolChoice)
	}
	if p.Reasoning != nil {
		if err := set("reasoning", p.Reasoning); err != nil {
			return nil, err
		}
	}
	if p.Include != nil {
		if err := set("include", p.Include); err != nil {
			return nil, err
		}
	}
	// Sampling params are merged last so they override the named fields, in
	// JavaScript assignment order.
	for _, key := range orderedSamplingKeys(p.SamplingExtras, p.SamplingExtraOrder) {
		fields.set(key, p.SamplingExtras[key])
	}
	return fields.marshal()
}

// responsesStreamEvent is one Responses SSE event (subset pi consumes).
type responsesStreamEvent struct {
	Type string `json:"type"`
	// Raw is the decoded event JSON, kept so dialects can rewrite it without
	// losing fields the typed subset does not model, and so error payloads are
	// read with JavaScript truthiness instead of typed fields.
	Raw         json.RawMessage `json:"-"`
	Delta       string          `json:"delta,omitempty"`
	Arguments   string          `json:"arguments,omitempty"`
	Input       string          `json:"input,omitempty"`
	OutputIndex int             `json:"output_index"`
	Item        json.RawMessage `json:"item,omitempty"`
	Response    json.RawMessage `json:"response,omitempty"`
	// Error keeps the raw top-level error member: the SDK throws an APIError
	// when it is truthy, whatever its JSON type.
	Error json.RawMessage `json:"error,omitempty"`
}

// schemaValueJSString renders a parsed JSON value the way a JavaScript template
// literal renders it: undefined/null/booleans/numbers/strings, Array.join for
// arrays, and [object Object] for objects.
func schemaValueJSString(value *schemaValue) string {
	switch {
	case value == nil || value.IsUndefined:
		return "undefined"
	case value.Null:
		return "null"
	case value.IsBool:
		if value.Bool {
			return "true"
		}
		return "false"
	case value.IsNumber:
		return JSNumberToString(value.Number)
	case value.IsBigInt:
		return value.BigInt
	case value.IsString:
		return value.String
	case value.IsArray:
		parts := make([]string, len(value.Array))
		for index, item := range value.Array {
			// Array.prototype.join renders null and undefined as empty.
			if item == nil || item.Null || item.IsUndefined {
				continue
			}
			parts[index] = schemaValueJSString(item)
		}
		return strings.Join(parts, ",")
	case value.Object != nil:
		return "[object Object]"
	default:
		return ""
	}
}

// responsesAPIErrorMessage mirrors openai core/error.js APIError.makeMessage
// with no status: a truthy error uses its truthy message (a string as-is, else
// JSON.stringify), otherwise JSON.stringify(error). An absent error has no
// message at all.
func responsesAPIErrorMessage(errorValue *schemaValue) string {
	if schemaValueTruthy(errorValue) {
		if errorValue.Object != nil {
			if message, ok := errorValue.Object.get("message"); ok && schemaValueTruthy(message) {
				if message.IsString {
					return message.String
				}
				return string(encodeSchemaValue(message))
			}
		}
		return string(encodeSchemaValue(errorValue))
	}
	return "(no status code or body)"
}

// responsesErrorEventMessage mirrors processResponsesStream's flat error-event
// throw (openai-responses-shared.ts:843-844): JavaScript template-literal
// coercion of code and message, including "undefined" for missing fields.
func responsesErrorEventMessage(raw json.RawMessage) string {
	value := decodeSchemaValue(raw)
	code, message := "undefined", "undefined"
	if value.Object != nil {
		if field, ok := value.Object.get("code"); ok {
			code = schemaValueJSString(field)
		}
		if field, ok := value.Object.get("message"); ok {
			message = schemaValueJSString(field)
		}
	}
	return "Error Code " + code + ": " + message
}

// responsesFailedMessage mirrors processResponsesStream's response.failed
// message (openai-responses-shared.ts:848-854): JavaScript truthiness and
// template-literal coercion of the raw error and incomplete_details fields.
func responsesFailedMessage(raw json.RawMessage, output *AssistantMessage) string {
	responseBody := decodeSchemaValue(raw)
	var errorValue, detailsValue *schemaValue
	if responseBody.Object != nil {
		if field, ok := responseBody.Object.get("status"); ok && field.IsString {
			status := field.String
			output.RawStopReason = &status
		}
		if field, ok := responseBody.Object.get("error"); ok {
			errorValue = field
		}
		if field, ok := responseBody.Object.get("incomplete_details"); ok {
			detailsValue = field
		}
	}
	if schemaValueTruthy(errorValue) {
		code, message := "unknown", "no message"
		if errorValue.Object != nil {
			if field, ok := errorValue.Object.get("code"); ok && schemaValueTruthy(field) {
				code = schemaValueJSString(field)
			}
			if field, ok := errorValue.Object.get("message"); ok && schemaValueTruthy(field) {
				message = schemaValueJSString(field)
			}
		}
		return code + ": " + message
	}
	if detailsValue != nil && detailsValue.Object != nil {
		if reason, ok := detailsValue.Object.get("reason"); ok && schemaValueTruthy(reason) {
			return "incomplete: " + schemaValueJSString(reason)
		}
	}
	return "Unknown error (no error details in response)"
}

// responsesItem is the parsed subset of a Responses output item.
type responsesItem struct {
	Type      string  `json:"type"`
	ID        string  `json:"id"`
	CallID    string  `json:"call_id"`
	Name      string  `json:"name"`
	Input     *string `json:"input,omitempty"`
	Arguments string  `json:"arguments,omitempty"`
	Namespace *string `json:"namespace,omitempty"`
	Phase     string  `json:"phase,omitempty"`
	Summary   []struct {
		Text string `json:"text"`
	} `json:"summary,omitempty"`
	Content []struct {
		Type    string `json:"type"`
		Text    string `json:"text,omitempty"`
		Refusal string `json:"refusal,omitempty"`
	} `json:"content,omitempty"`
	EncryptedContent *string `json:"encrypted_content,omitempty"`
}

// recordReasoningRemovals stores the replayed reasoning items the API withheld,
// with the reason for each: from GPT-6.2 on, OpenAI removes reasoning that follows
// an edit of earlier input (`prefix_mismatch`) and reasoning created under another
// organization, end user or model. `turn_boundary` removals are left out, because
// a model that uses only current-turn reasoning reports every earlier turn's items
// on every request, which would grow the session quadratically
// (openai-responses-shared.ts appendReasoningRemovals, v1.6.0).
func recordReasoningRemovals(output *AssistantMessage, transformations json.RawMessage) {
	// The reference only checks Array.isArray and reads each entry with optional
	// chaining, so wrong-shaped fields and malformed entries are ignored rather
	// than dropping the terminal response (openai-responses-shared.ts:883-900).
	value := decodeSchemaValue(transformations)
	if !value.IsArray {
		return
	}
	// The reference builds each entry with the literal
	// `({ type, id, action, reason }) => ({ type, id, action, reason })`
	// (openai-responses-shared.ts:893), so present members keep that fixed
	// order while missing source members become undefined and are omitted by
	// JSON.stringify. Details is a json.RawMessage that reaches the persisted
	// session verbatim (D770).
	var removals []string
	for _, transformation := range value.Array {
		if transformation == nil || transformation.Object == nil {
			continue
		}
		typeValue, hasType := transformation.Object.get("type")
		actionValue, hasAction := transformation.Object.get("action")
		if !hasType || !hasAction || !typeValue.IsString || typeValue.String != "reasoning" ||
			!actionValue.IsString || actionValue.String != "removed" {
			continue
		}
		if reasonValue, hasReason := transformation.Object.get("reason"); hasReason &&
			reasonValue.IsString && reasonValue.String == "turn_boundary" {
			continue
		}
		var entry strings.Builder
		entry.WriteByte('{')
		written := 0
		for _, name := range []string{"type", "id", "action", "reason"} {
			field, ok := transformation.Object.get(name)
			if !ok {
				continue
			}
			if written > 0 {
				entry.WriteByte(',')
			}
			written++
			key, _ := MarshalJSON(name)
			entry.Write(key)
			entry.WriteByte(':')
			entry.Write(encodeSchemaValue(field))
		}
		entry.WriteByte('}')
		removals = append(removals, entry.String())
	}
	if len(removals) == 0 {
		return
	}
	details := json.RawMessage(`{"transformations":[` + strings.Join(removals, ",") + `]}`)
	AppendAssistantMessageDiagnostic(output, CreateAssistantMessageDiagnostic("openai_input_transformations", nil, details))
}

// jsonParseFloat decodes a JSON number with JSON.parse's double semantics:
// an out-of-range literal becomes ±Infinity instead of failing the whole object.
// It rejects non-numbers the way decoding into float64 does.
type jsonParseFloat float64

func (f *jsonParseFloat) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		*f = 0
		return nil
	}
	value, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return err
	}
	*f = jsonParseFloat(value)
	return nil
}

// responsesTerminalResponse is the parsed terminal response payload.
type responsesTerminalResponse struct {
	ID          string  `json:"id"`
	Status      string  `json:"status"`
	ServiceTier *string `json:"service_tier,omitempty"`
	Usage       *struct {
		InputTokens        jsonParseFloat `json:"input_tokens"`
		OutputTokens       jsonParseFloat `json:"output_tokens"`
		TotalTokens        jsonParseFloat `json:"total_tokens"`
		InputTokensDetails *struct {
			CachedTokens     jsonParseFloat `json:"cached_tokens"`
			CacheWriteTokens jsonParseFloat `json:"cache_write_tokens"`
		} `json:"input_tokens_details"`
		OutputTokensDetails *struct {
			ReasoningTokens jsonParseFloat `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	} `json:"usage"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	// InputTransformations lists what the API changed in the replayed input, such
	// as reasoning items it withheld; see recordReasoningRemovals.
	InputTransformations json.RawMessage   `json:"input_transformations,omitempty"`
	Output               []json.RawMessage `json:"output"`
}

// responsesOutputSlot tracks one in-flight output block.
type responsesOutputSlot struct {
	kind           string // "thinking" | "text" | "toolCall"
	contentIndex   int
	thinking       *ThinkingContent
	text           *TextContent
	thinkingBuffer *strings.Builder
	textBuffer     *strings.Builder
	toolCall       *responsesStreamingToolCall
}

// responsesStreamingToolCall is the live tool-call accumulator.
type responsesStreamingToolCall struct {
	call        ToolCall
	args        *streamingArguments
	customInput *struct {
		property   string
		jsonBuffer GrammarToolInputJSONBuffer
	}
}

// ProcessResponsesStream consumes the Responses SSE stream
// (port of processResponsesStream).
func ProcessResponsesStream(
	ctx context.Context,
	body io.Reader,
	output *AssistantMessage,
	stream *AssistantMessageEventStream,
	model *Model,
	options *OpenAIResponsesOptions,
	grammarToolInputProperties map[string]string,
) error {
	sawTerminalResponseEvent := false
	unfinishedToolCalls := map[int]bool{}
	outputSlots := map[int]*responsesOutputSlot{}
	// Keyed by item id; the slot also carries the content index the merged
	// signature must be written back to.
	reasoningSlotsByID := map[string]*responsesOutputSlot{}

	applyMessagePhaseStopReason := func(item *responsesItem) {
		if item.Type == "message" && item.Phase == "final_answer" {
			output.StopReason = StopStop
		}
	}
	getSlot := func(outputIndex int, kind string) *responsesOutputSlot {
		slot := outputSlots[outputIndex]
		if slot == nil || slot.kind != kind {
			return nil
		}
		return slot
	}
	createSlot := func(outputIndex int, item *responsesItem) *responsesOutputSlot {
		switch item.Type {
		case "reasoning":
			block := ThinkingContent{Thinking: ""}
			output.Content = append(output.Content, block)
			slot := &responsesOutputSlot{
				kind: "thinking", thinking: &block, thinkingBuffer: &strings.Builder{},
				contentIndex: len(output.Content) - 1,
			}
			outputSlots[outputIndex] = slot
			stream.Push(AssistantMessageEvent{Type: EventThinkingStart, ContentIndex: slot.contentIndex, Partial: output})
			return slot
		case "message":
			applyMessagePhaseStopReason(item)
			block := TextContent{Text: ""}
			output.Content = append(output.Content, block)
			slot := &responsesOutputSlot{
				kind: "text", text: &block, textBuffer: &strings.Builder{},
				contentIndex: len(output.Content) - 1,
			}
			outputSlots[outputIndex] = slot
			stream.Push(AssistantMessageEvent{Type: EventTextStart, ContentIndex: slot.contentIndex, Partial: output})
			return slot
		case "function_call":
			call := ToolCall{ID: item.CallID + "|" + item.ID, Name: item.Name, Arguments: json.RawMessage("{}"), Namespace: item.Namespace}
			output.Content = append(output.Content, call)
			args := &streamingArguments{}
			if item.Arguments != "" {
				call.Arguments = args.Append(item.Arguments)
				output.Content[len(output.Content)-1] = call
			}
			slot := &responsesOutputSlot{
				kind: "toolCall", contentIndex: len(output.Content) - 1,
				toolCall: &responsesStreamingToolCall{call: call, args: args},
			}
			unfinishedToolCalls[slot.contentIndex] = true
			outputSlots[outputIndex] = slot
			stream.Push(AssistantMessageEvent{Type: EventToolcallStart, ContentIndex: slot.contentIndex, Partial: output})
			return slot
		case "custom_tool_call":
			inputProperty := "input"
			if grammarToolInputProperties != nil {
				if prop, ok := grammarToolInputProperties[item.Name]; ok {
					inputProperty = prop
				}
			}
			call := ToolCall{
				ID: item.CallID + "|" + item.ID, Name: item.Name,
				Arguments: mustMarshalJSON(map[string]string{inputProperty: deref(item.Input)}),
				Namespace: item.Namespace,
			}
			output.Content = append(output.Content, call)
			slot := &responsesOutputSlot{
				kind: "toolCall", contentIndex: len(output.Content) - 1,
				toolCall: &responsesStreamingToolCall{
					call: call,
					customInput: &struct {
						property   string
						jsonBuffer GrammarToolInputJSONBuffer
					}{property: inputProperty},
				},
			}
			unfinishedToolCalls[slot.contentIndex] = true
			outputSlots[outputIndex] = slot
			stream.Push(AssistantMessageEvent{Type: EventToolcallStart, ContentIndex: slot.contentIndex, Partial: output})
			return slot
		default:
			return nil
		}
	}
	getOrCreateSlot := func(outputIndex int, item *responsesItem) *responsesOutputSlot {
		if slot, ok := outputSlots[outputIndex]; ok {
			return slot
		}
		return createSlot(outputIndex, item)
	}
	updateContent := func(slot *responsesOutputSlot) {
		switch slot.kind {
		case "thinking":
			output.Content[slot.contentIndex] = *slot.thinking
		case "text":
			output.Content[slot.contentIndex] = *slot.text
		case "toolCall":
			output.Content[slot.contentIndex] = slot.toolCall.call
		}
	}
	// pushToolCallDelta pushes even an empty argument delta, as upstream
	// does for every function_call_arguments.delta.
	pushToolCallDelta := func(slot *responsesOutputSlot, delta string) {
		if slot == nil {
			return
		}
		event := AssistantMessageEvent{Type: EventToolcallDelta, ContentIndex: slot.contentIndex, Delta: delta, Partial: output}
		if slot.toolCall != nil && slot.toolCall.args != nil {
			event = event.withArguments(slot.toolCall.args)
		}
		stream.Push(event)
	}
	// pushCustomInputDelta pushes a custom-input JSON delta; the helpers return
	// "" where upstream's return undefined.
	pushCustomInputDelta := func(slot *responsesOutputSlot, delta string) {
		if delta != "" {
			pushToolCallDelta(slot, delta)
		}
	}
	customToolCallInput := func(slot *responsesOutputSlot) string {
		if slot.toolCall.customInput == nil {
			return ""
		}
		var args map[string]json.RawMessage
		if json.Unmarshal(slot.toolCall.call.Arguments, &args) == nil {
			if raw, ok := args[slot.toolCall.customInput.property]; ok {
				var s string
				if json.Unmarshal(raw, &s) == nil {
					return s
				}
			}
		}
		return ""
	}
	appendCustomToolCallInput := func(slot *responsesOutputSlot, nextInput string, closing bool) string {
		if slot.toolCall.customInput == nil {
			return ""
		}
		delta, ok, err := AppendGrammarToolInputJSONDelta(&slot.toolCall.customInput.jsonBuffer, slot.toolCall.customInput.property, nextInput, closing)
		if err != nil {
			panic(err)
		}
		if !ok {
			return ""
		}
		slot.toolCall.call.Arguments = mustMarshalJSON(map[string]string{slot.toolCall.customInput.property: nextInput})
		updateContent(slot)
		return delta
	}

	// Azure OpenAI can omit reasoning.encrypted_content from
	// response.output_item.done and provide it only in the terminal
	// response; backfill for stateless multi-turn replay (#6409).
	backfillReasoningSignatures := func(responseOutput []json.RawMessage) {
		for _, raw := range responseOutput {
			var item responsesItem
			if json.Unmarshal(raw, &item) != nil || item.Type != "reasoning" || item.EncryptedContent == nil || *item.EncryptedContent == "" {
				continue
			}
			slot := reasoningSlotsByID[item.ID]
			if slot == nil || slot.thinking == nil || slot.thinking.ThinkingSignature == nil || *slot.thinking.ThinkingSignature == "" {
				continue
			}
			// Match `{...storedItem, encrypted_content}`: replace an existing
			// empty member without moving its key or appending a duplicate.
			stored, err := decodeOrderedJSONFields(json.RawMessage(*slot.thinking.ThinkingSignature))
			if err != nil {
				continue
			}
			if raw, ok := stored.raw("encrypted_content"); ok {
				var encrypted string
				if json.Unmarshal(raw, &encrypted) != nil || encrypted != "" {
					continue
				}
			}
			encrypted, _ := MarshalJSON(*item.EncryptedContent)
			stored.set("encrypted_content", encrypted)
			encoded, err := stored.marshal()
			if err != nil {
				continue
			}
			signature := string(encoded)
			slot.thinking.ThinkingSignature = &signature
			// The block inside output.Content is a copy; write it back so the
			// persisted and emitted message carries the merged signature.
			updateContent(slot)
		}
	}
	finalizeResponse := func(response *responsesTerminalResponse) {
		sawTerminalResponseEvent = true
		backfillReasoningSignatures(response.Output)
		if response.ID != "" {
			id := response.ID
			output.ResponseID = &id
		}
		if response.Usage != nil {
			cachedTokens := float64(0)
			cacheWriteTokens := float64(0)
			if response.Usage.InputTokensDetails != nil {
				cachedTokens = float64(response.Usage.InputTokensDetails.CachedTokens)
				cacheWriteTokens = float64(response.Usage.InputTokensDetails.CacheWriteTokens)
			}
			inputTokens := float64(response.Usage.InputTokens)
			outputTokens := float64(response.Usage.OutputTokens)
			totalTokens := float64(response.Usage.TotalTokens)
			output.Usage = Usage{
				// OpenAI includes cached and cache-write tokens in
				// input_tokens, so subtract both.
				Input:       jsnum.ToInt64(max(0, inputTokens-cachedTokens-cacheWriteTokens)),
				Output:      jsnum.ToInt64(outputTokens),
				CacheRead:   jsnum.ToInt64(cachedTokens),
				CacheWrite:  jsnum.ToInt64(cacheWriteTokens),
				TotalTokens: jsnum.ToInt64(totalTokens),
				Cost:        UsageCost{},
			}
			// Upstream always reports a numeric reasoning count
			// (`output_tokens_details?.reasoning_tokens || 0`), so an absent
			// block still serializes "reasoning":0.
			reasoningTokens := float64(0)
			if response.Usage.OutputTokensDetails != nil {
				reasoningTokens = float64(response.Usage.OutputTokensDetails.ReasoningTokens)
			}
			reasoning := jsnum.ToInt64(reasoningTokens)
			output.Usage.Reasoning = &reasoning
			// The reference builds this usage as one literal with
			// `reasoning` before `totalTokens` (D642).
			output.Usage = UsageWithSplitsBeforeTotal(output.Usage)
		}
		CalculateCost(model, &output.Usage)
		serviceTier := ""
		if options != nil {
			serviceTier = options.ServiceTier
		}
		if response.ServiceTier != nil {
			serviceTier = *response.ServiceTier
		}
		if options != nil && options.ResolveServiceTier != nil {
			serviceTier = options.ResolveServiceTier(response.ServiceTier, options.ServiceTier)
		}
		applyResponsesServiceTierPricing(&output.Usage, serviceTier, model)
		status := response.Status
		incompleteReason := ""
		if response.IncompleteDetails != nil {
			incompleteReason = response.IncompleteDetails.Reason
		}
		rawStop := status
		if incompleteReason != "" {
			rawStop = status + "." + incompleteReason
		}
		output.RawStopReason = &rawStop
		mapped, errMsg, err := mapResponsesStopReason(status, incompleteReason)
		if err != nil {
			panic(err)
		}
		output.StopReason = mapped
		if errMsg == "" {
			output.ErrorMessage = nil
		} else {
			output.ErrorMessage = &errMsg
		}
		hasToolCall := false
		for _, block := range output.Content {
			if _, ok := block.(ToolCall); ok {
				hasToolCall = true
			}
		}
		if hasToolCall && output.StopReason == StopStop {
			output.StopReason = StopToolUse
		}
		recordReasoningRemovals(output, response.InputTransformations)
	}

	// A provider event the decoder accepts can still carry a value the handlers
	// reject; they report that with panic(err) and the reference's surrounding
	// try/catch (openai-responses.ts:248) turns it into the stream's error. Recover
	// it here so it becomes iterErr instead of unwinding out of this function,
	// which the Codex path calls directly with nothing above it to recover
	// (a custom_tool_call_input.done that contradicts the streamed input).
	var handlerErr error
	iterErr := iterateResponsesEventsUntil(ctx, body, func(event *responsesStreamEvent) (keep bool) {
		if handlerErr != nil {
			return false
		}
		defer func() {
			if recovered := recover(); recovered != nil {
				if err, ok := recovered.(error); ok {
					handlerErr = err
				} else {
					handlerErr = JSRecoveredError(recovered)
				}
			}
			if handlerErr != nil {
				keep = false
			}
		}()
		if options != nil && options.OnProviderStreamEvent != nil {
			options.OnProviderStreamEvent(event.Raw, model)
		}
		if bytes.Equal(bytes.TrimSpace(event.Raw), []byte("null")) {
			// The reference's loop reads event.type after the hook; a JSON null
			// event throws this TypeError instead of being skipped.
			panic(errors.New("Cannot read properties of null (reading 'type')"))
		}
		switch event.Type {
		case "response.created":
			// Upstream assigns output.responseId = event.response.id, so an
			// empty id is recorded and a missing one clears it.
			var response struct {
				ID *string `json:"id"`
			}
			if json.Unmarshal(event.Response, &response) == nil {
				output.ResponseID = response.ID
			}
		case "response.output_item.added":
			var item responsesItem
			if json.Unmarshal(event.Item, &item) == nil {
				createSlot(event.OutputIndex, &item)
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			slot := getSlot(event.OutputIndex, "thinking")
			if slot == nil {
				return true
			}
			slot.thinkingBuffer.WriteString(event.Delta)
			slot.thinking.Thinking = slot.thinkingBuffer.String()
			updateContent(slot)
			stream.Push(AssistantMessageEvent{Type: EventThinkingDelta, ContentIndex: slot.contentIndex, Delta: event.Delta, Partial: output})
		case "response.reasoning_summary_part.done":
			slot := getSlot(event.OutputIndex, "thinking")
			if slot == nil {
				return true
			}
			slot.thinkingBuffer.WriteString("\n\n")
			slot.thinking.Thinking = slot.thinkingBuffer.String()
			updateContent(slot)
			stream.Push(AssistantMessageEvent{Type: EventThinkingDelta, ContentIndex: slot.contentIndex, Delta: "\n\n", Partial: output})
		case "response.output_text.delta", "response.refusal.delta":
			slot := getSlot(event.OutputIndex, "text")
			if slot == nil {
				return true
			}
			slot.textBuffer.WriteString(event.Delta)
			slot.text.Text = slot.textBuffer.String()
			updateContent(slot)
			stream.Push(AssistantMessageEvent{Type: EventTextDelta, ContentIndex: slot.contentIndex, Delta: event.Delta, Partial: output})
		case "response.function_call_arguments.delta":
			slot := getSlot(event.OutputIndex, "toolCall")
			if slot == nil || slot.toolCall.args == nil {
				return true
			}
			slot.toolCall.call.Arguments = slot.toolCall.args.Append(event.Delta)
			updateContent(slot)
			pushToolCallDelta(slot, event.Delta)
		case "response.function_call_arguments.done":
			slot := getSlot(event.OutputIndex, "toolCall")
			if slot == nil || slot.toolCall.args == nil {
				return true
			}
			// Upstream replaces the streamed text and keeps the partial value;
			// only output_item.done finishes the arguments.
			previous := slot.toolCall.args.String()
			slot.toolCall.args.Reset()
			slot.toolCall.call.Arguments = slot.toolCall.args.Append(event.Arguments)
			updateContent(slot)
			if strings.HasPrefix(event.Arguments, previous) {
				if delta := event.Arguments[len(previous):]; delta != "" {
					pushToolCallDelta(slot, delta)
				}
			}
		case "response.custom_tool_call_input.delta":
			slot := getSlot(event.OutputIndex, "toolCall")
			if slot == nil || slot.toolCall.customInput == nil {
				return true
			}
			pushCustomInputDelta(slot, appendCustomToolCallInput(slot, customToolCallInput(slot)+event.Delta, false))
		case "response.custom_tool_call_input.done":
			slot := getSlot(event.OutputIndex, "toolCall")
			if slot == nil || slot.toolCall.customInput == nil {
				return true
			}
			pushCustomInputDelta(slot, appendCustomToolCallInput(slot, event.Input, true))
		case "response.output_item.done":
			var item responsesItem
			if json.Unmarshal(event.Item, &item) != nil {
				// The reference reads the SDK-parsed `event.item`, so a
				// wrong-typed member is harmless; failing the decode dropped the
				// completed item and its final content. Keep the members that
				// fit, and skip only a non-object.
				if !decodeMembersTolerant(event.Item, &item) {
					return true
				}
			}
			applyMessagePhaseStopReason(&item)
			slot := getOrCreateSlot(event.OutputIndex, &item)

			switch {
			case item.Type == "reasoning" && slot != nil && slot.kind == "thinking":
				var summaryTexts, contentTexts []string
				for _, s := range item.Summary {
					summaryTexts = append(summaryTexts, s.Text)
				}
				for _, c := range item.Content {
					contentTexts = append(contentTexts, c.Text)
				}
				if joined := strings.Join(summaryTexts, "\n\n"); joined != "" {
					slot.thinking.Thinking = joined
				} else if joined := strings.Join(contentTexts, "\n\n"); joined != "" {
					slot.thinking.Thinking = joined
				}
				signature := string(mustMarshalJSON(event.Item))
				slot.thinking.ThinkingSignature = &signature
				reasoningSlotsByID[item.ID] = slot
				updateContent(slot)
				stream.Push(AssistantMessageEvent{Type: EventThinkingEnd, ContentIndex: slot.contentIndex, Content: slot.thinking.Thinking, Partial: output})
				delete(outputSlots, event.OutputIndex)
			case item.Type == "message" && slot != nil && slot.kind == "text":
				var builder strings.Builder
				for _, c := range item.Content {
					if c.Type == "output_text" {
						builder.WriteString(c.Text)
					} else {
						builder.WriteString(c.Refusal)
					}
				}
				slot.text.Text = builder.String()
				signature := EncodeTextSignatureV1(item.ID, item.Phase)
				slot.text.TextSignature = &signature
				updateContent(slot)
				stream.Push(AssistantMessageEvent{Type: EventTextEnd, ContentIndex: slot.contentIndex, Content: slot.text.Text, Partial: output})
				delete(outputSlots, event.OutputIndex)
			case item.Type == "function_call" && slot != nil && slot.kind == "toolCall" && slot.toolCall.args != nil:
				arguments := item.Arguments
				if arguments == "" {
					arguments = slot.toolCall.args.String()
				}
				if arguments == "" {
					arguments = "{}"
				}
				if arguments == slot.toolCall.args.String() {
					slot.toolCall.call.Arguments, slot.toolCall.call.ArgumentsError = slot.toolCall.args.Finish()
				} else {
					slot.toolCall.call.Arguments, slot.toolCall.call.ArgumentsError = ParseToolCallArguments(arguments)
				}
				if item.Namespace != nil {
					slot.toolCall.call.Namespace = item.Namespace
				}
				slot.toolCall.args = nil
				delete(unfinishedToolCalls, slot.contentIndex)
				updateContent(slot)
				call := slot.toolCall.call
				stream.Push(AssistantMessageEvent{Type: EventToolcallEnd, ContentIndex: slot.contentIndex, ToolCall: &call, Partial: output})
				delete(outputSlots, event.OutputIndex)
			case item.Type == "custom_tool_call" && slot != nil && slot.kind == "toolCall" && slot.toolCall.customInput != nil:
				nextInput := customToolCallInput(slot)
				if item.Input != nil {
					nextInput = *item.Input
				}
				pushCustomInputDelta(slot, appendCustomToolCallInput(slot, nextInput, true))
				if item.Namespace != nil {
					slot.toolCall.call.Namespace = item.Namespace
				}
				slot.toolCall.customInput = nil
				delete(unfinishedToolCalls, slot.contentIndex)
				updateContent(slot)
				call := slot.toolCall.call
				stream.Push(AssistantMessageEvent{Type: EventToolcallEnd, ContentIndex: slot.contentIndex, ToolCall: &call, Partial: output})
				delete(outputSlots, event.OutputIndex)
			}
		case "response.completed", "response.incomplete":
			var response responsesTerminalResponse
			if json.Unmarshal(event.Response, &response) == nil {
				finalizeResponse(&response)
			}
		case "error":
			panic(errors.New(responsesErrorEventMessage(event.Raw)))
		case "response.failed":
			sawTerminalResponseEvent = true
			panic(errors.New(responsesFailedMessage(event.Response, output)))
		}
		return true
	})
	if handlerErr != nil {
		return handlerErr
	}
	if iterErr != nil {
		return iterErr
	}
	if !sawTerminalResponseEvent {
		return errors.New("OpenAI Responses stream ended before a terminal response event")
	}
	// The agent runs every tool call in the final message. Refuse to hand over
	// calls whose output_item.done never arrived: their arguments may be cut off
	// or mixed up, e.g. when a non-compliant server omits output_index. Finished
	// calls clear their entry as the done event is handled (upstream 1b2aa0ca0).
	if output.StopReason == StopToolUse {
		for idx, block := range output.Content {
			call, ok := block.(ToolCall)
			if !ok || !unfinishedToolCalls[idx] {
				continue
			}
			return fmt.Errorf("OpenAI Responses stream completed with an unfinished tool call: %s (%s)",
				call.Name, call.ID)
		}
	}
	return nil
}

// iterateResponsesEvents decodes the Responses SSE stream, stopping at
// [DONE]. The `[DONE]` comparison and the JSON parse mirror the SDK's streaming
// loop (openai/core/streaming.mjs:100-130, D753): no trim, JSON.parse accepts
// every JSON value, and a truthy top-level `error` (or an `event: error` frame)
// throws the APIError.makeMessage text before any event is yielded.
func iterateResponsesEvents(ctx context.Context, body io.Reader, emit func(event *responsesStreamEvent)) error {
	return iterateResponsesEventsUntil(ctx, body, func(event *responsesStreamEvent) bool {
		emit(event)
		return true
	})
}

func iterateResponsesEventsUntil(ctx context.Context, body io.Reader, emit func(event *responsesStreamEvent) bool) error {
	return iterateResponsesEventsImpl(ctx, body, emit, true, false)
}

// iterateResponsesEventsImpl decodes the SSE stream. checkErrorMember is true
// for the OpenAI Responses SDK: it consumes the SSE event name "error" and
// throws on a truthy top-level error member before yielding an event. The
// Codex backend mapper consumes already-decoded events and handles errors
// itself, so it passes false. trimData trims each event's data with JavaScript
// String.prototype.trim for the Codex SSE loop; the OpenAI SDK does not trim.
func iterateResponsesEventsImpl(ctx context.Context, body io.Reader, emit func(event *responsesStreamEvent) bool, checkErrorMember bool, trimData bool) error {
	scanner := newSSEScanner(body)
	decoder := &SSEDecoder{}
	stopped := false
	send := func(eventName, data string) error {
		if data == "[DONE]" {
			return nil
		}
		raw := json.RawMessage(data)
		if checkErrorMember && eventName == "error" {
			if !json.Valid(raw) {
				return errors.New("Error reading response: malformed server-sent event JSON.")
			}
			value := decodeSchemaValue(raw)
			errorValue := value
			if value.Object != nil {
				if field, ok := value.Object.get("error"); ok && !field.Null {
					errorValue = field
				}
			}
			return errors.New(responsesAPIErrorMessage(errorValue))
		}
		emitEvent := func(parsed *responsesStreamEvent) {
			parsed.Raw = raw
			if !emit(parsed) {
				stopped = true
			}
		}
		var parsed responsesStreamEvent
		if json.Unmarshal(raw, &parsed) == nil {
			if checkErrorMember && len(parsed.Error) > 0 {
				errorValue := decodeSchemaValue(parsed.Error)
				if schemaValueTruthy(errorValue) {
					return errors.New(responsesAPIErrorMessage(errorValue))
				}
			}
			emitEvent(&parsed)
			return nil
		}
		if !json.Valid(raw) {
			return errors.New("Error reading response: malformed server-sent event JSON.")
		}
		// JSON.parse accepts every JSON value, and the SDK reads event members
		// without validating them, so a scalar or a wrong-typed sibling must not
		// drop the event.
		if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '{' {
			emitEvent(&parsed)
			return nil
		}
		if !decodeMembersTolerant(raw, &parsed) {
			emitEvent(&parsed)
			return nil
		}
		if checkErrorMember && len(parsed.Error) > 0 {
			errorValue := decodeSchemaValue(parsed.Error)
			if schemaValueTruthy(errorValue) {
				return errors.New(responsesAPIErrorMessage(errorValue))
			}
		}
		emitEvent(&parsed)
		return nil
	}
	for scanner.Scan() {
		if ctxErr(ctx) != nil {
			return ctxErr(ctx)
		}
		if event := decoder.decodeLine(scanner.Text()); event != nil {
			data := event.Data
			if trimData {
				data = JSTrim(data)
			}
			if err := send(event.Event, data); err != nil {
				return err
			}
			if stopped || data == "[DONE]" {
				return nil
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if event := decoder.flush(); event != nil {
		data := event.Data
		if trimData {
			data = JSTrim(data)
		}
		if err := send(event.Event, data); err != nil {
			return err
		}
	}
	return nil
}

// mapResponsesStopReason maps a Responses status (plus incomplete reason).
func mapResponsesStopReason(status string, incompleteReason string) (StopReason, string, error) {
	switch status {
	case "":
		return StopStop, "", nil
	case "completed":
		return StopStop, "", nil
	case "incomplete":
		if incompleteReason == "max_output_tokens" {
			return StopLength, "", nil
		}
		if incompleteReason != "" {
			return StopError, "Response incomplete: " + incompleteReason, nil
		}
		return StopError, "Response incomplete without a provider reason", nil
	case "failed", "cancelled":
		return StopError, "", nil
	case "in_progress", "queued":
		return StopStop, "", nil
	default:
		return "", "", fmt.Errorf("Unhandled stop reason: %s", status)
	}
}

// getServiceTierCostMultiplier: flex halves cost; priority/fast doubles (2.5x on
// gpt-5.5).
func getServiceTierCostMultiplier(model *Model, serviceTier string) float64 {
	switch serviceTier {
	case "flex":
		return 0.5
	case "priority", "fast":
		if model.ID == "gpt-5.5" {
			return 2.5
		}
		return 2
	default:
		return 1
	}
}

// applyServiceTierPricing scales the computed cost and recomputes the total.
func applyServiceTierPricing(usage *Usage, serviceTier string, model *Model) {
	scaleUsageCost(usage, getServiceTierCostMultiplier(model, serviceTier))
}

func scaleUsageCost(usage *Usage, multiplier float64) {
	if multiplier == 1 {
		return
	}
	usage.Cost.Input *= multiplier
	usage.Cost.Output *= multiplier
	usage.Cost.CacheRead *= multiplier
	usage.Cost.CacheWrite *= multiplier
	usage.Cost.Total = usage.Cost.Input + usage.Cost.Output + usage.Cost.CacheRead + usage.Cost.CacheWrite
}

// applyResponsesServiceTierPricing applies the dialect's callback passed to
// processResponsesStream: Azure passes none, Codex passes its own multiplier
// (no "fast" case), and OpenAI passes the shared one including "fast".
func applyResponsesServiceTierPricing(usage *Usage, serviceTier string, model *Model) {
	switch model.API {
	case APIAzureOpenAIResponses:
		return
	case APIOpenAICodexResponses:
		scaleUsageCost(usage, CodexServiceTierMultiplier(model, serviceTier))
	default:
		applyServiceTierPricing(usage, serviceTier, model)
	}
}

// StreamOpenAIResponses implements the openai-responses stream function.
func StreamOpenAIResponses(model *Model, context TranscriptContext, options *OpenAIResponsesOptions) *AssistantMessageEventStream {
	return streamOpenAIResponses(model, context, options, nil)
}

// openAIResponsesStreamConfig parameterizes the shared Responses streaming loop
// for the OpenAI and Azure dialects.
type openAIResponsesStreamConfig struct {
	// errorPrefix labels provider failures.
	errorPrefix string
	// noStopReasonMessage is reported when the stream ends without a stop reason.
	noStopReasonMessage string
	// toolCallProviders selects the tool-call id form the dialect expects.
	toolCallProviders map[string]bool
	// modelName resolves the request's model field (Azure sends the deployment
	// name).
	modelName func(model *Model, options *OpenAIResponsesOptions) string
	// buildRequest issues the streaming call.
	buildRequest func(
		ctx context.Context, model *Model, body []byte, apiKey string,
		options *OpenAIResponsesOptions, compat ResolvedOpenAIResponsesCompat,
		cacheSessionID string, messages []Message,
	) (*http.Request, error)
	// chatGPTHints adds the ChatGPT usage links to subscription-sharing
	// errors; only the OpenAI dialect adds them (openai-responses.ts:254-261).
	chatGPTHints bool
}

func defaultOpenAIErrorPrefix(model *Model) string {
	prefix := "OpenAI"
	if model != nil && model.Provider != "openai" {
		prefix = model.Provider
	}
	return prefix + " API error"
}

// buildOpenAIResponsesRequest posts the params to the provider's /responses
// endpoint with bearer auth.
func buildOpenAIResponsesRequest(
	ctx context.Context, model *Model, body []byte, apiKey string,
	options *OpenAIResponsesOptions, compat ResolvedOpenAIResponsesCompat,
	cacheSessionID string, messages []Message,
) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimSuffix(model.BaseURL, "/")+"/responses", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	ApplyIdentityHeaders(req.Header, model, options.Identity)
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	if model.Provider == "github-copilot" {
		hasImages := HasCopilotVisionInput(messages)
		for name, value := range BuildCopilotDynamicHeaders(messages, hasImages) {
			req.Header.Set(name, value)
		}
	}
	if cacheSessionID != "" {
		if compat.SessionAffinityFormat == SessionAffinityOpenRouter {
			req.Header.Set("x-session-id", cacheSessionID)
		} else {
			if compat.SessionAffinityFormat == SessionAffinityOpenAI {
				// Hyphenated here and in the completions path upstream keeps the
				// underscore: pi v1.5.2 (b4afdddf) openai-responses.ts.
				req.Header.Set("session-id", cacheSessionID)
			}
			req.Header.Set("x-client-request-id", cacheSessionID)
		}
	}
	for name, value := range model.Headers {
		req.Header.Set(name, value)
	}
	applyProviderHeaders(req.Header, options.Headers)
	return req, nil
}

// streamOpenAIResponses runs one Responses streaming request through the shared
// loop.
func streamOpenAIResponses(model *Model, context TranscriptContext, options *OpenAIResponsesOptions, config *openAIResponsesStreamConfig) *AssistantMessageEventStream {
	if config == nil {
		config = &openAIResponsesStreamConfig{
			errorPrefix:         defaultOpenAIErrorPrefix(model),
			noStopReasonMessage: "OpenAI Responses stream ended without a stop reason",
			toolCallProviders:   openAIToolCallProviders,
			buildRequest:        buildOpenAIResponsesRequest,
			chatGPTHints:        true,
		}
	}
	if config.toolCallProviders == nil {
		config.toolCallProviders = openAIToolCallProviders
	}
	stream := NewAssistantMessageEventStream()
	compat := GetOpenAIResponsesCompat(model)
	normalizedContext := ResolveTranscript(context, compat.SupportsMidConvoSystemMessages)

	go func() {
		ctx := bgCtx()
		if options != nil && options.Ctx != nil {
			ctx = options.Ctx
		}
		if options == nil {
			options = &OpenAIResponsesOptions{}
		}
		output := &AssistantMessage{
			API: model.API, Provider: model.Provider, Model: model.ID,
			Usage: Usage{Cost: UsageCost{}}, StopReason: StopPending,
			Timestamp: time.Now().UnixMilli(),
		}
		if effort := getConfigurationUpdateEffort(model, options, compat); effort != "" {
			output.ProviderThinkingLevel = &effort
		}
		fail := func(err error) {
			for i, block := range output.Content {
				if call, ok := block.(ToolCall); ok {
					call.Arguments = parseStreamingArgs(call.Arguments)
					output.Content[i] = call
				}
			}
			output.StopReason = abortableStopReason(ctx)
			message := FormatProviderError(NormalizeProviderError(err), config.errorPrefix)
			// Sign in with ChatGPT shares the subscription's usage limit with
			// other apps (pi api/openai-responses.ts CHATGPT_USAGE_URL). On
			// ChatGPT Business plans the workspace admin also sets a per-user
			// limit, which needs a different hint (upstream v1.4.0 cedefc532).
			// The Azure dialect formats the error without either hint.
			if config.chatGPTHints {
				if strings.Contains(message, "subscription_sharing_usage_limit_exceeded") {
					message += "\nCheck your ChatGPT usage: " + OpenAIChatGPTUsageURL
				} else if strings.Contains(message, "subscription_sharing_workplace_individual_usage_limit_exceeded") {
					message += "\n" + OpenAIChatGPTWorkspaceLimitHint
				}
			}
			endStreamWithMessage(stream, output, message)
		}
		defer func() {
			if r := recover(); r != nil {
				if err, ok := r.(error); ok {
					fail(err)
				} else {
					fail(JSRecoveredError(r))
				}
			}
		}()

		apiKey := options.APIKey
		if model.API == APIAzureOpenAIResponses {
			// azure-openai-responses.ts:61-64 requires options.apiKey itself;
			// caller headers do not satisfy it.
			if apiKey == "" {
				fail(errors.New(noAPIKeyMessage(model.Provider)))
				return
			}
		} else {
			var keyErr error
			apiKey, keyErr = getClientAPIKey(model.Provider, apiKey, options.Headers)
			if keyErr != nil {
				fail(keyErr)
				return
			}
		}
		cacheRetention := ResolveCacheRetention(options.CacheRetention, options.Env)
		cacheSessionID := options.SessionID
		if cacheRetention == CacheRetentionNone {
			cacheSessionID = ""
		}
		grammarToolInputProperties := CreateGrammarToolInputProperties(
			GetDeclaredTools(normalizedContext.Messages), compat.SupportsOpenAIGrammarTools)

		params, err := BuildOpenAIResponsesParamsWithProviders(model, normalizedContext, options, &compat,
			grammarToolInputProperties, config.toolCallProviders)
		if err == nil && config.modelName != nil {
			params.Model = config.modelName(model, options)
		}
		if err != nil {
			fail(err)
			return
		}
		var payload any = params
		if options.OnPayload != nil {
			if next := options.OnPayload(mustMarshalJSON(params), model); next != nil {
				payload = next
			}
		}

		var resp *http.Response
		requestErr := func() error {
			var attemptErr error
			resp, attemptErr = RetryProviderRequest(ctx, func() (*http.Response, error) {
				body, berr := MarshalJSON(payload)
				if berr != nil {
					return nil, berr
				}
				req, nerr := config.buildRequest(ctx, model, body, apiKey, options, compat, cacheSessionID, normalizedContext.Messages)
				if nerr != nil {
					return nil, nerr
				}
				hresp, rerr := DoProviderRequestWithSDKTimeoutAndIdle(req, options.TimeoutMs, options.HTTPIdleTimeoutMs)
				if rerr != nil {
					return nil, rerr
				}
				if hresp.StatusCode < 200 || hresp.StatusCode >= 300 {
					return nil, openAIProviderError(hresp)
				}
				return hresp, nil
			}, &ProviderRetryOptions{MaxRetries: options.MaxRetries, MaxRetryDelayMS: options.MaxRetryDelayMs,
				OnErrorResponse: errorResponseReporter(options.OnResponse, model)})
			return attemptErr
		}()
		if requestErr != nil {
			fail(requestErr)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		reportResponse(options.OnResponse, resp, model)
		stream.Push(AssistantMessageEvent{Type: EventStart, Partial: output})

		if err := ProcessResponsesStream(ctx, resp.Body, output, stream, model, options, grammarToolInputProperties); err != nil {
			fail(err)
			return
		}
		if ctxErr(ctx) != nil {
			fail(errRequestAborted)
			return
		}
		if output.StopReason == StopPending {
			fail(errors.New(config.noStopReasonMessage))
			return
		}
		if output.StopReason == StopAborted || output.StopReason == StopError {
			msg := "An unknown error occurred"
			if output.ErrorMessage != nil {
				msg = *output.ErrorMessage
			}
			fail(errors.New(msg))
			return
		}
		stream.Push(AssistantMessageEvent{Type: EventDone, Reason: output.StopReason, Message: output})
		stream.End(&output)
	}()
	return stream
}

// simpleResponsesOptions maps simple stream options onto Responses options:
// the simple max tokens, the tool choice, and the reasoning level clamped to
// the model as the reasoning effort unless it clamps to off (streamSimple of
// upstream api/openai-responses.ts and api/azure-openai-responses.ts).
func simpleResponsesOptions(model *Model, context TranscriptContext, options *SimpleStreamOptions) *OpenAIResponsesOptions {
	responsesOptions := &OpenAIResponsesOptions{StreamOptions: withSimpleMaxTokens(model, context, options.StreamOptions)}
	if options.ToolChoice != nil {
		responsesOptions.ToolChoice = mustMarshalJSON(*options.ToolChoice)
	}
	if options.Reasoning != "" {
		clamped := ClampThinkingLevel(model, options.Reasoning)
		if clamped != ThinkOff {
			responsesOptions.ReasoningEffort = clamped
		}
	}
	return responsesOptions
}

// StreamOpenAIResponsesSimple maps reasoning levels (port of streamSimple).
func StreamOpenAIResponsesSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	if options == nil {
		options = &SimpleStreamOptions{}
	}
	stream := NewAssistantMessageEventStream()
	if _, err := getClientAPIKey(model.Provider, options.APIKey, options.Headers); err != nil {
		go func() {
			endStreamWithError(stream, model, err.Error())
		}()
		return stream
	}
	go func() {
		responsesOptions := simpleResponsesOptions(model, context, options)
		forwardStream(stream, StreamOpenAIResponses(model, context, responsesOptions))
	}()
	return stream
}
