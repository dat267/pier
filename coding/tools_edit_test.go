package coding

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Edit tool tests keyed to upstream's match semantics (the tool description
// itself is the spec: unique, non-overlapping, matched against the original).

func writeTestFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// edit.ts decodes file bytes with Buffer.toString("utf-8") before applying replacements.
func TestEditReplacesMalformedUTF8WhenRewritingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte{0xff, '\n', 't', 'a', 'r', 'g', 'e', 't', '\n'}, 0o644); err != nil {
		t.Fatal(err)
	}
	tool := CreateEditTool(dir)
	if _, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[{"oldText":"target","newText":"changed"}]}`), nil); err != nil {
		t.Fatal(err)
	}
	got := readFileBytes(t, path)
	if string(got) != "\uFFFD\nchanged\n" {
		t.Fatalf("rewritten file = %q; want replacement-decoded content", got)
	}
}

func TestEditSingleReplacement(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "f.txt", "alpha\nbeta\ngamma\n")

	tool := CreateEditTool(dir)
	result, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[{"oldText":"beta","newText":"BETA"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	data := readFileBytes(t, filepath.Join(dir, "f.txt"))
	if string(data) != "alpha\nBETA\ngamma\n" {
		t.Fatalf("file = %q", data)
	}
	var details EditToolDetails
	if err := json.Unmarshal(result.Details, &details); err != nil {
		t.Fatal(err)
	}
	// The diff format is +/- <lineNum> <line>.
	if !strings.Contains(details.Diff, "-2 beta") || !strings.Contains(details.Diff, "+2 BETA") {
		t.Fatalf("diff = %q", details.Diff)
	}
	if details.FirstChangedLine == nil || *details.FirstChangedLine != 2 {
		t.Fatalf("firstChangedLine = %v", details.FirstChangedLine)
	}
	// jsdiff FILE_HEADERS_ONLY emits the file headers without the index or
	// underline lines (upstream generateUnifiedPatch).
	if !strings.HasPrefix(details.Patch, "--- f.txt\n+++ f.txt\n") || !strings.Contains(details.Patch, "@@ -1,3 +1,3 @@") {
		t.Fatalf("patch = %q", details.Patch)
	}
}

func TestEditMatchedAgainstOriginalNotIncremental(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "f.txt", "a\nb\nc\n")

	// Two edits both matched against the original; disjoint order-independent.
	tool := CreateEditTool(dir)
	_, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[
		{"oldText":"c","newText":"C"},
		{"oldText":"a","newText":"A"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	data := readFileBytes(t, filepath.Join(dir, "f.txt"))
	if string(data) != "A\nb\nC\n" {
		t.Fatalf("file = %q", data)
	}
}

func TestEditUniqueRequirement(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "f.txt", "dup\ndup\nunique\n")

	tool := CreateEditTool(dir)
	_, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[{"oldText":"dup","newText":"x"}]}`), nil)
	if err == nil || !strings.Contains(err.Error(), "must be unique") || !strings.Contains(err.Error(), "Found 2 occurrences") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditOverlapDetection(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "f.txt", "hello world\n")

	tool := CreateEditTool(dir)
	_, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[
		{"oldText":"hello wo","newText":"1"},
		{"oldText":"lo wor","newText":"2"}]}`), nil)
	if err == nil || !strings.Contains(err.Error(), "overlap in f.txt") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditNotFound(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "f.txt", "content\n")

	tool := CreateEditTool(dir)
	_, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[{"oldText":"missing","newText":"x"}]}`), nil)
	if err == nil || !strings.Contains(err.Error(), "must match exactly including all whitespace") {
		t.Fatalf("err = %v", err)
	}

	// Multi-edit error names the index.
	_, err = tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[
		{"oldText":"content","newText":"1"},
		{"oldText":"nope","newText":"2"}]}`), nil)
	if err == nil || !strings.Contains(err.Error(), "edits[1]") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditNoChangeError(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "f.txt", "same\n")

	tool := CreateEditTool(dir)
	_, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[{"oldText":"same","newText":"same"}]}`), nil)
	if err == nil || !strings.Contains(err.Error(), "produced identical content") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditEmptyOldText(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "f.txt", "x\n")

	tool := CreateEditTool(dir)
	_, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[{"oldText":"","newText":"y"}]}`), nil)
	if err == nil || !strings.Contains(err.Error(), "oldText must not be empty") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditFuzzyMatching(t *testing.T) {
	dir := t.TempDir()
	// Trailing whitespace + smart quotes in the FILE; clean oldText.
	writeTestFile(t, dir, "f.txt", "say \u201Chello\u201D   \nnext\n")

	tool := CreateEditTool(dir)
	// oldText uses plain quotes and no trailing spaces — fuzzy match must find it.
	_, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[{"oldText":"say \"hello\"","newText":"said hi"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	data := readFileBytes(t, filepath.Join(dir, "f.txt"))
	// The fuzzy path preserves unchanged lines byte-for-byte; the touched
	// line is rewritten from the normalized base.
	if !strings.Contains(string(data), "said hi") || !strings.Contains(string(data), "next\n") {
		t.Fatalf("file = %q", data)
	}
}

func TestEditCRLFPreserved(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "f.txt", "alpha\r\nbeta\r\n")

	tool := CreateEditTool(dir)
	_, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[{"oldText":"beta","newText":"B"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	data := readFileBytes(t, filepath.Join(dir, "f.txt"))
	if string(data) != "alpha\r\nB\r\n" {
		t.Fatalf("file = %q", data)
	}
}

func TestEditBOMPreserved(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "f.txt", "\uFEFFalpha\n")

	tool := CreateEditTool(dir)
	_, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[{"oldText":"alpha","newText":"A"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	data := readFileBytes(t, filepath.Join(dir, "f.txt"))
	if string(data) != "\uFEFFA\n" {
		t.Fatalf("file = %q", data)
	}
}

func TestPrepareEditArgumentsShims(t *testing.T) {
	// JSON-string edits.
	got := PrepareEditArguments(json.RawMessage(`{"path":"p","edits":"[{\"oldText\":\"a\",\"newText\":\"b\"}]"}`))
	var decoded struct {
		Edits []Edit `json:"edits"`
	}
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Edits) != 1 || decoded.Edits[0].OldText != "a" {
		t.Fatalf("string edits = %s", got)
	}

	// Single edit object.
	got = PrepareEditArguments(json.RawMessage(`{"path":"p","edits":{"oldText":"a","newText":"b"}}`))
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Edits) != 1 || decoded.Edits[0].NewText != "b" {
		t.Fatalf("single object = %s", got)
	}

	// Legacy flat shape.
	got = PrepareEditArguments(json.RawMessage(`{"path":"p","oldText":"a","newText":"b"}`))
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Edits) != 1 || decoded.Edits[0].OldText != "a" {
		t.Fatalf("legacy = %s", got)
	}
}

// The access check reports the Node error code (upstream
// `Error code: ${error.code}`), not a hardcoded ENOENT.
func TestEditMissingFileReportsNodeErrorCode(t *testing.T) {
	dir := t.TempDir()
	tool := CreateEditTool(dir)
	_, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"gone.txt","edits":[{"oldText":"a","newText":"b"}]}`), nil)
	if err == nil || !strings.Contains(err.Error(), "Could not edit file: gone.txt. Error code: ENOENT.") {
		t.Fatalf("err = %v", err)
	}
}

