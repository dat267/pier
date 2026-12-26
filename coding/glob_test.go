package coding

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// Reference: pi v1.4.0 core/model-resolver.ts calls minimatch with
// { nocase: true }. Every expectation was read off minimatch 10.x with the same
// pattern, so `**` is a globstar only as a whole path segment, a wildcard never
// matches a leading dot, and a trailing globstar consumes at least one segment.
// The pinned v1.5.2 resolves minimatch 11.0.3; a differential run of ~15k
// pattern/path pairs over the supported subset (no extglobs, no "!" negation, no
// POSIX classes) against that version found no divergence.
func TestMatchGlobAgainstMinimatch(t *testing.T) {
	cases := []struct {
		pattern string
		value   string
		want    bool
	}{
		{"*sonnet*", "claude-sonnet-4-5", true},
		// minimatch 11.0.3 Minimatch.parseNegate and the `#` comment shortcut
		// (pi v1.6.0, faac5858, model-resolver.ts passes no nonegate or
		// nocomment): each leading `!` inverts, `#` matches nothing.
		{"!*mini*", "gpt-6.2-sol", true},
		{"!*mini*", "gpt-6.2-sol-mini", false},
		{"!!*mini*", "gpt-6.2-sol-mini", true},
		{"!", "x", true},
		{"!", "", false},
		{"!a/*", "a/b", false},
		{"#x", "#x", false},
		{"!#x", "x", true},
		{"!#x", "#x", false},
		{"*sonnet*", "anthropic/claude-sonnet-4-5", false},
		{"**sonnet**", "claude-sonnet-4-5", true},
		{"**sonnet**", "anthropic/claude-sonnet-4-5", false},
		{"a**b", "axb", true},
		{"a**b", "a/b", false},
		{"****", "a/b/c", false},
		{"***", "a/b", false},
		{"a/***", "a/b", true},
		{"a/***", "a/b/c", false},

		{"a/**", "a", false},
		{"a/**", "a/", true},
		{"a/**", "a//", true},
		{"a/**", "a/b/c", true},
		{"a/**", "a/.b", false},
		{"a/**/b", "a/b", true},
		{"a/**/b", "a/x/y/b", true},
		{"**/**", "a", true},
		{"**/**", "a/b", true},
		{"a/**/**", "a", false},
		{"a/**/**", "a/b", true},
		{"**/a", "a", true},
		{"**/a", "x/a", true},
		{"**/a/**", "a", false},
		{"**/a/**", "a/b", true},
		{"**/", "a/b", false},
		{"**/", "a", false},
		{"a/*/**", "a/b", false},
		{"a/*/**", "a/b/c", true},

		{"*", ".env", false},
		{"**", "a/.env", false},
		{"**", "a/b", true},
		{"**", "", true},
		{"**", "/", true},
		{"**", "./", false},
		{"*", "", false},
		{"*", "/", false},
		{"**/.env", "a/.env", true},
		{".*", ".env", true},
		{"?env", ".env", false},
		{"[!a]", ".", false},

		{"anthropic/*", "anthropic/claude-sonnet-4-5", true},
		{"anthropic/*", "openai/gpt-4o", false},
		{"{gpt-4o,sonnet}", "sonnet", true},
		{"gpt-4[ao]", "gpt-4o", true},

		// Repeated and leading separators, and absolute paths.
		{"a//b", "a/b", true},
		{"a//", "a/", true},
		{"b", "b/", true},
		{"a/", "a", false},
		{"*/", "a/b", false},
		{"*", "x/", true},
		{"/*", "//", false},
		{"*/**", "a/", true},
		{"/*", "/x", true},
		{"*", "/x", false},
		{"a", "/a", false},
		{"/**", "/a", true},
		{"/**", "a/b", false},
		{"**/x", "/x", true},
		// POSIX bracket expressions: minimatch 11.0.3 expands [[:alpha:]] and
		// friends through the posix character-class table, so a user-supplied
		// model-scope pattern such as "[[:alpha:]]*" matches a letter. Pier
		// treated the inner brackets as class members (D714).
		{"[[:alpha:]]", "a", true},
		{"[[:alpha:]]", "5", false},
		{"[[:digit:]]", "5", true},
		{"[[:digit:]]", "a", false},
		{"[[:alnum:]]", "5", true},
		{"[[:space:]]", " ", true},
		{"[[:punct:]]", "!", true},
		{"[[:xdigit:]]", "f", true},
		{"[[:upper:]]", "A", true},
		{"[[:lower:]]", "a", true},
		{"[[:blank:]]", "\t", true},
		{"[[:cntrl:]]", "\t", true},
		{"[[:print:]]", "a", true},
		{"[[:graph:]]", "a", true},
		{"[[:alpha:][:digit:]]", "5", true},
		{"[![:digit:]]", "a", true},
		{"[![:digit:]]", "5", false},
		{"[[:alpha:]-z]", "z", true},
		// The classes are Unicode property sets, not ASCII ranges, and nocase
		// leaves upper/lower matching any cased letter while an uncased script
		// (Han) still fails. Read off @isaacs/nonrecursive-glob-match
		// parse-class.js and confirmed against minimatch 11.0.3.
		{"[[:alpha:]]", "é", true},
		{"[[:alpha:]]", "日", true},
		{"[[:alnum:]]", "日", true},
		{"[[:upper:]]", "a", true},
		{"[[:lower:]]", "A", true},
		{"[[:upper:]]", "日", false},
		{"[[:lower:]]", "日", false},
		{"[[:punct:]]", "_", true},
		{"[[:punct:]]", "~", true},
		{"[[:space:]]", "\u00a0", true},
		{"[[:blank:]]", "\u00a0", true},
		{"[[:print:]]", "é", true},
		{"[[:graph:]]", "é", true},
		{"[[:ascii:]]", "a", true},
		{"[[:ascii:]]", "é", false},
		{"[[:word:]]", "_", true},
		{"[[:bogus:]]", "a", false},
	}
	for _, testCase := range cases {
		if got := MatchGlob(testCase.pattern, testCase.value, true); got != testCase.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", testCase.pattern, testCase.value, got, testCase.want)
		}
	}
}

