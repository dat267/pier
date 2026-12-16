package markdown

import (
	"reflect"
	"testing"
)

// pi v1.4.0 markdown.ts tokenizeInlineLatex accepts inline double-dollar math
// as well as single dollars, and applies JS whitespace and newline rules.
func TestInlineDollarDelimitersMatchUpstream(t *testing.T) {
	for _, item := range []struct {
		input string
		want  []Inline
	}{
		{"a $$x$$ b", []Inline{{Kind: InlineText, Text: "a "}, {Kind: InlineLatex, Raw: "$$x$$", Text: "x"}, {Kind: InlineText, Text: " b"}}},
		{"$$ x $$", []Inline{{Kind: InlineLatex, Raw: "$$ x $$", Text: " x "}}},
		{"$$x+1", []Inline{{Kind: InlineLatex, Raw: "$$x+1", Text: "x+1", Pending: true}}},
		{"$x\ny$", []Inline{{Kind: InlineText, Text: "$x\ny$"}}},
		{"$x+\ny$", []Inline{{Kind: InlineText, Text: "$x+\ny$"}}},
		{"$\u0085x$", []Inline{{Kind: InlineLatex, Raw: "$\u0085x$", Text: "\u0085x"}}},
		{"$\ufeffx$", []Inline{{Kind: InlineText, Text: "$\ufeffx$"}}},
		{"$x\u0085$", []Inline{{Kind: InlineLatex, Raw: "$x\u0085$", Text: "x\u0085"}}},
		{"$x\ufeff$", []Inline{{Kind: InlineText, Text: "$x\ufeff$"}}},
		// The identifier/currency suffix is one JS code unit, not one UTF-8 byte
		// or one arbitrary rune (pi 4a080252 markdown.ts tokenizeInlineLatex).
		{"$Xπ$word", []Inline{{Kind: InlineText, Text: "$Xπ$word"}}},
		{"$X中$word", []Inline{{Kind: InlineText, Text: "$X中$word"}}},
		{"$X\u0085$word", []Inline{{Kind: InlineText, Text: "$X\u0085$word"}}},
		{"$X+$word", []Inline{{Kind: InlineText, Text: "$X+$word"}}},
		{"$X😀$word", []Inline{{Kind: InlineLatex, Raw: "$X😀$", Text: "X😀"}, {Kind: InlineText, Text: "word"}}},
		{"$Xππ$word", []Inline{{Kind: InlineLatex, Raw: "$Xππ$", Text: "Xππ"}, {Kind: InlineText, Text: "word"}}},
		{"$xπ$word", []Inline{{Kind: InlineLatex, Raw: "$xπ$", Text: "xπ"}, {Kind: InlineText, Text: "word"}}},
		{"$Xπ$", []Inline{{Kind: InlineLatex, Raw: "$Xπ$", Text: "Xπ"}}},
	} {
		if got := ParseInline(item.input); !reflect.DeepEqual(got, item.want) {
			t.Errorf("ParseInline(%q) = %+v, want %+v", item.input, got, item.want)
		}
	}
}

// pi v1.4.0 packages/tui/src/components/markdown.ts tokenizeInlineLatex and
// findClosingDelimiter handle both backslash delimiter pairs, reject empty or
// multiline completed spans, and skip escaped closing delimiters.
func TestInlineBackslashLatexMatchesUpstream(t *testing.T) {
	for _, item := range []struct {
		input string
		want  []Inline
	}{
		{`a \[x+1\] b`, []Inline{{Kind: InlineText, Text: "a "}, {Kind: InlineLatex, Raw: `\[x+1\]`, Text: "x+1"}, {Kind: InlineText, Text: " b"}}},
		{`\[x`, []Inline{{Kind: InlineLatex, Raw: `\[x`, Text: "x", Pending: true}}},
		{`\[\]`, []Inline{{Kind: InlineEscape, Raw: `\[`, Text: "["}, {Kind: InlineEscape, Raw: `\]`, Text: "]"}}},
		{`\(\)`, []Inline{{Kind: InlineEscape, Raw: `\(`, Text: "("}, {Kind: InlineEscape, Raw: `\)`, Text: ")"}}},
		{`\(a\\)b\)`, []Inline{{Kind: InlineLatex, Raw: `\(a\\)b\)`, Text: `a\\)b`}}},
		{"\\(a\nb\\)", []Inline{{Kind: InlineEscape, Raw: `\(`, Text: "("}, {Kind: InlineText, Text: "a\nb"}, {Kind: InlineEscape, Raw: `\)`, Text: ")"}}},
	} {
		if got := ParseInline(item.input); !reflect.DeepEqual(got, item.want) {
			t.Errorf("ParseInline(%q) = %+v, want %+v", item.input, got, item.want)
		}
	}
}

// pi v1.6.1 markdown.ts (#12389): a "$" before a digit, such as "+$50", is
// currency, not a pending formula, so the paragraph stays Markdown.
func TestUnclosedDollarBeforeDigitIsNotPendingMath(t *testing.T) {
	for _, source := range []string{"costs +$50 \\frac{a}{b} and more", "price $5 + x^2"} {
		want := []Inline{{Kind: InlineText, Text: source}}
		if got := ParseInline(source); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseInline(%q) = %+v, want %+v", source, got, want)
		}
	}
}
