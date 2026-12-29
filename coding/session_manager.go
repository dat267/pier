package coding

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/offloop"
)

// Port of the SessionManager class: append-only JSONL session trees.

// SessionManager manages conversation sessions as append-only trees stored
// in JSONL files. Each entry has an id and parentId forming a tree; the leaf
// pointer tracks the current position. Appending creates a child of the
// current leaf; branching moves the leaf to an earlier entry.
type SessionManager struct {
	mu sync.Mutex

	sessionID   string
	sessionFile string
	sessionDir  string
	cwd         string
	persist     bool
	// writeStarted tracks admission of the initial rewrite, not disk success.
	writeStarted bool
	// hasConversationCached memoizes hasConversation so persistEntry does not
	// re-decode every entry on each append before the first user or assistant
	// message exists. It is exact, not a hint: only a "message" entry can
	// start a conversation, so appendEntry recomputes it for those and leaves it
	// alone for every other type.
	hasConversationCached bool
	hasConversationKnown  bool
	writeState            *sessionWriteState
	// holdWrite is set for the duration of one held append (under mu), and
	// heldWrites are the synchronous file writes those appends left for
	// FlushHeldWrites; see AppendMessageHeld.
	holdWrite  bool
	heldWrites []heldSessionWrite

	// writeQueue, when wired, carries the file writes (offloop); nil keeps
	// them synchronous. See SessionManagerOptions.WriteQueue.
	writeQueue *offloop.Queue

	// writeErrorsMu protects persistence diagnostics, not manager/UI state.
	// Workers report results without acquiring mu or invoking callbacks.
	writeErrorsMu    sync.Mutex
	writeErrors      []SessionWriteError
	writeFailures    map[string]error
	writeErrorsReady chan struct{}

	fileEntries []FileEntry
	// sessionNameCache keeps the last getSessionName answer for the length of
	// fileEntries it covered. The footer reads it every frame, and walking a
	// large session with no session_info entry repeated the whole scan
	// (pi v1.11.0 8577533cf).
	sessionNameCache sessionNameCache

	// payloads reads lazily loaded entries' lines back from the session file
	// (nil for in-memory sessions and for fully decoded loads).
	payloads *payloadReader

	// cacheScan seeding: the loaded prefix is consumed by a background
	// goroutine (it parses every message's JSON, ~250ms on a 55MB session),
	// while appends queue until the seed installs. lazySeedPending marks the
	// one loadEntries call whose buildIndex must skip the consume; a later
	// buildIndex (fork, session switch) cancels the in-flight seed and consumes
	// synchronously instead. cacheSeedGen invalidates an in-flight seed when
	// the scan state is reset underneath it.
	lazySeedPending  bool
	cacheScanSeeding bool
	// seedFreedBytes is the session file size when the seeding scan should return
	// its freed pages afterwards (0 for a small or unreadable file).
	seedFreedBytes   int64
	cacheScanPending []*SessionEntry
	cacheSeedGen     int
	cacheSeedDone    chan struct{}
	byID             map[string]*SessionEntry
	labelsByID       map[string]string
	labelTimestamps  map[string]string
	leafID           *string

	// projection is the cached session projection for the branch above; see
	// session_projection.go.
	projection projectionCache
	// projectionBuilds counts uncached projections, for tests.
	projectionBuilds int
	// projected caches the compaction window and its token estimate for the same
	// version, so status reads stop re-walking the transcript (M139).
	projected projectedWindowCache
	// latestCompactionEntry caches the newest compaction for the same version.
	latestCompactionEntry latestCompactionCache
	// messages memoizes each entry's decoded messages and role, so a projection
	// after an append only decodes the appended entries; see
	// session_messagecache.go.
	messages *messageCache
	// cacheScan is the running cache-miss scan state, so the cache-miss notice
	// for an assistant message does not rescan the session; see cachestats.go.
	cacheScan cacheScanState

	// branchCache holds the current leaf's path twice: pointers for the
	// internal readers (Projection, ContextSignature), which never copy the
	// path, and values for callers that hand it out (GetBranch, the footer).
	// Both are keyed by the branch version and built independently.
	branchCacheVersion   projectionVersion
	branchCachePtrs      []*SessionEntry
	branchCacheValues    []SessionEntry
	branchCacheHasValues bool
	branchCacheValid     bool

	// sessionDirManaged records that sessionDir is pier's own session store
	// (chosen explicitly or the default), so new/derived sessions harden it.
	// A directory inherited from a file opened by path is the user's (M73).
	sessionDirManaged bool
}

// sessionNameCache memoizes GetSessionName over an unchanged entry prefix.
type sessionNameCache struct {
	valid  bool
	length int
	name   string
}

// SessionManagerOptions are the constructor inputs.
type SessionManagerOptions struct {
	// SessionDir is the directory for session files.
	SessionDir string
	// SessionDirDerived marks SessionDir as inherited from an opened session
	// file rather than chosen by the user: it is used for placement but not
	// hardened to 0700 (M73). Explicit directories and the default agent
	// session store stay private (D289).
	SessionDirDerived bool
	// Persist enables file persistence. Default true.
	Persist *bool
	// WriteQueue, when non-nil, moves session file writes off the calling
	// goroutine through the internal/offloop uniform mechanism: the line is
	// marshaled synchronously (the caller's lock stays authoritative) and the
	// file write runs on the queue's worker in submission order. Interactive
	// mode wires one because its callers include the UI loop, which must never
	// block; nil (the default) keeps writes synchronous for one-shot
	// consumers. A manager with a queue must have FlushWrites called before
	// process exit.
	WriteQueue *offloop.Queue
}

// NewSessionManager creates a session manager with a fresh session
// (SessionManager.create / inMemory).
func NewSessionManager(cwd string, options *SessionManagerOptions) *SessionManager {
	persist := true
	if options != nil && options.Persist != nil {
		persist = *options.Persist
	}
	sessionDir := ""
	if options != nil {
		sessionDir = options.SessionDir
	}
	m := &SessionManager{
		cwd:             ResolvePath(cwd, "", PathInputOptions{}),
		sessionDir:      NormalizePath(sessionDir, PathInputOptions{}),
		persist:         persist,
		byID:            map[string]*SessionEntry{},
		labelsByID:      map[string]string{},
		labelTimestamps: map[string]string{},
	}
	if options != nil {
		m.writeQueue = options.WriteQueue
	}
	// Without an explicit directory, persisted sessions live under the agent
	// dir's per-cwd sessions path (upstream create -> getDefaultSessionDir);
	// in-memory sessions (persist=false) keep no directory.
	if persist && m.sessionDir == "" {
		m.sessionDir = DefaultSessionDir(cwd, "")
	}
	var directoryErr error
	m.sessionDirManaged = m.sessionDir != "" && (options == nil || !options.SessionDirDerived)
	if persist && m.sessionDirManaged {
		directoryErr = EnsurePrivateSessionDir(m.sessionDir)
	}
	m.NewSession(nil)
	if directoryErr != nil {
		m.recordWriteResult(m.sessionFile, "mkdir", directoryErr)
	}
	return m
}

// NewSessionOptions are NewSession inputs.
type NewSessionOptions struct {
	ID string
	// IDSet distinguishes an explicitly empty ID from an omitted ID.
	IDSet         bool
	ParentSession *string
}

// NewSession starts a fresh session (v3 header).
func (m *SessionManager) NewSession(options *NewSessionOptions) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	// The entries being replaced are the only thing the payload reader serves.
	m.closePayloadsLocked()
	idSet := options != nil && (options.IDSet || options.ID != "")
	if idSet {
		if err := AssertValidSessionID(options.ID); err != nil {
			panic(err)
		}
	}
	if idSet {
		m.sessionID = options.ID
	} else {
		m.sessionID = UUIDv7()
	}
	timestamp := sessionTimestamp()
	header := SessionHeader{
		Version:   new(CurrentSessionVersion),
		ID:        m.sessionID,
		Timestamp: timestamp,
		Cwd:       m.cwd,
	}
	if options != nil {
		header.ParentSession = options.ParentSession
	}
	m.fileEntries = []FileEntry{{Header: &header}}
	m.sessionNameCache = sessionNameCache{}
	m.byID = map[string]*SessionEntry{}
	m.labelsByID = map[string]string{}
	m.labelTimestamps = map[string]string{}
	m.leafID = nil
	// These read caches own old entries too. Drop references at reset rather
	// than waiting for a later read to replace a stale cache.
	m.branchCachePtrs = nil
	m.branchCacheValues = nil
	m.branchCacheValid = false
	m.branchCacheHasValues = false
	m.projection = projectionCache{}
	m.projected = projectedWindowCache{}
	m.latestCompactionEntry = latestCompactionCache{}
	m.messages = m.messages.retained(nil)
	m.cacheScan.reset()
	m.cacheSeedGen++
	m.cacheScanSeeding = false
	m.cacheScanPending = nil
	m.writeStarted = false
	m.writeState = unwrittenWriteState()
	m.invalidateConversationMemo()

	if m.persist {
		fileTimestamp := sessionFileTimestamp(timestamp)
		m.sessionFile = filepath.Join(m.SessionDir(), fmt.Sprintf("%s_%s.jsonl", fileTimestamp, m.sessionID))
	}
	return m.sessionFile
}

// SessionTimestampLayout is the timestamp format every session entry and the
// tree label stamp use: upstream's new Date().toISOString(), UTC with exactly
// three fractional digits. Upstream also derives the session file name from
// the same string, so the extra digits time.RFC3339Nano emits would make the
// persisted JSONL and the file names differ from the reference (CR-071).
// Reading stays tolerant: RFC3339Nano parsing accepts both shapes.
const SessionTimestampLayout = "2006-01-02T15:04:05.000Z"

const sessionTimestampLayout = SessionTimestampLayout

// sessionTimestamp stamps a session header or entry like the reference.
func sessionTimestamp() string { return time.Now().UTC().Format(sessionTimestampLayout) }

// sessionFileTimestamp converts a session timestamp to the file-name form
// (upstream replaces every ":" and ".").
func sessionFileTimestamp(timestamp string) string {
	return strings.NewReplacer(":", "-", ".", "-").Replace(timestamp)
}

// sessionOpenSizeStatHook is the second stat OpenSession performs on an empty
// session file. Tests replace it to delete the file between the existence
// check and the size check.
var sessionOpenSizeStatHook = os.Stat

