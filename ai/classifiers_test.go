package ai

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// pi v1.5.2 packs ClassifierAnswer and ClassifierResult as plain object
// literals, so JSON.stringify writes their keys in the order the API code
// writes them: the three answer shapes in their interface order, and the result
// as api, provider, model, answers, stopReason, timestamp, then usage when the
// service billed, then errorMessage on failure (api/openai-decisions.ts and
// api/system-one-shared.ts).
func TestClassifierAnswerAndResultKeyOrder(t *testing.T) {
	confidence := 0.8
	score := 2.0
	probability := 0.95

	choice := ClassifierAnswer{
		Type: "choice", Choice: "ok",
		Probabilities:    map[string]float64{"a": 0.1, "b": 0.9},
		ProbabilityOrder: []string{"b", "a"},
		Confidence:       &confidence,
	}
	encoded, err := MarshalJSON(choice)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"type":"choice","choice":"ok","probabilities":{"b":0.9,"a":0.1},"confidence":0.8}`; string(encoded) != want {
		t.Fatalf("choice = %s, want %s", encoded, want)
	}
	// Integer-like probability keys lead in numeric order, as Object.keys does.
	indexed := ClassifierAnswer{
		Type: "choice", Choice: "10",
		Probabilities: map[string]float64{"10": 0.5, "2": 0.5},
		Confidence:    &confidence,
	}
	encoded, err = MarshalJSON(indexed)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"type":"choice","choice":"10","probabilities":{"2":0.5,"10":0.5},"confidence":0.8}`; string(encoded) != want {
		t.Fatalf("indexed = %s, want %s", encoded, want)
	}

	for _, answer := range []ClassifierAnswer{
		{Type: "score", Score: &score, Confidence: &confidence},
		{Type: "bool", Probability: &probability},
	} {
		encoded, err := MarshalJSON(answer)
		if err != nil {
			t.Fatal(err)
		}
		want := `{"type":"score","score":2,"confidence":0.8}`
		if answer.Type == "bool" {
			want = `{"type":"bool","probability":0.95}`
		}
		if string(encoded) != want {
			t.Fatalf("%s = %s, want %s", answer.Type, encoded, want)
		}
	}

	errorMessage := "boom"
	result := ClassifierResult{
		API: "openai-decisions", Provider: "typesafe", Model: "m",
		Answers:      map[string]ClassifierAnswer{"q": choice},
		AnswerOrder:  []string{"q"},
		StopReason:   ClassifierStopStop,
		Timestamp:    123,
		ErrorMessage: &errorMessage,
	}
	encoded, err = MarshalJSON(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(encoded), `{"api":"openai-decisions","provider":"typesafe","model":"m","answers":{"q":`) {
		t.Fatalf("result prefix = %s", encoded)
	}
	if !strings.Contains(string(encoded), `"stopReason":"stop","timestamp":123,"errorMessage":"boom"}`) {
		t.Fatalf("result tail = %s", encoded)
	}

	result.ErrorMessage = nil
	usage := Usage{Cost: UsageCost{Input: 1, Output: 2, Total: 3}}
	result.Usage = &usage
	encoded, err = MarshalJSON(result)
	if err != nil {
		t.Fatal(err)
	}
	timestampIndex := strings.Index(string(encoded), `"timestamp":123`)
	usageIndex := strings.Index(string(encoded), `"usage":`)
	if timestampIndex < 0 || usageIndex < timestampIndex {
		t.Fatalf("usage does not follow timestamp: %s", encoded)
	}
}

