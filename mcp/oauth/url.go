package oauth

import (
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/dat267/pier/internal/whatwgurl"
)

// parseWHATWGURL parses an externally supplied URL (a config value, a server
// header or a discovery document member) the way the reference's `new URL`
// does before reading its components.
func parseWHATWGURL(value string) (*url.URL, error) {
	value = whatwgurl.StripWhitespace(value)
	value = normalizeSpecialSchemeBackslashes(value)
	// WHATWG decodes a percent-escaped host before validating it, so
	// `http://loc%61lhost/` is `http://localhost/`; Go's url.Parse refuses any
	// escape in the authority. Same fix D707 applied to parseMcpHTTPURL, now on
	// the shared entry point so every component reader sees the decoded host
	// (D767).
	decoded, ok := whatwgurl.DecodeHostEscapes(value)
	if !ok {
		return nil, errors.New("invalid URL host escape")
	}
	parsed, err := url.Parse(decoded)
	if err != nil {
		return nil, err
	}
	// `new URL` lowercases the hostname while parsing; Go's url.Parse keeps the
	// spelling. The per-call normalization (lowercaseHost) applies it only where
	// the string itself is compared, so D276's spelling stays as it was.
	// `new URL` removes dot segments while it parses the path; every consumer
	// (well-known candidates, resource matching) reads that normalized pathname.
	if escaped := parsed.EscapedPath(); escaped != "" {
		if normalized := normalizeDotSegments(escaped); normalized != escaped {
			setEscapedPath(parsed, normalized)
		}
	}
	return parsed, nil
}

