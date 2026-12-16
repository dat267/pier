package tui

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// These tests drive the terminal-query protocol directly, with a fake writer and
// no renderer: the protocol is its own module, so the pending-query pairing, the
// listener fan-out and the `CSI ? 2031` deferral are observable headlessly.

// TestTerminalQueriesRoutesRepliesToListeners covers the reply path: an OSC 11
// reply resolves the oldest pending query and notifies the background listeners,
// a scheme report notifies the scheme listeners, both are consumed out of the
// input stream, and plain input is left alone.
func TestTerminalQueriesRoutesRepliesToListeners(t *testing.T) {
	q := &terminalQueries{}

	colors := make(chan RgbColor, 1)
	unsubscribe := q.OnBackgroundChange(func(color RgbColor) { colors <- color })

	if !q.ConsumeInput("\x1b]11;#0a0b0c\x07") {
		t.Fatal("OSC 11 reply was not consumed")
	}
	select {
	case color := <-colors:
		if color.R != 10 || color.G != 11 || color.B != 12 {
			t.Fatalf("color = %+v", color)
		}
	default:
		t.Fatal("background listener was not notified")
	}

	// A reply with no pending query is still consumed and delivered: a proactive
	// probe's reply must never reach the editor as typed input.
	if !q.ConsumeInput("\x1b]11;#ffffff\x07") {
		t.Fatal("a proactive probe's reply was not consumed")
	}
	select {
	case color := <-colors:
		if color.R != 255 || color.G != 255 || color.B != 255 {
			t.Fatalf("proactive probe color = %+v", color)
		}
	default:
		t.Fatal("a proactive probe's reply did not notify the listener")
	}

	unsubscribe()
	q.ConsumeInput("\x1b]11;#000000\x07")
	select {
	case color := <-colors:
		t.Fatalf("listener ran after unsubscribe: %+v", color)
	default:
	}

	schemes := make(chan TerminalColorScheme, 1)
	unsubscribeScheme := q.OnColorSchemeChange(func(scheme TerminalColorScheme) { schemes <- scheme })
	if !q.ConsumeInput("\x1b[?997;2n") {
		t.Fatal("color-scheme report was not consumed")
	}
	if scheme := <-schemes; scheme != TerminalColorSchemeLight {
		t.Fatalf("scheme = %q", scheme)
	}
	unsubscribeScheme()

	if q.ConsumeInput("a") {
		t.Fatal("plain input was consumed as a query reply")
	}
}

