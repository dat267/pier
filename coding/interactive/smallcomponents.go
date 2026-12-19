package interactive

import (
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/dat267/pier/tui"
)

// Port of src/modes/interactive/components/keybinding-hints.ts,
// countdown-timer.ts, dynamic-border.ts, and visual-truncate.ts.

// KeyTextFormatOptions configure key text formatting.
type KeyTextFormatOptions struct {
	Capitalize bool
}

func formatKeyPart(part string, options KeyTextFormatOptions) string {
	displayPart := part
	if runtime.GOOS == "darwin" && strings.ToLower(part) == "alt" {
		displayPart = "option"
	}
	if options.Capitalize && displayPart != "" {
		// The reference is `displayPart.charAt(0).toUpperCase() + slice(1)`,
		// one UTF-16 unit then the rest. Slicing the first byte split a
		// multi-byte character and produced invalid UTF-8 for any non-ASCII key
		// name (a user binding such as "é" rendered as "\xa9").
		// charAt(0) is one UTF-16 unit, so a supplementary letter's leading
		// surrogate is selected and toUpperCase leaves it alone; and the casing
		// is the FULL mapping, so "ß" becomes "SS" and "ﬁ" becomes "FI" (D762).
		if first, size := utf8.DecodeRuneInString(displayPart); size > 0 && first <= 0xffff {
			displayPart = cases.Upper(language.Und).String(displayPart[:size]) + displayPart[size:]
		}
	}
	return displayPart
}

// FormatKeyText formats a "/"-separated key list with "+" modifiers.
func FormatKeyText(key string, options KeyTextFormatOptions) string {
	segments := strings.Split(key, "/")
	for index, segment := range segments {
		parts := strings.Split(segment, "+")
		for partIndex, part := range parts {
			parts[partIndex] = formatKeyPart(part, options)
		}
		segments[index] = strings.Join(parts, "+")
	}
	return strings.Join(segments, "/")
}

func formatKeys(keys []string, options KeyTextFormatOptions) string {
	if len(keys) == 0 {
		return ""
	}
	return FormatKeyText(strings.Join(keys, "/"), options)
}

// KeyText formats the keys bound to a keybinding.
func KeyText(keybinding string) string {
	return formatKeys(tui.GetKeybindings().GetKeys(keybinding), KeyTextFormatOptions{})
}

// KeyDisplayText formats the keys with capitalized parts.
func KeyDisplayText(keybinding string) string {
	return formatKeys(tui.GetKeybindings().GetKeys(keybinding), KeyTextFormatOptions{Capitalize: true})
}

// KeyHint renders a dim key label with a muted description.
func KeyHint(keybinding string, description string) string {
	theme := ActiveTheme()
	return theme.Fg("dim", KeyText(keybinding)) + theme.Fg("muted", " "+description)
}

// RawKeyHint renders a raw key label with a muted description.
func RawKeyHint(key string, description string) string {
	theme := ActiveTheme()
	return theme.Fg("dim", FormatKeyText(key, KeyTextFormatOptions{})) + theme.Fg("muted", " "+description)
}

// CountdownTimerHost posts timer callbacks onto the UI owner loop.
type CountdownTimerHost interface {
	Post(fn func())
}

// countdownRenderRequester is the optional half of the host a countdown needs to
// repaint. The reference's CountdownTimer calls `this.tui?.requestRender()`
// after every tick, so a caller whose onTick only stores text (both of pier's
// do) still shows the new second (D675). A host that cannot request a render
// keeps the previous behaviour.
type countdownRenderRequester interface {
	RequestRender(force bool)
}

// CountdownTimer ticks down a dialog timeout.
type CountdownTimer struct {
	host     CountdownTimerHost
	onTick   func(seconds int)
	onExpire func()

	stop       chan struct{}
	disposeOne sync.Once
	disposed   atomic.Bool
}

func timeoutSeconds(timeoutMS int) int {
	seconds := timeoutMS / 1000
	if timeoutMS%1000 > 0 {
		seconds++
	}
	return seconds
}

