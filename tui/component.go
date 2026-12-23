package tui

import (
	"slices"
	"sync/atomic"
	"unicode/utf8"
)

// Port of the component model from src/tui.ts: the Component interface, the
// mouse event types, focusability, and the Container.

// TuiMouseEventType is the normalized mouse event kind.
type TuiMouseEventType string

const (
	MousePress   TuiMouseEventType = "press"
	MouseRelease TuiMouseEventType = "release"
	MouseMove    TuiMouseEventType = "move"
	MouseDrag    TuiMouseEventType = "drag"
	MouseClick   TuiMouseEventType = "click"
	MouseWheel   TuiMouseEventType = "wheel"
)

// TuiMouseButton is the button involved in a mouse event.
type TuiMouseButton string

const (
	MouseButtonLeft   TuiMouseButton = "left"
	MouseButtonMiddle TuiMouseButton = "middle"
	MouseButtonRight  TuiMouseButton = "right"
	MouseButtonNone   TuiMouseButton = "none"
)

// TuiMouseEvent is a normalized cell-based mouse event (zero-based).
type TuiMouseEvent struct {
	Type   TuiMouseEventType
	Button TuiMouseButton
	// X and Y are local to the receiving component.
	X int
	Y int
	// ScreenX and ScreenY are absolute terminal coordinates.
	ScreenX int
	ScreenY int
	// Width and Height are the current component bounds.
	Width  int
	Height int
	Shift  bool
	Alt    bool
	Ctrl   bool
	// WheelDelta is in logical lines (negative scrolls up).
	WheelDelta int
	HasWheel   bool
	// ClickCount is the consecutive click count when Type is click.
	ClickCount int
	HasClick   bool
}

// TuiMouseEventResult is a component's mouse handling outcome.
type TuiMouseEventResult struct {
	// Handled stops propagation and suppresses renderer-level fallback behavior.
	Handled bool
	// Capture routes subsequent drag/release events to this component.
	// Implies handled.
	Capture bool
	// Focus gives keyboard focus to this component. Implies handled.
	Focus bool
	// Render explicitly requests or suppresses a render. Move and release
	// default to false; press, click, drag, and wheel default to true.
	Render    bool
	HasRender bool
}

// TuiMouseDispatchTarget is the resolved target of a dispatched event.
type TuiMouseDispatchTarget struct {
	Component Component
	OriginX   int
	OriginY   int
	Width     int
	Height    int
}

// TuiMouseDispatchResult is the result of dispatching to a concrete component.
// Handled lives in the embedded TuiMouseEventResult (upstream narrows it to the
// literal `true`; Go keeps the same single field.)
type TuiMouseDispatchResult struct {
	TuiMouseEventResult
	Target TuiMouseDispatchTarget
	// FocusTarget is the keyboard focus target, which may be a delegating
	// parent container.
	FocusTarget Component
	HasFocus    bool
}

// Component is implemented by every renderable UI element. Upstream's optional
// handleInput/handleMouse/wantsKeyRelease appear as the narrower InputHandler,
// MouseHandler, and KeyReleaseWanter interfaces, probed with type assertions
// (Go interfaces cannot have optional methods).
type Component interface {
	// Render renders the component to lines for the given viewport width.
	Render(width int) []string
	// Invalidate drops cached rendering state.
	Invalidate()
}

// InputHandler is implemented by components that accept keyboard input.
type InputHandler interface {
	HandleInput(data string)
}

// MouseHandler is implemented by components that accept mouse events.
type MouseHandler interface {
	HandleMouse(event TuiMouseEvent) *TuiMouseDispatchResult
}

// KeyReleaseWanter opts a component into Kitty key-release events.
type KeyReleaseWanter interface {
	WantsKeyRelease() bool
}

// Focusable is implemented by components that can receive focus and display a
// hardware cursor, emitting CursorMarker at the cursor position when focused.
type Focusable interface {
	SetFocused(focused bool)
	IsFocused() bool
}

// CursorMarker is an APC (Application Program Command) sequence. It is a
// zero-width escape that terminals ignore; components emit it at the cursor
// position when focused, and the renderer strips it and positions the hardware
// cursor there. (Upstream exposes a public `focused` field; Go uses
// SetFocused/IsFocused.)
const CursorMarker = "\x1b_pi:c\x07"

// FakeCursorStart and FakeCursorEnd mark the text drawn in place of the cursor.
// The renderer replaces them with reverse video or removes them in hardware-cursor mode.
const (
	FakeCursorStart = "\x1b_pi:fc\x07"
	FakeCursorEnd   = "\x1b_pi:/fc\x07"
)

// RenderFakeCursor wraps text that represents the software cursor.
func RenderFakeCursor(text string) string {
	return FakeCursorStart + text + FakeCursorEnd
}

// DispatchMouseEvent dispatches an event to a component and retains the exact
// target and coordinate transform. Containers use this when forwarding events
// to nested children.
func DispatchMouseEvent(component Component, event TuiMouseEvent) *TuiMouseDispatchResult {
	handler, ok := component.(MouseHandler)
	if !ok {
		return nil
	}
	result := handler.HandleMouse(event)
	if result == nil {
		return nil
	}
	// A result that already carries a target was forwarded from a nested
	// child. The target stays with that child, but a forwarding component that
	// handles input keeps keyboard focus so focus does not stay on a child the
	// host can remove (upstream dispatchMouseEvent, pi v1.10.0 23b38e60d).
	if result.Target.Component != nil {
		if result.Focus {
			if _, ok := component.(InputHandler); ok {
				result.FocusTarget = component
				result.HasFocus = true
			}
		}
		return result
	}
	if !result.Handled && !result.Capture && !result.Focus {
		return nil
	}
	result.Handled = true
	if result.Focus {
		result.FocusTarget = component
		result.HasFocus = true
	}
	result.Target = TuiMouseDispatchTarget{
		Component: component,
		OriginX:   event.ScreenX - event.X,
		OriginY:   event.ScreenY - event.Y,
		Width:     event.Width,
		Height:    event.Height,
	}
	return result
}

