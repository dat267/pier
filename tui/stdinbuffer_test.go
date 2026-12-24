package tui

import (
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// collectBuffer wires a StdinBuffer to a mutex-protected slice; the second
// return emits the collected sequences and the third resets the collection
// (tests call it alongside buffer.Clear()).
func collectBuffer(options StdinBufferOptions) (*StdinBuffer, func() []string, func()) {
	var mu sync.Mutex
	var sequences []string
	buffer := NewStdinBuffer(options)
	buffer.OnData = func(sequence string) {
		mu.Lock()
		defer mu.Unlock()
		sequences = append(sequences, sequence)
	}
	return buffer, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), sequences...)
		}, func() {
			mu.Lock()
			defer mu.Unlock()
			sequences = nil
		}
}

func TestStdinBufferRegularCharacters(t *testing.T) {
	buffer, emitted, _ := collectBuffer(StdinBufferOptions{Timeout: 10})

	buffer.ProcessString("a")
	if got := emitted(); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("got %q", got)
	}

	buffer.ProcessString("abc")
	if got := emitted(); !slices.Equal(got, []string{"a", "a", "b", "c"}) {
		t.Fatalf("got %q", got)
	}

	buffer.ProcessString("hello 世界")
	if got := emitted(); !slices.Equal(got, []string{"a", "a", "b", "c", "h", "e", "l", "l", "o", " ", "世", "界"}) {
		t.Fatalf("got %q", got)
	}
}

func TestStdinBufferKeepsDelayedTerminalRepliesBuffered(t *testing.T) {
	buffer, emitted, _ := collectBuffer(StdinBufferOptions{Timeout: 10})
	reply := "\x1b]4;1;rgb:eaea/6c6c/6d6d\x07"
	buffer.ProcessString(reply[:len("\x1b]4;1;")+5])
	deadline, pending := buffer.PendingTimeout()
	if pending {
		t.Fatalf("incomplete terminal reply has a flush deadline: %v", deadline)
	}
	if got := buffer.FlushExpired(time.Now().Add(time.Hour)); len(got) != 0 {
		t.Fatalf("expired reply flush = %q, want no keyboard input", got)
	}
	if got := emitted(); len(got) != 0 {
		t.Fatalf("emitted before reply terminator = %q", got)
	}

	buffer.ProcessString(reply[len("\x1b]4;1;")+5:] + "x")
	want := []string{reply, "x"}
	if got := emitted(); !slices.Equal(got, want) {
		t.Fatalf("sequences = %q, want %q", got, want)
	}
}

func TestStdinBufferDiscardsCanceledTerminalReply(t *testing.T) {
	buffer, emitted, _ := collectBuffer(StdinBufferOptions{Timeout: 10})
	buffer.ProcessString("\x1b]11;rgb:0000\x18x")
	if got := emitted(); !slices.Equal(got, []string{"x"}) {
		t.Fatalf("sequences after canceled reply = %q, want only following key", got)
	}
}

func TestStdinBufferRecoversWhenNewEscapeAbortsTerminalReply(t *testing.T) {
	buffer, emitted, _ := collectBuffer(StdinBufferOptions{Timeout: 10})
	buffer.ProcessString("\x1b]11;rgb:0000")
	buffer.ProcessString("\x1b[Ahello")
	want := []string{"\x1b[A", "h", "e", "l", "l", "o"}
	if got := emitted(); !slices.Equal(got, want) {
		t.Fatalf("sequences after unterminated reply = %q, want %q", got, want)
	}
}

func TestStdinBufferCompleteSequences(t *testing.T) {
	buffer, emitted, resetEmitted := collectBuffer(StdinBufferOptions{Timeout: 10})

	// Complete mouse SGR, arrow, function key, meta key, and SS3 sequences
	// pass through as single events.
	for _, sequence := range []string{
		"\x1b[<35;20;5m",
		"\x1b[A",
		"\x1b[15~",
		"\x1bc",
		"\x1bOP",
	} {
		buffer.ProcessString(sequence)
		if got := emitted(); !slices.Equal(got, []string{sequence}) {
			t.Fatalf("sequence %q: got %q", sequence, got)
		}
		buffer.Clear()
		resetEmitted()
	}
}

