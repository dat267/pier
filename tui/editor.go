package tui

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dat267/pier/ai"
)

// Port of src/components/editor.ts: the multi-line prompt editor with
// word-wrapped layout, cursor navigation across visual lines, paste markers,
// history, the kill ring, undo, and autocomplete integration.
//
// Divergences: the state snapshot on undo copies the lines slice explicitly
// instead of structuredClone. Autocomplete follows upstream's debounce,
// abort and off-loop provider call; a host without the Post seam (test doubles,
// a nil host) keeps the synchronous provider call.

// EditorTheme styles the editor.
type EditorTheme struct {
	BorderColor func(str string) string
	SelectList  SelectListTheme
}

// EditorOptions configure the editor.
type EditorOptions struct {
	PaddingX               int
	AutocompleteMaxVisible int
}

// EditorHost is the TUI surface the editor needs (upstream takes the whole
// TUI).
type EditorHost interface {
	Rows() int
	RequestRender(force bool)
}

// EditorPoster is the optional owner-loop handoff: a host that implements it can
// run a callback on the UI side (the renderer's Post). When present, autocomplete
// requests run off the owner loop with upstream's debounce and abort; a host
// without it (test doubles, a nil host) keeps the synchronous provider call.
type EditorPoster interface {
	Post(fn func())
}

// autocompleteTimer is the debounce timer handle (time.Timer).
type autocompleteTimer interface{ Stop() bool }

var (
	// autocompleteDebounceDelay is upstream's ATTACHMENT_AUTOCOMPLETE_DEBOUNCE_MS.
	autocompleteDebounceDelay = 20 * time.Millisecond
	// autocompleteAfter is the timer seam (time.AfterFunc), injectable for tests.
	autocompleteAfter = func(d time.Duration, fn func()) autocompleteTimer { return time.AfterFunc(d, fn) }
)

var (
	defaultAutocompleteTriggerCharacters = []string{"@", "#"}
	slashCommandSelectListLayout         = SelectListLayoutOptions{
		MinPrimaryColumnWidth: 12, HasMin: true,
		MaxPrimaryColumnWidth: 32, HasMax: true,
	}
)

type editorState struct {
	lines      []string
	cursorLine int
	cursorCol  int
}

type editorSnapshot struct {
	state        editorState
	pastes       map[int]string
	pasteCounter int
}

// removedTriggerInfo is a completion item's trigger (the @ of a file search)
// that the editor removed from the text: the trigger itself, its line and
// column, the line text before it, and the token inserted there. The editor
// puts it back only in the lines it passes to the provider while the cursor
// stays in that token (editor.ts RemovedTrigger).
type removedTriggerInfo struct {
	trigger  string
	line     int
	col      int
	before   string
	inserted string
}

// autocompleteTokenInfo is the token an open autocomplete list replaces, as
// the provider saw it (editor.ts AutocompleteToken).
type autocompleteTokenInfo struct {
	line   int
	start  int
	before string
	text   string
	prefix string
}

type layoutLine struct {
	text      string
	hasCursor bool
	cursorPos int
}

// Editor is the multi-line input component.
type Editor struct {
	host     EditorHost
	theme    EditorTheme
	paddingX int
	state    editorState
	focused  bool

	lastWidth int
	// Cursor movement and rendering share it; without it every key wrapped the whole text several times.
	visualLayout               *editorVisualLayout
	renderedVisibleLineCount   int
	renderedAutocompleteHeight int
	scrollOffset               int

	BorderColor func(str string) string

	autocompleteProvider   AutocompleteProvider
	autocompleteTriggers   []string
	autocompleteList       *SelectList
	autocompleteState      string // "" | "regular" | "force"
	autocompletePrefix     string
	autocompleteMaxVisible int
	// autocompleteToken is the token the open list was computed for, so its
	// items apply to the token as it is now (currentAutocompletePrefixLocked).
	autocompleteToken *autocompleteTokenInfo

	// Autocomplete request state (owner loop only): startToken invalidates
	// scheduled requests, requestID drops stale results, requestDone serializes
	// provider tasks, cancel aborts the in-flight call, and debounce holds timer.
	autocompleteStartToken  int
	autocompleteRequestID   int
	autocompleteRequestDone chan struct{}
	autocompleteCancel      context.CancelFunc
	autocompleteDebounce    autocompleteTimer
	// removedTrigger is the trigger of the last applied completion item that the
	// editor removed from the text (see insertCompletionLocked). completionView
	// forgets it once the token changed; submit, replaced text (setText,
	// history), undo and a new provider forget it at once, since matching text
	// there would revive it where no completion happened.
	removedTrigger *removedTriggerInfo

	pastes       map[int]string
	pasteCounter int

	pasteBuffer string
	isInPaste   bool

	history      []string
	historyIndex int
	historyDraft *editorState

	killRing   KillRing
	lastAction string // "" | "kill" | "yank" | "type-word"

	jumpMode string // "" | "forward" | "backward"

	preferredVisualCol    int
	hasPreferredVisualCol bool
	hasSnappedFromCursor  bool
	// snappedFromUnits is the pre-snap column as upstream stores it, a UTF-16
	// index into the line it was taken from. It can land inside a surrogate
	// pair, and upstream later resolves it against whatever line holds the
	// cursor, so it is kept in units rather than as a byte offset.
	snappedFromUnits int

	undoStack UndoStack[editorSnapshot]

	OnSubmit func(text string)
	OnChange func(text string)
	// pendingSubmit defers OnSubmit until the input chunk is fully handled: the
	// submit handler calls back into the editor (SetText, AddToHistory), which
	// must not run in the middle of the chunk that submitted.
	pendingSubmit *string
	// TopBorder overrides the top border rendering (see renderTopBorder).
	TopBorder func(width int, hiddenLineCount int) string
	// BottomBorder overrides the bottom border rendering, as TopBorder does the
	// top one; DefaultRenderBottomBorder is the built-in rendering.
	BottomBorder  func(width int, hiddenLineCount int) string
	DisableSubmit bool
}

// NewEditor creates an editor.
func NewEditor(host EditorHost, theme EditorTheme, options EditorOptions) *Editor {
	paddingX := max(options.PaddingX, 0)
	maxVisible := options.AutocompleteMaxVisible
	if maxVisible == 0 {
		maxVisible = 5
	} else {
		maxVisible = min(max(maxVisible, 3), 20)
	}
	if theme.BorderColor == nil {
		theme.BorderColor = identityStyle
	}
	editor := &Editor{
		host:                     host,
		theme:                    theme,
		paddingX:                 paddingX,
		state:                    editorState{lines: []string{""}},
		lastWidth:                80,
		renderedVisibleLineCount: 1,
		BorderColor:              theme.BorderColor,
		pastes:                   map[int]string{},
		historyIndex:             -1,
		autocompleteTriggers:     append([]string(nil), defaultAutocompleteTriggerCharacters...),
		autocompleteMaxVisible:   maxVisible,
		preferredVisualCol:       -1,
	}
	return editor
}

// SetFocused implements Focusable.
func (e *Editor) SetFocused(focused bool) { e.focused = focused }

// IsFocused implements Focusable.
func (e *Editor) IsFocused() bool { return e.focused }

// Invalidate drops its cached visual layout.
func (e *Editor) Invalidate() { e.visualLayout = nil }

// PaddingX returns the horizontal padding.
func (e *Editor) PaddingX() int {
	return e.paddingX
}

// SetPaddingX updates the horizontal padding.
func (e *Editor) SetPaddingX(padding int) {
	newPadding := max(padding, 0)
	changed := e.paddingX != newPadding
	e.paddingX = newPadding
	if changed {
		e.requestRender()
	}
}

// AutocompleteMaxVisible returns the visible suggestion count.
func (e *Editor) AutocompleteMaxVisible() int {
	return e.autocompleteMaxVisible
}

// SetAutocompleteMaxVisible updates the visible suggestion count.
func (e *Editor) SetAutocompleteMaxVisible(maxVisible int) {
	clamped := min(max(maxVisible, 3), 20)
	changed := e.autocompleteMaxVisible != clamped
	e.autocompleteMaxVisible = clamped
	if changed {
		e.requestRender()
	}
}

// SetAutocompleteProvider installs the completion provider.
func (e *Editor) SetAutocompleteProvider(provider AutocompleteProvider) {
	e.cancelAutocompleteLocked()
	e.removedTrigger = nil
	e.autocompleteProvider = provider
	if provider != nil {
		e.setAutocompleteTriggerCharactersLocked(provider.TriggerCharacters())
	}
}

func (e *Editor) requestRender() {
	if e.host != nil {
		e.host.RequestRender(false)
	}
}

// AddToHistory records a submitted prompt for up/down navigation.
func (e *Editor) AddToHistory(text string) {
	// History is recalled into the buffer without SetText's normalization, and
	// session prompts come from an untrusted file (D342, D452).
	trimmed := ai.JSTrim(SanitizeUntrustedText(text))
	if trimmed == "" {
		return
	}
	// A prompt already in history moves to the most recent position instead of
	// repeating: callers re-add prompts when re-rendering a session (tree
	// navigation, fork, resume) (editor.ts addToHistory, pi v1.6.1, #12279).
	if existing := slices.Index(e.history, trimmed); existing != -1 {
		e.history = slices.Delete(e.history, existing, existing+1)
	}
	e.history = append([]string{trimmed}, e.history...)
	if len(e.history) > 100 {
		e.history = e.history[:100]
	}
}

// ConfirmAutocomplete applies the selected autocomplete suggestion the way
// Enter does. It returns "none" when nothing was applied, "applied" when the
// completion was inserted without submitting, and "submit" when a slash command
// name was completed and should be submitted (editor.ts confirmAutocomplete,
// pi v1.7.0).
func (e *Editor) ConfirmAutocomplete() string {
	if e.autocompleteState == "" || e.autocompleteList == nil || e.autocompleteProvider == nil {
		return "none"
	}
	// Enter runs a slash command only from the command-name menu. Read the
	// context before applying the completion: the completed "/model " already
	// contains a space.
	submitsCommand := strings.HasPrefix(e.autocompletePrefix, "/") &&
		e.isInSlashCommandNameContext(e.completionTextBeforeCursorLocked())
	applied := e.applySelectedCompletionLocked()
	if applied == "none" {
		return "none"
	}
	// A stale list closed without a change: Enter is used up, the prompt is not sent.
	if applied == "stale" {
		return "applied"
	}
	if submitsCommand {
		return "submit"
	}
	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}
	return "applied"
}

func (e *Editor) isEditorEmpty() bool {
	return len(e.state.lines) == 1 && e.state.lines[0] == ""
}

func (e *Editor) isOnFirstVisualLine() bool {
	return e.findCurrentVisualLine(e.getVisualLayout(e.lastWidth)) == 0
}

func (e *Editor) isOnLastVisualLine() bool {
	layout := e.getVisualLayout(e.lastWidth)
	return e.findCurrentVisualLine(layout) == len(layout.rows)-1
}

func (e *Editor) navigateHistory(direction int) {
	e.lastAction = ""
	if len(e.history) == 0 {
		return
	}
	newIndex := e.historyIndex - direction
	if newIndex < -1 || newIndex >= len(e.history) {
		return
	}
	if e.historyIndex == -1 && newIndex >= 0 {
		e.pushUndoSnapshot()
		draft := e.state
		draft.lines = append([]string(nil), e.state.lines...)
		e.historyDraft = &draft
	}
	e.historyIndex = newIndex

	if e.historyIndex == -1 {
		draft := e.historyDraft
		e.historyDraft = nil
		if draft != nil {
			e.state = *draft
			e.preferredVisualCol = -1
			e.hasPreferredVisualCol = false
			e.hasSnappedFromCursor = false
			e.scrollOffset = 0
			if e.OnChange != nil {
				e.OnChange(e.getTextLocked())
			}
		} else {
			e.setTextInternal("", "end")
		}
		return
	}
	placement := "end"
	if direction == -1 {
		placement = "start"
	}
	if e.historyIndex < len(e.history) {
		e.setTextInternal(e.history[e.historyIndex], placement)
	}
}

