package coding

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// find/grep tests against the real fd/rg binaries (the tools' default
// backends). Skipped when the binary is unavailable.

func requireBinary(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s not installed", name)
	}
}

func requireToolText(t *testing.T, result agent.AgentToolResult) (string, agent.AgentToolResult) {
	t.Helper()
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("result = %+v, want one non-error content block", result)
	}
	text, ok := result.Content[0].(ai.TextContent)
	if !ok {
		t.Fatalf("content = %T, want ai.TextContent", result.Content[0])
	}
	return text.Text, result
}

func searchToolText(t *testing.T, tool agent.AgentTool, args string) (string, agent.AgentToolResult) {
	t.Helper()
	return requireToolText(t, execTool(t, tool, args))
}

// pi v1.5.2 (b4afdddf) find.ts floors the limit and asks for one result past it
// (`Math.max(1, Math.floor(limit ?? DEFAULT_LIMIT))`), so a fractional limit no
// longer reaches fd as an invalid --max-results value.
func TestFindToolFloorsFractionalLimitForFD(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX fd test stub")
	}
	argsFile := filepath.Join(t.TempDir(), "args")
	stubDir := t.TempDir()
	stub := filepath.Join(stubDir, "fd")
	script := "#!/bin/sh\nfor arg do\n  if [ \"$arg\" = \"1.5\" ]; then echo 'invalid max-results: 1.5' >&2; exit 2; fi\ndone\nprintf '%s\\n' \"$*\" > " + argsFile + "\nexit 0\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	tool := CreateFindTool(t.TempDir())
	if _, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"pattern":"*.txt","limit":1.5}`), nil); err != nil {
		t.Fatalf("fractional find limit error = %v", err)
	}
	recorded := readFileBytes(t, argsFile)
	if !strings.Contains(string(recorded), "--max-results 2 ") {
		t.Fatalf("fd args = %q; want the floored limit plus one", recorded)
	}
}

// grep.ts:148-149 clamps the context count with
// `Math.min(Math.floor(context), Number.MAX_SAFE_INTEGER)` before handing it to
// rg, because String() must never yield exponent notation. The port floored
// without the clamp, so a finite context beyond the int64 range converted to the
// minimum int and reached rg as a negative --context value (D711).
func TestGrepToolClampsHugeContextToMaxSafeInteger(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX rg test stub")
	}
	argsFile := filepath.Join(t.TempDir(), "args")
	stubDir := t.TempDir()
	stub := filepath.Join(stubDir, "rg")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > " + argsFile + "\nexit 1\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()
	tool := CreateGrepTool(dir)
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"pattern":"x","context":9.3e18}`), nil)
	if err != nil {
		t.Fatalf("huge context grep error = %v", err)
	}
	requireToolText(t, result)
	recorded := string(readFileBytes(t, argsFile))
	if strings.Contains(recorded, "-9223372036854775808") {
		t.Fatalf("rg args = %q; a huge context overflowed to the minimum int", recorded)
	}
	if !strings.Contains(recorded, "--context 9007199254740991") {
		t.Fatalf("rg args = %q; want --context clamped to Number.MAX_SAFE_INTEGER", recorded)
	}
}

// D244: upstream find.ts trims each line before relativizing it, which breaks a
// file whose name legitimately begins or ends with a space. The port keeps the
// whitespace so the returned path stays readable.
func TestFindToolPreservesWhitespaceInFileNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not allow leading/trailing spaces in file names")
	}
	requireBinary(t, "fd")
	dir := t.TempDir()
	name := " spaced "
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, _ := searchToolText(t, CreateFindTool(dir), `{"pattern":"*"}`)
	if got != name {
		t.Fatalf("find path = %q; want %q", got, name)
	}
}

// find.ts consumes fd output through readline's UTF-8 string decoding.
func TestFindToolReplacesMalformedUTF8Paths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permits invalid UTF-8 file names")
	}
	requireBinary(t, "fd")
	dir := t.TempDir()
	name := string([]byte{0xff, 'x'})
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, _ := searchToolText(t, CreateFindTool(dir), `{"pattern":"*"}`)
	if !strings.Contains(got, "\uFFFDx") || strings.Contains(got, name) {
		t.Fatalf("find output path = %q; want replacement-decoded name", got)
	}
}

