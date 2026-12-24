package coding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dat267/pier/internal/jsnum"

	"github.com/dat267/pier/ai"
)

// Port of core/models-store.ts: locked JSON-backed storage for dynamically
// refreshed provider catalogs, plus the coding agent's in-memory store.

// InMemoryCodingAgentModelsStore is an in-memory model catalog store.
type InMemoryCodingAgentModelsStore struct {
	mu      sync.Mutex
	entries map[string]*ai.ModelsStoreEntry
}

// NewInMemoryCodingAgentModelsStore builds an empty in-memory store.
func NewInMemoryCodingAgentModelsStore() *InMemoryCodingAgentModelsStore {
	return &InMemoryCodingAgentModelsStore{entries: map[string]*ai.ModelsStoreEntry{}}
}

// Read returns a clone of the stored catalog.
func (s *InMemoryCodingAgentModelsStore) Read(ctx context.Context, providerID string) (*ai.ModelsStoreEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[providerID]
	if !ok {
		return nil, nil
	}
	return entry.Clone(), nil
}

// Write stores a clone of the catalog.
func (s *InMemoryCodingAgentModelsStore) Write(ctx context.Context, providerID string, entry *ai.ModelsStoreEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[providerID] = cloneModelsStoreEntry(entry)
	return nil
}

// Delete removes a provider's catalog.
func (s *InMemoryCodingAgentModelsStore) Delete(ctx context.Context, providerID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, providerID)
	return nil
}

// storedModels is the models-store.json content: provider id to catalog.
type storedModels map[string]*ai.ModelsStoreEntry

// modelsFileReload is an in-flight catalog reload shared by concurrent readers.
type modelsFileReload struct {
	cancel  context.CancelFunc
	done    chan struct{}
	result  storedModels
	err     error
	readers int
}

// modelsFileReadState is the shared read snapshot for one path.
type modelsFileReadState struct {
	mu       sync.Mutex
	data     storedModels
	order    []string
	revision *string
	reload   *modelsFileReload
}

// FileModelsStore is locked JSON-backed storage for provider catalogs.
type FileModelsStore struct {
	storage   AuthStorageBackend
	path      string
	readState *modelsFileReadState
}

var (
	sharedModelsFileMu   sync.Mutex
	sharedModelsFilePath string
	sharedModelsFileData *modelsFileReadState
)

// NewFileModelsStore opens the catalog store at path (or the default under the
// agent dir).
func NewFileModelsStore(path string) *FileModelsStore {
	if path == "" {
		path = filepath.Join(GetAgentDir(), "models-store.json")
	}
	normalized := NormalizePath(path, PathInputOptions{})
	store := &FileModelsStore{
		path:    normalized,
		storage: NewFileAuthStorageBackend(normalized),
	}

	// The read state is shared between stores opened on the same path. A single
	// slot caches the most recently used path, and it is only filled while it is
	// empty: core/models-store.ts:52-56 never replaces a populated slot, so a
	// store opened on another path does not evict the first one's cache (D751).
	sharedModelsFileMu.Lock()
	if sharedModelsFilePath == normalized && sharedModelsFileData != nil {
		store.readState = sharedModelsFileData
	} else {
		store.readState = &modelsFileReadState{data: storedModels{}}
		if sharedModelsFilePath == "" {
			sharedModelsFilePath = normalized
			sharedModelsFileData = store.readState
		}
	}
	sharedModelsFileMu.Unlock()
	return store
}

// storedModelsDoc is the parsed file: every provider's own JSON, in the order a
// re-stringify would emit. A read decodes the entries it models and skips the
// rest; a write replaces one provider's bytes, so a sibling this port cannot
// type or does not model survives unchanged, as it does through the reference's
// read-modify-write of the whole parsed object (D588).
type storedModelsDoc struct {
	keys []string
	raw  map[string]json.RawMessage
}

// entries decodes the catalogs this port models. An entry whose members do not
// fit (a future shape, or a mistyped one) is absent from the typed view but
// stays in raw, like the reference keeping the parsed object.
func (d *storedModelsDoc) entries() storedModels {
	data := storedModels{}
	for _, key := range d.keys {
		// JSON null is falsy in the reference's `entry ? clone(entry) :
		// undefined`, so it names no catalog; decoding it into a Go struct
		// would silently produce a non-nil zero entry.
		if bytes.Equal(bytes.TrimSpace(d.raw[key]), []byte("null")) {
			continue
		}
		var entry ai.ModelsStoreEntry
		if err := json.Unmarshal(d.raw[key], &entry); err != nil {
			continue
		}
		data[key] = &entry
	}
	return data
}

