package highlight

import (
	"regexp/syntax"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The exact walk decides a dispatch rule without Go's regexp engine (D523).
// highlight.js 10.7.3 runs each rule as an alternative of one sticky regex;
// the port's per-byte dispatch runs the rules that can begin at a byte as one
// anchored submatcher. Most of those rules are literals, classes, alternations
// and repetitions, for which a backtracking walk over the parsed rule in
// priority order finds the same leftmost-first match RE2 does. The walk
// answers "unknown" for anything whose meaning it does not reproduce (`\A`,
// which the dispatch's slicing changes; counted repetition of a subexpression;
// repetition of a subexpression that can match empty) and when its step
// budget runs out, and the dispatch then runs the regexp as before.

type exactResult uint8

const (
	exactNoMatch exactResult = iota
	exactMatched
	exactUnknown
)

// exactBudget bounds one walk; a rule that needs more steps falls back to
// the regexp, so a nested repetition can not backtrack for long.
const exactBudget = 512

// parseExactPattern parses a prepared rule the way the dispatch compiles it:
// highlight.js always sets the multiline flag, so `^` and `$` are line
// anchors (which the walk leaves undecided), not the text anchors a plain
// Perl parse makes of them.
func parseExactPattern(expr string, caseInsensitive bool) *syntax.Regexp {
	flags := syntax.Perl &^ syntax.OneLine
	if caseInsensitive {
		flags |= syntax.FoldCase
	}
	parsed, err := syntax.Parse(expr, flags)
	if err != nil {
		return nil
	}
	return parsed.Simplify()
}

// exactNode is a parsed rule node compiled for the walk. For a one-rune node
// (a literal of one rune, a class or the dot) ascii holds which ASCII bytes it
// matches, so the common case is one bit test instead of decoding the rune
// and scanning the class ranges or the case folds.
type exactNode struct {
	op        syntax.Op
	nonGreedy bool
	fold      bool
	// single is set on a repetition whose body consumes exactly one rune.
	single bool
	runes  []rune
	ascii  [2]uint64
	// asciiOnly is set when the node matches no rune at or above utf8.RuneSelf,
	// so the bitmap alone decides every byte and a run can be scanned without
	// decoding.
	asciiOnly bool
	min, max  int
	sub       []*exactNode
	// cap is a capture group's number and capEnd the node that closes it.
	cap    int
	capEnd *exactNode
	// firstAlts, on an alternation of several alternatives, lists for each
	// byte the alternatives (in priority order) that can begin with it, and
	// endAlts those that can match at the end of the input. Skipping the rest
	// keeps a long keyword alternation from trying every keyword.
	firstAlts *[256][]uint16
	endAlts   []uint16
	// firstSet is every byte that can begin a match of the rule, or firstAll
	// when the set covers every byte and so narrows nothing. Either way a rule
	// whose first test fails is rejected in one comparison instead of a walk,
	// which is most of what the dispatch asks (D560).
	firstSet [256]bool
	firstAll bool
	// firstKnown is whether firstSet/firstAll were computed. A rule that can
	// match empty has neither: its match may start at a byte no element
	// consumes.
	firstKnown bool
	// needKnown is whether the rule can match only when needSeq occurs in the
	// text it is tried against, which rejects it in one scan when the sequence
	// is absent (D833). needSeq is a mandatory run of ASCII literal bytes; the
	// longest such run is kept because a longer one is rarer in prose.
	needKnown bool
	needSeq   string
}

// exactEnd is the empty continuation list: the end of the rule.
const exactEnd = -1

// exactAltIndexMin is the smallest alternation given first-byte lists.
const exactAltIndexMin = 4

// exactProgram compiles re when every node of it is one the walk reproduces,
// or returns nil. The returned program caches the bytes it can begin with, so
// a rule whose first byte cannot match is rejected without running the walk.
func exactProgram(re *syntax.Regexp) *exactNode {

	if re == nil || !exactSupported(re) {
		return nil
	}
	node := compileExactNode(re)
	if run, ok := requiredLastRun(re); ok && len(run) >= 2 {
		// A run of two or more bytes is worth the scan: one byte occurs in
		// almost any prose, which would make the test useless (D833).
		node.needKnown, node.needSeq = true, run
	}

	if minMatchLen(re) > 0 {
		node.firstKnown = true
		var set [256]bool
		addFirstBytes(&set, re)
		count := 0
		for b := range set {
			if set[b] {
				count++
			}
		}
		if count > 0 && count < 256 {
			node.firstSet = set
		} else {
			node.firstAll = true
		}
	}
	return node
}

func compileExactNode(re *syntax.Regexp) *exactNode {
	node := &exactNode{
		op:        re.Op,
		nonGreedy: re.Flags&syntax.NonGreedy != 0,
		fold:      re.Flags&syntax.FoldCase != 0,
		runes:     re.Rune,
		min:       re.Min,
		max:       re.Max,
	}
	if re.Op == syntax.OpCapture {
		node.cap = re.Cap
		node.capEnd = &exactNode{op: exactOpCaptureEnd, cap: re.Cap}
	}
	for _, sub := range re.Sub {
		node.sub = append(node.sub, compileExactNode(sub))
	}
	switch re.Op {
	case syntax.OpStar, syntax.OpPlus, syntax.OpRepeat:
		node.single = exactSingle(re.Sub[0])
	}
	if exactSingle(re) {
		for c := rune(0); c < utf8.RuneSelf; c++ {
			if node.oneRune(c) {
				node.ascii[c>>6] |= 1 << (c & 63)
			}
		}
		node.asciiOnly = !matchesAboveASCII(re)
	}
	if re.Op == syntax.OpAlternate && len(node.sub) >= exactAltIndexMin && len(node.sub) <= 1<<16 {
		node.firstAlts = new([256][]uint16)
		for k, sub := range node.sub {
			var set [256]bool
			if sub.addFirst(&set) {
				node.endAlts = append(node.endAlts, uint16(k))
				for b := range set {
					set[b] = true
				}
			}
			for b, ok := range set {
				if ok {
					node.firstAlts[b] = append(node.firstAlts[b], uint16(k))
				}
			}
		}
	}
	return node
}

// matchesAboveASCII reports whether a one-rune expression can match a rune at
// or above utf8.RuneSelf: the dot can, and so can a class whose ranges reach
// past it.
func matchesAboveASCII(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return true
	case syntax.OpCharClass:
		for i := 0; i+1 < len(re.Rune); i += 2 {
			if re.Rune[i+1] >= utf8.RuneSelf {
				return true
			}
		}
		return false
	case syntax.OpLiteral:
		for _, r := range re.Rune {
			if r >= utf8.RuneSelf {
				return true
			}
		}
		return false
	}
	return true
}

