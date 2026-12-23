package ai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of api/google-shared.ts: message/tool conversion and thinking-level
// resolution shared by google-generative-ai and google-vertex.

// GoogleApiThinkingLevel is the wire thinking level for Gemini 3 models.
type GoogleApiThinkingLevel = string

const (
	GoogleThinkingUnspecified GoogleApiThinkingLevel = "THINKING_LEVEL_UNSPECIFIED"
	GoogleThinkingMinimal     GoogleApiThinkingLevel = "MINIMAL"
	GoogleThinkingLow         GoogleApiThinkingLevel = "LOW"
	GoogleThinkingMedium      GoogleApiThinkingLevel = "MEDIUM"
	GoogleThinkingHigh        GoogleApiThinkingLevel = "HIGH"
	GoogleThinkingXHigh       GoogleApiThinkingLevel = "XHIGH"
)

// ResolvedGoogleThinkingLevel is a thinking level supported by Google's
// token-budget control.
type ResolvedGoogleThinkingLevel = ThinkingLevel

// ResolveGoogleThinkingLevel resolves a pi level (or the model's mapping) to
// a standard Google level; unsupported mappings are an error.
func ResolveGoogleThinkingLevel(model *Model, level ThinkingLevel) (ResolvedGoogleThinkingLevel, error) {
	mapped, has := model.ThinkingLevelMap[level]
	resolved := level
	if has && mapped != nil {
		resolved = JSLower(*mapped)
	}
	switch resolved {
	case "minimal", "low", "medium", "high", "xhigh":
		return resolved, nil
	default:
		mappedText := "undefined"
		if has {
			if mapped == nil {
				mappedText = "null"
			} else {
				mappedText = *mapped
			}
		}
		return "", fmt.Errorf("Unsupported Google thinking level mapping for %s/%s: %s -> %s",
			model.Provider, model.ID, level, mappedText)
	}
}

var (
	googleThinkingLevelPattern = regexp.MustCompile(`gemini-3(?:\.\d+)?-(?:pro|flash)`)
	gemmaThinkingPattern       = regexp.MustCompile(`gemma-?4`)
	geminiMajorVersionPattern  = regexp.MustCompile(`gemini(?:-live)?-(\d+)`)
)

// UsesGoogleThinkingLevel reports whether the model uses Gemini's discrete
// thinkingLevel control instead of the token-based thinkingBudget. It follows
// compat.thinkingConfig when set and falls back to the model ID otherwise
// (pi v1.11.0 ab4f5645a google-shared.ts).
func UsesGoogleThinkingLevel(model *Model) bool {
	if model.Compat != nil && model.Compat.Google != nil && model.Compat.Google.ThinkingConfig != nil {
		return *model.Compat.Google.ThinkingConfig == "level"
	}
	return usesThinkingLevelByID(model.ID)
}

// usesThinkingLevelByID is the model ID fallback for thinking controls.
func usesThinkingLevelByID(modelID string) bool {
	// JavaScript's toLowerCase, so a U+0130 in a model id does not fold onto the
	// ASCII patterns below (D750).
	id := JSLower(modelID)
	if googleThinkingLevelPattern.MatchString(id) ||
		id == "gemini-flash-latest" ||
		id == "gemini-flash-lite-latest" ||
		gemmaThinkingPattern.MatchString(id) {
		return true
	}
	// Gemini 4 and later, through getGeminiMajorVersion so the `-live-` segment
	// and a host prefix are read the way the reference reads them (#10890,
	// #12321).
	major, matched := getGeminiMajorVersion(id)
	return matched && major >= 4
}

// ToGoogleThinkingLevel maps a resolved level to the API enum.
func ToGoogleThinkingLevel(level ResolvedGoogleThinkingLevel) GoogleApiThinkingLevel {
	switch level {
	case "minimal":
		return GoogleThinkingMinimal
	case "low":
		return GoogleThinkingLow
	case "medium":
		return GoogleThinkingMedium
	case "high":
		return GoogleThinkingHigh
	case "xhigh":
		return GoogleThinkingXHigh
	default:
		return GoogleThinkingUnspecified
	}
}

