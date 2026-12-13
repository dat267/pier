package tui

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Round 121 tests: the width foundation — ANSI extraction, sequence stripping,
// grapheme segmentation, and visible width.

func TestExtractANSICode(t *testing.T) {
	cases := []struct {
		text   string
		pos    int
		code   string
		length int
	}{
		{"\x1b[31mred", 0, "\x1b[31m", 5},
		{"\x1b[2K", 0, "\x1b[2K", 4},
		{"\x1b[38;5;196m", 0, "\x1b[38;5;196m", 11},
		{"\x1b]8;;https://x\x07link\x1b]8;;\x07", 0, "\x1b]8;;https://x\x07", 15},
		{"\x1b]8;;u\x1b\\", 0, "\x1b]8;;u\x1b\\", 8},
		{"\x1b_pi:c\x07", 0, "\x1b_pi:c\x07", 7},
		{"\x1b_pi:c\x1b\\", 0, "\x1b_pi:c\x1b\\", 8},
		{"plain", 0, "", 0},
		{"\x1b", 0, "", 0},
		{"\x1b[31m", 2, "", 0},
	}
	for _, testCase := range cases {
		code, length := ExtractANSICode(testCase.text, testCase.pos)
		if code != testCase.code || length != testCase.length {
			t.Errorf("ExtractANSICode(%q, %d) = %q, %d; want %q, %d",
				testCase.text, testCase.pos, code, length, testCase.code, testCase.length)
		}
	}
}

