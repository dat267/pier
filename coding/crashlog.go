package coding

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
)

// Port of core/crash-log.ts: best-effort crash persistence feeding the bug
// report's crash records.

// CrashKind discriminates crash records.
type CrashKind = string

const (
	CrashKindUncaughtException CrashKind = "uncaught_exception"
	CrashKindFatalError        CrashKind = "fatal_error"
	// CrashKindTerminalLost is a process whose terminal went away, so the next
	// start can say why it disappeared (upstream handleTerminalLost).
	CrashKindTerminalLost CrashKind = "terminal_lost"
)

// CrashRecord is one persisted crash.
type CrashRecord struct {
	Timestamp   string  `json:"timestamp"`
	Version     string  `json:"version"`
	Kind        string  `json:"kind"`
	Message     string  `json:"message"`
	Stack       *string `json:"stack"`
	SessionFile *string `json:"sessionFile"`
	Cwd         string  `json:"cwd"`
	Notified    *bool   `json:"notified,omitempty"`

	// raw keeps the record's own bytes so a rewrite preserves members this
	// struct does not declare and invents none it did not have: the reference
	// spreads the parsed object and stringifies it (D589).
	raw json.RawMessage
}

// MarshalJSON emits the record's parsed members when it came from the log, so a
// consumer sees the same object the file holds: no invented member and no
// dropped one (D589). A record this process built is emitted from its fields.
func (r CrashRecord) MarshalJSON() ([]byte, error) {
	if len(r.raw) == 0 {
		type plain CrashRecord
		return ai.MarshalJSON(plain(r))
	}
	return r.marshalRecord()
}

// maxCrashRecords caps the log; maxCrashAge bounds the notice window.
const (
	maxCrashRecords = 5
	maxCrashAge     = 7 * 24 * 60 * 60 * 1000
)

// GetCrashLogPath resolves the crash log under the agent dir.
func GetCrashLogPath(agentDir string) string {
	if agentDir == "" {
		agentDir = GetAgentDir()
	}
	return filepath.Join(agentDir, "crashes.json")
}

// ReadCrashLog reads the crash log, dropping malformed records.
func ReadCrashLog(path string) []CrashRecord {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	// Upstream parses the whole document and filters per record, so one
	// malformed entry cannot hide the valid ones.
	var rawRecords []json.RawMessage
	if err := json.Unmarshal(raw, &rawRecords); err != nil {
		return nil
	}
	var records []CrashRecord
	for _, rawRecord := range rawRecords {
		// The reference keeps a record when `timestamp` and `message` are both
		// strings and ignores every other member's type, so a record carrying
		// `version: 1` or `notified: "yes"` is still a crash. Decoding straight
		// into the typed struct dropped the whole record for one stray member.
		var object map[string]json.RawMessage
		if json.Unmarshal(rawRecord, &object) != nil || object == nil {
			continue
		}
		if !isJSONString(object["timestamp"]) || !isJSONString(object["message"]) {
			continue
		}
		var record CrashRecord
		if json.Unmarshal(rawRecord, &record) != nil {
			record = CrashRecord{
				Timestamp: jsonStringOr(object["timestamp"]),
				Message:   jsonStringOr(object["message"]),
			}
			record.Version = jsonStringOr(object["version"])
			record.Kind = jsonStringOr(object["kind"])
			record.Cwd = jsonStringOr(object["cwd"])
			if stack, ok := object["stack"]; ok && isJSONString(stack) {
				value := jsonStringOr(stack)
				record.Stack = &value
			}
			if session, ok := object["sessionFile"]; ok && isJSONString(session) {
				value := jsonStringOr(session)
				record.SessionFile = &value
			}
			if notified, ok := object["notified"]; ok && (string(bytes.TrimSpace(notified)) == "true" || string(bytes.TrimSpace(notified)) == "false") {
				value := string(bytes.TrimSpace(notified)) == "true"
				record.Notified = &value
			}
		}
		// Keep the parsed bytes: a rewrite copies every member the record
		// already had, and adds none (D589).
		canonical, err := ai.MarshalJSON(rawRecord)
		if err != nil {
			continue
		}
		record.raw = canonical
		records = append(records, record)
	}
	return records
}

