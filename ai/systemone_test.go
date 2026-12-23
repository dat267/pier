package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Reference: pi v1.4.0 (4a080252) packages/ai/src/api/system-one-shared.ts
// serializes OpenRouter image_url state parts with the declaration order
// {type, image_url: {url}}.
func TestTypeSafeSystemOneOpenRouterImagePayloadOrder(t *testing.T) {
	var requestBody string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("read request: %v", err)
		}
		requestBody = string(body)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"answers":{"approved":{"type":"noul","noul":0.95}}}`)
	}))
	defer server.Close()

	model := &Model{
		ID: "typesafe/jev-1.13", Name: "Jev", API: APITypeSafeSystemOne,
		Provider: "openrouter", BaseURL: server.URL + "/v1", Type: "classifier",
		Input: []string{"text", "image"},
	}
	result := (TypeSafeSystemOne{}).Classify(model, ClassifierContext{
		State:  []byte(`{"text":"hello"}`),
		Images: []ImageContent{{MimeType: "image/png", Data: "cG5n"}},
		Questions: []ClassifierQuestion{{
			Name: "approved", Type: "bool", Instructions: "Approve?",
			BoolCriteria: ClassifierBoolCriteria{True: "yes", False: "no"},
		}},
	}, &ClassifierOptions{APIKey: "secret"})
	if result.StopReason != ClassifierStopStop {
		t.Fatalf("classification = %+v", result)
	}
	want := `{"model":"typesafe/jev-1.13","state":[{"type":"image_url","image_url":{"url":"data:image/png;base64,cG5n"}},{"text":"hello"}],"questions":{"approved":{"type":"noul","instructions":"Approve?","criteria":{"true":"yes","false":"no"}}}}`
	if strings.TrimSpace(requestBody) != want {
		t.Fatalf("request body = %s\nwant         = %s", requestBody, want)
	}
}

func TestTypeSafeSystemOneTimeoutCoversResponseBody(t *testing.T) {
	const timeoutMS = 100
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		flusher.Flush()
		for range 8 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(25 * time.Millisecond):
			}
			_, _ = w.Write([]byte(" "))
			flusher.Flush()
		}
		_, _ = io.WriteString(w, `{"answers":{}}`)
	}))
	defer server.Close()

	model := &Model{ID: "classifier", API: APITypeSafeSystemOne, Provider: "typesafe", BaseURL: server.URL, Type: "classifier"}
	timeout := timeoutMS
	idleTimeout := 2000
	start := time.Now()
	result := (TypeSafeSystemOne{}).Classify(model, ClassifierContext{State: []byte(`{}`)}, &ClassifierOptions{
		Ctx: context.Background(), APIKey: "synthetic", TimeoutMs: &timeout, HTTPIdleTimeoutMs: &idleTimeout,
	})
	if result.StopReason != ClassifierStopError || result.ErrorMessage == nil ||
		!strings.Contains(*result.ErrorMessage, "timed out after 100ms") {
		t.Fatalf("result=%+v elapsed=%v; want whole-response timeout", result, time.Since(start))
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("timeout took %v; want prompt cancellation", elapsed)
	}
}

// The OnPayload hook may replace the serialized payload, and returning nil
// keeps the original: system-one-shared.ts only assigns when the hook returns a
// value.
func TestTypeSafeSystemOneOnPayloadHook(t *testing.T) {
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		bodies = append(bodies, string(body))
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"answers":{"approved":{"type":"noul","noul":0.95}}}`)
	}))
	defer server.Close()
	model := &Model{
		ID: "typesafe/jev-1.13", Name: "Jev", API: APITypeSafeSystemOne,
		Provider: "openrouter", BaseURL: server.URL + "/v1", Type: "classifier", Input: []string{"text"},
	}
	context := ClassifierContext{
		State: []byte(`{"text":"hello"}`),
		Questions: []ClassifierQuestion{{
			Name: "approved", Type: "bool", Instructions: "Approve?",
			BoolCriteria: ClassifierBoolCriteria{True: "yes", False: "no"},
		}},
	}
	// nil keeps the original payload.
	result := (TypeSafeSystemOne{}).Classify(model, context, &ClassifierOptions{
		APIKey:    "secret",
		OnPayload: func(json.RawMessage, *Model) json.RawMessage { return nil },
	})
	if result.StopReason != ClassifierStopStop {
		t.Fatalf("nil hook result = %+v", result)
	}
	if len(bodies) != 1 || !strings.Contains(bodies[0], `"model":"typesafe/jev-1.13"`) {
		t.Fatalf("nil hook body = %v, want the original payload", bodies)
	}
	// A returned payload replaces it.
	replacement := json.RawMessage(`{"replaced":true}`)
	(TypeSafeSystemOne{}).Classify(model, context, &ClassifierOptions{
		APIKey:    "secret",
		OnPayload: func(json.RawMessage, *Model) json.RawMessage { return replacement },
	})
	if len(bodies) != 2 || strings.TrimSpace(bodies[1]) != `{"replaced":true}` {
		t.Fatalf("replacement body = %v", bodies[1:])
	}
}