// RetargetMouseEvent recreates local coordinates for a previously dispatched
// mouse target.
func RetargetMouseEvent(event TuiMouseEvent, target TuiMouseDispatchTarget) TuiMouseEvent {
	event.X = event.ScreenX - target.OriginX
	event.Y = event.ScreenY - target.OriginY
	event.Width = target.Width
	event.Height = target.Height
	return event
}

// childrenHolder exposes a component's children to the renderer's mount
// checks (upstream uses `instanceof Container`).
type childrenHolder interface {
	childComponents() []Component
}

// animationTreeRevision counts structural mutations of every container. The
// renderer's animation walk caches the animator list and re-walks only when the
// tree changed (or its own box expired), instead of visiting every mounted
// component on each paint.
var animationTreeRevision atomic.Uint64

// AnimationTreeRevision is the current structural revision.
func AnimationTreeRevision() uint64 { return animationTreeRevision.Load() }

func bumpAnimationTreeRevision() { animationTreeRevision.Add(1) }

// contentRevision counts rendered-content mutations anywhere in the tree. Every
// component whose rendered output may have changed bumps it: Container cache
// drops and revision bumps, and the leaf Text/Spacer/Markdown/Box/Editor
// invalidations. A SkipUnchangedChildren container serves its cached frame
// while this counter is unchanged instead of reading every child's revision
// (D229): a child's own revision only moves when it re-renders, so it cannot
// signal a descendant change without the O(children) walk.
var contentRevision atomic.Uint64

// ContentRevision is the current content revision.
func ContentRevision() uint64 { return contentRevision.Load() }

// BumpContentRevision invalidates the cached-frame fast path for every
// SkipUnchangedChildren container. A component whose render output will change
// over several frames without a normal mutation (the transcript's cooperative
// resize warm) calls it so ancestors keep re-rendering it.
func BumpContentRevision() { bumpContentRevision() }

func bumpContentRevision() { contentRevision.Add(1) }

// Container is a component that contains other components.
type Container struct {
	Children []Component

	// OnInvalidate, when set, runs after Invalidate has reached every child. An
	// owner that holds components on the container's behalf without attaching
	// them yet (the transcript's deferred queue) uses it to learn that they are
	// stale too. It runs on the caller's goroutine, outside any lock.
	OnInvalidate func()

	// mouseLayout is the child hit-test layout from the last render. Render is
	// loop-owned, so it needs no lock.
	mouseLayout      []mouseChild
	mouseLayoutWidth int

	// cacheLines is the concatenation of the children's lines at cacheWidth.
	// Reusing it keeps a warm frame off the heap: rebuilding it every paint
	// allocated (and then garbage-collected) the whole transcript.
	cacheLines []string
	// cacheChildren holds each leaf child's rendered lines from that pass; a
	// nested plain container's entry is nil and its unjoined output is its own
	// cache fields, referenced from cacheChildNested.
	cacheChildren [][]string
	// cacheChildNested holds each nested plain container from that pass. Only
	// the outermost plain container joins the nested entries into cacheLines.
	cacheChildNested []*Container
	cacheWidth       int
	// cacheOffsets[i] is the line index in cacheLines where child i starts, so a
	// tail change can rewrite only the changed suffix in place.
	cacheOffsets []int
	// cacheChildVersions holds each child's render revision at the cached pass,
	// for children whose Render reuses its backing array (see renderVersioner).
	cacheChildVersions []uint64
	// cacheChildComponents holds the child identity per index: a removed child
	// replaced by a fresh one can share a version (both start at 0), so the
	// skip path must match the component, not only the revision.
	cacheChildComponents []Component
	// version increments whenever cacheLines is rebuilt (and on every explicit
	// cache drop). Render may return the same backing array with new contents, so
	// a parent cannot rely on slice identity alone; this is the explicit change
	// signal it compares instead.
	version uint64
	// lastChangedFrom is the flattened line index where the last Render started
	// rewriting cacheLines, or -1 when nothing changed. A Box uses it to reuse
	// the backgrounded prefix after an in-place suffix rebuild.
	lastChangedFrom int
	// contentRevision is ContentRevision() as of the cached frame, and
	// contentRevisionValid says the cache may be served while it still matches.
	// Only a SkipUnchangedChildren container uses it (warmFrameValid).
	contentRevision      uint64
	contentRevisionValid bool

	// SkipUnchangedChildren makes Render skip a child's Render call when the
	// child reports an unchanged render revision. It is opt-in: it is only
	// correct for a container whose children bump their revision on every
	// mutation (see renderVersioner and Container.MarkDirty). Enabled on the
	// transcript's chat so a scroll-only frame does not walk every mounted
	// message and tool.
	SkipUnchangedChildren bool

	// frame scratch, reused across renders so a frame does not allocate for
	// every child and every line.
	childrenSnapshot []Component
	childRenders     [][]string
	childNested      []*Container
	// outputsValid records that cacheChildren/cacheChildNested describe the last
	// render; rawHeight is that output's line count. joinedValid records that
	// cacheLines was joined from the current outputs at cacheWidth.
	outputsValid bool
	rawHeight    int
	joinedValid  bool
	// childVersions/childHasVersion hold each child's render revision read once
	// during the render loop, so the first-changed scan and the cache refresh
	// reuse that read instead of dispatching RenderVersion again.
	childVersions   []uint64
	childHasVersion []bool
	// childReusable records, per child, whether this frame can serve the cached
	// lines (the fast path read the revision once and the walk reuses it).
	childReusable []bool
	// renderWalks counts frames that walked and flattened the child list, as
	// opposed to serving the cached frame. Test seam for the warm-frame fast
	// path.
	renderWalks uint64
	// joinCount counts frames that joined the child output into cacheLines.
	// Test seam for nested plain containers joining once at the outermost one.
	joinCount int

	// childLinesSnapshot is the immutable child-lines view of the last rendered
	// frame, used by ScrollView to anchor a scroll position across width
	// changes (pi v1.11.0 07404b38e). It is rebuilt lazily when the cache
	// revision or width changes, sharing entries with the previous view.
	childLinesSnapshot        *childLines
	childLinesSnapshotVersion uint64
	childLinesSnapshotWidth   int
}