// recordNotifiedTruthy reports whether a record's `notified` member is truthy
// the way `!record.notified` reads it in the reference: absent, false, 0, "",
// null and NaN are falsy; any other value (including a non-empty string or a
// number) is truthy.
func recordNotifiedTruthy(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return false
	}
	notified, ok := object["notified"]
	if !ok {
		return false
	}
	trimmed := bytes.TrimSpace(notified)
	switch {
	case len(trimmed) == 0:
		return false
	case trimmed[0] == 'n' || trimmed[0] == 'f':
		// null and false
		return false
	case trimmed[0] == '"':
		var text string
		return json.Unmarshal(trimmed, &text) == nil && text != ""
	case trimmed[0] == 't':
		return true
	case trimmed[0] == '[' || trimmed[0] == '{':
		// An array or object is always truthy in JavaScript.
		return true
	}
	// A number: zero is falsy, everything else truthy.
	value, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return true
	}
	return value != 0
}

// parseCrashTimestamp parses a record timestamp like `Date.parse`, which accepts
// everything the ECMAScript date-time format allows: a date-only form (UTC), a
// space in place of `T` (local time), and other engine extensions such as the
// RFC 1123 form. A tail counts only for the age comparison, so a local-time
// reading is exact enough.
func parseCrashTimestamp(value string) (int64, bool) {
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02",
		"2006-01",
		"2006",
		time.RFC1123,
		time.RFC1123Z,
		"Jan 2, 2006 15:04:05 MST",
		"Jan 2, 2006",
		"2 Jan 2006",
		"2006/01/02",
	} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UnixMilli(), true
		}
	}
	return 0, false
}

// isJSONString reports whether a raw member is a JSON string, which is the
// reference's `typeof value === "string"` check.
func isJSONString(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var value string
	return json.Unmarshal(raw, &value) == nil && bytes.TrimSpace(raw)[0] == '"'
}

