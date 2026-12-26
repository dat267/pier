package interactive

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of src/modes/interactive/components/{theme-selector,
// show-images-selector,thinking-selector,user-message-selector,
// trust-selector,custom-message}.ts.

var themeSelectListLayout = tui.SelectListLayoutOptions{
	MinPrimaryColumnWidth: 12, HasMin: true,
	MaxPrimaryColumnWidth: 32, HasMax: true,
}

// ThemeSelectorComponent renders the theme selector.
type ThemeSelectorComponent struct {
	*tui.Container

	selectList *tui.SelectList
	onPreview  func(themeName string)
}

// NewThemeSelectorComponent creates the selector.
func NewThemeSelectorComponent(currentTheme string, onSelect func(string), onCancel func(), onPreview func(string)) *ThemeSelectorComponent {
	component := &ThemeSelectorComponent{Container: &tui.Container{}, onPreview: onPreview}

	themes := AvailableThemes()
	items := make([]tui.SelectItem, 0, len(themes))
	for _, name := range themes {
		description := ""
		if name == currentTheme {
			description = "(current)"
		}
		items = append(items, tui.SelectItem{Value: name, Label: name, Description: description})
	}

	component.AddChild(NewDynamicBorder(nil))
	component.selectList = tui.NewSelectList(items, 10, GetSelectListTheme(), themeSelectListLayout)
	for index, name := range themes {
		if name == currentTheme {
			component.selectList.SetSelectedIndex(index)
			break
		}
	}
	component.selectList.OnSelect = func(item tui.SelectItem) {
		if onSelect != nil {
			onSelect(item.Value)
		}
	}
	component.selectList.OnCancel = func() {
		if onCancel != nil {
			onCancel()
		}
	}
	component.selectList.OnSelectionChange = func(item tui.SelectItem) {
		if component.onPreview != nil {
			component.onPreview(item.Value)
		}
	}
	component.AddChild(component.selectList)
	component.AddChild(NewDynamicBorder(nil))
	return component
}

// GetSelectList returns the underlying list.
func (c *ThemeSelectorComponent) GetSelectList() *tui.SelectList { return c.selectList }

// ShowImagesSelectorComponent renders the show-images selector.
type ShowImagesSelectorComponent struct {
	*tui.Container

	selectList *tui.SelectList
}

// NewShowImagesSelectorComponent creates the selector.
func NewShowImagesSelectorComponent(currentValue bool, onSelect func(show bool), onCancel func()) *ShowImagesSelectorComponent {
	component := &ShowImagesSelectorComponent{Container: &tui.Container{}}
	items := []tui.SelectItem{
		{Value: "yes", Label: "Yes", Description: "Show images inline in terminal"},
		{Value: "no", Label: "No", Description: "Show text placeholder instead"},
	}
	component.AddChild(NewDynamicBorder(nil))
	component.selectList = tui.NewSelectList(items, 5, GetSelectListTheme(), themeSelectListLayout)
	if currentValue {
		component.selectList.SetSelectedIndex(0)
	} else {
		component.selectList.SetSelectedIndex(1)
	}
	component.selectList.OnSelect = func(item tui.SelectItem) {
		if onSelect != nil {
			onSelect(item.Value == "yes")
		}
	}
	component.selectList.OnCancel = func() {
		if onCancel != nil {
			onCancel()
		}
	}
	component.AddChild(component.selectList)
	component.AddChild(NewDynamicBorder(nil))
	return component
}

// ThinkingLevelDescriptions maps thinking levels to descriptions.
var ThinkingLevelDescriptions = map[string]string{
	"off":     "No reasoning",
	"minimal": "Very brief reasoning",
	"low":     "Light reasoning",
	"medium":  "Moderate reasoning",
	"high":    "Deep reasoning",
	"xhigh":   "Extra-high reasoning",
	"max":     "Maximum reasoning",
}

// ThinkingSelectorComponent renders the thinking level selector.
type ThinkingSelectorComponent struct {
	*tui.Container

	searchInput          *tui.Input
	selectList           *tui.SelectList
	selectListChildIndex int
	allItems             []tui.SelectItem
	onSelect             func(level string)
	onCancel             func()
	onSelectAsDefault    func(level string)
	focused              bool
}

// Select invokes the selection callback (test seam).
func (c *ThinkingSelectorComponent) Select(level string) {
	if c.onSelect != nil {
		c.onSelect(level)
	}
}

// SelectAsDefault invokes the save-as-default callback (test seam).
func (c *ThinkingSelectorComponent) SelectAsDefault(level string) {
	if c.onSelectAsDefault != nil {
		c.onSelectAsDefault(level)
	}
}

// Select invokes the fork callback (test seam).
func (c *UserMessageSelectorComponent) Select(entryID string) {
	if c.messageList != nil && c.messageList.OnSelect != nil {
		c.messageList.OnSelect(entryID)
	}
}

// Select invokes the trust callback (test seam).
func (c *TrustSelectorComponent) Select(selection TrustSelection) {
	if c.onSelect != nil {
		c.onSelect(selection)
	}
}

// NewThinkingSelectorComponent creates the selector.
func NewThinkingSelectorComponent(currentLevel string, availableLevels []string, onSelect func(string), onCancel func(), onSelectAsDefault func(string), defaultThinkingLevel string) *ThinkingSelectorComponent {
	theme := ActiveTheme()
	component := &ThinkingSelectorComponent{
		Container:         &tui.Container{},
		onSelect:          onSelect,
		onCancel:          onCancel,
		onSelectAsDefault: onSelectAsDefault,
	}

	for _, level := range availableLevels {
		marker := "  "
		if level == currentLevel {
			marker = "✓ "
		}
		description := ThinkingLevelDescriptions[level]
		if level == defaultThinkingLevel {
			description = ThinkingLevelDescriptions[level] + " · default"
		}
		component.allItems = append(component.allItems, tui.SelectItem{
			Value: level, Label: marker + level, Description: description,
		})
	}

	component.AddChild(NewDynamicBorder(nil))
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(tui.NewText("Thinking Level", 0, 0, nil))
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(tui.NewText(KeyDisplayText("app.thinking.cycle")+" cycles thinking levels in-session", 0, 0, nil))
	component.AddChild(tui.NewSpacer(1))

	component.searchInput = tui.NewInput(tui.InputOptions{})
	component.searchInput.OnSubmit = func(string) { component.selectList.HandleInput("\r") }
	component.AddChild(component.searchInput)
	component.AddChild(tui.NewSpacer(1))

	component.selectList = component.buildSelectList(component.allItems, currentLevel)
	component.selectListChildIndex = len(component.Children)
	component.AddChild(component.selectList)
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(tui.NewText(theme.Fg("dim",
		"  "+KeyDisplayText("tui.select.confirm")+" to select · "+KeyDisplayText("app.thinking.save")+
			" to set as default · "+KeyDisplayText("tui.select.cancel")+" to cancel"), 0, 0, nil))
	component.AddChild(NewDynamicBorder(nil))
	return component
}

func (c *ThinkingSelectorComponent) buildSelectList(items []tui.SelectItem, preselect string) *tui.SelectList {
	maxVisible := max(len(items), 1)
	list := tui.NewSelectList(items, maxVisible, GetSelectListTheme(), themeSelectListLayout)
	for index, item := range items {
		if item.Value == preselect {
			list.SetSelectedIndex(index)
			break
		}
	}
	list.OnSelect = func(item tui.SelectItem) {
		if c.onSelect != nil {
			c.onSelect(item.Value)
		}
	}
	list.OnCancel = func() {
		if c.onCancel != nil {
			c.onCancel()
		}
	}
	return list
}

func (c *ThinkingSelectorComponent) applyFilter(query string) {
	filtered := c.allItems
	if query != "" {
		filtered = tui.FuzzyFilter(c.allItems, query, func(item tui.SelectItem) string {
			return item.Value + " " + item.Description
		})
	}
	selectedValue := ""
	if selected, ok := c.selectList.GetSelectedItem(); ok {
		selectedValue = selected.Value
	}
	newList := c.buildSelectList(filtered, selectedValue)
	c.Children[c.selectListChildIndex] = newList
	c.selectList = newList
}

// HandleInput processes input.
func (c *ThinkingSelectorComponent) HandleInput(data string) {
	kb := tui.GetKeybindings()
	if kb.Matches(data, "app.thinking.save") && c.onSelectAsDefault != nil {
		if selected, ok := c.selectList.GetSelectedItem(); ok {
			c.onSelectAsDefault(selected.Value)
		}
		return
	}
	isNav := kb.Matches(data, "tui.select.up") || kb.Matches(data, "tui.select.down") ||
		kb.Matches(data, "tui.select.confirm") || kb.Matches(data, "tui.select.cancel")
	if isNav {
		c.selectList.HandleInput(data)
		return
	}
	// Cursor keys leave the query as it is and must not move the selection
	// (thinking-selector.ts, v1.6.0, #12334).
	if query, changed := searchInputChanged(c.searchInput, data); changed {
		c.applyFilter(query)
	}
}

// GetSelectList returns the underlying list.
func (c *ThinkingSelectorComponent) GetSelectList() *tui.SelectList { return c.selectList }

// SetFocused implements Focusable.
func (c *ThinkingSelectorComponent) SetFocused(focused bool) {
	c.focused = focused
	c.searchInput.SetFocused(focused)
}

// IsFocused implements Focusable.
func (c *ThinkingSelectorComponent) IsFocused() bool { return c.focused }

// UserMessageItem is a selectable user message.
type UserMessageItem struct {
	ID        string
	Text      string
	Timestamp string
}

// UserMessageList renders the user message list.
type UserMessageList struct {
	messages      []UserMessageItem
	selectedIndex int
	maxVisible    int

	OnSelect func(entryID string)
	OnCancel func()
}

// NewUserMessageList creates the list.
func NewUserMessageList(messages []UserMessageItem, initialSelectedID string) *UserMessageList {
	selected := -1
	if initialSelectedID != "" {
		for index, message := range messages {
			if message.ID == initialSelectedID {
				selected = index
				break
			}
		}
	}
	if selected < 0 {
		selected = max(0, len(messages)-1)
	}
	return &UserMessageList{messages: messages, selectedIndex: selected, maxVisible: 10}
}

// Invalidate drops cached state (none).
func (l *UserMessageList) Invalidate() {}

// CapturesViewportInput reports that the open list owns page keys
// (pi v1.5.0 user-message-selector.ts).
func (l *UserMessageList) CapturesViewportInput() bool { return true }

// Render renders the list.
func (l *UserMessageList) Render(width int) []string {
	theme := ActiveTheme()
	var lines []string
	if len(l.messages) == 0 {
		return []string{theme.Fg("muted", "  No user messages found")}
	}
	startIndex := max(0, min(l.selectedIndex-l.maxVisible/2, len(l.messages)-l.maxVisible))
	endIndex := min(startIndex+l.maxVisible, len(l.messages))
	for i := startIndex; i < endIndex; i++ {
		message := l.messages[i]
		isSelected := i == l.selectedIndex
		normalized := ai.JSTrim(strings.ReplaceAll(tui.SanitizeUntrustedText(message.Text), "\n", " "))
		cursor := "  "
		if isSelected {
			cursor = theme.Fg("accent", "› ")
		}
		truncated := tui.TruncateToWidth(normalized, width-2, "...", false)
		line := truncated
		if isSelected {
			line = theme.Bold(truncated)
		}
		lines = append(lines, cursor+line)
		lines = append(lines, theme.Fg("muted", "  Message "+strconv.Itoa(i+1)+" of "+strconv.Itoa(len(l.messages))))
		lines = append(lines, "")
	}
	if startIndex > 0 || endIndex < len(l.messages) {
		lines = append(lines, theme.Fg("muted", "  ("+strconv.Itoa(l.selectedIndex+1)+"/"+strconv.Itoa(len(l.messages))+")"))
	}
	return lines
}

// HandleInput processes navigation and selection.
func (l *UserMessageList) HandleInput(data string) {
	kb := tui.GetKeybindings()
	switch {
	case kb.Matches(data, "tui.select.up"):
		if l.selectedIndex == 0 {
			l.selectedIndex = len(l.messages) - 1
		} else {
			l.selectedIndex--
		}
	case kb.Matches(data, "tui.select.down"):
		if l.selectedIndex == len(l.messages)-1 {
			l.selectedIndex = 0
		} else {
			l.selectedIndex++
		}
	case kb.Matches(data, "tui.select.pageUp") || kb.Matches(data, "tui.select.pageDown"):
		// Page keys move by one visible page, clamped to the list bounds
		// (pi v1.5.0 user-message-selector.ts).
		if len(l.messages) == 0 {
			return
		}
		pageIndex, _ := tui.SelectPageIndex(kb, data, l.selectedIndex, len(l.messages), l.maxVisible)
		if pageIndex != l.selectedIndex {
			l.selectedIndex = pageIndex
		}
	case kb.Matches(data, "tui.select.confirm"):
		if l.selectedIndex >= 0 && l.selectedIndex < len(l.messages) && l.OnSelect != nil {
			l.OnSelect(l.messages[l.selectedIndex].ID)
		}
	case kb.Matches(data, "tui.select.cancel"):
		if l.OnCancel != nil {
			l.OnCancel()
		}
	}
}

// SelectedIndex returns the selected index.
func (l *UserMessageList) SelectedIndex() int { return l.selectedIndex }

// UserMessageSelectorComponent renders the fork-from-message selector.
type UserMessageSelectorComponent struct {
	*tui.Container

	messageList *UserMessageList
}

// NewUserMessageSelectorComponent creates the selector. post marshals the
// auto-cancel onto the UI loop (upstream's single-threaded timer); with no
// post there is no loop to run it on, so the selector does not auto-cancel
// rather than calling onCancel from the timer goroutine.
func NewUserMessageSelectorComponent(messages []UserMessageItem, onSelect func(entryID string), onCancel func(), initialSelectedID string, post func(func())) *UserMessageSelectorComponent {
	theme := ActiveTheme()
	component := &UserMessageSelectorComponent{Container: &tui.Container{}}
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(tui.NewText(theme.Bold("Fork from Message"), 1, 0, nil))
	component.AddChild(tui.NewText(theme.Fg("muted",
		"Select a user message to copy the active path up to that point into a new session"), 1, 0, nil))
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(NewDynamicBorder(nil))
	component.AddChild(tui.NewSpacer(1))

	component.messageList = NewUserMessageList(messages, initialSelectedID)
	component.messageList.OnSelect = onSelect
	component.messageList.OnCancel = onCancel
	component.AddChild(component.messageList)

	component.AddChild(tui.NewSpacer(1))
	component.AddChild(NewDynamicBorder(nil))

	if len(messages) == 0 && post != nil && onCancel != nil {
		go func() {
			// Auto-cancel shortly after mounting (upstream's 100ms timer),
			// marshaled onto the UI loop like any render-side mutation.
			delayMillis(100)
			post(onCancel)
		}()
	}
	return component
}

// GetMessageList returns the message list.
func (c *UserMessageSelectorComponent) GetMessageList() *UserMessageList { return c.messageList }

// TrustSelection is the selected trust decision.
type TrustSelection struct {
	Trusted bool
	Updates []coding.ProjectTrustUpdate
}

// TrustSelectorOptions configure the trust selector.
type TrustSelectorOptions struct {
	Cwd                string
	SavedDecision      *coding.ProjectTrustStoreEntry
	ProjectTrusted     bool
	OnSelect           func(selection TrustSelection)
	OnCancel           func()
	IncludeSessionOnly bool
}

// TrustSelectorComponent renders the project trust selector.
type TrustSelectorComponent struct {
	*tui.Container

	selectedIndex int
	listContainer *tui.Container
	trustOptions  []coding.ProjectTrustOption
	savedDecision *coding.ProjectTrustStoreEntry
	onSelect      func(TrustSelection)
	onCancel      func()
}

// NewTrustSelectorComponent creates the selector.
func NewTrustSelectorComponent(options TrustSelectorOptions) *TrustSelectorComponent {
	theme := ActiveTheme()
	component := &TrustSelectorComponent{
		Container:     &tui.Container{},
		savedDecision: options.SavedDecision,
		trustOptions:  coding.GetProjectTrustOptions(options.Cwd, options.IncludeSessionOnly),
		onSelect:      options.OnSelect,
		onCancel:      options.OnCancel,
	}
	for index, option := range component.trustOptions {
		if component.isSavedOption(option) {
			component.selectedIndex = index
			break
		}
	}

	component.AddChild(NewDynamicBorder(nil))
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(tui.NewText(theme.Fg("accent", theme.Bold("Project trust")), 1, 0, nil))
	component.AddChild(tui.NewText(theme.Fg("muted", tui.SanitizeUntrustedText(options.Cwd)), 1, 0, nil))
	component.AddChild(tui.NewSpacer(1))

	savedPath := ""
	if len(component.trustOptions) > 0 {
		savedPath = component.trustOptions[0].SavedPath
	}
	component.AddChild(tui.NewText(theme.Fg("muted",
		"Saved decision: "+tui.SanitizeUntrustedText(formatTrustDecision(savedPath, options.SavedDecision))), 1, 0, nil))
	current := "untrusted"
	if options.ProjectTrusted {
		current = "trusted"
	}
	component.AddChild(tui.NewText(theme.Fg("muted", "Current session: "+current), 1, 0, nil))
	component.AddChild(tui.NewSpacer(1))

	component.listContainer = &tui.Container{}
	component.AddChild(component.listContainer)
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(tui.NewText(RawKeyHint("↑↓", "navigate")+"  "+
		KeyHint("tui.select.confirm", "save")+"  "+KeyHint("tui.select.cancel", "cancel"), 1, 0, nil))
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(NewDynamicBorder(nil))

	component.updateList()
	return component
}

func (c *TrustSelectorComponent) isSavedOption(option coding.ProjectTrustOption) bool {
	return option.SavedPath != "" && c.savedDecision != nil &&
		c.savedDecision.Decision == option.Trusted && c.savedDecision.Path == option.SavedPath
}

func (c *TrustSelectorComponent) updateList() {
	theme := ActiveTheme()
	c.listContainer.Clear()
	for index, option := range c.trustOptions {
		isSelected := index == c.selectedIndex
		isCurrent := c.isSavedOption(option)
		currentMarker := "  "
		if isCurrent {
			currentMarker = theme.Fg("accent", "✓ ")
		}
		prefix := "  "
		if isSelected {
			prefix = theme.Fg("accent", "→ ")
		}
		plainLabel := tui.SanitizeUntrustedText(option.Label)
		label := theme.Fg("text", plainLabel)
		if isSelected {
			label = theme.Fg("accent", plainLabel)
		}
		c.listContainer.AddChild(tui.NewText(prefix+currentMarker+label, 1, 0, nil))
	}
}

// HandleInput processes navigation and selection.
func (c *TrustSelectorComponent) HandleInput(data string) {
	kb := tui.GetKeybindings()
	switch {
	case kb.Matches(data, "tui.select.up") || data == "k":
		c.selectedIndex = max(0, c.selectedIndex-1)
		c.updateList()
	case kb.Matches(data, "tui.select.down") || data == "j":
		c.selectedIndex = min(len(c.trustOptions)-1, c.selectedIndex+1)
		c.updateList()
	case kb.Matches(data, "tui.select.confirm") || data == "\n":
		if c.selectedIndex >= 0 && c.selectedIndex < len(c.trustOptions) && c.onSelect != nil {
			option := c.trustOptions[c.selectedIndex]
			c.onSelect(TrustSelection{Trusted: option.Trusted, Updates: option.Updates})
		}
	case kb.Matches(data, "tui.select.cancel"):
		if c.onCancel != nil {
			c.onCancel()
		}
	}
}

func formatTrustDecision(trustPath string, decision *coding.ProjectTrustStoreEntry) string {
	if decision == nil {
		return "none"
	}
	label := "untrusted"
	if decision.Decision {
		label = "trusted"
	}
	if trustPath != "" && decision.Path != trustPath {
		return label + " (inherited from " + decision.Path + ")"
	}
	return label + " (" + decision.Path + ")"
}

// MessageRenderer renders a custom message (extension surface).
type MessageRenderer func(message CustomMessagePayload, options MessageRenderOptions, theme *Theme) tui.Component

// MessageRenderOptions configure the custom message rendering.
type MessageRenderOptions struct {
	Expanded  bool
	OutputPad int
}

// CustomMessagePayload is the custom message content.
type CustomMessagePayload struct {
	CustomType string
	// Content is either plain text or a list of text blocks.
	Text   string
	Blocks []string
}

// CustomMessageComponent renders a custom session message.
type CustomMessageComponent struct {
	*tui.Container

	message        CustomMessagePayload
	customRenderer MessageRenderer
	box            *tui.Box
	custom         tui.Component
	markdownTheme  tui.MarkdownTheme
	expanded       bool
	outputPad      int
}

// NewCustomMessageComponent creates the component.
func NewCustomMessageComponent(message CustomMessagePayload, customRenderer MessageRenderer, markdownTheme *tui.MarkdownTheme, outputPad int) *CustomMessageComponent {
	theme := ActiveTheme()
	component := &CustomMessageComponent{
		Container:      &tui.Container{},
		message:        message,
		customRenderer: customRenderer,
		markdownTheme:  markdownThemeValue(markdownTheme),
		outputPad:      outputPad,
	}
	component.AddChild(tui.NewSpacer(1))
	component.box = tui.NewBox(1, 1, func(text string) string { return theme.Bg("customMessageBg", text) })
	component.rebuild()
	return component
}

// SetExpanded toggles the expanded state.
func (c *CustomMessageComponent) SetExpanded(expanded bool) {
	if c.expanded != expanded {
		c.expanded = expanded
		c.rebuild()
	}
}

// SetOutputPad updates the horizontal padding.
func (c *CustomMessageComponent) SetOutputPad(pad int) {
	if c.outputPad != pad {
		c.outputPad = pad
		c.rebuild()
	}
}

// Invalidate rebuilds the content.
func (c *CustomMessageComponent) Invalidate() {
	c.Container.Invalidate()
	c.rebuild()
}

func (c *CustomMessageComponent) rebuild() {
	theme := ActiveTheme()
	if c.custom != nil {
		c.Container.RemoveChild(c.custom)
		c.custom = nil
	}
	c.Container.RemoveChild(c.box)

	if c.customRenderer != nil {
		component := safeMessageRender(c.customRenderer, c.message,
			MessageRenderOptions{Expanded: c.expanded, OutputPad: c.outputPad}, theme)
		if component != nil {
			c.custom = component
			c.Container.AddChild(component)
			return
		}
	}

	c.Container.AddChild(c.box)
	c.box.Clear()
	// The output padding follows the setting on every rebuild, as the assistant,
	// user and tool components do (custom-message.ts setPaddingX).
	c.box.SetPaddingX(c.outputPad)

	// customType comes from an extension's sendMessage call and is persisted in
	// the session file, so it is session text like the body below: render it as
	// data instead of letting an escape sequence it carries run in the frame
	// (D342, D422).
	label := theme.Fg("customMessageLabel", "\x1b[1m["+tui.SanitizeUntrustedText(c.message.CustomType)+"]\x1b[22m")
	c.box.AddChild(tui.NewText(label, 0, 0, nil))
	c.box.AddChild(tui.NewSpacer(1))

	text := c.message.Text
	if text == "" && len(c.message.Blocks) > 0 {
		text = strings.Join(c.message.Blocks, "\n")
	}
	c.box.AddChild(tui.NewMarkdown(text, 0, 0, c.markdownTheme,
		&tui.DefaultTextStyle{Color: func(value string) string { return theme.Fg("customMessageText", value) }},
		tui.MarkdownOptions{}))
}

func safeMessageRender(renderer MessageRenderer, message CustomMessagePayload, options MessageRenderOptions, theme *Theme) (component tui.Component) {
	defer func() {
		if recover() != nil {
			component = nil
		}
	}()
	return renderer(message, options, theme)
}

// BackgroundTasksSelectorComponent lists the background tool calls still
// running; selecting one hands its tool call id to onSelect so the transcript
// can scroll to that call's frame (D870). It refreshes from the session once a
// second while open, cancels the selected call with x, and copies its output
// path with y.
type BackgroundTasksSelectorComponent struct {
	*tui.Container

	selectList *tui.SelectList
	tasks      []coding.BackgroundCall
	cancelling map[string]bool
	summaries  map[string]string

	onSelect      func(toolCallID string)
	onCancel      func()
	onCancelTask  func(handle string) bool
	onCopyOutput  func(path string) bool
	refresh       func() []coding.BackgroundCall
	requestRender func()
}

var backgroundTasksSelectListLayout = tui.SelectListLayoutOptions{
	MinPrimaryColumnWidth: 18, HasMin: true,
	MaxPrimaryColumnWidth: 36, HasMax: true,
	TruncatePrimary: func(context tui.SelectListTruncatePrimaryContext) string {
		return tui.TruncateToWidth(context.Text, context.MaxWidth, "…", false)
	},
	TruncateDescription: func(text string, maxWidth int) string {
		return tui.TruncateToWidth(text, maxWidth, "…", false)
	},
}

// backgroundTaskSummaryArgumentLimit bounds how much of a call's arguments the
// /tasks row inspects, so a backgrounded write with a large payload does not
// stall the UI owner loop (D870).
const backgroundTaskSummaryArgumentLimit = 64 * 1024

func truncateTaskSummary(text string) string {
	return tui.TruncateToWidth(tui.SanitizeUntrustedText(text), 80, "…", false)
}

func backgroundSummaryKey(key string) bool {
	switch key {
	case "command", "cmd", "path", "file_path", "filePath", "pattern", "query", "url", "prompt", "name":
		return true
	default:
		return false
	}
}

// summaryFieldFromObject decodes top-level fields until it finds a known string
// member, stopping before any later large payload.
func summaryFieldFromObject(input []byte) string {
	decoder := json.NewDecoder(bytes.NewReader(input))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return ""
	}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return ""
		}
		key, ok := keyToken.(string)
		if !ok {
			return ""
		}
		if backgroundSummaryKey(key) {
			var raw json.RawMessage
			if err := decoder.Decode(&raw); err != nil {
				return ""
			}
			var value string
			if json.Unmarshal(raw, &value) != nil {
				continue
			}
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return truncateTaskSummary(trimmed)
			}
			continue
		}
		var discard json.RawMessage
		if err := decoder.Decode(&discard); err != nil {
			return ""
		}
	}
	return ""
}

