package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dat267/pier/internal/whatwgurl"

	"github.com/dat267/pier/internal/boundedio"
)

// oauthResponseBodyLimit is declared in discovery.go; flow.go reuses it for
// token and registration responses (D341).

// Client auth methods (upstream ClientAuthMethod).
const (
	ClientAuthSecretBasic = "client_secret_basic"
	ClientAuthSecretPost  = "client_secret_post"
	ClientAuthNone        = "none"
)

// AddClientAuthentication customizes the token-request auth (upstream
// AddClientAuthentication). params is the ordered token form, so a custom
// callback sees the same insertion order the reference's URLSearchParams has.
type AddClientAuthentication func(headers map[string]string, params *OrderedForm, tokenURL string, metadata *AuthorizationServerMetadata) error

// OAuthClientMetadataDocument is a Client ID Metadata Document: an https URL
// used as `client_id`, and a redirect URI it lists (upstream
// OAuthClientMetadataDocument).
type OAuthClientMetadataDocument struct {
	URL         string
	RedirectURL string
}

// OAuthClientProvider abstracts where credentials live (upstream
// OAuthClientProvider).
type OAuthClientProvider interface {
	RedirectURL() string
	ClientMetadata() OAuthClientMetadata
	// ClientMetadataDocument chooses a Client ID Metadata Document to identify
	// as instead of registering dynamically, or nil to register. Called when no
	// client information is stored; the document is not stored. metadata is nil
	// when the authorization server has none.
	ClientMetadataDocument(metadata *AuthorizationServerMetadata) *OAuthClientMetadataDocument
	State(ctx context.Context) (string, error)
	ClientInformation(ctx context.Context) (*OAuthClientInformationFull, error)
	SaveClientInformation(ctx context.Context, information *OAuthClientInformationFull) error
	Tokens(ctx context.Context) (*OAuthTokens, error)
	SaveTokens(ctx context.Context, tokens *OAuthTokens) error
	RedirectToAuthorization(ctx context.Context, url string) error
	SaveCodeVerifier(ctx context.Context, verifier string) error
	CodeVerifier(ctx context.Context) (string, error)
	AddClientAuthentication() AddClientAuthentication
	InvalidateCredentials(ctx context.Context, kind string) error
	SaveDiscoveryState(ctx context.Context, state *OAuthDiscoveryState) error
	DiscoveryState(ctx context.Context) (*OAuthDiscoveryState, error)
}

// FlowOptions configure the authorization flow (upstream OAuthFlowOptions).
type FlowOptions struct {
	ServerURL string
	// AuthorizationCode is the code from a browser redirect; when set the
	// flow exchanges it instead of starting an authorization.
	AuthorizationCode string
	// Iss is the `iss` parameter of the authorization response that
	// delivered AuthorizationCode (RFC 9207).
	Iss *string
	// Scope limits or extends the requested scope.
	Scope *string
	// ResourceMetadataURL points at a fixed RFC 9728 document.
	ResourceMetadataURL *string
	// AuthorizationServerMetadataURL is a metadata document used instead of
	// discovery; trusted as configured. Must use https, except on loopback.
	AuthorizationServerMetadataURL *string
	Fetch                          McpFetch
	SkipIssuerValidation           bool
	// SkipRefresh goes straight to the authorization redirect instead of
	// refreshing stored tokens, for example when the server asks for scopes
	// the current grant lacks (a refresh keeps the old scope).
	SkipRefresh bool
	// AuthorizationRedirectURL is the redirect URI the authorization request
	// used. With AuthorizationCode the exchange fails before sending the code
	// when the flow would send another one (RFC 6749 section 4.1.3 requires the
	// same; upstream authorizationRedirectUrl).
	AuthorizationRedirectURL *string
	// RefreshOnly limits the flow to refreshing the stored tokens: with no
	// stored client information it returns ResultRedirect instead of
	// registering a client or preparing an authorization request, so a pending
	// sign-in keeps its client, state and code verifier (upstream refreshOnly,
	// flow.ts:396 and auth-provider.ts:128).
	RefreshOnly bool
}

// FlowResult is the flow outcome (upstream OAuthFlowResult).
type FlowResult = string

// Flow results.
const (
	ResultAuthorized FlowResult = "AUTHORIZED"
	ResultRedirect   FlowResult = "REDIRECT"
)

// TokenRequestOptions carries the token-request inputs (upstream
// TokenRequestOptions).
type TokenRequestOptions struct {
	Metadata                *AuthorizationServerMetadata
	ClientInformation       *OAuthClientInformationFull
	Resource                *string
	AddClientAuthentication AddClientAuthentication
	Fetch                   McpFetch
}

