package coding

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dat267/pier/ai"
)

// MatchGlob matches a value against a minimatch-style pattern as used by
// model-scope resolution (upstream uses minimatch with { nocase: true }).
//
// Supported syntax: `*` (any run of characters except "/"), a whole-segment `**`
// (any run of path segments, never crossing into a segment that starts with
// "."), `?` (one character except "/"), `[...]` character classes with ranges
// and `!`/`^` negation, brace groups (comma alternatives and `{1..3}`-style
// sequences) and `\` escaping.
//
// Like minimatch, a pattern starting with `#` is a comment and matches
// nothing, and each leading `!` inverts the match (`!*mini*` is every value
// `*mini*` does not match).
//
// Extended globs (`!(...)`, `+(...)`, `?(...)`, `@(...)`, `*(...)`) inside a
// segment run through globext.go, and POSIX character classes are Unicode
// property sets (D850). `\`-escaped separators and minimatch's `matchBase`
// option are not implemented; model ids never use them. `nocase` folds by
// Unicode simple case mapping, like minimatch's `iu` flag (D851). D262 covers
// the one remaining difference, in minimatch's escaped-suffix fast path.
func MatchGlob(pattern, value string, nocase bool) bool {
	return matchGlob(pattern, value, nocase, false)
}

// MatchGlobDot is MatchGlob with minimatch's `dot: true`: a wildcard may match a
// leading "." in a segment. The find tool's Windows path matcher passes it
// (find.ts builds its Minimatch with dot: true so `*` matches dotfiles, keeping
// fd's glob behavior).
func MatchGlobDot(pattern, value string, nocase bool) bool {
	return matchGlob(pattern, value, nocase, true)
}

func matchGlob(pattern, value string, nocase bool, dot bool) bool {
	if strings.HasPrefix(pattern, "#") {
		return false
	}
	body := strings.TrimLeft(pattern, "!")
	negate := (len(pattern)-len(body))%2 == 1
	// minimatch only takes its `this.empty` shortcut (compare the whole value to
	// "") when the pattern was literally "" before negation was stripped. A
	// pattern of only "!" marks strips to an empty body but keeps a single empty
	// row in the set, which matches a value whose segments are all empty: "!"
	// leaves "/" unmatched because its row hits and negate inverts it, while "!!"
	// matches it (minimatch v11.0.3 Minimatch#make and #split).
	emptyRow := body == "" && pattern != ""
	return matchGlobBody(body, value, nocase, emptyRow, dot) != negate
}

// matchGlobBody matches a pattern with its comment and negation prefix
// already handled.
func matchGlobBody(pattern, value string, nocase bool, emptyRow bool, dot bool) bool {
	if pattern == "" {
		if emptyRow {
			// The empty row matches when every segment is empty: "" (one empty
			// segment) and "/" or "//" (collapsed to none).
			for _, segment := range globSegments(value) {
				if segment != "" {
					return false
				}
			}
			return true
		}
		// A literal "" pattern matches only the empty path.
		return value == ""
	}
	valueSegments := globSegments(value)
	if value == "" {
		// An empty path has one empty segment, which a globstar may consume.
		valueSegments = []string{""}
	}
	for _, expanded := range expandBraces(pattern) {
		if matchSegmentList(canonicalGlobPattern(expanded), valueSegments, nocase, dot) {
			return true
		}
	}
	// A numeric sequence too large to expand still has to match its whole
	// range: minimatch leaves any sequence with RANGE_MIN (100) or more values in
	// the pattern as marked text and tests it numerically, so `{1..200000}`
	// matches 150000. Expansion stops at globBraceExpansionMax, which made every
	// value past the cap unreachable (D849).
	return matchDeferredBraceRanges(pattern, valueSegments, nocase, dot)
}

// matchDeferredBraceRanges matches a pattern whose numeric brace sequences are
// too large to expand. The ranges are replaced by markers first, so the other
// brace groups still expand around them and each remaining range is tested
// numerically inside its segment (minimatch 11.0.9 #expandBraces marks ranges
// before braceExpand).
func matchDeferredBraceRanges(pattern string, valueSegments []string, nocase bool, dot bool) bool {
	expanded, hasDeferred := expandBracesKeepingDeferred(pattern)
	if !hasDeferred {
		return false
	}
	for _, variant := range expanded {
		patternSegments := canonicalGlobPattern(variant)
		if matchSegmentListWith(patternSegments, valueSegments, nocase, dot, matchGlobSegmentDeferred) {
			return true
		}
	}
	return false
}

