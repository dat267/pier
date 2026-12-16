package interactive

import (
	"context"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dat267/pier/ai"

	"github.com/dat267/pier/coding"
)

// TestQueuedMessageUpdateCannotOverwriteTheNextMessage exercises the D143
// split-queue handoff. Upstream interactive-mode.ts applies message events in
// emission order; a delayed partial must not cross an assistant boundary here.
func TestQueuedMessageUpdateCannotOverwriteTheNextMessage(t *testing.T) {
	dispatcher, _, transcript, _ := newEventTestDispatcher(t)
	queue := newSessionEventQueue()
	defer queue.Close()
	runner := &RunWiring{Events: dispatcher, SessionEvents: queue.Events(), PartialEvents: queue.Partials()}
	first := &ai.AssistantMessage{Content: ai.ContentList{ai.TextContent{Text: "first message"}}}
	second := &ai.AssistantMessage{Content: ai.ContentList{ai.TextContent{Text: "second message"}}}
	stale := &ai.AssistantMessage{Content: ai.ContentList{
		ai.TextContent{Text: "stale partial"},
		ai.ToolCall{ID: "stale-tool", Name: "bash", Arguments: []byte(`{"command":"echo stale"}`)},
	}}
	queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageStart, Agent: agentEvent("message_start", first)})
	runner.drainReadyEvents()
	queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageUpdate, Agent: agentEvent("message_update", stale)})
	queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageEnd, Agent: agentEvent("message_end", first)})
	queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageStart, Agent: agentEvent("message_start", second)})
	runner.drainReadyEvents()

	lines := strings.Join(renderChat(t, transcript.Chat), "\n")
	if !strings.Contains(lines, "second message") || strings.Contains(lines, "stale partial") || strings.Contains(lines, "echo stale") {
		t.Fatalf("delayed partial crossed the message boundary: %q", lines)
	}
	if len(dispatcher.PendingTools()) != 0 {
		t.Fatal("delayed partial created a stale tool")
	}
	current := &ai.AssistantMessage{Content: ai.ContentList{ai.TextContent{Text: "current partial"}}}
	queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageUpdate, Agent: agentEvent("message_update", current)})
	runner.drainReadyEvents()
	lines = strings.Join(renderChat(t, transcript.Chat), "\n")
	if !strings.Contains(lines, "current partial") || strings.Contains(lines, "stale partial") {
		t.Fatalf("current stream's partial was not rendered: %q", lines)
	}
}

// TestSessionEventQueueCoalescesPartials asserts the drop-oldest policy:
// partials are latest-wins (the newest survives, older pending ones are
// dropped) while terminal events are never dropped.
func TestSessionEventQueueCoalescesPartials(t *testing.T) {
	queue := newSessionEventQueue()
	defer queue.Close()

	// Overfill partials with no consumer.
	partial := func(id string) *coding.SessionEvent {
		return &coding.SessionEvent{Type: coding.SessionMessageUpdate, ID: id}
	}
	for i := range sessionEventPartialCapacity * 3 {
		queue.enqueue(partial(strconv.Itoa(i)))
	}
	// Terminal events never drop, even with a full partial buffer.
	terminal := &coding.SessionEvent{Type: coding.SessionMessageEnd, ID: "final"}
	queue.enqueue(terminal)

	// The newest partial is retained; the buffer is bounded by its capacity.
	var seenPartials []string
	for {
		select {
		case event := <-queue.Partials():
			seenPartials = append(seenPartials, event.ID)
			continue
		default:
		}
		break
	}
	if len(seenPartials) > sessionEventPartialCapacity {
		t.Fatalf("partial buffer exceeded its capacity: %d", len(seenPartials))
	}
	newest := strconv.Itoa(sessionEventPartialCapacity*3 - 1)
	if len(seenPartials) == 0 || seenPartials[len(seenPartials)-1] != newest {
		t.Fatalf("newest partial not retained: %v (want trailing %q)", seenPartials, newest)
	}
	select {
	case event := <-queue.Events():
		if event.ID != "final" {
			t.Fatalf("terminal event %q, want final", event.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("terminal event was dropped")
	}
}

// TestSessionEventQueueLosslessUnderPressure drives many terminal events from
// a producer goroutine with a live consumer: every event arrives, so a slow
// consumer back-pressures the producer instead of losing events.
func TestSessionEventQueueLosslessUnderPressure(t *testing.T) {
	queue := newSessionEventQueue()
	defer queue.Close()
	const total = sessionEventLosslessCapacity * 4

	var received int64
	consumerDone := make(chan struct{})
	go func() {
		defer close(consumerDone)
		for received < total {
			select {
			case <-queue.Events():
				atomic.AddInt64(&received, 1)
			case <-time.After(5 * time.Second):
				return
			}
		}
	}()

	producerDone := make(chan struct{})
	go func() {
		defer close(producerDone)
		for i := range total {
			queue.enqueue(&coding.SessionEvent{Type: coding.SessionEventType("entry_appended"), ID: strconv.Itoa(i)})
		}
	}()

	select {
	case <-producerDone:
	case <-time.After(10 * time.Second):
		t.Fatal("producer blocked for too long")
	}
	select {
	case <-consumerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("consumer did not drain every terminal event")
	}
	if got := atomic.LoadInt64(&received); got != total {
		t.Fatalf("received %d events, want %d", got, total)
	}
}

// TestSessionEventQueueCloseUnblocksProducer asserts shutdown releases a
// producer parked on a full lossless channel instead of hanging forever.
func TestSessionEventQueueCloseUnblocksProducer(t *testing.T) {
	queue := newSessionEventQueue()
	defer queue.Close()
	for range sessionEventLosslessCapacity {
		queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageEnd})
	}
	producerExited := make(chan struct{})
	go func() {
		defer close(producerExited)
		queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageEnd}) // blocks
	}()
	select {
	case <-producerExited:
		t.Fatal("producer should be parked while the queue is full")
	case <-time.After(100 * time.Millisecond):
	}
	queue.Close()
	select {
	case <-producerExited:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not unblock the parked producer")
	}
}