// backgroundTaskSummary returns a one-line hint of the call's arguments for
// the /tasks row, preferring the member that names what the call does.
func backgroundTaskSummary(arguments json.RawMessage) string {
	if len(arguments) == 0 {
		return ""
	}
	input := arguments
	truncated := false
	if len(input) > backgroundTaskSummaryArgumentLimit {
		input = input[:backgroundTaskSummaryArgumentLimit]
		truncated = true
	}
	if summary := summaryFieldFromObject(input); summary != "" {
		return summary
	}
	if truncated {
		return truncateTaskSummary(string(input))
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, arguments); err == nil {
		switch text := compact.String(); text {
		case "", "{}", "null", "[]":
			return ""
		default:
			return truncateTaskSummary(text)
		}
	}
	return ""
}

// NewBackgroundTasksSelectorComponent creates the selector.
func NewBackgroundTasksSelectorComponent(
	tasks []coding.BackgroundCall,
	onSelect func(toolCallID string),
	onCancel func(),
) *BackgroundTasksSelectorComponent {
	component := &BackgroundTasksSelectorComponent{
		Container:  &tui.Container{},
		tasks:      append([]coding.BackgroundCall(nil), tasks...),
		cancelling: map[string]bool{},
		summaries:  map[string]string{},
		onSelect:   onSelect,
		onCancel:   onCancel,
	}
	component.rebuild()
	return component
}