// pi v1.5.0 api/classifier-shared.ts parseClassifierUsage keeps any finite
// positive token count in JavaScript Number space and adds the total as a
// Number. The Go port stores Usage in int64, so it must saturate instead of
// dropping values above the range or wrapping the sum.
func TestClassifierUsageSaturatesHugeFiniteCounts(t *testing.T) {
	model := &Model{Cost: ModelCost{ModelCostRates: ModelCostRates{Input: 1, Output: 2}}}
	tests := []struct {
		name          string
		raw           string
		input, output int64
		total         int64
	}{
		{name: "beyond int64", raw: `{"input_tokens":1e308,"output_tokens":1e308}`,
			input: math.MaxInt64, output: math.MaxInt64, total: math.MaxInt64},
		{name: "sum overflow", raw: `{"input_tokens":6e18,"output_tokens":6e18}`,
			input: 6_000_000_000_000_000_000, output: 6_000_000_000_000_000_000, total: math.MaxInt64},
	}
	parsers := []struct {
		label string
		run   func(json.RawMessage, *Model) *Usage
	}{
		{label: "openai-decisions", run: parseOpenAIDecisionsUsage},
		{label: "system-one", run: parseSystemOneUsage},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			for _, parser := range parsers {
				usage := parser.run(json.RawMessage(test.raw), model)
				if usage == nil {
					t.Fatalf("%s usage was not parsed", parser.label)
				}
				if usage.Input != test.input || usage.Output != test.output || usage.TotalTokens != test.total {
					t.Errorf("%s usage = input %d output %d total %d, want %d %d %d",
						parser.label, usage.Input, usage.Output, usage.TotalTokens, test.input, test.output, test.total)
				}
			}
		})
	}
}

// pi v1.7.0 (fb0fe823) api/classifier-shared.ts parseClassifierUsage splits
// input_tokens_details out of input_tokens:
//
//	cacheRead  = Math.min(tokenCount(details.cached_tokens), totalInput)
//	cacheWrite = Math.min(tokenCount(details.cache_write_tokens), totalInput - cacheRead)
//	input      = totalInput - cacheRead - cacheWrite
//
// so a classifier that reports cached input is billed at the cache rate instead
// of the full input rate. Both Go parsers read input_tokens alone, which priced
// every cached token as a fresh one: the numbers come straight from running the
// reference's parseClassifierUsage on each body.
func TestClassifierUsageSplitsInputTokenDetails(t *testing.T) {
	model := &Model{Cost: ModelCost{ModelCostRates: ModelCostRates{Input: 1, Output: 2, CacheRead: 0.5, CacheWrite: 3}}}
	tests := []struct {
		name                                 string
		raw                                  string
		input, output, cacheRead, cacheWrite int64
	}{
		{name: "cached", raw: `{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cached_tokens":40}}`,
			input: 60, output: 10, cacheRead: 40, cacheWrite: 0},
		{name: "cache write", raw: `{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cache_write_tokens":20}}`,
			input: 80, output: 10, cacheRead: 0, cacheWrite: 20},
		{name: "both", raw: `{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cached_tokens":40,"cache_write_tokens":30}}`,
			input: 30, output: 10, cacheRead: 40, cacheWrite: 30},
		// Each split is clamped to what input_tokens leaves, in order, so the
		// three parts still sum to input_tokens.
		{name: "both over", raw: `{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cached_tokens":90,"cache_write_tokens":50}}`,
			input: 0, output: 10, cacheRead: 90, cacheWrite: 10},
		// A negative or non-numeric count is 0, not a credit.
		{name: "negative cached", raw: `{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cached_tokens":-5}}`,
			input: 100, output: 10},
		{name: "details not a record", raw: `{"input_tokens":100,"output_tokens":10,"input_tokens_details":5}`,
			input: 100, output: 10},
		{name: "details null", raw: `{"input_tokens":100,"output_tokens":10,"input_tokens_details":null}`,
			input: 100, output: 10},
		// The details alone still produce usage.
		{name: "details only", raw: `{"input_tokens":100,"input_tokens_details":{"cached_tokens":40}}`,
			input: 60, cacheRead: 40},
	}
	parsers := []struct {
		label string
		run   func(json.RawMessage, *Model) *Usage
	}{
		{label: "openai-decisions", run: parseOpenAIDecisionsUsage},
		{label: "system-one", run: parseSystemOneUsage},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			for _, parser := range parsers {
				usage := parser.run(json.RawMessage(test.raw), model)
				if usage == nil {
					t.Fatalf("%s usage was not parsed", parser.label)
				}
				got := [4]int64{usage.Input, usage.Output, usage.CacheRead, usage.CacheWrite}
				want := [4]int64{test.input, test.output, test.cacheRead, test.cacheWrite}
				if got != want {
					t.Errorf("%s usage = input %d output %d cacheRead %d cacheWrite %d, want %d %d %d %d",
						parser.label, got[0], got[1], got[2], got[3], want[0], want[1], want[2], want[3])
				}
				// The cache rate must reach the bill, not just the counters.
				if test.cacheRead > 0 && usage.Cost.CacheRead == 0 {
					t.Errorf("%s priced %d cache-read tokens at zero", parser.label, test.cacheRead)
				}
			}
		})
	}
}

