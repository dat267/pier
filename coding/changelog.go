package coding

import (
	"fmt"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/dat267/pier/ai"
)

// Port of src/utils/changelog.ts: changelog parsing and link normalization.

// ChangelogEntry is one changelog version section.
type ChangelogEntry struct {
	Major   int    `json:"major"`
	Minor   int    `json:"minor"`
	Patch   int    `json:"patch"`
	Content string `json:"content"`
}

// ChangelogGitHubRepo is the repository the changelog links point at.
const ChangelogGitHubRepo = "earendil-works/pi"

const changelogLinkBasePath = "packages/coding-agent"

var (
	// RE2 has no lookahead (D303), so the trailing "/ or end" rule is checked
	// manually in replaceLegacyRepoPrefix.
	legacyRepoPrefixRe = regexp.MustCompile(`^https://github\.com/(?:badlogic|earendil-works)/pi-mono`)
	// /^[a-z][a-z0-9+.-]*:/i, with the ASCII-only folding JavaScript uses: Go's
	// `(?i)` would also fold U+017F (LONG S) onto `s`, treating "httpſ://…" as a
	// URL where the reference resolves it as a repository path (D742).
	urlSchemeRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
	// /(!?\[[^\]\n]+\]\()([^\s)]+)((?:\s+[^)]*)?\))/g, with JavaScript's `\s` rather
	// than Go's ASCII-only one: the target group must reject a leading NO-BREAK
	// SPACE, U+FEFF and the other Unicode spaces (D743).
	inlineMarkdownLinkRe = regexp.MustCompile(`(!?\[[^\]\n]+\]\()([^` + ai.JSWhitespaceClass + `)]+)((?:[` + ai.JSWhitespaceClass + `]+[^)]*)?\))`)
	// /##\s+\[?(\d+)\.(\d+)\.(\d+)\]?/ (changelog.ts:136), again with JavaScript's
	// `\s`: the caller's `"## "` prefix test admits a line whose next character is
	// a Unicode space, and the reference then parses the version (D743).
	changelogVersionRe = regexp.MustCompile(`##[` + ai.JSWhitespaceClass + `]+\[?(\d+)\.(\d+)\.(\d+)\]?`)
)

// NormalizeTag prefixes a version with `v` unless it already has one (port of
// changelog.ts normalizeTag). The build stamps git tags (`v0.0.21`), which
// already carry it, while upstream package versions do not.
func NormalizeTag(version string) string {
	if strings.HasPrefix(version, "v") {
		return version
	}
	return "v" + version
}

type changelogTargetParts struct {
	fragment string
	pathPart string
	query    string
}

func splitChangelogLocalTarget(target string) changelogTargetParts {
	hashIndex := strings.Index(target, "#")
	beforeHash := target
	fragment := ""
	if hashIndex != -1 {
		beforeHash = target[:hashIndex]
		fragment = target[hashIndex:]
	}
	queryIndex := strings.Index(beforeHash, "?")
	if queryIndex == -1 {
		return changelogTargetParts{fragment: fragment, pathPart: beforeHash}
	}
	return changelogTargetParts{
		fragment: fragment,
		pathPart: beforeHash[:queryIndex],
		query:    beforeHash[queryIndex:],
	}
}

// replaceLegacyRepoPrefix rewrites the legacy pi-mono repository prefix.
func replaceLegacyRepoPrefix(target string) string {
	loc := legacyRepoPrefixRe.FindStringIndex(target)
	if loc == nil {
		return target
	}
	rest := target[loc[1]:]
	if rest != "" && !strings.HasPrefix(rest, "/") {
		return target
	}
	return "https://github.com/" + ChangelogGitHubRepo + rest
}

func resolveChangelogRepositoryPath(targetPath string) (string, bool) {
	normalizedTarget := strings.ReplaceAll(targetPath, "\\", "/")
	var joined string
	// An absolute target is normalized without its leading slashes, and the
	// trailing slash path.posix.normalize keeps survives only when what remains
	// is non-empty and ends with one, so "/./" is "./" while "/", "/a/.." and ""
	// are "." and are rejected below.
	if strings.HasPrefix(normalizedTarget, "/") {
		stripped := strings.TrimLeft(normalizedTarget, "/")
		joined = path.Clean(stripped)
		if stripped != "" && strings.HasSuffix(stripped, "/") && !strings.HasSuffix(joined, "/") {
			joined += "/"
		}
	} else {
		// path.Join cleans its result, which turns "./" into ".", while
		// path.posix.join keeps a trailing slash the target ends with, even when
		// the cleaned result is ".": join(base, "../../") is "./" there and "."
		// here. Concatenate, clean once, then restore the slash.
		joined = path.Clean(changelogLinkBasePath + "/" + normalizedTarget)
		if strings.HasSuffix(normalizedTarget, "/") && !strings.HasSuffix(joined, "/") {
			joined += "/"
		}
	}

	if joined == "." || joined == ".." || strings.HasPrefix(joined, "../") {
		return "", false
	}
	return joined, true
}

func isChangelogDirectoryTarget(originalPath string, repositoryPath string) bool {
	if strings.HasSuffix(originalPath, "/") {
		return true
	}
	basename := path.Base(repositoryPath)
	return !strings.Contains(basename, ".")
}

