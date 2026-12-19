package interactive

import (
	"strconv"
	"strings"
	"testing"
)

// Reference: pi v1.5.2 core/tools/renderers/write.ts clears the streaming cache
// for a complete call and lets the component's CodeHighlighter memo serve
// repeated renders, so an unchanged complete call is highlighted once. The port
// rebuilt the whole cache on every render, which cost 31 ms per frame for a
// 2000-line write.
func TestWriteCallReusesTheHighlightCacheForCompleteArgs(t *testing.T) {
	InitTheme("dark", false)
	theme := ActiveTheme().concrete()
	args := map[string]any{"file_path": "/tmp/proj/a.go", "content": "package a\n"}
	context := &ToolRenderContext{Cwd: "/tmp/proj", ArgsComplete: true}
	component, ok := writeRenderers.RenderCall(args, theme, context).(*writeCallComponent)
	if !ok {
		t.Fatal("render call did not return a write component")
	}
	if component.cache == nil {
		t.Fatal("complete call has no highlight cache")
	}
	cache := component.cache
	context.LastComponent = component
	updated, ok := writeRenderers.RenderCall(args, theme, context).(*writeCallComponent)
	if !ok {
		t.Fatal("second render call did not return a write component")
	}
	if updated != component || updated.cache != cache {
		t.Fatal("unchanged complete call did not reuse the component and its highlighting")
	}
}

// Reference: pi v1.5.2 theme.ts CodeHighlighter compares the global theme before
// reusing a result, so a theme switch re-highlights. The reuse added for the
// complete-args path must check the theme for the same reason.
func TestWriteCallRebuildsHighlightAfterAThemeChange(t *testing.T) {
	InitTheme("dark", false)
	args := map[string]any{"file_path": "/tmp/proj/a.go", "content": "package a\n"}
	context := &ToolRenderContext{Cwd: "/tmp/proj", ArgsComplete: true}
	component, ok := writeRenderers.RenderCall(args, ActiveTheme().concrete(), context).(*writeCallComponent)
	if !ok {
		t.Fatal("render call did not return a write component")
	}
	cache := component.cache
	InitTheme("light", false)
	context.LastComponent = component
	writeRenderers.RenderCall(args, ActiveTheme().concrete(), context)
	if component.cache == cache {
		t.Fatal("theme change reused highlighting from the previous theme")
	}
}

// BenchmarkWriteCallCompleteArgs renders an unchanged 2000-line complete write
// call through the same component, the way the transcript re-renders it for a
// result delta or an expand toggle.
func BenchmarkWriteCallCompleteArgs(b *testing.B) {
	InitTheme("dark", false)
	var builder strings.Builder
	for i := range 2000 {
		builder.WriteString("func value")
		builder.WriteString(strconv.Itoa(i))
		builder.WriteString("() int { return ")
		builder.WriteString(strconv.Itoa(i))
		builder.WriteString(" }\n")
	}
	args := map[string]any{"file_path": "/tmp/proj/big.go", "content": builder.String()}
	theme := ActiveTheme().concrete()
	context := &ToolRenderContext{Cwd: "/tmp/proj", ArgsComplete: true, Expanded: true}
	context.LastComponent = writeRenderers.RenderCall(args, theme, context)

	for b.Loop() {
		args2 := map[string]any{"file_path": args["file_path"], "content": args["content"]}
		context.LastComponent = writeRenderers.RenderCall(args2, theme, context)
	}
}

