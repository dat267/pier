package ai

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// imagesResultProbe reads the fixture timestamp so the generated timestamp does
// not make the result comparison flaky.
type imagesResultProbe struct {
	Timestamp int64 `json:"timestamp"`
}

// Reference: pi v1.4.0 (4a080252), api/openrouter-images.ts buildParams and
// onPayload handling plus the AssistantImages shape (the params object literal
// fixes the body member order, a replacement is sent as-is, and output blocks
// carry their type discriminator with the OpenRouter construction order).
// Regenerate: node --experimental-strip-types testdata/openrouter-images/generate.mjs ../pi > testdata/openrouter-images/golden.json
func TestOpenRouterImagesWireMatchesUpstream(t *testing.T) {
	data, err := os.ReadFile("testdata/openrouter-images/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Name        string            `json:"name"`
		Model       ImagesModel       `json:"model"`
		Input       []json.RawMessage `json:"input"`
		Replacement json.RawMessage   `json:"replacement"`
		Path        string            `json:"path"`
		Body        string            `json:"body"`
		Result      string            `json:"result"`
		Fail        *struct {
			Status int    `json:"status"`
			Body   string `json:"body"`
		} `json:"fail"`
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures {
		t.Run(fixture.Name, func(t *testing.T) {
			bodies := make(chan string, 1)
			paths := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				bodies <- string(b)
				paths <- r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				if fixture.Fail != nil {
					w.WriteHeader(fixture.Fail.Status)
					io.WriteString(w, fixture.Fail.Body)
					return
				}
				if len(fixture.Response) > 0 {
					w.Write(fixture.Response)
					return
				}
				io.WriteString(w, `{"id":"r","choices":[{"message":{"content":"ok","images":[{"image_url":"data:image/png;base64,QUJD"}]}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
			}))
			defer server.Close()
			model := fixture.Model
			model.BaseURL = strings.ReplaceAll(model.BaseURL, "https://invalid.test", server.URL)
			var input []ImagesInputContent
			for _, raw := range fixture.Input {
				var probe struct {
					Type     string `json:"type"`
					Text     string `json:"text"`
					Data     string `json:"data"`
					MimeType string `json:"mimeType"`
				}
				if err := json.Unmarshal(raw, &probe); err != nil {
					t.Fatal(err)
				}
				if probe.Type == "text" {
					input = append(input, TextContent{Text: probe.Text})
				} else {
					input = append(input, ImageContent{Data: probe.Data, MimeType: probe.MimeType})
				}
			}
			var payloadModel, responseModel *Model
			options := &ImagesOptions{APIKey: "token"}
			options.OnPayload = func(_ json.RawMessage, hooked *Model) json.RawMessage {
				payloadModel = hooked
				if len(fixture.Replacement) == 0 {
					return nil
				}
				return fixture.Replacement
			}
			options.OnResponse = func(_ ProviderResponse, hooked *Model) { responseModel = hooked }
			result := OpenRouterImages{}.GenerateImages(&model, ImagesContext{Input: input}, options)
			if fixture.Fail == nil && result.StopReason != ImagesStopStop {
				t.Fatalf("result = %+v", result)
			}
			hookModels := map[string]*Model{"onPayload": payloadModel}
			// pi v1.7.0 also reports failed attempts to onResponse (onErrorResponse).
			if fixture.Fail == nil {
				hookModels["onResponse"] = responseModel
			}
			for name, hooked := range hookModels {
				if hooked == nil {
					t.Fatalf("%s model was not passed", name)
				}
				if hooked.ID != model.ID || hooked.Name != model.Name || hooked.API != model.API ||
					hooked.Provider != model.Provider || hooked.BaseURL != model.BaseURL {
					t.Errorf("%s model = %+v, want %+v", name, hooked, model)
				}
				// The reference hands the image model itself to the hook, so the
				// fields it can read beyond identity must match too.
				if !reflect.DeepEqual(hooked.Cost, model.Cost) || !slices.Equal(hooked.Input, model.Input) {
					t.Errorf("%s model input/cost = %+v/%+v, want %+v/%+v",
						name, hooked.Input, hooked.Cost, model.Input, model.Cost)
				}
			}
			if got := <-paths; got != fixture.Path {
				t.Errorf("path = %s, want %s", got, fixture.Path)
			}
			if got := <-bodies; got != fixture.Body {
				t.Errorf("body = %s\nwant   %s", got, fixture.Body)
			}
			var probe imagesResultProbe
			if err := json.Unmarshal([]byte(fixture.Result), &probe); err != nil {
				t.Fatal(err)
			}
			result.Timestamp = probe.Timestamp
			encoded, err := MarshalJSON(*result)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := string(encoded), fixture.Result; got != want {
				t.Errorf("result = %s\nwant     %s", got, want)
			}
		})
	}
}

// pi v1.5.0 api/openrouter-images.ts parseUsage keeps finite provider token
// counts in JavaScript Number space. D367's int64 representation must saturate
// them instead of wrapping through a direct conversion and integer subtraction.
func TestOpenRouterImagesUsageSaturatesHugeFiniteCounts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"r","choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1e308,"completion_tokens":1e308}}`)
	}))
	defer server.Close()
	model := ImagesModel{
		ID: "image-model", API: KnownImagesApiOpenRouter, Provider: "openrouter",
		BaseURL: server.URL, Output: []string{"image"},
	}
	result := (OpenRouterImages{}).GenerateImages(&model,
		ImagesContext{Input: []ImagesInputContent{TextContent{Text: "x"}}},
		&ImagesOptions{APIKey: "token"})
	if result.Usage == nil {
		t.Fatal("usage was not parsed")
	}
	if got, want := result.Usage.Input, int64(math.MaxInt64); got != want {
		t.Errorf("input tokens = %d, want %d", got, want)
	}
	if got, want := result.Usage.Output, int64(math.MaxInt64); got != want {
		t.Errorf("output tokens = %d, want %d", got, want)
	}
	if got, want := result.Usage.TotalTokens, int64(math.MaxInt64); got != want {
		t.Errorf("total tokens = %d, want %d", got, want)
	}
}

// The openai SDK builds an APIError message with makeMessage
// (node_modules/openai/src/core/error.ts:37-57): it prefers `error.message` and
// JSON.stringify's it when that is not a string, else JSON.stringify's the whole
// `error`, else uses the fallback message; a falsy result becomes
// "<status> status code (no body)". The port stringified the whole envelope
// whenever a `message` member existed, so a non-string message reported
// {"message":{...}} and an empty or null message reported "500 " with nothing
// after the status.
func TestOpenAIAPIErrorMatchesTheSDKMessage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		raw    string
		want   string
	}{
		{"non-string message", 500, `{"error":{"message":{"a":1}}}`, `500 {"a":1}`},
		{"empty message", 500, `{"error":{"message":""}}`, `500 {"message":""}`},
		{"null message", 500, `{"error":{"message":null}}`, `500 {"message":null}`},
		{"message only", 500, `{"error":{"message":"boom"}}`, `500 boom`},
		{"no message", 500, `{"error":{"code":"x"}}`, `500 {"code":"x"}`},
		{"stringified object message", 500, `{"error":{"message":{"a":1}}}`, `500 {"a":1}`},
		{"stringified array message", 500, `{"error":{"message":[1,2]}}`, `500 [1,2]`},
		{"truthy number message", 500, `{"error":{"message":true}}`, `500 true`},
		{"falsy number message", 500, `{"error":{"message":0}}`, `500 {"message":0}`},
		{"empty object", 500, `{"error":{}}`, `500 {}`},
		{"no body", 400, ``, `400 status code (no body)`},
		// A body with no `error` member keeps the raw text: the pinned
		// openai-responses path renders "403 nope" for a plain-text body, which
		// ai/testdata/provider-hooks/golden.json regenerates from the pin byte for
		// byte. The SDK's own falsy-`error` fallback therefore does not apply here,
		// and pass 418's attempt to adopt it broke that golden.
		{"no error member", 400, `{"a":1}`, `400 {"a":1}`},
		{"array body", 400, `[]`, `400 []`},
		{"empty object body", 400, `{}`, `400 {}`},
		{"null error member", 400, `{"error":null}`, `400 null`},
		{"zero error member", 400, `{"error":0}`, `400 0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message, _ := openAIAPIError(tc.status, []byte(tc.raw))
			if message != tc.want {
				t.Fatalf("message = %q, want %q", message, tc.want)
			}
		})
	}
}

// pi v1.7.0 openrouter-images.ts: image_config from aspectRatio/size and the
// formatOpenRouterError wording.
func TestOpenRouterImagesConfigAndErrorFormat(t *testing.T) {
	model := ImagesModel{ID: "m"}
	params := buildOpenRouterImagesParams(&model, ImagesContext{}, &ImagesOptions{AspectRatio: "16:9", Size: "2K"})
	encoded, _ := MarshalJSON(params)
	if want := `"image_config":{"aspect_ratio":"16:9","image_size":"2K"}`; !strings.Contains(string(encoded), want) {
		t.Fatalf("payload %s lacks %s", encoded, want)
	}
	encoded, _ = MarshalJSON(buildOpenRouterImagesParams(&model, ImagesContext{}, nil))
	if strings.Contains(string(encoded), "image_config") {
		t.Fatalf("payload %s sent image_config without options", encoded)
	}
	message := "  boom "
	if got := (&openRouterChoiceError{Message: &message}).format(); got != "boom" {
		t.Fatalf("message = %q", got)
	}
	if got := (&openRouterChoiceError{Code: []byte("429")}).format(); got != "Provider error (429)" {
		t.Fatalf("code = %q", got)
	}
}
