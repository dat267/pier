package interactive

import (
	"context"
	"fmt"
	"time"
)

// This file owns the UI loop's scheduling: everything that answers "when does
// the loop wake, and why". Three concerns share one timer slot and one piece of
// state each:
//
//   - the work queue: at most one blocking unit (a turn, a compaction flush)
//     runs at a time, and a running unit is what makes a component animate at
//     all (the shell elapsed label);
//   - the animation scan: the renderer's walk over every mounted component is
//     the expensive part of a wake, so its result is cached until a paint
//     invalidates it and a "nothing animates" result is additionally boxed in
//     time (see animationScanBox);
//   - the paint coalescing (D144): a fast event stream paints at most once per frame
//     interval, while input paints only when the dispatch asked for a render
//     (D164).
//
// They live together because they are not independent — the work queue decides
// whether a running tool may hold a live timer the walk did not report, and a
// paint decides what the walk will say next. The loop keeps the select
// dispatch; this module owns the decisions and the timers behind it. Nothing
// here is shared with another goroutine: only the loop goroutine calls it.

// animationScanBox bounds how long a cached "nothing animates" walk is trusted.
// A paint is what changes a component's animation state, so the cache is
// normally dropped by renderUI; but a component can start animating between the
// walk and the next paint — a tool's elapsed label is built after its call
// event — and with no turn active nothing else would re-walk. The box is
// upstream's own tick period, so the worst case (a label one beat late) matches
// what upstream's per-call interval gives.
const animationScanBox = time.Second

// minInteractiveFrameInterval bounds the coalesced render-tick paint rate
// (60 fps). Input, resize and animation paints are not bounded: they are
// already rare and latency-sensitive.
//
// pi v1.11.0 daedfce41: a content frame waits twice the median cost of the last
// five measured frames, measured from the previous frame's start, clamped to
// [16 ms, 100 ms]. View-only frames render at the minimum interval and are not
// measured.
const (
	minInteractiveFrameInterval = 16 * time.Millisecond
	maxInteractiveFrameInterval = 100 * time.Millisecond
	interactiveFrameCostSamples = 5
)

// D198: defer new paints at 256 KiB of committed output and resume at 128 KiB.
// Already generated differential frames remain lossless. One frame may exceed
// the high-water mark; this is a scheduling threshold, not a hard byte cap.
const (
	terminalOutputHighWaterBytes = 256 * 1024
	terminalOutputLowWaterBytes  = 128 * 1024
)

// loopHost is the schedule's window on the outside world: the renderer's
// animation walk and render ticks, and the raw terminal's input-flush
// deadlines. It exists so the schedule's decisions can be tested without a
// renderer, a terminal, or a layout.
type loopHost interface {
	// NextAnimation reports whether a component needs another frame and how
	// long until it.
	NextAnimation() (bool, time.Duration)
	// NextInputFlushDeadline reports when pending input must be flushed (a lone
	// ESC, an incomplete sequence, a split keyboard-protocol response).
	NextInputFlushDeadline() (time.Time, bool)
	// HasPendingBeatWork reports whether a beat still has pending work (a
	// deferred transcript chunk, a thinking sweep); the loop keeps ticking
	// while it does.
	HasPendingBeatWork() bool
	// FlushPendingInput dispatches the sequences whose deadlines expired.
	FlushPendingInput()
	// RenderTicks is the renderer's coalesced render-request channel: a pending
	// tick means "a paint is wanted".
	RenderTicks() <-chan struct{}
	// TakeRenderRequest consumes what the pending tick asks for: a content
	// change is measured for frame pacing, a view-only change uses the minimum
	// interval and is not measured.
	TakeRenderRequest() (content, view bool)
}

// outputBacklog is optional for terminals and schedule hosts. Reporting must
// be lock-free because the UI loop samples it before each paint.
type outputBacklog interface {
	PendingWriteBytes() int64
}

// runnerWorkState is the loop-owned work bookkeeping: at most one blocking
// unit (a turn, a compaction-queue flush) runs at a time, with the rest
// queued. Nothing here is shared with other goroutines: only the loop
// goroutine mutates it.
type runnerWorkState struct {
	done    chan error
	ctx     context.Context
	active  bool
	pending []func(context.Context) error
}

