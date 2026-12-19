package coding

import (
	"slices"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
)

// pi v1.4.0 system-prompt.ts renders custom sections via Object.entries in insertion order.
func TestPreparePromptAndToolLoadoutPreservesCustomSectionOrder(t *testing.T) {
	session := newControlSession(t, nil, nil)
	session.SystemPromptOptions.Sections = map[string]string{"alpha": "A", "zeta": "Z"}
	session.SystemPromptOptions.CustomSectionOrder = []string{"zeta", "alpha"}

	message := session.preparePromptAndToolLoadout()
	if message == nil {
		t.Fatal("expected a system-message patch")
	}
	order := message.SectionOrder()
	if slices.Index(order, "zeta") < 0 || slices.Index(order, "zeta") > slices.Index(order, "alpha") {
		t.Fatalf("custom sections not in supplied patch order: %v", order)
	}
}

// Reference: pi v1.10.0 (23b38e60d) core/system-prompt.ts diffSystemPromptSections.
// Removed sections keep the previous system message's section order, not a
// sorted Go map order, so the wire patch matches JS Object.keys(previous).
func TestPromptRemovesSectionsInPreviousOrder(t *testing.T) {
	session := newControlSession(t, nil, nil)
	session.SystemPromptOptions.Sections = map[string]string{"zeta": "Z", "alpha": "A"}
	session.SystemPromptOptions.CustomSectionOrder = []string{"zeta", "alpha"}
	first := session.preparePromptAndToolLoadout()
	if first == nil {
		t.Fatal("expected a first system-message patch")
	}
	session.Agent.SetMessages([]ai.Message{first})

	session.SystemPromptOptions.Sections = map[string]string{}
	session.SystemPromptOptions.CustomSectionOrder = nil
	second := session.preparePromptAndToolLoadout()
	if second == nil {
		t.Fatal("expected a removal system-message patch")
	}
	if got := second.SectionOrder(); !slices.Equal(got, []string{"zeta", "alpha"}) {
		t.Fatalf("removed section order = %v; want previous order [zeta alpha]", got)
	}
}

func TestBuildSystemPromptPreservesCustomSectionOrder(t *testing.T) {
	prompt, err := BuildSystemPrompt(BuildSystemPromptOptions{
		Cwd:                "/p",
		Sections:           map[string]string{"alpha": "A", "zeta": "Z"},
		CustomSectionOrder: []string{"zeta", "alpha"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "<zeta>") || strings.Index(prompt, "<zeta>") > strings.Index(prompt, "<alpha>") {
		t.Fatalf("custom sections not in supplied order: %q", prompt)
	}

	prompt, err = BuildSystemPrompt(BuildSystemPromptOptions{
		Cwd:      "/p",
		Sections: map[string]string{"zeta": "Z", "alpha": "A"},
	})
	if err != nil {
		t.Fatal(err)
	}
	alpha, zeta := strings.Index(prompt, "<alpha>"), strings.Index(prompt, "<zeta>")
	if alpha < 0 || zeta < 0 || alpha > zeta {
		t.Fatalf("unordered custom sections not sorted deterministically: %q", prompt)
	}
}