// SetRefresh makes the selector poll the session for the live list of running
// calls each animation tick (D870).
func (c *BackgroundTasksSelectorComponent) SetRefresh(refresh func() []coding.BackgroundCall) {
	c.refresh = refresh
}

// SetCancelTask wires x to cancel the selected call (D870).
func (c *BackgroundTasksSelectorComponent) SetCancelTask(fn func(handle string) bool) {
	c.onCancelTask = fn
	c.rebuild()
}

// SetCopyOutput wires y to copy the selected call's output path (D870).
func (c *BackgroundTasksSelectorComponent) SetCopyOutput(fn func(path string) bool) {
	c.onCopyOutput = fn
	c.rebuild()
}

// SetRequestRender wires the owner's repaint request so a changed refresh
// paints immediately instead of waiting for the next animation wake (D870).
func (c *BackgroundTasksSelectorComponent) SetRequestRender(fn func()) {
	c.requestRender = fn
}

func backgroundTaskItem(task coding.BackgroundCall, summary string, cancelling map[string]bool) tui.SelectItem {
	label := tui.SanitizeUntrustedText(task.Handle)
	if task.ToolName != "" {
		label += " (" + tui.SanitizeUntrustedText(task.ToolName) + ")"
	}
	parts := make([]string, 0, 3)
	if summary != "" {
		parts = append(parts, summary)
	}
	status := "running"
	if task.Cancelling || cancelling[task.Handle] {
		status = "cancelling"
	}
	parts = append(parts, status)
	if task.OutputPath != "" {
		parts = append(parts, tui.SanitizeUntrustedText(task.OutputPath))
	}
	return tui.SelectItem{
		Value:       task.ToolCallID,
		Label:       label,
		Description: strings.Join(parts, " · "),
	}
}

