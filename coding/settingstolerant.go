package coding

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"strings"
)

// eachSettingsMember calls fn for every exported JSON-tagged struct field that
// the document supplies a member for.
func eachSettingsMember(typ reflect.Type, members map[string]json.RawMessage, fn func(index int, field reflect.StructField, name string, member json.RawMessage)) {
	for index := range typ.NumField() {
		field := typ.Field(index)
		if field.PkgPath != "" {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		member, ok := members[name]
		if !ok {
			continue
		}
		fn(index, field, name, member)
	}
}

// jsonUnmarshaler is encoding/json's Unmarshaler, checked on a pointer to the
// target type (custom unions such as QuietStartupSetting decode themselves).
var jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()

// decodeSettingsTolerantWithRejects decodes each known member of a top-level
// settings object into target, keeping the members that decode, and returns
// the known member names that must shadow inherited values. This includes values the typed field cannot hold and explicit nulls,
// whose presence must be retained separately from the field's zero value. A
// project scope uses them to mask the global member, matching upstream's
// undefined-versus-null merge behavior.
func decodeSettingsTolerantWithRejects(encoded []byte, target any) []string {
	value := reflect.ValueOf(target)
	if value.Kind() != reflect.Pointer || value.IsNil() || value.Elem().Kind() != reflect.Struct {
		return nil
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(encoded, &members) != nil {
		return nil
	}
	var rejected []string
	typ := value.Elem().Type()
	eachSettingsMember(typ, members, func(index int, field reflect.StructField, name string, member json.RawMessage) {
		path := []string{name}
		if bytes.Equal(bytes.TrimSpace(member), []byte("null")) {
			if isSettingsTimeoutField(name) {
				value.Elem().Field(index).Set(reflect.ValueOf(settingsTimeoutNull{}))
				return
			}
			rejected = append(rejected, encodeSettingsPath(path))
			return
		}
		if !decodeTolerantValueForMember(name, member, value.Elem().Field(index)) {
			rejected = append(rejected, encodeSettingsPath(path))
			return
		}
		rejected = append(rejected, unrepresentableSettingsPaths(member, field.Type, path)...)
	})
	return rejected
}

// unrepresentableSettingsPaths finds nested JSON nulls and wrong-typed members
// whose presence cannot be represented by Settings' pointer-zero values. It
// follows structs and maps, matching the object-recursive settings merge
// without treating array entries as object overrides, so a rejected project
// member masks the inherited global value (D277).
func unrepresentableSettingsPaths(raw []byte, typ reflect.Type, path []string) []string {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if reflect.PointerTo(typ).Implements(jsonUnmarshaler) {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return []string{encodeSettingsPath(path)}
	}
	if typ.Kind() == reflect.Interface {
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return nil
		}
		typ = reflect.TypeFor[map[string]any]()
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(trimmed, &members) != nil || members == nil {
		return nil
	}
	var out []string
	switch typ.Kind() {
	case reflect.Struct:
		eachSettingsMember(typ, members, func(_ int, field reflect.StructField, name string, member json.RawMessage) {
			childPath := appendPath(path, name)
			if bytes.Equal(bytes.TrimSpace(member), []byte("null")) {
				out = append(out, encodeSettingsPath(childPath))
				return
			}
			probe := reflect.New(field.Type).Elem()
			if !decodeTolerantValueForMember(name, member, probe) {
				out = append(out, encodeSettingsPath(childPath))
				return
			}
			out = append(out, unrepresentableSettingsPaths(member, field.Type, childPath)...)
		})
	case reflect.Map:
		if typ.Key().Kind() != reflect.String {
			return nil
		}
		for name, member := range members {
			childPath := appendPath(path, name)
			if bytes.Equal(bytes.TrimSpace(member), []byte("null")) {
				out = append(out, encodeSettingsPath(childPath))
				continue
			}
			probe := reflect.New(typ.Elem()).Elem()
			if !decodeTolerantValue(member, probe) {
				out = append(out, encodeSettingsPath(childPath))
				continue
			}
			out = append(out, unrepresentableSettingsPaths(member, typ.Elem(), childPath)...)
		}
	}
	return out
}

func appendPath(path []string, segment string) []string {
	out := make([]string, len(path)+1)
	copy(out, path)
	out[len(path)] = segment
	return out
}

func encodeSettingsPath(path []string) string {
	var encoded strings.Builder
	for _, segment := range path {
		encoded.WriteByte('/')
		segment = strings.ReplaceAll(segment, "~", "~0")
		segment = strings.ReplaceAll(segment, "/", "~1")
		encoded.WriteString(segment)
	}
	return encoded.String()
}

func decodeSettingsPath(path string) []string {
	if !strings.HasPrefix(path, "/") {
		return []string{path}
	}
	parts := strings.Split(path[1:], "/")
	for index, part := range parts {
		part = strings.ReplaceAll(part, "~1", "/")
		parts[index] = strings.ReplaceAll(part, "~0", "~")
	}
	return parts
}

// clearSettingsMember zeroes a rejected field path, so an explicit project
// null or unsupported value falls back to the setting's default after merge.
func clearSettingsMember(settings *Settings, path string) {
	clearSettingsPath(reflect.ValueOf(settings).Elem(), decodeSettingsPath(path))
}

func clearSettingsPath(value reflect.Value, path []string) {
	if len(path) == 0 {
		if value.CanSet() {
			value.SetZero()
		}
		return
	}
	for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		if value.IsNil() {
			return
		}
		value = value.Elem()
	}
	switch value.Kind() {
	case reflect.Struct:
		typ := value.Type()
		for index := range typ.NumField() {
			field := typ.Field(index)
			if field.PkgPath != "" {
				continue
			}
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == path[0] {
				clearSettingsPath(value.Field(index), path[1:])
				return
			}
		}
	case reflect.Map:
		if value.Type().Key().Kind() != reflect.String {
			return
		}
		key := reflect.ValueOf(path[0]).Convert(value.Type().Key())
		entry := value.MapIndex(key)
		if !entry.IsValid() {
			return
		}
		if len(path) == 1 {
			value.SetMapIndex(key, reflect.Value{})
			return
		}
		copied := reflect.New(entry.Type()).Elem()
		copied.Set(entry)
		clearSettingsPath(copied, path[1:])
		value.SetMapIndex(key, copied)
	}
}

// decodeTolerantValueForMember is decodeTolerantValue for one named settings
// member. defaultTools keeps its string entries and drops everything else,
// because upstream's getDefaultTools reads the stored value with
// `Array.isArray(tools) ? tools.filter((tool) => typeof tool === "string") : []`:
// a malformed entry narrows the selection instead of discarding the member,
// which would fall through to every built-in tool.
func decodeTolerantValueForMember(name string, member json.RawMessage, target reflect.Value) bool {
	if name == "defaultTools" && target.Kind() == reflect.Slice && target.Type().Elem().Kind() == reflect.String {
		return decodeTolerantStringSlice(member, target)
	}
	if floorsSettingsNumber(name) {
		if decoded, ok := floorSettingsNumber(member, target); ok {
			return decoded
		}
	}
	if integralSettingsNumber(name) && isFractionalSettingsNumber(member) {
		return false
	}
	return decodeTolerantValue(member, target)
}

// decodeTolerantStringSlice keeps the string elements of a JSON array; a value
// that is not an array becomes an empty list, as upstream's Array.isArray check
// does.
func decodeTolerantStringSlice(raw json.RawMessage, target reflect.Value) bool {
	var values []any
	if json.Unmarshal(raw, &values) != nil {
		values = nil
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if text, ok := value.(string); ok {
			out = append(out, text)
		}
	}
	target.Set(reflect.ValueOf(out))
	return true
}

// floorsSettingsNumber reports the numeric members upstream keeps as JavaScript
// Numbers and consumes as counts: getImageWidthCells floors on read, and a
// fractional editor padding or autocomplete limit truncates in String.repeat or
// as a slice bound. Decoding them into an int would reject a stored 2.7 and
// discard the setting entirely, so the member floors instead (D546).
func floorsSettingsNumber(name string) bool {
	switch name {
	case "editorPaddingX", "imageWidthCells", "autocompleteMaxVisible":
		return true
	}
	return false
}

// integralSettingsNumber reports a member whose getter compares the stored
// number for exact equality with an integer, rather than using it as a count
// (D695). getOutputPad is `outputPad === 0 ? 0 : default`, so a stored fraction
// such as 0.4 or -0.5 is NOT zero and the reference returns the default. Pier
// stores the member in an int; letting decodeIntegerAsFloat truncate it toward
// zero would turn any fraction below 1 into a 0 the reference never sees.
func integralSettingsNumber(name string) bool {
	return name == "outputPad"
}

// isFractionalSettingsNumber reports a JSON number with a fractional part,
// which the exact-equality getter cannot represent as an int. An integral float
// and negative zero carry the same value as their int form, so they decode
// normally; anything that is not a number does too.
func isFractionalSettingsNumber(raw json.RawMessage) bool {
	var number float64
	if json.Unmarshal(raw, &number) != nil {
		return false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return false
	}
	return number != math.Trunc(number)
}

// floorSettingsNumber decodes a fractional JSON number into an int field (or
// an optional int pointer) by flooring it, the way Math.floor(padding) does;
// non-numbers and values a JavaScript Number cannot hold fall back to the strict
// decoder.
func floorSettingsNumber(raw json.RawMessage, target reflect.Value) (bool, bool) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return false, false
	}
	element := target
	pointer := target.Kind() == reflect.Pointer
	if pointer {
		element = reflect.New(target.Type().Elem()).Elem()
	}
	switch element.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
	default:
		return false, false
	}
	var number float64
	if json.Unmarshal(raw, &number) != nil || math.IsNaN(number) || math.IsInf(number, 0) {
		return false, false
	}
	floored := math.Floor(number)
	// float64(math.MaxInt64) rounds UP to 2^63, so comparing against it lets
	// 2^63 through and int64(2^63) wraps to MinInt64. The largest double below
	// 2^63 is the real upper bound; the lower bound is exact.
	const maxExactInt64AsFloat = 9223372036854774784 // 2^63 - 1024, the largest float64 below 2^63
	if floored > maxExactInt64AsFloat || floored < float64(math.MinInt64) {
		return false, false
	}
	element.SetInt(int64(floored))
	if pointer {
		holder := reflect.New(target.Type().Elem())
		holder.Elem().Set(element)
		target.Set(holder)
	}
	return true, true
}

