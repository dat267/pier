package ai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests for api/bedrock-converse-stream.ts (message conversion, request
// construction, and the streaming event fold).

func bedrockTestModel(baseURL string) *Model {
	return &Model{
		ID: "anthropic.claude-sonnet-4-5-20250929-v1:0", Name: "Claude Sonnet 4.5",
		API: APIBedrockConverse, Provider: "amazon-bedrock", BaseURL: baseURL,
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 200000, MaxTokens: 8192,
		Cost: ModelCost{ModelCostRates: ModelCostRates{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}},
	}
}

// bedrockTestServer streams encoded event frames.
func bedrockTestServer(t *testing.T, frames [][]byte, capture *http.Request, body *map[string]any) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if capture != nil {
			*capture = *request
		}
		if body != nil {
			raw, _ := io.ReadAll(request.Body)
			_ = json.Unmarshal(raw, body)
		}
		writer.Header().Set("x-amzn-requestid", "req-1")
		writer.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		writer.WriteHeader(http.StatusOK)
		for _, frame := range frames {
			_, _ = writer.Write(frame)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func bedrockEventFrame(eventType string, payload any) []byte {
	encoded, _ := json.Marshal(payload)
	return buildAWSEventStreamMessage(nil, map[string]any{
		":message-type": "event",
		":event-type":   eventType,
		":content-type": "application/json",
	}, encoded)
}

// Claude on Bedrock rejects error tool results that contain anything but text,
// so their images follow all tool results of the turn (#10794).
func TestBedrockErrorToolResultImagesFollowToolResults(t *testing.T) {
	claude := &Model{ID: "anthropic.claude-sonnet-4-5-v1:0", Name: "Claude", Input: []string{"text", "image"}}
	messages, err := ConvertBedrockMessages(TranscriptContext{Messages: []Message{
		&ToolResultMessage{
			ToolCallID: "call-1", ToolName: "read", IsError: true,
			Content: UserContentList{
				TextContent{Text: "failed"},
				ImageContent{Data: "AAAA", MimeType: "image/png"},
			},
		},
	}}, claude, CacheRetentionNone, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 {
		t.Fatalf("messages = %#v", messages)
	}
	user, _ := messages[0].(map[string]any)
	blocks, _ := user["content"].([]any)
	// The text-only tool result, then the caption and the image.
	if len(blocks) != 3 {
		t.Fatalf("blocks = %#v", blocks)
	}
	result, _ := blocks[0].(map[string]any)["toolResult"].(map[string]any)
	content, _ := result["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("tool result content = %#v", content)
	}
	if note, _ := content[1].(map[string]any); note["text"] != "(image attached after the tool results)" {
		t.Fatalf("tool result note = %#v", content[1])
	}
	if caption, _ := blocks[1].(map[string]any); caption["text"] != "Images from the error result of tool call call-1 (read):" {
		t.Fatalf("caption = %#v", blocks[1])
	}
	if image, _ := blocks[2].(map[string]any); image["image"] == nil {
		t.Fatalf("image = %#v", blocks[2])
	}
}

func TestBedrockStreamFold(t *testing.T) {
	frames := [][]byte{
		bedrockEventFrame("messageStart", map[string]any{"role": "assistant"}),
		bedrockEventFrame("contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": "Hel"}}),
		bedrockEventFrame("contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": "lo"}}),
		bedrockEventFrame("contentBlockStop", map[string]any{"contentBlockIndex": 0}),
		bedrockEventFrame("contentBlockStart", map[string]any{"contentBlockIndex": 1, "start": map[string]any{"toolUse": map[string]any{"toolUseId": "call-1", "name": "read"}}}),
		bedrockEventFrame("contentBlockDelta", map[string]any{"contentBlockIndex": 1, "delta": map[string]any{"toolUse": map[string]any{"input": `{"pa`}}}),
		bedrockEventFrame("contentBlockDelta", map[string]any{"contentBlockIndex": 1, "delta": map[string]any{"toolUse": map[string]any{"input": `th":"a"}`}}}),
		bedrockEventFrame("contentBlockStop", map[string]any{"contentBlockIndex": 1}),
		bedrockEventFrame("contentBlockDelta", map[string]any{"contentBlockIndex": 2, "delta": map[string]any{"reasoningContent": map[string]any{"text": "think"}}}),
		bedrockEventFrame("contentBlockDelta", map[string]any{"contentBlockIndex": 2, "delta": map[string]any{"reasoningContent": map[string]any{"signature": "sig"}}}),
		bedrockEventFrame("contentBlockStop", map[string]any{"contentBlockIndex": 2}),
		bedrockEventFrame("messageStop", map[string]any{"stopReason": "tool_use"}),
		bedrockEventFrame("metadata", map[string]any{"usage": map[string]any{
			"inputTokens": 100, "outputTokens": 20, "cacheReadInputTokens": 30, "cacheWriteInputTokens": 10,
			"totalTokens": 160,
			"cacheDetails": []any{
				map[string]any{"ttl": "1h", "inputTokens": 4},
				map[string]any{"ttl": "5m", "inputTokens": 6},
			},
		}}),
	}
	var captured http.Request
	var payload map[string]any
	server := bedrockTestServer(t, frames, &captured, &payload)

	model := bedrockTestModel(server.URL)
	var providerEventCount int
	stream := StreamBedrockConverse(model, TranscriptContext{Messages: []Message{
		&SystemMessage{Content: StringOrBlocks{Text: "be helpful"}},
		&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
	}}, &BedrockOptions{
		APIKey: "bearer-token", Env: ProviderEnv{
			"AWS_ACCESS_KEY_ID": "AKID", "AWS_SECRET_ACCESS_KEY": "SECRET",
		},
		OnProviderStreamEvent: func(data json.RawMessage, eventModel *Model) {
			if eventModel != model || !json.Valid(data) {
				t.Errorf("provider callback data/model = %s/%p", data, eventModel)
			}
			providerEventCount++
		},
		BearerToken: "bearer-token",
		Reasoning:   ThinkHigh,
	})
	message, err := stream.Result(context.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.StopReason != StopToolUse || message.RawStopReason == nil || *message.RawStopReason != "tool_use" {
		t.Fatalf("message = %+v", message)
	}
	if providerEventCount != len(frames) {
		t.Fatalf("provider callback count = %d; want %d", providerEventCount, len(frames))
	}
	if len(message.Content) != 3 {
		t.Fatalf("content = %+v", message.Content)
	}
	if text, ok := message.Content[0].(TextContent); !ok || text.Text != "Hello" {
		t.Fatalf("text = %+v", message.Content[0])
	}
	call, ok := message.Content[1].(ToolCall)
	if !ok || call.ID != "call-1" || call.Name != "read" || string(call.Arguments) != `{"path":"a"}` {
		t.Fatalf("tool call = %+v", message.Content[1])
	}
	thinking, ok := message.Content[2].(ThinkingContent)
	if !ok || thinking.Thinking != "think" || thinking.ThinkingSignature == nil || *thinking.ThinkingSignature != "sig" {
		t.Fatalf("thinking = %+v", message.Content[2])
	}
	// Usage includes the one-hour cache write split.
	if message.Usage.Input != 100 || message.Usage.Output != 20 || message.Usage.CacheRead != 30 ||
		message.Usage.CacheWrite != 10 || message.Usage.TotalTokens != 160 {
		t.Fatalf("usage = %+v", message.Usage)
	}
	if message.Usage.CacheWrite1h == nil || *message.Usage.CacheWrite1h != 4 {
		t.Fatalf("cacheWrite1h = %v", message.Usage.CacheWrite1h)
	}
	// Cost is computed from the model rates; only assert it is additive.
	if message.Usage.Cost.Total != message.Usage.Cost.Input+message.Usage.Cost.Output+
		message.Usage.Cost.CacheRead+message.Usage.Cost.CacheWrite {
		t.Fatalf("cost = %+v", message.Usage.Cost)
	}

	// Bearer auth is used instead of SigV4 and the request shape is right.
	if captured.Header.Get("Authorization") != "Bearer bearer-token" {
		t.Fatalf("authorization = %q", captured.Header.Get("Authorization"))
	}
	if !strings.HasSuffix(captured.URL.Path, "/model/"+model.ID+"/converse-stream") {
		t.Fatalf("path = %s", captured.URL.Path)
	}
	// The AWS SDK binds modelId to the HTTP path, not the JSON body.
	if _, exists := payload["modelId"]; exists {
		t.Fatalf("payload = %#v", payload)
	}
	system, ok := payload["system"].([]any)
	if !ok || len(system) == 0 {
		t.Fatalf("payload = %#v", payload["system"])
	}
	// The Claude model gets a cache point on the system prompt.
	if point, _ := system[len(system)-1].(map[string]any)["cachePoint"].(map[string]any); point["type"] != "default" {
		t.Fatalf("system = %#v", system)
	}
	additional, _ := payload["additionalModelRequestFields"].(map[string]any)
	if additional["thinking"] == nil {
		t.Fatalf("payload = %#v", payload["additionalModelRequestFields"])
	}
}