func (c *BackgroundTasksSelectorComponent) buildItems() []tui.SelectItem {
	items := make([]tui.SelectItem, 0, len(c.tasks))
	summaries := make(map[string]string, len(c.tasks))
	for _, task := range c.tasks {
		summary := backgroundTaskSummary(task.Arguments)
		summaries[task.ToolCallID] = summary
		items = append(items, backgroundTaskItem(task, summary, c.cancelling))
	}
	c.summaries = summaries
	return items
}

func (c *BackgroundTasksSelectorComponent) buildItemsCached() []tui.SelectItem {
	items := make([]tui.SelectItem, 0, len(c.tasks))
	for _, task := range c.tasks {
		items = append(items, backgroundTaskItem(task, c.summaries[task.ToolCallID], c.cancelling))
	}
	return items
}

func (c *BackgroundTasksSelectorComponent) rebuild() {
	c.rebuildItems(c.buildItems())
}

func (c *BackgroundTasksSelectorComponent) rebuildCached() {
	c.rebuildItems(c.buildItemsCached())
}

func (c *BackgroundTasksSelectorComponent) rebuildItems(items []tui.SelectItem) {
	theme := ActiveTheme()
	selectedValue := ""
	if c.selectList != nil {
		if item, ok := c.selectList.GetSelectedItem(); ok {
			selectedValue = item.Value
		}
	}
	c.selectList = tui.NewSelectList(items, 10, GetSelectListTheme(), backgroundTasksSelectListLayout)
	c.selectList.OnSelect = func(item tui.SelectItem) {
		if c.onSelect != nil {
			c.onSelect(item.Value)
		}
	}
	c.selectList.OnCancel = func() {
		if c.onCancel != nil {
			c.onCancel()
		}
	}
	if selectedValue != "" {
		for index, item := range items {
			if item.Value == selectedValue {
				c.selectList.SetSelectedIndex(index)
				break
			}
		}
	}
	c.Container.Clear()
	c.AddChild(NewDynamicBorder(nil))
	title := "Background Tasks"
	if len(c.tasks) > 0 {
		title += " (" + strconv.Itoa(len(c.tasks)) + ")"
	}
	c.AddChild(tui.NewText(theme.Bold(theme.Fg("accent", title)), 1, 0, nil))
	c.AddChild(tui.NewSpacer(1))
	if len(c.tasks) == 0 {
		c.AddChild(tui.NewText(theme.Fg("muted", "  No running background tasks."), 0, 0, nil))
	} else {
		c.AddChild(c.selectList)
	}
	c.AddChild(tui.NewSpacer(1))
	var hints []string
	if len(c.tasks) == 0 {
		hints = []string{KeyDisplayText("tui.select.cancel") + " close"}
	} else {
		hints = []string{KeyDisplayText("tui.select.confirm") + " scroll"}
		if c.onCancelTask != nil {
			hints = append(hints, "x cancel")
		}
		if c.onCopyOutput != nil {
			hints = append(hints, "y copy")
		}
		hints = append(hints, KeyDisplayText("tui.select.cancel")+" close")
	}
	c.AddChild(tui.NewText(theme.Fg("dim", "  "+strings.Join(hints, " · ")), 0, 0, nil))
	c.AddChild(NewDynamicBorder(nil))
}

