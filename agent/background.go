package agent

// Automatic backgrounding of long tool calls. A foreground call that outlives
// the harness's threshold keeps running instead of freezing the turn: the model
// receives a handle, the process's output keeps going to a file, and one
// notification arrives when it ends.
//
// The decision is the harness's alone. No tool argument, key binding or user
// request moves a call, and nothing lets a caller demand it: the threshold is
// the whole policy.
//
// The pinned reference runs every tool call to completion, so this is pier-only
// (D538). It adds no transcript shape the reference cannot read: the handle is an
// ordinary tool result, and both notices (started, finished) are ordinary user
// messages.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dat267/pier/ai"
)

// ErrBackgrounded marks the outcome whose result is a handle rather than a
// finished call.
var ErrBackgrounded = errors.New("tool call backgrounded")

// backgroundRegistry owns the calls this session moved to the background, so
// they can be cancelled when the session closes and so each reports exactly once.
// A displaced call outlives the turn that started it, and the run, which is the
// whole point; it does not outlive the session.
type backgroundRegistry struct {
	mu    sync.Mutex
	calls []*backgroundCall
	// closed stops new registrations once the session closed the registry.
	closed bool
}

// backgroundCall is one displaced tool call.
type backgroundCall struct {
	handle   ToolCallHandle
	cancel   context.CancelFunc
	finished chan struct{}
	// cancelled marks a per-call cancel request, so cancelling the same handle
	// twice reports false while the call is still winding down. Protected by the
	// registry's mutex.
	cancelled bool
	// result is written before finished closes, and read only after.
	result AgentToolResult
	once   sync.Once
}

// newBackgroundRegistry creates an empty registry.
func newBackgroundRegistry() *backgroundRegistry { return &backgroundRegistry{} }

// backgroundRegistry returns the agent's registry, creating it on first use.
func (a *Agent) backgroundRegistry() *backgroundRegistry {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.backgroundCalls == nil {
		a.backgroundCalls = newBackgroundRegistry()
	}
	return a.backgroundCalls
}

// BackgroundCallCount reports how many displaced tool calls are still running,
// so the host can show it (D538).
func (a *Agent) BackgroundCallCount() int {
	a.mu.Lock()
	registry := a.backgroundCalls
	a.mu.Unlock()
	if registry == nil {
		return 0
	}
	return registry.active()
}

// BackgroundCalls returns a snapshot of the displaced calls still running, in
// the order they were backgrounded, so the host can list them (D870).
func (a *Agent) BackgroundCalls() []ToolCallHandle {
	a.mu.Lock()
	registry := a.backgroundCalls
	a.mu.Unlock()
	if registry == nil {
		return nil
	}
	return registry.handles()
}

// CancelBackgroundCall cancels one running displaced call by its handle. It
// reports false when the handle is not registered or was already cancelled, so
// the agent's cancel tool can distinguish an unknown handle from a repeat.
func (a *Agent) CancelBackgroundCall(id string) bool {
	a.mu.Lock()
	registry := a.backgroundCalls
	a.mu.Unlock()
	if registry == nil {
		return false
	}
	return registry.cancel(id)
}

// CloseBackgroundCalls stops every displaced tool call. It is the session's job
// to call it: a displaced call may outlive its turn and its run, never the
// session.
func (a *Agent) CloseBackgroundCalls() {
	a.mu.Lock()
	registry := a.backgroundCalls
	a.backgroundCalls = nil
	a.mu.Unlock()
	if registry != nil {
		registry.close()
	}
}

// register adds a displaced call, or refuses one once the registry is closed.
func (r *backgroundRegistry) register(call *backgroundCall) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	r.calls = append(r.calls, call)
	return true
}

// unregister drops a call that finished, so a long run does not accumulate them.
func (r *backgroundRegistry) unregister(call *backgroundCall) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index, candidate := range r.calls {
		if candidate == call {
			r.calls = append(r.calls[:index], r.calls[index+1:]...)
			return
		}
	}
}

