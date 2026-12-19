package interactive

import (
	"slices"
	"strings"
	"testing"

	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

func newUIStateTestState(t *testing.T, embedStatus bool) (*InteractiveUIState, *CustomEditor) {
	t.Helper()
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	screen := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	state := NewInteractiveUIState(screen)
	state.StatusContainer = &tui.Container{}
	state.ChatContainer = &tui.Container{}
	state.WidgetContainerAbove = &tui.Container{}
	state.WidgetContainerBelow = &tui.Container{}
	state.FooterContainer = &tui.Container{}
	state.HeaderContainer = &tui.Container{}
	editor := NewCustomEditor(editorTestHost{}, tui.EditorTheme{}, NewAppKeybindingsManager(nil, ""), CustomEditorOptions{
		EmbedWorkingStatus: embedStatus,
	})
	state.Editor = editor
	state.DefaultEditor = editor
	return state, editor
}

func renderContainer(t *testing.T, container *tui.Container) []string {
	t.Helper()
	lines := container.Render(30)
	for index, line := range lines {
		lines[index] = strings.TrimRight(line, " ")
	}
	return lines
}

// TestUIStateWidgets covers the widget lifecycle and rendering.
func TestUIStateWidgets(t *testing.T) {
	state, _ := newUIStateTestState(t, false)

	// Empty above container keeps its spacer.
	state.RenderWidgets()
	if got := renderContainer(t, state.WidgetContainerAbove); len(got) != 1 || got[0] != "" {
		t.Fatalf("empty above = %v", got)
	}
	if got := renderContainer(t, state.WidgetContainerBelow); len(got) != 0 {
		t.Fatalf("empty below = %v", got)
	}

	// A string widget renders its lines with padding and a leading spacer.
	state.SetExtensionWidget("w1", []string{"one", "two"}, true, ExtensionWidgetOptions{})
	got := renderContainer(t, state.WidgetContainerAbove)
	if len(got) != 3 {
		t.Fatalf("above lines = %v", got)
	}
	if got[0] != "" || strings.TrimSpace(got[1]) != "one" || strings.TrimSpace(got[2]) != "two" {
		t.Fatalf("above = %v", got)
	}

	// A below-editor widget has no leading spacer.
	state.SetExtensionWidget("w2", []string{"below"}, true, ExtensionWidgetOptions{Placement: "belowEditor"})
	below := renderContainer(t, state.WidgetContainerBelow)
	if len(below) != 1 || strings.TrimSpace(below[0]) != "below" {
		t.Fatalf("below = %v", below)
	}
	if keys := state.WidgetKeysAbove(); len(keys) != 1 || keys[0] != "w1" {
		t.Fatalf("above keys = %v", keys)
	}
	if keys := state.WidgetKeysBelow(); len(keys) != 1 || keys[0] != "w2" {
		t.Fatalf("below keys = %v", keys)
	}

	// Truncation at the line limit adds the note.
	many := make([]string, 0, MaxWidgetLines+3)
	for range MaxWidgetLines + 3 {
		many = append(many, "line")
	}
	state.SetExtensionWidget("w3", many, true, ExtensionWidgetOptions{})
	rendered := strings.Join(renderContainer(t, state.WidgetContainerAbove), "\n")
	if !strings.Contains(rendered, "... (widget truncated)") {
		t.Fatalf("missing truncation note: %q", rendered)
	}
	// w1 + w3 above: spacer + w1 (2 lines) + w3 (10 lines + note).
	if count := strings.Count(rendered, "line"); count != MaxWidgetLines {
		t.Fatalf("truncated line count = %d", count)
	}

	// Replacing a widget removes the old one (same placement).
	state.SetExtensionWidget("w3", []string{"replaced"}, true, ExtensionWidgetOptions{})
	rendered = strings.Join(renderContainer(t, state.WidgetContainerAbove), "\n")
	if strings.Contains(rendered, "truncated") || !strings.Contains(rendered, "replaced") {
		t.Fatalf("replace failed: %q", rendered)
	}

	// Removing with hasContent=false and clearing everything.
	state.SetExtensionWidget("w3", nil, false, ExtensionWidgetOptions{})
	if keys := state.WidgetKeysAbove(); len(keys) != 1 || keys[0] != "w1" {
		t.Fatalf("above keys after remove = %v", keys)
	}
	state.ClearExtensionWidgets()
	if keys := state.WidgetKeysAbove(); len(keys) != 0 {
		t.Fatalf("above keys after clear = %v", keys)
	}
	if keys := state.WidgetKeysBelow(); len(keys) != 0 {
		t.Fatalf("below keys after clear = %v", keys)
	}
}

// TestUIStateStatus covers the status indicator transitions.
func TestUIStateStatus(t *testing.T) {
	state, editor := newUIStateTestState(t, true)

	working := NewWorkingStatusIndicator(state.UI, "Working...", nil, nil)
	state.ShowStatusIndicator(working)
	if state.ActiveStatusIndicator != StatusIndicatorLike(working) {
		t.Fatal("indicator not stored")
	}
	if !state.activeWorkingEmbedded {
		t.Fatal("indicator should be embedded")
	}
	if editor.GetWorkingStatusIndicator() != working {
		t.Fatal("indicator not set on the editor")
	}
	if len(state.StatusContainer.Children) != 0 {
		t.Fatal("status container should stay empty when embedded")
	}

	// A non-working kind is filtered out when a kind is given.
	state.ClearStatusIndicator(StatusRetry, true)
	if state.ActiveStatusIndicator == nil {
		t.Fatal("mismatched kind cleared the indicator")
	}

	// Clearing the working indicator removes it from the editor.
	state.ClearStatusIndicator(StatusWorking, true)
	if state.ActiveStatusIndicator != nil || editor.GetWorkingStatusIndicator() != nil {
		t.Fatal("indicator not cleared")
	}
	if len(state.StatusContainer.Children) != 0 {
		t.Fatal("idle status added after an embedded indicator")
	}

	// Without an embedding editor the indicator lands in the status container
	// and clearing it shows the idle status in regular mode with clear-on-shrink.
	plain, _ := newUIStateTestState(t, false)
	plain.TuiMode = "regular"
	plain.UI.SetClearOnShrink(true)
	indicator := NewWorkingStatusIndicator(plain.UI, "Working...", nil, nil)
	plain.ShowStatusIndicator(indicator)
	if len(plain.StatusContainer.Children) != 1 {
		t.Fatal("indicator not added to the container")
	}
	plain.ClearStatusIndicator(StatusWorking, true)
	if len(plain.StatusContainer.Children) != 1 {
		t.Fatal("idle status not added")
	}
	if _, ok := plain.StatusContainer.Children[0].(*IdleStatus); !ok {
		t.Fatalf("idle status type = %T", plain.StatusContainer.Children[0])
	}

	// clear-on-shrink off -> nothing added.
	noShrink, _ := newUIStateTestState(t, false)
	noShrink.TuiMode = "regular"
	noShrink.UI.SetClearOnShrink(false)
	noShrink.ShowStatusIndicator(NewWorkingStatusIndicator(noShrink.UI, "Working...", nil, nil))
	noShrink.ClearStatusIndicator(StatusWorking, true)
	if len(noShrink.StatusContainer.Children) != 0 {
		t.Fatal("idle status added with clear-on-shrink off")
	}

	// setWorkingVisible(false) clears the working indicator.
	visibleState, _ := newUIStateTestState(t, true)
	visibleState.ShowWorkingStatusIndicator("high")
	if visibleState.ActiveStatusIndicator == nil {
		t.Fatal("working indicator not shown")
	}
	visibleState.SetWorkingVisible(false, true)
	if visibleState.ActiveStatusIndicator != nil {
		t.Fatal("working indicator not cleared")
	}
	visibleState.SetWorkingVisible(true, true)
	if visibleState.ActiveStatusIndicator == nil || visibleState.ActiveStatusIndicator.IndicatorKind() != StatusWorking {
		t.Fatal("working indicator not restored while streaming")
	}

	// setWorkingIndicator updates the active working indicator's options.
	options := &tui.LoaderIndicatorOptions{Frames: []string{"*"}, HasFrames: true, IntervalMS: 1000}
	visibleState.SetWorkingIndicator(options)
	if visibleState.WorkingIndicatorOptions != options {
		t.Fatal("options not stored")
	}
}

// TestUIStateHiddenThinkingLabel covers the label propagation.
func TestUIStateHiddenThinkingLabel(t *testing.T) {
	state, _ := newUIStateTestState(t, false)
	assistant := NewAssistantMessageComponent(nil, false, nil, "", 0, nil)
	state.ChatContainer.AddChild(assistant)
	state.SetHiddenThinkingLabel(new("Hidden"))
	if assistant.hiddenThinkingLabel != "Hidden" {
		t.Fatalf("label = %q", assistant.hiddenThinkingLabel)
	}
	state.SetHiddenThinkingLabel(nil)
	if assistant.hiddenThinkingLabel != state.DefaultHiddenThinkingLabel {
		t.Fatalf("default label = %q", assistant.hiddenThinkingLabel)
	}
}

// TestUIStateFooterAndHeader covers the custom footer/header swapping.
func TestUIStateFooterAndHeader(t *testing.T) {
	state, _ := newUIStateTestState(t, false)
	state.Footer = NewFooterComponent(&fakeFooterSession{}, &fakeFooterData{statuses: map[string]string{}})
	state.SetExtensionFooter(nil)
	if len(state.FooterContainer.Children) != 1 || state.FooterContainer.Children[0] != tui.Component(state.Footer) {
		t.Fatal("built-in footer not restored")
	}
	custom := &staticRendererComponent{lines: []string{"custom footer"}}
	state.SetExtensionFooter(func() tui.Component { return custom })
	if len(state.FooterContainer.Children) != 1 || state.FooterContainer.Children[0] != tui.Component(custom) {
		t.Fatal("custom footer not installed")
	}
	state.SetExtensionFooter(nil)
	if state.FooterContainer.Children[0] != tui.Component(state.Footer) {
		t.Fatal("built-in footer not restored after custom")
	}

	builtIn := &staticRendererComponent{lines: []string{"header"}}
	state.BuiltInHeader = builtIn
	state.HeaderContainer.AddChild(builtIn)
	customHeader := NewExpandableText(func() string { return "collapsed" }, func() string { return "expanded" }, false, 0, 0)
	state.Display = &DisplayOptions{ToolOutputExpanded: true}
	state.SetExtensionHeader(func() tui.Component { return customHeader })
	if len(state.HeaderContainer.Children) != 1 || state.HeaderContainer.Children[0] != tui.Component(customHeader) {
		t.Fatal("custom header not installed")
	}
	if lines := customHeader.Render(20); strings.TrimSpace(lines[0]) != "expanded" {
		t.Fatalf("custom header expansion = %v", lines)
	}
	state.SetExtensionHeader(nil)
	if state.HeaderContainer.Children[0] != tui.Component(builtIn) {
		t.Fatal("built-in header not restored")
	}
}

// TestUIStateInputListeners covers the terminal input listener registry.
func TestUIStateInputListeners(t *testing.T) {
	state, _ := newUIStateTestState(t, false)
	unsubscribe := state.AddExtensionTerminalInputListener(func(data string) tui.TuiInputListenerResult {
		return tui.TuiInputListenerResult{}
	})
	if len(state.inputSubscriptions) != 1 {
		t.Fatalf("subscriptions = %d", len(state.inputSubscriptions))
	}
	unsubscribe()
	if len(state.inputSubscriptions) != 0 {
		t.Fatalf("subscriptions after unsubscribe = %d", len(state.inputSubscriptions))
	}
	state.AddExtensionTerminalInputListener(func(string) tui.TuiInputListenerResult { return tui.TuiInputListenerResult{} })
	state.ClearExtensionTerminalInputListeners()
	if len(state.inputSubscriptions) != 0 {
		t.Fatal("subscriptions not cleared")
	}
}

// TestUIStateRebindInputListenersRebindsOnTheNewRenderer covers the renderer
// swap: RebindExtensionTerminalInputListeners must re-register the handler on
// the current renderer instead of dropping it.
func TestUIStateRebindInputListenersRebindsOnTheNewRenderer(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	first := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	state := NewInteractiveUIState(first)
	calls := 0
	var got string
	state.AddExtensionTerminalInputListener(func(data string) tui.TuiInputListenerResult {
		calls++
		got = data
		return tui.TuiInputListenerResult{}
	})

	second := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	state.UI = second
	state.RebindExtensionTerminalInputListeners()

	if len(state.inputSubscriptions) != 1 {
		t.Fatalf("subscriptions after rebind = %d, want 1", len(state.inputSubscriptions))
	}
	if calls != 0 {
		t.Fatalf("the old renderer delivered %d calls, want none", calls)
	}
	second.HandleTerminalInput("x")
	if calls != 1 || got != "x" {
		t.Fatalf("rebound listener calls = %d got = %q, want one call with %q", calls, got, "x")
	}
}

// Reference: pi v1.10.0 (23b38e60d) interactive-mode.ts
// addExtensionTerminalInputListener stores each listener in a Set and
// rebindExtensionTerminalInputListeners re-registers them in insertion order.
// The port stored them in a Go map and rebound in randomized map order, so a
// renderer swap changed listener precedence for consuming handlers.
func TestUIStateRebindPreservesInputListenerOrder(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	state := NewInteractiveUIState(tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, ""))
	const count = 64
	var order []int
	for id := range count {
		id := id
		state.AddExtensionTerminalInputListener(func(string) tui.TuiInputListenerResult {
			order = append(order, id)
			return tui.TuiInputListenerResult{}
		})
	}
	state.UI = tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	state.RebindExtensionTerminalInputListeners()
	state.UI.HandleTerminalInput("x")
	want := make([]int, count)
	for i := range want {
		want[i] = i
	}
	if !slices.Equal(order, want) {
		t.Fatalf("listener order after rebind = %v, want %v", order[:8], want[:8])
	}
}

