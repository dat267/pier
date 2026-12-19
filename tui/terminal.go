package tui

import (
	"context"
	"errors"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/jsnum"
	"golang.org/x/term"
)

var (
	negotiationKittyFlagsRE = regexp.MustCompile(`^\x1b\[\?(\d+)u$`)
	negotiationDeviceAttrRE = regexp.MustCompile(`^\x1b\[\?[\d;]*c$`)
	negotiationPrefixRE     = regexp.MustCompile(`^\x1b\[\?[\d;]*$`)
)

// Port of src/terminal.ts: the Terminal interface implementation over
// os.Stdin/os.Stdout, the Kitty keyboard protocol negotiation with the
// modifyOtherKeys fallback, and the input helpers.
//
// Out of scope: the native platform helpers (enableWindowsVTInput,
// isNativeModifierPressed); native Shift+Enter detection is disabled, the
// sequence normalization hook stays. Stdin cannot be paused in Go, so Stop
// discards buffered input instead of pausing it (D50).

const (
	terminalProgressKeepaliveMS               = 1000
	terminalProgressActiveSequence            = "\x1b]9;4;3\x07"
	terminalProgressClearSequence             = "\x1b]9;4;0\x07"
	nativeShiftEnterSequence                  = "\x1b[13;2u"
	desiredKittyKeyboardProtocolFlag          = 7
	keyboardProtocolResponseFragmentTimeoutMS = 150
)

// kittyKeyboardProtocolQuery is built from desiredKittyKeyboardProtocolFlag.
var kittyKeyboardProtocolQuery = "\x1b[>" + strconv.Itoa(desiredKittyKeyboardProtocolFlag) + "u\x1b[?u"

// deviceAttributesQuery is the sentinel shared by the keyboard and program-status queries: a
// terminal that supports OSC 7501 answers that query before this one.
const deviceAttributesQuery = "\x1b[c"

const (
	defaultEscapeTimeoutMSValue = 10
	defaultSSHEscapeTimeoutMS   = 100
)

// KeyboardProtocolNegotiationSequenceKind discriminates the negotiation union.
type KeyboardProtocolNegotiationSequenceKind string

const (
	NegotiationKittyFlags       KeyboardProtocolNegotiationSequenceKind = "kitty-flags"
	NegotiationDeviceAttributes KeyboardProtocolNegotiationSequenceKind = "device-attributes"
)

// KeyboardProtocolNegotiationSequence is a parsed terminal response to the
// keyboard protocol query.
type KeyboardProtocolNegotiationSequence struct {
	Kind  KeyboardProtocolNegotiationSequenceKind
	Flags int
}

// ParseKeyboardProtocolNegotiationSequence parses a negotiation response.
func ParseKeyboardProtocolNegotiationSequence(sequence string) *KeyboardProtocolNegotiationSequence {
	if flags, ok := kittyFlagsOf(sequence); ok {
		return &KeyboardProtocolNegotiationSequence{Kind: NegotiationKittyFlags, Flags: flags}
	}
	if negotiationDeviceAttrRE.MatchString(sequence) {
		return &KeyboardProtocolNegotiationSequence{Kind: NegotiationDeviceAttributes}
	}
	return nil
}

func isKeyboardProtocolNegotiationSequencePrefix(sequence string) bool {
	return sequence == "\x1b[" || negotiationPrefixRE.MatchString(sequence)
}

// IsAppleTerminalSession reports whether the terminal is Apple Terminal on
// darwin.
func IsAppleTerminalSession() bool {
	return isDarwin() && os.Getenv("TERM_PROGRAM") == "Apple_Terminal"
}

// syscall.Kill on our own pid; a permission error is ignored (best-effort).

// NormalizeNativeShiftEnterInput maps a bare CR to the native Shift+Enter
// sequence when the native modifier detection is available. Upstream consults
// isNativeModifierPressed; the Go port takes the shift state from the caller.
func NormalizeNativeShiftEnterInput(data string, shouldDetectNativeShiftEnter bool, isShiftPressed bool) string {
	if shouldDetectNativeShiftEnter && isNativeShiftEnterCandidate(data) && isShiftPressed {
		return nativeShiftEnterSequence
	}
	return data
}

// isNativeShiftEnterCandidate reports the inputs a terminal may send for
// Shift+Enter when it relies on modifier detection: a bare CR, or ESC+CR on
// some Apple Terminal setups (pi v1.5.0 terminal.ts #11559).
func isNativeShiftEnterCandidate(data string) bool {
	return data == "\r" || data == "\x1b\r"
}

// ResolveEscapeTimeoutMs resolves how long to wait for the rest of an escape
// sequence before dispatching a lone ESC as the Escape key. Legacy Alt+key
// input is ESC plus another byte, so high-latency transports need a longer
// reassembly window.
func ResolveEscapeTimeoutMs(env func(string) string) int {
	if env != nil {
		// The reference is `Number(env.PI_TUI_ESC_TIMEOUT)` with Number.isFinite
		// and > 0, so "1e1", "0x10", "10.5" and a padded " 5 " all configure a
		// timeout. strconv.Atoi rejected every one of those.
		if configured, ok := ai.ParseJSNumberString(env("PI_TUI_ESC_TIMEOUT")); ok && configured > 0 && !math.IsInf(configured, 0) {
			// The value reaches setTimeout, which clamps a delay outside 1..2^31-1
			// ms to 1 ms. Apply that clamp to the float before converting: a
			// fractional value truncated to 0 became "no value configured" and the
			// 10 ms default applied (Node fires at ~1 ms), and a large finite value
			// wrapped to a negative int (D614).
			if configured > float64(jsnum.MaxTimeoutMS) || configured < 1 {
				return 1
			}
			return int(configured)
		}
		if env("SSH_CONNECTION") != "" || env("SSH_TTY") != "" {
			return defaultSSHEscapeTimeoutMS
		}
	}
	return defaultEscapeTimeoutMSValue
}

// inputHandlerFunc wraps the input handler for the atomic pointer.
type inputHandlerFunc func(data string)

// RawInputTerminal is implemented by terminals that support the
// raw-input mode: the consumer (the UI loop) feeds raw stdin chunks through
// FeedInput and drives force-flushes via the deadline accessors, instead of
// the terminal reassembling sequences on its own reader goroutine.
type RawInputTerminal interface {
	Terminal
	// EnableRawInput switches the terminal to raw-input mode (before Start).
	EnableRawInput()
	// FeedInput feeds raw stdin bytes and returns complete, negotiation-
	// filtered sequences ready to dispatch.
	FeedInput(raw []byte) []string
	// NextInputFlushDeadline reports when an incomplete sequence or a
	// buffered keyboard-protocol response must be force-flushed.
	NextInputFlushDeadline() (time.Time, bool)
	// FlushPendingInput flushes expired deadlines and returns the sequences.
	FlushPendingInput() []string
}

