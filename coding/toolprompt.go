package coding

import (
	"strings"

	"github.com/dat267/pier/ai"
)

// Tool prompt contributions: the one-line snippet and guideline bullets each
// built-in tool contributes to the system prompt (upstream
// `*ToolSystemPromptContribution`, read by `_rebuildSystemPrompt` into
// `toolSnippets`/`toolGuidelines`). The shell and edit contributions already
// live beside their tool definitions; the rest are declared here.

// builtinToolPromptSnippets are the one-line prompt snippets keyed by tool name.
var builtinToolPromptSnippets = map[string]string{
	ToolNameRead:       "Read file contents",
	ToolNameBash:       BashToolSystemPromptContribution.Snippet,
	ToolNamePowerShell: PowerShellToolSystemPromptContribution.Snippet,
	ToolNameEdit:       EditToolSystemPromptContribution,
	ToolNameWrite:      "Create or overwrite files",
	ToolNameGrep:       "Search file contents for patterns (respects .gitignore)",
	ToolNameFind:       "Find files by glob pattern (respects .gitignore)",
	ToolNameLS:         "List directory contents",
}

// builtinToolPromptGuidelines are the prompt guideline bullets keyed by tool
// name.
var builtinToolPromptGuidelines = map[string][]string{
	ToolNameRead:       {"Use read to examine files instead of cat or sed."},
	ToolNameBash:       BashToolSystemPromptContribution.Guidelines,
	ToolNamePowerShell: PowerShellToolSystemPromptContribution.Guidelines,
	ToolNameEdit:       EditToolSystemPromptGuidelines,
	ToolNameWrite:      {"Use write only for new files or complete rewrites."},
}

// toolPromptContributions returns the snippet and guideline maps for every
// registered tool (upstream `_rebuildSystemPrompt`'s toolSnippets and
// toolGuidelines).
func (s *AgentSession) toolPromptContributions() (map[string]string, map[string][]string) {
	s.control.stateMu.Lock()
	defer s.control.stateMu.Unlock()
	snippets := map[string]string{}
	guidelines := map[string][]string{}
	for name := range s.control.Tools {
		entry := s.control.Tools[name]
		// The builtin tools carry their snippet and guideline bullets in the
		// maps below; a definition field wins when set, so registry tools like
		// the goal tools contribute through their definitions (upstream reads
		// only the definition).
		snippet := entry.PromptSnippet
		if snippet == "" {
			snippet = builtinToolPromptSnippets[name]
		}
		if snippet = normalizePromptSnippet(snippet); snippet != "" {
			snippets[name] = snippet
		}
		bullets := entry.PromptGuidelines
		if len(bullets) == 0 {
			bullets = builtinToolPromptGuidelines[name]
		}
		if bullets = normalizePromptGuidelines(bullets); len(bullets) > 0 {
			guidelines[name] = bullets
		}
	}
	return snippets, guidelines
}

// selectedRegistryTools deduplicates the requested names (first wins) and drops
// names that are not in the registry, preserving order (upstream
// `[...new Set(selectedTools)].filter((name) => registry.has(name))`).
func selectedRegistryTools(names []string, registry map[string]AgentToolDefinition) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		if _, ok := registry[name]; !ok {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// normalizePromptSnippet collapses a snippet to one line, as upstream
// _normalizePromptSnippet does: it replaces each CR/LF run with a space,
// collapses every whitespace run to one space, and trims. A snippet with a
// newline would otherwise break the `<tools>` list into an unbulleted line.
func normalizePromptSnippet(text string) string {
	if text == "" {
		return ""
	}
	text = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(text)
	// The whitespace class is JavaScript's `\s` (jsnum.Whitespace), which holds
	// U+FEFF and excludes U+0085, so the split uses the same set the reference's
	// regex does.
	return strings.Join(ai.JSSplitWhitespace(text), " ")
}

// normalizePromptGuidelines trims each guideline, drops the empty ones and
// keeps the first occurrence, as upstream _normalizePromptGuidelines does.
func normalizePromptGuidelines(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		trimmed := ai.JSTrim(item)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}
