package coding

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/dat267/pier/internal/jsnum"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/ai/providers"
)

// Port of core/model-runtime.ts: the configured pi-ai Models collection used by
// the coding agent and SDK consumers.
//
// Built-in catalogs are layered with pi.dev's refreshable catalog in the same
// provider setup as upstream; OpenRouter additionally personalizes the refreshed
// list to the active key. D41 still applies: extension provider registration is
// extension mechanics and omitted.

// ModelRuntimeSnapshot is the cached provider/model/auth view.
type ModelRuntimeSnapshot struct {
	All                 []*ai.Model
	Available           []*ai.Model
	ConfiguredProviders map[string]bool
	StoredProviders     map[string]bool
	Auth                map[string]*ai.AuthCheck
}

// CreateModelRuntimeOptions configure the runtime.
type CreateModelRuntimeOptions struct {
	// Credentials overrides the credential store. Defaults to the auth.json
	// storage at AuthPath.
	Credentials ai.CredentialStore
	AuthPath    string
	// ModelsPath is the models.json path; empty means the default under the
	// agent dir. DisableModelsJSON omits models.json entirely (upstream's
	// modelsPath: null).
	ModelsPath        string
	DisableModelsJSON bool
	ModelsStore       ai.ModelsStore
	ModelsStorePath   string
	// AllowModelNetwork lets create() refresh catalogs over the network.
	AllowModelNetwork bool
	// ModelRefreshTimeoutMS bounds the create-time network refresh.
	ModelRefreshTimeoutMS *int64
	CatalogBaseURL        string
	// Signal cancels initial cache restoration and availability checks.
	Signal context.Context
	// RefreshOnCreate false skips the initial refresh (default true).
	RefreshOnCreate *bool
}

// ModelRuntimeAuthOverrides are per-request auth overrides.
type ModelRuntimeAuthOverrides struct {
	APIKey string
	// APIKeySet distinguishes an explicit empty API-key override from omission.
	APIKeySet bool
	Env       map[string]string
	// Ctx cancels auth resolution for this request.
	Ctx context.Context
	// MinOAuthValidityMS requires this much remaining OAuth validity; defaults
	// to five minutes.
	MinOAuthValidityMS *int64
}

// CredentialSynchronizationOperation describes a committed credential change.
type CredentialSynchronizationOperation = string

const (
	CredentialOperationLogin               CredentialSynchronizationOperation = "login"
	CredentialOperationLogout              CredentialSynchronizationOperation = "logout"
	CredentialOperationSetRuntimeAPIKey    CredentialSynchronizationOperation = "setRuntimeApiKey"
	CredentialOperationRemoveRuntimeAPIKey CredentialSynchronizationOperation = "removeRuntimeApiKey"
)

// CredentialSynchronizationError reports a committed credential change whose
// local model/auth snapshot could not be synchronized.
type CredentialSynchronizationError struct {
	ProviderID string
	Operation  CredentialSynchronizationOperation
	Credential *ai.Credential
	Cause      error
}

func (e *CredentialSynchronizationError) Error() string {
	return fmt.Sprintf("Credential %s committed for %s, but local synchronization failed: %v",
		e.Operation, e.ProviderID, e.Cause)
}

func (e *CredentialSynchronizationError) Unwrap() error { return e.Cause }

// ModelRuntime is the configured model collection.
type ModelRuntime struct {
	models     *ai.Models
	creds      *RuntimeCredentials
	defaults   map[string]*ai.Provider
	builtins   map[string]*ai.Provider
	modelsPath string
	network    bool
	config     *ModelConfig

	mu sync.Mutex
	// refreshMu serializes the state-mutating part of Refresh.
	refreshMu          sync.Mutex
	snapshot           ModelRuntimeSnapshot
	availabilitySeq    int
	availabilityErrSeq int
	providerSeq        map[string]int
	availabilityError  string
	credentialOps      map[string]chan struct{}
	compositionErrors  map[string]string
	// compositionOrder is the provider order the last rebuild composed in, which
	// is the order the reference's compositionErrors Map was filled in. A Go map
	// cannot carry it, so GetError records it here (D619).
	compositionOrder  []string
	virtualModels     map[string]map[string]*registeredVirtualModel
	virtualModelOrder map[string][]string
	// lifetime is aborted by Dispose so a retired runtime starts no new OAuth
	// refresh (pi v1.11.0 7c02f8a91 core/model-runtime.ts lifetime).
	lifetime       context.Context
	lifetimeCancel context.CancelFunc
}

// CreateModelRuntime builds the runtime.
func CreateModelRuntime(options CreateModelRuntimeOptions) (*ModelRuntime, error) {
	if options.Credentials == nil {
		if options.AuthPath == "" {
			options.AuthPath = filepath.Join(GetAgentDir(), "auth.json")
		}
		options.Credentials = NewAuthStorage(options.AuthPath)
	}
	credentials := NewRuntimeCredentials(options.Credentials)

	modelsPath := options.ModelsPath
	if modelsPath == "" && !options.DisableModelsJSON {
		modelsPath = filepath.Join(GetAgentDir(), "models.json")
	}
	if options.DisableModelsJSON {
		modelsPath = ""
	}
	config := LoadModelConfig(modelsPath)

	var modelsStore ai.ModelsStore
	if options.ModelsStore != nil {
		modelsStore = options.ModelsStore
	} else if modelsPath != "" {
		storePath := options.ModelsStorePath
		if storePath == "" {
			storePath = filepath.Join(filepath.Dir(modelsPath), "models-store.json")
		}
		modelsStore = NewFileModelsStore(storePath)
	} else {
		modelsStore = NewInMemoryCodingAgentModelsStore()
	}

	lifetime, lifetimeCancel := context.WithCancel(context.Background())
	runtime := &ModelRuntime{
		lifetime:          lifetime,
		lifetimeCancel:    lifetimeCancel,
		creds:             credentials,
		config:            config,
		modelsPath:        modelsPath,
		network:           isOfflineDisabled(),
		defaults:          map[string]*ai.Provider{},
		builtins:          map[string]*ai.Provider{},
		providerSeq:       map[string]int{},
		credentialOps:     map[string]chan struct{}{},
		compositionErrors: map[string]string{},
		snapshot: ModelRuntimeSnapshot{
			ConfiguredProviders: map[string]bool{},
			StoredProviders:     map[string]bool{},
			Auth:                map[string]*ai.AuthCheck{},
		},
	}
	generatedAt := ai.GetBuiltinModelDataGeneratedAt()
	var localGeneratedAt int64
	if generatedAt != nil {
		localGeneratedAt = generatedAt.UnixMilli()
	}
	for _, provider := range providers.BuiltinProviders() {
		switch provider.ID {
		case "radius":
			// Radius owns a live, credential-specific catalog already.
		case "openrouter":
			provider = WithPersonalizedCatalog(
				provider, ai.PersonalizeOpenRouterCatalog, options.CatalogBaseURL,
				localGeneratedAt, generatedAt != nil, nil,
			)
		default:
			provider = WithRemoteCatalog(provider, options.CatalogBaseURL, localGeneratedAt, generatedAt != nil, nil)
		}
		runtime.defaults[provider.ID] = provider
	}
	// The user's provider extensions register alongside the built-ins so the
	// settings' default model resolves (D140).
	for _, provider := range providers.ExtensionProviders() {
		runtime.defaults[provider.ID] = provider
	}
	maps.Copy(runtime.builtins, runtime.defaults)
	runtime.models = ai.CreateModels(&ai.CreateModelsOptions{Credentials: credentials, ModelsStore: modelsStore})
	runtime.rebuildProviders()
	runtime.configureRadiusProviders()
	runtime.rebuildProviders()

	refreshFromNetwork := runtime.network && options.AllowModelNetwork
	ctx := options.Signal
	if ctx == nil {
		ctx = context.Background()
	}
	var cancel context.CancelFunc
	if refreshFromNetwork && options.ModelRefreshTimeoutMS != nil {
		ctx, cancel = context.WithTimeout(ctx, jsnum.TimeoutDuration(*options.ModelRefreshTimeoutMS))
	}
	refreshOnCreate := options.RefreshOnCreate == nil || *options.RefreshOnCreate
	if refreshOnCreate {
		_, _ = runtime.Refresh(ctx, &ModelsRefreshCallOptions{
			AllowNetwork: &refreshFromNetwork,
		})
	}
	if cancel != nil {
		cancel()
	}
	return runtime, nil
}

