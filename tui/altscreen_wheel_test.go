package tui

import "testing"

// wheelRecorder records the wheel deltas a component receives.
type wheelRecorder struct {
	deltas []int
}

func (c *wheelRecorder) Render(width int) []string { return []string{"wheel target"} }
func (c *wheelRecorder) Invalidate()               {}

func (c *wheelRecorder) HandleMouse(event TuiMouseEvent) *TuiMouseDispatchResult {
	if event.Type != MouseWheel {
		return nil
	}
	c.deltas = append(c.deltas, event.WheelDelta)
	return &TuiMouseDispatchResult{Handled: true}
}

type focusedWheelOverlay struct {
	focused bool
	inputs  []string
}

func (o *focusedWheelOverlay) Render(int) []string     { return []string{"overlay"} }
func (o *focusedWheelOverlay) Invalidate()             {}
func (o *focusedWheelOverlay) SetFocused(focused bool) { o.focused = focused }
func (o *focusedWheelOverlay) IsFocused() bool         { return o.focused }
func (o *focusedWheelOverlay) HandleInput(input string) {
	o.inputs = append(o.inputs, input)
}

func TestAltScreenUnhandledWheelScrollsBehindFocusedOverlay(t *testing.T) {
	terminal := &recordingTerminal{width: 20, height: 6}
	screen := NewAltScreen(terminal, false, t.TempDir(), AltScreenOptions{})
	screen.AddChild(NewText("line 1\nline 2\nline 3\nline 4\nline 5\nline 6\nline 7\nline 8\nline 9\nline 10\nline 11\nline 12", 0, 0, nil))
	screen.Start()
	screen.RenderNow(false)
	before := screen.ViewportTop()
	if before <= 0 {
		t.Fatalf("initial viewport top = %d, want a scrolled transcript", before)
	}

	overlay := &focusedWheelOverlay{}
	screen.ShowOverlay(overlay, &OverlayOptions{Anchor: OverlayAnchorTopLeft, Width: new(10)})
	screen.HandleTerminalInput("\x1b[<64;3;1M")

	if got := screen.ViewportTop(); got >= before {
		t.Fatalf("viewport top = %d after wheel, want less than %d", got, before)
	}
	if len(overlay.inputs) != 0 {
		t.Fatalf("focused overlay received raw wheel input: %q", overlay.inputs)
	}
}

// Port of the "applies runtime wheel line count updates" case in upstream
// tui-alt-screen.test.ts (f1927c2d5): the line count can change at runtime, and
// Alt keeps its five-times multiplier.
func TestAltScreenRuntimeWheelScrollLines(t *testing.T) {
	terminal := &recordingTerminal{width: 20, height: 4}
	initial := FixedWheelScrollLines(3)
	screen := NewAltScreen(terminal, false, t.TempDir(), AltScreenOptions{WheelScrollLines: &initial})
	recorder := &wheelRecorder{}
	screen.AddChild(recorder)
	screen.Start()
	screen.RenderNow(false)

	screen.HandleTerminalInput("\x1b[<64;1;1M") // wheel up: -3
	screen.SetWheelScrollLines(FixedWheelScrollLines(2))
	screen.HandleTerminalInput("\x1b[<65;1;1M") // wheel down: +2
	screen.HandleTerminalInput("\x1b[<72;1;1M") // alt+wheel up: -10
	want := []int{-3, 2, -10}
	if len(recorder.deltas) != len(want) {
		t.Fatalf("deltas = %v (want %v)", recorder.deltas, want)
	}
	for i := range want {
		if recorder.deltas[i] != want[i] {
			t.Fatalf("deltas = %v (want %v)", recorder.deltas, want)
		}
	}
}

// tui-alt-screen.ts's wheel regex reads the button with Number.parseInt, a
// float64, and applies JavaScript's 32-bit bitwise operators. Above 2^53 the
// float64 value cannot keep low bits: `4611686018427387968` is 2^62+64, which
// rounds down to 2^62 in float64 (spacing 1024 at that magnitude), so its low
// 32 bits are zero and `& 64` is zero. The reference therefore treats the
// report as a mouse press. The port's sgrButton parses the same float64 (D835);
// an exact int64 parse would keep bit 6 set and scroll the viewport.
func TestWheelEventTruncatesButtonToInt32(t *testing.T) {
	screen := &AltScreen{}
	for _, testCase := range []struct {
		seq   string
		wheel bool
		value int64
	}{
		// 2^62+64 and 2^62+65 both round to 2^62 in float64; low32 is zero.
		{"\x1b[<4611686018427387968;5;5M", false, 4611686018427387968},
		{"\x1b[<4611686018427387969;5;5M", false, 4611686018427387969},
		// Exact low bits 64/65 reach `& 64` and `& 3`: the reference scrolls.
		{"\x1b[<64;5;5M", true, 64},
		{"\x1b[<65;5;5M", true, 65},
	} {
		_, got := screen.parseWheelEvent(testCase.seq)
		if got != testCase.wheel {
			t.Errorf("parseWheelEvent(%q) = %v, want %v (float64 low 32 bits of %d must decide, as JS's & does)",
				testCase.seq, got, testCase.wheel, testCase.value)
		}
	}
}

// pi v1.11.0 daedfce41 (packages/tui/src/tui-alt-screen.ts): scrolling moves
// only the viewport, so scroll methods and the wheel request a view frame;
// ordinary render requests stay content frames.
func TestAltScreenScrollingRequestsViewOnlyFrames(t *testing.T) {
	terminal := &recordingTerminal{width: 20, height: 4}
	screen := NewAltScreen(terminal, false, t.TempDir(), AltScreenOptions{})
	screen.AddChild(NewText("line 1\nline 2\nline 3\nline 4\nline 5\nline 6\nline 7\nline 8\nline 9\nline 10", 0, 0, nil))
	screen.Start()
	defer screen.Stop(TuiStopOptions{})
	screen.RenderNow(false)
	screen.TakeRenderRequest() // the startup content paint is not under test

	assertView := func(what string) {
		t.Helper()
		content, view := screen.TakeRenderRequest()
		if content || !view {
			t.Fatalf("%s requested content=%v view=%v, want a view-only frame", what, content, view)
		}
	}
	screen.ScrollBy(1)
	assertView("ScrollBy")
	screen.ScrollToTop()
	assertView("ScrollToTop")
	screen.ScrollToBottom()
	assertView("ScrollToBottom")
	screen.HandleTerminalInput("\x1b[<64;1;1M")
	assertView("wheel scroll")

	screen.RequestRender(false)
	content, view := screen.TakeRenderRequest()
	if !content || view {
		t.Fatalf("RequestRender requested content=%v view=%v, want a content frame", content, view)
	}
}
