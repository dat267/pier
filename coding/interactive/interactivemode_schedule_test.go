package interactive

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dat267/pier/tui"
)

// fakeLoopHost stands in for the renderer and the raw terminal: the four things
// the loop's scheduling asks the outside world.
type fakeLoopHost struct {
	animCalls   int
	animNeeds   bool
	animDelay   time.Duration
	flushAt     time.Time
	flushed     int
	renderTick  chan struct{}
	beatWork    bool
	outputBytes int64
	contentTick bool
	viewTick    bool
}

func (h *fakeLoopHost) PendingWriteBytes() int64 { return h.outputBytes }

func (h *fakeLoopHost) HasPendingBeatWork() bool { return h.beatWork }

func (h *fakeLoopHost) NextAnimation() (bool, time.Duration) {
	h.animCalls++
	return h.animNeeds, h.animDelay
}
func (h *fakeLoopHost) NextInputFlushDeadline() (time.Time, bool) {
	return h.flushAt, !h.flushAt.IsZero()
}
func (h *fakeLoopHost) FlushPendingInput() { h.flushed++ }
func (h *fakeLoopHost) RenderTicks() <-chan struct{} {
	if h.renderTick == nil {
		h.renderTick = make(chan struct{}, 1)
	}
	return h.renderTick
}
func (h *fakeLoopHost) pushRenderTick() {
	h.contentTick = true
	h.RenderTicks()
	select {
	case h.renderTick <- struct{}{}:
	default:
	}
}
func (h *fakeLoopHost) pushViewRenderTick() {
	h.viewTick = true
	h.RenderTicks()
	select {
	case h.renderTick <- struct{}{}:
	default:
	}
}
func (h *fakeLoopHost) TakeRenderRequest() (content, view bool) {
	content, view = h.contentTick, h.viewTick
	h.contentTick, h.viewTick = false, false
	return content, view
}

type scheduleHarness struct {
	host     *fakeLoopHost
	schedule *loopSchedule
	paints   int
}

func newScheduleHarness() *scheduleHarness {
	h := &scheduleHarness{host: &fakeLoopHost{}}
	h.schedule = newLoopSchedule(h.host, func() { h.paints++ })
	return h
}

func (h *scheduleHarness) armed() bool { return h.schedule.arm() != nil }

// TestLoopScheduleArmsALiveAnimatorWithoutATurn is the regression test for the
// freeze: a tool's elapsed label can be built between the walk and the next
// paint, and only a paint invalidates the cached walk. With no turn active there
// is no fallback, so a stale "nothing animates" scan must not suppress the arm —
// the label would have nothing that repainted it.
func TestLoopScheduleArmsALiveAnimatorWithoutATurn(t *testing.T) {
	h := newScheduleHarness()
	h.host.animNeeds = false
	if h.armed() {
		t.Fatal("nothing animates, but the loop armed a tick")
	}
	if h.host.animCalls != 1 {
		t.Fatalf("walks = %d, want 1", h.host.animCalls)
	}

	// The tool appears. No paint follows before the scan's box expires.
	h.host.animNeeds = true
	h.host.animDelay = time.Second
	h.schedule.scanAt = time.Now().Add(-2 * time.Second)

	if !h.armed() {
		t.Fatal("a live animator was not armed: its label would freeze")
	}
	if h.host.animCalls != 2 {
		t.Fatalf("walks = %d, want 2 (the stale scan was not re-walked)", h.host.animCalls)
	}
}

// TestLoopScheduleTimeBoxesANothingAnimatesScan pins the cost side: a fresh
// "nothing animates" walk still short-circuits, so an input event that paints
// nothing does not pay for the walk (D164).
func TestLoopScheduleTimeBoxesANothingAnimatesScan(t *testing.T) {
	h := newScheduleHarness()
	h.host.animNeeds = false
	h.armed()
	h.armed()
	if h.host.animCalls != 1 {
		t.Fatalf("walks = %d, want 1: a fresh scan was re-walked", h.host.animCalls)
	}
	h.schedule.scanAt = time.Now().Add(-2 * time.Second)
	h.armed()
	if h.host.animCalls != 2 {
		t.Fatalf("walks = %d, want 2: a stale scan was not re-walked", h.host.animCalls)
	}
}

