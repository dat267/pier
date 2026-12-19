package tui

import (
	"strings"
)

// Port of src/components/input.ts: a single-line text input with horizontal
// scrolling, a fake cursor, bracketed-paste handling, the kill ring, and
// undo. Upstream indexes by UTF-16 code units; Go uses byte offsets into the
// UTF-8 string.

type inputState struct {
	value  string
	cursor int
}

// InputOptions configure an input.
type InputOptions struct {
	Prompt string
	// PromptSet distinguishes an explicit empty prompt from an unset one.
	PromptSet        bool
	Placeholder      string
	PlaceholderStyle func(text string) string
}

// Input is a single-line text input component.
type Input struct {
	value               string
	cursor              int
	prompt              string
	placeholder         string
	placeholderStyle    func(text string) string
	renderedStartColumn int

	OnSubmit func(value string)
	OnEscape func()

	focused bool

	pasteBuffer string
	isInPaste   bool

	killRing   KillRing
	lastAction string // "" | "kill" | "yank" | "type-word"

	undoStack UndoStack[inputState]
}

// NewInput creates an input component.
func NewInput(options InputOptions) *Input {
	input := &Input{
		prompt:           options.Prompt,
		placeholder:      options.Placeholder,
		placeholderStyle: options.PlaceholderStyle,
	}
	if input.prompt == "" && !options.PromptSet {
		input.prompt = "> "
	}
	if input.placeholderStyle == nil {
		input.placeholderStyle = func(text string) string { return text }
	}
	return input
}

// Value returns the current value.
func (in *Input) Value() string { return in.value }

// SetValue replaces the value and puts the cursor after it, so typing and
// Backspace continue a prefilled value instead of editing from wherever the cursor
// happened to be (pi v1.8.0 35b9817da, input.ts Editor.setText).
//
// It is one undo step and it ends the edit in progress, as Editor.setText does:
// without that, typing after a programmatic clear coalesced with the typing before
// it so undo skipped the cleared value, a later kill appended to the previous
// kill-ring entry, and yank-pop deleted characters of the new value
// (pi v1.8.0 1baa42441).
func (in *Input) SetValue(value string) {
	in.lastAction = ""
	if value != in.value {
		in.pushUndo()
	}
	in.value = value
	in.cursor = len(value)
}

// SetFocused implements Focusable.
func (in *Input) SetFocused(focused bool) { in.focused = focused }

// IsFocused implements Focusable.
func (in *Input) IsFocused() bool { return in.focused }

// Invalidate drops cached state (none).
func (in *Input) Invalidate() {}

// HandleInput processes a key/input chunk.
func (in *Input) HandleInput(data string) {
	// Bracketed paste: \x1b[200~ starts, \x1b[201~ ends.
	if strings.Contains(data, bracketedPasteStart) {
		in.isInPaste = true
		in.pasteBuffer = ""
		data = strings.Replace(data, bracketedPasteStart, "", 1)
	}

	if in.isInPaste {
		in.pasteBuffer += data

		if endIndex := strings.Index(in.pasteBuffer, bracketedPasteEnd); endIndex != -1 {
			pasteContent := in.pasteBuffer[:endIndex]
			in.handlePaste(pasteContent)
			in.isInPaste = false

			remaining := in.pasteBuffer[endIndex+len(bracketedPasteEnd):]
			in.pasteBuffer = ""
			if remaining != "" {
				in.HandleInput(remaining)
			}
		}
		return
	}

	kb := GetKeybindings()

	if kb.Matches(data, "tui.select.cancel") {
		if in.OnEscape != nil {
			in.OnEscape()
		}
		return
	}

	if kb.Matches(data, "tui.editor.undo") {
		in.undo()
		return
	}

	if kb.Matches(data, "tui.input.submit") || data == "\n" {
		if in.OnSubmit != nil {
			in.OnSubmit(in.value)
		}
		return
	}

	if kb.Matches(data, "tui.editor.deleteCharBackward") {
		in.handleBackspace()
		return
	}
	if kb.Matches(data, "tui.editor.deleteCharForward") {
		in.handleForwardDelete()
		return
	}
	if kb.Matches(data, "tui.editor.deleteWordBackward") {
		in.deleteWordBackwards()
		return
	}
	if kb.Matches(data, "tui.editor.deleteWordForward") {
		in.deleteWordForward()
		return
	}
	if kb.Matches(data, "tui.editor.deleteToLineStart") {
		in.deleteToLineStart()
		return
	}
	if kb.Matches(data, "tui.editor.deleteToLineEnd") {
		in.deleteToLineEnd()
		return
	}

	if kb.Matches(data, "tui.editor.yank") {
		in.yank()
		return
	}
	if kb.Matches(data, "tui.editor.yankPop") {
		in.yankPop()
		return
	}

	if kb.Matches(data, "tui.editor.cursorLeft") {
		in.lastAction = ""
		if in.cursor > 0 {
			in.cursor = lastGraphemeStart(in.value, in.cursor)
		}
		return
	}
	if kb.Matches(data, "tui.editor.cursorRight") {
		in.lastAction = ""
		if in.cursor < len(in.value) {
			in.cursor = firstGraphemeEnd(in.value, in.cursor)
		}
		return
	}
	if kb.Matches(data, "tui.editor.cursorLineStart") {
		in.lastAction = ""
		in.cursor = 0
		return
	}
	if kb.Matches(data, "tui.editor.cursorLineEnd") {
		in.lastAction = ""
		in.cursor = len(in.value)
		return
	}
	if kb.Matches(data, "tui.editor.cursorWordLeft") {
		in.moveWordBackwards()
		return
	}
	if kb.Matches(data, "tui.editor.cursorWordRight") {
		in.moveWordForwards()
		return
	}

	// Kitty CSI-u or xterm modifyOtherKeys printable character (flag 1 sends CSI-u
	// for all keys, including plain printable characters). Decode before the
	// control-char check since the sequence contains ESC. The shared decoder also
	// covers modifyOtherKeys, which this handler used to drop, so a shifted letter
	// typed in an Input-backed dialog never appeared (pi v1.8.0 84eddd7bb).
	if printable, ok := DecodePrintableKey(data); ok {
		in.insertCharacter(printable)
		return
	}

	// Regular character input: accept printable characters including Unicode,
	// but reject control characters (C0 0x00-0x1F, DEL 0x7F, C1 0x80-0x9F).
	for _, r := range data {
		if r < 32 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return
		}
	}
	in.insertCharacter(data)
}