// cachedChildHeight is the line count of cached child index.
func (c *Container) cachedChildHeight(index int) int {
	if index < len(c.cacheChildNested) {
		if nested := c.cacheChildNested[index]; nested != nil {
			return nested.rawHeight
		}
	}
	return len(c.cacheChildren[index])
}

func (c *Container) appendCachedChildLines(dst []string, at int, index int) int {
	if index < len(c.cacheChildNested) {
		if nested := c.cacheChildNested[index]; nested != nil {
			return nested.appendRawLines(dst, at)
		}
	}
	return at + copy(dst[at:], c.cacheChildren[index])
}

func (c *Container) appendCachedChildLinesFrom(dst []string, at int, index int, skip int) int {
	if index < len(c.cacheChildNested) {
		if nested := c.cacheChildNested[index]; nested != nil {
			return nested.appendRawLinesFrom(dst, at, skip)
		}
	}
	lines := c.cacheChildren[index]
	if skip >= len(lines) {
		return at
	}
	return at + copy(dst[at:], lines[skip:])
}

// appendRawLines copies this container's cached child outputs into dst at at,
// recursing through nested plain containers without building their joined
// lines.
func (c *Container) appendRawLines(dst []string, at int) int {
	for index := range c.cacheChildren {
		at = c.appendCachedChildLines(dst, at, index)
	}
	return at
}

// appendRawLinesFrom appends after skipping skip lines, which the caller keeps
// from an unchanged prefix.
func (c *Container) appendRawLinesFrom(dst []string, at int, skip int) int {
	if skip <= 0 {
		return c.appendRawLines(dst, at)
	}
	index, found := slices.BinarySearch(c.cacheOffsets, skip)
	if found {
		for ; index < len(c.cacheChildren); index++ {
			at = c.appendCachedChildLines(dst, at, index)
		}
		return at
	}
	index--
	if index < 0 {
		index = 0
	}
	at = c.appendCachedChildLinesFrom(dst, at, index, skip-c.cacheOffsets[index])
	for index++; index < len(c.cacheChildren); index++ {
		at = c.appendCachedChildLines(dst, at, index)
	}
	return at
}

// childLinesEntry is one child's output in a container's childLines view: a
// leaf component's per-row visible-text counts, or a nested plain container's
// own view.
type childLinesEntry struct {
	component  Component
	counts     []int
	source     []string
	version    uint64
	hasVersion bool
	nested     *childLines
}

func (e *childLinesEntry) height() int {
	if e.nested != nil {
		return e.nested.height
	}
	return len(e.counts)
}

// childLines is the child-lines view of one container render. It is immutable
// once built: a later render creates a new view (sharing unchanged entries), so
// a scroll view can keep the previous width's view while the child rerenders.
type childLines struct {
	width   int
	height  int
	entries []childLinesEntry
}

type childLinesAnchor struct {
	path           []int
	component      Component
	textBefore     int
	blank          bool
	blankRowsAbove int
}

// countChildLineText counts the visible characters in a rendered line that do
// not change count across widths: escape sequences, spaces, and box-drawing or
// block characters (rules, borders, quote bars) are skipped. Like JavaScript
// string indexing, astral characters count as two UTF-16 code units.
func countChildLineText(line string) int {
	count := 0
	for index := 0; index < len(line); {
		if line[index] == 0x1b {
			if _, length := ExtractANSICode(line, index); length > 0 {
				index += length
				continue
			}
			index++
			continue
		}
		r, size := utf8.DecodeRuneInString(line[index:])
		if r > 0xffff {
			count += 2
		} else if r > 0x20 && r != 0xa0 && (r < 0x2500 || r > 0x259f) {
			count++
		}
		index += size
	}
	return count
}

// renderedChildLines builds or returns the immutable child-lines view of the
// last render. It returns nil before the first render.
func (c *Container) renderedChildLines() *childLines {
	if !c.outputsValid {
		return nil
	}
	if c.childLinesSnapshot != nil &&
		c.childLinesSnapshotVersion == c.version &&
		c.childLinesSnapshotWidth == c.cacheWidth {
		return c.childLinesSnapshot
	}
	count := len(c.cacheChildren)
	if count != len(c.cacheChildComponents) || (len(c.cacheChildNested) != 0 && len(c.cacheChildNested) != count) {
		return nil
	}
	var previous *childLines
	if c.childLinesSnapshot != nil && c.childLinesSnapshot.width == c.cacheWidth &&
		len(c.childLinesSnapshot.entries) == count {
		previous = c.childLinesSnapshot
	}
	entries := make([]childLinesEntry, count)
	changed := previous == nil
	height := 0
	for index := range c.cacheChildren {
		component := c.cacheChildComponents[index]
		var prev childLinesEntry
		hasPrev := previous != nil
		if hasPrev {
			prev = previous.entries[index]
		}
		if index < len(c.cacheChildNested) && c.cacheChildNested[index] != nil {
			nested := c.cacheChildNested[index].renderedChildLines()
			if nested != nil && nested.width == c.cacheWidth && nested.height == c.cachedChildHeight(index) {
				if hasPrev && prev.nested == nested && sameComponent(prev.component, component) {
					entries[index] = prev
				} else {
					entries[index] = childLinesEntry{component: component, nested: nested}
					changed = true
				}
				height += nested.height
				continue
			}
			return nil
		}
		lines := c.cacheChildren[index]
		version, hasVersion := childRenderVersion(component)
		if hasPrev && prev.nested == nil && sameComponent(prev.component, component) && prev.hasVersion == hasVersion && len(prev.counts) == len(lines) {
			sameContent := false
			if hasVersion {
				sameContent = version == prev.version
			} else if len(lines) == 0 {
				sameContent = true
			} else if len(prev.source) == len(lines) && &prev.source[0] == &lines[0] {
				sameContent = true
			} else {
				sameContent = slices.Equal(prev.source, lines)
			}
			if sameContent {
				entries[index] = childLinesEntry{
					component:  component,
					counts:     prev.counts,
					source:     lines,
					version:    version,
					hasVersion: hasVersion,
				}
				height += len(lines)
				continue
			}
		}
		counts := make([]int, len(lines))
		for lineIndex, line := range lines {
			counts[lineIndex] = countChildLineText(line)
		}
		entries[index] = childLinesEntry{
			component:  component,
			counts:     counts,
			source:     lines,
			version:    version,
			hasVersion: hasVersion,
		}
		changed = true
		height += len(lines)
	}
	if height != c.rawHeight {
		return nil
	}
	if !changed && previous != nil {
		c.childLinesSnapshotVersion = c.version
		c.childLinesSnapshotWidth = c.cacheWidth
		return previous
	}
	snapshot := &childLines{width: c.cacheWidth, height: height, entries: entries}
	c.childLinesSnapshot = snapshot
	c.childLinesSnapshotVersion = c.version
	c.childLinesSnapshotWidth = c.cacheWidth
	return snapshot
}

