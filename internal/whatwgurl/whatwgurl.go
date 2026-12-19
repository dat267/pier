// Package whatwgurl holds the parts of the WHATWG URL parser that Go's
// net/url does not apply and that more than one layer needs. ai, coding and
// mcp share this one copy.
package whatwgurl

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"unicode/utf8"
)

// StripWhitespace applies the parser's preprocessing, which URL.canParse and
// `new URL` run before parsing, plus the percent-encode step the encode sets
// apply to a parsed component: leading and trailing C0 controls or spaces are
// stripped, ASCII tab, CR and LF are removed anywhere, and every remaining C0
// control or DEL is percent-encoded. Go's url.Parse rejects all of those
// characters instead, so an otherwise valid URL with a stray control byte
// would fail — Node percent-encodes an INTERIOR one rather than removing it
// (`https://x.y/a\x01b` becomes `a%01b`).
func StripWhitespace(value string) string {
	value = strings.TrimFunc(value, func(r rune) bool { return r <= 0x20 })
	if !strings.ContainsFunc(value, needsURLEncoding) {
		return value
	}
	var builder strings.Builder
	builder.Grow(len(value) + 8)
	for index := 0; index < len(value); index++ {
		c := value[index]
		switch {
		case c == '\t' || c == '\r' || c == '\n':
		case needsURLEncoding(rune(c)):
			fmt.Fprintf(&builder, "%%%02X", c)
		default:
			builder.WriteByte(c)
		}
	}
	return builder.String()
}

// needsURLEncoding reports a byte the parser removes (tab, CR, LF) or
// percent-encodes (the other C0 controls and DEL).
func needsURLEncoding(r rune) bool {
	return r < 0x20 || r == 0x7f
}

// Origin renders a URL's origin as URL.origin does: the scheme and host
// lowercased, the port written as the parser writes it, and the scheme's default
// port dropped.
func Origin(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	if port := u.Port(); port != "" {
		if normalized, ok := normalizePort(port); ok {
			host = strings.TrimSuffix(host, ":"+port)
			if normalized != defaultPort(scheme) {
				host += ":" + normalized
			}
		}
	} else {
		host = strings.TrimSuffix(host, ":")
	}
	return scheme + "://" + host
}

// normalizePort reports a port the way the parser serializes it: as a number,
// with no leading zeros. It reports false for anything else, which net/url
// allows and the parser rejects, so the host is left as written.
func normalizePort(port string) (string, bool) {
	for index := 0; index < len(port); index++ {
		if port[index] < '0' || port[index] > '9' {
			return "", false
		}
	}
	trimmed := strings.TrimLeft(port, "0")
	if trimmed == "" {
		return "0", true
	}
	return trimmed, true
}

// defaultPort is the port the parser drops from an origin for scheme. Every
// WHATWG *special* scheme has one (D766): http and ws are 80, https and wss are
// 443, and ftp is 21. A non-special scheme (gopher, foo) keeps its port.
func defaultPort(scheme string) string {
	switch scheme {
	case "http", "ws":
		return "80"
	case "https", "wss":
		return "443"
	case "ftp":
		return "21"
	}
	return ""
}

// ResolvePath applies the URL parser's path state: "." and ".." segments are
// resolved, repeated slashes are kept, and a ".." cannot climb above the root.
func ResolvePath(path string) string {
	if path == "" {
		return ""
	}
	segments := strings.Split(path, "/")
	out := make([]string, 0, len(segments))
	for index, segment := range segments {
		last := index == len(segments)-1
		switch segment {
		case ".":
			// A trailing "." keeps its slash.
			if last {
				out = append(out, "")
			}
			continue
		case "..":
			if len(out) > 1 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
			continue
		}
		out = append(out, segment)
	}
	return strings.Join(out, "/")
}

