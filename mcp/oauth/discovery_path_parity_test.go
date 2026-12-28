package oauth

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// Reference: pi v1.4.0 (4a080252), packages/mcp/src/oauth/discovery.ts.
// `new URL` removes dot segments from the path (including the `.`/`%2e` forms)
// before pathSuffix and the well-known candidates use it.
func TestBuildAuthorizationServerDiscoveryUrlsNormalizesDotSegments(t *testing.T) {
	cases := []struct {
		issuer string
		want   []string
	}{
		{
			"https://h/a/../b",
			[]string{
				"https://h/.well-known/oauth-authorization-server/b",
				"https://h/.well-known/openid-configuration/b",
				"https://h/b/.well-known/openid-configuration",
			},
		},
		{
			"https://h/./x",
			[]string{
				"https://h/.well-known/oauth-authorization-server/x",
				"https://h/.well-known/openid-configuration/x",
				"https://h/x/.well-known/openid-configuration",
			},
		},
		{
			"https://h/%2e%2e/y",
			[]string{
				"https://h/.well-known/oauth-authorization-server/y",
				"https://h/.well-known/openid-configuration/y",
				"https://h/y/.well-known/openid-configuration",
			},
		},
		{
			"https://h/a/%2e/b",
			[]string{
				"https://h/.well-known/oauth-authorization-server/a/b",
				"https://h/.well-known/openid-configuration/a/b",
				"https://h/a/b/.well-known/openid-configuration",
			},
		},
		{
			"https://h/a/%2e./b",
			[]string{
				"https://h/.well-known/oauth-authorization-server/b",
				"https://h/.well-known/openid-configuration/b",
				"https://h/b/.well-known/openid-configuration",
			},
		},
		{
			"https://h/a/..",
			[]string{
				"https://h/.well-known/oauth-authorization-server",
				"https://h/.well-known/openid-configuration",
			},
		},
		{
			"https://h/a//../b",
			[]string{
				"https://h/.well-known/oauth-authorization-server/a/b",
				"https://h/.well-known/openid-configuration/a/b",
				"https://h/a/b/.well-known/openid-configuration",
			},
		},
		{
			// Intentional difference (ARCHITECTURE, M32): the reference's
			// `new URL("//x/.well-known/...", origin)` treats //x as another
			// host; pier keeps every candidate on the issuer's origin.
			"https://h//x",
			[]string{
				"https://h/.well-known/oauth-authorization-server//x",
				"https://h/.well-known/openid-configuration//x",
				"https://h//x/.well-known/openid-configuration",
			},
		},
	}
	for _, testCase := range cases {
		var got []string
		for _, candidate := range BuildAuthorizationServerDiscoveryUrls(testCase.issuer) {
			got = append(got, candidate.URL)
		}
		if !slices.Equal(got, testCase.want) {
			t.Errorf("BuildAuthorizationServerDiscoveryUrls(%q):\n%v\nwant:\n%v", testCase.issuer, got, testCase.want)
		}
	}
}

// The reference compares normalized WHATWG paths, so an issuer reached through
// dot segments still matches the resource it advertises.
func TestSelectResourceComparesNormalizedPaths(t *testing.T) {
	resource := "https://h/b/mcp"
	matched, err := SelectResource("https://h/a/../b/mcp", &OAuthProtectedResourceMetadata{Resource: resource})
	if err != nil || matched == nil || *matched != resource {
		t.Fatalf("SelectResource = %v/%v, want %q", matched, err, resource)
	}
	if _, err := SelectResource("https://h/a/../b/mcp", &OAuthProtectedResourceMetadata{Resource: "https://h/other/mcp"}); err == nil {
		t.Fatal("a different normalized path matched")
	}
}

// End-to-end: the reference requests only the normalized well-known URL.
func TestDiscoverAuthorizationServerMetadataNormalizesDotSegments(t *testing.T) {
	var requested []string
	var issuer string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requested = append(requested, request.URL.Path)
		if request.URL.Path != "/.well-known/oauth-authorization-server/b" {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		writer.Header().Set("content-type", "application/json")
		_ = json.NewEncoder(writer).Encode(map[string]any{
			"issuer":                   issuer,
			"authorization_endpoint":   issuer + "/authorize",
			"token_endpoint":           issuer + "/token",
			"response_types_supported": []string{"code"},
		})
	}))
	defer server.Close()
	issuer = server.URL + "/a/../b"

	metadata, err := DiscoverAuthorizationServerMetadata(context.Background(), issuer, DiscoveryOptions{})
	if err != nil || metadata == nil {
		t.Fatalf("discovery failed: metadata=%v err=%v requested=%v", metadata, err, requested)
	}
	if strings.Join(requested, "\n") != "/.well-known/oauth-authorization-server/b" {
		t.Fatalf("requested %v, want only the normalized candidate", requested)
	}
}

