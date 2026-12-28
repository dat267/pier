package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tests for api/pi-messages.ts.

func piMessagesModel(baseURL string) *Model {
	return &Model{
		ID: "balanced", API: APIPiMessages, Provider: "radius",
		BaseURL: baseURL, ContextWindow: 200000, MaxTokens: 8192,
	}
}

// chunkedReader yields data at most chunkSize bytes per Read, splitting
// stream frames across reads.
type chunkedReader struct {
	data      []byte
	chunkSize int
}

func (r *chunkedReader) Read(dst []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := min(len(dst), len(r.data), r.chunkSize)
	copy(dst, r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

// pi v1.10.0 23b38e60d, utils/sse.ts:43-53: the SSE decoder treats a lone CR
// as a line break and a blank CR line as the event boundary.
func TestReadPiMessagesCROnlyLineEndings(t *testing.T) {
	body := []byte("data: {\"type\":\"text_delta\",\"contentIndex\":0,\"delta\":\"one\"}\r\rdata: {\"type\":\"text_delta\",\"contentIndex\":0,\"delta\":\"two\"}\r\r")
	var deltas []string
	err := readPiMessagesEvents(context.Background(), &chunkedReader{data: body, chunkSize: 3}, func(event *PiMessagesEvent) bool {
		deltas = append(deltas, event.Delta)
		return true
	})
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	if !slices.Equal(deltas, []string{"one", "two"}) {
		t.Fatalf("deltas = %v, want [one two]", deltas)
	}
}

func TestReadPiMessagesCRLFBoundarySplitAcrossReads(t *testing.T) {
	body := []byte("data: {\"type\":\"text_delta\",\"delta\":\"one\"}\r\n\r\ndata: {\"type\":\"text_delta\",\"delta\":\"two\"}\r\n\r\n")
	var deltas []string
	err := readPiMessagesEvents(context.Background(), &chunkedReader{data: body, chunkSize: 1}, func(event *PiMessagesEvent) bool {
		deltas = append(deltas, event.Delta)
		return true
	})
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	if !slices.Equal(deltas, []string{"one", "two"}) {
		t.Fatalf("deltas = %v, want [one two]", deltas)
	}
}

func TestReadPiMessagesChunkedEventAllocationIsLinear(t *testing.T) {
	payload := []byte(strings.Repeat("x", 64*1024))
	reader := &chunkedReader{data: payload, chunkSize: 128}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := readPiMessagesEvents(context.Background(), reader, func(*PiMessagesEvent) bool { return true })
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("assembling a %d-byte unterminated event allocated %d bytes", len(payload), allocated)
	if allocated > uint64(len(payload))*8 {
		t.Fatalf("assembling a %d-byte event allocated %d bytes, want less than %d", len(payload), allocated, len(payload)*8)
	}
}

// pi v1.10.0 23b38e60d, api/pi-messages.ts:324-328: after JSON.parse, only a
// truthy parsed value is yielded, so JSON null, false, zero and the empty
// string are dropped without an event or error.
func TestParsePiMessagesEventDropsFalsyJSONValues(t *testing.T) {
	for _, payload := range []string{"null", "false", "0", "0.0", "-0", `""`} {
		t.Run(payload, func(t *testing.T) {
			event, err := parsePiMessagesEvent("data: " + payload)
			if err != nil {
				t.Fatalf("parse %s: unexpected error %v", payload, err)
			}
			if event != nil {
				t.Fatalf("parse %s = %+v, want no event", payload, event)
			}
		})
	}
}

func TestParsePiMessagesEvent(t *testing.T) {
	event, err := parsePiMessagesEvent("event: message\ndata: {\"type\":\"text_delta\",\"contentIndex\":0,\"delta\":\"hi\"}")
	if err != nil || event == nil || event.Type != "text_delta" || event.Delta != "hi" {
		t.Fatalf("event = %+v err = %v", event, err)
	}
	// The [DONE] sentinel yields no event.
	if event, err := parsePiMessagesEvent("data: [DONE]"); err != nil || event != nil {
		t.Fatalf("event = %+v err = %v", event, err)
	}
	// A block without data yields no event.
	if event, err := parsePiMessagesEvent("event: ping"); err != nil || event != nil {
		t.Fatalf("event = %+v err = %v", event, err)
	}
	// Invalid JSON is an error.
	if _, err := parsePiMessagesEvent("data: {oops"); err == nil {
		t.Fatal("invalid JSON must error")
	}
}

// Mirrors text_delta assembly in packages/ai/src/api/pi-messages.ts.
func TestPiMessagesTextDeltasAvoidPrefixCopies(t *testing.T) {
	const chunks = 512
	delta := strings.Repeat("x", 128)
	converter := newPiMessagesConverter(&Model{API: APIPiMessages})
	converter.convert(&PiMessagesEvent{Type: "text_start", ContentIndex: 0})

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range chunks {
		converter.convert(&PiMessagesEvent{Type: "text_delta", ContentIndex: 0, Delta: delta})
	}
	runtime.ReadMemStats(&after)

	want := strings.Repeat(delta, chunks)
	text, ok := converter.partial.Content[0].(TextContent)
	if !ok || text.Text != want {
		t.Fatalf("assembled text = %T length %d, want %d bytes", converter.partial.Content[0], len(text.Text), len(want))
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("assembling %d bytes of pi-messages text deltas allocated %d bytes", len(want), allocated)
	if allocated > uint64(len(want))*8 {
		t.Fatalf("assembling %d bytes allocated %d bytes, want less than %d", len(want), allocated, len(want)*8)
	}
}

func TestPiMessagesThinkingDeltasAvoidPrefixCopies(t *testing.T) {
	const chunks = 512
	delta := strings.Repeat("x", 128)
	converter := newPiMessagesConverter(&Model{API: APIPiMessages})
	converter.convert(&PiMessagesEvent{Type: "thinking_start", ContentIndex: 0})

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range chunks {
		converter.convert(&PiMessagesEvent{Type: "thinking_delta", ContentIndex: 0, Delta: delta})
	}
	runtime.ReadMemStats(&after)

	want := strings.Repeat(delta, chunks)
	thinking, ok := converter.partial.Content[0].(ThinkingContent)
	if !ok || thinking.Thinking != want {
		t.Fatalf("assembled thinking = %T length %d, want %d bytes", converter.partial.Content[0], len(thinking.Thinking), len(want))
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("assembling %d bytes of pi-messages thinking deltas allocated %d bytes", len(want), allocated)
	if allocated > uint64(len(want))*8 {
		t.Fatalf("assembling %d bytes allocated %d bytes, want less than %d", len(want), allocated, len(want)*8)
	}
}

func TestPiMessagesErrorBodyParsing(t *testing.T) {
	body := `{"error":{"message":"nope","code":"rate_limited","details":{"retry":1}}}`
	parsed := parsePiMessagesErrorBody(body)
	if parsed == nil {
		t.Fatal("error body must parse")
	}
	if _, ok := parsed["error"].(map[string]any); !ok {
		t.Fatalf("parsed = %#v", parsed)
	}
	// A body without an error object is not an error body.
	if parsePiMessagesErrorBody(`{"ok":true}`) != nil {
		t.Fatal("a body without error must not parse")
	}
	if parsePiMessagesErrorBody("not json") != nil {
		t.Fatal("invalid JSON must not parse")
	}
	if truncateDiagnosticString(strings.Repeat("x", 9000)) == strings.Repeat("x", 9000) {
		t.Fatal("long bodies must be truncated")
	}
}

// pi-messages.ts truncateDiagnosticString uses JavaScript String.length and slice.
func TestPiMessagesDiagnosticTruncationUsesUTF16Units(t *testing.T) {
	body := strings.Repeat("😀", 4097)
	got := truncateDiagnosticString(body)
	want := strings.Repeat("😀", 4096) + "…"
	if got != want {
		t.Fatalf("truncated body has %d UTF-16 units; want %d and a complete rune boundary", JSLength(got), JSLength(want))
	}
}

func TestStreamPiMessagesAssemblesEvents(t *testing.T) {
	var captured *http.Request
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		captured = request
		raw, _ := io.ReadAll(request.Body)
		_ = json.Unmarshal(raw, &payload)
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		events := []string{
			`{"type":"start"}`,
			`{"type":"text_start","contentIndex":0}`,
			`{"type":"text_delta","contentIndex":0,"delta":"Hel"}`,
			`{"type":"text_delta","contentIndex":0,"delta":"lo"}`,
			`{"type":"text_end","contentIndex":0,"content":"Hello","contentSignature":"sig-1"}`,
			`{"type":"thinking_start","contentIndex":1}`,
			`{"type":"thinking_delta","contentIndex":1,"delta":"think"}`,
			`{"type":"thinking_end","contentIndex":1,"content":"think","contentSignature":"tsig","redacted":true}`,
			`{"type":"toolcall_start","contentIndex":2,"id":"call-1","toolName":"read"}`,
			`{"type":"toolcall_delta","contentIndex":2,"delta":"{\"pa"}`,
			`{"type":"toolcall_delta","contentIndex":2,"delta":"th\":\"a\"}"}`,
			`{"type":"toolcall_end","contentIndex":2,"toolCall":{"type":"toolCall","id":"call-1","name":"read","arguments":{"path":"a"}}}`,
			`{"type":"done","reason":"toolUse","usage":{"input":10,"output":4,"cacheRead":1,"cacheWrite":0,"totalTokens":15,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"responseId":"resp-1","providerThinkingLevel":"high","rewrite":{"policyId":"p1","policyVersion":2,"changed":true,"tokenCountChange":-3,"messageCountChange":0,"systemPromptChanged":false}}`,
		}
		for _, event := range events {
			_, _ = writer.Write([]byte("data: " + event + "\n\n"))
		}
	}))
	defer server.Close()

	model := piMessagesModel(server.URL)
	var providerEventCount int
	stream := StreamPiMessages(model, helloUserContext(), &PiMessagesOptions{
		APIKey: "radius-token", SessionID: "session-1",
		OnProviderStreamEvent: func(data json.RawMessage, eventModel *Model) {
			if eventModel != model || !json.Valid(data) {
				t.Errorf("provider callback data/model = %s/%p", data, eventModel)
			}
			providerEventCount++
		},
		Reasoning:  ThinkHigh,
		ToolChoice: json.RawMessage(`"auto"`),
		Debug:      true,
	})
	message, err := stream.Result(context.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.StopReason != StopToolUse || message.API != APIPiMessages {
		t.Fatalf("message = %+v", message)
	}
	if providerEventCount != 13 {
		t.Fatalf("provider callback count = %d; want 13", providerEventCount)
	}
	if len(message.Content) != 3 {
		t.Fatalf("content = %+v", message.Content)
	}
	if text, ok := message.Content[0].(TextContent); !ok || text.Text != "Hello" ||
		text.TextSignature == nil || *text.TextSignature != "sig-1" {
		t.Fatalf("text = %+v", message.Content[0])
	}
	if thinking, ok := message.Content[1].(ThinkingContent); !ok || thinking.Thinking != "think" || !thinking.Redacted ||
		thinking.ThinkingSignature == nil || *thinking.ThinkingSignature != "tsig" {
		t.Fatalf("thinking = %+v", message.Content[1])
	}
	if call, ok := message.Content[2].(ToolCall); !ok || call.ID != "call-1" || call.Name != "read" ||
		string(call.Arguments) != `{"path":"a"}` {
		t.Fatalf("tool call = %+v", message.Content[2])
	}
	if message.Usage.Input != 10 || message.Usage.Output != 4 || message.Usage.CacheRead != 1 ||
		message.Usage.TotalTokens != 15 {
		t.Fatalf("usage = %+v", message.Usage)
	}
	if message.ResponseID == nil || *message.ResponseID != "resp-1" ||
		message.ProviderThinkingLevel == nil || *message.ProviderThinkingLevel != "high" {
		t.Fatalf("message = %+v", message)
	}
	// The rewrite impact is recorded as a diagnostic.
	if len(message.Diagnostics) != 1 || message.Diagnostics[0].Type != "pi_messages_rewrite" {
		t.Fatalf("diagnostics = %+v", message.Diagnostics)
	}

	// The request carries the protocol shape.
	if captured.Header.Get("authorization") != "Bearer radius-token" ||
		captured.Header.Get("accept") != "text/event-stream" ||
		captured.Header.Get("User-Agent") != FormatUserAgent(&ClientIdentity{ClientSet: true}) {
		t.Fatalf("headers = %v", captured.Header)
	}
	if !strings.HasSuffix(captured.URL.Path, "/messages") || captured.URL.Query().Get("debug") != "1" {
		t.Fatalf("url = %s", captured.URL.String())
	}
	if payload["model"] != "balanced" {
		t.Fatalf("payload = %#v", payload)
	}
	options, ok := payload["options"].(map[string]any)
	if !ok || options["reasoning"] != "high" || options["sessionId"] != "session-1" || options["toolChoice"] != "auto" {
		t.Fatalf("options = %#v", payload["options"])
	}
	contextValue, ok := payload["context"].(map[string]any)
	if !ok {
		t.Fatalf("context = %#v", payload["context"])
	}
	messages, _ := contextValue["messages"].([]any)
	if len(messages) != 1 {
		t.Fatalf("context = %#v", contextValue)
	}
}

// pi v1.10.0 23b38e60d, api/pi-messages.ts:189-196: contentIndex is validated
// at runtime with typeof number and Number.isInteger, and the error prints
// JSON.stringify(index): missing can be undefined, strings stay quoted and
// 1.0 is the integer 1.
func TestPiMessagesContentIndexRuntimeValidation(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		wantErr string
	}{
		{"missing index", `{"type":"text_start"}`, "Invalid contentIndex undefined in pi-messages text_start event"},
		{"string index", `{"type":"text_start","contentIndex":"0"}`, `Invalid contentIndex "0" in pi-messages text_start event`},
		{"fractional index", `{"type":"text_start","contentIndex":0.5}`, "Invalid contentIndex 0.5 in pi-messages text_start event"},
		{"null index", `{"type":"text_start","contentIndex":null}`, "Invalid contentIndex null in pi-messages text_start event"},
		{"integer float uses number formatting", `{"type":"text_start","contentIndex":1.0,"delta":""}`, ""},
		{"negative zero is index zero", `{"type":"text_start","contentIndex":-0}`, ""},
		{"index above int64 range", `{"type":"text_start","contentIndex":9223372036854775808}`, "Invalid contentIndex 9223372036854775808 in pi-messages text_start event"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Add one existing block so an index of 1 is a valid start position.
			event, err := parsePiMessagesEvent("data: " + tc.payload)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			converter := newPiMessagesConverter(&Model{API: APIPiMessages, Provider: "p", ID: "m"})
			if tc.name == "integer float uses number formatting" {
				// Seed one block so the parsed index 1 is a valid start position.
				converter.convert(&PiMessagesEvent{Type: "text_start", ContentIndex: 0})
			}
			converted, terminal := converter.convert(event)
			if tc.wantErr == "" {
				if terminal || converted.Type == EventError {
					t.Fatalf("valid index rejected: %+v", converted)
				}
				return
			}
			if !terminal || converted.Type != EventError || converted.Error == nil ||
				converted.Error.ErrorMessage == nil || *converted.Error.ErrorMessage != tc.wantErr {
				t.Fatalf("event = %+v, want error %q", converted, tc.wantErr)
			}
		})
	}
}

