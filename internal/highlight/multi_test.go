package highlight

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

// TestPrefixedDispatchKeepsDotInsideOneLine guards the anchored dispatch
// matcher: it consumes the real preceding byte with `(?s:.)`, and that DOTALL
// must not leak into the rules. A leaked `s` flag makes a rule's `.` cross
// newlines, so EBNF's `\?.*\?` special sequence would swallow every later line
// instead of closing on the same line.
func TestPrefixedDispatchKeepsDotInsideOneLine(t *testing.T) {
	result, err := Highlight("a = ? x ? ;\nb = ? y ? ;\n", "ebnf")
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	html := RenderHTML(result.Nodes)
	if got := strings.Count(html, `class="hljs-meta"`); got != 2 {
		t.Fatalf("got %d meta spans, want 2; a rule's `.` crossed newlines:\n%s", got, html)
	}
}

// TestIgnoredZeroWidthEndAdvances guards the scan loop's handling of an ignored
// zero-width end. julia-repl ends its sub-language at `^(?![ ]{6})`, ported as a
// zero-width `^` end with an onEnd guard; returning 0 would re-find the same end
// and burn the iteration cap while swallowing the rest of the input.
func TestIgnoredZeroWidthEndAdvances(t *testing.T) {
	result, err := Highlight("julia> foo\n      bar\nbaz\n", "julia-repl")
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	html := RenderHTML(result.Nodes)
	if !strings.Contains(html, "</span>baz") {
		t.Fatalf("the unindented line was swallowed by the REPL block:\n%s", html)
	}
}

// TestMidLineBeginLineDoesNotMatch guards the non-dispatch scan path's context
// verification: a `^` rule must not match mid-line just because the scan slice
// starts there. armasm's `^[ \t]*(?=#)` comment rule only matches a line-leading
// `#`, so `mov r0, #1` keeps `#1` as a number.
func TestMidLineBeginLineDoesNotMatch(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{
			"mov r0, #1\n",
			`<span class="hljs-keyword">mov</span> <span class="hljs-built_in">r0</span>, <span class="hljs-number">#1</span>` + "\n",
		},
		{
			"#include <foo.h>\n",
			`<span class="hljs-comment">#include &lt;foo.h&gt;</span>` + "\n",
		},
	} {
		result, err := Highlight(tc.code, "armasm")
		if err != nil {
			t.Fatalf("highlight: %v", err)
		}
		if got := RenderHTML(result.Nodes); got != tc.want {
			t.Errorf("%q:\n got %q\nwant %q", tc.code, got, tc.want)
		}
	}
}

// TestBeginKeywordsPrefersTheLongestMatch guards the beginKeywords compiler:
// JavaScript's `(?=\b|\s)` lookahead backtracks to a longer alternative when
// the boundary after a shorter prefix fails, so `defn` must not be read as
// `def`. RE2's leftmost-first alternation needs the longest word first.
func TestBeginKeywordsPrefersTheLongestMatch(t *testing.T) {
	result, err := Highlight("(defn f []) (def x 1)", "clojure")
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	html := RenderHTML(result.Nodes)
	if !strings.Contains(html, "<span class=\"hljs-keyword\">defn</span>") {
		t.Fatalf("`defn` was not read as one keyword:\n%s", html)
	}
	if !strings.Contains(html, "<span class=\"hljs-keyword\">def</span>") {
		t.Fatalf("`def` was not read as a keyword:\n%s", html)
	}
}

// TestNonASCIIRuleStartIsNotSkipped guards the byte pre-filter: it is a set of
// bytes, and strings.IndexAny would decode a non-ASCII leading byte as an
// invalid rune and skip it. 1C's Cyrillic `процедура` rule must still match.
func TestNonASCIIRuleStartIsNotSkipped(t *testing.T) {
	result, err := Highlight("процедура Тест()", "1c")
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	if html := RenderHTML(result.Nodes); !strings.Contains(html, `class="hljs-function"`) {
		t.Fatalf("a non-ASCII rule begin was skipped:\n%s", html)
	}
}

