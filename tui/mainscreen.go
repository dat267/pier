package tui

import (
	"errors"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of src/tui-main-screen.ts: the differential renderer that writes into
// the terminal's main screen and scrollback.
//
// Divergences: the surrogate-pair-aware 1 MiB chunking becomes rune-aware (Go
// strings are UTF-8); the over-wide-line path writes the crash log and reports
// through OnRenderError instead of throwing (D503); the debug render dumps gated
// on PI_TUI_DEBUG are omitted.

const maxRenderWriteChars = 1024 * 1024

// BoundedTerminalWriter streams terminal output in bounded chunks.
type BoundedTerminalWriter struct {
	buffer       strings.Builder
	writtenChars int
	write        func(data string)
}

// NewBoundedTerminalWriter creates a writer over the given sink.
func NewBoundedTerminalWriter(write func(data string)) *BoundedTerminalWriter {
	return &BoundedTerminalWriter{write: write}
}

// Append appends terminal data, flushing full chunks as needed.
func (w *BoundedTerminalWriter) Append(value string) {
	offset := 0
	for offset < len(value) {
		capacity := maxRenderWriteChars - w.buffer.Len()
		if capacity == 0 {
			w.Flush()
			continue
		}

		end := len(value)
		if offset+capacity < end {
			end = offset + capacity
			// Do not split a rune. Bytes with no start byte in the chunk (invalid
			// UTF-8) cannot be rune-aligned, so write the full chunk to make progress.
			boundary := end
			for boundary > offset && !utf8StartByte(value[boundary]) {
				boundary--
			}
			if boundary > offset {
				end = boundary
			}
		}

		w.buffer.WriteString(value[offset:end])
		offset = end
		if w.buffer.Len() == maxRenderWriteChars {
			w.Flush()
		}
	}
}

// Flush writes the current chunk.
func (w *BoundedTerminalWriter) Flush() {
	if w.buffer.Len() == 0 {
		return
	}
	data := w.buffer.String()
	w.write(data)
	w.writtenChars += len(data)
	w.buffer.Reset()
}

// Len returns the number of characters written plus buffered.
func (w *BoundedTerminalWriter) Len() int { return w.writtenChars + w.buffer.Len() }

// utf8StartByte reports whether b starts a UTF-8 rune.
func utf8StartByte(b byte) bool { return b&0xC0 != 0x80 }

type kittyImageHeader struct {
	IDs  []int
	Rows int
}

// kittyImageIDMax is the largest kitty image id (a uint32). It is typed int64
// so the bound comparison works where int is 32 bits; ids above int's range
// are rejected by the intValue round-trip check.
const kittyImageIDMax = int64(0xffffffff)

func parseKittyImageHeader(line string) (kittyImageHeader, bool) {
	sequenceStart := strings.Index(line, kittyPrefix)
	if sequenceStart == -1 {
		return kittyImageHeader{}, false
	}
	paramsStart := sequenceStart + len(kittyPrefix)
	paramsEnd := strings.IndexByte(line[paramsStart:], ';')
	if paramsEnd == -1 {
		return kittyImageHeader{}, false
	}
	paramsEnd += paramsStart

	header := kittyImageHeader{Rows: 1}
	for param := range strings.SplitSeq(line[paramsStart:paramsEnd], ",") {
		key, value, ok := strings.Cut(param, "=")
		if !ok {
			continue
		}
		// JS split("=", 2) keeps only the text before a second "=".
		if index := strings.IndexByte(value, '='); index >= 0 {
			value = value[:index]
		}
		numberValue, finite := jsnum.Number(value)
		if !finite || numberValue <= 0 || numberValue > float64(kittyImageIDMax) || math.Trunc(numberValue) != numberValue {
			continue
		}
		intValue := int(numberValue)
		if int64(intValue) != int64(numberValue) {
			continue
		}
		switch key {
		case "i":
			header.IDs = append(header.IDs, intValue)
		case "r":
			header.Rows = intValue
		}
	}
	return header, true
}

func extractKittyImageIDs(line string) []int {
	header, ok := parseKittyImageHeader(line)
	if !ok {
		return nil
	}
	return header.IDs
}

func extractKittyImageRows(line string) int {
	header, ok := parseKittyImageHeader(line)
	if !ok {
		return 1
	}
	return header.Rows
}

// redrawLine stands for a row whose terminal content is unknown: no rendered
// line equals it, so the next frame redraws the row (pi v1.10.0 c4c99adbc).
const redrawLine = "\x1b_pi:redraw\x07"

// DeleteKittyImage builds the escape that deletes a placed image.
func DeleteKittyImage(imageID int) string {
	return "\x1b_Ga=d,d=I,i=" + strconv.Itoa(imageID) + ",q=2\x1b\\"
}

func isTermuxSession() bool { return os.Getenv("TERMUX_VERSION") != "" }

// MainScreenRenderState is the captured differential-render state.
type MainScreenRenderState struct {
	PreviousLines       []string
	PreviousWidth       int
	PreviousHeight      int
	CursorRow           int
	HardwareCursorRow   int
	MaxLinesRendered    int
	PreviousViewportTop int
}

// MainScreen renders into the terminal's main screen and scrollback.
type MainScreen struct {
	*Renderer

	previousLines []string
	// previousRawLines is the component output previousLines was made from;
	// prepareFrame reuses a row whose raw line is unchanged.
	previousRawLines []string
	// rawScratch backs previousRawLines. The container rewrites its frame cache
	// in place, so the raw lines must be copied to learn what changed: the
	// previous frame's slice would otherwise already hold this frame's text.
	rawScratch            []string
	previousPureRows      int
	previousKittyRows     map[int]bool
	previousKittyImageIDs []int
	previousWidth         int
	previousHeight        int
	cursorRow             int
	hardwareCursorRow     int
	maxLinesRendered      int
	previousViewportTop   int

	// OnRenderError is called when a rendered line exceeds the terminal width;
	// upstream throws after writing the crash log.
	OnRenderError func(err error)
}

// NewMainScreen creates the main-screen renderer.
func NewMainScreen(terminal Terminal, showHardwareCursor bool, logDirectory string) *MainScreen {
	screen := &MainScreen{
		Renderer:          NewRenderer(terminal),
		previousKittyRows: map[int]bool{},
	}
	screen.OnShowHardwareCursorChange = func() { screen.previousPureRows = 0 }
	screen.ShowHardwareCursor = showHardwareCursor
	screen.LogDirectory = logDirectory
	screen.DoRender = screen.doRender
	screen.OnResetRenderState = screen.resetRenderState
	screen.OnBeforeTerminalStop = screen.beforeTerminalStop
	return screen
}

// CaptureRenderState snapshots the render state.
func (s *MainScreen) CaptureRenderState() MainScreenRenderState {
	return MainScreenRenderState{
		PreviousLines:       append([]string(nil), s.previousLines...),
		PreviousWidth:       s.previousWidth,
		PreviousHeight:      s.previousHeight,
		CursorRow:           s.cursorRow,
		HardwareCursorRow:   s.hardwareCursorRow,
		MaxLinesRendered:    s.maxLinesRendered,
		PreviousViewportTop: s.previousViewportTop,
	}
}

// RestoreRenderState restores a snapshot, clearing image lines (their
// placements are gone).
func (s *MainScreen) RestoreRenderState(state MainScreenRenderState) {
	s.previousLines = make([]string, 0, len(state.PreviousLines))
	for _, line := range state.PreviousLines {
		if IsImageLine(line) {
			// A sentinel, not "", so a stored empty line still compares equal
			// and an image row is redrawn (pi v1.10.0 c4c99adbc).
			s.previousLines = append(s.previousLines, redrawLine)
			continue
		}
		s.previousLines = append(s.previousLines, line)
	}
	s.previousRawLines = nil
	s.rawScratch = nil
	s.previousPureRows = 0
	s.previousKittyRows = map[int]bool{}
	s.previousKittyImageIDs = nil
	s.previousWidth = state.PreviousWidth
	s.previousHeight = state.PreviousHeight
	s.cursorRow = state.CursorRow
	s.hardwareCursorRow = state.HardwareCursorRow
	s.maxLinesRendered = state.MaxLinesRendered
	s.previousViewportTop = state.PreviousViewportTop
}

func (s *MainScreen) resetRenderState() {
	s.previousLines = nil
	s.previousRawLines = nil
	s.rawScratch = nil
	s.previousPureRows = 0
	s.previousKittyRows = map[int]bool{}
	s.previousWidth = -1
	s.previousHeight = -1
	s.cursorRow = 0
	s.hardwareCursorRow = 0
	s.maxLinesRendered = 0
	s.previousViewportTop = 0
}

func (s *MainScreen) beforeTerminalStop(options TuiStopOptions) {
	// Render state is owner-goroutine-only (there is no render timer and no
	// render lock), so a caller on that goroutine sees the last frame.
	if options.PreserveScreen || len(s.previousLines) == 0 {
		return
	}
	s.Terminal.Write(" ")
	targetRow := len(s.previousLines)
	lineDiff := targetRow - s.hardwareCursorRow
	if lineDiff > 0 {
		s.Terminal.Write("\x1b[" + strconv.Itoa(lineDiff) + "B")
	} else if lineDiff < 0 {
		s.Terminal.Write("\x1b[" + strconv.Itoa(-lineDiff) + "A")
	}
	s.Terminal.Write("\r\n")
}

func (s *MainScreen) collectKittyImageIDs(lines []string, kittyRows map[int]bool) []int {
	var ids []int
	seen := map[int]bool{}
	for row := range lines {
		if !kittyRows[row] {
			continue
		}
		for _, id := range extractKittyImageIDs(lines[row]) {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func (s *MainScreen) deleteKittyImages(ids []int) string {
	var builder strings.Builder
	for _, id := range ids {
		builder.WriteString(DeleteKittyImage(id))
	}
	return builder.String()
}

func (s *MainScreen) getKittyImageReservedRows(lines []string, index int, maxIndex int) int {
	if index < 0 || index >= len(lines) {
		return 1
	}
	rows := extractKittyImageRows(lines[index])
	if rows <= 1 {
		return 1
	}
	limit := max(1, min(rows, min(maxIndex-index+1, len(lines)-index)))
	reservedRows := 1
	for reservedRows < limit {
		next := ""
		if index+reservedRows < len(lines) {
			next = lines[index+reservedRows]
		}
		if IsImageLine(next) || VisibleWidth(next) > 0 {
			break
		}
		reservedRows++
	}
	return reservedRows
}

func (s *MainScreen) expandChangedRangeForKittyImages(firstChanged int, lastChanged int, newLines []string, newKittyRows map[int]bool) (int, int) {
	expandedFirst := firstChanged
	expandedLast := lastChanged
	expandForLines := func(lines []string, kittyRows map[int]bool) {
		for i := range kittyRows {
			if len(extractKittyImageIDs(lines[i])) == 0 {
				continue
			}
			blockEnd := i + s.getKittyImageReservedRows(lines, i, len(lines)-1) - 1
			if i >= firstChanged || (i <= lastChanged && blockEnd >= firstChanged) {
				expandedFirst = min(expandedFirst, i)
				expandedLast = max(expandedLast, blockEnd)
			}
		}
	}
	expandForLines(s.previousLines, s.previousKittyRows)
	expandForLines(newLines, newKittyRows)
	return expandedFirst, expandedLast
}

func (s *MainScreen) deleteChangedKittyImages(firstChanged int, lastChanged int) string {
	if firstChanged < 0 || lastChanged < firstChanged {
		return ""
	}
	var ids []int
	seen := map[int]bool{}
	maxLine := min(lastChanged, len(s.previousLines)-1)
	for i := firstChanged; i <= maxLine; i++ {
		for _, id := range extractKittyImageIDs(s.previousLines[i]) {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return s.deleteKittyImages(ids)
}

// mainScreenFrame is one frame's rendered lines, prepared for the terminal
// except for the segmentReset written after each text line.
type mainScreenFrame struct {
	// rawLines is the component output the lines were made from.
	rawLines []string
	lines    []string
	// pureRows counts the rows made from their component line alone:
	// prepareFrame may reuse them next frame.
	pureRows  int
	kittyRows map[int]bool
	cursorRow int
	cursorCol int
	hasCursor bool
}

// prepareFrame renders the components and makes their lines ready for the
// terminal (pi v1.10.0 c4c99adbc tui-main-screen.ts prepareFrame).
//
// Rows above the bottom screen depend only on their component line: overlays and
// the hardware cursor work on the bottom screen. The exceptions, images an
// overlay hides and a change of the hardware cursor setting, are handled in
// setShowHardwareCursor and the compositing step. A row above the screen whose
// raw line is unchanged takes last frame's result, so a frame of a long
// transcript does real work only for changed lines and the bottom screen.
func (s *MainScreen) prepareFrame(width int, height int) mainScreenFrame {
	rawLines := s.Container.Render(width)
	pureRows := max(0, len(rawLines)-height)
	reuseEnd := min(s.previousPureRows, pureRows)
	lines := make([]string, len(rawLines))
	kittyRows := map[int]bool{}
	for i, raw := range rawLines {
		if i < reuseEnd && i < len(s.previousRawLines) && raw == s.previousRawLines[i] {
			lines[i] = s.previousLines[i]
			if s.previousKittyRows[i] {
				kittyRows[i] = true
			}
			continue
		}
		// Resolve fake cursors before compositing so overlays and line slicing
		// see plain SGR codes. Drop OSC 133 markers: the terminal reads 133;A
		// as a new shell prompt, which ends program status (OSC 7501).
		line := s.resolveFakeCursor(stripOSC133ZonePrefix(raw))
		if i < pureRows {
			lines[i] = s.prepareLine(line, i, kittyRows)
		} else {
			lines[i] = line
		}
	}

	if s.hasOverlayEntriesLocked() {
		composited := s.CompositeOverlays(lines, width, height)
		// An overlay hides the images that reach into it, also those whose line
		// is above the screen. Such a row is not pure this frame: prepare it
		// again below, so it is not reused next frame.
		for i := max(0, pureRows-MaxKittyImageRows()); i < pureRows; i++ {
			if composited[i] != lines[i] {
				pureRows = i
				break
			}
		}
		lines = composited
	}

	// The cursor marker is found before the lines are prepared, which drops it.
	row, col, has := s.ExtractCursorPosition(lines, height)
	for i := pureRows; i < len(lines); i++ {
		lines[i] = s.prepareLine(lines[i], i, kittyRows)
	}
	return mainScreenFrame{
		rawLines: rawLines, lines: lines, pureRows: pureRows, kittyRows: kittyRows,
		cursorRow: row, cursorCol: col, hasCursor: has,
	}
}

// prepareLine prepares one line and notes its row in kittyRows if it may hold
// a Kitty image. Preparing twice changes nothing.
func (s *MainScreen) prepareLine(line string, row int, kittyRows map[int]bool) string {
	line = stripUnsafeOSC(line)
	if !IsImageLine(line) {
		return s.prepareTextLine(line)
	}
	if strings.Contains(line, kittyPrefix) {
		kittyRows[row] = true
	}
	return line
}

// commitFrame keeps a frame's lines as the terminal's content, for the next
// frame's diff and reuse.
func (s *MainScreen) commitFrame(frame mainScreenFrame) {
	s.previousLines = frame.lines
	s.rawScratch = append(s.rawScratch[:0], frame.rawLines...)
	s.previousRawLines = s.rawScratch
	s.previousPureRows = frame.pureRows
	s.previousKittyRows = frame.kittyRows
	s.previousKittyImageIDs = s.collectKittyImageIDs(frame.lines, frame.kittyRows)
}

func (s *MainScreen) doRender() {
	if s.stopped.Load() {
		return
	}
	width := s.Terminal.Columns()
	height := s.Terminal.Rows()
	widthChanged := s.previousWidth != 0 && s.previousWidth != width
	heightChanged := s.previousHeight != 0 && s.previousHeight != height
	previousBufferLength := height
	if s.previousHeight > 0 {
		previousBufferLength = s.previousViewportTop + s.previousHeight
	}
	prevViewportTop := s.previousViewportTop
	if heightChanged {
		prevViewportTop = max(0, previousBufferLength-height)
	}
	viewportTop := prevViewportTop
	hardwareCursorRow := s.hardwareCursorRow
	computeLineDiff := func(targetRow int) int {
		currentScreenRow := hardwareCursorRow - prevViewportTop
		targetScreenRow := targetRow - viewportTop
		return targetScreenRow - currentScreenRow
	}

	frame := s.prepareFrame(width, height)
	newLines := frame.lines
	cursorPos := struct {
		Row, Col int
		Has      bool
	}{frame.cursorRow, frame.cursorCol, frame.hasCursor}

	fullRender := func(clearScreen bool) {
		s.fullRedrawCount++
		output := NewBoundedTerminalWriter(func(data string) { s.Terminal.Write(data) })
		output.Append(beginSynchronizedOutput)
		if clearScreen {
			output.Append(s.deleteKittyImages(s.previousKittyImageIDs))
			output.Append("\x1b[2J\x1b[H\x1b[3J") // Clear screen, home, clear scrollback
		}
		for i := 0; i < len(newLines); i++ {
			if i > 0 {
				output.Append("\r\n")
			}
			line := newLines[i]
			isImage := IsImageLine(line)
			imageReservedRows := 1
			if isImage {
				imageReservedRows = s.getKittyImageReservedRows(newLines, i, len(newLines)-1)
			}
			if imageReservedRows > 1 && imageReservedRows <= height {
				for row := 1; row < imageReservedRows; row++ {
					output.Append("\r\n")
				}
				output.Append("\x1b[" + strconv.Itoa(imageReservedRows-1) + "A")
				output.Append(line)
				output.Append("\x1b[" + strconv.Itoa(imageReservedRows-1) + "B")
				i += imageReservedRows - 1
				continue
			}
			output.Append(line)
			if !isImage {
				output.Append(segmentReset)
			}
		}
		output.Append(endSynchronizedOutput)
		output.Flush()
		s.cursorRow = max(0, len(newLines)-1)
		s.hardwareCursorRow = s.cursorRow
		if clearScreen {
			s.maxLinesRendered = len(newLines)
		} else {
			s.maxLinesRendered = max(s.maxLinesRendered, len(newLines))
		}
		bufferLength := max(height, len(newLines))
		// Commit the render state before positioning the cursor: the stop path
		// reads it and runs on this same owner goroutine.
		s.previousViewportTop = max(0, bufferLength-height)
		s.positionHardwareCursor(cursorPos.Row, cursorPos.Col, cursorPos.Has, len(newLines))
		s.commitFrame(frame)
		s.previousWidth = width
		s.previousHeight = height
	}

	// First render: output everything without clearing (assumes a clean screen).
	if len(s.previousLines) == 0 && !widthChanged && !heightChanged {
		fullRender(false)
		return
	}
	if widthChanged {
		fullRender(true)
		return
	}
	// Height changes need a full re-render to keep the viewport aligned, but
	// Termux changes height when the software keyboard toggles.
	if heightChanged && !isTermuxSession() {
		fullRender(true)
		return
	}
	if s.ClearOnShrink && len(newLines) < s.maxLinesRendered && !s.hasOverlayEntriesLocked() {
		fullRender(true)
		return
	}

	firstChanged := -1
	lastChanged := -1
	maxLines := max(len(newLines), len(s.previousLines))
	for i := range maxLines {
		oldPresent := i < len(s.previousLines)
		newPresent := i < len(newLines)
		if oldPresent && newPresent && s.previousLines[i] == newLines[i] {
			continue
		}
		if !oldPresent && !newPresent {
			continue
		}
		if firstChanged == -1 {
			firstChanged = i
		}
		lastChanged = i
	}
	appendedLines := len(newLines) > len(s.previousLines)
	if appendedLines {
		if firstChanged == -1 {
			firstChanged = len(s.previousLines)
		}
		lastChanged = len(newLines) - 1
	}
	if firstChanged != -1 {
		firstChanged, lastChanged = s.expandChangedRangeForKittyImages(firstChanged, lastChanged, newLines, frame.kittyRows)
	}
	appendStart := appendedLines && firstChanged == len(s.previousLines) && firstChanged > 0

	if firstChanged == -1 {
		s.positionHardwareCursor(cursorPos.Row, cursorPos.Col, cursorPos.Has, len(newLines))
		// Same content, but rows made again this frame are new strings: keep them
		// for the next frame's reuse.
		s.commitFrame(frame)
		s.previousViewportTop = prevViewportTop
		s.previousHeight = height
		return
	}

	// All changes are in deleted lines (nothing to render, just clear).
	if firstChanged >= len(newLines) {
		if len(s.previousLines) > len(newLines) {
			output := NewBoundedTerminalWriter(func(data string) { s.Terminal.Write(data) })
			output.Append(beginSynchronizedOutput)
			output.Append(s.deleteChangedKittyImages(firstChanged, lastChanged))
			targetRow := max(0, len(newLines)-1)
			if targetRow < prevViewportTop {
				fullRender(true)
				return
			}
			lineDiff := computeLineDiff(targetRow)
			if lineDiff > 0 {
				output.Append("\x1b[" + strconv.Itoa(lineDiff) + "B")
			} else if lineDiff < 0 {
				output.Append("\x1b[" + strconv.Itoa(-lineDiff) + "A")
			}
			output.Append("\r")
			extraLines := len(s.previousLines) - len(newLines)
			if extraLines > height {
				fullRender(true)
				return
			}
			clearStartOffset := 1
			if len(newLines) == 0 {
				clearStartOffset = 0
			}
			if extraLines > 0 && clearStartOffset > 0 {
				output.Append("\x1b[" + strconv.Itoa(clearStartOffset) + "B")
			}
			for i := range extraLines {
				output.Append("\r\x1b[2K")
				if i < extraLines-1 {
					output.Append("\x1b[1B")
				}
			}
			moveBack := max(0, extraLines-1+clearStartOffset)
			if moveBack > 0 {
				output.Append("\x1b[" + strconv.Itoa(moveBack) + "A")
			}
			output.Append(endSynchronizedOutput)
			output.Flush()
			s.cursorRow = targetRow
			s.hardwareCursorRow = targetRow
		}
		s.positionHardwareCursor(cursorPos.Row, cursorPos.Col, cursorPos.Has, len(newLines))
		s.commitFrame(frame)
		s.previousWidth = width
		s.previousHeight = height
		s.previousViewportTop = prevViewportTop
		return
	}

	// Differential rendering can only touch what was visible.
	if firstChanged < prevViewportTop {
		fullRender(true)
		return
	}

	output := NewBoundedTerminalWriter(func(data string) { s.Terminal.Write(data) })
	output.Append(beginSynchronizedOutput)
	output.Append(s.deleteChangedKittyImages(firstChanged, lastChanged))
	prevViewportBottom := prevViewportTop + height - 1
	moveTargetRow := firstChanged
	if appendStart {
		moveTargetRow = firstChanged - 1
	}
	if moveTargetRow > prevViewportBottom {
		currentScreenRow := max(0, min(height-1, hardwareCursorRow-prevViewportTop))
		moveToBottom := height - 1 - currentScreenRow
		if moveToBottom > 0 {
			output.Append("\x1b[" + strconv.Itoa(moveToBottom) + "B")
		}
		scroll := moveTargetRow - prevViewportBottom
		output.Append(strings.Repeat("\r\n", scroll))
		prevViewportTop += scroll
		viewportTop += scroll
		hardwareCursorRow = moveTargetRow
	}

	lineDiff := computeLineDiff(moveTargetRow)
	if lineDiff > 0 {
		output.Append("\x1b[" + strconv.Itoa(lineDiff) + "B")
	} else if lineDiff < 0 {
		output.Append("\x1b[" + strconv.Itoa(-lineDiff) + "A")
	}
	if appendStart {
		output.Append("\r\n")
	} else {
		output.Append("\r")
	}

	renderEnd := min(lastChanged, len(newLines)-1)
	for i := firstChanged; i <= renderEnd; i++ {
		if i > firstChanged {
			output.Append("\r\n")
		}
		line := newLines[i]
		isImage := IsImageLine(line)
		imageReservedRows := 1
		if isImage {
			imageReservedRows = s.getKittyImageReservedRows(newLines, i, renderEnd)
		}
		if imageReservedRows > 1 {
			if imageReservedRows > height {
				fullRender(true)
				return
			}
			output.Append("\x1b[2K")
			for row := 1; row < imageReservedRows; row++ {
				output.Append("\r\n\x1b[2K")
			}
			output.Append("\x1b[" + strconv.Itoa(imageReservedRows-1) + "A")
			output.Append(line)
			output.Append("\x1b[" + strconv.Itoa(imageReservedRows-1) + "B")
			i += imageReservedRows - 1
			continue
		}

		output.Append("\x1b[2K")
		if !isImage && VisibleWidth(line) > width {
			if err := s.reportOverwideLine(newLines, i, width); err != nil {
				return
			}
		}
		output.Append(line)
		if !isImage {
			output.Append(segmentReset)
		}
	}

	finalCursorRow := renderEnd
	if len(s.previousLines) > len(newLines) {
		if renderEnd < len(newLines)-1 {
			moveDown := len(newLines) - 1 - renderEnd
			output.Append("\x1b[" + strconv.Itoa(moveDown) + "B")
			finalCursorRow = len(newLines) - 1
		}
		extraLines := len(s.previousLines) - len(newLines)
		for i := len(newLines); i < len(s.previousLines); i++ {
			output.Append("\r\n\x1b[2K")
		}
		output.Append("\x1b[" + strconv.Itoa(extraLines) + "A")
	}

	output.Append(endSynchronizedOutput)
	output.Flush()

	s.cursorRow = max(0, len(newLines)-1)
	s.hardwareCursorRow = finalCursorRow
	s.maxLinesRendered = max(s.maxLinesRendered, len(newLines))
	s.previousViewportTop = max(prevViewportTop, finalCursorRow-height+1)

	s.positionHardwareCursor(cursorPos.Row, cursorPos.Col, cursorPos.Has, len(newLines))

	s.commitFrame(frame)
	s.previousWidth = width
	s.previousHeight = height
}

// reportOverwideLine writes the crash log and reports the error (upstream
// throws).
func (s *MainScreen) reportOverwideLine(lines []string, index int, width int) error {
	crashLogPath := s.LogDirectory
	if crashLogPath == "" {
		crashLogPath = os.TempDir()
	}
	crashLogPath = strings.TrimRight(crashLogPath, "/") + "/pi-tui-crash.log"

	var builder strings.Builder
	builder.WriteString("Crash at ")
	builder.WriteString(time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	builder.WriteString("\n")
	builder.WriteString("Terminal width: ")
	builder.WriteString(strconv.Itoa(width))
	builder.WriteString("\n")
	builder.WriteString("Line ")
	builder.WriteString(strconv.Itoa(index))
	builder.WriteString(" visible width: ")
	builder.WriteString(strconv.Itoa(VisibleWidth(lines[index])))
	builder.WriteString("\n")
	builder.WriteString("\n=== All rendered lines ===\n")
	for i, line := range lines {
		builder.WriteString("[")
		builder.WriteString(strconv.Itoa(i))
		builder.WriteString("] (w=")
		builder.WriteString(strconv.Itoa(VisibleWidth(line)))
		builder.WriteString(") ")
		builder.WriteString(line)
		builder.WriteString("\n")
	}
	logStatus := "Debug log written to: " + crashLogPath
	if err := os.MkdirAll(strings.TrimSuffix(crashLogPath, "/pi-tui-crash.log"), 0o755); err != nil {
		logStatus = "Could not write debug log to " + crashLogPath + ": " + err.Error()
	} else if err := writePrivateTuiCrashLog(crashLogPath, []byte(builder.String())); err != nil {
		logStatus = "Could not write debug log to " + crashLogPath + ": " + err.Error()
	}

	s.Stop(TuiStopOptions{})
	err := &overwideLineError{index: index, width: VisibleWidth(lines[index]), terminal: width, logStatus: logStatus}
	if s.OnRenderError != nil {
		s.OnRenderError(err)
	}
	return err
}

func writePrivateTuiCrashLog(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := file.Chmod(0o600); err != nil {
		return errors.Join(err, file.Close())
	}
	written, writeErr := file.Write(data)
	if writeErr == nil && written != len(data) {
		writeErr = io.ErrShortWrite
	}
	return errors.Join(writeErr, file.Close())
}

// overwideLineError reports a rendered line wider than the terminal.
type overwideLineError struct {
	index     int
	width     int
	terminal  int
	logStatus string
}

func (e *overwideLineError) Error() string {
	return "Rendered line " + strconv.Itoa(e.index) + " exceeds terminal width (" +
		strconv.Itoa(e.width) + " > " + strconv.Itoa(e.terminal) + ").\n\n" +
		"This is likely caused by a custom TUI component not truncating its output.\n" +
		"Use visibleWidth() to measure and truncateToWidth() to truncate lines.\n\n" +
		e.logStatus
}

func (s *MainScreen) positionHardwareCursor(row int, col int, hasCursor bool, totalLines int) {
	if !hasCursor || totalLines <= 0 {
		s.Terminal.HideCursor()
		return
	}
	targetRow := max(0, min(row, totalLines-1))
	targetCol := max(0, col)

	rowDelta := targetRow - s.hardwareCursorRow
	var builder strings.Builder
	if rowDelta > 0 {
		builder.WriteString("\x1b[")
		builder.WriteString(strconv.Itoa(rowDelta))
		builder.WriteString("B")
	} else if rowDelta < 0 {
		builder.WriteString("\x1b[")
		builder.WriteString(strconv.Itoa(-rowDelta))
		builder.WriteString("A")
	}
	builder.WriteString("\x1b[")
	builder.WriteString(strconv.Itoa(targetCol + 1))
	builder.WriteString("G")
	if builder.Len() > 0 {
		s.Terminal.Write(builder.String())
	}

	s.hardwareCursorRow = targetRow
	if s.ShowHardwareCursor {
		s.Terminal.ShowCursor()
	} else {
		s.Terminal.HideCursor()
	}
}

func (s *MainScreen) hasOverlayEntriesLocked() bool {
	return s.overlays.HasEntries()
}

var _ Component = (*MainScreen)(nil)