// pi v1.7.0 (fb0fe823) api/system-one-shared.ts classifySystemOne applies
// applyOpenRouterReportedCost to the usage it just priced:
//
//	if (usage) {
//		if (isOpenRouterModel(model)) {
//			applyOpenRouterReportedCost(usage, result.usage as OpenRouterUsageAccounting);
//		}
//		output.usage = usage;
//	}
//
// Every chat port already does this (anthropic_stream.go, openai_completions.go,
// openrouter_images.go), but the classifier path skipped it, so an OpenRouter
// classifier kept the catalog estimate and never reported the billed total.
func TestSystemOneOpenRouterClassifierAppliesReportedCost(t *testing.T) {
	tests := []struct {
		name        string
		usage       string
		wantTotal   float64
		wantFromPay bool
	}{
		{
			name:      "charged on the user account",
			usage:     `{"input_tokens":100,"output_tokens":10,"cost":0.5,"is_byok":false}`,
			wantTotal: 0.5, wantFromPay: true,
		},
		{
			// BYOK adds the upstream inference cost to the charged amount.
			name: "byok with a null upstream total adds the parts",
			usage: `{"input_tokens":100,"output_tokens":10,"cost":0.1,"is_byok":true,
				"cost_details":{"upstream_inference_cost":null,
					"upstream_inference_prompt_cost":0.2,"upstream_inference_completions_cost":0.3}}`,
			wantTotal: 0.6, wantFromPay: true,
		},
		{
			// No accounting keeps the catalog estimate.
			name:      "no accounting keeps the estimate",
			usage:     `{"input_tokens":100,"output_tokens":10}`,
			wantTotal: 0.00011999999999999999, wantFromPay: false,
		},
		{
			// is_byok absent satisfies neither branch, as upstream.
			name:      "byok absent keeps the estimate",
			usage:     `{"input_tokens":100,"output_tokens":10,"cost":0.5}`,
			wantTotal: 0.00011999999999999999, wantFromPay: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(writer, `{"answers":{"approved":{"type":"noul","noul":0.95}},"usage":`+test.usage+`}`)
			}))
			defer server.Close()
			model := &Model{
				ID: "typesafe/jev-1.13", Name: "Jev", API: APITypeSafeSystemOne,
				Provider: "openrouter", BaseURL: server.URL + "/v1", Type: "classifier",
				Input: []string{"text"},
				Cost:  ModelCost{ModelCostRates: ModelCostRates{Input: 1, Output: 2}},
			}
			context := ClassifierContext{
				State: []byte(`{"text":"hello"}`),
				Questions: []ClassifierQuestion{{
					Name: "approved", Type: "bool", Instructions: "Approve?",
					BoolCriteria: ClassifierBoolCriteria{True: "yes", False: "no"},
				}},
			}
			result := (TypeSafeSystemOne{}).Classify(model, context, &ClassifierOptions{APIKey: "secret"})
			if result.StopReason != ClassifierStopStop || result.Usage == nil {
				t.Fatalf("classify = %+v", result)
			}
			if result.Usage.Cost.Total != test.wantTotal {
				t.Errorf("cost total = %v, want %v", result.Usage.Cost.Total, test.wantTotal)
			}
			fromProvider := result.Usage.Cost.TotalFromProvider != nil && *result.Usage.Cost.TotalFromProvider
			if fromProvider != test.wantFromPay {
				t.Errorf("totalFromProvider = %v, want %v", fromProvider, test.wantFromPay)
			}
		})
	}
}

