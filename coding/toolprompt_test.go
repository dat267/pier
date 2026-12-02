package coding

import (
	"strings"
	"testing"
)

// pi v1.7.0 (fb0fe823) packages/coding-agent/src/core/agent-session.ts
// normalizes each tool definition before it reaches toolSnippets and
// toolGuidelines: _normalizePromptSnippet replaces every CR/LF run and every
// whitespace run with one space and trims, dropping the result when nothing is
// left, and _normalizePromptGuidelines trims each entry, drops the empty ones
// and keeps the first occurrence. Pier passed both through raw, so a multi-line
// snippet broke the `<tools>` list into an unbulleted line and a padded or
// repeated guideline reached `<rules>` as written.
func TestToolPromptContributionsNormalizeLikeTheReference(t *testing.T) {
	session := &AgentSession{}
	session.control = &AgentSessionControl{}
	session.control.Tools = map[string]AgentToolDefinition{
		"multi":  {PromptSnippet: "line one\nline two", PromptGuidelines: []string{"  a  ", " a ", "", "   ", "b\nline"}},
		"spaced": {PromptSnippet: "  spaced   out  "},
		"blank":  {PromptSnippet: "   ", PromptGuidelines: []string{"", "  "}},
	}
	snippets, guidelines := session.toolPromptContributions()

	for name, want := range map[string]string{
		"multi":  "line one line two",
		"spaced": "spaced out",
	} {
		if got := snippets[name]; got != want {
			t.Errorf("snippet %s = %q, want %q", name, got, want)
		}
	}
	if _, ok := snippets["blank"]; ok {
		t.Errorf("a whitespace-only snippet must not be listed: %q", snippets["blank"])
	}
	want := []string{"a", "b\nline"}
	got := guidelines["multi"]
	if len(got) != len(want) {
		t.Fatalf("guidelines = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("guidelines = %q, want %q", got, want)
		}
	}
	if _, ok := guidelines["blank"]; ok {
		t.Errorf("an all-empty guideline list must not be listed: %q", guidelines["blank"])
	}

	prompt, err := BuildSystemPrompt(BuildSystemPromptOptions{
		SelectedTools:  []string{"multi", "spaced"},
		ToolSnippets:   snippets,
		ToolGuidelines: guidelines,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "- multi: line one line two\n") {
		t.Errorf("the tools list broke at a snippet newline:\n%s", prompt)
	}
	if strings.Contains(prompt, "  spaced") {
		t.Errorf("a snippet kept its padding:\n%s", prompt)
	}
}
