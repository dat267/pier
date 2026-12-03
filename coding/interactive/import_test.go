package interactive

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
)

// withSessionDir gives the app's session manager an explicit session directory:
// the test app's manager is in-memory, so its default would be derived from the
// real agent directory.
func withSessionDir(t *testing.T, app *App) string {
	t.Helper()
	dir := t.TempDir()
	persist := false
	app.sessionMgr = coding.NewSessionManager(app.sessionMgr.GetCwd(), &coding.SessionManagerOptions{
		SessionDir: dir, Persist: &persist,
	})
	return dir
}

// answerConfirm drives the confirm dialog the import flow shows, choosing the
// option at the given index (0 = Yes/Continue).
func answerConfirm(t *testing.T, app *App, option int) {
	t.Helper()
	if !app.slot.HasActiveSelector() {
		t.Fatal("the import flow showed no dialog")
	}
	selector, ok := app.slot.ActiveSelectorComponent().(*ExtensionSelectorComponent)
	if !ok {
		t.Fatalf("dialog = %T, want the extension selector", app.slot.ActiveSelectorComponent())
	}
	for range option {
		selector.HandleInput("\x1b[B")
	}
	selector.HandleInput("\r")
}

// writeImportableSession writes a session file under its own directory, the way
// a session from another project or machine would look.
func writeImportableSession(t *testing.T, dir string) string {
	t.Helper()
	manager := coding.NewSessionManager(dir, nil)
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "imported question"}})
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "test", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "imported answer"}}, StopReason: ai.StopStop,
	})
	file := manager.GetSessionFile()
	if file == "" {
		t.Fatal("no session file was written")
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("session file: %v", err)
	}
	return file
}

// /import copies the file into this project's session directory and switches to
// it, so the imported session becomes part of the local session list.
func TestImportCommandCopiesIntoTheSessionDir(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	sessionDir := withSessionDir(t, app)
	source := writeImportableSession(t, t.TempDir())
	newCommandWiring(app).HandleImportCommand(context.Background(), "/import "+source)
	answerConfirm(t, app, 0)

	copied := filepath.Join(sessionDir, filepath.Base(source))
	if _, err := os.Stat(copied); err != nil {
		t.Fatalf("not copied into the session dir: %v", err)
	}
	if got := app.sessionMgr.GetSessionFile(); got != copied {
		t.Errorf("session file = %q, want the copy %q", got, copied)
	}
	if messages := app.sessionMgr.GetEntries(); len(messages) == 0 {
		t.Error("the imported session has no entries")
	}
	if !transcriptContains(app, "Session imported from: "+source) {
		t.Errorf("no import status: %q", transcriptTexts(app))
	}
}

// An existing session with the same name is never clobbered: the copy takes a
// numbered name instead.
func TestImportCommandDoesNotClobber(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	sessionDir := withSessionDir(t, app)
	source := writeImportableSession(t, t.TempDir())
	existing := filepath.Join(sessionDir, filepath.Base(source))
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existing, []byte("someone else's session\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	newCommandWiring(app).HandleImportCommand(context.Background(), "/import "+source)
	answerConfirm(t, app, 0)

	content, err := os.ReadFile(existing)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "someone else's session\n" {
		t.Errorf("the existing session file was replaced: %q", content)
	}
	numbered := strings.TrimSuffix(existing, ".jsonl") + "-1.jsonl"
	if _, err := os.Stat(numbered); err != nil {
		t.Errorf("the copy did not take a numbered name: %v", err)
	}
}

// A file that is already stored is used in place rather than copied again.
func TestImportCommandUsesAStoredFileInPlace(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	sessionDir := withSessionDir(t, app)
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stored := writeImportableSession(t, t.TempDir())
	target := filepath.Join(sessionDir, filepath.Base(stored))
	content, err := os.ReadFile(stored)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, content, 0o644); err != nil {
		t.Fatal(err)
	}

	newCommandWiring(app).HandleImportCommand(context.Background(), "/import "+target)
	answerConfirm(t, app, 0)

	if got := app.sessionMgr.GetSessionFile(); got != target {
		t.Errorf("session file = %q, want the stored file %q", got, target)
	}
	if numbered := strings.TrimSuffix(target, ".jsonl") + "-1.jsonl"; coding.PathExists(numbered) {
		t.Error("a stored file was copied instead of used in place")
	}
}

func TestImportCommandMissingFile(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	missing := filepath.Join(t.TempDir(), "nope.jsonl")
	newCommandWiring(app).HandleImportCommand(context.Background(), "/import "+missing)
	answerConfirm(t, app, 0)

	if !transcriptContains(app, "Failed to import session: File not found: ") {
		t.Errorf("no file-not-found report: %q", transcriptTexts(app))
	}
}