// OpenSession loads a session file (SessionManager.open).
func OpenSession(path string, sessionDir string, cwdOverride string) (*SessionManager, error) {
	resolvedPath := ResolvePath(path, "", PathInputOptions{})
	if info, err := os.Stat(resolvedPath); err == nil && info.Mode().IsRegular() {
		if err := os.Chmod(resolvedPath, 0o600); err != nil {
			return nil, err
		}
	}
	m := &SessionManager{
		persist:         true,
		writeState:      &sessionWriteState{initialized: true, claimed: true},
		byID:            map[string]*SessionEntry{},
		labelsByID:      map[string]string{},
		labelTimestamps: map[string]string{},
	}
	entries, _, fast, err := LoadEntriesFromFileBuffered(resolvedPath)
	if err != nil {
		return nil, err
	}
	if fast {
		// The buffered loader kept no bytes: entries carry the range of their
		// own line and the manager reads it back on demand (D488).
		m.payloads = newPayloadReader(resolvedPath)
		// The scan read the file to find its line boundaries; on a session of
		// hundreds of megabytes that transient buffer is the largest thing the
		// layout keeps alive, and returning it now keeps the resident size
		// near the index instead of near twice the file.
		if info, statErr := os.Stat(resolvedPath); statErr == nil && info.Size() > 64<<20 {
			runtime.GC()
			debug.FreeOSMemory()
		}
	}
	cwd := cwdOverride
	if cwd == "" {
		if len(entries) > 0 && entries[0].Header != nil {
			cwd = entries[0].Header.Cwd
		}
		if cwd == "" {
			if current, err := os.Getwd(); err == nil {
				cwd = CanonicalizePath(current)
			}
		}
	}
	m.cwd = ResolvePath(cwd, "", PathInputOptions{})
	if sessionDir != "" {
		m.sessionDir = NormalizePath(sessionDir, PathInputOptions{})
		m.sessionDirManaged = true
		if err := EnsurePrivateSessionDir(m.sessionDir); err != nil {
			return nil, err
		}
	} else {
		// No explicit directory. A file inside pier's own session store for some
		// other project is not a custom --session-dir: guess-the-folder made a
		// session resumed from another cwd look like one, so /new, /fork and
		// /clone wrote into the old project's folder and the resume hint printed
		// a --session-dir the user never chose (D785; pi v1.8.0 9063e9d1f). Such
		// a session resolves to the cwd's default. Any other directory is the
		// user's own: it keeps placement and its mode (D289/M73).
		if derived := filepath.Dir(resolvedPath); IsDefaultSessionDirOfAnyProject(derived) {
			m.sessionDir = DefaultSessionDir(m.cwd, "")
			m.sessionDirManaged = true
		} else {
			m.sessionDir = derived
		}
	}

	if PathExists(resolvedPath) {
		if len(entries) == 0 {
			info, err := sessionOpenSizeStatHook(resolvedPath)
			if err != nil {
				// Upstream's statSync throws when the file vanished between the
				// existence check and this size check.
				return nil, err
			}
			if info.Size() > 0 {
				return nil, fmt.Errorf("Session file is not a valid pi session: %s", resolvedPath)
			}
			m.NewSession(nil)
			m.sessionFile = resolvedPath
			// The file exists and is empty: claim it so the rewrite truncates and
			// writes the header instead of taking the exclusive-create path,
			// which fails on the file that is already there (M74). Upstream's
			// _setSessionFile does the same for the empty-file case.
			m.writeState = &sessionWriteState{initialized: true, claimed: true}
			m.rewriteFile()
			m.writeStarted = true
			return m, nil
		}
		m.sessionFile = resolvedPath
		m.lazySeedPending = true
		m.loadEntries(entries, nil)
		m.seedCacheScanInBackground()
		m.writeStarted = true
	} else {
		m.NewSession(nil)
		m.sessionFile = resolvedPath
	}
	return m, nil
}

// ContinueRecentSession continues the most recent session or creates one
// (SessionManager.continueRecent). Like upstream, a session that cannot be
// opened is an error: silently starting a new one would look like lost history.
func ContinueRecentSession(cwd string, sessionDir string) (*SessionManager, error) {
	dir := sessionDir
	if dir == "" {
		dir = DefaultSessionDir(cwd, "")
	}
	filterCwd := sessionDir != "" && !PathsEqual(dir, DefaultSessionDir(cwd, ""))
	filterValue := ""
	if filterCwd {
		filterValue = cwd
	}
	if mostRecent := FindMostRecentSession(dir, filterValue); mostRecent != nil {
		return OpenSession(*mostRecent, dir, cwd)
	}
	return NewSessionManager(cwd, &SessionManagerOptions{SessionDir: dir}), nil
}

// InMemorySession builds a non-persisting session, optionally from entries
// (SessionManager.inMemory).
func InMemorySession(cwd string, options *NewSessionOptions, entries []FileEntry) *SessionManager {
	m := NewSessionManager(cwd, &SessionManagerOptions{Persist: new(false)})
	if len(entries) > 0 {
		m.loadEntries(entries, options)
		return m
	}
	// Upstream's constructor falls back to newSession(newSessionOptions) when
	// there are no preloaded entries, so an explicit id still applies.
	if options != nil {
		m.NewSession(options)
	}
	return m
}

// loadEntries initializes from file entries (port of _loadEntries).
func (m *SessionManager) loadEntries(entries []FileEntry, options *NewSessionOptions) {
	var header *SessionHeader
	for _, entry := range entries {
		if entry.Header != nil {
			header = entry.Header
			break
		}
	}
	if header != nil {
		m.fileEntries = entries
		m.sessionNameCache = sessionNameCache{}
		m.sessionID = header.ID
		if migrateToCurrentVersion(m.fileEntries) {
			m.rewriteFile()
		}
		m.invalidateConversationMemo()
	} else {
		m.NewSession(options)
		m.fileEntries = append(m.fileEntries, entries...)
		m.sessionNameCache = sessionNameCache{}
		m.invalidateConversationMemo()
	}
	m.buildIndex()
}

// seedCacheScanInBackground consumes the lazily loaded entries' cache-scan
// facts off the UI goroutine: the scan parses every message's JSON, ~250ms on
// a 55MB session, and the load path must not pay it. Until the seed installs,
// cache statistics are empty and appends queue in order; the seed installs
// under the manager lock and drains the queue, so the combined state matches
// an eager consume exactly.
func (m *SessionManager) seedCacheScanInBackground() {
	m.cacheScanSeeding = true
	m.cacheSeedDone = make(chan struct{})
	done := m.cacheSeedDone
	m.seedFreedBytes = 0
	if m.payloads != nil {
		if info, err := os.Stat(m.payloads.path); err == nil && info.Size() > 4<<20 {
			m.seedFreedBytes = info.Size()
		}
	}
	gen := m.cacheSeedGen
	shells := make([]FileEntry, len(m.fileEntries))
	copy(shells, m.fileEntries)
	go func() {
		// A cancelled seed (a rebuild replaced its entry list) must still
		// release waiters; the channel belongs to this scan, not the field a
		// newer scan may have replaced.
		defer close(done)
		var state cacheScanState
		state.resolve = m.resolveForScan
		for i := range shells {
			if entry := shells[i].Entry; entry != nil {
				state.consume(entry)
			}
		}
		m.mu.Lock()
		if m.cacheSeedGen != gen {
			m.mu.Unlock()
			return
		}
		m.cacheScan.prev = state.prev
		m.cacheScan.candidates = state.candidates
		m.cacheScan.entryIndex = state.entryIndex
		m.cacheScanSeeding = false
		pending := m.cacheScanPending
		m.cacheScanPending = nil
		for _, entry := range pending {
			m.cacheScan.consume(entry)
		}
		m.mu.Unlock()
		// The scan is the last large allocation a load makes, and the runtime
		// keeps the freed pages resident; returning them here is what makes the
		// seeded session cost its index rather than its file (D491). Background
		// goroutine, one collection, not on the owner loop.
		if m.seedFreedBytes > 0 {
			runtime.GC()
			debug.FreeOSMemory()
		}
	}()
}

// waitForCacheSeed blocks until the background cache scan started by the load
// has finished, or the load was replaced by a newer one.
func (m *SessionManager) waitForCacheSeed() {
	m.mu.Lock()
	done := m.cacheSeedDone
	m.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (m *SessionManager) buildIndex() {
	lazy := m.lazySeedPending
	m.lazySeedPending = false
	if !lazy && m.cacheScanSeeding {
		// A rebuild while a seed is in flight (fork, session switch) replaces
		// the entry list the seed was walking: cancel it and consume this
		// list synchronously. Queued appends belong to the replaced list.
		m.cacheSeedGen++
		m.cacheScanSeeding = false
		m.cacheScanPending = nil
	}
	m.byID = map[string]*SessionEntry{}
	m.labelsByID = map[string]string{}
	m.labelTimestamps = map[string]string{}
	m.leafID = nil
	m.branchCachePtrs = nil
	m.branchCacheValues = nil
	m.branchCacheValid = false
	m.branchCacheHasValues = false
	m.projection = projectionCache{}
	m.projected = projectedWindowCache{}
	m.latestCompactionEntry = latestCompactionCache{}
	// Re-seed the cache-miss scan state over the loaded entries, in file order.
	m.cacheScan.reset()
	for i := range m.fileEntries {
		entry := m.fileEntries[i].Entry
		if entry == nil {
			continue
		}
		if !lazy {
			m.cacheScan.consume(entry)
		}
		m.byID[entry.ID] = entry
		leafID := entry.ID
		m.leafID = &leafID
		if entry.Type == "label" && entry.TargetID != "" {
			if entry.Label != nil && *entry.Label != "" {
				m.labelsByID[entry.TargetID] = *entry.Label
				m.labelTimestamps[entry.TargetID] = entry.Timestamp
			} else {
				delete(m.labelsByID, entry.TargetID)
				delete(m.labelTimestamps, entry.TargetID)
			}
		}
	}
	m.messages = m.messages.retained(m.byID)
	if m.payloads != nil {
		// Entries loaded from a file are index shells: the memo reads their
		// lines back from the file instead of expecting retained bytes (D488).
		m.messages.decode = m.resolveMessages
		m.messages.resolve = m.resolveForScan
	}
}

func (m *SessionManager) rewriteFile() {
	if !m.persist || m.sessionFile == "" {
		return
	}
	path, state := m.sessionFile, m.writeState
	if m.writeQueue == nil {
		m.syncWrite(heldSessionWrite{path: path, state: state, rewrite: true, entries: slices.Clip(m.fileEntries)})
		return
	}
	m.queueHeldWrites()
	// Snapshot under the manager lock; the worker serializes and writes in
	// FIFO order and touches only its captured write state and diagnostics.
	snapshot := append([]FileEntry(nil), m.fileEntries...)
	m.writeQueue.Go(func() {
		m.recordWriteResult(path, "rewrite", state.rewrite(path, snapshot))
	})
}

// GetWriteQueue returns the wired write queue, or nil for synchronous writes.
func (m *SessionManager) GetWriteQueue() *offloop.Queue { return m.writeQueue }

// SessionFileAppeared reports whether this manager was opened while its session
// file was absent and the file exists now. A replacement manager opened before
// the outgoing session settles can see this: the outgoing run's last append
// creates the path after the open. It must be reopened, or its first write
// takes the exclusive-claim path against a file that is already there
// (upstream agent-session-runtime.ts teardownCurrent finishes before
// createRuntime opens the file).
func (m *SessionManager) SessionFileAppeared() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessionFile == "" || m.writeState == nil || !m.writeState.absent.Load() {
		return false
	}
	return PathExists(m.sessionFile)
}