// TestBuildAuthorizationServerDiscoveryUrlsSerializesLikeWHATWG pins D764.
// discovery.ts:107-117 builds each candidate with
// `new URL(relative, issuer.origin)`. `issuer.origin` is a string, so the host is
// lowercased and a default port dropped, even though `parseWHATWGURL` keeps the
// input spelling (allowed only for component-only readers, D276). These candidate
// strings are the actual discovery request URLs, so D541's rule applies: a URL
// that feeds a request takes the full WHATWG serialization. The `//`-suffix
// protocol-relative quirk stays unfollowed per D324.
func TestBuildAuthorizationServerDiscoveryUrlsSerializesLikeWHATWG(t *testing.T) {
	cases := []struct {
		issuer string
		want   []string
	}{
		{
			// issuer.origin is `https://h`: the host is lowercased in every candidate.
			"HTTPS://H/A",
			[]string{
				"https://h/.well-known/oauth-authorization-server/A",
				"https://h/.well-known/openid-configuration/A",
				"https://h/A/.well-known/openid-configuration",
			},
		},
	}
	for _, testCase := range cases {
		urls := BuildAuthorizationServerDiscoveryUrls(testCase.issuer)
		got := make([]string, 0, len(urls))
		for _, candidate := range urls {
			got = append(got, candidate.URL)
		}
		if len(got) != len(testCase.want) {
			t.Errorf("%q: urls = %v, want %v", testCase.issuer, got, testCase.want)
			continue
		}
		for i := range testCase.want {
			if got[i] != testCase.want[i] {
				t.Errorf("%q: urls[%d] = %q, want %q", testCase.issuer, i, got[i], testCase.want[i])
			}
		}
	}
}

// pi v1.10.0 23b38e60d: `new URL(value).href` normalizes the host as well as
// lowercasing it — a legacy IPv4 spelling collapses to dotted quad, an IPv4-mapped
// IPv6 literal takes its hex form, and a non-ASCII host becomes its punycode
// A-label. whatwgSerialize applied only the lowercasing, so a resource_metadata
// header or an origin fallback carrying one of those spellings was stored in a
// form the reference never produces (and, for a non-ASCII host, with a
// percent-encoded host).
func TestWhatwgSerializeNormalizesTheHost(t *testing.T) {
	for _, testCase := range []struct {
		input string
		want  string
	}{
		{"http://2130706433/meta", "http://127.0.0.1/meta"},
		{"http://é.example/meta", "http://xn--9ca.example/meta"},
		{"http://[::ffff:127.0.0.1]/meta", "http://[::ffff:7f00:1]/meta"},
		// A bracketed IPv6 literal keeps its brackets whenever the URL is
		// serialized; dropping them turned `[::1]` into the invalid
		// `http://::1/` and lost an explicit port on a mapped address.
		{"http://[::1]/meta", "http://[::1]/meta"},
		{"http://[::1]:8080/meta", "http://[::1]:8080/meta"},
		{"http://[1:2:3:4:5:6:7:8]:8080/meta", "http://[1:2:3:4:5:6:7:8]:8080/meta"},
		{"http://[::ffff:127.0.0.1]:8443/meta", "http://[::ffff:7f00:1]:8443/meta"},
		{"https://[::ffff:127.0.0.1]:443/meta", "https://[::ffff:7f00:1]/meta"},
		{"https://MCP.example:443/meta", "https://mcp.example/meta"},
		{"https://mcp.example:08443/meta", "https://mcp.example:8443/meta"},
		{"http://mcp.example:0000/meta", "http://mcp.example:0/meta"},
	} {
		parsed, err := parseWHATWGURL(testCase.input)
		if err != nil {
			t.Fatalf("%q: %v", testCase.input, err)
		}
		if got := whatwgSerialize(parsed); got != testCase.want {
			t.Errorf("%q: got %q, want %q", testCase.input, got, testCase.want)
		}
	}
}