// ProcessTerminal is the Terminal implementation over os.Stdin/os.Stdout.
//
// The interactive consumer (the UI loop) owns input — it feeds raw
// bytes through FeedInput and drives flushing via NextInputFlushDeadline /
// FlushPendingInput, so the stdin buffer and the keyboard-protocol
// negotiation state are loop-owned and lock-free. The shared stdinReader's mutex only gates
// reader admission/exit across restarts; it never retains a lock over a read,
// parsing or a callback. The protocol flags are atomics. writeMu serializes
// raw-mode transitions and the ordering of
// enqueued mode sequences between the progress keepalive goroutine, the loop
// and the shutdown path — it never holds a console write. Output itself runs
// on the writer goroutine (writesMu), so no caller blocks on the console.
type ProcessTerminal struct {
	stdin  *os.File
	stdout *os.File

	writeMu                           sync.Mutex
	wasRaw                            *term.State
	inputHandler                      atomic.Pointer[inputHandlerFunc]
	lastInputAt                       atomic.Int64
	kittyProtocolActive               atomic.Bool
	modifyOtherKeysActive             atomic.Bool
	keyboardProtocolPushed            atomic.Bool
	closed                            atomic.Bool
	useRawInput                       atomic.Bool
	keyboardProtocolNegotiationBuffer string
	negotiationDeadline               time.Time
	// pendingKeyboardProtocolDeviceAttributes counts unanswered keyboard-protocol DA queries,
	// including those from earlier starts whose replies may arrive after a restart.
	pendingKeyboardProtocolDeviceAttributes int
	// programStatus is the latest OSC 7501 status, kept so a restart reports it again.
	programStatus ProgramStatus
	// programStatusSet distinguishes a set status from the zero value, which is a clear.
	programStatusSet bool
	// programStatusSupported is whether the terminal confirmed OSC 7501 support, or
	// PI_PROGRAM_STATUS=1 asked for it.
	programStatusSupported bool
	// programStatusQueryPending is whether the support query is unanswered, with no DA
	// sentinel yet.
	programStatusQueryPending bool
	stdinBuffer               *StdinBuffer
	// reader is the stdin reader shared by every ProcessTerminal on this input
	// file (see stdinReaderFor).
	reader            *stdinReader
	legacyStdinBuffer atomic.Pointer[StdinBuffer]
	progressInterval  *time.Ticker
	progressDone      chan struct{}
	writeLogPath      string

	// Console writes run on a dedicated goroutine (writesMu/writes/writesCond).
	// The UI loop must never make a console write itself: on Windows the
	// terminal stops draining the pty while a mouse drag-selection is active, so
	// a synchronous write would park the loop for the whole duration of the
	// drag. Writes are appended in submission order and the goroutine drains
	// them in that order (so ordering is preserved); writeFn is a test seam.
	writesMu      sync.Mutex
	writesCond    *sync.Cond
	writes        []terminalWrite
	queuedBytes   int
	inFlightBytes int
	// pendingWriteBytes mirrors queuedBytes + inFlightBytes for lock-free
	// owner-loop paint scheduling. Writers update it under writesMu.
	pendingWriteBytes atomic.Int64
	writesStarted     bool
	inFlight          bool
	writeFn           func(string)
	// D200: one shared deadline covers every graceful-exit flush, including
	// renderer swaps and the final hint. Normal/temporary stops remain lossless.
	shutdownContext  context.Context
	shutdownCancel   context.CancelFunc
	shutdownTimedOut atomic.Bool
	writesFinishing  bool
	// D202: at most one uncommitted title and active-progress hint wait for
	// recovery. These are optional state hints, never differential frames.
	deferredHints [2]string

	// frameDepth/frameBuf bracket a renderer paint (BeginFrame/EndFrame). While
	// a frame is open its writes accumulate here; on EndFrame the frame is
	// queued as one ordered item. Frames are never dropped: the screens are
	// differential, so a superseded frame is still needed to reach the state the
	// next diff was computed against.
	frameDepth int
	frameBuf   strings.Builder

	// cols/rows cache the terminal size. Terminal size is queried with a
	// console API (GetConsoleScreenBufferInfo on Windows), and that call can
	// block for the whole duration of a mouse selection — so the render path
	// must never make it. The cache is filled at Start and refreshed by the
	// resize watcher (a poller on Windows, which has no SIGWINCH); Columns/
	// Rows only touch the cache. sizeFn is a test seam for the query.
	cols   atomic.Int64
	rows   atomic.Int64
	sizeFn func() (int, int)
}

// NewProcessTerminal creates a terminal over the given files (os.Stdin and
// os.Stdout in production).
func NewProcessTerminal(stdin *os.File, stdout *os.File) *ProcessTerminal {
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	terminal := &ProcessTerminal{stdin: stdin, stdout: stdout, writeLogPath: resolveWriteLogPath(), reader: stdinReaderFor(stdin)}
	terminal.writesCond = sync.NewCond(&terminal.writesMu)
	return terminal
}

// stdinReader is the one reader goroutine of an input file, shared by every
// ProcessTerminal on it (D50). A stopped terminal's console Read cannot be
// interrupted, so a screen that hands the terminal to another instance (the
// startup prompt or the session picker, then the app) would otherwise leave
// its read competing with the next terminal's reader and losing the first
// input, such as the app's terminal-color replies. Like Node's single
// process.stdin stream, a read goes to whichever terminal is started when it
// returns. A read that returns while none is started is discarded and the
// reader exits, so an external program run while pier is stopped (the editor)
// loses at most that one read, as before. mu serializes admission and exit
// only; reads, parsing and callbacks run outside it.
type stdinReader struct {
	mu      sync.Mutex
	running bool
	owner   *ProcessTerminal
}

var stdinReaders struct {
	mu sync.Mutex
	m  map[*os.File]*stdinReader
}

// stdinReaderFor returns the shared reader of an input file.
func stdinReaderFor(file *os.File) *stdinReader {
	stdinReaders.mu.Lock()
	defer stdinReaders.mu.Unlock()
	if stdinReaders.m == nil {
		stdinReaders.m = map[*os.File]*stdinReader{}
	}
	reader := stdinReaders.m[file]
	if reader == nil {
		reader = &stdinReader{}
		stdinReaders.m[file] = reader
	}
	return reader
}