// HandleMouse places the cursor at the clicked column.
func (in *Input) HandleMouse(event TuiMouseEvent) *TuiMouseDispatchResult {
	if event.Type != MousePress || event.Button != MouseButtonLeft || event.Y != 0 {
		return nil
	}
	visibleColumn := max(0, event.X-2)
	targetColumn := in.renderedStartColumn + visibleColumn

	currentColumn := 0
	in.cursor = len(in.value)
	offset := 0
	for _, grapheme := range segmentGraphemes(in.value) {
		nextColumn := currentColumn + VisibleWidth(grapheme)
		if targetColumn < nextColumn {
			in.cursor = offset
			break
		}
		currentColumn = nextColumn
		offset += len(grapheme)
	}
	in.lastAction = ""
	return &TuiMouseDispatchResult{Handled: true, Focus: true}
}

func (in *Input) insertCharacter(char string) {
	// Undo coalescing: consecutive word characters coalesce into one unit.
	if IsWhitespaceChar(char) || in.lastAction != "type-word" {
		in.pushUndo()
	}
	in.lastAction = "type-word"

	in.value = in.value[:in.cursor] + char + in.value[in.cursor:]
	in.cursor += len(char)
}

func (in *Input) handleBackspace() {
	in.lastAction = ""
	if in.cursor > 0 {
		in.pushUndo()
		start := lastGraphemeStart(in.value, in.cursor)
		in.value = in.value[:start] + in.value[in.cursor:]
		in.cursor = start
	}
}

func (in *Input) handleForwardDelete() {
	in.lastAction = ""
	if in.cursor < len(in.value) {
		in.pushUndo()
		end := firstGraphemeEnd(in.value, in.cursor)
		in.value = in.value[:in.cursor] + in.value[end:]
	}
}

func (in *Input) deleteToLineStart() {
	if in.cursor == 0 {
		return
	}
	in.pushUndo()
	deletedText := in.value[:in.cursor]
	in.killRing.Push(deletedText, KillRingPushOptions{Prepend: true, Accumulate: in.lastAction == "kill"})
	in.lastAction = "kill"
	in.value = in.value[in.cursor:]
	in.cursor = 0
}

func (in *Input) deleteToLineEnd() {
	if in.cursor >= len(in.value) {
		return
	}
	in.pushUndo()
	deletedText := in.value[in.cursor:]
	in.killRing.Push(deletedText, KillRingPushOptions{Prepend: false, Accumulate: in.lastAction == "kill"})
	in.lastAction = "kill"
	in.value = in.value[:in.cursor]
}