func (e *Editor) exitHistoryBrowsing() {
	e.historyIndex = -1
	e.historyDraft = nil
}

func (e *Editor) setTextInternal(text string, placement string) {
	// Replaced text did not come from the completion that removed a trigger.
	e.removedTrigger = nil
	lines := strings.Split(text, "\n")
	e.state.lines = lines
	if placement == "start" {
		e.state.cursorLine = 0
	} else {
		e.state.cursorLine = len(e.state.lines) - 1
	}
	if placement == "start" {
		e.setCursorCol(0)
	} else {
		e.setCursorCol(len(e.state.lines[e.state.cursorLine]))
	}
	e.scrollOffset = 0
	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}
}

// TopBorder overrides the top border rendering when set (upstream's protected
// renderTopBorder override). Implementations that want the default rendering
// call DefaultRenderTopBorder.
func (e *Editor) renderTopBorder(width int, hiddenLineCount int) string {
	if e.TopBorder != nil {
		return e.TopBorder(width, hiddenLineCount)
	}
	return e.DefaultRenderTopBorder(width, hiddenLineCount)
}

// DefaultRenderTopBorder is the built-in top border rendering.
func (e *Editor) DefaultRenderTopBorder(width int, hiddenLineCount int) string {
	border := strings.Repeat("─", max(0, width))
	if hiddenLineCount > 0 {
		border = createScrollBorder("↑", hiddenLineCount, width)
	}
	return e.BorderColor(border)
}

func (e *Editor) renderBottomBorder(width int, hiddenLineCount int) string {
	if e.BottomBorder != nil {
		return e.BottomBorder(width, hiddenLineCount)
	}
	return e.DefaultRenderBottomBorder(width, hiddenLineCount)
}

// DefaultRenderBottomBorder is the built-in bottom border rendering.
func (e *Editor) DefaultRenderBottomBorder(width int, hiddenLineCount int) string {
	border := strings.Repeat("─", max(0, width))
	if hiddenLineCount > 0 {
		border = createScrollBorder("↓", hiddenLineCount, width)
	}
	return e.BorderColor(border)
}

// Render renders the editor.
func (e *Editor) Render(width int) []string {

	maxPadding := max(0, (width-1)/2)
	paddingX := min(e.paddingX, maxPadding)
	contentWidth := max(1, width-paddingX*2)

	layoutWidth := contentWidth
	if paddingX == 0 {
		layoutWidth = max(1, contentWidth-1)
	}

	e.lastWidth = layoutWidth
	layout := e.getVisualLayout(layoutWidth)
	rowCount := len(layout.rows)

	terminalRows := 25
	if e.host != nil {
		terminalRows = e.host.Rows()
	}
	maxVisibleLines := max(5, terminalRows*3/10)

	cursorLineIndex := e.findCurrentVisualLine(layout)

	if cursorLineIndex < e.scrollOffset {
		e.scrollOffset = cursorLineIndex
	} else if cursorLineIndex >= e.scrollOffset+maxVisibleLines {
		e.scrollOffset = cursorLineIndex - maxVisibleLines + 1
	}
	maxScrollOffset := max(0, rowCount-maxVisibleLines)
	e.scrollOffset = max(0, min(e.scrollOffset, maxScrollOffset))

	// Only the visible rows become layout lines.
	visibleLines := e.layoutRows(layout, e.scrollOffset, e.scrollOffset+maxVisibleLines, cursorLineIndex)
	e.renderedVisibleLineCount = len(visibleLines)

	var result []string
	leftPadding := repeatSpaces(paddingX)
	rightPadding := leftPadding

	result = append(result, e.renderTopBorder(width, e.scrollOffset))

	emitCursorMarker := e.focused

	for _, line := range visibleLines {
		displayText := line.text
		lineVisibleWidth := VisibleWidth(line.text)
		cursorInPadding := false

		if line.hasCursor && line.cursorPos >= 0 {
			before := displayText[:line.cursorPos]
			after := displayText[line.cursorPos:]
			marker := ""
			if emitCursorMarker {
				marker = CursorMarker
			}
			if len(after) > 0 {
				segments := e.segmentLocked(after, "grapheme")
				firstGrapheme := ""
				if len(segments) > 0 {
					firstGrapheme = segments[0].Segment
				}
				restAfter := after[len(firstGrapheme):]
				displayText = before + marker + RenderFakeCursor(firstGrapheme) + restAfter
			} else {
				displayText = before + marker + RenderFakeCursor(" ")
				lineVisibleWidth++
				if lineVisibleWidth > contentWidth && paddingX > 0 {
					cursorInPadding = true
				}
			}
		}

		padding := repeatSpaces(max(0, contentWidth-lineVisibleWidth))
		lineRightPadding := rightPadding
		if cursorInPadding {
			lineRightPadding = rightPadding[min(1, len(rightPadding)):]
		}
		result = append(result, leftPadding+displayText+padding+lineRightPadding)
	}

	linesBelow := rowCount - (e.scrollOffset + len(visibleLines))
	result = append(result, e.renderBottomBorder(width, linesBelow))

	e.renderedAutocompleteHeight = 0
	if e.autocompleteState != "" && e.autocompleteList != nil {
		autocompleteResult := e.autocompleteList.Render(contentWidth)
		e.renderedAutocompleteHeight = len(autocompleteResult)
		for _, line := range autocompleteResult {
			linePadding := repeatSpaces(max(0, contentWidth-VisibleWidth(line)))
			result = append(result, leftPadding+line+linePadding+rightPadding)
		}
	}

	return result
}

// HandleMouse handles clicks in the editor and its autocomplete list.
func (e *Editor) HandleMouse(event TuiMouseEvent) *TuiMouseDispatchResult {

	autocompleteStartRow := e.renderedVisibleLineCount + 2
	if e.autocompleteState != "" && e.autocompleteList != nil &&
		event.Y >= autocompleteStartRow && event.Y < autocompleteStartRow+e.renderedAutocompleteHeight {
		maxPadding := max(0, (event.Width-1)/2)
		paddingX := min(e.paddingX, maxPadding)
		contentWidth := max(1, event.Width-paddingX*2)
		childEvent := event
		childEvent.X = event.X - paddingX
		childEvent.Y = event.Y - autocompleteStartRow
		childEvent.Width = contentWidth
		childEvent.Height = e.renderedAutocompleteHeight
		// Upstream calls the list's handleMouse directly (editor.ts): the nested
		// dispatch must not stamp target/focus onto the list — the editor's
		// returned focus:true must resolve to the editor (its caller's
		// dispatchMouseEvent stamps focusTarget with the component it was
		// invoked with).
		result := e.autocompleteList.HandleMouse(childEvent)
		if result != nil {
			result.Focus = true
			return result
		}
		return nil
	}

	if event.Type != MouseClick || event.Button != MouseButtonLeft {
		return nil
	}
	if event.Y <= 0 || event.Y > e.renderedVisibleLineCount {
		return &TuiMouseDispatchResult{Handled: true, Focus: true}
	}

	visualLines := e.getVisualLayout(e.lastWidth).rows
	visualLineIndex := e.scrollOffset + event.Y - 1
	if visualLineIndex < 0 || visualLineIndex >= len(visualLines) {
		return &TuiMouseDispatchResult{Handled: true, Focus: true}
	}
	visualLine := visualLines[visualLineIndex]
	logicalLine := ""
	if visualLine.logicalLine < len(e.state.lines) {
		logicalLine = e.state.lines[visualLine.logicalLine]
	}
	chunkEnd := min(visualLine.startCol+visualLine.length, len(logicalLine))
	chunk := logicalLine[visualLine.startCol:chunkEnd]

	maxPadding := max(0, (event.Width-1)/2)
	paddingX := min(e.paddingX, maxPadding)
	targetColumn := max(0, event.X-paddingX)

	visibleColumn := 0
	targetIndex := len(chunk)
	lastGraphemeIndex := 0
	for _, segment := range e.segmentLocked(chunk, "grapheme") {
		nextColumn := visibleColumn + VisibleWidth(segment.Segment)
		lastGraphemeIndex = segment.Index
		if targetColumn < nextColumn {
			targetIndex = segment.Index
			break
		}
		visibleColumn = nextColumn
	}
	isLastSegment := visualLineIndex == len(visualLines)-1 ||
		visualLines[visualLineIndex+1].logicalLine != visualLine.logicalLine
	if !isLastSegment && targetIndex == len(chunk) && len(chunk) > 0 {
		targetIndex = lastGraphemeIndex
	}

	e.state.cursorLine = visualLine.logicalLine
	e.setCursorCol(visualLine.startCol + targetIndex)
	e.lastAction = ""
	e.exitHistoryBrowsing()
	if e.autocompleteState != "" {
		e.updateAutocompleteLocked()
	}
	return &TuiMouseDispatchResult{Handled: true, Focus: true}
}

// HandleInput processes a key/input chunk.
// CapturesViewportInput reports that an open autocomplete menu owns page keys
// (pi v1.5.0 editor.ts).
func (e *Editor) CapturesViewportInput() bool { return e.autocompleteState != "" }

func (e *Editor) HandleInput(data string) {
	e.handleInputLocked(data)
	pending := e.pendingSubmit
	e.pendingSubmit = nil
	// Invoke the submit handler outside the lock.
	if pending != nil && e.OnSubmit != nil {
		e.OnSubmit(*pending)
	}
}

