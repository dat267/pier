package ai

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dat267/pier/internal/jsnum"
	"github.com/dat267/pier/internal/whatwgurl"

	"golang.org/x/text/unicode/norm"
)

// Port of pi v1.5.0's @earendil-works/pi-schema validation and coercion as
// used by ai.validateToolArguments. The reference is f9a26365
// packages/schema/src/{compiler,checks,coerce,explain,resolver}.ts. Schemas
// arrive as JSON, so the port keeps an ordered value tree and resolves local
// references lazily.

type piSchema struct {
	doc     *piDoc
	pointer string
	false   bool

	types []string

	properties    map[string]*piSchema
	propertyOrder []string
	required      []string
	requiredSet   map[string]bool

	items                []*piSchema
	itemsOne             *piSchema
	prefixItems          []*piSchema
	additionalItems      *piSchema
	additionalProps      *piSchema
	additionalFalse      bool
	patternProps         map[string]*piSchema
	patternOrder         []string
	patternRes           map[string]*regexp.Regexp
	propertyNames        *piSchema
	minProperties        *int
	maxProperties        *int
	dependentReq         map[string][]string
	dependentSchemas     map[string]*piSchema
	dependentSchemaOrder []string
	dependencies         map[string]*piSchema
	dependencyLists      map[string][]string
	dependencyOrder      []string
	// explainDeps is the one object explain.ts builds by spreading
	// dependentRequired and then dependencies, in Object.keys order: a key
	// declared in both is the dependencies entry. The maps above keep the
	// check honest (it tests both), and this keeps the error list identical
	// to the reference's single walk.
	explainDeps []piExplainDep

	minItems    *int
	maxItems    *int
	uniqueItems bool
	contains    *piSchema
	minContains *int
	maxContains *int

	pattern   string
	patternRe *regexp.Regexp
	format    string

	minLength *int
	maxLength *int

	minimum          *float64
	maximum          *float64
	exclusiveMinimum *float64
	exclusiveMaximum *float64
	multipleOf       *float64

	enum     []*schemaValue
	hasEnum  bool
	hasConst bool
	constVal *schemaValue

	allOf []*piSchema
	anyOf []*piSchema
	oneOf []*piSchema
	not   *piSchema
	ifS   *piSchema
	thenS *piSchema
	elseS *piSchema

	ref        string
	dynamicRef string

	unevaluatedProperties *piSchema
	unevaluatedFalse      bool
	unevaluatedItems      *piSchema
	unevaluatedItemsFalse bool
}

type piDoc struct {
	root       *schemaValue
	cache      map[string]*piSchema
	ids        map[string]string
	anchors    map[string]string
	rootSchema *piSchema
	err        error
}

func parsePiSchema(data json.RawMessage) (*piDoc, *piSchema, error) {
	root := decodeSchemaValue(data)
	if root == nil {
		root = &schemaValue{}
	}
	doc := &piDoc{
		root:    root,
		cache:   map[string]*piSchema{},
		ids:     map[string]string{},
		anchors: map[string]string{},
	}
	doc.indexIDs(root, "")
	doc.rootSchema = doc.node("")
	doc.prewarmRefs(doc.rootSchema, map[*piSchema]bool{})
	return doc, doc.rootSchema, doc.err
}

// prewarmRefs resolves every reference while the doc is still single-threaded.
// The cached schema nodes are immutable afterward, so concurrent tool calls can
// follow refs without touching the cache.
func (d *piDoc) prewarmRefs(schema *piSchema, seen map[*piSchema]bool) {
	if schema == nil || seen[schema] {
		return
	}
	seen[schema] = true
	if schema.ref != "" {
		if target, ok := schema.resolve(); ok && target != nil {
			d.prewarmRefs(target, seen)
		}
	}
	if schema.dynamicRef != "" {
		if target, ok := schema.resolveRef(schema.dynamicRef); ok && target != nil {
			d.prewarmRefs(target, seen)
		}
	}
	for _, sub := range schema.properties {
		d.prewarmRefs(sub, seen)
	}
	for _, sub := range schema.patternProps {
		d.prewarmRefs(sub, seen)
	}
	for _, list := range [][]*piSchema{schema.items, schema.prefixItems, schema.allOf, schema.anyOf, schema.oneOf} {
		for _, sub := range list {
			d.prewarmRefs(sub, seen)
		}
	}
	for _, sub := range []*piSchema{
		schema.itemsOne, schema.additionalItems, schema.additionalProps,
		schema.propertyNames, schema.contains, schema.not, schema.ifS,
		schema.thenS, schema.elseS, schema.unevaluatedProperties,
		schema.unevaluatedItems,
	} {
		d.prewarmRefs(sub, seen)
	}
	for _, key := range schema.dependentSchemaOrder {
		d.prewarmRefs(schema.dependentSchemas[key], seen)
	}
	for _, key := range schema.dependencyOrder {
		d.prewarmRefs(schema.dependencies[key], seen)
	}
	for _, sub := range schema.dependencies {
		d.prewarmRefs(sub, seen)
	}
}

func (d *piDoc) indexIDs(v *schemaValue, pointer string) {
	if v == nil || v.Object == nil {
		if v != nil && v.IsArray {
			for i, item := range v.Array {
				d.indexIDs(item, pointer+"/"+strconv.Itoa(i))
			}
		}
		return
	}
	if id := svString(v, "$id"); id != "" {
		d.ids[id] = pointer
	}
	if anchor := svString(v, "$anchor"); anchor != "" {
		d.anchors["#"+anchor] = pointer
	}
	if anchor := svString(v, "$dynamicAnchor"); anchor != "" {
		d.anchors["#"+anchor] = pointer
	}
	for _, key := range v.Object.keys {
		d.indexIDs(v.Object.values[key], pointer+"/"+escapeJSONPointer(key))
	}
}

func (d *piDoc) node(pointer string) *piSchema {
	if node, ok := d.cache[pointer]; ok {
		return node
	}
	node := &piSchema{doc: d, pointer: pointer}
	d.cache[pointer] = node
	value := valueAtPointer(d.root, pointer)
	if value == nil {
		node.false = true
		return node
	}
	if value.IsBool {
		node.false = !value.Bool
		return node
	}
	if value.Object == nil {
		node.false = true
		if d.err == nil {
			d.err = fmt.Errorf("A schema must be an object or a boolean, got %s", encodeSchemaValue(value))
		}
		return node
	}
	node.parse(value)
	return node
}