// TestSessionEventQueueHoldsNoMutex encodes the stage-1 invariant: the
// producer path is lock-free (channels only), so an agent goroutine can never
// block on a UI mutex.
func TestSessionEventQueueHoldsNoMutex(t *testing.T) {
	source, err := os.ReadFile("interactivemode_eventqueue.go")
	if err != nil {
		t.Fatalf("read queue source: %v", err)
	}
	text := string(source)
	for _, forbidden := range []string{"sync.Mutex", "sync.RWMutex", ".Lock()", ".Unlock()"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("event queue must stay lock-free, found %q", forbidden)
		}
	}
}

// TestRunLoopDrainsProducedEventsAndShutsDown asserts the stage-1 contract:
// a producer enqueues N terminal events without applying anything, the loop
// drains all of them in order, and cancellation stops the loop within 2s.
func TestRunLoopDrainsProducedEventsAndShutsDown(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	// Observable sink on the loop side: every applied agent_settled event
	// bumps the counter.
	var applied atomic.Int64
	app.events.CheckShutdownRequested = func() { applied.Add(1) }

	const total = 64
	for range total {
		app.sessionEvents.enqueue(&coding.SessionEvent{Type: coding.SessionAgentSettled})
	}
	// Producers only enqueue: nothing was applied before the loop ran.
	if got := applied.Load(); got != 0 {
		t.Fatalf("producer applied %d events; it must only enqueue", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.Run(ctx)
	}()

	waitForConditionWithin(t, func() bool { return applied.Load() == total }, 6*time.Second)

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("run loop did not exit within 2s of cancellation")
	}
	if got := applied.Load(); got != total {
		t.Fatalf("applied %d events, want %d", got, total)
	}
}

// TestRunLoopConcurrentProducerKeepsDraining hammers the queue from several
// producer goroutines while a turn-like work item is active: partials coalesce,
// terminal events all land, and the loop stays responsive (no mutual blocking).
func TestRunLoopConcurrentProducerKeepsDraining(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	var terminal, partial int64
	app.events.CheckShutdownRequested = func() { atomic.AddInt64(&terminal, 1) }
	app.runner.OnPartialEventApplied = func() { atomic.AddInt64(&partial, 1) }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.Run(ctx)
	}()
	waitForConditionWithin(t, func() bool { return app.lifecycle.IsInitialized() }, 6*time.Second)

	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for range 200 {
				app.sessionEvents.enqueue(&coding.SessionEvent{Type: coding.SessionMessageUpdate})
				app.sessionEvents.enqueue(&coding.SessionEvent{Type: coding.SessionAgentSettled})
			}
		})
	}
	wg.Wait()

	waitForConditionWithin(t, func() bool { return atomic.LoadInt64(&terminal) == 600 }, 6*time.Second)

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("run loop did not exit within 2s of cancellation")
	}
	if got := atomic.LoadInt64(&terminal); got != 600 {
		t.Fatalf("applied %d terminal events, want 600", got)
	}
	if got := atomic.LoadInt64(&partial); got == 0 {
		t.Fatal("no partial event was applied")
	}
}

