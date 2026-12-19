package interactive

import (
	"slices"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/tui"
)

// Port of src/modes/interactive/components/assistant-message.ts: the assistant
// transcript component with text/thinking blocks, the click-to-toggle thinking
// visibility, the truncation/abort/error notices, and the OSC 133 zone markers.

// AssistantMessageComponent renders a complete assistant message.
type AssistantMessageComponent struct {
	markdownPreparation *tui.MarkdownPreparation
	*tui.Container

	contentContainer *tui.Container
	zones            zoneMarkedLines

	hideThinkingBlock   bool
	markdownTheme       tui.MarkdownTheme
	hiddenThinkingLabel string
	outputPad           int
	transformers        []MarkdownTransformer

	lastMessage                 *ai.AssistantMessage
	hasToolCalls                bool
	isStreaming                 bool
	thinkingVisibilityOverrides map[int]bool

	// blockComponents reuses the block components across streaming updates so a
	// reused tui.Markdown keeps its incremental render cache (upstream mutates
	// `content` in place on every delta).
	blockComponents      map[assistantBlockKey]tui.Component
	spareBlockComponents map[assistantBlockKey]tui.Component

	// thinkingMarkdowns caches the rendered thinking markdown per block run,
	// keyed *without* the visibility flag. Collapsing and re-expanding has to
	// reuse the same instance: a markdown that is rebuilt from scratch re-lexes
	// its whole text on the next paint, so without this every ctrl+t re-rendered
	// the thinking of the entire transcript and stalled the frame.
	thinkingMarkdowns map[assistantBlockKey]*tui.Markdown
	// textSanitizers keep the clean-prefix fast path across streaming updates;
	// rescanning the whole message per delta was quadratic on long replies.
	textSanitizers map[assistantBlockKey]*tui.StreamingSanitizer
	// streamingState is the isStreaming the current content was built for. The
	// streaming transform renders differently, so a transition has to drop the
	// reused render caches, which the text/token equality checks cannot see.
	streamingState bool

	// thinkingRuns times each run of thinking blocks this component saw
	// stream, keyed by the run's first block index; collapsed runs show the
	// time (D403). thinkingLabels are the collapsed labels of the current
	// content, so the animation tick can update them in place.
	thinkingRuns   map[int]*thinkingRunTiming
	thinkingLabels map[int]*tui.Text
}

// thinkingRunTiming is when a thinking run started streaming and, once a
// later block or the end of the message arrived, when it ended. An untimed
// run was first seen complete (already followed by a block, or not
// streaming), so its duration is unknown and it keeps the plain label.
type thinkingRunTiming struct {
	start, end time.Time
	untimed    bool
}

// thinkingClock reads the clock for the thinking timers; tests pin it.
var thinkingClock = time.Now

// collapsedThinkingLabel is the label of a collapsed thinking run: the plain
// label without timing, the elapsed whole seconds while it streams, then how
// long it thought, in tenths under a minute (D403).
func collapsedThinkingLabel(label string, timing *thinkingRunTiming, now time.Time) string {
	if timing == nil {
		return label
	}
	if timing.end.IsZero() {
		return label + " (" + formatWholeSeconds(int(max(now.Sub(timing.start), 0)/time.Second)) + ")"
	}
	took := formatDuration(float64(max(timing.end.Sub(timing.start), 0).Milliseconds()))
	if label == defaultHiddenThinkingLabel {
		return "Thought for " + took
	}
	return label + " (" + took + ")"
}

// AnimationFrame implements tui.Animator: a collapsed thinking run that is
// still streaming asks for a frame at each whole second of its timer.
func (c *AssistantMessageComponent) AnimationFrame(now time.Time) (bool, time.Duration) {
	need, next := false, time.Duration(0)
	for start := range c.thinkingLabels {
		timing := c.thinkingRuns[start]
		if timing == nil || !timing.end.IsZero() {
			continue
		}
		until := time.Second - max(now.Sub(timing.start), 0)%time.Second
		if !need || until < next {
			need, next = true, until
		}
	}
	return need, next
}

