package coding

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// Port of core/tools/output-accumulator.ts and core/tools/bash.ts (the
// shell tool). Extension/extension-context plumbing is out of scope.

// OutputAccumulator incrementally tracks streaming output with bounded
// memory: a decoded tail for display snapshots, a temp file for the full
// output when the limits are crossed.
type OutputAccumulator struct {
	maxLines        int
	maxBytes        int
	maxRollingBytes int
	tempFilePrefix  string
	decoder         utf8TextDecoder

	mu                       sync.Mutex
	tailText                 string
	tailBytes                int
	tailStartsAtLineBoundary bool
	totalRawBytes            int
	totalDecodedBytes        int
	completedLines           int
	totalLines               int
	currentLineBytes         int
	hasOpenLine              bool
	finished                 bool
	rawChunks                [][]byte
	tempFilePath             string
	tempFile                 *os.File
	// spillWrite writes to the temp file; nil means the file's own Write. Tests
	// replace it to exercise a failing disk (ENOSPC) without one.
	spillWrite func(*os.File, []byte) error
	// spillErr latches a failed spill so no later call publishes a path for a
	// file that could not be written.
	spillErr error
}

// writeSpill appends data to the spill file through the write seam.
func (o *OutputAccumulator) writeSpill(file *os.File, data []byte) error {
	if o.spillWrite != nil {
		return o.spillWrite(file, data)
	}
	_, err := file.Write(data)
	return err
}

// BashUpdateThrottleMS is how often streamed bash output updates are emitted
// (upstream BASH_UPDATE_THROTTLE_MS in renderers/bash.ts).
const BashUpdateThrottleMS = 100 * time.Millisecond

// bashUpdateThrottle coalesces streamed output updates (upstream's updateDirty /
// lastUpdateAt pair): a burst of chunks inside the interval produces one update.
// Callers serialize access.
type bashUpdateThrottle struct {
	interval time.Duration
	now      func() time.Time
	last     time.Time
	dirty    bool
}

// mark records a pending change and reports whether an update is due now, or
// after the returned delay.
func (t *bashUpdateThrottle) mark() (bool, time.Duration) {
	t.dirty = true
	delay := t.interval - t.now().Sub(t.last)
	if delay <= 0 {
		return true, 0
	}
	return false, delay
}

// take clears the pending flag and reports whether an update should be emitted.
func (t *bashUpdateThrottle) take() bool {
	if !t.dirty {
		return false
	}
	t.dirty = false
	t.last = t.now()
	return true
}

// NewOutputAccumulator builds an accumulator. Zero limits select defaults in
// this positional Go API; upstream's options object preserves explicit zero
// (D310).
func NewOutputAccumulator(maxLines, maxBytes int, tempFilePrefix string) *OutputAccumulator {
	if maxLines == 0 {
		maxLines = DefaultMaxLines
	}
	if maxBytes == 0 {
		maxBytes = DefaultMaxBytes
	}
	if tempFilePrefix == "" {
		tempFilePrefix = "pi-output"
	}
	return &OutputAccumulator{
		maxLines: maxLines, maxBytes: maxBytes,
		maxRollingBytes: max(maxBytes*2, 1),
		tempFilePrefix:  tempFilePrefix,
		decoder:         utf8TextDecoder{atStart: true, stripBOM: true},
		// Upstream seeds the boundary flag true (a fresh accumulator starts
		// at a line boundary).
		tailStartsAtLineBoundary: true,
	}
}

// Append decodes one output chunk.
func (o *OutputAccumulator) Append(data []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.finished {
		return errors.New("Cannot append to a finished output accumulator")
	}
	o.totalRawBytes += len(data)
	o.appendDecodedText(o.decoder.decode(data, false))

	if o.tempFile != nil || o.shouldUseTempFile() {
		if err := o.ensureTempFileLocked(); err != nil {
			return err
		}
		if err := o.writeSpill(o.tempFile, data); err != nil {
			// The file now holds only part of the output: discard it rather
			// than offer a truncated file as the full output.
			o.abandonSpillLocked(o.tempFilePath, o.tempFile, err)
			o.tempFilePath, o.tempFile = "", nil
			return err
		}
	} else if len(data) > 0 {
		o.rawChunks = append(o.rawChunks, append([]byte{}, data...))
	}
	return nil
}

// Finish flushes the streaming decoder state.
func (o *OutputAccumulator) Finish() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.finished {
		return
	}
	o.finished = true
	o.appendDecodedText(o.decoder.decode(nil, true))
	if o.shouldUseTempFile() {
		_ = o.ensureTempFileLocked()
	}
}

// OutputSnapshot is the current display state.
type OutputSnapshot struct {
	Content        string
	Truncation     TruncationResult
	FullOutputPath string
	// FullOutputError is why the full output could not be saved to a file, when
	// it could not (pi v1.7.0 OutputSnapshot.fullOutputFile `failed`).
	FullOutputError string
}

