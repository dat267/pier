package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

func TestProxyTextDeltaAssemblyStaysLinearInAllocatedBytes(t *testing.T) {
	const chunks = 512
	const chunkSize = 128
	delta := strings.Repeat("x", chunkSize)
	got, allocated := measureProxyDeltaAssembly(t, "text_start", "text_delta", ai.TextContent{}, delta, chunks)
	assertProxyDeltaAssembly(t, got, allocated, delta, chunks)
}

func TestProxyThinkingDeltaAssemblyStaysLinearInAllocatedBytes(t *testing.T) {
	const chunks = 512
	const chunkSize = 128
	delta := strings.Repeat("x", chunkSize)
	got, allocated := measureProxyDeltaAssembly(t, "thinking_start", "thinking_delta", ai.ThinkingContent{}, delta, chunks)
	assertProxyDeltaAssembly(t, got, allocated, delta, chunks)
}

func measureProxyDeltaAssembly(t *testing.T, startType, deltaType string, initial ai.Content, delta string, chunks int) (string, uint64) {
	t.Helper()
	partial := &ai.AssistantMessage{Content: ai.ContentList{initial}}
	scratch := newProxyEventScratch()
	_, _ = processProxyEvent(&proxyWireEvent{Type: startType}, partial, scratch)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range chunks {
		_, _ = processProxyEvent(&proxyWireEvent{Type: deltaType, Delta: delta}, partial, scratch)
	}
	runtime.ReadMemStats(&after)

	switch content := partial.Content[0].(type) {
	case ai.TextContent:
		return content.Text, after.TotalAlloc - before.TotalAlloc
	case ai.ThinkingContent:
		return content.Thinking, after.TotalAlloc - before.TotalAlloc
	default:
		t.Fatalf("content = %T, want text or thinking", content)
		return "", 0
	}
}

func assertProxyDeltaAssembly(t *testing.T, got string, allocated uint64, delta string, chunks int) {
	t.Helper()
	if want := strings.Repeat(delta, chunks); got != want {
		t.Fatalf("assembled content length = %d, want %d", len(got), len(want))
	}
	outputBytes := uint64(chunks * len(delta))
	if allocated > outputBytes*8 {
		t.Fatalf("assembling %d bytes allocated %d bytes, want at most %d", outputBytes, allocated, outputBytes*8)
	}
}

func BenchmarkProxyTextDeltaAssembly(b *testing.B) {
	const chunks = 512
	delta := strings.Repeat("x", 128)
	b.ReportAllocs()
	for b.Loop() {
		partial := &ai.AssistantMessage{Content: ai.ContentList{ai.TextContent{}}}
		scratch := newProxyEventScratch()
		_, _ = processProxyEvent(&proxyWireEvent{Type: "text_start"}, partial, scratch)
		for range chunks {
			_, _ = processProxyEvent(&proxyWireEvent{Type: "text_delta", Delta: delta}, partial, scratch)
		}
		if got := partial.Content[0].(ai.TextContent).Text; len(got) != chunks*len(delta) {
			b.Fatalf("assembled content length = %d, want %d", len(got), chunks*len(delta))
		}
	}
}

func proxyContext() ai.TranscriptContext {
	return ai.TranscriptContext{Messages: []ai.Message{
		&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}
}

// TestProxyTrimsLikeJSTrim pins the payload trim to JavaScript's String.trim
// (proxy.ts:184 `line.slice(6).trim()`). Go's strings.TrimSpace uses
// unicode.IsSpace, which additionally strips U+0085 (NEL) and omits U+FEFF (BOM):
// the reference fails a NEL-wrapped payload at JSON.parse but parses a
// BOM-wrapped one, and pier did the opposite on both.
func TestProxyTrimsLikeJSTrim(t *testing.T) {
	cases := []struct {
		name string
		pad  string
		want ai.StopReason
	}{
		// JS .trim() leaves U+0085 in place, so JSON.parse rejects the payload and
		// the stream fails.
		{"NEL", "\u0085", ai.StopError},
		{"BOM", "\ufeff", ai.StopStop},
		{"NBSP", "\u00a0", ai.StopStop},
		{"ideographic space", "\u3000", ai.StopStop},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			body := "data: " + testCase.pad + `{"type":"start"}` + testCase.pad + "\n\n" +
				"data: {\"type\":\"done\",\"reason\":\"stop\"}\n\n"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
			stream := StreamProxy(model, proxyContext(), ProxyStreamOptions{ProxyURL: server.URL})
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			result, err := stream.Result(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if result.StopReason != testCase.want {
				message := ""
				if result.ErrorMessage != nil {
					message = *result.ErrorMessage
				}
				t.Fatalf("stopReason = %q (%s), want %q", result.StopReason, message, testCase.want)
			}
		})
	}
}