// pi v1.4.0 (4a080252) highlight.js keeps each named sublanguage's top mode
// between segments, so a quote opened before a shell prompt continues inside
// the next prompt's command.
func TestSublanguageContinuations(t *testing.T) {
	data, err := os.ReadFile("testdata/sublanguage-continuations/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct{ Name, Language, Code, HTML string }
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixtures {
		t.Run(tc.Name, func(t *testing.T) {
			result, err := Highlight(tc.Code, tc.Language)
			if err != nil {
				t.Fatal(err)
			}
			if got := RenderHTML(result.Nodes); got != tc.HTML {
				t.Fatalf("HTML = %q; want %q", got, tc.HTML)
			}
		})
	}
}

// A rule set holding the default `\B|\b` end always matches at lastIndex, so
// execAtLastIndex tries the alternation there only. It must pick the same rule
// and lexeme as the unanchored scan (core.js MultiRegex.exec, highlight.js
// 10.7.3 in pi v1.6.0, faac5858) at every position, including after a
// non-ASCII rune and with JavaScript line terminators in the input.
func TestAtLastIndexMatchesTheScan(t *testing.T) {
	inputs := []string{
		"re = /a+/g; return y / 2; // c\n",
		"f(b) => { d }\r\n'h' + `${j}` é 日 \u2028 <a>x</a>",
	}
	var totalChecked atomic.Int64
	for _, name := range Languages() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lang, err := getCompiledLanguage(name)
			if err != nil {
				t.Fatal(err)
			}
			checked := 0
			seen := map[*compiledMode]bool{}
			var walk func(mode *compiledMode)
			walk = func(mode *compiledMode) {
				if mode == nil || seen[mode] {
					return
				}
				seen[mode] = true
				if matcher := mode.matcher.getMatcher(0); matcher.atLastIndex {
					for _, input := range inputs {
						jsLines := nonLFLineEnds(input)
						for pos := 0; pos <= len(input); pos++ {
							if pos < len(input) && !utf8.RuneStart(input[pos]) {
								continue // the engine advances by whole runes
							}
							want := matcher.execScan(input, pos, jsLines, nil)
							got := matcher.execAtLastIndex(input, pos, jsLines, nil)
							checked++
							if (want == nil) != (got == nil) || want != nil && (want.index != got.index ||
								want.lexeme != got.lexeme || want.typ != got.typ || want.rule != got.rule) {
								t.Fatalf("%s at %d of %q: anchored %+v, scan %+v", name, pos, input, got, want)
							}
						}
					}
				}
				for _, child := range mode.contains {
					walk(child)
				}
				walk(mode.starts)
			}
			walk(lang.root)
			totalChecked.Add(int64(checked))
		})
	}
	t.Cleanup(func() {
		if checked := totalChecked.Load(); checked < 10000 {
			t.Fatalf("only %d positions checked", checked)
		}
	})
}

