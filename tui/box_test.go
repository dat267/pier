package tui

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// Pinned pi v1.4.0 packages/tui/src/components/box.ts removes Box children
// with Array.splice and replaces the render mouse layout on the next successful
// render.
func TestBoxRemoveChildReleasesRenderedReferences(t *testing.T) {
	first := &changingFlatLines{lines: []string{"first component"}}
	removed := &changingFlatLines{lines: []string{"removed component"}}
	box := NewBox(0, 0, nil)
	box.AddChild(first)
	box.AddChild(removed)
	box.Render(80)

	box.RemoveChild(removed)
	box.Render(80)

	if refs := box.Children[:cap(box.Children)]; refs[1] != nil {
		t.Fatal("children backing slice retains removed component")
	}
	if refs := box.childLines[:cap(box.childLines)]; refs[1] != nil {
		t.Fatal("render scratch retains removed component lines")
	}
	if refs := box.mouseLayout[:cap(box.mouseLayout)]; refs[1].component != nil {
		t.Fatal("mouse layout retains removed component")
	}
}

// pi v1.10.0 23b38e60d packages/tui/src/components/box.ts: invalidateCache
// drops childLines on clear and removeChild, and render releases no child
// references while there are no children. The Go frame scratch must release
// them when the last child goes away.
func TestBoxEmptyingReleasesRenderedReferences(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		remove func(*Box)
	}{
		{"clear", func(box *Box) { box.Clear() }},
		{"remove last child", func(box *Box) { box.RemoveChild(box.Children[0]) }},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			child := &changingFlatLines{lines: []string{"removed component"}}
			box := NewBox(0, 0, nil)
			box.AddChild(child)
			box.Render(80)
			testCase.remove(box)
			if lines := box.Render(80); len(lines) != 0 {
				t.Fatalf("emptied box rendered %q", lines)
			}
			for _, lines := range box.childLines[:cap(box.childLines)] {
				if lines != nil {
					t.Fatal("child line scratch retains the removed component lines")
				}
			}
			for _, mouse := range box.mouseLayout[:cap(box.mouseLayout)] {
				if mouse.component != nil {
					t.Fatal("mouse layout retains the removed component")
				}
			}
		})
	}
}

// Replays the upstream text/box goldens (tui/testdata/box/generate.mjs): the
// same text, paddings, background and width this file builds, rendered once as a
// Text and once as a Box around an unpadded Text. A panel is that composition.

func boxGoldenTexts() map[string]string {
	return map[string]string{
		"empty":          "",
		"short":          "hello",
		"words":          "one two three four five six seven eight nine ten",
		"longWord":       "supercalifragilisticexpialidocious",
		"multiline":      "first line\nsecond line is longer\nthird",
		"trailingSpaces": "trailing   \nspaces   ",
		"wide":           "日本語のテキスト です",
		"emoji":          "😀 emoji 😀 text",
		"styled":         "\x1b[31mred\x1b[0m and \x1b[1mbold\x1b[0m",
		"indented":       "  two leading spaces",
	}
}

func TestTextAndBoxRenderingMatchTheReference(t *testing.T) {
	data, err := os.ReadFile("testdata/box/golden.json")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var records []struct {
		Component string   `json:"component"`
		Text      string   `json:"text"`
		PaddingX  int      `json:"paddingX"`
		PaddingY  int      `json:"paddingY"`
		BG        string   `json:"bg"`
		Width     int      `json:"width"`
		Lines     []string `json:"lines"`
	}
	if err := json.Unmarshal(data, &records); err != nil {
		t.Fatalf("decode golden: %v", err)
	}
	if len(records) == 0 {
		t.Fatal("golden is empty")
	}
	texts := boxGoldenTexts()
	background := func(name string) func(string) string {
		switch name {
		case "none":
			return nil
		case "marker":
			return func(text string) string { return "[" + text + "]" }
		default:
			t.Fatalf("golden names unknown background %q", name)
			return nil
		}
	}
	for _, record := range records {
		text, ok := texts[record.Text]
		if !ok {
			t.Fatalf("golden names unknown text %q", record.Text)
		}
		bg := background(record.BG)
		var got []string
		switch record.Component {
		case "text":
			got = NewText(text, record.PaddingX, record.PaddingY, bg).Render(record.Width)
		case "box":
			box := NewBox(record.PaddingX, record.PaddingY, bg)
			box.AddChild(NewText(text, 0, 0, nil))
			got = box.Render(record.Width)
		default:
			t.Fatalf("golden names unknown component %q", record.Component)
		}
		if len(got) != len(record.Lines) {
			t.Fatalf("%+v: %d lines, want %d\ngot %q\nwant %q", record, len(got), len(record.Lines), got, record.Lines)
		}
		for index := range got {
			if got[index] != record.Lines[index] {
				t.Errorf("%+v line %d:\ngot  %q\nwant %q", record, index, got[index], record.Lines[index])
			}
		}
	}
}

