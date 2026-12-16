package tui

import (
	"slices"
	"testing"
	"time"
)

// The input buffer force-flushes what it holds once the deadline passes: 50 ms
// for an incomplete sequence and 10 ms for a lone ESC (that shorter deadline is
// how the Escape key itself is delivered). A terminal that writes a mouse report
// in two pieces across that deadline — the ESC first, the rest later — therefore
// hands the report's tail over with no ESC, and upstream parses it as typed text:
// `[<65;59;42M` (wheel-down at 58,41) ends up in the prompt. These tests pin the
// split and that the port still treats both halves as one mouse report (D169).

// TestSplitMouseReportAcrossTheDeadline documents the mechanism and the fix.
// Joined inside the deadline the buffer produces the whole report. If the flush
// happens first, the lone ESC goes out as the Escape key and the rest arrives as
// a plain chunk — which, without the re-join, the buffer shreds into characters
// and the prompt receives the report as text.
func TestSplitMouseReportAcrossTheDeadline(t *testing.T) {
	joined := NewStdinBuffer(StdinBufferOptions{})
	var got []string
	joined.OnData = func(sequence string) { got = append(got, sequence) }
	joined.ProcessString("\x1b")
	joined.ProcessString("[<65;59;42M")
	if len(got) != 1 || got[0] != "\x1b[<65;59;42M" {
		t.Fatalf("joined within the deadline = %q, want the whole report", got)
	}

	// A tail with no head in front of it is emitted one rune at a time: that is
	// how `[<65;59;42M` reaches the prompt.
	shredded := NewStdinBuffer(StdinBufferOptions{})
	var runes []string
	shredded.OnData = func(sequence string) { runes = append(runes, sequence) }
	shredded.ProcessString("[<65;59;42M")
	wantRunes := []string{"[", "<", "6", "5", ";", "5", "9", ";", "4", "2", "M"}
	if !slices.Equal(runes, wantRunes) {
		t.Fatalf("a bare tail produced %q, want one rune each %q", runes, wantRunes)
	}

	// After the head was force-flushed, the tail is recognised and re-joined, so
	// the report is dispatched as the mouse event it is instead of being typed.
	split := NewStdinBuffer(StdinBufferOptions{})
	var tail []string
	split.OnData = func(sequence string) { tail = append(tail, sequence) }
	split.ProcessString("\x1b")
	if flushed := split.FlushExpired(time.Now().Add(time.Second)); len(flushed) != 1 || flushed[0] != "\x1b" {
		t.Fatalf("expired flush = %q, want the lone ESC", flushed)
	}
	split.ProcessString("[<65;59;42M")
	if len(tail) != 1 || tail[0] != "\x1b[<65;59;42M" {
		t.Fatalf("after the flush the buffer produced %q, want the re-joined report", tail)
	}
}

// Regression against pi v1.0.2 src/stdin-buffer.ts (D169): after a timeout,
// numeric mouse tails must not become editor text, including coalesced wheel bursts.
func TestExpiredMouseHeadRejoinsWheelBurst(t *testing.T) {
	buffer := NewStdinBuffer(StdinBufferOptions{})
	var got []string
	buffer.OnData = func(sequence string) { got = append(got, sequence) }
	buffer.ProcessString("\x1b[<")
	deadline, ok := buffer.PendingTimeout()
	if !ok {
		t.Fatal("missing incomplete mouse deadline")
	}
	buffer.FlushExpired(deadline)
	buffer.ProcessString("64;11;24M\x1b[<65;11;24M")
	if len(got) != 2 || got[0] != "\x1b[<64;11;24M" || got[1] != "\x1b[<65;11;24M" {
		t.Fatalf("wheel burst became editor input: %q", got)
	}
}

// D169 also covers a tail that itself arrives in multiple reads after the
// expired head, rather than assuming one read contains the entire remainder.
func TestExpiredMouseTailReassemblesAcrossReads(t *testing.T) {
	buffer := NewStdinBuffer(StdinBufferOptions{})
	var got []string
	buffer.OnData = func(sequence string) { got = append(got, sequence) }
	buffer.ProcessString("\x1b[<64;")
	deadline, _ := buffer.PendingTimeout()
	buffer.FlushExpired(deadline)
	buffer.ProcessString("11;")
	buffer.ProcessString("24M")
	if len(got) != 1 || got[0] != "\x1b[<64;11;24M" {
		t.Fatalf("fragmented mouse tail became editor input: %q", got)
	}
}

