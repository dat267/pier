package coding

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/boundedio"
)

// Port of core/remote-catalog-provider.ts: a persisted pi.dev catalog overlay
// on top of a static built-in provider.

// DefaultCatalogBaseURL is the default catalog host.
const DefaultCatalogBaseURL = "https://pi.dev"

// RemoteCatalogAttemptTimeoutMS bounds each catalog request attempt.
const RemoteCatalogAttemptTimeoutMS int64 = 4_000

// RemoteCatalogRefreshIntervalMS is how long a stored catalog stays fresh.
const RemoteCatalogRefreshIntervalMS int64 = 4 * 60 * 60 * 1000

const remoteCatalogModelTypes = "chat,image,classifier"

// remoteCatalogBodyLimit bounds the catalog document before it is parsed. The
// reference hands whatever the server sent to response.json(), so a compromised
// or misconfigured pi.dev could exhaust process memory (D341).
const remoteCatalogBodyLimit = 16 << 20

// mergeCatalogModels merges dynamic models over a baseline by model type and id.
// The lookup is one map pass: upstream mergeModels ran a findIndex per remote
// model, quadratic in catalog size (c34f2d6ad). Insertion order is preserved,
// so a replacement lands at its first position and new ids append, matching the
// upstream Map's values() order.
func mergeCatalogModels(baseline, dynamic []*ai.Model) []*ai.Model {
	key := func(model *ai.Model) string {
		modelType := cmp.Or(model.Type, "chat")
		return modelType + "\x00" + model.ID
	}
	index := make(map[string]int, len(baseline)+len(dynamic))
	merged := make([]*ai.Model, 0, len(baseline)+len(dynamic))
	for _, model := range baseline {
		modelKey := key(model)
		if at, ok := index[modelKey]; ok {
			merged[at] = model
			continue
		}
		index[modelKey] = len(merged)
		merged = append(merged, model)
	}
	for _, model := range dynamic {
		modelKey := key(model)
		if at, ok := index[modelKey]; ok {
			merged[at] = model
			continue
		}
		index[modelKey] = len(merged)
		merged = append(merged, model)
	}
	return merged
}

// ParseRemoteCatalog parses a catalog payload: a bare array, an object with a
// models array, or an object whose values are models. Pass json.RawMessage to
// retain source property order; Go maps have no insertion order.
func ParseRemoteCatalog(providerID string, value any) ([]*ai.Model, error) {
	// Canonicalization retains string-key insertion order, resolves duplicate
	// keys and sorts array-index keys like JSON.parse/Object.values upstream.
	raw, err := ai.MarshalJSON(value)
	if err != nil {
		return nil, err
	}
	var entries []json.RawMessage
	switch raw[0] {
	case '[':
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, err
		}
	case '{':
		keys, values, err := readJSONObjectOrdered(raw)
		if err != nil {
			return nil, err
		}
		if models := values["models"]; len(models) > 0 && models[0] == '[' {
			if err := json.Unmarshal(models, &entries); err != nil {
				return nil, err
			}
		} else {
			for _, key := range keys {
				entries = append(entries, values[key])
			}
		}
	default:
		return nil, fmt.Errorf("Invalid model catalog for provider \"%s\"", providerID)
	}
	var models []*ai.Model
	for _, entry := range entries {
		if !isJSONObject(entry) {
			continue
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(entry, &object); err != nil {
			continue
		}
		if _, hasID := object["id"]; !hasID {
			continue
		}
		if rawType, present := object["type"]; present {
			var modelType string
			if json.Unmarshal(rawType, &modelType) != nil || (modelType != "chat" && modelType != "image" && modelType != "classifier") {
				continue
			}
		}
		var model ai.Model
		if err := json.Unmarshal(entry, &model); err != nil {
			// The reference spreads the entry into its model object
			// (`{ ...model, provider }`), so a field of the wrong type is kept
			// as-is and degrades quietly downstream (a string contextWindow
			// compares false against a number and the model simply shows no
			// context size). Dropping the whole model removed it from the picker
			// instead, so retry without the members the port's typed fields
			// cannot hold.
			tolerant, ok := dropUndecodableModelMembers(entry)
			if !ok {
				continue
			}
			if err := json.Unmarshal(tolerant, &model); err != nil {
				continue
			}
		}
		model.Provider = providerID
		models = append(models, &model)
	}
	return models, nil
}