// NewCountdownTimer creates and starts a countdown timer.
func NewCountdownTimer(timeoutMS int, host CountdownTimerHost, onTick func(seconds int), onExpire func()) *CountdownTimer {
	timer := &CountdownTimer{host: host, onTick: onTick, onExpire: onExpire}
	remainingSeconds := timeoutSeconds(timeoutMS)
	if onTick != nil {
		onTick(remainingSeconds)
	}
	stop := make(chan struct{})
	timer.stop = stop
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				remainingSeconds--
				seconds := remainingSeconds
				tickAndPaint := func() {
					if timer.disposed.Load() {
						return
					}
					if timer.onTick != nil {
						timer.onTick(seconds)
					}
					// After the tick, like the reference: the callback stores the
					// new text and the render paints it (D675). The reference
					// repaints before expiring on the last tick.
					if renderer, ok := timer.host.(countdownRenderRequester); ok {
						renderer.RequestRender(false)
					}
					if seconds <= 0 {
						timer.Dispose()
						if timer.onExpire != nil {
							timer.onExpire()
						}
					}
				}
				if timer.host != nil {
					timer.host.Post(tickAndPaint)
				} else {
					tickAndPaint()
				}
				if seconds <= 0 {
					return
				}
			}
		}
	}()
	return timer
}

// Dispose stops the timer.
func (t *CountdownTimer) Dispose() {
	t.disposeOne.Do(func() {
		t.disposed.Store(true)
		if t.stop != nil {
			close(t.stop)
		}
	})
}

// DynamicBorder is a border that adjusts to the viewport width.
type DynamicBorder struct {
	Color func(str string) string
}

// NewDynamicBorder creates the border; a nil color uses the theme border color.
func NewDynamicBorder(color func(str string) string) *DynamicBorder {
	if color == nil {
		color = func(str string) string { return ActiveTheme().Fg("border", str) }
	}
	return &DynamicBorder{Color: color}
}

// Invalidate drops cached state (none).
func (b *DynamicBorder) Invalidate() {}

// Render renders the border line.
func (b *DynamicBorder) Render(width int) []string {
	return []string{b.Color(strings.Repeat("─", max(1, width)))}
}

// VisualTruncateResult is the truncation outcome.
type VisualTruncateResult struct {
	VisualLines  []string
	SkippedCount int
}

// TruncateToVisualLines truncates text to a maximum number of visual lines
// (from the end), accounting for wrapping.
func TruncateToVisualLines(text string, maxVisualLines int, width int, paddingX int) VisualTruncateResult {
	if text == "" {
		return VisualTruncateResult{}
	}
	tempText := tui.NewText(text, paddingX, 0, nil)
	allVisualLines := tempText.Render(width)
	if len(allVisualLines) <= maxVisualLines {
		return VisualTruncateResult{VisualLines: allVisualLines, SkippedCount: 0}
	}
	// JS's slice(-0) returns the whole array, so a zero limit keeps every
	// line while still reporting them as skipped (upstream quirk).
	start := len(allVisualLines) - maxVisualLines
	if maxVisualLines == 0 {
		start = 0
	}
	return VisualTruncateResult{
		VisualLines:  allVisualLines[start:],
		SkippedCount: len(allVisualLines) - maxVisualLines,
	}
}

// MarkdownTransformContext is the transformer context.
type MarkdownTransformContext struct {
	MessageType    string
	IsStreaming    bool
	AvailableWidth int
}

// MarkdownTransformer transforms markdown before parsing (extension surface).
type MarkdownTransformer func(markdown string, context MarkdownTransformContext) (string, bool)

// CreateMarkdownTransform builds the markdown transform for a message type.
func CreateMarkdownTransform(messageType string, isStreaming bool, transformers []MarkdownTransformer) func(markdown string, availableWidth int) string {
	return func(markdown string, availableWidth int) string {
		context := MarkdownTransformContext{
			MessageType:    messageType,
			IsStreaming:    isStreaming,
			AvailableWidth: availableWidth,
		}
		transformed := markdown
		for _, transformer := range transformers {
			func() {
				defer func() { _ = recover() }()
				value, ok := transformer(transformed, context)
				if ok {
					transformed = value
				}
			}()
		}
		return transformed
	}
}