// pi v1.10.0 23b38e60d, api/pi-messages.ts:193-201 and 321-343: an invalid
// contentIndex throws out of the event converter and the outer catch builds a
// fresh error message with empty content and zero usage, discarding the
// accumulated partial.
func TestStreamPiMessagesInvalidContentIndexErrorIsFresh(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = writer.Write([]byte(
			"data: {\"type\":\"start\"}\n\n" +
				"data: {\"type\":\"text_start\",\"contentIndex\":0}\n\n" +
				"data: {\"type\":\"text_delta\",\"contentIndex\":0,\"delta\":\"hi\"}\n\n" +
				"data: {\"type\":\"text_delta\",\"contentIndex\":2,\"delta\":\"bad\"}\n\n"))
	}))
	defer server.Close()
	message, err := StreamPiMessages(piMessagesModel(server.URL), helloUserContext(), &PiMessagesOptions{APIKey: "k"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		*message.ErrorMessage != "Invalid contentIndex 2 in pi-messages text_delta event" {
		t.Fatalf("stop=%q error=%v", message.StopReason, message.ErrorMessage)
	}
	if len(message.Content) != 0 {
		t.Fatalf("error message content = %+v, want empty", message.Content)
	}
	if message.Usage.Input != 0 || message.Usage.Output != 0 {
		t.Fatalf("error message usage = %+v, want zero", message.Usage)
	}
}

// pi v1.10.0 23b38e60d, api/pi-messages.ts:386-395: fetch response.ok is
// 2xx-only, so 3xx becomes a PiMessagesResponseError; after 2xx, a response
// without a body (204/205 in fetch, and a 201 still streams) is rejected with
// "<provider> response has no body".
func TestStreamPiMessagesHTTPStatusAndBodyChecks(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"300 is an HTTP error", 300, "choose", "300 Multiple Choices: choose"},
		{"304 is an HTTP error", 304, "", "304 Not Modified: "},
		{"201 streams its body", 201, "", "radius stream ended without a terminal event"},
		{"204 has no body", 204, "", "radius response has no body"},
		{"205 has no body", 205, "", "radius response has no body"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.WriteHeader(tc.status)
				_, _ = writer.Write([]byte(tc.body))
			}))
			defer server.Close()
			message, err := StreamPiMessages(piMessagesModel(server.URL), helloUserContext(), &PiMessagesOptions{APIKey: "k"}).Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != tc.want {
				t.Fatalf("stop=%q error=%v, want error %q", message.StopReason, message.ErrorMessage, tc.want)
			}
			if tc.status >= 200 && tc.status < 300 && tc.status != 204 && tc.status != 205 {
				if len(message.Diagnostics) != 0 {
					t.Fatalf("successful status recorded a diagnostics entry: %+v", message.Diagnostics)
				}
			}
		})
	}
}

func TestStreamPiMessagesErrorResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusTooManyRequests)
		_, _ = writer.Write([]byte(`{"error":{"message":"slow down","code":"rate_limited"}}`))
	}))
	defer server.Close()

	stream := StreamPiMessages(piMessagesModel(server.URL), helloUserContext(), &PiMessagesOptions{
		APIKey: "token",
	})
	message, err := stream.Result(context.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		!strings.Contains(*message.ErrorMessage, "429") ||
		!strings.Contains(*message.ErrorMessage, "slow down") ||
		!strings.Contains(*message.ErrorMessage, "(rate_limited)") {
		t.Fatalf("message = %+v", message)
	}
	// The response failure diagnostic carries the structured details.
	if len(message.Diagnostics) != 1 || message.Diagnostics[0].Type != "pi_messages_response_failure" {
		t.Fatalf("diagnostics = %+v", message.Diagnostics)
	}
	details := string(message.Diagnostics[0].Details)
	for _, needle := range []string{`"provider":"radius"`, `"status":429`, `"code":"rate_limited"`, `"url"`} {
		if !strings.Contains(details, needle) {
			t.Fatalf("diagnostic details missing %s: %s", needle, details)
		}
	}

	// A non-JSON body is stored truncated in the diagnostic.
	plainServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusBadGateway)
		_, _ = writer.Write([]byte("upstream exploded"))
	}))
	defer plainServer.Close()
	stream = StreamPiMessages(piMessagesModel(plainServer.URL), helloUserContext(), &PiMessagesOptions{
		APIKey: "token",
	})
	message, _ = stream.Result(context.Background())
	if message.ErrorMessage == nil || !strings.Contains(*message.ErrorMessage, "upstream exploded") {
		t.Fatalf("message = %+v", message)
	}
	details = string(message.Diagnostics[0].Details)
	if !strings.Contains(details, `"body":"upstream exploded"`) {
		t.Fatalf("details = %s", details)
	}
}

