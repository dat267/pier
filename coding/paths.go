package coding

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/whatwgurl"
	"golang.org/x/text/unicode/norm"
)

// Port of utils/paths.ts and core/tools/path-utils.ts.

var unicodeSpaces = regexp.MustCompile(`[\x{00A0}\x{2000}-\x{200A}\x{202F}\x{205F}\x{3000}]`)

// PathInputOptions tune path normalization.
type PathInputOptions struct {
	// Trim strips leading/trailing whitespace first.
	Trim bool
	// ExpandTilde expands a leading ~. Nil means upstream's default (true).
	ExpandTilde *bool
	// HomeDir overrides the home directory for ~ expansion.
	HomeDir string
}

// CanonicalizePath resolves to the canonical (real) form following symlinks,
// falling back to the raw path when resolution fails (port of
// canonicalizePath). Node's realpathSync resolves a relative input against
// process.cwd() and always returns an absolute path; filepath.EvalSymlinks
// keeps it relative, so resolve first.
func CanonicalizePath(path string) string {
	original := path
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return original
}

// GetFileRevision returns an opaque file revision string used to detect
// changes without reading the file (port of getFileRevision). It returns
// ("", false) when the file cannot be stat'ed.
//
// dev/ino come from the platform stat structure; on platforms that do not
// expose them (Windows) they are zero, and the size/timestamps still make the
// revision change-detecting.
func GetFileRevision(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	dev, ino := statDeviceInode(info)
	return fmt.Sprintf("%d:%d:%d:%d:%d", dev, ino, info.Size(),
		info.ModTime().UnixNano(), statChangeTimeNano(info)), true
}

