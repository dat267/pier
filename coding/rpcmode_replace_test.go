package coding

// Session-replacement RPC commands: new_session, switch_session, fork, clone
// (pi v1.4.0 modes/rpc/rpc-mode.ts + core/agent-session-runtime.ts).

import (
	"context"
	"errors"
	"io"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

// rpcPersistentSession builds a session whose manager persists into its own
// directory, so it has a session file to open, branch and clone.
func rpcPersistentSession(t *testing.T) *AgentSession {
	t.Helper()
	cwd := t.TempDir()
	persist := true
	manager := NewSessionManager(cwd, &SessionManagerOptions{SessionDir: t.TempDir(), Persist: &persist})
	session, err := NewAgentSession(&SessionConfig{Cwd: cwd, StreamFn: stubStreamFn, Sessions: manager})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

// rpcReplaceFactory recreates a session for a replacement manager the way the
// CLI factory does, restoring the manager's messages.
func rpcReplaceFactory() func(context.Context, *SessionManager) (*AgentSession, error) {
	return func(_ context.Context, manager *SessionManager) (*AgentSession, error) {
		session, err := NewAgentSession(&SessionConfig{Cwd: manager.GetCwd(), StreamFn: stubStreamFn, Sessions: manager})
		if err != nil {
			return nil, err
		}
		session.Agent.SetMessages(manager.Projection().Messages)
		return session, nil
	}
}

func byResponseID(id string) func(map[string]any) bool {
	return func(record map[string]any) bool {
		return record["type"] == "response" && record["id"] == id
	}
}

// pi v1.4.0 new_session starts a fresh session in the current directory and
// rebinds the runtime to it.
func TestRPCNewSession(t *testing.T) {
	session := rpcPersistentSession(t)
	session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "old"}})
	originalID := session.SessionID()

	client := startRPCTestWith(t, session, RPCModeOptions{ReplaceSession: rpcReplaceFactory()})
	client.send(t, `{"id":"n","type":"new_session"}`)
	response := client.until(t, byResponseID("n"))
	if response["success"] != true || response["data"].(map[string]any)["cancelled"] != false {
		t.Fatalf("new_session response = %+v", response)
	}
	client.send(t, `{"id":"state","type":"get_state"}`)
	state := client.until(t, byResponseID("state"))["data"].(map[string]any)
	if state["sessionId"] == originalID {
		t.Fatalf("session id unchanged: %v", state["sessionId"])
	}
	client.send(t, `{"id":"messages","type":"get_messages"}`)
	messages := client.until(t, byResponseID("messages"))["data"].(map[string]any)["messages"].([]any)
	if len(messages) != 0 {
		t.Fatalf("new session should be empty: %+v", messages)
	}
}

// pi v1.4.0 switch_session opens an existing session file and rebinds to it.
func TestRPCSwitchSession(t *testing.T) {
	cwd := t.TempDir()
	persist := true
	target := NewSessionManager(cwd, &SessionManagerOptions{SessionDir: t.TempDir(), Persist: &persist})
	target.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "resumed"}})
	targetPath := target.GetSessionFile()
	if targetPath == "" {
		t.Fatal("target session has no file")
	}

	session := rpcPersistentSession(t)
	client := startRPCTestWith(t, session, RPCModeOptions{ReplaceSession: rpcReplaceFactory()})
	client.send(t, `{"id":"s","type":"switch_session","sessionPath":`+strconv.Quote(targetPath)+`}`)
	response := client.until(t, byResponseID("s"))
	if response["success"] != true || response["data"].(map[string]any)["cancelled"] != false {
		t.Fatalf("switch_session response = %+v", response)
	}
	client.send(t, `{"id":"messages","type":"get_messages"}`)
	messages := client.until(t, byResponseID("messages"))["data"].(map[string]any)["messages"].([]any)
	if len(messages) != 1 || messages[0].(map[string]any)["role"] != "user" {
		t.Fatalf("resumed messages = %+v", messages)
	}
}

// pi v1.4.0 fork with position "before" branches at the message's parent and
// returns its text for resending.
func TestRPCForkBefore(t *testing.T) {
	session := rpcPersistentSession(t)
	session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "first"}})
	session.Sessions.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "test", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "answer"}}, StopReason: ai.StopStop,
	})
	secondID := session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "second"}})
	session.Agent.SetMessages(session.Sessions.Projection().Messages)

	client := startRPCTestWith(t, session, RPCModeOptions{ReplaceSession: rpcReplaceFactory()})
	client.send(t, `{"id":"f","type":"fork","entryId":"`+secondID+`"}`)
	response := client.until(t, byResponseID("f"))
	data := response["data"].(map[string]any)
	if data["text"] != "second" || data["cancelled"] != false {
		t.Fatalf("fork response = %+v", data)
	}
	client.send(t, `{"id":"messages","type":"get_messages"}`)
	messages := client.until(t, byResponseID("messages"))["data"].(map[string]any)["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("forked messages = %+v", messages)
	}
}