// Serialize renders a parsed URL as `new URL(value).href` would: the scheme and
// host lowercased, the scheme's default port dropped, a root path when the path
// is empty, and dot segments resolved. It does not normalize an IDN host or a
// legacy IPv4 spelling; a caller that needs those applies them first.
//
// The caller is expected to have run StripWhitespace and rejected anything the
// parser refuses (a port above 65535, a control byte in the host).
func Serialize(value *url.URL) string {
	if value == nil {
		return ""
	}
	serialized := *value
	serialized.Scheme = strings.ToLower(serialized.Scheme)
	host := strings.ToLower(value.Hostname())
	port := value.Port()
	if port != "" {
		if normalized, ok := normalizePort(port); ok {
			if normalized == defaultPort(serialized.Scheme) {
				port = ""
			} else {
				port = normalized
			}
		}
	}
	if strings.Contains(host, ":") {
		// An IPv6 literal is compressed per RFC 5952 and keeps its brackets.
		host = "[" + compressIPv6(host) + "]"
	}
	if port != "" {
		host += ":" + port
	}
	serialized.Host = host
	if serialized.Path == "" && serialized.RawPath == "" {
		serialized.Path = "/"
	}
	if serialized.RawPath != "" {
		// Resolve dot segments on the escaped path: %2F is not a segment
		// boundary, while %2e%2e is a dot segment, and a kept segment keeps
		// its raw spelling.
		serialized.RawPath, serialized.Path = resolveRawPath(serialized.RawPath)
	} else {
		serialized.Path = ResolvePath(serialized.Path)
	}
	return serialized.String()
}

// resolveRawPath applies ResolvePath to an escaped path. A segment is
// classified as . or .. after percent-decoding it, as the WHATWG path parser
// does, but decoded slashes inside a segment never split it.
func resolveRawPath(rawPath string) (string, string) {
	segments := strings.Split(rawPath, "/")
	out := make([]string, 0, len(segments))
	for index, segment := range segments {
		last := index == len(segments)-1
		decoded := segment
		if value, err := url.PathUnescape(segment); err == nil {
			decoded = value
		}
		switch decoded {
		case ".":
			if last {
				out = append(out, "")
			}
		case "..":
			if len(out) > 1 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, segment)
		}
	}
	raw := strings.Join(out, "/")
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		decoded = raw
	}
	return raw, decoded
}

// compressIPv6 renders an IPv6 literal the way the parser serializes it, with a
// mapped IPv4 address written as two hex groups. A value netip cannot parse is
// returned unchanged.
func compressIPv6(host string) string {
	address, err := netip.ParseAddr(host)
	if err != nil || !address.Is6() {
		return host
	}
	if address.Is4In6() {
		bytes := address.As16()
		return fmt.Sprintf("::ffff:%x:%x",
			uint16(bytes[12])<<8|uint16(bytes[13]),
			uint16(bytes[14])<<8|uint16(bytes[15]))
	}
	return address.String()
}

