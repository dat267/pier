package agent

// Port of packages/agent/src/proxy.ts: a stream function that routes model
// calls through a server which owns provider auth. The server strips the
// partial field from delta events to save bandwidth; the client rebuilds the
// assistant message from the events.

import (
	"bufio"
	"bytes"
	contextpkg "context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
)

// ProxyStreamOptions configure StreamProxy (upstream ProxyStreamOptions). The
// embedded options carry the serializable request fields; local-only fields
// (Ctx, APIKey, ...) stay on the client.
type ProxyStreamOptions struct {
	ai.SimpleStreamOptions
	// AuthToken is the bearer token for the proxy server.
	AuthToken string
	// ProxyURL is the proxy server's base URL (e.g. "https://genai.example.com").
	ProxyURL string
}

// proxyRequestOptions is the serialized subset upstream sends. Every member is
// omitempty because Go's zero value stands in for the reference's `undefined`
// here: buildProxyRequestOptions names each field unconditionally, and
// JSON.stringify then drops the ones that are `undefined`. The four string
// members are typed unions upstream (ThinkingLevel, CacheRetention, Transport)
// or a session id the agent always sets, and none of them admits "", so an
// empty Go string is "absent", never an empty member (see the probe in D643).
type proxyRequestOptions struct {
	Temperature         *float64                    `json:"temperature,omitempty"`
	SamplingParams      *proxySamplingParams        `json:"samplingParams,omitempty"`
	MaxTokens           *int                        `json:"maxTokens,omitempty"`
	Reasoning           string                      `json:"reasoning,omitempty"`
	CacheRetention      string                      `json:"cacheRetention,omitempty"`
	SessionID           string                      `json:"sessionId,omitempty"`
	DisableContinuation *bool                       `json:"disableContinuation,omitempty"` // a replay must keep the thread; false is explicit
	Headers             *ai.ProviderHeaders         `json:"headers,omitempty"`
	Metadata            *map[string]json.RawMessage `json:"metadata,omitempty"`
	Transport           string                      `json:"transport,omitempty"`
	ThinkingBudgets     *ai.ThinkingBudgets         `json:"thinkingBudgets,omitempty"`
	MaxRetryDelayMS     *int                        `json:"maxRetryDelayMs,omitempty"`
}

// proxySamplingParams marshals the samplingParams object in JavaScript
// insertion order, using the order StreamOptions.SamplingParamsOrder records,
// with sorted keys for any remaining map entries.
type proxySamplingParams struct {
	values map[string]json.RawMessage
	order  []string
}

