package ai

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of the Anthropic SDK's OIDC workload identity federation token
// exchange, which upstream pi delegates to the SDK for the
// ANTHROPIC_FEDERATION_* environment (commit a9424cd43). The port has no
// Anthropic SDK, so the documented RFC 7523 jwt-bearer exchange is
// implemented here.

// Anthropic workload identity federation environment variables.
const (
	AnthropicFederationRuleIDEnv  = "ANTHROPIC_FEDERATION_RULE_ID"
	AnthropicOrganizationIDEnv    = "ANTHROPIC_ORGANIZATION_ID"
	AnthropicServiceAccountIDEnv  = "ANTHROPIC_SERVICE_ACCOUNT_ID"
	AnthropicIdentityTokenFileEnv = "ANTHROPIC_IDENTITY_TOKEN_FILE"
	AnthropicWorkspaceIDEnv       = "ANTHROPIC_WORKSPACE_ID"
)

// Federation protocol constants.
const (
	FederationTokenEndpoint = "/v1/oauth/token"
	GrantTypeJWTBearer      = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	OAuthAPIBetaHeader      = "oauth-2025-04-20"
	FederationBetaHeader    = "oidc-federation-2026-04-01"
	// MaxIdentityTokenBytes is the assertion limit the token endpoint enforces.
	MaxIdentityTokenBytes = 16 * 1024
	// MaxTokenResponseBytes bounds the token endpoint response body.
	MaxTokenResponseBytes = 1 << 20
	maxErrorBodyChars     = 2000
)

// WorkloadIdentityError is a federation failure.
type WorkloadIdentityError struct {
	Message   string
	Status    int
	Body      string
	RequestID string
}

func (e *WorkloadIdentityError) Error() string { return e.Message }

// FederationConfig is one OIDC federation token exchange.
type FederationConfig struct {
	IdentityTokenFile string
	FederationRuleID  string
	OrganizationID    string
	ServiceAccountID  string
	WorkspaceID       string
	BaseURL           string
	UserAgent         string
	HTTPClient        *http.Client
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
}

// FederationToken is one exchanged access token.
type FederationToken struct {
	Token string
	// ExpiresAtUnix is the token expiry as Unix seconds.
	ExpiresAtUnix int64
}

// ResolveFederationConfig reads the federation configuration from the
// ANTHROPIC_* provider environment; ok is false unless the three required
// variables are present.
func ResolveFederationConfig(env ProviderEnv) (*FederationConfig, bool) {
	ruleID, hasRule := GetProviderEnvValue(AnthropicFederationRuleIDEnv, env)
	organization, hasOrganization := GetProviderEnvValue(AnthropicOrganizationIDEnv, env)
	tokenFile, hasFile := GetProviderEnvValue(AnthropicIdentityTokenFileEnv, env)
	if !hasRule || !hasOrganization || !hasFile {
		return nil, false
	}
	config := &FederationConfig{
		IdentityTokenFile: tokenFile, FederationRuleID: ruleID, OrganizationID: organization,
	}
	if value, present := GetProviderEnvValue(AnthropicServiceAccountIDEnv, env); present {
		config.ServiceAccountID = value
	}
	if value, present := GetProviderEnvValue(AnthropicWorkspaceIDEnv, env); present {
		config.WorkspaceID = value
	}
	return config, true
}

// RequireSecureTokenEndpoint rejects a base URL that would send the assertion
// over cleartext HTTP; loopback hosts are allowed for local development.
func RequireSecureTokenEndpoint(baseURL string) error {
	if baseURL == "" {
		return nil
	}
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return &WorkloadIdentityError{Message: fmt.Sprintf("Invalid token endpoint base URL %q: %v", baseURL, err)}
	}
	if parsed.Scheme == "https" {
		return nil
	}
	host := strings.ToLower(parsed.Hostname())
	if parsed.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1") {
		return nil
	}
	return &WorkloadIdentityError{Message: fmt.Sprintf("Refusing to send credential over non-https token endpoint %q", baseURL)}
}

