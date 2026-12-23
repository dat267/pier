package interactive

import (
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of src/modes/interactive/components/settings-selector.ts: the main
// /settings selector with the theme, warnings and per-model thinking submenus.

// MermaidRenderingMode controls Mermaid rendering.
type MermaidRenderingMode = string

// WarningSettings are the individual warning toggles.
type WarningSettings struct {
	AnthropicExtraUsage *bool `json:"anthropicExtraUsage,omitempty"`
}

var modelPickerLayout = tui.SelectListLayoutOptions{
	MinPrimaryColumnWidth: 12, HasMin: true,
	MaxPrimaryColumnWidth: 46, HasMax: true,
}

var thinkingDescriptions = map[string]string{
	"off":     "No reasoning",
	"minimal": "Very brief reasoning",
	"low":     "Light reasoning",
	"medium":  "Moderate reasoning",
	"high":    "Deep reasoning",
	"xhigh":   "Extra-high reasoning",
	"max":     "Maximum reasoning",
}

var defaultProjectTrustLabels = []struct{ Value, Label string }{
	{"ask", "Ask"},
	{"always", "Always trust"},
	{"never", "Never trust"},
}

func defaultProjectTrustLabel(value string) string {
	for _, entry := range defaultProjectTrustLabels {
		if entry.Value == value {
			return entry.Label
		}
	}
	return value
}

func defaultProjectTrustByLabel(label string) (string, bool) {
	for _, entry := range defaultProjectTrustLabels {
		if entry.Label == label {
			return entry.Value, true
		}
	}
	return "", false
}

// SettingsConfig is the settings snapshot shown by the selector.
type SettingsConfig struct {
	AutoCompact                bool
	DefaultModel               string
	CurrentModel               *ai.Model
	AvailableDefaultModels     []*ai.Model
	ShowImages                 bool
	ImageWidthCells            int
	AutoResizeImages           bool
	BlockImages                bool
	EnableSkillCommands        bool
	SteeringMode               string
	FollowUpMode               string
	Transport                  ai.Transport
	HTTPIdleTimeoutMs          int64
	CacheWarmingMode           string
	ThinkingLevel              string
	AvailableThinkingLevels    []string
	ModelThinkingLevels        map[string]string
	CurrentTheme               string
	TerminalTheme              TerminalTheme
	AvailableThemes            []string
	HideThinkingBlock          bool
	MermaidRenderingMode       MermaidRenderingMode
	ShowLinkUrls               bool
	CollapseChangelog          bool
	DoubleEscapeAction         string
	TreeFilterMode             string
	ShowHardwareCursor         bool
	EditorPaddingX             int
	OutputPad                  int
	AutocompleteMaxVisible     int
	QuietStartup               coding.QuietStartupSetting
	DefaultProjectTrust        string
	ClearOnShrink              bool
	ShowTerminalProgress       bool
	TuiMode                    string
	FullscreenExitOutput       string
	FullscreenScrollbar        string
	FullscreenCopyOnSelect     bool
	FullscreenWheelScrollLines tui.WheelScrollLines
	Warnings                   WarningSettings
	Notices                    coding.NoticeSettings
}

// SettingsCallbacks receive the settings changes.
type SettingsCallbacks struct {
	OnAutoCompactChange                func(bool)
	OnShowImagesChange                 func(bool)
	OnImageWidthCellsChange            func(int)
	OnAutoResizeImagesChange           func(bool)
	OnBlockImagesChange                func(bool)
	OnEnableSkillCommandsChange        func(bool)
	OnSteeringModeChange               func(string)
	OnFollowUpModeChange               func(string)
	OnTransportChange                  func(ai.Transport)
	OnHTTPIdleTimeoutMsChange          func(int64)
	OnCacheWarmingModeChange           func(string)
	OnModelThinkingLevelChange         func(provider string, modelID string, level string)
	OnModelThinkingLevelRemove         func(provider string, modelID string)
	OnThemeChange                      func(string)
	OnThemePreview                     func(string)
	OnHideThinkingBlockChange          func(bool)
	OnMermaidRenderingModeChange       func(MermaidRenderingMode)
	OnShowLinkUrlsChange               func(bool)
	OnCollapseChangelogChange          func(bool)
	OnDoubleEscapeActionChange         func(string)
	OnTreeFilterModeChange             func(string)
	OnShowHardwareCursorChange         func(bool)
	OnEditorPaddingXChange             func(int)
	OnOutputPadChange                  func(int)
	OnAutocompleteMaxVisibleChange     func(int)
	OnQuietStartupChange               func(coding.QuietStartupSetting)
	OnDefaultProjectTrustChange        func(string)
	OnClearOnShrinkChange              func(bool)
	OnShowTerminalProgressChange       func(bool)
	OnTuiModeChange                    func(string)
	OnFullscreenExitOutputChange       func(string)
	OnFullscreenScrollbarChange        func(string)
	OnFullscreenCopyOnSelectChange     func(bool)
	OnFullscreenWheelScrollLinesChange func(tui.WheelScrollLines)
	OnWarningsChange                   func(WarningSettings)
	OnNoticeChange                     func(key string, shown bool)
	OnCancel                           func()
}

// toggleSetting is one true/false row of a toggle submenu.
type toggleSetting struct {
	key         string
	label       string
	description string
}

var warningToggles = []toggleSetting{{
	key:         "anthropicExtraUsage",
	label:       "Anthropic extra usage",
	description: "Warn when Anthropic subscription auth may use paid extra usage",
}}

var noticeToggles = []toggleSetting{
	{"cacheMisses", "Cache misses", "Show a notice when a response re-bills a significant part of the prompt cache"},
	{"cacheWarming", "Cache warming", "Show the cost of cache warming requests"},
	{"compactionCosts", "Compaction costs", "Show the cost of compactions and branch summaries"},
	{"reasoningDrops", "Reasoning drops", "Show a notice when a provider drops reasoning items from a request"},
}

// toggleSettingsSubmenu edits true/false settings stored together in one
// settings object, such as warnings and notices (upstream
// ToggleSettingsSubmenu, pi v1.7.0). Item ids are the toggle keys.
type toggleSettingsSubmenu struct {
	*tui.Container

	settingsList *tui.SettingsList
}

func newToggleSettingsSubmenu(toggles []toggleSetting, values map[string]bool, onChange func(key string, value bool), onCancel func()) *toggleSettingsSubmenu {
	submenu := &toggleSettingsSubmenu{Container: &tui.Container{}}
	items := make([]tui.SettingItem, 0, len(toggles))
	for _, toggle := range toggles {
		items = append(items, tui.SettingItem{
			ID:           toggle.key,
			Label:        toggle.label,
			Description:  toggle.description,
			CurrentValue: boolStr(values[toggle.key]),
			Values:       []string{"true", "false"},
		})
	}
	submenu.settingsList = tui.NewSettingsList(items, min(len(items), 10), GetSettingsListTheme(),
		func(id string, newValue string) { onChange(id, newValue == "true") },
		onCancel, tui.SettingsListOptions{})
	submenu.AddChild(submenu.settingsList)
	return submenu
}

func (s *toggleSettingsSubmenu) HandleInput(data string) { s.settingsList.HandleInput(data) }

const clearOverrideValue = "__clear__"

func boolStr(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

func modelSettingKey(model *ai.Model) string { return model.Provider + "/" + model.ID }

// D342: model ids and providers come from models.json and the catalog, so the
// submenu title must sanitize them even though upstream renders them raw.
func modelDisplayLabel(model *ai.Model) string {
	return tui.SanitizeUntrustedText(model.ID) + " [" + tui.SanitizeUntrustedText(model.Provider) + "]"
}

func modelThinkingOverridesSummary(overrides map[string]string) string {
	count := len(overrides)
	if count == 0 {
		return "none"
	}
	return strconv.Itoa(count) + " configured"
}

func modelItemLabel(model *ai.Model) string {
	return tui.SanitizeUntrustedText(model.ID) + " " + ActiveTheme().Fg("muted", "["+tui.SanitizeUntrustedText(model.Provider)+"]")
}

func themeItems(availableThemes []string, currentTheme string) []tui.SelectItem {
	items := make([]tui.SelectItem, 0, len(availableThemes))
	for _, name := range availableThemes {
		prefix := "  "
		if name == currentTheme {
			prefix = "✓ "
		}
		// D342: a theme name from a file is only checked for a slash, so strip
		// terminal controls from the displayed label while keeping the raw value.
		item := tui.SelectItem{Value: name, Label: prefix + tui.SanitizeUntrustedText(name)}
		if name == SystemThemeName {
			item.Description = "Theme created from your terminal's colors"
		}
		items = append(items, item)
	}
	return items
}

const automaticThemeValue = "/"

// singleModeThemeItems puts the system theme first, then automatic mode, then
// the remaining themes (upstream singleModeThemeItems).
func singleModeThemeItems(availableThemes []string, currentTheme string) []tui.SelectItem {
	items := themeItems(availableThemes, currentTheme)
	systemIndex := slices.IndexFunc(items, func(item tui.SelectItem) bool {
		return item.Value == SystemThemeName
	})
	var system []tui.SelectItem
	if systemIndex != -1 {
		system = append(system, items[systemIndex])
		items = append(items[:systemIndex], items[systemIndex+1:]...)
	}
	out := append([]tui.SelectItem{}, system...)
	out = append(out, tui.SelectItem{
		Value:       automaticThemeValue,
		Label:       "  automatic",
		Description: "Use separate themes for light and dark terminal appearance",
	})
	return append(out, items...)
}

func preferredTheme(availableThemes []string, preferred string, hasPreferred bool, fallback string) string {
	if hasPreferred && slices.Contains(availableThemes, preferred) {
		return preferred
	}
	if slices.Contains(availableThemes, fallback) {
		return fallback
	}
	if len(availableThemes) > 0 {
		return availableThemes[0]
	}
	return fallback
}

func defaultAutomaticThemes(currentThemeSetting string, availableThemes []string) (lightTheme string, darkTheme string) {
	if light, dark, ok := ParseAutoThemeSetting(&currentThemeSetting); ok {
		return light, dark
	}
	fixed := currentThemeSetting
	hasFixed := !strings.Contains(currentThemeSetting, "/")
	themeName := preferredTheme(availableThemes, fixed, hasFixed, SystemThemeName)
	return themeName, themeName
}

// ThemeSubmenu selects a fixed theme or the automatic light/dark pair.
type ThemeSubmenu struct {
	*tui.Container

	inputComponent tui.Component

	callbacks            *SettingsCallbacks
	availableThemes      []string
	terminalTheme        TerminalTheme
	onDone               func(tui.SubmenuResult)
	originalThemeSetting string
	mode                 string // "single" | "automatic"
	singleTheme          string
	lightTheme           string
	darkTheme            string
}

// NewThemeSubmenu creates the theme submenu.
func NewThemeSubmenu(currentThemeSetting string, terminalTheme TerminalTheme, availableThemes []string, callbacks *SettingsCallbacks, onDone func(tui.SubmenuResult)) *ThemeSubmenu {
	submenu := &ThemeSubmenu{
		Container:            &tui.Container{},
		callbacks:            callbacks,
		availableThemes:      availableThemes,
		terminalTheme:        terminalTheme,
		onDone:               onDone,
		originalThemeSetting: currentThemeSetting,
	}
	_, _, autoTheme := ParseAutoThemeSetting(&currentThemeSetting)
	automaticLight, automaticDark := defaultAutomaticThemes(currentThemeSetting, availableThemes)
	fixedTheme := currentThemeSetting
	hasFixedTheme := !autoTheme && !strings.Contains(currentThemeSetting, "/")
	submenu.mode = "single"
	if autoTheme {
		submenu.mode = "automatic"
	}
	submenu.lightTheme = automaticLight
	submenu.darkTheme = automaticDark
	preferred := fixedTheme
	hasPreferred := hasFixedTheme
	if !hasPreferred && autoTheme {
		preferred = submenu.activeAutomaticTheme()
		hasPreferred = true
	}
	// Upstream (pi v1.5.2 settings-selector.ts ThemeSubmenu) falls back to the
	// system theme when the configured theme is not available.
	submenu.singleTheme = preferredTheme(availableThemes, preferred, hasPreferred, SystemThemeName)

	if submenu.mode == "automatic" {
		submenu.showAutomaticMenu()
	} else {
		submenu.showSingleMenu()
	}
	return submenu
}

// HandleInput processes input.
func (c *ThemeSubmenu) HandleInput(data string) {
	if c.inputComponent != nil {
		type inputHandler interface{ HandleInput(string) }
		if handler, ok := c.inputComponent.(inputHandler); ok {
			handler.HandleInput(data)
		}
	}
}

func (c *ThemeSubmenu) setContent(renderComponent tui.Component, inputComponent tui.Component) {
	c.Container.Clear()
	c.AddChild(renderComponent)
	c.inputComponent = inputComponent
}

func (c *ThemeSubmenu) showSingleMenu() {
	c.mode = "single"
	menu := NewSelectSubmenu(
		"Theme",
		"Select a theme, or choose automatic to follow terminal appearance.",
		singleModeThemeItems(c.availableThemes, c.singleTheme),
		c.singleTheme,
		func(value string) {
			if value == automaticThemeValue {
				c.mode = "automatic"
				c.themePreview(c.themeSetting())
				c.showAutomaticMenu()
				return
			}
			c.singleTheme = value
			c.apply(value)
		},
		func() { c.cancel() },
		func(value string) {
			if value == automaticThemeValue {
				c.themePreview(c.automaticThemeSetting())
				return
			}
			c.themePreview(value)
		},
		SelectSubmenuOptions{},
	)
	c.setContent(menu, menu)
}

func (c *ThemeSubmenu) showAutomaticMenu() {
	c.mode = "automatic"
	theme := ActiveTheme()
	content := &tui.Container{}
	content.AddChild(tui.NewText(theme.Bold(theme.Fg("accent", "Automatic Theme")), 0, 0, nil))
	content.AddChild(tui.NewSpacer(1))
	content.AddChild(tui.NewText(theme.Fg("muted", "Choose themes for terminal light and dark appearance."), 0, 0, nil))
	content.AddChild(tui.NewText(theme.Fg("muted", "Light/dark detection requires terminal support."), 0, 0, nil))
	content.AddChild(tui.NewSpacer(1))

	items := []tui.SettingItem{
		{
			ID:           "light-theme",
			Label:        "Light theme",
			Description:  "Theme to use in automatic mode when the terminal is light",
			CurrentValue: c.lightTheme,
			Submenu: func(currentValue string, done func(tui.SubmenuResult)) tui.Component {
				return c.createThemeSelect(
					"Light Theme",
					"Select the theme to use for light terminal appearance",
					currentValue,
					done,
					func(value string) {
						c.lightTheme = value
						c.themePreview(c.themeSetting())
						done(tui.SubmenuResult{SelectedValue: value, HasSelectedValue: true})
					},
				)
			},
		},
		{
			ID:           "dark-theme",
			Label:        "Dark theme",
			Description:  "Theme to use in automatic mode when the terminal is dark",
			CurrentValue: c.darkTheme,
			Submenu: func(currentValue string, done func(tui.SubmenuResult)) tui.Component {
				return c.createThemeSelect(
					"Dark Theme",
					"Select the theme to use for dark terminal appearance",
					currentValue,
					done,
					func(value string) {
						c.darkTheme = value
						c.themePreview(c.themeSetting())
						done(tui.SubmenuResult{SelectedValue: value, HasSelectedValue: true})
					},
				)
			},
		},
		{
			ID:           "apply",
			Label:        "Apply",
			Description:  "Save and go back",
			CurrentValue: "save and go back",
			Values:       []string{"save and go back"},
		},
		{
			ID:           "single-mode",
			Label:        "Change mode",
			Description:  "Switch to one theme for light and dark",
			CurrentValue: "switch to single theme",
			Values:       []string{"switch to single theme"},
		},
	}

	settingsList := tui.NewSettingsList(items, min(len(items), 10), GetSettingsListTheme(),
		func(id string, newValue string) {
			switch id {
			case "single-mode":
				c.mode = "single"
				c.singleTheme = c.activeAutomaticTheme()
				c.themePreview(c.singleTheme)
				c.showSingleMenu()
			case "apply":
				c.apply(c.automaticThemeSetting())
			}
		},
		func() { c.cancel() },
		tui.SettingsListOptions{})
	content.AddChild(settingsList)
	c.setContent(content, settingsList)
}

func (c *ThemeSubmenu) createThemeSelect(title string, description string, currentValue string, done func(tui.SubmenuResult), onSelect func(string)) *SelectSubmenu {
	return NewSelectSubmenu(
		title,
		description,
		themeItems(c.availableThemes, currentValue),
		currentValue,
		onSelect,
		func() {
			c.themePreview(c.themeSetting())
			done(tui.SubmenuResult{})
		},
		func(value string) { c.themePreview(value) },
		SelectSubmenuOptions{},
	)
}

func (c *ThemeSubmenu) themePreview(value string) {
	if c.callbacks != nil && c.callbacks.OnThemePreview != nil {
		c.callbacks.OnThemePreview(value)
	}
}

func (c *ThemeSubmenu) themeSetting() string {
	if c.mode == "automatic" {
		return c.automaticThemeSetting()
	}
	return c.singleTheme
}

func (c *ThemeSubmenu) activeAutomaticTheme() string {
	if c.terminalTheme == TerminalThemeLight {
		return c.lightTheme
	}
	return c.darkTheme
}

func (c *ThemeSubmenu) automaticThemeSetting() string {
	return c.lightTheme + "/" + c.darkTheme
}

func (c *ThemeSubmenu) apply(themeSetting string) {
	c.onDone(tui.SubmenuResult{SelectedValue: themeSetting, HasSelectedValue: true})
}

func (c *ThemeSubmenu) cancel() {
	c.themePreview(c.originalThemeSetting)
	c.onDone(tui.SubmenuResult{})
}

// Mode returns the submenu mode (test helper).
func (c *ThemeSubmenu) Mode() string { return c.mode }

// SettingsSelectorComponent is the main settings selector.
type SettingsSelectorComponent struct {
	*tui.Container

	settingsList *tui.SettingsList
}

// NewSettingsSelectorComponent creates the selector.
func NewSettingsSelectorComponent(config SettingsConfig, callbacks SettingsCallbacks) *SettingsSelectorComponent {
	followUpKey := KeyDisplayText("app.message.followUp")
	cycleThinkingKey := KeyDisplayText("app.thinking.cycle")
	currentWarnings := config.Warnings
	currentNotices := config.Notices
	currentModelThinkingLevels := map[string]string{}
	maps.Copy(currentModelThinkingLevels, config.ModelThinkingLevels)
	defaultModelByValue := map[string]*ai.Model{}
	for _, model := range config.AvailableDefaultModels {
		defaultModelByValue[modelSettingKey(model)] = model
	}
	currentDefaultModelKey := ""
	if _, ok := defaultModelByValue[config.DefaultModel]; ok {
		currentDefaultModelKey = config.DefaultModel
	}
	currentModelKey := ""
	if config.CurrentModel != nil {
		currentModelKey = modelSettingKey(config.CurrentModel)
	}

	idleTimeoutLabels := make([]string, 0, len(coding.HTTPIdleTimeoutChoices))
	for _, choice := range coding.HTTPIdleTimeoutChoices {
		idleTimeoutLabels = append(idleTimeoutLabels, choice.Label)
	}
	cacheWarmingValues := append([]string{}, coding.CacheWarmingModes...)

	items := []tui.SettingItem{
		{
			ID:           "autocompact",
			Label:        "Auto-compact",
			Description:  "Automatically compact context when it gets too large",
			CurrentValue: boolStr(config.AutoCompact),
			Values:       []string{"true", "false"},
		},
		{
			ID:           "steering-mode",
			Label:        "Steering mode",
			Description:  "Enter while streaming queues steering messages. 'one-at-a-time': deliver one, wait for response. 'all': deliver all at once.",
			CurrentValue: config.SteeringMode,
			Values:       []string{"one-at-a-time", "all"},
		},
		{
			ID:           "follow-up-mode",
			Label:        "Follow-up mode",
			Description:  followUpKey + " queues follow-up messages until agent stops. 'one-at-a-time': deliver one, wait for response. 'all': deliver all at once.",
			CurrentValue: config.FollowUpMode,
			Values:       []string{"one-at-a-time", "all"},
		},
		{
			ID:           "transport",
			Label:        "Transport",
			Description:  "Preferred transport for providers that support multiple transports",
			CurrentValue: config.Transport,
			Values:       []string{"sse", "websocket", "websocket-cached", "auto"},
		},
		{
			ID:           "http-idle-timeout",
			Label:        "HTTP idle timeout",
			Description:  "Maximum idle gap while waiting for HTTP headers or body chunks. Disable for local models that pause longer than five minutes.",
			CurrentValue: coding.FormatHTTPIdleTimeoutMS(config.HTTPIdleTimeoutMs),
			Values:       idleTimeoutLabels,
		},
		{
			ID:           "cache-warming-mode",
			Label:        "Cache warming",
			Description:  "off; streaming while the agent runs; idle also between runs while continuation stays profitable",
			CurrentValue: config.CacheWarmingMode,
			Values:       cacheWarmingValues,
		},
		{
			ID:           "hide-thinking",
			Label:        "Hide thinking",
			Description:  "Hide thinking blocks in assistant responses",
			CurrentValue: boolStr(config.HideThinkingBlock),
			Values:       []string{"true", "false"},
		},
		{
			ID:           "mermaid-rendering",
			Label:        "Mermaid diagrams",
			Description:  "Render Mermaid code blocks as Unicode diagrams",
			CurrentValue: config.MermaidRenderingMode,
			Values:       []string{"off", "final", "streaming"},
		},
		{
			ID:           "show-link-urls",
			Label:        "Show link URLs",
			Description:  "Print link targets after link text, also when the terminal makes links clickable",
			CurrentValue: boolStr(config.ShowLinkUrls),
			Values:       []string{"true", "false"},
		},
		{
			ID:           "collapse-changelog",
			Label:        "Collapse changelog",
			Description:  "Show condensed changelog after updates",
			CurrentValue: boolStr(config.CollapseChangelog),
			Values:       []string{"true", "false"},
		},
		{
			ID:           "quiet-startup",
			Label:        "Quiet startup",
			Description:  "Disable verbose printing at startup (header: keep only the startup header)",
			CurrentValue: coding.QuietStartupValueString(config.QuietStartup),
			Values:       []string{"true", "header", "false"},
		},
		{
			ID:    "default-project-trust",
			Label: "Default project trust",
			// Upstream says "no extension or saved trust decision": extension
			// mechanics are out of scope (D41), so only a saved decision (or the
			// --approve flag) can decide trust here.
			Description:  "Fallback behavior when no saved trust decision decides project trust",
			CurrentValue: defaultProjectTrustLabel(config.DefaultProjectTrust),
			Values:       trustLabels(),
		},
		{
			ID:           "double-escape-action",
			Label:        "Double-escape action",
			Description:  "Action when pressing Escape twice with empty editor",
			CurrentValue: config.DoubleEscapeAction,
			Values:       []string{"tree", "fork", "none"},
		},
		{
			ID:           "tree-filter-mode",
			Label:        "Tree filter mode",
			Description:  "Default filter when opening /tree",
			CurrentValue: config.TreeFilterMode,
			Values:       []string{"default", "no-tools", "user-only", "labeled-only", "all"},
		},
		{
			ID:           "warnings",
			Label:        "Warnings",
			Description:  "Enable or disable individual warnings",
			CurrentValue: "configure",
			Submenu: func(currentValue string, done func(tui.SubmenuResult)) tui.Component {
				values := map[string]bool{"anthropicExtraUsage": currentWarnings.AnthropicExtraUsage == nil || *currentWarnings.AnthropicExtraUsage}
				return newToggleSettingsSubmenu(warningToggles, values, func(key string, value bool) {
					if key != "anthropicExtraUsage" {
						return
					}
					currentWarnings = WarningSettings{AnthropicExtraUsage: &value}
					if callbacks.OnWarningsChange != nil {
						callbacks.OnWarningsChange(currentWarnings)
					}
				}, func() { done(tui.SubmenuResult{}) })
			},
		},
		{
			ID:           "notices",
			Label:        "Notices",
			Description:  "Notices about cache misses, cache warming, compaction costs and dropped reasoning",
			CurrentValue: "configure",
			Submenu: func(currentValue string, done func(tui.SubmenuResult)) tui.Component {
				values := map[string]bool{
					"cacheMisses": currentNotices.CacheMisses, "cacheWarming": currentNotices.CacheWarming,
					"compactionCosts": currentNotices.CompactionCosts, "reasoningDrops": currentNotices.ReasoningDrops,
				}
				return newToggleSettingsSubmenu(noticeToggles, values, func(key string, shown bool) {
					switch key {
					case "cacheMisses":
						currentNotices.CacheMisses = shown
					case "cacheWarming":
						currentNotices.CacheWarming = shown
					case "compactionCosts":
						currentNotices.CompactionCosts = shown
					case "reasoningDrops":
						currentNotices.ReasoningDrops = shown
					}
					if callbacks.OnNoticeChange != nil {
						callbacks.OnNoticeChange(key, shown)
					}
				}, func() { done(tui.SubmenuResult{}) })
			},
		},
		{
			ID:           "model-thinking",
			Label:        "Default thinking level per model",
			Description:  "Override the default thinking level for specific models. " + cycleThinkingKey + " cycles in-session.",
			CurrentValue: modelThinkingOverridesSummary(currentModelThinkingLevels),
			Submenu: func(currentValue string, done func(tui.SubmenuResult)) tui.Component {
				steps := []SteppedSubmenuStep{
					{
						Key:         "model",
						Title:       func(map[string]string) string { return "Per-Model Thinking Level" },
						Description: func(map[string]string) string { return "Select a model to configure" },
						Options: func(map[string]string) []tui.SelectItem {
							sorted := append([]*ai.Model{}, config.AvailableDefaultModels...)
							sortModelsForPicker(sorted, currentModelKey, currentDefaultModelKey)
							items := make([]tui.SelectItem, 0, len(sorted))
							for _, model := range sorted {
								key := modelSettingKey(model)
								item := tui.SelectItem{Value: key, Label: modelItemLabel(model)}
								if level, ok := currentModelThinkingLevels[key]; ok {
									item.Description = level
								}
								items = append(items, item)
							}
							if len(items) == 0 {
								items = append(items, tui.SelectItem{
									Value:       "__none__",
									Label:       "No models available",
									Description: "Log in to a provider or configure an API key first",
								})
							}
							return items
						},
						Preselect: func(map[string]string) (string, bool) {
							if currentModelKey != "" {
								return currentModelKey, true
							}
							if currentDefaultModelKey != "" {
								return currentDefaultModelKey, true
							}
							return "", false
						},
						Searchable: true,
						Layout:     &modelPickerLayout,
						HasLayout:  true,
					},
					{
						Key: "level",
						Title: func(ctx map[string]string) string {
							if model, ok := defaultModelByValue[ctx["model"]]; ok {
								return "Thinking Level for " + modelDisplayLabel(model)
							}
							return "Thinking Level for " + ctx["model"]
						},
						Description: func(map[string]string) string { return "Select default thinking level for this model" },
						Options: func(ctx map[string]string) []tui.SelectItem {
							model, ok := defaultModelByValue[ctx["model"]]
							if !ok {
								return nil
							}
							var levels []string
							if model.Reasoning {
								levels = ai.GetSupportedThinkingLevels(model)
							} else {
								levels = []string{"off"}
							}
							activeLevel, hasOverride := currentModelThinkingLevels[ctx["model"]]
							items := make([]tui.SelectItem, 0, len(levels)+1)
							for _, level := range levels {
								prefix := "  "
								if level == activeLevel {
									prefix = "✓ "
								}
								items = append(items, tui.SelectItem{
									Value:       level,
									Label:       prefix + level,
									Description: thinkingDescriptions[level],
								})
							}
							if hasOverride {
								items = append(items, tui.SelectItem{
									Value:       clearOverrideValue,
									Label:       "  (clear override)",
									Description: "Revert to global default (" + config.ThinkingLevel + ")",
								})
							}
							return items
						},
						Preselect: func(ctx map[string]string) (string, bool) {
							level, ok := currentModelThinkingLevels[ctx["model"]]
							return level, ok
						},
					},
				}

				return NewSteppedSubmenu(steps, func(selections map[string]string) {
					model, ok := defaultModelByValue[selections["model"]]
					if !ok {
						return
					}
					if selections["level"] == clearOverrideValue {
						if callbacks.OnModelThinkingLevelRemove != nil {
							callbacks.OnModelThinkingLevelRemove(model.Provider, model.ID)
						}
						delete(currentModelThinkingLevels, selections["model"])
						return
					}
					if callbacks.OnModelThinkingLevelChange != nil {
						callbacks.OnModelThinkingLevelChange(model.Provider, model.ID, selections["level"])
					}
					currentModelThinkingLevels[selections["model"]] = selections["level"]
				}, func() {
					done(tui.SubmenuResult{SelectedValue: modelThinkingOverridesSummary(currentModelThinkingLevels), HasSelectedValue: true})
				}, SteppedSubmenuOptions{Loop: true})
			},
		},
		{
			ID:           "tui-mode",
			Label:        "TUI mode",
			Description:  "Interface layout; regular mode uses the terminal's normal scrollback",
			CurrentValue: config.TuiMode,
			Values:       []string{"regular", "fullscreen"},
		},
		{
			ID:           "fullscreen-exit-output",
			Label:        "Fullscreen exit output",
			Description:  "Print the transcript or only a session resume hint when exiting fullscreen mode",
			CurrentValue: config.FullscreenExitOutput,
			Values:       []string{"transcript", "resume-hint"},
		},
		{
			ID:           "fullscreen-scrollbar",
			Label:        "Fullscreen scrollbar",
			Description:  "Scrollbar behavior in fullscreen mode; has no effect in regular mode",
			CurrentValue: config.FullscreenScrollbar,
			Values:       []string{"auto", "always", "hidden"},
		},
		{
			ID:           "fullscreen-copy-on-select",
			Label:        "Fullscreen copy on select",
			Description:  "Automatically copy selected text in fullscreen mode; disable to copy selections with " + KeyDisplayText("app.message.copy"),
			CurrentValue: boolStr(config.FullscreenCopyOnSelect),
			Values:       []string{"true", "false"},
		},
		{
			ID:           "fullscreen-wheel-scroll-lines",
			Label:        "Fullscreen wheel scrolling",
			Description:  "Lines per mouse-wheel event in fullscreen mode; 'auto' speeds up fast wheel spins where the terminal does not",
			CurrentValue: wheelScrollLinesValue(config.FullscreenWheelScrollLines),
			Values:       wheelScrollLinesChoices(config.FullscreenWheelScrollLines),
		},
		{
			ID:           "theme",
			Label:        "Theme",
			Description:  "Color theme for the interface",
			CurrentValue: config.CurrentTheme,
			Submenu: func(currentValue string, done func(tui.SubmenuResult)) tui.Component {
				return NewThemeSubmenu(currentValue, config.TerminalTheme, config.AvailableThemes, &callbacks, done)
			},
		},
	}

	// Image toggles depend on terminal capabilities; images are inert in the
	// Go port, so they are omitted.
	insertAfter := func(id string, item tui.SettingItem) {
		for index, existing := range items {
			if existing.ID == id {
				items = append(items[:index+1], append([]tui.SettingItem{item}, items[index+1:]...)...)
				return
			}
		}
	}

	autoResizeAnchor := "autocompact"
	// The show/image-width rows only exist when the terminal can render inline
	// images (upstream getCapabilities().images).
	if tui.GetTerminalCapabilities().Images != "" {
		insertAfter("autocompact", tui.SettingItem{
			ID:           "show-images",
			Label:        "Show images",
			Description:  "Render images inline in terminal",
			CurrentValue: boolStr(config.ShowImages),
			Values:       []string{"true", "false"},
		})
		insertAfter("show-images", tui.SettingItem{
			ID:           "image-width-cells",
			Label:        "Image width",
			Description:  "Preferred inline image width in terminal cells",
			CurrentValue: strconv.Itoa(config.ImageWidthCells),
			Values:       []string{"60", "80", "120"},
		})
		autoResizeAnchor = "image-width-cells"
	}
	insertAfter(autoResizeAnchor, tui.SettingItem{
		ID:           "auto-resize-images",
		Label:        "Auto-resize images",
		Description:  "Resize large images to 2000x2000 max for better model compatibility",
		CurrentValue: boolStr(config.AutoResizeImages),
		Values:       []string{"true", "false"},
	})
	insertAfter("auto-resize-images", tui.SettingItem{
		ID:           "block-images",
		Label:        "Block images",
		Description:  "Prevent images from being sent to LLM providers",
		CurrentValue: boolStr(config.BlockImages),
		Values:       []string{"true", "false"},
	})
	insertAfter("block-images", tui.SettingItem{
		ID:           "skill-commands",
		Label:        "Skill commands",
		Description:  "Register skills as /skill:name commands",
		CurrentValue: boolStr(config.EnableSkillCommands),
		Values:       []string{"true", "false"},
	})
	insertAfter("skill-commands", tui.SettingItem{
		ID:           "show-hardware-cursor",
		Label:        "Show hardware cursor",
		Description:  "Use the terminal cursor instead of Pi's drawn cursor",
		CurrentValue: boolStr(config.ShowHardwareCursor),
		Values:       []string{"true", "false"},
	})
	insertAfter("show-hardware-cursor", tui.SettingItem{
		ID:           "editor-padding",
		Label:        "Editor padding",
		Description:  "Horizontal padding for input editor (0-3)",
		CurrentValue: strconv.Itoa(config.EditorPaddingX),
		Values:       []string{"0", "1", "2", "3"},
	})
	insertAfter("editor-padding", tui.SettingItem{
		ID:           "output-padding",
		Label:        "Output padding",
		Description:  "Horizontal padding for messages, tool output, and command output",
		CurrentValue: strconv.Itoa(config.OutputPad),
		Values:       []string{"0", "1"},
	})
	insertAfter("output-padding", tui.SettingItem{
		ID:           "autocomplete-max-visible",
		Label:        "Autocomplete max items",
		Description:  "Max visible items in autocomplete dropdown (3-20)",
		CurrentValue: strconv.Itoa(config.AutocompleteMaxVisible),
		Values:       []string{"3", "5", "7", "10", "15", "20"},
	})
	insertAfter("autocomplete-max-visible", tui.SettingItem{
		ID:           "clear-on-shrink",
		Label:        "Clear on shrink",
		Description:  "Clear empty rows when content shrinks (may cause flicker)",
		CurrentValue: boolStr(config.ClearOnShrink),
		Values:       []string{"true", "false"},
	})
	insertAfter("clear-on-shrink", tui.SettingItem{
		ID:           "terminal-progress",
		Label:        "Terminal progress",
		Description:  "Show OSC 9;4 progress indicators in the terminal tab bar",
		CurrentValue: boolStr(config.ShowTerminalProgress),
		Values:       []string{"true", "false"},
	})

	component := &SettingsSelectorComponent{Container: &tui.Container{}}
	component.AddChild(NewDynamicBorder(nil))
	component.settingsList = tui.NewSettingsList(items, 10, GetSettingsListTheme(),
		func(id string, newValue string) { applySettingChange(id, newValue, callbacks) },
		callbacks.OnCancel, tui.SettingsListOptions{EnableSearch: true})
	component.AddChild(component.settingsList)
	component.AddChild(NewDynamicBorder(nil))
	return component
}

// GetSettingsList returns the underlying list.
func (c *SettingsSelectorComponent) GetSettingsList() *tui.SettingsList { return c.settingsList }

func trustLabels() []string {
	labels := make([]string, 0, len(defaultProjectTrustLabels))
	for _, entry := range defaultProjectTrustLabels {
		labels = append(labels, entry.Label)
	}
	return labels
}

func sortModelsForPicker(models []*ai.Model, currentModelKey string, currentDefaultModelKey string) {
	rank := func(model *ai.Model) int {
		key := modelSettingKey(model)
		switch key {
		case currentModelKey:
			return 0
		case currentDefaultModelKey:
			return 1
		}
		return 2
	}
	// Upstream's comparator puts the current, then the default model first and
	// orders the rest by a.provider.localeCompare(b.provider) (D257: root
	// collation); Array.prototype.sort is stable.
	sort.SliceStable(models, func(i, j int) bool {
		if leftRank, rightRank := rank(models[i]), rank(models[j]); leftRank != rightRank {
			return leftRank < rightRank
		}
		return coding.CompareRootCollation(models[i].Provider, models[j].Provider) < 0
	})
}

func applySettingChange(id string, newValue string, callbacks SettingsCallbacks) {
	boolValue := newValue == "true"
	call := func(fn func(bool)) {
		if fn != nil {
			fn(boolValue)
		}
	}
	intValue, _ := strconv.Atoi(newValue)
	switch id {
	case "autocompact":
		call(callbacks.OnAutoCompactChange)
	case "show-images":
		call(callbacks.OnShowImagesChange)
	case "image-width-cells":
		if callbacks.OnImageWidthCellsChange != nil {
			callbacks.OnImageWidthCellsChange(intValue)
		}
	case "auto-resize-images":
		call(callbacks.OnAutoResizeImagesChange)
	case "block-images":
		call(callbacks.OnBlockImagesChange)
	case "skill-commands":
		call(callbacks.OnEnableSkillCommandsChange)
	case "steering-mode":
		if callbacks.OnSteeringModeChange != nil {
			callbacks.OnSteeringModeChange(newValue)
		}
	case "follow-up-mode":
		if callbacks.OnFollowUpModeChange != nil {
			callbacks.OnFollowUpModeChange(newValue)
		}
	case "transport":
		if callbacks.OnTransportChange != nil {
			callbacks.OnTransportChange(newValue)
		}
	case "http-idle-timeout":
		if callbacks.OnHTTPIdleTimeoutMsChange != nil {
			for _, choice := range coding.HTTPIdleTimeoutChoices {
				if choice.Label == newValue {
					callbacks.OnHTTPIdleTimeoutMsChange(choice.TimeoutMS)
					break
				}
			}
		}
	case "cache-warming-mode":
		if callbacks.OnCacheWarmingModeChange != nil {
			callbacks.OnCacheWarmingModeChange(newValue)
		}
	case "hide-thinking":
		call(callbacks.OnHideThinkingBlockChange)
	case "mermaid-rendering":
		if callbacks.OnMermaidRenderingModeChange != nil {
			callbacks.OnMermaidRenderingModeChange(newValue)
		}
	case "show-link-urls":
		call(callbacks.OnShowLinkUrlsChange)
	case "collapse-changelog":
		call(callbacks.OnCollapseChangelogChange)
	case "quiet-startup":
		if callbacks.OnQuietStartupChange != nil {
			callbacks.OnQuietStartupChange(coding.QuietStartupFromString(newValue))
		}
	case "default-project-trust":
		if value, ok := defaultProjectTrustByLabel(newValue); ok && callbacks.OnDefaultProjectTrustChange != nil {
			callbacks.OnDefaultProjectTrustChange(value)
		}
	case "double-escape-action":
		if callbacks.OnDoubleEscapeActionChange != nil {
			callbacks.OnDoubleEscapeActionChange(newValue)
		}
	case "tree-filter-mode":
		if callbacks.OnTreeFilterModeChange != nil {
			callbacks.OnTreeFilterModeChange(newValue)
		}
	case "show-hardware-cursor":
		call(callbacks.OnShowHardwareCursorChange)
	case "editor-padding":
		if callbacks.OnEditorPaddingXChange != nil {
			callbacks.OnEditorPaddingXChange(intValue)
		}
	case "output-padding":
		if callbacks.OnOutputPadChange != nil {
			outputPad := 1
			if newValue == "0" {
				outputPad = 0
			}
			callbacks.OnOutputPadChange(outputPad)
		}
	case "autocomplete-max-visible":
		if callbacks.OnAutocompleteMaxVisibleChange != nil {
			callbacks.OnAutocompleteMaxVisibleChange(intValue)
		}
	case "clear-on-shrink":
		call(callbacks.OnClearOnShrinkChange)
	case "terminal-progress":
		call(callbacks.OnShowTerminalProgressChange)
	case "tui-mode":
		if callbacks.OnTuiModeChange != nil {
			callbacks.OnTuiModeChange(newValue)
		}
	case "fullscreen-exit-output":
		if callbacks.OnFullscreenExitOutputChange != nil {
			callbacks.OnFullscreenExitOutputChange(newValue)
		}
	case "fullscreen-scrollbar":
		if callbacks.OnFullscreenScrollbarChange != nil {
			callbacks.OnFullscreenScrollbarChange(newValue)
		}
	case "fullscreen-copy-on-select":
		call(callbacks.OnFullscreenCopyOnSelectChange)
	case "fullscreen-wheel-scroll-lines":
		if callbacks.OnFullscreenWheelScrollLinesChange != nil {
			lines := tui.AutoWheelScrollLines()
			if parsed, err := strconv.Atoi(newValue); err == nil {
				lines = tui.FixedWheelScrollLines(parsed)
			}
			callbacks.OnFullscreenWheelScrollLinesChange(lines)
		}
	case "theme":
		if callbacks.OnThemeChange != nil {
			callbacks.OnThemeChange(newValue)
		}
	}
}

// wheelScrollLinesValue renders the current setting for the list.
func wheelScrollLinesValue(lines tui.WheelScrollLines) string {
	if lines.Auto {
		return "auto"
	}
	return strconv.Itoa(lines.Lines)
}

// wheelScrollLinesChoices is upstream's value list: "auto" plus the presets and
// the current value, sorted.
func wheelScrollLinesChoices(current tui.WheelScrollLines) []string {
	set := map[int]bool{1: true, 2: true, 3: true, 5: true, 10: true}
	if !current.Auto {
		set[current.Lines] = true
	}
	numbers := slices.Sorted(maps.Keys(set))
	choices := []string{"auto"}
	for _, value := range numbers {
		choices = append(choices, strconv.Itoa(value))
	}
	return choices
}

// FeatureToggle is one pier-only feature and its current state. A row is either a
// boolean toggle (Enabled, cycled between true and false) or, when Values is set,
// a choice row that cycles through them, such as a duration.
type FeatureToggle struct {
	// ID is the settings row id, also the key the change callback receives.
	ID          string
	Label       string
	Description string
	Enabled     bool
	// Values, when set, make this a choice row instead of a boolean: the row
	// cycles through them and CurrentValue names the selected one.
	Values       []string
	CurrentValue string
}

// featureToggleSelected is the value a row currently shows.
func featureToggleSelected(toggle FeatureToggle) string {
	if len(toggle.Values) > 0 {
		return toggle.CurrentValue
	}
	return boolStr(toggle.Enabled)
}

// ToolToggle is one registered tool and whether it is active.
type ToolToggle struct {
	Name    string
	Label   string
	Enabled bool
}

// ToolSettingsSelector is the /tools selector (D496): every registered tool with
// its active state, so the agent's tool set can be narrowed without editing
// defaultTools and without a restart.
type ToolSettingsSelector struct {
	*tui.Container

	settingsList *tui.SettingsList
	tools        []ToolToggle
	onChange     func(name string, enabled bool)
}

// NewToolSettingsSelector builds the selector from the session's tools.
func NewToolSettingsSelector(tools []ToolToggle, onChange func(string, bool), onCancel func()) *ToolSettingsSelector {
	copied := append([]ToolToggle{}, tools...)
	items := make([]tui.SettingItem, 0, len(copied))
	for _, tool := range copied {
		items = append(items, tui.SettingItem{
			ID:           tool.Name,
			Label:        tool.Label,
			Description:  "Active in the agent's tool set. A disabled tool stays registered, so it can be enabled again here.",
			CurrentValue: boolStr(tool.Enabled),
			Values:       []string{"true", "false"},
		})
	}
	selector := &ToolSettingsSelector{
		Container: &tui.Container{}, tools: copied, onChange: onChange,
	}
	selector.settingsList = tui.NewSettingsList(items, max(1, min(len(items), 12)), GetSettingsListTheme(),
		func(name string, newValue string) {
			enabled := newValue == "true"
			for index := range selector.tools {
				if selector.tools[index].Name != name {
					continue
				}
				selector.tools[index].Enabled = enabled
				selector.settingsList.UpdateValue(name, newValue)
				if selector.onChange != nil {
					selector.onChange(name, enabled)
				}
				return
			}
		}, onCancel, tui.SettingsListOptions{EnableSearch: true})
	selector.AddChild(NewDynamicBorder(nil))
	selector.AddChild(selector.settingsList)
	selector.AddChild(NewDynamicBorder(nil))
	return selector
}

// GetSettingsList exposes the list (focus, selection, mouse).
func (s *ToolSettingsSelector) GetSettingsList() *tui.SettingsList { return s.settingsList }

// HandleInput forwards input to the list.
func (s *ToolSettingsSelector) HandleInput(data string) { s.settingsList.HandleInput(data) }

// FeatureSelectorOptions configure the /features selector.
type FeatureSelectorOptions struct {
	// Toggles are the pier-only feature rows.
	Toggles []FeatureToggle
	// OnFeatureChange applies a feature row: "true"/"false" for a boolean toggle,
	// or the chosen value for a choice row.
	OnFeatureChange func(id string, value string)
	// OnCancel closes the selector.
	OnCancel func()
}

// FeatureSettingsSelector is the /features selector: the pier-only feature
// toggles, kept out of /settings so that list stays the reference's (D496). The
// agent's tools have their own selector (/tools).
type FeatureSettingsSelector struct {
	*tui.Container

	features *tui.SettingsList
	toggles  []FeatureToggle
}

// NewFeatureSettingsSelector builds the selector.
func NewFeatureSettingsSelector(options FeatureSelectorOptions) *FeatureSettingsSelector {
	selector := &FeatureSettingsSelector{
		Container: &tui.Container{}, toggles: append([]FeatureToggle{}, options.Toggles...),
	}
	items := make([]tui.SettingItem, 0, len(selector.toggles))
	for _, toggle := range selector.toggles {
		values := toggle.Values
		if len(values) == 0 {
			values = []string{"true", "false"}
		}
		items = append(items, tui.SettingItem{
			ID:           toggle.ID,
			Label:        toggle.Label,
			Description:  toggle.Description,
			CurrentValue: featureToggleSelected(toggle),
			Values:       values,
		})
	}
	selector.features = tui.NewSettingsList(items, max(1, min(len(items), 10)), GetSettingsListTheme(),
		func(id string, newValue string) {
			for index := range selector.toggles {
				if selector.toggles[index].ID != id {
					continue
				}
				// A choice row records its value; a boolean row records enabled.
				if len(selector.toggles[index].Values) > 0 {
					selector.toggles[index].CurrentValue = newValue
				} else {
					selector.toggles[index].Enabled = newValue == "true"
				}
				selector.features.UpdateValue(id, newValue)
				if options.OnFeatureChange != nil {
					options.OnFeatureChange(id, newValue)
				}
				return
			}
		}, options.OnCancel, tui.SettingsListOptions{EnableSearch: true})
	selector.AddChild(NewDynamicBorder(nil))
	selector.AddChild(selector.features)
	selector.AddChild(NewDynamicBorder(nil))
	return selector
}

// GetSettingsList exposes the list (focus, selection, mouse).
func (s *FeatureSettingsSelector) GetSettingsList() *tui.SettingsList { return s.features }

// HandleInput forwards input to the list.
func (s *FeatureSettingsSelector) HandleInput(data string) { s.features.HandleInput(data) }