// addFirst adds to set every byte a match of node can begin with, and
// reports whether node can match empty, in which case its match may begin
// with any byte (or none). It follows the walk's own matching: a folded
// literal adds its whole SimpleFold orbit, and a one-rune node that matches
// above ASCII adds every byte from 0x80.
func (node *exactNode) addFirst(set *[256]bool) (nullable bool) {
	switch node.op {
	case syntax.OpLiteral:
		if len(node.runes) == 0 {
			return true
		}
		r := node.runes[0]
		addFirstRune(set, r)
		if node.fold {
			for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
				addFirstRune(set, f)
			}
		}
		return false
	case syntax.OpCharClass, syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		for c := range utf8.RuneSelf {
			if node.ascii[c>>6]&(1<<(c&63)) != 0 {
				set[c] = true
			}
		}
		if !node.asciiOnly {
			for b := utf8.RuneSelf; b < 256; b++ {
				set[b] = true
			}
		}
		return false
	case syntax.OpCapture:
		return node.sub[0].addFirst(set)
	case syntax.OpStar, syntax.OpQuest:
		node.sub[0].addFirst(set)
		return true
	case syntax.OpPlus:
		return node.sub[0].addFirst(set)
	case syntax.OpRepeat:
		return node.sub[0].addFirst(set) || node.min == 0
	case syntax.OpConcat:
		for _, sub := range node.sub {
			if !sub.addFirst(set) {
				return false
			}
		}
		return true
	case syntax.OpAlternate:
		for _, sub := range node.sub {
			if sub.addFirst(set) {
				nullable = true
			}
		}
		return nullable
	}
	// Zero-width assertions and the empty match consume nothing.
	return true
}

