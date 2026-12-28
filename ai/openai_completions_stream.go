package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Port of api/openai-completions.ts streaming half: SSE chunk consumption,
// the block-building loop, streamSimple, and the HTTP client.

// iterateOpenAIChunks reads the SSE stream of ChatCompletionChunk payloads,
// stopping at `data: [DONE]`. Chunk decoding is lenient (JSON per event).
func iterateOpenAIChunks(ctx context.Context, body io.Reader, emit func(json.RawMessage)) error {
	scanner := newSSEScanner(body)
	decoder := &SSEDecoder{}
	process := func(event *ServerSentEvent) (bool, error) {
		data := event.Data
		// The SDK compares `sse.data === '[DONE]'` with no trim
		// (openai/core/streaming.mjs:100), so a padded sentinel is data that
		// JSON.parse then rejects. D753.
		if data == "[DONE]" {
			return true, nil
		}
		// JSON.parse throws on a malformed payload and the SDK rethrows it as
		// `Error reading response: malformed server-sent event JSON.`
		// (streaming.mjs:105-109), which fails the whole response. D753.
		if !json.Valid([]byte(data)) {
			return false, errors.New("Error reading response: malformed server-sent event JSON.")
		}
		if event.Event == "error" {
			// The OpenAI SDK throws APIError(undefined, data?.error ?? data)
			// for a named error event, before yielding the chunk.
			errValue := json.RawMessage(data)
			var members map[string]json.RawMessage
			if json.Unmarshal([]byte(data), &members) == nil && members != nil {
				if value, ok := members["error"]; ok && string(bytes.TrimSpace(value)) != "null" {
					errValue = value
				}
			}
			if !jsJSONTruthy(errValue) {
				return false, errors.New("(no status code or body)")
			}
			return false, errors.New(openAIStreamErrorMessage(errValue))
		}
		emit(json.RawMessage(data))
		return false, nil
	}
	for scanner.Scan() {
		if ctxErr(ctx) != nil {
			return ctxErr(ctx)
		}
		if event := decoder.decodeLine(scanner.Text()); event != nil {
			stop, err := process(event)
			if err != nil {
				return err
			}
			if stop {
				return nil
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if event := decoder.flush(); event != nil {
		if _, err := process(event); err != nil {
			return err
		}
	}
	return nil
}

// jsJSONTruthy reports JavaScript truthiness for a JSON value: only null,
// false, 0 and "" are falsy.
func jsJSONTruthy(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	switch trimmed[0] {
	case 'n': // null
		return false
	case 'f': // false
		return false
	case '"':
		var text string
		return json.Unmarshal(trimmed, &text) == nil && text != ""
	default:
		if trimmed[0] == '[' || trimmed[0] == '{' || trimmed[0] == 't' {
			return true // array, object, true
		}
		// A number: positive and negative zero are falsy, everything else truthy.
		// JSON.parse keeps a value that overflows float64 as Infinity (truthy) and
		// underflows it to zero (falsy); encoding/json reports the overflow as an
		// error and the underflow as 0 with no error, so the error cannot stand in
		// for Infinity. strconv.ParseFloat matches JSON.parse on both edges, and
		// its out-of-range error still carries the Infinity.
		value, err := strconv.ParseFloat(string(trimmed), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return true // not a number, so JSON.parse would have failed the read
		}
		return value != 0
	}
}

// openAIStreamErrorMessage composes the text the OpenAI SDK's APIError carries
// for a streamed error payload: `error.message` when that is a non-empty
// string, otherwise the JavaScript JSON.stringify of the value. Upstream's
// normalizeProviderError finds no status or body on that error, so this text is
// displayed verbatim; the catch path then appends `error.metadata.raw` when the
// message does not already contain it.
func openAIStreamErrorMessage(raw json.RawMessage) string {
	value := decodeSchemaValue(raw)
	message := ""
	if value.Object != nil {
		if member, ok := value.Object.get("message"); ok && schemaValueTruthy(member) {
			if member.IsString {
				message = member.String
			} else if encoded, err := canonicalJavaScriptJSON(encodeSchemaValue(member)); err == nil {
				message = string(encoded)
			}
		}
	}
	if message == "" {
		if encoded, err := canonicalJavaScriptJSON(raw); err == nil {
			message = string(encoded)
		}
	}
	if value.Object != nil {
		if metadata, ok := value.Object.get("metadata"); ok && metadata.Object != nil {
			if rawMeta, ok := metadata.Object.get("raw"); ok && schemaValueTruthy(rawMeta) {
				text := schemaValueJSString(rawMeta)
				if !strings.Contains(message, text) {
					message += "\n" + text
				}
			}
		}
	}
	return message
}

// applyOpenRouterNativeFinishReason records a native finish reason that differs
// from the mapped one: RawStopReason becomes "stop.MALFORMED_RESPONSE" (the
// format openai-responses uses for "incomplete.max_output_tokens"), and an error
// message gets the native reason appended rather than replaced, because retry
// matching relies on the finish_reason prefix. The stop reason itself is
// unchanged (pi v1.8.0 utils/openrouter-finish-reason.ts).
func applyOpenRouterNativeFinishReason(message *AssistantMessage, finishReason string, nativeReason string) {
	if nativeReason == finishReason {
		return
	}
	raw := finishReason + "." + nativeReason
	message.RawStopReason = &raw
	if message.StopReason == StopError && message.ErrorMessage != nil {
		appended := *message.ErrorMessage + " (native_finish_reason: " + nativeReason + ")"
		message.ErrorMessage = &appended
	}
}

// flagOpenRouterEmptyStop turns an OpenRouter `stop` with a native
// MALFORMED_RESPONSE and no visible output into a retryable error.
//
// OpenRouter reports Gemini's transient MALFORMED_RESPONSE as finish_reason
// "stop" once reasoning has streamed, which would otherwise end the turn
// silently with only a thinking block. Only malformed_response is flagged: the
// retry list of clean stops is OpenRouter's unpublished mapping, and a missing
// clean reason would burn retries on a real refusal such as SAFETY, while
// matching the one failure reason keeps the fix without that copy. Other empty
// stops stay `stop` with RawStopReason recorded (pi v1.8.0 4bd98dd63).
//
// The message matches the retry pattern for OpenRouter's own "Provider returned
// an empty response".
func flagOpenRouterEmptyStop(message *AssistantMessage, nativeReason string) {
	// JavaScript `nativeReason.toLowerCase() !== "malformed_response"`, so compare
	// through JSLower: strings.EqualFold folds U+017F onto "s" and would flag a
	// stop the reference keeps (D814).
	if message.StopReason != StopStop || JSLower(nativeReason) != "malformed_response" {
		return
	}
	hasVisibleOutput := false
	for _, block := range message.Content {
		switch typed := block.(type) {
		case ToolCall:
			hasVisibleOutput = true
		case TextContent:
			if JSTrim(typed.Text) != "" {
				hasVisibleOutput = true
			}
		}
		if hasVisibleOutput {
			break
		}
	}
	if hasVisibleOutput {
		return
	}
	errMsg := "OpenRouter returned an empty response (native_finish_reason: " + nativeReason + ")"
	message.StopReason = StopError
	message.ErrorMessage = &errMsg
}

// openaiChunk is the parsed ChatCompletionChunk subset pi consumes.
type openaiChunk struct {
	// ID is nil when the chunk has no id member.
	ID      *string         `json:"id"`
	Model   string          `json:"model"`
	Usage   json.RawMessage `json:"usage,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		// NativeFinishReason is OpenRouter's `native_finish_reason`: the upstream
		// provider's own reason, which OpenRouter normalizes into FinishReason and
		// will otherwise lose (pi v1.8.0 utils/openrouter-finish-reason.ts).
		NativeFinishReason string           `json:"native_finish_reason"`
		Delta              openaiChunkDelta `json:"delta"`
		// Fallback usage on the choice (e.g. Moonshot).
		Usage json.RawMessage `json:"usage,omitempty"`
	} `json:"choices"`
}

// decodeMembersTolerant decodes each top-level member of raw into out on its
// own, keeping the ones out's type cannot hold out of the way. It reports
// false when raw is not an object at all, the case the reference skips.
// OpenAI Completions chunks and Responses items decode through it.
func decodeMembersTolerant(raw json.RawMessage, out any) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) != nil || members == nil {
		return false
	}
	for name, member := range members {
		wrapped, err := MarshalJSON(map[string]json.RawMessage{name: member})
		if err != nil {
			continue
		}
		_ = json.Unmarshal(wrapped, out)
	}
	return true
}

// openaiToolCallDelta is one streamed tool_calls entry: a function call or a
// custom (grammar) tool call, matched to its block by index or id.
type openaiToolCallDelta struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Function *struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
	Custom *struct {
		Name  string `json:"name"`
		Input string `json:"input"`
	} `json:"custom"`
}

type openaiChunkDelta struct {
	Content   *string               `json:"content"`
	ToolCalls []openaiToolCallDelta `json:"tool_calls"`
	// reasoning_content / reasoning / reasoning_text live here.
	Extra openaiChunkDeltaExtra `json:"-"`
	// reasoning_details (OpenRouter).
	ReasoningDetails []json.RawMessage `json:"reasoning_details,omitempty"`
	// reasoning_opaque (GitHub Copilot).
	ReasoningOpaque *string `json:"reasoning_opaque"`
}

// UnmarshalJSON captures unknown delta fields for the reasoning-field scan.
// Upstream reads every delta member with runtime type checks, so a wrong-typed
// member is ignored instead of discarding the rest of the delta.
func (d *openaiChunkDelta) UnmarshalJSON(data []byte) error {
	*d = openaiChunkDelta{}
	var members map[string]json.RawMessage
	if json.Unmarshal(data, &members) != nil || members == nil {
		return nil
	}
	decode := func(name string, dst any) {
		if raw, ok := members[name]; ok {
			_ = json.Unmarshal(raw, dst)
		}
	}
	var content *string
	decode("content", &content)
	d.Content = content
	var toolCalls []openaiToolCallDelta
	decode("tool_calls", &toolCalls)
	d.ToolCalls = toolCalls
	var reasoningDetails []json.RawMessage
	decode("reasoning_details", &reasoningDetails)
	d.ReasoningDetails = reasoningDetails
	var reasoningOpaque *string
	decode("reasoning_opaque", &reasoningOpaque)
	d.ReasoningOpaque = reasoningOpaque
	var reasoningContent, reasoning, reasoningText *string
	decode("reasoning_content", &reasoningContent)
	decode("reasoning", &reasoning)
	decode("reasoning_text", &reasoningText)
	d.Extra = openaiChunkDeltaExtra{
		ReasoningContent: reasoningContent,
		Reasoning:        reasoning,
		ReasoningText:    reasoningText,
	}
	return nil
}

type openaiChunkDeltaExtra struct {
	ReasoningContent *string
	Reasoning        *string
	ReasoningText    *string
}

// openaiStreamingToolCall is the live tool-call accumulator.
type openaiStreamingToolCall struct {
	call        ToolCall
	args        streamingArguments
	customInput *struct {
		property   string
		jsonBuffer GrammarToolInputJSONBuffer
	}
	streamIndex  *int
	contentIndex int
}

// StreamOpenAICompletions implements the openai-completions stream function.
func StreamOpenAICompletions(model *Model, context TranscriptContext, options *OpenAICompletionsOptions) *AssistantMessageEventStream {
	stream := NewAssistantMessageEventStream()
	compat := GetOpenAICompletionsCompat(model)
	normalizedContext := ResolveTranscript(context, compat.SupportsMidConvoSystemMessages)

	go func() {
		ctx := bgCtx()
		if options != nil && options.Ctx != nil {
			ctx = options.Ctx
		}
		if options == nil {
			options = &OpenAICompletionsOptions{}
		}
		output := &AssistantMessage{
			API: model.API, Provider: model.Provider, Model: model.ID,
			Usage: Usage{Cost: UsageCost{}}, StopReason: StopPending,
			Timestamp: time.Now().UnixMilli(),
		}

		// reasoning_details and reasoning_opaque are replay metadata, not
		// user-visible stream deltas; serialize once into the thinking signature
		// when the block is finalized.
		var streamedReasoningDetails []json.RawMessage
		var streamedReasoningField string
		// Copilot sends one opaque value per reasoning segment; like its VS Code
		// client, the latest one is replayed with the concatenated text.
		var streamedReasoningOpaque string
		applyStreamedReplayData := func(block *ThinkingContent) {
			if streamedReasoningDetails != nil {
				enc, _ := MarshalJSON(streamedReasoningDetails)
				sig := string(enc)
				block.ThinkingSignature = &sig
			} else if streamedReasoningOpaque != "" {
				sig := encodeOpaqueThinkingSignature(streamedReasoningField, streamedReasoningOpaque)
				block.ThinkingSignature = &sig
			}
		}

		fail := func(err error) {
			for i, block := range output.Content {
				if t, ok := block.(ThinkingContent); ok {
					applyStreamedReplayData(&t)
					output.Content[i] = t
				}
				if tc, ok := block.(ToolCall); ok {
					tc.Arguments = parseStreamingArgs(tc.Arguments)
					output.Content[i] = tc
				}
			}
			output.StopReason = abortableStopReason(ctx)
			norm := NormalizeProviderError(err)
			message := FormatProviderError(norm, "")
			// OpenRouter-style raw metadata deduplication.
			if pe, ok := errors.AsType[*ProviderError](err); ok {
				value := decodeSchemaValue(json.RawMessage(pe.Body))
				if value.Object != nil {
					if metadata, ok := value.Object.get("metadata"); ok && metadata.Object != nil {
						if rawMeta, ok := metadata.Object.get("raw"); ok && schemaValueTruthy(rawMeta) {
							text := schemaValueJSString(rawMeta)
							if !strings.Contains(message, text) {
								message += "\n" + text
							}
						}
					}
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

		apiKey, keyErr := getClientAPIKey(model.Provider, options.APIKey, options.Headers)
		if keyErr != nil {
			fail(keyErr)
			return
		}
		grammarToolInputProperties := CreateGrammarToolInputProperties(
			GetDeclaredTools(normalizedContext.Messages), compat.SupportsOpenAIGrammarTools)
		cacheRetention := ResolveCacheRetention(options.CacheRetention, options.Env)
		cacheSessionID := options.SessionID
		if cacheRetention == CacheRetentionNone {
			cacheSessionID = ""
		}

		params, err := BuildOpenAICompletionsParams(model, normalizedContext, options, &compat, cacheRetention, grammarToolInputProperties)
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

		// HTTP request mirroring the pinned openai SDK: POST
		// {baseURL}/chat/completions, Authorization: Bearer, merged headers.
		var resp *http.Response
		requestErr := func() error {
			var attemptErr error
			resp, attemptErr = RetryProviderRequest(ctx, func() (*http.Response, error) {
				body, berr := MarshalJSON(payload)
				if berr != nil {
					return nil, berr
				}
				req, nerr := http.NewRequestWithContext(ctx, http.MethodPost,
					strings.TrimSuffix(model.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
				if nerr != nil {
					return nil, nerr
				}
				req.Header.Set("Content-Type", "application/json")
				ApplyIdentityHeaders(req.Header, model, options.Identity)
				req.Header.Set("Authorization", "Bearer "+apiKey)
				for name, value := range model.Headers {
					req.Header.Set(name, value)
				}
				if model.Provider == "github-copilot" {
					// Copilot's per-request headers come from the transcript:
					// X-Initiator marks agent-initiated follow-ups and the
					// vision flag is set when images are present (upstream
					// api/openai-completions.ts createClient).
					hasImages := HasCopilotVisionInput(normalizedContext.Messages)
					for name, value := range BuildCopilotDynamicHeaders(normalizedContext.Messages, hasImages) {
						req.Header.Set(name, value)
					}
				}
				// Session affinity headers.
				if cacheSessionID != "" && compat.SendSessionAffinityHeaders {
					switch compat.SessionAffinityFormat {
					case SessionAffinityOpenRouter:
						req.Header.Set("x-session-id", cacheSessionID)
					default:
						if compat.SessionAffinityFormat == SessionAffinityOpenAI {
							req.Header.Set("session_id", cacheSessionID)
						}
						req.Header.Set("x-client-request-id", cacheSessionID)
						req.Header.Set("x-session-affinity", cacheSessionID)
					}
				}
				applyProviderHeaders(req.Header, options.Headers)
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

		var textBlock *int     // content index when non-nil
		var thinkingBlock *int // content index when non-nil
		var textBuffer *strings.Builder
		var thinkingBuffer *strings.Builder
		hasFinishReason := false
		// nativeFinishReason carries OpenRouter's last non-empty
		// native_finish_reason across chunks; it usually arrives on the same chunk
		// as finish_reason but need not (pi v1.8.0 openai-completions.ts:486).
		var nativeFinishReason string
		toolCallBlocksByIndex := map[int]*openaiStreamingToolCall{}
		toolCallBlocksByID := map[string]*openaiStreamingToolCall{}
		toolCallBlocksByContentIndex := map[int]*openaiStreamingToolCall{}

		finishBlock := func(index int) {
			if index < 0 || index >= len(output.Content) {
				return
			}
			switch block := output.Content[index].(type) {
			case TextContent:
				stream.Push(AssistantMessageEvent{Type: EventTextEnd, ContentIndex: index, Content: block.Text, Partial: output})
			case ThinkingContent:
				applyStreamedReplayData(&block)
				output.Content[index] = block
				stream.Push(AssistantMessageEvent{Type: EventThinkingEnd, ContentIndex: index, Content: block.Thinking, Partial: output})
			case ToolCall:
				streaming := toolCallBlocksByContentIndex[index]
				if streaming != nil && streaming.customInput != nil {
					nextInput := customToolInputValue(streaming)
					delta, ok, derr := AppendGrammarToolInputJSONDelta(&streaming.customInput.jsonBuffer, streaming.customInput.property, nextInput, true)
					if derr != nil {
						panic(derr)
					}
					if ok && delta != "" {
						stream.Push(AssistantMessageEvent{Type: EventToolcallDelta, ContentIndex: index, Delta: delta, Partial: output})
					}
				} else if streaming != nil {
					block.Arguments, block.ArgumentsError = streaming.args.Finish()
				}
				if streaming != nil {
					streaming.args.Reset()
				}
				output.Content[index] = block
				stream.Push(AssistantMessageEvent{Type: EventToolcallEnd, ContentIndex: index, ToolCall: &block, Partial: output})
			}
		}

		ensureTextBlock := func() int {
			if textBlock == nil {
				output.Content = append(output.Content, TextContent{Text: ""})
				index := len(output.Content) - 1
				textBlock = &index
				stream.Push(AssistantMessageEvent{Type: EventTextStart, ContentIndex: index, Partial: output})
			}
			return *textBlock
		}
		ensureThinkingBlock := func(thinkingSignature string) int {
			if thinkingBlock == nil {
				sig := thinkingSignature
				output.Content = append(output.Content, ThinkingContent{Thinking: "", ThinkingSignature: &sig})
				index := len(output.Content) - 1
				thinkingBlock = &index
				stream.Push(AssistantMessageEvent{Type: EventThinkingStart, ContentIndex: index, Partial: output})
			}
			return *thinkingBlock
		}
		ensureToolCallBlock := func(delta openaiToolCallDelta) *openaiStreamingToolCall {
			name := ""
			if delta.Function != nil {
				name = delta.Function.Name
			} else if delta.Custom != nil {
				name = delta.Custom.Name
			}
			var block *openaiStreamingToolCall
			if delta.Index != nil {
				block = toolCallBlocksByIndex[*delta.Index]
			}
			if block == nil && delta.ID != "" {
				block = toolCallBlocksByID[delta.ID]
			}
			if block == nil {
				// Grammar custom tools get their input property from the
				// tool's schema (or "input").
				customInputProperty := ""
				if delta.Custom != nil && delta.Function == nil {
					if prop, ok := grammarToolInputProperties[name]; ok {
						customInputProperty = prop
					} else {
						customInputProperty = "input"
					}
				}
				hasCustomInput := customInputProperty != ""
				block = &openaiStreamingToolCall{
					call:         ToolCall{ID: delta.ID, Name: name, Arguments: json.RawMessage(`{"` + customInputProperty + `":""}`)},
					contentIndex: len(output.Content),
				}
				if hasCustomInput {
					block.customInput = &struct {
						property   string
						jsonBuffer GrammarToolInputJSONBuffer
					}{property: customInputProperty}
					block.call.Arguments = mustMarshalJSON(map[string]string{customInputProperty: ""})
				} else {
					block.args.Reset()
					block.call.Arguments = json.RawMessage("{}")
				}
				if delta.Index != nil {
					idx := *delta.Index
					block.streamIndex = &idx
					toolCallBlocksByIndex[idx] = block
				}
				if delta.ID != "" {
					toolCallBlocksByID[delta.ID] = block
				}
				toolCallBlocksByContentIndex[block.contentIndex] = block
				output.Content = append(output.Content, block.call)
				stream.Push(AssistantMessageEvent{Type: EventToolcallStart, ContentIndex: block.contentIndex, Partial: output})
			}
			if delta.Index != nil && block.streamIndex == nil {
				idx := *delta.Index
				block.streamIndex = &idx
				toolCallBlocksByIndex[idx] = block
			}
			if delta.ID != "" {
				// A later id only becomes another lookup key; the block keeps
				// its first id (the caller fills an empty one).
				toolCallBlocksByID[delta.ID] = block
			}
			if block.call.Name == "" && name != "" {
				block.call.Name = name
				output.Content[block.contentIndex] = block.call
			}
			if delta.Custom != nil && delta.Function == nil && block.customInput == nil {
				customInputProperty := "input"
				if prop, ok := grammarToolInputProperties[block.call.Name]; ok {
					customInputProperty = prop
				}
				block.call.Arguments = mustMarshalJSON(map[string]string{customInputProperty: ""})
				block.customInput = &struct {
					property   string
					jsonBuffer GrammarToolInputJSONBuffer
				}{property: customInputProperty}
				block.args.Reset()
			}
			return block
		}

		iterErr := iterateOpenAIChunks(ctx, resp.Body, func(raw json.RawMessage) {
			var chunk openaiChunk
			if err := json.Unmarshal(raw, &chunk); err != nil {
				// The reference skips only a chunk that is not an object
				// (`typeof chunk !== "object"`); the SDK has already parsed it, so
				// a wrong-typed member such as a numeric `model` is present and
				// harmless. Decoding into the typed struct failed the whole chunk
				// and lost its delta content, so keep the members that fit.
				if !decodeMembersTolerant(raw, &chunk) {
					// The parser still yields non-object JSON values to the provider
					// hook before the stream skips them (openai-completions.ts:439).
					if options.OnProviderStreamEvent != nil {
						options.OnProviderStreamEvent(raw, model)
					}
					return
				}
			}
			// The OpenAI SDK throws as soon as a chunk carries a truthy
			// `error`, before yielding it, so no later field is applied and the
			// provider callback never sees it.
			if len(chunk.Error) > 0 && jsJSONTruthy(chunk.Error) {
				panic(errors.New(openAIStreamErrorMessage(chunk.Error)))
			}
			if options.OnProviderStreamEvent != nil {
				options.OnProviderStreamEvent(raw, model)
			}
			// Upstream output.responseId ||= chunk.id.
			if output.ResponseID == nil || *output.ResponseID == "" {
				output.ResponseID = chunk.ID
			}
			if chunk.Model != "" && chunk.Model != model.ID && output.ResponseModel == nil {
				rm := chunk.Model
				output.ResponseModel = &rm
			}
			hasChunkUsage := jsJSONTruthy(chunk.Usage)
			if hasChunkUsage {
				output.Usage = ParseChunkUsage(chunk.Usage, model)
			}

			if len(chunk.Choices) == 0 {
				return
			}
			choice := chunk.Choices[0]
			// Fallback: some providers return usage on the choice.
			if !hasChunkUsage && jsJSONTruthy(choice.Usage) {
				output.Usage = ParseChunkUsage(choice.Usage, model)
			}

			if IsOpenRouterModel(model) {
				if native := choice.NativeFinishReason; native != "" {
					nativeFinishReason = native
				}
			}
			if choice.FinishReason != "" {
				raw := choice.FinishReason
				output.RawStopReason = &raw
				mapped, errMsg, merr := MapOpenAICompletionsStopReason(raw)
				if merr != nil {
					panic(merr)
				}
				output.StopReason = mapped
				if errMsg != "" {
					output.ErrorMessage = &errMsg
				}
				if nativeFinishReason != "" {
					applyOpenRouterNativeFinishReason(output, raw, nativeFinishReason)
				}
				hasFinishReason = true
			}

			delta := choice.Delta
			// Handle reasoning before content: some proxies (e.g. LiteLLM)
			// aggregate reasoning and the answer into one delta, and the
			// thinking block must precede the text block (#10926).
			// Some endpoints return reasoning in reasoning_content
			// (llama.cpp), reasoning (other OpenAI-compatible endpoints), or
			// reasoning_text. Use the first non-empty field to avoid
			// duplication.
			foundReasoningField := ""
			var reasoningDelta string
			for _, field := range []struct {
				name  string
				value *string
			}{{"reasoning_content", delta.Extra.ReasoningContent}, {"reasoning", delta.Extra.Reasoning}, {"reasoning_text", delta.Extra.ReasoningText}} {
				if field.value != nil && len(*field.value) > 0 {
					foundReasoningField = field.name
					reasoningDelta = *field.value
					break
				}
			}
			if foundReasoningField != "" && len(reasoningDelta) > 0 {
				signature := foundReasoningField
				if model.Provider == "opencode-go" && foundReasoningField == "reasoning" {
					signature = "reasoning_content"
				}
				streamedReasoningField = signature
				index := ensureThinkingBlock(signature)
				if tc, ok := output.Content[index].(ThinkingContent); ok {
					if thinkingBuffer == nil {
						thinkingBuffer = &strings.Builder{}
						_, _ = thinkingBuffer.WriteString(tc.Thinking)
					}
					_, _ = thinkingBuffer.WriteString(reasoningDelta)
					tc.Thinking = thinkingBuffer.String()
					output.Content[index] = tc
				}
				stream.Push(AssistantMessageEvent{Type: EventThinkingDelta, ContentIndex: index, Delta: reasoningDelta, Partial: output})
			}

			if delta.ReasoningOpaque != nil && *delta.ReasoningOpaque != "" {
				ensureThinkingBlock("")
				streamedReasoningOpaque = *delta.ReasoningOpaque
			}

			for _, detail := range delta.ReasoningDetails {
				// A signature-only delta is normalized to `text: ""` instead of being
				// dropped, so Claude's final signature chunk survives (D781).
				parsed := parseOpenAIReasoningDetail(detail)
				if parsed == nil {
					continue
				}
				ensureThinkingBlock("")
				streamedReasoningDetails = appendOpenAIReasoningDetail(streamedReasoningDetails, parsed)
			}

			if delta.Content != nil && len(*delta.Content) > 0 {
				index := ensureTextBlock()
				if tc, ok := output.Content[index].(TextContent); ok {
					if textBuffer == nil {
						textBuffer = &strings.Builder{}
						_, _ = textBuffer.WriteString(tc.Text)
					}
					_, _ = textBuffer.WriteString(*delta.Content)
					tc.Text = textBuffer.String()
					output.Content[index] = tc
				}
				stream.Push(AssistantMessageEvent{Type: EventTextDelta, ContentIndex: index, Delta: *delta.Content, Partial: output})
			}

			for _, toolCall := range delta.ToolCalls {
				block := ensureToolCallBlock(toolCall)
				outputIdx := block.contentIndex
				if block.call.ID == "" && toolCall.ID != "" {
					block.call.ID = toolCall.ID
					toolCallBlocksByID[toolCall.ID] = block
				}
				name := ""
				if toolCall.Function != nil {
					name = toolCall.Function.Name
				} else if toolCall.Custom != nil {
					name = toolCall.Custom.Name
				}
				if block.call.Name == "" && name != "" {
					block.call.Name = name
				}
				deltaText := ""
				if toolCall.Function != nil && toolCall.Function.Arguments != "" && block.customInput == nil {
					block.call.Arguments = block.args.Append(toolCall.Function.Arguments)
					deltaText = toolCall.Function.Arguments
				} else if toolCall.Custom != nil && toolCall.Custom.Input != "" && block.customInput != nil {
					nextInput := customToolInputValue(block) + toolCall.Custom.Input
					wrappedDelta, ok, derr := AppendGrammarToolInputJSONDelta(&block.customInput.jsonBuffer, block.customInput.property, nextInput, false)
					if derr != nil {
						panic(derr)
					}
					if !ok {
						wrappedDelta = ""
					}
					block.call.Arguments = mustMarshalJSON(map[string]string{block.customInput.property: nextInput})
					deltaText = wrappedDelta
				}
				output.Content[outputIdx] = block.call
				event := AssistantMessageEvent{Type: EventToolcallDelta, ContentIndex: outputIdx, Delta: deltaText, Partial: output}
				if toolCall.Function != nil && toolCall.Function.Arguments != "" {
					event = event.withArguments(&block.args)
				}
				stream.Push(event)
			}

		})
		if iterErr != nil {
			fail(iterErr)
			return
		}

		for index := range output.Content {
			finishBlock(index)
		}
		if ctxErr(ctx) != nil {
			fail(errRequestAborted)
			return
		}
		if output.StopReason == StopAborted {
			fail(errRequestAborted)
			return
		}
		if !hasFinishReason && !compat.SupportsFinishReason {
			hasToolCalls := false
			for _, block := range output.Content {
				if _, ok := block.(ToolCall); ok {
					hasToolCalls = true
				}
			}
			if hasToolCalls {
				output.StopReason = StopToolUse
			} else {
				output.StopReason = StopStop
			}
		}
		// OpenRouter's native reason can turn an empty `stop` into a retryable
		// error; it runs after the finish-reason fallback so it sees the final
		// StopReason, and before the error branch so the error is raised here
		// (pi v1.8.0 openai-completions.ts:616-617).
		if nativeFinishReason != "" {
			flagOpenRouterEmptyStop(output, nativeFinishReason)
		}
		if output.StopReason == StopError {
			msg := "Provider returned an error stop reason"
			if output.ErrorMessage != nil {
				msg = *output.ErrorMessage
			}
			fail(errors.New(msg))
			return
		}
		if (compat.SupportsFinishReason && !hasFinishReason) || output.StopReason == StopPending {
			fail(errors.New("Stream ended without finish_reason"))
			return
		}

		stream.Push(AssistantMessageEvent{Type: EventDone, Reason: output.StopReason, Message: output})
		stream.End(&output)
	}()

	return stream
}

func customToolInputValue(block *openaiStreamingToolCall) string {
	if block.customInput == nil {
		return ""
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(block.call.Arguments, &args); err == nil {
		if raw, ok := args[block.customInput.property]; ok {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				return s
			}
		}
	}
	return ""
}

// appendOpenAIReasoningDetail merges consecutive reasoning deltas
// (port of appendOpenAIReasoningDetail). The merge keeps each object's key
// order, so a replayed reasoning_details payload re-serializes the way the
// provider sent it.
func appendOpenAIReasoningDetail(details []json.RawMessage, detail json.RawMessage) []json.RawMessage {
	if len(details) == 0 {
		return append(details, detail)
	}
	lastValue, err := decodeOrderedJSON(details[len(details)-1])
	if err != nil || lastValue.Object == nil {
		return append(details, detail)
	}
	newValue, err := decodeOrderedJSON(detail)
	if err != nil || newValue.Object == nil {
		return append(details, detail)
	}
	lastObj, newObj := lastValue.Object, newValue.Object
	lastType, newType := schemaString(lastObj, "type"), schemaString(newObj, "type")
	// Deltas merge only for the same entry. OpenRouter streams several signed
	// entries and tells them apart by `index`; without this check consecutive text
	// or summary deltas of different entries collapsed into one (pi v1.8.0
	// a9ee7a358, openai-completions-reasoning.ts). An absent index on either side
	// counts as the same entry, as upstream's `=== undefined` test does.
	if !sameReasoningDetailEntry(lastObj, newObj) {
		return append(details, detail)
	}
	switch {
	case newType == "reasoning.text" && lastType == "reasoning.text":
		lastObj.set("text", &schemaValue{IsString: true, String: schemaString(lastObj, "text") + schemaString(newObj, "text")})
		if signature, ok := newObj.get("signature"); ok && schemaTruthy(signature) {
			assignIfFalsy(lastObj, newObj, "signature")
		}
		fillMissingCommonReasoningDetailFields(lastObj, newObj)
		details[len(details)-1] = encodeSchemaValue(lastValue)
		return details
	case newType == "reasoning.summary" && lastType == "reasoning.summary":
		lastObj.set("summary", &schemaValue{IsString: true, String: schemaString(lastObj, "summary") + schemaString(newObj, "summary")})
		fillMissingCommonReasoningDetailFields(lastObj, newObj)
		details[len(details)-1] = encodeSchemaValue(lastValue)
		return details
	}
	return append(details, detail)
}

// sameReasoningDetailEntry reports whether two streamed deltas belong to one
// reasoning entry: both indices are present and differ => different entries.
func sameReasoningDetailEntry(lastObj, newObj *schemaObject) bool {
	lastIndex, lastOk := lastObj.get("index")
	newIndex, newOk := newObj.get("index")
	if !lastOk || !newOk || lastIndex.IsString || newIndex.IsString {
		return true
	}
	if lastIndex.Null || newIndex.Null {
		return true
	}
	return lastIndex.Number == newIndex.Number
}

// schemaString reads a string member, "" when it is missing or not a string.
func schemaString(object *schemaObject, key string) string {
	value, ok := object.get(key)
	if !ok || value == nil || !value.IsString {
		return ""
	}
	return value.String
}

// fillMissingCommonReasoningDetailFields copies the identifying fields the
// target is missing (upstream fillMissingCommonReasoningDetailFields).
func fillMissingCommonReasoningDetailFields(target, source *schemaObject) {
	assignIfNullish(target, source, "id")
	assignIfFalsy(target, source, "format")
	assignIfNullish(target, source, "index")
}

// assignIfNullish performs `target[key] ??= source[key]`. A source key that is
// absent or undefined leaves the target without the key, because
// JSON.stringify drops an undefined member.
func assignIfNullish(target, source *schemaObject, key string) {
	if value, ok := target.get(key); ok && value != nil && !value.Null {
		return
	}
	assignFrom(target, source, key)
}

// assignIfFalsy performs `target[key] ||= source[key]`.
func assignIfFalsy(target, source *schemaObject, key string) {
	if value, ok := target.get(key); ok && schemaTruthy(value) {
		return
	}
	assignFrom(target, source, key)
}

// assignFrom copies the source member, or drops the target member when the
// source has none (a JS assignment of undefined).
func assignFrom(target, source *schemaObject, key string) {
	value, ok := source.get(key)
	if !ok {
		target.delete(key)
		return
	}
	target.set(key, value)
}

// schemaTruthy reports JS truthiness for a decoded JSON value.
func schemaTruthy(value *schemaValue) bool {
	switch {
	case value == nil, value.Null:
		return false
	case value.IsString:
		return value.String != ""
	case value.IsBool:
		return value.Bool
	case value.IsNumber:
		return value.Number != 0
	case value.IsArray:
		return true
	}
	return value.Object != nil
}

// getClientAPIKey resolves the request key (port of getClientApiKey):
// header-owned auth substitutes "unused".
func getClientAPIKey(provider, apiKey string, headers ProviderHeaders) (string, error) {
	if apiKey != "" {
		return apiKey, nil
	}
	for name, value := range headers {
		// String.prototype.toLowerCase, not strings.ToLower (D761).
		lower := JSLower(name)
		if (lower == "authorization" || lower == "cf-aig-authorization") && value != nil && JSTrim(*value) != "" {
			return "unused", nil
		}
	}
	return "", errors.New(noAPIKeyMessage(provider))
}

// StreamOpenAICompletionsSimple maps reasoning through the model's thinking
// level clamp (port of openai-completions streamSimple).
func StreamOpenAICompletionsSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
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
		completionsOptions := &OpenAICompletionsOptions{
			StreamOptions:   withSimpleMaxTokens(model, context, options.StreamOptions),
			ReasoningEffort: options.Reasoning,
			ThinkingBudgets: options.ThinkingBudgets,
		}
		if options.ToolChoice != nil {
			completionsOptions.ToolChoice = mustMarshalJSON(*options.ToolChoice)
		}
		if options.Reasoning != "" {
			clamped := ClampThinkingLevel(model, options.Reasoning)
			if clamped == ThinkOff {
				completionsOptions.ReasoningEffort = ""
			} else {
				completionsOptions.ReasoningEffort = clamped
			}
		}
		forwardStream(stream, StreamOpenAICompletions(model, context, completionsOptions))
	}()
	return stream
}
