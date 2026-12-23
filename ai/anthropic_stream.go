package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/internal/jsnum"

	"golang.org/x/text/encoding/unicode"
)

// Port of api/anthropic-messages.ts streaming half: SSE decoding, HTTP
// client construction, the stream event loop, and streamSimple.

// ServerSentEvent is one decoded SSE message.
type ServerSentEvent struct {
	Event string
	Data  string
	Raw   []string
}

// SSEDecoder ports upstream's SSE decoder: `event:`/`data:` fields, comment
// lines (leading `:`), CRLF/LF line breaks, multi-line data joined with \n.
type SSEDecoder struct {
	event string
	data  []string
	raw   []string
}

func (d *SSEDecoder) flush() *ServerSentEvent {
	if d.event == "" && len(d.data) == 0 {
		return nil
	}
	event := &ServerSentEvent{
		Event: d.event,
		Data:  strings.Join(d.data, "\n"),
		Raw:   append([]string{}, d.raw...),
	}
	d.event = ""
	d.data = nil
	d.raw = nil
	return event
}

func (d *SSEDecoder) decodeLine(line string) *ServerSentEvent {
	if line == "" {
		return d.flush()
	}
	d.raw = append(d.raw, line)
	if strings.HasPrefix(line, ":") {
		return nil
	}
	before, after, ok := strings.Cut(line, ":")
	fieldName, value := line, ""
	if ok {
		fieldName = before
		value = strings.TrimPrefix(after, " ")
	}
	switch fieldName {
	case "event":
		d.event = value
	case "data":
		d.data = append(d.data, value)
	}
	return nil
}

// anthropicMessageEvents is the set of wire events the stream consumes.
var anthropicMessageEvents = map[string]bool{
	"message_start": true, "message_delta": true, "message_stop": true,
	"content_block_start": true, "content_block_delta": true, "content_block_stop": true,
}

// anthropicStreamEvent is one parsed wire event (subset of fields pi uses).
type anthropicStreamEvent struct {
	Type string          `json:"type"`
	Raw  json.RawMessage `json:"-"`

	// message_start
	Message *anthropicStreamMessageStart `json:"message,omitempty"`
	// content_block_start
	Index        int                          `json:"index"`
	ContentBlock *anthropicStreamContentBlock `json:"content_block,omitempty"`
	// content_block_delta
	Delta *anthropicStreamDelta `json:"delta,omitempty"`
	// message_delta
	// A pointer keeps an empty array distinct from an absent or null member.
	InputTransformations *[]anthropicInputTransformation `json:"input_transformations,omitempty"`
	DeltaStop            *anthropicStreamStopDelta       `json:"-"`
	Usage                *anthropicStreamUsage           `json:"usage,omitempty"`
}

// UnmarshalJSON handles upstream's overlapping "delta" shapes: on
// content_block_delta it is a content delta; on message_delta it carries
// stop_reason/stop_details.
func (e *anthropicStreamEvent) UnmarshalJSON(data []byte) error {
	type wireProbe struct {
		Type                 string                          `json:"type"`
		Message              *anthropicStreamMessageStart    `json:"message,omitempty"`
		Index                int                             `json:"index"`
		ContentBlock         *anthropicStreamContentBlock    `json:"content_block,omitempty"`
		InputTransformations *[]anthropicInputTransformation `json:"input_transformations,omitempty"`
		Usage                *anthropicStreamUsage           `json:"usage,omitempty"`
	}
	var probe wireProbe
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	e.Type = probe.Type
	e.Message = probe.Message
	e.Index = probe.Index
	e.ContentBlock = probe.ContentBlock
	e.InputTransformations = probe.InputTransformations
	e.Usage = probe.Usage
	switch probe.Type {
	case "content_block_delta":
		var d struct {
			Delta *anthropicStreamDelta `json:"delta"`
		}
		if err := json.Unmarshal(data, &d); err != nil {
			return err
		}
		e.Delta = d.Delta
	case "message_delta":
		var d struct {
			Delta *anthropicStreamStopDelta `json:"delta"`
		}
		if err := json.Unmarshal(data, &d); err != nil {
			return err
		}
		e.DeltaStop = d.Delta
	}
	return nil
}

type anthropicStreamMessageStart struct {
	ID                   string                          `json:"id"`
	Model                string                          `json:"model"`
	InputTransformations *[]anthropicInputTransformation `json:"input_transformations,omitempty"`
	Usage                anthropicStreamUsage            `json:"usage"`
}

// anthropicInputTransformation mirrors one `input_transformations` entry. The
// members are pointers because the diagnostic is serialized the way
// anthropic-messages.ts:1044-1048 does it:
// `{ type: t.type ?? undefined, path: t.path ?? undefined, reason: t.reason ?? undefined }`.
// `??` drops null/undefined but KEEPS an empty string, so a plain string field
// with `omitempty` would erase a `""` the reference preserves (D771).
type anthropicInputTransformation struct {
	Type   *string `json:"type,omitempty"`
	Path   *string `json:"path,omitempty"`
	Reason *string `json:"reason,omitempty"`
}

type anthropicStreamContentBlock struct {
	Type     string `json:"type"` // text | thinking | redacted_thinking | tool_use | fallback
	Text     string `json:"text,omitempty"`
	Thinking string `json:"thinking,omitempty"`
	// Signature: thinking signature or redacted payload.
	Signature string          `json:"signature,omitempty"`
	Data      string          `json:"data,omitempty"` // redacted_thinking payload
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
}

type anthropicStreamDelta struct {
	Type string `json:"type"` // text_delta | thinking_delta | input_json_delta | signature_delta
	Text string `json:"text,omitempty"`
	// Thinking: thinking_delta text.
	Thinking    string `json:"thinking,omitempty"`
	PartialJSON string `json:"partial_json,omitempty"`
	Signature   string `json:"signature,omitempty"`
}

