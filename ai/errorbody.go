package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Port of utils/error-body.ts: shared normalization for provider HTTP error
// objects. In Go, provider errors are ProviderError values carrying the
// status and raw body, so the SDK-shape probing collapses to reading those.

const MaxProviderErrorBodyChars = 4000

// isContextError reports whether err is the caller's cancellation rather than a
// provider failure.
func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// RequestAbortedMessage is the canonical text for a canceled request. Upstream
// throws Error("Request was aborted") when the request signal is aborted, and
// the transcript renders it as "Operation aborted".
const RequestAbortedMessage = "Request was aborted"

// errRequestAborted is the error a provider stream fails with when its request
// context ends.
var errRequestAborted = errors.New(RequestAbortedMessage)

// NormalizedProviderError is the shared error surface providers compose into
// display strings.
type NormalizedProviderError struct {
	// Status is the HTTP status code, when one could be extracted.
	Status int
	// Body is the raw HTTP body reason, trimmed and truncated to the cap.
	Body string
	// Message is error.Error().
	Message string
	// MessageCarriesBody is true when Message already contains the body.
	MessageCarriesBody bool
}

// NormalizeProviderError probes the error for status/body. In Go the only
// error shape carrying HTTP data is *ProviderError.
func NormalizeProviderError(err error) NormalizedProviderError {
	if err == nil {
		return NormalizedProviderError{Message: "undefined"}
	}
	// A canceled request is an abort, not a provider failure: report the
	// canonical abort text so the transcript shows "Operation aborted". A
	// wrapped context error counts too, since providers compose their fail path
	// around it (D256).
	if isContextError(err) {
		return NormalizedProviderError{Message: RequestAbortedMessage}
	}
	// An exact match, not errors.AsType: a ModelsError from an OAuth refresh
	// wraps the token endpoint's ProviderError, and its own message is the one
	// to show.
	pe, ok := err.(*ProviderError) // exact match, see above
	if !ok {
		return NormalizedProviderError{Message: err.Error(), MessageCarriesBody: false}
	}
	body := JSTrim(pe.Body)
	if body == "" {
		body = ""
	} else {
		body = TruncateErrorText(body, MaxProviderErrorBodyChars)
	}
	messageCarriesBody := body == "" || strings.Contains(pe.Message, body)
	return NormalizedProviderError{
		Status: pe.Status, Body: body, Message: pe.Message, MessageCarriesBody: messageCarriesBody,
	}
}

// FormatProviderError composes a display string from a normalized error.
// When the message already carries the body or no body/status was extracted,
// the message is returned unchanged; otherwise status and body are surfaced
// with an optional provider prefix.
func FormatProviderError(norm NormalizedProviderError, prefix string) string {
	if norm.MessageCarriesBody || norm.Status == 0 || norm.Body == "" {
		if prefix != "" && norm.Status != 0 {
			return fmt.Sprintf("%s (%d): %s", prefix, norm.Status, norm.Message)
		}
		return norm.Message
	}
	if prefix != "" {
		return fmt.Sprintf("%s (%d): %s", prefix, norm.Status, norm.Body)
	}
	return fmt.Sprintf("%d: %s", norm.Status, norm.Body)
}

// TruncateErrorText appends an ellipsis marker beyond the cap.
func TruncateErrorText(text string, maxChars int) string {
	if JSLength(text) <= maxChars {
		return text
	}
	return ownedJSSlice(text, 0, maxChars) + fmt.Sprintf("... [truncated %d chars]", JSLength(text)-maxChars)
}

// ShortHash is a fast deterministic hash to shorten long strings
// (port of utils/hash.ts shortHash with JS 32-bit integer semantics).
func ShortHash(str string) string {
	const (
		h1Seed = uint32(0xdeadbeef)
		h2Seed = uint32(0x41c6ce57)
	)
	h1, h2 := h1Seed, h2Seed
	// JS charCodeAt is UTF-16; hash code units.
	units := utf16Units(str)
	for _, ch := range units {
		h1 = imul(h1^uint32(ch), 2654435761)
		h2 = imul(h2^uint32(ch), 1597334677)
	}
	h1 = imul(h1^(h1>>16), 2246822507) ^ imul(h2^(h2>>13), 3266489909)
	h2 = imul(h2^(h2>>16), 2246822507) ^ imul(h1^(h1>>13), 3266489909)
	return jsUintToString(h2, 36) + jsUintToString(h1, 36)
}

func utf16Units(s string) []uint16 {
	out := make([]uint16, 0, len(s))
	for _, r := range s {
		if r <= 0xFFFF {
			out = append(out, uint16(r))
		} else {
			r -= 0x10000
			out = append(out, uint16(0xD800+(r>>10)), uint16(0xDC00+(r&0x3FF)))
		}
	}
	return out
}

// imul is JS Math.imul: 32-bit integer multiplication.
func imul(a, b uint32) uint32 { return a * b }

