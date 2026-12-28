package coding

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The session index scanner loads a session by extracting per-line metadata
// and the message member's byte span without a structural JSON decode: message
// entries are 98% of a real session file's bytes and are complete with just
// their base fields plus the raw message. The scanner must be exactly
// equivalent to the full decode for metadata, and must fall back (ok=false) on
// any line whose shape it does not fully understand.

func TestScanSessionLineMatchesFullDecode(t *testing.T) {
	cases := []struct {
		name    string
		line    string
		wantOK  bool
		wantTyp string
		wantID  string
	}{
		{"plain message", `{"type":"message","id":"e1","parentId":null,"timestamp":"t","message":{"role":"user","content":"hi"}}`, true, "message", "e1"},
		{"null parent", `{"type":"message","id":"e2","parentId":null,"timestamp":"t","message":{}}`, true, "message", "e2"},
		{"string parent", `{"type":"message","id":"e3","parentId":"e2","timestamp":"t","message":{}}`, true, "message", "e3"},
		{"nested id keys", `{"type":"message","id":"e4","parentId":null,"timestamp":"t","message":{"role":"assistant","content":[{"type":"tool_call","id":"nested-id"}]}}`, true, "message", "e4"},
		{"member order shuffled", `{"message":{"role":"user"},"timestamp":"t","id":"e5","parentId":null,"type":"message"}`, true, "message", "e5"},
		{"duplicate keys rejected like the decoder", `{"type":"message","type":"compaction","id":"e6","parentId":null,"timestamp":"t","message":{}}`, false, "", ""},
		{"empty object", `{"type":"message","id":"e7","parentId":null,"timestamp":"t","message":{}}`, true, "message", "e7"},
		{"escaped string falls back", `{"type":"message","id":"e\t8","parentId":null,"timestamp":"t","message":{}}`, false, "", ""},
		{"extra member falls back", `{"type":"message","id":"e9","parentId":null,"timestamp":"t","message":{},"agent":"sub"}`, false, "", ""},
		{"escaped key falls back", `{"type":"message","i\\u0064":"e10","parentId":null,"timestamp":"t","message":{}}`, false, "", ""},
		{"not an object", `["type"]`, false, "", ""},
		{"truncated", `{"type":"message","id":"e11"`, false, "", ""},
		{"trailing whitespace", "  {\"type\":\"message\",\"id\":\"e12\",\"parentId\":null,\"timestamp\":\"t\",\"message\":{}}  ", true, "message", "e12"},
	}
	for _, tc := range cases {
		meta, ok := scanSessionLine([]byte(tc.line))
		if ok != tc.wantOK {
			t.Errorf("%s: scan ok=%v, want %v", tc.name, ok, tc.wantOK)
			continue
		}
		if !tc.wantOK {
			continue
		}
		if meta.typ != tc.wantTyp || meta.id != tc.wantID {
			t.Errorf("%s: meta type=%q id=%q, want %q %q", tc.name, meta.typ, meta.id, tc.wantTyp, tc.wantID)
		}
		// The scanned metadata must agree with a full decode of the same line.
		entry, err := UnmarshalFileEntry(tc.line)
		if err != nil {
			t.Fatalf("%s: full decode failed: %v", tc.name, err)
		}
		decoded := entry.Entry
		if decoded == nil {
			t.Fatalf("%s: full decode produced no entry", tc.name)
		}
		if decoded.ID != meta.id || decoded.Type != meta.typ || decoded.Timestamp != meta.timestamp {
			t.Errorf("%s: metadata disagrees with full decode", tc.name)
		}
		if (decoded.ParentID == nil) != (meta.parentID == nil) ||
			(meta.parentID != nil && *decoded.ParentID != *meta.parentID) {
			t.Errorf("%s: parentId disagrees with full decode", tc.name)
		}
		if tc.wantTyp == "message" && string(decoded.Message) != string(meta.message) {
			t.Errorf("%s: message span disagrees with full decode", tc.name)
		}
	}
}

