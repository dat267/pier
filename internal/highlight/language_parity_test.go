package highlight

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// pi v1.4.0 (4a080252) highlight.js language reference behavior for cases the
// generated language samples and earlier corpora did not reach.
func TestLanguageParityRegressions(t *testing.T) {
	for _, tc := range []struct{ name, language, code, html string }{
		// swift.js PLAIN_KEYWORDS appends "_|0".
		{"swift underscore", "swift", "_", `<span class="hljs-keyword">_</span>`},
		// crmsh.js has no facet/instance-of/name-brace modes.
		{"crmsh property", "crmsh", "property x[a{\n", `<span class="hljs-keyword">property</span><span class="hljs-title"> </span>x[a{` + "\n"},
		{"crmsh attributes", "crmsh", "property stonith-enabled=false*[a{\n",
			`<span class="hljs-keyword">property</span><span class="hljs-title"> </span><span class="hljs-attr">stonith-enabled=</span><span class="hljs-literal">false</span>*[a{` + "\n"},
		// stata.js built_in is a huge alternation followed by `(?=\()`. The list has
		// `d` BEFORE `date`, so leftmost-first takes `d`, the lookahead then sees
		// `a` and fails, and a BACKTRACKING engine retries until an alternative is
		// followed by a paren. The port's beforeBegin guard ignored the match
		// instead, losing every built-in that starts with `d`.
		{"stata built-in restarts past a shorter alternative", "stata", "date(a)\n",
			`<span class="hljs-built_in">date</span>(a)` + "\n"},
		{"stata built-in day", "stata", "day(a)\n",
			`<span class="hljs-built_in">day</span>(a)` + "\n"},
		// The short alternative still wins when it is the one followed by a paren.
		{"stata single-letter built-in", "stata", "d(a)\n",
			`<span class="hljs-built_in">d</span>(a)` + "\n"},
		// case_insensitive is set, and the span keeps the source's case.
		{"stata built-in keeps its case", "stata", "Date(a)\n",
			`<span class="hljs-built_in">Date</span>(a)` + "\n"},
		// php.js FUNCTION's `illegal: '[$%\\[]'` is a JS STRING, so one level of
		// escaping is consumed and the class is `$`, `%`, `[` — a backslash is
		// legal there. The port kept the doubled backslash of the string literal
		// as a class member, so `\` tripped the illegal rule and a namespaced
		// return type lost the highlighting of its whole block.
		{"php namespaced return type", "php", "function f(): \\Foo\\Bar { return 1; }\n",
			`<span class="hljs-function"><span class="hljs-keyword">function</span> <span class="hljs-title">f</span>(<span class="hljs-params"></span>): \<span class="hljs-title">Foo</span>\<span class="hljs-title">Bar</span> </span>{ <span class="hljs-keyword">return</span> <span class="hljs-number">1</span>; }` + "\n"},
		// The class still rejects `$`, `%` and `[` after a function keyword: the
		// whole block falls back to plain text, as highlight.js does when an
		// illegal lexeme is not ignored.
		{"php function illegal still aborts", "php", "function %f() {}\n", "function %f() {}\n"},
		// groovy.js label is `begin: '^[ \t]*' + lookahead(IDENT_RE + ':')` with
		// excludeBegin and `end: IDENT_RE + ':'`. The begin is the INDENT (kept out
		// of the symbol by excludeBegin) and the end is the `name:`. Consuming the
		// label in the begin instead merged two indented labels into ONE multi-line
		// symbol that also swallowed the tabs.
		{"groovy indented labels stay separate", "groovy", "\t\tModel: 1,\n\t\tTools: 2,\n",
			"\t\t<span class=\"hljs-symbol\">Model:</span> <span class=\"hljs-number\">1</span>,\n\t\t<span class=\"hljs-symbol\">Tools:</span> <span class=\"hljs-number\">2</span>,\n"},
		// A tab indent is excluded too, not just spaces.
		{"groovy label excludes its indent", "groovy", "\tA: b\n",
			"\t<span class=\"hljs-symbol\">A:</span> b\n"},
		// scala.js SYMBOL is `'\w[\w\d_]*(?!')`. A backtracking regex SHORTENS the
		// lexeme so the lookahead holds: `'str'` matches `'st` (leaving `r'` as
		// plain text), it does not reject the rule. The port's beforeBegin guard
		// called IgnoreMatch, so the whole symbol vanished. `'b'` is the other
		// half: `'\w` consumes the only word char, `[\w\d_]*` is empty, the
		// lookahead sees `'` and cannot shorten, so the reference matches nothing.
		{"scala symbol backtracks out of a quote", "scala", "x = 'str' + 1\n",
			"x = <span class=\"hljs-symbol\">&#x27;st</span>r&#x27; + <span class=\"hljs-number\">1</span>\n"},
		{"scala single-char symbol cannot shorten", "scala", "a = 'b'\n",
			"a = &#x27;b&#x27;\n"},
		{"scala symbol without a closing quote", "scala", "'sym + 1\n",
			"<span class=\"hljs-symbol\">&#x27;sym</span> + <span class=\"hljs-number\">1</span>\n"},
		// groovy.js and haxe.js both declare `illegal: /<\//`, the close-tag
		// pattern. The port wrote `#|<\//` and `<//`, which compile to a literal
		// `</` followed by `/` and to `<//`, so neither ever matched and a string
		// inside a tag-like span was still colored. An illegal match aborts the
		// whole highlight, so the reference escapes everything.
		{"groovy close tag", "groovy", `<a href="x">y</a>`, `&lt;a href=&quot;x&quot;&gt;y&lt;/a&gt;`},
		{"haxe close tag", "haxe", `<a href="x">y</a>`, `&lt;a href=&quot;x&quot;&gt;y&lt;/a&gt;`},
		// Without the close tag the same text still highlights, so the fix did not
		// disable the string mode.
		{"groovy no close tag", "groovy", `<a b="x">`, `&lt;a b=<span class="hljs-string">&quot;x&quot;</span>&gt;`},
		{"haxe no close tag", "haxe", `<a b="x">`, `&lt;a b=<span class="hljs-string">&quot;x&quot;</span>&gt;`},
		// latex.js VERBATIM_DELIMITED_BRACES ends its inner string on
		// `end: /(?=\})/` and nests `contains: ["self"]`. The port turned the
		// string reference into a regex that can never match, so a nested brace
		// closed the string early and the rest of the verbatim text escaped it.
		{"latex mintinline nested braces", "latex", `\mintinline{go}{a{b{c}d}}`,
			`<span class="hljs-keyword">\mintinline</span>{go}{<span class="hljs-string">a{b{c}d}</span>}`},
		{"latex url nested braces", "latex", `\url{a{b{c}d}}`,
			`<span class="hljs-keyword">\url</span>{<span class="hljs-link">a{b{c}d}</span>}`},
		// latex.js (pi v1.10.0 23b38e60d, highlight.js 10.7.3
		// languages/latex.js:251-252) builds mint and mintinline on
		// VERBATIM_DELIMITED_EQUAL, so their strings end only on the opening
		// delimiter. The port left those two string modes unwrapped, so the
		// generic (.|\r?\n) end matched the first content character and the
		// string came out empty.
		{"latex mint delimited string", "latex", `\mint{python}|x = 1|`,
			`<span class="hljs-keyword">\mint</span>{python}|<span class="hljs-string">x = 1</span>|`},
		{"latex mintinline delimited string", "latex", `\mintinline{go}|x = 1|`,
			`<span class="hljs-keyword">\mintinline</span>{go}|<span class="hljs-string">x = 1</span>|`},
		// perl.js (pi v1.10.0 23b38e60d, highlight.js 10.7.3
		// languages/perl.js) caps regexp modifiers at MODIFIERS
		// `[dualxmsipngr]{0,12}`; the hand-written paired matcher consumed
		// every trailing modifier letter, swallowing plain text after the
		// twelfth.
		{"perl paired modifiers cap at twelve", "perl", `x = m!a!dualxmsipngrdual`,
			`<span class="hljs-keyword">x</span> = <span class="hljs-regexp">m!a!dualxmsipngr</span>dual`},
		// pgsql.js (pi v1.10.0 23b38e60d, highlight.js 10.7.3
		// languages/pgsql.js:561-563) wraps the dollar-quoted string in
		// END_SAME_AS_BEGIN, so only the opening tag closes it. The port
		// left it unwrapped, so a different tag ($tag$ inside $$...$$)
		// ended the string early.
		{"pgsql dollar string ends on its opening tag", "pgsql", "SELECT $$body $tag$ still$$ more$$;\n",
			`<span class="hljs-keyword">SELECT</span> $$<span class="ruby">body $tag<span class="hljs-variable">$ </span>still<span class="hljs-variable">$$</span></span> more$$;` + "\n"},
		// maxima.js nests its comment on `contains: [ 'self' ]`; the same broken
		// reference meant a nested block comment did not nest.
		{"maxima nested comment", "maxima", "/* a /* b */ c */",
			`<span class="hljs-comment">/* a <span class="hljs-comment">/* b */</span> c */</span>`},
		// latex.js VERBATIM_DELIMITED_ENV ends a verbatim block on the zero-width
		// lookahead `(?=\\end\\{verbatim\\})`, so the block closes before the
		// terminator and the outer mode colors `\\end` as a keyword. The port
		// matched the terminator with ExcludeEnd instead, which closed the block
		// after it, so `\\end` stayed plain.
		{"latex verbatim environment end", "latex", "\\begin{verbatim}\nx\n\\end{verbatim}",
			`<span class="hljs-keyword">\begin</span>{verbatim}<span class="hljs-string">` + "\n" + `x` + "\n" + `</span><span class="hljs-keyword">\end</span>{verbatim}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Highlight(tc.code, tc.language)
			if err != nil {
				t.Fatal(err)
			}
			if got := RenderHTML(result.Nodes); got != tc.html {
				t.Fatalf("HTML = %q; want %q", got, tc.html)
			}
		})
	}
}

// Reference: pi v1.11.0 (968e93846) highlight.js core compiles CSS patterns
// with the case-insensitive flag, so css.js VENDOR_PREFIX's `(?=[a-z])`
// lookahead accepts ASCII upper-case letters too. The port's guard only admitted
// lower-case bytes and dropped the mode's relevance contribution for
// `-WEBKIT-A`.
func TestCSSVendorPrefixLookaheadFoldsCase(t *testing.T) {
	result, err := Highlight("-WEBKIT-A", "css")
	if err != nil {
		t.Fatal(err)
	}
	if got := RenderHTML(result.Nodes); got != "-WEBKIT-<span class=\"hljs-selector-tag\">A</span>" {
		t.Fatalf("HTML = %q", got)
	}
	if result.Relevance != 2 {
		t.Fatalf("relevance = %d, want 2", result.Relevance)
	}
}

// Reference: pi v1.11.0 (968e93846) highlight.js languages/xml.js begins the
// style and script modes with `<style(?=\s|>)` and `<script(?=\s|>)`, so a
// bare `<style` or `<script` at EOF is plain text, not a tag. The hand-written
// guard only checked a following byte when one existed and accepted EOF.
func TestXMLStyleAndScriptTagsRequireAFollowingSpaceOrBracket(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"<style", "&lt;style"},
		{"<SCRIPT", "&lt;SCRIPT"},
		{"x<style", "x&lt;style"},
	} {
		result, err := Highlight(tc.code, "xml")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want || result.Relevance != 0 {
			t.Errorf("Highlight(%q) = %q rel=%d, want %q rel=0", tc.code, got, result.Relevance, tc.want)
		}
	}
	// A valid following character keeps the tag mode.
	result, err := Highlight("<style>", "xml")
	if err != nil {
		t.Fatal(err)
	}
	if got := RenderHTML(result.Nodes); got != `<span class="hljs-tag">&lt;<span class="hljs-name">style</span>&gt;</span>` {
		t.Errorf("Highlight(<style>) = %q", got)
	}
}

// The reference's keyword guard and JSDoc variable set relevance 0; number
// variants inherit it from the wrapper mode.
func TestJavaScriptRelevanceMatchesUpstream(t *testing.T) {
	for _, tc := range []struct {
		code string
		want int
	}{
		{"$ca", 0}, {"var", 1}, {"var x = 1;", 1}, {"1;", 0}, {"for", 0},
	} {
		result, err := Highlight(tc.code, "javascript")
		if err != nil {
			t.Fatal(err)
		}
		if result.Relevance != tc.want {
			t.Errorf("%q relevance = %d; want %d", tc.code, result.Relevance, tc.want)
		}
	}
}

// highlightAuto highlights candidates with ignoreIllegals false. R's illegal
// `->` therefore yields plain text and relevance 0, not a scored candidate.
func TestHighlightAutoDoesNotIgnoreIllegals(t *testing.T) {
	result, name := highlightAuto("1 ->", []string{"r"})
	if name != "" || result.Relevance != 0 {
		t.Fatalf("auto result name=%q relevance=%d; want plaintext", name, result.Relevance)
	}
	if html := RenderHTML(result.Nodes); html != "1 -&gt;" {
		t.Fatalf("HTML = %q; want plain text", html)
	}
}

// pi v1.4.0 syntax-highlight.ts loads highlight.js 10.7.3 languages/basic.js.
// Its illegal string '^\.' evaluates to '^.' in JavaScript: the compiled regex
// rejects any line start not already consumed by a begin rule, not just dots.
func TestBASICIllegalPatternMatchesUpstream(t *testing.T) {
	for _, c := range []struct{ input, want string }{
		{"PRINT 1", "PRINT 1"},
		{" 10 PRINT 1", " 10 PRINT 1"},
		{"10 PRINT 1", `<span class="hljs-symbol">10 </span><span class="hljs-keyword">PRINT</span> <span class="hljs-number">1</span>`},
		{".abc", ".abc"},
	} {
		result, err := Highlight(c.input, "basic")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != c.want {
			t.Errorf("BASIC %q = %q, want %q", c.input, got, c.want)
		}
	}
}

// TestJuliaReplHasNoJldoctestAlias pins pi v1.5.2 (b4afdddf) highlight.js 10.7.3
// lib/languages/julia-repl.js: the `aliases: ['jldoctest']` entry sits on the
// `^julia>` mode object, where the compiler ignores it, so the registered
// language has no aliases and `jldoctest` resolves to nothing. The port lifted it
// to the language definition, so pier accepted a name the reference rejects.
func TestJuliaReplHasNoJldoctestAlias(t *testing.T) {
	if !SupportsLanguage("julia-repl") {
		t.Fatal("julia-repl must stay registered")
	}
	if !SupportsLanguage("julia") {
		t.Fatal("julia must stay registered")
	}
	if SupportsLanguage("jldoctest") {
		t.Fatal("jldoctest is not a registered language in the reference")
	}
	if _, err := Highlight("x", "jldoctest"); err == nil {
		t.Fatal("highlighting with an unregistered alias must fail")
	}
}

// pi v1.4.0 syntax-highlight.ts uses highlight.js 10.7.3 languages/ini.js.
// DOTTED_KEY's lookahead is part of the match, so an unmatched bare key is
// still subject to the root illegal rule. Expectations are from that engine.
func TestINIKeyLookaheadPreservesIllegalFallback(t *testing.T) {
	for _, c := range []struct{ input, want string }{
		{"x = 1\nbare", "x = 1\nbare"},
		{"bare", "bare"},
		{"owner.name", "owner.name"},
		{"x = 1\nbare = 2", `<span class="hljs-attr">x</span> = <span class="hljs-number">1</span>` + "\n" + `<span class="hljs-attr">bare</span> = <span class="hljs-number">2</span>`},
		{`owner.name = "Tom"`, `<span class="hljs-attr">owner.name</span> = <span class="hljs-string">&quot;Tom&quot;</span>`},
	} {
		result, err := Highlight(c.input, "ini")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != c.want {
			t.Errorf("INI %q = %q, want %q", c.input, got, c.want)
		}
	}
}

// pi v1.4.0 utils/syntax-highlight.ts uses highlight.js 10.7.3 languages/yaml.js.
// Literal HTML expectations were read from that pinned implementation. Its
// three whitespace rules use JS \s and \S, not RE2's ASCII-only classes.
func TestYAMLUsesJavaScriptWhitespace(t *testing.T) {
	for _, item := range []struct{ input, want string }{
		{"foo\u2003bar", "<span class=\"hljs-string\">foo</span>\u2003<span class=\"hljs-string\">bar</span>"},
		{"[foo\u2003bar]", "[<span class=\"hljs-string\">foo</span>\u2003<span class=\"hljs-string\">bar</span>]"},
		{"---\u2003", "<span class=\"hljs-meta\">---\u2003</span>"},
		{"foo\u0085bar", "<span class=\"hljs-string\">foo\u0085bar</span>"},
		{"---\u0085", "<span class=\"hljs-string\">---\u0085</span>"},
	} {
		result, err := Highlight(item.input, "yaml")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != item.want {
			t.Errorf("YAML %q = %q, want %q", item.input, got, item.want)
		}
	}
}

// pi v1.4.0 utils/syntax-highlight.ts delegates supportsLanguage and highlight
// to highlight.js 10.7.3. Its getLanguage lowercases names with JS semantics.
func TestLanguageLookupUsesJSCaseFolding(t *testing.T) {
	for _, item := range []struct {
		name string
		want bool
	}{
		{"Go", true}, {"GO", true}, {"Js", true}, {"TYPESCRIPT", true},
		{"AWK", true}, {"İni", false},
	} {
		if got := SupportsLanguage(item.name); got != item.want {
			t.Errorf("SupportsLanguage(%q) = %v, want %v", item.name, got, item.want)
		}
	}
	result, err := Highlight("package main", "Go")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := RenderHTML(result.Nodes), `<span class="hljs-keyword">package</span> main`; got != want {
		t.Fatalf("mixed-case Go highlight = %q, want %q", got, want)
	}
}

// pi v1.4.0 (4a080252) autohotkey.js title variants use `:(?!=)` and `::(?!=)`.
// JavaScript backtracks to an earlier colon when the last is followed by "=",
// which the manual begins reproduce.
func TestAutoHotkeyTitleBacktracking(t *testing.T) {
	for _, tc := range []struct{ name, code, html string }{
		{"double then equals", "a::=b", `<span class="hljs-title">a:</span>:=b`},
		{"double colon", "a::b", `<span class="hljs-title">a::</span>b`},
		{"assignment", "a:=b", "a:=b"},
		{"single colon", "a:b", `<span class="hljs-title">a:</span>b`},
		{"next line assignment", "x::=1\ny:=2\n",
			`<span class="hljs-title">x:</span>:=<span class="hljs-number">1</span>` + "\ny:=" + `<span class="hljs-number">2</span>` + "\n"},
		{"random differential case", "^!s::*\n-(** 0^!s::=+(b\n",
			`<span class="hljs-title">^!s::</span>*` + "\n" + `<span class="hljs-title">-(** 0^!s:</span>:=+(b` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Highlight(tc.code, "autohotkey")
			if err != nil {
				t.Fatal(err)
			}
			if got := RenderHTML(result.Nodes); got != tc.html {
				t.Fatalf("HTML = %q; want %q", got, tc.html)
			}
		})
	}
}

// pi v1.4.0 (4a080252) r.js implements `beforeMatch` through a compiler
// extension: the preceding non-identifier character only starts the number
// mode when a number variant follows. Otherwise the root illegal `->` aborts.
func TestRNumberAndIllegalParity(t *testing.T) {
	for _, tc := range []struct {
		code, html string
		illegal    bool
	}{
		{"->", "-&gt;", true},
		{"[->", "[-&gt;", true},
		{"'x' ->", "&#x27;x&#x27; -&gt;", true},
		{"1", "1", false},
		{" 1", ` <span class="hljs-number">1</span>`, false},
		{"x * 2", `x * <span class="hljs-number">2</span>`, false},
		{"x.1", "x.1", false},
		{"x <- 1", "x &lt;- 1", false},
	} {
		result, err := Highlight(tc.code, "r")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.html || result.Illegal != tc.illegal {
			t.Errorf("%q: html=%q illegal=%v; want %q %v", tc.code, got, result.Illegal, tc.html, tc.illegal)
		}
	}
}

// pi v1.4.0 syntax-highlight.ts loads highlight.js 10.7.3 languages/stylus.js.
// LOOKAHEAD_TAG_END requires a following punctuation/JS-whitespace character;
// EOF is not a match. Literal expectations were checked against that engine.
func TestStylusSelectorLookaheadMatchesUpstream(t *testing.T) {
	for _, c := range []struct{ input, want string }{
		{".card", ".card"},
		{"#main", "#main"},
		{"a", "a"},
		{"&:hover", "&amp;:hover"},
		{".card ", `<span class="hljs-selector-class">.card</span> `},
		{".card,", `<span class="hljs-selector-class">.card</span>,`},
		{".card\n", `<span class="hljs-selector-class">.card</span>` + "\n"},
		{".card\u00A0", `<span class="hljs-selector-class">.card</span>` + "\u00A0"},
		{".card\u2028", `<span class="hljs-selector-class">.card</span>` + "\u2028"},
		{".card\uFEFF", `<span class="hljs-selector-class">.card</span>` + "\uFEFF"},
		{".card\u0085", ".card\u0085"},
		// The reference alternation is followed by a lookahead, so a shorter
		// prefix such as b/body or first/first-child backtracks to the longer
		// alternative when the lookahead fails after the prefix.
		{"body ", `<span class="hljs-selector-tag">body</span> `},
		{"body\u2028", `<span class="hljs-selector-tag">body</span>` + "\u2028"},
		{"&:first-child ", `<span class="hljs-selector-pseudo">&amp;:first-child</span> `},
		{"::cue-region ", `<span class="hljs-selector-pseudo">::cue-region</span> `},
	} {
		result, err := Highlight(c.input, "stylus")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != c.want {
			t.Errorf("Stylus %q = %q, want %q", c.input, got, c.want)
		}
	}
}

// pi v1.4.0 utils/syntax-highlight.ts loads highlight.js 10.7.3, whose
// languages/json.js uses JavaScript /\S/ for illegal text. Expectations were
// checked against that pinned implementation, including non-whitespace controls.
func TestJSONUsesJavaScriptWhitespace(t *testing.T) {
	for _, space := range []string{" ", "\n", "\v", "\u00A0", "\u2028", "\u2029", "\uFEFF"} {
		for _, c := range []struct{ input, want string }{
			{space + `{"n":1}`, space + `{<span class="hljs-attr">&quot;n&quot;</span>:<span class="hljs-number">1</span>}`},
			{"{" + space + `"n":1}`, "{" + space + `<span class="hljs-attr">&quot;n&quot;</span>:<span class="hljs-number">1</span>}`},
			{"[" + space + "1]", "[" + space + `<span class="hljs-number">1</span>]`},
		} {
			result, err := Highlight(c.input, "json")
			if err != nil {
				t.Fatal(err)
			}
			if got := RenderHTML(result.Nodes); got != c.want {
				t.Errorf("JSON %q = %q, want %q", c.input, got, c.want)
			}
		}
	}
	for _, nonSpace := range []string{"\u0085", "\u200B"} {
		input := nonSpace + `{"n":1}`
		result, err := Highlight(input, "json")
		if err != nil {
			t.Fatal(err)
		}
		want := nonSpace + `{&quot;n&quot;:1}`
		if got := RenderHTML(result.Nodes); got != want {
			t.Errorf("JSON %q = %q, want %q", input, got, want)
		}
	}
}

// Reference: highlight.js 10.7.3 (pinned checkout), languages/reasonml.js.
// PARAMS_CONTENTS is built, referenced by PARAMS_MODE's typing mode, and the
// module-access mode is pushed into it only afterwards. A JavaScript array is a
// reference, so the typing mode sees that entry; a Go slice header copied into
// the literal does not, so the port has to install the appended slice.
// Without this the compiled typing scope differs from the reference wherever a
// module access appears inside a type annotation.
func TestReasonMLTypingContentsIncludeModuleAccess(t *testing.T) {
	compiled, err := getCompiledLanguage("reasonml")
	if err != nil {
		t.Fatal(err)
	}
	var typing *compiledMode
	var walk func(modes []*compiledMode)
	walk = func(modes []*compiledMode) {
		for _, mode := range modes {
			if mode == nil || typing != nil {
				continue
			}
			if mode.className == "typing" {
				typing = mode
				return
			}
			walk(mode.contains)
			if mode.starts != nil {
				walk([]*compiledMode{mode.starts})
			}
		}
	}
	walk(compiled.root.contains)
	if typing == nil {
		t.Fatal("reasonml typing scope not found")
	}
	classes := map[string]bool{}
	for _, mode := range typing.contains {
		classes[mode.className] = true
	}
	if !classes["module-access"] {
		t.Fatalf("typing contents = %v, want the module-access mode appended after construction", classes)
	}
	if !classes["module"] {
		t.Fatalf("typing contents = %v, want the original module mode retained", classes)
	}
}

// pi v1.10.0 (23b38e60d) languages/reasonml.js:93,109 writes
// `end: "\."` as a JavaScript string. The string escape consumes the
// backslash, so the regex is `.` (any character), not a literal dot. The port
// kept a literal dot end on both module modes, so they stayed open until a dot
// or the parent terminator.
func TestReasonMLModuleEndMatchesAnyCharacter(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{
			code: "M.(x)| A => 1",
			want: `<span class="hljs-module-access"><span class="hljs-module"><span class="hljs-identifier">M</span>.</span>(x)| <span class="hljs-module"><span class="hljs-identifier">A</span> </span>=&gt; 1</span>`,
		},
		{
			code: "M.(x)| B(x) => x",
			want: `<span class="hljs-module-access"><span class="hljs-module"><span class="hljs-identifier">M</span>.</span>(x)| <span class="hljs-module"><span class="hljs-identifier">B</span>(</span>x)</span> =&gt; x`,
		},
	} {
		result, err := Highlight(tc.code, "reasonml")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("ReasonML %q = %q, want %q", tc.code, got, tc.want)
		}
	}
}

// pi v1.5.0 (f9a26365) renders highlight.js 10.7.3, whose python grammar ends
// the decorator mode at `end: /(?=#)|$/` (languages/python.js). The first
// alternative is a zero-width end before `#`, so the meta span stops there and
// the comment rule that follows colors the trailing comment:
//
//	<div class="hljs-meta">@decorator  </div><div class="hljs-comment"># comment</div>
//
// RE2 has no lookahead, so the port ended the mode only at the line end and the
// trailing comment stayed inside the meta span.
func TestPythonDecoratorEndsBeforeTrailingComment(t *testing.T) {
	for _, test := range []struct{ code, want string }{
		{
			code: "@decorator  # comment",
			want: `<span class="hljs-meta">@decorator  </span><span class="hljs-comment"># comment</span>`,
		},
		{
			code: "@property  # setter",
			want: `<span class="hljs-meta">@property  </span><span class="hljs-comment"># setter</span>`,
		},
		{
			code: "  @staticmethod # x",
			want: `<span class="hljs-meta">  @staticmethod </span><span class="hljs-comment"># x</span>`,
		},
		{
			code: `@app.route("/")  # noqa`,
			want: `<span class="hljs-meta">@app.route(<span class="hljs-params"><span class="hljs-string">&quot;/&quot;</span></span>)  </span><span class="hljs-comment"># noqa</span>`,
		},
		// Controls: no comment, and the line after the decorator.
		{code: "@decorator", want: `<span class="hljs-meta">@decorator</span>`},
		{
			code: "@decorator\n# comment",
			want: `<span class="hljs-meta">@decorator</span>` + "\n" + `<span class="hljs-comment"># comment</span>`,
		},
	} {
		result, err := Highlight(test.code, "python")
		if err != nil {
			t.Fatalf("%q: %v", test.code, err)
		}
		if got := RenderHTML(result.Nodes); got != test.want {
			t.Errorf("%q:\n got %s\nwant %s", test.code, got, test.want)
		}
	}
}

// pi v1.4.0 (4a080252), highlight.js lib/core.js: a mode contributes its
// `relevance` only when it closes, `compileRelevance` defaults an undeclared
// relevance to 1, and variant expansion inherits the wrapper's relevance.
// CR-167 fixed modes whose declared 0 (or default 1) the port had inverted, so
// highlightAuto scored languages differently from the reference. The corpus is
// generated by executing the pinned engine; see testdata/relevance/generate.mjs.
func TestRelevanceMatchesUpstream(t *testing.T) {
	data, err := os.ReadFile("testdata/relevance/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name            string
		Language        string
		Code            string
		HTML            string
		Illegal         bool
		Relevance       int
		Auto            bool
		Second          *string
		SecondRelevance *int
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("empty relevance corpus")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			if c.Auto {
				// core.js highlightAuto: relevance first, then the base language,
				// then registration order.
				result, name := highlightAuto(c.Code, nil)
				if name != c.Language || result.Relevance != c.Relevance {
					t.Fatalf("auto = %s %d; want %s %d", name, result.Relevance, c.Language, c.Relevance)
				}
				if got := RenderHTML(result.Nodes); got != c.HTML {
					t.Fatalf("auto HTML = %q; want %q", got, c.HTML)
				}
				return
			}
			result, err := Highlight(c.Code, c.Language)
			if err != nil {
				t.Fatal(err)
			}
			if got := RenderHTML(result.Nodes); got != c.HTML {
				t.Fatalf("HTML = %q; want %q", got, c.HTML)
			}
			if result.Illegal != c.Illegal {
				t.Fatalf("illegal = %v; want %v", result.Illegal, c.Illegal)
			}
			if result.Relevance != c.Relevance {
				t.Fatalf("relevance = %d; want %d", result.Relevance, c.Relevance)
			}
		})
	}
}

// Reference: highlight.js 11 `languages/latex.js` VERBATIM_DELIMITED_EQUAL:
//
//	hljs.END_SAME_AS_BEGIN({ className: innerName, begin: /(.|\r?\n)/,
//	  end: /(.|\r?\n)/, excludeBegin: true, excludeEnd: true, endsParent: true })
//
// The delimited text is the string; the delimiter characters are plain. pier
// expanded the same mode by hand and emitted an empty string node at the
// delimiter, then swallowed the rest of the input into it, so `\verb|a b c|`
// rendered `|\x3cspan class="hljs-string">\x3c/span>a b c|` instead of
// `|<span class="hljs-string">a b c</span>|`.
// pi v1.10.0 (23b38e60d) highlight.js 10.7.3 languages/latex.js: one case per
// top-level mode, so every entry of VERBATIM (verb, lstinline, mint,
// mintinline, url, hyperref, href, the verbatim/filecontents/Verbatim family
// including star variants, and minted) and of EVERYTHING_BUT_VERBATIM
// (control sequence known words and L3 forms, control symbols, double-caret
// variants, macro params, special catcodes, the magic comment, and comments
// with doctags) is pinned against the pinned engine's HTML and relevance.
// Expected values were generated by running that engine on these inputs.
func TestLatexEveryModeMatchesUpstream(t *testing.T) {
	for _, tc := range []struct {
		name      string
		code      string
		relevance int
		html      string
	}{
		{"hyperref braces link", `\hyperref{https://example.test}`, 4,
			`<span class="hljs-keyword">\hyperref</span>{<span class="hljs-link">https://example.test</span>}`},
		{"href bracket argument then braces link", `\href[opt]{https://example.test}{label}`, 5,
			`<span class="hljs-keyword">\href</span>[opt]{<span class="hljs-link">https://example.test</span>}{label}`},
		{"href nested braces in link", `\href{https://example.test/a{b}c}`, 5,
			`<span class="hljs-keyword">\href</span>{<span class="hljs-link">https://example.test/a{b}c</span>}`},
		{"verbatim star environment", "\\begin{verbatim*}\nx\n\\end{verbatim*}", 3,
			`<span class="hljs-keyword">\begin</span>{verbatim*}<span class="hljs-string">` + "\n" + `x` + "\n" + `</span><span class="hljs-keyword">\end</span>{verbatim*}`},
		{"filecontents environment", "\\begin{filecontents}{file.txt}\ncontent here\n\\end{filecontents}", 4,
			`<span class="hljs-keyword">\begin</span>{filecontents}{file.txt}<span class="hljs-string">` + "\n" + `content here` + "\n" + `</span><span class="hljs-keyword">\end</span>{filecontents}`},
		{"Verbatim environment with bracket argument", "\\begin{Verbatim}[numbers=left]\ncode\n\\end{Verbatim}", 4,
			`<span class="hljs-keyword">\begin</span>{Verbatim}[numbers=left]<span class="hljs-string">` + "\n" + `code` + "\n" + `</span><span class="hljs-keyword">\end</span>{Verbatim}`},
		{"BVerbatim environment", "\\begin{BVerbatim}\nx\n\\end{BVerbatim}", 4,
			`<span class="hljs-keyword">\begin</span>{BVerbatim}` + "\n" + `<span class="hljs-string">x` + "\n" + `</span><span class="hljs-keyword">\end</span>{BVerbatim}`},
		{"LVerbatim star environment", "\\begin{LVerbatim*}\ny\n\\end{LVerbatim*}", 4,
			`<span class="hljs-keyword">\begin</span>{LVerbatim*}` + "\n" + `<span class="hljs-string">y` + "\n" + `</span><span class="hljs-keyword">\end</span>{LVerbatim*}`},
		{"minted environment", "\\begin{minted}[linenos]{python}\nx = 1\n\\end{minted}", 5,
			`<span class="hljs-keyword">\begin</span>{minted}[linenos]{python}<span class="hljs-string">` + "\n" + `x = 1` + "\n" + `</span><span class="hljs-keyword">\end</span>{minted}`},
		{"known control words and special catcode", `\section{Title} text \alpha $x$`, 2,
			`<span class="hljs-keyword">\section</span>{Title} text <span class="hljs-keyword">\alpha</span> <span class="hljs-built_in">$</span>x<span class="hljs-built_in">$</span>`},
		{"usepackage with bracket argument", `\usepackage[utf8]{inputenc}`, 1,
			`<span class="hljs-keyword">\usepackage</span>[utf8]{inputenc}`},
		{"expl3 control words", `\cs_new:Npn \foo:n { #1 }`, 1,
			`<span class="hljs-keyword">\cs_new:Npn</span> <span class="hljs-keyword">\foo</span>:n { <span class="hljs-params">#1</span> }`},
		{"control symbols", `100\% \_ a\\b`, 0,
			`100<span class="hljs-keyword">\%</span> <span class="hljs-keyword">\_</span> a<span class="hljs-keyword">\\</span>b`},
		{"double caret variants", `\^^A \^{abcdef} end`, 1,
			`<span class="hljs-keyword">\^^A</span> <span class="hljs-keyword">\^</span>{abcdef} end`},
		{"macro params", `\newcommand{\foo}[1]{#1 and ##}`, 1,
			`<span class="hljs-keyword">\newcommand</span>{<span class="hljs-keyword">\foo</span>}[1]{<span class="hljs-params">#1</span> and <span class="hljs-params">##</span>}`},
		{"special catcodes", `$a$ & b_c ^d`, 0,
			`<span class="hljs-built_in">$</span>a<span class="hljs-built_in">$</span> <span class="hljs-built_in">&amp;</span> b<span class="hljs-built_in">_</span>c <span class="hljs-built_in">^</span>d`},
		{"magic comment", "% !TeX root = main.tex\nbody", 10,
			`<span class="hljs-meta">% !TeX root = main.tex</span>` + "\n" + `body`},
		{"comment with doctag", "% TODO: fix the thing\nbody", 1,
			`<span class="hljs-comment">% <span class="hljs-doctag">TODO:</span> fix the thing</span>` + "\n" + `body`},
		{"nested brace group in argument", `\section{a{b{c}d}e}`, 1,
			`<span class="hljs-keyword">\section</span>{a{b{c}d}e}`},
		{"frac and sqrt", `\frac{1}{2} \sqrt{x}`, 2,
			`<span class="hljs-keyword">\frac</span>{1}{2} <span class="hljs-keyword">\sqrt</span>{x}`},
		{"lstinline braces are literal", `\lstinline|a{b}c|`, 3,
			`<span class="hljs-keyword">\lstinline</span>|<span class="hljs-string">a{b}c</span>|`},
		{"verb space delimiter", `\verb x\ y`, 1,
			`<span class="hljs-keyword">\verb</span> x<span class="hljs-string">\ y</span>`},
		{"non-verbatim environment stays plain", "\\begin{equation}\nx=1\n\\end{equation}", 2,
			`<span class="hljs-keyword">\begin</span>{equation}` + "\n" + `x=1` + "\n" + `<span class="hljs-keyword">\end</span>{equation}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Highlight(tc.code, "latex")
			if err != nil {
				t.Fatal(err)
			}
			if got := RenderHTML(result.Nodes); got != tc.html || result.Relevance != tc.relevance {
				t.Errorf("%q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.html)
			}
		})
	}
}

func TestLatexVerbatimDelimitsTheString(t *testing.T) {
	for _, tc := range []struct{ name, code, html string }{
		{"verb", "\\verb|a b c|\n",
			`<span class="hljs-keyword">\verb</span>|<span class="hljs-string">a b c</span>|` + "\n"},
		{"verb one char", "\\verb|a|\n",
			`<span class="hljs-keyword">\verb</span>|<span class="hljs-string">a</span>|` + "\n"},
		{"lstinline", "\\lstinline|a b|\n",
			`<span class="hljs-keyword">\lstinline</span>|<span class="hljs-string">a b</span>|` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Highlight(tc.code, "latex")
			if err != nil {
				t.Fatal(err)
			}
			if got := RenderHTML(result.Nodes); got != tc.html {
				t.Fatalf("HTML = %q; want %q", got, tc.html)
			}
		})
	}
}

// highlight.js 10.7.3 (pi v1.6.0, faac5858) declares `illegal: /#(?!!)/` in
// languages/arcade.js and `/#(?![$_A-z])/` in javascript.js and typescript.js.
// The lookahead does not consume the next character, so with ignoreIllegals
// (the interactive theme's setting) `#"s"` still highlights its string, and
// `A-z` also spans `[\]^_` and the backtick. Without ignoreIllegals the stray
// `#` makes the whole input plain text. The expected HTML is the reference's.
func TestHashIllegalLookaheadMatchesReference(t *testing.T) {
	for _, tc := range []struct {
		code, language  string
		ignore, illegal bool
		html            string
	}{
		{"// c\n/* c */\n# h\n", "arcade", false, true, "// c\n/* c */\n# h\n"},
		{"// c\n#!x\n", "arcade", false, false, "<span class=\"hljs-comment\">// c</span>\n#!x\n"},
		{"#\"s\"", "arcade", true, false, "#<span class=\"hljs-string\">&quot;s&quot;</span>"},
		{"#\"s\"", "javascript", true, false, "#<span class=\"hljs-string\">&quot;s&quot;</span>"},
		{"#`t`", "typescript", true, false, "#<span class=\"hljs-string\">`t`</span>"},
		{"this.#x = 1", "javascript", false, false, "<span class=\"hljs-built_in\">this</span>.#x = <span class=\"hljs-number\">1</span>"},
		{"a[#]", "javascript", true, false, "a[#]"},
		{"#", "javascript", true, false, "#"},
		{"#\"s\"", "javascript", false, true, "#&quot;s&quot;"},
	} {
		result, err := HighlightWith(tc.code, tc.language, tc.ignore)
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); result.Illegal != tc.illegal || got != tc.html {
			t.Errorf("%s %q ignore=%v: illegal=%v HTML %q; want illegal=%v %q", tc.language, tc.code, tc.ignore, result.Illegal, got, tc.illegal, tc.html)
		}
	}
}

// core.js REGEXP_MODE (highlight.js 10.7.3, pi v1.6.0, faac5858) wraps the
// `regexp` rule in a zero-width outer rule with no end. After the inner rule
// closes, a `/` at the same index beats that outer end, so a second regexp
// opens without the outer lookahead: `*/9//` ends in an unterminated regexp.
// The expected HTML and relevance are the reference's.
func TestRegexpModeReopensAfterAClosingSlash(t *testing.T) {
	for _, tc := range []struct {
		code      string
		relevance int
		html      string
	}{
		{"*/9//", 1, "*<span class=\"hljs-regexp\">/9/</span><span class=\"hljs-regexp\">/</span>"},
		{"</t//", 1, "&lt;<span class=\"hljs-regexp\">/t/</span><span class=\"hljs-regexp\">/</span>"},
		{"x = /a/ / 2", 2, "x = <span class=\"hljs-regexp\">/a/</span> / <span class=\"hljs-number\">2</span>"},
		{"/a//b/", 1, "/a<span class=\"hljs-comment\">//b/</span>"},
	} {
		result, err := HighlightWith(tc.code, "javascript", true)
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.html || result.Relevance != tc.relevance {
			t.Errorf("%q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.html)
		}
	}
}

// languages/ruby.js (highlight.js 10.7.3, pi v1.6.0, faac5858) opens the
// superclass with the JS string '<\\s*', the regex `<\s*`; its identifier rule
// has no class, so `Bar` in `class Foo < Bar` stays plain. The port had the
// regex `<\\s*` (a literal backslash), never opened the mode, and titled the
// superclass. The expected HTML and relevance are the reference's.
func TestRubySuperclassIsNotATitle(t *testing.T) {
	for _, tc := range []struct {
		code      string
		relevance int
		html      string
	}{
		{"class Foo < Bar\nend", 3, "<span class=\"hljs-class\"><span class=\"hljs-keyword\">class</span> <span class=\"hljs-title\">Foo</span> &lt; Bar</span>\n<span class=\"hljs-keyword\">end</span>"},
		{"class A < B::C; end", 3, "<span class=\"hljs-class\"><span class=\"hljs-keyword\">class</span> <span class=\"hljs-title\">A</span> &lt; B::C;</span> <span class=\"hljs-keyword\">end</span>"},
		{"class<t", 2, "<span class=\"hljs-class\"><span class=\"hljs-keyword\">class</span>&lt;t</span>"},
	} {
		result, err := Highlight(tc.code, "ruby")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.html || result.Relevance != tc.relevance {
			t.Errorf("%q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.html)
		}
	}
}

// languages/handlebars.js (highlight.js 10.7.3, pi v1.6.0, faac5858) uses
// hljs.NUMBER_MODE (`\b\d+(\.\d+)?`) for helper and hash parameters, not the
// C number mode, so `0x1F` highlights only its `0` and `2.5e3` only `2.5`.
func TestHandlebarsParametersUseThePlainNumberMode(t *testing.T) {
	for _, tc := range []struct{ code, html string }{
		{"{{foo 0x1F 2.5e3}}", "<span class=\"hljs-template-variable\">{{<span class=\"hljs-name\">foo</span> <span class=\"hljs-number\">0</span>x1F <span class=\"hljs-number\">2.5</span>e3}}</span>"},
		{"{{x a=1.5}}", "<span class=\"hljs-template-variable\">{{<span class=\"hljs-name\">x</span> <span class=\"hljs-attr\">a</span>=<span class=\"hljs-number\">1.5</span>}}</span>"},
	} {
		result, err := Highlight(tc.code, "handlebars")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.html || result.Relevance != 5 {
			t.Errorf("%q: relevance %d HTML %q; want 5 %q", tc.code, result.Relevance, got, tc.html)
		}
	}
}

// languages/ruby.js (highlight.js 10.7.3, pi v1.6.0, faac5858) builds the
// class and function modes with `.concat(COMMENT_MODES)` before
// `COMMENT_MODES.unshift(IRB_OBJECT)`, so those modes hold no IRB object rule
// and `#<x>` after `class` is a comment. The expected HTML is the reference's.
func TestRubyClassHeaderHasNoIRBObject(t *testing.T) {
	for _, tc := range []struct {
		code      string
		relevance int
		html      string
	}{
		{"class#<x>", 2, "<span class=\"hljs-class\"><span class=\"hljs-keyword\">class</span><span class=\"hljs-comment\">#&lt;x&gt;</span></span>"},
		{"def f(a) #<x>\nend", 4, "<span class=\"hljs-function\"><span class=\"hljs-keyword\">def</span> <span class=\"hljs-title\">f</span><span class=\"hljs-params\">(a)</span></span> #&lt;x&gt;\n<span class=\"hljs-keyword\">end</span>"},
	} {
		result, err := Highlight(tc.code, "ruby")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.html || result.Relevance != tc.relevance {
			t.Errorf("%q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.html)
		}
	}
}

// languages/cpp.js (highlight.js 10.7.3, pi v1.6.0, faac5858) begins
// FUNCTION_DISPATCH with `\b(?!decltype)(?!if)(?!for)(?!while)IDENT(?=\s*\()`.
// Each lookahead rejects an identifier that only starts with the word, so
// `format(x)` and `if0(x)` stay plain, and `\s` admits NBSP and \v before `(`.
// The expected HTML is the reference's.
func TestCPPFunctionDispatchLookaheads(t *testing.T) {
	for _, tc := range []struct{ code, html string }{
		{"foo(1)", "<span class=\"hljs-built_in\">foo</span>(<span class=\"hljs-number\">1</span>)"},
		{"format(x)", "format(x)"},
		{"if0(x)", "if0(x)"},
		{"x = forward(y);", "x = forward(y);"},
		{"foo (x)", "<span class=\"hljs-built_in\">foo</span> (x)"},
		{"foo\v(x)", "<span class=\"hljs-built_in\">foo</span>\v(x)"},
	} {
		result, err := Highlight(tc.code, "cpp")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.html || result.Relevance != 0 {
			t.Errorf("%q: relevance %d HTML %q; want 0 %q", tc.code, result.Relevance, got, tc.html)
		}
	}
}

// languages/javascript.js (highlight.js 10.7.3, pi v1.6.0, faac5858) marks a
// JSDoc `@param` name only where `(?=\s*(-)|$)` holds: `\s` is JavaScript's
// whitespace (NBSP included) before a hyphen, and the multiline `$` matches
// immediately before a line terminator or at the end, not after trailing
// whitespace; a lone `\r` and U+2028 are line terminators too. The expected
// HTML is the reference's.
func TestJSDocVariableLookahead(t *testing.T) {
	const open = "<span class=\"hljs-comment\">/** <span class=\"hljs-doctag\">@param "
	const marked = open + "<span class=\"hljs-variable\">x</span></span>"
	for _, tc := range []struct{ code, html string }{
		{"/** @param x\ry */", marked + "\ry */</span>"},
		{"/** @param x - d */", marked + " - d */</span>"},
		{"/** @param x y */", marked + " y */</span>"},
		{"/** @param x y */", open + "</span>x y */</span>"},
		{"/** @param x  \n*/", open + "</span>x  \n*/</span>"},
		{"/** @param x\u00a0\n*/", open + "</span>x\u00a0\n*/</span>"},
		{"/** @param x \n- y */", marked + " \n- y */</span>"},
		{"/** @param x\r\n * y */", marked + "\r\n * y */</span>"},
	} {
		result, err := Highlight(tc.code, "javascript")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.html {
			t.Errorf("%q: HTML %q; want %q", tc.code, got, tc.html)
		}
	}
}

// languages/markdown.js (highlight.js 10.7.3, pi v1.6.0, faac5858) opens the
// setext heading's text line with a zero-width `^`, so the inline rules see
// the whole line: `Title *x*` emphasises `*x*`, and an unclosed `_` or tag
// runs on into the underline. The port consumed the line as the begin
// lexeme and left it plain. The expected HTML and relevance are the reference's.
func TestMarkdownSetextHeadingParsesItsInlines(t *testing.T) {
	for _, tc := range []struct {
		code      string
		relevance int
		html      string
	}{
		{"_\n--", 0, "<span class=\"hljs-section\"><span class=\"hljs-emphasis\">_\n--</span></span>"},
		{"<L\n--", 0, "<span class=\"hljs-section\"><span class=\"xml\"><span class=\"hljs-tag\">&lt;<span class=\"hljs-name\">L</span>\n<span class=\"hljs-attr\">--</span></span></span></span>"},
		{"Title *x*\n===", 4, "<span class=\"hljs-section\">Title <span class=\"hljs-emphasis\">*x*</span>\n===</span>"},
		{"a **b** c\n---\n\ntext", 4, "<span class=\"hljs-section\">a <span class=\"hljs-strong\">**b**</span> c\n---</span>\n\ntext"},
	} {
		result, err := Highlight(tc.code, "markdown")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.html || result.Relevance != tc.relevance {
			t.Errorf("%q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.html)
		}
	}
}

// TestIniDottedKeyScan pins the hand-written dotted-key scan against the
// reference's lookahead, `([A-Za-z0-9_-]+|"(\\"|[^"])*"|'[^']*')
// (\s*\.\s*...)*` followed by `(?=\s*=\s*[^#\s])` (languages/ini.js in pi
// v1.6.0, faac5858). A key needs the `=` lookahead to become an attribute, and
// JavaScript's `\s` is not ASCII-only: U+00A0 is a member, so a byte-only scan
// loses the attribute.
func TestIniDottedKeyScan(t *testing.T) {
	for _, tc := range []struct {
		code string
		html string
	}{
		{"key = 1", `<span class="hljs-attr">key</span> = <span class="hljs-number">1</span>`},
		// U+00A0 is JavaScript whitespace in the lookahead's `\s*`.
		{"key\u00a0= true", `<span class="hljs-attr">key</span>` + "\u00a0" + `= <span class="hljs-literal">true</span>`},
		// No `=` after the key: the lookahead fails, so the key stays plain.
		{"# not a key", `<span class="hljs-comment"># not a key</span>`},
		// The lookahead needs a non-# character after `=`, so no attribute.
		{"key = #comment", `key = #comment`},
		// A dotted key is one attribute.
		{"a.b = 1", `<span class="hljs-attr">a.b</span> = <span class="hljs-number">1</span>`},
		// A quoted key, and an unterminated one that must not match.
		{`"quoted key" = 1`, `<span class="hljs-attr">&quot;quoted key&quot;</span> = <span class="hljs-number">1</span>`},
		{`"unterminated = 1`, `&quot;unterminated = 1`},
	} {
		result, err := Highlight(tc.code, "ini")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.html {
			t.Errorf("%q: HTML %q; want %q", tc.code, got, tc.html)
		}
	}
}

// TestHTTPGuards pins the hand-written version and request guards to the
// reference's lookaheads, `\AHTTP/(2|1\.[01]) \d{3}` and
// `\A[A-Z]+ .* HTTP/(2|1\.[01])$` (languages/http.js in pi v1.6.0, faac5858).
// Both were `\A`-anchored regexps, which cost a full pass over the remaining
// input per call (119 us on a 24 KiB tail) and run at every candidate.
func TestHTTPGuards(t *testing.T) {
	for _, tc := range []struct {
		code string
		html string
	}{
		{"HTTP/1.1 200 OK\n\nbody", `<span class="hljs-meta">HTTP/1.1</span> <span class="hljs-number">200</span> OK`},
		{"HTTP/2 500 X\n\nb", `<span class="hljs-meta">HTTP/2</span> <span class="hljs-number">500</span> X`},
		{"HTTP/1.0 404 X\n\nb", `<span class="hljs-meta">HTTP/1.0</span> <span class="hljs-number">404</span> X`},
		// Rejected: lower case, a version the guard does not admit, two digits,
		// and a request whose line does not end at the version.
		{"http/1.1 200 OK\n\nb", "http/1.1 200 OK"},
		{"HTTP/1.2 200 OK\n\nb", "HTTP/1.2 200 OK"},
		{"HTTP/1.1 20 OK\n\nb", "HTTP/1.1 20 OK"},
		{"GET /x HTTP/1.1 extra\n\nb", "GET /x HTTP/1.1 extra"},
		// A request whose method is lower case is not a request.
		{"get /x HTTP/1.1\n\nb", "get /x HTTP/1.1"},
	} {
		result, err := Highlight(tc.code, "http")
		if err != nil {
			t.Fatal(err)
		}
		got := RenderHTML(result.Nodes)
		if !strings.HasPrefix(got, tc.html) {
			t.Errorf("%q: HTML %q; want it to start with %q", tc.code, got, tc.html)
		}
	}
}

// TestAnchoredSpaceGuards pins the hand-written guards for mipsasm's `(?!\s*$)`
// and protobuf's `(?=\s*=[^\n]+;$)`, both of which were `\A`-anchored regexps
// with an unbounded `\s*` and cost 120 us per call on a 24 KiB tail
// (languages/mipsasm.js and languages/protobuf.js in pi v1.6.0, faac5858).
// JavaScript's `\s` is not ASCII-only, so a byte-only scan loses U+00A0,
// U+3000 and U+2028 as whitespace.
func TestAnchoredSpaceGuards(t *testing.T) {
	for _, tc := range []struct {
		language, code, html string
		relevance            int
	}{
		// `\s*$` matches: a comment of the marker and whitespace only.
		{"mipsasm", "#\n", "#\n", 0},
		{"mipsasm", "# x\n", `<span class="hljs-comment"># x</span>` + "\n", 1},
		{"mipsasm", "#\u00a0\n", "#\u00a0\n", 0},
		{"mipsasm", "#\u3000\n", "#\u3000\n", 0},
		{"mipsasm", "#\u2028\n", "#\u2028\n", 0},
		// `\s*=[^\n]+;$` decides where the enum item consumes a line-start
		// name and scores its rule, so a non-ASCII space before `=` must still
		// be seen as whitespace.
		{"protobuf", "enum E {\n  A = 1;\n}",
			`<span class="hljs-class"><span class="hljs-keyword">enum</span> <span class="hljs-title">E</span> </span>{` + "\n" +
				`  A = <span class="hljs-number">1</span>;` + "\n}", 3},
		{"protobuf", "enum E {\n  A\u00a0= 1;\n}",
			`<span class="hljs-class"><span class="hljs-keyword">enum</span> <span class="hljs-title">E</span> </span>{` + "\n" +
				"  A\u00a0= " + `<span class="hljs-number">1</span>;` + "\n}", 3},
		{"protobuf", "enum E {\n  A\u3000= 1;\n}",
			`<span class="hljs-class"><span class="hljs-keyword">enum</span> <span class="hljs-title">E</span> </span>{` + "\n" +
				"  A\u3000= " + `<span class="hljs-number">1</span>;` + "\n}", 3},
		{"protobuf", "enum E {\n  A = 1\n}",
			`<span class="hljs-class"><span class="hljs-keyword">enum</span> <span class="hljs-title">E</span> </span>{` + "\n" +
				`  A = <span class="hljs-number">1</span>` + "\n}", 2},
	} {
		result, err := Highlight(tc.code, tc.language)
		if err != nil {
			t.Fatalf("%s %q: %v", tc.language, tc.code, err)
		}
		got := RenderHTML(result.Nodes)
		if got != tc.html || result.Relevance != tc.relevance {
			t.Errorf("%s %q: HTML %q relevance %d; want %q relevance %d", tc.language, tc.code, got, result.Relevance, tc.html, tc.relevance)
		}
	}
}

// The m flag's `$` is a line end, so mipsasm's `(?!\s*$)` fails when the
// whitespace after the marker holds a line terminator, and protobuf's
// `(?=\s*=[^\n]+;$)` holds at a `;` that ends a line, not only at the end of
// the input, and HTTP's request guard reads the current line only. HTML and
// relevance were read off the pinned highlight.js (pi v1.6.0, 10.7.3
// languages/mipsasm.js, languages/protobuf.js and languages/http.js).
func TestAnchoredSpaceGuardsUseLineEnds(t *testing.T) {
	for _, tc := range []struct {
		language, code, html string
		relevance            int
	}{
		{"mipsasm", "#\r\nx", "#\r\nx", 0},
		{"mipsasm", "#  \nnext", "#  \nnext", 0},
		{"mipsasm", "#\u2028x", "#\u2028x", 0},
		{"mipsasm", "li $t0, 1 ;\n  add", "li $<span class=\"hljs-built_in\">t0</span>, <span class=\"hljs-number\">1</span> ;\n  <span class=\"hljs-keyword\">add</span>", 1},
		{"mipsasm", "# x\n", "<span class=\"hljs-comment\"># x</span>\n", 1},
		{"mipsasm", "#\n", "#\n", 0},
		{"mipsasm", "#  ", "#  ", 0},
		{"protobuf", "enum E {\n  A = 1;\n  B = 2;\n}", "<span class=\"hljs-class\"><span class=\"hljs-keyword\">enum</span> <span class=\"hljs-title\">E</span> </span>{\n  A = <span class=\"hljs-number\">1</span>;\n  B = <span class=\"hljs-number\">2</span>;\n}", 4},
		{"protobuf", "enum E {\n  A = 1; \n}", "<span class=\"hljs-class\"><span class=\"hljs-keyword\">enum</span> <span class=\"hljs-title\">E</span> </span>{\n  A = <span class=\"hljs-number\">1</span>; \n}", 2},
		{"protobuf", "enum E {\n  A =;\n}", "<span class=\"hljs-class\"><span class=\"hljs-keyword\">enum</span> <span class=\"hljs-title\">E</span> </span>{\n  A =;\n}", 2},
		{"protobuf", "enum E {\n  A = 1;\r\n}", "<span class=\"hljs-class\"><span class=\"hljs-keyword\">enum</span> <span class=\"hljs-title\">E</span> </span>{\n  A = <span class=\"hljs-number\">1</span>;\r\n}", 3},
		{"protobuf", "enum E {\n  A = 1;", "<span class=\"hljs-class\"><span class=\"hljs-keyword\">enum</span> <span class=\"hljs-title\">E</span> </span>{\n  A = <span class=\"hljs-number\">1</span>;", 3},
		{"http", "GET / HTTP/1.1\nHost: a\n\nbody", "<span class=\"hljs-keyword\">GET</span> <span class=\"hljs-string\">/</span> <span class=\"hljs-meta\">HTTP/1.1</span>\n<span class=\"hljs-attribute\">Host</span><span class=\"hljs-punctuation\">: </span>a\n\n<span class=\"ada\"><span class=\"hljs-keyword\">body</span></span>", 8},
		{"http", "GET / HTTP/1.1", "<span class=\"hljs-keyword\">GET</span> <span class=\"hljs-string\">/</span> <span class=\"hljs-meta\">HTTP/1.1</span>", 4},
		{"http", "GET HTTP/1.1\nA: b", "GET HTTP/1.1\n<span class=\"hljs-attribute\">A</span><span class=\"hljs-punctuation\">: </span>b", 1},
		{"http", "GET  HTTP/1.1\nA: b", "<span class=\"hljs-keyword\">GET</span> <span class=\"hljs-string\"></span> <span class=\"hljs-meta\">HTTP/1.1</span>\n<span class=\"hljs-attribute\">A</span><span class=\"hljs-punctuation\">: </span>b", 6},
		{"http", "POST /x HTTP/2\r\nA: b\r\n", "<span class=\"hljs-keyword\">POST</span> <span class=\"hljs-string\">/x</span> <span class=\"hljs-meta\">HTTP/2</span>\r\n<span class=\"hljs-attribute\">A</span><span class=\"hljs-punctuation\">: </span>b\r\n", 6},
		{"http", "GET /a HTTP/1.1 x\nGET /b HTTP/1.0", "GET /a HTTP/1.1 x\n<span class=\"hljs-keyword\">GET</span> <span class=\"hljs-string\">/b</span> <span class=\"hljs-meta\">HTTP/1.0</span>", 4},
		{"http", "HTTP/1.1 200 OK\nX: y", "<span class=\"hljs-meta\">HTTP/1.1</span> <span class=\"hljs-number\">200</span> OK\n<span class=\"hljs-attribute\">X</span><span class=\"hljs-punctuation\">: </span>y", 5},
		{"http", "GET /x HTTP/1.1\u2028A: b", "<span class=\"hljs-keyword\">GET</span> <span class=\"hljs-string\">/x</span> <span class=\"hljs-meta\">HTTP/1.1</span>\u2028<span class=\"hljs-attribute\">A</span><span class=\"hljs-punctuation\">: </span>b", 6},
	} {
		result, err := HighlightWith(tc.code, tc.language, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.html || result.Relevance != tc.relevance {
			t.Errorf("%s %q = %q relevance %d; want %q relevance %d", tc.language, tc.code, got, result.Relevance, tc.html, tc.relevance)
		}
	}
}

// countMatchGroups in highlight.js counts captures by executing the regex
// (`new RegExp(re + "|").exec("").length - 1`), so it counts BOTH named-group
// spellings. countCapturingGroups is a syntactic scan and only knew (?P<name>),
// which undercounted (?<name>) and shifted every later group's match index.
func TestCountCapturingGroupsMatchesCountMatchGroups(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   int
	}{
		{"(a)", 1},
		{"(a)(b)", 2},
		{"(?:a)", 0},
		{"(?:a)(b)", 1},
		{"(?P<n>a)", 1},
		{"(?<n>a)", 1},
		{"(?<n>a)(b)", 2},
		{"(?P<n>a)(b)", 2},
		{"[)]", 0},
		{"\\(", 0},
		{"((a))", 2},
		{"()", 1},
		{"(?=x)", 0},
		{"\\(\\)", 0},
		{"\\\\(a)", 1},
	} {
		if got := countCapturingGroups(tc.source); got != tc.want {
			t.Errorf("countCapturingGroups(%q) = %d, want %d (highlight.js countMatchGroups)", tc.source, got, tc.want)
		}
	}
}

// swift.js leaves relevance unset on ESCAPED_CHARACTER, ESCAPED_NEWLINE and
// INTERPOLATION (languages/swift.js:502-523), so core.js compileRelevance gives
// each the default 1. The port previously wrapped all three in Zero(), which
// compiled to 0, so every Swift string holding an escape scored one less than
// the reference and Swift lost auto-detection ties it should win. D842.
func TestSwiftStringComponentRelevance(t *testing.T) {
	cases := []struct {
		name, code string
		want       int
	}{
		{"plain string", `let s = "abc"`, 2},
		{"escaped character", `let s = "a \0 b"`, 3},
		{"doubled backslash", `let s = "a \\0 b"`, 3},
		{"escaped tab", `let s = "a \t b"`, 3},
		{"interpolation", `let s = "a \(b) c"`, 3},
		{"escaped newline", "let s = \"a \\\n b\"", 2},
	}
	for _, tc := range cases {
		result, err := HighlightWith(tc.code, "swift", false)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if result.Relevance != tc.want {
			t.Errorf("%s: relevance = %d, want %d (the reference scores each string component 1)", tc.name, result.Relevance, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/rust.js defines raw strings with
// `r(#*)"(.|\n)*?"\1(?!#)`, where the backreference accepts any number of `#`
// delimiters. Expanding only 0..4 hashes left five or more unhighlighted.
func TestRustRawStringArbitraryHashes(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{`r#####"hello"#####`, `<span class="hljs-string">r#####&quot;hello&quot;#####</span>`},
		{`r#####"hello"####`, `r#####<span class="hljs-string">&quot;hello&quot;</span>####`},
		{`r##"a"#b"##`, `<span class="hljs-string">r##&quot;a&quot;#b&quot;##</span>`},
	} {
		result, err := Highlight(tc.code, "rust")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("%q:\n got %s\nwant %s", tc.code, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d coffeeScriptRegexpEnd ports coffeescript.js
// `\/(?![ *]).*?(?![\\]).\/[gim]{0,3}(?=\W)` whose dot excludes every
// JavaScript line terminator, while livescript.js `\/(?![ *])(\\.|[^\\\n])*?\/[gim]*(?=\W)`
// excludes line terminators only when escaped.
func TestCoffeeScriptAndLiveScriptRegexpLineTerminators(t *testing.T) {
	for _, tc := range []struct{ name, language, code, want string }{
		{"coffee raw CR", "coffeescript", "/a\r/;\n", "/a\r/;\n"},
		{"coffee raw U+2028", "coffeescript", "/a\u2028/;\n", "/a\u2028/;\n"},
		{"livescript escaped CR", "livescript", "/a\\\r/;\n", "/a<span class=\"hljs-string\">\\</span>\r/;\n"},
		{"livescript escaped U+2028", "livescript", "/a\\\u2028/;\n", "/a<span class=\"hljs-string\">\\</span>\u2028/;\n"},
		{"livescript raw U+2028", "livescript", "/a\u2028/;\n", "<span class=\"hljs-regexp\">/a\u2028/</span>;\n"},
	} {
		result, err := Highlight(tc.code, tc.language)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/ini.js QUOTED_KEY_DOUBLE_QUOTE is
// `"(\\"|[^"])*"`. Because `[^"]` also matches a backslash, a trailing
// backslash-quote still closes the key when no later quote exists, and the
// greedy repetition backtracks the last `\"` pair to that closing quote.
func TestINIQuotedKeyDoubleQuoteBackslash(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"\"\\\"=1\n", "<span class=\"hljs-attr\">&quot;\\&quot;</span>=<span class=\"hljs-number\">1</span>\n"},
		{"\"a\\\"=1\n", "<span class=\"hljs-attr\">&quot;a\\&quot;</span>=<span class=\"hljs-number\">1</span>\n"},
		{"\"a\\\"b\"=1\n", "<span class=\"hljs-attr\">&quot;a\\&quot;b&quot;</span>=<span class=\"hljs-number\">1</span>\n"},
	} {
		result, err := Highlight(tc.code, "ini")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("%q:\n got %q\nwant %q", tc.code, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/markdown.js whole-fence variants use the
// backreference `(`{3,})[^`](.|\n)*?\1`*[ ]*` (and the tilde equivalent), so
// the closing run must be at least as long as the opening run. Matching any
// run of 3+ closed a four-backtick fence on three backticks and left the rest
// outside the code span where the reference's fallback opens a mode that runs
// to the end of input.
func TestMarkdownFenceClosingRunLength(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"````\na\n``` x\n", "<span class=\"hljs-code\">````\na\n``` x\n</span>"},
		{"~~~~\na\n~~~ x\n", "<span class=\"hljs-code\">~~~~\na\n~~~ x\n</span>"},
		{"~~~~\na\n~~~~~\n", "<span class=\"hljs-code\">~~~~\na\n~~~~~</span>\n"},
	} {
		result, err := Highlight(tc.code, "markdown")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("%q:\n got %q\nwant %q", tc.code, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/perl.js PAIRED_RE/PAIRED_DOUBLE_RE scan the
// body with `(?:\\.|[^\\\/])*?`. The escaped branch dot excludes every
// JavaScript line terminator while the character class allows raw ones, so an
// escaped CR or U+2028 is not a valid body and the whole regexp fails.
func TestPerlPairedRegexpEscapedLineTerminators(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"x = s/a\\\r/b/;\n", "<span class=\"hljs-keyword\">x</span> = s/a\\\r/b/;\n"},
		{"x = s/a\\\u2028/b/;\n", "<span class=\"hljs-keyword\">x</span> = s/a\\\u2028/b/;\n"},
		{"x = s/a\r/b/;\n", "<span class=\"hljs-keyword\">x</span> = <span class=\"hljs-regexp\">s/a\r/b/</span>;\n"},
	} {
		result, err := Highlight(tc.code, "perl")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("%q:\n got %q\nwant %q", tc.code, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/yaml.js block scalar begins with
// `[\|>]([1-9]?[+-])?[ ]*\n( +)[^ ][^\n]*\n...`. The first content atom
// `[^ ]` can be a newline, so an indented blank line followed by another
// newline satisfies the required content newline; the manual scan rejected
// every newline right after the indent.
func TestYAMLBlockScalarBlankFirstContentLine(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"|  \n    \n\n", "<span class=\"hljs-string\">|  \n    \n\n</span>"},
		{"key: |\n  \n\n", "<span class=\"hljs-attr\">key:</span> <span class=\"hljs-string\">|\n  \n\n</span>"},
	} {
		result, err := Highlight(tc.code, "yaml")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("%q:\n got %q\nwant %q", tc.code, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/java.js builds the javadoc mode with
// hljs.COMMENT(...), which appends PHRASAL_WORDS_MODE and the TODO doctag to
// the explicit email/doctag contains. The port kept only the explicit list, so
// `TODO:` stayed plain and phrasal words scored one less.
func TestJavaJavadocUsesCommentContains(t *testing.T) {
	code := "/** TODO: fix */\nclass A {}\n"
	result, err := Highlight(code, "java")
	if err != nil {
		t.Fatal(err)
	}
	wantHTML := "<span class=\"hljs-comment\">/** <span class=\"hljs-doctag\">TODO:</span> fix */</span>\n" +
		"<span class=\"hljs-class\"><span class=\"hljs-keyword\">class</span> <span class=\"hljs-title\">A</span> </span>{}\n"
	if got := RenderHTML(result.Nodes); got != wantHTML {
		t.Errorf("TODO javadoc:\n got %q\nwant %q", got, wantHTML)
	}
	phrasal, err := Highlight("/** the thing */\nclass A {}\n", "java")
	if err != nil {
		t.Fatal(err)
	}
	if phrasal.Relevance != 3 {
		t.Errorf("phrasal javadoc relevance = %d, want 3", phrasal.Relevance)
	}
}

// pi v1.10.0 23b38e60d languages/ruby.js matches `(\$\W)` with no trailing
// lookahead; `\W` is any non-word code unit, including non-ASCII. The port
// identified that branch by a two-byte lexeme, so a non-ASCII rune after `$`
// was mistaken for the `$word` branch and rejected by its lookahead.
func TestRubyDollarNonWordBranchWithNonASCII(t *testing.T) {
	cases := []struct{ code, want string }{
		{"$é", `<span class="hljs-variable">$é</span>`},
		{"$éA", `<span class="hljs-variable">$é</span>A`},
		{"$ ", `<span class="hljs-variable">$ </span>`},
		{"$x", `$x`},
	}
	for _, tc := range cases {
		result, err := Highlight(tc.code, "ruby")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("Ruby %q: got %q, want %q", tc.code, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/pgsql.js declares case_insensitive and guards
// its RANGE mode with a case-insensitive lookahead. The port's manual guard
// matched only uppercase BETWEEN/UNBOUNDED/CURRENT, so lowercase frame clauses
// stayed plain instead of falling through to the keyword rules.
func TestPostgreSQLRangeGuardFoldsASCIICase(t *testing.T) {
	cases := []struct{ code, want string }{
		{"range between 1 preceding", `<span class="hljs-keyword">range</span> <span class="hljs-keyword">between</span> <span class="hljs-number">1</span> <span class="hljs-keyword">preceding</span>`},
		{"range current row", `<span class="hljs-keyword">range</span> <span class="hljs-keyword">current</span> <span class="hljs-keyword">row</span>`},
		{"range unbounded preceding", `<span class="hljs-keyword">range</span> <span class="hljs-keyword">unbounded</span> <span class="hljs-keyword">preceding</span>`},
		{"range\n", "range\n"},
	}
	for _, tc := range cases {
		result, err := Highlight(tc.code, "pgsql")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("pgsql %q: got %q, want %q", tc.code, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/swift.js matches built-ins with
// `\b(...)(?=\()`, so JavaScript's alternation backtracks past a shorter
// prefix (`assert`) to the longer built-in (`assertionFailure`) when the
// lookahead fails. The port moved `(?=\()` into a callback without ordering
// longer names first, so prefixed built-ins lost highlighting.
func TestSwiftBuiltInLookaheadBacktracksToLongerName(t *testing.T) {
	cases := []struct{ code, want string }{
		{"assertionFailure(1)", `<span class="hljs-built_in">assertionFailure</span>(<span class="hljs-number">1</span>)`},
		{"preconditionFailure()", `<span class="hljs-built_in">preconditionFailure</span>()`},
		{"x.assertionFailure(1)", `x.assertionFailure(<span class="hljs-number">1</span>)`},
	}
	for _, tc := range cases {
		result, err := Highlight(tc.code, "swift")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("Swift %q: got %q, want %q", tc.code, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/rust.js raw strings begin with
// `r(#*)"(.|\n)*?"\1(?!#)`. JavaScript's dot excludes CR and U+2028/U+2029, so
// only LF may cross the body; the manual scan accepted those terminators and
// swallowed the whole literal instead of letting the quote string rule match.
func TestRustRawStringRejectsNonLFTerminators(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"r\"a\rb\"", "r<span class=\"hljs-string\">&quot;a\rb&quot;</span>"},
		{"r\"a\u2028b\"", "r<span class=\"hljs-string\">&quot;a\u2028b&quot;</span>"},
		{"r#\"a\u2029b\"#", "r#<span class=\"hljs-string\">&quot;a\u2029b&quot;</span>#"},
		{"r\"a\nb\"", "<span class=\"hljs-string\">r&quot;a\nb&quot;</span>"},
	} {
		result, err := Highlight(tc.code, "rust")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("Rust %q: got %q, want %q", tc.code, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/php.js variables match
// `\$+[a-zA-Z_\x7f-\xff][\w\x7f-\xff]*(?![A-Za-z0-9])(?![$])`. A trailing `$`
// makes the greedy run backtrack; because the first lookahead excludes only
// ASCII alphanumerics, it can stop before an underscore or U+007F-U+00FF.
// The port's post-hoc guard rejected the whole match instead.
func TestPHPVariableBacktracksForLookahead(t *testing.T) {
	for _, tc := range []struct {
		code      string
		want      string
		relevance int
	}{
		{"$a_$", `<span class="hljs-variable">$a</span>_$`, 1},
		{"$a__$", `<span class="hljs-variable">$a_</span>_$`, 1},
		{"$aé$", `<span class="hljs-variable">$a</span>é$`, 1},
		{"$a$", `$a$`, 0},
		{"$$foo", `<span class="hljs-variable">$$foo</span>`, 1},
		{"$a_ ", `<span class="hljs-variable">$a_</span> `, 1},
	} {
		result, err := Highlight(tc.code, "php")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want || result.Relevance != tc.relevance {
			t.Errorf("PHP %q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/coffeescript.js regexp literals end with
// `\/[gim]{0,3}(?=\W)`: at most three flags are allowed and a fourth flag is a
// word character, so the lookahead fails. The manual scan consumed any number
// of flags and matched `/a/gggg ` where the reference leaves it plain.
func TestCoffeeScriptRegexpFlagsCapAtThree(t *testing.T) {
	for _, tc := range []struct {
		code      string
		want      string
		relevance int
	}{
		{"/a/gggg ", "/a/gggg ", 0},
		{"/a/gggg", "/a/gggg", 0},
		{"/a/ggg ", `<span class="hljs-regexp">/a/ggg</span> `, 1},
		{"/a/gim ", `<span class="hljs-regexp">/a/gim</span> `, 1},
	} {
		result, err := Highlight(tc.code, "coffeescript")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want || result.Relevance != tc.relevance {
			t.Errorf("CoffeeScript %q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/php.js builds __halt_compiler with
// hljs.COMMENT('__halt_compiler.+?;', false, {endsWithParent: true, ...}),
// which gives the mode className comment and the COMMENT phrasal/doctag
// contains. The mode stays open to the end of the input, so everything after
// the directive is inside the comment span.
func TestPHPHaltCompilerIsCommentMode(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"__halt_compiler();", `<span class="hljs-comment"><span class="hljs-keyword">__halt_compiler</span>();</span>`},
		{"__halt_compiler(); TODO: x", `<span class="hljs-comment"><span class="hljs-keyword">__halt_compiler</span>(); <span class="hljs-doctag">TODO:</span> x</span>`},
		{"x __halt_compiler(); y;", `x <span class="hljs-comment"><span class="hljs-keyword">__halt_compiler</span>(); y;</span>`},
	} {
		result, err := Highlight(tc.code, "php")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("PHP %q: got %q, want %q", tc.code, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/asciidoc.js constrained strong/emphasis
// begin with a trailing `(?!\w)` after `\B\*(\S|\S[^\n]*?\S)\*` and
// `\b_(\S|\S[^\n]*?\S)_`. The lookahead makes the regex backtrack to the
// second alternative of the inner group, so `****` matches `***` and `____`
// matches all four underscores. A post-hoc BeginNotFollowedBy check only sees
// the first (shortest) alternative and rejects the whole match.
func TestAsciiDocConstrainedFormattingLookaheadBacktracks(t *testing.T) {
	for _, tc := range []struct {
		code      string
		want      string
		relevance int
	}{
		{"****", `<span class="hljs-strong">***</span>*`, 1},
		{"****a", `<span class="hljs-strong">***</span>*a`, 1},
		{"*****", `<span class="hljs-strong">*****</span>`, 1},
		{"*a*b*", `<span class="hljs-strong">*a*b*</span>`, 1},
		{"*a*b*c", "*a*b*c", 0},
		{"____", `<span class="hljs-emphasis">____</span>`, 1},
		{"_a__", `<span class="hljs-emphasis">_a__</span>`, 1},
		{"_a_b_", `<span class="hljs-emphasis">_a_b_</span>`, 1},
		{"*a*_", "*a*_", 0},
	} {
		result, err := Highlight(tc.code, "asciidoc")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want || result.Relevance != tc.relevance {
			t.Errorf("AsciiDoc %q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/crystal.js float number variant ends with
// `(?!_)`. The trailing lookahead makes the regex backtrack within its digit
// runs and alternation: `123_foo` matches `12` and `12_` falls back to the
// single-digit alternative `1`. The port's beforeBegin guard rejected the
// longest match instead of retrying shorter ones.
func TestCrystalFloatLookaheadBacktracks(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"123_foo", `<span class="hljs-number">12</span>3_foo`},
		{"12_", `<span class="hljs-number">1</span>2_`},
		{"1_", `<span class="hljs-number">1_</span>`},
		{"123_4", `<span class="hljs-number">123_4</span>`},
		{"1f32_", `<span class="hljs-number">1</span>f32_`},
		{"1.2_foo", `<span class="hljs-number">1.2_</span>foo`},
		{"0x1_foo", `<span class="hljs-number">0x1_f</span>oo`},
		{"08_foo", `<span class="hljs-number">0</span>8_foo`},
	} {
		result, err := Highlight(tc.code, "crystal")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("Crystal %q: got %q, want %q", tc.code, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/kotlin.js:85 raw string variant ends with
// `"""(?=[^"])`. The lookahead rejects a closing triple followed by `"` or EOF,
// so the matcher advances one code unit and can still find an overlapping
// closing triple; each rejected candidate stays in the string body. The port
// dropped the lookahead from the end pattern.
func TestKotlinRawStringEndLookahead(t *testing.T) {
	for _, tc := range []struct {
		code      string
		want      string
		relevance int
	}{
		{`"""a"""`, `<span class="hljs-string">&quot;&quot;&quot;a&quot;&quot;&quot;</span>`, 0},
		{`"""a""""`, `<span class="hljs-string">&quot;&quot;&quot;a&quot;&quot;&quot;&quot;</span>`, 0},
		{`"""a""""b"""`, `<span class="hljs-string">&quot;&quot;&quot;a&quot;&quot;&quot;&quot;</span>b<span class="hljs-string">&quot;&quot;&quot;</span>`, 1},
		{`"""a""" + """b"""`, `<span class="hljs-string">&quot;&quot;&quot;a&quot;&quot;&quot;</span> + <span class="hljs-string">&quot;&quot;&quot;b&quot;&quot;&quot;</span>`, 1},
		{`"""a $x"""`, `<span class="hljs-string">&quot;&quot;&quot;a <span class="hljs-variable">$x</span>&quot;&quot;&quot;</span>`, 1},
		{`"""raw "string" ${1 + 2} $x"""`, `<span class="hljs-string">&quot;&quot;&quot;raw &quot;string&quot; <span class="hljs-subst">${<span class="hljs-number">1</span> + <span class="hljs-number">2</span>}</span> <span class="hljs-variable">$x</span>&quot;&quot;&quot;</span>`, 2},
		{`"""a"b"""x`, `<span class="hljs-string">&quot;&quot;&quot;a&quot;b&quot;&quot;&quot;</span>x`, 1},
		{`"""a""" `, `<span class="hljs-string">&quot;&quot;&quot;a&quot;&quot;&quot;</span> `, 1},
	} {
		result, err := Highlight(tc.code, "kotlin")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want || result.Relevance != tc.relevance {
			t.Errorf("Kotlin %q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/scheme.js:117-133 wraps the lambda
// parameter delimiters in a variant whose wrapper sets endsParent: true and
// contains: [IDENT]. core.js expandOrCloneMode builds each variant with
// inherit(mode, { variants: null }, variant), so both flags reach every
// variant; the port's variant expansion dropped endsParent, leaving lambda
// open through the following expression.
func TestSchemeLambdaParamsInheritWrapperFlags(t *testing.T) {
	for _, tc := range []struct {
		code      string
		want      string
		relevance int
	}{
		{"(lambda (x) x)", `(<span class="hljs-name"><span class="hljs-builtin-name">lambda</span></span> (x) x)`, 4},
		{"(lambda (x) (x))", `(<span class="hljs-name"><span class="hljs-builtin-name">lambda</span></span> (x) (<span class="hljs-name">x</span>))`, 5},
		{"(define (f x) x)", `(<span class="hljs-name"><span class="hljs-builtin-name">define</span></span> (<span class="hljs-name">f</span> x) x)`, 3},
		{"(lambda x)", `(<span class="hljs-name"><span class="hljs-builtin-name">lambda</span></span> <span class="hljs-name">x</span>)`, 3},
	} {
		result, err := Highlight(tc.code, "scheme")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want || result.Relevance != tc.relevance {
			t.Errorf("Scheme %q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/dts.js:66-71 builds the preprocessor include
// string mode with inherit(STRINGS, { className: 'meta-string' }). STRINGS is
// compiled earlier in the root contains list, so its cachedVariants already
// carry className string and the override never reaches them. The port's
// Variant clone applied meta-string to the string variants.
func TestDTSIncludeQuotedStringStaysStringClass(t *testing.T) {
	for _, tc := range []struct {
		code      string
		want      string
		relevance int
	}{
		{`#include "x.h"`, `<span class="hljs-meta">#<span class="hljs-meta-keyword">include</span> <span class="hljs-string">&quot;x.h&quot;</span></span>`, 3},
		{`#include <x.h>`, `<span class="hljs-meta">#<span class="hljs-meta-keyword">include</span> <span class="hljs-meta-string">&lt;x.h&gt;</span></span>`, 3},
		{`#define X "y"`, `<span class="hljs-meta">#<span class="hljs-meta-keyword">define</span> X <span class="hljs-string">&quot;y&quot;</span></span>`, 3},
	} {
		result, err := Highlight(tc.code, "dts")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want || result.Relevance != tc.relevance {
			t.Errorf("DTS %q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/haskell.js:167 has a relevance-boosting mode
// `{ begin: '->|<-' }`. The port added `|=>`, so fat arrows scored a relevance
// point the reference never awards.
func TestHaskellRelevanceBoosterOnlyArrows(t *testing.T) {
	for _, tc := range []struct {
		code      string
		want      string
		relevance int
	}{
		{"=>", "=&gt;", 0},
		{"x => y", `<span class="hljs-title">x</span> =&gt; y`, 0},
		{"->", "-&gt;", 1},
		{"<-", "&lt;-", 1},
		{"x <- y", `<span class="hljs-title">x</span> &lt;- y`, 1},
		{"->=>", "-&gt;=&gt;", 1},
	} {
		result, err := Highlight(tc.code, "haskell")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want || result.Relevance != tc.relevance {
			t.Errorf("Haskell %q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d languages/delphi.js:162-166 appends COMMENT_MODES to
// the function mode's contains. The port omitted them, so braces, (* *)
// comments and // line comments inside a function header stayed plain.
func TestDelphiFunctionContainsCommentModes(t *testing.T) {
	for _, tc := range []struct {
		code      string
		want      string
		relevance int
	}{
		{"function f {", `<span class="hljs-function"><span class="hljs-keyword">function</span> <span class="hljs-title">f</span> <span class="hljs-comment">{</span></span>`, 1},
		{"function f %{x", `<span class="hljs-function"><span class="hljs-keyword">function</span> <span class="hljs-title">f</span> %<span class="hljs-comment">{x</span></span>`, 1},
		{"procedure p { a", `<span class="hljs-function"><span class="hljs-keyword">procedure</span> <span class="hljs-title">p</span> <span class="hljs-comment">{ a</span></span>`, 11},
		{"destructor d (* c *) {", `<span class="hljs-function"><span class="hljs-keyword">destructor</span> <span class="hljs-title">d</span> <span class="hljs-params">(* c *)</span> <span class="hljs-comment">{</span></span>`, 11},
	} {
		result, err := Highlight(tc.code, "delphi")
		if err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want || result.Relevance != tc.relevance {
			t.Errorf("Delphi %q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.relevance, tc.want)
		}
	}
}

// pi v1.11.0 968e93846 languages/swift.js builds KEYWORD_GUARD from the
// original mixed keyword array, where the regex keywords (`as?`, `try?`,
// `fileprivate(set)`, ...) precede the plain words they start with. The port
// listed plain keywords first, so RE2's leftmost-first alternation stopped at
// `.as`, `.try`, or `.fileprivate` and left the suffix to be highlighted.
func TestSwiftKeywordGuardUsesReferenceOrder(t *testing.T) {
	cases := []struct {
		code string
		rel  int
		want string
	}{
		{".as?", 0, `.as?`},
		{"x.try?", 0, `x.try?`},
		{".as!", 0, `.as!`},
		{".fileprivate(set)", 0, `.fileprivate(set)`},
		{".open(set)", 0, `.open(set)`},
		{".internal(set)", 0, `.internal(set)`},
		{"x.unowned(safe) y", 0, `x.unowned(safe) y`},
	}
	for _, tc := range cases {
		result, err := Highlight(tc.code, "swift")
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want || result.Relevance != tc.rel {
			t.Errorf("Swift %q: relevance %d HTML %q; want %d %q", tc.code, result.Relevance, got, tc.rel, tc.want)
		}
	}
}