// TestRunLoopAppliesEventsWhileTurnRuns is the core stage-1 property: the loop
// must keep draining session events while a turn is in flight, because the
// turn runs on its own goroutine (upstream awaits the prompt and processes the
// event queue meanwhile).
func TestRunLoopAppliesEventsWhileTurnRuns(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	applied := make(chan struct{}, 8)
	app.events.CheckShutdownRequested = func() {
		select {
		case applied <- struct{}{}:
		default:
		}
	}

	promptStarted := make(chan struct{})
	releasePrompt := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releasePrompt) }) }
	defer release()
	app.runner.Prompt = func(context.Context, string, []ai.ImageContent) error {
		close(promptStarted)
		<-releasePrompt
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.Run(ctx)
	}()

	app.startup.QueueUserInput("start the turn")
	select {
	case <-promptStarted:
	case <-time.After(6 * time.Second):
		cancel()
		t.Fatal("turn never started")
	}

	// The turn is blocked; the loop must still apply a produced event.
	app.sessionEvents.enqueue(&coding.SessionEvent{Type: coding.SessionAgentSettled})
	select {
	case <-applied:
	case <-time.After(2 * time.Second):
		release()
		cancel()
		t.Fatal("event was not applied while the turn was running (loop blocked by work)")
	}

	release()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("run loop did not exit within 2s of cancellation")
	}
}

// TestDrainReadyEventsYieldsUnderContinuousRefill exercises the D143 handoff:
// a producer can keep a bounded channel ready forever, so each pre-paint drain
// must yield without discarding lossless events.
func TestDrainReadyEventsYieldsUnderContinuousRefill(t *testing.T) {
	dispatcher, _, _, _ := newEventTestDispatcher(t)
	queue := newSessionEventQueue()
	defer queue.Close()
	runner := &RunWiring{Events: dispatcher, SessionEvents: queue.Events(), PartialEvents: queue.Partials()}
	const total = 1000
	applied := 0
	dispatcher.CheckShutdownRequested = func() {
		applied++
		if applied < total {
			queue.enqueue(&coding.SessionEvent{Type: coding.SessionAgentSettled})
		}
	}
	queue.enqueue(&coding.SessionEvent{Type: coding.SessionAgentSettled})
	runner.drainReadyEvents()
	if applied == 0 || applied > 64 {
		t.Fatalf("drain applied %d events before yielding, want between 1 and 64", applied)
	}
	// Subsequent loop iterations must still deliver every lossless event.
	for rounds := 0; applied < total; rounds++ {
		if rounds >= total {
			t.Fatalf("drain made no progress after %d rounds (applied %d of %d)", rounds, applied, total)
		}
		runner.drainReadyEvents()
	}
	if applied != total {
		t.Fatalf("applied %d events, want %d", applied, total)
	}
}

// TestDrainReadyEventsDoesNotStarvePartials keeps both channels ready and
// checks that streaming updates receive service before lossless traffic ends.
func TestDrainReadyEventsDoesNotStarvePartials(t *testing.T) {
	dispatcher, _, _, _ := newEventTestDispatcher(t)
	queue := newSessionEventQueue()
	defer queue.Close()
	runner := &RunWiring{Events: dispatcher, SessionEvents: queue.Events(), PartialEvents: queue.Partials()}
	lossless, partial := 0, 0
	dispatcher.CheckShutdownRequested = func() {
		lossless++
		if lossless < 1000 {
			queue.enqueue(&coding.SessionEvent{Type: coding.SessionAgentSettled})
		}
	}
	runner.OnPartialEventApplied = func() {
		partial++
		if partial < 1000 {
			queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageUpdate})
		}
	}
	queue.enqueue(&coding.SessionEvent{Type: coding.SessionAgentSettled})
	queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageUpdate})
	runner.drainReadyEvents()
	if lossless == 0 || partial == 0 {
		t.Fatalf("drain starved a ready channel: lossless=%d partial=%d", lossless, partial)
	}
}

// TestDrainReadyEventsRendersOncePerBurst asserts the stage-2 coalescing
// contract at the loop level: N queued events drain into a single paint.
func TestDrainReadyEventsRendersOncePerBurst(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	var applied atomic.Int64
	app.events.CheckShutdownRequested = func() { applied.Add(1) }

	wiring := app.runner
	const burst = 32
	for range burst {
		app.sessionEvents.enqueue(&coding.SessionEvent{Type: coding.SessionAgentSettled})
	}
	for range burst {
		app.sessionEvents.enqueue(&coding.SessionEvent{Type: coding.SessionMessageUpdate})
	}

	// One drain applies the whole burst; one paint follows.
	before := app.ui.RenderCount()
	wiring.drainReadyEvents()
	wiring.renderUI()

	if got := applied.Load(); got != burst {
		t.Fatalf("applied %d terminal events, want %d", got, burst)
	}
	if got := app.ui.RenderCount() - before; got != 1 {
		t.Fatalf("renders for one burst = %d, want 1", got)
	}
}

