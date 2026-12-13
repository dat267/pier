package tui

import (
	"fmt"
	"strconv"
	"testing"
)

// pi v1.10.0 c4c99adb (packages/tui/test/main-screen-render-bench.ts): a frame
// of a long transcript where only the bottom line changed. The reference
// measures 57 ms and 17 MB allocated per frame before the row-reuse change.

// discardTerminal accepts output without keeping it.
type discardTerminal struct{ width, height int }

func (t *discardTerminal) Start(func(string), func())     {}
func (t *discardTerminal) Stop()                          {}
func (t *discardTerminal) RestoreOnExit(string, string)   {}
func (t *discardTerminal) DrainInput(int, int) error      { return nil }
func (t *discardTerminal) Write(string)                   {}
func (t *discardTerminal) Columns() int                   { return t.width }
func (t *discardTerminal) Rows() int                      { return t.height }
func (t *discardTerminal) KittyProtocolActive() bool      { return false }
func (t *discardTerminal) MoveBy(int)                     {}
func (t *discardTerminal) HideCursor()                    {}
func (t *discardTerminal) ShowCursor()                    {}
func (t *discardTerminal) ClearLine()                     {}
func (t *discardTerminal) ClearFromCursor()               {}
func (t *discardTerminal) ClearScreen()                   {}
func (t *discardTerminal) SetTitle(string)                {}
func (t *discardTerminal) SetProgress(bool)               {}
func (t *discardTerminal) SetProgramStatus(ProgramStatus) {}

// tallTranscript renders a fixed transcript; only its last line changes.
type tallTranscript struct {
	lines    []string
	ticks    []string
	next     int
	revision uint64
}

func (t *tallTranscript) Invalidate() {}

func (t *tallTranscript) Render(width int) []string {
	t.lines[len(t.lines)-1] = t.ticks[t.next%len(t.ticks)]
	t.next++
	t.revision++
	// The container serves its cached frame until a content revision moves, as
	// a real component's mutation would.
	BumpContentRevision()
	return t.lines
}

// RenderVersion tells the container the slice is the same but rewritten.
func (t *tallTranscript) RenderVersion() (uint64, bool) { return t.revision, true }

func BenchmarkMainScreenFrame(b *testing.B) {
	for _, lineCount := range []int{1000, 50000} {
		b.Run(strconv.Itoa(lineCount), func(b *testing.B) {
			lines := make([]string, lineCount)
			for i := range lines {
				lines[i] = fmt.Sprintf("transcript line %d with some ordinary text to make it realistic", i)
			}
			ticks := make([]string, 1000)
			for i := range ticks {
				ticks[i] = "working " + strconv.Itoa(i)
			}
			transcript := &tallTranscript{lines: lines, ticks: ticks}
			screen := NewMainScreen(&discardTerminal{width: 100, height: 40}, false, "")
			screen.AddChild(transcript)
			screen.doRender()
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				screen.doRender()
			}
		})
	}
}
