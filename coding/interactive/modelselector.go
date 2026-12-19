package interactive

import (
	"context"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// Port of src/modes/interactive/components/model-selector.ts and
// scoped-models-selector.ts.

// ModelSelectorRuntime is the model runtime surface the selector needs
// (upstream passes the concrete ModelRuntime; the interface keeps the
// component testable: D90).
type ModelSelectorRuntime interface {
	GetAvailableSnapshot() []*ai.Model
	GetModel(providerID string, modelID string) *ai.Model
	GetError() string
	Refresh(ctx context.Context, options *coding.ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error)
}

// ScopedModelItem is a scoped model with an optional thinking level.
type ScopedModelItem struct {
	Model         *ai.Model
	ThinkingLevel string
}

// DefaultModelReference identifies the default model.
type DefaultModelReference struct {
	Provider string
	ID       string
}

type modelItem struct {
	provider string
	id       string
	model    *ai.Model
}

type modelScopeKind string

const modelSelectorMaxVisible = 10

const (
	modelScopeAll    modelScopeKind = "all"
	modelScopeScoped modelScopeKind = "scoped"
)

// ModelSelectorComponent renders the model selector with search.
type ModelSelectorComponent struct {
	*tui.Container

	// Rendering, input handling and the applied refresh result all run on the
	// owner loop: the background refresh is a pure producer that hands its
	// result over through Post (D143).

	searchInput *tui.Input
	focused     bool

	listContainer  *tui.Container
	allModels      []modelItem
	scopedItems    []modelItem
	activeModels   []modelItem
	filteredModels []modelItem
	selectedIndex  int

	currentModel      *ai.Model
	runtime           ModelSelectorRuntime
	onSelect          func(model *ai.Model)
	onSelectAsDefault func(model *ai.Model)
	onCancel          func()
	host              tui.RenderRequester
	// Post marshals a background result onto the UI loop. Nil runs inline
	// (tests / no loop). The refresh worker must not mutate selector state.
	Post func(fn func())

	errorMessage         string
	refreshStatusMessage string
	refreshStatusSuccess bool

	scopedModels  []ScopedModelItem
	defaultModel  *DefaultModelReference
	scope         modelScopeKind
	scopeText     *tui.Text
	scopeHintText *tui.Text

	closed bool
	cancel context.CancelFunc
}

// NewModelSelectorComponent creates the selector.
func NewModelSelectorComponent(host tui.RenderRequester, post func(fn func()), currentModel *ai.Model, runtime ModelSelectorRuntime, scopedModels []ScopedModelItem, onSelect func(*ai.Model), onCancel func(), initialSearchInput string, onSelectAsDefault func(*ai.Model), defaultModel *DefaultModelReference) *ModelSelectorComponent {
	component := &ModelSelectorComponent{
		Container:            &tui.Container{},
		host:                 host,
		Post:                 post,
		currentModel:         currentModel,
		runtime:              runtime,
		scopedModels:         scopedModels,
		onSelect:             onSelect,
		onCancel:             onCancel,
		onSelectAsDefault:    onSelectAsDefault,
		defaultModel:         defaultModel,
		scope:                modelScopeAll,
		refreshStatusMessage: "Refreshing model catalogs…",
	}
	if len(scopedModels) > 0 {
		component.scope = modelScopeScoped
	}

	component.AddChild(NewDynamicBorder(nil))
	component.AddChild(tui.NewSpacer(1))

	if len(scopedModels) > 0 {
		component.scopeText = tui.NewText(component.getScopeText(), 0, 0, nil)
		component.AddChild(component.scopeText)
		component.scopeHintText = tui.NewText(component.getScopeHintText(), 0, 0, nil)
		component.AddChild(component.scopeHintText)
	} else {
		component.AddChild(tui.NewText(ActiveTheme().Fg("warning",
			"Only showing models from configured providers. Use /login to add providers."), 0, 0, nil))
	}
	component.AddChild(tui.NewSpacer(1))

	component.searchInput = tui.NewInput(tui.InputOptions{})
	if initialSearchInput != "" {
		component.searchInput.SetValue(initialSearchInput)
	}
	component.searchInput.OnSubmit = func(string) {
		if component.selectedIndex >= 0 && component.selectedIndex < len(component.filteredModels) {
			component.selectModel(component.filteredModels[component.selectedIndex].model)
		}
	}
	component.AddChild(component.searchInput)
	component.AddChild(tui.NewSpacer(1))

	component.listContainer = &tui.Container{}
	component.AddChild(component.listContainer)
	component.AddChild(tui.NewSpacer(1))

	if component.onSelectAsDefault != nil {
		component.AddChild(tui.NewText(ActiveTheme().Fg("dim",
			"  "+KeyDisplayText("tui.select.confirm")+" to select · "+KeyDisplayText("app.models.save")+
				" to set as default · "+KeyDisplayText("tui.select.cancel")+" to cancel"), 0, 0, nil))
	}
	component.AddChild(NewDynamicBorder(nil))

	// Render the current snapshot immediately, then refresh in the background.
	component.loadModelsFromSnapshot()
	if initialSearchInput != "" {
		component.filterModels(initialSearchInput)
	} else {
		component.updateList()
	}
	if component.host != nil {
		component.host.RequestRender(false)
	}
	component.startRefresh()
	return component
}

func (c *ModelSelectorComponent) loadModelsFromSnapshot() {
	var items []modelItem
	for _, model := range c.runtime.GetAvailableSnapshot() {
		items = append(items, modelItem{provider: model.Provider, id: model.ID, model: model})
	}
	c.allModels = c.sortModels(items)

	for index, scoped := range c.scopedModels {
		if refreshed := c.runtime.GetModel(scoped.Model.Provider, scoped.Model.ID); refreshed != nil {
			c.scopedModels[index].Model = refreshed
		}
	}
	c.scopedItems = make([]modelItem, 0, len(c.scopedModels))
	for _, scoped := range c.scopedModels {
		c.scopedItems = append(c.scopedItems, modelItem{
			provider: scoped.Model.Provider, id: scoped.Model.ID, model: scoped.Model,
		})
	}
	c.activeModels = c.allModels
	if c.scope == modelScopeScoped {
		c.activeModels = c.scopedItems
	}
	c.filteredModels = c.activeModels

	currentIndex := slices.IndexFunc(c.filteredModels, func(item modelItem) bool {
		return ai.ModelsAreEqual(c.currentModel, item.model)
	})
	if currentIndex >= 0 {
		c.selectedIndex = currentIndex
	} else {
		c.selectedIndex = min(c.selectedIndex, max(0, len(c.filteredModels)-1))
	}
}

// startRefresh refreshes the catalogs in the background.
func (c *ModelSelectorComponent) startRefresh() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	c.cancel = cancel
	go func() {
		defer cancel()
		result, err := RefreshModelCatalogs(ctx, c.runtime)
		// Snapshot the outcome before deferred cleanup cancels ctx, or a
		// delayed owner-loop apply would mislabel every error as a timeout.
		timedOut := ctx.Err() == context.DeadlineExceeded
		// The refresh worker is a pure producer: it hands the outcome to the
		// loop, which owns the selector state (stage 4).
		c.postApply(func() {
			if c.closed {
				return
			}
			c.applyRefreshResult(err, timedOut, result)
		})
	}()
}