func TestFindToolGlob(t *testing.T) {
	requireBinary(t, "fd")
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dir, "src/a.ts", "x")
	writeTestFile(t, dir, "src/deep/b.spec.ts", "x")
	writeTestFile(t, dir, "readme.md", "x")

	tool := CreateFindTool(dir)
	text, _ := searchToolText(t, tool, `{"pattern":"*.ts"}`)
	if !strings.Contains(text, "src/a.ts") || strings.Contains(text, "readme.md") {
		t.Fatalf("find = %q", text)
	}

	// Path-containing glob.
	text, _ = searchToolText(t, tool, `{"pattern":"src/**/*.spec.ts"}`)
	if !strings.Contains(text, "src/deep/b.spec.ts") {
		t.Fatalf("find full-path = %q", text)
	}

	// No match.
	text, _ = searchToolText(t, tool, `{"pattern":"*.nope"}`)
	if text != "No files found matching pattern" {
		t.Fatalf("text = %q", text)
	}
}

func TestFindToolRespectsGitignore(t *testing.T) {
	requireBinary(t, "fd")
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ignored"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dir, "ignored/x.ts", "x")
	writeTestFile(t, dir, "keep.ts", "x")
	writeTestFile(t, dir, ".gitignore", "ignored/\n")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil { // make it a git repo
		t.Fatal(err)
	}

	tool := CreateFindTool(dir)
	text, _ := searchToolText(t, tool, `{"pattern":"*.ts"}`)
	if strings.Contains(text, "ignored") {
		t.Fatalf("gitignored file surfaced: %q", text)
	}
	if !strings.Contains(text, "keep.ts") {
		t.Fatalf("text = %q", text)
	}
}

func TestFindRelativizePosix(t *testing.T) {
	if got := RelativizeFindResultPath("/base/sub/f.txt", "/base"); got != "sub/f.txt" {
		t.Fatalf("relativize = %q", got)
	}
	if got := RelativizeFindResultPath("already/relative.txt", "/base"); got != "already/relative.txt" {
		t.Fatalf("relative = %q", got)
	}
}

// pi v1.5.2 grep.ts keeps reading after the limit match so the last match's
// trailing context can arrive, and finishes once another match proves the limit
// cut results off.
func TestGrepToolStopsRipgrepAtMatchLimit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX rg test stub")
	}
	stubDir := t.TempDir()
	stub := filepath.Join(stubDir, "rg")
	first := `{"type":"match","data":{"path":{"text":"` + filepath.Join(stubDir, "match.txt") + `"},"line_number":1,"lines":{"text":"needle\\n"}}}`
	second := `{"type":"match","data":{"path":{"text":"` + filepath.Join(stubDir, "match.txt") + `"},"line_number":2,"lines":{"text":"needle again\\n"}}}`
	script := "#!/bin/sh\nprintf '%s\\n' '" + first + "'\nsleep 0.2\nprintf '%s\\n' '" + second + "'\nexec sleep 30\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stubDir, "match.txt"), []byte("needle\nneedle again\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := CreateGrepTool(stubDir).Execute(ctx, "c", json.RawMessage(`{"pattern":"needle","limit":1}`), nil)
	if err != nil {
		t.Fatalf("grep did not finish after reaching limit: %v", err)
	}
	text, _ := requireToolText(t, result)
	if !strings.Contains(text, "match.txt:1: needle") {
		t.Fatalf("grep output = %q", text)
	}
	if strings.Contains(text, "needle again") || !strings.Contains(text, "1 matches limit reached") {
		t.Fatalf("limit output = %q", text)
	}
}

