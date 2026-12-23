package tui

import (
	"strconv"
	"testing"
)

type wantSegment struct {
	text     string
	wordLike bool
}

// Upstream segments with Intl.Segmenter (pi v1.5.0 packages/tui/src/utils.ts
// getWordSegmenter), which is ICU 78's word break iterator: UAX #29 tailored
// by icu4c/source/data/brkitr/rules/word.txt, on Unicode 17. Expectations are
// Node 26's Intl.Segmenter output (ICU 78.3). They cover each tailored rule:
// WB3c-WB4 (ZWJ, Format and Extend, also at the start of the text), WB6/WB7
// MidLetter and MidNumLet (":", "·", "’"), WB11/WB12, WB13a/b (an underscore
// alone is not a word, two are), WB15/WB16 flag pairs, Hangul syllables
// chaining only with each other, Katakana leaving ALetter, Number_Letter
// letters and the rule statuses that decide isWordLike.
func TestWordSegmentsMatchIntlSegmenter(t *testing.T) {
	cases := []struct {
		text string
		want []wantSegment
	}{
		{"_", []wantSegment{{"_", false}}},
		{"__", []wantSegment{{"__", true}}},
		{"_a", []wantSegment{{"_a", true}}},
		{"a_", []wantSegment{{"a_", true}}},
		{"a_b", []wantSegment{{"a_b", true}}},
		{"._", []wantSegment{{".", false}, {"_", false}}},
		{"_1", []wantSegment{{"_1", true}}},
		{"1_", []wantSegment{{"1_", true}}},
		{"_한", []wantSegment{{"_", false}, {"한", true}}},
		{"한_", []wantSegment{{"한", true}, {"_", false}}},
		{"한국어", []wantSegment{{"한국어", true}}},
		{"é한", []wantSegment{{"é", true}, {"한", true}}},
		{"한1", []wantSegment{{"한", true}, {"1", true}}},
		{"1한", []wantSegment{{"1", true}, {"한", true}}},
		{"a한", []wantSegment{{"a", true}, {"한", true}}},
		{"한a", []wantSegment{{"한", true}, {"a", true}}},
		{"ｶﾀｶﾅ", []wantSegment{{"ｶﾀｶﾅ", true}}},
		{"αβγ", []wantSegment{{"αβγ", true}}},
		{"a.b", []wantSegment{{"a.b", true}}},
		{"a'b", []wantSegment{{"a'b", true}}},
		{"1.5", []wantSegment{{"1.5", true}}},
		{"1,5", []wantSegment{{"1,5", true}}},
		{"a:b", []wantSegment{{"a:b", true}}},
		{"a·b", []wantSegment{{"a·b", true}}},
		{"a’b", []wantSegment{{"a’b", true}}},
		{"1’000", []wantSegment{{"1’000", true}}},
		{"1.a", []wantSegment{{"1", true}, {".", false}, {"a", true}}},
		{"a.1", []wantSegment{{"a", true}, {".", false}, {"1", true}}},
		{"a\u200db", []wantSegment{{"a\u200db", true}}},
		{"😀😀", []wantSegment{{"😀", false}, {"😀", false}}},
		{"🇻🇳🇻🇳", []wantSegment{{"🇻🇳", false}, {"🇻🇳", false}}},
		{"a😀", []wantSegment{{"a", true}, {"😀", false}}},
		{"a\u0301b", []wantSegment{{"a\u0301b", true}}},
		{"\u0301a", []wantSegment{{"\u0301", false}, {"a", true}}},
		{"a\u00adb", []wantSegment{{"a\u00adb", true}}},
		{"1_000", []wantSegment{{"1_000", true}}},
		{"a-b", []wantSegment{{"a", true}, {"-", false}, {"b", true}}},
		{"x2", []wantSegment{{"x2", true}}},
		{"2x", []wantSegment{{"2x", true}}},
		{"a'", []wantSegment{{"a", true}, {"'", false}}},
		{"'a", []wantSegment{{"'", false}, {"a", true}}},
		{"'", []wantSegment{{"'", false}}},
		{"a..b", []wantSegment{{"a", true}, {".", false}, {".", false}, {"b", true}}},
		{"a.'b", []wantSegment{{"a", true}, {".", false}, {"'", false}, {"b", true}}},
		{"١٢٣", []wantSegment{{"١٢٣", true}}},
		{"a١", []wantSegment{{"a١", true}}},
		{"₂", []wantSegment{{"₂", false}}},
		{"Ⅻ", []wantSegment{{"Ⅻ", true}}},
		{"ß", []wantSegment{{"ß", true}}},
		{"ǅx", []wantSegment{{"ǅx", true}}},
		{"i\u0307", []wantSegment{{"i\u0307", true}}},
		{"a\u2060b", []wantSegment{{"a\u2060b", true}}},
		{"ab\u200b cd", []wantSegment{{"ab", true}, {"\u200b", false}, {" ", false}, {"cd", true}}},
		{"한국어 문장3", []wantSegment{{"한국어", true}, {" ", false}, {"문장", true}, {"3", true}}},
	}
	for _, test := range cases {
		got := WordSegments(test.text)
		if len(got) != len(test.want) {
			t.Fatalf("WordSegments(%q) = %+v; want %+v", test.text, got, test.want)
		}
		for i, segment := range got {
			if segment.Segment != test.want[i].text || segment.IsWordLike != test.want[i].wordLike {
				t.Fatalf("WordSegments(%q) = %+v; want %+v", test.text, got, test.want)
			}
		}
	}
}