// TestBeginLineRuleKeepsTheDispatch guards D524. A rule set whose only
// empty-matching rule is a bare `^` used to have no first-byte set for it,
// which disabled the dispatch for the whole set: markdown's root matcher then
// ran a joined NFA over the rest of the document for every node. highlight.js
// 10.7.3 (pi v1.6.0, faac5858, src/lib/highlight.js compiles every rule with
// the m flag) matches `^` at the start of the input or after a terminator, so
// the rule must still be a candidate there and nowhere else.
func TestBeginLineRuleKeepsTheDispatch(t *testing.T) {
	matcher := newMultiRegex()
	matcher.addRule(`^`, matchData{position: 0})
	matcher.addRule(`#+`, matchData{position: 1})
	if err := matcher.compile(false); err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !matcher.dispatch {
		t.Fatal("a bare `^` rule disabled the dispatch")
	}
	for _, test := range []struct {
		input string
		want  int // index of the expected match, or -1
	}{
		{"#x", 0},     // `^` and `#+` both at 0: the earlier rule wins, empty
		{"a\n#x", 2},  // `#+` at a line start beats the `^` empty match
		{"a\n\nb", 2}, // `^` alone at a line start
		// CRLF: `^` matches between \r and \n as well as after the \n, which is
		// what the reference does (a markdown setext heading over CRLF does not
		// become a section there); the first line start wins.
		{"a\r\n#x", 2},
		{"a\u2028#x", 4}, // U+2028 ends a line too
		// lastIndex already at a line start, as after a match that ended with
		// the terminator: the JS regex's lastIndex search tries that position
		// first, so `^` matches there, not at the next line.
		{"a\nb\n", 2},
		{"a\r\nb\n", 3},
		{"a\u2029b\n", 4},
		{"abc", -1}, // no line start after the first line and no `#`
	} {
		jsLines := nonLFLineEnds(test.input)
		// Start past the first line: at index 0 `^` legitimately matches, so
		// only a later line start exercises the terminator path.
		from := 0
		if strings.HasPrefix(test.input, "a") {
			from = 1
		}
		if strings.HasSuffix(test.input, "b\n") {
			from = strings.IndexByte(test.input, 'b')
		}
		got := matcher.exec(test.input, from, jsLines, nil)
		if test.want < 0 {
			if got != nil {
				t.Errorf("%q: got a match at %d, want none", test.input, got.index)
			}
			continue
		}
		if got == nil || got.index != test.want {
			t.Errorf("%q: got %+v, want a match at %d", test.input, got, test.want)
		}
	}
}

// TestZeroWidthLineStartRuleKeepsTheDispatch guards the second form of D524's
// defect. A rule that begins at a line start and can match empty there, such as
// armasm's `^[ \t]*`, has no first byte, and one such rule used to disable the
// dispatch for its whole rule set: armasm's root matcher then paid a joined NFA
// scan at every position (81% of its profile) where the reference's single
// sticky regex is one call. highlight.js 10.7.3 (pi v1.6.0, faac5858) compiles
// every rule with the m flag, so `^` matches at a line start.
func TestZeroWidthLineStartRuleKeepsTheDispatch(t *testing.T) {
	matcher := newMultiRegex()
	matcher.addRule(`^[ \t]*`, matchData{position: 0})
	matcher.addRule(`\bmov\b`, matchData{position: 1})
	if err := matcher.compile(false); err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !matcher.dispatch {
		t.Fatal("a zero-width line-start rule disabled the dispatch")
	}
	if matcher.beginLineRule != 0 {
		t.Fatalf("beginLineRule = %d, want the `^[ \\t]*` rule", matcher.beginLineRule)
	}
	// The dispatch being on is the point: this shape used to force the joined
	// regexp at every position. The empty branch is rule 0, so at a line start
	// it wins by order, as the reference's alternation does; the keyword still
	// wins away from a line start.
	got := matcher.exec("x mov r0\n", 2, false, nil)
	if got == nil || got.lexeme != "mov" {
		t.Fatalf("keyword not found away from the line start: %+v", got)
	}
	// At a line start the empty rule 0 wins order over `mov` at the same index.
	got = matcher.exec("x\nmov r0\n", 2, false, nil)
	if got == nil || got.index != 2 || got.lexeme != "" || got.position != 0 {
		t.Fatalf("line-start empty rule did not win by order: %+v", got)
	}
}

