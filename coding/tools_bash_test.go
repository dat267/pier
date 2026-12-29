package coding

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// Bash tool tests keyed to upstream semantics (bash.ts): output truncation
// with full-output temp file, exit codes, signal terminations (128+N),
// timeouts, and aborts.

// output-accumulator.ts flushes incomplete UTF-8 through TextDecoder at finish.
func TestOutputAccumulatorReplacesIncompleteFinalUTF8(t *testing.T) {
	accumulator := NewOutputAccumulator(100, 100, "")
	if err := accumulator.Append([]byte{0xe2, 0x82}); err != nil {
		t.Fatal(err)
	}
	accumulator.Finish()
	got := accumulator.Snapshot(false)
	if got.Content != "\uFFFD" || got.Truncation.TotalBytes != 3 {
		t.Fatalf("final incomplete UTF-8 = %q, %d bytes; want replacement rune, 3 bytes", got.Content, got.Truncation.TotalBytes)
	}
}

// output-accumulator.ts uses TextDecoder's default BOM handling across streamed chunks.
func TestOutputAccumulatorStripsInitialUTF8BOM(t *testing.T) {
	accumulator := NewOutputAccumulator(100, 100, "")
	if err := accumulator.Append([]byte{0xef}); err != nil {
		t.Fatal(err)
	}
	if err := accumulator.Append([]byte{0xbb, 0xbf, 'A'}); err != nil {
		t.Fatal(err)
	}
	accumulator.Finish()
	if got := accumulator.Snapshot(false).Content; got != "A" {
		t.Fatalf("initial BOM output = %q; want A", got)
	}
}

func TestOutputAccumulatorPreservesNonInitialUTF8BOM(t *testing.T) {
	accumulator := NewOutputAccumulator(100, 100, "")
	if err := accumulator.Append([]byte{'A', 0xef, 0xbb, 0xbf}); err != nil {
		t.Fatal(err)
	}
	accumulator.Finish()
	if got := accumulator.Snapshot(false).Content; got != "A\uFEFF" {
		t.Fatalf("non-initial BOM output = %q; want A followed by BOM", got)
	}
}

// output-accumulator.ts uses WHATWG TextDecoder replacement semantics for invalid byte subsequences.
func TestOutputAccumulatorMatchesTextDecoderMalformedUTF8(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"invalid byte", []byte{0xff}, "\uFFFD"},
		{"invalid lead pair", []byte{0xc0, 0xaf}, "\uFFFD\uFFFD"},
		{"bad continuation", []byte{0xe2, 0x28, 0xa1}, "\uFFFD(\uFFFD"},
		{"bad continuation after prefix", []byte{0xf0, 0x9f, 0x41, 0x80}, "\uFFFDA\uFFFD"},
		{"overlong sequence", []byte{0xe0, 0x80, 0x80}, "\uFFFD\uFFFD\uFFFD"},
	}
	for _, testCase := range cases {
		for split := 0; split <= len(testCase.data); split++ {
			accumulator := NewOutputAccumulator(100, 100, "")
			if err := accumulator.Append(testCase.data[:split]); err != nil {
				t.Fatal(err)
			}
			if err := accumulator.Append(testCase.data[split:]); err != nil {
				t.Fatal(err)
			}
			accumulator.Finish()
			if got := accumulator.Snapshot(false).Content; got != testCase.want {
				t.Errorf("%s split %d: got %q; want %q", testCase.name, split, got, testCase.want)
			}
		}
	}
}

func TestOutputAccumulatorDecodesSplitUTF8Sequence(t *testing.T) {
	accumulator := NewOutputAccumulator(100, 100, "")
	if err := accumulator.Append([]byte{0xe2}); err != nil {
		t.Fatal(err)
	}
	if got := accumulator.Snapshot(false).Content; got != "" {
		t.Fatalf("incomplete prefix exposed before continuation: %q", got)
	}
	if err := accumulator.Append([]byte{0x82, 0xac}); err != nil {
		t.Fatal(err)
	}
	accumulator.Finish()
	got := accumulator.Snapshot(false)
	if got.Content != "€" || got.Truncation.TotalBytes != 3 {
		t.Fatalf("split UTF-8 = %q, %d bytes; want euro sign, 3 bytes", got.Content, got.Truncation.TotalBytes)
	}
}

func TestOutputAccumulatorReplacesIncompleteUTF8BeforeInvalidContinuation(t *testing.T) {
	accumulator := NewOutputAccumulator(100, 100, "")
	if err := accumulator.Append([]byte{0xe2, 0x82}); err != nil {
		t.Fatal(err)
	}
	if err := accumulator.Append([]byte{'A'}); err != nil {
		t.Fatal(err)
	}
	accumulator.Finish()
	if got := accumulator.Snapshot(false).Content; got != "\uFFFDA" {
		t.Fatalf("malformed UTF-8 = %q; want replacement rune then A", got)
	}
}

