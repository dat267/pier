package ai

// Port of api/google-interactions.ts (pi v1.10.0 e456b5e5d): the Google
// Interactions API on the Google AI Ultra plan,
// `POST <baseUrl>/interactions:createPerUserQuota` with the OAuth access token
// in the Authorization header (set by the provider's auth).
//
// Stateless use only: every request sends `store: false` and the full
// conversation as typed steps (user_input, thought, function_call,
// function_result, model_output).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/text/encoding/unicode"
)

// GoogleInteractionsOptions are the request options for the Google
// Interactions API (upstream GoogleInteractionsOptions).
type GoogleInteractionsOptions struct {
	StreamOptions
	// ToolChoice is sent as generation_config.tool_choice; nil omits it.
	ToolChoice *string
	// ThinkingLevel is sent as generation_config.thinking_level; nil means the
	// model default.
	ThinkingLevel *ResolvedGoogleThinkingLevel
}

// GoogleInteractionsContent is a text or image content part.
type GoogleInteractionsContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	Data     string `json:"data,omitempty"`
}

// MarshalJSON keeps the literal's members even when empty: upstream builds
// {type:"text", text} or {type:"image", mime_type, data}, and JSON.stringify
// writes an empty string. Go omitempty alone dropped them.
func (c GoogleInteractionsContent) MarshalJSON() ([]byte, error) {
	switch c.Type {
	case "text":
		return MarshalJSON(struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{c.Type, c.Text})
	case "image":
		return MarshalJSON(struct {
			Type     string `json:"type"`
			MimeType string `json:"mime_type"`
			Data     string `json:"data"`
		}{c.Type, c.MimeType, c.Data})
	default:
		type alias GoogleInteractionsContent
		return MarshalJSON(alias(c))
	}
}

