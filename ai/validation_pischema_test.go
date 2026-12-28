package ai

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Reference: pi v1.5.0 f9a26365 packages/ai/src/utils/validation.ts and
// packages/schema/src/explain.ts. Validation failures list pi-schema's
// messages, not TypeBox's.
func TestValidateToolArgumentsUsesPiSchemaErrorMessages(t *testing.T) {
	tool := Tool{Name: "echo", Parameters: json.RawMessage(`{"type":"object","properties":{"value":{"type":"number"}},"required":["value"]}`)}
	_, err := ValidateToolArguments(tool, ToolCall{Name: "echo", Arguments: json.RawMessage(`{"value":"many"}`)})
	if err == nil {
		t.Fatal("expected validation error")
	}
	want := "Validation failed for tool \"echo\":\n  - value: expected number, got string\n\nReceived arguments:\n{\n  \"value\": \"many\"\n}"
	if err.Error() != want {
		t.Fatalf("error =\n%s\nwant:\n%s", err, want)
	}
}

func mustValidate(t *testing.T, schema, args string) string {
	t.Helper()
	got, err := ValidateToolArguments(Tool{Name: "t", Parameters: json.RawMessage(schema)}, ToolCall{Name: "t", Arguments: json.RawMessage(args)})
	if err != nil {
		t.Fatalf("ValidateToolArguments(%s, %s): %v", schema, args, err)
	}
	return string(got)
}

// Reference: pi v1.5.0 packages/ai/test/validation.test.ts and
// packages/ai/test/validation-probes.test.ts. pi-schema wraps a single value
// into a one-item array and converts enum/const members before checking.
func TestValidateToolArgumentsCoercesPiSchemaValues(t *testing.T) {
	for _, tc := range []struct{ schema, args, want string }{
		{`{"type":"object","properties":{"value":{"type":"array","items":{"type":"number"}}}}`, `{"value":"7"}`, `{"value":[7]}`},
		{`{"type":"object","properties":{"value":{"type":"integer"}}}`, `{"value":"42.1"}`, `{"value":42}`},
		{`{"type":"object","properties":{"value":{"const":1}}}`, `{"value":"1"}`, `{"value":1}`},
		{`{"type":"object","properties":{"value":{"enum":[1,"x"]}}}`, `{"value":"1"}`, `{"value":1}`},
		{`{"type":"object","properties":{"value":{"type":["boolean","number"]}}}`, `{"value":"1"}`, `{"value":1}`},
		// A schema with properties but no declared type is still an object to
		// coerce (the len(types)==0 branch of coerce.ts).
		{`{"properties":{"value":{"type":"integer"}}}`, `{"value":"7"}`, `{"value":7}`},
		// Union members go through convertMembers, which also treats declared
		// properties as an object.
		{`{"anyOf":[{"type":"object","properties":{"value":{"type":"integer"}}}]}`, `{"value":"7"}`, `{"value":7}`},
		// A union that also declares properties coerces its members as an object.
		{`{"anyOf":[{"type":"object"},{"type":"string"}],"properties":{"value":{"type":"integer"}}}`, `{"value":"7"}`, `{"value":7}`},
	} {
		if got := mustValidate(t, tc.schema, tc.args); got != tc.want {
			t.Errorf("schema=%s args=%s got %s want %s", tc.schema, tc.args, got, tc.want)
		}
	}
}

// TestValidateToolArgumentsNumberConversionDoesNotTrim pins TypeBox's tryNumber
// to the reference on the two fallbacks that read the UNTRIMMED string. Coercer
// reads `+value`, which trims for the numeric grammar, but the "true"/"false"
// and "12n" arms compare `value.toLowerCase()` and `bigIntOfString(value)` on the
// raw input, so a padded spelling stays a string and fails the check. The port
// trimmed once and applied all three arms to the trimmed text, so `" true "`
// became 1 (D631).
func TestValidateToolArgumentsNumberConversionDoesNotTrim(t *testing.T) {
	number := `{"type":"object","properties":{"value":{"type":"number"}}}`
	// The untrimmed spellings convert.
	for _, tc := range []struct{ args, want string }{
		{`{"value":"true"}`, `{"value":1}`},
		{`{"value":"false"}`, `{"value":0}`},
		{`{"value":"12n"}`, `{"value":12}`},
		{`{"value":" 5 "}`, `{"value":5}`},
		{`{"value":" 0x10 "}`, `{"value":16}`},
		{`{"value":""}`, `{"value":0}`},
	} {
		if got := mustValidate(t, number, tc.args); got != tc.want {
			t.Errorf("args=%s got %s want %s", tc.args, got, tc.want)
		}
	}
	// A padded "true", "false" or "12n" is not a number to the reference, so the
	// validation fails rather than rounding a string into one.
	for _, args := range []string{
		`{"value":" true "}`, `{"value":" false "}`, `{"value":" 12n "}`,
	} {
		if _, err := ValidateToolArguments(Tool{Name: "t", Parameters: json.RawMessage(number)}, ToolCall{Name: "t", Arguments: json.RawMessage(args)}); err == nil {
			t.Errorf("args=%s must not convert; the reference leaves it a string", args)
		}
	}
}

// TestValidateToolArgumentsNumberConversionRespectsMaxSafeInteger pins TypeBox's
// tryNumber bigint bound. bigIntOfString reads a "12n" or "12.5" suffix, then
// the result is only converted when it is within Number.MAX_SAFE_INTEGER
// (2^53-1); a larger magnitude has no exact double, so the reference leaves the
// string alone and the check rejects it. The port converted it through int64 and
// produced a rounded number, so "9223372036854775807n" became
// 9223372036854776000 and passed (D631).
func TestValidateToolArgumentsNumberConversionRespectsMaxSafeInteger(t *testing.T) {
	number := `{"type":"object","properties":{"value":{"type":"number"}}}`
	for _, tc := range []struct{ args, want string }{
		{`{"value":"9007199254740991n"}`, `{"value":9007199254740991}`},
		{`{"value":"-9007199254740991n"}`, `{"value":-9007199254740991}`},
		{`{"value":"9007199254740991"}`, `{"value":9007199254740991}`},
	} {
		if got := mustValidate(t, number, tc.args); got != tc.want {
			t.Errorf("args=%s got %s want %s", tc.args, got, tc.want)
		}
	}
	// One past the safe range, either sign, and a full int64 stay strings.
	// "12.5n" is not reached at all: tryNumber calls bigIntOfString on the raw
	// string, which matches a "Nn" or plain digit form, never a fraction, so the
	// fraction rule only applies on the tryBigInt path.
	for _, args := range []string{
		`{"value":"9007199254740992n"}`,
		`{"value":"-9007199254740992n"}`,
		`{"value":"9223372036854775807n"}`,
		`{"value":"12.5n"}`,
	} {
		if _, err := ValidateToolArguments(Tool{Name: "t", Parameters: json.RawMessage(number)}, ToolCall{Name: "t", Arguments: json.RawMessage(args)}); err == nil {
			t.Errorf("args=%s is past Number.MAX_SAFE_INTEGER and must not convert", args)
		}
	}
}

// TestValidateToolArgumentsBigIntHasOneZero pins TypeBox's bigIntOfString through
// bigIntDigitsOfString. The reference builds a real BigInt, which has a single
// zero, so "-0n" and "-0" both become 0n. The port kept the sign in its digit
// string and emitted "-0n" for a schema that declares a bigint (D631).
func TestValidateToolArgumentsBigIntHasOneZero(t *testing.T) {
	bigint := `{"type":"object","properties":{"value":{"type":"bigint"}}}`
	for _, args := range []string{`{"value":"-0n"}`, `{"value":"-0"}`, `{"value":"0n"}`, `{"value":"0"}`} {
		if got := mustValidate(t, bigint, args); got != `{"value":"0n"}` {
			t.Errorf("args=%s got %s want {\"value\":\"0n\"}", args, got)
		}
	}
}