// dropUndecodableModelMembers removes the model members whose values the typed
// Model cannot hold, so the rest of the entry still decodes. Each type error
// names the offending member, so several wrong-typed members are dropped one
// after another without discarding a good member. A member is dropped only
// when doing so shortens the failure, so a good member is never discarded for
// a bad one elsewhere. It reports false when nothing can be salvaged.
func dropUndecodableModelMembers(entry json.RawMessage) (json.RawMessage, bool) {
	keys, values, err := readJSONObjectOrdered(entry)
	if err != nil {
		return nil, false
	}
	kept := append([]string{}, keys...)
	decodeError := func(keys []string) error {
		var probe ai.Model
		return json.Unmarshal(marshalOrderedObject(keys, values), &probe)
	}
	for {
		err := decodeError(kept)
		if err == nil {
			break
		}
		var typeError *json.UnmarshalTypeError
		field := ""
		if errors.As(err, &typeError) {
			field = typeError.Field
			if dot := strings.IndexByte(field, '.'); dot >= 0 {
				field = field[:dot]
			}
		}
		index := slices.Index(kept, field)
		if index < 0 {
			// A decoder error that does not name a present member: try dropping
			// one member that makes the whole entry decode.
			dropped := false
			for candidate := range slices.Backward(kept) {
				without := append(append([]string{}, kept[:candidate]...), kept[candidate+1:]...)
				if len(without) == 0 {
					continue
				}
				if decodeError(without) == nil {
					kept = without
					dropped = true
					break
				}
			}
			if !dropped {
				return nil, false
			}
			break
		}
		kept = slices.Delete(kept, index, index+1)
		if len(kept) == 0 {
			return nil, false
		}
	}
	if len(kept) == len(keys) {
		return nil, false
	}
	return marshalOrderedObject(kept, values), true
}

// remoteCatalogModels decides which stored models are usable: a stored overlay
// only applies when it is newer than the local generated catalog.
func remoteCatalogModels(entry *ai.ModelsStoreEntry, localGeneratedAt int64, hasLocalGeneratedAt bool) []*ai.Model {
	if entry == nil {
		return nil
	}
	if hasLocalGeneratedAt && (entry.LastModified == nil || *entry.LastModified <= localGeneratedAt) {
		return nil
	}
	return entry.Models
}

// RemoteCatalogFetcher performs the catalog HTTP request (the shared
// management-HTTP helper; swappable in tests).
type RemoteCatalogFetcher func(ctx context.Context, request *http.Request) (*http.Response, error)

// remoteCatalogURL mirrors requestCatalog's absolute path and encodeURIComponent
// provider ID, discarding any base pathname, query and fragment.
func remoteCatalogURL(catalogBaseURL, providerID string) (string, error) {
	base, err := url.Parse(catalogBaseURL)
	if err != nil {
		return "", err
	}
	encodedID := strings.NewReplacer(
		"+", "%20", "%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*",
	).Replace(url.QueryEscape(providerID))
	endpoint, err := base.Parse("/api/models/providers/" + encodedID)
	if err != nil {
		return "", err
	}
	return endpoint.String(), nil
}

// newRemoteCatalogRequest builds the catalog GET for one provider: the
// ?types= model types, JSON accept, the pi user agent, and if-none-match when
// validator is set (the request half of upstream requestCatalog).
func newRemoteCatalogRequest(ctx context.Context, catalogBaseURL, providerID, validator string) (*http.Request, error) {
	endpoint, err := remoteCatalogURL(catalogBaseURL, providerID)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("accept", "application/json")
	// pi.dev selects the catalog shard by the pi version in this header and
	// returns 404 below its published minimum. The port's own Version is not a
	// pi release, so identify as the pinned upstream pi version (D865).
	request.Header.Set("User-Agent", PiUserAgent(ai.AIVersion))
	query := request.URL.Query()
	query.Set("types", remoteCatalogModelTypes)
	request.URL.RawQuery = query.Encode()
	if validator != "" {
		request.Header.Set("if-none-match", validator)
	}
	return request, nil
}