func (p proxySamplingParams) MarshalJSON() ([]byte, error) {
	keys := make([]string, 0, len(p.values))
	seen := make(map[string]bool, len(p.values))
	for _, key := range p.order {
		if _, ok := p.values[key]; ok && !seen[key] {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	remaining := make([]string, 0, len(p.values)-len(seen))
	for key := range p.values {
		if !seen[key] {
			remaining = append(remaining, key)
		}
	}
	slices.Sort(remaining)
	keys = append(keys, remaining...)
	var buffer bytes.Buffer
	buffer.WriteByte('{')
	for index, key := range keys {
		if index > 0 {
			buffer.WriteByte(',')
		}
		encodedKey, err := ai.MarshalJSON(key)
		if err != nil {
			return nil, err
		}
		buffer.Write(encodedKey)
		buffer.WriteByte(':')
		buffer.Write(p.values[key])
	}
	buffer.WriteByte('}')
	return buffer.Bytes(), nil
}

type proxyRequestContext struct {
	Messages []json.RawMessage `json:"messages"`
}

type proxyRequest struct {
	Model   json.RawMessage     `json:"model"`
	Context proxyRequestContext `json:"context"`
	Options proxyRequestOptions `json:"options"`
}

// proxyWireEvent is one server event, with the partial field stripped.
type proxyWireEvent struct {
	Type                  string              `json:"type"`
	ContentIndex          int                 `json:"contentIndex"`
	Delta                 string              `json:"delta"`
	ContentSignature      *string             `json:"contentSignature"`
	ID                    string              `json:"id"`
	ToolName              string              `json:"toolName"`
	ToolCall              *proxyToolCallPatch `json:"toolCall"`
	Reason                string              `json:"reason"`
	Usage                 *ai.Usage           `json:"usage"`
	ProviderThinkingLevel *string             `json:"providerThinkingLevel"`
	ErrorMessage          *string             `json:"errorMessage"`
}

// proxyToolCallPatch is the `toolCall` field of a toolcall_end event, held
// field by field because upstream merges it into the accumulated call with
// `Object.assign(content, proxyEvent.toolCall)` and an omitted field must keep
// the accumulated value.
type proxyToolCallPatch struct {
	ID               *string          `json:"id"`
	Name             *string          `json:"name"`
	Arguments        *json.RawMessage `json:"arguments"`
	ThoughtSignature *string          `json:"thoughtSignature"`
	Namespace        *string          `json:"namespace"`
	ArgumentsError   *string          `json:"argumentsError"`
}

// mergeToolCall ports `Object.assign(content, proxyEvent.toolCall)`: a field
// the payload carries replaces the accumulated one, and a field it omits keeps
// it. An explicit JSON `null` for an optional pointer field is indistinguishable
// from an omitted one here, so it keeps the accumulated value instead of
// clearing it; no server sends one.
func (p *proxyToolCallPatch) mergeToolCall(call ai.ToolCall) ai.ToolCall {
	if p.ID != nil {
		call.ID = *p.ID
	}
	if p.Name != nil {
		call.Name = *p.Name
	}
	if p.Arguments != nil {
		call.Arguments = *p.Arguments
	}
	if p.ThoughtSignature != nil {
		call.ThoughtSignature = p.ThoughtSignature
	}
	if p.Namespace != nil {
		call.Namespace = p.Namespace
	}
	if p.ArgumentsError != nil {
		call.ArgumentsError = *p.ArgumentsError
	}
	return call
}

func proxyRequestOptionsOf(options ProxyStreamOptions) proxyRequestOptions {
	stream := options.StreamOptions
	out := proxyRequestOptions{
		Temperature:         stream.Temperature,
		MaxTokens:           stream.MaxTokens,
		Reasoning:           options.Reasoning,
		CacheRetention:      stream.CacheRetention,
		SessionID:           stream.SessionID,
		DisableContinuation: stream.DisableContinuation,
		Transport:           stream.Transport,
		ThinkingBudgets:     options.ThinkingBudgets,
		MaxRetryDelayMS:     stream.MaxRetryDelayMs,
	}
	// Pointers keep a defined empty object distinct from an absent member:
	// upstream's object literal sends {} and only JSON.stringify drops undefined.
	if stream.SamplingParams != nil {
		out.SamplingParams = &proxySamplingParams{values: stream.SamplingParams, order: stream.SamplingParamsOrder}
	}
	if stream.Headers != nil {
		out.Headers = &stream.Headers
	}
	if stream.Metadata != nil {
		out.Metadata = &stream.Metadata
	}
	return out
}

func buildProxyRequest(model *ai.Model, context ai.TranscriptContext, options ProxyStreamOptions) ([]byte, error) {
	modelJSON, err := ai.MarshalJSON(model)
	if err != nil {
		return nil, err
	}
	messages, err := ai.MarshalMessages(context.Messages)
	if err != nil {
		return nil, err
	}
	return ai.MarshalJSON(proxyRequest{
		Model:   modelJSON,
		Context: proxyRequestContext{Messages: messages},
		Options: proxyRequestOptionsOf(options),
	})
}

// StreamProxy streams through a server instead of calling providers directly
// (upstream streamProxy). Use it as the StreamFn of an Agent that must route
// through a proxy.
func StreamProxy(model *ai.Model, context ai.TranscriptContext, options ProxyStreamOptions) *ai.AssistantMessageEventStream {
	stream := ai.NewAssistantMessageEventStream()
	go func() {
		partial := &ai.AssistantMessage{
			Content: ai.ContentList{}, StopReason: ai.StopPending,
			API: model.API, Provider: model.Provider, Model: model.ID,
			Usage: ai.Usage{Cost: ai.UsageCost{}}, Timestamp: time.Now().UnixMilli(),
		}
		ctx := options.Ctx
		if ctx == nil {
			ctx = contextpkg.Background()
		}
		// eventScratch accumulates text, thinking, and tool-call deltas per content index.
		eventScratch := newProxyEventScratch()
		fail := func(reason ai.StopReason, message string) {
			partial.StopReason = reason
			partial.ErrorMessage = &message
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventError, Reason: reason, Error: partial})
			stream.End(nil)
		}

		body, err := buildProxyRequest(model, context, options)
		if err != nil {
			fail(ai.StopError, err.Error())
			return
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost,
			strings.TrimRight(options.ProxyURL, "/")+"/api/stream", bytes.NewReader(body))
		if err != nil {
			fail(ai.StopError, err.Error())
			return
		}
		request.Header.Set("Authorization", "Bearer "+options.AuthToken)
		request.Header.Set("Content-Type", "application/json")
		response, err := ai.DoProviderRequestWithIdleTimeout(request, options.TimeoutMs, options.HTTPIdleTimeoutMs)
		if err != nil {
			if ctx.Err() != nil {
				fail(ai.StopAborted, "Request aborted by user")
				return
			}
			fail(ai.StopError, err.Error())
			return
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			_, statusText, _ := strings.Cut(response.Status, " ")
			message := fmt.Sprintf("Proxy error: %d %s", response.StatusCode, statusText)
			if raw, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20)); readErr == nil {
				var errorData struct {
					Error string `json:"error"`
				}
				if json.Unmarshal(raw, &errorData) == nil && errorData.Error != "" {
					message = "Proxy error: " + errorData.Error
				}
			}
			reason := ai.StopError
			if ctx.Err() != nil {
				reason = ai.StopAborted
			}
			fail(reason, message)
			return
		}

		sawTerminal := false
		processLine := func(line string) error {
			if !strings.HasPrefix(line, "data: ") {
				return nil
			}
			// String.prototype.trim, not strings.TrimSpace: JS keeps U+0085 (so
			// JSON.parse rejects it) and strips U+FEFF (so a BOM-prefixed payload
			// parses). unicode.IsSpace disagrees on both (D718).
			data := ai.JSTrim(line[len("data: "):])
			if data == "" {
				return nil
			}
			wire, ok, err := decodeProxyWireEvent(data)
			if err != nil {
				// proxy.ts JSON.parses the line without a try, so a malformed
				// event fails the stream.
				return err
			}
			if !ok {
				return nil
			}
			event, err := processProxyEvent(wire, partial, eventScratch)
			if err != nil {
				return err
			}
			if event == nil {
				return nil
			}
			if event.Type == ai.EventDone || event.Type == ai.EventError {
				sawTerminal = true
			}
			stream.Push(*event)
			return nil
		}

		reader := bufio.NewReader(response.Body)
		for {
			line, readErr := reader.ReadString('\n')
			if len(line) > 0 {
				if ctx.Err() != nil {
					fail(ai.StopAborted, "Request aborted by user")
					return
				}
				if err := processLine(strings.TrimRight(strings.TrimRight(line, "\n"), "\r")); err != nil {
					fail(ai.StopError, err.Error())
					return
				}
			}
			if readErr != nil {
				if ctx.Err() != nil {
					fail(ai.StopAborted, "Request aborted by user")
					return
				}
				if readErr != io.EOF {
					fail(ai.StopError, readErr.Error())
					return
				}
				break
			}
		}
		if ctx.Err() != nil {
			fail(ai.StopAborted, "Request aborted by user")
			return
		}
		if !sawTerminal {
			// A clean EOF without a done/error event means the server dropped the
			// response mid-stream; surface it instead of leaving consumers waiting.
			fail(ai.StopError, "Connection closed by proxy server before the response completed")
			return
		}
		stream.End(nil)
	}()
	return stream
}