// TestLoopScheduleTicksWhileWorkIsActive pins the fallback that covers a walk
// which does not reach a freshly built label.
func TestLoopScheduleTicksWhileWorkIsActive(t *testing.T) {
	h := newScheduleHarness()
	h.host.animNeeds = false
	h.schedule.work.active = true
	h.schedule.scanValid = true
	h.schedule.scanNeeds = false
	h.schedule.scanAt = time.Now()

	if !h.armed() {
		t.Fatal("a running turn must tick even when the walk reports nothing")
	}
	if delay := time.Until(h.schedule.deadline); delay <= 0 || delay > 2*time.Second {
		t.Fatalf("tick delay = %v", delay)
	}
}

// TestLoopScheduleAPaintInvalidatesTheScan pins the invalidation contract: a
// paint is the only thing that can change a component's animation state.
func TestLoopScheduleAPaintInvalidatesTheScan(t *testing.T) {
	h := newScheduleHarness()
	h.host.animNeeds = false
	h.armed()
	if h.host.animCalls != 1 {
		t.Fatalf("walks = %d, want 1", h.host.animCalls)
	}
	h.schedule.paintNow()
	if h.paints != 1 {
		t.Fatalf("paints = %d, want 1", h.paints)
	}
	h.armed()
	if h.host.animCalls != 2 {
		t.Fatalf("walks = %d, want 2: a paint did not invalidate the scan", h.host.animCalls)
	}
}

// TestLoopScheduleSharesItsTimerWithTheInputFlushDeadline pins that a lone ESC or
// a split sequence is flushed on the same loop timer as animation.
func TestLoopScheduleSharesItsTimerWithTheInputFlushDeadline(t *testing.T) {
	h := newScheduleHarness()
	h.host.flushAt = time.Now().Add(50 * time.Millisecond)
	if !h.armed() {
		t.Fatal("an input flush deadline must arm the loop timer")
	}
	if !h.schedule.deadline.Equal(h.host.flushAt) {
		t.Fatalf("deadline = %v, want the flush deadline %v", h.schedule.deadline, h.host.flushAt)
	}

	// An already-expired deadline flushes now, on this beat, before painting.
	h2 := newScheduleHarness()
	h2.host.flushAt = time.Now().Add(-time.Second)
	h2.armed()
	if h2.host.flushed != 1 {
		t.Fatalf("flushes = %d, want 1 for an expired deadline", h2.host.flushed)
	}
}

// TestLoopScheduleCoalescesPaintsWithinTheFrameInterval pins that a burst of
// render ticks paints once per frame interval, and that a later one paints
// immediately.
func TestLoopScheduleCoalescesPaintsWithinTheFrameInterval(t *testing.T) {
	h := newScheduleHarness()
	h.schedule.paintNow()
	h.schedule.coalescePaint()
	if h.paints != 1 {
		t.Fatalf("paints = %d, want 1: a render tick inside the frame interval painted again", h.paints)
	}
	if h.schedule.paintChannel() == nil {
		t.Fatal("a coalesced paint was not scheduled")
	}
	<-h.schedule.paintChannel()
	h.schedule.paintNow()
	if h.paints != 2 {
		t.Fatalf("paints = %d, want 2", h.paints)
	}

	h.schedule.lastPaint = time.Now().Add(-time.Hour)
	h.schedule.coalescePaint()
	if h.paints != 3 {
		t.Fatalf("paints = %d, want 3: a render tick after the interval must paint now", h.paints)
	}
}

// TestLoopSchedulePaintsInputOnlyWhenARenderTickIsPending pins D164's rule: a
// keystroke that changed nothing asks for nothing and costs no frame.
func TestLoopSchedulePaintsInputOnlyWhenARenderTickIsPending(t *testing.T) {
	h := newScheduleHarness()
	h.schedule.paintIfRequested()
	if h.paints != 0 {
		t.Fatalf("paints = %d, want none without a pending render tick", h.paints)
	}
	h.host.pushRenderTick()
	h.schedule.paintIfRequested()
	if h.paints != 1 {
		t.Fatalf("paints = %d, want one", h.paints)
	}
}

