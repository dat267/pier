package markdown

import (
	"slices"
	"strings"
	"testing"
)

// testTerminal drives the parity renderer with the package's own layout
// primitives, so the renderer tests need no terminal library.
type testTerminal struct{}

func (testTerminal) Wrap(text string, width int) []string { return wrapStyled(text, width) }
func (testTerminal) VisibleWidth(text string) int         { return visibleWidth(text) }
func (testTerminal) ApplyBackground(line string, width int, bg func(string) string) string {
	return bg(line)
}
func (testTerminal) IsImageLine(string) bool                  { return false }
func (testTerminal) Hyperlink(text string, url string) string { return text }

func renderBlocksTest(t *testing.T, src string, width int, opts Options) []string {
	t.Helper()
	if opts.Terminal == nil {
		opts.Terminal = testTerminal{}
	}
	renderer := NewRenderer(opts)
	blocks := Lex(src)
	blocks = slices.Clip(blocks)
	var lines []string
	for i, b := range blocks {
		var next *Block
		if i+1 < len(blocks) {
			next = blocks[i+1]
		}
		lines = append(lines, renderer.Finalize(renderer.RenderBlock(b, width, next), width, width, 0)...)
	}
	return lines
}

// TestRendererPendingInlineLatexRendersRaw: an unterminated `$…` that looks like
// math is emitted by the lexer as a pending LaTeX span, and the renderer must
// show its raw source instead of asking the LaTeX renderer (upstream
// markdown.ts marks it pending for exactly this reason).
func TestRendererPendingInlineLatexRendersRaw(t *testing.T) {
	opts := Options{LatexEnabled: true, Latex: func(source string, display bool) (string, bool) {
		return "RENDERED", true
	}}
	got := renderBlocksTest(t, "a $x^2", 40, opts)
	want := []string{"a $x^2" + strings.Repeat(" ", 34)}
	if !slices.Equal(got, want) {
		t.Fatalf("pending latex = %q, want %q", got, want)
	}
}

// TestRendererClosedInlineLatexUsesRenderer is the control: a closed span is
// rendered.
func TestRendererClosedInlineLatexUsesRenderer(t *testing.T) {
	opts := Options{LatexEnabled: true, Latex: func(source string, display bool) (string, bool) {
		return "RENDERED(" + source + ")", true
	}}
	got := renderBlocksTest(t, "a $x^2$ b", 40, opts)
	want := []string{"a RENDERED(x^2) b" + strings.Repeat(" ", 23)}
	if !slices.Equal(got, want) {
		t.Fatalf("closed latex = %q, want %q", got, want)
	}
}

// TestRendererPendingBlockLatexRendersRaw covers the display-math side.
func TestRendererPendingBlockLatexRendersRaw(t *testing.T) {
	opts := Options{LatexEnabled: true, Latex: func(source string, display bool) (string, bool) {
		return "RENDERED", true
	}}
	got := renderBlocksTest(t, "$$\na+b\n", 40, opts)
	want := []string{"$$" + strings.Repeat(" ", 38), "a+b" + strings.Repeat(" ", 37)}
	if !slices.Equal(got, want) {
		t.Fatalf("pending block latex = %q, want %q", got, want)
	}
}

// pi v1.5.2 (b4afdddf) packages/tui/src/utils.ts wrapSingleLine breaks a token
// wider than the width character by character (`breakLongWord`), styled or not.
// This package's styled path only broke before a token, so a styled word longer
// than the width overflowed the line, while the escape-free path (wrapPlain) did
// break it. RenderSource is a public entry point, so the overflow is reachable.
func TestStyledWrapBreaksAWordWiderThanTheWidth(t *testing.T) {
	wantPlain := []string{"abcd", "efgh", "ij"}
	if got := wrapStyled("abcdefghij", 4); !slices.Equal(got, wantPlain) {
		t.Fatalf("wrapStyled(plain, 4) = %q, want %q", got, wantPlain)
	}
	wantStyled := []string{"\x1b[31mabcd\x1b[0m", "\x1b[31mefgh\x1b[0m", "\x1b[31mij\x1b[0m"}
	if got := wrapStyled("\x1b[31mabcdefghij\x1b[39m", 4); !slices.Equal(got, wantStyled) {
		t.Fatalf("wrapStyled(styled, 4) = %q, want %q", got, wantStyled)
	}
}

// markdown.ts getLongestWordWidth splits with /\s+/, JavaScript's class: U+FEFF
// separates words and U+0085 joins them (pi v1.6.0, faac5858).
func TestLongestWordWidthSplitsOnJavaScriptWhitespace(t *testing.T) {
	renderer := NewRenderer(Options{Terminal: testTerminal{}})
	for _, tc := range []struct {
		text string
		want int
	}{
		{"aaa\ufeffbb", 3},
		{"aaa\u0085bb", visibleWidth("aaa\u0085bb")},
		{"a\u00a0bb", 2},
	} {
		if got := renderer.getLongestWordWidth(tc.text, 0, false); got != tc.want {
			t.Errorf("getLongestWordWidth(%q) = %d, want %d", tc.text, got, tc.want)
		}
	}
}

