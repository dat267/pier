package oauth

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/whatwgurl"

	"github.com/dat267/pier/internal/boundedio"
	"github.com/dat267/pier/internal/jsnum"
	"github.com/dat267/pier/mcp/protocol"
)

// oauthResponseBodyLimit bounds a successful discovery, token, or registration
// document. Real documents are a few KB; the cap keeps a misconfigured or
// hostile authorization server from buffering without bound before validation
// (D341).
const oauthResponseBodyLimit = 1 << 20

// McpFetch performs HTTP requests (upstream's fetch injection).
type McpFetch func(ctx context.Context, request *http.Request) (*http.Response, error)

// defaultRequestTimeout bounds one discovery fetch that does not carry its own
// deadline, matching the 30s MCP request timeout (D255).
var defaultRequestTimeout = 30 * time.Second

// cancelOnCloseBody releases a request context when the caller is done with the
// response.
type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// defaultFetch is the platform client, called without a receiver (#10188). Its
// response is bounded by defaultRequestTimeout or the caller's earlier
// deadline, and closing the body releases the timer.
func defaultFetch(ctx context.Context, request *http.Request) (*http.Response, error) {
	requestCtx, cancel := context.WithTimeout(ctx, defaultRequestTimeout)
	response, err := http.DefaultClient.Do(request.WithContext(requestCtx))
	if err != nil {
		cancel()
		return nil, err
	}
	response.Body = &cancelOnCloseBody{ReadCloser: response.Body, cancel: cancel}
	return response, nil
}

// LatestProtocolVersion re-exports the MCP version for metadata requests.
const LatestProtocolVersion = protocol.LatestProtocolVersion

func splitJSScope(value string) []string {
	return strings.FieldsFunc(value, jsnum.Whitespace)
}

func discard(response *http.Response) {
	if response == nil || response.Body == nil {
		return
	}
	// Like upstream body.cancel(), abandon the response without waiting for
	// bytes that could stall discovery's next candidate until timeout.
	_ = response.Body.Close()
}

// isDiscoveryMiss: 4xx and 502 mean "not here", so discovery tries the next
// candidate URL.
func isDiscoveryMiss(status int) bool {
	return status >= 400 && status < 500 || status == 502
}

// pathSuffix is the path part of a `/.well-known/<kind><path>` URL; empty
// for the root path.
func pathSuffix(pathname string) string {
	if before, ok := strings.CutSuffix(pathname, "/"); ok {
		return before
	}
	return pathname
}

const jsWhitespaceClass = `\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

// field pulls one auth-param out of a challenge header; an empty value
// (`scope=""`) carries no information and counts as absent.
func field(header, name string) *string {
	// Parameter names are ASCII literals. Go's (?i) would also match Unicode
	// folds such as long s, unlike JavaScript's /i without /u.
	var pattern strings.Builder
	for _, char := range name {
		if char >= 'a' && char <= 'z' {
			pattern.WriteByte('[')
			pattern.WriteRune(char)
			pattern.WriteRune(char - ('a' - 'A'))
			pattern.WriteByte(']')
		} else {
			pattern.WriteString(regexp.QuoteMeta(string(char)))
		}
	}
	re, err := regexp.Compile(`(?:^|[,` + jsWhitespaceClass + `])` + pattern.String() + `=(?:"([^"]*)"|([^` + jsWhitespaceClass + `,]+))`)
	if err != nil {
		return nil
	}
	match := re.FindStringSubmatch(header)
	if match == nil {
		return nil
	}
	value := match[1]
	if value == "" {
		value = match[2]
	}
	if value == "" {
		return nil
	}
	return &value
}

// ParseWwwAuthenticate parses a bearer (or dpop) challenge (upstream
// parseWwwAuthenticate).
func ParseWwwAuthenticate(header string) OAuthChallenge {
	if header == "" {
		return OAuthChallenge{}
	}
	scheme := strings.TrimLeftFunc(header, jsnum.Whitespace)
	if end := strings.IndexFunc(scheme, jsnum.Whitespace); end >= 0 {
		scheme = scheme[:end]
	}
	if scheme == "" {
		return OAuthChallenge{}
	}
	scheme = strings.ToLower(scheme)
	if scheme != "bearer" && scheme != "dpop" {
		return OAuthChallenge{}
	}
	challenge := OAuthChallenge{
		Scope:            field(header, "scope"),
		Error:            field(header, "error"),
		ErrorDescription: field(header, "error_description"),
	}
	if resourceMetadata := field(header, "resource_metadata"); resourceMetadata != nil {
		if parsed, err := parseWHATWGURL(*resourceMetadata); err == nil && parsed.Scheme != "" {
			// `new URL(value)` stores the WHATWG serialization, not the header's
			// spelling: the host is lowercased, the default port dropped, the root
			// path added and the path percent-encoded (D541).
			normalized := whatwgSerialize(parsed)
			challenge.ResourceMetadataURL = &normalized
		}
	}
	return challenge
}

