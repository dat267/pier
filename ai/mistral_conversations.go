package ai

import (
	"bytes"
	"cmp"
	ctxpkg "context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/internal/jsnum"

	"golang.org/x/text/encoding/unicode"
)

// Port of api/mistral-conversations.ts: the native Mistral chat completions
// endpoint.

// mistralToolCallIDLength is the id length Mistral accepts.
const mistralToolCallIDLength = 9

// maxMistralErrorBodyChars bounds error bodies.
const maxMistralErrorBodyChars = 4000

// MistralReasoningEffort is Mistral's effort control.
type MistralReasoningEffort = string

// MistralOptions are the Mistral stream options.
type MistralOptions struct {
	StreamOptions
	// ToolChoice is "auto" | "none" | "any" | "required" or a named function.
	ToolChoice string
	// ToolChoiceFunction names the function for a forced tool choice.
	ToolChoiceFunction string
	// PromptMode is "reasoning" for prompt-mode reasoning models.
	PromptMode string
	// ReasoningEffort is "none" | "high".
	ReasoningEffort MistralReasoningEffort
}

type mistralContentChunk struct {
	Type     string             `json:"type"`
	Text     string             `json:"text,omitempty"`
	ImageURL string             `json:"imageUrl,omitempty"`
	Thinking []mistralTextChunk `json:"thinking,omitempty"`
}

// MarshalJSON always writes a text chunk's text, as upstream's
// { type: "text", text } literal does even when text is empty.
func (c mistralContentChunk) MarshalJSON() ([]byte, error) {
	if c.Type == "text" {
		return MarshalJSON(mistralTextChunk{Type: c.Type, Text: c.Text})
	}
	type plain mistralContentChunk
	return MarshalJSON(plain(c))
}

type mistralTextChunk struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mistralRequestToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
	Index int `json:"index"`
}

type mistralChatMessage struct {
	Role       string                   `json:"role"`
	Prefix     *bool                    `json:"prefix,omitempty"`
	ToolCallID string                   `json:"toolCallId,omitempty"`
	Name       string                   `json:"name,omitempty"`
	Content    any                      `json:"content,omitempty"`
	ToolCalls  []mistralRequestToolCall `json:"toolCalls,omitempty"`
}

type mistralFunctionTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
		Strict      bool            `json:"strict"`
	} `json:"function"`
}

type mistralChatPayload struct {
	Model           string                `json:"model"`
	Stream          bool                  `json:"stream"`
	Messages        []mistralChatMessage  `json:"messages"`
	Tools           []mistralFunctionTool `json:"tools,omitempty"`
	Temperature     *float64              `json:"temperature,omitempty"`
	MaxTokens       *int                  `json:"maxTokens,omitempty"`
	ToolChoice      json.RawMessage       `json:"toolChoice,omitempty"`
	PromptMode      string                `json:"promptMode,omitempty"`
	ReasoningEffort string                `json:"reasoningEffort,omitempty"`
	PromptCacheKey  string                `json:"promptCacheKey,omitempty"`
}

type mistralStreamToolCall struct {
	ID       string          `json:"id"`
	Index    *int            `json:"index"`
	Function mistralStreamFn `json:"function"`
}

type mistralStreamFn struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type mistralCompletionEvent struct {
	// ID is nil when the chunk has no id member.
	ID  *string         `json:"id"`
	Raw json.RawMessage `json:"-"`
	// Usage stays raw so the cached-token field can be read in any of the
	// shapes providers send.
	Usage   json.RawMessage `json:"usage"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Delta        struct {
			// Content is a string or an array of content chunks.
			Content   json.RawMessage         `json:"content"`
			ToolCalls []mistralStreamToolCall `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
}

