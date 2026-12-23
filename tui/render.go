package tui

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Port of the renderer base (src/tui.ts TuiBase): focus, the overlay stack,
// input routing, the differential-render scheduling, and the shared render
// pipeline helpers (overlay compositing, line resets, cursor extraction).
//
// Upstream's TuiBase declares an abstract doRender() implemented by
// TuiMainScreen/TuiAltScreen. Go has no abstract methods, so Renderer carries a
// DoRender hook that the concrete screen constructor sets (divergence D44).
// Input, rendering and UI mutation share the owner goroutine. There
// is no internal render timer; postMu protects only the off-loop callback
// handoff, not renderer or component state.

// Terminal is the terminal abstraction used by the renderer (see
// src/terminal.ts). Getters are methods in Go. The concrete
// ProcessTerminal lands with the terminal port.
type Terminal interface {
	// Start starts the terminal with input and resize handlers.
	Start(onInput func(data string), onResize func())
	// Stop restores the terminal state.
	Stop()
	// RestoreOnExit writes the mode resets for an exit path that never called
	// Stop. before and after come from the renderer (cursor, color-scheme
	// notifications, alternate screen); the terminal adds its own protocol
	// resets between them and writes the whole sequence synchronously, because
	// the write queue's goroutine may already be gone.
	RestoreOnExit(before, after string)
	// DrainInput drains stdin before exiting.
	DrainInput(maxMs int, idleMs int) error
	// Write writes output to the terminal.
	Write(data string)
	// Columns and Rows are the current terminal dimensions.
	Columns() int
	Rows() int
	// KittyProtocolActive reports whether the Kitty keyboard protocol is active.
	KittyProtocolActive() bool
	// MoveBy moves the cursor up (negative) or down (positive) by N lines.
	MoveBy(lines int)
	HideCursor()
	ShowCursor()
	ClearLine()
	ClearFromCursor()
	ClearScreen()
	SetTitle(title string)
	// SetProgress drives the OSC 9;4 progress indicator.
	SetProgress(active bool)
	// SetProgramStatus reports what the program is doing (OSC 7501); it goes out only to a
	// terminal that confirmed support.
	SetProgramStatus(status ProgramStatus)
}

// TuiInputListenerResult is a listener's verdict on an input chunk.
type TuiInputListenerResult struct {
	Consume bool
	Data    string
	HasData bool
}

// TuiInputListener observes input before it reaches the focused component.
type TuiInputListener func(data string) TuiInputListenerResult

// TuiStopOptions configures Stop.
type TuiStopOptions struct {
	// PreserveScreen leaves renderer output in place for another TUI taking
	// over the same terminal.
	PreserveScreen bool
}

type renderedOverlayLayout struct {
	entry  *overlayEntry
	row    int
	col    int
	width  int
	height int
}

// OverlayHandle controls an overlay's visibility.
type OverlayHandle interface {
	// Hide permanently removes the overlay (it cannot be shown again).
	Hide()
	SetHidden(hidden bool)
	IsHidden() bool
	Focus()
	Unfocus(target Component, hasTarget bool)
	IsFocused() bool
	GetBounds() (OverlayBounds, bool)
}

// overlayFocusRestoreState models upstream's inactive|eligible|blocked union.

// Renderer is the base for the terminal screens.
type Renderer struct {
	Container

	Terminal           Terminal
	OnDebug            func()
	ShowHardwareCursor bool
	// OnShowHardwareCursorChange runs after the setting actually changes. The
	// main screen drops its row reuse, because the setting changes how fake
	// cursors resolve (pi v1.10.0 c4c99adbc).
	OnShowHardwareCursorChange func()
	ClearOnShrink              bool

	// DoRender is the screen-specific render implementation.
	DoRender func()
	// Lifecycle hooks (see the OnBeforeTerminalStart comment above).
	OnBeforeTerminalStart func()
	OnAfterTerminalStart  func()
	OnBeforeTerminalStop  func(options TuiStopOptions)
	OnAfterTerminalStop   func(options TuiStopOptions)
	OnResetRenderState    func()
	// OnAnimationFrame lets the screen itself animate. The walk starts at the
	// mounted roots, and the screen is the renderer rather than a child, so a
	// screen-level deadline (a flash expiry, a held selection drag) would
	// otherwise never be evaluated; upstream's TuiBase owns those timers.
	OnAnimationFrame func(now time.Time) (bool, time.Duration)
	// MountedRoots overrides the roots used by mount checks and Invalidate
	// (upstream's getMountedRoots override).
	MountedRoots func() []Component
	// MatchesDebugKey matches the global debug key (Shift+Ctrl+D). Nil leaves
	// the debug key disabled; the keys.ts port supplies it.
	MatchesDebugKey func(data string) bool
	// KeyReleaseDetector reports Kitty key-release events (keys.go).
	KeyReleaseDetector func(data string) bool

	// LogDirectory, when set, enables debug/crash logs.
	LogDirectory string

	// The overlay stack and its focus-restore state machine live in
	// overlaystack.go; the renderer keeps the public overlay surface as
	// delegators and owns the painted overlay layouts.
	overlays *overlayStack
	// renderedOverlayLayouts is the paint-time layout of the visible overlays,
	// used for overlay hit-testing and GetBounds.
	renderedOverlayLayouts []renderedOverlayLayout
	inputListeners         []TuiInputListener
	// postMu guards the posted-callback queue: Post is called from off-loop
	// goroutines (loaders, watchers) and drained by the owner's render pass
	// (queue serialization only — no UI state under the lock).
	postMu sync.Mutex
	posted []func()
	// animationTicks is when each animating component was last ticked. The
	// animation walk runs on every paint (a paint can change animation state,
	// D164), but a component must only be ticked once per own delay: ticking it
	// on every paint invalidates—and rebuilds—the whole subtree of every running
	// tool (ToolExecutionComponent.Invalidate -> updateDisplay re-wraps the tool's
	// entire output), which made scrolling a large session laggy.
	animationTicks map[Component]time.Time
	// animationAnimators caches the mounted animators and animationRevision the
	// structural revision they were collected at, so a paint reuses the walk.
	animationAnimators []Component
	animationRevision  uint64
	animationWalkedAt  time.Time
	stopped            atomic.Bool
	started            atomic.Bool

	fullRedrawCount int

	// terminal color queries: the OSC 11 probe, the color-scheme reports and the
	// `CSI ? 2031` toggle belong to the terminalQueries module; this renderer
	// forwards its public methods to it (port of the TuiBase query surface).
	queries terminalQueries

	clock func() time.Time

	// loopInput/loopResize, when set, receive terminal input and resize
	// notifications instead of the renderer dispatching them inline: the owner
	// (the interactive UI loop) calls HandleTerminalInput and renders (stage 3).
	loopInput  func(string)
	loopResize func()

	// renderTicks receives render requests (capacity 1, so bursts coalesce):
	// the owner renders on its own goroutine (there is no internal
	// render timer — input and paints share the owner goroutine).
	renderTicks chan struct{}
	// renderRequest records what the coalesced tick asks for: a content change
	// is measured for frame pacing, while a view-only change (a scroll or
	// selection) renders at the minimum interval and is not measured.
	renderRequest atomic.Uint32
	// renderCount counts completed paints (test seam for coalescing).
	renderCount atomic.Int64
}

