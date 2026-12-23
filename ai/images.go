package ai

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"sync"
	"time"
)

// Port of image-models.ts: the image-generation counterpart of Models.

//go:embed image_catalog.json
var imageCatalogJSON []byte

// ImagesApi names an image-generation API implementation.
type ImagesApi = string

// KnownImagesApiOpenRouter is OpenRouter's POST /images API.
const KnownImagesApiOpenRouter ImagesApi = "openrouter-images"

// KnownImagesApiOpenRouterChat is OpenRouter's legacy chat-completions image API.
const KnownImagesApiOpenRouterChat ImagesApi = "openrouter-chat-images"

// ImagesStopReason explains why image generation ended.
type ImagesStopReason = string

const (
	ImagesStopStop    ImagesStopReason = "stop"
	ImagesStopError   ImagesStopReason = "error"
	ImagesStopAborted ImagesStopReason = "aborted"
)

// ImagesInputContent is one input block (text or image).
type ImagesInputContent = Content

// ImagesOutputContent is one output block (text or image).
type ImagesOutputContent = Content

// ImagesContext is the generation input.
type ImagesContext struct {
	Input []ImagesInputContent
}

// ImagesModel is the image-generation model shape. Upstream unified image
// models into Model (`ImageModel`), so the port aliases it; image entries
// carry type "image" and output modalities.
type ImagesModel = Model

// ImagesOptions are the image-generation request options.
type ImagesOptions struct {
	StreamOptions
	// Metadata is optional request metadata; providers extract what they use.
	Metadata map[string]any
	// AspectRatio is the desired aspect ratio, e.g. "16:9". Sent to the
	// provider unchanged (pi v1.7.0 ImagesOptions.aspectRatio).
	AspectRatio string
	// Size is the desired resolution, e.g. "2K". Sent unchanged.
	Size string
}

// imagesTextOutput and imagesImageOutput mirror the blocks openrouter-images.ts
// pushes into output: the image block is built as {type, mimeType, data}, not in
// the ImageContent declaration order.
type imagesTextOutput struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type imagesImageOutput struct {
	Type     string `json:"type"`
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

// MarshalJSON emits the upstream AssistantImages member order and includes the
// output blocks (tagged `json:"-"` so the default encoder skips them).
func (a AssistantImages) MarshalJSON() ([]byte, error) {
	node := &orderedJSONFields{values: map[string]json.RawMessage{}}
	set := func(name string, value any) error {
		raw, err := MarshalJSON(value)
		if err != nil {
			return err
		}
		node.set(name, raw)
		return nil
	}
	for _, name := range []string{"api", "provider"} {
		value := any(a.API)
		if name == "provider" {
			value = a.Provider
		}
		if err := set(name, value); err != nil {
			return nil, err
		}
	}
	if err := set("model", a.Model); err != nil {
		return nil, err
	}
	blocks := make([]json.RawMessage, 0, len(a.Output))
	for _, block := range a.Output {
		encoded, err := marshalImagesOutputContent(block)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, encoded)
	}
	encodedBlocks, err := MarshalJSON(blocks)
	if err != nil {
		return nil, err
	}
	node.set("output", encodedBlocks)
	if err := set("stopReason", a.StopReason); err != nil {
		return nil, err
	}
	if a.errorMessageFirst && a.ErrorMessage != nil {
		if err := set("errorMessage", *a.ErrorMessage); err != nil {
			return nil, err
		}
	}
	if err := set("timestamp", a.Timestamp); err != nil {
		return nil, err
	}
	// Upstream assigns these after the literal that creates the result, so they
	// follow stopReason/timestamp in the serialized object.
	if a.ResponseID != nil {
		if err := set("responseId", *a.ResponseID); err != nil {
			return nil, err
		}
	}
	if a.Usage != nil {
		if err := set("usage", a.Usage); err != nil {
			return nil, err
		}
	}
	if !a.errorMessageFirst && a.ErrorMessage != nil {
		if err := set("errorMessage", *a.ErrorMessage); err != nil {
			return nil, err
		}
	}
	return node.marshal()
}

