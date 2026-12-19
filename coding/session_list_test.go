package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/dat267/pier/ai"
)

func marshalSessionFixture(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := ai.MarshalJSON(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// seedSession creates a persisted session with a full turn (the file flushes
// only once an assistant message exists, upstream flush-on-first-assistant).
func seedSession(t *testing.T, cwd string) *SessionManager {
	t.Helper()
	sm := NewSessionManager(cwd, nil)
	sm.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}})
	sm.AppendMessage(&ai.AssistantMessage{
		API:        ai.APIAnthropicMessages,
		Provider:   "anthropic",
		Model:      "m",
		Content:    ai.ContentList{ai.TextContent{Text: "hi"}},
		StopReason: ai.StopStop,
	})
	return sm
}

// TestListAllSessionsIncludesAllProjects asserts the global scan returns
// sessions from every project dir regardless of their header cwd (upstream
// listAll -> listSessionsFromDir, which never cwd-filters).
func TestListAllSessionsIncludesAllProjects(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	cwdA := t.TempDir()
	cwdB := t.TempDir()
	a := seedSession(t, cwdA)
	b := seedSession(t, cwdB)

	all := ListAllSessions("")
	ids := map[string]bool{}
	for _, info := range all {
		ids[info.ID] = true
	}
	if !ids[a.GetSessionID()] {
		t.Fatalf("ListAllSessions missing session %s from %s", a.GetSessionID(), cwdA)
	}
	if !ids[b.GetSessionID()] {
		t.Fatalf("ListAllSessions missing session %s from %s", b.GetSessionID(), cwdB)
	}
}

// TestListAllSessionsExplicitDir asserts the explicit-directory overload lists
// that directory without a cwd filter (upstream listAll(customSessionDir)).
func TestListAllSessionsExplicitDir(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	sessionDir := t.TempDir()
	otherCwd := t.TempDir()
	sm := NewSessionManager(otherCwd, &SessionManagerOptions{SessionDir: sessionDir})
	sm.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}})
	sm.AppendMessage(&ai.AssistantMessage{
		API:        ai.APIAnthropicMessages,
		Provider:   "anthropic",
		Model:      "m",
		Content:    ai.ContentList{ai.TextContent{Text: "hi"}},
		StopReason: ai.StopStop,
	})

	all := ListAllSessions(sessionDir)
	found := false
	for _, info := range all {
		if info.ID == sm.GetSessionID() {
			found = true
		}
	}
	if !found {
		t.Fatalf("ListAllSessions(%q) missing session %s", sessionDir, sm.GetSessionID())
	}
}

