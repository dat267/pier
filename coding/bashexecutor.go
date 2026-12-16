package coding

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dat267/pier/ai"
)

// Port of core/bash-executor.ts: bash command execution with streaming output,
// cancellation, rolling buffers, and temp-file persistence for truncated
// output. Also ports the local shell operations from core/tools/bash.ts
// (createLocalShellOperations / createLocalBashOperations).

// BashOperations is the pluggable execution backend. Override it to delegate
// command execution to remote systems (for example SSH).
type BashOperations interface {
	// Exec runs command in cwd, streaming output through options.OnData.
	// Implementations should report signal terminations as 128+signal; a nil
	// exit code is treated as a failed command.
	Exec(ctx context.Context, command, cwd string, options BashExecOptions) (*int, error)
}

// BashExecOptions are per-call execution options.
type BashExecOptions struct {
	// OnData receives output chunks as they arrive.
	OnData func(data []byte)
	// Signal cancels the command when closed.
	Signal <-chan struct{}
	// Timeout is the optional command timeout.
	Timeout *time.Duration
	// Env overrides the child environment when non-nil.
	Env []string
}

// BashExecutorOptions configure ExecuteBashWithOperations.
type BashExecutorOptions struct {
	// OnChunk receives sanitized output chunks.
	OnChunk func(chunk string)
	// Signal cancels the command.
	Signal <-chan struct{}
}

// BashResult is the outcome of a bash execution.
type BashResult struct {
	// Output is the combined sanitized (possibly truncated) output.
	Output string
	// ExitCode is the process exit code; nil when killed or cancelled.
	ExitCode *int
	// Cancelled reports cancellation via the signal.
	Cancelled bool
	// Truncated reports whether the output exceeded the truncation threshold.
	Truncated bool
	// FullOutputPath is the temp file holding the full output, when written.
	FullOutputPath string
	// FullOutputError is why the full output could not be saved to a temp file,
	// set only when the output was truncated and saving failed (pi v1.7.0
	// BashResult.fullOutputError).
	FullOutputError string
	// DurationMS is the execution time. Port-only: the transcript shows it as
	// "Took" and the bash message persists it (D249).
	DurationMS *int64
}

