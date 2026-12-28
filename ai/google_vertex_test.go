package ai

import (
	ctxpkg "context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests keyed to packages/ai/test/google-vertex-api-key-resolution.test.ts and
// the Vertex transport contract in api/google-vertex.ts.

func vertexSSEServer(t *testing.T, capture *http.Request, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if capture != nil {
			*capture = *request
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server
}

const vertexStreamBody = `data: {"responseId":"vertex-response-id","candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}

`

func TestVertexRequestURLLayout(t *testing.T) {
	// The generated Vertex base URL is a {location} template.
	model := &Model{
		ID: "gemini-3-flash-preview", API: APIGoogleVertex, Provider: "google-vertex",
		BaseURL: "https://{location}-aiplatform.googleapis.com",
	}
	requestURL, err := VertexRequestURL(model, "test-project", "us-central1")
	if err != nil {
		t.Fatal(err)
	}
	want := "https://us-central1-aiplatform.googleapis.com/v1/projects/test-project/locations/us-central1/publishers/google/models/gemini-3-flash-preview:streamGenerateContent?alt=sse"
	if requestURL != want {
		t.Fatalf("url = %s", requestURL)
	}

	// A custom base URL is honored, the API version is appended, and the
	// projects/<project>/locations/<location> prefix is dropped: the reference
	// sets baseUrlResourceScope = COLLECTION for a custom base URL, and
	// shouldPrependVertexProjectPath returns false for it (@google/genai).
	custom := *model
	custom.BaseURL = "https://proxy.example.com"
	requestURL, _ = VertexRequestURL(&custom, "test-project", "us-central1")
	want = "https://proxy.example.com/v1/publishers/google/models/gemini-3-flash-preview:streamGenerateContent?alt=sse"
	if requestURL != want {
		t.Fatalf("custom url = %s, want %s", requestURL, want)
	}

	// A base URL that already carries an API version is not duplicated, and the
	// project prefix stays off.
	withVersion := *model
	withVersion.BaseURL = "https://proxy.example.com/v1/projects/test-project/locations/global"
	requestURL, _ = VertexRequestURL(&withVersion, "test-project", "us-central1")
	want = "https://proxy.example.com/v1/projects/test-project/locations/global/publishers/google/models/gemini-3-flash-preview:streamGenerateContent?alt=sse"
	if requestURL != want {
		t.Fatalf("versioned custom url = %s, want %s", requestURL, want)
	}
	if strings.Contains(requestURL, "/v1/v1/") {
		t.Fatalf("duplicated api version: %s", requestURL)
	}

	// Without a project or location the prefix is omitted too: the SDK prepends
	// it only when both are set.
	noProject := *model
	noProject.BaseURL = ""
	requestURL, _ = VertexRequestURL(&noProject, "", "")
	want = "https://aiplatform.googleapis.com/v1/publishers/google/models/gemini-3-flash-preview:streamGenerateContent?alt=sse"
	if requestURL != want {
		t.Fatalf("unscoped url = %s, want %s", requestURL, want)
	}

	// A whitespace-only override behaves like no custom base URL.
	blankOverride := *model
	blankOverride.BaseURL = "\uFEFF"
	requestURL, err = VertexRequestURL(&blankOverride, "p", "us-central1")
	if err != nil || !strings.HasPrefix(requestURL, "https://aiplatform.googleapis.com/v1/projects/p/") {
		t.Fatalf("blank override URL = %q, err = %v; want default Vertex endpoint", requestURL, err)
	}

	// Without a base URL the global endpoint is used.
	plain := *model
	plain.BaseURL = ""
	requestURL, _ = VertexRequestURL(&plain, "p", "us-central1")
	if !strings.HasPrefix(requestURL, "https://aiplatform.googleapis.com/v1/projects/p/") {
		t.Fatalf("url = %s", requestURL)
	}
}

func TestResolveVertexAPIKey(t *testing.T) {
	cases := map[string]string{
		"AIzaSyRealKey":          "AIzaSyRealKey",
		"  AIzaSyRealKey  ":      "AIzaSyRealKey",
		"<authenticated>":        "",
		"gcp-vertex-credentials": "",
		"\uFEFF":                 "",
		"":                       "",
	}
	for input, want := range cases {
		if got := ResolveVertexAPIKey(input); got != want {
			t.Errorf("ResolveVertexAPIKey(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestVertexStreamWithAPIKey(t *testing.T) {
	var captured http.Request
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		captured = *request
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(vertexStreamBody))
	}))
	defer server.Close()

	model := &Model{
		ID: "gemini-3-flash-preview", API: APIGoogleVertex, Provider: "google-vertex",
		BaseURL: server.URL, ContextWindow: 1000, MaxTokens: 100,
	}
	context := TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
	}}
	stream := StreamGoogleVertex(model, context, &GoogleVertexOptions{
		APIKey:   "AIzaSyRealKey",
		Project:  "test-project",
		Location: "us-central1",
	})
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.API != APIGoogleVertex || message.Model != "gemini-3-flash-preview" {
		t.Fatalf("message = %+v", message)
	}
	if len(message.Content) != 1 {
		t.Fatalf("content = %+v", message.Content)
	}
	if text, ok := message.Content[0].(TextContent); !ok || text.Text != "ok" {
		t.Fatalf("content = %+v", message.Content)
	}
	if captured.Header.Get("x-goog-api-key") != "AIzaSyRealKey" {
		t.Fatalf("api key header = %q", captured.Header.Get("x-goog-api-key"))
	}
	if captured.Header.Get("Authorization") != "" {
		t.Fatalf("unexpected authorization header: %q", captured.Header.Get("Authorization"))
	}
	// Reference: @google/genai 2.21.0 tModel uses Express-mode publisher
	// paths for API-key clients, even when project/location are supplied.
	if captured.URL.Path != "/v1/publishers/google/models/gemini-3-flash-preview:streamGenerateContent" {
		t.Fatalf("url = %s", captured.URL.String())
	}
}

