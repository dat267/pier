package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
)

// pi v1.4.0 api/anthropic-messages.ts uses one streaming TextDecoder for SSE,
// stripping a stream-leading BOM and replacing malformed UTF-8 subsequences.
func TestAnthropicSSEMatchesTextDecoder(t *testing.T) {
	for _, item := range []struct{ prefix, id, want string }{
		{"\ufeff", "id", "id"},
		{"", string([]byte{0xff, 0xff, 0xe2, 0x82}), "\ufffd\ufffd\ufffd"},
	} {
		body := item.prefix + "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"" + item.id + "\"}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		var id string
		count := 0
		err := IterateAnthropicEvents(context.Background(), iotest.OneByteReader(strings.NewReader(body)), func(event anthropicStreamEvent) {
			count++
			if event.Message != nil {
				id = event.Message.ID
			}
		})
		if err != nil || count != 2 || id != item.want {
			t.Errorf("prefix=%q id bytes=%x: count=%d id=%q error=%v, want two events and id=%q", item.prefix, []byte(item.id), count, id, err, item.want)
		}
	}
}

// The SDK completes a CR-terminated blank line immediately, without waiting
// for EOF or the next chunk to determine whether a following LF is present.
func TestOpenAICRFrameEmitsBeforeNextChunk(t *testing.T) {
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hello\"},\"finish_reason\":null}]}\r\r"))
		w.(http.Flusher).Flush()
		<-release
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\r\rdata: [DONE]\r\r"))
	}))
	defer server.Close()
	defer unblock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	model := testOpenAIModel()
	model.BaseURL = server.URL
	stream := StreamOpenAICompletions(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{APIKey: "fixture", Ctx: ctx})
	gotDelta := false
	for {
		event, ok := stream.Next(ctx)
		if !ok {
			break
		}
		if event.Type == EventTextDelta && event.Delta == "hello" {
			gotDelta = true
			break
		}
	}
	if !gotDelta {
		t.Fatal("CR-only frame waited for another network chunk before emitting its delta")
	}
	unblock()
	if _, err := stream.Result(ctx); err != nil {
		t.Fatal(err)
	}
}

// pi v1.4.0 api/anthropic-messages.ts consumeLine accepts CR boundaries too.
func TestAnthropicAcceptsCRSeparatedSSEEvents(t *testing.T) {
	body := "event: message_start\rdata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg\",\"role\":\"assistant\",\"content\":[]}}\r\r" +
		"event: message_stop\rdata: {\"type\":\"message_stop\"}\r\r"
	var types []string
	err := IterateAnthropicEvents(context.Background(), strings.NewReader(body), func(event anthropicStreamEvent) { types = append(types, event.Type) })
	if err != nil || !slices.Equal(types, []string{"message_start", "message_stop"}) {
		t.Fatalf("event types=%q error=%v, want both CR-separated events", types, err)
	}
}

// pi v1.4.0 api/openai-responses.ts uses the same OpenAI SDK line decoder.
func TestResponsesAcceptsCRSeparatedSSEEvents(t *testing.T) {
	body := strings.Join([]string{
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg","role":"assistant"}}`, "",
		`data: {"type":"response.output_text.delta","output_index":0,"delta":"hello"}`, "",
		`data: {"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"msg","role":"assistant","content":[{"type":"output_text","text":"hello"}]}}`, "",
		`data: {"type":"response.completed","response":{"id":"resp","status":"completed"}}`, "", "",
	}, "\r")
	message := &AssistantMessage{}
	err := ProcessResponsesStream(context.Background(), iotest.OneByteReader(strings.NewReader(body)), message, NewAssistantMessageEventStream(), testResponsesModel(), &OpenAIResponsesOptions{}, nil)
	if err != nil || len(message.Content) != 1 || message.Content[0].(TextContent).Text != "hello" || message.StopReason != StopStop {
		t.Fatalf("message=%+v error=%v, want hello/stop from CR-only SSE", message, err)
	}
}

// pi v1.4.0 api/openai-completions.ts uses OpenAI 7.19.0's streaming decoder,
// whose LineDecoder supports CR, LF and CRLF. The actual SDK returned "hello"
// for this CR-only fixture; ordinary LF and CRLF are controls.
func TestOpenAICompletionsAcceptsSSELineEndings(t *testing.T) {
	for _, ending := range []string{"\r", "\n", "\r\n"} {
		body := strings.Join([]string{
			`data: {"choices":[{"delta":{"content":"hello"},"finish_reason":null}]}`,
			"",
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			"", "data: [DONE]", "", "",
		}, ending)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(body))
		}))
		model := testOpenAIModel()
		model.BaseURL = server.URL
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		message, err := StreamOpenAICompletions(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{APIKey: "fixture"}).Result(ctx)
		cancel()
		server.Close()
		if err != nil || len(message.Content) != 1 || message.Content[0].(TextContent).Text != "hello" || message.StopReason != StopStop {
			t.Errorf("line ending=%q: message=%+v error=%v, want hello/stop", ending, message, err)
		}
	}
}