// jsUintToString formats like JS (x >>> 0).toString(radix).
func jsUintToString(v uint32, radix int) string {
	if v == 0 {
		return "0"
	}
	digits := "0123456789abcdefghijklmnopqrstuvwxyz"
	var out []byte
	for v > 0 {
		out = append([]byte{digits[v%uint32(radix)]}, out...)
		v /= uint32(radix)
	}
	return string(out)
}

// OpenAIPromptCacheKeyMaxLength is the 64-char limit OpenAI enforces on prompt
// cache keys, counted by code points (port of openai-prompt-cache.ts).
const OpenAIPromptCacheKeyMaxLength = 64

// ClampOpenAIPromptCacheKey clamps a prompt cache key to OpenAI's limit.
func ClampOpenAIPromptCacheKey(key string) string {
	runes := []rune(key)
	if len(runes) <= OpenAIPromptCacheKeyMaxLength {
		return key
	}
	return string(runes[:OpenAIPromptCacheKeyMaxLength])
}

// --- api/github-copilot-headers.ts ---

// InferCopilotInitiator reports whether the request is user-initiated or
// agent-initiated.
func InferCopilotInitiator(messages []Message) string {
	if last := len(messages) - 1; last >= 0 {
		if RoleOf(messages[last]) != RoleUser {
			return "agent"
		}
	}
	return "user"
}

// HasCopilotVisionInput reports whether the transcript carries images
// (Copilot requires the Copilot-Vision-Request header then).
func HasCopilotVisionInput(messages []Message) bool {
	for _, msg := range messages {
		switch m := msg.(type) {
		case *UserMessage:
			for _, block := range m.Content.Blocks {
				switch image := block.(type) {
				case ImageContent:
					return true
				case *ImageContent:
					if image != nil {
						return true
					}
				}
			}
		case *ToolResultMessage:
			for _, block := range m.Content {
				switch image := block.(type) {
				case ImageContent:
					return true
				case *ImageContent:
					if image != nil {
						return true
					}
				}
			}
		}
	}
	return false
}

// BuildCopilotDynamicHeaders builds Copilot's per-request headers.
func BuildCopilotDynamicHeaders(messages []Message, hasImages bool) map[string]string {
	headers := map[string]string{
		"X-Initiator":   InferCopilotInitiator(messages),
		"Openai-Intent": "conversation-edits",
	}
	if hasImages {
		headers["Copilot-Vision-Request"] = "true"
	}
	return headers
}

// --- grammar constrained sampling (api/constrained-sampling.ts remainder) ---

// GrammarConstrainedSampling resolves a tool's grammar variant.
type GrammarConstrainedSampling struct {
	Format        string // "lark" | "regex"
	Definition    string
	InputProperty string
}

// inferGrammarInputProperty requires exactly one required string property.
// Each member keeps the reference's own rejection message, so a wrong-typed
// member must not fail a whole-schema decode first (v1.5.2
// constrained-sampling.ts inferGrammarInputProperty reads them one at a time).
func inferGrammarInputProperty(tool Tool) (string, error) {
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(tool.Parameters, &schema); err != nil || schema == nil {
		return "", errors.New("grammar constrained sampling requires an object parameter schema")
	}
	var schemaType any
	if raw, ok := schema["type"]; ok {
		_ = json.Unmarshal(raw, &schemaType)
	}
	if text, ok := schemaType.(string); !ok || text != "object" {
		return "", errors.New("grammar constrained sampling requires an object parameter schema")
	}
	var required any
	if raw, ok := schema["required"]; ok {
		_ = json.Unmarshal(raw, &required)
	}
	requiredList, isList := required.([]any)
	if !isList || len(requiredList) != 1 {
		return "", errors.New("grammar constrained sampling requires exactly one required string property")
	}
	inputProperty, isName := requiredList[0].(string)
	if !isName {
		return "", errors.New("grammar constrained sampling requires exactly one required string property")
	}
	var properties map[string]json.RawMessage
	if raw, ok := schema["properties"]; ok {
		_ = json.Unmarshal(raw, &properties)
	}
	property, ok := properties[inputProperty]
	// The reference tests the entry for truthiness, so any falsy JSON value is
	// a missing entry rather than a wrong-typed one.
	if !ok || !schemaValueTruthy(decodeSchemaValue(property)) {
		return "", fmt.Errorf("grammar constrained sampling requires a properties entry for %s", inputProperty)
	}
	var propertySchema struct {
		Type any `json:"type"`
	}
	_ = json.Unmarshal(property, &propertySchema)
	if text, ok := propertySchema.Type.(string); !ok || text != "string" {
		return "", fmt.Errorf("grammar constrained sampling property %s must have type string", inputProperty)
	}
	return inputProperty, nil
}