// pi v1.4.0 agent/src/proxy.ts uses JS array properties; a negative index
// is invisible in serialized content. D252 rejects it as a protocol error
// rather than indexing a Go slice and crashing the process.
func TestProxyRejectsNegativeContentIndex(t *testing.T) {
	for _, eventType := range []string{"text_start", "text_delta", "text_end", "thinking_start", "thinking_delta", "thinking_end", "toolcall_start", "toolcall_delta", "toolcall_end"} {
		t.Run(eventType, func(t *testing.T) {
			_, err := processProxyEvent(&proxyWireEvent{Type: eventType, ContentIndex: -1}, &ai.AssistantMessage{Content: ai.ContentList{}}, newProxyEventScratch())
			if err == nil || !strings.Contains(err.Error(), "negative content index") {
				t.Fatalf("error=%v; want negative content index", err)
			}
		})
	}
}

// pi v1.5.0 f9a26365 agent/src/proxy.ts checks that the tool-argument stream
// still exists; a delta after toolcall_end is a protocol error, not a crash.
func TestProxyToolDeltaAfterEndIsProtocolError(t *testing.T) {
	partial := &ai.AssistantMessage{Content: ai.ContentList{}}
	scratch := newProxyEventScratch()
	_, _ = processProxyEvent(&proxyWireEvent{Type: "toolcall_start", ContentIndex: 0, ID: "c1", ToolName: "read"}, partial, scratch)
	_, _ = processProxyEvent(&proxyWireEvent{Type: "toolcall_end", ContentIndex: 0, ToolCall: proxyToolCallForTest("c1", "read", `{}`)}, partial, scratch)

	var panicValue any
	var err error
	func() {
		defer func() { panicValue = recover() }()
		_, err = processProxyEvent(&proxyWireEvent{Type: "toolcall_delta", ContentIndex: 0, Delta: `{"x":1}`}, partial, scratch)
	}()
	if panicValue != nil {
		t.Fatalf("toolcall_delta after toolcall_end panicked: %v", panicValue)
	}
	if err == nil || !strings.Contains(err.Error(), "toolcall_delta for non-toolCall content") {
		t.Fatalf("error = %v; want non-toolCall protocol error", err)
	}
}

// pi v1.5.0 f9a26365 agent/src/proxy.ts toolcall_end assigns only the optional
// payload and still ends the accumulated tool call when it is absent.
func TestProxyToolcallEndWithoutPayloadStillEndsTheCall(t *testing.T) {
	partial := &ai.AssistantMessage{Content: ai.ContentList{}}
	scratch := newProxyEventScratch()
	if _, err := processProxyEvent(&proxyWireEvent{Type: "toolcall_start", ContentIndex: 0, ID: "c1", ToolName: "read"}, partial, scratch); err != nil {
		t.Fatal(err)
	}
	if _, err := processProxyEvent(&proxyWireEvent{Type: "toolcall_delta", ContentIndex: 0, Delta: `{"path":"a"}`}, partial, scratch); err != nil {
		t.Fatal(err)
	}
	event, err := processProxyEvent(&proxyWireEvent{Type: "toolcall_end", ContentIndex: 0}, partial, scratch)
	if err != nil {
		t.Fatal(err)
	}
	if event == nil || event.Type != ai.EventToolcallEnd || event.ToolCall == nil {
		t.Fatalf("toolcall_end event = %+v, want the accumulated call", event)
	}
	if event.ToolCall.ID != "c1" || event.ToolCall.Name != "read" || string(event.ToolCall.Arguments) != `{"path":"a"}` {
		t.Fatalf("tool call = %+v", event.ToolCall)
	}
}

