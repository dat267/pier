package coding

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dat267/pier/ai"
)

// Port of utils/frontmatter.ts (the YAML subset skill files use) and
// core/skills.ts.

// D380: upstream parses YAML with the `yaml` package; the Go port implements
// the subset the Agent Skills spec's frontmatter uses. It tracks quoted versus
// plain scalar types and common boolean, numeric and null values, folds a plain
// scalar that continues on more-indented lines, and reads literal and folded
// block scalars, but it does not parse nested YAML structures or report the
// package's syntax errors.

// ParsedFrontmatter is the parse outcome.
type ParsedFrontmatter struct {
	Frontmatter map[string]string
	Booleans    map[string]bool
	NonStrings  map[string]bool
	Body        string
	// Err is non-empty when the block is not valid YAML. The reference parses it
	// with the real `yaml` package and both callers reject the file on a throw,
	// so a caller must treat a non-empty Err as "drop this file".
	Err string
}

const bomRune = "\uFEFF"

// ParseFrontmatter splits and parses the skill file's frontmatter.
func ParseFrontmatter(content string) ParsedFrontmatter {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	normalized = strings.TrimPrefix(normalized, bomRune)

	result := ParsedFrontmatter{
		Frontmatter: map[string]string{},
		Booleans:    map[string]bool{},
		NonStrings:  map[string]bool{},
	}
	if !strings.HasPrefix(normalized, "---") {
		result.Body = normalized
		return result
	}
	endIndex := strings.Index(normalized[3:], "\n---")
	if endIndex == -1 {
		result.Body = normalized
		return result
	}
	yamlString := normalized[4 : 3+endIndex+1]
	body := ai.JSTrim(normalized[3+endIndex+4:])

	// The block ends just before the closing delimiter's newline, so the final
	// newline is the delimiter's own and not a content line.
	yamlString = strings.TrimSuffix(yamlString, "\n")
	lines := strings.Split(yamlString, "\n")
	// Strings.Split adds a final empty element after a trailing newline; that
	// position is the end of the last line, not an empty content line. Keeping
	// it made a block scalar followed by another key lose its last blank line.
	if strings.HasSuffix(yamlString, "\n") {
		lines = lines[:len(lines)-1]
	}
	// A nested mapping is content of its parent key, not a top-level entry: the
	// reference parses the block with yaml, so `metadata:` followed by an
	// indented `description:` yields frontmatter.metadata.description and leaves
	// frontmatter.description unset. The first mapping line sets the block's
	// top-level indent; deeper mapping lines are skipped (a block scalar or a
	// plain-scalar continuation consumes its own lines first).
	topLevelIndent := -1
	anchors := map[string]yamlAnchorValue{}
	for index := 0; index < len(lines); index++ {
		rawLine := lines[index]
		// The reference parses this block with the real `yaml` package, which
		// rejects a tab used as indentation: "Tabs are not allowed as
		// indentation". yamlIndentWidth counts only spaces, so without this a
		// tab-led line looked like a top-level entry and its text was folded into
		// the previous value (D741).
		if lineStart := len(rawLine) - len(strings.TrimLeft(rawLine, " \t")); lineStart < len(rawLine) &&
			strings.ContainsRune(rawLine[:lineStart], '\t') {
			result.Err = "Tabs are not allowed as indentation"
			return result
		}
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		indent := yamlIndentWidth(rawLine)
		if topLevelIndent < 0 {
			if !yamlMappingStart(line) {
				continue
			}
			topLevelIndent = indent
		}
		if indent > topLevelIndent {
			continue
		}
		colon := strings.Index(line, ":")
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		value := strings.TrimSpace(line[colon+1:])
		value, anchor, tag, propertyErr := parseYAMLProperties(value)
		if propertyErr != "" {
			result.Err = propertyErr
			result.Body = body
			return result
		}
		record := func(value string, nonString, boolean bool) {
			if anchor != "" {
				anchors[anchor] = yamlAnchorValue{value: value, nonString: nonString, boolean: boolean}
			}
			if _, duplicate := result.Frontmatter[key]; duplicate {
				// yaml's `parse` throws "Map keys must be unique", and both
				// utils/frontmatter.ts callers turn that into a rejected file (D712).
				result.Err = "Map keys must be unique"
			}
			result.Frontmatter[key] = value
			if nonString {
				result.NonStrings[key] = true
			}
			if boolean {
				result.Booleans[key] = true
			}
		}
		if strings.HasPrefix(value, "*") {
			if anchor != "" || tag != "" {
				result.Err = "An alias node must not specify any properties"
				result.Body = body
				return result
			}
			name, rest, ok := parseYAMLAlias(value)
			if !ok {
				result.Err = "Alias cannot be an empty string"
				result.Body = body
				return result
			}
			if rest != "" && !strings.HasPrefix(rest, "#") {
				result.Err = "Unexpected scalar at node end"
				result.Body = body
				return result
			}
			resolved, found := anchors[name]
			if !found {
				result.Err = "Unresolved alias (the anchor must be set before the alias): " + name
				result.Body = body
				return result
			}
			record(resolved.value, resolved.nonString, resolved.boolean)
			continue
		}
		// A block scalar continues on the following lines, so it consumes them.
		if header, ok := parseYAMLBlockScalarHeader(value); ok {
			blockLines, next := yamlBlockScalarLines(lines, index+1, yamlIndentWidth(rawLine), header)
			rendered := renderYAMLBlockScalar(blockLines, header)
			nonString, boolean := classifyYAMLValue(rendered, true, tag)
			record(rendered, nonString, boolean)
			index = next
			continue
		}
		if commentIndex := yamlInlineCommentIndex(value); commentIndex >= 0 {
			value = strings.TrimSpace(value[:commentIndex])
		}
		// A quoted scalar may continue on the following lines; YAML folds each
		// line break into one space, and the closing quote ends it.
		if len(value) > 0 && (value[0] == '"' || value[0] == '\'') && !yamlQuoteClosed(value) {
			if joined, next, closed := yamlQuotedScalarContinuation(lines, value, index+1); closed {
				value = joined
				index = next
			}
		}
		quoted := len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' || value[0] == '\'' && value[len(value)-1] == '\'')
		if quoted {
			value = yamlQuotedScalar(value)
		} else if value == "" {
			if nextValue, next, found, nested := yamlNextLinePlainScalar(lines, index+1, yamlIndentWidth(rawLine)); found {
				value = nextValue
				index = max(index, next)
				if nested {
					result.Err = "Nested mappings are not allowed in compact mappings"
				}
			}
		} else {
			// YAML folds a plain scalar that continues on more-indented lines
			// (yaml's parse, which utils/frontmatter.ts reads the block with),
			// so a wrapped description keeps its text.
			if yamlMappingStart(value) {
				// `description: a: b`: yaml reads a nested mapping in a compact
				// mapping and throws.
				result.Err = "Nested mappings are not allowed in compact mappings"
			}
			tail, next, nested := yamlPlainScalarContinuation(lines, index+1, yamlIndentWidth(rawLine))
			if nested {
				result.Err = "Nested mappings are not allowed in compact mappings"
			}
			if tail != "" {
				value += tail
			}
			index = max(index, next)
		}
		nonString, boolean := classifyYAMLValue(value, quoted, tag)
		record(value, nonString, boolean)
	}
	result.Body = body
	return result
}

// yamlAnchorValue is the typed value an anchor names, so an alias copies both
// the scalar text and whether the YAML parser treated it as a string.
type yamlAnchorValue struct {
	value     string
	nonString bool
	boolean   bool
}

