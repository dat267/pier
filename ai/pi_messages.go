package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Port of api/pi-messages.ts: pi's own message protocol. The request is a single
// POST of {model, context, options} to <baseUrl>/messages; the response is an
// SSE stream of serialized assistant-message events plus a terminal
// done/error event.

// PiMessagesOptions are the pi-messages stream options.
type PiMessagesOptions struct {
	StreamOptions
	Reasoning  ThinkingLevel
	ToolChoice json.RawMessage // "auto" | "none" | "required" | {function}
	// Debug asks the backend for debug metadata (e.g. routing headers).
	Debug bool
}

// PiMessagesRewriteImpact summarizes a server-side message rewrite.
type PiMessagesRewriteImpact struct {
	PolicyID            string `json:"policyId"`
	PolicyVersion       int    `json:"policyVersion"`
	Changed             bool   `json:"changed"`
	TokenCountChange    int64  `json:"tokenCountChange"`
	MessageCountChange  int64  `json:"messageCountChange"`
	SystemPromptChanged bool   `json:"systemPromptChanged"`
}

// PiMessagesEvent is one serialized event from a pi-messages backend.
type PiMessagesEvent struct {
	Type          string                   `json:"type"`
	Raw           json.RawMessage          `json:"-"`
	ContentIndex  int                      `json:"contentIndex"`
	Delta         string                   `json:"delta"`
	Content       string                   `json:"content"`
	Signature     *string                  `json:"contentSignature"`
	Redacted      *bool                    `json:"redacted"`
	ID            string                   `json:"id"`
	ToolName      string                   `json:"toolName"`
	ToolCall      json.RawMessage          `json:"toolCall"`
	Reason        string                   `json:"reason"`
	Usage         json.RawMessage          `json:"usage"`
	ResponseID    *string                  `json:"responseId"`
	ResponseModel *string                  `json:"responseModel"`
	ThinkingLevel *string                  `json:"providerThinkingLevel"`
	ErrorMessage  *string                  `json:"errorMessage"`
	Rewrite       *PiMessagesRewriteImpact `json:"rewrite"`

	// contentIndexInvalid records a wire contentIndex that is not a JSON
	// integer number (or is absent); contentIndexRaw is JSON.stringify(index)
	// for the validation error.
	contentIndexInvalid bool
	contentIndexRaw     string
}

// UnmarshalJSON decodes the event while keeping the runtime type of
// contentIndex, because the converter validates typeof number and
// Number.isInteger.
func (e *PiMessagesEvent) UnmarshalJSON(data []byte) error {
	type plain PiMessagesEvent
	var decoded plain
	aux := struct {
		*plain
		ContentIndexRaw json.RawMessage `json:"contentIndex"`
	}{plain: &decoded}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*e = PiMessagesEvent(decoded)
	raw := bytes.TrimSpace(aux.ContentIndexRaw)
	if len(raw) == 0 {
		e.contentIndexInvalid = true
		e.contentIndexRaw = "undefined"
		return nil
	}
	display := string(raw)
	if canonical, err := canonicalJavaScriptJSON(raw); err == nil {
		display = string(canonical)
	}
	if string(raw) == "null" {
		e.contentIndexInvalid = true
		e.contentIndexRaw = display
		return nil
	}
	var number float64
	minInt64 := float64(math.MinInt64)
	// float64(math.MaxInt64) rounds up to 2^63, so compare against the exact
	// negative bound instead: 2^63 does not fit in an int64 index.
	if err := json.Unmarshal(raw, &number); err != nil ||
		math.IsNaN(number) || math.IsInf(number, 0) ||
		math.Trunc(number) != number ||
		number < minInt64 || number >= -minInt64 {
		e.contentIndexInvalid = true
		e.contentIndexRaw = display
		return nil
	}
	e.ContentIndex = int(number)
	return nil
}

// PiMessagesResponseError is a non-2xx response failure carrying diagnostic
// details (upstream PiMessagesResponseError).
type PiMessagesResponseError struct {
	Message           string
	Code              string
	DiagnosticDetails json.RawMessage
	hasCode           bool
}

