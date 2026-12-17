package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestTerminalColorsParsing covers the OSC 11 / color-scheme parsers.
func TestTerminalColorsParsing(t *testing.T) {
	// OSC 11 responses.
	if !IsOsc11BackgroundColorResponse("\x1b]11;#ffffff\x07") {
		t.Fatal("BEL-terminated response not detected")
	}
	if !IsOsc11BackgroundColorResponse("\x1b]11;rgb:00/00/00\x1b\\") {
		t.Fatal("ST-terminated response not detected")
	}
	if IsOsc11BackgroundColorResponse("#ffffff") {
		t.Fatal("plain hex detected as a response")
	}

	color, ok := ParseOsc11BackgroundColor("\x1b]11;#102030\x07")
	if !ok || color.R != 0x10 || color.G != 0x20 || color.B != 0x30 {
		t.Fatalf("hex color = %+v ok=%v", color, ok)
	}
	color, ok = ParseOsc11BackgroundColor("\x1b]11;rgb:ff/80/00\x07")
	if !ok || color.R != 255 || color.G != 128 || color.B != 0 {
		t.Fatalf("rgb color = %+v ok=%v", color, ok)
	}
	color, ok = ParseOsc11BackgroundColor("\x1b]11;rgba:ffff/0000/0000\x07")
	if !ok || color.R != 255 || color.G != 0 || color.B != 0 {
		t.Fatalf("12-bit color = %+v ok=%v", color, ok)
	}
	if _, ok := ParseOsc11BackgroundColor("\x1b]11;not-a-color\x07"); ok {
		t.Fatal("invalid color parsed")
	}
	if _, ok := ParseOsc11BackgroundColor("nope"); ok {
		t.Fatal("non-response parsed")
	}

	// Color-scheme reports.
	if scheme, ok := ParseTerminalColorSchemeReport("\x1b[?997;1n"); !ok || scheme != TerminalColorSchemeDark {
		t.Fatalf("dark scheme = %q ok=%v", scheme, ok)
	}
	if scheme, ok := ParseTerminalColorSchemeReport("\x1b[?997;2n"); !ok || scheme != TerminalColorSchemeLight {
		t.Fatalf("light scheme = %q ok=%v", scheme, ok)
	}
	if _, ok := ParseTerminalColorSchemeReport("\x1b[?997;3n"); ok {
		t.Fatal("invalid scheme parsed")
	}
}