// ExecuteBashWithOperations runs a bash command using custom operations (used
// for remote execution: SSH, containers, and so on).
func ExecuteBashWithOperations(ctx context.Context, command, cwd string, operations BashOperations, options *BashExecutorOptions) (BashResult, error) {
	if operations == nil {
		return BashResult{}, errors.New("bash operations are required")
	}
	if options == nil {
		options = &BashExecutorOptions{}
	}
	var outputChunks []string
	// outputUnits is the rolling buffer's JavaScript length (UTF-16 units).
	// bash-executor.ts compares `text.length` with DEFAULT_MAX_BYTES * 2, so
	// multibyte text must not consume two to four units per character.
	outputUnits := 0
	// discardedOutput records that the rolling buffer dropped a chunk, so the
	// result reports truncation even when the survivors fit the tail limit
	// (bash-executor.ts sets it in the same loop and ORs it into `truncated`).
	discardedOutput := false
	maxOutputBytes := DefaultMaxBytes * 2

	// rawBytes counts the bytes received from the child before sanitizing, the
	// way bash-executor.ts adds `data.length` to totalBytes in onData; the
	// full-output file starts once that raw count crosses DEFAULT_MAX_BYTES.
	rawBytes := 0

	var tempFilePath string
	var tempFile *os.File
	var tempErr error
	acceptingOutput := true
	pendingAnsi := ""
	decoder := utf8TextDecoder{atStart: true, stripBOM: true}
	// flushedChunks counts the leading outputChunks already written to the temp
	// file, so later writes append only the rest.
	flushedChunks := 0
	var mu sync.Mutex
	var callbackQueue []string
	callbackDraining := false

	// abandonTempFile discards a spill file that could not be written and
	// latches the failure, so the result names no path and a later attempt does
	// not leave an empty file in its place.
	abandonTempFile := func(failure error) {
		if tempErr == nil {
			tempErr = failure
		}
		if tempFile != nil {
			_ = tempFile.Close()
			tempFile = nil
		}
		if tempFilePath != "" {
			unregisterActiveTempOutput(tempFilePath)
			_ = os.Remove(tempFilePath)
			tempFilePath = ""
		}
	}

	ensureTempFile := func() error {
		if tempFilePath != "" {
			return nil
		}
		// Once the spill has failed the reference keeps the failed stream: its
		// writes are no-ops and the result reports the error, never a new file
		// that misses chunks the rolling buffer has already dropped.
		if tempErr != nil {
			return tempErr
		}
		id := tempFileID()
		tempFilePath = filepath.Join(os.TempDir(), fmt.Sprintf("pi-bash-%s.log", id))
		file, err := createActiveTempOutput(tempFilePath)
		if err != nil {
			// Latch the reason the way a write failure does: finish only reports a
			// spill it could not create through tempErr, and its call site cannot
			// return the error to the caller (D773).
			tempFilePath = ""
			if tempErr == nil {
				tempErr = err
			}
			return err
		}
		tempFile = file
		flushedChunks = 0
		// The buffered output is written here, as upstream's ensureTempFile does
		// (bash-executor.ts: the chunk loop after createOutputFileStream). The
		// tail truncation at the end of the run is the first reason to spill for a
		// command whose raw bytes never crossed the threshold, and a file created
		// without this write held nothing.
		for _, chunk := range outputChunks {
			if _, err := tempOutputWriteString(tempFile, chunk); err != nil {
				abandonTempFile(err)
				return err
			}
			flushedChunks++
		}
		// D161: bound the scratch this leaves behind (tempoutput.go).
		sweepTempOutputFiles(filepath.Dir(tempFilePath), tempFilePath, tempOutputBudgetBytes)
		return nil
	}

	appendOutput := func(rawText string) {
		// Sanitize: strip ANSI, replace binary garbage, normalize newlines.
		text := strings.ReplaceAll(SanitizeBinaryOutput(StripAnsi(rawText)), "\r", "")
		if text == "" {
			return
		}

		outputChunks = append(outputChunks, text)
		outputUnits += ai.JSLength(text)

		// Start writing to the temp file once the raw threshold is crossed.
		if tempFilePath == "" && rawBytes > DefaultMaxBytes {
			if err := ensureTempFile(); err != nil && tempErr == nil {
				tempErr = err
			}
		}
		if tempFile != nil {
			for _, chunk := range outputChunks[flushedChunks:] {
				if _, err := tempOutputWriteString(tempFile, chunk); err != nil {
					// The file holds only part of the output: discard it rather
					// than offer a truncated file as the full output.
					abandonTempFile(err)
					break
				}
				flushedChunks++
			}
		}

		// Keep a rolling buffer.
		for outputUnits > maxOutputBytes && len(outputChunks) > 1 {
			removed := outputChunks[0]
			outputChunks = outputChunks[1:]
			outputUnits -= ai.JSLength(removed)
			discardedOutput = true
			if flushedChunks > 0 {
				flushedChunks--
			}
		}

		// Queue callbacks in output order; user callbacks run after releasing mu.
		if options.OnChunk != nil {
			callbackQueue = append(callbackQueue, text)
		}
	}

	// One caller drains callbacks outside the state lock. Reentrant OnData calls
	// enqueue behind the active callback and return, avoiding lock re-entrancy.
	drainCallbacks := func() {
		mu.Lock()
		if callbackDraining {
			mu.Unlock()
			return
		}
		callbackDraining = true
		for len(callbackQueue) > 0 {
			chunk := callbackQueue[0]
			callbackQueue[0] = ""
			callbackQueue = callbackQueue[1:]
			callback := options.OnChunk
			mu.Unlock()
			callback(chunk)
			mu.Lock()
		}
		callbackDraining = false
		mu.Unlock()
	}

	onData := func(data []byte) {
		mu.Lock()
		// Output after the command ended (from processes it left running) is not
		// part of its result (bash-executor.ts acceptingOutput, pi v1.7.0).
		if !acceptingOutput {
			mu.Unlock()
			return
		}
		rawBytes += len(data)
		complete, pending := splitIncompleteAnsiSuffix(pendingAnsi + string(data))
		pendingAnsi = pending
		appendOutput(decoder.decode([]byte(complete), false))
		mu.Unlock()
		drainCallbacks()
	}

	flushPendingAnsi := func() {
		mu.Lock()
		if pendingAnsi != "" {
			appendOutput(decoder.decode([]byte(pendingAnsi), false))
			pendingAnsi = ""
		}
		appendOutput(decoder.decode(nil, true))
		mu.Unlock()
		drainCallbacks()
	}

	finishTempFile := func() {
		if tempFile != nil {
			_ = tempFile.Sync()
			_ = tempFile.Close()
			tempFile = nil
			unregisterActiveTempOutput(tempFilePath)
		}
	}

	// joinOutput folds the rolling buffer.
	joinOutput := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(outputChunks, "")
	}

	finish := func(cancelled bool, exitCode *int) BashResult {
		fullOutput := joinOutput()
		truncation := TruncateTail(fullOutput, TruncationOptions{})
		if truncation.Truncated && tempFilePath == "" && tempErr == nil {
			_ = ensureTempFile()
			finishTempFile()
		} else {
			finishTempFile()
		}
		output := fullOutput
		if truncation.Truncated {
			output = truncation.Content
		}
		code := exitCode
		if cancelled {
			code = nil
		}
		result := BashResult{
			Output:         output,
			ExitCode:       code,
			Cancelled:      cancelled,
			Truncated:      discardedOutput || truncation.Truncated,
			FullOutputPath: tempFilePath,
		}
		// A failed file is dropped: the result keeps the in-memory tail without a
		// path. The file opens on raw bytes, so it can fail for output that turns
		// out not to be truncated; nothing is missing then.
		if result.Truncated && tempFilePath == "" && tempErr != nil {
			result.FullOutputError = tempErr.Error()
		}
		return result
	}

	execOptions := BashExecOptions{OnData: onData, Signal: options.Signal}
	code, err := operations.Exec(ctx, command, cwd, execOptions)
	mu.Lock()
	acceptingOutput = false
	mu.Unlock()
	cancelled := signalClosed(options.Signal)
	if err != nil && !cancelled {
		finishTempFile()
		return BashResult{}, err
	}
	flushPendingAnsi()
	if err != nil {
		return finish(true, nil), nil
	}
	return finish(cancelled, code), nil
}

