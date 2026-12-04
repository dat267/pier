// Package oauth is a Go port of @earendil-works/pi-mcp's oauth module
// (pi/packages/mcp/src/oauth), itself adapted from
// modelcontextprotocol/typescript-sdk v1.29.0 with dependency-free
// structural validation.
//
// Ground truth: pi/packages/mcp/src/oauth at the pinned upstream commit.
package oauth

import (
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"strconv"
	"strings"

	"github.com/dat267/pier/ai"

	"github.com/dat267/pier/internal/jsnum"
)

// OAuthProtectedResourceMetadata is RFC 9728 (upstream
// OAuthProtectedResourceMetadata).
type OAuthProtectedResourceMetadata struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers,omitempty"`
	ScopesSupported      []string `json:"scopes_supported,omitempty"`

	// Extra carries the unknown members of the document.
	Extra map[string]json.RawMessage `json:"-"`
}

// AuthorizationServerMetadata is RFC 8414/OpenID discovery (upstream
// AuthorizationServerMetadata).
type AuthorizationServerMetadata struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              *string  `json:"registration_endpoint,omitempty"`
	ScopesSupported                   []string `json:"scopes_supported,omitempty"`
	ResponseTypesSupported            []string `json:"response_types_supported"`
	GrantTypesSupported               []string `json:"grant_types_supported,omitempty"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported,omitempty"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported,omitempty"`
	ClientIDMetadataDocumentSupported *bool    `json:"client_id_metadata_document_supported,omitempty"`
	// AuthorizationResponseIssParameterSupported: authorization responses
	// carry an `iss` parameter (RFC 9207).
	AuthorizationResponseIssParameterSupported *bool `json:"authorization_response_iss_parameter_supported,omitempty"`

	Extra map[string]json.RawMessage `json:"-"`
}

// OAuthTokens is a token response (upstream OAuthTokens).
type OAuthTokens struct {
	AccessToken  string   `json:"access_token"`
	TokenType    string   `json:"token_type"`
	ExpiresIn    *float64 `json:"expires_in,omitempty"`
	Scope        *string  `json:"scope,omitempty"`
	RefreshToken *string  `json:"refresh_token,omitempty"`
	IDToken      *string  `json:"id_token,omitempty"`
}

// OAuthClientMetadata is the RFC 7591 client metadata (upstream
// OAuthClientMetadata).
type OAuthClientMetadata struct {
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod *string  `json:"token_endpoint_auth_method,omitempty"`
	GrantTypes              []string `json:"grant_types,omitempty"`
	ResponseTypes           []string `json:"response_types,omitempty"`
	// ApplicationType is derived from RedirectURIs when omitted (MCP SEP-837).
	ApplicationType   *string         `json:"application_type,omitempty"`
	ClientName        *string         `json:"client_name,omitempty"`
	ClientURI         *string         `json:"client_uri,omitempty"`
	LogoURI           *string         `json:"logo_uri,omitempty"`
	Scope             *string         `json:"scope,omitempty"`
	Contacts          []string        `json:"contacts,omitempty"`
	TOSURI            *string         `json:"tos_uri,omitempty"`
	PolicyURI         *string         `json:"policy_uri,omitempty"`
	JWKSURI           *string         `json:"jwks_uri,omitempty"`
	JWKS              json.RawMessage `json:"jwks,omitempty"`
	SoftwareID        *string         `json:"software_id,omitempty"`
	SoftwareVersion   *string         `json:"software_version,omitempty"`
	SoftwareStatement *string         `json:"software_statement,omitempty"`
}

// OAuthClientInformation is the registered client identity (upstream
// OAuthClientInformation).
type OAuthClientInformation struct {
	ClientID              string   `json:"client_id"`
	ClientSecret          *string  `json:"client_secret,omitempty"`
	ClientIDIssuedAt      *float64 `json:"client_id_issued_at,omitempty"`
	ClientSecretExpiresAt *float64 `json:"client_secret_expires_at,omitempty"`
}

// OAuthClientInformationFull is OAuthClientInformation + OAuthClientMetadata
// (upstream OAuthClientInformationFull).
type OAuthClientInformationFull struct {
	OAuthClientInformation
	OAuthClientMetadata
}

// OAuthDiscoveryState caches the discovered server documents (upstream
// OAuthDiscoveryState).
type OAuthDiscoveryState struct {
	AuthorizationServerURL      string                          `json:"authorizationServerUrl"`
	AuthorizationServerMetadata *AuthorizationServerMetadata    `json:"authorizationServerMetadata,omitempty"`
	ResourceMetadata            *OAuthProtectedResourceMetadata `json:"resourceMetadata,omitempty"`
	ResourceMetadataURL         *string                         `json:"resourceMetadataUrl,omitempty"`
}