// pi v1.4.0 fork with position "at" keeps the named entry and omits selectedText.
func TestRPCForkAt(t *testing.T) {
	session := rpcPersistentSession(t)
	firstID := session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "first"}})
	session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "second"}})
	session.Agent.SetMessages(session.Sessions.Projection().Messages)

	client := startRPCTestWith(t, session, RPCModeOptions{ReplaceSession: rpcReplaceFactory()})
	client.send(t, `{"id":"f","type":"fork","entryId":"`+firstID+`","position":"at"}`)
	response := client.until(t, byResponseID("f"))
	data := response["data"].(map[string]any)
	if _, present := data["text"]; present {
		t.Fatalf("position at should omit text: %+v", data)
	}
	client.send(t, `{"id":"messages","type":"get_messages"}`)
	messages := client.until(t, byResponseID("messages"))["data"].(map[string]any)["messages"].([]any)
	if len(messages) != 1 || messages[0].(map[string]any)["role"] != "user" {
		t.Fatalf("forked messages = %+v", messages)
	}
}

// pi v1.4.0 clone forks at the current leaf.
func TestRPCClone(t *testing.T) {
	session := rpcPersistentSession(t)
	session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "first"}})
	session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "second"}})
	session.Agent.SetMessages(session.Sessions.Projection().Messages)

	client := startRPCTestWith(t, session, RPCModeOptions{ReplaceSession: rpcReplaceFactory()})
	client.send(t, `{"id":"c","type":"clone"}`)
	response := client.until(t, byResponseID("c"))
	if response["success"] != true || response["data"].(map[string]any)["cancelled"] != false {
		t.Fatalf("clone response = %+v", response)
	}
	client.send(t, `{"id":"messages","type":"get_messages"}`)
	messages := client.until(t, byResponseID("messages"))["data"].(map[string]any)["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("cloned messages = %+v", messages)
	}
}

// pi v1.4.0 clone without a leaf fails explicitly.
func TestRPCCloneWithoutEntry(t *testing.T) {
	client := startRPCTestWith(t, rpcPersistentSession(t), RPCModeOptions{ReplaceSession: rpcReplaceFactory()})
	client.send(t, `{"id":"c","type":"clone"}`)
	response := client.until(t, byResponseID("c"))
	if response["success"] != false || response["error"] != "Cannot clone session: no current entry selected" {
		t.Fatalf("clone response = %+v", response)
	}
}

// pi v1.4.0 fork rejects a missing entry and a non-user "before" entry.
func TestRPCForkInvalidEntry(t *testing.T) {
	session := rpcPersistentSession(t)
	assistantID := session.Sessions.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "test", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "answer"}}, StopReason: ai.StopStop,
	})
	client := startRPCTestWith(t, session, RPCModeOptions{ReplaceSession: rpcReplaceFactory()})
	client.send(t, `{"id":"missing","type":"fork","entryId":"nope"}`)
	client.send(t, `{"id":"assistant","type":"fork","entryId":"`+assistantID+`"}`)
	first := client.until(t, byResponseID("missing"))
	second := client.until(t, byResponseID("assistant"))
	for _, response := range []map[string]any{first, second} {
		if response["success"] != false || response["error"] != "Invalid entry ID for forking" {
			t.Fatalf("fork response = %+v", response)
		}
	}
}

// pi v1.4.0 replacement commands fail explicitly when the host supplies no
// factory (the session cannot be rebuilt).
func TestRPCSessionReplacementUnavailable(t *testing.T) {
	session := rpcPersistentSession(t)
	session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "entry"}})
	client := startRPCTest(t, session)
	client.send(t, `{"id":"n","type":"new_session"}`)
	client.send(t, `{"id":"c","type":"clone"}`)
	for _, id := range []string{"n", "c"} {
		response := client.until(t, byResponseID(id))
		if response["success"] != false || response["error"] != "Session replacement is not available in this build" {
			t.Fatalf("replacement response = %+v", response)
		}
	}
}

// pi v1.4.0 forks an in-memory session in place: the same manager is branched
// and there is still no session file afterwards.
func TestRPCForkInMemory(t *testing.T) {
	session := rpcTestSession(t)
	session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "first"}})
	secondID := session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "second"}})
	session.Agent.SetMessages(session.Sessions.Projection().Messages)

	client := startRPCTestWith(t, session, RPCModeOptions{ReplaceSession: rpcReplaceFactory()})
	client.send(t, `{"id":"f","type":"fork","entryId":"`+secondID+`"}`)
	if response := client.until(t, byResponseID("f")); response["success"] != true {
		t.Fatalf("fork response = %+v", response)
	}
	client.send(t, `{"id":"state","type":"get_state"}`)
	state := client.until(t, byResponseID("state"))["data"].(map[string]any)
	if _, present := state["sessionFile"]; present {
		t.Fatalf("in-memory fork should have no session file: %+v", state)
	}
	client.send(t, `{"id":"messages","type":"get_messages"}`)
	messages := client.until(t, byResponseID("messages"))["data"].(map[string]any)["messages"].([]any)
	if len(messages) != 1 {
		t.Fatalf("forked messages = %+v", messages)
	}
}

