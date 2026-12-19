package ai

import (
	"context"
	"math"
	"slices"
	"sync"
	"time"
)

// abortableStopReason reports the stop reason for a failed request: a done
// context is a cancellation, anything else an error.
func abortableStopReason(ctx context.Context) StopReason {
	if ctxErr(ctx) != nil {
		return StopAborted
	}
	return StopError
}

// EventStream is a port of upstream's utils/event-stream.ts EventStream<T, R>:
// a generic event stream with buffered FIFO delivery, waiting-consumer
// registration order, a terminal event that fixes the final result, and
// end() with an explicit result.
//
// Semantics preserved from upstream (each covered by a test):
//   - push after completion is ignored; the completing event itself IS
//     delivered to consumers;
//   - buffered events drain in order before blocking waits;
//   - events arriving while consumers drain are interleaved in order;
//   - multiple waiting consumers each receive one event, in registration
//     order (events are distributed, not broadcast);
//   - end(result) drains buffered events, resolves the explicit result, and
//     wakes every waiting consumer;
//   - end() without a result wakes waiting consumers and keeps any result
//     already fixed by a terminal event.
type EventStream[T any, R any] struct {
	mu              sync.Mutex
	queue           []T
	waiting         []chan iteratorResult[T]
	done            bool // rejects new pushes before extracting a terminal result
	exhausted       bool // terminal event is available, or End explicitly closed delivery
	terminalClaimed bool // only one evaluated push may claim completion

	resultOnce sync.Once
	resultCh   chan struct{}
	hasResult  bool
	result     R

	isComplete    func(T) bool
	extractResult func(T) R
}

// iteratorResult mirrors upstream's IteratorResult<T>: a value or done.
type iteratorResult[T any] struct {
	value T
	done  bool
}

// NewEventStream builds a stream with the given terminal-event predicate and
// result extractor (upstream's isComplete/extractResult constructor args).
func NewEventStream[T any, R any](isComplete func(T) bool, extractResult func(T) R) *EventStream[T, R] {
	return &EventStream[T, R]{
		resultCh:      make(chan struct{}),
		isComplete:    isComplete,
		extractResult: extractResult,
	}
}

func (s *EventStream[T, R]) resolveResult(r R) {
	s.resultOnce.Do(func() {
		s.result = r
		s.hasResult = true
		close(s.resultCh)
	})
}

// isDone reports whether the stream has completed, under the lock.
func (s *EventStream[T, R]) isDone() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done
}

// Push delivers an event. After completion, pushes are ignored.
func (s *EventStream[T, R]) Push(event T) {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	// These are caller-supplied callbacks. Upstream permits reentrant push/end;
	// never hold the state lock while invoking them. Admission was checked
	// above, so an end from the callback does not discard this event.
	complete := s.isComplete != nil && s.isComplete(event)
	s.mu.Lock()
	if s.terminalClaimed {
		s.mu.Unlock()
		return
	}
	if complete {
		s.terminalClaimed = true
		s.done = true
	}
	var result R
	if complete {
		s.mu.Unlock()
		result = s.extractResult(event)
		s.mu.Lock()
	}
	defer s.mu.Unlock()
	if complete {
		s.resolveResult(result)
		s.exhausted = true
	}
	// Deliver to a waiting consumer or queue it.
	if len(s.waiting) > 0 {
		ch := s.waiting[0]
		s.waiting = s.waiting[1:]
		ch <- iteratorResult[T]{value: event}
		return
	}
	s.queue = append(s.queue, event)
}

// End marks the stream complete. A non-nil result resolves the final result
// (unless a terminal event already did). Buffered events remain drainable;
// waiting consumers are woken with done (upstream's
// `{ value: undefined, done: true }`).
func (s *EventStream[T, R]) End(result *R) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done = true
	s.exhausted = true
	if result != nil {
		s.resolveResult(*result)
	}
	for _, ch := range s.waiting {
		ch <- iteratorResult[T]{done: true}
	}
	s.waiting = nil
}