// SetWriteQueue wires (or replaces) the write queue; used by the interactive
// wiring for managers it opens ad hoc (session rename, model list).
func (m *SessionManager) SetWriteQueue(queue *offloop.Queue) { m.writeQueue = queue }

// IsPersisted reports file persistence.
func (m *SessionManager) IsPersisted() bool { return m.persist }

// GetCwd returns the session working directory.
func (m *SessionManager) GetCwd() string { return m.cwd }

// GetSessionDir returns the session directory.
func (m *SessionManager) GetSessionDir() string { return m.sessionDir }

// SessionDirManaged reports whether sessionDir is pier's own session store
// rather than a directory inherited from a session file opened by path.
// Sessions derived from this manager (new, clone, fork, import) keep the
// inherited directory's permissions; only managed stores are hardened (M73).
func (m *SessionManager) SessionDirManaged() bool { return m.sessionDirManaged }

// GetSessionID returns the session id.
func (m *SessionManager) GetSessionID() string { return m.sessionID }

// GetSessionFile returns the session file path ("" when unset).
func (m *SessionManager) GetSessionFile() string { return m.sessionFile }

// hasConversation reports whether the session contains a user or assistant
// message. Setup entries alone (model, thinking level, system prompt) stay in
// memory so opening and closing without chatting leaves no file, while starting
// at the user message keeps the prompt on disk if the first turn never
// completes (upstream _hasConversation, ff72faba2).
func (m *SessionManager) hasConversation() bool {
	if m.hasConversationKnown {
		return m.hasConversationCached
	}
	found := false
	for i := range m.fileEntries {
		if entry := m.fileEntries[i].Entry; entry != nil && entryStartsConversation(entry) {
			found = true
			break
		}
	}
	m.hasConversationCached, m.hasConversationKnown = found, true
	return found
}

// entryStartsConversation reports whether the entry is a user or assistant
// message, the condition that creates the session file (upstream
// session-manager.ts:1167 reads e.message.role from the parsed entry, so it
// never decodes).
func entryStartsConversation(entry *SessionEntry) bool {
	if entry.Type != "message" {
		return false
	}
	if entry.roleKnown {
		return entry.role == "user" || entry.role == "assistant"
	}
	var msg struct {
		Role string `json:"role"`
	}
	return json.Unmarshal(entry.Message, &msg) == nil && (msg.Role == "user" || msg.Role == "assistant")
}

// invalidateConversationMemo drops the memo after a bulk change to
// fileEntries.
func (m *SessionManager) invalidateConversationMemo() {
	m.hasConversationKnown = false
	m.hasConversationCached = false
}

// persistEntry writes the entry, honoring the flush-on-first-conversation
// contract: the file is only created once a user or assistant message exists
// (upstream _persist).
func (m *SessionManager) persistEntry(entry *SessionEntry) {
	if !m.persist || m.sessionFile == "" {
		return
	}
	if !m.writeStarted {
		if !m.hasConversation() {
			return
		}
		m.rewriteFile()
		m.writeStarted = true
		return
	}
	m.appendLine(entry)
}

func (m *SessionManager) appendLine(entry *SessionEntry) {
	line, marshalErr := MarshalFileEntry(FileEntry{Entry: entry})
	path, state := m.sessionFile, m.writeState
	// File-entry slots are append-only. This immutable prefix view costs O(1)
	// and lets a failed append recover all accepted entries on the next save.
	// New sessions/branches replace the slice and write state, so an old worker
	// cannot apply its completion to a replacement session.
	snapshot := slices.Clip(m.fileEntries)
	if m.writeQueue == nil {
		m.syncWrite(heldSessionWrite{path: path, state: state, line: line, marshalErr: marshalErr, entries: snapshot})
		return
	}
	m.queueHeldWrites()
	m.writeQueue.Go(func() { m.recordWriteResult(path, "append", state.append(path, line, marshalErr, snapshot)) })
}

// queueHeldWrites hands writes held before a write queue was wired to that
// queue, ahead of the write about to be queued, so the file keeps the entry
// order. The caller holds mu.
func (m *SessionManager) queueHeldWrites() {
	held := m.heldWrites
	m.heldWrites = nil
	for _, write := range held {
		m.writeQueue.Go(func() { m.runWrite(write) })
	}
}

// heldSessionWrite is one synchronous file write (no write queue wired),
// captured under mu so it can run after the caller's own lock is released.
type heldSessionWrite struct {
	path       string
	state      *sessionWriteState
	rewrite    bool
	line       string
	marshalErr error
	entries    []FileEntry
}

func (m *SessionManager) runWrite(write heldSessionWrite) {
	if write.rewrite {
		m.recordWriteResult(write.path, "rewrite", write.state.rewrite(write.path, write.entries))
		return
	}
	m.recordWriteResult(write.path, "append", write.state.append(write.path, write.line, write.marshalErr, write.entries))
}

// syncWrite performs a synchronous write, or leaves it for FlushHeldWrites
// when the append asked to hold it. Writes held earlier always go first, so
// the file keeps the order of the entries whoever writes next. The caller
// holds mu.
func (m *SessionManager) syncWrite(write heldSessionWrite) {
	if m.holdWrite {
		m.heldWrites = append(m.heldWrites, write)
		return
	}
	m.runHeldWrites()
	m.runWrite(write)
}

// runHeldWrites performs the held writes in order. The caller holds mu.
func (m *SessionManager) runHeldWrites() {
	held := m.heldWrites
	m.heldWrites = nil
	if m.writeQueue != nil {
		// A queue was wired since: its worker owns the write state now.
		for _, write := range held {
			m.writeQueue.Go(func() { m.runWrite(write) })
		}
		return
	}
	for _, write := range held {
		m.runWrite(write)
	}
}

// FlushHeldWrites performs the file writes that AppendMessageHeld and
// AppendCustomMessageEntryHeld left pending. It is cheap when there are none.
func (m *SessionManager) FlushHeldWrites() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runHeldWrites()
}

func (m *SessionManager) appendEntry(entry *SessionEntry) string {
	m.fileEntries = append(m.fileEntries, FileEntry{Entry: entry})
	m.byID[entry.ID] = entry
	leafID := entry.ID
	m.leafID = &leafID
	if m.cacheScanSeeding {
		m.cacheScanPending = append(m.cacheScanPending, entry)
	} else {
		m.cacheScan.consume(entry)
	}
	// keep the conversation memo exact without rescanning. An entry that
	// starts a conversation makes the answer true from here on; any other entry
	// leaves the previous answer correct, because the scan only ever looks for
	// a user or assistant message.
	if entryStartsConversation(entry) {
		m.hasConversationCached, m.hasConversationKnown = true, true
	}
	m.persistEntry(entry)
	return entry.ID
}

// nextEntry builds an entry child of the current leaf.
func (m *SessionManager) nextEntry(entryType string) SessionEntry {
	return SessionEntry{
		Type:      entryType,
		ID:        generateID(m.byID),
		ParentID:  m.leafID,
		Timestamp: sessionTimestamp(),
	}
}

// AppendMessage appends a message as a child of the current leaf.
func (m *SessionManager) AppendMessage(message ai.Message) string {
	return m.appendMessage(message, false)
}

// AppendMessageHeld appends like AppendMessage, but with no write queue wired
// it leaves the synchronous file write for FlushHeldWrites. A caller that
// appends under its own lock uses it to keep the entry order decided under
// that lock without holding the lock across disk I/O; it must call
// FlushHeldWrites once it has unlocked. Any other synchronous write performs
// the held ones first, so the file order never changes.
func (m *SessionManager) AppendMessageHeld(message ai.Message) string {
	return m.appendMessage(message, true)
}

func (m *SessionManager) appendMessage(message ai.Message, hold bool) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.holdWrite = hold
	defer func() { m.holdWrite = false }()
	encoded, err := ai.MarshalMessage(message)
	if err != nil {
		panic(err)
	}
	entry := m.nextEntry("message")
	entry.Message = encoded
	return m.appendEntry(&entry)
}

// AppendThinkingLevelChange appends a thinking level change.
func (m *SessionManager) AppendThinkingLevelChange(thinkingLevel string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.nextEntry("thinking_level_change")
	entry.ThinkingLevel = thinkingLevel
	return m.appendEntry(&entry)
}

// AppendModelChange appends a model change.
func (m *SessionManager) AppendModelChange(provider, modelID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.nextEntry("model_change")
	entry.Provider = provider
	entry.ModelID = modelID
	return m.appendEntry(&entry)
}

// AppendCompaction appends a compaction summary with the prompt/tool state
// captured at the boundary.
func (m *SessionManager) AppendCompaction(summary string, firstKeptEntryID string, tokensBefore int64, details json.RawMessage, fromHook bool, usage *ai.Usage) string {
	// Resolve the carried system message from a projection taken outside the
	// lock: projecting a large session costs hundreds of milliseconds, and
	// holding m.mu across it parks every other reader (the footer's per-frame
	// session reads) for that long. Upstream is single-threaded and pays the
	// same projection, which its parsed-object entries make cheap.
	systemMessage := m.CurrentSystemMessage()
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	timestamp := now.Format(sessionTimestampLayout)
	entry := m.nextEntry("compaction")
	entry.Timestamp = timestamp
	entry.Summary = summary
	// A compaction with no kept entry points at itself (upstream
	// `firstKeptEntryId: firstKeptEntryId ?? id`), so the window keeps the
	// summary instead of dropping everything before it.
	entry.FirstKeptEntryID = firstKeptEntryID
	if entry.FirstKeptEntryID == "" {
		entry.FirstKeptEntryID = entry.ID
	}
	entry.TokensBefore = tokensBefore
	entry.Details = details
	entry.Usage = usage
	// The reference writes fromHook whenever it has a value, including false
	// (session-manager.ts appendCompaction and branchWithSummary), so persist
	// the flag rather than only true.
	entry.FromHook = &fromHook
	if systemMessage != nil {
		// The recorded system message carries the compaction's own timestamp
		// (upstream stamps it with new Date(timestamp).getTime()).
		systemMessage.Timestamp = now.UnixMilli()
		// ai.MarshalMessage splices the leading role, which the bare
		// SystemMessage marshaling omits; the reference records the current
		// system message as a full message (role, content, sections, tools).
		encoded, err := ai.MarshalMessage(systemMessage)
		if err != nil {
			panic(err)
		}
		entry.SystemMessageJSON = encoded
	}
	return m.appendEntry(&entry)
}