// GetDisabledGoogleThinkingConfig disables thinking for the model's control
// style.
func GetDisabledGoogleThinkingConfig(model *Model) (*GoogleThinkingConfig, error) {
	if !UsesGoogleThinkingLevel(model) {
		return &GoogleThinkingConfig{ThinkingBudget: new(0)}, nil
	}
	fallback := ClampThinkingLevel(model, ThinkOff)
	if fallback == ThinkOff {
		return &GoogleThinkingConfig{ThinkingBudget: new(0)}, nil
	}
	resolved, err := ResolveGoogleThinkingLevel(model, fallback)
	if err != nil {
		return nil, err
	}
	return &GoogleThinkingConfig{ThinkingLevel: ToGoogleThinkingLevel(resolved)}, nil
}

// IsThinkingPart: `thought: true` is the definitive thinking marker.
func IsThinkingPart(part *GooglePart) bool {
	return part.Thought != nil && *part.Thought
}

// RetainThoughtSignature keeps the last non-empty signature for the current
// streamed block (backends may only send it on the first delta).
func RetainThoughtSignature(existing string, incoming *string) string {
	if incoming != nil && *incoming != "" {
		return *incoming
	}
	return existing
}

// Thought signatures are protobuf `bytes`, and the proto3 JSON mapping accepts
// both standard and URL-safe base64; some Gemini-compatible hosts return the
// URL-safe alphabet, so `-` and `_` must be admitted (pi v1.8.0 5531da4d6). A
// dropped signature makes Gemini 3+ reject the follow-up with 400 INVALID_ARGUMENT.
var base64SignaturePattern = regexp.MustCompile(`^[A-Za-z0-9+/_-]+={0,2}$`)

func isValidThoughtSignature(signature string) bool {
	if signature == "" {
		return false
	}
	if len(signature)%4 != 0 {
		return false
	}
	return base64SignaturePattern.MatchString(signature)
}

// resolveThoughtSignature keeps signatures only for the same provider/model
// and when they are valid base64.
func resolveThoughtSignature(isSameProviderAndModel bool, signature string) string {
	if isSameProviderAndModel && isValidThoughtSignature(signature) {
		return signature
	}
	return ""
}

// RequiresToolCallID reports whether the model needs explicit tool call ids.
// compat.requiresToolCallId overrides the model ID fallback (pi v1.11.0
// ab4f5645a google-shared.ts).
func RequiresToolCallID(model *Model) bool {
	if model.Compat != nil && model.Compat.Google != nil && model.Compat.Google.RequiresToolCallID != nil {
		return *model.Compat.Google.RequiresToolCallID
	}
	return requiresToolCallIDByID(model.ID)
}

func requiresToolCallIDByID(modelID string) bool {
	return strings.HasPrefix(modelID, "claude-") ||
		strings.HasPrefix(modelID, "gpt-oss-") ||
		isGemini3OrLaterByID(modelID)
}

func isGemini3OrLaterByID(modelID string) bool {
	major, matched := getGeminiMajorVersion(modelID)
	return matched && major >= 3
}

// getGeminiMajorVersion reports the version digit run and whether the pattern
// matched at all. The reference returns number | undefined, so "gemini-0" (parsed,
// major 0) and "gemini" (not matched) are different answers; a bare 0 cannot carry
// both.
func getGeminiMajorVersion(modelID string) (major int, matched bool) {
	match := geminiMajorVersionPattern.FindStringSubmatch(JSLower(modelID))
	if match == nil {
		return 0, false
	}
	// Number.parseInt, not strconv.Atoi: a digit run too large for int64 still
	// PARSES in JavaScript (Number.parseInt("99999999999999999999") is 1e20), so it
	// counts as a match with a huge major version and the caller reports no
	// multimodal support. Atoi errored, which this function reports as "the pattern
	// did not match", flipping the answer to support.
	value, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		// Only a digit run can reach the regexp's capture, so a parse failure means
		// the value overflowed float64: still a match, saturating like JS Infinity.
		return math.MaxInt, true
	}
	return jsnum.ToInt(value), true
}

func supportsMultimodalFunctionResponse(modelID string) bool {
	major, matched := getGeminiMajorVersion(modelID)
	if matched {
		return major >= 3
	}
	return true
}

