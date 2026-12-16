package tui

import (
	"runtime"
	"slices"
	"strings"
	"testing"
)

const incrementalSample = `# Title

Intro paragraph with **bold**, ` + "`code`" + ` and a [link](https://example.com).

- item one
- item two

> a quote
> second line

` + "```go" + `
func main() {
	fmt.Println("hi")
}
` + "```" + `

| a | b |
| - | - |
| 1 | 2 |

Final paragraph that keeps growing.`

// TestMarkdownIncrementalMatchesFullRender feeds the sample one byte at a time
// (as streaming does) and requires the incrementally-rendered output to be
// byte-identical to a fresh render of every prefix.
func TestMarkdownIncrementalMatchesFullRender(t *testing.T) {
	theme := mdTestTheme()
	for _, width := range []int{20, 80} {
		incremental := NewMarkdown("", 1, 0, theme, nil, MarkdownOptions{})
		for n := 1; n <= len(incrementalSample); n++ {
			incremental.SetText(incrementalSample[:n])
			got := incremental.Render(width)

			fresh := NewMarkdown(incrementalSample[:n], 1, 0, theme, nil, MarkdownOptions{})
			want := fresh.Render(width)

			if !slices.Equal(got, want) {
				t.Fatalf("width %d prefix %d:\n got %q\nwant %q", width, n, got, want)
			}
		}
	}
}

// TestMarkdownStreamingReusesStablePrefix pins that appending to a rendered
// message only re-renders the changed tail, not every token.
func TestMarkdownStreamingReusesStablePrefix(t *testing.T) {
	theme := mdTestTheme()
	m := NewMarkdown(incrementalSample, 0, 0, theme, nil, MarkdownOptions{})
	m.Render(80)
	full := m.renderedTokens
	if full < 5 {
		t.Fatalf("first render rendered %d tokens, want the whole sample", full)
	}

	// The reuse cache must not depend on GC timing: force a collection between
	// the two renders (a live transcript lets the GC run at any frame).
	runtime.GC()
	runtime.GC()
	m.SetText(incrementalSample + " one more word")
	got := m.Render(80)
	if tail := m.renderedTokens - full; tail > 3 {
		t.Fatalf("append re-rendered %d tokens, want only the changed tail", tail)
	}
	want := NewMarkdown(incrementalSample+" one more word", 0, 0, theme, nil, MarkdownOptions{}).Render(80)
	if !slices.Equal(got, want) {
		t.Fatalf("append output drifted from a fresh render:\n got %q\nwant %q", got, want)
	}
}

// TestMarkdownStreamingIncrementalLexRendersTail streams a long message in
// chunks and requires the total block renders to stay near one full render:
// both the lex (markdown.LexFrom) and the line cache must carry the stable
// prefix forward, so a four-chunk stream costs about one render plus the new
// blocks rather than one full render per chunk.
func TestMarkdownStreamingIncrementalLexRendersTail(t *testing.T) {
	theme := mdTestTheme()
	var builder strings.Builder
	for range 400 {
		builder.WriteString("Paragraph with **bold** and `code` and a [link](https://example.com).\n\n")
	}
	message := builder.String()

	streamed := NewMarkdown("", 0, 0, theme, nil, MarkdownOptions{})
	var streamedLines []string
	for chunk := 1; chunk <= 4; chunk++ {
		streamed.SetText(message[:len(message)*chunk/4])
		streamedLines = streamed.Render(80)
	}

	fresh := NewMarkdown(message, 0, 0, theme, nil, MarkdownOptions{})
	freshLines := fresh.Render(80)
	if fresh.renderedTokens == 0 || !slices.Equal(streamedLines, freshLines) {
		t.Fatalf("streamed output differs from fresh render (tokens streamed=%d fresh=%d)",
			streamed.renderedTokens, fresh.renderedTokens)
	}
	if streamed.renderedTokens > fresh.renderedTokens+20 {
		t.Fatalf("streaming rendered %d blocks, want about one full render (%d)",
			streamed.renderedTokens, fresh.renderedTokens)
	}
}

// TestMarkdownStreamingDoesNotDriftFromFreshRender checks the exact output of a
// chunked stream against a single render of the final source.
func TestMarkdownStreamingDoesNotDriftFromFreshRender(t *testing.T) {
	theme := mdTestTheme()
	streamed := NewMarkdown("", 0, 0, theme, nil, MarkdownOptions{})
	for n := 1; n <= len(incrementalSample); n++ {
		streamed.SetText(incrementalSample[:n])
		if n%17 != 0 {
			continue
		}
		got := streamed.Render(80)
		fresh := NewMarkdown(incrementalSample[:n], 0, 0, theme, nil, MarkdownOptions{})
		want := fresh.Render(80)
		if !slices.Equal(got, want) {
			t.Fatalf("prefix %d: streamed output drifted from a fresh render", n)
		}
	}
}