func marshalImagesOutputContent(block Content) (json.RawMessage, error) {
	switch typed := block.(type) {
	case TextContent:
		return MarshalJSON(imagesTextOutput{Type: KindText, Text: typed.Text})
	case *TextContent:
		return MarshalJSON(imagesTextOutput{Type: KindText, Text: typed.Text})
	case ImageContent:
		return MarshalJSON(imagesImageOutput{Type: KindImage, MimeType: typed.MimeType, Data: typed.Data})
	case *ImageContent:
		return MarshalJSON(imagesImageOutput{Type: KindImage, MimeType: typed.MimeType, Data: typed.Data})
	default:
		return marshalContentBlock(block)
	}
}

// AssistantImages is the generation result.
type AssistantImages struct {
	API          ImagesApi             `json:"api"`
	Provider     ProviderId            `json:"provider"`
	Model        string                `json:"model"`
	Output       []ImagesOutputContent `json:"-"`
	ResponseID   *string               `json:"responseId,omitempty"`
	Usage        *Usage                `json:"usage,omitempty"`
	StopReason   ImagesStopReason      `json:"stopReason"`
	ErrorMessage *string               `json:"errorMessage,omitempty"`
	Timestamp    int64                 `json:"timestamp"`

	// errorMessageFirst records which upstream path built the value. A
	// provider's error mutates `output.errorMessage` after the literal that
	// carries stopReason and timestamp (api/openrouter-images.ts), while the
	// wrapper's imageErrorResult builds a fresh literal with errorMessage
	// before timestamp (utils/model-operations.ts), so the two orders differ.
	errorMessageFirst bool
}

// ProviderImages is the uniform image API implementation (upstream
// ProviderImages).
type ProviderImages interface {
	GenerateImages(model *ImagesModel, context ImagesContext, options *ImagesOptions) *AssistantImages
}

type imagesRefreshAttempt struct {
	done sync.WaitGroup
	err  error
}

// ImagesProvider is one image-generation provider (upstream ImagesProvider).
type ImagesProvider struct {
	ID   string
	Name string
	Auth ProviderAuth

	mu        sync.Mutex
	models    []*ImagesModel
	inflight  *imagesRefreshAttempt
	refreshFn func() ([]*ImagesModel, error)
	generate  ProviderImages
	apis      map[string]ProviderImages
}

// ImageProviderOptions configure CreateImagesProvider.
type ImageProviderOptions struct {
	ID   string
	Name string
	Auth ProviderAuth
	// Models is the initial model list (empty for purely dynamic providers).
	Models []*ImagesModel
	// RefreshModels fetches the current list for dynamic providers. Concurrent
	// calls share one in-flight fetch.
	RefreshModels func() ([]*ImagesModel, error)
	// API is one implementation for all models; ByAPI dispatches on model.api
	// for mixed-API providers.
	API   ProviderImages
	ByAPI map[string]ProviderImages
}

// CreateImagesProvider builds an image provider from parts (upstream
// createImagesProvider).
func CreateImagesProvider(options ImageProviderOptions) *ImagesProvider {
	name := options.Name
	if name == "" {
		name = options.ID
	}
	return &ImagesProvider{
		ID:        options.ID,
		Name:      name,
		Auth:      options.Auth,
		models:    options.Models,
		refreshFn: options.RefreshModels,
		generate:  options.API,
		apis:      options.ByAPI,
	}
}

// GetModels returns the current known models.
func (p *ImagesProvider) GetModels() []*ImagesModel {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.models
}