// GooglePart is one Gemini content part. The wire may carry `"text": ""`, so
// presence is tracked separately from the value: upstream keys block creation
// and deltas on `part.text !== undefined`, not on non-empty text.
type GooglePart struct {
	FunctionCall     *GoogleFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *GoogleFunctionResponse `json:"functionResponse,omitempty"`
	InlineData       *GoogleInlineData       `json:"inlineData,omitempty"`
	Text             string                  `json:"text,omitempty"`
	Thought          *bool                   `json:"thought,omitempty"`
	ThoughtSignature *string                 `json:"thoughtSignature,omitempty"`

	textPresent bool
}

// UnmarshalJSON records whether the wire carried a `text` member.
func (p *GooglePart) UnmarshalJSON(data []byte) error {
	type plain GooglePart
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		// A member of the wrong type (a string `thought`, a numeric
		// thoughtSignature) failed the whole part, and the stream loop drops a
		// chunk it cannot decode, so the model's text or function call was lost.
		// The reference reads an already-parsed SDK object, where such a value
		// stays as it arrived and is simply truthy or not, so keep the members
		// that fit and skip the rest.
		decoded = plain{}
		var members map[string]json.RawMessage
		if json.Unmarshal(data, &members) == nil && members != nil {
			for name, raw := range members {
				wrapped, err := MarshalJSON(map[string]json.RawMessage{name: raw})
				if err != nil {
					continue
				}
				_ = json.Unmarshal(wrapped, &decoded)
			}
		}
	}
	var probe struct {
		Text json.RawMessage `json:"text"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	*p = GooglePart(decoded)
	p.textPresent = len(probe.Text) > 0
	if p.textPresent && p.Text == "" {
		// The reference tests `part.text !== undefined` and concatenates the
		// value, so a text member of another JSON type is String()-coerced
		// rather than dropped (D624). A Go string field only accepts a JSON
		// string, which leaves "" for null, a number, a bool or a container.
		var value any
		if json.Unmarshal(probe.Text, &value) == nil {
			p.Text = JSValueToString(value)
		}
	}
	return nil
}

// HasText reports whether the part carries a text member, empty or not.
func (p *GooglePart) HasText() bool { return p.textPresent || p.Text != "" }

// GoogleInlineData is base64 media.
type GoogleInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

// GoogleFunctionCall is a model tool call.
type GoogleFunctionCall struct {
	Name      string          `json:"name"`
	Args      json.RawMessage `json:"args,omitempty"`
	ID        string          `json:"id,omitempty"`
	idPresent bool
}

func (c GoogleFunctionCall) wireID() *string {
	if c.idPresent || c.ID != "" {
		return &c.ID
	}
	return nil
}

// MarshalJSON keeps an explicit empty id when the model requires tool ids.
func (c GoogleFunctionCall) MarshalJSON() ([]byte, error) {
	return MarshalJSON(struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args,omitempty"`
		ID   *string         `json:"id,omitempty"`
	}{c.Name, c.Args, c.wireID()})
}

// GoogleFunctionResponse is a tool result.
type GoogleFunctionResponse struct {
	Name      string          `json:"name"`
	Response  json.RawMessage `json:"response,omitempty"`
	Parts     []GooglePart    `json:"parts,omitempty"`
	ID        string          `json:"id,omitempty"`
	idPresent bool
}

func (r GoogleFunctionResponse) wireID() *string {
	if r.idPresent || r.ID != "" {
		return &r.ID
	}
	return nil
}

// MarshalJSON keeps an explicit empty id when the model requires tool ids.
func (r GoogleFunctionResponse) MarshalJSON() ([]byte, error) {
	return MarshalJSON(struct {
		Name     string          `json:"name"`
		Response json.RawMessage `json:"response,omitempty"`
		Parts    []GooglePart    `json:"parts,omitempty"`
		ID       *string         `json:"id,omitempty"`
	}{r.Name, r.Response, r.Parts, r.wireID()})
}

// GoogleContent is one conversation turn.
type GoogleContent struct {
	Parts       []GooglePart `json:"parts"`
	Role        string       `json:"role"`
	rolePresent bool
}