// AppendCustomEntry appends an extension state entry (no LLM context).
func (m *SessionManager) AppendCustomEntry(customType string, data json.RawMessage) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.nextEntry("custom")
	entry.CustomType = customType
	entry.Data = data
	return m.appendEntry(&entry)
}

// AppendSessionInfo appends a display-name entry.
func (m *SessionManager) AppendSessionInfo(name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	sanitizedName := ai.JSTrim(newlinePattern.ReplaceAllString(name, " "))
	entry := m.nextEntry("session_info")
	entry.Name = &sanitizedName
	return m.appendEntry(&entry)
}

var newlinePattern = regexp.MustCompile(`[\r\n]+`)

// GetSessionName resolves the latest session_info name (empty clears).
func (m *SessionManager) GetSessionName() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Upstream's getSessionName reads fileEntries directly for the same reason,
	// in its own words: "the footer calls this on every frame, and getEntries()
	// copies the whole session". The program-status reporter calls this on every
	// status event while a run is active, so getEntriesLocked()'s copy of every
	// entry (440 B each, ~84 MB at 40k entries) under m.mu was stalling the UI
	// loop: 80 of 134 event-apply stall records caught it inside that copy, and
	// 20 more waited for the lock in CacheMissFor.
	entries := m.fileEntries
	from := 0
	name := ""
	if m.sessionNameCache.valid && m.sessionNameCache.length <= len(entries) {
		from = m.sessionNameCache.length
		name = m.sessionNameCache.name
	}
	for i := len(entries) - 1; i >= from; i-- {
		entry := entries[i].Entry
		if entry == nil || entry.Type != "session_info" {
			continue
		}
		// Upstream returns at the newest session_info entry even when its name
		// is missing (`entry.name?.trim() || undefined`).
		if entry.Name == nil {
			name = ""
		} else {
			name = ai.JSTrim(*entry.Name)
		}
		break
	}
	m.sessionNameCache = sessionNameCache{valid: true, length: len(entries), name: name}
	return name
}

// AppendCustomMessageEntry appends an LLM-context custom message entry.
func (m *SessionManager) AppendCustomMessageEntry(customType string, content json.RawMessage, display bool, details json.RawMessage) string {
	return m.appendCustomMessageEntry(customType, content, display, details, false)
}

// AppendCustomMessageEntryHeld is AppendCustomMessageEntry with the file
// write held for FlushHeldWrites; see AppendMessageHeld.
func (m *SessionManager) AppendCustomMessageEntryHeld(customType string, content json.RawMessage, display bool, details json.RawMessage) string {
	return m.appendCustomMessageEntry(customType, content, display, details, true)
}

func (m *SessionManager) appendCustomMessageEntry(customType string, content json.RawMessage, display bool, details json.RawMessage, hold bool) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.holdWrite = hold
	defer func() { m.holdWrite = false }()
	entry := m.nextEntry("custom_message")
	entry.CustomType = customType
	entry.Content = content
	entry.Display = &display
	entry.Details = details
	return m.appendEntry(&entry)
}

// GetLeafID returns the current leaf (nil before any entries).
func (m *SessionManager) GetLeafID() *string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.leafID
}

// GetEntry returns one entry by id. A lazily loaded entry is hydrated into a
// copy so its message bytes are available without touching the canonical shell
// the manager and the projection share.
func (m *SessionManager) GetEntry(id string) *SessionEntry {
	m.mu.Lock()
	entry := m.byID[id]
	payloads := m.payloads
	m.mu.Unlock()
	if entry == nil || !entry.lazy {
		return entry
	}
	if payloads == nil {
		return entry
	}
	copied, err := payloads.hydrateCopy(entry)
	if err != nil {
		return entry
	}
	return &copied
}

// GetLabel returns an entry's label.
func (m *SessionManager) GetLabel(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.labelsByID[id]
}

// AppendContextEdit appends a context_edit entry for targetID (upstream
// appendContextEdit): a null replacement omits the target from model context, a
// {"content": ...} replacement replaces only its content. Assistant and
// tool-result string replacements are stored wrapped as a text block.
func (m *SessionManager) AppendContextEdit(targetID string, replacement json.RawMessage) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	trimmed := bytes.TrimSpace(replacement)
	isNull := len(replacement) == 0 || bytes.Equal(trimmed, []byte("null"))
	if isNull {
		replacement = json.RawMessage("null")
	}
	var content json.RawMessage
	if !isNull {
		var holder map[string]json.RawMessage
		if err := json.Unmarshal(replacement, &holder); err != nil {
			return "", errors.New("Context edit replacement must be null or contain string/array content")
		}
		rawContent, ok := holder["content"]
		if !ok {
			return "", errors.New("Context edit replacement must be null or contain string/array content")
		}
		content = bytes.TrimSpace(rawContent)
		if len(content) == 0 || (content[0] != '"' && content[0] != '[') {
			return "", errors.New("Context edit replacement must be null or contain string/array content")
		}
	}
	target, ok := m.byID[targetID]
	if !ok {
		return "", fmt.Errorf("Entry %s not found", targetID)
	}
	if !slices.ContainsFunc(m.branchPointersLocked(""), func(entry *SessionEntry) bool { return entry.ID == targetID }) {
		return "", fmt.Errorf("Entry %s is not on the active branch", targetID)
	}
	role := ""
	editable := target.Type == "custom_message"
	if target.Type == "message" {
		// A lazily loaded shell keeps no message bytes, so the role comes from
		// the scanned shell (D488); without that, a resumed large session could
		// not edit any message.
		role = entryRole(target, m.payloads)
		editable = role == ai.RoleUser || role == ai.RoleAssistant || role == ai.RoleToolResult
	}
	if !editable {
		return "", fmt.Errorf("Entry %s does not contribute editable model content", targetID)
	}
	if !isNull && (role == ai.RoleAssistant || role == ai.RoleToolResult) && content[0] == '"' {
		var text string
		if err := json.Unmarshal(content, &text); err == nil {
			if encoded, err := ai.MarshalJSON(ai.ContentList{ai.TextContent{Text: text}}); err == nil {
				if normalized, err := ai.MarshalJSON(map[string]json.RawMessage{"content": encoded}); err == nil {
					replacement = normalized
				}
			}
		}
	}
	entry := m.nextEntry("context_edit")
	entry.TargetID = targetID
	entry.Replacement = replacement
	return m.appendEntry(&entry), nil
}

// AppendLabelChange sets or clears a label bookmark.
func (m *SessionManager) AppendLabelChange(targetID string, label *string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.byID[targetID]; !ok {
		return "", fmt.Errorf("Entry %s not found", targetID)
	}
	entry := m.nextEntry("label")
	entry.TargetID = targetID
	entry.Label = label
	id := m.appendEntry(&entry)
	if label != nil && *label != "" {
		m.labelsByID[targetID] = *label
		m.labelTimestamps[targetID] = entry.Timestamp
	} else {
		delete(m.labelsByID, targetID)
		delete(m.labelTimestamps, targetID)
	}
	return id, nil
}

// GetBranch walks from an entry (or the leaf) to the root. The result is
// shared and must be treated as read-only; the current leaf's path is cached
// and only rebuilt when the leaf or the entry set changes.
func (m *SessionManager) GetBranch(fromID string) []SessionEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.branchLocked(fromID)
}

// branchLocked is GetBranch for callers already holding m.mu. The current
// leaf's value path is cached as well, because callers hand it out.
func (m *SessionManager) branchLocked(fromID string) []SessionEntry {
	if fromID == "" {
		if m.branchCacheValid && m.branchCacheHasValues && m.branchCacheVersion == m.projectionVersionLocked() {
			return m.branchCacheValues
		}
		values := materializeEntries(m.branchPointersLocked(""))
		// Drop the spare capacity so a caller's append cannot write into the
		// shared cache's backing array.
		values = slices.Clip(values)
		m.branchCacheValues = values
		m.branchCacheHasValues = true
		return values
	}
	// The cache keeps index shells: hydrating here would retain every message
	// on a long branch for the life of the session. Callers that need an
	// entry's bytes read them one at a time (EntryMessage) or hydrate a private
	// copy (HydrateEntry).
	return materializeEntries(m.branchPointersLocked(fromID))
}

// branchPointersLocked walks from an entry (or the leaf) to the root and
// returns pointers into the manager's canonical entries. The leaf's path is
// cached by branch version; the result is shared read-only, and entries are
// immutable after they are appended, so a pointer stays valid for as long as
// the caller needs the path.
func (m *SessionManager) branchPointersLocked(fromID string) []*SessionEntry {
	startID := fromID
	if startID == "" {
		if m.leafID == nil {
			return nil
		}
		startID = *m.leafID
		if m.branchCacheValid && m.branchCacheVersion == m.projectionVersionLocked() {
			return m.branchCachePtrs
		}
	}
	var path []*SessionEntry
	seen := make(map[string]struct{})
	current := m.byID[startID]
	for current != nil {
		if _, exists := seen[current.ID]; exists {
			break
		}
		seen[current.ID] = struct{}{}
		path = append(path, current)
		if current.ParentID != nil {
			current = m.byID[*current.ParentID]
		} else {
			current = nil
		}
	}
	slices.Reverse(path)
	if fromID == "" {
		// Drop the spare capacity so a caller's append cannot write into the
		// shared cache's backing array.
		path = slices.Clip(path)
		m.branchCachePtrs = path
		m.branchCacheVersion = m.projectionVersionLocked()
		m.branchCacheValid = true
		m.branchCacheHasValues = false
	}
	return path
}