// TestValidateToolArgumentsNumberConvertsUndefined pins the arm TypeBox's
// tryNumber writes as `value === null || value === undefined`. An allOf hands
// each member the previous member's output, so a leading `{"type":"undefined"}`
// converts the input to undefined and the following number member must turn it
// into 0. The port's tryPiNumber had a null arm but no undefined arm, so the
// value stayed undefined and the check reported "expected undefined" where the
// reference reports "expected number, got integer" from the coerced 0 (D631).
func TestValidateToolArgumentsNumberConvertsUndefined(t *testing.T) {
	// The reference converts, then rejects on its own first allOf member, so the
	// message names undefined and the value it saw is the coerced 0.
	schema := `{"type":"object","properties":{"value":{"allOf":[{"type":"undefined"},{"type":"number"}]}}}`
	for _, args := range []string{`{"value":"undefined"}`, `{"value":"null"}`, `{"value":""}`} {
		tool := Tool{Name: "t", Parameters: json.RawMessage(schema)}
		_, err := ValidateToolArguments(tool, ToolCall{Name: "t", Arguments: json.RawMessage(args)})
		if err == nil {
			t.Fatalf("args=%s must fail the undefined member", args)
		}
		if !strings.Contains(err.Error(), "expected undefined, got integer") {
			t.Errorf("args=%s error = %v; the coerced value is 0, an integer", args, err)
		}
	}
	// Reached directly, the undefined arm is 0 for a number schema and 0n for a
	// bigint schema, exactly as TypeBox's single null-or-undefined arm reads.
	if converted, ok := tryPiNumber(&schemaValue{IsUndefined: true}); !ok || converted.Number != 0 {
		t.Errorf("tryPiNumber(undefined) = %+v, %v", converted, ok)
	}
	if converted, ok := tryPiBigInt(&schemaValue{IsUndefined: true}); !ok || converted.BigInt != "0" {
		t.Errorf("tryPiBigInt(undefined) = %+v, %v", converted, ok)
	}
}

// TypeBox's tryBoolean and tryNull both read `value === null || value ===
// undefined`, so an allOf that turns the value undefined must reach the next
// member's boolean false or null, which the first member then reports.
func TestValidateToolArgumentsBooleanAndNullConvertUndefined(t *testing.T) {
	if converted, ok := tryPiBoolean(&schemaValue{IsUndefined: true}); !ok || converted.Bool {
		t.Errorf("tryPiBoolean(undefined) = %+v, %v, want false", converted, ok)
	}
	if converted, ok := tryPiNull(&schemaValue{IsUndefined: true}); !ok || !converted.Null {
		t.Errorf("tryPiNull(undefined) = %+v, %v, want null", converted, ok)
	}
	for _, tc := range []struct{ second, wantError string }{
		{"boolean", "expected undefined, got boolean"},
		{"null", "expected undefined, got null"},
	} {
		schema := `{"type":"object","properties":{"value":{"allOf":[{"type":"undefined"},{"type":"` + tc.second + `"}]}}}`
		tool := Tool{Name: "t", Parameters: json.RawMessage(schema)}
		_, err := ValidateToolArguments(tool, ToolCall{Name: "t", Arguments: json.RawMessage(`{"value":"undefined"}`)})
		if err == nil || !strings.Contains(err.Error(), tc.wantError) {
			t.Errorf("%s: err = %v, want %q", tc.second, err, tc.wantError)
		}
	}
}

// pi v1.5.2 coerce.ts convertNode dispatches a schema without a type to
// convertObject only when properties or patternProperties is declared;
// additionalProperties alone does not trigger pass-2 conversion.
func TestValidateToolArgumentsAdditionalPropertiesAloneDoesNotConvert(t *testing.T) {
	schema := `{"type":"object","properties":{"value":{"additionalProperties":{"type":"number"}}}}`
	got := validationOutcome(t, schema, `{"value":{"x":"1"}}`)
	if got != "REJECT\n  - value.x: expected number, got string" {
		t.Fatalf("got %s, want the unconverted string rejected", got)
	}
}

// Reference: pi v1.5.0 packages/schema/src/coerce.ts dropOptionalNulls. The
// optional-null pass crosses patternProperties and additionalProperties, not
// only declared properties.
func TestValidateToolArgumentsDropsOptionalNullsNested(t *testing.T) {
	item := `{"type":"object","properties":{"n":{"type":"integer","minimum":1}}}`
	for _, schema := range []string{
		`{"type":"object","properties":{"entry":` + item + `}}`,
		`{"type":"object","additionalProperties":` + item + `}`,
		`{"type":"object","patternProperties":{"^entry$":` + item + `},"additionalProperties":false}`,
	} {
		if got := mustValidate(t, schema, `{"entry":{"n":null}}`); got != `{"entry":{}}` {
			t.Errorf("schema=%s got %s", schema, got)
		}
	}
}

// Reference: pi v1.5.0 packages/schema/src/coerce.ts and
// packages/ai/test/validation.test.ts. Local $refs participate in null
// dropping and coercion; a dangling ref rejects only values at its place.
func TestValidateToolArgumentsResolvesLocalRefs(t *testing.T) {
	nullable := `{"type":"object","properties":{"value":{"$ref":"#/$defs/value"}},"$defs":{"value":{"anyOf":[{"type":"number"},{"type":"null"}]}}}`
	if got := mustValidate(t, nullable, `{"value":null}`); got != `{"value":null}` {
		t.Errorf("nullable ref got %s", got)
	}
	required := `{"type":"object","properties":{"value":{"$ref":"#/$defs/value"}},"required":["value"],"$defs":{"value":{"type":"string"}}}`
	if got := mustValidate(t, required, `{"value":null}`); got != `{"value":"null"}` {
		t.Errorf("required ref got %s", got)
	}
	dangling := `{"type":"object","properties":{"t":{"$ref":"#/definitions/Missing"}}}`
	_, err := ValidateToolArguments(Tool{Name: "t", Parameters: json.RawMessage(dangling)}, ToolCall{Name: "t", Arguments: json.RawMessage(`{"t":1}`)})
	if err == nil || !strings.Contains(err.Error(), "  - t: unresolved reference #/definitions/Missing") {
		t.Fatalf("dangling ref error = %v", err)
	}
	if got := mustValidate(t, dangling, `{}`); got != `{}` {
		t.Errorf("dangling ref absent got %s", got)
	}
}

// Reference: pi v1.11.0 968e93846 packages/schema/src/resolver.ts pointer().
// A JSON Pointer into an array resolves owned properties with JavaScript key
// lookup: canonical indices only, plus the array's own length property. Go's
// strconv.Atoi accepted "01", "+1" and "-0" as indices, and it rejected the
// length property that the reference resolves to a number (a schema error).
func TestValidateToolArgumentsPointerArrayUsesOwnProperties(t *testing.T) {
	listSchema := func(ref string) string {
		return `{"type":"object","properties":{"v":{"$ref":"` + ref + `"}},"$defs":{"list":{"type":"array","prefixItems":[{"type":"number"},{"type":"number"}]}}}`
	}
	for _, index := range []string{"01", "+1", "-0"} {
		ref := "#/$defs/list/prefixItems/" + index
		tool := Tool{Name: "t", Parameters: json.RawMessage(listSchema(ref))}
		_, err := ValidateToolArguments(tool, ToolCall{Name: "t", Arguments: json.RawMessage(`{"v":5}`)})
		want := "  - v: unresolved reference " + ref
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("index %q: err = %v, want %q", index, err, want)
		}
	}
	for _, index := range []string{"0", "1"} {
		ref := "#/$defs/list/prefixItems/" + index
		tool := Tool{Name: "t", Parameters: json.RawMessage(listSchema(ref))}
		if got := mustValidate(t, string(tool.Parameters), `{"v":5}`); got != `{"v":5}` {
			t.Errorf("index %q: got %s", index, got)
		}
	}
	lengthRef := "#/$defs/list/prefixItems/length"
	tool := Tool{Name: "t", Parameters: json.RawMessage(listSchema(lengthRef))}
	_, err := ValidateToolArguments(tool, ToolCall{Name: "t", Arguments: json.RawMessage(`{"v":5}`)})
	if err == nil || !strings.Contains(err.Error(), "A schema must be an object or a boolean, got 2") {
		t.Fatalf("length pointer err = %v, want the reference schema error", err)
	}
}