// parseYAMLProperties strips leading YAML node properties (an anchor and/or a
// tag, in either order) from a mapping value. The remainder is the scalar or
// alias text.
func parseYAMLProperties(value string) (rest, anchor, tag, err string) {
	rest = strings.TrimLeft(value, " \t")
	for rest != "" && (rest[0] == '&' || rest[0] == '!') {
		end := 0
		for end < len(rest) && rest[end] != ' ' && rest[end] != '\t' {
			end++
		}
		token := rest[:end]
		rest = strings.TrimLeft(rest[end:], " \t")
		if token[0] == '&' {
			if token == "&" {
				return "", "", "", "Anchor cannot be an empty string"
			}
			anchor = token[1:]
			continue
		}
		if token == "!" {
			tag = token
			continue
		}
		if len(token) > 1 && token[1] == '!' {
			tag = token
			continue
		}
		if strings.HasPrefix(token, "!<") && strings.HasSuffix(token, ">") {
			tag = token
			continue
		}
		// A named tag handle like !custom!foo has no resolver.
		if strings.Contains(token[1:], "!") && !strings.HasPrefix(token, "!<") {
			return "", "", "", "Could not resolve tag: " + token
		}
		tag = token
	}
	return rest, anchor, tag, ""
}

// parseYAMLAlias parses an alias token (`*name`) and returns the text after it,
// trimmed of separating spaces.
func parseYAMLAlias(value string) (name, rest string, ok bool) {
	end := 0
	for end < len(value) && value[end] != ' ' && value[end] != '\t' {
		end++
	}
	name = value[1:end]
	if name == "" {
		return "", "", false
	}
	return name, strings.TrimSpace(value[end:]), true
}

var (
	yamlCoreNullPattern   = regexp.MustCompile(`^(?:~|[Nn]ull|NULL)?$`)
	yamlCoreBoolPattern   = regexp.MustCompile(`^(?:[Tt]rue|TRUE|[Ff]alse|FALSE)$`)
	yamlCoreIntDecPattern = regexp.MustCompile(`^[-+]?[0-9]+$`)
	yamlCoreIntHexPattern = regexp.MustCompile(`^0x[0-9a-fA-F]+$`)
	yamlCoreIntOctPattern = regexp.MustCompile(`^0o[0-7]+$`)
	yamlCoreFloatPattern  = regexp.MustCompile(`^[-+]?(?:\.[0-9]+|[0-9]+\.[0-9]*)$`)
	yamlCoreFloatExp      = regexp.MustCompile(`^[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)[eE][-+]?[0-9]+$`)
	yamlCoreFloatNaN      = regexp.MustCompile(`^(?:[-+]?\.(?:inf|Inf|INF)|\.nan|\.NaN|\.NAN)$`)
)

// yamlCoreScalarType mirrors the pinned yaml package's core schema tests, used
// to resolve an explicit scalar tag.
func yamlCoreScalarType(value string) string {
	switch {
	case yamlCoreNullPattern.MatchString(value):
		return "null"
	case yamlCoreBoolPattern.MatchString(value):
		return "bool"
	case yamlCoreIntDecPattern.MatchString(value) || yamlCoreIntHexPattern.MatchString(value) ||
		yamlCoreIntOctPattern.MatchString(value):
		return "int"
	case yamlCoreFloatPattern.MatchString(value) || yamlCoreFloatExp.MatchString(value) ||
		yamlCoreFloatNaN.MatchString(value):
		return "float"
	default:
		return "str"
	}
}

// yamlTagKind maps an explicit tag to the core scalar type it resolves. A
// local or unknown tag resolves to a string, as the yaml package falls back to
// the scalar's source text when a tag cannot be resolved.
func yamlTagKind(tag string) string {
	if tag == "" {
		return ""
	}
	if strings.HasPrefix(tag, "!<") && strings.HasSuffix(tag, ">") {
		uri := tag[2 : len(tag)-1]
		if !strings.HasPrefix(uri, "tag:yaml.org,2002:") {
			return "str"
		}
		tag = "!!" + strings.TrimPrefix(uri, "tag:yaml.org,2002:")
	}
	switch tag {
	case "!!str":
		return "str"
	case "!!int":
		return "int"
	case "!!float":
		return "float"
	case "!!bool":
		return "bool"
	case "!!null":
		return "null"
	case "!!binary":
		return "binary"
	}
	return "str"
}

// classifyYAMLValue reports the Go-side approximation of the parsed YAML
// scalar's type. stringLike is true for quoted and block scalars; an explicit
// scalar tag overrides the implicit core-schema resolution when its source
// matches that tag.
func classifyYAMLValue(value string, stringLike bool, tag string) (nonString, boolean bool) {
	kind := yamlTagKind(tag)
	if kind != "" {
		if kind == "str" {
			return false, false
		}
		if kind == "binary" {
			return true, false
		}
		if yamlCoreScalarType(value) != kind {
			return false, false
		}
		switch kind {
		case "bool":
			return true, value == "true" || value == "True" || value == "TRUE"
		case "null", "int", "float":
			return true, false
		}
	}
	if stringLike {
		return false, false
	}
	if yamlPlainScalarIsString(value) {
		return false, false
	}
	// YAML's core schema accepts only these three spellings of true.
	return true, value == "true" || value == "True" || value == "TRUE"
}

// yamlBlockScalarHeader is the parsed indicator of a literal or folded block
// scalar: `|`/`>` with an optional chomping indicator and indentation digit.
type yamlBlockScalarHeader struct {
	folded bool
	strip  bool
	keep   bool
	indent int
}

// parseYAMLBlockScalarHeader reports the header of a block scalar value and
// whether the value is one. A trailing comment is allowed; anything else means
// the value is an ordinary plain scalar that starts with `|` or `>`.
func parseYAMLBlockScalarHeader(value string) (yamlBlockScalarHeader, bool) {
	if value == "" || (value[0] != '|' && value[0] != '>') {
		return yamlBlockScalarHeader{}, false
	}
	header := yamlBlockScalarHeader{folded: value[0] == '>'}
	rest := value[1:]
indicators:
	for rest != "" {
		switch character := rest[0]; {
		case character == '-' && !header.strip && !header.keep:
			header.strip = true
		case character == '+' && !header.strip && !header.keep:
			header.keep = true
		case character >= '1' && character <= '9' && header.indent == 0:
			header.indent = int(character - '0')
		default:
			break indicators
		}
		rest = rest[1:]
	}
	rest = strings.TrimLeft(rest, " \t")
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return yamlBlockScalarHeader{}, false
	}
	return header, true
}

// yamlIndentWidth counts a line's leading spaces. Tabs are not YAML
// indentation, so they end the count.
func yamlIndentWidth(line string) int {
	width := 0
	for width < len(line) && line[width] == ' ' {
		width++
	}
	return width
}

// yamlNextLinePlainScalar reads a plain scalar that starts on an indented
// line after a key with no inline value. It leaves nested mappings and
// sequences alone (D380) and reports whether it consumed a scalar.
func yamlNextLinePlainScalar(lines []string, start, keyIndent int) (string, int, bool, bool) {
	first := -1
	content := ""
	for index := start; index < len(lines); index++ {
		line := lines[index]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if yamlIndentWidth(line) <= keyIndent {
			return "", start - 1, false, false
		}
		content = trimmed
		if commentIndex := yamlInlineCommentIndex(content); commentIndex >= 0 {
			content = strings.TrimSpace(content[:commentIndex])
		}
		if content == "" {
			continue
		}
		if yamlMappingStart(content) || yamlSequenceStart(content) || yamlScalarIndicatorStart(content) {
			return "", start - 1, false, false
		}
		first = index
		break
	}
	if first < 0 {
		return "", start - 1, false, false
	}
	tail, last, nested := yamlPlainScalarContinuation(lines, first+1, keyIndent)
	return content + tail, max(first, last), true, nested
}

func yamlSequenceStart(line string) bool {
	return line == "-" || strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "-\t")
}

// yamlScalarIndicatorStart reports indicators that start a quoted scalar,
// block scalar or collection rather than a plain scalar on a continuation line.
func yamlScalarIndicatorStart(line string) bool {
	if line == "" {
		return false
	}
	switch line[0] {
	case '"', '\'', '|', '>', '[', '{', '&', '*', '!', '%', '@', '`':
		return true
	}
	return false
}