// NewRenderer creates a renderer rooted at the given terminal.
func NewRenderer(terminal Terminal) *Renderer {
	renderer := &Renderer{
		Terminal:           terminal,
		KeyReleaseDetector: IsKeyRelease,
		clock:              time.Now,
		renderTicks:        make(chan struct{}, 1),
	}
	renderer.overlays = newOverlayStack(renderer)
	return renderer
}

// FullRedraws returns the number of full redraws performed.
func (t *Renderer) FullRedraws() int { return t.fullRedrawCount }

// GetFocusedComponent returns the component with keyboard focus.
func (t *Renderer) GetFocusedComponent() Component {
	return t.overlays.Focused()
}

// GetShowHardwareCursor reports whether the hardware cursor is enabled.
func (t *Renderer) GetShowHardwareCursor() bool {
	return t.ShowHardwareCursor
}

// SetShowHardwareCursor toggles the hardware cursor.
func (t *Renderer) SetShowHardwareCursor(enabled bool) {
	if t.ShowHardwareCursor == enabled {
		return
	}
	t.ShowHardwareCursor = enabled
	if t.OnShowHardwareCursorChange != nil {
		t.OnShowHardwareCursorChange()
	}
	if !enabled {
		t.hideTerminalCursor()
	}
	t.requestRender()
}

// GetClearOnShrink reports whether empty rows are cleared when content shrinks.
func (t *Renderer) GetClearOnShrink() bool {
	return t.ClearOnShrink
}

// SetClearOnShrink sets the shrink behaviour.
func (t *Renderer) SetClearOnShrink(enabled bool) {
	t.ClearOnShrink = enabled
}

// Invalidate invalidates all mounted roots and overlays.
func (t *Renderer) Invalidate() {
	for _, root := range t.GetMountedRoots() {
		root.Invalidate()
	}
	for _, overlay := range t.overlays.Entries() {
		overlay.component.Invalidate()
	}
}

// GetMountedRoots returns the mounted root components. Renderer state is
// owner-goroutine-only; workers must marshal changes through Post.
func (t *Renderer) GetMountedRoots() []Component {
	if t.MountedRoots != nil {
		return t.MountedRoots()
	}
	return t.Children
}

// RawChildren returns the renderer's children regardless of the mounted-roots
// override (the fullscreen renderer's layout root is not a child). Upstream
// always manipulates `children` directly (switchTuiMode's
// `[...previousUi.children]`).
func (t *Renderer) RawChildren() []Component {
	return t.Children
}

// NextAnimation reports whether anything animates and how long until its next
// frame. Components own no timers: the owner renders and asks again (stage 4).
// The screen's own frame counts too: a flash deadline and a held selection drag
// belong to the screen, which is the renderer rather than a mounted child.
func (t *Renderer) NextAnimation() (bool, time.Duration) {
	now := t.clock()
	if t.animationTicks == nil {
		t.animationTicks = map[Component]time.Time{}
	}
	// The walk visits every mounted component, and a paint invalidates the
	// cached scan, so this used to re-walk the whole tree on every paint. Cache
	// the animator list and re-walk only when the tree structure changed (or
	// the box expired, to catch a component that started animating without a
	// structural change).
	revision := AnimationTreeRevision()
	if t.animationAnimators == nil || t.animationRevision != revision || now.Sub(t.animationWalkedAt) >= animationWalkBox {
		t.animationAnimators = collectAnimators(t.GetMountedRoots())
		t.animationRevision = revision
		t.animationWalkedAt = now
	}
	want, delay := evaluateAnimators(t.animationAnimators, now, t.animationTicks)
	if t.OnAnimationFrame != nil {
		screenWant, screenDelay := t.OnAnimationFrame(now)
		if screenWant && (!want || screenDelay < delay) {
			want, delay = true, screenDelay
		}
	}
	return want, delay
}

// animationWalkBox bounds how long the cached animator list is trusted.
const animationWalkBox = time.Second