func TestVertexStreamUsesADCRefreshToken(t *testing.T) {
	// The token endpoint mints a bearer token for an authorized-user file.
	var tokenRequests int
	tokenServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		tokenRequests++
		if err := request.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if request.Form.Get("grant_type") != "refresh_token" ||
			request.Form.Get("refresh_token") != "refresh-token" ||
			request.Form.Get("client_id") != "client-id" {
			t.Errorf("token request form = %#v", request.Form)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"adc-token","expires_in":3600}`))
	}))
	defer tokenServer.Close()

	credentialsPath := filepath.Join(t.TempDir(), "adc.json")
	credentials := map[string]any{
		"type": "authorized_user", "client_id": "client-id", "client_secret": "client-secret",
		"refresh_token": "refresh-token", "token_uri": tokenServer.URL,
	}
	encoded, _ := json.Marshal(credentials)
	if err := os.WriteFile(credentialsPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credentialsPath)
	// The cache is keyed by path; clear it so repeated runs are deterministic.
	vertexTokenCache.mu.Lock()
	vertexTokenCache.entries = map[string]cachedVertexToken{}
	vertexTokenCache.mu.Unlock()

	var captured http.Request
	modelServer := vertexSSEServer(t, &captured, vertexStreamBody)
	model := &Model{
		ID: "gemini-3-flash-preview", API: APIGoogleVertex, Provider: "google-vertex",
		BaseURL: modelServer.URL, ContextWindow: 1000, MaxTokens: 100,
	}
	context := TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
	}}
	// The ADC marker falls back to credentials instead of sending an API key.
	stream := StreamGoogleVertex(model, context, &GoogleVertexOptions{
		APIKey:   GCPVertexCredentialsMarker,
		Project:  "test-project",
		Location: "us-central1",
	})
	if _, err := stream.Result(ctxpkg.Background()); err != nil {
		t.Fatalf("err = %v", err)
	}
	if captured.Header.Get("Authorization") != "Bearer adc-token" {
		t.Fatalf("authorization = %q", captured.Header.Get("Authorization"))
	}
	if captured.Header.Get("x-goog-api-key") != "" {
		t.Fatalf("unexpected api key header: %q", captured.Header.Get("x-goog-api-key"))
	}
	if tokenRequests != 1 {
		t.Fatalf("token requests = %d", tokenRequests)
	}
}

// Pinned google-vertex.ts constructs a fresh GoogleGenAI per stream; its ADC
// client rereads an authorized-user key file when credentials are rotated.
func TestVertexAuthorizedUserCredentialRotationInvalidatesTokenCache(t *testing.T) {
	vertexTokenCache.mu.Lock()
	vertexTokenCache.entries = map[string]cachedVertexToken{}
	vertexTokenCache.mu.Unlock()

	requests := make(chan string, 2)
	tokenServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if err := request.ParseForm(); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		refreshToken := request.Form.Get("refresh_token")
		requests <- refreshToken
		accessToken := "access-one"
		if refreshToken == "refresh-two" {
			accessToken = "access-two"
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"expires_in":3600,"access_token":"` + accessToken + `"}`))
	}))
	defer tokenServer.Close()

	credentialsPath := filepath.Join(t.TempDir(), "adc.json")
	writeCredentials := func(refreshToken string) {
		t.Helper()
		credentials, err := json.Marshal(map[string]string{
			"type": "authorized_user", "client_id": "client-id", "client_secret": "client-secret",
			"refresh_token": refreshToken, "token_uri": tokenServer.URL,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(credentialsPath, credentials, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeCredentials("refresh-one")
	env := ProviderEnv{"GOOGLE_APPLICATION_CREDENTIALS": credentialsPath}
	first, err := vertexAccessToken(ctxpkg.Background(), env)
	if err != nil || first != "access-one" {
		t.Fatalf("first token = %q err = %v", first, err)
	}
	if got := <-requests; got != "refresh-one" {
		t.Fatalf("first refresh token = %q", got)
	}

	writeCredentials("refresh-two")
	second, err := vertexAccessToken(ctxpkg.Background(), env)
	if err != nil || second != "access-two" {
		t.Fatalf("rotated token = %q err = %v; want access-two", second, err)
	}
	if got := <-requests; got != "refresh-two" {
		t.Fatalf("second refresh token = %q; want refresh-two", got)
	}
}

func TestVertexExplicitEmptyAPIKeyDoesNotFallBackToEnv(t *testing.T) {
	t.Setenv("GOOGLE_CLOUD_API_KEY", "AIzaSyAmbient")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "missing-adc.json"))
	t.Setenv("GCE_METADATA_HOST", "127.0.0.1:1")
	vertexTokenCache.mu.Lock()
	vertexTokenCache.entries = map[string]cachedVertexToken{}
	vertexTokenCache.mu.Unlock()
	model := &Model{ID: "gemini-3-flash-preview", API: APIGoogleVertex, Provider: "google-vertex",
		BaseURL: "https://example.invalid", ContextWindow: 1000, MaxTokens: 100}
	context := TranscriptContext{Messages: []Message{&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1}}}
	stream := StreamGoogleVertex(model, context, &GoogleVertexOptions{
		APIKey: "", APIKeySet: true, Project: "test-project", Location: "us-central1",
	})
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		!strings.Contains(*message.ErrorMessage, "could not read Google credentials") {
		t.Fatalf("message error = %q; want ADC lookup, not GOOGLE_CLOUD_API_KEY fallback", *message.ErrorMessage)
	}
}