// yamlPlainScalarContinuation folds the more-indented lines that continue a
// plain scalar started on the key's line, the way YAML folds a multi-line plain
// scalar: a single line break becomes a space, N blank lines become N newlines,
// an inline comment is not scalar content, and a dash starts scalar text rather
// than a nested sequence because the key already has an inline value. It stops
// at a less-or-equally indented line and at a mapping-looking line, where the
// key's own block starts instead of a continuation. It returns the folded tail
// with its leading separator, and the last content line it consumed so the
// caller's loop skips it.
func yamlPlainScalarContinuation(lines []string, start int, keyIndent int) (string, int, bool) {
	var folded strings.Builder
	last := start - 1
	blanks := 0
	for index := start; index < len(lines); index++ {
		line := lines[index]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			// N blank lines fold to N newlines. They are only emitted when a
			// continuation follows, so trailing blanks are dropped.
			blanks++
			continue
		}
		if yamlIndentWidth(line) <= keyIndent {
			break
		}
		if strings.HasPrefix(trimmed, "#") {
			// A comment line carries no text; yaml rejects a continuation after
			// one, which stays an unparsed difference (D380).
			continue
		}
		content := trimmed
		if commentIndex := yamlInlineCommentIndex(content); commentIndex >= 0 {
			content = strings.TrimSpace(content[:commentIndex])
		}
		if content == "" {
			continue
		}
		if yamlMappingStart(content) {
			// A mapping line under a key that already has an inline value is the
			// nested mapping yaml refuses ("Nested mappings are not allowed in
			// compact mappings"), so the file is rejected.
			return folded.String(), last, true
		}
		if blanks == 0 {
			folded.WriteByte(' ')
		} else {
			folded.WriteString(strings.Repeat("\n", blanks))
		}
		folded.WriteString(content)
		blanks = 0
		last = index
	}
	return folded.String(), last, false
}

// yamlMappingStart reports a line that begins a mapping entry, `key:` followed
// by a space or the end of the line. A colon inside a plain value (a URL's
// scheme, a time) is not one.
func yamlMappingStart(line string) bool {
	colon := strings.Index(line, ":")
	if colon <= 0 {
		return false
	}
	rest := line[colon+1:]
	return rest == "" || strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "\t")
}

// yamlBlockScalarLines collects the indented lines after a block scalar header,
// dedented by the block's indentation, and reports the last line it consumed.
// The block ends at the first non-empty line that is less indented, which is
// the caller's next key.
func yamlBlockScalarLines(lines []string, start int, keyIndent int, header yamlBlockScalarHeader) ([]string, int) {
	blockIndent := 0
	if header.indent > 0 {
		blockIndent = keyIndent + header.indent
	}
	var content []string
	last := start - 1
	for index := start; index < len(lines); index++ {
		line := lines[index]
		width := yamlIndentWidth(line)
		blank := strings.TrimSpace(line) == ""
		// A whitespace-only line is empty content only when it does not extend
		// past the block's indentation; spaces beyond it are more-indented
		// content and keep their text.
		if blank && (blockIndent == 0 || width <= blockIndent) {
			content = append(content, "")
			last = index
			continue
		}
		if blockIndent == 0 {
			blockIndent = width
			if blockIndent <= keyIndent {
				break
			}
		}
		if !blank && width < blockIndent {
			break
		}
		content = append(content, line[blockIndent:])
		last = index
	}
	return content, last
}

// renderYAMLBlockScalar applies the literal or folded style and the chomping
// indicator to the block's lines.
func renderYAMLBlockScalar(lines []string, header yamlBlockScalarHeader) string {
	// Trailing empty lines are the chomping region: keep preserves each one's
	// break in addition to the final content line's break.
	trailing := 0
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
		trailing++
	}
	if len(lines) == 0 {
		if header.keep {
			return strings.Repeat("\n", trailing)
		}
		return ""
	}
	text := strings.Join(lines, "\n")
	if header.folded {
		text = foldYAMLBlockScalar(lines)
	}
	if header.strip {
		return text
	}
	if header.keep {
		return text + strings.Repeat("\n", trailing+1)
	}
	return text + "\n"
}

// foldYAMLBlockScalar folds line breaks to spaces. Consecutive content lines
// join with a space; each empty line between them contributes a newline, and a
// break next to a more-indented line contributes a newline of its own.
func foldYAMLBlockScalar(lines []string) string {
	var builder strings.Builder
	started, previousMoreIndented := false, false
	for index := range lines {
		line := lines[index]
		if line == "" {
			continue // Counted with the break that follows it.
		}
		moreIndented := line[0] == ' ' || line[0] == '\t'
		emptyLines := 0
		for back := index - 1; back >= 0 && lines[back] == ""; back-- {
			emptyLines++
		}
		switch {
		case !started:
			builder.WriteString(strings.Repeat("\n", emptyLines))
		case emptyLines > 0 && (moreIndented || previousMoreIndented):
			builder.WriteString(strings.Repeat("\n", emptyLines+1))
		case emptyLines > 0:
			builder.WriteString(strings.Repeat("\n", emptyLines))
		case moreIndented || previousMoreIndented:
			builder.WriteString("\n")
		default:
			builder.WriteString(" ")
		}
		builder.WriteString(line)
		started = true
		previousMoreIndented = moreIndented
	}
	return builder.String()
}

// yamlQuotedScalar decodes the single-line quoted scalars in the subset (D380).
// yamlQuoteClosed reports whether the quoted scalar's closing quote is already
// on the line it starts on, honoring backslash escapes in double quotes and
// doubled ” in single quotes.
func yamlQuoteClosed(value string) bool {
	quote := value[0]
	for index := 1; index < len(value); index++ {
		if quote == '"' && value[index] == '\\' {
			index++
			continue
		}
		if value[index] == quote {
			if quote == '\'' && index+1 < len(value) && value[index+1] == '\'' {
				index++
				continue
			}
			return true
		}
	}
	return false
}

// yamlQuotedScalarContinuation gathers a quoted scalar that spans lines,
// folding each break into one space (YAML's folding for quoted scalars). It
// reports the last line it consumed and whether the quote was closed at all.
func yamlQuotedScalarContinuation(lines []string, value string, start int) (string, int, bool) {
	var joined strings.Builder
	joined.WriteString(value)
	for index := start; index < len(lines); index++ {
		joined.WriteString(" " + strings.TrimSpace(lines[index]))
		if yamlQuoteClosed(joined.String()) {
			return joined.String(), index, true
		}
	}
	return "", 0, false
}

func yamlQuotedScalar(value string) string {
	body := value[1 : len(value)-1]
	if value[0] == '\'' {
		return strings.ReplaceAll(body, "''", "'")
	}
	var out strings.Builder
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' {
			out.WriteByte(body[i])
			continue
		}
		i++
		if i == len(body) {
			return body
		}
		const escapes = "0abtnvfre \"/\\N_LP"
		const decoded = "\x00\a\b\t\n\v\f\r\x1b \"/\\\u0085\u00a0\u2028\u2029"
		if index := strings.IndexByte(escapes, body[i]); index >= 0 {
			out.WriteRune([]rune(decoded)[index])
			continue
		}
		length := 0
		utf16Escape := false
		switch body[i] {
		case 'x':
			length = 2
		case 'u':
			length = 4
			utf16Escape = true
		case 'U':
			length = 8
		}
		if length == 0 || i+length >= len(body) {
			return body
		}
		code, err := strconv.ParseUint(body[i+1:i+1+length], 16, 32)
		if err != nil {
			return body
		}
		codePoint := rune(code)
		if utf16Escape && codePoint >= 0xd800 && codePoint <= 0xdbff {
			lowEscape := i + length + 1
			if lowEscape+6 <= len(body) && body[lowEscape] == '\\' && body[lowEscape+1] == 'u' {
				low, err := strconv.ParseUint(body[lowEscape+2:lowEscape+6], 16, 16)
				if err == nil && low >= 0xdc00 && low <= 0xdfff {
					codePoint = rune(0x10000 + (uint64(codePoint-0xd800) << 10) + (low - 0xdc00))
					out.WriteRune(codePoint)
					i += length + 6
					continue
				}
			}
			// A lone high surrogate has no Go string representation; the YAML
			// parser keeps a JavaScript string with the lone unit, which every
			// UTF-8 write replaces with U+FFFD. Emit the replacement and keep
			// decoding the rest, like JSON's parser.
			out.WriteRune(utf8.RuneError)
			i += length
			continue
		}
		if codePoint >= 0xd800 && codePoint <= 0xdfff {
			out.WriteRune(utf8.RuneError)
			i += length
			continue
		}
		if !utf8.ValidRune(codePoint) {
			return body
		}
		out.WriteRune(codePoint)
		i += length
	}
	return out.String()
}