// Snapshot renders the current tail truncated to the limits.
func (o *OutputAccumulator) Snapshot(persistIfTruncated bool) OutputSnapshot {
	o.mu.Lock()
	defer o.mu.Unlock()
	// Clipping drops the partial first line of the retained tail. When the tail is
	// only the end of one over-long line (plus blank lines), nothing is left, so
	// keep the end of that line instead (output-accumulator.ts getRetainedText,
	// v1.7.0, #12092 and #12350).
	snapshotText := o.getSnapshotText()
	if ai.JSTrimIsEmpty(snapshotText) {
		snapshotText = o.tailText
	}
	tailTruncation := TruncateTail(snapshotText, TruncationOptions{MaxLines: int64(o.maxLines), MaxBytes: o.maxBytes})
	truncated := o.totalLines > o.maxLines || o.totalDecodedBytes > o.maxBytes
	truncatedBy := TruncatedBy("")
	if truncated {
		if tailTruncation.TruncatedBy != "" {
			truncatedBy = tailTruncation.TruncatedBy
		} else if o.totalDecodedBytes > o.maxBytes {
			truncatedBy = TruncatedByBytes
		} else {
			truncatedBy = TruncatedByLines
		}
	}
	truncation := tailTruncation
	truncation.Truncated = truncated
	truncation.TruncatedBy = truncatedBy
	truncation.TotalLines = o.totalLines
	truncation.TotalBytes = o.totalDecodedBytes
	truncation.MaxLines = int64(o.maxLines)
	truncation.MaxBytes = o.maxBytes

	if persistIfTruncated && truncation.Truncated {
		_ = o.ensureTempFileLocked()
	}
	snapshot := OutputSnapshot{
		Content: truncation.Content, Truncation: truncation, FullOutputPath: o.tempFilePath,
	}
	if o.spillErr != nil {
		snapshot.FullOutputError = o.spillErr.Error()
	}
	return snapshot
}

// CloseTempFile closes the persisted temp file.
func (o *OutputAccumulator) CloseTempFile() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.tempFile == nil {
		return nil
	}
	file := o.tempFile
	o.tempFile = nil
	err := file.Close()
	unregisterActiveTempOutput(o.tempFilePath)
	return err
}

// GetLastLineBytes reports the current (possibly open) line's size.
func (o *OutputAccumulator) GetLastLineBytes() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.currentLineBytes
}

type utf8TextDecoder struct {
	bytesNeeded int
	bytesSeen   int
	codePoint   rune
	atStart     bool
	stripBOM    bool
	lowerBound  byte
	upperBound  byte
}

func (decoder *utf8TextDecoder) decode(data []byte, final bool) string {
	var decoded strings.Builder
	for i := 0; i < len(data); {
		value := data[i]
		if decoder.bytesNeeded == 0 && value < 0x80 {
			start := i
			for i < len(data) && data[i] < 0x80 {
				i++
			}
			if start < i {
				decoder.atStart = false
				decoded.Write(data[start:i])
			}
			continue
		}
		if decoder.bytesNeeded == 0 {
			switch {
			case value >= 0xc2 && value <= 0xdf:
				decoder.bytesNeeded, decoder.codePoint = 1, rune(value&0x1f)
				decoder.lowerBound, decoder.upperBound = 0x80, 0xbf
				i++
			case value >= 0xe0 && value <= 0xef:
				decoder.bytesNeeded, decoder.codePoint = 2, rune(value&0x0f)
				decoder.lowerBound, decoder.upperBound = 0x80, 0xbf
				switch value {
				case 0xe0:
					decoder.lowerBound = 0xa0
				case 0xed:
					decoder.upperBound = 0x9f
				}
				i++
			case value >= 0xf0 && value <= 0xf4:
				decoder.bytesNeeded, decoder.codePoint = 3, rune(value&0x07)
				decoder.lowerBound, decoder.upperBound = 0x80, 0xbf
				switch value {
				case 0xf0:
					decoder.lowerBound = 0x90
				case 0xf4:
					decoder.upperBound = 0x8f
				}
				i++
			default:
				decoder.writeRune(&decoded, utf8.RuneError)
				i++
			}
			continue
		}

		if value < decoder.lowerBound || value > decoder.upperBound {
			decoder.writeRune(&decoded, utf8.RuneError)
			decoder.reset()
			continue // Reconsume the byte that did not continue the pending sequence.
		}
		decoder.codePoint = decoder.codePoint<<6 | rune(value&0x3f)
		decoder.bytesSeen++
		decoder.lowerBound, decoder.upperBound = 0x80, 0xbf
		i++
		if decoder.bytesSeen == decoder.bytesNeeded {
			decoder.writeRune(&decoded, decoder.codePoint)
			decoder.reset()
		}
	}
	if final && decoder.bytesNeeded > 0 {
		decoder.writeRune(&decoded, utf8.RuneError)
		decoder.reset()
	}
	return decoded.String()
}