// renderedChildLinesProvider is implemented by Containers and wrappers that
// embed one. The reference reads the same view through a symbol-keyed method.
type renderedChildLinesProvider interface {
	renderedChildLines() *childLines
}

func getRenderedChildLines(component Component) *childLines {
	provider, ok := component.(renderedChildLinesProvider)
	if !ok {
		return nil
	}
	return provider.renderedChildLines()
}

func (cl *childLines) anchorAt(row int) (childLinesAnchor, bool) {
	var anchor childLinesAnchor
	if row < 0 || row >= cl.height {
		return anchor, false
	}
	var path []int
	current := cl
	offset := row
	for {
		index := 0
		for index < len(current.entries) && offset >= current.entries[index].height() {
			offset -= current.entries[index].height()
			index++
		}
		if index >= len(current.entries) {
			return anchor, false
		}
		entry := &current.entries[index]
		path = append(path, index)
		if entry.nested != nil {
			current = entry.nested
			continue
		}
		textBefore := 0
		for line := 0; line < offset && line < len(entry.counts); line++ {
			textBefore += entry.counts[line]
		}
		anchor = childLinesAnchor{path: path, component: entry.component, textBefore: textBefore}
		if offset < len(entry.counts) && entry.counts[offset] == 0 {
			blankRowsAbove := 0
			for blankRowsAbove < offset && entry.counts[offset-blankRowsAbove-1] == 0 {
				blankRowsAbove++
			}
			anchor.blank = true
			anchor.blankRowsAbove = blankRowsAbove
		}
		return anchor, true
	}
}

func (cl *childLines) followPath(path []int, component Component) (int, []int, bool) {
	row := 0
	current := cl
	for depth, index := range path {
		if index < 0 || index >= len(current.entries) {
			return 0, nil, false
		}
		for previous := 0; previous < index; previous++ {
			row += current.entries[previous].height()
		}
		entry := &current.entries[index]
		if depth == len(path)-1 {
			if entry.nested != nil || !sameComponent(entry.component, component) {
				return 0, nil, false
			}
			return row, entry.counts, true
		}
		if entry.nested == nil {
			return 0, nil, false
		}
		current = entry.nested
	}
	return 0, nil, false
}

func (cl *childLines) rowOf(anchor childLinesAnchor) (int, bool) {
	row, counts, ok := cl.followPath(anchor.path, anchor.component)
	if !ok {
		return 0, false
	}
	index := 0
	count := 0
	if !anchor.blank {
		for index < len(counts) && count+counts[index] <= anchor.textBefore {
			count += counts[index]
			index++
		}
	} else {
		for index < len(counts) && count < anchor.textBefore {
			count += counts[index]
			index++
		}
		for blank := 0; blank < anchor.blankRowsAbove && index+1 < len(counts); blank++ {
			if counts[index+1] > 0 {
				break
			}
			index++
		}
	}
	return row + min(index, max(0, len(counts)-1)), true
}

type mouseChild struct {
	component Component
	height    int
}

// childComponents implements childrenHolder.
func (c *Container) childComponents() []Component { return c.Children }

// Preparer warms a component's render caches without producing output, so an
// off-loop worker can pre-render the expensive parts (markdown lex + styling)
// before the UI loop paints. The loop's later Render at the same width is then
// a cache hit. Components with no cacheable subtree do not implement it, and a
// warmer type-asserts and skips them.
//
// Prepare must be safe to call on a component that is not attached to the
// rendered tree: it may only touch the component's own captured state (never
// the process-wide theme), because the UI loop keeps running while it runs on
// another goroutine.
type Preparer interface {
	Prepare(width int)
}

// Prepare warms every child that implements Preparer.
func (c *Container) Prepare(width int) {
	for _, child := range c.Children {
		if p, ok := child.(Preparer); ok {
			p.Prepare(width)
		}
	}
}

// AddChild appends a child component.
func (c *Container) AddChild(component Component) {
	c.Children = append(c.Children, component)
	c.dropRenderCache()
	bumpAnimationTreeRevision()
}

// InsertChildAt inserts a child at the given index (clamped to the current
// range).
func (c *Container) InsertChildAt(index int, component Component) {
	if index < 0 || index > len(c.Children) {
		index = len(c.Children)
	}
	c.Children = append(c.Children, nil)
	copy(c.Children[index+1:], c.Children[index:])
	c.Children[index] = component
	c.dropRenderCache()
	bumpAnimationTreeRevision()
}

