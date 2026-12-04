package markdown

import (
	"golang.org/x/text/width"
	"strings"
	"unicode/utf8"
)

// This file is the layout layer: the standalone RenderSource/Render entry
// points, the default PlainTerminal, and the width/wrap primitives. The block
// and inline painting lives in render.go, over the Style interface; there is
// one renderer, not a separate layout tree.

// RenderSource lexes src and renders it to styled lines at the given width,
// without padding: each line is wrapped but not padded to the full width. The
// component wrapper applies margins and padding.
func RenderSource(src string, width int, style Style) []string {
	return Render(Lex(src), width, style)
}

// Render lays out blocks as styled lines no wider than width.
func Render(blocks []*Block, width int, style Style) []string {
	width = max(width, 1)
	renderer := NewRenderer(Options{Style: style, Terminal: PlainTerminal{}, LatexEnabled: true})
	var lines []string
	for i, b := range blocks {
		var next *Block
		if i+1 < len(blocks) {
			next = blocks[i+1]
		}
		for _, line := range renderer.RenderBlock(b, width, next) {
			lines = append(lines, renderer.term.Wrap(line, width)...)
		}
	}
	return lines
}

// PlainTerminal is the default Terminal: the package's own wrap, width,
// background and OSC 8 helpers, so the standalone renderer needs no terminal
// library. The TUI injects its own terminal primitives instead.
type PlainTerminal struct{}

func (PlainTerminal) Wrap(text string, width int) []string { return wrapStyled(text, width) }

func (PlainTerminal) VisibleWidth(text string) int { return visibleWidth(text) }

func (PlainTerminal) ApplyBackground(line string, width int, bg func(text string) string) string {
	return bg(line + repeatSpacesM(max(0, width-visibleWidth(line))))
}

func (PlainTerminal) IsImageLine(string) bool { return false }

func (PlainTerminal) Hyperlink(text string, url string) string {
	return "\x1b]8;;" + url + "\x1b\\" + text + "\x1b]8;;\x1b\\"
}

// wrapStyled wraps a styled string to width. Each word is a self-contained
// styled run (its active SGR codes are re-applied and reset within the run), so
// a break never leaves an unbalanced escape.
func wrapStyled(s string, width int) []string {
	width = max(width, 1)
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		out = append(out, wrapStyledLine(line, width)...)
	}
	return out
}

type styledToken struct {
	s     string
	w     int
	space bool
}

// tokenizeStyled splits a styled line into words and single spaces, making each
// word a self-contained styled run.
func tokenizeStyled(line string) []styledToken {
	var tokens []styledToken
	active := ""
	wordPrefix := ""
	inWord := false
	var cur strings.Builder

	flush := func() {
		if cur.Len() == 0 {
			return
		}
		body := cur.String()
		text := wordPrefix + body
		// Close the run only when it is still open. A style that the source
		// already reset inside the word would otherwise get a second, redundant
		// reset and make the escape count odd.
		if active != "" {
			text += "\x1b[0m"
		}
		tokens = append(tokens, styledToken{s: text, w: visibleWidth(body)})
		cur.Reset()
		inWord = false
		wordPrefix = ""
	}

	for i := 0; i < len(line); {
		if line[i] == '\x1b' {
			code, n := extractANSI(line[i:])
			active = mergeSGR(active, code)
			if inWord {
				cur.WriteString(code)
			}
			i += n
			continue
		}
		r, size := utf8.DecodeRuneInString(line[i:])
		if r == ' ' {
			flush()
			tokens = append(tokens, styledToken{s: " ", w: 1, space: true})
			i += size
			continue
		}
		if isCJKBreakRune(r) {
			// D832: utils.ts splitIntoTokensWithAnsi flushes each CJK grapheme as
			// its OWN token (`if (!ascii && !segmentIsSpace && cjkBreakRegex.test(segment))`),
			// so CJK packs per character while an ASCII word stays whole:
			// "う 漢字" at width 5 is ["う 漢", "字"], and "イ、cあ" at width 4 is
			// ["イ、", "cあ"]. Keeping the run inside the word broke both.
			flush()
			prefix := active
			cur.WriteRune(r)
			wordPrefix = prefix
			inWord = true
			flush()
			i += size
			continue
		}
		if !inWord {
			inWord = true
			wordPrefix = active
		}
		cur.WriteRune(r)
		i += size
	}
	flush()
	return tokens
}