// SetMessageDecodeForTest replaces the entry-to-messages step of the session's
// message memo (test seam, like WaitForPendingLoads). Tests use it to make a
// scan's decode observable, e.g. to prove the scan is not running on the UI
// loop.
func (m *SessionManager) SetMessageDecodeForTest(decode func(*SessionEntry) []ai.Message) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.messages.mu.Lock()
	m.messages.decode = decode
	m.messages.mu.Unlock()
}

// BuildContextEntriesForLeaf builds the active compaction-aware entry list
// from the current leaf.
func (m *SessionManager) BuildContextEntriesForLeaf() []SessionEntry {
	m.mu.Lock()
	entries := compactionWindowFromPointers(m.branchPointersLocked(""), m.messages)
	payloads := m.payloads
	m.mu.Unlock()
	// This is the replay/display snapshot: hydrate it so a caller that decodes
	// an entry itself (the transcript renderer) sees its bytes. The projection
	// path stays lazy and decodes through the session's cache instead (D488).
	// Hydration runs outside the lock for the same reason as GetEntries (D501):
	// the window's lines come from the file, and a footer read must not wait.
	if payloads != nil {
		_ = payloads.hydrateEntriesSeq(entries)
	}
	return entries
}

// GetHeader returns the session header.
func (m *SessionManager) GetHeader() *SessionHeader {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, entry := range m.fileEntries {
		if entry.Header != nil {
			return entry.Header
		}
	}
	return nil
}

// hasEntries uses the ID index like upstream getEntryCount, without copying a
// history snapshot merely to test emptiness during agent-session construction.
func (m *SessionManager) hasEntries() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.byID) > 0
}

// GetCompactionCount counts persisted compactions across every branch, like
// renderInitialMessages's getEntries().filter(...) in the reference, without
// allocating a full history snapshot. No cached counter needs invalidation.
func (m *SessionManager) GetCompactionCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, fileEntry := range m.fileEntries {
		if entry := fileEntry.Entry; entry != nil && entry.Type == "compaction" {
			count++
		}
	}
	return count
}

// payloadsForRead returns the manager's payload reader for a caller that holds
// entries from GetBranch and must read a loaded message's bytes (D488). It is
// nil for an in-memory session.
func (m *SessionManager) payloadsForRead() *payloadReader {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.payloads
}

// lastCacheWarmingPromptTokensOnBranch is lastCacheWarmingPromptTokens over the
// current branch, with the session's payload reader so a loaded entry's usage is
// read from its line.
func (m *SessionManager) lastCacheWarmingPromptTokensOnBranch() int64 {
	branch := m.GetBranch("")
	m.mu.Lock()
	payloads := m.payloads
	m.mu.Unlock()
	return lastCacheWarmingPromptTokensWith(branch, payloads)
}

// EachEntry yields the session's entries in file order, hydrating one at a
// time. A caller that only streams the entries (an export) never holds the
// whole snapshot, which on a long session is the file's own payload (D488).
func (m *SessionManager) EachEntry(yield func(SessionEntry) error) error {
	m.mu.Lock()
	pointers := make([]*SessionEntry, 0, len(m.fileEntries))
	for _, fileEntry := range m.fileEntries {
		if fileEntry.Entry != nil {
			pointers = append(pointers, fileEntry.Entry)
		}
	}
	m.mu.Unlock()
	// Entries are immutable after they are appended, and hydration reads the
	// file under the manager lock, so no lock is held while yield runs.
	for _, entry := range pointers {
		if err := yield(m.HydrateEntry(*entry)); err != nil {
			return err
		}
	}
	return nil
}

// eachMessageEntryWithRole yields the message entries whose JSON role is role,
// in file order, hydrating only those. A caller that wants one role must not
// pay for every other entry's line: on an index-only load (D488) a full
// snapshot reads the whole session file back from disk.
func (m *SessionManager) eachMessageEntryWithRole(role string, yield func(SessionEntry) error) error {
	m.mu.Lock()
	pointers := make([]*SessionEntry, 0, 8)
	for _, fileEntry := range m.fileEntries {
		entry := fileEntry.Entry
		if entry == nil || entry.Type != "message" {
			continue
		}
		// The scanner records the role while loading, so the common case needs
		// no payload. An entry it could not read is hydrated to answer, which is
		// still one entry rather than the session.
		if entry.roleKnown && entry.role != role {
			continue
		}
		pointers = append(pointers, entry)
	}
	// The memo is captured with the entry list: a reset or fork replaces it,
	// and a retired memo only answers for the entries it was captured with.
	cache := m.messages
	m.mu.Unlock()
	for _, pointer := range pointers {
		entry := m.HydrateEntry(*pointer)
		if projectedRole(&entry, cache) != role {
			continue
		}
		if err := yield(entry); err != nil {
			return err
		}
	}
	return nil
}

// GetEntries returns all entries (excluding the header).
//
// The shells are copied under the lock and hydrated outside it: a lazy entry's
// line comes back from the session file, and on a long session that pass is
// seconds of disk reads. Holding m.mu across it stalled every per-frame reader
// (the footer's GetSessionName waited 1.4s on the 248MB session) for data the
// snapshot caller owns anyway (D501).
func (m *SessionManager) GetEntries() []SessionEntry {
	m.mu.Lock()
	out := m.copyEntriesLocked()
	payloads := m.payloads
	m.mu.Unlock()
	if payloads != nil {
		_ = payloads.hydrateEntriesSeq(out)
	}
	return out
}

// Branch starts a new branch from an earlier entry.
func (m *SessionManager) Branch(branchFromID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.byID[branchFromID]; !ok {
		return fmt.Errorf("Entry %s not found", branchFromID)
	}
	leafID := branchFromID
	m.leafID = &leafID
	return nil
}

// ResetLeaf clears the leaf pointer (next append creates a new root).
func (m *SessionManager) ResetLeaf() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.leafID = nil
}

// BranchWithSummary starts a branch with a summary of the abandoned path.
func (m *SessionManager) BranchWithSummary(branchFromID string, summary string, details json.RawMessage, fromHook bool, usage *ai.Usage) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if branchFromID != "" {
		if _, ok := m.byID[branchFromID]; !ok {
			return ""
		}
	}
	fromID := "root"
	if m.leafID != nil {
		fromID = *m.leafID
	}
	// Upstream takes `branchFromId: string | null` and assigns it straight to
	// `this.leafId` and the entry's `parentId`, so branching to the root stores
	// null; "" is this port's spelling of that null.
	var branchFrom *string
	if branchFromID != "" {
		branchFrom = &branchFromID
	}
	m.leafID = branchFrom
	entry := m.nextEntry("branch_summary")
	entry.ParentID = branchFrom
	entry.FromID = fromID
	entry.Summary = summary
	entry.Details = details
	entry.Usage = usage
	// The reference writes fromHook whenever it has a value, including false
	// (session-manager.ts appendCompaction and branchWithSummary), so persist
	// the flag rather than only true.
	entry.FromHook = &fromHook
	return m.appendEntry(&entry)
}

// CreateBranchedSession writes a new session file holding only the path to
// the given leaf (simplified port: label re-chaining included).
func (m *SessionManager) CreateBranchedSession(leafID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// branchLocked, not GetBranch: the manager lock is already held (the
	// re-entrant GetBranch deadlocked every persisted fork/clone).
	path := m.branchLocked(leafID)
	if len(path) == 0 {
		return "", fmt.Errorf("Entry %s not found", leafID)
	}

	newSessionID := UUIDv7()
	timestamp := sessionTimestamp()
	fileTimestamp := sessionFileTimestamp(timestamp)
	newSessionFile := filepath.Join(m.sessionDir, fmt.Sprintf("%s_%s.jsonl", fileTimestamp, newSessionID))

	header := SessionHeader{
		Version:   new(CurrentSessionVersion),
		ID:        newSessionID,
		Timestamp: timestamp,
		Cwd:       m.cwd,
	}
	if m.persist {
		previousSessionFile := m.sessionFile
		header.ParentSession = &previousSessionFile
	}

	// Re-chain the path (dropping label entries) with fresh parent ids.
	var newEntries []FileEntry
	replacementByLabelID := map[string]string{}
	var pendingLabelIDs []string
	pathParentID := ""
	for i := range path {
		// The new file is written from each retained entry, so a lazily loaded
		// entry must be read before it is re-chained.
		entry := m.hydrateEntryLocked(path[i])
		if entry.Type == "label" {
			pendingLabelIDs = append(pendingLabelIDs, entry.ID)
			continue
		}
		for _, labelID := range pendingLabelIDs {
			replacementByLabelID[labelID] = entry.ID
		}
		pendingLabelIDs = pendingLabelIDs[:0]
		if entry.Type == "compaction" && entry.FirstKeptEntryID != "" {
			if replacement, ok := replacementByLabelID[entry.FirstKeptEntryID]; ok && replacement != "" {
				entry.setFirstKeptEntryID(replacement)
			}
		}
		if pathParentID == "" {
			entry.setParentID(nil)
		} else {
			parent := pathParentID
			entry.setParentID(&parent)
		}
		pathParentID = entry.ID
		newEntries = append(newEntries, FileEntry{Entry: &entry})
	}

	// Recreate resolved labels for retained targets, including labels recorded
	// outside the selected path. Slots preserve Map insertion order: updating a
	// label keeps its position, while deleting and re-adding moves it to the end.
	retained := make(map[string]*SessionEntry, len(newEntries))
	for _, entry := range newEntries {
		retained[entry.Entry.ID] = entry.Entry
	}
	labelSlots := map[string]int{}
	var labels []*SessionEntry
	for _, fileEntry := range m.fileEntries {
		entry := fileEntry.Entry
		if entry == nil || entry.Type != "label" || retained[entry.TargetID] == nil {
			continue
		}
		slot, exists := labelSlots[entry.TargetID]
		if entry.Label == nil || *entry.Label == "" {
			if exists {
				labels[slot] = nil
				delete(labelSlots, entry.TargetID)
			}
		} else if exists {
			labels[slot] = entry
		} else {
			labelSlots[entry.TargetID] = len(labels)
			labels = append(labels, entry)
		}
	}
	for _, label := range labels {
		if label == nil {
			continue
		}
		parent := pathParentID
		entry := &SessionEntry{
			Type: "label",
			ID:   generateID(retained), ParentID: &parent, Timestamp: label.Timestamp,
			TargetID: label.TargetID, Label: label.Label,
		}
		retained[entry.ID] = entry
		pathParentID = entry.ID
		newEntries = append(newEntries, FileEntry{Entry: entry})
	}

	m.fileEntries = append([]FileEntry{{Header: &header}}, newEntries...)
	m.sessionNameCache = sessionNameCache{}
	m.closePayloadsLocked()
	// The branch replaced the entry list: drop the conversation memo the source
	// session answered, or hasConversation below reports the source's answer and
	// writes a file for a path that has no conversation (D616).
	m.invalidateConversationMemo()
	m.sessionID = newSessionID
	m.writeState = unwrittenWriteState()
	// In-memory sessions branch with no file, as upstream does.
	if m.persist {
		m.sessionFile = newSessionFile
	}
	m.buildIndex()

	// Use the same rule as persistEntry: write now if the branched path already
	// has a conversation, otherwise let persistEntry create the file later.
	if m.persist {
		if m.hasConversation() {
			m.rewriteFile()
			m.writeStarted = true
		} else {
			m.writeStarted = false
		}
		return newSessionFile, nil
	}
	return "", nil
}