func (s *piSchema) parse(v *schemaValue) {
	if typ := svProp(v, "type"); typ != nil {
		if typ.IsString {
			s.types = []string{typ.String}
		} else if typ.IsArray {
			for _, item := range typ.Array {
				if item.IsString {
					s.types = append(s.types, item.String)
				}
			}
		}
	}
	if props := svProp(v, "properties"); props != nil && props.Object != nil {
		s.properties = map[string]*piSchema{}
		for _, key := range props.Object.keys {
			s.properties[key] = s.doc.node(s.pointer + "/properties/" + escapeJSONPointer(key))
			s.propertyOrder = append(s.propertyOrder, key)
		}
	}
	if required := svProp(v, "required"); required != nil && required.IsArray {
		s.requiredSet = map[string]bool{}
		for _, item := range required.Array {
			if item.IsString {
				s.required = append(s.required, item.String)
				s.requiredSet[item.String] = true
			}
		}
	}
	if items := svProp(v, "items"); items != nil && !items.Null {
		if items.IsArray {
			s.items = make([]*piSchema, 0, len(items.Array))
			for i := range items.Array {
				s.items = append(s.items, s.doc.node(s.pointer+"/items/"+strconv.Itoa(i)))
			}
		} else {
			s.itemsOne = s.doc.node(s.pointer + "/items")
		}
	}
	if prefix := svProp(v, "prefixItems"); prefix != nil && prefix.IsArray {
		s.prefixItems = make([]*piSchema, 0, len(prefix.Array))
		for i := range prefix.Array {
			s.prefixItems = append(s.prefixItems, s.doc.node(s.pointer+"/prefixItems/"+strconv.Itoa(i)))
		}
	}
	if add := svProp(v, "additionalItems"); add != nil {
		s.additionalItems = s.doc.node(s.pointer + "/additionalItems")
	}
	if add := svProp(v, "additionalProperties"); add != nil {
		if add.IsBool && !add.Bool {
			s.additionalFalse = true
		} else {
			s.additionalProps = s.doc.node(s.pointer + "/additionalProperties")
		}
	}
	if patterns := svProp(v, "patternProperties"); patterns != nil && patterns.Object != nil {
		s.patternProps = map[string]*piSchema{}
		s.patternRes = map[string]*regexp.Regexp{}
		for _, key := range patterns.Object.keys {
			s.patternOrder = append(s.patternOrder, key)
			s.patternProps[key] = s.doc.node(s.pointer + "/patternProperties/" + escapeJSONPointer(key))
			re, err := compilePiPattern(key)
			if err != nil {
				if s.doc.err == nil {
					s.doc.err = err
				}
			} else if re != nil {
				s.patternRes[key] = re
			}
		}
	}
	if pn := svProp(v, "propertyNames"); pn != nil {
		s.propertyNames = s.doc.node(s.pointer + "/propertyNames")
	}
	s.minProperties = svInt(v, "minProperties")
	s.maxProperties = svInt(v, "maxProperties")
	// explain.ts builds one object, `{...node.dependentRequired, ...node.dependencies}`,
	// and walks Object.entries of it: a key in both is the dependencies entry,
	// and array-index keys enumerate first. explainKeys records that
	// Object.keys order; the maps above keep the check on both keywords.
	explainKeys := []string{}
	explainVals := map[string]piExplainDep{}
	noteExplain := func(key string, dep piExplainDep) {
		if _, seen := explainVals[key]; !seen {
			explainKeys = append(explainKeys, key)
		}
		explainVals[key] = dep
	}
	if dep := svProp(v, "dependentRequired"); dep != nil && dep.Object != nil {
		s.dependentReq = map[string][]string{}
		for _, key := range dep.Object.keys {
			if list := dep.Object.values[key]; list != nil && list.IsArray {
				for _, item := range list.Array {
					if item.IsString {
						s.dependentReq[key] = append(s.dependentReq[key], item.String)
					}
				}
				noteExplain(key, piExplainDep{key: key, list: s.dependentReq[key]})
			}
		}
	}
	if dep := svProp(v, "dependentSchemas"); dep != nil && dep.Object != nil && !dep.IsArray {
		s.dependentSchemas = map[string]*piSchema{}
		s.dependentSchemaOrder = nil
		for _, key := range dep.Object.keys {
			s.dependentSchemas[key] = s.doc.node(s.pointer + "/dependentSchemas/" + escapeJSONPointer(key))
			s.dependentSchemaOrder = append(s.dependentSchemaOrder, key)
		}
	}
	if deps := svProp(v, "dependencies"); deps != nil && deps.Object != nil {
		s.dependencies = map[string]*piSchema{}
		s.dependencyLists = map[string][]string{}
		for _, key := range deps.Object.keys {
			value := deps.Object.values[key]
			if value.IsArray {
				for _, item := range value.Array {
					if item.IsString {
						s.dependencyLists[key] = append(s.dependencyLists[key], item.String)
					}
				}
				noteExplain(key, piExplainDep{key: key, list: s.dependencyLists[key]})
			} else if value.Object != nil || value.IsBool {
				s.dependencies[key] = s.doc.node(s.pointer + "/dependencies/" + escapeJSONPointer(key))
				s.dependencyOrder = append(s.dependencyOrder, key)
				noteExplain(key, piExplainDep{key: key, schema: s.dependencies[key]})
			}
		}
	}
	for _, key := range jsnum.ObjectKeyOrder(explainKeys) {
		s.explainDeps = append(s.explainDeps, explainVals[key])
	}
	s.minItems = svInt(v, "minItems")
	s.maxItems = svInt(v, "maxItems")
	s.uniqueItems = svBool(v, "uniqueItems")
	if contains := svProp(v, "contains"); contains != nil {
		s.contains = s.doc.node(s.pointer + "/contains")
	}
	s.minContains = svInt(v, "minContains")
	s.maxContains = svInt(v, "maxContains")
	if pattern := svString(v, "pattern"); pattern != "" {
		s.pattern = pattern
		re, err := compilePiPattern(pattern)
		if err != nil {
			if s.doc.err == nil {
				s.doc.err = err
			}
		} else {
			s.patternRe = re
		}
	}
	s.format = svString(v, "format")
	s.minLength = svInt(v, "minLength")
	s.maxLength = svInt(v, "maxLength")
	s.minimum = svFloat(v, "minimum")
	s.maximum = svFloat(v, "maximum")
	s.exclusiveMinimum = svFloat(v, "exclusiveMinimum")
	s.exclusiveMaximum = svFloat(v, "exclusiveMaximum")
	s.multipleOf = svFloat(v, "multipleOf")
	if enum := svProp(v, "enum"); enum != nil && enum.IsArray {
		s.hasEnum = true
		s.enum = append(s.enum, enum.Array...)
	}
	if c := svProp(v, "const"); c != nil {
		s.hasConst = true
		s.constVal = c
	}
	s.allOf = s.parseList(v, "allOf")
	s.anyOf = s.parseList(v, "anyOf")
	s.oneOf = s.parseList(v, "oneOf")
	if n := svProp(v, "not"); n != nil {
		s.not = s.doc.node(s.pointer + "/not")
	}
	if c := svProp(v, "if"); c != nil {
		s.ifS = s.doc.node(s.pointer + "/if")
	}
	if c := svProp(v, "then"); c != nil {
		s.thenS = s.doc.node(s.pointer + "/then")
	}
	if c := svProp(v, "else"); c != nil {
		s.elseS = s.doc.node(s.pointer + "/else")
	}
	s.ref = svString(v, "$ref")
	s.dynamicRef = svString(v, "$dynamicRef")
	if u := svProp(v, "unevaluatedProperties"); u != nil {
		if u.IsBool && !u.Bool {
			s.unevaluatedFalse = true
		} else {
			s.unevaluatedProperties = s.doc.node(s.pointer + "/unevaluatedProperties")
		}
	}
	if u := svProp(v, "unevaluatedItems"); u != nil {
		if u.IsBool && !u.Bool {
			s.unevaluatedItemsFalse = true
		} else {
			s.unevaluatedItems = s.doc.node(s.pointer + "/unevaluatedItems")
		}
	}
}