func resolveWriteLogPath() string {
	env := os.Getenv("PI_TUI_WRITE_LOG")
	if env == "" {
		return ""
	}
	if info, err := os.Stat(env); err == nil && info.IsDir() {
		now := time.Now()
		ts := now.Format("2006-01-02_15-04-05")
		return env + "/tui-" + ts + "-" + strconv.Itoa(os.Getpid()) + ".log"
	}
	return env
}

// KittyProtocolActive reports whether the Kitty keyboard protocol is active.
func (t *ProcessTerminal) KittyProtocolActive() bool {
	return t.kittyProtocolActive.Load()
}

// ModifyOtherKeysActive reports whether the modifyOtherKeys fallback is active.
func (t *ProcessTerminal) ModifyOtherKeysActive() bool {
	return t.modifyOtherKeysActive.Load()
}

// EnableRawInput switches the terminal to raw-input mode: Start spawns a
// reader that forwards RAW stdin chunks to the input handler (the consumer —
// the UI loop — feeds them through FeedInput), instead of reassembling
// sequences on a reader goroutine. Call before Start.
func (t *ProcessTerminal) EnableRawInput() {
	t.useRawInput.Store(true)
}

// resizeGeneration identifies the current resize watcher. A watcher that is
// stopped or superseded exits without delivering, so a callback that is already
// running cannot be followed by another one after Stop returns (CR-063).
var resizeGeneration atomic.Uint64

// nextResizeGeneration admits a new watcher, invalidating any predecessor.
func nextResizeGeneration() uint64 { return resizeGeneration.Add(1) }

// resizeGenerationCurrent reports whether generation is still the admitted one.
func resizeGenerationCurrent(generation uint64) bool {
	return resizeGeneration.Load() == generation
}

// Start enables raw mode, bracketed paste, and the keyboard protocol query.
func (t *ProcessTerminal) Start(onInput func(data string), onResize func()) {
	t.setInputHandler(onInput)

	// Save previous state and enable raw mode.
	t.writeMu.Lock()
	if state, err := term.MakeRaw(int(t.stdin.Fd())); err == nil {
		t.wasRaw = state
	}
	// Enable bracketed paste mode: the terminal wraps pastes in
	// \x1b[200~ ... \x1b[201~.
	t.writeLocked("\x1b[?2004h")
	t.writeMu.Unlock()

	// Set up the resize handler immediately and prime the size cache.
	// Populating the cache before the first render keeps the console size
	// query off the render path: on Windows a size query can block while a
	// mouse selection is active, and the render path must never block.
	t.refreshSize()
	if onResize != nil {
		startResizeWatcher(func() {
			// Only a real change repaints; the poller (Windows) fires often.
			if t.refreshSize() {
				onResize()
			}
		})
	}

	if t.useRawInput.Load() {
		// The loop owns reassembly; the reader only forwards owned raw chunks.
		t.stdinBuffer = NewStdinBuffer(StdinBufferOptions{EscapeTimeout: ResolveEscapeTimeoutMs(os.Getenv)})
	} else {
		// Legacy library consumers reassemble on the one stdin reader.
		t.setupLegacyStdinBuffer()
	}
	reader := t.reader
	reader.mu.Lock()
	t.closed.Store(false)
	reader.owner = t
	if !reader.running {
		reader.running = true
		go reader.read(t.stdin)
	}
	reader.mu.Unlock()

	// Query Kitty keyboard protocol; fall back to modifyOtherKeys when the DA
	// sentinel confirms no Kitty response.
	t.queryAndEnableKittyProtocol()
}

// read is the sole reader of file until EOF or until a read finishes while
// no terminal is started. Stop cannot interrupt a console Read (D50); a Start
// of any terminal on file reuses an in-flight reader, or starts another only
// after the previous reader has relinquished it.
func (r *stdinReader) read(file *os.File) {
	buf := make([]byte, 4096)
	for {
		n, err := file.Read(buf)
		r.mu.Lock()
		owner := r.owner
		if owner == nil || owner.closed.Load() {
			r.running = false
			r.mu.Unlock()
			return
		}
		if err != nil {
			r.running = false
		}
		r.mu.Unlock()
		if n > 0 {
			owner.deliverStdin(append([]byte(nil), buf[:n]...))
		}
		if err != nil {
			return
		}
	}
}

// deliverStdin hands one read to this terminal's consumer.
func (t *ProcessTerminal) deliverStdin(data []byte) {
	if t.useRawInput.Load() {
		t.lastInputAt.Store(time.Now().UnixNano())
		if handler := t.loadInputHandler(); handler != nil {
			handler(string(data))
		}
	} else if buffer := t.legacyStdinBuffer.Load(); buffer != nil {
		buffer.processUTF8Input(data)
	}
}

// setupLegacyStdinBuffer publishes fresh sequence reassembly for library
// consumers whose terminal input is not driven by a UI loop.
func (t *ProcessTerminal) setupLegacyStdinBuffer() {
	t.stdinBuffer = NewStdinBuffer(StdinBufferOptions{EscapeTimeout: ResolveEscapeTimeoutMs(os.Getenv)})
	t.stdinBuffer.OnData = func(sequence string) {
		t.lastInputAt.Store(time.Now().UnixNano())
		if IsProgramStatusReply(sequence) {
			t.handleProgramStatusReply()
			return
		}
		negotiationSequence, pendingInput := t.readKeyboardProtocolNegotiationSequence(sequence)
		if negotiationSequence.kind == "pending" {
			if pendingInput != "" {
				deliverInput(t.loadInputHandler(), pendingInput)
			}
			t.negotiationDeadline = time.Now().Add(keyboardProtocolResponseFragmentTimeoutMS * time.Millisecond)
			return // Wait briefly for the rest of a split Kitty response.
		}
		if pendingInput != "" {
			deliverInput(t.loadInputHandler(), pendingInput)
		}
		handled := t.handleKeyboardProtocolNegotiationSequence(negotiationSequence)
		if handled {
			return
		}
		forwarded := negotiationSequence.forwarded
		if forwarded == "" {
			forwarded = sequence
		}
		deliverInput(t.loadInputHandler(), forwarded)
	}
	// Re-wrap paste content with bracketed paste markers for the editor.
	t.stdinBuffer.OnPaste = func(content string) {
		if handler := t.loadInputHandler(); handler != nil {
			handler(bracketedPasteStart + content + bracketedPasteEnd)
		}
	}

	t.legacyStdinBuffer.Store(t.stdinBuffer)
}