// nextAnimationForTicked walks and ticks (the uncached path tests use).
func nextAnimationForTicked(components []Component, now time.Time, ticks map[Component]time.Time) (bool, time.Duration) {
	return evaluateAnimators(collectAnimators(components), now, ticks)
}

// collectAnimators gathers the mounted animators in tree order.
func collectAnimators(components []Component) []Component {
	var animators []Component
	var walk func(component Component)
	walk = func(component Component) {
		if component == nil {
			return
		}
		if _, ok := component.(Animator); ok {
			animators = append(animators, component)
		}
		if holder, ok := component.(childrenHolder); ok {
			for _, child := range holder.childComponents() {
				walk(child)
			}
		}
	}
	for _, component := range components {
		walk(component)
	}
	return animators
}

// evaluateAnimators applies the per-delay tick gate to an animator list.
func evaluateAnimators(animators []Component, now time.Time, ticks map[Component]time.Time) (bool, time.Duration) {
	var (
		needs bool
		best  time.Duration
	)
	for _, component := range animators {
		animator, ok := component.(Animator)
		if !ok {
			continue
		}
		want, delay := animator.AnimationFrame(now)
		if !want {
			continue
		}
		// Asking for a frame invalidates what animates. Upstream's per-call
		// setInterval calls context.invalidate(), and the invalidate is the
		// half that matters: a revision-carrying wrapper around clock-driven
		// content changes without any Invalidate firing, so a parent comparing
		// revisions concludes "unchanged" and serves its previous frame — a
		// frozen elapsed label on a tool nothing else invalidates.
		//
		// The tick is gated by the component's own delay: ticking on every
		// paint rebuilt every running tool's whole subtree each frame (the
		// scroll-lag bug).
		if delay <= 0 {
			delay = time.Millisecond
		}
		// A non-isComparable component cannot key the tick map (see
		// componentComparable); it animates without the delay bookkeeping.
		isComparable := componentComparable(component)
		ticked, hasTicked := time.Time{}, false
		if isComparable {
			ticked, hasTicked = ticks[component]
		}
		if !hasTicked || now.Sub(ticked) >= delay {
			// A ticker can narrow the tick to its own revision; a plain
			// animator is invalidated (its descendants re-render).
			if ticker, ok := component.(AnimationTicker); ok {
				ticker.AnimationTick()
			} else {
				component.Invalidate()
			}
			if ticks != nil && isComparable {
				ticks[component] = now
			}
		}
		if !needs || delay < best {
			needs, best = true, delay
		}
	}
	// Drop the tick entries for components no longer mounted, so a long
	// session does not accumulate one per tool ever rendered.
	if ticks != nil {
		present := make(map[Component]bool, len(animators))
		for _, animator := range animators {
			if componentComparable(animator) {
				present[animator] = true
			}
		}
		for component := range ticks {
			if !present[component] {
				delete(ticks, component)
			}
		}
	}
	return needs, best
}

// Start starts the terminal and requests the first render.
func (t *Renderer) Start() {
	t.stopped.Store(false)
	t.started.Store(true)
	loopInput, loopResize := t.loopInput, t.loopResize
	if t.OnBeforeTerminalStart != nil {
		t.OnBeforeTerminalStart()
	}
	if loopInput != nil {
		// Loop mode (stage 3): the owner dispatches input and renders.
		t.Terminal.Start(loopInput, loopResize)
	} else {
		t.Terminal.Start(func(data string) { t.HandleTerminalInput(data) }, func() { t.RequestRender(false) })
	}
	if t.OnAfterTerminalStart != nil {
		t.OnAfterTerminalStart()
	}
	t.Terminal.HideCursor()
	// A color-scheme notification toggle requested before Start only flips the
	// flag; replay it now, after the terminal is in raw mode, so the mode sequence
	// is not echoed into the input stream.
	t.queries.NotifyOnStart(t.Terminal)
	t.queries.QueryCellSize(t.Terminal)
	t.RequestRender(false)
}

// RestoreOnExit restores the terminal modes for an exit path that skipped Stop,
// such as a panic or a direct exit (upstream TuiBase.exitRestoreHandler, v1.4.0
// 9df819de3). A hard kill runs no Go code and cannot be covered.
func (t *Renderer) RestoreOnExit() {
	if t.stopped.Load() {
		return
	}
	if t.Terminal == nil {
		return
	}
	t.Terminal.RestoreOnExit(t.exitRestorePrefix(), t.exitRestoreSuffix())
}

// exitRestorePrefix is written before the terminal's own resets: color-scheme
// notifications off when they were on, then the cursor shown again.
func (t *Renderer) exitRestorePrefix() string {
	prefix := ""
	if t.queries.NotifyEnabled() {
		prefix = "\x1b[?2031l"
	}
	return prefix + "\x1b[?25h"
}

// exitRestoreSuffix is written after the terminal's own resets. The main screen
// owns nothing beyond them.
func (t *Renderer) exitRestoreSuffix() string { return "" }

// Stop stops the renderer and restores the terminal.
func (t *Renderer) Stop(options TuiStopOptions) {
	t.stopped.Store(true)
	t.started.Store(false)
	// Disables the `CSI ? 2031` notifications if they were on.
	t.queries.NotifyOnStop(t.Terminal)
	if t.OnBeforeTerminalStop != nil {
		t.OnBeforeTerminalStop(options)
	}
	t.Terminal.ShowCursor()
	t.Terminal.Stop()
	if t.OnAfterTerminalStop != nil {
		t.OnAfterTerminalStop(options)
	}
	// The post-stop hook can enqueue the alt-screen exit; flush it before
	// returning. A caller that then writes to stdout (the resume hint) is a
	// direct synchronous write, so it races the async writer otherwise and the
	// hint lands on the still-active alt screen, mangled into the last frame.
	if flusher, ok := t.Terminal.(interface{ FlushWrites() }); ok {
		flusher.FlushWrites()
	}
}

