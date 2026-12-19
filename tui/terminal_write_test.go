package tui

import (
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Console writes run on a dedicated goroutine, so a paused terminal (Windows
// stops draining the pty while a mouse drag-selection is active) can never
// block the caller — the UI loop. Order is preserved; Stop flushes.

func TestProcessTerminalWriteDoesNotBlockOnAPausedConsole(t *testing.T) {
	terminal := NewProcessTerminal(nil, nil)
	releaseWriterAtCleanup(t, terminal)
	release := make(chan struct{})
	terminal.writeFn = func(string) { <-release }

	done := make(chan struct{})
	go func() {
		terminal.Write("frame")
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Write blocked on a paused console")
	}

	close(release)
	terminal.flushWrites()
}

// pi v1.4.0 packages/tui/src/terminal.ts setTitle writes the title verbatim;
// Pier removes controls so the title cannot terminate its OSC 0 sequence.
func TestProcessTerminalSetTitleStripsControlCharacters(t *testing.T) {
	terminal := NewProcessTerminal(nil, nil)
	releaseWriterAtCleanup(t, terminal)
	writes := make(chan string, 1)
	terminal.writeFn = func(data string) { writes <- data }
	terminal.SetTitle("safe\x1b]52;c;Zm9v\x07tail\nname")
	terminal.flushWrites()
	var got string
	select {
	case got = <-writes:
	case <-time.After(time.Second):
		t.Fatal("SetTitle wrote nothing")
	}
	if want := "\x1b]0;safe]52;c;Zm9vtailname\x07"; got != want {
		t.Fatalf("title output = %q, want %q", got, want)
	}
}

func TestProcessTerminalWritesInOrder(t *testing.T) {
	terminal := NewProcessTerminal(nil, nil)
	releaseWriterAtCleanup(t, terminal)
	var mu sync.Mutex
	var got strings.Builder
	terminal.writeFn = func(data string) {
		mu.Lock()
		got.WriteString(data)
		mu.Unlock()
	}

	var want strings.Builder
	for i := range 500 {
		chunk := strconv.Itoa(i) + ","
		want.WriteString(chunk)
		terminal.Write(chunk)
	}
	terminal.flushWrites()

	mu.Lock()
	defer mu.Unlock()
	if got.String() != want.String() {
		t.Fatalf("writes out of order or lost:\n got %q\nwant %q", got.String(), want.String())
	}
}

func TestProcessTerminalFlushWaitsForAPausedWriter(t *testing.T) {
	terminal := NewProcessTerminal(nil, nil)
	releaseWriterAtCleanup(t, terminal)
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	terminal.writeFn = func(string) {
		once.Do(func() { close(started) })
		<-release
	}

	terminal.Write("x")
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("writer did not start")
	}

	flushed := make(chan struct{})
	go func() {
		terminal.flushWrites()
		close(flushed)
	}()
	select {
	case <-flushed:
		t.Fatal("flushWrites returned while the writer was still paused")
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	select {
	case <-flushed:
	case <-time.After(2 * time.Second):
		t.Fatal("flushWrites did not return after the writer resumed")
	}
}

// A frame is a whole renderer paint. Frames must never be dropped: the screens
// are differential, so a queued frame is still needed to bring the terminal to
// the state the next diff was computed against (dropping the startup trust
// prompt was the bug). Order is preserved and durable writes interleave.

func TestProcessTerminalKeepsQueuedFrames(t *testing.T) {
	terminal := NewProcessTerminal(nil, nil)
	releaseWriterAtCleanup(t, terminal)
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var got strings.Builder
	terminal.writeFn = func(data string) {
		once.Do(func() { close(started) })
		<-release
		mu.Lock()
		got.WriteString(data)
		mu.Unlock()
	}

	terminal.Write("setup") // durable; the writer takes it and blocks
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("writer did not start")
	}

	terminal.BeginFrame()
	terminal.Write("frame-A")
	terminal.EndFrame()
	terminal.BeginFrame()
	terminal.Write("frame-B")
	terminal.EndFrame()

	close(release)
	terminal.flushWrites()

	mu.Lock()
	defer mu.Unlock()
	if got.String() != "setupframe-Aframe-B" {
		t.Fatalf("got %q, want both frames in order", got.String())
	}
}

func TestProcessTerminalFrameCoalescingKeepsDurableWrites(t *testing.T) {
	terminal := NewProcessTerminal(nil, nil)
	releaseWriterAtCleanup(t, terminal)
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var got strings.Builder
	terminal.writeFn = func(data string) {
		once.Do(func() { close(started) })
		<-release
		mu.Lock()
		got.WriteString(data)
		mu.Unlock()
	}

	terminal.Write("setup")
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("writer did not start")
	}

	terminal.BeginFrame()
	terminal.Write("frame-A")
	terminal.EndFrame()
	terminal.Write("mode") // durable write between two frames
	terminal.BeginFrame()
	terminal.Write("frame-B")
	terminal.EndFrame()

	close(release)
	terminal.flushWrites()

	mu.Lock()
	defer mu.Unlock()
	// Every write survives, in submission order.
	if got.String() != "setupframe-Amodeframe-B" {
		t.Fatalf("got %q, want setupframe-Amodeframe-B", got.String())
	}
}

