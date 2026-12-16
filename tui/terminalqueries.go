package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of upstream TuiBase's terminal-color protocol: the OSC 11 background
// query, `CSI ? 997` color-scheme reports, listener registries and the
// `CSI ? 2031` notification toggle (D165). Pier's additional one-shot
// `CSI ? 996 n` query is a compatibility helper absent from pinned pi and not
// used by its interactive theme controller (D307).
//
// It is deliberately independent of the renderer: nothing here paints or
// dispatches input, the writer arrives as a one-method seam on each call, and the
// reply path is driven by ConsumeInput. The renderer holds one and forwards its
// own methods to it; tests drive the protocol with a fake writer alone.

// terminalQueryWriter is the write half of a terminal, and the seam the query
// protocol writes through.
type terminalQueryWriter interface {
	Write(data string)
}

// pendingOSC11Query is one in-flight OSC 11 query.
type pendingOSC11Query struct {
	settled bool
	result  chan osc11Result
}

type osc11Result struct {
	color RgbColor
	ok    bool
}

type colorSchemeListener struct {
	id       int
	listener func(TerminalColorScheme)
}

type backgroundListener struct {
	id       int
	listener func(RgbColor)
}

// terminalQueries owns the pending queries, reply registries and notification
// toggle. Listener registries belong to the owner loop; blocking query waits
// share their settlement bookkeeping with it through colorMu.
type terminalQueries struct {
	// started/stopped mirror the terminal's lifecycle: a notification toggle
	// requested before Start only flips the flag, and Start replays it once raw
	// mode is active, so the mode sequence is never echoed into the input stream
	// (the SSH-launch freeze, D165).
	started bool
	stopped bool
	notify  bool

	pendingOSC11Replies  int
	pendingOSC11Queries  []*pendingOSC11Query
	colorSchemeListeners []colorSchemeListener
	nextColorSchemeID    int
	backgroundListeners  []backgroundListener
	nextBackgroundID     int

	// colorMu guards query queues and settlement shared by blocking callers
	// and owner-loop input dispatch. Listener delivery stays outside it.
	colorMu                     sync.Mutex
	pendingTerminalColorQueries []*pendingTerminalColorQuery
	pendingColorSchemeQueries   []chan TerminalColorScheme
}

const (
	terminalPaletteSize     = 16
	terminalColorReplyCount = 2 + terminalPaletteSize
)

// terminalColorQuery asks for the default foreground (OSC 10), background
// (OSC 11) and all 16 palette colors (OSC 4), ended by a DA1 request that marks
// the end of the replies (upstream TERMINAL_COLOR_QUERY).
var terminalColorQuery = func() string {
	var b strings.Builder
	b.WriteString("\x1b]10;?\x07\x1b]11;?\x07")
	for index := range terminalPaletteSize {
		fmt.Fprintf(&b, "\x1b]4;%d;?\x07", index)
	}
	b.WriteString("\x1b[c")
	return b.String()
}()

// pendingTerminalColorQuery is one in-flight terminal-colors query.
type pendingTerminalColorQuery struct {
	foreground *RgbColor
	background *RgbColor
	palette    [terminalPaletteSize]*RgbColor
	replied    map[string]bool
	deliver    func(TerminalColors)
}

// OnBackgroundChange subscribes to OSC 11 background-color replies. The listener
// runs on the owner loop (input dispatch); registration happens during
// setup/teardown only, so the registry needs no lock.
func (q *terminalQueries) OnBackgroundChange(listener func(RgbColor)) func() {
	q.nextBackgroundID++
	id := q.nextBackgroundID
	q.backgroundListeners = append(q.backgroundListeners, backgroundListener{id: id, listener: listener})
	return func() {
		filtered := q.backgroundListeners[:0]
		for _, entry := range q.backgroundListeners {
			if entry.id != id {
				filtered = append(filtered, entry)
			}
		}
		q.backgroundListeners = filtered
	}
}

// OnColorSchemeChange subscribes to terminal color-scheme reports.
func (q *terminalQueries) OnColorSchemeChange(listener func(TerminalColorScheme)) func() {
	q.nextColorSchemeID++
	id := q.nextColorSchemeID
	q.colorSchemeListeners = append(q.colorSchemeListeners, colorSchemeListener{id: id, listener: listener})
	return func() {
		filtered := q.colorSchemeListeners[:0]
		for _, entry := range q.colorSchemeListeners {
			if entry.id != id {
				filtered = append(filtered, entry)
			}
		}
		q.colorSchemeListeners = filtered
	}
}

