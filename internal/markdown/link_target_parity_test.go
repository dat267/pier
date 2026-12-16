package markdown

import (
	"reflect"
	"testing"
)

// pi v1.5.0 (f9a26365) packages/tui/src/components/markdown.ts delegates
// inline links to marked 18.0.11, whose `link` rule is
// `^!?\[(label)\]\(\s*(href)(?:(?:[ \t]+(?:\n[ \t]*)?|\n[ \t]*)(title))?\s*\)`
// with `href = <(?:\\.|[^\n<>\\])+>|[^ \t\n\x00-\x1f]+|(?=\))` and
// `title = "(?:\\"?|[^"\\])*"|'(?:\\'?|[^'\\])*'|\((?:\\\)?|[^)\\])*\)`.
// A target that does not match leaves the whole text literal.
func TestInlineLinkTargetMatchesMarkedGrammar(t *testing.T) {
	for _, item := range []struct {
		input string
		dest  string
		title string
	}{
		{"[t](u)", "u", ""},
		{"[t]( u )", "u", ""},
		{"[t](u \"T\")", "u", "T"},
		{"[t](u 'T')", "u", "T"},
		{"[t](u (T))", "u", "T"},
		{"[t](u 'a\\'b')", "u", "a'b"},
		{"[t](u\n\"T\")", "u", "T"},
		{"[t](<u v>)", "u v", ""},
		{"[t](<u v> \"T\")", "u v", "T"},
		{"[t](<u\\>v>)", "u>v", ""},
		{"[t](<>)", "", ""},
		{"[t]()", "", ""},
		{"[t]( )", "", ""},
		{"[t](u*)", "u*", ""},
		// Tokenizer.link trims with JavaScript's trim(): U+0085 is part of the
		// destination, U+FEFF is whitespace (pi v1.6.0, faac5858, marked 18.0.11).
		{"[t](\u0085u\u0085)", "\u0085u\u0085", ""},
		{"[t](u\u0085\"T\")", "u\u0085\"T\"", ""},
		{"[t](\ufeffu\ufeff)", "u", ""},
		{"[t](u \"T\"\ufeff)", "u", "T"},
	} {
		want := []Inline{{Kind: InlineLink, Text: "t", Dest: item.dest, Title: item.title, Children: []Inline{{Kind: InlineText, Text: "t"}}}}
		if got := ParseInline(item.input); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseInline(%q) = %+v, want %+v", item.input, got, want)
		}
	}
}

// The same grammar rejects a destination with whitespace and a title that is
// not quoted or parenthesized. Pier used to accept both, which turned
// `[docs](https://x/a b)` into a link and dropped ` b` from the rendering.
func TestInlineLinkTargetRejectsUnquotedTitle(t *testing.T) {
	html := func(text string) Inline { return Inline{Kind: InlineHTML, Text: text} }
	for _, tc := range []struct {
		input string
		want  []Inline
	}{
		{"[t](u v)", []Inline{{Kind: InlineText, Text: "[t](u v)"}}},
		{"[t](u \\ v)", []Inline{{Kind: InlineText, Text: "[t](u \\ v)"}}},
		{"[t](<u v>undefined)", []Inline{{Kind: InlineText, Text: "[t]("}, html("<u v>"), {Kind: InlineText, Text: "undefined)"}}},
		{"[t](<u v>T)", []Inline{{Kind: InlineText, Text: "[t]("}, html("<u v>"), {Kind: InlineText, Text: "T)"}}},
		{"[a](<b>c)", []Inline{{Kind: InlineText, Text: "[a]("}, html("<b>"), {Kind: InlineText, Text: "c)"}}},
		{"[t](u\nv)", []Inline{{Kind: InlineText, Text: "[t](u\nv)"}}},
		{"[t](u \"a\"b\")", []Inline{{Kind: InlineText, Text: "[t](u \"a\"b\")"}}},
		// The title group needs its separator: with an angle destination and
		// none, the href backtracks to the bare class, which then fails
		// Tokenizer.link's start/end-angle-bracket check, so marked emits text
		// (pi v1.10.0 23b38e60d marked 18.0.11 `link` rule).
		{"[t](<u>\"v\")", []Inline{{Kind: InlineText, Text: "[t]("}, html("<u>"), {Kind: InlineText, Text: "\"v\")"}}},
		{"[t](<u>'v')", []Inline{{Kind: InlineText, Text: "[t]("}, html("<u>"), {Kind: InlineText, Text: "'v')"}}},
	} {
		if got := ParseInline(tc.input); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ParseInline(%q) = %+v, want %+v", tc.input, got, tc.want)
		}
	}
}

