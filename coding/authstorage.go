package coding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dat267/pier/ai"
)

// Port of core/auth-storage.ts: credential storage backed by auth.json.
// Provider auth orchestration belongs to the model runtime.
//
// Upstream's AuthStorageBackend is generic over the lock result and uses
// proper-lockfile (a lock *directory* with staleness detection and an
// onCompromised callback). The Go backend uses an explicit result/next pair and
// a lock directory with the same staleness window; "compromised" is detected by
// observing that the held lock directory disappeared or changed identity.

// LockResult is the outcome of a locked read-modify-write. Next is written back
// when non-nil (upstream's `next` field).
type LockResult struct {
	Result any
	Next   *string
}

// AuthStorageBackend is the storage primitive AuthStorage builds on.
type AuthStorageBackend interface {
	// WithLock runs fn while holding the lock, synchronously.
	WithLock(fn func(current *string) (LockResult, error)) (any, error)
	// WithLockAsync runs fn while holding the lock; ctx cancels waiting.
	WithLockAsync(ctx context.Context, fn func(current *string) (LockResult, error)) (any, error)
}

// authFileWriteMode is the mode auth.json is written with. Upstream's comment
// says it "applies only on creation so administrator-managed modes and ACLs
// remain intact", which is true of its `writeFileSync`: truncating in place
// keeps the existing inode's mode. Pier publishes by renaming a temp file into
// place (D454), so the mode always applies and a mode an administrator set on
// auth.json is reset on the next save. That is deliberate: D293 keeps every
// credentials file at 0600 on each rewrite rather than preserving a
// destination's mode.
const authFileWriteMode = 0o600

var (
	authLockPlatform = runtime.GOOS
	authLockMkdir    = os.Mkdir
)

// authStorageData is the auth.json content: provider id to credential.
type authStorageData map[string]ai.Credential

// FileAuthStorageBackend locks and rewrites an auth.json file.
type FileAuthStorageBackend struct {
	authPath string
}

// NewFileAuthStorageBackend builds a file-backed auth storage backend.
func NewFileAuthStorageBackend(authPath string) *FileAuthStorageBackend {
	return &FileAuthStorageBackend{authPath: NormalizePath(authPath, PathInputOptions{})}
}

func (b *FileAuthStorageBackend) ensureParentDir() error {
	return ensurePrivateDirectory(filepath.Dir(b.authPath))
}

func (b *FileAuthStorageBackend) ensureFileExists() error {
	if PathExists(b.authPath) {
		return nil
	}
	return writeFileMode(b.authPath, "{}", authFileWriteMode)
}

// authLockDir is the directory proper-lockfile creates next to the target. The
// target is resolved first, so symlinked aliases of auth.json share one lock
// (pi v1.5.2 b4afdddf core/auth-storage.ts locks the resolved file, #11655).
func authLockDir(path string) string { return authLockTarget(path) + ".lock" }

// authLockTarget resolves symlinks so every alias of a file maps to one lock
// path. A file that does not exist yet (pier creates it inside the lock) is
// resolved through its directory, which covers a symlinked agent directory.
func authLockTarget(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return path
}

// acquireAuthLockSync retries for a short window, mirroring
// acquireLockSyncWithRetry (10 attempts, 20ms apart).
func (b *FileAuthStorageBackend) acquireAuthLockSync() (*authFileLock, error) {
	const maxAttempts = 10
	const delayMs = 20
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		release, err := acquireAuthLockDir(b.authPath)
		if err == nil {
			return release, nil
		}
		lastErr = err
		if authLockRetryKind(err) == "" || attempt == maxAttempts {
			return nil, err
		}
		time.Sleep(delayMs * time.Millisecond)
	}
	return nil, lastErr
}

var errAuthLocked = errors.New("auth storage is locked")

func authLockRetryKind(err error) string {
	if errors.Is(err, errAuthLocked) {
		return "locked"
	}
	if authLockPlatform == "windows" && errors.Is(err, syscall.EPERM) {
		return "eperm"
	}
	return ""
}

// acquireAuthLockDir creates the lock directory, treating a stale directory as
// free.
func acquireAuthLockDir(path string) (*authFileLock, error) {
	return acquireAuthLockDirWithStale(path, authLockStaleMs)
}

