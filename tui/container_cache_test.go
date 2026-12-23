package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func makeWarmContainer(lines int) *Container {
	var sb strings.Builder
	for i := range lines {
		fmt.Fprintf(&sb, "line %d\n", i)
	}
	container := &Container{}
	container.AddChild(NewText(strings.TrimSuffix(sb.String(), "\n"), 0, 0, nil))
	container.AddChild(NewText("second child", 0, 0, nil))
	container.Render(40)
	return container
}

// TestContainerRenderReusesCachedLines pins the frame cost: every container
// re-concatenated its children into a fresh slice on every paint, so a warm
// frame of a long transcript allocated ~650 KB and spent its time in the GC
// (typedslicecopy + scan). An unchanged container must return the slice it
// already has, and a change must produce new lines.
func TestContainerRenderReusesCachedLines(t *testing.T) {
	container := makeWarmContainer(200)
	first := container.Render(40)

	allocs := testing.AllocsPerRun(20, func() { _ = container.Render(40) })
	if allocs != 0 {
		t.Fatalf("warm render allocated %.0f times; want 0", allocs)
	}
	second := container.Render(40)
	if len(first) == 0 || !slices.Equal(first, second) {
		t.Fatalf("warm render differs:\nfirst  %q\nsecond %q", first, second)
	}
	if &first[0] != &second[0] {
		t.Fatal("warm render rebuilt the line slice instead of reusing it")
	}
}

// TestContainerRenderRebuildsOnChanges covers what the cache fingerprint must
// still catch: a child's content, its line count, the width and the child list.
func TestContainerRenderRebuildsOnChanges(t *testing.T) {
	child := NewText("one\ntwo", 0, 0, nil)
	container := &Container{}
	container.AddChild(child)

	hasLine := func(width int, fragment string) bool {
		for _, line := range container.Render(width) {
			if strings.HasPrefix(line, fragment) {
				return true
			}
		}
		return false
	}
	lineCount := func(width int) int { return len(container.Render(width)) }

	if !hasLine(40, "one") || !hasLine(40, "two") {
		t.Fatal("initial render is missing the child's lines")
	}
	child.SetText("one\ntwo\nthree")
	if got := lineCount(40); got != 3 {
		t.Fatalf("after SetText the render has %d lines, want 3", got)
	}
	container.AddChild(NewText("added", 0, 0, nil))
	if !hasLine(40, "added") {
		t.Fatal("added child missing from the render")
	}
	// A width change must re-wrap: the same child at a narrower width produces
	// more lines.
	long := NewText(strings.Repeat("word ", 30), 0, 0, nil)
	narrow := &Container{}
	narrow.AddChild(long)
	if first, second := len(narrow.Render(30)), len(narrow.Render(80)); first <= second {
		t.Fatalf("width change did not re-wrap: %d lines at 30 vs %d at 80", first, second)
	}
}

// TestContainerRenderReusesPrefixOnTailChange pins the streaming fix: a change
// to the last child must rewrite only the suffix in place, not re-flatten (and
// re-allocate) the whole transcript. A streaming message changes only the last
// child, which is what made a long session stutter for ~100 ms a frame.
func TestContainerRenderReusesPrefixOnTailChange(t *testing.T) {
	container := &Container{}
	for i := range 100 {
		container.AddChild(NewText(fmt.Sprintf("child %d", i), 0, 0, nil))
	}
	tail := NewText("tail", 0, 0, nil)
	container.AddChild(tail)
	first := container.Render(40)

	tail.SetText("tail\ngrown")
	second := container.Render(40)

	if len(second) != len(first)+1 {
		t.Fatalf("render has %d lines, want %d", len(second), len(first)+1)
	}
	if &first[0] != &second[0] {
		t.Fatal("tail change rebuilt the whole line slice instead of rewriting the suffix")
	}
	if second[len(second)-1] != "grown"+strings.Repeat(" ", 40-len("grown")) {
		t.Fatalf("last line = %q, want the grown tail", second[len(second)-1])
	}
}

// TestContainerRenderDetectsInPlaceChildChange is the version-contract guard:
// a child Container that rewrites its suffix in place returns the same backing
// array, so slice identity alone would leave the parent serving stale lines.
func TestContainerRenderDetectsInPlaceChildChange(t *testing.T) {
	inner := &Container{}
	inner.AddChild(NewText("stable", 0, 0, nil))
	tail := NewText("before", 0, 0, nil)
	inner.AddChild(tail)

	outer := &Container{}
	outer.AddChild(inner)
	outer.Render(40)

	tail.SetText("after!") // same length: identity is unchanged, content is not
	got := outer.Render(40)

	found := false
	for _, line := range got {
		if strings.TrimRight(line, " ") == "after!" {
			found = true
		}
	}
	if !found {
		t.Fatalf("outer returned stale lines after an in-place child change: %q", got)
	}
}