// decodeTolerantValue decodes one JSON value into target, reporting whether the
// target accepted anything.
func decodeTolerantValue(raw []byte, target reflect.Value) bool {
	if target.Kind() != reflect.Interface && target.CanAddr() {
		if pointer := reflect.PointerTo(target.Type()); pointer.Implements(jsonUnmarshaler) {
			fresh := reflect.New(target.Type())
			if json.Unmarshal(raw, fresh.Interface()) != nil {
				return false
			}
			target.Set(fresh.Elem())
			return true
		}
	}
	switch target.Kind() {
	case reflect.Pointer:
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			// JSON null is absent for optional fields: leaving a pointer to the
			// zero value turned null into false/0/"" and overrode getter defaults.
			target.SetZero()
			return false
		}
		element := target.Type().Elem()
		if reflect.PointerTo(element).Implements(jsonUnmarshaler) {
			fresh := reflect.New(element)
			if json.Unmarshal(raw, fresh.Interface()) != nil {
				return false
			}
			target.Set(fresh)
			return true
		}
		if element.Kind() == reflect.Struct {
			if target.IsNil() {
				target.Set(reflect.New(element))
			}
			if decodeTolerantStruct(raw, target.Elem()) {
				return true
			}
			target.SetZero()
			return false
		}
		fresh := reflect.New(element)
		if json.Unmarshal(raw, fresh.Interface()) != nil {
			// A JSON number in exponent form (1e6) or with a fraction (1000.9)
			// is a number to the reference, which validates it in the getter
			// (Number.isSafeInteger). Rejecting it here dropped the member, so
			// the getter saw no setting and fell back to the default instead of
			// reporting an invalid value. Read it as a float and truncate like
			// the reference's integer comparison does for an in-range value.
			if !decodeIntegerAsFloat(raw, element, fresh) {
				return false
			}
		}
		target.Set(fresh)
		return true
	case reflect.Struct:
		return decodeTolerantStruct(raw, target)
	case reflect.Map:
		return decodeTolerantMap(raw, target)
	case reflect.Interface:
		var value any
		if json.Unmarshal(raw, &value) != nil {
			return false
		}
		if value == nil {
			target.SetZero()
			return true
		}
		target.Set(reflect.ValueOf(value))
		return true
	default:
		fresh := reflect.New(target.Type())
		if json.Unmarshal(raw, fresh.Interface()) != nil {
			return false
		}
		target.Set(fresh.Elem())
		return true
	}
}

