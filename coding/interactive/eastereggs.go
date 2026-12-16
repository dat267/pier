package interactive

import (
	"cmp"
	"math/rand"
	"strings"
	"time"

	"github.com/dat267/pier/tui"
)

// Port of src/modes/interactive/components/{skill-invocation-message,
// first-time-setup,earendil-announcement,armin}.ts. daxnuts is not ported: the
// pin removed it (v1.7.0, 1c1e9c0ef).
//
// Divergences: the XBM/RGB easter eggs use an injectable random source because
// the upstream effects call Math.random; the bundled announcement image asset
// is not shipped, so only its text renders.

// SkillInvocationMessageComponent renders a skill block with the
// collapsed/expanded state.
type SkillInvocationMessageComponent struct {
	*tui.Box

	name          string
	content       string
	markdownTheme tui.MarkdownTheme
	expanded      bool
	// label is the bracketed tag; "" is upstream's "skill".
	label string
}

// NewSkillInvocationMessageComponent creates the component.
func NewSkillInvocationMessageComponent(name string, content string, markdownTheme *tui.MarkdownTheme) *SkillInvocationMessageComponent {
	theme := ActiveTheme()
	component := &SkillInvocationMessageComponent{
		Box: tui.NewBox(1, 1, func(text string) string { return theme.Bg("customMessageBg", text) }),
		// D342: a skill block is parsed from stored user-message text, so its
		// name and body can come from a session file and must not reach the
		// terminal raw.
		name:          tui.SanitizeUntrustedText(name),
		content:       tui.SanitizeUntrustedText(content),
		markdownTheme: markdownThemeValue(markdownTheme),
	}
	component.updateDisplay()
	return component
}

// NewBackgroundNoticeComponent draws a background call's completion notice
// (D538) the way a skill block is drawn: a "[background]" tag and its title,
// expanding to the output file and the result. The result is fenced so its
// text shows as output rather than as markdown.
func NewBackgroundNoticeComponent(title string, body string, markdownTheme *tui.MarkdownTheme) *SkillInvocationMessageComponent {
	fence := "```"
	for strings.Contains(body, fence) {
		fence += "`"
	}
	content := body
	if where, result, ok := strings.Cut(body, "\n\n"); ok && strings.HasPrefix(where, "The full output is in ") {
		content = where + "\n\n" + fence + "\n" + result + "\n" + fence
	} else {
		content = fence + "\n" + body + "\n" + fence
	}
	component := NewSkillInvocationMessageComponent(title, content, markdownTheme)
	component.label = "background"
	component.updateDisplay()
	return component
}

// SetOutputPad follows outputPad like every other transcript block
// (upstream SkillInvocationMessageComponent.setOutputPad).
func (c *SkillInvocationMessageComponent) SetOutputPad(outputPad int) {
	c.Box.SetPaddingX(outputPad)
}

// SetExpanded toggles the expanded state.
func (c *SkillInvocationMessageComponent) SetExpanded(expanded bool) {
	c.expanded = expanded
	c.updateDisplay()
}

// Invalidate rebuilds the content.
func (c *SkillInvocationMessageComponent) Invalidate() {
	c.Box.Invalidate()
	c.updateDisplay()
}

func (c *SkillInvocationMessageComponent) updateDisplay() {
	theme := ActiveTheme()
	c.Box.Clear()
	content := &tui.Container{}

	tag := cmp.Or(c.label, "skill")
	if c.expanded {
		label := theme.Fg("customMessageLabel", "\x1b[1m["+tag+"]\x1b[22m")
		content.AddChild(tui.NewText(label, 0, 0, nil))
		header := "**" + c.name + "**\n\n"
		content.AddChild(tui.NewMarkdown(header+c.content, 0, 0, c.markdownTheme,
			&tui.DefaultTextStyle{Color: func(text string) string { return theme.Fg("customMessageText", text) }},
			tui.MarkdownOptions{}))
	} else {
		line := theme.Fg("customMessageLabel", "\x1b[1m["+tag+"]\x1b[22m ") +
			theme.Fg("customMessageText", c.name) +
			theme.Fg("dim", " ("+KeyText("app.tools.expand")+" to expand)")
		content.AddChild(tui.NewText(line, 0, 0, nil))
	}

	c.Box.AddChild(leftClickRegion(content, func() { c.SetExpanded(!c.expanded) }))
}

