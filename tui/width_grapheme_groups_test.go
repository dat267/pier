package tui

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"unicode"
)

// TestSegmentGraphemesMatchesUAX29 covers the cluster boundaries upstream gets
// from Intl.Segmenter: Hangul jamo runs join, a ZWJ only joins an emoji when an
// extended pictograph precedes it, regional indicators pair up, and controls
// break on both sides. Each expectation was read off the reference
// (`new Intl.Segmenter(undefined, {granularity:"grapheme"})`).
func TestSegmentGraphemesMatchesUAX29(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  []string
	}{
		{"hangul syllable + trailing jamo", "\uba60\u11d0", []string{"\uba60\u11d0"}},
		{"hangul lead + vowel", "\u1100\u1160", []string{"\u1100\u1160"}},
		{"hangul lv + trailing jamo", "\uac00\u11a8", []string{"\uac00\u11a8"}},
		{"hangul trailing jamo run", "\u11a8\u11a8", []string{"\u11a8\u11a8"}},
		{"hangul lead + vowel + trailing", "\u1100\u1160\u11a8", []string{"\u1100\u1160\u11a8"}},
		{"zwj between non-emoji bases", "\u70b8\u200d\u30d0", []string{"\u70b8\u200d", "\u30d0"}},
		{"zwj emoji sequence", "\U0001F916\u200d\U0001F680", []string{"\U0001F916\u200d\U0001F680"}},
		{"zwj followed by a non-emoji", "\U0001F916\u200d\uff71", []string{"\U0001F916\u200d", "\uff71"}},
		{"heart zwj pizza", "\u2764\ufe0f\u200d\U0001F355", []string{"\u2764\ufe0f\u200d\U0001F355"}},
		{"regional indicators pair", "\U0001F1E6\U0001F1E7\U0001F1E8", []string{"\U0001F1E6\U0001F1E7", "\U0001F1E8"}},
		{"keycap base followed by zwj", "1\u200d\U0001F31B", []string{"1\u200d", "\U0001F31B"}},
		{"indic linker joins a consonant", "\u0915\u094d\u0937\u094d\u091f", []string{"\u0915\u094d\u0937\u094d\u091f"}},
		{"indic linker before a digit breaks", "\u0915\u094d1", []string{"\u0915\u094d", "1"}},
		{"thai virama is not a linker", "\u0e01\u0e4c\u0e01", []string{"\u0e01\u0e4c", "\u0e01"}},
		{"tamil virama is not a linker", "\u0b95\u0bcd\u0bb7", []string{"\u0b95\u0bcd", "\u0bb7"}},
		{"assigned tag joins its emoji", "\U0001F31B\U000E0030", []string{"\U0001F31B\U000E0030"}},
		{"unassigned tag block code point breaks", "\U000E0003\u0940", []string{"\U000E0003", "\u0940"}},
		// GB11 only joins across Extend code points: a spacing mark or a ZWJ
		// between the pictograph and the next ZWJ breaks the chain.
		{"spacing mark breaks the zwj chain", "\U0001F916\u200d\u0e33\u200d\U0001F680", []string{"\U0001F916\u200d\u0e33\u200d", "\U0001F680"}},
		{"zwj breaks the zwj chain", "\U0001F916\u200d\U0001F3FB\u200d\U0001F680", []string{"\U0001F916\u200d\U0001F3FB\u200d", "\U0001F680"}},
		{"control then mark", "\u0001\u0301", []string{"\u0001", "\u0301"}},
		{"carriage return then mark", "\r\u0301", []string{"\r", "\u0301"}},
	}
	for _, testCase := range cases {
		got := segmentGraphemes(testCase.input)
		if strings.Join(got, "|") != strings.Join(testCase.want, "|") {
			t.Errorf("%s: segmentGraphemes(%q) = %q, want %q", testCase.name, testCase.input, got, testCase.want)
		}
	}
}