// A slow render can let the deadline expire at any byte boundary in the
// report from src/stdin-buffer.ts. Reassembly must not depend on the split point.
func TestExpiredMouseReportRejoinsAtEveryBoundary(t *testing.T) {
	const report = "\x1b[<64;11;24M"
	for split := 1; split < len(report); split++ {
		buffer := NewStdinBuffer(StdinBufferOptions{})
		var got []string
		buffer.OnData = func(sequence string) { got = append(got, sequence) }
		buffer.ProcessString(report[:split])
		deadline, _ := buffer.PendingTimeout()
		buffer.FlushExpired(deadline)
		buffer.ProcessString(report[split:] + "x")
		if len(got) != 2 || got[0] != report || got[1] != "x" {
			t.Fatalf("split %d became editor input: %q", split, got)
		}
	}
}

// TestOrphanedMouseReportIsStillDispatched is the fix: the tail is dispatched as
// the mouse event it is, so the wheel still scrolls instead of being typed.
func TestOrphanedMouseReportIsStillDispatched(t *testing.T) {
	orphaned, ok := parseSgrMouseEvent("[<65;59;42M")
	if !ok {
		t.Fatal("an orphaned mouse report is not recognised as a mouse event")
	}
	prefixed, ok := parseSgrMouseEvent("\x1b[<65;59;42M")
	if !ok {
		t.Fatal("a prefixed mouse report is not recognised")
	}
	if orphaned != prefixed {
		t.Fatalf("orphaned = %+v, prefixed = %+v", orphaned, prefixed)
	}
	if orphaned.Button != 65 || orphaned.X != 58 || orphaned.Y != 41 {
		t.Fatalf("event = %+v, want wheel-down at 58,41", orphaned)
	}

	terminal := &recordingTerminal{width: 80, height: 20}
	screen := NewAltScreen(terminal, false, t.TempDir(), AltScreenOptions{})
	screen.AddChild(&scriptedComponent{lines: []string{"hello", "world"}})
	screen.Start()
	screen.RenderNow(false)
	drainRenderTicks(screen)

	screen.HandleTerminalInput("[<65;59;42M")
	if pending := len(screen.RenderTicks()); pending != 1 {
		t.Fatalf("the orphaned report requested %d paints, want 1 (a wheel scroll)", pending)
	}
}

// TestTruncatedMouseReportIsConsumed pins the other half of the split: a
// fragment — the head that lost its tail, or a tail that lost its ESC — is
// consumed rather than delivered to the prompt. isMouseSequence is the gate the
// input listener consults after parseSgrMouseEvent (altscreen.go), so this is the
// decision that keeps the fragment out of the editor.
func TestTruncatedMouseReportIsConsumed(t *testing.T) {
	terminal := &recordingTerminal{width: 80, height: 20}
	screen := NewAltScreen(terminal, false, t.TempDir(), AltScreenOptions{})

	for _, fragment := range []string{
		"\x1b[<65;59;42", // head, tail still in flight
		"\x1b[<65;59",    // head, cut mid-report
		"\x1b[<",         // head, only the marker
		"\x1b[<35;10;3m", // a complete report still is one
	} {
		if !screen.isMouseSequence(fragment) {
			t.Errorf("%q is typed into the prompt instead of being consumed", fragment)
		}
	}

	// Text that merely looks similar is not swallowed.
	for _, text := range []string{"[", "[65;59", "<65;59;42M", "hello[<65"} {
		if screen.isMouseSequence(text) {
			t.Errorf("%q was swallowed as a mouse fragment", text)
		}
	}
}

// D169: rejoin a flushed ESC only while the tail can still become a mouse
// report. Typing "[200~" after a dispatched Escape is text in upstream
// src/stdin-buffer.ts (pi v1.5.0), so it must neither duplicate the ESC into
// a CSI nor open a bracketed paste that swallows the Enter after it.
func TestExpiredEscapeHeadReleasesNonMouseTail(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chunks []string
		want   []string
	}{
		{"paste start", []string{"[", "2", "00~\r"}, []string{"[", "2", "0", "0", "~", "\r"}},
		{"arrow", []string{"[", "A"}, []string{"[", "A"}},
		{"one read", []string{"[A"}, []string{"[", "A"}},
		{"diverging field", []string{"[<", "0;x"}, []string{"[", "<", "0", ";", "x"}},
		{"bracket then pause", []string{"[", "", "a"}, []string{"[", "a"}},
	} {
		buffer := NewStdinBuffer(StdinBufferOptions{})
		var got []string
		buffer.OnData = func(sequence string) { got = append(got, sequence) }
		buffer.ProcessString("\x1b")
		deadline, _ := buffer.PendingTimeout()
		flushed := buffer.FlushExpired(deadline)
		for _, chunk := range tc.chunks {
			if chunk == "" { // the deadline passes
				deadline, _ := buffer.PendingTimeout()
				got = append(got, buffer.FlushExpired(deadline)...)
				continue
			}
			buffer.ProcessString(chunk)
		}
		if len(flushed) != 1 || flushed[0] != "\x1b" || !slices.Equal(got, tc.want) {
			t.Errorf("%s: flushed %q, then %q; want %q", tc.name, flushed, got, tc.want)
		}
	}
}