// RemoveChild removes a child component.
func (c *Container) RemoveChild(component Component) {
	for i, child := range c.Children {
		if sameComponent(child, component) {
			last := len(c.Children) - 1
			copy(c.Children[i:], c.Children[i+1:])
			c.Children[last] = nil
			c.Children = c.Children[:last]
			c.dropRenderCache()
			bumpAnimationTreeRevision()
			return
		}
	}
}

// Clear removes all children.
func (c *Container) Clear() {
	c.Children = nil
	c.dropRenderCache()
	bumpAnimationTreeRevision()
}

// dropRenderCache clears the cached concatenation.
func (c *Container) dropRenderCache() {
	c.cacheLines = nil
	c.cacheChildren = nil
	c.cacheChildNested = nil
	c.cacheWidth = 0
	c.outputsValid = false
	c.rawHeight = 0
	c.joinedValid = false
	// Bump the revision on an explicit drop so a parent that skips unchanged
	// versioned children (SkipUnchangedChildren) re-renders this container after
	// a structural change or an explicit Invalidate, before Render has run.
	c.version++
	bumpContentRevision()
}

// MarkDirty bumps the container's revision and drops its own cache without
// invalidating the children. A component whose own output changed by mutating
// a child it manages (a streaming message's markdown, a tool result) calls it
// so an ancestor comparing revisions re-renders it.
func (c *Container) MarkDirty() { c.dropRenderCache() }

// BumpRevision advances the render revision without dropping any cache. It is
// the change signal for a component whose content may be unchanged (a
// clock-driven animation tick): Render then reuses the cached lines unless a
// descendant reports a change, instead of re-flattening the whole container.
func (c *Container) BumpRevision() {
	c.version++
	bumpContentRevision()
}

// Invalidate invalidates every child.
func (c *Container) Invalidate() {
	c.dropRenderCache()
	// Snapshot the children first: a child's Invalidate may re-enter and change
	// the container (AssistantMessageComponent.Invalidate rebuilds its content).
	children := append([]Component{}, c.Children...)
	for _, child := range children {
		child.Invalidate()
	}
	if c.OnInvalidate != nil {
		c.OnInvalidate()
	}
}

// HandleMouse forwards an event to the child under the pointer.
func (c *Container) HandleMouse(event TuiMouseEvent) *TuiMouseDispatchResult {
	if event.Y < 0 || event.Y >= event.Height {
		return nil
	}
	mouseChildren := c.mouseLayout
	mouseLayoutWidth := c.mouseLayoutWidth
	children := append([]Component{}, c.Children...)
	if mouseLayoutWidth != event.Width {
		mouseChildren = make([]mouseChild, 0, len(children))
		for _, child := range children {
			mouseChildren = append(mouseChildren, mouseChild{component: child, height: len(child.Render(event.Width))})
		}
	}
	childY := 0
	for _, child := range mouseChildren {
		if event.Y >= childY && event.Y < childY+child.height {
			childEvent := event
			childEvent.Y = event.Y - childY
			childEvent.Height = child.height
			result := DispatchMouseEvent(child.component, childEvent)
			if result != nil && result.Focus {
				if _, ok := any(c).(InputHandler); ok {
					result.FocusTarget = c
					result.HasFocus = true
				}
			}
			return result
		}
		childY += child.height
	}
	return nil
}

// Render renders every child and records the mouse layout.
func (c *Container) Render(width int) []string {
	return c.render(width, true)
}