// TestRenderTicksThrottlePaintRate asserts that a sustained stream of render
// requests (what streaming deltas produce) does not paint back-to-back: the
// loop coalesces them to at most one paint per frame interval.
func TestRenderTicksThrottlePaintRate(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	stop := startLoopApp(t, app)
	defer stop()

	before := app.ui.RenderCount()
	const requests = 200
	start := time.Now()
	for range requests {
		app.ui.RequestRender(false)
		time.Sleep(time.Millisecond)
	}
	elapsed := time.Since(start)

	paints := app.ui.RenderCount() - before
	// Without the throttle the loop paints for (nearly) every request.
	limit := int64(elapsed/minInteractiveFrameInterval) + 8
	if paints > limit {
		t.Fatalf("painted %d times over %v, want at most %d", paints, elapsed, limit)
	}
	if paints == 0 {
		t.Fatal("the loop never painted")
	}
}

// TestLoopBeatAdvances is the watchdog gap: the loop beats once per iteration
// while it runs, so a watchdog can detect a stalled loop. The counter freezes
// once Run returns, which is what the watchdog reads after cancellation.
func TestLoopBeatAdvances(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.Run(ctx)
	}()
	waitForConditionWithin(t, func() bool { return app.lifecycle.IsInitialized() }, 6*time.Second)

	// Events wake the loop and advance the beat. Enqueue one at a time and wait
	// for the beat it produces: an input/resize iteration calls
	// drainReadyEvents, which consumes every ready lossless event, so a
	// synchronous burst of five can legitimately reach the loop as fewer than
	// five beats. Waiting per event still catches a loop that stops iterating,
	// and a bare timeout cannot tell a stall from a slow phase, so on timeout we
	// dump every goroutine stack the way the stall log does.
	for i := range 5 {
		before := app.loopBeats()
		app.sessionEvents.enqueue(&coding.SessionEvent{Type: coding.SessionAgentSettled})
		deadline := time.Now().Add(6 * time.Second)
		for app.loopBeats() == before {
			select {
			case <-done:
				t.Fatalf("the run loop exited at beat %d (event %d)", before, i)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("the loop stopped beating at beat %d (event %d):\n%s", before, i, goroutineStacks())
			}
			time.Sleep(2 * time.Millisecond)
		}
	}

	// Run returns only after the loop goroutine did, so nothing can beat again
	// from here and a wait would prove nothing.
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop did not exit within 2s of cancellation")
	}
}

// TestProducerSendUnblocksOnContextCancel asserts the ctx.Done() arm: a
// producer parked on a full queue is released by cancelling the run context,
// without Close.
func TestProducerSendUnblocksOnContextCancel(t *testing.T) {
	queue := newSessionEventQueue()
	defer queue.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	queue.SetContext(ctx)
	for range sessionEventLosslessCapacity {
		queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageEnd})
	}
	producerExited := make(chan struct{})
	go func() {
		defer close(producerExited)
		queue.enqueue(&coding.SessionEvent{Type: coding.SessionMessageEnd})
	}()
	select {
	case <-producerExited:
		t.Fatal("producer should be parked while the queue is full")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case <-producerExited:
	case <-time.After(2 * time.Second):
		t.Fatal("context cancellation did not release the parked producer")
	}
}

// TestSubmitSendUnblocksOnContextCancel covers the submission channel.
func TestSubmitSendUnblocksOnContextCancel(t *testing.T) {
	wiring := &StartupWiring{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wiring.SetContext(ctx)
	for range inputQueueCapacity {
		wiring.QueueUserInput("queued")
	}
	producerExited := make(chan struct{})
	go func() {
		defer close(producerExited)
		wiring.QueueUserInput("blocked")
	}()
	select {
	case <-producerExited:
		t.Fatal("producer should be parked while the queue is full")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case <-producerExited:
	case <-time.After(2 * time.Second):
		t.Fatal("context cancellation did not release the parked submit")
	}
}

// goroutineStacks dumps every goroutine's stack, so a stalled-loop failure names
// the frame the loop is parked in instead of costing another CI round-trip.
func goroutineStacks() string {
	buf := make([]byte, 1<<20)
	return string(buf[:runtime.Stack(buf, true)])
}