// OAuthServerInfo is the discovery answer (upstream OAuthServerInfo).
type OAuthServerInfo struct {
	AuthorizationServerURL      string
	AuthorizationServerMetadata *AuthorizationServerMetadata
	ResourceMetadata            *OAuthProtectedResourceMetadata
}

// OAuthChallenge is the parsed www-authenticate challenge (upstream
// OAuthChallenge).
type OAuthChallenge struct {
	ResourceMetadataURL *string
	Scope               *string
	Error               *string
	ErrorDescription    *string
}

// --- structural validation -------------------------------------------------

func object(value any, name string) (map[string]any, error) {
	m, ok := value.(map[string]any)
	if !ok || m == nil {
		return nil, fmt.Errorf("Invalid %s", name)
	}
	return m, nil
}

// requiredString validates a non-empty string member.
func requiredString(input map[string]any, key, name string) (string, error) {
	value, _ := input[key].(string)
	if value == "" {
		return "", fmt.Errorf("Invalid %s", name)
	}
	return value, nil
}

// absent treats `null` and `""` as absent: servers send them for fields they
// have no value for, like `scope: ""`.
func absent(value any) bool {
	return value == nil || value == "" || value == (*string)(nil)
}

func optionalString(input map[string]any, key, name string) (*string, error) {
	if absent(input[key]) {
		return nil, nil
	}
	value, err := requiredString(input, key, name)
	if err != nil {
		return nil, err
	}
	return &value, nil
}

func optionalStrings(input map[string]any, key, name string) ([]string, error) {
	value, present := input[key]
	if !present || value == nil {
		return nil, nil
	}
	list, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("Invalid %s", name)
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		text, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("Invalid %s", name)
		}
		out = append(out, text)
	}
	return out, nil
}

// safeUrl validates a URL member: parseable and http(s). The authorization
// endpoint is opened with the platform URL handler, which would also launch a
// file: URL or a custom protocol (pi v1.5.0 types.ts isHttpUrl). URL parse
// failures are `TypeError` upstream, which discovery reserves for network
// failures.
func safeUrl(input map[string]any, key, name string) (string, error) {
	text, err := requiredString(input, key, name)
	if err != nil {
		return "", err
	}
	parsed, err := parseWHATWGURL(text)
	if err != nil {
		return "", fmt.Errorf("Invalid %s", name)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		// `new URL` also refuses an http(s) URL with no host or with a port
		// outside 0-65535, and `URL.canParse` reports that as unparsable, so the
		// reference rejects it on the same `Invalid <name>` path. Go's
		// url.Parse accepts both, which would let a server name an endpoint
		// that no request can reach (D702).
		if parsed.Hostname() == "" || !validURLPort(parsed.Port()) ||
			hasForbiddenHostByte(parsed) {
			return "", fmt.Errorf("Invalid %s", name)
		}
		return text, nil
	}
	return "", fmt.Errorf("Invalid %s", name)
}

// hasForbiddenHostByte reports whether the authority's host carries a WHATWG
// forbidden host code point: the C0/C1 controls, a space, U+00A0, or one of the
// delimiters the parser treats as syntax. `new URL` refuses such a host while
// parsing, so the reference rejects it on the same `Invalid <name>` path; Go's
// url.Parse keeps the bytes and a request would be built against a name no
// other client accepts (D702).
func hasForbiddenHostByte(parsed *neturl.URL) bool {
	// An IPv6 literal is bracketed; its brackets and colons are syntax, and a
	// trailing :port is syntax too, so neither is inspected.
	host := parsed.Host
	if strings.HasPrefix(host, "[") {
		return false
	}
	if index := strings.LastIndex(host, ":"); index >= 0 {
		host = host[:index]
	}
	for _, r := range host {
		if r <= 0x20 || (r >= 0x7f && r <= 0x9f) || r == 0x00a0 {
			return true
		}
		switch r {
		case '#', '/', '<', '>', '?', '@', '[', '\\', ']', '^', '|':
			return true
		}
	}
	return false
}

// validURLPort reports whether port, as spelled in the URL, is one WHATWG
// accepts. An empty port (absent, or the scheme's default elided) is valid; a
// numeric port must fit 0-65535, which is what `new URL` enforces.
func validURLPort(port string) bool {
	if port == "" {
		return true
	}
	number, err := strconv.Atoi(port)
	return err == nil && number >= 0 && number <= 65535
}

func optionalUrl(input map[string]any, key, name string) (*string, error) {
	if absent(input[key]) {
		return nil, nil
	}
	value, err := safeUrl(input, key, name)
	if err != nil {
		return nil, err
	}
	return &value, nil
}