// pi v1.10.0 23b38e60d core/tools/grep.ts parses readline lines after
// line.trim(), which removes a UTF-8 BOM (U+FEFF); Go TrimSpace keeps it and
// drops the event.
func TestGrepToolTrimsRipgrepLinesLikeJavaScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX rg test stub")
	}
	dir := t.TempDir()
	event := `{"type":"match","data":{"path":{"text":"a.txt"},"line_number":1,"lines":{"text":"needle\n"}}}`
	stubDir := t.TempDir()
	script := "#!/bin/sh\nprintf '\\357\\273\\277%s\\n' '" + event + "'\nexit 0\n"
	stub := filepath.Join(stubDir, "rg")
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	text, _ := searchToolText(t, CreateGrepTool(dir), `{"pattern":"needle"}`)
	if text != "a.txt:1: needle" {
		t.Fatalf("grep output = %q, want %q", text, "a.txt:1: needle")
	}
}

func TestGrepToolMatches(t *testing.T) {
	requireBinary(t, "rg")
	dir := t.TempDir()
	writeTestFile(t, dir, "a.txt", "alpha one\nbeta two\nalpha three\n")
	writeTestFile(t, dir, "b.txt", "nothing here\n")

	tool := CreateGrepTool(dir)
	text, _ := searchToolText(t, tool, `{"pattern":"alpha"}`)
	if !strings.Contains(text, "a.txt:1: alpha one") || !strings.Contains(text, "a.txt:3: alpha three") {
		t.Fatalf("grep = %q", text)
	}
	if strings.Contains(text, "b.txt") {
		t.Fatalf("non-matching file in output: %q", text)
	}

	// pi v1.5.2 floors the limit and never goes below 1.
	text, _ = searchToolText(t, tool, `{"pattern":"alpha","limit":1.5}`)
	if !strings.Contains(text, "a.txt:1: alpha one") || strings.Contains(text, "alpha three") ||
		!strings.Contains(text, "1 matches limit reached. Use limit=2 for more") {
		t.Fatalf("fractional grep limit = %q", text)
	}

	// Literal (non-regex) search: pattern with regex metachars.
	writeTestFile(t, dir, "c.txt", "a.b\naxb\n")
	text, _ = searchToolText(t, tool, `{"pattern":"a.b","literal":true}`)
	if strings.Contains(text, "axb") || !strings.Contains(text, "a.b") {
		t.Fatalf("literal grep = %q", text)
	}

	// ignoreCase.
	text, _ = searchToolText(t, tool, `{"pattern":"ALPHA","ignoreCase":true}`)
	if !strings.Contains(text, "a.txt:1:") {
		t.Fatalf("ignoreCase grep = %q", text)
	}

	// glob filter.
	text, _ = searchToolText(t, tool, `{"pattern":"alpha","glob":"b.txt"}`)
	if text != "No matches found" {
		t.Fatalf("glob grep = %q", text)
	}

	// Context lines.
	text, _ = searchToolText(t, tool, `{"pattern":"beta two","context":1}`)
	if !strings.Contains(text, "a.txt-1- alpha one") || !strings.Contains(text, "a.txt:2: beta two") || !strings.Contains(text, "a.txt-3- alpha three") {
		t.Fatalf("context grep = %q", text)
	}

	// pi v1.5.2 floors the context, so a fraction below one means no context.
	text, _ = searchToolText(t, tool, `{"pattern":"beta two","context":0.5}`)
	if text != "a.txt:2: beta two" {
		t.Fatalf("fractional context grep = %q", text)
	}

	// Long-line truncation.
	writeTestFile(t, dir, "long.txt", strings.Repeat("x", 600)+"NEEDLE\n")
	text, result := searchToolText(t, tool, `{"pattern":"NEEDLE"}`)
	if !strings.Contains(text, "... [truncated]") {
		t.Fatalf("long line = %q", text)
	}
	var details GrepToolDetails
	if err := json.Unmarshal(result.Details, &details); err != nil {
		t.Fatalf("decode details: %v (%s)", err, result.Details)
	}
	if details.LinesTruncated == nil || !*details.LinesTruncated {
		t.Fatalf("details = %s", result.Details)
	}
}

// grep.ts's default context-file reader uses fs.readFile(..., "utf-8").
func TestGrepToolContextReplacesMalformedUTF8(t *testing.T) {
	requireBinary(t, "rg")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "invalid.txt"), []byte{0xff, '\n', 'n', 'e', 'e', 'd', 'l', 'e', '\n'}, 0o644); err != nil {
		t.Fatal(err)
	}
	got, _ := searchToolText(t, CreateGrepTool(dir), `{"pattern":"needle","context":1}`)
	if !strings.Contains(got, "invalid.txt-1- \uFFFD") {
		t.Fatalf("grep context = %q; want replacement rune for invalid byte", got)
	}
}

