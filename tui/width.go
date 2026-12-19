package tui

import (
	"unicode"

	"github.com/dat267/pier/internal/textwidth"
)

// The width engine lives in internal/textwidth so the standalone markdown
// renderer can measure grapheme clusters exactly as this package does. These
// wrappers keep the tui package's internal call sites unchanged.

func VisibleWidth(text string) int { return textwidth.VisibleWidth(text) }

func StripTerminalSequences(text string) string { return textwidth.StripTerminalSequences(text) }

func ExtractANSICode(text string, pos int) (string, int) { return textwidth.ExtractANSICode(text, pos) }

func IsWhitespaceRune(r rune) bool { return textwidth.IsWhitespaceRune(r) }

func IsWhitespaceChar(char string) bool { return textwidth.IsWhitespaceChar(char) }

func isWhitespaceRune(r rune) bool { return textwidth.IsWhitespaceRune(r) }

func isLetterRune(r rune) bool { return textwidth.IsLetterRune(r) }

func isDigitRune(r rune) bool { return textwidth.IsDigitRune(r) }

func segmentGraphemes(text string) []string { return textwidth.SegmentGraphemes(text) }

func scanGraphemes(text string, fn func(segment string) bool) { textwidth.ScanGraphemes(text, fn) }

func graphemeWidth(segment string) int { return textwidth.GraphemeWidth(segment) }

func isASCII(text string) bool { return textwidth.IsASCII(text) }

func isPrintableASCII(text string) bool { return textwidth.IsPrintableASCII(text) }

func isCombiningMark(r rune) bool { return unicode.IsMark(r) }