func (e *Editor) handleInputLocked(data string) {
	kb := GetKeybindings()

	if e.jumpMode != "" {
		if kb.Matches(data, "tui.editor.jumpForward") || kb.Matches(data, "tui.editor.jumpBackward") {
			e.jumpMode = ""
			return
		}
		printable, ok := DecodePrintableKey(data)
		if !ok && len(data) > 0 && data[0] >= 32 {
			printable, ok = data, true
		}
		if ok {
			direction := e.jumpMode
			e.jumpMode = ""
			e.jumpToChar(printable, direction)
			return
		}
		e.jumpMode = ""
	}

	if strings.Contains(data, bracketedPasteStart) {
		e.isInPaste = true
		e.pasteBuffer = ""
		if strings.HasPrefix(data, bracketedPasteStart) {
			data = data[len(bracketedPasteStart):]
		} else {
			data = strings.Replace(data, bracketedPasteStart, "", 1)
		}
	}

	if e.isInPaste {
		e.pasteBuffer += data
		if endIndex := strings.Index(e.pasteBuffer, bracketedPasteEnd); endIndex != -1 {
			pasteContent := e.pasteBuffer[:endIndex]
			if len(pasteContent) > 0 {
				e.handlePasteLocked(pasteContent)
			}
			e.isInPaste = false
			remaining := e.pasteBuffer[endIndex+len(bracketedPasteEnd):]
			e.pasteBuffer = ""
			if len(remaining) > 0 {
				e.handleInputLocked(remaining)
			}
			return
		}
		return
	}

	// Ctrl+C is handled by the parent.
	if kb.Matches(data, "tui.input.copy") {
		return
	}
	if kb.Matches(data, "tui.editor.undo") {
		e.undoLocked()
		return
	}

	// Autocomplete mode.
	if e.autocompleteState != "" && e.autocompleteList != nil {
		if kb.Matches(data, "tui.select.cancel") {
			e.cancelAutocompleteLocked()
			return
		}
		// The open menu also receives page keys (pi v1.5.0 editor.ts).
		if kb.Matches(data, "tui.select.up") || kb.Matches(data, "tui.select.down") ||
			isSelectPageKey(kb, data) {
			e.autocompleteList.HandleInput(data)
			return
		}
		if kb.Matches(data, "tui.input.tab") {
			if e.applySelectedCompletionLocked() == "applied" && e.OnChange != nil {
				e.OnChange(e.getTextLocked())
			}
			return
		}
		if kb.Matches(data, "tui.select.confirm") {
			// "submit" or "none": fall through to submit.
			if e.ConfirmAutocomplete() == "applied" {
				return
			}
		}
	}

	if kb.Matches(data, "tui.input.tab") && e.autocompleteState == "" {
		e.handleTabCompletionLocked()
		return
	}

	switch {
	case kb.Matches(data, "tui.editor.deleteToLineEnd"):
		e.deleteToEndOfLineLocked()
		return
	case kb.Matches(data, "tui.editor.deleteToLineStart"):
		e.deleteToStartOfLineLocked()
		return
	case kb.Matches(data, "tui.editor.deleteWordBackward"):
		e.deleteWordBackwardsLocked()
		return
	case kb.Matches(data, "tui.editor.deleteWordForward"):
		e.deleteWordForwardLocked()
		return
	case kb.Matches(data, "tui.editor.deleteCharBackward"):
		e.handleBackspaceLocked()
		return
	case kb.Matches(data, "tui.editor.deleteCharForward"):
		e.handleForwardDeleteLocked()
		return
	case kb.Matches(data, "tui.editor.yank"):
		e.yankLocked()
		return
	case kb.Matches(data, "tui.editor.yankPop"):
		e.yankPopLocked()
		return
	case kb.Matches(data, "tui.editor.historyPrevious"):
		e.cancelAutocompleteLocked()
		e.navigateHistory(-1)
		return
	case kb.Matches(data, "tui.editor.historyNext"):
		e.cancelAutocompleteLocked()
		e.navigateHistory(1)
		return
	case kb.Matches(data, "tui.editor.cursorLineStart"):
		e.moveToLineStart()
		return
	case kb.Matches(data, "tui.editor.cursorLineEnd"):
		e.moveToLineEnd()
		return
	case kb.Matches(data, "tui.editor.cursorWordLeft"):
		e.moveWordBackwardsLocked()
		return
	case kb.Matches(data, "tui.editor.cursorWordRight"):
		e.moveWordForwardsLocked()
		return
	}

	if kb.Matches(data, "tui.input.newLine") ||
		(len(data) > 1 && data[0] == 10) ||
		data == "\x1b\r" ||
		data == "\x1b[13;2~" ||
		(len(data) > 1 && strings.Contains(data, "\x1b") && strings.Contains(data, "\r")) ||
		data == "\n" {
		if e.shouldSubmitOnBackslashEnter(data, kb) {
			e.handleBackspaceLocked()
			e.submitValueLocked()
			return
		}
		e.addNewLineLocked()
		return
	}

	if kb.Matches(data, "tui.input.submit") {
		if e.DisableSubmit {
			return
		}
		currentLine := e.currentLine()
		if e.state.cursorCol > 0 && e.state.cursorCol <= len(currentLine) && currentLine[e.state.cursorCol-1] == '\\' {
			e.handleBackspaceLocked()
			e.addNewLineLocked()
			return
		}
		e.submitValueLocked()
		return
	}

	switch {
	case kb.Matches(data, "tui.editor.cursorUp"):
		if e.isOnFirstVisualLine() && (e.isEditorEmpty() || e.historyIndex > -1 || e.state.cursorCol == 0) {
			e.navigateHistory(-1)
		} else if e.isOnFirstVisualLine() {
			e.moveToLineStart()
		} else {
			e.moveCursorLocked(-1, 0)
		}
		return
	case kb.Matches(data, "tui.editor.cursorDown"):
		if e.historyIndex > -1 && e.isOnLastVisualLine() {
			e.navigateHistory(1)
		} else if e.isOnLastVisualLine() {
			e.moveToLineEnd()
		} else {
			e.moveCursorLocked(1, 0)
		}
		return
	case kb.Matches(data, "tui.editor.cursorRight"):
		e.moveCursorLocked(0, 1)
		return
	case kb.Matches(data, "tui.editor.cursorLeft"):
		e.moveCursorLocked(0, -1)
		return
	case kb.Matches(data, "tui.editor.pageUp"):
		e.pageScrollLocked(-1)
		return
	case kb.Matches(data, "tui.editor.pageDown"):
		e.pageScrollLocked(1)
		return
	case kb.Matches(data, "tui.editor.jumpForward"):
		e.jumpMode = "forward"
		return
	case kb.Matches(data, "tui.editor.jumpBackward"):
		e.jumpMode = "backward"
		return
	}

	if MatchesKey(data, "shift+space") {
		e.insertCharacterLocked(" ", false)
		return
	}

	if printable, ok := DecodePrintableKey(data); ok {
		e.insertCharacterLocked(printable, false)
		return
	}

	if len(data) > 0 {
		r, _ := utf8.DecodeRuneInString(data)
		if r >= 32 {
			e.insertCharacterLocked(data, false)
		}
	}
}

// joinPreviousLineLocked appends the cursor line to the line above and moves
// the cursor to the join point.
func (e *Editor) joinPreviousLineLocked() {
	previousLine := e.state.lines[e.state.cursorLine-1]
	e.state.lines[e.state.cursorLine-1] = previousLine + e.currentLine()
	e.state.lines = append(e.state.lines[:e.state.cursorLine], e.state.lines[e.state.cursorLine+1:]...)
	e.state.cursorLine--
	e.setCursorCol(len(previousLine))
}

// joinNextLineLocked appends the line below to the cursor line.
func (e *Editor) joinNextLineLocked() {
	e.state.lines[e.state.cursorLine] = e.currentLine() + e.state.lines[e.state.cursorLine+1]
	e.state.lines = append(e.state.lines[:e.state.cursorLine+1], e.state.lines[e.state.cursorLine+2:]...)
}

func (e *Editor) currentLine() string {
	if e.state.cursorLine < 0 || e.state.cursorLine >= len(e.state.lines) {
		return ""
	}
	return e.state.lines[e.state.cursorLine]
}

// layoutRows returns the layout lines for rows start to end of layout, with
// the cursor on cursorRow.
func (e *Editor) layoutRows(layout *editorVisualLayout, start int, end int, cursorRow int) []layoutLine {
	layoutLines := make([]layoutLine, 0, max(0, min(end, len(layout.rows))-start))
	for index := start; index < min(end, len(layout.rows)); index++ {
		row := layout.rows[index]
		if index != cursorRow {
			layoutLines = append(layoutLines, layoutLine{text: row.text})
			continue
		}
		// A cursor column outside the row (a provider may set one past the line end) is drawn at the row edge.
		cursorPos := max(0, min(e.state.cursorCol-row.startCol, len(row.text)))
		layoutLines = append(layoutLines, layoutLine{text: row.text, hasCursor: true, cursorPos: cursorPos})
	}
	return layoutLines
}

func samePasteIDs(a map[int]bool, b map[int]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for id := range a {
		if !b[id] {
			return false
		}
	}
	return true
}

// getVisualLayout returns the visual rows of the text at width. The last
// layout is returned while the text, width and paste ids are unchanged;
// otherwise it is rebuilt, wrapping only logical lines whose text it has not
// wrapped before.
func (e *Editor) getVisualLayout(width int) *editorVisualLayout {
	// An editor without lines shows one empty row, like an empty line.
	lines := e.state.lines
	if len(lines) == 0 {
		lines = []string{""}
	}
	pasteIDs := make(map[int]bool, len(e.pastes))
	for id := range e.pastes {
		pasteIDs[id] = true
	}
	previous := e.visualLayout
	reusable := previous != nil && previous.width == width && samePasteIDs(previous.pasteIDs, pasteIDs)
	if reusable && slices.Equal(previous.lines, lines) {
		return previous
	}

	chunks := make(map[string][]TextChunk)
	var rows []editorVisualLine
	firstRows := make([]int, 0, len(lines))
	for i, line := range lines {
		lineChunks, ok := chunks[line]
		if !ok && reusable {
			lineChunks = previous.chunks[line]
		}
		if lineChunks == nil {
			// A line that fits is one row; only longer lines are segmented and wrapped.
			if VisibleWidth(line) <= width {
				lineChunks = []TextChunk{{Text: line, StartIndex: 0, EndIndex: len(line)}}
			} else {
				lineChunks = WordWrapLine(line, width, segmentWithMarkers(line, "grapheme", pasteIDs))
			}
		}
		chunks[line] = lineChunks
		firstRows = append(firstRows, len(rows))
		for _, chunk := range lineChunks {
			rows = append(rows, editorVisualLine{
				logicalLine: i,
				startCol:    chunk.StartIndex,
				length:      chunk.EndIndex - chunk.StartIndex,
				text:        chunk.Text,
			})
		}
	}

	e.visualLayout = &editorVisualLayout{
		width:     width,
		lines:     append([]string(nil), lines...),
		pasteIDs:  pasteIDs,
		chunks:    chunks,
		rows:      rows,
		firstRows: firstRows,
	}
	return e.visualLayout
}

func (e *Editor) getTextLocked() string { return strings.Join(e.state.lines, "\n") }

// GetText returns the editor text (with paste markers).
func (e *Editor) GetText() string {
	return e.getTextLocked()
}

func (e *Editor) expandPasteMarkersLocked(text string) string {
	result := text
	for _, pasteID := range e.pasteExpansionOrder() {
		pasteContent := e.pastes[pasteID]
		markerRegex := mustCompileRegex(`\[paste #` + strconv.Itoa(pasteID) + `( (\+\d+ lines|\d+ chars))?\]`)
		result = markerRegex.ReplaceAllLiteralString(result, pasteContent)
	}
	return result
}

// pasteExpansionOrder returns the paste IDs in insertion order. Upstream expands
// its paste Map, whose iteration order is insertion order; Go's is random. The
// order decides the result when one paste body carries a later paste's marker:
// expanding the higher ID first would leave that marker in the text.
func (e *Editor) pasteExpansionOrder() []int {
	return slices.Sorted(maps.Keys(e.pastes))
}

// GetExpandedText returns the text with paste markers expanded.
func (e *Editor) GetExpandedText() string {
	return e.expandPasteMarkersLocked(e.getTextLocked())
}

// GetLines returns a copy of the editor lines.
func (e *Editor) GetLines() []string {
	return append([]string(nil), e.state.lines...)
}

// Cursor returns the cursor line and column.
func (e *Editor) Cursor() (line int, col int) {
	return e.state.cursorLine, e.state.cursorCol
}

// SetText replaces the editor text.
func (e *Editor) SetText(text string) {
	e.cancelAutocompleteLocked()
	e.lastAction = ""
	e.exitHistoryBrowsing()
	normalized := e.normalizeText(text)
	if e.getTextLocked() != normalized {
		e.pushUndoSnapshot()
	}
	e.pastes = map[int]string{}
	e.pasteCounter = 0
	e.setTextInternal(normalized, "end")
}

// InsertTextAtCursor inserts text atomically at the cursor.
func (e *Editor) InsertTextAtCursor(text string) {
	if text == "" {
		return
	}
	e.cancelAutocompleteLocked()
	e.pushUndoSnapshot()
	e.lastAction = ""
	e.exitHistoryBrowsing()
	e.insertTextAtCursorInternal(text)
}