// FirstTimeSetupResult is the setup dialog outcome.
type FirstTimeSetupResult struct {
	Theme          TerminalTheme
	ShareAnalytics bool
}

// FirstTimeSetupOptions configure the dialog.
type FirstTimeSetupOptions struct {
	DetectedTheme  TerminalTheme
	OnThemePreview func(themeName string)
	OnSubmit       func(result FirstTimeSetupResult)
	OnCancel       func()
	// AppName overrides the product name in the welcome line.
	AppName string
}

var setupLogoLines = []string{"██████", "██  ██", "████  ██", "██    ██"}

// FirstTimeSetupComponent is the first-run dialog (theme + analytics).
type FirstTimeSetupComponent struct {
	*tui.Container

	step           string // "theme" | "analytics"
	themeIndex     int
	analyticsIndex int
	options        FirstTimeSetupOptions
}

// NewFirstTimeSetupComponent creates the dialog.
func NewFirstTimeSetupComponent(options FirstTimeSetupOptions) *FirstTimeSetupComponent {
	if options.AppName == "" {
		options.AppName = "pi"
	}
	component := &FirstTimeSetupComponent{Container: &tui.Container{}, options: options, step: "theme"}
	component.themeIndex = 0
	if options.DetectedTheme == TerminalThemeLight {
		component.themeIndex = 1
	}
	component.update()
	return component
}

func (c *FirstTimeSetupComponent) update() {
	theme := ActiveTheme()
	c.Container.Clear()
	c.AddChild(NewDynamicBorder(nil))
	c.AddChild(tui.NewSpacer(1))
	c.AddChild(tui.NewText(theme.Fg("accent", strings.Join(setupLogoLines, "\n")), 1, 0, nil))
	c.AddChild(tui.NewSpacer(1))
	c.AddChild(tui.NewText(theme.Fg("accent", theme.Bold("Welcome to "+c.options.AppName+", the minimal coding agent.")), 1, 0, nil))
	c.AddChild(tui.NewSpacer(1))

	if c.step == "theme" {
		c.AddChild(tui.NewText(theme.Fg("text", "Pick a theme."), 1, 0, nil))
		c.AddChild(tui.NewText(theme.Fg("muted", "Detected system appearance: "+c.options.DetectedTheme), 1, 0, nil))
		c.AddChild(tui.NewSpacer(1))
		c.addOptionList([]string{"Dark", "Light"}, c.themeIndex)
	} else {
		c.AddChild(tui.NewText(theme.Fg("text", "Opt-in to anonymous usage data sharing?"), 1, 0, nil))
		c.AddChild(tui.NewText(theme.Fg("muted",
			"Opting in stores a tracking identifier in settings.json and enables anonymous\n"+
				"usage analytics. This helps us to better debug, reproduce, and resolve issues\n"+
				"and bugs within Pi. You can observe what is shared using /privacy and make\n"+
				"changes anytime in settings.json."), 1, 0, nil))
		c.AddChild(tui.NewSpacer(1))
		c.addOptionList([]string{"Share anonymous usage data", "Don't share"}, c.analyticsIndex)
	}

	c.AddChild(tui.NewSpacer(1))
	continueHint := "continue"
	if c.step != "theme" {
		continueHint = "finish"
	}
	c.AddChild(tui.NewText(RawKeyHint("↑↓", "navigate")+"  "+
		KeyHint("tui.select.confirm", continueHint)+"  "+
		KeyHint("tui.select.cancel", "skip setup"), 1, 0, nil))
	c.AddChild(tui.NewSpacer(1))
	c.AddChild(NewDynamicBorder(nil))
}

