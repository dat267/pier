package highlight

import (
	"os"
	"strings"
	"testing"
)

// Same-workload benchmarks track the reproduced performance gap against pi
// v1.5.0 packages/coding-agent/src/utils/syntax-highlight.ts (M140).
func BenchmarkHighlightRepeatedHexText(b *testing.B) {
	code := strings.Repeat("0x", 4*1024) // 8 KiB
	b.ReportAllocs()
	for b.Loop() {
		if _, err := HighlightWith(code, "json", true); err != nil {
			b.Fatal(err)
		}
	}
}

// Compare the unchanged, unbatched scan loop with the optimized scanner in the
// same process to separate representative-workload regressions from CPU drift.
func BenchmarkIgnoredIllegalScanner(b *testing.B) {
	for _, tc := range []struct{ name, language, code string }{
		{"repeated", "json", strings.Repeat("0x", 4096)},
		{"json", "json", strings.Repeat(`{"key":"value","number":123},`, 256)},
		{"valid-json", "json", "[" + strings.TrimSuffix(strings.Repeat(`{"key":"value","number":123},`, 256), ",") + "]"},
		{"javascript", "javascript", strings.Repeat("const x = 42; // comment\n", 128)},
		{"python", "python", strings.Repeat("def run(x):\n    return x + 42 # comment\n", 128)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			original := languageWithoutIllegalBatch(b, tc.language)
			batched, err := getCompiledLanguage(tc.language)
			if err != nil {
				b.Fatal(err)
			}
			for _, variant := range []struct {
				name string
				lang *compiledLanguage
			}{{"unbatched", original}, {"batched", batched}} {
				b.Run(variant.name, func(b *testing.B) {
					_ = highlightWith(variant.lang, tc.code, true)
					b.ReportAllocs()
					for b.Loop() {
						_ = highlightWith(variant.lang, tc.code, true)
					}
				})
			}
		})
	}
}

func BenchmarkHighlightJSONDocument(b *testing.B) {
	code := strings.Repeat(`{"key":"value","number":123},`, 256) // 7.25 KiB
	b.ReportAllocs()
	for b.Loop() {
		if _, err := HighlightWith(code, "json", true); err != nil {
			b.Fatal(err)
		}
	}
}

// A long run with no matching rule made each dispatched candidate rescan the
// tail; the rejection budget bounds it (D351).
func BenchmarkHighlightRejectedRun(b *testing.B) {
	code := strings.Repeat("0x", 4*1024) // 8 KiB, no JavaScript rule matches
	b.ReportAllocs()
	for b.Loop() {
		if _, err := HighlightWith(code, "javascript", true); err != nil {
			b.Fatal(err)
		}
	}
}

// regexHeavyJavaScript is about 27 KiB of JavaScript dense in `/`, which every
// regexp guard and default-end mode sees (D521).
var regexHeavyJavaScript = strings.Repeat("const re = /ab+c/gi;\n"+
	"if (x.match(/^[a-z]\\d+$/)) { return y / 2 / z; }\n"+
	"s.replace(/\\s+/g, \" \").split(/,/);\n"+
	"function f(a, b) { return a / b; } // ratio\n"+
	"let t = `v ${a / 2}`;\n", 160)

func BenchmarkHighlightRegexHeavyJavaScript(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := HighlightWith(regexHeavyJavaScript, "javascript", true); err != nil {
			b.Fatal(err)
		}
	}
}

// XML drives more dispatch calls per byte than any other language: a tag walk
// opens a mode per name, attribute and string, and `<script>`/`<style>` add an
// auto-detected sublanguage. The baseline before D560 was 74.3-77.2 us (4.5-4.7
// MB/s, 794 allocations); the first-byte rejection, the lazily made callback
// maps and the per-rule prepared pattern brought it to 65.9-67.9 us (5.1-5.4
// MB/s, 672 allocations). Most of what remains is the sublanguage work and the
// token tree, not the dispatch (D560).
func BenchmarkHighlightXML(b *testing.B) {
	code, err := os.ReadFile("testdata/sample.xml")
	if err != nil {
		b.Skip(err)
	}
	text := string(code)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Highlight(text, "xml"); err != nil {
			b.Fatal(err)
		}
	}
}