// compilePiPattern compiles a schema pattern. Go's RE2 lacks a few constructs
// ECMAScript accepts (lookbehind, backreferences); those return (nil, nil) so
// the schema stays unconstrained instead of treating a valid JavaScript pattern
// as a schema error. A pattern invalid in both modes returns the upstream
// schema compile error.
func compilePiPattern(pattern string) (*regexp.Regexp, error) {
	re, err := regexp.Compile(pattern)
	if err == nil {
		return re, nil
	}
	message := err.Error()
	if strings.Contains(message, "invalid or unsupported Perl syntax") ||
		strings.Contains(message, "invalid escape sequence") ||
		strings.Contains(message, "invalid named capture") {
		return nil, nil
	}
	if strings.Contains(message, "missing closing ]") {
		message = "Unterminated character class"
	}
	return nil, fmt.Errorf("Invalid regular expression: /%s/: %s", pattern, message)
}

func (s *piSchema) parseList(v *schemaValue, key string) []*piSchema {
	list := svProp(v, key)
	if list == nil || !list.IsArray {
		return nil
	}
	out := make([]*piSchema, 0, len(list.Array))
	for i := range list.Array {
		out = append(out, s.doc.node(s.pointer+"/"+key+"/"+strconv.Itoa(i)))
	}
	return out
}

func (s *piSchema) resolve() (*piSchema, bool) {
	return s.resolveRef(s.ref)
}

func (s *piSchema) resolveRef(ref string) (*piSchema, bool) {
	if ref == "" {
		return nil, false
	}
	if strings.HasPrefix(ref, "#") {
		frag := ref[1:]
		if unescaped, err := url.PathUnescape(frag); err == nil {
			frag = unescaped
		}
		if frag == "" {
			return s.doc.rootSchema, true
		}
		if strings.HasPrefix(frag, "/") {
			if valueAtPointer(s.doc.root, frag) == nil {
				return nil, false
			}
			return s.doc.node(frag), true
		}
		if pointer, ok := s.doc.anchors["#"+frag]; ok {
			return s.doc.node(pointer), true
		}
		return nil, false
	}
	if pointer, ok := s.doc.ids[ref]; ok {
		return s.doc.node(pointer), true
	}
	return nil, false
}

func (s *piSchema) check(value *schemaValue) bool {
	return s.checkActive(value, &piCheckWalk{active: map[piCheckVisit]bool{}})
}

// checkUnion is the union probe. The reference's passes() answers undefined when
// the check throws, and a re-entered (schema, value) pair is exactly what makes it
// throw, so a re-entry here reads as not passing while the plain check keeps
// answering that the pair it already accepted passes.
func (s *piSchema) checkUnion(value *schemaValue) bool {
	return s.checkVisit(value, &piCheckWalk{active: map[piCheckVisit]bool{}}, false)
}

type piCheckVisit struct {
	schema *piSchema
	value  *schemaValue
}

// piCheckWalk is a check's recursion guard. loop records a re-entered
// (schema, value) pair: the reference's compiled check follows $ref without a
// visited set there, so it throws RangeError("Maximum call stack size
// exceeded") instead of answering. A looped check answers false, which reports
// the value through the error walk, which names the limit (piWalkLimit).
type piCheckWalk struct {
	active map[piCheckVisit]bool
	loop   bool
}

func (s *piSchema) checkActive(value *schemaValue, walk *piCheckWalk) bool {
	ok := s.checkVisit(value, walk, true)
	return ok && !walk.loop
}