// ExecuteBash runs a bash command with the built-in local shell backend.
func ExecuteBash(ctx context.Context, command, cwd string, options *BashExecutorOptions) (BashResult, error) {
	return ExecuteBashWithOperations(ctx, command, cwd, CreateLocalBashOperations("", nil), options)
}

// LocalShellOptions configure the local shell operations.
type LocalShellOptions struct {
	// ShellName is used in the working-directory error message.
	ShellName string
	// ShellPath overrides the resolved shell.
	ShellPath string
	// Env overrides the child environment when non-nil.
	Env []string
	// Config, when non-nil, supplies the shell configuration directly.
	Config *ShellConfig
	// OnSpawn records the child pid for shutdown tracking.
	OnSpawn func(pid int)
	// OnExit releases the tracked child pid.
	OnExit func(pid int)
}

// trackedShellChildren holds the shell process groups a tool started and has not
// reaped yet (upstream utils/shell.ts trackedDetachedChildPids). Every shell is
// detached into its own group, so the leader pid is the group to kill. Shutdown
// sweeps this registry so a `!` command's background descendant cannot outlive
// pier and keep a port or a file open.
var trackedShellChildren = struct {
	mu   sync.Mutex
	pids map[int]bool
}{pids: map[int]bool{}}

// trackShellChild records a started shell's pid.
func trackShellChild(pid int) {
	if pid <= 0 {
		return
	}
	trackedShellChildren.mu.Lock()
	trackedShellChildren.pids[pid] = true
	trackedShellChildren.mu.Unlock()
}

// untrackShellChild releases a pid once its shell has been waited for.
func untrackShellChild(pid int) {
	if pid <= 0 {
		return
	}
	trackedShellChildren.mu.Lock()
	delete(trackedShellChildren.pids, pid)
	trackedShellChildren.mu.Unlock()
}

// TrackedShellChildCount reports how many started shells are still tracked (test
// and diagnostics helper).
func TrackedShellChildCount() int {
	trackedShellChildren.mu.Lock()
	defer trackedShellChildren.mu.Unlock()
	return len(trackedShellChildren.pids)
}

// KillTrackedShellChildren kills every tracked shell's process tree and empties
// the registry (upstream killTrackedDetachedChildren). Called on shutdown,
// emergency terminal exit and an uncaught crash: a tool's background descendant
// must not survive pier.
func KillTrackedShellChildren() {
	trackedShellChildren.mu.Lock()
	pids := make([]int, 0, len(trackedShellChildren.pids))
	for pid := range trackedShellChildren.pids {
		pids = append(pids, pid)
	}
	clear(trackedShellChildren.pids)
	trackedShellChildren.mu.Unlock()
	for _, pid := range pids {
		killProcessTreePlatform(pid)
	}
}

// CreateLocalBashOperations builds bash operations on pi's built-in local shell
// backend (upstream createLocalBashOperations).
func CreateLocalBashOperations(shellPath string, onSpawn func(pid int)) BashOperations {
	return CreateLocalShellOperations(LocalShellOptions{ShellName: "bash", ShellPath: shellPath, OnSpawn: onSpawn})
}

// CreateLocalShellOperations builds the shared local process execution used by
// the built-in shell tools (upstream createLocalShellOperations).
func CreateLocalShellOperations(options LocalShellOptions) BashOperations {
	return &localShellOperations{options: options}
}