func validationOutcome(t *testing.T, schema, args string) string {
	t.Helper()
	got, err := ValidateToolArguments(Tool{Name: "t", Parameters: json.RawMessage(schema)}, ToolCall{Name: "t", Arguments: json.RawMessage(args)})
	if err != nil {
		parts := strings.Split(err.Error(), "\n")
		if len(parts) > 1 {
			return "REJECT\n" + parts[1]
		}
		return "REJECT"
	}
	return "ok " + string(got)
}

// Reference: pi v1.5.0 packages/ai/test/validation-probes.test.ts. These are
// plain-JSON (MCP-shaped) probes; TypeBox-only constructs are omitted.
func TestValidateToolArgumentsMatchesPiSchemaProbes(t *testing.T) {
	type probe struct{ schema, args, want string }
	probes := []probe{
		{`{"type":"object","properties":{"kind":{"type":"string"},"n":{"type":"number"}},"if":{"properties":{"kind":{"const":"a"}}},"then":{"required":["n"]}}`, `{"kind":"a"}`, "REJECT\n  - n: missing"},
		{`{"type":"object","properties":{"kind":{"type":"string"},"n":{"type":"number"}},"if":{"properties":{"kind":{"const":"a"}}},"then":{"required":["n"]}}`, `{"kind":"b"}`, `ok {"kind":"b"}`},
		{`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"dependentRequired":{"a":["b"]}}`, `{"a":"x"}`, "REJECT\n  - b: required when a is present"},
		{`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"dependencies":{"a":["b"]}}`, `{"a":"x"}`, "REJECT\n  - b: required when a is present"},
		{`{"type":"object","propertyNames":{"pattern":"^[a-z]+$"}}`, `{"abc":1}`, `ok {"abc":1}`},
		{`{"type":"object","propertyNames":{"pattern":"^[a-z]+$"}}`, `{"ABC":1}`, "REJECT\n  - ABC: invalid property name"},
		{`{"type":"object","properties":{"l":{"type":"array","contains":{"type":"number"}}}}`, `{"l":["a"]}`, "REJECT\n  - l: expected at least 1 matching item"},
		{`{"type":"object","properties":{"l":{"type":"array","contains":{"type":"number"}}}}`, `{"l":["a",1]}`, `ok {"l":["a",1]}`},
		{`{"type":"object","properties":{"s":{"not":{"type":"null"}}}}`, `{"s":"x"}`, `ok {"s":"x"}`},
		{`{"type":"object","properties":{"s":{"not":{"type":"null"}}}}`, `{"s":null}`, `ok {}`},
		{`{"type":"object","properties":{"m":{"type":"object","minProperties":1}}}`, `{"m":{}}`, "REJECT\n  - m: expected at least 1 properties"},
		{`{"type":"object","properties":{"a":{"type":"string"}},"unevaluatedProperties":false}`, `{"a":"x"}`, `ok {"a":"x"}`},
		{`{"type":"object","properties":{"a":{"type":"string"}},"unevaluatedProperties":false}`, `{"a":"x","b":1}`, "REJECT\n  - b: unknown field"},
		{`{"allOf":[{"type":"object","properties":{"a":{"type":"string"}},"additionalProperties":false},{"type":"object","properties":{"b":{"type":"string"}}}]}`, `{"a":"x"}`, `ok {"a":"x"}`},
		{`{"allOf":[{"type":"object","properties":{"a":{"type":"string"}},"additionalProperties":false},{"type":"object","properties":{"b":{"type":"string"}}}]}`, `{"a":"x","b":"y"}`, "REJECT\n  - b: unknown field"},
		{`{"type":"object","properties":{"c":{"const":{"x":1,"y":2}}}}`, `{"c":{"y":2,"x":1}}`, `ok {"c":{"y":2,"x":1}}`},
		{`{"type":"object","properties":{"v":{"type":["string","number"]}}}`, `{"v":true}`, `ok {"v":"true"}`},
		{`{"type":"object","properties":{"v":{"type":["string","number"]}}}`, `{"v":null}`, `ok {}`},
		{`{"type":"object","properties":{"v":{"type":["string","null"]}},"required":["v"]}`, `{"v":null}`, `ok {"v":null}`},
		{`{"type":"object","properties":{"v":{"type":["string","null"]}},"required":["v"]}`, `{"v":5}`, `ok {"v":"5"}`},
		{`{"type":"object","properties":{"n":{"type":"number","exclusiveMinimum":0}}}`, `{"n":0}`, "REJECT\n  - n: expected > 0"},
		{`{"type":"object","properties":{"n":{"type":"number","exclusiveMinimum":0}}}`, `{"n":"0"}`, "REJECT\n  - n: expected > 0"},
		{`{"type":"object","properties":{"l":{"type":"array","maxItems":1}}}`, `{"l":[1,2]}`, "REJECT\n  - l: expected at most 1 items"},
		{`{"type":"object","properties":{"l":{"type":"array","maxItems":1}}}`, `{"l":"x"}`, `ok {"l":["x"]}`},
		{`{"type":"object","properties":{"p":{"oneOf":[{"type":"object","properties":{"kind":{"type":"string","enum":["a"]},"x":{"type":"number"}},"required":["kind"]},{"type":"object","properties":{"kind":{"type":"string","enum":["b"]}},"required":["kind"]}],"discriminator":{"propertyName":"kind"}}}}`, `{"p":{"kind":"a","x":"1"}}`, `ok {"p":{"kind":"a","x":1}}`},
		{`{"type":"object","properties":{"p":{"oneOf":[{"type":"object","properties":{"kind":{"type":"string","enum":["a"]},"x":{"type":"number"}},"required":["kind"]},{"type":"object","properties":{"kind":{"type":"string","enum":["b"]}},"required":["kind"]}],"discriminator":{"propertyName":"kind"}}}}`, `{"p":{"kind":"b"}}`, `ok {"p":{"kind":"b"}}`},
		{`{"$defs":{"Root":{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]}},"$ref":"#/$defs/Root"}`, `{"a":"x"}`, `ok {"a":"x"}`},
		{`{"$defs":{"Root":{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]}},"$ref":"#/$defs/Root"}`, `{"a":1}`, `ok {"a":"1"}`},
		{`{"$defs":{"Root":{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]}},"$ref":"#/$defs/Root"}`, `{}`, "REJECT\n  - a: missing"},
		{`{"type":"object","properties":{"a":{"$ref":"#/$defs/a%20b"}},"$defs":{"a b":{"type":"string"}}}`, `{"a":1}`, `ok {"a":"1"}`},
		{`{"type":"object","properties":{"a":{"$ref":"#/$defs/a~1b"}},"$defs":{"a/b":{"type":"string"}}}`, `{"a":"x"}`, `ok {"a":"x"}`},
		{`{"type":"object","properties":{"a":{"$ref":"item.json"}},"$defs":{"item":{"$id":"item.json","type":"string"}}}`, `{"a":2}`, `ok {"a":"2"}`},
		{`{"type":"object","properties":{"v":{"anyOf":[{"type":"string"},{"type":"null"}],"default":null}}}`, `{"v":null}`, `ok {"v":null}`},
		{`{"type":"object","properties":{"d":{"type":"string","format":"date-time"}}}`, `{"d":"2024-01-01t00:00:00z"}`, `ok {"d":"2024-01-01t00:00:00z"}`},
		{`{"type":"object","properties":{"d":{"type":"string","format":"date-time"}}}`, `{"d":"2024-01-01 00:00:00Z"}`, "REJECT\n  - d: expected format date-time"},
		{`{"type":"object","properties":{"u":{"type":"string","format":"url"}}}`, `{"u":"not a url"}`, "REJECT\n  - u: expected format url"},
		{`{"type":"object","properties":{"n":{"type":"number"}}}`, `{"n":" 12 "}`, `ok {"n":12}`},
		{`{"type":"object","properties":{"n":{"type":"number"}}}`, `{"n":"0x10"}`, `ok {"n":16}`},
		{`{"type":"object","properties":{"n":{"type":"number"}}}`, `{"n":""}`, `ok {"n":0}`},
		{`{"type":"object","properties":{"p":{"type":"array","items":[{"type":"number"},{"type":"string"}],"additionalItems":false}}}`, `{"p":[1,"a"]}`, `ok {"p":[1,"a"]}`},
		{`{"type":"object","properties":{"p":{"type":"array","items":[{"type":"number"},{"type":"string"}],"additionalItems":false}}}`, `{"p":[1,"a",3]}`, "REJECT\n  - p.2: no value is allowed here"},
		{`{"type":"object","properties":{"p":{"type":"array","items":[{"type":"number"},{"type":"string"}],"additionalItems":false}}}`, `{"p":["1",2]}`, `ok {"p":[1,"2"]}`},

		{`{"type":"object","properties":{"v":{"oneOf":[{"type":"string"},{"type":"string","maxLength":5}]}}}`, `{"v":"abc"}`, "REJECT\n  - v: matches more than one alternative"},
		{`{"type":"object","properties":{"v":{"oneOf":[{"type":"string"},{"type":"string","maxLength":5}]}}}`, `{"v":"abcdefgh"}`, `ok {"v":"abcdefgh"}`},
		{`{"type":"object","properties":{"v":{"oneOf":[{"type":"number"},{"type":"integer"}]}}}`, `{"v":2}`, "REJECT\n  - v: matches more than one alternative"},
		{`{"type":"object","properties":{"v":{"oneOf":[{"type":"number"},{"type":"integer"}]}}}`, `{"v":2.5}`, `ok {"v":2.5}`},
		{`{"type":"object","properties":{"v":{"oneOf":[{"type":"object","properties":{"a":{"type":"string"}}},{"type":"object","properties":{"b":{"type":"string"}}}]}}}`, `{"v":{"a":"x"}}`, "REJECT\n  - v: matches more than one alternative"},
		{`{"type":"object","properties":{"v":{"oneOf":[{"type":"object","properties":{"a":{"type":"string"}}},{"type":"object","properties":{"b":{"type":"string"}}}]}}}`, `{"v":{}}`, "REJECT\n  - v: matches more than one alternative"},
		{`{"type":"object","properties":{"s":{"type":"string","nullable":true}},"required":["s"]}`, `{"s":null}`, `ok {"s":"null"}`},
		{`{"type":"object","properties":{"t":{"$ref":"#/definitions/T"}},"required":["t"],"definitions":{"T":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}`, `{"t":{"path":42}}`, `ok {"t":{"path":"42"}}`},
		{`{"type":"object","properties":{"s":{"$ref":"#/definitions/S","maxLength":1}},"definitions":{"S":{"type":"string"}}}`, `{"s":"abc"}`, "REJECT\n  - s: expected at most 1 characters"},
		{`{"type":"object","properties":{"n":{"type":"number","minimum":0,"exclusiveMinimum":true}}}`, `{"n":0}`, `ok {"n":0}`},
		{`{"type":"object","properties":{"a":{"type":"string"}},"id":"http://x/y"}`, `{"a":"x"}`, `ok {"a":"x"}`},
		{`{"type":"object","properties":{"s":{"type":"string","pattern":"(?<!x)y"}}}`, `{"s":"y"}`, `ok {"s":"y"}`},
		{`{"type":"object","properties":{"n":{"type":"integer"}}}`, `{"n":1.5}`, `ok {"n":1}`},
		{`{"type":"object","properties":{"n":{"type":"integer"}}}`, `{"n":3.7}`, `ok {"n":3}`},
		{`{"type":"object","properties":{"n":{"type":"integer"}}}`, `{"n":"3.7"}`, `ok {"n":3}`},
		{`{"type":"object","properties":{"a":true,"b":false}}`, `{"b":1}`, "REJECT\n  - b: no value is allowed here"},
		{`{"type":"object","properties":{"a":true,"b":false}}`, `{"a":1}`, `ok {"a":1}`},
		{`{"type":"object","properties":{"e":{"type":"string","enum":["v0","v1","v2","v3","v4","v5","v6","v7","v8","v9","v10","v11","v12","v13","v14","v15","v16","v17","v18","v19","v20"]}}}`, `{"e":"v21"}`, "REJECT\n  - e: expected one of [\"v0\",\"v1\",\"v2\",\"v3\",\"v4\",\"v5\",\"v6\",\"v7\",\"v8\",\"v9\",\"v10\",\"v11\",\"v12\",\"v13\",\"v14\",\"v15\",\"v16\",\"v17\",\"v18\",\"v19\", ... and 1 more]"},
		{`{"type":"object","properties":{"l":{"type":"array","contains":{"type":"number"},"minContains":2}}}`, `{"l":["a",1]}`, "REJECT\n  - l: expected at least 2 matching items"},
		{`{"type":"object","properties":{"l":{"type":"array","contains":{"type":"number"},"maxContains":1}}}`, `{"l":[1,2]}`, "REJECT\n  - l: expected between 1 and 1 matching items"},
		// A maxContains at int64 max is a float64 that rounds to 2^63, and a direct
		// int conversion of that overflowed to MinInt64, so the message named a
		// negative bound. It saturates to unbounded, which accepts the same arrays
		// because the cap can never be reached.
		{`{"type":"object","properties":{"l":{"type":"array","contains":{"type":"number"},"minContains":1,"maxContains":9223372036854775807}}}`, `{"l":[]}`, "REJECT\n  - l: expected at least 1 matching item"},
		{`{"type":"object","properties":{"l":{"type":"array","uniqueItems":true}}}`, `{"l":[{"x":1,"y":2},{"y":2,"x":1}]}`, "REJECT\n  - l: expected unique items"},
		{`{"type":"object","properties":{"s":{"type":"string","minLength":2}}}`, `{"s":"😀"}`, "REJECT\n  - s: expected at least 2 characters"},
		{`{"type":"object","properties":{"s":{"type":"string","maxLength":1}}}`, `{"s":"😀"}`, `ok {"s":"😀"}`},
		{`{"type":"object","properties":{"n":{"type":"number","multipleOf":0.01}}}`, `{"n":0.07}`, `ok {"n":0.07}`},
		{`{"type":"object","properties":{"n":{"type":"number","multipleOf":0.01}}}`, `{"n":1.1}`, `ok {"n":1.1}`},
		// D747: isMultiple (packages/schema/src/checks.ts:320-322) tests
		// Number.isInteger(q) BEFORE the finiteness fallback. Number.isInteger
		// is false for Infinity, but Go's math.Trunc(+Inf) == +Inf, so the port's
		// first branch accepted an overflowing quotient as an integer multiple.
		{`{"type":"object","properties":{"n":{"type":"number","multipleOf":1e-308}}}`, `{"n":1e308}`, "REJECT\n  - n: expected a multiple of 1e-308"},
		// D749: tryUndefined (packages/schema/src/coerce.ts:486-497) compares
		// `value.toLowerCase()` against "undefined"/"null". Go's strings.ToLower
		// folds U+0130 onto "i", but JavaScript's toLowerCase expands it to "i"
		// plus U+0307, so "undefİned" is not "undefined" upstream.
		{`{"type":"object","properties":{"u":{"type":"undefined"}},"required":["u"]}`, `{"u":"undefİned"}`, "REJECT\n  - u: expected undefined, got string"},
		{`{"type":"object","properties":{"s":{"type":"string","format":"email"}}}`, `{"s":"not-an-email"}`, "REJECT\n  - s: expected format email"},
		{`{"type":"object","properties":{"s":{"type":"string","format":"uri"}}}`, `{"s":"https://x.y/z"}`, `ok {"s":"https://x.y/z"}`},
		{`{"type":"object","properties":{"h":{"type":"string","format":"hostname"}}}`, `{"h":"under_score.example"}`, "REJECT\n  - h: expected format hostname"},
		{`{"type":"object","properties":{"r":{"type":"string","format":"regex"}}}`, `{"r":"["}`, "REJECT\n  - r: expected format regex"},
		{`{"type":"object","properties":{"i":{"type":"string","format":"uuid"}}}`, `{"i":"not"}`, "REJECT\n  - i: expected format uuid"},
		{`{"type":"object","properties":{"ip":{"type":"string","format":"ipv4"}}}`, `{"ip":"999.1.1.1"}`, "REJECT\n  - ip: expected format ipv4"},
	}
	for _, tc := range probes {
		got := validationOutcome(t, tc.schema, tc.args)
		if got != tc.want {
			t.Errorf("schema=%s args=%s\n got %s\nwant %s", tc.schema, tc.args, got, tc.want)
		}
	}
}