// expandBracesKeepingDeferred expands every brace group except numeric
// sequences too large for the expansion cap. Each large range is replaced by
// an unused private-use rune while the other groups expand, then restored so
// the segment matcher sees the range in its original position.
func expandBracesKeepingDeferred(pattern string) ([]string, bool) {
	var marked strings.Builder
	markers := map[rune]string{}
	nextMarker := rune(0xE000)
	hasDeferred := false
	for i := 0; i < len(pattern); {
		if pattern[i] == '\\' && i+1 < len(pattern) {
			marked.WriteByte(pattern[i])
			marked.WriteByte(pattern[i+1])
			i += 2
			continue
		}
		if pattern[i] == '{' && (i == 0 || (pattern[i-1] != '$' && pattern[i-1] != '\\')) {
			if closeRel := strings.IndexByte(pattern[i+1:], '}'); closeRel >= 0 {
				closeAt := i + 1 + closeRel
				body := pattern[i+1 : closeAt]
				isAlpha, isSequence := braceSequenceKind(body)
				if isSequence && !isAlpha && braceSequenceCount(body) > globBraceExpansionMax {
					for strings.ContainsRune(pattern, nextMarker) {
						nextMarker++
						if nextMarker > 0xF8FF {
							return nil, false
						}
					}
					marker := nextMarker
					nextMarker++
					markers[marker] = body
					marked.WriteRune(marker)
					hasDeferred = true
					i = closeAt + 1
					continue
				}
			}
		}
		marked.WriteByte(pattern[i])
		i++
	}
	if !hasDeferred {
		return nil, false
	}
	expanded := expandBraces(marked.String())
	for index, variant := range expanded {
		for marker, body := range markers {
			variant = strings.ReplaceAll(variant, string(marker), "{"+body+"}")
		}
		expanded[index] = variant
	}
	return expanded, true
}

// matchGlobSegmentDeferred matches one path segment whose brace-expanded form
// may still contain large numeric ranges, testing those ranges numerically
// while ordinary glob syntax around them matches as usual.
func matchGlobSegmentDeferred(pattern, value string, nocase bool, dot bool) bool {
	if !patternHasDeferredRange(pattern) {
		return matchGlobSegment(pattern, value, nocase, dot)
	}
	if rest, ok := strings.CutPrefix(pattern, "[.]"); ok && !nocase {
		pattern = "." + rest
	}
	if value == "" && pattern != "" {
		return false
	}
	if value == "." || value == ".." {
		return strings.ReplaceAll(pattern, "[.]", ".") == value
	}
	p := []rune(pattern)
	s := []rune(value)
	if nocase {
		for index := range p {
			p[index] = toLowerRune(p[index])
		}
		for index := range s {
			s[index] = toLowerRune(s[index])
		}
	}
	if strings.Contains(pattern, "(") && globExtSegment(p) != nil {
		// Extglob patterns need the extglob matcher, which has no numeric-range
		// token; the normal expansion path already handled sizes it can expand.
		return false
	}
	if len(s) > 0 && s[0] == '.' && len(p) > 0 {
		switch p[0] {
		case '*', '?', '[':
			if !dot {
				return false
			}
		}
	}
	tokens := deferredRangeTokens(p)
	if len(tokens) == 0 {
		return matchSegmentHere([]rune(pattern), []rune(value), nocase)
	}
	type state struct{ pattern, value int }
	memo := make(map[state]uint8)
	var match func(patternIndex, valueIndex int) bool
	match = func(patternIndex, valueIndex int) bool {
		key := state{patternIndex, valueIndex}
		if cached := memo[key]; cached != 0 {
			return cached == 2
		}
		result := false
		if token, ok := tokens[patternIndex]; ok {
			maxLen := deferredRangeMaxTextLength(token.body, len(s)-valueIndex)
			for end := valueIndex + 1; end <= len(s) && end-valueIndex <= maxLen; end++ {
				if braceSequenceContains(token.body, string(s[valueIndex:end])) && match(token.end, end) {
					result = true
					break
				}
			}
		} else {
			switch {
			case patternIndex == len(p):
				result = valueIndex == len(s)
			case p[patternIndex] == '*':
				next := patternIndex + 1
				for next < len(p) && p[next] == '*' {
					next++
				}
				result = match(next, valueIndex) ||
					(valueIndex < len(s) && match(patternIndex, valueIndex+1))
			case p[patternIndex] == '?':
				result = valueIndex < len(s) && match(patternIndex+1, valueIndex+1)
			case p[patternIndex] == '[':
				if valueIndex < len(s) {
					consumed, ok := matchClass(p[patternIndex:], s[valueIndex], nocase)
					result = ok && match(patternIndex+consumed, valueIndex+1)
				}
			case p[patternIndex] == '\\':
				escaped := patternIndex + 1
				if escaped >= len(p) {
					escaped = patternIndex
				}
				result = valueIndex < len(s) && s[valueIndex] == p[escaped] &&
					match(escaped+1, valueIndex+1)
			default:
				result = valueIndex < len(s) && s[valueIndex] == p[patternIndex] &&
					match(patternIndex+1, valueIndex+1)
			}
		}
		if result {
			memo[key] = 2
		} else {
			memo[key] = 1
		}
		return result
	}
	return match(0, 0)
}

type deferredRangeToken struct {
	body string
	end  int
}

// patternHasDeferredRange reports whether the segment contains a numeric brace
// sequence too large to expand.
func patternHasDeferredRange(pattern string) bool {
	return len(deferredRangeTokens([]rune(pattern))) > 0
}

// deferredRangeTokens finds each deferred numeric range in the pattern runes.
func deferredRangeTokens(pattern []rune) map[int]deferredRangeToken {
	tokens := map[int]deferredRangeToken{}
	for index := 0; index < len(pattern); index++ {
		switch pattern[index] {
		case '\\':
			index++
		case '[':
			// Skip a character class: a range inside one is not a numeric token.
			for j := index + 1; j < len(pattern); j++ {
				if pattern[j] == '\\' {
					j++
					continue
				}
				if pattern[j] == ']' {
					index = j
					break
				}
			}
		case '{':
			if index > 0 && (pattern[index-1] == '$' || pattern[index-1] == '\\') {
				continue
			}
			closeAt := -1
			for j := index + 1; j < len(pattern); j++ {
				if pattern[j] == '}' {
					closeAt = j
					break
				}
			}
			if closeAt < 0 {
				continue
			}
			body := string(pattern[index+1 : closeAt])
			isAlpha, isSequence := braceSequenceKind(body)
			if isSequence && !isAlpha && braceSequenceCount(body) > globBraceExpansionMax {
				tokens[index] = deferredRangeToken{body: body, end: closeAt + 1}
				index = closeAt
			}
		}
	}
	return tokens
}