// pi v1.4.0's OpenAI adapter delegates to the SDK LineDecoder, which has no
// fixed event-line limit (openai/src/internal/decoders/line.ts).
func TestOpenAIChunkParserAcceptsLargeDataLine(t *testing.T) {
	payload := `{"choices":[{"delta":{"content":"` + strings.Repeat("x", 16*1024*1024) + `"}}]}`
	body := "data: " + payload + "\n\n"
	var emitted json.RawMessage
	err := iterateOpenAIChunks(context.Background(), strings.NewReader(body), func(raw json.RawMessage) {
		emitted = raw
	})
	if err != nil {
		t.Fatalf("iterateOpenAIChunks returned error for a valid large event: %v", err)
	}
	if len(emitted) != len(payload) {
		t.Fatalf("emitted payload length = %d, want %d", len(emitted), len(payload))
	}
}

// D753: the openai SDK's streaming loop compares `sse.data === '[DONE]'`
// (openai/core/streaming.mjs:100) with no trim, and its SSEDecoder strips at
// most one leading space after `data:` (streaming.mjs:625-636). A sentinel that
// carries trailing whitespace therefore does NOT end the stream there; it falls
// into `JSON.parse(sse.data)` and throws
// `Error reading response: malformed server-sent event JSON`.
func TestOpenAIChunkParserKeepsTheDoneSentinelExact(t *testing.T) {
	// The exact sentinel is unchanged.
	for _, body := range []string{"data: [DONE]\n\n", "data: [DONE]\r\n\r\n"} {
		called := false
		if err := iterateOpenAIChunks(context.Background(), strings.NewReader(body), func(json.RawMessage) { called = true }); err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if called {
			t.Fatalf("%q: the sentinel was emitted as data", body)
		}
	}
	// A padded sentinel is not the sentinel, so it falls into the JSON parse and
	// fails the response the way the SDK does.
	for _, body := range []string{"data: [DONE] \n\n", "data:  [DONE]\n\n", "data: [DONE]\t\n\n"} {
		err := iterateOpenAIChunks(context.Background(), strings.NewReader(body), func(json.RawMessage) {})
		if err == nil || err.Error() != "Error reading response: malformed server-sent event JSON." {
			t.Fatalf("%q: %v; the SDK does not treat it as the sentinel", body, err)
		}
	}
	// A JSON payload's own surrounding whitespace is still not significant to
	// this function: the SDK passes sse.data to JSON.parse, which tolerates it.
	var got []string
	body := "data: {\"a\": 1} \n\n"
	if err := iterateOpenAIChunks(context.Background(), strings.NewReader(body), func(raw json.RawMessage) {
		got = append(got, string(raw))
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !json.Valid([]byte(got[0])) {
		t.Fatalf("payload = %q", got)
	}
}

// D753: an event whose data is empty (`data:` with no payload, or one space)
// reaches JSON.parse("") in the SDK's streaming loop and throws
// `Error reading response: malformed server-sent event JSON.`
// (openai/core/streaming.mjs:105-109), so it fails the response instead of
// being skipped. The trailing flush path parses the same way.
func TestOpenAIChunkParserRejectsEmptyData(t *testing.T) {
	for _, body := range []string{
		"data:\n\n",
		"data: \n\n",
		"data:\n\ndata: {\"a\":1}\n\n",
		"data:",
		"data: ",
	} {
		err := iterateOpenAIChunks(context.Background(), strings.NewReader(body), func(json.RawMessage) {})
		if err == nil || err.Error() != "Error reading response: malformed server-sent event JSON." {
			t.Fatalf("%q: %v, want the SDK's malformed-JSON error", body, err)
		}
	}
}

// D753: the openai SDK parses each event with JSON.parse inside a try/catch
// that rethrows `Error reading response: malformed server-sent event JSON.`
// (openai/core/streaming.mjs:105-109). A malformed payload mid-stream therefore
// fails the whole response; it is not skipped.
func TestOpenAIChunkParserRejectsMalformedJSON(t *testing.T) {
	body := "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: garbage\n\ndata: [DONE]\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = writer.Write([]byte(body))
	}))
	defer server.Close()
	model := testOpenAIModel()
	model.BaseURL = server.URL
	stream := StreamOpenAICompletions(model, NormalizeContext(Context{}), &OpenAICompletionsOptions{APIKey: "test-key"})
	message, err := stream.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopError {
		t.Fatalf("stop reason = %q, want error", message.StopReason)
	}
	if message.ErrorMessage == nil || *message.ErrorMessage != "Error reading response: malformed server-sent event JSON." {
		t.Fatalf("error = %v", message.ErrorMessage)
	}
	// A non-object payload still parses, so the SDK skips it rather than throwing.
	for _, payload := range []string{"42", `"text"`, "true", "null", "[]"} {
		var got []string
		if err := iterateOpenAIChunks(context.Background(), strings.NewReader("data: "+payload+"\n\n"), func(raw json.RawMessage) {
			got = append(got, string(raw))
		}); err != nil {
			t.Fatalf("%q: %v", payload, err)
		}
		if len(got) != 1 {
			t.Fatalf("%q emitted %q", payload, got)
		}
	}
}