// sliceBackedChild is a slice-backed Component: its dynamic type is not comparable,
// so a Go interface == panics. The reference compares children by JavaScript
// object identity, which is total. The transcript's preparedFrameLines is such a
// component, and layout.go already renders those uncached for this reason.
type sliceBackedChild []string

func (child sliceBackedChild) Render(int) []string { return child }
func (sliceBackedChild) Invalidate()               {}

// TestContainerRendersASliceBackedChild: Container.Render's cache compared
// cached and current children with a bare interface ==, which panics when the
// child is slice-backed, so a Container holding one could not render twice
// (D627). The comparison now recovers once per walk and treats the child as
// changed, and a later replacement is still picked up.
func TestContainerRendersASliceBackedChild(t *testing.T) {
	for _, skip := range []bool{false, true} {
		box := &Container{SkipUnchangedChildren: skip}
		box.AddChild(sliceBackedChild{"a"})
		// Render returns the container's own cache backing array, which the next
		// frame rewrites, so each frame is copied before it is compared.
		first := append([]string(nil), box.Render(10)...)
		BumpContentRevision()
		second := append([]string(nil), box.Render(10)...)
		box.Children[0] = sliceBackedChild{"b"}
		BumpContentRevision()
		third := append([]string(nil), box.Render(10)...)
		if len(first) != 1 || first[0] != "a" || len(second) != 1 || second[0] != "a" {
			t.Fatalf("skip=%v rendered %q then %q, want [a] [a]", skip, first, second)
		}
		if len(third) != 1 || third[0] != "b" {
			t.Fatalf("skip=%v replacement rendered %q, want [b]", skip, third)
		}
	}
}

// rebuildingEqualChild returns a fresh equal line slice every render, like a
// component that rebuilds its output without changing it.
type rebuildingEqualChild struct {
	lines []string
}

func (c *rebuildingEqualChild) Render(int) []string {
	c.lines = []string{"stable line"}
	return c.lines
}
func (*rebuildingEqualChild) Invalidate() {}

// pi v1.11.0 cd45ff1aa tui.ts renderChildLines: a new array with equal lines
// replaces the cached entry, so the next frame compares by identity instead of
// line by line.
func TestContainerAdoptsRebuiltEqualChildLines(t *testing.T) {
	child := &rebuildingEqualChild{}
	container := &Container{}
	container.AddChild(child)
	first := container.Render(20)
	second := container.Render(20)
	if len(first) == 0 || &first[0] != &second[0] {
		t.Fatal("unchanged container rebuilt its joined lines")
	}
	if len(container.cacheChildren) != 1 || len(container.cacheChildren[0]) == 0 ||
		&container.cacheChildren[0][0] != &child.lines[0] {
		t.Fatal("container kept the old child line array after an equal rebuild")
	}
}

// Port of packages/tui/test/container.test.ts "joins nested plain containers
// once, at the outermost container" (pi v1.11.0 8016c2298): a nested plain
// Container keeps its children's entries unjoined, so only the outermost
// container builds the joined line array; rendering the inner one directly
// still works.
func TestContainerNestedPlainContainerJoinsOnce(t *testing.T) {
	message := NewText("message", 0, 0, nil)
	chat := &Container{}
	chat.AddChild(message)
	document := &Container{}
	document.AddChild(NewText("header", 0, 0, nil))
	document.AddChild(chat)

	trim := func(lines []string) []string {
		out := make([]string, len(lines))
		for i, line := range lines {
			out[i] = strings.TrimRight(line, " ")
		}
		return out
	}
	first := trim(document.Render(20))
	message.SetText("changed")
	changed := trim(document.Render(20))

	if !slices.Equal(first, []string{"header", "message"}) {
		t.Fatalf("first render = %q, want [header message]", first)
	}
	if !slices.Equal(changed, []string{"header", "changed"}) {
		t.Fatalf("changed render = %q, want [header changed]", changed)
	}
	if document.joinCount != 2 {
		t.Fatalf("outer joined %d times across two frames, want 2", document.joinCount)
	}
	if chat.joinCount != 0 {
		t.Fatalf("inner plain container joined %d times while nested, want 0", chat.joinCount)
	}
	if got := trim(chat.Render(20)); !slices.Equal(got, []string{"changed"}) {
		t.Fatalf("inner direct render = %q, want [changed]", got)
	}
	if chat.joinCount != 1 {
		t.Fatalf("inner direct render joined %d times, want 1", chat.joinCount)
	}
}

