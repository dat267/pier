package coding

// Port of pi v1.4.0 modes/rpc/rpc-mode.ts. This runner exposes the
// extension-free stdio command surface, not packages/server's CBOR protocol.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/dat267/pier/ai"
)

// RPCModeOptions supplies the owned input and protocol output streams.
// Input is closed on teardown. Output must remain reserved for this run:
// cancellation can release the owner before an uninterruptible OS write ends.
type RPCModeOptions struct {
	Input  io.ReadCloser
	Output io.Writer
	// ReplaceSession builds the session for a replacement SessionManager
	// (new_session, switch_session, fork, clone). The runner disposes the
	// current session before calling it and subscribes the result. When nil,
	// replacement commands fail explicitly.
	ReplaceSession func(ctx context.Context, manager *SessionManager) (*AgentSession, error)
	// ExportToHtml renders the session branch to an HTML file and returns the
	// resolved path (upstream agent-session.exportToHtml). The interactive
	// package owns the renderer, so the host injects it. When nil, export_html
	// fails explicitly.
	ExportToHtml func(session *AgentSession, outputPath string) (string, error)
	// Stderr receives diagnostics (never stdout, which carries the protocol).
	// Nil writes to os.Stderr.
	Stderr io.Writer
}

type rpcCommand struct {
	ID                 *string `json:"id"`
	Type               string  `json:"type"`
	hasType            bool
	Message            *string           `json:"message"`
	Provider           string            `json:"provider"`
	ModelID            string            `json:"modelId"`
	Level              string            `json:"level"`
	Mode               string            `json:"mode"`
	Images             []ai.ImageContent `json:"images"`
	StreamingBehavior  string            `json:"streamingBehavior"`
	CustomInstructions *string           `json:"customInstructions"`
	Enabled            *bool             `json:"enabled"`
	Command            *string           `json:"command"`
	ExcludeFromContext *bool             `json:"excludeFromContext"`
	Since              *string           `json:"since"`
	Name               *string           `json:"name"`
	ParentSession      *string           `json:"parentSession"`
	SessionPath        *string           `json:"sessionPath"`
	EntryID            *string           `json:"entryId"`
	Position           *string           `json:"position"`
	OutputPath         *string           `json:"outputPath"`
}

type rpcSessionState struct {
	Model                 *ai.Model `json:"model,omitempty"`
	ThinkingLevel         string    `json:"thinkingLevel"`
	IsStreaming           bool      `json:"isStreaming"`
	IsCompacting          bool      `json:"isCompacting"`
	SteeringMode          string    `json:"steeringMode"`
	FollowUpMode          string    `json:"followUpMode"`
	SessionFile           string    `json:"sessionFile,omitempty"`
	SessionID             string    `json:"sessionId"`
	SessionName           string    `json:"sessionName,omitempty"`
	AutoCompactionEnabled bool      `json:"autoCompactionEnabled"`
	MessageCount          int       `json:"messageCount"`
	PendingMessageCount   int       `json:"pendingMessageCount"`
}

type rpcPacket struct {
	data []byte
	done chan error
}

type rpcRuntime struct {
	ctx            context.Context
	cancel         context.CancelFunc
	session        *AgentSession
	replaceSession func(context.Context, *SessionManager) (*AgentSession, error)
	exportToHtml   func(*AgentSession, string) (string, error)
	unsubscribe    func()
	stderr         io.Writer
	// reportedDiagnostics are the diagnostic messages already written to stderr,
	// so a replacement session repeats none of them.
	reportedDiagnostics map[string]bool
	// retiredCredentialWrites are the settlement channels of model runtimes a
	// session replacement retired (pi v1.11.0 7c02f8a91 agent-session-runtime.ts
	// retiredCredentialWrites).
	retiredCredentialWrites []<-chan struct{}
	packets                 chan rpcPacket
	outputMu                sync.Mutex
	outputErr               error
	workers                 sync.WaitGroup
	promptWorkers           sync.WaitGroup
	runCtx                  context.Context
	runCancel               context.CancelFunc
	admission               <-chan struct{}
	promptSlots             chan struct{}
}