// Upstream prepareEditArguments spreads the input and folds legacy fields in
// place, so the prepared JSON keeps the caller's key order and writes
// oldText before newText (visible in RPC tool_execution_start args).
func TestPrepareEditArgumentsPreservesKeyOrder(t *testing.T) {
	cases := []struct{ input, want string }{
		{`{"path":"f","oldText":"a","newText":"b"}`, `{"path":"f","edits":[{"oldText":"a","newText":"b"}]}`},
		{`{"path":"f","edits":[{"oldText":"a","newText":"b"}],"oldText":"c","newText":"d"}`, `{"path":"f","edits":[{"oldText":"a","newText":"b"},{"oldText":"c","newText":"d"}]}`},
		{`{"path":"f","edits":"[{\"oldText\":\"a\",\"newText\":\"b\"}]"}`, `{"path":"f","edits":[{"oldText":"a","newText":"b"}]}`},
		{`{"edits":{"oldText":"a","newText":"b"},"path":"f"}`, `{"edits":[{"oldText":"a","newText":"b"}],"path":"f"}`},
	}
	for _, test := range cases {
		got := string(PrepareEditArguments(json.RawMessage(test.input)))
		if got != test.want {
			t.Fatalf("PrepareEditArguments(%s) = %s; want %s", test.input, got, test.want)
		}
	}
}

