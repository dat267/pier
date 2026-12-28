package oauth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/ai"
)

// McpOAuthState is the persisted OAuth state for one server (upstream
// McpOAuthState).
type McpOAuthState struct {
	ServerURL         string
	ClientInformation *OAuthClientInformationFull
	Tokens            *OAuthTokens
	// TokensExpireAt is when the access token expires, in milliseconds
	// since the epoch, from `expires_in` at the time it was saved.
	TokensExpireAt *int64
	CodeVerifier   *string
	OAuthState     *string
	Discovery      *OAuthDiscoveryState
}

// McpOAuthStateStore persists the state (upstream McpOAuthStateStore).
type McpOAuthStateStore interface {
	Load(ctx context.Context) (*McpOAuthState, error)
	Save(ctx context.Context, state *McpOAuthState) error
}

// MemoryOAuthStateStore keeps one copy in memory (upstream
// MemoryOAuthStateStore).
type MemoryOAuthStateStore struct {
	mu    sync.Mutex
	value *McpOAuthState
}

// Load returns a deep copy of the stored state.
func (s *MemoryOAuthStateStore) Load(context.Context) (*McpOAuthState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.value == nil {
		return nil, nil
	}
	return cloneState(s.value), nil
}

// Save stores a deep copy.
func (s *MemoryOAuthStateStore) Save(_ context.Context, state *McpOAuthState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.value = cloneState(state)
	return nil
}

// cloneState deep-copies the state (upstream structuredClone).
func cloneState(state *McpOAuthState) *McpOAuthState {
	out := &McpOAuthState{ServerURL: state.ServerURL}
	if state.ClientInformation != nil {
		enc, _ := ai.MarshalJSON(state.ClientInformation)
		var client OAuthClientInformationFull
		_ = json.Unmarshal(enc, &client)
		out.ClientInformation = &client
	}
	if state.Tokens != nil {
		tokens := *state.Tokens
		if tokens.Scope != nil {
			scope := *tokens.Scope
			tokens.Scope = &scope
		}
		if tokens.RefreshToken != nil {
			refresh := *tokens.RefreshToken
			tokens.RefreshToken = &refresh
		}
		if tokens.IDToken != nil {
			id := *tokens.IDToken
			tokens.IDToken = &id
		}
		if tokens.ExpiresIn != nil {
			expires := *tokens.ExpiresIn
			tokens.ExpiresIn = &expires
		}
		out.Tokens = &tokens
	}
	if state.TokensExpireAt != nil {
		expire := *state.TokensExpireAt
		out.TokensExpireAt = &expire
	}
	if state.CodeVerifier != nil {
		verifier := *state.CodeVerifier
		out.CodeVerifier = &verifier
	}
	if state.OAuthState != nil {
		oauthState := *state.OAuthState
		out.OAuthState = &oauthState
	}
	if state.Discovery != nil {
		discovery := *state.Discovery
		if discovery.ResourceMetadataURL != nil {
			resourceURL := *discovery.ResourceMetadataURL
			discovery.ResourceMetadataURL = &resourceURL
		}
		if discovery.AuthorizationServerMetadata != nil {
			metadata := *discovery.AuthorizationServerMetadata
			metadata.ScopesSupported = slices.Clone(metadata.ScopesSupported)
			metadata.ResponseTypesSupported = slices.Clone(metadata.ResponseTypesSupported)
			metadata.GrantTypesSupported = slices.Clone(metadata.GrantTypesSupported)
			metadata.TokenEndpointAuthMethodsSupported = slices.Clone(metadata.TokenEndpointAuthMethodsSupported)
			metadata.CodeChallengeMethodsSupported = slices.Clone(metadata.CodeChallengeMethodsSupported)
			if metadata.RegistrationEndpoint != nil {
				endpoint := *metadata.RegistrationEndpoint
				metadata.RegistrationEndpoint = &endpoint
			}
			if metadata.ClientIDMetadataDocumentSupported != nil {
				supported := *metadata.ClientIDMetadataDocumentSupported
				metadata.ClientIDMetadataDocumentSupported = &supported
			}
			if metadata.AuthorizationResponseIssParameterSupported != nil {
				supported := *metadata.AuthorizationResponseIssParameterSupported
				metadata.AuthorizationResponseIssParameterSupported = &supported
			}
			metadata.Extra = maps.Clone(metadata.Extra)
			for key, raw := range metadata.Extra {
				metadata.Extra[key] = slices.Clone(raw)
			}
			discovery.AuthorizationServerMetadata = &metadata
		}
		if discovery.ResourceMetadata != nil {
			metadata := *discovery.ResourceMetadata
			metadata.AuthorizationServers = slices.Clone(metadata.AuthorizationServers)
			metadata.ScopesSupported = slices.Clone(metadata.ScopesSupported)
			metadata.Extra = maps.Clone(metadata.Extra)
			for key, raw := range metadata.Extra {
				metadata.Extra[key] = slices.Clone(raw)
			}
			discovery.ResourceMetadata = &metadata
		}
		out.Discovery = &discovery
	}
	return out
}