// releaseWriterAtCleanup ends the terminal's writer goroutine when the test
// finishes, for tests that never start (and so never stop) the terminal.
func releaseWriterAtCleanup(t *testing.T, terminal *ProcessTerminal) {
	t.Helper()
	t.Cleanup(terminal.FinishShutdownOutput)
}

// A stopped terminal's idle writer exits instead of parking for the life of the
// process, and the first write after a restart starts a new one. Upstream
// terminal.ts writes synchronously and has no writer to stop.
func TestProcessTerminalWriterExitsOnStopAndRestartsOnWrite(t *testing.T) {
	terminal := NewProcessTerminal(nil, nil)
	releaseWriterAtCleanup(t, terminal)
	var mu sync.Mutex
	var got strings.Builder
	terminal.writeFn = func(data string) {
		mu.Lock()
		got.WriteString(data)
		mu.Unlock()
	}
	terminal.Write("before;")
	terminal.Stop()
	writerRunning := func() bool {
		terminal.writesMu.Lock()
		defer terminal.writesMu.Unlock()
		return terminal.writesStarted
	}
	deadline := time.Now().Add(2 * time.Second)
	for writerRunning() {
		if time.Now().After(deadline) {
			t.Fatal("the writer kept running after Stop")
		}
		time.Sleep(time.Millisecond)
	}

	terminal.closed.Store(false) // what Start does
	terminal.Write("after")
	terminal.flushWrites()
	mu.Lock()
	defer mu.Unlock()
	if text := got.String(); text != "before;\x1b[?2004lafter" {
		t.Fatalf("output = %q, want %q", text, "before;\x1b[?2004lafter")
	}
}

// pi v1.10.0 (23b38e60d) packages/tui/src/terminal.ts setProgress: the
// inactive branch always writes the OSC 9;4;0 clear after stopping any
// keepalive interval. Pier wrote the clear only when an interval had been
// started, dropping the explicit clear for a terminal that was not active.
func TestProcessTerminalSetProgressFalseAlwaysClears(t *testing.T) {
	terminal := NewProcessTerminal(nil, nil)
	releaseWriterAtCleanup(t, terminal)
	var output strings.Builder
	terminal.writeFn = func(data string) { output.WriteString(data) }
	terminal.SetProgress(false)
	terminal.flushWrites()
	if got := output.String(); got != terminalProgressClearSequence {
		t.Fatalf("SetProgress(false) wrote %q, want the clear sequence %q", got, terminalProgressClearSequence)
	}
}