// deferredRangeMaxTextLength bounds the candidate substring a deferred range
// can match: a padded sequence has its pattern width, and JavaScript's number
// spelling is at most 32 characters for the finite values brace-expansion uses.
func deferredRangeMaxTextLength(body string, remaining int) int {
	parts := strings.Split(body, "..")
	width := 0
	if len(parts) >= 2 && (globPaddedSequenceRegex.MatchString(parts[0]) || globPaddedSequenceRegex.MatchString(parts[1])) {
		width = max(len(parts[0]), len(parts[1]))
	}
	limit := max(width, 32)
	if remaining < limit {
		return remaining
	}
	return limit
}

// braceSequenceCount is how many values a numeric sequence body produces,
// saturating so a huge range cannot overflow.
func braceSequenceCount(body string) int {
	parts := strings.Split(body, "..")
	if len(parts) < 2 {
		return 0
	}
	from := braceNumericValue(parts[0])
	to := braceNumericValue(parts[1])
	step := float64(1)
	if len(parts) == 3 {
		step = math.Max(math.Abs(braceNumericValue(parts[2])), 1)
	}
	if math.IsInf(from, 0) || math.IsInf(to, 0) {
		return globBraceExpansionMax + 1
	}
	count := math.Floor(math.Abs(to-from)/step) + 1
	if math.IsNaN(count) || count > float64(globBraceExpansionMax) {
		return globBraceExpansionMax + 1
	}
	return int(count)
}

// braceSequenceContains reports whether text is one of the sequence's values,
// honouring padding the way expandBraceSequence does.
func braceSequenceContains(body, text string) bool {
	parts := strings.Split(body, "..")
	if len(parts) < 2 {
		return false
	}
	from := braceNumericValue(parts[0])
	to := braceNumericValue(parts[1])
	step := float64(1)
	if len(parts) == 3 {
		step = math.Max(math.Abs(braceNumericValue(parts[2])), 1)
	}
	reverse := to < from
	if reverse {
		step = -step
	}
	width := max(len(parts[0]), len(parts[1]))
	padded := slices.ContainsFunc(parts, globPaddedSequenceRegex.MatchString)
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return false
	}
	// The value must be one of the produced spellings, so a padded sequence
	// rejects an unpadded number and vice versa.
	expected := ai.JSNumberToString(value)
	if padded {
		expected = padBraceNumber(value, width)
	}
	if expected != text {
		return false
	}
	if reverse {
		return value <= from && value >= to && math.Mod(from-value, -step) == 0
	}
	return value >= from && value <= to && math.Mod(value-from, step) == 0
}

const (
	// globBraceExpansionMax and globBraceExpansionMaxLength bound brace
	// expansion like brace-expansion's EXPANSION_MAX and EXPANSION_MAX_LENGTH
	// (the CVE-2026-14257 fix): a pattern with many brace groups is truncated
	// instead of exhausting memory.
	globBraceExpansionMax         = 100_000
	globBraceExpansionMaxLength   = 4_000_000
	globBraceExpansionMaxDepth    = 1_000
	globBraceExpansionMaxRewrites = 1_000
)

// expandBraces expands brace groups like brace-expansion: a comma group and a
// numeric or alphabetic sequence expand, a group with neither stays literal, and
// brace groups nested inside a non-expanding group still expand inner-first
// ("{a{b,c}}" is "{ab}" and "{ac}"). A backslash escapes the character after it.
// The expansion is bounded by the limits below.
func expandBraces(pattern string) []string {
	// minimatch only invokes brace-expansion when this syntax is present. That
	// layer unescapes backslash pairs in addition to the escaped punctuation.
	unescapeSlashes := globBraceExpansionRegex.MatchString(pattern)
	// brace-expansion preserves a leading empty group even before a comma set.
	if strings.HasPrefix(pattern, "{}") {
		pattern = `\{\}` + pattern[2:]
	}
	return unescapeBracePatterns(expandBracesWithin(pattern, true, 0), unescapeSlashes)
}