// pi v1.4.0 agent/src/proxy.ts assigns contentSignature on every block end,
// but assigns providerThinkingLevel only when the terminal event supplies it.
func TestProxyPreservesOptionalFieldAssignmentSemantics(t *testing.T) {
	for _, thinking := range []bool{false, true} {
		partial := &ai.AssistantMessage{}
		scratch := newProxyEventScratch()
		prefix := "text"
		if thinking {
			prefix = "thinking"
		}
		_, _ = processProxyEvent(&proxyWireEvent{Type: prefix + "_start"}, partial, scratch)
		signature := "sig"
		_, _ = processProxyEvent(&proxyWireEvent{Type: prefix + "_end", ContentSignature: &signature}, partial, scratch)
		_, _ = processProxyEvent(&proxyWireEvent{Type: prefix + "_end"}, partial, scratch)
		switch content := partial.Content[0].(type) {
		case ai.TextContent:
			if content.TextSignature != nil {
				t.Error("absent text signature did not clear previous signature")
			}
		case ai.ThinkingContent:
			if content.ThinkingSignature != nil {
				t.Error("absent thinking signature did not clear previous signature")
			}
		default:
			t.Fatalf("content = %T, want text or thinking", content)
		}
	}
	for _, eventType := range []string{"done", "error"} {
		level := "high"
		partial := &ai.AssistantMessage{ProviderThinkingLevel: &level}
		_, _ = processProxyEvent(&proxyWireEvent{Type: eventType, Reason: ai.StopStop}, partial, newProxyEventScratch())
		if partial.ProviderThinkingLevel == nil || *partial.ProviderThinkingLevel != "high" {
			t.Errorf("%s cleared absent provider thinking level", eventType)
		}
	}
}