// PathExists reports whether the path is accessible.
func PathExists(filePath string) bool {
	_, err := os.Stat(filePath)
	return err == nil
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// NormalizePath normalizes path input: trim, the Windows shell-path rewrite,
// ~ expansion, and file:// URLs (port of normalizePath).
func NormalizePath(input string, options PathInputOptions) string {
	normalized := input
	if options.Trim {
		normalized = ai.JSTrim(normalized)
	}
	if runtime.GOOS == "windows" {
		normalized = NormalizeWindowsShellPath(normalized)
	}
	expandTilde := true
	if options.ExpandTilde != nil {
		expandTilde = *options.ExpandTilde
	}
	if expandTilde {
		home := options.HomeDir
		if home == "" {
			home = homeDir()
		}
		if normalized == "~" {
			return home
		}
		if strings.HasPrefix(normalized, "~/") || (runtime.GOOS == "windows" && strings.HasPrefix(normalized, "~\\")) {
			return joinExpandedHome(home, normalized[2:])
		}
	}
	if strings.HasPrefix(normalized, "file://") {
		if path, err := filePathFromURL(normalized); err == nil {
			return path
		}
	}
	return normalized
}

// joinExpandedHome joins the home directory with the rest of a `~/` path the way
// Node's path.join does: dot segments resolve, but a trailing separator survives
// unless the last segment is "." or "..". filepath.Join always cleans it away.
func joinExpandedHome(home, rest string) string {
	joined := filepath.Join(home, rest)
	trailing := "/"
	if runtime.GOOS == "windows" {
		trailing = "\\"
	}
	separatorSuffix := strings.HasSuffix(rest, "/")
	if runtime.GOOS == "windows" && strings.HasSuffix(rest, "\\") {
		separatorSuffix = true
	}
	if !separatorSuffix {
		return joined
	}
	if strings.HasSuffix(joined, trailing) {
		return joined
	}
	return joined + trailing
}

// /^\/(?:mnt\/|cygdrive\/)?([a-z])(?:\/(.*))?$/i. The reference has no /u flag, so
// `i` folds ASCII only; Go's `(?i)` would fold U+017F (LONG S) onto `s` and
// rewrite `/ſ/x` to the bogus drive path `S:\x` where the reference leaves it
// alone (D742).
var windowsShellPathPattern = regexp.MustCompile(`^/(?:[mM][nN][tT]/|[cC][yY][gG][dD][rR][iI][vV][eE]/)?([a-zA-Z])(?:/(.*))?$`)

// NormalizeWindowsShellPath rewrites an MSYS/Git-Bash/WSL mount path such as
// /c/Users/me, /mnt/c/Users/me or /cygdrive/c/Users/me to C:\Users\me
// (upstream normalizeWindowsShellPath). A UNC path, a path with a backslash,
// or anything else is returned unchanged.
func NormalizeWindowsShellPath(filePath string) string {
	if !strings.HasPrefix(filePath, "/") || strings.HasPrefix(filePath, "//") || strings.Contains(filePath, "\\") {
		return filePath
	}
	match := windowsShellPathPattern.FindStringSubmatch(filePath)
	if match == nil {
		return filePath
	}
	suffix := ""
	if match[2] != "" {
		suffix = strings.ReplaceAll(match[2], "/", "\\")
	}
	return strings.ToUpper(match[1]) + ":\\" + suffix
}

// pathToFileURL converts an absolute path to a file:// URL the way Node's
// pathToFileURL does (runtime.ts advertises pathToFileURL(cwd).href): spaces,
// `#`, `?` and `%` are percent-encoded, and on Windows a drive path becomes
// file:///C:/... while a UNC path keeps its host.
func pathToFileURL(path string) string {
	slashed := filepath.ToSlash(path)
	if runtime.GOOS == "windows" {
		if strings.HasPrefix(slashed, "//") {
			// A UNC path already names the authority: //host/share/... .
			return "file:" + (&url.URL{Path: slashed}).EscapedPath()
		}
		if len(slashed) >= 2 && slashed[1] == ':' {
			slashed = "/" + slashed
		}
	} else if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return whatwgurl.FileURL(slashed)
}

// PathToFileURL exposes pathToFileURL for callers outside this package that
// need Node's file:// URL form (the renderer's tool-path hyperlink).
func PathToFileURL(path string) string { return pathToFileURL(path) }

// openableLinkSchemePattern matches schemes a terminal can open, folding ASCII
// only like the reference's /^(https?|mailto|file):/i.
var openableLinkSchemePattern = regexp.MustCompile(`^(?:[hH][tT][tT][pP][sS]?|[mM][aA][iI][lL][tT][oO]|[fF][iI][lL][eE]):`)

// linkLineSuffixPattern strips line suffixes agents add to file links
// (`a.ts:12`, `a.ts:12:3`, `a.ts#L12`, `a.ts#L12-L15`) that terminals cannot
// open.
var linkLineSuffixPattern = regexp.MustCompile(`(:\d+(:\d+)?|#L\d+(-L?\d+)?)$`)

// ResolveLinkURL returns the URL a terminal can open for a Markdown link href,
// resolving file paths against cwd, or ("", false) when it points nowhere
// (pi v1.11.0 119d5c9e1 packages/coding-agent/src/utils/paths.ts resolveLinkUrl).
func ResolveLinkURL(href string, cwd string) (string, bool) {
	if openableLinkSchemePattern.MatchString(href) {
		return href, true
	}
	// Agents link files with a line suffix that terminals cannot open.
	filePath := linkLineSuffixPattern.ReplaceAllString(href, "")
	if filePath == "" {
		return "", false
	}
	absolutePath := ResolvePath(filePath, cwd, PathInputOptions{})
	if !PathExists(absolutePath) {
		return "", false
	}
	return PathToFileURL(absolutePath), true
}

// filePathFromURL converts a file:// URL to a path (fileURLToPath).
func filePathFromURL(url string) (string, error) {
	const scheme = "file://"
	if !strings.HasPrefix(url, scheme) {
		return "", fmtPathError("not a file URL")
	}
	// WHATWG strips trailing C0 controls/spaces and raw tabs/newlines. A
	// backslash is a path separator for the special file scheme.
	url = strings.TrimRightFunc(url, func(r rune) bool { return r <= 0x20 })
	path := strings.Map(func(r rune) rune {
		switch r {
		case '\t', '\r', '\n':
			return -1
		case '\\':
			return '/'
		default:
			return r
		}
	}, url[len(scheme):])
	// Strip URL metadata before percent-decoding: encoded ?/# are filename
	// characters, not search/hash delimiters (Node fileURLToPath).
	if index := strings.IndexAny(path, "?#"); index >= 0 {
		path = path[:index]
	}
	// file:///abs/path → path starts with '/' (empty host); file://host/path
	// carries a host component. An empty path is the root.
	if path == "" {
		return "/", nil
	}
	if !strings.HasPrefix(path, "/") {
		idx := strings.Index(path, "/")
		if idx < 0 {
			idx = len(path)
		}
		host := path[:idx]
		if isURLWindowsDriveLetter(host) {
			path = "/" + path
		} else {
			path = cmp.Or(path[idx:], "/")
			// WHATWG decodes and lowercases the hostname before checking localhost.
			decodedHost, err := percentDecode(host)
			if err != nil {
				return "", err
			}
			if !strings.EqualFold(decodedHost, "localhost") {
				return "", fmtPathError("file URL with non-localhost host")
			}
		}
	}
	path = normalizeURLPathname(path)
	// Percent-encoded slashes are rejected after URL normalization and before decoding (Node fileURLToPath:
	// "File URL path must not include encoded / characters").
	if hasEncodedSlash(path) {
		return "", fmtPathError("file URL path with an encoded slash")
	}
	decoded, err := percentDecode(path)
	if err != nil {
		return "", err
	}
	if !utf8.ValidString(decoded) {
		return "", fmtPathError("file URL path with invalid UTF-8")
	}
	return decoded, nil
}

// hasEncodedSlash reports whether path contains a percent-encoded "/" (case
// insensitive), which fileURLToPath rejects.
func hasEncodedSlash(path string) bool {
	for index := 0; index+2 < len(path); index++ {
		if path[index] != '%' {
			continue
		}
		if path[index+1] == '2' && (path[index+2] == 'f' || path[index+2] == 'F') {
			return true
		}
	}
	return false
}

// normalizeURLPathname resolves the "." and ".." segments of a URL pathname the
// way the WHATWG URL parser does: an encoded dot counts, segments above the root
// are dropped, a trailing dot segment keeps a trailing slash, and empty segments
// are preserved. The path must be absolute.
func normalizeURLPathname(path string) string {
	segments := strings.Split(path, "/")
	out := make([]string, 0, len(segments))
	for index, segment := range segments {
		last := index == len(segments)-1
		switch {
		case isURLSingleDotSegment(segment):
			if last {
				out = append(out, "")
			}
		case isURLDoubleDotSegment(segment):
			// The first segment is the empty prefix before the root slash.
			driveRoot := len(out) == 2 && isURLWindowsDriveLetter(out[1])
			if len(out) > 1 && !driveRoot {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			if len(out) == 1 && out[0] == "" && isURLWindowsDriveLetter(segment) {
				segment = segment[:1] + ":"
			}
			out = append(out, segment)
		}
	}
	return strings.Join(out, "/")
}

func isURLWindowsDriveLetter(segment string) bool {
	return len(segment) == 2 && ((segment[0] >= 'a' && segment[0] <= 'z') ||
		(segment[0] >= 'A' && segment[0] <= 'Z')) && (segment[1] == ':' || segment[1] == '|')
}

// isURLSingleDotSegment reports "." spelled with a literal or encoded dot
// (WHATWG single-dot path segment).
func isURLSingleDotSegment(segment string) bool {
	return segment == "." || strings.EqualFold(segment, "%2e")
}

// isURLDoubleDotSegment reports ".." where either dot may be encoded.
func isURLDoubleDotSegment(segment string) bool {
	dots := 0
	for index := 0; index < len(segment); {
		switch {
		case index+3 <= len(segment) && segment[index] == '%' && segment[index+1] == '2' &&
			(segment[index+2] == 'e' || segment[index+2] == 'E'):
			index += 3
		case segment[index] == '.':
			index++
		default:
			return false
		}
		dots++
	}
	return dots == 2
}

func percentDecode(s string) (string, error) {
	var out []byte
	for i := 0; i < len(s); i++ {
		if s[i] == '%' {
			if i+2 >= len(s) {
				return "", fmtPathError("invalid percent encoding")
			}
			hi := hexValue(s[i+1])
			lo := hexValue(s[i+2])
			if hi < 0 || lo < 0 {
				return "", fmtPathError("invalid percent encoding")
			}
			out = append(out, byte(hi<<4|lo))
			i += 2
			continue
		}
		out = append(out, s[i])
	}
	return string(out), nil
}

func hexValue(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	default:
		return -1
	}
}

type pathError string

func (e pathError) Error() string { return string(e) }

func fmtPathError(msg string) error { return pathError(msg) }

// ResolvePath resolves a path relative to baseDir (port of resolvePath):
// absolute paths are cleaned; relative paths resolve against the base.
func ResolvePath(input string, baseDir string, options PathInputOptions) string {
	normalized := NormalizePath(input, options)
	normalizedBase := NormalizePath(baseDir, PathInputOptions{})
	if filepath.IsAbs(normalized) {
		return filepath.Clean(normalized)
	}
	resolved := filepath.Join(normalizedBase, normalized)
	if absolute, err := filepath.Abs(resolved); err == nil {
		return absolute
	}
	return filepath.Clean(resolved)
}

// ExpandPath returns filePath with ~ expanded, otherwise as written (port of
// expandPath).
func ExpandPath(filePath string) string {
	return NormalizePath(filePath, PathInputOptions{})
}

// ResolveToCwd resolves a path relative to cwd, as written: what write creates
// (port of resolveToCwd).
func ResolveToCwd(filePath string, cwd string) string {
	return ResolvePath(filePath, cwd, PathInputOptions{})
}

// PathCandidate is one spelling of a path a tool was given and where it places.
type PathCandidate struct {
	// Spelling is the spelling as given, or one varied from it.
	Spelling string
	// AbsolutePath is where Spelling resolves against the tool's cwd.
	AbsolutePath string
}

// ReadCandidates returns where a path given to a tool that needs an existing
// entry may name one, in the order tried: the path as written, then its macOS
// variants, then the path with its Unicode spaces as plain ones and that path's
// variants. Deduplicated by place; the first is the path as written (port of
// readCandidates).
func ReadCandidates(filePath string, cwd string) []PathCandidate {
	candidates := make([]PathCandidate, 0, 10)
	seen := make(map[string]bool, 10)
	for _, spelling := range pathSpellings(filePath) {
		absolutePath := ResolveToCwd(spelling, cwd)
		if seen[absolutePath] {
			continue
		}
		seen[absolutePath] = true
		candidates = append(candidates, PathCandidate{Spelling: spelling, AbsolutePath: absolutePath})
	}
	return candidates
}

func pathSpellings(filePath string) []string {
	if strings.HasPrefix(filePath, "file://") {
		return append([]string{filePath}, fileURLForms(filePath)...)
	}
	return pathForms(filePath)
}

// fileURLForms returns the changed spellings of a file URL: the forms of its
// decoded path, name by name, each name written back percent-encoded, with a
// drive's colon kept.
func fileURLForms(href string) []string {
	parsed, err := url.Parse(whatwgurl.StripWhitespace(href))
	if err != nil || !strings.EqualFold(parsed.Scheme, "file") {
		return nil
	}
	escaped := parsed.EscapedPath()
	if escaped == "" {
		escaped = "/"
	}
	rawNames := strings.Split(escaped, "/")
	decodedNames := make([]string, len(rawNames))
	names := make([][]string, len(rawNames))
	for index, raw := range rawNames {
		decoded, err := url.PathUnescape(raw)
		if err != nil {
			return nil
		}
		decodedNames[index] = decoded
		names[index] = pathForms(decoded)
	}
	formCount := len(names[0])
	changed := make([]string, 0, formCount-1)
	seen := make(map[string]bool, formCount-1)
	for form := 1; form < formCount; form++ {
		allSame := true
		for _, nameForms := range names {
			if nameForms[form] != names[0][0] {
				allSame = false
				break
			}
		}
		if allSame {
			continue
		}
		encoded := make([]string, len(names))
		joinedDecoded := make([]string, len(names))
		for index, nameForms := range names {
			if nameForms[form] == decodedNames[index] {
				encoded[index] = rawNames[index]
			} else {
				encoded[index] = strings.ReplaceAll(encodeURIComponent(nameForms[form]), "%3A", ":")
				encoded[index] = strings.ReplaceAll(encoded[index], "%3a", ":")
			}
			joinedDecoded[index] = nameForms[form]
		}
		varied := *parsed
		varied.RawPath = strings.Join(encoded, "/")
		varied.Path = strings.Join(joinedDecoded, "/")
		// Keep the URL as parsed when RawPath is a valid encoding of Path.
		if unescaped, err := url.PathUnescape(varied.RawPath); err != nil || unescaped != varied.Path {
			varied.RawPath = ""
			varied.Path = strings.Join(joinedDecoded, "/")
		}
		serialized := whatwgurl.Serialize(&varied)
		if !seen[serialized] {
			seen[serialized] = true
			changed = append(changed, serialized)
		}
	}
	return changed
}

// encodeURIComponent percent-encodes a UTF-8 string the way JavaScript's
// encodeURIComponent does.
func encodeURIComponent(value string) string {
	var builder strings.Builder
	for index := 0; index < len(value); index++ {
		c := value[index]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			strings.IndexByte("-_.!~*'()", c) >= 0 {
			builder.WriteByte(c)
			continue
		}
		fmt.Fprintf(&builder, "%%%02X", c)
	}
	return builder.String()
}

const narrowNoBreakSpace = "\u202F"

// macOSScreenshotTimeRegex matches the space before an AM/PM marker, which
// macOS screenshot file names join with a narrow no-break space.
var macOSScreenshotTimeRegex = regexp.MustCompile(` (?i)(AM|PM)\.`)

func variants(filePath string) []string {
	decomposed := norm.NFD.String(filePath)
	return []string{
		filePath,
		macOSScreenshotTimeRegex.ReplaceAllString(filePath, narrowNoBreakSpace+"$1."),
		decomposed,
		strings.ReplaceAll(filePath, "'", "\u2019"),
		strings.ReplaceAll(decomposed, "'", "\u2019"),
	}
}

func pathForms(filePath string) []string {
	first := variants(filePath)
	plain := variants(unicodeSpaces.ReplaceAllString(filePath, " "))
	return append(first, plain...)
}

// PathLookup kinds.
const (
	PathLookupUnchecked = "unchecked"
	PathLookupFound     = "found"
	PathLookupMissing   = "missing"
	PathLookupFailed    = "failed"
)

// PathProbe asks whether a place names an entry. It returns (answer, true, nil)
// for a hit, (_, false, nil) or a syscall.ENOENT error for absence, and any
// other error to end the lookup.
type PathProbe[T any] func(absolutePath string) (answer T, present bool, err error)

// PathLookup is what FindExisting found.
type PathLookup[T any] struct {
	Kind      string
	Candidate PathCandidate
	Answer    T
	Error     error
	Absence   error
}

// IsAbsence reports whether an error says a path names nothing: ENOENT, not
// ENOTDIR (a file where a folder was expected is an entry).
func IsAbsence(err error) bool {
	return errors.Is(err, syscall.ENOENT)
}

// FindExisting returns the first candidate the probe says names an entry, asked
// one at a time in order. It stops with errOperationAborted once ctx aborts,
// before and after every probe (port of findExisting).
func FindExisting[T any](ctx context.Context, candidates []PathCandidate, probe PathProbe[T]) (PathLookup[T], error) {
	written := candidates[0]
	if len(candidates) == 1 {
		return PathLookup[T]{Kind: PathLookupUnchecked, Candidate: written}, nil
	}
	var absence error
	for _, candidate := range candidates {
		if ctxErrOf(ctx) != nil {
			return PathLookup[T]{}, errOperationAborted
		}
		answer, present, err := probe(candidate.AbsolutePath)
		if err != nil {
			if ctxErrOf(ctx) != nil {
				return PathLookup[T]{}, errOperationAborted
			}
			if !IsAbsence(err) {
				return PathLookup[T]{Kind: PathLookupFailed, Candidate: candidate, Error: err}, nil
			}
			if absence == nil {
				absence = err
			}
			present = false
		}
		if ctxErrOf(ctx) != nil {
			return PathLookup[T]{}, errOperationAborted
		}
		if present {
			return PathLookup[T]{Kind: PathLookupFound, Candidate: candidate, Answer: answer}, nil
		}
	}
	return PathLookup[T]{Kind: PathLookupMissing, Candidate: written, Absence: absence}, nil
}

// LocalEntry probes the local filesystem by lstat, so a folder or a dangling
// link named as written wins over another spelling.
func LocalEntry(absolutePath string) (string, bool, error) {
	if _, err := os.Lstat(absolutePath); err != nil {
		return "", false, err
	}
	return "entry", true, nil
}

// Existing probes a check that reports whether the path exists.
func Existing(check func(absolutePath string) bool) PathProbe[string] {
	return func(absolutePath string) (string, bool, error) {
		if check(absolutePath) {
			return "exists", true, nil
		}
		return "", false, nil
	}
}

// Accessible probes an access check whose rejection with ENOENT means absence.
func Accessible(check func(absolutePath string) error) PathProbe[string] {
	return func(absolutePath string) (string, bool, error) {
		if err := check(absolutePath); err != nil {
			if IsAbsence(err) {
				return "", false, err
			}
			return "", false, err
		}
		return "accessible", true, nil
	}
}

// FileLookup is the file a tool that opens one works on, or what failed.
type FileLookup struct {
	Kind      string
	Candidate PathCandidate
	Error     error
}

const (
	FileLookupOK     = "ok"
	FileLookupFailed = "failed"
)

// FindFile finds the file read, edit and edit's preview work on: the first
// candidate that names a local entry, checked with access unless that was the
// probe (local only; port of findFile's local half).
func FindFile(ctx context.Context, candidates []PathCandidate, access func(absolutePath string) error) (FileLookup, error) {
	lookup, err := FindExisting(ctx, candidates, LocalEntry)
	if err != nil {
		return FileLookup{}, err
	}
	if ctxErrOf(ctx) != nil {
		return FileLookup{}, errOperationAborted
	}
	if lookup.Kind == PathLookupFailed {
		return FileLookup{Kind: FileLookupFailed, Candidate: lookup.Candidate, Error: lookup.Error}, nil
	}
	if lookup.Kind == PathLookupMissing {
		absence := lookup.Absence
		if absence == nil {
			absence = os.ErrNotExist
		}
		return FileLookup{Kind: FileLookupFailed, Candidate: lookup.Candidate, Error: absence}, nil
	}
	if err := access(lookup.Candidate.AbsolutePath); err != nil {
		return FileLookup{Kind: FileLookupFailed, Candidate: lookup.Candidate, Error: err}, nil
	}
	return FileLookup{Kind: FileLookupOK, Candidate: lookup.Candidate}, nil
}

// LookupFailure is the error a tool reports when asking about candidate failed
// for another reason than its absence.
func LookupFailure(candidate PathCandidate, err error) error {
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	return fmt.Errorf("Could not check %s: %s", candidate.AbsolutePath, reason)
}

// ResolveReadPath returns the first place of filePath in cwd that names a local
// entry, else the path as written (port of resolveReadPath). For the CLI's
// @file arguments, which then check it themselves.
func ResolveReadPath(filePath string, cwd string) string {
	candidates := ReadCandidates(filePath, cwd)
	for _, candidate := range candidates {
		_, err := os.Lstat(candidate.AbsolutePath)
		if err == nil || !IsAbsence(err) {
			return candidate.AbsolutePath
		}
	}
	return candidates[0].AbsolutePath
}

// GetCwdRelativePath returns the path relative to cwd when inside it
// (port of getCwdRelativePath); "" otherwise.
func GetCwdRelativePath(filePath string, cwd string) (string, bool) {
	resolvedCwd := ResolvePath(cwd, "", PathInputOptions{})
	resolvedPath := ResolvePath(filePath, resolvedCwd, PathInputOptions{})
	rel, err := filepath.Rel(resolvedCwd, resolvedPath)
	if err != nil {
		return "", false
	}
	isInsideCwd := rel == "" || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
	if !isInsideCwd {
		return "", false
	}
	if rel == "" {
		return ".", true
	}
	return rel, true
}

// IsLocalPath reports whether a resource argument names a filesystem path
// rather than a package source (port of isLocalPath). A file: URL counts as
// local, as upstream resolves it.
func IsLocalPath(value string) bool {
	trimmed := ai.JSTrim(value)
	for _, prefix := range []string{"npm:", "git:", "github:", "http:", "https:", "ssh:", "builtin:"} {
		if strings.HasPrefix(trimmed, prefix) {
			return false
		}
	}
	return true
}

// ResolveCLIPaths resolves the local entries of a CLI resource-path list
// against cwd, leaving package sources untouched so a loader can reject them
// with its own message (port of resolveCliPaths). Nil stays nil.
func ResolveCLIPaths(cwd string, paths []string) []string {
	if paths == nil {
		return nil
	}
	out := make([]string, len(paths))
	for i, path := range paths {
		if IsLocalPath(path) {
			out[i] = ResolvePath(path, cwd, PathInputOptions{})
			continue
		}
		out[i] = path
	}
	return out
}

// PathComparisonKey is the path used for comparison: the resolved absolute path,
// case-folded on Windows because Windows paths are case-insensitive. It does not
// touch the filesystem, so callers canonicalize first when symlinks must
// compare equal (pi v1.5.0 paths.ts getPathComparisonKey).
func PathComparisonKey(path string) string {
	resolved := ResolvePath(path, "", PathInputOptions{})
	if runtime.GOOS == "windows" {
		return strings.ToLower(resolved)
	}
	return resolved
}

// PathsEqual reports whether both paths name the same location.
func PathsEqual(left, right string) bool {
	return PathComparisonKey(left) == PathComparisonKey(right)
}

// ResourcePathKey keys a resource path for deduplication: a synthetic path
// keeps its own spelling, a filesystem path is canonicalized (realpath) and
// compared with platform casing (port of source-info.ts getResourcePathKey).
func ResourcePathKey(path string) string {
	if IsSyntheticResourcePath(path) {
		return path
	}
	return PathComparisonKey(CanonicalizePath(path))
}

// IsPathWithin reports whether child is parent or inside it.
func IsPathWithin(parent, child string) bool {
	parentKey := PathComparisonKey(parent)
	childKey := PathComparisonKey(child)
	if childKey == parentKey {
		return true
	}
	// Filesystem roots already end with a separator.
	separator := string(filepath.Separator)
	if !strings.HasSuffix(parentKey, separator) {
		parentKey += separator
	}
	return strings.HasPrefix(childKey, parentKey)
}

// ShortenHomePath replaces a leading home directory with "~" for display.
// Relative paths and paths outside home are returned unchanged (pi v1.5.0
// paths.ts shortenHomePath).
func ShortenHomePath(path, homeDir string) string {
	if homeDir == "" || !filepath.IsAbs(path) || !IsPathWithin(homeDir, path) {
		return path
	}
	absoluteHome, err := filepath.Abs(homeDir)
	if err != nil {
		return path
	}
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	relative, err := filepath.Rel(absoluteHome, absolutePath)
	if err != nil {
		return path
	}
	if relative == "." {
		return "~"
	}
	return "~" + string(filepath.Separator) + relative
}