func bashResultText(t *testing.T, result agent.AgentToolResult, wantError bool) string {
	t.Helper()
	if result.IsError != wantError {
		t.Fatalf("IsError = %v, want %v; result = %+v", result.IsError, wantError, result)
	}
	if len(result.Content) != 1 {
		t.Fatalf("content = %+v, want exactly one block", result.Content)
	}
	text, ok := result.Content[0].(ai.TextContent)
	if !ok {
		t.Fatalf("content[0] = %T, want ai.TextContent", result.Content[0])
	}
	return text.Text
}

func TestBashSimpleOutput(t *testing.T) {
	dir := t.TempDir()
	tool := CreateBashTool(dir, nil)
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"echo hello"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Untruncated output passes through raw (trailing newline included).
	if text := bashResultText(t, result, false); text != "hello\n" {
		t.Fatalf("text = %q, want raw output with its trailing newline", text)
	}
}

func TestBashStdoutAndStderr(t *testing.T) {
	dir := t.TempDir()
	tool := CreateBashTool(dir, nil)
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"echo out; echo err 1>&2"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	text := bashResultText(t, result, false)
	if !strings.Contains(text, "out") || !strings.Contains(text, "err") {
		t.Fatalf("text = %q", text)
	}
}

// pi v1.4.0 (4a080252), utils/child-process.ts starts its stdio idle grace
// only after the direct child exits, preserving output from a descendant that
// continues writing after its parent shell exits.
func TestBashCapturesOutputWrittenAfterShellExit(t *testing.T) {
	requirePosixShell(t)
	dir := t.TempDir()
	tool := CreateBashTool(dir, nil)
	// The descendant writes 50ms after the shell exits, which is the relationship
	// the grace window is about; the absolute times only have to exceed process
	// startup.
	command := `(touch ready; sleep 0.2; printf late) & while [ ! -f ready ]; do sleep 0.01; done; sleep 0.15; exit 0`
	params, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	result, err := tool.Execute(context.Background(), "c", params, nil)
	if err != nil {
		t.Fatal(err)
	}
	if text := bashResultText(t, result, false); text != "late" {
		t.Fatalf("output = %q, want descendant output written after shell exit", text)
	}
}