// Hooks for the concrete screens (upstream's protected lifecycle methods are
// overridable; Go uses function fields: D44).
//
// OnBeforeTerminalStart func()
// OnAfterTerminalStart  func()
// OnBeforeTerminalStop  func(options TuiStopOptions)
// OnAfterTerminalStop   func(options TuiStopOptions)
// OnResetRenderState    func()

// AddInputListener registers an input listener and returns a removal function.
func (t *Renderer) AddInputListener(listener TuiInputListener) func() {
	t.inputListeners = append(t.inputListeners, listener)
	return func() { t.RemoveInputListener(listener) }
}

// RemoveInputListener removes an input listener. Go function values are not
// comparable, so listeners are identified by their code pointer (upstream's
// Set.remove compares object identity: divergence D47).
func (t *Renderer) RemoveInputListener(listener TuiInputListener) {
	target := reflect.ValueOf(listener).Pointer()
	for i := range t.inputListeners {
		if reflect.ValueOf(t.inputListeners[i]).Pointer() == target {
			t.inputListeners = append(t.inputListeners[:i], t.inputListeners[i+1:]...)
			return
		}
	}
}

// RenderTicks returns the render-request channel created at construction.
func (t *Renderer) RenderTicks() <-chan struct{} {
	return t.renderTicks
}

const (
	renderRequestContent uint32 = 1 << iota
	renderRequestView
)

// RequestViewRender requests a frame for a change that leaves component output
// unchanged, such as a scroll position (pi v1.11.0 daedfce41 requestViewRender).
// It renders at the minimum interval, also when expensive content frames are
// spaced out.
func (t *Renderer) RequestViewRender() {
	t.renderRequest.Or(renderRequestView)
	t.signalRender()
}

// TakeRenderRequest consumes the pending request flags for the owner loop.
func (t *Renderer) TakeRenderRequest() (content, view bool) {
	bits := t.renderRequest.Swap(0)
	return bits&renderRequestContent != 0, bits&renderRequestView != 0
}

func (t *Renderer) signalContentRender() {
	t.renderRequest.Or(renderRequestContent)
	t.signalRender()
}

// RenderCount reports completed paints (test seam).
func (t *Renderer) RenderCount() int64 { return t.renderCount.Load() }

// signalRender coalesces a render request onto the tick channel.
func (t *Renderer) signalRender() {
	if t.renderTicks == nil {
		return
	}
	select {
	case t.renderTicks <- struct{}{}:
	default:
	}
}

// RenderNow paints immediately.
func (t *Renderer) RenderNow(force bool) {
	if force {
		t.resetRenderState()
	}
	t.doRender()
}

// EnableLoopInput routes terminal input and resize notifications to the given
// sinks instead of dispatching them inline; the owner must call
// HandleTerminalInput and render. Call before Start (stage 3).
func (t *Renderer) EnableLoopInput(onInput func(string), onResize func()) {
	t.loopInput = onInput
	t.loopResize = onResize
}

// RequestRender requests a paint. With a tick channel the request coalesces
// onto it and the owner paints (no internal timer, no throttling). A forced
// request first resets the screen's differential state (upstream
// requestRender(force), tui.ts:1033), so a caller that returns to a terminal
// whose frame baseline is stale repaints the whole screen.
func (t *Renderer) RequestRender(force bool) {
	if force {
		t.resetRenderState()
	}
	t.signalContentRender()
}

// requestRender is RequestRender for internal callers, which never force.
func (t *Renderer) requestRender() {
	t.RequestRender(false)
}

// resetRenderState invokes the screen's reset hook.
func (t *Renderer) resetRenderState() {
	if t.OnResetRenderState != nil {
		t.OnResetRenderState()
	}
}

func (t *Renderer) doRender() {
	t.drainPosted()
	if coalescer, ok := t.Terminal.(frameCoalescer); ok {
		coalescer.BeginFrame()
		defer coalescer.EndFrame()
	}
	if t.DoRender != nil {
		t.DoRender()
	}
	t.renderCount.Add(1)
}

// frameCoalescer is implemented by terminals whose writes run off the caller
// (ProcessTerminal): the renderer brackets a paint so the paint's writes are
// submitted as one ordered batch. Frames are not dropped (the screens are
// differential; see ProcessTerminal.EndFrame).
type frameCoalescer interface {
	BeginFrame()
	EndFrame()
}

// Post schedules fn to run on the UI side: drained at the next render pass,
// serialized with renders and input handling by the owner goroutine. The
// queue itself takes postMu (Post is called from off-loop goroutines).
// Callbacks may call back into the renderer (RequestRender/SetFocus are
// fine) but must not call RenderNow or Stop.
func (t *Renderer) Post(fn func()) {
	t.postMu.Lock()
	t.posted = append(t.posted, fn)
	t.postMu.Unlock()
	t.requestRender()
}

// drainPosted runs queued callbacks. Looping
// covers callbacks that post more work.
func (t *Renderer) drainPosted() {
	for {
		t.postMu.Lock()
		pending := t.posted
		t.posted = nil
		t.postMu.Unlock()
		if len(pending) == 0 {
			return
		}
		for _, fn := range pending {
			fn()
		}
	}
}

