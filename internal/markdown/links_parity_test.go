package markdown

import (
	"reflect"
	"strings"
	"testing"
)

// Reference: pi v1.5.0 (f9a26365) renders highlight-independent Markdown through
// Marked 18.0.11 (packages/tui/src/components/markdown.ts), so a link
// definition, its label normalization and the reference forms a document may use
// resolve exactly as Marked's `def`/`ref` rules do. The expectations below were
// captured from the pinned Marked by the differential harness described in the
// audit notes and are limited to the drawing-relevant projection.
//
// The previous corpus had no definition or reference-link case at all, which is
// why internal/markdown/links.go was the least-covered file in the package.
func TestReferenceLinkResolutionMatchesMarked(t *testing.T) {
	// Source normalizes CRLF and tabs before lexing, as markdown.ts does.
	normalize := func(src string) string {
		src = strings.ReplaceAll(src, "\r\n", "\n")
		src = strings.ReplaceAll(src, "\r", "\n")
		return strings.ReplaceAll(src, "\t", "   ")
	}
	for _, test := range []struct{ source, want string }{
		{"[a]: /url\n\n[a]\n", `[{"type":"space"},{"text":"[a]","tokens":[{"href":"/url","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"}]`},
		{"[A]: /url\n\n[a]\n", `[{"type":"space"},{"text":"[a]","tokens":[{"href":"/url","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"}]`},
		{"[ a ]: /url\n\n[a]\n", `[{"type":"space"},{"text":"[a]","tokens":[{"text":"[a]","type":"text"}],"type":"paragraph"}]`},
		{"[a]: <>\n\n[a]\n", `[{"type":"space"},{"text":"[a]","tokens":[{"href":"","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"}]`},
		{"[a]: /url \"t\"\n\n[a]\n", `[{"type":"space"},{"text":"[a]","tokens":[{"href":"/url","text":"a","title":"t","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"}]`},
		{"[a]: /url\n\"title\"\n\n[a]\n", `[{"type":"space"},{"text":"[a]","tokens":[{"href":"/url","text":"a","title":"title","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"}]`},
		{"[a]: /url\n[b]: /b\n\n[a] [b]\n", `[{"type":"space"},{"text":"[a] [b]","tokens":[{"href":"/url","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"},{"text":" ","type":"text"},{"href":"/b","text":"b","tokens":[{"text":"b","type":"text"}],"type":"link"}],"type":"paragraph"}]`},
		{"[a]: /first\n[a]: /second\n\n[a]\n", `[{"type":"space"},{"text":"[a]","tokens":[{"href":"/first","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"}]`},
		{"[a][]\n\n[a]: /url\n", `[{"text":"[a][]","tokens":[{"href":"/url","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"},{"type":"space"}]`},
		{"[a][b]\n\n[b]: /url\n", `[{"text":"[a][b]","tokens":[{"href":"/url","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"},{"type":"space"}]`},
		{"![img]\n\n[img]: /i.png\n", `[{"text":"![img]","tokens":[{"href":"/i.png","text":"img","tokens":[{"text":"img","type":"text"}],"type":"image"}],"type":"paragraph"},{"type":"space"}]`},
		{"![img][]\n\n[img]: /i.png \"t\"\n", `[{"text":"![img][]","tokens":[{"href":"/i.png","text":"img","title":"t","tokens":[{"text":"img","type":"text"}],"type":"image"}],"type":"paragraph"},{"type":"space"}]`},
		{"[a]: /url\n\n[a]\n[b]\n", `[{"type":"space"},{"text":"[a]\n[b]","tokens":[{"href":"/url","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"},{"text":"\n[b]","type":"text"}],"type":"paragraph"}]`},
		{"[a]: /url  x\n\n[a]\n", `[{"text":"[a]: /url  x","tokens":[{"text":"[a]: /url  x","type":"text"}],"type":"paragraph"},{"type":"space"},{"text":"[a]","tokens":[{"text":"[a]","type":"text"}],"type":"paragraph"}]`},
		{"[a]: /ur l\n\n[a]\n", `[{"text":"[a]: /ur l","tokens":[{"text":"[a]: /ur l","type":"text"}],"type":"paragraph"},{"type":"space"},{"text":"[a]","tokens":[{"text":"[a]","type":"text"}],"type":"paragraph"}]`},
		{"> [a]: /url\n\n> [a]\n", `[{"text":"[a]: /url","tokens":[],"type":"blockquote"},{"type":"space"},{"text":"[a]","tokens":[{"text":"[a]","tokens":[{"href":"/url","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"}],"type":"blockquote"}]`},
		{"- [a]: /url\n\n[a]\n", `[{"items":[{"text":"[a]: /url","tokens":[],"type":"list_item"}],"type":"list"},{"type":"space"},{"text":"[a]","tokens":[{"href":"/url","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"}]`},
		{"# [a]: /url\n\n[a]\n", `[{"depth":1,"text":"[a]: /url","tokens":[{"text":"[a]: /url","type":"text"}],"type":"heading"},{"type":"space"},{"text":"[a]","tokens":[{"text":"[a]","type":"text"}],"type":"paragraph"}]`},
		{"```\n[a]: /url\n```\n\n[a]\n", `[{"raw":"` + "`" + `` + "`" + `` + "`" + `\n[a]: /url\n` + "`" + `` + "`" + `` + "`" + `","text":"[a]: /url","type":"code"},{"type":"space"},{"text":"[a]","tokens":[{"text":"[a]","type":"text"}],"type":"paragraph"}]`},
		{"    [a]: /url\n\n[a]\n", `[{"raw":"    [a]: /url","text":"[a]: /url","type":"code"},{"type":"space"},{"text":"[a]","tokens":[{"text":"[a]","type":"text"}],"type":"paragraph"}]`},
		{"[a*em][r]\n\n[r]: /u\n", `[{"text":"[a*em][r]","tokens":[{"href":"/u","text":"a*em","tokens":[{"text":"a*em","type":"text"}],"type":"link"}],"type":"paragraph"},{"type":"space"}]`},
		{"[a]: /url?q=1&r=2\n\n[a]\n", `[{"type":"space"},{"text":"[a]","tokens":[{"href":"/url?q=1&r=2","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"}]`},
		{"[a]: /u\\*rl\n\n[a]\n", `[{"type":"space"},{"text":"[a]","tokens":[{"href":"/u*rl","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"}]`},
		{"[&amp;]: /u\n\n[&]\n", `[{"type":"space"},{"text":"[&]","tokens":[{"text":"[&]","type":"text"}],"type":"paragraph"}]`},
		{"[a]b]: /url\n\n[a]b]\n", `[{"text":"[a]b]: /url","tokens":[{"text":"[a]b]: /url","type":"text"}],"type":"paragraph"},{"type":"space"},{"text":"[a]b]","tokens":[{"text":"[a]b]","type":"text"}],"type":"paragraph"}]`},
		{"text [a] more\n\n[a]: /u\n", `[{"text":"text [a] more","tokens":[{"text":"text ","type":"text"},{"href":"/u","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"},{"text":" more","type":"text"}],"type":"paragraph"},{"type":"space"}]`},
		{"[a]: /url\r\n\r\n[a]\r\n", `[{"type":"space"},{"text":"[a]","tokens":[{"href":"/url","text":"a","tokens":[{"text":"a","type":"text"}],"type":"link"}],"type":"paragraph"}]`},
	} {
		got := stableValue(projectBlocks(withoutLinkDefs(goldenBlocks(normalize(test.source)))))
		if got != test.want {
			t.Errorf("%q\n got %s\nwant %s", test.source, got, test.want)
		}
	}
}