// Reference: session lines decode with JSON.parse, where a duplicated member
// keeps its last value. The fast shell scan must read the last role and fall
// back when that last value is not a plain string.
func TestRoleOfMessageSpanUsesTheLastDuplicateRole(t *testing.T) {
	role, ok := roleOfMessageSpan([]byte(`{"role":"user","content":"x","role":"assistant"}`))
	if !ok || role != "assistant" {
		t.Fatalf("role = %q ok = %v, want assistant", role, ok)
	}
	if _, ok := roleOfMessageSpan([]byte(`{"role":"assistant","role":null}`)); ok {
		t.Fatal("a non-string last role must fall back to the full decoder")
	}
}

func TestScanSessionIndexEquivalence(t *testing.T) {
	lines := []string{
		`{"type":"session","version":3,"id":"s1","timestamp":"t0","cwd":"/tmp"}`,
		`{"type":"message","id":"m1","parentId":null,"timestamp":"t1","message":{"role":"user","content":"hello"}}`,
		`{"type":"message","id":"m2","parentId":"m1","timestamp":"t2","message":{"role":"assistant","content":[{"type":"text","text":"**bold** and ` + "`" + `code` + "`" + `"}]}}`,
		`{"type":"model_change","id":"mc1","parentId":"m2","timestamp":"t3","provider":"anthropic","modelId":"claude"}`,
		`{"type":"message","id":"m3","parentId":"mc1","timestamp":"t4","message":{"role":"user","content":"next"}}`,
		`{"type":"compaction","id":"c1","parentId":"m3","timestamp":"t5","summary":"summary","firstKeptEntryId":"m3"}`,
		`{"type":"custom","id":"cu1","parentId":"c1","timestamp":"t6","customType":"x","data":{"k":1}}`,
		`{"type":"message","id":"m4","parentId":"c1","timestamp":"t7","message":{"role":"assistant","content":"done"}}`,
		`not json at all`,
		`{"type":"message","id":"m5","parentId":"m4","timestamp":"t8","message":{"role":"user","content":"tail"},"agent":"x"}`,
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertBufferedMatchesEager(t, path)
}

// The loader scans files above a size threshold in parallel, split at line
// boundaries. A file whose multi-megabyte line crosses every chunk boundary
// must still load exactly like the eager path.
func TestLoadEntriesBufferedParallelMatchesEager(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"type":"session","version":3,"id":"s1","timestamp":"t0","cwd":"/tmp"}` + "\n")
	b.WriteString(`{"type":"message","id":"long","parentId":null,"timestamp":"t","message":{"role":"user","content":"`)
	b.WriteString(strings.Repeat("L", parallelSessionScanBytes+1))
	b.WriteString(`"}}` + "\n")
	for i := range 2000 {
		fmt.Fprintf(&b, `{"type":"message","id":"m%04d","parentId":null,"timestamp":"t","message":{"role":"assistant","content":"reply %d"}}`+"\n", i, i)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	assertBufferedMatchesEager(t, path)
}

// scanSessionRanges must cover the buffer contiguously, split only at line
// boundaries, and preserve every line for any worker count.
func TestScanSessionRangesCoverEveryLineOnce(t *testing.T) {
	inputs := []string{
		"",
		"a\nb",
		strings.Repeat("x", 4096) + "\ny\n",
		strings.Repeat("header\n", 100) + "tail-no-newline",
	}
	scanLines := func(data []byte) []string {
		var lines []string
		for len(data) > 0 {
			index := bytes.IndexByte(data, '\n')
			if index < 0 {
				lines = append(lines, string(data))
				break
			}
			lines = append(lines, string(data[:index]))
			data = data[index+1:]
		}
		return lines
	}
	for _, input := range inputs {
		data := []byte(input)
		for workers := 1; workers <= 4; workers *= 2 {
			ranges := scanSessionRanges(data, workers)
			if len(ranges) != workers {
				t.Fatalf("input %q workers=%d: ranges=%d", input, workers, len(ranges))
			}
			for i, lineRange := range ranges {
				start, end := lineRange[0], lineRange[1]
				if start > end || start < 0 || end > len(data) {
					t.Fatalf("input %q workers=%d: bad range %v", input, workers, lineRange)
				}
				if i > 0 && ranges[i-1][1] != start {
					t.Fatalf("input %q workers=%d: ranges are not contiguous", input, workers)
				}
				if start != 0 && data[start-1] != '\n' {
					t.Fatalf("input %q workers=%d: range starts mid-line", input, workers)
				}
				if end != 0 && end != len(data) && data[end-1] != '\n' {
					t.Fatalf("input %q workers=%d: range ends mid-line", input, workers)
				}
			}
			if len(data) > 0 && (ranges[0][0] != 0 || ranges[len(ranges)-1][1] != len(data)) {
				t.Fatalf("input %q workers=%d: ranges do not cover the buffer", input, workers)
			}
			var fromRanges []string
			for _, lineRange := range ranges {
				fromRanges = append(fromRanges, scanLines(data[lineRange[0]:lineRange[1]])...)
			}
			whole := scanLines(data)
			if len(fromRanges) != len(whole) {
				t.Fatalf("input %q workers=%d: %d lines from ranges, %d whole", input, workers, len(fromRanges), len(whole))
			}
			for i := range whole {
				if fromRanges[i] != whole[i] {
					t.Fatalf("input %q workers=%d: line %d = %q, want %q", input, workers, i, fromRanges[i], whole[i])
				}
			}
		}
	}
}

// The skip must end at the first quote not escaped by an odd run of
// backslashes.
func TestSkipJSONStringEscapeHandling(t *testing.T) {
	cases := []struct {
		input string
		want  int
		ok    bool
	}{
		{`"a\"b"`, 6, true},
		{`"a\\"`, 5, true},
		{`"a\\\"b"`, 8, true},
		{`"abc" tail`, 5, true},
		{`"abc`, 0, false},
		{`"`, 0, false},
		{`abc"`, 0, false},
	}
	for _, tc := range cases {
		got, ok := skipJSONString([]byte(tc.input))
		if ok != tc.ok || got != tc.want {
			t.Errorf("skipJSONString(%q) = (%d,%v), want (%d,%v)", tc.input, got, ok, tc.want, tc.ok)
		}
	}
}

// Differential against encoding/json: every string it can encode must be
// skipped exactly, quoting included, and a suffix must not move the end.
func TestSkipJSONStringMatchesEncodingJSON(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	alphabet := []rune{'a', '"', '\\', '\n', '\t', '\u0000', 'é', '中', '\u2028', '\uFFFD'}
	for range 2000 {
		var sb strings.Builder
		for j := 0; j < rng.Intn(40); j++ {
			sb.WriteRune(alphabet[rng.Intn(len(alphabet))])
		}
		encoded, err := json.Marshal(sb.String())
		if err != nil {
			t.Fatal(err)
		}
		got, ok := skipJSONString(encoded)
		if !ok || got != len(encoded) {
			t.Fatalf("skipJSONString(%q) = (%d,%v), want (%d,true)", encoded, got, ok, len(encoded))
		}
		withTail := append(append([]byte{}, encoded...), ' ', ',', 'x')
		if got, ok := skipJSONString(withTail); !ok || got != len(encoded) {
			t.Fatalf("with tail: skipJSONString(%q) = (%d,%v), want (%d,true)", withTail, got, ok, len(encoded))
		}
	}
}

// assertBufferedMatchesEager loads path both ways and requires the buffered
// scanner (serial or parallel) to agree with the eager full decode.
func assertBufferedMatchesEager(t *testing.T, path string) {
	t.Helper()
	eager, err := LoadEntriesFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lazy, data, fast, err := LoadEntriesFromFileBuffered(path)
	if err != nil {
		t.Fatal(err)
	}
	if !fast {
		t.Fatalf("current-version file should take the scanner fast path")
	}
	if data != nil {
		t.Fatal("the fast path must not retain the file buffer")
	}
	// The fast path keeps only index shells with a line range; hydrating them
	// must reproduce the eager decode exactly (D488).
	reader := newPayloadReader(path)
	for i := range lazy {
		if lazy[i].Entry == nil {
			continue
		}
		if err := reader.hydrate(lazy[i].Entry); err != nil {
			t.Fatalf("line %d: hydrate: %v", i, err)
		}
	}
	if len(eager) != len(lazy) {
		t.Fatalf("entry count differs: eager=%d lazy=%d", len(eager), len(lazy))
	}
	for i := range eager {
		e, l := eager[i], lazy[i]
		if (e.Header == nil) != (l.Header == nil) {
			t.Fatalf("line %d: header presence differs", i)
		}
		if e.Header != nil && e.Header.ID != l.Header.ID {
			t.Fatalf("line %d: header id differs", i)
		}
		if e.Entry == nil || l.Entry == nil {
			if e.Entry == nil && l.Entry == nil {
				continue // header line, compared above
			}
			t.Fatalf("line %d: missing entry", i)
		}
		if e.Entry.ID != l.Entry.ID || e.Entry.Type != l.Entry.Type || e.Entry.Timestamp != l.Entry.Timestamp {
			t.Fatalf("line %d: metadata differs", i)
		}
		if (e.Entry.ParentID == nil) != (l.Entry.ParentID == nil) ||
			(l.Entry.ParentID != nil && *e.Entry.ParentID != *l.Entry.ParentID) {
			t.Fatalf("line %d: parent differs", i)
		}
		if string(e.Entry.Message) != string(l.Entry.Message) {
			t.Fatalf("line %d: message raw differs", i)
		}
		if string(e.Entry.Raw()) != string(l.Entry.Raw()) {
			t.Fatalf("line %d: raw line differs", i)
		}
	}
}

// TestLoadEntriesBufferedAllocatesLikeTheFile bounds what a load keeps: the
// eager decode retained a structural decode of every line plus a full-line copy
// each, multi-megabyte sessions included. The scanner keeps index shells only,
// and the file bytes it read to scan are released when it returns (D488).
func TestLoadEntriesBufferedAllocatesLikeTheFile(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"type":"session","version":3,"id":"s1","timestamp":"t0","cwd":"/tmp"}` + "\n")
	content := `{"type":"message","id":"m%06d","parentId":null,"timestamp":"t","message":{"role":"user","content":"` +
		strings.Repeat("x", 1800) + `"}}`
	for i := range 2000 {
		fmt.Fprintf(&b, content, i)
		b.WriteString("\n")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	entries, data, fast, err := LoadEntriesFromFileBuffered(path)
	if err != nil || !fast || len(entries) != 2001 {
		t.Fatalf("load: err=%v fast=%v entries=%d", err, fast, len(entries))
	}
	if data != nil {
		t.Fatal("the fast path must not retain the file buffer")
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(entries)
	retained := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	// The shells cost one struct per entry, not the message bytes: on this
	// 1.8KB-per-message fixture that is about a sixth of the file, and the
	// share falls as messages grow.
	if retained > info.Size()/2 {
		t.Fatalf("a %d KB session retains %d KB after load, want index shells only (under half the file)",
			info.Size()>>10, retained>>10)
	}
}

// The lazy scanner must not turn an invalid message member into a shell: the
// eager loader (like upstream JSON.parse) rejects the line, so the buffered
// path has to fall back to the decoder and reject it too (M146).
func TestLoadEntriesBufferedRejectsInvalidMessageJSON(t *testing.T) {
	lines := []string{
		`{"type":"session","version":3,"id":"s1","timestamp":"t0","cwd":"/tmp"}`,
		`{"type":"message","id":"bad","parentId":null,"timestamp":"t","message":{"role":"user","content":"\q"}}`,
		`{"type":"message","id":"bad2","parentId":null,"timestamp":"t","message":{"n":01}}`,
		`{"type":"message","id":"good","parentId":null,"timestamp":"t","message":{"role":"user","content":"ok"}}`,
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertBufferedMatchesEager(t, path)
}