type localShellOperations struct {
	options LocalShellOptions
}

func (o *localShellOperations) Exec(ctx context.Context, command, cwd string, execOptions BashExecOptions) (*int, error) {
	shellName := cmp.Or(o.options.ShellName, "bash")
	// Upstream resolves the timeout before anything else, so an invalid value
	// never runs the command and never depends on cancellation order.
	if execOptions.Timeout != nil {
		if _, err := ResolveTimeoutSeconds(execOptions.Timeout.Seconds()); err != nil {
			return nil, err
		}
	}
	if signalClosed(execOptions.Signal) {
		return nil, errors.New("aborted")
	}
	config := o.options.Config
	if config == nil {
		resolved, err := GetShellConfig(o.options.ShellPath)
		if err != nil {
			return nil, err
		}
		config = &resolved
	}
	if _, err := os.Stat(cwd); err != nil {
		return nil, fmt.Errorf("Working directory does not exist: %s\nCannot execute %s commands.", cwd, shellName)
	}

	baseEnv := o.options.Env
	// Upstream reads the per-call `options.env` and falls back to getShellEnv(),
	// so a caller's environment replaces the construction-time one.
	if execOptions.Env != nil {
		baseEnv = execOptions.Env
	}
	if baseEnv == nil {
		baseEnv = shellEnv(nil, true)
	}
	args, stdin, env := prepareShellCommand(*config, command, baseEnv)
	cmd := exec.Command(config.Shell, args...)
	cmd.Dir = cwd
	cmd.Env = env
	configureDetachedCommand(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if stdin != nil {
		pipe, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		go func() {
			_, _ = io.Copy(pipe, stdin)
			_ = pipe.Close()
		}()
	}

	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if cmd.Process != nil {
		trackShellChild(cmd.Process.Pid)
		if o.options.OnSpawn != nil {
			o.options.OnSpawn(cmd.Process.Pid)
		}
	}
	defer func() {
		if cmd.Process != nil {
			untrackShellChild(cmd.Process.Pid)
		}
		if cmd.Process != nil && o.options.OnExit != nil {
			o.options.OnExit(cmd.Process.Pid)
		}
	}()

	var timedOut atomic.Bool
	var timeoutTimer *time.Timer
	var gate killGate
	var killOnce sync.Once
	var closeOnce sync.Once
	closeOutput := func() {
		closeOnce.Do(func() {
			_ = stdout.Close()
			_ = stderr.Close()
		})
	}
	killTree := func() {
		killOnce.Do(func() {
			if cmd.Process != nil {
				KillProcessTree(cmd.Process.Pid)
			}
			closeOutput()
		})
	}

	// Stream stdout and stderr. Activity is reported so the post-exit drain can
	// distinguish a quiet inherited handle from one still being written.
	streamWG := &sync.WaitGroup{}
	activity := make(chan struct{}, 1)
	started := make(chan struct{}, 2)
	stream := func(reader interface{ Read([]byte) (int, error) }) {
		streamWG.Go(func() {
			buffer := make([]byte, 32*1024)
			started <- struct{}{}
			for {
				read, err := reader.Read(buffer)
				if read > 0 {
					select {
					case activity <- struct{}{}:
					default:
					}
					if execOptions.OnData != nil {
						chunk := make([]byte, read)
						copy(chunk, buffer[:read])
						execOptions.OnData(chunk)
					}
				}
				if err != nil {
					return
				}
			}
		})
	}
	stream(stdout)
	stream(stderr)

	// Cancel the command when the signal fires.
	stopAbort := make(chan struct{})
	if execOptions.Signal != nil || ctx != nil {
		go func() {
			select {
			case <-stopAbort:
			case <-execOptions.Signal:
				gate.runKill(killTree)
			case <-ctx.Done():
				gate.runKill(killTree)
			}
		}()
	}
	if execOptions.Timeout != nil && *execOptions.Timeout > 0 {
		timeoutTimer = time.AfterFunc(*execOptions.Timeout, func() {
			gate.runKill(func() {
				timedOut.Store(true)
				killTree()
			})
		})
	}

	// Observe direct-child exit before starting the output idle grace. This
	// preserves late writes from descendants while cancellation still closes
	// the readers to release a detached writer promptly.
	waitErr := waitForProcessAndPipeDrain(cmd, streamWG, activity, started, closeOutput, nil)
	// The child is reaped here: a kill that fires later must not run, and a
	// timeout recorded before this point is what the result reports.
	gate.finish()
	close(stopAbort)
	if timeoutTimer != nil {
		timeoutTimer.Stop()
	}

	if signalClosed(execOptions.Signal) || (ctx != nil && ctx.Err() != nil) {
		return nil, errors.New("aborted")
	}
	if timedOut.Load() {
		return nil, fmt.Errorf("timeout:%s", formatTimeout(execOptions.Timeout))
	}

	exitCode := 0
	if waitErr != nil {
		if exitError, ok := errors.AsType[*exec.ExitError](waitErr); ok {
			exitCode = exitError.ExitCode()
			if exitCode < 0 {
				// A signal-killed shell has no exit code; use the standard
				// shell convention so callers do not mistake the termination
				// for a successful command.
				exitCode = 128 + signalNumber(exitError)
			}
		} else {
			return nil, waitErr
		}
	}
	return &exitCode, nil
}

// signalNumber maps a wait status to the conventional shell signal number.
func signalNumber(exitError *exec.ExitError) int {
	if status, ok := exitError.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return int(status.Signal())
	}
	return 15
}