func loopback(hostname string) bool {
	// `url.hostname` is already canonicalized, so every spelling WHATWG resolves
	// to a loopback address must compare equal here too. This is the same rule
	// D707 applied to isLoopbackRedirectUri; flow.ts's own loopback() compares the
	// parser's output, and only this port did the comparison on a raw spelling.
	hostname = strings.ToLower(whatwgurl.CanonicalizeHost(strings.Trim(hostname, "[]")))
	return hostname == "localhost" || hostname == "127.0.0.1" || hostname == "::1"
}

// errHTTPURLNoHost rejects an http(s) URL without a host, such as "https:".
var errHTTPURLNoHost = errors.New("HTTP URL has no host")

// parseHTTPURL parses an http(s) URL the way WHATWG URL does for the special
// schemes, treating backslashes and missing slashes after the scheme as
// separators.
func parseHTTPURL(value string) (*url.URL, error) {
	value = whatwgurl.StripWhitespace(value)
	value, err := decodeURLHostEscapes(value)
	if err != nil {
		return nil, err
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("not an HTTP URL")
	}
	if parsed.Host == "" {
		colon := strings.IndexByte(value, ':')
		if colon < 0 {
			return nil, errors.New("not an absolute HTTP URL")
		}
		remainder := strings.ReplaceAll(value[colon+1:], string('\\'), "/")
		remainder = strings.TrimLeft(remainder, "/")
		if remainder == "" {
			return nil, errHTTPURLNoHost
		}
		parsed, err = url.Parse(parsed.Scheme + "://" + remainder)
		if err != nil || parsed.Host == "" {
			return nil, errHTTPURLNoHost
		}
	}
	if parsed.Hostname() == "" {
		return nil, errHTTPURLNoHost
	}
	if port := parsed.Port(); port != "" {
		number, portErr := strconv.Atoi(port)
		if portErr != nil || number < 0 || number > 65535 {
			return nil, errors.New("HTTP URL has an invalid port")
		}
	}
	// `new URL` removes "." and ".." segments while it parses the path, so a
	// caller that keys state by the serialization must see the same path (D543).
	if escaped := parsed.EscapedPath(); escaped != "" {
		if normalized := normalizeDotSegments(escaped); normalized != escaped {
			setEscapedPath(parsed, normalized)
		}
	}
	return parsed, nil
}

// decodeURLHostEscapes percent-decodes the host of an absolute http(s) URL, as
// WHATWG parsing does before it applies the forbidden host code points (D704).
// Go's url.Parse refuses any escape in the authority, so `ex%41mple` — which
// WHATWG decodes to `example` — could not be parsed at all. Userinfo and the
// port are left alone: WHATWG does not decode them, and a colon or an `@` in a
// password is legal there even though it is forbidden in a host.
//
// A decoded byte that WHATWG forbids in a host, or a second escape, reports an
// error: `%2F` would be a path separator, `%00` a control byte, and `%2541` is a
// doubly-encoded escape that WHATWG also refuses.
func decodeURLHostEscapes(value string) (string, error) {
	separator := strings.Index(value, "://")
	if separator < 0 {
		return value, nil
	}
	start := separator + 3
	end := len(value)
	for index := start; index < len(value); index++ {
		if value[index] == '/' || value[index] == '?' || value[index] == '#' {
			end = index
			break
		}
	}
	authority := value[start:end]
	// Keep userinfo and port verbatim; only the hostname is percent-decoded.
	hostStart := 0
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		hostStart = at + 1
	}
	host := authority[hostStart:]
	hostEnd := len(host)
	if strings.HasPrefix(host, "[") {
		if close := strings.IndexByte(host, ']'); close >= 0 {
			hostEnd = close + 1
		}
	} else if colon := strings.LastIndexByte(host, ':'); colon >= 0 {
		hostEnd = colon
	}
	if !strings.Contains(host[:hostEnd], "%") {
		return value, nil
	}
	var builder strings.Builder
	builder.Grow(hostEnd)
	for index := 0; index < hostEnd; index++ {
		if host[index] != '%' {
			builder.WriteByte(host[index])
			continue
		}
		if index+2 >= hostEnd {
			return "", errors.New("HTTP URL has a malformed host escape")
		}
		decoded, decodeErr := hex.DecodeString(host[index+1 : index+3])
		if decodeErr != nil {
			return "", errors.New("HTTP URL has a malformed host escape")
		}
		// WHATWG rejects a forbidden host code point, and a second escape.
		if decoded[0] <= 0x20 || decoded[0] == 0x7f || decoded[0] == '%' ||
			decoded[0] == '/' || decoded[0] == '\\' || decoded[0] == '#' ||
			decoded[0] == '?' || decoded[0] == '[' || decoded[0] == ']' ||
			decoded[0] == '<' || decoded[0] == '>' || decoded[0] == '^' || decoded[0] == '|' ||
			decoded[0] == '@' || decoded[0] == ':' {
			return "", errors.New("HTTP URL has a forbidden host character")
		}
		// WHATWG lowercases the host after decoding, so a decoded `A` is `a`.
		builder.WriteByte(asciiLowerByte(decoded[0]))
		index += 2
	}
	decodedHost := builder.String()
	// WHATWG decodes the host as UTF-8 and refuses an invalid sequence, so
	// `%c3%a9` is `é` (then IDNA-encoded) while `%ff` and `%a0` are refused.
	if !utf8.ValidString(decodedHost) {
		return "", errors.New("HTTP URL has an invalid host encoding")
	}
	return value[:start+hostStart] + decodedHost + host[hostEnd:] + value[end:], nil
}

