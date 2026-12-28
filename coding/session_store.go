package coding

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dat267/pier/ai"
)

// Port of core/session-manager.ts (v3 JSONL session trees) and the
// messages.ts custom message shapes it persists.

// CurrentSessionVersion is the on-disk format version.
const CurrentSessionVersion = 3

// SessionHeader is the first line of a session file. Version is nil for
// v1 sessions.
type SessionHeader struct {
	Version       *int    `json:"version,omitempty"`
	ID            string  `json:"id"`
	Timestamp     string  `json:"timestamp"`
	Cwd           string  `json:"cwd"`
	ParentSession *string `json:"parentSession,omitempty"`

	raw json.RawMessage
}

// Type implements the file-entry discriminator.
func (h *SessionHeader) Type() string { return "session" }

// SessionEntryBase is the tree-structured entry identity.
type SessionEntryBase struct {
	ID        string  `json:"id"`
	ParentID  *string `json:"parentId"`
	Timestamp string  `json:"timestamp"`
}

// SessionEntry is the discriminated union of session entries.
type SessionEntry struct {
	Type string `json:"type"`
	SessionEntryBase

	// message entry
	Message json.RawMessage `json:"message,omitempty"`

	// thinking_level_change
	ThinkingLevel string `json:"thinkingLevel,omitempty"`

	// model_change
	Provider string `json:"provider,omitempty"`
	ModelID  string `json:"modelId,omitempty"`

	// compaction
	Summary           string          `json:"summary,omitempty"`
	FirstKeptEntryID  string          `json:"firstKeptEntryId,omitempty"`
	TokensBefore      int64           `json:"tokensBefore,omitempty"`
	Details           json.RawMessage `json:"details,omitempty"`
	Usage             *ai.Usage       `json:"usage,omitempty"`
	FromHook          *bool           `json:"fromHook,omitempty"`
	SystemMessageJSON json.RawMessage `json:"systemMessage,omitempty"`

	// branch_summary
	FromID string `json:"fromId,omitempty"`

	// custom
	CustomType string `json:"customType,omitempty"`
	// Data is the custom entry payload (upstream CustomEntry.data).
	Data json.RawMessage `json:"data,omitempty"`

	// custom_message
	Content json.RawMessage `json:"content,omitempty"`
	Display *bool           `json:"display,omitempty"`

	// label
	TargetID string  `json:"targetId,omitempty"`
	Label    *string `json:"label,omitempty"`

	// session_info
	Name *string `json:"name,omitempty"`

	// context_edit: null omits the target from model context; a value replaces
	// only its content (upstream ContextEditEntry.replacement).
	Replacement json.RawMessage `json:"replacement,omitempty"`

	// usage: model-attributed usage that is not part of LLM context
	Kind  string  `json:"kind,omitempty"`
	Model string  `json:"model,omitempty"`
	Note  *string `json:"note,omitempty"`

	raw json.RawMessage

	// A message entry loaded from a session file keeps only its index fields.
	// Its line stays on disk and is read back on demand: a 250MB session would
	// otherwise hold its whole self in the heap for the life of the process,
	// though only the entries in the compaction window are ever used (D488).
	lazy       bool
	lineOffset int64
	lineLength int32
	// role is the message's JSON role, captured by the loader so the
	// conversation and compaction checks never need the payload. roleKnown
	// distinguishes "no role member" from "not read yet".
	role      string
	roleKnown bool
}

// Raw returns the entry's decoded raw JSON.
func (e *SessionEntry) Raw() json.RawMessage { return e.raw }

// FileEntry is a header or entry line.
type FileEntry struct {
	Header *SessionHeader
	Entry  *SessionEntry
}

// MarshalFileEntry encodes one JSONL line.
func MarshalFileEntry(entry FileEntry) (string, error) {
	if entry.Header != nil {
		enc, err := ai.MarshalJSON(entry.Header)
		return string(enc) + "\n", err
	}
	enc, err := ai.MarshalJSON(entry.Entry)
	return string(enc) + "\n", err
}

// MarshalJSON re-emits a header loaded from a file from its retained line.
// Upstream rewrites a migrated file by stringifying the parsed objects, so
// members the port does not model survive and keep their order. Headers the
// port constructs have no retained line and are encoded field by field.
func (h *SessionHeader) MarshalJSON() ([]byte, error) {
	if len(h.raw) > 0 {
		return h.raw, nil
	}
	version := CurrentSessionVersion
	if h.Version != nil {
		version = *h.Version
	}
	return ai.MarshalJSON(struct {
		Type          string  `json:"type"`
		Version       int     `json:"version,omitempty"`
		ID            string  `json:"id"`
		Timestamp     string  `json:"timestamp"`
		Cwd           string  `json:"cwd"`
		ParentSession *string `json:"parentSession,omitempty"`
	}{
		Type: "session", Version: version,
		ID: h.ID, Timestamp: h.Timestamp, Cwd: h.Cwd, ParentSession: h.ParentSession,
	})
}

// MarshalJSON likewise re-emits a loaded entry from its retained line. The
// session rewrite, branch and export paths mutate members through the raw
// helpers below so those changes reach the emitted line.
func (e *SessionEntry) MarshalJSON() ([]byte, error) {
	if len(e.raw) > 0 {
		return e.raw, nil
	}
	// A lazily loaded line is only ever re-emitted from its retained bytes, so
	// reaching this with no bytes means a caller skipped hydration and would
	// otherwise write a re-encoded line that loses unknown members and order.
	if e.lazy {
		return nil, fmt.Errorf("session entry %s: lazily loaded line marshalled without its file bytes", e.ID)
	}
	// The reference builds each entry as an object literal that spreads the
	// base members (id, parentId, timestamp) over the type's own, so these four
	// types carry their payload before or interleaved with the base members
	// instead of after them (CR-073). Every other type matches the struct order
	// and keeps the plain encoding below.
	switch e.Type {
	case "custom":
		return ai.MarshalJSON(struct {
			Type       string          `json:"type"`
			CustomType string          `json:"customType"`
			Data       json.RawMessage `json:"data,omitempty"`
			ID         string          `json:"id"`
			ParentID   *string         `json:"parentId"`
			Timestamp  string          `json:"timestamp"`
		}{e.Type, e.CustomType, e.Data, e.ID, e.ParentID, e.Timestamp})
	case "custom_message":
		return ai.MarshalJSON(struct {
			Type       string          `json:"type"`
			CustomType string          `json:"customType"`
			Content    json.RawMessage `json:"content"`
			Display    bool            `json:"display"`
			Details    json.RawMessage `json:"details,omitempty"`
			ID         string          `json:"id"`
			ParentID   *string         `json:"parentId"`
			Timestamp  string          `json:"timestamp"`
		}{e.Type, e.CustomType, e.Content, e.Display != nil && *e.Display, e.Details, e.ID, e.ParentID, e.Timestamp})
	case "branch_summary":
		return ai.MarshalJSON(struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			ParentID  *string         `json:"parentId"`
			Timestamp string          `json:"timestamp"`
			FromID    string          `json:"fromId"`
			Summary   string          `json:"summary"`
			Details   json.RawMessage `json:"details,omitempty"`
			Usage     *ai.Usage       `json:"usage,omitempty"`
			FromHook  *bool           `json:"fromHook,omitempty"`
		}{e.Type, e.ID, e.ParentID, e.Timestamp, e.FromID, e.Summary, e.Details, e.Usage, e.FromHook})
	case "usage":
		return ai.MarshalJSON(struct {
			Type      string    `json:"type"`
			ID        string    `json:"id"`
			ParentID  *string   `json:"parentId"`
			Timestamp string    `json:"timestamp"`
			Kind      string    `json:"kind"`
			Provider  string    `json:"provider"`
			Model     string    `json:"model"`
			Usage     *ai.Usage `json:"usage"`
			Note      *string   `json:"note,omitempty"`
		}{e.Type, e.ID, e.ParentID, e.Timestamp, e.Kind, e.Provider, e.Model, e.Usage, e.Note})
	}
	type entryJSON SessionEntry
	return ai.MarshalJSON((*entryJSON)(e))
}

// setRawMember replaces a top-level member in a retained line, or appends it
// when absent, matching JavaScript property assignment order. A nil raw (an
// entry the port constructed) needs no update: the struct encoding writes it.
func (e *SessionEntry) setRawMember(key string, value json.RawMessage) {
	if len(e.raw) == 0 {
		return
	}
	if updated, ok := setRawJSONMember(e.raw, key, value); ok {
		e.raw = updated
	}
}

// setParentID re-chains the entry and its retained line. Upstream mutates the
// stored parentId in place when it drops label entries or exports a branch.
func (e *SessionEntry) setParentID(parentID *string) {
	e.ParentID = parentID
	e.setRawMember("parentId", mustMarshalJSON(parentID))
}