// isOfflineDisabled reports whether network access is allowed (PI_OFFLINE unset).
func isOfflineDisabled() bool {
	_, set := os.LookupEnv("PI_OFFLINE")
	return !set
}

// configureRadiusProviders replaces built-in providers with gateway-configured
// Radius providers from models.json. A refresh publishes a new config and the
// built-in set under the same lock, so readers see one or the other.
func (r *ModelRuntime) configureRadiusProviders() {
	r.mu.Lock()
	defer r.mu.Unlock()
	builtins := map[string]*ai.Provider{}
	maps.Copy(builtins, r.defaults)
	for _, providerID := range r.config.GetProviderIDs() {
		config := r.config.GetProvider(providerID)
		if config == nil || config.OAuth != "radius" || config.BaseURL == "" {
			continue
		}
		name := cmp.Or(config.Name, providerID)
		builtins[providerID] = ai.RadiusProvider(ai.RadiusProviderOptions{
			ID:      providerID,
			Name:    name,
			Gateway: radiusVersionSuffix.ReplaceAllString(config.BaseURL, ""),
		})
	}
	r.builtins = builtins
}

// providerConfig returns one models.json entry. Refresh replaces the config, so
// the read takes the lock that publishes it.
func (r *ModelRuntime) providerConfig(providerID string) *ModelsJSONProvider {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.config.GetProvider(providerID)
}

var radiusVersionSuffix = regexp.MustCompile(`/v1/?$`)