func TestStdinBufferPartialSequences(t *testing.T) {
	buffer, emitted, resetEmitted := collectBuffer(StdinBufferOptions{Timeout: 10})

	// An incomplete mouse SGR sequence stays buffered.
	buffer.ProcessString("\x1b[<35;")
	if got := emitted(); len(got) != 0 {
		t.Fatalf("emitted early: %q", got)
	}
	if buffer.GetBuffer() != "\x1b[<35;" {
		t.Fatalf("buffer = %q", buffer.GetBuffer())
	}
	buffer.ProcessString("20;5m")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[<35;20;5m"}) {
		t.Fatalf("got %q", got)
	}

	// Split across many chunks.
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b")
	buffer.ProcessString("[")
	buffer.ProcessString("<")
	buffer.ProcessString("35")
	buffer.ProcessString(";20")
	buffer.ProcessString(";5")
	buffer.ProcessString("m")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[<35;20;5m"}) {
		t.Fatalf("got %q", got)
	}

	// Incomplete sequences flush after the timeout: the consumer checks
	// PendingTimeout and calls FlushExpired once it passes (no
	// internal timer).
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b[12")
	deadline, ok := buffer.PendingTimeout()
	if !ok {
		t.Fatal("no flush deadline for an incomplete sequence")
	}
	if got := buffer.FlushExpired(deadline.Add(-time.Millisecond)); len(got) != 0 {
		t.Fatalf("flushed before the deadline: %q", got)
	}
	if got := buffer.FlushExpired(deadline); !slices.Equal(got, []string{"\x1b[12"}) {
		t.Fatalf("got %q", got)
	}
}

func TestStdinBufferLoneEscape(t *testing.T) {
	// A lone ESC waits for the escape timeout, not the sequence timeout: the
	// pending deadline uses EscapeTimeout, and FlushExpired honors it.
	buffer, emitted, resetEmitted := collectBuffer(StdinBufferOptions{Timeout: 200, EscapeTimeout: 10})
	buffer.ProcessString("\x1b")
	if got := emitted(); len(got) != 0 {
		t.Fatalf("emitted early: %q", got)
	}
	deadline, ok := buffer.PendingTimeout()
	if !ok {
		t.Fatal("no flush deadline for a lone ESC")
	}
	if got := buffer.FlushExpired(deadline.Add(-time.Millisecond)); len(got) != 0 {
		t.Fatalf("flushed before the deadline: %q", got)
	}
	if got := buffer.FlushExpired(deadline); !slices.Equal(got, []string{"\x1b"}) {
		t.Fatalf("got %q", got)
	}

	// Explicit flush emits the buffer immediately.
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b")
	if flushed := buffer.Flush(); !slices.Equal(flushed, []string{"\x1b"}) {
		t.Fatalf("flush = %q", flushed)
	}

	// ESC + CR split across chunks with the deadline passed first: the ESC
	// flushes as its own sequence, then the CR arrives separately.
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b")
	deadline, _ = buffer.PendingTimeout()
	if flushed := buffer.FlushExpired(deadline); !slices.Equal(flushed, []string{"\x1b"}) {
		t.Fatalf("flush = %q", flushed)
	}
	// The flushed sequence is returned to the consumer (dispatched by it), so
	// only the later CR passes through OnData.
	buffer.ProcessString("\r")
	if got := emitted(); !slices.Equal(got, []string{"\r"}) {
		t.Fatalf("got %q", got)
	}
}

// TestStdinBufferTimeoutRecoversBatchedAltControlInput matches pinned pi
// v1.4.0 (4a080252), packages/tui/src/stdin-buffer.ts: after the ambiguous-input
// timeout, the Alt key and following text must be dispatched separately.
func TestStdinBufferTimeoutRecoversBatchedAltControlInput(t *testing.T) {
	for _, input := range []string{"\x1b]a", "\x1bPa", "\x1b_a"} {
		buffer := NewStdinBuffer(StdinBufferOptions{Timeout: 10})
		buffer.ProcessString(input)
		deadline, ok := buffer.PendingTimeout()
		if !ok {
			t.Fatalf("no timeout for ambiguous Alt input %q", input)
		}
		got := buffer.FlushExpired(deadline)
		want := []string{input[:2], input[2:]}
		if !slices.Equal(got, want) {
			t.Fatalf("expired input = %q, want %q", got, want)
		}
	}
}

func TestStdinBufferTimeoutReparsesKeysAfterAmbiguousControlString(t *testing.T) {
	buffer := NewStdinBuffer(StdinBufferOptions{Timeout: 10})
	buffer.ProcessString("\x1b]a\r\x1b[A")
	deadline, ok := buffer.PendingTimeout()
	if !ok {
		t.Fatal("no timeout for ambiguous Alt input")
	}
	got := buffer.FlushExpired(deadline)
	want := []string{"\x1b]", "a", "\r", "\x1b[A"}
	if !slices.Equal(got, want) {
		t.Fatalf("expired input = %q, want %q", got, want)
	}
}

func TestStdinBufferMixedContent(t *testing.T) {
	buffer, emitted, resetEmitted := collectBuffer(StdinBufferOptions{Timeout: 10})

	buffer.ProcessString("a\x1b[B")
	if got := emitted(); !slices.Equal(got, []string{"a", "\x1b[B"}) {
		t.Fatalf("got %q", got)
	}

	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b[Bb")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[B", "b"}) {
		t.Fatalf("got %q", got)
	}

	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("ab\x1b[<0;")
	if got := emitted(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("got %q", got)
	}
}

