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

	// schedule shows the action, the interval and the prompt, not the raw object.
	args, err := json.Marshal(map[string]any{
		"action":    "schedule",
		"interval":  "5m",
		"prompt":    "Tell the user the current time using the bash `date` command. This is the /loop tick.",
		"recurring": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	call := renderCall("loop", args, theme)
	for _, want := range []string{"loop", "schedule", "interval=5m", "prompt="} {
		if !strings.Contains(call, want) {
			t.Errorf("loop schedule call lacks %q:\n%s", want, call)
		}
	}
	flattened := strings.Join(strings.Fields(call), " ")
	if !strings.Contains(flattened, "This is the /loop tick.") {
		t.Errorf("loop schedule cut the prompt, but shell and MCP never truncate:\n%s", call)
	}
	for _, unwanted := range []string{`"action"`, `{`, `}`} {
		if strings.Contains(call, unwanted) {
			t.Errorf("loop schedule call still shows raw JSON (%q):\n%s", unwanted, call)
		}
	}

	// A one-shot job says so; a recurring one does not repeat the default.
	once, err := json.Marshal(map[string]any{
		"action": "schedule", "interval": "1d", "prompt": "remind me", "recurring": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := renderCall("loop", once, theme); !strings.Contains(got, "once") {
		t.Errorf("a one-shot job is not labelled:\n%s", got)
	}
	recurring, err := json.Marshal(map[string]any{
		"action": "schedule", "interval": "1d", "prompt": "remind me", "recurring": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := renderCall("loop", recurring, theme); strings.Contains(got, "once") {
		t.Errorf("a recurring job is labelled one-shot:\n%s", got)
	}

	// cancel names the job.
	cancelArgs, err := json.Marshal(map[string]any{"action": "cancel", "id": "3"})
	if err != nil {
		t.Fatal(err)
	}
	if got := renderCall("loop", cancelArgs, theme); !strings.Contains(got, "job 3") {
		t.Errorf("loop cancel does not name the job:\n%s", got)
	}

	// list: the call names the action; the result is the job rows.
	if got := strings.TrimSpace(renderCall("loop", json.RawMessage(`{"action":"list"}`), theme)); !strings.Contains(got, "list") {
		t.Errorf("loop list call = %q", got)
	}
	listed := &SortToolResultContent{Content: []ToolResultContent{{
		Type: "text",
		Text: "1 — Every 5 minutes (recurring), next run 2026-11-25T05:08:00+07:00: tell the time",
	}}}
	rows := renderResult("loop", listed, false, theme)
	if !strings.Contains(rows, "Every 5 minutes") || !strings.Contains(rows, "tell the time") {
		t.Errorf("loop list result lost the job:\n%s", rows)
	}
	if strings.HasPrefix(rows, "\n") {
		t.Errorf("loop list result starts with a blank line:\n%q", rows)
	}
	if lines := strings.Split(strings.TrimRight(rows, " \n"), "\n"); len(lines) != 1 {
		t.Errorf("one job rendered as %d lines, want one:\n%s", len(lines), rows)
	}
	if strings.Contains(rows, "T05:08:00") {
		t.Errorf("loop list still shows the raw next-run timestamp:\n%s", rows)
	}

	// An error keeps its text, so a refused schedule is still readable.
	failed := &SortToolResultContent{
		IsError: true,
		Content: []ToolResultContent{{Type: "text", Text: "invalid interval"}},
	}
	if got := renderResult("loop", failed, false, theme); !strings.Contains(got, "invalid interval") {
		t.Errorf("an error lost its text: %q", got)
	}

	// pace shows the delay; stop says so.
	pace, err := json.Marshal(map[string]any{"action": "pace", "delay_seconds": 270.0})
	if err != nil {
		t.Fatal(err)
	}
	if got := renderCall("loop", pace, theme); !strings.Contains(got, "4 minutes") {
		t.Errorf("loop pace does not show the delay:\n%s", got)
	}
	// A delay too large for time.Duration must show its real size, not the
	// wrapped nanosecond count (the tool clamps it; the frame shows what was asked).
	huge, err := json.Marshal(map[string]any{"action": "pace", "delay_seconds": 1e12})
	if err != nil {
		t.Fatal(err)
	}
	if got := renderCall("loop", huge, theme); !strings.Contains(got, "16666666666 minutes") {
		t.Errorf("an enormous delay rendered wrongly:\n%s", got)
	}
	stop, err := json.Marshal(map[string]any{"action": "stop"})
	if err != nil {
		t.Fatal(err)
	}
	if got := renderCall("loop", stop, theme); !strings.Contains(got, "stop") {
		t.Errorf("a stop does not say so:\n%s", got)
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