// McpOAuthProviderOptions configure the default provider (upstream
// McpOAuthProviderOptions).
type McpOAuthProviderOptions struct {
	ServerURL      string
	RedirectURL    string
	ClientMetadata OAuthClientMetadata
	// ClientMetadataDocument chooses a Client ID Metadata Document instead of
	// dynamic registration (upstream clientMetadataDocument).
	ClientMetadataDocument func(metadata *AuthorizationServerMetadata) *OAuthClientMetadataDocument
	ClientID               string
	ClientSecret           string
	Store                  McpOAuthStateStore
	OnRedirect             func(ctx context.Context, url string) error
	// Fetch carries the provider's HTTP requests; the auth adapter uses it for
	// a refresh before the token expires (pi v1.11.0 05ef087bc
	// createMcpAuthProvider fetch). A refresh after a 401 uses the transport's
	// own fetch instead.
	Fetch McpFetch
}

// McpOAuthProvider is the default stateful provider for one exact MCP server
// URL; applications inject durable storage if needed (upstream
// McpOAuthProvider).
type McpOAuthProvider struct {
	// redirectURL is the loopback redirect (upstream's redirectUrl
	// property; a Go field cannot share the interface method's name).
	redirectURL string
	// Metadata is the effective RFC 7591 client metadata with the defaults
	// applied (upstream's clientMetadata property).
	Metadata         OAuthClientMetadata
	metadataDocument func(metadata *AuthorizationServerMetadata) *OAuthClientMetadataDocument
	serverURL        string
	configuredClient *OAuthClientInformationFull
	store            McpOAuthStateStore
	onRedirect       func(ctx context.Context, url string) error
	fetch            McpFetch

	// writes serializes state updates against loads, mirroring upstream's
	// promise chain.
	writesMu sync.Mutex
}

func canonicalMcpServerURL(raw string) string {
	parsed, err := parseHTTPURL(raw)
	if err != nil {
		return raw
	}
	hostname := normalizeURLHost(parsed.Hostname())
	port := parsed.Port()
	// The port is compared by value: WHATWG parses the digits, so `:0443` on
	// https is the default port and `new URL` drops it (D848).
	if (parsed.Scheme == "http" && isDefaultPort(parsed, "80")) ||
		(parsed.Scheme == "https" && isDefaultPort(parsed, "443")) {
		port = ""
	} else {
		port = normalizeSerializedPort(port)
	}
	if port != "" {
		parsed.Host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		parsed.Host = "[" + hostname + "]"
	} else {
		parsed.Host = hostname
	}
	if parsed.Path == "" {
		parsed.Path = "/"
	}
	return parsed.String()
}

// NewMcpOAuthProvider builds the provider; the client metadata gets the
// RFC 7591 defaults (redirect_uris, grant_types, response_types, and the
// auth method from the secret's presence).
func NewMcpOAuthProvider(options McpOAuthProviderOptions) *McpOAuthProvider {
	options.ServerURL = canonicalMcpServerURL(options.ServerURL)
	metadata := options.ClientMetadata
	if metadata.RedirectURIs == nil {
		metadata.RedirectURIs = []string{options.RedirectURL}
	}
	if metadata.GrantTypes == nil {
		metadata.GrantTypes = []string{"authorization_code", "refresh_token"}
	}
	if metadata.ResponseTypes == nil {
		metadata.ResponseTypes = []string{"code"}
	}
	if metadata.TokenEndpointAuthMethod == nil {
		method := ClientAuthNone
		if options.ClientSecret != "" {
			method = ClientAuthSecretPost
		}
		metadata.TokenEndpointAuthMethod = &method
	}
	store := options.Store
	if store == nil {
		store = &MemoryOAuthStateStore{}
	}
	var configuredClient *OAuthClientInformationFull
	if options.ClientID != "" {
		configuredClient = &OAuthClientInformationFull{ClientID: options.ClientID}
		if options.ClientSecret != "" {
			secret := options.ClientSecret
			configuredClient.ClientSecret = &secret
		}
	}
	return &McpOAuthProvider{
		redirectURL:      options.RedirectURL,
		Metadata:         metadata,
		metadataDocument: options.ClientMetadataDocument,
		serverURL:        options.ServerURL,
		configuredClient: configuredClient,
		store:            store,
		onRedirect:       options.OnRedirect,
		fetch:            options.Fetch,
	}
}