// RefreshModels fetches and stores the current model list; concurrent calls
// share one in-flight fetch (upstream's inflightRefresh promise).
func (p *ImagesProvider) RefreshModels() error {
	p.mu.Lock()
	if p.refreshFn == nil {
		p.mu.Unlock()
		return nil
	}
	if p.inflight != nil {
		wait := p.inflight
		p.mu.Unlock()
		wait.done.Wait()
		return wait.err
	}
	inflight := &imagesRefreshAttempt{}
	inflight.done.Add(1)
	p.inflight = inflight
	refresh := p.refreshFn
	p.mu.Unlock()

	models, err := refresh()
	p.mu.Lock()
	if err == nil {
		p.models = models
	}
	inflight.err = err
	p.inflight = nil
	p.mu.Unlock()
	inflight.done.Done()
	return err
}

// GenerateImages delegates to the API implementation, or to the per-API map
// entry matching model.api.
func (p *ImagesProvider) GenerateImages(model *ImagesModel, context ImagesContext, options *ImagesOptions) *AssistantImages {
	if p.generate != nil {
		return p.generate.GenerateImages(model, context, options)
	}
	if len(p.apis) > 0 {
		implementation := p.apis[model.API]
		if implementation == nil {
			return imagesError(model, fmt.Sprintf("Provider %s has no image generation implementation for \"%s\"", p.ID, model.API), options)
		}
		return implementation.GenerateImages(model, context, options)
	}
	return imagesError(model, fmt.Sprintf("Provider %s does not support image generation", model.Provider), options)
}

// ImageErrorResult wraps err in the canonical image failure result (upstream
// model-operations.ts imageErrorResult).
func ImageErrorResult(model *Model, err error, options *ImagesOptions) *AssistantImages {
	if model == nil {
		model = &Model{}
	}
	return imagesError(model, err.Error(), options)
}

type registeredImagesAPIProvider struct {
	implementation ProviderImages
	sourceID       string
}

var (
	imagesAPIRegistryMu sync.RWMutex
	imagesAPIRegistry   = map[ImagesApi]registeredImagesAPIProvider{}
)

type funcImages struct {
	api   ImagesApi
	inner ProviderImages
}

func (i funcImages) GenerateImages(model *ImagesModel, context ImagesContext, options *ImagesOptions) *AssistantImages {
	if model == nil || model.API != i.api {
		actual := ""
		if model != nil {
			actual = model.API
		}
		return imagesError(model, fmt.Sprintf("Mismatched api: %s expected %s", actual, i.api), options)
	}
	return i.inner.GenerateImages(model, context, options)
}

// RegisterImagesAPIProvider registers an image API implementation (upstream
// images-api-registry.ts registerImagesApiProvider).
func RegisterImagesAPIProvider(api ImagesApi, implementation ProviderImages, sourceID string) {
	if implementation == nil {
		return
	}
	imagesAPIRegistryMu.Lock()
	imagesAPIRegistry[api] = registeredImagesAPIProvider{
		implementation: funcImages{api: api, inner: implementation}, sourceID: sourceID,
	}
	imagesAPIRegistryMu.Unlock()
}

// GetImagesAPIProvider returns the registered implementation for an api.
func GetImagesAPIProvider(api ImagesApi) ProviderImages {
	imagesAPIRegistryMu.RLock()
	defer imagesAPIRegistryMu.RUnlock()
	entry, ok := imagesAPIRegistry[api]
	if !ok {
		return nil
	}
	return entry.implementation
}

// UnregisterImagesAPIProviders removes every implementation registered with a
// source id.
func UnregisterImagesAPIProviders(sourceID string) {
	imagesAPIRegistryMu.Lock()
	for api, entry := range imagesAPIRegistry {
		if entry.sourceID == sourceID {
			delete(imagesAPIRegistry, api)
		}
	}
	imagesAPIRegistryMu.Unlock()
}

