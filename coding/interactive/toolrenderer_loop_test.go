package interactive

import (
	"encoding/json"
	"strings"
	"testing"
)

// The loop tools are pier-only, so they have no reference renderer. Without one
// they fell through to the generic MCP frame, which showed the raw argument JSON.
// set_loop shows the interval and prompt; get_loop shows the state it read.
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
	call := renderCall("set_loop", args, theme)
	for _, want := range []string{"set_loop", "interval=5m", "prompt="} {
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
		Text: "Loop started (Every 5 minutes). /loop status shows it and /loop pause holds it.",
	}}}
	if got := renderResult("set_loop", scheduled, false, theme); !strings.Contains(got, "Every 5 minutes") {
		t.Errorf("a scheduled result lost its interval:\n%s", got)
	}

	// An error keeps its text, so a refused schedule is still readable.
	failed := &SortToolResultContent{
		IsError: true,
		Content: []ToolResultContent{{Type: "text", Text: "invalid interval"}},
	}
	if got := renderResult("set_loop", failed, false, theme); !strings.Contains(got, "invalid interval") {
		t.Errorf("an error lost its text: %q", got)
	}

}

// get_loop renders the state it read, not the raw result JSON in a foreign
// frame: the whole point of the call is what the state says.
func TestLoopGetRendererShowsTheState(t *testing.T) {
	theme := newRendererTestTheme(t)
	if got := renderCall("get_loop", nil, theme); !strings.Contains(got, "get_loop") {
		t.Errorf("the get_loop call shows nothing: %q", got)
	}
	state := &SortToolResultContent{Content: []ToolResultContent{{
		Type: "text",
		Text: "{\n \"prompt\": \"poll the deploy\",\n \"schedule\": \"Every 5 minutes\",\n \"paused\": true\n}",
	}}}
	if got := renderResult("get_loop", state, false, theme); !strings.Contains(got, "Every 5 minutes") || !strings.Contains(got, "paused") {
		t.Errorf("the get_loop result lost the state:\n%s", got)
	}
	empty := &SortToolResultContent{Content: []ToolResultContent{{Type: "text", Text: "null"}}}
	if got := renderResult("get_loop", empty, false, theme); !strings.Contains(got, "null") {
		t.Errorf("an unarmed loop reads %q, want null", got)
	}
}

// The renderers are registered, or the fallback frame returns.
func TestLoopToolsHaveRenderers(t *testing.T) {
	for _, name := range []string{"get_loop", "set_loop"} {
		if _, ok := builtinToolRenderers[name]; !ok {
			t.Errorf("%s has no built-in renderer, so it falls back to the MCP frame", name)
		}
	}
	names := BuiltinToolRendererNames()
	for _, want := range []string{"get_loop", "set_loop"} {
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
