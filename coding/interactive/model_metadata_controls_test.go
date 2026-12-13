package interactive

import (
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
)

// D342: pi f9a26365 components/{model-selector,scoped-models-selector}.ts
// display provider catalog fields as-is.
// The port's existing untrusted-terminal-text policy also applies to those
// fields, without changing the identity passed to a selection callback.
func TestScopedModelSelectorCatalogFieldsCannotEmitTerminalControls(t *testing.T) {
	newRendererTestTheme(t)
	model := &ai.Model{ID: "m" + unsafeClearScreen + "odel", Name: "Friendly" + unsafeClipboard + " Name", Provider: "p" + unsafeCursorHome + "rovider", Label: new("label" + unsafeClearScreen + "text")}
	for _, available := range []bool{true, false} {
		config := ModelsConfig{AllModels: []*ai.Model{model}}
		if !available {
			config.AllModels = nil
			config.EnabledModelIDs = &EnabledIds{IDs: []string{model.Provider + "/" + model.ID}}
		}
		selector := NewScopedModelsSelectorComponent(config, ModelsCallbacks{})
		rendered := strings.Join(selector.Render(160), "\n")
		for _, sequence := range []string{unsafeClearScreen, unsafeClipboard, unsafeCursorHome} {
			if strings.Contains(rendered, sequence) {
				t.Errorf("available=%v: catalog control %q reached scoped selector output", available, sequence)
			}
		}
		if !strings.Contains(rendered, "model") || !strings.Contains(rendered, "provider") {
			t.Errorf("available=%v: catalog display lost ordinary text", available)
		}
	}
}

// Footer model IDs come from the same catalog, not trusted renderer markup.
// D141 uses the port's one-line footer; the pinned components/footer.ts also
// displays catalog model IDs, subject to the port's D342 sanitization policy.
func TestFooterCatalogIDCannotEmitTerminalControls(t *testing.T) {
	for _, sequence := range []string{unsafeClearScreen, unsafeClipboard, unsafeCursorHome} {
		got := FooterLine(FooterInput{ModelID: "m" + sequence + "odel", Cwd: "/project"}, 160)
		if strings.Contains(got, sequence) {
			t.Errorf("catalog control %q reached footer output", sequence)
		}
		if !strings.Contains(got, "model") {
			t.Errorf("footer lost ordinary model ID text: %q", got)
		}
	}
}

func TestModelSelectorCatalogFieldsCannotEmitTerminalControls(t *testing.T) {
	newRendererTestTheme(t)
	model := &ai.Model{ID: "m" + unsafeClearScreen + "odel", Name: "Friendly" + unsafeClipboard + " Name", Provider: "p" + unsafeCursorHome + "rovider", Label: new("label" + unsafeClearScreen + "text")}
	var selected *ai.Model
	selector := NewModelSelectorComponent(nil, func(func()) {}, nil, &fakeModelRuntime{models: []*ai.Model{model}}, nil,
		func(value *ai.Model) { selected = value }, nil, "", nil, nil)
	defer selector.HandleInput("\x1b")
	rendered := strings.Join(selector.Render(160), "\n")
	for _, sequence := range []string{unsafeClearScreen, unsafeClipboard, unsafeCursorHome} {
		if strings.Contains(rendered, sequence) {
			t.Errorf("catalog control %q reached model selector output", sequence)
		}
	}
	for _, text := range []string{"model", "Friendly Name", "provider"} {
		if !strings.Contains(rendered, text) {
			t.Errorf("catalog display lost ordinary text %q", text)
		}
	}
	selector.HandleInput("\r")
	if selected != model || selected.ID != "m"+unsafeClearScreen+"odel" {
		t.Fatal("display sanitization changed selected model identity")
	}
}