// A failed replacement keeps the settled old session bound so the client can
// keep working.
func TestRPCReplacementFailureKeepsSession(t *testing.T) {
	session := rpcPersistentSession(t)
	session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "kept"}})
	session.Agent.SetMessages(session.Sessions.Projection().Messages)
	originalID := session.SessionID()
	failing := func(context.Context, *SessionManager) (*AgentSession, error) {
		return nil, errors.New("boom")
	}
	client := startRPCTestWith(t, session, RPCModeOptions{ReplaceSession: failing})
	client.send(t, `{"id":"n","type":"new_session"}`)
	response := client.until(t, byResponseID("n"))
	if response["success"] != false || response["error"] != "boom" {
		t.Fatalf("new_session response = %+v", response)
	}
	client.send(t, `{"id":"state","type":"get_state"}`)
	state := client.until(t, byResponseID("state"))["data"].(map[string]any)
	if state["sessionId"] != originalID {
		t.Fatalf("session should be preserved: %+v", state)
	}
	client.send(t, `{"id":"messages","type":"get_messages"}`)
	messages := client.until(t, byResponseID("messages"))["data"].(map[string]any)["messages"].([]any)
	if len(messages) != 1 {
		t.Fatalf("session messages = %+v", messages)
	}
}

// pi v1.10.0 23b38e60d core/agent-session-runtime.ts fork opens the persisted
// branch with `SessionManager.open(currentSessionFile, sessionDir, this.cwd)`,
// keeping the cwd the session runs in even when the header names another one.
func TestRPCForkKeepsTheRuntimeCwdOverTheHeaderCwd(t *testing.T) {
	cwdA := t.TempDir()
	cwdB := t.TempDir()
	persist := true
	source := NewSessionManager(cwdA, &SessionManagerOptions{SessionDir: t.TempDir(), Persist: &persist})
	source.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "first"}})
	source.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "test", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "answer"}}, StopReason: ai.StopStop,
	})
	entryID := source.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "second"}})
	if err := source.FlushWrites(); err != nil {
		t.Fatal(err)
	}
	manager, err := OpenSession(source.GetSessionFile(), "", cwdB)
	if err != nil {
		t.Fatal(err)
	}
	session, err := NewAgentSession(&SessionConfig{Cwd: cwdB, StreamFn: stubStreamFn, Sessions: manager})
	if err != nil {
		t.Fatal(err)
	}
	var builtCwd string
	replace := func(_ context.Context, next *SessionManager) (*AgentSession, error) {
		builtCwd = next.GetCwd()
		created, err := NewAgentSession(&SessionConfig{Cwd: next.GetCwd(), StreamFn: stubStreamFn, Sessions: next})
		if err != nil {
			return nil, err
		}
		created.Agent.SetMessages(next.Projection().Messages)
		return created, nil
	}
	client := startRPCTestWith(t, session, RPCModeOptions{ReplaceSession: replace})
	client.send(t, `{"id":"f","type":"fork","entryId":`+strconv.Quote(entryID)+`}`)
	response := client.until(t, byResponseID("f"))
	if response["success"] != true {
		t.Fatalf("fork response = %+v", response)
	}
	if builtCwd != cwdB {
		t.Fatalf("forked session cwd = %q, want runtime cwd %q", builtCwd, cwdB)
	}
}