// A session whose stored working directory is gone asks whether to continue in
// the fallback, and imports there when the answer is yes (upstream
// MissingSessionCwdError → promptForMissingSessionCwd → retry).
func TestImportCommandMissingCwdPrompt(t *testing.T) {
	newGoneSession := func(t *testing.T) string {
		t.Helper()
		gone := t.TempDir()
		source := writeImportableSession(t, gone)
		if err := os.RemoveAll(gone); err != nil {
			t.Fatal(err)
		}
		return source
	}

	t.Run("continue imports in the fallback cwd", func(t *testing.T) {
		app, cleanup := newTestApp(t)
		defer cleanup()
		sessionDir := withSessionDir(t, app)
		source := newGoneSession(t)

		newCommandWiring(app).HandleImportCommand(context.Background(), "/import "+source)
		answerConfirm(t, app, 0) // "Replace current session?" — yes
		answerConfirm(t, app, 0) // "Session cwd not found" — continue in the fallback

		if !transcriptContains(app, "Session imported from: "+source) {
			t.Errorf("no import status: %q", transcriptTexts(app))
		}
		// The imported session lives in this project's session directory. Its name
		// is not pinned: the failed first attempt removes its copy (upstream
		// importFromJsonl rmSyncs it), so the retry starts from the unnumbered name
		// again; the assertion only says the file is derived from the source.
		imported := app.sessionMgr.GetSessionFile()
		if filepath.Dir(imported) != sessionDir {
			t.Errorf("session file = %q, want a copy in %q", imported, sessionDir)
		}
		if !strings.HasPrefix(filepath.Base(imported), strings.TrimSuffix(filepath.Base(source), ".jsonl")) {
			t.Errorf("session file = %q, want it derived from %q", imported, filepath.Base(source))
		}
	})

	t.Run("cancel reports the cancellation", func(t *testing.T) {
		app, cleanup := newTestApp(t)
		defer cleanup()
		withSessionDir(t, app)
		source := newGoneSession(t)

		newCommandWiring(app).HandleImportCommand(context.Background(), "/import "+source)
		answerConfirm(t, app, 0) // replace the current session
		answerConfirm(t, app, 2) // cancel at the cwd prompt

		if !transcriptContains(app, "Import cancelled") {
			t.Errorf("no cancellation status: %q", transcriptTexts(app))
		}
	})

	// A fork copies the session into the current cwd with a new id and switches to
	// the copy, leaving the original alone (upstream handleImportCommand's fork
	// case → switchToForkedSession).
	t.Run("fork switches to a copy in the current cwd", func(t *testing.T) {
		app, cleanup := newTestApp(t)
		defer cleanup()
		sessionDir := withSessionDir(t, app)
		source := newGoneSession(t)
		original, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}

		newCommandWiring(app).HandleImportCommand(context.Background(), "/import "+source)
		answerConfirm(t, app, 0) // replace the current session
		answerConfirm(t, app, 1) // fork into the current cwd

		forked := app.sessionMgr.GetSessionFile()
		if filepath.Dir(forked) != sessionDir || forked == source {
			t.Errorf("session file = %q, want a fork in %q", forked, sessionDir)
		}
		if !transcriptContains(app, "Forked into new session ") {
			t.Errorf("no fork status: %q", transcriptTexts(app))
		}
		entries, err := coding.LoadEntriesFromFile(forked)
		if err != nil {
			t.Fatal(err)
		}
		header := entries[0].Header
		if header == nil || header.Cwd != app.sessionMgr.GetCwd() {
			t.Fatalf("fork header = %+v", header)
		}
		if header.ParentSession == nil || *header.ParentSession != coding.ResolvePath(source, "", coding.PathInputOptions{}) {
			t.Errorf("parentSession = %v, want %q", header.ParentSession, source)
		}
		after, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(original) {
			t.Error("the fork rewrote the imported session file")
		}
	})
}

// A usage error is reported rather than silently ignored.
func TestImportCommandRequiresAPath(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	newCommandWiring(app).HandleImportCommand(context.Background(), "/import")
	if !transcriptContains(app, "Usage: /import <path.jsonl>") {
		t.Errorf("no usage error: %q", transcriptTexts(app))
	}
}

// pi v1.4.0 agent-session-runtime.ts throws SessionImportFileNotFoundError for
// a missing /import path, and interactive-mode.ts reports that class with
// showError; only other errors take handleFatalRuntimeError.
func TestImportMissingFileReportsAnErrorWithoutExiting(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	withSessionDir(t, app)

	wiring := newCommandWiring(app)
	errorsShown := []string{}
	wiring.ShowError = func(message string) { errorsShown = append(errorsShown, message) }
	wiring.ShowExtensionConfirm = func(_ context.Context, _, _ string, onAnswer func(bool)) { onAnswer(true) }
	fatal := false
	wiring.HandleFatalRuntimeError = func(context.Context, string, error) { fatal = true }

	missing := filepath.Join(t.TempDir(), "nope.jsonl")
	wiring.HandleImportCommand(context.Background(), "/import "+missing)
	if fatal {
		t.Fatal("/import of a missing file took the fatal-runtime path")
	}
	if len(errorsShown) == 0 {
		t.Fatal("no error was shown")
	}
	want := "Failed to import session: File not found: " + missing
	if errorsShown[len(errorsShown)-1] != want {
		t.Fatalf("error = %q, want %q", errorsShown[len(errorsShown)-1], want)
	}
}

// D656: upstream importFromJsonl removes the copy when assertSessionCwdExists
// fails ("drop the copy so a retry with a cwd override or a fork leaves no stray
// file"). The port returned the error and left the copy in the session list.
func TestImportCwdFailureRemovesTheCopy(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	sessionDir := withSessionDir(t, app)

	gone := t.TempDir()
	source := writeImportableSession(t, gone)
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	app.importFromJSONLAsync(context.Background(), source, "", func(_ *SessionSwitchResult, err error) {
		done <- err
	})
	if err := <-done; err == nil {
		t.Fatal("import of a session whose cwd is gone reported no error")
	}
	entries, err := os.ReadDir(sessionDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("failed import left %v in the session dir; upstream removes the copy", names)
	}
}