// FeedInput feeds raw stdin bytes through the input buffer on the consumer
// goroutine and returns the complete, negotiation-filtered sequences ready
// to dispatch. Split keyboard-protocol responses are buffered internally
// until FlushPendingInput expires them.
func (t *ProcessTerminal) FeedInput(raw []byte) []string {
	if t.closed.Load() {
		return nil
	}
	var sequences []string
	buffer := t.stdinBuffer
	if buffer == nil {
		return nil
	}
	buffer.OnData = func(sequence string) {
		sequences = t.filterInputSequence(sequences, sequence)
	}
	buffer.OnPaste = func(content string) {
		sequences = append(sequences, bracketedPasteStart+content+bracketedPasteEnd)
	}
	buffer.processUTF8Input(raw)
	return sequences
}

// NextInputFlushDeadline reports when an incomplete sequence or a buffered
// keyboard-protocol response must be force-flushed, and whether one is
// pending. The consumer arms its timer on it.
func (t *ProcessTerminal) NextInputFlushDeadline() (time.Time, bool) {
	deadline, ok := t.stdinBuffer.PendingTimeout()
	if !ok && !t.negotiationDeadline.IsZero() {
		deadline, ok = t.negotiationDeadline, true
	}
	if !ok {
		return time.Time{}, false
	}
	if !t.negotiationDeadline.IsZero() && t.negotiationDeadline.Before(deadline) {
		deadline = t.negotiationDeadline
	}
	return deadline, true
}

// FlushPendingInput flushes expired input deadlines (a lone ESC, an
// incomplete sequence, a split keyboard-protocol response) and returns the
// sequences ready to dispatch.
func (t *ProcessTerminal) FlushPendingInput() []string {
	now := time.Now()
	var sequences []string
	if !t.negotiationDeadline.IsZero() && !now.Before(t.negotiationDeadline) {
		t.negotiationDeadline = time.Time{}
		if buffered := t.takeKeyboardProtocolNegotiationBuffer(); buffered != "" {
			sequences = append(sequences, buffered)
		}
	}
	for _, sequence := range t.stdinBuffer.FlushExpired(now) {
		sequences = t.filterInputSequence(sequences, sequence)
	}
	return sequences
}

// filterInputSequence runs the keyboard-protocol negotiation filter for one
// complete sequence (loop-owned; no locking).
func (t *ProcessTerminal) filterInputSequence(sequences []string, sequence string) []string {
	if IsProgramStatusReply(sequence) {
		t.handleProgramStatusReply()
		return sequences
	}
	negotiationSequence, pendingInput := t.readKeyboardProtocolNegotiationSequence(sequence)
	if negotiationSequence.kind == "pending" {
		if pendingInput != "" {
			sequences = append(sequences, pendingInput)
		}
		// Wait briefly for the rest of a split Kitty response.
		t.negotiationDeadline = time.Now().Add(keyboardProtocolResponseFragmentTimeoutMS * time.Millisecond)
		return sequences
	}
	handled := t.handleKeyboardProtocolNegotiationSequence(negotiationSequence)
	if pendingInput != "" {
		sequences = append(sequences, pendingInput)
	}
	if !handled {
		// `negotiation?.sequence ?? sequence`: a reassembled reply is the input, and
		// the bare fragment is only the fallback when nothing was buffered (D775).
		forwarded := negotiationSequence.forwarded
		if forwarded == "" {
			forwarded = sequence
		}
		if forwarded != "" {
			sequences = append(sequences, forwarded)
		}
	}
	return sequences
}

// queryAndEnableKittyProtocol queries the terminal for Kitty keyboard
// protocol support and enables it when available.
//
// Kitty's progressive enhancement detection requires requesting the desired
// flags before querying them. The trailing DA query is a sentinel supported
// by terminals that do not know the Kitty keyboard protocol; receiving DA
// before a Kitty response enables the modifyOtherKeys fallback without a
// startup timeout. Requested flags: 1 = disambiguate escape codes, 2 = report
// event types, 4 = report alternate keys.
func (t *ProcessTerminal) queryAndEnableKittyProtocol() {
	t.writeMu.Lock()
	t.keyboardProtocolPushed.Store(true)
	t.pendingKeyboardProtocolDeviceAttributes++
	t.clearKeyboardProtocolNegotiationBuffer()
	// The OSC 7501 support query rides along with DA as its sentinel: a terminal that
	// supports program status answers before DA, so DA arriving first means no support.
	// PI_PROGRAM_STATUS=1 or 0 skips the query (upstream queryAndEnableKittyProtocol).
	override := os.Getenv("PI_PROGRAM_STATUS")
	t.programStatusSupported = override == "1"
	t.programStatusQueryPending = override != "1" && override != "0"
	query := ""
	if t.programStatusQueryPending {
		query = ProgramStatusQuery
	}
	t.writeLocked(kittyKeyboardProtocolQuery + query + deviceAttributesQuery)
	t.writeProgramStatusLocked()
	t.writeMu.Unlock()
}

func (t *ProcessTerminal) handleKeyboardProtocolNegotiationSequence(negotiationSequence negotiationResult) bool {
	if negotiationSequence.kind == "none" || negotiationSequence.kind == "pending" {
		return false
	}
	parsed := negotiationSequence.parsed
	t.clearKeyboardProtocolNegotiationBuffer()
	if parsed.Kind == NegotiationKittyFlags {
		if parsed.Flags != 0 {
			t.disableModifyOtherKeys()
			if !t.kittyProtocolActive.Load() {
				t.kittyProtocolActive.Store(true)
				SetKittyProtocolActive(true)
			}
		} else {
			t.enableModifyOtherKeys()
		}
		return true
	}

	// A DA reply is a negotiation response only when a keyboard-protocol query
	// is outstanding. Earlier DAs can arrive after a restart, so only the last
	// owed response settles the current program-status query.
	t.writeMu.Lock()
	if t.pendingKeyboardProtocolDeviceAttributes == 0 {
		t.writeMu.Unlock()
		return false
	}
	t.pendingKeyboardProtocolDeviceAttributes--
	if t.pendingKeyboardProtocolDeviceAttributes == 0 {
		t.programStatusQueryPending = false
	}
	t.writeMu.Unlock()
	if !t.kittyProtocolActive.Load() {
		t.enableModifyOtherKeys()
	}
	return true
}

type negotiationResult struct {
	kind   string // "sequence" | "pending" | "none"
	parsed *KeyboardProtocolNegotiationSequence
	// forwarded is the reply as reassembled from the buffer and this fragment. The
	// reference returns it alongside `parsed` (terminal.ts:349-355) and the caller
	// forwards `negotiation?.sequence ?? sequence` (:270), so a split reply reaches
	// the input handler whole instead of as its bare tail (D775).
	forwarded string
}

var negotiationPending = negotiationResult{kind: "pending"}