func TestStdinBufferKittyProtocol(t *testing.T) {
	buffer, emitted, resetEmitted := collectBuffer(StdinBufferOptions{Timeout: 10})

	// Press and release events pass through individually.
	buffer.ProcessString("\x1b[97u\x1b[97;1:3u")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[97u", "\x1b[97;1:3u"}) {
		t.Fatalf("got %q", got)
	}

	// Batched events split.
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b[104u\x1b[104;1:3u\x1b[105u\x1b[105;1:3u")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[104u", "\x1b[104;1:3u", "\x1b[105u", "\x1b[105;1:3u"}) {
		t.Fatalf("got %q", got)
	}

	// WezTerm regression: ESC+ESC+CSI splits into a standalone ESC and the CSI
	// sequence when followed by a new escape.
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b\x1b[97;2u")
	if got := emitted(); !slices.Equal(got, []string{"\x1b", "\x1b[97;2u"}) {
		t.Fatalf("got %q", got)
	}

	// ESC+ESC alone stays as-is (e.g. ctrl+alt+[).
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b\x1b")
	if got := emitted(); !slices.Equal(got, []string{"\x1b\x1b"}) {
		t.Fatalf("got %q", got)
	}

	// The raw duplicate character after a matching Kitty printable sequence is
	// dropped.
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b[224uà")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[224u"}) {
		t.Fatalf("got %q", got)
	}

	// ... across chunks.
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b[64u")
	buffer.ProcessString("@")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[64u"}) {
		t.Fatalf("got %q", got)
	}

	// Non-matching characters stay.
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b[97ub")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[97u", "b"}) {
		t.Fatalf("got %q", got)
	}

	// pi v1.10.0 23b38e60d stdin-buffer.ts emitDataSequence checks
	// `sequence.length === 1` in UTF-16 code units. An astral raw character is
	// 2 units, so it must not be suppressed as a duplicate even after a Kitty
	// sequence for the same codepoint; D49 delivers it as one rune.
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b[128512u\U0001F600")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[128512u", "\U0001F600"}) {
		t.Fatalf("astral duplicate suppression: got %q", got)
	}

	// Modified Kitty sequences do not suppress the raw character.
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b[64;3u@")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[64;3u", "@"}) {
		t.Fatalf("got %q", got)
	}
}

func TestStdinBufferMouseEvents(t *testing.T) {
	buffer, emitted, resetEmitted := collectBuffer(StdinBufferOptions{Timeout: 10})

	for _, sequence := range []string{
		"\x1b[<0;10;5M",
		"\x1b[<0;10;5m",
		"\x1b[<35;20;5m",
	} {
		buffer.ProcessString(sequence)
		if got := emitted(); !slices.Equal(got, []string{sequence}) {
			t.Fatalf("got %q", got)
		}
		buffer.Clear()
		resetEmitted()
	}

	// Split mouse events reassemble.
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b[<3")
	buffer.ProcessString("5;1")
	buffer.ProcessString("5;")
	buffer.ProcessString("10m")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[<35;15;10m"}) {
		t.Fatalf("got %q", got)
	}

	// Old-style mouse: ESC[M + 3 bytes.
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b[M abc")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[M ab", "c"}) {
		t.Fatalf("got %q", got)
	}

	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b[M")
	if buffer.GetBuffer() != "\x1b[M" {
		t.Fatalf("buffer = %q", buffer.GetBuffer())
	}
	buffer.ProcessString(" a")
	if buffer.GetBuffer() != "\x1b[M a" {
		t.Fatalf("buffer = %q", buffer.GetBuffer())
	}
	buffer.ProcessString("b")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[M ab"}) {
		t.Fatalf("got %q", got)
	}

	// The reference counts UTF-16 code units (`data.length >= 6`,
	// stdin-buffer.ts:56), not runes, so a legacy report whose third byte is an
	// astral character is already complete: ESC[M + U+1F600 + "a" is six units
	// but only five runes (D715).
	buffer.Clear()
	resetEmitted()
	buffer.ProcessString("\x1b[M\U0001F600a")
	if got := emitted(); !slices.Equal(got, []string{"\x1b[M\U0001F600a"}) {
		t.Fatalf("astral legacy mouse: got %q", got)
	}
	if buffer.GetBuffer() != "" {
		t.Fatalf("astral legacy mouse left buffer = %q", buffer.GetBuffer())
	}
}

func TestStdinBufferBracketedPaste(t *testing.T) {
	var mu sync.Mutex
	var pastes []string
	var sequences []string
	buffer := NewStdinBuffer(StdinBufferOptions{Timeout: 10})
	buffer.OnData = func(sequence string) {
		mu.Lock()
		defer mu.Unlock()
		sequences = append(sequences, sequence)
	}
	buffer.OnPaste = func(content string) {
		mu.Lock()
		defer mu.Unlock()
		pastes = append(pastes, content)
	}

	buffer.ProcessString("pre\x1b[200~pasted text\x1b[201~post")
	mu.Lock()
	gotPastes, gotSequences := append([]string(nil), pastes...), append([]string(nil), sequences...)
	mu.Unlock()
	if !slices.Equal(gotPastes, []string{"pasted text"}) {
		t.Fatalf("pastes = %q", gotPastes)
	}
	// Content before the paste start is parsed as sequences; the content after
	// continues as normal input.
	if !slices.Equal(gotSequences, []string{"p", "r", "e", "p", "o", "s", "t"}) {
		t.Fatalf("sequences = %q", gotSequences)
	}

	// Paste content with escape-like data is not parsed.
	mu.Lock()
	pastes, sequences = nil, nil
	mu.Unlock()
	buffer.ProcessString("\x1b[200~\x1b[Bnot parsed\x1b[201~")
	mu.Lock()
	gotPastes, gotSequences = append([]string(nil), pastes...), append([]string(nil), sequences...)
	mu.Unlock()
	if !slices.Equal(gotPastes, []string{"\x1b[Bnot parsed"}) {
		t.Fatalf("pastes = %q", gotPastes)
	}
	if len(gotSequences) != 0 {
		t.Fatalf("sequences = %q", gotSequences)
	}
}

func TestStdinBufferChunkedPasteAllocationIsLinear(t *testing.T) {
	const chunkSize = 128
	// The terminator starts four bytes before a 128-byte chunk boundary.
	payload := strings.Repeat("x", 64*1024+118)
	input := bracketedPasteStart + payload + bracketedPasteEnd
	buffer := NewStdinBuffer(StdinBufferOptions{})
	var got string
	buffer.OnPaste = func(content string) { got = content }

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for offset := 0; offset < len(input); offset += chunkSize {
		end := min(offset+chunkSize, len(input))
		buffer.ProcessString(input[offset:end])
	}
	runtime.ReadMemStats(&after)

	if got != payload {
		t.Fatalf("pasted content length = %d, want %d", len(got), len(payload))
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("chunked %d-byte paste allocated %d bytes", len(payload), allocated)
	if allocated > uint64(len(payload))*8 {
		t.Fatalf("chunked %d-byte paste allocated %d bytes, want less than %d", len(payload), allocated, len(payload)*8)
	}
}

func TestStdinBufferSingleChunkPasteDoesNotCopyInput(t *testing.T) {
	payload := strings.Repeat("x", 64*1024)
	input := bracketedPasteStart + payload + bracketedPasteEnd
	buffer := NewStdinBuffer(StdinBufferOptions{})
	var got string
	buffer.OnPaste = func(content string) { got = content }

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	buffer.ProcessString(input)
	runtime.ReadMemStats(&after)

	if got != payload {
		t.Fatalf("pasted content length = %d, want %d", len(got), len(payload))
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("single-chunk %d-byte paste allocated %d bytes", len(payload), allocated)
	if allocated > uint64(len(payload))/4 {
		t.Fatalf("single-chunk %d-byte paste allocated %d bytes, want less than %d", len(payload), allocated, len(payload)/4)
	}
}

func TestStdinBufferHighByteConversion(t *testing.T) {
	buffer, emitted, _ := collectBuffer(StdinBufferOptions{Timeout: 10})

	// A single byte > 127 converts to ESC + (byte - 128) and is complete
	// immediately, so no flush deadline or wait is involved.
	buffer.Process([]byte{0xE9}) // é
	if got := emitted(); !slices.Equal(got, []string{"\x1bi"}) {
		t.Fatalf("got %q", got)
	}
	if deadline, pending := buffer.PendingTimeout(); pending {
		t.Fatalf("converted byte left pending timeout at %v", deadline)
	}
}

func TestParseKeyboardProtocolNegotiationSequence(t *testing.T) {
	parsed := ParseKeyboardProtocolNegotiationSequence("\x1b[?7u")
	if parsed == nil || parsed.Kind != NegotiationKittyFlags || parsed.Flags != 7 {
		t.Fatalf("parsed = %+v", parsed)
	}

	parsed = ParseKeyboardProtocolNegotiationSequence("\x1b[?0u")
	if parsed == nil || parsed.Kind != NegotiationKittyFlags || parsed.Flags != 0 {
		t.Fatalf("parsed = %+v", parsed)
	}

	parsed = ParseKeyboardProtocolNegotiationSequence("\x1b[?62;c")
	if parsed == nil || parsed.Kind != NegotiationDeviceAttributes {
		t.Fatalf("parsed = %+v", parsed)
	}

	if ParseKeyboardProtocolNegotiationSequence("hello") != nil {
		t.Fatal("plain text parsed")
	}
	if ParseKeyboardProtocolNegotiationSequence("\x1b[?1;2u extra") != nil {
		t.Fatal("trailing garbage parsed")
	}

	if !isKeyboardProtocolNegotiationSequencePrefix("\x1b[?12") {
		t.Fatal("prefix not detected")
	}
	if isKeyboardProtocolNegotiationSequencePrefix("\x1b[?12x") {
		t.Fatal("non-prefix detected")
	}
}

func TestResolveEscapeTimeoutMs(t *testing.T) {
	if got := ResolveEscapeTimeoutMs(nil); got != 10 {
		t.Fatalf("default = %d", got)
	}
	if got := ResolveEscapeTimeoutMs(func(key string) string {
		if key == "SSH_CONNECTION" {
			return "1 2 3 4"
		}
		return ""
	}); got != 100 {
		t.Fatalf("ssh = %d", got)
	}
	if got := ResolveEscapeTimeoutMs(func(key string) string {
		if key == "PI_TUI_ESC_TIMEOUT" {
			return "250"
		}
		return ""
	}); got != 250 {
		t.Fatalf("configured = %d", got)
	}
	// The configured value wins over SSH detection.
	if got := ResolveEscapeTimeoutMs(func(key string) string {
		switch key {
		case "PI_TUI_ESC_TIMEOUT":
			return "0" // invalid: falls through
		case "SSH_TTY":
			return "/dev/pts/0"
		}
		return ""
	}); got != 100 {
		t.Fatalf("invalid configured = %d", got)
	}
}

// TestResolveEscapeTimeoutMsUsesJSNumberParsing covers the value parse. The
// reference is `Number(env.PI_TUI_ESC_TIMEOUT)` with `Number.isFinite` and > 0,
// so exponent, hexadecimal, binary, octal, fractional and space-padded forms all
// configure a timeout. strconv.Atoi accepted none of them and silently used the
// fallback.
func TestResolveEscapeTimeoutMsUsesJSNumberParsing(t *testing.T) {
	for _, testCase := range []struct {
		value string
		want  int
	}{
		{"10", 10},
		{" 5 ", 5},
		{"  12  ", 12},
		{"1e1", 10},
		{"0x10", 16},
		{"0b101", 5},
		{"0o17", 15},
		{"+10", 10},
		{"10.5", 10}, // truncated to the int the signature returns
		// Not finite numbers, so the fallback applies.
		{"1_0", defaultEscapeTimeoutMSValue},
		{"Infinity", defaultEscapeTimeoutMSValue},
		{"abc", defaultEscapeTimeoutMSValue},
		{"", defaultEscapeTimeoutMSValue},
		{"0", defaultEscapeTimeoutMSValue},
		{"-5", defaultEscapeTimeoutMSValue},
	} {
		got := ResolveEscapeTimeoutMs(func(key string) string {
			if key == "PI_TUI_ESC_TIMEOUT" {
				return testCase.value
			}
			return ""
		})
		if got != testCase.want {
			t.Errorf("PI_TUI_ESC_TIMEOUT=%q -> %d, want %d", testCase.value, got, testCase.want)
		}
	}
}

// Reference: pi v1.7.0 fb0fe823 tui/src/terminal.ts resolveEscapeTimeoutMs
// returns the raw Number, which reaches setTimeout. Node clamps a delay outside
// 1..2^31-1 ms to 1 ms, so `0.5` fires at ~1 ms and `1e300` at ~1 ms. The port
// truncated to an int first: a fractional value became 0, which the buffer's
// `EscapeTimeout != 0` guard read as "not configured" and replaced with the
// 10 ms default, and a large finite value wrapped to a negative int. Both now
// clamp before the conversion (D614).
func TestResolveEscapeTimeoutMsClampsLikeSetTimeout(t *testing.T) {
	bufferTimeout := func(value string) int {
		ms := ResolveEscapeTimeoutMs(func(key string) string {
			if key == "PI_TUI_ESC_TIMEOUT" {
				return value
			}
			return ""
		})
		// Production passes only EscapeTimeout, without the Set flag, so a 0 here
		// would fall back to the default.
		return NewStdinBuffer(StdinBufferOptions{EscapeTimeout: ms}).escapeTimeoutMS
	}
	for _, testCase := range []struct {
		value string
		want  int
	}{
		// A sub-millisecond delay fires at ~1 ms in Node, not at the 10 ms default.
		{"0.5", 1},
		{"1e-9", 1},
		{"0.999", 1},
		// The largest delay setTimeout honours is still honoured exactly.
		{"2147483647", 2147483647},
		// One past it clamps to 1 ms, as Node's TimeoutOverflowWarning does.
		{"2147483648", 1},
		{"1e19", 1},
		{"1e300", 1},
		{"9223372036854775808", 1},
		// Ordinary values are unchanged.
		{"250", 250},
		{"1000", 1000},
	} {
		if got := bufferTimeout(testCase.value); got != testCase.want {
			t.Errorf("PI_TUI_ESC_TIMEOUT=%q -> %d ms, want %d", testCase.value, got, testCase.want)
		}
	}
}

func TestNormalizeNativeShiftEnterInput(t *testing.T) {
	// Some Apple Terminal setups send ESC+CR for Shift+Enter (pi v1.5.0
	// terminal.ts #11559).
	if got := NormalizeNativeShiftEnterInput("\x1b\r", true, true); got != nativeShiftEnterSequence {
		t.Fatalf("esc+cr = %q, want %q", got, nativeShiftEnterSequence)
	}
	if got := NormalizeNativeShiftEnterInput("\x1b\r", true, false); got != "\x1b\r" {
		t.Fatalf("esc+cr without shift = %q", got)
	}
	if got := NormalizeNativeShiftEnterInput("\r", true, true); got != nativeShiftEnterSequence {
		t.Fatalf("got %q", got)
	}
	if got := NormalizeNativeShiftEnterInput("\r", true, false); got != "\r" {
		t.Fatalf("got %q", got)
	}
	if got := NormalizeNativeShiftEnterInput("x", true, true); got != "x" {
		t.Fatalf("got %q", got)
	}
	if got := NormalizeNativeShiftEnterInput("\r", false, true); got != "\r" {
		t.Fatalf("got %q", got)
	}
}

func TestKittyProtocolGlobals(t *testing.T) {
	if IsKittyProtocolActive() {
		t.Fatal("expected inactive by default")
	}
	SetKittyProtocolActive(true)
	if !IsKittyProtocolActive() {
		t.Fatal("expected active")
	}
	SetKittyProtocolActive(false)
	if IsKittyProtocolActive() {
		t.Fatal("expected inactive after reset")
	}
}

// TestStdinBufferCallbackReentrancy: OnData runs outside the buffer
// lock, so a handler that destroys the buffer (the shutdown path) must not
// deadlock.
func TestStdinBufferCallbackReentrancy(t *testing.T) {
	buffer := NewStdinBuffer(StdinBufferOptions{})
	done := make(chan struct{})
	buffer.OnData = func(sequence string) {
		buffer.Destroy()
	}
	go func() {
		defer close(done)
		buffer.Process([]byte("a"))
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("OnData deadlocked while destroying the buffer")
	}
}

// pi v1.4.0 stdin-buffer.ts uses setTimeout for incomplete-sequence deadlines,
// which clamps delays above 2^31-1 to 1ms.
func TestStdinBufferTimeoutUsesJavaScriptTimerClamp(t *testing.T) {
	cases := []struct {
		name    string
		options StdinBufferOptions
		input   string
	}{
		{name: "sequence", options: StdinBufferOptions{Timeout: 1 << 31}, input: "\x1b["},
		{name: "escape", options: StdinBufferOptions{EscapeTimeout: 1 << 31}, input: "\x1b"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			buffer := NewStdinBuffer(test.options)
			started := time.Now()
			buffer.ProcessString(test.input)
			deadline, ok := buffer.PendingTimeout()
			if !ok {
				t.Fatal("incomplete sequence has no pending timeout")
			}
			if remaining := deadline.Sub(started); remaining <= 0 || remaining > 2*time.Millisecond {
				t.Fatalf("pending deadline is %s from start; want at most 2ms", remaining)
			}
		})
	}
}

// pi v1.4.0 stdin-buffer.ts uses ?? for both timeouts; explicit zero reaches
// setTimeout and clamps to 1ms instead of selecting the defaults.
func TestStdinBufferExplicitZeroTimeoutUsesTimerMinimum(t *testing.T) {
	cases := []struct {
		name    string
		options StdinBufferOptions
		input   string
	}{
		{name: "sequence", options: StdinBufferOptions{Timeout: 0, TimeoutSet: true}, input: "\x1b["},
		{name: "escape", options: StdinBufferOptions{EscapeTimeout: 0, EscapeTimeoutSet: true}, input: "\x1b"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			buffer := NewStdinBuffer(test.options)
			started := time.Now()
			buffer.ProcessString(test.input)
			deadline, ok := buffer.PendingTimeout()
			if !ok {
				t.Fatal("incomplete sequence has no pending timeout")
			}
			if remaining := deadline.Sub(started); remaining <= 0 || remaining > 2*time.Millisecond {
				t.Fatalf("pending deadline is %s from start; want 1ms timer minimum", remaining)
			}
		})
	}
}

// pi v1.4.0 (4a080252), packages/tui/src/stdin-buffer.ts advances sequence
// candidates in UTF-16 characters. A BMP character after ESC/SS3 must not be
// split into UTF-8 bytes. D49 separately keeps astral Go runes whole.
func TestStdinBufferPreservesUnicodeEscapeCharacters(t *testing.T) {
	for _, c := range []struct {
		name, input string
		want        []string
	}{
		{"meta Latin", "\x1bé", []string{"\x1bé"}},
		{"meta CJK with tail", "\x1b中x", []string{"\x1b中", "x"}},
		{"SS3 with tail", "\x1bOéx", []string{"\x1bOé", "x"}},
		{"meta combining", "\x1b\u0301x", []string{"\x1b\u0301", "x"}},
		{"ASCII control", "\x1bax", []string{"\x1ba", "x"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			buffer := NewStdinBuffer(StdinBufferOptions{})
			defer buffer.Destroy()
			var got []string
			buffer.OnData = func(sequence string) { got = append(got, sequence) }
			buffer.ProcessString(c.input)
			if !slices.Equal(got, c.want) {
				t.Fatalf("sequences = %q, want %q", got, c.want)
			}
		})
	}
}

// Reference: pi v1.10.0 (23b38e60d) stdin-buffer.ts clears the pending
// timeout at the start of process(), so bracketed-paste branches never retain
// an incomplete-sequence deadline from earlier input.
func TestStdinBufferPasteClearsPendingDeadline(t *testing.T) {
	for _, test := range []struct {
		name  string
		paste string
	}{
		{"paste starts", "\x1b[200~partial"},
		{"paste completes", "\x1b[200~ok\x1b[201~"},
	} {
		t.Run(test.name, func(t *testing.T) {
			buffer := NewStdinBuffer(StdinBufferOptions{})
			buffer.ProcessString("\x1b[")
			if _, pending := buffer.PendingTimeout(); !pending {
				t.Fatal("incomplete CSI left no pending deadline")
			}
			buffer.ProcessString(test.paste)
			if deadline, pending := buffer.PendingTimeout(); pending {
				t.Fatalf("paste retained stale deadline %v", deadline)
			}
		})
	}
}

// Reference: pi v1.11.0 968e93846 stdin-buffer.ts parseUnmodifiedKittyPrintableCodepoint
// uses JavaScript parseInt, so a huge codepoint stays a large Number and can
// never equal a following real character's codePointAt(0). The Go helper
// wrapped int64 to 65 for this sequence, making it swallow a following "A" as
// the terminal's duplicate echo.
func TestStdinBufferHugeKittyCodepointDoesNotOverflowToAMatch(t *testing.T) {
	var got []string
	buffer := NewStdinBuffer(StdinBufferOptions{})
	buffer.OnData = func(sequence string) { got = append(got, sequence) }
	const huge = "\x1b[18446744073709551681u"
	buffer.ProcessString(huge)
	buffer.ProcessString("A")
	want := []string{huge, "A"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("sequences = %q, want %q", got, want)
	}
}
