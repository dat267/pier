package markdown

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func kinds(blocks []*Block) []BlockKind {
	out := make([]BlockKind, 0, len(blocks))
	for _, b := range blocks {
		if b.Kind == BlockSpace {
			continue
		}
		out = append(out, b.Kind)
	}
	return out
}

func firstBlock(t *testing.T, src string, kind BlockKind) *Block {
	t.Helper()
	blocks := Lex(src)
	if len(blocks) == 0 {
		t.Fatalf("Lex(%q) produced no blocks", src)
	}
	if blocks[0].Kind != kind {
		t.Fatalf("Lex(%q)[0] kind = %d, want %d (all %v)", src, blocks[0].Kind, kind, kinds(blocks))
	}
	return blocks[0]
}

func TestLexBlockKinds(t *testing.T) {
	cases := []struct {
		name  string
		src   string
		kinds []BlockKind
	}{
		{"paragraph", "one line\n", []BlockKind{BlockParagraph}},
		{"atx heading", "## Title\n", []BlockKind{BlockHeading}},
		{"paragraph then heading", "text\n\n# h\n", []BlockKind{BlockParagraph, BlockHeading}},
		{"thematic break", "***\n", []BlockKind{BlockThematicBreak}},
		{"dash rule", "---\n", []BlockKind{BlockThematicBreak}},
		{"fenced code", "```go\nx\n```\n", []BlockKind{BlockCode}},
		{"blockquote", "> quoted\n", []BlockKind{BlockQuote}},
		{"unordered list", "- a\n- b\n", []BlockKind{BlockList}},
		{"ordered list", "1. a\n2. b\n", []BlockKind{BlockList}},
		{"table", "| a | b |\n|---|---|\n| 1 | 2 |\n", []BlockKind{BlockTable}},
		{"html block", "<div>x</div>\n", []BlockKind{BlockHTML}},
		{"indented code", "    code\n", []BlockKind{BlockCode}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := kinds(Lex(tc.src)); !slices.Equal(got, tc.kinds) {
				t.Fatalf("kinds = %v, want %v", got, tc.kinds)
			}
		})
	}
}

func TestLexHeadingText(t *testing.T) {
	h := firstBlock(t, "### Some **bold** title ###\n", BlockHeading)
	if h.Level != 3 || h.Text != "Some **bold** title" {
		t.Fatalf("heading = level %d text %q", h.Level, h.Text)
	}
	s := firstBlock(t, "Setext\n======\n", BlockHeading)
	if s.Level != 1 || s.Text != "Setext" {
		t.Fatalf("setext = level %d text %q", s.Level, s.Text)
	}
}

func TestLexParagraphJoinsLines(t *testing.T) {
	b := firstBlock(t, "one\ntwo\nthree\n", BlockParagraph)
	if b.Text != "one\ntwo\nthree" {
		t.Fatalf("paragraph = %q", b.Text)
	}
}

func TestLexParagraphStopsAtBlank(t *testing.T) {
	blocks := Lex("one\ntwo\n\nthree\n")
	if len(blocks) != 3 || blocks[0].Text != "one\ntwo" || blocks[1].Kind != BlockSpace || blocks[2].Text != "three" {
		t.Fatalf("blocks = %#v", blocks)
	}
}

func TestLexFenceBodyAndLanguage(t *testing.T) {
	b := firstBlock(t, "```go\nline one\nline two\n```\n", BlockCode)
	if b.Info != "go" {
		t.Fatalf("info = %q", b.Info)
	}
	if b.Body != "line one\nline two" {
		t.Fatalf("body = %q", b.Body)
	}
	// Tokenizer.fences trims the info string with JavaScript's trim(), which
	// takes NBSP and U+3000 and keeps U+0085 (marked 18.0.11, pi v1.6.0
	// faac5858).
	for src, want := range map[string]string{
		"```js\u00a0\nx\n```": "js",
		"```\u3000js\nx\n```": "js",
		"~~~x\u0085\ny\n~~~":  "x\u0085",
		"```\tgo \nx\n```":    "go",
	} {
		if b := firstBlock(t, src, BlockCode); b.Info != want {
			t.Errorf("Lex(%q) info = %q, want %q", src, b.Info, want)
		}
	}
}

func TestLexUnclosedFenceRunsToEnd(t *testing.T) {
	b := firstBlock(t, "```\nstill code\n", BlockCode)
	if b.Body != "still code" {
		t.Fatalf("body = %q", b.Body)
	}
}