// D677: a toggle keeps the row it happened on selected, query or not.
// Reference: pi v1.7.0 (fb0fe823) components/scoped-models-selector.ts
// `refresh()` sets `this.selectedIndex = Math.min(this.selectedIndex,
// Math.max(0, this.filteredItems.length - 1));` — a clamp, never a reset. The
// port forced index 0 whenever a search query was active, and refreshList runs
// after every toggle, enable-all, clear-all and provider toggle, so with a query
// typed the row the user acted on jumped to the top of the list and the next
// keypress hit a different model.
func TestScopedModelsSelectorKeepsTheToggledRowSelected(t *testing.T) {
	newRendererTestTheme(t)
	models := []*ai.Model{
		{Provider: "alpha", ID: "one", Name: "One"},
		{Provider: "alpha", ID: "two", Name: "Two"},
		{Provider: "beta", ID: "three", Name: "Three"},
	}

	// Without a query the selection already followed the toggled row.
	plain := NewScopedModelsSelectorComponent(ModelsConfig{AllModels: models}, ModelsCallbacks{})
	plain.HandleInput("\x1b[B")
	plain.HandleInput("\x1b[B")
	picked := plain.filteredItems[plain.selectedIndex].fullID
	pickedIndex := plain.selectedIndex
	plain.HandleInput("\r")
	if plain.selectedIndex != pickedIndex {
		t.Fatalf("selection moved from %d to %d after toggling %q", pickedIndex, plain.selectedIndex, picked)
	}

	// With a query it did not: the reset threw the row away.
	searched := NewScopedModelsSelectorComponent(ModelsConfig{AllModels: models}, ModelsCallbacks{})
	searched.searchInput.SetValue("a")
	searched.refreshList()
	if len(searched.filteredItems) < 3 {
		t.Fatalf("filtered items = %d, want at least 3 to walk down", len(searched.filteredItems))
	}
	searched.HandleInput("\x1b[B")
	searched.HandleInput("\x1b[B")
	picked = searched.filteredItems[searched.selectedIndex].fullID
	pickedIndex = searched.selectedIndex
	searched.HandleInput("\r")
	if searched.selectedIndex != pickedIndex {
		t.Fatalf("selection moved from %d to %d after toggling %q under a query", pickedIndex, searched.selectedIndex, picked)
	}
	if after := searched.filteredItems[searched.selectedIndex].fullID; after != picked {
		t.Fatalf("selected %q after toggling %q under a query", after, picked)
	}
}

// pi v1.10.0 93b64ba7f (components/scoped-models-selector.ts): scoped rows
// show a model's label, and the rank penalty orders close search matches.
func TestScopedModelSelectorLabelsAndRankPenalty(t *testing.T) {
	newRendererTestTheme(t)
	number := func(value int) *int { return &value }
	note := func(value string) *string { return &value }
	build := func(id string, rank *int, label string) *ai.Model {
		return &ai.Model{
			ID: id, Name: "", Provider: "llama.cpp", API: "openai-completions",
			Input: []string{"text"}, ContextWindow: 8192, MaxTokens: 8192, Rank: rank, Label: note(label),
		}
	}
	selector := NewScopedModelsSelectorComponent(ModelsConfig{AllModels: []*ai.Model{
		build("z-lab/Qwen3.8-27B-DFlash2-GGUF:Q4_K_M", number(3), "draft"),
		build("unsloth/Qwen3.8-27B-GGUF:Q4_K_M", number(2), "same repo"),
	}}, ModelsCallbacks{})

	rendered := coding.StripAnsi(strings.Join(selector.Render(160), "\n"))
	if !strings.Contains(rendered, " · draft") || !strings.Contains(rendered, " · same repo") {
		t.Fatalf("rows do not show labels:\n%s", rendered)
	}

	// By score alone the draft's earlier "qwen" wins; rank 2 sorts before 3.
	selector.searchInput.SetValue("qwen")
	selector.refreshList()
	if len(selector.filteredItems) != 2 || selector.filteredItems[0].model.ID != "unsloth/Qwen3.8-27B-GGUF:Q4_K_M" {
		t.Fatalf("search qwen order = %v", selector.filteredItems)
	}
}