func schemaValueTruthy(value *schemaValue) bool {
	switch {
	case value == nil || value.Null || value.IsUndefined:
		return false
	case value.IsBool:
		return value.Bool
	case value.IsNumber:
		return value.Number != 0
	case value.IsBigInt:
		return value.BigInt != "0"
	case value.IsString:
		return value.String != ""
	case value.IsArray:
		return true
	case value.Object != nil:
		return true
	default:
		return false
	}
}

// ResolveGrammarConstrainedSampling resolves the tool's grammar variant
// (port of resolveGrammarConstrainedSampling).
func ResolveGrammarConstrainedSampling(tool Tool, supportsOpenAIGrammarTools bool) (*GrammarConstrainedSampling, error) {
	config := tool.ConstrainedSampling
	if !config.Set || config.False || config.Config == nil || config.Config.Type != "grammar" {
		return nil, nil
	}
	if !supportsOpenAIGrammarTools {
		return nil, nil
	}
	larkDefinition, hasLark := config.Config.Variants["openai_lark"]
	regexDefinition, hasRegex := config.Config.Variants["openai_regex"]
	hasLarkDefinition := hasLark && JSTrim(larkDefinition) != ""
	hasRegexDefinition := hasRegex && JSTrim(regexDefinition) != ""
	if !hasLarkDefinition && !hasRegexDefinition {
		return nil, fmt.Errorf("Tool \"%s\" cannot use grammar constrained sampling: no supported grammar variant was provided.", tool.Name)
	}
	inputProperty, err := inferGrammarInputProperty(tool)
	if err != nil {
		return nil, fmt.Errorf("Tool \"%s\" cannot use grammar constrained sampling: %s.", tool.Name, err.Error())
	}
	if hasLarkDefinition {
		return &GrammarConstrainedSampling{Format: "lark", Definition: larkDefinition, InputProperty: inputProperty}, nil
	}
	return &GrammarConstrainedSampling{Format: "regex", Definition: regexDefinition, InputProperty: inputProperty}, nil
}

// GetGrammarToolInput extracts the grammar input property value
// (port of getGrammarToolInput).
func GetGrammarToolInput(toolName string, arguments json.RawMessage, inputProperty string) (string, error) {
	var args map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &args); err == nil {
		if raw, ok := args[inputProperty]; ok {
			var s string
			if err := json.Unmarshal(raw, &s); err == nil {
				return s, nil
			}
		}
	}
	return "", fmt.Errorf("Grammar tool call \"%s\" requires argument \"%s\" to be a string.", toolName, inputProperty)
}

// GrammarToolInputJSONBuffer tracks the streaming custom-tool input.
type GrammarToolInputJSONBuffer struct {
	Input   string
	Started bool
	Closed  bool
}

// AppendGrammarToolInputJSONDelta wraps input deltas into a JSON object
// stream (port of appendGrammarToolInputJsonDelta). Returns "" when no
// delta should be emitted; ok is false on errors.
func AppendGrammarToolInputJSONDelta(buffer *GrammarToolInputJSONBuffer, inputProperty, nextInput string, closing bool) (delta string, ok bool, err error) {
	if buffer.Closed {
		if closing && nextInput == buffer.Input {
			return "", true, nil
		}
		return "", false, fmt.Errorf("grammar tool input for property \"%s\" changed after it was closed", inputProperty)
	}
	if !strings.HasPrefix(nextInput, buffer.Input) {
		return "", false, fmt.Errorf("grammar tool input for property \"%s\" changed non-monotonically", inputProperty)
	}
	// buffer.Input is a byte prefix of nextInput (checked above), so the delta
	// starts at len(buffer.Input). JS slice(buffer.input.length) indexes UTF-16
	// units, but slicing a Go string there would cut multi-byte text.
	inputDelta := nextInput[len(buffer.Input):]
	if !closing && len(inputDelta) == 0 {
		return "", true, nil
	}
	var out strings.Builder
	if !buffer.Started {
		out.WriteString("{")
		keyEnc, _ := MarshalJSON(inputProperty)
		out.Write(keyEnc)
		out.WriteString(":\"")
		buffer.Started = true
	}
	enc, _ := MarshalJSON(inputDelta)
	out.Write(enc[1 : len(enc)-1])
	buffer.Input = nextInput
	if closing {
		out.WriteString("\"}")
		buffer.Closed = true
	}
	return out.String(), true, nil
}

// CreateGrammarToolInputProperties maps tool names to their grammar input
// properties (port of createGrammarToolInputProperties).
func CreateGrammarToolInputProperties(tools []Tool, supportsOpenAIGrammarTools bool) map[string]string {
	properties := map[string]string{}
	for _, tool := range tools {
		grammar, err := ResolveGrammarConstrainedSampling(tool, supportsOpenAIGrammarTools)
		if err == nil && grammar != nil {
			properties[tool.Name] = grammar.InputProperty
		}
	}
	return properties
}
