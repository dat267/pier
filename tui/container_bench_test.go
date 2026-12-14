package tui

import (
	"strings"
	"testing"
)

func benchSkipChat(tools, outputLines int, skip bool) *Container {
	chat := &Container{SkipUnchangedChildren: skip}
	var sb strings.Builder
	for range outputLines {
		sb.WriteString("some tool output line with several words to wrap around the terminal width\n")
	}
	output := sb.String()
	for range tools {
		child := &countingVersioned{Container: &Container{}}
		box := NewBox(2, 1, func(value string) string { return "\x1b[48;2;1;1;1m" + value + "\x1b[0m" })
		box.AddChild(NewMouseRegion(NewText(output, 0, 0, nil), nil))
		child.Container.AddChild(box)
		chat.AddChild(child)
	}
	return chat
}

func BenchmarkChatWarmRender(b *testing.B) {
	for _, skip := range []bool{false, true} {
		name := "walk"
		if skip {
			name = "skip"
		}
		b.Run(name, func(b *testing.B) {
			chat := benchSkipChat(500, 40, skip)
			chat.Render(120)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				chat.Render(120)
			}
		})
	}
}