func fetchMetadata(ctx context.Context, fetch McpFetch, rawURL *url.URL, protocolVersion string) (*http.Response, error) {
	// discovery.ts fetches a `URL`, so the request carries its WHATWG serialization:
	// the host lowercased and normalized and the scheme's default port dropped
	// (D541). Building the request from the parsed components instead sent a Host
	// header in the input's spelling, like `MCP.EXAMPLE:443`.
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, whatwgSerialize(rawURL), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("MCP-Protocol-Version", protocolVersion)
	return fetch(ctx, request)
}

// DiscoverProtectedResourceMetadata loads the RFC 9728 document (upstream
// discoverProtectedResourceMetadata).
func DiscoverProtectedResourceMetadata(ctx context.Context, serverURL string, options DiscoveryOptions) (*OAuthProtectedResourceMetadata, error) {
	fetch := options.Fetch
	if fetch == nil {
		fetch = defaultFetch
	}
	version := cmp.Or(options.ProtocolVersion, LatestProtocolVersion)
	server, err := parseWHATWGURL(serverURL)
	if err != nil {
		return nil, err
	}
	target := url.URL{Scheme: server.Scheme, Host: server.Host}
	serverPath := server.EscapedPath()
	if options.ResourceMetadataURL != nil {
		configured, err := parseWHATWGURL(*options.ResourceMetadataURL)
		if err != nil {
			return nil, err
		}
		target = *configured
	} else if suffix := pathSuffix(serverPath); suffix != "" {
		// Upstream joins the well-known path onto the origin, replacing the
		// server path (and dropping userinfo, query and fragment).
		setEscapedPath(&target, "/.well-known/oauth-protected-resource"+suffix)
	} else {
		target.Path = "/.well-known/oauth-protected-resource"
	}
	response, err := fetchMetadata(ctx, fetch, &target, version)
	if err != nil {
		return nil, err
	}
	if options.ResourceMetadataURL == nil && serverPath != "" && serverPath != "/" && isDiscoveryMiss(response.StatusCode) {
		discard(response)
		fallback := url.URL{Scheme: server.Scheme, Host: server.Host, Path: "/.well-known/oauth-protected-resource"}
		response, err = fetchMetadata(ctx, fetch, &fallback, version)
		if err != nil {
			return nil, err
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		status := response.StatusCode
		discard(response)
		return nil, &statusError{message: fmt.Sprintf("HTTP %d loading OAuth protected resource metadata", status)}
	}
	decoded, err := decodeMetadataBody(response)
	if err != nil {
		return nil, err
	}
	return ParseProtectedResourceMetadata(decoded)
}

// stripResponseBOM removes one leading UTF-8 BOM, which Response.text() and
// Response.json() strip through TextDecoder before JSON.parse.
func stripResponseBOM(body []byte) []byte {
	return bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF})
}

// decodeMetadataBody reads a metadata response's bounded body, closes it and
// decodes the JSON.
func decodeMetadataBody(response *http.Response) (any, error) {
	body, err := boundedio.ReadAll(response.Body, oauthResponseBodyLimit)
	_ = response.Body.Close()
	if err != nil {
		return nil, err
	}
	var decoded any
	if err = json.Unmarshal(stripResponseBOM(body), &decoded); err != nil {
		// JSON.parse keeps a number outside float64 range as Infinity and the
		// metadata validation ignores or carries an unrelated member, while
		// encoding/json rejects the whole document (D840's class).
		if record, ok := ai.ParseJavaScriptRecord(stripResponseBOM(body)); ok {
			decoded = record
		} else {
			return nil, err
		}
	}
	return decoded, nil
}

// DiscoveryOptions carries the shared discovery parameters (upstream's
// per-function options objects).
type DiscoveryOptions struct {
	ResourceMetadataURL            *string
	AuthorizationServerMetadataURL *string
	Fetch                          McpFetch
	ProtocolVersion                string
	SkipIssuerValidation           bool
}

