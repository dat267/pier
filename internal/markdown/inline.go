package markdown

import (
	"strings"
	"unicode/utf8"
)

// ParseInlines resolves the inline content of every block in the tree. The
// reference lexer keeps its inline flags for the whole document, so `<a `
// regions and link labels span blocks the same way.
func ParseInlines(blocks []*Block) {
	state := &inlineState{}
	parseInlines(blocks, state)
}

func parseInlines(blocks []*Block, state *inlineState) {
	for _, b := range blocks {
		parseBlockInlines(b, state)
	}
}

func parseBlockInlines(b *Block, state *inlineState) {
	switch b.Kind {
	case BlockHeading, BlockParagraph:
		b.Inlines = parseInline(b.Text, state)
	case BlockListItem:
		for _, child := range b.Blocks {
			parseBlockInlines(child, state)
		}
	case BlockTable:
		b.headerInlines = make([][]Inline, len(b.Header))
		for i, cell := range b.Header {
			b.headerInlines[i] = parseInline(cell, state)
		}
		b.rowInlines = make([][][]Inline, len(b.Rows))
		for r, row := range b.Rows {
			b.rowInlines[r] = make([][]Inline, len(row))
			for c, cell := range row {
				b.rowInlines[r][c] = parseInline(cell, state)
			}
		}
	case BlockQuote, BlockList:
		parseInlines(b.Blocks, state)
	}
}

// ParseInline parses a single inline source into inline elements.
func ParseInline(src string) []Inline {
	return parseInline(src, &inlineState{})
}