// checkVisit walks the schema; reentry is the answer a pair already on the stack
// gets, which only a union probe answers false.
func (s *piSchema) checkVisit(value *schemaValue, walk *piCheckWalk, reentry bool) bool {
	if s == nil || value == nil {
		return true
	}
	if s.false {
		return false
	}
	visit := piCheckVisit{s, value}
	if walk.active[visit] {
		walk.loop = true
		return reentry
	}
	walk.active[visit] = true
	defer delete(walk.active, visit)

	if s.ref != "" {
		target, ok := s.resolve()
		if !ok {
			return false
		}
		if target == nil || !target.checkVisit(value, walk, reentry) {
			return false
		}
	}
	if s.dynamicRef != "" {
		target, ok := s.resolveRef(s.dynamicRef)
		if !ok || target == nil || !target.checkVisit(value, walk, reentry) {
			return false
		}
	}
	if len(s.types) > 0 {
		matched := false
		for _, typ := range s.types {
			if matchesJSONType(value, typ) {
				matched = true
			}
		}
		if !matched {
			return false
		}
	}
	if s.hasConst && !schemaLiteralEqual(value, s.constVal) {
		return false
	}
	if s.hasEnum {
		if !schemaLiteralIn(value, s.enum) {
			return false
		}
	}
	if value.IsString {
		if s.minLength != nil && codePointCount(value.String) < *s.minLength {
			return false
		}
		if s.maxLength != nil && codePointCount(value.String) > *s.maxLength {
			return false
		}
		if s.patternRe != nil && !s.patternRe.MatchString(value.String) {
			return false
		}
		if s.format != "" && !piFormatValid(s.format, value.String) {
			return false
		}
	}
	if value.IsNumber {
		if s.minimum != nil && value.Number < *s.minimum {
			return false
		}
		if s.maximum != nil && value.Number > *s.maximum {
			return false
		}
		if s.exclusiveMinimum != nil && value.Number <= *s.exclusiveMinimum {
			return false
		}
		if s.exclusiveMaximum != nil && value.Number >= *s.exclusiveMaximum {
			return false
		}
		if s.multipleOf != nil && !isMultipleOf(value.Number, *s.multipleOf) {
			return false
		}
	}
	if value.Object != nil && s.hasObjectKeywords() {
		for _, key := range s.required {
			if _, ok := value.Object.get(key); !ok {
				return false
			}
		}
		for _, key := range s.propertyOrder {
			if field, ok := value.Object.get(key); ok {
				// An optional property set to undefined counts as absent; a
				// required one is present and its schema decides whether
				// undefined is an allowed value.
				if field.IsUndefined && !s.requiredSet[key] {
					continue
				}
				if !s.properties[key].checkVisit(field, walk, reentry) {
					return false
				}
			}
		}
		for _, key := range value.Object.keys {
			field, _ := value.Object.get(key)
			_, matched := s.properties[key]
			for _, pattern := range s.patternOrder {
				re := s.patternRes[pattern]
				if re != nil && re.MatchString(key) {
					matched = true
					if !s.patternProps[pattern].checkVisit(field, walk, reentry) {
						return false
					}
				}
			}
			if !matched {
				if s.additionalFalse {
					return false
				}
				if s.additionalProps != nil && !s.additionalProps.checkVisit(field, walk, reentry) {
					return false
				}
			}
			if s.propertyNames != nil {
				name := &schemaValue{IsString: true, String: key}
				if !s.propertyNames.checkVisit(name, walk, reentry) {
					return false
				}
			}
		}
		if s.minProperties != nil {
			count := len(value.Object.keys)
			if count < *s.minProperties {
				return false
			}
		}
		if s.maxProperties != nil {
			count := len(value.Object.keys)
			if count > *s.maxProperties {
				return false
			}
		}
		for key, list := range s.dependentReq {
			if _, ok := value.Object.get(key); !ok {
				continue
			}
			for _, needed := range list {
				if _, ok := value.Object.get(needed); !ok {
					return false
				}
			}
		}
		for _, key := range s.dependentSchemaOrder {
			if _, ok := value.Object.get(key); ok && !s.dependentSchemas[key].checkVisit(value, walk, reentry) {
				return false
			}
		}
		for key, list := range s.dependencyLists {
			if _, ok := value.Object.get(key); !ok {
				continue
			}
			for _, needed := range list {
				if _, ok := value.Object.get(needed); !ok {
					return false
				}
			}
		}
		for _, key := range s.dependencyOrder {
			if _, ok := value.Object.get(key); ok && !s.dependencies[key].checkVisit(value, walk, reentry) {
				return false
			}
		}
	}
	if value.IsArray && s.hasArrayKeywords() {
		for i, item := range value.Array {
			schema := s.itemAt(i)
			if schema != nil && !schema.checkVisit(item, walk, reentry) {
				return false
			}
		}
		if s.minItems != nil && len(value.Array) < *s.minItems {
			return false
		}
		if s.maxItems != nil && len(value.Array) > *s.maxItems {
			return false
		}
		if s.uniqueItems && !uniqueSchemaValues(value.Array) {
			return false
		}
		if s.contains != nil {
			count := 0
			for _, item := range value.Array {
				if s.contains.checkVisit(item, walk, reentry) {
					count++
				}
			}
			minimum := 1
			if s.minContains != nil {
				minimum = *s.minContains
			}
			maximum := math.MaxInt
			if s.maxContains != nil {
				maximum = *s.maxContains
			}
			if count < minimum || count > maximum {
				return false
			}
		}
	}
	if value.Object != nil && (s.unevaluatedFalse || s.unevaluatedProperties != nil) {
		annotations := s.annotations(value)
		if annotations.loop {
			return false
		}
		if !annotations.allProps {
			for _, key := range value.Object.keys {
				if annotations.props[key] {
					continue
				}
				if s.unevaluatedFalse {
					return false
				}
				field, _ := value.Object.get(key)
				if !s.unevaluatedProperties.checkVisit(field, walk, reentry) {
					return false
				}
			}
		}
	}
	if value.IsArray && (s.unevaluatedItemsFalse || s.unevaluatedItems != nil) {
		annotations := s.annotations(value)
		if annotations.loop {
			return false
		}
		if !annotations.allItems {
			for index := annotations.items; index < len(value.Array); index++ {
				if annotations.indexes[index] {
					continue
				}
				if s.unevaluatedItemsFalse {
					return false
				}
				if !s.unevaluatedItems.checkVisit(value.Array[index], walk, reentry) {
					return false
				}
			}
		}
	}
	for _, sub := range s.allOf {
		if !sub.checkVisit(value, walk, reentry) {
			return false
		}
	}
	if s.anyOf != nil {
		matched := false
		for _, sub := range s.anyOf {
			if sub.checkVisit(value, walk, reentry) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if s.oneOf != nil {
		matches := 0
		for _, sub := range s.oneOf {
			if sub.checkVisit(value, walk, reentry) {
				matches++
			}
		}
		if matches != 1 {
			return false
		}
	}
	if s.not != nil && s.not.checkVisit(value, walk, reentry) {
		return false
	}
	if s.ifS != nil {
		if s.ifS.checkVisit(value, walk, reentry) {
			if s.thenS != nil && !s.thenS.checkVisit(value, walk, reentry) {
				return false
			}
		} else if s.elseS != nil && !s.elseS.checkVisit(value, walk, reentry) {
			return false
		}
	}
	return true
}

// piAnnotations is the evaluated-keyword mark set. loop reports a re-entered
// (schema, value) pair: the reference's annotation walk follows $ref without a
// visited set and throws RangeError("Maximum call stack size exceeded") there.
type piAnnotations struct {
	props    map[string]bool
	allProps bool
	items    int
	allItems bool
	indexes  map[int]bool
	loop     bool
}

func (a *piAnnotations) addProp(key string) {
	if a.props == nil {
		a.props = map[string]bool{}
	}
	a.props[key] = true
}

func (a *piAnnotations) addIndex(index int) {
	if a.indexes == nil {
		a.indexes = map[int]bool{}
	}
	a.indexes[index] = true
}

func (s *piSchema) annotations(value *schemaValue) piAnnotations {
	out := piAnnotations{}
	s.addAnnotations(value, &out, false, map[piCheckVisit]bool{})
	return out
}

func (s *piSchema) addAnnotations(value *schemaValue, out *piAnnotations, forParent bool, active map[piCheckVisit]bool) {
	if s == nil || s.false || value == nil || out.loop {
		return
	}
	visit := piCheckVisit{s, value}
	if active[visit] {
		out.loop = true
		return
	}
	active[visit] = true
	defer delete(active, visit)
	if s.ref != "" {
		if target, ok := s.resolve(); ok {
			target.addAnnotations(value, out, true, active)
		}
	}
	if s.dynamicRef != "" {
		if target, ok := s.resolveRef(s.dynamicRef); ok {
			target.addAnnotations(value, out, true, active)
		}
	}
	if value.Object != nil {
		for _, key := range s.propertyOrder {
			if _, ok := value.Object.get(key); ok {
				out.addProp(key)
			}
		}
		for _, key := range value.Object.keys {
			for _, pattern := range s.patternOrder {
				if re := s.patternRes[pattern]; re != nil && re.MatchString(key) {
					out.addProp(key)
				}
			}
		}
		if s.additionalProps != nil || s.additionalFalse {
			for _, key := range value.Object.keys {
				_, declared := s.properties[key]
				matched := declared
				for _, pattern := range s.patternOrder {
					if re := s.patternRes[pattern]; re != nil && re.MatchString(key) {
						matched = true
					}
				}
				if !matched {
					out.addProp(key)
				}
			}
		}
	}
	if value.IsArray {
		prefix := s.items
		if s.prefixItems != nil {
			prefix = s.prefixItems
		}
		applied := min(len(value.Array), len(prefix))
		if applied > out.items {
			out.items = applied
		}
		rest := s.itemsOne
		if s.items != nil {
			rest = s.additionalItems
		}
		if rest != nil || s.itemsOne != nil {
			out.allItems = true
		}
		if s.contains != nil {
			for index, item := range value.Array {
				if s.contains.check(item) {
					out.addIndex(index)
				}
			}
		}
	}
	for _, sub := range s.allOf {
		sub.addAnnotations(value, out, true, active)
	}
	for _, branches := range [][]*piSchema{s.anyOf, s.oneOf} {
		for _, branch := range branches {
			if branch.check(value) {
				branch.addAnnotations(value, out, true, active)
			}
		}
	}
	if s.ifS != nil {
		if s.ifS.check(value) {
			s.ifS.addAnnotations(value, out, true, active)
			if s.thenS != nil {
				s.thenS.addAnnotations(value, out, true, active)
			}
		} else if s.elseS != nil {
			s.elseS.addAnnotations(value, out, true, active)
		}
	}
	if value.Object != nil {
		for _, key := range s.dependentSchemaOrder {
			if _, ok := value.Object.get(key); ok {
				s.dependentSchemas[key].addAnnotations(value, out, true, active)
			}
		}
		for _, key := range s.dependencyOrder {
			if _, ok := value.Object.get(key); ok {
				s.dependencies[key].addAnnotations(value, out, true, active)
			}
		}
	}
	// In a parent scope, a passing unevaluated keyword evaluates everything that
	// remains. The schema's own check must see the annotations before that mark,
	// so only parent calls set it.
	if forParent {
		if s.unevaluatedFalse || s.unevaluatedProperties != nil {
			out.allProps = true
		}
		if s.unevaluatedItemsFalse || s.unevaluatedItems != nil {
			out.allItems = true
		}
	}
}

func (s *piSchema) hasObjectKeywords() bool {
	return len(s.properties) > 0 || len(s.required) > 0 || len(s.patternProps) > 0 || s.additionalProps != nil || s.additionalFalse || s.propertyNames != nil || s.minProperties != nil || s.maxProperties != nil || len(s.dependentReq) > 0 || len(s.dependentSchemas) > 0 || len(s.dependencies) > 0 || len(s.dependencyLists) > 0
}

func (s *piSchema) hasArrayKeywords() bool {
	return s.itemsOne != nil || s.items != nil || s.prefixItems != nil || s.additionalItems != nil || s.minItems != nil || s.maxItems != nil || s.uniqueItems || s.contains != nil
}

func (s *piSchema) itemAt(index int) *piSchema {
	if index < len(s.prefixItems) {
		return s.prefixItems[index]
	}
	if index < len(s.items) {
		return s.items[index]
	}
	if s.prefixItems != nil {
		return s.itemsOne
	}
	if s.items != nil {
		return s.additionalItems
	}
	return s.itemsOne
}

func isFiniteJSONNumber(n float64) bool { return !math.IsInf(n, 0) && !math.IsNaN(n) }

func codePointCount(s string) int { return len([]rune(s)) }

func uniqueSchemaValues(values []*schemaValue) bool {
	for i := 1; i < len(values); i++ {
		for j := range i {
			if schemaLiteralEqual(values[i], values[j]) {
				return false
			}
		}
	}
	return true
}

func isMultipleOf(value, divisor float64) bool {
	if divisor == 0 {
		return false
	}
	q := value / divisor
	// Number.isInteger is false for NaN and Infinity, but math.Trunc(+Inf) ==
	// +Inf, so the finiteness test has to come first (D747).
	if isFiniteJSONNumber(q) && q == math.Trunc(q) {
		return true
	}
	if !isFiniteJSONNumber(q) {
		return math.Mod(value, divisor) == 0
	}
	// Compare the decimal spellings so 0.07 / 0.01 is exact.
	return decimalMultiple(value, divisor)
}

func decimalMultiple(value, divisor float64) bool {
	vs := strconv.FormatFloat(math.Abs(value), 'g', -1, 64)
	ds := strconv.FormatFloat(math.Abs(divisor), 'g', -1, 64)
	vm, ve := decimalParts(vs)
	dm, de := decimalParts(ds)
	v, d := big.NewInt(vm), big.NewInt(dm)
	if ve >= de {
		v.Mul(v, intPow10(ve-de))
	} else {
		d.Mul(d, intPow10(de-ve))
	}
	return new(big.Int).Rem(v, d).Sign() == 0
}

func decimalParts(s string) (int64, int) {
	mantissa, exp := s, 0
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		mantissa = s[:i]
		exp, _ = strconv.Atoi(s[i+1:])
	}
	point := strings.IndexByte(mantissa, '.')
	fraction := 0
	if point >= 0 {
		fraction = len(mantissa) - point - 1
		mantissa = mantissa[:point] + mantissa[point+1:]
	}
	n, _ := strconv.ParseInt(mantissa, 10, 64)
	return n, exp - fraction
}

func intPow10(n int) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
}