// cancel requests cancellation of one call by handle, snapshotting the cancel
// function under the lock and calling it after unlocking.
func (r *backgroundRegistry) cancel(id string) bool {
	r.mu.Lock()
	var cancel context.CancelFunc
	for _, call := range r.calls {
		if call.handle.ID != id {
			continue
		}
		if call.cancelled {
			r.mu.Unlock()
			return false
		}
		call.cancelled = true
		cancel = call.cancel
		break
	}
	r.mu.Unlock()
	if cancel == nil {
		return false
	}
	cancel()
	return true
}

// close cancels every displaced call and refuses new ones. A backgrounded call
// outlives its turn and its run but not the session, whose dispose calls this
// (through CloseBackgroundCalls), so a closed pier leaves no orphan process.
func (r *backgroundRegistry) close() {
	r.mu.Lock()
	r.closed = true
	calls := r.calls
	r.calls = nil
	r.mu.Unlock()
	for _, call := range calls {
		call.cancel()
	}
}

// active reports how many displaced calls are still running, for tests and
// teardown assertions.
func (r *backgroundRegistry) active() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

// handles copies the active handles out under the lock; callers get a snapshot
// and never touch the registry's slice.
func (r *backgroundRegistry) handles() []ToolCallHandle {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) == 0 {
		return nil
	}
	handles := make([]ToolCallHandle, len(r.calls))
	for index, call := range r.calls {
		handles[index] = call.handle
		handles[index].Cancelling = call.cancelled
	}
	return handles
}

// outputFilePath names the output file, tolerating a host that supplies no path
// function: the handle then reports no path rather than panicking.
func (p *backgroundPolicy) outputFilePath(toolCallID string) string {
	if p.outputPath == nil {
		return ""
	}
	return p.outputPath(toolCallID)
}

// backgroundOutputPath is where a displaced call's output goes. The host supplies
// it, so the file lives under the agent's own temporary directory rather than the
// working tree.
type backgroundOutputPath func(toolCallID string) string

// backgroundHandle describes the displaced call to the model. It is an ordinary
// tool result: the call has not failed, so it is not an error, and the text says
// plainly what happened and where the output is.
func backgroundHandle(handle ToolCallHandle, threshold int64) AgentToolResult {
	output := handle.OutputPath
	if output == "" {
		output = "a temporary file"
	}
	text := fmt.Sprintf(
		"This call is still running after %d seconds, so it was moved to the background as %s.\n\n"+
			"Its output is being written to %s. You will be told once, when it finishes.\n\n"+
			"Continue with other work; do not wait for it, and do not call it again.",
		threshold, handle.ID, output)
	return AgentToolResult{
		Content: []ai.Content{ai.TextContent{Text: text}},
		Details: backgroundDetails(handle),
	}
}

// backgroundDetails is the handle's structured detail, so a renderer can show it
// without parsing the text.
func backgroundDetails(handle ToolCallHandle) json.RawMessage {
	// Marshal through ai.MarshalJSON so key order and escaping match the rest of
	// the wire (AGENTS.md: final bytes never come from encoding/json).
	encoded, err := ai.MarshalJSON(struct {
		Handle     string `json:"backgroundHandle"`
		ToolCallID string `json:"toolCallId"`
		ToolName   string `json:"toolName"`
		OutputPath string `json:"outputPath"`
	}{handle.ID, handle.ToolCallID, handle.ToolName, handle.OutputPath})
	if err != nil {
		return nil
	}
	return encoded
}

// newBackgroundHandleID builds a short handle id. It is not a session id and
// never enters the transcript as one: it labels a tool result's text and detail.
func newBackgroundHandleID() string {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "bg"
	}
	return "bg-" + hex.EncodeToString(raw[:])
}

// CompletionNotice is the message a finished backgrounded call wakes the model
// with: an ordinary user message, so the transcript keeps a shape the reference
// can already read.
func CompletionNotice(handle ToolCallHandle, result AgentToolResult) ai.Message {
	status := "finished"
	if result.IsError {
		status = "failed"
	}
	var body string
	for _, block := range result.Content {
		body += contentText(block)
	}
	if body == "" {
		body = "(no output)"
	}
	// Name the file, so the agent can read output the notice does not carry, and
	// cap the body so one long call cannot flood the transcript it wakes.
	where := ""
	if handle.OutputPath != "" {
		where = fmt.Sprintf(" The full output is in %s.", handle.OutputPath)
	}
	// How long the call took. A displaced call shows nothing until it finishes, so
	// its duration is part of what the model learns here.
	took := ""
	if !handle.StartedAt.IsZero() {
		took = " in " + formatBackgroundDuration(time.Since(handle.StartedAt))
	}
	text := fmt.Sprintf("Background call %s (%s) %s%s.%s\n\n%s",
		handle.ID, noticeToolName(handle.ToolName), status, took, where, clipBackgroundBody(body))
	return &ai.UserMessage{Content: ai.StringOrBlocks{Text: text}}
}