func acquireAuthLockDirWithStale(path string, staleMs int) (*authFileLock, error) {
	lockPath := authLockDir(path)
	info, err := os.Stat(lockPath)
	if err == nil {
		if time.Since(info.ModTime()) > time.Duration(staleMs)*time.Millisecond {
			// Stale: the holder died. Remove and retry.
			if removeErr := os.Remove(lockPath); removeErr != nil {
				return nil, removeErr
			}
		} else {
			return nil, fmt.Errorf("%w: %s", errAuthLocked, lockPath)
		}
	}
	if err := authLockMkdir(lockPath, 0o700); err != nil {
		if os.IsExist(err) {
			return nil, fmt.Errorf("%w: %s", errAuthLocked, lockPath)
		}
		return nil, err
	}
	owned, err := os.Stat(lockPath)
	if err != nil {
		return nil, err
	}
	lock := &authFileLock{path: lockPath, owned: owned, staleMs: staleMs, stop: make(chan struct{}), done: make(chan struct{})}
	go lock.refresh()
	return lock, nil
}

// A lock belongs to its directory identity, not just its path: after stale
// recovery the old holder must not refresh, write through, or remove a new
// holder's lease. Join the refresher before release so it cannot touch a
// successor after the directory has been removed.
type authFileLock struct {
	path        string
	owned       os.FileInfo
	staleMs     int
	stop, done  chan struct{}
	once        sync.Once
	mu          sync.Mutex
	compromised error
}

func (l *authFileLock) checkLocked() error {
	if l.compromised == nil {
		current, err := os.Stat(l.path)
		if err != nil || !os.SameFile(l.owned, current) {
			l.compromised = fmt.Errorf("Auth storage lock was compromised: %s", l.path)
		}
	}
	return l.compromised
}

func (l *authFileLock) check() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.checkLocked()
}

// authLockRefreshInterval is how often a held lock touches its mtime. D550: a third of
// the stale window, where proper-lockfile defaults to a half, so a live holder whose
// refresh is delayed has 20s of margin instead of 15s before a contender may steal it.
func authLockRefreshInterval(staleMs int) time.Duration {
	return time.Duration(staleMs/3) * time.Millisecond
}

func (l *authFileLock) refresh() {
	defer close(l.done)
	ticker := time.NewTicker(authLockRefreshInterval(l.staleMs))
	defer ticker.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-ticker.C:
			l.mu.Lock()
			if l.checkLocked() == nil {
				now := time.Now()
				if err := os.Chtimes(l.path, now, now); err != nil {
					l.compromised = fmt.Errorf("Auth storage lock was compromised: %w", err)
				}
			}
			failed := l.compromised != nil
			l.mu.Unlock()
			if failed {
				return
			}
		}
	}
}

func (l *authFileLock) release() {
	l.once.Do(func() {
		close(l.stop)
		<-l.done
		if l.check() == nil {
			_ = os.Remove(l.path)
		}
	})
}

const (
	authLockStaleMs      = 30_000
	authLockEpermRetries = 5
)

// WithLock runs fn under the file lock.
func (b *FileAuthStorageBackend) WithLock(fn func(current *string) (LockResult, error)) (any, error) {
	if err := b.ensureParentDir(); err != nil {
		return nil, err
	}

	release, err := b.acquireAuthLockSync()
	if err != nil {
		return nil, err
	}
	defer release.release()
	if err := release.check(); err != nil {
		return nil, err
	}

	// The file is created inside the lock: creating it before locking lets a
	// concurrent writer's content be truncated by the empty placeholder.
	if err := b.ensureFileExists(); err != nil {
		return nil, err
	}

	var current *string
	if PathExists(b.authPath) {
		raw, err := os.ReadFile(b.authPath)
		if err != nil {
			return nil, err
		}
		text := string(raw)
		current = &text
	}
	result, err := fn(current)
	if err != nil {
		return nil, err
	}
	if err := release.check(); err != nil {
		return nil, err
	}
	if result.Next != nil {
		if err := writeFileMode(b.authPath, *result.Next, authFileWriteMode); err != nil {
			return nil, err
		}
	}
	if err := release.check(); err != nil {
		return nil, err
	}
	return result.Result, nil
}

// WithLockAsync runs fn under the file lock with upstream's stale window and
// exponential backoff; ctx aborts waiting.
func (b *FileAuthStorageBackend) WithLockAsync(ctx context.Context, fn func(current *string) (LockResult, error)) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := b.ensureParentDir(); err != nil {
		return nil, err
	}

	release, err := b.acquireAuthLockAsync(ctx)
	if err != nil {
		return nil, err
	}
	defer release.release()
	if err := release.check(); err != nil {
		return nil, err
	}

	if err := b.ensureFileExists(); err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var current *string
	if PathExists(b.authPath) {
		raw, err := os.ReadFile(b.authPath)
		if err != nil {
			return nil, err
		}
		text := string(raw)
		current = &text
	}
	result, err := fn(current)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := release.check(); err != nil {
		return nil, err
	}
	if result.Next != nil {
		if err := writeFileMode(b.authPath, *result.Next, authFileWriteMode); err != nil {
			return nil, err
		}
	}
	if err := release.check(); err != nil {
		return nil, err
	}
	return result.Result, nil
}