func parseInline(src string, state *inlineState) []Inline {
	if src == "" {
		return nil
	}
	// Fast path: plain text with no inline markup is a single text run that can
	// share the source. This is the dominant shape (prose) and skips the text
	// builder entirely.
	if !hasInlineMarkup(src) {
		return []Inline{{Kind: InlineText, Text: src}}
	}
	maskSrc := src
	if len(state.links) > 0 && strings.Contains(src, "[") {
		// inlineTokens masks reference links before the other spans.
		maskSrc = maskRefLinks(src, state.links)
	}
	masked := maskEmphasisSource(maskSrc)
	var out []Inline
	var text strings.Builder
	var prevText rune
	hasPrevText := false
	flush := func() {
		hasPrevText = false
		if text.Len() > 0 {
			out = append(out, Inline{Kind: InlineText, Text: text.String()})
			text.Reset()
		}
	}

	// Bare autolinks need Marked's ordering: the url tokenizer runs only after
	// every earlier tokenizer declined. Email matches are cached per local-part
	// run so a long word costs one scan, not one per byte.
	emailRunStart, emailRunEnd := 0, 0
	emailRunOK := false
	emailStart := func(i int) bool {
		if i >= emailRunStart && i < emailRunEnd {
			return emailRunOK
		}
		emailRunStart, emailRunEnd, emailRunOK = i, i, false
		if !isEmailLocalChar(src[i]) {
			return false
		}
		end := i
		for end < len(src) && isEmailLocalChar(src[end]) {
			end++
		}
		emailRunEnd = end
		if end < len(src) && src[end] == '@' {
			_, emailRunOK = matchBareEmail(src, i)
		}
		return emailRunOK
	}
	tryAutolink := func(i int) (int, Inline, bool) {
		if state.inLink || i >= len(src) || !canStartBareAutolink(src[i]) {
			return 0, Inline{}, false
		}
		text, dest, length, ok := matchAutolinkPrefixForm(src, i)
		if !ok {
			if !emailStart(i) {
				return 0, Inline{}, false
			}
			end, matched := matchBareEmail(src, i)
			if !matched {
				return 0, Inline{}, false
			}
			text = src[i:end]
			dest = "mailto:" + text
			length = len(text)
		}
		// A bare autolink stops at CJK punctuation; the prefix is re-tokenized
		// exactly like upstream's super.url(prefix) (pi v1.5.0 markdown.ts).
		if cut := cjkAutolinkCut(text); cut >= 0 {
			if cut == 0 {
				return 0, Inline{}, false
			}
			truncated := text[:cut]
			if reText, reDest, reLength, ok := matchAutolinkPrefixForm(truncated, 0); ok {
				text, dest, length = reText, reDest, reLength
			} else if end, matched := matchBareEmail(truncated, 0); matched {
				text = truncated[:end]
				dest = "mailto:" + text
				length = end
			} else {
				return 0, Inline{}, false
			}
		}
		return i + length, Inline{Kind: InlineLink, Text: text, Dest: dest, Children: []Inline{{Kind: InlineText, Text: text}}}, true
	}

	// A link needs "](" after its opener and a later ")" to close the target.
	// Rejecting candidates without one keeps a long run of unmatched `[` linear
	// instead of rescanning the tail for every character (M23). The witness is
	// the last "](" before the last ")": a stray "](" after a link's target
	// must not reject it (`[t](u)](`).
	linkOpen, scannedLinks := -1, false
	linkCandidate := func(i int) bool {
		if !scannedLinks {
			scannedLinks = true
			if linkClose := strings.LastIndexByte(src, ')'); linkClose >= 0 {
				linkOpen = strings.LastIndex(src[:linkClose], "](")
			}
		}
		return linkOpen >= i+1
	}

	i := 0
	for i < len(src) {
		if text.Len() > 0 {
			value := text.String()
			// Marked updates prevChar only for text not ending in `_`.
			if value[len(value)-1] != '_' {
				prevText, _ = utf8.DecodeLastRuneInString(value)
				hasPrevText = true
			}
		}
		c := src[i]
		switch c {
		case '\\':
			if i+1 < len(src) {
				if src[i+1] == '\n' && !onlyWhitespaceFrom(src, i+2) {
					flush()
					out = append(out, Inline{Kind: InlineHardBreak})
					i += 2
					continue
				}
				if src[i+1] == '(' || src[i+1] == '[' {
					closing := `\)`
					if src[i+1] == '[' {
						closing = `\]`
					}
					if closeAt := findInlineLatexClosing(src, i+2, closing); closeAt >= 0 {
						inner := src[i+2 : closeAt]
						if inner != "" && !strings.Contains(inner, "\n") {
							flush()
							out = append(out, Inline{Kind: InlineLatex, Raw: src[i : closeAt+2], Text: inner})
							i = closeAt + 2
							continue
						}
					} else {
						// An open backslash-delimited math span remains pending.
						flush()
						out = append(out, Inline{Kind: InlineLatex, Raw: src[i:], Text: src[i+2:], Pending: true})
						i = len(src)
						continue
					}
				}
				if isASCIIPunct(src[i+1]) {
					flush()
					out = append(out, Inline{Kind: InlineEscape, Raw: src[i : i+2], Text: src[i+1 : i+2]})
					i += 2
					continue
				}
			}
			text.WriteByte(c)
			i++
		case '\n':
			hard := false
			content := text.String()
			trimmed := strings.TrimRight(content, " ")
			if len(content)-len(trimmed) >= 2 && !onlyWhitespaceFrom(src, i+1) {
				hard = true
				text.Reset()
				text.WriteString(trimmed)
			}
			if hard {
				flush()
				out = append(out, Inline{Kind: InlineHardBreak})
			} else {
				text.WriteByte('\n')
			}
			i++
		case '`':
			j := i
			for j < len(src) && src[j] == '`' {
				j++
			}
			run := j - i
			closeAt := findBacktickRun(src, j, run)
			if closeAt >= 0 {
				flush()
				out = append(out, Inline{Kind: InlineCode, Text: normalizeCodeSpan(src[j:closeAt])})
				i = closeAt + run
				continue
			}
			text.WriteString(src[i:j])
			i = j
		case '*', '_':
			consumed, inline, ok := parseEmStrong(src, masked, i, c, prevText, hasPrevText, state)
			if ok {
				flush()
				out = append(out, inline)
				i = consumed
				continue
			}
			// Marked falls through to its url tokenizer after emStrong fails, so
			// `_@e.f` is an email while `_@e.f_` stays emphasis.
			if consumed, inline, ok := tryAutolink(i); ok {
				flush()
				out = append(out, inline)
				i = consumed
				continue
			}
			// Marked retries inside an unmatched run after emitting one marker
			// as text, so `：__1_` can still contain a one-marker opener.
			text.WriteByte(c)
			i++
		case '~':
			if end, inner, ok := strictStrikethrough(src, i); ok {
				flush()
				out = append(out, Inline{Kind: InlineStrikethrough, Text: inner, Children: parseInline(inner, state)})
				i = end
				continue
			}
			end := i + 1
			for end < len(src) && src[end] == '~' {
				end++
			}
			text.WriteString(src[i:end])
			i = end
		case '!':
			if i+1 < len(src) && src[i+1] == '[' && linkCandidate(i+1) {
				if inline, consumed, ok := parseLink(src, i, true, state); ok {
					flush()
					out = append(out, inline)
					i = consumed
					continue
				}
			}
			if i+1 < len(src) && src[i+1] == '[' && len(state.links) > 0 {
				if inline, consumed, ok := parseRefLink(src, i, true, state); ok {
					flush()
					out = append(out, inline)
					i = consumed
					continue
				}
			}
			text.WriteByte(c)
			i++
		case '[':
			if linkCandidate(i) {
				if inline, consumed, ok := parseLink(src, i, false, state); ok {
					flush()
					out = append(out, inline)
					i = consumed
					continue
				}
			}
			// Tokenizer.reflink runs after Tokenizer.link (marked 18.0.11).
			if len(state.links) > 0 {
				if inline, consumed, ok := parseRefLink(src, i, false, state); ok {
					flush()
					out = append(out, inline)
					i = consumed
					continue
				}
			}
			text.WriteByte(c)
			i++
		case '<':
			if inline, consumed, ok := parseAngle(src, i); ok {
				flush()
				out = append(out, inline)
				i = consumed
				continue
			}
			if tag, consumed, ok := parseInlineHTML(src, i); ok {
				flush()
				out = append(out, Inline{Kind: InlineHTML, Text: tag})
				// Marked tracks an open `<a ` region so bare URLs inside it stay
				// text; `</a>` closes it and an explicit link resets it.
				if !state.inLink && hasFoldPrefix(tag, "<a ") {
					state.inLink = true
				} else if state.inLink && hasFoldPrefix(tag, "</a>") {
					state.inLink = false
				}
				i = consumed
				continue
			}
			text.WriteByte(c)
			i++
		case '$':
			opening, closing := 1, "$"
			canOpen := true
			if i+1 < len(src) {
				if src[i+1] == '$' {
					opening, closing = 2, "$$"
				} else {
					next, _ := utf8.DecodeRuneInString(src[i+1:])
					canOpen = !isWhitespaceRune(next)
				}
			}
			if canOpen {
				if closeAt := findInlineLatexClosing(src, i+opening, closing); closeAt >= 0 {
					inner, after := src[i+opening:closeAt], src[closeAt+opening:]
					if inner != "" && !strings.Contains(inner, "\n") && (opening == 2 || !rejectInlineDollar(inner, after)) {
						flush()
						out = append(out, Inline{Kind: InlineLatex, Raw: src[i : closeAt+opening], Text: inner})
						i = closeAt + opening
						continue
					}
				} else if pending := src[i+opening:]; !startsWithDigit(pending) && !strings.Contains(pending, "\n") &&
					looksLikePendingDollarMath(pending) {
					// A closed dollar formula cannot span lines, and "$" before a digit
					// is usually currency: neither is a formula still streaming, so the
					// rest of the paragraph stays Markdown (markdown.ts, pi v1.6.1, #12389).
					flush()
					out = append(out, Inline{Kind: InlineLatex, Raw: src[i:], Text: src[i+opening:], Pending: true})
					i = len(src)
					continue
				}
			}
			text.WriteByte(c)
			i++
		default:
			if consumed, inline, ok := tryAutolink(i); ok {
				flush()
				out = append(out, inline)
				i = consumed
				continue
			}
			text.WriteByte(c)
			i++
		}
	}
	flush()
	return out
}