func (e *Editor) normalizeText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.ReplaceAll(text, "\t", "    ")
	// The editor draws its buffer, and text reaches it from completions and
	// InsertTextAtCursor as well as from keystrokes, which never carry a raw
	// escape byte. Sanitizing here, before the buffer and the cursor see the
	// text, keeps layout and cursor arithmetic in step; sanitizing at render time
	// would move every column (D342, D452).
	return SanitizeUntrustedText(text)
}

func (e *Editor) insertTextAtCursorInternal(text string) {
	if text == "" {
		return
	}
	normalized := e.normalizeText(text)
	insertedLines := strings.Split(normalized, "\n")

	currentLine := e.currentLine()
	cursorCol := min(e.state.cursorCol, len(currentLine))
	beforeCursor := currentLine[:cursorCol]
	afterCursor := currentLine[cursorCol:]

	if len(insertedLines) == 1 {
		e.state.lines[e.state.cursorLine] = beforeCursor + normalized + afterCursor
		e.setCursorCol(cursorCol + len(normalized))
	} else {
		var lines []string
		lines = append(lines, e.state.lines[:e.state.cursorLine]...)
		lines = append(lines, beforeCursor+insertedLines[0])
		lines = append(lines, insertedLines[1:len(insertedLines)-1]...)
		lines = append(lines, insertedLines[len(insertedLines)-1]+afterCursor)
		lines = append(lines, e.state.lines[e.state.cursorLine+1:]...)
		e.state.lines = lines
		e.state.cursorLine += len(insertedLines) - 1
		e.setCursorCol(len(insertedLines[len(insertedLines)-1]))
	}

	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}
}

func (e *Editor) insertCharacterLocked(char string, skipUndoCoalescing bool) {
	e.exitHistoryBrowsing()

	if !skipUndoCoalescing {
		if IsWhitespaceChar(char) || e.lastAction != "type-word" {
			e.pushUndoSnapshot()
		}
		e.lastAction = "type-word"
	}

	line := e.currentLine()
	cursorCol := min(e.state.cursorCol, len(line))
	e.state.lines[e.state.cursorLine] = line[:cursorCol] + char + line[cursorCol:]
	e.setCursorCol(cursorCol + len(char))

	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}

	if e.autocompleteState == "" {
		if char == "/" && e.isAtStartOfMessage() {
			e.tryTriggerAutocompleteLocked()
		} else if slices.Contains(e.autocompleteTriggers, char) {
			if e.isInTriggerContextLocked() {
				e.tryTriggerAutocompleteLocked()
			}
		} else if isAutocompleteWordChar(char) {
			// Slash-command context, or a symbol trigger such as @ or #.
			if e.isInSlashCommandContext(e.textBeforeCursor()) || e.isInTriggerContextLocked() {
				e.tryTriggerAutocompleteLocked()
			}
		}
	} else {
		e.updateAutocompleteLocked()
	}
}

// isAutocompleteWordChar mirrors editor.ts:1253's unanchored test: a word
// character anywhere in char counts, and otherwise a CJK break anywhere does.
func isAutocompleteWordChar(char string) bool {
	for _, r := range char {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '-' || r == '_' {
			return true
		}
	}
	return containsCJKBreak(char)
}

func (e *Editor) textBeforeCursor() string {
	line := e.currentLine()
	return line[:min(e.state.cursorCol, len(line))]
}

func (e *Editor) handlePasteLocked(pastedText string) {
	e.cancelAutocompleteLocked()
	e.exitHistoryBrowsing()
	e.lastAction = ""
	e.pushUndoSnapshot()

	// Terminals may re-encode control bytes inside pastes as CSI-u sequences.
	decodedText := pastedText
	if csiCtrlPasteRegex.MatchString(pastedText) {
		decodedText = csiCtrlPasteRegex.ReplaceAllStringFunc(pastedText, func(match string) string {
			parts := csiCtrlPasteRegex.FindStringSubmatch(match)
			cp := atoiSafe(parts[1])
			if cp >= 97 && cp <= 122 {
				return string(rune(cp - 96))
			}
			if cp >= 65 && cp <= 90 {
				return string(rune(cp - 64))
			}
			return match
		})
	}

	cleanText := e.normalizeText(decodedText)
	filteredText := filterPastedText(cleanText)

	if len(filteredText) > 0 && (filteredText[0] == '/' || filteredText[0] == '~' || filteredText[0] == '.') {
		charBeforeCursor := ""
		if e.state.cursorCol > 0 {
			line := e.currentLine()
			if e.state.cursorCol-1 < len(line) {
				charBeforeCursor = string(line[e.state.cursorCol-1])
			}
		}
		if charBeforeCursor != "" && isWordCharString(charBeforeCursor) {
			filteredText = " " + filteredText
		}
	}

	pastedLines := strings.Split(filteredText, "\n")
	// Upstream measures the paste with String.length (UTF-16 code units).
	totalChars := ai.JSLength(filteredText)
	if len(pastedLines) > 10 || totalChars > 1000 {
		e.pasteCounter++
		pasteID := e.pasteCounter
		e.pastes[pasteID] = filteredText
		var marker string
		if len(pastedLines) > 10 {
			marker = "[paste #" + strconv.Itoa(pasteID) + " +" + strconv.Itoa(len(pastedLines)) + " lines]"
		} else {
			marker = "[paste #" + strconv.Itoa(pasteID) + " " + strconv.Itoa(totalChars) + " chars]"
		}
		e.insertTextAtCursorInternal(marker)
		return
	}

	e.insertTextAtCursorInternal(filteredText)
}