// pi v1.10.0 (23b38e60d) marked 18 `rules.ts` link rule: the angle href
// alternative is `<(?:\.|[^\n<>\\])+>` where JavaScript's `.` does not match
// line terminators. A `\` before U+2028 does not take the angle branch, but the
// bare href class keeps the whole `<a\<U+2028>b>` and strips brackets; a `\`
// before LF leaves no link at all.
func TestInlineLinkTargetAngleEscapeStopsAtLineTerminator(t *testing.T) {
	src := "[t](<a\\\nb>)"
	want := []Inline{
		{Kind: InlineText, Text: "[t](<a"},
		{Kind: InlineHardBreak},
		{Kind: InlineText, Text: "b>)"},
	}
	if got := ParseInline(src); !reflect.DeepEqual(got, want) {
		t.Errorf("ParseInline(%q) = %+v, want %+v", src, got, want)
	}
	src = "[t](<a\\\u2028b>)"
	want = []Inline{{Kind: InlineLink, Text: "t", Dest: "a\\\u2028b", Children: []Inline{{Kind: InlineText, Text: "t"}}}}
	if got := ParseInline(src); !reflect.DeepEqual(got, want) {
		t.Errorf("ParseInline(%q) = %+v, want %+v", src, got, want)
	}
}

// pi v1.10.0 (23b38e60d) marked 18 inline link title rule:
// `"(?:\\"?|[^"\\])*"|'(?:\\'?|[^'\\])*'|\\((?:\\\\)?|[^)\\])*\\)`.
// Each backslash consumes an optional immediately following quote, so a run
// of backslashes ends by escaping the quote before it rather than pairing off
// from the left; a `)` inside such a title stays part of the title.
func TestInlineLinkTitleBackslashBeforeQuoteFollowsRegex(t *testing.T) {
	link := func(title string) []Inline {
		return []Inline{{Kind: InlineLink, Text: "t", Dest: "u", Title: title, Children: []Inline{{Kind: InlineText, Text: "t"}}}}
	}
	for _, tc := range []struct{ input, title string }{
		{`[t](u 'a\\' b')`, `a\' b`},
		{`[t](u "a\\" b")`, `a\" b`},
		{`[t](u "a\\" ) b")`, `a\" ) b`},
		{`[t](u 'a\\' ) b')`, `a\' ) b`},
	} {
		if got, want := ParseInline(tc.input), link(tc.title); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseInline(%q) = %+v, want %+v", tc.input, got, want)
		}
	}
}

// pi v1.10.0 (23b38e60d) marked 18 rules.ts parenthesized link title
// `\((?:\\\\)?|[^)\\])*\\)` allows unescaped `(` inside and treats a
// backslash before `)` as optional-quote escaping, so `a(b` and `a\\)b` are
// valid titles and the final `)` closes the link.
func TestInlineLinkParenthesizedTitleContent(t *testing.T) {
	for _, tc := range []struct{ input, wantTitle string }{
		{`[t](u (a(b))`, `a(b`},
		{`[t](u (a\\)b))`, `a\)b`},
	} {
		want := []Inline{{Kind: InlineLink, Text: "t", Dest: "u", Title: tc.wantTitle, Children: []Inline{{Kind: InlineText, Text: "t"}}}}
		if got := ParseInline(tc.input); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseInline(%q) = %+v, want %+v", tc.input, got, want)
		}
	}
}

// Escaped punctuation in a destination or title is unescaped, matching marked's
// `replace(anyPunctuation, '$1')` on both fields. The reference link
// definitions already did this through the same helper.
func TestInlineLinkTargetUnescapesPunctuation(t *testing.T) {
	for _, item := range []struct {
		input string
		dest  string
		title string
	}{
		{"[t](u\\)v)", "u)v", ""},
		{"[t](u\\*v)", "u*v", ""},
		{"[t](u\\\\v)", `u\v`, ""},
		{"[t](<u\\)v>)", "u)v", ""},
		{"[t](u \"a\\)b\")", "u", "a)b"},
		{"![i](u\\)v)", "u)v", ""},
	} {
		kind := InlineLink
		if item.input[0] == '!' {
			kind = InlineImage
		}
		want := []Inline{{Kind: kind, Text: "t", Dest: item.dest, Title: item.title, Children: []Inline{{Kind: InlineText, Text: "t"}}}}
		if item.input[0] == '!' {
			want = []Inline{{Kind: InlineImage, Text: "i", Dest: item.dest, Title: item.title, Children: []Inline{{Kind: InlineText, Text: "i"}}}}
		}
		if got := ParseInline(item.input); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseInline(%q) = %+v, want %+v", item.input, got, want)
		}
	}
}