func TestStreamPiMessagesFailures(t *testing.T) {
	// A missing API key fails before the request.
	stream := StreamPiMessages(piMessagesModel("https://example.invalid"), helloUserContext(), &PiMessagesOptions{})
	message, _ := stream.Result(context.Background())
	if message.ErrorMessage == nil || !strings.Contains(*message.ErrorMessage, `No API key provided for provider "radius"`) {
		t.Fatalf("message = %+v", message)
	}

	// A stream without a terminal event is an error. (A delta before its start
	// is a separate failure: pi v1.5.0 rejects the invalid contentIndex.)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte("data: {\"type\":\"start\"}\n\ndata: {\"type\":\"text_start\",\"contentIndex\":0}\n\ndata: {\"type\":\"text_delta\",\"contentIndex\":0,\"delta\":\"partial\"}\n\n"))
	}))
	defer server.Close()
	stream = StreamPiMessages(piMessagesModel(server.URL), helloUserContext(), &PiMessagesOptions{
		APIKey: "token",
	})
	message, _ = stream.Result(context.Background())
	if message.ErrorMessage == nil || !strings.Contains(*message.ErrorMessage, "stream ended without a terminal event") {
		t.Fatalf("message = %+v", message)
	}

	// An error event terminates the stream with its message.
	server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte("data: {\"type\":\"error\",\"reason\":\"error\",\"usage\":{\"input\":1,\"output\":0,\"cacheRead\":0,\"cacheWrite\":0,\"totalTokens\":1,\"cost\":{\"input\":0,\"output\":0,\"cacheRead\":0,\"cacheWrite\":0,\"total\":0}},\"errorMessage\":\"policy blocked\"}\n\n"))
	}))
	defer server.Close()
	stream = StreamPiMessages(piMessagesModel(server.URL), helloUserContext(), &PiMessagesOptions{
		APIKey: "token",
	})
	message, _ = stream.Result(context.Background())
	if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != "policy blocked" {
		t.Fatalf("message = %+v", message)
	}
}