func TestVertexStreamRequiresProjectAndLocation(t *testing.T) {
	model := &Model{
		ID: "gemini-3-flash-preview", API: APIGoogleVertex, Provider: "google-vertex",
		BaseURL: "https://{location}-aiplatform.googleapis.com",
	}
	context := TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("GCLOUD_PROJECT", "")
	t.Setenv("GOOGLE_CLOUD_LOCATION", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("GCE_METADATA_HOST", "127.0.0.1:1")

	stream := StreamGoogleVertex(model, context, &GoogleVertexOptions{})
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil ||
		!strings.Contains(*message.ErrorMessage, "Vertex AI requires a project ID") {
		t.Fatalf("message = %+v", message)
	}

	// With a project but no location the location message is reported.
	stream = StreamGoogleVertex(model, context, &GoogleVertexOptions{Project: "test-project"})
	message, err = stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.ErrorMessage == nil || !strings.Contains(*message.ErrorMessage, "Vertex AI requires a location") {
		t.Fatalf("message = %+v", message)
	}
}

func TestVertexStreamServiceAccountCredentialsUnsupported(t *testing.T) {
	credentialsPath := filepath.Join(t.TempDir(), "sa.json")
	if err := os.WriteFile(credentialsPath, []byte(`{"type":"service_account","client_email":"a@b.iam.gserviceaccount.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credentialsPath)
	vertexTokenCache.mu.Lock()
	vertexTokenCache.entries = map[string]cachedVertexToken{}
	vertexTokenCache.mu.Unlock()

	if _, err := vertexAccessToken(ctxpkg.Background(), nil); err == nil ||
		!strings.Contains(err.Error(), "service-account key files are not supported") {
		t.Fatalf("err = %v", err)
	}
}

// pi v1.4.0 google-vertex.ts uses GoogleGenAI's ADC flow; its pinned
// google-auth-library computes expiry_date as Date.now() + expires_in * 1000.
func TestVertexMetadataTokenLargeExpiryStaysCached(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"long-lived-token","expires_in":10000000000}`))
	}))
	defer server.Close()

	vertexTokenCache.mu.Lock()
	previous := vertexTokenCache.entries
	vertexTokenCache.entries = map[string]cachedVertexToken{}
	vertexTokenCache.mu.Unlock()
	t.Cleanup(func() {
		vertexTokenCache.mu.Lock()
		vertexTokenCache.entries = previous
		vertexTokenCache.mu.Unlock()
	})
	env := ProviderEnv{"GCE_METADATA_HOST": strings.TrimPrefix(server.URL, "http://")}
	for i := range 2 {
		token, err := metadataAccessToken(ctxpkg.Background(), env)
		if err != nil || token != "long-lived-token" {
			t.Fatalf("request %d: token=%q err=%v", i+1, token, err)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("metadata requests = %d, want cached token after first request", got)
	}
}