// StartedNotice is the message a displaced call wakes the model with the moment
// the control returns to it, so the model reads "this is still running" as a
// message of its own rather than only inside the tool result. When the handle
// records its start, the notice also says how long the call spent in the
// foreground before the harness moved it.
func StartedNotice(handle ToolCallHandle) ai.Message {
	where := ""
	if handle.OutputPath != "" {
		where = fmt.Sprintf(" The full output is in %s.", handle.OutputPath)
	}
	took := ""
	if !handle.StartedAt.IsZero() {
		took = " after " + formatBackgroundDuration(time.Since(handle.StartedAt))
	}
	text := fmt.Sprintf("Background call %s (%s) started%s.%s\n\nContinue with other work; "+
		"you will be told again when it finishes.", handle.ID, noticeToolName(handle.ToolName), took, where)
	return &ai.UserMessage{Content: ai.StringOrBlocks{Text: text}}
}

// completionNoticePattern matches the header CompletionNotice and StartedNotice
// write: the handle, the tool, the outcome, an optional " in <duration>" or
// " after <duration>", and the optional output file, then a blank line.
var completionNoticePattern = regexp.MustCompile(
	`^Background call (bg[-0-9a-z]*) \(([^()\n]+)\) (started|finished|failed)` +
		`((?: in| after) (?:\d+h \d+m \d+s|\d+m \d+s|\d+(?:\.\d+)?s))?\.` +
		`((?: The full output is in [^\n]*\.)?)\n\n`)

// ParseCompletionNotice splits a completion notice into its title ("bg-1
// (bash) finished") and its body (the output-file line and the result), so a
// renderer can draw it as the harness's notice rather than as typed input. It
// matches only the exact header CompletionNotice writes, from the first byte.
func ParseCompletionNotice(text string) (title string, body string, ok bool) {
	match := completionNoticePattern.FindStringSubmatchIndex(text)
	if match == nil {
		return "", "", false
	}
	// Groups: handle, tool, status, the optional " in"/" after" duration, the
	// output-file sentence.
	title = text[match[2]:match[3]] + " (" + text[match[4]:match[5]] + ") " + text[match[6]:match[7]]
	if match[8] >= 0 {
		title += text[match[8]:match[9]]
	}
	body = text[match[1]:]
	if where := strings.TrimSpace(text[match[10]:match[11]]); where != "" {
		body = where + "\n\n" + body
	}
	return title, body, true
}

// noticeToolName makes a tool name readable by completionNoticePattern, whose
// header form is `Background call <id> (<tool>) <status>`. The name is wrapped in
// parentheses and the pattern reads it with `[^()\n]+`, so a name carrying a
// paren or a newline could not be read back — and a notice that fails to parse
// leaves its background frame mounted forever (D772). MCP servers name their own
// tools, so the characters must be neutralized rather than assumed absent. The
// substitution is display-only: the handle keeps the real name.
func noticeToolName(name string) string {
	if !strings.ContainsAny(name, "()\n\r") {
		return name
	}
	return strings.Map(func(r rune) rune {
		switch r {
		case '(', ')', '\n', '\r':
			return '-'
		}
		return r
	}, name)
}

// backgroundNoticeBodyLimit is pi's model-facing output limit
// (pi/packages/mcp/src/output-limit.ts: MCP_OUTPUT_MAX_BYTES). A displaced
// call's output reaches the model only through this notice, so it takes the same
// limit an MCP tool result does; the rest stays in the output file it names.
const backgroundNoticeBodyLimit = 20 * 1024