func TestPiMessagesCacheRetention(t *testing.T) {
	// The legacy env opt-in maps to long retention.
	t.Setenv("PI_CACHE_RETENTION", "long")
	if got := resolvePiMessagesCacheRetention("", nil); got != CacheRetentionLong {
		t.Fatalf("retention = %q", got)
	}
	t.Setenv("PI_CACHE_RETENTION", "short")
	if got := resolvePiMessagesCacheRetention("", nil); got != "" {
		t.Fatalf("retention = %q", got)
	}
	// An explicit option wins.
	if got := resolvePiMessagesCacheRetention(CacheRetentionLong, nil); got != CacheRetentionLong {
		t.Fatalf("retention = %q", got)
	}
}

func TestStreamPiMessagesSimple(t *testing.T) {
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		raw, _ := io.ReadAll(request.Body)
		_ = json.Unmarshal(raw, &payload)
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte("data: {\"type\":\"done\",\"reason\":\"stop\",\"usage\":{\"input\":1,\"output\":1,\"cacheRead\":0,\"cacheWrite\":0,\"totalTokens\":2,\"cost\":{\"input\":0,\"output\":0,\"cacheRead\":0,\"cacheWrite\":0,\"total\":0}}}\n\n"))
	}))
	defer server.Close()

	stream := StreamPiMessagesSimple(piMessagesModel(server.URL), helloUserContext(), &SimpleStreamOptions{
		APIKey:     "token",
		Reasoning:  ThinkLow,
		ToolChoice: new(ToolChoiceAuto),
	})
	if _, err := stream.Result(context.Background()); err != nil {
		t.Fatal(err)
	}
	options, _ := payload["options"].(map[string]any)
	if options["reasoning"] != "low" || options["toolChoice"] != "auto" {
		t.Fatalf("options = %#v", options)
	}
}