// ExecuteBash also preserves descendant output arriving during the post-exit grace.
func TestExecuteBashCapturesOutputWrittenAfterShellExit(t *testing.T) {
	requirePosixShell(t)
	dir := t.TempDir()
	// The descendant writes 50ms after the shell exits, which is the relationship
	// the grace window is about; the absolute times only have to exceed process
	// startup.
	command := `(touch ready; sleep 0.2; printf late) & while [ ! -f ready ]; do sleep 0.01; done; sleep 0.15; exit 0`
	result, err := ExecuteBash(context.Background(), command, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "late" {
		t.Fatalf("output = %q, want descendant output written after shell exit", result.Output)
	}
}

// D178: the session executor closes its read pipes on cancellation, even when
// an escaped descendant continues writing to them.
func TestExecuteBashAbortDoesNotWaitForDetachedWriter(t *testing.T) {
	requirePosixShell(t)
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("requires setsid to detach the writer")
	}
	ctx, watchdog := context.WithTimeout(context.Background(), 3*time.Second)
	defer watchdog()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cancelledAt := make(chan time.Time, 1)
	result, err := ExecuteBash(ctx, "setsid sh -c 'for i in $(seq 1 40); do echo tick; sleep 0.05; done' & echo started; sleep 15", t.TempDir(), &BashExecutorOptions{
		Signal: ctx.Done(),
		OnChunk: func(chunk string) {
			if strings.Contains(chunk, "tick") {
				select {
				case cancelledAt <- time.Now():
				default:
				}
				cancel()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Cancelled {
		t.Fatal("result was not marked cancelled")
	}
	select {
	case at := <-cancelledAt:
		if elapsed := time.Since(at); elapsed > time.Second {
			t.Fatalf("abort took %v after cancellation while a detached writer held the pipe", elapsed)
		}
	default:
		t.Fatal("command did not emit the cancellation trigger")
	}
}

// bash.ts returns { isError: true } with the formatted output and truncation
// details for a non-zero exit; only aborts and timeouts throw. The port
// returned a Go error, which the loop turns into a bare result and drops the
// details.
func TestBashNonZeroExitIsErrorResult(t *testing.T) {
	dir := t.TempDir()
	tool := CreateBashTool(dir, nil)
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"echo before; exit 3"}`), nil)
	if err != nil {
		t.Fatalf("err = %v; want an isError result", err)
	}
	if text := bashResultText(t, result, true); text != "before\n\n\nCommand exited with code 3" {
		t.Fatalf("text = %q", text)
	}
}

// formatOutput defaults emptyText to "(no output)"; the port passed "" on the
// non-zero exit path, dropping the placeholder.
func TestBashNonZeroExitKeepsNoOutputPlaceholder(t *testing.T) {
	dir := t.TempDir()
	tool := CreateBashTool(dir, nil)
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"exit 3"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if text := bashResultText(t, result, true); text != "(no output)\n\nCommand exited with code 3" {
		t.Fatalf("text = %q; want the (no output) placeholder", text)
	}
}

// Only aborts and timeouts lose the output details; a non-zero exit keeps them.
func TestBashNonZeroExitKeepsTruncationDetails(t *testing.T) {
	requirePosixShell(t)
	t.Setenv("TMPDIR", t.TempDir())
	dir := t.TempDir()
	tool := CreateBashTool(dir, nil)
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"head -c 60000 /dev/zero | tr '\\0' a; exit 7"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if text := bashResultText(t, result, true); text == "" {
		t.Fatal("truncated nonzero-exit result had no output text")
	}
	var details BashToolDetails
	if err := json.Unmarshal(result.Details, &details); err != nil {
		t.Fatalf("decode details %s: %v", result.Details, err)
	}
	if details.Truncation == nil || !details.Truncation.Truncated || details.FullOutputPath == nil {
		t.Fatalf("details = %s; want truncation + fullOutputPath", result.Details)
	}
	if _, err := os.Stat(*details.FullOutputPath); err != nil {
		t.Fatalf("full output file %q: %v", *details.FullOutputPath, err)
	}
}

// requirePosixShell skips when the resolved shell cannot run a POSIX command.
// The tests below assert POSIX semantics (128+N signal codes, `env | grep | wc`
// pipelines). A Windows machine without Git for Windows resolves bash from
// PATH, which may be the WSL launcher stub.
func requirePosixShell(t *testing.T) {
	t.Helper()
	config, err := GetShellConfig("")
	if err != nil {
		t.Skipf("no shell available: %v", err)
	}
	out, err := exec.Command(config.Shell, "-c", "echo posix-probe").Output()
	if err != nil || !strings.Contains(string(out), "posix-probe") {
		t.Skipf("%s does not run POSIX shell commands", config.Shell)
	}
}

// requireShellEnvInjection also requires the shell to receive the child
// environment. Reaching bash through the WSL launcher does not: it runs `echo`
// and friends, but drops cmd.Env, so the exposure assertions below cannot hold
// there (verified by hand: even a plain variable does not arrive).
func requireShellEnvInjection(t *testing.T) {
	t.Helper()
	requirePosixShell(t)
	config, err := GetShellConfig("")
	if err != nil {
		t.Skipf("no shell available: %v", err)
	}
	command := exec.Command(config.Shell, "-c", "echo env-probe=$PIER_SHELL_PROBE")
	command.Env = append(os.Environ(), "PIER_SHELL_PROBE=1")
	out, err := command.Output()
	if err != nil || !strings.Contains(string(out), "env-probe=1") {
		t.Skipf("%s does not receive the child environment", config.Shell)
	}
}

func TestBashSignalKillIsNotSuccess(t *testing.T) {
	requirePosixShell(t)
	// A signal-terminated command must report failure (isError), never success.
	dir := t.TempDir()
	tool := CreateBashTool(dir, nil)
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"kill -TERM $$"}`), nil)
	if err != nil {
		t.Fatalf("err = %v; want an isError result", err)
	}
	text := bashResultText(t, result, true)
	// 128+N needs a wait status that carries the signal. Windows has none: the
	// WSL launcher surfaces the raw code (15) instead, so only assert it where
	// the status reports the signal.
	if runtime.GOOS != "windows" && !strings.Contains(text, "143") {
		t.Fatalf("expected 128+15=143, text = %q", text)
	}
}

func TestBashTruncationKeepsTail(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir := t.TempDir()
	tool := CreateBashTool(dir, nil)
	// 3000 lines → tail-truncated to the last 2000 with the notice.
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"seq 1 3000"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	text := bashResultText(t, result, false)
	if !strings.Contains(text, "[Showing lines 1001-3000 of 3000. Full output:") {
		t.Fatalf("notice missing: %q", text)
	}
	// The tail content is the END of the output.
	if !strings.Contains(text, "\n3000") {
		t.Fatal("tail content missing")
	}
	// Details carry the truncation and full-output path.
	var details BashToolDetails
	if err := json.Unmarshal(result.Details, &details); err != nil {
		t.Fatalf("decode details %s: %v", result.Details, err)
	}
	if details.Truncation == nil || !details.Truncation.Truncated || details.FullOutputPath == nil {
		t.Fatalf("details = %s", result.Details)
	}
	// The temp file holds the FULL output.
	full := readFileBytes(t, *details.FullOutputPath)
	if !strings.Contains(string(full), "\n1\n") && !strings.HasPrefix(string(full), "1\n") {
		t.Fatalf("full output missing head: %q", full[:min(20, len(full))])
	}
}

func TestResolveTimeoutSecondsRejectsNonFiniteValues(t *testing.T) {
	for _, timeout := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := ResolveTimeoutSeconds(timeout); err == nil || err.Error() != "Invalid timeout: must be a finite number of seconds" {
			t.Errorf("ResolveTimeoutSeconds(%v) error = %v", timeout, err)
		}
	}
}