// applyRefreshResult lands a finished refresh on the owner loop.
func (c *ModelSelectorComponent) applyRefreshResult(err error, timedOut bool, result ai.ModelsRefreshResult) {
	c.refreshStatusMessage = ""
	switch {
	case err != nil:
		if timedOut {
			c.errorMessage = "Model refresh timed out; showing cached models."
		} else {
			c.errorMessage = "Could not refresh model catalogs: " + err.Error()
		}
		// Upstream's catch path sets the diagnostic and calls updateList only;
		// it does not reload the snapshot or refilter.
		c.updateList()
		if c.host != nil {
			c.host.RequestRender(false)
		}
		return
	case result.Aborted && timedOut:
		c.errorMessage = "Model refresh timed out; showing cached models."
	case len(result.Errors) == 1:
		c.errorMessage = "Could not refresh " + errorProviders(result.Errors)[0] + "; showing cached models."
	case len(result.Errors) > 1:
		c.errorMessage = "Could not refresh " + strconv.Itoa(len(result.Errors)) + " model catalogs (" +
			strings.Join(errorProviders(result.Errors), ", ") + "); showing cached models."
	default:
		c.errorMessage = c.runtime.GetError()
		if c.errorMessage == "" {
			c.refreshStatusMessage = "Model catalogs refreshed."
			c.refreshStatusSuccess = true
		}
	}

	// The user may have moved while the refresh was in flight, and the
	// refresh can shift rows, so keep their model selected (pi v1.5.2
	// b4afdddf components/model-selector.ts).
	preferred := c.currentSelectionModel()
	c.loadModelsFromSnapshot()
	c.filterModels(c.searchInput.Value(), preferred)
	c.updateList()
	if c.host != nil {
		c.host.RequestRender(false)
	}
}