func (decoder *utf8TextDecoder) writeRune(decoded *strings.Builder, value rune) {
	if decoder.atStart {
		decoder.atStart = false
		if decoder.stripBOM && value == '\uFEFF' {
			return
		}
	}
	decoded.WriteRune(value)
}

func (decoder *utf8TextDecoder) reset() {
	decoder.bytesNeeded = 0
	decoder.bytesSeen = 0
	decoder.codePoint = 0
	decoder.lowerBound, decoder.upperBound = 0, 0
}

// DecodeUTF8WithReplacement matches Buffer.toString("utf8"): malformed sequences
// become replacement runes and a leading BOM is preserved.
func DecodeUTF8WithReplacement(data []byte) string {
	var decoder utf8TextDecoder
	return decoder.decode(data, true)
}

func (o *OutputAccumulator) appendDecodedText(text string) {
	if len(text) == 0 {
		return
	}
	bytesCount := len(text)
	o.totalDecodedBytes += bytesCount
	// This copies the whole rolling tail (up to 2*maxRollingBytes) per call, so
	// the cost is O(chunks), not O(bytes): the tools read their output through
	// os.Pipe (StdoutPipe/StderrPipe above), which coalesces, so a 48 MB output
	// costs ~1000 copies of ~100 KB. Per-line appends, which a pipe never
	// produces, cost 6 minutes for 6M lines — a pty-backed read path would bring
	// that closer, and would need a chunk list or byte window here instead.
	o.tailText += text
	o.tailBytes += bytesCount
	if o.tailBytes > o.maxRollingBytes*2 {
		o.trimTailLocked()
	}

	newlines := 0
	lastNewline := -1
	for i := range len(text) {
		if text[i] == '\n' {
			newlines++
			lastNewline = i
		}
	}
	if newlines == 0 {
		o.currentLineBytes += bytesCount
		o.hasOpenLine = true
	} else {
		o.completedLines += newlines
		tail := text[lastNewline+1:]
		o.currentLineBytes = len(tail)
		o.hasOpenLine = len(tail) > 0
	}
	o.totalLines = o.completedLines + boolToInt(o.hasOpenLine)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (o *OutputAccumulator) trimTailLocked() {
	if len(o.tailText) <= o.maxRollingBytes {
		o.tailBytes = len(o.tailText)
		return
	}
	start := len(o.tailText) - o.maxRollingBytes
	for start < len(o.tailText) && (o.tailText[start]&0xc0) == 0x80 {
		start++
	}
	o.tailStartsAtLineBoundary = start == 0 && o.tailStartsAtLineBoundary || (start > 0 && o.tailText[start-1] == '\n')
	o.tailText = o.tailText[start:]
	o.tailBytes = len(o.tailText)
}

func (o *OutputAccumulator) getSnapshotText() string {
	if o.tailStartsAtLineBoundary {
		return o.tailText
	}
	firstNewline := strings.Index(o.tailText, "\n")
	if firstNewline == -1 {
		return o.tailText
	}
	return o.tailText[firstNewline+1:]
}

func (o *OutputAccumulator) shouldUseTempFile() bool {
	return o.totalRawBytes > o.maxBytes || o.totalDecodedBytes > o.maxBytes || o.totalLines > o.maxLines
}

func (o *OutputAccumulator) ensureTempFileLocked() error {
	if o.spillErr != nil {
		return o.spillErr
	}
	if o.tempFilePath != "" {
		return nil
	}
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	path := filepath.Join(os.TempDir(), fmt.Sprintf("%s-%s.log", o.tempFilePrefix, hex.EncodeToString(id)))
	file, err := createActiveTempOutput(path)
	if err != nil {
		// Latch the create failure like a write failure (D773). Two callers
		// discard this error (`_ = ensureTempFileLocked()` in Finish and in
		// Snapshot), so returning it alone left spillErr nil and the snapshot
		// reporting truncation with no FullOutputError: the model would be told
		// nothing went wrong while no full-output file exists (D809).
		o.spillErr = err
		return err
	}
	// Write the buffered backlog before publishing the path: a spill that
	// cannot be written must not tell the caller a full-output file exists
	// .
	for _, chunk := range o.rawChunks {
		if err := o.writeSpill(file, chunk); err != nil {
			o.abandonSpillLocked(path, file, err)
			return err
		}
	}
	o.tempFilePath = path
	o.tempFile = file
	o.rawChunks = nil
	// D161: bound the scratch this leaves behind (tempoutput.go).
	sweepTempOutputFiles(filepath.Dir(path), path, tempOutputBudgetBytes)
	return nil
}

// abandonSpillLocked discards a spill file that could not be written and
// latches the failure, so no later call publishes a path for a partial file
// . Best effort: scratch must never fail a tool call twice.
func (o *OutputAccumulator) abandonSpillLocked(path string, file *os.File, failure error) {
	_ = file.Close()
	unregisterActiveTempOutput(path)
	_ = os.Remove(path)
	o.spillErr = failure
}

// atomicBool is a sized-down atomic.Bool alias for readability.
type atomicBool = atomic.Bool

// ShellToolConfig names a shell tool variant.
type ShellToolConfig struct {
	Name             string
	Label            string
	ShellName        string
	Prompt           string
	PromptSnippet    string
	PromptGuidelines []string
	TempFilePrefix   string
	// ResolveShell resolves the shell invocation at exec time (upstream's
	// resolveShellConfig callback passed to createLocalShellOperations).
	ResolveShell func(shellPath string) (ShellConfig, error)
	// TransformCommand rewrites the command before execution, given the
	// resolved shell config. The powershell variant prepends the UTF-8 output
	// prefix and appends the Windows PowerShell exit suffix, which upstream
	// applies inside its operations wrapper.
	TransformCommand func(command string, shellConfig ShellConfig) string
	// AugmentEnv adjusts the child environment before execution. The powershell
	// variant sets POWERSHELL_TELEMETRY_OPTOUT unless the environment already
	// has it (pi v1.11.0 e89292e28).
	AugmentEnv func(env []string) []string
}

// BashToolSystemPromptContribution is the bash prompt contribution (upstream
// bashToolSystemPromptContribution).
var BashToolSystemPromptContribution = struct {
	Snippet    string
	Guidelines []string
}{
	Snippet:    "Execute bash commands (ls, grep, find, etc.)",
	Guidelines: []string{"You can inspect PI_* environment variables for current model and session details."},
}

// BashShellToolConfig is the bash variant of the shell tool.
var BashShellToolConfig = ShellToolConfig{
	Name:             "bash",
	Label:            "bash",
	ShellName:        "bash",
	Prompt:           "$",
	PromptSnippet:    BashToolSystemPromptContribution.Snippet,
	PromptGuidelines: BashToolSystemPromptContribution.Guidelines,
	TempFilePrefix:   "pi-bash",
	ResolveShell:     GetShellConfig,
}

// BashToolOptions tune the shell tool.
type BashToolOptions struct {
	// CommandPrefix is prepended to every command.
	CommandPrefix string
	// ShellPath overrides the shell binary.
	ShellPath string
	// ExposeSessionEnvironment sets PI_* env vars. Nil/true = exposed
	// (upstream default); false strips them.
	ExposeSessionEnvironment *bool
	// SessionEnv carries the PI_* values to expose (host-provided).
	SessionEnv map[string]string
	// commandPrefixFunc and shellPathFunc let the session's tool read the
	// current settings on each execution (upstream rebuilds on reload).
	commandPrefixFunc func() string
	shellPathFunc     func() string
	sessionEnvFunc    func() map[string]string
}

// BashToolDetails carries bash output details.
type BashToolDetails struct {
	Truncation     *TruncationResult `json:"truncation,omitempty"`
	FullOutputPath *string           `json:"fullOutputPath,omitempty"`
	// FullOutputError is why the full output could not be saved, when it could not.
	FullOutputError *string `json:"fullOutputError,omitempty"`
}

// outputFileDetails names where a snapshot's full output went: its file, or why
// it could not be saved (bash.ts outputFileDetails, pi v1.7.0).
func outputFileDetails(snapshot OutputSnapshot) (path, failure *string) {
	if snapshot.FullOutputPath != "" {
		return &snapshot.FullOutputPath, nil
	}
	if snapshot.FullOutputError != "" {
		return nil, &snapshot.FullOutputError
	}
	return nil, nil
}

// BashToolDescription renders the shell tool description.
func BashToolDescription(shellName string) string {
	return fmt.Sprintf("Execute a %s command in the current working directory. Returns stdout and stderr. Output is truncated to last %d lines or %dKB (whichever is hit first). If truncated, full output is saved to a temp file. Optionally provide a timeout in seconds.",
		shellName, DefaultMaxLines, DefaultMaxBytes/1024)
}

var bashSchemaJSON = mustMarshalJSON(json.RawMessage(`{
	"type": "object",
	"required": ["command"],
	"properties": {
		"command": {"type": "string", "description": "Shell command to execute"},
		"timeout": {"type": "number", "description": "Timeout in seconds (optional, defaults to 600)"}
	}
}`))

const (
	maxTimeoutMS      = 2_147_483_647
	maxTimeoutSeconds = float64(maxTimeoutMS) / 1000
)

// ResolveTimeoutSeconds validates a timeout in seconds (port of
// resolveTimeoutMs).
func ResolveTimeoutSeconds(timeout float64) (time.Duration, error) {
	if math.IsNaN(timeout) || math.IsInf(timeout, 0) || timeout <= 0 {
		return 0, errors.New("Invalid timeout: must be a finite number of seconds")
	}
	timeoutMS := timeout * 1000
	if timeoutMS > maxTimeoutMS {
		return 0, fmt.Errorf("Invalid timeout: maximum is %s seconds", strconv.FormatFloat(maxTimeoutSeconds, 'f', -1, 64))
	}
	return time.Duration(timeoutMS * float64(time.Millisecond)), nil
}

// KillProcessTree kills the process tree (SIGKILL on unix, taskkill on
// Windows; port of killProcessTree).
func KillProcessTree(pid int) {
	killProcessTreePlatform(pid)
}

// CreateBashTool builds the bash tool (upstream createBashTool).
func CreateBashTool(cwd string, options *BashToolOptions) agent.AgentTool {
	return CreateShellTool(cwd, BashShellToolConfig, options)
}

// CreateShellTool builds a shell tool variant (upstream
// createShellToolDefinition).
func CreateShellTool(cwd string, config ShellToolConfig, options *BashToolOptions) agent.AgentTool {
	commandPrefix := ""
	exposeSessionEnv := true
	shellPath := ""
	var sessionEnv map[string]string
	if options != nil {
		commandPrefix = options.CommandPrefix
		if options.ExposeSessionEnvironment != nil {
			exposeSessionEnv = *options.ExposeSessionEnvironment
		}
		shellPath = options.ShellPath
		sessionEnv = options.SessionEnv
	}
	commandPrefixOf := func() string { return commandPrefix }
	shellPathOf := func() string { return shellPath }
	sessionEnvOf := func() map[string]string { return sessionEnv }
	if options != nil {
		if options.commandPrefixFunc != nil {
			commandPrefixOf = options.commandPrefixFunc
		}
		if options.shellPathFunc != nil {
			shellPathOf = options.shellPathFunc
		}
		if options.sessionEnvFunc != nil {
			sessionEnvOf = options.sessionEnvFunc
		}
	}

	resolveShell := cacheShellConfigByPath(config.ResolveShell)
	return agent.AgentTool{
		Name:        config.Name,
		Description: BashToolDescription(config.ShellName),
		Parameters:  bashSchemaJSON,
		Label:       config.Label,
		// Upstream createShellToolDefinition declares constrainedSampling for
		// every shell variant, including PowerShell.
		ConstrainedSampling: preferStrictJSONSchema,
		Execute: func(ctx context.Context, toolCallID string, params json.RawMessage, onUpdate func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			var input struct {
				Command string   `json:"command"`
				Timeout *float64 `json:"timeout"`
			}
			if err := json.Unmarshal(params, &input); err != nil {
				return agent.AgentToolResult{}, err
			}
			// Upstream validates the timeout first: createLocalShellOperations.exec
			// calls resolveTimeoutMs before it resolves the shell config, checks the
			// working directory or spawns. A rejected timeout therefore never runs
			// the command, and a call cannot leak a child it never reaps.
			timeoutSeconds := defaultBashTimeoutSeconds // D407
			if input.Timeout != nil {
				timeoutSeconds = *input.Timeout
			}
			timeoutDur, timeoutErr := ResolveTimeoutSeconds(timeoutSeconds)
			if timeoutErr != nil {
				return agent.AgentToolResult{}, timeoutErr
			}
			// Upstream createLocalShellOperations.exec validates the timeout,
			// then rejects an already-aborted signal before resolving the shell,
			// checking the cwd or spawning; the tool reports it as an abort.
			if ctxErrOf(ctx) != nil {
				return agent.AgentToolResult{}, errors.New("Command aborted")
			}
			shellConfig, err := resolveShell(shellPathOf())
			if err != nil {
				return agent.AgentToolResult{}, err
			}
			command := input.Command
			if prefix := commandPrefixOf(); prefix != "" {
				command = prefix + "\n" + command
			}
			if config.TransformCommand != nil {
				command = config.TransformCommand(command, shellConfig)
			}

			// Working directory must exist.
			if _, err := os.Stat(cwd); err != nil {
				return agent.AgentToolResult{}, fmt.Errorf("Working directory does not exist: %s\nCannot execute %s commands.", cwd, config.ShellName)
			}

			output := NewOutputAccumulator(0, 0, config.TempFilePrefix)

			// Streamed updates are throttled (upstream emitOutputUpdate /
			// scheduleOutputUpdate): one snapshot per read chunk flooded the UI
			// and cost a full tail snapshot each time.
			throttle := &bashUpdateThrottle{interval: BashUpdateThrottleMS, now: time.Now}
			var throttleMu sync.Mutex
			var updateTimer *time.Timer
			clearUpdateTimer := func() {
				throttleMu.Lock()
				defer throttleMu.Unlock()
				if updateTimer != nil {
					updateTimer.Stop()
					updateTimer = nil
				}
			}

			// emitOutputUpdate holds throttleMu across the snapshot and the sink
			// call, so the reader and the throttle timer cannot emit concurrently
			// or out of snapshot order (upstream calls onUpdate inline from
			// bash.ts emitOutputUpdate).
			emitOutputUpdate := func() {
				throttleMu.Lock()
				defer throttleMu.Unlock()
				if onUpdate == nil || !throttle.take() {
					return
				}
				snapshot := output.Snapshot(true)
				details := map[string]any{}
				if snapshot.Truncation.Truncated {
					details["truncation"] = snapshot.Truncation
				}
				if snapshot.FullOutputPath != "" {
					details["fullOutputPath"] = snapshot.FullOutputPath
				} else if snapshot.FullOutputError != "" {
					details["fullOutputError"] = snapshot.FullOutputError
				}
				enc, _ := ai.MarshalJSON(details)
				onUpdate(agent.AgentToolResult{
					Content: []ai.Content{ai.TextContent{Text: snapshot.Content}},
					Details: enc,
				})
			}

			// scheduleOutputUpdate defers a chunk's update to the end of the
			// interval, coalescing everything that arrives meanwhile.
			scheduleOutputUpdate := func() {
				throttleMu.Lock()
				if onUpdate == nil {
					throttleMu.Unlock()
					return
				}
				emitNow, delay := throttle.mark()
				if emitNow {
					if updateTimer != nil {
						updateTimer.Stop()
						updateTimer = nil
					}
					throttleMu.Unlock()
					emitOutputUpdate()
					return
				}
				if updateTimer == nil {
					updateTimer = time.AfterFunc(delay, func() {
						throttleMu.Lock()
						updateTimer = nil
						throttleMu.Unlock()
						emitOutputUpdate()
					})
				}
				throttleMu.Unlock()
			}

			if onUpdate != nil {
				onUpdate(agent.AgentToolResult{Content: nil, Details: nil})
			}

			env := shellEnv(sessionEnvOf(), exposeSessionEnv)
			if config.AugmentEnv != nil {
				env = config.AugmentEnv(env)
			}
			args, stdin, env := prepareShellCommand(shellConfig, command, env)
			cmd := exec.Command(shellConfig.Shell, args...)
			cmd.Dir = cwd
			cmd.Env = env
			// Detached process group for tree kills.
			configureDetachedCommand(cmd)

			stdoutPipe, _ := cmd.StdoutPipe()
			stderrPipe, _ := cmd.StderrPipe()
			if stdin != nil {
				cmd.Stdin = stdin
			}

			if err := cmd.Start(); err != nil {
				return agent.AgentToolResult{}, err
			}
			startedAt := time.Now()
			pgid := cmd.Process.Pid
			shellSpawnSetupHook(pgid)
			defer untrackShellChild(pgid)
			// The guard owns the tree's kill handle: a Windows job object, the
			// process group identity on unix (D178).
			guard := newProcessTreeGuard(pgid)
			defer guard.Release()
			procDone := make(chan struct{})
			defer close(procDone)

			// The timeout message distinguishes a shell that exited before the
			// deadline from one the deadline killed (bash.ts ShellTimeoutError).
			// The exit is recorded before the idle drain, and the timer captures
			// the recorded time when it fires.
			var shellExitMu sync.Mutex
			var shellExitedAt time.Time
			var shellExitBeforeDeadline time.Time
			recordShellExit := func(at time.Time) {
				shellExitMu.Lock()
				if shellExitedAt.IsZero() {
					shellExitedAt = at
				}
				shellExitMu.Unlock()
			}

			// closeOutput releases the readers when the tree is killed. The shell
			// and everything it started hold the write ends, so a descendant that
			// outlives the kill keeps a reader parked forever, and the aborted
			// command would look like it is still running (D178).
			var closeOnce sync.Once
			closeOutput := func() {
				closeOnce.Do(func() {
					_ = stdoutPipe.Close()
					_ = stderrPipe.Close()
				})
			}
			killTree := func() {
				guard.Kill()
				closeOutput()
			}

			// Abort and timeout kill the whole tree (upstream killProcessTree).
			if ctx != nil {
				go func() {
					select {
					case <-ctx.Done():
						killTree()
					case <-procDone:
					}
				}()
			}
			var timedOut atomicBool
			// D407: a call without a timeout gets the default one, so a hung
			// command hands control back to the agent instead of blocking the turn
			// until the user aborts it. Upstream has no default.
			timed := shellTimeoutAfterFunc(max(0, timeoutDur-time.Since(startedAt)), func() {
				shellExitMu.Lock()
				shellExitBeforeDeadline = shellExitedAt
				shellExitMu.Unlock()
				timedOut.Store(true)
				killTree()
			})
			defer timed.Stop()

			streams := &sync.WaitGroup{}
			activity := make(chan struct{}, 1)
			started := make(chan struct{}, 2)
			drain := func(reader interface{ Read([]byte) (int, error) }) {
				defer streams.Done()
				buf := make([]byte, 64*1024)
				started <- struct{}{}
				for {
					n, err := reader.Read(buf)
					if n > 0 {
						chunk := make([]byte, n)
						copy(chunk, buf[:n])
						_ = output.Append(chunk)
						scheduleOutputUpdate()
						select {
						case activity <- struct{}{}:
						default:
						}
					}
					if err != nil {
						return
					}
				}
			}
			streams.Add(2)
			go drain(stdoutPipe)
			go drain(stderrPipe)
			// Observe direct-child exit before starting the output idle grace, as
			// upstream waitForChildProcess does. Cancellation still closes the
			// readers to release a detached writer promptly.
			waitErr := waitForProcessAndPipeDrain(cmd, streams, activity, started, closeOutput, recordShellExit)

			// Upstream finishOutput: stop the pending update, flush one last
			// streamed state, then take the final snapshot.
			output.Finish()
			clearUpdateTimer()
			emitOutputUpdate()
			snapshot := output.Snapshot(true)
			defer func() { _ = output.CloseTempFile() }()

			formatOutput := func(emptyText string) (string, *BashToolDetails) {
				truncation := snapshot.Truncation
				text := cmp.Or(snapshot.Content, emptyText)
				var details *BashToolDetails
				if truncation.Truncated {
					fullPath, fullFailure := outputFileDetails(snapshot)
					details = &BashToolDetails{Truncation: &truncation, FullOutputPath: fullPath, FullOutputError: fullFailure}
					fullOutput := "Full output: " + snapshot.FullOutputPath
					if snapshot.FullOutputError != "" {
						fullOutput = "Could not save the full output: " + snapshot.FullOutputError
					}
					startLine := truncation.TotalLines - truncation.OutputLines + 1
					endLine := truncation.TotalLines
					if truncation.LastLinePartial {
						lastLineSize := FormatSize(int64(output.GetLastLineBytes()))
						text += fmt.Sprintf("\n\n[Showing last %s of line %d (line is %s). %s]",
							FormatSize(int64(truncation.OutputBytes)), startLine, lastLineSize, fullOutput)
					} else if truncation.TruncatedBy == TruncatedByLines {
						text += fmt.Sprintf("\n\n[Showing lines %d-%d of %d. %s]",
							startLine, endLine, truncation.TotalLines, fullOutput)
					} else {
						text += fmt.Sprintf("\n\n[Showing lines %d-%d of %d (%s limit). %s]",
							startLine, endLine, truncation.TotalLines, FormatSize(DefaultMaxBytes), fullOutput)
					}
				}
				return text, details
			}

			appendStatus := func(text, status string) string {
				if text != "" {
					return text + "\n\n" + status
				}
				return status
			}

			if ctxErrOf(ctx) != nil {
				outputText, _ := formatOutput("")
				return agent.AgentToolResult{}, errors.New(appendStatus(outputText, "Command aborted"))
			}
			// The timeout flag is authoritative, so it is checked first, and a
			// timeout or abort throws with empty text (upstream's catch path).
			// Upstream throws whenever the timer fired, including when the shell
			// itself exited first and only its background processes kept the pipes
			// open; the ShellTimeoutError then carries the shell's exit.
			if timedOut.Load() {
				outputText, _ := formatOutput("")
				message := bashTimeoutMessage(timeoutSeconds)
				shellExitMu.Lock()
				deadlineExit := shellExitBeforeDeadline
				shellExitMu.Unlock()
				if !deadlineExit.IsZero() {
					elapsed := math.Round(float64(deadlineExit.Sub(startedAt))/float64(100*time.Millisecond)) / 10
					message += bashShellExitTimeoutMessage(processExitCode(cmd.ProcessState), elapsed)
				}
				if input.Timeout == nil {
					message += " (the default timeout; pass a larger timeout if the command needs longer)"
				}
				return agent.AgentToolResult{}, errors.New(appendStatus(outputText, message))
			}
			if waitErr != nil {
				if ws, ok := errors.AsType[*exec.ExitError](waitErr); ok {
					// A non-zero exit is an isError result, not a thrown error:
					// formatOutput keeps the truncation details and defaults the empty
					// text to "(no output)". Signal terminations use the 128+N shell
					// convention so callers never mistake them for success (upstream
					// maps signals the same way; Windows has no signal status and
					// surfaces the raw code).
					outputText, details := formatOutput("(no output)")
					exitCode := ws.ExitCode()
					if status, ok := ws.Sys().(syscall.WaitStatus); ok && status.Signaled() {
						exitCode = 128 + int(status.Signal())
					}
					var resultDetails json.RawMessage
					if details != nil {
						resultDetails, _ = ai.MarshalJSON(*details)
					}
					return agent.AgentToolResult{
						Content: []ai.Content{ai.TextContent{Text: appendStatus(outputText, fmt.Sprintf("Command exited with code %d", exitCode))}},
						Details: resultDetails,
						IsError: true,
					}, nil
				}
				outputText, _ := formatOutput("")
				return agent.AgentToolResult{}, fmt.Errorf("%s", appendStatus(outputText, waitErr.Error()))
			}

			outputText, details := formatOutput("(no output)")
			var resultDetails json.RawMessage
			if details != nil {
				resultDetails, _ = ai.MarshalJSON(*details)
			}
			return agent.AgentToolResult{
				Content: []ai.Content{ai.TextContent{Text: outputText}},
				Details: resultDetails,
			}, nil
		},
	}
}

// shellEnv assembles the child environment: the process env with PI_*
// session vars stripped, then optionally re-exposed (port of getShellEnv +
// resolveSpawnContext; pi's bin dir prepending is host-specific and unported).
func shellEnv(sessionEnv map[string]string, expose bool) []string {
	env := os.Environ()
	filtered := env[:0]
	for _, entry := range env {
		switch {
		case strings.HasPrefix(entry, "PI_SESSION_ID="),
			strings.HasPrefix(entry, "PI_SESSION_FILE="),
			strings.HasPrefix(entry, "PI_PROVIDER="),
			strings.HasPrefix(entry, "PI_MODEL="),
			strings.HasPrefix(entry, "PI_REASONING_LEVEL="):
			continue
		}
		filtered = append(filtered, entry)
	}
	filtered = prependAgentBinDir(filtered)
	if expose {
		for key, value := range sessionEnv {
			filtered = append(filtered, key+"="+value)
		}
	}
	return filtered
}

// prependAgentBinDir ports the PATH edit in getShellEnv: <agentDir>/bin goes in
// front of the path when it is not listed, so a command can run a tool installed
// there by bare name. The key keeps the spelling the environment uses (`Path` on
// Windows, both spellings appear) and a listed directory is left alone, including
// an empty or delimiter-only value.
func prependAgentBinDir(env []string) []string {
	binDir := filepath.Join(GetAgentDir(), "bin")
	delimiter := string(os.PathListSeparator)
	pathKey := "PATH"
	pathIndex := -1
	for index, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || !strings.EqualFold(key, "path") {
			continue
		}
		pathKey = key
		pathIndex = index
		break
	}
	current := ""
	if pathIndex >= 0 {
		_, current, _ = strings.Cut(env[pathIndex], "=")
	}
	if slices.Contains(strings.Split(current, delimiter), binDir) {
		return env
	}
	if current == "" {
		current = binDir
	} else {
		current = binDir + delimiter + current
	}
	updated := pathKey + "=" + current
	if pathIndex >= 0 {
		env[pathIndex] = updated
		return env
	}
	return append(env, updated)
}