// acquireAuthLockAsync waits for the lock until the stale deadline, backing off
// exponentially with jitter.
func (b *FileAuthStorageBackend) acquireAuthLockAsync(ctx context.Context) (*authFileLock, error) {
	const maxDelayMs = 2_000
	deadline := time.Now().Add(authLockStaleMs * time.Millisecond)
	retry := 0
	epermRetries := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		release, err := acquireAuthLockDir(b.authPath)
		if err == nil {
			return release, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		remaining := time.Until(deadline)
		retryKind := authLockRetryKind(err)
		if retryKind == "" || remaining <= 0 {
			return nil, err
		}
		if retryKind == "eperm" && epermRetries >= authLockEpermRetries {
			return nil, err
		}
		if retryKind == "eperm" {
			epermRetries++
		}
		baseDelayMs := min(math.Pow(2, float64(retry))*10, float64(maxDelayMs)/2)
		retry++
		delayMs := min(baseDelayMs*(1+rand.Float64()), float64(remaining.Milliseconds()))
		if delayMs < 1 {
			delayMs = 1
		}
		timer := time.NewTimer(time.Duration(delayMs) * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// writeFileMode replaces the file with the creation mode masked by the process
// umask, matching Node's mode option on creation. The write is published by a
// rename, so a failed save leaves the previous credentials in place (D454):
// a refresh token cannot be derived again.
func writeFileMode(path, content string, mode os.FileMode) error {
	return replaceFileAtomically(path, []byte(content), mode)
}

// ReadOnlyAuthStorage reads auth.json and refuses mutations.
type ReadOnlyAuthStorage struct {
	authPath string
	mu       sync.Mutex
	data     *authStorageData
}

// NewReadOnlyAuthStorage builds a read-only auth.json reader.
func NewReadOnlyAuthStorage(authPath string) *ReadOnlyAuthStorage {
	return &ReadOnlyAuthStorage{authPath: NormalizePath(authPath, PathInputOptions{})}
}

func (s *ReadOnlyAuthStorage) load() (authStorageData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data != nil {
		return *s.data, nil
	}

	raw, err := os.ReadFile(s.authPath)
	if err != nil {
		if os.IsNotExist(err) {
			empty := authStorageData{}
			s.data = &empty
			return empty, nil
		}
		return nil, fmt.Errorf("Failed to read auth.json: %v", err)
	}

	// The reference reads this file with JSON.parse (auth-storage.ts:213), so a
	// number outside float64 range becomes Infinity and only the provider whose
	// own fields fail validation is rejected. encoding/json would reject the
	// whole document and discard every stored credential (D843).
	object, ok := ai.ParseJavaScriptRecord([]byte(StripBom(string(raw))))
	if !ok {
		// Distinguish malformed JSON from valid JSON that is not an object, so
		// the error messages keep matching the reference.
		var probe any
		if err := json.Unmarshal([]byte(StripBom(string(raw))), &probe); err != nil {
			return nil, fmt.Errorf("Failed to read auth.json: %v", err)
		}
		return nil, errors.New("Invalid auth.json: expected an object")
	}

	data := authStorageData{}
	for providerID, rawCredential := range object {
		credential, ok := rawCredential.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("Invalid auth.json credential for provider \"%s\"", providerID)
		}
		valid := false
		if credential["type"] == "api_key" {
			key, hasKey := credential["key"]
			validKey := !hasKey || isString(key)
			validEnv := true
			if envValue, hasEnv := credential["env"]; hasEnv {
				envObject, isObject := envValue.(map[string]any)
				validEnv = isObject
				if validEnv {
					for _, entry := range envObject {
						if !isString(entry) {
							validEnv = false
							break
						}
					}
				}
			}
			valid = validKey && validEnv
		} else if credential["type"] == "oauth" {
			_, accessOK := credential["access"].(string)
			_, refreshOK := credential["refresh"].(string)
			expires, expiresOK := credential["expires"].(float64)
			valid = accessOK && refreshOK && expiresOK && isFinite(expires)
		}
		if !valid {
			return nil, fmt.Errorf("Invalid auth.json credential for provider \"%s\"", providerID)
		}
		// A non-finite number can only survive validation in a field
		// ai.Credential does not read (every field it does read is finite-checked
		// above), so dropping it before the round-trip loses nothing the struct
		// keeps and lets encoding/json encode the rest (D843).
		encoded, err := json.Marshal(stripNonFiniteNumbers(credential))
		if err != nil {
			return nil, err
		}
		var aiCredential ai.Credential
		if err := json.Unmarshal(encoded, &aiCredential); err != nil {
			return nil, fmt.Errorf("Invalid auth.json credential for provider \"%s\"", providerID)
		}
		data[providerID] = aiCredential
	}
	s.data = &data
	return data, nil
}

// stripNonFiniteNumbers returns a copy of value with every ±Infinity or NaN
// number removed, recursing through objects and arrays. JSON.parse admits those
// numbers, but encoding/json refuses to marshal them.
func stripNonFiniteNumbers(value any) any {
	switch typed := value.(type) {
	case float64:
		if !isFinite(typed) {
			return nil
		}
		return typed
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, member := range typed {
			if number, ok := member.(float64); ok && !isFinite(number) {
				continue
			}
			out[key] = stripNonFiniteNumbers(member)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, member := range typed {
			out[index] = stripNonFiniteNumbers(member)
		}
		return out
	default:
		return value
	}
}

func isFinite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

// Read returns the credential, resolving a configured API key value.
func (s *ReadOnlyAuthStorage) Read(ctx context.Context, providerID string) (*ai.Credential, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := s.load()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	credential, ok := data[providerID]
	if !ok {
		return nil, nil
	}
	if credential.Type != ai.CredentialAPIKey || credential.APIKey == nil || credential.APIKey.Key == "" ||
		IsCommandConfigValue(credential.APIKey.Key) {
		return cloneCredential(&credential), nil
	}
	resolved, ok := ResolveConfigValue(credential.APIKey.Key, map[string]string(credential.APIKey.Env))
	if !ok {
		return withoutResolvedKey(&credential), nil
	}
	updated := cloneCredential(&credential)
	updated.APIKey.Key = resolved
	return updated, nil
}

// List returns credential metadata.
func (s *ReadOnlyAuthStorage) List(ctx context.Context) ([]ai.CredentialInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := s.load()
	if err != nil {
		return nil, err
	}
	out := make([]ai.CredentialInfo, 0, len(data))
	for providerID, credential := range data {
		out = append(out, ai.CredentialInfo{ProviderID: providerID, Type: credential.Type})
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// Modify always fails: the storage is read-only.
func (s *ReadOnlyAuthStorage) Modify(ctx context.Context, providerID string, fn func(*ai.Credential) (*ai.Credential, error)) (*ai.Credential, error) {
	return nil, errors.New("Read-only credential storage cannot modify auth.json")
}

// Delete always fails: the storage is read-only.
func (s *ReadOnlyAuthStorage) Delete(ctx context.Context, providerID string) error {
	return errors.New("Read-only credential storage cannot modify auth.json")
}

// InMemoryAuthStorageBackend keeps the auth.json text in memory and serializes
// async writers.
type InMemoryAuthStorageBackend struct {
	mu         sync.Mutex
	value      *string
	asyncChain chan struct{}
}

// NewInMemoryAuthStorageBackend builds an in-memory backend.
func NewInMemoryAuthStorageBackend() *InMemoryAuthStorageBackend {
	ready := make(chan struct{})
	close(ready)
	return &InMemoryAuthStorageBackend{asyncChain: ready}
}

func (b *InMemoryAuthStorageBackend) WithLock(fn func(current *string) (LockResult, error)) (any, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	result, err := fn(b.value)
	if err != nil {
		return nil, err
	}
	if result.Next != nil {
		b.value = result.Next
	}
	return result.Result, nil
}

// WithLockAsync serializes writers behind the previous operation.
func (b *InMemoryAuthStorageBackend) WithLockAsync(ctx context.Context, fn func(current *string) (LockResult, error)) (any, error) {
	b.mu.Lock()
	previous := b.asyncChain
	b.mu.Unlock()

	done := make(chan struct{})
	b.mu.Lock()
	b.asyncChain = done
	b.mu.Unlock()

	type outcome struct {
		value any
		err   error
	}
	finished := make(chan outcome, 1)
	go func() {
		defer close(done)
		select {
		case <-previous:
		case <-ctx.Done():
			finished <- outcome{err: ctx.Err()}
			return
		}
		if err := ctx.Err(); err != nil {
			finished <- outcome{err: err}
			return
		}
		b.mu.Lock()
		result, err := fn(b.value)
		if err == nil {
			err = ctx.Err()
		}
		if err == nil && result.Next != nil {
			b.value = result.Next
		}
		b.mu.Unlock()
		finished <- outcome{value: result.Result, err: err}
	}()

	select {
	case result := <-finished:
		return result.value, result.err
	case <-ctx.Done():
		// Stop waiting while the operation settles in the background.
		go func() { <-finished }()
		return nil, ctx.Err()
	}
}

// AuthStorage is credential storage backed by a JSON file (upstream
// AuthStorage).
type AuthStorage struct {
	storage     AuthStorageBackend
	authPath    string
	mu          sync.Mutex
	readData    authStorageData
	readOrder   []string
	revision    *string
	reloadState *authFileReload
}

// authFileReload is an in-flight reload shared by concurrent readers.
type authFileReload struct {
	cancel  context.CancelFunc
	done    chan struct{}
	result  authStorageData
	err     error
	readers int
}

var (
	sharedAuthStorageMu   sync.Mutex
	sharedAuthStoragePath string
	sharedAuthStorageData *authStorageData
	sharedAuthStorageRev  *string
)

// NewAuthStorage opens the auth.json at authPath (or the default under the
// agent dir).
func NewAuthStorage(authPath string) *AuthStorage {
	if authPath == "" {
		authPath = filepath.Join(GetAgentDir(), "auth.json")
	}
	normalized := NormalizePath(authPath, PathInputOptions{})
	return newAuthStorageFromBackend(NewFileAuthStorageBackend(normalized), &normalized)
}

// AuthStorageFromBackend builds storage over an explicit backend (no file
// revision tracking).
func AuthStorageFromBackend(storage AuthStorageBackend) *AuthStorage {
	return newAuthStorageFromBackend(storage, nil)
}

// AuthStorageInMemory builds storage over an in-memory backend seeded with
// data.
func AuthStorageInMemory(data authStorageData) *AuthStorage {
	storage := NewInMemoryAuthStorageBackend()
	encoded, _ := marshalAuthStorageData(data, nil)
	text := string(encoded)
	_, _ = storage.WithLock(func(current *string) (LockResult, error) {
		return LockResult{Next: &text}, nil
	})
	return AuthStorageFromBackend(storage)
}

func newAuthStorageFromBackend(storage AuthStorageBackend, authPath *string) *AuthStorage {
	instance := &AuthStorage{storage: storage, readData: authStorageData{}}
	if authPath == nil {
		instance.Reload()
		return instance
	}
	instance.authPath = *authPath

	// Upstream shares one read-state snapshot across stores for the same path.
	sharedAuthStorageMu.Lock()
	if sharedAuthStoragePath == *authPath && sharedAuthStorageData != nil {
		instance.readData = *sharedAuthStorageData
		instance.revision = sharedAuthStorageRev
		sharedAuthStorageMu.Unlock()
		if revision, ok := GetFileRevision(*authPath); ok && instance.revision != nil && revision == *instance.revision {
			// The snapshot is current; skip the reload.
			return instance
		}
		instance.Reload()
		return instance
	}
	if sharedAuthStoragePath == "" {
		sharedAuthStoragePath = *authPath
		sharedAuthStorageData = &instance.readData
		sharedAuthStorageRev = instance.revision
	}
	sharedAuthStorageMu.Unlock()
	instance.Reload()
	return instance
}

// parseAuthStorageData parses auth.json content into credentials plus the
// top-level key order (upstream preserves insertion order through parse and
// stringify).
func parseAuthStorageData(content *string) (authStorageData, []string, error) {
	data := authStorageData{}
	if content == nil || *content == "" {
		return data, nil, nil
	}
	raw := []byte(StripBom(*content))
	// JSON.parse rejects the complete document, including a missing closing
	// delimiter or trailing garbage. Do not turn corruption into an empty
	// credential store that a later mutation would overwrite.
	if !json.Valid(raw) {
		var value any
		return nil, nil, json.Unmarshal(raw, &value)
	}
	// The key order comes from the raw JSON, because Go maps have none.
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return data, nil, nil
	}
	var order []string
	for decoder.More() {
		nameToken, err := decoder.Token()
		if err != nil {
			return authStorageData{}, nil, nil
		}
		name, ok := nameToken.(string)
		if !ok {
			return authStorageData{}, nil, nil
		}
		var credentialRaw json.RawMessage
		if err := decoder.Decode(&credentialRaw); err != nil {
			return authStorageData{}, nil, nil
		}
		var credential ai.Credential
		if err := json.Unmarshal(credentialRaw, &credential); err != nil {
			// Keep readable siblings in the typed view. Mutations preserve this
			// unsupported entry from the raw document rather than rewriting it.
			continue
		}
		if credential.Type == "" {
			continue
		}
		data[name] = credential
		order = append(order, name)
	}
	return data, order, nil
}

// marshalAuthStorageMutation changes only the requested provider in the parsed
// document, like upstream's object spread/delete. Re-encoding every typed
// credential would discard unknown members or entire unsupported entries.
func marshalAuthStorageMutation(content *string, providerID string, next *ai.Credential) ([]byte, error) {
	var keys []string
	values := map[string]json.RawMessage{}
	if content != nil && *content != "" {
		rawContent := []byte(StripBom(*content))
		if order, raw, err := readJSONObjectOrdered(rawContent); err == nil {
			keys, values = order, raw
		} else if trimmed := bytes.TrimSpace(rawContent); len(trimmed) > 0 && trimmed[0] == '[' {
			// JavaScript object spread copies array elements to enumerable index
			// properties. Preserve them when auth.json has a valid array root.
			var entries []json.RawMessage
			if err := json.Unmarshal(trimmed, &entries); err == nil {
				for index, entry := range entries {
					key := strconv.Itoa(index)
					keys = append(keys, key)
					values[key] = entry
				}
			}
		}
		// The caller already validated JSON. Other non-object roots retain
		// their existing handling.
	}
	if next == nil {
		delete(values, providerID)
	} else {
		encoded, err := ai.MarshalJSON(next)
		if err != nil {
			return nil, err
		}
		if _, exists := values[providerID]; !exists {
			keys = append(keys, providerID)
		}
		values[providerID] = encoded
	}
	return ai.MarshalIndentJSON(marshalOrderedObject(keys, values))
}

// marshalAuthStorageData renders auth.json like JSON.stringify(data, null, 2):
// two-space indentation, the observed key order first, then any new keys
// sorted.
func marshalAuthStorageData(data authStorageData, order []string) ([]byte, error) {
	keys := observedKeyOrder(data, order)

	var builder strings.Builder
	builder.WriteString("{")
	for index, key := range keys {
		if index > 0 {
			builder.WriteString(",")
		}
		builder.WriteString("\n  ")
		name, err := ai.MarshalJSON(key)
		if err != nil {
			return nil, err
		}
		builder.Write(name)
		builder.WriteString(": ")
		credential := data[key]
		encoded, err := ai.MarshalJSON(&credential)
		if err != nil {
			return nil, err
		}
		var indented bytes.Buffer
		if err := json.Indent(&indented, encoded, "  ", "  "); err != nil {
			return nil, err
		}
		builder.Write(indented.Bytes())
	}
	if len(keys) > 0 {
		builder.WriteString("\n")
	}
	builder.WriteString("}")
	return []byte(builder.String()), nil
}

func (s *AuthStorage) updateReadState(data authStorageData, order []string, revision *string) {
	s.mu.Lock()
	s.readData = data
	s.readOrder = order
	s.revision = revision
	s.mu.Unlock()

	// Stores created for the same path share one snapshot (upstream's
	// sharedAuthFileReadState), so a later store can skip its initial reload.
	if s.authPath == "" {
		return
	}
	sharedAuthStorageMu.Lock()
	if sharedAuthStoragePath == "" {
		sharedAuthStoragePath = s.authPath
	}
	if sharedAuthStoragePath == s.authPath {
		sharedAuthStorageData = &data
		sharedAuthStorageRev = revision
	}
	sharedAuthStorageMu.Unlock()
}

// Reload refreshes credentials from storage; failures keep the last valid
// in-memory snapshot.
func (s *AuthStorage) Reload() {
	var content *string
	var revision *string
	_, err := s.storage.WithLock(func(current *string) (LockResult, error) {
		content = current
		if s.authPath != "" {
			if value, ok := GetFileRevision(s.authPath); ok {
				revision = &value
			}
		}
		return LockResult{}, nil
	})
	if err != nil {
		return
	}
	data, order, err := parseAuthStorageData(content)
	if err != nil {
		return
	}
	s.updateReadState(data, order, revision)
}

// Read returns the credential for a provider, resolving configured key values.
func (s *AuthStorage) Read(ctx context.Context, providerID string) (*ai.Credential, error) {
	data, err := s.readLatestData(ctx)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	credential, ok := data[providerID]
	if !ok {
		return nil, nil
	}
	if credential.Type != ai.CredentialAPIKey || credential.APIKey == nil || credential.APIKey.Key == "" {
		return cloneCredential(&credential), nil
	}
	resolved, ok := ResolveConfigValue(credential.APIKey.Key, map[string]string(credential.APIKey.Env))
	if !ok {
		return withoutResolvedKey(&credential), nil
	}
	updated := cloneCredential(&credential)
	updated.APIKey.Key = resolved
	return updated, nil
}

// List returns credential metadata without resolving configured key values.
func (s *AuthStorage) List(ctx context.Context) ([]ai.CredentialInfo, error) {
	data, err := s.readLatestData(ctx)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]ai.CredentialInfo, 0, len(data))
	for providerID, credential := range data {
		out = append(out, ai.CredentialInfo{ProviderID: providerID, Type: credential.Type})
	}
	return out, nil
}

// Modify runs a read-modify-write under the storage lock.
func (s *AuthStorage) Modify(ctx context.Context, providerID string, fn func(*ai.Credential) (*ai.Credential, error)) (*ai.Credential, error) {
	s.mu.Lock()
	latestData := s.readData
	latestOrder := s.readOrder
	s.mu.Unlock()
	var revision *string
	var written *ai.Credential

	result, err := s.storage.WithLockAsync(ctx, func(content *string) (LockResult, error) {
		currentData, currentOrder, err := parseAuthStorageData(content)
		if err != nil {
			return LockResult{}, err
		}
		next, err := fn(credentialPointer(currentData[providerID]))
		if err != nil {
			return LockResult{}, err
		}
		if next == nil {
			latestData = currentData
			latestOrder = currentOrder
			if s.authPath != "" {
				if value, ok := GetFileRevision(s.authPath); ok {
					revision = &value
				}
			}
			return LockResult{Result: credentialPointer(currentData[providerID])}, nil
		}
		merged := authStorageData{}
		maps.Copy(merged, currentData)
		merged[providerID] = *next
		written = next
		latestData = merged
		latestOrder = appendProviderOrder(currentOrder, providerID)
		encoded, err := marshalAuthStorageMutation(content, providerID, next)
		if err != nil {
			return LockResult{}, err
		}
		text := string(encoded)
		return LockResult{Result: next, Next: &text}, nil
	})
	if err != nil {
		return nil, err
	}
	s.updateReadState(latestData, latestOrder, revision)
	// Command results are cached for the process. Saving a `!command` key, even
	// the same one, runs it again, so signing in to a secrets manager and saving
	// the key again recovers from a failure (auth-storage.ts, pi v1.7.0).
	if written != nil && written.Type == ai.CredentialAPIKey && written.APIKey != nil && written.APIKey.Key != "" {
		clearConfigValueCacheEntry(written.APIKey.Key)
	}
	credential, _ := result.(*ai.Credential)
	return credential, nil
}

// appendProviderOrder appends a provider id to the observed order when new.
func appendProviderOrder(order []string, providerID string) []string {
	if slices.Contains(order, providerID) {
		return order
	}
	return append(append([]string{}, order...), providerID)
}

// Delete removes a provider's credential.
func (s *AuthStorage) Delete(ctx context.Context, providerID string) error {
	s.mu.Lock()
	latestData := s.readData
	latestOrder := s.readOrder
	s.mu.Unlock()

	_, err := s.storage.WithLockAsync(ctx, func(content *string) (LockResult, error) {
		currentData, currentOrder, err := parseAuthStorageData(content)
		if err != nil {
			return LockResult{}, err
		}
		delete(currentData, providerID)
		latestData = currentData
		latestOrder = removeProviderOrder(currentOrder, providerID)
		encoded, err := marshalAuthStorageMutation(content, providerID, nil)
		if err != nil {
			return LockResult{}, err
		}
		text := string(encoded)
		return LockResult{Next: &text}, nil
	})
	if err != nil {
		return err
	}
	s.updateReadState(latestData, latestOrder, nil)
	return nil
}

// removeProviderOrder drops a provider id from the observed order.
func removeProviderOrder(order []string, providerID string) []string {
	out := make([]string, 0, len(order))
	for _, key := range order {
		if key != providerID {
			out = append(out, key)
		}
	}
	return out
}

// readLatestData returns the freshest snapshot, coalescing concurrent reloads
// behind one shared in-flight read.
func (s *AuthStorage) readLatestData(ctx context.Context) (authStorageData, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.authPath == "" {
		reloaded, err := s.reloadFromStorageAsync(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			return s.snapshot(), nil
		}
		return reloaded, nil
	}

	// Fast path: the file revision is unchanged.
	s.mu.Lock()
	revision := s.revision
	s.mu.Unlock()
	if current, ok := GetFileRevision(s.authPath); ok && revision != nil && current == *revision {
		return s.snapshot(), nil
	}

	// Join or start the shared reload.
	s.mu.Lock()
	if s.reloadState == nil {
		reloadCtx, cancel := context.WithCancel(context.Background())
		reload := &authFileReload{cancel: cancel, done: make(chan struct{})}
		s.reloadState = reload
		go func() {
			reload.result, reload.err = s.reloadFromStorageAsync(reloadCtx)
			close(reload.done)
			s.mu.Lock()
			if s.reloadState == reload {
				s.reloadState = nil
			}
			s.mu.Unlock()
		}()
	}
	reload := s.reloadState
	reload.readers++
	s.mu.Unlock()

	select {
	case <-reload.done:
		s.releaseReload(reload)
		if reload.err != nil {
			return s.snapshot(), nil
		}
		return reload.result, nil
	case <-ctx.Done():
		s.releaseReload(reload)
		return s.snapshot(), ctx.Err()
	}
}

// releaseReload decrements the reader count and aborts the shared reload once
// nobody is waiting for it.
func (s *AuthStorage) releaseReload(reload *authFileReload) {
	s.mu.Lock()
	reload.readers--
	if reload.readers == 0 && s.reloadState == reload {
		s.reloadState = nil
		reload.cancel()
	}
	s.mu.Unlock()
}

func (s *AuthStorage) snapshot() authStorageData {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readData
}

func (s *AuthStorage) reloadFromStorageAsync(ctx context.Context) (authStorageData, error) {
	result, err := s.storage.WithLockAsync(ctx, func(content *string) (LockResult, error) {
		currentData, currentOrder, err := parseAuthStorageData(content)
		if err != nil {
			return LockResult{}, err
		}
		var revision *string
		if s.authPath != "" {
			if value, ok := GetFileRevision(s.authPath); ok {
				revision = &value
			}
		}
		s.updateReadState(currentData, currentOrder, revision)
		return LockResult{Result: currentData}, nil
	})
	if err != nil {
		return nil, err
	}
	data, _ := result.(authStorageData)
	return data, nil
}

// ReadStoredCredential performs a one-off synchronous read of a stored
// credential without resolving configured key values.
func ReadStoredCredential(providerID, authPath string) *ai.Credential {
	if authPath == "" {
		authPath = filepath.Join(GetAgentDir(), "auth.json")
	}
	raw, err := os.ReadFile(NormalizePath(authPath, PathInputOptions{}))
	if err != nil {
		return nil
	}
	content := string(StripBom(string(raw)))
	data, _, err := parseAuthStorageData(&content)
	if err != nil {
		return nil
	}
	credential, ok := data[providerID]
	if !ok {
		return nil
	}
	return &credential
}

// credentialPointer returns a pointer to a credential value, or nil when the
// credential is absent (upstream passes undefined).
func credentialPointer(credential ai.Credential) *ai.Credential {
	if credential.Type == "" {
		return nil
	}
	copied := credential
	return &copied
}

// withoutResolvedKey returns a copy with the configured key member removed.
// Upstream spreads `{ ...credential, key: resolveConfigValue(...) }`, and
// JSON.stringify omits an undefined member, so a template naming an unset
// variable or a failing command yields a credential with no key at all. Sending
// the template text as the key instead made api-key auth hand "$VAR" to the
// provider rather than falling back to the environment (D587).
func withoutResolvedKey(credential *ai.Credential) *ai.Credential {
	copied := cloneCredential(credential)
	if copied != nil && copied.APIKey != nil {
		copied.APIKey.Key = ""
		copied.APIKey.KeyPresent = false
	}
	return copied
}

func cloneCredential(credential *ai.Credential) *ai.Credential {
	if credential == nil {
		return nil
	}
	copied := *credential
	if credential.APIKey != nil {
		apiKey := *credential.APIKey
		apiKey.Env = maps.Clone(apiKey.Env)
		copied.APIKey = &apiKey
	}
	if credential.OAuth != nil {
		oauth := *credential.OAuth
		oauth.Extra = maps.Clone(oauth.Extra)
		for key, raw := range oauth.Extra {
			oauth.Extra[key] = slices.Clone(raw)
		}
		copied.OAuth = &oauth
	}
	return &copied
}

// observedKeyOrder lists data's keys the way a re-stringified file keeps them:
// the keys in the order they were read (order), then keys added since, sorted.
// auth.json and models-store.json both persist through it.
func observedKeyOrder[V any](data map[string]V, order []string) []string {
	keys := make([]string, 0, len(data))
	seen := map[string]bool{}
	for _, key := range order {
		if _, ok := data[key]; ok && !seen[key] {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	var remaining []string
	for key := range data {
		if !seen[key] {
			remaining = append(remaining, key)
		}
	}
	slices.Sort(remaining)
	return append(keys, remaining...)
}
