package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Port of packages/ai/src/auth/types.ts, helpers.ts, credential-store.ts,
// context.ts, and resolve.ts. Upstream's async surface (Promise-based, for
// browser bundling) maps to synchronous Go with context.Context for abort.

// ModelAuth is request auth for a single model request. If a value cannot be
// expressed as APIKey, Headers, or BaseURL, it is provider config, not auth.
type ModelAuth struct {
	APIKey  string          `json:"apiKey,omitempty"`
	Headers ProviderHeaders `json:"headers,omitempty"`
	BaseURL string          `json:"baseUrl,omitempty"`
}

// CredentialType discriminates credentials.
type CredentialType = string

const (
	CredentialAPIKey CredentialType = "api_key"
	CredentialOAuth  CredentialType = "oauth"
)

// ApiKeyCredential is a stored api-key credential. Env holds provider-scoped
// environment/config values such as Cloudflare account/gateway ids.
type ApiKeyCredential struct {
	Key string      `json:"key,omitempty"`
	Env ProviderEnv `json:"env,omitempty"`
	// KeyPresent and EnvPresent keep a present empty member ("key": "",
	// "env": {}): the reference writes JSON.stringify(data), which drops only
	// undefined, while omitempty would drop both (D545). A non-empty Key or Env
	// implies presence, so only the empty forms need the flag.
	KeyPresent bool
	EnvPresent bool
}

// NewApiKeyCredential builds a credential whose key member is present, even when
// the key is empty.
func NewApiKeyCredential(key string) *ApiKeyCredential {
	return &ApiKeyCredential{Key: key, KeyPresent: true}
}

// OAuthCredentials is OAuth token data returned by extension compatibility flows.
type OAuthCredentials struct {
	Refresh string                     `json:"refresh"`
	Access  string                     `json:"access"`
	Expires int64                      `json:"expires"` // Unix ms
	Extra   map[string]json.RawMessage `json:"-"`
}

// OAuthCredential is a stored canonical OAuth credential.
type OAuthCredential struct {
	OAuthCredentials
}

// Credential is one type-tagged credential per provider — the shape of
// today's auth.json.
type Credential struct {
	Type CredentialType `json:"type"`
	// Exactly one of the following arms is populated per Type.
	APIKey *ApiKeyCredential
	OAuth  *OAuthCredential
}

func (c *Credential) MarshalJSON() ([]byte, error) {
	switch c.Type {
	case CredentialAPIKey:
		keyPresent := c.APIKey != nil && (c.APIKey.KeyPresent || c.APIKey.Key != "")
		envPresent := c.APIKey != nil && (c.APIKey.EnvPresent || len(c.APIKey.Env) > 0)
		var buf []byte
		buf = append(buf, `{"type":"api_key"`...)
		if keyPresent {
			enc, err := MarshalJSON(c.APIKey.Key)
			if err != nil {
				return nil, err
			}
			buf = append(buf, `,"key":`...)
			buf = append(buf, enc...)
		}
		if envPresent {
			enc, err := MarshalJSON(c.APIKey.Env)
			if err != nil {
				return nil, err
			}
			buf = append(buf, `,"env":`...)
			buf = append(buf, enc...)
		}
		return append(buf, '}'), nil
	case CredentialOAuth:
		// Rebuild in field order: type first, then refresh/access/expires,
		// then extra keys sorted for determinism.
		var buf []byte
		buf = append(buf, '{')
		buf = append(buf, `"type":"oauth","refresh":`...)
		enc, err := MarshalJSON(c.OAuth.Refresh)
		if err != nil {
			return nil, err
		}
		buf = append(buf, enc...)
		buf = append(buf, `,"access":`...)
		enc, err = MarshalJSON(c.OAuth.Access)
		if err != nil {
			return nil, err
		}
		buf = append(buf, enc...)
		buf = append(buf, `,"expires":`...)
		enc, err = MarshalJSON(c.OAuth.Expires)
		if err != nil {
			return nil, err
		}
		buf = append(buf, enc...)
		// Extra keys in sorted order for determinism (upstream preserves
		// insertion order; Go callers should not depend on extra ordering).
		var keys []string
		for k := range c.OAuth.Extra {
			keys = append(keys, k)
		}
		sortStrings(keys)
		for _, k := range keys {
			if k == "type" || k == "refresh" || k == "access" || k == "expires" {
				continue
			}
			enc, err := MarshalJSON(k)
			if err != nil {
				return nil, err
			}
			buf = append(buf, ',')
			buf = append(buf, enc...)
			buf = append(buf, ':')
			buf = append(buf, c.OAuth.Extra[k]...)
		}
		buf = append(buf, '}')
		return buf, nil
	default:
		return nil, fmt.Errorf("ai: unknown credential type %q", c.Type)
	}
}