func TestBedrockStreamSigV4AndErrors(t *testing.T) {
	frames := [][]byte{bedrockEventFrame("messageStart", map[string]any{"role": "assistant"})}
	var captured http.Request
	server := bedrockTestServer(t, frames, &captured, nil)

	model := bedrockTestModel(server.URL)
	stream := StreamBedrockConverse(model, TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{Env: ProviderEnv{
		"AWS_ACCESS_KEY_ID": "AKID", "AWS_SECRET_ACCESS_KEY": "SECRET", "AWS_REGION": "us-west-2",
	}})
	message, err := stream.Result(context.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	// The stream ended without a stop reason after the start event.
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		!strings.Contains(*message.ErrorMessage, "without a stop reason") {
		t.Fatalf("message = %+v", message)
	}
	// SigV4 signed the request with the configured region.
	authorization := captured.Header.Get("Authorization")
	if !strings.HasPrefix(authorization, "AWS4-HMAC-SHA256 Credential=AKID/") ||
		!strings.Contains(authorization, "/us-west-2/bedrock/aws4_request") {
		t.Fatalf("authorization = %q", authorization)
	}

	// A modeled exception event maps through the error prefixes and records the
	// failure diagnostic.
	exceptionFrames := [][]byte{
		bedrockEventFrame("messageStart", map[string]any{"role": "assistant"}),
		buildAWSEventStreamMessage(nil, map[string]any{
			":message-type":   "exception",
			":exception-type": "ThrottlingException",
			":content-type":   "application/json",
		}, []byte(`{"message":"rate exceeded"}`)),
	}
	exceptionServer := bedrockTestServer(t, exceptionFrames, nil, nil)
	stream = StreamBedrockConverse(bedrockTestModel(exceptionServer.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{BearerToken: "token"})
	message, _ = stream.Result(context.Background())
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		!strings.Contains(*message.ErrorMessage, "Throttling error: rate exceeded") {
		t.Fatalf("message = %+v", message)
	}
	if len(message.Diagnostics) != 1 || message.Diagnostics[0].Type != "bedrock_response_failure" {
		t.Fatalf("diagnostics = %+v", message.Diagnostics)
	}
	details := string(message.Diagnostics[0].Details)
	if !strings.Contains(details, `"errorCode":"ThrottlingException"`) ||
		!strings.Contains(details, `"requestId":"req-1"`) {
		t.Fatalf("details = %s", details)
	}

	// An unmodeled JSON service error uses the SDK's Unknown prefix and body message.
	failing := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("x-amzn-requestid", "req-2")
		writer.WriteHeader(http.StatusForbidden)
		_, _ = writer.Write([]byte(`{"message":"no access"}`))
	}))
	defer failing.Close()
	stream = StreamBedrockConverse(bedrockTestModel(failing.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{BearerToken: "token"})
	message, _ = stream.Result(context.Background())
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		*message.ErrorMessage != "Unknown: no access" {
		t.Fatalf("message = %+v", message)
	}
}

