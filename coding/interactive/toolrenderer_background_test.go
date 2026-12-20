package interactive

import (
	"strings"
	"testing"
)

// D871: the background management tools are pier-only, so they need their own
// transcript renderers instead of the raw-JSON fallback. Calls show the handle,
// and get results show task rows or one task's output rather than JSON.
func TestBackgroundToolRenderers(t *testing.T) {
	theme := newRendererTestTheme(t)

	// Call headers never dump the argument object.
	if got := renderCall("get_background_task", nil, theme); !strings.Contains(got, "get_background_task") || strings.Contains(got, "{") {
		t.Fatalf("get_background_task list call = %q", got)
	}
	if got := renderCall("get_background_task", []byte(`{"handle":"bg-1a2b3c"}`), theme); !strings.Contains(got, "get_background_task") || !strings.Contains(got, "bg-1a2b3c") || strings.Contains(got, `"handle"`) {
		t.Fatalf("get_background_task detail call = %q", got)
	}
	if got := renderCall("cancel_background_task", []byte(`{"handle":"bg-1a2b3c"}`), theme); !strings.Contains(got, "cancel_background_task") || !strings.Contains(got, "bg-1a2b3c") || strings.Contains(got, `"handle"`) {
		t.Fatalf("cancel_background_task call = %q", got)
	}

	// A list renders readable rows with elapsed time and output path.
	list := textResult(`[{"handle":"bg-1a2b3c","toolCallId":"c1","toolName":"bash","outputPath":"/tmp/one.log","startedAt":"2026-12-20T21:23:40Z","elapsedMs":65000},{"handle":"bg-2","toolCallId":"c2","toolName":"github_search","startedAt":"2026-12-20T21:23:40Z","elapsedMs":500}]`)
	got := renderResult("get_background_task", list, false, theme)
	for _, want := range []string{"bg-1a2b3c", "(bash)", "running for 1m 5s", "/tmp/one.log", "bg-2", "(github_search)", "running for 0.5s"} {
		if !strings.Contains(got, want) {
			t.Errorf("list result lacks %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{`"handle"`, `"elapsedMs"`, `"outputPath"`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("list result still shows raw JSON (%q):\n%s", unwanted, got)
		}
	}
	if got := renderResult("get_background_task", textResult(`[]`), false, theme); !strings.Contains(got, "No background tasks running.") {
		t.Fatalf("empty list result = %q", got)
	}

	// A detail result shows metadata, the output path and the current output.
	detail := textResult(`{"handle":"bg-1a2b3c","toolCallId":"c1","toolName":"bash","outputPath":"/tmp/one.log","startedAt":"2026-12-20T21:23:40Z","elapsedMs":36200,"output":"line one\nline two"}`)
	got = renderResult("get_background_task", detail, false, theme)
	for _, want := range []string{"bg-1a2b3c", "(bash)", "running for 36.2s", "/tmp/one.log", "line one", "line two"} {
		if !strings.Contains(got, want) {
			t.Errorf("detail result lacks %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{`"handle"`, `"output"`, `"startedAt"`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("detail result still shows raw JSON (%q):\n%s", unwanted, got)
		}
	}
	emptyOutput := textResult(`{"handle":"bg-1","toolName":"bash","elapsedMs":1000,"output":""}`)
	if got := renderResult("get_background_task", emptyOutput, false, theme); !strings.Contains(got, "(no output yet)") {
		t.Fatalf("empty output detail = %q", got)
	}

	// Errors and the cancel confirmation stay plain sentences.
	failed := &SortToolResultContent{IsError: true, Content: []ToolResultContent{{Type: "text", Text: `No running background task with handle "bg-x".`}}}
	if got := renderResult("get_background_task", failed, false, theme); !strings.Contains(got, "No running background task") {
		t.Fatalf("error result = %q", got)
	}
	cancelled := textResult("Cancellation requested for background call bg-1a2b3c. Its completion notice will arrive when it stops.")
	if got := renderResult("cancel_background_task", cancelled, false, theme); !strings.Contains(got, "Cancellation requested for background call bg-1a2b3c") {
		t.Fatalf("cancel result = %q", got)
	}

	// Tool names and output text come from untrusted tools, so the renderer
	// strips terminal controls before drawing them.
	untrusted := textResult(`[{"handle":"bg-\u001b[31mred","toolName":"tool\u001b[2J","outputPath":"/tmp/\u001b]0;title\u0007x.log","elapsedMs":1000}]`)
	got = renderResult("get_background_task", untrusted, false, theme)
	if strings.ContainsRune(got, '\x1b') || strings.ContainsRune(got, '\x07') {
		t.Fatalf("untrusted task fields reached the frame: %q", got)
	}
}

// The renderers must be registered, or the generic fallback shows raw JSON.
func TestBackgroundToolsHaveRenderers(t *testing.T) {
	for _, name := range []string{"get_background_task", "cancel_background_task"} {
		if _, ok := builtinToolRenderers[name]; !ok {
			t.Errorf("%s has no built-in renderer, so it falls back to raw JSON", name)
		}
	}
	names := BuiltinToolRendererNames()
	for _, want := range []string{"get_background_task", "cancel_background_task"} {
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