// Segments are contiguous: each Index is the byte offset of its text.
func TestWordSegmentsIndexIsTheByteOffset(t *testing.T) {
	text := "don’t 문장3.14 🇻🇳🇻🇳 áb"
	offset := 0
	for _, segment := range WordSegments(text) {
		if segment.Index != offset || text[offset:offset+len(segment.Segment)] != segment.Segment {
			t.Fatalf("segment %+v at offset %d", segment, offset)
		}
		offset += len(segment.Segment)
	}
	if offset != len(text) {
		t.Fatalf("segments cover %d of %d bytes", offset, len(text))
	}
}

// Word navigation (pi v1.5.0 packages/tui/src/word-navigation.ts) moves over
// the segments above; expectations from findWordBackward/findWordForward in
// Node 26. Cursors are UTF-16 offsets.
func TestWordNavigationFollowsIntlSegmenterWords(t *testing.T) {
	cases := []struct {
		text                      string
		cursor, backward, forward int
	}{
		{"don’t stop", 0, 0, 5},
		{"don’t stop", 10, 6, 10},
		{"foo._ bar", 9, 6, 9},
		{"._", 0, 0, 2},
		{"._", 2, 0, 2},
		{"문장3.14 x", 0, 0, 2},
		{"문장3.14 x", 7, 4, 8},
		{"été한국어", 0, 0, 3},
		{"a·b c", 0, 0, 3},
		{"🇻🇳🇻🇳 x", 0, 0, 8},
		{"🇻🇳🇻🇳 x", 8, 0, 10},
	}
	for _, test := range cases {
		if got := FindWordBackward(test.text, test.cursor); got != test.backward {
			t.Errorf("FindWordBackward(%q, %d) = %d; want %d", test.text, test.cursor, got, test.backward)
		}
		if got := FindWordForward(test.text, test.cursor); got != test.forward {
			t.Errorf("FindWordForward(%q, %d) = %d; want %d", test.text, test.cursor, got, test.forward)
		}
	}
}

// pi v1.7.0 (fb0fe823) packages/tui/src/utils.ts tests a segment with
// isWhitespaceChar, a JavaScript regex test of the one-character whitespace
// class: ANY whitespace character in the string makes it true. Pier's
// isWhitespaceString required EVERY rune to be whitespace, so a segment that
// Intl.Segmenter groups as "a space plus the combining mark after it" counted
// as a word in pier and as whitespace in the reference. Ctrl+Right from the end
// of the preceding word then stopped at the space instead of skipping to the
// next word, and Ctrl+Left from inside such a segment stopped short instead of
// crossing it. Expected values come from findWordForward/findWordBackward in the
// pin, which segments "one \u0301two" as ["one", " \u0301", "two"].
func TestWordNavigationTreatsASegmentWithAnyWhitespaceAsWhitespace(t *testing.T) {
	cases := []struct {
		text                      string
		cursor, backward, forward int
	}{
		{"one \u0301two", 0, 0, 3},
		{"one \u0301two", 1, 0, 3},
		{"one \u0301two", 2, 0, 3},
		{"one \u0301two", 3, 0, 8},
		{"one \u0301two", 4, 0, 5},
		{"one \u0301two", 5, 0, 8},
		{"one \u0301two", 6, 5, 8},
		{"one \u0301two", 7, 5, 8},
		{"one \u0301two", 8, 5, 8},
		{"ab  \u0301cd ef", 0, 0, 2},
		{"ab  \u0301cd ef", 1, 0, 2},
		{"ab  \u0301cd ef", 2, 0, 7},
		{"ab  \u0301cd ef", 3, 0, 7},
		{"ab  \u0301cd ef", 4, 0, 5},
		{"ab  \u0301cd ef", 5, 0, 7},
		{"ab  \u0301cd ef", 6, 5, 7},
		{"ab  \u0301cd ef", 7, 5, 10},
		{"ab  \u0301cd ef", 8, 5, 10},
		{"ab  \u0301cd ef", 9, 8, 10},
		{"ab  \u0301cd ef", 10, 8, 10},
		{" \u0301", 0, 0, 2},
		{" \u0301", 1, 0, 2},
		{" \u0301", 2, 0, 2},
	}
	for _, test := range cases {
		if got := FindWordBackward(test.text, test.cursor); got != test.backward {
			t.Errorf("FindWordBackward(%q, %d) = %d; want %d", test.text, test.cursor, got, test.backward)
		}
		if got := FindWordForward(test.text, test.cursor); got != test.forward {
			t.Errorf("FindWordForward(%q, %d) = %d; want %d", test.text, test.cursor, got, test.forward)
		}
	}
}

