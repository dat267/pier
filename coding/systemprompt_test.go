package coding

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// System prompt + skills tests keyed to upstream (system-prompt.ts,
// skills.ts).

func TestBuildSystemPromptSectionsDefault(t *testing.T) {
	sections, err := BuildSystemPromptSections(BuildSystemPromptOptions{Cwd: "/proj"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sections["preamble"], "You are a coding assistant running inside pi") {
		t.Fatalf("preamble = %q", sections["preamble"])
	}
	// Non-preamble sections are XML-wrapped.
	for _, name := range []string{"tools", "rules", "cwd"} {
		value, ok := sections[name]
		if !ok || !strings.HasPrefix(value, "<"+name+">\n") || !strings.HasSuffix(value, "\n</"+name+">") {
			t.Fatalf("section %s = %q", name, value)
		}
	}
	// D176: upstream's `docs` index section is not emitted.
	if _, ok := sections["docs"]; ok {
		t.Fatalf("docs section must not be emitted (D176): %q", sections["docs"])
	}
	if !strings.Contains(sections["cwd"], "/proj") {
		t.Fatalf("cwd section = %q", sections["cwd"])
	}
	// Default rules present.
	if !strings.Contains(sections["rules"], "- Be concise in your responses") {
		t.Fatalf("rules = %q", sections["rules"])
	}
}

func TestBuildSystemPromptCustomPromptReplacesPreamble(t *testing.T) {
	sections, err := BuildSystemPromptSections(BuildSystemPromptOptions{Cwd: "/p", CustomPrompt: "My custom persona."})
	if err != nil {
		t.Fatal(err)
	}
	if sections["preamble"] != "My custom persona." {
		t.Fatalf("preamble = %q", sections["preamble"])
	}
	// No tools/rules sections with a custom prompt.
	for _, name := range []string{"tools", "rules"} {
		if _, ok := sections[name]; ok {
			t.Fatalf("section %s should not exist with a custom prompt", name)
		}
	}
}

func TestBuildSystemPromptRulesFromToolGuidelines(t *testing.T) {
	sections, err := BuildSystemPromptSections(BuildSystemPromptOptions{
		Cwd:           "/p",
		SelectedTools: []string{"read", "bash"},
		ToolSnippets:  map[string]string{"read": "Read files", "bash": "Run commands"},
		ToolGuidelines: map[string][]string{
			"read": {"Use read to examine files instead of cat"},
			"bash": {"Use bash for file operations like ls, rg, find"},
		},
		PromptGuidelines: []string{"Extra guideline"},
	})
	if err != nil {
		t.Fatal(err)
	}
	rules := sections["rules"]
	for _, want := range []string{
		"- Use bash for file operations like ls, rg, find",
		"- Use read to examine files instead of cat",
		"- Extra guideline",
	} {
		if !strings.Contains(rules, want) {
			t.Fatalf("rules missing %q: %q", want, rules)
		}
	}
	// Deduplication: the same rule from two sources appears once.
	if strings.Count(rules, "Extra guideline") != 1 {
		t.Fatalf("dedup failed: %q", rules)
	}
}

func TestBuildSystemPromptSectionNameValidation(t *testing.T) {
	for _, bad := range []string{"Preamble", "1bad", "has space", "preamble"} {
		if _, err := BuildSystemPromptSections(BuildSystemPromptOptions{
			Cwd: "/p", Sections: map[string]string{bad: "x"},
		}); err == nil {
			t.Fatalf("section %q should be rejected", bad)
		}
	}
	if _, err := BuildSystemPromptSections(BuildSystemPromptOptions{
		Cwd: "/p", Sections: map[string]string{"custom_section": "x"},
	}); err != nil {
		t.Fatal(err)
	}
}

// Ported from pi v1.4.0 packages/coding-agent/test/system-prompt.test.ts, "hidden tools".
func TestBuildSystemPromptHidesToolsFromPrompt(t *testing.T) {
	sections, err := BuildSystemPromptSections(BuildSystemPromptOptions{
		Cwd:           "/p",
		SelectedTools: []string{"read", "bash", "run"},
		HiddenTools:   []string{"read", "bash"},
		ToolSnippets:  map[string]string{"read": "Read files", "bash": "Run commands", "run": "Run tasks"},
		ToolGuidelines: map[string][]string{
			"read": {"Use read for files."},
			"bash": {"Use bash for commands."},
			"run":  {"Prefer run."},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sections["tools"], "read:") ||
		strings.Contains(sections["tools"], "bash:") ||
		!strings.Contains(sections["tools"], "run: Run tasks") {
		t.Fatalf("tools section = %q", sections["tools"])
	}
	if strings.Contains(sections["rules"], "Use read for files.") ||
		strings.Contains(sections["rules"], "Use bash for commands.") ||
		!strings.Contains(sections["rules"], "Prefer run.") {
		t.Fatalf("rules section = %q", sections["rules"])
	}
}

// Ported from pi v1.4.0 packages/coding-agent/test/system-prompt.test.ts, "keeps skills without naming a hidden reader".
func TestBuildSystemPromptUsesIndirectSkillsReaderWhenReadersHidden(t *testing.T) {
	sections, err := BuildSystemPromptSections(BuildSystemPromptOptions{
		Cwd:           "/p",
		SelectedTools: []string{"read", "bash", "run"},
		HiddenTools:   []string{"read", "bash"},
		Skills:        []Skill{{Name: "demo", Description: "Demo skill", FilePath: "/skills/demo/SKILL.md"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sections["skills"], "Load a skill's file when the task matches its description.") {
		t.Fatalf("skills section = %q", sections["skills"])
	}
	if strings.Contains(sections["skills"], "Use the read tool") || strings.Contains(sections["skills"], "Use bash") {
		t.Fatalf("skills section names a hidden reader: %q", sections["skills"])
	}
}

func TestBuildSystemPromptForced(t *testing.T) {
	content, sections, err := BuildSystemPromptState(BuildSystemPromptOptions{
		Cwd: "/p", ForceSystemPrompt: "Opaque prompt.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if content != "Opaque prompt." || sections != nil {
		t.Fatalf("forced state = %q, %v", content, sections)
	}
}

func TestBuildSystemPromptFullRender(t *testing.T) {
	prompt, err := BuildSystemPrompt(BuildSystemPromptOptions{
		Cwd:          "/p",
		ContextFiles: []ContextFile{{Path: "AGENTS.md", Content: "Project rules here."}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Section order: preamble, addendum?, project_context, cwd...
	parts := strings.Split(prompt, "\n\n")
	if !strings.HasPrefix(parts[0], "You are a coding assistant running inside pi") {
		t.Fatalf("prompt head = %q", parts[0][:40])
	}
	if !strings.Contains(prompt, "<project_instructions path=\"AGENTS.md\">\nProject rules here.\n</project_instructions>") {
		t.Fatalf("project context missing: %q", prompt[len(prompt)-200:])
	}
	if !strings.HasSuffix(prompt, "</cwd>") {
		t.Fatal("cwd section must be last")
	}
}

func TestDiffSystemPromptSections(t *testing.T) {
	current := SystemPromptSections{"a": "1", "b": "2"}
	// No change → nil.
	if DiffSystemPromptSections(map[string]string{"a": "1", "b": "2"}, current) != nil {
		t.Fatal("no-change diff should be nil")
	}
	// Change + removal.
	patch := DiffSystemPromptSections(map[string]string{"a": "1", "b": "old", "c": "3"}, current)
	if patch == nil || patch["b"] == nil || *patch["b"] != "2" || patch["c"] != nil {
		t.Fatalf("patch = %v", patch)
	}
}

func TestSkillsDiscoveryAndFrontmatter(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "my-skill")
	os.MkdirAll(skillDir, 0o755)
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(`---
name: my-skill
description: Does a thing
disable-model-invocation: false
---

Skill body here.`), 0o644)

	result := LoadSkillsFromDir(filepath.Join(dir, "skills"))
	if len(result.Skills) != 1 {
		t.Fatalf("skills = %d (%v)", len(result.Skills), result.Diagnostics)
	}
	skill := result.Skills[0]
	if skill.Name != "my-skill" || skill.Description != "Does a thing" || skill.BaseDir != skillDir {
		t.Fatalf("skill = %+v", skill)
	}
	if !strings.HasSuffix(skill.FilePath, "SKILL.md") {
		t.Fatal("filePath should point at SKILL.md")
	}

	// disable-model-invocation hides from prompt.
	hidden := filepath.Join(dir, "skills", "hidden")
	os.MkdirAll(hidden, 0o755)
	os.WriteFile(filepath.Join(hidden, "SKILL.md"), []byte("---\ndescription: Hidden skill\ndisable-model-invocation: true\n---\n"), 0o644)
	result = LoadSkillsFromDir(filepath.Join(dir, "skills"))
	if len(result.Skills) != 2 {
		t.Fatalf("skills = %d", len(result.Skills))
	}
	prompt := FormatSkillsForPrompt(result.Skills, "read")
	if strings.Contains(prompt, "hidden") {
		t.Fatalf("hidden skill in prompt: %q", prompt)
	}

	// Name validation warnings (uppercase name).
	bad := filepath.Join(dir, "skills", "BadName")
	os.MkdirAll(bad, 0o755)
	os.WriteFile(filepath.Join(bad, "SKILL.md"), []byte("---\nname: BadName\ndescription: x\n---\n"), 0o644)
	result = LoadSkillsFromDir(filepath.Join(dir, "skills"))
	foundWarning := false
	for _, diag := range result.Diagnostics {
		if strings.Contains(diag.Message, "invalid characters") {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("diagnostics = %+v", result.Diagnostics)
	}
	// The skill still loads (warnings, not errors).
	if len(result.Skills) != 3 {
		t.Fatalf("skills with warnings should still load: %d", len(result.Skills))
	}
}

func TestSkillsProjectTrustGate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd, agentDir := t.TempDir(), t.TempDir()
	projectSkill := filepath.Join(cwd, ".pi", "skills", "proj")
	os.MkdirAll(projectSkill, 0o755)
	os.WriteFile(filepath.Join(projectSkill, "SKILL.md"), []byte("---\nname: proj\ndescription: project skill\n---\n"), 0o644)

	// Untrusted (default): project skills are NOT scanned.
	result := LoadSkills(LoadSkillsOptions{Cwd: cwd, AgentDir: agentDir, IncludeDefaults: true}, false)
	if len(result.Skills) != 0 {
		t.Fatal("untrusted project skills must not load")
	}
	// Trusted: scanned.
	result = LoadSkills(LoadSkillsOptions{Cwd: cwd, AgentDir: agentDir, IncludeDefaults: true}, true)
	if len(result.Skills) != 1 || result.Skills[0].Name != "proj" {
		t.Fatalf("trusted skills = %+v", result.Skills)
	}
}

func TestFormatSkillsForPromptXMLEscaping(t *testing.T) {
	prompt := FormatSkillsForPrompt([]Skill{{
		Name: "escape", Description: "Uses <tags> & \"quotes\" — 'apostrophes'", FilePath: "/x/SKILL.md",
	}}, "read")
	if !strings.Contains(prompt, "&lt;tags&gt; &amp; &quot;quotes&quot;") {
		t.Fatalf("xml escaping missing: %q", prompt)
	}
	if !strings.Contains(prompt, "&apos;apostrophes&apos;") {
		t.Fatalf("apos escaping missing: %q", prompt)
	}
}

func TestParseFrontmatterSubset(t *testing.T) {
	parsed := ParseFrontmatter("---\r\nname: 'quoted name'\r\ndescription: \"dq\"\r\nplain: bare value\r\nflag: true\r\n---\r\n\r\nBody text.")
	fm := parsed.Frontmatter
	if fm["name"] != "quoted name" || fm["description"] != "dq" || fm["plain"] != "bare value" {
		t.Fatalf("frontmatter = %v", fm)
	}
	if !parsed.Booleans["flag"] {
		t.Fatal("boolean parse failed")
	}
	if parsed.Body != "Body text." {
		t.Fatalf("body = %q", parsed.Body)
	}
	// No frontmatter.
	parsed = ParseFrontmatter("just body")
	if parsed.Body != "just body" || len(parsed.Frontmatter) != 0 {
		t.Fatalf("plain = %+v", parsed)
	}
}

// pi v1.4.0 system-prompt.ts treats any forceSystemPrompt other than undefined as a replacement.
func TestBuildSystemPromptForcedEmpty(t *testing.T) {
	content, sections, err := BuildSystemPromptState(BuildSystemPromptOptions{
		Cwd: "/p", ForceSystemPromptSet: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if content != "" || sections != nil {
		t.Fatalf("empty forced state = %q, %v", content, sections)
	}
}

// TestPromptInstallsTheSystemPromptSections pins the missing loadout: the
// built prompt sections (preamble/rules/project_context/skills/...) must be
// installed as a system message before the request, the way upstream
// _preparePromptAndToolLoadout does. Without it the model receives an empty
// system prompt.
func TestPromptInstallsTheSystemPromptSections(t *testing.T) {
	var captured []ai.Message
	streamFn := func(model *ai.Model, c ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		captured = append([]ai.Message{}, c.Messages...)
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: &ai.AssistantMessage{
				API: ai.APIAnthropicMessages, Provider: model.Provider, Model: model.ID,
				Content: ai.ContentList{ai.TextContent{Text: "ok"}}, StopReason: ai.StopStop,
			}})
		}()
		return stream
	}
	session, err := NewAgentSession(&SessionConfig{
		Cwd:      t.TempDir(),
		Model:    &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		StreamFn: streamFn,
		Tools: []agent.AgentTool{
			{Name: "read", Description: "read files", Parameters: []byte(`{"type":"object"}`)},
			{Name: "bash", Description: "run commands", Parameters: []byte(`{"type":"object"}`)},
		},
		Skills:       []Skill{{Name: "demo", Description: "Does the demo", FilePath: "/tmp/SKILL.md"}},
		ContextFiles: []ContextFile{{Path: "AGENTS.md", Content: "PROJECT RULE ONE"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.PromptText(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	prompt := ai.GetCurrentSystemPrompt(captured)
	for _, want := range []string{"PROJECT RULE ONE", "available_skills", "coding agent harness", "- read: Read file contents", "- bash: Execute bash commands"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("system prompt missing %q; got:\n%s", want, prompt)
		}
	}
	if tools := session.Agent.State().Tools; len(tools) != 2 {
		t.Fatalf("tools after the loadout = %d; want 2 (the loadout must not strip them)", len(tools))
	}
}

// TestBuildSystemPromptNamesTheFirstInvalidSectionInOrder pins D301: with several
// invalid custom section names the error names the first in section order (the
// caller's CustomSectionOrder, then sorted), not a random map key. Upstream
// (packages/coding-agent/src/core/system-prompt.ts) validates in object order.
func TestBuildSystemPromptNamesTheFirstInvalidSectionInOrder(t *testing.T) {
	sections := map[string]string{"Bad_B": "x", "Bad_A": "y", "Bad_C": "z"}
	cases := []struct {
		order []string
		want  string
	}{
		{nil, "Bad_A"},
		{[]string{"Bad_C", "Bad_B"}, "Bad_C"},
	}
	for _, c := range cases {
		for range 30 {
			_, _, err := buildSystemPromptSections(BuildSystemPromptOptions{Sections: sections, CustomSectionOrder: c.order})
			if err == nil || !strings.HasSuffix(err.Error(), ": "+c.want) {
				t.Fatalf("order %v: err = %v, want section %s", c.order, err, c.want)
			}
		}
	}
}

// pi v1.10.0 9a71cb569 (core/system-prompt.ts renderModel and
// buildSystemPromptSections): a model section names the model the request goes
// to, sits before cwd, and also follows a custom prompt.
func TestBuildSystemPromptNamesTheModel(t *testing.T) {
	model := &SystemPromptModel{ID: "qwen/qwen4-35b-a3b", Name: "Qwen4 35B A3B", Provider: "openrouter"}
	prompt, err := BuildSystemPrompt(BuildSystemPromptOptions{Cwd: "/tmp", Model: model, SelectedTools: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	want := "<model>\nYou are powered by the model Qwen4 35B A3B (id: qwen/qwen4-35b-a3b, provider: openrouter).\n</model>\n\n<cwd>"
	if !strings.Contains(prompt, want) {
		t.Fatalf("prompt does not name the model before cwd:\n%s", prompt)
	}

	sameName := &SystemPromptModel{ID: model.ID, Name: model.ID, Provider: model.Provider}
	custom, err := BuildSystemPrompt(BuildSystemPromptOptions{CustomPrompt: "You are Exact.", Cwd: "/tmp", Model: sameName})
	if err != nil {
		t.Fatal(err)
	}
	if want := "You are Exact.\n\n<model>\nYou are powered by the model qwen/qwen4-35b-a3b (provider: openrouter).\n</model>\n\n<cwd>\n/tmp\n</cwd>"; custom != want {
		t.Fatalf("custom prompt =\n%q\nwant\n%q", custom, want)
	}

	without, err := BuildSystemPrompt(BuildSystemPromptOptions{Cwd: "/tmp"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(without, "<model>") {
		t.Fatalf("prompt without a model carries the section:\n%s", without)
	}
}