// sortStrings orders s by byte value, as the hand-written insertion sort it
// replaces did.
func sortStrings(s []string) { slices.Sort(s) }

func (c *Credential) UnmarshalJSON(data []byte) error {
	var probe struct {
		Type CredentialType `json:"type"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	switch probe.Type {
	case CredentialAPIKey:
		var v struct {
			Key string            `json:"key"`
			Env map[string]string `json:"env"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(data, &members); err != nil {
			return err
		}
		_, keyPresent := members["key"]
		_, envPresent := members["env"]
		c.Type = CredentialAPIKey
		c.APIKey = &ApiKeyCredential{Key: v.Key, Env: v.Env, KeyPresent: keyPresent, EnvPresent: envPresent}
	case CredentialOAuth:
		var v struct {
			Refresh string                     `json:"refresh"`
			Access  string                     `json:"access"`
			Expires int64                      `json:"expires"`
			Extra   map[string]json.RawMessage `json:"-"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		// Capture unknown keys for the index signature.
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		extra := map[string]json.RawMessage{}
		for k, val := range raw {
			switch k {
			case "type", "refresh", "access", "expires":
			default:
				extra[k] = val
			}
		}
		c.Type = CredentialOAuth
		c.OAuth = &OAuthCredential{OAuthCredentials{Refresh: v.Refresh, Access: v.Access, Expires: v.Expires, Extra: extra}}
	default:
		return fmt.Errorf("ai: unknown credential type %q", probe.Type)
	}
	return nil
}

// CredentialInfo is non-secret credential metadata for status enumeration.
type CredentialInfo struct {
	ProviderID string         `json:"providerId"`
	Type       CredentialType `json:"type"`
}

// CredentialStore is app-owned credential storage, keyed by Provider.ID, one
// credential per provider. Modify is the only write path, so every mutation
// is a serialized read-modify-write; Models.GetAuth runs OAuth refresh inside
// Modify so concurrent requests cannot double-refresh a rotated token.
//
// Error semantics: Read returns (nil, nil) for missing entries. Methods
// return errors only on storage failure; Models wraps them in ModelsError
// with code "auth".
type CredentialStore interface {
	Read(ctx context.Context, providerID string) (*Credential, error)
	// List returns stored credential metadata without resolving or exposing
	// secrets. Implementations must not execute configured API-key commands
	// while listing.
	List(ctx context.Context) ([]CredentialInfo, error)
	// Modify is the serialized write path. Fn sees the current credential
	// because correct writes (refresh, login-during-refresh) depend on it;
	// return the new credential, or nil to leave the entry unchanged.
	// Mutual exclusion per provider id, cross-process too where the backing
	// store supports it. Returns the post-write credential. Errors from fn
	// propagate.
	Modify(ctx context.Context, providerID string, fn func(current *Credential) (*Credential, error)) (*Credential, error)
	// Delete removes a credential (logout). Serialized against Modify.
	Delete(ctx context.Context, providerID string) error
}

// AuthContext is environment access for auth resolution. Injectable for tests.
// (Upstream methods are async for browser bundling; Go is synchronous.)
type AuthContext interface {
	// Env resolves an environment variable; ok is false when unset or blank.
	Env(name string) (value string, ok bool)
	// FileExists checks whether a file exists. Supports a leading ~.
	FileExists(path string) bool
}

// DefaultAuthContext is the default auth context: process environment and
// filesystem existence with ~ expansion (port of defaultProviderAuthContext).
type DefaultAuthContext struct{}

func (DefaultAuthContext) Env(name string) (string, bool) {
	value, ok := os.LookupEnv(name)
	if !ok || JSTrim(value) == "" {
		return "", false
	}
	return value, true
}

func (DefaultAuthContext) FileExists(path string) bool {
	if strings.HasPrefix(path, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		path = home + path[1:]
	}
	_, err := os.Stat(filepath.Clean(path))
	return err == nil
}

// AuthResult is the result of resolving auth for a model.
type AuthResult struct {
	Auth ModelAuth
	// Env is provider-scoped environment/config resolved from credentials
	// and ambient context.
	Env ProviderEnv
	// Source is a human-readable label for status UI: "ANTHROPIC_API_KEY",
	// "OAuth", "~/.aws/credentials".
	Source string
}

// AuthCheck reports whether a provider has complete auth configuration.
type AuthCheck struct {
	Source string
	Type   AuthType
}

// AuthType distinguishes credential kinds for login.
type AuthType = string

const (
	AuthTypeAPIKey AuthType = "api_key"
	AuthTypeOAuth  AuthType = "oauth"
)

// AuthPromptKind discriminates login prompts.
type AuthPromptKind = string

const (
	AuthPromptText       AuthPromptKind = "text"
	AuthPromptSecret     AuthPromptKind = "secret"
	AuthPromptSelect     AuthPromptKind = "select"
	AuthPromptManualCode AuthPromptKind = "manual_code"
)

// AuthPrompt is a prompt shown to the user during login.
type AuthPrompt struct {
	Type AuthPromptKind
	// Ctx is cancelled when a concurrent browser callback wins over this prompt.
	Ctx         context.Context
	Message     string
	Placeholder string
	// Select options (Type == "select").
	SelectOptions []AuthSelectOption
	// Default is the option an app may pick without asking (one of
	// SelectOptions' IDs), e.g. a browser login over a headless one; a CLI may
	// preselect it. Apps that ignore it ask as before.
	Default string
}

// AuthSelectOption is one option of a select prompt.
type AuthSelectOption struct {
	ID          string
	Label       string
	Description string
}

// AuthRedirectAcceptKind names how a login flow accepts browser redirects.
type AuthRedirectAcceptKind = string

const (
	// AuthRedirectAcceptExact accepts only the address in AuthRedirectAccepts.URI.
	AuthRedirectAcceptExact AuthRedirectAcceptKind = "exact"
	// AuthRedirectAcceptLoopback accepts any http://localhost or
	// http://127.0.0.1 address with an explicit port; with Path, only that path.
	AuthRedirectAcceptLoopback AuthRedirectAcceptKind = "loopback"
	// AuthRedirectAcceptAny accepts any https address, or a loopback address as
	// for AuthRedirectAcceptLoopback.
	AuthRedirectAcceptAny AuthRedirectAcceptKind = "any"
)

// AuthRedirectAccepts describes the addresses a login flow can send the
// browser back to, as its provider accepts them (upstream AuthRedirectAccepts).
type AuthRedirectAccepts struct {
	Type AuthRedirectAcceptKind
	URI  string
	Path string
}

// AuthRedirectRequest asks an app to catch the browser's redirect for a login
// flow (upstream AuthRedirectRequest).
type AuthRedirectRequest struct {
	Accepts AuthRedirectAccepts
	// State is the state the redirect carries; nil when the provider sends none.
	State *string
	// Ctx aborts once the flow no longer waits for the redirect (it arrived, the
	// code was pasted, the login failed or was cancelled): stop catching.
	Ctx context.Context
}

// AuthRedirect is a redirect the app catches for a login flow (upstream
// AuthRedirect).
type AuthRedirect struct {
	// URI is the address the flow puts into the authorization request; one of
	// the request's accepted addresses.
	URI string
	// Wait resolves with the full address the browser reached (with code and
	// state, or error), as a pasted redirect URL would give it. It returns an
	// error when the app can no longer catch it; the login then fails.
	Wait func() (string, error)
}

// AuthInfoLink is a link attached to an info event.
type AuthInfoLink struct {
	URL   string
	Label string
}

// AuthEventKind discriminates login flow events.
type AuthEventKind = string

const (
	AuthEventInfo       AuthEventKind = "info"
	AuthEventAuthURL    AuthEventKind = "auth_url"
	AuthEventDeviceCode AuthEventKind = "device_code"
	AuthEventProgress   AuthEventKind = "progress"
)

// AuthEvent is one login flow notification.
type AuthEvent struct {
	Type AuthEventKind
	// Info events.
	Message string
	Links   []AuthInfoLink
	// Auth URL events.
	URL          string
	Instructions string
	// Device code events. Nil confirmation options default to true, matching
	// upstream AuthEvent openBrowserOnConfirm/copyCodeOnConfirm.
	UserCode        string
	VerificationURI string
	// VerificationURIComplete is the verification address with the user code
	// already filled in, when the provider supplies one.
	VerificationURIComplete string
	OpenBrowserOnConfirm    *bool
	CopyCodeOnConfirm       *bool
	IntervalSeconds         float64
	ExpiresSeconds          int
}

// AuthInteraction serves both api-key and OAuth login flows. Prompt returns
// the entered/selected string (select returns the option id) and an error on
// cancel/abort. Ctx aborts the whole login flow.
type AuthInteraction struct {
	Ctx    context.Context
	Prompt func(prompt AuthPrompt) (string, error)
	Notify func(event AuthEvent)
	// CatchRedirect lets the app catch a browser sign-in's redirect itself, e.g.
	// on its own web server when the browser cannot reach the flow's loopback
	// listener. It returns nil when it cannot for this request; the flow then
	// listens itself, as without this member. Pasting the redirect URL stays
	// possible either way.
	CatchRedirect func(request AuthRedirectRequest) (*AuthRedirect, error)
	// GetDeviceID is the installation's stable UUID, when a flow needs an
	// agent host id (Sign in with ChatGPT).
	GetDeviceID func() string
	// AgentName is the app name used by OAuth providers that accept one.
	// Empty selects each provider's default name.
	AgentName string
}

// ApiKeyAuth is api-key auth: stored key/provider env plus ambient sources
// (env vars, AWS profiles, ADC files). Ambient-only providers omit Login.
type ApiKeyAuth struct {
	// Name is a display name, e.g. "Anthropic API key".
	Name string
	// Login is interactive setup (prompt for key/provider env). Nil =
	// ambient-only.
	Login func(interaction *AuthInteraction) (*ApiKeyCredential, error)
	// Check is an optional side-effect-free availability check. Use it when
	// Resolve may execute commands or other request-time work. Nil means
	// Models checks availability by resolving auth.
	Check func(input AuthResolveInput) (*AuthCheck, error)
	// Resolve resolves auth from the stored credential and/or ambient
	// sources, merging per field (credential.Key ?? env("..."),
	// credential.Env?.NAME ?? env("...")). Nil = not configured.
	Resolve func(input AuthResolveInput) (*AuthResult, error)
}

// AuthResolveInput is the argument to ApiKeyAuth.Check/Resolve.
type AuthResolveInput struct {
	Ctx        AuthContext
	Credential *ApiKeyCredential
	Ctx2       context.Context // upstream `signal`
}

// GoogleAIUltraClient is an app's own Google Desktop-app OAuth client,
// approved by Google for the AI Ultra plan (pi v1.10.0 e456b5e5d,
// auth/oauth/google-ai-ultra.ts). Google approves each app separately, so the
// package ships none.
type GoogleAIUltraClient struct {
	ClientID     string
	ClientSecret string
}

// OAuthAuth is OAuth auth. The Refresh/ToAuth split lets Models own the
// locked refresh pattern: Refresh produces a credential, ToAuth derives
// request auth from whatever credential ends up stored.
type OAuthAuth struct {
	// Name is a display name, e.g. "Anthropic (Claude Pro/Max)".
	Name string
	// IsSubscription reports whether access through this auth method is
	// backed by a provider subscription.
	IsSubscription bool
	// LoginLabel is the selector label for the OAuth login option.
	LoginLabel string
	// SignedInLabel is the text shown after a successful sign-in; empty means
	// the provider's "Logged in to <provider>" default (pi v1.10.0 e456b5e5d,
	// auth/types.ts).
	SignedInLabel string
	// Login runs the interactive flow.
	Login func(interaction *AuthInteraction) (*OAuthCredential, error)
	// Refresh exchanges the refresh token. Network call; returns an error on
	// failure (invalid_grant etc.). Models runs this under the store lock.
	Refresh func(ctx context.Context, credential *OAuthCredential) (*OAuthCredential, error)
	// ToAuth is side-effect-free derivation of request auth from a valid
	// credential. Covers per-credential baseUrl (GitHub Copilot).
	ToAuth func(credential *OAuthCredential) (*ModelAuth, error)
}

// The OAuth flows' shared errors: a login started without an interaction to
// prompt through, a prompt the user dismissed (upstream throws new
// Error("Login cancelled") from each flow's prompt handling), a Codex token
// without a ChatGPT account id (upstream extractAccountId), a refresh or
// auth derivation handed no credential, and a callback or pasted redirect
// without a code (upstream new Error("Missing authorization code")), and a
// callback whose state is not the one the flow sent (upstream new
// Error("OAuth state mismatch")).
var (
	errAuthInteractionRequired  = errors.New("auth interaction is required")
	errLoginCancelled           = errors.New("Login cancelled")
	errCodexAccountID           = errors.New("Failed to extract accountId from token")
	errCredentialRequired       = errors.New("credential is required")
	errMissingAuthorizationCode = errors.New("Missing authorization code")
	errOAuthStateMismatch       = errors.New("OAuth state mismatch")
)

// refreshWithToken is the Refresh of providers that exchange the stored
// refresh token alone for a new credential (upstream refresh(credential) {
// return refreshX(credential.refresh) }).
func refreshWithToken(refresh func(context.Context, string) (*OAuthCredential, error)) func(context.Context, *OAuthCredential) (*OAuthCredential, error) {
	return func(ctx context.Context, credential *OAuthCredential) (*OAuthCredential, error) {
		if credential == nil {
			return nil, errCredentialRequired
		}
		return refresh(ctx, credential.Refresh)
	}
}

// accessTokenAuth is the ToAuth of providers whose access token is the API
// key (upstream toAuth(credential) { return { apiKey: credential.access } }).
func accessTokenAuth(credential *OAuthCredential) (*ModelAuth, error) {
	if credential == nil {
		return nil, errCredentialRequired
	}
	return &ModelAuth{APIKey: credential.Access}, nil
}

// ProviderAuth is provider auth. At least one of APIKey/OAuth must be
// present: even ambient-credential providers and keyless local servers
// provide APIKey auth whose Resolve reports whether the provider is
// configured.
type ProviderAuth struct {
	APIKey *ApiKeyAuth
	OAuth  *OAuthAuth
}

// EnvApiKeyAuth is standard api-key auth: a stored credential key wins,
// otherwise the first set env var resolves. Includes a Login that prompts
// for the key (port of envApiKeyAuth).
func EnvApiKeyAuth(name string, envVars []string) *ApiKeyAuth {
	return &ApiKeyAuth{
		Name: name,
		Login: func(interaction *AuthInteraction) (*ApiKeyCredential, error) {
			if err := ctxErr(interaction.Ctx); err != nil {
				return nil, err
			}
			key, err := interaction.Prompt(AuthPrompt{Type: AuthPromptSecret, Message: "Enter " + name})
			if err != nil {
				return nil, err
			}
			if err := ctxErr(interaction.Ctx); err != nil {
				return nil, err
			}
			// D545: the reference returns `{ type, key }`, so an empty entry
			// still persists `"key": ""` rather than dropping the member.
			return NewApiKeyCredential(key), nil
		},
		Resolve: func(input AuthResolveInput) (*AuthResult, error) {
			if err := ctxErr(input.Ctx2); err != nil {
				return nil, err
			}
			if input.Credential != nil && input.Credential.Key != "" {
				return &AuthResult{
					Auth:   ModelAuth{APIKey: input.Credential.Key},
					Env:    input.Credential.Env,
					Source: "stored credential",
				}, nil
			}
			for _, envVar := range envVars {
				value, ok := input.Ctx.Env(envVar)
				if err := ctxErr(input.Ctx2); err != nil {
					return nil, err
				}
				// JS truthiness: a blank string is falsy.
				if ok && value != "" {
					return &AuthResult{Auth: ModelAuth{APIKey: value}, Source: envVar}, nil
				}
			}
			return nil, nil
		},
	}
}

func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}