// pi v1.11.0 7c02f8a91 core/agent-session-runtime.ts apply + dispose: a
// session replacement retires only a model runtime it actually replaces, does
// not wait for that runtime's in-flight OAuth refresh, and process exit waits
// for its credential write to be saved.
func TestRPCReplacementRetiresReplacedModelRuntime(t *testing.T) {
	store := newMemoryCredentialStore()
	seedExpiredOAuth(store, "alpha")
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseRefresh := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseRefresh()
	var refreshCalls atomic.Int32
	provider := oauthRefreshTestProvider("alpha", func(context.Context, *ai.OAuthCredential) (*ai.OAuthCredential, error) {
		close(started)
		<-release
		return &ai.OAuthCredential{Access: "new-access", Refresh: "new-refresh", Expires: time.Now().Add(time.Hour).UnixMilli()}, nil
	}, &refreshCalls)
	runtimeA := newOAuthDisposeTestRuntime(t, store, provider)
	runtimeB, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true, RefreshOnCreate: new(false), Credentials: newMemoryCredentialStore(),
	})
	if err != nil {
		t.Fatal(err)
	}

	cwd := t.TempDir()
	persist := false
	manager := NewSessionManager(cwd, &SessionManagerOptions{Persist: &persist})
	sessionA, err := NewAgentSession(&SessionConfig{
		Cwd: cwd, StreamFn: stubStreamFn, Sessions: manager,
		Control: &AgentSessionControl{ModelRuntime: runtimeA},
	})
	if err != nil {
		t.Fatal(err)
	}

	authDone := make(chan error, 1)
	go func() {
		_, err := runtimeA.GetAuth("alpha", nil)
		authDone <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("OAuth refresh did not start")
	}

	input, writer := io.Pipe()
	output := make(rpcTestOutput, 128)
	options := RPCModeOptions{
		Input: input, Output: output,
		ReplaceSession: func(_ context.Context, next *SessionManager) (*AgentSession, error) {
			created, err := NewAgentSession(&SessionConfig{
				Cwd: next.GetCwd(), StreamFn: stubStreamFn, Sessions: next,
				Control: &AgentSessionControl{ModelRuntime: runtimeB},
			})
			if err != nil {
				return nil, err
			}
			created.Agent.SetMessages(next.Projection().Messages)
			return created, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = RunRPCMode(ctx, sessionA, options)
	}()
	defer func() {
		releaseRefresh()
		cancel()
		writer.Close()
		select {
		case <-done:
		case <-time.After(6 * time.Second):
			t.Error("RPC did not stop")
		}
	}()
	client := &rpcTestClient{input: writer, output: output}
	client.send(t, `{"id":"n","type":"new_session"}`)
	response := client.until(t, byResponseID("n"))
	if response["success"] != true {
		t.Fatalf("new_session response = %+v", response)
	}

	// The replaced runtime is retired synchronously: no new refresh starts from
	// getAuth or refresh while the earlier write is still in flight.
	if _, err := runtimeA.GetAuth("alpha", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("retired runtime GetAuth error = %v, want context.Canceled", err)
	}
	allowNetwork := true
	result, err := runtimeA.Refresh(context.Background(), &ModelsRefreshCallOptions{AllowNetwork: &allowNetwork})
	if err != nil {
		t.Fatalf("retired runtime Refresh error = %v", err)
	}
	if !result.Aborted {
		t.Fatal("retired runtime Refresh not aborted")
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("OAuth refresh calls after replacement = %d, want 1", got)
	}

	// Exit waits for the retired runtime's credential write.
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("RPC exited before the retired runtime's credential write finished")
	case <-time.After(100 * time.Millisecond):
	}
	releaseRefresh()
	select {
	case <-authDone:
	case <-time.After(time.Second):
		t.Fatal("GetAuth did not return after the refresh was released")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RPC did not finish after the retired credential write was saved")
	}
	if runErr != nil {
		t.Fatalf("RunRPCMode error = %v", runErr)
	}
	credential, err := store.Read(context.Background(), "alpha")
	if err != nil || credential == nil || credential.OAuth == nil || credential.OAuth.Refresh != "new-refresh" {
		t.Fatalf("rotated credential = %+v, err = %v", credential, err)
	}
}

// pi v1.11.0 7c02f8a91 core/agent-session-runtime.ts apply: a factory that
// gives every session the same model runtime keeps it usable after replacement.
func TestRPCReplacementKeepsSharedModelRuntimeUsable(t *testing.T) {
	runtime := runtimeWithProviders(t, stubProvider("alpha"))
	cwd := t.TempDir()
	persist := false
	manager := NewSessionManager(cwd, &SessionManagerOptions{Persist: &persist})
	session, err := NewAgentSession(&SessionConfig{
		Cwd: cwd, StreamFn: stubStreamFn, Sessions: manager,
		Control: &AgentSessionControl{ModelRuntime: runtime},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := startRPCTestWith(t, session, RPCModeOptions{
		ReplaceSession: func(_ context.Context, next *SessionManager) (*AgentSession, error) {
			created, err := NewAgentSession(&SessionConfig{
				Cwd: next.GetCwd(), StreamFn: stubStreamFn, Sessions: next,
				Control: &AgentSessionControl{ModelRuntime: runtime},
			})
			if err != nil {
				return nil, err
			}
			created.Agent.SetMessages(next.Projection().Messages)
			return created, nil
		},
	})
	client.send(t, `{"id":"n","type":"new_session"}`)
	if response := client.until(t, byResponseID("n")); response["success"] != true {
		t.Fatalf("new_session response = %+v", response)
	}
	if _, err := runtime.GetAuth("alpha", &ModelRuntimeAuthOverrides{APIKey: "sk-after", APIKeySet: true}); err != nil {
		t.Fatalf("shared runtime was retired by replacement: %v", err)
	}
}
