package markdown

import (
	"slices"
	"strings"
	"testing"
)

func render(t *testing.T, src string, width int) []string {
	t.Helper()
	return RenderSource(src, width, NopStyle{})
}

func TestLayoutParagraphWraps(t *testing.T) {
	got := render(t, "one two three four\n", 8)
	want := []string{"one two", "three", "four"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLayoutParagraphFitsOnOneLine(t *testing.T) {
	got := render(t, "hello world\n", 40)
	if len(got) != 1 || got[0] != "hello world" {
		t.Fatalf("got %q", got)
	}
}

func TestLayoutHeading(t *testing.T) {
	got := render(t, "# Title\n", 40)
	if len(got) != 1 || got[0] != "Title" {
		t.Fatalf("got %q", got)
	}
}

func TestLayoutCodeBlock(t *testing.T) {
	got := render(t, "```go\nfmt.Println(\"hi\")\n```\n", 40)
	want := []string{"```go", "  fmt.Println(\"hi\")", "```"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLayoutThematicBreak(t *testing.T) {
	got := render(t, "---\n", 5)
	if len(got) != 1 || got[0] != strings.Repeat("─", 5) {
		t.Fatalf("got %q", got)
	}
}

func TestLayoutList(t *testing.T) {
	got := render(t, "- one\n- two\n", 20)
	want := []string{"- one", "- two"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLayoutOrderedListNumbers(t *testing.T) {
	got := render(t, "3. three\n4. four\n", 20)
	want := []string{"3. three", "4. four"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLayoutTaskList(t *testing.T) {
	got := render(t, "- [ ] todo\n- [x] done\n", 20)
	want := []string{"- [ ] todo", "- [x] done"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLayoutNestedListIndents(t *testing.T) {
	got := render(t, "- a\n  - b\n", 20)
	want := []string{"- a", "    - b"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLayoutBlockquotePrefixes(t *testing.T) {
	got := render(t, "> quoted\n> more\n", 20)
	want := []string{"│ quoted", "│ more"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLayoutTableColumns(t *testing.T) {
	got := render(t, "| a | b |\n|---|---|\n| 1 | 22 |\n", 40)
	want := []string{
		"┌───┬────┐",
		"│ a │ b  │",
		"├───┼────┤",
		"│ 1 │ 22 │",
		"└───┴────┘",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestLayoutHardBreak(t *testing.T) {
	got := render(t, "a  \nb\n", 40)
	want := []string{"a", "b"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLayoutBlankLineBecomesSpace(t *testing.T) {
	got := render(t, "one\n\ntwo\n", 40)
	want := []string{"one", "", "two"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// ansiStyle wraps bold runs in markers so wrapping can be checked against
// escapes.
type ansiStyle struct{ NopStyle }

func (ansiStyle) Bold(text string) string { return "\x1b[1m" + text + "\x1b[0m" }

// pi v1.10.0 (23b38e60d) packages/tui/src/utils.ts wrapSingleLine preserves
// leading whitespace on a line that fits before a wrap; only whitespace that
// itself causes an overflow is dropped when the next token opens a new line.
func TestStyledWrapKeepsLeadingSpaces(t *testing.T) {
	if got, want := wrapStyled(" \x1b[31mab\x1b[0m cd", 4), []string{" \x1b[31mab\x1b[0m", "cd"}; !slices.Equal(got, want) {
		t.Fatalf("wrapStyled leading space = %q, want %q", got, want)
	}
	if got, want := wrapStyled("  \x1b[31mabcdefghij\x1b[0m", 4), []string{"", "\x1b[31mabcd\x1b[0m", "\x1b[31mefgh\x1b[0m", "\x1b[31mij\x1b[0m"}; !slices.Equal(got, want) {
		t.Fatalf("wrapStyled leading spaces before long word = %q, want %q", got, want)
	}
}

func TestLayoutWrappingKeepsEscapesBalanced(t *testing.T) {
	got := RenderSource("alpha **beta gamma** delta\n", 12, ansiStyle{})
	want := []string{"alpha \x1b[1mbeta\x1b[0m", "\x1b[1mgamma\x1b[0m delta"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestVisibleWidthIgnoresEscapes(t *testing.T) {
	if w := visibleWidth("\x1b[1mbold\x1b[0m"); w != 4 {
		t.Fatalf("width = %d, want 4", w)
	}
	if w := visibleWidth("日本語"); w != 6 {
		t.Fatalf("width = %d, want 6", w)
	}
}

// runeWidth must agree with the table the terminal uses (get-east-asian-width via
// x/text/width). A compact hand-written range list disagreed on 8868 East Asian
// Wide/Fullwidth code points, including U+2705 (✅), U+2B50 (⭐) and U+231A (⌚), so a
// line the layout measured as 20 cells occupied 40 and overflowed the row: the wrapped
// rows never broke. Verified against the pinned get-east-asian-width, which answers 2
// for each of these.
func TestRuneWidthMatchesTheTerminalTable(t *testing.T) {
	for _, tc := range []struct {
		r    rune
		want int
	}{
		{0x2705, 2}, // white heavy check mark
		{0x2B50, 2}, // white medium star
		{0x231A, 2}, // watch
		{0x4E00, 2}, // CJK unified ideograph
		{0x1F300, 2},
		{0xFF21, 2}, // fullwidth A
		{0x2318, 1}, // place of interest sign, neutral
		{0x1F650, 1},
		{'a', 1},
		{0x0301, 0}, // combining acute
		{0xFE0F, 0}, // variation selector
	} {
		if got := runeWidth(tc.r); got != tc.want {
			t.Errorf("runeWidth(U+%04X) = %d, want %d", tc.r, got, tc.want)
		}
	}
}

// The consequence: a run of wide emoji must wrap, not stay on one row.
func TestWideEmojiWrapAtTheirRealWidth(t *testing.T) {
	got := wrapPlain(strings.Repeat("✅", 20), 20)
	want := []string{strings.Repeat("✅", 10), strings.Repeat("✅", 10)}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestVisibleWidthMatchesGraphemeClusters pins the shared width engine behind
// the standalone renderer's PlainTerminal against pi v1.10.0 (23b38e60d)
// packages/tui/src/utils.ts visibleWidth: combining marks, default-ignorables,
// emoji presentation sequences and ZWJ families measure as one cluster.
func TestVisibleWidthMatchesGraphemeClusters(t *testing.T) {
	for input, want := range map[string]int{
		"a\u1dc0b":               2,
		"a\u200bb":               2,
		"a\ufe20b":               2,
		"a\ufe0fb":               2,
		"a\U0001F3FBb":           2,
		"👨\u200d👩\u200d👧\u200d👦": 2,
		"🇺🇸":                     2,
		"1\ufe0f\u20e3":          2,
		"a\tb":                   5,
	} {
		if got := visibleWidth(input); got != want {
			t.Errorf("visibleWidth(%q) = %d, want %d", input, got, want)
		}
	}
}
