package highlight

import (
	"errors"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Mode is a highlight.js mode definition. Language files build these; the
// compiler turns them into compiledMode.
type Mode struct {
	ClassName string
	// NoClassName marks a variant that upstream declares with
	// `className: ""` or `className: null`. Go cannot tell that from an omitted
	// field, and expandOrCloneMode would otherwise give the variant its
	// wrapper's class: python's empty-parameter variant rendered an empty
	// `hljs-params` span.
	NoClassName    bool
	Begin          string
	End            string
	BeginKeywords  string
	EndSameAsBegin bool
	EndsParent     bool
	EndsWithParent bool
	ExcludeBegin   bool
	ExcludeEnd     bool
	ReturnBegin    bool
	ReturnEnd      bool
	Skip           bool
	Illegal        string
	Match          string
	Keywords       Keywords
	Lexemes        string
	Contains       []*Mode
	Variants       []*Mode
	Starts         *Mode
	SubLanguage    []string
	Relevance      int
	HasRelevance   bool

	OnBegin func(m *match, resp *Response)
	OnEnd   func(m *match, resp *Response)
	// EndRetryOnIgnore makes an ignored end match advance one code unit instead
	// of the whole lexeme. It models a trailing lookahead in the reference's end
	// pattern: the reference matcher rejects that position and retries at the
	// next code unit, so an overlapping end can still match. Other OnEnd guards
	// (endSameAsBegin) skip the whole lexeme.
	EndRetryOnIgnore bool

	// BeginNotFollowedBy and BeginFollowedBy lift a trailing `(?!...)` or
	// `(?=...)` lookahead (which RE2 cannot express) into a guard on the text
	// after the begin. The reference's `begin: 'x(?=y)'` becomes
	// `Begin: "x", BeginFollowedBy: "y"`.
	BeginNotFollowedBy string
	BeginFollowedBy    string

	// ManualBegin replaces the compiled begin regex with a Go matcher for rules
	// RE2 cannot express (backreferences). It returns the end offset, starting at
	// pos. ManualFirst is the byte such a match must start with.
	ManualBegin func(s string, pos int) (end int, ok bool)
	ManualFirst string
	// ManualLineStart marks a ManualBegin that matches only at a line start
	// (the reference's begin starts with `^`); it is tried at line starts
	// instead of at every ManualFirst byte.
	ManualLineStart bool

	// ManualIllegal replaces the compiled illegal regex the same way, for an
	// illegal with a lookahead (`#(?!!)`): RE2 would have to consume the
	// guarded character, which then could not begin a string or comment.
	// ManualIllegalFirst is the byte such a match must start with.
	ManualIllegal      func(s string, pos int) (end int, ok bool)
	ManualIllegalFirst string

	beforeBegin func(m *match, resp *Response)

	cachedVariants []*Mode
}

// Keywords maps a className to a space-separated word list whose entries may
// carry a `|relevance` suffix. The special key "$pattern" is the keyword
// scanner pattern.
type Keywords map[string]string

// Language is a mode plus registration metadata.
type Language struct {
	Name              string
	Aliases           []string
	CaseInsensitive   bool
	DisableAutodetect bool
	// SupersetOf names the language this one extends; auto-detection prefers
	// the base language when the two tie (core.js highlightAuto).
	SupersetOf       string
	ClassNameAliases map[string]string
	Mode
}

// Self is the `contains: ['self']` sentinel.
var Self = &Mode{}

// Variant returns a copy of base with override applied, for mode.variants.
// When base itself has variants each one is copied with the same override, so
// inherit(STRINGS, {className: 'meta-string'}) keeps the string rules and only
// changes their class.
func Variant(base *Mode, override func(*Mode)) *Mode {
	c := cloneMode(base)
	override(c)
	if len(base.Variants) > 0 {
		variants := make([]*Mode, len(base.Variants))
		for i, v := range base.Variants {
			nv := cloneMode(v)
			override(nv)
			variants[i] = nv
		}
		c.Variants = variants
	}
	return c
}

// Zero returns a mode with an explicit relevance of 0.
func Zero(m Mode) *Mode {
	m.Relevance = 0
	m.HasRelevance = true
	return &m
}

type keywordData struct {
	className string
	relevance float64
}

type compiledMode struct {
	className      string
	relevance      int
	skip           bool
	excludeBegin   bool
	excludeEnd     bool
	returnBegin    bool
	returnEnd      bool
	endSameAsBegin bool
	endsParent     bool
	endsWithParent bool

	keywords         map[string]keywordData
	keywordPatternRe *patternRegexp
	// keywordWord is set when the keyword pattern is the default `\w+`, which
	// can be scanned without the regexp engine (and its per-call allocation).
	keywordWord bool
	beginSource string
	endRe       *patternRegexp
	// endExact is endRe for the exact walk (D523), or nil; endSource is the
	// source both were compiled from.
	endExact      *exactNode
	endSource     string
	illegalRe     *patternRegexp
	illegalSource string
	terminatorEnd string
	contains      []*compiledMode
	starts        *compiledMode
	matcher       *resumableMultiRegex
	illegalBatch  *ignoredIllegalBatch
	subLanguage   []string

	beforeBegin      func(m *match, resp *Response)
	onBegin          func(m *match, resp *Response)
	onEnd            func(m *match, resp *Response)
	endRetryOnIgnore bool

	manualBegin     func(s string, pos int) (end int, ok bool)
	manualFirst     string
	manualLineStart bool
	manual          bool

	manualIllegal      func(s string, pos int) (end int, ok bool)
	manualIllegalFirst string

	// keepGroups is set when a callback may read the match's capture groups, so
	// the inner groups must survive into the compiled matcher. Most rules only
	// need the wrapper group that identifies the rule.
	keepGroups bool
}

// Response is highlight.js's Response: callbacks can ignore the match.
type Response struct {
	data           map[string]string
	isMatchIgnored bool
}

// IgnoreMatch tells the engine not to apply the current rule.
func (r *Response) IgnoreMatch() { r.isMatchIgnored = true }

// setData is the reference's `response.data[key] = value`. Only
// END_SAME_AS_BEGIN writes it, so the map starts nil rather than costing one
// allocation per mode entry (D560).
func (r *Response) setData(key, value string) {
	if r.data == nil {
		r.data = map[string]string{}
	}
	r.data[key] = value
}

type compiler struct {
	language *Language
	compiled map[*Mode]*compiledMode
	// endGroups is set when some mode of the language has an OnEnd callback.
	// highlight.js's endOfMode calls a mode's on:end with the end match that
	// reached it, which for a mode that ends with its parent includes a
	// descendant's, so only then can an end rule's capture groups be read.
	endGroups bool
}

func (c *compiler) langRe(src string) (*patternRegexp, error) {
	flags := "m"
	if c.language.CaseInsensitive {
		flags += "i"
	}
	return compilePattern(src, flags)
}

func (c *compiler) compileMode(mode *Mode, parent *compiledMode) (*compiledMode, error) {
	// The reference sets isCompiled before compiling `contains`, so a language
	// may reference itself (JSON's value container holds its own object and
	// array modes). Memoising the in-progress compile keeps that graph finite.
	if existing, ok := c.compiled[mode]; ok {
		return existing, nil
	}
	if mode.BeginFollowedBy != "" || mode.BeginNotFollowedBy != "" {
		// Anchored, so a failing guard does not search the rest of the input.
		followedRe, followedErr := c.langRe(`\A(?:` + mode.BeginFollowedBy + `)`)
		notFollowedRe, notFollowedErr := c.langRe(`\A(?:` + mode.BeginNotFollowedBy + `)`)
		if followedErr != nil {
			return nil, followedErr
		}
		if notFollowedErr != nil {
			return nil, notFollowedErr
		}
		previous := mode.beforeBegin
		mode.beforeBegin = func(m *match, resp *Response) {
			if previous != nil {
				previous(m, resp)
				if resp.isMatchIgnored {
					return
				}
			}
			rest := m.input[m.index+len(m.lexeme):]
			if mode.BeginFollowedBy != "" && !followedRe.MatchStringWS(rest, m.jsLines) {
				resp.IgnoreMatch()
				return
			}
			if mode.BeginNotFollowedBy != "" && notFollowedRe.MatchStringWS(rest, m.jsLines) {
				resp.IgnoreMatch()
			}
		}
	}
	cmode := &compiledMode{
		className:        mode.ClassName,
		skip:             mode.Skip,
		excludeBegin:     mode.ExcludeBegin,
		excludeEnd:       mode.ExcludeEnd,
		returnBegin:      mode.ReturnBegin,
		returnEnd:        mode.ReturnEnd,
		endSameAsBegin:   mode.EndSameAsBegin,
		endsParent:       mode.EndsParent,
		endsWithParent:   mode.EndsWithParent,
		beforeBegin:      mode.beforeBegin,
		onBegin:          mode.OnBegin,
		onEnd:            mode.OnEnd,
		endRetryOnIgnore: mode.EndRetryOnIgnore,
		subLanguage:      mode.SubLanguage,
		keepGroups:       mode.OnBegin != nil || mode.OnEnd != nil,
	}
	c.compiled[mode] = cmode

	if mode.Match != "" {
		if mode.Begin != "" || mode.End != "" {
			return nil, errors.New("highlight: begin & end are not supported with match")
		}
		mode.Begin = mode.Match
	}

	// beginKeywords syntactic sugar.
	if parent != nil && mode.BeginKeywords != "" {
		words := strings.Split(mode.BeginKeywords, " ")
		// JavaScript's `(?=\b|\s)` lookahead backtracks to a longer alternative
		// when the boundary after a shorter prefix fails (clojure's `def` vs
		// `defn`, gams' `set` vs `sets`); RE2's leftmost-first alternation does
		// not, so try the longest word first.
		sort.SliceStable(words, func(i, j int) bool { return len(words[i]) > len(words[j]) })
		mode.Begin = `\b(` + strings.Join(words, "|") + `)`
		preceding := mode.beforeBegin
		mode.beforeBegin = func(m *match, resp *Response) {
			if preceding != nil {
				preceding(m, resp)
				if resp.isMatchIgnored {
					return
				}
			}
			if m.index > 0 && m.input[m.index-1] == '.' {
				resp.IgnoreMatch()
				return
			}
			// The reference's `(?!\.)(?=\b|\s)` suffix: after the match the next
			// character must be absent or a non-word character other than `.`.
			next := m.index + len(m.lexeme)
			if next < len(m.input) {
				b := m.input[next]
				if b == '.' || isWordByte(b) {
					resp.IgnoreMatch()
				}
			}
		}
		cmode.beforeBegin = mode.beforeBegin
		if mode.Keywords == nil {
			mode.Keywords = Keywords{"keyword": mode.BeginKeywords}
		}
		if !mode.HasRelevance {
			mode.Relevance = 0
			mode.HasRelevance = true
		}
		mode.BeginKeywords = ""
	}

	if mode.HasRelevance {
		cmode.relevance = mode.Relevance
	} else {
		cmode.relevance = 1
	}

	keywordPattern := ""
	if mode.Keywords != nil {
		keywordPattern = mode.Keywords["$pattern"]
		delete(mode.Keywords, "$pattern")
		cmode.keywords = compileKeywords(mode.Keywords, c.language.CaseInsensitive)
	}
	if mode.Lexemes != "" && keywordPattern != "" {
		return nil, errors.New("highlight: prefer keywords.$pattern to mode.lexemes")
	}
	if keywordPattern == "" {
		keywordPattern = mode.Lexemes
	}
	if keywordPattern == "" {
		keywordPattern = `\w+`
	}
	re, err := c.langRe(keywordPattern)
	if err != nil {
		return nil, err
	}
	cmode.keywordPatternRe = re
	cmode.keywordWord = keywordPattern == `\w+`

	if mode.ManualBegin != nil {
		cmode.manual = true
		cmode.manualBegin = mode.ManualBegin
		cmode.manualFirst = mode.ManualFirst
		cmode.manualLineStart = mode.ManualLineStart
	}
	if parent != nil {
		if mode.Begin == "" && !cmode.manual {
			mode.Begin = `\B|\b`
		}
		if !cmode.manual {
			cmode.beginSource = mode.Begin
		}
		if mode.EndSameAsBegin {
			mode.End = mode.Begin
		}
		if mode.End == "" && !mode.EndsWithParent {
			mode.End = `\B|\b`
		}
		if mode.End != "" {
			endRe, err := c.langRe(mode.End)
			if err != nil {
				return nil, err
			}
			cmode.endRe = endRe
			cmode.endSource = mode.End
			cmode.endExact = exactProgram(parseExactPattern(preparePattern(encodeCodeUnitsString(mode.End)), c.language.CaseInsensitive))
		}
		cmode.terminatorEnd = mode.End
		if mode.EndsWithParent && parent.terminatorEnd != "" {
			if mode.End != "" {
				cmode.terminatorEnd += "|"
			}
			cmode.terminatorEnd += parent.terminatorEnd
		}
	}
	if mode.Illegal != "" {
		illegalRe, err := c.langRe(mode.Illegal)
		if err != nil {
			return nil, err
		}
		cmode.illegalRe = illegalRe
		cmode.illegalSource = mode.Illegal
	}
	cmode.manualIllegal = mode.ManualIllegal
	cmode.manualIllegalFirst = mode.ManualIllegalFirst

	contains := mode.Contains
	if contains == nil {
		contains = nil
	}
	expanded := make([]*Mode, 0, len(contains))
	for _, child := range contains {
		if child == Self {
			child = mode
		}
		expanded = append(expanded, expandOrCloneMode(child)...)
	}
	for _, child := range expanded {
		compiledChild, err := c.compileMode(child, cmode)
		if err != nil {
			return nil, err
		}
		cmode.contains = append(cmode.contains, compiledChild)
	}
	if mode.Starts != nil {
		compiledStarts, err := c.compileMode(mode.Starts, parent)
		if err != nil {
			return nil, err
		}
		cmode.starts = compiledStarts
	}
	cmode.matcher = c.buildModeRegex(cmode)
	cmode.illegalBatch = newIgnoredIllegalBatch(cmode)
	return cmode, nil
}

func (c *compiler) buildModeRegex(mode *compiledMode) *resumableMultiRegex {
	mm := &resumableMultiRegex{caseIgnore: c.language.CaseInsensitive}
	for _, term := range mode.contains {
		if term.manual {
			mm.addManual(term.manualBegin, term.manualFirst, term.manualLineStart, matchData{rule: term, typ: ruleBegin})
		} else {
			mm.addRule(term.beginSource, term.keepGroups, matchData{rule: term, typ: ruleBegin})
		}
	}
	if mode.terminatorEnd != "" {
		// endOfMode runs the mode's onEnd, then its parent's while the mode
		// ends with its parent, so only those can read the end match's
		// groups. A mode can be used under several parents, so any parent is
		// assumed to read them when the language has an OnEnd at all.
		keep := mode.onEnd != nil || (mode.endsWithParent && c.endGroups)
		mm.addRule(mode.terminatorEnd, keep, matchData{typ: ruleEnd})
	}
	if mode.illegalSource != "" {
		mm.addRule(mode.illegalSource, false, matchData{typ: ruleIllegal})
	} else if mode.manualIllegal != nil {
		mm.addManual(mode.manualIllegal, mode.manualIllegalFirst, false, matchData{typ: ruleIllegal})
	}
	return mm
}

func compileKeywords(raw Keywords, caseInsensitive bool) map[string]keywordData {
	out := map[string]keywordData{}
	var compileList func(className, words string) = func(className, words string) {
		for keyword := range strings.SplitSeq(words, " ") {
			if keyword == "" {
				continue
			}
			pair := strings.SplitN(keyword, "|", 2)
			word := pair[0]
			if caseInsensitive {
				word = strings.ToLower(word)
			}
			out[word] = keywordData{className: className, relevance: scoreForKeyword(pair...)}
		}
	}
	for _, className := range orderedKeywordClasses(raw) {
		compileList(className, raw[className])
	}
	return out
}

// keywordClassOrder is the order classes are applied when a word appears in
// more than one. The reference iterates the keyword object in insertion order
// and the last class wins; a Go map has no order, so list the common classes
// first (with built_in last, which is what TypeScript's KEYWORDS relies on for
// `void`) and sort the rest for determinism.
var keywordClassOrder = []string{"keyword", "literal", "built_in", "type", "title", "symbol", "meta"}

func orderedKeywordClasses(raw Keywords) []string {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, name := range keywordClassOrder {
		if _, ok := raw[name]; ok && !seen[name] {
			out = append(out, name)
			seen[name] = true
		}
	}
	rest := make([]string, 0, len(raw))
	for name := range raw {
		if !seen[name] {
			rest = append(rest, name)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

func scoreForKeyword(parts ...string) float64 {
	keyword := parts[0]
	if len(parts) > 1 && parts[1] != "" {
		// The reference numbers the suffix with Number(), so a fractional score
		// (erlang's `|1.5`) survives to the final Math.floor.
		if n, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64); err == nil {
			return n
		}
		return math.NaN()
	}
	if commonKeyword(keyword) {
		return 0
	}
	return 1
}

var commonKeywords = map[string]bool{
	"of": true, "and": true, "for": true, "in": true, "not": true,
	"or": true, "if": true, "then": true, "parent": true, "list": true, "value": true,
}

func commonKeyword(keyword string) bool { return commonKeywords[strings.ToLower(keyword)] }

func dependencyOnParent(mode *Mode) bool {
	if mode == nil {
		return false
	}
	return mode.EndsWithParent || dependencyOnParent(mode.Starts)
}

func expandOrCloneMode(mode *Mode) []*Mode {
	if len(mode.Variants) > 0 {
		if mode.cachedVariants == nil {
			// highlight.js expands raw variants through inherit(mode, variant), so a
			// variant keeps the wrapper's relevance and, when it declares none, its
			// class, contains, keywords and sub-language. Port entries use nil for
			// "not declared" (an explicit empty slice stays empty), which is what
			// makes the merge safe without tracking declarations.
			variants := make([]*Mode, len(mode.Variants))
			for i, variant := range mode.Variants {
				inherited := cloneMode(variant)
				changed := false
				if mode.HasRelevance && !variant.HasRelevance {
					inherited.HasRelevance = true
					inherited.Relevance = mode.Relevance
					changed = true
				}
				if !inherited.NoClassName && inherited.ClassName == "" && mode.ClassName != "" {
					inherited.ClassName = mode.ClassName
					changed = true
				}
				// inherit(mode, { variants: null }, variant) copies every wrapper
				// field the variant does not set; flags such as endsParent or skip
				// and the other rules (for example scheme's lambda parameter
				// endsParent, python's excluded params) must reach the variant.
				for _, pair := range []struct {
					wrapper, variant *bool
				}{
					{&mode.EndSameAsBegin, &inherited.EndSameAsBegin},
					{&mode.EndsParent, &inherited.EndsParent},
					{&mode.EndsWithParent, &inherited.EndsWithParent},
					{&mode.ExcludeBegin, &inherited.ExcludeBegin},
					{&mode.ExcludeEnd, &inherited.ExcludeEnd},
					{&mode.ReturnBegin, &inherited.ReturnBegin},
					{&mode.ReturnEnd, &inherited.ReturnEnd},
					{&mode.Skip, &inherited.Skip},
					{&mode.ManualLineStart, &inherited.ManualLineStart},
				} {
					if *pair.wrapper && !*pair.variant {
						*pair.variant = true
						changed = true
					}
				}
				for _, pair := range []struct {
					wrapper string
					variant *string
				}{
					{mode.Begin, &inherited.Begin},
					{mode.End, &inherited.End},
					{mode.BeginKeywords, &inherited.BeginKeywords},
					{mode.BeginFollowedBy, &inherited.BeginFollowedBy},
					{mode.BeginNotFollowedBy, &inherited.BeginNotFollowedBy},
					{mode.Illegal, &inherited.Illegal},
					{mode.Match, &inherited.Match},
					{mode.Lexemes, &inherited.Lexemes},
					{mode.ManualFirst, &inherited.ManualFirst},
					{mode.ManualIllegalFirst, &inherited.ManualIllegalFirst},
				} {
					if pair.wrapper != "" && *pair.variant == "" {
						*pair.variant = pair.wrapper
						changed = true
					}
				}
				for _, pair := range []struct {
					wrapper, variant *func(*match, *Response)
				}{
					{&mode.OnBegin, &inherited.OnBegin},
					{&mode.OnEnd, &inherited.OnEnd},
					{&mode.beforeBegin, &inherited.beforeBegin},
				} {
					if *pair.wrapper != nil && *pair.variant == nil {
						*pair.variant = *pair.wrapper
						changed = true
					}
				}
				if inherited.ManualBegin == nil && mode.ManualBegin != nil {
					inherited.ManualBegin = mode.ManualBegin
					changed = true
				}
				if inherited.ManualIllegal == nil && mode.ManualIllegal != nil {
					inherited.ManualIllegal = mode.ManualIllegal
					changed = true
				}
				if inherited.Starts == nil && mode.Starts != nil {
					inherited.Starts = cloneMode(mode.Starts)
					changed = true
				}
				if inherited.Contains == nil && mode.Contains != nil {
					inherited.Contains = mode.Contains
					changed = true
				}
				if inherited.Keywords == nil && mode.Keywords != nil {
					inherited.Keywords = mode.Keywords
					changed = true
				}
				if inherited.SubLanguage == nil && mode.SubLanguage != nil {
					inherited.SubLanguage = mode.SubLanguage
					changed = true
				}
				if !changed {
					variants[i] = variant
					continue
				}
				variants[i] = inherited
			}
			mode.cachedVariants = variants
		}
		return mode.cachedVariants
	}
	if dependencyOnParent(mode) {
		clone := cloneMode(mode)
		if mode.Starts != nil {
			clone.Starts = cloneMode(mode.Starts)
		}
		return []*Mode{clone}
	}
	return []*Mode{mode}
}

// cloneTree deep-clones a mode tree for one language's compilation.
func cloneTree(m *Mode, seen map[*Mode]*Mode) *Mode {
	if m == nil || m == Self {
		return m
	}
	if clone, ok := seen[m]; ok {
		return clone
	}
	clone := cloneMode(m)
	seen[m] = clone
	clone.Contains = nil
	for _, child := range m.Contains {
		clone.Contains = append(clone.Contains, cloneTree(child, seen))
	}
	if len(m.Variants) > 0 {
		clone.Variants = clone.Variants[:0]
		for _, v := range m.Variants {
			clone.Variants = append(clone.Variants, cloneTree(v, seen))
		}
	}
	if m.Starts != nil {
		clone.Starts = cloneTree(m.Starts, seen)
	}
	return clone
}

func cloneMode(m *Mode) *Mode {
	c := *m
	if m.Contains != nil {
		c.Contains = append([]*Mode(nil), m.Contains...)
	}
	if m.Variants != nil {
		c.Variants = append([]*Mode(nil), m.Variants...)
	}
	return &c
}

// stripCapturingGroups rewrites inner capturing groups to non-capturing ones.
// The wrapper group added when joining rules still identifies the rule, so only
// modes whose callbacks read groups keep their inner captures.
func stripCapturingGroups(src string) string {
	if !strings.Contains(src, "(") {
		return src
	}
	var b strings.Builder
	b.Grow(len(src))
	inClass := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '\\' && i+1 < len(src) {
			b.WriteByte(c)
			b.WriteByte(src[i+1])
			i++
			continue
		}
		if inClass {
			if c == ']' {
				inClass = false
			}
			b.WriteByte(c)
			continue
		}
		if c == '[' {
			inClass = true
			b.WriteByte(c)
			continue
		}
		if c == '(' {
			if i+1 < len(src) && src[i+1] == '?' {
				// A named group is capturing and must become non-capturing.
				// Both spellings exist: (?P<name>...) and (?<name>...) (D544).
				if rest, ok := strings.CutPrefix(src[i+2:], "P<"); ok {
					if end := strings.IndexByte(rest, '>'); end >= 0 {
						b.WriteString("(?:")
						i += 2 + len("P<") + end
						continue
					}
				} else if rest, ok := strings.CutPrefix(src[i+2:], "<"); ok {
					if end := strings.IndexByte(rest, '>'); end >= 0 {
						b.WriteString("(?:")
						i += 2 + len("<") + end
						continue
					}
				}
				b.WriteByte(c)
				continue
			}
			b.WriteString("(?:")
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// countCapturingGroups counts capturing groups syntactically, before the
// joined alternation is compiled.
func countCapturingGroups(src string) int {
	count := 0
	inClass := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '\\' {
			i++
			continue
		}
		if inClass {
			if c == ']' {
				inClass = false
			}
			continue
		}
		if c == '[' {
			inClass = true
			continue
		}
		if c == '(' {
			if i+1 < len(src) && src[i+1] == '?' {
				// Both named-group spellings capture (highlight.js counts by
				// executing the regex, so it makes no distinction).
				rest := src[i+2:]
				if _, ok := strings.CutPrefix(rest, "P<"); ok {
					count++
				} else if _, ok := strings.CutPrefix(rest, "<"); ok {
					count++
				}
				continue
			}
			count++
		}
	}
	return count
}

func isWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
