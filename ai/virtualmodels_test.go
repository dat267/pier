package ai

import (
	"context"
	"testing"
)

// Port of coding-agent's withVirtualModels provider wrapper.

type fakeProviderStreams struct{}

func (fakeProviderStreams) Stream(model *Model, _ TranscriptContext, _ *StreamOptions) *AssistantMessageEventStream {
	return ErrorStreamForModel(model, ErrCodeStream, "physical")
}

func (fakeProviderStreams) StreamSimple(model *Model, _ TranscriptContext, _ *SimpleStreamOptions) *AssistantMessageEventStream {
	return ErrorStreamForModel(model, ErrCodeStream, "physical")
}

func TestWrapProviderWithVirtualModels(t *testing.T) {
	const virtualAPI = "pi-virtual"
	physical := &Model{ID: "sonnet", Provider: "p", API: "messages"}
	hidden := &Model{ID: "auto", Provider: "p", API: "messages"}
	provider := CreateProvider(CreateProviderOptions{
		ID: "p", Auth: ProviderAuth{APIKey: &ApiKeyAuth{Name: "p"}},
		Models: []*Model{physical, hidden}, Single: fakeProviderStreams{},
	})
	virtual := &Model{ID: "auto", Name: "Auto", Provider: "p", API: virtualAPI}
	wrapped := WrapProviderWithVirtualModels("p", provider, virtualAPI, []*Model{virtual})

	models := wrapped.GetModels()
	if len(models) != 2 || models[0].ID != "sonnet" || models[1].ID != "auto" || models[1].API != virtualAPI {
		t.Fatalf("models = %+v", models)
	}
	// Filtering keeps the virtual models regardless of credentials.
	filtered := wrapped.FilterModels([]*Model{physical, hidden, virtual}, nil)
	if len(filtered) != 2 || filtered[0].ID != "sonnet" || filtered[1].ID != "auto" || filtered[1].API != virtualAPI {
		t.Fatalf("filtered = %+v", filtered)
	}
	// Streaming a virtual model fails until it is routed.
	stream := wrapped.StreamSimple(virtual, TranscriptContext{}, &SimpleStreamOptions{})
	event, ok := stream.Next(context.Background())
	if !ok || event.Type != EventError || event.Error == nil {
		t.Fatalf("event = %+v, %v", event, ok)
	}
	// A physical model still reaches the wrapped implementation.
	physicalStream := wrapped.StreamSimple(physical, TranscriptContext{}, &SimpleStreamOptions{})
	physicalEvent, _ := physicalStream.Next(context.Background())
	if physicalEvent.Type != EventError || physicalEvent.Error == nil || physicalEvent.Error.ErrorMessage == nil ||
		*physicalEvent.Error.ErrorMessage != "physical" {
		t.Fatalf("event = %+v, want the wrapped implementation's stream", physicalEvent)
	}

	// A nil provider lists only the virtual models.
	only := WrapProviderWithVirtualModels("vp", nil, virtualAPI, []*Model{virtual})
	if models := only.GetModels(); len(models) != 1 || models[0].ID != "auto" {
		t.Fatalf("models = %+v", models)
	}
}

// Reference: pi v1.5.2 core/virtual-models.ts withVirtualModels also wraps
// filterAllModels as `[...filterAllModels(physical(models), credential),
// ...virtual(models)]`. Leaving it unwrapped in the clone kept a hidden
// physical model and dropped the virtual one.
func TestWrapProviderWithVirtualModelsWrapsFilterAllModels(t *testing.T) {
	const virtualAPI = "pi-virtual"
	physical := &Model{ID: "sonnet", Provider: "p", API: "messages"}
	hidden := &Model{ID: "auto", Provider: "p", API: "messages"}
	virtual := &Model{ID: "auto", Name: "Auto", Provider: "p", API: virtualAPI}
	provider := CreateProvider(CreateProviderOptions{
		ID: "p", Auth: ProviderAuth{APIKey: &ApiKeyAuth{Name: "p"}},
		Models: []*Model{physical, hidden}, Single: fakeProviderStreams{},
		FilterAllModels: func(models []*Model, _ *Credential) []*Model { return models },
	})
	wrapped := WrapProviderWithVirtualModels("p", provider, virtualAPI, []*Model{virtual})
	filtered := wrapped.FilterAllModels([]*Model{physical, hidden, virtual}, nil)
	if len(filtered) != 2 || filtered[0].ID != "sonnet" || filtered[1].API != virtualAPI {
		t.Fatalf("filtered = %+v, want the physical model and the virtual model", filtered)
	}
}

// pi v1.10.0 23b38e60d core/virtual-models.ts withVirtualModels:
// physical(models) filters out a physical chat model whose id the virtual model
// shares, but keeps non-chat models of another type with the same id.
func TestWrapProviderWithVirtualModelsHidesOnlyChatIDCollisions(t *testing.T) {
	const virtualAPI = "pi-virtual"
	chat := &Model{ID: "auto", Provider: "p", API: "messages"}
	image := &Model{ID: "auto", Provider: "p", API: "openai-images", Type: "image"}
	virtual := &Model{ID: "auto", Name: "Auto", Provider: "p", API: virtualAPI}
	provider := CreateProvider(CreateProviderOptions{
		ID: "p", Auth: ProviderAuth{APIKey: &ApiKeyAuth{Name: "p"}},
		Models: []*Model{chat, image}, Single: fakeProviderStreams{},
	})
	wrapped := WrapProviderWithVirtualModels("p", provider, virtualAPI, []*Model{virtual})

	all := wrapped.GetAllModels()
	if len(all) != 2 || all[0].ID != "auto" || all[0].Type != "image" || all[1].API != virtualAPI {
		t.Fatalf("GetAllModels = %+v, want the image model and the virtual model (chat hidden)", all)
	}
	chatModels := wrapped.GetModels()
	if len(chatModels) != 1 || chatModels[0].API != virtualAPI {
		t.Fatalf("GetModels = %+v, want only the virtual chat model", chatModels)
	}
	imageModels := wrapped.GetModelsOfType("image")
	if len(imageModels) != 1 || imageModels[0].ID != "auto" || imageModels[0].Type != "image" {
		t.Fatalf("GetModelsOfType(image) = %+v, want the physical image model", imageModels)
	}
}

// Reference: pi v1.11.0 1b602e5b5 packages/coding-agent/src/core/virtual-models.ts
// withVirtualModels forwards the base provider's getDefaultModelId.
func TestWrapProviderWithVirtualModelsPreservesProviderDefaultRecommendation(t *testing.T) {
	const virtualAPI = "pi-virtual"
	virtual := &Model{ID: "auto", Name: "Auto", Provider: "p", API: virtualAPI}
	provider := CreateProvider(CreateProviderOptions{
		ID:                "p",
		Auth:              ProviderAuth{APIKey: &ApiKeyAuth{Name: "p"}},
		Models:            []*Model{{ID: "sonnet", Provider: "p", API: "messages"}},
		Single:            fakeProviderStreams{},
		GetDefaultModelID: func() string { return "auto" },
	})
	wrapped := WrapProviderWithVirtualModels("p", provider, virtualAPI, []*Model{virtual})
	if wrapped.GetDefaultModelID == nil {
		t.Fatal("GetDefaultModelID is nil")
	}
	if got := wrapped.GetDefaultModelID(); got != "auto" {
		t.Fatalf("GetDefaultModelID = %q, want auto", got)
	}
}
