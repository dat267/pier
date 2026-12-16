package tui

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// Round 2 tests: truncation, column slicing, the ANSI tracker, wrapping, and
// background application.

func TestTruncateToWidth(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		width    int
		ellipsis string
		pad      bool
		want     string
	}{
		{"zero width", "abc", 0, "...", false, ""},
		{"empty text", "", 5, "...", false, ""},
		{"short ascii fits", "abc", 5, "...", false, "abc"},
		{"short ascii pads", "abc", 5, "...", true, "abc  "},
		{"ascii truncates with ellipsis", "abcdef", 5, "...", false, "ab\x1b[0m...\x1b[0m"},
		{"exact fit no ellipsis", "abcde", 5, "...", false, "abcde"},
		{"wide runes count double", "日本語", 5, "...", false, "日\x1b[0m...\x1b[0m"},
		{"wide runes fit", "日本語", 6, "...", false, "日本語"},
		{"wide runes cut mid-cluster pads", "日本語", 5, "...", true, "日\x1b[0m...\x1b[0m"},
		{"ansi styling preserved", "\x1b[31mabcdef\x1b[0m", 5, "...", false, "\x1b[31mab\x1b[0m...\x1b[0m"},
	}
	for _, testCase := range cases {
		if got := TruncateToWidth(testCase.text, testCase.width, testCase.ellipsis, testCase.pad); got != testCase.want {
			t.Errorf("%s: TruncateToWidth(%q, %d, %q, %v) = %q, want %q",
				testCase.name, testCase.text, testCase.width, testCase.ellipsis, testCase.pad, got, testCase.want)
		}
	}
	// Empty text returns empty even with padding (upstream returns early).
	if got := TruncateToWidth("", 3, "...", false); got != "" {
		t.Fatalf("empty = %q", got)
	}

	// An ellipsis wider than the target clips the ellipsis itself.
	if got := TruncateToWidth("abcdef", 2, "...", false); got != "\x1b[0m..\x1b[0m" {
		t.Fatalf("wide ellipsis = %q", got)
	}
	// Text that fits is returned as-is.
	if got := TruncateToWidth("ab", 3, "...", false); got != "ab" {
		t.Fatalf("fits = %q", got)
	}
}

func TestSliceWithWidth(t *testing.T) {
	line := "\x1b[31m日本語\x1b[0mabc"

	// Middle range across wide characters: the pending ANSI from before the
	// range prefixes the result.
	slice := SliceWithWidth(line, 1, 3, false)
	if slice.Text != "\x1b[31m本" || slice.Width != 2 {
		t.Fatalf("slice = %+v", slice)
	}

	// Strict keeps the wide char that fits within the range.
	slice = SliceWithWidth(line, 1, 3, true)
	if slice.Text != "\x1b[31m本" || slice.Width != 2 {
		t.Fatalf("strict slice = %+v", slice)
	}

	// ANSI codes in range are preserved.
	slice = SliceWithWidth(line, 0, 2, false)
	if !strings.Contains(slice.Text, "\x1b[31m") {
		t.Fatalf("slice lost ansi: %+v", slice)
	}

	// Zero length.
	if slice := SliceWithWidth(line, 0, 0, false); slice.Text != "" || slice.Width != 0 {
		t.Fatalf("zero slice = %+v", slice)
	}
}

func TestSliceByColumnASCII(t *testing.T) {
	if got := SliceByColumn("hello", 1, 3, false); got != "ell" {
		t.Fatalf("got %q", got)
	}
	if got := SliceByColumn("hello", 10, 3, false); got != "" {
		t.Fatalf("out of range = %q", got)
	}
}

