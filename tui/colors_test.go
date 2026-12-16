package tui

import (
	"math"
	"reflect"
	"regexp"
	"testing"
)

// Port of packages/tui/test/colors.test.ts (upstream 567469096).

func colorsClose(a, b Color) bool {
	if a.Kind != b.Kind {
		return false
	}
	const epsilon = 1e-9
	closeTo := func(x, y float64) bool { return math.Abs(x-y) < epsilon }
	switch a.Kind {
	case ColorKindIndexed:
		return a.Index == b.Index
	case ColorKindRGB:
		return closeTo(a.R, b.R) && closeTo(a.G, b.G) && closeTo(a.B, b.B)
	default:
		return closeTo(a.L, b.L) && closeTo(a.C, b.C) && closeTo(a.H, b.H)
	}
}

func mustParseColor(t *testing.T, value string) Color {
	t.Helper()
	color, err := ParseColor(value)
	if err != nil {
		t.Fatalf("ParseColor(%q): %v", value, err)
	}
	return color
}

// TestParseColorAcceptsNumericPaletteIndex ports parseColor's numeric arm
// from packages/tui/test/colors.test.ts (upstream 567469096).
func TestParseColorAcceptsNumericPaletteIndex(t *testing.T) {
	parseColor := reflect.ValueOf(ParseColor)
	if parseColor.Type().NumIn() != 1 || parseColor.Type().In(0).Kind() != reflect.Interface {
		t.Fatalf("ParseColor input type = %v, want a string-or-number input", parseColor.Type().In(0))
	}
	parse := func(value any) (Color, error) {
		results := parseColor.Call([]reflect.Value{reflect.ValueOf(value)})
		color := results[0].Interface().(Color)
		if results[1].IsNil() {
			return color, nil
		}
		return color, results[1].Interface().(error)
	}
	for _, tc := range []struct {
		input any
		index int
	}{{9, 9}, {float64(12), 12}} {
		got, err := parse(tc.input)
		if err != nil {
			t.Fatalf("ParseColor(%v): %v", tc.input, err)
		}
		want := Color{Kind: ColorKindIndexed, Index: tc.index}
		if got != want {
			t.Errorf("ParseColor(%v) = %+v, want %+v", tc.input, got, want)
		}
	}
	for _, invalid := range []any{float64(1.5), 256} {
		if _, err := parse(invalid); err == nil {
			t.Errorf("ParseColor(%v) did not reject an invalid palette index", invalid)
		}
	}
}

func TestParseColorHexAndOklch(t *testing.T) {
	if got, want := mustParseColor(t, "#abc"), (Color{Kind: ColorKindRGB, R: 170, G: 187, B: 204}); !colorsClose(got, want) {
		t.Errorf("parseColor(#abc) = %+v, want %+v", got, want)
	}
	if got, want := mustParseColor(t, "oklch(62% 0.1 200)"), (Color{Kind: ColorKindOklch, L: 0.62, C: 0.1, H: 200}); !colorsClose(got, want) {
		t.Errorf("parseColor(oklch) = %+v, want %+v", got, want)
	}
	for _, invalid := range []string{"", "red"} {
		if _, err := ParseColor(invalid); err == nil {
			t.Errorf("ParseColor(%q) did not fail", invalid)
		}
	}
}

func TestOklchGamutMapping(t *testing.T) {
	cases := []struct {
		l, c, h float64
		want    RgbColor
	}{
		{0.627955, 0.257683, 29.2339, RgbColor{R: 255, G: 0, B: 0}},
		{1, 0.3, 150, RgbColor{R: 255, G: 255, B: 255}},
		{0, 0.3, 150, RgbColor{R: 0, G: 0, B: 0}},
	}
	for _, tc := range cases {
		color, err := NewOklchColor(tc.l, tc.c, tc.h)
		if err != nil {
			t.Fatal(err)
		}
		if got := ColorToRgb(color); got != tc.want {
			t.Errorf("colorToRgb(oklch(%v %v %v)) = %+v, want %+v", tc.l, tc.c, tc.h, got, tc.want)
		}
	}
}

func TestParseOkhslAndRoundTrip(t *testing.T) {
	if got, want := mustParseColor(t, "okhsl(29.23 100% 56.8%)"), mustParseColorFromOkhsl(t, 29.23, 1, 0.568); !colorsClose(got, want) {
		t.Errorf("parseColor(okhsl) = %+v, want %+v", got, want)
	}
	if got, want := mustParseColor(t, "OKHSL(250deg 60% 55%)"), mustParseColorFromOkhsl(t, 250, 0.6, 0.55); !colorsClose(got, want) {
		t.Errorf("parseColor(OKHSL) = %+v, want %+v", got, want)
	}
	if _, err := ParseColor("okhsl(250 160% 55%)"); err == nil {
		t.Error("out-of-range saturation did not fail")
	}
	for _, hex := range []string{"#4f8eb3", "#20242a", "#f8f9fa"} {
		channels := ColorToOkhsl(mustParseColor(t, hex))
		color, err := NewOkhslColor(channels.H, channels.S, channels.L)
		if err != nil {
			t.Fatal(err)
		}
		if got := ColorToHex(color); got != hex {
			t.Errorf("okhsl round-trip %s = %s", hex, got)
		}
	}
}

