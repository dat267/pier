package interactive

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
)

// Port of src/modes/interactive/theme/theme-schema.ts: the theme document shape
// and its structural validation.
//
// Upstream validates with typebox (kept out of the palette path to avoid the
// module graph). The Go port validates structurally and reports the same
// missing-color summary; the exact typebox message wording is not reproduced.

// ColorValue is a theme color: a hex string ("#rrggbb"), a variable reference
// (a name in "vars"), an empty string (terminal default), or a 256-color index.
type ColorValue struct {
	// Index is set when the JSON value was an integer.
	Index   int
	IsIndex bool
	// Value is the string form (hex, variable name, or "").
	Value string
}

// UnmarshalJSON accepts a string or an integer.
func (c *ColorValue) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if strings.HasPrefix(trimmed, `"`) {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		c.Value = value
		c.IsIndex = false
		return nil
	}
	// JSON Schema's "integer" is any number with an integral value, so 1.0 and
	// 1e2 are palette indices while 1.5, true and null are not. Decoding into an
	// int would reject every fractional spelling of a whole number.
	var number float64
	if err := json.Unmarshal(data, &number); err != nil || trimmed == "null" || number != math.Trunc(number) {
		return errors.New("theme color must be a string or an integer")
	}
	c.Index = int(number)
	c.IsIndex = true
	return nil
}

// MarshalJSON round-trips the value.
func (c ColorValue) MarshalJSON() ([]byte, error) {
	if c.IsIndex {
		return json.Marshal(c.Index)
	}
	return json.Marshal(c.Value)
}

// ThemeExport is the optional HTML export palette.
type ThemeExport struct {
	PageBg *ColorValue `json:"pageBg,omitempty"`
	CardBg *ColorValue `json:"cardBg,omitempty"`
	InfoBg *ColorValue `json:"infoBg,omitempty"`
}

// ThemeJSON is a validated theme document.
type ThemeJSON struct {
	Schema     string                `json:"$schema"`
	Name       string                `json:"name"`
	Appearance string                `json:"appearance,omitempty"`
	Vars       map[string]ColorValue `json:"vars"`
	Colors     map[string]ColorValue `json:"colors"`
	Export     *ThemeExport          `json:"export,omitempty"`
}

// requiredThemeColors are the color tokens every theme must define.
var requiredThemeColors = []string{
	// Core UI.
	"accent", "border", "borderAccent", "borderMuted", "success", "error", "warning",
	"muted", "dim", "text", "thinkingText",
	// Backgrounds & content text.
	"selectedBg", "userMessageBg", "userMessageText", "customMessageBg", "customMessageText",
	"customMessageLabel", "toolPendingBg", "toolSuccessBg", "toolErrorBg", "toolTitle", "toolOutput",
	// Markdown.
	"mdHeading", "mdLink", "mdLinkUrl", "mdCode", "mdCodeBlock", "mdCodeBlockBorder",
	"mdQuote", "mdQuoteBorder", "mdHr", "mdListBullet",
	// Tool diffs.
	"toolDiffAdded", "toolDiffRemoved", "toolDiffContext",
	// Syntax highlighting.
	"syntaxComment", "syntaxKeyword", "syntaxFunction", "syntaxVariable", "syntaxString",
	"syntaxNumber", "syntaxType", "syntaxOperator", "syntaxPunctuation",
	// Thinking level borders.
	"thinkingOff", "thinkingMinimal", "thinkingLow", "thinkingMedium", "thinkingHigh", "thinkingXhigh",
	// Bash mode.
	"bashMode",
}

// optionalThemeColors may be omitted (they fall back to other tokens).
var optionalThemeColors = []string{
	"scrollbarTrack", "scrollbarThumb", "searchMatchText", "searchMatchBg", "thinkingMax",
}

