package interactive

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of src/modes/interactive/external-editor.ts: edit the prompt in an
// external editor.
//
// Divergences: Go writes the file and waits for the child process (upstream
// avoids spawnSync on Windows for console-input reasons that do not apply to
// Go). An editor that deletes the prompt file, which makes upstream's
// readFileSync throw, returns a failed result with a message instead (D504).
//
// The child inherits this process's console (os.Stdin/os.Stdout/os.Stderr) and
// its environment, which is the point when a user pressed ctrl+g and the wrong
// thing inside a test: it launches the developer's editor. It is worse on
// Windows, where the spawn is `cmd /c <command> <tempfile>` and a command that
// cannot be executed hands the temp file to the shell's association fallback
// instead of failing. Tests stub externalEditorRunner for that reason.

// ExternalEditorOptions configure the external editor invocation.
type ExternalEditorOptions struct {
	Command string
	Content string
}

// ExternalEditorResult is either the edited content or a failure.
type ExternalEditorResult struct {
	Status  string // "complete" | "failed"
	Content string
	// Message is the user-facing failure reason (upstream result.message).
	Message string
}

// externalEditorRunner runs the editor, blocking until it exits. It is a seam:
// the real runner hands this process's console and environment to the developer's
// $EDITOR, which must not happen inside a test run (see the note above), so tests
// replace it with a stub (stubExternalEditorRunner). The package's tests do not
// run in parallel, so a swap cannot race.
var externalEditorRunner = func(command *exec.Cmd) error { return command.Run() }

// stopForExternalEditor leaves the transcript in terminal scrollback while the
// external editor owns the terminal (pi v1.11.0 68caa28ec
// modes/interactive/external-editor.ts stopForExternalEditor).
func stopForExternalEditor(ui tui.TUI) {
	if TuiMode(ui) == "regular" {
		ui.Stop(tui.TuiStopOptions{})
		return
	}

	// Without a viewport height the fullscreen layout gives the transcript just
	// one row. Render the same children directly, clearing the previous dump on
	// repeated launches.
	ui.Stop(tui.TuiStopOptions{PreserveScreen: true})
	transcript := tui.NewMainScreen(ui.GetTerminal(), ui.GetShowHardwareCursor(), "")
	for _, child := range ui.RawChildren() {
		transcript.AddChild(child)
	}
	transcript.RenderNow(true)
	transcript.Stop(tui.TuiStopOptions{})
}

// EditInExternalEditor runs $EDITOR (or the configured command) on a temporary
// prompt file and returns the edited content.
func EditInExternalEditor(options ExternalEditorOptions) ExternalEditorResult {
	directory, err := os.MkdirTemp("", "pi-editor-")
	if err != nil {
		return ExternalEditorResult{Status: "failed", Message: "Failed to open external editor: " + err.Error()}
	}
	filePath := filepath.Join(directory, "prompt.md")
	defer func() {
		_ = os.RemoveAll(directory)
	}()

	if err := os.WriteFile(filePath, []byte(options.Content), 0o666); err != nil {
		return ExternalEditorResult{Status: "failed", Message: "Failed to open external editor: " + err.Error()}
	}
	_, _ = os.Stdout.WriteString("Launching external editor: " + options.Command +
		"\nPi will resume when the editor exits.\n")

	parts := strings.Split(options.Command, " ")
	editor := parts[0]
	args := append(append([]string(nil), parts[1:]...), filePath)
	if editor == "" {
		return ExternalEditorResult{Status: "failed", Message: "Failed to launch external editor: " + options.Command}
	}

	command := exec.Command(editor, args...)
	command.Stdin = os.Stdin
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	if runtime.GOOS == "windows" {
		// Upstream spawns through a shell on Windows.
		command = exec.Command("cmd", "/c", options.Command, filePath)
		command.Stdin = os.Stdin
		command.Stdout = os.Stdout
		command.Stderr = os.Stderr
	}
	if err := externalEditorRunner(command); err != nil {
		return ExternalEditorResult{Status: "failed", Message: externalEditorFailureMessage(err, options.Command)}
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		return ExternalEditorResult{Status: "failed", Message: "Failed to read the edited prompt: " + err.Error()}
	}
	content := strings.TrimSuffix(stripBOMString(coding.DecodeUTF8WithReplacement(data)), "\n")
	return ExternalEditorResult{Status: "complete", Content: content}
}

// externalEditorFailureMessage matches upstream's launch/exit messages.
func externalEditorFailureMessage(err error, command string) string {
	if exitError, ok := errors.AsType[*exec.ExitError](err); ok {
		if code := exitError.ExitCode(); code >= 0 {
			return fmt.Sprintf("External editor exited with code %d; prompt unchanged", code)
		}
		if status, ok := exitError.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return fmt.Sprintf("External editor exited with %s; prompt unchanged", coding.ProcessSignalName(status.Signal()))
		}
		return "External editor exited unexpectedly; prompt unchanged"
	}
	return "Failed to launch external editor: " + command
}

func stripBOMString(value string) string {
	return strings.TrimPrefix(value, "\uFEFF")
}
