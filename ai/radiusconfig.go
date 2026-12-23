package ai

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/internal/jsnum"
	"github.com/dat267/pier/internal/whatwgurl"
)

// Port of providers/radius-config.ts and providers/radius.ts.

// DefaultRadiusGateway is the hosted Radius gateway.
const DefaultRadiusGateway = "https://radius.pi.dev"

// RadiusGatewayModel is one gateway catalog model.
type RadiusGatewayModel struct {
	ID               string
	Name             string
	Reasoning        bool
	ThinkingLevelMap map[string]*string
	Input            []string
	Cost             ModelCost
	ContextWindow    int64
	MaxTokens        int64
}

// RadiusGatewayConfig is the gateway's model catalogue.
type RadiusGatewayConfig struct {
	BaseURL      string
	DefaultModel string
	Models       []RadiusGatewayModel
}

// RadiusCredentialConfigKey is the credential extra field holding the cached
// gateway config (upstream RadiusOAuthCredential.gatewayConfig).
const RadiusCredentialConfigKey = "gatewayConfig"

// RadiusCredentialGatewayKey is the credential extra field holding the origin
// of the gateway that issued the tokens (upstream RadiusOAuthCredential.gateway).
const RadiusCredentialGatewayKey = "gateway"

// NormalizeRadiusGatewayURL normalizes a gateway URL.
// radiusGatewayOrigin returns the gateway's origin as URL.origin does.
func radiusGatewayOrigin(gateway string) string {
	parsed, err := url.Parse(gateway)
	if err != nil {
		return ""
	}
	return whatwgurl.Origin(parsed)
}

// AssertRadiusCredentialGateway refuses a credential issued by another gateway
// than gateway, so its tokens are never sent to this one. A credential without
// a recorded gateway passes: it predates the record.
func AssertRadiusCredentialGateway(credential *OAuthCredential, gateway string) error {
	if credential == nil {
		return errCredentialRequired
	}
	raw, present := credential.Extra[RadiusCredentialGatewayKey]
	if !present {
		return nil
	}
	issuer := string(raw)
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		issuer = text
	} else if string(raw) == "null" {
		issuer = "null"
	}
	origin := radiusGatewayOrigin(gateway)
	if issuer != origin {
		return fmt.Errorf("This Radius sign-in is from %s, not %s. Sign in to Radius again.", issuer, origin)
	}
	return nil
}

func NormalizeRadiusGatewayURL(value string) string {
	withScheme := value
	if !strings.HasPrefix(strings.ToLower(value), "http://") && !strings.HasPrefix(strings.ToLower(value), "https://") {
		withScheme = "https://" + value
	}
	return strings.TrimRight(withScheme, "/")
}

// sanitizeRadiusGatewayConfig validates and copies a gateway config
// (upstream sanitizeRadiusGatewayConfig).
func sanitizeRadiusGatewayConfig(raw map[string]any) *RadiusGatewayConfig {
	if raw == nil {
		return nil
	}
	baseURL, ok := raw["baseUrl"].(string)
	if !ok {
		return nil
	}
	modelsRaw, ok := raw["models"].([]any)
	if !ok {
		return nil
	}
	config := &RadiusGatewayConfig{BaseURL: baseURL}
	if defaultModel, ok := raw["defaultModel"].(string); ok {
		config.DefaultModel = defaultModel
	}
	for _, entry := range modelsRaw {
		record, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		model, ok := radiusGatewayModelFromMap(record)
		if !ok {
			continue
		}
		config.Models = append(config.Models, model)
	}
	return config
}

// radiusGatewayModelFromMap validates one catalog model entry.
func radiusGatewayModelFromMap(record map[string]any) (RadiusGatewayModel, bool) {
	id, hasID := record["id"].(string)
	name, hasName := record["name"].(string)
	reasoning, hasReasoning := record["reasoning"].(bool)
	input, hasInput := record["input"].([]any)
	contextWindow, hasContext := record["contextWindow"].(float64)
	maxTokens, hasMax := record["maxTokens"].(float64)
	costRecord, hasCost := record["cost"].(map[string]any)
	if !hasID || !hasName || !hasReasoning || !hasInput || !hasContext || !hasMax || !hasCost {
		return RadiusGatewayModel{}, false
	}
	model := RadiusGatewayModel{
		ID: id, Name: name, Reasoning: reasoning,
		Cost:          radiusCostFromMap(costRecord),
		ContextWindow: jsnum.ToInt64(contextWindow),
		MaxTokens:     jsnum.ToInt64(maxTokens),
	}
	for _, item := range input {
		if text, ok := item.(string); ok {
			model.Input = append(model.Input, text)
		}
	}
	if thinking, ok := record["thinkingLevelMap"].(map[string]any); ok {
		model.ThinkingLevelMap = map[string]*string{}
		for level, value := range thinking {
			if text, ok := value.(string); ok {
				copied := text
				model.ThinkingLevelMap[level] = &copied
			} else if value == nil {
				model.ThinkingLevelMap[level] = nil
			}
		}
	}
	return model, true
}