// TestGraphemeControlRanges checks the generated Control table against the
// Unicode predicates it replaces, for every code point.
//
// The rule is the one graphemeControlRanges' own comment states: Cc, Cf, Zl and
// Zp, minus Prepend, ZWNJ and ZWJ, with the tags block decided by Extend. It
// deliberately names PREPEND via isPrepend rather than restating the table,
// because the two tables must agree; TestPrependRangesMatchUnicode17 is what
// holds prependRanges itself to the Unicode data, so this is no longer circular.
func TestGraphemeControlRanges(t *testing.T) {
	for r := rune(0); r <= 0x10FFFF; r++ {
		want := false
		switch {
		case isPrepend(r) || r == 0x200C || r == 0x200D:
		case r >= 0xE0000 && r <= 0xE0FFF:
			want = !isGraphemeExtend(r)
		default:
			want = unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) ||
				unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
		}
		if got := isGraphemeControl(r); got != want {
			t.Fatalf("isGraphemeControl(U+%04X) = %v, want %v", r, got, want)
		}
	}
}

// TestVisibleWidthMatchesGraphemeGrouping covers the widths those boundaries
// produce; they also matched the reference's visibleWidth.
func TestVisibleWidthMatchesGraphemeGrouping(t *testing.T) {
	cases := map[string]int{
		"\uba60\u11d0":                   2,
		"\u1100\u1160\u11a8":             2,
		"\u11a8\u11a8":                   1,
		"\u70b8\u200d\u30d0":             4,
		"\U0001F916\u200d\uff71":         3,
		"\U0001F1E6\U0001F1E7\U0001F1E8": 4,
		"\u0600a":                        1,
		"\uac00\u11a8":                   2,
		"\U0001F468\u200d\U0001F469\u200d\U0001F467": 2,
		// The RGI ZWJ list is exact: real sequences are one two-cell emoji, a
		// chain Unicode never joined keeps its part-by-part width, and a
		// modifier sequence is an RGI emoji.
		"\u2764\ufe0f\u200d\U0001F525":               2,
		"\U0001F441\ufe0f\u200d\U0001F5E8\ufe0f":     2,
		"\U0001F3F3\ufe0f\u200d\U0001F308":           2,
		"\U0001F468\u200d\U0001F466":                 2,
		"\U0001F468\u200d\U0001F466\u200d\U0001F466": 2,
		"\u261d\U0001F3FB":                           2,
		"\u270a\u200d\u203c\ufe0f\u200d\u270a":       4,
		"\U0001F9B9\ufe0f\u200d\u261d":               3,
	}
	for input, want := range cases {
		if got := VisibleWidth(input); got != want {
			t.Errorf("VisibleWidth(%q) = %d, want %d", input, got, want)
		}
		resetWidthCacheForTest()
	}
}

// TestRGIEmojiZWJTable checks the generated table: sorted (the lookup binary
// searches it), free of duplicates, and carrying the reference's sequences.
func TestRGIEmojiZWJTable(t *testing.T) {
	// An exact count and a digest of the whole data block, not a floor: a floor
	// and four spot checks let 90 real sequences be deleted from the middle of
	// the table without any test failing. Upstream gets this set from the
	// runtime's ICU (\p{RGI_Emoji_ZWJ_Sequence}), so the port pins it.
	if want := 1614; len(rgiZWJSequences) != want {
		t.Fatalf("table has %d sequences; want %d", len(rgiZWJSequences), want)
	}
	if got, want := fmt.Sprintf("%x", sha256.Sum256([]byte(rgiZWJSequenceData))), "81ec8ade79c94b9db176d7b1dea3447c6923ddf74f28d90e54e7ddaaf1a6e913"; got != want {
		t.Fatalf("table digest = %s; want %s (regenerate from emoji-zwj-sequences.txt)", got, want)
	}
	for index := 1; index < len(rgiZWJSequences); index++ {
		if rgiZWJSequences[index-1] >= rgiZWJSequences[index] {
			t.Fatalf("table is not sorted at %d: %q then %q", index, rgiZWJSequences[index-1], rgiZWJSequences[index])
		}
	}
	for _, sequence := range []string{
		"\u2764\ufe0f\u200d\U0001F525",               // heart on fire
		"\U0001F441\ufe0f\u200d\U0001F5E8\ufe0f",     // eye in speech bubble
		"\U0001F468\u200d\U0001F469\u200d\U0001F467", // family
		"\U0001F3F4\u200d\u2620\ufe0f",               // pirate flag
	} {
		if !isRGIEmojiZWJSequence(sequence) {
			t.Errorf("%q is not in the RGI ZWJ table", sequence)
		}
	}
	for _, sequence := range []string{
		"\U0001F916\u200d\U0001F680", // robot + rocket: not an RGI sequence
		"\U0001F468\u200d\U0001F466\u200d\U0001F467\u200d\U0001F466",
	} {
		if isRGIEmojiZWJSequence(sequence) {
			t.Errorf("%q must not be in the RGI ZWJ table", sequence)
		}
	}
}