// RedirectURL returns the loopback redirect (upstream's redirectUrl
// property).
func (p *McpOAuthProvider) RedirectURL() string { return p.redirectURL }

// Fetch returns the configured fetch for proactive token refreshes, or nil
// for the default network client (pi v1.11.0 05ef087bc).
func (p *McpOAuthProvider) Fetch() McpFetch { return p.fetch }

// AddClientAuthentication returns nil: the provider applies the default
// auth selection (upstream McpOAuthProvider has no override).
func (p *McpOAuthProvider) AddClientAuthentication() AddClientAuthentication { return nil }

// ClientMetadata returns the effective client metadata (upstream's
// clientMetadata property).
func (p *McpOAuthProvider) ClientMetadata() OAuthClientMetadata { return p.Metadata }

// ClientMetadataDocument delegates to the configured chooser, or nil to
// register dynamically (upstream clientMetadataDocument).
func (p *McpOAuthProvider) ClientMetadataDocument(metadata *AuthorizationServerMetadata) *OAuthClientMetadataDocument {
	if p.metadataDocument == nil {
		return nil
	}
	return p.metadataDocument(metadata)
}

// State returns the pending oauth state parameter, generating it on first
// use (upstream state).
func (p *McpOAuthProvider) State(ctx context.Context) (string, error) {
	state, err := p.load(ctx)
	if err != nil {
		return "", err
	}
	if state.OAuthState != nil && *state.OAuthState != "" {
		return *state.OAuthState, nil
	}
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	value := hex.EncodeToString(bytes)
	if err := p.update(ctx, func(next *McpOAuthState) { next.OAuthState = &value }); err != nil {
		return "", err
	}
	return value, nil
}

// ClientInformation returns the configured or registered client (upstream
// clientInformation).
func (p *McpOAuthProvider) ClientInformation(ctx context.Context) (*OAuthClientInformationFull, error) {
	if p.configuredClient != nil {
		return p.configuredClient, nil
	}
	state, err := p.load(ctx)
	if err != nil {
		return nil, err
	}
	if state.ClientInformation == nil {
		return nil, nil
	}
	return state.ClientInformation, nil
}

// SaveClientInformation stores a dynamic registration (upstream
// saveClientInformation); the configured client is never overwritten.
func (p *McpOAuthProvider) SaveClientInformation(ctx context.Context, information *OAuthClientInformationFull) error {
	if p.configuredClient != nil {
		return nil
	}
	return p.update(ctx, func(next *McpOAuthState) { next.ClientInformation = information })
}

// TokenExpiry returns the stored access token and when it expires, if the state
// records an expiry. It is the read the proactive refresh needs, which the
// OAuthClientProvider surface does not expose because upstream reaches
// `state.tokensExpireAt` directly.
func (p *McpOAuthProvider) TokenExpiry(ctx context.Context) (*int64, string, bool) {
	state, err := p.load(ctx)
	if err != nil || state == nil || state.Tokens == nil || state.TokensExpireAt == nil {
		return nil, "", false
	}
	expire := *state.TokensExpireAt
	return &expire, state.Tokens.AccessToken, true
}

// Tokens returns the stored tokens (upstream tokens).
func (p *McpOAuthProvider) Tokens(ctx context.Context) (*OAuthTokens, error) {
	state, err := p.load(ctx)
	if err != nil {
		return nil, err
	}
	return state.Tokens, nil
}

