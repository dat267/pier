package whatwgurl

import (
	"net/url"
	"testing"
)

// `new URL(" \thttps://ex\nample.com/a b\r\n ")` reads https://example.com/a%20b:
// the ends lose C0 controls and spaces, and tab, CR and LF go everywhere.
func TestStripWhitespaceMatchesTheParserPreprocessing(t *testing.T) {
	for in, want := range map[string]string{
		" \thttps://ex\nample.com/a b\r\n ": "https://example.com/a b",
		"\x00\x1fhttp://x/\x01":             "http://x/",
		// An INTERIOR C0 control or DEL is not removed: the parser percent-encodes it
		// through the URL code point / percent-encode rules, so the URL still parses.
		// Leaving it raw made url.Parse reject the whole value ("invalid control
		// character in URL"), which is how a hand-edited MCP server URL with a stray
		// control byte became "not an HTTP URL". Node gives a%01b / a%7Fb.
		"https://x.y/a\x01b":  "https://x.y/a%01b",
		"https://x.y/a\x7fb":  "https://x.y/a%7Fb",
		"https://example.com": "https://example.com",
		"":                    "",
	} {
		if got := StripWhitespace(in); got != want {
			t.Errorf("StripWhitespace(%q) = %q, want %q", in, got, want)
		}
	}
}