// TestRendererTerminalQueries covers the renderer query round-trips.
func TestRendererTerminalQueries(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	renderer := NewRenderer(terminal)

	// OSC 11: the reply is consumed by HandleTerminalInput.
	results := make(chan struct {
		color RgbColor
		ok    bool
	}, 1)
	go func() {
		color, ok := renderer.QueryTerminalBackgroundColor(2000)
		results <- struct {
			color RgbColor
			ok    bool
		}{color, ok}
	}()
	waitForWrite(t, terminal, "\x1b]11;?")
	renderer.HandleTerminalInput("\x1b]11;#0a0b0c\x07")
	result := <-results
	if !result.ok || result.color.R != 10 || result.color.G != 11 || result.color.B != 12 {
		t.Fatalf("background = %+v ok=%v", result.color, result.ok)
	}

	// A timeout returns ok=false.
	if _, ok := renderer.QueryTerminalBackgroundColor(1); ok {
		t.Fatal("query without a reply should time out")
	}

	// Color scheme: a listener is notified by the report consumer.
	schemes := make(chan TerminalColorScheme, 1)
	unsubscribe := renderer.OnTerminalColorSchemeChange(func(scheme TerminalColorScheme) { schemes <- scheme })
	renderer.HandleTerminalInput("\x1b[?997;2n")
	if scheme := <-schemes; scheme != TerminalColorSchemeLight {
		t.Fatalf("scheme = %q", scheme)
	}
	unsubscribe()
	renderer.HandleTerminalInput("\x1b[?997;1n")
	select {
	case scheme := <-schemes:
		t.Fatalf("unexpected scheme after unsubscribe: %q", scheme)
	default:
	}

	// The color-scheme query round-trips.
	schemeResults := make(chan TerminalColorScheme, 1)
	go func() {
		scheme, ok := renderer.QueryTerminalColorScheme(2000)
		if ok {
			schemeResults <- scheme
		}
	}()
	waitForWrite(t, terminal, "\x1b[?996n")
	renderer.HandleTerminalInput("\x1b[?997;1n")
	select {
	case scheme := <-schemeResults:
		if scheme != TerminalColorSchemeDark {
			t.Fatalf("queried scheme = %q", scheme)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("color-scheme query was not resolved by its report")
	}

	// Notifications toggle writes the mode sequences and Stop disables them.
	// The renderer must be started: before Start the toggle only flips the flag
	// (Start replays it once raw mode is active).
	renderer.Start()
	renderer.SetTerminalColorSchemeNotifications(true)
	renderer.SetTerminalColorSchemeNotifications(false)
	renderer.SetTerminalColorSchemeNotifications(true)
	renderer.Stop(TuiStopOptions{})
	joined := terminal.joinedWrites()
	if !strings.Contains(joined, "\x1b[?2031h") || !strings.Contains(joined, "\x1b[?2031l") {
		t.Fatalf("writes = %q", joined)
	}
}

// waitForWrite waits until the terminal has seen a write containing the
// substring.
func waitForWrite(t *testing.T, terminal *fakeTerminal, substring string) {
	t.Helper()
	for range 20000 {
		if terminal.hasWrite(substring) {
			return
		}
		timeSleepMicro()
	}
	t.Fatalf("terminal writes = %d, missing %q", terminal.writeCount(), substring)
}

func timeSleepMicro() {
	time.Sleep(50 * time.Microsecond)
}

// TestRendererBackgroundProbeIsNonBlocking covers the listener-driven OSC 11
// probe: RequestTerminalBackgroundColor returns immediately and the reply is
// delivered to listeners with no pending blocking query. A reply must never leak
// to the input listeners (which would type garbage into the editor).
func TestRendererBackgroundProbeIsNonBlocking(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	renderer := NewRenderer(terminal)
	got := make(chan RgbColor, 1)
	unsubscribe := renderer.OnTerminalBackgroundColorChange(func(color RgbColor) { got <- color })

	renderer.RequestTerminalBackgroundColor()
	waitForWrite(t, terminal, "\x1b]11;?")
	renderer.HandleTerminalInput("\x1b]11;#112233\x07")
	select {
	case color := <-got:
		if color.R != 0x11 || color.G != 0x22 || color.B != 0x33 {
			t.Fatalf("color = %+v", color)
		}
	case <-time.After(time.Second):
		t.Fatal("background listener not notified")
	}

	var leaked []string
	renderer.AddInputListener(func(data string) TuiInputListenerResult {
		leaked = append(leaked, data)
		return TuiInputListenerResult{}
	})
	renderer.HandleTerminalInput("\x1b]11;#445566\x07")
	if len(leaked) != 0 {
		t.Fatalf("OSC 11 reply leaked to input listeners: %v", leaked)
	}
	select {
	case color := <-got:
		if color != (RgbColor{R: 0x44, G: 0x55, B: 0x66}) {
			t.Fatalf("second reply color = %+v", color)
		}
	default:
		t.Fatal("the second reply was not delivered to the background listener")
	}

	unsubscribe()
	renderer.HandleTerminalInput("\x1b]11;#778899\x07")
	select {
	case color := <-got:
		t.Fatalf("listener called after unsubscribe: %+v", color)
	default:
	}
}

// TestRendererDefersColorSchemeNotificationsUntilStart pins that a notification
// toggle requested before the terminal starts is not written (it would be echoed
// into the input stream over SSH) and is replayed by Start.
func TestRendererDefersColorSchemeNotificationsUntilStart(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	renderer := NewRenderer(terminal)
	renderer.SetTerminalColorSchemeNotifications(true)
	if terminal.hasWrite("\x1b[?2031h") {
		t.Fatal("notification written before Start")
	}
	renderer.Start()
	if !terminal.hasWrite("\x1b[?2031h") {
		t.Fatal("notification not replayed by Start")
	}
	renderer.Stop(TuiStopOptions{})
}

// TestParseOscColorResponse ports the parseOscColorResponse cases from upstream
// terminal-colors.test.ts (bf8e4b953).
func TestParseOscColorResponse(t *testing.T) {
	response, ok := ParseOscColorResponse("\x1b]10;rgb:ffff/ffff/ffff\x07")
	if !ok || !response.Target.Foreground || !response.HasRGB || response.RGB != (RgbColor{R: 255, G: 255, B: 255}) {
		t.Fatalf("foreground reply = %+v ok=%v", response, ok)
	}
	response, ok = ParseOscColorResponse("\x1b]4;13;#ff0080\x1b\\")
	if !ok || response.Target.Foreground || response.Target.Background || response.Target.Index != 13 || !response.HasRGB || response.RGB != (RgbColor{R: 255, G: 0, B: 128}) {
		t.Fatalf("palette reply = %+v ok=%v", response, ok)
	}
	response, ok = ParseOscColorResponse("\x1b]4;1;bogus\x07")
	if !ok || response.Target.Index != 1 || response.HasRGB {
		t.Fatalf("unparsable reply = %+v ok=%v", response, ok)
	}
	if _, ok := ParseOscColorResponse("\x1b]12;#ffffff\x07"); ok {
		t.Fatal("OSC 12 parsed as a color response")
	}
	// terminal-colors.ts trims the value with JavaScript's trim(): U+FEFF is
	// whitespace and U+0085 is not (pi v1.6.0, faac5858).
	response, ok = ParseOscColorResponse("\x1b]11;\ufeffrgb:ffff/0000/0000\x07")
	if !ok || !response.HasRGB || response.RGB != (RgbColor{R: 255}) {
		t.Fatalf("BOM-prefixed reply = %+v ok=%v", response, ok)
	}
	response, ok = ParseOscColorResponse("\x1b]11;\u0085rgb:ffff/0000/0000\x07")
	if !ok || !response.Target.Background || response.HasRGB {
		t.Fatalf("NEL-prefixed reply = %+v ok=%v", response, ok)
	}
	// A channel long enough to overflow 16**len has no finite maximum, so it
	// scales to 0 like JS's NaN division. Computing the maximum in float64 made
	// 16**256 +Inf and the quotient NaN, which converted to math.MinInt: the reply
	// then carried rgb{-9223372036854775808 ...} and the theme's
	// rgbToThemeColor panicked on the out-of-range channel.
	longChannel := strings.Repeat("f", 256)
	response, ok = ParseOscColorResponse("\x1b]11;rgb:" + longChannel + "/" + longChannel + "/" + longChannel + "\x07")
	if !ok || !response.HasRGB || response.RGB != (RgbColor{}) {
		t.Fatalf("overflowing channel reply = %+v ok=%v, want #000000", response, ok)
	}
}

// waitForWritesAfter waits until the terminal has recorded more than before
// writes.
func waitForWritesAfter(t *testing.T, terminal *fakeTerminal, before int) {
	t.Helper()
	for range 20000 {
		if terminal.writeCount() > before {
			return
		}
		timeSleepMicro()
	}
	t.Fatal("no new terminal write")
}

// TestRendererBeginTerminalColorsWaitsOffLoop pins the split API behind the
// startup fix: BeginTerminalColors writes the query synchronously and returns
// without waiting, and its wait function (run off the owner loop) resolves when
// the loop dispatches a reply.
func TestRendererBeginTerminalColorsWaitsOffLoop(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	renderer := NewRenderer(terminal)
	wait, ok := renderer.BeginTerminalColors()
	if !ok {
		t.Fatal("BeginTerminalColors returned false")
	}
	if joined := terminal.joinedWrites(); !strings.HasSuffix(joined, "\x1b[c") {
		t.Fatalf("query not written synchronously: %q", joined)
	}
	results := make(chan TerminalColors, 1)
	go func() { results <- wait(2000, nil) }()
	renderer.HandleTerminalInput("\x1b[?62;22c")
	select {
	case <-results:
	case <-time.After(2 * time.Second):
		t.Fatal("wait did not resolve on the DA1 reply")
	}
}

// TestRendererQueryTerminalColorsResolvesOnAllReplies ports the first
// queryTerminalColors case: one write, all replies, no DA1 needed.
func TestRendererQueryTerminalColorsResolvesOnAllReplies(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	renderer := NewRenderer(terminal)
	results := make(chan TerminalColors, 1)
	before := terminal.writeCount()
	go func() { results <- renderer.QueryTerminalColors(2000, nil) }()
	waitForWritesAfter(t, terminal, before)
	joined := terminal.joinedWrites()
	if !strings.HasPrefix(joined, "\x1b]10;?\x07\x1b]11;?\x07\x1b]4;0;?\x07") || !strings.HasSuffix(joined, "\x1b[c") {
		t.Fatalf("query write = %q", joined)
	}
	renderer.HandleTerminalInput("\x1b]10;#ffffff\x07")
	renderer.HandleTerminalInput("\x1b]11;rgb:0000/0000/0000\x1b\\")
	for index := range 16 {
		renderer.HandleTerminalInput(fmt.Sprintf("\x1b]4;%d;#000000\x07", index))
	}
	got := <-results
	if got.Foreground == nil || *got.Foreground != (RgbColor{R: 255, G: 255, B: 255}) {
		t.Fatalf("foreground = %+v", got.Foreground)
	}
	if got.Background == nil || *got.Background != (RgbColor{}) {
		t.Fatalf("background = %+v", got.Background)
	}
	if !slices.Equal(got.Palette, make([]RgbColor, 16)) {
		t.Fatalf("palette = %v, want 16 black entries", got.Palette)
	}
}

// TestRendererQueryTerminalColorsResolvesOnDA1 ports the second case: an
// incomplete palette is dropped and DA1 resolves each query in order.
func TestRendererQueryTerminalColorsResolvesOnDA1(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	renderer := NewRenderer(terminal)
	run := func(action func()) TerminalColors {
		results := make(chan TerminalColors, 1)
		before := terminal.writeCount()
		go func() { results <- renderer.QueryTerminalColors(2000, nil) }()
		waitForWritesAfter(t, terminal, before)
		action()
		return <-results
	}
	first := run(func() {
		renderer.HandleTerminalInput("\x1b]11;#000000\x07")
		for index := range 8 {
			renderer.HandleTerminalInput(fmt.Sprintf("\x1b]4;%d;#000000\x07", index))
		}
		renderer.HandleTerminalInput("\x1b[?62;22c")
	})
	if first.Foreground != nil || first.Background == nil || *first.Background != (RgbColor{}) || first.Palette != nil {
		t.Fatalf("first = %+v", first)
	}
	second := run(func() { renderer.HandleTerminalInput("\x1b[?62;22c") })
	if second.Foreground != nil || second.Background != nil || second.Palette != nil {
		t.Fatalf("second = %+v", second)
	}
}

// TestRendererQueryTerminalColorsLateReplies ports the timeout case: late
// replies reach onLateReply until DA1.
func TestRendererQueryTerminalColorsLateReplies(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	renderer := NewRenderer(terminal)
	late := make(chan TerminalColors, 1)
	results := make(chan TerminalColors, 1)
	before := terminal.writeCount()
	go func() {
		results <- renderer.QueryTerminalColors(1, func(colors TerminalColors) { late <- colors })
	}()
	waitForWritesAfter(t, terminal, before)
	select {
	case got := <-results:
		if got.Background != nil {
			t.Fatalf("timeout result = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("query did not time out")
	}
	renderer.HandleTerminalInput("\x1b]11;#ffffff\x07")
	renderer.HandleTerminalInput("\x1b[?62;22c")
	select {
	case colors := <-late:
		if colors.Background == nil || *colors.Background != (RgbColor{R: 255, G: 255, B: 255}) {
			t.Fatalf("late = %+v", colors)
		}
	case <-time.After(time.Second):
		t.Fatal("no late reply")
	}
}

// pi v1.4.0 packages/tui/src/tui.ts completeTerminalColorQuery calls the late
// reply callback after retiring its delivery. Like any JS callback it can start
// another query synchronously; the port must not hold colorMu while calling it.
func TestTerminalColorLateReplyCanStartAnotherQuery(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	renderer := NewRenderer(terminal)
	wait, ok := renderer.BeginTerminalColors()
	if !ok {
		t.Fatal("initial color query was not admitted")
	}
	started := make(chan bool, 1)
	wait(0, func(TerminalColors) {
		_, ok := renderer.BeginTerminalColors()
		started <- ok
	})
	dispatched := make(chan struct{})
	go func() {
		renderer.HandleTerminalInput("\x1b[?62;22c")
		close(dispatched)
	}()
	select {
	case <-dispatched:
	case <-time.After(time.Second):
		t.Fatal("late color callback deadlocked while starting another query")
	}
	if !<-started {
		t.Fatal("late callback could not start another query")
	}
	// The callback's query remains live and must receive the next DA1 reply.
	renderer.HandleTerminalInput("\x1b[?62;22c")
}

// terminal-colors.ts:27 parseOscHexChannel reads the channel with parseInt and
// divides by 16**len - 1. JavaScript's parseInt loses precision above 2^53 but
// never fails, so a channel of any length still yields a value: sixteen 'f's
// round to 255. The port used ParseInt(..., 64), which errors on overflow, so the
// whole reply was rejected and OSC 11 reported no background at all.
func TestParseOscColorResponseToleratesALongChannel(t *testing.T) {
	long := strings.Repeat("f", 16)
	got, ok := ParseOsc11BackgroundColor("\x1b]11;rgb:" + long + "/00/aa\x07")
	if !ok {
		t.Fatal("a long rgb: channel must still parse")
	}
	if got != (RgbColor{R: 255, G: 0, B: 170}) {
		t.Errorf("color = %+v, want {255 0 170}", got)
	}
	// Seventeen digits is still exact enough in floating point.
	if got, ok := parseOscHexChannel(strings.Repeat("f", 17)); !ok || got != 255 {
		t.Errorf("17-digit channel = (%d, %v), want (255, true)", got, ok)
	}
	// At 256 digits `16**len` overflows to Infinity, so the reference's quotient
	// is NaN: it returns the channel as NaN (JSON renders it null) and the reply
	// still parses. The port has no nullable channel, so it reports 0 — the reply
	// must still parse rather than be dropped, but the value is a zero sentinel,
	// not a clamp. D682 records the consequence: a zero background reports the
	// opposite terminal appearance.
	if got, ok := parseOscHexChannel(strings.Repeat("f", 320)); !ok || got != 0 {
		t.Errorf("oversized channel = (%d, %v), want (0, true): the NaN case becomes the zero sentinel", got, ok)
	}
}