// TestLoopScheduleDefersPaintsUntilOutputDrains pins D198: all paint paths
// retain a request while the console is backed up, rather than generating
// differential frames that cannot yet be delivered.
func TestLoopScheduleDefersPaintsUntilOutputDrains(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newScheduleHarness()
		defer h.schedule.close()
		h.host.outputBytes = 256 * 1024
		for range 100 {
			h.host.pushRenderTick()
			h.schedule.paintIfRequested()
			h.schedule.paintNow() // resize and animation use this path too
			h.schedule.coalescePaint()
		}
		if h.paints != 0 {
			t.Fatalf("backed-up console generated %d frames, want none", h.paints)
		}
		if h.schedule.paintChannel() == nil {
			t.Fatal("deferred render request has no retry wake-up")
		}
		// Hysteresis prevents a nearly full writer from repeatedly repainting.
		h.host.outputBytes = 128*1024 + 1
		<-h.schedule.paintChannel()
		h.schedule.paintNow()
		if h.paints != 0 || h.schedule.paintChannel() == nil {
			t.Fatal("paint resumed before the low-water mark")
		}
		// No new render request is required after the writer catches up.
		h.host.outputBytes = 128 * 1024
		<-h.schedule.paintChannel()
		h.schedule.paintNow()
		if h.paints != 1 || h.schedule.paintChannel() != nil {
			t.Fatalf("drained console paints=%d retry=%v, want one final input paint and no retry", h.paints, h.schedule.paintChannel())
		}
	})
}

func TestDeferredPaintRetryIsNotPostponedByRenderRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newScheduleHarness()
		defer h.schedule.close()
		h.host.outputBytes = 256 * 1024
		h.schedule.paintNow()
		for range 8 {
			time.Sleep(time.Millisecond)
			h.host.pushRenderTick()
			h.schedule.paintIfRequested()
		}
		time.Sleep(8 * time.Millisecond)
		h.host.outputBytes = 0
		select {
		case <-h.schedule.paintChannel():
			h.schedule.paintNow()
		default:
			t.Fatal("render requests postponed the original 16 ms retry")
		}
		if h.paints != 1 {
			t.Fatalf("recovery paints = %d, want one", h.paints)
		}
	})
}

// TestLoopScheduleRunsOneWorkAtATime pins the work queue: at most one blocking
// unit runs, the rest queue, and finishing starts the next.
func TestLoopScheduleRunsOneWorkAtATime(t *testing.T) {
	h := newScheduleHarness()
	h.schedule.setContext(context.Background())
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseWork := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseWork()
	done := make(chan string, 4)

	h.schedule.runWork(func(context.Context) error {
		<-release
		done <- "a"
		return nil
	})
	if !h.schedule.workActive() {
		t.Fatal("work did not start")
	}
	h.schedule.runWork(func(context.Context) error {
		done <- "b"
		return nil
	})
	if h.schedule.workActive() != true {
		t.Fatal("the second unit must queue, not run")
	}
	select {
	case got := <-done:
		t.Fatalf("a second unit ran concurrently (%q)", got)
	default:
	}

	releaseWork()
	if err := <-h.schedule.workDone(); err != nil {
		t.Fatalf("work error = %v", err)
	}
	if got := <-done; got != "a" {
		t.Fatalf("first unit = %q, want a", got)
	}
	h.schedule.finishWork()
	if got := <-done; got != "b" {
		t.Fatalf("next unit = %q, want b", got)
	}
	h.schedule.finishWork()
	if h.schedule.workActive() {
		t.Fatal("work still active after the queue drained")
	}
}

// TestLoopScheduleFlushesAndPaintsOnAnimationFire pins the fire path: the
// deadline clears so the next iteration re-walks.
func TestLoopScheduleFlushesAndPaintsOnAnimationFire(t *testing.T) {
	h := newScheduleHarness()
	h.host.animNeeds = true
	h.host.animDelay = time.Second
	h.armed()
	h.schedule.animationFired()
	if !h.schedule.deadline.IsZero() {
		t.Fatalf("deadline = %v, want cleared", h.schedule.deadline)
	}
	if !h.armed() {
		t.Fatal("the loop did not re-arm after the frame fired")
	}
}