func TestVertexStreamMetadataServerToken(t *testing.T) {
	metadataServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Metadata-Flavor") != "Google" {
			t.Errorf("metadata flavor = %q", request.Header.Get("Metadata-Flavor"))
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"metadata-token","expires_in":3600}`))
	}))
	defer metadataServer.Close()
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("CLOUDSDK_CONFIG", t.TempDir())
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(metadataServer.URL, "http://"))
	vertexTokenCache.mu.Lock()
	vertexTokenCache.entries = map[string]cachedVertexToken{}
	vertexTokenCache.mu.Unlock()

	token, err := vertexAccessToken(ctxpkg.Background(), nil)
	if err != nil || token != "metadata-token" {
		t.Fatalf("token = %q err = %v", token, err)
	}
}

func TestStreamGoogleVertexSimpleThinking(t *testing.T) {
	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		captured = body
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(vertexStreamBody))
	}))
	defer server.Close()

	model := &Model{
		ID: "gemini-3-flash-preview", API: APIGoogleVertex, Provider: "google-vertex",
		BaseURL: server.URL, Reasoning: true, ContextWindow: 1000, MaxTokens: 100,
	}
	context := TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
	}}
	// Vertex with a custom base URL still needs project and location unless an
	// API key short-circuits them.
	stream := StreamGoogleVertexSimple(model, context, &SimpleStreamOptions{
		APIKey:    "AIzaSyRealKey",
		Reasoning: ThinkHigh,
	})
	if _, err := stream.Result(ctxpkg.Background()); err != nil {
		t.Fatalf("err = %v", err)
	}
	// The wire body flattens the SDK's config object into the Gemini API shape.
	config, ok := captured["generationConfig"].(map[string]any)
	if !ok {
		t.Fatalf("captured = %#v", captured)
	}
	thinking, ok := config["thinkingConfig"].(map[string]any)
	if !ok || thinking["includeThoughts"] != true {
		t.Fatalf("thinkingConfig = %#v", config["thinkingConfig"])
	}
	// Gemini 3 uses the discrete thinking level rather than a token budget.
	if thinking["thinkingLevel"] != "HIGH" {
		t.Fatalf("thinkingLevel = %#v", thinking["thinkingLevel"])
	}
}

// D401: pi v1.5.0 (f9a26365) google-vertex.ts getGoogleBudget has no
// 2.5-flash-lite branch, so minimal reasoning on Vertex Flash-Lite falls into
// the 2.5-flash table and sends 128, below Flash-Lite's documented 512 minimum.
// Pier shares upstream google-generative-ai.ts's table, which sends 512. Every
// other Vertex budget matches upstream.
func TestVertexFlashLiteMinimalBudgetUsesFlashLiteTable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = writer.Write([]byte(vertexStreamBody))
	}))
	defer server.Close()
	for id, want := range map[string]float64{"gemini-2.5-flash-lite": 512, "gemini-2.5-flash": 128, "gemini-2.5-pro": 128} {
		model := &Model{ID: id, API: APIGoogleVertex, Provider: "google-vertex", BaseURL: server.URL, Reasoning: true, ContextWindow: 1000, MaxTokens: 100}
		var payload map[string]any
		stream := StreamGoogleVertexSimple(model, TranscriptContext{Messages: []Message{
			&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
		}}, &SimpleStreamOptions{APIKey: "AIzaSyRealKey", OnPayload: func(raw json.RawMessage, _ *Model) json.RawMessage {
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Error(err)
			}
			return nil
		}, Reasoning: ThinkMinimal})
		if _, err := stream.Result(ctxpkg.Background()); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		config, _ := payload["config"].(map[string]any)
		thinking, _ := config["thinkingConfig"].(map[string]any)
		if thinking["thinkingBudget"] != want {
			t.Errorf("%s thinkingConfig = %#v, want budget %v", id, thinking, want)
		}
	}
}

// Upstream's Vertex client authenticates with the ADC bearer token and sets no
// extra quota header (packages/ai/src/api/google-vertex.ts buildHttpOptions
// carries only identity, model and caller headers; the SDK adds the bearer).
// The port added `x-goog-user-project` from GOOGLE_CLOUD_PROJECT on the ADC
// path, a header the reference never sends.
func TestVertexADCRequestSendsNoUserProjectHeader(t *testing.T) {
	tokenServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"adc-token","expires_in":3600}`))
	}))
	defer tokenServer.Close()

	credentialsPath := filepath.Join(t.TempDir(), "adc.json")
	encoded, _ := json.Marshal(map[string]any{
		"type": "authorized_user", "client_id": "client-id", "client_secret": "client-secret",
		"refresh_token": "refresh-token", "token_uri": tokenServer.URL,
	})
	if err := os.WriteFile(credentialsPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credentialsPath)
	t.Setenv("GOOGLE_CLOUD_PROJECT", "env-project")
	vertexTokenCache.mu.Lock()
	vertexTokenCache.entries = map[string]cachedVertexToken{}
	vertexTokenCache.mu.Unlock()

	var captured http.Request
	modelServer := vertexSSEServer(t, &captured, vertexStreamBody)
	model := &Model{
		ID: "gemini-3-flash-preview", API: APIGoogleVertex, Provider: "google-vertex",
		BaseURL: modelServer.URL, ContextWindow: 1000, MaxTokens: 100,
	}
	stream := StreamGoogleVertex(model, TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
	}}, &GoogleVertexOptions{
		APIKey:   GCPVertexCredentialsMarker,
		Project:  "test-project",
		Location: "us-central1",
	})
	if _, err := stream.Result(ctxpkg.Background()); err != nil {
		t.Fatalf("err = %v", err)
	}
	if captured.Header.Get("Authorization") != "Bearer adc-token" {
		t.Fatalf("authorization = %q", captured.Header.Get("Authorization"))
	}
	if value := captured.Header.Get("x-goog-user-project"); value != "" {
		t.Fatalf("x-goog-user-project = %q, want no such header", value)
	}
}