// asciiLowerByte lowercases an ASCII letter, leaving every other byte alone.
func asciiLowerByte(value byte) byte {
	if value >= 'A' && value <= 'Z' {
		return value + ('a' - 'A')
	}
	return value
}

// deriveApplicationType applies MCP SEP-837 to OAuth redirect URIs: custom
// schemes and loopback HTTP(S) URLs identify native clients; other URLs are web.
func deriveApplicationType(redirectURIs []string) string {
	for _, redirectURI := range redirectURIs {
		parsed, err := parseWHATWGURL(redirectURI)
		if err != nil || parsed.Scheme == "" {
			continue
		}
		scheme := strings.ToLower(parsed.Scheme)
		if (scheme == "http" || scheme == "https") && parsed.Host == "" {
			parsed, err = parseHTTPURL(redirectURI)
			if err != nil {
				continue
			}
		}
		if (scheme != "http" && scheme != "https") || loopback(strings.ToLower(parsed.Hostname())) {
			return "native"
		}
	}
	return "web"
}

// secureEndpoint refuses to send credentials over plain HTTP (upstream
// secureEndpoint).
func secureEndpoint(value string) (*url.URL, error) {
	parsed, err := parseHTTPURL(value)
	if err != nil {
		return nil, err
	}
	if parsed.Scheme != "https" && !loopback(parsed.Hostname()) {
		return nil, &OAuthInsecureEndpointError{Endpoint: parsed.String()}
	}
	return parsed, nil
}

// selectClientAuthMethod picks the token-endpoint auth method (upstream
// selectClientAuthMethod).
func selectClientAuthMethod(information *OAuthClientInformationFull, supported []string) string {
	if information.TokenEndpointAuthMethod != nil {
		hinted := *information.TokenEndpointAuthMethod
		known := hinted == ClientAuthSecretBasic || hinted == ClientAuthSecretPost || hinted == ClientAuthNone
		if known && (len(supported) == 0 || slices.Contains(supported, hinted)) {
			return hinted
		}
	}
	hasSecret := information.ClientSecret != nil && *information.ClientSecret != ""
	if len(supported) == 0 {
		if hasSecret {
			return ClientAuthSecretBasic
		}
		return ClientAuthNone
	}
	if hasSecret && slices.Contains(supported, ClientAuthSecretBasic) {
		return ClientAuthSecretBasic
	}
	if hasSecret && slices.Contains(supported, ClientAuthSecretPost) {
		return ClientAuthSecretPost
	}
	if slices.Contains(supported, ClientAuthNone) {
		return ClientAuthNone
	}
	if hasSecret {
		return ClientAuthSecretPost
	}
	return ClientAuthNone
}

// applyClientAuthentication writes the auth into headers/params (upstream
// applyClientAuthentication).
func applyClientAuthentication(method string, information *OAuthClientInformation, headers map[string]string, params *OrderedForm) error {
	if method == ClientAuthSecretBasic {
		if information.ClientSecret == nil || *information.ClientSecret == "" {
			return errors.New("client_secret_basic requires a client secret")
		}
		auth := base64.StdEncoding.EncodeToString([]byte(information.ClientID + ":" + *information.ClientSecret))
		headers["Authorization"] = "Basic " + auth
		return nil
	}
	params.Set("client_id", information.ClientID)
	if method == ClientAuthSecretPost && information.ClientSecret != nil && *information.ClientSecret != "" {
		params.Set("client_secret", *information.ClientSecret)
	}
	return nil
}

// pkce generates the verifier/S256 pair (upstream pkce, WebCrypto).
func pkce() (verifier, challenge string, err error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(bytes)
	digest := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(digest[:]), nil
}