// TestTerminalQueriesBackgroundRoundTrip covers the blocking query: the reply is
// matched to the in-flight query, and a query with no reply times out.
func TestTerminalQueriesBackgroundRoundTrip(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	q := &terminalQueries{}

	results := make(chan RgbColor, 1)
	go func() {
		color, ok := q.QueryBackground(terminal, 2000)
		if ok {
			results <- color
		}
	}()
	waitForWrite(t, terminal, "\x1b]11;?")
	if !q.ConsumeInput("\x1b]11;#010203\x07") {
		t.Fatal("reply to the in-flight query was not consumed")
	}
	select {
	case color := <-results:
		if color.R != 1 || color.G != 2 || color.B != 3 {
			t.Fatalf("color = %+v", color)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight query was not resolved by its reply")
	}

	if _, ok := q.QueryBackground(terminal, 1); ok {
		t.Fatal("a query with no reply should time out")
	}
}

// TestTerminalQueriesResolveTheOldestPendingQueryFirst pins the pairing order:
// replies resolve pending queries in submission order.
func TestTerminalQueriesResolveTheOldestPendingQueryFirst(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	q := &terminalQueries{}

	first := make(chan RgbColor, 1)
	second := make(chan RgbColor, 1)
	go func() {
		if color, ok := q.QueryBackground(terminal, 2000); ok {
			first <- color
		}
	}()
	waitForWrite(t, terminal, "\x1b]11;?")
	go func() {
		if color, ok := q.QueryBackground(terminal, 2000); ok {
			second <- color
		}
	}()
	waitForWritesAfter(t, terminal, 1)

	q.ConsumeInput("\x1b]11;#0a0000\x07")
	q.ConsumeInput("\x1b]11;#0b0000\x07")
	if color := <-first; color.R != 10 {
		t.Fatalf("first resolved query got %+v, want R=10", color)
	}
	if color := <-second; color.R != 11 {
		t.Fatalf("second resolved query got %+v, want R=11", color)
	}
}

// TestTerminalQueriesColorSchemeRoundTrip covers the DSR round-trip.
func TestTerminalQueriesColorSchemeRoundTrip(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	q := &terminalQueries{}

	results := make(chan TerminalColorScheme, 1)
	go func() {
		if scheme, ok := q.QueryColorScheme(terminal, 2000); ok {
			results <- scheme
		}
	}()
	waitForWrite(t, terminal, "\x1b[?996n")
	q.ConsumeInput("\x1b[?997;1n")
	select {
	case scheme := <-results:
		if scheme != TerminalColorSchemeDark {
			t.Fatalf("scheme = %q", scheme)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("color-scheme query was not resolved by its report")
	}

	if _, ok := q.QueryColorScheme(terminal, 1); ok {
		t.Fatal("a color-scheme query with no report should time out")
	}
}

// TestTerminalQueriesNotifyDefersUntilStart covers the `CSI ? 2031` toggle: before
// the terminal is started it only flips the flag (a mode sequence written then is
// echoed into the input stream), Start replays it, a live toggle writes at once,
// and Stop disables an enabled notification.
func TestTerminalQueriesNotifyDefersUntilStart(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	q := &terminalQueries{}

	q.SetNotify(terminal, true)
	if terminal.writeCount() != 0 {
		t.Fatalf("wrote before start: %q", terminal.joinedWrites())
	}

	q.NotifyOnStart(terminal)
	if !strings.Contains(terminal.joinedWrites(), "\x1b[?2031h") {
		t.Fatalf("start did not replay the notification: %q", terminal.joinedWrites())
	}

	q.SetNotify(terminal, false)
	if !strings.Contains(terminal.joinedWrites(), "\x1b[?2031l") {
		t.Fatalf("live disable wrote nothing: %q", terminal.joinedWrites())
	}

	q.SetNotify(terminal, true)
	q.NotifyOnStop(terminal)
	joined := terminal.joinedWrites()
	if got := strings.Count(joined, "\x1b[?2031h"); got != 2 {
		t.Fatalf("2031h written %d times, want 2: %q", got, joined)
	}
	if got := strings.Count(joined, "\x1b[?2031l"); got != 2 {
		t.Fatalf("2031l written %d times, want 2: %q", got, joined)
	}

	// After Stop the toggle only flips the flag again.
	writes := terminal.writeCount()
	q.SetNotify(terminal, true)
	if terminal.writeCount() != writes {
		t.Fatalf("wrote after stop: %q", terminal.joinedWrites())
	}
}

// TestTerminalQueriesRequestBackgroundIsFireAndForget covers the proactive probe:
// it writes the query and returns without registering a pending query.
func TestTerminalQueriesRequestBackgroundIsFireAndForget(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	q := &terminalQueries{}

	q.RequestBackground(terminal)
	if !strings.Contains(terminal.joinedWrites(), "\x1b]11;?\x07") {
		t.Fatalf("probe wrote %q", terminal.joinedWrites())
	}
	if len(q.pendingOSC11Queries) != 0 {
		t.Fatalf("probe registered %d pending queries", len(q.pendingOSC11Queries))
	}

	// A stopped terminal is not probed.
	q.NotifyOnStop(terminal)
	writes := terminal.writeCount()
	q.RequestBackground(terminal)
	if terminal.writeCount() != writes {
		t.Fatalf("probed a stopped terminal: %q", terminal.joinedWrites())
	}
}

// TestTerminalQueriesNilWriterRegistersNoWaiter pins the pairing rule: a query
// with no writer has no reply to wait for, and the pending list pairs replies
// with waiters in order, so a phantom waiter would take the next real OSC 11
// reply (upstream creates the query together with the write, tui.ts
// queryTerminalColors).
func TestTerminalQueriesNilWriterRegistersNoWaiter(t *testing.T) {
	q := &terminalQueries{}
	if _, ok := q.QueryBackground(nil, 1); ok {
		t.Fatal("a query with no writer resolved")
	}
	if q.pendingOSC11Replies != 0 || len(q.pendingOSC11Queries) != 0 {
		t.Fatalf("nil writer left %d replies and %d waiters", q.pendingOSC11Replies, len(q.pendingOSC11Queries))
	}

	terminal := &fakeTerminal{width: 80, height: 24}
	results := make(chan RgbColor, 1)
	go func() {
		if color, ok := q.QueryBackground(terminal, 2000); ok {
			results <- color
		}
	}()
	waitForWrite(t, terminal, "\x1b]11;?")
	if !q.ConsumeInput("\x1b]11;#0d0e0f\x07") {
		t.Fatal("reply was not consumed")
	}
	select {
	case color := <-results:
		if color.R != 13 || color.G != 14 || color.B != 15 {
			t.Fatalf("color = %+v", color)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the reply went to a phantom waiter")
	}
}

type timeoutQueryWriter struct{}

func (timeoutQueryWriter) Write(string) {}

// pi v1.4.0 tui.ts uses setTimeout for terminal-query deadlines, which clamps
// delays above 2^31-1 to 1ms.
func TestTerminalQueryTimeoutUsesJavaScriptTimerClamp(t *testing.T) {
	q := &terminalQueries{}
	result := make(chan bool, 1)
	go func() {
		_, ok := q.QueryBackground(timeoutQueryWriter{}, 1<<31)
		result <- ok
	}()
	select {
	case ok := <-result:
		if ok {
			t.Fatal("query succeeded without a terminal response")
		}
	case <-time.After(500 * time.Millisecond):
		q.ConsumeInput("\x1b]11;#000000\x07")
		select {
		case <-result:
		case <-time.After(time.Second):
			t.Fatal("query remained blocked after receiving a cleanup response")
		}
		t.Fatal("oversized terminal-query timeout did not use the JavaScript timer range")
	}
}

// pi v1.4.0 (4a080252), tui.ts queryTerminalColors settles timer/reply on
// the JS loop. Go's retained blocking OSC11 helper also waits off-loop, so
// its timeout and owner-loop reply must synchronize settlement bookkeeping.
func TestBackgroundQueryTimeoutReplyRace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for range 20 {
			renderer := NewRenderer(&fakeTerminal{width: 80, height: 24})
			queryDone := make(chan struct{})
			replyDone := make(chan struct{})
			go func() {
				defer close(queryDone)
				color, ok := renderer.QueryTerminalBackgroundColor(1)
				if ok && color != (RgbColor{R: 10, G: 11, B: 12}) {
					t.Errorf("unexpected background: %+v", color)
				}
			}()
			synctest.Wait() // The query is waiting on its 1ms deadline.
			go func() {
				defer close(replyDone)
				time.Sleep(time.Millisecond)
				renderer.HandleTerminalInput("\x1b]11;#0a0b0c\x07")
			}()
			<-queryDone
			<-replyDone
		}
	})
}

