package coding

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/mcp"
	"github.com/dat267/pier/mcp/protocol"
)

// Tests for the asynchronous MCP connect (upstream extensions/mcp: connections
// start at boot without blocking it, the first prompt waits for servers whose
// tools are declared to the model, capped, and late tools attach live).

func TestHasMcpDirectTools(t *testing.T) {
	direct := McpExposureDirect
	codemode := McpExposureCodemode
	entries := []struct {
		name  string
		entry McpServerEntry
		want  bool
	}{
		{"default is codemode", McpServerEntry{Name: "a", Config: &McpServerConfig{Command: "x"}}, false},
		{"server exposure direct", McpServerEntry{Name: "b", Config: &McpServerConfig{Command: "x", Exposure: &direct}}, true},
		{"server exposure codemode", McpServerEntry{Name: "c", Config: &McpServerConfig{Command: "x", Exposure: &codemode}}, false},
		{"per-tool direct", McpServerEntry{Name: "d", Config: &McpServerConfig{Command: "x", ToolExposure: map[string]McpExposure{"search": direct}}}, true},
		{"star pattern direct", McpServerEntry{Name: "e", Config: &McpServerConfig{Command: "x", ToolExposure: map[string]McpExposure{"*": direct}}}, true},
		{"nil config", McpServerEntry{Name: "f"}, false},
	}
	for _, tc := range entries {
		if got := HasMcpDirectTools(tc.entry); got != tc.want {
			t.Errorf("%s: HasMcpDirectTools = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestNewMcpManagerAsyncConnectsInTheBackground: the constructor returns
// before the connections settle, and WaitForDirectTools waits them out. The
// transport is held open so the constructor's return is what proves the
// connect runs in the background; a synchronous constructor would block here
// until the timeout.
func TestNewMcpManagerAsyncConnectsInTheBackground(t *testing.T) {
	direct := McpExposureDirect
	config := LoadedMcpConfig{Servers: []McpServerEntry{
		{Name: "docs", Scope: McpScopeGlobal, Config: &McpServerConfig{Command: "unused", Exposure: &direct}},
	}}
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	constructed := make(chan *McpManager, 1)
	go func() {
		constructed <- NewMcpManagerAsync(context.Background(), McpManagerOptions{
			Config: config,
			CreateTransport: func(entry McpServerEntry, _ string, _ mcp.AuthProvider) (mcp.Transport, error) {
				close(started)
				<-release
				_, client := newMCPFakeServerTools(t, entry.Name, []protocol.Tool{{Name: "echo"}})
				return client, nil
			},
		})
	}()
	var manager *McpManager
	defer func() {
		unblock()
		if manager == nil {
			select {
			case m := <-constructed:
				if m != nil {
					_ = m.Close(context.Background())
				}
			case <-time.After(2 * time.Second):
			}
		}
	}()
	select {
	case manager = <-constructed:
	case <-time.After(2 * time.Second):
		t.Fatal("the constructor waited for its connect instead of returning")
	}
	defer func() { _ = manager.Close(context.Background()) }()
	unblock()
	if !manager.WaitForDirectTools(context.Background(), 10*time.Second) {
		t.Fatal("WaitForDirectTools timed out on a working server")
	}
	if len(manager.DirectTools()) == 0 {
		t.Fatal("no direct tools after the connect settled")
	}
}

// TestWaitForDirectToolsIncludesRegistryCallback follows upstream's ready
// promise, which includes MCP tool registration callbacks.
func TestWaitForDirectToolsIncludesRegistryCallback(t *testing.T) {
	direct := McpExposureDirect
	config := LoadedMcpConfig{Servers: []McpServerEntry{
		{Name: "docs", Scope: McpScopeGlobal, Config: &McpServerConfig{Command: "unused", Exposure: &direct}},
	}}
	transportStarted := make(chan struct{})
	releaseTransport := make(chan struct{})
	callbackStarted := make(chan struct{})
	releaseCallback := make(chan struct{})
	var releaseTransportOnce, releaseCallbackOnce sync.Once
	unblockTransport := func() { releaseTransportOnce.Do(func() { close(releaseTransport) }) }
	unblockCallback := func() { releaseCallbackOnce.Do(func() { close(releaseCallback) }) }
	var callbackCount atomic.Int32
	manager := NewMcpManagerAsync(context.Background(), McpManagerOptions{
		Config: config,
		CreateTransport: func(entry McpServerEntry, _ string, _ mcp.AuthProvider) (mcp.Transport, error) {
			close(transportStarted)
			<-releaseTransport
			_, client := newMCPFakeServerTools(t, entry.Name, []protocol.Tool{{Name: "echo"}})
			return client, nil
		},
		OnToolsChange: func() {
			if callbackCount.Add(1) == 2 {
				close(callbackStarted)
				<-releaseCallback
			}
		},
	})
	defer func() { _ = manager.Close(context.Background()) }()
	defer unblockCallback()
	defer unblockTransport()
	select {
	case <-transportStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("transport did not start")
	}
	unblockTransport()
	select {
	case <-callbackStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("tool registry callback did not start")
	}

	if manager.WaitForDirectTools(context.Background(), time.Millisecond) {
		t.Fatal("direct tools reported ready before their registry callback finished")
	}
	unblockCallback()
	if !manager.WaitForDirectTools(context.Background(), 5*time.Second) {
		t.Fatal("direct tools did not become ready after their registry callback finished")
	}
	if len(manager.DirectTools()) == 0 {
		t.Fatal("no direct tools after registry publication")
	}
}

// TestWaitForDirectToolsTimesOut: a hanging direct server is given up on after
// the timeout (upstream DEFAULT_STARTUP_WAIT_MS), and the wait is false.
func TestWaitForDirectToolsTimesOut(t *testing.T) {
	direct := McpExposureDirect
	config := LoadedMcpConfig{Servers: []McpServerEntry{
		{Name: "slow", Scope: McpScopeGlobal, Config: &McpServerConfig{Command: "unused", Exposure: &direct}},
	}}
	release := make(chan struct{})
	manager := NewMcpManagerAsync(context.Background(), McpManagerOptions{
		Config: config,
		CreateTransport: func(McpServerEntry, string, mcp.AuthProvider) (mcp.Transport, error) {
			<-release
			return nil, context.Canceled
		},
	})
	defer func() {
		close(release)
		_ = manager.Close(context.Background())
	}()
	if manager.WaitForDirectTools(context.Background(), 50*time.Millisecond) {
		t.Fatal("wait reported settled while the transport hung")
	}
}

// TestWaitForDirectToolsSkipsCodemode: servers without declared tools are not
// waited for (upstream waits only for hasDirectTools servers).
func TestWaitForDirectToolsSkipsCodemode(t *testing.T) {
	config := LoadedMcpConfig{Servers: []McpServerEntry{
		{Name: "codemode-only", Scope: McpScopeGlobal, Config: &McpServerConfig{Command: "unused"}},
	}}
	manager := NewMcpManagerAsync(context.Background(), McpManagerOptions{
		Config: config,
		CreateTransport: func(McpServerEntry, string, mcp.AuthProvider) (mcp.Transport, error) {
			return nil, context.Canceled
		},
	})
	defer func() { _ = manager.Close(context.Background()) }()
	if !manager.WaitForDirectTools(context.Background(), 50*time.Millisecond) {
		t.Fatal("waited for a codemode-only server")
	}
}

// TestAttachExtraTools: late MCP tools register into the live session and
// become active unless excluded; repeated snapshots report no newly added names.
func TestAttachExtraTools(t *testing.T) {
	dir := t.TempDir()
	sessions := NewSessionManager(dir, &SessionManagerOptions{SessionDir: dir})
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Model: &ai.Model{ID: "mock", API: "openai-responses", Provider: "openai", ContextWindow: 200000}, StreamFn: mockSessionStreamFn(createAssistantMessageT("reply")),
		Sessions: sessions,
	})
	if err != nil {
		t.Fatal(err)
	}
	before := len(session.ActiveToolNames())
	tool := agent.AgentTool{Name: "mcp__docs__search", Description: "search"}
	added := session.AttachExtraTools([]agent.AgentTool{tool})
	if len(added) != 1 || added[0] != "mcp__docs__search" {
		t.Fatalf("added = %v", added)
	}
	if len(session.ActiveToolNames()) != before+1 {
		t.Fatalf("active = %v", session.ActiveToolNames())
	}
	if session.GetToolDefinition("mcp__docs__search") == nil {
		t.Fatal("definition missing after attach")
	}
	if again := session.AttachExtraTools([]agent.AgentTool{tool}); again != nil {
		t.Fatalf("second attach added %v", again)
	}
}

// TestBeforeFirstTurnRunsOnce: the hook fires on the first turn only.
func TestBeforeFirstTurnRunsOnce(t *testing.T) {
	dir := t.TempDir()
	sessions := NewSessionManager(dir, &SessionManagerOptions{SessionDir: dir})
	calls := 0
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Model: &ai.Model{ID: "mock", API: "openai-responses", Provider: "openai", ContextWindow: 200000}, StreamFn: mockSessionStreamFn(
			createAssistantMessageT("one"), createAssistantMessageT("two")),
		Sessions:        sessions,
		BeforeFirstTurn: func(context.Context) { calls++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.PromptText(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	if err := session.PromptText(context.Background(), "again"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("hook ran %d times, want 1", calls)
	}
}