// Reference: pi v1.10.0 (23b38e60d) api/google-shared.ts retryGoogleRequest
// passes `onErrorResponse: (errorResponse) => options?.onResponse?.(errorResponse,
// model)`, and api/google-vertex.ts reaches the transport through that same
// helper, so a failed Vertex response is reported to OnResponse exactly as a
// Gemini one is. The port wired the reporter only into requestGoogleStream, so a
// Vertex 4xx/5xx never reached the hook.
func TestVertexStreamReportsAnErrorResponseToOnResponse(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls++
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusInternalServerError)
		_, _ = writer.Write([]byte(`{"error":{"code":500,"status":"INTERNAL","message":"boom"}}`))
	}))
	defer server.Close()

	model := &Model{
		ID: "gemini-3-flash-preview", API: APIGoogleVertex, Provider: "google-vertex",
		BaseURL: server.URL, ContextWindow: 1000, MaxTokens: 100,
	}
	var responses []ProviderResponse
	zeroRetries := 0
	stream := StreamGoogleVertex(model, TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hello"}, Timestamp: 1},
	}}, &GoogleVertexOptions{
		APIKey:     "AIzaSyRealKey",
		MaxRetries: &zeroRetries,
		OnResponse: func(response ProviderResponse, got *Model) {
			if got != model {
				t.Errorf("onResponse model = %p", got)
			}
			responses = append(responses, response)
		},
		Project:  "test-project",
		Location: "us-central1",
	})
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if message.StopReason != StopError {
		t.Fatalf("message = %+v", message)
	}
	if calls != 1 {
		t.Fatalf("server calls = %d; want 1", calls)
	}
	if len(responses) != 1 || responses[0].Status != http.StatusInternalServerError {
		t.Fatalf("onResponse = %+v; want one 500 report", responses)
	}
}