// D669: a timed-out background query leaves the queue, so the next query is not
// settled by a stale waiter's reply.
// The reference has no blocking query; this is pier's own helper (D307), and it
// must still pair replies with the query that asked for them. A waiter whose
// timeout expired is dead: keeping it in the queue handed the next query's reply
// to it, so that query returned ok=false and left a waiter behind in turn, which
// offset every later query by one.
func TestTimedOutBackgroundQueryLeavesTheQueue(t *testing.T) {
	terminal := &fakeTerminal{width: 80, height: 24}
	q := &terminalQueries{}

	// The first query times out with no reply at all.
	if _, ok := q.QueryBackground(terminal, 1); ok {
		t.Fatal("a query with no reply should time out")
	}
	q.colorMu.Lock()
	stale := len(q.pendingOSC11Queries)
	q.colorMu.Unlock()
	if stale != 0 {
		t.Fatalf("a timed-out query left %d waiter(s) in the queue", stale)
	}

	// The next query must be settled by the reply that follows it, not by the
	// stale waiter.
	go func() {
		time.Sleep(2 * time.Millisecond)
		q.ConsumeInput("\x1b]11;rgb:ffff/ffff/ffff\x07")
	}()
	color, ok := q.QueryBackground(terminal, 2000)
	if !ok {
		t.Fatal("the second query was not settled by its own reply")
	}
	if color.R != 255 || color.G != 255 || color.B != 255 {
		t.Fatalf("color = %+v, want 255,255,255", color)
	}
	q.colorMu.Lock()
	leftover := len(q.pendingOSC11Queries)
	q.colorMu.Unlock()
	if leftover != 0 {
		t.Fatalf("%d waiter(s) left after both queries completed", leftover)
	}
}

// pi v1.10.0 23b38e60d packages/tui/src/tui.ts queryTerminalColors clears its
// timeout when all replies complete, so a query resolves exactly once: either
// the completed replies return, or the timeout returns partial and later replies
// go to onLateReply. A timer firing as the replies complete must not both return
// the completed result and install onLateReply for a subsequent DA1.
func TestTerminalColorQueryTimeoutAndCompletionSettleOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for iteration := range 100 {
			q := &terminalQueries{}
			wait, ok := q.BeginTerminalColors(nil)
			if !ok {
				t.Fatal("BeginTerminalColors returned false")
			}
			lateCalls := 0
			result := make(chan TerminalColors, 1)
			go func() {
				result <- wait(1, func(TerminalColors) { lateCalls++ })
			}()
			synctest.Wait()
			repliesDone := make(chan struct{})
			go func() {
				defer close(repliesDone)
				time.Sleep(time.Millisecond)
				q.ConsumeInput("\x1b]10;#ffffff\x07")
				q.ConsumeInput("\x1b]11;#000000\x07")
				for index := range 16 {
					q.ConsumeInput(fmt.Sprintf("\x1b]4;%d;#000000\x07", index))
				}
			}()
			got := <-result
			<-repliesDone
			complete := got.Foreground != nil && got.Background != nil && len(got.Palette) == 16
			if complete && lateCalls != 0 {
				t.Fatalf("iteration %d: completed result also invoked onLateReply %d time(s)", iteration, lateCalls)
			}
			if !complete && lateCalls != 1 {
				t.Fatalf("iteration %d: timed-out result had %d late replie(s), want 1", iteration, lateCalls)
			}
			q.ConsumeInput("\x1b[?62;22c")
			if complete && lateCalls != 0 {
				t.Fatalf("iteration %d: DA1 invoked onLateReply after completed result", iteration)
			}
			if !complete && lateCalls != 1 {
				t.Fatalf("iteration %d: DA1 changed late replies to %d, want 1", iteration, lateCalls)
			}
		}
	})
}
