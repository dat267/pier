package interactive

import (
	"strings"
	"testing"

	"github.com/dat267/pier/coding"
)

// pi v1.5.2 (b4afdddf) modes/interactive/interactive-mode.ts showExtensionConfirm
// renders the selector with `${title}\n${message}` as its title, so the message
// line carries the title's bold accent styling (components/extension-selector.ts
// puts the whole string in `theme.fg("accent", theme.bold(title))`). The port
// passed the message as the selector's description, which renders in the plain
// text colour: the same words, a different line.
func TestAskConfirmRendersTheMessageAsPartOfTheTitle(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	app.askConfirm("Allow?", "Run rm -rf", nil)
	if app.slot.EditorContainer == nil || len(app.slot.EditorContainer.Children) == 0 {
		t.Fatal("askConfirm did not install a selector")
	}
	rendered := strings.Join(app.slot.EditorContainer.Children[0].Render(60), "\n")
	lines := strings.Split(rendered, "\n")
	var titleLine, messageLine string
	for _, line := range lines {
		if strings.Contains(line, "Allow?") {
			titleLine = line
		}
		if strings.Contains(line, "Run rm -rf") {
			messageLine = line
		}
	}
	if titleLine == "" || messageLine == "" {
		t.Fatalf("dialog did not render both lines:\n%s", rendered)
	}
	// The message must carry the title's accent colour, as one bold title string
	// does. Compare the colour prefix of each line and require it to be painted.
	if colourOf(titleLine) == "" {
		t.Fatalf("title line has no colour: %q", titleLine)
	}
	if colourOf(titleLine) != colourOf(messageLine) {
		t.Fatalf("message line colour %q differs from title %q in:\n%s", colourOf(messageLine), colourOf(titleLine), rendered)
	}
}

// colourOf returns the first SGR sequence on the line, which is the colour the
// selector applies to the text it starts with.
func colourOf(line string) string {
	if index := strings.Index(line, "\x1b["); index >= 0 {
		if end := strings.IndexByte(line[index:], 'm'); end >= 0 {
			return line[index : index+end+1]
		}
	}
	return ""
}

// The reference always joins `${title}\n${message}`, so an empty message still
// adds the empty second title line.
func TestAskConfirmWithEmptyMessageKeepsTheJoinedTitle(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	app.askConfirm("Allow?", "", nil)
	component, ok := app.slot.ActiveSelectorComponent().(*ExtensionSelectorComponent)
	if !ok {
		t.Fatalf("active selector = %T, want *ExtensionSelectorComponent", app.slot.ActiveSelectorComponent())
	}
	lines := component.titleText.Render(50)
	if len(lines) != 2 || !strings.Contains(coding.StripAnsi(lines[0]), "Allow?") || strings.TrimSpace(coding.StripAnsi(lines[1])) != "" {
		t.Fatalf("title lines = %q, want Allow? followed by an empty title line", lines)
	}
	app.slot.DisposeActiveSelector()
}