// loopSchedule is the loop's scheduling state. Loop goroutine only.
type loopSchedule struct {
	host loopHost
	// paint renders the current state. It is what invalidates the animation
	// scan, so the schedule calls it through here rather than the renderer.
	paint func()

	// work is the loop-owned work queue: at most one blocking unit at a time,
	// the rest queued in arrival order.
	work runnerWorkState

	animationTimer *time.Timer
	deadline       time.Time
	scanValid      bool
	scanNeeds      bool
	scanAt         time.Time

	paintTimer   *time.Timer
	paintCh      <-chan time.Time
	lastPaint    time.Time
	paintAt      time.Time
	outputPaused bool

	// pendingContent and pendingView accumulate coalesced requests until the
	// frame they request is actually painted (a deferred paint keeps them).
	pendingContent bool
	pendingView    bool
	// frameCosts holds the recent measured content frame durations in a ring;
	// view-only frames are not recorded.
	frameCosts     [interactiveFrameCostSamples]time.Duration
	frameCostCount int
	frameCostIndex int
}

func newLoopSchedule(host loopHost, paint func()) *loopSchedule {
	schedule := &loopSchedule{
		host:      host,
		paint:     paint,
		lastPaint: time.Now(),
	}
	schedule.animationTimer = time.NewTimer(time.Hour)
	schedule.animationTimer.Stop()
	schedule.paintTimer = time.NewTimer(time.Hour)
	schedule.paintTimer.Stop()
	return schedule
}

// close stops the timers. The loop defers it.
func (s *loopSchedule) close() {
	s.animationTimer.Stop()
	s.paintTimer.Stop()
	s.paintCh = nil
}

// setContext installs the work context (the run context). Work started later
// runs under it.
func (s *loopSchedule) setContext(ctx context.Context) { s.work.ctx = ctx }

// clearContext drops the work context once the run ends.
func (s *loopSchedule) clearContext() { s.work.ctx = nil }

// workContext returns the work context. Only the loop goroutine may call it.
func (s *loopSchedule) workContext() context.Context { return s.work.ctx }

// workActive reports whether a blocking unit is running. The loop selects on
// input only while it is not.
func (s *loopSchedule) workActive() bool { return s.work.active }

// workDone is the completion channel of the running unit.
func (s *loopSchedule) workDone() <-chan error { return s.work.done }

// runWork schedules blocking work. It never blocks, and it may only be called
// from the loop goroutine (handlers dispatch work this way).
func (s *loopSchedule) runWork(fn func(context.Context) error) {
	if fn == nil {
		return
	}
	if !s.work.active {
		s.startWork(fn)
		return
	}
	s.work.pending = append(s.work.pending, fn)
}

// startWork launches fn in its own goroutine and records the completion
// channel. A panic is surfaced like a returned error instead of killing the
// process.
func (s *loopSchedule) startWork(fn func(context.Context) error) {
	done := make(chan error, 1)
	s.work.done = done
	s.work.active = true
	workCtx := s.work.ctx
	if workCtx == nil {
		workCtx = context.Background()
	}
	go func() {
		var err error
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					err = fmt.Errorf("panic: %v", recovered)
				}
			}()
			err = fn(workCtx)
		}()
		done <- err
	}()
}

// finishWork records that the running unit completed and starts the next
// queued one, if any. The caller reports the error.
func (s *loopSchedule) finishWork() {
	s.work.active = false
	s.work.done = nil
	if pending := s.work.pending; len(pending) > 0 {
		next := pending[0]
		pending[0] = nil // Release completed captures from the retained backing array.
		s.work.pending = pending[1:]
		s.startWork(next)
	}
}

// paintChannel is the pending coalesced-paint timer, nil when none is armed.
func (s *loopSchedule) paintChannel() <-chan time.Time { return s.paintCh }

// invalidateScan drops the cached animation walk. renderUI calls it: a paint is
// the only thing that can change a component's animation state.
func (s *loopSchedule) invalidateScan() { s.scanValid = false }