// formatTimeout renders the "timeout:<seconds>" suffix of the timeout error.
// The reference carries the caller's seconds value through the error
// (`timeout:${timeout}`), so the unit is seconds, not milliseconds.
func formatTimeout(timeout *time.Duration) string {
	if timeout == nil {
		return ""
	}
	return ai.JSNumberToString(timeout.Seconds())
}

// killGate serializes timeout and abort kills with the wait's completion. A
// timer or abort that fires after the child was reaped must not signal the
// group (whose pid can be reused) and must not turn a completed command into a
// timeout.
type killGate struct {
	mu       sync.Mutex
	finished bool
}

// runKill runs kill unless the wait already finished.
func (g *killGate) runKill(kill func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.finished {
		return
	}
	kill()
}

// finish closes the gate and waits for a kill already in flight.
func (g *killGate) finish() {
	g.mu.Lock()
	g.finished = true
	g.mu.Unlock()
}

// signalClosed reports whether a cancel channel is already closed.
func signalClosed(signal <-chan struct{}) bool {
	if signal == nil {
		return false
	}
	select {
	case <-signal:
		return true
	default:
		return false
	}
}

// tempFileID returns a random hex identifier for temp file names.
func tempFileID() string {
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		// Fall back to the clock; uniqueness matters more than secrecy here.
		value := uint64(time.Now().UnixNano())
		for index := range random {
			random[index] = byte(value >> (8 * index))
		}
	}
	return hex.EncodeToString(random)
}

// tempOutputWriteString appends a chunk to the full-output temp file; tests
// replace it to exercise a failing disk (ENOSPC) without one.
var tempOutputWriteString = func(file *os.File, text string) (int, error) {
	return file.WriteString(text)
}

// exitStdioGraceMS is upstream's post-exit stdio grace window.
const exitStdioGraceMS = 100

// waitForPipeDrain waits for the output pipes to finish, but gives up after a
// short idle grace so an inherited handle held open by a detached descendant
// cannot hang the caller (port of waitForChildProcess). The idle window only
// starts once both readers have actually read, so a slow schedule cannot
// discard output that is already buffered. onExit, when set, observes the
// direct child's exit before the drain starts; the timeout path uses it to tell
// a shell that exited before the deadline from one the deadline killed.
func waitForProcessAndPipeDrain(
	cmd *exec.Cmd,
	streams *sync.WaitGroup,
	activity <-chan struct{},
	started <-chan struct{},
	closeOutput func(),
	onExit func(time.Time),
) error {
	state, err := cmd.Process.Wait()
	cmd.ProcessState = state
	if onExit != nil {
		onExit(time.Now())
	}
	if err == nil && state != nil && !state.Success() {
		err = &exec.ExitError{ProcessState: state}
	}
	waitForPipeDrain(streams, activity, started)
	closeOutput()
	streams.Wait()
	return err
}

func waitForPipeDrain(streams *sync.WaitGroup, activity <-chan struct{}, started <-chan struct{}) {
	done := make(chan struct{})
	go func() {
		streams.Wait()
		close(done)
	}()
	// Wait for both readers to start. They signal before their first Read, so
	// this cannot hang: it only waits out goroutine scheduling. The idle window
	// below then measures silence from the pipes themselves.
	starts := 0
	for starts < 2 {
		select {
		case <-started:
			starts++
		case <-done:
			return
		}
	}
	timer := time.NewTimer(exitStdioGraceMS * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-done:
			return
		case <-activity:
			// Output still arriving: defer finalizing so the tail is not lost.
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(exitStdioGraceMS * time.Millisecond)
		case <-timer.C:
			return
		}
	}
}
