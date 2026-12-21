package tui

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The TruncatedText and Loader rows come from tui/testdata/truncated-loader,
// which its generate.mjs reproduces from the pin; the SelectList and
// AltScreenFlashContainer rendering is pinned by tui/testdata/select-list and
// tui/testdata/altscreen, whose rosters are far larger (D725).

// loadTruncatedLoaderGolden reads the generated TruncatedText and Loader
// fixture. The select-list render rows it used to share are covered, far more
// broadly, by tui/testdata/select-list/golden.json (D725).
func loadTruncatedLoaderGolden(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile("testdata/truncated-loader/golden.json")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var cases []struct {
		Name  string   `json:"name"`
		Lines []string `json:"lines"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatalf("decode golden: %v", err)
	}
	out := make(map[string]string, len(cases))
	for _, c := range cases {
		// The fixture is JSON, but the compared form is a plain array literal
		// (the retired text golden's encoding), so the theme tags stay literal.
		encoded, err := json.Marshal(c.Lines)
		if err != nil {
			t.Fatalf("encode %q: %v", c.Name, err)
		}
		text := string(encoded)
		text = strings.ReplaceAll(text, "\\u003c", "<")
		text = strings.ReplaceAll(text, "\\u003e", ">")
		text = strings.ReplaceAll(text, "\\u0026", "&")
		out[c.Name] = text
	}
	return out
}

func identityFunc(text string) string { return text }

func plainSelectTheme() SelectListTheme {
	return SelectListTheme{
		SelectedPrefix: identityFunc,
		SelectedText:   identityFunc,
		Description:    identityFunc,
		ScrollInfo:     identityFunc,
		NoMatch:        identityFunc,
	}
}

func selectItems() []SelectItem {
	return []SelectItem{
		{Value: "alpha", Label: "alpha", Description: "The first letter"},
		{Value: "beta", Label: "beta"},
		{Value: "gamma", Label: "gamma", Description: "Third\nletter"},
		{Value: "delta", Label: "a-very-long-label-that-needs-truncation", Description: "Fourth"},
		{Value: "epsilon", Label: "epsilon", Description: "Fifth"},
		{Value: "zeta", Label: "zeta"},
		{Value: "eta", Label: "eta", Description: "Seventh"},
	}
}

// TestSelectListCallbacks verifies select/cancel/selection-change and mouse
// handling.
func TestSelectListCallbacks(t *testing.T) {
	theme := plainSelectTheme()
	selected := ""
	cancelled := false
	changes := 0
	list := NewSelectList(selectItems(), 5, theme, SelectListLayoutOptions{})
	list.OnSelect = func(item SelectItem) { selected = item.Value }
	list.OnCancel = func() { cancelled = true }
	list.OnSelectionChange = func(item SelectItem) { changes++ }

	list.HandleInput("\x1b[B")
	if selected != "" || changes != 1 {
		t.Fatalf("selected=%q changes=%d", selected, changes)
	}
	list.HandleInput("\r")
	if selected != "beta" {
		t.Fatalf("selected = %q", selected)
	}
	list.HandleInput("\x1b")
	if !cancelled {
		t.Fatal("cancel not dispatched")
	}

	// Wheel scrolling moves the selection and reports a render.
	previous := list.SelectedIndex()
	result := list.HandleMouse(TuiMouseEvent{Type: MouseWheel, HasWheel: true, WheelDelta: -1, Width: 60, Height: 5})
	if result == nil || !result.Handled || !result.Render || !result.HasRender {
		t.Fatalf("wheel result = %+v", result)
	}
	if list.SelectedIndex() != previous-1 {
		t.Fatalf("index = %d", list.SelectedIndex())
	}
	// Hover does not change the selection.
	before := list.SelectedIndex()
	if got := list.HandleMouse(TuiMouseEvent{Type: MouseMove, Button: MouseButtonLeft, Y: 2, Width: 60, Height: 5}); got != nil {
		t.Fatalf("move = %+v", got)
	}
	if list.SelectedIndex() != before {
		t.Fatal("hover changed the selection")
	}

	// Press focuses and selects; click confirms.
	clicked := ""
	list.OnSelect = func(item SelectItem) { clicked = item.Value }
	press := list.HandleMouse(TuiMouseEvent{Type: MousePress, Button: MouseButtonLeft, Y: 2, Width: 60, Height: 5})
	if press == nil || !press.Handled || !press.Focus {
		t.Fatalf("press = %+v", press)
	}
	if got := list.SelectedIndex(); got != 2 {
		t.Fatalf("press selected index = %d, want 2", got)
	}
	click := list.HandleMouse(TuiMouseEvent{Type: MouseClick, Button: MouseButtonLeft, Y: 2, Width: 60, Height: 5})
	if click == nil || !click.Handled || clicked != "gamma" {
		t.Fatalf("click = %+v clicked=%q, want gamma", click, clicked)
	}
	// Out-of-range rows are ignored.
	if got := list.HandleMouse(TuiMouseEvent{Type: MousePress, Button: MouseButtonLeft, Y: 99, Width: 60, Height: 5}); got != nil {
		t.Fatalf("row press = %+v", got)
	}
	// An empty list ignores mouse events.
	empty := NewSelectList(nil, 5, theme, SelectListLayoutOptions{})
	empty.SetFilter("nothing")
	if got := empty.HandleMouse(TuiMouseEvent{Type: MouseWheel, HasWheel: true, WheelDelta: 1}); got != nil {
		t.Fatalf("empty wheel = %+v", got)
	}
}

// TestTruncatedTextAgainstUpstreamGolden verifies the truncated text renders.
func TestTruncatedTextAgainstUpstreamGolden(t *testing.T) {
	golden := loadTruncatedLoaderGolden(t)

	checkInputGolden(t, golden, "truncate plain", NewTruncatedText("hello world", 1, 1).Render(10))
	checkInputGolden(t, golden, "truncate multi", NewTruncatedText("first\nsecond", 0, 0).Render(8))
	checkInputGolden(t, golden, "truncate ansi", NewTruncatedText("\x1b[31mred\x1b[0m and more", 1, 0).Render(9))
	checkInputGolden(t, golden, "truncate narrow", NewTruncatedText("abcdef", 2, 0).Render(4))
}

// TestLoaderAgainstUpstreamGolden verifies the loader rendering.
func TestLoaderAgainstUpstreamGolden(t *testing.T) {
	golden := loadTruncatedLoaderGolden(t)

	spinner := func(text string) string { return "<c>" + text + "</c>" }
	message := func(text string) string { return "<m>" + text + "</m>" }

	verbatim := NewLoader(nil, spinner, message, "Working", &LoaderIndicatorOptions{Frames: []string{"*"}, HasFrames: true, IntervalMS: 1000})
	checkInputGolden(t, golden, "loader verbatim", verbatim.Render(20))
	verbatim.Stop()

	custom := NewLoader(nil, spinner, message, "Working", &LoaderIndicatorOptions{Frames: []string{"x"}, HasFrames: true, IntervalMS: 1000})
	checkInputGolden(t, golden, "loader custom", custom.Render(20))
	custom.Stop()

	noFrame := NewLoader(nil, spinner, message, "Working", &LoaderIndicatorOptions{Frames: []string{}, HasFrames: true, IntervalMS: 1000})
	checkInputGolden(t, golden, "loader noframe", noFrame.Render(20))
	noFrame.SetMessage("Updated")
	checkInputGolden(t, golden, "loader message", noFrame.Render(20))
	noFrame.Stop()

	defaultFrames := NewLoader(nil, spinner, message, "Loading...", nil)
	defaultFrames.Stop()
	checkInputGolden(t, golden, "loader default-frame0", defaultFrames.Render(20))
}

// TestLoaderAnimation verifies that the animation advances and stops.
func TestLoaderAnimation(t *testing.T) {
	var renders atomic.Int64
	loader := NewLoader(&countingRequester{count: &renders}, identityFunc, identityFunc, "Working",
		&LoaderIndicatorOptions{Frames: []string{"1", "2", "3"}, HasFrames: true, IntervalMS: 5})
	first := loader.RenderedIndicator()
	deadline := 200
	for i := 0; i < deadline && loader.RenderedIndicator() == first; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if loader.RenderedIndicator() == first {
		t.Fatalf("animation did not advance from %q", first)
	}
	loader.Stop()
	stopped := loader.RenderedIndicator()
	time.Sleep(20 * time.Millisecond)
	if loader.RenderedIndicator() != stopped {
		t.Fatal("animation continued after stop")
	}
	if renders.Load() == 0 {
		t.Fatal("render was never requested")
	}
}

type countingRequester struct{ count *atomic.Int64 }

func (c *countingRequester) RequestRender(force bool) { c.count.Add(1) }

// TestCancellableLoader verifies the abort behaviour.
func TestCancellableLoader(t *testing.T) {
	loader := NewCancellableLoader(nil, identityFunc, identityFunc, "Working")
	aborted := false
	loader.OnAbort = func() { aborted = true }
	if loader.Aborted() {
		t.Fatal("must not start aborted")
	}
	loader.HandleInput("x")
	if loader.Aborted() {
		t.Fatal("plain key aborted the loader")
	}
	loader.HandleInput("\x1b")
	if !aborted || !loader.Aborted() {
		t.Fatal("escape did not abort")
	}
	select {
	case <-loader.Done():
	default:
		t.Fatal("done channel not closed")
	}
	loader.Dispose()
}

// TestMouseRegion verifies child-first dispatch.
func TestMouseRegion(t *testing.T) {
	child := &mouseRecordingComponent{}
	regionCalled := 0
	region := NewMouseRegion(child, func(event TuiMouseEvent) *TuiMouseDispatchResult {
		regionCalled++
		return &TuiMouseDispatchResult{Handled: true}
	})

	if got := region.HandleMouse(TuiMouseEvent{Y: 0, Width: 10, Height: 1}); got == nil || regionCalled != 0 {
		t.Fatalf("child dispatch = %+v region=%d", got, regionCalled)
	}

	plain := NewMouseRegion(probe("x"), func(event TuiMouseEvent) *TuiMouseDispatchResult {
		regionCalled++
		return nil
	})
	regionCalled = 0
	if got := plain.HandleMouse(TuiMouseEvent{Y: 0, Width: 10, Height: 1}); got != nil {
		t.Fatalf("fallback = %+v", got)
	}
	if regionCalled != 1 {
		t.Fatalf("region calls = %d", regionCalled)
	}
	if lines := plain.Render(3); len(lines) != 1 || lines[0] != "x  " {
		t.Fatalf("render = %q", lines)
	}
	plain.Invalidate()
}

// TestLoaderRenderAdvancesFrame pins loop-mode animation: the frame is
// derived from the clock (RenderedIndicatorAt), so every Render must show the
// current frame. Upstream's own setInterval mutated the text between frames;
// in loop mode the owner's animation tick is the only mutator, and nothing
// calls updateDisplay between paints, so a cached frame froze the spinner
// (the frozen compaction spinner regression).
func TestLoaderRenderAdvancesFrame(t *testing.T) {
	loader := NewLoader(nil, identityFunc, identityFunc, "Working",
		&LoaderIndicatorOptions{Frames: []string{"A", "B"}, HasFrames: true, IntervalMS: 5})
	first := strings.Join(loader.Render(20), "\n")
	// Move the clock three frames on by ageing the start rather than sleeping:
	// a wall-clock sleep made this test depend on scheduler latency, and a
	// Render that reuses the frame cached at start is what it must catch.
	loader.startedAt = loader.startedAt.Add(-15 * time.Millisecond)
	second := strings.Join(loader.Render(20), "\n")
	if first == second {
		t.Fatalf("Render did not advance the frame with the clock: %q and %q", first, second)
	}
	if !strings.Contains(second, "B") {
		t.Fatalf("second render = %q; want the next frame", second)
	}
}

func TestSelectListTruncateDescriptionHook(t *testing.T) {
	items := []SelectItem{{
		Value: "long", Label: "a-very-long-label-that-needs-truncation",
		Description: "a-very-long-description-that-needs-truncation",
	}}
	layout := SelectListLayoutOptions{
		TruncatePrimary: func(context SelectListTruncatePrimaryContext) string {
			return TruncateToWidth(context.Text, context.MaxWidth, "…", false)
		},
		TruncateDescription: func(text string, maxWidth int) string {
			return TruncateToWidth(text, maxWidth, "…", false)
		},
	}
	rendered := strings.Join(NewSelectList(items, 5, plainSelectTheme(), layout).Render(60), "\n")
	if count := strings.Count(rendered, "…"); count < 2 {
		t.Fatalf("both clipped columns need ellipses, got %d in %q", count, rendered)
	}
	defaultRendered := strings.Join(NewSelectList(items, 5, plainSelectTheme(), SelectListLayoutOptions{}).Render(60), "\n")
	if strings.Contains(defaultRendered, "…") {
		t.Fatalf("default truncation must stay unchanged: %q", defaultRendered)
	}
}

// TestSelectListSanitizesItemText pins the list against terminal control
// injection from its items (D451). Reference: pi v1.5.0 f9a26365
// components/select-list.ts renders `item.label || item.value` verbatim, while
// the port sanitizes untrusted terminal text (D342, D422).
//
// The reachable path is @-completion: a cloned repository can contain a file
// whose name carries escape sequences (Linux permits it), and the suggestion
// list draws it while the user types.
func TestSelectListSanitizesItemText(t *testing.T) {
	payload := "@\x1b[2J\x1b]52;c;cGF3bmVk\x07evil.go"
	list := NewSelectList([]SelectItem{{
		Value: payload, Label: payload, Description: payload,
	}}, 5, plainSelectTheme(), SelectListLayoutOptions{})
	lines := list.Render(100)
	if len(lines) != 1 || !strings.Contains(lines[0], "@evil.go") {
		t.Fatalf("sanitized render = %q, want one line containing @evil.go", lines)
	}
	for _, line := range lines {
		if strings.Contains(line, "\x1b[2J") || strings.Contains(line, "\x1b]52") {
			t.Fatalf("the list rendered item text raw: %q", line)
		}
	}
	// The value a caller inserts must stay exact: only the display is sanitized.
	if got := list.items[0].Value; got != payload {
		t.Fatalf("item value was rewritten: %q", got)
	}
}

// Replays the upstream fuzzy goldens (tui/testdata/fuzzy/generate.mjs). The
// scores are compared with a tolerance because the port's ASCII fast path sums
// the same terms in a different order; the filter order must match exactly,
// since it is what the user sees in a completion list.

func TestFuzzyMatchingMatchesTheReference(t *testing.T) {
	data, err := os.ReadFile("testdata/fuzzy/golden.json")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var records []struct {
		Query   string `json:"query"`
		Matches []struct {
			Text    string  `json:"text"`
			Matches bool    `json:"matches"`
			Score   float64 `json:"score"`
		} `json:"matches"`
		Candidates []string `json:"candidates"`
		Order      []string `json:"order"`
	}
	if err := json.Unmarshal(data, &records); err != nil {
		t.Fatalf("decode golden: %v", err)
	}
	if len(records) == 0 {
		t.Fatal("golden is empty")
	}
	const tolerance = 1e-9
	for _, record := range records {
		for _, want := range record.Matches {
			got := MatchFuzzy(record.Query, want.Text)
			if got.Matches != want.Matches || math.Abs(got.Score-want.Score) > tolerance {
				t.Errorf("MatchFuzzy(%q, %q) = {%v %v}, reference gives {%v %v}",
					record.Query, want.Text, got.Matches, got.Score, want.Matches, want.Score)
			}
		}
		if record.Order == nil {
			continue
		}
		filtered := FuzzyFilter(append([]string(nil), record.Candidates...), record.Query, func(text string) string { return text })
		if len(filtered) != len(record.Order) {
			t.Fatalf("FuzzyFilter(%q) returned %d items, reference gives %d", record.Query, len(filtered), len(record.Order))
		}
		for index := range filtered {
			if filtered[index] != record.Order[index] {
				t.Errorf("FuzzyFilter(%q) item %d = %q, reference gives %q", record.Query, index, filtered[index], record.Order[index])
				break
			}
		}
	}
}

// pi v1.10.0 23b38e60d packages/tui/src/components/loader.ts stop clears the
// interval but keeps currentFrame; the text rendered before Stop stays on the
// current frame. The Go clock-derived loader reset to frame 0 on Render after
// Stop.
func TestLoaderStopFreezesCurrentFrame(t *testing.T) {
	loader := NewLoader(nil, identityFunc, identityFunc, "Working",
		&LoaderIndicatorOptions{Frames: []string{"A", "B"}, HasFrames: true, IntervalMS: 5})
	loader.startedAt = loader.startedAt.Add(-5 * time.Millisecond)
	before := slices.Clone(loader.Render(20))
	if !strings.Contains(strings.Join(before, "\n"), "B") {
		t.Fatalf("pre-stop render = %q, want frame B", before)
	}
	loader.Stop()
	after := loader.Render(20)
	if !slices.Equal(after, before) {
		t.Fatalf("render after Stop = %q, want the frozen frame %q", after, before)
	}
}