// pi v1.10.0 23b38e60d @google/genai tModel validates the model id and builds
// the Vertex resource path: leading publishers/, projects/ or models/ stays as
// is, any other slash pair becomes publishers/<publisher>/models/<model>, and
// shouldPrependVertexProjectPath skips the project prefix for projects/ paths.
func TestVertexRequestURLFollowsSDKModelPath(t *testing.T) {
	cases := []struct {
		id   string
		want string
	}{
		{"meta/llama-3.3-70b-instruct-maas", "projects/p/locations/l/publishers/meta/models/llama-3.3-70b-instruct-maas:streamGenerateContent?alt=sse"},
		{"publishers/anthropic/models/claude", "projects/p/locations/l/publishers/anthropic/models/claude:streamGenerateContent?alt=sse"},
		{"projects/other/locations/x/publishers/google/models/gemini", "projects/other/locations/x/publishers/google/models/gemini:streamGenerateContent?alt=sse"},
		{"models/gemini", "projects/p/locations/l/models/gemini:streamGenerateContent?alt=sse"},
		{"a/b/c", "projects/p/locations/l/publishers/a/models/b:streamGenerateContent?alt=sse"},
	}
	for _, tc := range cases {
		model := &Model{ID: tc.id, API: APIGoogleVertex, Provider: "google-vertex"}
		got, err := VertexRequestURL(model, "p", "l")
		if err != nil {
			t.Fatalf("%s: %v", tc.id, err)
		}
		want := "https://aiplatform.googleapis.com/v1/" + tc.want
		if got != want {
			t.Errorf("%s: url = %s, want %s", tc.id, got, want)
		}
	}
	for _, id := range []string{"bad..id", "bad?id", "bad&id", ""} {
		model := &Model{ID: id, API: APIGoogleVertex, Provider: "google-vertex"}
		if _, err := VertexRequestURL(model, "p", "l"); err == nil {
			t.Errorf("%q accepted, want an invalid model error", id)
		}
	}
}