// AnimationTick implements tui.AnimationTicker: it rewrites the running
// collapsed labels without rebuilding the message's blocks.
func (c *AssistantMessageComponent) AnimationTick() {
	now := thinkingClock()
	theme := ActiveTheme()
	changed := false
	for start, text := range c.thinkingLabels {
		timing := c.thinkingRuns[start]
		if timing == nil || !timing.end.IsZero() {
			continue
		}
		text.SetText(theme.Italic(theme.Fg("thinkingText", collapsedThinkingLabel(c.hiddenThinkingLabel, timing, now))))
		changed = true
	}
	if changed {
		c.contentContainer.MarkDirty()
		c.Container.MarkDirty()
	}
}

// assistantBlockKey identifies one block component across updates.
type assistantBlockKey struct {
	index  int
	kind   string // "text" | "thinking"
	hidden bool
}

// NewAssistantMessageComponent creates the component.
func NewAssistantMessageComponent(message *ai.AssistantMessage, hideThinkingBlock bool, markdownTheme *tui.MarkdownTheme, hiddenThinkingLabel string, outputPad int, transformers []MarkdownTransformer) *AssistantMessageComponent {
	if hiddenThinkingLabel == "" {
		hiddenThinkingLabel = defaultHiddenThinkingLabel
	}
	component := &AssistantMessageComponent{
		Container:                   &tui.Container{},
		contentContainer:            &tui.Container{},
		hideThinkingBlock:           hideThinkingBlock,
		markdownTheme:               markdownThemeValue(markdownTheme),
		hiddenThinkingLabel:         hiddenThinkingLabel,
		outputPad:                   outputPad,
		transformers:                transformers,
		thinkingVisibilityOverrides: map[int]bool{},
		blockComponents:             map[assistantBlockKey]tui.Component{},
		textSanitizers:              map[assistantBlockKey]*tui.StreamingSanitizer{},
	}
	component.AddChild(component.contentContainer)
	if message != nil {
		component.UpdateContent(message, false)
	}
	return component
}

// Invalidate rebuilds the content.
func (c *AssistantMessageComponent) Invalidate() {
	c.Container.Invalidate()
	// The rendered lines carry the active theme's colours, so a theme switch has
	// to drop them even though the markdown text itself has not moved.
	c.invalidateMarkdownCaches()
	if c.lastMessage != nil {
		c.UpdateContent(c.lastMessage, c.isStreaming)
	}
}

// invalidateMarkdownCaches drops the reuse caches that only a rebuilt component
// fills. It is for changes the text-equality checks cannot see: the theme, the
// output padding and the streaming transform.
func (c *AssistantMessageComponent) invalidateMarkdownCaches() {
	for _, markdown := range c.thinkingMarkdowns {
		markdown.Invalidate()
	}
	for _, component := range c.blockComponents {
		if markdown, ok := component.(*tui.Markdown); ok {
			markdown.Invalidate()
		}
	}
}

// SetHideThinkingBlock toggles the hidden thinking blocks.
func (c *AssistantMessageComponent) SetHideThinkingBlock(hide bool) {
	// A visibility sweep walks every message in the transcript, and a message
	// that is already in the wanted state has nothing to rebuild — as long as it
	// carries no per-message override, which the sweep is what clears.
	if c.hideThinkingBlock == hide && len(c.thinkingVisibilityOverrides) == 0 {
		return
	}
	c.hideThinkingBlock = hide
	c.thinkingVisibilityOverrides = map[int]bool{}
	if c.lastMessage != nil {
		c.UpdateContent(c.lastMessage, c.isStreaming)
	}
}

// SetHiddenThinkingLabel updates the collapsed thinking label.
func (c *AssistantMessageComponent) SetHiddenThinkingLabel(label string) {
	c.hiddenThinkingLabel = label
	if c.lastMessage != nil {
		c.UpdateContent(c.lastMessage, c.isStreaming)
	}
}

// SetOutputPad updates the horizontal padding.
func (c *AssistantMessageComponent) SetOutputPad(padding int) {
	if c.outputPad == padding {
		return
	}
	c.outputPad = padding
	// The padding is baked into the rendered lines, which no cache key includes.
	c.invalidateMarkdownCaches()
	if c.lastMessage != nil {
		c.UpdateContent(c.lastMessage, c.isStreaming)
	}
}

