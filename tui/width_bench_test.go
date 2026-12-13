package tui

import (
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
