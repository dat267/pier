package tui

import (
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/dat267/pier/ai"
)

// Port of src/fuzzy.ts: subsequence fuzzy matching with a quality score
// (lower is better) and token-based filtering.

// FuzzyMatch is a fuzzy match outcome.
type FuzzyMatch struct {
	Matches bool
	Score   float64
}

// MatchFuzzy matches query characters in order within text. Upstream names
// both the type and the function fuzzyMatch/FuzzyMatch; Go cannot, so the
// function is MatchFuzzy.
func MatchFuzzy(query string, text string) FuzzyMatch {
	if isASCII(query) && isASCII(text) {
		// ASCII byte offsets equal UTF-16 code-unit offsets, so lowercase bytes
		// on demand and avoid building normalized strings and unit slices.
		primaryMatch := matchFuzzyASCII(query, text, 0)
		if primaryMatch.Matches {
			return primaryMatch
		}
		if split := asciiAlphaNumericSwapSplit(query); split > 0 {
			swappedMatch := matchFuzzyASCII(query, text, split)
			if swappedMatch.Matches {
				return FuzzyMatch{Matches: true, Score: swappedMatch.Score + 5}
			}
		}
		return primaryMatch
	}

	queryLower := ai.JSLower(query)
	textLower := ai.JSLower(text)

	matchQuery := func(normalizedQuery string) FuzzyMatch {
		// Upstream indexes the lowercased strings by UTF-16 code units
		// (String.indexOf and text[i-1]), so the score uses code-unit offsets.
		queryUnits := utf16.Encode([]rune(normalizedQuery))
		textUnits := utf16.Encode([]rune(textLower))
		if len(queryUnits) == 0 {
			return FuzzyMatch{Matches: true, Score: 0}
		}
		if len(queryUnits) > len(textUnits) {
			return FuzzyMatch{Matches: false, Score: 0}
		}

		positions := make([]int, 0, len(queryUnits))
		lastMatchIndex := -1
		for queryIndex := range queryUnits {
			i := indexUnitFrom(textUnits, queryUnits[queryIndex], lastMatchIndex+1)
			if i == -1 {
				return FuzzyMatch{Matches: false, Score: 0}
			}
			positions = append(positions, i)
			lastMatchIndex = i
		}

		score := scoreFuzzyUnits(textUnits, positions)
		// The greedy alignment can scatter the query over an earlier, unrelated
		// part of the text, so every contiguous occurrence is scored too and the
		// best alignment wins (pi v1.5.0 8c03fef4d).
		for start := indexUnitsFrom(textUnits, queryUnits, 0); start != -1; start = indexUnitsFrom(textUnits, queryUnits, start+1) {
			for k := range positions {
				positions[k] = start + k
			}
			score = math.Min(score, scoreFuzzyUnits(textUnits, positions))
		}

		if normalizedQuery == textLower {
			score -= 100
		}
		return FuzzyMatch{Matches: true, Score: score}
	}

	primaryMatch := matchQuery(queryLower)
	if primaryMatch.Matches {
		return primaryMatch
	}

	swappedQuery := swappedAlphaNumericQuery(queryLower)
	if swappedQuery == "" {
		return primaryMatch
	}

	swappedMatch := matchQuery(swappedQuery)
	if !swappedMatch.Matches {
		return primaryMatch
	}
	return FuzzyMatch{Matches: true, Score: swappedMatch.Score + 5}
}

// scoreFuzzyUnits scores one alignment over UTF-16 code units (upstream
// scorePositions): consecutive runs, word boundaries, gaps and a slight
// later-match penalty.
func scoreFuzzyUnits(textUnits []uint16, positions []int) float64 {
	score := 0.0
	lastMatchIndex := -1
	consecutiveMatches := 0
	for _, i := range positions {
		if lastMatchIndex == i-1 {
			consecutiveMatches++
			score -= float64(consecutiveMatches) * 5
		} else {
			consecutiveMatches = 0
			if lastMatchIndex >= 0 {
				score += float64(i-lastMatchIndex-1) * 2
			}
		}
		if i == 0 || isFuzzyBoundaryUnit(textUnits[i-1]) {
			score -= 10
		}
		score += unfusedProduct(float64(i), 0.1)
		lastMatchIndex = i
	}
	return score
}

