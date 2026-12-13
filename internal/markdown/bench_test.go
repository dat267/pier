package markdown

import (
	"fmt"
	"strings"
	"testing"
)

func benchProse(lines int) string {
	return strings.Repeat("Let me work through this carefully, weighing the alternatives and checking the edge cases as I go.\n", lines)
}

func benchMixed(blocks int) string {
	return strings.Repeat("Here is the answer, with **emphasis** and `code` and a [link](https://example.com):\n\n- first point\n- second point\n\n```go\nfmt.Println(\"hi\")\n```\n", blocks)
}

func benchDoc(bytes int) string {
	var b strings.Builder
	for b.Len() < bytes {
		fmt.Fprintf(&b, "## Section %d\n\nSome prose with **bold**, *italic* and `inline code` and a [link](https://example.com).\n\n", b.Len())
		b.WriteString("- list item one\n- list item two\n\n")
		b.WriteString("```go\nfunc example() error {\n\tfor i := 0; i < 10; i++ {\n\t\tfmt.Println(i)\n\t}\n\treturn nil\n}\n```\n\n")
	}
	return b.String()
}

// benchContainers is nested lists, loose items, lazy continuations and quotes
// holding lists: the container tokenizers' (list.go, quote.go) workload.
func benchContainers(bytes int) string {
	var b strings.Builder
	for b.Len() < bytes {
		b.WriteString("- first item with a long line of prose that wraps the way an answer does\n  and a continuation line indented under it\n  - nested point one\n  - nested point two\n- second item\nlazy continuation of the second item\n\n")
		b.WriteString("1. step one\n2. step two\n\n   more detail for step two\n3. step three\n\n")
		b.WriteString("> quoted text that runs\n> over several lines\nwith a lazy line\n> - a list inside\n> - the quote\n\n")
	}
	return b.String()
}

func BenchmarkLexProse40(b *testing.B)  { benchmarkLex(b, benchProse(40)) }
func BenchmarkLexProse500(b *testing.B) { benchmarkLex(b, benchProse(500)) }
func BenchmarkLexMixed8(b *testing.B)   { benchmarkLex(b, benchMixed(8)) }
func BenchmarkLexDoc64KB(b *testing.B)  { benchmarkLex(b, benchDoc(64<<10)) }
func BenchmarkLexDoc256KB(b *testing.B) { benchmarkLex(b, benchDoc(256<<10)) }
func BenchmarkLexDoc1MB(b *testing.B)   { benchmarkLex(b, benchDoc(1<<20)) }

func BenchmarkLexContainers256KB(b *testing.B) { benchmarkLex(b, benchContainers(256<<10)) }

func benchmarkLex(b *testing.B, text string) {
	b.Helper()
	b.ReportAllocs()
	b.SetBytes(int64(len(text)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Lex(text)
	}
}

// BenchmarkInlineIsolated measures the inline stage alone on the same text.
func BenchmarkInlineIsolated(b *testing.B) {
	text := "Here is the answer, with **emphasis** and `code` and a [link](https://example.com):"
	b.ReportAllocs()

	for b.Loop() {
		_ = ParseInline(text)
	}
}

func BenchmarkRenderProse40(b *testing.B)  { benchmarkRender(b, benchProse(40)) }
func BenchmarkRenderProse500(b *testing.B) { benchmarkRender(b, benchProse(500)) }
func BenchmarkRenderMixed8(b *testing.B)   { benchmarkRender(b, benchMixed(8)) }
func BenchmarkRenderDoc64KB(b *testing.B)  { benchmarkRender(b, benchDoc(64<<10)) }
func BenchmarkRenderDoc256KB(b *testing.B) { benchmarkRender(b, benchDoc(256<<10)) }
func BenchmarkRenderDoc1MB(b *testing.B)   { benchmarkRender(b, benchDoc(1<<20)) }

func benchmarkRender(b *testing.B, text string) {
	b.ReportAllocs()
	b.SetBytes(int64(len(text)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = RenderSource(text, 80, NopStyle{})
	}
}

func benchmarkRenderANSI(b *testing.B, text string) {
	b.ReportAllocs()
	b.SetBytes(int64(len(text)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = RenderSource(text, 80, ansiStyle{})
	}
}

func BenchmarkRenderANSIProse40(b *testing.B)  { benchmarkRenderANSI(b, benchProse(40)) }
func BenchmarkRenderANSIProse500(b *testing.B) { benchmarkRenderANSI(b, benchProse(500)) }
func BenchmarkRenderANSIDoc1MB(b *testing.B)   { benchmarkRenderANSI(b, benchDoc(1<<20)) }
func BenchmarkRenderANSIMixed8(b *testing.B)   { benchmarkRenderANSI(b, benchMixed(8)) }

// BenchmarkVisibleWidthCJK measures the per-rune cell-width lookup that every
// wrapped line pays for. runeWidth resolves one East Asian kind per rune; looking
// it up twice cost a third of this benchmark's time (42.3 to 28.3 us per 4 KB).
func BenchmarkVisibleWidthCJK(b *testing.B) {
	var sb strings.Builder
	for len(sb.String()) < 4000 {
		sb.WriteString("漢字テスト 한국어 abc 123 ")
	}
	line := sb.String()
	b.SetBytes(int64(len(line)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchWidthSink = visibleWidth(line)
	}
}

var benchWidthSink int