// TestMatchGlobBraceSequencesAndDotSegments covers the shapes D262 used to
// list: a comma-less brace group is literal, `{1..3}`-style sequences expand
// with brace-expansion's padding and step rules, dot segments are matched
// literally, ".." removes the segment before it, and an empty path is one empty
// segment. Expectations read off minimatch 10.x.
// A pattern that is only negation marks (`!`, `!!`, ...) strips to an empty body,
// which minimatch turns into a single empty row. That row is matched against the
// value's segments: every segment empty means a hit, so "/" and "//" match, and
// an empty string matches through the empty-part split. Only a pattern that was
// literally "" gets minimatch's `this.empty` shortcut, which compares the whole
// value to "". MatchGlob required the whole value to be "" for the empty body, so
// "!" wrongly matched "/" (minimatch v11.0.3 Minimatch#make/#split/match).
// minimatch 11.0.9 does not expand a brace sequence with at least RANGE_MIN
// (100) values: #expandBraces leaves it in the pattern as marked text
// (`index.js:1691-1711`) and the Matcher tests it numerically, so every value in
// the range matches. Pier expanded every sequence and stopped at the 100,000
// expansion cap, so `{1..200000}` silently matched nothing past 100000. D849.
func TestMatchGlobLargeBraceRangeBeyondTheExpansionCap(t *testing.T) {
	for _, value := range []string{"1", "99999", "100000", "100001", "150000", "200000"} {
		if !MatchGlob("{1..200000}", value, false) {
			t.Errorf("MatchGlob(%q, %q) = false, want true (the reference tests the range, not an expansion)", "{1..200000}", value)
		}
	}
	// Outside the range is still rejected.
	for _, value := range []string{"0", "200001", "000150000"} {
		if MatchGlob("{1..200000}", value, false) {
			t.Errorf("MatchGlob(%q, %q) = true, want false", "{1..200000}", value)
		}
	}
	// A descending large range and a negative one behave the same way.
	if !MatchGlob("{200000..1}", "150000", false) {
		t.Error("descending range must match 150000")
	}
	if !MatchGlob("{-100000..100000}", "-50000", false) {
		t.Error("negative range must match -50000")
	}
	// A deferred range in one path segment still matches beside literal and
	// brace-expanded segments.
	for _, tc := range []struct{ pattern, value string }{
		{"foo/{1..200000}", "foo/150000"},
		{"foo/bar/{1..200000}", "foo/bar/150000"},
		{"{a,b}/{1..200000}", "b/150000"},
	} {
		if !MatchGlob(tc.pattern, tc.value, false) {
			t.Errorf("MatchGlob(%q, %q) = false, want true", tc.pattern, tc.value)
		}
	}
}