func TestBedrockStreamRedactedReasoning(t *testing.T) {
	// Encrypted reasoning arrives as opaque bytes and is replayed as
	// redactedContent with a base64 signature.
	redacted := []byte{1, 2, 3}
	frames := [][]byte{
		bedrockEventFrame("messageStart", map[string]any{"role": "assistant"}),
		bedrockEventFrame("contentBlockDelta", map[string]any{"contentBlockIndex": 0,
			"delta": map[string]any{"reasoningContent": map[string]any{"redactedContent": base64.StdEncoding.EncodeToString(redacted)}}}),
		bedrockEventFrame("contentBlockStop", map[string]any{"contentBlockIndex": 0}),
		bedrockEventFrame("messageStop", map[string]any{"stopReason": "end_turn"}),
	}
	server := bedrockTestServer(t, frames, nil, nil)
	stream := StreamBedrockConverse(bedrockTestModel(server.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{BearerToken: "token"})
	message, _ := stream.Result(context.Background())
	if message.StopReason != StopStop || len(message.Content) != 1 {
		t.Fatalf("message = %+v", message)
	}
	thinking, ok := message.Content[0].(ThinkingContent)
	if !ok || !thinking.Redacted || thinking.Thinking != "[Reasoning redacted]" {
		t.Fatalf("thinking = %+v", message.Content[0])
	}
	if thinking.ThinkingSignature == nil || *thinking.ThinkingSignature != base64.StdEncoding.EncodeToString(redacted) {
		t.Fatalf("signature = %v", thinking.ThinkingSignature)
	}

	// The stored signature replays as redactedContent, and a non-base64
	// signature is dropped rather than failing the request.
	body := map[string]any{}
	replayServer := bedrockTestServer(t, nil, nil, &body)
	replayModel := bedrockTestModel(replayServer.URL)
	stream = StreamBedrockConverse(replayModel, TranscriptContext{Messages: []Message{
		&AssistantMessage{
			Provider: replayModel.Provider, API: replayModel.API, Model: replayModel.ID,
			Content: ContentList{ThinkingContent{
				Thinking: "[Reasoning redacted]", Redacted: true,
				ThinkingSignature: new(base64.StdEncoding.EncodeToString(redacted)),
			}},
		},
	}}, &BedrockOptions{BearerToken: "token"})
	_, _ = stream.Result(context.Background())
	messages, _ := body["messages"].([]any)
	first, _ := messages[0].(map[string]any)
	blocks, _ := first["content"].([]any)
	block, _ := blocks[0].(map[string]any)
	reasoningContent, _ := block["reasoningContent"].(map[string]any)
	// Go marshals []byte as base64, which is the AWS blob encoding.
	encodedRedacted, _ := reasoningContent["redactedContent"].(string)
	if encodedRedacted != base64.StdEncoding.EncodeToString(redacted) {
		t.Fatalf("payload = %#v", body)
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts sends
// through BedrockRuntimeClient, whose Smithy standard retry strategy retries a
// retryable HTTP failure up to the default 3 attempts and reports every
// response through addResponseHeadersMiddleware.
func TestBedrockDefaultRetriesHTTPFailure(t *testing.T) {
	stubBedrockRetryHooks(t)
	var requests atomic.Int32
	requestHeaders := make(chan http.Header, 3)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		requestHeaders <- request.Header.Clone()
		writer.Header().Set("content-type", "application/json")
		writer.WriteHeader(http.StatusInternalServerError)
		_, _ = writer.Write([]byte(`{"message":"boom"}`))
	}))
	defer server.Close()
	var statuses []int
	message, err := StreamBedrockConverse(bedrockTestModel(server.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{
		BearerToken: "token",
		OnResponse: func(response ProviderResponse, _ *Model) {
			statuses = append(statuses, response.Status)
		},
	}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 3 {
		t.Fatalf("requests = %d, want 3 (default AWS_MAX_ATTEMPTS)", got)
	}
	if len(statuses) != 3 || statuses[0] != 500 || statuses[1] != 500 || statuses[2] != 500 {
		t.Fatalf("onResponse statuses = %v, want three 500 reports", statuses)
	}
	var invocationIDs []string
	var retryHeaders []string
	for range 3 {
		headers := <-requestHeaders
		invocationIDs = append(invocationIDs, headers.Get("amz-sdk-invocation-id"))
		retryHeaders = append(retryHeaders, headers.Get("amz-sdk-request"))
	}
	if len(invocationIDs) != 3 || !isUUID(invocationIDs[0]) ||
		invocationIDs[0] != invocationIDs[1] || invocationIDs[1] != invocationIDs[2] {
		t.Fatalf("invocation ids = %v, want one stable v4 UUID across retries", invocationIDs)
	}
	if want := []string{"attempt=1; max=3", "attempt=2; max=3", "attempt=3; max=3"}; !slices.Equal(retryHeaders, want) {
		t.Fatalf("amz-sdk-request headers = %v, want %v", retryHeaders, want)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != "Unknown: boom" {
		t.Fatalf("message = %+v, want Unknown: boom", message)
	}
}

// isolateBedrockRetryEnv pins the AWS retry environment so a developer's
// profile or env cannot change the retry tests' expected defaults.
func isolateBedrockRetryEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"AWS_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_MAX_ATTEMPTS",
		"AWS_RETRY_MODE", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE",
		"SMITHY_NEW_RETRIES_2026",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("HOME", t.TempDir())
}

func stubBedrockRetryHooks(t *testing.T) *[]int64 {
	t.Helper()
	isolateBedrockRetryEnv(t)
	previousSleep := bedrockRetrySleep
	previousRandom := bedrockRetryRandom
	previousNow := bedrockRetryNow
	delays := []int64{}
	bedrockRetrySleep = func(ctx context.Context, delayMS int64) error {
		delays = append(delays, delayMS)
		return nil
	}
	bedrockRetryRandom = func() float64 { return 0.5 }
	fixedNow := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	bedrockRetryNow = func() time.Time { return fixedNow }
	t.Cleanup(func() {
		bedrockRetrySleep = previousSleep
		bedrockRetryRandom = previousRandom
		bedrockRetryNow = previousNow
	})
	return &delays
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts sends
// through BedrockRuntimeClient, whose @smithy/core service-error-classification
// and StandardRetryStrategy decide retryability and backoff for HTTP statuses
// and modeled AWS exception names.
func TestBedrockRetriesClassifyHTTPFailures(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		headers      map[string]string
		body         string
		wantRequests int
		wantDelays   []int64
	}{
		{name: "500 transient", status: 500, body: `{"message":"boom"}`, wantRequests: 3, wantDelays: []int64{50, 100}},
		{name: "502 transient", status: 502, body: `{"message":"boom"}`, wantRequests: 3, wantDelays: []int64{50, 100}},
		{name: "503 transient despite validation type", status: 503, headers: map[string]string{"x-amzn-errortype": "ValidationException"}, body: `{"message":"bad"}`, wantRequests: 3, wantDelays: []int64{50, 100}},
		{name: "504 transient", status: 504, body: `{"message":"boom"}`, wantRequests: 3, wantDelays: []int64{50, 100}},
		{name: "501 server error not retryable", status: 501, body: `{"message":"nope"}`, wantRequests: 1},
		{name: "400 validation not retryable", status: 400, headers: map[string]string{"x-amzn-errortype": "ValidationException"}, body: `{"message":"bad"}`, wantRequests: 1},
		{name: "400 throttling header retries", status: 400, headers: map[string]string{"x-amzn-errortype": "ThrottlingException"}, body: `{"message":"slow"}`, wantRequests: 3, wantDelays: []int64{250, 500}},
		{name: "400 limit exceeded throttles", status: 400, headers: map[string]string{"x-amzn-errortype": "LimitExceededException"}, body: `{"message":"limit"}`, wantRequests: 3, wantDelays: []int64{250, 500}},
		{name: "400 model not ready retryable trait", status: 400, headers: map[string]string{"x-amzn-errortype": "ModelNotReadyException"}, body: `{"message":"not ready"}`, wantRequests: 3, wantDelays: []int64{50, 100}},
		{name: "400 model timeout not retryable", status: 400, headers: map[string]string{"x-amzn-errortype": "ModelTimeoutException"}, body: `{"message":"timeout"}`, wantRequests: 1},
		{name: "400 internal server type not retryable", status: 400, headers: map[string]string{"x-amzn-errortype": "InternalServerException"}, body: `{"message":"internal"}`, wantRequests: 1},
		{name: "403 access denied not retryable", status: 403, body: `{"message":"denied"}`, wantRequests: 1},
		{name: "429 throttles by status", status: 429, body: `{"message":"slow"}`, wantRequests: 3, wantDelays: []int64{250, 500}},
		{name: "500 throttling type uses throttle backoff", status: 500, headers: map[string]string{"x-amzn-errortype": "ThrottlingException"}, body: `{"message":"slow"}`, wantRequests: 3, wantDelays: []int64{250, 500}},
		{name: "500 internal server retries by status", status: 500, headers: map[string]string{"x-amzn-errortype": "InternalServerException"}, body: `{"message":"internal"}`, wantRequests: 3, wantDelays: []int64{50, 100}},
		{name: "body namespaced throttling type", status: 400, headers: map[string]string{"content-type": "application/json"}, body: `{"__type":"com.amazon#ThrottlingException","message":"slow"}`, wantRequests: 3, wantDelays: []int64{250, 500}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			delays := stubBedrockRetryHooks(t)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requests.Add(1)
				for name, value := range test.headers {
					writer.Header().Set(name, value)
				}
				writer.WriteHeader(test.status)
				_, _ = writer.Write([]byte(test.body))
			}))
			defer server.Close()
			var statuses []int
			message, err := StreamBedrockConverse(bedrockTestModel(server.URL), TranscriptContext{Messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
			}}, &BedrockOptions{
				BearerToken: "token",
				OnResponse: func(response ProviderResponse, _ *Model) {
					statuses = append(statuses, response.Status)
				},
			}).Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if got := int(requests.Load()); got != test.wantRequests {
				t.Fatalf("requests = %d, want %d", got, test.wantRequests)
			}
			wantStatuses := make([]int, test.wantRequests)
			for i := range wantStatuses {
				wantStatuses[i] = test.status
			}
			if !slices.Equal(statuses, wantStatuses) {
				t.Fatalf("onResponse statuses = %v, want %v", statuses, wantStatuses)
			}
			if !slices.Equal(*delays, test.wantDelays) {
				t.Fatalf("retry delays = %v, want %v", *delays, test.wantDelays)
			}
			if message.StopReason != StopError {
				t.Fatalf("stopReason = %s, want error", message.StopReason)
			}
		})
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts relies on
// the SDK middleware's parseRetryAfterHeader and StandardRetryStrategy Retry-After
// clamp (delay + 5s).
func TestBedrockRetryDelayHonorsRetryAfter(t *testing.T) {
	futureDate := "Fri, 02 Jan 2026 03:04:07 GMT"
	tests := []struct {
		name       string
		headers    map[string]string
		wantDelays []int64
	}{
		{name: "retry-after zero keeps backoff", headers: map[string]string{"Retry-After": "0"}, wantDelays: []int64{50, 100}},
		{name: "retry-after seconds", headers: map[string]string{"Retry-After": "1"}, wantDelays: []int64{1000, 1000}},
		{name: "retry-after fractional seconds", headers: map[string]string{"Retry-After": "1.5"}, wantDelays: []int64{1500, 1500}},
		{name: "retry-after caps at delay plus five seconds", headers: map[string]string{"Retry-After": "600"}, wantDelays: []int64{5050, 5100}},
		{name: "retry-after future http date", headers: map[string]string{"Retry-After": futureDate}, wantDelays: []int64{2000, 2000}},
		{name: "retry-after gmt value suffix", headers: map[string]string{"Retry-After": "Fri, 02 Jan 2026 03:04:05 GMT, 2"}, wantDelays: []int64{2000, 2000}},
		{name: "retry-after past date keeps backoff", headers: map[string]string{"Retry-After": "Wed, 21 Oct 2015 07:28:00 GMT"}, wantDelays: []int64{50, 100}},
		{name: "retry-after invalid ignored", headers: map[string]string{"Retry-After": "bogus"}, wantDelays: []int64{50, 100}},
		{name: "x-amz-retry-after milliseconds", headers: map[string]string{"X-Amz-Retry-After": "2000"}, wantDelays: []int64{2000, 2000}},
		{name: "x-amz-retry-after below backoff", headers: map[string]string{"X-Amz-Retry-After": "50"}, wantDelays: []int64{50, 100}},
		{name: "x-amz-retry-after invalid ignored", headers: map[string]string{"X-Amz-Retry-After": "nope"}, wantDelays: []int64{50, 100}},
		{name: "invalid retry-after skips x-amz header", headers: map[string]string{"Retry-After": "bogus", "X-Amz-Retry-After": "2000"}, wantDelays: []int64{50, 100}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			delays := stubBedrockRetryHooks(t)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requests.Add(1)
				for name, value := range test.headers {
					writer.Header().Set(name, value)
				}
				writer.Header().Set("content-type", "application/json")
				writer.WriteHeader(http.StatusInternalServerError)
				_, _ = writer.Write([]byte(`{"message":"boom"}`))
			}))
			defer server.Close()
			message, err := StreamBedrockConverse(bedrockTestModel(server.URL), TranscriptContext{Messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
			}}, &BedrockOptions{BearerToken: "token"}).Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if got := requests.Load(); got != 3 {
				t.Fatalf("requests = %d, want 3", got)
			}
			if !slices.Equal(*delays, test.wantDelays) {
				t.Fatalf("retry delays = %v, want %v", *delays, test.wantDelays)
			}
			if message.StopReason != StopError {
				t.Fatalf("stopReason = %s, want error", message.StopReason)
			}
		})
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts uses the
// SDK StandardRetryStrategy token bucket (500 initial tokens, 10 for TRANSIENT,
// 5 for THROTTLING under the legacy mapping).
func TestBedrockRetryTokenBucketLimitsAttempts(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		header       string
		maxAttempts  string
		wantRequests int
	}{
		{name: "transient costs ten tokens", status: 500, maxAttempts: "1000", wantRequests: 51},
		{name: "throttling costs five tokens", status: 400, header: "ThrottlingException", maxAttempts: "1000", wantRequests: 101},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			delays := stubBedrockRetryHooks(t)
			t.Setenv("AWS_MAX_ATTEMPTS", test.maxAttempts)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requests.Add(1)
				if test.header != "" {
					writer.Header().Set("x-amzn-errortype", test.header)
				}
				writer.Header().Set("content-type", "application/json")
				writer.WriteHeader(test.status)
				_, _ = writer.Write([]byte(`{"message":"boom"}`))
			}))
			defer server.Close()
			message, err := StreamBedrockConverse(bedrockTestModel(server.URL), TranscriptContext{Messages: []Message{
				&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
			}}, &BedrockOptions{BearerToken: "token"}).Result(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if got := int(requests.Load()); got != test.wantRequests {
				t.Fatalf("requests = %d, want %d", got, test.wantRequests)
			}
			if len(*delays) != test.wantRequests-1 {
				t.Fatalf("sleeps = %d, want %d", len(*delays), test.wantRequests-1)
			}
			if message.StopReason != StopError {
				t.Fatalf("stopReason = %s, want error", message.StopReason)
			}
		})
	}
}