func (t *ProcessTerminal) readKeyboardProtocolNegotiationSequence(sequence string) (negotiationResult, string) {
	if t.keyboardProtocolNegotiationBuffer != "" {
		bufferedSequence := t.keyboardProtocolNegotiationBuffer + sequence
		if parsed := ParseKeyboardProtocolNegotiationSequence(bufferedSequence); parsed != nil {
			t.clearKeyboardProtocolNegotiationBuffer()
			return negotiationResult{kind: "sequence", parsed: parsed, forwarded: bufferedSequence}, ""
		}
		if isKeyboardProtocolNegotiationSequencePrefix(bufferedSequence) {
			t.keyboardProtocolNegotiationBuffer = bufferedSequence
			return negotiationPending, ""
		}
		pending := t.takeKeyboardProtocolNegotiationBuffer()
		if parsed := ParseKeyboardProtocolNegotiationSequence(sequence); parsed != nil {
			return negotiationResult{kind: "sequence", parsed: parsed}, pending
		}
		if isKeyboardProtocolNegotiationSequencePrefix(sequence) {
			t.keyboardProtocolNegotiationBuffer = sequence
			return negotiationPending, pending
		}
		return negotiationResult{kind: "none"}, pending
	}

	if parsed := ParseKeyboardProtocolNegotiationSequence(sequence); parsed != nil {
		return negotiationResult{kind: "sequence", parsed: parsed}, ""
	}
	if isKeyboardProtocolNegotiationSequencePrefix(sequence) {
		t.keyboardProtocolNegotiationBuffer = sequence
		return negotiationPending, ""
	}
	return negotiationResult{kind: "none"}, ""
}

func (t *ProcessTerminal) clearKeyboardProtocolNegotiationBuffer() {
	t.keyboardProtocolNegotiationBuffer = ""
	t.negotiationDeadline = time.Time{}
}

func (t *ProcessTerminal) takeKeyboardProtocolNegotiationBuffer() string {
	if t.keyboardProtocolNegotiationBuffer == "" {
		return ""
	}
	sequence := t.keyboardProtocolNegotiationBuffer
	t.clearKeyboardProtocolNegotiationBuffer()
	return sequence
}

// deliverInput normalizes a sequence and hands it to the input handler without
// holding the terminal lock.
func deliverInput(handler func(string), sequence string) {
	if handler == nil || sequence == "" {
		return
	}
	shouldDetectNativeShiftEnter := isNativeShiftEnterCandidate(sequence) && (IsAppleTerminalSession() || isWindows())
	input := NormalizeNativeShiftEnterInput(sequence, shouldDetectNativeShiftEnter,
		shouldDetectNativeShiftEnter && nativeShiftPressed())
	handler(input)
}

func (t *ProcessTerminal) enableModifyOtherKeys() {
	if t.kittyProtocolActive.Load() || t.modifyOtherKeysActive.Load() {
		return
	}
	t.writeMu.Lock()
	t.writeLocked("\x1b[>4;2m")
	t.writeMu.Unlock()
	t.modifyOtherKeysActive.Store(true)
}

func (t *ProcessTerminal) disableModifyOtherKeys() {
	if !t.modifyOtherKeysActive.Load() {
		return
	}
	t.writeMu.Lock()
	t.writeLocked("\x1b[>4;0m")
	t.writeMu.Unlock()
	t.modifyOtherKeysActive.Store(false)
}

// DrainInput drains stdin before exiting to prevent Kitty key release events
// from leaking to the parent shell over slow SSH connections.
func (t *ProcessTerminal) DrainInput(maxMs int, idleMs int) error {
	t.clearKeyboardProtocolNegotiationBuffer()
	if maxMs == 0 {
		maxMs = 1000
	}
	if idleMs == 0 {
		idleMs = 50
	}
	shouldDisableKittyProtocol := t.keyboardProtocolPushed.Load() || t.kittyProtocolActive.Load()
	if shouldDisableKittyProtocol {
		// Disable the Kitty keyboard protocol first so any late key releases
		// do not generate new Kitty escape sequences.
		t.writeMu.Lock()
		t.writeLocked("\x1b[<u")
		t.writeMu.Unlock()
		t.keyboardProtocolPushed.Store(false)
		t.kittyProtocolActive.Store(false)
		SetKittyProtocolActive(false)
	}
	t.disableModifyOtherKeys()

	previousHandler := t.swapInputHandler(nil)
	defer t.setInputHandler(previousHandler)

	// Late input is tracked through the reader-stamped atomic (the reader
	// goroutine owns the buffer; DrainInput must not touch it).
	t.lastInputAt.Store(time.Now().UnixNano())
	endTime := time.Now().Add(time.Duration(maxMs) * time.Millisecond)
	for {
		now := time.Now()
		if !endTime.After(now) {
			break
		}
		idle := time.Duration(now.UnixNano() - t.lastInputAt.Load())
		if idle >= time.Duration(idleMs)*time.Millisecond {
			break
		}
		time.Sleep(min(time.Duration(idleMs)*time.Millisecond, endTime.Sub(now)))
	}
	return nil
}

func (t *ProcessTerminal) setInputHandler(handler func(string)) {
	if handler == nil {
		t.inputHandler.Store(nil)
		return
	}
	wrapped := inputHandlerFunc(handler)
	t.inputHandler.Store(&wrapped)
}

func (t *ProcessTerminal) loadInputHandler() func(string) {
	if wrapped := t.inputHandler.Load(); wrapped != nil {
		return *wrapped
	}
	return nil
}

func (t *ProcessTerminal) swapInputHandler(handler func(string)) func(string) {
	previous := t.loadInputHandler()
	t.setInputHandler(handler)
	return previous
}

// RestoreOnExit writes the mode resets for an exit path that never called Stop,
// synchronously: the write queue's goroutine may already be gone, so queued
// bytes would never reach the terminal (upstream Terminal.restoreOnExit uses
// fs.writeSync for the same reason). before and after bracket this terminal's
// own resets.
func (t *ProcessTerminal) RestoreOnExit(before, after string) {
	var sequence strings.Builder
	sequence.WriteString(before)
	if t.clearProgressIntervalLocked() {
		sequence.WriteString(terminalProgressClearSequence)
	}
	// Bracketed paste, then the Kitty keyboard protocol, then modifyOtherKeys.
	sequence.WriteString("\x1b[?2004l")
	if t.keyboardProtocolPushed.Load() || t.kittyProtocolActive.Load() {
		sequence.WriteString("\x1b[<u")
		t.keyboardProtocolPushed.Store(false)
		t.kittyProtocolActive.Store(false)
		SetKittyProtocolActive(false)
	}
	if t.modifyOtherKeysActive.Load() {
		sequence.WriteString("\x1b[>4;0m")
		t.modifyOtherKeysActive.Store(false)
	}
	sequence.WriteString(after)
	t.writeDirect(sequence.String())
}