// decodeProxyWireEvent matches the reference's switch on the parsed JSON value's
// dynamic type. JSON null throws while reading .type; a primitive, array, or
// object whose type is not a known string takes the default branch and is
// ignored without decoding its other fields.
func decodeProxyWireEvent(data string) (*proxyWireEvent, bool, error) {
	var raw json.RawMessage
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return nil, false, err
	}
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, false, errors.New("Cannot read properties of null (reading 'type')")
	}
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false, nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &members); err != nil {
		return nil, false, err
	}
	typeRaw, ok := members["type"]
	if !ok {
		return nil, false, nil
	}
	var eventType string
	if err := json.Unmarshal(typeRaw, &eventType); err != nil {
		return nil, false, nil
	}
	switch eventType {
	case "start", "text_start", "text_delta", "text_end",
		"thinking_start", "thinking_delta", "thinking_end",
		"toolcall_start", "toolcall_delta", "toolcall_end", "done", "error":
	default:
		return nil, false, nil
	}
	wire := proxyWireEvent{Type: eventType}
	// processProxyEvent reads only the members of the branch it takes, so a
	// wrong-typed unrelated member must not fail the event.
	decode := func(name string, target any) error {
		raw, ok := members[name]
		if !ok {
			return nil
		}
		return json.Unmarshal(raw, target)
	}
	var decodeErr error
	switch eventType {
	case "start":
	case "text_start", "thinking_start", "toolcall_start":
		decodeErr = decode("contentIndex", &wire.ContentIndex)
		if decodeErr == nil && eventType == "toolcall_start" {
			if err := decode("id", &wire.ID); err != nil {
				decodeErr = err
			} else if err := decode("toolName", &wire.ToolName); err != nil {
				decodeErr = err
			}
		}
	case "text_delta", "thinking_delta", "toolcall_delta":
		if decodeErr = decode("contentIndex", &wire.ContentIndex); decodeErr == nil {
			decodeErr = decode("delta", &wire.Delta)
		}
	case "text_end", "thinking_end":
		if decodeErr = decode("contentIndex", &wire.ContentIndex); decodeErr == nil {
			decodeErr = decode("contentSignature", &wire.ContentSignature)
		}
	case "toolcall_end":
		if decodeErr = decode("contentIndex", &wire.ContentIndex); decodeErr == nil {
			decodeErr = decode("toolCall", &wire.ToolCall)
		}
	case "done":
		if decodeErr = decode("reason", &wire.Reason); decodeErr == nil {
			if decodeErr = decode("usage", &wire.Usage); decodeErr == nil {
				decodeErr = decode("providerThinkingLevel", &wire.ProviderThinkingLevel)
			}
		}
	case "error":
		if decodeErr = decode("reason", &wire.Reason); decodeErr == nil {
			if decodeErr = decode("errorMessage", &wire.ErrorMessage); decodeErr == nil {
				if decodeErr = decode("usage", &wire.Usage); decodeErr == nil {
					decodeErr = decode("providerThinkingLevel", &wire.ProviderThinkingLevel)
				}
			}
		}
	}
	if decodeErr != nil {
		return nil, false, decodeErr
	}
	return &wire, true, nil
}