// render updates the container's raw child outputs. When join is false (a
// nested plain container rendered by its parent), it leaves cacheLines for a
// direct Render so only the outermost plain container joins every line once.
func (c *Container) render(width int, join bool) []string {
	// The revision as of the frame's start. Caching this (not the value after
	// the render) is what lets a child that bumps while rendering — the resize
	// warm does — keep invalidating the next frame until it settles.
	startRevision := ContentRevision()
	// Fastest path: while no content mutation has happened anywhere in the tree,
	// no child can have changed, so serve the cached frame without reading a
	// single child revision. This keeps a scroll-only frame off the O(children)
	// walk on a long transcript.
	if c.warmFrameValid(width) {
		if join {
			if !c.joinedValid {
				return c.joinAllCachedLines()
			}
			c.lastChangedFrom = -1
			return c.cacheLines
		}
		c.lastChangedFrom = -1
		return nil
	}
	// Fast path: when every child can serve its cached lines, the cached frame
	// and mouse layout still describe the container. Reading each child's
	// revision once and returning avoids snapshotting the child list, rebuilding
	// the mouse layout, and re-flattening the frame on every warm paint. The
	// revisions read here are reused by the walk below.
	if c.allChildrenReusable(width) {
		c.noteContentRevision(startRevision)
		if join {
			if !c.joinedValid {
				return c.joinAllCachedLines()
			}
			c.lastChangedFrom = -1
			return c.cacheLines
		}
		c.lastChangedFrom = -1
		return nil
	}
	c.renderWalks++

	oldSnapshotLen := len(c.childrenSnapshot)
	// Snapshot the children: a child's Render may re-enter and mutate
	// c.Children. The scratch buffer is reused, not reallocated.
	if cap(c.childrenSnapshot) < len(c.Children) {
		c.childrenSnapshot = make([]Component, len(c.Children))
	}
	c.childrenSnapshot = c.childrenSnapshot[:len(c.Children)]
	copy(c.childrenSnapshot, c.Children)
	if oldSnapshotLen > len(c.childrenSnapshot) {
		clear(c.childrenSnapshot[len(c.childrenSnapshot):oldSnapshotLen])
	}

	oldMouseLayoutLen := len(c.mouseLayout)
	if cap(c.mouseLayout) < len(c.childrenSnapshot) {
		c.mouseLayout = make([]mouseChild, 0, len(c.childrenSnapshot))
	} else {
		c.mouseLayout = c.mouseLayout[:0]
	}
	oldChildRendersLen := len(c.childRenders)
	if cap(c.childRenders) < len(c.childrenSnapshot) {
		c.childRenders = make([][]string, len(c.childrenSnapshot))
	}
	c.childRenders = c.childRenders[:len(c.childrenSnapshot)]
	// A child's Render can invalidate this container (for example, a rejected
	// Markdown preparation requests another frame). Keep the admitted cached
	// outputs alive for this walk even if that callback clears cacheLines.
	cachedChildren := c.cacheChildren
	cachedNested := c.cacheChildNested
	var childNested []*Container
	if len(cachedNested) == len(c.childrenSnapshot) {
		if cap(c.childNested) < len(c.childrenSnapshot) {
			c.childNested = make([]*Container, len(c.childrenSnapshot))
		}
		c.childNested = c.childNested[:len(c.childrenSnapshot)]
		clear(c.childNested)
		childNested = c.childNested
	}
	for i, child := range c.childrenSnapshot {
		var height int
		if c.childReusable[i] {
			c.childRenders[i] = cachedChildren[i]
			if len(c.childNested) > i {
				c.childNested[i] = cachedNested[i]
			}
			if i < len(cachedNested) && cachedNested[i] != nil {
				height = cachedNested[i].rawHeight
			} else {
				height = len(cachedChildren[i])
			}
		} else if plain, ok := child.(*Container); ok {
			// A plain nested container keeps its children's entries unjoined; only
			// the outermost plain container builds a joined line array.
			plain.render(width, false)
			c.childVersions[i], c.childHasVersion[i] = plain.version, true
			c.childRenders[i] = nil
			if childNested == nil {
				if cap(c.childNested) < len(c.childrenSnapshot) {
					c.childNested = make([]*Container, len(c.childrenSnapshot))
				}
				c.childNested = c.childNested[:len(c.childrenSnapshot)]
				clear(c.childNested)
				childNested = c.childNested
			}
			childNested[i] = plain
			height = plain.rawHeight
		} else {
			childLines := child.Render(width)
			// Read after Render: a container bumps its revision while rendering,
			// and the parent must cache the post-render revision.
			version, hasVersion := childRenderVersion(child)
			c.childVersions[i], c.childHasVersion[i] = version, hasVersion
			c.childRenders[i] = childLines
			height = len(childLines)
		}
		c.mouseLayout = append(c.mouseLayout, mouseChild{component: child, height: height})
	}
	if oldMouseLayoutLen > len(c.mouseLayout) {
		clear(c.mouseLayout[len(c.mouseLayout):oldMouseLayoutLen])
	}
	if oldChildRendersLen > len(c.childRenders) {
		clear(c.childRenders[len(c.childRenders):oldChildRendersLen])
	}
	if childNested == nil {
		clear(c.childNested)
		c.childNested = c.childNested[:0]
	}
	c.mouseLayoutWidth = width

	firstChanged := c.firstChangedChild(width)
	if firstChanged < 0 {
		if join {
			if !c.joinedValid {
				return c.joinAllCachedLines()
			}
			c.lastChangedFrom = -1
			return c.cacheLines
		}
		c.lastChangedFrom = -1
		return nil
	}
	c.version++

	total := 0
	for index := range c.childRenders {
		if index < len(c.childNested) && c.childNested[index] != nil {
			total += c.childNested[index].rawHeight
		} else {
			total += len(c.childRenders[index])
		}
	}

	// Cache the current outputs before joining: nested containers copy through
	// their own cached child entries.
	c.cacheChildren = append(c.cacheChildren[:0], c.childRenders...)
	if len(c.childNested) > 0 {
		c.cacheChildNested = append(c.cacheChildNested[:0], c.childNested...)
	} else {
		clear(c.cacheChildNested)
		c.cacheChildNested = c.cacheChildNested[:0]
	}
	oldCacheChildComponentsLen := len(c.cacheChildComponents)
	if cap(c.cacheChildComponents) < len(c.childrenSnapshot) {
		c.cacheChildComponents = make([]Component, len(c.childrenSnapshot))
	}
	c.cacheChildComponents = c.cacheChildComponents[:len(c.childrenSnapshot)]
	copy(c.cacheChildComponents, c.childrenSnapshot)
	if oldCacheChildComponentsLen > len(c.cacheChildComponents) {
		clear(c.cacheChildComponents[len(c.cacheChildComponents):oldCacheChildComponentsLen])
	}
	c.cacheChildVersions = c.cacheChildVersions[:0]
	for i := range c.childrenSnapshot {
		version := uint64(0)
		if c.childHasVersion[i] {
			version = c.childVersions[i]
		}
		c.cacheChildVersions = append(c.cacheChildVersions, version)
	}
	c.cacheWidth = width
	c.rawHeight = total
	c.outputsValid = true
	c.recomputeCacheOffsets()
	changedFrom := 0
	if firstChanged < len(c.childrenSnapshot) {
		height := len(c.childRenders[firstChanged])
		if firstChanged < len(c.childNested) && c.childNested[firstChanged] != nil {
			height = c.childNested[firstChanged].rawHeight
		}
		if reporter, ok := c.childrenSnapshot[firstChanged].(changedFromReporter); ok {
			if from, known := reporter.ChangedFrom(); known && from >= 0 && from < height {
				changedFrom = from
			}
		}
	}
	if firstChanged < len(c.cacheOffsets) {
		c.lastChangedFrom = c.cacheOffsets[firstChanged] + changedFrom
	} else {
		c.lastChangedFrom = 0
	}

	if join {
		if !c.joinedValid {
			// The joined cache did not describe the previous frame at this width
			// (the container was rendered nested), so write every line.
			c.writeJoinedAllCachedLines()
			c.lastChangedFrom = 0
		} else {
			c.writeJoinedSuffix(firstChanged, changedFrom, total)
		}
		c.noteContentRevision(startRevision)
		return c.cacheLines
	}
	c.joinedValid = false
	c.noteContentRevision(startRevision)
	return nil
}