// hasInlineMarkup reports whether src contains any byte the inline parser
// treats specially (the fast-path test). A newline is only special when it is a
// hard break (preceded by a space or a backslash); a soft break stays literal.
func hasInlineMarkup(src string) bool {
	for i := range len(src) {
		switch src[i] {
		case '\\', '`', '*', '_', '~', '!', '[', '<', '$':
			return true
		case '\n':
			if i > 0 && (src[i-1] == ' ' || src[i-1] == '\\') {
				return true
			}
		}
	}
	return containsBareAutolink(src)
}

// hasFoldPrefix reports an ASCII case-insensitive prefix match.
func hasFoldPrefix(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	return strings.EqualFold(s[:len(prefix)], prefix)
}

// findInlineLatexClosing follows markdown.ts findClosingDelimiter: a closing
// delimiter preceded by an odd number of backslashes is escaped.
func findInlineLatexClosing(src string, start int, closing string) int {
	for start < len(src) {
		relative := strings.Index(src[start:], closing)
		if relative < 0 {
			return -1
		}
		index := start + relative
		backslashes := 0
		for previous := index - 1; previous >= 0 && src[previous] == '\\'; previous-- {
			backslashes++
		}
		if backslashes%2 == 0 {
			return index
		}
		start = index + len(closing)
	}
	return -1
}