func TestResolveTimeoutSecondsReportsFractionalMaximum(t *testing.T) {
	_, err := ResolveTimeoutSeconds(2147483.648)
	if err == nil || err.Error() != "Invalid timeout: maximum is 2147483.647 seconds" {
		t.Fatalf("error = %v", err)
	}
}

func TestBashTimeout(t *testing.T) {
	requirePosixShell(t)
	dir := t.TempDir()
	tool := CreateBashTool(dir, nil)
	start := time.Now()
	// A fifth of a second, not a whole one: the timeout must fire against a
	// command that cannot finish, and bashTimeoutMessage's whole-second wording is
	// pinned by TestBashTimeoutMessage. The margin only has to clear the shell's
	// own startup.
	_, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"echo partial; sleep 30","timeout":0.2}`), nil)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "Command timed out after 0.2 seconds") {
		t.Fatalf("err = %v", err)
	}
	// The partial output survives into the error.
	if !strings.Contains(err.Error(), "partial") {
		t.Fatalf("partial output missing: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("timeout not honored: %v", elapsed)
	}
}

// Reference: pi v1.5.2 (b4afdddf) core/tools/bash.ts: the timer callback sets
// timedOut and the awaited exec throws ShellTimeoutError whenever it fired,
// even when the shell itself exited first; the error then carries the shell's
// exit code and elapsed time because only its background processes kept the
// pipes open (#11613). The port consulted timedOut only on a failed wait, so an
// exited-zero shell reported success after its background process was killed,
// and the non-zero case dropped the shell-exit detail.
func TestBashTimeoutAfterTheShellExited(t *testing.T) {
	requirePosixShell(t)
	tool := CreateBashTool(t.TempDir(), nil)
	// The background loop writes within the 100 ms post-exit idle grace, so the
	// tool is still draining when the deadline fires. Both exit codes pin that
	// the timeout is reported and the shell's real result survives.
	for _, exit := range []string{"0", "7"} {
		command := "(for i in 1 2 3 4 5 6 7 8 9 10; do sleep 0.05; echo tick; done) & exit " + exit
		encoded, marshalErr := json.Marshal(command)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		_, err := tool.Execute(context.Background(), "c", json.RawMessage(fmt.Sprintf(`{"command":%s,"timeout":0.3}`, encoded)), nil)
		if err == nil || !strings.Contains(err.Error(), "Command timed out after 0.3 seconds") {
			t.Fatalf("exit %s: err = %v", exit, err)
		}
		if !strings.Contains(err.Error(), "The shell exited with code "+exit+" after ") ||
			!strings.Contains(err.Error(), "seconds, but background processes it started kept writing output until the timeout.") {
			t.Fatalf("exit %s: shell-exit detail missing: %v", exit, err)
		}
	}
	// A shell the deadline killed has no earlier exit to report.
	_, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"sleep 30","timeout":0.2}`), nil)
	if err == nil || strings.Contains(err.Error(), "The shell exited with code") {
		t.Fatalf("running shell timeout = %v", err)
	}
	// A command that exits in time still reports its exit code.
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"exit 7","timeout":5}`), nil)
	if err != nil {
		t.Fatalf("in-time exit err = %v", err)
	}
	if text := bashResultText(t, result, true); !strings.Contains(text, "Command exited with code 7") {
		t.Fatalf("in-time exit text = %q", text)
	}
}

// Reference: pi v1.12.0 (145f6b3a1) core/tools/bash.ts #11613 starts the
// shell's clock before the setup after spawn() and schedules the timeout with
// the remaining timeout, so slow setup cannot push the deadline past it.
func TestBashTimeoutDelayStartsAtSpawn(t *testing.T) {
	requirePosixShell(t)
	previousHook := shellSpawnSetupHook
	previousTimer := shellTimeoutAfterFunc
	t.Cleanup(func() {
		shellSpawnSetupHook = previousHook
		shellTimeoutAfterFunc = previousTimer
	})
	shellSpawnSetupHook = func(pid int) {
		time.Sleep(120 * time.Millisecond)
		previousHook(pid)
	}
	var captured time.Duration
	shellTimeoutAfterFunc = func(delay time.Duration, _ func()) *time.Timer {
		captured = delay
		return time.AfterFunc(time.Hour, func() {})
	}
	tool := CreateBashTool(t.TempDir(), nil)
	if _, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"exit 0","timeout":1}`), nil); err != nil {
		t.Fatal(err)
	}
	if captured > 970*time.Millisecond || captured < 500*time.Millisecond {
		t.Fatalf("timeout delay = %v, want about 1s minus the 120ms setup", captured)
	}
}