// RegisterBuiltInImagesAPIProviders installs the ported built-in image APIs.
// pi-image is unported (codemode is out of scope).
func RegisterBuiltInImagesAPIProviders() {
	builtins := map[ImagesApi]ProviderImages{
		KnownImagesApiOpenRouter:     OpenRouterImages{},
		KnownImagesApiOpenRouterChat: OpenRouterChatImages{},
	}
	imagesAPIRegistryMu.Lock()
	for api, implementation := range builtins {
		if _, exists := imagesAPIRegistry[api]; exists {
			continue
		}
		imagesAPIRegistry[api] = registeredImagesAPIProvider{
			implementation: funcImages{api: api, inner: implementation},
		}
	}
	imagesAPIRegistryMu.Unlock()
}

func init() { RegisterBuiltInImagesAPIProviders() }

// ImagesModels is the runtime collection of image providers (upstream
// ImagesModels).
type ImagesModels struct {
	mu          sync.Mutex
	providers   map[string]*ImagesProvider
	credentials CredentialStore
	authContext AuthContext
	identity    *ClientIdentity
}

// CreateImagesModels builds an empty image-model registry.
func CreateImagesModels(options *CreateModelsOptions) *ImagesModels {
	credentials := CredentialStore(NewInMemoryCredentialStore())
	authContext := AuthContext(DefaultAuthContext{})
	var identity *ClientIdentity
	if options != nil {
		identity = options.Identity
		if options.Credentials != nil {
			credentials = options.Credentials
		}
		if options.AuthContext != nil {
			authContext = options.AuthContext
		}
	}
	return &ImagesModels{providers: map[string]*ImagesProvider{}, credentials: credentials, authContext: authContext, identity: identity}
}

// SetProvider upserts a provider by id.
func (m *ImagesModels) SetProvider(provider *ImagesProvider) {
	m.mu.Lock()
	m.providers[provider.ID] = provider
	m.mu.Unlock()
}

// DeleteProvider removes a provider by id.
func (m *ImagesModels) DeleteProvider(id string) {
	m.mu.Lock()
	delete(m.providers, id)
	m.mu.Unlock()
}

// ClearProviders removes every provider.
func (m *ImagesModels) ClearProviders() {
	m.mu.Lock()
	m.providers = map[string]*ImagesProvider{}
	m.mu.Unlock()
}