func (e *PiMessagesResponseError) Error() string { return e.Message }

// ErrorCode exposes the string code to diagnostic extraction; an absent code
// stays nil while an explicit empty string is kept.
func (e *PiMessagesResponseError) ErrorCode() any {
	if e == nil || (!e.hasCode && e.Code == "") {
		return nil
	}
	return e.Code
}

// parsePiMessagesErrorBody extracts the `error` object of an error body. It
// decodes like JSON.parse, so an out-of-range number in any member becomes
// ±Infinity instead of failing the whole document.
func parsePiMessagesErrorBody(body string) map[string]any {
	parsed, ok := ParseJavaScriptRecord([]byte(body))
	if !ok {
		return nil
	}
	if _, ok := parsed["error"].(map[string]any); !ok {
		return nil
	}
	return parsed
}

// rawPiMessagesError re-encodes the body's "error" member keeping its own member
// order, so the nested object serializes like the reference's spread of the parsed
// JSON rather than as a sorted Go map.
func rawPiMessagesError(body string, errorBody map[string]any) (json.RawMessage, bool) {
	if errorBody == nil {
		return nil, false
	}
	if _, ok := errorBody["error"].(map[string]any); !ok {
		return nil, false
	}
	// Decode the SOURCE bytes: the parsed map has no member order to recover.
	outer, err := decodeOrderedJSONFields([]byte(body))
	if err != nil {
		return nil, false
	}
	raw, ok := outer.raw("error")
	if !ok {
		return nil, false
	}
	ordered, err := decodeOrderedJSONFields(raw)
	if err != nil {
		return nil, false
	}
	encoded, err := ordered.marshal()
	if err != nil {
		return nil, false
	}
	return encoded, true
}

func truncateDiagnosticString(value string) string {
	const maxLength = 8192
	if JSLength(value) > maxLength {
		return ownedJSSlice(value, 0, maxLength) + "…"
	}
	return value
}

// createPiMessagesResponseError builds the coded error with its diagnostics.
func createPiMessagesResponseError(model *Model, requestURL *url.URL, response *http.Response, body string) *PiMessagesResponseError {
	errorBody := parsePiMessagesErrorBody(body)
	code := ""
	hasCode := false
	message := ""
	hasMessage := false
	hasError := false
	if errorBody != nil {
		if errorRecord, ok := errorBody["error"].(map[string]any); ok {
			hasError = true
			// Upstream uses `message ?? body`: an empty message string is kept
			// (a string is not nullish), only an absent one falls back to the body.
			message, hasMessage = errorRecord["message"].(string)
			code, hasCode = errorRecord["code"].(string)
		}
	}
	suffix := message
	if !hasMessage {
		suffix = body
	}
	codeSuffix := ""
	if code != "" {
		codeSuffix = " (" + code + ")"
	}
	formatted := fmt.Sprintf("%d %s: %s%s", response.StatusCode, http.StatusText(response.StatusCode), suffix, codeSuffix)

	// An object literal in the reference's order: version, provider, model, url,
	// status, statusText, the spread error/body, then timestampMs. A Go map would
	// serialize its keys sorted, and byte-parity JSON is the contract.
	node := &orderedJSONFields{}
	set := func(key string, value any) {
		raw, err := MarshalJSON(value)
		if err != nil {
			return
		}
		node.set(key, raw)
	}
	set("version", 1)
	set("provider", model.Provider)
	set("model", model.ID)
	set("url", requestURL.String())
	set("status", response.StatusCode)
	set("statusText", http.StatusText(response.StatusCode))
	if hasError {
		// Keep the provider's own member order for the nested object.
		if raw, ok := rawPiMessagesError(body, errorBody); ok {
			node.set("error", raw)
		}
	} else {
		set("body", truncateDiagnosticString(body))
	}
	set("timestampMs", time.Now().UnixMilli())
	encoded, _ := node.marshal()
	return &PiMessagesResponseError{Message: formatted, Code: code, DiagnosticDetails: encoded, hasCode: hasCode}
}