// Node's URL normalizes the port as it parses it, so a zero-padded default port
// is still the default one: `new URL("http://example.com:0080/z").origin` is
// "http://example.com". net/url keeps the port as written, so Origin has to
// normalize it itself.
func TestOriginNormalizes(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"http://LOCALHOST/x", "http://localhost"},
		{"https://Example.com:443/y", "https://example.com"},
		{"http://example.com:80/z", "http://example.com"},
		{"https://example.com:8443/z", "https://example.com:8443"},
		{"http://example.com:0080/z", "http://example.com"},
		{"http://example.com:080/z", "http://example.com"},
		{"https://example.com:0443/z", "https://example.com"},
		{"https://example.com:08443/z", "https://example.com:8443"},
		{"http://[::1]:0080/z", "http://[::1]"},
		{"http://example.com:0000/z", "http://example.com:0"},
		// pi v1.10.0 (23b38e60d) auth/oauth/openai-chatgpt.ts compares url.origin, and
		// an empty port is dropped by the URL parser rather than kept as a colon.
		{"http://h:/x", "http://h"},
	} {
		u, err := url.Parse(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		if got := Origin(u); got != tc.want {
			t.Errorf("Origin(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// ResolvePath applies the URL parser's path state. Node's URL gives these exact
// answers for http://h<path>, including the trailing-slash and repeated-slash
// cases that a naive segment filter gets wrong.
func TestResolvePathMatchesTheURLParser(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/auth/callback", "/auth/callback"},
		{"/auth/../auth/callback", "/auth/callback"},
		{"/auth/./callback", "/auth/callback"},
		{"/a/b/../..", "/"},
		{"/a/b/../../..", "/"},
		{"/../x", "/x"},
		{"/a//b", "/a//b"},
		{"/a/./", "/a/"},
		{"/a/../", "/"},
		{"/", "/"},
		{"/a/b/c/./../../d", "/a/d"},
	} {
		if got := ResolvePath(tc.path); got != tc.want {
			t.Errorf("ResolvePath(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

// TestDefaultPortCoversEverySpecialScheme pins D766. WHATWG's URL parser drops
// the default port of every *special* scheme, not just http and https: ws is 80,
// wss is 443 and ftp is 21. Node's `new URL("wss://h:443/a")` serializes as
// `wss://h/a`, and ftp, ws and wss serialize their default port away while every
// non-special scheme (`gopher`, `foo`) keeps what was written.
func TestDefaultPortCoversEverySpecialScheme(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"http://h:80/a", "http://h/a"},
		{"https://h:443/a", "https://h/a"},
		{"ws://h:80/a", "ws://h/a"},
		{"wss://h:443/a", "wss://h/a"},
		{"ftp://h:21/a", "ftp://h/a"},
		// A non-default port on a special scheme survives.
		{"ws://h:443/a", "ws://h:443/a"},
		{"wss://h:80/a", "wss://h:80/a"},
		{"ftp://h:80/a", "ftp://h:80/a"},
		// pi v1.10.0 (23b38e60d) auth/oauth/trusted-url.ts returns new URL(value).href,
		// which serializes every port as a number without leading zeros.
		{"https://h:08443/a", "https://h:8443/a"},
		{"http://h:0000/a", "http://h:0/a"},
		// A URL without a port keeps it absent.
		{"https://h/a", "https://h/a"},
		{"foo://h/a", "foo://h/a"},
		// A non-special scheme keeps its port.
		{"gopher://h:21/a", "gopher://h:21/a"},
		{"foo://h:80/a", "foo://h:80/a"},
	} {
		u, err := url.Parse(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		if got := Serialize(u); got != tc.want {
			t.Errorf("Serialize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestOriginDropsASpecialSchemesDefaultPort pins D766 for Origin.
func TestOriginDropsASpecialSchemesDefaultPort(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"ws://h:80/a", "ws://h"},
		{"wss://H:443/a", "wss://h"},
		{"ftp://h:21/a", "ftp://h"},
		{"ws://h:443/a", "ws://h:443"},
		{"gopher://h:21/a", "gopher://h:21"},
	} {
		u, err := url.Parse(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		if got := Origin(u); got != tc.want {
			t.Errorf("Origin(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// WHATWG percent-decodes only the host component: userinfo keeps its escapes
// verbatim, path/query escapes are not host input, and a colon-slash-slash
// inside a query is not the authority marker (Node's `new URL` accepts all
// these forms).
func TestDecodeHostEscapesOnlyDecodesTheHost(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"http://us%65r@example.com/", "http://us%65r@example.com/", true},
		{"http://user%20name@example.com/", "http://user%20name@example.com/", true},
		{"http://us%65r@ex%41mple.com/", "http://us%65r@example.com/", true},
		{"http://example.com\\path%41?x", "http://example.com\\path%41?x", true},
		{"http:example.com/foo?u=https://a%20b", "http:example.com/foo?u=https://a%20b", true},
		{"https://ex%41mple.com/", "https://example.com/", true},
		{"https://ex%20ample.com/", "", false},
		// Port escapes belong to the port parser, so they stay untouched here
		// (pi v1.10.0 23b38e60d packages/mcp/src/oauth/flow.ts new URL rejects
		// https://a.example:%31/).
		{"https://a.example:%31/", "https://a.example:%31/", true},
		{"https://[::1]:%31/", "https://[::1]:%31/", true},
		{"https://us%65r@ex%41mple.com:%31/", "https://us%65r@example.com:%31/", true},
	} {
		got, ok := DecodeHostEscapes(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("DecodeHostEscapes(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

// Reference: pi v1.10.0 (23b38e60d) uses new URL(value).href. The URL parser
// resolves dot segments on the escaped path, so %2F is not a segment boundary
// while %2e%2e is a dot segment, and it preserves the raw spelling of a kept
// segment. Resolving the decoded Path split / within a %2F segment into two
// segments, and clearing RawPath lost %2F from a kept segment.
func TestSerializeResolvesDotSegmentsOnEscapedPath(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://x.y/a%2Fb/../c", "https://x.y/c"},
		{"https://x.y/a%2Fb/./c", "https://x.y/a%2Fb/c"},
		{"https://x.y/a/%2e%2e/b", "https://x.y/b"},
		{"https://x.y/%7e", "https://x.y/%7e"},
	} {
		parsed, err := url.Parse(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		if got := Serialize(parsed); got != tc.want {
			t.Errorf("Serialize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