// The streaming path re-highlights only the first 50 lines on each delta, so a
// theme switch between two deltas leaves every line past that prefix colored for
// the previous theme. The complete-args path already checks the theme
// (TestWriteCallRebuildsHighlightAfterAThemeChange); the incremental path must
// too. Reference: pi v1.7.0 (fb0fe823) core/tools/renderers/write.ts holds no
// cross-frame highlight cache, so every render reads the current theme; the
// cache is pier's (D238). D680.
func TestWriteCallStreamingRebuildsHighlightAfterAThemeChange(t *testing.T) {
	InitTheme("dark", false)
	var builder strings.Builder
	// More than writePartialFullHighlightLines, so the tail is not re-highlighted
	// by the streaming prefix pass.
	for i := range 60 {
		builder.WriteString("func value")
		builder.WriteString(strconv.Itoa(i))
		builder.WriteString("() int { return ")
		builder.WriteString(strconv.Itoa(i))
		builder.WriteString(" }\n")
	}
	base := builder.String()
	tail := 55

	context := &ToolRenderContext{Cwd: "/tmp/proj", ArgsComplete: false}
	args := map[string]any{"file_path": "/tmp/proj/a.go", "content": base}
	component, ok := writeRenderers.RenderCall(args, ActiveTheme().concrete(), context).(*writeCallComponent)
	if !ok {
		t.Fatal("render call did not return a write component")
	}
	context.LastComponent = component
	darkTail := component.cache.highlightedLines[tail]

	InitTheme("light", false)
	grown := base + "func extra() {}\n"
	args2 := map[string]any{"file_path": "/tmp/proj/a.go", "content": grown}
	updated, ok := writeRenderers.RenderCall(args2, ActiveTheme().concrete(), context).(*writeCallComponent)
	if !ok {
		t.Fatal("second render call did not return a write component")
	}

	want := rebuildWriteHighlightCacheFull("/tmp/proj/a.go", true, grown)
	if got := updated.cache.highlightedLines[tail]; got != want.highlightedLines[tail] {
		t.Fatalf("line %d kept the previous theme's coloring after a theme switch:\n got %q\nwant %q", tail, got, want.highlightedLines[tail])
	}
	if updated.cache.highlightedLines[tail] == darkTail {
		t.Fatalf("line %d was not re-highlighted for the new theme", tail)
	}
}

// Reference: pi v1.10.0 (23b38e60d) core/tools/renderers/write.ts clears the
// streaming cache when args become complete, so the complete call highlights the
// whole file again instead of keeping line-by-line incremental output.
func TestWriteCallCompleteRebuildsIncrementalHighlight(t *testing.T) {
	InitTheme("dark", false)
	theme := ActiveTheme().concrete()
	var prefix strings.Builder
	prefix.WriteString("/*\n")
	for i := range 54 {
		prefix.WriteString(" * block comment line ")
		prefix.WriteString(strconv.Itoa(i))
		prefix.WriteString("\n")
	}
	final := prefix.String() + " * block comment tail\n"
	context := &ToolRenderContext{Cwd: "/tmp/proj"}
	partialArgs := map[string]any{"file_path": "/tmp/proj/a.js", "content": prefix.String()}
	component, ok := writeRenderers.RenderCall(partialArgs, theme, context).(*writeCallComponent)
	if !ok {
		t.Fatal("streaming call did not return a write component")
	}
	context.LastComponent = component
	grown := map[string]any{"file_path": "/tmp/proj/a.js", "content": final}
	component, ok = writeRenderers.RenderCall(grown, theme, context).(*writeCallComponent)
	if !ok {
		t.Fatal("grown call did not return a write component")
	}
	context.LastComponent = component
	complete := &ToolRenderContext{Cwd: "/tmp/proj", ArgsComplete: true, LastComponent: component}
	updated, ok := writeRenderers.RenderCall(grown, theme, complete).(*writeCallComponent)
	if !ok {
		t.Fatal("complete call did not return a write component")
	}
	want := rebuildWriteHighlightCacheFull("/tmp/proj/a.js", true, final)
	last := len(want.highlightedLines) - 2
	if !strings.Contains(want.normalizedLines[last], "block comment tail") {
		t.Fatalf("fixture tail line = %q", want.normalizedLines[last])
	}
	if got := updated.cache.highlightedLines[last]; got != want.highlightedLines[last] {
		t.Fatalf("complete call kept incremental highlighting:\n got %q\nwant %q", got, want.highlightedLines[last])
	}
}

// Reference: pi v1.10.0 (23b38e60d) core/tools/renderers/write.ts formatWriteCall
// uses str(args?.file_path ?? args?.path): a present non-string path is null and
// renders invalidArgText, not the empty-path ellipsis.
func TestWriteCallInvalidPathRendersInvalidArg(t *testing.T) {
	theme := newRendererTestTheme(t)
	component := writeRenderers.RenderCall(map[string]any{"path": 42, "content": "hello\n"}, theme, &ToolRenderContext{Cwd: "/tmp"})
	got := stripAnsiEscapes(strings.Join(component.Render(80), "\n"))
	if !strings.Contains(got, "[invalid arg]") {
		t.Fatalf("write header = %q, want invalid arg for non-string path", got)
	}
}