// Render renders the message with the OSC 133 zone markers.
func (c *AssistantMessageComponent) Render(width int) []string {
	lines := c.Container.Render(width)
	if c.hasToolCalls {
		return lines
	}
	version, _ := c.Container.RenderVersion()
	return c.zones.get(lines, version)
}

// RenderVersion forwards the content container's revision so a parent can
// detect an in-place change (the has-tool-calls path returns its lines).
func (c *AssistantMessageComponent) RenderVersion() (uint64, bool) {
	return c.Container.RenderVersion()
}

// SetMarkdownPreparation enables captured, detached rendering for built-in
// transforms only. User-supplied transformers retain their owner-loop contract.
func (c *AssistantMessageComponent) SetMarkdownPreparation(preparation *tui.MarkdownPreparation) {
	c.markdownPreparation = preparation
	if preparation == nil || len(c.transformers) != 0 {
		return
	}
	bound := *preparation
	bound.RequestRender = func() {
		c.contentContainer.MarkDirty()
		c.Container.MarkDirty()
		if preparation.RequestRender != nil {
			preparation.RequestRender()
		}
	}
	for _, component := range c.blockComponents {
		if markdown, ok := component.(*tui.Markdown); ok {
			markdown.SetPreparation(&bound)
		}
	}
	for _, markdown := range c.thinkingMarkdowns {
		markdown.SetPreparation(&bound)
	}
}

// timeThinkingRun records the timing of the thinking run starting at block
// start: it starts when first seen streaming and ends when a later block
// appears or the message stops streaming. A message that never streamed here
// (one loaded from the session), or first seen with a later block, has no
// timing.
func (c *AssistantMessageComponent) timeThinkingRun(start int, hasLaterBlock, isStreaming bool, now time.Time) *thinkingRunTiming {
	if c.thinkingRuns == nil {
		c.thinkingRuns = map[int]*thinkingRunTiming{}
	}
	timing := c.thinkingRuns[start]
	if timing == nil {
		timing = &thinkingRunTiming{start: now, untimed: hasLaterBlock || !isStreaming}
		c.thinkingRuns[start] = timing
	}
	if timing.untimed {
		return nil
	}
	if timing.end.IsZero() && (hasLaterBlock || !isStreaming) {
		timing.end = now
	}
	return timing
}