// postApply hands a background result to the UI loop through the Post sink.
// The refresh worker is a pure producer: it must never touch the selector's
// state (the list container, the status fields) off the owner goroutine, so
// with no sink the result is dropped instead of run inline. Running it inline
// raced updateList's container mutation against the owner's Render.
func (c *ModelSelectorComponent) postApply(fn func()) {
	if c.Post == nil {
		return
	}
	c.Post(fn)
}

// GetDefaultModelReference returns the default-model reference (test seam).
func (c *ModelSelectorComponent) GetDefaultModelReference() *DefaultModelReference {
	return c.defaultModel
}

// SelectModel invokes the selection callback (test seam).
func (c *ModelSelectorComponent) SelectModel(model *ai.Model) {
	if c.onSelect != nil {
		c.onSelect(model)
	}
}

// SelectModelAsDefault invokes the save-as-default callback (test seam).
func (c *ModelSelectorComponent) SelectModelAsDefault(model *ai.Model) {
	if c.onSelectAsDefault != nil {
		c.onSelectAsDefault(model)
	}
}

// Dispose stops the background refresh.
func (c *ModelSelectorComponent) Dispose() {
	c.dispose()
}

// dispose stops the background refresh.
func (c *ModelSelectorComponent) dispose() {
	if c.closed {
		return
	}
	c.closed = true
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
}

func (c *ModelSelectorComponent) sortModels(models []modelItem) []modelItem {
	sorted := append([]modelItem(nil), models...)
	collator := collate.New(language.Und)
	sort.SliceStable(sorted, func(a, b int) bool {
		aCurrent := ai.ModelsAreEqual(c.currentModel, sorted[a].model)
		bCurrent := ai.ModelsAreEqual(c.currentModel, sorted[b].model)
		if aCurrent != bCurrent {
			return aCurrent
		}
		aDefault := c.isDefaultModel(sorted[a].model)
		bDefault := c.isDefaultModel(sorted[b].model)
		if aDefault != bDefault {
			return aDefault
		}
		// D257: use stable root collation rather than byte-order approximation.
		return collator.CompareString(sorted[a].provider, sorted[b].provider) < 0
	})
	return sorted
}

func (c *ModelSelectorComponent) getScopeText() string {
	theme := ActiveTheme()
	allText := theme.Fg("muted", "all")
	if c.scope == modelScopeAll {
		allText = theme.Fg("accent", "all")
	}
	scopedText := theme.Fg("muted", "scoped")
	if c.scope == modelScopeScoped {
		scopedText = theme.Fg("accent", "scoped")
	}
	return theme.Fg("muted", "Scope: ") + allText + theme.Fg("muted", " | ") + scopedText
}

func (c *ModelSelectorComponent) getScopeHintText() string {
	return KeyHint("tui.input.tab", "scope") + ActiveTheme().Fg("muted", " (all/scoped)")
}

func (c *ModelSelectorComponent) isDefaultModel(model *ai.Model) bool {
	return c.defaultModel != nil && model != nil &&
		c.defaultModel.Provider == model.Provider && c.defaultModel.ID == model.ID
}

func (c *ModelSelectorComponent) isDefaultSearch(query string) bool {
	normalized := ai.JSLower(ai.JSTrim(query))
	return normalized != "" && strings.HasPrefix("default", normalized)
}

// setScope switches the listed models between all and scoped.
func (c *ModelSelectorComponent) setScope(scope modelScopeKind) {
	if c.scope == scope {
		return
	}
	c.scope = scope
	c.activeModels = c.allModels
	if scope == modelScopeScoped {
		c.activeModels = c.scopedItems
	}
	c.selectedIndex = 0
	for index, item := range c.activeModels {
		if ai.ModelsAreEqual(c.currentModel, item.model) {
			c.selectedIndex = index
			break
		}
	}
	c.filterModels(c.searchInput.Value())
	if c.scopeText != nil {
		c.scopeText.SetText(c.getScopeText())
	}
}

// Render renders the selector.
func (c *ModelSelectorComponent) Render(width int) []string {
	return c.Container.Render(width)
}