// TestStreamProxyReconstructsMessage covers the client side: the request shape
// and the event-by-event rebuild of the assistant message.
func TestStreamProxyReconstructsMessage(t *testing.T) {
	var authHeader string
	var body map[string]json.RawMessage
	mux := http.NewServeMux()
	mux.HandleFunc("/api/stream", func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		events := []string{
			`{"type":"start"}`,
			`{"type":"text_start","contentIndex":0}`,
			`{"type":"text_delta","contentIndex":0,"delta":"Hel"}`,
			`{"type":"text_delta","contentIndex":0,"delta":"lo"}`,
			`{"type":"text_end","contentIndex":0,"contentSignature":"sig"}`,
			`{"type":"toolcall_start","contentIndex":1,"id":"c1","toolName":"read"}`,
			`{"type":"toolcall_delta","contentIndex":1,"delta":"{\"pa"}`,
			`{"type":"toolcall_delta","contentIndex":1,"delta":"th\":\"a\"}"}`,
			`{"type":"toolcall_end","contentIndex":1,"toolCall":{"id":"c1","name":"read","arguments":{"path":"a"}}}`,
			`{"type":"done","reason":"stop","usage":{"input":3,"output":4,"cacheRead":0,"cacheWrite":0,"totalTokens":7,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}}}`,
		}
		for _, event := range events {
			_, _ = io.WriteString(w, "data: "+event+"\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	stream := StreamProxy(model, proxyContext(), ProxyStreamOptions{ProxyURL: server.URL, AuthToken: "tok"})
	result, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if authHeader != "Bearer tok" {
		t.Fatalf("authorization = %q", authHeader)
	}
	var contextBody struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(body["context"], &contextBody); err != nil || len(contextBody.Messages) != 1 {
		t.Fatalf("context = %s, %v", body["context"], err)
	}
	if len(body["model"]) == 0 {
		t.Fatal("model missing from the request")
	}
	if result.StopReason != ai.StopStop {
		t.Fatalf("stopReason = %q", result.StopReason)
	}
	if len(result.Content) != 2 {
		t.Fatalf("content = %+v", result.Content)
	}
	text, ok := result.Content[0].(ai.TextContent)
	if !ok || text.Text != "Hello" || text.TextSignature == nil || *text.TextSignature != "sig" {
		t.Fatalf("text = %+v", result.Content[0])
	}
	call, ok := result.Content[1].(ai.ToolCall)
	if !ok || call.ID != "c1" || call.Name != "read" || string(call.Arguments) != `{"path":"a"}` {
		t.Fatalf("toolcall = %+v", result.Content[1])
	}
	if result.Usage.Output != 4 {
		t.Fatalf("usage = %+v", result.Usage)
	}
}

// Reference: pi v1.11.0 968e93846 packages/agent/src/proxy.ts
// processProxyEvent reads only the members its branch uses. A recognized event
// with an unrelated wrong-typed member must still be handled, not fail the
// stream while decoding the whole record into one Go struct.
func TestStreamProxyKnownEventsIgnoreUnrelatedWrongTypedMembers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"type":"start","contentIndex":"bad"}`,
			`{"type":"text_start","contentIndex":0,"reason":5,"usage":"bad"}`,
			`{"type":"text_delta","contentIndex":0,"delta":"hi","toolCall":"bad"}`,
			`{"type":"text_end","contentIndex":0,"contentSignature":"sig","delta":5}`,
			`{"type":"toolcall_start","contentIndex":1,"id":"c1","toolName":"read","delta":7}`,
			`{"type":"toolcall_delta","contentIndex":1,"delta":"{\"path\":\"a\"}","id":5}`,
			`{"type":"toolcall_end","contentIndex":1,"toolCall":{"id":"c1","name":"read","arguments":{"path":"a"}},"reason":5}`,
			`{"type":"done","reason":"stop","contentSignature":5}`,
		}
		for _, event := range events {
			_, _ = io.WriteString(w, "data: "+event+"\n\n")
		}
	}))
	defer server.Close()
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	result, err := StreamProxy(model, proxyContext(), ProxyStreamOptions{ProxyURL: server.URL}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != ai.StopStop {
		t.Fatalf("result = %+v, want a completed stream", result)
	}
	if len(result.Content) != 2 {
		t.Fatalf("content = %+v", result.Content)
	}
	text, ok := result.Content[0].(ai.TextContent)
	if !ok || text.Text != "hi" || text.TextSignature == nil || *text.TextSignature != "sig" {
		t.Fatalf("text = %+v", result.Content[0])
	}
	call, ok := result.Content[1].(ai.ToolCall)
	if !ok || call.ID != "c1" || call.Name != "read" || string(call.Arguments) != `{"path":"a"}` {
		t.Fatalf("toolcall = %+v", result.Content[1])
	}
}

// TestStreamProxyCleanEOFFails covers a server that drops the response without a
// terminal event.
func TestStreamProxyCleanEOFFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"start\"}\n\n")
	}))
	defer server.Close()
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	result, err := StreamProxy(model, proxyContext(), ProxyStreamOptions{ProxyURL: server.URL}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != ai.StopError || result.ErrorMessage == nil ||
		!strings.Contains(*result.ErrorMessage, "Connection closed by proxy server") {
		t.Fatalf("result = %+v", result)
	}
}

// TestStreamProxyHTTPError covers the error-response body.
func TestStreamProxyHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"invalid token"}`)
	}))
	defer server.Close()
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	result, err := StreamProxy(model, proxyContext(), ProxyStreamOptions{ProxyURL: server.URL}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.ErrorMessage == nil || *result.ErrorMessage != "Proxy error: invalid token" {
		t.Fatalf("error = %+v", result.ErrorMessage)
	}
}

// pi v1.4.0 agent/src/proxy.ts rejects every !response.ok status and formats
// the status code once, followed by response.statusText when JSON has no error.
func TestStreamProxyHTTPStatusFallback(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusMultipleChoices} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
			defer server.Close()
			model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
			result, err := StreamProxy(model, proxyContext(), ProxyStreamOptions{ProxyURL: server.URL}).Result(context.Background())
			want := fmt.Sprintf("Proxy error: %d %s", status, http.StatusText(status))
			if err != nil || result.ErrorMessage == nil || *result.ErrorMessage != want {
				t.Fatalf("result=%+v error=%v; want %s", result, err, want)
			}
		})
	}
}