// SaveTokens stores tokens and derives the expiry (upstream saveTokens).
func (p *McpOAuthProvider) SaveTokens(ctx context.Context, tokens *OAuthTokens) error {
	return p.update(ctx, func(next *McpOAuthState) {
		next.Tokens = tokens
		if tokens.ExpiresIn == nil {
			next.TokensExpireAt = nil
		} else {
			expire := mcpOAuthExpiryUnixMillis(time.Now().UnixMilli(), *tokens.ExpiresIn)
			next.TokensExpireAt = &expire
		}
	})
}

// mcpOAuthExpiryUnixMillis stores the JS-style token expiry in Go's int64 range.
// D328: saturate extreme lifetimes so far-future/past expiries do not wrap across zero.
func mcpOAuthExpiryUnixMillis(nowUnixMillis int64, expiresInSeconds float64) int64 {
	expiresAt := float64(nowUnixMillis) + expiresInSeconds*1000
	if math.IsNaN(expiresAt) || expiresAt >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	if expiresAt <= float64(math.MinInt64) {
		return math.MinInt64
	}
	return int64(expiresAt)
}

// RedirectToAuthorization hands the authorization URL to the application
// (upstream redirectToAuthorization).
func (p *McpOAuthProvider) RedirectToAuthorization(ctx context.Context, url string) error {
	return p.onRedirect(ctx, url)
}

// SaveCodeVerifier stores the PKCE verifier (upstream saveCodeVerifier).
func (p *McpOAuthProvider) SaveCodeVerifier(ctx context.Context, verifier string) error {
	return p.update(ctx, func(next *McpOAuthState) { next.CodeVerifier = &verifier })
}

// CodeVerifier returns the stored verifier (upstream codeVerifier).
func (p *McpOAuthProvider) CodeVerifier(ctx context.Context) (string, error) {
	state, err := p.load(ctx)
	if err != nil {
		return "", err
	}
	// provider.ts:126 tests the stored value for truthiness, so an empty
	// verifier counts as missing; returning it would send `code_verifier=`.
	if state.CodeVerifier == nil || *state.CodeVerifier == "" {
		return "", errors.New("No OAuth PKCE code verifier is stored")
	}
	return *state.CodeVerifier, nil
}

// InvalidateCredentials clears the named credentials (upstream
// invalidateCredentials).
func (p *McpOAuthProvider) InvalidateCredentials(ctx context.Context, kind string) error {
	return p.update(ctx, func(next *McpOAuthState) {
		if kind == "all" || kind == "client" {
			next.ClientInformation = nil
		}
		if kind == "all" || kind == "tokens" {
			next.Tokens = nil
			next.TokensExpireAt = nil
		}
		if kind == "all" || kind == "verifier" {
			next.CodeVerifier = nil
		}
		if kind == "all" || kind == "discovery" {
			next.Discovery = nil
		}
		if kind == "all" {
			next.OAuthState = nil
		}
	})
}

// SaveDiscoveryState caches discovery (upstream saveDiscoveryState).
func (p *McpOAuthProvider) SaveDiscoveryState(ctx context.Context, discovery *OAuthDiscoveryState) error {
	return p.update(ctx, func(next *McpOAuthState) { next.Discovery = discovery })
}

// DiscoveryState returns the cached discovery (upstream discoveryState).
func (p *McpOAuthProvider) DiscoveryState(ctx context.Context) (*OAuthDiscoveryState, error) {
	state, err := p.load(ctx)
	if err != nil {
		return nil, err
	}
	return state.Discovery, nil
}

func (p *McpOAuthProvider) load(ctx context.Context) (*McpOAuthState, error) {
	p.writesMu.Lock()
	defer p.writesMu.Unlock()
	state, err := p.store.Load(ctx)
	if err != nil {
		return nil, err
	}
	return p.own(state), nil
}

// update serializes a load-modify-save against concurrent writers.
func (p *McpOAuthProvider) update(ctx context.Context, mutate func(*McpOAuthState)) error {
	p.writesMu.Lock()
	defer p.writesMu.Unlock()
	state, err := p.store.Load(ctx)
	if err != nil {
		return err
	}
	next := p.own(state)
	mutate(next)
	return p.store.Save(ctx, next)
}

// own ignores stored state for another server URL so credentials never leak
// across servers.
func (p *McpOAuthProvider) own(state *McpOAuthState) *McpOAuthState {
	if state != nil && state.ServerURL == p.serverURL {
		return state
	}
	return &McpOAuthState{ServerURL: p.serverURL}
}