func yamlPlainScalarIsString(value string) bool {
	if value == "" {
		return false
	}
	// YAML 1.2's core schema spells these exactly: true/True/TRUE,
	// false/False/FALSE, null/Null/NULL, ~, and the .inf/.nan forms below. Any
	// other spelling, such as `tRuE`, is a string.
	switch value {
	case "true", "True", "TRUE", "false", "False", "FALSE", "null", "Null", "NULL", "~":
		return false
	case ".nan", ".NaN", ".NAN", ".inf", ".Inf", ".INF",
		"+.inf", "+.Inf", "+.INF", "-.inf", "-.Inf", "-.INF":
		return false
	}
	switch strings.ToLower(value) {
	case "nan", "+nan", "-nan", "inf", "+inf", "-inf", "infinity", "+infinity", "-infinity":
		return true
	}
	if strings.Contains(value, "_") {
		return true
	}
	// Go accepts uppercase X/O prefixes here, but YAML keeps them as strings.
	if strings.HasPrefix(value, "0X") || strings.HasPrefix(value, "0O") {
		return true
	}
	if strings.HasPrefix(value, "+") || strings.HasPrefix(value, "-") {
		unsigned := value[1:]
		lower := strings.ToLower(unsigned)
		if strings.HasPrefix(lower, "0x") || strings.HasPrefix(lower, "0o") || strings.HasPrefix(lower, "0b") {
			return true
		}
	}
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "0b") {
		return true
	}
	if _, err := strconv.ParseInt(value, 0, 64); err == nil {
		return false
	}
	if matched, valid := yamlRadixInteger(lower); matched {
		return !valid
	}
	if _, err := strconv.ParseFloat(value, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		return false
	}
	if strings.HasPrefix(value, "[") || strings.HasPrefix(value, "{") || strings.HasPrefix(value, "|") || strings.HasPrefix(value, ">") {
		return false
	}
	return true
}

func yamlRadixInteger(value string) (matched, valid bool) {
	var (
		prefix string
		base   int
	)
	switch {
	case strings.HasPrefix(value, "0x"):
		prefix, base = "0x", 16
	case strings.HasPrefix(value, "0o"):
		prefix, base = "0o", 8
	default:
		return false, false
	}
	digits := value[len(prefix):]
	if digits == "" {
		return true, false
	}
	for _, digit := range digits {
		if digit >= '0' && digit <= '9' {
			if int(digit-'0') >= base {
				return true, false
			}
			continue
		}
		if base == 16 && digit >= 'a' && digit <= 'f' {
			continue
		}
		return true, false
	}
	return true, true
}

func yamlInlineCommentIndex(value string) int {
	var quote byte
	for index := 0; index < len(value); index++ {
		character := value[index]
		if quote == '"' && character == '\\' {
			index++
			continue
		}
		if quote == '\'' && character == '\'' && index+1 < len(value) && value[index+1] == '\'' {
			index++
			continue
		}
		if quote != 0 {
			if character == quote {
				quote = 0
			}
			continue
		}
		if index == 0 && (character == '"' || character == '\'') {
			quote = character
			continue
		}
		if character == '#' && (index == 0 || value[index-1] == ' ' || value[index-1] == '\t') {
			return index
		}
	}
	return -1
}

// StripFrontmatter returns the body only.
func StripFrontmatter(content string) string {
	return ParseFrontmatter(content).Body
}

// Skill is one discovered skill.
type Skill struct {
	Name        string
	Description string
	FilePath    string
	BaseDir     string
	// SourceInfo describes where the skill came from (upstream sourceInfo).
	SourceInfo SourceInfo
	// DisableModelInvocation hides the skill from the model prompt.
	DisableModelInvocation bool
}

// createSkillSourceInfo maps a loader source to its SourceInfo (upstream
// createSkillSourceInfo).
func createSkillSourceInfo(filePath string, baseDir string, source string) SourceInfo {
	switch source {
	case "user":
		return CreateSyntheticSourceInfo(filePath, "local", SourceScopeUser, SourceOriginTopLevel, baseDir)
	case "project":
		return CreateSyntheticSourceInfo(filePath, "local", SourceScopeProject, SourceOriginTopLevel, baseDir)
	case "path":
		return CreateSyntheticSourceInfo(filePath, "local", SourceScopeTemporary, SourceOriginTopLevel, baseDir)
	default:
		return CreateSyntheticSourceInfo(filePath, source, SourceScopeTemporary, SourceOriginTopLevel, baseDir)
	}
}

// ResourceCollision records which resource won a name collision (upstream
// ResourceDiagnostic.collision).
type ResourceCollision struct {
	ResourceType string
	Name         string
	WinnerPath   string
	LoserPath    string
}

// ResourceDiagnostic is a skill validation warning or name collision.
type ResourceDiagnostic struct {
	Type      string
	Message   string
	Path      string
	Collision *ResourceCollision
}

// LoadSkillsResult bundles skills and diagnostics.
type LoadSkillsResult struct {
	Skills      []Skill
	Diagnostics []ResourceDiagnostic
}

const (
	maxSkillNameLength        = 64
	maxSkillDescriptionLength = 1024
)

// validateSkillName validates per the Agent Skills spec.
// skillNameRegex matches a valid skill name: lowercase letters, digits and
// hyphens.
var skillNameRegex = regexp.MustCompile(`^[a-z0-9-]+$`)

func validateSkillName(name string) []string {
	var errors []string
	nameLength := ai.JSLength(name)
	if nameLength > maxSkillNameLength {
		errors = append(errors, fmt.Sprintf("name exceeds %d characters (%d)", maxSkillNameLength, nameLength))
	}
	if !skillNameRegex.MatchString(name) {
		errors = append(errors, "name contains invalid characters (must be lowercase a-z, 0-9, hyphens only)")
	}
	if strings.HasPrefix(name, "-") || strings.HasSuffix(name, "-") {
		errors = append(errors, "name must not start or end with a hyphen")
	}
	if strings.Contains(name, "--") {
		errors = append(errors, "name must not contain consecutive hyphens")
	}
	return errors
}

// loadSkillFromFile parses one skill file.
func loadSkillFromFile(filePath string, source string) (*Skill, []ResourceDiagnostic) {
	var diagnostics []ResourceDiagnostic
	isDeclaredSkill := filepath.Base(filePath) == "SKILL.md"

	rawContent, err := os.ReadFile(filePath)
	if err != nil {
		diagnostics = append(diagnostics, ResourceDiagnostic{
			Type: "warning", Message: err.Error(), Path: filePath,
		})
		return nil, diagnostics
	}

	parsed := ParseFrontmatter(DecodeUTF8WithReplacement(rawContent))
	if parsed.Err != "" {
		// The reference catches the yaml throw and drops the file; only a declared
		// SKILL.md reports the reason (core/skills.ts) (D712).
		if isDeclaredSkill {
			diagnostics = append(diagnostics, ResourceDiagnostic{Type: "warning", Message: parsed.Err, Path: filePath})
		}
		return nil, diagnostics
	}
	description := parsed.Frontmatter["description"]
	if parsed.NonStrings["description"] {
		description = ""
	}
	hasDescription := ai.JSTrim(description) != ""
	if !isDeclaredSkill && !hasDescription {
		return nil, diagnostics
	}

	skillDir := filepath.Dir(filePath)
	parentDirName := filepath.Base(skillDir)

	// Missing/empty description drops the skill (after validation warnings).
	if !hasDescription {
		if isDeclaredSkill {
			diagnostics = append(diagnostics, ResourceDiagnostic{
				Type: "warning", Message: "description is required", Path: filePath,
			})
		}
	}

	descriptionLength := ai.JSLength(description)
	if descriptionLength > maxSkillDescriptionLength {
		diagnostics = append(diagnostics, ResourceDiagnostic{Type: "warning", Message: fmt.Sprintf("description exceeds %d characters (%d)", maxSkillDescriptionLength, descriptionLength), Path: filePath})
	}

	name := parsed.Frontmatter["name"]
	if parsed.NonStrings["name"] {
		name = ""
	}
	if name == "" {
		name = parentDirName
	}
	for _, err := range validateSkillName(name) {
		diagnostics = append(diagnostics, ResourceDiagnostic{Type: "warning", Message: err, Path: filePath})
	}
	if !hasDescription {
		return nil, diagnostics
	}

	// Copy both strings out of the parsed frontmatter: the parser returns
	// substrings of the decoded file, so a few hundred bytes of name and
	// description would keep the whole SKILL.md body alive. A process that creates
	// many sessions, each with its own resource loader, would keep one copy of
	// every skill file per live session (pi v1.8.0 fad055892, utils/skills.ts).
	return &Skill{
		Name:                   strings.Clone(name),
		Description:            strings.Clone(description),
		FilePath:               filePath,
		BaseDir:                skillDir,
		SourceInfo:             createSkillSourceInfo(filePath, skillDir, source),
		DisableModelInvocation: parsed.Booleans["disable-model-invocation"],
	}, diagnostics
}

