package interactive

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// bashPreviewLines is the collapsed bash output preview height.
const bashPreviewLines = 5

func formatShellCall(args map[string]any, prompt string, theme *Theme, language ...string) string {
	command, commandOK := argString(args, "command")
	timeoutSuffix := ""
	// Upstream tests the raw argument for truthiness and interpolates it
	// verbatim, so a string or a bool timeout is labelled too.
	if timeout, ok := args["timeout"]; ok && jsTruthy(timeout) {
		timeoutSuffix = theme.Fg("muted", " (timeout "+ai.JSValueToString(timeout)+"s)")
	}
	var commandDisplay string
	if !commandOK {
		commandDisplay = invalidArgText(theme)
	} else if command == "" {
		commandDisplay = theme.Fg("toolOutput", "...")
	} else {
		// D873/D874: the command line uses the shell command scopes of VS Code's
		// bash or PowerShell grammar while upstream renders the whole header in
		// toolTitle.
		highlighted := highlightShellCommand(command, theme)
		if len(language) > 0 && language[0] == "powershell" {
			highlighted = highlightPowerShellCommand(command, theme)
		}
		return theme.Fg("toolTitle", theme.Bold(prompt+" ")) + theme.Bold(highlighted) + timeoutSuffix
	}
	return theme.Fg("toolTitle", theme.Bold(prompt+" "+commandDisplay)) + timeoutSuffix
}

// bashResultState caches the collapsed preview. Command output is
// append-only while the tool streams, so the visual-line count of the
// already-seen prefix and the rendered tail are carried between frames:
// re-wrapping the whole output on every chunk was O(output) and stalled the
// loop on large command output.
type bashResultState struct {
	cachedOutput   string
	cachedWidth    int
	hasCached      bool
	cachedRendered []string

	countWidth  int
	countedText string
	totalVisual int

	// expanded caches the full (expanded) output; see bashExpandedComponent.
	expandedOutput   string
	expandedWidth    int
	expandedConsumed int
	expandedComplete []string
	expandedRendered []string
	expandedHasCache bool
}

// backgroundHandleDetails is the detail a call moved to the background carries
// in place of its result (D538). The frame renders none of it: the call keeps
// its ordinary tool frame, and the start notice says it is running.
type backgroundHandleDetails struct {
	Handle string `json:"backgroundHandle"`
}

func rebuildBashResult(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme,
	showImages bool, state *bashResultState) []tui.Component {
	// A displaced call's result is a status for the model, not output: the start
	// notice says the call is running, so the frame shows nothing for it (D538).
	if isBackgroundHandle(result) {
		return nil
	}
	children := make([]tui.Component, 0, 3)
	output := ai.JSTrim(GetTextOutput(result, showImages))
	var truncation *coding.TruncationResult
	var fullOutputPath, fullOutputError string
	if details := toolDetailsFrom[coding.BashToolDetails](result.Details); details != nil {
		if details.Truncation != nil {
			truncation = details.Truncation
		}
		if details.FullOutputPath != nil {
			fullOutputPath = *details.FullOutputPath
		}
		if details.FullOutputError != nil {
			fullOutputError = *details.FullOutputError
		}
	}
	// The model's footer names the file or why it could not be saved; the warning
	// below says the same (renderers/bash.ts, pi v1.7.0).
	footerMarker := fullOutputPath
	if footerMarker == "" {
		footerMarker = fullOutputError
	}
	if !options.IsPartial && truncation != nil && truncation.Truncated && footerMarker != "" &&
		strings.HasSuffix(output, "]") {
		if footerStart := strings.LastIndex(output, "\n\n["); footerStart != -1 &&
			strings.Contains(output[footerStart:], footerMarker) {
			output = strings.TrimRight(output[:footerStart], " \t\n")
		}
	}
	if output != "" {
		if options.Expanded {
			children = append(children, &bashExpandedComponent{output: output, state: state, theme: theme})
		} else {
			// The collapsed preview styles and wraps only the lines it shows;
			// styling the whole output here was the per-chunk cost.
			children = append(children, &bashPreviewComponent{output: output, state: state, theme: theme})
		}
	}
	if (truncation != nil && truncation.Truncated) || fullOutputPath != "" || fullOutputError != "" {
		warnings := make([]string, 0, 2)
		if fullOutputPath != "" {
			warnings = append(warnings, "Full output: "+fullOutputPath)
		} else if fullOutputError != "" {
			warnings = append(warnings, "Could not save the full output: "+fullOutputError)
		}
		if truncation != nil && truncation.Truncated {
			if truncation.TruncatedBy == "lines" {
				warnings = append(warnings, fmt.Sprintf("Truncated: showing %d of %d lines",
					truncation.OutputLines, truncation.TotalLines))
			} else {
				bytes := int64(truncation.MaxBytes)
				if bytes <= 0 {
					bytes = int64(coding.DefaultMaxBytes)
				}
				warnings = append(warnings, fmt.Sprintf("Truncated: %d lines shown (%s limit)",
					truncation.OutputLines, coding.FormatSize(bytes)))
			}
		}
		children = append(children, tui.NewText("\n"+theme.Fg("warning", "["+strings.Join(warnings, ". ")+"]"), 0, 0, nil))
	}
	return children
}

// bashPreviewComponent renders the collapsed streaming preview.
type bashPreviewComponent struct {
	expandHint string // captured by D205 detached snapshots
	output     string
	state      *bashResultState
	theme      *Theme
}

// styleBashOutput applies the tool-output style per logical line.
func styleBashOutput(output string, theme *Theme) string {
	lines := strings.Split(output, "\n")
	for index, line := range lines {
		lines[index] = theme.Fg("toolOutput", line)
	}
	return strings.Join(lines, "\n")
}

func (c *bashPreviewComponent) Render(width int) []string {
	state := c.state
	if state.hasCached && state.cachedWidth == width && state.cachedOutput == c.output {
		return state.cachedRendered
	}

	tail := c.tailVisualLines(width)
	skipped := max(c.visualLineCount(width)-len(tail), 0)

	lines := make([]string, 0, len(tail)+2)
	lines = append(lines, "")
	if skipped > 0 {
		expandHint := c.expandHint
		if expandHint == "" {
			expandHint = KeyHint("app.tools.expand", "to expand")
		}
		hint := c.theme.Fg("muted", fmt.Sprintf("... (%d%s", skipped, pluralEarlierLines(skipped))) +
			" " + expandHint + c.theme.Fg("muted", ")")
		lines = append(lines, tui.TruncateToWidth(hint, width, "...", false))
	}
	lines = append(lines, tail...)

	state.cachedOutput = c.output
	state.cachedWidth = width
	state.cachedRendered = lines
	state.hasCached = true
	return lines
}

// wrappedLineCount is how many visual lines one logical line wraps to, matching
// tui.Text.Render (tabs become three spaces; a blank line still occupies one).
func wrappedLineCount(line string, contentWidth int) int {
	contentWidth = max(contentWidth, 1)
	if count, ok := plainWrappedLineCount(line, contentWidth); ok {
		return count
	}
	wrapped := tui.WrapTextWithAnsi(strings.ReplaceAll(line, "\t", "   "), contentWidth)
	if len(wrapped) == 0 {
		return 1
	}
	return len(wrapped)
}

// plainWrappedLineCount counts the visual lines of a plain ASCII line (no
// escape sequences, control bytes, or wide runes) without allocating, mirroring
// tui.wrapSingleLine's greedy word wrap with a tab counting as three spaces. It
// reports ok=false when the line needs the generic ANSI-aware path.
//
// The preview counts every line of a command's output, and a long output is
// counted again whenever the preview cache is cold (a rebuilt transcript) or
// the trailing line grows: the generic path allocated ~4 objects per line,
// which cost ~1 ms per 2000-line output and stacked up across the transcript
// into visible frame time.
func plainWrappedLineCount(line string, width int) (int, bool) {
	emitted := 0
	lineWidth := 0
	wordWidth := 0
	spaceWidth := 0
	place := func(isSpace bool, tokenWidth int) {
		if tokenWidth > width && !isSpace {
			// breakLongWord: full-width pieces, then the remainder.
			if lineWidth > 0 {
				emitted++
				lineWidth = 0
			}
			pieces := (tokenWidth + width - 1) / width
			emitted += pieces - 1
			lineWidth = tokenWidth - (pieces-1)*width
			return
		}
		if lineWidth+tokenWidth > width && lineWidth > 0 {
			emitted++
			if isSpace {
				// A wrapped whitespace run is dropped, not carried over.
				lineWidth = 0
			} else {
				lineWidth = tokenWidth
			}
			return
		}
		lineWidth += tokenWidth
	}
	for index := range len(line) {
		char := line[index]
		if char >= 0x80 || char == 0x1b || char == '\r' || char == '\n' || char == 0x7f || (char < 0x20 && char != '\t') {
			return 0, false
		}
		if char == ' ' || char == '\t' {
			if wordWidth > 0 {
				place(false, wordWidth)
				wordWidth = 0
			}
			if char == '\t' {
				spaceWidth += 3
			} else {
				spaceWidth++
			}
			continue
		}
		if spaceWidth > 0 {
			place(true, spaceWidth)
			spaceWidth = 0
		}
		wordWidth++
	}
	if wordWidth > 0 {
		place(false, wordWidth)
	} else if spaceWidth > 0 {
		place(true, spaceWidth)
	}
	if lineWidth > 0 {
		emitted++
	}
	if emitted == 0 {
		// An empty line still occupies one visual line.
		emitted = 1
	}
	return emitted, true
}

// visualLineCount returns the number of visual lines the whole output wraps
// to. Wrapping is per logical line, so only the lines appended since the last
// call are counted.
func (c *bashPreviewComponent) visualLineCount(width int) int {
	state := c.state
	if state.countWidth != width || !strings.HasPrefix(c.output, state.countedText) {
		state.countWidth = width
		state.countedText = ""
		state.totalVisual = 0
	}
	contentWidth := max(width, 1)
	consumed := len(state.countedText)
	rest := c.output[consumed:]
	if lastNewline := strings.LastIndexByte(rest, '\n'); lastNewline >= 0 {
		complete := rest[:lastNewline+1]
		body := complete[:len(complete)-1]
		for line := range strings.SplitSeq(body, "\n") {
			if count, ok := plainWrappedLineCount(line, contentWidth); ok {
				state.totalVisual += count
			} else {
				state.totalVisual += wrappedLineCount(line, contentWidth)
			}
		}
		consumed += len(complete)
		// Slice the output rather than concatenating: the counted prefix can be
		// large and copying it per chunk was itself O(output).
		state.countedText = c.output[:consumed]
		rest = c.output[consumed:]
	}
	// The trailing (still growing) line is re-counted each call.
	return state.totalVisual + wrappedLineCount(rest, contentWidth)
}

// tailVisualLines renders the last bashPreviewLines visual lines. Only the
// last bashPreviewLines logical lines can contain them, because a logical line
// is at least one visual line.
func (c *bashPreviewComponent) tailVisualLines(width int) []string {
	suffix := c.output
	end := len(suffix)
	for range bashPreviewLines {
		index := strings.LastIndexByte(suffix[:end], '\n')
		if index < 0 {
			end = 0
			break
		}
		end = index
	}
	suffix = suffix[end:]
	suffix = strings.TrimPrefix(suffix, "\n")
	return TruncateToVisualLines(styleBashOutput(suffix, c.theme), bashPreviewLines, width, 0).VisualLines
}

func (c *bashPreviewComponent) Invalidate() {
	state := c.state
	// Only the rendered lines carry the theme's colours; the incremental line
	// count is keyed by width and output prefix and stays valid, so an invalidate
	// does not re-count (and re-wrap) the whole output.
	state.hasCached = false
	state.cachedOutput = ""
	state.cachedWidth = 0
	state.cachedRendered = nil
}

// bashExpandedComponent renders the full (expanded) bash output. Streaming
// appends to the output, so styling and wrapping the whole thing on every chunk
// was O(output) per chunk — O(output²) over a stream, measured at 468 ms per
// chunk for 20k lines, which stalled the loop. Complete lines are styled and
// wrapped once and reused; only the current partial line is re-wrapped per
// chunk. The output matches what tui.Text produced for the expanded result
// (leading blank line, tab expansion, wrap, pad to width), which the exec
// goldens pin.
type bashExpandedComponent struct {
	output string
	state  *bashResultState
	theme  *Theme
}

func (c *bashExpandedComponent) Invalidate() {
	state := c.state
	state.expandedHasCache = false
	state.expandedOutput = ""
	state.expandedWidth = 0
	state.expandedConsumed = 0
	state.expandedComplete = nil
	state.expandedRendered = nil
}

func (c *bashExpandedComponent) Render(width int) []string {
	state := c.state
	if state.expandedHasCache && state.expandedWidth == width && state.expandedOutput == c.output {
		return state.expandedRendered
	}
	// A width change or a rewritten (non-append) output discards the prefix.
	if !state.expandedHasCache || state.expandedWidth != width ||
		!strings.HasPrefix(c.output, state.expandedOutput) {
		state.expandedConsumed = 0
		state.expandedComplete = nil
	}
	for {
		rest := c.output[state.expandedConsumed:]
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			break
		}
		state.expandedComplete = append(state.expandedComplete, c.wrapLine(rest[:nl], width)...)
		state.expandedConsumed += nl + 1
	}
	partial := c.output[state.expandedConsumed:]
	rendered := make([]string, 0, len(state.expandedComplete)+2)
	rendered = append(rendered, strings.Repeat(" ", width)) // the leading "\n"
	rendered = append(rendered, state.expandedComplete...)
	// The element after the last newline is always styled, even when empty (a
	// trailing newline yields a styled blank line, as styleBashOutput did).
	rendered = append(rendered, c.wrapLine(partial, width)...)
	state.expandedOutput = c.output
	state.expandedWidth = width
	state.expandedRendered = rendered
	state.expandedHasCache = true
	return rendered
}