// BuildAuthorizationServerDiscoveryUrls lists the well-known candidates for
// an issuer (upstream buildAuthorizationServerDiscoveryUrls).
func BuildAuthorizationServerDiscoveryUrls(authorizationServerURL string) []struct {
	URL  string
	Type string // "oauth" | "oidc"
} {
	issuer, err := parseWHATWGURL(authorizationServerURL)
	if err != nil {
		return nil
	}
	path := pathSuffix(issuer.EscapedPath())
	urls := []struct {
		URL  string
		Type string
	}{
		{joinPath(*issuer, "/.well-known/oauth-authorization-server"+path), "oauth"},
		{joinPath(*issuer, "/.well-known/openid-configuration"+path), "oidc"},
	}
	if path != "" {
		urls = append(urls, struct {
			URL  string
			Type string
		}{joinPath(*issuer, path+"/.well-known/openid-configuration"), "oidc"})
	}
	return urls
}

func joinPath(base url.URL, suffix string) string {
	// Upstream resolves each candidate against `issuer.origin`
	// (discovery.ts:111-115) with `new URL(relative, origin)`. `origin` is a
	// string, so the host is lowercased and a default port dropped; and a suffix
	// beginning `//` is protocol-relative, which discards the host entirely
	// (`https://h//` yields `https://.well-known/openid-configuration`). The
	// candidate string is the actual request URL, so D541's serialization rule
	// applies rather than D276's component-only spelling (D764).
	origin := whatwgSerialize(&url.URL{Scheme: base.Scheme, Host: base.Host, Path: "/"})
	joined := "/" + suffix
	if strings.HasPrefix(suffix, "/") {
		// Resolve against the origin's root the way WHATWG does, then let
		// parseWHATWGURL collapse dot segments in the result.
		// D324 deliberately keeps every candidate on the issuer's origin, so a
		// `//`-leading suffix stays a path here rather than becoming an authority.
		joined = suffix
	}
	candidate := strings.TrimSuffix(origin, "/") + joined
	resolved, err := parseWHATWGURL(candidate)
	if err != nil {
		return candidate
	}
	return resolved.String()
}

func setEscapedPath(target *url.URL, escapedPath string) {
	decoded, err := url.PathUnescape(escapedPath)
	if err != nil {
		target.Path = escapedPath
		target.RawPath = ""
		return
	}
	target.Path = decoded
	target.RawPath = escapedPath
}

// DiscoverAuthorizationServerMetadata walks the well-known candidates
// (upstream discoverAuthorizationServerMetadata).
func DiscoverAuthorizationServerMetadata(ctx context.Context, authorizationServerURL string, options DiscoveryOptions) (*AuthorizationServerMetadata, error) {
	fetch := options.Fetch
	if fetch == nil {
		fetch = defaultFetch
	}
	protocolVersion := cmp.Or(options.ProtocolVersion, LatestProtocolVersion)
	for _, candidate := range BuildAuthorizationServerDiscoveryUrls(authorizationServerURL) {
		parsed, err := url.Parse(candidate.URL)
		if err != nil {
			continue
		}
		response, err := fetchMetadata(ctx, fetch, parsed, protocolVersion)
		if err != nil {
			return nil, err
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			status := response.StatusCode
			discard(response)
			if isDiscoveryMiss(status) {
				continue
			}
			return nil, &statusError{message: fmt.Sprintf("HTTP %d loading authorization server metadata from %s", status, candidate.URL)}
		}
		decoded, err := decodeMetadataBody(response)
		if err != nil {
			return nil, err
		}
		metadata, err := ParseAuthorizationServerMetadata(decoded)
		if err != nil {
			return nil, err
		}
		if !options.SkipIssuerValidation {
			expected := authorizationServerURL
			// URL parsing adds a trailing slash to bare origins, so compare
			// without one on either side.
			trim := func(value string) string { return strings.TrimSuffix(value, "/") }
			if trim(metadata.Issuer) != trim(expected) {
				return nil, &OAuthIssuerMismatchError{Expected: expected, Received: &metadata.Issuer}
			}
		}
		return metadata, nil
	}
	return nil, nil
}

