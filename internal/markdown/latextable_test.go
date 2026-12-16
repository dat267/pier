package markdown

import (
	"slices"
	"strings"
	"testing"
)

// Upstream v1.4.0 2ed3118b0 (#11159): an unclosed `$$` or `\[` must not pair
// with a later opener across a GFM table, and a pending streaming block must not
// treat a following table as math, because either one hides the table.

// TestContainsTableStart pins the table-start rule: a header row followed by a
// delimiter row, where a pipe-free header needs a pipe in the delimiter and a
// pipe-free delimiter needs one in the header (otherwise it is a thematic
// break).
func TestContainsTableStart(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		want  bool
	}{
		{"pipes both rows", []string{"| A | B |", "|---|---|"}, true},
		{"pipe-free delimiter", []string{"| A |", ":---:"}, true},
		{"pipe-free header", []string{"Value", "| --- |"}, true},
		{"neither row has a pipe", []string{"Value", "---"}, false},
		{"header without a delimiter", []string{"| A | B |", "| 1 | 2 |"}, false},
		{"delimiter without a header", []string{"|---|---|"}, false},
		{"later pair", []string{"x = 1", "", "| A |", "|---|", "| 1 |"}, true},
	}
	for _, tc := range cases {
		if got := containsTableStart(tc.lines); got != tc.want {
			t.Fatalf("%s: containsTableStart(%q) = %v", tc.name, tc.lines, got)
		}
	}
}

// TestLexLatexStopsAtTableStart: the opener becomes ordinary text and the table
// lexes as a table.
func TestLexLatexStopsAtTableStart(t *testing.T) {
	for _, opener := range []string{"$$", `\[`} {
		src := opener + "\nx = 1\n\n| A | B |\n|---|---|\n| 1 | 2 |\n"
		blocks := Lex(src)
		var kinds []BlockKind
		for _, block := range blocks {
			kinds = append(kinds, block.Kind)
		}
		want := []BlockKind{BlockParagraph, BlockSpace, BlockTable}
		if !slices.Equal(kinds, want) {
			t.Fatalf("%s: blocks = %v, want %v", opener, kinds, want)
		}
		if wantText := opener + "\nx = 1"; blocks[0].Text != wantText {
			t.Fatalf("%s: opener text = %q, want %q", opener, blocks[0].Text, wantText)
		}
	}
	// A closed block still lexes as math, and a table after it still renders.
	blocks := Lex("$$\na\n+ b\n$$\n\n| A |\n|---|\n| 1 |\n")
	if len(blocks) == 0 || blocks[0].Kind != BlockLatex || blocks[0].Pending {
		t.Fatalf("closed math = %+v", blocks)
	}
}

// TestRendererUnclosedMathBeforeTable mirrors the upstream rendering cases.
func TestRendererUnclosedMathBeforeTable(t *testing.T) {
	table := []string{"| A | B |", "|---|---|", "| 1 | 2 |"}
	border := "┌───┬───┐"
	opts := Options{LatexEnabled: true, Latex: func(source string, display bool) (string, bool) {
		if !display {
			return "", false
		}
		return "MATH(" + source + ")", true
	}}
	render := func(source string) []string {
		var lines []string
		for _, line := range renderBlocksTest(t, source, 80, opts) {
			lines = append(lines, strings.TrimRight(line, " "))
		}
		return lines
	}

	// An orphan opener before a table leaves the table visible.
	renderedTable := []string{border, "│ A │ B │", "├───┼───┤", "│ 1 │ 2 │", "└───┴───┘"}
	for _, testCase := range []struct {
		source string
		want   []string
	}{
		{
			strings.Join([]string{"Intro", "", "$$", ""}, "\n") + "\n" + strings.Join(table, "\n") + "\n\nAfter",
			append(append([]string{"Intro", "", "$$", ""}, renderedTable...), "", "After"),
		},
		{
			strings.Join([]string{"$$", "x = 1", ""}, "\n") + "\n" + strings.Join(table, "\n"),
			append([]string{"$$", "x = 1", ""}, renderedTable...),
		},
		{
			`\[` + "\nx^2\n\n" + strings.Join(table, "\n"),
			append([]string{`\[`, "x^2", ""}, renderedTable...),
		},
	} {
		got := render(testCase.source)
		if !slices.Equal(got, testCase.want) {
			t.Fatalf("orphan math render = %q, want %q", got, testCase.want)
		}
	}

	// A later closed block still renders, so the opener did not pair across the
	// table.
	got := render(strings.Join([]string{"$$", "x = 1", "", "| A | B |", "|---|---|", "| 1 | 2 |", "", "$$", "y^2", "$$"}, "\n"))
	want := append([]string{"$$", "x = 1", ""}, renderedTable...)
	want = append(want, "", "MATH(y^2)")
	if !slices.Equal(got, want) {
		t.Fatalf("math paired across the table: render = %q, want %q", got, want)
	}
}