func radiusCostFromMap(record map[string]any) ModelCost {
	cost := ModelCost{}
	read := func(values map[string]any, key string) float64 {
		if value, ok := values[key].(float64); ok {
			return value
		}
		return 0
	}
	cost.Input = read(record, "input")
	cost.Output = read(record, "output")
	cost.CacheRead = read(record, "cacheRead")
	cost.CacheWrite = read(record, "cacheWrite")
	if rawTiers, ok := record["tiers"].([]any); ok {
		for _, rawTier := range rawTiers {
			tierRecord, ok := rawTier.(map[string]any)
			if !ok {
				continue
			}
			threshold, ok := tierRecord["inputTokensAbove"].(float64)
			if !ok {
				continue
			}
			cost.Tiers = append(cost.Tiers, ModelCostTier{
				InputTokensAbove: jsnum.ToInt64(threshold),
				Input:            read(tierRecord, "input"),
				Output:           read(tierRecord, "output"),
				CacheRead:        read(tierRecord, "cacheRead"),
				CacheWrite:       read(tierRecord, "cacheWrite"),
			})
		}
	}
	return cost
}

// GetRadiusCredentialConfig reads the cached gateway config from a credential.
func GetRadiusCredentialConfig(credential *OAuthCredential) *RadiusGatewayConfig {
	if credential == nil || credential.Extra == nil {
		return nil
	}
	raw, ok := credential.Extra[RadiusCredentialConfigKey]
	if !ok {
		return nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		// The stored credential's config may carry a number outside float64
		// range that sanitizeRadiusGatewayConfig never reads, which
		// encoding/json rejects document-wide (D840).
		record, ok := parseJavaScriptRecord(raw)
		if !ok {
			return nil
		}
		parsed = record
	}
	return sanitizeRadiusGatewayConfig(parsed)
}

// GetRadiusModelsFromConfig turns a gateway config into provider models.
func GetRadiusModelsFromConfig(providerID string, config *RadiusGatewayConfig) []*Model {
	if config == nil {
		return nil
	}
	models := make([]*Model, 0, len(config.Models))
	for _, entry := range config.Models {
		models = append(models, &Model{
			ID:               entry.ID,
			Name:             entry.Name,
			API:              APIPiMessages,
			Provider:         providerID,
			BaseURL:          config.BaseURL,
			Reasoning:        entry.Reasoning,
			ThinkingLevelMap: entry.ThinkingLevelMap,
			Input:            entry.Input,
			Cost:             entry.Cost,
			ContextWindow:    entry.ContextWindow,
			MaxTokens:        entry.MaxTokens,
		})
	}
	return models
}

// GetRadiusModels returns the legacy cached catalogue from a credential.
func GetRadiusModels(providerID string, credential *OAuthCredential) []*Model {
	return GetRadiusModelsFromConfig(providerID, GetRadiusCredentialConfig(credential))
}

func truncateHTTPBody(body string) string {
	trimmed := JSTrim(body)
	if JSLength(trimmed) > 512 {
		return ownedJSSlice(trimmed, 0, 512) + "…"
	}
	return trimmed
}

// LoadRadiusGatewayConfig fetches the gateway model catalogue (upstream
// loadRadiusGatewayConfig). The gateway is overridable for tests.
func LoadRadiusGatewayConfig(ctx context.Context, gateway, apiKey string) (*RadiusGatewayConfig, error) {
	requestURL, err := radiusGatewayEndpointURL(gateway, "/v1/config")
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("accept", "application/json")
	if apiKey != "" {
		request.Header.Set("authorization", "Bearer "+apiKey)
	}
	response, err := doBoundedRequest(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, readErr := readCappedDocument(response.Body, oauthDocumentBodyLimit)
	// The reference rejects `!response.ok`, which also covers 1xx and 3xx.
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("Could not load Radius config from %s: %d: %s",
			gateway, response.StatusCode, truncateHTTPBody(string(raw)))
	}
	if readErr != nil {
		return nil, readErr
	}
	if !json.Valid(raw) {
		// D867: malformed JSON surfaces the Go decoder error, not the
		// invalid-config message used for valid JSON with the wrong shape.
		var rawMessage json.RawMessage
		return nil, json.Unmarshal(raw, &rawMessage)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		// encoding/json rejects a document holding a number outside float64
		// range, where the reference's `response.json()` keeps an Infinity that
		// sanitizeRadiusGatewayConfig never reads. One unread member must not
		// discard the whole catalogue (D840).
		record, ok := parseJavaScriptRecord(raw)
		if !ok {
			return nil, fmt.Errorf("Invalid Radius config from %s", gateway)
		}
		parsed = record
	}
	config := sanitizeRadiusGatewayConfig(parsed)
	if config == nil {
		return nil, fmt.Errorf("Invalid Radius config from %s", gateway)
	}
	return config, nil
}

// RadiusProviderOptions configure the Radius provider.
type RadiusProviderOptions struct {
	ID      string
	Name    string
	Gateway string
	// Product is the app signing in, as Radius names its products (pi-roam);
	// Radius decides what its new accounts are offered.
	Product string
	// Streams supplies the pi-messages API implementation; nil leaves the
	// provider without streams, so the caller must supply one.
	Streams ProviderStreams
}

