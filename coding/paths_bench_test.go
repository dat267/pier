package coding

import (
	"fmt"
	"testing"
)

// sortCaseInsensitive must not be quadratic in collation calls: the keys are
// built once per name, as D257's tui path suggestions do.
func BenchmarkSortCaseInsensitive(b *testing.B) {
	names := make([]string, 500)
	for index := range names {
		names[index] = fmt.Sprintf("file-%d-%d.GO", (index*7919)%1000, index)
	}
	b.ReportAllocs()
	for b.Loop() {
		batch := append([]string(nil), names...)
		sortCaseInsensitive(batch)
	}
}