// RequestBackground writes the OSC 11 query and returns. It never blocks: the
// reply is delivered to the OnBackgroundChange listeners on the owner loop.
// Callers must invoke it only after the terminal is in raw mode and the input
// reader is live, so the reply is dispatched rather than echoed (D165).
func (q *terminalQueries) RequestBackground(writer terminalQueryWriter) {
	if writer == nil || q.stopped {
		return
	}
	writer.Write("\x1b]11;?\x07")
}

// QueryBackground queries the terminal's background color with OSC 11. It returns
// ok=false on timeout or an unparsable reply.
func (q *terminalQueries) QueryBackground(writer terminalQueryWriter, timeoutMS int) (RgbColor, bool) {
	if writer == nil {
		// Nothing to write to, so no reply can arrive. The pending list pairs
		// replies with waiters in order, so registering here would leave a
		// phantom waiter that takes the next real OSC 11 reply.
		return RgbColor{}, false
	}
	query := &pendingOSC11Query{result: make(chan osc11Result, 1)}
	q.colorMu.Lock()
	q.pendingOSC11Queries = append(q.pendingOSC11Queries, query)
	q.pendingOSC11Replies++
	q.colorMu.Unlock()
	writer.Write("\x1b]11;?\x07")

	timer := time.NewTimer(jsnum.TimeoutDuration(int64(timeoutMS)))
	defer timer.Stop()
	select {
	case result := <-query.result:
		return result.color, result.ok
	case <-timer.C:
		// Drop the dead waiter: leaving it in the queue let a later reply be
		// handed to it and discarded, so the query that asked for that reply
		// never settled and the queue stayed one entry ahead of the terminal
		// (D669).
		q.colorMu.Lock()
		query.settled = true
		q.pendingOSC11Queries = removeBackgroundQuery(q.pendingOSC11Queries, query)
		q.colorMu.Unlock()
		return RgbColor{}, false
	}
}

// removeBackgroundQuery unlinks a dead waiter. The caller holds colorMu.
func removeBackgroundQuery(queue []*pendingOSC11Query, query *pendingOSC11Query) []*pendingOSC11Query {
	for index, entry := range queue {
		if entry == query {
			return slices.Delete(queue, index, index+1)
		}
	}
	return queue
}

// TerminalColorWait blocks until a color query started by BeginTerminalColors
// resolves or times out, and returns the reported colors (empty or partial on
// timeout). Run it off the owner loop: the terminal's reply is dispatched on the
// loop, so a wait on the loop can never observe it.
type TerminalColorWait func(timeoutMS int, onLateReply func(TerminalColors)) TerminalColors

// BeginTerminalColors registers and writes the palette query. It must run on the
// owner loop: the write is a terminal write and the reply is dispatched on the
// same loop. It returns a wait function to run off the loop (see
// TerminalColorWait), and false when the terminal is stopped.
func (q *terminalQueries) BeginTerminalColors(writer terminalQueryWriter) (TerminalColorWait, bool) {
	if q.stopped {
		return nil, false
	}
	query := &pendingTerminalColorQuery{palette: [terminalPaletteSize]*RgbColor{}, replied: map[string]bool{}}
	result := make(chan TerminalColors, 1)
	query.deliver = func(colors TerminalColors) {
		select {
		case result <- colors:
		default:
		}
	}
	q.colorMu.Lock()
	q.pendingTerminalColorQueries = append(q.pendingTerminalColorQueries, query)
	q.colorMu.Unlock()
	if writer != nil {
		writer.Write(terminalColorQuery)
	}
	return func(timeoutMS int, onLateReply func(TerminalColors)) TerminalColors {
		timer := time.NewTimer(jsnum.TimeoutDuration(int64(timeoutMS)))
		defer timer.Stop()
		select {
		case colors := <-result:
			return colors
		case <-timer.C:
			q.colorMu.Lock()
			if query.deliver == nil {
				// All replies completed the query before this timeout acquired
				// the lock. Return the completed delivery instead of registering
				// onLateReply on an already-settled query.
				q.colorMu.Unlock()
				return <-result
			}
			query.deliver = onLateReply
			colors := terminalColorQueryResult(query)
			q.colorMu.Unlock()
			return colors
		}
	}, true
}

