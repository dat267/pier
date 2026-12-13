package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/jsnum"
	"github.com/dat267/pier/mcp/protocol"
	"golang.org/x/text/encoding/unicode"
)

// Stdio transport tuning (upstream stdio.ts).
var stdioStartProcess = func(command *exec.Cmd) error { return command.Start() }

const (
	defaultMaxStderrBytes = 64 * 1024
	defaultCloseTimeoutMs = 2000
	// StdinCloseGraceMs is how long a server gets to exit on its own after
	// stdin closes, before it is sent SIGTERM.
	StdinCloseGraceMs = 500
)

// StdioTransportOptions configures a StdioTransport (upstream
// StdioTransportOptions).
type StdioTransportOptions struct {
	Command string
	Args    []string
	Cwd     string
	Env     map[string]string
	// InheritEnv is nil or true to run the server with this process's
	// environment plus Env; false uses only Env.
	InheritEnv      *bool
	Stderr          string // "pipe" (default) or "inherit"
	OnStderr        func(chunk string)
	MaxMessageBytes int64
	// MaxMessageBytesSet distinguishes an explicit zero limit from defaulting.
	MaxMessageBytesSet bool
	MaxStderrBytes     int64
	// MaxStderrBytesSet distinguishes explicit zero (no truncation) from defaulting.
	MaxStderrBytesSet bool
	// CloseTimeoutMs is how long the server gets after SIGTERM before
	// SIGKILL. Default: 2000.
	CloseTimeoutMs int64
	// CloseTimeoutMsSet distinguishes an explicit zero from the default.
	CloseTimeoutMsSet bool
}

// StdioTransport runs a newline-delimited MCP server as a child process
// (upstream StdioTransport). The server runs in its own process group on
// POSIX systems, so closing the transport terminates the server's children
// too; on Windows taskkill /T /F does that instead.
type StdioTransport struct {
	transportEvents
	options StdioTransportOptions

	mu            sync.Mutex
	child         *exec.Cmd
	pid           int
	stdin         io.WriteCloser
	stdinWriteMu  sync.Mutex
	stdoutBuffer  []byte
	stderrBuffer  []byte
	stdoutPipe    *os.File
	stderrPipe    *os.File
	started       bool
	startDone     chan struct{}
	closed        bool
	closeReported bool
	exitCh        chan struct{}
	readers       sync.WaitGroup
}

// NewStdioTransport builds a transport; nothing runs until Start.
func NewStdioTransport(options StdioTransportOptions) *StdioTransport {
	return &StdioTransport{options: options, exitCh: make(chan struct{})}
}

// PID returns the server's process id, or 0 before Start.
func (t *StdioTransport) PID() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.pid
}

// Stderr returns everything the server wrote to stderr, trimmed to the last
// MaxStderrBytes.
func (t *StdioTransport) Stderr() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	// stdio.ts's getter is stderrBuffer.toString("utf8"): malformed bytes
	// become replacement characters.
	return decodeUTF8(t.stderrBuffer)
}

// SetProtocolVersion is unused on stdio (the wire has no version header).
func (t *StdioTransport) SetProtocolVersion(string) {}