// Reference: pi v1.5.0 packages/schema/src/shared.ts and compiler.ts. A
// pattern that is invalid in both ECMAScript modes fails schema compilation;
// boolean root schemas compile to true/false.
func TestValidateToolArgumentsCompilesPiSchema(t *testing.T) {
	invalid := Tool{Name: "t", Parameters: json.RawMessage(`{"type":"object","properties":{"s":{"type":"string","pattern":"["}}}`)}
	_, err := ValidateToolArguments(invalid, ToolCall{Name: "t", Arguments: json.RawMessage(`{"s":"y"}`)})
	if err == nil || !strings.Contains(err.Error(), "Invalid regular expression") {
		t.Fatalf("invalid pattern error = %v", err)
	}
	if _, err := ValidateToolArguments(Tool{Name: "t", Parameters: json.RawMessage(`true`)}, ToolCall{Name: "t", Arguments: json.RawMessage(`1`)}); err != nil {
		t.Fatalf("true schema rejected: %v", err)
	}
	if _, err := ValidateToolArguments(Tool{Name: "t", Parameters: json.RawMessage(`false`)}, ToolCall{Name: "t", Arguments: json.RawMessage(`1`)}); err == nil {
		t.Fatal("false schema accepted")
	}
	malformed := Tool{Name: "t", Parameters: json.RawMessage(`{"properties":{"a":1}}`)}
	if _, err := ValidateToolArguments(malformed, ToolCall{Name: "t", Arguments: json.RawMessage(`{"a":1}`)}); err == nil {
		t.Fatal("malformed subschema accepted")
	}
}