type anthropicStreamStopDelta struct {
	StopReason  string `json:"stop_reason,omitempty"`
	StopDetails *struct {
		Explanation string `json:"explanation,omitempty"`
	} `json:"stop_details,omitempty"`
}

type anthropicStreamUsage struct {
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
	CacheCreation            *struct {
		Ephemeral1hInputTokens *int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation,omitempty"`
	OutputTokensDetails *struct {
		ThinkingTokens *int64 `json:"thinking_tokens"`
	} `json:"output_tokens_details,omitempty"`
	// OpenRouter adds its billing block to streamed usage at runtime.
	OpenRouterUsageAccounting `json:"-"`
}

// UnmarshalJSON decodes the token fields and the OpenRouter billing block
// independently, so a malformed unrelated billing member does not discard the
// token counts or valid reported cost.
func (u *anthropicStreamUsage) UnmarshalJSON(data []byte) error {
	type usageAlias anthropicStreamUsage
	var decoded usageAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if accounting, ok := parseOpenRouterUsageAccounting(data); ok {
		decoded.OpenRouterUsageAccounting = accounting
	}
	*u = anthropicStreamUsage(decoded)
	return nil
}

// IterateAnthropicEvents decodes the response body and hands each wire event to
// emit, returning an error on an SSE `error` event, unparsable data, or a stream
// that ends before message_stop (port of iterateAnthropicEvents). Iteration
// stops at the first error, and later events are not emitted.
func IterateAnthropicEvents(ctx context.Context, body io.Reader, emit func(anthropicStreamEvent)) error {
	scanner := newSSEScanner(unicode.UTF8BOM.NewDecoder().Reader(body))
	decoder := &SSEDecoder{}
	sawMessageStart := false
	sawMessageEnd := false

	send := func(raw string, rawLines []string) error {
		var event anthropicStreamEvent
		if err := ParseJSONWithRepair(raw, &event); err != nil {
			return fmt.Errorf("Could not parse Anthropic SSE event %s: %s; data=%s; raw=%s",
				decoder.event, err.Error(), raw, strings.Join(rawLines, "\\n"))
		}
		event.Raw = json.RawMessage(raw)
		switch event.Type {
		case "message_start":
			sawMessageStart = true
		case "message_stop":
			sawMessageEnd = true
		}
		emit(event)
		return nil
	}

	for scanner.Scan() {
		if ctxErr(ctx) != nil {
			return ctxErr(ctx)
		}
		if event := decoder.decodeLine(scanner.Text()); event != nil {
			if event.Event == "error" {
				return errors.New(event.Data)
			}
			if !anthropicMessageEvents[event.Event] {
				continue
			}
			if err := send(event.Data, event.Raw); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	// Flush a trailing event without a final blank line.
	if event := decoder.flush(); event != nil {
		if event.Event == "error" {
			return errors.New(event.Data)
		}
		if anthropicMessageEvents[event.Event] {
			if err := send(event.Data, event.Raw); err != nil {
				return err
			}
		}
	}
	if sawMessageStart && !sawMessageEnd {
		return errors.New("Anthropic stream ended before message_stop")
	}
	return nil
}

// IsOAuthAnthropicToken detects Claude OAuth tokens (port of isOAuthToken).
func IsOAuthAnthropicToken(apiKey string) bool {
	return strings.Contains(apiKey, "sk-ant-oat")
}

// anthropicClientOptions carry the client construction inputs (port of
// createClient's header assembly).
type anthropicClientOptions struct {
	APIKey    string
	Headers   ProviderHeaders
	SessionID string
	Identity  *ClientIdentity
	// FederationBearer is a workload-identity access token; it authorizes the
	// request as a Bearer token when no key or auth header is present.
	FederationBearer string
	DynamicHeaders   map[string]string
}

// splitAnthropicBetaParams removes the client-level `betas` member from a
// messages payload and returns it for the anthropic-beta header. The pinned
// SDK's beta.messages.create destructures `betas` (and the profile/workspace
// ids) out of the body before POSTing; pi puts its beta feature list there.
func splitAnthropicBetaParams(body []byte) ([]byte, []string, error) {
	node, err := decodeOrderedJSONFields(body)
	if err != nil {
		return body, nil, nil
	}
	raw, ok := node.raw("betas")
	if !ok {
		return body, nil, nil
	}
	var betas []string
	if err := json.Unmarshal(raw, &betas); err != nil {
		return nil, nil, err
	}
	node.remove("betas")
	encoded, err := node.marshal()
	if err != nil {
		return nil, nil, err
	}
	return encoded, betas, nil
}

// anthropicAPIErrorMessage reproduces the pinned @anthropic-ai/sdk APIError
// message: "<status> <body>", or "<status> status code (no body)". The SDK
// already folds the body into the message, so no separate status text is added.
func anthropicAPIErrorMessage(status int, body []byte) string {
	// APIError.makeMessage (core/error.mjs:10-32) uses `error?.message` when
	// truthy, else `JSON.stringify(error)` when the parsed body is truthy, else
	// "<status> status code (no body)". A falsy JSON value (0, false, "", null)
	// is therefore "no body", not its own text, and a truthy one is
	// re-serialized, so whitespace in the raw bytes is gone (D811).
	text := JSTrim(string(body))
	if text == "" {
		return fmt.Sprintf("%d status code (no body)", status)
	}
	var parsed any
	if err := json.Unmarshal([]byte(text), &parsed); err == nil {
		if !jsTruthyJSONValue(parsed) {
			return fmt.Sprintf("%d status code (no body)", status)
		}
		if canonical, err := canonicalJavaScriptJSON([]byte(text)); err == nil {
			return fmt.Sprintf("%d %s", status, canonical)
		}
	}
	return fmt.Sprintf("%d %s", status, text)
}

// jsTruthyJSONValue reports JavaScript truthiness for a decoded JSON value: nil,
// false, 0 and "" are falsy, while an empty array or object is truthy.
func jsTruthyJSONValue(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case float64:
		return typed != 0
	case string:
		return typed != ""
	}
	return true
}

// BuildAnthropicRequest builds the HTTP request for the messages API,
// mirroring the pinned @anthropic-ai/sdk: POST {baseURL}/v1/messages?beta=true
// with x-api-key (or Bearer for OAuth tokens), anthropic-version, and the
// merged default headers.
func BuildAnthropicRequest(ctx context.Context, model *Model, params any, options anthropicClientOptions) (*http.Request, error) {
	compat := GetAnthropicCompat(model)
	isOAuth := IsOAuthAnthropicToken(options.APIKey)

	url := strings.TrimSuffix(model.BaseURL, "/") + "/v1/messages?beta=true"
	body, err := MarshalJSON(params)
	if err != nil {
		return nil, err
	}
	body, betas, err := splitAnthropicBetaParams(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("anthropic-dangerous-direct-browser-access", "true")
	req.Header.Set("anthropic-version", "2023-06-01")
	if len(betas) > 0 {
		// The SDK moves `betas` from the params into this header; it is never
		// part of the request body.
		req.Header.Set("anthropic-beta", strings.Join(betas, ","))
	}
	ApplyIdentityHeaders(req.Header, model, options.Identity)

	if model.Provider == "github-copilot" {
		// Copilot: Bearer auth.
		req.Header.Set("Authorization", "Bearer "+options.APIKey)
	} else if isOAuth {
		// OAuth: Bearer auth + Claude Code identity headers.
		req.Header.Set("Authorization", "Bearer "+options.APIKey)
		req.Header.Set("user-agent", "claude-cli/"+claudeCodeVersion)
		req.Header.Set("x-app", "cli")
		req.Header.Del("x-api-key")
	} else if options.APIKey != "" {
		req.Header.Set("X-Api-Key", options.APIKey)
	} else if options.FederationBearer != "" {
		// Workload identity federation: the exchanged token is a Bearer token
		// (upstream's SDK-shaped federation auth).
		req.Header.Set("Authorization", "Bearer "+options.FederationBearer)
	}

	// Session affinity headers for cache routing.
	if options.SessionID != "" && compat.SendSessionAffinityHeaders {
		header := "x-session-affinity"
		if compat.SessionAffinityFormat == "openrouter" {
			header = "x-session-id"
		}
		req.Header.Set(header, options.SessionID)
	}

	// Model headers, then dynamic headers, then caller headers (later wins).
	for name, value := range model.Headers {
		req.Header.Set(name, value)
	}
	for name, value := range options.DynamicHeaders {
		req.Header.Set(name, value)
	}
	applyProviderHeaders(req.Header, options.Headers)
	return req, nil
}

// anthropicStreamBlock is the live per-block accumulator (upstream's Block
// with the partialJson scratch buffer).
// anthropicStreamBlock is the stream state of one open Anthropic block,
// kept off the content blocks like upstream's openBlocks entries.
type anthropicStreamBlock struct {
	block Content
	// contentIndex is the block's position in output.Content.
	contentIndex  int
	args          streamingArguments
	contentBuffer *strings.Builder
}

func (b *anthropicStreamBlock) appendContent(current, delta string) string {
	if b.contentBuffer == nil {
		if delta == "" {
			return current
		}
		b.contentBuffer = &strings.Builder{}
		_, _ = b.contentBuffer.WriteString(current)
	}
	_, _ = b.contentBuffer.WriteString(delta)
	return b.contentBuffer.String()
}

// StreamAnthropic implements the anthropic-messages stream function
// (port of stream).
func StreamAnthropic(model *Model, context TranscriptContext, options *AnthropicOptions) *AssistantMessageEventStream {
	stream := NewAssistantMessageEventStream()
	normalizedContext := ResolveTranscript(context, GetAnthropicCompat(model).SupportsMidConvoSystemMessages)
	currentTools := GetCurrentTools(normalizedContext.Messages)

	go func() {
		ctx := bgCtx()
		if options != nil && options.Ctx != nil {
			ctx = options.Ctx
		}
		offVal, hasOff := model.ThinkingLevelMap[ThinkOff]
		thinkingDisabled := options != nil && model.Reasoning && options.ThinkingEnabled != nil && !*options.ThinkingEnabled &&
			(!hasOff || offVal != nil)
		providerThinkingLevel := ""
		if !thinkingDisabled && options != nil && model.Compat != nil && model.Compat.AnthropicMessages != nil &&
			model.Compat.AnthropicMessages.SupportsMidConvoEffort != nil && *model.Compat.AnthropicMessages.SupportsMidConvoEffort {
			providerThinkingLevel = anthropicActiveEffort(options)
		}
		output := &AssistantMessage{
			API:        model.API,
			Provider:   model.Provider,
			Model:      model.ID,
			Usage:      Usage{Cost: UsageCost{}},
			StopReason: StopPending,
			Timestamp:  time.Now().UnixMilli(),
		}
		if providerThinkingLevel != "" {
			output.ProviderThinkingLevel = &providerThinkingLevel
		}

		finalizeBlocks := func() {
			for i, block := range output.Content {
				switch b := block.(type) {
				case ToolCall:
					// partialJson is a streaming scratch buffer; never persist it.
					b.Arguments = parseStreamingArgs(b.Arguments)
					output.Content[i] = b
				}
			}
		}

		fail := func(err error) {
			finalizeBlocks()
			output.StopReason = abortableStopReason(ctx)
			msg := err.Error()
			if ctxErr(ctx) != nil {
				msg = RequestAbortedMessage
			}
			endStreamWithMessage(stream, output, msg)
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

		if options == nil {
			options = &AnthropicOptions{}
		}
		hasAuth := hasRequestAuth(options.APIKey, options.Headers)
		federationBearer := ""
		if !hasAuth {
			bearer, present, ferr := anthropicFederationBearer(ctx, model, options.Env)
			if ferr != nil {
				fail(ferr)
				return
			}
			if present {
				federationBearer = bearer
				hasAuth = true
			}
		}
		if !hasAuth {
			fail(errors.New(noAPIKeyMessage(model.Provider)))
			return
		}
		isOAuth := IsOAuthAnthropicToken(options.APIKey)
		claudeCodeToolNames := anthropicClaudeCodeToolNames(isOAuth, options)
		// Session whose requests may use threads; empty when threads don't apply.
		// Sessions where the endpoint rejected threads ("off") still send the
		// threads beta, which the resend that turned them off was accepted with;
		// prepareAnthropicThreadRequest just sends no `thread`.
		cacheSessionID := ""
		if ResolveCacheRetention(options.CacheRetention, options.Env) != CacheRetentionNone {
			cacheSessionID = options.SessionID
		}
		compat := GetAnthropicCompat(model)
		threadSessionID := ""
		if compat.SupportsMessageThreads {
			threadSessionID = cacheSessionID
		}

		applyPayload := func(params *AnthropicMessageCreateParams) (json.RawMessage, error) {
			if options.OnPayload != nil {
				if next := options.OnPayload(mustMarshalJSON(params), model); next != nil {
					replaced, err := decodeOrderedJSONFields(next)
					if err != nil {
						return nil, err
					}
					replaced.set("stream", json.RawMessage("true"))
					encoded, err := replaced.marshal()
					return json.RawMessage(encoded), err
				}
			}
			encoded, err := MarshalJSON(params)
			return encoded, err
		}
		// A session that already had its strict tools rejected builds without
		// them, so the rejection is not repeated (pi v1.11.0 0f4cef67b
		// api/strict-tool-rejections.ts).
		disablePreferredStrictTools := HaveStrictToolsBeenRejected(options.SessionID)
		buildContext := normalizedContext
		if disablePreferredStrictTools {
			if downgraded, changed := downgradePreferredStrictAnthropicTools(normalizedContext); changed {
				buildContext = downgraded
			}
		}
		hasPreferredStrictTools := !disablePreferredStrictTools && hasPreferredStrictAnthropicTools(model, buildContext)

		clientOpts := anthropicClientOptions{
			APIKey:           options.APIKey,
			Headers:          options.Headers,
			SessionID:        cacheSessionID,
			Identity:         options.Identity,
			FederationBearer: federationBearer,
		}
		if model.Provider == "github-copilot" {
			// Copilot's per-request headers come from the transcript:
			// X-Initiator marks agent-initiated follow-ups and the vision
			// flag is set when images are present (upstream
			// api/anthropic-messages.ts createClient).
			clientOpts.DynamicHeaders = BuildCopilotDynamicHeaders(
				normalizedContext.Messages, HasCopilotVisionInput(normalizedContext.Messages))
		}

		// Each request gets a fresh body so a strict-tool fallback can retry once.
		sendRequest := func(params json.RawMessage) (*http.Response, error) {
			return RetryProviderRequest(ctx, func() (*http.Response, error) {
				req, berr := BuildAnthropicRequest(ctx, model, params, clientOpts)
				if berr != nil {
					return nil, berr
				}
				hresp, rerr := DoProviderRequestWithSDKTimeoutAndIdle(req, options.TimeoutMs, options.HTTPIdleTimeoutMs)
				if rerr != nil {
					return nil, rerr
				}
				if hresp.StatusCode < 200 || hresp.StatusCode >= 300 {
					body, _ := io.ReadAll(io.LimitReader(hresp.Body, 1<<20))
					_ = hresp.Body.Close()
					return nil, &ProviderError{
						Status: hresp.StatusCode, Headers: hresp.Header,
						Message: anthropicAPIErrorMessage(hresp.StatusCode, body),
						Body:    string(body),
					}
				}
				return hresp, nil
			}, &ProviderRetryOptions{MaxRetries: options.MaxRetries, MaxRetryDelayMS: options.MaxRetryDelayMs,
				OnErrorResponse: errorResponseReporter(options.OnResponse, model)})
		}
		// buildAndSend builds one request for buildContext, applies the payload
		// hook, and sends it with its thread request when the session uses
		// threads.
		buildAndSend := func(buildContext TranscriptContext) (*http.Response, *anthropicPreparedThread, error) {
			params, err := buildAnthropicParams(model, buildContext, isOAuth, options, anthropicBuildFlags{
				messageThreads: threadSessionID != "",
			})
			if err != nil {
				return nil, nil, err
			}
			payload, err := applyPayload(params)
			if err != nil {
				return nil, nil, err
			}
			var thread *anthropicPreparedThread
			if threadSessionID != "" && (options.DisableContinuation == nil || !*options.DisableContinuation) {
				thread, err = prepareAnthropicThreadRequest(model, threadSessionID, payload)
				if err != nil {
					return nil, nil, err
				}
			}
			if thread == nil {
				response, err := sendRequest(payload)
				return response, nil, err
			}
			response, sent, err := sendAnthropicThreadRequest(ctx, thread, sendRequest, output)
			return response, sent, err
		}
		resp, thread, requestErr := buildAndSend(buildContext)
		if requestErr != nil && !disablePreferredStrictTools && ctxErr(ctx) == nil && hasPreferredStrictTools {
			if reason := anthropicStrictToolRejectionReason(requestErr); reason != "" {
				if fallbackContext, changed := downgradePreferredStrictAnthropicTools(normalizedContext); changed {
					disablePreferredStrictTools = true
					MarkStrictToolsRejected(options.SessionID)
					output.Diagnostics = append(output.Diagnostics, AssistantMessageDiagnostic{
						Type: "anthropic_strict_tools_fallback", Timestamp: time.Now().UnixMilli(),
						Error:   &DiagnosticErrorInfo{Message: requestErr.Error()},
						Details: json.RawMessage(`{"reason":"` + reason + `"}`),
					})
					resp, thread, requestErr = buildAndSend(fallbackContext)
					if requestErr == nil {
						hasPreferredStrictTools = false
					}
				}
			}
		}
		if requestErr != nil {
			fail(requestErr)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		reportResponse(options.OnResponse, resp, model)
		stream.Push(AssistantMessageEvent{Type: EventStart, Partial: output})

		// openBlocks maps an Anthropic block index to its open block; a stop
		// closes it and a later start on the same index replaces it.
		openBlocks := map[int]*anthropicStreamBlock{}
		openBlock := func(index int, block Content) {
			output.Content = append(output.Content, block)
			openBlocks[index] = &anthropicStreamBlock{block: block, contentIndex: len(output.Content) - 1}
		}
		usageModel := model
		var inputTransformations []anthropicInputTransformation

		applyUsage := func(u anthropicStreamUsage, overwrite bool) {
			if overwrite || u.InputTokens != nil {
				if u.InputTokens != nil {
					output.Usage.Input = *u.InputTokens
				}
			}
			if overwrite || u.OutputTokens != nil {
				if u.OutputTokens != nil {
					output.Usage.Output = *u.OutputTokens
				}
			}
			if u.CacheReadInputTokens != nil {
				output.Usage.CacheRead = *u.CacheReadInputTokens
			}
			if u.CacheCreationInputTokens != nil {
				output.Usage.CacheWrite = *u.CacheCreationInputTokens
			}
			// message_start defaults the 1h split to 0, so the field is always
			// present in the persisted message; message_delta only reports it
			// when the wire carries it (upstream's `|| 0` vs `!= null`).
			if overwrite {
				oneHour := int64(0)
				if u.CacheCreation != nil && u.CacheCreation.Ephemeral1hInputTokens != nil {
					oneHour = *u.CacheCreation.Ephemeral1hInputTokens
				}
				output.Usage.CacheWrite1h = &oneHour
			} else if u.CacheCreation != nil && u.CacheCreation.Ephemeral1hInputTokens != nil {
				v := *u.CacheCreation.Ephemeral1hInputTokens
				output.Usage.CacheWrite1h = &v
			}
			// message_delta usage carries these provider fields; message_start
			// usage only contributes the token counts and cache_creation split
			// (anthropic-messages.ts:866-876 vs :1010-1022).
			if !overwrite && u.OutputTokensDetails != nil && u.OutputTokensDetails.ThinkingTokens != nil {
				reasoning := *u.OutputTokensDetails.ThinkingTokens
				output.Usage.Reasoning = &reasoning
			}
			output.Usage.TotalTokens = jsnum.ToInt64(float64(output.Usage.Input) + float64(output.Usage.Output) + float64(output.Usage.CacheRead) + float64(output.Usage.CacheWrite))
			CalculateCost(usageModel, &output.Usage)
			if !overwrite && IsOpenRouterModel(model) {
				ApplyOpenRouterReportedCost(&output.Usage, u.OpenRouterUsageAccounting)
			}
		}

		iterErr := IterateAnthropicEvents(ctx, resp.Body, func(event anthropicStreamEvent) {
			if options.OnProviderStreamEvent != nil {
				options.OnProviderStreamEvent(event.Raw, model)
			}
			switch event.Type {
			case "message_start":
				output.ResponseID = &event.Message.ID
				if event.Message.InputTransformations != nil {
					inputTransformations = *event.Message.InputTransformations
				}
				responseModel := event.Message.Model
				if responseModel != model.ID {
					output.ResponseModel = &responseModel
					// Server-side fallback pricing when configured.
					if model.Compat != nil && model.Compat.AnthropicMessages != nil {
						for _, fallback := range model.Compat.AnthropicMessages.AllowedFallbackModels {
							if fallback.Provider == model.Provider && fallback.Model == responseModel {
								fallbackModel := *model
								fallbackModel.ID = responseModel
								fallbackModel.Cost = fallback.Cost
								usageModel = &fallbackModel
								break
							}
						}
					}
				}
				applyUsage(event.Message.Usage, true)
			case "content_block_start":
				cb := event.ContentBlock
				if cb.Type == "fallback" {
					if len(output.Content) > 0 {
						panic(errors.New("Anthropic performed an unsupported mid-output model fallback"))
					}
					return
				}
				switch cb.Type {
				case "text":
					openBlock(event.Index, TextContent{Text: cb.Text})
					stream.Push(AssistantMessageEvent{Type: EventTextStart, ContentIndex: len(output.Content) - 1, Partial: output})
				case "thinking":
					sig := cb.Signature
					openBlock(event.Index, ThinkingContent{Thinking: cb.Thinking, ThinkingSignature: &sig})
					stream.Push(AssistantMessageEvent{Type: EventThinkingStart, ContentIndex: len(output.Content) - 1, Partial: output})
				case "redacted_thinking":
					sig := cb.Data
					redacted := ThinkingContent{Thinking: redactedThinkingPlaceholder, ThinkingSignature: &sig, Redacted: true}
					openBlock(event.Index, redacted)
					stream.Push(AssistantMessageEvent{Type: EventThinkingStart, ContentIndex: len(output.Content) - 1, Partial: output})
				case "tool_use":
					name := cb.Name
					if claudeCodeToolNames {
						name = fromClaudeCodeName(name, currentTools)
					}
					input := cb.Input
					if len(input) == 0 || bytes.Equal(bytes.TrimSpace(input), []byte("null")) {
						input = json.RawMessage("{}")
					}
					call := ToolCall{ID: cb.ID, Name: name, Arguments: input}
					openBlock(event.Index, call)
					stream.Push(AssistantMessageEvent{Type: EventToolcallStart, ContentIndex: len(output.Content) - 1, Partial: output})
				}
			case "content_block_delta":
				open := openBlocks[event.Index]
				if open == nil {
					return
				}
				idx := open.contentIndex
				switch event.Delta.Type {
				case "text_delta":
					if tc, ok := open.block.(TextContent); ok {
						tc.Text = open.appendContent(tc.Text, event.Delta.Text)
						open.block = tc
						output.Content[idx] = tc
						stream.Push(AssistantMessageEvent{Type: EventTextDelta, ContentIndex: idx, Delta: event.Delta.Text, Partial: output})
					}
				case "thinking_delta":
					if tc, ok := open.block.(ThinkingContent); ok {
						tc.Thinking = open.appendContent(tc.Thinking, event.Delta.Thinking)
						open.block = tc
						output.Content[idx] = tc
						stream.Push(AssistantMessageEvent{Type: EventThinkingDelta, ContentIndex: idx, Delta: event.Delta.Thinking, Partial: output})
					}
				case "input_json_delta":
					if tc, ok := open.block.(ToolCall); ok {
						tc.Arguments = open.args.Append(event.Delta.PartialJSON)
						output.Content[idx] = tc
						stream.Push(AssistantMessageEvent{Type: EventToolcallDelta, ContentIndex: idx, Delta: event.Delta.PartialJSON, Partial: output}.withArguments(&open.args))
					}
				case "signature_delta":
					if tc, ok := open.block.(ThinkingContent); ok {
						sig := deref(tc.ThinkingSignature)
						if sig == "" {
							sig = event.Delta.Signature
						} else {
							sig += event.Delta.Signature
						}
						tc.ThinkingSignature = &sig
						open.block = tc
						output.Content[idx] = tc
					}
				}
			case "content_block_stop":
				open := openBlocks[event.Index]
				delete(openBlocks, event.Index)
				if open == nil {
					return
				}
				idx := open.contentIndex
				switch b := open.block.(type) {
				case TextContent:
					stream.Push(AssistantMessageEvent{Type: EventTextEnd, ContentIndex: idx, Content: b.Text, Partial: output})
				case ThinkingContent:
					stream.Push(AssistantMessageEvent{Type: EventThinkingEnd, ContentIndex: idx, Content: b.Thinking, Partial: output})
				case ToolCall:
					b.Arguments, b.ArgumentsError = open.args.Finish()
					open.args.Reset()
					open.block = b
					output.Content[idx] = b
					stream.Push(AssistantMessageEvent{Type: EventToolcallEnd, ContentIndex: idx, ToolCall: &b, Partial: output})
				}
			case "message_delta":
				if event.InputTransformations != nil {
					inputTransformations = *event.InputTransformations
				}
				if event.DeltaStop != nil && event.DeltaStop.StopReason != "" {
					raw := event.DeltaStop.StopReason
					output.RawStopReason = &raw
					mapped, errMsg, merr := MapAnthropicStopReason(raw, stopDetailsExplanation(event.DeltaStop))
					if merr != nil {
						panic(merr)
					}
					output.StopReason = mapped
					if errMsg != "" {
						output.ErrorMessage = &errMsg
					}
				}
				if event.Usage != nil {
					applyUsage(*event.Usage, false)
				} else {
					output.Usage.TotalTokens = jsnum.ToInt64(float64(output.Usage.Input) + float64(output.Usage.Output) + float64(output.Usage.CacheRead) + float64(output.Usage.CacheWrite))
					CalculateCost(usageModel, &output.Usage)
				}
			}
		})
		if iterErr != nil {
			fail(iterErr)
			return
		}

		if ctxErr(ctx) != nil {
			fail(errRequestAborted)
			return
		}
		if output.StopReason == StopPending {
			fail(errors.New("Anthropic stream ended without a stop reason"))
			return
		}
		if output.RawStopReason != nil && *output.RawStopReason == strictToolSchemaEnforcementFailed && hasPreferredStrictTools {
			// The reply is unusable and must be sent again (the error is
			// retryable). Its preferred strict tools go non-strict from now on,
			// so the next attempt cannot fail the same way (pi v1.11.0
			// 0f4cef67b anthropic-messages.ts).
			MarkStrictToolsRejected(options.SessionID)
			output.Diagnostics = append(output.Diagnostics, AssistantMessageDiagnostic{
				Type: "anthropic_strict_tools_fallback", Timestamp: time.Now().UnixMilli(),
				Details: json.RawMessage(`{"reason":"schema_enforcement_failed"}`),
			})
		}
		if output.StopReason == StopAborted || output.StopReason == StopError {
			msg := "An unknown error occurred"
			if output.ErrorMessage != nil {
				msg = *output.ErrorMessage
			}
			fail(errors.New(msg))
			return
		}
		if thread != nil {
			recordAnthropicThreadReply(model, thread, output, claudeCodeToolNames, compat.AllowEmptySignature)
		}
		if len(inputTransformations) > 0 {
			details := anthropicInputTransformationDetails(inputTransformations)
			AppendAssistantMessageDiagnostic(output, CreateAssistantMessageDiagnostic("anthropic_input_transformations", errorNil(), details))
		}

		finalizeBlocks()
		stream.Push(AssistantMessageEvent{Type: EventDone, Reason: output.StopReason, Message: output})
		stream.End(&output)
	}()

	return stream
}

func errorNil() error { return nil }

func stopDetailsExplanation(d *anthropicStreamStopDelta) string {
	if d == nil || d.StopDetails == nil {
		return ""
	}
	return d.StopDetails.Explanation
}

// parseStreamingArgs finalizes tool-call arguments from the scratch buffer
// (upstream parseStreamingJson), preserving object key order.
func parseStreamingArgs(args json.RawMessage) json.RawMessage {
	return parseStreamingJSONObject(string(args))
}

// ParseStreamingJSONText parses a partially streamed JSON object, repairing an
// incomplete tail; an empty or unparseable input yields {}. It keeps the preview
// rules the streaming adapters need, which are more tolerant than the reference's
// parseStreamingJson on malformed text (D487, pinned by
// TestParseStreamingJSONTextKeepsItsTolerance). Streaming previews use
// ToolCallArgumentsStream instead.
func ParseStreamingJSONText(text string) json.RawMessage {
	return parseStreamingJSONObject(text)
}

func hasPreferredStrictAnthropicTools(model *Model, context TranscriptContext) bool {
	if !GetAnthropicCompat(model).SupportsStrictTools {
		return false
	}
	isPreferredStrict := func(tool Tool) bool {
		config := tool.ConstrainedSampling.Config
		if !tool.ConstrainedSampling.Set || config == nil || config.Type != "json_schema" || config.Strict != "prefer" {
			return false
		}
		strict, unset, err := ResolveJSONSchemaStrictSampling(tool, true, AnthropicStrictUnsupportedKeyword)
		return err == nil && strict && !unset
	}
	if slices.ContainsFunc(GetCurrentTools(context.Messages), isPreferredStrict) {
		return true
	}
	for _, message := range context.Messages {
		if system, ok := message.(*SystemMessage); ok {
			if slices.ContainsFunc(system.ToolsAdded, isPreferredStrict) {
				return true
			}
		}
	}
	return false
}

func downgradePreferredStrictAnthropicTools(context TranscriptContext) (TranscriptContext, bool) {
	fallback := context
	fallback.Messages = append([]Message(nil), context.Messages...)
	changed := false
	for index, message := range fallback.Messages {
		system, ok := message.(*SystemMessage)
		if !ok {
			continue
		}
		copyMessage := *system
		copyMessage.ToolsAdded = append([]Tool(nil), system.ToolsAdded...)
		for toolIndex := range copyMessage.ToolsAdded {
			tool := &copyMessage.ToolsAdded[toolIndex]
			config := tool.ConstrainedSampling.Config
			if tool.ConstrainedSampling.Set && config != nil && config.Type == "json_schema" && config.Strict == "prefer" {
				tool.ConstrainedSampling = FalseValue
				changed = true
			}
		}
		fallback.Messages[index] = &copyMessage
	}
	return fallback, changed
}

// anthropicStrictToolRejectionReason reports why Anthropic's pre-stream 400
// rejected the request's strict tools, or "" for any other error (pi v1.11.0
// 0f4cef67b anthropic-messages.ts).
func anthropicStrictToolRejectionReason(err error) string {
	var providerErr *ProviderError
	if !errors.As(err, &providerErr) || providerErr.Status != http.StatusBadRequest {
		return ""
	}
	var envelope struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(providerErr.Body), &envelope) != nil || envelope.Error.Type != "invalid_request_error" {
		return ""
	}
	return strictToolRejectionReason(envelope.Error.Message)
}

// StreamAnthropicSimple maps simple reasoning levels onto the anthropic
// options (port of streamSimple).
func StreamAnthropicSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	return streamAnthropicSimpleWith(model, context, AnthropicMessagesSettings{}, options)
}

// AnthropicMessagesSettings apply to every request of AnthropicMessagesStreams;
// a request's own options win (upstream AnthropicMessagesSettings).
type AnthropicMessagesSettings struct {
	// ClaudeCodeToolNames: see AnthropicOptions.ClaudeCodeToolNames.
	ClaudeCodeToolNames *bool
}

// AnthropicMessagesStreams is the anthropic-messages API with settings applied
// to every request; a request's own options win (upstream
// anthropicMessagesStreams). It is the provider-level form of
// AnthropicOptions.ClaudeCodeToolNames.
func AnthropicMessagesStreams(settings AnthropicMessagesSettings) ProviderStreams {
	return funcStreams{
		stream: func(model *Model, context TranscriptContext, options *StreamOptions) *AssistantMessageEventStream {
			return StreamAnthropic(model, context, &AnthropicOptions{
				StreamOptions:       derefStreamOptionsValue(options),
				ClaudeCodeToolNames: settings.ClaudeCodeToolNames,
			})
		},
		streamSimple: func(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
			return streamAnthropicSimpleWith(model, context, settings, options)
		},
	}
}

// streamAnthropicSimpleWith is StreamAnthropicSimple with provider settings
// applied under the request's own options (upstream streamSimpleWith).
func streamAnthropicSimpleWith(model *Model, context TranscriptContext, settings AnthropicMessagesSettings, options *SimpleStreamOptions) *AssistantMessageEventStream {
	if options == nil {
		options = &SimpleStreamOptions{}
	}
	// streamSimple treats workflow-identity federation as resolved auth, just
	// like stream (anthropic-messages.ts:1121-1124).
	hasAuth := hasRequestAuth(options.APIKey, options.Headers) || hasAnthropicFederation(model, options.Env)
	if !hasAuth {
		stream := NewAssistantMessageEventStream()
		go func() {
			endStreamWithError(stream, model, noAPIKeyMessage(model.Provider))
		}()
		return stream
	}

	base := AnthropicOptions{
		StreamOptions:       withSimpleMaxTokens(model, context, options.StreamOptions),
		ClaudeCodeToolNames: settings.ClaudeCodeToolNames,
	}
	if options.ToolChoice != nil {
		base.ToolChoice = mustMarshalJSON(*options.ToolChoice)
	}
	if options.Reasoning == "" {
		off := false
		base.ThinkingEnabled = &off
		return StreamAnthropic(model, context, &base)
	}

	// Adaptive thinking models take an effort level; older models take a
	// budget.
	forcedAdaptive := model.Compat != nil && model.Compat.AnthropicMessages != nil &&
		model.Compat.AnthropicMessages.ForceAdaptiveThinking != nil && *model.Compat.AnthropicMessages.ForceAdaptiveThinking
	if forcedAdaptive {
		effort := mapThinkingLevelToEffort(model, options.Reasoning)
		base.ThinkingEnabled = new(true)
		base.Effort = effort
		base.effortSet = true
		return StreamAnthropic(model, context, &base)
	}

	baseMaxTokens := base.MaxTokens
	maxTokens, thinkingBudget := AdjustMaxTokensForThinking(baseMaxTokens, int(model.MaxTokens), options.Reasoning, options.ThinkingBudgets)
	clamped := ClampMaxTokensToContext(model, context, maxTokens)
	base.MaxTokens = &clamped
	base.ThinkingEnabled = new(true)
	budget := min(thinkingBudget, max(0, clamped-MinAnswerTokens))
	base.ThinkingBudgetTokens = &budget
	return StreamAnthropic(model, context, &base)
}

// mapThinkingLevelToEffort maps a pi thinking level to an Anthropic effort.
//
// A mapped value is returned whenever it is a string, including the empty
// string: the reference tests `typeof mapped === "string"`, not truthiness, so
// a models.json entry like "thinkingLevelMap": {"high": ""} sends an empty
// effort rather than falling back to the level's default (D617).
func mapThinkingLevelToEffort(model *Model, level ThinkingLevel) AnthropicEffort {
	if level != "" {
		if mapped, ok := model.ThinkingLevelMap[level]; ok && mapped != nil {
			return *mapped
		}
	}
	switch level {
	case ThinkMinimal, ThinkLow:
		return AnthropicEffortLow
	case ThinkMedium:
		return AnthropicEffortMedium
	case ThinkHigh:
		return AnthropicEffortHigh
	default:
		return AnthropicEffortHigh
	}
}

// federationCaches caches exchanged tokens per federation config, so a
// sequence of requests reuses one exchange (the SDK reuses one client for the
// same reason).
var federationCaches sync.Map

// hasAnthropicFederation reports whether getAnthropicFederation would yield a
// config: the anthropic provider without resolved auth, with the three required
// environment variables present.
func hasAnthropicFederation(model *Model, env ProviderEnv) bool {
	if model == nil || model.Provider != "anthropic" {
		return false
	}
	_, present := ResolveFederationConfig(env)
	return present
}

// anthropicFederationBearer exchanges a workload identity token when the model
// is Anthropic and no key or auth header was resolved. The token is cached per
// configuration.
func anthropicFederationBearer(ctx context.Context, model *Model, env ProviderEnv) (string, bool, error) {
	if model.Provider != "anthropic" {
		return "", false, nil
	}
	config, present := ResolveFederationConfig(env)
	if !present {
		return "", false, nil
	}
	config.BaseURL = strings.TrimSuffix(model.BaseURL, "/")
	key := strings.Join([]string{
		config.FederationRuleID, config.OrganizationID, config.IdentityTokenFile,
		config.ServiceAccountID, config.WorkspaceID, config.BaseURL,
	}, "\x00")
	value, _ := federationCaches.LoadOrStore(key, NewFederationTokenCache(*config))
	token, err := value.(*FederationTokenCache).Token(ctx)
	if err != nil {
		return "", false, err
	}
	return token, true, nil
}

// hasRequestAuth reports whether a request carries an API key or a non-blank
// authorization, x-api-key or cf-aig-authorization header (port of
// anthropic-messages.ts hasRequestAuth/hasHeader).
func hasRequestAuth(apiKey string, headers ProviderHeaders) bool {
	if apiKey != "" {
		return true
	}
	for name, value := range headers {
		// String.prototype.toLowerCase, not strings.ToLower: U+0130 becomes
		// "i"+U+0307 upstream and cannot match "authorization" (D761).
		switch JSLower(name) {
		case "authorization", "x-api-key", "cf-aig-authorization":
			if value != nil && JSTrim(*value) != "" {
				return true
			}
		}
	}
	return false
}

// anthropicInputTransformationDetails renders the diagnostic's entries the way
// anthropic-messages.ts:1044-1048 does: each of type/path/reason is written in
// that order, only when it is neither absent nor null, and an empty string is
// kept (`??` drops only null/undefined). A pointer field is nil for both absent
// and null. The members are assembled as text because a Go map would marshal
// them alphabetically (D770, D771).
func anthropicInputTransformationDetails(list []anthropicInputTransformation) json.RawMessage {
	entries := make([]string, 0, len(list))
	for _, transformation := range list {
		var builder strings.Builder
		builder.WriteByte('{')
		written := 0
		writeMember := func(name, value string) {
			encoded, err := MarshalJSON(value)
			if err != nil {
				return
			}
			if written > 0 {
				builder.WriteByte(',')
			}
			builder.WriteString(`"` + name + `":`)
			builder.Write(encoded)
			written++
		}
		if transformation.Type != nil {
			writeMember("type", *transformation.Type)
		}
		if transformation.Path != nil {
			writeMember("path", *transformation.Path)
		}
		if transformation.Reason != nil {
			writeMember("reason", *transformation.Reason)
		}
		builder.WriteByte('}')
		entries = append(entries, builder.String())
	}
	return json.RawMessage(`{"transformations":[` + strings.Join(entries, ",") + `]}`)
}