func addFirstRune(set *[256]bool, r rune) {
	var buf [utf8.UTFMax]byte
	utf8.EncodeRune(buf[:], r)
	set[buf[0]] = true
}

// oneRune reports whether a one-rune node matches c. The dot's bitmap leaves
// out only \n; exactOne also leaves out JavaScript's other line terminators
// when the input has them.
func (node *exactNode) oneRune(c rune) bool {
	switch node.op {
	case syntax.OpAnyChar:
		return true
	case syntax.OpAnyCharNotNL:
		return c != '\n'
	case syntax.OpLiteral:
		return exactLiteral(node, node.runes[0], c)
	case syntax.OpCharClass:
		return classHas(node.runes, c)
	}
	return false
}

func exactSupported(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpLiteral, syntax.OpCharClass, syntax.OpAnyChar,
		syntax.OpAnyCharNotNL, syntax.OpWordBoundary, syntax.OpNoWordBoundary, syntax.OpEndText,
		syntax.OpBeginLine, syntax.OpEndLine:
		return true
	case syntax.OpCapture, syntax.OpQuest:
		return exactSupported(re.Sub[0])
	case syntax.OpConcat, syntax.OpAlternate:
		for _, sub := range re.Sub {
			if !exactSupported(sub) {
				return false
			}
		}
		return true
	case syntax.OpStar, syntax.OpPlus:
		if exactSingle(re.Sub[0]) {
			return true
		}
		// An iteration that can match empty is where RE2 and backtracking
		// can disagree; with every iteration consuming input they agree.
		return minMatchLen(re.Sub[0]) > 0 && exactSupported(re.Sub[0])
	case syntax.OpRepeat:
		return exactSingle(re.Sub[0])
	}
	return false
}

// exactSingle reports whether re consumes exactly one rune.
func exactSingle(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune) == 1
	case syntax.OpCharClass, syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return true
	}
	return false
}

// exactCont is the rest of the rule after a node, as a list linked by index
// into the walk's reused slice. A loop continuation (loop set) is a star or
// plus node that may iterate again before next.
type exactCont struct {
	node *exactNode
	next int32
	loop bool
}

type exactWalk struct {
	s string
	// jsLines selects JavaScript's line terminators (\n, \r, U+2028, U+2029)
	// for `^`, `$` and the dot, as the regexp does for an input that has the
	// other three (nonLFLineEnds); otherwise only \n ends a line.
	jsLines bool
	budget  int
	conts   []exactCont
	end     int
	// caps, when set, receives the capture groups' positions: caps[2k] and
	// caps[2k+1] for group k, -1 for a group that did not take part.
	caps []int
}

// exactOpCaptureEnd is the walk's own node kind that closes a capture group;
// a group's node carries it in capEnd.
const exactOpCaptureEnd syntax.Op = 255

// matchExactAt runs the walk for re at pos of s. On exactMatched the match
// is s[pos:end].
func matchExactAt(re *exactNode, s string, pos int, jsLines bool, ws *jsWorkspace) (end int, result exactResult) {
	return matchExactCaps(re, s, pos, jsLines, ws, nil)
}

// matchExactCaps is matchExactAt that also reports the capture groups in caps
// (see exactWalk.caps), which must have room for every group of re and be
// filled with -1. On a result other than exactMatched caps is unspecified.
func matchExactCaps(re *exactNode, s string, pos int, jsLines bool, ws *jsWorkspace, caps []int) (end int, result exactResult) {
	if re.firstByteRejects(s, pos) {
		return 0, exactNoMatch
	}
	w := exactWalk{s: s, jsLines: jsLines, budget: exactBudget, caps: caps}
	if ws != nil {
		w.conts = ws.exact[:0]
	}
	result = w.seq(w.push(re, exactEnd, false), pos)
	if ws != nil {
		ws.exact = w.conts[:0]
	}
	return w.end, result
}