// GetSelectList returns the underlying select list (test seam).
func (c *BackgroundTasksSelectorComponent) GetSelectList() *tui.SelectList { return c.selectList }

func (c *BackgroundTasksSelectorComponent) selectedTask() (coding.BackgroundCall, bool) {
	if c.selectList == nil {
		return coding.BackgroundCall{}, false
	}
	item, ok := c.selectList.GetSelectedItem()
	if !ok {
		return coding.BackgroundCall{}, false
	}
	for _, task := range c.tasks {
		if task.ToolCallID == item.Value {
			return task, true
		}
	}
	return coding.BackgroundCall{}, false
}

// HandleInput forwards input to the select list, handling the task actions
// x (cancel) and y (copy output path) first.
func (c *BackgroundTasksSelectorComponent) HandleInput(data string) {
	switch data {
	case "x", "X":
		if c.onCancelTask != nil {
			if task, ok := c.selectedTask(); ok && !task.Cancelling && !c.cancelling[task.Handle] && c.onCancelTask(task.Handle) {
				c.cancelling[task.Handle] = true
				c.rebuildCached()
			}
		}
		return
	case "y", "Y":
		if c.onCopyOutput != nil {
			if task, ok := c.selectedTask(); ok {
				c.onCopyOutput(task.OutputPath)
			}
		}
		return
	}
	if c.selectList != nil {
		c.selectList.HandleInput(data)
	}
}