// expandBracesWithin mirrors brace-expansion's expand_: it consumes the
// pattern's brace groups left to right while combining a running accumulator.
// top marks the outermost call, where an empty alternative is dropped (Bash
// behavior) for a comma group.
func expandBracesWithin(pattern string, top bool, depth int) []string {
	if depth > globBraceExpansionMaxDepth {
		return []string{pattern}
	}
	acc := []string{""}
	dropEmpties := false
	firstGroup := true
	rewrites := 0
	current := pattern
	for {
		open, closeAt := globBraceGroup(current)
		if open < 0 {
			return combineExpansions(acc, current, []string{""}, dropEmpties)
		}
		pre, body, post := current[:open], current[open+1:closeAt], current[closeAt+1:]
		if strings.HasSuffix(pre, "$") {
			acc = combineExpansions(acc, current[:closeAt+1], []string{""}, dropEmpties && post == "")
			firstGroup = false
			if post == "" {
				return acc
			}
			current = post
			continue
		}
		isAlphaSequence, isSequence := braceSequenceKind(body)
		if !isSequence && !strings.Contains(body, ",") {
			if rewrites < globBraceExpansionMaxRewrites && globBraceRewriteRegex.MatchString(post) {
				rewrites++
				current = pre + "{" + body + `\}` + post
				top = true
				continue
			}
			// Nothing here expands; the rest of the string is literal.
			return combineExpansions(acc, current, []string{""}, dropEmpties)
		}
		if firstGroup {
			dropEmpties = top && !isSequence
			firstGroup = false
		}
		var values []string
		if isSequence {
			values = expandBraceSequence(body, isAlphaSequence)
		} else {
			parts := splitTopLevel(body)
			if len(parts) == 1 {
				// A comma nested in a brace inside the body: expand the body and
				// keep its braces ("{a{b,c}}" -> "{ab}", "{ac}").
				for _, expanded := range expandBracesWithin(parts[0], false, depth+1) {
					values = append(values, "{"+expanded+"}")
				}
			} else {
				dropEmptyValues := dropEmpties && post == "" && pre == ""
				for _, prefix := range acc {
					if prefix != "" {
						dropEmptyValues = false
						break
					}
				}
				length := 0
			alternatives:
				for _, part := range parts {
					expandedParts := expandBracesWithin(part, false, depth+1)
					if values == nil {
						values = make([]string, 0, globExpansionCapacity(len(parts), len(expandedParts)))
					}
					for _, expanded := range expandedParts {
						if dropEmptyValues && expanded == "" {
							continue
						}
						// The limit is brace-expansion's EXPANSION_MAX_LENGTH, which
						// bounds characters: JavaScript's `.length`, so UTF-16 code
						// units. Counting bytes cut a multibyte pattern short (a CJK
						// brace list of 9000 two-hundred-character members expanded
						// 6666 where the reference expands all 9000).
						if len(values) >= globBraceExpansionMax || length+ai.JSLength(expanded) > globBraceExpansionMaxLength {
							break alternatives
						}
						values = append(values, expanded)
						length += ai.JSLength(expanded)
					}
				}
			}
		}
		// Bash drops empty results only when nothing follows the group.
		acc = combineExpansions(acc, pre, values, dropEmpties && post == "")
		if len(post) == 0 {
			return acc
		}
		current = post
	}
}

// combineExpansions builds acc[a] + pre + values[v] for every combination,
// stopping at the expansion limits. Subsequent groups and literal suffixes must
// still be appended to the retained alternatives.
func combineExpansions(acc []string, pre string, values []string, dropEmpties bool) []string {
	out := make([]string, 0, globExpansionCapacity(len(acc), len(values)))
	length := 0
	for _, prefix := range acc {
		for _, value := range values {
			if len(out) >= globBraceExpansionMax {
				return out
			}
			expansion := prefix + pre + value
			if dropEmpties && expansion == "" {
				continue
			}
			// EXPANSION_MAX_LENGTH counts characters, as combine() does with
			// expansion.length.
			if length+ai.JSLength(expansion) > globBraceExpansionMaxLength {
				return out
			}
			length += ai.JSLength(expansion)
			out = append(out, expansion)
		}
	}
	return out
}

func globExpansionCapacity(left, right int) int {
	if right == 0 {
		return 0
	}
	if left > globBraceExpansionMax/right {
		return globBraceExpansionMax
	}
	return left * right
}

// braceSequenceKind reports whether a brace body is a numeric or alphabetic
// sequence ("1..5", "a..e..2").
func braceSequenceKind(body string) (isAlpha bool, isSequence bool) {
	if globNumericSequenceRegex.MatchString(body) {
		return false, true
	}
	if globAlphaSequenceRegex.MatchString(body) {
		return true, true
	}
	return false, false
}

var (
	globNumericSequenceRegex = regexp.MustCompile(`^-?\d+\.\.-?\d+(?:\.\.-?\d+)?$`)
	globAlphaSequenceRegex   = regexp.MustCompile(`^[a-zA-Z]\.\.[a-zA-Z](?:\.\.-?\d+)?$`)
	globBraceRewriteRegex    = regexp.MustCompile(`,(?:[^,\r\n\x{2028}\x{2029}][^\r\n\x{2028}\x{2029}]*)?}`)
	globBraceExpansionRegex  = regexp.MustCompile(`\{[^{\r\n\x{2028}\x{2029}]*\}`)
)

// expandBraceSequence expands "1..5", "5..1", "01..05" and "a..e..2", stopping
// at the expansion limits.
func expandBraceSequence(body string, isAlpha bool) (values []string) {
	parts := strings.Split(body, "..")
	if len(parts) < 2 {
		return nil
	}
	from := braceNumericValue(parts[0])
	to := braceNumericValue(parts[1])
	width := max(len(parts[0]), len(parts[1]))
	step := float64(1)
	if len(parts) == 3 {
		step = math.Max(math.Abs(braceNumericValue(parts[2])), 1)
	}
	reverse := to < from
	if reverse {
		step = -step
	}
	padded := slices.ContainsFunc(parts, globPaddedSequenceRegex.MatchString)
	total := 0
	for value := from; (!reverse && value <= to) || (reverse && value >= to); value += step {
		if len(values) >= globBraceExpansionMax {
			return values
		}
		var text string
		if isAlpha {
			text = string(rune(value))
			if text == "\\" {
				text = ""
			}
		} else if padded {
			text = padBraceNumber(value, width)
		} else {
			text = ai.JSNumberToString(value)
		}
		if total+ai.JSLength(text) > globBraceExpansionMaxLength {
			return values
		}
		total += ai.JSLength(text)
		values = append(values, text)
	}
	return values
}

