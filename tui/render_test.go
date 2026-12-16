package tui

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeTerminal is an in-memory Terminal for tests.
type fakeTerminal struct {
	width  int
	height int
	// mu guards writes: queries and render timers write from other goroutines.
	mu     sync.Mutex
	writes []string
	// onFlush observes FlushWrites for stop-ordering tests.
	onFlush func()
}

func (f *fakeTerminal) appendWrite(data string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, data)
}

// hasWrite reports whether any recorded write contains the substring.
func (f *fakeTerminal) hasWrite(substring string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, write := range f.writes {
		if strings.Contains(write, substring) {
			return true
		}
	}
	return false
}

// writeCount returns the number of recorded writes.
func (f *fakeTerminal) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

// joinedWrites returns all recorded writes concatenated.
func (f *fakeTerminal) joinedWrites() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.writes, "")
}

func (f *fakeTerminal) Start(onInput func(string), onResize func()) {}
func (f *fakeTerminal) Stop()                                       {}
func (f *fakeTerminal) RestoreOnExit(before, after string)          { f.appendWrite(before + after) }
func (f *fakeTerminal) DrainInput(maxMs int, idleMs int) error      { return nil }
func (f *fakeTerminal) Write(data string)                           { f.appendWrite(data) }
func (f *fakeTerminal) Columns() int                                { return f.width }
func (f *fakeTerminal) Rows() int                                   { return f.height }
func (f *fakeTerminal) KittyProtocolActive() bool                   { return false }
func (f *fakeTerminal) MoveBy(lines int)                            {}
func (f *fakeTerminal) HideCursor()                                 {}
func (f *fakeTerminal) ShowCursor()                                 {}
func (f *fakeTerminal) ClearLine()                                  {}
func (f *fakeTerminal) ClearFromCursor()                            {}
func (f *fakeTerminal) ClearScreen()                                {}
func (f *fakeTerminal) SetTitle(title string)                       {}
func (f *fakeTerminal) SetProgress(active bool)                     {}
func (f *fakeTerminal) SetProgramStatus(status ProgramStatus)       {}

func (f *fakeTerminal) FlushWrites() {
	f.mu.Lock()
	onFlush := f.onFlush
	f.mu.Unlock()
	if onFlush != nil {
		onFlush()
	}
}

// staticComponent renders fixed lines padded or cut to the width by rune
// count, like upstream's probe component (the JS probe used string length).
type staticComponent struct {
	lines []string
}

func (s *staticComponent) Render(width int) []string {
	out := make([]string, 0, len(s.lines))
	for _, line := range s.lines {
		runes := []rune(line)
		if len(runes) >= width {
			out = append(out, string(runes[:width]))
		} else {
			out = append(out, line+strings.Repeat(" ", width-len(runes)))
		}
	}
	return out
}

func (s *staticComponent) Invalidate() {}

// focusComponent records focus transitions.
type focusComponent struct {
	staticComponent
	focused bool
}

func (f *focusComponent) SetFocused(focused bool) { f.focused = focused }
func (f *focusComponent) IsFocused() bool         { return f.focused }

// inputComponent records input.
type inputComponent struct {
	staticComponent
	input []string
}

func (i *inputComponent) HandleInput(data string) { i.input = append(i.input, data) }

// TestResolveOverlayLayout verifies the anchor/percentage/margin resolution
// against the upstream implementation (probed with Node).
func TestResolveOverlayLayout(t *testing.T) {
	width := func(v int) *int { return &v }
	row := func(v int) *int { return &v }

	cases := []struct {
		name      string
		options   *OverlayOptions
		height    int
		termW     int
		termH     int
		wantWidth int
		wantRow   int
		wantCol   int
	}{
		{"default", nil, 3, 40, 20, 40, 8, 0},
		{"width 50%", &OverlayOptions{PercentWidth: "50%"}, 3, 40, 20, 20, 8, 10},
		{"width 30 min 20", &OverlayOptions{Width: width(30), MinWidth: width(20)}, 3, 40, 20, 30, 8, 5},
		{"maxHeight 5", &OverlayOptions{MaxHeight: width(5)}, 10, 40, 20, 40, 7, 0},
		{"maxHeight 50%", &OverlayOptions{PercentMaxHeight: "50%"}, 30, 40, 20, 40, 5, 0},
		{"anchor top-left", &OverlayOptions{Anchor: OverlayAnchorTopLeft}, 3, 40, 20, 40, 0, 0},
		{"anchor bottom-right", &OverlayOptions{Anchor: OverlayAnchorBottomRight}, 3, 40, 20, 40, 17, 0},
		{"row 5 col 10", &OverlayOptions{Row: row(5), Col: row(10)}, 3, 40, 20, 40, 5, 0},
		{"row 25% col 50%", &OverlayOptions{RowPercent: "25%", ColPercent: "50%"}, 4, 40, 20, 40, 4, 0},
		{"margin", &OverlayOptions{Margin: OverlayMargin{Top: 2, Right: 3, Bottom: 1, Left: 4}}, 3, 40, 20, 33, 9, 4},
		{"offset", &OverlayOptions{Anchor: OverlayAnchorCenter, OffsetX: 2, OffsetY: -1}, 3, 40, 20, 40, 7, 0},
		{"clamp", &OverlayOptions{Row: row(999), Col: row(999)}, 3, 40, 20, 40, 17, 0},
		{"width overflow", &OverlayOptions{Width: width(100)}, 3, 40, 20, 40, 8, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			layout := resolveOverlayLayout(tc.options, tc.height, tc.termW, tc.termH)
			if layout.Width != tc.wantWidth {
				t.Fatalf("width = %d, want %d", layout.Width, tc.wantWidth)
			}
			if layout.Row != tc.wantRow {
				t.Fatalf("row = %d, want %d", layout.Row, tc.wantRow)
			}
			if layout.Col != tc.wantCol {
				t.Fatalf("col = %d, want %d", layout.Col, tc.wantCol)
			}
		})
	}
}