func filterPastedText(text string) string {
	needsFiltering := false
	for index := 0; index < len(text); {
		byteValue := text[index]
		if byteValue < utf8.RuneSelf {
			if byteValue < 32 && byteValue != '\n' {
				needsFiltering = true
				break
			}
			index++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[index:])
		if r == utf8.RuneError && size == 1 {
			needsFiltering = true
			break
		}
		index += size
	}
	if !needsFiltering {
		return text
	}

	var builder strings.Builder
	builder.Grow(len(text))
	for _, r := range text {
		if r == '\n' || r >= 32 {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

var csiCtrlPasteRegex = mustCompileRegex(`\x1b\[(\d+);5u`)

func isWordCharString(value string) bool {
	for _, r := range value {
		return r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
	}
	return false
}

func (e *Editor) addNewLineLocked() {
	e.cancelAutocompleteLocked()
	e.exitHistoryBrowsing()
	e.lastAction = ""
	e.pushUndoSnapshot()

	currentLine := e.currentLine()
	cursorCol := min(e.state.cursorCol, len(currentLine))
	before := currentLine[:cursorCol]
	after := currentLine[cursorCol:]

	e.state.lines[e.state.cursorLine] = before
	e.state.lines = append(e.state.lines, "")
	copy(e.state.lines[e.state.cursorLine+2:], e.state.lines[e.state.cursorLine+1:])
	e.state.lines[e.state.cursorLine+1] = after

	e.state.cursorLine++
	e.setCursorCol(0)

	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}
}

func (e *Editor) shouldSubmitOnBackslashEnter(data string, kb *KeybindingsManager) bool {
	if e.DisableSubmit {
		return false
	}
	if !MatchesKey(data, "enter") {
		return false
	}
	submitKeys := kb.GetKeys("tui.input.submit")
	hasShiftEnter := slices.Contains(submitKeys, "shift+enter") || slices.Contains(submitKeys, "shift+return")
	if !hasShiftEnter {
		return false
	}
	currentLine := e.currentLine()
	return e.state.cursorCol > 0 && e.state.cursorCol-1 < len(currentLine) && currentLine[e.state.cursorCol-1] == '\\'
}

func (e *Editor) submitValueLocked() {
	e.cancelAutocompleteLocked()
	e.removedTrigger = nil
	result := ai.JSTrim(e.expandPasteMarkersLocked(e.getTextLocked()))

	e.state = editorState{lines: []string{""}}
	// The layout holds several times the text; a hidden editor would keep it until it renders again.
	e.visualLayout = nil
	e.pastes = map[int]string{}
	e.pasteCounter = 0
	e.exitHistoryBrowsing()
	e.scrollOffset = 0
	e.undoStack.Clear()
	e.lastAction = ""

	if e.OnChange != nil {
		e.OnChange("")
	}
	if e.OnSubmit != nil {
		value := result
		e.pendingSubmit = &value
	}
}

func (e *Editor) handleBackspaceLocked() {
	e.exitHistoryBrowsing()
	e.lastAction = ""

	if e.state.cursorCol > 0 {
		e.pushUndoSnapshot()

		line := e.currentLine()
		cursorCol := min(e.state.cursorCol, len(line))
		beforeCursor := line[:cursorCol]
		segments := e.segmentLocked(beforeCursor, "grapheme")
		graphemeLength := 1
		lastSegment := ""
		if len(segments) > 0 {
			lastSegment = segments[len(segments)-1].Segment
			graphemeLength = len(lastSegment)
		}

		if match := pasteMarkerSingleRegex.FindStringSubmatch(lastSegment); match != nil {
			targetID := atoiSafe(match[1])
			delete(e.pastes, targetID)
			e.pasteCounter--

			var higherIDs []int
			for id := range e.pastes {
				if id > targetID {
					higherIDs = append(higherIDs, id)
				}
			}
			slices.Sort(higherIDs)
			for _, id := range higherIDs {
				e.pastes[id-1] = e.pastes[id]
				delete(e.pastes, id)
			}

			for index, lineValue := range e.state.lines {
				e.state.lines[index] = pasteMarkerRegex.ReplaceAllStringFunc(lineValue, func(fullMatch string) string {
					groups := pasteMarkerRegex.FindStringSubmatch(fullMatch)
					x := atoiSafe(groups[1])
					if x <= targetID {
						return fullMatch
					}
					return "[paste #" + strconv.Itoa(x-1) + groups[2] + "]"
				})
			}
		}

		line = e.currentLine()
		before := line[:min(e.state.cursorCol-graphemeLength, len(line))]
		after := line[min(e.state.cursorCol, len(line)):]
		e.state.lines[e.state.cursorLine] = before + after
		e.setCursorCol(e.state.cursorCol - graphemeLength)
	} else if e.state.cursorLine > 0 {
		e.pushUndoSnapshot()
		e.joinPreviousLineLocked()
	}

	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}

	if e.autocompleteState != "" {
		e.updateAutocompleteLocked()
	} else {
		// Slash-command context, or a symbol trigger such as @ or #.
		if e.isInSlashCommandContext(e.textBeforeCursor()) || e.isInTriggerContextLocked() {
			e.tryTriggerAutocompleteLocked()
		}
	}
}

func (e *Editor) setCursorCol(col int) {
	e.state.cursorCol = col
	e.preferredVisualCol = -1
	e.hasPreferredVisualCol = false
	e.hasSnappedFromCursor = false
}

// editorVisualLine is one visual row: a wrapped chunk of a logical line.
type editorVisualLine struct {
	logicalLine int
	startCol    int
	length      int
	text        string
}

// editorVisualLayout is the wrapped rows of the text at one width, and what
// they were built from. Cursor movement and rendering share it; without it
// every key wrapped the whole text several times (editor.ts VisualLayout).
type editorVisualLayout struct {
	width int
	// The logical lines the rows were built from, compared line by line to find out whether they are current.
	lines []string
	// Paste ids the rows were built with: lines with paste markers wrap their valid markers as one unit.
	pasteIDs map[int]bool
	// Wrapped chunks by logical line text, reused by the next build for lines that did not change.
	chunks map[string][]TextChunk
	rows   []editorVisualLine
	// firstRows[i] is the index of logical line i's first row.
	firstRows []int
}

func (e *Editor) moveToVisualLine(layout *editorVisualLayout, currentVisualLine int, targetVisualLine int) {
	visualLines := layout.rows
	if currentVisualLine < 0 || currentVisualLine >= len(visualLines) ||
		targetVisualLine < 0 || targetVisualLine >= len(visualLines) {
		return
	}
	currentVL := visualLines[currentVisualLine]
	targetVL := visualLines[targetVisualLine]

	// Upstream's visual columns are UTF-16 offsets within the visual line
	// (cursorCol - startCol over JS strings), so the sticky-column arithmetic
	// runs in code units and only the final cursor is a byte offset.
	currentText := e.lineText(currentVL.logicalLine)
	var currentVisualCol int
	if e.hasSnappedFromCursor {
		vlIndex := e.findVisualLineAtUnits(layout, currentVL.logicalLine, e.snappedFromUnits)
		snapVL := visualLines[vlIndex]
		currentVisualCol = e.snappedFromUnits - utf16Span(e.lineText(snapVL.logicalLine), 0, snapVL.startCol)
	} else {
		currentVisualCol = utf16Span(currentText, currentVL.startCol, e.state.cursorCol)
	}
	currentLength := utf16Span(currentText, currentVL.startCol, currentVL.startCol+currentVL.length)
	targetText := e.lineText(targetVL.logicalLine)
	targetLength := utf16Span(targetText, targetVL.startCol, targetVL.startCol+targetVL.length)

	isLastSourceSegment := currentVisualLine == len(visualLines)-1 ||
		visualLines[currentVisualLine+1].logicalLine != currentVL.logicalLine
	sourceMaxVisualCol := max(0, currentLength-1)
	if isLastSourceSegment {
		sourceMaxVisualCol = currentLength
	}

	isLastTargetSegment := targetVisualLine == len(visualLines)-1 ||
		visualLines[targetVisualLine+1].logicalLine != targetVL.logicalLine
	targetMaxVisualCol := max(0, targetLength-1)
	if isLastTargetSegment {
		targetMaxVisualCol = targetLength
	}

	moveToVisualCol := e.computeVerticalMoveColumn(currentVisualCol, sourceMaxVisualCol, targetMaxVisualCol)

	e.state.cursorLine = targetVL.logicalLine
	logicalLine := targetText
	targetCol, midSurrogate := byteOffsetAfterUTF16Units(logicalLine, targetVL.startCol, moveToVisualCol)
	e.state.cursorCol = targetCol

	// Snap the cursor to atomic segment boundaries (e.g. paste markers).
	for _, segment := range e.segmentLocked(logicalLine, "grapheme") {
		if segment.Index > e.state.cursorCol {
			break
		}
		if ai.JSLength(segment.Segment) <= 1 {
			continue
		}
		if e.state.cursorCol < segment.Index+len(segment.Segment) {
			isContinuation := segment.Index < targetVL.startCol
			isMovingDown := targetVisualLine > currentVisualLine
			if isContinuation && isMovingDown {
				segEnd := segment.Index + len(segment.Segment)
				next := targetVisualLine + 1
				for next < len(visualLines) && visualLines[next].logicalLine == targetVL.logicalLine &&
					visualLines[next].startCol < segEnd {
					next++
				}
				if next < len(visualLines) {
					e.moveToVisualLine(layout, currentVisualLine, next)
					return
				}
			}
			e.hasSnappedFromCursor = true
			e.snappedFromUnits = utf16Span(logicalLine, 0, e.state.cursorCol)
			if midSurrogate {
				e.snappedFromUnits++
			}
			e.state.cursorCol = segment.Index
			return
		}
	}
	e.hasSnappedFromCursor = false
}

// findVisualLineAtUnits is findVisualLineAt for a UTF-16 column, measuring
// each row's start in code units like upstream's findVisualLineAt.
func (e *Editor) findVisualLineAtUnits(layout *editorVisualLayout, line int, col int) int {
	visualLines := layout.rows
	if line < 0 || line >= len(layout.firstRows) {
		return len(visualLines) - 1
	}
	row := layout.firstRows[line]
	text := e.lineText(line)
	for row+1 < len(visualLines) && visualLines[row+1].logicalLine == line &&
		utf16Span(text, 0, visualLines[row+1].startCol) <= col {
		row++
	}
	return row
}

// lineText returns a logical line, or "" past the end.
func (e *Editor) lineText(index int) string {
	if index >= 0 && index < len(e.state.lines) {
		return e.state.lines[index]
	}
	return ""
}

// utf16Span counts the UTF-16 code units of text[start:end], clamped.
func utf16Span(text string, start, end int) int {
	start = max(0, min(start, len(text)))
	end = max(start, min(end, len(text)))
	return ai.JSLength(text[start:end])
}

// byteOffsetAfterUTF16Units advances units code units from byte offset start,
// clamped to the text like upstream's Math.min(col, line.length). Landing
// inside an astral rune's surrogate pair returns the rune's start and true.
func byteOffsetAfterUTF16Units(text string, start, units int) (int, bool) {
	start = max(0, min(start, len(text)))
	for index, r := range text[start:] {
		if units <= 0 {
			return start + index, false
		}
		width := 1
		if r > 0xFFFF {
			width = 2
		}
		if units < width {
			return start + index, true
		}
		units -= width
	}
	return len(text), false
}

func (e *Editor) computeVerticalMoveColumn(currentVisualCol int, sourceMaxVisualCol int, targetMaxVisualCol int) int {
	hasPreferred := e.hasPreferredVisualCol
	cursorInMiddle := currentVisualCol < sourceMaxVisualCol
	targetTooShort := targetMaxVisualCol < currentVisualCol

	if !hasPreferred || cursorInMiddle {
		if targetTooShort {
			e.preferredVisualCol = currentVisualCol
			e.hasPreferredVisualCol = true
			return targetMaxVisualCol
		}
		e.preferredVisualCol = -1
		e.hasPreferredVisualCol = false
		return currentVisualCol
	}

	targetCantFitPreferred := targetMaxVisualCol < e.preferredVisualCol
	if targetTooShort || targetCantFitPreferred {
		return targetMaxVisualCol
	}
	result := e.preferredVisualCol
	e.preferredVisualCol = -1
	e.hasPreferredVisualCol = false
	return result
}

func (e *Editor) moveToLineStart() {
	e.lastAction = ""
	e.setCursorCol(0)
}

func (e *Editor) moveToLineEnd() {
	e.lastAction = ""
	e.setCursorCol(len(e.currentLine()))
}

func (e *Editor) deleteToStartOfLineLocked() {
	e.exitHistoryBrowsing()
	currentLine := e.currentLine()

	if e.state.cursorCol > 0 {
		e.pushUndoSnapshot()
		deletedText := currentLine[:min(e.state.cursorCol, len(currentLine))]
		e.killRing.Push(deletedText, KillRingPushOptions{Prepend: true, Accumulate: e.lastAction == "kill"})
		e.lastAction = "kill"
		e.state.lines[e.state.cursorLine] = currentLine[min(e.state.cursorCol, len(currentLine)):]
		e.setCursorCol(0)
	} else if e.state.cursorLine > 0 {
		e.pushUndoSnapshot()
		e.killRing.Push("\n", KillRingPushOptions{Prepend: true, Accumulate: e.lastAction == "kill"})
		e.lastAction = "kill"
		e.joinPreviousLineLocked()
	}

	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}
}

func (e *Editor) deleteToEndOfLineLocked() {
	e.exitHistoryBrowsing()
	currentLine := e.currentLine()

	if e.state.cursorCol < len(currentLine) {
		e.pushUndoSnapshot()
		deletedText := currentLine[e.state.cursorCol:]
		e.killRing.Push(deletedText, KillRingPushOptions{Prepend: false, Accumulate: e.lastAction == "kill"})
		e.lastAction = "kill"
		e.state.lines[e.state.cursorLine] = currentLine[:e.state.cursorCol]
	} else if e.state.cursorLine < len(e.state.lines)-1 {
		e.pushUndoSnapshot()
		e.killRing.Push("\n", KillRingPushOptions{Prepend: false, Accumulate: e.lastAction == "kill"})
		e.lastAction = "kill"
		e.joinNextLineLocked()
	}

	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}
}

func (e *Editor) deleteWordBackwardsLocked() {
	e.exitHistoryBrowsing()
	currentLine := e.currentLine()

	if e.state.cursorCol == 0 {
		if e.state.cursorLine > 0 {
			e.pushUndoSnapshot()
			e.killRing.Push("\n", KillRingPushOptions{Prepend: true, Accumulate: e.lastAction == "kill"})
			e.lastAction = "kill"
			e.joinPreviousLineLocked()
		}
	} else {
		e.pushUndoSnapshot()
		wasKill := e.lastAction == "kill"
		oldCursorCol := e.state.cursorCol
		e.moveWordBackwardsLocked()
		deleteFrom := e.state.cursorCol
		e.setCursorCol(oldCursorCol)

		deletedText := currentLine[deleteFrom:min(e.state.cursorCol, len(currentLine))]
		e.killRing.Push(deletedText, KillRingPushOptions{Prepend: true, Accumulate: wasKill})
		e.lastAction = "kill"
		e.state.lines[e.state.cursorLine] = currentLine[:deleteFrom] + currentLine[min(e.state.cursorCol, len(currentLine)):]
		e.setCursorCol(deleteFrom)
	}

	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}
}

func (e *Editor) deleteWordForwardLocked() {
	e.exitHistoryBrowsing()
	currentLine := e.currentLine()

	if e.state.cursorCol >= len(currentLine) {
		if e.state.cursorLine < len(e.state.lines)-1 {
			e.pushUndoSnapshot()
			e.killRing.Push("\n", KillRingPushOptions{Prepend: false, Accumulate: e.lastAction == "kill"})
			e.lastAction = "kill"
			e.joinNextLineLocked()
		}
	} else {
		e.pushUndoSnapshot()
		wasKill := e.lastAction == "kill"
		oldCursorCol := e.state.cursorCol
		e.moveWordForwardsLocked()
		deleteTo := e.state.cursorCol
		e.setCursorCol(oldCursorCol)

		deletedText := currentLine[e.state.cursorCol:deleteTo]
		e.killRing.Push(deletedText, KillRingPushOptions{Prepend: false, Accumulate: wasKill})
		e.lastAction = "kill"
		e.state.lines[e.state.cursorLine] = currentLine[:e.state.cursorCol] + currentLine[deleteTo:]
	}

	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}
}

func (e *Editor) handleForwardDeleteLocked() {
	e.exitHistoryBrowsing()
	e.lastAction = ""
	currentLine := e.currentLine()

	if e.state.cursorCol < len(currentLine) {
		e.pushUndoSnapshot()
		afterCursor := currentLine[e.state.cursorCol:]
		segments := e.segmentLocked(afterCursor, "grapheme")
		graphemeLength := 1
		if len(segments) > 0 {
			graphemeLength = len(segments[0].Segment)
		}
		before := currentLine[:e.state.cursorCol]
		after := currentLine[min(e.state.cursorCol+graphemeLength, len(currentLine)):]
		e.state.lines[e.state.cursorLine] = before + after
	} else if e.state.cursorLine < len(e.state.lines)-1 {
		e.pushUndoSnapshot()
		e.joinNextLineLocked()
	}

	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}

	if e.autocompleteState != "" {
		e.updateAutocompleteLocked()
	} else {
		// Slash-command context, or a symbol trigger such as @ or #.
		if e.isInSlashCommandContext(e.textBeforeCursor()) || e.isInTriggerContextLocked() {
			e.tryTriggerAutocompleteLocked()
		}
	}
}