func (c GoogleContent) wireRole() *string {
	if c.rolePresent || c.Role != "" {
		return &c.Role
	}
	return nil
}

// MarshalJSON omits an absent role and keeps an explicit empty one.
func (c GoogleContent) MarshalJSON() ([]byte, error) {
	parts, err := MarshalJSON(c.Parts)
	if err != nil {
		return nil, err
	}
	var out orderedJSONFields
	out.set("parts", parts)
	if role := c.wireRole(); role != nil {
		encoded, err := MarshalJSON(role)
		if err != nil {
			return nil, err
		}
		out.set("role", encoded)
	}
	return out.marshal()
}

// GoogleThinkingConfig is the thinking control.
type GoogleThinkingConfig struct {
	IncludeThoughts *bool                  `json:"includeThoughts,omitempty"`
	ThinkingLevel   GoogleApiThinkingLevel `json:"thinkingLevel,omitempty"`
	ThinkingBudget  *int                   `json:"thinkingBudget,omitempty"`
}

// ConvertGoogleMessages converts transcript messages to Gemini contents
// (port of google-shared convertMessages). The leading system prompt travels
// as systemInstruction and is removed here.
func ConvertGoogleMessages(model *Model, context TranscriptContext) ([]GoogleContent, error) {
	// Gemini has no mid-conversation system messages; the leading prompt is
	// sent as systemInstruction.
	collapsed := CollapseSystemMessages(context)
	conversation := WithoutInitialSystemMessage(collapsed.Messages)
	// The reference builds `const contents: Content[] = []`, so an empty
	// transcript writes `"contents": []`, not `null`.
	contents := []GoogleContent{}

	normalizeToolCallID := func(id string, _ *Model, _ *AssistantMessage) string {
		if !RequiresToolCallID(model) {
			return id
		}
		return JSSlice(sanitizeID(id), 0, 64)
	}
	transformedMessages := TransformMessages(conversation, model, normalizeToolCallID)

	for _, msg := range transformedMessages {
		switch m := msg.(type) {
		case *UserMessage:
			if m.Content.Blocks == nil {
				contents = append(contents, GoogleContent{Role: "user", Parts: []GooglePart{{Text: m.Content.Text}}})
			} else {
				var parts []GooglePart
				for _, item := range m.Content.Blocks {
					switch b := item.(type) {
					case TextContent:
						parts = append(parts, GooglePart{Text: b.Text})
					case ImageContent:
						parts = append(parts, GooglePart{InlineData: &GoogleInlineData{MimeType: b.MimeType, Data: b.Data}})
					}
				}
				if len(parts) == 0 {
					continue
				}
				contents = append(contents, GoogleContent{Role: "user", Parts: parts})
			}
		case *AssistantMessage:
			var parts []GooglePart
			isSameProviderAndModel := m.Provider == model.Provider && m.Model == model.ID

			for _, block := range m.Content {
				switch b := block.(type) {
				case TextContent:
					thoughtSignature := resolveThoughtSignature(isSameProviderAndModel, deref(b.TextSignature))
					// Empty text blocks are skipped unless they carry a
					// thought signature (Gemini attaches signatures to empty
					// parts and requires them echoed back).
					if (b.Text == "" || JSTrim(b.Text) == "") && thoughtSignature == "" {
						continue
					}
					part := GooglePart{Text: b.Text}
					if thoughtSignature != "" {
						sig := thoughtSignature
						part.ThoughtSignature = &sig
					}
					parts = append(parts, part)
				case ThinkingContent:
					if isSameProviderAndModel {
						thoughtSignature := resolveThoughtSignature(isSameProviderAndModel, deref(b.ThinkingSignature))
						if (b.Thinking == "" || JSTrim(b.Thinking) == "") && thoughtSignature == "" {
							continue
						}
						thought := true
						part := GooglePart{Text: b.Thinking, Thought: &thought}
						if thoughtSignature != "" {
							sig := thoughtSignature
							part.ThoughtSignature = &sig
						}
						parts = append(parts, part)
					} else {
						// Cross-provider/model: the signature is unusable,
						// empty blocks stay dropped.
						if b.Thinking == "" || JSTrim(b.Thinking) == "" {
							continue
						}
						parts = append(parts, GooglePart{Text: b.Thinking})
					}
				case ToolCall:
					thoughtSignature := resolveThoughtSignature(isSameProviderAndModel, deref(b.ThoughtSignature))
					arguments := b.Arguments
					if len(arguments) == 0 || strings.TrimSpace(string(arguments)) == "null" {
						arguments = json.RawMessage(`{}`)
					}
					call := &GoogleFunctionCall{Name: b.Name, Args: arguments}
					if RequiresToolCallID(model) {
						call.ID = b.ID
						call.idPresent = true
					}
					part := GooglePart{FunctionCall: call}
					if thoughtSignature != "" {
						sig := thoughtSignature
						part.ThoughtSignature = &sig
					}
					parts = append(parts, part)
				}
			}
			if len(parts) == 0 {
				continue
			}
			contents = append(contents, GoogleContent{Role: "model", Parts: parts})
		case *ToolResultMessage:
			var textParts []string
			var images []ImageContent
			hasImageInput := false
			for _, input := range model.Input {
				if input == "image" {
					hasImageInput = true
				}
			}
			for _, block := range m.Content {
				switch b := block.(type) {
				case TextContent:
					textParts = append(textParts, b.Text)
				case ImageContent:
					if hasImageInput {
						images = append(images, b)
					}
				}
			}
			textResult := strings.Join(textParts, "\n")
			// Whitespace-only text counts as no text: some providers reject it with a
			// 400, which then repeats on every request (upstream 4dd2b149d, #8720).
			hasText := !JSTrimIsEmpty(textResult)
			hasImages := len(images) > 0

			modelSupportsMultimodal := supportsMultimodalFunctionResponse(model.ID)
			responseValue := ""
			switch {
			case hasText:
				responseValue = textResult
			case hasImages:
				responseValue = "(see attached image)"
			}
			var imageParts []GooglePart
			for _, image := range images {
				imageParts = append(imageParts, GooglePart{InlineData: &GoogleInlineData{MimeType: image.MimeType, Data: image.Data}})
			}

			// "output" key for success, "error" for errors (SDK docs).
			var response json.RawMessage
			if m.IsError {
				response = mustMarshalJSON(map[string]any{"error": responseValue})
			} else {
				response = mustMarshalJSON(map[string]any{"output": responseValue})
			}
			functionResponse := &GoogleFunctionResponse{Name: m.ToolName, Response: response}
			if hasImages && modelSupportsMultimodal {
				functionResponse.Parts = imageParts
			}
			if RequiresToolCallID(model) {
				functionResponse.ID = m.ToolCallID
				functionResponse.idPresent = true
			}
			part := GooglePart{FunctionResponse: functionResponse}

			// Cloud Code Assist requires all function responses in a single
			// user turn; merge when the last content already is one.
			if len(contents) > 0 {
				last := &contents[len(contents)-1]
				mergeable := last.Role == "user"
				if mergeable {
					hasFunctionResponse := false
					for _, p := range last.Parts {
						if p.FunctionResponse != nil {
							hasFunctionResponse = true
						}
					}
					if hasFunctionResponse {
						last.Parts = append(last.Parts, part)
						if hasImages && !modelSupportsMultimodal {
							contents = append(contents, GoogleContent{
								Role: "user", Parts: append([]GooglePart{{Text: "Tool result image:"}}, imageParts...),
							})
						}
						continue
					}
				}
			}
			contents = append(contents, GoogleContent{Role: "user", Parts: []GooglePart{part}})
			if hasImages && !modelSupportsMultimodal {
				contents = append(contents, GoogleContent{
					Role: "user", Parts: append([]GooglePart{{Text: "Tool result image:"}}, imageParts...),
				})
			}
		default:
			continue
		}
	}
	return contents, nil
}

