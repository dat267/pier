package interactive

import (
	"encoding/json"
	"strings"
	"testing"
)

// The loop tool is pier-only, so it has no reference renderer. Without one it
// fell through to the generic MCP frame, which showed the raw argument JSON.
func TestLoopToolRenderers(t *testing.T) {
	theme := newRendererTestTheme(t)

	// The call shows the interval and the prompt, not the raw object.
	args, err := json.Marshal(map[string]any{
		"interval": "5m",
		"prompt":   "Tell the user the current time using the bash `date` command. This is the /loop tick.",
	})
	if err != nil {
		t.Fatal(err)
	}
	call := renderCall("loop", args, theme)
	for _, want := range []string{"loop", "interval=5m", "prompt="} {
		if !strings.Contains(call, want) {
			t.Errorf("loop call lacks %q:\n%s", want, call)
		}
	}
	flattened := strings.Join(strings.Fields(call), " ")
	if !strings.Contains(flattened, "This is the /loop tick.") {
		t.Errorf("loop cut the prompt, but shell and MCP never truncate:\n%s", call)
	}
	for _, unwanted := range []string{`"action"`, `{`, `}`} {
		if strings.Contains(call, unwanted) {
			t.Errorf("loop call still shows raw JSON (%q):\n%s", unwanted, call)
		}
	}

	// The result is the one sentence the tool answers with.
	scheduled := &SortToolResultContent{Content: []ToolResultContent{{
		Type: "text",
		Text: "Scheduled job 1 (Every 5 minutes). /loop list shows it and /loop stop cancels it.",
	}}}
	if got := renderResult("loop", scheduled, false, theme); !strings.Contains(got, "Every 5 minutes") {
		t.Errorf("a scheduled result lost its interval:\n%s", got)
	}

	// An error keeps its text, so a refused schedule is still readable.
	failed := &SortToolResultContent{
		IsError: true,
		Content: []ToolResultContent{{Type: "text", Text: "invalid interval"}},
	}
	if got := renderResult("loop", failed, false, theme); !strings.Contains(got, "invalid interval") {
		t.Errorf("an error lost its text: %q", got)
	}

}

// The renderers are registered, or the fallback frame returns.
func TestLoopToolsHaveRenderers(t *testing.T) {
	for _, name := range []string{"loop"} {
		if _, ok := builtinToolRenderers[name]; !ok {
			t.Errorf("%s has no built-in renderer, so it falls back to the MCP frame", name)
		}
	}
	names := BuiltinToolRendererNames()
	for _, want := range []string{"loop"} {
		found := false
		for _, name := range names {
			if name == want {
				found = true
			}
		}
		if !found {
			t.Errorf("%s is not listed by BuiltinToolRendererNames", want)
		}
	}
}