// pi v1.10.0 23b38e60d google-auth-library OAuth2Client uses the default
// eagerRefreshThresholdMillis of 5 minutes: a token is reused only while more
// than 5 minutes remain, so a 300s token refreshes on every call.
func TestVertexTokenEagerRefreshThresholdIsFiveMinutes(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"short-token","expires_in":300}`))
	}))
	defer server.Close()
	vertexTokenCache.mu.Lock()
	previous := vertexTokenCache.entries
	vertexTokenCache.entries = map[string]cachedVertexToken{}
	vertexTokenCache.mu.Unlock()
	t.Cleanup(func() {
		vertexTokenCache.mu.Lock()
		vertexTokenCache.entries = previous
		vertexTokenCache.mu.Unlock()
	})
	env := ProviderEnv{"GCE_METADATA_HOST": strings.TrimPrefix(server.URL, "http://")}
	for i := range 2 {
		token, err := metadataAccessToken(ctxpkg.Background(), env)
		if err != nil || token != "short-token" {
			t.Fatalf("request %d: token=%q err=%v", i+1, token, err)
		}
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("metadata requests = %d, want 2 with a 300s token", got)
	}
	if remaining := time.Until(vertexTokenExpiry(3600)); remaining < 3290*time.Second || remaining > 3310*time.Second {
		t.Fatalf("3600s token cached for %v, want about 55m", remaining)
	}
}

// pi v1.10.0 23b38e60d @google/genai throwErrorIfNotOK rejects any !response.ok
// status; a 300 JSON response throws Error(JSON.stringify(body)).
func TestVertexStreamHTTPStatusRequires2xx(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusMultipleChoices)
		_, _ = writer.Write([]byte(`{"error":{"message":"moved"}}`))
	}))
	defer server.Close()
	model := &Model{ID: "gemini-3-pro", API: APIGoogleVertex, Provider: "google-vertex", BaseURL: server.URL + "/v1", ContextWindow: 1000, MaxTokens: 100}
	stream := StreamGoogleVertex(model, TranscriptContext{Messages: []Message{
		&UserMessage{Content: StringOrBlocks{Text: "hi"}, Timestamp: 1},
	}}, &GoogleVertexOptions{APIKey: "token"})
	message, err := stream.Result(ctxpkg.Background())
	if err != nil {
		t.Fatal(err)
	}
	if message.StopReason != StopError || message.ErrorMessage == nil || *message.ErrorMessage != `{"error":{"message":"moved"}}` {
		t.Fatalf("message = %+v", message)
	}
}

// pi v1.11.0 968e93846 google-auth-library oauth2client.js reads expires_in
// from JSON.parse, where 1e400 is Infinity and Date.now() + Infinity is an
// unexpired credential; encoding/json's float64 decode rejected the document.
func TestVertexTokenAcceptsOutOfRangeExpiresIn(t *testing.T) {
	token, err := cacheVertexToken([]byte(`{"access_token":"tok","expires_in":1e400}`), "vertex-range-key", "", "missing token")
	if err != nil || token != "tok" {
		t.Fatalf("token = %q, err = %v; want the access token cached", token, err)
	}
}