// marshal renders the document like JSON.stringify(data, null, 2).
func (d *storedModelsDoc) marshal() ([]byte, error) {
	var builder strings.Builder
	builder.WriteString("{")
	written := 0
	for _, key := range d.keys {
		value, ok := d.raw[key]
		if !ok {
			continue
		}
		if written > 0 {
			builder.WriteString(",")
		}
		written++
		builder.WriteString("\n  ")
		name, err := ai.MarshalJSON(key)
		if err != nil {
			return nil, err
		}
		builder.Write(name)
		builder.WriteString(": ")
		var indented bytes.Buffer
		if err := json.Indent(&indented, value, "  ", "  "); err != nil {
			return nil, err
		}
		builder.Write(indented.Bytes())
	}
	if len(d.keys) > 0 {
		builder.WriteString("\n")
	}
	builder.WriteString("}")
	return []byte(builder.String()), nil
}

// parseStoredModels parses models-store.json, preserving provider order. A
// malformed file or a non-object top level is an error, like the reference's
// uncaught JSON.parse; callers must not treat it as an empty store and rewrite
// the file (D282).
func parseStoredModels(content *string) (storedModels, []string, error) {
	doc, err := parseStoredModelsDocument(content)
	if err != nil {
		return nil, nil, err
	}
	return doc.entries(), doc.keys, nil
}

// parseStoredModelsDocument parses the file for a read-modify-write.
func parseStoredModelsDocument(content *string) (*storedModelsDoc, error) {
	doc := &storedModelsDoc{raw: map[string]json.RawMessage{}}
	if content == nil || *content == "" {
		return doc, nil
	}
	raw := []byte(StripBom(*content))
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if token != json.Delim('{') {
		return nil, errors.New("Invalid models store: expected an object")
	}
	for decoder.More() {
		nameToken, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name, ok := nameToken.(string)
		if !ok {
			return nil, errors.New("Invalid models store: expected an object key")
		}
		var entryRaw json.RawMessage
		if err := decoder.Decode(&entryRaw); err != nil {
			return nil, err
		}
		entryRaw, err = canonicalStoredModelsEntry(entryRaw)
		if err != nil {
			return nil, err
		}
		if _, seen := doc.raw[name]; !seen {
			doc.keys = append(doc.keys, name)
		}
		doc.raw[name] = entryRaw
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("Invalid models store: expected the object to end")
	}
	// JSON.parse rejects trailing content; the decoder stops at the closing brace.
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("Invalid models store: unexpected content after the object")
	}
	// The reference re-parses and re-stringifies the file, so JSON.parse's
	// enumeration order (array-index keys first, in numeric order) is what a
	// write persists.
	doc.keys = jsnum.ObjectKeyOrder(doc.keys)
	return doc, nil
}

// canonicalStoredModelsEntry renders one provider's entry the way a re-stringify
// would: canonical JavaScript JSON (which also repairs the legacy "models":null
// this port wrote once, D271) with every other member kept as parsed, including
// members no typed catalog models (D588).
func canonicalStoredModelsEntry(entry json.RawMessage) (json.RawMessage, error) {
	canonical, err := ai.MarshalJSON(entry)
	if err != nil {
		return nil, err
	}
	order, values, err := readJSONObjectOrdered(canonical)
	if err != nil {
		// Not an object: the reference keeps whatever value was there.
		return canonical, nil
	}
	if models, ok := values["models"]; ok && string(bytes.TrimSpace(models)) == "null" {
		values["models"] = json.RawMessage("[]")
		return marshalOrderedObject(order, values), nil
	}
	return canonical, nil
}

// setProvider replaces or inserts one provider's catalog.
func (d *storedModelsDoc) setProvider(providerID string, entry *ai.ModelsStoreEntry) error {
	encoded, err := ai.MarshalJSON(cloneModelsStoreEntry(entry))
	if err != nil {
		return err
	}
	if _, exists := d.raw[providerID]; !exists {
		// A new array-index name enumerates ahead of the ordinary keys that
		// came first, exactly as assigning it to the parsed object does.
		d.keys = jsnum.ObjectKeyOrder(append(d.keys, providerID))
	}
	d.raw[providerID] = encoded
	return nil
}

// deleteProvider removes one provider's catalog.
func (d *storedModelsDoc) deleteProvider(providerID string) {
	delete(d.raw, providerID)
	keys := make([]string, 0, len(d.keys))
	for _, key := range d.keys {
		if key != providerID {
			keys = append(keys, key)
		}
	}
	d.keys = keys
}

func (s *FileModelsStore) updateReadState(data storedModels, order []string, revision *string) {
	s.readState.mu.Lock()
	s.readState.data = data
	s.readState.order = order
	s.readState.revision = revision
	s.readState.mu.Unlock()
}

func (s *FileModelsStore) snapshot() storedModels {
	s.readState.mu.Lock()
	defer s.readState.mu.Unlock()
	return s.readState.data
}

