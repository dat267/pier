package interactive

import (
	"context"
	"errors"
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

// pi v1.10.0 23b38e60d test/clipboard-paste-file-paths.test.ts: Ctrl+V goes
// through handleClipboardPaste, which rejects copied paths carrying control
// characters with an error and inserts nothing. The key handler bypassed the
// guard and inserted the newline into the editor (in bash mode that starts a
// second command).
func TestCtrlVPasteRejectsControlCharactersInFilePaths(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	app.Init(context.Background())

	app.defaultEditor.SetText("draft")
	SetClipboardFilePathsReader(func(context.Context) ([]string, error) {
		return []string{"/tmp/photo\x1b]0;unsafe\x07.png"}, nil
	})
	t.Cleanup(func() { SetClipboardFilePathsReader(nil) })
	images := 0
	SetClipboardImageReader(func(context.Context) (*coding.ClipboardImage, error) {
		images++
		return nil, nil
	})
	t.Cleanup(func() { SetClipboardImageReader(nil) })

	app.key.OnPasteImage()
	app.pasteQueue.Flush()
	app.ui.RenderNow(false)

	if got := app.defaultEditor.GetText(); got != "draft" {
		t.Fatalf("editor text = %q, want the control-character path rejected", got)
	}
	if images != 0 {
		t.Fatalf("readClipboardImage called %d times, want no fallback", images)
	}
	rendered := coding.StripAnsi(strings.Join(app.chat.Render(120), "\n"))
	if !strings.Contains(rendered, "Failed to paste from clipboard: Clipboard file path contains control characters") {
		t.Fatalf("error not shown: %q", rendered)
	}
}

// pi v1.10.0 23b38e60d test/clipboard-paste-file-paths.test.ts: a native
// file-path read error is shown as a paste error and does not fall through to
// the clipboard image.
func TestCtrlVPasteShowsFilePathErrorWithoutImageFallback(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	app.Init(context.Background())

	SetClipboardFilePathsReader(func(context.Context) ([]string, error) {
		return nil, errors.New("Native clipboard file read failed")
	})
	t.Cleanup(func() { SetClipboardFilePathsReader(nil) })
	images := 0
	SetClipboardImageReader(func(context.Context) (*coding.ClipboardImage, error) {
		images++
		return &coding.ClipboardImage{Bytes: []byte("PNG"), MimeType: "image/png"}, nil
	})
	t.Cleanup(func() { SetClipboardImageReader(nil) })

	app.key.OnPasteImage()
	app.pasteQueue.Flush()
	app.ui.RenderNow(false)

	if images != 0 {
		t.Fatalf("readClipboardImage called %d times after a file-path error", images)
	}
	if got := app.defaultEditor.GetText(); got != "" {
		t.Fatalf("editor text = %q, want no insertion", got)
	}
	rendered := coding.StripAnsi(strings.Join(app.chat.Render(120), "\n"))
	if !strings.Contains(rendered, "Failed to paste from clipboard: Native clipboard file read failed") {
		t.Fatalf("error not shown: %q", rendered)
	}
}

// pi v1.10.0 23b38e60d test/clipboard-paste-file-paths.test.ts: bash mode
// shell-quotes clipboard paths and spaces separate them from surrounding
// non-whitespace text; prompt mode joins paths with newlines.
func TestCtrlVPasteQuotesAndSpacesFilePaths(t *testing.T) {
	for _, tc := range []struct {
		name     string
		bashMode bool
		text     string
		cursor   int
		paths    []string
		want     string
	}{
		{
			name: "bash mode in the middle of a command", bashMode: true,
			text: "catDEST", cursor: 3,
			paths: []string{"/tmp/My Photos/photo.png", "/tmp/$(touch hacked).png", "/tmp/plain.png"},
			want:  "cat '/tmp/My Photos/photo.png' '/tmp/$(touch hacked).png' /tmp/plain.png DEST",
		},
		{
			name: "prompt mode after punctuation", text: "Review:", cursor: 7,
			paths: []string{"/tmp/photo.png"},
			want:  "Review: /tmp/photo.png",
		},
		{
			name: "prompt mode after unicode text", text: "確認", cursor: len("確認"),
			paths: []string{"/tmp/photo.png"},
			want:  "確認 /tmp/photo.png",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, cleanup := newTestApp(t)
			defer cleanup()
			app.Init(context.Background())
			app.queue.SetBashMode(tc.bashMode)
			app.defaultEditor.SetText(tc.text)
			for {
				_, col := app.defaultEditor.Cursor()
				if col <= tc.cursor {
					break
				}
				app.defaultEditor.HandleInput("\x1b[D")
			}
			SetClipboardFilePathsReader(func(context.Context) ([]string, error) {
				return tc.paths, nil
			})
			t.Cleanup(func() { SetClipboardFilePathsReader(nil) })

			app.key.OnPasteImage()
			app.pasteQueue.Flush()
			app.ui.RenderNow(false)

			if got := app.defaultEditor.GetText(); got != tc.want {
				t.Fatalf("editor text = %q, want %q", got, tc.want)
			}
		})
	}
}

// Right-click paste formats copied paths with the same cursor spacing as the
// keyboard paste hook.
func TestHandleRightClickPasteSpacesClipboardFilePaths(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	app.Init(context.Background())

	app.defaultEditor.SetText("Review:")
	SetClipboardFilePathsReader(func(context.Context) ([]string, error) {
		return []string{"/tmp/photo.png"}, nil
	})
	t.Cleanup(func() { SetClipboardFilePathsReader(nil) })

	app.handleRightClickPaste()
	app.pasteQueue.Flush()
	app.ui.RenderNow(false)

	if got := app.defaultEditor.GetText(); got != "Review: /tmp/photo.png" {
		t.Fatalf("editor text = %q, want the path separated from punctuation", got)
	}
}