// proxyEventScratch accumulates each content block without copying its full
// prefix on every text or thinking delta. Tool-call bytes feed the shared
// incremental arguments parser (upstream proxy.ts ToolCallArgumentsStream,
// D353); the final ToolCall comes from the server unchanged.
type proxyEventScratch struct {
	text     map[int]*strings.Builder
	thinking map[int]*strings.Builder
	toolCall map[int]*ai.ToolCallArgumentsStream
}

func newProxyEventScratch() *proxyEventScratch {
	return &proxyEventScratch{toolCall: make(map[int]*ai.ToolCallArgumentsStream)}
}

// startBuilder gives the content block at index a fresh builder in builders.
func startBuilder(builders *map[int]*strings.Builder, index int) {
	if *builders == nil {
		*builders = make(map[int]*strings.Builder)
	}
	(*builders)[index] = &strings.Builder{}
}

// maxProxyContentBlocks bounds the content block index a proxy server event may
// address. The reference stores an event's index as a sparse JavaScript array
// entry, so an out-of-range index costs one slot; Go's grow() materializes every
// slot in between, and the server is untrusted (it can be a remote endpoint), so
// one event must not be able to size the partial message. A real answer holds a
// few dozen blocks (text, thinking, tool calls); this leaves three orders of
// magnitude of room and still bounds the allocation.
const maxProxyContentBlocks = 4096