func normalizeChangelogLinkTarget(target string, tag string) string {
	canonicalTarget := replaceLegacyRepoPrefix(target)
	repoURL := "https://github.com/" + ChangelogGitHubRepo

	for _, route := range []string{"blob", "tree"} {
		for _, branch := range []string{"main", "master"} {
			floatingRefPrefix := repoURL + "/" + route + "/" + branch + "/"
			if rest, ok := strings.CutPrefix(canonicalTarget, floatingRefPrefix); ok {
				canonicalTarget = repoURL + "/" + route + "/" + tag + "/" + rest
			}
		}
	}

	if strings.HasPrefix(canonicalTarget, "#") || strings.HasPrefix(canonicalTarget, "//") ||
		urlSchemeRe.MatchString(canonicalTarget) {
		return canonicalTarget
	}

	parts := splitChangelogLocalTarget(canonicalTarget)
	if parts.pathPart == "" {
		return canonicalTarget
	}
	repositoryPath, ok := resolveChangelogRepositoryPath(parts.pathPart)
	if !ok {
		return canonicalTarget
	}
	route := "blob"
	if isChangelogDirectoryTarget(parts.pathPart, repositoryPath) {
		route = "tree"
	}
	return "https://github.com/" + ChangelogGitHubRepo + "/" + route + "/" + tag + "/" +
		encodeURI(repositoryPath) + parts.query + parts.fragment
}

// encodeURI mirrors JS encodeURI (it leaves the reserved set untouched).
func encodeURI(value string) string {
	var builder strings.Builder
	for _, r := range value {
		if isURIUnreserved(r) {
			builder.WriteRune(r)
			continue
		}
		for _, b := range []byte(string(r)) {
			fmt.Fprintf(&builder, "%%%02X", b)
		}
	}
	return builder.String()
}

func isURIUnreserved(r rune) bool {
	if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
		return true
	}
	switch r {
	case '-', '_', '.', '!', '~', '*', '\'', '(', ')', ';', ',', '/', '?', ':', '@', '&', '=', '+', '$', '#':
		return true
	}
	return false
}

// NormalizeChangelogLinks rewrites the relative links in changelog markdown to
// versioned GitHub URLs.
func NormalizeChangelogLinks(markdown string, version string) string {
	tag := NormalizeTag(version)
	return inlineMarkdownLinkRe.ReplaceAllStringFunc(markdown, func(match string) string {
		groups := inlineMarkdownLinkRe.FindStringSubmatch(match)
		if groups == nil {
			return match
		}
		return groups[1] + normalizeChangelogLinkTarget(groups[2], tag) + groups[3]
	})
}

// ParseChangelog parses the changelog sections from a CHANGELOG.md file.
func ParseChangelog(changelogPath string) []ChangelogEntry {
	content, err := os.ReadFile(changelogPath)
	if err != nil {
		return nil
	}
	lines := strings.Split(DecodeUTF8WithReplacement(content), "\n")
	var entries []ChangelogEntry
	var currentLines []string
	var current *ChangelogEntry

	for _, line := range lines {
		if strings.HasPrefix(line, "## ") {
			if current != nil && len(currentLines) > 0 {
				entry := *current
				entry.Content = strings.TrimSpace(strings.Join(currentLines, "\n"))
				entries = append(entries, entry)
			}
			match := changelogVersionRe.FindStringSubmatch(line)
			if match != nil {
				major, _ := strconv.Atoi(match[1])
				minor, _ := strconv.Atoi(match[2])
				patch, _ := strconv.Atoi(match[3])
				current = &ChangelogEntry{Major: major, Minor: minor, Patch: patch}
				currentLines = []string{line}
			} else {
				current = nil
				currentLines = nil
			}
			continue
		}
		if current != nil {
			currentLines = append(currentLines, line)
		}
	}

	if current != nil && len(currentLines) > 0 {
		entry := *current
		entry.Content = strings.TrimSpace(strings.Join(currentLines, "\n"))
		entries = append(entries, entry)
	}
	return entries
}

// CompareChangelogVersions returns -1, 0, or 1.
func CompareChangelogVersions(v1 ChangelogEntry, v2 ChangelogEntry) int {
	if v1.Major != v2.Major {
		return v1.Major - v2.Major
	}
	if v1.Minor != v2.Minor {
		return v1.Minor - v2.Minor
	}
	return v1.Patch - v2.Patch
}

// leadingVersionPattern matches the major.minor.patch a changelog heading and a
// saved version share (pi v1.5.2 utils/changelog.ts getNewEntries).
var leadingVersionPattern = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)`)

// GetNewChangelogEntries returns the entries newer than lastVersion. ok is false
// when lastVersion has no leading major.minor.patch to compare against; the
// caller then records the current version and shows nothing. Only the leading
// major.minor.patch counts, so a prerelease such as 0.1.5-20261020.7 is 0.1.5
// and its notes are not shown again on every launch (#11703).
func GetNewChangelogEntries(entries []ChangelogEntry, lastVersion string) ([]ChangelogEntry, bool) {
	// String.prototype.trim's whitespace set, not Go's: the saved version can carry
	// a leading BOM, which JavaScript trims and Go's TrimSpace does not.
	parts := leadingVersionPattern.FindStringSubmatch(ai.JSTrim(lastVersion))
	if parts == nil {
		return nil, false
	}
	major, _ := strconv.Atoi(parts[1])
	minor, _ := strconv.Atoi(parts[2])
	patch, _ := strconv.Atoi(parts[3])
	last := ChangelogEntry{Major: major, Minor: minor, Patch: patch}
	var result []ChangelogEntry
	for _, entry := range entries {
		if CompareChangelogVersions(entry, last) > 0 {
			result = append(result, entry)
		}
	}
	return result, true
}