// piMessagesConverter folds streamed events into one assistant message
// (upstream createEventConverter).
type piMessagesConverter struct {
	model          *Model
	partial        *AssistantMessage
	toolJSON       map[int]*streamingArguments
	contentBuffers map[int]*strings.Builder
}

func newPiMessagesConverter(model *Model) *piMessagesConverter {
	return &piMessagesConverter{
		model: model,
		partial: &AssistantMessage{
			API: model.API, Provider: model.Provider, Model: model.ID,
			Usage: emptyPiMessagesUsage(), StopReason: StopPending,
			Timestamp: time.Now().UnixMilli(),
		},
		toolJSON:       map[int]*streamingArguments{},
		contentBuffers: map[int]*strings.Builder{},
	}
}

func (c *piMessagesConverter) contentBuffer(index int, initial string) *strings.Builder {
	buffer := c.contentBuffers[index]
	if buffer == nil {
		buffer = &strings.Builder{}
		buffer.WriteString(initial)
		c.contentBuffers[index] = buffer
	}
	return buffer
}

func emptyPiMessagesUsage() Usage {
	return Usage{Cost: UsageCost{}}
}

// piMessagesEventCarriesContentIndex reports whether the event indexes the
// partial's content array.
func piMessagesEventCarriesContentIndex(eventType string) bool {
	switch eventType {
	case "text_start", "text_delta", "text_end",
		"thinking_start", "thinking_delta", "thinking_end",
		"toolcall_start", "toolcall_delta", "toolcall_end":
		return true
	}
	return false
}

// validateContentIndex rejects a wire-supplied content index that would panic
// or grow the content array without bound (pi v1.5.0 pi-messages.ts): a
// `_start` event appends the next block, every other event needs an existing
// one.
func (c *piMessagesConverter) validateContentIndex(event *PiMessagesEvent) error {
	if event.contentIndexInvalid {
		return fmt.Errorf("Invalid contentIndex %s in pi-messages %s event", event.contentIndexRaw, event.Type)
	}
	limit := len(c.partial.Content) - 1
	if strings.HasSuffix(event.Type, "_start") {
		limit = len(c.partial.Content)
	}
	if event.ContentIndex < 0 || event.ContentIndex > limit {
		return fmt.Errorf("Invalid contentIndex %d in pi-messages %s event", event.ContentIndex, event.Type)
	}
	return nil
}