// Stop restores the terminal state.
func (t *ProcessTerminal) Stop() {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	t.clearKeyboardProtocolNegotiationBuffer()

	if t.clearProgressIntervalLocked() {
		t.writeLocked(terminalProgressClearSequence)
	}
	// Remove the status while stopped, for example after exit or while suspended; Start
	// reports it again.
	if t.programStatusSupported && t.programStatusSet {
		t.writeLocked(FormatProgramStatus(ProgramStatus{State: ProgramStatusClear}))
	}
	t.programStatusSupported = false
	t.programStatusQueryPending = false

	// Disable bracketed paste mode.
	t.writeLocked("\x1b[?2004l")

	shouldDisableKittyProtocol := t.keyboardProtocolPushed.Load() || t.kittyProtocolActive.Load()

	// Disable the Kitty keyboard protocol if not already done by DrainInput.
	if shouldDisableKittyProtocol {
		t.writeLocked("\x1b[<u")
		t.keyboardProtocolPushed.Store(false)
		t.kittyProtocolActive.Store(false)
		SetKittyProtocolActive(false)
	}
	t.disableModifyOtherKeysLocked()

	t.closed.Store(true)
	t.reader.mu.Lock()
	if t.reader.owner == t {
		t.reader.owner = nil
	}
	t.reader.mu.Unlock()
	t.setInputHandler(nil)
	stopResizeWatcher()

	// Normal stops drain protocol sequences before restoring raw mode. D200
	// permits graceful exit to restore raw mode after the output grace expires;
	// undelivered terminal protocol/display cleanup may then be lost at exit.
	t.flushWrites()
	// Release the idle writer; it does not outlive a stopped terminal.
	t.writesMu.Lock()
	t.writesCond.Broadcast()
	t.writesMu.Unlock()

	// Restore raw mode state. The stdin buffer is owned by the input consumer
	// (the loop) and is left alone here; the closed flag stops further input
	// processing, and the negotiation buffer/deadline were cleared above so no
	// stale fragment flushes after Stop.
	if t.wasRaw != nil {
		_ = term.Restore(int(t.stdin.Fd()), t.wasRaw)
		t.wasRaw = nil
	}
}

func (t *ProcessTerminal) disableModifyOtherKeysLocked() {
	if !t.modifyOtherKeysActive.Load() {
		return
	}
	t.writeLocked("\x1b[>4;0m")
	t.modifyOtherKeysActive.Store(false)
}

// terminalWrite is one queued write, or a whole coalescable frame.
type terminalWrite struct {
	data string
}

// writeLocked buffers data for the writer goroutine (see the writesMu
// comment). Inside a frame it accumulates into the frame buffer; otherwise it
// queues a durable write. It never touches the console, so a paused terminal
// cannot block the caller.
func (t *ProcessTerminal) writeLocked(data string) {
	if data == "" {
		return
	}
	t.writesMu.Lock()
	if t.writesFinishing {
		t.writesMu.Unlock()
		return
	}
	if t.frameDepth > 0 {
		t.frameBuf.WriteString(data)
		t.writesMu.Unlock()
		return
	}
	t.enqueueLocked(terminalWrite{data: data})
	t.writesMu.Unlock()
}

// enqueueLocked appends a write and starts the writer on first use.
func (t *ProcessTerminal) enqueueLocked(item terminalWrite) {
	if t.writesFinishing {
		return
	}
	t.writes = append(t.writes, item)
	t.queuedBytes += len(item.data)
	t.pendingWriteBytes.Store(int64(t.queuedBytes) + int64(t.inFlightBytes))
	if !t.writesStarted {
		t.writesStarted = true
		go t.writeLoop()
	}
	t.writesCond.Signal()
}

// BeginFrame opens a renderer paint; its writes accumulate in the frame buffer.
func (t *ProcessTerminal) BeginFrame() {
	t.writesMu.Lock()
	t.frameDepth++
	t.writesMu.Unlock()
}

// EndFrame commits the paint as one ordered write. Frames are never dropped:
// the screens are differential (each paint carries only what changed since the
// previous one), so a queued frame that is superseded is still needed to bring
// the terminal to the state the next diff was computed against. Dropping it
// lost the content (the startup trust prompt went missing this way).
func (t *ProcessTerminal) EndFrame() {
	t.writesMu.Lock()
	if t.frameDepth > 0 {
		t.frameDepth--
	}
	if t.frameDepth > 0 {
		t.writesMu.Unlock()
		return
	}
	data := t.frameBuf.String()
	t.frameBuf.Reset()
	if data == "" {
		t.flushDeferredHintsLocked()
		t.writesCond.Broadcast()
		t.writesMu.Unlock()
		return
	}
	t.enqueueLocked(terminalWrite{data: data})
	t.flushDeferredHintsLocked()
	t.writesCond.Broadcast()
	t.writesMu.Unlock()
}

// writeDirect writes one batch to the console. Only the writer goroutine calls
// it, so no other goroutine is ever blocked in a console write.
func (t *ProcessTerminal) writeDirect(data string) {
	if t.writeFn != nil {
		t.writeFn(data)
		return
	}
	_, _ = t.stdout.WriteString(data)
	if t.writeLogPath != "" {
		f, err := os.OpenFile(t.writeLogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			if err := f.Chmod(0o600); err == nil {
				_, _ = f.WriteString(data)
			}
			_ = f.Close()
		}
	}
}

// writeLoop drains the pending writes in order, joining each batch into one
// console write. A blocked console parks only this goroutine.
func (t *ProcessTerminal) writeLoop() {
	var batch strings.Builder
	for {
		t.writesMu.Lock()
		for len(t.writes) == 0 && !t.writesFinishing && !t.closed.Load() {
			t.writesCond.Wait()
		}
		if len(t.writes) == 0 {
			// Finished, or stopped with nothing left to write: the next
			// write after a restart starts a new writer.
			t.writesStarted = false
			t.writesMu.Unlock()
			return
		}
		batch.Reset()
		for _, item := range t.writes {
			batch.WriteString(item.data)
		}
		t.writes = nil
		t.inFlightBytes = t.queuedBytes
		t.queuedBytes = 0
		t.inFlight = true
		t.writesMu.Unlock()

		t.writeDirect(batch.String())

		t.writesMu.Lock()
		t.inFlight = false
		t.inFlightBytes = 0
		t.pendingWriteBytes.Store(int64(t.queuedBytes))
		t.flushDeferredHintsLocked()
		t.writesCond.Broadcast()
		t.writesMu.Unlock()
	}
}

