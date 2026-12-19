package coding

import (
	"testing"
)

// pi v1.5.0 (f9a26365) pins node_modules/ignore, whose `scanBracket` reads a
// bracket expression with the grammar of git's wildmatch.c: a leading `!` or
// `^` negates, a leading `]` is a member, `[:name:]` is one of the twelve POSIX
// ASCII classes, an out-of-order range keeps its lower bound, and an
// unterminated expression (or an unknown POSIX class) makes the whole pattern
// match nothing. A bracket expression never matches a path separator.
//
// These cases were measured from the pinned package.
func TestSkillIgnoreBracketExpressionsMatchNodeIgnore(t *testing.T) {
	cases := []struct {
		pattern string
		path    string
		ignored bool
	}{
		// A leading `^` negates exactly like `!`; the old translation read it
		// as the literal member `^`, which inverted the rule.
		{"[^a]", "a", false},
		{"[^a]", "b", true},
		{"[^a]", "^", true},
		{"[^a]", "x/y", true},
		{"[!a]", "a", false},
		{"[!a]", "b", true},
		{"[^a-c]", "d", true},
		{"[^a-c]", "b", false},
		// POSIX ASCII classes.
		{"[[:alpha:]]", "a", true},
		{"[[:alpha:]]", "Z", true},
		{"[[:alpha:]]", "1", false},
		{"[[:digit:]]", "1", true},
		{"[[:digit:]]", "a", false},
		{"[[:upper:]]", "A", true},
		{"[[:upper:]]", "a", true}, // node-ignore compiles with the `i` flag
		{"[[:lower:]]", "a", true},
		{"[[:alnum:]]", "9", true},
		{"[[:space:]]", " ", true},
		{"[[:punct:]]", "!", true},
		{"[[:xdigit:]]", "f", true},
		{"[[:blank:]]", "\t", true},
		{"[[:alpha:]0-9]", "7", true},
		{"[a[:digit:]z]", "5", true},
		// A `]` right after `[` or `[!` is a member, not the terminator.
		{"[]]", "]", true},
		{"[]]", "a", false},
		{"[!]]", "a", true},
		{"[!]]", "]", false},
		// An out-of-order range matches its lower bound only.
		{"[c-a]", "c", true},
		{"[c-a]", "a", false},
		// Escaped members.
		{"[\\]]", "]", true},
		{"[\\-]", "-", true},
		{"[--0]", "-", true},
		{"[--0]", ".", true},
		{"[--0]", "0", true},
		{"[--0]", "1", false},
		// A bracket expression never matches a path separator.
		{"[a/b]", "x/y", false},
		{"[!-~]", "x/y", true},
		// Members that look like wildcards are literal.
		{"[*]", "*", true},
		{"[?]", "?", true},
	}
	for _, c := range cases {
		rule, ok := parseSkillIgnoreRule(c.pattern, "")
		if !ok {
			t.Errorf("%q: rule dropped", c.pattern)
			continue
		}
		if got := skillPathIgnored(c.path, false, []skillIgnoreRule{rule}); got != c.ignored {
			t.Errorf("%q on %q = %v, want %v", c.pattern, c.path, got, c.ignored)
		}
	}
}

// TestSkillIgnoreUnterminatedBracketMatchesNothing pins the wildmatch
// `WM_ABORT_ALL` outcome: a pattern whose bracket expression never closes
// matches no path at all.
func TestSkillIgnoreUnterminatedBracketMatchesNothing(t *testing.T) {
	for _, pattern := range []string{"[alpha", "a[b", "[[:nosuch:]]*", "[[:alpha:]*"} {
		rule, ok := parseSkillIgnoreRule(pattern, "")
		if !ok {
			continue // Dropping the rule is the same outcome as matching nothing.
		}
		for _, path := range []string{"a", "alpha", "[alpha", "b", "z"} {
			if skillPathIgnored(path, true, []skillIgnoreRule{rule}) {
				t.Errorf("%q ignored %q; an aborted pattern matches nothing", pattern, path)
			}
		}
	}
}