// pi v1.7.0 (fb0fe823) api/system-one-shared.ts assigns output.responseId
// before it assigns output.usage, and both after the object literal that ends
// with stopReason and timestamp, so JSON.stringify writes
// "...timestamp,responseId,usage,errorMessage" — confirmed by running the
// reference's classifySystemOne on a response carrying an id.
func TestSystemOneResponseIDKeyOrder(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"id":"resp_abc","answers":{"approved":{"type":"noul","noul":0.5}},`+
			`"usage":{"input_tokens":10,"output_tokens":2}}`)
	}))
	defer server.Close()
	model := &Model{
		ID: "typesafe/jev-1.13", Name: "Jev", API: APITypeSafeSystemOne,
		Provider: "typesafe", BaseURL: server.URL, Type: "classifier", Input: []string{"text"},
		Cost: ModelCost{ModelCostRates: ModelCostRates{Input: 1, Output: 2}},
	}
	context := ClassifierContext{
		State: []byte(`{"text":"hello"}`),
		Questions: []ClassifierQuestion{{
			Name: "approved", Type: "bool", Instructions: "Approve?",
			BoolCriteria: ClassifierBoolCriteria{True: "yes", False: "no"},
		}},
	}
	result := (TypeSafeSystemOne{}).Classify(model, context, &ClassifierOptions{APIKey: "secret"})
	if result.StopReason != ClassifierStopStop {
		t.Fatalf("classify = %+v", result)
	}
	if result.ResponseID == nil || *result.ResponseID != "resp_abc" {
		t.Fatalf("responseId = %v, want resp_abc", result.ResponseID)
	}
	encoded, err := MarshalJSON(result)
	if err != nil {
		t.Fatal(err)
	}
	idIndex := strings.Index(string(encoded), `"responseId":"resp_abc"`)
	usageIndex := strings.Index(string(encoded), `"usage":`)
	if idIndex < 0 {
		t.Fatalf("responseId missing: %s", encoded)
	}
	if usageIndex < 0 || usageIndex < idIndex {
		t.Fatalf("responseId does not precede usage: %s", encoded)
	}
}

// A response with no usable id leaves responseId out rather than writing "".
func TestSystemOneResponseIDOmitsAnEmptyID(t *testing.T) {
	for _, body := range []string{
		`{"answers":{"a":{"type":"noul","noul":0.5}}}`,
		`{"id":"","answers":{"a":{"type":"noul","noul":0.5}}}`,
		`{"id":null,"answers":{"a":{"type":"noul","noul":0.5}}}`,
		`{"id":7,"answers":{"a":{"type":"noul","noul":0.5}}}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(writer, body)
		}))
		model := &Model{
			ID: "typesafe/jev", API: APITypeSafeSystemOne, Provider: "typesafe",
			BaseURL: server.URL, Type: "classifier", Input: []string{"text"},
		}
		context := ClassifierContext{
			State: []byte(`{}`),
			Questions: []ClassifierQuestion{{
				Name: "a", Type: "bool", Instructions: "?", BoolCriteria: ClassifierBoolCriteria{True: "y", False: "n"},
			}},
		}
		result := (TypeSafeSystemOne{}).Classify(model, context, &ClassifierOptions{APIKey: "k"})
		server.Close()
		if result.ResponseID != nil {
			t.Errorf("body %s: responseId = %q, want absent", body, *result.ResponseID)
		}
	}
}