// RedactSensitive returns a redacted copy of a token-endpoint response body
// for safe inclusion in an error: strings are truncated and objects keep only
// the RFC 6749 §5.2 error fields.
func RedactSensitive(body string) string {
	if body == "" {
		return ""
	}
	var parsed any
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		// The limit is a JavaScript string length, so it counts UTF-16 code units
		// and the cut uses String.prototype.slice: a surrogate pair counts as two
		// and is never split. Counting bytes split a rune and left invalid UTF-8,
		// which MarshalJSON then turned into U+FFFD; counting runes kept 1500
		// astral characters that the reference truncates (3000 units).
		length := JSLength(body)
		if length <= maxErrorBodyChars {
			return body
		}
		return JSSlice(body, 0, maxErrorBodyChars) +
			fmt.Sprintf("... <%d more chars>", length-maxErrorBodyChars)
	}
	redacted := redactValue(parsed)
	encoded, err := MarshalJSON(redacted)
	if err != nil {
		return body
	}
	return string(encoded)
}

func redactValue(value any) any {
	switch typed := value.(type) {
	case string:
		// A JSON string is parsed again. On success the recursive result is
		// stringified once here; JSON.stringify at the caller adds the outer
		// quoting. A failed parse falls back to the length-limited string.
		var parsed any
		if err := json.Unmarshal([]byte(typed), &parsed); err == nil {
			encoded, err := MarshalJSON(redactValue(parsed))
			if err == nil {
				return string(encoded)
			}
			return nil
		}
		length := JSLength(typed)
		if length <= maxErrorBodyChars {
			return typed
		}
		return JSSlice(typed, 0, maxErrorBodyChars) +
			fmt.Sprintf("... <%d more chars>", length-maxErrorBodyChars)
	case map[string]any:
		out := map[string]any{}
		for _, key := range []string{"error", "error_description", "error_uri"} {
			if entry, present := typed[key]; present {
				out[key] = entry
			}
		}
		return out
	default:
		// Arrays, numbers, booleans and null all become null in the SDK.
		return nil
	}
}