// GoogleInteractionsStep is one typed conversation step.
type GoogleInteractionsStep struct {
	Type      string                      `json:"type"`
	Content   []GoogleInteractionsContent `json:"content,omitempty"`
	Signature string                      `json:"signature,omitempty"`
	Summary   []GoogleInteractionsContent `json:"summary,omitempty"`
	ID        string                      `json:"id,omitempty"`
	// CallID precedes Name so function_result reads call_id, name while
	// function_call reads id, name (the omitted fields keep both orders).
	CallID    string          `json:"call_id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

// GoogleInteractionsTool is a function tool declaration.
type GoogleInteractionsTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// GoogleInteractionsGenerationConfig is the request's generation_config.
type GoogleInteractionsGenerationConfig struct {
	ThinkingLevel     string `json:"thinking_level,omitempty"`
	ThinkingSummaries string `json:"thinking_summaries,omitempty"`
	MaxOutputTokens   *int   `json:"max_output_tokens,omitempty"`
	ToolChoice        string `json:"tool_choice,omitempty"`
}

// GoogleInteractionsRequest is the interactions:createPerUserQuota body
// (upstream InteractionRequest).
type GoogleInteractionsRequest struct {
	Model             string                              `json:"model"`
	Store             bool                                `json:"store"`
	Stream            bool                                `json:"stream"`
	SystemInstruction string                              `json:"system_instruction,omitempty"`
	Tools             []GoogleInteractionsTool            `json:"tools,omitempty"`
	GenerationConfig  *GoogleInteractionsGenerationConfig `json:"generation_config,omitempty"`
	Input             []GoogleInteractionsStep            `json:"input"`
}

// googleInteractionsSkipThoughtSignature is the signature value Google
// documents for replaying function calls the model did not sign.
const googleInteractionsSkipThoughtSignature = "skip_thought_signature_validator"

// BuildGoogleInteractionsRequest builds the request for a context (upstream
// buildRequest).
func BuildGoogleInteractionsRequest(model *Model, transcript TranscriptContext, options *GoogleInteractionsOptions) GoogleInteractionsRequest {
	normalized := CollapseSystemMessages(transcript)
	systemMessage := GetInitialSystemMessage(normalized.Messages)
	systemInstruction := ""
	if systemMessage != nil {
		systemInstruction = GetSystemMessageText(systemMessage)
	}
	tools := GetCurrentTools(normalized.Messages)

	var generationConfig *GoogleInteractionsGenerationConfig
	ensureConfig := func() *GoogleInteractionsGenerationConfig {
		if generationConfig == nil {
			generationConfig = &GoogleInteractionsGenerationConfig{}
		}
		return generationConfig
	}
	if options != nil && options.ThinkingLevel != nil {
		config := ensureConfig()
		config.ThinkingLevel = string(*options.ThinkingLevel)
		config.ThinkingSummaries = "auto"
	}
	if options != nil && options.MaxTokens != nil {
		ensureConfig().MaxOutputTokens = options.MaxTokens
	}
	if len(tools) > 0 && options != nil && options.ToolChoice != nil {
		ensureConfig().ToolChoice = *options.ToolChoice
	}

	request := GoogleInteractionsRequest{
		Model:             model.ID,
		Store:             false,
		Stream:            true,
		SystemInstruction: systemInstruction,
		Input:             convertGoogleInteractionsMessages(model, normalized),
	}
	if len(tools) > 0 {
		request.Tools = make([]GoogleInteractionsTool, 0, len(tools))
		for _, tool := range tools {
			request.Tools = append(request.Tools, GoogleInteractionsTool{
				Type: "function", Name: tool.Name, Description: tool.Description,
				Parameters: GetJSONSchemaToolParameters(tool, false),
			})
		}
	}
	request.GenerationConfig = generationConfig
	return request
}

// convertGoogleInteractionsMessages converts the transcript to Interactions
// steps. Signed thought steps are kept only for the same model (upstream
// convertMessages).
func convertGoogleInteractionsMessages(model *Model, transcript TranscriptContext) []GoogleInteractionsStep {
	messages := TransformMessages(WithoutInitialSystemMessage(transcript.Messages), model, nil)
	steps := []GoogleInteractionsStep{}
	for _, message := range messages {
		switch typed := message.(type) {
		case *UserMessage:
			content := []GoogleInteractionsContent{}
			if typed.Content.String() {
				content = append(content, GoogleInteractionsContent{Type: "text", Text: typed.Content.Text})
			} else {
				for _, block := range typed.Content.Blocks {
					switch item := block.(type) {
					case TextContent:
						content = append(content, googleInteractionsContent(item))
					case ImageContent:
						content = append(content, googleInteractionsContent(item))
					}
				}
			}
			if len(content) > 0 {
				steps = append(steps, GoogleInteractionsStep{Type: "user_input", Content: content})
			}
		case *AssistantMessage:
			// TransformMessages already dropped thinking and tool-call
			// signatures from other models.
			signed := false
			for _, block := range typed.Content {
				switch item := block.(type) {
				case ThinkingContent:
					if item.ThinkingSignature != nil && *item.ThinkingSignature != "" {
						signed = true
					}
					step := GoogleInteractionsStep{Type: "thought"}
					if item.ThinkingSignature != nil && *item.ThinkingSignature != "" {
						step.Signature = *item.ThinkingSignature
					}
					if item.Thinking != "" && !JSTrimIsEmpty(item.Thinking) {
						step.Summary = []GoogleInteractionsContent{{Type: "text", Text: item.Thinking}}
					}
					steps = append(steps, step)
				case TextContent:
					if item.Text == "" {
						continue
					}
					text := GoogleInteractionsContent{Type: "text", Text: item.Text}
					if len(steps) > 0 && steps[len(steps)-1].Type == "model_output" {
						steps[len(steps)-1].Content = append(steps[len(steps)-1].Content, text)
					} else {
						steps = append(steps, GoogleInteractionsStep{Type: "model_output", Content: []GoogleInteractionsContent{text}})
					}
				case ToolCall:
					// Gemini rejects function calls of the current turn without
					// a signed thought step before them, e.g. after switching
					// from another model mid tool loop. Google's sentinel skips
					// the check.
					if !signed {
						steps = append(steps, GoogleInteractionsStep{Type: "thought", Signature: googleInteractionsSkipThoughtSignature})
						signed = true
					}
					arguments := item.Arguments
					if len(arguments) == 0 {
						arguments = json.RawMessage("{}")
					}
					steps = append(steps, GoogleInteractionsStep{
						Type: "function_call", ID: item.ID, Name: item.Name, Arguments: arguments,
					})
				}
			}
		case *ToolResultMessage:
			// TransformMessages already replaced images when the model does
			// not support them.
			var images []GoogleInteractionsContent
			var texts []string
			for _, block := range typed.Content {
				switch item := block.(type) {
				case TextContent:
					texts = append(texts, item.Text)
				case ImageContent:
					images = append(images, googleInteractionsContent(item))
				}
			}
			text := strings.Join(texts, "\n")
			var result json.RawMessage
			if len(images) > 0 {
				parts := []GoogleInteractionsContent{}
				if text != "" {
					parts = append(parts, GoogleInteractionsContent{Type: "text", Text: text})
				}
				parts = append(parts, images...)
				result, _ = MarshalJSON(parts)
			} else {
				result, _ = MarshalJSON(text)
			}
			steps = append(steps, GoogleInteractionsStep{
				Type: "function_result", CallID: typed.ToolCallID, Name: typed.ToolName,
				Result: result, IsError: typed.IsError,
			})
		}
	}
	return steps
}

func googleInteractionsContent(content any) GoogleInteractionsContent {
	switch typed := content.(type) {
	case TextContent:
		return GoogleInteractionsContent{Type: "text", Text: typed.Text}
	case ImageContent:
		return GoogleInteractionsContent{Type: "image", MimeType: typed.MimeType, Data: typed.Data}
	}
	return GoogleInteractionsContent{}
}

// errGoogleInteractionsCompleted stops the SSE loop at interaction.completed.
var errGoogleInteractionsCompleted = errors.New("google interactions completed")

// GoogleInteractionsResponseError carries the status and headers the shared
// retry rules need; the message stays the classified text.
type GoogleInteractionsResponseError struct {
	Status  int
	Headers http.Header
	Message string
}

func (e *GoogleInteractionsResponseError) Error() string { return e.Message }

// StreamGoogleInteractions streams the Google Interactions API (upstream
// `stream`).
func StreamGoogleInteractions(model *Model, transcript TranscriptContext, options *GoogleInteractionsOptions) *AssistantMessageEventStream {
	if options == nil {
		options = &GoogleInteractionsOptions{}
	}
	stream := NewAssistantMessageEventStream()
	ctx := options.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	go func() {
		output := &AssistantMessage{
			API: model.API, Provider: model.Provider, Model: model.ID,
			StopReason: StopPending, Timestamp: time.Now().UnixMilli(),
		}
		fail := func(err error) {
			output.StopReason = abortableStopReason(ctx)
			msg := err.Error()
			if ctxErr(ctx) != nil {
				msg = RequestAbortedMessage
			}
			endStreamWithMessage(stream, output, msg)
		}

		if !hasGoogleInteractionsAuthorization(options.Headers) {
			fail(errors.New("No credentials for provider: " + model.Provider))
			return
		}

		payload, err := MarshalJSON(BuildGoogleInteractionsRequest(model, transcript, options))
		if err != nil {
			fail(err)
			return
		}
		if options.OnPayload != nil {
			if next := options.OnPayload(payload, model); next != nil {
				payload = next
			}
		}

		response, err := requestGoogleInteractionsStream(ctx, model, payload, options)
		if err != nil {
			fail(errors.New(FormatProviderError(NormalizeProviderError(err), "")))
			return
		}
		defer func() { _ = response.Body.Close() }()
		// fetch returns a null body for the null-body statuses 204/205; Go's
		// HTTP client gives an empty reader. Fail before pushing start, as the
		// reference's `if (!response.body)` does.
		if response.StatusCode == http.StatusNoContent || response.StatusCode == http.StatusResetContent {
			fail(fmt.Errorf("%s response has no body", model.Provider))
			return
		}

		stream.Push(AssistantMessageEvent{Type: EventStart, Partial: output})
		converter := &googleInteractionsStepConverter{model: model, output: output, blocks: map[int]int{}, toolArguments: map[int]*ToolCallArgumentsStream{}, emit: func(event AssistantMessageEvent) { stream.Push(event) }}
		iterateErr := IterateGoogleInteractionsEvents(ctx, response.Body, func(event googleInteractionsSSEEvent) error {
			if options.OnProviderStreamEvent != nil {
				options.OnProviderStreamEvent(event.Raw, model)
			}
			if err := converter.handle(event); err != nil {
				return err
			}
			if converter.status != "" {
				// The interaction is complete; upstream stops reading here
				// rather than waiting for the body to close.
				return errGoogleInteractionsCompleted
			}
			return nil
		})
		if iterateErr != nil && !errors.Is(iterateErr, errGoogleInteractionsCompleted) {
			fail(iterateErr)
			return
		}
		if ctxErr(ctx) != nil {
			fail(errors.New(RequestAbortedMessage))
			return
		}
		// A stream that closes before interaction.completed is an interrupted
		// turn, not a short answer.
		if converter.status == "" {
			fail(errors.New("Google stream ended before interaction.completed"))
			return
		}
		raw := converter.status
		output.RawStopReason = &raw
		reason := googleInteractionsMapStatus(converter.status)
		if reason == StopError {
			fail(errors.New("Interaction ended with status " + converter.status))
			return
		}
		output.StopReason = reason
		stream.Push(AssistantMessageEvent{Type: EventDone, Reason: reason, Message: output})
		stream.End(&output)
	}()

	return stream
}

// StreamGoogleInteractionsSimple is the reasoning-level convenience wrapper
// (upstream `streamSimple`).
func StreamGoogleInteractionsSimple(model *Model, transcript TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	if options == nil {
		options = &SimpleStreamOptions{}
	}
	base := GoogleInteractionsOptions{StreamOptions: withSimpleMaxTokens(model, transcript, options.StreamOptions)}
	if options.ToolChoice != nil {
		choice := *options.ToolChoice
		base.ToolChoice = &choice
	}
	// Gemini 4 models cannot turn thinking off; clamping picks the nearest
	// supported level.
	level := ClampThinkingLevel(model, options.Reasoning)
	if level == ThinkOff {
		return StreamGoogleInteractions(model, transcript, &base)
	}
	resolved, err := ResolveGoogleThinkingLevel(model, level)
	if err != nil {
		stream := NewAssistantMessageEventStream()
		go endStreamWithError(stream, model, err.Error())
		return stream
	}
	base.ThinkingLevel = &resolved
	return StreamGoogleInteractions(model, transcript, &base)
}

// hasGoogleInteractionsAuthorization reports whether the caller supplied an
// Authorization header, which the provider auth sets for the plan endpoint.
func hasGoogleInteractionsAuthorization(headers ProviderHeaders) bool {
	for name := range headers {
		if strings.EqualFold(name, "authorization") {
			return true
		}
	}
	return false
}

// requestGoogleInteractionsStream issues the createPerUserQuota call with the
// shared retry policy. `timeoutMs` covers only the wait for the response
// headers, as in the other APIs: turns can stream for many minutes, and stalls
// in the body are left to the HTTP client's idle timeout.
func requestGoogleInteractionsStream(ctx context.Context, model *Model, payload json.RawMessage, options *GoogleInteractionsOptions) (*http.Response, error) {
	url := strings.TrimRight(model.BaseURL, "/") + "/interactions:createPerUserQuota"
	return RetryProviderRequest(ctx, func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		ApplyIdentityHeaders(req.Header, model, options.Identity)
		req.Header.Set("accept", "text/event-stream")
		req.Header.Set("content-type", "application/json")
		applyProviderHeaders(req.Header, options.Headers)
		response, err := DoProviderRequestWithSDKTimeoutAndIdle(req, options.TimeoutMs, options.HTTPIdleTimeoutMs)
		if err != nil {
			var idle *idleTimeoutError
			if options.TimeoutMs != nil && *options.TimeoutMs > 0 && ctxErr(ctx) == nil &&
				errors.As(err, &idle) && !idle.afterHeaders {
				return nil, fmt.Errorf("Google response headers timed out after %dms", *options.TimeoutMs)
			}
			return nil, err
		}
		// Reported inside the retry closure so every attempt reaches the hook,
		// including a response classified as a final HTTP error.
		reportResponse(options.OnResponse, response, model)
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
			_ = response.Body.Close()
			classified := ClassifyGoogleInteractionsError(response.StatusCode, response.Header, string(body), model.ID)
			if classified.Final {
				return nil, errors.New(classified.Message)
			}
			// GoogleInteractionsResponseError has no body field upstream, so
			// normalizeProviderError keeps the classified text intact.
			return nil, &ProviderError{
				Status: response.StatusCode, Headers: response.Header,
				Message: classified.Message,
			}
		}
		return response, nil
	}, &ProviderRetryOptions{MaxRetries: options.MaxRetries, MaxRetryDelayMS: options.MaxRetryDelayMs})
}

// googleInteractionsStepWire is a step on the wire.
type googleInteractionsStepWire struct {
	Type      string          `json:"type"`
	Signature string          `json:"signature"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// googleInteractionsStepDelta is the delta of a step event.
type googleInteractionsStepDelta struct {
	Type      string                     `json:"type"`
	Text      string                     `json:"text"`
	Content   *GoogleInteractionsContent `json:"content"`
	Signature string                     `json:"signature"`
	Arguments string                     `json:"arguments"`
}

// googleInteractionsUsage is the usage of a completed interaction.
type googleInteractionsUsage struct {
	TotalTokens        *int64 `json:"total_tokens"`
	TotalInputTokens   *int64 `json:"total_input_tokens"`
	TotalCachedTokens  *int64 `json:"total_cached_tokens"`
	TotalOutputTokens  *int64 `json:"total_output_tokens"`
	TotalThoughtTokens *int64 `json:"total_thought_tokens"`
}

// googleInteractionsSSEEvent is one event of the step stream.
type googleInteractionsSSEEvent struct {
	Raw         json.RawMessage              `json:"-"`
	EventType   string                       `json:"event_type"`
	Index       int                          `json:"index"`
	Step        *googleInteractionsStepWire  `json:"step"`
	Delta       *googleInteractionsStepDelta `json:"delta"`
	Interaction *struct {
		Status string                   `json:"status"`
		ID     string                   `json:"id"`
		Usage  *googleInteractionsUsage `json:"usage"`
	} `json:"interaction"`
	Error *struct {
		Message *string `json:"message"`
	} `json:"error"`
}

// IterateGoogleInteractionsEvents decodes the response body and hands each
// event to emit. Google sends `[DONE]` after interaction.completed.
func IterateGoogleInteractionsEvents(ctx context.Context, body io.Reader, emit func(googleInteractionsSSEEvent) error) error {
	scanner := newSSEScanner(unicode.UTF8BOM.NewDecoder().Reader(body))
	decoder := &SSEDecoder{}
	send := func(data string) error {
		if data == "" || data == "[DONE]" {
			return nil
		}
		var event googleInteractionsSSEEvent
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			return fmt.Errorf("Could not parse Google Interactions SSE event: %s; data=%s", err.Error(), data)
		}
		event.Raw = json.RawMessage(data)
		return emit(event)
	}
	for scanner.Scan() {
		if ctxErr(ctx) != nil {
			return ctxErr(ctx)
		}
		if event := decoder.decodeLine(scanner.Text()); event != nil {
			if err := send(event.Data); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if event := decoder.flush(); event != nil {
		if err := send(event.Data); err != nil {
			return err
		}
	}
	return nil
}

// googleInteractionsStepConverter builds the assistant message from step
// events and emits pi stream events (upstream StepConverter).
type googleInteractionsStepConverter struct {
	// status is the final interaction status, set by interaction.completed.
	status string
	model  *Model
	output *AssistantMessage
	emit   func(AssistantMessageEvent)
	// blocks maps a step index on the wire to its content index.
	blocks        map[int]int
	toolArguments map[int]*ToolCallArgumentsStream
}

func (c *googleInteractionsStepConverter) handle(event googleInteractionsSSEEvent) error {
	switch event.EventType {
	case "step.start":
		if event.Step != nil {
			c.start(event.Index, *event.Step)
		}
	case "step.delta":
		if event.Delta != nil {
			c.delta(event.Index, *event.Delta)
		}
	case "step.stop":
		c.stop(event.Index)
	case "interaction.completed":
		if event.Interaction == nil {
			return nil
		}
		if c.output.ResponseID == nil || *c.output.ResponseID == "" {
			id := event.Interaction.ID
			c.output.ResponseID = &id
		}
		if event.Interaction.Usage != nil {
			c.setUsage(*event.Interaction.Usage)
		}
		c.status = event.Interaction.Status
	case "error":
		if event.Error != nil && event.Error.Message != nil {
			return errors.New(*event.Error.Message)
		}
		return errors.New("Google stream error")
	}
	return nil
}

func (c *googleInteractionsStepConverter) start(index int, step googleInteractionsStepWire) {
	switch step.Type {
	case "thought":
		thinking := ThinkingContent{Thinking: ""}
		if step.Signature != "" {
			signature := step.Signature
			thinking.ThinkingSignature = &signature
		}
		c.output.Content = append(c.output.Content, thinking)
		c.blocks[index] = len(c.output.Content) - 1
		c.emit(AssistantMessageEvent{Type: EventThinkingStart, ContentIndex: len(c.output.Content) - 1, Partial: c.output})
	case "model_output":
		c.output.Content = append(c.output.Content, TextContent{Text: ""})
		c.blocks[index] = len(c.output.Content) - 1
		c.emit(AssistantMessageEvent{Type: EventTextStart, ContentIndex: len(c.output.Content) - 1, Partial: c.output})
	case "function_call":
		arguments := step.Arguments
		if len(arguments) == 0 {
			arguments = json.RawMessage("{}")
		}
		c.output.Content = append(c.output.Content, ToolCall{ID: step.ID, Name: step.Name, Arguments: arguments})
		c.blocks[index] = len(c.output.Content) - 1
		c.toolArguments[index] = &ToolCallArgumentsStream{}
		c.emit(AssistantMessageEvent{Type: EventToolcallStart, ContentIndex: len(c.output.Content) - 1, Partial: c.output})
	}
	// Server-side tool steps (code execution, URL context, search) are not
	// sent and not shown yet.
}

func (c *googleInteractionsStepConverter) delta(index int, delta googleInteractionsStepDelta) {
	contentIndex, ok := c.blocks[index]
	if !ok {
		return
	}
	switch block := c.output.Content[contentIndex].(type) {
	case TextContent:
		if delta.Type != "text" {
			return
		}
		block.Text += delta.Text
		c.output.Content[contentIndex] = block
		c.emit(AssistantMessageEvent{Type: EventTextDelta, ContentIndex: contentIndex, Delta: delta.Text, Partial: c.output})
	case ThinkingContent:
		switch delta.Type {
		case "thought_summary":
			text := ""
			if delta.Content != nil && delta.Content.Type == "text" {
				text = delta.Content.Text
			}
			if text == "" {
				return
			}
			block.Thinking += text
			c.output.Content[contentIndex] = block
			c.emit(AssistantMessageEvent{Type: EventThinkingDelta, ContentIndex: contentIndex, Delta: text, Partial: c.output})
		case "thought_signature":
			signature := ""
			if block.ThinkingSignature != nil {
				signature = *block.ThinkingSignature
			}
			signature += delta.Signature
			block.ThinkingSignature = &signature
			c.output.Content[contentIndex] = block
		}
	case ToolCall:
		if delta.Type != "arguments_delta" || delta.Arguments == "" {
			return
		}
		arguments := c.toolArguments[index]
		if arguments == nil {
			return
		}
		block.Arguments = arguments.Append(delta.Arguments)
		c.output.Content[contentIndex] = block
		c.emit(AssistantMessageEvent{Type: EventToolcallDelta, ContentIndex: contentIndex, Delta: delta.Arguments, Partial: c.output})
	}
}

func (c *googleInteractionsStepConverter) stop(index int) {
	contentIndex, ok := c.blocks[index]
	if !ok {
		return
	}
	delete(c.blocks, index)
	switch block := c.output.Content[contentIndex].(type) {
	case TextContent:
		c.emit(AssistantMessageEvent{Type: EventTextEnd, ContentIndex: contentIndex, Content: block.Text, Partial: c.output})
	case ThinkingContent:
		c.emit(AssistantMessageEvent{Type: EventThinkingEnd, ContentIndex: contentIndex, Content: block.Thinking, Partial: c.output})
	case ToolCall:
		arguments := c.toolArguments[index]
		delete(c.toolArguments, index)
		if arguments != nil {
			block.Arguments, block.ArgumentsError = ParseToolCallArguments(arguments.Text())
		}
		c.output.Content[contentIndex] = block
		c.emit(AssistantMessageEvent{Type: EventToolcallEnd, ContentIndex: contentIndex, ToolCall: &block, Partial: c.output})
	}
}

func (c *googleInteractionsStepConverter) setUsage(usage googleInteractionsUsage) {
	cached := derefInt64(usage.TotalCachedTokens)
	thought := derefInt64(usage.TotalThoughtTokens)
	c.output.Usage = Usage{
		Input:       derefInt64(usage.TotalInputTokens) - cached,
		Output:      derefInt64(usage.TotalOutputTokens) + thought,
		CacheRead:   cached,
		CacheWrite:  0,
		Reasoning:   &thought,
		TotalTokens: derefInt64(usage.TotalTokens),
	}
	CalculateCost(c.model, &c.output.Usage)
}

func derefInt64(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}

// googleInteractionsMapStatus maps the interaction status to a pi stop reason.
func googleInteractionsMapStatus(status string) StopReason {
	switch status {
	case "completed":
		return StopStop
	case "requires_action":
		return StopToolUse
	case "incomplete":
		return StopLength
	default:
		return StopError
	}
}