// OnTerminalBackgroundColorChange subscribes to OSC 11 background-color replies
// (terminalqueries.go). The listener runs on the owner loop (input dispatch).
func (t *Renderer) OnTerminalBackgroundColorChange(listener func(RgbColor)) func() {
	return t.queries.OnBackgroundChange(listener)
}

// RequestTerminalBackgroundColor writes the OSC 11 query. It never blocks: the
// reply is delivered to the OnTerminalBackgroundColorChange listeners on the
// owner loop. Callers must invoke it only after the terminal is in raw mode and
// the input reader is live, so the reply is dispatched rather than echoed (D165).
func (t *Renderer) RequestTerminalBackgroundColor() {
	t.queries.RequestBackground(t.Terminal)
}

// OnTerminalColorSchemeChange subscribes to terminal color-scheme reports.
func (t *Renderer) OnTerminalColorSchemeChange(listener func(TerminalColorScheme)) func() {
	return t.queries.OnColorSchemeChange(listener)
}

// SetTerminalColorSchemeNotifications enables the `CSI ? 2031` notifications.
func (t *Renderer) SetTerminalColorSchemeNotifications(enabled bool) {
	t.queries.SetNotify(t.Terminal, enabled)
}

// QueryTerminalBackgroundColor queries the terminal's background color with
// OSC 11. It returns ok=false on timeout or an unparsable reply.
func (t *Renderer) QueryTerminalBackgroundColor(timeoutMS int) (RgbColor, bool) {
	return t.queries.QueryBackground(t.Terminal, timeoutMS)
}

// QueryTerminalColors queries the terminal's default foreground (OSC 10),
// background (OSC 11) and 16-color palette (OSC 4) in one burst ended by a DA1
// request. Replies that arrive after timeoutMS go to onLateReply.
func (t *Renderer) QueryTerminalColors(timeoutMS int, onLateReply func(TerminalColors)) TerminalColors {
	return t.queries.QueryTerminalColors(t.Terminal, timeoutMS, onLateReply)
}

// BeginTerminalColors writes the color query without blocking and returns a wait
// function to run off the owner loop, so the loop can dispatch the reply. See
// terminalQueries.BeginTerminalColors.
func (t *Renderer) BeginTerminalColors() (TerminalColorWait, bool) {
	return t.queries.BeginTerminalColors(t.Terminal)
}

// QueryTerminalColorScheme queries the terminal's color-scheme preference with
// DSR (`CSI ? 996 n`).
func (t *Renderer) QueryTerminalColorScheme(timeoutMS int) (TerminalColorScheme, bool) {
	return t.queries.QueryColorScheme(t.Terminal, timeoutMS)
}

// HandleTerminalInput routes input: listeners first, then the focused
// component. Keyboard input preempts the throttled render path.
func (t *Renderer) HandleTerminalInput(data string) {
	// Terminal query replies (an OSC 11 reply, a color-scheme report) are
	// consumed before any listener sees them: a reply is never user input.
	if t.queries.ConsumeInput(data) {
		return
	}
	// Listeners are user code and may call back into the renderer, including
	// unsubscribing themselves (an extension handler whose command finished).
	// Ranging the live slice let RemoveInputListener's in-place shift skip the
	// next listener and call a later one twice, where Node's Set iterator steps
	// past a deleted entry (D615). Dispatch from a snapshot instead. It is a
	// stack array so the per-keystroke dispatch still allocates nothing and a
	// listener that re-enters with more input gets its own copy.
	var inline [8]TuiInputListener
	snapshot := inline[:]
	if len(t.inputListeners) > len(inline) {
		snapshot = make([]TuiInputListener, len(t.inputListeners))
	}
	snapshot = snapshot[:copy(snapshot, t.inputListeners)]
	current := data
	for _, listener := range snapshot {
		result := listener(current)
		if result.Consume {
			return
		}
		if result.HasData {
			current = result.Data
		}
	}
	data = current
	if len(data) == 0 {
		return
	}

	// A cell-size reply (CSI 6 ; height ; width t) updates the pixel size the
	// image renderer uses. Components re-render because the answer arrives after
	// start, often before any image has been laid out. It is consumed after
	// listeners, which may consume or transform the input first.
	if size, ok := ParseCellSizeResponse(data); ok {
		if size.WidthPx > 0 && size.HeightPx > 0 {
			SetCellDimensions(size)
			t.Invalidate()
			t.RequestRender(false)
		}
		return
	}

	if t.MatchesDebugKey != nil && t.OnDebug != nil && t.MatchesDebugKey(data) {
		t.OnDebug()
		return
	}

	// A focused overlay can stop being visible (a resize or a visible()
	// callback), and a pending restore can resume or be abandoned.
	t.overlays.ReconcileFocus()

	// Pass input to the focused component (including Ctrl+C); the component
	// decides how to handle it. No locks are held: input and paints share the
	// owner goroutine.
	focused := t.overlays.Focused()
	handler, ok := focused.(InputHandler)
	if ok && focused != nil {
		if releaseDetector := t.KeyReleaseDetector; releaseDetector != nil && releaseDetector(data) {
			if wanter, ok := focused.(KeyReleaseWanter); !ok || !wanter.WantsKeyRelease() {
				return
			}
		}
		handler.HandleInput(data)
		// Keyboard input is latency-sensitive: the owner paints on the next
		// tick (coalesced).
		t.signalContentRender()
	}
}

// ---- Focus management ----

// SetFocus sets keyboard focus.
func (t *Renderer) SetFocus(component Component) {
	t.overlays.SetFocus(component)
}

// overlayVisible implements overlayHost: the terminal-dependent half of overlay
// visibility (the entry's own Visible callback for the current terminal size).
func (t *Renderer) overlayVisible(entry *overlayEntry) bool {
	if entry.options == nil || entry.options.Visible == nil {
		return true
	}
	return entry.options.Visible(t.Terminal.Columns(), t.Terminal.Rows())
}