// UpdateContent rebuilds the content for a message.
func (c *AssistantMessageComponent) UpdateContent(message *ai.AssistantMessage, isStreaming bool) {
	c.lastMessage = message
	// The streaming transform renders a partial fence differently, so a
	// transition invalidates the caches we are otherwise careful to keep.
	streamingChanged := c.streamingState != isStreaming
	c.streamingState = isStreaming
	if streamingChanged {
		c.invalidateMarkdownCaches()
	}
	if c.thinkingMarkdowns == nil {
		c.thinkingMarkdowns = map[assistantBlockKey]*tui.Markdown{}
	}
	c.isStreaming = isStreaming
	c.contentContainer.Clear()
	now := thinkingClock()
	clear(c.thinkingLabels)
	if c.thinkingLabels == nil {
		c.thinkingLabels = map[int]*tui.Text{}
	}

	blocks := message.Content
	// Spacers are added lazily, right before the next visible child: a leading
	// blank line for the first one and another after each visible thinking run,
	// while a run that renders nothing contributes neither (assistant-message.ts
	// addVisibleChild).
	needsSpacer := true
	addVisibleChild := func(child tui.Component) {
		if needsSpacer {
			c.contentContainer.AddChild(tui.NewSpacer(1))
			needsSpacer = false
		}
		c.contentContainer.AddChild(child)
	}

	theme := ActiveTheme()
	previous := c.blockComponents
	nextComponents := c.spareBlockComponents
	if nextComponents == nil {
		nextComponents = map[assistantBlockKey]tui.Component{}
	} else {
		clear(nextComponents)
	}
	c.blockComponents = nextComponents
	c.spareBlockComponents = previous
	thinkingRunIndex := 0
	for i := 0; i < len(blocks); i++ {
		if _, ok := assistantBlockThinking(blocks[i]); ok {
			runStart := i
			var thinkingBlocks []string
			for ; i < len(blocks); i++ {
				thinking, ok := assistantBlockThinking(blocks[i])
				if !ok {
					break
				}
				if trimmedNonEmpty(thinking) {
					thinkingBlocks = append(thinkingBlocks, c.sanitizeBlock(i, "thinking", thinking))
				}
			}
			i--
			timing := c.timeThinkingRun(runStart, i+1 < len(blocks), isStreaming, now)

			if len(thinkingBlocks) == 0 {
				continue
			}

			runIndex := thinkingRunIndex
			thinkingRunIndex++
			hidden := c.hideThinkingBlock
			if override, ok := c.thinkingVisibilityOverrides[runIndex]; ok {
				hidden = override
			}
			// A hidden run with a blank label renders nothing, including no
			// spacing; a settings file can set the label to "".
			if hidden && !trimmedNonEmpty(c.hiddenThinkingLabel) {
				continue
			}

			key := assistantBlockKey{index: i, kind: "thinking", hidden: hidden}
			var thinkingComponent tui.Component
			if hidden {
				label := tui.NewText(theme.Italic(theme.Fg("thinkingText", collapsedThinkingLabel(c.hiddenThinkingLabel, timing, now))), c.outputPad, 0, nil)
				if timing != nil {
					c.thinkingLabels[runStart] = label
				}
				thinkingComponent = label
			} else {
				markdownKey := assistantBlockKey{index: i, kind: "thinking"}
				markdown := c.thinkingMarkdowns[markdownKey]
				if markdown == nil {
					markdown = tui.NewMarkdown("", c.outputPad, 0, c.markdownTheme, nil, tui.MarkdownOptions{})
					c.thinkingMarkdowns[markdownKey] = markdown
				}
				markdown.PaddingX = c.outputPad
				markdown.DefaultTextStyle = &tui.DefaultTextStyle{
					Color: func(text string) string { return theme.Fg("thinkingText", text) }, Italic: true,
				}
				markdown.Options = tui.MarkdownOptions{
					Transform: c.markdownTransform("assistant-thinking"),
					// D263: headings and code bypass the default text style.
					ForceItalic: styleColorsEnabled(),
				}
				markdown.SetTextIfChanged(joinThinkingBlocks(thinkingBlocks))
				thinkingComponent = markdown
			}
			c.blockComponents[key] = thinkingComponent
			addVisibleChild(leftClickRegion(thinkingComponent, func() {
				c.thinkingVisibilityOverrides[runIndex] = !hidden
				if c.lastMessage != nil {
					c.UpdateContent(c.lastMessage, c.isStreaming)
				}
			}))
			// A visible run re-arms the spacer, which the next visible child
			// takes; nothing follows it only when it is the last block.
			needsSpacer = true
			continue
		}
		text, ok := assistantBlockText(blocks[i])
		if !ok || !trimmedNonEmpty(text) {
			continue
		}
		key := assistantBlockKey{index: i, kind: "text"}
		markdown, _ := previous[key].(*tui.Markdown)
		if markdown == nil {
			markdown = tui.NewMarkdown("", c.outputPad, 0, c.markdownTheme, nil, tui.MarkdownOptions{})
		}
		markdown.PaddingX = c.outputPad
		markdown.Options = tui.MarkdownOptions{
			Transform: c.markdownTransform("assistant"),
		}
		markdown.SetTextIfChanged(c.sanitizeBlock(i, "text", text))
		c.blockComponents[key] = markdown
		addVisibleChild(markdown)
	}
	hasToolCalls := assistantHasToolCalls(message)
	c.hasToolCalls = hasToolCalls

	if message.StopReason == ai.StopLength {
		c.contentContainer.AddChild(tui.NewSpacer(1))
		c.contentContainer.AddChild(tui.NewText(theme.Fg("error", "Response was truncated before completion."), c.outputPad, 0, nil))
	} else if !hasToolCalls {
		// A message with a tool call leaves the failure to the transcript (D572):
		// the frames it drew and the run's notice are separate components.
		if notice := runEndNotice(message); notice != "" {
			c.contentContainer.AddChild(tui.NewSpacer(1))
			c.contentContainer.AddChild(tui.NewText(theme.Fg("error", notice), c.outputPad, 0, nil))
		}
	}
	// The content lives in contentContainer; bump the outer revision so a parent
	// that skips unchanged versioned children re-renders this message.
	c.Container.MarkDirty()
	c.SetMarkdownPreparation(c.markdownPreparation)
}

