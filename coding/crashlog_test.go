package coding

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

// Round 115 tests: the crash log.

func TestRecordAndReadCrashLog(t *testing.T) {
	dir := t.TempDir()
	path := GetCrashLogPath(dir)
	if path != filepath.Join(dir, "crashes.json") {
		t.Fatalf("path = %q", path)
	}

	boom := errors.New("exploded")
	record := RecordCrash(CrashInput{
		Kind: CrashKindUncaughtException, Error: boom, SessionFile: "/s.json", Cwd: "/tmp",
	}, path)
	if record == nil || record.Message != "exploded" || record.Kind != CrashKindUncaughtException ||
		record.Version != Version || record.Cwd != "/tmp" {
		t.Fatalf("record = %+v", record)
	}
	if record.SessionFile == nil || *record.SessionFile != "/s.json" {
		t.Fatalf("record = %+v", record)
	}
	if record.Stack != nil {
		t.Fatalf("plain errors have no stack: %+v", record)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}

	// Records accumulate and cap at five.
	for range 7 {
		RecordCrash(CrashInput{Kind: CrashKindFatalError, Error: errors.New("again")}, path)
	}
	records := ReadCrashLog(path)
	if len(records) != maxCrashRecords {
		t.Fatalf("records = %d", len(records))
	}
	// The oldest records were dropped; the first crash is gone.
	if records[0].Message == "exploded" {
		t.Fatalf("records = %+v", records)
	}

	// The file is JSON with a trailing newline.
	raw := readFileBytes(t, path)
	if !json.Valid(raw) || !trailingNewline(raw) {
		t.Fatalf("file = %q", raw)
	}
}

// trailingNewline reports a trailing newline.
func trailingNewline(raw []byte) bool {
	return len(raw) > 0 && raw[len(raw)-1] == '\n'
}

// crash-log.ts writes with JSON.stringify(records, null, 2), which does not
// HTML-escape.
func TestCrashLogDoesNotHTMLEscape(t *testing.T) {
	path := GetCrashLogPath(t.TempDir())
	RecordCrash(CrashInput{Kind: CrashKindFatalError, Error: errors.New("a < b & c > d"), Cwd: "/"}, path)
	raw := readFileBytes(t, path)
	if strings.Contains(string(raw), `\u003c`) || strings.Contains(string(raw), `\u0026`) || strings.Contains(string(raw), `\u003e`) {
		t.Fatalf("crash log HTML-escaped: %s", raw)
	}
	if !strings.Contains(string(raw), "a < b & c > d") {
		t.Fatalf("crash log = %s", raw)
	}
}

