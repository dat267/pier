package coding

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// Port of core/tools/file-mutation-queue.ts: serialize file mutations
// targeting the same file; operations for different files run in parallel.
// Upstream keys queues by realpath (falling back to the resolved path for
// missing files).

var (
	mutationQueues   map[string]*fileMutationQueue
	mutationQueuesMu sync.Mutex
)

func init() {
	mutationQueues = map[string]*fileMutationQueue{}
}

// getMutationQueueKey resolves the queue key by realpath, falling back to
// the resolved path for missing files.
func getMutationQueueKey(filePath string) (string, error) {
	resolved, err := filepath.Abs(filePath)
	if err != nil {
		return "", err
	}
	realpath, err := filepath.EvalSymlinks(resolved)
	if err == nil {
		return PathComparisonKey(realpath), nil
	}
	if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
		return PathComparisonKey(resolved), nil
	}
	return "", err
}

// lexicalMutationQueueKey is the key of a spelling that does not resolve: its
// lexical place, compared the platform's way.
func lexicalMutationQueueKey(filePath string) string {
	resolved, err := filepath.Abs(filePath)
	if err != nil {
		resolved = filePath
	}
	return PathComparisonKey(resolved)
}

type fileMutationQueue struct {
	done chan struct{}
}

// WithFileMutationQueue serializes file mutation operations targeting the
// same file.
func WithFileMutationQueue(filePath string, fn func() error) error {
	return WithFileMutationQueues([]string{filePath}, fn)
}

// WithFileMutationQueues serializes a mutation with every mutation of any of
// filePaths requested before it, in request order. The first is the path as
// written; the others are places a lookup may pick, and one that does not
// resolve is queued by its lexical place, so it never fails the mutation.
// Mutations sharing none of these run in parallel.
func WithFileMutationQueues(filePaths []string, fn func() error) error {
	if len(filePaths) == 0 {
		return fn()
	}

	mutationQueuesMu.Lock()
	keys := make([]string, 0, len(filePaths))
	seen := make(map[string]bool, len(filePaths))
	for index, filePath := range filePaths {
		key, err := getMutationQueueKey(filePath)
		if err != nil {
			if index == 0 {
				mutationQueuesMu.Unlock()
				return err
			}
			key = lexicalMutationQueueKey(filePath)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	previous := make([]chan struct{}, 0, len(keys))
	for _, key := range keys {
		if queue := mutationQueues[key]; queue != nil {
			previous = append(previous, queue.done)
		}
	}
	done := make(chan struct{})
	for _, key := range keys {
		mutationQueues[key] = &fileMutationQueue{done: done}
	}
	mutationQueuesMu.Unlock()

	for _, prev := range previous {
		<-prev
	}
	defer func() {
		close(done)
		mutationQueuesMu.Lock()
		for _, key := range keys {
			if queue := mutationQueues[key]; queue != nil && queue.done == done {
				delete(mutationQueues, key)
			}
		}
		mutationQueuesMu.Unlock()
	}()
	return fn()
}
