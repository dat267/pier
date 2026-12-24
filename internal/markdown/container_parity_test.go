package markdown

import (
	"testing"
)

// Reference: pi v1.5.0 (f9a26365) marked 18.0.11, which upstream
// packages/tui/src/components/markdown.ts lexes with. list.go ports
// Tokenizer.list and quote.go ports Tokenizer.blockquote's chunk loop; `want`
// strings are marked's tokens projected by referenceShape.
func TestContainerTokenizersMatchMarked(t *testing.T) {
	for _, testCase := range []struct{ src, want string }{
		// the chunk loop keeps lexing the lines after a lazy chunk inside
		// the quote, and stops only after a code block.
		{"> a\n| x |\n| - |\n", `quote[p:"a",table:1x0]`},
		{"> a\n<br>\n", `quote[p:"a",html]`},
		{"> a\n> ```\nb\n", `quote[p:"a",code:""] | p:"b"`},
		// A nested quote or a list as the last token re-lexes with the rest.
		{"> > a\nb\n> c\n", `quote[quote[p:"a\nb\nc"]]`},
		{"> - a\nb\n> - c\n", `quote[ul[(p:"a\nb")],ul[(p:"c")]]`},

		// blank lines stay inside an item, so two of them between items
		// keep one list (the first item ends in a space token).
		{"- a\n\n\n- b\n", `ul[(p:"a",space),(p:"b")]`},
		{"- a\n\n- b\n", `ul[(p:"a"),(p:"b")]`},
		{"- a\n\n  b\n- c\n", `ul[(p:"a",space,p:"b"),(p:"c")]`},

		// itemRegex(bull) continues a list only with the same bullet or
		// ordered delimiter.
		{"- a\n+ b\n", `ul[(p:"a")] | ul[(p:"b")]`},
		{"1. a\n2) b\n", `ol[(p:"a")] | ol[(p:"b")]`},

		// An item's indented-code line is a lazy paragraph line; an empty first
		// line followed by a blank line ends the item.
		{"- a\n    code\n", `ul[(p:"a\n  code")]`},
		{"-\n\n  a\n", `ul[()] | space | p:"  a"`},

		// pi v1.6.0 (faac5858) marked 18.0.11 Tokenizer.list tests blank lines
		// with JS `trim()`, slices continuation lines by UTF-16 units and trims
		// the list with `trimEnd()`: U+FEFF and U+3000 are space and U+0085 is
		// text, and a blank line of either space is skipped whole, not cut
		// mid-character.
		{"- \uFEFF\n\n  a\n", `ul[()] | p:" \ufeff" | space | p:"  a"`},
		{"- a\n\uFEFF\n  b\n- c\n", `ul[(p:"a",space,p:"b"),(p:"c")]`},
		{"- a\n\u3000\n  b\n- c\n", `ul[(p:"a",space,p:"b"),(p:"c")]`},
		{"- a\n\u0085\n  b\n", `ul[(p:"a\n\u0085\nb")]`},
		{"- a \uFEFF\n", `ul[(p:"a")] | p:" \ufeff"`},

		// Tokenizer.list trims the list's end and blockTokens folds the one-space
		// token after it into the raw as "\n", so the quote re-lexes `- a\n\nb`:
		// a lazy line after an item ending in a space is its own paragraph
		// (pi v1.6.0, faac5858).
		{"> - a \nb", `quote[ul[(p:"a")],space,p:"b"]`},
		{"> 1. a \nb\nc", `quote[ol[(p:"a")],space,p:"b\nc"]`},
		{"> - a\nb", `quote[ul[(p:"a\nb")]]`},

		// pi v1.11.0 (968e93846) packages/tui/src/components/markdown.ts uses
		// marked 18.0.11. The paragraph-like rules' HTML alternative takes a
		// block tag followed by a line terminator or `>`/spaces. A final `<div`
		// with no newline after it is ordinary paragraph, quote, and table-row
		// text.
		{"a\n<div", `p:"a\n<div"`},
		{"a\n<div\n", `p:"a" | html`},
		{"> a\n<div", `quote[p:"a\n<div"]`},
		{"a | b\n- | -\n<div", `table:2x1`},
		{"a | b\n- | -\n<div\n", `table:2x0 | html`},

		// The heading rule takes at most three spaces of indent.
		{"    # not a heading\n", `code:"# not a heading\n"`},
		{"- a\n# h\n", `ul[(p:"a")] | h1:"h"`},
	} {
		if got := referenceShape(Lex(testCase.src)); got != testCase.want {
			t.Errorf("%q:\n got %s\nwant %s", testCase.src, got, testCase.want)
		}
	}
}