// pi v1.11.0 daedfce41 (packages/tui/test/tui-render.test.ts): content frames
// wait twice the median cost of the last five, measured from the start of the
// previous frame, capped at 100 ms.
func TestLoopScheduleSpacesExpensiveContentFramesByMedianCost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newScheduleHarness()
		defer h.schedule.close()
		cost := 40 * time.Millisecond
		h.schedule.paint = func() {
			h.paints++
			if cost > 0 {
				time.Sleep(cost)
			}
		}
		var lastFrameStart time.Time
		for range 5 {
			lastFrameStart = time.Now()
			h.schedule.paintNow()
		}
		h.host.pushRenderTick()
		h.schedule.coalescePaint()
		if h.paints != 5 {
			t.Fatalf("expensive content frame painted without waiting (%d paints)", h.paints)
		}
		if h.schedule.paintChannel() == nil {
			t.Fatal("expensive content frame was not deferred")
		}
		<-h.schedule.paintChannel()
		frameAt := time.Now()
		h.schedule.paintNow()
		if elapsed := frameAt.Sub(lastFrameStart); elapsed < 75*time.Millisecond {
			t.Fatalf("content frame after %v, want at least 75 ms", elapsed)
		}
	})
}

// pi v1.11.0 daedfce41: the median ignores a single slow frame. An average of
// [160, 2, 2, 2, 2] ms would stretch the next frame to about 70 ms.
func TestLoopScheduleMedianIgnoresASingleSlowContentFrame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newScheduleHarness()
		defer h.schedule.close()
		cost := 160 * time.Millisecond
		h.schedule.paint = func() {
			h.paints++
			if cost > 0 {
				time.Sleep(cost)
			}
		}
		costs := []time.Duration{160 * time.Millisecond, 2 * time.Millisecond, 2 * time.Millisecond, 2 * time.Millisecond, 2 * time.Millisecond}
		var lastFrameStart time.Time
		for _, c := range costs {
			cost = c
			lastFrameStart = time.Now()
			h.schedule.paintNow()
		}
		h.host.pushRenderTick()
		h.schedule.coalescePaint()
		<-h.schedule.paintChannel()
		frameAt := time.Now()
		h.schedule.paintNow()
		if elapsed := frameAt.Sub(lastFrameStart); elapsed >= 50*time.Millisecond {
			t.Fatalf("content frame after %v, want under 50 ms (median, not average)", elapsed)
		}
	})
}

// pi v1.11.0 daedfce41: a view change renders at the minimum interval, even
// after expensive content frames.
func TestLoopScheduleViewChangeUsesMinimumInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newScheduleHarness()
		defer h.schedule.close()
		cost := 40 * time.Millisecond
		h.schedule.paint = func() {
			h.paints++
			if cost > 0 {
				time.Sleep(cost)
			}
		}
		var lastFrameStart time.Time
		for range 5 {
			lastFrameStart = time.Now()
			h.schedule.paintNow()
		}
		cost = 0
		h.host.pushViewRenderTick()
		h.schedule.coalescePaint()
		var frameAt time.Time
		if h.paints == 5 {
			<-h.schedule.paintChannel()
			frameAt = time.Now()
			h.schedule.paintNow()
		} else {
			frameAt = time.Now()
		}
		if elapsed := frameAt.Sub(lastFrameStart); elapsed >= 75*time.Millisecond {
			t.Fatalf("view frame after %v, want under 75 ms", elapsed)
		}
	})
}

