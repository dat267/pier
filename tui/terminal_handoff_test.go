package tui

import (
	"os"
	"sync"
	"testing"
	"time"
)

// D50: a stopped terminal's stdin read cannot be interrupted, so it stays in
// Read until input arrives. A screen that hands the terminal to another
// ProcessTerminal on the same input (the startup trust prompt or the --resume
// picker, then the app) must not leave that read competing with the next
// terminal's reader. Reproduction: after the project-trust prompt, the app's
// terminal-color replies were the first input, the startup screen's leftover
// reader won the read and discarded it, and the system theme never received
// the terminal colors. Node has one process.stdin stream whose data events go to
// whichever listener is attached (pi v1.5.0 f9a26365, packages/tui/src/
// terminal.ts start/stop), so the reply reaches the app there.
func TestStdinHandoffBetweenTerminalsDeliversToTheStartedOne(t *testing.T) {
	for attempt := range 20 {
		inR, inW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		outR, outW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			buf := make([]byte, 4096)
			for {
				if _, err := outR.Read(buf); err != nil {
					return
				}
			}
		}()

		first := NewProcessTerminal(inR, outW)
		first.EnableRawInput()
		gotFirst := make(chan string, 4)
		first.Start(func(data string) { gotFirst <- data }, nil)
		// Let the first reader block in Read, as it does behind a prompt.
		time.Sleep(5 * time.Millisecond)
		first.Stop()

		second := NewProcessTerminal(inR, outW)
		second.EnableRawInput()
		gotSecond := make(chan string, 4)
		second.Start(func(data string) { gotSecond <- data }, nil)

		if _, err := inW.Write([]byte("reply")); err != nil {
			t.Fatal(err)
		}
		select {
		case data := <-gotSecond:
			if data != "reply" {
				t.Fatalf("attempt %d: second terminal got %q", attempt, data)
			}
		case data := <-gotFirst:
			t.Fatalf("attempt %d: the stopped terminal received %q", attempt, data)
		case <-time.After(2 * time.Second):
			t.Fatalf("attempt %d: the started terminal never received the input", attempt)
		}
		second.Stop()
		inW.Close()
		inR.Close()
		outW.Close()
		outR.Close()
	}
}

// TestFilterInputSequenceForwardsAReassembledSplit pins D775. When a fragment
// completes a buffered keyboard-protocol reply, core/terminal.ts:349-355 returns
// `{ parsed, sequence: bufferedSequence }` — the whole reassembled reply — and the
// caller forwards `negotiation?.sequence ?? sequence` (terminal.ts:270). The port
// returned only the parsed value, so the buffered head was dropped and the bare tail
// was dispatched as input: a split `\u001b[?1` + `;2c` delivered `;2c`.
func TestFilterInputSequenceForwardsAReassembledSplit(t *testing.T) {
	// No query is outstanding, so handleKeyboardProtocolNegotiationSequence declines
	// the reply and the reassembled text is forwarded as input.
	reply := &ProcessTerminal{keyboardProtocolNegotiationBuffer: "\x1b[?1"}
	got := reply.filterInputSequence(nil, ";2c")
	if len(got) != 1 || got[0] != "\x1b[?1;2c" {
		t.Fatalf("split negotiation reply dispatched %q, want the reassembled %q", got, "\x1b[?1;2c")
	}

	// A kitty-flags reply is consumed, so nothing is forwarded and the buffer clears.
	consumed := &ProcessTerminal{keyboardProtocolNegotiationBuffer: "\x1b[?7"}
	if got := consumed.filterInputSequence(nil, "u"); len(got) != 0 {
		t.Fatalf("a handled kitty reply dispatched %q", got)
	}
	if consumed.keyboardProtocolNegotiationBuffer != "" {
		t.Fatalf("buffer = %q, want it cleared", consumed.keyboardProtocolNegotiationBuffer)
	}

	// A head that does not join into a reply is flushed as its own input, then the
	// fragment is forwarded separately (terminal.ts:361, then :270 with no sequence).
	split := &ProcessTerminal{keyboardProtocolNegotiationBuffer: "\x1b["}
	if got := split.filterInputSequence(nil, "A"); len(got) != 2 || got[0] != "\x1b[" || got[1] != "A" {
		t.Fatalf("flushed head dispatched %q, want the head then the fragment", got)
	}
}

