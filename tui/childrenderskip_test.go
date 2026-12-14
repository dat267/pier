package tui

import (
	"strings"
	"testing"
)

// countingVersioned is a versioned child that counts its Render calls.
type countingVersioned struct {
	*Container
	renders int
	// versionReads counts RenderVersion calls, so a test can tell the warm frame
	// (no reads) from the fast path (one read per child).
	versionReads int
}

func (c *countingVersioned) RenderVersion() (uint64, bool) {
	c.versionReads++
	return c.Container.RenderVersion()
}

func (c *countingVersioned) Render(width int) []string {
	c.renders++
	return c.Container.Render(width)
}

func hasLine(lines []string, want string) bool {
	for _, line := range lines {
		if strings.TrimRight(line, " ") == want {
			return true
		}
	}
	return false
}

// TestContainerSkipsUnchangedVersionedChildren pins the scroll fix: a
// SkipUnchangedChildren container does not call a child's Render while the
// child's revision is unchanged, and re-renders it once the revision bumps.
func TestContainerSkipsUnchangedVersionedChildren(t *testing.T) {
	chat := &Container{SkipUnchangedChildren: true}
	child := &countingVersioned{Container: &Container{}}
	child.Container.AddChild(NewText("hello", 0, 0, nil))
	chat.AddChild(child)

	if lines := chat.Render(40); !hasLine(lines, "hello") {
		t.Fatalf("first render = %q", lines)
	}
	if child.renders != 1 {
		t.Fatalf("renders = %d, want 1", child.renders)
	}
	chat.Render(40)
	chat.Render(40)
	if child.renders != 1 {
		t.Fatalf("unchanged child re-rendered: %d", child.renders)
	}

	// A revision change re-renders it and the new content reaches the parent.
	child.Clear()
	child.AddChild(NewText("world", 0, 0, nil))
	child.MarkDirty()
	if lines := chat.Render(40); !hasLine(lines, "world") {
		t.Fatalf("changed child lines = %q", lines)
	}
	if child.renders != 2 {
		t.Fatalf("renders = %d after a revision bump, want 2", child.renders)
	}
}

// TestContainerSkipTracksChildIdentityNotJustRevision guards the reuse path: a
// fresh child can share a revision (both start at 0), so the skip must match
// the component, not only the counter.
func TestContainerSkipTracksChildIdentityNotJustRevision(t *testing.T) {
	chat := &Container{SkipUnchangedChildren: true}
	first := &countingVersioned{Container: &Container{}}
	first.Container.AddChild(NewText("first", 0, 0, nil))
	chat.AddChild(first)
	if lines := chat.Render(40); !hasLine(lines, "first") {
		t.Fatalf("first render = %q", lines)
	}

	// Replace the child in place without dropping the parent's cache: a fresh
	// child at the same index shares revision 0.
	second := &countingVersioned{Container: &Container{}}
	second.Container.AddChild(NewText("second", 0, 0, nil))
	chat.Children[0] = second
	if lines := chat.Render(40); !hasLine(lines, "second") {
		t.Fatalf("stale lines served for a replaced child: %q", lines)
	}
}

// TestContainerWithoutSkipRendersChildrenEveryFrame pins the default.
func TestContainerWithoutSkipRendersChildrenEveryFrame(t *testing.T) {
	chat := &Container{}
	child := &countingVersioned{Container: &Container{}}
	child.Container.AddChild(NewText("hello", 0, 0, nil))
	chat.AddChild(child)
	chat.Render(40)
	chat.Render(40)
	if child.renders != 2 {
		t.Fatalf("renders = %d, want 2 without the skip", child.renders)
	}
}

// TestContainerBumpRevisionKeepsTheChildCache pins the narrow tick's signal:
// BumpRevision makes the parent re-render the child, but the child's own cache
// survives, so Render reuses its cached lines instead of re-flattening.
func TestContainerBumpRevisionKeepsTheChildCache(t *testing.T) {
	chat := &Container{SkipUnchangedChildren: true}
	child := &countingVersioned{Container: &Container{}}
	child.Container.AddChild(NewText("hello", 0, 0, nil))
	chat.AddChild(child)
	if lines := chat.Render(40); !hasLine(lines, "hello") {
		t.Fatalf("first render = %q", lines)
	}
	if child.renders != 1 {
		t.Fatalf("renders = %d, want 1", child.renders)
	}
	// The tick bumps only the revision; the parent re-renders the child.
	child.BumpRevision()
	if lines := chat.Render(40); !hasLine(lines, "hello") {
		t.Fatalf("render after BumpRevision = %q", lines)
	}
	if child.renders != 2 {
		t.Fatalf("renders = %d after BumpRevision, want 2", child.renders)
	}
}

// TestWarmFrameServesTheCacheWithoutReadingChildren pins D229's warm path: while
// no content mutation has happened anywhere in the tree, a SkipUnchangedChildren
// container serves its cached frame without snapshotting or reading a single
// child revision. renderWalks is the seam, so the check is a count and not a
// clock.
func TestWarmFrameServesTheCacheWithoutReadingChildren(t *testing.T) {
	chat := &Container{SkipUnchangedChildren: true}
	for range 4 {
		child := &countingVersioned{Container: &Container{}}
		child.Container.AddChild(NewText("hello", 0, 0, nil))
		chat.AddChild(child)
	}
	first := chat.Render(40)
	if chat.renderWalks != 1 {
		t.Fatalf("renderWalks = %d after the first frame, want 1", chat.renderWalks)
	}

	// A warm frame reads no child revision at all: the counters below stay put.
	// renderWalks cannot see this, because the fast path also avoids a walk while
	// it still reads every revision.
	for _, child := range chat.Children {
		child.(*countingVersioned).versionReads = 0
	}
	warm := chat.Render(40)
	for index, child := range chat.Children {
		if reads := child.(*countingVersioned).versionReads; reads != 0 {
			t.Fatalf("child %d read %d revisions on a warm frame, want 0", index, reads)
		}
	}
	if strings.Join(warm, "\n") != strings.Join(first, "\n") {
		t.Fatalf("warm frame differs:\n got %q\nwant %q", warm, first)
	}

	// Any content mutation anywhere invalidates the warm path. The next frame
	// then reads every child's revision once (the fast path) instead of walking
	// and re-flattening, so renderWalks stays 1 but the frame is rebuilt from
	// the caches rather than served whole.
	NewText("elsewhere", 0, 0, nil).SetText("mutated")
	updated := chat.Render(40)
	if chat.renderWalks != 1 {
		t.Fatalf("renderWalks = %d after an unrelated mutation, want 1 (the fast path, not a walk)", chat.renderWalks)
	}
	if strings.Join(updated, "\n") != strings.Join(first, "\n") {
		t.Fatalf("an unrelated mutation changed the frame:\n got %q\nwant %q", updated, first)
	}

	// A real child change reaches the frame: the child reports its own revision,
	// and the fast path re-renders exactly that child on the next frame.
	direct := &Container{SkipUnchangedChildren: true}
	text := NewText("hello", 0, 0, nil)
	direct.AddChild(text)
	if !hasLine(direct.Render(40), "hello") {
		t.Fatal("fixture did not render")
	}
	text.SetText("changed")
	if !hasLine(direct.Render(40), "changed") {
		t.Fatalf("child change did not reach the frame: %q", direct.Render(40))
	}
}