var googleJSONSchemaMetaDeclarations = map[string]bool{
	"$schema": true, "$id": true, "$anchor": true, "$dynamicAnchor": true,
	"$vocabulary": true, "$comment": true, "$defs": true, "definitions": true,
}

// sanitizeForOpenAPI strips JSON-Schema meta declarations (needed when the
// legacy `parameters` field is used, e.g. Claude behind Cloud Code Assist).
// The schema is rewritten in place rather than decoded into an unordered Go
// value: the reference walks the parsed object, so member order survives, and
// it returns an array as it stands (D414 is the same rule for wire bytes).
func sanitizeForOpenAPI(schema json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(schema)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return schema
	}
	fields, err := decodeOrderedJSONFields(trimmed)
	if err != nil {
		return schema
	}
	out := &orderedJSONFields{}
	for _, key := range fields.keys {
		if googleJSONSchemaMetaDeclarations[key] {
			continue
		}
		out.set(key, sanitizeForOpenAPI(fields.values[key]))
	}
	encoded, err := out.marshal()
	if err != nil {
		return schema
	}
	return encoded
}

// googleJSONSchemaNameMaps are schema keywords whose values map names to
// subschemas, so their keys are not schema keywords (pi v1.5.0
// google-shared.ts).
var googleJSONSchemaNameMaps = map[string]bool{
	"properties": true, "patternProperties": true, "$defs": true,
	"definitions": true, "dependentSchemas": true, "dependencies": true,
}