// jsonStringOr returns a raw member as a string, or "" when it is not one.
func jsonStringOr(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

// writeCrashLog persists the log with a trailing newline.
func writeCrashLog(records []CrashRecord, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	// JSON.stringify(records, null, 2) plus a trailing newline. Each record is
	// emitted from its own parsed bytes so an unknown member survives and no
	// member is invented (D589).
	encoded, err := marshalCrashRecords(records)
	if err != nil {
		return err
	}
	return writePrivateFile(path, append(encoded, '\n'))
}

// marshalCrashRecords renders the record array the way JSON.stringify does for
// the parsed objects, one two-space-indented record per element.
func marshalCrashRecords(records []CrashRecord) ([]byte, error) {
	if len(records) == 0 {
		return []byte("[]"), nil
	}
	var builder strings.Builder
	builder.WriteString("[")
	for index := range records {
		if index > 0 {
			builder.WriteString(",")
		}
		builder.WriteString("\n  ")
		record, err := records[index].marshalRecord()
		if err != nil {
			return nil, err
		}
		var indented bytes.Buffer
		if err := json.Indent(&indented, record, "  ", "  "); err != nil {
			return nil, err
		}
		builder.Write(indented.Bytes())
	}
	builder.WriteString("\n]")
	return []byte(builder.String()), nil
}

// marshalRecord renders one record: its parsed bytes with this process's known
// members applied, or the typed struct when there are no parsed bytes.
func (r CrashRecord) marshalRecord() ([]byte, error) {
	if len(r.raw) == 0 {
		type plain CrashRecord
		return ai.MarshalJSON(plain(r))
	}
	order, values, err := readJSONObjectOrdered(r.raw)
	if err != nil {
		return nil, err
	}
	set := func(name string, raw json.RawMessage) {
		if _, exists := values[name]; !exists {
			order = append(order, name)
		}
		values[name] = raw
	}
	if raw, err := ai.MarshalJSON(r.Timestamp); err == nil {
		set("timestamp", raw)
	}
	if raw, err := ai.MarshalJSON(r.Message); err == nil {
		set("message", raw)
	}
	if r.Notified != nil {
		raw, err := ai.MarshalJSON(*r.Notified)
		if err != nil {
			return nil, err
		}
		set("notified", raw)
	}
	return marshalOrderedObject(order, values), nil
}

// CrashInput describes a crash to persist.
type CrashInput struct {
	Kind        CrashKind
	Error       error
	SessionFile string
	Cwd         string
}

// RecordCrash persists a crash best-effort for callers that are already
// crashing; failures return nil.
func RecordCrash(crash CrashInput, path string) *CrashRecord {
	defer func() { _ = recover() }()
	if path == "" {
		path = GetCrashLogPath("")
	}
	message := "unknown error"
	var stack string
	if crash.Error != nil {
		// Upstream prefers error.message, falling back to error.name; Go errors
		// only have Error().
		if message = crash.Error.Error(); message == "" {
			message = "error"
		}
		if stacer, ok := crash.Error.(interface{ StackTrace() string }); ok {
			stack = stacer.StackTrace()
		}
	}
	var sessionFile *string
	if crash.SessionFile != "" {
		sessionFile = &crash.SessionFile
	}
	record := CrashRecord{
		// Upstream stamps `new Date().toISOString()`, the same layout every
		// session entry uses.
		Timestamp:   time.Now().UTC().Format(SessionTimestampLayout),
		Version:     crashBuildVersion(),
		Kind:        crash.Kind,
		Message:     message,
		Stack:       nil,
		SessionFile: sessionFile,
		Cwd:         crash.Cwd,
	}
	if stack != "" {
		stackCopy := stack
		record.Stack = &stackCopy
	}
	records := append(ReadCrashLog(path), record)
	if len(records) > maxCrashRecords {
		records = records[len(records)-maxCrashRecords:]
	}
	if err := writeCrashLog(records, path); err != nil {
		return nil
	}
	return &record
}

// crashBuildVersion identifies the build a crash came from. A binary built
// without the version ldflags (a plain `go install`) otherwise records the
// source default 0.0.0, which names no commit: fall back to the VCS revision
// Go embeds in the build info. Upstream records its package version here.
func crashBuildVersion() string {
	if Version != "" && Version != "0.0.0" {
		return Version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return Version
	}
	revision := ""
	modified := false
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = setting.Value == "true"
		}
	}
	if revision == "" {
		return Version
	}
	if len(revision) > 12 {
		revision = revision[:12]
	}
	if modified {
		revision += "-dirty"
	}
	return revision
}

// TakeUnnotifiedCrash returns the newest recent unannounced crash and marks
// pending records as announced.
func TakeUnnotifiedCrash(path string, now int64) *CrashRecord {
	records := ReadCrashLog(path)
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	var found *CrashRecord
	for index := len(records) - 1; index >= 0; index-- {
		record := records[index]
		// `!record.notified` is JavaScript truthiness: "yes", 1 and {} are
		// announced, while 0, null and "" are not (D589).
		if recordNotifiedTruthy(record.raw) {
			continue
		}
		timestamp, ok := parseCrashTimestamp(record.Timestamp)
		if !ok {
			continue
		}
		if now-timestamp <= maxCrashAge {
			found = &records[index]
			break
		}
	}
	if found == nil {
		return nil
	}
	// The returned record is the one the file holds, before it is marked: the
	// reference returns the parsed object it found, and the spread it writes
	// adds `notified` to the file copy only (D589).
	copied := *found
	// Showing the notice again is harmless.
	for index := range records {
		if recordNotifiedTruthy(records[index].raw) {
			continue
		}
		notified := true
		records[index].Notified = &notified
	}
	if err := writeCrashLog(records, path); err != nil {
		return &copied
	}
	return &copied
}

// ClearCrashLog removes the crash log; failures are ignored because the records
// can be attached again.
func ClearCrashLog(path string) {
	_ = os.Remove(path)
}