// findVisualLineAt returns the visual row index that contains the given
// logical position. Rows of a line are contiguous: a row holds the columns
// from its start to the next row's start, and the last row also holds the end
// of the line. A column past the end (an autocomplete provider may return one)
// stays on the line's last row.
func (e *Editor) findVisualLineAt(layout *editorVisualLayout, line int, col int) int {
	visualLines := layout.rows
	if line < 0 || line >= len(layout.firstRows) {
		return len(visualLines) - 1
	}
	row := layout.firstRows[line]
	for row+1 < len(visualLines) && visualLines[row+1].logicalLine == line && visualLines[row+1].startCol <= col {
		row++
	}
	return row
}

// findCurrentVisualLine returns the visual row index for the current cursor position.
func (e *Editor) findCurrentVisualLine(layout *editorVisualLayout) int {
	return e.findVisualLineAt(layout, e.state.cursorLine, e.state.cursorCol)
}

func (e *Editor) moveCursorLocked(deltaLine int, deltaCol int) {
	e.lastAction = ""
	layout := e.getVisualLayout(e.lastWidth)
	visualLines := layout.rows
	currentVisualLine := e.findCurrentVisualLine(layout)

	if deltaLine != 0 {
		targetVisualLine := currentVisualLine + deltaLine
		if targetVisualLine >= 0 && targetVisualLine < len(visualLines) {
			e.moveToVisualLine(layout, currentVisualLine, targetVisualLine)
		}
	}

	if deltaCol != 0 {
		currentLine := e.currentLine()
		if deltaCol > 0 {
			if e.state.cursorCol < len(currentLine) {
				segments := e.segmentLocked(currentLine[e.state.cursorCol:], "grapheme")
				advance := 1
				if len(segments) > 0 {
					advance = len(segments[0].Segment)
				}
				e.setCursorCol(e.state.cursorCol + advance)
			} else if e.state.cursorLine < len(e.state.lines)-1 {
				e.state.cursorLine++
				e.setCursorCol(0)
			} else if currentVisualLine >= 0 && currentVisualLine < len(visualLines) {
				vl := visualLines[currentVisualLine]
				e.preferredVisualCol = utf16Span(currentLine, vl.startCol, e.state.cursorCol)
				e.hasPreferredVisualCol = true
			}
		} else {
			if e.state.cursorCol > 0 {
				beforeCursor := currentLine[:min(e.state.cursorCol, len(currentLine))]
				segments := e.segmentLocked(beforeCursor, "grapheme")
				back := 1
				if len(segments) > 0 {
					back = len(segments[len(segments)-1].Segment)
				}
				e.setCursorCol(e.state.cursorCol - back)
			} else if e.state.cursorLine > 0 {
				e.state.cursorLine--
				e.setCursorCol(len(e.state.lines[e.state.cursorLine]))
			}
		}
	}

	if e.autocompleteState != "" {
		e.updateAutocompleteLocked()
	}
}

func (e *Editor) pageScrollLocked(direction int) {
	e.lastAction = ""
	terminalRows := 25
	if e.host != nil {
		terminalRows = e.host.Rows()
	}
	pageSize := max(5, terminalRows*3/10)

	layout := e.getVisualLayout(e.lastWidth)
	currentVisualLine := e.findCurrentVisualLine(layout)
	targetVisualLine := max(0, min(len(layout.rows)-1, currentVisualLine+direction*pageSize))
	e.moveToVisualLine(layout, currentVisualLine, targetVisualLine)
}

func (e *Editor) moveWordBackwardsLocked() {
	e.lastAction = ""
	currentLine := e.currentLine()
	if e.state.cursorCol == 0 {
		if e.state.cursorLine > 0 {
			e.state.cursorLine--
			e.setCursorCol(len(e.state.lines[e.state.cursorLine]))
		}
		return
	}
	e.setCursorCol(findWordWithSegmentation(currentLine, e.state.cursorCol, e, true))
}

func (e *Editor) moveWordForwardsLocked() {
	e.lastAction = ""
	currentLine := e.currentLine()
	if e.state.cursorCol >= len(currentLine) {
		if e.state.cursorLine < len(e.state.lines)-1 {
			e.state.cursorLine++
			e.setCursorCol(0)
		}
		return
	}
	e.setCursorCol(findWordWithSegmentation(currentLine, e.state.cursorCol, e, false))
}

// findWordWithSegmentation applies findWordBackward (or findWordForward) with
// the editor's paste-marker aware word segmentation and atomic markers.
func findWordWithSegmentation(text string, cursor int, e *Editor, backward bool) int {
	// The editor's segmentation merges paste markers into atomic segments; the
	// generic word navigation already treats single-paste-marker segments as
	// atomic, so the segmenter output is passed through.
	//
	// Upstream segments only the text before the cursor (backward) or from it
	// (forward), so a word-like segment never extends past the cursor. Passing
	// the whole line made a cursor inside a word land before the word start on
	// the backward move (a negative column, which the next edit sliced with)
	// and left the forward move with nothing to advance over (CR-210).
	cursor = clampEditorCursor(text, cursor)
	if backward {
		prefix := text[:cursor]
		return findWordBackwardSegments(cursor, e.segmentLocked(prefix, "word"))
	}
	suffix := text[cursor:]
	return cursor + findWordForwardSegments(suffix, 0, e.segmentLocked(suffix, "word"))
}

// clampEditorCursor keeps a cursor inside the text and on a UTF-8 boundary, so
// the prefix/suffix handed to the segmenter is valid even if a caller supplied
// an offset that splits a rune (the word-navigation contract is byte offsets).
func clampEditorCursor(text string, cursor int) int {
	cursor = min(max(cursor, 0), len(text))
	for cursor > 0 && cursor < len(text) && text[cursor]&0xC0 == 0x80 {
		cursor--
	}
	return cursor
}

func findWordBackwardSegments(cursor int, segments []editorSegment) int {
	if cursor <= 0 {
		return 0
	}
	segmentCount := 0
	for _, segment := range segments {
		if segment.Index >= cursor {
			break
		}
		segmentCount++
	}
	segments = segments[:segmentCount]
	newCursor := cursor

	for len(segments) > 0 {
		last := segments[len(segments)-1]
		if isPasteMarker(last.Segment) || !IsWhitespaceChar(last.Segment) {
			break
		}
		newCursor -= len(last.Segment)
		segments = segments[:len(segments)-1]
	}
	if len(segments) == 0 {
		return newCursor
	}

	last := segments[len(segments)-1]
	if isPasteMarker(last.Segment) {
		return newCursor - len(last.Segment)
	}
	if last.IsWordLike {
		lastPunctuationByte := -1
		for byteIndex, r := range last.Segment {
			if punctuationChars[r] {
				lastPunctuationByte = byteIndex
			}
		}
		if lastPunctuationByte < 0 {
			return newCursor - len(last.Segment)
		}
		// The punctuation set is ASCII, so its rune occupies one byte.
		trailingBytes := len(last.Segment) - lastPunctuationByte - 1
		return newCursor - trailingBytes
	}

	for len(segments) > 0 {
		last := segments[len(segments)-1]
		if isPasteMarker(last.Segment) || last.IsWordLike || IsWhitespaceChar(last.Segment) {
			break
		}
		newCursor -= len(last.Segment)
		segments = segments[:len(segments)-1]
	}
	return newCursor
}

func findWordForwardSegments(text string, cursor int, segments []editorSegment) int {
	if cursor >= len(text) {
		return len(text)
	}
	newCursor := cursor
	index := 0
	for index < len(segments) && segments[index].Index < cursor {
		index++
	}
	for index < len(segments) && IsWhitespaceChar(segments[index].Segment) && !isPasteMarker(segments[index].Segment) {
		newCursor += len(segments[index].Segment)
		index++
	}
	if index >= len(segments) {
		return newCursor
	}
	next := segments[index]
	if isPasteMarker(next.Segment) {
		return newCursor + len(next.Segment)
	}
	if next.IsWordLike {
		// Stop at the first ASCII punctuation inside the word-like segment.
		stopped := false
		for offset, r := range next.Segment {
			if punctuationChars[r] {
				newCursor += offset
				stopped = true
				break
			}
		}
		if !stopped {
			newCursor += len(next.Segment)
		}
		return newCursor
	}
	for index < len(segments) {
		current := segments[index]
		if isPasteMarker(current.Segment) || current.IsWordLike || IsWhitespaceChar(current.Segment) {
			break
		}
		newCursor += len(current.Segment)
		index++
	}
	return newCursor
}

func (e *Editor) yankLocked() {
	if e.killRing.Len() == 0 {
		return
	}
	e.pushUndoSnapshot()
	text, _ := e.killRing.Peek()
	e.insertYankedTextLocked(text)
	e.lastAction = "yank"
}

func (e *Editor) yankPopLocked() {
	if e.lastAction != "yank" || e.killRing.Len() <= 1 {
		return
	}
	e.pushUndoSnapshot()
	e.deleteYankedTextLocked()
	e.killRing.Rotate()
	text, _ := e.killRing.Peek()
	e.insertYankedTextLocked(text)
	e.lastAction = "yank"
}

func (e *Editor) insertYankedTextLocked(text string) {
	e.exitHistoryBrowsing()
	lines := strings.Split(text, "\n")

	if len(lines) == 1 {
		currentLine := e.currentLine()
		cursorCol := min(e.state.cursorCol, len(currentLine))
		e.state.lines[e.state.cursorLine] = currentLine[:cursorCol] + text + currentLine[cursorCol:]
		e.setCursorCol(cursorCol + len(text))
	} else {
		currentLine := e.currentLine()
		cursorCol := min(e.state.cursorCol, len(currentLine))
		before := currentLine[:cursorCol]
		after := currentLine[cursorCol:]

		e.state.lines[e.state.cursorLine] = before + lines[0]
		for i := 1; i < len(lines)-1; i++ {
			insertAt := e.state.cursorLine + i
			e.state.lines = append(e.state.lines, "")
			copy(e.state.lines[insertAt+1:], e.state.lines[insertAt:])
			e.state.lines[insertAt] = lines[i]
		}
		lastLineIndex := e.state.cursorLine + len(lines) - 1
		e.state.lines = append(e.state.lines, "")
		copy(e.state.lines[lastLineIndex+1:], e.state.lines[lastLineIndex:])
		e.state.lines[lastLineIndex] = lines[len(lines)-1] + after

		e.state.cursorLine = lastLineIndex
		e.setCursorCol(len(lines[len(lines)-1]))
	}

	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}
}

func (e *Editor) deleteYankedTextLocked() {
	yankedText, ok := e.killRing.Peek()
	if !ok {
		return
	}
	yankLines := strings.Split(yankedText, "\n")

	if len(yankLines) == 1 {
		currentLine := e.currentLine()
		deleteLen := len(yankedText)
		before := currentLine[:max(0, min(e.state.cursorCol-deleteLen, len(currentLine)))]
		after := currentLine[min(e.state.cursorCol, len(currentLine)):]
		e.state.lines[e.state.cursorLine] = before + after
		e.setCursorCol(e.state.cursorCol - deleteLen)
	} else {
		startLine := e.state.cursorLine - (len(yankLines) - 1)
		startLineText := ""
		if startLine >= 0 && startLine < len(e.state.lines) {
			startLineText = e.state.lines[startLine]
		}
		startCol := len(startLineText) - len(yankLines[0])

		afterCursor := ""
		if e.state.cursorLine < len(e.state.lines) {
			currentLine := e.state.lines[e.state.cursorLine]
			afterCursor = currentLine[min(e.state.cursorCol, len(currentLine)):]
		}
		beforeYank := startLineText[:max(0, min(startCol, len(startLineText)))]

		newLines := append([]string(nil), e.state.lines[:startLine]...)
		newLines = append(newLines, beforeYank+afterCursor)
		if e.state.cursorLine+1 <= len(e.state.lines) {
			newLines = append(newLines, e.state.lines[e.state.cursorLine+1:]...)
		}
		e.state.lines = newLines

		e.state.cursorLine = startLine
		e.setCursorCol(startCol)
	}

	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}
}