// Start spawns the server.
func (t *StdioTransport) Start(ctx context.Context) error {
	t.mu.Lock()
	if t.started {
		t.mu.Unlock()
		return errors.New("MCP stdio transport already started")
	}
	if t.closed {
		t.mu.Unlock()
		return &protocol.McpConnectionClosedError{}
	}
	t.started = true
	startDone := make(chan struct{})
	t.startDone = startDone
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		if t.startDone == startDone {
			t.startDone = nil
			close(startDone)
		}
		t.mu.Unlock()
	}()

	options := t.options
	env := os.Environ()
	if options.InheritEnv != nil && !*options.InheritEnv {
		env = nil
	}
	for key, value := range options.Env {
		env = append(env, key+"="+value)
	}
	stderrPiped := options.Stderr != "inherit"

	cmd := exec.Command(options.Command, options.Args...)
	cmd.Dir = options.Cwd
	cmd.Env = env
	if !stderrPiped {
		cmd.Stderr = os.Stderr
	}
	// Own process group so closing the transport can terminate the server's
	// children too (upstream detached: USE_PROCESS_GROUPS).
	configureProcessGroup(cmd)

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	// Own the output pipes: Cmd.Wait closes StdoutPipe/StderrPipe before
	// their readers necessarily finish, losing a fast server's final output.
	stdoutPipe, stdoutWriter, err := os.Pipe()
	if err != nil {
		_ = stdinPipe.Close()
		return err
	}
	defer func() { _ = stdoutWriter.Close() }()
	cmd.Stdout = stdoutWriter
	var stderrPipe *os.File
	spawned := false
	defer func() {
		if !spawned {
			_ = stdinPipe.Close()
			_ = stdoutPipe.Close()
			if stderrPipe != nil {
				_ = stderrPipe.Close()
			}
		}
	}()
	if stderrPiped {
		var stderrWriter *os.File
		stderrPipe, stderrWriter, err = os.Pipe()
		if err != nil {
			return err
		}
		defer func() { _ = stderrWriter.Close() }()
		cmd.Stderr = stderrWriter
	}
	if err := stdioStartProcess(cmd); err != nil {
		return err
	}
	spawned = true

	t.mu.Lock()
	t.child = cmd
	t.pid = cmd.Process.Pid
	t.stdin = stdinPipe
	t.stdoutPipe = stdoutPipe
	t.stderrPipe = stderrPipe
	t.mu.Unlock()

	if stderrPiped {
		t.readers.Add(1)
		go t.pumpStderr(stderrPipe)
	}
	t.readers.Add(1)
	go t.pumpStdout(stdoutPipe)
	installExitHook()
	// Register before watchExit starts: an instantly-exiting server must not
	// unregister an entry that was never added.
	registerLiveProcessGroup(t.pid)
	go t.watchExit(cmd, t.pid)
	return nil
}

