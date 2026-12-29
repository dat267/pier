package highlight

import (
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

// The first-byte set is a safe over-approximation: a byte that can begin a
// non-empty match must be in it, or the engine's per-byte dispatch skips a real
// match. The JavaScript corpus provides the patterns and inputs, and the port's
// own compiled matcher supplies the matches, so this checks the set against
// everything the corpus can match without trusting the recorded JS indices.
func TestRuleFirstByteSetNeverExcludesAMatch(t *testing.T) {
	data, err := os.ReadFile("testdata/js-regex/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Source string `json:"source"`
		Flags  string `json:"flags"`
		Inputs []struct {
			Input string `json:"input"`
		} `json:"inputs"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, tc := range cases {
		set, usable := ruleFirstByteSet(preparePattern(tc.Source), strings.Contains(tc.Flags, "i"))
		if !usable {
			continue
		}
		re, err := compilePattern(tc.Source, tc.Flags)
		if err != nil {
			continue
		}
		for _, in := range tc.Inputs {
			encoded := encodeCodeUnitsString(in.Input)
			for _, match := range re.FindAllStringIndex(encoded, -1) {
				if match[0] == match[1] {
					continue
				}
				checked++
				if strings.IndexByte(set, encoded[match[0]]) < 0 {
					t.Fatalf("%q on %q: match starts with byte %#x, which the set %q omits",
						tc.Source, in.Input, encoded[match[0]], set)
				}
			}
		}
	}
	if checked < 1000 {
		t.Fatalf("only %d matches checked", checked)
	}
}

func TestMinMatchLenAndLeadingContext(t *testing.T) {
	lengths := map[string]int{
		"a": 1, "ab": 2, "a*": 0, "a+": 1, "a?": 0, "(?:ab|a)": 1, "(?:ab|abc)": 2,
		"a{2,3}": 2, "a{0,3}": 0, "": 0, "\\b": 0, "\\bword": 4, "(a)(b)": 2,
	}
	for source, want := range lengths {
		parsed := parsePattern(source)
		if parsed == nil {
			t.Fatalf("%q did not parse", source)
		}
		if got := minMatchLen(parsed); got != want {
			t.Errorf("minMatchLen(%q) = %d, want %d", source, got, want)
		}
	}
	context := map[string]bool{
		"\\bword": true, "\\Bword": true, "^word": true, "\\Aword": true,
		"(?:^|x)word": true, "\\s*\\bword": true, "word\\b": false, "a\\b": false,
		"word": false, "(?:a|b)": false,
	}
	for source, want := range context {
		parsed := parsePattern(source)
		if parsed == nil {
			t.Fatalf("%q did not parse", source)
		}
		if got := leadingContextSensitive(parsed); got != want {
			t.Errorf("leadingContextSensitive(%q) = %v, want %v", source, got, want)
		}
	}
}

// The first-byte table is an over-approximation used to SKIP bytes. If it ever
// excludes a byte that can begin a match, the skip drops a real match. Exercise
// every language's compiled matcher over a byte-per-input corpus and check that
// turning the table off cannot find a match the table-enabled path missed.
func TestFirstByteTableNeverSkipsAMatch(t *testing.T) {
	var corpus []string
	for b := range 256 {
		corpus = append(corpus,
			string([]byte{byte(b)}),
			string([]byte{byte(b), 'a', 'b'}),
			"x"+string([]byte{byte(b)})+"y",
			" "+string([]byte{byte(b)})+" ",
		)
	}
	corpus = append(corpus, "a b", "1a", "_x", "é", "日本", "  ", "\t\n", "$1", "@x",
		"#c\n", "//c\n", "/*c*/", "0x1F", "1.5e3", "<a>", "{{x}}", "%s", "END")
	var checked, totalTables, totalUnsafe atomic.Int64
	for _, name := range Languages() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lang, err := getCompiledLanguage(name)
			if err != nil {
				t.Fatal(err)
			}
			seen := map[*compiledMode]bool{}
			localChecked, localTables, localUnsafe := 0, 0, 0
			var walk func(m *compiledMode)
			walk = func(m *compiledMode) {
				if m == nil || seen[m] {
					return
				}
				seen[m] = true
				defer func() {
					for _, c := range m.contains {
						walk(c)
					}
					walk(m.starts)
				}()
				if m.matcher == nil {
					return
				}
				inner := m.matcher.getMatcher(0)
				if inner == nil || !inner.hasFirstBytes || !inner.dispatch {
					return
				}
				localTables++
				for _, in := range corpus {
					// Compare the DISPATCH (table-guided) against the plain SCAN of the
					// same matcher: that isolates the table, since turning dispatch off
					// would also change the code path being tested.
					withTable := inner.execDispatch(in, 0, true, nil)
					withoutTable := inner.execScan(in, 0, true, nil)
					// A zero-length match is not a "match" for a skip decision: both
					// paths return it, and the walk ignores it.
					if withoutTable != nil && len(withoutTable.group(0)) == 0 {
						continue
					}
					localChecked++
					if withTable == nil && withoutTable != nil {
						localUnsafe++
						if localUnsafe <= 3 {
							t.Logf("UNSAFE lang=%s input=%q full=idx%d %q", name, in, withoutTable.index, withoutTable.group(0))
						}
					}
				}
			}
			walk(lang.root)
			checked.Add(int64(localChecked))
			totalTables.Add(int64(localTables))
			totalUnsafe.Add(int64(localUnsafe))
			if localUnsafe > 0 {
				t.Errorf("%s: %d first-byte tables dropped a real match", name, localUnsafe)
			}
		})
	}
	t.Cleanup(func() {
		t.Logf("%d candidates checked across %d dispatch tables", checked.Load(), totalTables.Load())
		if unsafe := totalUnsafe.Load(); unsafe > 0 {
			t.Errorf("%d first-byte tables dropped a real match", unsafe)
		}
	})
}

// A folded literal's first byte set must cover the whole simple fold orbit, not
// just the upper and lower case: k, K and U+212A (KELVIN SIGN) fold together,
// and only U+212A starts with byte 0xE2. Missing it made the walk reject
// `(?i)k` at a KELVIN SIGN, where the regexp matches. JavaScript's own case
// folding is not Unicode-aware here, so this is the port's set being complete
// for what Go's regexp (and so the dispatch) can match, which is what keeps the
// walk equal to the regexp it stands in for (D560).
func TestFoldedLiteralFirstBytesCoverTheFoldOrbit(t *testing.T) {
	for _, tc := range []struct{ source, input string }{
		{`k`, "\u212A"},
		{`s`, "\u017F"},
		{`\u212A`, "k"},
		{`[a-z]`, "K"},
	} {
		set, usable := ruleFirstByteSet(preparePattern(tc.source), true)
		if !usable {
			t.Fatalf("%q reported no first-byte set", tc.source)
		}
		re, err := compilePattern(tc.source, "i")
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range re.FindAllStringIndex(tc.input, -1) {
			if match[0] == match[1] {
				continue
			}
			if strings.IndexByte(set, tc.input[match[0]]) < 0 {
				t.Fatalf("%q matches %q at byte %#x, which the set %q omits",
					tc.source, tc.input, tc.input[match[0]], set)
			}
		}
	}
}