// wrapLine styles one logical line like styleBashOutput, expands tabs like
// tui.Text, wraps it to width, and pads it to the full width (tui.Text padded
// the expanded result the same way).
func (c *bashExpandedComponent) wrapLine(line string, width int) []string {
	styled := strings.ReplaceAll(c.theme.Fg("toolOutput", line), "\t", "   ")
	wrapped := tui.WrapTextWithAnsi(styled, width)
	for i, l := range wrapped {
		if pad := width - tui.VisibleWidth(l); pad > 0 {
			wrapped[i] = l + strings.Repeat(" ", pad)
		}
	}
	return wrapped
}

// shellControlKeywords are the shell words that start a command or control a
// compound command in VS Code's shell-unix-bash.tmLanguage.json.
var shellControlKeywords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "fi": true,
	"for": true, "in": true, "do": true, "done": true,
	"while": true, "until": true, "case": true, "esac": true, "select": true,
	"function": true, "time": true, "return": true, "continue": true, "break": true,
	"export": true, "declare": true, "typeset": true, "local": true, "readonly": true,
}

// highlightShellCommand colors a shell command line with the command, keyword,
// option, variable, string, comment and operator scopes of VS Code's
// shell-unix-bash TextMate grammar. It is used for the shell tool header only.
const maxShellHighlightDepth = 32

func highlightShellCommand(command string, theme *Theme) string {
	return highlightShellCommandDepth(command, theme, 0)
}

func highlightShellCommandDepth(command string, theme *Theme, depth int) string {
	if depth > maxShellHighlightDepth {
		return command
	}
	h := shellCommandHighlighter{s: command, theme: theme, depth: depth}
	h.commandStart = true
	h.run()
	return h.out.String()
}

type shellHeredoc struct {
	delimiter string
	stripTabs bool
	quoted    bool
}

type shellCommandHighlighter struct {
	s                    string
	i                    int
	theme                *Theme
	out                  strings.Builder
	commandStart         bool
	expectVar            bool
	expectFunction       bool
	expectInKeyword      bool
	declarationCommand   bool
	functionDefinition   bool
	functionParams       bool
	caseStack            []shellCaseScanState
	expectRedirectTarget bool
	heredocs             []shellHeredoc
	depth                int
}

func (h *shellCommandHighlighter) casePatternNow() bool {
	return len(h.caseStack) > 0 && h.caseStack[len(h.caseStack)-1].pattern
}

func (h *shellCommandHighlighter) consumeCaseWord() {
	if h.expectVar {
		h.expectVar = false
		h.expectInKeyword = true
	}
	if h.commandStart {
		h.declarationCommand = false
		h.functionDefinition = false
		h.functionParams = false
	}
	h.commandStart = false
}

func (h *shellCommandHighlighter) writeStyled(color ThemeColor, text string) {
	if text == "" {
		return
	}
	for {
		index := strings.IndexByte(text, '\n')
		if index < 0 {
			h.out.WriteString(h.theme.Fg(color, text))
			return
		}
		if index > 0 {
			h.out.WriteString(h.theme.Fg(color, text[:index]))
		}
		h.out.WriteByte('\n')
		text = text[index+1:]
	}
}

func (h *shellCommandHighlighter) run() {
	for h.i < len(h.s) {
		c := h.s[h.i]
		if c >= '0' && c <= '9' {
			if end, wantsTarget, ok := shellRedirectionAt(h.s, h.i); ok {
				h.writeStyled("syntaxOperator", h.s[h.i:end])
				h.i = end
				h.expectRedirectTarget = wantsTarget
				h.expectVar, h.expectFunction, h.expectInKeyword = false, false, false
				continue
			}
		}
		if c == '(' && h.i+1 < len(h.s) && h.s[h.i+1] == '(' && !h.casePatternNow() {
			h.writeArithmeticCommand()
			continue
		}
		if (c == '<' || c == '>') && h.i+1 < len(h.s) && h.s[h.i+1] == '(' {
			h.writeProcessSubstitution()
			continue
		}
		if h.expectRedirectTarget && c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			h.expectRedirectTarget = false
			switch c {
			case '<', '>', '&', '|', ';', '(', ')':
			default:
				h.writeAssignmentValue()
				continue
			}
		}
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			h.out.WriteByte(c)
			h.i++
		case c == '\n':
			h.out.WriteByte(c)
			h.i++
			if len(h.heredocs) > 0 {
				h.consumeHeredocs()
			}
			h.commandStart = !h.casePatternNow()
			h.declarationCommand = false
			h.functionDefinition = false
			h.functionParams = false
			h.expectRedirectTarget = false
		case c == '#' && h.commentStart():
			start := h.i
			for h.i < len(h.s) && h.s[h.i] != '\n' {
				h.i++
			}
			h.writeStyled("syntaxComment", h.s[start:h.i])
		case c == '\'':
			h.consumeCaseWord()
			h.expectRedirectTarget = false
			h.writeSingleQuoted()
		case c == '"':
			h.consumeCaseWord()
			h.expectRedirectTarget = false
			h.writeDoubleQuoted()
		case c == '$':
			h.consumeCaseWord()
			h.expectRedirectTarget = false
			h.writeDollar(false)
		case c == '`':
			h.consumeCaseWord()
			h.expectRedirectTarget = false
			h.writeBacktick()
		case c == '\\':
			h.consumeCaseWord()
			h.expectRedirectTarget = false
			h.writeEscape()
		case isShellOperatorStart(c):
			h.writeOperator()
		default:
			h.writeWord()
		}
	}
}

func (h *shellCommandHighlighter) commentStart() bool {
	if h.i == 0 || h.commandStart {
		return true
	}
	previous := h.s[h.i-1]
	return previous == ' ' || previous == '\t' || previous == '\n'
}

func isShellWordTerminator(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', '|', '&', ';', '<', '>', '(', ')',
		'\'', '"', '$', '`', '\\':
		return true
	default:
		return false
	}
}

func isShellOperatorStart(c byte) bool {
	switch c {
	case '|', '&', ';', '<', '>', '(', ')', '!', '=':
		return true
	default:
		return false
	}
}