// clipBackgroundBody keeps the start and the end of the body within the limit and
// cuts the middle out, in pi's format: a `…N chars truncated…` marker with a
// warning that states the original size (upstream limitMcpContent). Keeping both
// ends matters because a long call's first lines say what it began and its last
// lines say how it ended; a tail-only cut threw the start away.
func clipBackgroundBody(body string) string {
	if len(body) == 0 || len(body) <= backgroundNoticeBodyLimit {
		return body
	}
	head, tail, removedChars := truncateMiddleBody(body, backgroundNoticeBodyLimit)
	// Math.ceil(totalBytes/4), as the reference estimates tokens.
	tokens := (len(body) + 3) / 4
	return fmt.Sprintf("Warning: truncated output (original token count: %d)\nTotal output lines: %d\n\n%s…%d chars truncated…%s",
		tokens, bodyLineCount(body), head, removedChars, tail)
}

// truncateMiddleBody splits body at pi's truncateMiddle boundaries: the head is
// the first half of maxBytes and the tail the second, each cut on a character
// boundary. It returns the runes cut out, which the marker counts.
func truncateMiddleBody(body string, maxBytes int) (head, tail string, removedChars int) {
	isBoundary := func(index int) bool {
		return index >= len(body) || body[index]&0xc0 != 0x80
	}
	headEnd := maxBytes / 2
	for headEnd > 0 && !isBoundary(headEnd) {
		headEnd--
	}
	tailStart := len(body) - (maxBytes - maxBytes/2)
	for tailStart < len(body) && !isBoundary(tailStart) {
		tailStart++
	}
	if tailStart < headEnd {
		tailStart = headEnd
	}
	return body[:headEnd], body[tailStart:], utf8.RuneCountInString(body[headEnd:tailStart])
}

// bodyLineCount counts lines the way the reference does: a final newline ends the
// last line instead of starting another.
func bodyLineCount(body string) int {
	lines := strings.Count(body, "\n") + 1
	if strings.HasSuffix(body, "\n") {
		lines--
	}
	return lines
}

// completion is a tool call's outcome as its goroutine reports it.
type completion struct {
	result AgentToolResult
	err    error
}

// executeWithBackground runs the call and gives up on waiting once the threshold
// expires. It reports true when it has an outcome for the caller: either a handle
// for a call that outlived the threshold, or the result of one that finished
// first. Both mean the tool has already executed, so the caller must return the
// outcome rather than run the call a second time. It reports false only when there
// is nothing to return, which today is the aborted-cancellation case.
func executeWithBackground(
	ctx context.Context,
	prepared *preparedToolCallValue,
	emit AgentEventSink,
	policy *backgroundPolicy,
) (executedToolCallOutcome, bool) {
	updates := newToolUpdateDispatcher(emit)
	startedAt := time.Now()

	// The call gets its own lifetime. Tying it to ctx would kill a backgrounded
	// process the moment the turn that started it settled, which is the opposite
	// of the point; the registry cancels it when the whole run ends.
	callCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	// The output file is opened before the call starts, not when the handle is
	// built: a call that streams progress must be readable while it runs, which is
	// the whole point of handing the agent a path. It is truncated once here so a
	// reused path cannot show a previous call's output.
	outputPath := policy.outputFilePath(prepared.toolCall.ID)
	output := newBackgroundOutput(outputPath, policy.claimOutput)

	done := make(chan completion, 1)
	go func() {
		var result AgentToolResult
		var err error
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					err = errors.New(panicMessage(recovered))
				}
			}()
			result, err = prepared.tool.Execute(callCtx, prepared.toolCall.ID, prepared.args, func(partialResult AgentToolResult) {
				// Stream the piece into the file as it arrives, so a long call's
				// progress is readable from the handle rather than only its end.
				output.write(backgroundPieceText(partialResult))
				updates.send(AgentEvent{
					Type: ToolExecutionUpdate, ToolCallID: prepared.toolCall.ID,
					ToolName: prepared.toolCall.Name, Args: prepared.toolCall.Arguments,
					PartialResult: partialResult,
				})
			})
		}()
		done <- completion{result: result, err: err}
	}()

	timer := time.NewTimer(policy.threshold)
	defer timer.Stop()
	var finished completion
	select {
	case finished = <-done:
	case <-ctx.Done():
		// The turn was cancelled (Escape) while the call was still in the
		// foreground. The call's own lifetime is detached from ctx so a
		// backgrounded one can outlive the turn, which also means ctx never reaches
		// it: cancel it here and wait for it to unwind, as the plain path does when
		// its tool sees the abort. Waiting only for the call's own stop, which the
		// tool bounds (D178), keeps a stubborn command from outliving the abort.
		cancel()
		finished = <-done
	case <-timer.C:
		return backgroundOutcome(prepared, policy, startedAt, cancel, done, output, updates)
	}
	// Finished in time, or cancelled: hand back exactly what the foreground path
	// produces, and drop the scratch file the call never needed.
	cancel()
	output.discard()
	durationMS := roundDurationMilliseconds(time.Since(startedAt))
	if errFromUpdate := updates.close(); errFromUpdate != nil {
		panic(errFromUpdate)
	}
	if finished.err == nil {
		return executedToolCallOutcome{result: finished.result, isError: finished.result.IsError, durationMS: durationMS}, true
	}
	if ctxDone(ctx) && isContextError(finished.err) {
		finished.err = errors.New("Operation aborted")
	}
	return executedToolCallOutcome{
		result: createErrorToolResult(finished.err.Error()), isError: true, durationMS: durationMS,
	}, true
}

