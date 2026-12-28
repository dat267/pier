package ai

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"
	"time"
)

// Port of packages/ai/src/models.ts and api/lazy.ts (lazyStream).

// ProviderStreams is the uniform stream contract of an API implementation
// module (types.ts ProviderStreams).
type ProviderStreams interface {
	Stream(model *Model, context TranscriptContext, options *StreamOptions) *AssistantMessageEventStream
	StreamSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream
}

// DeferredStreamer is the optional deferred-response capability of an API
// implementation (upstream's optional fetchDeferred/cancelDeferred).
type DeferredStreamer interface {
	FetchDeferred(model *Model, handle *DeferredHandle, options *StreamOptions) *AssistantMessageEventStream
	CancelDeferred(model *Model, handle *DeferredHandle, options *StreamOptions) error
}

// RefreshModelsContext is the argument to a dynamic provider's refresh.
type RefreshModelsContext struct {
	Credential *Credential
	Stored     *ModelsStoreEntry
	// BaseURL is the provider's effective base URL after configuration overrides.
	BaseURL      string
	Publish      func(publication ModelsPublication) bool
	AllowNetwork bool
	// Force is only defined when AllowNetwork is set (upstream passes
	// `force: allowNetwork ? force : undefined`).
	Force *bool
	Ctx   context.Context
}

// ModelsPublication publishes refreshed models. Update applies the new list
// to in-memory state. Persist writes the entry to the models store; nil with
// DeleteStored=false means no write, DeleteStored=true deletes the stored
// entry (upstream's persist: value | null | undefined).
type ModelsPublication struct {
	Update       func()
	Persist      *ModelsStoreEntry
	DeleteStored bool
}

// Provider is a model source with auth semantics. Built with CreateProvider
// (upstream: built-in provider factories and models.json custom providers
// both go through it).
type Provider struct {
	ID      string
	Name    string
	BaseURL string
	Headers ProviderHeaders
	Auth    ProviderAuth

	getModels func() []*Model
	// RefreshModels is the dynamic-provider refresh hook (nil for static).
	RefreshModels func(context *RefreshModelsContext) error
	// FilterModels is an optional provider policy for credential-specific chat availability.
	FilterModels func(models []*Model, credential *Credential) []*Model
	// FilterAllModels applies credential-specific availability across model types.
	FilterAllModels func(models []*Model, credential *Credential) []*Model
	// GetDefaultModelID is the provider's recommended chat model for the
	// current account, if known (upstream getDefaultModelId). Dynamic providers
	// update it in RefreshModels.
	GetDefaultModelID func() string
	// RefreshModelsAuth is how the network refresh phase resolves auth:
	// "credential" (the default) receives the effective credential, refreshing an
	// expired OAuth token first; "configured" only requires the provider to be
	// configured and passes no credential, for a catalog served by another
	// source (upstream models.ts refreshModelsAuth).
	RefreshModelsAuth string

	// ChatApis lists the chat APIs stream/streamSimple implement, also before
	// the provider lists a model on them (upstream Provider.chatApis).
	ChatApis []string
	// ImageApis lists the image APIs generateImages implements.
	ImageApis []string
	// ClassifierApis lists the classifier APIs classify implements.
	ClassifierApis []string

	// streamsFor dispatches on model.api (single implementation or per-API map).
	streamsFor  func(model *Model) ProviderStreams
	classifiers map[string]ProviderClassifier
	images      map[string]ProviderImages
	// classifierSupport/imageSupport record that a composed provider exposes
	// classify/generateImages even when no implementation is registered yet, so
	// an unknown api is reported as unimplemented rather than unsupported.
	classifierSupport bool
	imageSupport      bool
	// hasDeferredFetch mirrors createProvider's conditional deferred exposure.
	hasDeferredFetch bool
}

// GetAllModels returns every current model, regardless of type.
func (p *Provider) GetAllModels() []*Model { return p.getModels() }

// GetModels returns the current known chat models, sync. Models without a
// type and models explicitly typed "chat" are chat models (upstream models.ts).
func (p *Provider) GetModels() []*Model { return p.GetModelsOfType("chat") }

// GetModelsOfType returns the current models of one type. Missing model types
// default to chat, matching upstream getModelType.
func (p *Provider) GetModelsOfType(modelType string) []*Model {
	models := p.getModels()
	filtered := make([]*Model, 0, len(models))
	for _, model := range models {
		typeName := cmp.Or(model.Type, "chat")
		if typeName == modelType {
			filtered = append(filtered, model)
		}
	}
	return filtered
}

// GetClassifierModels returns the current classifier models.
func (p *Provider) GetClassifierModels() []*Model { return p.GetModelsOfType("classifier") }

// GetClassifierImplementations returns a snapshot of classifier API dispatchers.
func (p *Provider) GetClassifierImplementations() map[string]ProviderClassifier {
	return maps.Clone(p.classifiers)
}

// SupportsClassification reports whether the provider has any classifier
// implementation.
func (p *Provider) SupportsClassification() bool {
	return p.classifierSupport || len(p.classifiers) > 0
}

// GetImageImplementations returns a snapshot of image API dispatchers.
func (p *Provider) GetImageImplementations() map[string]ProviderImages {
	return maps.Clone(p.images)
}

// SupportsImageGeneration reports whether the provider has any image
// implementation.
func (p *Provider) SupportsImageGeneration() bool { return p.imageSupport || len(p.images) > 0 }

// streamsForModel resolves the API implementation for a model.
func (p *Provider) streamsForModel(model *Model) ProviderStreams { return p.streamsFor(model) }

// Stream streams a normalized transcript.
func (p *Provider) Stream(model *Model, context TranscriptContext, options *StreamOptions) *AssistantMessageEventStream {
	return dispatchStreams(p, model, func(s ProviderStreams) *AssistantMessageEventStream {
		return s.Stream(model, context, options)
	})
}

// StreamSimple streams with reasoning/tool-selection options.
func (p *Provider) StreamSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	return dispatchStreams(p, model, func(s ProviderStreams) *AssistantMessageEventStream {
		return s.StreamSimple(model, context, options)
	})
}

// Classify dispatches a structured classification request to its model API.
// Like upstream Provider.classify, it always returns a result instead of an error.
func (p *Provider) Classify(model *Model, context ClassifierContext, options *ClassifierOptions) *ClassifierResult {
	if model == nil {
		return classifierErrorResult(&Model{}, NewModelsError(ErrCodeProvider, "Missing classifier model", nil), options)
	}
	if !IsModelType(model, "classifier") {
		return classifierErrorResult(model, NewModelsError(ErrCodeProvider, fmt.Sprintf("Model %s/%s is not a classifier model", model.Provider, model.ID), nil), options)
	}
	implementation := p.classifiers[model.API]
	if implementation == nil {
		return classifierErrorResult(model, NewModelsError(ErrCodeProvider, fmt.Sprintf("Provider %s has no classifier implementation for \"%s\"", p.ID, model.API), nil), options)
	}
	return implementation.Classify(model, context, options)
}

// GenerateImages dispatches an image-generation request to its model API.
func (p *Provider) GenerateImages(model *Model, context ImagesContext, options *ImagesOptions) *AssistantImages {
	if model == nil {
		model = &Model{}
	}
	if !IsModelType(model, "image") {
		return imagesError(model, fmt.Sprintf("Model %s/%s is not an image model", model.Provider, model.ID), options)
	}
	implementation := p.images[model.API]
	if implementation == nil {
		return imagesError(model, fmt.Sprintf("Provider %s has no image generation implementation for \"%s\"", p.ID, model.API), options)
	}
	return implementation.GenerateImages(model, context, options)
}