// convert maps one wire event to the protocol event (and assembles the partial).
func (c *piMessagesConverter) convert(event *PiMessagesEvent) (AssistantMessageEvent, bool) {
	partial := c.partial
	if piMessagesEventCarriesContentIndex(event.Type) {
		if err := c.validateContentIndex(event); err != nil {
			return createPiMessagesErrorEvent(c.model, err, false), true
		}
	}
	switch event.Type {
	case "done":
		partial.StopReason = event.Reason
		if len(event.Usage) > 0 {
			_ = json.Unmarshal(event.Usage, &partial.Usage)
		}
		partial.ResponseID = event.ResponseID
		if event.ResponseModel != nil {
			partial.ResponseModel = event.ResponseModel
		}
		if event.ThinkingLevel != nil {
			partial.ProviderThinkingLevel = event.ThinkingLevel
		}
		appendPiMessagesRewriteDiagnostic(partial, event.Rewrite)
		return AssistantMessageEvent{Type: EventDone, Reason: event.Reason, Message: partial}, true
	case "error":
		partial.StopReason = event.Reason
		if len(event.Usage) > 0 {
			_ = json.Unmarshal(event.Usage, &partial.Usage)
		}
		partial.ErrorMessage = event.ErrorMessage
		partial.ResponseID = event.ResponseID
		if event.ResponseModel != nil {
			partial.ResponseModel = event.ResponseModel
		}
		if event.ThinkingLevel != nil {
			partial.ProviderThinkingLevel = event.ThinkingLevel
		}
		appendPiMessagesRewriteDiagnostic(partial, event.Rewrite)
		return AssistantMessageEvent{Type: EventError, Reason: event.Reason, Error: partial}, true
	case "start":
		return AssistantMessageEvent{Type: EventStart, Partial: partial}, false
	case "text_start":
		setPiContent(partial, event.ContentIndex, TextContent{Text: ""})
		c.contentBuffers[event.ContentIndex] = &strings.Builder{}
		return AssistantMessageEvent{Type: EventTextStart, ContentIndex: event.ContentIndex, Partial: partial}, false
	case "text_delta":
		if text, ok := getPiContent(partial, event.ContentIndex).(TextContent); ok {
			buffer := c.contentBuffer(event.ContentIndex, text.Text)
			_, _ = buffer.WriteString(event.Delta)
			text.Text = buffer.String()
			setPiContent(partial, event.ContentIndex, text)
		}
		return AssistantMessageEvent{Type: EventTextDelta, ContentIndex: event.ContentIndex, Delta: event.Delta, Partial: partial}, false
	case "text_end":
		if text, ok := getPiContent(partial, event.ContentIndex).(TextContent); ok {
			text.Text = event.Content
			text.TextSignature = event.Signature
			setPiContent(partial, event.ContentIndex, text)
			delete(c.contentBuffers, event.ContentIndex)
		}
		return AssistantMessageEvent{Type: EventTextEnd, ContentIndex: event.ContentIndex, Content: event.Content, Partial: partial}, false
	case "thinking_start":
		setPiContent(partial, event.ContentIndex, ThinkingContent{Thinking: ""})
		c.contentBuffers[event.ContentIndex] = &strings.Builder{}
		return AssistantMessageEvent{Type: EventThinkingStart, ContentIndex: event.ContentIndex, Partial: partial}, false
	case "thinking_delta":
		if thinking, ok := getPiContent(partial, event.ContentIndex).(ThinkingContent); ok {
			buffer := c.contentBuffer(event.ContentIndex, thinking.Thinking)
			_, _ = buffer.WriteString(event.Delta)
			thinking.Thinking = buffer.String()
			setPiContent(partial, event.ContentIndex, thinking)
		}
		return AssistantMessageEvent{Type: EventThinkingDelta, ContentIndex: event.ContentIndex, Delta: event.Delta, Partial: partial}, false
	case "thinking_end":
		if thinking, ok := getPiContent(partial, event.ContentIndex).(ThinkingContent); ok {
			thinking.Thinking = event.Content
			thinking.ThinkingSignature = event.Signature
			if event.Redacted != nil {
				thinking.Redacted = *event.Redacted
			}
			setPiContent(partial, event.ContentIndex, thinking)
			delete(c.contentBuffers, event.ContentIndex)
		}
		return AssistantMessageEvent{Type: EventThinkingEnd, ContentIndex: event.ContentIndex, Content: event.Content, Partial: partial}, false
	case "toolcall_start":
		setPiContent(partial, event.ContentIndex, ToolCall{
			ID: event.ID, Name: event.ToolName, Arguments: json.RawMessage(`{}`),
		})
		c.toolJSON[event.ContentIndex] = &streamingArguments{}
		return AssistantMessageEvent{Type: EventToolcallStart, ContentIndex: event.ContentIndex, Partial: partial}, false
	case "toolcall_delta":
		args := c.toolJSON[event.ContentIndex]
		if args == nil {
			args = &streamingArguments{}
			c.toolJSON[event.ContentIndex] = args
		}
		if call, ok := getPiContent(partial, event.ContentIndex).(ToolCall); ok {
			call.Arguments = args.Append(event.Delta)
			setPiContent(partial, event.ContentIndex, call)
		}
		return AssistantMessageEvent{Type: EventToolcallDelta, ContentIndex: event.ContentIndex, Delta: event.Delta, Partial: partial}.withArguments(args), false
	case "toolcall_end":
		if len(event.ToolCall) > 0 {
			// Upstream Object.assign copies only the members the wire object
			// carries, so an end event that omits arguments (or is null) keeps
			// the arguments accumulated from toolcall_delta.
			call, _ := getPiContent(partial, event.ContentIndex).(ToolCall)
			if err := json.Unmarshal(event.ToolCall, &call); err == nil {
				setPiContent(partial, event.ContentIndex, call)
			}
		}
		delete(c.toolJSON, event.ContentIndex)
		call, _ := getPiContent(partial, event.ContentIndex).(ToolCall)
		return AssistantMessageEvent{
			Type: EventToolcallEnd, ContentIndex: event.ContentIndex, ToolCall: &call, Partial: partial,
		}, false
	}
	return AssistantMessageEvent{Type: event.Type, Partial: partial}, false
}

