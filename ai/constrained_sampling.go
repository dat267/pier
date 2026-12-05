package ai

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Port of api/constrained-sampling.ts.

type strictSchemaError struct{ msg string }

func (e *strictSchemaError) Error() string { return e.msg }

var unsupportedStrictSchemaKeys = []string{
	"$ref", "$defs", "definitions", "allOf", "oneOf", "patternProperties",
	"dependentSchemas", "dependencies", "unevaluatedProperties", "propertyNames",
	"contains", "prefixItems", "not", "if", "then", "else",
}

// schemaTypes reads a JSON Schema `type` member the way the reference does
// (pi v1.5.0 f9a26365 api/constrained-sampling.ts:40): a string is one type, and
// an array keeps its string members whatever the other members are. Decoding
// into []string instead would drop a whole ["object",5] array and let an object
// union past the anyOf guard (D429).
func schemaTypes(data json.RawMessage) []string {
	// encoding/json decodes a JSON null into a string as "" without an error,
	// so require the member to actually be a JSON string.
	if len(data) > 0 && data[0] == '"' {
		var single string
		if err := json.Unmarshal(data, &single); err == nil {
			return []string{single}
		}
	}
	var members []json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return nil
	}
	types := make([]string, 0, len(members))
	for _, member := range members {
		// encoding/json decodes a JSON null into a string as "" without an
		// error, which would add an empty type name; require the member's own
		// JSON type to be a string.
		if len(member) == 0 || member[0] != '"' {
			continue
		}
		var name string
		if err := json.Unmarshal(member, &name); err == nil {
			types = append(types, name)
		}
	}
	return types
}

func isStructuredSchema(data json.RawMessage) bool {
	node, err := decodeOrderedJSONFields(data)
	if err != nil {
		return false
	}
	types := []string{}
	if t, ok := node.raw("type"); ok {
		types = schemaTypes(t)
	}
	for _, ty := range types {
		if ty == "object" || ty == "array" {
			return true
		}
	}
	_, hasProps := node.raw("properties")
	_, hasItems := node.raw("items")
	return hasProps || hasItems
}

func schemaAllowsNull(data json.RawMessage) bool {
	node, err := decodeOrderedJSONFields(data)
	if err != nil {
		return false
	}
	if t, ok := node.raw("type"); ok {
		if slices.Contains(schemaTypes(t), "null") {
			return true
		}
	}
	if c, ok := node.raw("const"); ok && string(c) == "null" {
		return true
	}
	if e, ok := node.raw("enum"); ok {
		var list []json.RawMessage
		if err := json.Unmarshal(e, &list); err == nil {
			for _, v := range list {
				if string(v) == "null" {
					return true
				}
			}
		}
	}
	if anyOf, ok := node.raw("anyOf"); ok {
		var list []json.RawMessage
		if err := json.Unmarshal(anyOf, &list); err == nil {
			if slices.ContainsFunc(list, schemaAllowsNull) {
				return true
			}
		}
	}
	return false
}

// UnsupportedStrictSchemaKeywordCheck reports whether a provider's strict mode
// rejects a schema keyword with this value (upstream
// UnsupportedStrictSchemaKeywordCheck, 295cc72b0).
type UnsupportedStrictSchemaKeywordCheck func(key string, value json.RawMessage) bool

// AnthropicStrictUnsupportedKeyword is Anthropic's check: strict tool use
// rejects these keywords with a 400 for the whole request, so "prefer" tools
// that hit one fall back to non-strict.
// https://platform.claude.com/docs/en/build-with-claude/structured-outputs#json-schema-limitations
func AnthropicStrictUnsupportedKeyword(key string, value json.RawMessage) bool {
	switch key {
	case "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf",
		"maxItems", "uniqueItems", "minContains", "maxContains", "minProperties", "maxProperties":
		return true
	case "minItems":
		number := decodeSchemaValue(value)
		return !number.IsNumber || (number.Number != 0 && number.Number != 1)
	case "format":
		var format string
		if json.Unmarshal(value, &format) != nil {
			return true
		}
		return !anthropicStrictStringFormats[format]
	}
	return false
}