func (c *FirstTimeSetupComponent) addOptionList(labels []string, selectedIndex int) {
	theme := ActiveTheme()
	for index, label := range labels {
		prefix := "  "
		text := theme.Fg("text", label)
		if index == selectedIndex {
			prefix = theme.Fg("accent", "→ ")
			text = theme.Fg("accent", label)
		}
		c.AddChild(tui.NewText(prefix+text, 1, 0, nil))
	}
}

func (c *FirstTimeSetupComponent) moveSelection(delta int) {
	if c.step == "theme" {
		next := max(0, min(1, c.themeIndex+delta))
		if next != c.themeIndex {
			c.themeIndex = next
			if c.options.OnThemePreview != nil {
				name := TerminalThemeDark
				if c.themeIndex == 1 {
					name = TerminalThemeLight
				}
				c.options.OnThemePreview(name)
			}
		}
	} else {
		c.analyticsIndex = max(0, min(1, c.analyticsIndex+delta))
	}
	c.update()
}

// HandleInput processes input.
func (c *FirstTimeSetupComponent) HandleInput(data string) {
	kb := tui.GetKeybindings()
	switch {
	case kb.Matches(data, "tui.select.up") || data == "k":
		c.moveSelection(-1)
	case kb.Matches(data, "tui.select.down") || data == "j":
		c.moveSelection(1)
	case kb.Matches(data, "tui.select.confirm") || data == "\n":
		if c.step == "theme" {
			c.step = "analytics"
			c.update()
			return
		}
		if c.options.OnSubmit != nil {
			theme := TerminalThemeDark
			if c.themeIndex == 1 {
				theme = TerminalThemeLight
			}
			c.options.OnSubmit(FirstTimeSetupResult{Theme: theme, ShareAnalytics: c.analyticsIndex == 0})
		}
	case kb.Matches(data, "tui.select.cancel"):
		if c.options.OnCancel != nil {
			c.options.OnCancel()
		}
	}
}

// EarendilAnnouncementComponent is the announcement card.
type EarendilAnnouncementComponent struct {
	*tui.Container
}

const earendilBlogURL = "https://mariozechner.at/posts/2026-04-08-ive-sold-out/"

// NewEarendilAnnouncementComponent creates the announcement. The bundled
// image asset is not shipped, so the image branch is omitted.
func NewEarendilAnnouncementComponent() *EarendilAnnouncementComponent {
	theme := ActiveTheme()
	component := &EarendilAnnouncementComponent{Container: &tui.Container{}}
	component.AddChild(NewDynamicBorder(func(text string) string { return theme.Fg("accent", text) }))
	component.AddChild(tui.NewText(theme.Bold(theme.Fg("accent", "pi has joined Earendil")), 1, 0, nil))
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(tui.NewText(theme.Fg("muted", "Read the blog post:"), 1, 0, nil))
	component.AddChild(tui.NewText(theme.Fg("mdLink", earendilBlogURL), 1, 0, nil))
	component.AddChild(tui.NewSpacer(1))
	// The bundled image asset is not shipped; upstream's Image component renders
	// no lines without image capabilities, so only the surrounding spacer
	// remains, keeping the rendered shape identical.
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(NewDynamicBorder(func(text string) string { return theme.Fg("accent", text) }))
	return component
}

// ---- Armin easter egg ----

const (
	arminWidth    = 31
	arminHeight   = 36
	arminRowBytes = 4 // ceil(31/8)

	// arminFramesPerSecond is the effect frame rate (armint.ts 30 fps, 60 for
	// the glitch effect).
	arminFramesPerSecond       = 30
	arminGlitchFramesPerSecond = 60
)

// ArminEffects are the animation effect names.
var ArminEffects = []string{"typewriter", "scanline", "rain", "fade", "crt", "glitch", "dissolve"}

