package interactive

import (
	"bytes"
	"cmp"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of src/modes/interactive/components/tool-execution.ts: the tool call
// and result renderer with the default/self shells, the fallback rendering,
// the partial/error/success backgrounds, the preview truncation, and the
// expansion toggle.
//
// A tool result's image blocks render after the text result with one spacer
// each, in the result box or the self shell's container, when the terminal has
// an image protocol and show-images is on. The reference reuses the previous
// image component across updates when its source is unchanged; the port rebuilds
// it, which costs nothing measurable because the transcode is cached globally by
// source (tui/imagecomponent.go), as upstream's toPng is.

const fallbackPreviewLines = 10

// ToolRenderContext is passed to the tool renderers.
type ToolRenderContext struct {
	Args       any
	ToolCallID string
	// Invalidate rebuilds the rendered component. When called off the owner
	// loop it must be marshaled through Post.
	Invalidate func()
	// Post runs fn on the owner loop (the host's tui Post). Renderers that
	// compute off-loop must apply their component mutations through it; nil
	// means no owner loop is wired (standalone renderer/tests).
	Post             func(func())
	LastComponent    tui.Component
	State            any
	Cwd              string
	ExecutionStarted bool
	// OutputPad is the horizontal padding the transcript is using; a renderer with its own
	// shell applies it itself.
	OutputPad int
	// DurationMs is the tool's own execution time, recorded on the final result. Renderers
	// prefer it over wall-clock time between the events, so a replayed result shows the same
	// value instead of measuring nothing (upstream #10549).
	DurationMs   *int64
	ArgsComplete bool
	IsPartial    bool
	Expanded     bool
	ShowImages   bool
	IsError      bool
	// HasResult reports that the tool has produced a result, so a call renderer
	// can tell a running call from a finished one without a duration (a running
	// tool's clock lives in the call renderer, D493).
	HasResult bool
}

// ToolRenderResultOptions configure a result renderer.
type ToolRenderResultOptions struct {
	Expanded  bool
	IsPartial bool
}

// ToolRenderers is what the component needs from a tool: how to draw it.
type ToolRenderers struct {
	RenderShell  string // "" | "default" | "self"
	RenderCall   func(args any, theme *Theme, context *ToolRenderContext) tui.Component
	RenderResult func(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) tui.Component
}

// ToolExecutionOptions configure the component.
type ToolExecutionOptions struct {
	ShowImages      *bool
	ImageWidthCells int
}

// ToolExecutionComponent renders one tool call and its result.
type ToolExecutionComponent struct {
	*tui.Container

	imageWidthCells     int
	contentBox          *tui.Box
	contentText         *tui.Text
	contentTextRegion   *tui.MouseRegion
	selfRenderContainer *tui.Container
	selfRenderHeight    int
	// selfLines caches the self shell's completed rows for the content lines it
	// built them from (pi v1.11.0 cd45ff1aa tool-execution.ts). Go's container
	// can rewrite its cached lines in place, so the content version also keys
	// the cache. Rows with images are not kept.
	selfLines              []string
	selfLinesSource        []string
	selfLinesSourceVersion uint64

	callRendererComponent   tui.Component
	resultRendererComponent tui.Component
	rendererState           any

	toolName   string
	toolCallID string
	args       any
	expanded   bool
	showImages bool
	isPartial  bool
	definition *ToolRenderers
	host       tui.RenderRequester
	// post marshals off-loop renderer mutations onto the owner loop; nil when
	// the host does not expose tui's Post (tests, standalone renderers).
	post func(func())
	cwd  string

	executionStarted bool
	// imageComponents and imageSpacers are the outer-container result images,
	// rebuilt by updateDisplay; the self render shell appends their lines itself.
	imageComponents []*tui.ImageComponent
	imageSpacers    []*tui.Spacer
	// outputPad is the transcript's horizontal padding, applied to the content box.
	outputPad int
	// durationMs is the recorded execution time of the finished call, when the tool reported
	// one.
	durationMs   *int64
	argsComplete bool
	// argsPending records an updateArgs since the last display update; the next
	// render applies it (pi v1.5.0 tool-execution.ts #9265).
	argsPending   bool
	result        *SortToolResultContent
	hideComponent bool
	// backgroundHandle names the displaced call this frame shows, or "" once the
	// call has ended (D538).
	backgroundHandle string
	frames           *toolFrames
}

// NewToolExecutionComponent creates the component.
func NewToolExecutionComponent(toolName string, toolCallID string, args any, options ToolExecutionOptions, definition *ToolRenderers, host tui.RenderRequester, cwd string) *ToolExecutionComponent {
	showImages := true
	if options.ShowImages != nil {
		showImages = *options.ShowImages
	}
	imageWidthCells := cmp.Or(options.ImageWidthCells, 60)
	component := &ToolExecutionComponent{
		Container:       &tui.Container{},
		toolName:        toolName,
		toolCallID:      toolCallID,
		args:            args,
		showImages:      showImages,
		imageWidthCells: imageWidthCells,
		isPartial:       true,
		// The content box and the self shell start at one cell, like the
		// reference's Box(1, 1); SetOutputPad replaces it with the setting.
		outputPad:  1,
		definition: definition,
		host:       host,
		post:       toolPostFor(host),
		cwd:        cwd,
	}

	theme := ActiveTheme()
	pendingBg := func(text string) string { return theme.Bg("toolPendingBg", text) }
	component.AddChild(tui.NewSpacer(1))
	component.contentBox = tui.NewBox(1, 1, pendingBg)
	component.frames = newToolFrames(component.Container, component.contentBox)
	component.contentText = tui.NewText("", 1, 1, pendingBg)
	component.contentTextRegion = component.createResultRegion(component.contentText)
	component.selfRenderContainer = &tui.Container{}

	if component.hasRendererDefinition() {
		if component.renderShell() == "self" {
			component.AddChild(component.selfRenderContainer)
		} else {
			component.AddChild(component.contentBox)
		}
	} else {
		component.AddChild(component.contentTextRegion)
	}

	component.updateDisplay()
	return component
}

func (c *ToolExecutionComponent) hasRendererDefinition() bool { return c.definition != nil }

func (c *ToolExecutionComponent) renderShell() string {
	if c.definition == nil || c.definition.RenderShell == "" {
		return "default"
	}
	return c.definition.RenderShell
}

// toolPostFor returns the host's owner-loop Post seam when the concrete host
// exposes tui's Post (every tui.TUI does; the narrow RenderRequester field hides
// it). Nil means no owner loop is wired, so renderers must not mutate the
// component's render tree off the caller's goroutine.
func toolPostFor(host tui.RenderRequester) func(func()) {
	if poster, ok := host.(interface{ Post(func()) }); ok {
		return poster.Post
	}
	return nil
}

func (c *ToolExecutionComponent) renderContext(lastComponent tui.Component) *ToolRenderContext {
	return &ToolRenderContext{
		Args:       c.args,
		ToolCallID: c.toolCallID,
		Invalidate: func() {
			c.Invalidate()
			if c.host != nil {
				c.host.RequestRender(false)
			}
		},
		Post:             c.post,
		LastComponent:    lastComponent,
		State:            c.rendererState,
		Cwd:              c.cwd,
		ExecutionStarted: c.executionStarted,
		OutputPad:        c.outputPad,
		DurationMs:       c.durationMs,
		ArgsComplete:     c.argsComplete,
		IsPartial:        c.isPartial,
		Expanded:         c.expanded,
		ShowImages:       c.showImages,
		HasResult:        c.result != nil,
		IsError:          c.result != nil && c.result.IsError,
	}
}

func (c *ToolExecutionComponent) createCallFallback() tui.Component {
	theme := ActiveTheme()
	return tui.NewText(theme.Fg("toolTitle", theme.Bold(tui.SanitizeUntrustedText(c.toolName))), 0, 0, nil)
}

func (c *ToolExecutionComponent) createResultFallback() tui.Component {
	output := c.textOutput()
	if output == "" {
		return nil
	}
	theme := ActiveTheme()
	lines := strings.Split(output, "\n")
	displayLines := lines
	if !c.expanded && len(displayLines) > fallbackPreviewLines {
		displayLines = displayLines[:fallbackPreviewLines]
	}
	remaining := len(lines) - len(displayLines)
	styled := make([]string, 0, len(displayLines))
	for _, line := range displayLines {
		styled = append(styled, theme.Fg("toolOutput", line))
	}
	text := strings.Join(styled, "\n")
	if remaining > 0 {
		text += theme.Fg("muted", "\n... ("+strconv.Itoa(remaining)+" more lines, ") +
			KeyHint("app.tools.expand", "to expand") + theme.Fg("muted", ")")
	}
	return tui.NewText(text, 0, 0, nil)
}

func (c *ToolExecutionComponent) createResultRegion(component tui.Component) *tui.MouseRegion {
	return tui.NewMouseRegion(component, func(event tui.TuiMouseEvent) *tui.TuiMouseDispatchResult {
		if c.result == nil || event.Type != tui.MouseClick || event.Button != tui.MouseButtonLeft {
			return nil
		}
		c.SetExpanded(!c.expanded)
		return &tui.TuiMouseDispatchResult{Handled: true}
	})
}

// leftClickRegion wraps child so a left click runs onClick and is reported
// handled; every other mouse event passes through.
func leftClickRegion(child tui.Component, onClick func()) *tui.MouseRegion {
	return tui.NewMouseRegion(child, func(event tui.TuiMouseEvent) *tui.TuiMouseDispatchResult {
		if event.Type != tui.MouseClick || event.Button != tui.MouseButtonLeft {
			return nil
		}
		onClick()
		return &tui.TuiMouseDispatchResult{Handled: true}
	})
}

// UpdateArgs shows new partial arguments. Applied at the next render, so a call
// streaming many argument deltas between two frames runs its renderer once per
// frame, not once per delta (pi v1.5.0 tool-execution.ts #9265).
func (c *ToolExecutionComponent) UpdateArgs(args any) {
	if toolArgsEqual(c.args, args) {
		// Providers emit a delta event for every chunk but only refresh the
		// preview at 4 KiB doubling; rebuilding the display for an unchanged
		// raw argument re-decoded the whole value on every frame.
		return
	}
	c.args = args
	c.argsPending = true
	if c.host != nil {
		c.host.RequestRender(false)
	}
}

func toolArgsEqual(a, b any) bool {
	first, ok := rawToolArgs(a)
	if !ok {
		return false
	}
	second, ok := rawToolArgs(b)
	return ok && bytes.Equal(first, second)
}

func rawToolArgs(value any) ([]byte, bool) {
	switch typed := value.(type) {
	case json.RawMessage:
		return typed, true
	case []byte:
		return typed, true
	}
	return nil, false
}

// MarkExecutionStarted records that execution began.
// SetResultDuration records the tool's own execution time, reported with the final result.
// SetOutputPad applies the outputPad setting to the tool's content box, so tool output is
// padded like the rest of the transcript (upstream applies it through the render context).
func (c *ToolExecutionComponent) SetOutputPad(padding int) {
	if c.contentBox == nil {
		return
	}
	c.outputPad = padding
	c.contentBox.SetPaddingX(padding)
	c.Invalidate()
}

func (c *ToolExecutionComponent) SetResultDuration(durationMs *int64) {
	c.durationMs = durationMs
}

// MarkBackgrounded records that this call was moved to the background: its frame
// keeps ticking and keeps rendering the output the call streams, and the call's
// notice, not a tool_execution_end, is what finalizes it (D538).
func (c *ToolExecutionComponent) MarkBackgrounded(handle string) {
	c.backgroundHandle = handle
	// Redraw: the frame keeps its ordinary shape, and the header's target state
	// changes from pending to background.
	c.updateDisplay()
	if c.host != nil {
		c.host.RequestRender(false)
	}
}

// IsBackgrounded reports whether the call this frame shows is still running in
// the background.
func (c *ToolExecutionComponent) IsBackgrounded() bool { return c.backgroundHandle != "" }

// FinalizeBackground closes a displaced call's frame: the call has ended, so the
// frame stops ticking and keeps the output it streamed. The time it shows is the
// call's whole life, not the part it spent in the foreground, so no recorded
// duration is set and the frame measures its own clock.
func (c *ToolExecutionComponent) FinalizeBackground(isError bool) {
	if c.result == nil {
		c.result = &SortToolResultContent{}
	}
	c.result.IsError = isError
	c.backgroundHandle = ""
	c.UpdateResult(c.result, false)
}

func (c *ToolExecutionComponent) MarkExecutionStarted() {
	c.executionStarted = true
	c.updateDisplay()
	if c.host != nil {
		c.host.RequestRender(false)
	}
}

// SetArgsComplete records that the arguments are complete.
func (c *ToolExecutionComponent) SetArgsComplete() {
	c.argsComplete = true
	c.updateDisplay()
	if c.host != nil {
		c.host.RequestRender(false)
	}
}

// UpdateResult records the tool result.
func (c *ToolExecutionComponent) UpdateResult(result *SortToolResultContent, isPartial bool) {
	c.result = result
	c.isPartial = isPartial
	c.updateDisplay()
}

// SetExpanded toggles the expanded state.
func (c *ToolExecutionComponent) SetExpanded(expanded bool) {
	c.expanded = expanded
	c.updateDisplay()
}

// SetShowImages toggles image rendering.
func (c *ToolExecutionComponent) SetShowImages(show bool) {
	c.showImages = show
	c.updateDisplay()
}

// SetImageWidthCells updates the image width.
func (c *ToolExecutionComponent) SetImageWidthCells(width int) {
	c.imageWidthCells = max(1, width)
	c.updateDisplay()
}

// Invalidate rebuilds the display.
func (c *ToolExecutionComponent) Invalidate() {
	c.Container.Invalidate()
	c.updateDisplay()
}

// Render renders the component.
func (c *ToolExecutionComponent) Render(width int) []string {
	if c.argsPending {
		c.updateDisplay()
	}
	if c.hideComponent {
		c.selfLines = nil
		c.selfLinesSource = nil
		c.selfLinesSourceVersion = 0
		return nil
	}
	if c.hasRendererDefinition() && c.renderShell() == "self" {
		contentLines := c.selfRenderContainer.Render(width)
		c.selfRenderHeight = len(contentLines)
		if len(contentLines) == 0 && len(c.imageComponents) == 0 {
			c.selfLines = nil
			c.selfLinesSource = nil
			c.selfLinesSourceVersion = 0
			return nil
		}
		contentVersion, _ := c.selfRenderContainer.RenderVersion()
		if len(c.imageComponents) == 0 && c.selfLines != nil &&
			len(c.selfLinesSource) == len(contentLines) && len(contentLines) > 0 &&
			&c.selfLinesSource[0] == &contentLines[0] && c.selfLinesSourceVersion == contentVersion {
			return c.selfLines
		}
		lines := make([]string, 0, len(contentLines)+1)
		if len(contentLines) > 0 {
			lines = append(lines, "")
			lines = append(lines, contentLines...)
		}
		for i, image := range c.imageComponents {
			if i < len(c.imageSpacers) {
				lines = append(lines, c.imageSpacers[i].Render(width)...)
			}
			lines = append(lines, image.Render(width)...)
		}
		// Image rows depend on the image components, not on contentLines, so
		// they are not kept (upstream cd45ff1aa).
		if len(c.imageComponents) == 0 {
			c.selfLines = lines
			c.selfLinesSource = contentLines
			c.selfLinesSourceVersion = contentVersion
		} else {
			c.selfLines = nil
			c.selfLinesSource = nil
			c.selfLinesSourceVersion = 0
		}
		return lines
	}
	return c.frames.Render(width)
}

// RenderVersion forwards the content container's revision. The self-render
// shell returns a freshly built slice, so it reports no version and the parent
// falls back to slice identity.
func (c *ToolExecutionComponent) RenderVersion() (uint64, bool) {
	if c.hasRendererDefinition() && c.renderShell() == "self" {
		return 0, false
	}
	return c.frames.RenderVersion()
}

func (c *ToolExecutionComponent) ChangedFrom() (int, bool) { return c.frames.ChangedFrom() }

// AnimationFrame keeps a running tool repainting, so the elapsed label ticks.
// It is reported at the tool level: the animation walk finds the tool as a
// direct chat child, so it does not depend on descending through the result
// wrappers (content box, mouse region) to reach the elapsed component. A tool
// whose frame prints tenths (shell and MCP, D238, D493) ticks at
// shellElapsedTick (100ms); every other running tool keeps the upstream 1s tick.
func (c *ToolExecutionComponent) AnimationFrame(now time.Time) (bool, time.Duration) {
	if !c.executionStarted {
		return false, 0
	}
	// A tool whose frame prints the clock ticks until its final result, even
	// without a partial update: an MCP server need not stream one, and the label
	// must keep moving anyway.
	if usesElapsedTenths(c.toolName) {
		if c.result == nil || c.isPartial {
			return true, shellElapsedTick
		}
		return false, 0
	}
	if !c.isPartial {
		return false, 0
	}
	return true, time.Second
}

// AnimationTick narrows the animation tick to the tool's own revision: the
// shell elapsed label reads the clock in Render, so bumping the revision makes
// the parent re-render the tool and the label updates. Upstream's
// invalidate() rebuilds the whole display (super.invalidate() + updateDisplay()),
// which dropped the result Text's wrap cache and re-wrapped every running
// tool's output once a second (D190).
func (c *ToolExecutionComponent) AnimationTick() { c.Container.BumpRevision() }

// HandleMouse forwards mouse events for the self-render shell.
func (c *ToolExecutionComponent) HandleMouse(event tui.TuiMouseEvent) *tui.TuiMouseDispatchResult {
	if !c.hasRendererDefinition() || c.renderShell() != "self" {
		return c.frames.HandleMouse(event)
	}
	if event.Y <= 0 || event.Y > c.selfRenderHeight {
		return nil
	}
	childEvent := event
	childEvent.Y = event.Y - 1
	childEvent.Height = c.selfRenderHeight
	return c.selfRenderContainer.HandleMouse(childEvent)
}

func (c *ToolExecutionComponent) updateDisplay() {
	c.argsPending = false
	theme := ActiveTheme()
	var bgFn func(string) string
	switch {
	case c.isPartial:
		bgFn = func(text string) string { return theme.Bg("toolPendingBg", text) }
	case c.result != nil && c.result.IsError:
		bgFn = func(text string) string { return theme.Bg("toolErrorBg", text) }
	default:
		bgFn = func(text string) string { return theme.Bg("toolSuccessBg", text) }
	}

	var hasContent bool
	c.hideComponent = false
	if c.hasRendererDefinition() {
		renderContainer := c.contentBox
		if c.renderShell() == "self" {
			renderContainer = nil
		}
		var container tui.Component
		if renderContainer != nil {
			renderContainer.SetBgFn(bgFn)
			renderContainer.Clear()
			container = renderContainer
		} else {
			c.selfRenderContainer.Clear()
			container = c.selfRenderContainer
		}

		addChild := func(child tui.Component) {
			switch target := container.(type) {
			case *tui.Box:
				target.AddChild(child)
			case *tui.Container:
				target.AddChild(child)
			}
		}

		if c.definition.RenderCall == nil {
			addChild(c.createResultRegion(c.createCallFallback()))
			hasContent = true
		} else {
			// Upstream passes the same rendererState object by reference into
			// every render context (`state: this.rendererState`), so a
			// renderCall that stores state (edit: the call component with its
			// async preview) is visible to renderResult. Go contexts are
			// by-value, so the mutated State must be written back here or the
			// result renderer loses the call component: the edit header box
			// stays toolPendingBg and the diff falls to the result section.
			callContext := c.renderContext(c.callRendererComponent)
			if component := safeRenderCall(c.definition.RenderCall, c.args, theme, callContext); component != nil {
				c.rendererState = callContext.State
				c.callRendererComponent = component
				addChild(c.createResultRegion(component))
				hasContent = true
			} else {
				c.rendererState = callContext.State
				c.callRendererComponent = nil
				addChild(c.createResultRegion(c.createCallFallback()))
				hasContent = true
			}
		}

		if c.result != nil {
			if c.definition.RenderResult == nil {
				if component := c.createResultFallback(); component != nil {
					addChild(c.createResultRegion(component))
					hasContent = true
				}
			} else {
				resultContext := c.renderContext(c.resultRendererComponent)
				component := c.frames.Update(c.captureBuiltinResult(theme, resultContext))
				if component == nil {
					component = safeRenderResult(c.definition.RenderResult, c.result,
						ToolRenderResultOptions{Expanded: c.expanded, IsPartial: c.isPartial},
						theme, resultContext)
				}
				if component != nil {
					c.rendererState = resultContext.State
					c.resultRendererComponent = component
					addChild(c.createResultRegion(component))
					hasContent = true
				} else {
					c.rendererState = resultContext.State
					c.resultRendererComponent = nil
					if component := c.createResultFallback(); component != nil {
						addChild(c.createResultRegion(component))
						hasContent = true
					}
				}
			}
		}
	} else {
		c.contentText.SetCustomBgFn(bgFn)
		c.contentText.SetPaddingX(c.outputPad)
		c.contentText.SetText(c.formatToolExecution())
		hasContent = true
	}

	// Inline image blocks are outer-container children after the content box,
	// one spacer each (upstream tool-execution.ts). They need a terminal image
	// protocol and the show-images setting; otherwise GetTextOutput already
	// rendered the text fallback.
	for _, image := range c.imageComponents {
		c.RemoveChild(image)
	}
	for _, spacer := range c.imageSpacers {
		c.RemoveChild(spacer)
	}
	c.imageComponents = nil
	c.imageSpacers = nil
	if c.result != nil && c.showImages && tui.GetTerminalCapabilities().Images != "" {
		for _, block := range c.result.Content {
			if block.Type != "image" || block.Data == "" || block.MimeType == "" {
				continue
			}
			spacer := tui.NewSpacer(1)
			c.AddChild(spacer)
			c.imageSpacers = append(c.imageSpacers, spacer)
			maxWidth := c.imageWidthCells
			image := tui.NewImageComponent(block.Data, block.MimeType,
				tui.ImageTheme{FallbackColor: func(text string) string { return theme.Fg("toolOutput", text) }},
				tui.ImageOptions{MaxWidthCells: &maxWidth}, nil)
			c.AddChild(image)
			c.imageComponents = append(c.imageComponents, image)
		}
	}

	if c.hasRendererDefinition() && !hasContent && len(c.imageComponents) == 0 {
		c.hideComponent = true
	}
	// The content lives in contentBox/the self container; bump the outer
	// revision so a parent that skips unchanged versioned children re-renders
	// this tool.
	c.Container.MarkDirty()
}

func safeRenderCall(renderer func(any, *Theme, *ToolRenderContext) tui.Component, args any, theme *Theme, context *ToolRenderContext) (component tui.Component) {
	defer func() {
		if recover() != nil {
			component = nil
		}
	}()
	return renderer(args, theme, context)
}

func safeRenderResult(renderer func(*SortToolResultContent, ToolRenderResultOptions, *Theme, *ToolRenderContext) tui.Component, result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) (component tui.Component) {
	defer func() {
		if recover() != nil {
			component = nil
		}
	}()
	// A displaced call's result is a status for the model, not output: the start
	// notice says the call is running, so the frame shows nothing for it rather
	// than printing the model's instructions (D538).
	if isBackgroundHandle(result) {
		return nil
	}
	return renderer(result, options, theme, context)
}

func (c *ToolExecutionComponent) textOutput() string {
	return GetTextOutput(c.result, c.showImages)
}

func (c *ToolExecutionComponent) formatToolExecution() string {
	theme := ActiveTheme()
	text := theme.Fg("toolTitle", theme.Bold(tui.SanitizeUntrustedText(c.toolName)))
	if c.args != nil {
		if encoded, err := ai.MarshalIndentJSON(c.args); err == nil && len(encoded) > 0 {
			text += "\n\n" + string(encoded)
		}
	}
	if output := c.textOutput(); output != "" {
		text += "\n" + output
	}
	return text
}

var (
	_ tui.Component    = (*ToolExecutionComponent)(nil)
	_ tui.MouseHandler = (*ToolExecutionComponent)(nil)
)

// toolFrameOptions are the per-frame collaborators a tool execution frame
// renders with. Nil fields fall back to the defaults (no custom renderers, no
// image options, no display settings).
type toolFrameOptions struct {
	Session  TranscriptSession
	Settings *coding.SettingsManager
	Display  *DisplayOptions
	Prep     *tui.MarkdownPreparation
	UI       tui.RenderRequester
	Cwd      string
	// Manual marks a shell command the user invoked with `!`, which renders
	// with the shell-mode `!` prompt instead of the shell tool's `$` (D251).
	Manual bool
}

// newToolFrame builds a tool execution frame with the options every tool frame
// gets: the built-in/custom renderers, image display, transcript padding,
// markdown preparation and the current expansion state. It does not attach the
// frame to a container.
func newToolFrame(toolName, toolCallID string, args any, options toolFrameOptions) *ToolExecutionComponent {
	var definition *ToolRenderers
	if options.Session != nil {
		definition = options.Session.GetToolRenderers(toolName)
	}
	if definition == nil {
		// A shell frame must render as a shell even when the host exposes no
		// session renderers (tests, standalone transcript renderers).
		definition = WithBuiltInRenderers(toolName, nil)
	}
	if options.Manual && definition != nil && isShellTool(toolName) {
		// The frame is the shell tool's, but the call line uses the shell-mode
		// `!` prompt (D251); a custom result renderer still applies.
		manual := *definition
		manual.RenderCall = manualShellRenderers.RenderCall
		definition = &manual
	}
	executionOptions := ToolExecutionOptions{}
	if options.Settings != nil {
		showImages := options.Settings.GetShowImages()
		executionOptions.ShowImages = &showImages
		executionOptions.ImageWidthCells = options.Settings.GetImageWidthCells()
	}
	component := NewToolExecutionComponent(toolName, toolCallID, args, executionOptions, definition, options.UI, options.Cwd)
	component.SetResultPreparation(options.Prep)
	if options.Display != nil {
		component.SetExpanded(options.Display.ToolOutputExpanded)
		component.SetOutputPad(options.Display.OutputPad)
	}
	return component
}