// TestLineStartManualKeepsTheDispatch: autohotkey's title rules are manual
// begins for highlight.js 10.7.3's `^[^\n";]+::(?!=)` and `^[^\n";]+:(?!=)`
// (pi v1.6.0, faac5858, languages/autohotkey.js). Their first bytes cover
// nearly every byte, which disabled the per-byte dispatch for the whole root
// rule set and left autohotkey on the joined regexp at 4.8x the reference's
// time. Marked ManualLineStart, they are tried at line starts only and the
// dispatch stays on (D524). The HTML and relevance are highlight.js's.
func TestLineStartManualKeepsTheDispatch(t *testing.T) {
	lang, err := getCompiledLanguage("autohotkey")
	if err != nil {
		t.Fatal(err)
	}
	if root := lang.root.matcher.getMatcher(0); !root.dispatch || !root.lineStartManuals {
		t.Fatalf("autohotkey's root matcher: dispatch %v, lineStartManuals %v", root.dispatch, root.lineStartManuals)
	}
	for _, test := range []struct {
		code, html string
		relevance  int
	}{
		{
			"Label:\n  x := 1 ; c\n::btw::by the way\nf(a, b) {\n  MsgBox % a\n}\n#a::Run x\nq a:b\n",
			"<span class=\"hljs-title\">Label:</span>\n  x := <span class=\"hljs-number\">1</span> <span class=\"hljs-comment\">; c</span>\n<span class=\"hljs-title\">::btw::</span>by the way\nf(a, b) {\n<span class=\"hljs-built_in\">  MsgBox %</span> a\n}\n<span class=\"hljs-title\">#a::</span>Run x\n<span class=\"hljs-title\">q a:</span>b\n",
			3,
		},
		{"a\r\nTitle::\r\n  y = 2\r\n", "a\r\n<span class=\"hljs-title\">Title::</span>\r\n  y = <span class=\"hljs-number\">2</span>\r\n", 1},
		{"x\u2028Esc::ExitApp\n", "<span class=\"hljs-title\">x\u2028Esc::</span><span class=\"hljs-keyword\">ExitApp</span>\n", 2},
	} {
		result, err := HighlightWith(test.code, "autohotkey", true)
		if err != nil {
			t.Fatal(err)
		}
		if html := RenderHTML(result.Nodes); html != test.html || result.Relevance != test.relevance {
			t.Errorf("%q:\n got %q (%d)\nwant %q (%d)", test.code, html, result.Relevance, test.html, test.relevance)
		}
	}
}

// TestLineStartRejectionsAreNotCounted: a line start whose byte no regex rule
// begins with runs no regexp, so its rejection is O(1) and must not count
// toward D351's budget; counting it cut off the input after 256 such lines,
// where highlight.js's sticky alternation finds the later match.
func TestLineStartRejectionsAreNotCounted(t *testing.T) {
	matcher := newMultiRegex()
	matcher.addManual(func(string, int) (int, bool) { return 0, false }, "z", true, matchData{position: 0})
	matcher.addRule(`#+`, matchData{position: 1})
	if err := matcher.compile(false); err != nil {
		t.Fatal(err)
	}
	input := strings.Repeat("z\n", 300) + "#"
	if got := matcher.exec(input, 0, false, nil); got == nil || got.index != len(input)-1 {
		t.Fatalf("got %+v, want the # at %d", got, len(input)-1)
	}
}