// pi v1.5.0 pi-messages.ts validates the wire contentIndex per event type: a
// negative index would index below the array and a huge one would grow it
// without bound.
func TestStreamPiMessagesRejectsInvalidContentIndex(t *testing.T) {
	cases := map[string]string{
		"negative delta":       "data: {\"type\":\"start\"}\n\ndata: {\"type\":\"text_delta\",\"contentIndex\":-1,\"delta\":\"x\"}",
		"huge start index":     "data: {\"type\":\"start\"}\n\ndata: {\"type\":\"text_start\",\"contentIndex\":1000000000}",
		"delta before a start": "data: {\"type\":\"start\"}\n\ndata: {\"type\":\"text_delta\",\"contentIndex\":0,\"delta\":\"x\"}",
	}
	for name, body := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.Header().Set("Content-Type", "text/event-stream")
			writer.WriteHeader(http.StatusOK)
			_, _ = writer.Write([]byte(body + "\n\n"))
		}))
		model := piMessagesModel(server.URL)
		message, err := StreamPiMessages(model, helloUserContext(), &PiMessagesOptions{APIKey: "k"}).Result(context.Background())
		server.Close()
		if err != nil {
			t.Fatalf("%s: err = %v", name, err)
		}
		if message.StopReason != StopError || message.ErrorMessage == nil || !strings.Contains(*message.ErrorMessage, "Invalid contentIndex") {
			text := "<nil>"
			if message.ErrorMessage != nil {
				text = *message.ErrorMessage
			}
			t.Fatalf("%s: stop=%v error=%q", name, message.StopReason, text)
		}
	}
}