// Reference: pi v1.5.0 packages/ai/test/validation-probes.test.ts recursion
// cases. Local recursive references validate without expanding the schema.
func TestValidateToolArgumentsRecursiveRefs(t *testing.T) {
	tree := `{"type":"object","properties":{"t":{"$ref":"#/$defs/Tree"}},"$defs":{"Tree":{"anyOf":[{"type":"string"},{"type":"array","items":{"$ref":"#/$defs/Tree"}}]}}}`
	jsonSchema := `{"type":"object","properties":{"data":{"$ref":"#/$defs/Json"}},"required":["data"],"$defs":{"Json":{"anyOf":[{"type":"string"},{"type":"number"},{"type":"boolean"},{"type":"array","items":{"$ref":"#/$defs/Json"}},{"type":"object","additionalProperties":{"$ref":"#/$defs/Json"}}]}}}`
	filter := `{"type":"object","properties":{"where":{"$ref":"#/$defs/F"}},"$defs":{"F":{"oneOf":[{"type":"object","properties":{"field":{"type":"string"},"eq":{"type":"string"}},"required":["field","eq"],"additionalProperties":false},{"type":"object","properties":{"and":{"type":"array","items":{"$ref":"#/$defs/F"}}},"required":["and"],"additionalProperties":false}]}}}`
	for _, tc := range []struct{ schema, args, want string }{
		{tree, `{"t":["a",["b"]]}`, `ok {"t":["a",["b"]]}`},
		{tree, `{"t":5}`, `ok {"t":"5"}`},
		{tree, `{"t":[5]}`, `ok {"t":["5"]}`},
		{jsonSchema, `{"data":{"a":[1,"x",{"b":true}]}}`, `ok {"data":{"a":[1,"x",{"b":true}]}}`},
		{jsonSchema, `{"data":null}`, `ok {"data":"null"}`},
		{jsonSchema, `{"data":{"a":[1,null]}}`, `ok {"data":{"a":[1,"null"]}}`},
		{filter, `{"where":{"and":[{"field":"a","eq":"b"}]}}`, `ok {"where":{"and":[{"field":"a","eq":"b"}]}}`},
		{filter, `{"where":{"and":[{"field":"a","eq":1,"x":2}]}}`, "REJECT\n  - where.and.0.eq: expected string, got integer"},
		{filter, `{"where":{"and":[{"and":[{"and":[{"and":[{"and":[{"field":1}]}]}]}]}]}}`, "REJECT\n  - where.and.0.and.0.and.0.and.0.and.0.eq: missing"},
	} {
		if got := validationOutcome(t, tc.schema, tc.args); got != tc.want {
			t.Errorf("args=%s\n got %s\nwant %s", tc.args, got, tc.want)
		}
	}
}

// Reference: pi v1.5.0 packages/schema/src/formats. Tool schemas get every
// standard format check, not only email/uri/date-time.
func TestValidateToolArgumentsChecksStandardFormats(t *testing.T) {
	for _, tc := range []struct {
		format, value string
		valid         bool
	}{
		{"duration", "P3Y6M4DT12H30M5S", true},
		{"duration", "P", false},
		{"idn-email", "café@example.com", true},
		{"idn-email", "not-an-email", false},
		{"idn-hostname", "münich.example", true},
		{"idn-hostname", "bad_host", false},
		{"iri", "https://例子.测试/路径", true},
		{"iri", "not a url", false},
		{"iri-reference", "/路径", true},
		{"iri-reference", "not a url", false},
		{"relative-json-pointer", "1/foo", true},
		{"relative-json-pointer", "01/foo", false},
		{"uri-template", "http://example.com/{id}", true},
		{"uri-template", "http://example.com/{id", false},
		{"uri-reference", "a/b", true},
		{"uri-reference", "/a b", false},
		{"time", "23:59:59Z", true},
		{"time", "23:59:59", false},
		{"time", "24:00:00Z", false},
		{"date", "2024-02-29", true},
		{"date", "2023-02-29", false},
	} {
		schema := `{"type":"object","properties":{"v":{"type":"string","format":"` + tc.format + `"}}}`
		args := `{"v":` + string(mustMarshalJSONString(tc.value)) + `}`
		outcome := validationOutcome(t, schema, args)
		if tc.valid && !strings.HasPrefix(outcome, "ok ") {
			t.Errorf("%s %q: %s", tc.format, tc.value, outcome)
		}
		if !tc.valid && !strings.Contains(outcome, "expected format "+tc.format) {
			t.Errorf("%s %q: %s", tc.format, tc.value, outcome)
		}
	}
}