// unknownMembers lists the document members the typed view does not model, so
// the parsers can keep them: the reference builds `compact({ ...input, ...known })`
// and every member it does not name survives.
func unknownMembers(input map[string]any, known ...string) map[string]json.RawMessage {
	seen := make(map[string]bool, len(known))
	for _, name := range known {
		seen[name] = true
	}
	var extra map[string]json.RawMessage
	for key, value := range input {
		// A `null` member is kept: the reference's compact filters only
		// `undefined` (types.ts:102), so a server that sends an explicit null
		// must see it survive the round trip. Only a known member is skipped.
		if seen[key] {
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			continue
		}
		if extra == nil {
			extra = map[string]json.RawMessage{}
		}
		extra[key] = encoded
	}
	return extra
}

// ParseProtectedResourceMetadata validates a resource-metadata document.
func ParseProtectedResourceMetadata(value any) (*OAuthProtectedResourceMetadata, error) {
	input, err := object(value, "OAuth protected resource metadata")
	if err != nil {
		return nil, err
	}
	resource, err := safeUrl(input, "resource", "OAuth protected resource metadata resource")
	if err != nil {
		return nil, err
	}
	result := &OAuthProtectedResourceMetadata{Resource: resource}
	servers, err := optionalStrings(input, "authorization_servers", "authorization_servers")
	if err != nil {
		return nil, err
	}
	for _, server := range servers {
		safe, err := safeUrl(map[string]any{"url": server}, "url", "authorization server URL")
		if err != nil {
			return nil, err
		}
		result.AuthorizationServers = append(result.AuthorizationServers, safe)
	}
	scopes, err := optionalStrings(input, "scopes_supported", "scopes_supported")
	if err != nil {
		return nil, err
	}
	result.ScopesSupported = scopes
	result.Extra = unknownMembers(input, "resource", "authorization_servers", "scopes_supported")
	return result, nil
}

// ParseAuthorizationServerMetadata validates an authorization-server
// metadata document.
func ParseAuthorizationServerMetadata(value any) (*AuthorizationServerMetadata, error) {
	input, err := object(value, "authorization server metadata")
	if err != nil {
		return nil, err
	}
	responseTypes, err := optionalStrings(input, "response_types_supported", "response_types_supported")
	if err != nil {
		return nil, err
	}
	if responseTypes == nil {
		return nil, errors.New("Invalid response_types_supported")
	}
	issuer, err := safeUrl(input, "issuer", "authorization server issuer")
	if err != nil {
		return nil, err
	}
	authorizationEndpoint, err := safeUrl(input, "authorization_endpoint", "authorization endpoint")
	if err != nil {
		return nil, err
	}
	tokenEndpoint, err := safeUrl(input, "token_endpoint", "token endpoint")
	if err != nil {
		return nil, err
	}
	result := &AuthorizationServerMetadata{
		Issuer:                 issuer,
		AuthorizationEndpoint:  authorizationEndpoint,
		TokenEndpoint:          tokenEndpoint,
		ResponseTypesSupported: responseTypes,
	}
	registration, err := optionalUrl(input, "registration_endpoint", "registration endpoint")
	if err != nil {
		return nil, err
	}
	result.RegistrationEndpoint = registration
	scopes, err := optionalStrings(input, "scopes_supported", "scopes_supported")
	if err != nil {
		return nil, err
	}
	result.ScopesSupported = scopes
	grants, err := optionalStrings(input, "grant_types_supported", "grant_types_supported")
	if err != nil {
		return nil, err
	}
	result.GrantTypesSupported = grants
	methods, err := optionalStrings(input, "token_endpoint_auth_methods_supported", "token_endpoint_auth_methods_supported")
	if err != nil {
		return nil, err
	}
	result.TokenEndpointAuthMethodsSupported = methods
	challenges, err := optionalStrings(input, "code_challenge_methods_supported", "code_challenge_methods_supported")
	if err != nil {
		return nil, err
	}
	result.CodeChallengeMethodsSupported = challenges
	if flag, ok := input["client_id_metadata_document_supported"].(bool); ok {
		result.ClientIDMetadataDocumentSupported = &flag
	}
	if flag, ok := input["authorization_response_iss_parameter_supported"].(bool); ok {
		result.AuthorizationResponseIssParameterSupported = &flag
	}
	result.Extra = unknownMembers(input,
		"issuer", "authorization_endpoint", "token_endpoint", "registration_endpoint",
		"scopes_supported", "response_types_supported", "grant_types_supported",
		"token_endpoint_auth_methods_supported", "code_challenge_methods_supported",
		"client_id_metadata_document_supported", "authorization_response_iss_parameter_supported")
	return result, nil
}