// firstByteRejects reports whether the rule cannot match at pos because no
// byte it can begin with is there. A rule with a non-empty minimum always
// consumes a byte, so the test is exact and the walk is skipped.
func (re *exactNode) firstByteRejects(s string, pos int) bool {
	return re.firstKnown && !re.firstAll && (pos >= len(s) || !re.firstSet[s[pos]])
}

// needSeqRejects reports whether the rule can be rejected outright because the
// literal run every match must contain does not occur at or after pos. It is
// exact: the walk explores `.+?` looking for that run, so its absence there is a
// proof of no match, however long the tail is (D833).
//
// The caller tries positions in non-decreasing order, and ws remembers how far
// the run has already been ruled out, so one highlight scans the text once per
// rule rather than once per candidate: without that, a `[link](url)`-heavy
// paragraph cost an O(tail) scan for every `[`.
func (re *exactNode) needSeqRejects(s string, pos int, ws *jsWorkspace) bool {
	if !re.needKnown || pos >= len(s) {
		return false
	}
	from := pos
	// The memo is only valid for the text it was computed against: a sub-mode
	// runs against its own slice, so a recorded "absent from here to the end"
	// says nothing about a different string.
	if ws != nil && ws.needSeqFrom != nil && ws.needSeqText == s {
		if ruled, ok := ws.needSeqFrom[re]; ok && ruled > from {
			from = ruled
		}
	}
	at := strings.Index(s[from:], re.needSeq)
	if at >= 0 {
		return false
	}
	if ws != nil {
		if ws.needSeqFrom == nil || ws.needSeqText != s {
			ws.needSeqFrom = map[*exactNode]int{}
			ws.needSeqText = s
		}
		ws.needSeqFrom[re] = len(s)
	}
	return true
}

func (w *exactWalk) push(node *exactNode, next int32, loop bool) int32 {
	w.conts = append(w.conts, exactCont{node: node, next: next, loop: loop})
	return int32(len(w.conts) - 1)
}