// StartAuthorization builds the authorization URL (upstream
// startAuthorization).
func StartAuthorization(authorizationServerURL string, options StartAuthorizationOptions) (*AuthorizationDraft, error) {
	metadata := options.Metadata
	if metadata != nil && !slices.Contains(metadata.ResponseTypesSupported, "code") {
		return nil, errors.New("Authorization server does not support authorization codes")
	}
	if metadata != nil && metadata.CodeChallengeMethodsSupported != nil && !slices.Contains(metadata.CodeChallengeMethodsSupported, "S256") {
		return nil, errors.New("Authorization server does not support PKCE S256")
	}
	endpoint := joinPathForServer(authorizationServerURL, "/authorize")
	if metadata != nil {
		endpoint = metadata.AuthorizationEndpoint
	}
	parsed, err := parseWHATWGURL(endpoint)
	if err != nil {
		return nil, err
	}
	// Callers open this URL with the platform URL handler, which also launches
	// files and custom protocols (upstream isHttpUrl).
	if scheme := strings.ToLower(parsed.Scheme); scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("Invalid authorization endpoint %s", parsed.String())
	}
	// URLSearchParams keeps the endpoint's query entries in place and appends
	// new names in assignment order; url.Values would sort and escape
	// differently.
	query := NewOrderedForm(parsed.RawQuery)
	verifier, challenge, err := pkce()
	if err != nil {
		return nil, err
	}
	query.Set("response_type", "code")
	query.Set("client_id", options.ClientInformation.ClientID)
	query.Set("code_challenge", challenge)
	query.Set("code_challenge_method", "S256")
	query.Set("redirect_uri", options.RedirectURL)
	if options.State != nil && *options.State != "" {
		query.Set("state", *options.State)
	}
	if options.Scope != nil && *options.Scope != "" {
		query.Set("scope", *options.Scope)
		if slices.Contains(splitJSScope(*options.Scope), "offline_access") {
			query.Set("prompt", "consent")
		}
	}
	if options.Resource != nil && *options.Resource != "" {
		query.Set("resource", *options.Resource)
	}
	parsed.RawQuery = query.Encode()
	// The caller opens the result with the platform URL handler, and flow.ts
	// holds a `URL` object, so the string is its WHATWG serialization: the host
	// lowercased and normalized and the scheme's default port dropped.
	return &AuthorizationDraft{AuthorizationURL: whatwgSerialize(parsed), CodeVerifier: verifier}, nil
}

// StartAuthorizationOptions are the startAuthorization inputs.
type StartAuthorizationOptions struct {
	Metadata          *AuthorizationServerMetadata
	ClientInformation *OAuthClientInformation
	RedirectURL       string
	Scope             *string
	State             *string
	Resource          *string
}

// AuthorizationDraft is the built authorization request.
type AuthorizationDraft struct {
	AuthorizationURL string
	CodeVerifier     string
}

func joinPathForServer(serverURL, path string) string {
	parsed, err := parseWHATWGURL(serverURL)
	if err != nil {
		return serverURL + path
	}
	clone := *parsed
	clone.Path = path
	clone.RawPath = ""
	clone.RawQuery = ""
	clone.ForceQuery = false
	clone.Fragment = ""
	clone.RawFragment = ""
	return clone.String()
}