func mustMarshalJSONString(value string) []byte {
	encoded, _ := MarshalJSON(value)
	return encoded
}

// Reference: pi v1.5.0 packages/schema/src/annotations.ts. Prefix, items,
// contains and composed-schema evaluations mark array items and object
// properties as evaluated for unevaluatedItems/unevaluatedProperties.
func TestValidateToolArgumentsUnevaluatedAnnotations(t *testing.T) {
	for _, tc := range []struct{ schema, args, want string }{
		{`{"type":"object","properties":{"l":{"type":"array","prefixItems":[{"type":"number"}],"unevaluatedItems":false}}}`, `{"l":[1,2]}`, "REJECT\n  - l.1: unexpected item"},
		{`{"type":"object","properties":{"l":{"type":"array","prefixItems":[{"type":"number"}],"contains":{"type":"string"},"unevaluatedItems":false}}}`, `{"l":[1,"x"]}`, `ok {"l":[1,"x"]}`},
		{`{"type":"object","properties":{"l":{"type":"array","prefixItems":[{"type":"number"}],"contains":{"type":"string"},"unevaluatedItems":false}}}`, `{"l":[1,"x",2]}`, "REJECT\n  - l.2: unexpected item"},
		{`{"type":"object","properties":{"l":{"type":"array","allOf":[{"prefixItems":[{"type":"number"}]},{"prefixItems":[true,{"type":"string"}]}],"unevaluatedItems":false}}}`, `{"l":[1,"x"]}`, `ok {"l":[1,"x"]}`},
		{`{"type":"object","properties":{"l":{"type":"array","allOf":[{"prefixItems":[{"type":"number"}]},{"prefixItems":[true,{"type":"string"}]}],"unevaluatedItems":false}}}`, `{"l":[1,"x",3]}`, "REJECT\n  - l.2: unexpected item"},
		{`{"allOf":[{"type":"object","properties":{"a":{"type":"string"}}},{"type":"object","properties":{"b":{"type":"string"}}}],"unevaluatedProperties":false}`, `{"a":"x","b":"y"}`, `ok {"a":"x","b":"y"}`},
		{`{"anyOf":[{"type":"object","properties":{"a":{"type":"string"}}},{"type":"object","properties":{"b":{"type":"string"}}}],"unevaluatedProperties":false}`, `{"a":"x","b":"y"}`, `ok {"a":"x","b":"y"}`},
		{`{"anyOf":[{"type":"object","properties":{"a":{"type":"string"}}},{"type":"object","properties":{"b":{"type":"string"}}}],"unevaluatedProperties":false}`, `{"a":"x","b":"y","c":1}`, "REJECT\n  - c: unknown field"},
		{`{"type":"object","properties":{"l":{"type":"array","contains":{"type":"number"},"unevaluatedItems":{"type":"string"}}}}`, `{"l":[1,"x"]}`, `ok {"l":[1,"x"]}`},
	} {
		if got := validationOutcome(t, tc.schema, tc.args); got != tc.want {
			t.Errorf("schema=%s args=%s\n got %s\nwant %s", tc.schema, tc.args, got, tc.want)
		}
	}
}

// Reference: pi v1.5.0 packages/schema/src/compiler.ts dynamicRef. A
// same-resource $dynamicAnchor or pointer resolves like $ref; a dangling
// dynamic reference rejects only values at its place.
func TestValidateToolArgumentsDynamicRef(t *testing.T) {
	anchored := `{"type":"object","properties":{"x":{"$dynamicRef":"#item"}},"$defs":{"item":{"$dynamicAnchor":"item","type":"string"}}}`
	if got := validationOutcome(t, anchored, `{"x":"x"}`); got != `ok {"x":"x"}` {
		t.Errorf("dynamic anchor: %s", got)
	}
	pointer := `{"type":"object","properties":{"x":{"$dynamicRef":"#/$defs/item"}},"$defs":{"item":{"type":"string"}}}`
	if got := validationOutcome(t, pointer, `{"x":"x"}`); got != `ok {"x":"x"}` {
		t.Errorf("dynamic pointer: %s", got)
	}
	missing := `{"type":"object","properties":{"x":{"$dynamicRef":"#missing"}}}`
	if got := validationOutcome(t, missing, `{"x":1}`); !strings.Contains(got, "does not match") {
		t.Errorf("missing dynamic anchor: %s", got)
	}
}