// RadiusProvider builds the Radius gateway provider with a persisted,
// dynamically refreshed catalogue (upstream radiusProvider).
func RadiusProvider(options RadiusProviderOptions) *Provider {
	id := cmp.Or(options.ID, "radius")
	name := cmp.Or(options.Name, "Radius")
	gateway := NormalizeRadiusGatewayURL(options.Gateway)
	if options.Gateway == "" {
		gateway = NormalizeRadiusGatewayURL(DefaultRadiusGateway)
	}

	// Radius is a dynamic provider: its catalogue is persisted and refreshed
	// rather than read from the generated catalog, so the provider is built
	// directly (upstream returns an object literal with getModels/refreshModels
	// closures over the gateway's cache). The default gateway still ships the
	// generated catalog as a cold-start baseline; a fetched or cached catalogue
	// replaces it (upstream baselineModels).
	var baselineModels []*Model
	if gateway == NormalizeRadiusGatewayURL(DefaultRadiusGateway) {
		for _, model := range GetBuiltinModels("radius") {
			cloned := *model
			cloned.Provider = id
			baselineModels = append(baselineModels, &cloned)
		}
	}
	cache := &radiusModelCache{}
	return &Provider{
		ID:   id,
		Name: name,
		Auth: ProviderAuth{
			APIKey: EnvApiKeyAuth("Radius API key", []string{"RADIUS_API_KEY"}),
			OAuth:  CreateRadiusOAuth(RadiusOAuthOptions{Name: name, Gateway: gateway, Product: options.Product}),
		},
		getModels:         func() []*Model { return cache.get(baselineModels) },
		GetDefaultModelID: cache.getDefaultModelID,
		RefreshModels: func(refresh *RefreshModelsContext) error {
			return refreshRadiusModels(id, gateway, cache, refresh)
		},
		streamsFor: func(model *Model) ProviderStreams { return options.Streams },
		ChatApis:   []string{APIPiMessages},
	}
}

// radiusModelCache holds one provider's refreshed catalogue (upstream closes
// over a local `models` binding). hasData distinguishes a refreshed empty
// catalogue (an organization that disabled every model) from "not refreshed
// yet", where the default gateway falls back to the shipped baseline.
type radiusModelCache struct {
	mu           sync.Mutex
	models       []*Model
	hasData      bool
	defaultModel string
}

func (c *radiusModelCache) get(baseline []*Model) []*Model {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasData {
		return c.models
	}
	return baseline
}

func (c *radiusModelCache) getDefaultModelID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.defaultModel
}

// start clears the account recommendation and restores any stored catalog.
// A disk catalog can belong to a previous account, so only a successful
// authenticated refresh may recommend a default (1fdd6b30f).
func (c *radiusModelCache) start(restored []*Model, restore bool) {
	c.mu.Lock()
	if restore {
		c.models = restored
		c.hasData = true
	}
	c.defaultModel = ""
	c.mu.Unlock()
}

func (c *radiusModelCache) set(models []*Model, defaultModel string) {
	c.mu.Lock()
	c.models = models
	c.hasData = true
	c.defaultModel = defaultModel
	c.mu.Unlock()
}

// refreshRadiusModels implements the provider's dynamic catalogue refresh.
func refreshRadiusModels(id, gateway string, cache *radiusModelCache, refresh *RefreshModelsContext) error {
	origin := radiusGatewayOrigin(gateway)
	var restored []*Model
	restore := refresh.Stored != nil && refresh.Stored.Source == origin
	if restore {
		for _, model := range refresh.Stored.Models {
			if model.Provider == id {
				restored = append(restored, model)
			}
		}
	}
	published := refresh.Publish(ModelsPublication{Update: func() { cache.start(restored, restore) }})
	if !published {
		return nil
	}

	if !refresh.AllowNetwork {
		return nil
	}
	ctx := refresh.Ctx
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	if refresh.Credential != nil && refresh.Credential.Type == CredentialOAuth {
		if err := AssertRadiusCredentialGateway(refresh.Credential.OAuth, gateway); err != nil {
			return NewModelsError(ErrCodeOAuth, fmt.Sprintf("Model refresh failed for %s", id), err)
		}
	}
	apiKey := ""
	if refresh.Credential != nil {
		if refresh.Credential.Type == CredentialOAuth && refresh.Credential.OAuth != nil {
			apiKey = refresh.Credential.OAuth.Access
		} else if refresh.Credential.APIKey != nil {
			apiKey = refresh.Credential.APIKey.Key
		}
	}
	if apiKey == "" {
		return nil
	}
	config, err := LoadRadiusGatewayConfig(ctx, gateway, apiKey)
	if err != nil {
		return err
	}
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	refreshed := GetRadiusModelsFromConfig(id, config)
	checkedAt := time.Now().UnixMilli()
	refresh.Publish(ModelsPublication{
		Persist: &ModelsStoreEntry{Models: refreshed, CheckedAt: &checkedAt, Source: origin},
		Update:  func() { cache.set(refreshed, config.DefaultModel) },
	})
	return nil
}

// CreateRadiusOAuth is declared in the OAuth file.