var anthropicStrictStringFormats = map[string]bool{
	"date-time": true, "time": true, "date": true, "duration": true,
	"email": true, "hostname": true, "uri": true, "ipv4": true, "ipv6": true, "uuid": true,
}

// jsonStringifySchemaValue renders a raw schema value the way JSON.stringify
// renders the parsed value, or the raw bytes when it cannot be parsed.
func jsonStringifySchemaValue(raw json.RawMessage) string {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return string(raw)
	}
	encoded, err := MarshalJSON(value)
	if err != nil {
		return string(raw)
	}
	return string(encoded)
}

// schemaRequiredMembers reads a `required` array, requiring every member to be
// a JSON string. It reports false for a non-array, a null array, or any non-string
// member, which is what the reference's
// `!Array.isArray(...) || some((key) => typeof key !== "string")` rejects.
func schemaRequiredMembers(data json.RawMessage) ([]string, bool) {
	var members []json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil || members == nil {
		return nil, false
	}
	required := make([]string, 0, len(members))
	for _, member := range members {
		// encoding/json decodes a JSON null or a number into a string without
		// an error, so require the member's own JSON type to be a string.
		if len(member) == 0 || member[0] != '"' {
			return nil, false
		}
		var key string
		if err := json.Unmarshal(member, &key); err != nil {
			return nil, false
		}
		required = append(required, key)
	}
	return required, true
}

