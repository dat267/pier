package interactive

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dat267/pier/coding"
)

// TestDebugCommandWritesLog covers the /debug wiring: the command handler used
// to exist but CommandWiring.WriteDebugLog was never assigned, so the command
// silently did nothing. It writes the rendered lines and session entries to
// the standard debug-log path (coding.GetDebugLogPath, upstream
// getDebugLogPath).
func TestDebugCommandWritesLog(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", dir)

	app, cleanup := newTestApp(t)
	defer cleanup()
	app.Init(context.Background())

	app.submit.HandleSubmit(context.Background(), "/debug")

	logPath := filepath.Join(dir, coding.AppName+"-debug.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read debug log: %v", err)
	}
	text := string(data)
	for _, want := range []string{
		"Debug output at 20",
		"=== All rendered lines with visible widths ===",
		"=== Agent messages (JSONL) ===",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("debug log missing %q:\n%s", want, text)
		}
	}
}

// TestHandleRightClickPasteInsertsClipboard covers the onRightClickPaste hook:
// the renderer's Windows right-click paste had no handler wired. Upstream
// handleRightClickPaste reads the clipboard, re-checks the focus, then feeds
// the text to the focused component as a bracketed paste.
func TestHandleRightClickPasteInsertsClipboard(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	app.Init(context.Background())

	SetClipboardReader(func() (string, error) { return "hello paste", nil })
	t.Cleanup(func() { SetClipboardReader(coding.ReadClipboardText) })

	app.handleRightClickPaste()
	app.pasteQueue.Flush()
	app.ui.RenderNow(false)

	if got := app.defaultEditor.GetText(); !strings.Contains(got, "hello paste") {
		t.Fatalf("editor text = %q, want it to contain the pasted clipboard", got)
	}
}

// TestHandleRightClickPasteInsertsClipboardImage covers the image half of the
// paste hook (upstream handleClipboardPaste): an image on the clipboard is
// written to a temp file and the path is pasted, so the @file attachment path
// picks it up.
func TestHandleRightClickPasteInsertsClipboardImage(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	app.Init(context.Background())
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)

	SetClipboardImageReader(func(context.Context) (*coding.ClipboardImage, error) {
		return &coding.ClipboardImage{Bytes: []byte("PNGBYTES"), MimeType: "image/png"}, nil
	})
	t.Cleanup(func() { SetClipboardImageReader(nil) })

	app.handleRightClickPaste()
	app.pasteQueue.Flush()
	app.ui.RenderNow(false)

	text := app.defaultEditor.GetText()
	if !strings.Contains(text, coding.AppName+"-clipboard-") || !strings.HasSuffix(strings.TrimSpace(text), ".png") {
		t.Fatalf("editor text = %q", text)
	}
	pastedPath := strings.TrimSpace(text)
	if !filepath.IsAbs(pastedPath) {
		t.Fatalf("path = %q", pastedPath)
	}
	if data, err := os.ReadFile(pastedPath); err != nil || string(data) != "PNGBYTES" {
		t.Fatalf("temp file = %q, %v", data, err)
	}
}

// Copied files are pasted as their paths, ahead of the image and text paths
// (upstream handleClipboardPaste).
func TestHandleRightClickPasteInsertsClipboardFilePaths(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	app.Init(context.Background())

	SetClipboardFilePathsReader(func(context.Context) ([]string, error) {
		return []string{"/tmp/a.png", "/tmp/b.txt"}, nil
	})
	t.Cleanup(func() { SetClipboardFilePathsReader(nil) })

	app.handleRightClickPaste()
	app.pasteQueue.Flush()
	app.ui.RenderNow(false)

	text := app.defaultEditor.GetText()
	if !strings.Contains(text, "/tmp/a.png") || !strings.Contains(text, "/tmp/b.txt") {
		t.Fatalf("editor text = %q", text)
	}
}

// TestHandleRightClickPasteRejectsControlCharactersInFilePaths covers upstream
// handleClipboardPaste's guard: a copied path containing a control character is
// rejected with an error instead of being inserted. Inserting it would splice a
// newline or an escape sequence into the prompt, and in bash mode an embedded
// newline runs as a second command (D799).
func TestHandleRightClickPasteRejectsControlCharactersInFilePaths(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	app.Init(context.Background())

	SetClipboardFilePathsReader(func(context.Context) ([]string, error) {
		return []string{"/tmp/ok.txt", "/tmp/bad\necho pwned"}, nil
	})
	t.Cleanup(func() { SetClipboardFilePathsReader(nil) })

	before := app.defaultEditor.GetText()
	app.handleRightClickPaste()
	app.pasteQueue.Flush()
	app.ui.RenderNow(false)

	got := app.defaultEditor.GetText()
	if strings.Contains(got, "echo pwned") {
		t.Fatalf("editor text = %q, want the control-character path rejected", got)
	}
	if got != before {
		t.Fatalf("editor text changed to %q, want it left at %q", got, before)
	}
}

// TestHandleRightClickPasteQuotesPathsInBashMode covers the bash-mode half of
// upstream handleClipboardPaste: copied paths are shell-quoted and space
// separated there, so a pasted path with a space stays one argument (D799).
func TestHandleRightClickPasteQuotesPathsInBashMode(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	app.Init(context.Background())

	app.queue.SetBashMode(true)
	SetClipboardFilePathsReader(func(context.Context) ([]string, error) {
		return []string{"/tmp/a file.txt", "/tmp/b.txt"}, nil
	})
	t.Cleanup(func() { SetClipboardFilePathsReader(nil) })

	app.handleRightClickPaste()
	app.pasteQueue.Flush()
	app.ui.RenderNow(false)

	if got := app.defaultEditor.GetText(); !strings.Contains(got, "'/tmp/a file.txt' /tmp/b.txt") {
		t.Fatalf("editor text = %q, want quoted, space-separated paths", got)
	}
}