// growCacheLines makes room for total joined lines, keeping the existing
// backing array and its contents.
func (c *Container) growCacheLines(total int) []string {
	if cap(c.cacheLines) < total {
		grown := make([]string, len(c.cacheLines), max(total, total+total/8, 2*cap(c.cacheLines), 8))
		copy(grown, c.cacheLines)
		c.cacheLines = grown
	}
	lines := c.cacheLines[:total]
	if lines == nil {
		// An empty frame must cache a non-nil slice: firstChangedChild treats a
		// nil cacheLines as "no cache yet" and reports a change every frame,
		// which made an empty header/resources container bump its revision on
		// every paint, and every ancestor then re-flattened the transcript.
		lines = []string{}
	}
	return lines
}

// joinAllCachedLines joins every cached child output after a fast path whose
// previous frame was rendered nested and never joined.
func (c *Container) joinAllCachedLines() []string {
	c.writeJoinedAllCachedLines()
	c.lastChangedFrom = 0
	return c.cacheLines
}

func (c *Container) writeJoinedAllCachedLines() {
	total := c.rawHeight
	lines := c.growCacheLines(total)
	position := 0
	for index := range c.cacheChildren {
		position = c.appendCachedChildLines(lines, position, index)
	}
	if total < len(c.cacheLines) {
		clear(c.cacheLines[total:])
	}
	c.cacheLines = lines
	c.joinCount++
	c.joinedValid = true
}

func (c *Container) writeJoinedSuffix(firstChanged int, changedFrom int, total int) {
	lines := c.growCacheLines(total)
	position := 0
	if firstChanged > 0 {
		position = c.cacheOffsets[firstChanged]
	}
	position += changedFrom
	position = c.appendCachedChildLinesFrom(lines, position, firstChanged, changedFrom)
	for index := firstChanged + 1; index < len(c.cacheChildren); index++ {
		position = c.appendCachedChildLines(lines, position, index)
	}
	if total < len(c.cacheLines) {
		clear(c.cacheLines[total:])
	}
	c.cacheLines = lines
	c.joinCount++
	c.joinedValid = true
}

// warmFrameValid (D229) reports whether the cached frame is still current
// without reading any child revision. It is only defined for a SkipUnchangedChildren
// container, and only while no content mutation has happened anywhere since the
// frame was cached (an unrelated mutation costs one extra walk, never a stale
// frame).
func (c *Container) warmFrameValid(width int) bool {
	if !c.SkipUnchangedChildren || !c.contentRevisionValid || !c.outputsValid {
		return false
	}
	if c.cacheWidth != width || c.contentRevision != ContentRevision() {
		return false
	}
	count := len(c.Children)
	return count == len(c.cacheChildren) &&
		(len(c.cacheChildNested) == 0 || count == len(c.cacheChildNested)) &&
		count == len(c.cacheChildVersions) && count == len(c.cacheChildComponents)
}

// noteContentRevision records the content revision the cached frame was built
// at, arming the warmFrameValid fast path.
func (c *Container) noteContentRevision(revision uint64) {
	c.contentRevision = revision
	c.contentRevisionValid = true
}

// renderVersioner is implemented by components whose Render can return the same
// backing array with changed contents (Container reuses its prefix in place). A
// parent compares the revision instead of slice identity.
//
// The second result is false for a forwarding component whose child is not
// itself versioned, so the parent falls back to slice identity.
type renderVersioner interface {
	RenderVersion() (uint64, bool)
}

// changedFromReporter reports the first line index a component rewrote in its
// last Render (the flattened child-line offset), and whether it can report it.
// A Box uses it to reuse the backgrounded prefix when a child Container rewrote
// its suffix in place (the same backing array, which a line comparison cannot
// see). -1 means nothing changed.
type changedFromReporter interface {
	ChangedFrom() (int, bool)
}

// RenderVersion reports the revision of the current rendered lines.
func (c *Container) RenderVersion() (uint64, bool) { return c.version, true }

// ChangedFrom reports the first line index the last Render rewrote (the
// flattened child-line offset), or -1 when nothing changed. It is always known
// for a Container.
func (c *Container) ChangedFrom() (int, bool) { return c.lastChangedFrom, true }

// childRenderVersion reports a child's render revision, and whether it has one.
func childRenderVersion(child Component) (uint64, bool) {
	versioned, ok := child.(renderVersioner)
	if !ok {
		return 0, false
	}
	return versioned.RenderVersion()
}

// RenderWalks counts frames that walked and flattened the child list, rather
// than serving the cached frame from the warm-frame fast path. It is a test
// seam for the walk cost.
func (c *Container) RenderWalks() uint64 { return c.renderWalks }