func setPiContent(message *AssistantMessage, index int, content Content) {
	for len(message.Content) <= index {
		message.Content = append(message.Content, TextContent{})
	}
	message.Content[index] = content
}

func getPiContent(message *AssistantMessage, index int) Content {
	if index < 0 || index >= len(message.Content) {
		return nil
	}
	return message.Content[index]
}

func appendPiMessagesRewriteDiagnostic(message *AssistantMessage, rewrite *PiMessagesRewriteImpact) {
	if rewrite == nil {
		return
	}
	details, err := MarshalJSON(rewrite)
	if err != nil {
		return
	}
	AppendAssistantMessageDiagnostic(message, CreateAssistantMessageDiagnostic(
		"pi_messages_rewrite", nil, details))
}

// parsePiMessagesEvent decodes one SSE block.
func parsePiMessagesEvent(raw string) (*PiMessagesEvent, error) {
	// SSE joins a block's data values with "\n" (utils/sse.ts SseDecoder
	// decodeLine pushes each value and flush joins them), so one JSON payload
	// may arrive split across several data lines (D628). The reference also
	// drops one optional space after the colon and skips comment lines.
	var data strings.Builder
	found := false
	for line := range strings.SplitSeq(raw, "\n") {
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		value := strings.TrimPrefix(line[len("data:"):], " ")
		if found {
			data.WriteByte('\n')
		}
		data.WriteString(value)
		found = true
	}
	// pi-messages.ts:305 uses JavaScript's String.prototype.trim, which strips
	// U+FEFF and keeps U+0085; strings.TrimSpace is the other way round in both
	// cases (D836).
	joined := JSTrim(data.String())
	if joined == "" || joined == "[DONE]" {
		return nil, nil
	}
	// Upstream yields only a truthy JSON.parse result: null, false, 0 and ""
	// disappear without an event or error.
	if first := joined[0]; first != '{' && first != '[' && json.Valid([]byte(joined)) && !jsJSONTruthy([]byte(joined)) {
		return nil, nil
	}
	var event PiMessagesEvent
	if err := json.Unmarshal([]byte(joined), &event); err != nil {
		return nil, err
	}
	event.Raw = json.RawMessage(joined)
	return &event, nil
}

// createPiMessagesErrorEvent builds the terminal error event.
func createPiMessagesErrorEvent(model *Model, err error, aborted bool) AssistantMessageEvent {
	reason := StopError
	if aborted {
		reason = StopAborted
	}
	message := ""
	if err != nil {
		message = err.Error()
	}
	if aborted {
		message = RequestAbortedMessage
	}
	assistant := &AssistantMessage{
		API: model.API, Provider: model.Provider, Model: model.ID,
		Usage: emptyPiMessagesUsage(), StopReason: reason,
		ErrorMessage: &message, Timestamp: time.Now().UnixMilli(),
	}
	if !aborted {
		if responseErr, ok := errors.AsType[*PiMessagesResponseError](err); ok {
			AppendAssistantMessageDiagnostic(assistant, CreateAssistantMessageDiagnostic(
				"pi_messages_response_failure", responseErr, responseErr.DiagnosticDetails))
		}
	}
	return AssistantMessageEvent{Type: EventError, Reason: reason, Error: assistant}
}