// grep.ts falls back to the UTF-8 context reader when rg supplies `lines.bytes`.
func TestGrepToolReplacesMalformedUTF8MatchLine(t *testing.T) {
	requireBinary(t, "rg")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "invalid.txt"), []byte{0xff, 'n', 'e', 'e', 'd', 'l', 'e', '\n'}, 0o644); err != nil {
		t.Fatal(err)
	}
	got, _ := searchToolText(t, CreateGrepTool(dir), `{"pattern":"needle"}`)
	if !strings.Contains(got, "invalid.txt:1: \uFFFDneedle") {
		t.Fatalf("grep invalid UTF-8 line = %q; want replacement-decoded match", got)
	}
}

func TestGrepToolErrors(t *testing.T) {
	requireBinary(t, "rg")
	dir := t.TempDir()
	tool := CreateGrepTool(dir)

	// Missing path.
	_, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"pattern":"x","path":"nope/"}`), nil)
	if err == nil || !strings.Contains(err.Error(), "Path not found") {
		t.Fatalf("err = %v", err)
	}

	// Bad regex is an rg error surfaced in-band.
	writeTestFile(t, dir, "a.txt", "x")
	_, err = tool.Execute(context.Background(), "c", json.RawMessage(`{"pattern":"[unclosed"}`), nil)
	if err == nil {
		t.Fatal("bad regex should error")
	}
}

// Upstream find.ts reports spawn failures as "Failed to run fd: ..." through
// child.on("error"); the port must not dereference a process state the failed
// spawn never produced.
// pi v1.10.0 23b38e60d core/tools/find.ts checks the exit code against the
// parsed result count, so a nonzero fd with only a CR line reports the fd error.
func TestFindToolReportsNonzeroExitWithOnlyBlankOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX fd test stub")
	}
	stubDir := t.TempDir()
	stub := filepath.Join(stubDir, "fd")
	script := "#!/bin/sh\nprintf '\\r\\n'\nexit 2\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir)
	tool := CreateFindTool(t.TempDir())
	_, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"pattern":"*.txt"}`), nil)
	if err == nil || err.Error() != "fd exited with code 2" {
		t.Fatalf("find error = %v, want fd exited with code 2", err)
	}
}

func TestFindToolReportsSpawnFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX fd test stub")
	}
	stubDir := t.TempDir()
	stub := filepath.Join(stubDir, "fd")
	if err := os.WriteFile(stub, []byte("not an executable\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	tool := CreateFindTool(t.TempDir())
	_, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"pattern":"*.txt"}`), nil)
	if err == nil || !strings.HasPrefix(err.Error(), "Failed to run fd: ") {
		t.Fatalf("spawn failure error = %v; want Failed to run fd: ...", err)
	}
}

// TestFindFullPathVariable pins the v1.6.0 pattern handling (core/tools/find.ts):
// a path pattern is anchored at the search directory instead of being prefixed
// with "**/", a leading "./" is dropped because fd's full paths never contain
// "/./", and smart case follows the user's pattern, so the search path's own
// letters cannot decide it.
func TestFindFullPathVariable(t *testing.T) {
	cases := []struct {
		name, pattern, searchPath, goos, want string
		fullPath, ignoreCase                  bool
	}{
		{"basename", "*.ts", "/w", "linux", "*.ts", false, false},
		{"relative anchors at the search path", "src/*.ts", "/w", "linux", "/w/src/*.ts", true, true},
		{"leading dot slash dropped", "./src/*.ts", "/w", "linux", "/w/src/*.ts", true, true},
		{"globstar stays unanchored", "**/x.ts", "/w", "linux", "/w/**/x.ts", true, true},
		{"absolute pattern as given", "/src/*.ts", "/w", "linux", "/src/*.ts", true, true},
		// path.isAbsolute is platform-aware: "C:/x" is absolute on Windows only.
		// Upstream calls it on the host platform, so on Linux a drive-letter
		// pattern is a RELATIVE one and is anchored at the search path; treating it
		// as absolute sent fd an unanchored --full-path glob that matches nothing.
		{"drive letter is relative on linux", "C:/x/*.ts", "/w", "linux", "/w/C:/x/*.ts", true, false},
		{"lowercase drive letter is relative on linux", "c:/x/*.ts", "/w", "linux", "/w/c:/x/*.ts", true, true},
		{"non-letter drive prefix is relative on both", "1:/x/*.ts", "/w", "linux", "/w/1:/x/*.ts", true, true},
		{"smart case off for an uppercase pattern", "Src/*.TS", "/w", "linux", "/w/Src/*.TS", true, false},
		{"search path metacharacters are escaped", "src/*.ts", "/w/a[1]/{b}", "linux", `/w/a\[1\]/\{b\}/src/*.ts`, true, true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got, fullPath, ignoreCase := findFullPathVariable(test.pattern, test.searchPath, test.goos)
			if got != test.want || fullPath != test.fullPath || ignoreCase != test.ignoreCase {
				t.Fatalf("findFullPathVariable(%q, %q, %q) = (%q, %v, %v); want (%q, %v, %v)",
					test.pattern, test.searchPath, test.goos, got, fullPath, ignoreCase, test.want, test.fullPath, test.ignoreCase)
			}
		})
	}
}

// The grep tool's contract must not depend on ambient ripgrep configuration.
// Upstream v1.4.0 8c4e87389 (issue #11203): the tool now spawns rg with
// --no-config, so RIPGREP_CONFIG_PATH (a config containing --fixed-strings, say)
// cannot turn a regex search into a literal one.
func TestGrepToolIgnoresRipgrepConfig(t *testing.T) {
	requireBinary(t, "rg")
	dir := t.TempDir()
	configFile := filepath.Join(t.TempDir(), "rg-config")
	if err := os.WriteFile(configFile, []byte("--fixed-strings\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RIPGREP_CONFIG_PATH", configFile)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("aXb\na.b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := CreateGrepTool(dir)
	text, _ := searchToolText(t, tool, `{"pattern":"a.b"}`)
	// A regex search matches both lines; a literal search (what the config would
	// force) matches only the second.
	if !strings.Contains(text, "aXb") {
		t.Fatalf("grep honored RIPGREP_CONFIG_PATH --fixed-strings, so the regex became literal: %q", text)
	}
	if !strings.Contains(text, "a.b") {
		t.Fatalf("regex search lost its match: %q", text)
	}
}

// pi v1.5.0 grep.ts normalizes only CRLF when it reads a file for context, so a
// lone CR does not start a new line and the line numbers that follow it stay
// those ripgrep reported (the output still strips the CR itself).
func TestGrepToolDoesNotSplitOnLoneCarriageReturn(t *testing.T) {
	requireBinary(t, "rg")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mac.txt"), []byte("alpha\rbeta\ngamma\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := CreateGrepTool(dir)
	text, _ := searchToolText(t, tool, `{"pattern":"gamma"}`)
	if !strings.Contains(text, "mac.txt:2: gamma") {
		t.Fatalf("grep = %q", text)
	}
	if strings.Contains(text, "mac.txt:3:") {
		t.Fatalf("a lone CR split the file: %q", text)
	}
}

// fd accepts --max-results up to the platform's usize, which is wider than
// int64, so a JSON number from a tool call can be too large for the index the
// port slices with. pi v1.5.2 find.ts slices with a JavaScript number: it
// clamps to the collection instead of overflowing.
func TestFindToolSurvivesALimitWiderThanInt64(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX executable stub")
	}
	// A stub fd keeps the test independent of an installed binary: CI has none,
	// and the overflow is in pier's slicing of the lines fd returns. The stub
	// runs with PATH set to `bin` alone, so it may use only shell builtins:
	// Android's sh has no printf builtin and cannot reach toybox printf without
	// a real PATH (the stub then exits 127 with "printf: inaccessible or not
	// found").
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "fd"), []byte("#!/bin/sh\necho a.txt\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	dir := t.TempDir()
	writeTestFile(t, dir, "a.txt", "x")
	tool := CreateFindTool(dir)
	for _, limit := range []string{"10000000000000000000", "9223372036854775808"} {
		params := json.RawMessage(`{"pattern":"*","limit":` + limit + `}`)
		result, err := tool.Execute(context.Background(), "call-1", params, nil)
		if err != nil {
			t.Fatalf("limit %s: %v", limit, err)
		}
		if text, _ := requireToolText(t, result); text != "a.txt" {
			t.Fatalf("limit %s: output = %q, want %q", limit, text, "a.txt")
		}
	}
}

// pi v1.5.2 (b4afdddf) packages/coding-agent/src/core/tools/find.ts
// relativizeFindResultPath uses path.relative, which returns "" for equal paths and
// for a path equal to the base plus a trailing separator, so the function yields ""
// and "/" respectively (the separator is re-appended only when the relative path
// does not already end in one). Go's filepath.Rel returns "." for both, and the port
// passed it through, yielding "." and "./". The reachable shapes (a file or directory
// under the search root, with or without a trailing separator) already agree; these
// two are the exported function's remaining edges.
func TestRelativizeFindResultPathMatchesNodeForEqualPaths(t *testing.T) {
	for _, tc := range []struct {
		result, search, want string
	}{
		{"/a/b", "/a/b", ""},
		{"/a/b/", "/a/b", "/"},
		{"/a/b/c.txt", "/a/b", "c.txt"},
		{"/a/b/sub", "/a/b", "sub"},
		{"/a/b/sub/", "/a/b", "sub/"},
		{"/other/x", "/a/b", "../../other/x"},
		{"rel/p", "/a/b", "rel/p"},
	} {
		if got := RelativizeFindResultPath(tc.result, tc.search); got != tc.want {
			t.Errorf("RelativizeFindResultPath(%q, %q) = %q, want %q", tc.result, tc.search, got, tc.want)
		}
	}
}

// Upstream added a Windows-only branch in 463b8f893 (#11972): fd before 10.5.1
// never matches --full-path globs on Windows and workarounds for that break on
// 10.5.1 itself (sharkdp/fd#2067), so pi cannot rely on either version there.
// On Windows fd lists every entry and minimatch matches the path pattern, with
// `*` matching dotfiles, `+(a|b)` literal and smart case. A trailing "/**"
// becomes "/**/*" because minimatch's "src/**" also matches "src" itself and
// fd's does not. findFullPathVariable must therefore NOT fold the pattern for
// fd on Windows: the [/\\] separator-class rewrite this port invented appears
// nowhere in the reference and produced a glob fd never matched.
func TestFindWindowsPathPatternUsesTheMatcher(t *testing.T) {
	cases := []struct {
		name, formula, searchPath, wantMatcher string
		wantRelative                           bool
	}{
		// A path pattern keeps "/" on Windows and is matched against the result
		// relative to the search root.
		{"relative path pattern", "src/*.ts", `C:\w`, "src/*.ts", true},
		{"relative path pattern keeps case", "Src/*.TS", `C:\w`, "Src/*.TS", true},
		{"trailing globstar becomes a file glob", "src/**", `C:\w`, "src/**/*", true},
		{"backslashes normalize to slashes", `src\**\*.ts`, `C:\w`, "src/**/*.ts", true},
		{"leading dot slash dropped", "./src/*.ts", `C:\w`, "src/*.ts", true},
		// A basename pattern needs no matcher: fd matches basenames on every
		// version, so it keeps the plain --glob path.
		{"basename pattern", "*.ts", `C:\w`, "", false},
		// An absolute pattern is matched against the absolute path as given.
		{"absolute pattern", `C:\w\*.ts`, `C:\w`, `C:/w/*.ts`, false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			matcher, relative := findWindowsPathMatcher(test.formula, test.searchPath)
			if matcher != test.wantMatcher || relative != test.wantRelative {
				t.Fatalf("findWindowsPathMatcher(%q, %q) = (%q, %v), want (%q, %v)",
					test.formula, test.searchPath, matcher, relative, test.wantMatcher, test.wantRelative)
			}
		})
	}
}