// tokenRequest posts the token form and parses the response (upstream
// tokenRequest). Servers may report OAuth errors with any status, so the
// body is checked before the status.
func tokenRequest(ctx context.Context, authorizationServerURL string, options TokenRequestOptions, params *OrderedForm) (*OAuthTokens, error) {
	tokenEndpoint := joinPathForServer(authorizationServerURL, "/token")
	if options.Metadata != nil {
		tokenEndpoint = options.Metadata.TokenEndpoint
	}
	tokenURL, err := secureEndpoint(tokenEndpoint)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{
		"Accept":       "application/json",
		"content-type": "application/x-www-form-urlencoded",
	}
	if options.Resource != nil && *options.Resource != "" {
		params.Set("resource", *options.Resource)
	}
	if options.AddClientAuthentication != nil {
		if err := options.AddClientAuthentication(headers, params, whatwgSerialize(tokenURL), options.Metadata); err != nil {
			return nil, err
		}
	} else {
		supported := []string{}
		if options.Metadata != nil && options.Metadata.TokenEndpointAuthMethodsSupported != nil {
			supported = options.Metadata.TokenEndpointAuthMethodsSupported
		}
		if err := applyClientAuthentication(selectClientAuthMethod(options.ClientInformation, supported), &options.ClientInformation.OAuthClientInformation, headers, params); err != nil {
			return nil, err
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, whatwgSerialize(tokenURL), strings.NewReader(params.Encode()))
	if err != nil {
		return nil, err
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	fetch := options.Fetch
	if fetch == nil {
		fetch = defaultFetch
	}
	response, err := fetch(ctx, request)
	if err != nil {
		return nil, err
	}
	body, err := boundedio.ReadAll(response.Body, oauthResponseBodyLimit)
	_ = response.Body.Close()
	if err != nil {
		return nil, err
	}
	body = stripResponseBOM(body)
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		decoded = nil
	}
	if m, ok := decoded.(map[string]any); ok {
		if errorText, ok := m["error"].(string); ok {
			description := errorText
			if text, ok := m["error_description"].(string); ok {
				description = text
			}
			var errorURI *string
			if uri, ok := m["error_uri"].(string); ok {
				errorURI = &uri
			}
			return nil, &OAuthError{Code: errorText, Msg: description, ErrorURI: errorURI}
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &OAuthError{Code: "server_error", Msg: fmt.Sprintf("HTTP %d: %s", response.StatusCode, string(body))}
	}
	return ParseOAuthTokens(decoded)
}

// RegisterClient performs dynamic client registration (upstream
// registerClient).
func RegisterClient(ctx context.Context, authorizationServerURL string, options RegisterClientOptions) (*OAuthClientInformationFull, error) {
	endpoint := joinPathForServer(authorizationServerURL, "/register")
	if options.Metadata != nil {
		if options.Metadata.RegistrationEndpoint == nil {
			return nil, errors.New("Authorization server does not support dynamic client registration")
		}
		endpoint = *options.Metadata.RegistrationEndpoint
	}
	body := options.ClientMetadata
	// Upstream spreads the client metadata, inserts `application_type` in place
	// (or appends it) and appends a truthy `scope`; a Go struct keeps the same
	// members but not their order, so they are assembled explicitly.
	members := make([]jsonMember, 0, 18)
	add := func(name string, value any) { members = append(members, jsonMember{name: name, value: value}) }
	addString := func(name string, value *string) {
		if value != nil {
			add(name, *value)
		}
	}
	addStrings := func(name string, values []string) {
		if len(values) > 0 {
			add(name, values)
		}
	}
	// The provider fills client_name first, then redirect_uris, grant_types,
	// response_types and token_endpoint_auth_method (NewMcpOAuthProvider).
	addString("client_name", body.ClientName)
	add("redirect_uris", body.RedirectURIs)
	addStrings("grant_types", body.GrantTypes)
	addStrings("response_types", body.ResponseTypes)
	addString("token_endpoint_auth_method", body.TokenEndpointAuthMethod)
	addString("client_uri", body.ClientURI)
	addString("logo_uri", body.LogoURI)
	scopeIndex := -1
	if body.Scope != nil {
		add("scope", *body.Scope)
		scopeIndex = len(members) - 1
	}
	addStrings("contacts", body.Contacts)
	addString("tos_uri", body.TOSURI)
	addString("policy_uri", body.PolicyURI)
	addString("jwks_uri", body.JWKSURI)
	if len(body.JWKS) > 0 {
		add("jwks", body.JWKS)
	}
	addString("software_id", body.SoftwareID)
	addString("software_version", body.SoftwareVersion)
	addString("software_statement", body.SoftwareStatement)
	applicationType := deriveApplicationType(body.RedirectURIs)
	if body.ApplicationType != nil {
		applicationType = *body.ApplicationType
	}
	add("application_type", applicationType)
	// options.Scope overrides the metadata's scope in place, or appends it.
	if options.Scope != nil && *options.Scope != "" {
		if scopeIndex >= 0 {
			members[scopeIndex] = jsonMember{name: "scope", value: *options.Scope}
		} else {
			add("scope", *options.Scope)
		}
	}
	enc, err := marshalOrderedJSONObject(members)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, whatwgSerializeString(endpoint), strings.NewReader(string(enc)))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("content-type", "application/json")
	fetch := options.Fetch
	if fetch == nil {
		fetch = defaultFetch
	}
	response, err := fetch(ctx, request)
	if err != nil {
		return nil, err
	}
	text, err := boundedio.ReadAll(response.Body, oauthResponseBodyLimit)
	_ = response.Body.Close()
	if err != nil {
		return nil, err
	}
	text = stripResponseBOM(text)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &OAuthRegistrationError{Status: response.StatusCode, Body: string(text)}
	}
	var decoded any
	if err := json.Unmarshal(text, &decoded); err != nil {
		return nil, err
	}
	return ParseClientInformation(decoded)
}