// pi v1.10.0 (23b38e60d) packages/tui/src/terminal.ts
// readKeyboardProtocolNegotiationSequence flushes a stale buffered prefix to
// the input handler when the next sequence does not extend it, then buffers
// that sequence when it is itself a prefix. The port returned the flushed
// fragment alongside the pending result, and both callers dropped it on the
// pending path.
func TestPrefixAfterStaleFragmentFlushesOldFragment(t *testing.T) {
	raw := &ProcessTerminal{keyboardProtocolNegotiationBuffer: "\x1b[?"}
	got := raw.filterInputSequence(nil, "\x1b[")
	if len(got) != 1 || got[0] != "\x1b[?" {
		t.Fatalf("raw filter dispatched %q, want the flushed fragment %q", got, "\x1b[?")
	}
	if raw.keyboardProtocolNegotiationBuffer != "\x1b[" || raw.negotiationDeadline.IsZero() {
		t.Fatalf("raw state buffer=%q deadline=%v, want new prefix buffered", raw.keyboardProtocolNegotiationBuffer, raw.negotiationDeadline)
	}

	terminal := &ProcessTerminal{}
	var delivered []string
	terminal.setInputHandler(func(data string) { delivered = append(delivered, data) })
	terminal.setupLegacyStdinBuffer()
	onData := terminal.stdinBuffer.OnData
	onData("\x1b[?")
	onData("\x1b[")
	if len(delivered) != 1 || delivered[0] != "\x1b[?" {
		t.Fatalf("legacy callback delivered %q, want the flushed fragment %q", delivered, "\x1b[?")
	}
	if terminal.keyboardProtocolNegotiationBuffer != "\x1b[" || terminal.negotiationDeadline.IsZero() {
		t.Fatalf("legacy state buffer=%q deadline=%v, want new prefix buffered", terminal.keyboardProtocolNegotiationBuffer, terminal.negotiationDeadline)
	}
}

// pi v1.10.0 23b38e60d packages/tui/src/terminal.ts setupStdinBuffer:
// readKeyboardProtocolNegotiationSequence flushes a stray buffered negotiation
// fragment to the input handler as soon as a later sequence fails to extend it
// (terminal.ts:361), before the new sequence is parsed and possibly handled.
// The legacy stdin callback dropped that flushed fragment when the new sequence
// was a handled DA reply.
func TestLegacyInputForwardsFlushedFragmentBeforeHandledNegotiation(t *testing.T) {
	terminal := &ProcessTerminal{}
	terminal.modifyOtherKeysActive.Store(true) // avoid protocol writes in this seam
	var delivered []string
	terminal.setInputHandler(func(data string) { delivered = append(delivered, data) })
	terminal.setupLegacyStdinBuffer()
	onData := terminal.stdinBuffer.OnData

	onData("\x1b[?1") // buffered as a negotiation prefix
	terminal.pendingKeyboardProtocolDeviceAttributes = 1
	onData("\x1b[?1;2c") // a handled DA reply; the buffered head must be flushed first

	if len(delivered) != 1 || delivered[0] != "\x1b[?1" {
		t.Fatalf("delivered = %q, want the flushed fragment %q", delivered, "\x1b[?1")
	}
}

// pi v1.10.0 (23b38e60d) packages/tui/src/terminal.ts setupStdinBuffer:
// the legacy callback forwards `negotiation?.sequence ?? sequence`, so a
// reassembled negotiation reply that is not handled is delivered whole. Pier's
// raw filter used the reassembled sequence (D775), but the legacy callback
// still delivered only the new tail fragment.
func TestLegacyInputForwardsReassembledUnhandledReply(t *testing.T) {
	terminal := &ProcessTerminal{}
	var delivered []string
	terminal.setInputHandler(func(data string) { delivered = append(delivered, data) })
	terminal.setupLegacyStdinBuffer()
	onData := terminal.stdinBuffer.OnData

	onData("\x1b[?1")
	onData(";2c") // reassembles a DA reply with no query outstanding, so it is forwarded

	if len(delivered) != 1 || delivered[0] != "\x1b[?1;2c" {
		t.Fatalf("delivered = %q, want the reassembled reply %q", delivered, "\x1b[?1;2c")
	}
}

// pi v1.10.0 23b38e60d packages/tui/src/terminal.ts drainInput and stop both
// clear the keyboard-protocol negotiation buffer and its flush timer at entry
// (terminal.ts:444, 491). The Go terminal left both behind, so a stale fragment
// could still be flushed after drain/stop.
func TestDrainAndStopClearNegotiationBuffer(t *testing.T) {
	drained := &ProcessTerminal{
		keyboardProtocolNegotiationBuffer: "\x1b[?",
		negotiationDeadline:               time.Now().Add(time.Hour),
	}
	drained.DrainInput(1, 1)
	if drained.keyboardProtocolNegotiationBuffer != "" || !drained.negotiationDeadline.IsZero() {
		t.Fatalf("after DrainInput buffer = %q deadline = %v, want cleared", drained.keyboardProtocolNegotiationBuffer, drained.negotiationDeadline)
	}

	stopped := &ProcessTerminal{
		keyboardProtocolNegotiationBuffer: "\x1b[?",
		negotiationDeadline:               time.Now().Add(time.Hour),
		reader:                            &stdinReader{},
		writeFn:                           func(string) {},
	}
	stopped.writesCond = sync.NewCond(&stopped.writesMu)
	stopped.Stop()
	if stopped.keyboardProtocolNegotiationBuffer != "" || !stopped.negotiationDeadline.IsZero() {
		t.Fatalf("after Stop buffer = %q deadline = %v, want cleared", stopped.keyboardProtocolNegotiationBuffer, stopped.negotiationDeadline)
	}
}