// writeListingFixture writes count session files of about size bytes each, so a
// listing has real work to do per file.
func writeListingFixture(t testing.TB, count int, size int) string {
	t.Helper()
	dir := t.TempDir()
	text := strings.Repeat("x", size)
	for index := range count {
		name := fmt.Sprintf("%02d.jsonl", index)
		content := `{"type":"session","version":3,"id":"s` + name + `","timestamp":"2026-01-01T00:00:00.000Z","cwd":"` + dir + `"}` + "\n" +
			`{"type":"message","id":"m` + name + `","timestamp":"2026-01-01T00:00:01.000Z","message":{"role":"user","content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Upstream listSessionsFromDir publishes a sorted partial list as files finish
// (first file, every CURRENT_SESSION_LIST_PUBLISH_INTERVAL files, and the last),
// so the picker shows rows while the rest still load.
func TestListSessionsWithProgressReportsPartials(t *testing.T) {
	dir := writeListingFixture(t, 12, 1024)
	var updates []struct {
		loaded      int
		total       int
		rows        int
		hasPartials bool
	}
	sessions, err := ListSessionsWithProgress(context.Background(), dir, dir, func(loaded int, total int, partial []SessionInfo) {
		updates = append(updates, struct {
			loaded      int
			total       int
			rows        int
			hasPartials bool
		}{loaded: loaded, total: total, rows: len(partial), hasPartials: partial != nil})
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(sessions) != 12 {
		t.Fatalf("sessions = %d, want 12", len(sessions))
	}
	// pi v1.10.0 (23b38e60d) core/session-manager.ts listSessionsFromDir calls
	// onProgress for every completed file, with undefined partials except at the
	// first file, every publish interval (10) and the last.
	if len(updates) != 12 {
		t.Fatalf("progress updates = %d, want one per file (12): %v", len(updates), updates)
	}
	for index, update := range updates {
		if update.loaded != index+1 || update.total != 12 {
			t.Fatalf("update %d = %+v, want loaded %d of 12", index, update, index+1)
		}
		publish := update.loaded == 1 || update.loaded%10 == 0 || update.loaded == 12
		if publish {
			if !update.hasPartials || update.rows != update.loaded {
				t.Fatalf("update %d = %+v, want a sorted partial of %d rows", index, update, update.loaded)
			}
		} else if update.hasPartials {
			t.Fatalf("update %d = %+v, want nil partial between publishes", index, update)
		}
	}
}

// A cancelled load stops instead of reading every file: the picker cancels when
// the user switches scope, and the port used to keep scanning.
func TestListSessionsWithProgressStopsOnCancel(t *testing.T) {
	// Enough files that a long tail remains after the first publish, which is
	// what the cancel can actually skip: the progress interval is 10 files and
	// the listing runs 10 workers, so a 12-file fixture leaves nothing to prove.
	dir := writeListingFixture(t, 60, 4096)
	ctx, cancel := context.WithCancel(context.Background())
	seen := 0
	_, err := ListSessionsWithProgress(ctx, dir, dir, func(loaded int, total int, partial []SessionInfo) {
		seen = loaded
		if seen >= 1 {
			cancel()
		}
	})
	if err == nil {
		t.Fatalf("a cancelled listing returned no error (read %d of 60 files)", seen)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if seen >= 60 {
		t.Fatalf("the listing read every file after cancellation: %d", seen)
	}
}

// The listing scanner must agree with the typed decoder for every message it
// claims to understand; anything it rejects falls back to that decoder.
func TestScanListingMessageMatchesTypedDecode(t *testing.T) {
	marshal := func(message ai.Message) string {
		t.Helper()
		raw, err := ai.MarshalMessage(message)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	assistantWithToolCall := marshal(&ai.AssistantMessage{
		Content: ai.ContentList{
			ai.TextContent{Text: "answer"},
			ai.ThinkingContent{Thinking: "long reasoning"},
			ai.ToolCall{ID: "call_1", Name: "bash", Arguments: []byte(`{"command":"ls"}`)},
		},
		Timestamp: 42,
	})
	userWithImage := marshal(&ai.UserMessage{
		Content: ai.StringOrBlocks{Blocks: ai.ContentList{
			ai.TextContent{Text: "look at this"},
			ai.ImageContent{Data: "AAAA", MimeType: "image/png"},
		}},
		Timestamp: 7,
	})
	systemMessage := marshal(&ai.SystemMessage{Content: ai.StringOrBlocks{Text: "sys"}, Timestamp: 3})

	cases := []struct {
		name string
		raw  string
	}{
		{"user string", `{"role":"user","content":"hello","timestamp":5}`},
		{"user string content first", `{"content":"hello","role":"user","timestamp":5}`},
		{"user empty string", `{"role":"user","content":"","timestamp":5}`},
		{"user null content", `{"role":"user","content":null,"timestamp":5}`},
		{"user blocks", userWithImage},
		{"user escaped content", `{"role":"user","content":"line\n\"quoted\" \u00e9","timestamp":5}`},
		{"user missing timestamp", `{"role":"user","content":"hello"}`},
		{"user null timestamp", `{"role":"user","content":"hello","timestamp":null}`},
		{"user negative timestamp", `{"role":"user","content":"hello","timestamp":-5}`},
		{"assistant blocks", assistantWithToolCall},
		{"tool result", `{"role":"toolResult","toolCallId":"c1","toolName":"bash","content":[{"type":"text","text":"output"}],"timestamp":9}`},
		{"tool result content first", `{"content":[{"type":"text","text":"output"}],"role":"toolResult","toolCallId":"c1","toolName":"bash","timestamp":9}`},
		{"system", systemMessage},
		{"custom role", `{"role":"bashExecution","content":[{"type":"text","text":"x"}],"timestamp":4}`},
		{"missing role", `{"content":"x","timestamp":4}`},
		{"empty object", `{}`},
		{"unknown top-level member", `{"role":"user","content":"hello","timestamp":5,"extra":{"a":1}}`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			scanned := scanListingMessage([]byte(testCase.raw))
			message, err := ai.UnmarshalMessage([]byte(testCase.raw))
			if err != nil {
				t.Fatalf("reference decode failed: %v", err)
			}
			role := string(ai.RoleOf(message))
			text := ""
			if role == "user" || role == "assistant" {
				text = extractTextContent(message)
			}
			if !scanned.ok {
				t.Fatalf("scanner rejected a decodable message")
			}
			if scanned.role != role || scanned.timestamp != listingMessageTimestamp(message) || scanned.text != text {
				t.Fatalf("scanner = %+v, reference role=%q timestamp=%d text=%q",
					scanned, role, listingMessageTimestamp(message), text)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(testCase.raw), &fields); err != nil {
				t.Fatal(err)
			}
			_, wantContent := fields["content"]
			if scanned.hasContent != wantContent {
				t.Fatalf("scanner hasContent = %v, want %v", scanned.hasContent, wantContent)
			}
			// pi v1.10.0 (23b38e60d) core/session-manager.ts
			// getMessageActivityTime uses typeof msgTimestamp === "number":
			// JSON null is not a numeric timestamp, so it falls back to the
			// entry timestamp.
			var number *float64
			wantTimestamp := false
			if raw, ok := fields["timestamp"]; ok && json.Unmarshal(raw, &number) == nil && number != nil {
				wantTimestamp = true
			}
			if scanned.hasTimestamp != wantTimestamp {
				t.Fatalf("scanner hasTimestamp = %v, want %v", scanned.hasTimestamp, wantTimestamp)
			}
		})
	}

	// Shapes the scanner cannot take at face value fall back instead of
	// guessing: the caller then full-decodes.
	rejected := []struct {
		name string
		raw  string
	}{
		{"unknown block type", `{"role":"assistant","content":[{"type":"weird"}],"timestamp":1}`},
		{"non-string text", `{"role":"assistant","content":[{"type":"text","text":123}],"timestamp":1}`},
		{"non-object message", `"nope"`},
		{"non-string role", `{"role":5,"content":"x"}`},
		{"duplicate role", `{"role":"user","role":"assistant","content":"x"}`},
		{"trailing data", `{"role":"user","content":"x"} extra`},
	}
	for _, testCase := range rejected {
		t.Run(testCase.name, func(t *testing.T) {
			if scanned := scanListingMessage([]byte(testCase.raw)); scanned.ok {
				t.Fatalf("scanner accepted %q: %+v", testCase.raw, scanned)
			}
		})
	}
}

// Listing metadata must not allocate proportional to block payloads it does
// not read: tool-call arguments, thinking and tool-result bodies dominate real
// sessions. The typed decode allocated the payload strings; the scanner skips
// them.
func TestBuildSessionInfoSkipsUnusedMessagePayloads(t *testing.T) {
	thinking := strings.Repeat("reasoning payload ", 512) // ~9 KiB
	var buf strings.Builder
	buf.WriteString(`{"type":"session","version":3,"id":"s1","timestamp":"t0","cwd":"/tmp"}` + "\n")
	for i := range 400 {
		// Alternate key order: both exist in stored sessions.
		if i%2 == 0 {
			fmt.Fprintf(&buf, `{"type":"message","id":"m%04d","parentId":null,"timestamp":"t","message":{"role":"assistant","content":[{"type":"text","text":"hello %d"},{"type":"thinking","thinking":%q}],"timestamp":%d}}`+"\n", i, i, thinking, i+1)
		} else {
			fmt.Fprintf(&buf, `{"type":"message","id":"m%04d","parentId":null,"timestamp":"t","message":{"content":[{"type":"text","text":"hello %d"},{"type":"thinking","thinking":%q}],"role":"assistant","timestamp":%d}}`+"\n", i, i, thinking, i+1)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(buf.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	allocated := allocatedBytesPerRun(t, 1, func() {
		built := buildSessionInfoContext(context.Background(), path)
		if built == nil || built.MessageCount != 400 || strings.Count(built.AllMessagesText, "hello") != 400 {
			t.Fatalf("buildSessionInfo = %+v", built)
		}
	})
	if allocated > int64(info.Size())*2 {
		t.Fatalf("buildSessionInfo allocated %d bytes for a %d-byte file of unread payloads", allocated, info.Size())
	}
}

// listingMessageTimestamp is the numeric timestamp a decoded message carries
// (the scanner's counterpart before presence handling).
func listingMessageTimestamp(message ai.Message) int64 {
	switch m := message.(type) {
	case *ai.SystemMessage:
		return m.Timestamp
	case *ai.UserMessage:
		return m.Timestamp
	case *ai.AssistantMessage:
		return m.Timestamp
	case *ai.ToolResultMessage:
		return m.Timestamp
	case *ai.CustomMessage:
		return m.Timestamp
	}
	return 0
}

// pi v1.4.0 (4a080252), core/agent-session.ts subscribe removes listeners
// with Array.splice. A detached UI's captured state must not survive solely in
// the Go listener slice's unused backing tail.
func TestSessionUnsubscribeReleasesListenerCapture(t *testing.T) {
	dir := t.TempDir()
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, AgentDir: dir, Sessions: InMemorySession(dir, nil, nil), StreamFn: stubStreamFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Dispose)
	payload := subscribeThenRemoveSessionCapture(session)
	runtime.GC()
	if payload.Value() != nil {
		t.Fatal("unsubscribed session listener retains captured payload")
	}
	runtime.KeepAlive(session)
}

func subscribeThenRemoveSessionCapture(session *AgentSession) weak.Pointer[[1024]byte] {
	payload := new([1024]byte)
	pointer := weak.Make(payload)
	remove := session.Subscribe(func(*SessionEvent) { runtime.KeepAlive(payload) })
	remove()
	return pointer
}

// Session manager tests keyed to upstream session-manager.ts semantics.

// Reference: pi v1.5.0 (f9a26365), session-manager.ts listAll sorts stably by
// mtime then basename; ties keep readdirSync order, which libuv returns sorted
// by directory name.
func TestListAllSessionsUsesDirectoryNameOrderForDuplicateFilenames(t *testing.T) {
	home := t.TempDir()
	setHomeDir(t, home)
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	sessionsDir := DefaultSessionsDir()
	names := []string{"zeta", "alpha", "mu"}
	for _, name := range names {
		dir := filepath.Join(sessionsDir, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		header, err := ai.MarshalJSON(map[string]any{
			"type": "session", "version": 3, "id": name, "timestamp": "2020-01-01T00:00:00.000Z", "cwd": "/project",
		})
		if err != nil {
			t.Fatal(err)
		}
		message, err := ai.MarshalJSON(map[string]any{
			"type": "message", "id": "e" + name, "parentId": nil,
			"timestamp": "2020-01-01T00:00:00.000Z",
			"message":   map[string]any{"role": "user", "content": name, "timestamp": int64(1000)},
		})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "shared.jsonl")
		if err := os.WriteFile(path, append(append(header, '\n'), message...), 0o644); err != nil {
			t.Fatal(err)
		}
		// Upstream compares stats.mtimeMs, so the tie this test is about needs
		// the same millisecond: three writes can straddle one under -race.
		stamp := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	list := ListAllSessions("")
	got := make([]string, 0, len(list))
	for _, info := range list {
		got = append(got, info.ID)
	}
	if want := []string{"alpha", "mu", "zeta"}; !slices.Equal(got, want) {
		t.Fatalf("session order = %v, want name-ordered directories %v", got, want)
	}
}

// Upstream listAll reads the most recently modified session files first, so the
// partial results the picker shows start with the newest sessions.
func TestListAllSessionsReadsNewestFilesFirst(t *testing.T) {
	home := t.TempDir()
	setHomeDir(t, home)
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	sessionsDir := DefaultSessionsDir()
	for index, name := range []string{"older", "newer"} {
		dir := filepath.Join(sessionsDir, "dir-"+name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		header, err := ai.MarshalJSON(map[string]any{
			"type": "session", "version": 3, "id": name, "timestamp": "2020-01-01T00:00:00.000Z", "cwd": "/project",
		})
		if err != nil {
			t.Fatal(err)
		}
		message, err := ai.MarshalJSON(map[string]any{
			"type": "message", "id": "e" + name, "parentId": nil,
			"timestamp": "2020-01-01T00:00:00.000Z",
			"message":   map[string]any{"role": "user", "content": name, "timestamp": int64(1000)},
		})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "shared.jsonl")
		if err := os.WriteFile(path, append(append(header, '\n'), message...), 0o644); err != nil {
			t.Fatal(err)
		}
		stamp := time.Date(2020, 1, 1, 0, 0, index, 0, time.UTC)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	// The returned list is re-sorted by activity, so the read order shows only
	// in the file paths the walk hands to the loader pool: the newest file is
	// first, and so is the first row a partial listing publishes.
	paths, err := sessionFilePathsNewestFirst(sessionsDir)
	if err != nil {
		t.Fatalf("paths: %v", err)
	}
	want := []string{
		filepath.Join(sessionsDir, "dir-newer", "shared.jsonl"),
		filepath.Join(sessionsDir, "dir-older", "shared.jsonl"),
	}
	if !slices.Equal(paths, want) {
		t.Fatalf("listed paths = %v, want newest first %v", paths, want)
	}
}

// buildSessionInfo streams files upstream (createReadStream + readline); the
// port read the whole file and split it, allocating two extra full copies. The
// streaming path keeps allocation volume near the per-line cost.
func TestBuildSessionInfoDoesNotCopyTheWholeFile(t *testing.T) {
	var buf strings.Builder
	buf.WriteString(`{"type":"session","version":3,"id":"s1","timestamp":"t0","cwd":"/tmp"}` + "\n")
	for i := range 20000 {
		fmt.Fprintf(&buf, `{"type":"message","id":"m%06d","parentId":null,"timestamp":"t","message":{"role":"user","content":"hello %d"}}`+"\n", i, i)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(buf.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	allocated := allocatedBytesPerRun(t, 1, func() {
		built := buildSessionInfoContext(context.Background(), path)
		if built == nil || built.ID != "s1" || built.MessageCount != 20000 ||
			built.FirstMessage != "hello 0" || !strings.HasSuffix(built.AllMessagesText, "hello 19999") {
			t.Fatalf("buildSessionInfo = %+v, want the full 20k-message scan", built)
		}
	})
	// The whole-file read this replaced measured above 8x the file size, and
	// above 30x under -race, whose instrumentation inflates the JSON decode
	// path; the streaming path stays near 2.5x even with the detector, so the
	// bound leaves headroom while still failing if the file is buffered and
	// copied whole again.
	if allocated > int64(info.Size())*5 {
		t.Fatalf("buildSessionInfo allocated %d bytes for a %d-byte file; it must stream", allocated, info.Size())
	}
}

// pi v1.10.0 (23b38e60d) core/session-manager.ts getMessageActivityTime
// only uses a message timestamp when typeof is "number"; JSON null falls back
// to the entry timestamp. The scanner treated null as numeric 0, so a session
// whose only message had timestamp null used the header time as Modified.
func TestListSessionsNullMessageTimestampUsesEntryTimestamp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	header := marshalSessionFixture(t, map[string]any{
		"type": "session", "version": 3, "id": "s",
		"timestamp": "2020-01-01T00:00:00.000Z", "cwd": dir,
	})
	msg := marshalSessionFixture(t, map[string]any{
		"type": "message", "id": "m", "parentId": nil,
		"timestamp": "2021-01-01T00:00:00.000Z",
		"message":   map[string]any{"role": "user", "content": "hi", "timestamp": nil},
	})
	if err := os.WriteFile(path, append(append(header, '\n'), msg...), 0o600); err != nil {
		t.Fatal(err)
	}
	list := ListSessions(dir, dir)
	if len(list) != 1 {
		t.Fatalf("sessions = %d, want 1", len(list))
	}
	entryTime := time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	if got := list[0].Modified.UnixMilli(); got != entryTime {
		t.Fatalf("Modified = %d, want entry timestamp %d", got, entryTime)
	}
}

// pi v1.10.0 (23b38e60d) core/session-manager.ts buildSessionInfo trims the
// session name with String.prototype.trim, which strips U+FEFF and keeps
// U+0085. strings.TrimSpace does the opposite, so a listed name differed from
// GetSessionName.
func TestListSessionsNameUsesJavaScriptTrim(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	header := marshalSessionFixture(t, map[string]any{
		"type": "session", "version": 3, "id": "s",
		"timestamp": "2020-01-01T00:00:00.000Z", "cwd": dir,
	})
	info := marshalSessionFixture(t, map[string]any{
		"type": "session_info", "id": "n", "parentId": nil,
		"timestamp": "2020-01-01T00:00:01.000Z", "name": "\uFEFFNamed\uFEFF",
	})
	file := append(append(header, '\n'), append(info, '\n')...)
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatal(err)
	}
	list := ListSessions(dir, dir)
	if len(list) != 1 {
		t.Fatalf("sessions = %d, want 1", len(list))
	}
	if list[0].Name != "Named" {
		t.Fatalf("Name = %q, want %q", list[0].Name, "Named")
	}
}

func TestListSessions(t *testing.T) {
	dir := t.TempDir()
	sessions := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}

	for i, name := range []string{"a", "b"} {
		path := filepath.Join(sessions, name+".jsonl")
		header := marshalSessionFixture(t, map[string]any{
			"type": "session", "version": 3, "id": name,
			"timestamp": "2026-09-19T00:00:00.000Z", "cwd": dir,
		})
		// Message activity time drives 'modified' (upstream buildSessionInfo).
		msg := map[string]any{
			"type": "message", "id": "e" + name, "parentId": nil,
			"timestamp": "2026-09-19T00:00:00.000Z",
			"message":   map[string]any{"role": "user", "content": "hi", "timestamp": 1000 + int64(i)},
		}
		msgLine := marshalSessionFixture(t, msg)
		if err := os.WriteFile(path, append(append(header, "\n"...), msgLine...), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	list := ListSessions(dir, sessions)
	if len(list) != 2 {
		t.Fatalf("list = %d", len(list))
	}
	// Session b's message activity (timestamp 1001) is newer.
	if list[0].ID != "b" {
		t.Fatalf("newest first: %v (a=%v b=%v)", list[0].ID, list[0].Modified, list[1].Modified)
	}
	if list[0].MessageCount != 1 || list[0].FirstMessage != "hi" {
		t.Fatalf("info = %+v", list[0])
	}
}

// TestListSessionsBreaksModifiedTiesByFilenameDescending pins that sessions
// with equal millisecond activity times keep listSessionsFromDir's descending
// root-collation filename order through upstream's stable sortSessionInfos.
func TestListSessionsBreaksModifiedTiesByFilenameDescending(t *testing.T) {
	dir := t.TempDir()
	sessions := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c"} {
		path := filepath.Join(sessions, name+".jsonl")
		header := marshalSessionFixture(t, map[string]any{
			"type": "session", "version": 3, "id": name,
			"timestamp": "2026-09-19T00:00:00.000Z", "cwd": dir,
		})
		msg := map[string]any{
			"type": "message", "id": "e" + name, "parentId": nil,
			"timestamp": "2026-09-19T00:00:00.000Z",
			"message":   map[string]any{"role": "user", "content": "hi", "timestamp": int64(1000)},
		}
		msgLine := marshalSessionFixture(t, msg)
		if err := os.WriteFile(path, append(append(header, '\n'), msgLine...), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	list := ListSessions(dir, sessions)
	if len(list) != 3 {
		t.Fatalf("list = %d, want 3", len(list))
	}
	for i, want := range []string{"c", "b", "a"} {
		if list[i].ID != want {
			t.Fatalf("order[%d] = %q, want %q (%v)", i, list[i].ID, want, []string{list[0].ID, list[1].ID, list[2].ID})
		}
	}
}

func writeListedSession(t *testing.T, dir, name, cwd, id, messageText string, activity int64) string {
	t.Helper()
	header := marshalSessionFixture(t, map[string]any{
		"type": "session", "version": 3, "id": id,
		"timestamp": "2026-01-01T00:00:00.000Z", "cwd": cwd,
	})
	msg := marshalSessionFixture(t, map[string]any{
		"type": "message", "id": "m" + id, "parentId": nil,
		"timestamp": "2026-01-01T00:00:01.000Z",
		"message":   map[string]any{"role": "user", "content": messageText, "timestamp": activity},
	})
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, append(append(header, '\n'), msg...), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// pi v1.10.0 (23b38e60d) core/session-manager.ts SessionManager.list wraps
// onProgress in includeSession, so partial rows for a custom session dir are
// filtered by cwd just like the final list.

func TestListSessionsProgressFiltersByCwd(t *testing.T) {
	root := t.TempDir()
	sessions := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(root, "project")
	other := filepath.Join(root, "other")
	writeListedSession(t, sessions, "a.jsonl", project, "mine", "hi", 1000)
	writeListedSession(t, sessions, "b.jsonl", other, "foreign", "hi", 1000)
	writeListedSession(t, sessions, "c.jsonl", "", "empty", "hi", 1000)

	var foreignInPartial []string
	list, err := ListSessionsWithProgress(context.Background(), project, sessions, func(loaded, total int, partial []SessionInfo) {
		for _, info := range partial {
			if info.ID != "mine" {
				foreignInPartial = append(foreignInPartial, fmt.Sprintf("loaded=%d id=%s", loaded, info.ID))
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != "mine" {
		t.Fatalf("list = %+v, want only mine", list)
	}
	if len(foreignInPartial) != 0 {
		t.Fatalf("progress published sessions outside cwd: %v", foreignInPartial)
	}
}

// pi v1.10.0 (23b38e60d) core/session-manager.ts sessionCwdMatches rejects an
// empty header cwd; list() and partial progress must both exclude it.

func TestListSessionsExcludesEmptyCwd(t *testing.T) {
	sessions := t.TempDir()
	writeListedSession(t, sessions, "empty.jsonl", "", "empty", "hi", 1000)
	list := ListSessions("", sessions)
	if len(list) != 0 {
		t.Fatalf("list = %+v, want an empty cwd session excluded", list)
	}
}

// pi v1.10.0 (23b38e60d) core/session-manager.ts listAll publishes partials
// only when the first candidate completed, every 100 files, or at the end.

func TestListAllSessionsPublishesPartialEveryHundredFiles(t *testing.T) {
	home := t.TempDir()
	setHomeDir(t, home)
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	sessionsDir := DefaultSessionsDir()
	projectDir := filepath.Join(sessionsDir, "project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for index := range 12 {
		text := strings.Repeat("x", 256*1024)
		if index == 0 {
			text = "x"
		}
		name := fmt.Sprintf("%02d.jsonl", index)
		path := writeListedSession(t, projectDir, name, "/work", fmt.Sprintf("s%d", index), text, 1000)
		stamp := base.Add(-time.Duration(index) * time.Second)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	var publishedAt []int
	list, err := ListAllSessionsWithProgress(context.Background(), "", func(loaded, total int, partial []SessionInfo) {
		if partial != nil {
			publishedAt = append(publishedAt, loaded)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 12 {
		t.Fatalf("list = %d, want 12", len(list))
	}
	nonTotal := 0
	for _, loaded := range publishedAt {
		if loaded == 10 {
			t.Fatalf("published partial at loaded=%d (want first, every 100, and last; got %v)", loaded, publishedAt)
		}
		if loaded != 12 {
			nonTotal++
		}
	}
	if nonTotal > 1 {
		t.Fatalf("published %d partials before the last file, want only the first candidate (got %v)", nonTotal, publishedAt)
	}
	if !slices.Contains(publishedAt, 12) {
		t.Fatalf("no partial at the last file: %v", publishedAt)
	}
}

// pi v1.10.0 (23b38e60d) core/session-manager.ts listSessionsFromDir and
// listAll order equal modified times by descending root collation and keep that
// order through their stable sortSessionInfos.

func TestSessionListingsOrderModifiedTiesByRootCollation(t *testing.T) {
	root := t.TempDir()
	sessions := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	zPath := writeListedSession(t, sessions, "z.jsonl", "/work", "z", "hi", 1000)
	ePath := writeListedSession(t, sessions, "é.jsonl", "/work", "e", "hi", 1000)
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, path := range []string{zPath, ePath} {
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	list := ListSessions("/work", sessions)
	if len(list) != 2 || list[0].ID != "z" || list[1].ID != "e" {
		t.Fatalf("list order = %+v, want z then e", list)
	}

	home := t.TempDir()
	setHomeDir(t, home)
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	allDir := DefaultSessionsDir()
	projectDir := filepath.Join(allDir, "project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	allZ := writeListedSession(t, projectDir, "z.jsonl", "/work", "all-z", "hi", 1000)
	allE := writeListedSession(t, projectDir, "é.jsonl", "/work", "all-e", "hi", 1000)
	for _, path := range []string{allZ, allE} {
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	all := ListAllSessions("")
	if len(all) != 2 || all[0].ID != "all-z" || all[1].ID != "all-e" {
		t.Fatalf("listAll order = %+v, want all-z then all-e", all)
	}
}