// CapturesViewportInput reports that the open selector owns page keys.
func (c *BackgroundTasksSelectorComponent) CapturesViewportInput() bool { return true }

// AnimationFrame implements tui.Animator: the list refreshes at the next whole
// second while the selector is open, including its empty state, so a call that
// starts while it is open appears (D870).
func (c *BackgroundTasksSelectorComponent) AnimationFrame(now time.Time) (bool, time.Duration) {
	if c.refresh == nil {
		return false, 0
	}
	next := now.Truncate(time.Second).Add(time.Second)
	delay := next.Sub(now)
	if delay <= 0 {
		delay = time.Second
	}
	return true, delay
}

// AnimationTick implements tui.AnimationTicker: it refreshes the running list
// and requests a paint when the list changed.
func (c *BackgroundTasksSelectorComponent) AnimationTick() {
	if c.refresh == nil {
		return
	}
	tasks := c.refresh()
	if backgroundCallsEqual(c.tasks, tasks) {
		return
	}
	c.setTasks(tasks)
	if c.requestRender != nil {
		c.requestRender()
	}
}

func backgroundCallsEqual(left, right []coding.BackgroundCall) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		a, b := left[index], right[index]
		if a.Handle != b.Handle || a.ToolCallID != b.ToolCallID || a.ToolName != b.ToolName ||
			a.Cancelling != b.Cancelling || a.OutputPath != b.OutputPath ||
			!bytes.Equal(a.Arguments, b.Arguments) || !a.StartedAt.Equal(b.StartedAt) {
			return false
		}
	}
	return true
}

func (c *BackgroundTasksSelectorComponent) setTasks(tasks []coding.BackgroundCall) {
	c.tasks = append([]coding.BackgroundCall(nil), tasks...)
	if len(c.cancelling) > 0 {
		present := make(map[string]bool, len(c.tasks))
		for _, task := range c.tasks {
			present[task.Handle] = true
		}
		for handle := range c.cancelling {
			if !present[handle] {
				delete(c.cancelling, handle)
			}
		}
	}
	c.rebuild()
}

// delayMillis sleeps for the given duration (the upstream setTimeout seam;
// tests replace it).
var delayMillis = timerSleep

// timerSleep sleeps for the given number of milliseconds.
func timerSleep(ms int) {
	if ms <= 0 {
		return
	}
	time.Sleep(time.Duration(ms) * time.Millisecond)
}

// searchInputChanged hands data to a selector's search input and reports the
// resulting query and whether the key changed it. A selector refilters only on
// a change, so cursor keys inside the query keep the selection (#12334).
func searchInputChanged(input *tui.Input, data string) (string, bool) {
	previous := input.Value()
	input.HandleInput(data)
	query := input.Value()
	return query, query != previous
}