// scoreFuzzyBytes is scoreFuzzyUnits for the ASCII fast path.
func scoreFuzzyBytes(text string, positions []int) float64 {
	score := 0.0
	lastMatchIndex := -1
	consecutiveMatches := 0
	for _, i := range positions {
		if lastMatchIndex == i-1 {
			consecutiveMatches++
			score -= float64(consecutiveMatches) * 5
		} else {
			consecutiveMatches = 0
			if lastMatchIndex >= 0 {
				score += float64(i-lastMatchIndex-1) * 2
			}
		}
		if i == 0 || isFuzzyBoundaryUnit(uint16(lowerASCIIByte(text[i-1]))) {
			score -= 10
		}
		score += unfusedProduct(float64(i), 0.1)
		lastMatchIndex = i
	}
	return score
}

// indexUnitsFrom returns the first offset at or after start where needle
// appears contiguously.
func indexUnitsFrom(haystack []uint16, needle []uint16, start int) int {
	start = max(start, 0)
	for i := start; i+len(needle) <= len(haystack); i++ {
		matched := true
		for k := range needle {
			if haystack[i+k] != needle[k] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

// indexContiguousASCII returns the first offset at or after start where the
// query appears contiguously, reading the query through the swap split without
// allocating.
func indexContiguousASCII(text, query string, split, start int) int {
	start = max(start, 0)
	for i := start; i+len(query) <= len(text); i++ {
		matched := true
		for k := range len(query) {
			if lowerASCIIByte(text[i+k]) != lowerASCIIByte(asciiQueryByte(query, split, k)) {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

// unfusedProduct returns a*b with the multiplication rounded before it is
// accumulated.
//
// Go's arm64 and ppc64 backends contract `acc += a*b` into a fused
// multiply-add, which rounds once, where V8 rounds the product and the sum
// separately. The ULP that fusion saves is enough to drift from upstream's
// golden scores, so the product is forced through a call boundary — //go:noinline
// keeps the intermediate rounding and the port bit-identical to V8.
//
//go:noinline
func unfusedProduct(a, b float64) float64 { return a * b }

var (
	alphaNumericQueryRegex = regexp.MustCompile(`^([a-z]+)([0-9]+)$`)
	numericAlphaQueryRegex = regexp.MustCompile(`^([0-9]+)([a-z]+)$`)
)

// swappedAlphaNumericQuery swaps a leading letter/digit run with a trailing
// one (upstream's alphaNumericMatch/numericAlphaMatch).
func swappedAlphaNumericQuery(query string) string {
	if match := alphaNumericQueryRegex.FindStringSubmatch(query); match != nil {
		return match[2] + match[1]
	}
	if match := numericAlphaQueryRegex.FindStringSubmatch(query); match != nil {
		return match[2] + match[1]
	}
	return ""
}

// isFuzzyBoundaryUnit reports the upstream `/[\s\-_./:]/` word-boundary set.
func isFuzzyBoundaryUnit(unit uint16) bool {
	if isWhitespaceRune(rune(unit)) {
		return true
	}
	switch unit {
	case '-', '_', '.', '/', ':':
		return true
	}
	return false
}

func lowerASCIIByte(value byte) byte {
	if value >= 'A' && value <= 'Z' {
		return value + ('a' - 'A')
	}
	return value
}

func indexASCIILowerFrom(text string, needle byte, start int) int {
	for index := max(0, start); index < len(text); index++ {
		if lowerASCIIByte(text[index]) == needle {
			return index
		}
	}
	return -1
}

// asciiQueryByte reads the query after rotating the suffix before the prefix.
func asciiQueryByte(query string, split int, index int) byte {
	firstRunLength := len(query) - split
	if index < firstRunLength {
		return query[split+index]
	}
	return query[index-firstRunLength]
}

func matchFuzzyASCII(query string, text string, split int) FuzzyMatch {
	if len(query) == 0 {
		return FuzzyMatch{Matches: true, Score: 0}
	}
	if len(query) > len(text) {
		return FuzzyMatch{Matches: false, Score: 0}
	}

	// A stack buffer keeps the ASCII path allocation-free for ordinary queries
	// (the upstream scoring collects the same positions in a JS array).
	var positionBuffer [64]int
	positions := positionBuffer[:0]
	if len(query) > len(positionBuffer) {
		positions = make([]int, 0, len(query))
	}
	lastMatchIndex := -1
	for queryIndex := range len(query) {
		i := indexASCIILowerFrom(text, lowerASCIIByte(asciiQueryByte(query, split, queryIndex)), lastMatchIndex+1)
		if i == -1 {
			return FuzzyMatch{Matches: false, Score: 0}
		}
		positions = append(positions, i)
		lastMatchIndex = i
	}

	score := scoreFuzzyBytes(text, positions)
	// Also score every contiguous occurrence and keep the best alignment
	// (pi v1.5.0 8c03fef4d).
	for start := indexContiguousASCII(text, query, split, 0); start != -1; start = indexContiguousASCII(text, query, split, start+1) {
		for k := range positions {
			positions[k] = start + k
		}
		score = math.Min(score, scoreFuzzyBytes(text, positions))
	}

	if asciiEqualFold(query, text, split) {
		score -= 100
	}
	return FuzzyMatch{Matches: true, Score: score}
}

func asciiEqualFold(query string, text string, split int) bool {
	if len(query) != len(text) {
		return false
	}
	for index := range query {
		if lowerASCIIByte(asciiQueryByte(query, split, index)) != lowerASCIIByte(text[index]) {
			return false
		}
	}
	return true
}

// asciiAlphaNumericSwapSplit returns the byte offset used by the upstream
// alphaNumericMatch and numericAlphaMatch query swaps.
func asciiAlphaNumericSwapSplit(query string) int {
	lettersEnd := 0
	for lettersEnd < len(query) {
		value := lowerASCIIByte(query[lettersEnd])
		if value < 'a' || value > 'z' {
			break
		}
		lettersEnd++
	}
	if lettersEnd > 0 {
		if lettersEnd == len(query) {
			return 0
		}
		for index := lettersEnd; index < len(query); index++ {
			if query[index] < '0' || query[index] > '9' {
				return 0
			}
		}
		return lettersEnd
	}

	digitsEnd := 0
	for digitsEnd < len(query) && query[digitsEnd] >= '0' && query[digitsEnd] <= '9' {
		digitsEnd++
	}
	if digitsEnd == 0 || digitsEnd == len(query) {
		return 0
	}
	for index := digitsEnd; index < len(query); index++ {
		value := lowerASCIIByte(query[index])
		if value < 'a' || value > 'z' {
			return 0
		}
	}
	return digitsEnd
}

// indexUnitFrom returns the index of needle at or after start.
func indexUnitFrom(haystack []uint16, needle uint16, start int) int {
	start = max(start, 0)
	for i := start; i < len(haystack); i++ {
		if haystack[i] == needle {
			return i
		}
	}
	return -1
}

// FuzzyFilter filters and sorts items by fuzzy match quality (best first).
// Whitespace- and slash-separated tokens must all match.
// FuzzyFilter filters and sorts items by fuzzy match quality (best first).
// Supports whitespace- and slash-separated tokens: all tokens must match.
// The optional getPenalty adds to an item's score (lower is better), which
// demotes it among similar matches without hiding it (upstream fuzzyFilter).
func FuzzyFilter[T any](items []T, query string, getText func(item T) string, getPenalty ...func(item T) float64) []T {
	if ai.JSTrim(query) == "" {
		return items
	}

	tokens := splitFuzzyTokens(ai.JSTrim(query))
	if len(tokens) == 0 {
		return items
	}

	var penalty func(item T) float64
	if len(getPenalty) > 0 {
		penalty = getPenalty[0]
	}
	type result struct {
		item  T
		score float64
	}
	var results []result
	for _, item := range items {
		text := getText(item)
		totalScore := 0.0
		allMatch := true
		for _, token := range tokens {
			match := MatchFuzzy(token, text)
			if match.Matches {
				totalScore += match.Score
			} else {
				allMatch = false
				break
			}
		}
		if allMatch {
			if penalty != nil {
				totalScore += penalty(item)
			}
			results = append(results, result{item: item, score: totalScore})
		}
	}

	sort.SliceStable(results, func(a, b int) bool { return results[a].score < results[b].score })
	out := make([]T, 0, len(results))
	for _, entry := range results {
		out = append(out, entry.item)
	}
	return out
}

// splitFuzzyTokens splits on whitespace and slashes.
func splitFuzzyTokens(query string) []string {
	return strings.FieldsFunc(query, func(r rune) bool {
		return isWhitespaceRune(r) || r == '/'
	})
}
