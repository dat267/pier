package coding

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// Tool tests keyed to upstream tool semantics (truncate.ts, read.ts,
// write.ts, ls.ts, path-utils.ts).

func errorTail(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[len(s)-max:]
}

func execTool(t *testing.T, tool agent.AgentTool, args string) agent.AgentToolResult {
	t.Helper()
	result, err := tool.Execute(context.Background(), "call-1", json.RawMessage(args), nil)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestTruncateHead(t *testing.T) {
	// No truncation under the limits.
	content := "a\nb\nc"
	result := TruncateHead(content, TruncationOptions{})
	if result.Truncated || result.Content != content || result.TotalLines != 3 {
		t.Fatalf("result = %+v", result)
	}

	// Line limit.
	result = TruncateHead("1\n2\n3\n4\n5", TruncationOptions{MaxLines: 2})
	if !result.Truncated || result.TruncatedBy != TruncatedByLines || result.Content != "1\n2" || result.OutputLines != 2 {
		t.Fatalf("result = %+v", result)
	}

	// Byte limit: 50KB cap.
	big := strings.Repeat("x", 3000)
	result = TruncateHead(big+"\nline2\nline3", TruncationOptions{MaxLines: 2000, MaxBytes: 1024})
	if !result.Truncated || result.TruncatedBy != TruncatedByBytes || result.OutputBytes > 1024 {
		t.Fatalf("result = %+v", result)
	}

	// First line exceeding the limit.
	huge := strings.Repeat("y", 60000)
	result = TruncateHead(huge+"\nrest", TruncationOptions{MaxBytes: 1024})
	if !result.FirstLineExceedsLimit || result.Content != "" || result.TruncatedBy != TruncatedByBytes {
		t.Fatalf("result = %+v", result)
	}
}

func TestTruncateTailPartialLastLine(t *testing.T) {
	// A single line longer than the byte limit is tail-truncated partially.
	big := strings.Repeat("z", 60000)
	result := TruncateTail(big, TruncationOptions{MaxBytes: 1024})
	if !result.LastLinePartial || len(result.Content) != 1024 {
		t.Fatalf("result = %+v (len %d)", result, len(result.Content))
	}
	// Keep the END of the line.
	if !strings.HasSuffix(big, result.Content) {
		t.Fatal("tail truncation should keep the end of the line")
	}
}

func TestFormatSize(t *testing.T) {
	cases := map[int64]string{
		512: "512B", 2048: "2.0KB", 3 * 1024 * 1024: "3.0MB",
		// JS Number.toFixed(1) rounds half up, unlike Go's %.1f (half to even).
		1280: "1.3KB", 1280 * 1024: "1.3MB",
	}
	for bytes, want := range cases {
		if got := FormatSize(bytes); got != want {
			t.Fatalf("FormatSize(%d) = %q; want %q", bytes, got, want)
		}
	}
}

func TestReadToolTextAndTruncation(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "sample.txt")
	content := ""
	for i := 1; i <= 100; i++ {
		content += "line " + strconv.Itoa(i) + "\n"
	}
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := CreateReadTool(dir, nil)
	result := execTool(t, tool, `{"path":"sample.txt"}`)
	text := result.Content[0].(ai.TextContent).Text
	if strings.Contains(text, "[Showing lines") {
		t.Fatalf("unexpected truncation: %q", errorTail(text, 100))
	}

	// Offset/limit with continuation notice.
	result = execTool(t, tool, `{"path":"sample.txt","offset":10,"limit":5}`)
	text = result.Content[0].(ai.TextContent).Text
	if !strings.HasPrefix(text, "line 10\n") || !strings.Contains(text, "[87 more lines in file. Use offset=15 to continue.]") {
		t.Fatalf("text tail = %q", errorTail(text, 80))
	}

	// Truncation notice with next offset.
	if err := os.WriteFile(file, []byte(strings.Repeat("line\n", 3000)), 0o644); err != nil {
		t.Fatal(err)
	}
	result = execTool(t, tool, `{"path":"sample.txt"}`)
	text = result.Content[0].(ai.TextContent).Text
	if !strings.Contains(text, "[Showing lines 1-2000 of 3001. Use offset=2001 to continue.]") {
		t.Fatalf("truncation notice missing: %q", errorTail(text, 120))
	}
	var details ReadToolDetails
	if err := json.Unmarshal(result.Details, &details); err != nil {
		t.Fatal(err)
	}
	if details.Truncation == nil || !details.Truncation.Truncated {
		t.Fatalf("details = %s", result.Details)
	}

	// Upstream read.ts passes numeric limits to Array.slice, including negative and fractional values,
	// and any user limit (`limit !== undefined`) gets the remaining-lines notice (pi v1.5.0 read.ts).
	if err := os.WriteFile(file, []byte("a\nb\nc"), 0o644); err != nil {
		t.Fatal(err)
	}
	result = execTool(t, tool, `{"path":"sample.txt","limit":-1}`)
	if got, want := result.Content[0].(ai.TextContent).Text,
		"a\nb\n\n[4 more lines in file. Use offset=0 to continue.]"; got != want {
		t.Fatalf("negative-limit content = %q; want %q", got, want)
	}
	result = execTool(t, tool, `{"path":"sample.txt","limit":1.5}`)
	if got, want := result.Content[0].(ai.TextContent).Text,
		"a\n\n[1.5 more lines in file. Use offset=2.5 to continue.]"; got != want {
		t.Fatalf("fractional limit content = %q; want %q", got, want)
	}
	result = execTool(t, tool, `{"path":"sample.txt","offset":1.5,"limit":1.5}`)
	if got, want := result.Content[0].(ai.TextContent).Text,
		"a\nb\n\n[1 more lines in file. Use offset=3 to continue.]"; got != want {
		t.Fatalf("fractional offset/limit content = %q; want %q", got, want)
	}

	// Offset beyond end.
	if _, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"path":"sample.txt","offset":99999}`), nil); err == nil {
		t.Fatal("expected out-of-bounds error")
	}
}

// Upstream ls.ts sorts lowercased names with localeCompare.
// Upstream ls.ts receives filesystem names as UTF-8 strings from readdir.
func TestLsToolReplacesMalformedUTF8Names(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permits invalid UTF-8 file names")
	}
	dir := t.TempDir()
	name := string([]byte{0xff, 'x'})
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	result := execTool(t, CreateLsTool(dir), `{}`)
	got := result.Content[0].(ai.TextContent).Text
	if got != "(empty directory)" {
		t.Fatalf("ls invalid UTF-8 path = %q; want entry skipped after UTF-8 decoding", got)
	}
}

func TestLsToolUsesLocaleAlphabeticalOrder(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"z", "2", "10", ".a", "-a", "_a", "á", "a", "ä", "a_", "a-", "a."} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	result := execTool(t, CreateLsTool(dir), `{}`)
	got := strings.Split(result.Content[0].(ai.TextContent).Text, "\n")
	want := []string{"_a", "-a", ".a", "10", "2", "a", "á", "ä", "a_", "a-", "a.", "z"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ls order = %q; want %q", got, want)
	}
}

// read.ts decodes file bytes with Buffer.toString("utf-8"), replacing malformed UTF-8.
func TestReadToolReplacesMalformedUTF8(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "invalid.txt")
	if err := os.WriteFile(file, []byte{0xff, 0xff, 'a'}, 0o644); err != nil {
		t.Fatal(err)
	}
	result := execTool(t, CreateReadTool(dir, nil), `{"path":"invalid.txt"}`)
	if got := result.Content[0].(ai.TextContent).Text; got != "\uFFFD\uFFFDa" {
		t.Fatalf("read invalid UTF-8 = %q; want two replacement runes then a", got)
	}
}

func TestReadToolImageDetection(t *testing.T) {
	dir := t.TempDir()
	// A real PNG: the pipeline decodes and re-encodes now, so a bare magic header
	// would take the omission path instead of attaching an image.
	if err := os.WriteFile(filepath.Join(dir, "img.png"), solidPNG(t, 8, 8), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := CreateReadTool(dir, nil)
	result := execTool(t, tool, `{"path":"img.png"}`)
	if len(result.Content) < 2 {
		t.Fatalf("content = %+v, want image content after text", result.Content)
	}
	text := result.Content[0].(ai.TextContent).Text
	if !strings.HasPrefix(text, "Read image file img.png [image/png]") {
		t.Fatalf("text = %q", text)
	}
	img, ok := result.Content[1].(ai.ImageContent)
	if !ok || img.MimeType != "image/png" {
		t.Fatalf("content[1] = %+v", result.Content[1])
	}
}

func TestWriteToolCreatesAndOverwrites(t *testing.T) {
	dir := t.TempDir()
	tool := CreateWriteTool(dir)
	result := execTool(t, tool, `{"path":"sub/dir/new.txt","content":"hello"}`)

	if text := result.Content[0].(ai.TextContent).Text; text != "Successfully wrote to sub/dir/new.txt" {
		t.Fatalf("text = %q", text)
	}
	data, err := os.ReadFile(filepath.Join(dir, "sub", "dir", "new.txt"))
	if err != nil || string(data) != "hello" {
		t.Fatalf("file = %q, %v", data, err)
	}

	// Overwrite.
	result = execTool(t, tool, `{"path":"sub/dir/new.txt","content":"second"}`)
	if text := result.Content[0].(ai.TextContent).Text; text != "Successfully wrote to sub/dir/new.txt" {
		t.Fatalf("overwrite text = %q", text)
	}
	data, err = os.ReadFile(filepath.Join(dir, "sub", "dir", "new.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "second" {
		t.Fatalf("overwrite = %q", data)
	}
}

func TestLsToolSortingAndLimits(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "zeta"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Alpha.txt", ".dot", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tool := CreateLsTool(dir)
	result := execTool(t, tool, `{}`)
	text := result.Content[0].(ai.TextContent).Text
	want := ".dot\nAlpha.txt\nb.txt\nzeta/"
	if text != want {
		t.Fatalf("ls = %q; want %q", text, want)
	}

	// Limit notice.
	result = execTool(t, tool, `{"limit":2}`)
	text = result.Content[0].(ai.TextContent).Text
	if want := ".dot\nAlpha.txt\n\n[2 entries limit reached. Use limit=4 for more]"; text != want {
		t.Fatalf("limit output = %q; want %q", text, want)
	}

	// pi v1.5.2 floors a fractional limit and never goes below 1.
	result = execTool(t, tool, `{"limit":1.5}`)
	text = result.Content[0].(ai.TextContent).Text
	if want := ".dot\n\n[1 entries limit reached. Use limit=2 for more]"; text != want {
		t.Fatalf("fractional limit output = %q; want %q", text, want)
	}
	// A limit of 0 would list nothing, so it means 1.
	result = execTool(t, tool, `{"limit":0}`)
	text = result.Content[0].(ai.TextContent).Text
	if want := ".dot\n\n[1 entries limit reached. Use limit=2 for more]"; text != want {
		t.Fatalf("zero limit output = %q; want %q", text, want)
	}

	// File (not directory).
	if err := os.WriteFile(filepath.Join(dir, "afile"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"path":"afile"}`), nil); err == nil {
		t.Fatal("expected not-a-directory error")
	}
}