// setFirstKeptEntryID replaces a compaction target in the struct and line.
func (e *SessionEntry) setFirstKeptEntryID(id string) {
	e.FirstKeptEntryID = id
	e.setRawMember("firstKeptEntryId", mustMarshalJSON(id))
}

// deleteRawMember removes a top-level member from a retained line.
func (e *SessionEntry) deleteRawMember(key string) {
	if len(e.raw) == 0 {
		return
	}
	if updated, ok := deleteRawJSONMember(e.raw, key); ok {
		e.raw = updated
	}
}

// setRawJSONMember rebuilds raw with key set to value, keeping every other
// member and its position.
func setRawJSONMember(raw json.RawMessage, key string, value json.RawMessage) (json.RawMessage, bool) {
	keys, values, err := readJSONObjectOrdered(raw)
	if err != nil {
		return raw, false
	}
	existing, exists := values[key]
	if exists && bytes.Equal(existing, value) {
		// The line already holds this value in this position, so rebuilding it
		// would reproduce the same bytes: export re-chains every entry, and on a
		// linear branch almost none of them change.
		return raw, true
	}
	if !exists {
		keys = append(keys, key)
	}
	values[key] = value
	return joinRawJSONObject(keys, values), true
}

// deleteRawJSONMember rebuilds raw without key.
func deleteRawJSONMember(raw json.RawMessage, key string) (json.RawMessage, bool) {
	keys, values, err := readJSONObjectOrdered(raw)
	if err != nil {
		return raw, false
	}
	filtered := keys[:0]
	for _, existing := range keys {
		if existing != key {
			filtered = append(filtered, existing)
		}
	}
	if len(filtered) == len(keys) {
		return raw, true
	}
	delete(values, key)
	return joinRawJSONObject(filtered, values), true
}

func joinRawJSONObject(keys []string, values map[string]json.RawMessage) json.RawMessage {
	var buffer bytes.Buffer
	buffer.WriteByte('{')
	for index, key := range keys {
		if index > 0 {
			buffer.WriteByte(',')
		}
		encodedKey, err := ai.MarshalJSON(key)
		if err != nil {
			return nil
		}
		buffer.Write(encodedKey)
		buffer.WriteByte(':')
		buffer.Write(values[key])
	}
	buffer.WriteByte('}')
	return buffer.Bytes()
}

// sessionLineMeta is what the index scan extracts from one JSONL line.
type sessionLineMeta struct {
	typ       string
	id        string
	parentID  *string
	timestamp string
	message   []byte // the raw "message" member value, nil when absent
}

// scanSessionLine extracts the top-level members a lazy load needs without a
// structural JSON decode. Message entries are ~98% of a real session file's
// bytes and are complete with their base fields plus the raw message, so the
// loader can skip decoding them entirely. The scanner is conservative: any
// shape it does not fully understand — escaped strings, unexpected members,
// non-objects, malformed structure — returns ok=false and the caller
// full-decodes the line instead, so the two paths can never disagree.
func scanSessionLine(line []byte) (sessionLineMeta, bool) {
	var meta sessionLineMeta
	i := 0
	skipSpace := func() {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r' || line[i] == '\n') {
			i++
		}
	}
	skipSpace()
	if i >= len(line) || line[i] != '{' {
		return meta, false
	}
	i++
	first := true
	var sawType, sawID, sawTimestamp, sawParentID, sawMessage bool
	var idVal, tsVal []byte
	for {
		skipSpace()
		if i >= len(line) {
			return meta, false
		}
		if line[i] == '}' {
			i++
			break
		}
		if !first {
			if line[i] != ',' {
				return meta, false
			}
			i++
			skipSpace()
			if i < len(line) && line[i] == '}' {
				return meta, false // trailing comma: not valid JSON
			}
		}
		// The scanner only accepts escape-free strings, so keys can be
		// compared in place: no per-line map, no key allocation.
		key, n, ok := scanPlainStringBytes(line[i:])
		if !ok {
			return meta, false
		}
		i += n
		skipSpace()
		if i >= len(line) || line[i] != ':' {
			return meta, false
		}
		i++
		skipSpace()
		switch {
		case bytes.Equal(key, []byte("type")):
			if sawType {
				return meta, false // duplicate member: the decoder rejects it
			}
			sawType = true
			val, n, ok := scanPlainStringBytes(line[i:])
			if !ok {
				return meta, false
			}
			meta.typ = string(val)
			i += n
		case bytes.Equal(key, []byte("id")):
			if sawID {
				return meta, false
			}
			sawID = true
			idVal, n, ok = scanPlainStringBytes(line[i:])
			if !ok {
				return meta, false
			}
			i += n
		case bytes.Equal(key, []byte("timestamp")):
			if sawTimestamp {
				return meta, false
			}
			sawTimestamp = true
			tsVal, n, ok = scanPlainStringBytes(line[i:])
			if !ok {
				return meta, false
			}
			i += n
		case bytes.Equal(key, []byte("parentId")):
			if sawParentID {
				return meta, false
			}
			sawParentID = true
			if bytes.HasPrefix(line[i:], []byte("null")) {
				i += 4
			} else {
				val, n, ok := scanPlainStringBytes(line[i:])
				if !ok {
					return meta, false
				}
				parent := string(val)
				meta.parentID = &parent
				i += n
			}
		case bytes.Equal(key, []byte("message")):
			if sawMessage {
				return meta, false
			}
			sawMessage = true
			n, ok := skipJSONValue(line[i:])
			if !ok {
				return meta, false
			}
			meta.message = line[i : i+n]
			i += n
		default:
			// An unknown member means the shell would silently drop it;
			// only lines whose members are all understood can be shelled.
			return meta, false
		}
		first = false
	}
	skipSpace()
	if i != len(line) {
		return meta, false
	}
	meta.id = string(idVal)
	meta.timestamp = string(tsVal)
	return meta, true
}

// scanPlainStringBytes consumes one JSON string that contains no escape
// sequences and returns its raw inner bytes as a subslice of s (no copy).
// Anything else — missing quotes, an escape, an unterminated string — fails,
// which is what the scanner wants: it must reject every string it cannot
// take at face value.
func scanPlainStringBytes(s []byte) (content []byte, consumed int, ok bool) {
	if len(s) < 2 || s[0] != '"' {
		return nil, 0, false
	}
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '"':
			content := s[1:i:i]
			// The typed decoder replaces invalid UTF-8 with U+FFFD; the fast
			// path must not pass the raw bytes through (M147).
			if !utf8.Valid(content) {
				return nil, 0, false
			}
			return content, i + 1, true
		case '\\':
			return nil, 0, false
		}
		if s[i] < 0x20 {
			// Raw control characters are not valid JSON string content.
			return nil, 0, false
		}
	}
	return nil, 0, false
}

// skipJSONString consumes one JSON string with proper escape handling and
// copies nothing: the bytes are being skipped, not kept. The next quote is
// found with IndexByte and only a quote preceded by an odd run of backslashes
// is escaped, so the common case scans at memchr speed.
func skipJSONString(s []byte) (consumed int, ok bool) {
	if len(s) < 2 || s[0] != '"' {
		return 0, false
	}
	for i := 1; i < len(s); {
		quote := bytes.IndexByte(s[i:], '"')
		if quote < 0 {
			return 0, false
		}
		backslashes := 0
		for back := i + quote - 1; back >= i && s[back] == '\\'; back-- {
			backslashes++
		}
		if backslashes%2 == 0 {
			return i + quote + 1, true
		}
		i += quote + 1
	}
	return 0, false
}

// skipJSONValue consumes one strictly valid JSON value without allocating. It
// replaced a structural bracket counter that accepted invalid escapes, raw
// control characters, leading zeros and trailing commas, which let malformed
// session lines become message shells instead of falling back to the decoder
// (M146).
func skipJSONValue(s []byte) (consumed int, ok bool) {
	end, ok := scanJSONValueAt(s, 0, 0)
	if !ok {
		return 0, false
	}
	return end, true
}

const maxSessionJSONDepth = 10000