// pi v1.10.0 (23b38e60d), marked 18 `helpers.ts` expandTabs iterates code
// points (`for (const char of line)`), so a multi-byte character before a tab
// advances the column by one, not by its UTF-8 byte length.
func TestListTabExpansionCountsCodePoints(t *testing.T) {
	for _, testCase := range []struct{ src, want string }{
		{"- é\tx\n", `ul[(p:"é x")]`},
		{"- 漢\tx\n", `ul[(p:"漢 x")]`},
		{"- 😀\tx\n", `ul[(p:"😀 x")]`},
	} {
		if got := referenceShape(Lex(testCase.src)); got != testCase.want {
			t.Errorf("%q:\n got %s\nwant %s", testCase.src, got, testCase.want)
		}
	}
}

// D519: marked 18.0.11 (pi v1.6.0, faac5858) strips a task item's `[ ] ` from
// the last inline source in the document-wide queue that starts with one, after
// lexing every item. When a lazy setext underline turns the last item into a
// heading, that item loses its task flag and the first item's strip lands on
// the heading's source: upstream renders `- [ ] [ ] a` and a heading `b`. Pier
// strips each item's own marker.
func TestTaskItemStripsItsOwnCheckboxBeforeALazyHeading(t *testing.T) {
	for _, testCase := range []struct {
		src          string
		firstText    string
		checked      bool
		headingLevel int
		headingText  string
	}{
		{"- [ ] a\n- [ ] b\n=", "a", false, 1, "[ ] b"},
		{"- [x] y\n- [x] z\n--", "y", true, 2, "[x] z"},
	} {
		blocks := Lex(testCase.src)
		if len(blocks) != 1 || blocks[0].Kind != BlockList || len(blocks[0].Blocks) != 2 {
			t.Fatalf("Lex(%q) = %s", testCase.src, referenceShape(blocks))
		}
		first := blocks[0].Blocks[0]
		if !first.Task || first.Checked != testCase.checked || len(first.Blocks) != 1 || first.Blocks[0].Kind != BlockParagraph || first.Blocks[0].Text != testCase.firstText {
			t.Errorf("Lex(%q) first item = %+v (%s), want a %v task paragraph %q", testCase.src, first, referenceShape(blocks), testCase.checked, testCase.firstText)
		}
		second := blocks[0].Blocks[1]
		if second.Task || len(second.Blocks) != 1 || second.Blocks[0].Kind != BlockHeading || second.Blocks[0].Level != testCase.headingLevel || second.Blocks[0].Text != testCase.headingText {
			t.Errorf("Lex(%q) second item = %+v (%s), want a non-task h%d %q", testCase.src, second, referenceShape(blocks), testCase.headingLevel, testCase.headingText)
		}
	}
}

// D520: in marked 18.0.11 (pi v1.6.0, faac5858) a nested quote whose list took
// a lazy line is re-lexed from its raw when the outer quote takes another lazy
// line, and that raw stops at the list, so the lines after it are dropped:
// `>> - a\n> b\nc` renders without `c`, and `>> - \n> b\nc` as `-` alone. Pier
// keeps every line in the inner quote.
func TestNestedQuoteKeepsTheLinesAfterARelexedList(t *testing.T) {
	for _, testCase := range []struct{ src, want string }{
		{">> - \n> b\nc", `quote[quote[ul[()],space,p:"b\nc"]]`},
		{">>1.\n>x\n|", `quote[quote[ol[()],p:"x\n|"]]`},
	} {
		if got := referenceShape(Lex(testCase.src)); got != testCase.want {
			t.Errorf("%q:\n got %s\nwant %s", testCase.src, got, testCase.want)
		}
	}
}

// Reference: pi v1.5.0 (f9a26365) marked 18.0.11, which upstream
// packages/tui/src/components/markdown.ts lexes with. marked's code tokenizer
// runs the raw through `te`: trailing lines that are blank or whitespace-only
// are cut from the raw when two or more of them follow the last content line
// (the piece after a final newline counts), and the cut lines then start a
// space token at top level. A single trailing newline stays in the text
// (`    indented\n` keeps `text: "indented\n"`), and the text never ends in a
// second newline.
func TestIndentedCodeTrailingBlankLines(t *testing.T) {
	for _, testCase := range []struct {
		src   string
		want  string
		after string
	}{
		// A whitespace-only trailing line plus the final newline counts as two
		// blankish pieces: both leave the block.
		{"    code\n \n", `code:"code"`, ` | space`},
		{"\t- t\n \n", `code:"- t"`, ` | space`},
		// Empty trailing lines (more than one piece) leave the block too.
		{"    a\n\n\n", `code:"a"`, ` | space`},
		{"    a\n\t\n", `code:"a"`, ` | space`},
		// A single trailing newline stays in the text.
		{"    indented\n", `code:"indented\n"`, ``},
		// One blankish line before a following paragraph stays in the text.
		{"    a\n \ntext\n", `code:"a"`, ` | space | p:"text"`},
		// Content lines in the middle keep their newlines.
		{"    a\n    b\n", `code:"a\nb\n"`, ``},
	} {
		if got := referenceShape(Lex(testCase.src)); got != testCase.want+testCase.after {
			t.Errorf("%q:\n got %s\nwant %s%s", testCase.src, got, testCase.want, testCase.after)
		}
	}
}
