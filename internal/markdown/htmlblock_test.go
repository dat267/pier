package markdown

import "testing"

// Reference: pi v1.5.0 (f9a26365) marked 18.0.11's html block rule, which
// upstream packages/tui/src/components/markdown.ts lexes with. Types 1-5 end
// at their own closing token, not at a blank line:
//
//	<(script|pre|style|textarea)[\s>][\s\S]*?(?:</\1>[^\n]*\n*|$)   type 1
//	comment[^\n]*(\n+|$)                       type 2, comment = <!--...-->
//	<\?[\s\S]*?(?:\?>[^\n]*\n*|$)              type 3
//	<![A-Z][\s\S]*?(?:>[^\n]*\n*|$)            type 4
//	<!\[CDATA\[[\s\S]*?(?:\]\]>[^\n]*\n*|$)    type 5
//
// Types 6 and 7 end at a blank line. Pier ended every type at a blank line, so
// a one-line comment, declaration or <pre> swallowed the Markdown after it.
func TestHTMLBlockEndsAtItsClosingToken(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		src   string
		raw   string
		after string
	}{
		{
			name:  "pre",
			src:   "<pre>\ncode\n</pre>\nafter\n",
			raw:   "<pre>\ncode\n</pre>\n",
			after: `p:"after"`,
		},
		{
			name:  "script",
			src:   "<script>\nx\n</script>\nafter\n",
			raw:   "<script>\nx\n</script>\n",
			after: `p:"after"`,
		},
		{
			name:  "style",
			src:   "<style>\nx\n</style>\nafter\n",
			raw:   "<style>\nx\n</style>\n",
			after: `p:"after"`,
		},
		{
			name:  "textarea",
			src:   "<textarea>\nx\n</textarea>\nafter\n",
			raw:   "<textarea>\nx\n</textarea>\n",
			after: `p:"after"`,
		},
		{
			name:  "comment",
			src:   "<!-- c -->\nafter\n",
			raw:   "<!-- c -->\n",
			after: `p:"after"`,
		},
		{
			name:  "comment keeps following list",
			src:   "<!-- c -->\n- a\n- b\n",
			raw:   "<!-- c -->\n",
			after: `ul[(p:"a"),(p:"b")]`,
		},
		{
			name:  "multi-line comment",
			src:   "<!--\na\n-->\nafter\n",
			raw:   "<!--\na\n-->\n",
			after: `p:"after"`,
		},
		{
			name:  "processing instruction",
			src:   "<?php x ?>\nafter\n",
			raw:   "<?php x ?>\n",
			after: `p:"after"`,
		},
		{
			name:  "declaration",
			src:   "<!DOCTYPE html>\nafter\n",
			raw:   "<!DOCTYPE html>\n",
			after: `p:"after"`,
		},
		{
			name:  "cdata",
			src:   "<![CDATA[x]]>\nafter\n",
			raw:   "<![CDATA[x]]>\n",
			after: `p:"after"`,
		},
		{
			// The closing token takes the rest of its line with it.
			name:  "closer mid-line",
			src:   "<pre>x</pre> after\nnext\n",
			raw:   "<pre>x</pre> after\n",
			after: `p:"next"`,
		},
		{
			// An unclosed block runs to the end of the source.
			name:  "unclosed comment",
			src:   "<!-- unclosed\nafter\n",
			raw:   "<!-- unclosed\nafter\n",
			after: "",
		},
		{
			// Types 6 and 7 still end at a blank line.
			name:  "div ends at a blank line",
			src:   "<div>\nx\n</div>\nafter\n",
			raw:   "<div>\nx\n</div>\nafter\n",
			after: "",
		},
		{
			name:  "complete tag ends at a blank line",
			src:   "<custom-el>\nafter\n",
			raw:   "<custom-el>\nafter\n",
			after: "",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			blocks := Lex(testCase.src)
			if len(blocks) == 0 || blocks[0].Kind != BlockHTML {
				t.Fatalf("blocks = %v, want a leading HTML block", blockKinds(blocks))
			}
			if got := blocks[0].Raw; got != testCase.raw {
				t.Errorf("html raw = %q, want %q", got, testCase.raw)
			}
			if got := referenceShape(blocks[1:]); got != testCase.after {
				t.Fatalf("blocks after html = %s, want %s", got, testCase.after)
			}
		})
	}
}