func (t *StdioTransport) pumpStderr(pipe io.ReadCloser) {
	defer t.readers.Done()
	defer func() { _ = pipe.Close() }()
	buf := make([]byte, 32*1024)
	for {
		n, err := pipe.Read(buf)
		if n > 0 {
			t.handleStderr(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func (t *StdioTransport) pumpStdout(pipe io.ReadCloser) {
	defer t.readers.Done()
	defer func() { _ = pipe.Close() }()
	buf := make([]byte, 64*1024)
	for {
		n, err := pipe.Read(buf)
		if n > 0 {
			t.handleStdout(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

// watchExit is the single child-exit watcher: it runs Wait exactly once,
// drops the process group from the live set, and finalizes the close path.
func (t *StdioTransport) watchExit(cmd *exec.Cmd, pid int) {
	_ = cmd.Wait()
	// Windows may reuse an exited server's pid, and taskkill /T reaches nothing
	// through it, so the live set drops it at exit there. On POSIX the group
	// outlives its leader and stays registered until its pipes close (upstream
	// v1.10.0 06034b155).
	if !processGroupsSupported {
		unregisterLiveProcessGroup(pid)
	}
	// Publish process exit before waiting for readers, since a reader callback
	// may synchronously call Close. The close event itself follows pipe EOF.
	close(t.exitCh)
	t.readers.Wait()
	// A server that ended on its own can leave children behind (a wrapper's
	// server, a helper with pipes of its own); Close signals the group only
	// while it still knows the child (upstream v1.10.0 99b4e678e).
	t.mu.Lock()
	closedByUs := t.closed
	t.mu.Unlock()
	if !closedByUs && processGroupsSupported {
		killProcessTree(pid, syscall.SIGTERM)
	}
	unregisterLiveProcessGroup(pid)
	t.mu.Lock()
	t.child = nil
	t.mu.Unlock()
	t.finishClose()
}

// finishClose runs once after the child output pipes drain. Like upstream
// stdio.ts, it reports a non-whitespace tail before emitting close.
func (t *StdioTransport) finishClose() {
	t.mu.Lock()
	if t.closeReported {
		t.mu.Unlock()
		return
	}
	t.closeReported = true
	tail := decodeUTF8(t.stdoutBuffer)
	t.stdoutBuffer = nil
	t.mu.Unlock()
	if ai.JSTrim(tail) != "" {
		t.emitError(errors.New("MCP stdio server closed with an incomplete JSON-RPC message"))
	}
	t.emitClose()
}

func (t *StdioTransport) handleStdout(chunk []byte) {
	maxMessageBytes := t.options.MaxMessageBytes
	if maxMessageBytes == 0 && !t.options.MaxMessageBytesSet {
		maxMessageBytes = DefaultMaxMessageBytes
	}
	var overflow bool
	// Walk the buffer with a read offset and compact it once at the end, the way
	// lines.ts tracks `start` and never copies the remainder per line. Removing
	// each consumed line with `append(buf[:0], buf[n+1:]...)` memmoved the whole
	// tail for every message, which is quadratic in a chunk holding a burst: 32,000
	// messages spent 622 ms moving bytes (D634).
	t.mu.Lock()
	// A callback delivered by emitLine can synchronously call Close, which nils
	// stdoutBuffer (watchExit's comment names that re-entry), so this frame owns
	// the buffer locally instead of indexing t.stdoutBuffer across an unlock.
	buffer := append(t.stdoutBuffer, chunk...)
	consumed := 0
	for {
		newline := bytes.IndexByte(buffer[consumed:], '\n')
		if newline < 0 {
			if int64(len(buffer)-consumed) > maxMessageBytes {
				consumed = len(buffer)
				overflow = true
			}
			break
		}
		line := buffer[consumed : consumed+newline]
		consumed += newline + 1
		if int64(len(line)) > maxMessageBytes {
			t.mu.Unlock()
			t.emitError(fmt.Errorf("MCP stdio message exceeds %d bytes", maxMessageBytes))
			t.mu.Lock()
			continue
		}
		// stdio.ts decodes with Buffer.toString("utf8"), replacing malformed
		// bytes; Go keeps them raw unless converted.
		text := strings.TrimSuffix(decodeUTF8(line), "\r")
		t.mu.Unlock()
		t.emitLine(text)
		t.mu.Lock()
	}
	// Re-derive the tail from the local buffer, which the callbacks cannot see.
	t.stdoutBuffer = append(t.stdoutBuffer[:0], buffer[consumed:]...)
	t.mu.Unlock()
	if overflow {
		t.emitError(fmt.Errorf("MCP stdio message exceeds %d bytes", maxMessageBytes))
	}
}

func (t *StdioTransport) emitLine(text string) {
	if ai.JSTrim(text) == "" {
		return
	}
	message, err := protocol.DecodeMessage([]byte(text))
	if err != nil {
		t.emitError(err)
		return
	}
	t.emitMessage(Message(message))
}

func (t *StdioTransport) handleStderr(chunk []byte) {
	maxStderrBytes := t.options.MaxStderrBytes
	if maxStderrBytes == 0 && !t.options.MaxStderrBytesSet {
		maxStderrBytes = defaultMaxStderrBytes
	}
	t.mu.Lock()
	t.stderrBuffer = append(t.stderrBuffer, chunk...)
	if (maxStderrBytes != 0 || !t.options.MaxStderrBytesSet) && int64(len(t.stderrBuffer)) > maxStderrBytes {
		start := int64(len(t.stderrBuffer)) - maxStderrBytes
		if maxStderrBytes < 0 {
			if maxStderrBytes < -int64(len(t.stderrBuffer)) {
				start = int64(len(t.stderrBuffer))
			} else {
				start = -maxStderrBytes
			}
		}
		t.stderrBuffer = t.stderrBuffer[int(start):]
	}
	t.mu.Unlock()
	if t.options.OnStderr != nil {
		t.options.OnStderr(decodeUTF8(chunk))
	}
}

// Send writes one newline-terminated JSON-RPC message to the server's
// stdin.
func (t *StdioTransport) Send(ctx context.Context, message Message) error {
	t.mu.Lock()
	started, closed, child, stdin := t.started, t.closed, t.child, t.stdin
	t.mu.Unlock()
	if !started || closed || child == nil || stdin == nil {
		return &protocol.McpConnectionClosedError{}
	}
	payload, err := ai.MarshalJSON(message)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	t.stdinWriteMu.Lock()
	defer t.stdinWriteMu.Unlock()
	_, err = stdin.Write(payload)
	return err
}

// Close shuts the server down per the spec: close stdin and let the server
// exit, then SIGTERM, then SIGKILL.
func (t *StdioTransport) Close(ctx context.Context) error {
	var child *exec.Cmd
	var pid int
	var closedAt time.Time
	for {
		t.mu.Lock()
		if t.closed {
			t.mu.Unlock()
			return nil
		}
		if startDone := t.startDone; startDone != nil {
			t.mu.Unlock()
			<-startDone
			continue
		}
		t.closed = true
		child = t.child
		pid = t.pid
		t.mu.Unlock()
		closedAt = time.Now()
		break
	}
	if child == nil {
		t.finishClose()
		return nil
	}
	// A server that already exited can still have children holding its pipes,
	// so the group cleanup below has to run for them (upstream stdio.ts close():
	// the early return is Windows-only, where there are no process groups).
	exited := false
	select {
	case <-t.exitCh:
		exited = true
	default:
	}
	if exited && !processGroupsSupported {
		_ = t.closeStdin()
		return nil
	}
	closeTimeoutMs := t.options.CloseTimeoutMs
	if closeTimeoutMs == 0 && !t.options.CloseTimeoutMsSet {
		closeTimeoutMs = defaultCloseTimeoutMs
	}
	grace := min(closeTimeoutMs, int64(StdinCloseGraceMs))
	graceTimer := time.NewTimer(jsnum.TimeoutDuration(grace))
	defer graceTimer.Stop()
	killTimer := time.NewTimer(jsnum.TimeoutDuration(grace + closeTimeoutMs))
	defer killTimer.Stop()
	_ = t.closeStdin()
	select {
	case <-t.exitCh:
	case <-killTimer.C:
		t.killTree(pid, syscall.SIGKILL)
		<-t.exitCh
	case <-graceTimer.C:
		t.killTree(pid, syscall.SIGTERM)
		select {
		case <-t.exitCh:
		case <-killTimer.C:
			t.killTree(pid, syscall.SIGKILL)
			<-t.exitCh
		}
	}
	// Children of the server that ignored stdin closing would otherwise
	// outlive it.
	t.killTree(pid, syscall.SIGTERM)
	unregisterLiveProcessGroup(pid)
	t.mu.Lock()
	t.child = nil
	t.mu.Unlock()
	// A process no kill reaches (another process group; on Windows, the child of
	// a server that already exited) can hold the pipes open forever, and the
	// close event waits for them. Destroy the read ends at the same deadline,
	// after SIGKILL, so the event can fire (upstream v1.10.0 11fa0516c).
	time.AfterFunc(time.Until(closedAt.Add(jsnum.TimeoutDuration(grace+closeTimeoutMs))), t.destroyOutputPipes)
	// The watcher emits close after the output readers finish. Waiting for
	// them here would deadlock a listener that called Close synchronously.
	return nil
}

// destroyOutputPipes closes the transport's read ends after the close
// deadline. A helper the kill cannot reach may keep the write ends open, and
// the close event waits for the readers (upstream destroys child.stdout and
// child.stderr at the same deadline).
func (t *StdioTransport) destroyOutputPipes() {
	t.mu.Lock()
	reported, stdout, stderr := t.closeReported, t.stdoutPipe, t.stderrPipe
	t.mu.Unlock()
	if reported {
		return
	}
	if stdout != nil {
		_ = stdout.Close()
	}
	if stderr != nil {
		_ = stderr.Close()
	}
}

func (t *StdioTransport) closeStdin() error {
	t.mu.Lock()
	stdin := t.stdin
	t.stdin = nil
	t.mu.Unlock()
	if stdin == nil {
		return nil
	}
	return stdin.Close()
}

// killProcessTree signals the whole process group (upstream
// killProcessTree); the group kill keeps wrappers like npx or uvx from
// leaving the server behind, and the direct kill is the fallback for a
// process that was never made a group leader.
// killTree is killProcessTree for this transport: on Windows a server that
// already exited may have left its pid to another process, and taskkill /T
// would kill that process's tree, so the kill is skipped there (upstream
// killProcessTree's `exitCode !== null` check, pi v1.10.0 06034b155). POSIX
// still signals the group, which can outlive its leader.
func (t *StdioTransport) killTree(pid int, sig syscall.Signal) {
	if !shouldKillTreeAfterExit(processGroupsSupported, t.exited()) {
		return
	}
	killProcessTree(pid, sig)
}

// shouldKillTreeAfterExit reports whether a kill may still target pid: always
// on POSIX, and on Windows only while the server has not exited. It is split
// out so the Windows half is pinned by a test on any platform.
func shouldKillTreeAfterExit(processGroups bool, serverExited bool) bool {
	return processGroups || !serverExited
}

// exited reports whether the server process has exited.
func (t *StdioTransport) exited() bool {
	select {
	case <-t.exitCh:
		return true
	default:
		return false
	}
}

func killProcessTree(pid int, sig syscall.Signal) {
	if pid <= 0 {
		return
	}
	if err := killProcessGroup(pid, sig); err == nil {
		return
	}
	_ = killProcess(pid, sig)
}

// Live servers, killed if the host exits without closing them (upstream
// liveServers + installExitHook): process groups on POSIX, pids on Windows.
// Upstream runs the hook on process exit; a Go library cannot hook os.Exit, so
// the hook watches the terminating signals, kills the servers, and re-raises
// (D182).
var (
	liveProcessGroupsMu sync.Mutex
	liveProcessGroups   = map[int]bool{}
	exitHookInstalled   bool
	exitHookMu          sync.Mutex
)

func registerLiveProcessGroup(pid int) {
	liveProcessGroupsMu.Lock()
	liveProcessGroups[pid] = true
	liveProcessGroupsMu.Unlock()
}

func unregisterLiveProcessGroup(pid int) {
	liveProcessGroupsMu.Lock()
	delete(liveProcessGroups, pid)
	liveProcessGroupsMu.Unlock()
}

func installExitHook() {
	exitHookMu.Lock()
	defer exitHookMu.Unlock()
	if exitHookInstalled {
		return
	}
	exitHookInstalled = true
	channel := make(chan os.Signal, 1)
	signal.Notify(channel, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		received := <-channel
		killLiveProcessGroups()
		// Restore the default action and re-raise, so the host still dies
		// the way it would have.
		if sig, ok := received.(syscall.Signal); ok {
			signal.Reset(sig)
			_ = raiseSelf(sig)
		}
	}()
}

func killLiveProcessGroups() {
	liveProcessGroupsMu.Lock()
	pids := make([]int, 0, len(liveProcessGroups))
	for pid := range liveProcessGroups {
		pids = append(pids, pid)
	}
	liveProcessGroupsMu.Unlock()
	killServersAtExit(pids)
}

// decodeUTF8 matches Buffer.toString("utf8"), preserving a BOM and replacing
// each malformed subsequence rather than merging adjacent malformed bytes.
func decodeUTF8(data []byte) string {
	decoded, _ := unicode.UTF8.NewDecoder().Bytes(data)
	return string(decoded)
}