// D654: upstream returns { ...rest, edits }. The spread copies `edits` before
// the explicit property overwrites it, and JavaScript keeps the first insertion
// position of an existing key, so a folded legacy oldText/newText leaves edits
// where the caller sent it (pi v1.10.0 23b38e60d core/tools/edit.ts
// prepareEditArguments).
func TestPrepareEditArgumentsKeepsEditsInPlaceWhenFoldingLegacyFields(t *testing.T) {
	cases := []struct{ input, want string }{
		{`{"edits":[{"oldText":"a","newText":"b"}],"path":"f","oldText":"c","newText":"d"}`,
			`{"edits":[{"oldText":"a","newText":"b"},{"oldText":"c","newText":"d"}],"path":"f"}`},
		{`{"edits":{"oldText":"a","newText":"b"},"path":"f","oldText":"c","newText":"d"}`,
			`{"edits":[{"oldText":"a","newText":"b"},{"oldText":"c","newText":"d"}],"path":"f"}`},
		{`{"edits":{"oldText":"a","newText":"b"},"path":"f"}`,
			`{"edits":[{"oldText":"a","newText":"b"}],"path":"f"}`},
		// A path that never had edits still appends it last.
		{`{"path":"f","oldText":"c","newText":"d"}`,
			`{"path":"f","edits":[{"oldText":"c","newText":"d"}]}`},
	}
	for _, test := range cases {
		if got := string(PrepareEditArguments(json.RawMessage(test.input))); got != test.want {
			t.Errorf("PrepareEditArguments(%s) = %s; want %s", test.input, got, test.want)
		}
	}
}

// pi v1.5.0 edit.ts replaces the four v1.4.0 edit guidelines with two.
func TestEditToolPromptGuidelinesMatchV150(t *testing.T) {
	want := []string{
		"Use edit for targeted changes. Batch changes to one file in a single call.",
		"Each edits[].oldText must exactly and uniquely match the original file. Keep matches short and non-overlapping; merge nearby changes without including large unchanged regions.",
	}
	if !reflect.DeepEqual(EditToolSystemPromptGuidelines, want) {
		t.Fatalf("guidelines = %q", EditToolSystemPromptGuidelines)
	}
}

// edit.ts checks the target with fsAccess(R_OK|W_OK) before reading, so an
// existing file the process may not read or write is refused as
// "Could not edit file: <path>. Error code: EACCES." rather than with the
// platform's read/write error.
func TestEditReportsPermissionRefusalLikeUpstream(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root bypasses the permission check")
	}
	for _, mode := range []os.FileMode{0o444, 0o000} {
		dir := t.TempDir()
		path := filepath.Join(dir, "f.txt")
		if err := os.WriteFile(path, []byte("alpha\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if file, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			file.Close()
			t.Skip("the filesystem ignores file modes")
		}
		tool := CreateEditTool(dir)
		_, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[{"oldText":"alpha","newText":"beta"}]}`), nil)
		if err == nil {
			t.Fatalf("mode %o: edit succeeded", mode)
		}
		if want := "Could not edit file: f.txt. Error code: EACCES."; err.Error() != want {
			t.Fatalf("mode %o: error = %q; want %q", mode, err.Error(), want)
		}
	}
}

// pi v1.10.0 23b38e60d core/tools/edit.ts awaits ops.access(R_OK|W_OK)
// before reading the file and matching edits. On a readable but read-only
// file, a non-matching edit must report the access refusal, not the match
// failure.
func TestEditChecksAccessBeforeMatchingOnReadOnlyFile(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root bypasses the permission check")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	if file, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		file.Close()
		t.Skip("the filesystem ignores file modes")
	}
	tool := CreateEditTool(dir)
	_, err := tool.Execute(nil, "c", json.RawMessage(`{"path":"f.txt","edits":[{"oldText":"nomatch","newText":"beta"}]}`), nil)
	if err == nil {
		t.Fatal("edit succeeded on a read-only file")
	}
	if want := "Could not edit file: f.txt. Error code: EACCES."; err.Error() != want {
		t.Fatalf("error = %q; want %q", err.Error(), want)
	}
}