// rejectInlineDollar mirrors upstream's closed-`$` validity checks
// (packages/tui/src/components/markdown.ts tokenizeInlineLatex): a `$…$` span
// is not math when its inner text ends with whitespace, the character after the
// closing `$` is a digit, the inner text is an identifier followed by a word
// (the currency/constant heuristic), or the inner text contains a backtick. It
// keeps ordinary prose with prices from being detected as math.
func rejectInlineDollar(inner, after string) bool {
	if inner == "" {
		return true
	}
	if last, _ := utf8.DecodeLastRuneInString(inner); isWhitespaceRune(last) {
		return true
	}
	if strings.Contains(inner, "`") {
		return true
	}
	if after != "" && after[0] >= '0' && after[0] <= '9' {
		return true
	}
	return looksLikeDollarIdentifier(inner) && startsWithWord(after)
}

// looksLikeDollarIdentifier matches upstream's identifier/currency heuristic,
// an uppercase constant such as `X`, `FOO_BAR` or `X+`.
func looksLikeDollarIdentifier(s string) bool {
	if s == "" || (s[0] != '_' && (s[0] < 'A' || s[0] > 'Z')) {
		return false
	}
	i := 0
	for i < len(s) && (s[i] == '_' || (s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= '0' && s[i] <= '9')) {
		i++
	}
	if i == len(s) {
		return true
	}
	// The non-Unicode JS regex permits one UTF-16 code unit as its suffix.
	suffix, size := utf8.DecodeRuneInString(s[i:])
	if i+size != len(s) || suffix > '\uffff' {
		return false
	}
	if suffix < utf8.RuneSelf && (isAlnum(byte(suffix)) || suffix == '_') {
		return false
	}
	return !isWhitespaceRune(suffix)
}

// startsWithDigit matches upstream's /^\d/.
func startsWithDigit(s string) bool {
	return s != "" && s[0] >= '0' && s[0] <= '9'
}

// startsWithWord matches upstream's /^[A-Za-z_]/.
func startsWithWord(s string) bool {
	if s == "" {
		return false
	}
	return s[0] == '_' || isASCIILetter(s[0])
}

// looksLikePendingDollarMath reports whether an unterminated `$…` tail looks
// like math (upstream's looksLikePendingDollarMath in
// packages/tui/src/components/markdown.ts): a backslash command or one of the
// operator symbols. It decides whether a streamed `$` becomes a pending LaTeX
// span instead of literal text.
func looksLikePendingDollarMath(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if i+1 < len(s) && isASCIILetter(s[i+1]) {
				return true
			}
		case '_', '^', '=', '+', '*', '/', '<', '>', '(', ')', '[', ']', '|', '-':
			return true
		default:
			if s[i] < utf8.RuneSelf {
				continue
			}
			r, size := utf8.DecodeRuneInString(s[i:])
			i += size - 1
			switch r {
			case '±', '≤', '≥', '≠', '≈', '∈', '→', '⇒', '∞', '∫', '∑', '√':
				return true
			}
		}
	}
	return false
}