// pi v1.4.0 packages/tui/src/tui.ts parseSizeValue accepts only positive
// decimal percentages with at least one digit before the optional decimal.
func TestResolveOverlayLayoutNegativePercentFallsBackLikeUpstream(t *testing.T) {
	layout := resolveOverlayLayout(&OverlayOptions{PercentWidth: "-50%"}, 3, 40, 20)
	if layout.Width != 40 || layout.Col != 0 {
		t.Fatalf("negative width percent resolved to width=%d col=%d, want default width=40 col=0", layout.Width, layout.Col)
	}
}

// pi v1.4.0 packages/tui/src/tui.ts keeps parsed Infinity until it clamps the
// requested size or position to the terminal bounds.
func TestResolveOverlayLayoutHugePercentagesSaturateAtBounds(t *testing.T) {
	huge := strings.Repeat("9", 400) + "%"
	cases := []struct {
		name    string
		options OverlayOptions
		height  int
		width   int
		termH   int
		wantW   int
		wantRow int
		wantCol int
		wantMax int
		hasMax  bool
	}{
		{"width", OverlayOptions{PercentWidth: huge}, 3, 40, 20, 40, 8, 0, 0, false},
		{"max height", OverlayOptions{PercentMaxHeight: huge}, 30, 40, 20, 40, 0, 0, 20, true},
		{"row", OverlayOptions{RowPercent: huge, OffsetY: 10}, 3, 40, 20, 40, 17, 0, 0, false},
		{"column", OverlayOptions{Width: new(10), ColPercent: huge, OffsetX: 10}, 3, 40, 20, 10, 8, 30, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			layout := resolveOverlayLayout(&tc.options, tc.height, tc.width, tc.termH)
			if layout.Width != tc.wantW || layout.Row != tc.wantRow || layout.Col != tc.wantCol ||
				layout.MaxHeight != tc.wantMax || layout.HasMax != tc.hasMax {
				t.Fatalf("layout = %+v, want width=%d row=%d col=%d maxHeight=%d hasMax=%v",
					layout, tc.wantW, tc.wantRow, tc.wantCol, tc.wantMax, tc.hasMax)
			}
		})
	}
}