// QueryTerminalColors queries the terminal's default foreground and background
// and its 16-color palette in one write. It resolves when the DA1 reply or every
// color reply arrives, or after timeoutMS; replies that arrive later go to
// onLateReply (upstream queryTerminalColors). The wait blocks the caller, so on
// the owner loop it can never dispatch its own reply and always times out; use
// BeginTerminalColors to wait off the loop.
func (q *terminalQueries) QueryTerminalColors(writer terminalQueryWriter, timeoutMS int, onLateReply func(TerminalColors)) TerminalColors {
	wait, ok := q.BeginTerminalColors(writer)
	if !ok {
		return TerminalColors{}
	}
	return wait(timeoutMS, onLateReply)
}

// consumeTerminalColorResponse routes a color reply or DA1 to the oldest pending
// terminal-colors query.
func (q *terminalQueries) consumeTerminalColorResponse(data string) bool {
	var deliver func()
	q.colorMu.Lock()
	defer func() {
		q.colorMu.Unlock()
		if deliver != nil {
			deliver()
		}
	}()
	if len(q.pendingTerminalColorQueries) == 0 {
		return false
	}
	query := q.pendingTerminalColorQueries[0]
	if deviceAttributesResponsePattern.MatchString(data) {
		q.pendingTerminalColorQueries = q.pendingTerminalColorQueries[1:]
		deliver = q.completeTerminalColorQueryLocked(query)
		return true
	}
	response, ok := ParseOscColorResponse(data)
	if !ok {
		return false
	}
	key := "palette:" + strconv.Itoa(response.Target.Index)
	switch {
	case response.Target.Foreground:
		key = "foreground"
	case response.Target.Background:
		key = "background"
	}
	if query.deliver == nil || query.replied[key] {
		return true
	}
	query.replied[key] = true
	switch {
	case response.Target.Foreground:
		query.foreground = terminalColorResponseRGB(response)
	case response.Target.Background:
		query.background = terminalColorResponseRGB(response)
	case response.Target.Index >= 0 && response.Target.Index < terminalPaletteSize:
		query.palette[response.Target.Index] = terminalColorResponseRGB(response)
	}
	if len(query.replied) == terminalColorReplyCount {
		deliver = q.completeTerminalColorQueryLocked(query)
	}
	return true
}

func terminalColorResponseRGB(response OscColorResponse) *RgbColor {
	if !response.HasRGB {
		return nil
	}
	color := response.RGB
	return &color
}

func terminalColorQueryResult(query *pendingTerminalColorQuery) TerminalColors {
	colors := TerminalColors{Foreground: query.foreground, Background: query.background}
	palette := make([]RgbColor, 0, terminalPaletteSize)
	for _, color := range query.palette {
		if color == nil {
			return colors
		}
		palette = append(palette, *color)
	}
	colors.Palette = palette
	return colors
}

func (q *terminalQueries) completeTerminalColorQueryLocked(query *pendingTerminalColorQuery) func() {
	deliver := query.deliver
	query.deliver = nil
	if deliver == nil {
		return nil
	}
	colors := terminalColorQueryResult(query)
	return func() { deliver(colors) }
}

// QueryColorScheme queries the terminal's color-scheme preference with DSR
// (`CSI ? 996 n`; local compatibility helper, D307).
func (q *terminalQueries) QueryColorScheme(writer terminalQueryWriter, timeoutMS int) (TerminalColorScheme, bool) {
	results := make(chan TerminalColorScheme, 1)
	q.colorMu.Lock()
	q.pendingColorSchemeQueries = append(q.pendingColorSchemeQueries, results)
	q.colorMu.Unlock()
	defer func() {
		q.colorMu.Lock()
		for index, pending := range q.pendingColorSchemeQueries {
			if pending == results {
				q.pendingColorSchemeQueries = slices.Delete(q.pendingColorSchemeQueries, index, index+1)
				break
			}
		}
		q.colorMu.Unlock()
	}()
	if writer == nil {
		return "", false
	}
	writer.Write("\x1b[?996n")

	timer := time.NewTimer(jsnum.TimeoutDuration(int64(timeoutMS)))
	defer timer.Stop()
	select {
	case scheme := <-results:
		return scheme, true
	case <-timer.C:
		return "", false
	}
}