// pi v1.10.0 23b38e60d packages/ai/src/api/bedrock-converse-stream.ts sends
// through BedrockRuntimeClient, whose Node transport errors classified by the
// SDK service-error-classification retry up to AWS_MAX_ATTEMPTS.
func TestBedrockRetryTransportErrorsRetry(t *testing.T) {
	delays := stubBedrockRetryHooks(t)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {}))
	serverURL := server.URL
	server.Close()
	message, err := StreamBedrockConverse(bedrockTestModel(serverURL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{BearerToken: "token"}).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(*delays) != 2 {
		t.Fatalf("retry sleeps = %d, want 2 for three transport attempts: %v", len(*delays), *delays)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage == "" {
		t.Fatalf("message = %+v, want a transport error", message)
	}
}

func TestBedrockMessageStartValidation(t *testing.T) {
	frames := [][]byte{bedrockEventFrame("messageStart", map[string]any{"role": "user"})}
	server := bedrockTestServer(t, frames, nil, nil)
	stream := StreamBedrockConverse(bedrockTestModel(server.URL), TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &BedrockOptions{BearerToken: "token"})
	message, _ := stream.Result(context.Background())
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		!strings.Contains(*message.ErrorMessage, "Unexpected assistant message start") {
		t.Fatalf("message = %+v", message)
	}
}

func (c staticAuthContext) Env(name string) (string, bool) {
	value, ok := c[name]
	return value, ok && value != ""
}

func (c staticAuthContext) FileExists(string) bool { return false }

// pi v1.4.0 (4a080252), api/bedrock-converse-stream.ts wraps payload, response
// and provider-event callbacks in the stream's try/catch. A host callback error
// fails this stream rather than terminating the application. Re-exec isolates
// the previously unrecovered provider-goroutine panic from the test runner.
func TestBedrockCallbackFailuresStayInStream(t *testing.T) {
	const probeEnv = "PIER_TEST_BEDROCK_CALLBACK_FAILURE"
	if mode := os.Getenv(probeEnv); mode != "" {
		frames := [][]byte{
			bedrockEventFrame("messageStart", map[string]any{"role": "assistant"}),
			bedrockEventFrame("messageStop", map[string]any{"stopReason": "end_turn"}),
		}
		server := bedrockTestServer(t, frames, nil, nil)
		options := &BedrockOptions{
			APIKey: "test-key", Env: ProviderEnv{"AWS_REGION": "us-east-1"},
			BearerToken: "test-key",
		}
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
		message, err := StreamBedrockConverse(bedrockTestModel(server.URL), helloUserContext(), options).Result(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if mode == "control" {
			if message.StopReason != StopStop {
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
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBedrockCallbackFailuresStayInStream$", "-test.timeout=10s")
			command.Env = append(os.Environ(), probeEnv+"="+mode)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("callback %s terminated the process: %v\n%s", mode, err, output)
			}
		})
	}
}