func TestRecordCrashBestEffort(t *testing.T) {
	dir := t.TempDir()

	// A directory in place of the log makes writes fail; the caller gets nil
	// and does not crash.
	dirPath := filepath.Join(dir, "dir.json")
	if err := os.Mkdir(dirPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if record := RecordCrash(CrashInput{Kind: CrashKindFatalError, Error: errors.New("x"), Cwd: "/"}, dirPath); record != nil {
		t.Fatalf("record = %+v", record)
	}
	// Reading a directory path fails and reads as empty.
	if records := ReadCrashLog(dirPath); len(records) != 0 {
		t.Fatalf("records = %+v", records)
	}

	// A missing file reads as empty.
	if records := ReadCrashLog(filepath.Join(dir, "missing.json")); len(records) != 0 {
		t.Fatalf("records = %+v", records)
	}

	// Malformed records are dropped.
	path := filepath.Join(dir, "crashes.json")
	if err := os.WriteFile(path, []byte(`[{"timestamp":"t","message":"ok"},"junk",{"nope":1}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	records := ReadCrashLog(path)
	if len(records) != 1 || records[0].Message != "ok" {
		t.Fatalf("records = %+v", records)
	}
}

func TestTakeUnnotifiedCrash(t *testing.T) {
	dir := t.TempDir()
	path := GetCrashLogPath(dir)
	if crash := TakeUnnotifiedCrash(path, 0); crash != nil {
		t.Fatalf("crash = %+v", crash)
	}

	// A fresh crash is returned once, then marked announced.
	RecordCrash(CrashInput{Kind: CrashKindFatalError, Error: errors.New("boom"), Cwd: "/"}, path)
	crash := TakeUnnotifiedCrash(path, 0)
	if crash == nil || crash.Message != "boom" {
		t.Fatalf("crash = %+v", crash)
	}
	if again := TakeUnnotifiedCrash(path, 0); again != nil {
		t.Fatalf("crash = %+v", again)
	}

	// An old crash is outside the notice window.
	old := time.Now().Add(-8 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(path, []byte(`[{"timestamp":"`+old+`","version":"1","kind":"fatal_error","message":"old","cwd":"/"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if crash := TakeUnnotifiedCrash(path, 0); crash != nil {
		t.Fatalf("crash = %+v", crash)
	}

	// The newest of several unnotified crashes wins.
	RecordCrash(CrashInput{Kind: CrashKindFatalError, Error: errors.New("first"), Cwd: "/"}, path)
	RecordCrash(CrashInput{Kind: CrashKindFatalError, Error: errors.New("second"), Cwd: "/"}, path)
	crash = TakeUnnotifiedCrash(path, 0)
	if crash == nil || crash.Message != "second" {
		t.Fatalf("crash = %+v", crash)
	}

	ClearCrashLog(path)
	if records := ReadCrashLog(path); len(records) != 0 {
		t.Fatalf("records = %+v", records)
	}
	// Clearing twice is fine.
	ClearCrashLog(path)
}

// D373: a build without the version ldflags must not record the source default
// 0.0.0, which names no commit. The stamped version still wins.
func TestCrashRecordIdentifiesTheBuild(t *testing.T) {
	previous := Version
	t.Cleanup(func() { Version = previous })

	Version = "v1.2.3"
	path := filepath.Join(t.TempDir(), "crashes.json")
	record := RecordCrash(CrashInput{Kind: CrashKindUncaughtException, Error: errors.New("boom")}, path)
	if record == nil || record.Version != "v1.2.3" {
		t.Fatalf("record = %+v", record)
	}

	// An unstamped build falls back to the embedded revision; a test binary has
	// no VCS stamp, so the source default remains the documented last resort.
	Version = "0.0.0"
	// Either the embedded revision or 0.0.0 itself is acceptable here; what must
	// never happen is a crash record with no version at all.
	if got := crashBuildVersion(); got == "" {
		t.Fatal("an unstamped build recorded no version")
	}
}

// pi v1.5.2 (b4afdddf) core/crash-log.ts stamps a record with
// `new Date().toISOString()`, which always carries exactly three fractional
// digits. Go's time.RFC3339Nano trims trailing zeros, so a whole-second instant
// was persisted as "…T15:06:40Z" where the reference writes "…T15:06:40.000Z".
func TestRecordCrashTimestampMatchesISOString(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crashes.json")
	record := RecordCrash(CrashInput{Kind: CrashKindFatalError, Error: errors.New("boom"), Cwd: "/x"}, path)
	if record == nil {
		t.Fatal("no record written")
	}
	parsed, err := time.Parse(time.RFC3339Nano, record.Timestamp)
	if err != nil {
		t.Fatalf("timestamp %q does not parse: %v", record.Timestamp, err)
	}
	if want := parsed.UTC().Format("2006-01-02T15:04:05.000Z"); record.Timestamp != want {
		t.Fatalf("timestamp = %q, want the toISOString form %q", record.Timestamp, want)
	}
}

// TestReadCrashLogKeepsARecordWithAStrayMemberType pins the filter the
// reference applies: readCrashLog keeps a record when `timestamp` and `message`
// are both strings and ignores every other member's type, so a record carrying
// `version: 1` or `notified: "yes"` is still a crash. Decoding straight into the
// typed CrashRecord dropped the whole record for one stray member, so a crash
// silently disappeared from the log and from the bug report.
func TestReadCrashLogKeepsARecordWithAStrayMemberType(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		content string
		records int
	}{
		{"well typed", `[{"timestamp":"t","message":"m"}]`, 1},
		{"numeric version", `[{"timestamp":"t","message":"m","version":1}]`, 1},
		{"string notified", `[{"timestamp":"t","message":"m","notified":"yes"}]`, 1},
		{"numeric kind", `[{"timestamp":"t","message":"m","kind":2}]`, 1},
		{"numeric timestamp", `[{"timestamp":1,"message":"m"}]`, 0},
		{"missing message", `[{"timestamp":"t"}]`, 0},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "crashes.json")
			if err := os.WriteFile(path, []byte(testCase.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := len(ReadCrashLog(path)); got != testCase.records {
				t.Fatalf("records = %d, want %d for %s", got, testCase.records, testCase.content)
			}
		})
	}
	// A well-typed record still round-trips its optional members.
	path := filepath.Join(t.TempDir(), "crashes.json")
	if err := os.WriteFile(path, []byte(`[{"timestamp":"t","message":"m","notified":true,"stack":"s","version":"v1"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	records := ReadCrashLog(path)
	if len(records) != 1 || records[0].Notified == nil || !*records[0].Notified ||
		records[0].Stack == nil || *records[0].Stack != "s" || records[0].Version != "v1" {
		t.Fatalf("optional members lost: %+v", records)
	}
}

// Reference: pi v1.7.0 (fb0fe823), core/crash-log.ts `takeUnnotifiedCrash`
// spreads `{ ...record, notified: true }` over the parsed object, and
// `writeCrashLog` stringifies the whole array. Every member of every record
// therefore survives the write, including one this port's CrashRecord does not
// declare, and no member is invented. Pier re-encoded each record from the typed
// struct, so a crash carrying an unknown member lost it (dropping bug-report
// detail) and a record carrying only `timestamp`/`message` gained empty
// `version`, `kind`, `stack: null`, `sessionFile: null` and `cwd` members.
//
// The same spread is why `notified` is read as JavaScript truthiness (`!record
// .notified`): `"yes"` and `1` count as announced, `0` and `null` do not, and
// the announced record keeps its original value in the file.
func TestTakeUnnotifiedCrashKeepsEveryRecordMember(t *testing.T) {
	now := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	for _, testCase := range []struct {
		name    string
		content string
		crash   string
		file    string
	}{
		{
			name:    "unknown member survives",
			content: `[{"timestamp":"2024-05-30T00:00:00.000Z","message":"m","extra":{"a":1}}]`,
			crash:   `{"timestamp":"2024-05-30T00:00:00.000Z","message":"m","extra":{"a":1}}`,
			file:    "[\n  {\n    \"timestamp\": \"2024-05-30T00:00:00.000Z\",\n    \"message\": \"m\",\n    \"extra\": {\n      \"a\": 1\n    },\n    \"notified\": true\n  }\n]\n",
		},
		{
			name:    "no member is invented",
			content: `[{"timestamp":"2024-05-30T00:00:00.000Z","message":"m"}]`,
			crash:   `{"timestamp":"2024-05-30T00:00:00.000Z","message":"m"}`,
			file:    "[\n  {\n    \"timestamp\": \"2024-05-30T00:00:00.000Z\",\n    \"message\": \"m\",\n    \"notified\": true\n  }\n]\n",
		},
		{
			name:    "string notified is announced",
			content: `[{"timestamp":"2024-05-30T00:00:00.000Z","message":"m","notified":"yes"}]`,
			crash:   "",
			file:    `[{"timestamp":"2024-05-30T00:00:00.000Z","message":"m","notified":"yes"}]`,
		},
		{
			name:    "numeric notified is announced",
			content: `[{"timestamp":"2024-05-30T00:00:00.000Z","message":"m","notified":1}]`,
			crash:   "",
			file:    `[{"timestamp":"2024-05-30T00:00:00.000Z","message":"m","notified":1}]`,
		},
		{
			name:    "zero notified is not announced",
			content: `[{"timestamp":"2024-05-30T00:00:00.000Z","message":"m","notified":0}]`,
			crash:   `{"timestamp":"2024-05-30T00:00:00.000Z","message":"m","notified":0}`,
			file:    "[\n  {\n    \"timestamp\": \"2024-05-30T00:00:00.000Z\",\n    \"message\": \"m\",\n    \"notified\": true\n  }\n]\n",
		},
		{
			name:    "date-only timestamp parses",
			content: `[{"timestamp":"2024-05-30","message":"m"}]`,
			crash:   `{"timestamp":"2024-05-30","message":"m"}`,
			file:    "[\n  {\n    \"timestamp\": \"2024-05-30\",\n    \"message\": \"m\",\n    \"notified\": true\n  }\n]\n",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "crashes.json")
			if err := os.WriteFile(path, []byte(testCase.content), 0o600); err != nil {
				t.Fatal(err)
			}
			crash := TakeUnnotifiedCrash(path, now)
			gotCrash, err := ai.MarshalJSON(crash)
			if err != nil {
				t.Fatal(err)
			}
			if testCase.crash == "" {
				if crash != nil {
					t.Fatalf("crash = %s, want none", gotCrash)
				}
			} else if !sameJSON(t, gotCrash, []byte(testCase.crash)) {
				t.Fatalf("crash = %s, want %s", gotCrash, testCase.crash)
			}
			file, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(file) != testCase.file {
				t.Fatalf("file = %q, want %q", file, testCase.file)
			}
		})
	}
}

// sameJSON compares two documents by their canonical bytes.
func sameJSON(t *testing.T, got, want []byte) bool {
	t.Helper()
	compactGot, err := ai.MarshalJSON(json.RawMessage(got))
	if err != nil {
		t.Fatal(err)
	}
	compactWant, err := ai.MarshalJSON(json.RawMessage(want))
	if err != nil {
		t.Fatal(err)
	}
	return string(compactGot) == string(compactWant)
}