// defaultBashTimeoutSeconds is the timeout of a shell call that names none
// (D407). A variable so tests can shorten it.
var defaultBashTimeoutSeconds = 600.0

// shellSpawnSetupHook runs after spawn and before wait setup; tests slow it to
// pin the timeout clock start (upstream trackDetachedChildPid).
var shellSpawnSetupHook = trackShellChild

// shellTimeoutAfterFunc is time.AfterFunc; tests capture the computed delay.
var shellTimeoutAfterFunc = time.AfterFunc

// bashTimeoutMessage is upstream's `Command timed out after ${timeoutSecs}
// seconds`, where timeoutSecs is String(timeout) carried through the
// "timeout:" error, so a large timeout is never written in exponent form.
func bashTimeoutMessage(timeout float64) string {
	return "Command timed out after " + ai.JSNumberToString(timeout) + " seconds"
}

// bashShellExitTimeoutMessage is bash.ts ShellTimeoutError's shell-exit detail:
// the command's real result when only its background processes were still
// writing output at the deadline (#11613). afterSeconds is rounded to tenths
// with Math.round(ms / 100) / 10 in the reference.
func bashShellExitTimeoutMessage(exitCode int, afterSeconds float64) string {
	return fmt.Sprintf(". The shell exited with code %d after %s seconds, but background processes it started kept writing output until the timeout.",
		exitCode, ai.JSNumberToString(afterSeconds))
}

// processExitCode is the reference's resolvedExitCode: a shell killed by a
// signal reports 128+N, an ordinary exit reports its code, and an unknown state
// reports the reference's 1.
func processExitCode(state *os.ProcessState) int {
	if state != nil {
		if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		if state.Exited() {
			return state.ExitCode()
		}
	}
	return 1
}
