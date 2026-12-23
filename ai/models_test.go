package ai

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Reference: pi v1.5.2 (b4afdddf) serializes a model with JSON.stringify, which
// escapes only the characters JSON requires; a compat string such as a
// chat-template kwarg keeps "<", ">" and "&" as written. Pier encoded the compat
// arm with encoding/json, which writes them as \u003c, \u003e and \u0026.
func TestModelCompatJSONKeepsHTMLCharactersLiteral(t *testing.T) {
	kwargs := map[string]json.RawMessage{"prefix": json.RawMessage(`"<b>a & b</b>"`)}
	model := Model{
		ID: "m", Name: "M", API: APIOpenAICompletions, Provider: "p",
		BaseURL: "https://example.test", Input: []string{"text"},
		Compat: &ModelCompat{OpenAICompletions: &OpenAICompletionsCompat{ChatTemplateKwargs: kwargs}},
	}
	encoded, err := model.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"<b>a & b</b>"`) {
		t.Fatalf("compat string was escaped: %s", encoded)
	}
	if strings.Contains(string(encoded), `\u003c`) {
		t.Fatalf("compat string used HTML escaping: %s", encoded)
	}
}

// pi v1.4.0 (4a080252), models.ts Models.getModels directly delegates to
// each provider's getter; that getter can also read the registry's GetProvider.
func TestModelsGetterCanReadRegistry(t *testing.T) {
	for _, id := range []string{"test-reentrant", ""} {
		t.Run("provider="+id, func(t *testing.T) {
			registry := CreateModels(nil)
			registry.SetProvider(CreateProvider(CreateProviderOptions{
				ID:     "test-reentrant",
				Single: capturingStreams{},
				ModelsGetter: func() []*Model {
					if registry.GetProvider("test-reentrant") == nil {
						return nil
					}
					return []*Model{{ID: "model", Provider: "test-reentrant"}}
				},
			}))
			done := make(chan []*Model, 1)
			go func() { done <- registry.GetModels(id) }()
			select {
			case models := <-done:
				if len(models) != 1 || models[0].ID != "model" {
					t.Fatalf("models = %+v; want model", models)
				}
			case <-time.After(time.Second):
				t.Fatal("model getter deadlocked reading its registry")
			}
		})
	}
}

// pi v1.4.0 (4a080252), types.ts Model.compat and
// coding-agent/src/core/remote-catalog-provider.ts parseCatalog retain the
// enclosing API's compatibility object without guessing from its keys.
func TestModelJSONCompatUsesAPI(t *testing.T) {
	no := false
	for _, test := range []struct {
		api    Api
		compat string
		want   *ModelCompat
	}{
		{APIOpenAICompletions, `{"supportsReasoningEffort":false}`, &ModelCompat{OpenAICompletions: &OpenAICompletionsCompat{SupportsReasoningEffort: &no}}},
		{APIAnthropicMessages, `{"supportsTemperature":false}`, &ModelCompat{AnthropicMessages: &AnthropicMessagesCompat{SupportsTemperature: &no}}},
		// A models.json supportsMessageThreads entry overrides the threads
		// default (api/anthropic-messages.ts getAnthropicCompat).
		{APIAnthropicMessages, `{"supportsMessageThreads":false}`, &ModelCompat{AnthropicMessages: &AnthropicMessagesCompat{SupportsMessageThreads: &no}}},
		{APIBedrockConverse, `{"supportsStrictMode":false}`, &ModelCompat{Bedrock: &BedrockCompat{SupportsStrictMode: &no}}},
		{APIGoogleGenerativeAI, `{"thinkingConfig":"level","requiresToolCallId":true,"supportsStrictMode":false}`, &ModelCompat{Google: &GoogleCompat{ThinkingConfig: new("level"), RequiresToolCallID: new(true), SupportsStrictMode: &no}}},
		{APIMistralConversations, `{"supportsMidConvoSystemMessages":false}`, &ModelCompat{MistralConversations: &MistralConversationsCompat{SupportsMidConvoSystemMessages: &no}}},
		{APIOpenAIResponses, `{"supportsMidConvoSystemMessages":false}`, &ModelCompat{OpenAIResponses: &OpenAIResponsesCompat{SupportsMidConvoSystemMessages: &no}}},
		{APIAzureOpenAIResponses, `{"supportsMidConvoSystemMessages":false}`, &ModelCompat{OpenAIResponses: &OpenAIResponsesCompat{SupportsMidConvoSystemMessages: &no}}},
		{APIOpenAICodexResponses, `{"supportsMidConvoSystemMessages":false}`, &ModelCompat{OpenAIResponses: &OpenAIResponsesCompat{SupportsMidConvoSystemMessages: &no}}},
	} {
		t.Run(string(test.api), func(t *testing.T) {
			var model Model
			if err := json.Unmarshal([]byte(`{"compat":`+test.compat+`,"api":"`+string(test.api)+`"}`), &model); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(model.Compat, test.want) {
				t.Fatalf("compat = %+v, want %+v", model.Compat, test.want)
			}
		})
	}
}

type setupCancelStreams struct{}

func (setupCancelStreams) Stream(model *Model, _ TranscriptContext, _ *StreamOptions) *AssistantMessageEventStream {
	stream := NewAssistantMessageEventStream()
	message := &AssistantMessage{API: model.API, Provider: model.Provider, Model: model.ID, StopReason: StopStop}
	stream.End(&message)
	return stream
}

func (s setupCancelStreams) StreamSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	return s.Stream(model, context, &options.StreamOptions)
}

// A request canceled while auth resolves is an abort. Upstream's applyAuth calls
// signal.throwIfAborted, and the port reports its canonical abort text instead
// of Go's "context canceled" (D256).
func TestModelsStreamSetupFailureOnCancelReportsAbort(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	models := CreateModels(nil)
	models.SetProvider(CreateProvider(CreateProviderOptions{
		ID: "p", Name: "provider",
		Auth: ProviderAuth{OAuth: &OAuthAuth{
			Name: "test",
			Refresh: func(_ context.Context, _ *OAuthCredential) (*OAuthCredential, error) {
				cancel()
				return &OAuthCredential{
					Access: "a2", Refresh: "r2", Expires: time.Now().Add(time.Hour).UnixMilli()}, nil
			},
			ToAuth: func(credential *OAuthCredential) (*ModelAuth, error) {
				return &ModelAuth{APIKey: credential.Access}, nil
			},
		}},
		Models: []*Model{{ID: "m", API: APIOpenAICompletions, Provider: "p"}},
		Single: setupCancelStreams{},
	}))
	if _, err := models.credentials.Modify(context.Background(), "p", func(*Credential) (*Credential, error) {
		return &Credential{Type: CredentialOAuth, OAuth: &OAuthCredential{OAuthCredentials{
			Access: "a1", Refresh: "r1", Expires: 0,
		}}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	model := models.GetModel("p", "m")
	if model == nil {
		t.Fatal("model missing")
	}
	message, _ := models.Stream(model, Context{}, &ModelsStreamOptions{
		Ctx: ctx,
	}).Result(context.Background())
	// api/lazy.ts:84 passes `signal?.aborted ? "aborted" : "error"` as the stop
	// reason, so a setup cancelled by the request context reports StopAborted.
	// StopError here made the transcript render "Error: Request was aborted"
	// where the reference renders "Operation aborted" (D846).
	if message.StopReason != StopAborted || message.ErrorMessage == nil ||
		*message.ErrorMessage != RequestAbortedMessage {
		t.Fatalf("message = %+v; want StopAborted with %q", message, RequestAbortedMessage)
	}
}

// pi v1.4.0 (4a080252), models.ts createProvider publishes a fetched overlay
// through context.publish's Update closure. Go must synchronize that assignment
// with concurrent public GetModels calls, just as it does restored overlays.
func TestDynamicProviderRefreshSynchronizesCatalogReads(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	provider := CreateProvider(CreateProviderOptions{
		ID:     "test-dynamic",
		Single: capturingStreams{},
		FetchModels: func(*RefreshModelsContext) ([]*Model, error) {
			close(started)
			<-release
			return []*Model{{ID: "fresh", Provider: "test-dynamic"}}, nil
		},
	})
	refreshDone := make(chan error, 1)
	readDone := make(chan struct{})
	go func() {
		refreshDone <- provider.RefreshModels(&RefreshModelsContext{
			Ctx:          context.Background(),
			AllowNetwork: true,
			Publish: func(publication ModelsPublication) bool {
				publication.Update()
				return true
			},
		})
	}()
	<-started
	go func() {
		provider.GetModels()
		close(readDone)
	}()
	close(release)
	if err := <-refreshDone; err != nil {
		t.Fatal(err)
	}
	<-readDone
	models := provider.GetModels()
	if len(models) != 1 || models[0].ID != "fresh" {
		t.Fatalf("refreshed catalog = %+v; want fresh model", models)
	}
}

// pi v1.4.0 (4a080252), models.ts createProvider invokes context.publish
// outside model-access guards; its synchronous Update closure restores models.
// A host publication callback may read the provider's catalog after updating it.
func TestStoredProviderPublicationCanReadModels(t *testing.T) {
	provider := CreateProvider(CreateProviderOptions{
		ID:     "test-dynamic",
		Single: capturingStreams{},
		FetchModels: func(*RefreshModelsContext) ([]*Model, error) {
			t.Error("offline restore must not fetch")
			return nil, nil
		},
	})
	done := make(chan []*Model, 1)
	go func() {
		var published []*Model
		provider.RefreshModels(&RefreshModelsContext{
			Ctx: context.Background(),
			Stored: &ModelsStoreEntry{Models: []*Model{
				{ID: "restored", Provider: "test-dynamic"},
			}},
			Publish: func(publication ModelsPublication) bool {
				publication.Update()
				published = provider.GetModels()
				return true
			},
		})
		done <- published
	}()
	select {
	case models := <-done:
		if len(models) != 1 || models[0].ID != "restored" {
			t.Fatalf("published catalog = %+v; want restored model", models)
		}
	case <-time.After(time.Second):
		t.Fatal("publication callback deadlocked reading the provider's catalog")
	}
}

// TestModelToleratesOversizedCatalogLimits covers D512: the reference parses a
// catalog with JSON.parse, where every number is a float64, so a contextWindow
// above int64 max is still a loadable model. The port stores the field as int64
// and the standard decoder failed the whole entry, which loses every other
// provider in the file. The port saturates that one member instead.
func TestModelToleratesOversizedCatalogLimits(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		number string
		want   int64
	}{
		{"ordinary", "200000", 200000},
		{"exactly int64 max", "9223372036854775807", math.MaxInt64},
		{"one above max", "9223372036854775808", math.MaxInt64},
		{"scientific", "1e19", math.MaxInt64},
		{"huge", "1e300", math.MaxInt64},
		{"huge negative", "-1e300", math.MinInt64},
		// Just below int64 min: float64 rounds it UP to exactly MinInt64, so a
		// fitsInt64 check on the rounded value accepts it while the raw text is
		// still out of range and the standard decoder rejects the whole entry.
		{"one below min", "-9223372036854775809", math.MinInt64},
		// D837: the reference stores every catalog limit as a JavaScript number,
		// so a fractional one outside int64 is a loadable model. The saturation
		// tested `number.IsInt()` before asking whether it fit, so a fractional
		// value was never clamped, and the sign test was `IsInf(x, 1)` alone, so
		// a negative infinity was not either; both failed the whole entry.
		{"fraction above max", "9223372036854775808.5", math.MaxInt64},
		{"fraction below min", "-9223372036854775808.5", math.MinInt64},
		{"negative infinity", "-1e400", math.MinInt64},
		// An integral value written with an exponent or a signed zero never
		// decodes as an int either, so both failed the entry while the reference
		// reads a plain number.
		{"exponent form", "1e18", 1000000000000000000},
		{"negative zero", "-0.0", 0},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var model Model
			data := []byte(`{"id":"m","contextWindow":` + testCase.number + `,"maxTokens":4096}`)
			if err := json.Unmarshal(data, &model); err != nil {
				t.Fatalf("Unmarshal(%s): %v", testCase.number, err)
			}
			if model.ContextWindow != testCase.want {
				t.Fatalf("ContextWindow = %d, want %d", model.ContextWindow, testCase.want)
			}
			// The neighbouring member is untouched by the retry.
			if model.MaxTokens != 4096 {
				t.Fatalf("MaxTokens = %d, want 4096", model.MaxTokens)
			}
			if model.ID != "m" {
				t.Fatalf("ID = %q", model.ID)
			}
		})
	}
}

// pi v1.10.0 93b64ba7f (packages/ai/src/types.ts, BaseModel.rank and
// BaseModel.label): a model carries an optional rank and label. Both decode,
// marshal after headers in the reference's member order, and stay absent when
// unset.
func TestModelRankAndLabelJSON(t *testing.T) {
	const body = `"id":"m","name":"M","api":"faux","provider":"faux","baseUrl":"http://x","reasoning":false,"input":["text"],"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0},"contextWindow":1,"maxTokens":1`
	var model Model
	input := `{` + body + `,"headers":{"a":"b"},"rank":2,"label":"hf cache"}`
	if err := json.Unmarshal([]byte(input), &model); err != nil {
		t.Fatal(err)
	}
	if model.Rank == nil || *model.Rank != 2 {
		t.Fatalf("rank = %v, want 2", model.Rank)
	}
	if model.Label == nil || *model.Label != "hf cache" {
		t.Fatalf("label = %v, want %q", model.Label, "hf cache")
	}
	encoded, err := MarshalJSON(model)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != input {
		t.Fatalf("round trip = %s, want %s", encoded, input)
	}

	var plain Model
	if err := json.Unmarshal([]byte(`{`+body+`}`), &plain); err != nil {
		t.Fatal(err)
	}
	if plain.Rank != nil || plain.Label != nil {
		t.Fatalf("unset fields decoded as rank = %v, label = %v", plain.Rank, plain.Label)
	}
	encoded, err = MarshalJSON(plain)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"rank"`) || strings.Contains(string(encoded), `"label"`) {
		t.Fatalf("unset fields marshal as %s", encoded)
	}
}