// componentMounted implements overlayHost: whether a component is still mounted.
func (t *Renderer) componentMounted(component Component) bool {
	return t.isComponentMounted(component)
}

func (t *Renderer) isComponentMounted(component Component) bool {
	for _, child := range t.GetMountedRoots() {
		if t.containsComponent(child, component) {
			return true
		}
	}
	return false
}

func (t *Renderer) containsComponent(root Component, target Component) bool {
	if sameComponent(root, target) {
		return true
	}
	// Upstream checks `root instanceof Container`; in Go any component that
	// exposes its children through the Container (or embeds one, like Stack)
	// is treated the same.
	holder, ok := root.(childrenHolder)
	if !ok {
		return false
	}
	for _, child := range holder.childComponents() {
		if t.containsComponent(child, target) {
			return true
		}
	}
	return false
}

// ---- Overlay stack ----

// hideTerminalCursor hides the cursor while running. After Stop the shell owns
// the cursor and it must stay visible.
func (t *Renderer) hideTerminalCursor() {
	if !t.stopped.Load() {
		t.Terminal.HideCursor()
	}
}

// ShowOverlay shows an overlay component with configurable positioning. The
// returned handle controls the overlay's visibility.
func (t *Renderer) ShowOverlay(component Component, options *OverlayOptions) OverlayHandle {
	entry := t.overlays.Push(component, options)
	nonCapturing := options != nil && options.NonCapturing
	if !nonCapturing && t.overlays.Visible(entry) {
		t.overlays.SetFocus(component)
	}
	t.hideTerminalCursor()
	t.requestRender()

	return &overlayHandle{renderer: t, entry: entry, component: component, nonCapturing: nonCapturing}
}

type overlayHandle struct {
	renderer     *Renderer
	entry        *overlayEntry
	component    Component
	nonCapturing bool
}

func (h *overlayHandle) Hide() {
	t := h.renderer
	if !t.overlays.Hide(h.entry) {
		return
	}
	if !t.overlays.HasEntries() {
		t.hideTerminalCursor()
	}
	t.requestRender()
}

func (h *overlayHandle) SetHidden(hidden bool) {
	t := h.renderer
	if !t.overlays.SetHidden(h.entry, hidden, h.nonCapturing) {
		return
	}
	t.requestRender()
}

func (h *overlayHandle) IsHidden() bool {
	return h.entry.hidden
}

func (h *overlayHandle) Focus() {
	t := h.renderer
	if !t.overlays.FocusEntry(h.entry) {
		return
	}
	t.requestRender()
}

func (h *overlayHandle) Unfocus(target Component, hasTarget bool) {
	t := h.renderer
	if !t.overlays.Unfocus(h.entry, target, hasTarget) {
		return
	}
	t.requestRender()
}

func (h *overlayHandle) IsFocused() bool {
	return sameComponent(h.renderer.overlays.Focused(), h.component)
}

func (h *overlayHandle) GetBounds() (OverlayBounds, bool) {
	t := h.renderer
	if !t.overlays.Contains(h.entry) || !t.overlays.Visible(h.entry) || !h.entry.hasBounds {
		return OverlayBounds{}, false
	}
	return *h.entry.bounds, true
}

// HideOverlay hides the topmost overlay and restores previous focus.
func (t *Renderer) HideOverlay() {
	if t.overlays.HideTop() == nil {
		return
	}
	if !t.overlays.HasEntries() {
		t.hideTerminalCursor()
	}
	t.requestRender()
}

// HasOverlay reports whether any overlay is visible.
func (t *Renderer) HasOverlay() bool {
	return t.overlays.HasVisible()
}

// HasOverlayEntries reports whether the overlay stack is non-empty.
func (t *Renderer) HasOverlayEntries() bool {
	return t.overlays.HasEntries()
}

// IsOverlayFocused reports whether the focused component is a visible overlay.
func (t *Renderer) IsOverlayFocused() bool {
	return t.overlays.IsFocused()
}

// DispatchMouseToOverlay dispatches to the visually topmost overlay under the
// pointer, reporting whether an overlay captured the point.
func (t *Renderer) DispatchMouseToOverlay(event TuiMouseEvent) (bool, *TuiMouseDispatchResult) {
	for _, layout := range slices.Backward(t.renderedOverlayLayouts) {

		if event.ScreenX < layout.col || event.ScreenX >= layout.col+layout.width ||
			event.ScreenY < layout.row || event.ScreenY >= layout.row+layout.height {
			continue
		}
		childEvent := event
		childEvent.X = event.ScreenX - layout.col
		childEvent.Y = event.ScreenY - layout.row
		childEvent.Width = layout.width
		childEvent.Height = layout.height
		result := DispatchMouseEvent(layout.entry.component, childEvent)
		if result == nil {
			return true, nil
		}
		if result.Focus {
			result.FocusTarget = layout.entry.component
			result.HasFocus = true
		}
		return true, result
	}
	return false, nil
}

// ResolveMouseFocusTarget keeps overlay containers as keyboard focus owners
// when a nested control is clicked.
func (t *Renderer) ResolveMouseFocusTarget(component Component) Component {
	for _, overlay := range slices.Backward(t.overlays.Entries()) {

		if t.overlays.Visible(overlay) && t.containsComponent(overlay.component, component) {
			return overlay.component
		}
	}
	return component
}

var focusedFakeCursorPattern = regexp.MustCompile(`(?s)(\x1b_pi:c\x07)\x1b_pi:fc\x07(.*?)(?:\x1b_pi:/fc\x07|$)`)