func TestStripTerminalSequences(t *testing.T) {
	cases := map[string]string{
		"\x1b[31mred\x1b[0m":                    "red",
		"\x1b]8;;https://x\x07link\x1b]8;;\x07": "link",
		"plain text":                            "plain text",
		"a\x1b_pi:c\x07b":                       "ab",
		"\x1b[38;5;196mcolor\x1b[0m":            "color",
	}
	for input, want := range cases {
		if got := StripTerminalSequences(input); got != want {
			t.Errorf("StripTerminalSequences(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSegmentGraphemes(t *testing.T) {
	cases := []struct {
		input string
		want  []string
	}{
		{"abc", []string{"a", "b", "c"}},
		{"", nil},
		{"caf\u00e9", []string{"c", "a", "f", "\u00e9"}},
		{"a\u0301", []string{"a\u0301"}}, // a + combining acute: one cluster
		{"\U0001F468\u200d\U0001F469\u200d\U0001F467", []string{"\U0001F468\u200d\U0001F469\u200d\U0001F467"}}, // ZWJ family
		{"\U0001F1E9\U0001F1EAx", []string{"\U0001F1E9\U0001F1EA", "x"}},                                       // flag
		{"\u0915\u094d\u0937", []string{"\u0915\u094d\u0937"}},                                                 // Devanagari cluster
	}
	for _, testCase := range cases {
		got := segmentGraphemes(testCase.input)
		if strings.Join(got, "|") != strings.Join(testCase.want, "|") {
			t.Errorf("segmentGraphemes(%q) = %q, want %q", testCase.input, got, testCase.want)
		}
	}
}

func TestVisibleWidthASCII(t *testing.T) {
	if got := VisibleWidth(""); got != 0 {
		t.Fatalf("empty = %d", got)
	}
	if got := VisibleWidth("hello"); got != 5 {
		t.Fatalf("hello = %d", got)
	}
	// Tab counts three.
	if got := VisibleWidth("\t"); got != 3 {
		t.Fatalf("tab = %d", got)
	}
	// Terminal sequences are invisible.
	if got := VisibleWidth("\x1b[31mab\x1b[0m"); got != 2 {
		t.Fatalf("ansi = %d", got)
	}
	// The cursor marker is invisible.
	if got := VisibleWidth("a\x1b_pi:c\x07b"); got != 2 {
		t.Fatalf("marker = %d", got)
	}
}

func TestVisibleWidthWide(t *testing.T) {
	cases := map[string]int{
		"\u65e5\u672c\u8a9e":                   6,  // CJK: double width
		"\uff21\uff22":                         4,  // fullwidth forms
		"caf\u00e9":                            4,  // latin
		"\u00e9":                               1,  // precomposed
		"a\u0301":                              1,  // combining mark adds nothing
		"\U0001F600":                           2,  // emoji
		"\U0001F1E9\U0001F1EA":                 2,  // flag
		"\u2192":                               1,  // arrows are narrow
		"\u203b":                               1,  // ambiguous width counts one (get-east-asian-width default)
		"\u65e5\u672c\u8a9e\u30c6\u30b9\u30c8": 12, // six wide runes
	}
	for input, want := range cases {
		if got := VisibleWidth(input); got != want {
			t.Errorf("VisibleWidth(%q) = %d, want %d", input, got, want)
		}
	}
}

func TestVisibleWidthCache(t *testing.T) {
	// Cached and computed values agree.
	first := VisibleWidth("日本語テスト")
	second := VisibleWidth("日本語テスト")
	if first != second || first != 12 {
		t.Fatalf("width = %d vs %d", first, second)
	}
	// Cache churn keeps results stable.
	for index := range 600 {
		VisibleWidth(strings.Repeat("x", index+1) + "日")
	}
	if got := VisibleWidth("日本語テスト"); got != 12 {
		t.Fatalf("width after churn = %d", got)
	}
}

func TestGraphemeWidthSpecials(t *testing.T) {
	// Combining marks alone are zero width.
	if got := graphemeWidth("\u0301"); got != 0 {
		t.Fatalf("mark = %d", got)
	}
	// ZWJ is zero width.
	if got := graphemeWidth("\u200d"); got != 0 {
		t.Fatalf("zwj = %d", got)
	}
	// Tab is three.
	if got := graphemeWidth("\t"); got != 3 {
		t.Fatalf("tab = %d", got)
	}
}

// TestWidthCacheEvictsInBatches pins the eviction amortization: the cache was
// counted by ranging it (a full sync.Map walk) once per miss, so a full cache
// cost O(cache) per miss — the scroll benchmark spent ~8% of a warm frame in
// the sync.Map iterator alone. A full cache must therefore drop a batch of
// entries, not one per miss, and must stay bounded.
func TestWidthCacheEvictsInBatches(t *testing.T) {
	// Exercise a small cache so filling it stays fast under -race; the
	// production cap is much larger.
	previousCap := widthCacheCap
	widthCacheCap = 128
	resetWidthCacheForTest()
	t.Cleanup(func() {
		widthCacheCap = previousCap
		resetWidthCacheForTest()
	})
	// The cache is process-global, so the probe keys must be unique per run
	// (the suite runs with -count=2).
	widthCacheProbeNonce++
	fillUntilFull := func() {
		for index := 0; index < widthCacheCap*4; index++ {
			VisibleWidth(fmt.Sprintf("batch-probe-%d-%d日", widthCacheProbeNonce, index))
			if widthCacheEntryCount() >= widthCacheSize {
				return
			}
		}
	}
	fillUntilFull()
	before := widthCacheEntryCount()
	if before != widthCacheCap {
		t.Fatalf("cache filled to %d entries, want the cap %d", before, widthCacheCap)
	}
	VisibleWidth(fmt.Sprintf("batch-probe-%d-overflow-日", widthCacheProbeNonce))
	after := widthCacheEntryCount()
	if after > widthCacheCap {
		t.Fatalf("cache size %d exceeds the cap after a miss", after)
	}
	if dropped := before - after; dropped < 2 {
		t.Fatalf("a full cache dropped %d entries on one miss; want a batch so eviction is amortized", dropped)
	}
	// Eviction must not corrupt the memoized widths.
	if got := VisibleWidth("日本語テスト"); got != 12 {
		t.Fatalf("width after eviction = %d", got)
	}
}

// widthCacheProbeNonce keeps the eviction probe's keys unique between runs.
var widthCacheProbeNonce int

// TestVisibleWidthStyledTextMatchesPlainText covers the printable-ASCII
// short-circuit added for D164: wrapping, padding and painting measure every
// visible line of every frame through VisibleWidth, and a styled line carries
// escapes, so it never reached the plain-ASCII fast path and instead allocated
// a grapheme slice and range-searched twice per character. The short-circuit
// must not change the answer — including for wide runes and emoji sitting
// behind escapes, which must still take the grapheme walk.
func TestVisibleWidthStyledTextMatchesPlainText(t *testing.T) {
	cases := []struct{ styled, plain string }{
		{"\x1b[38;2;138;190;183mhello world\x1b[39m", "hello world"},
		{"\x1b[48;2;40;50;40m padded \x1b[49m", " padded "},
		{"\x1b[31ma\tb\x1b[0m", "a\tb"},
		{"\x1b]8;;https://x\x07link\x1b]8;;\x07", "link"},
		{"\x1b[1m日本語\x1b[22m", "日本語"},
		{"\x1b[31mwide 日 tail\x1b[0m", "wide 日 tail"},
		{"\x1b[31memoji 😀 tail\x1b[0m", "emoji 😀 tail"},
		{"\x1b[31me\u0301\x1b[0m", "e\u0301"},
	}
	for _, testCase := range cases {
		want := VisibleWidth(testCase.plain)
		if got := VisibleWidth(testCase.styled); got != want {
			t.Errorf("VisibleWidth(%q) = %d, want %d (plain %q)",
				testCase.styled, got, want, testCase.plain)
		}
	}
}

// styledWidthProbeLine builds the kind of line the render pipeline measures by
// the thousand (a styled tool-output row) with a distinct key per iteration,
// so the width memo — 512 entries, far fewer than a real frame touches —
// cannot answer and the measured path is the one a large transcript keeps the
// cache in.
func styledWidthProbeLine(index int) string {
	return fmt.Sprintf("\x1b[38;2;138;190;183mok  github.com/dat267/pier/coding  0.12s (line %d)\x1b[39m", index)
}

// BenchmarkVisibleWidthStyledLineMiss measures the D164 short-circuit: a styled
// line is stripped, and printable-ASCII content answers with its byte count
// instead of a grapheme walk.
func BenchmarkVisibleWidthStyledLineMiss(b *testing.B) {
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		VisibleWidth(styledWidthProbeLine(i))
	}
}

// BenchmarkVisibleWidthStyledLineGraphemeWalk is the same line measured through
// the walk the short-circuit replaces (segmentGraphemes allocates one string
// header per byte, graphemeWidth decodes and range-searches per character). It
// skips the memo, so it understates the old cost rather than overstating it.
func BenchmarkVisibleWidthStyledLineGraphemeWalk(b *testing.B) {
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		clean := StripTerminalSequences(styledWidthProbeLine(i))
		total := 0
		for _, segment := range segmentGraphemes(clean) {
			total += graphemeWidth(segment)
		}
		if total == 0 {
			b.Fatal("probe line measured zero wide")
		}
	}
}

// Hangul cluster rules GB7/GB8: LV joins a following V or T, while LVT joins
// only T. hangulTypeOf tells LV from LVT by the LVT syllable's (r-0xAC00)%28.
func TestGraphemeGroupsFollowTheHangulRules(t *testing.T) {
	for _, testCase := range []struct {
		text string
		want int
	}{
		{"\uAC00\u1161", 1}, // LV + V joins (GB7)
		{"\uAC00\u11A8", 1}, // LV + T joins (GB7)
		{"\uAC01\u11A8", 1}, // LVT + T joins (GB8)
		{"\uAC01\u1161", 2}, // LVT + V does not join
	} {
		if got := len(segmentGraphemes(testCase.text)); got != testCase.want {
			t.Fatalf("%+q clusters = %d, want %d", testCase.text, got, testCase.want)
		}
	}
}

// UAX #29 GB9c joins Consonant [Extend] Linker x Consonant: the linker joins a
// following consonant only when a consonant of the same script precedes the
// linker. The port tested only that the previous code point was a linker, so a
// linker that began the cluster still absorbed the next consonant. Reference:
// pi v1.7.0 (fb0fe823) packs a Devanagari virama after a regional indicator and
// the following Devanagari letter as two clusters (checked against the pin's
// Intl.Segmenter result), so a text that mixed the two measured two cells
// narrower here than in the pin; the reported case is "ก\U0001F1EF\U0001F1F5\u094D\u0915".
func TestGraphemeGroupsRequireAConsonantBeforeALinker(t *testing.T) {
	for _, testCase := range []struct {
		text string
		want []string
	}{
		// A consonant on both sides of the virama stays one cluster.
		{"\u0915\u094D\u0915", []string{"\u0915\u094D\u0915"}},
		// The linker begins the cluster after a regional indicator: no join.
		{"\U0001F1EF\U0001F1F5\u094D\u0915", []string{"\U0001F1EF\U0001F1F5\u094D", "\u0915"}},
		// A Latin letter before the linker is not a consonant of its script.
		{"a\u094D\u0915", []string{"a\u094D", "\u0915"}},
		// A linker with no consonant after it changes nothing.
		{"\U0001F1EF\U0001F1F5\u094D", []string{"\U0001F1EF\U0001F1F5\u094D"}},
		// The chain survives an Extend between the linker and the consonant:
		// Consonant [Extend Linker]* Linker [Extend Linker]* x Consonant. The
		// halfwidth voiced sound mark is an Extend, so the letter still joins.
		{"\u0915\u094D\uFF9E\u0915", []string{"\u0915\u094D\uFF9E\u0915"}},
		// A SpacingMark is not an Extend, so it closes the chain (see
		// TestGraphemeGroupsEndTheEmojiChainAtASpacingMark): the pin keeps
		// "\u0915\u094D\u093F\u0915" as two clusters and measures three cells.
		{"\u0915\u094D\u093F\u0915", []string{"\u0915\u094D\u093F", "\u0915"}},
	} {
		got := segmentGraphemes(testCase.text)
		if !slices.Equal(got, testCase.want) {
			t.Errorf("%+q clusters = %+q, want %+q", testCase.text, got, testCase.want)
		}
	}
}

// Rule GB11 joins ExtPict Extend* ZWJ x ExtPict: only Extend continues that
// chain. A SpacingMark (GCB SpacingMark, e.g. Devanagari vowel sign I U+093F)
// ends it, because it is not an Extend even though Go reports it as a Mark.
// Reference: pi v1.7.0 (fb0fe823) segments "\U0001F44D\U0001F3FD\u093F\u200D\U0001F916" as
// two clusters (thumb+modifier+I+ZWJ, robot) and measures five cells; the port
// kept the pictograph as the GB11 base across the spacing mark, joined the robot
// and reported three.
func TestGraphemeGroupsEndTheEmojiChainAtASpacingMark(t *testing.T) {
	for _, testCase := range []struct {
		text  string
		want  []string
		width int
	}{
		{"\U0001F44D\U0001F3FD\u093F\u200D\U0001F916", []string{"\U0001F44D\U0001F3FD\u093F\u200D", "\U0001F916"}, 5},
		// A combining (Mn) mark does continue the chain, so this stays one
		// cluster; the pin measures four cells for it (checked against the pin).
		{"\U0001F44D\U0001F3FD\u0301\u200D\U0001F916", []string{"\U0001F44D\U0001F3FD\u0301\u200D\U0001F916"}, 4},
	} {
		got := segmentGraphemes(testCase.text)
		if !slices.Equal(got, testCase.want) {
			t.Errorf("%+q clusters = %+q, want %+q", testCase.text, got, testCase.want)
		}
		if width := VisibleWidth(testCase.text); width != testCase.width {
			t.Errorf("%+q width = %d, want %d", testCase.text, width, testCase.width)
		}
	}
}

// TestSegmentGraphemesAttachesHalfwidthVoicingMarks pins against the pin's
// segmentation. Reference: pi v1.5.0 (f9a26365) packages/tui/src/utils.ts
// `visibleWidth` segments with `Intl.Segmenter`, whose cluster keeps a
// halfwidth katakana voiced (U+FF9E) or semi-voiced (U+FF9F) sound mark in the
// same grapheme as its base: UCD GraphemeBreakProperty.txt lists both as
// `Extend`. Pier split them, so a base with an early width return (a regional
// indicator here) had the mark counted a second time, one cell wider than the
// pin reports.
func TestSegmentGraphemesAttachesHalfwidthVoicingMarks(t *testing.T) {
	cases := []struct {
		text string
		want []string
	}{
		// ハ + voiced mark: one cluster on both sides; the width is 2 either way.
		{"ﾊﾞ", []string{"ﾊﾞ"}},
		// An unpaired regional indicator followed by the mark: one cluster on
		// the pin's segmenter, so the indicator's fixed width covers it.
		{"🇯ﾞ", []string{"🇯ﾞ"}},
		{"🇯ﾟ", []string{"🇯ﾟ"}},
		// A mark that begins the text stays its own cluster.
		{"ﾞﾊ", []string{"ﾞ", "ﾊ"}},
	}
	for _, tc := range cases {
		got := segmentGraphemes(tc.text)
		if len(got) != len(tc.want) {
			t.Fatalf("segmentGraphemes(%q) = %q, want %q", tc.text, got, tc.want)
		}
		for index := range got {
			if got[index] != tc.want[index] {
				t.Fatalf("segmentGraphemes(%q) = %q, want %q", tc.text, got, tc.want)
			}
		}
	}

	// The pin's visibleWidth: 2 for the indicator cluster, 2 for ハ+mark.
	for text, want := range map[string]int{"🇯ﾞ": 2, "🇯ﾟ": 2, "ﾊﾞ": 2, "ﾊﾟ": 2} {
		if got := VisibleWidth(text); got != want {
			t.Errorf("VisibleWidth(%q) = %d, want %d", text, got, want)
		}
	}
}

// incbConsonantRanges and incbLinkerRanges must be exactly Unicode 17's
// DerivedCoreProperties InCB=Consonant and InCB=Linker sets. They were a
// hand-written block map before: it joined a consonant only when it fell inside
// the linker's own script block, so Devanagari virama + Oriya/Bengali/Myanmar
// consonant split where ICU joins, and nine of the twenty linkers (Khmer,
// Kannada, Sinhala, Gurmukhi, Grantha, Tulu-Tigalari, ...) did not join at all.
//
// Reference: the Unicode 17.0.0 DerivedCoreProperties.txt InCB lines, 76
// Consonant ranges and 20 Linker code points.
func TestInCBTablesMatchUnicode17(t *testing.T) {
	wantConsonant := [][2]rune{
		{0x915, 0x939}, {0x958, 0x95F}, {0x978, 0x97F},
		{0x995, 0x9A8}, {0x9AA, 0x9B0}, {0x9B2, 0x9B2},
		{0x9B6, 0x9B9}, {0x9DC, 0x9DD}, {0x9DF, 0x9DF},
		{0x9F0, 0x9F1}, {0xA95, 0xAA8}, {0xAAA, 0xAB0},
		{0xAB2, 0xAB3}, {0xAB5, 0xAB9}, {0xAF9, 0xAF9},
		{0xB15, 0xB28}, {0xB2A, 0xB30}, {0xB32, 0xB33},
		{0xB35, 0xB39}, {0xB5C, 0xB5D}, {0xB5F, 0xB5F},
		{0xB71, 0xB71}, {0xC15, 0xC28}, {0xC2A, 0xC39},
		{0xC58, 0xC5A}, {0xD15, 0xD3A}, {0x1000, 0x102A},
		{0x103F, 0x103F}, {0x1050, 0x1055}, {0x105A, 0x105D},
		{0x1061, 0x1061}, {0x1065, 0x1066}, {0x106E, 0x1070},
		{0x1075, 0x1081}, {0x108E, 0x108E}, {0x1780, 0x17B3},
		{0x1A20, 0x1A54}, {0x1B0B, 0x1B0C}, {0x1B13, 0x1B33},
		{0x1B45, 0x1B4C}, {0x1B83, 0x1BA0}, {0x1BAE, 0x1BAF},
		{0x1BBB, 0x1BBD}, {0xA989, 0xA98B}, {0xA98F, 0xA9B2},
		{0xA9E0, 0xA9E4}, {0xA9E7, 0xA9EF}, {0xA9FA, 0xA9FE},
		{0xAA60, 0xAA6F}, {0xAA71, 0xAA73}, {0xAA7A, 0xAA7A},
		{0xAA7E, 0xAA7F}, {0xAAE0, 0xAAEA}, {0xABC0, 0xABDA},
		{0x10A00, 0x10A00}, {0x10A10, 0x10A13}, {0x10A15, 0x10A17},
		{0x10A19, 0x10A35}, {0x11103, 0x11126}, {0x11144, 0x11144},
		{0x11147, 0x11147}, {0x11380, 0x11389}, {0x1138B, 0x1138B},
		{0x1138E, 0x1138E}, {0x11390, 0x113B5}, {0x11900, 0x11906},
		{0x11909, 0x11909}, {0x1190C, 0x11913}, {0x11915, 0x11916},
		{0x11918, 0x1192F}, {0x11A00, 0x11A00}, {0x11A0B, 0x11A32},
		{0x11A50, 0x11A50}, {0x11A5C, 0x11A83}, {0x11F04, 0x11F10},
		{0x11F12, 0x11F33},
	}
	wantLinker := [][2]rune{
		{0x94D, 0x94D}, {0x9CD, 0x9CD}, {0xACD, 0xACD},
		{0xB4D, 0xB4D}, {0xC4D, 0xC4D}, {0xD4D, 0xD4D},
		{0x1039, 0x1039}, {0x17D2, 0x17D2}, {0x1A60, 0x1A60},
		{0x1B44, 0x1B44}, {0x1BAB, 0x1BAB}, {0xA9C0, 0xA9C0},
		{0xAAF6, 0xAAF6}, {0x10A3F, 0x10A3F}, {0x11133, 0x11133},
		{0x113D0, 0x113D0}, {0x1193E, 0x1193E}, {0x11A47, 0x11A47},
		{0x11A99, 0x11A99}, {0x11F42, 0x11F42},
	}
	for _, testCase := range []struct {
		name string
		got  [][2]rune
		want [][2]rune
	}{
		{"Consonant", incbConsonantRanges, wantConsonant},
		{"Linker", incbLinkerRanges, wantLinker},
	} {
		if len(testCase.got) != len(testCase.want) {
			t.Fatalf("incb%sRanges has %d ranges, want %d", testCase.name, len(testCase.got), len(testCase.want))
		}
		for i := range testCase.want {
			if testCase.got[i] != testCase.want[i] {
				t.Errorf("%s range %d = {0x%04X,0x%04X}, want {0x%04X,0x%04X}", testCase.name, i,
					testCase.got[i][0], testCase.got[i][1], testCase.want[i][0], testCase.want[i][1])
			}
		}
	}
	// The pin joins a Devanagari virama to an Oriya consonant (cross-script) and
	// splits at a Tamil one, which the block map got backwards.
	if got := len(segmentGraphemes("\u0915\u094D\u0B15")); got != 1 {
		t.Errorf("Devanagari KA + virama + Oriya KA = %d clusters, want 1", got)
	}
	if got := len(segmentGraphemes("\u0915\u094D\u0B95")); got != 2 {
		t.Errorf("Devanagari KA + virama + Tamil KA = %d clusters, want 2", got)
	}
}

// TestWidthCacheCapHoldsUnderConcurrentEviction pins D818: widthCacheStore
// counts evictions as Range visits, not as successful deletes. sync.Map.Delete
// removes nothing for a key another goroutine already evicted, so the batched
// counter subtraction over-counts and drives widthCacheEntries NEGATIVE — after
// which `Add(1) <= cap` is always true and the cache never evicts again.
func TestWidthCacheCapHoldsUnderConcurrentEviction(t *testing.T) {
	previousCap := widthCacheCap
	widthCacheCap = 128
	resetWidthCacheForTest()
	t.Cleanup(func() {
		widthCacheCap = previousCap
		resetWidthCacheForTest()
	})
	widthCacheProbeNonce++

	var wait sync.WaitGroup
	for worker := range 16 {
		wait.Go(func() {
			for index := range 400 {
				VisibleWidth(fmt.Sprintf("race-probe-%d-%d-%d日", widthCacheProbeNonce, worker, index))
			}
		})
	}
	wait.Wait()

	// The counter must never go negative, or the cap stops working entirely.
	if counter := widthCacheEntries.Load(); counter < 0 {
		t.Fatalf("widthCacheEntries = %d, want it non-negative", counter)
	}
	// The map must stay within the cap plus one batch: production bounds the
	// cache so a long session cannot grow it without limit.
	if entries := widthCacheEntryCount(); entries > widthCacheCap+widthCacheEvictBatch {
		t.Fatalf("cache holds %d entries, want at most cap+batch (%d)", entries, widthCacheCap+widthCacheEvictBatch)
	}
}

// framedWidthProbeLine is a distinct framed transcript row (the #12869 shape).
func framedWidthProbeLine(index int) string {
	return "\x1b[31m│ row " + fmt.Sprintf("%04d", index) + " │\x1b[0m"
}

// pi v1.10.0 1b1a70069 (utils.ts simpleVisibleWidth): box drawing and block
// elements are one column each and take the simple fast path, so a framed row
// measures without a grapheme walk even when the whole-line cache misses.
func TestVisibleWidthBoxDrawingTakesTheFastPath(t *testing.T) {
	var blocks strings.Builder
	for code := rune(0x2500); code <= 0x259f; code++ {
		blocks.WriteRune(code)
	}
	if got := VisibleWidth(blocks.String()); got != 160 {
		t.Fatalf("box drawing and block elements = %d columns, want 160", got)
	}
	if got := VisibleWidth("╭─╮\t█░"); got != 8 {
		t.Fatalf("framed tab line = %d columns, want 8", got)
	}
	if got := VisibleWidth("\x1b]8;;https://example.com\x07│link│\x1b]8;;\x07"); got != 6 {
		t.Fatalf("OSC link line = %d columns, want 6", got)
	}

	widthSegmentations.Store(0)
	for index := range 1024 {
		if got := VisibleWidth(framedWidthProbeLine(index)); got != 12 {
			t.Fatalf("framed row %d = %d columns, want 12", index, got)
		}
	}
	if got := widthSegmentations.Load(); got != 0 {
		t.Fatalf("%d distinct framed rows took the grapheme walk", got)
	}
}

// BenchmarkVisibleWidthFramedLineMiss measures distinct framed rows, which miss
// the whole-line cache (the #12869 shape).
func BenchmarkVisibleWidthFramedLineMiss(b *testing.B) {
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		VisibleWidth(framedWidthProbeLine(i))
	}
}