// The four hand-enumerated emoji tables behind isRGIEmoji. Their own comments say
// what they were derived from, and each count was checked against Node by
// generating the set from that derivation and diffing every code point:
// extended-pictographic 2848 code points in 156 ranges (Intl.Segmenter grouping
// with U+200D + an emoji), RGI single code points 1193 in 80 ranges
// (\p{RGI_Emoji} with the v flag), modifier bases 133 in 41 ranges
// (\p{RGI_Emoji} matching base + U+1F3FB), emoji bases 1438 in 151 ranges
// (\p{Emoji}). All four matched with ZERO extra and ZERO missing code points;
// the RANGE counts are how pier partitions them, not a property of the set.
//
// A count-only check is what the widths goldens cannot give: they exercise
// isRGIEmoji, whose COMPOSITE answer hides a wrong range the way
// unicode.IsPunct hid the CJK table's (round 110).
func TestEmojiRangeTables(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  int
		want int
	}{
		{"extendedPictographicRanges", len(extendedPictographicRanges), 156},
		{"rgiEmojiRanges", len(rgiEmojiRanges), 80},
		{"modifierBaseRanges", len(modifierBaseRanges), 41},
		{"emojiBaseRanges", len(emojiBaseRanges), 151},
	} {
		if tc.got != tc.want {
			t.Errorf("%s has %d ranges; want %d", tc.name, tc.got, tc.want)
		}
	}
	// A digest of the EXPANDED code-point sets, not the range counts: a range can
	// be widened by one code point and keep both its length and the count, so a
	// count-only check misses 0x26BF being swallowed by {0x26BD,0x26BE} — measured,
	// the whole ./tui suite passed with that edit. The sets are exact against ICU
	// 78.3 (D756 method): 2848/1193/133/1438 code points, 0 extra, 0 missing.
	for _, tc := range []struct {
		name   string
		ranges [][2]rune
		want   string
	}{
		{"extendedPictographicRanges", extendedPictographicRanges, "2f8baec5f73583879efaf9396b064213c660b6d7ec8307ec070e1b305f201175"},
		{"rgiEmojiRanges", rgiEmojiRanges, "a910402b754227550b4af3f8201eb87d9b962ffc84be36f633e2512b0f4c2b91"},
		{"modifierBaseRanges", modifierBaseRanges, "74b664840dd04993381442ce2c520afe00f236f11e5d53e3f9967213b23d9f1f"},
		{"emojiBaseRanges", emojiBaseRanges, "eb4ffdefa4a553eae5ce3eab50ed35b02f5ae438c54abff3a72b51d78f352fad"},
	} {
		digest := sha256.New()
		for _, span := range tc.ranges {
			for code := span[0]; code <= span[1]; code++ {
				if code >= 0xD800 && code <= 0xDFFF {
					continue
				}
				digest.Write([]byte{byte(code >> 24), byte(code >> 16), byte(code >> 8), byte(code)})
			}
		}
		if got := fmt.Sprintf("%x", digest.Sum(nil)); got != tc.want {
			t.Errorf("%s digest = %s; want %s", tc.name, got, tc.want)
		}
	}
	// Sorted, non-overlapping, and non-empty: the shape every lookup assumes.
	for _, table := range []struct {
		name   string
		ranges [][2]rune
	}{
		{"extendedPictographicRanges", extendedPictographicRanges},
		{"rgiEmojiRanges", rgiEmojiRanges},
		{"modifierBaseRanges", modifierBaseRanges},
		{"emojiBaseRanges", emojiBaseRanges},
	} {
		for index, span := range table.ranges {
			if span[0] > span[1] {
				t.Fatalf("%s range %d is inverted: %v", table.name, index, span)
			}
			if index > 0 && table.ranges[index-1][1] >= span[0] {
				t.Fatalf("%s range %d overlaps the previous: %v then %v", table.name, index, table.ranges[index-1], span)
			}
		}
	}
	// Boundary code points from the generated sets.
	if !isInTable(0x00A9, extendedPictographicRanges) {
		t.Error("U+00A9 (copyright) is extended-pictographic")
	}
	if isInTable(0x3012, extendedPictographicRanges) {
		t.Error("U+3012 is not extended-pictographic")
	}
	// The neighbours just outside each end of the first range, so a widened span
	// is caught: a count-only check misses 0xA0 being swallowed by 0xA9.
	if isInTable(0x00A8, extendedPictographicRanges) || isInTable(0x00AA, extendedPictographicRanges) {
		t.Error("U+00A8 and U+00AA are not extended-pictographic")
	}
	// U+00A9 is Extended_Pictographic but NOT a single-code-point RGI emoji: it
	// needs the FE0F presentation selector, which isRGIEmoji handles through the
	// two-rune arm.
	if isInTable(0x00A9, rgiEmojiRanges) {
		t.Error("U+00A9 alone is not a single-code-point RGI emoji")
	}
	if !isInTable(0x1F600, rgiEmojiRanges) {
		t.Error("U+1F600 (grinning face) is a single-code-point RGI emoji")
	}
	if !isInTable('1', emojiBaseRanges) || !isInTable(0x0023, emojiBaseRanges) {
		t.Error("digits and # are emoji bases (keycaps)")
	}
	if !isInTable(0x261D, modifierBaseRanges) {
		t.Error("U+261D is a modifier base")
	}
	if isInTable(0x0041, modifierBaseRanges) {
		t.Error("U+0041 cannot take a skin-tone modifier")
	}
}