// allChildrenReusable reads each child's revision once, records whether the
// child can serve its cached lines, and reports whether every child can. A true
// result means no child can rewrite its lines this frame, so Render may return
// the cached frame without snapshotting, re-flattening, or rebuilding the
// mouse layout. The recorded revisions and reuse flags are consumed by that
// walk when the result is false, so the revision is never dispatched twice.
func (c *Container) allChildrenReusable(width int) bool {
	count := len(c.Children)
	if cap(c.childVersions) < count {
		c.childVersions = make([]uint64, count)
	}
	c.childVersions = c.childVersions[:count]
	if cap(c.childHasVersion) < count {
		c.childHasVersion = make([]bool, count)
	}
	c.childHasVersion = c.childHasVersion[:count]
	if cap(c.childReusable) < count {
		c.childReusable = make([]bool, count)
	}
	c.childReusable = c.childReusable[:count]

	// Reuse is only defined for a container that skips unchanged children and
	// whose cache still matches the current width and child count.
	if !c.SkipUnchangedChildren || !c.outputsValid || c.cacheWidth != width ||
		count == 0 || count != len(c.cacheChildren) ||
		(len(c.cacheChildNested) != 0 && count != len(c.cacheChildNested)) ||
		count != len(c.cacheChildVersions) || count != len(c.cacheChildComponents) {
		for index := range c.Children {
			c.childVersions[index], c.childHasVersion[index], c.childReusable[index] = 0, false, false
		}
		return false
	}

	// A slice-backed child makes the identity compare panic; treat that as "not
	// reusable" so the walk renders it, with one recover for the whole loop
	// (D627).
	incomparable := false
	allReusable := true
	func() {
		defer func() {
			if recover() != nil {
				incomparable = true
			}
		}()
		for index, child := range c.Children {
			version, hasVersion, reusable := c.childCacheState(index, child)
			c.childVersions[index], c.childHasVersion[index], c.childReusable[index] = version, hasVersion, reusable
			if !reusable {
				allReusable = false
			}
		}
	}()
	if incomparable {
		for index := range c.Children {
			c.childReusable[index] = false
		}
		return false
	}
	return allReusable
}

// childCacheState reports whether the child at index can serve its cached lines
// this frame, along with the revision it read. The caller has already checked
// skip mode, width, cache length and cacheLines.
func (c *Container) childCacheState(index int, child Component) (version uint64, hasVersion, reusable bool) {
	// A replaced child can share a revision with the one it replaced (both
	// start at 0), so identity decides before the revision does.
	if c.cacheChildComponents[index] != child {
		return 0, false, false
	}
	version, hasVersion = childRenderVersion(child)
	if !hasVersion || version != c.cacheChildVersions[index] {
		return version, hasVersion, false
	}
	return version, hasVersion, true
}

// firstChangedChild reports the first child whose rendered lines differ from
// the cached pass, or -1 when cacheLines still describes every child. It uses
// the revisions the render loop already read (childVersions/childHasVersion)
// rather than dispatching RenderVersion a second time.
func (c *Container) firstChangedChild(width int) (first int) {
	if !c.outputsValid || c.cacheWidth != width || len(c.cacheChildren) != len(c.childRenders) ||
		len(c.cacheChildVersions) != len(c.childRenders) {
		return 0
	}
	// A slice-backed child (the transcript's preparedFrameLines is one) makes a
	// Go interface compare panic, where the reference's object-identity compare
	// is total. One recover covers the whole walk, since a per-element guard
	// costs more than the walk itself (D627).
	defer func() {
		if recover() != nil {
			first = 0
		}
	}()
	return c.firstChangedChildLocked(width)
}

// firstChangedChildLocked is firstChangedChild's walk. A panic from comparing a
// slice-backed child escapes to its caller, which turns it into "changed".
func (c *Container) firstChangedChildLocked(width int) int {
	for index := range c.cacheChildren {
		cachedLines := c.cacheChildren[index]
		lines := c.childRenders[index]
		// A replaced child can share a revision with the one it replaced (both
		// start at 0), so identity decides before the revision does.
		if index >= len(c.cacheChildComponents) || c.cacheChildComponents[index] != c.childrenSnapshot[index] {
			return index
		}
		if c.childHasVersion[index] {
			if c.cacheChildVersions[index] != c.childVersions[index] {
				return index
			}
			// Same revision means equal content; keep the newest slice so the
			// next frame can compare by identity (pi v1.11.0 cd45ff1aa).
			c.cacheChildren[index] = lines
			if len(c.cacheChildNested) > index && index < len(c.childNested) {
				c.cacheChildNested[index] = c.childNested[index]
			}
			continue
		}
		if len(cachedLines) != len(lines) {
			return index
		}
		// A child that reuses its slice is unchanged by definition.
		if len(lines) > 0 && &cachedLines[0] == &lines[0] {
			continue
		}
		for lineIndex, line := range lines {
			if cachedLines[lineIndex] != line {
				return index
			}
		}
		// A rebuilt array with equal lines replaces the cached entry, so the
		// next frame compares that child by identity (pi v1.11.0 cd45ff1aa).
		c.cacheChildren[index] = lines
	}
	return -1
}

// recomputeCacheOffsets records where each child starts in cacheLines.
func (c *Container) recomputeCacheOffsets() {
	needed := len(c.cacheChildren) + 1
	if cap(c.cacheOffsets) < needed {
		c.cacheOffsets = make([]int, needed)
	}
	c.cacheOffsets = c.cacheOffsets[:needed]
	position := 0
	for index := range c.cacheChildren {
		c.cacheOffsets[index] = position
		position += c.cachedChildHeight(index)
	}
	c.cacheOffsets[len(c.cacheChildren)] = position
}

// MouseLayout returns the layout recorded by the last Render.
func (c *Container) MouseLayout() (width int, children []struct {
	Component Component
	Height    int
}) {
	mouseLayout := append([]mouseChild{}, c.mouseLayout...)
	mouseLayoutWidth := c.mouseLayoutWidth
	out := make([]struct {
		Component Component
		Height    int
	}, 0, len(mouseLayout))
	for _, child := range mouseLayout {
		out = append(out, struct {
			Component Component
			Height    int
		}{child.component, child.height})
	}
	return mouseLayoutWidth, out
}

var (
	_ Component    = (*Container)(nil)
	_ MouseHandler = (*Container)(nil)
)

// ViewportInputCapturer is implemented by components that consume fullscreen
// viewport keys (PageUp/PageDown, half-page, top/bottom) while focused, e.g. an
// open select list or an editor with an open autocomplete menu. The alt screen
// then leaves those keys to the component instead of scrolling the transcript
// (pi v1.5.0 tui.ts capturesViewportInput).
type ViewportInputCapturer interface {
	Component
	CapturesViewportInput() bool
}