// D539: the reference recurses through a $ref ring until Node throws
// RangeError: Maximum call stack size exceeded. Pier tracks the (schema, value)
// pairs already on the walk, so a cycle returns instead of recursing, and all
// four shapes terminate with a result. A ring that constrains nothing is
// rejected with the limit message rather than accepted, because the reference
// never answers for it.
func TestPiSchemaRefCycleTerminates(t *testing.T) {
	cases := map[string]struct{ schema, want string }{
		"direct cycle": {`{"$defs":{"a":{"$ref":"#/$defs/b"},"b":{"$ref":"#/$defs/a"}},"$ref":"#/$defs/a"}`, "reject"},
		"self cycle":   {`{"$defs":{"a":{"$ref":"#/$defs/a"}},"$ref":"#/$defs/a"}`, "reject"},
		"object cycle": {`{"$defs":{"a":{"type":"object","properties":{"n":{"$ref":"#/$defs/a"}}}},"$ref":"#/$defs/a"}`, "ok"},
		"array cycle":  {`{"$defs":{"a":{"type":"array","items":{"$ref":"#/$defs/a"}}},"$ref":"#/$defs/a"}`, "reject"},
	}
	for name, tc := range cases {
		done := make(chan error, 1)
		go func() {
			_, err := ValidateToolArguments(
				Tool{Name: "t", Parameters: json.RawMessage(tc.schema)},
				ToolCall{Name: "t", Arguments: json.RawMessage(`{}`)},
			)
			done <- err
		}()
		select {
		case err := <-done:
			got := "ok"
			if err != nil {
				got = "reject"
			}
			if got != tc.want {
				t.Fatalf("%s: outcome %s, want %s (err %v)", name, got, tc.want, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: walking a ref cycle hung", name)
		}
	}
}

// TestValidateToolArgumentsKeepsObjectEntryOrder pins the order pi-schema lists
// object-level errors in (D638). The reference merges `dependentRequired` and
// `dependencies` into one object (`...node.dependentRequired, ...node.dependencies`)
// and walks `Object.entries` of it, so the pins report in the order the schema
// and value declare them, and an integer-like key comes first (JS enumerates
// array-index keys ahead of string keys). The port held these in Go maps, whose
// iteration order is random, so the same call could list b, d, f in any order.
func TestValidateToolArgumentsKeepsObjectEntryOrder(t *testing.T) {
	for _, tc := range []struct{ name, schema, args, want string }{
		{
			"dependentRequired then dependencies",
			`{"type":"object","dependentRequired":{"c":["d"],"a":["b"]},"dependencies":{"e":["f"],"g":{"required":["h"]}}}`,
			`{"a":1,"c":1,"e":1,"g":1}`,
			"d: required when c is present; b: required when a is present; f: required when e is present; h: missing",
		},
		{
			// dependencies spreads second, so its array replaces the one
			// dependentRequired declared for the same key.
			"dependencies overrides dependentRequired",
			`{"type":"object","dependentRequired":{"a":["b"]},"dependencies":{"a":["z"]}}`,
			`{"a":1}`,
			"z: required when a is present",
		},
		{
			"integer-like keys first",
			`{"type":"object","dependentRequired":{"b":["x"],"2":["y"],"a":["z"],"1":["w"]}}`,
			`{"a":1,"b":1,"1":1,"2":1}`,
			"w: required when 1 is present; y: required when 2 is present; x: required when b is present; z: required when a is present",
		},
		{
			"dependentSchemas after the merged map",
			`{"type":"object","dependentRequired":{"a":["b"]},"dependentSchemas":{"c":{"required":["d"]},"a":{"required":["z"]}}}`,
			`{"a":1,"c":1}`,
			"b: required when a is present; d: missing; z: missing",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := Tool{Name: "t", Parameters: json.RawMessage(tc.schema)}
			var lines []string
			for range 40 {
				_, err := ValidateToolArguments(tool, ToolCall{Name: "t", Arguments: json.RawMessage(tc.args)})
				if err == nil {
					t.Fatal("expected a validation error")
				}
				lines = append(lines, zzLines(err.Error()))
			}
			for _, got := range lines {
				if got != tc.want {
					t.Fatalf("got  %s\nwant %s", got, tc.want)
				}
			}
		})
	}
}

// zzLines reduces a validation error to "path: message" joined by "; ".
func zzLines(message string) string {
	if at := strings.Index(message, "\n\nReceived arguments:"); at >= 0 {
		message = message[:at]
	}
	var out []string
	for line := range strings.SplitSeq(message, "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), "- ")
		if line == "" || strings.HasPrefix(line, "Validation failed") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "; ")
}

// D748: format "regex" is IsRegex (packages/schema/src/formats/typebox/regex.ts),
// which is `try { new RegExp(value, "u"); return true } catch { false }`. The port
// compiles with Go's RE2, so the verdict differs in BOTH directions, and the
// divergence is unavoidable without a JavaScript regex engine (a dependency
// AGENTS.md does not allow). This test pins the constructs that make it visible
// so the difference stays deliberate and recorded rather than silently drifting.
//
// The consequence is one-sided for a tool author: a schema constraining a
// pattern argument accepts fewer values than the reference. It never accepts a
// pattern the reference rejects for the lookaround/backreference cases, which are
// the ones real schemas use.
func TestFormatRegexVerdictsDivergeFromJavaScriptAsRecorded(t *testing.T) {
	// Accepted by JavaScript's /u regex but rejected by RE2.
	rejectedByRE2 := []string{
		`(?=a)b`,    // lookahead
		`(?!a)b`,    // negative lookahead
		`(?<=a)b`,   // lookbehind
		`(?<!a)b`,   // negative lookbehind
		`(a)\1`,     // backreference
		`\u{1F600}`, // code-point escape
		`[^]`,       // empty negated class
		`[]`,        // empty class
		`\cA`,       // control escape
	}
	for _, pattern := range rejectedByRE2 {
		if piFormatValid("regex", pattern) {
			t.Fatalf("%q: RE2 now accepts it, so D748 needs revisiting", pattern)
		}
	}
	// Accepted by RE2 but REJECTED by JavaScript's /u regex: these are the
	// dangerous direction, the port being more permissive than the reference.
	acceptedByRE2 := []string{
		`[[:alpha:]]`, // POSIX class, not ECMAScript
		`a{,2}`,       // RE2 allows the omitted lower bound
		`]`,           // a lone bracket is literal in RE2
		`(?i)a`,       // inline flag, not ECMAScript
		`\p{Greek}`,   // script name, needs \p{Script=Greek} in JS
	}
	for _, pattern := range acceptedByRE2 {
		if !piFormatValid("regex", pattern) {
			t.Fatalf("%q: RE2 stopped accepting it, so D748 needs revisiting", pattern)
		}
	}
	// The constructs both engines agree on stay accepted.
	for _, pattern := range []string{`^a+$`, `a|b`, `(?:a)`, `\d+`, `a{2,}`, `(?<n>a)`} {
		if !piFormatValid("regex", pattern) {
			t.Fatalf("%q should be valid in both engines", pattern)
		}
	}
}

// Reference: pi v1.10.0 (23b38e60d) packages/schema/src/coerce.ts tryString,
// tryNumber, tryBoolean and tryNull each take a bigint (and tryString an
// undefined) before their other arms: tryString renders a bigint with
// String(value) and an undefined as "", tryNumber narrows a bigint inside the
// safe-integer range, tryBoolean reads 0n/1n and tryNull reads 0n. An allOf
// converts its members in order, so a bigint (or undefined) an earlier member
// produced reaches the next member's conversion.
func TestPiSchemaConvertsABigintAndUndefinedForTheOtherTypes(t *testing.T) {
	for _, tc := range []struct{ name, schema, args, wantError string }{
		{
			name:      "bigint to string",
			schema:    `{"type":"object","properties":{"a":{"allOf":[{"type":"bigint"},{"type":"string"}]}}}`,
			args:      `{"a":12}`,
			wantError: "expected bigint, got string",
		},
		{
			name:      "bigint to number",
			schema:    `{"type":"object","properties":{"a":{"allOf":[{"type":"bigint"},{"type":"number"}]}}}`,
			args:      `{"a":12}`,
			wantError: "expected bigint, got integer",
		},
		{
			name:      "bigint past the safe-integer bound stays a bigint",
			schema:    `{"type":"object","properties":{"a":{"allOf":[{"type":"bigint"},{"type":"number"}]}}}`,
			args:      `{"a":1e19}`,
			wantError: "expected number, got bigint",
		},
		{
			name:      "undefined to string",
			schema:    `{"type":"object","properties":{"a":{"allOf":[{"type":"undefined"},{"type":"string"}]}}}`,
			args:      `{"a":0}`,
			wantError: "expected undefined, got string",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := Tool{Name: "t", Parameters: json.RawMessage(tc.schema)}
			_, err := ValidateToolArguments(tool, ToolCall{Name: "t", Arguments: json.RawMessage(tc.args)})
			if err == nil {
				t.Fatalf("accepted %s", tc.args)
			}
			if !strings.Contains(err.Error(), "  - a: "+tc.wantError+"\n") {
				t.Fatalf("error =\n%s\nwant the message %q", err, tc.wantError)
			}
		})
	}
	// tryBoolean reads 0n/1n and tryNull reads 0n, so both convert the bigint a
	// previous member produced and the first member then reports the value.
	for _, tc := range []struct{ name, second, wantError string }{
		{"bigint to boolean", "boolean", "expected bigint, got boolean"},
		{"bigint to null", "null", "expected bigint, got null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := `{"type":"object","properties":{"a":{"allOf":[{"type":"bigint"},{"type":"` + tc.second + `"}]}}}`
			tool := Tool{Name: "t", Parameters: json.RawMessage(schema)}
			_, err := ValidateToolArguments(tool, ToolCall{Name: "t", Arguments: json.RawMessage(`{"a":0}`)})
			if err == nil {
				t.Fatal("accepted the value")
			}
			if !strings.Contains(err.Error(), "  - a: "+tc.wantError+"\n") {
				t.Fatalf("error =\n%s\nwant the message %q", err, tc.wantError)
			}
		})
	}
}