// skipJSONSpace advances past JSON whitespace at i.
func skipJSONSpace(s []byte, i int) int {
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanJSONValueAt(s []byte, i int, depth int) (int, bool) {
	if i >= len(s) || depth > maxSessionJSONDepth {
		return 0, false
	}
	switch s[i] {
	case '"':
		return scanJSONStringStrict(s, i)
	case '{':
		i++
		i = skipJSONSpace(s, i)
		if i < len(s) && s[i] == '}' {
			return i + 1, true
		}
		for {
			i = skipJSONSpace(s, i)
			if i >= len(s) || s[i] != '"' {
				return 0, false
			}
			next, ok := scanJSONStringStrict(s, i)
			if !ok {
				return 0, false
			}
			i = skipJSONSpace(s, next)
			if i >= len(s) || s[i] != ':' {
				return 0, false
			}
			i = skipJSONSpace(s, i+1)
			next, ok = scanJSONValueAt(s, i, depth+1)
			if !ok {
				return 0, false
			}
			i = skipJSONSpace(s, next)
			if i >= len(s) {
				return 0, false
			}
			switch s[i] {
			case ',':
				i++
			case '}':
				return i + 1, true
			default:
				return 0, false
			}
		}
	case '[':
		i++
		i = skipJSONSpace(s, i)
		if i < len(s) && s[i] == ']' {
			return i + 1, true
		}
		for {
			i = skipJSONSpace(s, i)
			next, ok := scanJSONValueAt(s, i, depth+1)
			if !ok {
				return 0, false
			}
			i = skipJSONSpace(s, next)
			if i >= len(s) {
				return 0, false
			}
			switch s[i] {
			case ',':
				i++
			case ']':
				return i + 1, true
			default:
				return 0, false
			}
		}
	case 't':
		if bytes.HasPrefix(s[i:], []byte("true")) {
			return i + 4, true
		}
	case 'f':
		if bytes.HasPrefix(s[i:], []byte("false")) {
			return i + 5, true
		}
	case 'n':
		if bytes.HasPrefix(s[i:], []byte("null")) {
			return i + 4, true
		}
	}
	return scanJSONNumberAt(s, i)
}

func scanJSONNumberAt(s []byte, i int) (int, bool) {
	start := i
	if i < len(s) && s[i] == '-' {
		i++
	}
	if i >= len(s) {
		return 0, false
	}
	switch {
	case s[i] == '0':
		i++
	case s[i] >= '1' && s[i] <= '9':
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	default:
		return 0, false
	}
	if i < len(s) && s[i] == '.' {
		i++
		if i >= len(s) || s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if i >= len(s) || s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	if i == start || (i == start+1 && s[start] == '-') {
		return 0, false
	}
	return i, true
}

// scanJSONStringStrict validates escapes and rejects raw control characters.
func scanJSONStringStrict(s []byte, start int) (int, bool) {
	i := start + 1
	for i < len(s) {
		// Most string bytes are ASCII that cannot end the string, start an
		// escape or be a control byte; skip them a word at a time (D425). This
		// scan runs twice per message body (shell, then listing), 233 MB per
		// large session, and a byte-at-a-time switch there was 54.6% of the
		// listing profile.
		if n := scanJSONStringPlainRun(s[i:]); n > 0 {
			i += n
			if i >= len(s) {
				return 0, false
			}
		}
		switch c := s[i]; {
		case c == '"':
			return i + 1, true
		case c == '\\':
			i++
			if i >= len(s) {
				return 0, false
			}
			switch s[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i++
			case 'u':
				if i+4 >= len(s) {
					return 0, false
				}
				for k := 1; k <= 4; k++ {
					hex := s[i+k]
					if (hex < '0' || hex > '9') && (hex < 'a' || hex > 'f') && (hex < 'A' || hex > 'F') {
						return 0, false
					}
				}
				i += 5
			default:
				return 0, false
			}
		case c < 0x20:
			return 0, false
		default:
			i++
		}
	}
	return 0, false
}

// scanJSONStringPlainRun returns the length of the run of bytes at the start
// of s that can appear inside a JSON string without change: no quote, no
// backslash, no control byte. Any byte >= 0x80 counts as plain, matching the
// byte-at-a-time scan this replaces (invalid UTF-8 in a string is the decoder's
// business, exactly as before).
func scanJSONStringPlainRun(s []byte) int {
	i := 0
	for ; i+8 <= len(s); i += 8 {
		word := binary.LittleEndian.Uint64(s[i:])
		if hasJSONStringSpecialByte(word) {
			break
		}
	}
	for ; i < len(s); i++ {
		c := s[i]
		if c == '"' || c == '\\' || c < 0x20 {
			break
		}
	}
	return i
}

// hasJSONStringSpecialByte reports whether any byte of word is a quote, a
// backslash or a control byte (< 0x20). Byte values 0x20-0x7f other than the
// quote and backslash are plain.
func hasJSONStringSpecialByte(word uint64) bool {
	// A zero byte in b^0x22 marks a quote; in b^0x5c a backslash.
	if hasZeroByte(word^0x2222222222222222) || hasZeroByte(word^0x5c5c5c5c5c5c5c5c) {
		return true
	}
	// A byte < 0x20 has its high three bits clear.
	return hasZeroByte(word & 0xe0e0e0e0e0e0e0e0)
}

// hasZeroByte reports whether word contains a zero byte.
func hasZeroByte(word uint64) bool {
	const ones = 0x0101010101010101
	return (word-ones)&^word&0x8080808080808080 != 0
}

// parallelSessionScanBytes is the session size above which the metadata scan
// is split across workers; below it the coordination costs more than the scan.
const parallelSessionScanBytes = 4 << 20

// scanSessionRange scans one line-aligned slice of a session buffer and is the
// body of the buffered loader, extracted so disjoint slices can run in
// parallel. base is the slice's offset in the file, so a lazily loaded entry
// records where its own line sits. The fast path keeps no bytes: every message
// entry becomes an index shell whose payload is read from the file on demand.
func scanSessionRange(chunk []byte, base int64, fast bool) []FileEntry {
	var entries []FileEntry
	for len(chunk) > 0 {
		end := bytes.IndexByte(chunk, '\n')
		var line []byte
		if end == -1 {
			line = chunk
			chunk = nil
		} else {
			line = chunk[:end]
			chunk = chunk[end+1:]
		}
		lineOffset := base
		base += int64(len(line)) + 1
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if fast {
			if meta, ok := scanSessionLine(line); ok && meta.typ == "message" && meta.id != "" {
				role, roleKnown := roleOfMessageSpan(meta.message)
				entry := &SessionEntry{
					Type:       meta.typ,
					ID:         meta.id,
					ParentID:   meta.parentID,
					Timestamp:  meta.timestamp,
					lazy:       true,
					lineOffset: lineOffset,
					lineLength: int32(len(line)),
					role:       role,
					roleKnown:  roleKnown,
				}
				entries = append(entries, FileEntry{Entry: entry})
				continue
			}
		}
		entry, err := UnmarshalFileEntry(string(line))
		if err == nil {
			entries = append(entries, *entry)
		}
	}
	return entries
}

// roleOfMessageSpan reads the message object's top-level role without decoding
// the value. ok is false when the span is not an object the scanner can take at
// face value (escapes, unexpected shapes), so the caller falls back to the full
// decode instead of guessing.
func roleOfMessageSpan(span []byte) (role string, ok bool) {
	if len(span) < 2 || span[0] != '{' {
		return "", false
	}
	i := 1
	for {
		for i < len(span) && (span[i] == ' ' || span[i] == '\t' || span[i] == '\r' || span[i] == '\n') {
			i++
		}
		if i >= len(span) {
			return "", false
		}
		if span[i] == '}' {
			return role, i+1 == len(span)
		}
		key, n, keyOK := scanPlainStringBytes(span[i:])
		if !keyOK {
			return "", false
		}
		i += n
		for i < len(span) && (span[i] == ' ' || span[i] == '\t') {
			i++
		}
		if i >= len(span) || span[i] != ':' {
			return "", false
		}
		i++
		for i < len(span) && (span[i] == ' ' || span[i] == '\t') {
			i++
		}
		if string(key) == "role" {
			value, consumed, valueOK := scanPlainStringBytes(span[i:])
			if !valueOK {
				return "", false
			}
			role = string(value)
			i += consumed
		} else {
			n, valueOK := skipJSONValue(span[i:])
			if !valueOK {
				return "", false
			}
			i += n
		}
		for i < len(span) && (span[i] == ' ' || span[i] == '\t') {
			i++
		}
		if i >= len(span) {
			return "", false
		}
		switch span[i] {
		case ',':
			i++
		case '}':
			return role, i+1 == len(span)
		default:
			return "", false
		}
	}
}

// scanSessionRanges splits a session buffer into workers contiguous ranges,
// each starting and ending at a line boundary (or the buffer's end), so the
// ranges can be scanned independently and appended in file order. Ranges may
// be empty when a long line pulls a boundary past the next one.
func scanSessionRanges(data []byte, workers int) [][2]int {
	workers = max(workers, 1)
	ranges := make([][2]int, workers)
	start := 0
	for worker := 1; worker <= workers; worker++ {
		end := max(len(data)*worker/workers, start)
		if worker < workers && end > 0 && end < len(data) && data[end-1] != '\n' {
			if newline := bytes.IndexByte(data[end:], '\n'); newline >= 0 {
				end += newline + 1
			} else {
				end = len(data)
			}
		}
		if worker == workers {
			end = len(data)
		}
		ranges[worker-1] = [2]int{start, end}
		start = end
	}
	return ranges
}

// LoadEntriesFromFileBuffered loads a session file the lazy way: one scan
// extracts per-line metadata and the raw message member without a structural
// decode, and message entries become complete shells referencing the buffer.
// The returned buffer backs every raw subslice and must be kept alive alongside
// the entries (OpenSession keeps it on the manager). fast reports whether the
// scanner path was used: older-format files are fully decoded instead, because
// the version migration may rewrite them.
func LoadEntriesFromFileBuffered(filePath string) ([]FileEntry, []byte, bool, error) {
	resolved := NormalizePath(filePath, PathInputOptions{})
	if _, err := os.Stat(resolved); err != nil {
		return nil, nil, false, nil
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, nil, false, err
	}
	// The header's version decides the path: a file that needs a migration is
	// fully decoded so the migration sees exactly what it always has.
	fast := !sessionHeaderNeedsMigration(data)

	workers := 1
	if len(data) >= parallelSessionScanBytes {
		// One worker per MiB keeps chunk coordination below the scan cost; the
		// cap keeps a just-over-threshold file from spawning a worker per core.
		workers = min(runtime.GOMAXPROCS(0), max(1, len(data)/(1<<20)))
	}
	var entries []FileEntry
	if workers <= 1 {
		entries = scanSessionRange(data, 0, fast)
	} else {
		ranges := scanSessionRanges(data, workers)
		results := make([][]FileEntry, len(ranges))
		var wait sync.WaitGroup
		for index, lineRange := range ranges {
			if lineRange[0] == lineRange[1] {
				continue
			}
			wait.Add(1)
			go func(index, start, end int) {
				defer wait.Done()
				results[index] = scanSessionRange(data[start:end], int64(start), fast)
			}(index, lineRange[0], lineRange[1])
		}
		wait.Wait()
		for _, result := range results {
			entries = append(entries, result...)
		}
	}
	// Header validation before repair, as in the eager loader.
	if len(entries) == 0 {
		return entries, data, fast, nil
	}
	header := entries[0]
	if header.Header == nil || (header.Header.ID == "" && !sessionHeaderHasStringID(header.Header)) {
		// Upstream loadEntriesFromFile discards everything unless the first
		// parsed entry is a session header whose id is a string, so open
		// reports the file as invalid instead of loading its entries.
		return nil, data, fast, nil
	}
	if !bytes.HasSuffix(data, []byte("\n")) && len(data) > 0 {
		if err := sessionLineWriter(resolved, "\n"); err != nil {
			return nil, nil, fast, err
		}
	}
	if fast {
		// Every fast-path entry is an index shell whose bytes stay in the file,
		// so the file buffer must not outlive this load (D488).
		return entries, nil, true, nil
	}
	return entries, data, fast, nil
}

// sessionHeaderNeedsMigration reports whether the file's first parseable
// entry is a session header older than the current version. Blank and malformed
// lines are skipped like loadEntriesFromFile; a missing version is v1
// (session-manager.ts migrateToCurrentVersion). A file needing migration must
// be fully decoded, because the migration mutates and rewrites its entries.
func sessionHeaderNeedsMigration(data []byte) bool {
	for len(data) > 0 {
		end := bytes.IndexByte(data, '\n')
		var line []byte
		if end < 0 {
			line, data = data, nil
		} else {
			line, data = data[:end], data[end+1:]
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		entry, err := UnmarshalFileEntry(string(line))
		if err != nil {
			continue
		}
		if entry.Header == nil {
			return false
		}
		return entry.Header.Version == nil || *entry.Header.Version < CurrentSessionVersion
	}
	return false
}

// entryTypeFast reads the top-level "type" member straight from the prefix.
// Our writer (and upstream's) emits "type" first, so this dispatches without
// decoding: the probe pass otherwise scans and validates the entire line to
// read one field, doubling the JSON work on 23k-line session loads. Anything
// that does not match the shape falls back to the probe decode.
func entryTypeFast(line string) (string, bool) {
	const prefix = `{"type":"`
	if !strings.HasPrefix(line, prefix) {
		return "", false
	}
	rest := line[len(prefix):]
	before, _, ok := strings.Cut(rest, "\"")
	if !ok || strings.Contains(before, "\\") {
		// An escape would make the cut value differ from the decoded type
		// (for example an escaped "session" header); use the probe decoder.
		return "", false
	}
	return before, true
}

// decodeSessionLine decodes one session JSONL line.: json/v2 rejects
// unpaired surrogate escapes and duplicate member names, both of which
// JSON.parse accepts (pi v1.5.0 f9a26365 reads session lines with JSON.parse), so
// the two rules are turned off here. That can only admit lines that failed
// before; input that already decoded is unchanged.
func decodeSessionLine(data []byte, v any) error {
	err := jsonv2.Unmarshal(data, v,
		jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true))
	if err == nil {
		return nil
	}
	// JSON.parse keeps a number outside float64 range as ±Infinity
	// (session-manager.ts:619), but a typed int64 field cannot hold it and the
	// whole line would otherwise be dropped. Saturate those numbers and retry,
	// so the entry survives with the port's positive-total rule (D368, D845).
	// Only a line that already failed pays for the retry, so the hot path is
	// untouched.
	if saturated, ok := saturateSessionLineNumbers(data); ok {
		if retryErr := jsonv2.Unmarshal(saturated, v,
			jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true)); retryErr == nil {
			return nil
		}
	}
	if err != nil {
		// A timestamp is only ever fed to new Date(...) in the reference, so a
		// number or null is a valid stamp there (new Date(1) is a real 1970
		// value). The typed field is a Go string, which json refuses; retry with
		// the stamp coerced to its JavaScript date string. This can only admit a
		// line that failed before, so every line that decoded is unchanged.
		line, ok := coerceSessionTimestamp(data)
		if !ok {
			return err
		}
		return jsonv2.Unmarshal(line, v,
			jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true))
	}
	return nil
}