// pi v1.11.0 daedfce41: a view change preempts a content frame waiting for its
// longer interval.
func TestLoopScheduleViewChangePreemptsDeferredContentFrame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newScheduleHarness()
		defer h.schedule.close()
		cost := 40 * time.Millisecond
		h.schedule.paint = func() {
			h.paints++
			if cost > 0 {
				time.Sleep(cost)
			}
		}
		var lastFrameStart time.Time
		for range 5 {
			lastFrameStart = time.Now()
			h.schedule.paintNow()
		}
		cost = 0
		h.host.pushRenderTick()
		h.schedule.coalescePaint()
		if h.paints != 5 || h.schedule.paintChannel() == nil {
			t.Fatalf("content frame not deferred: paints=%d timer=%v", h.paints, h.schedule.paintChannel())
		}
		time.Sleep(10 * time.Millisecond)
		h.host.pushViewRenderTick()
		h.schedule.coalescePaint()
		frameAt := time.Now()
		if h.paints != 6 {
			t.Fatalf("view change did not preempt the content timer (paints=%d)", h.paints)
		}
		if elapsed := frameAt.Sub(lastFrameStart); elapsed >= 75*time.Millisecond {
			t.Fatalf("view frame after %v, want under 75 ms", elapsed)
		}
	})
}

// pi v1.11.0 daedfce41: view-only frames are not measured, or their cheap cost
// would pull the median down and remove the spacing for content frames.
func TestLoopScheduleViewOnlyFramesDoNotEnterFrameCosts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newScheduleHarness()
		defer h.schedule.close()
		cost := 40 * time.Millisecond
		h.schedule.paint = func() {
			h.paints++
			if cost > 0 {
				time.Sleep(cost)
			}
		}
		for range 5 {
			h.schedule.paintNow()
		}
		cost = 0
		for range 5 {
			h.schedule.lastPaint = time.Now().Add(-time.Hour)
			h.host.pushViewRenderTick()
			h.schedule.coalescePaint()
		}
		h.schedule.lastPaint = time.Now()
		contentStarted := time.Now()
		h.host.pushRenderTick()
		h.schedule.coalescePaint()
		if h.paints != 10 {
			t.Fatalf("content frame painted without spacing after view frames (paints=%d)", h.paints)
		}
		if h.schedule.paintChannel() == nil {
			t.Fatal("view-only frames pulled the content interval down")
		}
		<-h.schedule.paintChannel()
		frameAt := time.Now()
		h.schedule.paintNow()
		if elapsed := frameAt.Sub(contentStarted); elapsed < 75*time.Millisecond {
			t.Fatalf("content frame after %v following view frames, want at least 75 ms", elapsed)
		}
	})
}

// pi v1.11.0 daedfce41: the interval is capped at 100 ms from the previous
// frame start so a slow rate cannot lag behind streamed text.
func TestLoopScheduleCapsExpensiveContentIntervalAt100ms(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newScheduleHarness()
		defer h.schedule.close()
		cost := 80 * time.Millisecond
		h.schedule.paint = func() {
			h.paints++
			if cost > 0 {
				time.Sleep(cost)
			}
		}
		var lastFrameStart time.Time
		for range 5 {
			lastFrameStart = time.Now()
			h.schedule.paintNow()
		}
		h.host.pushRenderTick()
		h.schedule.coalescePaint()
		<-h.schedule.paintChannel()
		frameAt := time.Now()
		h.schedule.paintNow()
		if elapsed := frameAt.Sub(lastFrameStart); elapsed < 99*time.Millisecond || elapsed > 105*time.Millisecond {
			t.Fatalf("content frame after %v, want about 100 ms", elapsed)
		}
	})
}

// pi v1.11.0 daedfce41: the loop host reads the renderer's distinction between
// a content request and a view-only request.
func TestRunLoopHostTakesRendererRequestKind(t *testing.T) {
	screen := tui.NewAltScreen(&fakeRendererTerminal{width: 20, height: 4}, false, t.TempDir(), tui.AltScreenOptions{})
	host := runLoopHost{&RunWiring{UI: screen}}

	screen.RequestViewRender()
	if content, view := host.TakeRenderRequest(); content || !view {
		t.Fatalf("view request = content:%v view:%v, want view only", content, view)
	}
	screen.RequestRender(false)
	if content, view := host.TakeRenderRequest(); !content || view {
		t.Fatalf("content request = content:%v view:%v, want content only", content, view)
	}
}