// The editor always passes a cursor inside the text (utf16IndexForByteOffset of its
// own byte cursor), so an out-of-range cursor is reachable only through this exported
// API. The two ports differ there, deliberately in pier's favour:
//
//   - NEGATIVE cursor: word-navigation.ts checks only `cursor >= text.length`, so
//     slice(-5) returns the LAST five units and the result walks forward from there
//     (findWordForward("hello world", -5) = 0 by accident of that arithmetic). Pier
//     normalises the cursor into range first, so it walks forward from the true start
//     (5) and backward to 0.
//   - PAST the end: upstream starts newCursor at the raw cursor and subtracts the
//     CLAMPED slice's segment lengths, so 16 and 1000 both give 11; pier returns the
//     position one word back from the end (6).
//
// Every in-range cursor agrees. D549 records both differences; this pins pier's actual
// answers so the divergence is visible rather than latent.
func TestFindWordBoundsBeyondTheText(t *testing.T) {
	for _, tc := range []struct {
		cursor   int
		backward int
		forward  int
	}{
		{-5, 0, 5},
		{-1, 0, 5},
		{0, 0, 5},
		{len("hello world"), 6, 11},
		{len("hello world") + 5, 6, 11},
		{1000, 6, 11},
	} {
		text := "hello world"
		if got := FindWordBackward(text, tc.cursor); got != tc.backward {
			t.Errorf("FindWordBackward(%q, %d) = %d; want %d", text, tc.cursor, got, tc.backward)
		}
		if got := FindWordForward(text, tc.cursor); got != tc.forward {
			t.Errorf("FindWordForward(%q, %d) = %d; want %d", text, tc.cursor, got, tc.forward)
		}
	}
}

// D399: ICU splits runs of Han and kana (and Thai, Lao, Khmer, Myanmar) with
// its dictionary break engines; Intl.Segmenter gives "日本語" "の" "テキスト".
// Pier keeps the run word.txt's $KanaKanji chain produces as one word.
func TestWordSegmentsKeepDictionaryRunsWhole(t *testing.T) {
	got := WordSegments("日本語のテキスト x")
	want := []wantSegment{{"日本語のテキスト", true}, {" ", false}, {"x", true}}
	if len(got) != len(want) {
		t.Fatalf("WordSegments = %+v; want %+v", got, want)
	}
	for i, segment := range got {
		if segment.Segment != want[i].text || segment.IsWordLike != want[i].wordLike {
			t.Fatalf("WordSegments = %+v; want %+v", got, want)
		}
	}
}

