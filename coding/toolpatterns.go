package coding

import "strings"

// ToolNameMatchesPattern reports whether a selection entry matches a tool name. An entry is
// either an exact tool name or a pattern in which `*` matches any run of characters, the way
// upstream's `--tools` and `--exclude-tools` entries work (for example `mcp__radius__*`).
func ToolNameMatchesPattern(entry string, name string) bool {
	if entry == name {
		return true
	}
	if !strings.Contains(entry, "*") {
		return false
	}
	// Upstream compiles the entry into `^` + parts joined by `.*` + `$`, and a
	// JavaScript `.` stops at a line terminator, so a star cannot span a line
	// break. On a name without one the compiled form is exactly `greedyPatternMatch`;
	// only a name carrying a terminator needs the compiled form, so the walk covers
	// every real tool name without compiling a regexp per call. The selection
	// matcher runs once per registered tool on every request (D594).
	if hasJSLineTerminator(name) {
		return mcpToolPatternRegexp(entry).MatchString(name)
	}
	return greedyPatternMatch(entry, name)
}

// greedyPatternMatch matches a `*`-pattern the way `.*` does on text without a
// line terminator: each star takes as much as it can while the following parts
// still fit.
func greedyPatternMatch(entry string, name string) bool {
	segments := strings.Split(entry, "*")
	if !strings.HasPrefix(name, segments[0]) {
		return false
	}
	position := len(segments[0])
	for _, segment := range segments[1 : len(segments)-1] {
		index := strings.Index(name[position:], segment)
		if index < 0 {
			return false
		}
		position += index + len(segment)
	}
	last := segments[len(segments)-1]
	if last == "" {
		return true
	}
	return len(name)-position >= len(last) && strings.HasSuffix(name, last)
}

// hasJSLineTerminator reports whether text holds one of the four characters a
// JavaScript `.` does not match: LF, CR, U+2028 or U+2029. The scan walks bytes
// because the matching set is tiny and this runs once per registered tool on
// every request; strings.ContainsAny with a non-ASCII set costs about 50 ns on
// the same name. Both U+2028 and U+2029 are E2 80 A8/A9 in UTF-8.
func hasJSLineTerminator(text string) bool {
	for index := 0; index < len(text); index++ {
		switch text[index] {
		case '\n', '\r':
			return true
		case 0xe2:
			if index+2 < len(text) && text[index+1] == 0x80 && (text[index+2] == 0xa8 || text[index+2] == 0xa9) {
				return true
			}
		}
	}
	return false
}

// matchesAnyToolPattern reports whether a name matches any selection entry.
func matchesAnyToolPattern(entries []string, name string) bool {
	for _, entry := range entries {
		if ToolNameMatchesPattern(entry, name) {
			return true
		}
	}
	return false
}