// SessionInfo is the listing info for one session file.
type SessionInfo struct {
	Path              string
	ID                string
	Cwd               string
	Name              string
	ParentSessionPath string
	Created           time.Time
	Modified          time.Time
	MessageCount      int
	FirstMessage      string
	AllMessagesText   string
}

// ListSessions lists sessions for a cwd's directory, newest first
// (port of SessionManager.list).
func ListSessions(cwd string, sessionDir string) []SessionInfo {
	sessions, _ := ListSessionsWithProgress(context.Background(), cwd, sessionDir, nil)
	return sessions
}

// SessionListProgress reports a listing's progress: loaded of total files and
// the sessions found so far, sorted, or nil when this update carries none
// (upstream SessionListProgress).
type SessionListProgress func(loaded int, total int, partial []SessionInfo)

// sessionCwdMatches ports session-manager.ts sessionCwdMatches: an absent or
// empty header cwd never matches, even when resolvePath("") would yield the
// process working directory.
func sessionCwdMatches(cwd string, resolvedCwd string) bool {
	return cwd != "" && PathsEqual(ResolvePath(cwd, "", PathInputOptions{}), resolvedCwd)
}

// ListSessionsWithProgress lists a cwd's sessions, reporting progress as files
// are read and stopping when ctx is done (the picker's loader seam).
func ListSessionsWithProgress(ctx context.Context, cwd string, sessionDir string, onProgress SessionListProgress) ([]SessionInfo, error) {
	dir := sessionDir
	if dir == "" {
		dir = DefaultSessionDir(cwd, "")
	}
	filterCwd := sessionDir != "" && !PathsEqual(dir, DefaultSessionDir(cwd, ""))
	resolvedCwd := ResolvePath(cwd, "", PathInputOptions{})
	includeSession := func(info SessionInfo) bool {
		return !filterCwd || sessionCwdMatches(info.Cwd, resolvedCwd)
	}
	progress := onProgress
	if onProgress != nil {
		// Upstream wraps onProgress in includeSession so published partials
		// carry only sessions for the requested cwd, like the final list.
		progress = func(loaded, total int, partial []SessionInfo) {
			if partial != nil {
				filtered := make([]SessionInfo, 0, len(partial))
				for _, info := range partial {
					if includeSession(info) {
						filtered = append(filtered, info)
					}
				}
				partial = filtered
			}
			onProgress(loaded, total, partial)
		}
	}
	scanned, err := scanSessionDirWithProgress(ctx, dir, progress)
	if err != nil {
		return nil, err
	}
	var sessions []SessionInfo
	for _, info := range scanned {
		if !includeSession(info) {
			continue
		}
		sessions = append(sessions, info)
	}
	return sortSessionInfos(sessions), nil
}

// ListAllSessionsWithProgress lists every session under the sessions root (or
// one directory). Upstream listAll gathers every session file first, orders the
// candidates by file mtime and then by name, and reads them with one pool, so
// the rows published first are the most recent sessions.
func ListAllSessionsWithProgress(ctx context.Context, sessionDir string, onProgress SessionListProgress) ([]SessionInfo, error) {
	if sessionDir != "" {
		scanned, err := scanSessionDirWithProgress(ctx, sessionDir, onProgress)
		if err != nil {
			return nil, err
		}
		return sortSessionInfos(scanned), nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	paths, err := sessionFilePathsNewestFirst(DefaultSessionsDir())
	if err != nil {
		return nil, nil
	}
	sessions, err := buildSessionInfosWithProgress(ctx, paths, onProgress, true)
	if err != nil {
		return nil, err
	}
	return sortSessionInfos(sessions), nil
}

// sessionFilePathsNewestFirst lists every .jsonl file under sessionsDir, newest
// mtime first and then by name: upstream listAll collects the candidates from
// readdirSync (sorted by name), sorts them by stats.mtimeMs, and hands that
// order to the loader pool, so the rows published first are the newest
// sessions. An unreadable root or entry is skipped, as upstream's try/catch is.
func sessionFilePathsNewestFirst(sessionsDir string) ([]string, error) {
	directory, err := os.Open(sessionsDir)
	if err != nil {
		return nil, err
	}
	entries, err := directory.ReadDir(-1)
	_ = directory.Close()
	if err != nil {
		return nil, err
	}
	// Upstream walks readdirSync entries, which libuv returns sorted by name;
	// (*os.File).ReadDir returns directory order, so sort it here. Ties in the
	// mtime sort below then keep this order.
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	type candidate struct {
		path     string
		modified time.Time
		hasTime  bool
	}
	var candidates []candidate
	for _, entry := range entries {
		// Upstream keeps directories and symlinks.
		if !entry.IsDir() && entry.Type()&fs.ModeSymlink == 0 {
			continue
		}
		name := DecodeUTF8WithReplacement([]byte(entry.Name()))
		dirPath := filepath.Join(sessionsDir, name)
		files, err := os.ReadDir(dirPath)
		if err != nil {
			continue
		}
		for _, file := range files {
			fileName := DecodeUTF8WithReplacement([]byte(file.Name()))
			if !strings.HasSuffix(fileName, ".jsonl") {
				continue
			}
			path := filepath.Join(dirPath, fileName)
			info, err := os.Stat(path)
			if err != nil {
				candidates = append(candidates, candidate{path: path})
				continue
			}
			candidates = append(candidates, candidate{path: path, modified: info.ModTime(), hasTime: true})
		}
	}
	// Upstream orders by stats.mtimeMs, which truncates to milliseconds: files
	// written together tie and use the descending root-collation basename
	// tie-break; a failed stat compares as -Infinity and sorts last.
	sort.SliceStable(candidates, func(i, j int) bool {
		left, right := candidates[i], candidates[j]
		if left.hasTime && right.hasTime {
			leftMS, rightMS := left.modified.UnixMilli(), right.modified.UnixMilli()
			if leftMS != rightMS {
				return leftMS > rightMS
			}
		} else if left.hasTime != right.hasTime {
			return left.hasTime
		}
		return CompareRootCollation(filepath.Base(left.path), filepath.Base(right.path)) > 0
	})
	paths := make([]string, 0, len(candidates))
	for _, item := range candidates {
		paths = append(paths, item.path)
	}
	return paths, nil
}

// Listing concurrency and progress cadence, ported from upstream
// (MAX_CONCURRENT_SESSION_INFO_LOADS, CURRENT_SESSION_LIST_PUBLISH_INTERVAL).
const (
	maxConcurrentSessionInfoLoads     = 10
	currentSessionListPublishInterval = 10
	allSessionListPublishInterval     = 100
)

// scanSessionDirWithProgress builds listing info for every session file in dir,
// reading maxConcurrentSessionInfoLoads files at a time and reporting the rows
// found so far as each batch finishes. Upstream reads the directory
// newest-name-first and keeps that order in the result.
func scanSessionDirWithProgress(ctx context.Context, dir string, onProgress SessionListProgress) ([]SessionInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := DecodeUTF8WithReplacement([]byte(entry.Name()))
		if strings.HasSuffix(name, ".jsonl") {
			names = append(names, name)
		}
	}
	// The reference is `.sort((a, b) => b.localeCompare(a))`, i.e. descending
	// root collation, not byte order reversed: an accented name sorts next to
	// its base letter and a lowercase name after its uppercase partner (D736).
	sort.Slice(names, func(i, j int) bool { return CompareRootCollation(names[i], names[j]) > 0 })
	paths := make([]string, 0, len(names))
	for _, name := range names {
		paths = append(paths, filepath.Join(dir, name))
	}
	return buildSessionInfosWithProgress(ctx, paths, onProgress, false)
}