// pi v1.7.0 (fb0fe823) radius.ts:32-38 builds its cold-start baseline from three
// catalogs — RADIUS_MODELS, RADIUS_CLASSIFIER_MODELS (pi-decision) and
// RADIUS_IMAGE_MODELS (pi-image) — and radius.json ships 7 pi-decision models.
// D872 pins the unported decision and image APIs.
// Pier ports neither `api/pi-decision.lazy.ts` nor `api/pi-image.lazy.ts`
// (codemode is out of scope, the same reason `TestImageCatalog` records for
// pi-image), so a radius provider built here exposes chat models only. This pins
// that as a known, deliberate gap rather than a catalog that silently lost rows:
// if a pi-decision port ever lands, this test should be replaced by one asserting
// the 7 classifiers are present and dispatchable.
func TestRadiusClassifierBaselineIsUnported(t *testing.T) {
	if got := GetBuiltinClassifierModels("radius"); len(got) != 0 {
		t.Fatalf("radius classifier models = %d, want 0: a pi-decision port would make them reachable", len(got))
	}
	provider := RadiusProvider(RadiusProviderOptions{})
	for _, model := range provider.GetAllModels() {
		if model.Type == "classifier" {
			t.Fatalf("radius provider exposes classifier %q, which has no pi-decision implementation", model.ID)
		}
	}
	if impls := provider.GetClassifierImplementations(); len(impls) != 0 {
		t.Fatalf("radius classifier implementations = %v, want none", impls)
	}
}

type testClassifierImplementation struct{ calls int }

func (t *testClassifierImplementation) Classify(model *Model, _ ClassifierContext, _ *ClassifierOptions) *ClassifierResult {
	t.calls++
	return &ClassifierResult{
		API: model.API, Provider: model.Provider, Model: model.ID,
		Answers: map[string]ClassifierAnswer{}, StopReason: ClassifierStopStop,
	}
}

// D484: a mismatched api returns an error result instead of throwing.
// pi v1.11.0 dbbee5c8d classifier-api-registry.ts: registration by api and
// source id, built-in APIs, and unported built-ins (D872, see the row).
func TestClassifierAPIRegistryRegistrationAndMismatch(t *testing.T) {
	api := Api("test-classifier-api")
	implementation := &testClassifierImplementation{}
	RegisterClassifierAPIProvider(api, implementation, "test-source")
	t.Cleanup(func() {
		UnregisterClassifierAPIProviders("test-source")
		if GetClassifierAPIProvider(api) != nil {
			t.Errorf("unregister left api %q registered", api)
		}
	})
	registered := GetClassifierAPIProvider(api)
	if registered == nil {
		t.Fatal("registered classifier api is missing")
	}
	model := &Model{ID: "m", Provider: "p", API: api, Type: "classifier"}
	result := registered.Classify(model, ClassifierContext{}, nil)
	if result.StopReason != ClassifierStopStop || implementation.calls != 1 {
		t.Fatalf("registered classify = %+v, calls = %d", result, implementation.calls)
	}
	mismatch := registered.Classify(&Model{ID: "m", Provider: "p", API: "other", Type: "classifier"}, ClassifierContext{}, nil)
	if mismatch.StopReason != ClassifierStopError || mismatch.ErrorMessage == nil ||
		*mismatch.ErrorMessage != "Mismatched api: other expected test-classifier-api" {
		t.Fatalf("mismatch result = %+v", mismatch)
	}
	for _, builtin := range []Api{APITypeSafeSystemOne, APICloudflareWorkersAISystemOne, APIOpenAIDecisions} {
		if GetClassifierAPIProvider(builtin) == nil {
			t.Errorf("built-in classifier api %q is not registered", builtin)
		}
	}
	// D872: pier ships neither the llama.cpp nor the Radius decision implementation.
	for _, unported := range []Api{"llama-cpp-classify", "pi-decision"} {
		if GetClassifierAPIProvider(unported) != nil {
			t.Errorf("unported classifier api %q is registered", unported)
		}
	}
}