// filterModels filters the active list and rebuilds the rendered rows.
func (c *ModelSelectorComponent) filterModels(query string, preferred ...*ai.Model) {
	if query != "" {
		filtered := tui.FuzzyFilter(c.activeModels, query, func(item modelItem) string {
			defaultText := ""
			if c.isDefaultModel(item.model) {
				defaultText = " default"
			}
			return GetModelSelectorSearchText(ModelSearchItemFromModel(item.model)) + defaultText
		}, func(item modelItem) float64 {
			return GetModelSearchPenalty(item.model)
		})
		if c.isDefaultSearch(query) {
			var defaultItems []modelItem
			seen := map[string]bool{}
			for _, item := range c.activeModels {
				if c.isDefaultModel(item.model) {
					defaultItems = append(defaultItems, item)
					seen[item.provider+"\x00"+item.id] = true
				}
			}
			rest := make([]modelItem, 0, len(filtered))
			for _, item := range filtered {
				if !seen[item.provider+"\x00"+item.id] {
					rest = append(rest, item)
				}
			}
			c.filteredModels = append(defaultItems, rest...)
		} else {
			c.filteredModels = filtered
		}
	} else {
		c.filteredModels = c.activeModels
	}
	// Keep the preferred model selected when it is still listed; otherwise a
	// query moves to the best match and a cleared query keeps the clamped row
	// (pi v1.5.2 b4afdddf components/model-selector.ts filterModels).
	preferredIndex := -1
	if len(preferred) > 0 && preferred[0] != nil {
		for index, item := range c.filteredModels {
			if ai.ModelsAreEqual(preferred[0], item.model) {
				preferredIndex = index
				break
			}
		}
	}
	if preferredIndex >= 0 {
		c.selectedIndex = preferredIndex
	} else if query != "" {
		c.selectedIndex = 0
	} else {
		c.selectedIndex = min(c.selectedIndex, max(0, len(c.filteredModels)-1))
	}
	c.updateList()
}

// currentSelectionModel returns the model under the highlighted row, if any.
func (c *ModelSelectorComponent) currentSelectionModel() *ai.Model {
	if c.selectedIndex < 0 || c.selectedIndex >= len(c.filteredModels) {
		return nil
	}
	return c.filteredModels[c.selectedIndex].model
}

func (c *ModelSelectorComponent) updateList() {
	theme := ActiveTheme()
	c.listContainer.Clear()

	const maxVisible = 10
	startIndex := max(0, min(c.selectedIndex-maxVisible/2, len(c.filteredModels)-maxVisible))
	endIndex := min(startIndex+maxVisible, len(c.filteredModels))

	for i := startIndex; i < endIndex; i++ {
		item := c.filteredModels[i]
		isSelected := i == c.selectedIndex
		isCurrent := ai.ModelsAreEqual(c.currentModel, item.model)
		defaultBadge := ""
		if c.isDefaultModel(item.model) {
			defaultBadge = theme.Fg("muted", " · default")
		}
		cursor := "  "
		if isSelected {
			cursor = theme.Fg("accent", "→ ")
		}
		currentMarker := "  "
		if isCurrent {
			currentMarker = theme.Fg("accent", "✓ ")
		}
		modelText := tui.SanitizeUntrustedText(item.id)
		if isSelected {
			modelText = theme.Fg("accent", modelText)
		}
		// Show the display name only when it adds words the id does not
		// (pi v1.5.0 model-search.ts getDistinctModelName).
		nameText := ""
		if name, ok := GetDistinctModelName(item.id, item.model.Name); ok {
			nameText = theme.Fg("muted", " ("+tui.SanitizeUntrustedText(name)+")")
		}
		labelText := ""
		if item.model.Label != nil && *item.model.Label != "" {
			labelText = theme.Fg("muted", " · "+tui.SanitizeUntrustedText(*item.model.Label))
		}
		providerBadge := theme.Fg("muted", "["+tui.SanitizeUntrustedText(item.provider)+"]")
		c.listContainer.AddChild(tui.NewText(cursor+currentMarker+modelText+nameText+labelText+" "+providerBadge+defaultBadge, 0, 0, nil))
	}

	if startIndex > 0 || endIndex < len(c.filteredModels) {
		c.listContainer.AddChild(tui.NewText(theme.Fg("muted",
			"  ("+strconv.Itoa(c.selectedIndex+1)+"/"+strconv.Itoa(len(c.filteredModels))+")"), 0, 0, nil))
	}

	switch {
	case c.errorMessage != "":
		for line := range strings.SplitSeq(c.errorMessage, "\n") {
			c.listContainer.AddChild(tui.NewText(theme.Fg("error", line), 0, 0, nil))
		}
	case len(c.filteredModels) == 0:
		c.listContainer.AddChild(tui.NewText(theme.Fg("muted", "  No matching models"), 0, 0, nil))
	default:
		if c.selectedIndex >= 0 && c.selectedIndex < len(c.filteredModels) {
			c.listContainer.AddChild(tui.NewSpacer(1))
			c.listContainer.AddChild(tui.NewText(theme.Fg("muted",
				"  Model Name: "+tui.SanitizeUntrustedText(c.filteredModels[c.selectedIndex].model.Name)), 0, 0, nil))
		}
	}
	if c.refreshStatusMessage != "" {
		color := "muted"
		if c.refreshStatusSuccess {
			color = "success"
		}
		c.listContainer.AddChild(tui.NewSpacer(1))
		c.listContainer.AddChild(tui.NewText(theme.Fg(color, "  "+c.refreshStatusMessage), 0, 0, nil))
	}
}