// RegisterClientOptions are the registerClient inputs.
type RegisterClientOptions struct {
	Metadata       *AuthorizationServerMetadata
	ClientMetadata OAuthClientMetadata
	Scope          *string
	Fetch          McpFetch
}

// ExchangeAuthorizationCode swaps the browser-redirect code for tokens
// (upstream exchangeAuthorizationCode).
func ExchangeAuthorizationCode(ctx context.Context, authorizationServerURL string, options ExchangeOptions) (*OAuthTokens, error) {
	params := NewOrderedForm("")
	params.Set("grant_type", "authorization_code")
	params.Set("code", options.Code)
	params.Set("code_verifier", options.CodeVerifier)
	params.Set("redirect_uri", options.RedirectURL)
	return tokenRequest(ctx, authorizationServerURL, options.TokenRequestOptions, params)
}

// ExchangeOptions are the exchange inputs.
type ExchangeOptions struct {
	TokenRequestOptions
	Code         string
	CodeVerifier string
	RedirectURL  string
}

// RefreshAuthorization refreshes tokens (upstream refreshAuthorization); a
// response without `refresh_token` keeps the previous one (RFC 6749 §6).
func RefreshAuthorization(ctx context.Context, authorizationServerURL string, options RefreshOptions) (*OAuthTokens, error) {
	params := NewOrderedForm("")
	params.Set("grant_type", "refresh_token")
	params.Set("refresh_token", options.RefreshToken)
	tokens, err := tokenRequest(ctx, authorizationServerURL, options.TokenRequestOptions, params)
	if err != nil {
		return nil, err
	}
	if tokens.RefreshToken == nil {
		refresh := options.RefreshToken
		tokens.RefreshToken = &refresh
	}
	return tokens, nil
}

// RefreshOptions are the refresh inputs.
type RefreshOptions struct {
	TokenRequestOptions
	RefreshToken string
}

// withScope: a response without `scope` grants the requested scope (RFC
// 6749 §5.1).
func withScope(tokens *OAuthTokens, scope *string) *OAuthTokens {
	if tokens.Scope == nil && scope != nil && *scope != "" {
		// The reference returns a copy (`{ ...tokens, scope }`, flow.ts:319), so
		// a provider that still owns the pointer it handed back keeps its copy.
		copied := *tokens
		copied.Scope = scope
		return &copied
	}
	return tokens
}

// StepUpScope computes step-up scopes: the challenged scopes plus the ones
// granted so far, since a challenge may list only the missing scopes and a
// token with just those would lose access the old one had (SEP-2350).
// Without challenged scopes, nil lets the flow pick its default.
func StepUpScope(granted, challenged *string) *string {
	// Upstream's falsy check treats a present-but-empty scope as absent.
	if challenged == nil || *challenged == "" {
		return nil
	}
	seen := map[string]bool{}
	var scopes []string
	for _, scope := range []*string{granted, challenged} {
		if scope == nil {
			continue
		}
		for _, name := range splitJSScope(*scope) {
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			scopes = append(scopes, name)
		}
	}
	joined := strings.Join(scopes, " ")
	return &joined
}

// flowUse records what one run consumed, so the retry in AuthorizeMcp can tell
// whether the stored client is still the one the server rejected (upstream
// FlowUse).
type flowUse struct {
	storedClientID *string
}