func wrapStyledLine(line string, width int) []string {
	if !strings.Contains(line, "\x1b") {
		return wrapPlain(line, width)
	}
	if visibleWidth(line) <= width {
		return []string{line}
	}
	tokens := tokenizeStyled(line)
	var out []string
	var cur strings.Builder
	col := 0
	flush := func() {
		out = append(out, strings.TrimRight(cur.String(), " "))
		cur.Reset()
		col = 0
	}
	for _, tok := range tokens {
		if !tok.space && col > 0 && col+tok.w > width {
			flush()
		}
		if tok.space && col == 0 {
			continue
		}
		// A token wider than the whole width has to break character by
		// character, as tui's wrapSingleLine does with breakLongWord; otherwise
		// it overflows every line it lands on.
		if !tok.space && tok.w > width {
			for _, part := range breakStyledToken(tok.s, width) {
				if col > 0 && col+visibleWidth(part) > width {
					flush()
				}
				cur.WriteString(part)
				col += visibleWidth(part)
			}
			continue
		}
		cur.WriteString(tok.s)
		col += tok.w
	}
	flush()
	return out
}

// wrapPlain wraps an escape-free line, returning substrings of the input so the
// common case allocates only the result slice. It packs tokens the way
// utils.ts wrapSingleLine does: a CJK grapheme is its own token, a run of spaces
// is one whitespace token, and everything else groups into words (D832).
func wrapPlain(line string, width int) []string {
	// wrapSingleLine returns the line untouched when it already fits, so a
	// trailing space survives on a line that does not wrap.
	if visibleWidth(line) <= width {
		return []string{line}
	}
	var out []string
	// flush emits line[lineStart:end] with trailing spaces dropped.
	flush := func(start, end int) {
		for end > start && line[end-1] == ' ' {
			end--
		}
		out = append(out, line[start:end])
	}
	lineStart := 0
	col := 0
	flushCurrent := func(end int) {
		flush(lineStart, end)
		lineStart = end
		col = 0
	}
	for i := 0; i < len(line); {
		r, size := utf8.DecodeRuneInString(line[i:])
		// One token: a space run, a single CJK grapheme, or a run of other runes.
		tokenEnd := i + size
		space := r == ' '
		if space {
			for tokenEnd < len(line) && line[tokenEnd] == ' ' {
				tokenEnd++
			}
		} else if !isCJKBreakRune(r) {
			for tokenEnd < len(line) {
				next, nextSize := utf8.DecodeRuneInString(line[tokenEnd:])
				if next == ' ' || isCJKBreakRune(next) {
					break
				}
				tokenEnd += nextSize
			}
		}
		tokenWidth := visibleWidth(line[i:tokenEnd])
		if tokenWidth > width && !space {
			// wrapSingleLine flushes the current line before breakLongWord, so an
			// over-wide token always starts on a fresh line.
			if col > 0 {
				flushCurrent(i)
			}
			for j := i; j < tokenEnd; {
				rr, ss := utf8.DecodeRuneInString(line[j:])
				rw := runeWidth(rr)
				// breakLongWord pushes the line it is about to leave even when
				// that line is still empty, so a grapheme wider than the column
				// is preceded by a blank line in the reference's output too.
				if col+rw > width {
					flushCurrent(j)
				}
				col += rw
				j += ss
			}
			i = tokenEnd
			continue
		}
		if col+tokenWidth > width && col > 0 {
			flushCurrent(i)
			if space {
				// A wrap drops the whitespace that caused it.
				lineStart = tokenEnd
				i = tokenEnd
				continue
			}
		}
		col += tokenWidth
		i = tokenEnd
	}
	// wrapSingleLine never pushes an empty final line.
	if lineStart < len(line) || len(out) == 0 {
		flush(lineStart, len(line))
	}
	return out
}