// LoadSkillsFromDir scans a directory tree: a root SKILL.md wins, then
// subdirectories are scanned recursively; dotfiles and node_modules are
// skipped (port of loadSkillsFromDir). The source identifier defaults to the
// temporary scope.
func LoadSkillsFromDir(dir string) LoadSkillsResult {
	return loadSkillsFromDir(dir, "")
}

// skillScanConcurrency bounds the directory reads one skills-tree walk keeps
// in flight. A skills tree is one of four concurrent boot passes (see
// CreateAgentSession's resource discovery), so this also keeps a deep tree
// from flooding the process with filesystem work.
const skillScanConcurrency = 4

// skillScanDir is one directory's scan: either a root SKILL.md short-circuit
// (terminal), or its entries in ReadDir order.
type skillScanDir struct {
	terminal bool
	root     *Skill
	rootDiag []ResourceDiagnostic
	items    []skillScanItem
	rules    []skillIgnoreRule
}

// skillScanItem is one entry in ReadDir order: a subdirectory (scanned later)
// or a parsed skill file.
type skillScanItem struct {
	subdir string
	skill  *Skill
	diag   []ResourceDiagnostic
}

// loadSkillsFromDir is LoadSkillsFromDir with the loader source identifier.
func loadSkillsFromDir(dir string, source string) LoadSkillsResult {
	scans := scanSkillTree(dir, source)
	if scans[dir] == nil {
		return LoadSkillsResult{}
	}
	var skills []Skill
	var diagnostics []ResourceDiagnostic
	assembleSkillDir(dir, scans, &skills, &diagnostics)
	return LoadSkillsResult{Skills: skills, Diagnostics: diagnostics}
}

// scanSkillTree reads every directory under rootDir on a bounded pool. The
// listings are independent, so on a high-latency filesystem the walk costs the
// slowest branch rather than the sum of every branch. The scan map is local to
// the call, so concurrent walks (and the concurrent boot passes that call this)
// share no state.
func scanSkillTree(rootDir string, source string) map[string]*skillScanDir {
	type scanJob struct {
		dir              string
		includeRootFiles bool
		inheritedRules   []skillIgnoreRule
	}
	type scanResult struct {
		dir  string
		scan *skillScanDir
	}

	scans := map[string]*skillScanDir{}
	// visited holds the identity of every directory this walk has scanned. A
	// symlink may point back at an ancestor (a checked-out collection with a
	// relative link does), and following it would walk the same subtree again
	// for as long as the link resolves: the pinned reference recurses without a
	// guard and never returns (D585). Identity rather than the path name is what
	// catches it, because the link spells the same directory differently.
	visited := map[string]bool{skillDirIdentity(rootDir): true}
	jobs := make(chan scanJob)
	results := make(chan scanResult)
	for range skillScanConcurrency {
		go func() {
			for job := range jobs {
				scan := readSkillDir(job.dir, rootDir, source, job.includeRootFiles, job.inheritedRules)
				results <- scanResult{dir: job.dir, scan: scan}
			}
		}()
	}

	queue := []scanJob{{dir: rootDir, includeRootFiles: true}}
	active := 0
	for len(queue) > 0 || active > 0 {
		var nextJob scanJob
		var send chan scanJob
		if len(queue) > 0 {
			nextJob = queue[0]
			send = jobs
		}
		select {
		case send <- nextJob:
			queue[0] = scanJob{}
			queue = queue[1:]
			active++
		case result := <-results:
			scans[result.dir] = result.scan
			active--
			kept := result.scan.items[:0]
			for _, item := range result.scan.items {
				if item.subdir == "" {
					kept = append(kept, item)
					continue
				}
				identity := skillDirIdentity(item.subdir)
				if visited[identity] {
					// Already scanned: drop the entry entirely so the assembly
					// pass does not descend into it either.
					continue
				}
				visited[identity] = true
				kept = append(kept, item)
				queue = append(queue, scanJob{dir: item.subdir, inheritedRules: result.scan.rules})
			}
			result.scan.items = kept
		}
	}
	close(jobs)
	return scans
}

