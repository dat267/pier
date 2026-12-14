package tui

import (
	"strings"
	"testing"
)

func BenchmarkStdinBufferChunkedPaste(b *testing.B) {
	const chunkSize = 128
	payload := strings.Repeat("x", 64*1024+118)
	input := bracketedPasteStart + payload + bracketedPasteEnd
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	for b.Loop() {
		var got string
		buffer := NewStdinBuffer(StdinBufferOptions{})
		buffer.OnPaste = func(content string) { got = content }
		for offset := 0; offset < len(input); offset += chunkSize {
			end := min(offset+chunkSize, len(input))
			buffer.ProcessString(input[offset:end])
		}
		if len(got) != len(payload) {
			b.Fatalf("pasted content length = %d, want %d", len(got), len(payload))
		}
	}
}