// Reference: pi v1.7.0 (fb0fe823), core/tools/grep.ts:71-75 decodeRgText reads a
// ripgrep `bytes` field with Buffer.from(data, "base64"). That decoder ignores
// characters outside the alphabet, accepts either alphabet and needs no
// padding, so a line whose text arrives unpadded or space-separated still shows.
// D699: Go's StdEncoding rejected those and the line printed with empty text;
// the decoder reused here is the one M290 verified against Buffer.from.
func TestDecodeRgTextDecodesLikeBufferFromBase64(t *testing.T) {
	for _, testCase := range []struct{ name, encoded, want string }{
		{"standard padding", "Y2Fm6Qo=", "caf\uFFFD\n"},
		{"missing padding tolerated by Buffer.from", "Y2Fm6Qo", "caf\uFFFD\n"},
		{"embedded space ignored by Buffer.from", "Y2Fm6 Qo=", "caf\uFFFD\n"},
		{"line without padding that decodes fully", "aGVsbG8", "hello"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := decodeRgText(nil, testCase.encoded); got != testCase.want {
				t.Fatalf("decodeRgText(%q) = %q, want %q", testCase.encoded, got, testCase.want)
			}
		})
	}
	// A `text` field always wins over `bytes`.
	text := "from text"
	if got := decodeRgText(&text, "Y2Fm6Qo="); got != "from text" {
		t.Fatalf("a text field did not win: %q", got)
	}
}