// seq walks the list from pos. The empty list is the end of the rule.
func (w *exactWalk) seq(seq int32, pos int) exactResult {
	s := w.s
	for seq != exactEnd {
		w.budget--
		if w.budget < 0 {
			return exactUnknown
		}
		cont := w.conts[seq]
		node, rest := cont.node, cont.next
		if cont.loop {
			// One more iteration of a star or plus body, preferred unless the
			// repetition is non-greedy.
			again := w.push(node.sub[0], w.push(node, rest, true), false)
			return w.either(node.nonGreedy, again, pos, rest, pos)
		}
		switch node.op {
		case syntax.OpEmptyMatch:
			seq = rest
		case syntax.OpWordBoundary, syntax.OpNoWordBoundary:
			boundary := isWordByteBefore(s, pos) != isWordByteAt(s, pos)
			if boundary != (node.op == syntax.OpWordBoundary) {
				return exactNoMatch
			}
			seq = rest
		case syntax.OpEndText:
			if pos != len(s) {
				return exactNoMatch
			}
			seq = rest
		case syntax.OpBeginLine:
			if pos > 0 && !lineEndBefore(s, pos, w.jsLines) {
				return exactNoMatch
			}
			seq = rest
		case syntax.OpEndLine:
			if pos < len(s) && !lineEndAt(s, pos, w.jsLines) {
				return exactNoMatch
			}
			seq = rest
		case syntax.OpLiteral:
			for _, r := range node.runes {
				// The common case is an ASCII rune against ASCII input, where a
				// byte compare replaces a decode. A folded literal still goes
				// through exactLiteral, which folds both sides.
				if r < utf8.RuneSelf && !node.fold {
					if pos >= len(s) || s[pos] != byte(r) {
						return exactNoMatch
					}
					pos++
					continue
				}
				c, width := utf8.DecodeRuneInString(s[pos:])
				if width == 0 || !exactLiteral(node, r, c) {
					return exactNoMatch
				}
				pos += width
			}
			seq = rest
		case syntax.OpCharClass, syntax.OpAnyChar, syntax.OpAnyCharNotNL:
			width := exactOne(node, s, pos, w.jsLines)
			if width == 0 {
				return exactNoMatch
			}
			pos += width
			seq = rest
		case syntax.OpCapture:
			if w.caps == nil {
				seq = w.push(node.sub[0], rest, false)
				break
			}
			// Set the start, walk the group and the rest, and restore it when
			// that fails, so a group a later branch skips reads as before.
			k := 2 * node.cap
			old := w.caps[k]
			w.caps[k] = pos
			result := w.seq(w.push(node.sub[0], w.push(node.capEnd, rest, false), false), pos)
			if result != exactMatched {
				w.caps[k] = old
			}
			return result
		case exactOpCaptureEnd:
			k := 2*node.cap + 1
			old := w.caps[k]
			w.caps[k] = pos
			result := w.seq(rest, pos)
			if result != exactMatched {
				w.caps[k] = old
			}
			return result
		case syntax.OpConcat:
			for i := len(node.sub) - 1; i >= 0; i-- {
				rest = w.push(node.sub[i], rest, false)
			}
			seq = rest
		case syntax.OpAlternate:
			// Leftmost-first: the first alternative that completes wins, so an
			// undecided one leaves the whole walk undecided.
			if node.firstAlts != nil {
				candidates := node.endAlts
				if pos < len(s) {
					candidates = node.firstAlts[s[pos]]
				}
				for _, k := range candidates {
					if result := w.seq(w.push(node.sub[k], rest, false), pos); result != exactNoMatch {
						return result
					}
				}
				return exactNoMatch
			}
			for _, alternative := range node.sub {
				if result := w.seq(w.push(alternative, rest, false), pos); result != exactNoMatch {
					return result
				}
			}
			return exactNoMatch
		case syntax.OpQuest:
			with := w.push(node.sub[0], rest, false)
			return w.either(node.nonGreedy, with, pos, rest, pos)
		case syntax.OpStar, syntax.OpPlus, syntax.OpRepeat:
			if node.single {
				return w.run(node, rest, pos)
			}
			if node.op == syntax.OpPlus {
				return w.seq(w.push(node.sub[0], w.push(node, rest, true), false), pos)
			}
			seq = w.push(node, rest, true)
		default:
			return exactUnknown
		}
	}
	w.end = pos
	return exactMatched
}

// either tries the list first at firstPos, then second at secondPos, or the
// other way round when reversed (a non-greedy repetition).
func (w *exactWalk) either(reversed bool, first int32, firstPos int, second int32, secondPos int) exactResult {
	if reversed {
		first, firstPos, second, secondPos = second, secondPos, first, firstPos
	}
	if result := w.seq(first, firstPos); result != exactNoMatch {
		return result
	}
	return w.seq(second, secondPos)
}