// HandleInput processes input.
func (c *ModelSelectorComponent) HandleInput(data string) {
	kb := tui.GetKeybindings()
	var (
		selectModel   *ai.Model
		selectDefault *ai.Model
		cancelled     bool
	)
	switch {
	case kb.Matches(data, "tui.input.tab"):
		if len(c.scopedItems) > 0 {
			next := modelScopeAll
			if c.scope == modelScopeAll {
				next = modelScopeScoped
			}
			c.setScope(next)
			if c.scopeHintText != nil {
				c.scopeHintText.SetText(c.getScopeHintText())
			}
		}
	case kb.Matches(data, "tui.select.up"):
		if len(c.filteredModels) == 0 {
			break
		}
		if c.selectedIndex == 0 {
			c.selectedIndex = len(c.filteredModels) - 1
		} else {
			c.selectedIndex--
		}
		c.updateList()
	case kb.Matches(data, "tui.select.down"):
		if len(c.filteredModels) == 0 {
			break
		}
		if c.selectedIndex == len(c.filteredModels)-1 {
			c.selectedIndex = 0
		} else {
			c.selectedIndex++
		}
		c.updateList()
	case kb.Matches(data, "tui.select.pageUp"), kb.Matches(data, "tui.select.pageDown"):
		if len(c.filteredModels) == 0 {
			break
		}
		if pageIndex, ok := tui.SelectPageIndex(kb, data, c.selectedIndex, len(c.filteredModels), modelSelectorMaxVisible); ok {
			c.selectedIndex = pageIndex
			c.updateList()
		}
	case kb.Matches(data, "tui.select.confirm"):
		if c.selectedIndex >= 0 && c.selectedIndex < len(c.filteredModels) {
			c.dispose()
			selectModel = c.filteredModels[c.selectedIndex].model
		}
	case kb.Matches(data, "tui.select.cancel"):
		c.dispose()
		cancelled = true
	case kb.Matches(data, "app.models.save") && c.onSelectAsDefault != nil:
		if c.selectedIndex >= 0 && c.selectedIndex < len(c.filteredModels) {
			c.dispose()
			selectDefault = c.filteredModels[c.selectedIndex].model
		}
	default:
		// Cursor keys move the search cursor without changing the query; filtering
		// then would reset the selection, so only a changed query refilters
		// (model-selector.ts, v1.6.0, #12334).
		if query, changed := searchInputChanged(c.searchInput, data); changed {
			c.filterModels(query)
		}
	}

	// Invoke the callbacks after the list update: they mutate the session and
	// request renders, so they run off this component's own state changes.
	if selectModel != nil && c.onSelect != nil {
		c.onSelect(selectModel)
	}
	if selectDefault != nil && c.onSelectAsDefault != nil {
		c.onSelectAsDefault(selectDefault)
	}
	if cancelled && c.onCancel != nil {
		c.onCancel()
	}
}

// selectModel disposes the selector and reports the selection.
func (c *ModelSelectorComponent) selectModel(model *ai.Model) {
	c.dispose()
	if c.onSelect != nil {
		c.onSelect(model)
	}
}

// GetSearchInput returns the search input (for IME focus propagation).
func (c *ModelSelectorComponent) GetSearchInput() *tui.Input { return c.searchInput }

// SetFocused implements Focusable.
func (c *ModelSelectorComponent) SetFocused(focused bool) {
	c.focused = focused
	c.searchInput.SetFocused(focused)
}

// IsFocused implements Focusable.
func (c *ModelSelectorComponent) IsFocused() bool { return c.focused }

// SelectedModel returns the currently highlighted model.
func (c *ModelSelectorComponent) SelectedModel() (*ai.Model, bool) {
	if c.selectedIndex < 0 || c.selectedIndex >= len(c.filteredModels) {
		return nil, false
	}
	return c.filteredModels[c.selectedIndex].model, true
}

// CapturesViewportInput reports that the open selector owns page keys.
func (c *ModelSelectorComponent) CapturesViewportInput() bool { return true }

var (
	_ tui.Component = (*ModelSelectorComponent)(nil)
	_ tui.Focusable = (*ModelSelectorComponent)(nil)
)