// buildSessionInfosWithProgress reads the listed files maxConcurrentSessionInfoLoads
// at a time, publishing the rows found so far when the first finishes, every
// currentSessionListPublishInterval files, and at the end (upstream
// buildSessionInfosWithConcurrency plus listSessionsFromDir's publish rule).
func buildSessionInfosWithProgress(ctx context.Context, paths []string, onProgress SessionListProgress, allCandidates bool) ([]SessionInfo, error) {
	total := len(paths)
	if total == 0 {
		return nil, nil
	}

	type listedFile struct {
		index int
		info  *SessionInfo
	}
	results := make([]*SessionInfo, total)
	work := make(chan int)
	finished := make(chan listedFile)
	workers := min(maxConcurrentSessionInfoLoads, total)
	var group sync.WaitGroup
	for range workers {
		group.Go(func() {
			for index := range work {
				if ctx.Err() != nil {
					finished <- listedFile{index: index}
					continue
				}
				finished <- listedFile{index: index, info: buildSessionInfoContext(ctx, paths[index])}
			}
		})
	}
	go func() {
		defer close(work)
		for index := range paths {
			select {
			case work <- index:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		group.Wait()
		close(finished)
	}()

	partial := make([]SessionInfo, 0, total)
	loaded := 0
	firstCandidateLoaded := false
	for item := range finished {
		results[item.index] = item.info
		loaded++
		if item.info != nil {
			partial = append(partial, *item.info)
		}
		if onProgress != nil {
			// pi v1.10.0 (23b38e60d) core/session-manager.ts calls progress on
			// every completed file, passing undefined partials between publish
			// points: every 10 files for a single directory and every 100 for
			// listAll, which additionally waits for candidate index 0 (the
			// newest file) before publishing the first partial rows.
			interval := currentSessionListPublishInterval
			if allCandidates {
				interval = allSessionListPublishInterval
			}
			publish := loaded == 1 || loaded%interval == 0 || loaded == total
			if allCandidates {
				if item.index == 0 {
					firstCandidateLoaded = true
				}
				publish = firstCandidateLoaded && (item.index == 0 || loaded%interval == 0 || loaded == total)
			}
			var published []SessionInfo
			if publish {
				published = make([]SessionInfo, len(partial))
				copy(published, partial)
				published = sortSessionInfos(published)
			}
			onProgress(loaded, total, published)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sessions := make([]SessionInfo, 0, len(partial))
	for _, info := range results {
		if info != nil {
			sessions = append(sessions, *info)
		}
	}
	return sessions, nil
}

// buildSessionInfoContext extracts listing metadata (port of
// buildSessionInfo). The file is streamed line by line like upstream's
// createReadStream + readline loop; reading it whole and splitting it doubled
// the memory of listing a large session directory. The scan stops when ctx is
// done: a listing of a 248 MB session must not outlive its cancel (upstream
// aborts the read stream through its AbortSignal).
func buildSessionInfoContext(ctx context.Context, filePath string) *SessionInfo {
	stats, err := os.Stat(filePath)
	if err != nil {
		return nil
	}
	file, err := os.Open(filePath)
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()
	reader := bufio.NewReaderSize(file, 64*1024)

	var header *SessionHeader
	messageCount := 0
	firstMessage := ""
	var allMessages []string
	name := ""
	var lastActivityTime int64

	// recordActivity applies upstream getMessageActivityTime: only a user or
	// assistant message that carries a content member counts, using its numeric
	// timestamp when present and the entry timestamp otherwise.
	recordActivity := func(role string, hasContent bool, messageTimestamp int64, hasMessageTimestamp bool, entryTimestamp int64) {
		if (role != "user" && role != "assistant") || !hasContent {
			return
		}
		timestamp := entryTimestamp
		if hasMessageTimestamp {
			timestamp = messageTimestamp
		}
		lastActivityTime = max(lastActivityTime, timestamp)
	}
	recordText := func(role string, text string) {
		if (role != "user" && role != "assistant") || text == "" {
			return
		}
		allMessages = append(allMessages, text)
		if firstMessage == "" && role == "user" {
			firstMessage = text
		}
	}
	// recordMessageLine records activity from the raw message object and text
	// from the decoded message (the shared path when the scanner declines).
	recordMessageLine := func(rawMessage []byte, entryTimestamp int64) {
		if activity, ok := scanMessageActivity(rawMessage); ok {
			recordActivity(activity.role, activity.hasContent, activity.timestamp, activity.hasTimestamp, entryTimestamp)
		}
		if message, err := ai.UnmarshalMessage(json.RawMessage(rawMessage)); err == nil {
			recordText(ai.RoleOf(message), extractTextContent(message))
		}
	}

	// process consumes one JSONL line. It reports true when the line is a
	// parsable entry that is not a session header: the file is then not a
	// session (upstream returns null from the same check).
	process := func(line []byte) bool {
		if header == nil {
			entry, err := UnmarshalFileEntry(string(line))
			if err != nil {
				return false
			}
			if entry.Header == nil {
				return true
			}
			header = entry.Header
			return false
		}
		// Message entries dominate a session's bytes; the escape-free scanner
		// the lazy loader uses avoids a full structural decode per line.
		// Anything it does not fully understand falls back to the decoder.
		if meta, ok := scanSessionLine(line); ok && meta.typ == "message" && meta.id != "" {
			messageCount++
			entryTimestamp := entryTimestampMillis(meta.timestamp)
			if listing := scanListingMessage(meta.message); listing.ok {
				recordActivity(listing.role, listing.hasContent, listing.timestamp, listing.hasTimestamp, entryTimestamp)
				recordText(listing.role, listing.text)
			} else {
				recordMessageLine(meta.message, entryTimestamp)
			}
			return false
		}
		entry, err := UnmarshalFileEntry(string(line))
		if err != nil || entry.Entry == nil {
			return false
		}
		e := entry.Entry
		if e.Type == "session_info" && e.Name != nil {
			name = ai.JSTrim(*e.Name)
		}
		if e.Type == "message" {
			messageCount++
			recordMessageLine(e.Message, entryTimestampMillis(e.Timestamp))
		}
		return false
	}

	for lines := 0; ; lines++ {
		if lines%256 == 0 && ctx.Err() != nil {
			return nil
		}
		line, readErr := reader.ReadBytes('\n')
		line = bytes.TrimRight(line, "\r\n")
		if len(bytes.TrimSpace(line)) != 0 && process(line) {
			return nil
		}
		if readErr != nil {
			break
		}
	}
	if header == nil {
		return nil
	}

	modified := stats.ModTime()
	if lastActivityTime > 0 {
		modified = time.UnixMilli(lastActivityTime)
	} else if header.Timestamp != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, header.Timestamp); err == nil {
			modified = parsed
		}
	}
	created := stats.ModTime()
	if header.Timestamp != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, header.Timestamp); err == nil {
			created = parsed
		}
	}

	cwd := header.Cwd
	first := cmp.Or(firstMessage, "(no messages)")
	return &SessionInfo{
		Path: filePath, ID: header.ID, Cwd: cwd, Name: name,
		ParentSessionPath: derefString(header.ParentSession),
		Created:           created, Modified: modified,
		MessageCount:    messageCount,
		FirstMessage:    first,
		AllMessagesText: strings.Join(allMessages, " "),
	}
}

// entryTimestampMillis parses an entry timestamp like the reference's
// Date.parse, returning 0 (ignored by the activity comparison) when it is not
// a valid RFC 3339 value.
func entryTimestampMillis(value string) int64 {
	if value == "" {
		return 0
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return 0
	}
	return parsed.UnixMilli()
}

// messageActivity is the raw-message shape upstream getMessageActivityTime
// reads: a string role, a present content member, and a numeric timestamp.
type messageActivity struct {
	role         string
	hasContent   bool
	timestamp    int64
	hasTimestamp bool
}

// scanMessageActivity reads the activity fields from a raw message object,
// which keeps the "content" presence and the timestamp type that the typed
// message cannot express.
func scanMessageActivity(rawMessage []byte) (messageActivity, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawMessage, &fields); err != nil || fields == nil {
		return messageActivity{}, false
	}
	var activity messageActivity
	if role, ok := fields["role"]; ok {
		_ = json.Unmarshal(role, &activity.role)
	}
	_, activity.hasContent = fields["content"]
	if timestamp, ok := fields["timestamp"]; ok && !bytes.Equal(bytes.TrimSpace(timestamp), []byte("null")) {
		var number float64
		if json.Unmarshal(timestamp, &number) == nil {
			activity.timestamp = int64(number)
			activity.hasTimestamp = true
		}
	}
	return activity, true
}

// extractTextContent joins text blocks with spaces (message-content only).
func extractTextContent(message ai.Message) string {
	switch m := message.(type) {
	case *ai.SystemMessage:
		return m.Content.Text
	case *ai.UserMessage:
		return contentTextJoined(m.Content)
	case *ai.AssistantMessage:
		var texts []string
		for _, block := range m.Content {
			switch tc := block.(type) {
			case ai.TextContent:
				texts = append(texts, tc.Text)
			case *ai.TextContent:
				if tc != nil {
					texts = append(texts, tc.Text)
				}
			}
		}
		return strings.Join(texts, " ")
	case *ai.ToolResultMessage:
		var texts []string
		for _, block := range m.Content {
			switch tc := block.(type) {
			case ai.TextContent:
				texts = append(texts, tc.Text)
			case *ai.TextContent:
				if tc != nil {
					texts = append(texts, tc.Text)
				}
			}
		}
		return strings.Join(texts, " ")
	}
	return ""
}

func contentTextJoined(content ai.StringOrBlocks) string {
	if content.Blocks == nil {
		return content.Text
	}
	var texts []string
	for _, block := range content.Blocks {
		switch tc := block.(type) {
		case ai.TextContent:
			texts = append(texts, tc.Text)
		case *ai.TextContent:
			if tc != nil {
				texts = append(texts, tc.Text)
			}
		}
	}
	return strings.Join(texts, " ")
}

// SessionDir returns the session directory (exported accessor).
func (m *SessionManager) SessionDir() string { return m.sessionDir }

// SessionTreeNode is a node of the session entry tree (upstream getTree()).
type SessionTreeNode struct {
	Entry          SessionEntry
	Children       []*SessionTreeNode
	Label          string
	HasLabel       bool
	LabelTimestamp string
}

// GetTree builds the session entry tree with resolved labels.
func (m *SessionManager) GetTree() []*SessionTreeNode {
	m.mu.Lock()
	entries := m.copyEntriesLocked()
	labels := make(map[string]string, len(m.labelsByID))
	maps.Copy(labels, m.labelsByID)
	labelTimestamps := make(map[string]string, len(m.labelTimestamps))
	maps.Copy(labelTimestamps, m.labelTimestamps)
	payloads := m.payloads
	m.mu.Unlock()
	// The tree's own builders decode each node's message, so the bytes are
	// needed; read them outside the lock so the footer keeps painting (D501).
	if payloads != nil {
		_ = payloads.hydrateEntriesSeq(entries)
	}

	nodeMap := map[string]*SessionTreeNode{}
	var roots []*SessionTreeNode
	for _, entry := range entries {
		node := &SessionTreeNode{Entry: entry}
		if label, ok := labels[entry.ID]; ok {
			node.Label = label
			node.HasLabel = true
			node.LabelTimestamp = labelTimestamps[entry.ID]
		}
		nodeMap[entry.ID] = node
	}

	for _, entry := range entries {
		node := nodeMap[entry.ID]
		if entry.ParentID == nil || *entry.ParentID == entry.ID {
			roots = append(roots, node)
			continue
		}
		if parent, ok := nodeMap[*entry.ParentID]; ok {
			parent.Children = append(parent.Children, node)
		} else {
			// Orphan: treat as root.
			roots = append(roots, node)
		}
	}

	// Sort children by timestamp (oldest first).
	stack := append([]*SessionTreeNode{}, roots...)
	for len(stack) > 0 {
		node := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		sort.SliceStable(node.Children, func(i int, j int) bool {
			left, leftErr := time.Parse(time.RFC3339Nano, node.Children[i].Entry.Timestamp)
			right, rightErr := time.Parse(time.RFC3339Nano, node.Children[j].Entry.Timestamp)
			// Upstream compares Date.getTime(), so offsets affect ordering and
			// sub-millisecond differences tie. Invalid dates compare as NaN,
			// which leaves their relative order unchanged in the stable sort.
			return leftErr == nil && rightErr == nil && left.UnixMilli() < right.UnixMilli()
		})
		stack = append(stack, node.Children...)
	}
	return roots
}