// pi v1.10.0 23b38e60d discovery.ts:75 and :84 build the metadata request with
// `new URL(..., server.origin)`, so the requested URL is the WHATWG serialization:
// the host is lowercased and normalized and the scheme's default port dropped.
// The port copied `server.Scheme`/`server.Host` into the request URL, so an
// input spelling such as `HTTPS://MCP.EXAMPLE:443` reached the server as the
// Host header `MCP.EXAMPLE:443` instead.
func TestDiscoverProtectedResourceMetadataRequestsTheWHATWGSerialization(t *testing.T) {
	for _, testCase := range []struct {
		serverURL string
		want      string
	}{
		{"HTTPS://MCP.EXAMPLE:443/mcp", "https://mcp.example/.well-known/oauth-protected-resource/mcp"},
		{"https://mcp.example:443/mcp", "https://mcp.example/.well-known/oauth-protected-resource/mcp"},
		{"http://mcp.example:80/a/b?q=1", "http://mcp.example/.well-known/oauth-protected-resource/a/b"},
	} {
		var requested []string
		fetch := func(_ context.Context, request *http.Request) (*http.Response, error) {
			requested = append(requested, request.URL.String())
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"resource":"https://mcp.example/"}`)),
			}, nil
		}
		if _, err := DiscoverProtectedResourceMetadata(context.Background(), testCase.serverURL, DiscoveryOptions{Fetch: fetch}); err != nil {
			t.Fatalf("%q: %v", testCase.serverURL, err)
		}
		if len(requested) != 1 || requested[0] != testCase.want {
			t.Errorf("%q: requests = %v, want [%s]", testCase.serverURL, requested, testCase.want)
		}
	}
}

// pi v1.10.0 23b38e60d discovery.ts:161 calls discoverProtectedResourceMetadata
// without a protocolVersion, so that document is always requested with
// LATEST_PROTOCOL_VERSION even when the caller asked for an older one; only the
// authorization-server candidates take the caller's version. DiscoverOAuthServerInfo
// forwarded the caller's version to both.
func TestDiscoverOAuthServerInfoKeepsTheLatestResourceMetadataVersion(t *testing.T) {
	var resourceVersion string
	fetch := func(_ context.Context, request *http.Request) (*http.Response, error) {
		if strings.Contains(request.URL.Path, "oauth-protected-resource") {
			resourceVersion = request.Header.Get("MCP-Protocol-Version")
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
				`{"resource":"https://a.example/m"}`))}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	if _, err := DiscoverOAuthServerInfo(context.Background(), "https://a.example/mcp", DiscoveryOptions{
		Fetch:           fetch,
		ProtocolVersion: "2025-06-18",
	}); err != nil {
		t.Fatalf("DiscoverOAuthServerInfo = %v", err)
	}
	if resourceVersion != LatestProtocolVersion {
		t.Errorf("resource metadata MCP-Protocol-Version = %q, want %q", resourceVersion, LatestProtocolVersion)
	}
}

// TestDiscoverOAuthServerInfoSerializesTheOriginFallback pins D765.
// discovery.ts:190 falls back to `String(new URL("/", serverUrl))`, which is the
// WHATWG serialization: the host is lowercased, the scheme's default port is
// dropped, and the path becomes "/". The port copied the parsed URL and set
// Path = "/", keeping the input's host spelling and its explicit default port —
// yet this string is both the authorization server URL stored in
// OAuthServerInfo and the base the discovery request is built from.
func TestDiscoverOAuthServerInfoSerializesTheOriginFallback(t *testing.T) {
	cases := []struct {
		serverURL string
		want      string
	}{
		{"https://mcp.example/mcp", "https://mcp.example/"},
		// `new URL` lowercases the host while parsing.
		{"HTTPS://MCP.EXAMPLE/MCP", "https://mcp.example/"},
		// The scheme's default port is dropped.
		{"https://mcp.example:443/mcp", "https://mcp.example/"},
		{"http://mcp.example:80/mcp", "http://mcp.example/"},
		// A non-default port survives, and so does userinfo.
		{"https://mcp.example:8443/mcp", "https://mcp.example:8443/"},
		{"https://user:pw@mcp.example/mcp", "https://user:pw@mcp.example/"},
		// Query and fragment are dropped.
		{"https://mcp.example/mcp?q=1#f", "https://mcp.example/"},
	}
	for _, testCase := range cases {
		fetch := func(_ context.Context, _ *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		info, err := DiscoverOAuthServerInfo(context.Background(), testCase.serverURL, DiscoveryOptions{Fetch: fetch})
		if err != nil {
			t.Errorf("%q: err = %v", testCase.serverURL, err)
			continue
		}
		if info.AuthorizationServerURL != testCase.want {
			t.Errorf("%q: AuthorizationServerURL = %q, want %q", testCase.serverURL, info.AuthorizationServerURL, testCase.want)
		}
	}
}

// TestWwwAuthenticateDropsASpecialSchemesDefaultPort pins D766 at the
// whatwgSerialize call site. `new URL(value).href` drops the default port of
// every WHATWG special scheme, so a resource_metadata URL on ws:80 or ftp:21
// serializes without its port.
func TestWwwAuthenticateDropsASpecialSchemesDefaultPort(t *testing.T) {
	for _, tc := range []struct{ header, want string }{
		{`Bearer resource_metadata="wss://h:443/m"`, "wss://h/m"},
		{`Bearer resource_metadata="ws://h:80/m"`, "ws://h/m"},
		{`Bearer resource_metadata="ftp://h:21/m"`, "ftp://h/m"},
		{`Bearer resource_metadata="https://h:443/m"`, "https://h/m"},
		{`Bearer resource_metadata="https://h:08443/m"`, "https://h:8443/m"},
		// A non-default port and a non-special scheme both survive.
		{`Bearer resource_metadata="wss://h:80/m"`, "wss://h:80/m"},
		{`Bearer resource_metadata="gopher://h:21/m"`, "gopher://h:21/m"},
	} {
		challenge := ParseWwwAuthenticate(tc.header)
		if challenge.ResourceMetadataURL == nil {
			t.Errorf("%q: ResourceMetadataURL is nil", tc.header)
			continue
		}
		if got := *challenge.ResourceMetadataURL; got != tc.want {
			t.Errorf("%q: ResourceMetadataURL = %q, want %q", tc.header, got, tc.want)
		}
	}
}