func (t *Renderer) resolveFakeCursors(lines []string) []string {
	resolved := make([]string, len(lines))
	for i, line := range lines {
		resolved[i] = t.resolveFakeCursor(line)
	}
	return resolved
}

// resolveFakeCursor resolves the fake cursor markers of one line; see
// resolveFakeCursors (pi v1.10.0 c4c99adbc tui.ts).
func (t *Renderer) resolveFakeCursor(line string) string {
	if !strings.Contains(line, FakeCursorStart) {
		return line
	}
	if t.ShowHardwareCursor {
		if match := focusedFakeCursorPattern.FindStringSubmatchIndex(line); match != nil {
			var expanded []byte
			expanded = focusedFakeCursorPattern.ExpandString(expanded, "$1$2", line, match)
			line = line[:match[0]] + string(expanded) + line[match[1]:]
		}
	}
	line = strings.ReplaceAll(line, FakeCursorStart, "\x1b[7m")
	return strings.ReplaceAll(line, FakeCursorEnd, "\x1b[27m")
}

// CompositeOverlays composites all overlays into content lines (sorted by
// focusOrder, higher = on top).
func (t *Renderer) CompositeOverlays(lines []string, termWidth int, termHeight int) []string {
	if len(t.overlays.Entries()) == 0 {
		t.renderedOverlayLayouts = nil
		return lines
	}
	result := append([]string(nil), lines...)

	for _, entry := range t.overlays.Entries() {
		entry.hasBounds = false
	}

	type renderedOverlay struct {
		entry        *overlayEntry
		overlayLines []string
		row          int
		col          int
		w            int
	}
	var rendered []renderedOverlay
	minLinesNeeded := len(result)

	visibleEntries := make([]*overlayEntry, 0, len(t.overlays.Entries()))
	for _, entry := range t.overlays.Entries() {
		if t.overlays.Visible(entry) {
			visibleEntries = append(visibleEntries, entry)
		}
	}
	sortOverlaysByFocusOrder(visibleEntries)
	for _, entry := range visibleEntries {
		component := entry.component
		options := entry.options

		// Resolve width and maxHeight with height=0 first (both do not depend
		// on the overlay height).
		layout := resolveOverlayLayout(options, 0, termWidth, termHeight)
		width := layout.Width

		overlayLines := t.resolveFakeCursors(component.Render(width))
		if layout.HasMax && len(overlayLines) > layout.MaxHeight {
			overlayLines = overlayLines[:layout.MaxHeight]
		}

		// Final position with the actual overlay height.
		final := resolveOverlayLayout(options, len(overlayLines), termWidth, termHeight)
		bounds := OverlayBounds{Row: final.Row, Col: final.Col, Width: width, Height: len(overlayLines)}
		entry.bounds = &bounds
		entry.hasBounds = true

		rendered = append(rendered, renderedOverlay{entry: entry, overlayLines: overlayLines, row: final.Row, col: final.Col, w: width})
		minLinesNeeded = max(minLinesNeeded, final.Row+len(overlayLines))
	}

	t.renderedOverlayLayouts = make([]renderedOverlayLayout, 0, len(rendered))
	for _, item := range rendered {
		t.renderedOverlayLayouts = append(t.renderedOverlayLayouts, renderedOverlayLayout{
			entry: item.entry, row: item.row, col: item.col, width: item.w, height: len(item.overlayLines),
		})
	}

	// Pad to at least the terminal height so overlays have screen-relative
	// positions.
	workingHeight := max(len(result), termHeight, minLinesNeeded)
	for len(result) < workingHeight {
		result = append(result, "")
	}

	viewportStart := max(0, workingHeight-termHeight)

	for _, item := range rendered {
		hideImagesUnderOverlay(result, OverlayBounds{Row: item.row, Col: item.col, Width: item.w, Height: len(item.overlayLines)}, viewportStart)
		for i := range len(item.overlayLines) {
			idx := viewportStart + item.row + i
			if idx < 0 || idx >= len(result) {
				continue
			}
			// Defensive: truncate the overlay line to its declared width before
			// compositing.
			overlayLine := item.overlayLines[i]
			if VisibleWidth(overlayLine) > item.w {
				overlayLine = SliceByColumn(overlayLine, 0, item.w, true)
			}
			result[idx] = CompositeTuiLine(result[idx], overlayLine, item.col, item.w, termWidth)
		}
	}

	return result
}

// hideImagesUnderOverlay strips image placements that intersect an overlay
// rectangle (row is viewport-relative). Terminals draw images above text, so
// an overlay cannot paint over them; images beside the overlay stay, and
// compositeTuiLine passes their line through.
func hideImagesUnderOverlay(lines []string, overlay OverlayBounds, viewportStart int) {
	if overlay.Height == 0 {
		return
	}
	// Kitty images extend downward, so an image line above the viewport can
	// still reach into it.
	for index := max(0, viewportStart-MaxKittyImageRows()); index < len(lines); index++ {
		extent, ok := GetImageLineExtent(lines[index])
		if !ok {
			continue
		}
		firstRow := index + extent.FirstRow - viewportStart
		lastRow := index + extent.LastRow - viewportStart
		if firstRow < overlay.Row+overlay.Height && lastRow >= overlay.Row &&
			extent.StartCol < overlay.Col+overlay.Width && extent.EndCol > overlay.Col {
			lines[index] = StripImageSequences(lines[index])
		}
	}
}

func sortOverlaysByFocusOrder(entries []*overlayEntry) {
	for i := 1; i < len(entries); i++ {
		for j := i; j > 0 && entries[j-1].focusOrder > entries[j].focusOrder; j-- {
			entries[j-1], entries[j] = entries[j], entries[j-1]
		}
	}
}