func TestPathResolutionVariants(t *testing.T) {
	// The cases below feed POSIX paths and expect POSIX answers (/etc/passwd is
	// absolute, a file:// URL renders as /tmp/...). On Windows neither holds:
	// Node's path.isAbsolute("/etc/passwd") is false there too, so the port's
	// answer is the platform-correct one.
	if runtime.GOOS == "windows" {
		t.Skip("asserts POSIX path semantics")
	}
	dir := t.TempDir()
	// A macOS screenshot names its file with U+2019; the user types the ASCII
	// apostrophe.
	if err := os.WriteFile(filepath.Join(dir, "Capture d\u2019écran.png"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ResolveReadPath("Capture d'écran.png", dir); !strings.HasSuffix(got, "Capture d\u2019écran.png") {
		t.Fatalf("curly-quote fallback = %q; want the U+2019 file", got)
	}
	// Direct path.
	if got := ResolveToCwd("a/b.txt", dir); !strings.HasSuffix(got, filepath.Join("a", "b.txt")) {
		t.Fatalf("resolveToCwd = %q", got)
	}
	// Tilde expansion.
	home := homeDir()
	if got := NormalizePath("~/x", PathInputOptions{}); !strings.HasPrefix(got, home) {
		t.Fatalf("tilde = %q", got)
	}
	// pi v1.11.0 (0eff2eb14, 53128d97f): @ and Unicode spaces are part of the
	// path now, not prefixes or spacing to fold.
	if got := ExpandPath("@my\u00A0file.txt"); got != "@my\u00A0file.txt" {
		t.Fatalf("expandPath = %q", got)
	}
	// file:// URL.
	if got := NormalizePath("file:///tmp/x%20y.txt", PathInputOptions{}); got != "/tmp/x y.txt" {
		t.Fatalf("file URL = %q", got)
	}
	// Inside-cwd relative path.
	if rel, ok := GetCwdRelativePath(filepath.Join(dir, "a.txt"), dir); !ok || rel != "a.txt" {
		t.Fatalf("rel = %q, %v", rel, ok)
	}
	if _, ok := GetCwdRelativePath("/etc/passwd", dir); ok {
		t.Fatal("outside cwd should not be relative")
	}
}

func TestFileMutationQueueSerializesSameFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(file, []byte("0"), 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	order := []string{}
	record := func(event string) {
		mu.Lock()
		order = append(order, event)
		mu.Unlock()
	}

	// The first operation holds the queue until it is released, so the second one's
	// wait is observable without a timer: a sleep here could not promise that the
	// first goroutine had been scheduled, and under a loaded machine it had not, so
	// the second entered first and the test failed while the queue was correct.
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFirst := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseFirst()
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- WithFileMutationQueue(file, func() error {
			close(entered)
			<-release
			record("first-finish")
			return nil
		})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first operation did not enter the mutation queue")
	}

	// Second operation on the same file must wait for the first.
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- WithFileMutationQueue(file, func() error {
			record("second-start")
			return nil
		})
	}()

	releaseFirst()
	waitResult := func(results <-chan error, what string) {
		t.Helper()
		select {
		case err := <-results:
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not finish", what)
		}
	}
	waitResult(firstDone, "first operation")
	waitResult(secondDone, "second operation")
	if len(order) != 2 || order[0] != "first-finish" || order[1] != "second-start" {
		t.Fatalf("order = %v, want [first-finish second-start]", order)
	}
}