var globPaddedSequenceRegex = regexp.MustCompile(`^-?0\d`)

// braceNumericValue is brace-expansion's numeric(): a numeric string is its
// value, anything else is the first character's code point.
func braceNumericValue(text string) float64 {
	if value, err := strconv.ParseFloat(text, 64); err == nil || math.IsInf(value, 0) {
		return value
	}
	if text == "" {
		return 0
	}
	return float64(text[0])
}

// padBraceNumber zero-pads a numeric sequence member to width.
func padBraceNumber(value float64, width int) string {
	digits := ai.JSNumberToString(value)
	negative := strings.HasPrefix(digits, "-")
	if negative {
		digits = digits[1:]
		width--
	}
	if len(digits) < width {
		digits = strings.Repeat("0", width-len(digits)) + digits
	}
	if negative {
		return "-" + digits
	}
	return digits
}

// unescapeBracePatterns turns the brace-expansion escapes into their literal
// characters; the glob matcher handles every other escape.
func unescapeBracePatterns(patterns []string, unescapeSlashes bool) []string {
	for index, pattern := range patterns {
		if strings.Contains(pattern, "\\") {
			patterns[index] = unescapeBracePattern(pattern, unescapeSlashes)
		}
	}
	return patterns
}

// unescapeBracePattern turns the brace-expansion escapes into their literal
// characters.
func unescapeBracePattern(pattern string, unescapeSlashes bool) string {
	var out strings.Builder
	out.Grow(len(pattern))
	for index := 0; index < len(pattern); index++ {
		if pattern[index] == '\\' && index+1 < len(pattern) {
			switch pattern[index+1] {
			case '{', '}', ',', '.':
				out.WriteByte(pattern[index+1])
				index++
				continue
			case '\\':
				out.WriteByte('\\')
				if !unescapeSlashes {
					out.WriteByte('\\')
				}
				index++
				continue
			}
		}
		out.WriteByte(pattern[index])
	}
	return out.String()
}

// globBraceGroup returns the first balanced unescaped brace group. Like
// balanced-match, it falls back to a complete inner group if an outer opening
// brace has no matching close (open is -1 when the pattern has no group).
func globBraceGroup(pattern string) (open, closeAt int) {
	open, closeAt = -1, -1
	var openings []int
	for index := 0; index < len(pattern); index++ {
		switch pattern[index] {
		case '\\':
			index++
		case '{':
			openings = append(openings, index)
		case '}':
			if len(openings) > 0 {
				start := openings[len(openings)-1]
				openings = openings[:len(openings)-1]
				if len(openings) == 0 {
					return start, index
				}
				if open < 0 || start < open {
					open, closeAt = start, index
				}
			}
		}
	}
	return open, closeAt
}

// splitTopLevel splits a brace body on its unescaped top-level commas.
func splitTopLevel(body string) []string {
	var parts []string
	depth := 0
	current := strings.Builder{}
	for index := 0; index < len(body); index++ {
		switch body[index] {
		case '\\':
			current.WriteByte(body[index])
			index++
			if index < len(body) {
				current.WriteByte(body[index])
			}
		case '{':
			depth++
			current.WriteByte(body[index])
		case '}':
			depth--
			current.WriteByte(body[index])
		case ',':
			if depth == 0 {
				parts = append(parts, current.String())
				current.Reset()
				continue
			}
			current.WriteByte(body[index])
		default:
			current.WriteByte(body[index])
		}
	}
	parts = append(parts, current.String())
	return parts
}