// TestCompositeTuiLine verifies the exact strings produced by upstream.
func TestCompositeTuiLine(t *testing.T) {
	cases := []struct {
		name     string
		base     string
		overlay  string
		startCol int
		width    int
		total    int
		want     string
	}{
		{"plain", "abcdefghij", "XY", 3, 2, 10, "abc" + segmentReset + "XY" + segmentReset + "fghij"},
		{"styled", "\x1b[31mabcdefghij\x1b[0m", "XY", 3, 2, 10,
			"\x1b[31mabc" + segmentReset + "XY" + segmentReset + "\x1b[31mfghij"},
		{"wide", "日本語日本語", "XX", 2, 2, 10, "日" + segmentReset + "XX" + segmentReset + "語日本"},
		{"overflow clipped", "abcdef", "WXYZ", 2, 4, 6, "ab" + segmentReset + "WXYZ" + segmentReset},
		{"image passthrough", "\x1b_Gimg", "XY", 0, 2, 10, "\x1b_Gimg"},
		// v1.2.0: an overlay ending directly left of the cursor keeps the
		// zero-width CursorMarker at the boundary, so the cursor is not lost.
		{"keeps cursor marker at overlay edge", "abc" + CursorMarker + "def", "XXX", 0, 3, 20,
			segmentReset + "XXX" + segmentReset + CursorMarker + "def" + strings.Repeat(" ", 14)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompositeTuiLine(tc.base, tc.overlay, tc.startCol, tc.width, tc.total); got != tc.want {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestCompositeOverlays verifies overlay compositing against upstream: content
// is padded to the terminal height, overlays are placed at the resolved
// rectangle, and the bounds are recorded.
func TestCompositeOverlays(t *testing.T) {
	terminal := &fakeTerminal{width: 20, height: 6}
	renderer := NewRenderer(terminal)
	renderer.AddChild(&staticComponent{lines: []string{"base-line-1", "base-line-2"}})
	renderer.ShowOverlay(&staticComponent{lines: []string{"OVR1", "OVR2"}},
		&OverlayOptions{Width: new(8), Anchor: OverlayAnchorTopLeft})

	out := renderer.CompositeOverlays([]string{"base-line-1", "base-line-2"}, 20, 6)
	if len(out) != 6 {
		t.Fatalf("lines = %d, want 6", len(out))
	}
	wantFirst := segmentReset + "OVR1    " + segmentReset + "e-1         "
	if out[0] != wantFirst {
		t.Fatalf("line 0 = %q\nwant %q", out[0], wantFirst)
	}
	wantSecond := segmentReset + "OVR2    " + segmentReset + "e-2         "
	if out[1] != wantSecond {
		t.Fatalf("line 1 = %q\nwant %q", out[1], wantSecond)
	}
	for i := 2; i < 6; i++ {
		if out[i] != "" {
			t.Fatalf("line %d = %q, want empty", i, out[i])
		}
	}

	handle := renderer.overlays.Entries()[0]
	if !handle.hasBounds {
		t.Fatal("bounds not recorded")
	}
	if *handle.bounds != (OverlayBounds{Row: 0, Col: 0, Width: 8, Height: 2}) {
		t.Fatalf("bounds = %+v", *handle.bounds)
	}
	if !renderer.HasOverlay() {
		t.Fatal("HasOverlay must be true")
	}
}

// TestContainerRenderAndMouse verifies child layout and hit testing.
func TestContainerRenderAndMouse(t *testing.T) {
	first := &staticComponent{lines: []string{"aaa", "bbb"}}
	second := &staticComponent{lines: []string{"ccc"}}
	container := &Container{}
	container.AddChild(first)
	container.AddChild(second)

	lines := container.Render(3)
	if want := []string{"aaa", "bbb", "ccc"}; !slices.Equal(lines, want) {
		t.Fatalf("lines = %q, want %q", lines, want)
	}

	// A hit on the second child's row is forwarded with local coordinates.
	hit := &mouseRecordingComponent{lines: []string{"ccc"}}
	container.RemoveChild(second)
	container.AddChild(hit)
	container.Render(3)

	event := TuiMouseEvent{Type: MousePress, Button: MouseButtonLeft, Y: 2, Height: 3, Width: 3, ScreenY: 2}
	result := container.HandleMouse(event)
	if result == nil || result.Target.Component != hit {
		t.Fatalf("dispatch failed: %+v", result)
	}
	if hit.last.Y != 0 {
		t.Fatalf("local y = %d, want 0", hit.last.Y)
	}

	// Out-of-bounds events are dropped.
	if got := container.HandleMouse(TuiMouseEvent{Y: 99, Height: 3, Width: 3}); got != nil {
		t.Fatalf("out of bounds = %+v", got)
	}
}

type mouseRecordingComponent struct {
	staticComponent
	last TuiMouseEvent
}

func (m *mouseRecordingComponent) HandleMouse(event TuiMouseEvent) *TuiMouseDispatchResult {
	m.last = event
	return &TuiMouseDispatchResult{Handled: true}
}

// TestRendererFocus verifies focus flags and focus changes.
func TestRendererFocus(t *testing.T) {
	renderer := NewRenderer(&fakeTerminal{width: 20, height: 6})
	first := &focusComponent{}
	second := &focusComponent{}
	renderer.AddChild(first)
	renderer.AddChild(second)

	renderer.SetFocus(first)
	if !first.focused || second.focused {
		t.Fatal("focus not applied")
	}
	renderer.SetFocus(second)
	if first.focused || !second.focused {
		t.Fatal("focus not transferred")
	}
	renderer.SetFocus(nil)
	if second.focused {
		t.Fatal("focus not cleared")
	}
	if renderer.GetFocusedComponent() != nil {
		t.Fatal("focused component not nil")
	}
}

// Reference: pi v1.7.0 fb0fe823 tui/src/tui.ts handleInput iterates the live
// `Set` of input listeners (`for (const listener of this.inputListeners)`).
// Node's Set iterator is resilient to a deletion of the entry it is visiting:
// it steps to the next one, so a listener that unsubscribes itself during
// dispatch does not disturb the others.
//
// The port ranged over the live slice directly, so RemoveInputListener's
// `append(t.inputListeners[:i], t.inputListeners[i+1:]...)` shifted every later
// listener down one index while the loop still advanced, skipping the next
// listener and calling a later one twice with the same input. The comment above
// the loop already said listeners "run from a snapshot"; now they do (D615).
func TestRendererInputDispatchSurvivesSelfRemoval(t *testing.T) {
	renderer := NewRenderer(&fakeTerminal{width: 20, height: 6})
	var calls []string
	var removeSelf func()
	removeSelf = renderer.AddInputListener(func(data string) TuiInputListenerResult {
		calls = append(calls, "A")
		removeSelf()
		return TuiInputListenerResult{}
	})
	renderer.AddInputListener(func(data string) TuiInputListenerResult {
		calls = append(calls, "B")
		return TuiInputListenerResult{}
	})
	renderer.AddInputListener(func(data string) TuiInputListenerResult {
		calls = append(calls, "C")
		return TuiInputListenerResult{}
	})
	renderer.HandleTerminalInput("x")
	if want := []string{"A", "B", "C"}; !slices.Equal(calls, want) {
		t.Fatalf("dispatch = %q, want %q", calls, want)
	}
	// The listener really was removed: a second input reaches only B and C.
	calls = nil
	renderer.HandleTerminalInput("y")
	if want := []string{"B", "C"}; !slices.Equal(calls, want) {
		t.Fatalf("second dispatch = %q, want %q", calls, want)
	}
	if len(renderer.inputListeners) != 2 {
		t.Fatalf("listeners = %d, want 2", len(renderer.inputListeners))
	}
}

// TestRendererInputRouting verifies listeners, the debug key, and forwarding.
func TestRendererInputRouting(t *testing.T) {
	renderer := NewRenderer(&fakeTerminal{width: 20, height: 6})
	target := &inputComponent{}
	renderer.AddChild(target)
	renderer.SetFocus(target)

	var listened []string
	remove := renderer.AddInputListener(func(data string) TuiInputListenerResult {
		listened = append(listened, data)
		return TuiInputListenerResult{Data: strings.ToUpper(data), HasData: true}
	})

	renderer.HandleTerminalInput("x")
	if want := []string{"X"}; !slices.Equal(target.input, want) {
		t.Fatalf("input = %q, want %q", target.input, want)
	}

	// A consuming listener stops the propagation.
	renderer.AddInputListener(func(data string) TuiInputListenerResult {
		return TuiInputListenerResult{Consume: true}
	})
	renderer.HandleTerminalInput("y")
	if want := []string{"X"}; !slices.Equal(target.input, want) {
		t.Fatalf("consumed input leaked: %q, want %q", target.input, want)
	}

	// Removing the transform listener restores the raw data.
	remove()
	renderer.RemoveInputListener(renderer.inputListeners[0])
	renderer.HandleTerminalInput("z")
	if want := []string{"X", "z"}; !slices.Equal(target.input, want) {
		t.Fatalf("input = %q, want %q", target.input, want)
	}
	if len(listened) == 0 {
		t.Fatal("listener not called")
	}

	// The debug key fires the debug callback instead of the component.
	debug := 0
	renderer.OnDebug = func() { debug++ }
	renderer.MatchesDebugKey = func(data string) bool { return data == "debug" }
	renderer.HandleTerminalInput("debug")
	if debug != 1 {
		t.Fatalf("debug = %d", debug)
	}
	before := len(target.input)
	renderer.HandleTerminalInput("debug")
	if len(target.input) != before {
		t.Fatal("debug key leaked to component")
	}

	// Key-release events are filtered unless the component opts in.
	renderer.MatchesDebugKey = nil
	release := "\x1b[97;1:3u"
	renderer.HandleTerminalInput(release)
	if len(target.input) != before {
		t.Fatal("key release leaked")
	}
	wanter := &releaseComponent{inputComponent: inputComponent{}}
	renderer.AddChild(wanter)
	renderer.SetFocus(wanter)
	renderer.HandleTerminalInput(release)
	if want := []string{release}; !slices.Equal(wanter.input, want) {
		t.Fatalf("opted-in release = %q, want %q", wanter.input, want)
	}

	// Bracketed paste containing ":3" is not a release event.
	if IsKeyRelease("\x1b[200~90:62:3F:A5\x1b[201~") {
		t.Fatal("bracketed paste treated as key release")
	}
	if !IsKeyRelease("\x1b[97;1:3u") {
		t.Fatal("release not detected")
	}
	if !IsKeyRepeat("\x1b[97;1:2u") {
		t.Fatal("repeat not detected")
	}
}

type releaseComponent struct {
	inputComponent
}

func (r *releaseComponent) WantsKeyRelease() bool { return true }

// TestRendererScheduling verifies RenderNow and that a request does not paint by
// itself: it only queues a tick for the owner (requestRender, tui.ts:1033).
func TestRendererScheduling(t *testing.T) {
	renderer := NewRenderer(&fakeTerminal{width: 20, height: 6})
	renders := 0
	renderer.DoRender = func() { renders++ }

	renderer.RenderNow(false)
	if renders != 1 {
		t.Fatalf("renders = %d", renders)
	}
	// A plain request queues a tick and does not render synchronously.
	renderer.RequestRender(false)
	if renders != 1 {
		t.Fatalf("synchronous render: %d", renders)
	}
	if len(renderer.RenderTicks()) != 1 {
		t.Fatalf("pending ticks = %d, want 1", len(renderer.RenderTicks()))
	}
	renderer.RenderNow(false)
	if renders != 2 {
		t.Fatalf("renders = %d", renders)
	}
}

// TestApplyLineResets verifies reset appending and image pass-through.
func TestApplyLineResets(t *testing.T) {
	renderer := NewRenderer(&fakeTerminal{width: 20, height: 6})
	lines := []string{"plain", "\x1b_Gimage", "with\ttab"}
	out := renderer.ApplyLineResets(lines)
	want := []string{"plain" + segmentReset, "\x1b_Gimage", "with   tab" + segmentReset}
	for i := range want {
		if out[i] != want[i] {
			t.Fatalf("line %d = %q, want %q", i, out[i], want[i])
		}
	}
}

// pi v1.4.0 packages/tui/src/tui.ts applyLineResets passes OSC controls through;
// Pier suppresses clipboard/title controls while retaining image and hyperlinks.
func TestApplyLineResetsStripsUnsafeOSC(t *testing.T) {
	renderer := NewRenderer(&fakeTerminal{width: 20, height: 6})
	osc52Bell := "\x1b]52;c;Zm9v\x07"
	osc52ST := "\u009d52;c;YmFy\u009c"
	osc52EscST := "\x1b]52;p;YmF6\x1b\\"
	osc52Unterminated := "\x1b]52;c;YmFk"
	oscTitles := []string{"\x1b]0;window\x07", "\x1b]1;icon\x07", "\x1b]2;window\x07"}
	image := "\x1b_Gimage"
	link := "\x1b]8;;https://example.com\x07linked\x1b]8;;\x07"
	lines := []string{
		"safe" + osc52Bell + "tail", "left" + osc52ST + "right",
		"escaped" + osc52EscST + "done", "before" + osc52Unterminated,
		"before" + strings.Join(oscTitles, "middle") + "after",
		"quote\u201d" + osc52Bell + "tail",
		"payload\x1b]52;c;prefix\u201csuffix\x07tail",
		image + osc52Bell + "tail", link + osc52Bell,
	}
	out := renderer.ApplyLineResets(lines)
	want := []string{
		"safetail" + segmentReset,
		"leftright" + segmentReset,
		"escapeddone" + segmentReset,
		"before" + segmentReset,
		"beforemiddlemiddleafter" + segmentReset,
		"quote\u201dtail" + segmentReset,
		"payloadtail" + segmentReset,
		image + "tail",
		link + segmentReset,
	}
	for i := range want {
		if out[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, out[i], want[i])
		}
	}
}

// stripUnsafeOSC removes the OSC payloads that can retitle or overwrite the
// user's terminal and clipboard (0;, 1;, 2; and 52;). It is pier-only hardening
// with no upstream counterpart, so only this test pins the property. Every
// spelling of the introducer and terminator the function accepts is covered:
// ESC ], the 8-bit C1 byte, its UTF-8 encoding, and BEL / ST / 8-bit ST ends.
func TestStripUnsafeOSCRemovesDangerousPayloads(t *testing.T) {
	for _, c := range []struct{ name, input, want string }{
		{"clipboard write", "\x1b]52;c;Zm9v\aafter", "after"},
		{"window title", "\x1b]0;title\aafter", "after"},
		{"icon name", "\x1b]1;icon\aafter", "after"},
		{"title set", "\x1b]2;t\aafter", "after"},
		{"string terminator", "\x1b]52;c;Zm9v\x1b\\after", "after"},
		{"c1 introducer", "\x9d52;c;Zm9v\x9cafter", "after"},
		{"utf8 c1 introducer", "\u009d52;c;Zm9v\u009cafter", "after"},
		{"two payloads", "pre\x1b]52;c;x\apost\x1b]0;t\aend", "prepostend"},
		{"unterminated unsafe", "pre\x1b]52;c;x", "pre"},
		{"safe hyperlink kept", "\x1b]8;;http://x\alink\x1b]8;;\a", "\x1b]8;;http://x\alink\x1b]8;;\a"},
		{"unterminated safe kept", "pre\x1b]8;;http://x", "pre\x1b]8;;http://x"},
	} {
		if got := stripUnsafeOSC(c.input); got != c.want {
			t.Errorf("%s: stripUnsafeOSC(%q) = %q, want %q", c.name, c.input, got, c.want)
		}
	}
}

func TestStripUnsafeOSCDoesNotAllocateForOrdinaryText(t *testing.T) {
	text := strings.Repeat("ordinary terminal output ", 32)
	var got string
	allocs := testing.AllocsPerRun(100, func() { got = stripUnsafeOSC(text) })
	if got != text {
		t.Fatalf("stripUnsafeOSC changed ordinary text: %q", got)
	}
	if allocs != 0 {
		t.Fatalf("stripUnsafeOSC allocated %.2f times per ordinary line, want 0", allocs)
	}
}

// TestExtractCursorPosition verifies marker positioning and stripping.
func TestExtractCursorPosition(t *testing.T) {
	renderer := NewRenderer(&fakeTerminal{width: 20, height: 6})
	lines := []string{"top", "ab" + CursorMarker + "cd", "日本語" + CursorMarker}
	row, col, ok := renderer.ExtractCursorPosition(lines, 6)
	if !ok || row != 2 || col != 6 {
		t.Fatalf("cursor = (%d,%d,%v), want (2,6,true)", row, col, ok)
	}
	if lines[2] != "日本語" {
		t.Fatalf("marker not stripped: %q", lines[2])
	}

	// Only the bottom `height` lines are scanned.
	lines = []string{"a" + CursorMarker, "bottom"}
	if _, _, ok := renderer.ExtractCursorPosition(lines, 1); ok {
		t.Fatal("marker outside the viewport must be ignored")
	}
}

// TestNormalizeTerminalOutput verifies the Thai/Lao AM decomposition and tab
// expansion (tabs inside escape sequences stay untouched).
func TestNormalizeTerminalOutput(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"plain", "plain"},
		{"a\tb", "a   b"},
		{"\x1b[31m\t\x1b[0m", "\x1b[31m   \x1b[0m"},
		{"\u0e33", "\u0e4d\u0e32"},
		{"\u0eb3", "\u0ecd\u0eb2"},
		{"\u0e01\u0e33", "\u0e01\u0e4d\u0e32"},
	}
	for _, tc := range cases {
		if got := NormalizeTerminalOutput(tc.in); got != tc.want {
			t.Fatalf("NormalizeTerminalOutput(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestOverlayVisibility verifies hidden overlays, the visible callback, and
// focus restoration on hide.
func TestOverlayVisibility(t *testing.T) {
	terminal := &fakeTerminal{width: 40, height: 20}
	renderer := NewRenderer(terminal)
	base := &focusComponent{}
	renderer.AddChild(base)
	renderer.SetFocus(base)

	overlay := &focusComponent{}
	visible := true
	handle := renderer.ShowOverlay(overlay, &OverlayOptions{
		Visible: func(int, int) bool { return visible },
	})

	// Showing an overlay captures focus.
	if renderer.GetFocusedComponent() != Component(overlay) || !overlay.focused {
		t.Fatal("overlay did not capture focus")
	}
	if !renderer.HasOverlay() || !renderer.IsOverlayFocused() {
		t.Fatal("overlay state wrong")
	}

	// Hiding returns focus to the previous component.
	handle.Hide()
	if renderer.GetFocusedComponent() != Component(base) || !base.focused {
		t.Fatal("focus not restored")
	}
	if renderer.HasOverlay() {
		t.Fatal("overlay still present")
	}

	// A non-capturing overlay does not take focus.
	nonCapturing := &focusComponent{}
	second := renderer.ShowOverlay(nonCapturing, &OverlayOptions{NonCapturing: true})
	if renderer.GetFocusedComponent() != Component(base) {
		t.Fatal("non-capturing overlay took focus")
	}
	second.Hide()

	// An invisible overlay is excluded from HasOverlay and focus.
	visible = false
	hidden := &focusComponent{}
	third := renderer.ShowOverlay(hidden, &OverlayOptions{Visible: func(int, int) bool { return visible }})
	if renderer.HasOverlay() {
		t.Fatal("invisible overlay counted")
	}
	if renderer.GetFocusedComponent() != Component(base) {
		t.Fatal("invisible overlay took focus")
	}
	third.Hide()

	// HideOverlay removes the topmost entry and restores focus.
	top := &focusComponent{}
	renderer.ShowOverlay(top, nil)
	renderer.HideOverlay()
	if renderer.GetFocusedComponent() != Component(base) {
		t.Fatal("HideOverlay focus restore failed")
	}
}

// TestOverlayBoundsAndGetBounds verifies handle bounds reporting.
func TestOverlayBoundsAndGetBounds(t *testing.T) {
	renderer := NewRenderer(&fakeTerminal{width: 20, height: 6})
	renderer.AddChild(&staticComponent{lines: []string{"base"}})
	overlay := &staticComponent{lines: []string{"X"}}
	handle := renderer.ShowOverlay(overlay, &OverlayOptions{Width: new(6), Anchor: OverlayAnchorTopLeft})

	if _, ok := handle.GetBounds(); ok {
		t.Fatal("bounds available before a composited render")
	}
	renderer.CompositeOverlays([]string{"base"}, 20, 6)
	bounds, ok := handle.GetBounds()
	if !ok || bounds != (OverlayBounds{Row: 0, Col: 0, Width: 6, Height: 1}) {
		t.Fatalf("bounds = %+v ok=%v", bounds, ok)
	}
	handle.SetHidden(true)
	if _, ok := handle.GetBounds(); ok {
		t.Fatal("hidden overlay reported bounds")
	}
	handle.SetHidden(false)
	if handle.IsHidden() {
		t.Fatal("IsHidden wrong")
	}
	handle.Focus()
	if !handle.IsFocused() {
		t.Fatal("Focus() did not focus")
	}
	handle.Unfocus(nil, false)
	if handle.IsFocused() {
		t.Fatal("Unfocus() did not release focus")
	}
}

// TestRendererStopFlushesAfterThePostStopHook pins the exit ordering: the
// post-stop hook queues the alt-screen exit on the async writer, and a caller
// that then writes the resume hint straight to stdout would race it. Stop must
// flush after the hook, so the screen is restored before the hint lands on it
// (the mangled resume-hint bug).
func TestRendererStopFlushesAfterThePostStopHook(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	var order []string
	terminal.onFlush = func() { order = append(order, "flush") }

	renderer := NewRenderer(terminal)
	renderer.OnAfterTerminalStop = func(TuiStopOptions) {
		order = append(order, "hook")
		renderer.Terminal.Write("exit-sequence")
	}
	renderer.Stop(TuiStopOptions{PreserveScreen: true})

	if want := []string{"hook", "flush"}; !slices.Equal(order, want) {
		t.Fatalf("stop order = %v, want %v", order, want)
	}
	if !terminal.hasWrite("exit-sequence") {
		t.Fatal("the post-stop hook's write was not delivered")
	}
}

// pi v1.5.2 (b4afdddf) tui.ts: the first cursor marker on the selected line
// determines the hardware cursor position and every other marker on it is a
// stale internal sentinel, so all of them are stripped before the line is
// written. Leaving one behind wrote an APC sequence to the terminal.
func TestExtractCursorPositionStripsEveryMarker(t *testing.T) {
	renderer := NewRenderer(&fakeTerminal{width: 20, height: 6})
	lines := []string{"top", "ab" + CursorMarker + "cd" + CursorMarker + "ef"}
	row, col, ok := renderer.ExtractCursorPosition(lines, 6)
	if !ok || row != 1 || col != 2 {
		t.Fatalf("cursor = (%d,%d,%v), want (1,2,true)", row, col, ok)
	}
	if lines[1] != "abcdef" {
		t.Fatalf("markers left in the line: %q", lines[1])
	}
}

// Reference: pi v1.5.2 (b4afdddf) tui/src/tui.ts:1033-1039: requestRender(force)
// resets the screen's differential render state before scheduling the paint, so
// a caller that returns to the terminal (external editor, SIGCONT resume, a
// reload overlay) repaints the whole screen instead of diffing against the
// frame from before the stop. Pier dropped the argument and only signalled a
// tick, so those three call sites kept the stale baseline.
func TestRequestRenderWithForceResetsRenderState(t *testing.T) {
	renderer := NewRenderer(&fakeTerminal{width: 40, height: 10})
	resets := 0
	renderer.OnResetRenderState = func() { resets++ }

	renderer.RequestRender(false)
	if resets != 0 {
		t.Fatalf("RequestRender(false) reset the render state %d times, want 0", resets)
	}
	renderer.RequestRender(true)
	if resets != 1 {
		t.Fatalf("RequestRender(true) reset the render state %d times, want 1", resets)
	}

	select {
	case <-renderer.RenderTicks():
	default:
		t.Fatal("RequestRender(true) did not request a paint")
	}
}

// TestLaidOutTranscriptRepaintsThroughTheStack covers the fullscreen shape: the
// transcript is a ScrollView inside a VStack, and a Stack renders through an
// embedded Container, which keeps the flattened lines and only rebuilds when a
// child reports a change. A change inside the scroll view must therefore reach
// that container — otherwise the frame is served the stale prefix and the change
// (the shell elapsed label, say) never paints.
func TestLaidOutTranscriptRepaintsThroughTheStack(t *testing.T) {
	header := NewText("header", 0, 0, nil)
	elapsed := NewText("Elapsed 1.0s", 0, 0, nil)
	document := &Container{}
	document.AddChild(header)
	document.AddChild(elapsed)
	transcript := NewScrollView(document, ScrollViewOptions{})
	dock := NewVStack(nil, StackOptions{})
	root := NewVStack([]Component{transcript, dock}, StackOptions{})

	// This is what the fullscreen renderer paints.
	first := strings.Join(RenderLayoutFrame(root, 40, 12, func() {}).Lines, "\n")
	if !strings.Contains(first, "Elapsed 1.0s") {
		t.Fatalf("the first frame lost the elapsed line:\n%s", first)
	}

	// The label ticks: the text changes, so the inner container rewrites its
	// suffix in place.
	elapsed.SetText("Elapsed 2.0s")
	second := strings.Join(RenderLayoutFrame(root, 40, 12, func() {}).Lines, "\n")
	if !strings.Contains(second, "Elapsed 2.0s") {
		t.Fatalf("the laid-out frame kept the stale line, so the tick never painted:\n%s", second)
	}
}

// An overlay drawn over a terminal image hides that row and shows its own text:
// compositing into the escape sequence left a hole where the image was
// (tui-alt-screen.ts overlay drawing, v1.6.0, #11584). The row is restored when
// the overlay closes, because the frame then carries the image line again.
func TestCompositeOverlaysHidesImagesUnderneath(t *testing.T) {
	terminal := &fakeTerminal{width: 20, height: 6}
	renderer := NewRenderer(terminal)
	image := EncodeKitty("AAAA", KittyEncodeOptions{Columns: 4, Rows: 4, ImageID: 99})
	renderer.ShowOverlay(&staticComponent{lines: []string{"OVR1"}},
		&OverlayOptions{Width: new(8), Anchor: OverlayAnchorTopLeft})

	out := renderer.CompositeOverlays([]string{image}, 20, 6)
	if IsImageLine(out[0]) {
		t.Fatalf("row 0 still carries the image under the overlay: %q", out[0])
	}
	if !strings.Contains(out[0], "OVR1") {
		t.Fatalf("row 0 = %q, want the overlay text", out[0])
	}

	// Without the overlay the frame renders the image again.
	renderer.HideOverlay()
	restored := renderer.CompositeOverlays([]string{image}, 20, 6)
	if !IsImageLine(restored[0]) {
		t.Fatalf("row 0 = %q, want the image restored", restored[0])
	}
}

// pi v1.10.0 c4c99adbc (packages/tui/src/tui.ts resolveFakeCursor and
// prepareTextLine): one line's fake-cursor resolution and text preparation are
// available on their own, and applyLineResets is the preparation plus the
// trailing segment reset.
func TestPrepareTextLineAndResolveFakeCursor(t *testing.T) {
	renderer := NewRenderer(&fakeTerminal{width: 20, height: 6})
	line := "before" + CursorMarker + "text" + FakeCursorStart + "focused" + FakeCursorEnd

	prepared := renderer.prepareTextLine(line)
	if strings.Contains(prepared, CursorMarker) {
		t.Fatalf("prepareTextLine kept the cursor marker: %q", prepared)
	}
	// The fake-cursor markers are resolveFakeCursor's input, not text.
	if !strings.Contains(prepared, FakeCursorStart) || !strings.Contains(prepared, "focused") {
		t.Fatalf("prepareTextLine dropped content: %q", prepared)
	}
	if plain := "unchanged"; renderer.prepareTextLine(plain) != plain {
		t.Fatalf("prepareTextLine changed a plain line: %q", renderer.prepareTextLine(plain))
	}

	// The bulk path is the per-line path.
	resolved := renderer.resolveFakeCursors([]string{line})[0]
	if want := renderer.resolveFakeCursor(line); resolved != want {
		t.Fatalf("bulk = %q, want %q", resolved, want)
	}
	if !strings.Contains(resolved, "\x1b[7mfocused\x1b[27m") {
		t.Fatalf("resolution = %q", resolved)
	}

	// With the hardware cursor on, the focused pattern drops the inner markers.
	focusedLine := CursorMarker + FakeCursorStart + "focused" + FakeCursorEnd
	renderer.ShowHardwareCursor = true
	focused := renderer.resolveFakeCursor(focusedLine)
	if strings.Contains(focused, FakeCursorStart) || strings.Contains(focused, FakeCursorEnd) || !strings.Contains(focused, "focused") {
		t.Fatalf("focused resolution = %q", focused)
	}

	// applyLineResets is the preparation plus the reset, for text lines only.
	resets := renderer.ApplyLineResets([]string{line, "\x1b_Gimage"})
	if resets[0] != renderer.prepareTextLine(line)+segmentReset {
		t.Fatalf("applyLineResets = %q", resets[0])
	}
	if resets[1] != "\x1b_Gimage" {
		t.Fatalf("image line = %q", resets[1])
	}
}

// pi v1.10.0 (23b38e60d) packages/tui/src/tui.ts hideImagesUnderOverlay scans
// images that intersect an overlay rectangle, including a Kitty image whose
// line is above the viewport and extends into it, and strips only intersecting
// sequences (keeping surrounding text). Images beside the overlay stay, and
// compositeTuiLine passes their line through. The port replaced only an image
// line at the overlay row with spaces and missed the other cases.
func TestCompositeOverlaysHidesOnlyImagesUnderTheOverlay(t *testing.T) {
	t.Run("image beside overlay stays", func(t *testing.T) {
		renderer := NewRenderer(&fakeTerminal{width: 20, height: 1})
		renderer.ShowOverlay(&staticComponent{lines: []string{"OV"}}, &OverlayOptions{
			Width: new(4), Anchor: OverlayAnchorTopLeft,
		})
		image := strings.Repeat(" ", 8) + EncodeKitty("AAAA", KittyEncodeOptions{
			Columns: 2, HasColumns: true, Rows: 1, HasRows: true, ImageID: 7,
		})
		result := renderer.CompositeOverlays([]string{image}, 20, 1)
		if want := []string{image}; !slices.Equal(result, want) {
			t.Fatalf("result = %q\nwant    %q", result, want)
		}
	})

	t.Run("image above viewport is stripped and text kept", func(t *testing.T) {
		renderer := NewRenderer(&fakeTerminal{width: 20, height: 3})
		renderer.ShowOverlay(&staticComponent{lines: []string{"OV"}}, &OverlayOptions{
			Width: new(4), Anchor: OverlayAnchorTopLeft, Row: new(1),
		})
		image := "\x1b_Gi=7,c=2,r=3;AAAA\x1b\\"
		lines := []string{"line0", "line1", "line2", "line3", "pre" + image + "post", "line5", "line6"}
		result := renderer.CompositeOverlays(lines, 20, 3)
		want := []string{"line0", "line1", "line2", "line3", "prepost", CompositeTuiLine("line5", "OV", 0, 4, 20), "line6"}
		if !slices.Equal(result, want) {
			t.Fatalf("result = %q\nwant    %q", result, want)
		}
	})
}

type cursorCountingTerminal struct {
	*fakeTerminal
	hideCalls int
}

func (t *cursorCountingTerminal) HideCursor() { t.hideCalls++ }

// pi v1.10.0 (23b38e60d) packages/tui/src/tui.ts hideTerminalCursor only hides
// the cursor while the TUI owns the terminal; after stop() the shell owns the
// cursor and it must stay visible. The port called Terminal.HideCursor
// unconditionally from SetShowHardwareCursor, ShowOverlay, Hide and HideOverlay.
func TestRendererKeepsCursorVisibleAfterStop(t *testing.T) {
	terminal := &cursorCountingTerminal{fakeTerminal: &fakeTerminal{width: 20, height: 6}}
	renderer := NewRenderer(terminal)
	renderer.ShowOverlay(&staticComponent{lines: []string{"overlay"}}, nil)
	renderer.HideOverlay()
	renderer.Stop(TuiStopOptions{})
	if terminal.hideCalls != 2 {
		t.Fatalf("running hide calls = %d, want 2", terminal.hideCalls)
	}

	terminal.hideCalls = 0
	renderer.SetShowHardwareCursor(true)
	renderer.SetShowHardwareCursor(false)
	renderer.ShowOverlay(&staticComponent{lines: []string{"overlay"}}, nil)
	renderer.HideOverlay()
	if terminal.hideCalls != 0 {
		t.Fatalf("hide calls after stop = %d, want 0", terminal.hideCalls)
	}
}

// pi v1.10.0 (23b38e60d) packages/tui/src/tui.ts handleTerminalInput runs
// input listeners before consumeCellSizeResponse, so a listener can consume or
// transform a CSI 6 cell-size reply before the renderer applies or recognizes
// it. The port consumed cell-size replies before any listener.
func TestRendererInputListenersRunBeforeCellSizeConsumption(t *testing.T) {
	previous := GetCellDimensions()
	t.Cleanup(func() { SetCellDimensions(previous) })
	SetCellDimensions(CellDimensions{WidthPx: 1, HeightPx: 1})
	reply := "\x1b[6;36;18t"
	renderer := NewRenderer(&fakeTerminal{width: 20, height: 6})
	target := &inputComponent{}
	renderer.AddChild(target)
	renderer.SetFocus(target)

	var seen []string
	remove := renderer.AddInputListener(func(data string) TuiInputListenerResult {
		seen = append(seen, data)
		return TuiInputListenerResult{Consume: true}
	})
	renderer.HandleTerminalInput(reply)
	if want := []string{reply}; !slices.Equal(seen, want) {
		t.Fatalf("consume listener saw %q, want %q", seen, want)
	}
	if got := GetCellDimensions(); got != (CellDimensions{WidthPx: 1, HeightPx: 1}) {
		t.Fatalf("dimensions after consumed reply = %+v, want unchanged", got)
	}
	remove()

	renderer.AddInputListener(func(data string) TuiInputListenerResult {
		if data == "cell" {
			return TuiInputListenerResult{Data: reply, HasData: true}
		}
		return TuiInputListenerResult{}
	})
	renderer.HandleTerminalInput("cell")
	if got := GetCellDimensions(); got != (CellDimensions{WidthPx: 18, HeightPx: 36}) {
		t.Fatalf("dimensions after transformed reply = %+v, want 18x36", got)
	}
	if len(target.input) != 0 {
		t.Fatalf("transformed cell-size reply reached the component: %q", target.input)
	}
}

type startOrderTerminal struct {
	*fakeTerminal
	events []string
}

func (t *startOrderTerminal) Start(func(string), func()) {
	t.events = append(t.events, "start")
}
func (t *startOrderTerminal) HideCursor() {
	t.events = append(t.events, "hide")
}
func (t *startOrderTerminal) Write(data string) {
	t.events = append(t.events, "write:"+data)
	t.fakeTerminal.Write(data)
}

// pi v1.10.0 (23b38e60d) packages/tui/src/tui.ts TuiBase.start calls
// afterTerminalStart, then hideCursor, then replays color-scheme notifications,
// then queries the cell size, then requests a render. The port wrote the
// notification and cell-size query before the hook and hid the cursor last.
func TestRendererStartOrderMatchesUpstream(t *testing.T) {
	withImageCapabilities(t, ImageProtocolKitty, true)
	terminal := &startOrderTerminal{fakeTerminal: &fakeTerminal{width: 80, height: 24}}
	renderer := NewRenderer(terminal)
	renderer.SetTerminalColorSchemeNotifications(true)
	renderer.OnAfterTerminalStart = func() {
		terminal.events = append(terminal.events, "after-start")
	}
	renderer.Start()
	defer renderer.Stop(TuiStopOptions{PreserveScreen: true})
	want := []string{"start", "after-start", "hide", "write:\x1b[?2031h", "write:\x1b[16t"}
	if !slices.Equal(terminal.events, want) {
		t.Fatalf("start events = %q, want %q", terminal.events, want)
	}
}

// Animator.AnimationFrame documents a non-positive delay as "as soon as
// possible". NextAnimation merged the screen's own deadline with a child's by
// only accepting a positive screen delay smaller than the child delay, so a
// zero/negative screen deadline lost to a slower child and delayed the frame.
func TestNextAnimationKeepsAnImmediateScreenDeadline(t *testing.T) {
	renderer := &Renderer{
		clock:        time.Now,
		MountedRoots: func() []Component { return []Component{&gatedAnimator{delay: time.Second}} },
		OnAnimationFrame: func(time.Time) (bool, time.Duration) {
			return true, 0
		},
	}
	need, delay := renderer.NextAnimation()
	if !need || delay != 0 {
		t.Fatalf("NextAnimation = (%v, %v), want (true, 0)", need, delay)
	}
}

// pi v1.10.0 (23b38e60d) packages/tui/src/tui.ts resolveFakeCursor uses
// String.replace(FOCUSED_FAKE_CURSOR, "$1$2"), which removes the fake cursor
// markers from only the first match on the line; later marker pairs resolve to
// reverse video. The port used ReplaceAllString and stripped them all.
func TestResolveFakeCursorReplacesOnlyFirstFocusedCursor(t *testing.T) {
	renderer := NewRenderer(&fakeTerminal{width: 20, height: 6})
	renderer.ShowHardwareCursor = true
	line := CursorMarker + FakeCursorStart + "a" + FakeCursorEnd +
		CursorMarker + FakeCursorStart + "b" + FakeCursorEnd
	got := renderer.resolveFakeCursor(line)
	want := CursorMarker + "a" + CursorMarker + "\x1b[7mb\x1b[27m"
	if got != want {
		t.Fatalf("resolved = %q, want %q", got, want)
	}
}