// TestMarkdownResizeRerendersAtTheNewWidth pins that a width change re-wraps
// every block. The incremental cache holds block lines rendered at the old
// width; a render at a new width must not reuse them (it published old-width
// lines, which the terminal then truncated).
func TestMarkdownResizeRerendersAtTheNewWidth(t *testing.T) {
	theme := mdTestTheme()
	for _, widths := range [][2]int{{80, 40}, {40, 80}, {80, 33}, {33, 80}} {
		first, second := widths[0], widths[1]
		m := NewMarkdown(incrementalSample, 1, 0, theme, nil, MarkdownOptions{})
		m.Render(first)
		got := m.Render(second)

		fresh := NewMarkdown(incrementalSample, 1, 0, theme, nil, MarkdownOptions{})
		want := fresh.Render(second)
		if !slices.Equal(got, want) {
			t.Fatalf("width %d -> %d:\n got %q\nwant %q", first, second, got, want)
		}
		for _, line := range got {
			if VisibleWidth(line) > second {
				t.Fatalf("width %d -> %d: line wider than the frame: %q", first, second, line)
			}
		}
	}
}

// TestMarkdownTransformStreamingMatchesFreshRender covers the assistant path,
// which always installs a transform. The incremental cache may only be used
// when the transformed source still starts with the previous transformed
// source; output must equal a fresh render for every prefix even when the
// transform rewrites earlier text.
func TestMarkdownTransformStreamingMatchesFreshRender(t *testing.T) {
	theme := mdTestTheme()
	transforms := map[string]func(string, int) string{
		"identity": func(s string, _ int) string { return s },
		"prefix":   func(s string, _ int) string { return "> " + s },
		"replace": func(s string, _ int) string {
			return strings.Replace(s, "item", "ITEM", 1)
		},
		"uppercase-last-line": func(s string, _ int) string {
			index := strings.LastIndexByte(s, '\n')
			if index < 0 {
				return strings.ToUpper(s)
			}
			return s[:index+1] + strings.ToUpper(s[index+1:])
		},
	}
	for name, transform := range transforms {
		for width := range []int{40, 80} {
			streamed := NewMarkdown("", 1, 0, theme, nil, MarkdownOptions{Transform: transform})
			for n := 1; n <= len(incrementalSample); n++ {
				streamed.SetText(incrementalSample[:n])
				got := streamed.Render(width)
				fresh := NewMarkdown(incrementalSample[:n], 1, 0, theme, nil, MarkdownOptions{Transform: transform})
				want := fresh.Render(width)
				if !slices.Equal(got, want) {
					t.Fatalf("%s width %d prefix %d:\n got %q\nwant %q", name, width, n, got, want)
				}
			}
		}
	}
}

// TestMarkdownTransformStreamingReusesStablePrefix pins that a transform does
// not itself disable the incremental lex. Production assistant messages always
// supply one; rejecting reuse re-lexed the whole message per delta.
func TestMarkdownTransformStreamingReusesStablePrefix(t *testing.T) {
	theme := mdTestTheme()
	identity := func(s string, _ int) string { return s }
	m := NewMarkdown(incrementalSample, 0, 0, theme, nil, MarkdownOptions{Transform: identity})
	m.Render(80)
	full := m.renderedTokens
	if full < 5 {
		t.Fatalf("first render rendered %d tokens, want the whole sample", full)
	}
	m.SetText(incrementalSample + " one more word")
	got := m.Render(80)
	if tail := m.renderedTokens - full; tail > 3 {
		t.Fatalf("transform append re-rendered %d tokens, want only the changed tail", tail)
	}
	want := NewMarkdown(incrementalSample+" one more word", 0, 0, theme, nil, MarkdownOptions{Transform: identity}).Render(80)
	if !slices.Equal(got, want) {
		t.Fatalf("transform append output drifted from a fresh render:\n got %q\nwant %q", got, want)
	}
}

// pi v1.10.0 f42e28a06 (packages/tui/test/markdown.test.ts, "Streaming lex"):
// a block that looks finished can still change as the stream continues. The
// reference's incremental lex drifted on these shapes, so every prefix of each
// source must render as a fresh render does.
func TestMarkdownStreamingMatchesFreshRenderOnShapeChanges(t *testing.T) {
	theme := mdTestTheme()
	sources := []string{
		"See issue\n#12959 for details.",
		"- item\n+ plus",
		"text <a href=\"x\">link</a>",
		"<pre>\ncode",
		"See [foo].\n\n[foo]: /url",
		"para\n<!--\ncomment\n-->\n\nmore",
		"$$\nx\n$$",
		"a\r\nb\r\n# head",
	}
	for _, source := range sources {
		for step := 1; step <= 5; step++ {
			streamed := NewMarkdown("", 0, 0, theme, nil, MarkdownOptions{})
			for n := 0; n <= len(source); n += step {
				streamed.SetText(source[:n])
				got := streamed.Render(40)
				fresh := NewMarkdown(source[:n], 0, 0, theme, nil, MarkdownOptions{})
				want := fresh.Render(40)
				if !slices.Equal(got, want) {
					t.Fatalf("source %q step %d prefix %d: streamed output drifted:\n got %q\nwant %q",
						source, step, n, got, want)
				}
			}
		}
	}
}