// assistantHasToolCalls reports whether a message carries a tool call, which is
// what decides where a failed run's notice goes (D572).
func assistantHasToolCalls(message *ai.AssistantMessage) bool {
	return slices.ContainsFunc(message.Content, func(block ai.Content) bool {
		switch block.(type) {
		case ai.ToolCall:
			return true
		case *ai.ToolCall:
			return block != nil
		}
		return false
	})
}

func assistantBlockText(block ai.Content) (string, bool) {
	switch content := block.(type) {
	case ai.TextContent:
		return content.Text, true
	case *ai.TextContent:
		if content != nil {
			return content.Text, true
		}
	}
	return "", false
}

func assistantBlockThinking(block ai.Content) (string, bool) {
	switch content := block.(type) {
	case ai.ThinkingContent:
		return content.Thinking, true
	case *ai.ThinkingContent:
		if content != nil {
			return content.Thinking, true
		}
	}
	return "", false
}

// runEndNotice is the line a run that was aborted or failed shows, and the empty
// string for any other stop. The dispatcher fills ErrorMessage with the abort
// wording, so the retry count appears wherever the notice does.
func runEndNotice(message *ai.AssistantMessage) string {
	switch message.StopReason {
	case ai.StopAborted:
		if message.ErrorMessage != nil && *message.ErrorMessage != "" && *message.ErrorMessage != "Request was aborted" {
			return tui.SanitizeUntrustedText(*message.ErrorMessage)
		}
		return "Operation aborted"
	case ai.StopError:
		if message.ErrorMessage != nil && *message.ErrorMessage != "" {
			return "Error: " + tui.SanitizeUntrustedText(*message.ErrorMessage)
		}
		return "Error: Unknown error"
	}
	return ""
}

// trimmedNonEmpty mirrors upstream's `text.trim()` truthiness, i.e. the JS
// whitespace set (ai.JSTrim), not Go's unicode.IsSpace.
func trimmedNonEmpty(value string) bool { return ai.JSTrim(value) != "" }

func (c *AssistantMessageComponent) markdownTransform(kind string) func(string, int) string {
	if len(c.transformers) == 0 {
		// The identity transform has no observable effect; leaving it nil
		// avoids rebuilding a closure for every streaming update.
		return nil
	}
	return CreateMarkdownTransform(kind, c.isStreaming, c.transformers)
}

func (c *AssistantMessageComponent) sanitizeBlock(index int, kind, text string) string {
	if c.textSanitizers == nil {
		c.textSanitizers = map[assistantBlockKey]*tui.StreamingSanitizer{}
	}
	key := assistantBlockKey{index: index, kind: kind}
	sanitizer := c.textSanitizers[key]
	if sanitizer == nil {
		sanitizer = &tui.StreamingSanitizer{}
		c.textSanitizers[key] = sanitizer
	}
	return ai.JSTrim(sanitizer.Sanitize(text))
}

func joinThinkingBlocks(blocks []string) string {
	if len(blocks) == 0 {
		return ""
	}
	if len(blocks) == 1 {
		// The common streaming case: joining a single block would copy the
		// whole thinking text on every delta.
		return blocks[0]
	}
	var result strings.Builder
	for index, block := range blocks {
		if index > 0 {
			result.WriteString("\n\n")
		}
		result.WriteString(block)
	}
	return result.String()
}

var _ tui.Component = (*AssistantMessageComponent)(nil)
