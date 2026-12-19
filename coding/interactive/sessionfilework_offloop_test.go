package interactive

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/internal/offloop"
	"github.com/dat267/pier/tui"
)

// wireOffLoopSessionWork installs the queue and post seam the command's
// composition wires, and returns a pump that releases the queue, waits for the
// work, then runs the posted callback.
//
// A queue runs its first task as soon as it is submitted, so a test that
// checks a side effect of that work immediately afterwards races the worker: on
// a loaded machine the copy or rename is already done and the "did this happen
// off the owner loop" assertion fails for the wrong reason. A blocking task
// submitted first keeps the worker busy until the pump releases it, which makes
// the state before the work deterministic. The release runs before the queue's
// cleanup (registered later, so it runs first) so a failed test cannot hang.
func wireOffLoopSessionWork(t *testing.T, app *App) func() {
	t.Helper()
	queue := offloop.New()
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	t.Cleanup(queue.Stop)
	queue.Go(func() { <-release })
	posted := make(chan func(), 1)
	app.sessionQueue = queue
	app.postToUI = func(fn func()) { posted <- fn }
	// The rename's seams are snapshotted by the wiring at construction.
	app.sessions.RenameQueue = queue
	app.sessions.PostToUI = app.postToOwnerLoop
	return func() {
		unblock()
		queue.Flush()
		select {
		case fn := <-posted:
			fn()
		case <-time.After(5 * time.Second):
			t.Fatal("the session-file work never reached the owner loop")
		}
	}
}

// Opening a session parses the whole file (57ms on a 25,583-entry session), so
// it runs off the owner loop and applies on it (D442).
func TestSwitchSessionOpensOffTheOwnerLoop(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	source := writeImportableSession(t, t.TempDir())
	pump := wireOffLoopSessionWork(t, app)

	before := app.sessionMgr.GetSessionID()
	applied := make(chan struct{}, 1)
	app.switchSessionAsync(context.Background(), source, "", func(*SessionSwitchResult, error) {
		applied <- struct{}{}
	})
	if app.sessionMgr.GetSessionID() != before {
		t.Fatal("the session was opened and applied on the owner loop")
	}
	pump()
	select {
	case <-applied:
	case <-time.After(5 * time.Second):
		t.Fatal("the switch never completed")
	}
	if app.sessionMgr.GetSessionID() == before {
		t.Fatal("the switch did not apply")
	}
}

// Writing a fork serializes the whole branch (measured 519ms on a 25,583-entry
// session), so it runs off the owner loop too.
func TestForkSessionWritesOffTheOwnerLoop(t *testing.T) {
	app, cleanup := newTestAppPersisted(t)
	defer cleanup()
	appendTurn(t, app, "hello")
	leaf := app.sessionMgr.GetLeafID()
	if leaf == nil {
		t.Fatal("no leaf after appending a turn")
	}
	pump := wireOffLoopSessionWork(t, app)

	before := app.sessionMgr.GetSessionID()
	applied := make(chan struct{}, 1)
	app.forkAtEntryAsync(context.Background(), *leaf, true, func(*SelectorForkResult, error) {
		applied <- struct{}{}
	})
	if app.sessionMgr.GetSessionID() != before {
		t.Fatal("the fork was written and applied on the owner loop")
	}
	pump()
	select {
	case <-applied:
	case <-time.After(5 * time.Second):
		t.Fatal("the fork never completed")
	}
	if app.sessionMgr.GetSessionID() == before {
		t.Fatal("the fork did not apply")
	}
}

// An import copies the file (22ms for 53MB) and then parses it, so both run off
// the owner loop.
func TestImportCopiesOffTheOwnerLoop(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	sessionDir := withSessionDir(t, app)
	source := writeImportableSession(t, t.TempDir())
	copied := filepath.Join(sessionDir, filepath.Base(source))
	pump := wireOffLoopSessionWork(t, app)

	applied := make(chan struct{}, 1)
	app.importFromJSONLAsync(context.Background(), source, "", func(*SessionSwitchResult, error) {
		applied <- struct{}{}
	})
	if _, err := os.Stat(copied); err == nil {
		t.Fatal("the import copied and applied on the owner loop")
	}
	pump()
	select {
	case <-applied:
	case <-time.After(5 * time.Second):
		t.Fatal("the import never completed")
	}
	if _, err := os.Stat(copied); err != nil {
		t.Fatalf("the import did not copy: %v", err)
	}
}

// Naming a session other than the active one opens its file, so the rename runs
// off the owner loop as well.
func TestRenameOtherSessionOpensOffTheOwnerLoop(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	target := writeImportableSession(t, t.TempDir())
	pump := wireOffLoopSessionWork(t, app)

	errs := make(chan error, 1)
	app.sessions.renameSessionFile(target, "renamed", func(err error) { errs <- err })
	if _, err := os.Stat(target); err != nil {
		t.Fatal(err)
	}
	pump()
	select {
	case err := <-errs:
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the rename never completed")
	}
}