// pi v1.11.0 8016c2298 packages/tui/test/container.test.ts: an unchanged nested
// container keeps the outer joined lines, and a later child change reaches the
// frame.
func TestContainerNestedUnchangedKeepsOuterLines(t *testing.T) {
	chat := &Container{}
	chat.AddChild(NewText("message", 0, 0, nil))
	document := &Container{}
	document.AddChild(chat)
	document.AddChild(NewSpacer(1))
	first := document.Render(20)
	second := document.Render(20)
	if len(first) == 0 || &first[0] != &second[0] {
		t.Fatal("unchanged nested container rebuilt the outer joined lines")
	}
	chat.AddChild(NewText("next", 0, 0, nil))
	got := []string{}
	for _, line := range document.Render(20) {
		got = append(got, strings.TrimRight(line, " "))
	}
	if !slices.Equal(got, []string{"message", "next", ""}) {
		t.Fatalf("render after nested add = %q, want [message next empty]", got)
	}
}

type prefixedNestedContainer struct{ *Container }

func (p *prefixedNestedContainer) Render(width int) []string {
	lines := p.Container.Render(width)
	for i, line := range lines {
		lines[i] = "> " + line
	}
	return lines
}

// pi v1.11.0 8016c2298 packages/tui/test/container.test.ts: a container
// wrapper with its own Render is read through Render, not taken apart as a
// plain container.
func TestContainerNestedSubclassWithOwnRender(t *testing.T) {
	quoted := &prefixedNestedContainer{Container: &Container{}}
	quoted.AddChild(NewText("quoted", 0, 0, nil))
	outer := &Container{}
	outer.AddChild(quoted)
	lines := outer.Render(20)
	if len(lines) == 0 || strings.TrimRight(lines[0], " ") != "> quoted" {
		t.Fatalf("outer render = %q, want [> quoted]", lines)
	}
}

type nestedMouseTarget struct {
	name string
	hits *[]string
}

func (c *nestedMouseTarget) Render(int) []string { return []string{c.name} }
func (*nestedMouseTarget) Invalidate()           {}
func (c *nestedMouseTarget) HandleMouse(TuiMouseEvent) *TuiMouseDispatchResult {
	*c.hits = append(*c.hits, c.name)
	return &TuiMouseDispatchResult{Handled: true}
}

// pi v1.11.0 8016c2298 packages/tui/test/container.test.ts: mouse dispatch
// reads nested plain container entry heights.
func TestContainerNestedMouseDispatch(t *testing.T) {
	var hits []string
	inner := &Container{}
	inner.AddChild(&nestedMouseTarget{name: "a", hits: &hits})
	inner.AddChild(&nestedMouseTarget{name: "b", hits: &hits})
	outer := &Container{}
	outer.AddChild(&nestedMouseTarget{name: "top", hits: &hits})
	outer.AddChild(inner)
	outer.Render(20)
	wheel := func(y int) TuiMouseEvent {
		return TuiMouseEvent{Type: MouseWheel, HasWheel: true, WheelDelta: -1, Width: 20, Height: 3, Y: y}
	}
	outer.HandleMouse(wheel(2))
	outer.HandleMouse(wheel(0))
	if !slices.Equal(hits, []string{"b", "top"}) {
		t.Fatalf("mouse hits = %q, want [b top]", hits)
	}
}

// pi v1.11.0 8016c2298: nested plain containers still update their suffix when
// a non-tail message changes or changes line count, including through more than
// one nested container.
func TestContainerNestedJoinUpdatesChangedMiddle(t *testing.T) {
	trim := func(lines []string) []string {
		out := make([]string, len(lines))
		for i, line := range lines {
			out[i] = strings.TrimRight(line, " ")
		}
		return out
	}
	first := NewText("first", 0, 0, nil)
	middle := NewText("middle", 0, 0, nil)
	last := NewText("last", 0, 0, nil)
	group := &Container{}
	group.AddChild(first)
	group.AddChild(middle)
	chat := &Container{}
	chat.AddChild(last)
	chat.AddChild(group)
	document := &Container{}
	document.AddChild(NewText("head", 0, 0, nil))
	document.AddChild(chat)
	document.AddChild(NewText("foot", 0, 0, nil))

	if got := trim(document.Render(20)); !slices.Equal(got, []string{"head", "last", "first", "middle", "foot"}) {
		t.Fatalf("initial render = %q", got)
	}
	middle.SetText("middle one\nmiddle two")
	if got := trim(document.Render(20)); !slices.Equal(got, []string{"head", "last", "first", "middle one", "middle two", "foot"}) {
		t.Fatalf("render after middle grew = %q", got)
	}
	middle.SetText("m")
	if got := trim(document.Render(20)); !slices.Equal(got, []string{"head", "last", "first", "m", "foot"}) {
		t.Fatalf("render after middle shrank = %q", got)
	}
	if document.joinCount != 3 || group.joinCount != 0 || chat.joinCount != 0 {
		t.Fatalf("joins doc=%d group=%d chat=%d, want 3 0 0", document.joinCount, group.joinCount, chat.joinCount)
	}
}