// TestUIStateReset covers the reset surface.
func TestUIStateReset(t *testing.T) {
	state, _ := newUIStateTestState(t, true)
	footerData := coding.NewFooterDataProvider(t.TempDir(), coding.FooterDataProviderOptions{DisableWatch: true})
	footerData.SetExtensionStatus("note", new("busy"))
	state.FooterData = footerData
	state.SetExtensionWidget("w", []string{"x"}, true, ExtensionWidgetOptions{})
	state.ShowWorkingStatusIndicator("off")
	state.SetHiddenThinkingLabel(new("Custom"))
	state.ResetExtensionUI()
	if got := state.FooterData.GetExtensionStatuses(); len(got) != 0 {
		t.Fatalf("extension statuses after reset = %v, want none", got)
	}
	if len(state.WidgetKeysAbove()) != 0 {
		t.Fatal("widgets not cleared")
	}
	if state.WorkingVisible != true || state.WorkingMessage != "" {
		t.Fatal("working state not reset")
	}
	if state.ActiveStatusIndicator == nil || state.ActiveStatusIndicator.IndicatorKind() != StatusWorking {
		t.Fatal("working indicator lost")
	}
	if state.hiddenThinkingLabel != state.DefaultHiddenThinkingLabel {
		t.Fatalf("thinking label = %q", state.hiddenThinkingLabel)
	}
}