// proxy.ts parses each SSE line with JSON.parse outside a try, so a malformed
// event fails the stream instead of being skipped.
func TestStreamProxyMalformedEventFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"start\"}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\n\n")
		_, _ = io.WriteString(w, `data: {"type":"done","reason":"stop","usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":0,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}}}`+"\n\n")
	}))
	defer server.Close()
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	result, err := StreamProxy(model, proxyContext(), ProxyStreamOptions{ProxyURL: server.URL}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != ai.StopError || result.ErrorMessage == nil {
		t.Fatalf("result = %+v; want a parse error instead of the later done event", result)
	}
}

// proxy.ts throws when a delta does not match the content block it names.
func TestStreamProxyRejectsDeltaForOtherContent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"start\"}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"text_delta\",\"contentIndex\":0,\"delta\":\"x\"}\n\n")
		_, _ = io.WriteString(w, `data: {"type":"done","reason":"stop","usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":0,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}}}`+"\n\n")
	}))
	defer server.Close()
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	result, err := StreamProxy(model, proxyContext(), ProxyStreamOptions{ProxyURL: server.URL}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != ai.StopError || result.ErrorMessage == nil ||
		*result.ErrorMessage != "Received text_delta for non-text content" {
		t.Fatalf("result = %+v; want the delta mismatch error", result)
	}
}

// Upstream agent/proxy.ts omits the provider SDK timeout from the proxy fetch;
// its headers/body bounds come from the global Undici dispatcher (D254).
func TestStreamProxyUsesDispatcherIdleTimeoutNotProviderOverride(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		server.Close()
	})
	requestCtx, cancelRequest := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancelRequest()
	waitCtx, cancelWait := context.WithTimeout(context.Background(), time.Second)
	defer cancelWait()
	providerTimeout := 10
	dispatcherTimeout := 250
	options := ProxyStreamOptions{ProxyURL: server.URL, AuthToken: "tok",
		Ctx:               requestCtx,
		TimeoutMs:         &providerTimeout,
		HTTPIdleTimeoutMs: &dispatcherTimeout}
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	result, err := StreamProxy(model, proxyContext(), options).Result(waitCtx)
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != ai.StopAborted {
		t.Fatalf("result = %+v; provider SDK timeout must not replace the dispatcher idle timeout", result)
	}
}

// TestStreamProxyAbortsWhenResponseHeadersIdle covers a proxy server that
// accepts the connection and never answers: the stream is bounded by the
// settings-backed idle timeout (D254) instead of hanging the turn.
func TestStreamProxyAbortsWhenResponseHeadersIdle(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		server.Close()
	})
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	timeout := 200
	result, err := StreamProxy(model, proxyContext(), ProxyStreamOptions{
		TimeoutMs: &timeout,
		ProxyURL:  server.URL, AuthToken: "tok",
	}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != ai.StopError || result.ErrorMessage == nil ||
		!strings.Contains(*result.ErrorMessage, "headers idle") {
		t.Fatalf("result = %+v", result)
	}
}

// proxyToolCallForTest builds the payload of a complete toolcall_end event.
func proxyToolCallForTest(id, name, arguments string) *proxyToolCallPatch {
	raw := json.RawMessage(arguments)
	return &proxyToolCallPatch{ID: &id, Name: &name, Arguments: &raw}
}

