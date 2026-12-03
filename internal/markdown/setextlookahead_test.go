package markdown

import "testing"

// Reference: pi v1.5.0 (f9a26365) marked 18.0.11, which upstream
// packages/tui/src/components/markdown.ts lexes with. Its lheading rule is
// ^(?! (any-list|block code|fence|quote|heading|html-open|delimiter-row))
// ((?:.|\n(?! same alternation))+?)\n {0,3}(=+|-+) *(?:\n+|$) — the paragraph
// only becomes a heading after lines marked's lheading continuation accepts:
//
//  2. b        any ordered number, not only 1, blocks the conversion
//     | - |       a delimiter-row-shaped first line blocks the conversion
//
// When the conversion is blocked, the paragraph rule lexes the same lines and
// no underline interrupts it; `x\n2. b\n---` still ends before `2. b` because
// those two lines have gfmTable's shape (blocktokens_parity_test.go).
func TestSetextUnderlineFollowsTheLHeadingLookahead(t *testing.T) {
	for _, testCase := range []struct {
		src  string
		want string
	}{
		// The tracker's first case: the whole pair stays a paragraph.
		{"| - |\n===\n", `p:"| - |\n==="`},
		{"||| - |||\n===\n", `p:"||| - |||\n==="`},
		// The tracker's second case: the paragraph stops before "10. a" (its
		// line and the dashes have gfmTable's shape), which is a list on its
		// own, and the dashes are a rule.
		{"| x |\n10. a\n---\n", `p:"| x |" | ol[(p:"a")] | hr`},
		// A bullet line blocks the same way.
		{"| x |\n- a\n---\n", `p:"| x |" | ul[(p:"a")] | hr`},
		{"a\n2. b\n---\n", `p:"a" | ol[(p:"b")] | hr`},
		// Controls: without a list line the underline still makes a heading.
		{"text\nmore\n---\n", `h2:"text\nmore"`},
		{"| a | b |\n===\n", `h1:"| a | b |"`},
		{"|| x ||\n===\n", `h1:"|| x ||"`},
		{"x\ny\n---\n", `h2:"x\ny"`},
		// An interrupted paragraph cannot take the underline: the list wins.
		{"a\n1. b\n---\n", `p:"a" | ol[(p:"b")] | hr`},

		// The lheading text alternation is `(?:.|\n(?!...))+?`, and JavaScript's
		// `.` stops at U+2028 and U+2029 as well as LF, so a would-be heading
		// line holding either character is not text the rule can match and the
		// underline cannot make a heading. The port's lookahead had no such
		// check, so it converted the paragraph and dropped the character (D635).
		{"\u2028\n===\n", `p:"\u2028\n==="`},
		{"x\u2028\n===\n", `p:"x\u2028\n==="`},
		{"a\u2028b\n===\n", `p:"a\u2028b\n==="`},
		{"a\u2029b\n---\n", `p:"a\u2029b" | hr`},
		{"a\nb\u2028c\n===\n", `p:"a\nb\u2028c\n==="`},
		{"\u2028\n-\n===\n", `p:"\u2028\n-\n==="`},
		// Controls: the same shapes without the character still convert.
		{"x\n===\n", `h1:"x"`},
		{"a\nb\n===\n", `h1:"a\nb"`},

		// The paragraph rule's heading alternative is ` {0,3}#{1,6}(?:\s|$)`
		// with JavaScript's `\s`, so a `#` run followed by U+2028 or U+2029
		// interrupts a paragraph even though the heading rule itself then fails
		// (its `.*` cannot cross the character). The port tested the heading
		// tokenizer, which rejects the line, so it merged it into the paragraph
		// (D635).
		{"a\n###### \u2028\n", `p:"a" | p:"###### \u2028"`},
		{"a\n# \u2029\n", `p:"a" | p:"# \u2029"`},

		// The paragraph rule's stop is `\n(?![ \t]+\n)`, so a whitespace-only
		// line ends a paragraph only when a newline follows it. The last line of
		// the input has none, so it stays inside the paragraph: a blockquote
		// closes its inner text without the trailing newline, and `> b\n>   `
		// is one paragraph "b\n  " rather than a paragraph and a space token
		// (D635).
		{"b\n  ", `p:"b\n  "`},
		{"b\n\t", `p:"b\n\t"`},
		{"b\n  \n", `p:"b" | space`},
	} {
		if got := referenceShape(Lex(testCase.src)); got != testCase.want {
			t.Errorf("%q:\n got %s\nwant %s", testCase.src, got, testCase.want)
		}
	}
}

// Reference: pi v1.5.2 (b4afdddf) marked 18.0.11, whose lheading lookahead's
// delimiter-row alternative is ` {0,3}\|?(?:[:\- ]*\|)+[\:\- ]*(?:\n|$)`: every
// unit ends in a pipe, so a line of colons, dashes and spaces alone does not
// veto the heading. The port used to treat any such tail as delimiter shaped,
// which dropped the heading: `a\n: \n---` stayed three blocks.
func TestSetextHeadingSurvivesAPipeLessDelimiterLikeLine(t *testing.T) {
	for _, testCase := range []struct {
		src  string
		want string
	}{
		{"a\n: \n---\n", `h2:"a\n:"`},
		{"a\n::\n---\n", `h2:"a\n::"`},
		{"a\n - \n---\n", `h2:"a" | hr`},
		// A pipe anywhere in the tail keeps the veto.
		{"a\n| |\n---\n", `p:"a" | p:"| |" | hr`},
		{"a\n:|\n---\n", `p:"a" | p:":|" | hr`},
		{"a\n |\n---\n", `p:"a" | p:" |" | hr`},
		{"a\n-|-\n---\n", `p:"a" | p:"-|-" | hr`},
		// A delimiter-shaped first line still blocks the conversion.
		{"| - |\n===\n", `p:"| - |\n==="`},
	} {
		if got := referenceShape(Lex(testCase.src)); got != testCase.want {
			t.Errorf("%q:\n got %s\nwant %s", testCase.src, got, testCase.want)
		}
	}
}