// run matches a repetition of a single-rune node, trying the run lengths in
// priority order against the rest of the rule.
func (w *exactWalk) run(node *exactNode, rest int32, pos int) exactResult {
	minimum, maximum := 0, -1
	switch node.op {
	case syntax.OpPlus:
		minimum = 1
	case syntax.OpRepeat:
		minimum, maximum = node.min, node.max
	}
	if node.nonGreedy {
		// Shortest first: extend the run one rune at a time, trying the rest
		// of the rule at each length, so `.*?` reads only as far as it must.
		end := pos
		for count := 0; ; count++ {
			if count >= minimum {
				if result := w.seq(rest, end); result != exactNoMatch {
					return result
				}
			}
			if maximum >= 0 && count >= maximum {
				return exactNoMatch
			}
			width := exactOne(node.sub[0], w.s, end, w.jsLines)
			if width == 0 {
				return exactNoMatch
			}
			end += width
		}
	}
	// Each rune of the scan is charged to the budget, as are the tries
	// against the rest of the rule, so a walk is O(exactBudget) however long
	// the run: the dispatch relies on that to treat a decided rejection as
	// O(1) (D351). ends[k], the position after k repetitions, is only kept
	// once a multi-byte rune makes it differ from pos+k.
	var ends []int
	// A body that matches only ASCII is decided by its bitmap alone on ASCII
	// input, so the run is scanned byte by byte instead of decoding a rune each
	// time. This is the common identifier and word-character run. Each byte
	// still charges the budget, which keeps a walk O(exactBudget) however long
	// the run (D351).
	//
	// The jsLines condition is defence rather than a live case: only the dot
	// takes JavaScript's extra line terminators, and the dot always matches
	// non-ASCII, so asciiOnly is never set on one (checked across the 61,408
	// walk programs of every registered language: none). A byte at or above
	// utf8.RuneSelf also ends the scan, so the bitmap can only decide ASCII.
	if body := node.sub[0]; body != nil && body.asciiOnly && !w.jsLines && body.op != syntax.OpLiteral {
		end, count := pos, 0
		for maximum < 0 || count < maximum {
			w.budget--
			if w.budget < 0 {
				return exactUnknown
			}
			if end >= len(w.s) {
				break
			}
			b := w.s[end]
			if b >= utf8.RuneSelf || body.ascii[b>>6]&(1<<(b&63)) == 0 {
				break
			}
			end++
			count++
		}
		if count < minimum {
			return exactNoMatch
		}
		for k := count; k >= minimum; k-- {
			if result := w.seq(rest, pos+k); result != exactNoMatch {
				return result
			}
		}
		return exactNoMatch
	}
	count := 0
	for end := pos; maximum < 0 || count < maximum; count++ {
		w.budget--
		if w.budget < 0 {
			return exactUnknown
		}
		width := exactOne(node.sub[0], w.s, end, w.jsLines)
		if width == 0 {
			break
		}
		if width > 1 && ends == nil {
			ends = make([]int, count+1, count+8)
			for k := range ends {
				ends[k] = pos + k
			}
		}
		end += width
		if ends != nil {
			ends = append(ends, end)
		}
	}
	if count < minimum {
		return exactNoMatch
	}
	at := func(k int) int {
		if ends == nil {
			return pos + k
		}
		return ends[k]
	}
	for k := count; k >= minimum; k-- {
		if result := w.seq(rest, at(k)); result != exactNoMatch {
			return result
		}
	}
	return exactNoMatch
}

// exactOne returns the width of the rune at pos when node (a one-rune node)
// matches it, or 0.
func exactOne(node *exactNode, s string, pos int, jsLines bool) int {
	if pos >= len(s) {
		return 0
	}
	if b := s[pos]; b < utf8.RuneSelf {
		if node.ascii[b>>6]&(1<<(b&63)) == 0 || (b == '\r' && jsLines && node.op == syntax.OpAnyCharNotNL) {
			return 0
		}
		return 1
	}
	c, width := utf8.DecodeRuneInString(s[pos:])
	if !node.oneRune(c) || (jsLines && node.op == syntax.OpAnyCharNotNL && jsLineEnd(c)) {
		return 0
	}
	return width
}

// lineEndAt reports whether a line terminator starts at pos, and lineEndBefore
// whether one ends there: the m flag's `$` and `^` (jsLineEnd's set under
// jsLines, \n alone otherwise, as the regexp has it).
func lineEndAt(s string, pos int, jsLines bool) bool {
	if s[pos] == '\n' {
		return true
	}
	if !jsLines {
		return false
	}
	c, _ := utf8.DecodeRuneInString(s[pos:])
	return jsLineEnd(c)
}

// lineEndIndex returns where the first line of s ends: the first line
// terminator, or len(s).
func lineEndIndex(s string, jsLines bool) int {
	if !jsLines {
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			return i
		}
		return len(s)
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '\n' || c == '\r' || c == 0xE2 && lineEndAt(s, i, true) {
			return i
		}
	}
	return len(s)
}