// WithRemoteCatalog adds a persisted pi.dev catalog overlay to a static
// built-in provider. The overlay only applies when the stored catalog is newer
// than the locally generated one; refreshes revalidate with the stored etag and
// keep the cached body on transient failures.
func WithRemoteCatalog(provider *ai.Provider, catalogBaseURL string, localGeneratedAt int64, hasLocalGeneratedAt bool, fetch RemoteCatalogFetcher) *ai.Provider {
	if catalogBaseURL == "" {
		catalogBaseURL = DefaultCatalogBaseURL
	}
	if fetch == nil {
		attemptTimeout := RemoteCatalogAttemptTimeoutMS
		fetch = func(ctx context.Context, request *http.Request) (*http.Response, error) {
			return FetchWithRetry(ctx, request, http.DefaultClient, FetchRetryOptions{
				AttemptTimeoutMS: &attemptTimeout,
			})
		}
	}
	var modelsMu sync.Mutex
	dynamicModels := []*ai.Model{}
	setDynamicModels := func(models []*ai.Model) {
		modelsMu.Lock()
		dynamicModels = models
		modelsMu.Unlock()
	}

	streams := funcStreams{
		stream: func(model *ai.Model, context ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
			return provider.Stream(model, context, options)
		},
		streamSimple: func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return provider.StreamSimple(model, context, options)
		},
	}
	var implementation ai.ProviderStreams = streams
	if provider.HasDeferred() {
		implementation = funcStreamsWithDeferred{funcStreams: streams, base: provider}
	}

	wrapped := ai.CreateProvider(ai.CreateProviderOptions{
		ID:      provider.ID,
		Name:    provider.Name,
		BaseURL: provider.BaseURL,
		Headers: provider.Headers,
		Auth:    provider.Auth,
		// pi.dev serves the catalog, so a stale provider login must not block or
		// fail its refresh (pi v1.5.2 b4afdddf core/remote-catalog-provider.ts
		// refreshModelsAuth: "configured").
		RefreshModelsAuth: "configured",
		// withRemoteCatalog forwards the base provider's default recommendation
		// (pi v1.11.0 1b602e5b5).
		GetDefaultModelID: provider.GetDefaultModelID,
		// The baseline is the built-in catalog; the persisted pi.dev overlay
		// merges over it by model id.
		ModelsGetter: func() []*ai.Model {
			modelsMu.Lock()
			models := dynamicModels
			modelsMu.Unlock()
			return mergeCatalogModels(provider.GetAllModels(), models)
		},
		Single:                implementation,
		Classifiers:           provider.GetClassifierImplementations(),
		Images:                provider.GetImageImplementations(),
		EnableClassification:  provider.SupportsClassification(),
		EnableImageGeneration: provider.SupportsImageGeneration(),
	})
	wrapped.ChatApis = slices.Clone(provider.ChatApis)
	wrapped.ImageApis = slices.Clone(provider.ImageApis)
	wrapped.ClassifierApis = slices.Clone(provider.ClassifierApis)
	wrapped.FilterModels = provider.FilterModels
	wrapped.FilterAllModels = provider.FilterAllModels

	wrapped.RefreshModels = func(refresh *ai.RefreshModelsContext) error {
		stored := refresh.Stored
		restored := remoteCatalogModels(stored, localGeneratedAt, hasLocalGeneratedAt)
		var kept []*ai.Model
		for _, model := range restored {
			if model.Provider == provider.ID {
				kept = append(kept, model)
			}
		}
		published := refresh.Publish(ai.ModelsPublication{
			Update: func() { setDynamicModels(kept) },
		})
		if !published {
			return nil
		}
		// Upstream receives a required AbortSignal; a Go caller may omit Ctx, so
		// resolve the background fallback before the first nil-sensitive check.
		ctx := refresh.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		if !refresh.AllowNetwork || ctx.Err() != nil {
			return nil
		}
		force := refresh.Force != nil && *refresh.Force
		now := time.Now().UnixMilli()
		// D329: compare against the freshness cutoff; subtracting a persisted
		// int64 timestamp from now can overflow and make stale data appear fresh.
		if !force && stored != nil && stored.CheckedAt != nil && stored.LastModified != nil &&
			*stored.CheckedAt > now-RemoteCatalogRefreshIntervalMS {
			return nil
		}

		// Only revalidate when a cached body backs the validator, so a 304 can
		// never leave the overlay empty.
		validator := ""
		if stored != nil && len(stored.Models) > 0 && stored.Etag != nil {
			validator = *stored.Etag
		}
		request, err := newRemoteCatalogRequest(ctx, catalogBaseURL, provider.ID, validator)
		if err != nil {
			return err
		}
		response, err := fetch(ctx, request)
		if err != nil {
			return err
		}
		defer func() { _ = response.Body.Close() }()
		if ctx.Err() != nil {
			return nil
		}
		checkedAt := time.Now().UnixMilli()

		// Unchanged: the stored overlay is already live, so only the freshness
		// window moves.
		if response.StatusCode == http.StatusNotModified && stored != nil {
			refresh.Publish(ai.ModelsPublication{Persist: storedWithCheckedAt(stored, checkedAt)})
			return nil
		}
		if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusNotImplemented {
			refresh.Publish(ai.ModelsPublication{Persist: storedWithoutOverlay(stored, checkedAt)})
			return nil
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			// Transient failure: the cached body and its validator stay valid, so
			// keep the etag and let the next refresh revalidate instead of
			// downloading the catalog.
			refresh.Publish(ai.ModelsPublication{Persist: storedWithCheckedAt(stored, checkedAt)})
			return fmt.Errorf("Model catalog request failed for %s: %d", provider.ID, response.StatusCode)
		}
		raw, err := boundedio.ReadAll(response.Body, remoteCatalogBodyLimit)
		if err != nil {
			return err
		}
		refreshed, err := ParseRemoteCatalog(provider.ID, json.RawMessage(raw))
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		lastModified := int64(0)
		if parsed, err := http.ParseTime(response.Header.Get("last-modified")); err == nil {
			lastModified = parsed.UnixMilli()
		}
		entry := &ai.ModelsStoreEntry{Models: refreshed, CheckedAt: &checkedAt, LastModified: &lastModified}
		if etag := response.Header.Get("etag"); etag != "" {
			entry.Etag = &etag
		}
		publishedModels := remoteCatalogModels(entry, localGeneratedAt, hasLocalGeneratedAt)
		refresh.Publish(ai.ModelsPublication{
			Persist: entry,
			Update:  func() { setDynamicModels(publishedModels) },
		})
		return nil
	}
	return wrapped
}