// D407: a call that names no timeout still ends, after the default one, with
// the output so far and a note that names the default. pi v1.5.0
// core/tools/bash.ts sets no timer when timeout is undefined.
func TestBashDefaultTimeoutEndsAHungCommand(t *testing.T) {
	requirePosixShell(t)
	if defaultBashTimeoutSeconds != 600 {
		t.Fatalf("default = %v", defaultBashTimeoutSeconds)
	}
	previous := defaultBashTimeoutSeconds
	defaultBashTimeoutSeconds = 0.3
	t.Cleanup(func() { defaultBashTimeoutSeconds = previous })
	tool := CreateBashTool(t.TempDir(), nil)
	start := time.Now()
	_, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"echo before-hang; sleep 30"}`), nil)
	if err == nil || !strings.Contains(err.Error(), "before-hang") ||
		!strings.Contains(err.Error(), "Command timed out after 0.3 seconds (the default timeout; pass a larger timeout if the command needs longer)") {
		t.Fatalf("err = %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the default timeout was not honored: %v", elapsed)
	}
	// An explicit timeout replaces the default and keeps upstream's message.
	_, err = tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"sleep 30","timeout":0.2}`), nil)
	if err == nil || !strings.HasSuffix(err.Error(), "Command timed out after 0.2 seconds") {
		t.Fatalf("explicit err = %v", err)
	}
	// A command that finishes in time is unaffected.
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"echo quick"}`), nil)
	if err != nil {
		t.Fatalf("quick err = %v", err)
	}
	if text := bashResultText(t, result, false); text != "quick\n" {
		t.Fatalf("quick text = %q", text)
	}
}

func TestBashAbort(t *testing.T) {
	dir := t.TempDir()
	tool := CreateBashTool(dir, nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	// Abort *after* the command has produced output, not after a fixed delay: the
	// assertion below is that an abort keeps the partial output, and cancelling on
	// a 100ms timer raced the shell's own start-up. On a loaded runner the abort
	// won that race and the test failed wanting "started" in output that had never
	// been echoed. The watchdog is a hang guard, not an expectation.
	started := make(chan struct{}, 1)
	onUpdate := func(result agent.AgentToolResult) {
		for _, content := range result.Content {
			if text, ok := content.(ai.TextContent); ok && strings.Contains(text.Text, "started") {
				select {
				case started <- struct{}{}:
				default:
				}
			}
		}
	}
	go func() {
		select {
		case <-started:
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
		cancel()
	}()
	start := time.Now()
	_, err := tool.Execute(ctx, "c", json.RawMessage(`{"command":"echo started; sleep 30"}`), onUpdate)
	if err == nil || !strings.Contains(err.Error(), "Command aborted") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "started") {
		t.Fatalf("partial output missing: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("abort not prompt")
	}
}

func TestBashWorkingDirectoryAndMissingCwd(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	tool := CreateBashTool(filepath.Join(dir, "sub"), nil)
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"pwd"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if text := bashResultText(t, result, false); text != filepath.Join(dir, "sub")+"\n" {
		t.Fatalf("pwd = %q, want %q", text, filepath.Join(dir, "sub")+"\n")
	}

	missing := CreateBashTool(filepath.Join(dir, "nope"), nil)
	if _, err := missing.Execute(context.Background(), "c", json.RawMessage(`{"command":"echo hi"}`), nil); err == nil ||
		!strings.Contains(err.Error(), "Working directory does not exist") {
		t.Fatalf("missing cwd err = %v", err)
	}
}

func TestBashSessionEnvStripped(t *testing.T) {
	requireShellEnvInjection(t)
	dir := t.TempDir()
	t.Setenv("PI_MODEL", "leak")
	tool := CreateBashTool(dir, nil)
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"env | grep '^PI_MODEL=' | wc -l"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if text := bashResultText(t, result, false); text != "0\n" {
		t.Fatalf("PI_MODEL leaked: %q, want 0 followed by a newline", text)
	}

	// Explicit session env exposure.
	exposing := CreateBashTool(dir, &BashToolOptions{SessionEnv: map[string]string{"PI_MODEL": "gpt-5"}})
	result, err = exposing.Execute(context.Background(), "c", json.RawMessage(`{"command":"echo $PI_MODEL"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if text := bashResultText(t, result, false); text != "gpt-5\n" {
		t.Fatalf("PI_MODEL = %q, want gpt-5 followed by a newline", text)
	}
}

