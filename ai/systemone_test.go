package ai

import (
	"context"
	"encoding/json"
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