// CatalogPersonalizer applies credential-specific availability and metadata to a catalog.
type CatalogPersonalizer func(catalog []*ai.Model, refresh *ai.RefreshModelsContext) ([]*ai.Model, error)

// migrateOpenRouterChatImageAPI rewrites a saved pre-1.8 OpenRouter image list
// from openrouter-images to openrouter-chat-images, leaving the list alone
// when an entry already uses the new API (remote-catalog-provider.ts).
func migrateOpenRouterChatImageAPI(models []*ai.Model) []*ai.Model {
	hasOld, hasNew := false, false
	for _, model := range models {
		switch model.API {
		case "openrouter-images":
			hasOld = true
		case "openrouter-chat-images":
			hasNew = true
		}
	}
	if !hasOld || hasNew {
		return models
	}
	migrated := make([]*ai.Model, len(models))
	for index, model := range models {
		if model.API != "openrouter-images" {
			migrated[index] = model
			continue
		}
		copied := *model
		copied.API = "openrouter-chat-images"
		migrated[index] = &copied
	}
	return migrated
}

// WithPersonalizedCatalog replaces a provider catalog with a credential-specific list. The stored
// list is the personalized catalog, so it remains available offline. The optional pi.dev overlay
// is merged before personalization; unlike WithRemoteCatalog, this wrapper does not reuse its ETag
// or refresh interval because the user model list may change with the key.
func WithPersonalizedCatalog(
	provider *ai.Provider,
	personalize CatalogPersonalizer,
	catalogBaseURL string,
	localGeneratedAt int64,
	hasLocalGeneratedAt bool,
	fetch RemoteCatalogFetcher,
) *ai.Provider {
	if catalogBaseURL == "" {
		catalogBaseURL = DefaultCatalogBaseURL
	}
	if fetch == nil {
		attemptTimeout := RemoteCatalogAttemptTimeoutMS
		fetch = func(ctx context.Context, request *http.Request) (*http.Response, error) {
			return FetchWithRetry(ctx, request, http.DefaultClient, FetchRetryOptions{AttemptTimeoutMS: &attemptTimeout})
		}
	}
	var modelsMu sync.Mutex
	personalModels := []*ai.Model{}
	setPersonalModels := func(models []*ai.Model) {
		modelsMu.Lock()
		personalModels = models
		modelsMu.Unlock()
	}
	getModels := func() []*ai.Model {
		modelsMu.Lock()
		models := personalModels
		modelsMu.Unlock()
		if len(models) > 0 {
			return models
		}
		return provider.GetAllModels()
	}
	streams := funcStreams{
		stream: func(model *ai.Model, transcript ai.TranscriptContext, options *ai.StreamOptions) *ai.AssistantMessageEventStream {
			return provider.Stream(model, transcript, options)
		},
		streamSimple: func(model *ai.Model, transcript ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return provider.StreamSimple(model, transcript, options)
		},
	}
	var implementation ai.ProviderStreams = streams
	if provider.HasDeferred() {
		implementation = funcStreamsWithDeferred{funcStreams: streams, base: provider}
	}
	wrapped := ai.CreateProvider(ai.CreateProviderOptions{
		ID: provider.ID, Name: provider.Name, BaseURL: provider.BaseURL, Headers: provider.Headers,
		Auth: provider.Auth, ModelsGetter: getModels, Single: implementation,
		Classifiers:           provider.GetClassifierImplementations(),
		Images:                provider.GetImageImplementations(),
		EnableClassification:  provider.SupportsClassification(),
		EnableImageGeneration: provider.SupportsImageGeneration(),
		// Upstream spreads the provider object, preserving its refresh auth mode
		// and default recommendation (pi v1.11.0 1b602e5b5).
		RefreshModelsAuth: provider.RefreshModelsAuth,
		GetDefaultModelID: provider.GetDefaultModelID,
	})
	wrapped.ChatApis = slices.Clone(provider.ChatApis)
	wrapped.ImageApis = slices.Clone(provider.ImageApis)
	wrapped.ClassifierApis = slices.Clone(provider.ClassifierApis)
	wrapped.FilterModels = provider.FilterModels
	wrapped.FilterAllModels = provider.FilterAllModels
	wrapped.RefreshModels = func(refresh *ai.RefreshModelsContext) error {
		var stored []*ai.Model
		if refresh.Stored != nil {
			for _, model := range refresh.Stored.Models {
				if model.Provider == provider.ID {
					stored = append(stored, model)
				}
			}
			stored = migrateOpenRouterChatImageAPI(stored)
		}
		if !refresh.Publish(ai.ModelsPublication{Update: func() { setPersonalModels(stored) }}) {
			return nil
		}
		ctx := refresh.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		if !refresh.AllowNetwork || ctx.Err() != nil {
			return nil
		}
		request, err := newRemoteCatalogRequest(ctx, catalogBaseURL, provider.ID, "")
		if err != nil {
			return err
		}
		response, err := fetch(ctx, request)
		if err != nil {
			return err
		}
		defer func() { _ = response.Body.Close() }()
		if ctx.Err() != nil {
			return nil
		}
		var remote []*ai.Model
		if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusNotImplemented {
			if response.StatusCode < 200 || response.StatusCode >= 300 {
				return fmt.Errorf("Model catalog request failed for %s: %d", provider.ID, response.StatusCode)
			}
			raw, err := boundedio.ReadAll(response.Body, remoteCatalogBodyLimit)
			if err != nil {
				return err
			}
			parsed, err := ParseRemoteCatalog(provider.ID, json.RawMessage(raw))
			if err != nil {
				return err
			}
			lastModified := int64(0)
			if parsedTime, parseErr := http.ParseTime(response.Header.Get("last-modified")); parseErr == nil {
				lastModified = parsedTime.UnixMilli()
			}
			if !hasLocalGeneratedAt || lastModified > localGeneratedAt {
				remote = migrateOpenRouterChatImageAPI(parsed)
			}
		}
		catalog := mergeCatalogModels(provider.GetAllModels(), remote)
		personalized, err := personalize(catalog, refresh)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		entry := &ai.ModelsStoreEntry{Models: personalized}
		checkedAt := time.Now().UnixMilli()
		entry.CheckedAt = &checkedAt
		refresh.Publish(ai.ModelsPublication{
			Persist: entry,
			Update:  func() { setPersonalModels(personalized) },
		})
		return nil
	}
	return wrapped
}

// storedWithCheckedAt copies a stored entry with a new freshness timestamp.
func storedWithCheckedAt(stored *ai.ModelsStoreEntry, checkedAt int64) *ai.ModelsStoreEntry {
	copied := ai.ModelsStoreEntry{}
	if stored != nil {
		copied = *stored
	}
	copied.CheckedAt = &checkedAt
	return &copied
}

// storedWithoutOverlay invalidates freshness and the validator but retains the
// cached body, matching remote-catalog-provider.ts's spread of stored.
func storedWithoutOverlay(stored *ai.ModelsStoreEntry, checkedAt int64) *ai.ModelsStoreEntry {
	copied := *storedWithCheckedAt(stored, checkedAt)
	zero := int64(0)
	copied.LastModified = &zero
	copied.Etag = nil
	return &copied
}