// detachedWriterCommand returns the shell config and command for
// TestBashAbortDetachedWriter: a command whose shell stays alive while a
// descendant, deliberately outside the shell's tree, keeps writing to the
// inherited stdout.
func detachedWriterCommand() (ShellToolConfig, string) {
	if runtime.GOOS == "windows" {
		config := ShellToolConfig{
			Name:           "cmd",
			Label:          "cmd",
			ShellName:      "cmd",
			TempFilePrefix: "pi-cmd",
			ResolveShell: func(string) (ShellConfig, error) {
				return ShellConfig{Shell: "cmd.exe", Args: []string{"/c"}}, nil
			},
		}
		// `start /b` leaves the writer orphaned, because the child cmd.exe that
		// would be its parent exits at once: taskkill /T walks a live
		// parent-child tree, so it cannot reach the writer. The trailing quiet
		// ping keeps the shell alive, so the abort still has a pid to kill.
		return config, `start /b cmd /c start /b cmd /c ping -n 10 127.0.0.1 & echo started & ping -n 10 127.0.0.1 >nul`
	}
	// `setsid` moves the writer into its own process group, out of reach of
	// the group kill, so only closing the readers can end the drain. On a host
	// without setsid the writer never starts and the test only stops
	// discriminating, it does not fail.
	return BashShellToolConfig, `setsid sh -c 'for i in $(seq 1 200); do echo tick; sleep 0.05; done' & echo started; sleep 15`
}