// prependRanges must be exactly Unicode 17's GraphemeBreakProperty Prepend set.
// It is hand-written (Go's Prepended_Concatenation_Mark is an older, smaller set),
// so nothing had checked it against the data the word-break table generates from.
// Two entries were wrong: U+11A3A is Other in Unicode 17, and U+113D1
// (TULU-TIGALARI REPHA) is Prepend and was missing.
//
// Reference: the Unicode 17.0.0 auxiliary/GraphemeBreakProperty.txt lines this was
// checked against, 15 ranges:
//
//	0600..0605 06DD 070F 0890..0891 08E2 0D4E 110BD 110CD 111C2..111C3
//	113D1 1193F 11941 11A84..11A89 11D46 11F02
func TestPrependRangesMatchUnicode17(t *testing.T) {
	want := [][2]rune{
		{0x0600, 0x0605}, {0x06DD, 0x06DD}, {0x070F, 0x070F},
		{0x0890, 0x0891}, {0x08E2, 0x08E2}, {0x0D4E, 0x0D4E},
		{0x110BD, 0x110BD}, {0x110CD, 0x110CD}, {0x111C2, 0x111C3},
		{0x113D1, 0x113D1}, {0x1193F, 0x1193F}, {0x11941, 0x11941},
		{0x11A84, 0x11A89}, {0x11D46, 0x11D46}, {0x11F02, 0x11F02},
	}
	if len(prependRanges) != len(want) {
		t.Fatalf("prependRanges has %d ranges, want %d", len(prependRanges), len(want))
	}
	for i := range want {
		if prependRanges[i] != want[i] {
			t.Errorf("range %d = {0x%04X,0x%04X}, want {0x%04X,0x%04X}", i,
				prependRanges[i][0], prependRanges[i][1], want[i][0], want[i][1])
		}
	}
	// U+11A3A is Other: it must not join the following letter.
	if isPrepend(0x11A3A) {
		t.Error("U+11A3A is not Prepend in Unicode 17")
	}
	// U+113D1 IS Prepend: it must join the following letter into one cluster.
	if !isPrepend(0x113D1) {
		t.Error("U+113D1 is Prepend in Unicode 17")
	}
	if got := len(segmentGraphemes("\U000113D1a")); got != 1 {
		t.Errorf("U+113D1 + a = %d clusters, want 1", got)
	}
	if got := len(segmentGraphemes("\U00011A3Aa")); got != 2 {
		t.Errorf("U+11A3A + a = %d clusters, want 2", got)
	}
}