// StreamMistralConversations streams a Mistral chat completion
// (upstream stream).
func StreamMistralConversations(model *Model, context TranscriptContext, options *MistralOptions) *AssistantMessageEventStream {
	stream := NewAssistantMessageEventStream()
	normalizedContext := ResolveTranscript(context, mistralSupportsMidConvoSystemMessages(model))

	go func() {
		ctx := bgCtx()
		if options != nil && options.Ctx != nil {
			ctx = options.Ctx
		}
		if options == nil {
			options = &MistralOptions{}
		}
		output := &AssistantMessage{
			API: model.API, Provider: model.Provider, Model: model.ID,
			Usage: Usage{Cost: UsageCost{}}, StopReason: StopPending,
			Timestamp: time.Now().UnixMilli(),
		}
		fail := func(err error) {
			for index, block := range output.Content {
				if call, ok := block.(ToolCall); ok {
					call.Arguments = parseStreamingArgs(call.Arguments)
					output.Content[index] = call
				}
			}
			output.StopReason = abortableStopReason(ctx)
			message := FormatMistralError(err)
			if output.StopReason == StopAborted {
				message = RequestAbortedMessage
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

		if options.APIKey == "" {
			fail(errors.New(noAPIKeyMessage(model.Provider)))
			return
		}
		normalize := newMistralToolCallIDNormalizer()
		transformed := TransformMessages(normalizedContext.Messages, model,
			func(id string, _ *Model, _ *AssistantMessage) string { return normalize(id) })
		built, err := buildMistralChatPayload(model, normalizedContext, transformed, options)
		if err != nil {
			fail(err)
			return
		}
		var payload any = built
		if options.OnPayload != nil {
			if next := options.OnPayload(mustMarshalJSON(payload), model); next != nil {
				payload = next
			}
		}

		body, err := mistralWirePayload(payload)
		if err != nil {
			fail(err)
			return
		}
		resp, err := requestMistralStream(ctx, model, body, options)
		if err != nil {
			fail(err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		reportResponse(options.OnResponse, resp, model)
		if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusResetContent {
			fail(errors.New("Mistral response has no body"))
			return
		}
		stream.Push(AssistantMessageEvent{Type: EventStart, Partial: output})

		if err := consumeMistralChatStream(ctx, model, output, stream, resp.Body, options.OnProviderStreamEvent); err != nil {
			fail(err)
			return
		}
		if ctxErr(ctx) != nil {
			fail(errRequestAborted)
			return
		}
		if output.StopReason == StopPending {
			fail(errors.New("Mistral stream ended without a finish reason"))
			return
		}
		if output.StopReason == StopAborted || output.StopReason == StopError {
			message := "An unknown error occurred"
			if output.ErrorMessage != nil {
				message = *output.ErrorMessage
			}
			fail(errors.New(message))
			return
		}
		stream.Push(AssistantMessageEvent{Type: EventDone, Reason: output.StopReason, Message: output})
		stream.End(&output)
	}()
	return stream
}

// StreamMistralConversationsSimple maps simple options onto Mistral options
// (upstream streamSimple).
func StreamMistralConversationsSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	stream, options, ok := startSimpleStream(model, options)
	if !ok {
		return stream
	}
	go func() {
		mistralOptions := &MistralOptions{StreamOptions: withSimpleMaxTokens(model, context, options.StreamOptions)}
		if options.ToolChoice != nil {
			mistralOptions.ToolChoice = mapToolChoiceType(*options.ToolChoice)
		}
		reasoning := options.Reasoning
		if reasoning != "" {
			reasoning = ClampThinkingLevel(model, reasoning)
		}
		if model.Reasoning && model.ThinkingLevelMap != nil {
			if reasoning != "" && reasoning != ThinkOff {
				mistralOptions.ReasoningEffort = mapMistralReasoningEffort(model, reasoning)
			} else {
				mistralOptions.ReasoningEffort = deref(model.ThinkingLevelMap[ThinkOff])
			}
		} else if model.Reasoning && reasoning != "" && reasoning != ThinkOff {
			mistralOptions.PromptMode = "reasoning"
		}
		forwardStream(stream, StreamMistralConversations(model, context, mistralOptions))
	}()
	return stream
}

func mapToolChoiceType(choiceType string) string {
	switch choiceType {
	case "auto", "none", "any", "required":
		return choiceType
	default:
		return ""
	}
}

// FormatMistralError renders a Mistral failure (upstream formatMistralError).
func FormatMistralError(err error) string {
	if err == nil {
		return ""
	}
	if providerErr, ok := errors.AsType[*ProviderError](err); ok {
		bodyText := JSTrim(providerErr.Body)
		if bodyText != "" {
			return fmt.Sprintf("Mistral API error (%d): %s", providerErr.Status,
				truncateErrorText(bodyText, maxMistralErrorBodyChars))
		}
		return fmt.Sprintf("Mistral API error (%d): %s", providerErr.Status, providerErr.Error())
	}
	return err.Error()
}

func truncateErrorText(text string, maxChars int) string {
	textLength := JSLength(text)
	if textLength <= maxChars {
		return text
	}
	return fmt.Sprintf("%s... [truncated %d chars]", JSSlice(text, 0, maxChars), textLength-maxChars)
}

func requestMistralStream(ctx ctxpkg.Context, model *Model, body []byte, options *MistralOptions) (*http.Response, error) {
	base, err := url.Parse(model.BaseURL)
	if err != nil {
		return nil, err
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/"
	requestURL := base.ResolveReference(&url.URL{Path: "v1/chat/completions"}).String()

	timeoutMS := int64(60_000)
	if options.TimeoutMs != nil {
		timeoutMS = int64(*options.TimeoutMs)
	}
	if err := jsnum.CheckAbortSignalTimeout(timeoutMS); err != nil {
		return nil, err
	}
	headerTimeout := jsnum.TimeoutDuration(timeoutMS)
	if options.HTTPIdleTimeoutMs != nil && *options.HTTPIdleTimeoutMs > 0 {
		idleHeaderTimeout := idleTimeoutDuration(*options.HTTPIdleTimeoutMs)
		headerTimeout = min(headerTimeout, idleHeaderTimeout)
	}
	// Upstream timeoutMs bounds response headers only; an active Mistral stream
	// must stay alive for as long as its body continues producing data.
	requestCtx, cancel := ctxpkg.WithCancel(ctx)
	var headerMu sync.Mutex
	headersReceived := false
	headerTimedOut := false
	headerTimer := time.AfterFunc(headerTimeout, func() {
		headerMu.Lock()
		defer headerMu.Unlock()
		if !headersReceived {
			headerTimedOut = true
			cancel()
		}
	})

	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, requestURL, bytes.NewReader(body))
	var resp *http.Response
	if err == nil {
		ApplyIdentityHeaders(req.Header, model, options.Identity)
		req.Header.Set("accept", "text/event-stream")
		req.Header.Set("authorization", "Bearer "+options.APIKey)
		req.Header.Set("content-type", "application/json")
		for name, value := range model.Headers {
			req.Header.Set(name, value)
		}
		applyMistralHeaderOverrides(req, options.Headers)

		hasExplicitAffinity := hasMistralHeaderOverride(model.Headers, "x-affinity") ||
			hasMistralHeaderOverride(options.Headers, "x-affinity")
		if shouldUseMistralPromptCaching(options) && !hasExplicitAffinity {
			req.Header.Set("x-affinity", options.SessionID)
		}

		resp, err = doFetchRequest(req)
		if err == nil && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
			reportResponse(options.OnResponse, resp, model)
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			statusText := strings.TrimSpace(strings.TrimPrefix(resp.Status, fmt.Sprintf("%d ", resp.StatusCode)))
			if statusText == "" {
				statusText = http.StatusText(resp.StatusCode)
			}
			if statusText == "" {
				statusText = fmt.Sprintf("Request failed with status %d", resp.StatusCode)
			}
			err = &ProviderError{
				Status: resp.StatusCode, Headers: resp.Header,
				Message: statusText, Body: string(raw),
			}
			resp = nil
		}
	}
	headerMu.Lock()
	headersReceived = true
	headerTimer.Stop()
	timedOut := headerTimedOut
	headerMu.Unlock()
	if err != nil {
		cancel()
		if timedOut && ctxErr(ctx) == nil {
			return nil, fmt.Errorf("Mistral response headers timed out after %dms", timeoutMS)
		}
		return nil, err
	}
	// The guard watches the caller's context and cancels the request context;
	// watching requestCtx itself would make its own cancellation look like a
	// user abort.
	bodyIdleTimeoutMS := firstTimeout(options.HTTPIdleTimeoutMs, options.TimeoutMs)
	resp.Body = guardIdleBody(ctx, cancel, resp.Body, bodyIdleTimeoutMS)
	return resp, nil
}

func applyMistralHeaderOverrides(req *http.Request, overrides ProviderHeaders) {
	applyProviderHeaders(req.Header, overrides)
}

// hasMistralHeaderOverride reports whether headers names target, in any case.
// It serves both the model's string headers and the request's header
// overrides.
func hasMistralHeaderOverride[M ~map[string]V, V any](headers M, target string) bool {
	for name := range headers {
		if strings.EqualFold(name, target) {
			return true
		}
	}
	return false
}

// mistralSupportsMidConvoSystemMessages reads the Mistral compat flag.
func mistralSupportsMidConvoSystemMessages(model *Model) bool {
	if model == nil || model.Compat == nil || model.Compat.MistralConversations == nil ||
		model.Compat.MistralConversations.SupportsMidConvoSystemMessages == nil {
		return false
	}
	return *model.Compat.MistralConversations.SupportsMidConvoSystemMessages
}

// newMistralToolCallIDNormalizer maps tool-call ids onto Mistral's 9-character
// ids deterministically (upstream createMistralToolCallIdNormalizer).
func newMistralToolCallIDNormalizer() func(string) string {
	idMap := map[string]string{}
	reverseMap := map[string]string{}
	return func(id string) string {
		if existing, ok := idMap[id]; ok {
			return existing
		}
		for attempt := 0; ; attempt++ {
			candidate := deriveMistralToolCallID(id, attempt)
			owner, taken := reverseMap[candidate]
			if !taken || owner == id {
				idMap[id] = candidate
				reverseMap[candidate] = id
				return candidate
			}
		}
	}
}

// deriveMistralToolCallID derives one candidate id (upstream
// deriveMistralToolCallId).
func deriveMistralToolCallID(id string, attempt int) string {
	normalized := nonAlphanumeric.ReplaceAllString(id, "")
	if attempt == 0 && len(normalized) == mistralToolCallIDLength {
		return normalized
	}
	seedBase := cmp.Or(normalized, id)
	seed := seedBase
	if attempt != 0 {
		seed = fmt.Sprintf("%s:%d", seedBase, attempt)
	}
	hashed := nonAlphanumeric.ReplaceAllString(ShortHash(seed), "")
	if len(hashed) > mistralToolCallIDLength {
		hashed = hashed[:mistralToolCallIDLength]
	}
	return hashed
}

var nonAlphanumeric = regexp.MustCompile(`[^a-zA-Z0-9]`)

// mistralWirePayload renames the SDK-style keys to the wire keys
// (upstream toMistralWirePayload).
func mistralWirePayload(payload any) (json.RawMessage, error) {
	encoded, err := MarshalJSON(payload)
	if err != nil {
		return nil, err
	}
	wire, err := decodeOrderedJSONFields(encoded)
	if err != nil {
		return nil, err
	}
	for _, rename := range [][2]string{
		{"topP", "top_p"},
		{"maxTokens", "max_tokens"},
		{"randomSeed", "random_seed"},
		{"responseFormat", "response_format"},
		{"toolChoice", "tool_choice"},
		{"presencePenalty", "presence_penalty"},
		{"frequencyPenalty", "frequency_penalty"},
		{"parallelToolCalls", "parallel_tool_calls"},
		{"reasoningEffort", "reasoning_effort"},
		{"promptMode", "prompt_mode"},
		{"promptCacheKey", "prompt_cache_key"},
		{"safePrompt", "safe_prompt"},
	} {
		remapMistralProperty(wire, rename[0], rename[1])
	}
	var messages []json.RawMessage
	if err := json.Unmarshal(wire.values["messages"], &messages); err != nil {
		return nil, err
	}
	for i, raw := range messages {
		message, err := decodeOrderedJSONFields(raw)
		if err != nil {
			return nil, err
		}
		remapMistralProperty(message, "toolCalls", "tool_calls")
		remapMistralProperty(message, "toolCallId", "tool_call_id")
		var chunks []json.RawMessage
		if json.Unmarshal(message.values["content"], &chunks) == nil && chunks != nil {
			for j, rawChunk := range chunks {
				chunk, err := decodeOrderedJSONFields(rawChunk)
				if err != nil {
					return nil, err
				}
				for _, rename := range [][2]string{{"imageUrl", "image_url"}, {"documentUrl", "document_url"}, {"documentName", "document_name"}, {"fileId", "file_id"}, {"referenceIds", "reference_ids"}, {"inputAudio", "input_audio"}} {
					remapMistralProperty(chunk, rename[0], rename[1])
				}
				chunks[j], err = chunk.marshal()
				if err != nil {
					return nil, err
				}
			}
			chunkJSON, err := MarshalJSON(chunks)
			if err != nil {
				return nil, err
			}
			message.set("content", chunkJSON)
		}
		messages[i], err = message.marshal()
		if err != nil {
			return nil, err
		}
	}
	messageJSON, err := MarshalJSON(messages)
	if err != nil {
		return nil, err
	}
	wire.set("messages", messageJSON)
	if format, err := decodeOrderedJSONFields(wire.values["response_format"]); err == nil {
		remapMistralProperty(format, "jsonSchema", "json_schema")
		if schema, err := decodeOrderedJSONFields(format.values["json_schema"]); err == nil {
			remapMistralProperty(schema, "schemaDefinition", "schema")
			encoded, err := schema.marshal()
			if err != nil {
				return nil, err
			}
			format.set("json_schema", encoded)
		}
		encoded, err := format.marshal()
		if err != nil {
			return nil, err
		}
		wire.set("response_format", encoded)
	}
	return wire.marshal()
}

func remapMistralProperty(record *orderedJSONFields, source, target string) {
	value, ok := record.values[source]
	if !ok {
		return
	}
	record.set(target, value)
	delete(record.values, source)
	for i, key := range record.keys {
		if key == source {
			record.keys = append(record.keys[:i], record.keys[i+1:]...)
			break
		}
	}
}

// parseMistralEvent decodes one SSE event's joined data, or done=true for the
// [DONE] sentinel (upstream parseMistralEvent).
func parseMistralEvent(data string) (*mistralCompletionEvent, bool, error) {
	if data == "" {
		return nil, false, nil
	}
	if data == "[DONE]" {
		return nil, true, nil
	}
	var event mistralCompletionEvent
	// Upstream checks isMistralRecord(parsed) && Array.isArray(parsed.choices)
	// before reading any field (api/mistral-conversations.ts:494-496), so a
	// non-array `choices` reports its own message. Decoding the typed struct
	// first surfaced Go's unmarshal text, which named the internal struct in a
	// user-facing error (D806).
	if err := json.Unmarshal([]byte(data), &event); err != nil {
		if strings.Contains(err.Error(), "cannot unmarshal") {
			return nil, false, errors.New("Invalid Mistral streaming event")
		}
		return nil, false, err
	}
	event.Raw = json.RawMessage(data)
	if event.Choices == nil {
		return nil, false, errors.New("Invalid Mistral streaming event")
	}
	return &event, false, nil
}

// consumeMistralChatStream assembles the streamed deltas into the message
// (upstream consumeChatStream).
func consumeMistralChatStream(
	ctx ctxpkg.Context, model *Model, output *AssistantMessage, stream *AssistantMessageEventStream,
	body io.Reader, onProviderStreamEvent func(json.RawMessage, *Model),
) error {
	scanner := newSSEScanner(unicode.UTF8BOM.NewDecoder().Reader(body))
	decoder := &SSEDecoder{}
	state := &mistralStreamState{toolBlocks: map[mistralToolBlockKey]int{}, partialArgs: map[int]*streamingArguments{}}

	handle := func(decoded *ServerSentEvent) (done bool, err error) {
		event, isDone, err := parseMistralEvent(JSTrim(decoded.Data))
		if err != nil {
			return false, err
		}
		if isDone {
			return true, nil
		}
		if event == nil {
			return false, nil
		}
		if onProviderStreamEvent != nil {
			onProviderStreamEvent(event.Raw, model)
		}
		applyMistralEvent(model, output, stream, state, event)
		return false, nil
	}

	finish := func() {
		finishMistralBlock(output, stream, state)
		finishMistralToolCalls(output, stream, state)
	}
	for scanner.Scan() {
		if ctxErr(ctx) != nil {
			return ctxErr(ctx)
		}
		decoded := decoder.decodeLine(scanner.Text())
		if decoded == nil {
			continue
		}
		done, err := handle(decoded)
		if err != nil {
			return err
		}
		if done {
			finish()
			return nil
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if ctxErr(ctx) != nil {
		return ctxErr(ctx)
	}
	if decoded := decoder.flush(); decoded != nil {
		if _, err := handle(decoded); err != nil {
			return err
		}
	}
	finish()
	return nil
}

// applyMistralEvent folds one completion event into the output message.
func applyMistralEvent(model *Model, output *AssistantMessage, stream *AssistantMessageEventStream, state *mistralStreamState, event *mistralCompletionEvent) {
	// The streamed chunk id is the stable response identifier
	// (upstream output.responseId ||= chunk.id).
	if output.ResponseID == nil || *output.ResponseID == "" {
		output.ResponseID = event.ID
	}

	if usage, ok := parseMistralUsage(event.Usage); ok {
		promptTokens := usage.PromptTokens
		cachedPromptTokens := mistralCachedPromptTokens(event.Usage, promptTokens)
		output.Usage.Input = max(0, promptTokens-cachedPromptTokens)
		output.Usage.Output = usage.CompletionTokens
		output.Usage.CacheRead = cachedPromptTokens
		output.Usage.CacheWrite = 0
		if usage.TotalTokens != 0 {
			output.Usage.TotalTokens = usage.TotalTokens
		} else {
			output.Usage.TotalTokens = jsnum.ToInt64(float64(output.Usage.Input) + float64(output.Usage.Output) + float64(output.Usage.CacheRead) + float64(output.Usage.CacheWrite))
		}
		CalculateCost(model, &output.Usage)
	}

	if len(event.Choices) == 0 {
		return
	}
	choice := event.Choices[0]
	if choice.FinishReason != "" {
		output.RawStopReason = &choice.FinishReason
		stopReason, errorMessage := mapMistralStopReason(choice.FinishReason)
		output.StopReason = stopReason
		if errorMessage != "" {
			output.ErrorMessage = &errorMessage
		}
	}

	if len(choice.Delta.Content) > 0 && string(choice.Delta.Content) != "null" {
		// A string delta.
		var text string
		if err := json.Unmarshal(choice.Delta.Content, &text); err == nil {
			appendMistralText(output, stream, state, text)
		} else {
			// Items are strings or chunk objects; decode each on its own so
			// one unexpected item does not drop the rest.
			var items []json.RawMessage
			if err := json.Unmarshal(choice.Delta.Content, &items); err == nil {
				for _, item := range items {
					var itemText string
					if err := json.Unmarshal(item, &itemText); err == nil {
						appendMistralText(output, stream, state, itemText)
						continue
					}
					var fields map[string]json.RawMessage
					if json.Unmarshal(item, &fields) != nil {
						continue
					}
					var chunkType string
					if raw, ok := fields["type"]; ok {
						_ = json.Unmarshal(raw, &chunkType)
					}
					switch chunkType {
					case "thinking":
						var rawParts []json.RawMessage
						if raw, ok := fields["thinking"]; ok {
							_ = json.Unmarshal(raw, &rawParts)
						}
						var text strings.Builder
						for _, rawPart := range rawParts {
							var partFields map[string]json.RawMessage
							if json.Unmarshal(rawPart, &partFields) != nil {
								continue
							}
							var partText string
							if rawText, ok := partFields["text"]; ok &&
								json.Unmarshal(rawText, &partText) == nil && partText != "" {
								text.WriteString(partText)
							}
						}
						appendMistralThinking(output, stream, state, text.String())
					case "text":
						var text string
						if raw, ok := fields["text"]; ok {
							_ = json.Unmarshal(raw, &text)
						}
						appendMistralText(output, stream, state, text)
					}
				}
			}
		}
	}

	for _, toolCall := range choice.Delta.ToolCalls {
		appendMistralToolCall(output, stream, state, toolCall)
	}
}

// mistralToolBlockKey is the identity upstream's Map uses: a numeric index
// when the call carries one, otherwise the string id. Keeping the kind apart
// stops index 0 and a string id such as "#0" from colliding.
type mistralToolBlockKey struct {
	hasIndex bool
	index    int
	id       string
}

// mistralStreamState tracks the tool-call blocks of one stream so partial
// arguments from several deltas land in one block.
type mistralStreamState struct {
	toolBlocks map[mistralToolBlockKey]int
	// contentOpen distinguishes an active text/thinking block from the trailing
	// persisted block, which can already be closed by a continued tool call.
	contentOpen bool
	// partialArgs holds the raw accumulated argument text per block index
	// (upstream's streaming scratch buffer, which is never persisted).
	partialArgs    map[int]*streamingArguments
	contentBuffers map[int]*strings.Builder
}

func (s *mistralStreamState) contentBuffer(index int) *strings.Builder {
	if s.contentBuffers == nil {
		s.contentBuffers = make(map[int]*strings.Builder)
	}
	buffer := s.contentBuffers[index]
	if buffer == nil {
		buffer = &strings.Builder{}
		s.contentBuffers[index] = buffer
	}
	return buffer
}

func appendMistralText(output *AssistantMessage, stream *AssistantMessageEventStream, state *mistralStreamState, text string) {
	delta := text
	if delta == "" {
		return
	}
	current, hasCurrent := mistralCurrentBlock(output)
	if !state.contentOpen || !hasCurrent || current.kind != KindText {
		finishMistralBlock(output, stream, state)
		output.Content = append(output.Content, TextContent{Text: ""})
		state.contentOpen = true
		stream.Push(AssistantMessageEvent{Type: EventTextStart, ContentIndex: len(output.Content) - 1, Partial: output})
	}
	index := len(output.Content) - 1
	text0, _ := output.Content[index].(TextContent)
	textBuffer := state.contentBuffer(index)
	_, _ = textBuffer.WriteString(delta)
	text0.Text = textBuffer.String()
	output.Content[index] = text0
	stream.Push(AssistantMessageEvent{Type: EventTextDelta, ContentIndex: index, Delta: delta, Partial: output})
}

func appendMistralThinking(output *AssistantMessage, stream *AssistantMessageEventStream, state *mistralStreamState, text string) {
	delta := text
	if delta == "" {
		return
	}
	current, hasCurrent := mistralCurrentBlock(output)
	if !state.contentOpen || !hasCurrent || current.kind != KindThinking {
		finishMistralBlock(output, stream, state)
		output.Content = append(output.Content, ThinkingContent{Thinking: ""})
		state.contentOpen = true
		stream.Push(AssistantMessageEvent{Type: EventThinkingStart, ContentIndex: len(output.Content) - 1, Partial: output})
	}
	index := len(output.Content) - 1
	thinking, _ := output.Content[index].(ThinkingContent)
	textBuffer := state.contentBuffer(index)
	_, _ = textBuffer.WriteString(delta)
	thinking.Thinking = textBuffer.String()
	output.Content[index] = thinking
	stream.Push(AssistantMessageEvent{Type: EventThinkingDelta, ContentIndex: index, Delta: delta, Partial: output})
}

// mistralCurrentBlock returns the trailing text/thinking block.
func mistralCurrentBlock(output *AssistantMessage) (blockRef, bool) {
	if len(output.Content) == 0 {
		return blockRef{}, false
	}
	switch output.Content[len(output.Content)-1].(type) {
	case TextContent:
		return blockRef{kind: KindText}, true
	case ThinkingContent:
		return blockRef{kind: KindThinking}, true
	default:
		return blockRef{}, false
	}
}

type blockRef struct{ kind ContentKind }

// finishMistralBlock emits the end event for the trailing block.
func finishMistralBlock(output *AssistantMessage, stream *AssistantMessageEventStream, state *mistralStreamState) {
	if !state.contentOpen || len(output.Content) == 0 {
		return
	}
	state.contentOpen = false
	index := len(output.Content) - 1
	switch typed := output.Content[index].(type) {
	case TextContent:
		stream.Push(AssistantMessageEvent{Type: EventTextEnd, ContentIndex: index, Content: typed.Text, Partial: output})
	case ThinkingContent:
		stream.Push(AssistantMessageEvent{Type: EventThinkingEnd, ContentIndex: index, Content: typed.Thinking, Partial: output})
	}
}

func appendMistralToolCall(output *AssistantMessage, stream *AssistantMessageEventStream, state *mistralStreamState, toolCall mistralStreamToolCall) {
	finishMistralBlock(output, stream, state)

	callID := toolCall.ID
	if callID == "" || callID == "null" {
		index := 0
		if toolCall.Index != nil {
			index = *toolCall.Index
		}
		callID = deriveMistralToolCallID(fmt.Sprintf("toolcall:%d", index), 0)
	}
	key := mistralToolBlockKey{id: callID}
	if toolCall.Index != nil {
		key = mistralToolBlockKey{hasIndex: true, index: *toolCall.Index}
	}

	keys := state.toolBlocks
	blockIndex, existing := keys[key]
	var block ToolCall
	if existing {
		if current, ok := output.Content[blockIndex].(ToolCall); ok {
			block = current
		}
	} else {
		block = ToolCall{ID: callID, Name: toolCall.Function.Name, Arguments: json.RawMessage(`{}`)}
		output.Content = append(output.Content, block)
		blockIndex = len(output.Content) - 1
		keys[key] = blockIndex
		stream.Push(AssistantMessageEvent{Type: EventToolcallStart, ContentIndex: blockIndex, Partial: output})
	}

	argsDelta := "{}"
	if arguments := bytes.TrimSpace(toolCall.Function.Arguments); len(arguments) > 0 {
		var asString string
		if arguments[0] == '"' && json.Unmarshal(arguments, &asString) == nil {
			argsDelta = asString
		} else if jsJSONTruthy(arguments) {
			if stringified, err := canonicalJavaScriptJSON(arguments); err == nil {
				// Upstream JSON.stringify(arguments || {}) of the decoded value.
				argsDelta = string(stringified)
			} else {
				argsDelta = string(arguments)
			}
		}
	}
	args := state.partialArgs[blockIndex]
	if args == nil {
		args = &streamingArguments{}
		state.partialArgs[blockIndex] = args
	}
	block.Arguments = args.Append(argsDelta)
	output.Content[blockIndex] = block
	stream.Push(AssistantMessageEvent{Type: EventToolcallDelta, ContentIndex: blockIndex, Delta: argsDelta, Partial: output}.withArguments(args))
}

// finishMistralToolCalls emits toolcall_end for every collected tool block.
func finishMistralToolCalls(output *AssistantMessage, stream *AssistantMessageEventStream, state *mistralStreamState) {
	// Content is appended in the same first-seen order as upstream's Map.
	for index, content := range output.Content {
		block, ok := content.(ToolCall)
		if !ok {
			continue
		}
		if args, ok := state.partialArgs[index]; ok {
			block.Arguments, block.ArgumentsError = args.Finish()
			output.Content[index] = block
		}
		stream.Push(AssistantMessageEvent{Type: EventToolcallEnd, ContentIndex: index, ToolCall: &block, Partial: output})
	}
}

func mapMistralStopReason(reason string) (StopReason, string) {
	switch reason {
	case "", "stop":
		return StopStop, ""
	case "length", "model_length":
		return StopLength, ""
	case "tool_calls":
		return StopToolUse, ""
	default:
		return StopError, "Provider stopped with: " + reason
	}
}

// parseMistralUsage decodes the token counts from a usage payload.
func parseMistralUsage(raw json.RawMessage) (struct {
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
}, bool) {
	result := struct {
		PromptTokens     int64
		CompletionTokens int64
		TotalTokens      int64
	}{}
	if len(raw) == 0 || string(raw) == "null" {
		return result, false
	}
	var payload struct {
		PromptTokens     *float64 `json:"prompt_tokens"`
		CompletionTokens *float64 `json:"completion_tokens"`
		TotalTokens      *float64 `json:"total_tokens"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return result, false
	}
	if payload.PromptTokens != nil {
		result.PromptTokens = jsnum.ToInt64(*payload.PromptTokens)
	}
	if payload.CompletionTokens != nil {
		result.CompletionTokens = jsnum.ToInt64(*payload.CompletionTokens)
	}
	if payload.TotalTokens != nil {
		result.TotalTokens = jsnum.ToInt64(*payload.TotalTokens)
	}
	return result, true
}

func mistralCachedPromptTokens(raw json.RawMessage, promptTokens int64) int64 {
	if len(raw) == 0 {
		return 0
	}
	var usage map[string]any
	if err := json.Unmarshal(raw, &usage); err != nil {
		return 0
	}
	// The reference chains the keys with `??`, which skips only null and
	// undefined: a key that is present but not a number ends the search and the
	// result is 0 (api/mistral-conversations.ts getMistralCachedPromptTokens,
	// D610). `??` also carries the value forward unchanged, so the type test
	// applies to the value the chain stopped on, not per key.
	rawCachedTokens, found := any(nil), false
	for _, candidate := range []struct{ container, key string }{
		{"promptTokensDetails", "cachedTokens"},
		{"prompt_tokens_details", "cached_tokens"},
		{"promptTokenDetails", "cachedTokens"},
		{"prompt_token_details", "cached_tokens"},
	} {
		record, ok := usage[candidate.container].(map[string]any)
		if !ok {
			continue
		}
		value, present := record[candidate.key]
		if !present || value == nil {
			continue
		}
		rawCachedTokens, found = value, true
		break
	}
	if !found {
		for _, key := range []string{"numCachedTokens", "num_cached_tokens"} {
			value, present := usage[key]
			if !present || value == nil {
				continue
			}
			rawCachedTokens, found = value, true
			break
		}
	}
	cachedTokens, ok := rawCachedTokens.(float64)
	if !found || !ok || math.IsNaN(cachedTokens) || math.IsInf(cachedTokens, 0) {
		return 0
	}
	return min(promptTokens, max(0, mistralCachedTokenCount(cachedTokens, promptTokens)))
}

// mistralCachedTokenCount clamps to the prompt count before converting the
// provider's float, avoiding int64 overflow for finite out-of-range values
// (D333).
func mistralCachedTokenCount(value float64, promptTokens int64) int64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return 0
	}
	if value >= float64(promptTokens) {
		return promptTokens
	}
	return int64(value)
}

func buildMistralChatPayload(model *Model, context TranscriptContext, messages []Message, options *MistralOptions) (*mistralChatPayload, error) {
	payload := &mistralChatPayload{
		Model:    model.ID,
		Stream:   true,
		Messages: toMistralChatMessages(messages, slices.Contains(model.Input, "image")),
	}
	currentTools := GetCurrentTools(context.Messages)
	if len(currentTools) > 0 {
		// Strict tools are opt-in per model (mistral-conversations.ts v1.6.0).
		supportsStrictMode := model.Compat != nil && model.Compat.MistralConversations != nil &&
			model.Compat.MistralConversations.SupportsStrictMode != nil &&
			*model.Compat.MistralConversations.SupportsStrictMode
		tools, err := toMistralFunctionTools(currentTools, supportsStrictMode)
		if err != nil {
			return nil, err
		}
		payload.Tools = tools
	}
	if options.Temperature != nil {
		payload.Temperature = options.Temperature
	}
	if options.MaxTokens != nil {
		payload.MaxTokens = options.MaxTokens
	}
	if options.ToolChoice != "" || options.ToolChoiceFunction != "" {
		payload.ToolChoice = mapMistralToolChoice(options)
	}
	if options.PromptMode != "" {
		payload.PromptMode = options.PromptMode
	}
	if options.ReasoningEffort != "" {
		payload.ReasoningEffort = options.ReasoningEffort
	}
	if shouldUseMistralPromptCaching(options) {
		payload.PromptCacheKey = options.SessionID
	}
	return payload, nil
}

func mapMistralToolChoice(options *MistralOptions) json.RawMessage {
	if options.ToolChoiceFunction != "" {
		return mustMarshalJSON(struct {
			Type     string `json:"type"`
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}{Type: "function", Function: struct {
			Name string `json:"name"`
		}{options.ToolChoiceFunction}})
	}
	return mustMarshalJSON(options.ToolChoice)
}

func shouldUseMistralPromptCaching(options *MistralOptions) bool {
	if options == nil {
		return false
	}
	retention := ResolveCacheRetention(options.CacheRetention, options.Env)
	return retention != CacheRetentionNone && options.SessionID != ""
}

func toMistralFunctionTools(tools []Tool, supportsStrictMode bool) ([]mistralFunctionTool, error) {
	out := make([]mistralFunctionTool, 0, len(tools))
	for _, tool := range tools {
		strict, unset, err := ResolveJSONSchemaStrictSampling(tool, supportsStrictMode, nil)
		if err != nil {
			return nil, err
		}
		if unset {
			strict = false
		}
		entry := mistralFunctionTool{Type: "function"}
		entry.Function.Name = tool.Name
		entry.Function.Description = tool.Description
		entry.Function.Parameters = stripJSONSymbolKeys(GetJSONSchemaToolParameters(tool, strict))
		entry.Function.Strict = strict
		out = append(out, entry)
	}
	return out, nil
}

// stripJSONSymbolKeys drops non-JSON values (Go has no symbol keys, so this only
// re-encodes the schema defensively).
func stripJSONSymbolKeys(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	encoded, err := MarshalJSON(raw)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return encoded
}

func toMistralChatMessages(messages []Message, supportsImages bool) []mistralChatMessage {
	// The reference builds `const result: MistralChatMessage[] = []`, so an
	// empty transcript writes `"messages": []`, not `null`.
	result := []mistralChatMessage{}
	for index, message := range messages {
		switch typed := message.(type) {
		case *SystemMessage:
			var text string
			if index == 0 {
				text = GetSystemMessageText(typed)
			} else {
				text = RenderSystemMessageUpdate(typed)
			}
			if text != "" {
				result = append(result, mistralChatMessage{Role: "system", Content: text})
			}
		case *UserMessage:
			if typed.Content.String() {
				result = append(result, mistralChatMessage{Role: "user", Content: typed.Content.Text})
				continue
			}
			hadImages := false
			var content []mistralContentChunk
			for _, block := range typed.Content.Blocks {
				switch inner := block.(type) {
				case TextContent:
					content = append(content, mistralContentChunk{Type: "text", Text: inner.Text})
				case *TextContent:
					if inner != nil {
						content = append(content, mistralContentChunk{Type: "text", Text: inner.Text})
					}
				case ImageContent:
					hadImages = true
					if supportsImages {
						content = append(content, mistralContentChunk{
							Type: "image_url", ImageURL: "data:" + inner.MimeType + ";base64," + inner.Data,
						})
					}
				case *ImageContent:
					if inner != nil {
						hadImages = true
						if supportsImages {
							content = append(content, mistralContentChunk{
								Type: "image_url", ImageURL: "data:" + inner.MimeType + ";base64," + inner.Data,
							})
						}
					}
				}
			}
			if len(content) > 0 {
				result = append(result, mistralChatMessage{Role: "user", Content: content})
				continue
			}
			if hadImages && !supportsImages {
				result = append(result, mistralChatMessage{
					Role: "user", Content: nonVisionUserImagePlaceholder,
				})
			}
		case *AssistantMessage:
			var contentParts []mistralContentChunk
			var toolCalls []mistralRequestToolCall
			for _, block := range typed.Content {
				switch inner := block.(type) {
				case TextContent:
					if JSTrim(inner.Text) != "" {
						contentParts = append(contentParts, mistralContentChunk{Type: "text", Text: inner.Text})
					}
				case *TextContent:
					if inner != nil && JSTrim(inner.Text) != "" {
						contentParts = append(contentParts, mistralContentChunk{Type: "text", Text: inner.Text})
					}
				case ThinkingContent:
					if JSTrim(inner.Thinking) != "" {
						contentParts = append(contentParts, mistralContentChunk{
							Type:     "thinking",
							Thinking: []mistralTextChunk{{Type: "text", Text: inner.Thinking}},
						})
					}
				case *ThinkingContent:
					if inner != nil && JSTrim(inner.Thinking) != "" {
						contentParts = append(contentParts, mistralContentChunk{
							Type:     "thinking",
							Thinking: []mistralTextChunk{{Type: "text", Text: inner.Thinking}},
						})
					}
				case ToolCall:
					call := mistralRequestToolCall{ID: inner.ID, Type: "function"}
					call.Function.Name = inner.Name
					call.Function.Arguments = string(parseStreamingArgs(inner.Arguments))
					toolCalls = append(toolCalls, call)
				case *ToolCall:
					if inner != nil {
						call := mistralRequestToolCall{ID: inner.ID, Type: "function"}
						call.Function.Name = inner.Name
						call.Function.Arguments = string(parseStreamingArgs(inner.Arguments))
						toolCalls = append(toolCalls, call)
					}
				}
			}
			prefix := false
			assistant := mistralChatMessage{Role: "assistant", Prefix: &prefix}
			if len(contentParts) > 0 {
				assistant.Content = contentParts
			}
			if len(toolCalls) > 0 {
				assistant.ToolCalls = toolCalls
			}
			if len(contentParts) > 0 || len(toolCalls) > 0 {
				result = append(result, assistant)
			}
		case *ToolResultMessage:
			var textParts []string
			hasImages := false
			for _, block := range typed.Content {
				switch inner := block.(type) {
				case TextContent:
					textParts = append(textParts, inner.Text)
				case *TextContent:
					if inner != nil {
						textParts = append(textParts, inner.Text)
					}
				case ImageContent:
					hasImages = true
				case *ImageContent:
					if inner != nil {
						hasImages = true
					}
				}
			}
			toolText := buildMistralToolResultText(strings.Join(textParts, "\n"), hasImages, supportsImages, typed.IsError)
			content := []mistralContentChunk{{Type: "text", Text: toolText}}
			if supportsImages {
				for _, block := range typed.Content {
					switch image := block.(type) {
					case ImageContent:
						content = append(content, mistralContentChunk{
							Type: "image_url", ImageURL: "data:" + image.MimeType + ";base64," + image.Data,
						})
					case *ImageContent:
						if image != nil {
							content = append(content, mistralContentChunk{
								Type: "image_url", ImageURL: "data:" + image.MimeType + ";base64," + image.Data,
							})
						}
					}
				}
			}
			result = append(result, mistralChatMessage{
				Role: "tool", ToolCallID: typed.ToolCallID, Name: typed.ToolName, Content: content,
			})
		}
	}
	return result
}

func buildMistralToolResultText(text string, hasImages, supportsImages, isError bool) string {
	trimmed := JSTrim(text)
	errorPrefix := ""
	if isError {
		errorPrefix = "[tool error] "
	}
	if trimmed != "" {
		imageSuffix := ""
		if hasImages && !supportsImages {
			imageSuffix = "\n[tool image omitted: model does not support images]"
		}
		return errorPrefix + trimmed + imageSuffix
	}
	if hasImages {
		if supportsImages {
			if isError {
				return "[tool error] (see attached image)"
			}
			return "(see attached image)"
		}
		if isError {
			return "[tool error] " + nonVisionUserImagePlaceholder
		}
		return nonVisionUserImagePlaceholder
	}
	if isError {
		return "[tool error] (no tool output)"
	}
	return "(no tool output)"
}

func mapMistralReasoningEffort(model *Model, level ThinkingLevel) MistralReasoningEffort {
	if mapped, ok := model.ThinkingLevelMap[level]; ok && mapped != nil {
		return *mapped
	}
	return "high"
}