// ansiBefore returns the escape sequence immediately preceding the first
// occurrence of needle (the colour a renderer applied to it).
func ansiBefore(t *testing.T, text string, needle string) string {
	t.Helper()
	index := strings.Index(text, needle)
	if index < 0 {
		t.Fatalf("no %q in %q", needle, text)
	}
	start := strings.LastIndex(text[:index], "\x1b[")
	if start < 0 {
		t.Fatalf("no escape before %q in %q", needle, text)
	}
	end := strings.Index(text[start:], "m")
	if end < 0 {
		t.Fatalf("unterminated escape before %q in %q", needle, text)
	}
	return text[start : start+end+1]
}

// firstSpinnerFrame returns the loader's braille glyph in a rendered line.
func firstSpinnerFrame(t *testing.T, text string) string {
	t.Helper()
	for _, r := range text {
		if r >= 0x2800 && r <= 0x28FF {
			return string(r)
		}
	}
	t.Fatalf("no spinner frame in %q", text)
	return ""
}

// The working spinner has to resolve its colour per render, like upstream
// (text => (this.editor.borderColor ?? ...)(text)). Capturing the border-colour
// function instead left the spinner and its message in the previous colour when
// the border was recoloured afterwards — the spinner in a different colour from
// the horizontal lines it sits between.
func TestWorkingSpinnerFollowsTheBorderColour(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	// Spinner first, then the border colour is re-applied: the order that
	// exposed the stale capture (thinking level, model or bash mode changes
	// recolour the border mid-session).
	app.uiState.ShowWorkingStatusIndicator("medium")
	app.queue.UpdateEditorBorderColor()

	border := app.defaultEditor.renderTopBorder(40, 0)
	lineColor := ansiBefore(t, border, "─")
	if got := ansiBefore(t, border, "Working"); got != lineColor {
		t.Errorf("the working message is %s but the border lines are %s", got, lineColor)
	}
	if got := ansiBefore(t, border, firstSpinnerFrame(t, border)); got != lineColor {
		t.Errorf("the spinner is %s but the border lines are %s", got, lineColor)
	}
}