func makeSchemaNodeStrict(node *orderedJSONFields, check UnsupportedStrictSchemaKeywordCheck) error {
	for _, key := range unsupportedStrictSchemaKeys {
		if _, ok := node.raw(key); ok {
			return &strictSchemaError{msg: key + " schemas are unsupported"}
		}
	}
	if check != nil {
		for _, key := range node.keys {
			if check(key, node.values[key]) {
				// Upstream reports `key: JSON.stringify(value) is unsupported`;
				// the parsed round trip canonicalizes escapes and numbers.
				return &strictSchemaError{msg: key + ": " + jsonStringifySchemaValue(node.values[key]) + " is unsupported"}
			}
		}
	}

	// OpenAI strict mode rejects nodes without a type; a bare enum counts as typed,
	// a bare const does not (constrained-sampling.ts, v1.6.0).
	if _, hasType := node.raw("type"); !hasType {
		_, hasAnyOf := node.raw("anyOf")
		_, hasEnum := node.raw("enum")
		if !hasAnyOf && !hasEnum {
			return &strictSchemaError{msg: "schemas without a type are unsupported"}
		}
	}

	if anyOfData, ok := node.raw("anyOf"); ok {
		var list []json.RawMessage
		if err := json.Unmarshal(anyOfData, &list); err != nil || len(list) == 0 {
			return &strictSchemaError{msg: "anyOf must contain at least one schema"}
		}
		for i, variant := range list {
			if isStructuredSchema(variant) {
				return &strictSchemaError{msg: "object and array unions are unsupported"}
			}
			strict, err := makeStrictSubSchemaValue(variant, check)
			if err != nil {
				return err
			}
			list[i] = strict
		}
		enc, _ := MarshalJSON(list)
		node.set("anyOf", enc)
	}

	if itemsData, ok := node.raw("items"); ok {
		// upstream tests `Array.isArray(schema.items)`, which is false for a JSON
		// null as well as for an object. Decoding into []json.RawMessage accepts
		// null with no error, so testing the decode result read `items: null` as
		// a tuple array and skipped the boolean-schema rejection for it (D856).
		if trimmed := bytes.TrimSpace(itemsData); len(trimmed) > 0 && trimmed[0] == '[' {
			return &strictSchemaError{msg: "tuple schemas are unsupported"}
		}
		strict, err := makeStrictSubSchemaValue(itemsData, check)
		if err != nil {
			return err
		}
		node.set("items", strict)
	}

	var objectType string
	if t, ok := node.raw("type"); ok {
		_ = json.Unmarshal(t, &objectType)
	}
	isObjectSchema := objectType == "object"

	if _, hasProps := node.raw("properties"); hasProps && !isObjectSchema {
		return &strictSchemaError{msg: "properties require type object"}
	}
	if !isObjectSchema {
		return nil
	}
	if ap, ok := node.raw("additionalProperties"); ok && string(ap) != "false" {
		return &strictSchemaError{msg: "schema-valued or true additionalProperties is unsupported"}
	}
	propsData, hasProps := node.raw("properties")
	var properties map[string]json.RawMessage
	if hasProps {
		if err := json.Unmarshal(propsData, &properties); err != nil || properties == nil {
			return &strictSchemaError{msg: "object properties must be a schema map"}
		}
	}
	var required []string
	if reqData, ok := node.raw("required"); ok {
		// Each member must be a JSON string: the reference tests
		// `typeof key !== "string"`. Decoding into []string would turn a JSON
		// null into "" without an error, so a null member would pass as long as
		// the schema has a property named "" (D660).
		members, ok := schemaRequiredMembers(reqData)
		if !ok {
			return &strictSchemaError{msg: "object required must be a string array"}
		}
		required = members
	}

	// Object.keys uses numeric-index order before other insertion-ordered keys.
	orderedProps := orderedKeys(propsData)

	requiredSet := map[string]bool{}
	for _, key := range required {
		requiredSet[key] = true
	}
	for _, key := range required {
		if _, ok := properties[key]; !ok {
			return &strictSchemaError{msg: "required contains an unknown property"}
		}
	}
	for _, key := range orderedProps {
		property, err := makeStrictSubSchemaValue(properties[key], check)
		if err != nil {
			return err
		}
		if !requiredSet[key] && !schemaAllowsNull(property) {
			property, _ = MarshalJSON(struct {
				AnyOf []json.RawMessage `json:"anyOf"`
			}{[]json.RawMessage{property, json.RawMessage(`{"type":"null"}`)}})
		}
		properties[key] = property
	}
	newRequired := append([]string{}, orderedProps...)
	reqEnc, _ := MarshalJSON(newRequired)
	node.set("required", reqEnc)
	node.set("additionalProperties", json.RawMessage("false"))
	if hasProps {
		propEnc, err := (&orderedJSONFields{values: properties, keys: orderedProps}).marshal()
		if err != nil {
			return err
		}
		node.set("properties", propEnc)
	}
	return nil
}

// compactSchemaJSON strips insignificant whitespace without reordering keys or
// rewriting tokens; already-compact input is returned as is.
func compactSchemaJSON(data json.RawMessage) (json.RawMessage, error) {
	if !bytes.ContainsAny(data, " \t\r\n") {
		return data, nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, data); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// orderedKeys recovers JavaScript Object.keys order from a JSON object.
func orderedKeys(data json.RawMessage) []string {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil
	}
	var keys []string
	seen := make(map[string]bool)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return keys
		}
		key := tok.(string)
		if !seen[key] {
			keys = appendJSObjectKey(keys, key)
			seen[key] = true
		}
		var raw json.RawMessage
		_ = dec.Decode(&raw)
	}
	return keys
}