// pi v1.10.0 (23b38e60d) marked 18 block html rule: type 3 is
// `<\?[\s\S]*?(?:\?>[^\n]*\n*|$)`, so `<?>` has no closing `?>` after its
// opener and runs to the end of the source; `<?x?>` and `<!-->` close and let
// the following paragraph lex separately.
func TestProcessingInstructionNeedsItsOwnQuestionMark(t *testing.T) {
	for _, testCase := range []struct{ src, raw, after string }{
		{"<?>\nafter\n", "<?>\nafter\n", ""},
		{"<?x?>\nafter\n", "<?x?>\n", `p:"after"`},
		{"<!-->\nafter\n", "<!-->\n", `p:"after"`},
	} {
		blocks := Lex(testCase.src)
		if len(blocks) == 0 || blocks[0].Kind != BlockHTML {
			t.Fatalf("%q: blocks = %s, want html", testCase.src, referenceShape(blocks))
		}
		if blocks[0].Raw != testCase.raw {
			t.Errorf("%q: html raw = %q, want %q", testCase.src, blocks[0].Raw, testCase.raw)
		}
		if got := referenceShape(blocks[1:]); got != testCase.after {
			t.Errorf("%q: blocks after html = %s, want %s", testCase.src, got, testCase.after)
		}
	}
}

// pi v1.10.0 (23b38e60d) marked 18 block html rule: type 1 starts with
// `<(script|pre|style|textarea)[\s>]` using JavaScript's `\s` (which
// includes NBSP, form feed and vertical tab, and a newline after the tag
// name), so `<pre` at EOF is a paragraph while `<pre\n` is an unclosed type 1
// block; type 6 starts only with ` +`, `\n` or `/?>` after the tag name.
func TestHTMLBlockTypeWhitespaceAndEOF(t *testing.T) {
	for _, testCase := range []struct{ src, want string }{
		{"<pre", `p:"<pre"`},
		{"<pre\n", "html"},
		{"<pre\u00a0x\n", "html"},
		{"<pre\fx\n", "html"},
		{"<script\u000b\n", "html"},
		{"<pre\n\nx\n", "html"},
		{"<div", `p:"<div"`},
		{"<div\n", "html"},
	} {
		if got := referenceShape(Lex(testCase.src)); got != testCase.want {
			t.Errorf("%q: got %s, want %s", testCase.src, got, testCase.want)
		}
	}
}

// TestHTMLBlockClosingTokenIsCaseInsensitive: the reference matches type 1 with
// the `i` flag, so `</PRE>` closes `<pre>`.
func TestHTMLBlockClosingTokenIsCaseInsensitive(t *testing.T) {
	blocks := Lex("<PRE>\ncode\n</PRE>\nafter\n")
	if len(blocks) != 2 || blocks[0].Kind != BlockHTML {
		t.Fatalf("blocks = %v, want html then paragraph", blockKinds(blocks))
	}
	if want := "<PRE>\ncode\n</PRE>\n"; blocks[0].Raw != want {
		t.Fatalf("html raw = %q, want %q", blocks[0].Raw, want)
	}
	if got, want := referenceShape(blocks[1:]), `p:"after"`; got != want {
		t.Fatalf("blocks after html = %s, want %s", got, want)
	}
}

