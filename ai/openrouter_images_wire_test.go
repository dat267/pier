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
	"sync"
	"testing"
)

// imagesResultProbe reads the fixture timestamp so the generated timestamp does
// not make the result comparison flaky.
type imagesResultProbe struct {
	Timestamp int64 `json:"timestamp"`
}

// Reference: pi v1.10.0 (23b38e60d), api/openrouter-images.ts and
// api/openrouter-chat-images.ts: request bodies, payload replacement, HTTP
// error formatting, retries, response hooks, output blocks and usage, all
// replayed from the pinned modules through images.ts generateImages.
// Regenerate: node --experimental-strip-types testdata/openrouter-images/generate.mjs ../pi > testdata/openrouter-images/golden.json
func TestOpenRouterImagesWireMatchesUpstream(t *testing.T) {
	data, err := os.ReadFile("testdata/openrouter-images/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Name      string            `json:"name"`
		Model     ImagesModel       `json:"model"`
		Input     []json.RawMessage `json:"input"`
		NoRequest bool              `json:"noRequest"`
		Options   *struct {
			AspectRatio string `json:"aspectRatio"`
			Size        string `json:"size"`
			MaxRetries  *int   `json:"maxRetries"`
		} `json:"options"`
		Replacement json.RawMessage `json:"replacement"`
		Path        string          `json:"path"`
		Body        string          `json:"body"`
		Attempts    int             `json:"attempts"`
		Statuses    []int           `json:"statuses"`
		Result      string          `json:"result"`
		Fail        *struct {
			Status  int               `json:"status"`
			Body    string            `json:"body"`
			Headers map[string]string `json:"headers"`
		} `json:"fail"`
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures {
		t.Run(fixture.Name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies, paths []string
			attempts := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				attempts++
				bodies = append(bodies, string(b))
				paths = append(paths, r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if fixture.Fail != nil {
					for name, value := range fixture.Fail.Headers {
						w.Header().Set(name, value)
					}
					w.WriteHeader(fixture.Fail.Status)
					io.WriteString(w, fixture.Fail.Body)
					return
				}
				if len(fixture.Response) > 0 {
					w.Write(fixture.Response)
					return
				}
				io.WriteString(w, `{"id":"r","data":[{"b64_json":"QUJD","media_type":"image/png"}],"choices":[{"message":{"content":"ok","images":[{"image_url":"data:image/png;base64,QUJD"}]}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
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
			var statuses []int
			options := &ImagesOptions{APIKey: "token"}
			if fixture.Options != nil {
				options.AspectRatio = fixture.Options.AspectRatio
				options.Size = fixture.Options.Size
				options.MaxRetries = fixture.Options.MaxRetries
			}
			options.OnPayload = func(_ json.RawMessage, hooked *Model) json.RawMessage {
				payloadModel = hooked
				if len(fixture.Replacement) == 0 {
					return nil
				}
				return fixture.Replacement
			}
			options.OnResponse = func(response ProviderResponse, hooked *Model) {
				responseModel = hooked
				statuses = append(statuses, response.Status)
			}
			result := OpenRouterImagesProvider().GenerateImages(&model, ImagesContext{Input: input}, options)
			mu.Lock()
			gotAttempts, gotBodies, gotPaths := attempts, append([]string(nil), bodies...), append([]string(nil), paths...)
			mu.Unlock()
			if gotAttempts != fixture.Attempts {
				t.Errorf("attempts = %d, want %d", gotAttempts, fixture.Attempts)
			}
			if !slices.Equal(statuses, fixture.Statuses) {
				t.Errorf("onResponse statuses = %v, want %v", statuses, fixture.Statuses)
			}
			if fixture.NoRequest {
				if payloadModel != nil || responseModel != nil {
					t.Errorf("hooks ran for a request that failed validation: payload=%v response=%v", payloadModel, responseModel)
				}
			} else {
				hookModels := map[string]*Model{"onPayload": payloadModel, "onResponse": responseModel}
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
					if !reflect.DeepEqual(hooked.Cost, model.Cost) || !slices.Equal(hooked.Input, model.Input) ||
						!slices.Equal(hooked.Output, model.Output) || hooked.Type != model.Type ||
						!reflect.DeepEqual(hooked.InputLimits, model.InputLimits) ||
						!reflect.DeepEqual(hooked.Headers, model.Headers) {
						t.Errorf("%s model input/output/type/limits/cost/headers = %+v/%+v/%q/%+v/%+v/%+v, want %+v/%+v/%q/%+v/%+v/%+v",
							name, hooked.Input, hooked.Output, hooked.Type, hooked.InputLimits, hooked.Cost, hooked.Headers,
							model.Input, model.Output, model.Type, model.InputLimits, model.Cost, model.Headers)
					}
				}
				if len(gotPaths) == 0 || gotPaths[len(gotPaths)-1] != fixture.Path {
					t.Errorf("path = %v, want %s", gotPaths, fixture.Path)
				}
				if len(gotBodies) == 0 || gotBodies[len(gotBodies)-1] != fixture.Body {
					t.Errorf("body = %s\nwant   %s", gotBodies, fixture.Body)
				}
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
		ID: "image-model", API: KnownImagesApiOpenRouterChat, Provider: "openrouter",
		BaseURL: server.URL, Output: []string{"image"},
	}
	result := (OpenRouterChatImages{}).GenerateImages(&model,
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

// pi v1.10.0 (23b38e60d), api/openrouter-images.ts buildParams and
// api/openrouter-images-shared.ts parseOpenRouterError.
func TestOpenRouterImagesConfigAndErrorFormat(t *testing.T) {
	model := ImagesModel{ID: "m"}
	params, err := buildOpenRouterImagesParams(&model, ImagesContext{Input: []ImagesInputContent{
		TextContent{Text: "  first  "}, TextContent{Text: "second"},
	}}, &ImagesOptions{AspectRatio: "16:9", Size: "2K"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := MarshalJSON(params)
	if want := `{"model":"m","prompt":"first  \n\nsecond","response_format":"b64_json","aspect_ratio":"16:9","resolution":"2K"}`; string(encoded) != want {
		t.Fatalf("payload = %s, want %s", encoded, want)
	}
	params, err = buildOpenRouterImagesParams(&model, ImagesContext{Input: []ImagesInputContent{TextContent{Text: "cat"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ = MarshalJSON(params)
	if want := `{"model":"m","prompt":"cat","response_format":"b64_json"}`; string(encoded) != want {
		t.Fatalf("payload = %s, want %s", encoded, want)
	}
	if _, err := buildOpenRouterImagesParams(&model, ImagesContext{Input: []ImagesInputContent{
		ImageContent{MimeType: "image/png", Data: "QUJD"},
	}}, nil); err == nil || err.Error() != "Image generation request requires a text prompt" {
		t.Fatalf("image-only error = %v", err)
	}
	for _, testCase := range []struct {
		raw  string
		want string
	}{
		{`{"message":"  boom "}`, "boom"},
		{`{"message":"  ","code":429}`, "Provider error (429)"},
		{`{"code":"  rate limit  "}`, "Provider error (rate limit)"},
		{`{"code":"  "}`, ""},
		{`{"code":true}`, ""},
		{`{"code":null}`, ""},
		{`"nope"`, ""},
		{`{"message":5,"code":"x"}`, "Provider error (x)"},
	} {
		if got := parseOpenRouterErrorRaw(json.RawMessage(testCase.raw)); got != testCase.want {
			t.Errorf("parseOpenRouterErrorRaw(%s) = %q, want %q", testCase.raw, got, testCase.want)
		}
	}
}

// Reference: pi v1.10.0 23b38e60d api/openrouter-images.ts uses
// postJsonRequest, which calls fetch's response.ok (2xx only) before parsing
// the body. The port checked only status >= 400, so a 300/304 response with a
// valid image payload succeeded instead of failing as "<label> returned <status>".
func TestOpenRouterImagesHTTPStatusRequires2xx(t *testing.T) {
	const okBody = `{"data":[{"b64_json":"QUJD","media_type":"image/png"}]}`
	for _, tc := range []struct {
		status int
		body   string
		want   string
		reason string
	}{
		{300, okBody, `300: ` + okBody, ImagesStopError},
		{304, "", "OpenRouter Images returned 304", ImagesStopError},
		{201, okBody, "", ImagesStopStop},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			model := &ImagesModel{ID: "m", API: KnownImagesApiOpenRouter, Provider: "openrouter", BaseURL: server.URL}
			var statuses []int
			result := (OpenRouterImages{}).GenerateImages(model, ImagesContext{Input: []ImagesInputContent{
				TextContent{Text: "cat"},
			}}, &ImagesOptions{APIKey: "token", OnResponse: func(response ProviderResponse, _ *Model) {
				statuses = append(statuses, response.Status)
			}})
			if result.StopReason != tc.reason {
				t.Fatalf("stopReason = %q, want %q; error=%v", result.StopReason, tc.reason, result.ErrorMessage)
			}
			if tc.want != "" {
				if result.ErrorMessage == nil || *result.ErrorMessage != tc.want {
					t.Fatalf("errorMessage = %v, want %q", result.ErrorMessage, tc.want)
				}
			} else {
				if len(result.Output) != 1 || result.Output[0] != (ImageContent{MimeType: "image/png", Data: "QUJD"}) {
					t.Fatalf("output = %#v", result.Output)
				}
			}
			if !slices.Equal(statuses, []int{tc.status}) {
				t.Fatalf("onResponse statuses = %v, want [%d]", statuses, tc.status)
			}
		})
	}
}

// Reference: pi v1.10.0 23b38e60d api/openrouter-images-shared.ts parseDataUrl
// matches /^data:([^;]+);base64,(.+)$/; JavaScript's `.` excludes CR, LF,
// U+2028 and U+2029. Go's `.` excludes only LF, so CR and the Unicode line
// separators were accepted inside image data instead of rejecting the URL.
func TestParseOpenRouterDataURLFollowsJSDot(t *testing.T) {
	for _, tc := range []struct {
		value string
		ok    bool
		mime  string
		data  string
	}{
		{"data:image/png;base64,QUJD", true, "image/png", "QUJD"},
		{"data:image/png;base64,abc\rdef", false, "", ""},
		{"data:image/png;base64,abc\u2028def", false, "", ""},
		{"data:image/png;base64,abc\u2029def", false, "", ""},
		{"data:image/png;base64,abc\n", false, "", ""},
		{"data:image/png;base64,abc\r", false, "", ""},
		{"data:image/png;base64,", false, "", ""},
	} {
		got, ok := parseOpenRouterDataURL(tc.value)
		if ok != tc.ok || ok && (got.MimeType != tc.mime || got.Data != tc.data) {
			t.Errorf("parseOpenRouterDataURL(%q) = %#v, %v; want %q %q %v", tc.value, got, ok, tc.mime, tc.data, tc.ok)
		}
	}
}