// TestBashAbortDetachedWriter pins D178: an abort must return even while a
// descendant that escaped the tree holds the output pipe open. Upstream waits
// for the stdio streams to close, which such a writer can prevent forever.
func TestBashAbortDetachedWriter(t *testing.T) {
	if runtime.GOOS != "windows" {
		requirePosixShell(t)
	}
	config, command := detachedWriterCommand()
	tool := CreateShellTool(t.TempDir(), config, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{}, 1)
	onUpdate := func(result agent.AgentToolResult) {
		for _, content := range result.Content {
			if text, ok := content.(ai.TextContent); ok && strings.Contains(text.Text, "started") {
				select {
				case started <- struct{}{}:
				default:
				}
			}
		}
	}
	cancelledAt := make(chan time.Time, 1)
	go func() {
		select {
		case <-started:
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
		cancel()
		cancelledAt <- time.Now()
	}()

	_, err := tool.Execute(ctx, "c", json.RawMessage(fmt.Sprintf(`{"command":%s}`, strconv.Quote(command))), onUpdate)
	returnedAt := time.Now()
	if err == nil || !strings.Contains(err.Error(), "Command aborted") {
		t.Fatalf("err = %v", err)
	}
	var at time.Time
	select {
	case at = <-cancelledAt:
	case <-time.After(2 * time.Second):
		t.Fatal("the cancellation goroutine did not report its timestamp")
	}
	if after := returnedAt.Sub(at); after > 3*time.Second {
		t.Fatalf("abort took %v after cancelling: a detached writer held the output pipe", after)
	}
}

// Streamed bash updates are emitted synchronously in snapshot order, as
// upstream does (bash.ts emitOutputUpdate calls onUpdate inline). The port
// spawned one goroutine per update, so the sink could be re-entered and updates
// could arrive out of order.
func TestBashStreamedUpdatesAreSerializedInOrder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses printf and fractional sleep from a POSIX shell")
	}
	dir := t.TempDir()
	tool := CreateBashTool(dir, nil)

	var mu sync.Mutex
	var lengths []int
	call := 0
	slept := false
	active := 0
	overlap := false
	badContent := false
	onUpdate := func(result agent.AgentToolResult) {
		mu.Lock()
		call++
		mine := call
		active++
		if active > 1 {
			overlap = true
		}
		text := ""
		if result.IsError || len(result.Content) > 1 {
			badContent = true
		} else if len(result.Content) == 1 {
			if textContent, ok := result.Content[0].(ai.TextContent); ok {
				text = textContent.Text
			} else {
				badContent = true
			}
		}
		lengths = append(lengths, len(text))
		hold := !slept && mine > 1 && len(text) > 0
		if hold {
			// The first non-empty emit holds the sink long enough for the next
			// chunk to be read, which is where a per-update goroutine re-enters
			// the sink.
			slept = true
		}
		mu.Unlock()
		if hold {
			time.Sleep(250 * time.Millisecond)
		}
		mu.Lock()
		active--
		mu.Unlock()
	}

	if _, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"printf a; sleep 0.15; printf b"}`), onUpdate); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if badContent {
		t.Fatalf("streamed update was not one non-error text block: %v", lengths)
	}
	if overlap {
		t.Fatalf("streamed updates re-entered the sink: %v", lengths)
	}
	if len(lengths) < 2 {
		t.Fatalf("updates = %v; want the throttled follow-up emit", lengths)
	}
	for i := 1; i < len(lengths); i++ {
		if lengths[i] < lengths[i-1] {
			t.Fatalf("update sizes went backwards: %v", lengths)
		}
	}
}

// The streaming update carries fullOutputPath only when truncation spilled the
// output to a file (tools/bash.ts checks `snapshot.fullOutputPath`). A command
// whose output fits keeps the field out of the details entirely.
func TestBashStreamingUpdateOmitsAnEmptyFullOutputPath(t *testing.T) {
	dir := t.TempDir()
	var updates []string
	if _, err := CreateBashTool(dir, nil).Execute(context.Background(), "id", json.RawMessage(`{"command":"echo hi"}`), func(update agent.AgentToolResult) {
		updates = append(updates, string(update.Details))
	}); err != nil {
		t.Fatal(err)
	}
	if len(updates) == 0 {
		t.Fatal("no streaming update")
	}
	for _, raw := range updates {
		if raw == "" {
			continue
		}
		var decoded map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			t.Fatalf("decode details %s: %v", raw, err)
		}
		if decoded == nil {
			t.Fatalf("details = %s, want a JSON object", raw)
		}
		if _, present := decoded["fullOutputPath"]; present {
			t.Fatalf("details = %s, want no fullOutputPath for an untruncated command", raw)
		}
	}
}

// A short line followed by one over-long line must still show output: clipping
// the rolling tail leaves only the end of that line, getSnapshotText drops the
// partial first line and returns "", so snapshot falls back to the unclipped tail
// and truncateTail takes its partial-line path
// (core/tools/output-accumulator.ts snapshot, v1.6.0, #12092).
func TestBashSnapshotKeepsAnOverLongTailLine(t *testing.T) {
	accumulator := NewOutputAccumulator(DefaultMaxLines, DefaultMaxBytes, "pier-bash")
	if err := accumulator.Append([]byte("first line\n")); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", 219*1024)
	if err := accumulator.Append([]byte(long + "\n")); err != nil {
		t.Fatal(err)
	}
	snapshot := accumulator.Snapshot(false)
	if snapshot.Content == "" {
		t.Fatalf("snapshot content is empty; truncation=%+v", snapshot.Truncation)
	}
	if !snapshot.Truncation.Truncated {
		t.Fatal("the over-long output is not reported as truncated")
	}
	if !strings.HasSuffix(snapshot.Content, long[len(long)-1000:]) {
		t.Fatalf("snapshot does not keep the end of the long line: %d bytes", len(snapshot.Content))
	}
	if snapshot.Truncation.OutputLines == 0 {
		t.Fatal("snapshot reports zero output lines")
	}
}

// pi v1.10.0 23b38e60d core/agent-session.ts _buildRuntime passes the
// settings manager's shellCommandPrefix and shellPath to createAllToolDefinitions,
// and reload rebuilds the registry from the current settings. The session's
// built-in bash tool must use both.
func TestSessionBashToolUsesShellSettings(t *testing.T) {
	requirePosixShell(t)
	tempAgentDir(t)
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true,
		RefreshOnCreate:   new(false),
		Credentials:       newMemoryCredentialStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	settings := NewInMemorySettingsManager(&Settings{}, SettingsManagerCreateOptions{})
	prefix := "export PIER_PREFIX=from-settings"
	settings.SetShellCommandPrefix(&prefix)
	created, err := CreateAgentSession(context.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings,
		NoContextFiles: true, NoSkills: true, NoPromptTemplates: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer created.Session.Dispose()
	tool := created.Session.GetToolDefinition("bash")
	if tool == nil {
		t.Fatal("bash tool missing from session registry")
	}
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"printf '%s' \"$PIER_PREFIX\""}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if text := bashResultText(t, result, false); text != "from-settings" {
		t.Fatalf("prefix output = %q, want from-settings", text)
	}

	prefix = "export PIER_PREFIX=after-update"
	settings.SetShellCommandPrefix(&prefix)
	result, err = tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"printf '%s' \"$PIER_PREFIX\""}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if text := bashResultText(t, result, false); text != "after-update" {
		t.Fatalf("updated prefix output = %q, want after-update", text)
	}

	missing := filepath.Join(t.TempDir(), "missing-shell")
	settings.SetShellPath(&missing)
	if _, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"echo hi"}`), nil); err == nil ||
		!strings.Contains(err.Error(), "Custom shell path not found") {
		t.Fatalf("shellPath setting error = %v, want missing shell error", err)
	}
}