// read.ts detects images with detectSupportedImageMimeTypeFromFile, which
// rejects a file with the PNG signature but no IHDR; the port's loose sniffer
// treated it as an image and returned an image-processing note instead of text.
func TestReadToolTreatsInvalidPNGAsText(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fake.png")
	if err := os.WriteFile(path, []byte("\x89PNG\r\n\x1a\nnot really a png"), 0o644); err != nil {
		t.Fatal(err)
	}
	result := execTool(t, CreateReadTool(dir, nil), `{"path":"fake.png"}`)
	got := result.Content[0].(ai.TextContent).Text
	if strings.HasPrefix(got, "Read image file") || !strings.Contains(got, "not really a png") {
		t.Fatalf("read text = %q; want the file content", got)
	}
}

// The read tool picks its lines two ways: in memory for unusual ranges, and
// streaming for the common one. They must select the same lines, or a large file
// and a small one with the same text would show different content. No other test
// covers either function.
func TestTextLineSelectionStreamMatchesBuffer(t *testing.T) {
	dir := t.TempDir()
	contents := map[string]string{
		"plain":     "a\nb\nc\nd",
		"trailing":  "a\nb\n",
		"empty":     "",
		"one":       "only",
		"blankline": "a\n\nb",
		"crlf":      "a\r\nb\r\nc",
		"nul":       "a\x00b\nc",
		"nolf":      "no newline at end",
	}
	checked := 0
	for name, content := range contents {
		path := filepath.Join(dir, name+".txt")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		for start := 0; start <= 12; start++ {
			for _, limit := range []*float64{nil, new(0.0), new(1.0), new(2.0), new(10.0), new(100.0)} {
				limitText := "nil"
				if limit != nil {
					limitText = fmt.Sprint(*limit)
				}
				var limitInt *int
				if limit != nil {
					value := int(*limit)
					limitInt = &value
				}
				if !isStreamableReadRange(new(float64(start)), limit) {
					continue
				}
				streamed, err := selectTextLinesFromStream(context.Background(), path, start, limitInt)
				if err != nil {
					t.Fatalf("%s start=%d limit=%s: %v", name, start, limitText, err)
				}
				buffered := selectTextLinesFromBuffer([]byte(content), float64(start), limit)
				checked++
				if streamed.truncation.Content != buffered.truncation.Content {
					t.Errorf("%s start=%d limit=%s content\n stream=%q\n buffer=%q",
						name, start, limitText, streamed.truncation.Content, buffered.truncation.Content)
				}
				if streamed.totalFileLines != buffered.totalFileLines {
					t.Errorf("%s start=%d limit=%s totalLines stream=%d buffer=%d",
						name, start, limitText, streamed.totalFileLines, buffered.totalFileLines)
				}
			}
		}
	}
	if checked < 200 {
		t.Fatalf("only %d ranges checked", checked)
	}
}