func arminPixel(x int, y int) bool {
	if y >= arminHeight {
		return false
	}
	byteIndex := y*arminRowBytes + x/8
	bitIndex := uint(x % 8)
	return (arminXBM[byteIndex]>>bitIndex)&1 == 0
}

func arminChar(x int, row int) string {
	upper := arminPixel(x, row*2)
	lower := arminPixel(x, row*2+1)
	switch {
	case upper && lower:
		return "█"
	case upper:
		return "▀"
	case lower:
		return "▄"
	default:
		return " "
	}
}

// ArminFinalGrid builds the full image grid (deterministic).
func ArminFinalGrid() [][]string {
	displayHeight := (arminHeight + 1) / 2
	grid := make([][]string, 0, displayHeight)
	for row := range displayHeight {
		line := make([]string, 0, arminWidth)
		for x := range arminWidth {
			line = append(line, arminChar(x, row))
		}
		grid = append(grid, line)
	}
	return grid
}

// ArminComponent renders the easter egg. The animation effects run on the
// owner loop through the tui.Animator seam (upstream arms a setInterval; the
// port keeps no component timer, stage 4) and use an injectable random source.
type ArminComponent struct {
	host      tui.RenderRequester
	Effect    string
	finalGrid [][]string
	grid      [][]string
	rng       *rand.Rand

	effectState map[string]any
	done        bool

	cachedLines []string
	cachedWidth int
}

// NewArminComponent creates the component with the given effect (empty picks
// one at random).
func NewArminComponent(host tui.RenderRequester, effect string, seed int64) *ArminComponent {
	rng := rand.New(rand.NewSource(seed))
	if effect == "" {
		effect = ArminEffects[rng.Intn(len(ArminEffects))]
	}
	component := &ArminComponent{
		host:      host,
		Effect:    effect,
		finalGrid: ArminFinalGrid(),
		rng:       rng,
	}
	component.grid = component.emptyGrid()
	component.initEffect()
	return component
}

// SetGrid replaces the animation grid (test seam).
func (c *ArminComponent) SetGrid(grid [][]string) {
	c.grid = grid
	c.cachedWidth = 0
}

// Grid returns the current animation grid.
func (c *ArminComponent) Grid() [][]string { return c.grid }

func (c *ArminComponent) emptyGrid() [][]string {
	grid := make([][]string, 0, len(c.finalGrid))
	for range c.finalGrid {
		row := make([]string, arminWidth)
		for i := range row {
			row[i] = " "
		}
		grid = append(grid, row)
	}
	return grid
}

func (c *ArminComponent) initEffect() {
	switch c.Effect {
	case "typewriter":
		c.effectState = map[string]any{"pos": 0}
	case "scanline":
		c.effectState = map[string]any{"row": 0}
	case "rain":
		drops := make([]map[string]int, arminWidth)
		for i := range drops {
			drops[i] = map[string]int{"y": -c.rng.Intn(len(c.finalGrid) * 2), "settled": 0}
		}
		c.effectState = map[string]any{"drops": drops}
	case "fade":
		c.effectState = map[string]any{"positions": shuffledPositions(c.rng, len(c.finalGrid), arminWidth), "idx": 0}
	case "crt":
		c.effectState = map[string]any{"expansion": 0}
	case "glitch":
		c.effectState = map[string]any{"phase": 0, "glitchFrames": 8}
	case "dissolve":
		chars := []string{" ", "░", "▒", "▓", "█", "▀", "▄"}
		for row := range c.grid {
			for x := range c.grid[row] {
				c.grid[row][x] = chars[c.rng.Intn(len(chars))]
			}
		}
		c.effectState = map[string]any{"positions": shuffledPositions(c.rng, len(c.finalGrid), arminWidth), "idx": 0}
	}
}

func shuffledPositions(rng *rand.Rand, rows int, columns int) [][2]int {
	positions := make([][2]int, 0, rows*columns)
	for row := range rows {
		for x := range columns {
			positions = append(positions, [2]int{row, x})
		}
	}
	for i := len(positions) - 1; i > 0; i-- {
		j := rng.Intn(i + 1)
		positions[i], positions[j] = positions[j], positions[i]
	}
	return positions
}