// providerIDs lists every known provider id.
func (r *ModelRuntime) providerIDs() []string {
	r.mu.Lock()
	builtins := r.builtins
	configured := r.config.GetProviderIDs()
	virtuals := make([]string, 0, len(r.virtualModels))
	for id := range r.virtualModels {
		virtuals = append(virtuals, id)
	}
	r.mu.Unlock()
	slices.Sort(virtuals)
	seen := map[string]bool{}
	var out []string
	for id := range builtins {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range configured {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range virtuals {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// composeProvider builds one provider from the built-in and models.json layers without
// publishing it, so a whole-set rebuild can publish the result in one step. A nil
// provider means no layer defines it any more. A non-empty failure is the composition
// error to record, in which case the provider is the builtin fallback.
func (r *ModelRuntime) composeProvider(providerID string) (*ai.Provider, string) {
	// A refresh publishes the config and the built-in set under the lock; the
	// captured config pointer is immutable once published.
	r.mu.Lock()
	base := r.builtins[providerID]
	config := r.config
	r.mu.Unlock()
	providerConfig := config.GetProvider(providerID)
	virtuals := r.virtualModelsFor(providerID)
	if base == nil && providerConfig == nil && len(virtuals) == 0 {
		return nil, ""
	}
	if base == nil && providerConfig == nil {
		// A provider of only virtual models needs no credentials.
		return WithVirtualModels(providerID, nil, virtuals), ""
	}
	if base != nil && providerConfig == nil {
		// No overlays: use the builtin untouched so its auth/login/stream
		// behavior is exact.
		if len(virtuals) == 0 {
			return base, ""
		}
		return WithVirtualModels(providerID, base, virtuals), ""
	}
	provider, err := ComposeModelProvider(providerID, base, config)
	if err != nil {
		return base, err.Error()
	}
	if len(virtuals) > 0 {
		provider = WithVirtualModels(providerID, provider, virtuals)
	}
	return provider, ""
}

// recomposeProvider rebuilds one provider from the built-in and models.json
// layers.
func (r *ModelRuntime) recomposeProvider(providerID string) {
	provider, failure := r.composeProvider(providerID)
	if provider == nil {
		r.models.DeleteProvider(providerID)
	} else {
		r.models.SetProvider(provider)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if failure != "" {
		r.compositionErrors[providerID] = failure
		return
	}
	delete(r.compositionErrors, providerID)
}

// rebuildProviders recomposes every provider and publishes the set in one step.
//
// D211: upstream clears the provider set and then adds each provider back
// (`clearProviders()`, then `recomposeProvider(id)` per id), so a reader that lands in
// that window sees a provider that exists as missing. Its auth check answers "not
// configured" for a provider whose credential is stored, and the prompt path turns that
// into "No API key found", which is a spurious login error at the first prompt after any
// credential change, settings write or catalog refresh. The port builds the whole set
// first and swaps it in once (`ai.Models.ReplaceProviders`).
// TestRebuildProvidersPublishesTheWholeSet hammers a rebuild while reading providers and
// fails on the upstream shape.
func (r *ModelRuntime) rebuildProviders() {
	providerIDs := r.providerIDs()
	providers := make([]*ai.Provider, 0, len(providerIDs))
	failures := map[string]string{}
	for _, providerID := range providerIDs {
		provider, failure := r.composeProvider(providerID)
		if provider != nil {
			providers = append(providers, provider)
		}
		if failure != "" {
			failures[providerID] = failure
		}
	}
	r.models.ReplaceProviders(providers)
	r.mu.Lock()
	r.compositionErrors = failures
	// The reference clears the Map and re-sets each provider while walking
	// providerIds(), so its iteration order is this order. Keep it: a Go map
	// cannot re-create it, and joining in map order made the same failures print
	// differently on each call (D619).
	order := make([]string, 0, len(failures))
	for _, providerID := range providerIDs {
		if _, failed := failures[providerID]; failed {
			order = append(order, providerID)
		}
	}
	r.compositionOrder = order
	r.mu.Unlock()
	r.updateModelSnapshot()
}

// filteredCatalog keeps eligibility by provider and model ID against the
// current catalog, matching pi v1.11.0 core/model-runtime.ts filteredCatalog
// (4a3cb6112): a removed ID disappears, a retained ID uses its latest
// definition, and a new ID waits for a successful credential check. The caller
// holds r.mu.
func (r *ModelRuntime) filteredCatalog(approved []*ai.Model) (all, available []*ai.Model) {
	ids := map[string]map[string]bool{}
	for _, model := range approved {
		providerIDs := ids[model.Provider]
		if providerIDs == nil {
			providerIDs = map[string]bool{}
			ids[model.Provider] = providerIDs
		}
		providerIDs[model.ID] = true
	}
	all = r.models.GetModels("")
	available = make([]*ai.Model, 0, len(all))
	for _, model := range all {
		if ids[model.Provider][model.ID] {
			available = append(available, model)
		}
	}
	return all, available
}

// updateModelSnapshot refreshes the cached model view.
func (r *ModelRuntime) updateModelSnapshot() {
	all := r.models.GetModels("")
	r.mu.Lock()
	available := make([]*ai.Model, 0, len(all))
	for _, model := range all {
		if r.snapshot.ConfiguredProviders[model.Provider] {
			available = append(available, model)
		}
	}
	r.snapshot.All = all
	r.snapshot.Available = available
	r.mu.Unlock()
}

// runAvailabilityRefresh runs one full availability pass.
func (r *ModelRuntime) runAvailabilityRefresh(ctx context.Context, seq, errorSeq int) error {
	allProviders := r.models.GetProviders()
	ids := make([]string, 0, len(allProviders))
	for _, provider := range allProviders {
		ids = append(ids, provider.ID)
	}

	type checkResult struct {
		id           string
		check        *ai.AuthCheck
		availableErr error
		checkErr     error
	}
	checks := make([]checkResult, len(ids))
	availableByProvider := make([][]*ai.Model, len(ids))
	var waitGroup sync.WaitGroup
	for index, id := range ids {
		waitGroup.Add(1)
		go func(index int, id string) {
			defer waitGroup.Done()
			available, availableErr := r.models.GetAvailable(ctx, id)
			if availableErr == nil {
				availableByProvider[index] = available
			}
			check, checkErr := r.models.CheckAuth(ctx, id)
			checks[index] = checkResult{id: id, check: check, availableErr: availableErr, checkErr: checkErr}
		}(index, id)
	}
	credentials, credErr := r.creds.List(ctx)
	waitGroup.Wait()

	// A cancelled pass read nothing: authenticatedProviders returns the context
	// error for every provider, so building the snapshot would replace a good one
	// with an empty list and zero configured providers. The sequence check alone
	// cannot tell this pass from a completed one.
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	// The reference awaits a Promise.all of the three reads, so any rejection
	// throws before the snapshot is assigned and the caller records
	// availabilityError. A provider check failure or a failed credential list
	// read nothing and must preserve the previous snapshot (D744).
	for _, entry := range checks {
		if entry.availableErr != nil {
			r.recordFullAvailabilityError(seq, errorSeq, entry.availableErr)
			return entry.availableErr
		}
		if entry.checkErr != nil {
			r.recordFullAvailabilityError(seq, errorSeq, entry.checkErr)
			return entry.checkErr
		}
	}
	if credErr != nil {
		r.recordFullAvailabilityError(seq, errorSeq, credErr)
		return credErr
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if seq != r.availabilitySeq {
		return nil
	}
	configured := map[string]bool{}
	auth := map[string]*ai.AuthCheck{}
	for _, entry := range checks {
		if entry.check != nil {
			configured[entry.id] = true
			auth[entry.id] = entry.check
		}
	}
	stored := map[string]bool{}
	for _, entry := range credentials {
		stored[entry.ProviderID] = true
	}
	var available []*ai.Model
	for _, models := range availableByProvider {
		available = append(available, models...)
	}
	r.snapshot = ModelRuntimeSnapshot{
		All:                 r.models.GetModels(""),
		Available:           available,
		ConfiguredProviders: configured,
		StoredProviders:     stored,
		Auth:                auth,
	}
	if errorSeq == r.availabilityErrSeq {
		r.availabilityError = ""
	}
	return nil
}

// recordFullAvailabilityError stores a failed full-pass error the way the
// reference's queueAvailabilityRefresh catch does: only for the newest pass, and
// never for a cancelled one.
func (r *ModelRuntime) recordFullAvailabilityError(seq, errorSeq int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if seq == r.availabilitySeq && errorSeq == r.availabilityErrSeq {
		r.availabilityError = err.Error()
	}
}

// queueAvailabilityRefresh starts a full availability pass.
func (r *ModelRuntime) queueAvailabilityRefresh(ctx context.Context) error {
	r.mu.Lock()
	r.availabilitySeq++
	seq := r.availabilitySeq
	for id, providerSeq := range r.providerSeq {
		r.providerSeq[id] = providerSeq + 1
	}
	r.availabilityErrSeq++
	errorSeq := r.availabilityErrSeq
	r.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	return r.runAvailabilityRefresh(ctx, seq, errorSeq)
}

// refreshProviderAvailability refreshes one provider's availability.
func (r *ModelRuntime) refreshProviderAvailability(ctx context.Context, providerID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	r.availabilitySeq++
	providerSeq := r.providerSeq[providerID] + 1
	r.providerSeq[providerID] = providerSeq
	r.availabilityErrSeq++
	errorSeq := r.availabilityErrSeq
	r.mu.Unlock()

	available, availableErr := r.models.GetAvailable(ctx, providerID)
	auth, authErr := r.models.CheckAuth(ctx, providerID)
	credential, credErr := r.creds.Read(ctx, providerID)
	if availableErr != nil {
		r.recordAvailabilityError(ctx, providerID, providerSeq, errorSeq, availableErr)
		return availableErr
	}
	if authErr != nil {
		r.recordAvailabilityError(ctx, providerID, providerSeq, errorSeq, authErr)
		return authErr
	}
	if credErr != nil {
		r.recordAvailabilityError(ctx, providerID, providerSeq, errorSeq, credErr)
		return credErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.providerSeq[providerID] != providerSeq {
		return nil
	}
	configured := map[string]bool{}
	for id := range r.snapshot.ConfiguredProviders {
		configured[id] = true
	}
	stored := map[string]bool{}
	for id := range r.snapshot.StoredProviders {
		stored[id] = true
	}
	authByProvider := map[string]*ai.AuthCheck{}
	maps.Copy(authByProvider, r.snapshot.Auth)
	if auth != nil {
		configured[providerID] = true
		authByProvider[providerID] = auth
	} else {
		delete(configured, providerID)
		delete(authByProvider, providerID)
	}
	if credential != nil {
		stored[providerID] = true
	} else {
		delete(stored, providerID)
	}
	others := make([]*ai.Model, 0, len(r.snapshot.Available)+len(available))
	for _, model := range r.snapshot.Available {
		if model.Provider != providerID {
			others = append(others, model)
		}
	}
	all, availableModels := r.filteredCatalog(append(others, available...))
	r.snapshot = ModelRuntimeSnapshot{
		All:                 all,
		Available:           availableModels,
		ConfiguredProviders: configured,
		StoredProviders:     stored,
		Auth:                authByProvider,
	}
	if errorSeq == r.availabilityErrSeq {
		r.availabilityError = ""
	}
	return nil
}

func (r *ModelRuntime) recordAvailabilityError(ctx context.Context, providerID string, providerSeq, errorSeq int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.providerSeq[providerID] == providerSeq && errorSeq == r.availabilityErrSeq && ctx.Err() == nil {
		r.availabilityError = err.Error()
	}
}

// GetProviders returns the composed providers.
func (r *ModelRuntime) GetProviders() []*ai.Provider { return r.models.GetProviders() }

// GetProvider returns one composed provider.
func (r *ModelRuntime) GetProvider(providerID string) *ai.Provider {
	return r.models.GetProvider(providerID)
}

// GetModels returns models for a provider (all when empty).
func (r *ModelRuntime) GetModels(providerID string) []*ai.Model {
	return r.models.GetModels(providerID)
}

// GetModel finds one chat model.
func (r *ModelRuntime) GetModel(providerID, modelID string) *ai.Model {
	return r.models.GetModel(providerID, modelID)
}

// GetModelsOfType returns models of one type (upstream
// ModelRuntime.getModelsOfType).
func (r *ModelRuntime) GetModelsOfType(modelType, providerID string) []*ai.Model {
	return r.models.GetModelsOfType(modelType, providerID)
}

// GetModelOfType finds one model of one type (upstream
// ModelRuntime.getModelOfType).
func (r *ModelRuntime) GetModelOfType(modelType, providerID, modelID string) *ai.Model {
	return r.models.GetModelOfType(modelType, providerID, modelID)
}

// GetAllModels returns models of every type (upstream ModelRuntime.getAllModels).
func (r *ModelRuntime) GetAllModels(providerID string) []*ai.Model {
	return r.models.GetAllModels(providerID)
}

// GetAvailableOfType returns authenticated models of one type (upstream
// ModelRuntime.getAvailableOfType).
func (r *ModelRuntime) GetAvailableOfType(ctx context.Context, modelType, providerID string) ([]*ai.Model, error) {
	return r.models.GetAvailableOfType(ctx, modelType, providerID)
}

// GetAllAvailable returns authenticated models of every type (upstream
// ModelRuntime.getAllAvailable).
func (r *ModelRuntime) GetAllAvailable(ctx context.Context, providerID string) ([]*ai.Model, error) {
	return r.models.GetAllAvailable(ctx, providerID)
}

// CheckAuth reports a provider's auth check.
func (r *ModelRuntime) CheckAuth(ctx context.Context, providerID string) (*ai.AuthCheck, error) {
	return r.models.CheckAuth(ctx, providerID)
}

// GetAvailable returns the available models for a provider, or the cached
// snapshot for every provider.
func (r *ModelRuntime) GetAvailable(ctx context.Context, providerID string) ([]*ai.Model, error) {
	if providerID != "" {
		r.mu.Lock()
		r.availabilityErrSeq++
		errorSeq := r.availabilityErrSeq
		r.mu.Unlock()
		available, err := r.models.GetAvailable(ctx, providerID)
		r.mu.Lock()
		if err == nil {
			if errorSeq == r.availabilityErrSeq {
				r.availabilityError = ""
			}
		} else if errorSeq == r.availabilityErrSeq && (ctx == nil || ctx.Err() == nil) {
			r.availabilityError = err.Error()
		}
		r.mu.Unlock()
		return available, err
	}
	if err := r.queueAvailabilityRefresh(ctx); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshot.Available, nil
}

// GetAvailableSnapshot returns the cached available models.
func (r *ModelRuntime) GetAvailableSnapshot() []*ai.Model {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshot.Available
}

// GetError reports config, composition, and availability errors.
func (r *ModelRuntime) GetError() string {
	errors := []string{}
	r.mu.Lock()
	configError := r.config.GetError()
	if configError != "" {
		errors = append(errors, configError)
	}
	// Walk the recorded composition order first, then any error recorded outside
	// a rebuild (recomposeProvider on its own) in sorted order. Iterating the map
	// directly printed the same failures in a different order on each call,
	// because Go randomises map iteration (D619).
	ordered := make([]string, 0, len(r.compositionErrors))
	seen := make(map[string]bool, len(r.compositionErrors))
	for _, providerID := range r.compositionOrder {
		if _, failed := r.compositionErrors[providerID]; failed && !seen[providerID] {
			seen[providerID] = true
			ordered = append(ordered, providerID)
		}
	}
	rest := make([]string, 0, len(r.compositionErrors)-len(ordered))
	for providerID := range r.compositionErrors {
		if !seen[providerID] {
			rest = append(rest, providerID)
		}
	}
	slices.Sort(rest)
	ordered = append(ordered, rest...)
	for _, providerID := range ordered {
		errors = append(errors, fmt.Sprintf("Provider \"%s\": %s", providerID, r.compositionErrors[providerID]))
	}
	if r.availabilityError != "" {
		errors = append(errors, "Availability refresh: "+r.availabilityError)
	}
	r.mu.Unlock()
	if len(errors) == 0 {
		return ""
	}
	return strings.Join(errors, "\n\n")
}

// GetCompatibilityRequestConfig is the compatibility fallback used when a
// provider's auth is unconfigured.
func (r *ModelRuntime) GetCompatibilityRequestConfig(model *ai.Model) (CompatibilityRequestConfig, error) {
	return ResolveCompatibilityRequestConfig(model, r.providerConfig(model.Provider))
}

// IsUsingOAuth reports whether the provider's resolved auth is OAuth.
func (r *ModelRuntime) IsUsingOAuth(providerID string) bool {
	r.mu.Lock()
	check := r.snapshot.Auth[providerID]
	r.mu.Unlock()
	return check != nil && check.Type == ai.AuthTypeOAuth
}

// IsUsingSubscription reports whether the provider uses a subscription-backed
// OAuth method.
func (r *ModelRuntime) IsUsingSubscription(providerID string) bool {
	if !r.IsUsingOAuth(providerID) {
		return false
	}
	provider := r.models.GetProvider(providerID)
	return provider != nil && provider.Auth.OAuth != nil && provider.Auth.OAuth.IsSubscription
}

// HasConfiguredAuth reports whether the provider has configured auth.
func (r *ModelRuntime) HasConfiguredAuth(providerID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshot.ConfiguredProviders[providerID]
}

// lifetimeContext combines ctx with the runtime lifetime so disposal aborts
// catalog refreshes and auth resolution. The returned release detaches the
// handler.
func (r *ModelRuntime) lifetimeContext(ctx context.Context) (context.Context, func()) {
	if r.lifetime == nil {
		return ctx, func() {}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if r.lifetime.Err() != nil {
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		return canceled, func() {}
	}
	merged, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(r.lifetime, cancel)
	return merged, func() {
		stop()
		cancel()
	}
}

// lifetimeAuthOverrides combines the override context with the runtime lifetime.
func (r *ModelRuntime) lifetimeAuthOverrides(overrides *ModelRuntimeAuthOverrides) (*ModelRuntimeAuthOverrides, func()) {
	var ctx context.Context
	if overrides != nil {
		ctx = overrides.Ctx
	}
	merged, release := r.lifetimeContext(ctx)
	resolved := &ModelRuntimeAuthOverrides{}
	if overrides != nil {
		*resolved = *overrides
	}
	resolved.Ctx = merged
	return resolved, release
}

// GetAuth resolves provider auth. For a model, configured model headers are
// merged into the result.
func (r *ModelRuntime) GetAuth(providerID string, overrides *ModelRuntimeAuthOverrides) (*ai.AuthResult, error) {
	resolved, release := r.lifetimeAuthOverrides(overrides)
	defer release()
	return r.models.GetAuth(providerID, authOverrides(resolved))
}

// GetAuthForModel resolves model auth with configured model headers.
func (r *ModelRuntime) GetAuthForModel(model *ai.Model, overrides *ModelRuntimeAuthOverrides) (*ai.AuthResult, error) {
	resolved, release := r.lifetimeAuthOverrides(overrides)
	defer release()
	resolution, err := r.models.GetAuthForModel(model, authOverrides(resolved))
	if err != nil || resolution == nil {
		return resolution, err
	}
	env := map[string]string{}
	maps.Copy(env, resolution.Env)
	maps.Copy(env, resolved.Env)
	configuredHeaders, err := ResolveConfiguredModelHeaders(model, r.providerConfig(model.Provider), env)
	if err != nil {
		return nil, err
	}
	return &ai.AuthResult{
		Auth: ai.ModelAuth{
			APIKey:  resolution.Auth.APIKey,
			BaseURL: resolution.Auth.BaseURL,
			Headers: ai.MergeHeaders(resolution.Auth.Headers, stringHeaders(configuredHeaders)),
		},
		Env:    resolution.Env,
		Source: resolution.Source,
	}, nil
}

func authOverrides(overrides *ModelRuntimeAuthOverrides) *ai.AuthResolutionOverrides {
	if overrides == nil {
		return nil
	}
	resolved := &ai.AuthResolutionOverrides{APIKey: overrides.APIKey, APIKeySet: overrides.APIKeySet, Env: overrides.Env, Ctx: overrides.Ctx}
	if overrides.MinOAuthValidityMS != nil {
		resolved.MinOAuthValidityMS = *overrides.MinOAuthValidityMS
		resolved.MinOAuthValidityMSSet = true
	}
	return resolved
}

func stringHeaders(headers map[string]string) ai.ProviderHeaders {
	if len(headers) == 0 {
		return nil
	}
	out := ai.ProviderHeaders{}
	for key, value := range headers {
		copied := value
		out[key] = &copied
	}
	return out
}

// Dispose retires this runtime: it aborts catalog refreshes and auth
// resolution so no new OAuth refresh starts, and returns a channel that closes
// when credential writes already in progress are saved (pi v1.11.0 7c02f8a91
// core/model-runtime.ts dispose). The token endpoint may already have spent the
// old refresh token, so the caller must wait for that channel before exit.
func (r *ModelRuntime) Dispose() <-chan struct{} {
	if r.lifetimeCancel != nil {
		r.lifetimeCancel()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = r.SettleCredentialWrites(context.Background())
	}()
	return done
}

// SettleCredentialWrites waits until the credential changes in flight finish
// (pi v1.5.2 agent-session-runtime.ts dispose, #11692). An OAuth refresh may have
// spent the single-use refresh token before it saved the new one, so exiting
// earlier loses the login.
func (r *ModelRuntime) SettleCredentialWrites(ctx context.Context) error {
	for {
		r.mu.Lock()
		pending := make([]chan struct{}, 0, len(r.credentialOps))
		for _, done := range r.credentialOps {
			pending = append(pending, done)
		}
		r.mu.Unlock()
		if len(pending) == 0 {
			if r.creds == nil {
				return nil
			}
			return r.creds.Settled(ctx)
		}
		for _, done := range pending {
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

// enqueueCredentialOperation serializes credential changes per provider.
func (r *ModelRuntime) enqueueCredentialOperation(ctx context.Context, providerID string, task func() error) error {
	r.mu.Lock()
	previous := r.credentialOps[providerID]
	started := make(chan struct{})
	done := make(chan struct{})
	r.credentialOps[providerID] = done
	r.mu.Unlock()

	result := make(chan error, 1)
	go func() {
		defer close(done)
		if previous != nil {
			select {
			case <-previous:
			case <-ctx.Done():
				result <- ctx.Err()
				return
			}
		}
		if err := ctx.Err(); err != nil {
			result <- err
			return
		}
		close(started)
		result <- task()
	}()

	select {
	case <-started:
		err := <-result
		r.clearCredentialOp(providerID, done)
		return err
	case err := <-result:
		r.clearCredentialOp(providerID, done)
		return err
	case <-ctx.Done():
		// Stop waiting while the operation settles in the background.
		go func() {
			// the receive only waits for the write to settle
			<-result
			r.clearCredentialOp(providerID, done)
		}()
		return ctx.Err()
	}
}

func (r *ModelRuntime) clearCredentialOp(providerID string, done chan struct{}) {
	r.mu.Lock()
	if r.credentialOps[providerID] == done {
		delete(r.credentialOps, providerID)
	}
	r.mu.Unlock()
}

// synchronizeCredentialState recomposes the provider and refreshes its
// availability after a credential change.
func (r *ModelRuntime) synchronizeCredentialState(ctx context.Context, providerID string, operation CredentialSynchronizationOperation, credential *ai.Credential) error {
	fail := func(cause error) error {
		return &CredentialSynchronizationError{ProviderID: providerID, Operation: operation, Credential: credential, Cause: cause}
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	r.recomposeProvider(providerID)
	r.mu.Lock()
	compositionError := r.compositionErrors[providerID]
	r.mu.Unlock()
	if compositionError != "" {
		return fail(errors.New(compositionError))
	}
	result := r.models.Refresh(&ai.ModelsRefreshOptions{Providers: []string{providerID}, Ctx: ctx})
	if result.Aborted {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
	}
	if err, ok := result.Errors[providerID]; ok && err != nil {
		return fail(err)
	}
	if err := r.refreshProviderAvailability(ctx, providerID); err != nil {
		return fail(err)
	}
	return nil
}

// SetRuntimeAPIKey stores a non-persistent runtime API key.
func (r *ModelRuntime) SetRuntimeAPIKey(ctx context.Context, providerID, apiKey string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return r.enqueueCredentialOperation(ctx, providerID, func() error {
		r.creds.SetRuntimeAPIKey(providerID, apiKey)
		return r.synchronizeCredentialState(ctx, providerID, CredentialOperationSetRuntimeAPIKey, &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: apiKey}})
	})
}

// RemoveRuntimeAPIKey drops a runtime API key.
func (r *ModelRuntime) RemoveRuntimeAPIKey(ctx context.Context, providerID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return r.enqueueCredentialOperation(ctx, providerID, func() error {
		r.creds.RemoveRuntimeAPIKey(providerID)
		return r.synchronizeCredentialState(ctx, providerID, CredentialOperationRemoveRuntimeAPIKey, nil)
	})
}

// ListCredentials lists stored credential metadata plus runtime keys.
func (r *ModelRuntime) ListCredentials(ctx context.Context) ([]ai.CredentialInfo, error) {
	return r.creds.List(ctx)
}

// GetProviderAuthStatus reports how a provider's auth is satisfied.
func (r *ModelRuntime) GetProviderAuthStatus(providerID string) AuthStatus {
	if r.creds.HasRuntimeAPIKey(providerID) {
		return AuthStatus{Configured: true, Source: "runtime"}
	}
	r.mu.Lock()
	stored := r.snapshot.StoredProviders[providerID]
	storedResolves := r.snapshot.ConfiguredProviders[providerID]
	check := r.snapshot.Auth[providerID]
	r.mu.Unlock()
	// A stored credential owns the provider, so it is configured only when it
	// resolves: a failing `!command` key leaves it unresolved and requests fail
	// with it (model-runtime.ts, pi v1.7.0, #12164). The source still says a
	// stored credential exists, so the UI can tell this from none at all.
	if stored {
		return AuthStatus{Configured: storedResolves, Source: "stored"}
	}
	if configured := ConfiguredRequestAuthStatus(r.providerConfig(providerID)); configured != nil {
		return *configured
	}
	if check != nil {
		return AuthStatus{Configured: true, Source: "environment", Label: check.Source}
	}
	return AuthStatus{Configured: false}
}

// PreparedRequest is a request with auth applied.
type PreparedRequest struct {
	Provider *ai.Provider
	Model    *ai.Model
	// Options carries the merged request options. Callers pass the concrete
	// options struct they received; the runtime merges auth into it.
	StreamOptions *ai.StreamOptions
	SimpleOptions *ai.SimpleStreamOptions
}

// PrepareRequest resolves auth for a model request (port of prepareRequest).
// ctx cancels auth resolution and remains on both returned request options.
func (r *ModelRuntime) PrepareRequest(ctx context.Context, model *ai.Model, apiKey string, env map[string]string, headers ai.ProviderHeaders, transformHeaders func(ai.ProviderHeaders) ai.ProviderHeaders) (*PreparedRequest, error) {
	provider := r.models.GetProvider(model.Provider)
	if provider == nil {
		return nil, ai.NewModelsError(ai.ErrCodeProvider, fmt.Sprintf("Unknown provider: %s", model.Provider), nil)
	}
	resolution, err := r.GetAuthForModel(model, &ModelRuntimeAuthOverrides{APIKey: apiKey, Env: env, Ctx: ctx})
	if err != nil {
		return nil, err
	}
	if resolution == nil {
		return nil, ai.NewModelsError(ai.ErrCodeAuth, fmt.Sprintf("Provider is not configured: %s", model.Provider), nil)
	}
	merged := ai.MergeHeaders(resolution.Auth.Headers, headers)
	if transformHeaders != nil {
		merged = transformHeaders(merged)
	}
	mergedEnv := map[string]string{}
	maps.Copy(mergedEnv, resolution.Env)
	maps.Copy(mergedEnv, env)
	requestModel := model
	if resolution.Auth.BaseURL != "" {
		copied := *model
		copied.BaseURL = resolution.Auth.BaseURL
		requestModel = &copied
	}
	resolvedAPIKey := apiKey
	if resolvedAPIKey == "" {
		resolvedAPIKey = resolution.Auth.APIKey
	}
	var finalEnv map[string]string
	if len(mergedEnv) > 0 {
		finalEnv = mergedEnv
	}
	return &PreparedRequest{
		Provider: provider,
		Model:    requestModel,
		StreamOptions: &ai.StreamOptions{
			APIKey: resolvedAPIKey, Headers: merged, Env: finalEnv, Ctx: ctx,
		},
		SimpleOptions: &ai.SimpleStreamOptions{
			APIKey: resolvedAPIKey, Headers: merged, Env: finalEnv, Ctx: ctx,
		},
	}, nil
}

// Classify validates, resolves auth for a classifier model, and dispatches it.
// Failures come back as a ClassifierResult (upstream ModelRuntime.classify).
func (r *ModelRuntime) Classify(model *ai.Model, classifierContext ai.ClassifierContext, options *ai.ModelsClassifierOptions) *ai.ClassifierResult {
	var requestOptions ai.ClassifierOptions
	if options != nil {
		requestOptions = options.ClassifierOptions
	}
	fail := func(err error) *ai.ClassifierResult {
		return ai.ClassifierErrorResult(model, err, &requestOptions)
	}
	if model == nil || !ai.IsModelType(model, "classifier") {
		provider, id := "", ""
		if model != nil {
			provider, id = model.Provider, model.ID
		}
		return fail(ai.NewModelsError(ai.ErrCodeProvider, fmt.Sprintf("Model %s/%s is not a classifier model", provider, id), nil))
	}
	if len(classifierContext.Images) > 0 && !slices.Contains(model.Input, "image") {
		return fail(ai.NewModelsError(ai.ErrCodeProvider, fmt.Sprintf("Model %s/%s does not accept image input", model.Provider, model.ID), nil))
	}
	provider := r.models.GetProvider(model.Provider)
	if provider == nil {
		return fail(ai.NewModelsError(ai.ErrCodeProvider, fmt.Sprintf("Unknown provider: %s", model.Provider), nil))
	}
	if !provider.SupportsClassification() {
		return fail(ai.NewModelsError(ai.ErrCodeProvider, fmt.Sprintf("Provider %s does not support classification", model.Provider), nil))
	}
	resolution, err := r.GetAuthForModel(model, &ModelRuntimeAuthOverrides{
		APIKey: requestOptions.APIKey, APIKeySet: requestOptions.APIKeySet, Env: requestOptions.Env, Ctx: requestOptions.Ctx,
	})
	if err != nil {
		return fail(err)
	}
	if resolution == nil {
		return fail(ai.NewModelsError(ai.ErrCodeAuth, fmt.Sprintf("Provider is not configured: %s", model.Provider), nil))
	}
	requestModel, resolved := ai.ApplyResolvedAuth(model, resolution.Auth, resolution.Env, requestOptions.StreamOptions)
	classifierOptions := requestOptions
	classifierOptions.StreamOptions = resolved
	return provider.Classify(requestModel, classifierContext, &classifierOptions)
}

// GenerateImages validates, resolves auth for an image model, and dispatches
// it. Failures come back as an AssistantImages (upstream
// ModelRuntime.generateImages).
func (r *ModelRuntime) GenerateImages(model *ai.Model, imageContext ai.ImagesContext, options *ai.ModelsImagesOptions) *ai.AssistantImages {
	var requestOptions ai.ImagesOptions
	if options != nil {
		requestOptions = *options
	}
	fail := func(err error) *ai.AssistantImages {
		return ai.ImageErrorResult(model, err, &requestOptions)
	}
	if model == nil || !ai.IsModelType(model, "image") {
		provider, id := "", ""
		if model != nil {
			provider, id = model.Provider, model.ID
		}
		return fail(ai.NewModelsError(ai.ErrCodeProvider, fmt.Sprintf("Model %s/%s is not an image model", provider, id), nil))
	}
	provider := r.models.GetProvider(model.Provider)
	if provider == nil {
		return fail(ai.NewModelsError(ai.ErrCodeProvider, fmt.Sprintf("Unknown provider: %s", model.Provider), nil))
	}
	if !provider.SupportsImageGeneration() {
		return fail(ai.NewModelsError(ai.ErrCodeProvider, fmt.Sprintf("Provider %s does not support image generation", model.Provider), nil))
	}
	resolution, err := r.GetAuthForModel(model, &ModelRuntimeAuthOverrides{
		APIKey: requestOptions.APIKey, APIKeySet: requestOptions.APIKeySet, Env: requestOptions.Env, Ctx: requestOptions.Ctx,
	})
	if err != nil {
		return fail(err)
	}
	if resolution == nil {
		return fail(ai.NewModelsError(ai.ErrCodeAuth, fmt.Sprintf("Provider is not configured: %s", model.Provider), nil))
	}
	requestModel, resolved := ai.ApplyResolvedAuth(model, resolution.Auth, resolution.Env, requestOptions.StreamOptions)
	resolvedOptions := requestOptions
	resolvedOptions.StreamOptions = resolved
	return provider.GenerateImages(requestModel, imageContext, &resolvedOptions)
}

// Stream streams a model response with auth applied.
func (r *ModelRuntime) Stream(model *ai.Model, context ai.Context, options *ai.ModelsStreamOptions) *ai.AssistantMessageEventStream {
	transcript := ai.NormalizeContext(context)
	// A cancel during auth resolution is an abort, not a provider failure (D256).
	return ai.LazyStreamFuncForRequest(streamRequestCtx(options), model, func() (*ai.AssistantMessageEventStream, error) {
		prepared, err := r.prepareStreamRequest(model, options)
		if err != nil {
			return nil, err
		}
		return prepared.Provider.Stream(prepared.Model, transcript, prepared.Options), nil
	})
}

// streamRequestCtx is the request context a stream setup can be canceled by.
func streamRequestCtx(options *ai.ModelsStreamOptions) context.Context {
	if options == nil {
		return nil
	}
	return options.Ctx
}

// simpleRequestCtx is the SimpleStreamOptions variant of streamRequestCtx.
func simpleRequestCtx(options *ai.ModelsSimpleStreamOptions) context.Context {
	if options == nil {
		return nil
	}
	return options.Ctx
}

// Complete streams and waits for the final message.
func (r *ModelRuntime) Complete(model *ai.Model, transcript ai.Context, options *ai.ModelsStreamOptions) (*ai.AssistantMessage, error) {
	return r.Stream(model, transcript, options).Result(context.Background())
}

// StreamSimple streams with reasoning/tool-selection options.
func (r *ModelRuntime) StreamSimple(model *ai.Model, conversation ai.Context, options *ai.ModelsSimpleStreamOptions) *ai.AssistantMessageEventStream {
	transcript := ai.NormalizeContext(conversation)
	return ai.LazyStreamFuncForRequest(simpleRequestCtx(options), model, func() (*ai.AssistantMessageEventStream, error) {
		if IsVirtualModel(model) {
			// Requests outside the agent loop are routed here, matching
			// upstream model-runtime.ts streamSimple.
			level := "off"
			var signal context.Context
			if options != nil {
				if options.Reasoning != "" {
					level = string(options.Reasoning)
				}
				signal = options.Ctx
			}
			route, err := r.ResolveVirtualModel(model, transcript.Messages, VirtualModelResolveOptions{
				Reason: "direct", ThinkingLevel: level, Signal: signal,
			})
			if err != nil {
				return nil, err
			}
			var derived ai.ModelsSimpleStreamOptions
			if options != nil {
				derived = *options
			}
			if route.ThinkingLevel == string(ai.ThinkOff) {
				derived.Reasoning = ""
			} else {
				derived.Reasoning = ai.ThinkingLevel(route.ThinkingLevel)
			}
			if derived.MaxTokens != nil && *derived.MaxTokens != 0 && route.Model.MaxTokens > 0 &&
				int64(*derived.MaxTokens) > route.Model.MaxTokens {
				limit := int(route.Model.MaxTokens)
				derived.MaxTokens = &limit
			}
			// Caller credentials belong to the virtual model's provider; a route
			// to another provider resolves its own.
			if route.Model.Provider != model.Provider {
				derived.APIKey = ""
				derived.APIKeySet = false
				derived.Headers = nil
				derived.Env = nil
			}
			return r.StreamSimple(route.Model, conversation, &derived), nil
		}
		prepared, err := r.prepareSimpleRequest(model, options)
		if err != nil {
			return nil, err
		}
		return prepared.Provider.StreamSimple(prepared.Model, transcript, prepared.Simple), nil
	})
}

// CompleteSimple streams and waits for the final message.
func (r *ModelRuntime) CompleteSimple(model *ai.Model, transcript ai.Context, options *ai.ModelsSimpleStreamOptions) (*ai.AssistantMessage, error) {
	return r.StreamSimple(model, transcript, options).Result(context.Background())
}

type preparedStream struct {
	Provider *ai.Provider
	Model    *ai.Model
	Options  *ai.StreamOptions
	Simple   *ai.SimpleStreamOptions
}

func (r *ModelRuntime) prepareStreamRequest(model *ai.Model, options *ai.ModelsStreamOptions) (*preparedStream, error) {
	if !ai.IsModelType(model, "chat") {
		return nil, ai.NewModelsError(ai.ErrCodeProvider, fmt.Sprintf("Model %s/%s is not a chat model", model.Provider, model.ID), nil)
	}
	var requestOptions ai.StreamOptions
	if options != nil {
		requestOptions = options.StreamOptions
	}
	provider := r.models.GetProvider(model.Provider)
	if provider == nil {
		return nil, ai.NewModelsError(ai.ErrCodeProvider, fmt.Sprintf("Unknown provider: %s", model.Provider), nil)
	}
	resolution, err := r.GetAuthForModel(model, &ModelRuntimeAuthOverrides{
		APIKey: requestOptions.APIKey, APIKeySet: requestOptions.APIKeySet, Env: requestOptions.Env, Ctx: requestOptions.Ctx,
	})
	if err != nil {
		return nil, err
	}
	if resolution == nil {
		return nil, ai.NewModelsError(ai.ErrCodeAuth, fmt.Sprintf("Provider is not configured: %s", model.Provider), nil)
	}
	requestModel, resolved := ai.ApplyResolvedAuth(model, resolution.Auth, resolution.Env, requestOptions)
	return &preparedStream{Provider: provider, Model: requestModel, Options: &resolved}, nil
}

func (r *ModelRuntime) prepareSimpleRequest(model *ai.Model, options *ai.ModelsSimpleStreamOptions) (*preparedStream, error) {
	var simple ai.SimpleStreamOptions
	if options != nil {
		simple = options.SimpleStreamOptions
	}
	streamOptions := &ai.ModelsStreamOptions{StreamOptions: simple.StreamOptions}
	if options != nil {
		streamOptions.TransformHeaders = options.TransformHeaders
	}
	prepared, err := r.prepareStreamRequest(model, streamOptions)
	if err != nil {
		return nil, err
	}
	// prepareStreamRequest resolves auth into the StreamOptions; keep the simple
	// fields it does not model (Reasoning, ToolChoice, ThinkingBudgets) or the
	// provider never sees the requested thinking level.
	simple.StreamOptions = *prepared.Options
	return &preparedStream{Provider: prepared.Provider, Model: prepared.Model, Options: prepared.Options, Simple: &simple}, nil
}

// StreamDeferred fetches a deferred response.
func (r *ModelRuntime) StreamDeferred(model *ai.Model, handle *ai.DeferredHandle, options *ai.ModelsStreamOptions) *ai.AssistantMessageEventStream {
	return ai.LazyStreamFunc(model, func() (*ai.AssistantMessageEventStream, error) {
		prepared, err := r.prepareStreamRequest(model, options)
		if err != nil {
			return nil, err
		}
		if !prepared.Provider.HasDeferred() {
			return nil, ai.NewModelsError(ai.ErrCodeProvider, fmt.Sprintf("Provider %s does not support deferred responses", model.Provider), nil)
		}
		return prepared.Provider.FetchDeferred(prepared.Model, handle, prepared.Options), nil
	})
}

// FetchDeferred fetches and waits for a deferred response.
func (r *ModelRuntime) FetchDeferred(model *ai.Model, handle *ai.DeferredHandle, options *ai.ModelsStreamOptions) (*ai.AssistantMessage, error) {
	return r.StreamDeferred(model, handle, options).Result(context.Background())
}

// CancelDeferred cancels a deferred response.
func (r *ModelRuntime) CancelDeferred(model *ai.Model, handle *ai.DeferredHandle, options *ai.ModelsStreamOptions) error {
	prepared, err := r.prepareStreamRequest(model, options)
	if err != nil {
		return err
	}
	if !prepared.Provider.HasDeferred() {
		return ai.NewModelsError(ai.ErrCodeProvider, fmt.Sprintf("Provider %s does not support deferred responses", model.Provider), nil)
	}
	return prepared.Provider.CancelDeferred(prepared.Model, handle, prepared.Options)
}

// Login runs a provider login flow and synchronizes the local snapshot.
func (r *ModelRuntime) Login(providerID string, authType ai.AuthType, interaction *ai.AuthInteraction) (*ai.Credential, error) {
	ctx := context.Background()
	if interaction != nil && interaction.Ctx != nil {
		ctx = interaction.Ctx
	}
	var credential *ai.Credential
	err := r.enqueueCredentialOperation(ctx, providerID, func() error {
		var loginErr error
		credential, loginErr = r.models.Login(providerID, authType, interaction)
		if loginErr != nil {
			return loginErr
		}
		return r.synchronizeCredentialState(ctx, providerID, CredentialOperationLogin, credential)
	})
	if err != nil {
		return nil, err
	}
	return credential, nil
}

// Logout deletes a provider credential and synchronizes the local snapshot.
func (r *ModelRuntime) Logout(ctx context.Context, providerID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return r.enqueueCredentialOperation(ctx, providerID, func() error {
		if err := r.models.Logout(ctx, providerID); err != nil {
			return err
		}
		return r.synchronizeCredentialState(ctx, providerID, CredentialOperationLogout, nil)
	})
}

// ModelsRefreshCallOptions are the runtime refresh options.
type ModelsRefreshCallOptions struct {
	Providers    []string
	AllowNetwork *bool
	Force        *bool
}

// Refresh reloads models.json and provider catalogs.
//
// Upstream's single-threaded event loop serializes refreshes; the Go
// port can receive concurrent refreshes (the interactive mode fires them from
// background goroutines), so the state-mutating part is serialized here.
func (r *ModelRuntime) Refresh(ctx context.Context, options *ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error) {
	r.refreshMu.Lock()
	defer r.refreshMu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	// A catalog refresh resolves (and so refreshes) expired OAuth credentials;
	// a disposed runtime returns aborted at once, before reloading models.json
	// (pi v1.11.0 7df308e0b core/model-runtime.ts refresh).
	if r.lifetime != nil && r.lifetime.Err() != nil {
		return ai.ModelsRefreshResult{Aborted: true, Errors: map[string]error{}}, nil
	}
	ctx, releaseLifetime := r.lifetimeContext(ctx)
	defer releaseLifetime()
	if r.lifetime != nil && r.lifetime.Err() != nil {
		return ai.ModelsRefreshResult{Aborted: true, Errors: map[string]error{}}, nil
	}
	if options == nil {
		options = &ModelsRefreshCallOptions{}
	}
	config := LoadModelConfig(r.modelsPath)
	r.mu.Lock()
	r.config = config
	r.mu.Unlock()
	r.configureRadiusProviders()
	if options.Providers != nil {
		for _, providerID := range uniqueStrings(options.Providers) {
			r.recomposeProvider(providerID)
		}
	} else {
		r.rebuildProviders()
	}
	allowNetwork := r.network
	if options.AllowNetwork != nil {
		allowNetwork = *options.AllowNetwork
	}
	result := r.models.Refresh(&ai.ModelsRefreshOptions{
		Providers:    options.Providers,
		AllowNetwork: &allowNetwork,
		Force:        options.Force,
		Ctx:          ctx,
	})
	errors := map[string]error{}
	maps.Copy(errors, result.Errors)
	if options.Providers != nil {
		r.mu.Lock()
		all, available := r.filteredCatalog(r.snapshot.Available)
		r.snapshot.All = all
		r.snapshot.Available = available
		r.mu.Unlock()
		for _, providerID := range uniqueStrings(options.Providers) {
			if err := r.refreshProviderAvailability(ctx, providerID); err != nil && ctx.Err() == nil {
				errors[providerID] = err
			}
		}
	} else {
		r.updateModelSnapshot()
		// Availability errors are recorded by the latest pass; refreshed
		// models remain usable. The reference wraps this in try/catch.
		_ = r.queueAvailabilityRefresh(ctx)
	}
	return ai.ModelsRefreshResult{Aborted: result.Aborted || ctx.Err() != nil, Errors: errors}, nil
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

// GetCachePrice implements ModelPriceSource using the model catalogue's
// cache-read price (dollars per million tokens).
func (r *ModelRuntime) GetCachePrice(provider string, modelID string) *ModelCachePrice {
	model := r.GetModel(provider, modelID)
	if model == nil {
		return nil
	}
	if model.Cost.CacheRead <= 0 {
		return nil
	}
	return &ModelCachePrice{CacheRead: model.Cost.CacheRead}
}
