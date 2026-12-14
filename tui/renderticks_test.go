package tui

import (
	"testing"
)

// TestRequestRenderCoalescesIntoTicks asserts the loop-mode contract: N render
// requests collapse into a single pending tick (capacity 1), so a burst of
// state changes cannot schedule N paints.
func TestRequestRenderCoalescesIntoTicks(t *testing.T) {
	terminal := &fakePostTerminal{width: 40, height: 10}
	screen := NewMainScreen(terminal, false, "")

	for range 50 {
		screen.RequestRender(false)
	}
	if got := len(screen.RenderTicks()); got != 1 {
		t.Fatalf("pending ticks = %d, want 1 (coalesced)", got)
	}
	// Consuming the tick and rendering once paints exactly once.
	<-screen.RenderTicks()
	before := screen.RenderCount()
	screen.RenderNow(false)
	if got := screen.RenderCount() - before; got != 1 {
		t.Fatalf("renders after one tick = %d, want 1", got)
	}
	// A request after the paint re-arms the tick.
	screen.RequestRender(false)
	if got := len(screen.RenderTicks()); got != 1 {
		t.Fatalf("pending ticks after a new request = %d, want 1", got)
	}
}

// TestRequestRenderNeverArmsATimer pins the contract: there is no
// internal render timer — a request only queues a tick, and nothing paints until
// the owner paints. NewRenderer always creates the tick channel, so a request is
// never dropped here; what this checks is that the request itself does no work.
func TestRequestRenderNeverArmsATimer(t *testing.T) {
	terminal := &fakePostTerminal{width: 40, height: 10}
	screen := NewMainScreen(terminal, false, "")

	screen.RequestRender(false)
	if got := len(screen.RenderTicks()); got != 1 {
		t.Fatalf("pending ticks = %d, want 1", got)
	}
	if screen.RenderCount() != 0 {
		t.Fatalf("renders before the owner paints = %d, want 0", screen.RenderCount())
	}
}