// pi v1.10.0 23b38e60d core/tools/bash.ts resolveSpawnContext exposes the
// current session's PI_SESSION_ID, PI_SESSION_FILE, PI_PROVIDER, PI_MODEL and
// PI_REASONING_LEVEL through the tool context. The build-in session bash tool
// receives no tool context in the Go port, so its session environment must be
// supplied from the live session.
func TestSessionBashToolExposesSessionEnvironment(t *testing.T) {
	requireShellEnvInjection(t)
	tempAgentDir(t)
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true,
		RefreshOnCreate:   new(false),
		Credentials:       newMemoryCredentialStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	settings := NewInMemorySettingsManager(&Settings{}, SettingsManagerCreateOptions{})
	model := &ai.Model{
		ID: "m", Name: "m", API: ai.APIAnthropicMessages, Provider: "anthropic",
		Reasoning: true, ContextWindow: 1000, MaxTokens: 100,
	}
	created, err := CreateAgentSession(context.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings,
		Model: model, ThinkingLevel: ai.ThinkHigh,
		NoContextFiles: true, NoSkills: true, NoPromptTemplates: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer created.Session.Dispose()
	session := created.Session
	if session.Model() == nil || session.Model().ID != "m" {
		t.Fatalf("session model = %+v, want m", session.Model())
	}
	if session.ThinkingLevel() != ai.ThinkHigh {
		t.Fatalf("thinking level = %q, want high", session.ThinkingLevel())
	}
	tool := session.GetToolDefinition("bash")
	if tool == nil {
		t.Fatal("bash tool missing")
	}
	result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"printf '%s|%s|%s|%s|%s' \"$PI_SESSION_ID\" \"$PI_SESSION_FILE\" \"$PI_PROVIDER\" \"$PI_MODEL\" \"$PI_REASONING_LEVEL\""}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := session.SessionID() + "|" + session.SessionFile() + "|anthropic|m|high"
	if text := bashResultText(t, result, false); text != want {
		t.Fatalf("session env = %q, want %q", text, want)
	}
}

// pi v1.10.0 23b38e60d core/tools/bash.ts createLocalShellOperations.exec
// validates the timeout, checks signal.aborted, and only then resolves the
// shell, checks the working directory and spawns. A pre-aborted call must fail
// with the tool's "Command aborted" error even when the cwd is missing, and
// must not run the command.
func TestBashPreAbortedContextDoesNotRunTheCommand(t *testing.T) {
	requirePosixShell(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	missingDir := filepath.Join(t.TempDir(), "gone")
	tool := CreateBashTool(missingDir, nil)
	if _, err := tool.Execute(ctx, "c", json.RawMessage(`{"command":"echo hi","timeout":0}`), nil); err == nil ||
		!strings.Contains(err.Error(), "Invalid timeout") {
		t.Fatalf("invalid timeout error = %v, want timeout validation first", err)
	}
	if _, err := tool.Execute(ctx, "c", json.RawMessage(`{"command":"echo hi"}`), nil); err == nil ||
		err.Error() != "Command aborted" {
		t.Fatalf("pre-aborted missing-cwd error = %v, want Command aborted", err)
	}

	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	normal := CreateBashTool(dir, nil)
	command := json.RawMessage(`{"command":"echo leaked; touch ran"}`)
	if _, err := normal.Execute(ctx, "c", command, nil); err == nil || err.Error() != "Command aborted" {
		t.Fatalf("pre-aborted output error = %v, want Command aborted", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("pre-aborted command ran: marker stat error = %v", err)
	}
}