// withoutLinkDefs drops definition blocks: Marked emits a `def` token that has
// no rendering, and the expectations below record only drawing-relevant blocks.
func withoutLinkDefs(blocks []*Block) []*Block {
	out := make([]*Block, 0, len(blocks))
	for _, block := range blocks {
		if block.Kind == BlockLinkDef {
			continue
		}
		block.Blocks = withoutLinkDefs(block.Blocks)
		out = append(out, block)
	}
	return out
}

// pi 4a080252 packages/tui/src/components/markdown.ts delegates links to
// Marked 18.0.11. Balanced URL parentheses belong to the destination, while
// parentheses inside angle destinations and quoted titles do not close links.
func TestInlineLinkParenthesesMatchUpstream(t *testing.T) {
	for _, item := range []struct {
		input string
		dest  string
		title string
	}{
		{"[doc](https://example.invalid/a(b)c)", "https://example.invalid/a(b)c", ""},
		{"[doc](https://example.invalid/a(b(c)d)e)", "https://example.invalid/a(b(c)d)e", ""},
		{"[doc](<https://example.invalid/a(b>)", "https://example.invalid/a(b", ""},
		{"[doc](https://example.invalid/a \"title (open\")", "https://example.invalid/a", "title (open"},
		{"[doc](https://example.invalid/a(b)c \"title ) close\")", "https://example.invalid/a(b)c", "title ) close"},
		{"[doc](https://example.invalid/plain)", "https://example.invalid/plain", ""},
	} {
		want := []Inline{{Kind: InlineLink, Text: "doc", Dest: item.dest, Title: item.title, Children: []Inline{{Kind: InlineText, Text: "doc"}}}}
		if got := ParseInline(item.input); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseInline(%q) = %+v, want %+v", item.input, got, want)
		}
	}
}