// pi v1.10.0 70c123c53 (packages/tui/src/utils.ts, "skip Intl.Segmenter for
// standalone characters"): Greek and Cyrillic are standalone units, so each
// letter is its own cluster, while Cyrillic combining marks stay on their base.
func TestSegmentGraphemesSplitsGreekAndCyrillicPerLetter(t *testing.T) {
	cases := map[string][]string{
		"Съешь":     {"С", "ъ", "е", "ш", "ь"},
		"Ξεσκεπάζω": {"Ξ", "ε", "σ", "κ", "ε", "π", "ά", "ζ", "ω"},
		"и\u0306":   {"и\u0306"},
		"и\u0483":   {"и\u0483"},
		"и\u0306о":  {"и\u0306", "о"},
		"a\u0301б":  {"a\u0301", "б"},
	}
	for text, want := range cases {
		got := segmentGraphemes(text)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("segmentGraphemes(%q) = %q, want %q", text, got, want)
		}
	}
}

// pi v1.10.0 70c123c53: cutting a standalone run out of a mixed text is only
// safe because both cut edges are cluster boundaries. This checks the pre-pass
// against the grouper alone over every class the ranges cover.
func TestSegmentGraphemesMatchesTheGrouper(t *testing.T) {
	corpus := []string{
		"Съешь же ещё этих мягких французских булок",
		"Ξεσκεπάζω την ψυχοφθόρα βδελυγμία",
		"e\u0301a\u0300o\u0308",
		"🇺🇸🏳️‍🌈",
		"한국어 조합",
		"ไทย",
		"\u0600\u0661٢", // Arabic number sign (Prepend) before a digit
		"a\r\nб\tc",
		"カタカナ、ひらがな漢字",
		"\u200b\u2028word",
	}
	for _, text := range corpus {
		got := segmentGraphemes(text)
		var want []string
		scanGraphemesComplex(text, func(segment string) bool {
			want = append(want, segment)
			return true
		})
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("segmentGraphemes(%q) = %q, want the grouper's %q", text, got, want)
		}
	}
}