// DecodeHostEscapes percent-decodes the authority of an absolute http(s) URL, as
// the parser does before applying the forbidden host code points. It reports
// false for a malformed escape, a decoded byte the parser forbids in a host, a
// second escape, or a decoded host that is not valid UTF-8 — the same inputs that
// make `new URL` throw.
//
// Go's url.Parse refuses any escape in the authority, so a legal host such as
// `ex%41mple` could not be parsed without this step.
func DecodeHostEscapes(value string) (string, bool) {
	schemeEnd := strings.IndexByte(value, ':')
	if schemeEnd <= 0 || !validScheme(value[:schemeEnd]) || !strings.HasPrefix(value[schemeEnd:], "://") {
		return value, true
	}
	scheme := strings.ToLower(value[:schemeEnd])
	start := schemeEnd + 3
	end := len(value)
	for index := start; index < len(value); index++ {
		if value[index] == '/' || value[index] == '?' || value[index] == '#' ||
			(value[index] == '\\' && isSpecialScheme(scheme)) {
			end = index
			break
		}
	}
	// Userinfo precedes the host and keeps its escapes verbatim; only the host
	// is percent-decoded before the parser checks forbidden host code points.
	hostStart := start
	if at := strings.LastIndexByte(value[start:end], '@'); at >= 0 {
		hostStart = start + at + 1
	}
	// The port follows the hostname and is not percent-decoded: WHATWG leaves
	// escapes in the port for the port parser to refuse, while decoding inside
	// the hostname. Split a bracketed IPv6 literal before looking for the port.
	hostEnd := end
	if hostStart < end {
		if value[hostStart] == '[' {
			if close := strings.IndexByte(value[hostStart:end], ']'); close >= 0 {
				hostEnd = hostStart + close + 1
			}
		} else if colon := strings.LastIndexByte(value[hostStart:end], ':'); colon >= 0 {
			hostEnd = hostStart + colon
		}
	}
	if !strings.Contains(value[hostStart:hostEnd], "%") {
		return value, true
	}
	var builder strings.Builder
	builder.Grow(hostEnd - hostStart)
	for index := hostStart; index < hostEnd; index++ {
		if value[index] != '%' {
			builder.WriteByte(value[index])
			continue
		}
		if index+2 >= hostEnd {
			return "", false
		}
		high, low := unhex(value[index+1]), unhex(value[index+2])
		if high < 0 || low < 0 {
			return "", false
		}
		decoded := byte(high<<4 | low)
		if !hostByteAllowed(decoded) {
			return "", false
		}
		if decoded >= 'A' && decoded <= 'Z' {
			decoded += 'a' - 'A'
		}
		builder.WriteByte(decoded)
		index += 2
	}
	host := builder.String()
	if !utf8.ValidString(host) {
		return "", false
	}
	return value[:hostStart] + host + value[hostEnd:], true
}

// validScheme reports whether value matches the URL scheme grammar before its
// colon, so a colon-slash-slash later in a path or query is not the authority.
func validScheme(value string) bool {
	if value == "" {
		return false
	}
	for index := 0; index < len(value); index++ {
		c := value[index]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
			continue
		}
		if index > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.') {
			continue
		}
		return false
	}
	return true
}

// isSpecialScheme reports whether the WHATWG parser treats a backslash as an
// authority delimiter for scheme.
func isSpecialScheme(scheme string) bool {
	switch scheme {
	case "http", "https", "ws", "wss", "ftp", "file":
		return true
	}
	return false
}

// hostByteAllowed reports whether a decoded byte may appear in a host. The
// parser forbids the C0 controls, space, DEL, a second `%`, and the characters
// that would change how the authority is delimited.
func hostByteAllowed(value byte) bool {
	if value <= 0x20 || value == 0x7f {
		return false
	}
	switch value {
	case '%', '/', '\\', '#', '?', '[', ']', '<', '>', '^', '|', '@', ':':
		return false
	}
	return true
}

func unhex(value byte) int {
	switch {
	case value >= '0' && value <= '9':
		return int(value - '0')
	case value >= 'a' && value <= 'f':
		return int(value-'a') + 10
	case value >= 'A' && value <= 'F':
		return int(value-'A') + 10
	}
	return -1
}

// CanonicalizeHost applies the two host normalizations the parser performs that
// do not need Unicode data: a legacy IPv4 spelling collapses to dotted quad, and
// an IPv6 literal is compressed per RFC 5952. The host is lowercased first.
//
// A near-miss is significant. WHATWG resolves `127.1`, `2130706433`,
// `0x7f.0.0.1`, `0177.0.0.1` and `127.0.0.01` all to `127.0.0.1`, and
// `[0:0:0:0:0:0:0:1]` to `[::1]`, so a caller comparing the host against a fixed
// list must canonicalize first (D707). A host that is neither form is returned
// lowercased and otherwise unchanged; IDNA is the caller's business, since the
// A-label encoder lives above this package.
func CanonicalizeHost(host string) string {
	host = strings.ToLower(host)
	if strings.Contains(host, ":") {
		address, err := netip.ParseAddr(host)
		if err != nil || !address.Is6() {
			return host
		}
		if address.Is4In6() {
			bytes := address.As16()
			return fmt.Sprintf("::ffff:%x:%x",
				uint16(bytes[12])<<8|uint16(bytes[13]),
				uint16(bytes[14])<<8|uint16(bytes[15]))
		}
		return address.String()
	}
	if ipv4, ok := canonicalizeIPv4(host); ok {
		return ipv4
	}
	return host
}