// ExchangeFederationToken exchanges the identity token for a short-lived
// Anthropic access token (RFC 7523 jwt-bearer grant).
func ExchangeFederationToken(ctx context.Context, config FederationConfig) (FederationToken, error) {
	if err := RequireSecureTokenEndpoint(config.BaseURL); err != nil {
		return FederationToken{}, err
	}
	assertion, err := readIdentityToken(config.IdentityTokenFile)
	if err != nil {
		return FederationToken{}, err
	}
	if length := JSLength(assertion); length > MaxIdentityTokenBytes {
		return FederationToken{}, &WorkloadIdentityError{Message: fmt.Sprintf(
			"Identity token is %d KiB, exceeds the 16 KiB assertion limit", (length+1023)/1024)}
	}
	body := map[string]string{
		"grant_type": GrantTypeJWTBearer, "assertion": assertion,
		"federation_rule_id": config.FederationRuleID, "organization_id": config.OrganizationID,
	}
	if config.ServiceAccountID != "" {
		body["service_account_id"] = config.ServiceAccountID
	}
	if config.WorkspaceID != "" {
		body["workspace_id"] = config.WorkspaceID
	}
	encoded, err := MarshalJSON(body)
	if err != nil {
		return FederationToken{}, err
	}
	endpoint := config.BaseURL + FederationTokenEndpoint
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return FederationToken{}, &WorkloadIdentityError{Message: fmt.Sprintf("Failed to reach token endpoint %s: %v", endpoint, err)}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("anthropic-beta", OAuthAPIBetaHeader+","+FederationBetaHeader)
	userAgent := cmp.Or(config.UserAgent, "pi go oidcFederationProvider")
	request.Header.Set("User-Agent", userAgent)
	client := config.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	var response *http.Response
	if client == http.DefaultClient {
		// The token exchange is a non-streaming auth request like any other: a
		// half-open endpoint must fail it, not hang the turn (D255).
		response, err = doBoundedRequest(request)
	} else {
		response, err = client.Do(request)
	}
	if err != nil {
		return FederationToken{}, &WorkloadIdentityError{Message: fmt.Sprintf("Failed to reach token endpoint %s: %v", endpoint, err)}
	}
	defer func() { _ = response.Body.Close() }()
	text, err := readLimitedText(response.Body, MaxTokenResponseBytes)
	if err != nil {
		return FederationToken{}, err
	}
	requestID := response.Header.Get("Request-Id")
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		redacted := RedactSensitive(text)
		hint := ""
		if response.StatusCode == 401 {
			middle := ""
			if config.WorkspaceID == "" {
				middle = "If your federation rule is scoped to multiple workspaces, set the ANTHROPIC_WORKSPACE_ID environment variable or the workspace_id option. "
			}
			hint = " Ensure your federation rule matches your identity token. " + middle +
				"View your authentication events in the Workload identity page of Claude Console for more details."
		}
		suffix := ""
		if requestID != "" {
			suffix = fmt.Sprintf(" (request-id %s)", requestID)
		}
		return FederationToken{}, &WorkloadIdentityError{
			Message:   fmt.Sprintf("Token exchange failed with status %d%s: %s%s", response.StatusCode, suffix, redacted, hint),
			Status:    response.StatusCode,
			Body:      redacted,
			RequestID: requestID,
		}
	}
	var decoded struct {
		AccessToken string          `json:"access_token"`
		TokenType   string          `json:"token_type"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
	}
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		return FederationToken{}, &WorkloadIdentityError{
			Message:   fmt.Sprintf("Token endpoint returned non-JSON response (status %d)", response.StatusCode),
			Status:    response.StatusCode,
			Body:      RedactSensitive(text),
			RequestID: requestID,
		}
	}
	if decoded.AccessToken == "" {
		return FederationToken{}, &WorkloadIdentityError{
			Message:   fmt.Sprintf("Token endpoint response missing access_token: %s", RedactSensitive(text)),
			Status:    response.StatusCode,
			Body:      RedactSensitive(text),
			RequestID: requestID,
		}
	}
	if decoded.TokenType != "" && strings.ToLower(decoded.TokenType) != "bearer" {
		return FederationToken{}, &WorkloadIdentityError{
			Message:   fmt.Sprintf("Token endpoint response: unsupported token_type %q (want Bearer)", decoded.TokenType),
			Status:    response.StatusCode,
			Body:      RedactSensitive(text),
			RequestID: requestID,
		}
	}
	expiresIn, ok := federationExpiresIn(decoded.ExpiresIn)
	if !ok {
		return FederationToken{}, &WorkloadIdentityError{
			Message:   fmt.Sprintf("Token endpoint response missing required fields: %s", RedactSensitive(text)),
			Status:    response.StatusCode,
			Body:      RedactSensitive(text),
			RequestID: requestID,
		}
	}
	now := time.Now
	if config.Now != nil {
		now = config.Now
	}
	return FederationToken{Token: decoded.AccessToken, ExpiresAtUnix: federationExpiryUnixSeconds(now().Unix(), expiresIn)}, nil
}

// federationExpiresIn coerces expires_in like the SDK's Number(data.expires_in):
// a numeric string, bool, array or null is accepted, an absent key and a
// non-numeric value are not (oidc-federation.ts turns a non-finite Number into
// the missing-fields error).
func federationExpiresIn(raw json.RawMessage) (float64, bool) {
	if raw == nil {
		return 0, false
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, false
	}
	return jsnum.Number(value)
}

// federationExpiryUnixSeconds preserves expiry direction without overflowing
// the Unix-second representation.
// D326: upstream computes the deadline with JavaScript Number arithmetic; Go's
// int64 Unix seconds saturate at their bounds to preserve future/past cache status.
func federationExpiryUnixSeconds(nowUnix int64, expiresIn float64) int64 {
	if expiresIn >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	if expiresIn <= float64(math.MinInt64) {
		return math.MinInt64
	}
	delta := int64(expiresIn)
	return saturatingAddUnixSeconds(nowUnix, delta)
}

// saturatingAddUnixSeconds bounds cache timestamps at the int64 Unix-second limits.
// D327: a positive backoff that overflows must force refresh, not wrap the
// threshold into the past and make an expired token appear fresh.
func saturatingAddUnixSeconds(value, delta int64) int64 {
	if delta > 0 && value > math.MaxInt64-delta {
		return math.MaxInt64
	}
	if delta < 0 && value < math.MinInt64-delta {
		return math.MinInt64
	}
	return value + delta
}

// readIdentityToken reads the assertion file on every exchange, so a rotated
// projected service-account token is picked up. An empty file is a local error:
// the reference (identity-token.ts identityTokenFromFile) refuses to send an
// empty assertion, where the endpoint could only answer with a generic 400.
func readIdentityToken(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", &WorkloadIdentityError{Message: fmt.Sprintf("Failed to read identity token file at %s: %v", path, err)}
	}
	token := JSTrim(string(content))
	if token == "" {
		return "", &WorkloadIdentityError{Message: fmt.Sprintf("Identity token file at %s is empty", path)}
	}
	return token, nil
}

func readLimitedText(reader io.Reader, limit int64) (string, error) {
	content, err := io.ReadAll(io.LimitReader(reader, limit))
	if err != nil {
		return "", err
	}
	return string(content), nil
}

// Refresh windows from the pinned Anthropic SDK's TokenCache
// (lib/credentials/types.ts).
const (
	federationAdvisoryRefreshThresholdSeconds  = 120
	federationMandatoryRefreshThresholdSeconds = 30
	federationAdvisoryRefreshBackoffSeconds    = 5
)

// FederationTokenCache reuses an exchanged token across requests with the
// pinned Anthropic SDK's TokenCache policy (lib/credentials/token-cache.ts):
// beyond 120 seconds it serves the cached token; with 30-120 seconds left it
// serves the cached token immediately and refreshes in the background; with
// 30 seconds or less (or expired) it blocks on an exchange. Concurrent
// refreshing callers share one exchange.
type FederationTokenCache struct {
	mu     sync.Mutex
	config FederationConfig
	token  *FederationToken
	// RefreshBackoff is the advisory refresh failure backoff, in seconds.
	RefreshBackoff    int64
	pending           *federationRefresh
	lastAdvisoryError int64
}

type federationRefresh struct {
	done  chan struct{}
	token *FederationToken
	err   error
}

// NewFederationTokenCache builds a cache over one federation config.
func NewFederationTokenCache(config FederationConfig) *FederationTokenCache {
	return &FederationTokenCache{config: config, RefreshBackoff: federationAdvisoryRefreshBackoffSeconds}
}

func (c *FederationTokenCache) nowUnix() int64 {
	now := time.Now
	if c.config.Now != nil {
		now = c.config.Now
	}
	return now().Unix()
}

// Token returns a cached or freshly exchanged access token.
func (c *FederationTokenCache) Token(ctx context.Context) (string, error) {
	c.mu.Lock()
	cached := c.token
	c.mu.Unlock()
	if cached == nil {
		return c.refresh(ctx)
	}
	token := *cached
	now := c.nowUnix()
	if token.ExpiresAtUnix > saturatingAddUnixSeconds(now, federationAdvisoryRefreshThresholdSeconds) {
		return token.Token, nil
	}
	if token.ExpiresAtUnix > saturatingAddUnixSeconds(now, federationMandatoryRefreshThresholdSeconds) {
		c.backgroundRefresh(ctx)
		return token.Token, nil
	}
	return c.refresh(ctx)
}

func (c *FederationTokenCache) backgroundRefresh(ctx context.Context) {
	c.mu.Lock()
	if c.pending != nil {
		c.mu.Unlock()
		return
	}
	if now := c.nowUnix(); now < saturatingAddUnixSeconds(c.lastAdvisoryError, c.RefreshBackoff) {
		c.mu.Unlock()
		return
	}
	refresh := &federationRefresh{done: make(chan struct{})}
	c.pending = refresh
	c.mu.Unlock()
	go func() {
		_, _ = c.runRefresh(context.WithoutCancel(ctx), refresh, true)
	}()
}

func (c *FederationTokenCache) refresh(ctx context.Context) (string, error) {
	c.mu.Lock()
	if pending := c.pending; pending != nil {
		c.mu.Unlock()
		select {
		case <-pending.done:
			if pending.err != nil {
				return "", pending.err
			}
			return pending.token.Token, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	refresh := &federationRefresh{done: make(chan struct{})}
	c.pending = refresh
	c.mu.Unlock()
	return c.runRefresh(ctx, refresh, false)
}

func (c *FederationTokenCache) runRefresh(ctx context.Context, refresh *federationRefresh, advisory bool) (string, error) {
	exchanged, err := ExchangeFederationToken(ctx, c.config)
	c.mu.Lock()
	if err == nil {
		c.token = &exchanged
		refresh.token = &exchanged
	} else {
		refresh.err = err
		if advisory {
			c.lastAdvisoryError = c.nowUnix()
		}
	}
	c.pending = nil
	c.mu.Unlock()
	close(refresh.done)
	if err != nil {
		return "", err
	}
	return exchanged.Token, nil
}
