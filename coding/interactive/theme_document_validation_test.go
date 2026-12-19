package interactive

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/dat267/pier/ai"
)

// pi v1.4.0 (4a080252), theme-schema.ts ColorValueSchema accepts only a
// string or an integer; null must not become Go's zero (palette index black).
func TestThemeValidationRejectsNullColorValues(t *testing.T) {
	valid, err := os.ReadFile("themes/dark.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"colors", "vars"} {
		var document map[string]any
		if err := json.Unmarshal(valid, &document); err != nil {
			t.Fatal(err)
		}
		key := "accent"
		if scope == "vars" {
			key = "invalid"
		}
		document[scope].(map[string]any)[key] = nil
		encoded, err := ai.MarshalJSON(document)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateThemeJSON("invalid", encoded); err == nil {
			t.Errorf("null %s/%s was accepted as black", scope, key)
		}
	}
}

// pi v1.4.0 (4a080252), packages/coding-agent/src/modes/interactive/theme/theme-schema.ts
// ThemeColorsSchema rejects color keys that are not declared theme tokens.
func TestThemeValidationRejectsUnknownColorTokens(t *testing.T) {
	valid, err := os.ReadFile("themes/dark.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(valid, &document); err != nil {
		t.Fatal(err)
	}
	document["colors"].(map[string]any)["not-a-theme-token"] = "#123456"
	encoded, err := ai.MarshalJSON(document)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateThemeJSON("invalid", encoded); err == nil {
		t.Fatal("theme with an unknown color token was accepted")
	}
}

// pi v1.4.0 (4a080252), theme.ts parseThemeJsonContent parses the entire document
// with JSON.parse before calling theme-schema.ts validateThemeJson.
func TestThemeValidationRejectsTrailingJSONData(t *testing.T) {
	valid, err := os.ReadFile("themes/dark.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateThemeJSON("control", valid); err != nil {
		t.Fatalf("valid theme control failed: %v", err)
	}
	for _, suffix := range []string{" trailing", " {}"} {
		if _, err := ValidateThemeJSON("invalid", append(append([]byte(nil), valid...), suffix...)); err == nil {
			t.Errorf("theme accepted trailing data %q", suffix)
		}
	}
}

// pi v1.5.2 (b4afdddf) modes/interactive/theme/theme-schema.ts bounds the
// integer arm of ColorValueSchema: `Type.Integer({ minimum: 0, maximum: 255 })`,
// because it is a 256-color palette index. ValidateThemeJSON enforces that bound;
// this pins it at the edges, where an accepted value would reach the escape writer.
func TestThemeValidationBoundsPaletteIndices(t *testing.T) {
	valid, err := os.ReadFile("themes/dark.json")
	if err != nil {
		t.Fatal(err)
	}
	build := func(index int) json.RawMessage {
		t.Helper()
		var document map[string]any
		if err := json.Unmarshal(valid, &document); err != nil {
			t.Fatal(err)
		}
		document["colors"].(map[string]any)["accent"] = index
		encoded, err := ai.MarshalJSON(document)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	for _, index := range []int{-1, 256, 1000} {
		if _, err := ValidateThemeJSON("probe", build(index)); err == nil {
			t.Fatalf("index %d was accepted; the schema bounds it to 0-255", index)
		}
	}
	for _, index := range []int{0, 255} {
		if _, err := ValidateThemeJSON("probe", build(index)); err != nil {
			t.Fatalf("index %d was rejected: %v", index, err)
		}
	}
}

// pi v1.7.0 (fb0fe823), theme-schema.ts:24-27 ColorValueSchema's numeric arm is
// Type.Integer({minimum: 0, maximum: 255}). JSON Schema's "integer" is any
// number whose value is integral, so 1.0, 2.0 and 1e2 are integers and 1.5 is
// not; pier decoded the index with encoding/json's int target, which rejects
// every one of those spellings and reported the whole document as malformed.
// D679.
func TestThemeValidationAcceptsIntegralFloatsAsPaletteIndices(t *testing.T) {
	valid, err := os.ReadFile("themes/dark.json")
	if err != nil {
		t.Fatal(err)
	}
	// build splices a raw JSON scalar in for the accent token, so 1.0 stays 1.0
	// instead of being normalised to 1 by a decode/encode round trip.
	build := func(raw string) json.RawMessage {
		t.Helper()
		var document map[string]json.RawMessage
		if err := json.Unmarshal(valid, &document); err != nil {
			t.Fatal(err)
		}
		var colors map[string]json.RawMessage
		if err := json.Unmarshal(document["colors"], &colors); err != nil {
			t.Fatal(err)
		}
		colors["accent"] = json.RawMessage(raw)
		encodedColors, err := json.Marshal(colors)
		if err != nil {
			t.Fatal(err)
		}
		document["colors"] = encodedColors
		encoded, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}

	for _, raw := range []string{"1.0", "2.0", "1e2", "1E2", "0.0", "1"} {
		theme, err := ValidateThemeJSON("probe", build(raw))
		if err != nil {
			t.Fatalf("palette index %s was rejected: %v", raw, err)
		}
		accent := theme.Colors["accent"]
		want := 1
		if raw == "1e2" || raw == "1E2" {
			want = 100
		} else if raw == "0.0" {
			want = 0
		} else if raw == "2.0" {
			want = 2
		}
		if !accent.IsIndex || accent.Index != want {
			t.Fatalf("palette index %s decoded to %+v, want index %d", raw, accent, want)
		}
	}

	// A genuinely fractional value is still not an integer.
	if _, err := ValidateThemeJSON("probe", build("1.5")); err == nil {
		t.Fatal("1.5 was accepted as a palette index; JSON Schema's integer excludes it")
	}
}

// pi v1.10.0 23b38e60d theme-schema.ts (ThemeJsonSchema): `name` is a required
// string with pattern `^[^/]+$`, so a theme without a name fails validation.
func TestThemeValidationRequiresAName(t *testing.T) {
	valid, err := os.ReadFile("themes/dark.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, testCase := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing", func(document map[string]any) { delete(document, "name") }},
		{"empty", func(document map[string]any) { document["name"] = "" }},
	} {
		var document map[string]any
		if err := json.Unmarshal(valid, &document); err != nil {
			t.Fatal(err)
		}
		testCase.mutate(document)
		encoded, err := ai.MarshalJSON(document)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateThemeJSON("invalid", encoded); err == nil {
			t.Errorf("%s name was accepted", testCase.name)
		}
	}
}

// pi v1.10.0 23b38e60d theme-schema.ts ThemeJsonSchema marks $schema,
// appearance, vars, export and export.pageBg optional, but optional means
// absent, not null; TypeBox rejects a literal null for every one of them.
func TestThemeValidationRejectsNullOptionalFields(t *testing.T) {
	valid, err := os.ReadFile("themes/dark.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, testCase := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"$schema", func(document map[string]any) { document["$schema"] = nil }},
		{"appearance", func(document map[string]any) { document["appearance"] = nil }},
		{"vars", func(document map[string]any) { document["vars"] = nil }},
		{"export", func(document map[string]any) { document["export"] = nil }},
		{"export.pageBg", func(document map[string]any) {
			document["export"] = map[string]any{"pageBg": nil}
		}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var document map[string]any
			if err := json.Unmarshal(valid, &document); err != nil {
				t.Fatal(err)
			}
			testCase.mutate(document)
			encoded, err := ai.MarshalJSON(document)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ValidateThemeJSON("invalid", encoded); err == nil {
				t.Fatalf("null %s was accepted", testCase.name)
			}
		})
	}
}