// copyEntriesLocked copies every entry shell into a caller-owned snapshot. The
// bytes of a lazily loaded entry are filled afterwards, outside the lock, by
// hydrateEntriesSeq.
func (m *SessionManager) copyEntriesLocked() []SessionEntry {
	var out []SessionEntry
	for _, entry := range m.fileEntries {
		if entry.Entry != nil {
			if out == nil {
				// GetEntries is a full snapshot: reserve its upper bound once,
				// but keep the header-only result nil as before.
				out = make([]SessionEntry, 0, len(m.fileEntries))
			}
			out = append(out, *entry.Entry)
		}
	}
	return out
}

// HydrateEntry returns a hydrated copy of one entry, reading a lazily loaded
// entry's line from the session file.
func (m *SessionManager) HydrateEntry(entry SessionEntry) SessionEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hydrateEntryLocked(entry)
}

// hydrateEntryLocked is HydrateEntry for callers already holding m.mu (the
// branch rewrite hydrates its path while it holds the lock).
func (m *SessionManager) hydrateEntryLocked(entry SessionEntry) SessionEntry {
	if !entry.lazy || m.payloads == nil {
		return entry
	}
	copied, err := m.payloads.hydrateCopy(&entry)
	if err != nil {
		return entry
	}
	return copied
}

// UsesDefaultSessionDir reports whether the session uses the default per-cwd
// directory.
func (m *SessionManager) UsesDefaultSessionDir() bool {
	return PathsEqual(m.sessionDir, DefaultSessionDir(m.cwd, ""))
}

// ListAllSessions lists sessions across every per-cwd directory (or one custom
// directory) sorted by modification time (port of SessionManager.listAll).
func ListAllSessions(sessionDir string) []SessionInfo {
	sessions, _ := ListAllSessionsWithProgress(context.Background(), sessionDir, nil)
	return sessions
}

// sortSessionInfos orders sessions like upstream sortSessionInfos: modified
// time descending only. Equal millisecond timestamps keep their input order:
// listSessionsFromDir's descending root-collation filenames or listAll's
// mtime-then-collation candidates.
func sortSessionInfos(sessions []SessionInfo) []SessionInfo {
	sort.SliceStable(sessions, func(i, j int) bool {
		return sessions[i].Modified.UnixMilli() > sessions[j].Modified.UnixMilli()
	})
	return sessions
}

// messageListing is the listing view of one message: the role, the message
// timestamp and the text the message contributes. Listing never reads tool
// arguments, thinking or tool-result bodies, so the scanner skips them instead
// of decoding them.
type messageListing struct {
	role         string
	timestamp    int64
	hasTimestamp bool
	hasContent   bool
	text         string
	ok           bool
}

// scanListingMessage extracts the listing view of a raw message object without
// materializing the blocks listing never reads. Text values are unescaped as
// they are read; everything else is skipped in place. Like scanSessionLine, the
// scanner only accepts shapes it fully understands — an unknown block type, a
// non-string field it needs, duplicate keys, trailing data — and reports
// ok=false so the caller full-decodes the message instead. The two paths can
// therefore differ only for sessions the full decoder rejects (D225).
func scanListingMessage(data []byte) messageListing {
	i := skipJSONSpace(data, 0)
	if i >= len(data) || data[i] != '{' {
		return messageListing{}
	}
	i++
	var (
		listing                  messageListing
		sawRole, sawTimestamp    bool
		sawContent               bool
		contentStart, contentEnd int
		deferredContent          bool
	)
	first := true
	for {
		i = skipJSONSpace(data, i)
		if i >= len(data) {
			return messageListing{}
		}
		if data[i] == '}' {
			i++
			break
		}
		if !first {
			if data[i] != ',' {
				return messageListing{}
			}
			i++
			i = skipJSONSpace(data, i)
			if i < len(data) && data[i] == '}' {
				return messageListing{}
			}
		}
		key, n, ok := scanPlainStringBytes(data[i:])
		if !ok {
			return messageListing{}
		}
		i += n
		i = skipJSONSpace(data, i)
		if i >= len(data) || data[i] != ':' {
			return messageListing{}
		}
		i++
		i = skipJSONSpace(data, i)
		switch string(key) {
		case "role":
			if sawRole {
				return messageListing{}
			}
			sawRole = true
			value, n, ok := scanPlainStringBytes(data[i:])
			if !ok {
				return messageListing{}
			}
			listing.role = string(value)
			i += n
		case "timestamp":
			if sawTimestamp {
				return messageListing{}
			}
			sawTimestamp = true
			number, hasNumber, n, ok := scanListingInteger(data[i:])
			if !ok {
				return messageListing{}
			}
			listing.timestamp = number
			listing.hasTimestamp = hasNumber
			i += n
		case "content":
			if sawContent {
				return messageListing{}
			}
			sawContent = true
			if sawRole && (listing.role == "user" || listing.role == "assistant") {
				text, n, ok := scanListingContent(data[i:], listing.role)
				if !ok {
					return messageListing{}
				}
				listing.text = text
				i += n
				break
			}
			// Both key orders exist in stored messages, so content that
			// arrives before the role is remembered by range and decoded once
			// role says whether it is needed.
			n, ok := skipJSONValue(data[i:])
			if !ok {
				return messageListing{}
			}
			contentStart, contentEnd = i, i+n
			deferredContent = true
			i += n
		default:
			n, ok := skipJSONValue(data[i:])
			if !ok {
				return messageListing{}
			}
			i += n
		}
		first = false
	}
	i = skipJSONSpace(data, i)
	if i != len(data) {
		return messageListing{}
	}
	if deferredContent && (listing.role == "user" || listing.role == "assistant") {
		text, n, ok := scanListingContent(data[contentStart:contentEnd], listing.role)
		if !ok || contentStart+n != contentEnd {
			return messageListing{}
		}
		listing.text = text
	}
	listing.ok = true
	listing.hasContent = sawContent
	return listing
}

// scanListingInteger consumes a message timestamp. null reads as absent, as
// the typed decoder leaves the zero value; any number it might still accept
// (exponents, fractions, out-of-range values) reports not-ok and falls back.
func scanListingInteger(data []byte) (number int64, hasNumber bool, consumed int, ok bool) {
	if bytes.HasPrefix(data, []byte("null")) {
		return 0, false, 4, true
	}
	n, ok := skipJSONValue(data)
	if !ok || n == 0 {
		return 0, false, 0, false
	}
	number, err := strconv.ParseInt(string(data[:n]), 10, 64)
	if err != nil {
		return 0, false, 0, false
	}
	return number, true, n, true
}

// scanListingString consumes one JSON string, unescaping it only when needed.
func scanListingString(data []byte) (string, int, bool) {
	if inner, n, ok := scanPlainStringBytes(data); ok {
		return string(inner), n, true
	}
	n, ok := skipJSONString(data)
	if !ok {
		return "", 0, false
	}
	var text string
	if err := json.Unmarshal(data[:n], &text); err != nil {
		return "", 0, false
	}
	return text, n, true
}

// scanListingContent consumes a user or assistant content value, returning the
// text extractTextContent would join.
func scanListingContent(data []byte, role string) (string, int, bool) {
	i := skipJSONSpace(data, 0)
	if i >= len(data) {
		return "", 0, false
	}
	switch data[i] {
	case 'n':
		if bytes.HasPrefix(data[i:], []byte("null")) {
			return "", i + 4, true
		}
		return "", 0, false
	case '"':
		if role != "user" {
			return "", 0, false
		}
		text, n, ok := scanListingString(data[i:])
		if !ok {
			return "", 0, false
		}
		return text, i + n, true
	case '[':
		i++
		var texts []string
		first := true
		for {
			i = skipJSONSpace(data, i)
			if i >= len(data) {
				return "", 0, false
			}
			if data[i] == ']' {
				i++
				break
			}
			if !first {
				if data[i] != ',' {
					return "", 0, false
				}
				i++
				i = skipJSONSpace(data, i)
				if i < len(data) && data[i] == ']' {
					return "", 0, false
				}
			}
			text, isText, n, ok := scanListingBlock(data[i:])
			if !ok {
				return "", 0, false
			}
			if isText {
				texts = append(texts, text)
			}
			i += n
			first = false
		}
		return strings.Join(texts, " "), i, true
	}
	return "", 0, false
}

// scanListingBlock consumes one content block, returning its text when it is a
// text block. Thinking, image and tool-call blocks are skipped; any other type
// is not understood.
func scanListingBlock(data []byte) (string, bool, int, bool) {
	i := skipJSONSpace(data, 0)
	if i >= len(data) || data[i] != '{' {
		return "", false, 0, false
	}
	i++
	var blockType, blockText string
	var sawType, sawText bool
	first := true
	for {
		i = skipJSONSpace(data, i)
		if i >= len(data) {
			return "", false, 0, false
		}
		if data[i] == '}' {
			i++
			break
		}
		if !first {
			if data[i] != ',' {
				return "", false, 0, false
			}
			i++
			i = skipJSONSpace(data, i)
			if i < len(data) && data[i] == '}' {
				return "", false, 0, false
			}
		}
		key, n, ok := scanPlainStringBytes(data[i:])
		if !ok {
			return "", false, 0, false
		}
		i += n
		i = skipJSONSpace(data, i)
		if i >= len(data) || data[i] != ':' {
			return "", false, 0, false
		}
		i++
		i = skipJSONSpace(data, i)
		switch string(key) {
		case "type":
			if sawType {
				return "", false, 0, false
			}
			sawType = true
			value, n, ok := scanPlainStringBytes(data[i:])
			if !ok {
				return "", false, 0, false
			}
			blockType = string(value)
			i += n
		case "text":
			if sawText {
				return "", false, 0, false
			}
			sawText = true
			value, n, ok := scanListingString(data[i:])
			if !ok {
				return "", false, 0, false
			}
			blockText = value
			i += n
		default:
			n, ok := skipJSONValue(data[i:])
			if !ok {
				return "", false, 0, false
			}
			i += n
		}
		first = false
	}
	switch blockType {
	case "text":
		return blockText, true, i, true
	case "thinking", "image", "toolCall":
		return "", false, i, true
	}
	return "", false, 0, false
}

// sessionDirForReplacement returns the directory a session derived from m
// belongs in, for OpenSession. A managed store keeps its directory (and its
// private mode); a directory inherited from a file opened by path yields "",
// so OpenSession derives it again for placement without hardening the user's
// directory (M73).
func sessionDirForReplacement(m *SessionManager) string {
	if m.SessionDirManaged() {
		return m.GetSessionDir()
	}
	return ""
}