// TestLinkLabelSkipsCodeSpans covers the label scan. Marked's `link` rule skips a
// code span while looking for the closing `]`, so a bracket inside backticks does
// not end the label: `[a` + "`" + `]` + "`" + `](b)` links to b. The port counted
// every bracket, so the label closed early, the link was lost and the pieces were
// emitted as text. Expectations captured from the pinned Marked 18.0.11 through
// the markdown.ts parser setup.
func TestLinkLabelSkipsCodeSpans(t *testing.T) {
	text := func(s string) Inline { return Inline{Kind: InlineText, Text: s} }
	code := func(s string) Inline { return Inline{Kind: InlineCode, Text: s} }
	link := func(label, dest string, children ...Inline) []Inline {
		return []Inline{{Kind: InlineLink, Text: label, Dest: dest, Children: children}}
	}
	for _, testCase := range []struct {
		source string
		want   []Inline
	}{
		{"[a`]`](b)", link("a`]`", "b", text("a"), code("]"))},
		{"[a`b]c`d](e)", link("a`b]c`d", "e", text("a"), code("b]c"), text("d"))},
		{"[`](`](x)", link("`](`", "x", code("]("))},
		{"[a`[`](b)", link("a`[`", "b", text("a"), code("["))},
		{"[a`(`](b)", link("a`(`", "b", text("a"), code("("))},
		{"[a`]`b](c)", link("a`]`b", "c", text("a"), code("]"), text("b"))},
		// A real bracket still closes the label, and a doubled run is one span.
		{"[a[b]c](d)", link("a[b]c", "d", text("a[b]c"))},
		{"[a``]``b](c)", link("a``]``b", "c", text("a"), code("]"), text("b"))},
		// Marked's label regex cannot skip an unmatched backtick, so the link
		// does not form. Its special alternative accepts two or more backticks
		// directly before the closing bracket, and its code-span skip consumes
		// the next run whatever its length.
		{"[a`b](c)", []Inline{text("[a`b](c)")}},
		{"[a``b](c)", []Inline{text("[a``b](c)")}},
		{"[a``](c)", link("a``", "c", text("a``"))},
		{"[a`b``](c)", link("a`b``", "c", text("a`b``"))},
		{"[a``]b`](u)", link("a``]b`", "u", text("a``]b`"))},
		{"[a`b]``c](u)", link("a`b]``c", "u", text("a`b]``c"))},
	} {
		if got := ParseInline(testCase.source); !reflect.DeepEqual(got, testCase.want) {
			t.Errorf("ParseInline(%q) = %+v, want %+v", testCase.source, got, testCase.want)
		}
	}
}