// ls.ts sorts with `entries.sort((a, b) => a.toLowerCase().localeCompare(b.toLowerCase()))`,
// i.e. root collation of the JavaScript-lowered names, stable so names whose
// keys compare equal keep the listing order. A byte sort would put "a-b"
// before "a_b" and every uppercase name before every lowercase one; root
// collation puts "_" between " " and "-" inside a word.
// The order below is what the pinned reference produces for the same input.
func TestSortCaseInsensitiveMatchesNodeLocaleCompare(t *testing.T) {
	names := []string{
		"_a.js", "-x", ".env", "0a", "9z", "a.js", "A.js", "a b", "a-b", "a_b",
		"a.b", "aB", "Ab", "ab", "b.txt", "B.txt", "File1.txt", "file1.txt",
		"file10.txt", "file2.txt", "README.md", "readme.md", "z.js", "Z.js",
	}
	want := []string{
		"_a.js", "-x", ".env", "0a", "9z", "a b", "a_b", "a-b", "a.b", "a.js",
		"A.js", "aB", "Ab", "ab", "b.txt", "B.txt", "File1.txt", "file1.txt",
		"file10.txt", "file2.txt", "README.md", "readme.md", "z.js", "Z.js",
	}
	got := append([]string(nil), names...)
	sortCaseInsensitive(got)
	if !slices.Equal(got, want) {
		t.Fatalf("sorted = %q\nwant    = %q", got, want)
	}
	// Equal keys keep their input order, so the sort is stable and a directory
	// listing's own order shows through for case-only differences.
	tied := []string{"b.txt", "B.txt", "A.js", "a.js"}
	sortCaseInsensitive(tied)
	if wantTied := []string{"A.js", "a.js", "b.txt", "B.txt"}; !slices.Equal(tied, wantTied) {
		t.Fatalf("tied order = %q, want %q", tied, wantTied)
	}
}