// saturateSessionLineNumbers rewrites every ±Infinity number in a session line
// to the largest int64 it can represent, which is what the typed fields hold
// afterwards. A line with none is returned byte for byte, so the fast path and
// the retained raw bytes are unchanged.
//
// Reference: pi v1.8.0 867444aa core/session-manager.ts:619 keeps any line
// JSON.parse accepts; the reference reads tokensBefore/usage as plain numbers
// and never rejects an entry over them.
func saturateSessionLineNumbers(data []byte) ([]byte, bool) {
	value, ok := ai.ParseJavaScriptRecord(data)
	if !ok || value == nil || !containsNonFiniteNumber(value) {
		return nil, false
	}
	encoded, err := ai.MarshalJSON(saturateNonFiniteNumbers(value))
	if err != nil {
		return nil, false
	}
	return encoded, true
}

func containsNonFiniteNumber(value any) bool {
	switch typed := value.(type) {
	case float64:
		return math.IsInf(typed, 0) || math.IsNaN(typed)
	case map[string]any:
		for _, member := range typed {
			if containsNonFiniteNumber(member) {
				return true
			}
		}
	case []any:
		if slices.ContainsFunc(typed, containsNonFiniteNumber) {
			return true
		}
	}
	return false
}

// saturateNonFiniteNumbers replaces each ±Infinity with the int64 bound it
// exceeds. JSON.parse has no way to represent the difference, and the reference
// stores whatever Number it produced.
func saturateNonFiniteNumbers(value any) any {
	switch typed := value.(type) {
	case float64:
		if math.IsInf(typed, 1) {
			return json.Number("9223372036854775807")
		}
		if math.IsInf(typed, -1) {
			return json.Number("-9223372036854775808")
		}
		return typed
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, member := range typed {
			out[key] = saturateNonFiniteNumbers(member)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, member := range typed {
			out[index] = saturateNonFiniteNumbers(member)
		}
		return out
	default:
		return value
	}
}

// coerceSessionTimestamp replaces a top-level "timestamp" member whose value is
// not a string with the string new Date(...) would produce for it, so the typed
// decode can accept the line. It reports false when there is nothing to rewrite,
// and leaves member order and every other byte alone.
//
// Reference: pi v1.6.0 faac5858 core/session-manager.ts:617 parseSessionEntryLine
// keeps any line JSON.parse accepts, and the timestamp's only use is
// new Date(entry.timestamp) (agent-session.ts entryTimestampMS), where a number
// is milliseconds since the epoch and null is 0.
func coerceSessionTimestamp(data []byte) ([]byte, bool) {
	keys, values, err := readJSONObjectOrdered(data)
	if err != nil {
		return nil, false
	}
	raw, ok := values["timestamp"]
	if !ok || len(raw) == 0 {
		return nil, false
	}
	switch raw[0] {
	case '"':
		return nil, false // already a string: the fast path handles it
	case 'n':
		if string(raw) != "null" {
			return nil, false
		}
		// new Date(null).getTime() is 0, the same "no time" the typed field
		// already gives an absent stamp.
		values["timestamp"], _ = ai.MarshalJSON("")
	default:
		// JSON.parse admits an out-of-range number as ±Infinity (D845); Go's
		// json.Unmarshal rejects it, so parse the raw token like JavaScript's
		// Number instead and keep the entry with the invalid-date stamp.
		ms, err := strconv.ParseFloat(string(bytes.TrimSpace(raw)), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return nil, false
		}
		values["timestamp"], _ = ai.MarshalJSON(sessionTimestampFromMilliseconds(ms))
	}
	return joinRawJSONObject(keys, values), true
}

// sessionTimestampFromMilliseconds renders milliseconds since the epoch as the
// session timestamp layout, so a coerced stamp parses back to the same instant.
func sessionTimestampFromMilliseconds(ms float64) string {
	const maxJSDateMilliseconds = 8.64e15
	if math.IsNaN(ms) || math.IsInf(ms, 0) || ms > maxJSDateMilliseconds || ms < -maxJSDateMilliseconds {
		// new Date(NaN).toISOString() throws, but the value can never reach a
		// caller that compares times: an unparseable stamp reads as no time.
		return ""
	}
	instant := time.UnixMilli(int64(ms)).UTC()
	// ISO 8601 writes a year outside 0000-9999 as an expired/expanded form: six
	// digits with a mandatory sign ("+010000", "-000001"). Go's layout renders
	// "10000" and "-1" instead, which is not a valid date to Date.parse or to
	// RFC 3339, so the stamp would read back as no time at all.
	if year := instant.Year(); year < 0 || year > 9999 {
		sign := "+"
		if year < 0 {
			sign, year = "-", -year
		}
		return fmt.Sprintf("%s%06d%s", sign, year, instant.Format("-01-02T15:04:05.000Z"))
	}
	return instant.Format(sessionTimestampLayout)
}

// UnmarshalFileEntry decodes one JSONL line.
func UnmarshalFileEntry(line string) (*FileEntry, error) {
	// encoding/json/v2 directly: the v1 API wraps v2 with legacy compatibility
	// (case-insensitive members, etc.) that costs ~2.5x on the 23k-line session
	// loads — measured at 707ms vs 276ms against upstream for a 55MB file.
	// Custom UnmarshalJSON methods on the message types still run, through v2's
	// arshaler wrapper.
	typ, fast := entryTypeFast(line)
	if !fast {
		var probe struct {
			Type string `json:"type"`
		}
		if err := decodeSessionLine([]byte(line), &probe); err != nil {
			return nil, err
		}
		typ = probe.Type
	}
	if typ == "session" {
		var header SessionHeader
		if err := decodeSessionLine([]byte(line), &header); err != nil {
			return nil, err
		}
		header.raw = json.RawMessage(line)
		return &FileEntry{Header: &header}, nil
	}
	var entry SessionEntry
	if err := decodeSessionLine([]byte(line), &entry); err != nil {
		return nil, err
	}
	entry.raw = json.RawMessage(line)
	return &FileEntry{Entry: &entry}, nil
}

// sessionHeaderHasStringID reports whether the header's JSON carried an "id"
// member holding a string. The typed field cannot tell a missing id from an
// empty one, and the reference accepts any string id, including "".
func sessionHeaderHasStringID(header *SessionHeader) bool {
	if header == nil || len(header.raw) == 0 {
		return false
	}
	var probe map[string]json.RawMessage
	if json.Unmarshal(header.raw, &probe) != nil {
		return false
	}
	raw, ok := probe["id"]
	if !ok || len(raw) == 0 || raw[0] != '"' {
		// Absent, null and non-string ids are not the reference's string id.
		return false
	}
	var text string
	return json.Unmarshal(raw, &text) == nil
}

// UUIDv7 generates a time-ordered UUID (port of uuidv7).
func UUIDv7() string {
	var b [16]byte
	if _, err := rand.Read(b[8:]); err != nil {
		panic(err)
	}
	ms := uint64(time.Now().UnixMilli())
	binary.BigEndian.PutUint64(b[:8], ms<<16)
	b[6] = 0x70 | (b[6] & 0x0F) // version 7
	b[8] = 0x80 | (b[8] & 0x3F) // variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// sessionIDRegex matches a session id: alphanumeric at both ends, with
// '-', '_' and '.' allowed inside.
var sessionIDRegex = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?$`)

// AssertValidSessionID validates a user-provided session id.
func AssertValidSessionID(id string) error {
	if !sessionIDRegex.MatchString(id) {
		return errors.New("Session id must be non-empty, contain only alphanumeric characters, '-', '_', and '.', and start and end with an alphanumeric character")
	}
	return nil
}

// generateID makes a unique short id (8 hex chars, collision-checked). The
// characters come from the random tail of the UUID: upstream slices a random
// (v4) UUID, whose every character is random, while a UUIDv7 starts with the
// millisecond timestamp — slicing its head made every id generated in the same
// ~4.3 s window identical, so the retry loop burned 100 UUIDs and the fallback
// handed out full-length ids.
func generateID(byID map[string]*SessionEntry) string {
	for range 100 {
		id := strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(UUIDv7(), "-", ""), "_", ""), ".", "")
		id = id[len(id)-8:]
		if _, taken := byID[id]; !taken {
			return id
		}
	}
	return strings.ReplaceAll(UUIDv7(), "-", "")
}

// Migration functions.

// migrateV1ToV2 adds id/parentId tree structure (mutates entries). Upstream
// assigns the new members on the parsed object, so they land after the v1
// members; the retained line is rebuilt the same way instead of via the
// struct's field order.
func migrateV1ToV2(entries []FileEntry) {
	ids := map[string]bool{}
	var prevID *string
	for i := range entries {
		if entries[i].Header != nil {
			version := 2
			setHeaderVersion(entries[i].Header, version)
			continue
		}
		entry := entries[i].Entry
		id := generateID(nil)
		for ids[id] {
			id = generateID(nil)
		}
		ids[id] = true
		entry.ID = id
		entry.ParentID = prevID
		entry.setRawMember("id", mustMarshalJSON(id))
		entry.setRawMember("parentId", mustMarshalJSON(prevID))

		// firstKeptEntryIndex → firstKeptEntryId for compaction.
		if entry.Type == "compaction" {
			if index, ok := legacyFirstKeptIndex(entry.raw); ok {
				if targetID := firstKeptTargetID(entries, index); targetID != "" {
					entry.FirstKeptEntryID = targetID
					entry.setRawMember("firstKeptEntryId", mustMarshalJSON(targetID))
				}
				entry.deleteRawMember("firstKeptEntryIndex")
			}
		}
		entryID := entry.ID
		prevID = &entryID
	}
}

// migrateV2ToV3 renames hookMessage roles to custom, replacing the value in
// place so the message's member order survives the rewrite.
func migrateV2ToV3(entries []FileEntry) {
	for i := range entries {
		if entries[i].Header != nil {
			setHeaderVersion(entries[i].Header, 3)
			continue
		}
		entry := entries[i].Entry
		if entry.Type != "message" || len(entry.Message) == 0 {
			continue
		}
		_, values, err := readJSONObjectOrdered(entry.Message)
		if err != nil {
			continue
		}
		roleRaw, ok := values["role"]
		if !ok {
			continue
		}
		var role string
		if json.Unmarshal(roleRaw, &role) != nil || role != "hookMessage" {
			continue
		}
		message, ok := setRawJSONMember(entry.Message, "role", json.RawMessage(`"custom"`))
		if !ok {
			continue
		}
		entry.Message = message
		entry.setRawMember("message", message)
	}
}

func setHeaderVersion(header *SessionHeader, version int) {
	header.Version = &version
	if updated, ok := setRawJSONMember(header.raw, "version", mustMarshalJSON(version)); ok {
		header.raw = updated
	}
}

// legacyFirstKeptIndex reports the v1 compaction cut index. A JSON number that
// is not a usable array index yields -1: upstream still deletes the legacy key
// because typeof value === "number", but resolves no target entry.
func legacyFirstKeptIndex(raw json.RawMessage) (int, bool) {
	_, values, err := readJSONObjectOrdered(raw)
	if err != nil {
		return 0, false
	}
	value, ok := values["firstKeptEntryIndex"]
	if !ok {
		return 0, false
	}
	trimmed := bytes.TrimSpace(value)
	if len(trimmed) == 0 || (trimmed[0] != '-' && (trimmed[0] < '0' || trimmed[0] > '9')) {
		return 0, false
	}
	number, err := strconv.ParseFloat(string(trimmed), 64)
	// A value above int64 max is a float64 that rounds to 2^63, and converting
	// it to int wrapped to MinInt64 rather than the -1 sentinel this promises.
	// Indexing past the end resolves no target in the reference either, so any
	// unusable value reports the sentinel.
	if err != nil || math.IsNaN(number) || number != math.Trunc(number) ||
		number < 0 || number >= 9223372036854775808.0 {
		return -1, true
	}
	return int(number), true
}

// firstKeptTargetID resolves the v1 index against the whole file entry array.
// Forward references have no id yet while the migration runs, which upstream
// writes as an omitted member; a session header is never a target.
func firstKeptTargetID(entries []FileEntry, index int) string {
	if index < 0 || index >= len(entries) || entries[index].Entry == nil {
		return ""
	}
	return entries[index].Entry.ID
}

// migrateToCurrentVersion brings entries to v3; returns true when applied.
func migrateToCurrentVersion(entries []FileEntry) bool {
	version := 1
	for _, entry := range entries {
		if entry.Header != nil {
			if entry.Header.Version != nil {
				version = *entry.Header.Version
			}
			break
		}
	}
	if version >= CurrentSessionVersion {
		return false
	}
	if version < 2 {
		migrateV1ToV2(entries)
	}
	if version < 3 {
		migrateV2ToV3(entries)
	}
	return true
}

// GetLatestCompactionEntry scans entries in reverse.
func GetLatestCompactionEntry(entries []SessionEntry) *SessionEntry {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Type == "compaction" {
			return &entries[i]
		}
	}
	return nil
}

// buildSessionPath walks the parent chain from the leaf to the root. D287:
// malformed persisted graphs stop at the first repeated ID instead of looping.
func buildSessionPath(entries []SessionEntry, leafID *string, byID map[string]*SessionEntry) []SessionEntry {
	if byID == nil {
		byID = map[string]*SessionEntry{}
		for i := range entries {
			byID[entries[i].ID] = &entries[i]
		}
	}
	if leafID != nil && *leafID == "" {
		// Upstream treats a falsy leafId that is not null as absent and walks
		// from the last entry; only null yields no path, and Go cannot tell a
		// null pointer's target from an absent one, so nil already means the
		// last entry.
		leafID = nil
	}
	var leaf *SessionEntry
	if leafID != nil {
		leaf = byID[*leafID]
	}
	if leaf == nil && len(entries) > 0 {
		leaf = &entries[len(entries)-1]
	}
	if leaf == nil {
		return nil
	}
	var path []SessionEntry
	seen := make(map[string]struct{})
	current := leaf
	for current != nil {
		if _, exists := seen[current.ID]; exists {
			break
		}
		seen[current.ID] = struct{}{}
		path = append(path, *current)
		if current.ParentID != nil {
			current = byID[*current.ParentID]
		} else {
			current = nil
		}
	}
	// reverse
	slices.Reverse(path)
	return path
}

// getSessionContextSettingsFromPointers resolves thinking level and model from
// a path of pointers.
//
// A lazily loaded entry carries no message bytes (D488), so the assistant's
// provider and model are read from its line here rather than from the empty
// member: the model this context was written under is what /resume restores and
// the footer prints, and an index-only load used to report none.
func getSessionContextSettingsFromPointers(path []*SessionEntry, payloads *payloadReader) (thinkingLevel string, model *SessionModelRef) {
	// Later entries win, so resolve both by scanning from the end and stopping
	// at the first hit for each. Decoding every message entry to look for the
	// last assistant (as the forward scan did) made a projection of a large
	// session O(messages) in JSON parsing for settings alone — it is what
	// AppendCompaction paid under the session lock.
	thinkingLevel = "off"
	foundThinking := false
	for _, entry := range slices.Backward(path) {

		if !foundThinking && entry.Type == "thinking_level_change" {
			thinkingLevel = entry.ThinkingLevel
			foundThinking = true
		}
		if model == nil {
			if provider, modelID, ok := entryModelRef(entry, payloads); ok {
				model = &SessionModelRef{Provider: provider, ModelID: modelID}
			}
		}
		if foundThinking && model != nil {
			break
		}
	}
	return thinkingLevel, model
}

// SessionModelRef is the model reference in a session context.
type SessionModelRef struct {
	Provider string `json:"provider"`
	ModelID  string `json:"modelId"`
}

// SessionContext is the resolved LLM context of a session.
type SessionContext struct {
	Messages      []ai.Message
	ThinkingLevel string
	Model         *SessionModelRef
	// Entries are the context entries the messages were resolved from
	// (upstream buildSessionProjection returns them alongside the messages).
	Entries []SessionEntry
}

// Custom message shapes (core/messages.ts).

const (
	CompactionSummaryPrefix = "The conversation history before this point was compacted into the following summary:\n\n<summary>\n"
	CompactionSummarySuffix = "\n</summary>"
	BranchSummaryPrefix     = "The following is a summary of a branch that this conversation came back from:\n\n<summary>\n"
	BranchSummarySuffix     = "</summary>"
)

// CreateCustomMessage builds a custom-role AgentMessage.
// customMessagePayload is the flat CustomMessage shape (core/messages.ts
// field order); details is omitted when absent.
type customMessagePayload struct {
	Role       string          `json:"role"`
	CustomType string          `json:"customType"`
	Content    json.RawMessage `json:"content"`
	Display    *bool           `json:"display,omitempty"`
	Details    json.RawMessage `json:"details,omitempty"`
	Timestamp  int64           `json:"timestamp"`
}

// compactionSummaryPayload is the flat CompactionSummaryMessage shape.
type compactionSummaryPayload struct {
	Role         string `json:"role"`
	Summary      string `json:"summary"`
	TokensBefore int64  `json:"tokensBefore"`
	Timestamp    int64  `json:"timestamp"`
}

// branchSummaryPayload is the flat BranchSummaryMessage shape.
type branchSummaryPayload struct {
	Role      string `json:"role"`
	Summary   string `json:"summary"`
	FromID    string `json:"fromId"`
	Timestamp int64  `json:"timestamp"`
}

func CreateCustomMessage(customType string, content json.RawMessage, display bool, details json.RawMessage, timestamp int64) *ai.CustomMessage {
	return createCustomMessage(customType, content, &display, details, timestamp)
}

// createCustomMessage builds the message with the entry's own display value, so
// an entry written without one yields a message without the field (upstream
// spreads entry.display, undefined and all).
func createCustomMessage(customType string, content json.RawMessage, display *bool, details json.RawMessage, timestamp int64) *ai.CustomMessage {
	raw, _ := ai.MarshalJSON(customMessagePayload{
		Role: "custom", CustomType: customType, Content: content, Display: display,
		Details: details, Timestamp: timestamp,
	})
	return &ai.CustomMessage{Role: "custom", Content: raw, Timestamp: timestamp}
}

// CreateCompactionSummaryMessage builds the compaction summary custom message.
func CreateCompactionSummaryMessage(summary string, tokensBefore int64, timestamp int64) *ai.CustomMessage {
	raw, _ := ai.MarshalJSON(compactionSummaryPayload{
		Role: RoleCompactionSummary, Summary: summary, TokensBefore: tokensBefore, Timestamp: timestamp,
	})
	return &ai.CustomMessage{Role: RoleCompactionSummary, Content: raw, Timestamp: timestamp}
}

// CreateBranchSummaryMessage builds the branch summary custom message.
func CreateBranchSummaryMessage(summary string, fromID string, timestamp int64) *ai.CustomMessage {
	raw, _ := ai.MarshalJSON(branchSummaryPayload{
		Role: RoleBranchSummary, Summary: summary, FromID: fromID, Timestamp: timestamp,
	})
	return &ai.CustomMessage{Role: RoleBranchSummary, Content: raw, Timestamp: timestamp}
}

// SessionEntryToContextMessages projects one entry into LLM messages
// (port of sessionEntryToContextMessages).
func SessionEntryToContextMessages(entry *SessionEntry) []ai.Message {
	switch entry.Type {
	case "message":
		message, err := ai.UnmarshalMessage(entry.Message)
		if err != nil {
			return nil
		}
		return []ai.Message{message}
	case "custom_message":
		content := entry.Content
		if len(content) == 0 || bytes.Equal(bytes.TrimSpace(content), []byte("null")) {
			content = json.RawMessage(`[]`)
		}
		return []ai.Message{createCustomMessage(entry.CustomType, content, entry.Display, entry.Details, entryTimestampMS(entry))}
	case "branch_summary":
		if entry.Summary != "" {
			return []ai.Message{CreateBranchSummaryMessage(entry.Summary, entry.FromID, entryTimestampMS(entry))}
		}
	case "compaction":
		// The summary stands in for the entries it replaced, so it is stamped
		// with the compaction's own time (upstream passes entry.timestamp to the
		// message factory, which converts it).
		summary := CreateCompactionSummaryMessage(entry.Summary, entry.TokensBefore, entryTimestampMS(entry))
		// A compaction carries the system message its summary replaced (upstream
		// appendCompaction records it), and the projection emits it first so a
		// resumed session keeps the tool declarations.
		if system := recordedSystemMessage(entry); system != nil {
			return []ai.Message{system, summary}
		}
		return []ai.Message{summary}
	}
	return nil
}

// recordedSystemMessage reads the system message a compaction recorded. An
// unreadable one is dropped; the summary is never lost with it.
func recordedSystemMessage(entry *SessionEntry) *ai.SystemMessage {
	raw := bytes.TrimSpace(entry.SystemMessageJSON)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	message := &ai.SystemMessage{}
	if err := json.Unmarshal(raw, message); err != nil {
		return nil
	}
	return message
}

// BuildContextEntries builds the active, compaction-aware session entry
// list following the leaf path (port of buildContextEntries).
func BuildContextEntries(entries []SessionEntry, leafID *string, byID map[string]*SessionEntry) []SessionEntry {
	return buildContextEntries(entries, leafID, byID, nil)
}

// buildContextEntries is BuildContextEntries reading entries through the
// session's message cache (nil is the reference path).
func buildContextEntries(entries []SessionEntry, leafID *string, byID map[string]*SessionEntry, cache *messageCache) []SessionEntry {
	return compactionWindowFromValues(buildSessionPath(entries, leafID, byID), cache)
}

// compactionWindowFromValues is the window applied to a value path. Without a
// compaction the path is the window and is returned as it is.
func compactionWindowFromValues(path []SessionEntry, cache *messageCache) []SessionEntry {
	for i := range path {
		if path[i].Type == "compaction" {
			return compactionWindowFromPointers(materializePointers(path), cache)
		}
	}
	return path
}

// compactionWindowFromPointers applies the last compaction on the branch to a
// path of pointers and materializes only the entries the window keeps. A
// projection of a large compacted session used to copy every entry on the path
// (and, before that, the whole entry tree); the pointer walk makes the
// resolution proportional to what it hands out, not to the session size.
func compactionWindowFromPointers(path []*SessionEntry, cache *messageCache) []SessionEntry {
	var kept []SessionEntry
	walkCompactionWindow(path, cache, func(entry *SessionEntry) {
		kept = append(kept, *entry)
	})
	if kept == nil {
		return nil
	}
	return kept
}

// walkCompactionWindow visits the entries the window keeps, in order, without
// materializing them. The message count a ContextSignature needs comes from
// here, so a signature of a large session never copies its path.
func walkCompactionWindow(path []*SessionEntry, cache *messageCache, visit func(*SessionEntry)) {
	compactionIdx := -1
	for i := range path {
		if path[i].Type == "compaction" {
			compactionIdx = i
		}
	}
	if compactionIdx < 0 {
		for _, entry := range path {
			visit(entry)
		}
		return
	}
	compaction := path[compactionIdx]
	visit(compaction)
	foundFirstKept := false
	for i := range compactionIdx {
		entry := path[i]
		if entry.ID == compaction.FirstKeptEntryID {
			foundFirstKept = true
		}
		if foundFirstKept && (entry.Type != "message" || projectedRole(entry, cache) != "system") {
			visit(entry)
		}
	}
	for _, entry := range path[compactionIdx+1:] {
		visit(entry)
	}
}

// materializePointers views a value path as pointers for the reference
// (BuildSessionContext / BuildContextEntries) callers.
func materializePointers(entries []SessionEntry) []*SessionEntry {
	pointers := make([]*SessionEntry, len(entries))
	for i := range entries {
		pointers[i] = &entries[i]
	}
	return pointers
}

// materializeEntries copies a pointer path into the entries a caller hands out.
func materializeEntries(pointers []*SessionEntry) []SessionEntry {
	if pointers == nil {
		return nil
	}
	entries := make([]SessionEntry, 0, len(pointers))
	for _, entry := range pointers {
		entries = append(entries, *entry)
	}
	return entries
}

// BuildSessionContext resolves the LLM context from the entry tree
// (port of buildSessionContext).
func BuildSessionContext(entries []SessionEntry, leafID *string, byID map[string]*SessionEntry) SessionContext {
	return buildSessionContext(entries, leafID, byID, nil)
}

// buildSessionContext is BuildSessionContext reading entries through the
// session's message cache (nil is the reference path). The cache is what keeps
// a resolution after an append from decoding the rest of the session.
func buildSessionContext(entries []SessionEntry, leafID *string, byID map[string]*SessionEntry, cache *messageCache) SessionContext {
	// One path walk: the settings scan and the compaction window both work on
	// the resolved path instead of walking the tree again.
	return buildSessionContextFromPointers(materializePointers(buildSessionPath(entries, leafID, byID)), cache, nil)
}

// buildSessionContextFromPointers is buildSessionContext for a path of
// pointers: it resolves settings and the window without copying the path, and
// copies only the entries the projection hands out.
func buildSessionContextFromPointers(path []*SessionEntry, cache *messageCache, payloads *payloadReader) SessionContext {
	thinkingLevel, model := getSessionContextSettingsFromPointers(path, payloads)
	contextEntries := compactionWindowFromPointers(path, cache)
	edits := contextEditsFromEntries(contextEntries)
	messages := make([]ai.Message, 0, len(contextEntries))
	for i := range contextEntries {
		// An older compaction can lie in the newest checkpoint's kept range.
		// It remains provenance, but only index zero contributes a summary.
		if contextEntries[i].Type == "compaction" && i > 0 {
			continue
		}
		projected := projectedMessages(&contextEntries[i], cache)
		if edit := edits[contextEntries[i].ID]; edit != nil {
			projected = applyContextEdit(projected, edit.Replacement)
		}
		messages = append(messages, projected...)
	}
	return SessionContext{Messages: messages, ThinkingLevel: thinkingLevel, Model: model, Entries: contextEntries}
}

// DefaultAgentDir is the agent config directory (upstream getDefaultAgentDir
// aliases getAgentDir, which honors PI_CODING_AGENT_DIR).
func DefaultAgentDir() string {
	return GetAgentDir()
}

// DefaultSessionsDir is ~/.pi/agent/sessions.
func DefaultSessionsDir() string {
	return filepath.Join(DefaultAgentDir(), "sessions")
}

// DefaultSessionDir computes (and creates) the encoded-cwd session directory
// (port of getDefaultSessionDir).
func DefaultSessionDir(cwd string, agentDir string) string {
	if agentDir == "" {
		agentDir = DefaultAgentDir()
	}
	resolvedCwd := ResolvePath(cwd, "", PathInputOptions{})
	resolvedAgentDir := ResolvePath(agentDir, "", PathInputOptions{})
	dir := filepath.Join(resolvedAgentDir, "sessions", sessionDirSafePath(resolvedCwd))
	_ = EnsurePrivateSessionDir(dir)
	return dir
}

// sessionDirSafePath encodes a resolved cwd as its session folder name: exactly
// one leading separator is dropped, then every separator and the drive colon
// becomes '-' (core/session-manager.ts getDefaultSessionDirPath). A UNC cwd
// therefore keeps its second leading backslash, as a dash.
func sessionDirSafePath(resolvedCwd string) string {
	if strings.HasPrefix(resolvedCwd, "/") {
		resolvedCwd = resolvedCwd[1:]
	} else if strings.HasPrefix(resolvedCwd, `\`) {
		resolvedCwd = resolvedCwd[1:]
	}
	safe := strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' {
			return '-'
		}
		return r
	}, "--"+resolvedCwd+"--")
	return safe
}

// IsDefaultSessionDirOfAnyProject reports whether dir is a per-cwd folder inside
// pier's own session store (~/.pi/agent/sessions/<encoded-cwd>), for this or any
// other project. A session opened by path from such a folder is not a custom
// --session-dir, unlike a directory the user chose (D785).
func IsDefaultSessionDirOfAnyProject(dir string) bool {
	if dir == "" {
		return false
	}
	root := NormalizePath(DefaultSessionsDir(), PathInputOptions{})
	if root == "" || root == "." {
		return false
	}
	return PathsEqual(filepath.Dir(NormalizePath(dir, PathInputOptions{})), root)
}

// LoadEntriesFromFile loads JSONL entries, appending a newline when the file
// ends mid-line (port of loadEntriesFromFile).
func LoadEntriesFromFile(filePath string) ([]FileEntry, error) {
	resolved := NormalizePath(filePath, PathInputOptions{})
	if _, err := os.Stat(resolved); err != nil {
		return nil, nil
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, err
	}
	var entries []FileEntry
	text := string(data)
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if entry, err := UnmarshalFileEntry(line); err == nil {
			entries = append(entries, *entry)
		}
	}
	// Header validation before repair.
	if len(entries) == 0 {
		return entries, nil
	}
	header := entries[0]
	if header.Header == nil || (header.Header.ID == "" && !sessionHeaderHasStringID(header.Header)) {
		return nil, nil
	}
	if !strings.HasSuffix(text, "\n") && text != "" {
		if err := sessionLineWriter(resolved, "\n"); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

// Discovery reads only the head of a session file. Upstream bounds the scan
// (session-manager.ts readSessionHeader: a 4 KiB buffer and a 1 MiB limit);
// reading whole files made every resume start pay for every candidate's full
// size, which is the cold-start cost of a large session directory.
const (
	sessionHeaderReadBufferSize = 4096
	maxSessionHeaderScanBytes   = 1024 * 1024
)

// FindMostRecentSession returns the newest session file, optionally filtered
// by cwd (port of findMostRecentSession). Candidates are ordered by mtime
// first (upstream stats and sorts before reading any header), so an older file
// is never opened once a newer one matches.
func FindMostRecentSession(sessionDir string, cwd string) *string {
	resolvedCwd := ""
	if cwd != "" {
		resolvedCwd = ResolvePath(cwd, "", PathInputOptions{})
	}
	directory, err := os.Open(sessionDir)
	if err != nil {
		return nil
	}
	entries, err := directory.ReadDir(-1)
	_ = directory.Close()
	if err != nil {
		return nil
	}
	type candidate struct {
		path    string
		modTime time.Time
	}
	var files []candidate
	for _, dirEntry := range entries {
		name := DecodeUTF8WithReplacement([]byte(dirEntry.Name()))
		if !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		full := filepath.Join(sessionDir, name)
		info, err := os.Stat(full)
		if err != nil {
			// Upstream wraps discovery in one try/catch: a candidate stat
			// failure makes recent-session discovery unavailable.
			return nil
		}
		files = append(files, candidate{path: full, modTime: info.ModTime()})
	}
	sort.SliceStable(files, func(i, j int) bool {
		if !files[i].modTime.Equal(files[j].modTime) {
			return files[i].modTime.After(files[j].modTime)
		}
		// Upstream sorts with a stable JS sort over readdirSync order, which
		// libuv returns by name, so equal times keep the name order.
		return filepath.Base(files[i].path) < filepath.Base(files[j].path)
	})
	for _, file := range files {
		header := readSessionHeader(file.path)
		if header == nil {
			continue
		}
		if resolvedCwd != "" && (header.Cwd == "" || !PathsEqual(ResolvePath(header.Cwd, "", PathInputOptions{}), resolvedCwd)) {
			continue
		}
		path := file.path
		return &path
	}
	return nil
}

// readSessionHeader returns the file's first parsable entry when it is a
// session header. Blank and malformed lines are skipped; the first parsable
// entry decides, so a non-session entry yields nil. Unreadable files and
// headers beyond maxSessionHeaderScanBytes also yield nil: upstream's
// readSessionHeader throws SessionHeaderScanLimitError there, but only its
// open() fallback distinguishes that case, and the port has no such caller.
func readSessionHeader(filePath string) *SessionHeader {
	file, err := os.Open(filePath)
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()
	buffer := make([]byte, sessionHeaderReadBufferSize)
	var line []byte
	scanned := 0
	for scanned < maxSessionHeaderScanBytes {
		length := min(len(buffer), maxSessionHeaderScanBytes-scanned)
		read, readErr := file.Read(buffer[:length])
		scanned += read
		if read > 0 {
			chunk := buffer[:read]
			for {
				newline := bytes.IndexByte(chunk, '\n')
				if newline < 0 {
					line = append(line, chunk...)
					break
				}
				line = append(line, chunk[:newline]...)
				if header, decided := parseSessionHeaderCandidate(line); decided {
					return header
				}
				line = line[:0]
				chunk = chunk[newline+1:]
			}
		}
		if readErr == io.EOF {
			header, decided := parseSessionHeaderCandidate(line)
			if decided {
				return header
			}
			return nil
		}
		if readErr != nil {
			return nil
		}
	}
	// The limit is reached. A final header ending exactly at the limit is still
	// allowed, so probe one byte for EOF (upstream does the same).
	probe := make([]byte, 1)
	read, err := file.Read(probe)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil
	}
	if read == 0 {
		header, decided := parseSessionHeaderCandidate(line)
		if decided {
			return header
		}
	}
	return nil
}

// parseSessionHeaderCandidate inspects one scanned line. decided is true when
// the line is a parsable entry, with a nil header for a non-session entry. A
// header qualifies when its `id` member is any JSON string, including "", as in
// loadEntriesFromFile (upstream checks `typeof id === "string"`).
func parseSessionHeaderCandidate(line []byte) (*SessionHeader, bool) {
	if len(bytes.TrimSpace(line)) == 0 {
		return nil, false
	}
	entry, err := UnmarshalFileEntry(string(line))
	if err != nil {
		return nil, false
	}
	if entry.Header != nil && sessionHeaderHasStringID(entry.Header) {
		return entry.Header, true
	}
	return nil, true
}

// AppendUsage records model-attributed usage that does not participate in LLM
// context (upstream appendUsage; kind is a category such as "cache_warm").
func (m *SessionManager) AppendUsage(kind, provider, model string, usage ai.Usage, note string) *SessionEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.nextEntry("usage")
	entry.Kind = kind
	entry.Provider = provider
	entry.Model = model
	copied := usage
	entry.Usage = &copied
	if note != "" {
		noteCopy := note
		entry.Note = &noteCopy
	}
	m.appendEntry(&entry)
	return &entry
}

// applyContextEdit applies a context_edit entry to a target's projected
// messages (upstream projectContextEntry): a null replacement omits them, a
// value replaces each message's content (assistant and tool-result messages
// wrap a string replacement as a text block).
func applyContextEdit(messages []ai.Message, replacement json.RawMessage) []ai.Message {
	if len(replacement) == 0 {
		return messages
	}
	trimmed := bytes.TrimSpace(replacement)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var holder struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(replacement, &holder); err != nil {
		return messages
	}
	content := bytes.TrimSpace(holder.Content)
	if len(content) == 0 {
		return messages
	}
	isString := content[0] == '"'
	out := make([]ai.Message, 0, len(messages))
	for _, message := range messages {
		switch typed := message.(type) {
		case *ai.UserMessage, *ai.AssistantMessage, *ai.ToolResultMessage:
		case *ai.CustomMessage:
			if typed.Role != RoleCustom {
				out = append(out, message)
				continue
			}
		default:
			out = append(out, message)
			continue
		}
		effective := content
		if isString {
			switch message.(type) {
			case *ai.AssistantMessage, *ai.ToolResultMessage:
				var text string
				if err := json.Unmarshal(content, &text); err == nil {
					if encoded, err := ai.MarshalJSON(ai.ContentList{ai.TextContent{Text: text}}); err == nil {
						effective = encoded
					}
				}
			}
		}
		out = append(out, withReplacedContent(message, effective))
	}
	return out
}

// withReplacedContent rebuilds a message with its content member replaced.
func withReplacedContent(message ai.Message, content json.RawMessage) ai.Message {
	encoded, err := ai.MarshalMessage(message)
	if err != nil {
		return message
	}
	keys, object, err := readJSONObjectOrdered(encoded)
	if err != nil {
		return message
	}
	if _, exists := object["content"]; !exists {
		keys = append(keys, "content")
	}
	object["content"] = content
	ordered := orderedObject{}
	for _, key := range keys {
		ordered.set(key, object[key])
	}
	rebuilt, err := ordered.marshal()
	if err != nil {
		return message
	}
	replaced, err := ai.UnmarshalMessage(rebuilt)
	if err != nil {
		return message
	}
	return replaced
}

// contextEditsFromEntries maps each edited target id to its context_edit entry
// in the active context window (upstream buildSessionProjection).
func contextEditsFromEntries(entries []SessionEntry) map[string]*SessionEntry {
	edits := map[string]*SessionEntry{}
	for i := range entries {
		if entries[i].Type == "context_edit" && entries[i].TargetID != "" {
			edits[entries[i].TargetID] = &entries[i]
		}
	}
	return edits
}