// backgroundOutcome moves a call that outlived the threshold to the background and
// returns its handle outcome. done delivers the call's completion once.
func backgroundOutcome(
	prepared *preparedToolCallValue,
	policy *backgroundPolicy,
	startedAt time.Time,
	cancel context.CancelFunc,
	done chan completion,
	output *backgroundOutput,
	updates *toolUpdateDispatcher,
) (executedToolCallOutcome, bool) {
	// Outlived the threshold: keep the call running and return a handle.
	call := &backgroundCall{cancel: cancel, finished: make(chan struct{})}
	handle := ToolCallHandle{
		ID:         policy.nextID(),
		ToolCallID: prepared.toolCall.ID,
		ToolName:   prepared.toolCall.Name,
		Arguments:  append(json.RawMessage(nil), prepared.toolCall.Arguments...),
		OutputPath: output.path,
		StartedAt:  startedAt,
	}
	handle.Wait = func() AgentToolResult {
		<-call.finished
		return call.result
	}
	handle.Done = handle.Wait
	call.handle = handle

	// Record the result and let whoever waits read it, exactly once.
	go func() {
		finished := <-done
		if finished.err != nil {
			output.writeFailure(finalOutputText(finished.result, finished.err))
		} else {
			output.write(finalOutputText(finished.result, finished.err))
		}
		output.close()
		if finished.err == nil {
			call.result = finished.result
		} else {
			// createErrorToolResult builds the text; the error flag is the caller's
			// to set, as it is on the foreground path.
			failure := createErrorToolResult(finished.err.Error())
			failure.IsError = true
			call.result = failure
		}
		// Unregister before signalling completion, so a caller that Wait returns to
		// never observes the call as still running.
		policy.registry.unregister(call)
		// A listener error has no caller to surface to once the call has
		// outlived its turn.
		_ = updates.close()
		call.once.Do(func() { close(call.finished) })
	}()
	registered := policy.registry != nil && policy.registry.register(call)
	if !registered {
		cancel()
		return executedToolCallOutcome{
			result: createErrorToolResult("Operation aborted"), isError: true,
		}, true
	}
	if policy.onRegister != nil {
		policy.onRegister(handle)
	}
	threshold := int64(policy.threshold / time.Second)
	// The duration is the call's time in the foreground, so its frame reads
	// "Took 30.0s" rather than 0.0s next to "still running after 30 seconds".
	return executedToolCallOutcome{
		result: backgroundHandle(handle, threshold), durationMS: roundDurationMilliseconds(time.Since(startedAt)),
	}, true
}

// backgroundOutput is the file a displaced call's output accumulates in. A
// failure to open it is not fatal: the call still runs, and the handle simply
// reports no path.
type backgroundOutput struct {
	mu   sync.Mutex
	file *os.File
	path string
	// release unregisters the path once the file is closed. The host uses it to
	// mark the file active so the scratch sweep cannot delete output a running
	// call will still name.
	release func()
	// last is what the file holds, so a failure can keep the output before it.
	last string
}