var (
	piDurationRE        = regexp.MustCompile(`^P((\d+Y(\d+M(\d+D)?)?|\d+M(\d+D)?|\d+D)(T(\d+H(\d+M(\d+S)?)?|\d+M(\d+S)?|\d+S))?|T(\d+H(\d+M(\d+S)?)?|\d+M(\d+S)?|\d+S)|\d+W)$`)
	piRelativePointerRE = regexp.MustCompile(`^(?:0|[1-9][0-9]*)(?:#|(?:/(?:[^~/]|~0|~1)*)*)$`)
	piUUIDRE            = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	piTimeRE            = regexp.MustCompile(`^(\d\d):(\d\d):(\d\d)(?:\.\d+)?(?:([Zz])|([+-])(\d\d):(\d\d))?$`)
)

func piFormatValid(name, value string) bool {
	switch name {
	case "email":
		return piEmailRE.MatchString(value)
	case "idn-email":
		// The reference tests the whole address with one regex
		// (typebox/idn_email.ts), whose domain part is a per-label length and
		// hyphen rule. It is NOT validIDNLabel: the xn-- reservation does not
		// apply there, so "a@xn--abc" is valid. Go has no lookbehind, so the
		// label's trailing-hyphen guard is spelled as a required last character.
		return piIDNEmailRE.MatchString(norm.NFC.String(value))
	case "uri":
		return piURIRE.MatchString(value)
	case "url":
		// URL.canParse follows the WHATWG parser, not RFC 3986: a non-special
		// scheme needs no host, a space in the path is encoded rather than
		// rejected, and an IDN host is punycoded. validURIText would reject all
		// three, so the url check is absoluteURL alone.
		return absoluteURL(value)
	case "uri-reference":
		// The reference tests the whole value against the RFC 3986 grammar
		// (typebox/uri_reference.ts); a character-class check accepted a bare
		// quote, semicolon or comma, which that grammar excludes.
		return piURIReferenceRE.MatchString(value)
	case "iri":
		return validURIText(value, true) && absoluteURI(value)
	case "iri-reference":
		return validURIText(value, true)
	case "hostname":
		return validHostname(value)
	case "idn-hostname":
		return validIDNLabel(value)
	case "ipv4":
		ip := net.ParseIP(value)
		return ip != nil && ip.To4() != nil && !strings.Contains(value, ":")
	case "ipv6":
		// The reference matches an RFC 2373 text form (typebox/ipv6.ts), which
		// includes a trailing embedded IPv4 address, so "::ffff:1.2.3.4" is IPv6.
		// net.ParseIP reports To4() != nil for that form, which is why it cannot
		// stand in for the reference's regex.
		return piIPv6RE.MatchString(value)
	case "uuid":
		return piUUIDRE.MatchString(value)
	case "date":
		return validDate(value)
	case "date-time":
		// typebox splits on /T/i and wants two parts; a second T lands in the
		// time half, which validTime rejects.
		separator := strings.IndexAny(value, "Tt")
		return separator >= 0 && validDate(value[:separator]) && validTime(value[separator+1:])
	case "time":
		return validTime(value)
	case "duration":
		return piDurationRE.MatchString(value)
	case "regex":
		_, err := regexp.Compile(value)
		return err == nil
	case "json-pointer":
		return validJSONPointer(value)
	case "json-pointer-uri-fragment":
		return strings.HasPrefix(value, "#") && validJSONPointer(strings.TrimPrefix(value, "#"))
	case "relative-json-pointer":
		return piRelativePointerRE.MatchString(value)
	case "uri-template":
		return validURITemplate(value)
	default:
		return true
	}
}