// GetProviders lists the registered providers, sorted by id like the chat
// registry (D483). A Go map has no insertion order, and the reference's
// registration order is not recoverable from one.
func (m *ImagesModels) GetProviders() []*ImagesProvider {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*ImagesProvider, 0, len(m.providers))
	for _, provider := range m.providers {
		out = append(out, provider)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// GetProvider returns one provider by id.
func (m *ImagesModels) GetProvider(id string) *ImagesProvider {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.providers[id]
}

// GetModels lists last-known models, best-effort.
func (m *ImagesModels) GetModels(provider string) []*ImagesModel {
	if provider != "" {
		entry := m.GetProvider(provider)
		if entry == nil {
			return nil
		}
		return entry.GetModels()
	}
	var models []*ImagesModel
	for _, entry := range m.GetProviders() {
		models = append(models, entry.GetModels()...)
	}
	return models
}

// GetModel looks one model up by provider and id.
func (m *ImagesModels) GetModel(provider, id string) *ImagesModel {
	for _, model := range m.GetModels(provider) {
		if model.ID == id {
			return model
		}
	}
	return nil
}

// Refresh re-fetches dynamic providers; with an id, failures surface as a
// ModelsError ("model_source"), otherwise refresh is best-effort.
func (m *ImagesModels) Refresh(provider string) error {
	if provider != "" {
		entry := m.GetProvider(provider)
		if entry == nil || entry.refreshFn == nil {
			return nil
		}
		if err := entry.RefreshModels(); err != nil {
			var modelsErr *ModelsError
			if asModelsError(err, &modelsErr) {
				return err
			}
			return NewModelsError("model_source", "Model refresh failed for "+provider, err)
		}
		return nil
	}
	providers := m.GetProviders()
	var wait sync.WaitGroup
	for _, entry := range providers {
		if entry.refreshFn == nil {
			continue
		}
		wait.Add(1)
		go func(entry *ImagesProvider) {
			defer wait.Done()
			_ = entry.RefreshModels()
		}(entry)
	}
	wait.Wait()
	return nil
}

// GetAuth resolves auth for a provider id (upstream ImagesModels.getAuth).
func (m *ImagesModels) GetAuth(providerID string, overrides *AuthResolutionOverrides) (*AuthResult, error) {
	provider := m.GetProvider(providerID)
	if provider == nil {
		return nil, nil
	}
	return ResolveProviderAuth(providerID, provider.Auth, m.credentials, m.authContext, overrides)
}

// GenerateImages resolves auth and generates, never failing: errors come back
// as a result with StopReason "error" (upstream ImagesModels.generateImages).
func (m *ImagesModels) GenerateImages(model *ImagesModel, context ImagesContext, options *ImagesOptions) *AssistantImages {
	var requestOptions ImagesOptions
	if options != nil {
		requestOptions = *options
	}
	requestOptions.Identity = MergeClientIdentity(m.identity, requestOptions.Identity)
	options = &requestOptions
	provider := m.GetProvider(model.Provider)
	if provider == nil {
		return imagesError(model, fmt.Sprintf("Unknown provider: %s", model.Provider), options)
	}
	if provider.generate == nil && len(provider.apis) == 0 {
		return imagesError(model, fmt.Sprintf("Provider %s does not support image generation", model.Provider), options)
	}
	resolution, err := m.GetAuth(model.Provider, &AuthResolutionOverrides{
		APIKey: options.APIKey, APIKeySet: options.APIKeySet, Env: options.Env, Ctx: options.Ctx,
	})
	if err != nil {
		return imagesError(model, err.Error(), options)
	}
	if resolution == nil {
		return provider.GenerateImages(model, context, options)
	}
	auth := resolution.Auth
	if len(model.Headers) > 0 {
		clonedResult := *resolution
		clonedAuth := auth
		clonedAuth.Headers = MergeHeaders(auth.Headers, headersOf(model.Headers))
		clonedResult.Auth = clonedAuth
		resolution = &clonedResult
		auth = clonedAuth
	}
	requestModel := model
	if auth.BaseURL != "" {
		cloned := *model
		cloned.BaseURL = auth.BaseURL
		requestModel = &cloned
	}
	// Explicit request options win per field; headers/env merge per key.
	apiKey := options.APIKey
	if !options.APIKeySet && apiKey == "" {
		apiKey = auth.APIKey
	}
	var sessionHeaders ProviderHeaders
	if session := OpenCodeSessionHeaders(&Model{Provider: requestModel.Provider, BaseURL: requestModel.BaseURL}, options.SessionID); len(session) > 0 {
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
	env := aiMergeProviderEnv(resolution.Env, options.Env)
	merged := *options
	merged.APIKey = apiKey
	merged.Headers = headers
	merged.Env = env
	merged.TransformHeaders = nil
	return provider.GenerateImages(requestModel, context, &merged)
}

func imagesError(model *ImagesModel, message string, options *ImagesOptions) *AssistantImages {
	stopReason := ImagesStopError
	if options != nil && options.Ctx != nil && options.Ctx.Err() != nil {
		stopReason = ImagesStopAborted
	}
	return &AssistantImages{
		API: model.API, Provider: model.Provider, Model: model.ID,
		Output: []ImagesOutputContent{}, StopReason: stopReason,
		ErrorMessage: &message, Timestamp: time.Now().UnixMilli(),
		errorMessageFirst: true,
	}
}

func aiMergeProviderEnv(base, overrides ProviderEnv) ProviderEnv {
	if len(base) == 0 && len(overrides) == 0 {
		return nil
	}
	merged := ProviderEnv{}
	maps.Copy(merged, base)
	maps.Copy(merged, overrides)
	return merged
}

// imageCatalog is the generated image model catalogue.
var imageCatalog = struct {
	once   sync.Once
	models map[string]map[string]*ImagesModel
	err    error
}{}

func loadImageCatalog() {
	imageCatalog.once.Do(func() {
		var payload struct {
			Providers map[string]map[string]json.RawMessage `json:"providers"`
		}
		if err := json.Unmarshal(imageCatalogJSON, &payload); err != nil {
			imageCatalog.err = err
			return
		}
		models := map[string]map[string]*ImagesModel{}
		for provider, entries := range payload.Providers {
			models[provider] = map[string]*ImagesModel{}
			for id, raw := range entries {
				model, err := decodeImagesModel(raw)
				if err != nil {
					imageCatalog.err = err
					return
				}
				models[provider][id] = model
			}
		}
		imageCatalog.models = models
	})
}

// decodeImagesModel decodes one catalogue entry. The reference spreads a parsed
// JSON object into its model, so a member of the wrong type is carried along and
// only its own reader fails; the port decoded into a typed struct and failed the
// whole entry, and loadImageCatalog then dropped the entire catalogue. Keep the
// members that fit and skip the rest, the way dropUndecodableModelMembers does
// for the chat catalogue.
func decodeImagesModel(raw json.RawMessage) (*ImagesModel, error) {
	var model ImagesModel
	if err := json.Unmarshal(raw, &model); err == nil {
		return &model, nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil || members == nil {
		return nil, fmt.Errorf("image catalogue entry is not an object: %w", err)
	}
	model = ImagesModel{}
	for name, member := range members {
		wrapped, err := MarshalJSON(map[string]json.RawMessage{name: member})
		if err != nil {
			continue
		}
		var hold ImagesModel
		if json.Unmarshal(wrapped, &hold) != nil {
			continue
		}
		mergeImagesModelMember(&model, &hold, name)
	}
	return &model, nil
}

// mergeImagesModelMember copies the one member that decoded.
func mergeImagesModelMember(dst, src *ImagesModel, name string) {
	switch name {
	case "id":
		dst.ID = src.ID
	case "name":
		dst.Name = src.Name
	case "api":
		dst.API = src.API
	case "provider":
		dst.Provider = src.Provider
	case "baseUrl":
		dst.BaseURL = src.BaseURL
	case "type":
		dst.Type = src.Type
	case "input":
		dst.Input = src.Input
	case "output":
		dst.Output = src.Output
	case "inputLimits":
		dst.InputLimits = src.InputLimits
	case "cost":
		dst.Cost = src.Cost
	case "headers":
		dst.Headers = src.Headers
	}
}

// GetBuiltinImageModels returns the generated image models for a provider.
func GetBuiltinImageModels(provider string) []*ImagesModel {
	loadImageCatalog()
	entries := imageCatalog.models[provider]
	if len(entries) == 0 {
		return nil
	}
	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sortStrings(ids)
	out := make([]*ImagesModel, 0, len(ids))
	for _, id := range ids {
		out = append(out, entries[id])
	}
	return out
}

// GetBuiltinImageModel looks one generated image model up.
func GetBuiltinImageModel(provider, id string) *ImagesModel {
	for _, model := range GetBuiltinImageModels(provider) {
		if model.ID == id {
			return model
		}
	}
	return nil
}

// GetBuiltinImageProviders lists the providers present in the image catalog.
func GetBuiltinImageProviders() []string {
	loadImageCatalog()
	providers := make([]string, 0, len(imageCatalog.models))
	for provider := range imageCatalog.models {
		providers = append(providers, provider)
	}
	sortStrings(providers)
	return providers
}

// ImageCatalogError reports a catalogue decode failure.
func ImageCatalogError() error {
	loadImageCatalog()
	return imageCatalog.err
}