// Reference: pi v1.5.2 (b4afdddf) packages/agent/src/proxy.ts
// buildProxyRequestOptions forwards `disableContinuation`, so a cache-warming
// replay keeps the conversation's Anthropic message thread.
func TestProxyForwardsDisableContinuation(t *testing.T) {
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	body, err := buildProxyRequest(model, proxyContext(), ProxyStreamOptions{
		SessionID: "s", DisableContinuation: new(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Upstream's key order: sessionId, disableContinuation, then headers.
	if !strings.Contains(string(body), `"sessionId":"s","disableContinuation":true`) {
		t.Fatalf("body = %s", body)
	}
	// Unset stays undefined, which JSON.stringify drops.
	body, err = buildProxyRequest(model, proxyContext(), ProxyStreamOptions{
		SessionID: "s",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "disableContinuation") {
		t.Fatalf("body = %s", body)
	}
}

// D353: the proxy previews tool arguments with the provider adapters' stream
// (upstream proxy.ts uses ToolCallArgumentsStream): a small call updates at
// every delta, and a large one ends with its exact value.
func TestProxyToolArgumentsPreviewIsThrottled(t *testing.T) {
	var small ai.ToolCallArgumentsStream
	small.Append(`{"command":"l`)
	if got := string(small.Append(`s"}`)); got != `{"command":"ls"}` {
		t.Fatalf("small preview = %s", got)
	}
	payload := `{"path":"a.txt","content":"` + strings.Repeat("x", 100*1024) + `"}`
	var args ai.ToolCallArgumentsStream
	var last []byte
	for i := 0; i < len(payload); i += 16 {
		last = args.Append(payload[i:min(i+16, len(payload))])
	}
	if string(last) != payload || args.Text() != payload {
		t.Fatalf("final preview is %d bytes, want the %d-byte text", len(last), len(payload))
	}
}

// pi v1.4.0 packages/agent/src/proxy.ts buildProxyRequestOptions forwards
// ProviderHeaders unchanged, including null values that suppress defaults at
// the remote provider. Dropping a null header silently restores that default.
func TestStreamProxyPreservesNullHeaderOverrides(t *testing.T) {
	bodies := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		bodies <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"done\",\"reason\":\"stop\"}\n\n")
	}))
	defer server.Close()
	value := "fixture"
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	_, err := StreamProxy(model, proxyContext(), ProxyStreamOptions{
		ProxyURL: server.URL,

		Headers: ai.ProviderHeaders{"X-Remove": nil, "X-Send": &value},
	}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var request struct {
		Options struct {
			Headers map[string]json.RawMessage
		}
	}
	if err := json.Unmarshal(<-bodies, &request); err != nil {
		t.Fatal(err)
	}
	if got := string(request.Options.Headers["X-Remove"]); got != "null" {
		t.Fatalf("suppressed header = %q, want explicit JSON null", got)
	}
	if got := string(request.Options.Headers["X-Send"]); got != `"fixture"` {
		t.Fatalf("ordinary header = %q, want fixture", got)
	}
}

// proxy.ts:91 builds the options as an object literal, so JSON.stringify drops a
// key only when its value is undefined. An explicit `disableContinuation: false`
// is therefore SENT, while an omitted one is not. A Go bool collapses the two:
// omitempty dropped both, so a caller asking for continuation got `options: {}`.
func TestProxySendsAnExplicitFalseDisableContinuation(t *testing.T) {
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}

	explicitFalse := false
	body, err := buildProxyRequest(model, proxyContext(), ProxyStreamOptions{
		SessionID: "s", DisableContinuation: &explicitFalse,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"disableContinuation":false`) {
		t.Fatalf("an explicit false was dropped: %s", body)
	}

	// Omitted stays undefined, which JSON.stringify drops.
	body, err = buildProxyRequest(model, proxyContext(), ProxyStreamOptions{SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "disableContinuation") {
		t.Fatalf("an omitted value was sent: %s", body)
	}
}

// D558: a proxy URL with trailing slashes still reaches /api/stream.
// proxy.ts builds `${options.proxyUrl}/api/stream`, so "https://host/" would
// request "//api/stream"; StreamProxy trims the slashes first.
func TestStreamProxyTrimsTrailingSlashFromProxyURL(t *testing.T) {
	var path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = io.WriteString(w, "data: {\"type\":\"done\",\"reason\":\"stop\",\"usage\":{}}\n")
	}))
	defer server.Close()
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	for _, suffix := range []string{"/", "//"} {
		result, err := StreamProxy(model, proxyContext(), ProxyStreamOptions{ProxyURL: server.URL + suffix}).Result(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if result.StopReason != ai.StopStop {
			t.Fatalf("ProxyURL %q result = %+v, want a completed stream", suffix, result)
		}
		if path != "/api/stream" {
			t.Fatalf("ProxyURL %q requested %q, want /api/stream", suffix, path)
		}
	}
}

// Reference: pi v1.10.0 (23b38e60d) packages/agent/src/proxy.ts
// buildProxyRequestOptions assigns each option unconditionally and JSON.stringify
// drops only undefined. An empty but defined samplingParams, headers, or metadata
// object is therefore sent as `{}`; Go's omitempty dropped non-nil empty maps too.
func TestProxyForwardsEmptyOptionObjects(t *testing.T) {
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	body, err := buildProxyRequest(model, proxyContext(), ProxyStreamOptions{
		SamplingParams: ai.SamplingParams{},
		Headers:        ai.ProviderHeaders{},
		Metadata:       map[string]json.RawMessage{},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"samplingParams":{}`, `"headers":{}`, `"metadata":{}`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}
	body, err = buildProxyRequest(model, proxyContext(), ProxyStreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{`"samplingParams"`, `"headers"`, `"metadata"`} {
		if strings.Contains(string(body), unwanted) {
			t.Errorf("body with nil options contains %s: %s", unwanted, body)
		}
	}
}

// Reference: pi v1.10.0 (23b38e60d) packages/agent/src/proxy.ts
// buildProxyRequestOptions forwards the samplingParams object as-is, so
// JSON.stringify keeps the caller's insertion order. StreamOptions carries that
// order in SamplingParamsOrder for exactly this purpose; the proxy dropped it
// and encoding/json emitted sorted map keys.
func TestProxyPreservesSamplingParamsOrder(t *testing.T) {
	model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
	body, err := buildProxyRequest(model, proxyContext(), ProxyStreamOptions{
		SamplingParams: ai.SamplingParams{
			"top_p": json.RawMessage("0.9"),
			"top_k": json.RawMessage("40"),
			"alpha": json.RawMessage("true"),
		},
		SamplingParamsOrder: []string{"top_p", "top_k"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := `"samplingParams":{"top_p":0.9,"top_k":40,"alpha":true}`; !strings.Contains(string(body), want) {
		t.Fatalf("body = %s, want %s", body, want)
	}
}

// Reference: pi v1.11.0 968e93846 packages/agent/src/proxy.ts processLine
// JSON.parses every event and passes the value to processProxyEvent. A JSON
// null throws while reading .type; primitive and array values have an
// undefined .type and fall into the default branch without failing the stream;
// an object whose type is not a known string also takes the default branch
// without decoding its other fields.
func TestStreamProxyNonObjectEventsMatchJSSwitch(t *testing.T) {
	cases := []struct {
		name      string
		payload   string
		wantError bool
	}{
		{"null", "null", true},
		{"number", "5", false},
		{"array", "[1]", false},
		{"string", `"x"`, false},
		{"boolean", "true", false},
		{"non-string type", `{"type":5,"contentIndex":"wrong"}`, false},
		{"unknown type", `{"type":"bogus","contentIndex":"wrong"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: "+tc.payload+"\n\n")
				_, _ = io.WriteString(w, `data: {"type":"done","reason":"stop"}`+"\n\n")
			}))
			defer server.Close()
			model := &ai.Model{ID: "m", Provider: "p", API: ai.APIOpenAIResponses}
			result, err := StreamProxy(model, proxyContext(), ProxyStreamOptions{ProxyURL: server.URL}).Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantError {
				if result.StopReason != ai.StopError || result.ErrorMessage == nil ||
					*result.ErrorMessage != "Cannot read properties of null (reading 'type')" {
					t.Fatalf("result = %+v; want null type error", result)
				}
				return
			}
			if result.StopReason != ai.StopStop {
				t.Fatalf("result = %+v; want ignored event followed by done", result)
			}
		})
	}
}