// googleJSONSchemaSubschemas are keywords containing a subschema or an array of
// subschemas, not literal data.
var googleJSONSchemaSubschemas = map[string]bool{
	"additionalProperties": true, "unevaluatedProperties": true, "propertyNames": true,
	"items": true, "prefixItems": true, "additionalItems": true, "unevaluatedItems": true,
	"contains": true, "allOf": true, "anyOf": true, "oneOf": true, "not": true,
	"if": true, "then": true, "else": true, "contentSchema": true,
}

// rewriteGoogleConstAsEnum rewrites string and number `const` values to
// single-value `enum`s: Gemini ignores `const` in parametersJsonSchema but
// honors `enum` (pi v1.5.0 google-shared.ts). Member order is preserved, with
// `enum` appended where the removed `const` leaves it, like the JS delete and
// assignment.
func rewriteGoogleConstAsEnum(raw json.RawMessage, isNameMap bool) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return raw
	}
	switch trimmed[0] {
	case '[':
		var items []json.RawMessage
		if json.Unmarshal(trimmed, &items) != nil {
			return raw
		}
		rewritten := make([]json.RawMessage, len(items))
		for index, item := range items {
			rewritten[index] = rewriteGoogleConstAsEnum(item, false)
		}
		encoded, err := MarshalJSON(rewritten)
		if err != nil {
			return raw
		}
		return encoded
	case '{':
		fields, err := decodeOrderedJSONFields(trimmed)
		if err != nil {
			return raw
		}
		rewriteConst := false
		constValue := bytes.TrimSpace(fields.values["const"])
		if !isNameMap && fields.values["enum"] == nil && len(constValue) > 0 &&
			(constValue[0] == '"' || constValue[0] == '-' || (constValue[0] >= '0' && constValue[0] <= '9')) {
			rewriteConst = true
		}
		out := &orderedJSONFields{}
		for _, key := range fields.keys {
			if rewriteConst && key == "const" {
				continue
			}
			value := fields.values[key]
			switch {
			case isNameMap || googleJSONSchemaSubschemas[key]:
				out.set(key, rewriteGoogleConstAsEnum(value, false))
			case googleJSONSchemaNameMaps[key]:
				out.set(key, rewriteGoogleConstAsEnum(value, true))
			default:
				out.set(key, value)
			}
		}
		if rewriteConst {
			enum := make([]byte, 0, len(constValue)+2)
			enum = append(enum, '[')
			enum = append(enum, constValue...)
			enum = append(enum, ']')
			out.set("enum", enum)
		}
		encoded, err := out.marshal()
		if err != nil {
			return raw
		}
		return encoded
	}
	return raw
}