func (in *Input) deleteWordBackwards() {
	if in.cursor == 0 {
		return
	}
	// Save lastAction before cursor movement (moveWordBackwards resets it).
	wasKill := in.lastAction == "kill"
	in.pushUndo()

	oldCursor := in.cursor
	in.moveWordBackwards()
	deleteFrom := in.cursor
	in.cursor = oldCursor

	deletedText := in.value[deleteFrom:in.cursor]
	in.killRing.Push(deletedText, KillRingPushOptions{Prepend: true, Accumulate: wasKill})
	in.lastAction = "kill"

	in.value = in.value[:deleteFrom] + in.value[in.cursor:]
	in.cursor = deleteFrom
}

func (in *Input) deleteWordForward() {
	if in.cursor >= len(in.value) {
		return
	}
	wasKill := in.lastAction == "kill"
	in.pushUndo()

	oldCursor := in.cursor
	in.moveWordForwards()
	deleteTo := in.cursor
	in.cursor = oldCursor

	deletedText := in.value[in.cursor:deleteTo]
	in.killRing.Push(deletedText, KillRingPushOptions{Prepend: false, Accumulate: wasKill})
	in.lastAction = "kill"

	in.value = in.value[:in.cursor] + in.value[deleteTo:]
}

func (in *Input) yank() {
	text, ok := in.killRing.Peek()
	if !ok {
		return
	}
	in.pushUndo()
	in.value = in.value[:in.cursor] + text + in.value[in.cursor:]
	in.cursor += len(text)
	in.lastAction = "yank"
}

func (in *Input) yankPop() {
	if in.lastAction != "yank" || in.killRing.Len() <= 1 {
		return
	}
	in.pushUndo()

	prevText, _ := in.killRing.Peek()
	// The reference slices with `cursor - prevText.length` and relies on JS
	// String.slice clamping a negative end to "". SetValue can leave the cursor
	// below the previously yanked length, so clamp rather than panic (D728).
	removeStart := max(0, in.cursor-len(prevText))
	in.value = in.value[:removeStart] + in.value[in.cursor:]
	in.cursor = removeStart

	in.killRing.Rotate()
	text, _ := in.killRing.Peek()
	in.value = in.value[:in.cursor] + text + in.value[in.cursor:]
	in.cursor += len(text)
	in.lastAction = "yank"
}

func (in *Input) pushUndo() {
	in.undoStack.Push(inputState{value: in.value, cursor: in.cursor})
}

func (in *Input) undo() {
	snapshot, ok := in.undoStack.Pop()
	if !ok {
		return
	}
	in.value = snapshot.value
	in.cursor = snapshot.cursor
	in.lastAction = ""
}

func (in *Input) moveWordBackwards() {
	if in.cursor == 0 {
		return
	}
	in.lastAction = ""
	// FindWordBackward works in UTF-16 offsets; the input's cursor is a byte
	// offset.
	utf16Cursor := utf16IndexForByteOffset(in.value, in.cursor)
	in.cursor = byteOffsetForUTF16Index(in.value, FindWordBackward(in.value, utf16Cursor))
}

func (in *Input) moveWordForwards() {
	if in.cursor >= len(in.value) {
		return
	}
	in.lastAction = ""
	utf16Cursor := utf16IndexForByteOffset(in.value, in.cursor)
	in.cursor = byteOffsetForUTF16Index(in.value, FindWordForward(in.value, utf16Cursor))
}

func (in *Input) handlePaste(pastedText string) {
	in.lastAction = ""
	in.pushUndo()

	// Remove newlines/carriage returns; tabs become four spaces.
	cleanText := strings.ReplaceAll(pastedText, "\r\n", "")
	cleanText = strings.ReplaceAll(cleanText, "\r", "")
	cleanText = strings.ReplaceAll(cleanText, "\n", "")
	cleanText = strings.ReplaceAll(cleanText, "\t", "    ")
	// The value is drawn as-is, so a paste cannot carry escape sequences into
	// the terminal: the reference's input.ts pastes what it is given, and the
	// editor strips them on entry for the same reason (D452, D471).
	cleanText = SanitizeUntrustedText(cleanText)

	in.value = in.value[:in.cursor] + cleanText + in.value[in.cursor:]
	in.cursor += len(cleanText)
}