// resolvePiMessagesCacheRetention maps the legacy env opt-in.
func resolvePiMessagesCacheRetention(cacheRetention CacheRetention, env ProviderEnv) CacheRetention {
	if cacheRetention != "" {
		return cacheRetention
	}
	if GetProviderEnvValueOr("PI_CACHE_RETENTION", env) == "long" {
		return CacheRetentionLong
	}
	return ""
}

// StreamPiMessages streams a pi-messages request (upstream stream).
func StreamPiMessages(model *Model, context TranscriptContext, options *PiMessagesOptions) *AssistantMessageEventStream {
	stream := NewAssistantMessageEventStream()
	go func() {
		ctx := bgCtx()
		if options != nil && options.Ctx != nil {
			ctx = options.Ctx
		}
		if options == nil {
			options = &PiMessagesOptions{}
		}
		fail := func(err error) {
			stream.Push(createPiMessagesErrorEvent(model, err, ctxErr(ctx) != nil))
			stream.End(nil)
		}
		defer func() {
			if recovered := recover(); recovered != nil {
				if err, ok := recovered.(error); ok {
					fail(err)
				} else {
					fail(JSRecoveredError(recovered))
				}
			}
		}()

		if options.APIKey == "" {
			fail(fmt.Errorf("No API key provided for provider \"%s\"", model.Provider))
			return
		}
		requestURL, err := url.Parse(strings.TrimRight(model.BaseURL, "/") + "/messages")
		if err != nil {
			fail(err)
			return
		}
		if options.Debug {
			query := requestURL.Query()
			query.Set("debug", "1")
			requestURL.RawQuery = query.Encode()
		}

		var payload any = struct {
			Model   string `json:"model"`
			Context any    `json:"context"`
			Options any    `json:"options"`
		}{model.ID, contextJSONValue(context), piMessagesOptionsPayload(options)}
		if options.OnPayload != nil {
			if next := options.OnPayload(mustMarshalJSON(payload), model); next != nil {
				payload = next
			}
		}
		body, err := MarshalJSON(payload)
		if err != nil {
			fail(err)
			return
		}

		request, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL.String(), bytes.NewReader(body))
		if err != nil {
			fail(err)
			return
		}
		ApplyIdentityHeaders(request.Header, model, options.Identity)
		request.Header.Set("authorization", "Bearer "+options.APIKey)
		request.Header.Set("accept", "text/event-stream")
		request.Header.Set("content-type", "application/json")
		applyProviderHeaders(request.Header, options.Headers)
		response, err := DoProviderRequestWithIdleTimeout(request, options.TimeoutMs, options.HTTPIdleTimeoutMs)
		if err != nil {
			fail(err)
			return
		}
		defer func() { _ = response.Body.Close() }()
		reportResponse(options.OnResponse, response, model)
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
			fail(createPiMessagesResponseError(model, requestURL, response, string(raw)))
			return
		}
		if response.StatusCode == http.StatusNoContent || response.StatusCode == http.StatusResetContent {
			fail(fmt.Errorf("%s response has no body", model.Provider))
			return
		}

		converter := newPiMessagesConverter(model)
		terminal := false
		iterErr := readPiMessagesEvents(ctx, response.Body, func(event *PiMessagesEvent) bool {
			if options.OnProviderStreamEvent != nil {
				options.OnProviderStreamEvent(event.Raw, model)
			}
			converted, isTerminal := converter.convert(event)
			stream.Push(converted)
			if isTerminal {
				terminal = true
				return false
			}
			return true
		})
		if iterErr != nil {
			fail(iterErr)
			return
		}
		if !terminal {
			fail(fmt.Errorf("%s stream ended without a terminal event", model.Provider))
			return
		}
		stream.End(nil)
	}()
	return stream
}

// contextJSONValue renders a transcript context for the request payload. The
// messages go through the canonical message marshaller, so the wire shape
// matches the JSON transcript format (upstream sends the context object).
func contextJSONValue(context TranscriptContext) any {
	messages := make([]json.RawMessage, 0, len(context.Messages))
	for _, message := range context.Messages {
		encoded, err := MarshalMessage(message)
		if err != nil {
			continue
		}
		messages = append(messages, encoded)
	}
	return struct {
		Messages []json.RawMessage `json:"messages"`
	}{messages}
}