// minimatch 11.0.9 marks each numeric range with at least RANGE_MIN values
// before brace expansion, so the range can combine with comma groups, other
// ranges and glob wildcards in the same segment. Pier only tested a range
// alone or beside a fully expanded segment.
func TestMatchGlobLargeBraceRangeCombinesWithBracesAndGlobMagic(t *testing.T) {
	for _, testCase := range []struct {
		pattern string
		value   string
		want    bool
	}{
		{"{a,b}{1..200000}", "b150000", true},
		{"{1..200000}{a,b}", "150000b", true},
		{"foo{a,}{1..200000}", "foo150000", true},
		{"{a,{1..200000}}", "150000", true},
		{"foo*{001..200000}z", "foobar150000z", true},
		{"foo(bar){1..200000}", "foo(bar)150000", true},
		{"{1..200000}{2..300000}", "150000250000", true},
		{"{1..200000}[a-z]", "150000z", true},
		{"{1..200000}[a-z]", "1500000z", false},
		{"foo/{1..200000}{a,b}", "foo/150000b", true},
		{"{1..200000}", "200001", false},
	} {
		if got := MatchGlob(testCase.pattern, testCase.value, true); got != testCase.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", testCase.pattern, testCase.value, got, testCase.want)
		}
	}
}

// @isaacs/nonrecursive-glob-match 1.1.0 parse-class.js expands a POSIX class
// through its table: alpha/alnum/word include `\p{Nl}` (a Roman numeral is a
// letter), and upper/lower are `\p{Lu}`/`\p{Ll}` under the caller's nocase flag
// rather than always folded. pier omitted Nl and always folded the cased
// classes, so [[:alpha:]] missed U+2160 and [[:upper:]] matched a lower-case
// letter with nocase off. D850.
func TestMatchGlobPosixClassCategories(t *testing.T) {
	const romanNumeral = "\u2160" // Ⅰ ROMAN NUMERAL ONE, category Nl
	for _, pattern := range []string{"[[:alpha:]]", "[[:alnum:]]", "[[:word:]]"} {
		if !MatchGlob(pattern, romanNumeral, false) {
			t.Errorf("MatchGlob(%q, U+2160) = false, want true (Nl is a letter)", pattern)
		}
	}
	// nocase off: the cased classes stay directional.
	if MatchGlob("[[:upper:]]", "a", false) {
		t.Error("[[:upper:]] must not match a lower-case letter with nocase off")
	}
	if MatchGlob("[[:lower:]]", "A", false) {
		t.Error("[[:lower:]] must not match an upper-case letter with nocase off")
	}
	// nocase on: minimatch compiles the class case-insensitively.
	if !MatchGlob("[[:upper:]]", "a", true) {
		t.Error("[[:upper:]] must match a lower-case letter with nocase on")
	}
	if !MatchGlob("[[:lower:]]", "A", true) {
		t.Error("[[:lower:]] must match an upper-case letter with nocase on")
	}
}