func TestLexThematicBreakNotHeading(t *testing.T) {
	if k := firstBlock(t, "---\n", BlockThematicBreak).Kind; k != BlockThematicBreak {
		t.Fatalf("kind = %d", k)
	}
}

func TestLexBlockquoteNests(t *testing.T) {
	b := firstBlock(t, "> a\n> b\n", BlockQuote)
	if len(b.Blocks) != 1 || b.Blocks[0].Kind != BlockParagraph || b.Blocks[0].Text != "a\nb" {
		t.Fatalf("quote children = %#v", b.Blocks)
	}
}

func TestLexListItems(t *testing.T) {
	b := firstBlock(t, "- a\n- b\n", BlockList)
	if b.Ordered || len(b.Blocks) != 2 {
		t.Fatalf("list = ordered %v items %d", b.Ordered, len(b.Blocks))
	}
	o := firstBlock(t, "3. a\n4. b\n", BlockList)
	if !o.Ordered || o.StartNumber != 3 {
		t.Fatalf("ordered = %v start %d", o.Ordered, o.StartNumber)
	}
}

func TestLexListItemNesting(t *testing.T) {
	b := firstBlock(t, "- a\n  - a1\n  - a2\n- b\n", BlockList)
	if len(b.Blocks) != 2 {
		t.Fatalf("items = %d", len(b.Blocks))
	}
	nested := b.Blocks[0].Blocks
	if len(nested) != 2 || nested[1].Kind != BlockList {
		t.Fatalf("first item blocks = %v", kinds(nested))
	}
}

func TestLexTable(t *testing.T) {
	b := firstBlock(t, "| a | b |\n|:--|--:|\n| 1 | 2 |\n", BlockTable)
	if len(b.Header) != 2 || b.Header[0] != "a" || b.Header[1] != "b" {
		t.Fatalf("header = %v", b.Header)
	}
	if b.Align[0] != AlignLeft || b.Align[1] != AlignRight {
		t.Fatalf("align = %v", b.Align)
	}
	if len(b.Rows) != 1 || b.Rows[0][1] != "2" {
		t.Fatalf("rows = %v", b.Rows)
	}
}