func dispatchStreams(p *Provider, model *Model, run func(ProviderStreams) *AssistantMessageEventStream) *AssistantMessageEventStream {
	streams := p.streamsFor(model)
	if streams == nil {
		return LazyStream(model, func() (eventSource, error) {
			return nil, NewModelsError(ErrCodeStream, fmt.Sprintf("Provider %s has no API implementation for \"%s\"", p.ID, model.API), nil)
		})
	}
	return run(streams)
}

// FetchDeferred fetches a deferred response when the API implementation
// supports it; otherwise the stream terminates with an error.
func (p *Provider) FetchDeferred(model *Model, handle *DeferredHandle, options *StreamOptions) *AssistantMessageEventStream {
	return LazyStream(model, func() (eventSource, error) {
		implementation := p.streamsForModel(model)
		d, ok := implementation.(DeferredStreamer)
		if implementation == nil || !ok {
			return nil, NewModelsError(ErrCodeProvider, fmt.Sprintf("Provider %s does not support deferred responses for \"%s\"", p.ID, model.API), nil)
		}
		return AsEventSource(d.FetchDeferred(model, handle, options)), nil
	})
}

// CancelDeferred cancels a deferred response when supported.
func (p *Provider) CancelDeferred(model *Model, handle *DeferredHandle, options *StreamOptions) error {
	implementation := p.streamsForModel(model)
	d, ok := implementation.(DeferredStreamer)
	if implementation == nil || !ok {
		return NewModelsError(ErrCodeProvider, fmt.Sprintf("Provider %s cannot cancel deferred responses for \"%s\"", p.ID, model.API), nil)
	}
	return d.CancelDeferred(model, handle, options)
}

