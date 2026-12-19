package coding

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/dat267/pier/internal/whatwgurl"
)

// WebURL reports the http(s) URL value names, normalized for display and for a
// terminal hyperlink (pi v1.5.2 utils/web-url.ts webUrl; the login dialog had
// the same helper locally). The empty path becomes "/", so the displayed and
// linked forms match.
//
// This is a display normalizer, not a complete WHATWG URL parser: a value with
// no host is rejected (`http:example.com` links in the reference), a Unicode
// host keeps its spelling rather than being converted to punycode, and a
// malformed percent escape is rejected. Every accepted value is a real http(s)
// URL, so a link still reaches the same site; only those bytes can differ from
// the reference's `href`.
//
// The WHATWG parser's input preprocessing is ported, because Go rejects any
// ASCII control character: leading and trailing C0 controls and spaces are
// trimmed, tabs and newlines are removed, and the remaining controls are
// percent-encoded, so `https://x.y/\n` still names the site. For special
// http(s) URLs a backslash before the query or fragment is a path separator,
// and whatwgurl.Serialize applies the parser's scheme/host lowercase, default
// port, root path and dot-segment rules.
func WebURL(value string) (string, bool) {
	preprocessed := replaceSpecialSchemeBackslashes(whatwgPreprocess(value))
	parsed, err := url.Parse(preprocessed)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return "", false
	}
	normalized := *parsed
	normalized.Opaque = ""
	// WHATWG's query encoder percent-encodes a space, a non-ASCII rune and
	// `"`/`<`/`>` and `'` in the query; Go keeps the raw bytes (D685).
	normalized.RawQuery = whatwgEncodeQuery(normalized.RawQuery)
	return whatwgurl.Serialize(&normalized), true
}

// replaceSpecialSchemeBackslashes turns backslashes into slashes in an http(s)
// URL's scheme, authority and path, as the WHATWG parser does for special
// schemes. A query or fragment keeps its backslashes.
func replaceSpecialSchemeBackslashes(value string) string {
	end := strings.IndexAny(value, "?#")
	if end == -1 {
		end = len(value)
	}
	if !strings.Contains(value[:end], "\\") {
		return value
	}
	return strings.ReplaceAll(value[:end], "\\", "/") + value[end:]
}

// whatwgEncodeQuery applies the WHATWG query percent-encode set. Go's url.Parse
// only rejects a parse error, so a raw space or an accented letter survived into
// the URL handed to the browser. The set is the C0 controls, space, `"`, `<`,
// `>` and every non-ASCII rune; `#` cannot appear (it starts the fragment), and
// `|`, `^`, backtick, `+`, `%` and `/` are deliberately left alone.
func whatwgEncodeQuery(query string) string {
	needsEscape := false
	for index := 0; index < len(query); index++ {
		if c := query[index]; c <= 0x20 || c >= 0x7f || c == '"' || c == '\'' || c == '<' || c == '>' {
			needsEscape = true
			break
		}
	}
	if !needsEscape {
		return query
	}
	var builder strings.Builder
	for index := 0; index < len(query); index++ {
		c := query[index]
		if c <= 0x20 || c >= 0x7f || c == '"' || c == '\'' || c == '<' || c == '>' {
			fmt.Fprintf(&builder, "%%%02X", c)
			continue
		}
		builder.WriteByte(c)
	}
	return builder.String()
}

// whatwgPreprocess applies the URL parser's input cleanup: trim C0 controls
// and spaces from both ends, drop ASCII tab and newline anywhere, and
// percent-encode the other C0 controls and DEL, which every URL component's
// encode set holds.
func whatwgPreprocess(value string) string {
	value = strings.TrimFunc(value, func(r rune) bool { return r <= 0x20 })
	var builder strings.Builder
	for index := range len(value) {
		switch c := value[index]; {
		case c == '\t' || c == '\n' || c == '\r':
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&builder, "%%%02X", c)
		default:
			builder.WriteByte(c)
		}
	}
	return builder.String()
}

// DisplayURL renders a URL for display: normalized when it is a web URL,
// otherwise with each run of control characters replaced by one space, so an
// untrusted string cannot end a hyperlink early or split a line
// (pi v1.5.2 utils/web-url.ts displayUrl).
func DisplayURL(value string) string {
	if normalized, ok := WebURL(value); ok {
		return normalized
	}
	return replaceControlCharacterRuns(value)
}

// ReplaceControlCharacterRuns replaces each run of C0 and C1 control characters
// with one space (pi v1.5.2 packages/tui/src/utils.ts replaceControlCharacters),
// so an untrusted string printed as is cannot end a hyperlink early or split the
// output into extra lines.
func ReplaceControlCharacterRuns(value string) string { return replaceControlCharacterRuns(value) }

// replaceControlCharacterRuns replaces each run of C0 and C1 control
// characters with one space.
func replaceControlCharacterRuns(value string) string {
	var builder strings.Builder
	inRun := false
	for _, r := range value {
		if r <= 0x1f || (r >= 0x7f && r <= 0x9f) {
			if !inRun {
				builder.WriteByte(' ')
				inRun = true
			}
			continue
		}
		inRun = false
		builder.WriteRune(r)
	}
	return builder.String()
}