func validURIText(value string, allowUnicode bool) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c <= 0x20 || c == 0x7f || c == '<' || c == '>' || c == '^' || c == '`' || c == '{' || c == '|' || c == '}' || c == '\\' {
			return false
		}
		if c == '%' {
			if i+2 >= len(value) || !isHex(value[i+1]) || !isHex(value[i+2]) {
				return false
			}
			i += 2
			continue
		}
		if c >= 0x80 && !allowUnicode {
			return false
		}
	}
	return !allowUnicode || utf8.ValidString(value)
}

func absoluteURI(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme != ""
}

// absoluteURL mirrors URL.canParse for the cases the reference format accepts:
// an absolute URL with a scheme, where the WHATWG special schemes (http, https,
// ws, wss, ftp) require a host and the rest (mailto, urn, file, any custom
// scheme) do not.
func absoluteURL(value string) bool {
	value = whatwgurl.StripWhitespace(value)
	schemeEnd := strings.IndexByte(value, ':')
	if schemeEnd <= 0 {
		return false
	}
	scheme := strings.ToLower(value[:schemeEnd])
	special := false
	switch scheme {
	case "http", "https", "ws", "wss", "ftp":
		special = true
		// WHATWG treats backslashes as slashes in special-scheme URLs.
		value = value[:schemeEnd+1] + strings.ReplaceAll(value[schemeEnd+1:], "\\", "/")
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme == "" {
		return false
	}
	if !special {
		return true
	}
	if u.Host != "" {
		return absoluteURLHostValid(u)
	}
	// WHATWG special schemes accept omitted or extra slashes after the colon
	// (http:example.com, http:/example.com, http:///example.com).
	rest := strings.TrimLeft(value[schemeEnd+1:], "/")
	if rest == "" {
		return false
	}
	mapped, err := url.Parse(scheme + "://" + rest)
	return err == nil && absoluteURLHostValid(mapped)
}

func absoluteURLHostValid(u *url.URL) bool {
	if u.Host == "" {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 0 || n > 65535 {
			return false
		}
	}
	return true
}

func validIDNLabel(value string) bool {
	// The reference rejects a trailing dot (an empty final label).
	if value == "" || len(value) > 253 {
		return false
	}
	for label := range strings.SplitSeq(normalizeIDNHostname(value), ".") {
		// IsValidLabelLength (idn-hostname.ts:36) counts UTF-16 code units, and
		// ExceedsMaxALabelLength (label/unicode.ts:44) also bounds the
		// "xn--" + punycode form of a non-ASCII label at 63 octets.
		if label == "" || JSLength(label) > 63 || exceedsMaxALabelLength(label) {
			return false
		}
		runes := []rune(label)
		if runes[0] == '-' || runes[len(runes)-1] == '-' {
			return false
		}
		// RFC 5891 4.2.3.2: the 3rd and 4th codepoints may not both be hyphens,
		// which reserves the "xn--" ACE prefix (label/unicode.ts:55).
		if len(runes) >= 4 && runes[2] == '-' && runes[3] == '-' {
			return false
		}
		for _, r := range runes {
			if r != '-' && !unicode.IsLetter(r) && !unicode.IsNumber(r) {
				return false
			}
		}
	}
	return true
}

// exceedsMaxALabelLength ports ExceedsMaxALabelLength (label/unicode.ts:44):
// RFC 5890 2.3.2.1 limits an A-label to 63 octets, and only a label with a
// non-ASCII character has one.
func exceedsMaxALabelLength(label string) bool {
	for index := range len(label) {
		if label[index] >= utf8.RuneSelf {
			return len(punycodeEncode(label))+len("xn--") > 63
		}
	}
	return false
}

// Punycode parameters (RFC 3492 5; idna/format/puny.ts:34).
const (
	punycodeBase        = 36
	punycodeTMin        = 1
	punycodeTMax        = 26
	punycodeSkew        = 38
	punycodeDamp        = 700
	punycodeInitialBias = 72
	punycodeInitialN    = 128
)

// punycodeAdapt ports Adapt (idna/format/puny.ts:57).
func punycodeAdapt(delta, numPoints int, firstTime bool) int {
	if firstTime {
		delta /= punycodeDamp
	} else {
		delta >>= 1
	}
	delta += delta / numPoints
	k := 0
	for delta > ((punycodeBase-punycodeTMin)*punycodeTMax)>>1 {
		delta /= punycodeBase - punycodeTMin
		k += punycodeBase
	}
	return k + ((punycodeBase-punycodeTMin+1)*delta)/(delta+punycodeSkew)
}

// punycodeDigit ports DigitToChar (idna/format/puny.ts:116).
func punycodeDigit(digit int) byte {
	if digit < 26 {
		return byte(digit + 'a')
	}
	return byte(digit - 26 + '0')
}

// PunycodeEncode exposes punycodeEncode for callers outside this package that
// need an A-label, such as the OAuth server-URL canonicalizer.
func PunycodeEncode(input string) string { return punycodeEncode(input) }

// punycodeEncode ports Encode (idna/format/puny.ts:128): the payload after the
// "xn--" prefix. The reference uses it only for its length, so overflow, which
// RFC 3492 reports, cannot arise for a label short enough to reach it.
func punycodeEncode(input string) string {
	codePoints := []rune(input)
	var result []byte
	for _, r := range codePoints {
		if r < utf8.RuneSelf {
			result = append(result, byte(r))
		}
	}
	basicLength := len(result)
	if basicLength > 0 {
		result = append(result, '-')
	}
	n, delta, bias, handled := punycodeInitialN, 0, punycodeInitialBias, basicLength
	for handled < len(codePoints) {
		m := math.MaxInt
		for _, r := range codePoints {
			if int(r) >= n && int(r) < m {
				m = int(r)
			}
		}
		delta += (m - n) * (handled + 1)
		n = m
		for _, r := range codePoints {
			if int(r) < n {
				delta++
			}
			if int(r) == n {
				q := delta
				for k := punycodeBase; ; k += punycodeBase {
					t := k - bias
					if k <= bias {
						t = punycodeTMin
					} else if k >= bias+punycodeTMax {
						t = punycodeTMax
					}
					if q < t {
						break
					}
					result = append(result, punycodeDigit(t+(q-t)%(punycodeBase-t)))
					q = (q - t) / (punycodeBase - t)
				}
				result = append(result, punycodeDigit(q))
				bias = punycodeAdapt(delta, handled+1, handled == basicLength)
				delta = 0
				handled++
			}
		}
		delta++
		n++
	}
	return string(result)
}

// normalizeIDNHostname ports NormalizeHostname (idn-hostname.ts:58): fullwidth
// forms map to ASCII, NFC composes, the IDNA IGNORED-MAPPING codepoints are
// dropped, and the full-stop variants become an ASCII dot.
func normalizeIDNHostname(value string) string {
	mapped := make([]rune, 0, len(value))
	for _, r := range value {
		switch {
		case r >= 0xff01 && r <= 0xff5e:
			mapped = append(mapped, r-0xfee0)
		case r == 0x00ad || r == 0x034f || (r >= 0x180b && r <= 0x180d) || r == 0x200b ||
			(r >= 0xfe00 && r <= 0xfe0f) || (r >= 0xe0100 && r <= 0xe01ef):
			// Dropped by the reference's IGNORED-MAPPING pass.
		case r == 0x3002 || r == 0xff0e || r == 0xff61:
			mapped = append(mapped, '.')
		default:
			mapped = append(mapped, r)
		}
	}
	return norm.NFC.String(string(mapped))
}

func validDate(value string) bool {
	parts := strings.Split(value, "-")
	if len(parts) != 3 || len(parts[0]) != 4 || len(parts[1]) != 2 || len(parts[2]) != 2 {
		return false
	}
	// The reference matches ^(\d\d\d\d)-(\d\d)-(\d\d)$ before parsing, so a
	// sign (which Atoi would accept) is not part of any field.
	for _, part := range parts {
		for index := range len(part) {
			if part[index] < '0' || part[index] > '9' {
				return false
			}
		}
	}
	year, e1 := strconv.Atoi(parts[0])
	month, e2 := strconv.Atoi(parts[1])
	day, e3 := strconv.Atoi(parts[2])
	if e1 != nil || e2 != nil || e3 != nil || month < 1 || month > 12 || day < 1 {
		return false
	}
	days := []int{0, 31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
	if month == 2 && (year%4 == 0 && (year%100 != 0 || year%400 == 0)) {
		return day <= 29
	}
	return day <= days[month]
}

func validTime(value string) bool {
	m := piTimeRE.FindStringSubmatch(value)
	if m == nil || (m[4] == "" && m[5] == "") {
		return false
	}
	hour, _ := strconv.Atoi(m[1])
	minute, _ := strconv.Atoi(m[2])
	second, _ := strconv.Atoi(m[3])
	if hour > 23 || minute > 59 || second > 60 {
		return false
	}
	if m[5] != "" {
		tzHour, _ := strconv.Atoi(m[6])
		tzMinute, _ := strconv.Atoi(m[7])
		if tzHour > 23 || tzMinute > 59 {
			return false
		}
	}
	if second < 60 {
		return true
	}
	sign := 1
	if m[5] == "-" {
		sign = -1
	}
	tzHour, _ := strconv.Atoi(m[6])
	tzMinute, _ := strconv.Atoi(m[7])
	total := hour*60 + minute - sign*(tzHour*60+tzMinute)
	return ((total%1440)+1440)%1440 == 1439
}

// piURITemplateRE is the RFC 6570 template grammar, compiled once.
var piURITemplateRE = regexp.MustCompile(`(?i)^(?:(?:[^\x00-\x20"<>%\\^` + "`" + `{|}\x7f]|%[0-9a-f]{2})|\{[+#./;?&=,!@|]?(?:[a-z0-9_]|%[0-9a-f]{2})+(?:\.(?:[a-z0-9_]|%[0-9a-f]{2})+)*(?::[1-9]\d{0,3}|\*)?(?:,(?:[a-z0-9_]|%[0-9a-f]{2})+(?:\.(?:[a-z0-9_]|%[0-9a-f]{2})+)*(?::[1-9]\d{0,3}|\*)?)*\})*$`)

func validURITemplate(value string) bool {
	for i := range len(value) {
		if value[i] <= 0x20 || value[i] == 0x7f || value[i] == '"' || value[i] == '<' || value[i] == '>' || value[i] == '\\' || value[i] == '^' || value[i] == '`' || value[i] == '|' {
			return false
		}
	}
	return piURITemplateRE.MatchString(value)
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func validHostname(value string) bool {
	if len(value) == 0 || len(value) > 253 {
		return false
	}
	for label := range strings.SplitSeq(value, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return true
}

// validJSONPointer reports whether value is an RFC 6901 JSON Pointer; the
// empty pointer (the whole document) is valid.
func validJSONPointer(value string) bool {
	if value == "" {
		return true
	}
	if !strings.HasPrefix(value, "/") {
		return false
	}
	for part := range strings.SplitSeq(value[1:], "/") {
		for i := range len(part) {
			if part[i] == '~' && (i+1 >= len(part) || (part[i+1] != '0' && part[i+1] != '1')) {
				return false
			}
		}
	}
	return true
}

func svProp(v *schemaValue, key string) *schemaValue {
	if v == nil || v.Object == nil {
		return nil
	}
	got, _ := v.Object.get(key)
	return got
}

func svString(v *schemaValue, key string) string {
	got := svProp(v, key)
	if got != nil && got.IsString {
		return got.String
	}
	return ""
}

// svBool reports whether key holds the boolean true.
func svBool(v *schemaValue, key string) bool {
	got := svProp(v, key)
	return got != nil && got.IsBool && got.Bool
}

func svInt(v *schemaValue, key string) *int {
	got := svProp(v, key)
	if got == nil || !got.IsNumber || !isFiniteJSONNumber(got.Number) || got.Number != math.Trunc(got.Number) {
		return nil
	}
	// A JSON integer above int64 max is a float64 that rounds to 2^63, and a
	// direct int conversion of that overflows to MinInt64: a schema with
	// maxContains 9223372036854775807 reported "between 1 and
	// -9223372036854775808". Saturate at the bounds instead, the coercion the
	// rest of the module uses for a JavaScript number.
	saturated := jsnum.ToInt64(got.Number)
	if int64(int(saturated)) != saturated {
		// A 32-bit int target cannot hold the value either.
		return nil
	}
	value := int(saturated)
	return &value
}

func svFloat(v *schemaValue, key string) *float64 {
	got := svProp(v, key)
	if got == nil || !got.IsNumber {
		return nil
	}
	value := got.Number
	return &value
}

func valueAtPointer(root *schemaValue, pointer string) *schemaValue {
	if pointer == "" {
		return root
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil
	}
	current := root
	for raw := range strings.SplitSeq(pointer[1:], "/") {
		key := strings.ReplaceAll(strings.ReplaceAll(raw, "~1", "/"), "~0", "~")
		if current == nil {
			return nil
		}
		if current.Object != nil {
			next, ok := current.Object.get(key)
			if !ok {
				return nil
			}
			current = next
			continue
		}
		if current.IsArray {
			if key == "length" {
				return &schemaValue{Number: float64(len(current.Array)), IsNumber: true}
			}
			if !isPiArrayIndex(key) {
				return nil
			}
			index, err := strconv.Atoi(key)
			if err != nil || index < 0 || index >= len(current.Array) {
				return nil
			}
			current = current.Array[index]
			continue
		}
		return nil
	}
	return current
}

func isPiArrayIndex(key string) bool {
	if key == "" || (len(key) > 1 && key[0] == '0') {
		return false
	}
	for i := range len(key) {
		if key[i] < '0' || key[i] > '9' {
			return false
		}
	}
	return true
}

func escapeJSONPointer(key string) string {
	return strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

// piIPv6RE is typebox/ipv6.ts IsIPv6's regex, verbatim.
var piIPv6RE = regexp.MustCompile(`(?i)^(?:(?:(?:[0-9a-f]{1,4}:){6}|::(?:[0-9a-f]{1,4}:){5}|(?:[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:){4}|(?:(?:[0-9a-f]{1,4}:)?[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:){3}|(?:(?:[0-9a-f]{1,4}:){0,2}[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:){2}|(?:(?:[0-9a-f]{1,4}:){0,3}[0-9a-f]{1,4})?::[0-9a-f]{1,4}:|(?:(?:[0-9a-f]{1,4}:){0,4}[0-9a-f]{1,4})?::)(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.){3}(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d))|(?:(?:[0-9a-f]{1,4}:){0,5}[0-9a-f]{1,4})?::[0-9a-f]{1,4}|(?:(?:[0-9a-f]{1,4}:){0,6}[0-9a-f]{1,4})?::)$`)

// piEmailRE is typebox/email.ts IsEmail's regex, case-insensitive as its /i
// flag specifies.
var piEmailRE = regexp.MustCompile("(?i)^(?:[a-z0-9!#$%&'*+/=?^_`{|}~-]+(?:\\.[a-z0-9!#$%&'*+/=?^_`{|}~-]+)*|\"(?:[^\"\\\\]|\\\\[\\x20-\\x7e])*\")@(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*|\\[(?:IPv6:[a-f0-9:]+|(?:25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])(?:\\.(?:25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])){3})\\])$")

// piIDNEmailRE is typebox/idn_email.ts IsIdnEmail's regex, with \u{...} written
// as \x{...} and the `(?<!-)` label guard spelled as a final character class.
var piIDNEmailRE = regexp.MustCompile("^(?:[A-Za-z0-9!#$%&'*+/=?^_`{|}~\\x{0080}-\\x{10FFFF}-]+(?:\\.[A-Za-z0-9!#$%&'*+/=?^_`{|}~\\x{0080}-\\x{10FFFF}-]+)*|\"(?:[^\"\\\\]|\\\\.)*\")@[\\p{L}\\p{N}](?:[\\p{L}\\p{N}-]{0,61}[\\p{L}\\p{N}])?(?:\\.[\\p{L}\\p{N}](?:[\\p{L}\\p{N}-]{0,61}[\\p{L}\\p{N}])?)*$")

// piURIRE is typebox/uri.ts IsUri's regex (RFC 3986), verbatim.
var piURIRE = regexp.MustCompile(`(?i)^[a-z][a-z0-9+\-.]*:(?:\/\/(?:(?:[-a-z0-9._~!$&'()*+,;=:]|%[0-9a-f]{2})*@)?(?:\[(?:(?:(?:[0-9a-f]{1,4}:){6}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|::(?:[0-9a-f]{1,4}:){5}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:){4}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,1}[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:){3}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,2}[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:){2}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,3}[0-9a-f]{1,4})?::[0-9a-f]{1,4}:(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,4}[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,5}[0-9a-f]{1,4})?::[0-9a-f]{1,4}|(?:(?:[0-9a-f]{1,4}:){0,6}[0-9a-f]{1,4})?::)|v[0-9a-f]+\.[-a-z0-9._~!$&'()*+,;=:]+)\]|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])|(?:[-a-z0-9._~!$&'()*+,;=]|%[0-9a-f]{2})*)(?::[0-9]*)?(?:\/(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})*)*|\/(?:(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})+(?:\/(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})*)*)?|(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})+(?:\/(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})*)*)?(?:\?(?:[-a-z0-9._~!$&'()*+,;=:@/?]|%[0-9a-f]{2})*)?(?:#(?:[-a-z0-9._~!$&'()*+,;=:@/?]|%[0-9a-f]{2})*)?$`)

// piURIReferenceRE is typebox/uri_reference.ts IsUriReference's regex (RFC 3986),
// with \d written as [0-9] and the source's /i flag as (?i).
var piURIReferenceRE = regexp.MustCompile(`(?i)^(?:[a-z][a-z0-9+\-.]*:(?:\/\/(?:(?:[-a-z0-9._~!$&'()*+,;=:]|%[0-9a-f]{2})*@)?(?:\[(?:(?:(?:[0-9a-f]{1,4}:){6}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|::(?:[0-9a-f]{1,4}:){5}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:){4}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,1}[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:){3}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,2}[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:){2}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,3}[0-9a-f]{1,4})?::[0-9a-f]{1,4}:(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,4}[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,5}[0-9a-f]{1,4})?::[0-9a-f]{1,4}|(?:(?:[0-9a-f]{1,4}:){0,6}[0-9a-f]{1,4})?::)|v[0-9a-f]+\.[-a-z0-9._~!$&'()*+,;=:]+)\]|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])|(?:[-a-z0-9._~!$&'()*+,;=]|%[0-9a-f]{2})*)(?::[0-9]*)?(?:\/(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})*)*|\/(?:(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})+(?:\/(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})*)*)?|(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})+(?:\/(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})*)*)?|(?:\/\/(?:(?:[-a-z0-9._~!$&'()*+,;=:]|%[0-9a-f]{2})*@)?(?:\[(?:(?:(?:[0-9a-f]{1,4}:){6}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|::(?:[0-9a-f]{1,4}:){5}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:){4}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,1}[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:){3}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,2}[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:){2}(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,3}[0-9a-f]{1,4})?::[0-9a-f]{1,4}:(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,4}[0-9a-f]{1,4})?::(?:[0-9a-f]{1,4}:[0-9a-f]{1,4}|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[0-9a-f]{1,4}:){0,5}[0-9a-f]{1,4})?::[0-9a-f]{1,4}|(?:(?:[0-9a-f]{1,4}:){0,6}[0-9a-f]{1,4})?::)|v[0-9a-f]+\.[-a-z0-9._~!$&'()*+,;=:]+)\]|(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])|(?:[-a-z0-9._~!$&'()*+,;=]|%[0-9a-f]{2})*)(?::[0-9]*)?(?:\/(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})*)*|\/(?:(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})+(?:\/(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})*)*)?|(?:[-a-z0-9._~!$&'()*+,;=@]|%[0-9a-f]{2})+(?:\/(?:[-a-z0-9._~!$&'()*+,;=:@]|%[0-9a-f]{2})*)*)?)(?:\?(?:[-a-z0-9._~!$&'()*+,;=:@/?]|%[0-9a-f]{2})*)?(?:#(?:[-a-z0-9._~!$&'()*+,;=:@/?]|%[0-9a-f]{2})*)?$`)