// minimatch compiles a literal with the `iu` flag (parse-class.js and the
// matcher's newFoldRe), so `nocase` folds by Unicode simple case mapping, not
// just ASCII. pier's toLowerRune mapped only A-Z, so every non-ASCII letter
// stayed case-sensitive even with nocase on — and model-scope resolution is the
// one caller and always passes nocase true. D851.
func TestMatchGlobNocaseFoldsUnicodeSimply(t *testing.T) {
	for _, tc := range []struct{ pattern, value string }{
		{"É", "é"}, {"é", "É"}, {"Ä", "ä"}, {"Å", "å"},
		{"Σ", "σ"}, {"ς", "Σ"}, {"Ω", "ω"}, {"Ж", "ж"},
		{"*é*", "aÉb"}, {"É*", "éx"}, {"*É", "xé"},
		{"[é]", "É"}, {"{Ä,Ö}", "ä"},
	} {
		if !MatchGlob(tc.pattern, tc.value, true) {
			t.Errorf("MatchGlob(%q, %q, nocase) = false, want true (simple case folding)", tc.pattern, tc.value)
		}
	}
	// The dotted/dotless I pair is NOT a simple case fold: minimatch keeps them
	// apart, so pier must too.
	if MatchGlob("İ", "i", true) {
		t.Error("U+0130 must not fold onto i under nocase")
	}
	// And nocase off keeps non-ASCII case-sensitive.
	if MatchGlob("É", "é", false) {
		t.Error("nocase off must keep É and é distinct")
	}
}

// minimatch's `dot: true` lifts the leading-dot rule for an ordinary dotfile
// (`.a`, `.git`) but NOT for the "." and ".." segments, which never match a
// wildcard or a globstar in any mode. pier's MatchGlobDot threaded `dot` into the
// globstar too, so `**` crossed "." and ".." and `a/**` matched `a/./b`. D852.
func TestMatchGlobDotNeverCrossesDotOrDotDot(t *testing.T) {
	for _, pattern := range []string{"**", "**/**", "**/*", "*/**", "a/**", "a/**/b"} {
		for _, value := range []string{".", "..", "./a", "a/./b", "a/../b", "a/.", "a/.."} {
			if MatchGlobDot(pattern, value, false) {
				t.Errorf("MatchGlobDot(%q, %q) = true, want false (. and .. never match)", pattern, value)
			}
		}
	}
	// dot: true still reaches an ordinary dotfile, which is its whole purpose.
	for _, tc := range []struct{ pattern, value string }{
		{"**", ".a"}, {"**", "a/.b"}, {"*", ".a"}, {"a/**", "a/.b"},
		{"**/*", ".a/b"}, {"[.]a", ".a"}, {"?.a", "x.a"},
	} {
		if !MatchGlobDot(tc.pattern, tc.value, false) {
			t.Errorf("MatchGlobDot(%q, %q) = false, want true (dot reachable)", tc.pattern, tc.value)
		}
	}
	// And dot: false still refuses an ordinary dotfile under a globstar.
	if MatchGlob("**", ".a", false) {
		t.Error("MatchGlob must refuse .a under ** (dot off)")
	}
}

func TestMatchGlobBareNegationMatchesEmptySegments(t *testing.T) {
	cases := []struct {
		pattern, value string
		want           bool
	}{
		{"!", "", false},
		{"!", "/", false},
		{"!", "//", false},
		{"!", "a", true},
		{"!", "a/b", true},
		{"!!", "", true},
		{"!!", "/", true},
		{"!!", "//", true},
		{"!!", "a", false},
		{"!!!", "a", true},
		{"!!!", "/", false},
		{"", "", true},
		{"", "/", false},
		{"", "a", false},
	}
	for _, testCase := range cases {
		if got := MatchGlob(testCase.pattern, testCase.value, false); got != testCase.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", testCase.pattern, testCase.value, got, testCase.want)
		}
	}
}