// isCJKBreakRune mirrors utils.ts cjkBreakRegex, which tests a grapheme against
// Script_Extensions for Han, Hiragana, Katakana, Hangul and Bopomofo. That set
// includes CJK punctuation such as U+3001, whose script extension is Bopomofo.
func isCJKBreakRune(r rune) bool {
	return isCJKScriptRune(r) || isCJKPunctuationScriptRune(r)
}

// extractANSI returns the ANSI escape sequence at the start of s and its length.
func extractANSI(s string) (string, int) {
	if len(s) < 2 || s[0] != '\x1b' {
		return s[:1], 1
	}
	switch s[1] {
	case '[':
		for i := 2; i < len(s); i++ {
			if s[i] >= 0x40 && s[i] <= 0x7e {
				return s[:i+1], i + 1
			}
		}
		return s, len(s)
	case ']':
		for i := 2; i < len(s); i++ {
			if s[i] == 0x07 {
				return s[:i+1], i + 1
			}
			if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '\\' {
				return s[:i+2], i + 2
			}
		}
		return s, len(s)
	default:
		return s[:2], 2
	}
}

// mergeSGR updates the active SGR prefix with a new escape sequence.
func mergeSGR(active, code string) string {
	if !strings.HasPrefix(code, "\x1b[") || !strings.HasSuffix(code, "m") {
		return active
	}
	body := code[2 : len(code)-1]
	if body == "" || body == "0" {
		return ""
	}
	return active + code
}

// visibleWidth is the display width of a styled line.
func visibleWidth(s string) int {
	width := 0
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			_, n := extractANSI(s[i:])
			i += n
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		width += runeWidth(r)
		i += size
	}
	return width
}

// runeWidth reports a rune's terminal cell width. It is x/text/width, the table
// tui/width.go already uses for the transcript: a compact hand-written range list
// called U+2705 (white heavy check mark), U+2B50 (white medium star), U+231A (watch)
// and 8865 other East Asian Wide/Fullwidth code points NARROW, so a line of them
// wrapped at 20 cells actually occupied 40 and overflowed the row.
func runeWidth(r rune) int {
	if width.LookupRune(r).Kind() == width.EastAsianWide || width.LookupRune(r).Kind() == width.EastAsianFullwidth {
		return 2
	}
	if isMarkdownZeroWidth(r) {
		return 0
	}
	return 1
}

// isMarkdownZeroWidth covers the zero-width forms the layout must not count: control
// bytes, combining marks and variation selectors, all of which occupy no cell.
func isMarkdownZeroWidth(r rune) bool {
	switch {
	case r == 0 || r < 0x20:
		return true
	case r >= 0x0300 && r <= 0x036f:
		return true
	case r >= 0x1ab0 && r <= 0x1aff:
		return true
	case r >= 0x20d0 && r <= 0x20ff:
		return true
	case r >= 0xfe00 && r <= 0xfe0f:
		return true
	}
	return false
}

// breakStyledToken splits a self-contained styled token (prefix, body, reset)
// into parts no wider than width, re-applying the prefix and a reset around each
// part so no line leaves a colour active. Escapes inside the body are dropped:
// the token's prefix already carries the state they produce, and tokenizeStyled
// appends its own reset.
func breakStyledToken(token string, width int) []string {
	var prefix strings.Builder
	i := 0
	for i < len(token) && token[i] == 0x1b {
		_, n := extractANSI(token[i:])
		prefix.WriteString(token[i : i+n])
		i += n
	}
	var parts []string
	var cur strings.Builder
	col := 0
	for j := i; j < len(token); {
		if token[j] == 0x1b {
			_, n := extractANSI(token[j:])
			j += n
			continue
		}
		r, size := utf8.DecodeRuneInString(token[j:])
		w := runeWidth(r)
		if col > 0 && col+w > width {
			parts = append(parts, prefix.String()+cur.String()+"\x1b[0m")
			cur.Reset()
			col = 0
		}
		cur.WriteString(token[j : j+size])
		col += w
		j += size
	}
	if cur.Len() > 0 {
		parts = append(parts, prefix.String()+cur.String()+"\x1b[0m")
	}
	return parts
}