// decodeIntegerAsFloat reads a JSON number into an int or int64 field through
// float64, which accepts exponent notation and a fraction. A value outside the
// target's range, or not a number, reports false so the caller keeps the member
// rejected.
func decodeIntegerAsFloat(raw []byte, element reflect.Type, target reflect.Value) bool {
	switch element.Kind() {
	case reflect.Int, reflect.Int64:
	default:
		return false
	}
	var number float64
	if json.Unmarshal(raw, &number) != nil {
		return false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return false
	}
	// Bound by the target's own width: platform int is 64-bit on most targets,
	// so a fixed int32 range would reject values it can hold.
	bits := element.Bits()
	limit := math.Ldexp(1, bits-1)
	if number >= limit || number < -limit {
		return false
	}
	target.Elem().SetInt(int64(number))
	return true
}

// decodeTolerantStruct decodes a JSON object member by member, skipping members
// whose value the field cannot hold.
func decodeTolerantStruct(raw []byte, target reflect.Value) bool {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		// A null object is rejected like any other mismatched value.
		return false
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) != nil {
		return false
	}
	if members == nil {
		return false
	}
	// An object counts as accepted even when it carries no known member, so a
	// present-but-empty object keeps its pointer (the reference keeps `{}`);
	// each member decodes only if its field can hold the value.
	typ := target.Type()
	eachSettingsMember(typ, members, func(index int, _ reflect.StructField, name string, member json.RawMessage) {
		decodeTolerantValueForMember(name, member, target.Field(index))
	})
	return true
}

// decodeTolerantMap decodes a JSON object into a Go map, skipping entries the
// element type cannot hold.
func decodeTolerantMap(raw []byte, target reflect.Value) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) != nil {
		return false
	}
	if len(members) == 0 {
		target.Set(reflect.MakeMap(target.Type()))
		return true
	}
	result := reflect.MakeMapWithSize(target.Type(), len(members))
	accepted := false
	for key, member := range members {
		value := reflect.New(target.Type().Elem()).Elem()
		if decodeTolerantValue(member, value) {
			result.SetMapIndex(reflect.ValueOf(key).Convert(target.Type().Key()), value)
			accepted = true
		}
	}
	if !accepted {
		return false
	}
	target.Set(result)
	return true
}