// canonicalGlobPattern applies minimatch's level-one optimization to an expanded
// pattern: adjacent globstars collapse and a ".." segment removes the segment
// before it unless that is "..", "." or "**". A pattern reduced to nothing is the
// empty segment, which matches "" and "/".
func canonicalGlobPattern(pattern string) []string {
	segments := globSegments(pattern)
	out := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment == "**" && len(out) > 0 && out[len(out)-1] == "**" {
			continue
		}
		if segment == ".." && len(out) > 0 {
			previous := out[len(out)-1]
			if previous != ".." && previous != "." && previous != "**" && previous != "" {
				out = out[:len(out)-1]
				continue
			}
		}
		out = append(out, segment)
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

// globSegments splits a pattern or value into path segments the way minimatch
// does by default (preserveMultipleSlashes is off): runs of separators collapse,
// and a trailing separator stays as one empty segment so "a/" keeps requiring
// one while "b/" still matches the pattern "b".
func globSegments(path string) []string {
	if path == "" {
		return nil
	}
	segments := make([]string, 0, 4)
	for index, segment := range strings.Split(path, "/") {
		if segment != "" {
			segments = append(segments, segment)
			continue
		}
		// Keep the empty segment that marks a leading slash (an absolute path);
		// the other runs collapse.
		if index == 0 {
			segments = append(segments, "")
		}
	}
	if strings.HasSuffix(path, "/") {
		segments = append(segments, "")
	}
	return segments
}

// matchSegmentList matches the pattern's path segments against the value's,
// treating a whole-segment `**` as a globstar and every other segment as a
// single-segment glob.
func matchSegmentList(pattern, value []string, nocase bool, dot bool) bool {
	return matchSegmentListWith(pattern, value, nocase, dot, matchGlobSegment)
}

func matchSegmentListWith(pattern, value []string, nocase bool, dot bool, segmentMatcher func(pattern, value string, nocase bool, dot bool) bool) bool {
	// dotFreeFrom[index] reports that no segment from index on starts with a
	// dot, which a globstar will not enter. With dot enabled a leading dot is
	// free, so a globstar crosses an ordinary dotfile or dot directory — but
	// "." and ".." are never free in any mode: minimatch's `dot: true` lifts the
	// rule for a dotfile, not for the relative segments, which no wildcard
	// matches (D852).
	dotFreeFrom := make([]bool, len(value)+1)
	dotFreeFrom[len(value)] = true
	for index := len(value) - 1; index >= 0; index-- {
		segment := value[index]
		isRelative := segment == "." || segment == ".."
		dotFreeFrom[index] = dotFreeFrom[index+1] && !isRelative && (dot || !isDotSegment(segment))
	}

	type state struct{ pattern, value int }
	memo := make(map[state]bool)
	seen := make(map[state]bool)
	var match func(patternIndex, valueIndex int) bool
	match = func(patternIndex, valueIndex int) bool {
		key := state{patternIndex, valueIndex}
		if seen[key] {
			return memo[key]
		}
		result := false
		switch {
		case patternIndex == len(pattern):
			// Extra trailing separators in the value are allowed (minimatch
			// preserves neither, but accepts "b/" for the pattern "b").
			result = true
			for _, segment := range value[valueIndex:] {
				if segment != "" {
					result = false
					break
				}
			}
		case pattern[patternIndex] == "**":
			if patternIndex == len(pattern)-1 {
				// A trailing globstar consumes every remaining segment, so it needs
				// at least one (minimatch: "a/**" does not match "a"). A globstar
				// that is the whole pattern also matches the empty path.
				dotFree := dotFreeFrom[valueIndex]
				remaining := valueIndex < len(value)
				soleGlobstar := patternIndex == 0 && len(pattern) == 1
				result = dotFree && (remaining || soleGlobstar)
				break
			}
			// A globstar between segments may consume nothing, which lets
			// "a/**/b" match "a/b".
			if match(patternIndex+1, valueIndex) {
				result = true
			} else if valueIndex < len(value) && globstarMayEnter(value[valueIndex], dot) {
				result = match(patternIndex, valueIndex+1)
			}
		default:
			// The empty segment that marks a leading slash is only matched by an
			// absolute pattern (or consumed by a globstar, above).
			root := valueIndex == 0 && valueIndex < len(value) && value[0] == "" && pattern[patternIndex] != ""
			result = !root && valueIndex < len(value) &&
				segmentMatcher(pattern[patternIndex], value[valueIndex], nocase, dot) &&
				match(patternIndex+1, valueIndex+1)
		}
		seen[key] = true
		memo[key] = result
		return result
	}
	return match(0, 0)
}

// globstarMayEnter reports whether a globstar may step onto a segment. With dot
// enabled an ordinary dotfile is enterable; "." and ".." never are (D852).
func globstarMayEnter(segment string, dot bool) bool {
	if segment == "." || segment == ".." {
		return false
	}
	return dot || !isDotSegment(segment)
}

// isDotSegment reports a path segment minimatch's globstar will not consume.
func isDotSegment(segment string) bool {
	return strings.HasPrefix(segment, ".")
}

// matchGlobSegment matches one pattern segment against one value segment.
func matchGlobSegment(pattern, value string, nocase bool, dot bool) bool {
	// minimatch's parser turns a class that holds only a dot into a literal dot,
	// except under nocase, where the class stays a case-folding matcher and so
	// counts as a wildcard for the leading-dot rule below (minimatch 11.0.9).
	if rest, ok := strings.CutPrefix(pattern, "[.]"); ok && !nocase {
		pattern = "." + rest
	}
	// A wildcard segment needs at least one character (only a trailing-separator
	// segment, spelled "", matches an empty one).
	if value == "" && pattern != "" {
		return false
	}
	if strings.Contains(pattern, "(") {
		p, s := []rune(pattern), []rune(value)
		if nocase {
			for index := range p {
				p[index] = toLowerRune(p[index])
			}
			for index := range s {
				s[index] = toLowerRune(s[index])
			}
		}
		if start := globExtSegment(p); start != nil {
			return matchGlobExt(start, s, dot, nocase)
		}
	}
	// minimatch never matches the "." or ".." path segments with anything but
	// that literal segment.
	if value == "." || value == ".." {
		return strings.ReplaceAll(pattern, "[.]", ".") == value
	}
	p := []rune(pattern)
	s := []rune(value)
	if nocase {
		for index := range p {
			p[index] = toLowerRune(p[index])
		}
		for index := range s {
			s[index] = toLowerRune(s[index])
		}
	}
	// The dotfile rule: a wildcard at the start of a segment does not match a
	// leading "." (a literal dot in the pattern still does). minimatch's
	// `dot: true` lifts it for the whole match.
	if len(s) > 0 && (s[0] == '.' || value == "." || value == "..") && len(p) > 0 {
		switch p[0] {
		case '*', '?', '[':
			// "." and ".." are barred in every mode; an ordinary dotfile is
			// barred only while dot is off (D852).
			if !dot || value == "." || value == ".." {
				return false
			}
		}
	}
	return matchSegmentHere(p, s, nocase)
}

// toLowerRune is the reference's per-character fold. minimatch compiles a
// literal and a class with the `iu` flag, so `nocase` uses Unicode SIMPLE case
// mapping: a character and its simple lowercase are equal, while a pair that
// needs full folding (U+0130 onto "i") stays distinct. Mapping only A-Z left
// every non-ASCII letter case-sensitive (D851).
func toLowerRune(char rune) rune {
	if char >= 'A' && char <= 'Z' {
		return char + ('a' - 'A')
	}
	if char < utf8.RuneSelf {
		return char
	}
	// Final sigma folds with both other sigmas under `iu`, so map the three
	// together instead of relying on ToLower alone (ToLower(Σ)=σ but
	// ToLower(ς)=ς, which would leave ς/Σ unequal).
	// U+0130 LATIN CAPITAL LETTER I WITH DOT ABOVE does not fold onto "i"
	// under `iu` (the full folding produces "i\u0307", which simple case
	// mapping cannot express), so keep it as itself.
	if char == '\u0130' {
		return char
	}
	if lower := unicode.ToLower(char); lower != char {
		return lower
	}
	if char == '\u03C2' { // ς GREEK SMALL LETTER FINAL SIGMA
		return '\u03C3'
	}
	return char
}

// matchSegmentHere matches a single path segment; it never sees a "/". The
// recursion is memoized on (pattern, value) offsets, so a pattern like
// "*a*a*...*b" cannot backtrack exponentially.
func matchSegmentHere(pattern, value []rune, nocase bool) bool {
	type state struct{ pattern, value int }
	// 0 is "not computed yet", 1 is false, 2 is true.
	memo := make(map[state]uint8)
	var match func(patternIndex, valueIndex int) bool
	match = func(patternIndex, valueIndex int) bool {
		key := state{patternIndex, valueIndex}
		if cached := memo[key]; cached != 0 {
			return cached == 2
		}
		result := false
		switch {
		case patternIndex == len(pattern):
			result = valueIndex == len(value)
		case pattern[patternIndex] == '*':
			// Adjacent stars inside a segment are a single star (minimatch treats
			// `a**b` as `a*b`).
			next := patternIndex + 1
			for next < len(pattern) && pattern[next] == '*' {
				next++
			}
			result = match(next, valueIndex) ||
				(valueIndex < len(value) && match(patternIndex, valueIndex+1))
		case pattern[patternIndex] == '?':
			result = valueIndex < len(value) && match(patternIndex+1, valueIndex+1)
		case pattern[patternIndex] == '[':
			if valueIndex < len(value) {
				consumed, ok := matchClass(pattern[patternIndex:], value[valueIndex], nocase)
				result = ok && match(patternIndex+consumed, valueIndex+1)
			}
		case pattern[patternIndex] == '\\':
			escaped := patternIndex + 1
			if escaped >= len(pattern) {
				escaped = patternIndex
			}
			result = valueIndex < len(value) && value[valueIndex] == pattern[escaped] &&
				match(escaped+1, valueIndex+1)
		default:
			result = valueIndex < len(value) && value[valueIndex] == pattern[patternIndex] &&
				match(patternIndex+1, valueIndex+1)
		}
		if result {
			memo[key] = 2
		} else {
			memo[key] = 1
		}
		return result
	}
	return match(0, 0)
}

// matchClass matches one character against a character class, returning the
// number of pattern runes the class consumed.
func matchClass(pattern []rune, char rune, nocase bool) (int, bool) {
	index := 1
	negated := false
	if index < len(pattern) && (pattern[index] == '!' || pattern[index] == '^') {
		negated = true
		index++
	}
	matched := false
	valid := false
	first := true
	for index < len(pattern) && (pattern[index] != ']' || first) {
		first = false
		// A POSIX bracket expression inside the class, `[[:alpha:]]`: minimatch
		// expands it through its posix table, so the whole thing stands for the
		// class rather than for the literal members `[`, `:`, the letters and
		// `]`. Consume it as one item (D714).
		if end, isClass := posixClassAt(pattern, index); isClass {
			if posixClassMatches(pattern[index:end], char, nocase) {
				matched = true
			}
			valid = true
			index = end
			continue
		}
		low := pattern[index]
		if low == '\\' && index+1 < len(pattern) {
			index++
			low = pattern[index]
		}
		index++
		if index+1 < len(pattern) && pattern[index] == '-' && pattern[index+1] != ']' {
			// parse-class.js rejects a POSIX class after a pending range start
			// and consumes the rest of the pattern as noMatch.
			if _, isClass := posixClassAt(pattern, index+1); isClass {
				return len(pattern), false
			}
			high := pattern[index+1]
			index += 2
			if high == '\\' && index < len(pattern) {
				high = pattern[index]
				index++
			}
			if low <= char && char <= high {
				matched = true
			}
			valid = valid || low <= high
			continue
		}
		valid = true
		if low == char {
			matched = true
		}
	}
	if index >= len(pattern) {
		// Unterminated class: treat "[" as a literal.
		return 1, char == '['
	}
	consumed := index + 1
	return consumed, valid && matched != negated
}

// posixClassAt reports whether a POSIX bracket expression starts at index
// (`[:name:]`) and where it ends, exclusive. The class name must be one the
// minimatch posix table knows; anything else is left to the ordinary member
// scan, which keeps `[[:bogus:]]` behaving as a literal set.
func posixClassAt(pattern []rune, index int) (int, bool) {
	if index+3 >= len(pattern) || pattern[index] != '[' || pattern[index+1] != ':' {
		return 0, false
	}
	end := index + 2
	for end < len(pattern) && pattern[end] != ':' {
		if !isASCIILetterRune(pattern[end]) {
			return 0, false
		}
		end++
	}
	if end+1 >= len(pattern) || pattern[end] != ':' || pattern[end+1] != ']' {
		return 0, false
	}
	if !isPosixClassName(string(pattern[index+2 : end])) {
		return 0, false
	}
	return end + 2, true
}

func isASCIILetterRune(char rune) bool {
	return (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z')
}

// isPosixClassName lists the posix names minimatch's parser recognises. It is
// a superset of the ones posixClassMatches answers, because a recognised name
// still has to be consumed as one class member even when the port has no rule
// for it yet.
func isPosixClassName(name string) bool {
	switch name {
	case "alnum", "alpha", "ascii", "blank", "cntrl", "digit", "graph",
		"lower", "print", "punct", "space", "upper", "word", "xdigit":
		return true
	}
	return false
}

// posixClassMatches tests one resolved class name against char, following
// @isaacs/nonrecursive-glob-match parse-class.js: the classes are Unicode
// property sets, not ASCII ranges. Case folding already happened in the
// caller, so upper/lower answer like alpha there, as minimatch's nocase does.
func posixClassMatches(expr []rune, char rune, nocase bool) bool {
	switch string(expr[2 : len(expr)-2]) {
	case "alpha":
		// \p{L}\p{Nl}: a Roman numeral is a letter here.
		return unicode.IsLetter(char) || unicode.Is(unicode.Nl, char)
	case "upper", "lower":
		// \p{Lu} and \p{Ll}. minimatch compiles nocase into a
		// case-insensitive RegExp, so only then does either class accept the
		// other case; an uncased letter (Han, a digit) matches neither.
		// The class is compiled case-insensitively, so a character belongs when
		// either it or its simple fold has the class's case. That keeps U+0131
		// (dotless i, folds to itself) out of upper and U+0130 (folds onto i)
		// out of lower, which `iu` also does; a Han character or a digit is in
		// neither class either way.
		wantsUpper := string(expr[2:len(expr)-2]) == "upper"
		hasCase := func(candidate rune) bool {
			if wantsUpper {
				return unicode.Is(unicode.Lu, candidate)
			}
			return unicode.Is(unicode.Ll, candidate)
		}
		// Under `iu` a class matches when the character has the class's case in
		// EITHER direction, so `a` is in `\p{Lu}`; the exception is a character
		// whose fold is not the other case, so U+0131 (folds to itself, though it
		// uppercases to I) is in neither class.
		if hasCase(char) {
			return true
		}
		if !nocase {
			return false
		}
		// The caller already folded char to lower case, so test the uppercase
		// form for the upper class and the fold for the lower one, skipping a
		// pair that is not a real case pair (U+0131 upper is I, but its fold is
		// itself, so `iu` keeps it out of \p{Lu}).
		var other rune
		if wantsUpper {
			upper := unicode.ToUpper(char)
			if toLowerRune(upper) != char {
				return false
			}
			other = upper
		} else {
			other = toLowerRune(char)
		}
		return other != char && hasCase(other)
	case "alnum":
		return unicode.IsLetter(char) || unicode.Is(unicode.Nl, char) || unicode.IsDigit(char)
	case "word":
		// \p{L}\p{Nl}\p{Nd}\p{Pc}: alnum plus connector punctuation, so `_`
		// belongs to a word.
		return unicode.IsLetter(char) || unicode.Is(unicode.Nl, char) || unicode.IsDigit(char) || unicode.Is(unicode.Pc, char)
	case "digit":
		return unicode.IsDigit(char)
	case "xdigit":
		return (char >= '0' && char <= '9') || (char >= 'a' && char <= 'f') || (char >= 'A' && char <= 'F')
	case "space":
		// \p{Z}\t\r\n\v\f. unicode.IsSpace also includes U+0085, which is
		// Cc and not in minimatch's class.
		return unicode.Is(unicode.Z, char) || char == '\t' || char == '\r' ||
			char == '\n' || char == '\v' || char == '\f'
	case "blank":
		return unicode.Is(unicode.Zs, char) || char == '\t'
	case "cntrl":
		return unicode.Is(unicode.Cc, char)
	case "punct":
		return unicode.IsPunct(char) || unicode.IsSymbol(char)
	case "print":
		// [^\p{C}]: unassigned code points are in C (Cn) too.
		return !unicode.Is(unicode.C, char)
	case "graph":
		// [^\p{Z}\p{C}].
		return !unicode.Is(unicode.Z, char) && !unicode.Is(unicode.C, char)
	case "ascii":
		return char >= 0 && char <= 0x7f
	}
	return false
}