// StreamFunction is the generic stream function contract (types.ts).
type StreamFunction func(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream

// CreateProviderOptions are the parts for CreateProvider.
type CreateProviderOptions struct {
	ID      string
	Name    string // default: ID
	BaseURL string
	Headers ProviderHeaders
	// Auth is required — every provider has auth semantics, even
	// ambient/keyless ones.
	Auth ProviderAuth
	// Models is the static baseline model list (empty for purely dynamic
	// providers).
	Models []*Model
	// ModelsGetter, when set, supplies the current model list on every read
	// (upstream's getModels closure). It replaces Models as the baseline; the
	// dynamic overlay is still merged on top.
	ModelsGetter func() []*Model
	// FetchModels fetches a dynamic model overlay. CreateProvider restores
	// and publishes it transactionally, unless IgnoreStoredModels is set.
	FetchModels func(context *RefreshModelsContext) ([]*Model, error)
	// IgnoreStoredModels skips restoring a persisted models-store overlay.
	// Providers with a complete compiled catalog use it when a stale stored
	// entry would otherwise override corrected model limits.
	IgnoreStoredModels bool
	FilterModels       func(models []*Model, credential *Credential) []*Model
	// FilterAllModels applies credential-specific availability across model types.
	FilterAllModels func(models []*Model, credential *Credential) []*Model
	// GetDefaultModelID is the optional provider-recommended default chat model id.
	GetDefaultModelID func() string
	// RefreshModelsAuth selects how the network refresh phase resolves auth
	// ("credential" or "configured", see Provider.RefreshModelsAuth).
	RefreshModelsAuth string
	// Single is one API implementation for all models.
	Single ProviderStreams
	// ByAPI dispatches on model.api for mixed-API providers.
	ByAPI map[string]ProviderStreams
	// Classifiers dispatches structured classification by model.api.
	Classifiers map[string]ProviderClassifier
	// Images dispatches image generation by model.api.
	Images map[string]ProviderImages
	// EnableClassification/EnableImageGeneration expose the operations even
	// with an empty implementation map (the models.json composer sets them when
	// declared models of that type need a registry lookup or an unknown-api
	// error).
	EnableClassification  bool
	EnableImageGeneration bool
}

// CreateProvider builds a provider from parts. A single API streams all
// models; a per-API map dispatches on Model.API, and a model whose api has
// no entry produces a stream error.
// hasKnownModelType reports whether this version knows the model's type
// (upstream models.ts hasKnownModelType).
func hasKnownModelType(model *Model) bool {
	switch GetModelType(model) {
	case "chat", "image", "classifier":
		return true
	}
	return false
}

// withKnownModelTypes drops models whose type this version does not know,
// copying the entry the way upstream withKnownModelTypes structuredClones it.
func withKnownModelTypes(entry *ModelsStoreEntry) *ModelsStoreEntry {
	if entry == nil {
		return nil
	}
	models := make([]*Model, 0, len(entry.Models))
	for _, model := range entry.Models {
		if model != nil && hasKnownModelType(model) {
			models = append(models, model)
		}
	}
	copied := *entry
	copied.Models = models
	return &copied
}

// mergeProviderModels merges a provider's static baseline with its published
// dynamic catalog, keyed by model type and id; a dynamic entry replaces a
// baseline entry with the same key and otherwise appends (upstream
// setDynamicModels).
func mergeProviderModels(baseline []*Model, getter func() []*Model, dynamic []*Model) []*Model {
	if getter != nil {
		baseline = getter()
	}
	merged := append([]*Model{}, baseline...)
	for _, model := range dynamic {
		index := slices.IndexFunc(merged, func(entry *Model) bool {
			return GetModelType(entry) == GetModelType(model) && entry.ID == model.ID
		})
		if index >= 0 {
			merged[index] = model
		} else {
			merged = append(merged, model)
		}
	}
	return merged
}

func CreateProvider(input CreateProviderOptions) *Provider {
	var dynamicMu sync.Mutex
	var dynamicModels []*Model
	// merged caches the baseline+dynamic catalog. D800: the merge used to run on
	// every read with a per-model scan, so Models.getModel() was quadratic in
	// catalog size (300 baseline + 5,000 fetched models: 100 lookups took 8.6 s
	// where the reference takes 8 ms). It now runs once per publish, which is
	// every path that assigns dynamicModels (#12311/#12366).
	var merged []*Model
	currentModels := func() []*Model {
		// A ModelsGetter derives the baseline from live state (remoteCatalogProvider
		// layers a persisted overlay onto another provider's catalog), so its answer
		// changes without a publish here and must never be cached: doing so served
		// the catalog that existed at the first read for the rest of the process
		// (D804).
		if input.ModelsGetter != nil {
			dynamicMu.Lock()
			dynamic := dynamicModels
			dynamicMu.Unlock()
			return mergeProviderModels(input.Models, input.ModelsGetter, dynamic)
		}
		dynamicMu.Lock()
		defer dynamicMu.Unlock()
		if merged != nil {
			return merged
		}
		merged = mergeProviderModels(input.Models, nil, dynamicModels)
		return merged
	}
	// setDynamicModels installs a published catalog and invalidates the merge.
	setDynamicModels := func(models []*Model) {
		dynamicMu.Lock()
		dynamicModels = models
		merged = nil
		dynamicMu.Unlock()
	}

	var streamsFor func(model *Model) ProviderStreams
	if input.Single != nil {
		single := input.Single
		streamsFor = func(*Model) ProviderStreams { return single }
	} else {
		byAPI := input.ByAPI
		streamsFor = func(model *Model) ProviderStreams { return byAPI[model.API] }
	}

	classifiers := map[string]ProviderClassifier{}
	for api, implementation := range input.Classifiers {
		if implementation != nil {
			classifiers[api] = implementation
		}
	}
	if len(classifiers) == 0 {
		classifiers = nil
	}
	var images map[string]ProviderImages
	for api, implementation := range input.Images {
		if implementation == nil {
			continue
		}
		if images == nil {
			images = map[string]ProviderImages{}
		}
		images[api] = implementation
	}
	p := &Provider{
		ID:                input.ID,
		Name:              input.Name,
		BaseURL:           input.BaseURL,
		Headers:           input.Headers,
		Auth:              input.Auth,
		getModels:         currentModels,
		FilterModels:      input.FilterModels,
		FilterAllModels:   input.FilterAllModels,
		GetDefaultModelID: input.GetDefaultModelID,
		RefreshModelsAuth: input.RefreshModelsAuth,
		streamsFor:        streamsFor,
		classifiers:       classifiers,
		images:            images,
		classifierSupport: input.EnableClassification,
		imageSupport:      input.EnableImageGeneration,
	}
	if p.Name == "" {
		p.Name = input.ID
	}
	if len(classifiers) > 0 {
		p.ClassifierApis = slices.Sorted(maps.Keys(classifiers))
	}
	if len(images) > 0 {
		p.ImageApis = slices.Sorted(maps.Keys(images))
	}
	if input.Single != nil {
		seen := map[Api]bool{}
		for _, model := range input.Models {
			if model == nil || GetModelType(model) != "chat" || seen[model.API] {
				continue
			}
			seen[model.API] = true
			p.ChatApis = append(p.ChatApis, model.API)
		}
	} else {
		for api, streams := range input.ByAPI {
			if streams != nil {
				p.ChatApis = append(p.ChatApis, api)
			}
		}
		slices.Sort(p.ChatApis)
	}

	if input.FetchModels != nil {
		fetch := input.FetchModels
		p.RefreshModels = func(context *RefreshModelsContext) error {
			if context.Stored != nil && !input.IgnoreStoredModels {
				var restored []*Model
				for _, model := range context.Stored.Models {
					if model.Provider == input.ID {
						restored = append(restored, model)
					}
				}
				published := context.Publish(ModelsPublication{
					Update: func() { setDynamicModels(restored) },
				})
				if !published {
					return nil
				}
			}
			if !context.AllowNetwork || ctxErr(context.Ctx) != nil {
				return nil
			}
			refreshed, err := fetch(context)
			if err != nil {
				return err
			}
			if ctxErr(context.Ctx) != nil {
				return nil
			}
			known := make([]*Model, 0, len(refreshed))
			for _, model := range refreshed {
				if model != nil && hasKnownModelType(model) {
					known = append(known, model)
				}
			}
			refreshed = known
			checkedAt := timeNowMS()
			context.Publish(ModelsPublication{
				Persist: &ModelsStoreEntry{Models: refreshed, CheckedAt: &checkedAt},
				Update:  func() { setDynamicModels(refreshed) },
			})
			return nil
		}
	}

	// Conditionally expose deferred capabilities (upstream checks whether
	// any implementation declares them).
	if input.Single != nil {
		_, p.hasDeferredFetch = input.Single.(DeferredStreamer)
	} else {
		for _, s := range input.ByAPI {
			if _, ok := s.(DeferredStreamer); ok {
				p.hasDeferredFetch = true
			}
		}
	}
	return p
}

// HasDeferred reports whether deferred responses are supported by any of the
// provider's API implementations.
func (p *Provider) HasDeferred() bool { return p.hasDeferredFetch }

// eventSource is the minimal surface LazyStream forwards from.
type eventSource interface {
	// Forward pushes every remaining event into target and ends it.
	forwardInto(target *AssistantMessageEventStream)
}

// streamSource adapts an AssistantMessageEventStream to eventSource.
type streamSource struct{ inner *AssistantMessageEventStream }

func (s streamSource) forwardInto(target *AssistantMessageEventStream) {
	ctx := context.Background()
	for {
		event, ok := s.inner.Next(ctx)
		if !ok {
			break
		}
		target.Push(event)
	}
	result, err := s.inner.Result(ctx)
	if err != nil {
		target.End(nil)
		return
	}
	target.End(&result)
}

// LazyStream returns a stream synchronously while running async setup (auth
// resolution, lazy module loading) behind it. Setup failures terminate the
// stream with an error event (port of api/lazy.ts lazyStream).
func LazyStream(model *Model, setup func() (eventSource, error)) *AssistantMessageEventStream {
	return lazyStream(nil, model, setup)
}

// LazyStreamForRequest is LazyStream for a request that carries a context: a
// setup failure caused by that context being canceled is the abort it is, not a
// provider error. Upstream's applyAuth calls signal.throwIfAborted, so a cancel
// during auth resolution never reaches the model as a provider failure; the port
// reports its canonical abort text instead of Go's transport wording (D256).
func LazyStreamForRequest(ctx context.Context, model *Model, setup func() (eventSource, error)) *AssistantMessageEventStream {
	return lazyStream(ctx, model, setup)
}

func lazyStream(ctx context.Context, model *Model, setup func() (eventSource, error)) *AssistantMessageEventStream {
	// Setup can take a while (auth resolution, lazy module loading), so the
	// failure message keeps the request start time, not the failure time
	// (upstream #10549).
	startedAt := timeNowMS()
	outer := NewAssistantMessageEventStream()
	go func() {
		inner, err := setup()
		if err != nil {
			// api/lazy.ts:83-84 picks the stop reason from `signal?.aborted`
			// before building the message, so a cancel during setup is an abort,
			// not an error: the transcript then renders "Operation aborted"
			// instead of "Error: Request was aborted" (D846).
			reason := StopError
			aborted := ctxErr(ctx) != nil && isContextError(err)
			if aborted {
				reason = StopAborted
			}
			message := createSetupErrorMessage(model, err, startedAt, reason)
			if aborted {
				abortText := RequestAbortedMessage
				message.ErrorMessage = &abortText
			}
			outer.Push(AssistantMessageEvent{Type: EventError, Reason: reason, Error: message})
			outer.End(&message)
			return
		}
		inner.forwardInto(outer)
	}()
	return outer
}

// AsEventSource adapts an AssistantMessageEventStream for LazyStream setups.
func AsEventSource(s *AssistantMessageEventStream) eventSource { return streamSource{inner: s} }

// LazyStreamFunc builds a stream whose source is created on first consumption
// (upstream lazyStream with an async factory). The factory returns a stream that
// is forwarded into the outer stream.
func LazyStreamFunc(model *Model, create func() (*AssistantMessageEventStream, error)) *AssistantMessageEventStream {
	return LazyStream(model, func() (eventSource, error) {
		return lazyStreamSource(create)
	})
}

// LazyStreamFuncForRequest is LazyStreamFunc for a request context; see
// LazyStreamForRequest.
func LazyStreamFuncForRequest(ctx context.Context, model *Model, create func() (*AssistantMessageEventStream, error)) *AssistantMessageEventStream {
	return LazyStreamForRequest(ctx, model, func() (eventSource, error) {
		return lazyStreamSource(create)
	})
}

func lazyStreamSource(create func() (*AssistantMessageEventStream, error)) (eventSource, error) {
	inner, err := create()
	if err != nil {
		return nil, err
	}
	return AsEventSource(inner), nil
}

// ErrorStreamForModel builds a lazy stream that terminates with a typed
// provider error (used when no implementation can serve a model).
func ErrorStreamForModel(model *Model, code string, message string) *AssistantMessageEventStream {
	return LazyStream(model, func() (eventSource, error) {
		return nil, NewModelsError(code, message, nil)
	})
}

func createSetupErrorMessage(model *Model, err error, timestamp int64, stopReason string) *AssistantMessage {
	msg := err.Error()
	return &AssistantMessage{
		API:          model.API,
		Provider:     model.Provider,
		Model:        model.ID,
		Usage:        Usage{Cost: UsageCost{}},
		StopReason:   stopReason,
		ErrorMessage: &msg,
		Timestamp:    timestamp,
	}
}

func timeNowMS() int64 { return time.Now().UnixMilli() }

// bgCtx is context.Background (named to avoid clashing with ai.Context).
func bgCtx() context.Context { return context.Background() }
func nowUnixMilli() int64    { return time.Now().UnixMilli() }

// ModelsStreamOptions is the Models-level stream request options; the header
// transform rides on the shared StreamOptions (upstream
// ModelsRequestTransforms).
type ModelsStreamOptions struct {
	StreamOptions
}

// ModelsClassifierOptions are the classifier request options after Models auth transforms.
type ModelsClassifierOptions struct {
	ClassifierOptions
}

// ModelsImagesOptions are the image request options after Models auth
// transforms.
type ModelsImagesOptions = ImagesOptions

// ModelsSimpleStreamOptions is the SimpleStreamOptions variant.
type ModelsSimpleStreamOptions struct {
	SimpleStreamOptions
}

// Models is the runtime collection of providers plus auth application and
// stream convenience (upstream Models/MutableModels; mutability is inherent
// to the Go struct).
type Models struct {
	mu          sync.Mutex
	providers   map[string]*Provider
	credentials CredentialStore
	modelsStore ModelsStore
	authContext AuthContext
	identity    *ClientIdentity
	// refresh bookkeeping (upstream refreshGenerations/refreshControllers)
	refreshGenerations map[string]int
	refreshCancels     map[string]context.CancelFunc
	// publication serialization per provider
	publicationMu map[string]*sync.Mutex
}

// CreateModels builds a Models collection.
func CreateModels(options *CreateModelsOptions) *Models {
	m := &Models{
		providers:          map[string]*Provider{},
		refreshGenerations: map[string]int{},
		refreshCancels:     map[string]context.CancelFunc{},
		publicationMu:      map[string]*sync.Mutex{},
	}
	if options != nil {
		m.identity = options.Identity
	}
	if options != nil && options.Credentials != nil {
		m.credentials = options.Credentials
	} else {
		m.credentials = NewInMemoryCredentialStore()
	}
	if options != nil && options.ModelsStore != nil {
		m.modelsStore = options.ModelsStore
	} else {
		m.modelsStore = NewInMemoryModelsStore()
	}
	if options != nil && options.AuthContext != nil {
		m.authContext = options.AuthContext
	} else {
		m.authContext = DefaultAuthContext{}
	}
	return m
}

// CreateModelsOptions are CreateModels dependencies.
type CreateModelsOptions struct {
	Credentials CredentialStore
	ModelsStore ModelsStore
	AuthContext AuthContext
	// Identity is the default request identity; request fields override it.
	Identity *ClientIdentity
}

// SetProvider upserts by Provider.ID (ids are unique).
func (m *Models) SetProvider(provider *Provider) {
	m.mu.Lock()
	m.supersedeProviderRefreshLocked(provider.ID)
	m.providers[provider.ID] = provider
	m.mu.Unlock()
}

// DeleteProvider removes a provider.
func (m *Models) DeleteProvider(id string) {
	m.mu.Lock()
	m.supersedeProviderRefreshLocked(id)
	delete(m.providers, id)
	m.mu.Unlock()
}

// ClearProviders removes all providers.
func (m *Models) ClearProviders() {
	m.mu.Lock()
	ids := map[string]bool{}
	for id := range m.providers {
		ids[id] = true
	}
	for id := range m.refreshCancels {
		ids[id] = true
	}
	for id := range ids {
		m.supersedeProviderRefreshLocked(id)
	}
	m.providers = map[string]*Provider{}
	m.mu.Unlock()
}

// ReplaceProviders installs a complete provider set in one step. Clearing the set and
// adding the providers back one at a time leaves a window in which a reader sees the set
// empty or half-filled; a whole-set swap has no such window. See D211 in coding's
// rebuildProviders, which is the caller that needs it.
func (m *Models) ReplaceProviders(providers []*Provider) {
	next := make(map[string]*Provider, len(providers))
	for _, provider := range providers {
		if provider == nil {
			continue
		}
		next[provider.ID] = provider
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.providers {
		m.supersedeProviderRefreshLocked(id)
	}
	m.providers = next
}

// GetProviders returns all providers, sorted by id (D483). The reference keeps
// registration order; a Go map has none, so the order is canonical instead.
func (m *Models) GetProviders() []*Provider {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Provider, 0, len(m.providers))
	for _, p := range m.providers {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// GetProvider returns one provider by id.
func (m *Models) GetProvider(id string) *Provider {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.providers[id]
}

// GetModels returns last-known models from one provider or all providers.
// Best-effort: a panicking provider yields no models.
func (m *Models) GetModels(providerID string) []*Model {
	m.mu.Lock()
	if providerID != "" {
		entry, ok := m.providers[providerID]
		m.mu.Unlock()
		if !ok {
			return nil
		}
		return safeModels(entry)
	}
	providers := make([]*Provider, 0, len(m.providers))
	for _, entry := range m.providers {
		providers = append(providers, entry)
	}
	m.mu.Unlock()
	var models []*Model
	for _, entry := range providers {
		models = append(models, safeModels(entry)...)
	}
	return models
}

func safeModels(p *Provider) (out []*Model) {
	defer func() {
		if r := recover(); r != nil {
			out = nil
		}
	}()
	return p.GetModels()
}

// GetModel returns one chat model by provider and id.
func (m *Models) GetModel(providerID, id string) *Model {
	for _, model := range m.GetModels(providerID) {
		if model.ID == id {
			return model
		}
	}
	return nil
}

func safeAllModels(p *Provider) (out []*Model) {
	defer func() {
		if r := recover(); r != nil {
			out = nil
		}
	}()
	return p.GetAllModels()
}

// GetAllModels returns last-known models of every type from one provider or
// all providers (upstream Models.getAllModels).
func (m *Models) GetAllModels(providerID string) []*Model {
	if providerID != "" {
		provider := m.GetProvider(providerID)
		if provider == nil {
			return nil
		}
		return safeAllModels(provider)
	}
	var models []*Model
	for _, provider := range m.GetProviders() {
		models = append(models, safeAllModels(provider)...)
	}
	return models
}

// GetModelsOfType returns last-known models of one type (upstream
// Models.getModelsOfType).
func (m *Models) GetModelsOfType(modelType, providerID string) []*Model {
	models := m.GetAllModels(providerID)
	filtered := make([]*Model, 0, len(models))
	for _, model := range models {
		if GetModelType(model) == modelType {
			filtered = append(filtered, model)
		}
	}
	return filtered
}

// GetModelOfType returns one model of one type by provider and id.
func (m *Models) GetModelOfType(modelType, providerID, id string) *Model {
	for _, model := range m.GetModelsOfType(modelType, providerID) {
		if model.ID == id {
			return model
		}
	}
	return nil
}

// GetClassifierModels returns last-known classifier models from one provider or all providers.
func (m *Models) GetClassifierModels(providerID string) []*Model {
	m.mu.Lock()
	if providerID != "" {
		provider, ok := m.providers[providerID]
		m.mu.Unlock()
		if !ok {
			return nil
		}
		return safeClassifierModels(provider)
	}
	providers := make([]*Provider, 0, len(m.providers))
	for _, provider := range m.providers {
		providers = append(providers, provider)
	}
	m.mu.Unlock()
	var models []*Model
	for _, provider := range providers {
		models = append(models, safeClassifierModels(provider)...)
	}
	return models
}

func safeClassifierModels(provider *Provider) (out []*Model) {
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	return provider.GetClassifierModels()
}

func (m *Models) supersedeProviderRefreshLocked(providerID string) int {
	generation := m.refreshGenerations[providerID] + 1
	m.refreshGenerations[providerID] = generation
	if cancel, ok := m.refreshCancels[providerID]; ok {
		delete(m.refreshCancels, providerID)
		cancel()
	}
	return generation
}

// ModelsRefreshOptions tune Refresh.
type ModelsRefreshOptions struct {
	Providers    []string
	AllowNetwork *bool
	Force        *bool
	Ctx          context.Context
}

// ModelsRefreshResult reports refresh outcome per provider.
type ModelsRefreshResult struct {
	Aborted bool
	Errors  map[string]error
}

// Refresh refreshes selected configured dynamic providers concurrently (all
// when Providers is omitted). Provider errors and cancellation are returned
// without failing the whole call; static, unknown, and unconfigured
// providers are skipped.
func (m *Models) Refresh(options *ModelsRefreshOptions) ModelsRefreshResult {
	allowNetwork := true
	if options != nil && options.AllowNetwork != nil {
		allowNetwork = *options.AllowNetwork
	}
	callerCtx := context.Background()
	if options != nil && options.Ctx != nil {
		callerCtx = options.Ctx
	}
	errors := map[string]error{}
	if ctxErr(callerCtx) != nil {
		return ModelsRefreshResult{Aborted: true, Errors: errors}
	}
	var selected map[string]bool
	if options != nil && options.Providers != nil {
		selected = map[string]bool{}
		for _, id := range options.Providers {
			selected[id] = true
		}
	}

	m.mu.Lock()
	var refreshable []*Provider
	for _, p := range m.providers {
		if p.RefreshModels != nil && (selected == nil || selected[p.ID]) {
			refreshable = append(refreshable, p)
		}
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, provider := range refreshable {
		wg.Add(1)
		go func(provider *Provider) {
			defer wg.Done()
			m.mu.Lock()
			generation := m.supersedeProviderRefreshLocked(provider.ID)
			refreshCtx, cancel := context.WithCancel(callerCtx)
			m.refreshCancels[provider.ID] = cancel
			m.mu.Unlock()
			defer func() {
				m.mu.Lock()
				if m.refreshGenerations[provider.ID] == generation {
					delete(m.refreshCancels, provider.ID)
				}
				m.mu.Unlock()
				cancel()
			}()

			operation := func() error {
				storedCredential, credErr := readCredential(refreshCtx, m.credentials, provider.ID)

				// Restore cached provider state before auth resolution or
				// network access.
				if err := m.runProviderRefreshPhase(refreshCtx, provider, storedCredential, false, nil, generation); err != nil {
					return err
				}
				if credErr != nil {
					return credErr
				}
				if !allowNetwork || ctxErr(refreshCtx) != nil {
					return nil
				}

				network, err := m.resolveNetworkRefresh(refreshCtx, provider, storedCredential)
				if err != nil {
					return err
				}
				if network == nil {
					return nil
				}
				return m.runProviderRefreshPhase(refreshCtx, provider, network.credential, true, options.forceOrDefault(), generation)
			}

			if err := operation(); err != nil && ctxErr(refreshCtx) == nil {
				m.mu.Lock()
				errors[provider.ID] = err
				m.mu.Unlock()
			}
		}(provider)
	}
	wg.Wait()

	return ModelsRefreshResult{Aborted: ctxErr(callerCtx) != nil, Errors: errors}
}

func (o *ModelsRefreshOptions) forceOrDefault() *bool {
	if o != nil {
		return o.Force
	}
	return nil
}

func (m *Models) pubMu(providerID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	mu, ok := m.publicationMu[providerID]
	if !ok {
		mu = &sync.Mutex{}
		m.publicationMu[providerID] = mu
	}
	return mu
}

func (m *Models) publishProviderModels(signal context.Context, providerID string, generation int, publication ModelsPublication) bool {
	mu := m.pubMu(providerID)
	mu.Lock()
	defer mu.Unlock()
	m.mu.Lock()
	superseded := m.refreshGenerations[providerID] != generation
	m.mu.Unlock()
	if ctxErr(signal) != nil || superseded {
		return false
	}

	if publication.DeleteStored {
		if err := m.modelsStore.Delete(signal, providerID); err != nil {
			return false
		}
	} else if publication.Persist != nil {
		if err := m.modelsStore.Write(signal, providerID, publication.Persist); err != nil {
			return false
		}
	}

	m.mu.Lock()
	superseded = m.refreshGenerations[providerID] != generation
	m.mu.Unlock()
	if ctxErr(signal) != nil || superseded {
		return false
	}
	if publication.Update != nil {
		publication.Update()
	}
	return true
}

func (m *Models) runProviderRefreshPhase(signal context.Context, provider *Provider, credential *Credential, allowNetwork bool, force *bool, generation int) error {
	stored, err := m.modelsStore.Read(signal, provider.ID)
	if err != nil {
		return err
	}
	return provider.RefreshModels(&RefreshModelsContext{
		Credential: credential,
		Stored:     withKnownModelTypes(stored),
		BaseURL:    provider.BaseURL,
		Publish: func(publication ModelsPublication) bool {
			return m.publishProviderModels(signal, provider.ID, generation, publication)
		},
		AllowNetwork: allowNetwork,
		Force:        boolPtrWhen(allowNetwork, force),
		Ctx:          signal,
	})
}

func boolPtrWhen(cond bool, v *bool) *bool {
	if !cond {
		return nil
	}
	return v
}

// resolveNetworkRefresh resolves the auth for the network refresh phase, or nil
// when the provider is not configured (upstream models.ts resolveNetworkRefresh).
func (m *Models) resolveNetworkRefresh(signal context.Context, provider *Provider, stored *Credential) (*networkRefresh, error) {
	if provider.RefreshModelsAuth == "configured" {
		auth, err := m.checkProviderAuth(signal, provider, stored)
		if err != nil || auth == nil {
			return nil, err
		}
		return &networkRefresh{}, nil
	}
	credential, err := m.resolveRefreshCredential(signal, provider, stored)
	if err != nil || credential == nil {
		return nil, err
	}
	return &networkRefresh{credential: credential}, nil
}

// networkRefresh is the auth a network refresh phase runs with: a credential, or
// none for a provider whose catalog is served elsewhere.
type networkRefresh struct {
	credential *Credential
}

func (m *Models) resolveRefreshCredential(signal context.Context, provider *Provider, stored *Credential) (*Credential, error) {
	if stored != nil && stored.Type == CredentialOAuth {
		oauth := provider.Auth.OAuth
		if oauth == nil {
			return nil, nil
		}
		if nowUnixMilli() < stored.OAuth.Expires {
			return stored, nil
		}
		if ctxErr(signal) != nil {
			return nil, nil
		}
		// A refresh that has started survives cancellation or a superseding
		// model refresh, so a rotated refresh token is always persisted
		// (upstream bde882c74).
		refreshed, err := refreshStoredOAuthCredential(signal, m.credentials, provider.ID, oauth, func(current *OAuthCredential) bool {
			return nowUnixMilli() >= current.Expires
		})
		if err != nil {
			return nil, err
		}
		if refreshed == nil {
			return nil, nil
		}
		return &Credential{Type: CredentialOAuth, OAuth: refreshed}, nil
	}

	apiKey := provider.Auth.APIKey
	if apiKey == nil {
		return nil, nil
	}
	var credential *ApiKeyCredential
	if stored != nil && stored.Type == CredentialAPIKey {
		credential = stored.APIKey
	}
	result, err := apiKey.Resolve(AuthResolveInput{Ctx: m.authContext, Credential: credential, Ctx2: signal})
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, nil
	}
	return &Credential{Type: CredentialAPIKey, APIKey: &ApiKeyCredential{Key: result.Auth.APIKey, Env: result.Env}}, nil
}

func (m *Models) checkProviderAuth(signal context.Context, provider *Provider, credential *Credential) (*AuthCheck, error) {
	if credential != nil && credential.Type == CredentialOAuth {
		if provider.Auth.OAuth != nil {
			return &AuthCheck{Source: "OAuth", Type: AuthTypeOAuth}, nil
		}
		return nil, nil
	}
	apiKey := provider.Auth.APIKey
	if apiKey == nil {
		return nil, nil
	}
	if apiKey.Check != nil {
		var apiCredential *ApiKeyCredential
		if credential != nil && credential.Type == CredentialAPIKey {
			apiCredential = credential.APIKey
		}
		check, err := apiKey.Check(AuthResolveInput{Ctx: m.authContext, Credential: apiCredential, Ctx2: signal})
		if err != nil {
			return nil, NewModelsError(ErrCodeAuth, fmt.Sprintf("API key auth check failed for provider %s", provider.ID), err)
		}
		return check, nil
	}
	// Resolve with the credential already read above: reading it again could
	// find an expired OAuth credential written meanwhile and refresh it, which
	// checking auth must never do (pi v1.11.0 7df308e0b, #11692).
	var apiCredential *ApiKeyCredential
	if credential != nil && credential.Type == CredentialAPIKey {
		apiCredential = credential.APIKey
	}
	resolution, err := apiKey.Resolve(AuthResolveInput{Ctx: m.authContext, Credential: apiCredential, Ctx2: signal})
	if err != nil {
		return nil, NewModelsError(ErrCodeAuth, fmt.Sprintf("API key auth failed for provider %s", provider.ID), err)
	}
	if resolution != nil {
		return &AuthCheck{Source: resolution.Source, Type: AuthTypeAPIKey}, nil
	}
	return nil, nil
}

// CheckAuth checks whether a provider has complete auth configuration
// without refreshing OAuth.
func (m *Models) CheckAuth(ctx context.Context, providerID string) (*AuthCheck, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	m.mu.Lock()
	provider := m.providers[providerID]
	m.mu.Unlock()
	if provider == nil {
		return nil, nil
	}
	credential, err := readCredential(ctx, m.credentials, providerID)
	if err != nil {
		return nil, err
	}
	return m.checkProviderAuth(ctx, provider, credential)
}

// authenticatedProvider pairs a provider with the credential its auth check
// passed with.
type authenticatedProvider struct {
	provider   *Provider
	credential *Credential
}

// authenticatedProviders lists the providers (one when providerID is set)
// whose auth check passes, with their credentials (port of models.ts
// getAuthenticatedProviders). Upstream checks them concurrently and fails on
// any error before filtering; this checks them in order with the same result.
func (m *Models) authenticatedProviders(ctx context.Context, providerID string) ([]authenticatedProvider, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	var providers []*Provider
	if providerID != "" {
		m.mu.Lock()
		if provider := m.providers[providerID]; provider != nil {
			providers = []*Provider{provider}
		}
		m.mu.Unlock()
	} else {
		providers = m.GetProviders()
	}
	var out []authenticatedProvider
	for _, provider := range providers {
		credential, err := readCredential(ctx, m.credentials, provider.ID)
		if err != nil {
			return nil, err
		}
		auth, err := m.checkProviderAuth(ctx, provider, credential)
		if err != nil {
			return nil, err
		}
		if auth != nil {
			out = append(out, authenticatedProvider{provider, credential})
		}
	}
	return out, nil
}

// GetAvailable returns models whose providers have complete auth
// configuration.
func (m *Models) GetAvailable(ctx context.Context, providerID string) ([]*Model, error) {
	authenticated, err := m.authenticatedProviders(ctx, providerID)
	if err != nil {
		return nil, err
	}
	var out []*Model
	for _, entry := range authenticated {
		provider, credential := entry.provider, entry.credential
		models := provider.GetModels()
		if provider.FilterModels != nil {
			models = provider.FilterModels(models, credential)
		}
		out = append(out, models...)
	}
	return out, nil
}

// GetAllAvailable returns authenticated models of every type. Providers can
// define an all-model filter; otherwise chat-only filters preserve other types.
func (m *Models) GetAllAvailable(ctx context.Context, providerID string) ([]*Model, error) {
	authenticated, err := m.authenticatedProviders(ctx, providerID)
	if err != nil {
		return nil, err
	}
	var out []*Model
	for _, entry := range authenticated {
		provider, credential := entry.provider, entry.credential
		models := provider.GetAllModels()
		if provider.FilterAllModels != nil {
			models = provider.FilterAllModels(models, credential)
		} else if provider.FilterModels != nil {
			availableChat := make(map[string]bool)
			for _, model := range provider.FilterModels(provider.GetModels(), credential) {
				availableChat[model.ID] = true
			}
			filtered := make([]*Model, 0, len(models))
			for _, model := range models {
				if (model.Type != "" && model.Type != "chat") || availableChat[model.ID] {
					filtered = append(filtered, model)
				}
			}
			models = filtered
		}
		out = append(out, models...)
	}
	return out, nil
}

// GetAvailableOfType returns authenticated models of one type.
func (m *Models) GetAvailableOfType(ctx context.Context, modelType, providerID string) ([]*Model, error) {
	models, err := m.GetAllAvailable(ctx, providerID)
	if err != nil {
		return nil, err
	}
	var available []*Model
	for _, model := range models {
		typeName := cmp.Or(model.Type, "chat")
		if typeName == modelType {
			available = append(available, model)
		}
	}
	return available, nil
}

// GetAuth resolves provider-scoped auth by provider id.
func (m *Models) GetAuth(providerID string, overrides *AuthResolutionOverrides) (*AuthResult, error) {
	m.mu.Lock()
	provider := m.providers[providerID]
	m.mu.Unlock()
	if provider == nil {
		return nil, nil
	}
	return ResolveProviderAuth(provider.ID, provider.Auth, m.credentials, m.authContext, overrides)
}

// GetAuthForModel resolves provider auth plus static model headers.
// Returns nil when the provider is unknown or unconfigured.
func (m *Models) GetAuthForModel(model *Model, overrides *AuthResolutionOverrides) (*AuthResult, error) {
	result, err := m.GetAuth(model.Provider, overrides)
	if err != nil || result == nil || len(model.Headers) == 0 {
		return result, err
	}
	result.Auth.Headers = MergeHeaders(result.Auth.Headers, headersOf(model.Headers))
	return result, nil
}

func headersOf(h map[string]string) ProviderHeaders {
	out := ProviderHeaders{}
	for k, v := range h {
		value := v
		out[k] = &value
	}
	return out
}

// MergeHeaders merges header maps case-insensitively; override values win
// and a nil override value deletes the base header (port of mergeHeaders).
func MergeHeaders(base, override ProviderHeaders) ProviderHeaders {
	if base == nil && override == nil {
		return nil
	}
	merged := ProviderHeaders{}
	maps.Copy(merged, base)
	// The override is a Go map, so two spellings of one header would be applied
	// in map order and the survivor would change between runs. Visit them in a
	// fixed order with the exact lower-case spelling last, as GetBetaFeatures
	// does (D613).
	for _, name := range sortedByFold(override) {
		value := override[name]
		lower := lowerName(name)
		for existing := range merged {
			if lowerName(existing) == lower {
				delete(merged, existing)
			}
		}
		merged[name] = value
	}
	return merged
}

// sortedByFold returns a header map's keys in ascending byte order. A caller
// that deletes case-variant siblings while merging must visit the keys in a
// fixed order, because Go map iteration is randomized (D613).
func sortedByFold(headers ProviderHeaders) []string {
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func lowerName(s string) string {
	out := []rune(s)
	for i, r := range out {
		if r >= 'A' && r <= 'Z' {
			out[i] = r + ('a' - 'A')
		}
	}
	return string(out)
}

func (m *Models) requireProvider(model *Model) (*Provider, error) {
	m.mu.Lock()
	provider := m.providers[model.Provider]
	m.mu.Unlock()
	if provider == nil {
		return nil, NewModelsError(ErrCodeProvider, fmt.Sprintf("Unknown provider: %s", model.Provider), nil)
	}
	return provider, nil
}

// requireChatProvider rejects non-chat models before provider lookup, as
// models.ts assertChatModel does for the chat stream entry points.
func (m *Models) requireChatProvider(model *Model) (*Provider, error) {
	if GetModelType(model) != "chat" {
		return nil, NewModelsError(ErrCodeProvider, fmt.Sprintf("Model %s/%s is not a chat model", model.Provider, model.ID), nil)
	}
	return m.requireProvider(model)
}

// applyAuth resolves auth and merges request options. Explicit request
// options win per-field; the Models-only transform runs last.
func (m *Models) applyAuth(model *Model, options *ModelsStreamOptions) (*Model, *ModelsStreamOptions, error) {
	if options == nil {
		options = &ModelsStreamOptions{}
	}
	if _, err := m.requireProvider(model); err != nil {
		return nil, nil, err
	}
	resolution, err := m.GetAuthForModel(model, &AuthResolutionOverrides{
		APIKey: options.APIKey, APIKeySet: options.APIKeySet,
		Env: options.Env,
		Ctx: options.Ctx,
	})
	if err != nil {
		return nil, nil, err
	}
	if resolution == nil {
		return nil, nil, NewModelsError(ErrCodeAuth, fmt.Sprintf("Provider is not configured: %s", model.Provider), nil)
	}
	requestModel, requestOptions := ApplyResolvedAuth(model, resolution.Auth, resolution.Env, options.StreamOptions)
	requestOptions.Identity = MergeClientIdentity(m.identity, options.Identity)
	return requestModel, &ModelsStreamOptions{StreamOptions: requestOptions}, nil
}

// ApplyResolvedAuth layers an already-resolved credential onto a request: the
// explicit option fields win per-field, the resolved environment is overlaid
// first, and the header transform runs last over the merged set. The returned
// options drop TransformHeaders so it runs exactly once. It is the shared pure
// step behind ai.Models.applyAuth and the coding ModelRuntime's request
// preparation; credential resolution stays with each layer.
func ApplyResolvedAuth(model *Model, auth ModelAuth, resolutionEnv ProviderEnv, options StreamOptions) (*Model, StreamOptions) {
	apiKey := options.APIKey
	if !options.APIKeySet && apiKey == "" {
		apiKey = auth.APIKey
	}
	requestModel := model
	if auth.BaseURL != "" {
		cloned := *model
		cloned.BaseURL = auth.BaseURL
		requestModel = &cloned
	}
	var sessionHeaders ProviderHeaders
	if session := OpenCodeSessionHeaders(requestModel, options.SessionID); len(session) > 0 {
		sessionHeaders = make(ProviderHeaders, len(session))
		for name, value := range session {
			sessionHeaders[name] = &value
		}
	}
	headers := MergeHeaders(MergeHeaders(sessionHeaders, auth.Headers), options.Headers)
	if options.TransformHeaders != nil {
		if headers == nil {
			headers = ProviderHeaders{}
		}
		headers = options.TransformHeaders(headers)
	}
	var env ProviderEnv
	if resolutionEnv != nil || options.Env != nil {
		env = ProviderEnv{}
		maps.Copy(env, resolutionEnv)
		maps.Copy(env, options.Env)
	}
	requestOptions := options
	requestOptions.APIKey = apiKey
	requestOptions.Headers = headers
	requestOptions.Env = env
	requestOptions.TransformHeaders = nil
	return requestModel, requestOptions
}

// Classify validates, resolves auth, and delegates a classifier request. Setup and
// provider failures are returned as classifier results rather than Go errors.
func (m *Models) Classify(model *Model, classifierContext ClassifierContext, options *ModelsClassifierOptions) *ClassifierResult {
	if options == nil {
		options = &ModelsClassifierOptions{}
	}
	if model == nil {
		return classifierErrorResult(nil, NewModelsError(ErrCodeProvider, "Missing classifier model", nil), &options.ClassifierOptions)
	}
	if model.Type != "classifier" {
		return classifierErrorResult(model, NewModelsError(ErrCodeProvider, fmt.Sprintf("Model %s/%s is not a classifier model", model.Provider, model.ID), nil), &options.ClassifierOptions)
	}
	if len(classifierContext.Images) > 0 && !slices.Contains(model.Input, "image") {
		return classifierErrorResult(model, NewModelsError(ErrCodeProvider, fmt.Sprintf("Model %s/%s does not accept image input", model.Provider, model.ID), nil), &options.ClassifierOptions)
	}
	provider, err := m.requireProvider(model)
	if err != nil {
		return classifierErrorResult(model, err, &options.ClassifierOptions)
	}
	if !provider.SupportsClassification() {
		return classifierErrorResult(model, NewModelsError(ErrCodeProvider, fmt.Sprintf("Provider %s does not support classification", model.Provider), nil), &options.ClassifierOptions)
	}
	requestModel, requestOptions, err := m.applyAuth(model, &ModelsStreamOptions{StreamOptions: options.StreamOptions})
	if err != nil {
		return classifierErrorResult(model, err, &options.ClassifierOptions)
	}
	classifierOptions := options.ClassifierOptions
	classifierOptions.StreamOptions = requestOptions.StreamOptions
	return provider.Classify(requestModel, classifierContext, &classifierOptions)
}

// GenerateImages validates, resolves auth, and delegates an image generation
// request. Setup and provider failures are returned as results rather than Go
// errors (upstream Models.generateImages).
func (m *Models) GenerateImages(model *Model, context ImagesContext, options *ModelsImagesOptions) *AssistantImages {
	var requestOptions ImagesOptions
	if options != nil {
		requestOptions = *options
	}
	requestOptions.Identity = MergeClientIdentity(m.identity, requestOptions.Identity)
	options = &requestOptions
	fail := func(err error) *AssistantImages {
		return ImageErrorResult(model, err, options)
	}
	if model == nil || !IsModelType(model, "image") {
		providerName, modelID := "", ""
		if model != nil {
			providerName, modelID = model.Provider, model.ID
		}
		return fail(NewModelsError(ErrCodeProvider, fmt.Sprintf("Model %s/%s is not an image model", providerName, modelID), nil))
	}
	provider, err := m.requireProvider(model)
	if err != nil {
		return fail(err)
	}
	if !provider.SupportsImageGeneration() {
		return fail(NewModelsError(ErrCodeProvider, fmt.Sprintf("Provider %s does not support image generation", model.Provider), nil))
	}
	resolution, err := m.GetAuthForModel(model, &AuthResolutionOverrides{
		APIKey: options.APIKey, APIKeySet: options.APIKeySet, Env: options.Env, Ctx: options.Ctx,
	})
	if err != nil {
		return fail(err)
	}
	if resolution == nil {
		return fail(NewModelsError(ErrCodeAuth, fmt.Sprintf("Provider is not configured: %s", model.Provider), nil))
	}
	requestModel, requestOptions2 := ApplyResolvedAuth(model, resolution.Auth, resolution.Env, options.StreamOptions)
	requestOptions2.Identity = options.Identity
	resultOptions := *options
	resultOptions.StreamOptions = requestOptions2
	return provider.GenerateImages(requestModel, context, &resultOptions)
}

// Stream normalizes the context, resolves auth, and delegates to the owning
// provider. Setup failures arrive as stream errors.
func (m *Models) Stream(model *Model, context Context, options *ModelsStreamOptions) *AssistantMessageEventStream {
	transcript := NormalizeContext(context)
	if options == nil {
		options = &ModelsStreamOptions{}
	}
	return LazyStreamForRequest(options.Ctx, model, func() (eventSource, error) {
		provider, err := m.requireChatProvider(model)
		if err != nil {
			return nil, err
		}
		requestModel, requestOptions, err := m.applyAuth(model, options)
		if err != nil {
			return nil, err
		}
		return AsEventSource(provider.Stream(requestModel, transcript, &requestOptions.StreamOptions)), nil
	})
}

// Complete streams and awaits the final message.
func (m *Models) Complete(model *Model, context Context, options *ModelsStreamOptions) (*AssistantMessage, error) {
	return m.Stream(model, context, options).Result(bgCtx())
}

// StreamSimple is the SimpleStreamOptions variant of Stream.
func (m *Models) StreamSimple(model *Model, context Context, options *ModelsSimpleStreamOptions) *AssistantMessageEventStream {
	transcript := NormalizeContext(context)
	if options == nil {
		options = &ModelsSimpleStreamOptions{}
	}
	return LazyStreamForRequest(options.Ctx, model, func() (eventSource, error) {
		provider, err := m.requireChatProvider(model)
		if err != nil {
			return nil, err
		}
		merged := &ModelsStreamOptions{StreamOptions: options.StreamOptions}
		requestModel, requestOptions, err := m.applyAuth(model, merged)
		if err != nil {
			return nil, err
		}
		simple := &SimpleStreamOptions{StreamOptions: requestOptions.StreamOptions, ToolChoice: options.ToolChoice, Reasoning: options.Reasoning, ThinkingBudgets: options.ThinkingBudgets}
		return AsEventSource(provider.StreamSimple(requestModel, transcript, simple)), nil
	})
}

// CompleteSimple streams simply and awaits the final message.
func (m *Models) CompleteSimple(model *Model, context Context, options *ModelsSimpleStreamOptions) (*AssistantMessage, error) {
	return m.StreamSimple(model, context, options).Result(bgCtx())
}

// StreamDeferred streams a deferred-response fetch.
func (m *Models) StreamDeferred(model *Model, handle *DeferredHandle, options *ModelsStreamOptions) *AssistantMessageEventStream {
	if options == nil {
		options = &ModelsStreamOptions{}
	}
	return LazyStream(model, func() (eventSource, error) {
		provider, err := m.requireChatProvider(model)
		if err != nil {
			return nil, err
		}
		requestModel, requestOptions, err := m.applyAuth(model, options)
		if err != nil {
			return nil, err
		}
		return AsEventSource(provider.FetchDeferred(requestModel, handle, &requestOptions.StreamOptions)), nil
	})
}

// FetchDeferred awaits a deferred-response fetch.
func (m *Models) FetchDeferred(model *Model, handle *DeferredHandle, options *ModelsStreamOptions) (*AssistantMessage, error) {
	return m.StreamDeferred(model, handle, options).Result(bgCtx())
}

// CancelDeferred cancels a deferred response.
func (m *Models) CancelDeferred(model *Model, handle *DeferredHandle, options *ModelsStreamOptions) error {
	provider, err := m.requireChatProvider(model)
	if err != nil {
		return err
	}
	requestModel, requestOptions, err := m.applyAuth(model, options)
	if err != nil {
		return err
	}
	return provider.CancelDeferred(requestModel, handle, &requestOptions.StreamOptions)
}

// CalculateCost computes usage cost from model rates and mutates
// usage.Cost in place, returning it (upstream calculateCost).
func CalculateCost(model *Model, usage *Usage) UsageCost {
	inputTokens := float64(usage.Input) + float64(usage.CacheRead) + float64(usage.CacheWrite)
	rates := model.Cost.ModelCostRates
	matchedThreshold := int64(-1)
	for _, tier := range model.Cost.Tiers {
		if inputTokens > float64(tier.InputTokensAbove) && tier.InputTokensAbove > matchedThreshold {
			rates = tier.ModelCostRates
			matchedThreshold = tier.InputTokensAbove
		}
	}

	// Anthropic charges 2x base input for 1h cache writes.
	longWrite := int64(0)
	if usage.CacheWrite1h != nil {
		longWrite = *usage.CacheWrite1h
	}
	shortWrite := usage.CacheWrite - longWrite
	usage.Cost.Input = (rates.Input / 1000000) * float64(usage.Input)
	// Image models price image tokens at ImageOutput and the rest of output at
	// Output. Without the provider's split, all output counts as image tokens:
	// the image price never undercharges (models.ts calculateCost, pi v1.7.0).
	imageRate, imageTokens := 0.0, int64(0)
	if model.Cost.ImageOutput != nil {
		imageRate = *model.Cost.ImageOutput
		imageTokens = usage.Output
		if usage.ImageOutput != nil {
			imageTokens = min(usage.Output, *usage.ImageOutput)
		}
	}
	usage.Cost.Output = (rates.Output*float64(usage.Output-imageTokens) + imageRate*float64(imageTokens)) / 1000000
	usage.Cost.CacheRead = (rates.CacheRead / 1000000) * float64(usage.CacheRead)
	usage.Cost.CacheWrite = (rates.CacheWrite*float64(shortWrite) + rates.Input*2*float64(longWrite)) / 1000000
	usage.Cost.Total = usage.Cost.Input + usage.Cost.Output + usage.Cost.CacheRead + usage.Cost.CacheWrite
	// The total is a catalog estimate here; a provider-reported total sets this
	// back to true (pi v1.5.0 models.ts calculateCost).
	estimated := false
	usage.Cost.TotalFromProvider = &estimated
	return usage.Cost
}

var extendedThinkingLevels = []ModelThinkingLevel{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// GetSupportedThinkingLevels returns the thinking levels a model supports.
func GetSupportedThinkingLevels(model *Model) []ModelThinkingLevel {
	if !model.Reasoning {
		return []ModelThinkingLevel{ThinkOff}
	}
	var out []ModelThinkingLevel
	for _, level := range extendedThinkingLevels {
		mapped, has := model.ThinkingLevelMap[level]
		if has && mapped == nil {
			continue // null marks unsupported
		}
		if level == ThinkXHigh || level == ThinkMax {
			if !has {
				continue
			}
		}
		out = append(out, level)
	}
	return out
}

// ClampThinkingLevel clamps a requested level to the model's support.
func ClampThinkingLevel(model *Model, level ModelThinkingLevel) ModelThinkingLevel {
	available := GetSupportedThinkingLevels(model)
	if slices.Contains(available, level) {
		return level
	}
	requestedIndex := slices.Index(extendedThinkingLevels, level)
	if requestedIndex == -1 {
		if len(available) > 0 {
			return available[0]
		}
		return ThinkOff
	}
	for i := requestedIndex; i < len(extendedThinkingLevels); i++ {
		for _, a := range available {
			if a == extendedThinkingLevels[i] {
				return a
			}
		}
	}
	for i := requestedIndex - 1; i >= 0; i-- {
		for _, a := range available {
			if a == extendedThinkingLevels[i] {
				return a
			}
		}
	}
	if len(available) > 0 {
		return available[0]
	}
	return ThinkOff
}

// ModelsAreEqual checks whether two models are equal by comparing both
// their id and provider. Returns false if either is nil.
func ModelsAreEqual(a, b *Model) bool {
	if a == nil || b == nil {
		return false
	}
	return GetModelType(a) == GetModelType(b) && a.ID == b.ID && a.Provider == b.Provider
}

// ApplyProviderModelFilter applies a provider's credential-specific model policy
// (upstream provider.filterModels).
func ApplyProviderModelFilter(provider *Provider, models []*Model, credential *Credential) []*Model {
	if provider == nil || provider.FilterModels == nil {
		return models
	}
	return provider.FilterModels(models, credential)
}