// ValidateThemeJSON validates a theme document and returns it.
func ValidateThemeJSON(label string, raw json.RawMessage) (*ThemeJSON, error) {
	// Upstream checks the name before the color schema, so a document with both a
	// "/" in its name and missing colors reports the name. ThemeJsonSchema
	// requires a name matching `^[^/]+$` (theme-schema.ts), so a document
	// without one, or with an empty one, is rejected here too.
	var nameProbe struct {
		Name *string `json:"name"`
	}
	_ = json.Unmarshal(raw, &nameProbe)
	switch {
	case nameProbe.Name == nil:
		return nil, fmt.Errorf("Invalid theme \"%s\":\n\nOther errors:\n  - /name: expected a string", label)
	case *nameProbe.Name == "":
		return nil, fmt.Errorf("Invalid theme \"%s\":\n\nOther errors:\n  - /name: must match pattern ^[^/]+$", label)
	case strings.Contains(*nameProbe.Name, "/"):
		return nil, invalidThemeName(*nameProbe.Name)
	}

	var theme ThemeJSON
	if err := json.Unmarshal(raw, &theme); err != nil {
		return nil, fmt.Errorf("Invalid theme \"%s\": expected an object with a \"colors\" map.", label)
	}
	if theme.Colors == nil {
		return nil, fmt.Errorf("Invalid theme \"%s\": expected an object with a \"colors\" map.", label)
	}

	var missing []string
	for _, name := range requiredThemeColors {
		if _, ok := theme.Colors[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		var builder strings.Builder
		fmt.Fprintf(&builder, "Invalid theme \"%s\":\n", label)
		builder.WriteString("\nMissing required color tokens:\n")
		for _, name := range missing {
			builder.WriteString("  - ")
			builder.WriteString(name)
			builder.WriteString("\n")
		}
		builder.WriteString("\nPlease add these colors to your theme's \"colors\" object.")
		builder.WriteString("\nSee the built-in themes (dark.json, light.json) for reference values.")
		return nil, errors.New(builder.String())
	}
	// Upstream's ColorValueSchema requires an integer color index in [0, 255]
	// and an appearance of "dark" or "light".
	var otherErrors []string
	allowedColorNames := make(map[string]struct{}, len(requiredThemeColors)+len(optionalThemeColors))
	for _, name := range requiredThemeColors {
		allowedColorNames[name] = struct{}{}
	}
	for _, name := range optionalThemeColors {
		allowedColorNames[name] = struct{}{}
	}
	checkColor := func(path string, color ColorValue) {
		if color.IsIndex && (color.Index < 0 || color.Index > 255) {
			otherErrors = append(otherErrors, fmt.Sprintf("  - %s: color index must be between 0 and 255", path))
		}
	}
	for name, color := range theme.Colors {
		checkColor("/colors/"+name, color)
		if _, ok := allowedColorNames[name]; !ok {
			otherErrors = append(otherErrors, fmt.Sprintf("  - /colors/%s: additional properties are not allowed", name))
		}
	}
	for name, color := range theme.Vars {
		checkColor("/vars/"+name, color)
	}
	// The schema sets additionalProperties: false at the top level and in the
	// export object, so a mistyped key is an error rather than ignored. Optional
	// properties are absent, not null: Go's decoder silently maps JSON null to
	// the zero string, nil map or nil pointer, which TypeBox rejects.
	isJSONNull := func(value json.RawMessage) bool {
		return strings.TrimSpace(string(value)) == "null"
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err == nil {
		for _, key := range slices.Sorted(maps.Keys(document)) {
			switch key {
			case "$schema":
				if isJSONNull(document[key]) {
					otherErrors = append(otherErrors, "  - /$schema: must be a string")
				}
			case "appearance":
				if isJSONNull(document[key]) {
					otherErrors = append(otherErrors, "  - /appearance: must be \"dark\" or \"light\"")
				}
			case "vars":
				if isJSONNull(document[key]) {
					otherErrors = append(otherErrors, "  - /vars: must be an object")
				}
			case "export":
				if isJSONNull(document[key]) {
					otherErrors = append(otherErrors, "  - /export: must be an object")
				}
			case "name", "colors":
			default:
				otherErrors = append(otherErrors, "  - /"+key+": additional properties are not allowed")
			}
		}
		if rawExport, ok := document["export"]; ok && !isJSONNull(rawExport) {
			var exportKeys map[string]json.RawMessage
			if err := json.Unmarshal(rawExport, &exportKeys); err == nil {
				for _, key := range slices.Sorted(maps.Keys(exportKeys)) {
					switch key {
					case "pageBg", "cardBg", "infoBg":
						if isJSONNull(exportKeys[key]) {
							otherErrors = append(otherErrors, "  - /export/"+key+": must be a color value")
						}
					default:
						otherErrors = append(otherErrors, "  - /export/"+key+": additional properties are not allowed")
					}
				}
			}
		}
	}
	if theme.Export != nil {
		if theme.Export.PageBg != nil {
			checkColor("/export/pageBg", *theme.Export.PageBg)
		}
		if theme.Export.CardBg != nil {
			checkColor("/export/cardBg", *theme.Export.CardBg)
		}
		if theme.Export.InfoBg != nil {
			checkColor("/export/infoBg", *theme.Export.InfoBg)
		}
	}
	if theme.Appearance != "" && theme.Appearance != "dark" && theme.Appearance != "light" {
		otherErrors = append(otherErrors, "  - /appearance: must be \"dark\" or \"light\"")
	}
	if len(otherErrors) > 0 {
		slices.Sort(otherErrors)
		var builder strings.Builder
		fmt.Fprintf(&builder, "Invalid theme \"%s\":\n", label)
		builder.WriteString("\nOther errors:\n")
		builder.WriteString(strings.Join(otherErrors, "\n"))
		return nil, errors.New(builder.String())
	}
	if strings.Contains(theme.Name, "/") {
		return nil, invalidThemeName(theme.Name)
	}
	return &theme, nil
}

func invalidThemeName(name string) error {
	return fmt.Errorf("Invalid theme name \"%s\": theme names cannot contain \"/\" because it is reserved for automatic light/dark theme settings.", name)
}

// ParseThemeJSON validates a document, or accepts it as-is when no validator is
// installed (upstream behaviour for built-in themes).
func ParseThemeJSON(label string, raw json.RawMessage, validate bool) (*ThemeJSON, error) {
	if validate {
		return ValidateThemeJSON(label, raw)
	}
	var theme ThemeJSON
	if err := json.Unmarshal(raw, &theme); err != nil {
		return nil, fmt.Errorf("Invalid theme \"%s\": expected an object with a \"colors\" map.", label)
	}
	if theme.Colors == nil {
		return nil, fmt.Errorf("Invalid theme \"%s\": expected an object with a \"colors\" map.", label)
	}
	return &theme, nil
}