func TestMatchGlobBraceSequencesAndDotSegments(t *testing.T) {
	cases := []struct {
		pattern string
		value   string
		want    bool
	}{
		{"{a}", "a", false},
		{"{a}", "{a}", true},
		{"{}", "{}", true},
		{"{a{b,c}}", "{ab}", true},
		{"{a{b,c}}", "ab", false},
		{"{1..3}", "2", true},
		{"{1..3}", "4", false},
		{"{3..1}", "2", true},
		{"{a..c}", "b", true},
		{"{01..03}", "02", true},
		{"{1..05}", "05", true},
		{"{1..05}", "5", false},
		{"{-1..1}", "0", true},
		{"{1..5..2}", "3", true},
		{"{a..c}{1..2}", "b2", true},

		{"a/../b", "b", true},
		{"a/../b", "a/b", false},
		{"a/..", "/", true},
		{"a/..", "", true},
		{"a/..", ".", false},
		{"a/b/..", "a", true},
		{"a/b/../../..", "..", true},
		{"/a/../b", "/b", true},
		{"/a/../b", "b", false},
		{".**/..", "//", true},

		{".*", ".", false},
		{".*", "..", false},
		{".*", "..a", true},
		{"?", ".", false},
		{"**/.", ".", true},
		{"**/..", "..", true},

		{"**/**", "", true},
		{"**/", "", true},
		{"**", "", true},
		{"**/*", "", false},
		{"*", "", false},
	}
	for _, testCase := range cases {
		if got := MatchGlob(testCase.pattern, testCase.value, true); got != testCase.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", testCase.pattern, testCase.value, got, testCase.want)
		}
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts uses minimatch 10.2.6.
// brace-expansion counts the minus sign in the width of a padded number.
func TestMatchGlobNegativeBracePaddingIncludesSign(t *testing.T) {
	for _, testCase := range []struct {
		value string
		want  bool
	}{
		{"-01", true},
		{"-001", false},
		{"000", true},
		{"001", true},
	} {
		if got := MatchGlob("{-01..01}", testCase.value, false); got != testCase.want {
			t.Errorf("MatchGlob({-01..01}, %q) = %v, want %v", testCase.value, got, testCase.want)
		}
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts -> minimatch 10.2.6.
// An escaped hyphen in a character class is literal, not a range operator.
func TestMatchGlobEscapedClassHyphenIsLiteral(t *testing.T) {
	for _, testCase := range []struct {
		value string
		want  bool
	}{
		{"a", true}, {"-", true}, {"c", true}, {"b", false},
	} {
		if got := MatchGlob(`[a\-c]`, testCase.value, false); got != testCase.want {
			t.Errorf("escaped class against %q = %v, want %v", testCase.value, got, testCase.want)
		}
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts -> minimatch 10.2.6.
// brace-expansion preserves ${...} while still expanding later brace groups.
func TestMatchGlobDollarBracesStayLiteral(t *testing.T) {
	for _, testCase := range []struct {
		pattern, value string
		want           bool
	}{
		{"${a,b}", "${a,b}", true},
		{"${a,b}", "$a", false},
		{"${a,b}{1..2}", "${a,b}2", true},
		{"${a,b}{1..2}", "$a2", false},
	} {
		if got := MatchGlob(testCase.pattern, testCase.value, false); got != testCase.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", testCase.pattern, testCase.value, got, testCase.want)
		}
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts -> minimatch's brace-expansion
// dependency uses balanced-match, which finds a balanced inner group even when
// an earlier opening brace is unmatched.
func TestMatchGlobUnclosedOuterBraceKeepsInnerExpansion(t *testing.T) {
	if !MatchGlob("{{a,b}", "{a", false) {
		t.Fatal("unmatched outer brace prevented the inner comma group from expanding")
	}
	if MatchGlob("{{a,b}", "{{a,b}", false) {
		t.Fatal("expandable inner group was treated as literal")
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts -> minimatch 10.2.6.
// brace-expansion reparses a literal group followed by a comma and closing
// brace, allowing a later group to expand instead of stopping at the first.
func TestMatchGlobLiteralBraceBeforeCommaSet(t *testing.T) {
	for _, testCase := range []struct {
		pattern, value string
		want           bool
	}{
		{"{a},b}", "a}", true},
		{"{a},b}", "b", true},
		{"{a},b}", "{a},b}", false},
		{"{a}{b,c}", "{a}b", true},
		{"{a}{b,c}", "{a}c", true},
		{"{},a}b", "{},a}b", true},
		{"{},a}b", "ab", false},
	} {
		if got := MatchGlob(testCase.pattern, testCase.value, false); got != testCase.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", testCase.pattern, testCase.value, got, testCase.want)
		}
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts -> minimatch 10.2.6.
// The singleton [.] class becomes a literal dot, including after another dot.
func TestMatchGlobLiteralDotClassesMatchParentSegment(t *testing.T) {
	for _, pattern := range []string{".[.]", "[.][.]"} {
		if !MatchGlob(pattern, "..", false) {
			t.Errorf("MatchGlob(%q, ..) = false, want true", pattern)
		}
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts -> minimatch's brace-expansion
// uses JavaScript numbers. A sequence bound or step outside int64 must not
// turn into its first digit or overflow into a sequence in the other direction.
func TestMatchGlobLargeBraceSequenceNumbers(t *testing.T) {
	for _, testCase := range []struct {
		pattern, value string
		want           bool
	}{
		{"{1..3..-9223372036854775808}", "1", true},
		{"{1..3..-9223372036854775808}", "-9223372036854775807", false},
		{"{9223372036854775808..9223372036854775809}", "9223372036854776000", true},
		{"{9223372036854775808..9223372036854775809}", "9", false},
	} {
		if got := MatchGlob(testCase.pattern, testCase.value, false); got != testCase.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", testCase.pattern, testCase.value, got, testCase.want)
		}
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts -> minimatch 10.2.6.
// When minimatch invokes brace-expansion, that layer consumes one of two
// backslashes before glob parsing. Without braces, minimatch skips that layer.
func TestMatchGlobBraceExpansionUnescapesBackslashPairs(t *testing.T) {
	for _, tc := range []struct {
		pattern, value string
		want           bool
	}{
		{`\\{a,b}`, "a", true},
		{`\\{a,b}`, `\a`, false},
		{`\\a`, `\a`, true},
		{`\\a`, "a", false},
		{`{a,\\{b,c}}`, "b", true},
	} {
		if got := MatchGlob(tc.pattern, tc.value, false); got != tc.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", tc.pattern, tc.value, got, tc.want)
		}
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts -> minimatch 10.2.6 skips
// brace-expansion when no brace group is present. A backslash pair then protects
// itself, rather than letting its second slash escape a following dot.
func TestMatchGlobBackslashPairBeforeLiteralDot(t *testing.T) {
	if !MatchGlob(`\\..\,a`, `\..,a`, false) {
		t.Fatal("backslash pair was consumed as an escape for the following dot")
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts -> minimatch 10.2.6.
// An alphabetic range crossing backslash contains an empty member. Whether it
// survives is decided by the first group, not reset by a later sequence.
func TestMatchGlobFirstBraceGroupControlsEmptyResults(t *testing.T) {
	if MatchGlob("{,}{Z..a}", "", false) {
		t.Fatal("later sequence kept an empty result discarded by the leading comma group")
	}
	if !MatchGlob("{Z..a}", "", false) {
		t.Fatal("leading alphabetic sequence must keep its empty backslash member")
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts -> minimatch's brace-expansion
// stops when a JavaScript sequence comparison becomes false, including NaN
// produced by adding opposite infinities.
func TestMatchGlobInfiniteBraceStepDoesNotProduceNaN(t *testing.T) {
	huge := strings.Repeat("9", 400)
	pattern := "{-" + huge + "..1.." + huge + "}"
	if MatchGlob(pattern, "NaN", false) {
		t.Fatal("sequence emitted NaN after its numeric comparison became false")
	}
	if !MatchGlob(pattern, "-Infinity", false) {
		t.Fatal("sequence lost its initial infinite bound")
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts -> brace-expansion's comma-set
// rewrite uses a JavaScript dot without dotAll, so no JS line terminator may
// be crossed while looking for the later closing brace.
func TestMatchGlobBraceRewriteDoesNotCrossLineTerminators(t *testing.T) {
	for _, separator := range []string{"\n", "\r", "\u2028", "\u2029"} {
		pattern := "{a}," + separator + "}"
		if !MatchGlob(pattern, pattern, false) {
			t.Errorf("literal pattern %q was rewritten across a line terminator", pattern)
		}
	}
}

// Reference: pi v1.4.0 core/model-resolver.ts -> minimatch 10.2.6 parseClass.
// Out-of-order ranges are discarded. If none of the class remains, it matches
// nothing even when negated, rather than becoming a universal character class.
func TestMatchGlobInvalidNegatedRangeMatchesNothing(t *testing.T) {
	for _, tc := range []struct {
		pattern, value string
		want           bool
	}{
		{"[!z-a]", "x", false},
		{"[^z-a]", "x", false},
		{"[!z-aq]", "x", true},
		{"[!z-aq]", "q", false},
	} {
		if got := MatchGlob(tc.pattern, tc.value, false); got != tc.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", tc.pattern, tc.value, got, tc.want)
		}
	}
}

// TestMatchGlobEscapedSuffixFastPath pins D262's one remaining difference:
// minimatch's fast path for "*<literal>" and "?<literal>" patterns compares the
// raw escape text, so `*\}` does not match "}", while the port (and minimatch's
// own compiled regex) matches the escaped character.
func TestMatchGlobEscapedSuffixFastPath(t *testing.T) {
	cases := []struct{ pattern, value string }{
		{`*\}`, "}"},
		{`x*\}`, "x}"},
		{`?\}`, "x}"},
		{`*\}`, "2.{}"},
	}
	for _, testCase := range cases {
		if !MatchGlob(testCase.pattern, testCase.value, true) {
			t.Errorf("MatchGlob(%q, %q) = false; the port matches the escaped character", testCase.pattern, testCase.value)
		}
	}
}

// coding.MatchGlob is a hand port of the minimatch subset the model-scope
// resolution uses, so the corpus is generated by the library itself
// (testdata/glob-minimatch/generate.mjs, nocase like the caller) instead of by
// the port's own expectations.
func TestMatchGlobMatchesMinimatch(t *testing.T) {
	raw, err := os.ReadFile("testdata/glob-minimatch/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Cases []struct {
			Pattern string `json:"pattern"`
			Value   string `json:"value"`
			Match   bool   `json:"match"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if len(golden.Cases) == 0 {
		t.Fatal("golden has no cases")
	}
	for _, testCase := range golden.Cases {
		if got := MatchGlob(testCase.Pattern, testCase.Value, true); got != testCase.Match {
			t.Errorf("MatchGlob(%q, %q, nocase) = %v, minimatch says %v",
				testCase.Pattern, testCase.Value, got, testCase.Match)
		}
	}
}

// minimatch 11.0.9 turns a class that holds only a dot into a literal dot, but
// not when `nocase` makes it a case-folding matcher: then the class counts as a
// wildcard for the leading-dot rule, so `[.]a` does not match `.a` with `dot`
// off. `[.]` alone and `.[.]`/`[.][.]` against ".." match in both modes.
func TestMatchGlobLiteralDotClassUnderNocase(t *testing.T) {
	for _, tc := range []struct {
		pattern, value string
		nocase, dot    bool
		want           bool
	}{
		{"[.]a", ".a", true, false, false},
		{"[.]a", ".a", false, false, true},
		{"[.]a", ".a", true, true, true},
		{"[.]*", ".git", true, false, false},
		{"[.]*", ".git", true, true, true},
		{"[.]", ".", true, false, true},
		{".[.]", "..", true, false, true},
		{"[.][.]", "..", true, false, true},
	} {
		var got bool
		if tc.dot {
			got = MatchGlobDot(tc.pattern, tc.value, tc.nocase)
		} else {
			got = MatchGlob(tc.pattern, tc.value, tc.nocase)
		}
		if got != tc.want {
			t.Errorf("MatchGlob(%q, %q, nocase=%v, dot=%v) = %v, want %v",
				tc.pattern, tc.value, tc.nocase, tc.dot, got, tc.want)
		}
	}
}

// pi v1.10.0 23b38e60d resolves minimatch 11.0.9, whose POSIX classes come
// from @isaacs/nonrecursive-glob-match parse-class.js: `[:space:]` is
// `\p{Z}\t\r\n\v\f`, `[:print:]` is not `\p{C}`, `[:graph:]` is neither `\p{Z}`
// nor `\p{C}`, and `[:upper:]` is `\p{Lu}` (nocase folds through case closure).
// Go's unicode.IsSpace includes U+0085 (category Cc), and an unassigned or
// titlecase rune took the wrong branch.
func TestMatchGlobPosixClassMatchesUnicodeCategory(t *testing.T) {
	for _, testCase := range []struct {
		pattern, value string
		nocase, want   bool
	}{
		{"[[:space:]]", "\u0085", false, false},
		{"[[:space:]]", "\u00a0", false, true},
		{"[[:space:]]", "\u2028", false, true},
		{"[[:print:]]", "\u0378", false, false},
		{"[[:print:]]", "\ue000", false, false},
		{"[[:print:]]", "\u2028", false, true},
		{"[[:print:]]", "\u0000", false, false},
		{"[[:graph:]]", "\u0378", false, false},
		{"[[:graph:]]", "\u2028", false, false},
		{"[[:graph:]]", "\u00a0", false, false},
		{"[[:graph:]]", "a", false, true},
		{"[[:upper:]]", "\u01c5", false, false},
		{"[[:upper:]]", "\u01c5", true, true},
		{"[[:upper:]]", "\u01c4", false, true},
		{"[[:lower:]]", "\u01c5", false, false},
		{"[[:alpha:]]", "\u01c5", false, true},
	} {
		if got := MatchGlob(testCase.pattern, testCase.value, testCase.nocase); got != testCase.want {
			t.Errorf("MatchGlob(%q, U+%04X, nocase=%v) = %v, want %v",
				testCase.pattern, []rune(testCase.value)[0], testCase.nocase, got, testCase.want)
		}
	}
}

// parse-class.js rejects a POSIX class that follows a pending range start
// (`[a-[:alpha:]]`) and consumes the rest of the pattern as noMatch. Treating
// `[` as the range endpoint left the outer `]` as a literal suffix, so values
// such as "a]" matched.
func TestMatchGlobPosixClassAfterRangePoisonsSegment(t *testing.T) {
	for _, testCase := range []struct{ pattern, value string }{
		{`[a-[:alpha:]]`, "a]"},
		{`[a-[:alpha:]]`, ":]"},
		{`[a-[:digit:]]x`, "a]x"},
	} {
		if MatchGlob(testCase.pattern, testCase.value, false) {
			t.Errorf("MatchGlob(%q, %q) = true, want false", testCase.pattern, testCase.value)
		}
	}
}