func TestParseInlineElements(t *testing.T) {
	inlines := ParseInline("plain **bold** *em* ~~del~~ `code` [text](https://x \"t\")")
	kinds := make([]InlineKind, len(inlines))
	for i, in := range inlines {
		kinds[i] = in.Kind
	}
	want := []InlineKind{
		InlineText, InlineStrong, InlineText, InlineEmphasis, InlineText,
		InlineStrikethrough, InlineText, InlineCode, InlineText, InlineLink,
	}
	if !slices.Equal(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	link := inlines[len(inlines)-1]
	if link.Dest != "https://x" || link.Title != "t" {
		t.Fatalf("link = %#v", link)
	}
}

func TestParseInlineCodeSpan(t *testing.T) {
	want := []Inline{{Kind: InlineText, Text: "a "}, {Kind: InlineCode, Text: "x  y"}, {Kind: InlineText, Text: " b"}}
	if got := ParseInline("a `x  y` b"); !reflect.DeepEqual(got, want) {
		t.Fatalf("inlines = %#v, want %#v", got, want)
	}
}

func TestParseInlineEscape(t *testing.T) {
	inlines := ParseInline(`a \*b\* c`)
	var got strings.Builder
	for _, in := range inlines {
		switch in.Kind {
		case InlineText:
			got.WriteString(in.Text)
		case InlineEscape:
			if in.Raw == "" {
				t.Fatalf("escape has no raw: %#v", in)
			}
			got.WriteString(in.Text)
		default:
			t.Fatalf("unexpected inline %#v", in)
		}
	}
	if got.String() != "a *b* c" {
		t.Fatalf("text = %q", got.String())
	}
}

func TestParseInlineImage(t *testing.T) {
	want := []Inline{{Kind: InlineImage, Text: "alt", Dest: "img.png", Children: []Inline{{Kind: InlineText, Text: "alt"}}}}
	if got := ParseInline("![alt](img.png)"); !reflect.DeepEqual(got, want) {
		t.Fatalf("inlines = %#v, want %#v", got, want)
	}
}

func TestParseInlineAutolink(t *testing.T) {
	want := []Inline{{Kind: InlineLink, Text: "https://example.com", Dest: "https://example.com", Children: []Inline{{Kind: InlineText, Text: "https://example.com"}}}}
	if got := ParseInline("<https://example.com>"); !reflect.DeepEqual(got, want) {
		t.Fatalf("inlines = %#v, want %#v", got, want)
	}
}

func TestParseInlineHardBreak(t *testing.T) {
	want := []Inline{{Kind: InlineText, Text: "a"}, {Kind: InlineHardBreak}, {Kind: InlineText, Text: "b"}}
	if got := ParseInline("a  \nb"); !reflect.DeepEqual(got, want) {
		t.Fatalf("inlines = %#v, want %#v", got, want)
	}
}

// TestLexFixtureStructure checks the benchmark document parses into the
// expected repeating shape.
func TestLexFixtureStructure(t *testing.T) {
	blocks := Lex(benchDoc(4096))
	for _, b := range blocks {
		switch b.Kind {
		case BlockHeading, BlockParagraph, BlockCode, BlockList, BlockSpace:
		default:
			t.Fatalf("unexpected block kind %d", b.Kind)
		}
	}
	if len(blocks) < 8 {
		t.Fatalf("blocks = %d", len(blocks))
	}
}

// TestLexDoesNotSwallowDocument is the regression for the list content-indent
// bug: a list item must not consume the blocks after the list.
func TestLexDoesNotSwallowDocument(t *testing.T) {
	src := "- one\n- two\n\n```go\ncode\n```\n\ntail\n"
	blocks := Lex(src)
	if got := kinds(blocks); len(got) != 3 || got[0] != BlockList || got[1] != BlockCode || got[2] != BlockParagraph {
		t.Fatalf("kinds = %v", got)
	}
	if blocks[0].End > strings.Index(src, "```") {
		t.Fatalf("list end %d overruns the fence at %d", blocks[0].End, strings.Index(src, "```"))
	}
}

// TestInlinePendingDollarMath: a streamed `$…` with no closing `$` becomes a
// pending LaTeX span only when the tail looks like math (upstream
// tokenizeInlineLatex); otherwise the `$` is literal text.
func TestInlinePendingDollarMath(t *testing.T) {
	inlines := ParseInline("a $x^2")
	if len(inlines) != 2 {
		t.Fatalf("inlines = %+v, want text plus pending latex", inlines)
	}
	last := inlines[len(inlines)-1]
	if last.Kind != InlineLatex || !last.Pending {
		t.Fatalf("last inline = %+v, want a pending latex", last)
	}
	if last.Raw != "$x^2" || last.Text != "x^2" {
		t.Fatalf("pending latex = raw %q text %q, want $x^2 / x^2", last.Raw, last.Text)
	}

	for _, src := range []string{"costs $5 today", "a $ x"} {
		want := []Inline{{Kind: InlineText, Text: src}}
		if got := ParseInline(src); !reflect.DeepEqual(got, want) {
			t.Fatalf("ParseInline(%q) = %+v, want %+v", src, got, want)
		}
	}
}

// TestInlineDollarHeuristics pins upstream's closed-`$` validity checks
// (tokenizeInlineLatex): ordinary prose with prices and identifier-like spans
// stays text, real math still detects.
func TestInlineDollarHeuristics(t *testing.T) {
	cases := []struct {
		src   string
		latex bool
	}{
		{"a $x^2$ b", true},
		{"$5$", true},
		{"a $\\alpha$ b", true},
		{"a \\(x\\) b", true},
		{"a $x$2 b", false},
		{"a $x $ b", false},
		{"a $a`b$ c", false},
		{"cost $5 and $6 today", false},
		{"$X$y", false},
		{"a $ x$ b", false},
	}
	for _, tc := range cases {
		found := false
		for _, in := range ParseInline(tc.src) {
			if in.Kind == InlineLatex && !in.Pending {
				found = true
			}
		}
		if found != tc.latex {
			t.Errorf("%q: latex=%v, want %v (%+v)", tc.src, found, tc.latex, ParseInline(tc.src))
		}
		for _, in := range ParseInline(tc.src) {
			if !tc.latex && in.Kind == InlineLatex {
				t.Errorf("%q: unexpected latex inline %+v", tc.src, in)
			}
		}
	}
}

// Upstream v1.4.0 2ed3118b0's own case: a pipe-free header still starts a table
// when the delimiter row has a pipe (Marked's table rule), so `Value` above
// `| --- |` is a one-column table rather than a paragraph.
func TestLexTableWithPipeFreeHeader(t *testing.T) {
	b := firstBlock(t, "Value\n| --- |\n1\n", BlockTable)
	if !slices.Equal(b.Header, []string{"Value"}) {
		t.Fatalf("header = %v, want [Value]", b.Header)
	}
	if len(b.Rows) != 1 || !slices.Equal(b.Rows[0], []string{"1"}) {
		t.Fatalf("rows = %v, want [[1]]", b.Rows)
	}

	// Without a pipe on either row the delimiter row is a setext underline.
	heading := firstBlock(t, "Value\n---\n", BlockHeading)
	if heading.Level != 2 || heading.Text != "Value" {
		t.Fatalf("heading = level %d text %q", heading.Level, heading.Text)
	}
}

// A pipe-free header interrupts a paragraph the same way a piped one does.
func TestLexTableWithPipeFreeHeaderInterruptsParagraph(t *testing.T) {
	blocks := Lex("Value\n| --- |\n1\n")
	if len(blocks) != 1 || blocks[0].Kind != BlockTable {
		t.Fatalf("blocks = %v", kinds(blocks))
	}
}

// Marked's table body rules, verified against marked 18.0.11: any line that is
// not blank and does not start another block is a row, cells are fitted to the
// header count, and a pipe-free header still forms a table.
func TestLexTableBodyRules(t *testing.T) {
	// A plain line is a row and is padded to the column count.
	b := firstBlock(t, "| a | b |\n|---|---|\ntext\n", BlockTable)
	if len(b.Rows) != 1 || !slices.Equal(b.Rows[0], []string{"text", ""}) {
		t.Fatalf("rows = %v; want [[text \"\"]]", b.Rows)
	}
	// Extra cells are dropped.
	b = firstBlock(t, "| a |\n|---|\n1 | 2\n", BlockTable)
	if len(b.Rows) != 1 || !slices.Equal(b.Rows[0], []string{"1"}) {
		t.Fatalf("rows = %v; want [[1]]", b.Rows)
	}
	// Another block starts after the table.
	for _, tc := range []struct{ src, want string }{
		{"| a |\n|---|\n# h\n", `table:1x0 | h1:"h"`},
		{"| a |\n|---|\n- item\n", `table:1x0 | ul[(p:"item")]`},
		{"| a |\n|---|\n> quote\n", `table:1x0 | quote[p:"quote"]`},
		{"| a |\n|---|\n```\nx\n```\n", `table:1x0 | code:"x"`},
		{"| a |\n|---|\n---\n", `table:1x0 | hr`},
		{"| a |\n|---|\n<div>x</div>\n", `table:1x0 | html`},
		{"| a |\n|---|\n    indented\n", `table:1x0 | code:"indented\n"`},
	} {
		if got := referenceShape(Lex(tc.src)); got != tc.want {
			t.Fatalf("%q: got %s, want %s", tc.src, got, tc.want)
		}
	}
}

// The rendered shape of upstream 2ed3118b0's pipe-free-header case.
func TestLayoutTableWithPipeFreeHeader(t *testing.T) {
	got := render(t, "Value\n| --- |\n1\n", 40)
	want := []string{
		"┌───────┐",
		"│ Value │",
		"├───────┤",
		"│ 1     │",
		"└───────┘",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// marked 18.0.11's br rule is `^(?: {2,}|\\)\n(?!\s*$)`: a hard break needs
// something after it that is not only whitespace. pier consumed the backslash
// or the trailing spaces unconditionally, so a break at the end of the input
// (or followed by blank lines) became a real break and dropped them from the
// text run, where the reference keeps one text token (D822).
func TestInlineHardBreakNeedsFollowingContent(t *testing.T) {
	for _, testCase := range []struct {
		src   string
		types string
	}{
		// Nothing but whitespace follows, so these are plain text.
		{"a\\\n", "text"},
		{"a\\\n ", "text"},
		{"a\\\n  ", "text"},
		{"a\\\n\t", "text"},
		{"a\\\n\n", "text"},
		{"a  \n", "text"},
		{"a  \n ", "text"},
		{"a  \n  ", "text"},
		{"a  \n\n", "text"},
		// Content follows, so the break is real.
		{"a\\\nx", "text,br,text"},
		{"a  \nx", "text,br,text"},
		{"a\\\nb", "text,br,text"},
	} {
		var names []string
		for _, in := range ParseInline(testCase.src) {
			switch in.Kind {
			case InlineText:
				names = append(names, "text")
			case InlineHardBreak:
				names = append(names, "br")
			default:
				names = append(names, "other")
			}
		}
		if got := strings.Join(names, ","); got != testCase.types {
			t.Errorf("ParseInline(%q) = %s, want %s", testCase.src, got, testCase.types)
		}
	}
}