// Render renders the input line with the fake cursor and horizontal scrolling.
func (in *Input) Render(width int) []string {
	availableWidth := width - VisibleWidth(in.prompt)

	if availableWidth <= 0 {
		return []string{TruncateToWidth(in.prompt, width, "", false)}
	}

	if len(in.value) == 0 && in.placeholder != "" {
		placeholder := TruncateToWidth(in.placeholder, availableWidth, "", false)
		graphemes := segmentGraphemes(placeholder)
		atCursor := " "
		if len(graphemes) > 0 {
			atCursor = graphemes[0]
		}
		afterCursor := placeholder[len(atCursor):]
		marker := ""
		if in.focused {
			marker = CursorMarker
		}
		cursorChar := RenderFakeCursor(in.placeholderStyle(atCursor))
		textWithCursor := marker + cursorChar + in.placeholderStyle(afterCursor)
		padding := repeatSpaces(max(0, availableWidth-VisibleWidth(textWithCursor)))
		return []string{in.prompt + textWithCursor + padding}
	}

	var visibleText string
	cursorDisplay := in.cursor
	in.renderedStartColumn = 0
	totalWidth := VisibleWidth(in.value)

	if totalWidth < availableWidth {
		// Everything fits (leave room for the cursor at the end).
		visibleText = in.value
	} else {
		// Horizontal scrolling: reserve a column for the end cursor.
		scrollWidth := availableWidth
		if in.cursor == len(in.value) {
			scrollWidth = availableWidth - 1
		}
		cursorCol := VisibleWidth(in.value[:in.cursor])

		if scrollWidth > 0 {
			halfWidth := scrollWidth / 2
			var startCol int
			switch {
			case cursorCol < halfWidth:
				startCol = 0
			case cursorCol > totalWidth-halfWidth:
				startCol = max(0, totalWidth-scrollWidth)
			default:
				startCol = max(0, cursorCol-halfWidth)
			}

			in.renderedStartColumn = startCol
			visibleText = SliceByColumn(in.value, startCol, scrollWidth, true)
			beforeCursor := SliceByColumn(in.value, startCol, max(0, cursorCol-startCol), true)
			cursorDisplay = len(beforeCursor)
		} else {
			visibleText = ""
			cursorDisplay = 0
		}
	}

	// Insert the cursor character at the cursor position.
	graphemes := segmentGraphemes(visibleText[cursorDisplay:])
	atCursor := " "
	if len(graphemes) > 0 {
		atCursor = graphemes[0]
	}

	beforeCursor := visibleText[:cursorDisplay]
	afterCursor := sliceFrom(visibleText, cursorDisplay+len(atCursor))

	marker := ""
	if in.focused {
		marker = CursorMarker
	}

	cursorChar := RenderFakeCursor(atCursor)
	textWithCursor := beforeCursor + marker + cursorChar + afterCursor

	padding := repeatSpaces(max(0, availableWidth-VisibleWidth(textWithCursor)))
	return []string{in.prompt + textWithCursor + padding}
}

// sliceFrom returns text[offset:] or "" when the offset is out of range
// (JS String.slice clamps).
func sliceFrom(text string, offset int) string {
	if offset < 0 || offset >= len(text) {
		return ""
	}
	return text[offset:]
}

// inputGraphemes splits the input value into grapheme clusters the way the
// reference's Intl.Segmenter does. segmentGraphemes treats every ASCII byte as
// its own cluster, which is right for the render hot path but wrong for editing:
// UAX #29 keeps CRLF together and it is the only ASCII pair it does not split,
// so backspace after "a\r\nb" must delete both bytes.
func inputGraphemes(value string) []string {
	graphemes := segmentGraphemes(value)
	for index := 0; index+1 < len(graphemes); index++ {
		if graphemes[index] != "\r" || graphemes[index+1] != "\n" {
			continue
		}
		joined := make([]string, 0, len(graphemes)-1)
		for i := 0; i < len(graphemes); i++ {
			if i+1 < len(graphemes) && graphemes[i] == "\r" && graphemes[i+1] == "\n" {
				joined = append(joined, "\r\n")
				i++
				continue
			}
			joined = append(joined, graphemes[i])
		}
		graphemes = joined
		break
	}
	return graphemes
}

// lastGraphemeStart returns the byte offset of the last grapheme ending at
// cursor.
func lastGraphemeStart(value string, cursor int) int {
	start := 0
	offset := 0
	for _, grapheme := range inputGraphemes(value) {
		offset += len(grapheme)
		if offset >= cursor {
			return start
		}
		start = offset
	}
	if cursor > 0 {
		return max(0, cursor-1)
	}
	return 0
}

// firstGraphemeEnd returns the byte offset after the grapheme starting at
// cursor.
func firstGraphemeEnd(value string, cursor int) int {
	offset := 0
	for _, grapheme := range inputGraphemes(value) {
		next := offset + len(grapheme)
		if next > cursor {
			return next
		}
		offset = next
	}
	if cursor < len(value) {
		return cursor + 1
	}
	return len(value)
}

var _ Component = (*Input)(nil)
var _ Focusable = (*Input)(nil)
var _ MouseHandler = (*Input)(nil)