// pi v1.10.0 23b38e60d json-request.ts postJsonRequest awaits onResponse right
// after fetch, before reading the body or checking the JSON payload.
func TestSystemOneOnResponseRunsBeforeBodyParsing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `not json`)
	}))
	defer server.Close()
	model := &Model{ID: "classifier", API: APITypeSafeSystemOne, Provider: "typesafe", BaseURL: server.URL, Type: "classifier"}
	var reports []ProviderResponse
	result := (TypeSafeSystemOne{}).Classify(model, ClassifierContext{State: []byte(`{}`)}, &ClassifierOptions{
		APIKey: "synthetic",
		OnResponse: func(response ProviderResponse, _ *Model) {
			reports = append(reports, response)
		},
	})
	if result.StopReason != ClassifierStopError {
		t.Fatalf("result = %+v, want an error for invalid JSON", result)
	}
	if len(reports) != 1 || reports[0].Status != http.StatusOK {
		t.Fatalf("onResponse calls = %+v, want one report for the 200 response", reports)
	}
}

// pi v1.10.0 23b38e60d system-one-shared.ts reads result.usage properties
// lazily through applyOpenRouterReportedCost, so a malformed unrelated member
// does not discard the valid OpenRouter billing fields.
func TestSystemOneOpenRouterCostIgnoresMalformedSiblings(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want float64
	}{
		{
			name: "non-object cost_details with is_byok false",
			raw:  `{"input_tokens":10,"output_tokens":2,"cost":0.5,"is_byok":false,"cost_details":5}`,
			want: 0.5,
		},
		{
			name: "malformed sibling inside cost_details",
			raw:  `{"input_tokens":10,"output_tokens":2,"cost":0.5,"is_byok":true,"cost_details":{"upstream_inference_cost":0.25,"upstream_inference_prompt_cost":"bad","server_tool_cost":"bad"}}`,
			want: 0.75,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"answers":{"approved":{"type":"noul","noul":0.95}},"usage":`+test.raw+`}`)
			}))
			defer server.Close()
			model := &Model{ID: "model", API: APITypeSafeSystemOne, Provider: "openrouter", BaseURL: server.URL, Type: "classifier", Input: []string{"text"}}
			result := (TypeSafeSystemOne{}).Classify(model, ClassifierContext{
				State: []byte(`{}`),
				Questions: []ClassifierQuestion{{
					Name: "approved", Type: "bool", Instructions: "Approve?",
					BoolCriteria: ClassifierBoolCriteria{True: "yes", False: "no"},
				}},
			}, &ClassifierOptions{APIKey: "secret"})
			if result.StopReason != ClassifierStopStop || result.Usage == nil {
				t.Fatalf("result = %+v", result)
			}
			if result.Usage.Cost.Total != test.want || result.Usage.Cost.TotalFromProvider == nil || !*result.Usage.Cost.TotalFromProvider {
				t.Fatalf("cost = %+v, want total %v from provider", result.Usage.Cost, test.want)
			}
		})
	}
}

// D867: upstream response.json() rejects with V8's SyntaxError wording; the
// port reports encoding/json's decoder error for the same malformed body.
func TestSystemOneMalformedJSONSurfacesDecoderError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`not json`))
	}))
	defer server.Close()
	model := &Model{ID: "classifier", API: APITypeSafeSystemOne, Provider: "typesafe", BaseURL: server.URL, Type: "classifier"}
	result := (TypeSafeSystemOne{}).Classify(model, ClassifierContext{State: []byte(`{}`)}, &ClassifierOptions{APIKey: "secret"})
	if result.StopReason != ClassifierStopError || result.ErrorMessage == nil ||
		!strings.Contains(*result.ErrorMessage, "invalid character") || strings.Contains(*result.ErrorMessage, "unexpected response") {
		t.Fatalf("result = %+v", result)
	}
}

// pi v1.11.0 b5e9aa67f packages/ai/src/api/system-one-shared.ts checks the
// image count against model.inputLimits.images.maxPerRequest before sending,
// for every image form, and skips the local check when the model has no limit.
func TestSystemOneImageLimitIsPerModel(t *testing.T) {
	questions := []ClassifierQuestion{{
		Name: "approved", Type: "bool", Instructions: "Approve?",
		BoolCriteria: ClassifierBoolCriteria{True: "yes", False: "no"},
	}}
	image := ImageContent{MimeType: "image/png", Data: "cG5n"}
	t.Run("catalog Clef models", func(t *testing.T) {
		for _, test := range []struct {
			id        string
			maxImages int
		}{
			{"@cf/cloudflare/clef-2", 32},
			{"@cf/cloudflare/clef", 4},
			{"@cf/cloudflare/clef-flash", 4},
			{"@cf/cloudflare/clef-omni", 4},
		} {
			t.Run(test.id, func(t *testing.T) {
				model := GetBuiltinClassifierModel("cloudflare-workers-ai", test.id)
				if model == nil {
					t.Fatalf("missing Cloudflare %s model", test.id)
				}
				if model.InputLimits == nil || model.InputLimits.Images == nil || model.InputLimits.Images.MaxPerRequest != int64(test.maxImages) {
					t.Fatalf("maxPerRequest = %#v, want %d", model.InputLimits, test.maxImages)
				}
				var fetchCount int
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					fetchCount++
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"success":true,"result":{"answers":{"approved":{"type":"noul","noul":0.9}}}}`)
				}))
				defer server.Close()
				requestModel := *model
				requestModel.BaseURL = server.URL + "/ai"

				atLimit := make([]ImageContent, test.maxImages)
				for i := range atLimit {
					atLimit[i] = image
				}
				result := (CloudflareWorkersAISystemOne{}).Classify(&requestModel, ClassifierContext{
					State: []byte(`{}`), Images: atLimit, Questions: questions,
				}, &ClassifierOptions{APIKey: "secret"})
				if result.StopReason != ClassifierStopStop || fetchCount != 1 {
					t.Fatalf("at limit result = %+v, fetches = %d", result, fetchCount)
				}

				overLimit := append(append([]ImageContent{}, atLimit...), image)
				result = (CloudflareWorkersAISystemOne{}).Classify(&requestModel, ClassifierContext{
					State: []byte(`{}`), Images: overLimit, Questions: questions,
				}, &ClassifierOptions{APIKey: "secret"})
				want := fmt.Sprintf("Cloudflare Workers AI accepts at most %d images for %s, got %d", test.maxImages, test.id, test.maxImages+1)
				if result.StopReason != ClassifierStopError || result.ErrorMessage == nil || *result.ErrorMessage != want {
					t.Fatalf("over limit result = %+v, want %q", result, want)
				}
				if fetchCount != 1 {
					t.Fatalf("fetches = %d, want 1 (over-limit rejection happens before sending)", fetchCount)
				}
			})
		}
	})

	t.Run("image forms and unset limit", func(t *testing.T) {
		for _, test := range []struct {
			name       string
			api        Api
			imageInput string
			maxImages  int64
			send       bool
		}{
			{name: "assets rejects over limit", api: APITypeSafeSystemOne, imageInput: "assets", maxImages: 1},
			{name: "images rejects over limit", api: APITypeSafeSystemOne, imageInput: "images", maxImages: 1},
			{name: "state-image-urls rejects over limit", api: APITypeSafeSystemOne, imageInput: "state-image-urls", maxImages: 1},
			{name: "no limit sends every image", api: APITypeSafeSystemOne, imageInput: "assets", maxImages: 0, send: true},
		} {
			t.Run(test.name, func(t *testing.T) {
				var fetchCount int
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					fetchCount++
					if test.api == APITypeSafeSystemOne {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"answers":{"approved":{"type":"noul","noul":0.9}}}`)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"success":true,"result":{"answers":{"approved":{"type":"noul","noul":0.9}}}}`)
				}))
				defer server.Close()
				model := &Model{
					ID: "typesafe/jev", API: test.api, Provider: "typesafe", BaseURL: server.URL,
					Type: "classifier", Input: []string{"text", "image"},
					Compat: &ModelCompat{SystemOne: &SystemOneCompat{ImageInput: &test.imageInput}},
				}
				if test.maxImages > 0 {
					model.InputLimits = &ModelInputLimits{Images: &ModelImageLimits{MaxPerRequest: test.maxImages}}
				}
				var classify func(*Model, ClassifierContext, *ClassifierOptions) *ClassifierResult
				if test.api == APITypeSafeSystemOne {
					classify = (TypeSafeSystemOne{}).Classify
				} else {
					classify = (CloudflareWorkersAISystemOne{}).Classify
				}
				result := classify(model, ClassifierContext{
					State: []byte(`{}`), Images: []ImageContent{image, image}, Questions: questions,
				}, &ClassifierOptions{APIKey: "secret"})
				if test.send {
					if result.StopReason != ClassifierStopStop || fetchCount != 1 {
						t.Fatalf("result = %+v, fetches = %d", result, fetchCount)
					}
					return
				}
				if result.StopReason != ClassifierStopError || fetchCount != 0 {
					t.Fatalf("result = %+v, fetches = %d", result, fetchCount)
				}
			})
		}
	})
}