// Reference: pi v1.10.0 (23b38e60d) packages/schema/src/explain.ts. The walk
// follows $ref without a visited set, so a schema whose reference graph
// re-enters the same value recurses without end and throws
// RangeError("Maximum call stack size exceeded"). A recursive schema that
// consumes the value on the way down (a tree's child) is fine, and a branch
// that matches before the cyclic one is reached is not visited at all.
func TestPiSchemaCyclicRefReferenceDoesNotOverflowTheWalk(t *testing.T) {
	for _, tc := range []struct{ name, schema, args string }{
		{"allOf through $defs", `{"$defs":{"x":{"allOf":[{"$ref":"#/$defs/x"}]}},"allOf":[{"$ref":"#/$defs/x"}]}`, `1`},
		{"second union branch", `{"anyOf":[{"type":"number"},{"$ref":"#"}]}`, `"x"`},
		{"unevaluatedProperties", `{"$defs":{"x":{"unevaluatedProperties":false,"allOf":[{"$ref":"#/$defs/x"}]}},"allOf":[{"$ref":"#/$defs/x"}]}`, `{"a":1}`},
		{"unevaluatedItems", `{"$defs":{"x":{"unevaluatedItems":false,"allOf":[{"$ref":"#/$defs/x"}]}},"allOf":[{"$ref":"#/$defs/x"}]}`, `[1]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := Tool{Name: "t", Parameters: json.RawMessage(tc.schema)}
			if _, err := ValidateToolArguments(tool, ToolCall{Name: "t", Arguments: json.RawMessage(tc.args)}); err == nil {
				t.Fatalf("accepted %s", tc.args)
			}
		})
	}
	// A recursive schema still validates when the value shrinks on the way down.
	for _, tc := range []struct{ name, schema, args, want string }{
		{"number before the cycle", `{"anyOf":[{"type":"number"},{"$ref":"#"}]}`, `1`, `1`},
		{"tree", `{"$defs":{"node":{"type":"object","properties":{"child":{"$ref":"#/$defs/node"}},"unevaluatedProperties":false}},"$ref":"#/$defs/node"}`, `{"child":{"child":{}}}`, `{"child":{"child":{}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mustValidate(t, tc.schema, tc.args); got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}

// pi v1.10.0 23b38e60d packages/schema/src/formats/typebox/uri_reference.ts:
// the uri-reference format uses the RFC 3986 regex, whose IPv6 literal branch
// accepts hex digits via [\da-f]. The port's \d translation turned that into a
// malformed nested class, rejecting valid IPv6 URI references.
func TestValidateToolArgumentsURIReferenceFormatAcceptsIPv6(t *testing.T) {
	schema := `{"type":"object","properties":{"value":{"type":"string","format":"uri-reference"}}}`
	for _, value := range []string{"http://[2001:db8::1]/path", "http://[::1]/"} {
		args := `{"value":"` + value + `"}`
		if got := mustValidate(t, schema, args); got != args {
			t.Errorf("value %q got %s, want it accepted", value, got)
		}
	}
}

// pi v1.10.0 23b38e60d packages/schema/src/formats/typebox/url.ts IsUrl uses
// URL.canParse, which runs WHATWG preprocessing and accepts special schemes
// without // (http:example.com), extra slashes, and backslash separators.
func TestValidateToolArgumentsURLFormatMatchesWHATWGCanParse(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"value":{"type":"string","format":"url"}}}`)
	for _, value := range []string{
		"http:example.com",
		"http:/example.com",
		"http:///example.com",
		"http:\\\\example.com\\a",
		"http://example.com/a b",
		" http://example.com ",
		"http://example.com\t/a",
	} {
		args, err := json.Marshal(map[string]string{"value": value})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateToolArguments(Tool{Name: "t", Parameters: schema}, ToolCall{Name: "t", Arguments: args}); err != nil {
			t.Errorf("value %q rejected: %v", value, err)
		}
	}
	if _, err := ValidateToolArguments(Tool{Name: "t", Parameters: schema}, ToolCall{Name: "t", Arguments: json.RawMessage(`{"value":"not a url"}`)}); err == nil {
		t.Error("not a url must be rejected")
	}
}

// pi v1.10.0 23b38e60d packages/schema/src/formats/typebox/url.ts: URL.canParse
// rejects a port outside 0-65535 while accepting an empty port.
func TestValidateToolArgumentsURLFormatRejectsOutOfRangePort(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"value":{"type":"string","format":"url"}}}`)
	for _, value := range []string{"http://example.com:65536", "http://example.com:99999"} {
		args, err := json.Marshal(map[string]string{"value": value})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateToolArguments(Tool{Name: "t", Parameters: schema}, ToolCall{Name: "t", Arguments: args}); err == nil {
			t.Errorf("value %q accepted, want rejected", value)
		}
	}
	for _, value := range []string{"http://example.com:65535", "http://example.com:"} {
		args, err := json.Marshal(map[string]string{"value": value})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateToolArguments(Tool{Name: "t", Parameters: schema}, ToolCall{Name: "t", Arguments: args}); err != nil {
			t.Errorf("value %q rejected: %v", value, err)
		}
	}
}

// pi v1.10.0 23b38e60d packages/schema/src/compiler.ts annotatingParts builds
// patternProperties with sharedRegex(p), whose new RegExp throws when the
// pattern is invalid in both ECMAScript modes. The validator compile throws
// for that malformed schema instead of ignoring the rule.
func TestValidateToolArgumentsRejectsInvalidPatternPropertiesRegex(t *testing.T) {
	tool := Tool{Name: "t", Parameters: json.RawMessage(`{"type":"object","patternProperties":{"[":{}}}`)}
	_, err := ValidateToolArguments(tool, ToolCall{Name: "t", Arguments: json.RawMessage(`{"a":1}`)})
	if err == nil || !strings.Contains(err.Error(), "Invalid regular expression") {
		t.Fatalf("invalid patternProperties error = %v", err)
	}
	// A pattern valid in ECMAScript but unsupported by RE2 stays unconstrained,
	// matching the existing pattern keyword policy.
	unsupported := Tool{Name: "t", Parameters: json.RawMessage(`{"type":"object","patternProperties":{"(?<=a)b":{"type":"string"}}}`)}
	if _, err := ValidateToolArguments(unsupported, ToolCall{Name: "t", Arguments: json.RawMessage(`{"ab":"x"}`)}); err != nil {
		t.Fatalf("RE2-unsupported patternProperties rejected: %v", err)
	}
}

// pi v1.10.0 23b38e60d packages/schema/src/coerce.ts convertObject skips a
// property whose value is undefined (an earlier allOf member can produce one),
// and checks.ts declaredObject/openObject treat an optional declared property
// whose value is undefined as absent. A required property still counts as
// present but fails as missing when its schema rejects undefined, while pattern
// and additional property schemas still see the key's value.
func TestPiSchemaTreatsOptionalUndefinedPropertyAsAbsent(t *testing.T) {
	optionalConverted := `{"type":"object","allOf":[{"properties":{"a":{"type":"undefined"}}},{"properties":{"a":{"type":"string"}}}]}`
	requiredRejecting := `{"type":"object","properties":{"a":{"type":"string"}},"required":["a"],"allOf":[{"properties":{"a":{"type":"undefined"}}}]}`
	requiredOther := `{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"required":["b"],"allOf":[{"properties":{"a":{"type":"undefined"}}}]}`
	requiredAccepting := `{"type":"object","properties":{"a":{"type":"undefined"}},"required":["a"]}`
	patternRejects := `{"type":"object","properties":{"a":{"type":"string"}},"patternProperties":{"^a$":{"type":"string"}},"allOf":[{"properties":{"a":{"type":"undefined"}}}]}`
	for _, tc := range []struct{ schema, args, want string }{
		{optionalConverted, `{"a":null}`, `ok {}`},
		{requiredRejecting, `{"a":null}`, "REJECT\n  - a: missing"},
		{requiredOther, `{"a":"null"}`, "REJECT\n  - b: missing"},
		{requiredAccepting, `{"a":null}`, `ok {}`},
		{patternRejects, `{"a":"undefined"}`, "REJECT\n  - a: expected string, got undefined"},
	} {
		if got := validationOutcome(t, tc.schema, tc.args); got != tc.want {
			t.Errorf("schema=%s args=%s\n got %q\nwant %q", tc.schema, tc.args, got, tc.want)
		}
	}
}