func (e *Editor) pushUndoSnapshot() {
	snapshot := editorSnapshot{pasteCounter: e.pasteCounter}
	snapshot.state = e.state
	snapshot.state.lines = append([]string(nil), e.state.lines...)
	snapshot.pastes = map[int]string{}
	maps.Copy(snapshot.pastes, e.pastes)
	e.undoStack.Push(snapshot)
}

func (e *Editor) undoLocked() {
	e.exitHistoryBrowsing()
	snapshot, ok := e.undoStack.Pop()
	if !ok {
		return
	}
	e.removedTrigger = nil
	e.state = snapshot.state
	e.state.lines = append([]string(nil), snapshot.state.lines...)
	e.pastes = snapshot.pastes
	e.pasteCounter = snapshot.pasteCounter
	e.lastAction = ""
	e.preferredVisualCol = -1
	e.hasPreferredVisualCol = false
	if e.OnChange != nil {
		e.OnChange(e.getTextLocked())
	}
}

func (e *Editor) jumpToChar(char string, direction string) {
	e.lastAction = ""
	isForward := direction == "forward"
	lines := e.state.lines

	if isForward {
		for lineIndex := e.state.cursorLine; lineIndex < len(lines); lineIndex++ {
			line := lines[lineIndex]
			searchFrom := 0
			if lineIndex == e.state.cursorLine {
				searchFrom = e.state.cursorCol + 1
			}
			offset, ok := indexOfRuneFrom(line, char, searchFrom)
			if ok {
				e.state.cursorLine = lineIndex
				e.setCursorCol(offset)
				return
			}
		}
		return
	}
	for lineIndex := e.state.cursorLine; lineIndex >= 0; lineIndex-- {
		line := lines[lineIndex]
		if lineIndex == e.state.cursorLine {
			// JavaScript lastIndexOf takes the largest start position <=
			// position, clamping a negative position to 0; position is UTF-16.
			searchFromUnits := 0
			if e.state.cursorCol > 0 {
				cursorByte := min(e.state.cursorCol, len(line))
				searchFromUnits = max(0, ai.JSLength(line[:cursorByte])-1)
			}
			offset, ok := lastIndexOfRuneAtPosition(line, char, searchFromUnits)
			if ok {
				e.state.cursorLine = lineIndex
				e.setCursorCol(offset)
				return
			}
			continue
		}
		if offset := strings.LastIndex(line, char); offset >= 0 {
			e.state.cursorLine = lineIndex
			e.setCursorCol(offset)
			return
		}
	}
}

func indexOfRuneFrom(text string, target string, from int) (int, bool) {
	if from > len(text) {
		return 0, false
	}
	index := strings.Index(text[from:], target)
	if index < 0 {
		return 0, false
	}
	return from + index, true
}

func lastIndexOfRuneAtPosition(text string, target string, positionUnits int) (int, bool) {
	searchEnd := len(text)
	for searchEnd > 0 {
		index := strings.LastIndex(text[:searchEnd], target)
		if index < 0 {
			return 0, false
		}
		if ai.JSLength(text[:index]) <= positionUnits {
			return index, true
		}
		searchEnd = index + len(target) - 1
	}
	return 0, false
}

// ---- Autocomplete integration ----

func (e *Editor) isSlashMenuAllowed() bool { return e.state.cursorLine == 0 }

func (e *Editor) isAtStartOfMessage() bool {
	if !e.isSlashMenuAllowed() {
		return false
	}
	beforeCursor := e.textBeforeCursor()
	// Upstream uses String.prototype.trim (the full JS whitespace set).
	trimmed := strings.TrimFunc(beforeCursor, isWhitespaceRune)
	return trimmed == "" || trimmed == "/"
}

// isInSlashCommandNameContext reports whether the cursor sits in a slash command
// name ("/mo"), not in an argument ("/model cla") or a path ("/open /tm").
func (e *Editor) isInSlashCommandNameContext(textBeforeCursor string) bool {
	return e.isInSlashCommandContext(textBeforeCursor) &&
		!strings.Contains(strings.TrimLeftFunc(textBeforeCursor, isWhitespaceRune), " ")
}

func (e *Editor) isInSlashCommandContext(textBeforeCursor string) bool {
	return e.isSlashMenuAllowed() && strings.HasPrefix(strings.TrimLeftFunc(textBeforeCursor, isWhitespaceRune), "/")
}

func (e *Editor) getBestAutocompleteMatchIndex(items []AutocompleteItem, prefix string) int {
	if prefix == "" {
		return -1
	}
	firstPrefixIndex := -1
	for i, item := range items {
		if item.Value == prefix {
			return i
		}
		if firstPrefixIndex == -1 && strings.HasPrefix(item.Value, prefix) {
			firstPrefixIndex = i
		}
	}
	return firstPrefixIndex
}

func (e *Editor) createAutocompleteListLocked(prefix string, items []AutocompleteItem) *SelectList {
	var layout SelectListLayoutOptions
	if strings.HasPrefix(prefix, "/") {
		layout = slashCommandSelectListLayout
	}
	selectItems := make([]SelectItem, 0, len(items))
	for _, item := range items {
		selectItems = append(selectItems, SelectItem(item))
	}
	list := NewSelectList(selectItems, e.autocompleteMaxVisible, e.theme.SelectList, layout)
	list.OnSelect = func(selected SelectItem) {
		if e.autocompleteProvider == nil {
			return
		}
		if prefix, ok := e.currentAutocompletePrefixLocked(); ok {
			e.insertCompletionLocked(autocompleteItemFromSelect(selected), prefix)
		}
		e.cancelAutocompleteLocked()
		if e.OnChange != nil {
			e.OnChange(e.getTextLocked())
		}
	}
	return list
}

func autocompleteItemFromSelect(item SelectItem) AutocompleteItem {
	return AutocompleteItem(item)
}

func (e *Editor) tryTriggerAutocompleteLocked() {
	e.requestAutocompleteLocked(false, false)
}

func (e *Editor) handleTabCompletionLocked() {
	if e.autocompleteProvider == nil {
		return
	}
	beforeCursor := e.completionTextBeforeCursorLocked()
	if e.isInSlashCommandNameContext(beforeCursor) {
		e.requestAutocompleteLocked(false, true)
		return
	}
	e.requestAutocompleteLocked(true, true)
}

func (e *Editor) requestAutocompleteLocked(force bool, explicitTab bool) {
	if e.autocompleteProvider == nil {
		return
	}
	if force {
		if trigger, ok := e.autocompleteProvider.(FileCompletionTrigger); ok {
			viewLines, viewCursorCol, _ := e.completionViewLocked()
			if !trigger.ShouldTriggerFileCompletion(viewLines, e.state.cursorLine, viewCursorCol) {
				return
			}
		}
	}

	poster, canPost := e.host.(EditorPoster)
	e.cancelAutocompleteRequestLocked()

	if !canPost {
		// No owner-loop handoff (test doubles or a nil host): keep the
		// synchronous provider call so editor state stays on one goroutine.
		viewLines, viewCursorCol, _ := e.completionViewLocked()
		suggestions := e.autocompleteProvider.GetSuggestions(
			context.Background(), viewLines, e.state.cursorLine, viewCursorCol, force)
		e.applyAutocompleteResultLocked(suggestions, force, explicitTab)
		return
	}

	startToken := e.autocompleteStartToken
	if delay := e.getAutocompleteDebounceDelayLocked(force, explicitTab); delay > 0 {
		e.autocompleteDebounce = autocompleteAfter(delay, func() {
			poster.Post(func() { e.startAutocompleteRequestLocked(startToken, force, explicitTab) })
		})
		return
	}
	e.startAutocompleteRequestLocked(startToken, force, explicitTab)
}

// getAutocompleteDebounceDelayLocked ports editor.ts getAutocompleteDebounceMs:
// forced and explicit-Tab requests run immediately; a trigger token waits for the
// attachment debounce.
func (e *Editor) getAutocompleteDebounceDelayLocked(force bool, explicitTab bool) time.Duration {
	if explicitTab || force {
		return 0
	}
	if editorTriggerMatch(e.completionTextBeforeCursorLocked(), e.autocompleteTriggers) {
		return autocompleteDebounceDelay
	}
	return 0
}

// startAutocompleteRequestLocked runs one provider call off the owner loop and
// posts the result back (editor.ts startAutocompleteRequest/runAutocompleteRequest).
func (e *Editor) startAutocompleteRequestLocked(startToken int, force bool, explicitTab bool) {
	if e.autocompleteProvider == nil || startToken != e.autocompleteStartToken {
		return
	}
	poster, ok := e.host.(EditorPoster)
	if !ok {
		return
	}

	previousDone := e.autocompleteRequestDone
	requestDone := make(chan struct{})
	e.autocompleteRequestDone = requestDone
	start := func() {
		if e.autocompleteProvider == nil || startToken != e.autocompleteStartToken {
			close(requestDone)
			return
		}

		viewLines, viewCursorCol, _ := e.completionViewLocked()
		snapshotLines := append([]string(nil), viewLines...)
		snapshotLine, snapshotCol := e.state.cursorLine, e.state.cursorCol
		snapshotText := e.getTextLocked()

		ctx, cancel := context.WithCancel(context.Background())
		e.autocompleteCancel = cancel
		e.autocompleteRequestID++
		requestID := e.autocompleteRequestID
		provider := e.autocompleteProvider
		go func() {
			suggestions := provider.GetSuggestions(ctx, snapshotLines, snapshotLine, viewCursorCol, force)
			poster.Post(func() {
				defer close(requestDone)
				if ctx.Err() != nil || requestID != e.autocompleteRequestID {
					return
				}
				if e.getTextLocked() != snapshotText || e.state.cursorLine != snapshotLine || e.state.cursorCol != snapshotCol {
					return
				}
				e.autocompleteCancel = nil
				e.applyAutocompleteResultLocked(suggestions, force, explicitTab)
			})
		}()
	}

	if previousDone == nil {
		start()
		return
	}
	go func() {
		<-previousDone
		poster.Post(start)
	}()
}

// isRemovedTriggerToken reports whether token, starting at a removed trigger,
// is still the unquoted path or open quoted path the completion inserted
// (editor.ts removedTriggerTokenRegex).
func isRemovedTriggerToken(token string) bool {
	if strings.HasPrefix(token, `"`) && !strings.Contains(token[1:], `"`) {
		return true
	}
	return !strings.ContainsFunc(token, isAutocompleteSeparator)
}

func (e *Editor) effectiveCursorLine() int {
	if e.state.cursorLine < 0 || e.state.cursorLine >= len(e.state.lines) {
		return -1
	}
	return e.state.cursorLine
}