// Next returns the next event. The second return is false when the stream is
// exhausted (upstream's `{ done: true }`).
func (s *EventStream[T, R]) Next(ctx context.Context) (T, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		s.mu.Lock()
		if len(s.queue) > 0 {
			ev := s.queue[0]
			s.queue = s.queue[1:]
			s.mu.Unlock()
			return ev, true
		}
		if s.exhausted {
			s.mu.Unlock()
			var zero T
			return zero, false
		}
		ch := make(chan iteratorResult[T], 1)
		s.waiting = append(s.waiting, ch)
		s.mu.Unlock()

		select {
		case res := <-ch:
			if res.done {
				var zero T
				return zero, false
			}
			return res.value, true
		case <-ctx.Done():
			s.mu.Lock()
			removed := false
			for i, w := range s.waiting {
				if w == ch {
					s.waiting = append(s.waiting[:i], s.waiting[i+1:]...)
					removed = true
					break
				}
			}
			s.mu.Unlock()
			if !removed {
				// Push or End already answered this waiter: return that event
				// instead of dropping it, as nextWithin does.
				res := <-ch
				return res.value, !res.done
			}
			var zero T
			return zero, false
		}
	}
}

// nextWithin is Next that gives up after d: timedOut reports that no event
// arrived in time. An event pushed while the wait is abandoned is returned,
// never lost.
func (s *EventStream[T, R]) nextWithin(ctx context.Context, d time.Duration) (event T, ok, timedOut bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	if len(s.queue) > 0 {
		event = s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		return event, true, false
	}
	if s.exhausted {
		s.mu.Unlock()
		return event, false, false
	}
	ch := make(chan iteratorResult[T], 1)
	s.waiting = append(s.waiting, ch)
	s.mu.Unlock()

	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res.value, !res.done, false
	case <-timer.C:
		timedOut = true
	case <-ctx.Done():
	}
	s.mu.Lock()
	removed := false
	for i, w := range s.waiting {
		if w == ch {
			s.waiting = append(s.waiting[:i], s.waiting[i+1:]...)
			removed = true
			break
		}
	}
	s.mu.Unlock()
	if !removed {
		// Push or End already answered this waiter.
		res := <-ch
		return res.value, !res.done, false
	}
	return event, false, timedOut
}

// Result resolves the stream's final result, blocking until a terminal event
// or End fixes it.
func (s *EventStream[T, R]) Result(ctx context.Context) (R, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	has := s.hasResult
	s.mu.Unlock()
	if has {
		return s.result, nil
	}
	select {
	case <-s.resultCh:
		return s.result, nil
	case <-ctx.Done():
		var zero R
		return zero, ctx.Err()
	}
}

// Events returns all remaining events as a slice (drains the stream).
func (s *EventStream[T, R]) Events(ctx context.Context) []T {
	var out []T
	for {
		ev, ok := s.Next(ctx)
		if !ok {
			return out
		}
		out = append(out, ev)
	}
}

// AssistantMessageEventStream is the uniform stream contract of an API
// implementation: it terminates with done (message) or error (error message).
type AssistantMessageEventStream struct {
	*EventStream[AssistantMessageEvent, *AssistantMessage]
	// startedAt is the wall clock when the stream was created, compared against a message's
	// timestamp to tell a response this stream saw start from one it only forwards.
	startedAt int64
	// startedAtMonotonic is the same instant, for the elapsed measurement.
	startedAtMonotonic time.Time
	// pendingArguments is the last delivered toolcall_delta whose preview was
	// throttled; NextSnapshot's consumer owns it.
	pendingArguments *AssistantMessageEvent
}

// NewAssistantMessageEventStream builds a stream whose result is the final
// AssistantMessage extracted from the terminal done/error event.
func NewAssistantMessageEventStream() *AssistantMessageEventStream {
	return &AssistantMessageEventStream{
		startedAt:          time.Now().UnixMilli(),
		startedAtMonotonic: time.Now(),
		EventStream: NewEventStream(
			IsTerminalEvent,
			func(event AssistantMessageEvent) *AssistantMessage {
				switch event.Type {
				case EventDone:
					return event.Message
				case EventError:
					return event.Error
				}
				return nil
			},
		),
	}
}

// Push forwards an event, timing a response's final message (upstream
// AssistantMessageEventStream.push).
func (s *AssistantMessageEventStream) Push(event AssistantMessageEvent) {
	if event.Partial != nil && event.partialSnapshot == nil {
		// D285: providers replace value blocks as they accumulate deltas.
		// Capture the message fields and block slots before returning to that
		// producer; copying them later on the consumer goroutine would race.
		// Immutable text/JSON payloads stay shared, avoiding a full-prefix copy.
		snapshot := *event.Partial
		snapshot.Content = slices.Clone(event.Partial.Content)
		snapshot.Diagnostics = slices.Clone(event.Partial.Diagnostics)
		event.partialSnapshot = &snapshot
	}
	switch event.Type {
	case EventDone:
		s.timeMessage(event.Message)
	case EventError:
		s.timeMessage(event.Error)
	}
	s.EventStream.Push(event)
}