// TestLineLedRulesKeepTheDispatch: highlight.js 10.7.3 (pi v1.6.0, faac5858)
// gives basic the illegal `^.` (languages/basic.js), whose first bytes cover
// nearly every byte and disabled the dispatch for basic's whole root rule set
// (4.7x the reference's time). Past the table's cap, a `^`-led rule's bytes
// stay out of the table and line starts are visited for it (D524). armasm's
// `^[ \t]*` comment begin (languages/armasm.js, `^[ \t]*(?=#)`) is a prefix
// rule served at line starts; its match used to be taken as empty, so the
// lookahead guard read the indentation and an indented `#` comment was lost.
// The HTML and relevance are highlight.js's.
func TestLineLedRulesKeepTheDispatch(t *testing.T) {
	lang, err := getCompiledLanguage("basic")
	if err != nil {
		t.Fatal(err)
	}
	if root := lang.root.matcher.getMatcher(0); !root.dispatch || !root.lineStartRules {
		t.Fatalf("basic's root matcher: dispatch %v, lineStartRules %v", root.dispatch, root.lineStartRules)
	}
	for _, test := range []struct {
		language, code, html string
		relevance            int
	}{
		{
			"basic", "10 PRINT \"HI\"\n20 GOTO 10 ' loop\n  x = &H1F\r\n30 REM done\n",
			"<span class=\"hljs-symbol\">10 </span><span class=\"hljs-keyword\">PRINT</span> <span class=\"hljs-string\">&quot;HI&quot;</span>\n<span class=\"hljs-symbol\">20 </span><span class=\"hljs-keyword\">GOTO</span> <span class=\"hljs-number\">10</span> <span class=\"hljs-comment\">&#x27; loop</span>\n  x = <span class=\"hljs-number\">&amp;H1F</span>\r\n<span class=\"hljs-symbol\">30 </span><span class=\"hljs-comment\">REM done</span>\n",
			44,
		},
		{
			"armasm", "  # x\nmov r0, #1\n\t#y\n",
			"  <span class=\"hljs-comment\"># x</span>\n<span class=\"hljs-keyword\">mov</span> <span class=\"hljs-built_in\">r0</span>, <span class=\"hljs-number\">#1</span>\n\t<span class=\"hljs-comment\">#y</span>\n",
			2,
		},
		{"armasm", "x\n   \n  #\n", "x\n   \n  <span class=\"hljs-comment\">#</span>\n", 0},
	} {
		result, err := HighlightWith(test.code, test.language, true)
		if err != nil {
			t.Fatal(err)
		}
		if html := RenderHTML(result.Nodes); html != test.html || result.Relevance != test.relevance {
			t.Errorf("%s %q:\n got %q (%d)\nwant %q (%d)", test.language, test.code, html, result.Relevance, test.html, test.relevance)
		}
	}
}

// TestResumeAtLastIndexMatchesTheScan pins D536. highlight.js 10.7.3 (pi
// v1.6.0, faac5858, ResumableMultiRegex.exec in src/lib/mode_compiler.js)
// keeps a resumed matcher's result only when it is at lastIndex, so the port
// asks the tail matcher at lastIndex alone (execAt). For the first and last
// tail matcher of every mode of every language, at every position of the
// inputs, execAt must be the scan's answer when that answer is at the
// position, and nil otherwise.
func TestResumeAtLastIndexMatchesTheScan(t *testing.T) {
	inputs := []string{
		"x <- f(a, 'b') # c\nHi\r\n\tif (y) { z = 1.5e3; } // d\n",
		"* n\n  abs(m) \"s\" `t' $u /* v */\u2028<a h=\"w\">x</a>\u2029```\n",
	}
	var totalChecked atomic.Int64
	for _, name := range Languages() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lang, err := getCompiledLanguage(name)
			if err != nil {
				t.Fatal(err)
			}
			checked := 0
			seen := map[*compiledMode]bool{}
			var walk func(mode *compiledMode)
			walk = func(mode *compiledMode) {
				if mode == nil || seen[mode] {
					return
				}
				seen[mode] = true
				var tails []int
				if mode.matcher != nil && mode.matcher.count > 1 {
					// Compiling every tail of every mode is most of the cost, so
					// the first and the last tail stand for the rest.
					tails = []int{1, mode.matcher.count - 1}
				}
				for _, k := range slices.Compact(tails) {
					matcher := mode.matcher.getMatcher(k)
					if !matcher.dispatch || matcher.atLastIndex {
						continue
					}
					for _, input := range inputs {
						jsLines := nonLFLineEnds(input)
						for pos := 0; pos <= len(input); pos++ {
							if pos < len(input) && !utf8.RuneStart(input[pos]) {
								continue
							}
							want := matcher.exec(input, pos, jsLines, nil)
							if want != nil && want.index != pos {
								want = nil
							}
							got := matcher.execAt(input, pos, jsLines, nil)
							checked++
							if (want == nil) != (got == nil) || want != nil && (want.lexeme != got.lexeme ||
								want.position != got.position || want.typ != got.typ || !slices.Equal(want.groups, got.groups)) {
								t.Fatalf("%s tail %d at %d of %q: execAt %+v, scan %+v", name, k, pos, input, got, want)
							}
						}
					}
				}
				for _, child := range mode.contains {
					walk(child)
				}
				walk(mode.starts)
			}
			walk(lang.root)
			totalChecked.Add(int64(checked))
		})
	}
	t.Cleanup(func() {
		if checked := totalChecked.Load(); checked < 10000 {
			t.Fatalf("only %d positions checked", checked)
		}
	})
}