// Naming another session opens its file, and the picker only leaves the rename
// once the wiring reports back.
func TestPickerRenameWaitsForItsReport(t *testing.T) {
	InitTheme("dark", false)
	previous := tui.GetKeybindings()
	tui.SetKeybindings(NewAppKeybindingsManager(nil, "").KeybindingsManager)
	t.Cleanup(func() { tui.SetKeybindings(previous) })
	renamed := ""
	queue := &postQueue{t: t}
	component := NewSessionSelectorComponent(
		func(context.Context, SessionListProgress) ([]coding.SessionInfo, error) {
			return []coding.SessionInfo{{Path: "/s/a.jsonl", ID: "a"}}, nil
		},
		func(context.Context, SessionListProgress) ([]coding.SessionInfo, error) {
			return []coding.SessionInfo{{Path: "/s/a.jsonl", ID: "a"}}, nil
		},
		func(string) {}, func() {}, func() {}, func() {},
		SessionSelectorOptions{
			RenameSession: func(sessionPath string, currentName string, onDone func(error)) {
				renamed = sessionPath + "=" + currentName
				queue.Post(func() { onDone(nil) })
			},
			ScheduleTimer: func(int, func()) {},
			Post:          queue.Post,
		})
	component.WaitForPendingLoads()
	queue.drain()

	component.enterRenameMode("/s/a.jsonl", "")
	component.confirmRename("renamed")
	if renamed != "/s/a.jsonl=renamed" {
		t.Fatalf("rename call = %q", renamed)
	}
	if component.mode != "rename" {
		t.Fatal("the picker left rename mode before the rename reported")
	}
	queue.drain()
	component.WaitForPendingLoads()
	queue.drain()
	if component.mode == "rename" {
		t.Fatal("the picker stayed in rename mode after the reload finished")
	}
}

// Session-file work must describe the session the command was issued on: the
// worker can start only after the owner loop has already replaced the session
// (a /new while a fork is queued), so it must read the manager the command
// captured, not a.sessionMgr. Reading the live field forked the fresh, empty
// session and reported "Invalid entry ID for forking" for a fork the user asked
// for on the session that was still current when they asked.
//
// The ownership rule is AGENTS.md "UI ownership": workers run blocking work
// off-loop and never touch attached UI state; the owner loop is the only writer
// of the session wiring.
func TestForkWorkUsesTheDispatchedSession(t *testing.T) {
	app, cleanup := newTestAppPersisted(t)
	defer cleanup()
	appendTurn(t, app, "hello")
	leaf := app.sessionMgr.GetLeafID()
	if leaf == nil {
		t.Fatal("no leaf after appending a turn")
	}
	pump := wireOffLoopSessionWork(t, app)

	done := make(chan error, 1)
	app.forkAtEntryAsync(context.Background(), *leaf, true, func(_ *SelectorForkResult, err error) {
		done <- err
	})
	// The owner loop starts a new session while the fork is still queued.
	if _, err := app.sessionNew(); err != nil {
		t.Fatalf("new session: %v", err)
	}
	fresh := app.sessionMgr.GetSessionID()
	pump()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("fork of the dispatched session: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the fork never completed")
	}
	if applied := app.sessionMgr.GetSessionID(); applied == fresh {
		t.Fatal("the fork was not applied over the new session")
	}
}

// Renaming another session opens its file off the owner loop and gives the
// opened manager the active session's write queue. The worker read
// w.SessionInfo for it, so a switch before the worker ran handed the file the
// replacement session's queue, and that read raced the loop's rebind (AGENTS.md
// "UI ownership"). The queue is loop state, so it is captured before dispatch.
func TestRenameOtherSessionUsesTheDispatchedWriteQueue(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	target := writeImportableSession(t, t.TempDir())
	queue := offloop.New()
	t.Cleanup(queue.Stop)
	gate := make(chan struct{})
	queue.Go(func() { <-gate })
	posted := make(chan func(), 1)
	app.sessions.RenameQueue = queue
	app.sessions.PostToUI = func(fn func()) { posted <- fn }

	errs := make(chan error, 1)
	app.sessions.renameSessionFile(target, "renamed", func(err error) { errs <- err })
	// Let the worker start, then replace the session on the owner loop.
	close(gate)
	if _, err := app.sessionNew(); err != nil {
		t.Fatalf("new session: %v", err)
	}
	queue.Flush()
	select {
	case fn := <-posted:
		fn()
	case <-time.After(5 * time.Second):
		t.Fatal("the rename never reached the owner loop")
	}
	select {
	case err := <-errs:
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the rename never reported")
	}
}

// TestSessionFileWorkReportsAStoppedQueue covers the rejected submission.
// `GoLatestContext` reports false when the queue is stopped, and the port
// ignored that, so a switch, fork or import issued during shutdown never got its
// done callback: the caller waited for a result that could not arrive.
func TestSessionFileWorkReportsAStoppedQueue(t *testing.T) {
	queue := offloop.New()
	queue.Stop()

	called := false
	runSessionFileWork(queue, func(fn func()) { fn() }, "test-key",
		func(context.Context) (int, error) { return 42, nil },
		func(value int, err error) {
			called = true
			if !errors.Is(err, errSessionFileWorkStopped) {
				t.Fatalf("err = %v, want the stopped-queue error", err)
			}
		})
	if !called {
		t.Fatal("the done callback never ran, so the caller waits forever")
	}
}