// ConvertGoogleTools converts tools to Gemini functionDeclarations
// (port of convertTools).
func ConvertGoogleTools(tools []Tool, useParameters bool, supportsStrictMode bool) ([]GoogleToolGroup, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	var declarations []GoogleFunctionDeclaration
	for _, tool := range tools {
		strict, unset, err := ResolveJSONSchemaStrictSampling(tool, supportsStrictMode, nil)
		if err != nil {
			return nil, err
		}
		parameters := GetJSONSchemaToolParameters(tool, strict && !unset)
		declaration := GoogleFunctionDeclaration{Name: tool.Name, Description: tool.Description}
		if useParameters {
			declaration.Parameters = sanitizeForOpenAPI(parameters)
		} else {
			declaration.ParametersJSONSchema = rewriteGoogleConstAsEnum(parameters, false)
		}
		declarations = append(declarations, declaration)
	}
	return []GoogleToolGroup{{FunctionDeclarations: declarations}}, nil
}

// GoogleToolGroup is one `tools` entry.
type GoogleToolGroup struct {
	FunctionDeclarations []GoogleFunctionDeclaration `json:"functionDeclarations"`
}

// GoogleFunctionDeclaration is one function declaration.
type GoogleFunctionDeclaration struct {
	Name                 string          `json:"name"`
	Description          string          `json:"description"`
	Parameters           json.RawMessage `json:"parameters,omitempty"`
	ParametersJSONSchema json.RawMessage `json:"parametersJsonSchema,omitempty"`
}

// SupportsGoogleStrictToolSampling: Gemini 3+ (or compat.supportsStrictMode) enforces required parameters in
// validated tool-calling modes.
func SupportsGoogleStrictToolSampling(model *Model) bool {
	if model.Compat != nil && model.Compat.Google != nil && model.Compat.Google.SupportsStrictMode != nil {
		return *model.Compat.Google.SupportsStrictMode
	}
	return isGemini3OrLaterByID(model.ID)
}

// MapGoogleToolChoice maps a tool choice string to the Gemini mode.
func MapGoogleToolChoice(choice string) string {
	switch choice {
	case "auto":
		return "AUTO"
	case "none":
		return "NONE"
	case "any":
		return "ANY"
	default:
		return "AUTO"
	}
}

// ResolveGoogleFunctionCallingMode resolves the function calling mode.
func ResolveGoogleFunctionCallingMode(tools []Tool, toolChoice string, supportsStrictMode bool) string {
	useStrictMode := false
	for _, tool := range tools {
		strict, unset, err := ResolveJSONSchemaStrictSampling(tool, supportsStrictMode, nil)
		if err == nil && !unset && strict {
			useStrictMode = true
		}
	}
	if toolChoice == "none" || toolChoice == "any" {
		return MapGoogleToolChoice(toolChoice)
	}
	if useStrictMode {
		return "VALIDATED"
	}
	if toolChoice != "" {
		return MapGoogleToolChoice(toolChoice)
	}
	return ""
}

// MapGoogleStopReason maps a Gemini finish reason to pi's StopReason; any
// safety/other reason is an error (port of mapStopReason).
func MapGoogleStopReason(reason string) (StopReason, error) {
	switch reason {
	case "STOP":
		return StopStop, nil
	case "MAX_TOKENS", "CONTINUATION":
		// 1.6.0: a per-request token limit reaches pi as "length"; pi does not
		// resume with the continuation token (google-shared.ts mapStopReason).
		return StopLength, nil
	case "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "SAFETY", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT",
		"IMAGE_RECITATION", "IMAGE_OTHER", "RECITATION", "FINISH_REASON_UNSPECIFIED", "OTHER", "LANGUAGE",
		"MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL", "TOO_MANY_TOOL_CALLS", "NO_IMAGE",
		// The rest of the SDK's error enum. Missing these made pier report
		// "Unhandled stop reason" and abort the stream, where the reference records
		// the raw reason and continues with StopError (#12622, pi v1.8.0 db5ee1b18).
		"MISSING_THOUGHT_SIGNATURE", "MALFORMED_RESPONSE", "ESCALATION",
		"PUP_LIMITED_DISABLED", "MODEL_ARMOR":
		return StopError, nil
	default:
		// Upstream's switch is exhaustive over the SDK enum and throws for
		// anything else.
		return "", fmt.Errorf("Unhandled stop reason: %s", reason)
	}
}