// piMessagesOptionsPayload renders the request's options object.
func piMessagesOptionsPayload(options *PiMessagesOptions) any {
	toolChoice := options.ToolChoice
	if !json.Valid(toolChoice) {
		toolChoice = nil
	}
	return struct {
		Temperature    *float64        `json:"temperature,omitempty"`
		MaxTokens      *int            `json:"maxTokens,omitempty"`
		Reasoning      ThinkingLevel   `json:"reasoning,omitempty"`
		CacheRetention CacheRetention  `json:"cacheRetention,omitempty"`
		SessionID      string          `json:"sessionId,omitempty"`
		ToolChoice     json.RawMessage `json:"toolChoice,omitempty"`
	}{options.Temperature, options.MaxTokens, options.Reasoning,
		resolvePiMessagesCacheRetention(options.CacheRetention, options.Env), options.SessionID, toolChoice}
}

var piMessagesEventBoundary = []byte("\n\n")

// appendNormalizedPiMessagesChunk joins CRLF sequences even when their bytes
// arrive in separate reads, matching the upstream stream decoder.
func appendNormalizedPiMessagesChunk(buffer *bytes.Buffer, chunk []byte, pendingCR *bool) {
	if *pendingCR {
		if len(chunk) > 0 && chunk[0] == '\n' {
			chunk = chunk[1:]
		}
		buffer.WriteByte('\n')
		*pendingCR = false
	}

	start := 0
	for index := 0; index < len(chunk); index++ {
		if chunk[index] != '\r' {
			continue
		}
		_, _ = buffer.Write(chunk[start:index])
		if index+1 == len(chunk) {
			*pendingCR = true
			start = index + 1
			continue
		}
		if chunk[index+1] == '\n' {
			index++
		}
		buffer.WriteByte('\n')
		start = index + 1
	}
	_, _ = buffer.Write(chunk[start:])
}

// readPiMessagesEvents decodes the SSE body, returning false from emit to stop.
func readPiMessagesEvents(ctx context.Context, body io.Reader, emit func(event *PiMessagesEvent) bool) error {
	reader := bufio.NewReader(body)
	var buffer bytes.Buffer
	searchFrom := 0
	pendingCR := false
	chunk := make([]byte, 8192)
	handleBlock := func(block string) (bool, error) {
		if strings.TrimSpace(block) == "" {
			return true, nil
		}
		event, err := parsePiMessagesEvent(block)
		if err != nil {
			return false, err
		}
		if event == nil {
			return true, nil
		}
		return emit(event), nil
	}
	for {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		read, err := reader.Read(chunk)
		if read > 0 {
			appendNormalizedPiMessagesChunk(&buffer, chunk[:read], &pendingCR)
			for {
				pending := buffer.Bytes()
				split := bytes.Index(pending[searchFrom:], piMessagesEventBoundary)
				if split == -1 {
					searchFrom = max(0, len(pending)-1)
					break
				}
				split += searchFrom
				block := string(pending[:split])
				buffer.Next(split + len(piMessagesEventBoundary))
				searchFrom = 0
				keepGoing, herr := handleBlock(block)
				if herr != nil {
					return herr
				}
				if !keepGoing {
					return nil
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return err
		}
	}
	if pendingCR {
		buffer.WriteByte('\r')
	}
	remainder := buffer.String()
	if strings.TrimSpace(remainder) != "" {
		if _, err := handleBlock(remainder); err != nil {
			return err
		}
	}
	return nil
}

// StreamPiMessagesSimple maps simple options onto pi-messages options
// (upstream streamSimple).
func StreamPiMessagesSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	if options == nil {
		options = &SimpleStreamOptions{}
	}
	piOptions := &PiMessagesOptions{StreamOptions: options.StreamOptions, Reasoning: options.Reasoning}
	if options.ToolChoice != nil {
		piOptions.ToolChoice = mustMarshalJSON(*options.ToolChoice)
	}
	return StreamPiMessages(model, context, piOptions)
}