// TestExtensionWidgetsRenderInRegistrationOrder covers the widget order. The
// reference renders `extensionWidgetsAbove.values()`, a Map, so widgets appear in
// registration order. The port sorted the keys, which put them in the wrong
// visual order; registration order is now recorded alongside each map, the way
// CustomEditor already keeps its action order.
func TestExtensionWidgetsRenderInRegistrationOrder(t *testing.T) {
	state, _ := newUIStateTestState(t, true)
	for _, key := range []string{"zeta", "alpha", "middle"} {
		state.SetExtensionWidget(key, []string{key}, true, ExtensionWidgetOptions{})
	}
	rendered := func() []string {
		var lines []string
		for _, line := range renderContainer(t, state.WidgetContainerAbove) {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				lines = append(lines, trimmed)
			}
		}
		return lines
	}
	if got, want := rendered(), []string{"zeta", "alpha", "middle"}; !slices.Equal(got, want) {
		t.Fatalf("order = %q, want registration order %q", got, want)
	}
	// The reference deletes the key from both maps before setting it again, so a
	// re-registered widget is a fresh insertion and moves to the end.
	state.SetExtensionWidget("alpha", []string{"alpha2"}, true, ExtensionWidgetOptions{})
	if got, want := rendered(), []string{"zeta", "middle", "alpha2"}; !slices.Equal(got, want) {
		t.Fatalf("after replace = %q, want %q", got, want)
	}
	state.SetExtensionWidget("zeta", nil, false, ExtensionWidgetOptions{})
	if got, want := rendered(), []string{"middle", "alpha2"}; !slices.Equal(got, want) {
		t.Fatalf("after remove = %q, want %q", got, want)
	}
	// Below-editor widgets keep their own order.
	for _, key := range []string{"bottom", "apex"} {
		state.SetExtensionWidget(key, []string{key}, true, ExtensionWidgetOptions{Placement: "belowEditor"})
	}
	if got, want := state.WidgetKeysBelow(), []string{"bottom", "apex"}; !slices.Equal(got, want) {
		t.Fatalf("below order = %q, want %q", got, want)
	}
}