// flushWrites waits for queued console delivery. Normal stops are lossless;
// D200 graceful-exit stops use the shared shutdown deadline instead.
func (t *ProcessTerminal) flushWrites() {
	t.writesMu.Lock()
	ctx := t.shutdownContext
	t.writesMu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if t.FlushWritesContext(ctx) != nil {
		t.shutdownTimedOut.Store(true)
	}
}

// FlushWritesContext waits for delivery or cancellation, without discarding
// committed bytes. It cannot interrupt a console syscall already in progress.
func (t *ProcessTerminal) FlushWritesContext(ctx context.Context) error {
	wake := context.AfterFunc(ctx, func() {
		t.writesMu.Lock()
		t.writesCond.Broadcast()
		t.writesMu.Unlock()
	})
	defer wake()
	t.writesMu.Lock()
	defer t.writesMu.Unlock()
	for len(t.writes) > 0 || t.inFlight {
		if err := ctx.Err(); err != nil {
			return err
		}
		t.writesCond.Wait()
	}
	return nil
}

// BeginShutdownOutput starts the graceful-exit budget once. Repeated calls
// share the same deadline, rather than giving each renderer stop a new budget.
func (t *ProcessTerminal) BeginShutdownOutput(timeout time.Duration) {
	t.writesMu.Lock()
	defer t.writesMu.Unlock()
	if t.shutdownContext == nil {
		t.shutdownContext, t.shutdownCancel = context.WithTimeout(context.Background(), timeout)
		t.deferredHints = [2]string{}
		t.writesCond.Broadcast()
	}
}

// ShutdownOutputComplete reports whether graceful output is still safe to add.
func (t *ProcessTerminal) ShutdownOutputComplete() bool {
	t.writesMu.Lock()
	ctx := t.shutdownContext
	finishing := t.writesFinishing
	t.writesMu.Unlock()
	return !finishing && !t.shutdownTimedOut.Load() && (ctx == nil || ctx.Err() == nil)
}

// WriteShutdownOutput adds an optional final hint to the FIFO and waits only
// for the remaining graceful-exit budget. Never write directly to stdout here.
// BeginShutdownOutput must precede this call.
func (t *ProcessTerminal) WriteShutdownOutput(text string) bool {
	if !t.ShutdownOutputComplete() {
		return false
	}
	t.Write(text)
	t.flushWrites()
	return t.ShutdownOutputComplete()
}

// FinishShutdownOutput closes permanent output admission. The writer drains
// retained bytes if the console recovers, then exits; it is never forcibly
// killed. Do not use this for temporary renderer stops or editor handoffs.
func (t *ProcessTerminal) FinishShutdownOutput() {
	t.writesMu.Lock()
	t.writesFinishing = true
	t.deferredHints = [2]string{}
	cancel := t.shutdownCancel
	t.writesCond.Broadcast()
	t.writesMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// PendingWriteBytes reports committed output still queued or in flight without
// taking a lock. Uncommitted frame bytes are excluded. D198: the interactive
// loop samples this before generating a new differential frame.
func (t *ProcessTerminal) PendingWriteBytes() int64 {
	return t.pendingWriteBytes.Load()
}

// WriteBacklog snapshots output bytes in the FIFO, the writer's current batch,
// and an uncommitted frame. ANSI sequences and UTF-8 count as bytes. The
// snapshot is O(1); it neither blocks on console I/O nor imposes an output
// limit. In-flight bytes remain counted until the writer completes the batch.
func (t *ProcessTerminal) WriteBacklog() (queuedBytes, inFlightBytes, frameBytes int) {
	t.writesMu.Lock()
	defer t.writesMu.Unlock()
	return t.queuedBytes, t.inFlightBytes, t.frameBuf.Len()
}

// FlushWrites waits for queued writes. It is unbounded normally, or uses the
// shared deadline during D200 graceful exit. The renderer calls it again after
// its post-stop hook so the alt-screen exit precedes any resume hint.
func (t *ProcessTerminal) FlushWrites() { t.flushWrites() }

// D202: optional, atomic off-loop payloads share the committed-output budget.
// Essential protocol writes and differential frames never wait for admission.
const maxOptionalOutputBytes = 256 * 1024

var ErrOptionalOutputTooLarge = errors.New("Optional terminal output exceeds 256 KiB admission limit")
var ErrTerminalOutputClosed = errors.New("Terminal output is closing")

// WriteOptionalContext waits before enqueueing one complete optional payload.
// It must only be called off the UI loop. A payload is never split across
// differential frames, and cancellation leaves committed output untouched.
func (t *ProcessTerminal) WriteOptionalContext(ctx context.Context, data string) error {
	if len(data) > maxOptionalOutputBytes {
		return ErrOptionalOutputTooLarge
	}
	wake := context.AfterFunc(ctx, func() {
		t.writesMu.Lock()
		t.writesCond.Broadcast()
		t.writesMu.Unlock()
	})
	defer wake()
	t.writesMu.Lock()
	defer t.writesMu.Unlock()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if t.writesFinishing || t.shutdownContext != nil {
			return ErrTerminalOutputClosed
		}
		if t.frameDepth == 0 && t.queuedBytes+t.inFlightBytes <= maxOptionalOutputBytes-len(data) {
			t.enqueueLocked(terminalWrite{data: data})
			return nil
		}
		t.writesCond.Wait()
	}
}

// Write writes output to the terminal.
func (t *ProcessTerminal) Write(data string) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	t.writeLocked(data)
}

// Columns returns the terminal width from the cache (see the cols/rows
// comment); it queries once if the cache has not been primed (Start does).
func (t *ProcessTerminal) Columns() int {
	if t.cols.Load() == 0 {
		t.refreshSize()
	}
	return int(t.cols.Load())
}

// Rows returns the terminal height from the cache.
func (t *ProcessTerminal) Rows() int {
	if t.rows.Load() == 0 {
		t.refreshSize()
	}
	return int(t.rows.Load())
}

// refreshSize queries the terminal size, stores it, and reports whether it
// changed. It is called at Start and by the resize watcher, never from the
// render path.
func (t *ProcessTerminal) refreshSize() bool {
	width, height := t.querySize()
	changed := int64(width) != t.cols.Load() || int64(height) != t.rows.Load()
	t.cols.Store(int64(width))
	t.rows.Store(int64(height))
	return changed
}