// lowercaseHost turns url into its WHATWG serialization as far as the host goes:
// `new URL` lowercases it while parsing. Callers that compare or report the URL
// string use this; callers that read only its components do not need it (D276
// records the port keeping the spelling elsewhere).
func lowercaseHost(url *url.URL) *url.URL {
	if url == nil || url.Host == "" {
		return url
	}
	copied := *url
	host := strings.ToLower(copied.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := copied.Port(); port != "" {
		host = host + ":" + normalizeSerializedPort(port)
	}
	copied.Host = host
	return &copied
}

// normalizeSerializedPort rewrites a numeric port the way the WHATWG parser
// serializes it: as its decimal value without leading zeros. Go keeps the
// spelling, so `:08443` otherwise survived into a request URL and a
// credential-store key; D848 covered only the default port.
func normalizeSerializedPort(port string) string {
	if port == "" {
		return ""
	}
	for index := 0; index < len(port); index++ {
		if port[index] < '0' || port[index] > '9' {
			return port
		}
	}
	trimmed := strings.TrimLeft(port, "0")
	if trimmed == "" {
		return "0"
	}
	return trimmed
}

// whatwgSerialize returns the WHATWG serialization the reference gets from
// `new URL(value).href`: the host lowercased and normalized, the scheme's
// default port dropped, and a path (the root at minimum) always present.
// parseWHATWGURL leaves those alone so D276's spelling rule holds for
// component-only readers; a caller that stores or compares the string uses this.
func whatwgSerialize(value *url.URL) string {
	if value == nil {
		return ""
	}
	serialized := *lowercaseHost(value)
	// `new URL` normalizes the host while parsing, not only its case: a legacy
	// IPv4 spelling collapses to dotted quad, an IPv6 literal is compressed (and
	// an IPv4-mapped one written in hex groups), and a non-ASCII host becomes its
	// punycode A-label (normalizeURLHost, D703). Without this a resource_metadata
	// header or an origin fallback kept a form the reference never produces, and a
	// non-ASCII host kept a percent-encoded host that no URL reader expects.
	if hostname := serialized.Hostname(); hostname != "" {
		port := serialized.Port()
		normalized := normalizeURLHost(hostname)
		if normalized != hostname {
			if strings.Contains(normalized, ":") {
				normalized = "[" + normalized + "]"
			}
			serialized.Host = normalized
			if port != "" {
				serialized.Host += ":" + port
			}
		}
	}
	// Every WHATWG *special* scheme drops its default port, not just http and
	// https (D766): ws is 80, wss is 443 and ftp is 21. A non-special scheme
	// keeps the port it was given.
	switch scheme := strings.ToLower(serialized.Scheme); scheme {
	case "http", "ws":
		if isDefaultPort(&serialized, "80") {
			serialized.Host = hostWithoutPort(&serialized)
		}
	case "https", "wss":
		if isDefaultPort(&serialized, "443") {
			serialized.Host = hostWithoutPort(&serialized)
		}
	case "ftp":
		if isDefaultPort(&serialized, "21") {
			serialized.Host = hostWithoutPort(&serialized)
		}
	}
	if serialized.Path == "" && serialized.RawPath == "" {
		serialized.Path = "/"
	}
	return serialized.String()
}

// whatwgSerializeString serializes a URL string the way `new URL(value).href`
// does, so a request built from a configured spelling goes out the way the
// reference's `fetch(url)` sends it. An unparseable string is returned unchanged,
// leaving the caller's own error path in charge.
func whatwgSerializeString(value string) string {
	parsed, err := parseWHATWGURL(value)
	if err != nil {
		return value
	}
	return whatwgSerialize(parsed)
}

// hostWithoutPort returns the host in URL authority form, keeping the brackets
// an IPv6 literal needs when its default port is dropped.
func hostWithoutPort(value *url.URL) string {
	host := value.Hostname()
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// isDefaultPort reports whether url's port is the given one, comparing the
// NUMBER rather than the spelling. WHATWG parses the port's digits, so
// `:0443` is port 443 and `new URL` drops it; Go keeps the text, so a string
// comparison let the zero-padded form survive into the credential key (D848).
func isDefaultPort(url *url.URL, want string) bool {
	port := url.Port()
	if port == "" {
		return false
	}
	number, err := strconv.Atoi(port)
	if err != nil {
		return false
	}
	defaultNumber, err := strconv.Atoi(want)
	if err != nil {
		return false
	}
	return number == defaultNumber
}

// normalizeDotSegments applies the WHATWG path normalization `new URL`
// performs. A segment is a single dot when it is "." or "%2e", and a double dot
// for "..", ".%2e", "%2e." or "%2e%2e" (case-insensitive); both are removed,
// the double dot also dropping the preceding segment. Other segments keep their
// escapes exactly, and empty segments (a leading "//") are preserved.
func normalizeDotSegments(escapedPath string) string {
	segments := strings.Split(escapedPath, "/")
	if !slices.ContainsFunc(segments, func(segment string) bool { return dotSegmentKind(segment) != 0 }) {
		return escapedPath
	}
	normalized := make([]string, 0, len(segments))
	for index, segment := range segments {
		switch dotSegmentKind(segment) {
		case 1:
			// A trailing single dot leaves the directory path with its slash.
			if index == len(segments)-1 {
				normalized = append(normalized, "")
			}
		case 2:
			// The leading empty segment of an absolute path is the root and
			// cannot be popped; any other segment, empty or not, can.
			if len(normalized) > 0 && (len(normalized) != 1 || normalized[0] != "") {
				normalized = normalized[:len(normalized)-1]
			}
			if index == len(segments)-1 {
				normalized = append(normalized, "")
			}
		default:
			normalized = append(normalized, segment)
		}
	}
	return strings.Join(normalized, "/")
}

// dotSegmentKind classifies a raw path segment: 1 for a single dot, 2 for a
// double dot, 0 otherwise. Percent-decoding the whole segment catches the
// encoded spellings without treating escapes such as "..%2f" as a dot.
func dotSegmentKind(segment string) int {
	decoded, err := url.PathUnescape(segment)
	if err != nil {
		return 0
	}
	switch decoded {
	case ".":
		return 1
	case "..":
		return 2
	}
	return 0
}