// completionViewLocked returns the lines and cursor column the provider sees:
// the editor's own, or, while the cursor is still in the token of a removed
// trigger, with that trigger back in place. It forgets the trigger once the
// token changed (an edit before it, the inserted text shortened, the cursor
// elsewhere) (editor.ts completionView).
func (e *Editor) completionViewLocked() ([]string, int, *removedTriggerInfo) {
	lines, cursorCol := e.state.lines, e.state.cursorCol
	trigger := e.removedTrigger
	if trigger == nil {
		return lines, cursorCol, nil
	}
	line := ""
	if cursorLine := e.effectiveCursorLine(); cursorLine >= 0 && cursorLine < len(lines) {
		line = lines[cursorLine]
	}
	if trigger.line != e.state.cursorLine || cursorCol < trigger.col || len(line) < trigger.col || cursorCol > len(line) {
		e.removedTrigger = nil
		return lines, cursorCol, nil
	}
	token := line[trigger.col:cursorCol]
	if !strings.HasPrefix(line, trigger.before) || !strings.HasPrefix(token, trigger.inserted) ||
		!isRemovedTriggerToken(token) {
		e.removedTrigger = nil
		return lines, cursorCol, nil
	}
	viewLines := append([]string(nil), lines...)
	viewLines[e.state.cursorLine] = trigger.before + trigger.trigger + line[trigger.col:]
	return viewLines, cursorCol + len(trigger.trigger), trigger
}

// completionTextBeforeCursorLocked is the text before the cursor as the
// provider sees it: every completion decision reads this.
func (e *Editor) completionTextBeforeCursorLocked() string {
	viewLines, viewCursorCol, _ := e.completionViewLocked()
	line := ""
	if cursorLine := e.effectiveCursorLine(); cursorLine >= 0 && cursorLine < len(viewLines) {
		line = viewLines[cursorLine]
	}
	if viewCursorCol < 0 {
		viewCursorCol = 0
	}
	if viewCursorCol > len(line) {
		viewCursorCol = len(line)
	}
	return line[:viewCursorCol]
}

// isInTriggerContextLocked reports whether the text before the cursor, with a
// removed trigger back in place, continues a symbol-based completion.
func (e *Editor) isInTriggerContextLocked() bool {
	return editorTriggerMatch(e.completionTextBeforeCursorLocked(), e.autocompleteTriggers)
}

// insertCompletionLocked applies a completion item to the editor's text, given
// the prefix it replaces before the cursor. The provider works on
// completionView, so the editor maps its result back: a trigger the view put
// back that the provider left in place is removed again, and the item's own
// trigger is removed and remembered so completion continues inside the plain
// value (editor.ts insertCompletion).
func (e *Editor) insertCompletionLocked(item AutocompleteItem, prefix string) {
	if e.autocompleteProvider == nil {
		return
	}
	e.pushUndoSnapshot()
	e.lastAction = ""
	viewLines, viewCursorCol, shown := e.completionViewLocked()
	cursorLine := e.state.cursorLine
	result := e.autocompleteProvider.ApplyCompletion(viewLines, cursorLine, viewCursorCol, item, prefix)

	// Completion text can come from a provider reading untrusted file names
	// (D342, D452): sanitize before the buffer and mapping see it.
	lines := make([]string, len(result.Lines))
	for index, line := range result.Lines {
		lines[index] = SanitizeUntrustedText(line)
	}
	e.state.lines = lines
	e.state.cursorLine = result.CursorLine
	cursorCol := result.CursorCol
	if result.CursorLine >= 0 && result.CursorLine < len(lines) {
		cursorCol = min(cursorCol, len(lines[result.CursorLine]))
	}
	e.setCursorCol(cursorCol)
	e.removedTrigger = nil

	// The provider replaces prefix before the cursor and keeps the rest of the
	// line; a provider that rewrote more leaves nothing to map back.
	start := viewCursorCol - len(prefix)
	line := ""
	if cursorLine >= 0 && cursorLine < len(lines) {
		line = lines[cursorLine]
	}
	viewLine := ""
	if cursorLine >= 0 && cursorLine < len(viewLines) {
		viewLine = viewLines[cursorLine]
	}
	if result.CursorLine != cursorLine || start < 0 || start > len(line) || start > len(viewLine) ||
		!strings.HasPrefix(line, viewLine[:start]) {
		return
	}
	// A trigger the view put back before the replaced range is still in the
	// provider's result.
	if shown != nil && shown.col < start {
		triggerEnd := shown.col + len(shown.trigger)
		if triggerEnd <= len(line) {
			line = line[:shown.col] + line[triggerEnd:]
			start -= len(shown.trigger)
			cursorCol -= len(shown.trigger)
		}
	}
	trigger := item.Trigger
	if trigger != "" && strings.HasPrefix(item.Value, trigger) &&
		start <= len(line) && strings.HasPrefix(line[start:], trigger) &&
		cursorCol >= start+len(trigger) {
		line = line[:start] + line[start+len(trigger):]
		cursorCol -= len(trigger)
		insertedEnd := start + len(item.Value) - len(trigger)
		if insertedEnd > cursorCol {
			insertedEnd = cursorCol
		}
		if insertedEnd < start {
			insertedEnd = start
		}
		e.removedTrigger = &removedTriggerInfo{
			trigger: trigger,
			line:    cursorLine,
			col:     start,
			before:  line[:start],
			// Without the space after a file, so a backspace back into it
			// continues the completion as before.
			inserted: line[start:insertedEnd],
		}
	}
	if cursorLine >= 0 && cursorLine < len(e.state.lines) {
		e.state.lines[cursorLine] = line
		e.setCursorCol(cursorCol)
	}
}

// currentAutocompletePrefixLocked returns the prefix to apply the open list's
// item with. The list was computed for a token, and the text may have changed
// since (a key typed before the refreshed list arrived): the item replaces the
// token as it is now. It reports false when the cursor left the token or the
// text before it changed (editor.ts currentAutocompletePrefix).
func (e *Editor) currentAutocompletePrefixLocked() (string, bool) {
	token := e.autocompleteToken
	if token == nil || token.start < 0 || e.state.cursorLine != token.line {
		return "", false
	}
	viewLines, viewCursorCol, _ := e.completionViewLocked()
	line := ""
	if token.line >= 0 && token.line < len(viewLines) {
		line = viewLines[token.line]
	}
	if viewCursorCol < token.start || token.start > len(line) || !strings.HasPrefix(line, token.before) {
		return "", false
	}
	text := line[token.start:min(viewCursorCol, len(line))]
	if text == token.text {
		return token.prefix, true
	}
	return text, true
}

// applySelectedCompletionLocked inserts the selected autocomplete suggestion
// and closes the menu. It returns "none" if nothing was selected and "stale"
// if the list no longer fits the text (closed without a change).
func (e *Editor) applySelectedCompletionLocked() string {
	if e.autocompleteState == "" || e.autocompleteList == nil || e.autocompleteProvider == nil {
		return "none"
	}
	selected, ok := e.autocompleteList.GetSelectedItem()
	if !ok {
		return "none"
	}
	prefix, current := e.currentAutocompletePrefixLocked()
	if current {
		e.insertCompletionLocked(autocompleteItemFromSelect(selected), prefix)
	}
	e.cancelAutocompleteLocked()
	if !current {
		return "stale"
	}
	return "applied"
}

// applyCompletionResultLocked installs a provider's completion. The item can come
// from a provider that reads the filesystem (an @-completion lists file names, and
// a cloned repository can hold one with escape sequences), so the text it inserts
// is untrusted for the terminal. Sanitizing here keeps the buffer and the cursor
// in step, which a render-time fix could not do without moving every column
// (D342, D452).
func (e *Editor) applyCompletionResultLocked(result CompletionResult) {
	lines := make([]string, len(result.Lines))
	for index, line := range result.Lines {
		lines[index] = SanitizeUntrustedText(line)
	}
	e.state.lines = lines
	e.state.cursorLine = result.CursorLine
	column := result.CursorCol
	if result.CursorLine >= 0 && result.CursorLine < len(lines) {
		column = min(column, len(lines[result.CursorLine]))
	}
	e.setCursorCol(column)
}

// applyAutocompleteResultLocked ports runAutocompleteRequest's tail: empty
// results clear the popup, a forced single Tab completion applies directly, and
// anything else becomes the suggestion list.
func (e *Editor) applyAutocompleteResultLocked(suggestions *AutocompleteSuggestions, force bool, explicitTab bool) {
	if suggestions == nil || len(suggestions.Items) == 0 {
		e.cancelAutocompleteLocked()
		e.requestRender()
		return
	}

	if force && explicitTab && len(suggestions.Items) == 1 {
		e.insertCompletionLocked(suggestions.Items[0], suggestions.Prefix)
		if e.OnChange != nil {
			e.OnChange(e.getTextLocked())
		}
		e.requestRender()
		return
	}

	state := "regular"
	if force {
		state = "force"
	}
	e.applyAutocompleteSuggestionsLocked(suggestions, state)
	e.requestRender()
}

func (e *Editor) applyAutocompleteSuggestionsLocked(suggestions *AutocompleteSuggestions, state string) {
	e.autocompletePrefix = suggestions.Prefix
	viewLines, viewCursorCol, _ := e.completionViewLocked()
	line := ""
	if cursorLine := e.effectiveCursorLine(); cursorLine >= 0 && cursorLine < len(viewLines) {
		line = viewLines[cursorLine]
	}
	start := viewCursorCol - len(suggestions.Prefix)
	before := ""
	if start >= 0 && start <= len(line) {
		before = line[:start]
	}
	text := ""
	if start >= 0 && start <= len(line) && viewCursorCol >= start {
		text = line[start:min(viewCursorCol, len(line))]
	}
	e.autocompleteToken = &autocompleteTokenInfo{
		line:   e.state.cursorLine,
		start:  start,
		before: before,
		text:   text,
		prefix: suggestions.Prefix,
	}
	e.autocompleteList = e.createAutocompleteListLocked(suggestions.Prefix, suggestions.Items)
	if bestMatchIndex := e.getBestAutocompleteMatchIndex(suggestions.Items, suggestions.Prefix); bestMatchIndex >= 0 {
		e.autocompleteList.SetSelectedIndex(bestMatchIndex)
	}
	e.autocompleteState = state
}

func (e *Editor) cancelAutocompleteRequestLocked() {
	e.autocompleteStartToken++
	if e.autocompleteDebounce != nil {
		e.autocompleteDebounce.Stop()
		e.autocompleteDebounce = nil
	}
	if e.autocompleteCancel != nil {
		e.autocompleteCancel()
		e.autocompleteCancel = nil
	}
}

func (e *Editor) clearAutocompleteUILocked() {
	e.autocompleteState = ""
	e.autocompleteList = nil
	e.autocompletePrefix = ""
	e.autocompleteToken = nil
}

func (e *Editor) cancelAutocompleteLocked() {
	e.cancelAutocompleteRequestLocked()
	e.clearAutocompleteUILocked()
}

// IsShowingAutocomplete reports whether the suggestion list is visible.
func (e *Editor) IsShowingAutocomplete() bool {
	return e.autocompleteState != ""
}

func (e *Editor) updateAutocompleteLocked() {
	if e.autocompleteState == "" || e.autocompleteProvider == nil {
		return
	}
	e.requestAutocompleteLocked(e.autocompleteState == "force", false)
}

func (e *Editor) setAutocompleteTriggerCharactersLocked(triggerCharacters []string) {
	next := append([]string(nil), defaultAutocompleteTriggerCharacters...)
	for _, character := range triggerCharacters {
		// Upstream accepts a trigger only when String.length === 1 (UTF-16).
		if ai.JSLength(character) != 1 || character == "/" || IsWhitespaceChar(character) ||
			slices.Contains(next, character) {
			continue
		}
		next = append(next, character)
	}
	e.autocompleteTriggers = next
}

// segmentLocked segments text with paste-marker awareness.
func (e *Editor) segmentLocked(text string, mode string) []editorSegment {
	validIDs := make(map[int]bool, len(e.pastes))
	for id := range e.pastes {
		validIDs[id] = true
	}
	return segmentWithMarkers(text, mode, validIDs)
}

var _ Component = (*Editor)(nil)
var _ Focusable = (*Editor)(nil)
var _ MouseHandler = (*Editor)(nil)
