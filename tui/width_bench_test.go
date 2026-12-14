package tui

import (
	"fmt"
	"strings"
	"testing"
)

// pi v1.10.0 70c123c53 (packages/tui/src/utils.ts): the reference measured
// wrap, truncate and compositing over repeated Russian and Latin paragraphs
// after making standalone characters skip Intl.Segmenter. Go has no
// Intl.Segmenter; this measures the port's grouper on the same shapes.
func BenchmarkScanGraphemes(b *testing.B) {
	paragraphs := map[string]string{
		"cyrillic":  strings.Repeat("Съешь же ещё этих мягких французских булок, да выпей чаю. ", 20),
		"greek":     strings.Repeat("Ξεσκεπάζω την ψυχοφθόρα βδελυγμία. ", 20),
		"latin":     strings.Repeat("The quick brown fox jumps over the lazy dog, again and again. ", 20),
		"combining": strings.Repeat("e\u0301a\u0300o\u0308 cyrillic и\u0306 with marks. ", 20),
	}
	for _, name := range []string{"cyrillic", "greek", "latin", "combining"} {
		text := paragraphs[name]
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				count := 0
				scanGraphemes(text, func(string) bool { count++; return true })
			}
		})
	}
}

// styledWidthProbeLine builds the kind of line the render pipeline measures by
// the thousand (a styled tool-output row) with a distinct key per iteration,
// so the width memo — 512 entries, far fewer than a real frame touches —
// cannot answer and the measured path is the one a large transcript keeps the
// cache in.
func styledWidthProbeLine(index int) string {
	return fmt.Sprintf("\x1b[38;2;138;190;183mok  github.com/dat267/pier/coding  0.12s (line %d)\x1b[39m", index)
}

// BenchmarkVisibleWidthStyledLineMiss measures the D164 short-circuit: a styled
// line is stripped, and printable-ASCII content answers with its byte count
// instead of a grapheme walk.
func BenchmarkVisibleWidthStyledLineMiss(b *testing.B) {
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		VisibleWidth(styledWidthProbeLine(i))
	}
}

// BenchmarkVisibleWidthStyledLineGraphemeWalk is the same line measured through
// the walk the short-circuit replaces (segmentGraphemes allocates one string
// header per byte, graphemeWidth decodes and range-searches per character). It
// skips the memo, so it understates the old cost rather than overstating it.
func BenchmarkVisibleWidthStyledLineGraphemeWalk(b *testing.B) {
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		clean := StripTerminalSequences(styledWidthProbeLine(i))
		total := 0
		for _, segment := range segmentGraphemes(clean) {
			total += graphemeWidth(segment)
		}
		if total == 0 {
			b.Fatal("probe line measured zero wide")
		}
	}
}
