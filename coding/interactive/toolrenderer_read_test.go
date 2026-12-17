package interactive

import (
	"strings"
	"testing"

	"github.com/dat267/pier/coding"
)

// A read result whose details name a model with no image input shows the warning
// on the card, collapsed or expanded: that model saw a placeholder, not the image
// (read.ts's renderer, v1.6.0, #12139).
func TestReadCardWarnsWhenTheModelCannotTakeImages(t *testing.T) {
	theme := newRendererTestTheme(t)
	details := []byte(`{"imageUnsupportedByModel":"text-only"}`)
	result := &SortToolResultContent{
		Content: []ToolResultContent{{Type: "text", Text: "Read image file [image/png]"}},
		Details: details,
	}
	for _, expanded := range []bool{false, true} {
		rendered := renderReadResultCard(t, result, expanded, theme)
		if !strings.Contains(rendered, "text-only does not support images; it saw a placeholder instead") {
			t.Errorf("expanded=%v card = %q, want the placeholder warning", expanded, rendered)
		}
	}
	// A result without the detail keeps the card quiet.
	plain := &SortToolResultContent{Content: []ToolResultContent{{Type: "text", Text: "Read image file [image/png]"}}}
	if rendered := renderReadResultCard(t, plain, true, theme); strings.Contains(rendered, "does not support images") {
		t.Fatalf("card = %q, want no warning", rendered)
	}
}

// renderReadResultCard renders the read renderer's result for a test.
func renderReadResultCard(t *testing.T, result *SortToolResultContent, expanded bool, theme *Theme) string {
	t.Helper()
	component := readRenderers.RenderResult(result, ToolRenderResultOptions{Expanded: expanded}, theme,
		&ToolRenderContext{Cwd: "/tmp/proj", ShowImages: false})
	return coding.StripAnsi(strings.Join(component.Render(80), "\n"))
}

// read.ts's renderer gate is `const unsupportedBy = result.details?.imageUnsupportedByModel`
// followed by `unsupportedBy ? ... : ""`, a string truthiness test, so an empty
// id suppresses the warning. The port tested the detail pointer for nil, so an
// empty model id printed "[ does not support images; it saw a placeholder
// instead]" with an empty name. A models.json model may carry `"id": ""` (both
// provider-composer.ts:235 and coding/providercomposer.go:326 copy it through
// unvalidated), so this is reachable. D683.
func TestReadCardStaysQuietWhenTheModelIDIsEmpty(t *testing.T) {
	theme := newRendererTestTheme(t)
	for _, details := range []string{
		`{"imageUnsupportedByModel":""}`,
		`{}`,
	} {
		result := &SortToolResultContent{
			Content: []ToolResultContent{{Type: "text", Text: "Read image file [image/png]"}},
			Details: []byte(details),
		}
		for _, expanded := range []bool{false, true} {
			rendered := renderReadResultCard(t, result, expanded, theme)
			if strings.Contains(rendered, "does not support images") {
				t.Errorf("details=%s expanded=%v card = %q, want no warning for an empty model id",
					details, expanded, rendered)
			}
		}
	}
}

// The warning names the model from the stored result details, which a session
// file carries: a model id with an escape sequence must render as data (D342).
func TestReadCardSanitizesTheUnsupportedModelID(t *testing.T) {
	theme := newRendererTestTheme(t)
	result := &SortToolResultContent{
		Content: []ToolResultContent{{Type: "text", Text: "Read image file [image/png]"}},
		Details: []byte(`{"imageUnsupportedByModel":"evil\u001b[31mRED"}`),
	}
	rendered := formatReadResult(map[string]any{}, result, ToolRenderResultOptions{}, theme, false, false)
	if strings.Contains(rendered, "\x1b[31mRED") {
		t.Errorf("card carries the raw escape: %q", rendered)
	}
	if !strings.Contains(rendered, "evilRED does not support images") {
		t.Errorf("card = %q, want the sanitized model id", rendered)
	}
}
