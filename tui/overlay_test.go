package tui

// Port of src/tui.ts: overlay positioning and line compositing.
//
// The row/col percentage arithmetic is pinned against the reference's exact
// expression order, because floor() is not distributive over the two ways of
// writing the same percentage.

import "testing"

// D732: a row/col percentage is `floor(max * (percent/100))`, not
// `floor(max * percent / 100)`.
//
// Reference: pi v1.7.0 (fb0fe823), packages/tui/src/tui.ts:1421-1447.
// `const percent = parseFloat(match[1]) / 100; row = marginTop +
// Math.floor(maxRow * percent)`. Pier multiplied before dividing, which rounds
// differently whenever `maxRow * percent` is not exactly representable: 29% of
// 100 rows is 28 in the reference and 29 in the port, because 0.29 is a little
// below the decimal value while 100*29/100 lands exactly on 29.
//
// Test: TestOverlayPercentPositionMatchesTheReferenceOrder
func TestOverlayPercentPositionMatchesTheReferenceOrder(t *testing.T) {
	cases := []struct {
		name        string
		availHeight int
		overlayRows int
		rowPercent  string
		wantRow     int
		availWidth  int
		overlayCols int
		colPercent  string
		wantCol     int
		marginTop   int
		marginLeft  int
	}{
		{
			// maxRow = 100 - 0 = 100; floor(100 * 0.29) = 28.
			name: "29 percent of 100 rows", availHeight: 100, rowPercent: "29%", wantRow: 28,
		},
		{
			// maxRow = 50; floor(50 * 0.58) = 28.
			name: "58 percent of 50 rows", availHeight: 50, rowPercent: "58%", wantRow: 28,
		},
		{
			// maxRow = 90; floor(90 * 0.70) = 62.
			name: "70 percent of 90 rows", availHeight: 90, rowPercent: "70%", wantRow: 62,
		},
		{
			// maxRow = 125; floor(125 * 0.056) = 6.
			name: "5.6 percent of 125 rows", availHeight: 125, rowPercent: "5.6%", wantRow: 6,
		},
		{
			// The same for columns: maxCol = 100 - 0 = 100; floor(100*0.29) = 28.
			name: "29 percent of 100 cols", availWidth: 100, colPercent: "29%", wantCol: 28,
		},
		{
			// A plain half is exact either way, so it must not regress.
			name: "50 percent stays exact", availHeight: 100, rowPercent: "50%", wantRow: 50,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			termWidth, termHeight := 100, 100
			if testCase.availHeight > 0 {
				termHeight = testCase.availHeight
			}
			if testCase.availWidth > 0 {
				termWidth = testCase.availWidth
			}
			options := &OverlayOptions{
				RowPercent: testCase.rowPercent,
				ColPercent: testCase.colPercent,
				Margin:     OverlayMargin{Top: testCase.marginTop, Left: testCase.marginLeft},
			}
			// maxCol is (availWidth - width), and width defaults to min(80, avail).
			// Pin the width so the expected column is the documented one.
			if testCase.colPercent != "" {
				one := 1
				options.Width = &one
			}
			layout := resolveOverlayLayout(options, testCase.overlayRows, termWidth, termHeight)
			if testCase.rowPercent != "" && layout.Row != testCase.wantRow {
				t.Fatalf("RowPercent %q of %d rows = %d, want %d", testCase.rowPercent, termHeight, layout.Row, testCase.wantRow)
			}
			if testCase.colPercent != "" && layout.Col != testCase.wantCol {
				t.Fatalf("ColPercent %q of %d cols = %d, want %d", testCase.colPercent, termWidth, layout.Col, testCase.wantCol)
			}
		})
	}
}