// newBackgroundOutput opens the file, or returns one that discards.
func newBackgroundOutput(path string, claim func(string) func()) *backgroundOutput {
	if path == "" {
		return &backgroundOutput{}
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return &backgroundOutput{}
	}
	output := &backgroundOutput{file: file, path: path}
	if claim != nil {
		output.release = claim(path)
	}
	return output
}

// write replaces the file's contents with text, if there is a file. A partial
// result is the whole result so far, not a delta (upstream's interactive mode
// replaces the shown result with each one), so appending would repeat
// everything already written. An empty piece keeps what the file holds.
func (o *backgroundOutput) write(text string) { o.replace(text, false) }

// writeFailure records a failed call's error. A shell's error already starts
// with its output and replaces the file like a result; an error that does not
// is added after the output streamed so far, so a failure never loses it.
func (o *backgroundOutput) writeFailure(text string) { o.replace(text, true) }

func (o *backgroundOutput) replace(text string, failed bool) {
	if o == nil || text == "" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.file == nil {
		return
	}
	if failed && !strings.HasPrefix(text, strings.TrimSuffix(o.last, "\n")) {
		text = o.last + text
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	_ = o.file.Truncate(0)
	_, _ = o.file.WriteAt([]byte(text), 0)
	o.last = text
}

// close releases the file. The claim's release is host code, so it is taken
// under the lock and called after unlocking, like every other callback here.
func (o *backgroundOutput) close() {
	if o == nil {
		return
	}
	o.mu.Lock()
	if o.file != nil {
		_ = o.file.Close()
		o.file = nil
	}
	release := o.release
	o.release = nil
	o.mu.Unlock()
	if release != nil {
		release()
	}
}

// contentText returns a text block's text for either the value or pointer form
// of ai.TextContent.
func contentText(block ai.Content) string {
	switch text := block.(type) {
	case ai.TextContent:
		return text.Text
	case *ai.TextContent:
		if text != nil {
			return text.Text
		}
	}
	return ""
}

// finalOutputText is what the output file ends with: the call's result, or its
// failure.
func finalOutputText(result AgentToolResult, err error) string {
	if err != nil {
		return err.Error()
	}
	var body strings.Builder
	for _, block := range result.Content {
		body.WriteString(contentText(block))
	}
	return body.String()
}

// backgroundPieceText is the text of one streamed update. A piece with no text
// (an image-only update) writes nothing rather than a blank line.
func backgroundPieceText(result AgentToolResult) string {
	var body strings.Builder
	for _, block := range result.Content {
		body.WriteString(contentText(block))
	}
	return body.String()
}

// discard releases the file and removes it, for a call that finished inside the
// threshold and so never needed an output file. The host's claim on the path goes
// with it: a claim left behind keeps an entry in its active set for the rest of
// the session, and the file it named is gone.
func (o *backgroundOutput) discard() {
	if o == nil {
		return
	}
	o.mu.Lock()
	path := o.path
	if o.file != nil {
		_ = o.file.Close()
		o.file = nil
	}
	release := o.release
	o.release = nil
	o.mu.Unlock()
	if path != "" {
		_ = os.Remove(path)
	}
	if release != nil {
		release()
	}
}

// formatBackgroundDuration renders a call's duration the way the tool frame
// renders "Took" (upstream formatDuration): tenths under a minute, then
// minutes and seconds. Kept byte-identical to the frame's label so the notice
// and the frame never disagree; agent cannot import coding, where that
// formatter lives.
func formatBackgroundDuration(d time.Duration) string {
	seconds := d.Seconds()
	if seconds < 60 {
		return ai.JSNumberToFixed(seconds, 1) + "s"
	}
	totalSeconds := int(seconds)
	minutes := totalSeconds / 60
	remainder := totalSeconds % 60
	if minutes < 60 {
		return fmt.Sprintf("%dm %ds", minutes, remainder)
	}
	return fmt.Sprintf("%dh %dm %ds", minutes/60, minutes%60, remainder)
}
