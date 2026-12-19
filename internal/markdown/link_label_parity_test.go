package markdown

import (
	"reflect"
	"testing"
)

// Marked's outputLink rejects an outer hyperlink when parsing its label emits
// another explicit hyperlink. An image in the label is still allowed.
func TestLinkLabelsDoNotNestHyperlinks(t *testing.T) {
	inner := Inline{Kind: InlineLink, Text: "x", Dest: "inner", Children: []Inline{{Kind: InlineText, Text: "x"}}}
	want := []Inline{{Kind: InlineText, Text: "["}, inner, {Kind: InlineText, Text: "](outer)"}}
	if got := ParseInline("[[x](inner)](outer)"); !reflect.DeepEqual(got, want) {
		t.Errorf("nested hyperlinks = %+v, want %+v", got, want)
	}
	image := Inline{Kind: InlineImage, Text: "x", Dest: "image", Children: []Inline{{Kind: InlineText, Text: "x"}}}
	want = []Inline{{Kind: InlineLink, Text: "![x](image)", Dest: "outer", Children: []Inline{image}}}
	if got := ParseInline("[![x](image)](outer)"); !reflect.DeepEqual(got, want) {
		t.Errorf("linked image = %+v, want %+v", got, want)
	}
}

// pi v1.4.0 markdown.ts uses Marked 18's outputLink, which unescapes square
// brackets in labels before recursively parsing their inline content.
func TestLinkLabelsUnescapeSquareBrackets(t *testing.T) {
	for _, item := range []struct {
		input string
		kind  InlineKind
	}{
		{`[a\[b\]](url)`, InlineLink},
		{`![a\[b\]](url)`, InlineImage},
	} {
		want := []Inline{{Kind: item.kind, Text: "a[b]", Dest: "url", Children: []Inline{{Kind: InlineText, Text: "a[b]"}}}}
		if got := ParseInline(item.input); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseInline(%q) = %+v, want %+v", item.input, got, want)
		}
	}
}

// TestLinkLabelUsesFullUnicodeCaseMapping pins normalizeLinkLabel against the
// reference's `toLowerCase().replace(/\s+/g, ' ')`. JavaScript lowercases with
// full Unicode case mapping, which expands U+0130 "İ" to "i" plus a combining
// dot (two code points); Go's unicode.ToLower applies the simple mapping and
// yields a single "i". With the simple mapping `[x][i]` resolved against a
// `[İ]:` definition here, and the reference leaves it as text. Latin-1 and
// Greek match under both mappings, so only the expansion shows the difference.
func TestLinkLabelUsesFullUnicodeCaseMapping(t *testing.T) {
	if got := normalizeLinkLabel("İ"); got != "i\u0307" {
		t.Fatalf("normalizeLinkLabel(İ) = %q, want %q (full case mapping)", got, "i\u0307")
	}
	if got := normalizeLinkLabel("i"); got != "i" {
		t.Fatalf("normalizeLinkLabel(i) = %q, want %q", got, "i")
	}
	// Whitespace still collapses to one space, and is not trimmed, as the
	// reference's replace does.
	if got := normalizeLinkLabel("  A \t B  "); got != " a b " {
		t.Fatalf("normalizeLinkLabel whitespace = %q, want %q", got, " a b ")
	}
	// The resolution the mapping decides: a plain "i" reference must not match
	// an "İ" definition, while "İ" itself must.
	blocks, defs := collectDefinitions(Lex("[x][i]\n\n[İ]: /u"), nil)
	parseInlines(blocks, &inlineState{links: linksFor(defs)})
	want := []Inline{{Kind: InlineText, Text: "[x][i]"}}
	if got := blocks[0].Inlines; !reflect.DeepEqual(got, want) {
		t.Fatalf("[x][i] inlines = %+v, want %+v (must not resolve against [İ])", got, want)
	}
	blocks, defs = collectDefinitions(Lex("[x][İ]\n\n[İ]: /u"), nil)
	parseInlines(blocks, &inlineState{links: linksFor(defs)})
	want = []Inline{{Kind: InlineLink, Text: "x", Dest: "/u", Children: []Inline{{Kind: InlineText, Text: "x"}}}}
	if got := blocks[0].Inlines; !reflect.DeepEqual(got, want) {
		t.Fatalf("[x][İ] inlines = %+v, want %+v", got, want)
	}
}

// D740: the label is lowercased before its whitespace is collapsed. The
// reference is `t[1].toLowerCase().replace(/\s+/g, " ")` (marked.esm.js, def and
// reflink), and the order is observable because lowercasing Greek sigma depends
// on whether it ends a word: collapsing first turns U+FEFF into a space, which
// makes a sigma before it word-final and yields the final form ς. Lowercasing
// first sees the original neighbours and yields σ.
func TestLinkLabelLowercasesBeforeCollapsingWhitespace(t *testing.T) {
	for _, testCase := range []struct{ label, want string }{
		// Reference: "aΣ\ufeffb".toLowerCase() is "aσb" (the BOM is not a word
		// boundary), then the BOM collapses to a space.
		{"aΣ\ufeffb", "aσ b"},
		{"İZΣ\ufeffB", "i\u0307zσ b"},
		// A sigma that does end the word still takes the final form.
		{"aΣ", "aς"},
		{"Σ\ufeffΣ", "σ ς"},
	} {
		if got := normalizeLinkLabel(testCase.label); got != testCase.want {
			t.Fatalf("normalizeLinkLabel(%q) = %q, want %q", testCase.label, got, testCase.want)
		}
	}
}

// TestRefLinkLabelBackticksPreferAnImmediateBracket pins marked 18.0.11's
// reflink label rule (pi v1.10.0 23b38e60d markdown.ts): two or more backticks
// directly before `][` close the label even when a later backtick run exists.
func TestRefLinkLabelBackticksPreferAnImmediateBracket(t *testing.T) {
	blocks, defs := collectDefinitions(Lex("[a``][x] `z`\n\n[x]: /u\n"), nil)
	parseInlines(blocks, &inlineState{links: linksFor(defs)})
	var inlines []Inline
	for _, b := range blocks {
		if b.Kind == BlockParagraph {
			inlines = b.Inlines
			break
		}
	}
	if len(inlines) == 0 || inlines[0].Kind != InlineLink || inlines[0].Text != "a``" || inlines[0].Dest != "/u" {
		t.Fatalf("inlines = %+v, want link a`` to /u", inlines)
	}
}
