package coding

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Reference: pi v1.4.0 core/tools/file-mutation-queue.ts deletes a path's
// queue after its last registered operation finishes, including thrown calls.
func TestFileMutationQueueReleasesFinishedPaths(t *testing.T) {
	mutationQueuesMu.Lock()
	before := len(mutationQueues)
	mutationQueuesMu.Unlock()
	want := errors.New("mutation failed")
	for _, name := range []string{"success", "failure", "panic"} {
		path := filepath.Join(t.TempDir(), name)
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			err := WithFileMutationQueue(path, func() error {
				switch name {
				case "failure":
					return want
				case "panic":
					panic(want)
				}
				return nil
			})
			if name == "failure" && !errors.Is(err, want) {
				t.Fatalf("error=%v", err)
			}
		}()
		// A thrown body is rethrown, and a returning one is not; recovering
		// without checking would let a swallowed panic pass.
		if name == "panic" {
			if recovered != want {
				t.Fatalf("panic = %v, want it rethrown", recovered)
			}
			continue
		}
		if recovered != nil {
			t.Fatalf("%s panicked: %v", name, recovered)
		}
	}
	mutationQueuesMu.Lock()
	after := len(mutationQueues)
	mutationQueuesMu.Unlock()
	if after != before {
		t.Fatalf("finished paths retained: before=%d after=%d", before, after)
	}
}

// Reference: file-mutation-queue.ts rethrows realpath failures other than
// ENOENT/ENOTDIR, so the mutation must not execute through an invalid alias.
func TestFileMutationQueueRejectsSymlinkLoop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink("loop", path); err != nil {
		t.Skip(err)
	}
	called := false
	err := WithFileMutationQueue(path, func() error { called = true; return nil })
	if err == nil || called {
		t.Fatalf("loop error=%v mutation called=%v", err, called)
	}
}

// Reference: file-mutation-queue.ts resolves missing paths to absolute paths,
// so relative and absolute callers register against the same queue.
func TestFileMutationQueueCanonicalizesMissingRelativePath(t *testing.T) {
	absolute := filepath.Join(t.TempDir(), "not-created-yet")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(cwd, absolute)
	if err != nil {
		t.Fatal(err)
	}
	key, err := getMutationQueueKey(relative)
	if err != nil || key != absolute {
		t.Fatalf("key=%q err=%v want=%q", key, err, absolute)
	}
}

// pi v1.11.0 (74be1a014) file-mutation-queue.ts withFileMutationQueues: orders
// mutations sharing any path, also after one fails, and runs disjoint ones at
// once.
func TestFileMutationQueuesOrderAndParallelism(t *testing.T) {
	dir := t.TempDir()
	a, b, c, d := filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "c"), filepath.Join(dir, "d")
	keyA, _ := getMutationQueueKey(a)
	keyB, _ := getMutationQueueKey(b)
	keyC, _ := getMutationQueueKey(c)
	waitFor := func(cond func() bool) {
		t.Helper()
		for deadline := 0; deadline < 2000; deadline++ {
			mutationQueuesMu.Lock()
			ok := cond()
			mutationQueuesMu.Unlock()
			if ok {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("timed out waiting for queue registration")
	}
	held := make(chan struct{})
	order := make(chan int, 4)
	type outcome struct {
		index int
		err   error
	}
	results := make(chan outcome, 3)
	go func() {
		results <- outcome{1, WithFileMutationQueues([]string{a, b, a}, func() error {
			order <- 1
			<-held
			return errors.New("first failed")
		})}
	}()
	if got := <-order; got != 1 {
		t.Fatalf("first = %d", got)
	}
	mutationQueuesMu.Lock()
	firstDone := mutationQueues[keyB].done
	mutationQueuesMu.Unlock()
	go func() {
		results <- outcome{2, WithFileMutationQueues([]string{c, b}, func() error {
			order <- 2
			return nil
		})}
	}()
	waitFor(func() bool { return mutationQueues[keyC] != nil && mutationQueues[keyB].done != firstDone })
	go func() {
		results <- outcome{3, WithFileMutationQueues([]string{a, c}, func() error {
			order <- 3
			return nil
		})}
	}()
	waitFor(func() bool { return mutationQueues[keyA].done != firstDone && mutationQueues[keyC].done != firstDone })
	if err := WithFileMutationQueues([]string{d}, func() error {
		order <- 4
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := <-order; got != 4 {
		t.Fatalf("next = %d, want disjoint 4 while first is held", got)
	}
	close(held)
	var firstErr error
	for range 3 {
		result := <-results
		if result.index == 1 {
			firstErr = result.err
		}
	}
	if firstErr == nil || firstErr.Error() != "first failed" {
		t.Fatalf("first err = %v", firstErr)
	}
	if got := <-order; got != 2 {
		t.Fatalf("second = %d, want 2", got)
	}
	if got := <-order; got != 3 {
		t.Fatalf("third = %d, want 3", got)
	}
}