// Reference: pi v1.10.0 (23b38e60d) modes/interactive/interactive-mode.ts
// addExtensionTerminalInputListener returns a closure over the mutable
// subscription, so after rebindExtensionTerminalInputListeners updates its
// unsubscribe field, calling the returned unsubscribe removes the listener from
// the current renderer.
func TestUIStateReboundListenerUnsubscribeRemovesCurrentListener(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	first := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	state := NewInteractiveUIState(first)
	calls := 0
	unsubscribe := state.AddExtensionTerminalInputListener(func(string) tui.TuiInputListenerResult {
		calls++
		return tui.TuiInputListenerResult{}
	})

	second := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	state.UI = second
	state.RebindExtensionTerminalInputListeners()
	second.HandleTerminalInput("x")
	if calls != 1 {
		t.Fatalf("rebound listener calls = %d, want 1", calls)
	}

	unsubscribe()
	calls = 0
	second.HandleTerminalInput("y")
	if calls != 0 {
		t.Fatalf("unsubscribed rebound listener still ran %d times", calls)
	}
	if len(state.inputSubscriptions) != 0 {
		t.Fatalf("subscriptions after unsubscribe = %d", len(state.inputSubscriptions))
	}
}

// Reference: pi v1.10.0 (23b38e60d) modes/interactive/interactive-mode.ts
// setExtensionWidget renders the truncation notice with ThemedText, so a theme
// change recolors it.
func TestUIStateWidgetTruncationFollowsThemeChanges(t *testing.T) {
	state, _ := newUIStateTestState(t, false)
	lines := make([]string, MaxWidgetLines+1)
	for i := range lines {
		lines[i] = "line"
	}
	state.SetExtensionWidget("w", lines, true, ExtensionWidgetOptions{})
	dark := ActiveTheme()
	before := strings.Join(state.WidgetContainerAbove.Render(80), "\n")
	if want := dark.Fg("muted", "... (widget truncated)"); !strings.Contains(before, want) {
		t.Fatalf("dark widget truncation missing %q: %q", want, before)
	}

	InitTheme("light", false)
	light := ActiveTheme()
	state.WidgetContainerAbove.Invalidate()
	after := strings.Join(state.WidgetContainerAbove.Render(80), "\n")
	if want := light.Fg("muted", "... (widget truncated)"); !strings.Contains(after, want) {
		t.Fatalf("light widget truncation missing %q: %q", want, after)
	}
}