// ls.ts assigns details.entryLimitReached before details.truncation, so a
// listing that hits both limits serializes entryLimitReached first.
func TestLsToolDetailsOrderMatchesUpstream(t *testing.T) {
	dir := t.TempDir()
	suffix := strings.Repeat("x", 200)
	for index := range 505 {
		name := fmt.Sprintf("%03d%s", index, suffix)
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	result := execTool(t, CreateLsTool(dir), `{"limit":500}`)
	if !strings.HasPrefix(string(result.Details), `{"entryLimitReached":500,"truncation":`) {
		preview := string(result.Details)
		if len(preview) > 120 {
			preview = preview[:120]
		}
		t.Fatalf("details = %s, want entryLimitReached before truncation", preview)
	}
}

// pi v1.11.0 (0eff2eb14, b6ec42098, 53128d97f) path-utils.ts readCandidates:
// tools keep paths as written, try Unicode-space and macOS spellings only when
// the written path names nothing, and name the spelling found.
func TestFileToolsPreferWrittenSpelling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("asserts POSIX path semantics")
	}
	dir := t.TempDir()
	written := filepath.Join(dir, "meeting\u3000notes.md")
	plain := filepath.Join(dir, "meeting notes.md")
	if err := os.WriteFile(written, []byte("written"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plain, []byte("plain"), 0o644); err != nil {
		t.Fatal(err)
	}
	read := execTool(t, CreateReadTool(dir, nil), `{"path":"meeting\u3000notes.md"}`)
	if text := read.Content[0].(ai.TextContent).Text; text != "written" {
		t.Fatalf("read = %q, want the written spelling", text)
	}
	editResult := execTool(t, CreateEditTool(dir), `{"path":"meeting\u3000notes.md","edits":[{"oldText":"written","newText":"changed"}]}`)
	if text := editResult.Content[0].(ai.TextContent).Text; text != "Successfully replaced 1 block(s) in meeting\u3000notes.md." {
		t.Fatalf("edit text = %q", text)
	}
	if data, _ := os.ReadFile(written); string(data) != "changed" {
		t.Fatalf("written file = %q", data)
	}
	if data, _ := os.ReadFile(plain); string(data) != "plain" {
		t.Fatalf("plain file = %q", data)
	}
	// A fallback spelling is used and named when the written one is absent.
	if err := os.Remove(written); err != nil {
		t.Fatal(err)
	}
	read = execTool(t, CreateReadTool(dir, nil), `{"path":"meeting\u3000notes.md"}`)
	if text := read.Content[0].(ai.TextContent).Text; text != "plain" {
		t.Fatalf("fallback read = %q", text)
	}

	// ENOTDIR on the written path is not absence: no fallback to the other spelling.
	if err := os.WriteFile(filepath.Join(dir, "my\u3000dir"), []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "my dir", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "my dir", "sub", "x.md"), []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := CreateEditTool(dir).Execute(context.Background(), "call",
		[]byte(`{"path":"my\u3000dir/sub/x.md","edits":[{"oldText":"before","newText":"after"}]}`), nil)
	if err == nil || !strings.Contains(err.Error(), "ENOTDIR") {
		t.Fatalf("ENOTDIR edit error = %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "my dir", "sub", "x.md")); string(data) != "before" {
		t.Fatalf("fallback file changed: %q", data)
	}

	// A dangling link named as written wins over a usable other spelling.
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(filepath.Join(dir, "linked notes.md"), []byte("sibling"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("missing-target", filepath.Join(dir, "linked\u3000notes.md")); err != nil {
			t.Fatal(err)
		}
		read, readErr := CreateReadTool(dir, nil).Execute(context.Background(), "call",
			[]byte(`{"path":"linked\u3000notes.md"}`), nil)
		if readErr == nil {
			t.Fatalf("dangling link read = %#v, want failure", read)
		}
	}
}

// pi v1.11.0 (53128d97f) path-utils.ts urlForms: a file URL varies its decoded
// names and writes them back percent-encoded without splitting on a backslash,
// hash, percent escape or tab in a name.
func TestFileURLSpellingsRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("asserts POSIX path semantics")
	}
	dir := t.TempDir()
	for _, given := range []string{"Q%20A\u3000B.md", "Q\\A\u3000B.md", "Q#A\u3000B.md"} {
		expected := filepath.Join(dir, strings.Replace(given, "\u3000", " ", 1))
		if err := os.WriteFile(expected, []byte("before"), 0o644); err != nil {
			t.Fatal(err)
		}
		url := PathToFileURL(filepath.Join(dir, given))
		execTool(t, CreateEditTool(dir), `{"path":`+quoteJSONForTest(t, url)+`,"edits":[{"oldText":"before","newText":"after"}]}`)
		if data, _ := os.ReadFile(expected); string(data) != "after" {
			t.Fatalf("%q through URL = %q", given, data)
		}
	}
}