// D862: find.ts trims every fd line (`rawLine.replace(/\r$/, "").trim()`), so a
// name with trailing whitespace comes back as a path that does not exist and a
// later read fails. fd prints absolute paths, where whitespace can only come
// from the name itself, so the port strips the CR alone (pi v1.10.0 23b38e60d
// core/tools/find.ts).
func TestFindKeepsWhitespaceInFileNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX fd test stub")
	}
	dir := t.TempDir()
	name := filepath.Join(dir, "tail ")
	bin := t.TempDir()
	script := "#!/bin/sh\necho '" + name + "'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "fd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	writeTestFile(t, dir, "tail ", "x")

	tool := CreateFindTool(dir)
	result, err := tool.Execute(context.Background(), "call-1", json.RawMessage(`{"pattern":"*"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := requireToolText(t, result); got != "tail " {
		t.Fatalf("find output = %q, want %q", got, "tail ")
	}
}

// pi v1.10.0 23b38e60d core/tools/find.ts assigns
// details.resultLimitReached before details.truncation.
func TestFindToolDetailsOrderMatchesUpstream(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX fd test stub")
	}
	stubDir := t.TempDir()
	script := "#!/bin/sh\nprintf '%030000d\\n' 0 0 0\nexit 0\n"
	if err := os.WriteFile(filepath.Join(stubDir, "fd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	result := execTool(t, CreateFindTool(t.TempDir()), `{"pattern":"*","limit":2}`)
	if !strings.HasPrefix(string(result.Details), `{"resultLimitReached":2,"truncation":`) {
		preview := string(result.Details)
		if len(preview) > 120 {
			preview = preview[:120]
		}
		t.Fatalf("details = %s, want resultLimitReached before truncation", preview)
	}
}

// pi v1.10.0 23b38e60d core/tools/grep.ts assigns
// details.matchLimitReached before details.truncation before
// details.linesTruncated.
func TestGrepToolDetailsOrderMatchesUpstream(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX rg test stub")
	}
	stubDir := t.TempDir()
	script := `#!/bin/sh
i=1
while [ $i -le 101 ]; do
  printf '{"type":"match","data":{"path":{"text":"file.txt"},"line_number":%d,"lines":{"text":"%0600d"}}}\n' "$i" 0
  i=$((i+1))
done
exit 0
`
	if err := os.WriteFile(filepath.Join(stubDir, "rg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	result := execTool(t, CreateGrepTool(t.TempDir()), `{"pattern":"x","limit":100}`)
	if !strings.HasPrefix(string(result.Details), `{"matchLimitReached":100,"truncation":`) {
		preview := string(result.Details)
		if len(preview) > 120 {
			preview = preview[:120]
		}
		t.Fatalf("details = %s, want matchLimitReached before truncation", preview)
	}

	stubDir = t.TempDir()
	script = `#!/bin/sh
printf '{"type":"match","data":{"path":{"text":"file.txt"},"line_number":1,"lines":{"text":"%0600d"}}}\n'
printf '{"type":"match","data":{"path":{"text":"file.txt"},"line_number":2,"lines":{"text":"%0600d"}}}\n'
exit 0
`
	if err := os.WriteFile(filepath.Join(stubDir, "rg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	result = execTool(t, CreateGrepTool(t.TempDir()), `{"pattern":"x","limit":1}`)
	if string(result.Details) != `{"matchLimitReached":1,"linesTruncated":true}` {
		t.Fatalf("details = %s, want matchLimitReached before linesTruncated", result.Details)
	}
}

// pi v1.11.0 (0eff2eb14, b6ec42098, 53128d97f) path-utils.ts readCandidates:
// ls, find and grep find their path by the same rule; a dangling link named as
// written wins over another spelling, and a missing spelling falls back.
func TestSearchToolsPreferWrittenSpelling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("asserts POSIX path semantics")
	}
	if _, err := exec.LookPath("fd"); err != nil {
		if _, err := exec.LookPath("fdfind"); err != nil {
			t.Skip("fd not installed")
		}
	}
	requireBinary(t, "rg")
	dir := t.TempDir()
	// Fallback to the plain-space spelling when the Unicode-space spelling is absent.
	if err := os.Mkdir(filepath.Join(dir, "search dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "search dir", "needle.txt"), []byte("needle"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateFindTool(dir).Execute(context.Background(), "c", json.RawMessage(`{"pattern":"*.txt","path":"search\u3000dir"}`), nil); err != nil {
		t.Fatalf("find fallback error = %v", err)
	}
	got, _ := searchToolText(t, CreateGrepTool(dir), `{"pattern":"needle","path":"search\u3000dir"}`)
	if !strings.Contains(got, "needle.txt:1: needle") {
		t.Fatalf("grep fallback = %q", got)
	}
	if err := os.Symlink("missing", filepath.Join(dir, "my\u3000dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "my dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "my dir", "needle.txt"), []byte("needle"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, tool := range map[string]agent.AgentTool{
		"ls":   CreateLsTool(dir),
		"find": CreateFindTool(dir),
		"grep": CreateGrepTool(dir),
	} {
		args := `{"path":"my\u3000dir","pattern":"needle"}`
		if name == "ls" {
			args = `{"path":"my\u3000dir"}`
		}
		if _, err := tool.Execute(context.Background(), "c", json.RawMessage(args), nil); err == nil {
			t.Fatalf("%s accepted dangling link instead of failing on the written spelling", name)
		}
	}
}

// Reference: pi v1.11.0 968e93846 core/tools/find.ts:321 and core/tools/grep.ts:319
// use `stderr.trim() || ...`. JavaScript's trim strips U+FEFF and keeps U+0085,
// where strings.TrimSpace does the opposite.
func TestSearchToolErrorMessagesTrimStderrLikeJavaScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell stubs")
	}
	for _, testCase := range []struct {
		name   string
		binary string
		stderr string
		want   string
	}{
		{"fd BOM-only stderr falls back", "fd", `\357\273\277`, "fd exited with code 2"},
		{"rg BOM-only stderr falls back", "rg", `\357\273\277`, "ripgrep exited with code 2"},
		{"fd NEL is not trimmed", "fd", `\302\205\342\200\242`, "\u0085\u2022"},
		{"rg NEL is not trimmed", "rg", `\302\205\342\200\242`, "\u0085\u2022"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			stubDir := t.TempDir()
			stub := filepath.Join(stubDir, testCase.binary)
			script := "#!/bin/sh\nprintf '" + testCase.stderr + "' >&2\nexit 2\n"
			if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			dir := t.TempDir()
			var tool agent.AgentTool
			if testCase.binary == "fd" {
				tool = CreateFindTool(dir)
			} else {
				tool = CreateGrepTool(dir)
			}
			_, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"pattern":"*.txt"}`), nil)
			if err == nil || err.Error() != testCase.want {
				t.Fatalf("error = %v, want %q", err, testCase.want)
			}
		})
	}
}