func isShellNumber(text string) bool {
	if text == "" {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return true
}

func validShellVariableName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || (i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

func validShellAssignmentName(name string) bool {
	if validShellVariableName(name) {
		return true
	}
	open := strings.IndexByte(name, '[')
	if open <= 0 || !strings.HasSuffix(name, "]") || !validShellVariableName(name[:open]) {
		return false
	}
	inner := name[open+1 : len(name)-1]
	return inner != "" && !strings.ContainsAny(inner, "[]")
}

func isShellVariableStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isShellVariableByte(c byte) bool {
	return isShellVariableStart(c) || (c >= '0' && c <= '9')
}

func shellIndexedNameAt(s string, start int) (int, bool) {
	i := start
	if i >= len(s) || !isShellVariableStart(s[i]) {
		return 0, false
	}
	i++
	for i < len(s) && isShellVariableByte(s[i]) {
		i++
	}
	if i >= len(s) || s[i] != '[' {
		return 0, false
	}
	i++
	depth := 1
	for i < len(s) {
		switch s[i] {
		case '\\':
			i = shellEscapeEnd(s, i)
		case '\'':
			i = shellSingleQuotedEnd(s, i)
		case '"':
			i = shellDoubleQuotedEnd(s, i)
		case '`':
			i = shellBacktickEnd(s, i)
		case '$':
			if i+1 < len(s) && s[i+1] == '(' {
				if end := shellSubstitutionEnd(s, i+2); end >= 0 {
					i = end + 1
					continue
				}
			}
			if i+1 < len(s) && s[i+1] == '{' {
				if end := shellBraceEnd(s, i+2); end >= 0 {
					i = end
					continue
				}
			}
			i++
		case '[':
			depth++
			i++
		case ']':
			depth--
			i++
			if depth == 0 {
				return i, true
			}
		default:
			i++
		}
	}
	return 0, false
}

func shellIndexedAssignmentAt(s string, start int) (nameEnd, opEnd int, ok bool) {
	nameEnd, ok = shellIndexedNameAt(s, start)
	if !ok {
		return 0, 0, false
	}
	if nameEnd+1 < len(s) && (s[nameEnd] == '+' || s[nameEnd] == '-') && s[nameEnd+1] == '=' {
		return nameEnd, nameEnd + 2, true
	}
	if nameEnd < len(s) && s[nameEnd] == '=' {
		return nameEnd, nameEnd + 1, true
	}
	return 0, 0, false
}

func (h *shellCommandHighlighter) writeAssignmentValue() {
	start := h.i
	flush := func() {
		if h.i > start {
			h.out.WriteString(h.s[start:h.i])
		}
		start = h.i
	}
	for h.i < len(h.s) {
		switch h.s[h.i] {
		case ' ', '\t', '\r', '\n', '|', '&', ';', '<', '>', '(', ')':
			flush()
			return
		case '$':
			flush()
			h.writeDollar(false)
			start = h.i
		case '\'':
			flush()
			h.writeSingleQuoted()
			start = h.i
		case '"':
			flush()
			h.writeDoubleQuoted()
			start = h.i
		case '`':
			flush()
			h.writeBacktick()
			start = h.i
		case '\\':
			flush()
			h.writeEscape()
			start = h.i
		default:
			h.i++
		}
	}
	flush()
}

func (h *shellCommandHighlighter) writeAssignment(token string) bool {
	eq := strings.IndexByte(token, '=')
	if eq <= 0 {
		return false
	}
	name := token[:eq]
	operator := "="
	if strings.HasSuffix(name, "+") || strings.HasSuffix(name, "-") {
		operator = name[len(name)-1:] + "="
		name = name[:len(name)-1]
	}
	if !validShellAssignmentName(name) {
		return false
	}
	h.writeStyled("syntaxVariable", name)
	h.writeStyled("syntaxOperator", operator)
	h.out.WriteString(token[eq+1:])
	return true
}

func shellParenEnd(s string, start int) int {
	depth := 1
	for i := start + 1; i < len(s); {
		switch s[i] {
		case '\\':
			i = shellEscapeEnd(s, i)
		case '\'':
			i = shellSingleQuotedEnd(s, i)
		case '"':
			i = shellDoubleQuotedEnd(s, i)
		case '`':
			i = shellBacktickEnd(s, i)
		case '#':
			if i == start+1 || s[i-1] == ' ' || s[i-1] == '\t' || s[i-1] == '\n' || s[i-1] == ';' || s[i-1] == '&' || s[i-1] == '|' || s[i-1] == '(' {
				for i < len(s) && s[i] != '\n' {
					i++
				}
				continue
			}
			i++
		case '$':
			if i+1 < len(s) && s[i+1] == '{' {
				if end := shellBraceEnd(s, i+2); end >= 0 {
					i = end
					continue
				}
			}
			if i+1 < len(s) && s[i+1] == '(' {
				if end := shellSubstitutionEnd(s, i+2); end >= 0 {
					i = end + 1
					continue
				}
			}
			i++
		case '(':
			depth++
			i++
		case ')':
			depth--
			i++
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return -1
}

func highlightShellArrayContent(text string, theme *Theme, depth int) string {
	if depth > maxShellHighlightDepth {
		return text
	}
	sub := shellCommandHighlighter{s: text, theme: theme, depth: depth}
	i := 0
	for i < len(text) {
		switch text[i] {
		case '\\':
			start := i
			i = shellEscapeEnd(text, i)
			sub.writeStyled("syntaxString", text[start:i])
		case '\'':
			sub.i = i
			sub.writeSingleQuoted()
			i = sub.i
		case '"':
			sub.i = i
			sub.writeDoubleQuoted()
			i = sub.i
		case '$':
			sub.i = i
			sub.writeDollar(false)
			i = sub.i
		case '`':
			sub.i = i
			sub.writeBacktick()
			i = sub.i
		case '(', ')':
			sub.writeStyled("syntaxPunctuation", string(text[i]))
			i++
		case '<', '>':
			if i+1 < len(text) && text[i+1] == '(' {
				if end := shellSubstitutionEnd(text, i+2); end >= 0 {
					sub.writeStyled("syntaxPunctuation", text[i:i+2])
					sub.out.WriteString(highlightShellCommandDepth(text[i+2:end], sub.theme, sub.depth+1))
					sub.writeStyled("syntaxPunctuation", ")")
					i = end + 1
					continue
				}
			}
			sub.out.WriteByte(text[i])
			i++
		case '#':
			if i == 0 || text[i-1] == ' ' || text[i-1] == '\t' || text[i-1] == '\n' || text[i-1] == ';' || text[i-1] == '&' || text[i-1] == '|' || text[i-1] == '(' {
				start := i
				for i < len(text) && text[i] != '\n' {
					i++
				}
				sub.writeStyled("syntaxComment", text[start:i])
				continue
			}
			sub.out.WriteByte(text[i])
			i++
		default:
			sub.out.WriteByte(text[i])
			i++
		}
	}
	return sub.out.String()
}

func (h *shellCommandHighlighter) writeProcessSubstitution() {
	end := shellSubstitutionEnd(h.s, h.i+2)
	if end < 0 {
		h.writeStyled("syntaxPunctuation", h.s[h.i:h.i+2])
		h.i += 2
		return
	}
	h.writeStyled("syntaxPunctuation", h.s[h.i:h.i+2])
	h.out.WriteString(highlightShellCommandDepth(h.s[h.i+2:end], h.theme, h.depth+1))
	h.writeStyled("syntaxPunctuation", ")")
	h.i = end + 1
	h.expectRedirectTarget = false
	h.expectVar, h.expectFunction, h.expectInKeyword = false, false, false
	h.commandStart = false
}

func (h *shellCommandHighlighter) writeArrayAssignment() {
	end := shellParenEnd(h.s, h.i)
	if end < 0 {
		h.writeStyled("syntaxPunctuation", "(")
		h.i++
		return
	}
	h.writeStyled("syntaxPunctuation", "(")
	h.out.WriteString(highlightShellArrayContent(h.s[h.i+1:end-1], h.theme, h.depth+1))
	h.writeStyled("syntaxPunctuation", ")")
	h.i = end
	h.expectVar, h.expectFunction, h.expectInKeyword = false, false, false
	h.expectRedirectTarget = false
}

func (h *shellCommandHighlighter) writeWord() {
	start := h.i
	if h.commandStart {
		h.declarationCommand = false
		h.functionDefinition = false
		h.functionParams = false
		if nameEnd, opEnd, ok := shellIndexedAssignmentAt(h.s, start); ok {
			h.writeStyled("syntaxVariable", h.s[start:nameEnd])
			h.writeStyled("syntaxOperator", h.s[nameEnd:opEnd])
			h.i = opEnd
			if h.i < len(h.s) && h.s[h.i] == '(' {
				h.writeArrayAssignment()
				return
			}
			h.writeAssignmentValue()
			return
		}
	} else if h.declarationCommand {
		if nameEnd, opEnd, ok := shellIndexedAssignmentAt(h.s, start); ok {
			h.writeStyled("syntaxVariable", h.s[start:nameEnd])
			h.writeStyled("syntaxOperator", h.s[nameEnd:opEnd])
			h.i = opEnd
			if h.i < len(h.s) && h.s[h.i] == '(' {
				h.writeArrayAssignment()
				return
			}
			h.writeAssignmentValue()
			return
		}
		if nameEnd, ok := shellIndexedNameAt(h.s, start); ok {
			h.writeStyled("syntaxVariable", h.s[start:nameEnd])
			h.i = nameEnd
			return
		}
	}
	for h.i < len(h.s) && !isShellWordTerminator(h.s[h.i]) {
		h.i++
	}
	token := h.s[start:h.i]
	if token == "" {
		h.out.WriteByte(h.s[h.i])
		h.i++
		return
	}
	if h.expectFunction {
		h.expectFunction = false
		h.commandStart = false
		h.functionDefinition = true
		h.writeStyled("syntaxFunction", token)
		return
	}
	if h.expectVar {
		h.expectVar = false
		h.commandStart = false
		h.expectInKeyword = true
		h.writeStyled("syntaxVariable", token)
		return
	}
	if h.expectRedirectTarget {
		h.expectRedirectTarget = false
		h.out.WriteString(token)
		return
	}
	if token == "{" {
		h.writeStyled("syntaxPunctuation", token)
		if h.commandStart || h.functionDefinition {
			h.commandStart = true
		}
		h.functionDefinition = false
		h.functionParams = false
		return
	}
	if token == "}" {
		h.writeStyled("syntaxPunctuation", token)
		h.commandStart = false
		h.functionDefinition = false
		h.functionParams = false
		return
	}
	if h.functionDefinition {
		h.functionDefinition = false
		h.functionParams = false
	}
	if h.expectInKeyword && token == "in" {
		h.expectInKeyword = false
		h.writeStyled("syntaxKeyword", token)
		if len(h.caseStack) > 0 && h.caseStack[len(h.caseStack)-1].awaitIn {
			h.caseStack[len(h.caseStack)-1].awaitIn = false
			h.caseStack[len(h.caseStack)-1].pattern = true
		}
		h.commandStart = false
		return
	}
	if len(h.caseStack) > 0 && token == "esac" && (h.commandStart || h.casePatternNow()) {
		h.writeStyled("syntaxKeyword", token)
		h.caseStack = h.caseStack[:len(h.caseStack)-1]
		h.expectInKeyword = false
		h.commandStart = false
		return
	}
	if !h.commandStart && h.declarationCommand {
		if h.writeAssignment(token) {
			if h.i < len(h.s) && h.s[h.i] == '(' {
				h.writeArrayAssignment()
			} else {
				h.writeAssignmentValue()
			}
			return
		}
		if validShellAssignmentName(token) {
			h.writeStyled("syntaxVariable", token)
			return
		}
	}
	if h.commandStart {
		h.expectInKeyword = false
		if h.writeAssignment(token) {
			if h.i < len(h.s) && h.s[h.i] == '(' {
				h.writeArrayAssignment()
			} else {
				h.writeAssignmentValue()
			}
			return
		}
		if shellControlKeywords[token] {
			h.declarationCommand = token == "declare" || token == "local" || token == "export" || token == "readonly" || token == "typeset"
			h.writeStyled("syntaxKeyword", token)
			switch token {
			case "if", "then", "else", "elif", "while", "until", "do", "time":
				h.commandStart = true
			case "for", "select":
				h.expectVar = true
				h.commandStart = false
			case "case":
				h.caseStack = append(h.caseStack, shellCaseScanState{awaitIn: true})
				h.expectVar = true
				h.commandStart = false
			case "function":
				h.expectFunction = true
				h.commandStart = false
			default:
				h.commandStart = false
			}
			return
		}
		if len(token) > 1 && token[0] == '-' {
			h.writeStyled("syntaxVariable", token)
			return
		}
		h.writeStyled("syntaxFunction", token)
		h.commandStart = false
		return
	}
	if strings.HasSuffix(token, "=") && h.i < len(h.s) && h.s[h.i] == '(' &&
		validShellAssignmentName(strings.TrimSuffix(token, "=")) {
		h.writeAssignment(token)
		h.writeArrayAssignment()
		return
	}
	switch {
	case token == "true" || token == "false":
		h.writeStyled("syntaxVariable", token)
	case len(token) > 1 && token[0] == '-':
		h.writeStyled("syntaxVariable", token)
	case isShellNumber(token):
		h.writeStyled("syntaxNumber", token)
	default:
		h.out.WriteString(token)
	}
}

func (h *shellCommandHighlighter) writeSingleQuoted() {
	start := h.i
	h.i++
	for h.i < len(h.s) {
		if h.s[h.i] == '\'' {
			h.i++
			break
		}
		h.i++
	}
	h.writeStyled("syntaxString", h.s[start:h.i])
}

func (h *shellCommandHighlighter) writeDoubleQuoted() {
	h.writeStyled("syntaxString", `"`)
	h.i++
	segment := h.i
	flush := func() {
		if h.i > segment {
			h.writeStyled("syntaxString", h.s[segment:h.i])
		}
	}
	for h.i < len(h.s) {
		switch h.s[h.i] {
		case '"':
			flush()
			h.writeStyled("syntaxString", `"`)
			h.i++
			return
		case '\\':
			flush()
			start := h.i
			h.i = shellEscapeEnd(h.s, h.i)
			h.writeStyled("syntaxString", h.s[start:h.i])
			segment = h.i
		case '$':
			flush()
			h.writeDollar(true)
			segment = h.i
		case '`':
			flush()
			h.writeBacktick()
			segment = h.i
		default:
			h.i++
		}
	}
	flush()
}

func (h *shellCommandHighlighter) writeEscape() {
	start := h.i
	h.i = shellEscapeEnd(h.s, h.i)
	h.writeStyled("syntaxString", h.s[start:h.i])
}

func shellBacktickClosed(s string, start, end int) bool {
	if end <= start+1 || end > len(s) || s[end-1] != '`' {
		return false
	}
	backslashes := 0
	for i := end - 2; i >= start+1 && s[i] == '\\'; i-- {
		backslashes++
	}
	return backslashes%2 == 0
}

func (h *shellCommandHighlighter) writeBacktick() {
	start := h.i
	end := shellBacktickEnd(h.s, start)
	h.writeStyled("syntaxOperator", "`")
	innerEnd := end
	hasClose := shellBacktickClosed(h.s, start, end)
	if hasClose {
		innerEnd = end - 1
	}
	inner := h.s[start+1 : innerEnd]
	if inner != "" {
		h.out.WriteString(highlightShellCommandDepth(inner, h.theme, h.depth+1))
	}
	if hasClose {
		h.writeStyled("syntaxOperator", "`")
	}
	h.i = end
}

func (h *shellCommandHighlighter) writeArithmeticCommand() {
	start := h.i
	end := shellDoubleParenEnd(h.s, h.i+2)
	if end < 0 {
		h.writeStyled("syntaxPunctuation", "((")
		h.i += 2
		return
	}
	h.writeStyled("syntaxPunctuation", "((")
	inner := h.s[start+2 : end-2]
	h.out.WriteString(highlightShellArithmetic(inner, h.theme, h.depth+1))
	h.writeStyled("syntaxPunctuation", "))")
	h.i = end
	h.commandStart = false
	h.declarationCommand = false
	h.functionDefinition = false
	h.functionParams = false
	h.expectVar, h.expectFunction, h.expectInKeyword = false, false, false
	h.expectRedirectTarget = false
}

func isShellArithmeticIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isShellArithmeticIdentByte(c byte) bool {
	return isShellArithmeticIdentStart(c) || (c >= '0' && c <= '9')
}

func shellArithmeticNumberEnd(s string, start int) int {
	i := start
	if i+1 < len(s) && s[i] == '0' && (s[i+1] == 'x' || s[i+1] == 'X') {
		i += 2
		for i < len(s) && ((s[i] >= '0' && s[i] <= '9') || (s[i] >= 'a' && s[i] <= 'f') || (s[i] >= 'A' && s[i] <= 'F')) {
			i++
		}
		return i
	}
	digits := i
	for digits < len(s) && s[digits] >= '0' && s[digits] <= '9' {
		digits++
	}
	if digits < len(s) && s[digits] == '#' && digits-i >= 1 && digits-i <= 2 {
		j := digits + 1
		for j < len(s) && (isShellArithmeticIdentByte(s[j]) || s[j] == '@') {
			j++
		}
		if j > digits+1 {
			return j
		}
	}
	if digits == i {
		return start
	}
	return digits
}

func shellArithmeticOperatorAt(s string, index int) string {
	rest := s[index:]
	for _, op := range []string{"<<=", ">>=", "++", "--", "<<", ">>", "<=", ">=", "==", "!=", "&&", "||", "+=", "-=", "*=", "/=", "%=", "&=", "^=", "|="} {
		if strings.HasPrefix(rest, op) {
			return op
		}
	}
	switch s[index] {
	case '+', '-', '!', '~', '*', '/', '%', '<', '>', '^', '|', '&', '?', ':', ',', '=', ';':
		return string(s[index])
	}
	return ""
}

func highlightShellArithmetic(text string, theme *Theme, depth int) string {
	if depth > maxShellHighlightDepth {
		return text
	}
	sub := shellCommandHighlighter{s: text, theme: theme, depth: depth}
	i := 0
	for i < len(text) {
		c := text[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			sub.out.WriteByte(c)
			i++
		case c == '\'':
			sub.i = i
			sub.writeSingleQuoted()
			i = sub.i
		case c == '"':
			sub.i = i
			sub.writeDoubleQuoted()
			i = sub.i
		case c == '$':
			sub.i = i
			sub.writeDollar(false)
			i = sub.i
		case c == '`':
			sub.i = i
			sub.writeBacktick()
			i = sub.i
		case c == '(' || c == ')':
			sub.out.WriteString(theme.Fg("syntaxPunctuation", string(c)))
			i++
		case isShellArithmeticIdentStart(c):
			start := i
			for i < len(text) && isShellArithmeticIdentByte(text[i]) {
				i++
			}
			sub.out.WriteString(theme.Fg("syntaxVariable", text[start:i]))
		case c >= '0' && c <= '9':
			end := shellArithmeticNumberEnd(text, i)
			if end > i {
				sub.out.WriteString(theme.Fg("syntaxNumber", text[i:end]))
				i = end
			} else {
				sub.out.WriteByte(c)
				i++
			}
		default:
			if op := shellArithmeticOperatorAt(text, i); op != "" {
				color := ThemeColor("syntaxOperator")
				if op == ";" {
					color = "syntaxPunctuation"
				}
				sub.out.WriteString(theme.Fg(color, op))
				i += len(op)
			} else {
				sub.out.WriteByte(c)
				i++
			}
		}
	}
	return sub.out.String()
}

func shellEscapeEnd(s string, start int) int {
	i := start + 1
	if i >= len(s) {
		return i
	}
	if s[i] == '\n' {
		return i + 1
	}
	_, size := utf8.DecodeRuneInString(s[i:])
	if size <= 0 {
		size = 1
	}
	return i + size
}

func shellSingleQuotedEnd(s string, start int) int {
	i := start + 1
	for i < len(s) && s[i] != '\'' {
		i++
	}
	if i < len(s) {
		i++
	}
	return i
}

func shellDoubleQuotedEnd(s string, start int) int {
	i := start + 1
	for i < len(s) {
		if s[i] == '\\' {
			i = shellEscapeEnd(s, i)
			continue
		}
		if s[i] == '$' && i+1 < len(s) && s[i+1] == '(' {
			if end := shellSubstitutionEnd(s, i+2); end >= 0 {
				i = end + 1
				continue
			}
		}
		if s[i] == '$' && i+1 < len(s) && s[i+1] == '{' {
			if end := shellBraceEnd(s, i+2); end >= 0 {
				i = end
				continue
			}
		}
		if s[i] == '`' {
			i = shellBacktickEnd(s, i)
			continue
		}
		if s[i] == '"' {
			return i + 1
		}
		i++
	}
	return len(s)
}

func shellBacktickEnd(s string, start int) int {
	var heredocs []shellHeredoc
	quote := byte(0)
	for i := start + 1; i < len(s); {
		if quote == '\'' {
			if s[i] == '\\' && i+1 < len(s) {
				next := s[i+1]
				if next == '`' || next == '\\' || next == '$' || next == '\n' {
					i += 2
					continue
				}
				i++
				continue
			}
			if s[i] == '\'' {
				quote = 0
				i++
				continue
			}
			if s[i] == '`' {
				return i + 1
			}
			i++
			continue
		}
		if quote == '"' {
			if s[i] == '\\' {
				i = shellEscapeEnd(s, i)
				continue
			}
			if s[i] == '"' {
				quote = 0
				i++
				continue
			}
			if s[i] == '`' {
				return i + 1
			}
			i++
			continue
		}
		switch s[i] {
		case '\\':
			i = shellEscapeEnd(s, i)
		case '\'':
			quote = '\''
			i++
		case '"':
			quote = '"'
			i++
		case '#':
			if i == start+1 || s[i-1] == ' ' || s[i-1] == '\t' || s[i-1] == '\n' || s[i-1] == ';' || s[i-1] == '&' || s[i-1] == '|' || s[i-1] == '(' {
				for i < len(s) && s[i] != '\n' {
					i++
				}
				continue
			}
			i++
		case '<':
			if strings.HasPrefix(s[i:], "<<<") {
				i += 3
				continue
			}
			if strings.HasPrefix(s[i:], "<<-") || strings.HasPrefix(s[i:], "<<") {
				stripTabs := strings.HasPrefix(s[i:], "<<-")
				if stripTabs {
					i += 3
				} else {
					i += 2
				}
				delimiter, quoted, next := parseShellHeredocDelimiter(s, i)
				i = next
				if delimiter != "" {
					heredocs = append(heredocs, shellHeredoc{delimiter: delimiter, stripTabs: stripTabs, quoted: quoted})
				}
				continue
			}
			i++
		case '\n':
			i++
			for _, heredoc := range heredocs {
				i = skipShellHeredocBody(s, i, heredoc)
			}
			heredocs = nil
		case '`':
			return i + 1
		default:
			i++
		}
	}
	return len(s)
}

func shellBraceEnd(s string, start int) int {
	depth := 1
	for i := start; i < len(s); {
		switch s[i] {
		case '\\':
			i = shellEscapeEnd(s, i)
		case '\'':
			i = shellSingleQuotedEnd(s, i)
		case '"':
			i = shellDoubleQuotedEnd(s, i)
		case '`':
			i = shellBacktickEnd(s, i)
		case '$':
			if i+1 < len(s) && s[i+1] == '(' {
				if end := shellSubstitutionEnd(s, i+2); end >= 0 {
					i = end + 1
					continue
				}
			}
			i++
		case '{':
			depth++
			i++
		case '}':
			depth--
			i++
			if depth == 0 {
				return i
			}
		case '<', '>':
			if i+1 < len(s) && s[i+1] == '(' {
				if end := shellSubstitutionEnd(s, i+2); end >= 0 {
					i = end + 1
					continue
				}
			}
			i++
		default:
			i++
		}
	}
	return -1
}

func shellDoubleParenEnd(s string, start int) int {
	depth := 2
	for i := start; i < len(s); {
		switch s[i] {
		case '\\':
			i = shellEscapeEnd(s, i)
		case '\'':
			i = shellSingleQuotedEnd(s, i)
		case '"':
			i = shellDoubleQuotedEnd(s, i)
		case '`':
			i = shellBacktickEnd(s, i)
		case '$':
			if i+1 < len(s) && s[i+1] == '{' {
				if end := shellBraceEnd(s, i+2); end >= 0 {
					i = end
					continue
				}
			}
			if i+1 < len(s) && s[i+1] == '(' {
				if end := shellSubstitutionEnd(s, i+2); end >= 0 {
					i = end + 1
					continue
				}
			}
			i++
		case '(':
			depth++
			i++
		case ')':
			depth--
			i++
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return -1
}

func parseShellHeredocDelimiter(s string, start int) (delimiter string, quoted bool, next int) {
	i := start
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i >= len(s) {
		return "", false, i
	}
	var builder strings.Builder
	for i < len(s) {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '|' || c == '&' || c == ';' ||
			c == '<' || c == '>' || c == '(' || c == ')' || c == '{' || c == '}' {
			break
		}
		if c == '\'' {
			quoted = true
			i++
			for i < len(s) && s[i] != '\'' {
				builder.WriteByte(s[i])
				i++
			}
			if i < len(s) {
				i++
			}
			continue
		}
		if c == '"' {
			quoted = true
			i++
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\' || s[i+1] == '$' || s[i+1] == '`') {
					i++
					builder.WriteByte(s[i])
					i++
					continue
				}
				builder.WriteByte(s[i])
				i++
			}
			if i < len(s) {
				i++
			}
			continue
		}
		if c == '\\' && i+1 < len(s) {
			quoted = true
			i++
			builder.WriteByte(s[i])
			i++
			continue
		}
		builder.WriteByte(c)
		i++
	}
	return builder.String(), quoted, i
}

func skipShellHeredocBody(s string, start int, heredoc shellHeredoc) int {
	i := start
	for i < len(s) {
		lineStart := i
		newline := strings.IndexByte(s[lineStart:], '\n')
		lineEnd := len(s)
		if newline >= 0 {
			lineEnd = lineStart + newline
		}
		line := strings.TrimSuffix(s[lineStart:lineEnd], "\r")
		candidate := line
		if heredoc.stripTabs {
			candidate = strings.TrimLeft(candidate, "\t")
		}
		if candidate == heredoc.delimiter {
			if newline >= 0 {
				return lineEnd + 1
			}
			return len(s)
		}
		if newline < 0 {
			return len(s)
		}
		i = lineEnd + 1
	}
	return len(s)
}

type shellCaseScanState struct {
	awaitIn bool
	pattern bool
}

func isShellKeywordByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
}

func shellSubstitutionEnd(s string, start int) int {
	depth := 1
	commandStart := true
	var cases []shellCaseScanState
	var heredocs []shellHeredoc
	for i := start; i < len(s); {
		c := s[i]
		switch c {
		case '\\':
			i = shellEscapeEnd(s, i)
			commandStart = false
		case '\'':
			i = shellSingleQuotedEnd(s, i)
			commandStart = false
		case '"':
			i = shellDoubleQuotedEnd(s, i)
			commandStart = false
		case '`':
			i = shellBacktickEnd(s, i)
			commandStart = false
		case ' ', '\t', '\r':
			i++
		case '\n':
			i++
			for _, heredoc := range heredocs {
				i = skipShellHeredocBody(s, i, heredoc)
			}
			heredocs = nil
			commandStart = !(len(cases) > 0 && cases[len(cases)-1].pattern)
		case '#':
			if i == start || s[i-1] == ' ' || s[i-1] == '\t' || s[i-1] == '\n' || s[i-1] == ';' || s[i-1] == '&' || s[i-1] == '|' || s[i-1] == '(' {
				for i < len(s) && s[i] != '\n' {
					i++
				}
				continue
			}
			i++
			commandStart = false
		case '<':
			if strings.HasPrefix(s[i:], "<<<") {
				i += 3
				commandStart = false
				continue
			}
			if strings.HasPrefix(s[i:], "<<-") || strings.HasPrefix(s[i:], "<<") {
				stripTabs := strings.HasPrefix(s[i:], "<<-")
				if stripTabs {
					i += 3
				} else {
					i += 2
				}
				delimiter, quoted, next := parseShellHeredocDelimiter(s, i)
				i = next
				if delimiter != "" {
					heredocs = append(heredocs, shellHeredoc{delimiter: delimiter, stripTabs: stripTabs, quoted: quoted})
				}
				commandStart = false
				continue
			}
			i++
			commandStart = false
		case ';':
			if strings.HasPrefix(s[i:], ";;&") {
				i += 3
				if len(cases) > 0 {
					cases[len(cases)-1].pattern = true
				}
				commandStart = false
				continue
			}
			if strings.HasPrefix(s[i:], ";;") {
				i += 2
				if len(cases) > 0 {
					cases[len(cases)-1].pattern = true
				}
				commandStart = false
				continue
			}
			if strings.HasPrefix(s[i:], ";&") {
				i += 2
				if len(cases) > 0 {
					cases[len(cases)-1].pattern = true
				}
				commandStart = false
				continue
			}
			i++
			commandStart = true
		case '&':
			if strings.HasPrefix(s[i:], "&&") {
				i += 2
			} else {
				i++
			}
			commandStart = true
		case '|':
			if len(cases) > 0 && cases[len(cases)-1].pattern {
				i++
				commandStart = false
				continue
			}
			if strings.HasPrefix(s[i:], "||") {
				i += 2
			} else {
				i++
			}
			commandStart = true
		case '(':
			if len(cases) > 0 && cases[len(cases)-1].pattern {
				i++
				commandStart = false
				continue
			}
			depth++
			i++
			commandStart = true
		case ')':
			if len(cases) > 0 && cases[len(cases)-1].pattern {
				cases[len(cases)-1].pattern = false
				i++
				commandStart = true
				continue
			}
			depth--
			if depth == 0 {
				return i
			}
			i++
			commandStart = false
		case '{':
			i++
			commandStart = true
		case '}':
			i++
			commandStart = false
		case '!':
			i++
			commandStart = true
		case '$':
			if i+1 < len(s) && s[i+1] == '{' {
				if end := shellBraceEnd(s, i+2); end >= 0 {
					i = end
					commandStart = false
					continue
				}
			}
			i++
			commandStart = false
		default:
			if isShellKeywordByte(c) {
				wordStart := i
				for i < len(s) && isShellKeywordByte(s[i]) {
					i++
				}
				word := strings.ToLower(s[wordStart:i])
				if commandStart && word == "case" {
					cases = append(cases, shellCaseScanState{awaitIn: true})
					commandStart = false
					continue
				}
				if commandStart && (word == "if" || word == "then" || word == "else" || word == "elif" ||
					word == "while" || word == "until" || word == "do" || word == "time") {
					commandStart = true
					continue
				}
				if len(cases) > 0 && cases[len(cases)-1].awaitIn && word == "in" {
					cases[len(cases)-1].awaitIn = false
					cases[len(cases)-1].pattern = true
					commandStart = false
					continue
				}
				if len(cases) > 0 && (commandStart || cases[len(cases)-1].pattern) && word == "esac" {
					cases = cases[:len(cases)-1]
					commandStart = false
					continue
				}
				commandStart = false
				continue
			}
			i++
			commandStart = false
		}
	}
	return -1
}

func (h *shellCommandHighlighter) writeDollar(inString bool) {
	rest := h.s[h.i:]
	if strings.HasPrefix(rest, "$((") {
		start := h.i
		end := shellDoubleParenEnd(h.s, h.i+3)
		if end < 0 {
			h.writeStyled("syntaxVariable", h.s[start:])
			h.i = len(h.s)
			return
		}
		h.writeStyled("syntaxVariable", h.s[start:end])
		h.i = end
		return
	}
	if strings.HasPrefix(rest, "$(") {
		h.writeStyled("syntaxOperator", "$(")
		h.i += 2
		end := shellSubstitutionEnd(h.s, h.i)
		if end < 0 {
			inner := h.s[h.i:]
			if inner != "" {
				h.out.WriteString(highlightShellCommandDepth(inner, h.theme, h.depth+1))
			}
			h.i = len(h.s)
			return
		}
		inner := h.s[h.i:end]
		if inner != "" {
			h.out.WriteString(highlightShellCommandDepth(inner, h.theme, h.depth+1))
		}
		h.writeStyled("syntaxOperator", ")")
		h.i = end + 1
		return
	}
	if strings.HasPrefix(rest, "${") {
		start := h.i
		end := shellBraceEnd(h.s, h.i+2)
		if end < 0 {
			h.writeStyled("syntaxVariable", h.s[start:])
			h.i = len(h.s)
			return
		}
		h.writeStyled("syntaxVariable", h.s[start:end])
		h.i = end
		return
	}
	if !inString && strings.HasPrefix(rest, "$'") {
		start := h.i
		h.i += 2
		for h.i < len(h.s) {
			if h.s[h.i] == '\\' {
				h.i = shellEscapeEnd(h.s, h.i)
				continue
			}
			if h.s[h.i] == '\'' {
				h.i++
				break
			}
			h.i++
		}
		h.writeStyled("syntaxString", h.s[start:h.i])
		return
	}
	if !inString && strings.HasPrefix(rest, `$"`) {
		h.writeStyled("syntaxString", "$")
		h.i++
		h.writeDoubleQuoted()
		return
	}
	if len(rest) > 1 {
		next := rest[1]
		if (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') || next == '_' || (next >= '0' && next <= '9') ||
			strings.ContainsRune("@*#?$!-_", rune(next)) {
			start := h.i
			h.i += 2
			if next == '_' || (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') || (next >= '0' && next <= '9') {
				for h.i < len(h.s) {
					c := h.s[h.i]
					if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
						h.i++
					} else {
						break
					}
				}
			}
			h.writeStyled("syntaxVariable", h.s[start:h.i])
			return
		}
	}
	if inString {
		h.writeStyled("syntaxString", "$")
	} else {
		h.out.WriteByte('$')
	}
	h.i++
}

func (h *shellCommandHighlighter) readHeredocDelimiter(stripTabs bool) {
	for h.i < len(h.s) && (h.s[h.i] == ' ' || h.s[h.i] == '\t') {
		h.out.WriteByte(h.s[h.i])
		h.i++
	}
	if h.i >= len(h.s) {
		return
	}
	start := h.i
	delimiter, quoted, next := parseShellHeredocDelimiter(h.s, h.i)
	if next == h.i {
		return
	}
	h.i = next
	h.writeStyled("syntaxString", h.s[start:h.i])
	if delimiter != "" {
		h.heredocs = append(h.heredocs, shellHeredoc{delimiter: delimiter, stripTabs: stripTabs, quoted: quoted})
	}
}

func (h *shellCommandHighlighter) consumeHeredocs() {
	for _, heredoc := range h.heredocs {
		h.consumeHeredoc(heredoc)
	}
	h.heredocs = nil
}

func (h *shellCommandHighlighter) consumeHeredoc(heredoc shellHeredoc) {
	bodyStart := h.i
	for h.i < len(h.s) {
		lineStart := h.i
		newline := strings.IndexByte(h.s[lineStart:], '\n')
		lineEnd := len(h.s)
		if newline >= 0 {
			lineEnd = lineStart + newline
		}
		line := strings.TrimSuffix(h.s[lineStart:lineEnd], "\r")
		candidate := line
		if heredoc.stripTabs {
			candidate = strings.TrimLeft(candidate, "\t")
		}
		if candidate == heredoc.delimiter {
			h.writeHeredocBody(h.s[bodyStart:lineStart], heredoc.quoted)
			next := lineEnd
			if newline >= 0 {
				next++
			}
			h.writeStyled("syntaxString", h.s[lineStart:next])
			h.i = next
			return
		}
		if newline < 0 {
			break
		}
		h.i = lineEnd + 1
	}
	h.writeHeredocBody(h.s[bodyStart:], heredoc.quoted)
	h.i = len(h.s)
}

func (h *shellCommandHighlighter) writeHeredocBody(body string, quoted bool) {
	if quoted {
		h.writeStyled("syntaxString", body)
		return
	}
	sub := shellCommandHighlighter{s: body, theme: h.theme, depth: h.depth + 1}
	segment := 0
	for sub.i < len(sub.s) {
		switch sub.s[sub.i] {
		case '\\':
			if sub.i > segment {
				h.writeStyled("syntaxString", sub.s[segment:sub.i])
			}
			start := sub.i
			sub.i = shellEscapeEnd(sub.s, sub.i)
			h.writeStyled("syntaxString", sub.s[start:sub.i])
			segment = sub.i
		case '$':
			if sub.i > segment {
				h.writeStyled("syntaxString", sub.s[segment:sub.i])
			}
			sub.writeDollar(true)
			h.out.WriteString(sub.out.String())
			sub.out.Reset()
			segment = sub.i
		case '`':
			if sub.i > segment {
				h.writeStyled("syntaxString", sub.s[segment:sub.i])
			}
			sub.writeBacktick()
			h.out.WriteString(sub.out.String())
			sub.out.Reset()
			segment = sub.i
		default:
			sub.i++
		}
	}
	if segment < len(sub.s) {
		h.writeStyled("syntaxString", sub.s[segment:])
	}
}

func shellRedirectionAt(s string, start int) (end int, wantsTarget bool, ok bool) {
	i := start
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == start || i >= len(s) {
		return 0, false, false
	}
	rest := s[i:]
	if strings.HasPrefix(rest, ">&") || strings.HasPrefix(rest, "<&") {
		j := i + 2
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		return j, false, true
	}
	for _, op := range []string{">>", ">|", "<>"} {
		if strings.HasPrefix(rest, op) {
			return i + len(op), true, true
		}
	}
	if strings.HasPrefix(rest, ">") || strings.HasPrefix(rest, "<") {
		return i + 1, true, true
	}
	return 0, false, false
}

func (h *shellCommandHighlighter) writeOperator() {
	if h.expectVar || h.expectFunction || h.expectInKeyword {
		h.expectVar, h.expectFunction, h.expectInKeyword = false, false, false
	}
	rest := h.s[h.i:]
	if strings.HasPrefix(rest, "<<<") {
		h.writeStyled("syntaxOperator", "<<<")
		h.i += 3
		h.expectRedirectTarget = true
		return
	}
	if strings.HasPrefix(rest, "<<-") {
		h.writeStyled("syntaxOperator", "<<-")
		h.i += 3
		h.expectRedirectTarget = false
		h.readHeredocDelimiter(true)
		return
	}
	if strings.HasPrefix(rest, "<<") {
		h.writeStyled("syntaxOperator", "<<")
		h.i += 2
		h.expectRedirectTarget = false
		h.readHeredocDelimiter(false)
		return
	}
	if strings.HasPrefix(rest, ">&") || strings.HasPrefix(rest, "<&") {
		j := 2
		for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
			j++
		}
		h.writeStyled("syntaxOperator", rest[:j])
		h.i += j
		h.expectRedirectTarget = j == 2
		return
	}
	for _, operator := range []string{"&&", "||", ";;&", ";;", ";&", ">>", "<>", ">|", "&>", "==", "!=", "=~"} {
		if strings.HasPrefix(rest, operator) {
			h.writeStyled("syntaxOperator", operator)
			h.i += len(operator)
			switch operator {
			case "&&", "||":
				h.commandStart = true
				h.declarationCommand = false
				h.functionDefinition = false
				h.functionParams = false
				h.expectRedirectTarget = false
			case ";;", ";&", ";;&":
				if len(h.caseStack) > 0 {
					h.caseStack[len(h.caseStack)-1].pattern = true
					h.commandStart = false
				}
				h.declarationCommand = false
				h.functionDefinition = false
				h.functionParams = false
				h.expectRedirectTarget = false
			case ">>", "<>", ">|", "&>":
				h.expectRedirectTarget = true
			case ">&", "<&":
				h.expectRedirectTarget = false
			default:
				h.expectRedirectTarget = false
			}
			return
		}
	}
	c := h.s[h.i]
	h.i++
	switch c {
	case '(', '{':
		h.writeStyled("syntaxPunctuation", string(c))
		if c == '(' {
			j := h.i
			for j < len(h.s) && (h.s[j] == ' ' || h.s[j] == '\t') {
				j++
			}
			if j < len(h.s) && h.s[j] == ')' {
				h.functionParams = true
			}
		}
		if h.casePatternNow() {
			h.commandStart = false
		} else {
			h.commandStart = true
		}
		h.declarationCommand = false
		h.expectRedirectTarget = false
	case ')', '}':
		h.writeStyled("syntaxPunctuation", string(c))
		if c == ')' && h.functionParams {
			h.functionDefinition = true
			h.functionParams = false
		}
		if c == ')' && h.casePatternNow() {
			h.commandStart = true
			h.caseStack[len(h.caseStack)-1].pattern = false
		} else {
			h.commandStart = false
		}
		h.declarationCommand = false
		h.expectRedirectTarget = false
	case '|', '&', ';', '!':
		h.writeStyled("syntaxOperator", string(c))
		if c == '|' && h.casePatternNow() {
			h.commandStart = false
		} else {
			h.commandStart = true
		}
		h.declarationCommand = false
		h.functionDefinition = false
		h.functionParams = false
		h.expectRedirectTarget = false
	case '<', '>':
		h.writeStyled("syntaxOperator", string(c))
		h.expectRedirectTarget = true
	case '=':
		h.writeStyled("syntaxOperator", string(c))
		h.expectRedirectTarget = false
	default:
		h.out.WriteByte(c)
	}
}

const powerShellVerbList = "add|approve|assert|backup|block|build|checkpoint|clear|close|compare|complete|compress|confirm|connect|convert|convertfrom|convertto|copy|debug|deny|deploy|disable|disconnect|dismount|edit|enable|enter|exit|expand|export|find|format|get|grant|group|hide|import|initialize|install|invoke|join|limit|lock|measure|merge|mount|move|new|open|optimize|out|ping|pop|protect|publish|push|read|receive|redo|register|remove|rename|repair|request|reset|resize|resolve|restart|restore|resume|revoke|save|search|select|send|set|show|skip|split|start|step|stop|submit|suspend|switch|sync|test|trace|unblock|undo|uninstall|unlock|unprotect|unpublish|unregister|update|use|wait|watch|write"

var powerShellVerbSet = func() map[string]bool {
	set := map[string]bool{}
	for verb := range strings.SplitSeq(powerShellVerbList, "|") {
		set[verb] = true
	}
	return set
}()

var powerShellKeywordSet = map[string]bool{
	"begin": true, "break": true, "catch": true, "clean": true, "continue": true,
	"data": true, "default": true, "define": true, "do": true, "dynamicparam": true,
	"else": true, "elseif": true, "end": true, "exit": true, "finally": true,
	"for": true, "from": true, "if": true, "in": true, "inlinescript": true,
	"parallel": true, "param": true, "process": true, "return": true,
	"sequence": true, "switch": true, "throw": true, "trap": true, "try": true,
	"until": true, "var": true, "while": true, "foreach": true, "where": true,
	"hidden": true, "static": true,
}

var powerShellFunctionKeywords = map[string]bool{
	"function": true, "filter": true, "configuration": true, "workflow": true,
}

var powerShellAttributeParameterSet = map[string]bool{
	"mandatory": true, "valuefrompipeline": true, "valuefrompipelinebypropertyname": true,
	"valuefromremainingarguments": true, "position": true, "parametersetname": true,
	"defaultparametersetname": true, "supportsshouldprocess": true, "supportspaging": true,
	"positionalbinding": true, "helpuri": true, "confirmimpact": true, "helpmessage": true,
}

// highlightPowerShellCommand colors a PowerShell command line with the
// command, keyword, variable, type, string, comment, number and operator
// scopes of VS Code's powershell.tmLanguage.json. It is used for the PowerShell
// tool header only.
func highlightPowerShellCommand(command string, theme *Theme) string {
	return highlightPowerShellCommandDepth(command, theme, 0)
}

func highlightPowerShellCommandDepth(command string, theme *Theme, depth int) string {
	if depth > maxShellHighlightDepth {
		return command
	}
	h := powerShellHighlighter{s: command, theme: theme, depth: depth}
	h.run()
	return h.out.String()
}

type powerShellHighlighter struct {
	s              string
	i              int
	theme          *Theme
	out            strings.Builder
	expectFunction bool
	expectType     bool
	attributeArgs  bool
	depth          int
}

func (h *powerShellHighlighter) writeStyled(color ThemeColor, text string) {
	if text == "" {
		return
	}
	for {
		index := strings.IndexByte(text, '\n')
		if index < 0 {
			h.out.WriteString(h.theme.Fg(color, text))
			return
		}
		if index > 0 {
			h.out.WriteString(h.theme.Fg(color, text[:index]))
		}
		h.out.WriteByte('\n')
		text = text[index+1:]
	}
}

func (h *powerShellHighlighter) run() {
	for h.i < len(h.s) {
		if kind, _, ok := powerShellQuoteAt(h.s, h.i); ok {
			if kind == '\'' {
				h.writeSingleQuoted()
			} else {
				h.writeDoubleQuoted()
			}
			continue
		}
		c := h.s[h.i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			h.out.WriteByte(c)
			h.i++
		case c == '\n':
			h.out.WriteByte(c)
			h.i++
		case c == '<' && strings.HasPrefix(h.s[h.i:], "<#"):
			h.writeBlockComment()
		case c == '#' && powerShellCommentStart(h.s, h.i):
			h.writeLineComment()
		case c == '@':
			if _, ok := powerShellHereStringAt(h.s, h.i); ok {
				h.writeHereString()
			} else {
				h.writeAt()
			}
		case c == '$':
			h.writeDollar(false)
		case c == '`':
			h.writeBacktickEscape()
		case c == '[':
			h.writeBracket()
		case c == '(' || c == '{':
			h.writeDelimited(c)
		case c == ')' || c == '}':
			h.writeStyled("syntaxPunctuation", string(c))
			h.i++
		case c == '-':
			h.writeDash()
		case c == '.':
			rest := h.s[h.i:]
			if h.i+1 < len(h.s) && isPowerShellDigit(h.s[h.i+1]) {
				if h.i == 0 || !powerShellWordBefore(h.s, h.i) {
					if end := powerShellNumberEnd(h.s, h.i); end > h.i {
						h.writeStyled("syntaxNumber", h.s[h.i:end])
						h.i = end
					} else {
						h.writeWord()
					}
				} else {
					h.out.WriteByte('.')
					h.i++
				}
			} else if strings.HasPrefix(rest, "..") || len(rest) == 1 || rest[1] == ' ' || rest[1] == '\t' || rest[1] == '\r' || rest[1] == '\n' {
				h.writeOperator()
			} else {
				h.writeWord()
			}
		case c == '/':
			if h.i+1 < len(h.s) && h.s[h.i+1] != ' ' && h.s[h.i+1] != '\t' && h.s[h.i+1] != '\r' && h.s[h.i+1] != '\n' &&
				(h.i == 0 || !isPowerShellValueEnd(h.s[h.i-1])) {
				h.writeWord()
			} else {
				h.writeOperator()
			}
		case c == ':' && strings.HasPrefix(h.s[h.i:], "::"):
			h.writeOperator()
		case powerShellRedirectionEnd(h.s, h.i) > h.i:
			end := powerShellRedirectionEnd(h.s, h.i)
			h.writeStyled("syntaxOperator", h.s[h.i:end])
			h.i = end
		case c >= '0' && c <= '9':
			if end := powerShellNumberEnd(h.s, h.i); end > h.i {
				h.writeStyled("syntaxNumber", h.s[h.i:end])
				h.i = end
			} else {
				h.writeWord()
			}
		case c == '+' && h.i+1 < len(h.s) &&
			(isPowerShellDigit(h.s[h.i+1]) || (h.s[h.i+1] == '.' && h.i+2 < len(h.s) && isPowerShellDigit(h.s[h.i+2]))) &&
			(h.i == 0 || !powerShellWordBefore(h.s, h.i)):
			if end := powerShellNumberEnd(h.s, h.i); end > h.i {
				h.writeStyled("syntaxNumber", h.s[h.i:end])
				h.i = end
			} else {
				h.writeOperator()
			}
		case isPowerShellOperatorStart(c):
			h.writeOperator()
		default:
			h.writeWord()
		}
	}
}

func powerShellCommentStart(s string, index int) bool {
	if index == 0 {
		return true
	}
	switch s[index-1] {
	case '`', '\\', '-':
		return false
	}
	return true
}

func isPowerShellOperatorStart(c byte) bool {
	switch c {
	case '|', '&', ';', ',', '=', '+', '*', '%', '!', '?', '<', '>', '(', ')', '{', '}', '[', ']':
		return true
	default:
		return false
	}
}

func isPowerShellValueEnd(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == ')' || c == ']' || c == '}'
}

func isPowerShellWordTerminator(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', '#', '<', '>', '|', '&', ';', ',', '=', '+', '*', '%', '!', '?',
		'(', ')', '{', '}', '[', ']', '\'', '"', '$', '@', '`':
		return true
	default:
		return false
	}
}

func isPowerShellWordByte(c byte) bool {
	return !isPowerShellWordTerminator(c)
}

func isPowerShellLetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isPowerShellLetterAt(s string, index int) bool {
	if index >= len(s) {
		return false
	}
	if s[index] < utf8.RuneSelf {
		return isPowerShellLetter(s[index])
	}
	r, _ := utf8.DecodeRuneInString(s[index:])
	return unicode.IsLetter(r)
}

func isPowerShellDigit(c byte) bool { return c >= '0' && c <= '9' }

func isPowerShellWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func powerShellWordRuneAt(s string, index int) (int, bool) {
	if index < 0 || index >= len(s) {
		return 0, false
	}
	if s[index] < utf8.RuneSelf {
		c := s[index]
		if isPowerShellLetter(c) || isPowerShellDigit(c) || c == '_' {
			return 1, true
		}
		return 0, false
	}
	r, size := utf8.DecodeRuneInString(s[index:])
	return size, isPowerShellWordRune(r)
}

func powerShellWordBefore(s string, index int) bool {
	if index <= 0 || index > len(s) {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s[:index])
	return isPowerShellWordRune(r)
}

func powerShellCommentLine(s string, index int) int {
	for index < len(s) && s[index] != '\n' {
		index++
	}
	return index
}

func (h *powerShellHighlighter) writeBlockComment() {
	start := h.i
	h.i += 2
	if end := strings.Index(h.s[h.i:], "#>"); end >= 0 {
		h.i += end + 2
	} else {
		h.i = len(h.s)
	}
	h.writeStyled("syntaxComment", h.s[start:h.i])
}

func (h *powerShellHighlighter) writeLineComment() {
	start := h.i
	h.i = powerShellCommentLine(h.s, h.i)
	h.writeStyled("syntaxComment", h.s[start:h.i])
}

func powerShellBacktickEnd(s string, start int) int {
	i := start + 1
	if i >= len(s) {
		return i
	}
	if s[i] == 'u' && i+1 < len(s) && s[i+1] == '{' {
		if end := strings.IndexByte(s[i+2:], '}'); end >= 0 {
			return i + 2 + end + 1
		}
	}
	_, size := utf8.DecodeRuneInString(s[i:])
	if size <= 0 {
		size = 1
	}
	return i + size
}

func (h *powerShellHighlighter) writeBacktickEscape() {
	start := h.i
	h.i = powerShellBacktickEnd(h.s, h.i)
	h.writeStyled("syntaxString", h.s[start:h.i])
}

func powerShellQuoteAt(s string, index int) (kind byte, size int, ok bool) {
	if index >= len(s) {
		return 0, 0, false
	}
	switch s[index] {
	case '\'':
		return '\'', 1, true
	case '"':
		return '"', 1, true
	}
	r, size := utf8.DecodeRuneInString(s[index:])
	if r >= 0x2018 && r <= 0x201B {
		return '\'', size, true
	}
	if r >= 0x201C && r <= 0x201E {
		return '"', size, true
	}
	return 0, 0, false
}

func powerShellSingleQuotedEnd(s string, start int) int {
	_, quoteSize, ok := powerShellQuoteAt(s, start)
	if !ok {
		return start + 1
	}
	i := start + quoteSize
	for i < len(s) {
		kind, size, ok := powerShellQuoteAt(s, i)
		if !ok {
			i++
			continue
		}
		if kind != '\'' {
			i += size
			continue
		}
		if nextKind, nextSize, nextOK := powerShellQuoteAt(s, i+size); nextOK && nextKind == '\'' {
			i += size + nextSize
			continue
		}
		return i + size
	}
	return len(s)
}

func powerShellDoubleQuotedEnd(s string, start int) int {
	_, quoteSize, ok := powerShellQuoteAt(s, start)
	if !ok {
		return start + 1
	}
	i := start + quoteSize
	for i < len(s) {
		if s[i] == '`' {
			i = powerShellBacktickEnd(s, i)
			continue
		}
		if s[i] == '$' && i+1 < len(s) && s[i+1] == '(' {
			end := powerShellMatchingDelimiter(s, i+2, '(', ')')
			if end < 0 {
				return len(s)
			}
			i = end + 1
			continue
		}
		kind, size, ok := powerShellQuoteAt(s, i)
		if !ok {
			i++
			continue
		}
		if kind != '"' {
			i += size
			continue
		}
		if nextKind, nextSize, nextOK := powerShellQuoteAt(s, i+size); nextOK && nextKind == '"' {
			i += size + nextSize
			continue
		}
		return i + size
	}
	return len(s)
}

func powerShellHereStringAt(s string, start int) (int, bool) {
	quoteKind, quoteSize, ok := powerShellQuoteAt(s, start+1)
	if !ok {
		return 0, false
	}
	lineStart := start + 1 + quoteSize
	lineEnd := strings.IndexByte(s[lineStart:], '\n')
	if lineEnd < 0 {
		for i := lineStart; i < len(s); i++ {
			if s[i] != ' ' && s[i] != '\t' && s[i] != '\r' {
				return 0, false
			}
		}
		return len(s), true
	}
	for i := lineStart; i < lineStart+lineEnd; i++ {
		if s[i] != ' ' && s[i] != '\t' && s[i] != '\r' {
			return 0, false
		}
	}
	i := lineStart + lineEnd + 1
	for i < len(s) {
		lineStart := i
		next := strings.IndexByte(s[lineStart:], '\n')
		lineEndAbs := len(s)
		if next >= 0 {
			lineEndAbs = lineStart + next
		}
		line := strings.TrimSuffix(s[lineStart:lineEndAbs], "\r")
		closeKind, closeSize, closeOK := powerShellQuoteAt(line, 0)
		if closeOK && closeKind == quoteKind && len(line) >= closeSize+1 && line[closeSize] == '@' {
			return lineStart + closeSize + 1, true
		}
		if next < 0 {
			return len(s), true
		}
		i = lineEndAbs + 1
	}
	return len(s), true
}

func (h *powerShellHighlighter) writeHereString() {
	start := h.i
	quoteKind, quoteSize, ok := powerShellQuoteAt(h.s, start+1)
	if !ok {
		h.out.WriteByte('@')
		h.i++
		return
	}
	lineStart := start + 1 + quoteSize
	lineEnd := strings.IndexByte(h.s[lineStart:], '\n')
	if lineEnd < 0 {
		h.writeStyled("syntaxString", h.s[start:])
		h.i = len(h.s)
		return
	}
	contentStart := lineStart + lineEnd + 1
	closeStart := -1
	closeEnd := -1
	for i := contentStart; i < len(h.s); {
		lineStart := i
		next := strings.IndexByte(h.s[lineStart:], '\n')
		lineEndAbs := len(h.s)
		if next >= 0 {
			lineEndAbs = lineStart + next
		}
		line := strings.TrimSuffix(h.s[lineStart:lineEndAbs], "\r")
		closeKind, closeSize, closeOK := powerShellQuoteAt(line, 0)
		if closeOK && closeKind == quoteKind && len(line) >= closeSize+1 && line[closeSize] == '@' {
			closeStart = lineStart
			closeEnd = lineStart + closeSize + 1
			break
		}
		if next < 0 {
			break
		}
		i = lineEndAbs + 1
	}
	if closeStart < 0 {
		h.writeStyled("syntaxString", h.s[start:])
		h.i = len(h.s)
		return
	}
	h.writeStyled("syntaxString", h.s[start:contentStart])
	if quoteKind == '\'' {
		h.writeStyled("syntaxString", h.s[contentStart:closeStart])
	} else {
		h.writeHereStringDoubleContent(h.s[contentStart:closeStart])
	}
	h.writeStyled("syntaxString", h.s[closeStart:closeEnd])
	h.i = closeEnd
}

func (h *powerShellHighlighter) writeHereStringDoubleContent(content string) {
	sub := powerShellHighlighter{s: content, theme: h.theme, depth: h.depth}
	segment := 0
	for sub.i < len(sub.s) {
		switch sub.s[sub.i] {
		case '`':
			if sub.i > segment {
				h.writeStyled("syntaxString", sub.s[segment:sub.i])
			}
			sub.writeBacktickEscape()
			h.out.WriteString(sub.out.String())
			sub.out.Reset()
			segment = sub.i
		case '$':
			if sub.i > segment {
				h.writeStyled("syntaxString", sub.s[segment:sub.i])
			}
			sub.writeDollar(true)
			h.out.WriteString(sub.out.String())
			sub.out.Reset()
			segment = sub.i
		default:
			sub.i++
		}
	}
	if segment < len(sub.s) {
		h.writeStyled("syntaxString", sub.s[segment:])
	}
}

func (h *powerShellHighlighter) writeSingleQuoted() {
	end := powerShellSingleQuotedEnd(h.s, h.i)
	h.writeStyled("syntaxString", h.s[h.i:end])
	h.i = end
}

func (h *powerShellHighlighter) writeDoubleQuoted() {
	start := h.i
	_, openSize, ok := powerShellQuoteAt(h.s, start)
	if !ok {
		h.out.WriteByte(h.s[h.i])
		h.i++
		return
	}
	end := powerShellDoubleQuotedEnd(h.s, start)
	simple := true
	for i := start + openSize; i < end; {
		if h.s[i] == '$' || h.s[i] == '`' {
			simple = false
			break
		}
		kind, size, ok := powerShellQuoteAt(h.s, i)
		if ok && kind == '"' {
			if i+size >= end {
				break
			}
			simple = false
			break
		}
		i++
	}
	if simple {
		h.writeStyled("syntaxString", h.s[start:end])
		h.i = end
		return
	}
	h.writeStyled("syntaxString", h.s[start:start+openSize])
	h.i = start + openSize
	segment := h.i
	flush := func() {
		if h.i > segment {
			h.writeStyled("syntaxString", h.s[segment:h.i])
		}
	}
	for h.i < len(h.s) {
		if kind, size, ok := powerShellQuoteAt(h.s, h.i); ok && kind == '"' {
			if nextKind, nextSize, nextOK := powerShellQuoteAt(h.s, h.i+size); nextOK && nextKind == '"' {
				flush()
				h.writeStyled("syntaxString", h.s[h.i:h.i+size+nextSize])
				h.i += size + nextSize
				segment = h.i
				continue
			}
			flush()
			h.writeStyled("syntaxString", h.s[h.i:h.i+size])
			h.i += size
			return
		}
		switch h.s[h.i] {
		case '`':
			flush()
			h.writeBacktickEscape()
			segment = h.i
		case '$':
			flush()
			h.writeDollar(true)
			segment = h.i
		default:
			h.i++
		}
	}
	flush()
}

func powerShellMatchingDelimiter(s string, start int, open, close byte) int {
	depth := 1
	for i := start; i < len(s); {
		if kind, _, ok := powerShellQuoteAt(s, i); ok {
			if kind == '\'' {
				i = powerShellSingleQuotedEnd(s, i)
			} else {
				i = powerShellDoubleQuotedEnd(s, i)
			}
			continue
		}
		switch s[i] {
		case '`':
			i = powerShellBacktickEnd(s, i)
		case '#':
			if powerShellCommentStart(s, i) {
				i = powerShellCommentLine(s, i)
			} else {
				i++
			}
		case '<':
			if strings.HasPrefix(s[i:], "<#") {
				if end := strings.Index(s[i+2:], "#>"); end >= 0 {
					i += 2 + end + 2
				} else {
					return -1
				}
			} else {
				i++
			}
		case '@':
			if end, ok := powerShellHereStringAt(s, i); ok {
				i = end
			} else {
				i++
			}
		default:
			if s[i] == open {
				depth++
			} else if s[i] == close {
				depth--
				if depth == 0 {
					return i
				}
			}
			i++
		}
	}
	return -1
}

func (h *powerShellHighlighter) writeDelimited(open byte) {
	close := byte(')')
	if open == '{' {
		close = '}'
	}
	end := powerShellMatchingDelimiter(h.s, h.i+1, open, close)
	if end < 0 {
		h.writeStyled("syntaxPunctuation", string(open))
		h.i++
		return
	}
	h.writeStyled("syntaxPunctuation", string(open))
	h.out.WriteString(highlightPowerShellCommandDepth(h.s[h.i+1:end], h.theme, h.depth+1))
	h.writeStyled("syntaxPunctuation", string(close))
	h.i = end + 1
}

func (h *powerShellHighlighter) writeBracket() {
	end := powerShellMatchingDelimiter(h.s, h.i+1, '[', ']')
	if end < 0 {
		h.writeStyled("syntaxPunctuation", "[")
		h.i++
		return
	}
	h.writeStyled("syntaxPunctuation", "[")
	h.out.WriteString(highlightPowerShellType(h.s[h.i+1:end], h.theme, h.depth+1))
	h.writeStyled("syntaxPunctuation", "]")
	h.i = end + 1
}

func powerShellLineStart(s string, index int) bool {
	for i := index - 1; i >= 0; i-- {
		if s[i] == '\n' {
			return true
		}
		if s[i] != ' ' && s[i] != '\t' && s[i] != '\r' {
			return false
		}
	}
	return true
}

func highlightPowerShellAttributeArguments(text string, theme *Theme, depth int) string {
	if depth > maxShellHighlightDepth {
		return text
	}
	h := powerShellHighlighter{s: text, theme: theme, attributeArgs: true, depth: depth}
	h.run()
	return h.out.String()
}

func highlightPowerShellType(inner string, theme *Theme, depth int) string {
	if depth > maxShellHighlightDepth {
		return inner
	}
	var out strings.Builder
	i := 0
	for i < len(inner) {
		if kind, _, ok := powerShellQuoteAt(inner, i); ok {
			sub := powerShellHighlighter{s: inner, i: i, theme: theme, depth: depth}
			if kind == '\'' {
				sub.writeSingleQuoted()
			} else {
				sub.writeDoubleQuoted()
			}
			out.WriteString(sub.out.String())
			i = sub.i
			continue
		}
		if _, ok := powerShellWordRuneAt(inner, i); (ok && !isPowerShellDigit(inner[i])) || inner[i] == '.' {
			start := i
			for i < len(inner) {
				if inner[i] == '.' || inner[i] == '-' {
					i++
					continue
				}
				size, ok := powerShellWordRuneAt(inner, i)
				if !ok {
					break
				}
				i += size
			}
			out.WriteString(theme.Fg("syntaxType", inner[start:i]))
			continue
		}
		c := inner[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			out.WriteByte(c)
			i++
		case c == '[':
			end := powerShellMatchingDelimiter(inner, i+1, '[', ']')
			if end < 0 {
				out.WriteString(theme.Fg("syntaxPunctuation", "["))
				i++
				continue
			}
			out.WriteString(theme.Fg("syntaxPunctuation", "["))
			out.WriteString(highlightPowerShellType(inner[i+1:end], theme, depth+1))
			out.WriteString(theme.Fg("syntaxPunctuation", "]"))
			i = end + 1
		case c == '(' || c == '{':
			close := byte(')')
			if c == '{' {
				close = '}'
			}
			end := powerShellMatchingDelimiter(inner, i+1, c, close)
			if end < 0 {
				out.WriteString(theme.Fg("syntaxPunctuation", string(c)))
				i++
				continue
			}
			out.WriteString(theme.Fg("syntaxPunctuation", string(c)))
			if c == '(' {
				out.WriteString(highlightPowerShellAttributeArguments(inner[i+1:end], theme, depth+1))
			} else {
				out.WriteString(highlightPowerShellCommandDepth(inner[i+1:end], theme, depth+1))
			}
			out.WriteString(theme.Fg("syntaxPunctuation", string(close)))
			i = end + 1
		case c == '$' || c == '@' || c == '`':
			sub := powerShellHighlighter{s: inner, i: i, theme: theme, depth: depth}
			switch c {
			case '$':
				sub.writeDollar(false)
			case '@':
				sub.writeAt()
			case '`':
				sub.writeBacktickEscape()
			}
			out.WriteString(sub.out.String())
			i = sub.i
		case c == '#' && powerShellCommentStart(inner, i):
			sub := powerShellHighlighter{s: inner, i: i, theme: theme, depth: depth}
			sub.writeLineComment()
			out.WriteString(sub.out.String())
			i = sub.i
		case c == '<' && strings.HasPrefix(inner[i:], "<#"):
			sub := powerShellHighlighter{s: inner, i: i, theme: theme, depth: depth}
			sub.writeBlockComment()
			out.WriteString(sub.out.String())
			i = sub.i
		case c >= '0' && c <= '9':
			if end := powerShellNumberEnd(inner, i); end > i {
				out.WriteString(theme.Fg("syntaxNumber", inner[i:end]))
				i = end
			} else {
				out.WriteByte(c)
				i++
			}
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String()
}

func (h *powerShellHighlighter) scanVariable(start int) int {
	i := start + 1
	if i >= len(h.s) {
		return i
	}
	if h.s[i] == '{' {
		if end := powerShellMatchingDelimiter(h.s, i+1, '{', '}'); end >= 0 {
			return end + 1
		}
		return len(h.s)
	}
	if h.s[i] == '?' || h.s[i] == '^' || h.s[i] == '$' || h.s[i] == '_' {
		i++
		for i < len(h.s) && h.s[i] == '.' {
			j := i + 1
			for j < len(h.s) {
				size, ok := powerShellWordRuneAt(h.s, j)
				if !ok {
					break
				}
				j += size
			}
			if j == i+1 {
				break
			}
			i = j
		}
		return i
	}
	for i < len(h.s) {
		size, ok := powerShellWordRuneAt(h.s, i)
		if !ok {
			break
		}
		i += size
	}
	if i < len(h.s) && h.s[i] == ':' {
		j := i + 1
		for j < len(h.s) {
			size, ok := powerShellWordRuneAt(h.s, j)
			if !ok {
				break
			}
			j += size
		}
		if j > i+1 {
			i = j
		}
	}
	for i < len(h.s) && h.s[i] == '.' {
		j := i + 1
		for j < len(h.s) {
			size, ok := powerShellWordRuneAt(h.s, j)
			if !ok {
				break
			}
			j += size
		}
		if j == i+1 {
			break
		}
		i = j
	}
	return i
}

func (h *powerShellHighlighter) writeDollar(inString bool) {
	rest := h.s[h.i:]
	if strings.HasPrefix(rest, "$(") {
		h.writeStyled("syntaxOperator", "$(")
		h.i += 2
		end := powerShellMatchingDelimiter(h.s, h.i, '(', ')')
		if end < 0 {
			h.out.WriteString(highlightPowerShellCommandDepth(h.s[h.i:], h.theme, h.depth+1))
			h.i = len(h.s)
			return
		}
		h.out.WriteString(highlightPowerShellCommandDepth(h.s[h.i:end], h.theme, h.depth+1))
		h.writeStyled("syntaxPunctuation", ")")
		h.i = end + 1
		return
	}
	if len(rest) > 1 && (func() bool { _, ok := powerShellWordRuneAt(rest, 1); return ok }() || rest[1] == '?' || rest[1] == '^' || rest[1] == '$' || rest[1] == '{') {
		end := h.scanVariable(h.i)
		if end > h.i+1 {
			h.writeStyled("syntaxVariable", h.s[h.i:end])
			h.i = end
			return
		}
	}
	if inString {
		h.writeStyled("syntaxString", "$")
	} else {
		h.out.WriteByte('$')
	}
	h.i++
}

func (h *powerShellHighlighter) writeAt() {
	rest := h.s[h.i:]
	if strings.HasPrefix(rest, "@{") {
		h.writeStyled("syntaxPunctuation", "@{")
		h.i += 2
		end := powerShellMatchingDelimiter(h.s, h.i, '{', '}')
		if end < 0 {
			h.out.WriteString(highlightPowerShellCommandDepth(h.s[h.i:], h.theme, h.depth+1))
			h.i = len(h.s)
			return
		}
		h.out.WriteString(highlightPowerShellCommandDepth(h.s[h.i:end], h.theme, h.depth+1))
		h.writeStyled("syntaxPunctuation", "}")
		h.i = end + 1
		return
	}
	if strings.HasPrefix(rest, "@(") {
		h.writeStyled("syntaxPunctuation", "@(")
		h.i += 2
		end := powerShellMatchingDelimiter(h.s, h.i, '(', ')')
		if end < 0 {
			h.out.WriteString(highlightPowerShellCommandDepth(h.s[h.i:], h.theme, h.depth+1))
			h.i = len(h.s)
			return
		}
		h.out.WriteString(highlightPowerShellCommandDepth(h.s[h.i:end], h.theme, h.depth+1))
		h.writeStyled("syntaxPunctuation", ")")
		h.i = end + 1
		return
	}
	if len(rest) > 1 {
		if _, word := powerShellWordRuneAt(rest, 1); word {
			end := h.scanVariable(h.i)
			if end > h.i+1 {
				h.writeStyled("syntaxVariable", h.s[h.i:end])
				h.i = end
				return
			}
		}
	}
	h.out.WriteByte('@')
	h.i++
}

func powerShellDashOperatorLen(lower string) int {
	if !strings.HasPrefix(lower, "-") {
		return 0
	}
	body := lower[1:]
	check := func(op string) int {
		if !strings.HasPrefix(body, op) {
			return 0
		}
		if len(body) > len(op) && isPowerShellLetterAt(body, len(op)) {
			return 0
		}
		return len(op) + 1
	}
	for _, op := range []string{"isnot", "is", "as", "and", "or", "not", "xor", "band", "bor", "bnot", "bxor", "shl", "shr", "join", "split", "f"} {
		if length := check(op); length > 0 {
			return length
		}
	}
	for _, prefix := range []string{"", "c", "i"} {
		for _, op := range []string{"eq", "ne", "gt", "ge", "lt", "le", "like", "notlike", "match", "notmatch", "contains", "notcontains", "in", "notin", "replace"} {
			if length := check(prefix + op); length > 0 {
				return length
			}
		}
	}
	return 0
}

func (h *powerShellHighlighter) writeDash() {
	if strings.HasPrefix(h.s[h.i:], "-=") {
		h.writeStyled("syntaxOperator", "-=")
		h.i += 2
		return
	}
	prevBoundary := h.i == 0 || !powerShellWordBefore(h.s, h.i)
	lower := strings.ToLower(h.s[h.i:])
	if prevBoundary && strings.HasPrefix(lower, "--%") {
		h.writeStyled("syntaxKeyword", "--%")
		h.i += 3
		start := h.i
		h.i = powerShellCommentLine(h.s, h.i)
		h.writeStyled("syntaxString", h.s[start:h.i])
		return
	}
	if prevBoundary {
		if length := powerShellDashOperatorLen(lower); length > 0 {
			h.writeStyled("syntaxOperator", h.s[h.i:h.i+length])
			h.i += length
			return
		}
	}
	if h.i+1 < len(h.s) && (isPowerShellDigit(h.s[h.i+1]) || (h.s[h.i+1] == '.' && h.i+2 < len(h.s) && isPowerShellDigit(h.s[h.i+2]))) {
		if prevBoundary {
			if end := powerShellNumberEnd(h.s, h.i); end > h.i {
				h.writeStyled("syntaxNumber", h.s[h.i:end])
				h.i = end
				return
			}
		}
		h.writeStyled("syntaxOperator", "-")
		h.i++
		return
	}
	_, nextWord := powerShellWordRuneAt(h.s, h.i+1)
	if h.i+1 < len(h.s) && h.s[h.i+1] == '-' {
		h.writeStyled("syntaxOperator", "-")
		h.i++
		return
	}
	if h.i+1 >= len(h.s) || !(nextWord || h.s[h.i+1] == '-' || h.s[h.i+1] == '.' || h.s[h.i+1] == ':' || h.s[h.i+1] == '?') {
		h.writeStyled("syntaxOperator", "-")
		h.i++
		return
	}
	start := h.i
	h.i++
	for h.i < len(h.s) {
		if h.s[h.i] == '-' || h.s[h.i] == '.' || h.s[h.i] == ':' || h.s[h.i] == '?' {
			h.i++
			continue
		}
		size, ok := powerShellWordRuneAt(h.s, h.i)
		if !ok {
			break
		}
		h.i += size
	}
	h.writeStyled("syntaxOperator", "-")
	h.out.WriteString(h.s[start+1 : h.i])
}

func powerShellNumberEnd(s string, start int) int {
	i := start
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	if i >= len(s) {
		return start
	}
	digits := func(valid func(byte) bool) bool {
		begin := i
		for i < len(s) && valid(s[i]) {
			i++
		}
		return i > begin
	}
	hex := func(c byte) bool {
		return isPowerShellDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') || c == '_'
	}
	kind := 0 // 0 integer, 1 float, 2 hex, 3 binary
	if i+1 < len(s) && s[i] == '0' && (s[i+1] == 'x' || s[i+1] == 'X') {
		kind = 2
		i += 2
		if !digits(hex) {
			return start
		}
	} else if i+1 < len(s) && s[i] == '0' && (s[i+1] == 'b' || s[i+1] == 'B') {
		kind = 3
		i += 2
		if !digits(func(c byte) bool { return c == '0' || c == '1' || c == '_' }) {
			return start
		}
	} else {
		hasInt := false
		if i < len(s) && (isPowerShellDigit(s[i]) || s[i] == '_') {
			digits(func(c byte) bool { return isPowerShellDigit(c) || c == '_' })
			hasInt = true
		}
		hasFloat := false
		if i+1 < len(s) && s[i] == '.' && (isPowerShellDigit(s[i+1]) || s[i+1] == '_') {
			i++
			digits(func(c byte) bool { return isPowerShellDigit(c) || c == '_' })
			hasFloat = true
		} else if !hasInt {
			return start
		}
		if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
			i++
			if i < len(s) && (s[i] == '+' || s[i] == '-') {
				i++
			}
			if !digits(func(c byte) bool { return isPowerShellDigit(c) || c == '_' }) {
				return start
			}
			hasFloat = true
		}
		if hasFloat {
			kind = 1
		}
	}
	isU := func(c byte) bool { return c == 'u' || c == 'U' }
	isL := func(c byte) bool { return c == 'l' || c == 'L' }
	if kind == 1 {
		if i < len(s) && strings.ContainsRune("fFdDmM", rune(s[i])) {
			if !((s[i] == 'm' || s[i] == 'M') && i+1 < len(s) && (s[i+1] == 'b' || s[i+1] == 'B')) {
				i++
			}
		}
	} else if kind == 2 || kind == 3 {
		if i < len(s) && (isU(s[i]) || isL(s[i])) {
			first := s[i]
			i++
			if i < len(s) && ((isU(first) && isL(s[i])) || (isL(first) && isU(s[i]))) {
				i++
			}
		}
	} else if i < len(s) {
		c := s[i]
		switch {
		case c == 'f' || c == 'F' || c == 'd' || c == 'D' || c == 'm' || c == 'M':
			if !((c == 'm' || c == 'M') && i+1 < len(s) && (s[i+1] == 'b' || s[i+1] == 'B')) {
				i++
			}
		case isU(c) || isL(c):
			first := c
			i++
			if i < len(s) && ((isU(first) && isL(s[i])) || (isL(first) && isU(s[i]))) {
				i++
			}
		}
	}
	if i+1 < len(s) {
		multiplier := strings.ToLower(s[i : i+2])
		if multiplier == "kb" || multiplier == "mb" || multiplier == "gb" || multiplier == "tb" || multiplier == "pb" {
			i += 2
		}
	}
	if i < len(s) {
		if _, word := powerShellWordRuneAt(s, i); word {
			return start
		}
	}
	return i
}
func powerShellRedirectionEnd(s string, start int) int {
	rest := s[start:]
	for _, op := range []string{"2>&1", "3>&1", "4>&1", "5>&1", "6>&1", ">>", ">|", ">", "<<", "<"} {
		if strings.HasPrefix(rest, op) {
			return start + len(op)
		}
	}
	if start+1 < len(s) && s[start] >= '1' && s[start] <= '6' {
		rest = s[start+1:]
		for _, op := range []string{">>", ">&1", ">"} {
			if strings.HasPrefix(rest, op) {
				return start + 1 + len(op)
			}
		}
	}
	return start
}

func (h *powerShellHighlighter) writeOperator() {
	if end := powerShellRedirectionEnd(h.s, h.i); end > h.i {
		h.writeStyled("syntaxOperator", h.s[h.i:end])
		h.i = end
		return
	}
	rest := h.s[h.i:]
	for _, op := range []string{"&&", "||", "::", "..", "+=", "-=", "*=", "/=", "%="} {
		if strings.HasPrefix(rest, op) {
			h.writeStyled("syntaxOperator", op)
			h.i += len(op)
			return
		}
	}
	index := h.i
	c := h.s[h.i]
	h.i++
	switch c {
	case '%', '?':
		prevOK := index == 0 || !(powerShellWordBefore(h.s, index) || h.s[index-1] == '-' || h.s[index-1] == '.')
		nextOK := h.i >= len(h.s)
		if !nextOK {
			_, word := powerShellWordRuneAt(h.s, h.i)
			nextOK = !word
		}
		if prevOK && nextOK {
			h.writeStyled("syntaxKeyword", string(c))
		} else if c == '%' {
			h.writeStyled("syntaxOperator", string(c))
		} else {
			h.out.WriteByte(c)
		}
	case '|', ';', '&', '!', '=', '+', '-', '*', '/', '.', ',':
		h.writeStyled("syntaxOperator", string(c))
	case '(', ')', '{', '}', '[', ']':
		h.writeStyled("syntaxPunctuation", string(c))
	case '<', '>':
		h.writeStyled("syntaxOperator", string(c))
	default:
		h.out.WriteByte(c)
	}
}

func powerShellReservedCmdletSuffix(token string) (prefix, suffix string, ok bool) {
	lower := strings.ToLower(token)
	for _, name := range []string{"foreach-object", "where-object", "sort-object", "tee-object"} {
		for index := 0; index+len(name) <= len(lower); index++ {
			if lower[index:index+len(name)] != name {
				continue
			}
			if index > 0 && powerShellWordBefore(lower, index) {
				continue
			}
			end := index + len(name)
			if end < len(lower) {
				if _, word := powerShellWordRuneAt(lower, end); word {
					continue
				}
			}
			return token[:index], token[index:end], true
		}
	}
	return "", "", false
}

func isPowerShellCmdlet(token string) bool {
	lower := strings.ToLower(token)
	base := lower
	if index := strings.LastIndexAny(base, `\/`); index >= 0 {
		base = base[index+1:]
	}
	switch base {
	case "foreach-object", "where-object", "sort-object", "tee-object":
		return true
	}
	if strings.HasSuffix(base, ".exe") || strings.HasSuffix(base, ".cmd") || strings.HasSuffix(base, ".bat") || strings.HasSuffix(base, ".com") {
		return true
	}
	for _, suffix := range []string{".ps1", ".exe", ".cmd", ".bat", ".com"} {
		if before, ok := strings.CutSuffix(base, suffix); ok {
			base = before
			break
		}
	}
	dash := strings.IndexByte(base, '-')
	if dash <= 0 || dash == len(base)-1 {
		return false
	}
	return powerShellVerbSet[base[:dash]]
}

func powerShellClassKeywordAt(s string, end int) bool {
	if end >= len(s) || (s[end] != ' ' && s[end] != '\t' && s[end] != '\r' && s[end] != '\n') {
		return false
	}
	i := end
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n') {
		i++
	}
	start := i
	for i < len(s) {
		if s[i] == '-' {
			i++
			continue
		}
		size, ok := powerShellWordRuneAt(s, i)
		if !ok {
			break
		}
		i += size
	}
	if i == start {
		return false
	}
	return powerShellWordBefore(s, i)
}

func (h *powerShellHighlighter) writeWord() {
	start := h.i
	for h.i < len(h.s) && !isPowerShellWordTerminator(h.s[h.i]) {
		if _, _, ok := powerShellQuoteAt(h.s, h.i); ok {
			break
		}
		if h.s[h.i] >= utf8.RuneSelf {
			size, ok := powerShellWordRuneAt(h.s, h.i)
			if !ok {
				break
			}
			h.i += size
			continue
		}
		h.i++
	}
	token := h.s[start:h.i]
	if token == "" {
		h.out.WriteByte(h.s[h.i])
		h.i++
		return
	}
	if h.expectFunction {
		h.expectFunction = false
		lower := strings.ToLower(token)
		for _, scope := range []string{"global:", "local:", "script:", "private:"} {
			if strings.HasPrefix(lower, scope) && len(token) > len(scope) {
				h.writeStyled("syntaxKeyword", token[:len(scope)])
				h.writeStyled("syntaxFunction", token[len(scope):])
				return
			}
		}
		h.writeStyled("syntaxFunction", token)
		return
	}
	if h.expectType {
		h.expectType = false
		h.writeStyled("syntaxFunction", token)
		return
	}
	lower := strings.ToLower(token)
	if h.attributeArgs && powerShellAttributeParameterSet[lower] {
		h.writeStyled("syntaxVariable", token)
		return
	}
	if powerShellFunctionKeywords[lower] && powerShellLineStart(h.s, start) {
		h.writeStyled("syntaxKeyword", token)
		h.expectFunction = true
		return
	}
	if lower == "using" && h.writeUsingDirective(token) {
		return
	}
	if lower == "class" && powerShellClassKeywordAt(h.s, h.i) {
		h.writeStyled("syntaxKeyword", token)
		h.expectType = true
		return
	}
	if prefix, suffix, ok := powerShellReservedCmdletSuffix(token); ok {
		h.out.WriteString(prefix)
		h.writeStyled("syntaxFunction", suffix)
		h.i = start + len(prefix) + len(suffix)
		return
	}
	if isPowerShellCmdlet(token) {
		h.writeStyled("syntaxFunction", token)
		return
	}
	if powerShellKeywordSet[lower] {
		h.writeStyled("syntaxKeyword", token)
		return
	}
	h.out.WriteString(token)
}

func (h *powerShellHighlighter) writeUsingDirective(token string) bool {
	i := h.i
	for i < len(h.s) && (h.s[i] == ' ' || h.s[i] == '\t' || h.s[i] == '\r' || h.s[i] == '\n') {
		i++
	}
	if i == h.i {
		return false
	}
	wordStart := i
	for i < len(h.s) {
		size, ok := powerShellWordRuneAt(h.s, i)
		if !ok {
			break
		}
		i += size
	}
	wordEnd := i
	directive := strings.ToLower(h.s[wordStart:wordEnd])
	if directive != "namespace" && directive != "module" {
		return false
	}
	nameGapStart := i
	for i < len(h.s) && (h.s[i] == ' ' || h.s[i] == '\t' || h.s[i] == '\r' || h.s[i] == '\n') {
		i++
	}
	if i == nameGapStart {
		return false
	}
	nameStart := i
	for i < len(h.s) {
		if h.s[i] == '.' {
			i++
			continue
		}
		size, ok := powerShellWordRuneAt(h.s, i)
		if !ok {
			break
		}
		i += size
	}
	if i == nameStart {
		return false
	}
	h.writeStyled("syntaxKeyword", token)
	h.out.WriteString(h.s[h.i:wordStart])
	h.writeStyled("syntaxKeyword", h.s[wordStart:wordEnd])
	h.out.WriteString(h.s[wordEnd:nameStart])
	h.writeStyled("syntaxVariable", h.s[nameStart:i])
	h.i = i
	return true
}

// shellNow is time.Now for the shell elapsed timer. Tests stub it so the label
// can be advanced without sleeping a real second.
var shellNow = time.Now

// CreateShellRenderers builds the shell tool renderers (bash and powershell
// differ only in the prompt they display).
func CreateShellRenderers(prompt string, language ...string) ToolRenderers {
	return ToolRenderers{
		RenderCall: func(args any, theme *Theme, context *ToolRenderContext) tui.Component {
			state := shellCallStateFor(context)
			if context != nil && context.ExecutionStarted && state.startedAtMS == 0 {
				state.startedAtMS = shellNow().UnixMilli()
				state.endedAtMS = 0
			}
			text := toolTextComponent(context)
			text.SetText(formatShellCall(toolArgs(args), prompt, theme, language...))
			return text
		},
		RenderResult: func(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) tui.Component {
			state := shellCallStateFor(context)
			// Upstream stops the timer on the final (or error) result
			// (`!isPartial || isError`), not on a partial update.
			// The tool's own recorded time wins over the clock, and it is the only value a replayed
			// result has (upstream #10549).
			if context != nil && context.DurationMs != nil {
				state.recordedMS = context.DurationMs
			}
			if state.startedAtMS != 0 && state.endedAtMS == 0 && (!options.IsPartial || (context != nil && context.IsError)) {
				state.endedAtMS = shellNow().UnixMilli()
			}
			container := &tui.Container{}
			if context != nil {
				if existing, ok := context.LastComponent.(*tui.Container); ok {
					container = existing
				}
			}
			container.Clear()
			for _, child := range rebuildBashResult(result, options, theme, context.ShowImages, &state.preview) {
				container.AddChild(child)
			}
			if state.startedAtMS != 0 || state.recordedMS != nil {
				container.AddChild(&shellElapsedComponent{state: state, theme: theme, partial: options.IsPartial})
			}
			return container
		},
	}
}

type shellCallState struct {
	startedAtMS int64
	endedAtMS   int64
	// recordedMS is the execution time the tool reported, which a replayed result carries and
	// a live one receives with the final event.
	recordedMS *int64
	// preview caches the collapsed bash preview. It lives here (upstream keeps
	// it on the result component) because the render context has a single
	// State slot: a second bashStateFor(context) used to overwrite the shell
	// timer state, resetting the elapsed duration on every update.
	preview bashResultState
}

// shellElapsedTick departs from v1.2.0 core/tools/render-utils.ts's 1000ms
// redraw (D238): the label's display resolution is tenths (formatDuration's
// toFixed(1)), so the port ticks at 100ms and the running clock moves by .1s
// instead of jumping a whole second at a time.
const shellElapsedTick = 100 * time.Millisecond

// shellElapsedComponent renders the running/final duration. The value is
// computed at render time (so a frame shows the current elapsed time), and
// AnimationFrame keeps the owner re-rendering every shellElapsedTick while the
// call runs. Upstream arms a 1s redraw with setInterval(context.invalidate).
type shellElapsedComponent struct {
	state   *shellCallState
	theme   *Theme
	partial bool
}

func (c *shellElapsedComponent) Render(width int) []string {
	// Upstream's recorded-duration branch requires !isPartial; a partial result
	// with a duration still falls through to the running label.
	if !c.partial && c.state.recordedMS != nil {
		return []string{"", c.theme.Fg("muted", fmt.Sprintf("Took %s", formatDuration(float64(*c.state.recordedMS))))}
	}
	if c.state.startedAtMS == 0 {
		return nil
	}
	label := "Took"
	if c.partial {
		label = "Elapsed"
	}
	end := c.state.endedAtMS
	if end == 0 {
		end = shellNow().UnixMilli()
	}
	return []string{"", c.theme.Fg("muted", fmt.Sprintf("%s %s", label, formatDuration(float64(end-c.state.startedAtMS))))}
}

func (c *shellElapsedComponent) Invalidate() {}

// AnimationFrame keeps the elapsed label ticking while the call runs.
func (c *shellElapsedComponent) AnimationFrame(now time.Time) (bool, time.Duration) {
	if c.state.startedAtMS == 0 || c.state.endedAtMS != 0 {
		return false, 0
	}
	return true, shellElapsedTick
}

func shellCallStateFor(context *ToolRenderContext) *shellCallState {
	if context == nil {
		return &shellCallState{}
	}
	if state, ok := context.State.(*shellCallState); ok {
		return state
	}
	state := &shellCallState{}
	context.State = state
	return state
}

var bashRenderers = CreateShellRenderers("$")

var powershellRenderers = CreateShellRenderers("PS>", "powershell")

// manualShellRenderers render a manual `!` command with the shell-mode `!`
// prompt, so it reads as user-invoked while a model bash call keeps `$`
// (D251). The rest of the frame is the shell tool's.
var manualShellRenderers = CreateShellRenderers("!")

// isShellTool reports whether a tool name uses the shell renderers.
func isShellTool(name string) bool { return name == "bash" || name == "powershell" }

// usesElapsedTenths reports whether a tool's frame prints the elapsed label with
// tenths of a second, so the loop must repaint it at shellElapsedTick (D238). The
// shell renderers and the MCP frame (D493) both do.
func usesElapsedTenths(name string) bool {
	return isShellTool(name) || strings.HasPrefix(name, "mcp__")
}

// --- write ------------------------------------------------------------------

// backgroundHandleID is the handle a displaced call's result names in place of
// an outcome, or "" when the result is an outcome.
func backgroundHandleID(result *SortToolResultContent) string {
	if result == nil {
		return ""
	}
	handle := toolDetailsFrom[backgroundHandleDetails](result.Details)
	if handle == nil {
		return ""
	}
	return handle.Handle
}

// isBackgroundHandle reports whether a result is the status a displaced call
// returns instead of an outcome, so the caller can keep its frame alive.
func isBackgroundHandle(result *SortToolResultContent) bool {
	return backgroundHandleID(result) != ""
}