func TestANSITracker(t *testing.T) {
	tracker := &ansiCodeTracker{}
	tracker.process("\x1b[1m")        // bold
	tracker.process("\x1b[31m")       // red fg
	tracker.process("\x1b[48;5;240m") // 256-color bg
	if !tracker.hasActiveCodes() {
		t.Fatal("state must be active")
	}
	if got := tracker.activeCodes(); got != "\x1b[1;31;48;5;240m" {
		t.Fatalf("activeCodes = %q", got)
	}
	if got := tracker.activeBackgroundCode(); got != "\x1b[48;5;240m" {
		t.Fatalf("bg = %q", got)
	}

	// RGB colors.
	tracker2 := &ansiCodeTracker{}
	tracker2.process("\x1b[38;2;10;20;30m")
	if got := tracker2.activeCodes(); got != "\x1b[38;2;10;20;30m" {
		t.Fatalf("rgb = %q", got)
	}

	// Reset clears everything.
	tracker.process("\x1b[0m")
	if tracker.hasActiveCodes() {
		t.Fatalf("reset failed: %+v", tracker)
	}
	if got := tracker.activeCodes(); got != "" {
		t.Fatalf("activeCodes = %q", got)
	}

	// Attribute resets are specific. Upstream's tracker reads only the first
	// SGR of a combined sequence, so codes are processed individually.
	tracker.process("\x1b[1m")
	tracker.process("\x1b[31m")
	tracker.process("\x1b[48;5;240m")
	tracker.process("\x1b[4m")
	tracker.process("\x1b[24m") // underline off
	if got := tracker.activeCodes(); got != "\x1b[1;31;48;5;240m" {
		t.Fatalf("underline reset: %q", got)
	}

	// The line-end reset closes underline only.
	tracker3 := &ansiCodeTracker{}
	tracker3.process("\x1b[1m")
	tracker3.process("\x1b[4m")
	if got := tracker3.lineEndReset(); got != "\x1b[24m" {
		t.Fatalf("lineEndReset = %q", got)
	}

	// 39/49 restore defaults. Combined sequences only process the first SGR
	// (upstream's regex limitation), so codes are processed separately.
	tracker4 := &ansiCodeTracker{}
	tracker4.process("\x1b[31m")
	tracker4.process("\x1b[41m")
	tracker4.process("\x1b[39m")
	if got := tracker4.activeCodes(); got != "\x1b[41m" {
		t.Fatalf("fg default: %q", got)
	}
	tracker4.process("\x1b[49m")
	if tracker4.hasActiveCodes() {
		t.Fatalf("bg default failed")
	}
}

func TestANSITrackerHyperlink(t *testing.T) {
	tracker := &ansiCodeTracker{}
	tracker.process("\x1b]8;;https://x\x1b\\")
	if !tracker.hasActiveCodes() {
		t.Fatal("hyperlink is active")
	}
	// The active codes re-open the hyperlink with its original terminator.
	if got := tracker.activeCodes(); got != "\x1b]8;;https://x\x1b\\" {
		t.Fatalf("activeCodes = %q", got)
	}
	// The line-end reset closes it.
	if got := tracker.lineEndReset(); got != "\x1b]8;;\x1b\\" {
		t.Fatalf("lineEndReset = %q", got)
	}
	// SGR reset does not affect the hyperlink.
	tracker.process("\x1b[0m")
	if tracker.activeHyperlink == nil {
		t.Fatal("sgr reset must not clear the hyperlink")
	}
	// A BEL-terminated link keeps BEL.
	bel := &ansiCodeTracker{}
	bel.process("\x1b]8;;https://y\x07")
	if got := bel.activeCodes(); got != "\x1b]8;;https://y\x07" {
		t.Fatalf("activeCodes = %q", got)
	}
	if got := bel.lineEndReset(); got != "\x1b]8;;\x07" {
		t.Fatalf("lineEndReset = %q", got)
	}
	// A close sequence clears the link (upstream parseOsc8Hyperlink returns null
	// for it and process stores the null).
	bel.process("\x1b]8;;\x07")
	if bel.activeHyperlink != nil {
		t.Fatal("a close sequence must clear the hyperlink")
	}
	bel.clear()
	if bel.activeHyperlink != nil {
		t.Fatal("clear must reset the hyperlink")
	}
}

func TestWrapTextWithAnsi(t *testing.T) {
	// Plain text wraps on spaces.
	lines := WrapTextWithAnsi("hello world foo", 5)
	if want := []string{"hello", "world", "foo"}; !slices.Equal(lines, want) {
		t.Fatalf("lines = %q, want %q", lines, want)
	}

	// Text within the width returns one line.
	if lines := WrapTextWithAnsi("hello", 10); len(lines) != 1 || lines[0] != "hello" {
		t.Fatalf("lines = %q", lines)
	}

	// Newlines split with ANSI state carried over.
	lines = WrapTextWithAnsi("\x1b[31mred\nstill red\x1b[0m", 20)
	if len(lines) != 2 || !strings.HasPrefix(lines[1], "\x1b[31m") {
		t.Fatalf("lines = %q", lines)
	}

	// ANSI styling is re-applied after the break.
	lines = WrapTextWithAnsi("\x1b[31mred red red", 4)
	if len(lines) < 2 {
		t.Fatalf("lines = %q", lines)
	}
	if !strings.HasPrefix(lines[1], "\x1b[31m") {
		t.Fatalf("styled continuation = %q", lines[1])
	}

	// Long words break character by character.
	lines = WrapTextWithAnsi("abcdefgh", 3)
	if want := []string{"abc", "def", "gh"}; !slices.Equal(lines, want) {
		t.Fatalf("lines = %q, want %q", lines, want)
	}

	// Empty text.
	if lines := WrapTextWithAnsi("", 5); len(lines) != 1 || lines[0] != "" {
		t.Fatalf("lines = %q", lines)
	}

	// Within the width the early return does not trim trailing whitespace.
	lines = WrapTextWithAnsi("a b ", 10)
	if len(lines) != 1 || lines[0] != "a b " {
		t.Fatalf("lines = %q", lines)
	}

	// CJK characters break anywhere (two runes per line at width 4).
	lines = WrapTextWithAnsi("日本語日本語", 4)
	if want := []string{"日本", "語日", "本語"}; !slices.Equal(lines, want) {
		t.Fatalf("lines = %q, want %q", lines, want)
	}

	// Codes closing a styled word attach to the following space, so the visible
	// text decides whether a token is whitespace, and the dropped space's codes
	// stay on the wrapped line (pi v1.5.0 utils.ts).
	lines = WrapTextWithAnsi("ab\x1b[31m cd", 2)
	if want := []string{"ab\x1b[31m", "\x1b[31mcd"}; !slices.Equal(lines, want) {
		t.Fatalf("ansi-space wrap = %q, want %q", lines, want)
	}
}