// kill-ring.ts push/rotate, verified row by row against the reference:
// accumulate merges into the most recent entry with prepend choosing the side, an
// empty text is a no-op even with accumulate, and rotate moves the last entry to
// the front only when more than one entry exists.
func TestKillRingMatchesTheReference(t *testing.T) {
	type op struct {
		text string
		pre  bool
		acc  bool
	}
	for _, tc := range []struct {
		ops  []op
		want []string
	}{
		{[]op{{"a", false, false}}, []string{"a|1"}},
		{[]op{{"a", false, false}, {"b", false, true}}, []string{"a|1", "ab|1"}},
		{[]op{{"a", false, false}, {"b", true, true}}, []string{"a|1", "ba|1"}},
		{[]op{{"a", false, false}, {"b", false, false}, {"c", true, true}}, []string{"a|1", "b|2", "cb|2"}},
		{[]op{{"", false, false}, {"a", false, false}}, []string{"|0", "a|1"}},
		{[]op{{"a", false, false}, {"", true, true}}, []string{"a|1", "a|1"}},
		{[]op{{"a", false, false}, {"b", false, true}, {"c", true, true}}, []string{"a|1", "ab|1", "cab|1"}},
	} {
		var ring KillRing
		for i, o := range tc.ops {
			ring.Push(o.text, KillRingPushOptions{Prepend: o.pre, Accumulate: o.acc})
			top, ok := ring.Peek()
			if !ok {
				top = ""
			}
			got := top + "|" + strconv.Itoa(ring.Len())
			if got != tc.want[i] {
				t.Fatalf("ops %v step %d: peek|len = %q, want %q", tc.ops, i, got, tc.want[i])
			}
		}
	}

	var ring KillRing
	ring.Push("a", KillRingPushOptions{})
	ring.Push("b", KillRingPushOptions{})
	ring.Push("c", KillRingPushOptions{})
	for i, want := range []string{"b", "a", "c"} {
		ring.Rotate()
		if top, _ := ring.Peek(); top != want || ring.Len() != 3 {
			t.Fatalf("rotate %d: peek = %q len = %d, want %q / 3", i+1, top, ring.Len(), want)
		}
	}
	// A single entry does not move.
	var one KillRing
	one.Push("only", KillRingPushOptions{})
	one.Rotate()
	if top, _ := one.Peek(); top != "only" || one.Len() != 1 {
		t.Fatalf("single-entry rotate changed the ring: %q / %d", top, one.Len())
	}
}

// undo-stack.ts push/pop/clear. The reference deep-clones on push; the port stores
// the caller's value as-is, which is why both callers hand it a detached copy
// (editor.go clones the lines slice and the pastes map, input.go pushes a value
// type). This pins the stack contract itself: LIFO, Pop reports empty, Clear drops
// everything, and a popped value leaves no reference behind in the backing array.
func TestUndoStackContract(t *testing.T) {
	var stack UndoStack[string]
	if _, ok := stack.Pop(); ok {
		t.Fatal("Pop on an empty stack reported a value")
	}
	if stack.Len() != 0 {
		t.Fatalf("empty Len = %d", stack.Len())
	}
	stack.Push("first")
	stack.Push("second")
	stack.Push("third")
	if stack.Len() != 3 {
		t.Fatalf("Len = %d, want 3", stack.Len())
	}
	for _, want := range []string{"third", "second", "first"} {
		got, ok := stack.Pop()
		if !ok || got != want {
			t.Fatalf("Pop = %q/%v, want %q", got, ok, want)
		}
	}
	if _, ok := stack.Pop(); ok {
		t.Fatal("Pop past the bottom reported a value")
	}
	for _, retained := range stack.stack[:cap(stack.stack)] {
		if retained != "" {
			t.Fatalf("popped value retained in backing array: %q", stack.stack[:cap(stack.stack)])
		}
	}
	stack.Push("a")
	stack.Push("b")
	stack.Clear()
	if stack.Len() != 0 {
		t.Fatalf("Len after Clear = %d", stack.Len())
	}
}

// pi v1.11.0 (0bad8ee51) packages/tui/src/undo-stack.ts: UndoStack keeps at
// most UNDO_STACK_LIMIT snapshots; a push past 1,000 drops the oldest.
func TestUndoStackKeepsAtMostLimit(t *testing.T) {
	var stack UndoStack[int]
	for step := 0; step < UndoStackLimit+5; step++ {
		stack.Push(step)
	}
	if stack.Len() != UndoStackLimit {
		t.Fatalf("Len = %d, want %d", stack.Len(), UndoStackLimit)
	}
	if newest, ok := stack.Pop(); !ok || newest != UndoStackLimit+4 {
		t.Fatalf("newest Pop = %d/%v, want %d", newest, ok, UndoStackLimit+4)
	}
	oldest := -1
	for {
		value, ok := stack.Pop()
		if !ok {
			break
		}
		oldest = value
	}
	if oldest != 5 {
		t.Fatalf("oldest retained snapshot = %d, want 5", oldest)
	}
}