// utils.ts splitIntoTokensWithAnsi flushes a CJK grapheme as its OWN token
// (`if (!ascii && !segmentIsSpace && cjkBreakRegex.test(segment))`), so CJK packs
// per character while an ASCII word stays whole. pier kept the whole
// space-separated run as one word, so a table cell stayed on one line where the
// reference breaks inside the run. D832. Values measured from the pinned
// wrapTextWithAnsi.
func TestWrapStyledBreaksCJKRunsPerGrapheme(t *testing.T) {
	for _, testCase := range []struct {
		src   string
		width int
		want  []string
	}{
		{"う 漢字", 4, []string{"う", "漢字"}},
		{"う 漢字", 5, []string{"う 漢", "字"}},
		{"う 漢字", 6, []string{"う 漢", "字"}},
		{"う 漢字", 7, []string{"う 漢字"}},
		{"a漢字b", 4, []string{"a漢", "字b"}},
		{"漢字漢字", 6, []string{"漢字漢", "字"}},
		{"イ、cあㄅ、bうd", 4, []string{"イ、", "cあ", "ㄅ、", "bうd"}},
		{"漢 a 字", 4, []string{"漢 a", "字"}},
	} {
		if got := wrapStyled(testCase.src, testCase.width); !slices.Equal(got, testCase.want) {
			t.Errorf("wrapStyled(%q, %d) = %q, want %q", testCase.src, testCase.width, got, testCase.want)
		}
	}
	// ASCII is unaffected: an ASCII word wider than the width still breaks per
	// character, and a space-separated run still breaks at the space.
	if got, want := wrapStyled("abcd efgh", 4), []string{"abcd", "efgh"}; !slices.Equal(got, want) {
		t.Fatalf("wrapStyled(%q, 4) = %q, want %q", "abcd efgh", got, want)
	}
	if got, want := wrapStyled("abcdefghij", 4), []string{"abcd", "efgh", "ij"}; !slices.Equal(got, want) {
		t.Fatalf("wrapStyled(%q, 4) = %q, want %q", "abcdefghij", got, want)
	}
	// Styled runs keep the SGR balanced on every line.
	for _, line := range wrapStyled("\x1b[1mう 漢字\x1b[0m", 5) {
		if !strings.HasSuffix(line, "\x1b[0m") {
			t.Fatalf("unbalanced style in %q", line)
		}
	}
}

// TestTableWidthRoundingMatchesJavaScript pins markdown.ts renderTable's column
// growth (pi v1.10.0 23b38e60d): it computes
// Math.floor((weight / totalWeight) * available) in IEEE-754 order, so
// 30/44*22 and 26/46*23 floor one lower than exact division. Integer division
// gave the columns the wrong widths in both growth branches.
func TestTableWidthRoundingMatchesJavaScript(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  string
		want string
	}{
		{
			name: "shrink-grow",
			src:  "| a a a a a a a a | a a a a a a a a a a a a a a a a |\n| --- | --- |\n| x | y |",
			want: "┌───────────┬─────────────────┐",
		},
		{
			name: "minimum-column-growth",
			src:  "| a | " + strings.Repeat("x", 21) + " | " + strings.Repeat("y", 27) + " |\n| --- | --- | --- |\n| a | b | c |",
			want: "┌────┬─────────────┬───────────────┐",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			width := 31
			if tc.name == "minimum-column-growth" {
				width = 36
			}
			got := renderBlocksTest(t, tc.src, width, Options{})
			if len(got) == 0 || got[0] != tc.want {
				t.Fatalf("table top border = %q, want %q (all: %q)", firstLine(got), tc.want, got)
			}
		})
	}
}

func firstLine(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return lines[0]
}

type fixedWidthTerminal struct {
	testTerminal
	width int
}

func (t fixedWidthTerminal) VisibleWidth(string) int { return t.width }

// TestLatexFallbackMeasuresWithTerminalVisibleWidth pins markdown.ts's block
// LaTeX width check (pi v1.10.0 23b38e60d): the renderer measures through the
// terminal's visibleWidth, not a local approximation. An emoji ZWJ sequence is
// 2 cells in the terminal and 11 in layout.go's rune sum, so the local call
// fell back to raw source for a line that fits.
func TestLatexFallbackMeasuresWithTerminalVisibleWidth(t *testing.T) {
	const emoji = "👨‍👩‍👧‍👦"
	blocks := Lex("$$\nx\n$$")
	renderer := NewRenderer(Options{
		Terminal:     fixedWidthTerminal{width: 2},
		LatexEnabled: true,
		Latex: func(source string, display bool) (string, bool) {
			return emoji, true
		},
	})
	got := renderer.RenderBlock(blocks[0], 10, nil)
	if len(got) != 1 || got[0] != emoji {
		t.Fatalf("RenderBlock = %q, want the rendered LaTeX %q", got, emoji)
	}
}