// TestHTMLBlockRawTrimsTrailingBlankLines: marked 18.0.11's html tokenizer
// stores `te(match)`, which drops the trailing blank pieces when two or more
// follow the last content line, and advances by the trimmed raw's length, so
// the dropped newlines lex again as a space token. The port kept every
// newline in the raw: `<!-- c -->\n\nx` gave a raw ending in "\n" where the
// reference's ends at `-->`.
func TestHTMLBlockRawTrimsTrailingBlankLines(t *testing.T) {
	for _, testCase := range []struct {
		src  string
		raw  string
		next string
	}{
		// Type 6: the blank line that ends the block is dropped, so its
		// newlines become the space token.
		{"<div>\na\n\nb\n", "<div>\na", `space | p:"b"`},
		{"<div>\na\n\t\nb\n", "<div>\na", `space | p:"b"`},
		{"<div>\na\n", "<div>\na\n", ""},
		// Type 2: the comment's `(\n+|$)` tail is trimmed the same way.
		{"<!-- c -->\n\nx\n", "<!-- c -->", `space | p:"x"`},
		{"<!-- c -->\nx\n", "<!-- c -->\n", `p:"x"`},
		{"<!-- c -->\n  \nx\n", "<!-- c -->\n", `space | p:"x"`},
		// An unclosed type 1 block runs to the end and trims there too.
		{"<pre>\nx\n\n", "<pre>\nx", `space`},
	} {
		blocks := Lex(testCase.src)
		if len(blocks) == 0 || blocks[0].Kind != BlockHTML {
			t.Fatalf("%q: blocks = %v, want html first", testCase.src, blockKinds(blocks))
		}
		if blocks[0].Raw != testCase.raw {
			t.Errorf("%q: html raw = %q, want %q", testCase.src, blocks[0].Raw, testCase.raw)
		}
		if got := referenceShape(blocks[1:]); got != testCase.next {
			t.Errorf("%q: blocks after html = %s, want %s", testCase.src, got, testCase.next)
		}
	}
}

// Reference: pi v1.5.0 (f9a26365) marked 18.0.11, which upstream
// packages/tui/src/components/markdown.ts lexes with. Its paragraph rule has
// two html alternatives: the block-start one accepts any type-6 tag while the
// continuation (inside the `paragraph` alternation repeated per line) is
// `</?(?:tag)(?: +|\n|/?>)|<(?:script|pre|style|textarea|!--)`, so a tag that
// neither opens a type-1..6 block nor is one of the named ones does NOT
// interrupt a paragraph. A7 HTML (`<br>`, `<span>`) continues the paragraph's
// text.
func TestTypeSevenHTMLDoesNotInterruptParagraph(t *testing.T) {
	for _, testCase := range []struct {
		src  string
		want string
	}{
		{"a\n<br>\nb\n", `p:"a\n<br>\nb"`},
		{"a\n<span>x</span>\nb\n", `p:"a\n<span>x</span>\nb"`},
		// The full reference behavior of the completing bytes:
		{"a\n<div>\nb\n", `p:"a" | html`},
		{"a\n<!-- c -->\nb\n", `p:"a" | html | p:"b"`},
		// Control: after a blank line the paragraph is over, so the same tag
		// starts a block.
		{"a\n\n<br>\n", `p:"a" | space | html`},
	} {
		if got := referenceShape(Lex(testCase.src)); got != testCase.want {
			t.Errorf("%q:\n got %s\nwant %s", testCase.src, got, testCase.want)
		}
	}
}

// marked 18.0.11 lexes the whole HTML block type with a single regex carrying
// the `i` flag (`block.html = ... <!\[CDATA\[ ... ), "i"`), so the CDATA opener
// is case-insensitive like the <script>/<pre> alternative beside it. pier's
// htmlBlockCloser matched it with hasPrefixFold but isHTMLBlockStart, which
// decides whether the line is HTML at all, compared "<![CDATA[" exactly, so a
// lowercase opener fell through to a paragraph (D821).
func TestHTMLBlockCDATAOpenerIsCaseInsensitive(t *testing.T) {
	for _, opener := range []string{"<![CDATA[", "<![cdata[", "<![Cdata[", "<![CDATa["} {
		src := opener + "x]]>\n" + "after\n"
		blocks := Lex(src)
		if got := referenceShape(blocks); got != `html | p:"after"` {
			t.Fatalf("%q:\n got %s\nwant html | p:\"after\"", opener, got)
		}
	}
}
