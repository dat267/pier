package interactive

import (
	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/tui"
)

// Port of src/modes/interactive/components/user-message.ts and
// custom-entry.ts.

const (
	osc133ZoneStart = "\x1b]133;A\x07"
	osc133ZoneEnd   = "\x1b]133;B\x07"
	osc133ZoneFinal = "\x1b]133;C\x07"
)

// UserMessageComponent renders a user message with the user background.
// zoneMarkedLines applies the OSC 133 zone markers to the first and last line
// of a component's rendered output. The lines it is given are a render cache
// shared with the parent — writing the markers into them in place grew the
// markers on every paint — so the marked lines are cached and rebuilt only when
// the container hands back a different slice.
type zoneMarkedLines struct {
	marked        []string
	source        []string
	sourceVersion uint64
}

// get applies the zone markers. version is the source container's render
// revision: a Container can reuse the same backing array across renders, so
// slice identity alone would return stale marked lines.
func (z *zoneMarkedLines) get(lines []string, version uint64) []string {
	if len(lines) == 0 {
		return lines
	}
	if len(z.source) == len(lines) && z.sourceVersion == version {
		return z.marked
	}
	marked := make([]string, len(lines))
	copy(marked, lines)
	marked[0] = osc133ZoneStart + marked[0]
	marked[len(marked)-1] = osc133ZoneEnd + osc133ZoneFinal + marked[len(marked)-1]
	z.marked = marked
	z.source = lines
	z.sourceVersion = version
	return marked
}

type UserMessageComponent struct {
	*tui.Container

	zones         zoneMarkedLines
	text          string
	markdownTheme tui.MarkdownTheme
	outputPad     int
	transformers  []MarkdownTransformer
}

// NewUserMessageComponent creates the component.
func NewUserMessageComponent(text string, markdownTheme *tui.MarkdownTheme, outputPad int, transformers []MarkdownTransformer) *UserMessageComponent {
	component := &UserMessageComponent{
		Container:    &tui.Container{},
		text:         text,
		outputPad:    outputPad,
		transformers: transformers,
	}
	if markdownTheme != nil {
		component.markdownTheme = *markdownTheme
	} else {
		component.markdownTheme = GetMarkdownTheme()
	}
	component.rebuild()
	return component
}

// SetOutputPad updates the horizontal padding.
func (c *UserMessageComponent) SetOutputPad(padding int) {
	c.outputPad = padding
	c.rebuild()
}

// SetText replaces the message text.
func (c *UserMessageComponent) SetText(text string) {
	c.text = text
	c.rebuild()
}

func (c *UserMessageComponent) rebuild() {
	c.Container.Clear()
	theme := ActiveTheme()
	transform := CreateMarkdownTransform("user", false, c.transformers)
	// The Markdown pads and colors its own background: a Box around it would
	// keep a second full-width copy of every line, with identical output
	// (upstream e792ba131).
	// A resumed session renders stored user messages here, so the text is
	// untrusted: the Markdown renderer forwards escape sequences, and the
	// terminal must never execute them (D342, D447).
	c.Container.AddChild(tui.NewMarkdown(tui.SanitizeUntrustedText(c.text), c.outputPad, 1, c.markdownTheme,
		&tui.DefaultTextStyle{
			Color:   func(content string) string { return theme.Fg("userMessageText", content) },
			BgColor: func(content string) string { return theme.Bg("userMessageBg", content) },
		},
		tui.MarkdownOptions{
			PreserveOrderedListMarkers: true,
			PreserveBackslashEscapes:   true,
			Transform:                  transform,
		}))
}

// Render renders the message with the OSC 133 zone markers.
func (c *UserMessageComponent) Render(width int) []string {
	lines := c.Container.Render(width)
	version, _ := c.Container.RenderVersion()
	return c.zones.get(lines, version)
}

// RenderVersion forwards the content container's revision.
func (c *UserMessageComponent) RenderVersion() (uint64, bool) {
	return c.Container.RenderVersion()
}

// EntryRenderer renders a custom session entry (extension surface; the
// extension runtime itself is out of scope: D41).
type EntryRenderer func(entry CustomEntry, options EntryRenderOptions, theme *Theme) tui.Component

// EntryRenderOptions configure the entry rendering.
type EntryRenderOptions struct {
	Expanded bool
}

// CustomEntry is a custom session entry payload.
type CustomEntry struct {
	CustomType string
	Data       any
}

// CustomEntryComponent renders a custom session entry.
type CustomEntryComponent struct {
	*tui.Container

	entry     CustomEntry
	renderer  EntryRenderer
	custom    tui.Component
	expanded  bool
	outputPad int
}

// NewCustomEntryComponent creates the component. outputPad is the interactive
// mode's configured pad, which upstream passes as the third constructor argument
// (interactive-mode.ts:4084); a negative value keeps the default of 1.
func NewCustomEntryComponent(entry CustomEntry, renderer EntryRenderer, outputPad int) *CustomEntryComponent {
	if outputPad < 0 {
		outputPad = 1
	}
	component := &CustomEntryComponent{
		Container: &tui.Container{},
		entry:     entry,
		renderer:  renderer,
		outputPad: outputPad,
	}
	component.rebuild()
	return component
}

// SetOutputPad updates the horizontal padding (upstream setOutputPad).
func (c *CustomEntryComponent) SetOutputPad(padding int) {
	if c.outputPad == padding {
		return
	}
	c.outputPad = padding
	c.rebuild()
}

// HasContent reports whether the renderer produced a component.
func (c *CustomEntryComponent) HasContent() bool { return c.custom != nil }

// SetExpanded toggles the expanded state.
func (c *CustomEntryComponent) SetExpanded(expanded bool) {
	if c.expanded != expanded {
		c.expanded = expanded
		c.rebuild()
	}
}

// HandleMouse forwards clicks and publishes renderer-local changes to the
// transcript, which otherwise reuses this container's unchanged revision.
func (c *CustomEntryComponent) HandleMouse(event tui.TuiMouseEvent) *tui.TuiMouseDispatchResult {
	result := c.Container.HandleMouse(event)
	if result != nil && result.Handled {
		c.Container.MarkDirty()
	}
	return result
}

// Invalidate invalidates the children and rebuilds.
func (c *CustomEntryComponent) Invalidate() {
	c.Container.Invalidate()
	c.rebuild()
}

func (c *CustomEntryComponent) rebuild() {
	c.Container.Clear()
	c.custom = nil

	var component tui.Component
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				theme := ActiveTheme()
				message := errorMessage(recovered)
				box := tui.NewBox(c.outputPad, 1, func(text string) string { return theme.Bg("customMessageBg", text) })
				// The customType is drawn from the session file and the panic text
				// can quote whatever caused it, so both render as data (D342, D422).
				box.AddChild(tui.NewText(theme.Fg("error",
					tui.SanitizeUntrustedText("["+c.entry.CustomType+"] renderer failed: "+message)), 0, 0, nil))
				component = box
			}
		}()
		component = c.renderer(c.entry, EntryRenderOptions{Expanded: c.expanded}, ActiveTheme())
	}()

	if component == nil {
		return
	}
	c.custom = component
	c.AddChild(tui.NewSpacer(1))
	c.AddChild(component)
}

// errorMessage renders a renderer's thrown value the way the reference's
// `error instanceof Error ? error.message : String(error)` does: an object
// reports "[object Object]", an array joins its items with commas. It used to
// return "unknown error" for anything but an error or a string.
func errorMessage(value any) string {
	if err, ok := value.(error); ok {
		return err.Error()
	}
	return ai.JSValueToString(value)
}