// querySize reads the terminal size, falling back to COLUMNS/LINES and then
// 80x24 (upstream's resolveTerminalSize defaults).
func (t *ProcessTerminal) querySize() (int, int) {
	width, height := 0, 0
	if t.sizeFn != nil {
		width, height = t.sizeFn()
	} else if w, h, err := term.GetSize(int(t.stdout.Fd())); err == nil {
		width, height = w, h
	}
	// terminal.ts:562-568 is `process.stdout.columns || Number(process.env.COLUMNS)
	// || 80` (and the same for LINES/24). Number() is wider than strconv.Atoi: it
	// accepts exponent form ("1e2"), surrounding whitespace and a fractional value,
	// whose truncation the int conversion then applies. Atoi rejected the first two
	// and rejected "2 " as well, so a user setting COLUMNS=1e2 got the 80x24 default.
	if width == 0 {
		if columns := jsnum.ToInt(jsNumberOrZero(os.Getenv("COLUMNS"))); columns != 0 {
			width = columns
		}
	}
	if height == 0 {
		if lines := jsnum.ToInt(jsNumberOrZero(os.Getenv("LINES"))); lines != 0 {
			height = lines
		}
	}
	if width == 0 {
		width = 80
	}
	if height == 0 {
		height = 24
	}
	return width, height
}

// MoveBy moves the cursor up (negative) or down (positive) by N lines.
func (t *ProcessTerminal) MoveBy(lines int) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if lines > 0 {
		t.writeLocked("\x1b[" + strconv.Itoa(lines) + "B")
	} else if lines < 0 {
		t.writeLocked("\x1b[" + strconv.Itoa(-lines) + "A")
	}
}

// HideCursor hides the cursor.
func (t *ProcessTerminal) HideCursor() {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	t.writeLocked("\x1b[?25l")
}

// ShowCursor shows the cursor.
func (t *ProcessTerminal) ShowCursor() {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	t.writeLocked("\x1b[?25h")
}

// ClearLine clears the current line.
func (t *ProcessTerminal) ClearLine() {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	t.writeLocked("\x1b[K")
}

// ClearFromCursor clears from the cursor to the end of the screen.
func (t *ProcessTerminal) ClearFromCursor() {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	t.writeLocked("\x1b[J")
}

// ClearScreen clears the entire screen and moves to (0,0).
func (t *ProcessTerminal) ClearScreen() {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	t.writeLocked("\x1b[2J\x1b[H")
}

// SetTitle sets the terminal window title, removing control characters (D290).
func (t *ProcessTerminal) SetTitle(title string) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	t.writeHintLocked(0, "\x1b]0;"+sanitizeTerminalTitle(title)+"\x07")
}

func sanitizeTerminalTitle(title string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, title)
}

// SetProgramStatus reports what the program is doing (OSC 7501). The report goes out only
// to a terminal that confirmed support, and the latest status is re-sent when support is
// confirmed or the terminal restarts (upstream setProgramStatus).
func (t *ProcessTerminal) SetProgramStatus(status ProgramStatus) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	t.programStatus = status
	t.programStatusSet = status.State != ProgramStatusClear
	if t.programStatusSupported {
		t.writeLocked(FormatProgramStatus(status))
	}
}

// handleProgramStatusReply records confirmed OSC 7501 support and reports the pending status.
func (t *ProcessTerminal) handleProgramStatusReply() {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if !t.programStatusQueryPending {
		return
	}
	t.programStatusQueryPending = false
	t.programStatusSupported = true
	t.writeProgramStatusLocked()
}

// writeProgramStatusLocked re-reports the latest status. The caller holds writeMu.
func (t *ProcessTerminal) writeProgramStatusLocked() {
	if t.programStatusSupported && t.programStatusSet {
		t.writeLocked(FormatProgramStatus(t.programStatus))
	}
}

// SetProgress drives the OSC 9;4 progress indicator; active shows an
// indeterminate progress with a keepalive.
func (t *ProcessTerminal) SetProgress(active bool) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if active {
		t.writeHintLocked(1, terminalProgressActiveSequence)
		if t.progressInterval == nil {
			t.progressInterval = time.NewTicker(terminalProgressKeepaliveMS * time.Millisecond)
			t.progressDone = make(chan struct{})
			go func(ticker *time.Ticker, done chan struct{}) {
				for {
					select {
					case <-done:
						return
					case <-ticker.C:
						t.writeMu.Lock()
						if t.progressInterval == ticker {
							t.writeHintLocked(1, terminalProgressActiveSequence)
						}
						t.writeMu.Unlock()
					}
				}
			}(t.progressInterval, t.progressDone)
		}
	} else {
		if t.clearProgressIntervalLocked() {
			t.writeLocked(terminalProgressClearSequence)
		}
	}
}

func (t *ProcessTerminal) clearProgressIntervalLocked() bool {
	t.writesMu.Lock()
	t.deferredHints[1] = ""
	t.writesMu.Unlock()
	if t.progressInterval == nil {
		return false
	}
	close(t.progressDone)
	t.progressInterval.Stop()
	t.progressInterval = nil
	t.progressDone = nil
	return true
}

// writeHintLocked is nonblocking admission for redundant metadata. The newest
// pending hint replaces only uncommitted state; accepted FIFO entries survive.
func (t *ProcessTerminal) writeHintLocked(kind int, data string) {
	t.writesMu.Lock()
	defer t.writesMu.Unlock()
	if t.writesFinishing || t.shutdownContext != nil {
		return
	}
	pending := t.queuedBytes + t.inFlightBytes
	if t.deferredHints[kind] != "" || (pending > 0 && pending > maxOptionalOutputBytes-len(data)) {
		t.deferredHints[kind] = data
		return
	}
	if t.frameDepth > 0 {
		t.frameBuf.WriteString(data)
		return
	}
	t.enqueueLocked(terminalWrite{data: data})
}

func (t *ProcessTerminal) flushDeferredHintsLocked() {
	if t.writesFinishing || t.shutdownContext != nil || t.frameDepth > 0 || t.queuedBytes+t.inFlightBytes > maxOptionalOutputBytes/2 {
		return
	}
	for kind, data := range t.deferredHints {
		if data != "" {
			t.deferredHints[kind] = ""
			t.enqueueLocked(terminalWrite{data: data})
		}
	}
}

// kittyFlagsOf extracts the flags of a Kitty keyboard-flags response.
func kittyFlagsOf(sequence string) (int, bool) {
	matches := negotiationKittyFlagsRE.FindStringSubmatch(sequence)
	if matches == nil {
		return 0, false
	}
	value, err := strconv.Atoi(matches[1])
	if err != nil {
		return 0, false
	}
	return value, true
}

// jsNumberOrZero is `Number(value)` for an environment string, with NaN folded to 0
// so the caller's `|| default` applies. jsnum.Number covers the accepted syntax: leading
// and trailing whitespace, a sign, exponent form, and a hex prefix.
func jsNumberOrZero(value string) float64 {
	number, ok := jsnum.Number(value)
	if !ok {
		return 0
	}
	return number
}