// flushExpiredInput dispatches the input sequences whose deadlines expired.
func (s *loopSchedule) flushExpiredInput() { s.host.FlushPendingInput() }

// animationFired clears the animation deadline when the loop's timer fires, so
// the next iteration re-walks and re-arms.
func (s *loopSchedule) animationFired() { s.deadline = time.Time{} }

// beatWorkInterval is the wake interval while a beat's work is pending (one
// chunk per beat, like upstream's microtask cadence scaled to a frame).
const beatWorkInterval = 16 * time.Millisecond

// absorbRenderRequest folds the renderer's pending request flags into the
// frame the schedule will paint.
func (s *loopSchedule) absorbRenderRequest() {
	content, view := s.host.TakeRenderRequest()
	if content {
		s.pendingContent = true
	}
	if view {
		s.pendingView = true
	}
}

// markContentRequest marks an externally triggered immediate paint (resize or
// animation in the loop) as a measured content frame.
func (s *loopSchedule) markContentRequest() { s.pendingContent = true }

// renderInterval returns the wait from the previous frame's start for the next
// content frame, or the minimum interval for a pending view change.
func (s *loopSchedule) renderInterval() time.Duration {
	if s.pendingView || s.frameCostCount == 0 {
		return minInteractiveFrameInterval
	}
	var sorted [interactiveFrameCostSamples]time.Duration
	copy(sorted[:], s.frameCosts[:s.frameCostCount])
	for i := 1; i < s.frameCostCount; i++ {
		for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	interval := 2 * sorted[s.frameCostCount/2]
	if interval < minInteractiveFrameInterval {
		return minInteractiveFrameInterval
	}
	if interval > maxInteractiveFrameInterval {
		return maxInteractiveFrameInterval
	}
	return interval
}

func (s *loopSchedule) recordFrameCost(cost time.Duration) {
	s.frameCosts[s.frameCostIndex] = cost
	s.frameCostIndex = (s.frameCostIndex + 1) % interactiveFrameCostSamples
	if s.frameCostCount < interactiveFrameCostSamples {
		s.frameCostCount++
	}
}

// paintNow paints the current state and records when, so the next render tick
// can be coalesced against it.
func (s *loopSchedule) paintNow() {
	s.absorbRenderRequest()
	var pending int64
	if host, ok := s.host.(outputBacklog); ok {
		pending = host.PendingWriteBytes()
	}
	if pending >= terminalOutputHighWaterBytes || (s.outputPaused && pending > terminalOutputLowWaterBytes) {
		s.outputPaused = true
		s.armPaint(minInteractiveFrameInterval)
		return
	}
	s.outputPaused = false
	// A frame is measured unless it only changed the view (a scroll or
	// selection); view-only frames reuse component output and would pull the
	// median down.
	measured := s.pendingContent || !s.pendingView
	s.pendingContent = false
	s.pendingView = false
	frameStart := time.Now()
	// No input-read bookkeeping belongs here: until 739a859d this paint released
	// a pending markInputRead tag, and only the latch is gone. A paint is the
	// first moment the keystroke's frame is built, so the deferred mark must not
	// be re-added without its reader.
	s.paint()
	finished := time.Now()
	// A paint is the only thing that can change a component's animation state,
	// so it invalidates the cached walk: the next iteration re-walks and
	// re-arms.
	s.invalidateScan()
	s.lastPaint = frameStart
	if measured {
		s.recordFrameCost(finished.Sub(frameStart))
	}
	if s.paintCh != nil {
		s.paintTimer.Stop()
		s.paintCh = nil
	}
}

// paintIfRequested paints when the dispatch queued a render request.
// RequestRender coalesces onto the tick channel (cap 1), so a pending tick is
// exactly "a paint is wanted"; consuming it here also stops the frame timer
// from repainting the same request.
//
// Input that changed nothing — a bare mouse move, a key release, a terminal
// reply, an already-correct hover — asks for nothing and therefore costs no
// frame. A full frame is O(the transcript), so painting per mouse event was
// what made mouse interaction unusable on a large session (D164).
func (s *loopSchedule) paintIfRequested() {
	select {
	case <-s.host.RenderTicks():
	default:
		return
	}
	s.paintNow()
}

// armPaint preserves an earlier retry deadline, so repeated render requests
// cannot postpone recovery forever. An expired retry is rearmed if still paused.
func (s *loopSchedule) armPaint(wait time.Duration) {
	now := time.Now()
	next := now.Add(wait)
	if s.paintCh == nil || !now.Before(s.paintAt) || next.Before(s.paintAt) {
		s.paintTimer.Reset(wait)
		s.paintCh = s.paintTimer.C
		s.paintAt = next
	}
}

// coalescePaint handles one render tick: paint now, or arm the frame timer when
// the last paint is inside the frame interval, so a burst of streaming updates
// paints once rather than once per delta.
func (s *loopSchedule) coalescePaint() {
	s.absorbRenderRequest()
	if wait := s.renderInterval() - time.Since(s.lastPaint); wait > 0 {
		s.armPaint(wait)
		return
	}
	s.paintNow()
}

// arm points the loop's timer at the next wake — an input flush deadline or an
// animation frame — and returns the channel to select on (nil when there is
// nothing to wait for). An already armed, equal-or-earlier deadline is left
// alone, so a busy event stream cannot starve it.
func (s *loopSchedule) arm() <-chan time.Time {
	// The input flush deadline shares the loop timer; waking for it is handled
	// in the fire path via flushExpiredInput.
	if flushDeadline, ok := s.host.NextInputFlushDeadline(); ok {
		if delay := time.Until(flushDeadline); delay <= 0 {
			// Already expired: flush on this beat, before painting.
			s.flushExpiredInput()
		} else {
			if s.deadline.IsZero() || flushDeadline.Before(s.deadline) {
				s.animationTimer.Reset(delay)
				s.deadline = flushDeadline
			}
			// Preserve an equal or earlier wake while input is pending. Falling
			// through to an idle animation scan would stop the input timer.
			return s.animationTimer.C
		}
	}
	// A beat that left pending work (deferred transcript chunks, the thinking
	// sweep) keeps the loop ticking: with no animation, deadline, or event the
	// select below has no wake-up, so the work would never continue (a resumed
	// session's replay stayed empty until the first input arrived).
	if s.host.HasPendingBeatWork() {
		next := time.Now().Add(beatWorkInterval)
		if s.deadline.IsZero() || next.Before(s.deadline) {
			s.animationTimer.Reset(beatWorkInterval)
			s.deadline = next
		}
		return s.animationTimer.C
	}
	// The animation walk visits every mounted component, and this runs once per
	// loop iteration — once per input event. Reuse the last walk while it still
	// describes the tree: an input event that paints nothing must not pay for
	// the walk (D164). A walk with a deadline stays valid until that deadline
	// passes, which is when the owner must ask again.
	//
	// A "nothing animates" walk is trusted only while it is fresh and no turn is
	// running: a tool with a live timer can be built between the scan and the
	// next paint, and while work is active the fallback below covers it.
	if s.scanValid && !s.scanNeeds && s.deadline.IsZero() && !s.work.active &&
		time.Since(s.scanAt) < animationScanBox {
		return nil
	}
	if s.scanValid && s.scanNeeds && !s.deadline.IsZero() && time.Now().Before(s.deadline) {
		return s.animationTimer.C
	}
	needs, delay := s.host.NextAnimation()
	s.scanAt = time.Now()
	// A running turn can hold a live timer (the shell elapsed label) even when
	// the animation walk did not report one: the walk descends through wrappers
	// and may not reach a freshly built component before the next paint. Tick at
	// least once a second while work is active so such a label cannot freeze.
	if s.work.active && (!needs || delay > time.Second) {
		needs, delay = true, time.Second
	}
	s.scanValid = true
	s.scanNeeds = needs
	if !needs {
		if !s.deadline.IsZero() {
			s.animationTimer.Stop()
			s.deadline = time.Time{}
		}
		return nil
	}
	if delay <= 0 {
		delay = time.Millisecond
	}
	next := time.Now().Add(delay)
	if !s.deadline.IsZero() && !next.Before(s.deadline) {
		return s.animationTimer.C
	}
	s.animationTimer.Reset(delay)
	s.deadline = next
	return s.animationTimer.C
}