// AnimationFrame implements tui.Animator: the easter egg asks for one frame
// per effect interval until the effect finishes. Upstream runs the effect at
// 30 fps (60 for glitch); the port lets the owner loop schedule the frame.
func (c *ArminComponent) AnimationFrame(now time.Time) (bool, time.Duration) {
	if c.done {
		return false, 0
	}
	fps := arminFramesPerSecond
	if c.Effect == "glitch" {
		fps = arminGlitchFramesPerSecond
	}
	return true, time.Second / time.Duration(fps)
}

// AnimationTick advances the effect one frame. It runs on the owner loop, so
// it may mutate the grid directly (tui.AnimationTicker).
func (c *ArminComponent) AnimationTick() {
	if c.done {
		return
	}
	c.done = c.tickEffect()
	c.cachedWidth = 0
	if c.host != nil {
		c.host.RequestRender(false)
	}
}

// tickEffect advances the current effect; reports whether it is finished
// (port of arminsayshi's tickEffect).
func (c *ArminComponent) tickEffect() bool {
	switch c.Effect {
	case "typewriter":
		return c.tickTypewriter()
	case "scanline":
		return c.tickScanline()
	case "rain":
		return c.tickRain()
	case "fade":
		return c.tickFade()
	case "crt":
		return c.tickCrt()
	case "glitch":
		return c.tickGlitch()
	case "dissolve":
		return c.tickDissolve()
	default:
		return true
	}
}

func (c *ArminComponent) tickTypewriter() bool {
	state := c.effectState
	pos := state["pos"].(int)
	const pixelsPerFrame = 3
	for range pixelsPerFrame {
		row := pos / arminWidth
		x := pos % arminWidth
		if row >= len(c.grid) {
			state["pos"] = pos
			return true
		}
		c.grid[row][x] = c.finalGrid[row][x]
		pos++
	}
	state["pos"] = pos
	return false
}

func (c *ArminComponent) tickScanline() bool {
	state := c.effectState
	row := state["row"].(int)
	if row >= len(c.grid) {
		return true
	}
	copy(c.grid[row], c.finalGrid[row])
	state["row"] = row + 1
	return false
}

func (c *ArminComponent) tickRain() bool {
	state := c.effectState
	drops := state["drops"].([]map[string]int)
	displayHeight := len(c.grid)
	allSettled := true
	c.grid = c.emptyGrid()
	for x := range arminWidth {
		drop := drops[x]
		// Draw the settled pixels for this column.
		for row := displayHeight - 1; row >= displayHeight-drop["settled"]; row-- {
			if row >= 0 {
				c.grid[row][x] = c.finalGrid[row][x]
			}
		}
		if drop["settled"] >= displayHeight {
			continue
		}
		// The lowest non-space pixel is the column's target row.
		targetRow := -1
		for row := displayHeight - 1 - drop["settled"]; row >= 0; row-- {
			if c.finalGrid[row][x] != " " {
				targetRow = row
				break
			}
		}
		if targetRow < 0 {
			// Nothing is left above the settled region, so the column is
			// visually complete. Upstream leaves the interval running here; the
			// port treats the column as settled so the owner loop stops arming
			// animation frames (D479).
			continue
		}
		allSettled = false
		drop["y"]++
		if drop["y"] >= 0 && drop["y"] < displayHeight {
			if targetRow >= 0 && drop["y"] >= targetRow {
				drop["settled"] = displayHeight - targetRow
				drop["y"] = -c.rng.Intn(5) - 1
			} else {
				c.grid[drop["y"]][x] = "▓"
			}
		}
	}
	return allSettled
}

func (c *ArminComponent) tickFade() bool { return c.revealPositions(15) }