// ParseOAuthTokens validates a token response. `Number(null)` is 0 upstream,
// which would mark the token as expired at once; absent/null expires_in is
// treated as no expiry.
func ParseOAuthTokens(value any) (*OAuthTokens, error) {
	input, err := object(value, "OAuth token response")
	if err != nil {
		return nil, err
	}
	accessToken, err := requiredString(input, "access_token", "access_token")
	if err != nil {
		return nil, err
	}
	tokenType, err := requiredString(input, "token_type", "token_type")
	if err != nil {
		return nil, err
	}
	result := &OAuthTokens{AccessToken: accessToken, TokenType: tokenType}
	if !absent(input["expires_in"]) {
		number, ok := jsnum.Number(input["expires_in"])
		if !ok {
			return nil, errors.New("Invalid expires_in")
		}
		result.ExpiresIn = &number
	}
	scope, err := optionalString(input, "scope", "scope")
	if err != nil {
		return nil, err
	}
	result.Scope = scope
	refresh, err := optionalString(input, "refresh_token", "refresh_token")
	if err != nil {
		return nil, err
	}
	result.RefreshToken = refresh
	idToken, err := optionalString(input, "id_token", "id_token")
	if err != nil {
		return nil, err
	}
	result.IDToken = idToken
	return result, nil
}

// ParseClientInformation validates a dynamic registration response.
func ParseClientInformation(value any) (*OAuthClientInformationFull, error) {
	input, err := object(value, "OAuth client registration response")
	if err != nil {
		return nil, err
	}
	clientID, err := requiredString(input, "client_id", "client_id")
	if err != nil {
		return nil, err
	}
	result := &OAuthClientInformationFull{}
	result.ClientID = clientID
	secret, err := optionalString(input, "client_secret", "client_secret")
	if err != nil {
		return nil, err
	}
	result.ClientSecret = secret
	if issued, ok := numberValue(input["client_id_issued_at"]); ok && !absent(input["client_id_issued_at"]) {
		result.ClientIDIssuedAt = &issued
	}
	if expires, ok := numberValue(input["client_secret_expires_at"]); ok && !absent(input["client_secret_expires_at"]) {
		result.ClientSecretExpiresAt = &expires
	}
	redirects, err := optionalStrings(input, "redirect_uris", "redirect_uris")
	if err != nil {
		return nil, err
	}
	if redirects == nil {
		redirects = []string{}
	}
	result.RedirectURIs = redirects
	// Upstream spreads the registration response and overrides only the
	// identity fields, so the remaining metadata members pass through without
	// validation; unknown and wrongly typed members are D275.
	copyStringMember(input, "token_endpoint_auth_method", &result.TokenEndpointAuthMethod)
	copyStringsMember(input, "grant_types", &result.GrantTypes)
	copyStringsMember(input, "response_types", &result.ResponseTypes)
	copyStringMember(input, "client_name", &result.ClientName)
	copyStringMember(input, "application_type", &result.ApplicationType)
	copyStringMember(input, "client_uri", &result.ClientURI)
	copyStringMember(input, "logo_uri", &result.LogoURI)
	copyStringMember(input, "scope", &result.Scope)
	copyStringsMember(input, "contacts", &result.Contacts)
	copyStringMember(input, "tos_uri", &result.TOSURI)
	copyStringMember(input, "policy_uri", &result.PolicyURI)
	copyStringMember(input, "jwks_uri", &result.JWKSURI)
	if raw, ok := input["jwks"]; ok {
		if encoded, err := ai.MarshalJSON(raw); err == nil {
			result.JWKS = encoded
		}
	}
	copyStringMember(input, "software_id", &result.SoftwareID)
	copyStringMember(input, "software_version", &result.SoftwareVersion)
	copyStringMember(input, "software_statement", &result.SoftwareStatement)
	return result, nil
}

// copyStringMember copies a string member verbatim (an empty string is kept,
// as upstream's spread keeps it).
func copyStringMember(input map[string]any, key string, target **string) {
	if value, ok := input[key].(string); ok {
		text := value
		*target = &text
	}
}

// copyStringsMember copies an all-string array member; anything else is left
// for D275.
func copyStringsMember(input map[string]any, key string, target *[]string) {
	list, ok := input[key].([]any)
	if !ok {
		return
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		text, isString := item.(string)
		if !isString {
			return
		}
		out = append(out, text)
	}
	*target = out
}

// numberValue narrows a JSON number for fields upstream checks with
// `typeof value === "number"` (client registration timestamps), keeping
// fractions.
func numberValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return jsnum.Finite(v)
	case json.Number:
		n, err := v.Float64()
		if err != nil {
			return 0, false
		}
		return jsnum.Finite(n)
	}
	return 0, false
}