func normalizeCodeSpan(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) >= 2 && s[0] == ' ' && s[len(s)-1] == ' ' && strings.Trim(s, " ") != "" {
		s = s[1 : len(s)-1]
	}
	return s
}

// findBacktickRun finds the next run of exactly want backticks at or after
// from, the closer of a code span opened by a run of that length.
func findBacktickRun(src string, from int, want int) int {
	for i := from; i < len(src); {
		if src[i] != '`' {
			i++
			continue
		}
		j := i
		for j < len(src) && src[j] == '`' {
			j++
		}
		if j-i == want {
			return i
		}
		i = j
	}
	return -1
}

// strictStrikethrough matches upstream's StrictStrikethroughTokenizer
// (/^(~~)(?=[^\s~])((?:\\.|[^\\])*?(?:\\.|[^\s~\\]))\1(?=[^~]|$)/): the opener
// must be followed by a non-space, non-tilde character, the content must end
// with one, and the closer must not be followed by another tilde.
func strictStrikethrough(src string, i int) (int, string, bool) {
	const marker = "~~"
	if !strings.HasPrefix(src[i:], marker) {
		return 0, "", false
	}
	start := i + len(marker)
	if start >= len(src) {
		return 0, "", false
	}
	first, _ := utf8.DecodeRuneInString(src[start:])
	if isDelimiterWhitespace(first) || first == '~' {
		return 0, "", false
	}
	lastCanEnd := false
	for position := start; position < len(src); {
		if lastCanEnd && strings.HasPrefix(src[position:], marker) && (position+2 == len(src) || src[position+2] != '~') {
			return position + 2, src[start:position], true
		}
		if src[position] == '\\' {
			if position+1 >= len(src) {
				break
			}
			escaped, size := utf8.DecodeRuneInString(src[position+1:])
			// The reference's \\. atom uses JS dot without the s flag.
			if escaped == '\n' || escaped == '\r' || escaped == '\u2028' || escaped == '\u2029' {
				break
			}
			position += 1 + size
			lastCanEnd = true
		} else {
			current, size := utf8.DecodeRuneInString(src[position:])
			lastCanEnd = !isDelimiterWhitespace(current) && current != '~'
			position += size
		}
	}
	return 0, "", false
}