// canonicalizeIPv4 ports the parser's IPv4 rules (url/src/host.rs:parse_ipv4): a
// single integer, hex (`0x`), octal (`0o` or a leading zero) and short forms all
// resolve, with the last part filling the remaining octets. A non-numeric host,
// an out-of-range part or more than four parts reports false, leaving the value a
// domain name.
func canonicalizeIPv4(host string) (string, bool) {
	parts := strings.Split(host, ".")
	if len(parts) > 1 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1] // one trailing dot is allowed
	}
	if len(parts) == 0 || len(parts) > 4 {
		return "", false
	}
	numbers := make([]uint32, 0, len(parts))
	for _, part := range parts {
		number, ok := parseIPv4Part(part)
		if !ok {
			return "", false
		}
		numbers = append(numbers, number)
	}
	for _, number := range numbers[:len(numbers)-1] {
		if number > 255 {
			return "", false
		}
	}
	last := numbers[len(numbers)-1]
	if uint64(last) >= uint64(1)<<(8*(5-len(numbers))) {
		return "", false
	}
	var octets [4]byte
	for index := range 4 {
		if index < len(numbers)-1 {
			octets[index] = byte(numbers[index])
			continue
		}
		octets[index] = byte(uint64(last) >> (8 * (3 - index)))
	}
	return netip.AddrFrom4(octets).String(), true
}

// parseIPv4Part reads one IPv4 part in decimal, hex or octal.
//
// WHATWG's parse_ipv4_number accepts exactly three bases: decimal, `0x` hex, and
// octal written with a bare leading zero. There is no `0o` form, so
// `new URL("https://0o177.0.0.1/")` throws and the host stays a domain name
// (D847). Reading `0o` as octal made `0o177.0.0.1` canonicalize to 127.0.0.1,
// which is loopback, so `secureEndpoint` sent OAuth credentials over plain HTTP
// to a host the reference cannot parse at all (D855).
func parseIPv4Part(part string) (uint32, bool) {
	if part == "" {
		return 0, false
	}
	base := 10
	switch {
	case len(part) >= 2 && part[0] == '0' && (part[1] == 'x' || part[1] == 'X'):
		base, part = 16, part[2:]
	case len(part) >= 2 && part[0] == '0':
		base, part = 8, part[1:]
	}
	if part == "" {
		return 0, true
	}
	var value uint64
	for _, char := range part {
		digit := unhex(byte(char))
		if digit < 0 {
			return 0, false
		}
		if digit >= base {
			return 0, false
		}
		value = value*uint64(base) + uint64(digit)
		if value > 0xFFFFFFFF {
			return 0, false
		}
	}
	return uint32(value), true
}

// FileURL renders an already-slashed absolute path as `node:url`'s
// pathToFileURL would: percent-encoded with `~` escaped, then run through the
// WHATWG path normalization so dot segments resolve against the root and
// repeated slashes collapse. A trailing slash survives only when the input had
// one (`/a/b/` keeps it, `/a/b/.` does not). Windows drive and UNC forms are the
// caller's business; this is the non-Windows body shared by both callers.
func FileURL(slashed string) string {
	escaped := strings.ReplaceAll((&url.URL{Path: slashed}).EscapedPath(), "~", "%7E")
	segments := make([]string, 0, 8)
	for segment := range strings.SplitSeq(escaped, "/") {
		if segment != "" {
			segments = append(segments, segment)
		}
	}
	joined := ResolvePath("/" + strings.Join(segments, "/"))
	if !strings.HasPrefix(joined, "/") {
		joined = "/" + joined
	}
	if strings.HasSuffix(slashed, "/") {
		if !strings.HasSuffix(joined, "/") {
			joined += "/"
		}
	} else if joined != "/" {
		joined = strings.TrimSuffix(joined, "/")
	}
	return "file://" + joined
}