// RunRPCMode processes LF-delimited commands until EOF. It owns session
// teardown and drains accepted session writes before returning.
func RunRPCMode(ctx context.Context, session *AgentSession, options RPCModeOptions) (err error) {
	// Materialize lazy run bookkeeping before the owner and prompt workers
	// share the session; its pointer is then stable for state queries.
	session.prompt()
	ctx, cancel := context.WithCancel(ctx)
	stderr := options.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	runtime := &rpcRuntime{
		ctx: ctx, cancel: cancel, session: session, replaceSession: options.ReplaceSession,
		exportToHtml: options.ExportToHtml, stderr: stderr, reportedDiagnostics: map[string]bool{},
		packets: make(chan rpcPacket), promptSlots: make(chan struct{}, 4),
	}
	runtime.bindSession()
	runtime.reportDiagnostics()
	go runtime.writePackets(options.Output)
	// A standard-input file can be in a blocking OS read that Close cannot
	// interrupt on every platform. D235: cancellation releases the owner
	// independently; this reader only forwards bytes and never touches session
	// state. Closing an ordinary pipe releases it immediately.
	context.AfterFunc(ctx, func() { _ = options.Input.Close() })
	defer func() {
		cancel()
		runtime.session.AbortAsync()
		runtime.workers.Wait()
		runtime.unsubscribe()
		runtime.session.Abort(context.Background())
		runtime.session.Dispose()
		runtime.settleCredentialWrites()
		// Upstream's RPC shutdown kills tracked detached shell trees after
		// disposal, including on stdin EOF.
		KillTrackedShellChildren()
		if outputErr := runtime.outputError(); outputErr != nil {
			err = outputErr
		}
		if writeErr := runtime.session.Sessions.FlushWrites(); err == nil {
			err = writeErr
		}
	}()
	type inputLine struct {
		data []byte
		err  error
	}
	lines := make(chan inputLine)
	go func() {
		reader := bufio.NewReader(options.Input)
		for {
			line, readErr := reader.ReadBytes('\n')
			select {
			case lines <- inputLine{line, readErr}:
			case <-ctx.Done():
				return
			}
			if readErr != nil {
				return
			}
		}
	}()
	for {
		var input inputLine
		select {
		case input = <-lines:
		case <-ctx.Done():
			return ctx.Err()
		}
		line, readErr := input.data, input.err
		if len(line) != 0 {
			if err := runtime.handleLine(line); err != nil {
				return err
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

func (r *rpcRuntime) handleLine(line []byte) error {
	var object map[string]json.RawMessage
	// An array is `typeof "object"` in JavaScript, so the reference reaches
	// dispatch with it and answers "Unknown command: undefined". Unmarshalling an
	// array into a map errors, so the object form is probed first and a
	// non-object JSON value is treated as an object with no members.
	trimmed := bytes.TrimSpace(line)
	isJSONObject := len(trimmed) > 0 && trimmed[0] == '{'
	parseErr := error(nil)
	if isJSONObject {
		parseErr = json.Unmarshal(line, &object)
	} else if !json.Valid(line) {
		parseErr = errors.New("invalid JSON")
	}
	if object == nil {
		object = map[string]json.RawMessage{}
	}
	command := rpcCommand{}
	if parseErr == nil {
		var typeErr, idErr error
		if raw, ok := object["type"]; ok {
			typeErr = json.Unmarshal(raw, &command.Type)
			command.hasType = typeErr == nil
		}
		// No nonempty-type guard: rpc-mode.ts dispatches on command.type with no
		// shape check, so a missing or empty type reaches the default branch and
		// answers "Unknown command: undefined" (or "Unknown command: ").
		if raw, ok := object["id"]; ok {
			idErr = json.Unmarshal(raw, &command.ID)
		}
		if typeErr != nil {
			parseErr = typeErr
		} else if idErr != nil {
			parseErr = idErr
		}
	}
	if parseErr != nil {
		return r.respond(rpcCommand{Type: "parse", ID: command.ID}, nil, false, fmt.Errorf("Failed to parse command: %w", parseErr))
	}
	// D235: validate untrusted fields without losing a valid correlation id.
	// Explicit property lookup also preserves JavaScript's case sensitivity.
	for _, field := range []struct {
		name   string
		target any
	}{
		{"message", &command.Message}, {"provider", &command.Provider},
		{"modelId", &command.ModelID}, {"level", &command.Level},
		{"mode", &command.Mode}, {"images", &command.Images},
		{"streamingBehavior", &command.StreamingBehavior},
		{"customInstructions", &command.CustomInstructions},
		{"enabled", &command.Enabled},
		{"command", &command.Command},
		{"excludeFromContext", &command.ExcludeFromContext},
		{"since", &command.Since},
		{"name", &command.Name},
		{"parentSession", &command.ParentSession},
		{"sessionPath", &command.SessionPath},
		{"entryId", &command.EntryID},
		{"position", &command.Position},
		{"outputPath", &command.OutputPath},
	} {
		if raw, ok := object[field.name]; ok {
			if err := json.Unmarshal(raw, field.target); err != nil {
				return r.respond(command, nil, false, fmt.Errorf("Invalid %s: %w", field.name, err))
			}
		}
	}
	if err := command.validate(); err != nil {
		return r.respond(command, nil, false, err)
	}
	if command.Type == "prompt" {
		return r.startPrompt(command)
	}
	// Commands that can block for a long time run off the read loop so a later
	// abort/abort_bash can cancel them (upstream's fire-and-forget
	// handleInputLine does the same).
	if command.Type == "bash" || command.Type == "compact" || command.Type == "export_html" {
		return r.startBlocking(command)
	}
	data, hasData, commandErr := r.handle(command)
	return r.respond(command, data, hasData, commandErr)
}

func (command rpcCommand) validate() error {
	switch command.Type {
	case "prompt", "steer", "follow_up":
		if command.Message == nil {
			return errors.New("message must be a string")
		}
		if command.StreamingBehavior != "" && command.StreamingBehavior != "steer" && command.StreamingBehavior != "followUp" {
			return errors.New("streamingBehavior must be steer or followUp")
		}
	case "set_thinking_level":
		// D404: the reference stores any level; pier rejects one it cannot honor.
		if !IsValidThinkingLevel(command.Level) {
			return errors.New("level must be a valid thinking level")
		}
	case "set_model":
		if command.Provider == "" || command.ModelID == "" {
			return errors.New("provider and modelId must be nonempty strings")
		}
	case "set_session_name":
		if command.Name == nil {
			return errors.New("name must be a string")
		}
	case "bash":
		if command.Command == nil {
			return errors.New("command must be a string")
		}
	case "set_auto_compaction", "set_auto_retry":
		if command.Enabled == nil {
			return errors.New("enabled must be a boolean")
		}
	case "switch_session":
		if command.SessionPath == nil {
			return errors.New("sessionPath must be a string")
		}
	case "fork":
		if command.EntryID == nil {
			return errors.New("entryId must be a string")
		}
	}
	return nil
}

func (r *rpcRuntime) respond(command rpcCommand, data any, hasData bool, commandErr error) error {
	response := jsonEventObject{}
	if command.ID != nil {
		response.add("id", *command.ID)
	}
	response.add("type", "response")
	response.add("command", command.Type)
	response.add("success", commandErr == nil)
	if commandErr != nil {
		response.add("error", commandErr.Error())
	} else if hasData {
		response.add("data", data)
	}
	encoded, err := ai.MarshalJSON(response)
	if err != nil {
		return err
	}
	return r.write(encoded)
}

func (r *rpcRuntime) fail(err error) {
	r.outputMu.Lock()
	if r.outputErr == nil {
		r.outputErr = err
	}
	r.outputMu.Unlock()
	r.cancel()
}

func (r *rpcRuntime) outputError() error {
	r.outputMu.Lock()
	defer r.outputMu.Unlock()
	return r.outputErr
}

// bindSession subscribes the runtime's event forwarder to the current session.
// reportDiagnostics writes the session's prompt and skill diagnostics to stderr,
// skipping the ones already reported. Upstream reports them for every session it
// binds, including a replacement (diagnostics-stderr.ts, v1.6.0, #12115).
func (r *rpcRuntime) reportDiagnostics() {
	if r.stderr == nil || r.session == nil {
		return
	}
	diagnostics := append(r.session.PromptDiagnostics(), r.session.SkillDiagnostics()...)
	if fallback := r.session.ModelFallbackMessage(); fallback != "" {
		diagnostics = append(diagnostics, ResourceDiagnostic{Type: "warning", Message: fallback})
	}
	for _, diagnostic := range diagnostics {
		if diagnostic.Message == "" || r.reportedDiagnostics[diagnostic.Message] {
			continue
		}
		r.reportedDiagnostics[diagnostic.Message] = true
		_, _ = fmt.Fprintln(r.stderr, FormatCLIDiagnostic(CLIDiagnostic{
			Type: diagnostic.Type, Message: diagnostic.Message,
		}))
	}
}

func (r *rpcRuntime) bindSession() {
	r.unsubscribe = r.session.Subscribe(func(event *SessionEvent) {
		encoded, encodeErr := MarshalJSONSessionEvent(event)
		if encodeErr != nil {
			r.fail(encodeErr)
			return
		}
		_ = r.write(encoded)
	})
}

// abortSessionRun matches upstream session.abort: it waits for agent and
// compaction work to settle without touching independently running user Bash.
func (r *rpcRuntime) abortSessionRun() {
	if r.runCancel != nil {
		r.runCancel()
	}
	r.session.AbortTurnAsync()
	_ = r.session.waitForSessionIdle(r.ctx)
	// Preflight has no active run flag yet, but still belongs to this abort.
	// Do not join the general workers: a user bash command is independent.
	r.promptWorkers.Wait()
}

// settleWorkers cancels the current run, aborts bash/compaction/retry and waits
// for in-flight command workers. It runs on the command owner, never a worker.
func (r *rpcRuntime) settleWorkers() {
	if r.runCancel != nil {
		r.runCancel()
	}
	r.session.AbortCompaction()
	r.session.AbortBranchSummary()
	r.session.AbortAsync()
	r.workers.Wait()
}

// installSession replaces the runtime's session (upstream teardownCurrent +
// createRuntime + rebindCurrentSession): it settles and unsubscribes the old
// session, builds a new one through the host factory, then disposes the old
// session and subscribes the replacement. A failed build keeps the settled old
// session bound so the client can continue.
func (r *rpcRuntime) installSession(ctx context.Context, manager *SessionManager) error {
	if r.replaceSession == nil {
		return errors.New("Session replacement is not available in this build")
	}
	if r.unsubscribe != nil {
		r.unsubscribe()
		r.unsubscribe = nil
	}
	r.settleWorkers()
	// The replacement manager shares this write queue (newSessionManager,
	// forkManager), so drain it while the outgoing session is still bound. A
	// write that ran after the replacement would target a session that is gone.
	_ = r.session.Sessions.FlushWrites()
	// switch_session opens the target before this settle, so the outgoing run's
	// last append (or a late queued write) can create the path after that open.
	// Reopening loads the file it left; upstream's teardownCurrent is awaited
	// before createRuntime opens the file, so the reference never sees a stale
	// "absent" decision.
	if manager.SessionFileAppeared() {
		if reopened, err := OpenSession(manager.GetSessionFile(), "", ""); err == nil {
			reopened.SetWriteQueue(manager.GetWriteQueue())
			manager = reopened
		}
	}
	previousModelRuntime := r.session.ModelRuntime()
	created, err := r.replaceSession(ctx, manager)
	if err != nil {
		// Creation failed: keep the (settled) old session bound so the client
		// can continue, rather than leaving the runtime without a session.
		r.bindSession()
		return err
	}
	// A factory may give every session the same model runtime; only a replaced
	// one is retired (pi v1.11.0 7c02f8a91 agent-session-runtime.ts apply).
	if previousModelRuntime != nil && created.ModelRuntime() != previousModelRuntime {
		r.retiredCredentialWrites = append(r.retiredCredentialWrites, previousModelRuntime.Dispose())
	}
	r.session.Dispose()
	created.prompt()
	r.session = created
	r.bindSession()
	// Diagnostics that appeared with the replacement belong to the client's log,
	// not the protocol stream.
	r.reportDiagnostics()
	return nil
}

// settleCredentialWrites waits at shutdown for credential writes in progress,
// including runtimes retired by earlier session replacements (pi v1.11.0
// 7c02f8a91 agent-session-runtime.ts dispose). Bounded so a wedged write does
// not keep the process open.
func (r *rpcRuntime) settleCredentialWrites() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if current := r.session.ModelRuntime(); current != nil {
		_ = current.SettleCredentialWrites(ctx)
	}
	for _, done := range r.retiredCredentialWrites {
		select {
		case <-done:
		case <-ctx.Done():
			return
		}
	}
}

// newSessionManager mirrors upstream newSession: a fresh persisted manager in
// the current session directory, or an in-memory one when the session is not
// persisted.
func (r *rpcRuntime) newSessionManager() *SessionManager {
	current := r.session.Sessions
	persist := current.IsPersisted()
	return NewSessionManager(current.GetCwd(), &SessionManagerOptions{
		SessionDir: current.GetSessionDir(), SessionDirDerived: !current.SessionDirManaged(),
		Persist: &persist, WriteQueue: current.GetWriteQueue(),
	})
}

// forkManager builds the manager for fork/clone (upstream AgentSessionRuntime
// .fork). It returns the selected user text for a "before" fork, or nil for
// "at".
func (r *rpcRuntime) forkManager(entryID string, atPosition bool) (*SessionManager, *string, error) {
	if r.replaceSession == nil {
		return nil, nil, errors.New("Session replacement is not available in this build")
	}
	current := r.session.Sessions
	entry := current.GetEntry(entryID)
	if entry == nil {
		return nil, nil, ErrInvalidForkEntry
	}
	targetLeafID := entryID
	var selectedText *string
	if !atPosition {
		text, ok := UserMessageEntryText(entry)
		if !ok {
			return nil, nil, ErrInvalidForkEntry
		}
		selectedText = &text
		targetLeafID = ""
		if entry.ParentID != nil {
			targetLeafID = *entry.ParentID
		}
	}

	// In-memory sessions branch in place (upstream reuses the same manager).
	if !current.IsPersisted() {
		// The outgoing turn must persist its aborted tail before the shared
		// manager changes branches, not into the replacement branch.
		r.settleWorkers()
		if targetLeafID == "" {
			current.NewSession(nil)
		} else if _, err := current.CreateBranchedSession(targetLeafID); err != nil {
			return nil, nil, err
		}
		return current, selectedText, nil
	}

	currentFile := current.GetSessionFile()
	if currentFile == "" {
		return nil, nil, errors.New("Persisted session is missing a session file")
	}
	if targetLeafID == "" {
		// Fork before the first message: a new session parented to the current
		// file.
		persist := true
		parent := currentFile
		manager := NewSessionManager(current.GetCwd(), &SessionManagerOptions{
			SessionDir: current.GetSessionDir(), SessionDirDerived: !current.SessionDirManaged(),
			Persist: &persist, WriteQueue: current.GetWriteQueue(),
		})
		manager.NewSession(&NewSessionOptions{ParentSession: &parent})
		return manager, selectedText, nil
	}
	if _, err := os.Stat(currentFile); err != nil {
		return nil, nil, errors.New("This session has not been saved yet. Send a message before cloning or forking it.")
	}
	manager, err := OpenSession(currentFile, sessionDirForReplacement(current), current.GetCwd())
	if err != nil {
		return nil, nil, err
	}
	if _, err := manager.CreateBranchedSession(targetLeafID); err != nil {
		return nil, nil, err
	}
	manager.SetWriteQueue(current.GetWriteQueue())
	return manager, selectedText, nil
}

// UserMessageEntryText returns a message entry's user text, and whether the
// entry is a user message at all (upstream extractUserMessageText). RPC and
// interactive forks read the selected text through it.
func UserMessageEntryText(entry *SessionEntry) (string, bool) {
	if entry.Type != "message" {
		return "", false
	}
	message, err := ai.UnmarshalMessage(entry.Message)
	if err != nil {
		return "", false
	}
	user, ok := message.(*ai.UserMessage)
	if !ok {
		return "", false
	}
	return contentTextJoinedNoSep(user.Content), true
}

// D235: one lossless, unbuffered byte handoff backpressures event producers.
// Cancellation releases producers even if the OS writer cannot be interrupted;
// the byte-only pump never reads or mutates session state.
func (r *rpcRuntime) writePackets(output io.Writer) {
	for {
		select {
		case packet := <-r.packets:
			n, err := output.Write(packet.data)
			if err == nil && n != len(packet.data) {
				err = io.ErrShortWrite
			}
			if err != nil {
				r.fail(err)
			}
			packet.done <- err
		case <-r.ctx.Done():
			return
		}
	}
}

func (r *rpcRuntime) write(encoded []byte) error {
	packet := rpcPacket{data: append(encoded, '\n'), done: make(chan error, 1)}
	select {
	case r.packets <- packet:
	case <-r.ctx.Done():
		return r.ctx.Err()
	}
	select {
	case err := <-packet.done:
		return err
	case <-r.ctx.Done():
		return r.ctx.Err()
	}
}

func (r *rpcRuntime) startPrompt(command rpcCommand) error {
	// D235 admits four pending preflights in addition to the accepted turn.
	select {
	case r.promptSlots <- struct{}{}:
	default:
		return r.respond(command, nil, false, errors.New("Too many pending prompts; retry after pending prompt preflight completes"))
	}
	previous := r.admission
	ready := make(chan struct{})
	r.admission = ready
	if r.runCtx == nil || r.runCtx.Err() != nil {
		r.runCtx, r.runCancel = context.WithCancel(r.ctx)
	}
	ctx := r.runCtx
	r.promptWorkers.Add(1)
	r.workers.Go(func() {
		defer r.promptWorkers.Done()
		var released sync.Once
		release := func() { released.Do(func() { close(ready); <-r.promptSlots }) }
		defer release()
		// Admission stays in input order, but only until successful preflight.
		// Abort and queries stay on the command owner while auth performs I/O.
		if previous != nil {
			select {
			case <-previous:
			case <-ctx.Done():
				_ = r.respond(command, nil, false, ctx.Err())
				return
			}
		}
		if err := ctx.Err(); err != nil {
			_ = r.respond(command, nil, false, err)
			return
		}
		accepted := false
		err := r.session.Prompt(ctx, *command.Message, &PromptOptions{
			Images: command.Images, StreamingBehavior: command.StreamingBehavior, Source: "rpc",
			OnAccepted: func(disposition string) {
				accepted = true
				_ = r.respond(command, jsonEventObject{{"disposition", disposition}}, true, nil)
				release()
			},
		})
		if !accepted {
			_ = r.respond(command, nil, false, err)
		}
	})
	return nil
}

// startBlocking runs a command that can outlive one read-loop iteration and
// responds when it finishes.
func (r *rpcRuntime) startBlocking(command rpcCommand) error {
	r.workers.Go(func() {
		data, hasData, commandErr := r.handle(command)
		_ = r.respond(command, data, hasData, commandErr)
	})
	return nil
}

func (r *rpcRuntime) handle(command rpcCommand) (any, bool, error) {
	session := r.session
	switch command.Type {
	case "steer", "follow_up":
		text := ExpandPromptTemplate(session.expandSkillCommand(*command.Message), session.PromptTemplates())
		// Upstream steer/followUp queue whether or not a run is active; an
		// idle queue is delivered with the next prompt.
		if command.Type == "steer" {
			session.Steer(queuedUserMessage(text, command.Images))
		} else {
			session.FollowUp(queuedUserMessage(text, command.Images))
		}
		return jsonEventObject{{"disposition", "queued"}}, true, nil
	case "get_available_models":
		models := session.GetAvailableModels()
		if models == nil {
			models = []*ai.Model{}
		}
		return jsonEventObject{{"models", models}}, true, nil
	case "set_model":
		for _, model := range session.GetAvailableModels() {
			if model.Provider == command.Provider && model.ID == command.ModelID {
				if err := session.SetModel(r.ctx, model, ModelMutationOptions{}); err != nil {
					return nil, false, err
				}
				return model, true, nil
			}
		}
		return nil, false, fmt.Errorf("Model not found: %s/%s", command.Provider, command.ModelID)
	case "cycle_model":
		result, err := session.CycleModel(r.ctx, "forward", ModelMutationOptions{})
		if err != nil {
			return nil, false, err
		}
		if result == nil {
			return nil, true, nil
		}
		return jsonEventObject{{"model", result.Model}, {"thinkingLevel", result.ThinkingLevel}, {"isScoped", result.IsScoped}}, true, nil
	case "get_available_thinking_levels":
		return jsonEventObject{{"levels", session.GetAvailableThinkingLevels()}}, true, nil
	case "set_thinking_level":
		session.SetThinkingLevel(command.Level)
		return nil, false, nil
	case "cycle_thinking_level":
		level, ok := session.CycleThinkingLevel(ModelMutationOptions{})
		if !ok {
			return nil, true, nil
		}
		return jsonEventObject{{"level", level}}, true, nil
	case "set_steering_mode", "set_follow_up_mode":
		// D404: the reference stores and persists any mode string.
		if command.Mode != QueueModeAll && command.Mode != QueueModeOneAtATime {
			return nil, false, errors.New("mode must be all or one-at-a-time")
		}
		if command.Type == "set_steering_mode" {
			session.SetSteeringMode(command.Mode)
		} else {
			session.SetFollowUpMode(command.Mode)
		}
		return nil, false, nil
	case "clear_queue":
		steering, followUp := session.ClearQueue()
		return jsonEventObject{{"steering", steering}, {"followUp", followUp}}, true, nil
	case "new_session":
		manager := r.newSessionManager()
		if command.ParentSession != nil && *command.ParentSession != "" {
			parent := *command.ParentSession
			manager.NewSession(&NewSessionOptions{ParentSession: &parent})
		}
		if err := r.installSession(r.ctx, manager); err != nil {
			return nil, false, err
		}
		return jsonEventObject{{"cancelled", false}}, true, nil
	case "switch_session":
		manager, err := OpenSession(*command.SessionPath, "", "")
		if err != nil {
			return nil, false, err
		}
		if err := AssertSessionCwdExists(manager, session.Sessions.GetCwd()); err != nil {
			return nil, false, err
		}
		manager.SetWriteQueue(session.Sessions.GetWriteQueue())
		if err := r.installSession(r.ctx, manager); err != nil {
			return nil, false, err
		}
		return jsonEventObject{{"cancelled", false}}, true, nil
	case "fork":
		position := "before"
		if command.Position != nil && *command.Position != "" {
			position = *command.Position
		}
		if position != "before" && position != "at" {
			return nil, false, errors.New("position must be before or at")
		}
		manager, selectedText, err := r.forkManager(*command.EntryID, position == "at")
		if err != nil {
			return nil, false, err
		}
		if err := r.installSession(r.ctx, manager); err != nil {
			return nil, false, err
		}
		value := jsonEventObject{}
		if selectedText != nil {
			value.add("text", *selectedText)
		}
		value.add("cancelled", false)
		return value, true, nil
	case "clone":
		leafID := session.Sessions.GetLeafID()
		if leafID == nil {
			return nil, false, errors.New("Cannot clone session: no current entry selected")
		}
		manager, _, err := r.forkManager(*leafID, true)
		if err != nil {
			return nil, false, err
		}
		if err := r.installSession(r.ctx, manager); err != nil {
			return nil, false, err
		}
		return jsonEventObject{{"cancelled", false}}, true, nil
	case "abort":
		r.abortSessionRun()
		return nil, false, nil
	case "compact":
		instructions := ""
		if command.CustomInstructions != nil {
			instructions = *command.CustomInstructions
		}
		result, err := session.CompactSession(r.ctx, instructions)
		if err != nil {
			return nil, false, err
		}
		return rpcCompactionResultValue(result), true, nil
	case "set_auto_compaction":
		session.SetAutoCompactionEnabled(*command.Enabled)
		return nil, false, nil
	case "set_auto_retry":
		// Upstream toggles the persisted setting (settingsManager.setRetryEnabled),
		// which is what the run loop's effective retry reads.
		session.SetRetryEnabled(*command.Enabled)
		return nil, false, nil
	case "abort_retry":
		session.AbortRetry()
		return nil, false, nil
	case "bash":
		exclude := command.ExcludeFromContext != nil && *command.ExcludeFromContext
		options := &ExecuteBashOptions{ExcludeFromContext: exclude}
		if command.ID != nil {
			options.ID = *command.ID
		}
		result, err := session.ExecuteBash(r.ctx, *command.Command, nil, options)
		if err != nil {
			return nil, false, err
		}
		return rpcBashResultValue(result), true, nil
	case "abort_bash":
		session.AbortBash()
		return nil, false, nil
	case "get_session_stats":
		return rpcSessionStatsValue(session.GetSessionStats()), true, nil
	case "export_html":
		if r.exportToHtml == nil {
			return nil, false, errors.New("HTML export is not available in this build")
		}
		outputPath := ""
		if command.OutputPath != nil {
			outputPath = *command.OutputPath
		}
		path, err := r.exportToHtml(session, outputPath)
		if err != nil {
			return nil, false, err
		}
		return jsonEventObject{{"path", path}}, true, nil
	case "get_last_assistant_text":
		// Upstream builds { text } from string | undefined; JSON.stringify drops
		// the undefined value, so no assistant text omits the field.
		value := jsonEventObject{}
		if text := session.GetLastAssistantText(); text != "" {
			value.add("text", text)
		}
		return value, true, nil
	case "get_fork_messages":
		messages := make([]any, 0)
		for _, message := range session.GetUserMessagesForForking() {
			messages = append(messages, jsonEventObject{{"entryId", message.EntryID}, {"text", message.Text}})
		}
		return jsonEventObject{{"messages", messages}}, true, nil
	case "get_entries":
		entries := session.Sessions.GetEntries()
		if entries == nil {
			entries = []SessionEntry{}
		}
		if command.Since != nil {
			index := -1
			for i := range entries {
				if entries[i].ID == *command.Since {
					index = i
					break
				}
			}
			if index == -1 {
				return nil, false, fmt.Errorf("Entry not found: %s", *command.Since)
			}
			entries = entries[index+1:]
		}
		return jsonEventObject{{"entries", entries}, {"leafId", session.Sessions.GetLeafID()}}, true, nil
	case "get_tree":
		return jsonEventObject{{"tree", rpcTreeValue(session.Sessions.GetTree())}, {"leafId", session.Sessions.GetLeafID()}}, true, nil
	case "set_session_name":
		name := ai.JSTrim(*command.Name)
		if name == "" {
			return nil, false, errors.New("Session name cannot be empty")
		}
		session.SetSessionName(name)
		return nil, false, nil
	case "get_messages":
		return jsonEventObject{{"messages", jsonMessageValues(session.Messages())}}, true, nil
	case "get_commands":
		commands := make([]any, 0)
		for _, template := range session.PromptTemplates() {
			// Upstream always sets description from a plain string, which the
			// loader can leave empty.
			value := jsonEventObject{{"name", template.Name}, {"description", template.Description}}
			value.add("source", "prompt")
			value.add("sourceInfo", rpcSourceInfoValue(template.SourceInfo))
			commands = append(commands, value)
		}
		for _, skill := range session.Skills() {
			value := jsonEventObject{{"name", "skill:" + skill.Name}}
			if skill.Description != "" {
				value.add("description", skill.Description)
			}
			value.add("source", "skill")
			value.add("sourceInfo", rpcSourceInfoValue(skill.SourceInfo))
			commands = append(commands, value)
		}
		return jsonEventObject{{"commands", commands}}, true, nil
	case "get_state":
		model := session.Model()
		if !session.HasModel() {
			model = nil
		}
		thinking := cmp.Or(session.ThinkingLevel(), ai.ThinkOff)
		return rpcSessionState{
			Model: model, ThinkingLevel: thinking, IsStreaming: session.IsStreaming(),
			IsCompacting: session.IsCompacting(), SteeringMode: session.SteeringMode(),
			FollowUpMode: session.FollowUpMode(), SessionFile: session.SessionFile(),
			SessionID: session.SessionID(), SessionName: session.SessionName(),
			AutoCompactionEnabled: session.AutoCompactionEnabled(), MessageCount: len(session.Messages()),
			PendingMessageCount: session.PendingMessageCount(),
		}, true, nil
	default:
		if !command.hasType {
			return nil, false, errors.New("Unknown command: undefined")
		}
		return nil, false, fmt.Errorf("Unknown command: %s", command.Type)
	}
}

// rpcSourceInfoValue serializes a resource source with upstream key order.
func rpcSourceInfoValue(info SourceInfo) jsonEventObject {
	value := jsonEventObject{
		{"path", info.Path}, {"source", info.Source}, {"scope", info.Scope}, {"origin", info.Origin},
	}
	if info.BaseDir != "" {
		value.add("baseDir", info.BaseDir)
	}
	return value
}

// rpcSessionStatsValue mirrors the camelCase SessionStats wire shape. An empty
// session file and a nil context usage are omitted, as JSON.stringify drops
// the upstream undefined values.
func rpcSessionStatsValue(stats *SessionStats) jsonEventObject {
	value := jsonEventObject{}
	if stats.SessionFile != "" {
		value.add("sessionFile", stats.SessionFile)
	}
	value.add("sessionId", stats.SessionID)
	value.add("userMessages", stats.UserMessages)
	value.add("assistantMessages", stats.AssistantMessages)
	value.add("toolCalls", stats.ToolCalls)
	value.add("toolResults", stats.ToolResults)
	value.add("totalMessages", stats.TotalMessages)
	value.add("tokens", jsonEventObject{
		{"input", stats.Tokens.Input}, {"output", stats.Tokens.Output},
		{"cacheRead", stats.Tokens.CacheRead}, {"cacheWrite", stats.Tokens.CacheWrite},
		{"total", stats.Tokens.Total},
	})
	value.add("cost", stats.Cost)
	if stats.ContextUsage != nil {
		// Unknown tokens/percent stay null (upstream returns getContextUsage()
		// unchanged, and JSON.stringify keeps the nulls).
		value.add("contextUsage", jsonEventObject{
			{"tokens", stats.ContextUsage.Tokens},
			{"contextWindow", stats.ContextUsage.ContextWindow},
			{"percent", stats.ContextUsage.Percent},
		})
	}
	return value
}

// rpcCompactionResultValue matches the compaction_end result shape.
func rpcCompactionResultValue(result *CompactionResult) jsonEventObject {
	value := jsonEventObject{
		{"summary", result.Summary},
		{"firstKeptEntryId", result.FirstKeptEntryID},
		{"tokensBefore", result.TokensBefore},
	}
	// The reference always sets estimatedTokensAfter before emitting, so it is
	// always present, including a genuine 0.
	value.add("estimatedTokensAfter", result.EstimatedTokensAfter)
	if result.Usage != nil {
		value.add("usage", *result.Usage)
	}
	if len(result.Details) > 0 {
		value.add("details", result.Details)
	}
	return value
}

// rpcBashResultValue drops exitCode when the process was killed and
// fullOutputPath when there was no truncation (upstream's undefined values).
func rpcBashResultValue(result *BashResult) jsonEventObject {
	value := jsonEventObject{{"output", result.Output}}
	if result.ExitCode != nil {
		value.add("exitCode", *result.ExitCode)
	}
	value.add("cancelled", result.Cancelled)
	value.add("truncated", result.Truncated)
	if result.FullOutputPath != "" {
		value.add("fullOutputPath", result.FullOutputPath)
	}
	if result.FullOutputError != "" {
		value.add("fullOutputError", result.FullOutputError)
	}
	return value
}

// rpcTreeValue serializes session tree nodes with upstream key order, omitting
// absent labels.
func rpcTreeValue(nodes []*SessionTreeNode) []any {
	out := make([]any, 0, len(nodes))
	for _, node := range nodes {
		value := jsonEventObject{{"entry", node.Entry}, {"children", rpcTreeValue(node.Children)}}
		if node.HasLabel {
			value.add("label", node.Label)
			if node.LabelTimestamp != "" {
				value.add("labelTimestamp", node.LabelTimestamp)
			}
		}
		out = append(out, value)
	}
	return out
}