// animatorRecords is an Animator that counts how often the renderer asks it.
type animatorRecords struct{ calls *int }

func (a *animatorRecords) Render(int) []string { return []string{"x"} }
func (a *animatorRecords) Invalidate()         {}
func (a *animatorRecords) AnimationFrame(time.Time) (bool, time.Duration) {
	*a.calls++
	return true, time.Second
}

// The renderer caches the mounted animator list and re-walks only when the
// animation-tree revision moves or the one-second walk box expires. Every
// Container structural mutation bumps that revision, but Box's did not, so an
// animator mounted under a Box was not discovered until the box expired. This is
// a pier-only optimisation (the reference re-collects every frame), so the stale
// list is a port defect, not parity.
func TestBoxStructuralChangeReachesTheAnimatorWalk(t *testing.T) {
	var existing, added int
	renderer := NewRenderer(&recordingTerminal{width: 40, height: 10})
	box := NewBox(0, 0, nil)
	box.AddChild(&animatorRecords{calls: &existing})
	renderer.MountedRoots = func() []Component { return []Component{box} }

	renderer.NextAnimation()
	if existing != 1 {
		t.Fatalf("first walk asked the mounted animator %d times, want 1", existing)
	}
	box.AddChild(&animatorRecords{calls: &added})
	renderer.NextAnimation()
	if added == 0 {
		t.Fatal("the animator added to the Box was not discovered: the cached walk outlived the structural change")
	}
}

// A Box holding a slice-backed component (a value type Go cannot compare with ==)
// must render twice without panicking. matchCache compared the cached child with
// `!=`, which panics for such a type; the reference compares object identity with
// `===`, which never throws (packages/tui/src/components/box.ts).
func TestBoxRendersSliceBackedChildTwice(t *testing.T) {
	box := NewBox(1, 0, nil)
	box.AddChild(sliceBackedLines{"a", "b"})
	first := box.Render(20)
	second := box.Render(20)
	want := []string{" a" + strings.Repeat(" ", 18), " b" + strings.Repeat(" ", 18)}
	if !slices.Equal(first, want) || !slices.Equal(second, want) {
		t.Fatalf("lines = %q then %q, want %q", first, second, want)
	}
}

type sliceBackedLines []string

func (s sliceBackedLines) Render(int) []string { return []string(s) }
func (s sliceBackedLines) Invalidate()         {}

// pi v1.10.0 23b38e60d packages/tui/src/components/box.ts: addChild,
// setPaddingX and invalidate all clear childLines through invalidateCache, so
// the next handleMouse recomputes the child layout. Go caches the mouse layout
// separately and must drop it on the same changes.
func TestBoxMouseLayoutFollowsChildChanges(t *testing.T) {
	press := func(y int) TuiMouseEvent {
		return TuiMouseEvent{Type: MousePress, Button: MouseButtonLeft, X: 0, Y: y, Width: 20, Height: 10}
	}
	t.Run("add child", func(t *testing.T) {
		first := &mouseProbeComponent{lines: []string{"first"}}
		second := &mouseProbeComponent{lines: []string{"second"}}
		box := NewBox(0, 0, nil)
		box.AddChild(first)
		box.Render(20)
		if box.HandleMouse(press(0)) == nil {
			t.Fatal("first child did not handle the press")
		}
		box.AddChild(second)
		if box.HandleMouse(press(1)) == nil {
			t.Fatal("added child was not part of the mouse layout")
		}
	})
	t.Run("invalidate", func(t *testing.T) {
		child := &mouseProbeComponent{lines: []string{"one"}}
		box := NewBox(0, 0, nil)
		box.AddChild(child)
		box.Render(20)
		if box.HandleMouse(press(0)) == nil {
			t.Fatal("child did not handle the press")
		}
		child.lines = []string{"one", "two"}
		box.Invalidate()
		if box.HandleMouse(press(1)) == nil {
			t.Fatal("invalidated child height did not reach the mouse layout")
		}
	})
	t.Run("padding", func(t *testing.T) {
		child := &mouseProbeComponent{lines: []string{"one"}}
		box := NewBox(1, 0, nil)
		box.AddChild(child)
		box.Render(20)
		start := press(0)
		start.X = 1
		if box.HandleMouse(start) == nil {
			t.Fatal("child did not handle the press")
		}
		child.lines = []string{"one", "two"}
		box.SetPaddingX(2)
		event := press(1)
		event.X = 2
		event.Width = 22 // contentWidth stays 18, so only invalidation refreshes the layout
		if box.HandleMouse(event) == nil {
			t.Fatal("padding change kept the stale mouse layout")
		}
	})
}

type mouseProbeComponent struct{ lines []string }

func (c *mouseProbeComponent) Render(int) []string { return c.lines }
func (c *mouseProbeComponent) Invalidate()         {}
func (c *mouseProbeComponent) HandleMouse(TuiMouseEvent) *TuiMouseDispatchResult {
	return &TuiMouseDispatchResult{Handled: true}
}