func (s *FileModelsStore) reloadFromStorage(ctx context.Context) (storedModels, error) {
	result, err := s.storage.WithLockAsync(ctx, func(content *string) (LockResult, error) {
		data, order, parseErr := parseStoredModels(content)
		if parseErr != nil {
			// Documented tolerance: malformed content reads as an empty store so
			// startup still works. The write paths reject it instead, so a refresh
			// cannot overwrite the file this tolerant read could not understand
			// (D282).
			data, order = storedModels{}, nil
		}
		var revision *string
		if value, ok := GetFileRevision(s.path); ok {
			revision = &value
		}
		s.updateReadState(data, order, revision)
		return LockResult{Result: data}, nil
	})
	if err != nil {
		return nil, err
	}
	data, _ := result.(storedModels)
	return data, nil
}

// readLatest returns the freshest catalog snapshot, coalescing concurrent
// reloads.
func (s *FileModelsStore) readLatest(ctx context.Context) (storedModels, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.readState.mu.Lock()
	revision := s.readState.revision
	s.readState.mu.Unlock()
	if current, ok := GetFileRevision(s.path); ok && revision != nil && current == *revision {
		return s.snapshot(), nil
	}

	s.readState.mu.Lock()
	if s.readState.reload == nil {
		reloadCtx, cancel := context.WithCancel(context.Background())
		reload := &modelsFileReload{cancel: cancel, done: make(chan struct{})}
		s.readState.reload = reload
		go func() {
			reload.result, reload.err = s.reloadFromStorage(reloadCtx)
			close(reload.done)
			s.readState.mu.Lock()
			if s.readState.reload == reload {
				s.readState.reload = nil
			}
			s.readState.mu.Unlock()
		}()
	}
	reload := s.readState.reload
	reload.readers++
	s.readState.mu.Unlock()

	select {
	case <-reload.done:
		s.releaseReload(reload)
		// The reference awaits the shared reload promise, so a lock or read
		// failure rejects the read instead of serving the previous snapshot.
		// Malformed content is not an error: the parser tolerates it (D282).
		return reload.result, reload.err
	case <-ctx.Done():
		s.releaseReload(reload)
		return s.snapshot(), ctx.Err()
	}
}

func (s *FileModelsStore) releaseReload(reload *modelsFileReload) {
	s.readState.mu.Lock()
	reload.readers--
	if reload.readers == 0 && s.readState.reload == reload {
		s.readState.reload = nil
		reload.cancel()
	}
	s.readState.mu.Unlock()
}

// Read returns a clone of a provider's stored catalog.
func (s *FileModelsStore) Read(ctx context.Context, providerID string) (*ai.ModelsStoreEntry, error) {
	data, err := s.readLatest(ctx)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entry, ok := data[providerID]
	if !ok || entry == nil {
		return nil, nil
	}
	return entry.Clone(), nil
}

// Write stores a provider's catalog.
func (s *FileModelsStore) Write(ctx context.Context, providerID string, entry *ai.ModelsStoreEntry) error {
	var latest storedModels
	var latestOrder []string
	_, err := s.storage.WithLockAsync(ctx, func(content *string) (LockResult, error) {
		doc, err := parseStoredModelsDocument(content)
		if err != nil {
			return LockResult{}, err
		}
		if err := doc.setProvider(providerID, entry); err != nil {
			return LockResult{}, err
		}
		latest = doc.entries()
		latestOrder = doc.keys
		encoded, err := doc.marshal()
		if err != nil {
			return LockResult{}, err
		}
		text := string(encoded)
		return LockResult{Next: &text}, nil
	})
	if err != nil {
		return err
	}
	if latest != nil {
		s.updateReadState(latest, latestOrder, nil)
	}
	return nil
}

// Delete removes a provider's catalog.
func (s *FileModelsStore) Delete(ctx context.Context, providerID string) error {
	var latest storedModels
	var latestOrder []string
	_, err := s.storage.WithLockAsync(ctx, func(content *string) (LockResult, error) {
		doc, err := parseStoredModelsDocument(content)
		if err != nil {
			return LockResult{}, err
		}
		doc.deleteProvider(providerID)
		latest = doc.entries()
		latestOrder = doc.keys
		encoded, err := doc.marshal()
		if err != nil {
			return LockResult{}, err
		}
		text := string(encoded)
		return LockResult{Next: &text}, nil
	})
	if err != nil {
		return err
	}
	if latest != nil {
		s.updateReadState(latest, latestOrder, nil)
	}
	return nil
}

// cloneModelsStoreEntry deep-copies a catalog entry (structuredClone).
func cloneModelsStoreEntry(entry *ai.ModelsStoreEntry) *ai.ModelsStoreEntry {
	if entry == nil {
		return nil
	}
	encoded, err := ai.MarshalJSON(entry)
	if err != nil {
		return nil
	}
	var cloned ai.ModelsStoreEntry
	if err := json.Unmarshal(encoded, &cloned); err != nil {
		return nil
	}
	return &cloned
}