// parseLink parses `[text](dest "title")` (or the image form when image is
// true, with `[` at i or `![` at i).
func parseLink(src string, i int, image bool, state *inlineState) (Inline, int, bool) {
	open := i
	if image {
		open = i + 1
	}
	if open >= len(src) || src[open] != '[' {
		return Inline{}, 0, false
	}
	depth := 0
	end := -1
	for j := open; j < len(src); j++ {
		switch src[j] {
		case '\\':
			j++
		case '`':
			// marked's link label regex skips a backtick run through the next
			// backtick run whatever its length (the label pattern has no
			// backreference), so a `]` inside them does not close the label.
			// Two or more backticks directly before a closing `](` are a label
			// atom themselves, and an unmatched single backtick cannot be
			// skipped at all, so the link does not form.
			run := 1
			for j+run < len(src) && src[j+run] == '`' {
				run++
			}
			if run >= 2 && j+run+1 < len(src) && src[j+run] == ']' && src[j+run+1] == '(' {
				j += run - 1
				continue
			}
			closeStart := -1
			for k := j + run; k < len(src); k++ {
				if src[k] == '`' {
					closeStart = k
					break
				}
			}
			if closeStart >= 0 {
				closeEnd := closeStart
				for closeEnd < len(src) && src[closeEnd] == '`' {
					closeEnd++
				}
				j = closeEnd - 1
				continue
			}
			if run >= 2 && j+run < len(src) && src[j+run] == ']' {
				j += run - 1
				continue
			}
			return Inline{}, 0, false
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				end = j
			}
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 || end+1 >= len(src) || src[end+1] != '(' {
		return Inline{}, 0, false
	}
	closeAt := findLinkTargetClosing(src, end+2)
	if closeAt < 0 {
		return Inline{}, 0, false
	}
	target := jsTrim(src[end+2 : closeAt])
	dest, title, ok := splitLinkTarget(target)
	if !ok {
		return Inline{}, 0, false
	}
	label := strings.ReplaceAll(strings.ReplaceAll(src[open+1:end], `\[`, "["), `\]`, "]")
	kind := InlineLink
	if image {
		kind = InlineImage
	}
	previous := state.linkEmitted
	state.linkEmitted = false
	state.inLink = true
	children := parseInline(label, state)
	nested := state.linkEmitted
	state.linkEmitted = previous
	// The reference's outputLink leaves inLink false even when it was set by an
	// enclosing `<a ` region.
	state.inLink = false
	if !image {
		if nested {
			return Inline{}, 0, false
		}
		state.linkEmitted = true
	}
	return Inline{Kind: kind, Text: label, Children: children, Dest: dest, Title: title}, closeAt + 1, true
}

// findLinkTargetClosing skips nested URL parentheses and angle/quoted spans.
func findLinkTargetClosing(src string, start int) int {
	depth := 0
	sawHref := false
	var closing byte
	for i := start; i < len(src); i++ {
		c := src[i]
		if closing != 0 && closing != '>' {
			if c == '\\' {
				if i+1 < len(src) && src[i+1] == closing {
					i++
				}
				continue
			}
			if c == closing {
				closing = 0
			}
			continue
		}
		if c == '\\' {
			sawHref = true
			i++
			continue
		}
		if closing == '>' {
			if c == '>' {
				closing = 0
			}
			continue
		}
		if c != '(' {
			r, _ := utf8.DecodeRuneInString(src[i:])
			if !isWhitespaceRune(r) {
				sawHref = true
			}
		}
		switch c {
		case '<':
			closing = '>'
			sawHref = true
		case '\'', '"':
			previous, _ := utf8.DecodeLastRuneInString(src[start:i])
			if depth == 0 && isWhitespaceRune(previous) {
				closing = c
			}
		case '(':
			if depth == 0 && sawHref && i > start && (src[i-1] == ' ' || src[i-1] == '\t' || src[i-1] == '\n') {
				closing = ')'
			} else {
				depth++
				sawHref = true
			}
		case ')':
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return -1
}

// splitLinkTarget parses the part of an inline link between the parentheses
// the way marked 18.0.11's `link` rule does
// (`^\(\s*(href)(?:(?:[ \t]+(?:\n[ \t]*)?|\n[ \t]*)(title))?\s*\)`), and reports
// false when the text is not a link at all: pier used to split on the first
// space and trim quotes, which turned `[t](u v)` into a link with the title
// `v` and silently dropped ` v` from the rendered message.
//
// A destination is an angle span `<...>` (no newline, `<` or `>` inside) or a
// run of bytes above U+0020 (no ASCII space, tab, newline or control), and
// may be empty. An optional title follows whitespace in one of three forms:
// double quoted, single quoted, or parenthesized. Escaped punctuation in
// either is unescaped, as marked's `anyPunctuation` replacement does.
func splitLinkTarget(target string) (dest, title string, ok bool) {
	rest := target
	if dest, rest, ok = angleLinkDestination(rest); !ok {
		end := 0
		for end < len(rest) && rest[end] > 0x20 {
			end++
		}
		dest, rest = rest[:end], rest[end:]
	}
	// marked strips one angle pair from a matched href whose text still has
	// one, which is how `[](<>)` yields an empty destination.
	if len(dest) >= 2 && dest[0] == '<' && dest[len(dest)-1] == '>' {
		dest = dest[1 : len(dest)-1]
	}
	var separated bool
	rest, separated = skipLinkTitleSeparator(rest)
	if rest != "" {
		// The title group starts with that separator, so an angle destination
		// followed straight by a quote is no link: marked's href backtracks to
		// the bare class, which no longer ends in '>', and Tokenizer.link
		// returns undefined (`[t](<u>"v")` stays text).
		if !separated {
			return "", "", false
		}
		if title, rest, ok = splitLinkTitle(rest); !ok {
			return "", "", false
		}
	}
	if rest = jsTrim(rest); rest != "" {
		return "", "", false
	}
	return unescapePunctuation(dest), unescapePunctuation(title), true
}

// angleLinkDestination reads `<(?:\.|[^\n<>\\])+>` (`\` escapes the next
// byte) and reports false when the source is not that form, so the caller can
// fall back to the bare destination alternative.
func angleLinkDestination(s string) (dest, rest string, ok bool) {
	if len(s) == 0 || s[0] != '<' {
		return "", s, false
	}
	for index := 1; index < len(s); index++ {
		switch s[index] {
		case '\\':
			if index+1 >= len(s) {
				return "", s, false
			}
			escaped, size := utf8.DecodeRuneInString(s[index+1:])
			if escaped == '\n' || escaped == '\r' || escaped == '\u2028' || escaped == '\u2029' {
				return "", s, false
			}
			index += size
		case '\n', '<':
			return "", s, false
		case '>':
			if index == 1 {
				return "", s, false
			}
			return s[1:index], s[index+1:], true
		}
	}
	return "", s, false
}

// skipLinkTitleSeparator consumes marked's `(?:[ \t]+(?:\n[ \t]*)?|\n[ \t]*)`:
// spaces or tabs, then at most one newline with its indentation. It reports
// whether anything was consumed, because a title may not follow without it.
func skipLinkTitleSeparator(s string) (string, bool) {
	index := 0
	for index < len(s) && (s[index] == ' ' || s[index] == '\t') {
		index++
	}
	if index < len(s) && s[index] == '\n' {
		index++
		for index < len(s) && (s[index] == ' ' || s[index] == '\t') {
			index++
		}
	}
	return s[index:], index > 0
}

// splitLinkTitle reads a title in marked's three forms: "x", 'x' or (x).
// A backslash escapes the next byte in every form, so an escaped closing
// delimiter does not end the title.
func splitLinkTitle(s string) (title, rest string, ok bool) {
	closing := s[0]
	if closing != '"' && closing != '\'' && closing != '(' {
		return "", s, false
	}
	if closing == '(' {
		closing = ')'
	}
	for index := 1; index < len(s); {
		if s[index] == '\\' {
			index++
			if index < len(s) && s[index] == closing {
				index++
			}
			continue
		}
		if s[index] == closing {
			return s[1:index], s[index+1:], true
		}
		index++
	}
	return "", s, false
}

// parseAngle parses an autolink `<scheme:...>` or `<user@host>`.
func parseAngle(src string, i int) (Inline, int, bool) {
	match := angleAutolinkPattern.FindStringSubmatch(src[i:])
	if match == nil {
		return Inline{}, 0, false
	}
	body, dest := match[1], match[1]
	if match[2] == "@" {
		dest = "mailto:" + body
	}
	return Inline{Kind: InlineLink, Text: body, Children: []Inline{{Kind: InlineText, Text: body}}, Dest: dest}, i + len(match[0]), true
}

// parseInlineHTML parses an inline HTML tag or comment.
func parseInlineHTML(src string, i int) (string, int, bool) {
	if i+1 >= len(src) {
		return "", 0, false
	}
	c := src[i+1]
	if c != '/' && c != '!' && c != '?' && !isASCIILetter(c) {
		return "", 0, false
	}
	tag := inlineHTMLPattern.FindString(src[i:])
	if tag == "" {
		return "", 0, false
	}
	return tag, i + len(tag), true
}

// onlyWhitespaceFrom reports whether src[from:] is empty or all JavaScript
// whitespace. markdown 18.0.11's br rule ends with `(?!\s*$)`, so a break at
// the end of the input or before a blank line is not a break (D822).
func onlyWhitespaceFrom(src string, from int) bool {
	for _, r := range src[from:] {
		if !isWhitespaceRune(r) {
			return false
		}
	}
	return true
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func isASCIIPunct(c byte) bool {
	return strings.IndexByte("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", c) >= 0
}