// D833/D834: a highlight must scan its input a bounded number of times, not
// once per candidate. Markdown prose with inline links is the shape that broke:
// the reference link rule `\[.+?\]\[.*?\]` needs a `][` that ordinary prose does
// not contain, so its walk spent exactBudget on `.+?` and then handed the tail
// to the anchored regexp for every `[`, and the dispatch re-searched for a line
// start from every new position. On a 550 KB paragraph that was 1 m 11 s against
// the reference's 2.45 s; the two counters below grew with the square of the
// input. Both scans are counted so the assertion is work, not wall time.
func TestMarkdownProseScansStayLinear(t *testing.T) {
	const para = "Some *emphasis*, **strong**, `code`, and [a link](http://example.com) mixed in prose. "
	measure := func(repeats int) (bytes, lineScan, undecidedTail int) {
		src := strings.Repeat(para, repeats)
		lineStartScannedBytes.Store(0)
		undecidedTailBytes.Store(0)
		result, err := Highlight(src, "markdown")
		if err != nil {
			t.Fatalf("Highlight: %v", err)
		}
		if RenderHTML(result.Nodes) == "" {
			t.Fatalf("Highlight returned an empty render for %d bytes", len(src))
		}
		lineScan = int(lineStartScannedBytes.Load())
		if lineScan == 0 {
			t.Fatalf("Highlight reported no line-start scan work for %d bytes", len(src))
		}
		return len(src), lineScan, int(undecidedTailBytes.Load())
	}
	smallBytes, smallLine, smallTail := measure(50)
	bigBytes, bigLine, bigTail := measure(200)
	// Four times the input must not cost more than a small constant multiple of
	// four times the work. The ratio is per byte, so a linear scan keeps it flat
	// while a quadratic one grows by the same factor as the input.
	if bigLine*smallBytes > 4*smallLine*bigBytes {
		t.Errorf("line-start scan grew superlinearly: %d bytes scanned %d, %d bytes scanned %d",
			smallBytes, smallLine, bigBytes, bigLine)
	}
	if bigTail*smallBytes > 4*smallTail*bigBytes {
		t.Errorf("undecided-tail scan grew superlinearly: %d bytes scanned %d, %d bytes scanned %d",
			smallBytes, smallTail, bigBytes, bigTail)
	}
	// The tail handed to the anchored regexp must stay a small fraction of the
	// input: the required-literal-run guard rejects the reference-link rule
	// wherever the literal it needs is absent (D833).
	if bigTail > bigBytes {
		t.Errorf("undecided tail %d exceeds the input %d", bigTail, bigBytes)
	}
	// The line-start search has its own shape: a single line with no terminator
	// leaves nothing for `^` after position 0, and the answer must be
	// remembered across the per-token re-entry instead of rescanned (D834).
	for _, repeats := range []int{50, 200} {
		src := strings.Repeat("plain words and [x](u) here. ", repeats)
		lineStartScannedBytes.Store(0)
		undecidedTailBytes.Store(0)
		result, err := Highlight(src, "markdown")
		if err != nil {
			t.Fatalf("Highlight: %v", err)
		}
		if RenderHTML(result.Nodes) == "" {
			t.Fatalf("Highlight returned an empty render for %d bytes", len(src))
		}
		if scanned := lineStartScannedBytes.Load(); scanned <= 0 || scanned > 4*int64(len(src)) {
			t.Errorf("%d bytes scanned %d line-start bytes: want positive work bounded by the input",
				len(src), scanned)
		}
	}
}