// DiscoverOAuthServerInfo discovers the protected resource and authorization
// server (upstream discoverOAuthServerInfo).
func DiscoverOAuthServerInfo(ctx context.Context, serverURL string, options DiscoveryOptions) (*OAuthServerInfo, error) {
	fetch := options.Fetch
	if fetch == nil {
		fetch = defaultFetch
	}
	var resourceMetadata *OAuthProtectedResourceMetadata
	resource, err := DiscoverProtectedResourceMetadata(ctx, serverURL, DiscoveryOptions{
		ResourceMetadataURL: options.ResourceMetadataURL,
		Fetch:               fetch,
		// discovery.ts:161 does not forward the caller's protocolVersion, so the
		// resource document is always requested with the latest one; only the
		// authorization-server candidates take the caller's version.
		ProtocolVersion: LatestProtocolVersion,
	})
	if err == nil {
		resourceMetadata = resource
	} else if isNetworkError(err) {
		// Upstream rethrows only TypeErrors (network failures); status and
		// parse errors on the optional document are swallowed.
		return nil, err
	}
	if options.AuthorizationServerMetadataURL != nil {
		parsed, err := parseWHATWGURL(*options.AuthorizationServerMetadataURL)
		if err != nil {
			return nil, err
		}
		response, err := fetchMetadata(ctx, fetch, parsed, LatestProtocolVersion)
		if err != nil {
			return nil, err
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			status := response.StatusCode
			discard(response)
			return nil, &statusError{message: fmt.Sprintf("HTTP %d loading authorization server metadata from %s", status, parsed)}
		}
		decoded, err := decodeMetadataBody(response)
		if err != nil {
			return nil, err
		}
		metadata, err := ParseAuthorizationServerMetadata(decoded)
		if err != nil {
			return nil, err
		}
		return &OAuthServerInfo{AuthorizationServerURL: metadata.Issuer, AuthorizationServerMetadata: metadata, ResourceMetadata: resourceMetadata}, nil
	}
	var authorizationServerURL string
	if resourceMetadata != nil && len(resourceMetadata.AuthorizationServers) > 0 {
		authorizationServerURL = resourceMetadata.AuthorizationServers[0]
	} else {
		parsed, err := parseWHATWGURL(serverURL)
		if err != nil {
			return nil, err
		}
		// discovery.ts:190 falls back to `String(new URL("/", serverUrl))`, the
		// WHATWG serialization: the host lowercased, the default port dropped and
		// the path "/". This string is both the stored authorization server URL
		// and the base every candidate is built from, so it takes the full
		// serialization rather than the input spelling (D765).
		root := *parsed
		root.Path = "/"
		root.RawPath = ""
		root.RawQuery = ""
		root.ForceQuery = false
		root.Fragment = ""
		root.RawFragment = ""
		authorizationServerURL = whatwgSerialize(&root)
	}
	metadata, err := DiscoverAuthorizationServerMetadata(ctx, authorizationServerURL, DiscoveryOptions{
		Fetch:                fetch,
		SkipIssuerValidation: options.SkipIssuerValidation,
		ProtocolVersion:      options.ProtocolVersion,
	})
	if err != nil {
		return nil, err
	}
	return &OAuthServerInfo{AuthorizationServerURL: authorizationServerURL, AuthorizationServerMetadata: metadata, ResourceMetadata: resourceMetadata}, nil
}

// isNetworkError mirrors upstream's TypeError reservation: status and
// validation failures on the optional protected-resource document are
// swallowed, network failures are not.
func isNetworkError(err error) bool {
	if _, ok := errors.AsType[*statusError](err); ok {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	if _, ok := errors.AsType[*url.Error](err); ok {
		return true
	}
	var networkErr net.Error
	return errors.As(err, &networkErr)
}

// ResourceURLFromServerURL strips the fragment (upstream
// resourceUrlFromServerUrl).
func ResourceURLFromServerURL(value string) string {
	parsed, err := parseWHATWGURL(value)
	if err != nil {
		return value
	}
	parsed.Fragment = ""
	return parsed.String()
}

// statusError is a typed HTTP-status failure; discovery reserves network
// errors (upstream TypeError) but swallows these.
type statusError struct {
	message string
}

func (e *statusError) Error() string { return e.message }

// SelectResource validates the metadata's resource against the MCP server
// URL (upstream selectResource).
func SelectResource(serverURL string, metadata *OAuthProtectedResourceMetadata) (*string, error) {
	if metadata == nil {
		return nil, nil
	}
	requested, err := parseWHATWGURL(ResourceURLFromServerURL(serverURL))
	if err != nil {
		return nil, err
	}
	configured, err := parseWHATWGURL(metadata.Resource)
	if err != nil {
		return nil, fmt.Errorf("Protected resource %s does not match MCP server %s", metadata.Resource, requested)
	}
	if whatwgurl.Origin(requested) != whatwgurl.Origin(configured) {
		return nil, fmt.Errorf("Protected resource %s does not match MCP server %s", metadata.Resource, requested)
	}
	requestedPath := ensureSlash(requested.EscapedPath())
	configuredPath := ensureSlash(configured.EscapedPath())
	if !strings.HasPrefix(requestedPath, configuredPath) {
		return nil, fmt.Errorf("Protected resource %s does not match MCP server %s", metadata.Resource, requested)
	}
	return &metadata.Resource, nil
}

func ensureSlash(path string) string {
	if strings.HasSuffix(path, "/") {
		return path
	}
	return path + "/"
}