// runFlowWith is the authorization flow (upstream runFlow), recording what it
// used.
func runFlowWith(ctx context.Context, provider OAuthClientProvider, options FlowOptions, use *flowUse) (FlowResult, error) {
	fetch := options.Fetch
	var metadataURL *string
	if options.AuthorizationServerMetadataURL != nil && *options.AuthorizationServerMetadataURL != "" {
		secured, err := secureEndpoint(*options.AuthorizationServerMetadataURL)
		if err != nil {
			return "", err
		}
		text := secured.String()
		metadataURL = &text
	}
	// With a configured metadata URL, discovery is not cached, so changing
	// the URL applies at once.
	var discovered *OAuthServerInfo
	var cached *OAuthDiscoveryState
	if metadataURL == nil {
		cached, _ = provider.DiscoveryState(ctx)
	}
	if cached != nil && cached.AuthorizationServerURL != "" {
		discovered = &OAuthServerInfo{AuthorizationServerURL: cached.AuthorizationServerURL, ResourceMetadata: cached.ResourceMetadata}
		if cached.AuthorizationServerMetadata != nil {
			discovered.AuthorizationServerMetadata = cached.AuthorizationServerMetadata
		} else {
			metadata, err := DiscoverAuthorizationServerMetadata(ctx, cached.AuthorizationServerURL, DiscoveryOptions{
				Fetch:                fetch,
				SkipIssuerValidation: options.SkipIssuerValidation,
			})
			if err != nil {
				return "", err
			}
			discovered.AuthorizationServerMetadata = metadata
		}
	} else {
		info, err := DiscoverOAuthServerInfo(ctx, options.ServerURL, DiscoveryOptions{
			ResourceMetadataURL:            options.ResourceMetadataURL,
			AuthorizationServerMetadataURL: metadataURL,
			Fetch:                          fetch,
			SkipIssuerValidation:           options.SkipIssuerValidation,
		})
		if err != nil {
			return "", err
		}
		discovered = info
	}
	if metadataURL == nil {
		cached := &OAuthDiscoveryState{AuthorizationServerURL: discovered.AuthorizationServerURL, AuthorizationServerMetadata: discovered.AuthorizationServerMetadata, ResourceMetadata: discovered.ResourceMetadata}
		if options.ResourceMetadataURL != nil {
			text := *options.ResourceMetadataURL
			cached.ResourceMetadataURL = &text
		}
		if err := provider.SaveDiscoveryState(ctx, cached); err != nil {
			return "", err
		}
	}
	metadata := discovered.AuthorizationServerMetadata
	resource, err := SelectResource(options.ServerURL, discovered.ResourceMetadata)
	if err != nil {
		return "", err
	}
	// `||`, not `??`: an empty scope (for example from `scopes_supported:
	// []`) falls through to the next source.
	var scope *string
	if options.Scope != nil && *options.Scope != "" {
		scope = options.Scope
	} else if discovered.ResourceMetadata != nil && len(discovered.ResourceMetadata.ScopesSupported) > 0 {
		joined := strings.Join(discovered.ResourceMetadata.ScopesSupported, " ")
		if joined != "" {
			scope = &joined
		}
	}
	if scope == nil {
		if metadata := provider.ClientMetadata(); metadata.Scope != nil {
			scope = metadata.Scope
		}
	}
	client, err := provider.ClientInformation(ctx)
	if err != nil {
		return "", err
	}
	if client != nil {
		id := client.ClientID
		use.storedClientID = &id
	}
	var clientDocument *OAuthClientMetadataDocument
	if client == nil {
		clientDocument = provider.ClientMetadataDocument(metadata)
	}
	if clientDocument != nil {
		documentURL, err := parseHTTPURL(clientDocument.URL)
		if err != nil || documentURL.Scheme != "https" || documentURL.Path == "" || documentURL.Path == "/" {
			return "", errors.New("Invalid OAuth client metadata URL")
		}
	}
	// The document's redirect URI may differ from the provider's, for example
	// by a server-specific path.
	redirectURL := provider.RedirectURL()
	if clientDocument != nil {
		redirectURL = clientDocument.RedirectURL
	}
	// Checked first: another redirect URI also explains a client that is
	// missing for the exchange (flow.ts:390-404).
	if options.AuthorizationCode != "" && options.AuthorizationRedirectURL != nil &&
		redirectURL != *options.AuthorizationRedirectURL {
		return "", fmt.Errorf("The code exchange would use the redirect URI %s, but the authorization request used %s",
			redirectURL, *options.AuthorizationRedirectURL)
	}
	if client == nil && clientDocument != nil {
		client = &OAuthClientInformationFull{ClientID: clientDocument.URL}
	}
	if client == nil {
		if options.RefreshOnly {
			return ResultRedirect, nil
		}
		if options.AuthorizationCode != "" {
			return "", errors.New("OAuth client information is missing during code exchange: " +
				"the authorization request's client was removed, or the client settings changed")
		}
		registered, err := RegisterClient(ctx, discovered.AuthorizationServerURL, RegisterClientOptions{
			Metadata: metadata, ClientMetadata: provider.ClientMetadata(), Scope: scope, Fetch: fetch,
		})
		if err != nil {
			return "", err
		}
		client = registered
		if err := provider.SaveClientInformation(ctx, registered); err != nil {
			return "", err
		}
	}
	tokenOptions := TokenRequestOptions{
		Metadata: metadata, ClientInformation: client, Resource: resource,
		AddClientAuthentication: provider.AddClientAuthentication(), Fetch: fetch,
	}
	if options.AuthorizationCode != "" {
		// RFC 9207: never send a code from another authorization server to
		// this one. Without metadata there is no issuer to compare with, so any
		// `iss` is rejected. The metadata flag is a boolean upstream
		// (truthiness), not presence of the field.
		issPromised := metadata != nil && metadata.AuthorizationResponseIssParameterSupported != nil && *metadata.AuthorizationResponseIssParameterSupported
		if options.Iss != nil || issPromised {
			if metadata == nil {
				return "", &OAuthIssuerMismatchError{Received: options.Iss}
			}
			received := ""
			if options.Iss != nil {
				received = *options.Iss
			}
			if options.Iss == nil || received != metadata.Issuer {
				return "", &OAuthIssuerMismatchError{Expected: metadata.Issuer, Received: options.Iss}
			}
		}
		verifier, err := provider.CodeVerifier(ctx)
		if err != nil {
			return "", err
		}
		tokens, err := ExchangeAuthorizationCode(ctx, discovered.AuthorizationServerURL, ExchangeOptions{
			TokenRequestOptions: tokenOptions,
			Code:                options.AuthorizationCode,
			CodeVerifier:        verifier,
			RedirectURL:         redirectURL,
		})
		if err != nil {
			return "", err
		}
		if err := provider.SaveTokens(ctx, withScope(tokens, scope)); err != nil {
			return "", err
		}
		return ResultAuthorized, nil
	}
	var existing *OAuthTokens
	if !options.SkipRefresh {
		existing, err = provider.Tokens(ctx)
		if err != nil {
			return "", err
		}
	}
	if existing != nil && existing.RefreshToken != nil {
		tokens, refreshErr := RefreshAuthorization(ctx, discovered.AuthorizationServerURL, RefreshOptions{
			TokenRequestOptions: tokenOptions, RefreshToken: *existing.RefreshToken,
		})
		if refreshErr == nil {
			// A refresh without `scope` keeps the scope of the grant (RFC
			// 6749 §6).
			if err := provider.SaveTokens(ctx, withScope(tokens, existing.Scope)); err != nil {
				return "", err
			}
			return ResultAuthorized, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if _, ok := errors.AsType[*OAuthInsecureEndpointError](refreshErr); ok {
			return "", refreshErr
		}
		if oauthErr, ok := errors.AsType[*OAuthError](refreshErr); ok && oauthErr.Code != "server_error" {
			return "", refreshErr
		}
	}
	if options.RefreshOnly {
		// A refresh-only flow never prepares an authorization request, so a
		// pending sign-in keeps its state and code verifier (flow.ts:453).
		return ResultRedirect, nil
	}
	var state *string
	if value, err := provider.State(ctx); err == nil {
		state = &value
	} else {
		return "", err
	}
	authorization, err := StartAuthorization(discovered.AuthorizationServerURL, StartAuthorizationOptions{
		Metadata: metadata, ClientInformation: &client.OAuthClientInformation, RedirectURL: redirectURL,
		Scope: scope, State: state, Resource: resource,
	})
	if err != nil {
		return "", err
	}
	if err := provider.SaveCodeVerifier(ctx, authorization.CodeVerifier); err != nil {
		return "", err
	}
	if err := provider.RedirectToAuthorization(ctx, authorization.AuthorizationURL); err != nil {
		return "", err
	}
	return ResultRedirect, nil
}

// AuthorizeMcp runs the OAuth flow, retrying once after invalidating
// credentials on the recoverable OAuth errors (upstream authorizeMcp).
func AuthorizeMcp(ctx context.Context, provider OAuthClientProvider, options FlowOptions) (FlowResult, error) {
	use := &flowUse{}
	result, err := runFlowWith(ctx, provider, options, use)
	if err == nil {
		return result, nil
	}
	if oauthErr, ok := errors.AsType[*OAuthError](err); ok {
		if oauthErr.Code == "invalid_client" || oauthErr.Code == "unauthorized_client" {
			// A refresh keeps a pending authorization's state and verifier: they
			// are the user's sign-in. A client stored meanwhile (by a sign-in
			// that completed) is not the one the server rejected, so it stays
			// only when it is still the client the flow read (flow.ts:476-480).
			if options.RefreshOnly {
				current, lookupErr := provider.ClientInformation(ctx)
				if lookupErr != nil {
					return "", lookupErr
				}
				if current != nil && use.storedClientID != nil && current.ClientID == *use.storedClientID {
					for _, kind := range []string{"client", "tokens", "discovery"} {
						if err := provider.InvalidateCredentials(ctx, kind); err != nil {
							return "", err
						}
					}
				}
			} else if err := provider.InvalidateCredentials(ctx, "all"); err != nil {
				return "", err
			}
			return runFlowWith(ctx, provider, options, &flowUse{})
		}
		if oauthErr.Code == "invalid_grant" {
			if err := provider.InvalidateCredentials(ctx, "tokens"); err != nil {
				return "", err
			}
			return runFlowWith(ctx, provider, options, &flowUse{})
		}
	}
	return "", err
}