// makeStrictSubSchemaValue returns the strict encoding of a sub-schema without
// the root object requirement: upstream recurses anyOf variants and array items
// through makeJsonSchemaNodeStrict directly, and only the tool's root schema
// must be an object.
func makeStrictSubSchemaValue(data json.RawMessage, check UnsupportedStrictSchemaKeywordCheck) (json.RawMessage, error) {
	// The reference clones the parsed schema and returns it to a JSON.stringify
	// that never emits insignificant whitespace, so an untouched member copied
	// from a pretty-printed schema file must be compacted here: the ordered
	// decoder otherwise copies each value's raw bytes through to the wire.
	if compacted, err := compactSchemaJSON(data); err == nil {
		data = compacted
	}
	node, err := decodeOrderedJSONFields(data)
	if err != nil {
		return nil, &strictSchemaError{msg: "boolean schemas are unsupported"}
	}
	if err := makeSchemaNodeStrict(node, check); err != nil {
		return nil, err
	}
	enc, err := node.marshal()
	if err != nil {
		return nil, err
	}
	return enc, nil
}

// makeStrictSubSchema returns the strict encoding of a tool's root schema. A
// non-object root is the root error rather than the nested boolean-schema
// error (makeStrictJsonSchema checks the clone before transforming it).
func makeStrictSubSchema(data json.RawMessage, check UnsupportedStrictSchemaKeywordCheck) (json.RawMessage, error) {
	if compacted, err := compactSchemaJSON(data); err == nil {
		data = compacted
	}
	node, err := decodeOrderedJSONFields(data)
	if err != nil {
		return nil, &strictSchemaError{msg: "root schema must have type object"}
	}
	if err := makeSchemaNodeStrict(node, check); err != nil {
		return nil, err
	}
	strict, err := node.marshal()
	if err != nil {
		return nil, err
	}
	t, _ := node.raw("type")
	var objectType string
	if json.Unmarshal(t, &objectType) != nil || objectType != "object" {
		return nil, &strictSchemaError{msg: "root schema must have type object"}
	}
	return strict, nil
}

// MakeStrictJSONSchema converts a tool schema to the strict subset expected
// by provider constrained sampling (port of makeStrictJsonSchema).
func MakeStrictJSONSchema(schema json.RawMessage) (json.RawMessage, error) {
	return makeStrictSubSchema(schema, nil)
}

// GetJSONSchemaToolParameters returns the tool parameters for a strictness
// mode (port of getJsonSchemaToolParameters).
func GetJSONSchemaToolParameters(tool Tool, strict bool) json.RawMessage {
	if !strict {
		return tool.Parameters
	}
	strictSchema, err := MakeStrictJSONSchema(tool.Parameters)
	if err != nil {
		return tool.Parameters
	}
	return strictSchema
}

// PrefersJSONSchemaStrictSampling reports whether the tool asks for strict
// JSON-schema sampling when the provider supports it (port of
// prefersJsonSchemaStrictSampling).
func PrefersJSONSchemaStrictSampling(tool Tool) bool {
	config := tool.ConstrainedSampling
	return config.Set && !config.False && config.Config != nil &&
		config.Config.Type == "json_schema" && config.Config.Strict == "prefer"
}

// ResolveJSONSchemaStrictSampling resolves whether a tool's json_schema
// constrained sampling applies (port of resolveJsonSchemaStrictSampling).
func ResolveJSONSchemaStrictSampling(tool Tool, supportsStrictMode bool, check UnsupportedStrictSchemaKeywordCheck) (strict bool, unset bool, err error) {
	config := tool.ConstrainedSampling
	if !config.Set || config.False || config.Config == nil || config.Config.Type != "json_schema" {
		return false, true, nil
	}
	cfg := config.Config
	if supportsStrictMode {
		if _, err := makeStrictSubSchema(tool.Parameters, check); err != nil {
			if _, ok := errors.AsType[*strictSchemaError](err); ok {
				if cfg.Strict != "require" {
					return false, true, nil
				}
				return false, false, fmt.Errorf("Tool \"%s\" requires JSON-schema constrained sampling, but %s.", tool.Name, err.Error())
			}
			return false, false, err
		}
		return true, false, nil
	}
	if cfg.Strict == "require" {
		return false, false, fmt.Errorf("Tool \"%s\" requires JSON-schema constrained sampling, but strict tools are unsupported.", tool.Name)
	}
	return false, true, nil
}