// SetNotify enables the `CSI ? 2031` notifications.
func (q *terminalQueries) SetNotify(writer terminalQueryWriter, enabled bool) {
	if q.notify == enabled {
		return
	}
	q.notify = enabled
	// Before the terminal is started the request only flips the flag: Start
	// replays it once raw mode is active, so the sequence is never echoed into
	// the input stream (the SSH-launch freeze).
	if !q.started {
		return
	}
	if q.stopped || writer == nil {
		return
	}
	if enabled {
		writer.Write("\x1b[?2031h")
	} else {
		writer.Write("\x1b[?2031l")
	}
}

// QueryCellSize asks the terminal for its cell size in pixels (CSI 16 t). It is
// skipped when the terminal cannot render inline images, the only consumer of
// the answer.
func (q *terminalQueries) QueryCellSize(writer terminalQueryWriter) {
	if GetTerminalCapabilities().Images == "" {
		return
	}
	if writer != nil {
		writer.Write("\x1b[16t")
	}
}

// NotifyOnStart replays a notification toggle requested before the terminal was
// started, and marks it started.
func (q *terminalQueries) NotifyOnStart(writer terminalQueryWriter) {
	q.started = true
	q.stopped = false
	if q.notify && writer != nil {
		writer.Write("\x1b[?2031h")
	}
}

// NotifyEnabled reports whether the `CSI ? 2031` notifications are on, for the
// exit restore that cannot go through NotifyOnStop.
func (q *terminalQueries) NotifyEnabled() bool { return q.notify }

// NotifyOnStop disables an enabled notification and marks the terminal stopped,
// retaining the desired notification setting for the next Start.
func (q *terminalQueries) NotifyOnStop(writer terminalQueryWriter) {
	started := q.started
	q.started = false
	q.stopped = true
	if started && q.notify {
		if writer != nil {
			writer.Write("\x1b[?2031l")
		}
	}
}

// ConsumeInput resolves an OSC 11 reply or a color-scheme report out of the input
// stream, reporting whether it consumed it. An OSC 11 reply is never user input,
// so it is consumed even when no query is pending; otherwise a proactive probe's
// reply would leak into the editor.
func (q *terminalQueries) ConsumeInput(data string) bool {
	if q.consumeTerminalColorResponse(data) {
		// The combined color query records OSC 11, but the background probe is
		// an independent consumer and must still receive that same late reply.
		if IsOsc11BackgroundColorResponse(data) {
			q.resolveBackgroundResponse(data)
		}
		return true
	}
	if IsOsc11BackgroundColorResponse(data) {
		q.resolveBackgroundResponse(data)
		return true
	}
	scheme, ok := ParseTerminalColorSchemeReport(data)
	if !ok {
		return false
	}
	q.colorMu.Lock()
	pending := q.pendingColorSchemeQueries
	q.pendingColorSchemeQueries = nil
	q.colorMu.Unlock()
	listeners := append([]colorSchemeListener{}, q.colorSchemeListeners...)
	for _, entry := range listeners {
		entry.listener(scheme)
	}
	for _, result := range pending {
		result <- scheme
	}
	return true
}

// resolveBackgroundResponse resolves the oldest pending OSC 11 query and notifies
// the background listeners.
func (q *terminalQueries) resolveBackgroundResponse(data string) {
	color, ok := ParseOsc11BackgroundColor(data)

	q.colorMu.Lock()
	if q.pendingOSC11Replies > 0 {
		q.pendingOSC11Replies--
		// Skip waiters whose timeout already expired, so a reply always reaches
		// the query that is still listening (D669).
		var query *pendingOSC11Query
		for len(q.pendingOSC11Queries) > 0 {
			head := q.pendingOSC11Queries[0]
			q.pendingOSC11Queries = q.pendingOSC11Queries[1:]
			if !head.settled {
				query = head
				break
			}
		}
		if query != nil && !query.settled {
			query.settled = true
			select {
			case query.result <- osc11Result{color: color, ok: ok}:
			default:
			}
		}
	}
	q.colorMu.Unlock()

	if ok && len(q.backgroundListeners) > 0 {
		listeners := append([]backgroundListener{}, q.backgroundListeners...)
		for _, entry := range listeners {
			entry.listener(color)
		}
	}
}