// A done event's responseModel is recorded on the message.
func TestStreamPiMessagesRecordsResponseModel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(`data: {"type":"start"}` + "\n\n" +
			`data: {"type":"done","reason":"stop","usage":{"input":1,"output":1,"cacheRead":0,"cacheWrite":0,"totalTokens":2,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"responseModel":"served-model"}` + "\n\n"))
	}))
	defer server.Close()
	message, err := StreamPiMessages(piMessagesModel(server.URL), helloUserContext(), &PiMessagesOptions{APIKey: "k"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.ResponseModel == nil || *message.ResponseModel != "served-model" {
		t.Fatalf("response model = %v", message.ResponseModel)
	}
}

// pi v1.10.0 23b38e60d, api/pi-messages.ts:103-113 and utils/diagnostics.ts:
// PiMessagesResponseError carries a string code, and extractDiagnosticError
// copies a string code onto the diagnostic error. Empty string is still a
// string; a missing or non-string code is omitted.
func TestPiMessagesResponseFailureDiagnosticCarriesCode(t *testing.T) {
	model := &Model{Provider: "pi", ID: "m"}
	requestURL, err := url.Parse("https://example.test/messages")
	if err != nil {
		t.Fatal(err)
	}
	response := &http.Response{StatusCode: http.StatusBadRequest, Status: "400 Bad Request"}
	cases := []struct {
		name string
		body string
		want string
	}{
		{"string code", `{"error":{"message":"bad","code":"E_RATE"}}`, `"E_RATE"`},
		{"empty string code", `{"error":{"message":"bad","code":""}}`, `""`},
		{"missing code", `{"error":{"message":"bad"}}`, ""},
		{"numeric code omitted", `{"error":{"message":"bad","code":5}}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			created := createPiMessagesResponseError(model, requestURL, response, tc.body)
			event := createPiMessagesErrorEvent(model, created, false)
			if len(event.Error.Diagnostics) != 1 {
				t.Fatalf("diagnostics = %+v", event.Error.Diagnostics)
			}
			code := event.Error.Diagnostics[0].Error.Code
			if string(code) != tc.want {
				t.Fatalf("diagnostic error code = %s, want %s", code, tc.want)
			}
		})
	}
}

// pi-messages.ts parsePiMessagesErrorBody uses JSON.parse, so an out-of-range
// number in a sibling or unread member is Infinity and must not discard the
// error message and code.
func TestPiMessagesErrorBodyToleratesOutOfRangeNumbers(t *testing.T) {
	requestURL, err := url.Parse("http://h/path")
	if err != nil {
		t.Fatal(err)
	}
	model := &Model{Provider: "pi", ID: "m"}
	response := &http.Response{StatusCode: 400, Status: "400 Bad Request"}
	body := `{"error":{"message":"bad","code":"E"},"x_quota":1e400}`
	created := createPiMessagesResponseError(model, requestURL, response, body)
	if created.Message != "400 Bad Request: bad (E)" {
		t.Fatalf("message = %q, want the error message and code", created.Message)
	}
	if created.ErrorCode() != "E" {
		t.Fatalf("code = %#v, want E", created.ErrorCode())
	}
	if !strings.Contains(string(created.DiagnosticDetails), `"error":{"message":"bad","code":"E"}`) {
		t.Fatalf("details = %s, want the error object", created.DiagnosticDetails)
	}
}

// Reference: pi v1.5.2 (b4afdddf) api/pi-messages.ts formatPiMessagesResponseError
// uses `error.message ?? body`, which keeps an empty message string (a string is
// not nullish) and drops the body. Pier fell back to the body whenever the
// message was empty.
func TestPiMessagesErrorKeepsAnEmptyMessageInsteadOfTheBody(t *testing.T) {
	model := &Model{Provider: "pi", ID: "m", BaseURL: "https://example.test"}
	requestURL, err := url.Parse("https://example.test/messages")
	if err != nil {
		t.Fatal(err)
	}
	response := &http.Response{StatusCode: http.StatusBadRequest, Status: "400 Bad Request"}
	body := `{"error":{"message":"","code":"invalid_request"}}`
	created := createPiMessagesResponseError(model, requestURL, response, body)
	want := "400 Bad Request:  (invalid_request)"
	if created.Message != want {
		t.Fatalf("message = %q, want %q", created.Message, want)
	}
	if strings.Contains(created.Message, "error") {
		t.Fatalf("message leaked the body: %q", created.Message)
	}
}

// Reference: pi f9a26365 api/pi-messages.ts toolcall_end does
// `Object.assign(partial.content[i], event.toolCall)`, which copies only the
// members the wire object carries. A toolCall that omits arguments (or is
// null) keeps the arguments accumulated from toolcall_delta.
func TestPiMessagesToolCallEndKeepsStreamedArguments(t *testing.T) {
	cases := map[string]json.RawMessage{
		"arguments omitted": json.RawMessage(`{"type":"toolCall","id":"call-1","name":"read"}`),
		"toolCall null":     json.RawMessage(`null`),
	}
	for name, endToolCall := range cases {
		t.Run(name, func(t *testing.T) {
			converter := newPiMessagesConverter(&Model{API: APIPiMessages, Provider: "p", ID: "m"})
			events := []PiMessagesEvent{
				{Type: "toolcall_start", ContentIndex: 0, ID: "call-1", ToolName: "read"},
				{Type: "toolcall_delta", ContentIndex: 0, Delta: `{"path":"a"}`},
				{Type: "toolcall_end", ContentIndex: 0, ToolCall: endToolCall},
			}
			for index := range events {
				converter.convert(&events[index])
			}
			if len(converter.partial.Content) != 1 {
				t.Fatalf("content = %+v", converter.partial.Content)
			}
			call, ok := converter.partial.Content[0].(ToolCall)
			if !ok {
				t.Fatalf("content = %T", converter.partial.Content[0])
			}
			if string(call.Arguments) != `{"path":"a"}` {
				t.Fatalf("arguments = %s; want the streamed object", call.Arguments)
			}
			if call.ID != "call-1" || call.Name != "read" {
				t.Fatalf("identity = %q/%q", call.ID, call.Name)
			}
		})
	}
}

// pi v1.4.0 (4a080252), api/pi-messages.ts wraps onPayload, onResponse and
// onProviderStreamEvent in the stream's try/catch. A host callback failure must
// fail this stream, not terminate the application; re-exec isolates the panic.
func TestPiMessagesCallbackFailuresStayInStream(t *testing.T) {
	const probeEnv = "PIER_TEST_PI_MESSAGES_CALLBACK_FAILURE"
	if mode := os.Getenv(probeEnv); mode != "" {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"start\"}\n\ndata: {\"type\":\"text_start\",\"contentIndex\":0}\n\ndata: {\"type\":\"text_delta\",\"contentIndex\":0,\"delta\":\"ok\"}\n\ndata: {\"type\":\"done\",\"reason\":\"stop\"}\n\n"))
		}))
		defer server.Close()
		model := &Model{ID: "fixture", API: APIPiMessages, Provider: "pi", BaseURL: server.URL}
		options := &PiMessagesOptions{APIKey: "test-key"}
		switch mode {
		case "payload":
			options.OnPayload = func(json.RawMessage, *Model) json.RawMessage { panic(errors.New("hook failed")) }
		case "response":
			options.OnResponse = func(ProviderResponse, *Model) { panic(errors.New("hook failed")) }
		case "event":
			options.OnProviderStreamEvent = func(json.RawMessage, *Model) { panic(errors.New("hook failed")) }
		case "control":
		default:
			t.Fatalf("unknown probe mode %q", mode)
		}
		message, err := StreamPiMessages(model, helloUserContext(), options).Result(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if mode == "control" {
			if message.StopReason == StopError {
				t.Fatalf("control stream failed: %+v", message)
			}
		} else if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != "hook failed" {
			t.Fatalf("callback failure did not become a stream error: %+v", message)
		}
		return
	}
	for _, mode := range []string{"control", "payload", "response", "event"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPiMessagesCallbackFailuresStayInStream$", "-test.timeout=10s")
			command.Env = append(os.Environ(), probeEnv+"="+mode)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("callback %s terminated the process: %v\n%s", mode, err, output)
			}
		})
	}
}

// pi-messages.ts:147 builds the diagnostic details as an object literal:
// version, provider, model, url, status, statusText, then the spread error/body,
// then timestampMs. The port built a Go map, whose MarshalJSON order follows Go's
// sorted keys, so the serialized diagnostics came out alphabetized. Persisted and
// wire JSON is byte-parity (AGENTS.md), so the order is part of the contract.
func TestPiMessagesDiagnosticDetailsKeepTheReferenceKeyOrder(t *testing.T) {
	requestURL, err := url.Parse("http://h/path")
	if err != nil {
		t.Fatal(err)
	}
	model := &Model{Provider: "pi", ID: "m"}
	for _, c := range []struct{ name, body, want string }{
		{
			name: "error body",
			body: `{"error":{"message":"bad","code":"E"}}`,
			want: `{"version":1,"provider":"pi","model":"m","url":"http://h/path","status":400,"statusText":"Bad Request","error":{"message":"bad","code":"E"},"timestampMs":`,
		},
		{
			name: "unparseable body",
			body: `not json`,
			want: `{"version":1,"provider":"pi","model":"m","url":"http://h/path","status":400,"statusText":"Bad Request","body":"not json","timestampMs":`,
		},
	} {
		response := &http.Response{StatusCode: 400, Status: "400 Bad Request"}
		got := string(createPiMessagesResponseError(model, requestURL, response, c.body).DiagnosticDetails)
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: details = %s, want prefix %s", c.name, got, c.want)
		}
	}
}

// TestPiMessagesJoinsMultiLineDataFields: SSE joins a block's `data:` values
// with "\n" (utils/sse.ts SseDecoder.decodeLine pushes each value and flush
// returns strings.Join(data, "\n")), so a provider that splits one JSON payload
// across two data lines is legal and parses. The port read only the first
// data line, so the partial JSON failed to decode and aborted the whole stream
// with "unexpected end of JSON input" (D628).
func TestPiMessagesJoinsMultiLineDataFields(t *testing.T) {
	half := `{"type":"text_delta",` + "\n" + `"index":0,"delta":"hi"}`
	body := []byte("data: " + strings.ReplaceAll(half, "\n", "\ndata: ") + "\n\n")
	var deltas []string
	err := readPiMessagesEvents(context.Background(), &chunkedReader{data: body, chunkSize: 7}, func(event *PiMessagesEvent) bool {
		deltas = append(deltas, event.Delta)
		return true
	})
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	if !slices.Equal(deltas, []string{"hi"}) {
		t.Fatalf("deltas = %v, want [hi]", deltas)
	}

	// A comment line is skipped and does not stop the data field being read.
	withComment := []byte("data: {\"type\":\"text_delta\",\"index\":0,\"delta\":\"a\"}\n: keep-alive\n\n")
	deltas = nil
	if err := readPiMessagesEvents(context.Background(), &chunkedReader{data: withComment, chunkSize: 5}, func(event *PiMessagesEvent) bool {
		deltas = append(deltas, event.Delta)
		return true
	}); err != nil {
		t.Fatalf("read events with a comment: %v", err)
	}
	if !slices.Equal(deltas, []string{"a"}) {
		t.Fatalf("deltas = %v, want [a]", deltas)
	}
}

// pi-messages.ts:305 trims the joined data with JavaScript's `String.prototype
// .trim`. strings.TrimSpace is a different set: it keeps U+FEFF, which JS
// strips, and strips U+0085, which JS keeps. A BOM before the JSON therefore
// failed to parse here, and a NEL-only block was accepted as an empty event
// where the reference parses it and drops it (D836).
func TestParsePiMessagesEventTrimsLikeJavaScript(t *testing.T) {
	// JS trims the BOM, so the payload parses.
	event, err := parsePiMessagesEvent("data: \uFEFF{\"type\":\"start\"}")
	if err != nil {
		t.Fatalf("BOM-prefixed data: err = %v, want a parsed event", err)
	}
	if event == nil || event.Type != "start" {
		t.Fatalf("BOM-prefixed data: event = %+v, want type start", event)
	}
	// JS trims the BOM off a lone one, leaving an empty payload: no event, no error.
	if event, err := parsePiMessagesEvent("data: \uFEFF"); err != nil || event != nil {
		t.Fatalf("BOM-only data: event = %+v err = %v, want no event and no error", event, err)
	}
	// JS does NOT trim U+0085, so the payload is "\u0085" and JSON.parse fails.
	if _, err := parsePiMessagesEvent("data: \u0085"); err == nil {
		t.Fatal("NEL-only data: want a JSON error, matching the reference")
	}
	// The same for a trailing NEL after a valid object.
	if _, err := parsePiMessagesEvent("data: {\"type\":\"start\"}\u0085"); err == nil {
		t.Fatal("trailing NEL: want a JSON error, matching the reference")
	}
}