// skillDirIdentity names the directory a path resolves to, so two spellings of
// the same directory (a real path and a symlink to it) share one identity. The
// device/inode pair is exact where the platform exposes it; the resolved path is
// the fallback for the platforms that do not.
func skillDirIdentity(path string) string {
	if info, err := os.Stat(path); err == nil {
		if dev, ino := statDeviceInode(info); dev != 0 || ino != 0 {
			return fmt.Sprintf("%d:%d", dev, ino)
		}
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// skillIgnoreRule is one parsed ignore-file line.
type skillIgnoreRule struct {
	pattern       *regexp.Regexp
	negated       bool
	directoryOnly bool
}

func skillIgnoreRulesForDir(dir, root string) []skillIgnoreRule {
	relativeDir, err := filepath.Rel(root, dir)
	if err != nil || relativeDir == "." {
		relativeDir = ""
	} else {
		relativeDir = strings.ReplaceAll(relativeDir, string(os.PathSeparator), "/") + "/"
	}
	var rules []skillIgnoreRule
	for _, filename := range []string{".gitignore", ".ignore", ".fdignore"} {
		content, err := os.ReadFile(filepath.Join(dir, filename))
		if err != nil {
			continue
		}
		for line := range strings.SplitSeq(string(content), "\n") {
			rule, ok := parseSkillIgnoreRule(strings.TrimSuffix(line, "\r"), relativeDir)
			if ok {
				rules = append(rules, rule)
			}
		}
	}
	return rules
}

func parseSkillIgnoreRule(line, prefix string) (skillIgnoreRule, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || (strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, "\\#")) {
		return skillIgnoreRule{}, false
	}
	pattern := line
	for strings.HasSuffix(pattern, " ") {
		backslashes := 0
		for index := len(pattern) - 2; index >= 0 && pattern[index] == 0x5c; index-- {
			backslashes++
		}
		if backslashes%2 == 1 {
			break
		}
		pattern = pattern[:len(pattern)-1]
	}
	negated := false
	if strings.HasPrefix(pattern, "!") {
		negated = true
		pattern = pattern[1:]
	} else if strings.HasPrefix(pattern, "\\!") {
		pattern = pattern[1:]
	}
	if strings.HasPrefix(pattern, "\\#") {
		pattern = pattern[1:]
	}
	// Upstream prefixIgnorePattern removes a leading slash before node-ignore.
	pattern = strings.TrimPrefix(pattern, "/")
	directoryOnly := strings.HasSuffix(pattern, "/")
	pattern = strings.TrimSuffix(pattern, "/")
	if prefix != "" {
		pattern = prefix + pattern
	}
	if pattern == "" {
		return skillIgnoreRule{}, false
	}
	// Matching is case-insensitive, as the pinned matcher compiles its rules
	// with JavaScript's `i` flag. The pattern's raw characters decide whether a
	// `-` opens a range, so `[a-Z]` drops the reversed range and keeps `a`, while
	// a folded `[a-z]` would match every letter. globToRegexp canonicalizes each
	// literal and bracket member with jsRegexCanonicalRune, and the path is
	// canonicalized the same way before matching.
	regexPattern, ok := globToRegexp(pattern)
	if !ok {
		return skillIgnoreRule{}, false
	}
	if !strings.Contains(pattern, "/") {
		regexPattern = `(?:[^/]+/)*` + regexPattern
	}
	compiled, err := regexp.Compile("^" + regexPattern + "$")
	if err != nil {
		return skillIgnoreRule{}, false
	}
	return skillIgnoreRule{pattern: compiled, negated: negated, directoryOnly: directoryOnly}, true
}

func encodeIgnorePath(path string) string {
	var builder strings.Builder
	for _, character := range path {
		writeIgnoreUnits(&builder, jsRegexCanonicalRune(character))
	}
	return builder.String()
}

func jsRegexCanonicalRune(character rune) rune {
	if character < 0x80 {
		if character >= 'a' && character <= 'z' {
			return character - ('a' - 'A')
		}
		return character
	}
	if character > 0xFFFF {
		return character
	}
	// JavaScript's toUpperCase expands these Greek ypogegrammeni forms to two
	// code units (the base letter followed by U+0399), so Canonicalize leaves
	// them unchanged; unicode.ToUpper folds them onto a single precomposed rune.
	switch {
	case character >= 0x1F80 && character <= 0x1F87,
		character >= 0x1F90 && character <= 0x1F97,
		character >= 0x1FA0 && character <= 0x1FA7,
		character == 0x1FB3, character == 0x1FC3, character == 0x1FF3:
		return character
	}
	upper := unicode.ToUpper(character)
	if upper < 0x80 {
		return character
	}
	return upper
}

func writeIgnoreUnits(builder *strings.Builder, character rune) {
	if character <= 0xFFFF {
		builder.WriteRune(character)
		return
	}
	character -= 0x10000
	builder.WriteRune(0xF0000 + 0xD800 + (character >> 10))
	builder.WriteRune(0xF0000 + 0xDC00 + (character & 0x3FF))
}

func writeIgnoreLiteral(builder *strings.Builder, character rune) {
	character = jsRegexCanonicalRune(character)
	if character <= 0xFFFF {
		builder.WriteString(regexp.QuoteMeta(string(character)))
		return
	}
	character -= 0x10000
	builder.WriteString(regexp.QuoteMeta(string(0xF0000 + 0xD800 + (character >> 10))))
	builder.WriteString(regexp.QuoteMeta(string(0xF0000 + 0xDC00 + (character & 0x3FF))))
}

// globToRegexp translates a gitignore pattern body to a regular expression. The
// bool is false when the pattern can never match, which is git's `WM_ABORT_ALL`
// for a bracket expression that never closes or names an unknown POSIX class.
func globToRegexp(pattern string) (string, bool) {
	var builder strings.Builder
	runes := []rune(pattern)
	for index := 0; index < len(runes); index++ {
		switch runes[index] {
		case '\\':
			if index+1 < len(runes) {
				index++
			}
			writeIgnoreLiteral(&builder, runes[index])
		case '*':
			start := index
			for index+1 < len(runes) && runes[index+1] == '*' {
				index++
			}
			starCount := index - start + 1
			segmentBoundaryBefore := start == 0 || runes[start-1] == '/'
			segmentBoundaryAfter := index+1 == len(runes) || runes[index+1] == '/'
			if starCount == 2 && segmentBoundaryBefore && segmentBoundaryAfter {
				if index+1 < len(runes) && runes[index+1] == '/' {
					index++
					builder.WriteString(`(?s:.*/)?`)
				} else {
					builder.WriteString(`(?s:.*)`)
				}
			} else {
				builder.WriteString(`[^/]*`)
			}
		case '?':
			builder.WriteString(`[^/]`)
		case '[':
			source, end, ok := scanIgnoreBracket(runes, index)
			if !ok {
				return "", false
			}
			builder.WriteString(source)
			index = end
		default:
			writeIgnoreLiteral(&builder, runes[index])
		}
	}
	return builder.String(), true
}

// ignoreRuneInterval is one inclusive range of a bracket expression.
type ignoreRuneInterval struct{ low, high rune }

// ignorePOSIXClasses expands the twelve ASCII classes git's `wildmatch.c`
// recognizes, with git's own ASCII-only ctype boundaries. `upper` and `lower`
// both name `a-z`: the pattern is compiled with the regexp `i` flag, which is
// how the pinned matcher makes `[[:upper:]]` match `a` as well as `A`.
var ignorePOSIXClasses = map[string][]ignoreRuneInterval{
	"alnum":  {{'0', '9'}, {'a', 'z'}},
	"alpha":  {{'a', 'z'}},
	"blank":  {{' ', ' '}, {'\t', '\t'}},
	"cntrl":  {{0x00, 0x1f}, {0x7f, 0x7f}},
	"digit":  {{'0', '9'}},
	"graph":  {{0x21, 0x7e}},
	"lower":  {{'a', 'z'}},
	"print":  {{0x20, 0x7e}},
	"punct":  {{0x21, 0x2f}, {0x3a, 0x40}, {0x5b, 0x60}, {0x7b, 0x7e}},
	"space":  {{' ', ' '}, {'\t', '\t'}, {'\n', '\n'}, {'\r', '\r'}},
	"upper":  {{'a', 'z'}},
	"xdigit": {{'0', '9'}, {'a', 'f'}},
}

// scanIgnoreBracket reads the bracket expression that starts at
// pattern[start] === '[', mirroring `scanBracket` in the pinned node-ignore
// package, which follows the member loop of git's `wildmatch.c`:
//
//   - a `]` right after `[` or after `!`/`^` is a literal member, not the end
//   - `[:name:]` is one of the twelve ASCII classes, an unknown name or an
//     unterminated expression aborts the whole pattern
//   - `\` escapes the next member
//   - an out-of-order range keeps its lower bound and drops the range
//   - a bracket expression never matches a path separator
//
// It returns the regular-expression source, the index of the closing `]`, and
// whether the pattern survived. Before this port the body was copied verbatim,
// which read a leading `^` as a literal member (turning `[^a]` into `[\^a]`),
// dropped any pattern whose body was not a valid Go class (`[[:alpha:]]`,
// `[c-a]`) and let a class match a `/`.
func scanIgnoreBracket(pattern []rune, start int) (string, int, bool) {
	length := len(pattern)
	index := start + 1
	negated := false
	if index < length && (pattern[index] == '!' || pattern[index] == '^') {
		negated = true
		index++
	}

	var intervals []ignoreRuneInterval
	// prev is the member a `-` could extend into a range, or 0 when the
	// previous member can not open one.
	var prev rune

	for {
		if index >= length {
			return "", 0, false
		}
		character := pattern[index]

		switch {
		case character == '\\':
			if index+1 >= length {
				return "", 0, false
			}
			escaped := pattern[index+1]
			intervals = append(intervals, ignoreRuneInterval{escaped, escaped})
			prev = escaped
			index++
		case character == '-' && prev != 0 && index+1 < length && pattern[index+1] != ']':
			index++
			high := pattern[index]
			if high == '\\' {
				index++
				if index >= length {
					return "", 0, false
				}
				high = pattern[index]
			}
			if prev <= high {
				intervals = append(intervals, ignoreRuneInterval{prev, high})
			}
			prev = 0
		case character == '[' && index+1 < length && pattern[index+1] == ':':
			nameStart := index + 2
			end := nameStart
			for end < length && pattern[end] != ']' {
				end++
			}
			if end == length {
				return "", 0, false
			}
			if end > nameStart && pattern[end-1] == ':' {
				expansion, ok := ignorePOSIXClasses[string(pattern[nameStart:end-1])]
				if !ok {
					return "", 0, false
				}
				intervals = append(intervals, expansion...)
				prev = 0
				index = end
			} else {
				// No closing `:]`, so the `[` is a plain member.
				intervals = append(intervals, ignoreRuneInterval{'[', '['})
				prev = '['
				index = nameStart - 2
			}
		default:
			intervals = append(intervals, ignoreRuneInterval{character, character})
			prev = character
		}

		index++
		if index < length && pattern[index] == ']' {
			return ignoreClassSource(negated, canonicalizeIgnoreIntervals(intervals)), index, true
		}
	}
}

// canonicalizeIgnoreIntervals maps every member of a bracket expression the
// way JavaScript's `i` flag canonicalizes input, then returns sorted, merged
// intervals. Runes above the BMP stay as they are, as do surrogates.
func canonicalizeIgnoreIntervals(intervals []ignoreRuneInterval) []ignoreRuneInterval {
	canonical := make([]ignoreRuneInterval, 0, len(intervals))
	var mapped []rune
	for _, interval := range intervals {
		bmpHigh := interval.high
		if bmpHigh > 0xFFFF {
			bmpHigh = 0xFFFF
		}
		if interval.low <= bmpHigh {
			mapped = mapped[:0]
			for character := interval.low; character <= bmpHigh; character++ {
				mapped = append(mapped, jsRegexCanonicalRune(character))
			}
			for _, character := range mapped {
				canonical = append(canonical, ignoreRuneInterval{character, character})
			}
		}
		if interval.high > 0xFFFF {
			low := interval.low
			if low < 0x10000 {
				low = 0x10000
			}
			canonical = append(canonical, ignoreRuneInterval{low, interval.high})
		}
	}
	slices.SortFunc(canonical, func(a, b ignoreRuneInterval) int {
		if a.low != b.low {
			return int(a.low - b.low)
		}
		return int(a.high - b.high)
	})
	merged := canonical[:0]
	for _, interval := range canonical {
		if len(merged) > 0 && interval.low <= merged[len(merged)-1].high+1 {
			if interval.high > merged[len(merged)-1].high {
				merged[len(merged)-1].high = interval.high
			}
			continue
		}
		merged = append(merged, interval)
	}
	return merged
}

// ignoreClassSource renders the class, never letting it match a path
// separator: a negated class excludes `/` outright, and a positive one has `/`
// cut out of every interval that spans it. node-ignore guards the positive form
// with a `(?!\/)` lookahead, which RE2 does not have.
func ignoreClassSource(negated bool, intervals []ignoreRuneInterval) string {
	var builder strings.Builder
	if negated {
		builder.WriteString(`[^/`)
	} else {
		builder.WriteByte('[')
	}
	for _, interval := range intervals {
		parts := []ignoreRuneInterval{interval}
		if !negated && interval.low <= '/' && '/' <= interval.high {
			parts = parts[:0]
			if interval.low < '/' {
				parts = append(parts, ignoreRuneInterval{interval.low, '/' - 1})
			}
			if interval.high > '/' {
				parts = append(parts, ignoreRuneInterval{'/' + 1, interval.high})
			}
			if len(parts) == 0 {
				parts = append(parts, ignoreRuneInterval{interval.low, interval.low})
			}
		}
		for _, part := range parts {
			writeIgnoreClassMember(&builder, part.low)
			if part.high != part.low {
				builder.WriteByte('-')
				writeIgnoreClassMember(&builder, part.high)
			}
		}
	}
	builder.WriteByte(']')
	return builder.String()
}

// writeIgnoreClassMember writes one character for use inside a character class,
// escaping the members that would otherwise end or change it.
func writeIgnoreClassMember(builder *strings.Builder, character rune) {
	switch character {
	case '\\', ']', '^', '-', '[':
		builder.WriteByte('\\')
	}
	builder.WriteRune(character)
}

func skillPathIgnored(path string, isDirectory bool, rules []skillIgnoreRule) bool {
	ignored := false
	for _, rule := range rules {
		if rule.directoryOnly && !isDirectory {
			continue
		}
		if rule.pattern.MatchString(encodeIgnorePath(path)) {
			ignored = !rule.negated
		}
	}
	return ignored
}

func relativeSkillPath(root, path string) string {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return strings.ReplaceAll(relative, string(os.PathSeparator), "/")
}

// skillEntryType follows symlinks like upstream's statSync checks. Broken links
// are skipped.
func skillEntryType(entry os.DirEntry, fullPath string) (isFile, isDirectory bool) {
	if entry.Type()&os.ModeSymlink != 0 {
		info, err := os.Stat(fullPath)
		if err != nil {
			return false, false
		}
		return info.Mode().IsRegular(), info.IsDir()
	}
	return entry.Type().IsRegular(), entry.IsDir()
}

// readSkillDir reads one directory and parses the skill files directly inside
// it. A subdirectory becomes an item; its scan is filled in by a later worker.
func readSkillDir(dir, root string, source string, includeRootFiles bool, inheritedRules []skillIgnoreRule) *skillScanDir {
	// The reference calls readdirSync, whose libuv scandir sorts entry names;
	// File.ReadDir returns the filesystem's native order, so sort before walking.
	// Name order decides both the visited order and which root SKILL.md wins.
	directory, err := os.Open(dir)
	if err != nil {
		return &skillScanDir{}
	}
	entries, err := directory.ReadDir(-1)
	_ = directory.Close()
	if err != nil {
		return &skillScanDir{}
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	rules := append([]skillIgnoreRule(nil), inheritedRules...)
	rules = append(rules, skillIgnoreRulesForDir(dir, root)...)
	// A root SKILL.md short-circuits (one skill per directory root).
	for _, entry := range entries {
		name := DecodeUTF8WithReplacement([]byte(entry.Name()))
		fullPath := filepath.Join(dir, name)
		isFile, _ := skillEntryType(entry, fullPath)
		if name != "SKILL.md" || !isFile || skillPathIgnored(relativeSkillPath(root, fullPath), false, rules) {
			continue
		}
		skill, diag := loadSkillFromFile(fullPath, source)
		return &skillScanDir{terminal: true, root: skill, rootDiag: diag}
	}
	scan := &skillScanDir{rules: rules}
	for _, entry := range entries {
		name := DecodeUTF8WithReplacement([]byte(entry.Name()))
		if strings.HasPrefix(name, ".") || name == "node_modules" {
			continue
		}
		fullPath := filepath.Join(dir, name)
		isFile, isDirectory := skillEntryType(entry, fullPath)
		if skillPathIgnored(relativeSkillPath(root, fullPath), isDirectory, rules) {
			continue
		}
		if isDirectory {
			scan.items = append(scan.items, skillScanItem{subdir: fullPath})
			continue
		}
		if !isFile || !includeRootFiles || !strings.HasSuffix(name, ".md") {
			continue
		}
		skill, diag := loadSkillFromFile(fullPath, source)
		scan.items = append(scan.items, skillScanItem{skill: skill, diag: diag})
	}
	return scan
}

// assembleSkillDir replays one directory's scan depth-first in name order,
// which reproduces the reference walk's skills and diagnostics order.
func assembleSkillDir(dir string, scans map[string]*skillScanDir, skills *[]Skill, diagnostics *[]ResourceDiagnostic) {
	scan := scans[dir]
	if scan == nil {
		return
	}
	if scan.terminal {
		if scan.root != nil {
			*skills = append(*skills, *scan.root)
		}
		*diagnostics = append(*diagnostics, scan.rootDiag...)
		return
	}
	for _, item := range scan.items {
		if item.subdir != "" {
			assembleSkillDir(item.subdir, scans, skills, diagnostics)
			continue
		}
		if item.skill != nil {
			*skills = append(*skills, *item.skill)
		}
		*diagnostics = append(*diagnostics, item.diag...)
	}
}

// LoadSkillsOptions are LoadSkills inputs.
type LoadSkillsOptions struct {
	Cwd             string
	AgentDir        string
	SkillPaths      []string
	IncludeDefaults bool
}

// LoadSkills loads skills from user and project locations: the agent and user
// `.pi/skills` dirs, the user `~/.agents/skills` dir, and the project's
// `.agents/skills` dirs from cwd up to the git repository root. The project
// dirs are only scanned when trustProject is set (upstream's project-trust
// rule; pi answers "untrusted" headless by default).
func LoadSkills(options LoadSkillsOptions, trustProject bool) LoadSkillsResult {
	resolvedCwd := ResolvePath(options.Cwd, "", PathInputOptions{})
	resolvedAgentDir := ResolvePath(options.AgentDir, "", PathInputOptions{})

	// Insertion-ordered name map (upstream's Map preserves insertion order).
	var skills []Skill
	skillIndex := map[string]int{}
	realPathSet := map[string]bool{}
	var allDiagnostics []ResourceDiagnostic
	var collisionDiagnostics []ResourceDiagnostic

	addSkills := func(result LoadSkillsResult) {
		allDiagnostics = append(allDiagnostics, result.Diagnostics...)
		for _, skill := range result.Skills {
			// Resolve symlinks and case so the same file loaded twice is skipped
			// silently (upstream getResourcePathKey).
			realPath := ResourcePathKey(skill.FilePath)
			if realPathSet[realPath] {
				continue
			}
			if existingIndex, ok := skillIndex[skill.Name]; ok {
				existing := skills[existingIndex]
				collisionDiagnostics = append(collisionDiagnostics, ResourceDiagnostic{
					Type: "collision", Message: "name \"" + skill.Name + "\" collision", Path: skill.FilePath,
					Collision: &ResourceCollision{
						ResourceType: "skill", Name: skill.Name,
						WinnerPath: existing.FilePath, LoserPath: skill.FilePath,
					},
				})
				continue
			}
			skillIndex[skill.Name] = len(skills)
			skills = append(skills, skill)
			realPathSet[realPath] = true
		}
	}

	userSkillsDir := filepath.Join(resolvedAgentDir, "skills")
	projectSkillsDir := filepath.Join(resolvedCwd, ".pi", "skills")
	isUnderPath := func(target string, root string) bool {
		return IsPathWithin(root, target)
	}

	userAgentsSkillsDir := userAgentsSkillsDirPath()
	if options.IncludeDefaults {
		addSkills(loadSkillsFromDir(userSkillsDir, "user"))
	}
	// The project skills dirs stay gated on project trust (the Go loader's
	// added parameter; upstream gates them in the resource loader).
	if trustProject && options.IncludeDefaults {
		addSkills(loadSkillsFromDir(projectSkillsDir, "project"))
		// The workspace's .agents/skills from cwd up to the git repository
		// root, with the user dir filtered out so it loads once with the
		// user scope (upstream collectAncestorAgentsSkillDirs and the
		// package manager's project-trust gate).
		for _, dir := range projectAgentsSkillDirs(resolvedCwd, true, userAgentsSkillsDir) {
			addSkills(loadSkillsFromDir(dir, "project"))
		}
	}
	if options.IncludeDefaults && userAgentsSkillsDir != "" {
		// ~/.agents/skills is a user-level location, on regardless of trust
		// (upstream collectResources adds it outside the trust gate).
		addSkills(loadSkillsFromDir(userAgentsSkillsDir, "user"))
	}

	getSource := func(resolvedPath string) string {
		if !options.IncludeDefaults {
			if isUnderPath(resolvedPath, userSkillsDir) {
				return "user"
			}
			if isUnderPath(resolvedPath, projectSkillsDir) {
				return "project"
			}
		}
		return "path"
	}

	for _, rawPath := range options.SkillPaths {
		resolvedPath := ResolvePath(rawPath, resolvedCwd, PathInputOptions{Trim: true})
		info, err := os.Stat(resolvedPath)
		if err != nil {
			allDiagnostics = append(allDiagnostics, ResourceDiagnostic{
				Type: "warning", Message: "skill path does not exist", Path: resolvedPath,
			})
			continue
		}
		source := getSource(resolvedPath)
		if info.IsDir() {
			addSkills(loadSkillsFromDir(resolvedPath, source))
			continue
		}
		if info.Mode().IsRegular() && strings.HasSuffix(resolvedPath, ".md") {
			skill, diag := loadSkillFromFile(resolvedPath, source)
			if skill != nil {
				// Upstream keeps the file's warnings next to the loaded skill.
				addSkills(LoadSkillsResult{Skills: []Skill{*skill}, Diagnostics: diag})
			} else {
				allDiagnostics = append(allDiagnostics, diag...)
			}
			continue
		}
		allDiagnostics = append(allDiagnostics, ResourceDiagnostic{
			Type: "warning", Message: "skill path is not a markdown file", Path: resolvedPath,
		})
	}

	return LoadSkillsResult{Skills: skills, Diagnostics: append(allDiagnostics, collisionDiagnostics...)}
}

// userAgentsSkillsDirPath resolves the user-level .agents/skills directory
// (~/.agents/skills), the same way the trust check resolves it so the project
// walk can filter it out.
func userAgentsSkillsDirPath() string {
	home := homeDir()
	if override := os.Getenv("HOME"); override != "" {
		home = override
	}
	if strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(CanonicalizePath(ResolvePath(home, "", PathInputOptions{})), ".agents", "skills")
}

// findGitRepoRoot returns the directory containing .git at or above startDir,
// or "" when there is none (upstream findGitRepoRoot).
func findGitRepoRoot(startDir string) string {
	dir := startDir
	for {
		if PathExists(filepath.Join(dir, ".git")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// collectAncestorAgentsSkillDirs lists .agents/skills from startDir up to and
// including the git repository root, or the filesystem root when there is none
// (upstream collectAncestorAgentsSkillDirs).
func collectAncestorAgentsSkillDirs(startDir string) []string {
	resolved := CanonicalizePath(ResolvePath(startDir, "", PathInputOptions{}))
	gitRoot := findGitRepoRoot(resolved)
	var dirs []string
	dir := resolved
	for {
		dirs = append(dirs, filepath.Join(dir, ".agents", "skills"))
		if gitRoot != "" && dir == gitRoot {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return dirs
}

// projectAgentsSkillDirs is collectAncestorAgentsSkillDirs gated on project
// trust, with the user directory removed so it is not loaded twice (upstream
// filters the resolved user dir out of the project set).
func projectAgentsSkillDirs(cwd string, trusted bool, userAgentsSkillsDir string) []string {
	if !trusted {
		return nil
	}
	dirs := collectAncestorAgentsSkillDirs(cwd)
	filtered := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if PathsEqual(dir, userAgentsSkillsDir) {
			continue
		}
		filtered = append(filtered, dir)
	}
	return filtered
}

// escapeXML escapes XML entities (port of escapeXml).
func escapeXML(str string) string {
	str = strings.ReplaceAll(str, "&", "&amp;")
	str = strings.ReplaceAll(str, "<", "&lt;")
	str = strings.ReplaceAll(str, ">", "&gt;")
	str = strings.ReplaceAll(str, `"`, "&quot;")
	return strings.ReplaceAll(str, "'", "&apos;")
}

// FormatSkillsForPrompt renders the available_skills block (Agent Skills
// XML format). Skills with disableModelInvocation are excluded.
func FormatSkillsForPrompt(skills []Skill, fileReadTool string) string {
	var visible []Skill
	for _, skill := range skills {
		if !skill.DisableModelInvocation {
			visible = append(visible, skill)
		}
	}
	if len(visible) == 0 {
		return ""
	}
	lines := []string{
		"\n\nThe following skills provide specialized instructions for specific tasks.",
		"Use the read tool to load a skill's file when the task matches its description.",
		"Resolve relative paths against the skill's directory (parent of SKILL.md). Use absolute paths in tool calls.",
		"",
		"<available_skills>",
	}
	switch fileReadTool {
	case "bash":
		lines[1] = "Use bash to load a skill's file when the task matches its description."
	case "indirect":
		lines[1] = "Load a skill's file when the task matches its description."
	}
	for _, skill := range visible {
		lines = append(lines,
			"  <skill>",
			"    <name>"+escapeXML(skill.Name)+"</name>",
			"    <description>"+escapeXML(skill.Description)+"</description>",
			"    <location>"+escapeXML(skill.FilePath)+"</location>",
			"  </skill>")
	}
	lines = append(lines, "</available_skills>")
	return strings.Join(lines, "\n")
}