// processProxyEvent applies one server event to the partial message and returns
// the client event to push (upstream processProxyEvent).
func processProxyEvent(wire *proxyWireEvent, partial *ai.AssistantMessage, scratch *proxyEventScratch) (*ai.AssistantMessageEvent, error) {
	// D252: JS arrays accept negative properties, which JSON.stringify drops.
	// Go slices cannot represent them; reject malformed indexed events rather
	// than letting an untrusted proxy response panic the streaming goroutine.
	switch wire.Type {
	case "text_start", "text_delta", "text_end", "thinking_start", "thinking_delta", "thinking_end", "toolcall_start", "toolcall_delta", "toolcall_end":
		if wire.ContentIndex < 0 {
			return nil, fmt.Errorf("Received %s with negative content index %d", wire.Type, wire.ContentIndex)
		}
		if wire.ContentIndex >= maxProxyContentBlocks {
			return nil, fmt.Errorf("Received %s with content index %d past the %d-block limit", wire.Type, wire.ContentIndex, maxProxyContentBlocks)
		}
	}
	grow := func() {
		for len(partial.Content) <= wire.ContentIndex {
			partial.Content = append(partial.Content, nil)
		}
	}
	contentAt := func() ai.Content {
		grow()
		return partial.Content[wire.ContentIndex]
	}
	switch wire.Type {
	case "start":
		return &ai.AssistantMessageEvent{Type: ai.EventStart, Partial: partial}, nil

	case "text_start":
		grow()
		partial.Content[wire.ContentIndex] = ai.TextContent{}
		startBuilder(&scratch.text, wire.ContentIndex)
		return &ai.AssistantMessageEvent{Type: ai.EventTextStart, ContentIndex: wire.ContentIndex, Partial: partial}, nil

	case "text_delta":
		content, ok := contentAt().(ai.TextContent)
		builder := scratch.text[wire.ContentIndex]
		if !ok {
			return nil, errors.New("Received text_delta for non-text content")
		}
		if builder == nil {
			return nil, nil
		}
		_, _ = builder.WriteString(wire.Delta)
		content.Text = builder.String()
		partial.Content[wire.ContentIndex] = content
		return &ai.AssistantMessageEvent{Type: ai.EventTextDelta, ContentIndex: wire.ContentIndex, Delta: wire.Delta, Partial: partial}, nil

	case "text_end":
		content, ok := contentAt().(ai.TextContent)
		if !ok {
			return nil, errors.New("Received text_end for non-text content")
		}
		content.TextSignature = wire.ContentSignature
		partial.Content[wire.ContentIndex] = content
		return &ai.AssistantMessageEvent{Type: ai.EventTextEnd, ContentIndex: wire.ContentIndex, Content: content.Text, Partial: partial}, nil

	case "thinking_start":
		grow()
		partial.Content[wire.ContentIndex] = ai.ThinkingContent{}
		startBuilder(&scratch.thinking, wire.ContentIndex)
		return &ai.AssistantMessageEvent{Type: ai.EventThinkingStart, ContentIndex: wire.ContentIndex, Partial: partial}, nil

	case "thinking_delta":
		content, ok := contentAt().(ai.ThinkingContent)
		builder := scratch.thinking[wire.ContentIndex]
		if !ok {
			return nil, errors.New("Received thinking_delta for non-thinking content")
		}
		if builder == nil {
			return nil, nil
		}
		_, _ = builder.WriteString(wire.Delta)
		content.Thinking = builder.String()
		partial.Content[wire.ContentIndex] = content
		return &ai.AssistantMessageEvent{Type: ai.EventThinkingDelta, ContentIndex: wire.ContentIndex, Delta: wire.Delta, Partial: partial}, nil

	case "thinking_end":
		content, ok := contentAt().(ai.ThinkingContent)
		if !ok {
			return nil, errors.New("Received thinking_end for non-thinking content")
		}
		content.ThinkingSignature = wire.ContentSignature
		partial.Content[wire.ContentIndex] = content
		return &ai.AssistantMessageEvent{Type: ai.EventThinkingEnd, ContentIndex: wire.ContentIndex, Content: content.Thinking, Partial: partial}, nil

	case "toolcall_start":
		grow()
		partial.Content[wire.ContentIndex] = ai.ToolCall{ID: wire.ID, Name: wire.ToolName, Arguments: json.RawMessage("{}")}
		scratch.toolCall[wire.ContentIndex] = &ai.ToolCallArgumentsStream{}
		return &ai.AssistantMessageEvent{Type: ai.EventToolcallStart, ContentIndex: wire.ContentIndex, Partial: partial}, nil

	case "toolcall_delta":
		content, ok := contentAt().(ai.ToolCall)
		args := scratch.toolCall[wire.ContentIndex]
		if !ok || args == nil {
			return nil, errors.New("Received toolcall_delta for non-toolCall content")
		}
		content.Arguments = args.Append(wire.Delta)
		partial.Content[wire.ContentIndex] = content
		event := &ai.AssistantMessageEvent{Type: ai.EventToolcallDelta, ContentIndex: wire.ContentIndex, Delta: wire.Delta, Partial: partial}
		args.Tag(event)
		return event, nil

	case "toolcall_end":
		content, ok := contentAt().(ai.ToolCall)
		if !ok {
			return nil, nil
		}
		// The reference assigns only an optional payload; an absent one still
		// ends the accumulated tool call.
		if wire.ToolCall != nil {
			content = wire.ToolCall.mergeToolCall(content)
			partial.Content[wire.ContentIndex] = content
		}
		delete(scratch.toolCall, wire.ContentIndex)
		return &ai.AssistantMessageEvent{Type: ai.EventToolcallEnd, ContentIndex: wire.ContentIndex, ToolCall: &content, Partial: partial}, nil

	case "done":
		partial.StopReason = wire.Reason
		if wire.Usage != nil {
			partial.Usage = *wire.Usage
		}
		if wire.ProviderThinkingLevel != nil {
			partial.ProviderThinkingLevel = wire.ProviderThinkingLevel
		}
		return &ai.AssistantMessageEvent{Type: ai.EventDone, Reason: wire.Reason, Message: partial}, nil

	case "error":
		partial.StopReason = wire.Reason
		partial.ErrorMessage = wire.ErrorMessage
		if wire.Usage != nil {
			partial.Usage = *wire.Usage
		}
		if wire.ProviderThinkingLevel != nil {
			partial.ProviderThinkingLevel = wire.ProviderThinkingLevel
		}
		return &ai.AssistantMessageEvent{Type: ai.EventError, Reason: wire.Reason, Error: partial}, nil
	}
	return nil, nil
}