func lineEndBefore(s string, pos int, jsLines bool) bool {
	if s[pos-1] == '\n' {
		return true
	}
	if !jsLines {
		return false
	}
	c, _ := utf8.DecodeLastRuneInString(s[:pos])
	return jsLineEnd(c)
}

// exactLiteral matches one rune of a literal, folding case like RE2 when the
// literal carries the fold flag.
func exactLiteral(node *exactNode, r, c rune) bool {
	if c == r {
		return true
	}
	if !node.fold {
		return false
	}
	// An ASCII pair is decided by a case bit flip. unicode.SimpleFold walks a
	// cycle and is far dearer, and a case-insensitive language compares a letter
	// against a letter at almost every literal step. Restricted to ASCII on both
	// sides, where the flip agrees with SimpleFold for every pair; above ASCII
	// they differ (the Kelvin sign folds with k, the long s with s).
	if r < utf8.RuneSelf && c < utf8.RuneSelf {
		return lowerASCII(byte(r)) == lowerASCII(byte(c))
	}
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f == c {
			return true
		}
	}
	return false
}

// lowerASCII lowercases an ASCII byte, leaving every other byte alone.
func lowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + 'a' - 'A'
	}
	return b
}

// isWordByteBefore and isWordByteAt are RE2's ASCII \b test on the runes
// around pos; a multi-byte rune is never a word character.
func isWordByteBefore(s string, pos int) bool {
	return pos > 0 && syntax.IsWordChar(rune(s[pos-1]))
}

func isWordByteAt(s string, pos int) bool {
	return pos < len(s) && syntax.IsWordChar(rune(s[pos]))
}

// modeTreeHasOnEnd reports whether any mode reachable from mode has OnEnd.
func modeTreeHasOnEnd(mode *Mode, seen map[*Mode]bool) bool {
	if mode == nil || seen[mode] {
		return false
	}
	seen[mode] = true
	if mode.OnEnd != nil || modeTreeHasOnEnd(mode.Starts, seen) {
		return true
	}
	for _, list := range [][]*Mode{mode.Contains, mode.Variants} {
		for _, child := range list {
			if modeTreeHasOnEnd(child, seen) {
				return true
			}
		}
	}
	return false
}

// requiredLastRun returns a run of consecutive ASCII literal bytes that every
// match of re must contain. Rejecting a text that lacks it is exact, so the
// choice only affects how often the test succeeds: the longest run is reported
// because a long one is rarer in prose. An element that may match zero times
// contributes nothing, and a node with no literal bytes (a character class,
// `.`) contributes nothing (D833).
func requiredLastRun(re *syntax.Regexp) (run string, ok bool) {
	if re == nil {
		return "", false
	}
	switch re.Op {
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase != 0 {
			// Simplify upper-cases a folded literal, and it matches either case,
			// so its spelling is not a required byte run.
			return "", false
		}
		ascii := true
		for _, r := range re.Rune {
			if r >= utf8.RuneSelf {
				ascii = false
				break
			}
		}
		if !ascii || len(re.Rune) == 0 {
			return "", false
		}
		return string(re.Rune), true
	case syntax.OpConcat:
		// Only an element that must participate can contribute a required run.
		// `0[bB]` has elements "0" and a class (contributes nothing), and
		// `^\s*@?rem` has an optional `@?`, so joining across elements or
		// reading through an optional one would claim a sequence is required
		// when it is not. Runs are therefore never joined across elements.
		var best string
		for _, sub := range re.Sub {
			if sub.Min == 0 && (sub.Op == syntax.OpQuest || sub.Op == syntax.OpStar || sub.Op == syntax.OpRepeat) {
				continue
			}
			if subRun, subOK := requiredLastRun(sub); subOK && len(subRun) > len(best) {
				best = subRun
			}
		}
		return best, best != ""
	case syntax.OpCapture:
		if len(re.Sub) == 0 {
			return "", false
		}
		return requiredLastRun(re.Sub[0])
	case syntax.OpPlus:
		return requiredLastRun(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min < 1 || len(re.Sub) == 0 {
			return "", false
		}
		return requiredLastRun(re.Sub[0])
	}
	return "", false
}