// ApplyLineResets removes unsafe OSC controls (D290) and appends the
// segment reset to every non-image line.
//
// The cursor marker is internal render metadata and must never reach the
// terminal: ExtractCursorPosition consumes the marker that places the hardware
// cursor, and any other one is a stale sentinel (pi v1.5.2 tui.ts
// applyLineResets strips CURSOR_MARKER from every line). The strip is a no-op
// on a line whose marker was already consumed.
func (t *Renderer) ApplyLineResets(lines []string) []string {
	for i, line := range lines {
		// Pier suppresses clipboard and title controls on every line, image
		// lines included (see the OSC 52/title D-rows).
		line = stripUnsafeOSC(line)
		if IsImageLine(line) {
			lines[i] = line
			continue
		}
		lines[i] = t.prepareTextLine(line) + segmentReset
	}
	return lines
}

// prepareTextLine makes a text line ready for the terminal except for the
// trailing segmentReset: it drops stale cursor markers and normalizes tabs and
// control bytes. A line with nothing to change comes back unchanged
// (pi v1.10.0 c4c99adbc tui.ts prepareTextLine).
func (t *Renderer) prepareTextLine(line string) string {
	return NormalizeTerminalOutput(strings.ReplaceAll(line, CursorMarker, ""))
}

// stripUnsafeOSC removes clipboard and title OSC operations while preserving
// other sequences used by the renderer, including OSC 8 hyperlinks and images.
func stripUnsafeOSC(text string) string {
	var result strings.Builder
	cursor := 0
	for scan := 0; scan < len(text); {
		start, prefixLen := nextOSCStart(text, scan)
		if start < 0 {
			break
		}
		bodyStart := start + prefixLen
		end, terminatorLen := findOSCTerminator(text, bodyStart)
		if end < 0 {
			if isUnsafeOSCPayload(text[bodyStart:]) {
				result.WriteString(text[cursor:start])
				return result.String()
			}
			break
		}
		if isUnsafeOSCPayload(text[bodyStart:end]) {
			result.WriteString(text[cursor:start])
			cursor = end + terminatorLen
		}
		scan = end + terminatorLen
	}
	if cursor == 0 {
		return text
	}
	result.WriteString(text[cursor:])
	return result.String()
}

func isUnsafeOSCPayload(payload string) bool {
	return strings.HasPrefix(payload, "52;") || strings.HasPrefix(payload, "0;") ||
		strings.HasPrefix(payload, "1;") || strings.HasPrefix(payload, "2;")
}

func nextOSCStart(text string, from int) (int, int) {
	for i := from; i < len(text); {
		if text[i] == '\x1b' && i+1 < len(text) && text[i+1] == ']' {
			return i, 2
		}
		if text[i] == 0x9d {
			return i, 1
		}
		if text[i] == 0xc2 && i+1 < len(text) && text[i+1] == 0x9d {
			return i, 2
		}
		_, size := utf8.DecodeRuneInString(text[i:])
		i += size
	}
	return -1, 0
}

func findOSCTerminator(text string, from int) (int, int) {
	for i := from; i < len(text); {
		switch text[i] {
		case '\a', 0x9c:
			return i, 1
		case '\x1b':
			if i+1 < len(text) && text[i+1] == '\\' {
				return i, 2
			}
		case 0xc2:
			if i+1 < len(text) && text[i+1] == 0x9c {
				return i, 2
			}
		}
		_, size := utf8.DecodeRuneInString(text[i:])
		i += size
	}
	return -1, 0
}

// ExtractCursorPosition finds and extracts the cursor position from rendered
// lines, stripping the marker. Only the bottom height lines are scanned.
func (t *Renderer) ExtractCursorPosition(lines []string, height int) (row int, col int, ok bool) {
	viewportTop := max(0, len(lines)-height)
	for r := len(lines) - 1; r >= viewportTop; r-- {
		line := lines[r]
		before, _, ok := strings.Cut(line, CursorMarker)
		if ok {
			beforeMarker := before
			col := VisibleWidth(beforeMarker)
			// The first marker sets the position; any other mark on the line is a
			// stale sentinel, so all of them are stripped (pi v1.5.2 tui.ts).
			lines[r] = strings.ReplaceAll(line, CursorMarker, "")
			return r, col, true
		}
	}
	return 0, 0, false
}

// NormalizeTerminalOutput rewrites Thai/Lao AM vowels into their canonical
// decomposed forms (some terminals drop the precomposed cell) and expands tab
// characters to the fixed layout width, leaving tabs inside escape sequences
// untouched.
func NormalizeTerminalOutput(str string) string {
	normalized := str
	if strings.ContainsRune(normalized, '\u0e33') || strings.ContainsRune(normalized, '\u0eb3') {
		var builder strings.Builder
		for _, char := range normalized {
			switch char {
			case '\u0e33':
				builder.WriteString("\u0e4d\u0e32")
			case '\u0eb3':
				builder.WriteString("\u0ecd\u0eb2")
			default:
				builder.WriteRune(char)
			}
		}
		normalized = builder.String()
	}
	if !strings.ContainsRune(normalized, '\t') {
		return normalized
	}

	var result strings.Builder
	i := 0
	for i < len(normalized) {
		code, length := ExtractANSICode(normalized, i)
		if length > 0 {
			result.WriteString(code)
			i += length
			continue
		}
		if normalized[i] == '\t' {
			result.WriteString("   ")
		} else {
			result.WriteByte(normalized[i])
		}
		i++
	}
	return result.String()
}