// revealPositions copies the next pixelsPerFrame shuffled positions from the
// final grid, reporting true once every position is revealed (upstream
// tickFade and tickDissolve, which differ only in that count).
func (c *ArminComponent) revealPositions(pixelsPerFrame int) bool {
	state := c.effectState
	positions := state["positions"].([][2]int)
	idx := state["idx"].(int)
	for range pixelsPerFrame {
		if idx >= len(positions) {
			state["idx"] = idx
			return true
		}
		pos := positions[idx]
		c.grid[pos[0]][pos[1]] = c.finalGrid[pos[0]][pos[1]]
		idx++
	}
	state["idx"] = idx
	return false
}

func (c *ArminComponent) tickCrt() bool {
	state := c.effectState
	expansion := state["expansion"].(int)
	displayHeight := len(c.grid)
	midRow := displayHeight / 2
	c.grid = c.emptyGrid()
	top := midRow - expansion
	bottom := midRow + expansion
	for row := max(0, top); row <= min(displayHeight-1, bottom); row++ {
		copy(c.grid[row], c.finalGrid[row])
	}
	state["expansion"] = expansion + 1
	return expansion+1 > displayHeight
}

func (c *ArminComponent) tickGlitch() bool {
	state := c.effectState
	phase := state["phase"].(int)
	glitchFrames := state["glitchFrames"].(int)
	displayHeight := len(c.grid)
	if phase < glitchFrames {
		next := make([][]string, len(c.grid))
		for row := range c.finalGrid {
			offset := c.rng.Intn(7) - 3
			glitchRow := append([]string{}, c.finalGrid[row]...)
			if c.rng.Float64() < 0.3 {
				// Random horizontal offset (JS slice semantics for a negative
				// start).
				start := offset
				if start < 0 {
					start += len(glitchRow)
				}
				end := offset
				if end < 0 {
					end += len(glitchRow)
				}
				shifted := append(append([]string{}, glitchRow[start:]...), glitchRow[:end]...)
				next[row] = shifted[:min(len(shifted), arminWidth)]
				continue
			}
			if c.rng.Float64() < 0.2 {
				next[row] = append([]string{}, c.finalGrid[c.rng.Intn(displayHeight)]...)
				continue
			}
			next[row] = glitchRow
		}
		c.grid = next
		state["phase"] = phase + 1
		return false
	}
	c.grid = make([][]string, len(c.finalGrid))
	for row := range c.finalGrid {
		c.grid[row] = append([]string{}, c.finalGrid[row]...)
	}
	return true
}

func (c *ArminComponent) tickDissolve() bool { return c.revealPositions(20) }

// Render renders the animation grid with the accent color.
func (c *ArminComponent) Render(width int) []string {
	if width == c.cachedWidth && c.cachedLines != nil {
		return c.cachedLines
	}
	theme := ActiveTheme()
	const padding = 1
	availableWidth := width - padding

	var lines []string
	for _, row := range c.grid {
		// The reference clips with `row.slice(0, availableWidth)`, where a
		// negative end counts from the row's end: a zero-width frame keeps all
		// but the last cell rather than slicing out of range.
		end := availableWidth
		if end < 0 {
			end += len(row)
		}
		clipped := strings.Join(row[:max(0, min(end, len(row)))], "")
		padRight := max(0, width-padding-tui.VisibleWidth(clipped))
		lines = append(lines, " "+theme.Fg("accent", clipped)+strings.Repeat(" ", padRight))
	}

	message := "ARMIN SAYS HI"
	msgPadRight := max(0, width-padding-len(message))
	lines = append(lines, " "+theme.Fg("accent", message)+strings.Repeat(" ", msgPadRight))

	c.cachedLines = lines
	c.cachedWidth = width
	return lines
}

// Invalidate drops the render cache.
func (c *ArminComponent) Invalidate() { c.cachedWidth = 0 }

var (
	_ tui.Component       = (*ArminComponent)(nil)
	_ tui.Animator        = (*ArminComponent)(nil)
	_ tui.AnimationTicker = (*ArminComponent)(nil)
)