func mustParseColorFromOkhsl(t *testing.T, h, s, l float64) Color {
	t.Helper()
	color, err := NewOkhslColor(h, s, l)
	if err != nil {
		t.Fatal(err)
	}
	return color
}

func TestTerminalDetectsTrueColor(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"COLORTERM truecolor", map[string]string{"COLORTERM": "truecolor"}, true},
		{"COLORTERM 24bit", map[string]string{"COLORTERM": "24BIT"}, true},
		{"TERM -direct", map[string]string{"TERM": "xterm-direct"}, true},
		{"Rex", map[string]string{"TERM_PROGRAM": "rex"}, true},
		{"Rex inside tmux", map[string]string{"TERM_PROGRAM": "rex", "TMUX": "1"}, false},
		{"Kitty", map[string]string{"TERM_PROGRAM": "kitty"}, true},
		{"Kitty inside tmux", map[string]string{"TERM_PROGRAM": "kitty", "TMUX": "1"}, false},
		{"Ghostty TERM", map[string]string{"TERM": "xterm-ghostty"}, true},
		{"WezTerm pane", map[string]string{"WEZTERM_PANE": "1"}, true},
		{"Warp session", map[string]string{"WARP_SESSION_ID": "1"}, true},
		{"Windows Terminal", map[string]string{"WT_SESSION": "1"}, true},
		// pi v1.5.2 (b4afdddf) terminal-image.ts: Alacritty sets neither a
		// TERM_PROGRAM nor always a truecolor COLORTERM.
		{"Alacritty by term", map[string]string{"TERM": "alacritty"}, true},
		{"Alacritty by window id", map[string]string{"ALACRITTY_WINDOW_ID": "1"}, true},
		// pi v1.5.2 (b4afdddf) terminal-image.ts: Orca advertises truecolor only
		// through ORCA_IMAGE_PROTOCOL, and JetBrains Jediterm always has it.
		{"Orca with the image protocol", map[string]string{"TERM_PROGRAM": "Orca", "ORCA_IMAGE_PROTOCOL": "kitty"}, true},
		{"Orca without the image protocol", map[string]string{"TERM_PROGRAM": "Orca"}, false},
		{"JetBrains Jediterm", map[string]string{"TERMINAL_EMULATOR": "JetBrains-JediTerm"}, true},
		{"Herdr without a hint", map[string]string{"TERM_PROGRAM": "Herdr"}, false},
		{"TERM 256color", map[string]string{"TERM": "xterm-256color"}, false},
		{"nothing", map[string]string{}, false},
		// screen drops 24-bit color unless its own `truecolor` option is on, which
		// an inherited COLORTERM cannot tell: only a TERM ending in "-direct" means
		// screen itself was started with it. tmux keeps the hint, because tmux
		// forwards 24-bit when its client does. The two were one branch, so screen
		// reported 24-bit from an inherited COLORTERM and 256 colors from
		// "screen-direct-256color" (pi v1.8.0 d87e3273f, terminal-image.ts).
		{"screen with an inherited COLORTERM", map[string]string{"TERM": "screen-256color", "COLORTERM": "truecolor"}, false},
		{"screen with 24bit", map[string]string{"TERM": "screen", "COLORTERM": "24bit"}, false},
		{"screen-direct", map[string]string{"TERM": "screen-direct"}, true},
		{"screen-direct with a suffix", map[string]string{"TERM": "screen-direct-256color"}, false},
		{"tmux with an inherited COLORTERM", map[string]string{"TERM": "tmux-256color", "COLORTERM": "truecolor"}, true},
		{"tmux by TMUX variable", map[string]string{"TERM": "xterm-256color", "TMUX": "/tmp/tmux-1/default", "COLORTERM": "truecolor"}, true},
	}
	for _, tc := range cases {
		got := terminalDetectsTrueColor(func(key string) string { return tc.env[key] }, false)
		if got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	if !terminalDetectsTrueColor(func(string) string { return "" }, true) {
		t.Fatal("Windows console should enable truecolor")
	}
	// Upstream lowercases every variable with `?.toLowerCase()`, the full
	// JavaScript mapping. U+0130 (LATIN CAPITAL LETTER I WITH DOT ABOVE) maps to
	// "i" plus COMBINING DOT ABOVE, not to a bare "i", so "\u0130TERM.APP" no
	// longer matches the iTerm keyword. strings.ToLower folds it to "iterm.app"
	// and the term was detected as iTerm (D633). The Kelvin sign is the other
	// direction: JavaScript folds U+212A to "k", so it still matches kitty.
	for _, tc := range []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"U+0130 iTerm must not match", map[string]string{"TERM_PROGRAM": "\u0130TERM.APP"}, false},
		{"U+0130 iTerm lowercase form must not match", map[string]string{"TERM_PROGRAM": "\u0130term.app"}, false},
		{"U+0130 Jediterm must not match", map[string]string{"TERMINAL_EMULATOR": "\u0130TerBrains-JediTerm"}, false},
		{"Kelvin sign kitty still matches", map[string]string{"TERM_PROGRAM": "\u212AITTY"}, true},
	} {
		if got := terminalDetectsTrueColor(func(key string) string { return tc.env[key] }, false); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestStyleTextClosesInReverseOrder(t *testing.T) {
	fg, _ := NewRgbColor(18, 52, 86)
	bg, _ := IndexedColor(9)
	got := StyleText("Ready", TextStyle{
		Fg:   &fg,
		Bg:   &bg,
		Bold: true, Italic: true,
	}, TerminalColorModeTruecolor)
	want := "\x1b[38;2;18;52;86m\x1b[48;5;9m\x1b[1m\x1b[3mReady\x1b[23m\x1b[22m\x1b[49m\x1b[39m"
	if got != want {
		t.Errorf("styleText = %q, want %q", got, want)
	}
	got = StyleText("Ready", TextStyle{Fg: &fg}, TerminalColorMode256)
	if !regexp.MustCompile(`^\x1b\[38;5;\d+mReady\x1b\[39m$`).MatchString(got) {
		t.Errorf("styleText 256color = %q", got)
	}
}

// pi v1.10.0 23b38e60d packages/tui/src/colors.ts: both OKLCH_PATTERN and
// OKHSL_PATTERN use the "i" flag, which folds ASCII only. Exponents and "deg"
// accept either ASCII case, while non-ASCII fold-alikes such as the Kelvin sign
// for k must be rejected.
func TestParseColorPatternsFoldASCIIOnly(t *testing.T) {
	for _, text := range []string{
		"OKLCH(62% 0.1 200)",
		"oklch(0.5 0.1 1E2)",
		"oklch(0.5 0.1 100DEG)",
		"OKHSL(250 60% 55%)",
		"okhsl(2.5E2 60% 55%)",
		"okhsl(250DEG 60% 55%)",
	} {
		if _, err := ParseColor(text); err != nil {
			t.Errorf("ParseColor(%q) = %v, want an ASCII-case parse", text, err)
		}
	}
	if _, err := ParseColor("o\u212Alch(0.5 0.1 100)"); err == nil {
		t.Error("a Kelvin sign was read as the k in oklch")
	}
}

// colors.ts interpolates the rejected channel with `${value}`, i.e.
// String(number): fixed notation up to 1e21 and from 1e-6, so 1e21% lightness
// reads 10000000000000000000 rather than Go's 1e+19 (pi v1.5.0
// packages/tui/src/colors.ts parseColor, oklchColor, okhslColor).
func TestColorErrorsFormatNumbersLikeJavaScript(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"oklch(1e21% 0.4 1)", "l must be between 0 and 1: 10000000000000000000"},
		{"oklch(0.5 -0.00001 1)", "c must not be negative: -0.00001"},
		{"okhsl(0 -1e-7 0.5)", "s must be between 0 and 1: -1e-7"},
		{"okhsl(0 0.5 150%)", "l must be between 0 and 1: 1.5"},
	} {
		_, err := ParseColor(tc.value)
		if err == nil || err.Error() != tc.want {
			t.Errorf("ParseColor(%q) error = %v; want %s", tc.value, err, tc.want)
		}
	}
}

// colors.ts:96 builds OKHSL_PATTERN with the "i" flag and no "u", so it folds
// ASCII only: `okh\u017Fl(…)` (long s) is not an okhsl color in JavaScript.
// pier used Go's `(?i)`, which matched it, so a typo was read as a color where
// the reference rejects it (D828).
func TestParseOkhslFoldsASCIIOnly(t *testing.T) {
	if _, err := ParseColor("okh\u017Fl(250 60% 55%)"); err == nil {
		t.Error("a long s was read as an okhsl color")
	}
	for _, text := range []string{"okhsl(250 60% 55%)", "OKHSL(250 60% 55%)", "OkHsL(250 60% 55%)"} {
		if _, err := ParseColor(text); err != nil {
			t.Errorf("ParseColor(%q) = %v, want the ASCII spelling to parse", text, err)
		}
	}
}