func TestApplyBackgroundToLine(t *testing.T) {
	// The background applies to the content plus padding.
	line := ApplyBackgroundToLine("hi", 5, func(text string) string {
		return "\x1b[44m" + text + "\x1b[49m"
	})
	if line != "\x1b[44mhi   \x1b[49m" {
		t.Fatalf("line = %q", line)
	}
	// Wide characters count double for the padding.
	line = ApplyBackgroundToLine("日", 4, nil)
	if line != "日  " {
		t.Fatalf("line = %q", line)
	}
}

// Upstream splits wrap input on /\r\n|\r|\n/, so a lone CR is a line break.
func TestWrapTextSplitsLoneCR(t *testing.T) {
	lines := WrapTextWithAnsi("a\rb", 80)
	if len(lines) != 2 || lines[0] != "a" || lines[1] != "b" {
		t.Fatalf("lines = %q; want [a b]", lines)
	}
}

// truncateFragmentToWidth is the ellipsis clipper: ANSI codes pass through
// uncounted and a tab costs three columns (src/utils.ts truncateFragmentToWidth).
// Its callers pass an ellipsis string, which may be styled, so both arms are
// reachable.
func TestTruncateFragmentToWidth(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		text  string
		width int
		want  string
		wantW int
	}{
		{"zero width", "abc", 0, "", 0},
		{"empty", "", 5, "", 0},
		{"ascii fits", "ab", 5, "ab", 2},
		{"ascii clips", "abcdef", 2, "ab", 2},
		{"ansi passes through", "\x1b[31mab", 1, "\x1b[31ma", 1},
		{"tab clips", "a\tb", 3, "a", 1},
		{"tab fits", "a\tb", 4, "a\t", 4},
		{"ansi before a tab is flushed first", "\x1b[31m\t", 3, "\x1b[31m\t", 3},
		{"wide rune clips", "日", 1, "", 0},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			got, width := truncateFragmentToWidth(testCase.text, testCase.width)
			if got != testCase.want || width != testCase.wantW {
				t.Fatalf("truncateFragmentToWidth(%q, %d) = %q/%d, want %q/%d",
					testCase.text, testCase.width, got, width, testCase.want, testCase.wantW)
			}
		})
	}
}

// pi v1.4.0 (4a080252), tui/src/utils.ts truncateToWidth.
// Regenerate:
//
//	node --experimental-strip-types tui/testdata/truncate/generate.mjs ./pi > tui/testdata/truncate/golden.json
func TestTruncateToWidthMatchesUpstream(t *testing.T) {
	raw, err := os.ReadFile("testdata/truncate/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Text     string `json:"text"`
		MaxWidth int    `json:"maxWidth"`
		Ellipsis string `json:"ellipsis"`
		Pad      bool   `json:"pad"`
		Expected string `json:"expected"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	if len(fixtures) == 0 {
		t.Fatal("empty truncate corpus")
	}
	for _, fixture := range fixtures {
		got := TruncateToWidth(fixture.Text, fixture.MaxWidth, fixture.Ellipsis, fixture.Pad)
		if got != fixture.Expected {
			t.Fatalf("TruncateToWidth(%q, %d, %q, %t) = %q, want %q",
				fixture.Text, fixture.MaxWidth, fixture.Ellipsis, fixture.Pad, got, fixture.Expected)
		}
	}
}