// TestSkillIgnoreMatchesCaseInsensitivelyWithoutFoldingThePattern pins the
// `i`-flag half of the port: node-ignore compares raw characters when it
// decides whether a `-` opens a range, so `[a-Z]` drops the reversed range and
// keeps only `a`, and the `i` flag then also matches `A`. Folding the pattern
// to lower case first turned `[a-Z]` into `[a-z]`, which matched every letter.
func TestSkillIgnoreMatchesCaseInsensitivelyWithoutFoldingThePattern(t *testing.T) {
	cases := []struct {
		pattern string
		path    string
		ignored bool
	}{
		{"[a-Z]", "a", true},
		{"[a-Z]", "A", true},
		{"[a-Z]", "m", false},
		{"[a-Z]", "Z", false},
		{"[z-a]", "z", true},
		{"[z-a]", "a", false},
		{"[A-z]", "m", true},
		{"[M-P]", "n", true},
		{"[[:upper:]]", "m", true},
		{"[[:lower:]]", "M", true},
	}
	for _, c := range cases {
		rule, ok := parseSkillIgnoreRule(c.pattern, "")
		if !ok {
			t.Errorf("%q: rule dropped", c.pattern)
			continue
		}
		if got := skillPathIgnored(c.path, false, []skillIgnoreRule{rule}); got != c.ignored {
			t.Errorf("%q on %q = %v, want %v", c.pattern, c.path, got, c.ignored)
		}
	}
}

// node-ignore compiles its rules with JavaScript's `i` flag, whose
// Canonicalize does not map a non-ASCII rune onto an ASCII uppercase, so the
// long s (U+017F) is not an "s" and `[a-z]` does not match it. Measured from
// the pinned package: ignore().add("s").ignores("\u017F") is false and
// ignore().add("[a-z]").ignores("\u017F") is false. pier compiled with Go's
// `(?i)`, which folds it, so a .skillignore rule matched paths the pinned
// matcher leaves alone (D826).
func TestSkillIgnoreRulesFoldASCIIOnly(t *testing.T) {
	for _, testCase := range []struct {
		pattern, path string
		ignored       bool
	}{
		{"s", "\u017F", false},
		{"S", "\u017F", false},
		{"[a-z]", "\u017F", false},
		{"[A-Z]", "\u017F", false},
		{"s", "s", true},
		{"s", "S", true},
		{"[a-z]", "S", true},
		{"*", "\u017F", true}, // a wildcard is not a case question
	} {
		rule, ok := parseSkillIgnoreRule(testCase.pattern, "")
		if !ok {
			t.Errorf("%q: rule dropped", testCase.pattern)
			continue
		}
		if got := skillPathIgnored(testCase.path, false, []skillIgnoreRule{rule}); got != testCase.ignored {
			t.Errorf("%q on %q = %v, want %v", testCase.pattern, testCase.path, got, testCase.ignored)
		}
	}
}

// node-ignore compiles its rules with JavaScript's `i` flag, whose
// Canonicalize maps a BMP rune to its single-rune uppercase unless that would
// move a non-ASCII rune into ASCII. So non-ASCII case pairs such as Ä/ä and
// σ/ς/Σ fold, while İ and ſ do not fold onto ASCII i/s. The port lowercased the
// path and folded ASCII only, which both missed non-ASCII case pairs and let
// İ match i.
func TestSkillIgnoreRulesUseJavaScriptCaseCanonicalization(t *testing.T) {
	for _, testCase := range []struct {
		pattern, path string
		ignored       bool
	}{
		{"Ä", "ä", true},
		{"ä", "Ä", true},
		{"Ä.md", "x/ä.md", true},
		{"σ", "ς", true},
		{"ς", "Σ", true},
		{"σ", "Σ", true},
		{"[ä-ö]", "Ä", true},
		{"[Ä-Ö]", "ä", true},
		{"[α-ω]", "ς", true},
		{"[a-z]", "Ä", false},
		{"[A-z]", "_", true},
		{"İ", "i", false},
		{"i", "İ", false},
		{"i", "I", true},
	} {
		rule, ok := parseSkillIgnoreRule(testCase.pattern, "")
		if !ok {
			t.Errorf("%q: rule dropped", testCase.pattern)
			continue
		}
		if got := skillPathIgnored(testCase.path, false, []skillIgnoreRule{rule}); got != testCase.ignored {
			t.Errorf("%q on %q = %v, want %v", testCase.pattern, testCase.path, got, testCase.ignored)
		}
	}
}