// NextSnapshot returns an event whose Partial is the response at Push time,
// safe to retain across further provider updates. The existing Next method
// keeps upstream's shared live Partial helper; concurrent consumers such as
// the agent use this owned handoff instead. Producers must publish via Push.
//
// D353: when the last toolcall_delta carried a preview the frame gate held
// back and no event follows within a frame, NextSnapshot renders the current
// preview and returns it as a toolcall_delta with an empty delta, so a stream
// that pauses mid-call still shows every argument byte received. It has one
// consumer, which owns the pending refresh.
func (s *AssistantMessageEventStream) NextSnapshot(ctx context.Context) (AssistantMessageEvent, bool) {
	if pending := s.pendingArguments; pending != nil {
		s.pendingArguments = nil
		event, ok, timedOut := s.nextWithin(ctx, time.Duration(sjFrameNanos))
		if !timedOut {
			return s.ownSnapshot(event), ok
		}
		if refreshed, ok := refreshedToolCallDelta(pending); ok {
			return refreshed, true
		}
	}
	event, ok := s.EventStream.Next(ctx)
	return s.ownSnapshot(event), ok
}

// ownSnapshot swaps in the Push-time partial and remembers a throttled
// toolcall_delta for NextSnapshot's pause refresh.
func (s *AssistantMessageEventStream) ownSnapshot(event AssistantMessageEvent) AssistantMessageEvent {
	if event.partialSnapshot != nil {
		event.Partial = event.partialSnapshot
		event.partialSnapshot = nil
	}
	if event.argumentsRefresh != nil && event.Type == EventToolcallDelta && event.Partial != nil {
		pending := event
		s.pendingArguments = &pending
	}
	event.argumentsRefresh = nil
	return event
}

// refreshedToolCallDelta builds the pause refresh of a delivered event: a
// copy of its partial whose tool call shows the current preview.
func refreshedToolCallDelta(event *AssistantMessageEvent) (AssistantMessageEvent, bool) {
	index := event.ContentIndex
	if index < 0 || index >= len(event.Partial.Content) {
		return AssistantMessageEvent{}, false
	}
	var call ToolCall
	pointer := false
	switch typed := event.Partial.Content[index].(type) {
	case ToolCall:
		call = typed
	case *ToolCall:
		if typed == nil {
			return AssistantMessageEvent{}, false
		}
		call = *typed
		pointer = true
	default:
		return AssistantMessageEvent{}, false
	}
	refresh := event.argumentsRefresh
	if refresh == nil {
		return AssistantMessageEvent{}, false
	}
	arguments, ok := refresh.preview()
	if !ok {
		return AssistantMessageEvent{}, false
	}
	partial := *event.Partial
	partial.Content = slices.Clone(event.Partial.Content)
	call.Arguments = arguments
	if pointer {
		copied := call
		partial.Content[index] = &copied
	} else {
		partial.Content[index] = call
	}
	return AssistantMessageEvent{Type: EventToolcallDelta, ContentIndex: index, Partial: &partial}, true
}

// End settles the stream, timing a result passed directly to it (upstream
// AssistantMessageEventStream.end). The result pointer matches the embedded stream's
// signature so callers stay unchanged.
func (s *AssistantMessageEventStream) End(result **AssistantMessage) {
	if result != nil && *result != nil {
		s.timeMessage(*result)
	}
	s.EventStream.End(result)
}

// roundDurationMS reproduces upstream's Math.max(0, Math.round(elapsed
// milliseconds)): the duration is persisted with the message, and a wall clock
// that steps backwards must not write a negative one.
func roundDurationMS(elapsed time.Duration) int64 {
	return max(int64(math.Round(float64(elapsed)/float64(time.Millisecond))), 0)
}

// timeMessage stamps durationMs with the monotonic time since the stream was created. A
// message that already carries one is left alone, as is one whose timestamp predates the
// stream: a stream that only forwards a response, such as a deferred result fetched later,
// must not time it (upstream #10549).
func (s *AssistantMessageEventStream) timeMessage(message *AssistantMessage) {
	if message == nil || s.isDone() || message.DurationMs != nil {
		return
	}
	if message.Timestamp < s.startedAt {
		return
	}
	duration := roundDurationMS(time.Since(s.startedAtMonotonic))
	message.DurationMs = &duration
}
