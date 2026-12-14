package tui

import "testing"

func BenchmarkBoxWarmRender(b *testing.B) {
	box := makeWarmBox(50)
	box.Render(80)

	for b.Loop() {
		_ = box.Render(80)
	}
}
