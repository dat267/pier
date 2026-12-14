package interactive

import (
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/tui"
)

// Isolate one live clock-row update while replacement work remains pending.
func BenchmarkPendingToolClockOwner(b *testing.B) {
	InitTheme("dark", false)
	oldNow := shellNow
	defer func() { shellNow = oldNow }()
	now := int64(1000)
	shellNow = func() time.Time { return time.UnixMilli(now) }
	c := NewToolExecutionComponent("bash", "call", map[string]any{"command": "output"}, ToolExecutionOptions{}, WithBuiltInRenderers("bash", nil), nil, "/tmp")
	var work func() func()
	c.SetResultPreparation(&tui.MarkdownPreparation{Submit: func(run func() func()) bool { work = run; return true }})
	c.MarkExecutionStarted()
	c.SetExpanded(true)
	result := &SortToolResultContent{Content: []ToolResultContent{{Type: "text", Text: strings.Repeat("plain output with words and spaces\n", 30000)}}}
	c.UpdateResult(result, true)
	c.Render(80)
	work()()
	c.Render(80)
	c.UpdateResult(result, true)
	c.Render(80)
	b.ReportAllocs()

	for b.Loop() {
		now += 100
		c.AnimationTick()
		c.Render(80)
	}
}

func BenchmarkToolAnimationTick(b *testing.B) {
	SetRegisteredThemes(nil)
	InitTheme("dark", false)
	var sb strings.Builder
	for range 2000 {
		sb.WriteString("some tool output line with several words to wrap around the terminal width\n")
	}
	output := sb.String()
	for _, mode := range []string{"invalidate", "tick"} {
		b.Run(mode, func(b *testing.B) {
			component := NewToolExecutionComponent("read", "call-1", map[string]any{"file": "x"}, ToolExecutionOptions{}, skipTestDefinition(), nil, "/tmp")
			component.MarkExecutionStarted()
			component.SetArgsComplete()
			component.UpdateResult(skipTextResult(output), true)
			component.Render(120)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if mode == "tick" {
					component.AnimationTick()
				} else {
					component.Invalidate()
				}
				_ = component.Render(120)
			}
		})
	}
}

func BenchmarkBashToolAnimationTick(b *testing.B) {
	SetRegisteredThemes(nil)
	InitTheme("dark", false)
	var sb strings.Builder
	for range 2000 {
		sb.WriteString("some tool output line with several words to wrap around the terminal width\n")
	}
	output := sb.String()
	def := CreateShellRenderers("$")
	for _, mode := range []string{"invalidate", "tick"} {
		b.Run(mode, func(b *testing.B) {
			component := NewToolExecutionComponent("bash", "call-1", map[string]any{"command": "ls"}, ToolExecutionOptions{}, &def, nil, "/tmp")
			component.MarkExecutionStarted()
			component.SetArgsComplete()
			component.UpdateResult(skipTextResult(output), true)
			component.Render(120)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if mode == "tick" {
					component.AnimationTick()
				} else {
					component.Invalidate()
				}
				_ = component.Render(120)
			}
		})
	}
}
