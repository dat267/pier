package interactive

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/mcp"
	"github.com/dat267/pier/mcp/protocol"
)

// The MCP half of /reload in the composed app: CommandWiring.ReloadMCP
// exchanges the manager, the fresh wiring is installed, and the rebuilt tools
// land in the session registry (upstream session_start reason "reload" +
// _pendingToolNames).

// The first-turn MCP hook runs on the prompt worker: its status and connection
// warnings mutate the transcript tree, so they must be posted to the UI owner
// rather than appended from the worker. Upstream runs the hook on the JS event
// loop, where appendChatThreadText is synchronous.
func TestMCPFirstTurnNoticesApplyOnUIOwner(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	direct := coding.McpExposureDirect
	config := coding.LoadedMcpConfig{Servers: []coding.McpServerEntry{
		{Name: "broken", Config: &coding.McpServerConfig{McpServerConfigBase: coding.McpServerConfigBase{Exposure: &direct}, Command: "unused"}},
		{Name: "slow", Config: &coding.McpServerConfig{McpServerConfigBase: coding.McpServerConfigBase{Exposure: &direct}, Command: "unused"}},
	}}
	release := make(chan struct{})
	manager := coding.NewMcpManagerAsync(context.Background(), coding.McpManagerOptions{
		Config: config,
		Cwd:    app.sessionMgr.GetCwd(),
		CreateTransport: func(entry coding.McpServerEntry, _ string, _ mcp.AuthProvider) (mcp.Transport, error) {
			if entry.Name == "slow" {
				<-release
				return nil, errors.New("released")
			}
			return nil, errors.New("boom")
		},
	})
	defer func() {
		close(release)
		_ = manager.Close(context.Background())
	}()
	app.mcpManager = manager
	app.wireMcpManager(manager)
	waitForConditionWithin(t, func() bool {
		for _, message := range manager.ConnectionErrors() {
			if strings.Contains(message, "broken") {
				return true
			}
		}
		return false
	}, 5*time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	app.handleMCPFirstTurn(manager, ctx)

	before := coding.StripAnsi(strings.Join(app.chat.Render(120), "\n"))
	for _, text := range []string{"MCP servers are still connecting", `MCP server "broken" failed to connect`} {
		if strings.Contains(before, text) {
			t.Fatalf("worker mutated the transcript before the UI loop drained: %q", before)
		}
	}
	waitForConditionWithin(t, func() bool {
		app.ui.RenderNow(true)
		after := coding.StripAnsi(strings.Join(app.chat.Render(120), "\n"))
		return strings.Contains(after, "MCP servers are still connecting") &&
			strings.Contains(after, `MCP server "broken" failed to connect`)
	}, 5*time.Second)
}

// TestMCPToolChangesApplyOnUIOwner pins the Go port's single-writer UI rule for
// the upstream asynchronous MCP registry callbacks.
func TestMCPToolChangesApplyOnUIOwner(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	writeMCPReloadConfig(t, app.mcpAgentDir, `{"mcpServers":{"delayed":{"command":"unused","exposure":"direct"}}}`)
	config := coding.LoadMcpConfig(coding.McpConfigLoadOptions{
		AgentDir: app.mcpAgentDir, Cwd: app.sessionMgr.GetCwd(), ProjectTrusted: true,
	})
	started := make(chan struct{})
	release := make(chan struct{})
	manager := coding.NewMcpManagerAsync(context.Background(), coding.McpManagerOptions{
		Config: config,
		CreateTransport: func(entry coding.McpServerEntry, _ string, _ mcp.AuthProvider) (mcp.Transport, error) {
			close(started)
			<-release
			return newMCPReloadFakeServer(t, entry.Name, []protocol.Tool{{Name: "echo"}}), nil
		},
	})
	defer func() { _ = manager.Close(context.Background()) }()
	app.mcpManager = manager
	app.wireMcpManager(manager)

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("MCP transport did not start")
	}
	close(release)
	if !manager.WaitForDirectTools(context.Background(), 5*time.Second) {
		t.Fatal("MCP connection did not settle")
	}
	if app.session.GetToolDefinition("mcp__delayed__echo") != nil {
		t.Fatal("MCP tools changed session state before the UI loop drained posted work")
	}
	app.ui.RenderNow(true)
	if app.session.GetToolDefinition("mcp__delayed__echo") == nil {
		t.Fatal("MCP tool update was not applied by the UI loop")
	}
}

// TestMCPToolChangesFromReplacedManagerAreDropped follows the session-attempt
// fencing in extensions/mcp/index.ts (upstream 2db5e359b).
func TestMCPToolChangesFromReplacedManagerAreDropped(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	writeMCPReloadConfig(t, app.mcpAgentDir, `{"mcpServers":{"stale":{"command":"unused","exposure":"direct"}}}`)
	config := coding.LoadMcpConfig(coding.McpConfigLoadOptions{
		AgentDir: app.mcpAgentDir, Cwd: app.sessionMgr.GetCwd(), ProjectTrusted: true,
	})
	started := make(chan struct{})
	release := make(chan struct{})
	oldManager := coding.NewMcpManagerAsync(context.Background(), coding.McpManagerOptions{
		Config: config,
		CreateTransport: func(entry coding.McpServerEntry, _ string, _ mcp.AuthProvider) (mcp.Transport, error) {
			close(started)
			<-release
			return newMCPReloadFakeServer(t, entry.Name, []protocol.Tool{{Name: "echo"}}), nil
		},
	})
	defer func() { _ = oldManager.Close(context.Background()) }()
	app.mcpManager = oldManager
	app.wireMcpManager(oldManager)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("old MCP transport did not start")
	}
	close(release)
	if !oldManager.WaitForDirectTools(context.Background(), 5*time.Second) {
		t.Fatal("old MCP connection did not settle")
	}

	newManager := coding.NewMcpManagerAsync(context.Background(), coding.McpManagerOptions{})
	defer func() { _ = newManager.Close(context.Background()) }()
	app.mcpManager = newManager
	app.wireMcpManager(newManager)
	app.ui.RenderNow(true)
	if app.session.GetToolDefinition("mcp__stale__echo") != nil {
		t.Fatal("posted update from a replaced MCP manager restored its stale tool")
	}
}

func TestAppReloadMCPExchangesManager(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	writeMCPReloadConfig(t, app.mcpAgentDir, `{"mcpServers":{"first":{"command":"unused","exposure":"direct"}}}`)
	transport := func(entry coding.McpServerEntry, _ string, _ mcp.AuthProvider) (mcp.Transport, error) {
		server := newMCPReloadFakeServer(t, entry.Name, []protocol.Tool{{Name: "echo"}})
		return server, nil
	}
	app.mcpManager = coding.NewMcpManagerAsync(context.Background(), coding.McpManagerOptions{
		Config:          coding.LoadMcpConfig(coding.McpConfigLoadOptions{AgentDir: app.mcpAgentDir, Cwd: app.sessionMgr.GetCwd(), ProjectTrusted: true}),
		Cwd:             app.sessionMgr.GetCwd(),
		CreateTransport: transport,
	})
	app.wireMcpManager(app.mcpManager)
	if !app.mcpManager.WaitForDirectTools(context.Background(), 5*time.Second) {
		t.Fatal("startup connect did not settle")
	}
	// The rebuild callbacks post onto the renderer (the app loop drains them);
	// this test has no loop, so run the drain directly.
	app.ui.RenderNow(true)
	if app.session.GetToolDefinition("mcp__first__echo") == nil {
		t.Fatal("startup tools did not attach")
	}

	writeMCPReloadConfig(t, app.mcpAgentDir, `{"mcpServers":{"second":{"command":"unused","exposure":"direct"}}}`)
	app.mcpOptionsOverride = func(loaded coding.LoadedMcpConfig) coding.McpManagerOptions {
		return coding.McpManagerOptions{Config: loaded, Cwd: app.sessionMgr.GetCwd(), CreateTransport: transport}
	}
	plan := app.commands.ReloadMCP()
	manager, errors := plan.Build(context.Background())
	plan.Apply(manager)
	if manager == nil {
		t.Fatal("no rebuilt manager")
	}
	if len(errors) != 0 {
		t.Fatalf("reload errors = %v", errors)
	}
	if !manager.WaitForDirectTools(context.Background(), 5*time.Second) {
		t.Fatal("reload connect did not settle")
	}
	app.ui.RenderNow(true)
	if app.session.GetToolDefinition("mcp__second__echo") == nil {
		t.Fatal("reload tools did not attach through the fresh wiring")
	}
	if app.mcpManager != manager {
		t.Fatal("app still holds the old manager")
	}
}

func writeMCPReloadConfig(t *testing.T, agentDir string, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(agentDir, "mcp.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newMCPReloadFakeServer answers initialize and a fixed tools/list over an
// in-memory transport pair (the coding package's fake server fixture is
// test-package-private, so the smallest equivalent lives here).
func newMCPReloadFakeServer(t *testing.T, name string, tools []protocol.Tool) *mcp.InMemoryTransport {
	t.Helper()
	client, server := mcp.CreateInMemoryTransportPair()
	server.OnMessage(func(message mcp.Message) {
		request, ok := message.(*protocol.JsonRpcRequest)
		if !ok {
			return
		}
		go func() {
			var result any
			var failure *protocol.JsonRpcErrorObject
			switch request.Method {
			case "initialize":
				result = map[string]any{
					"protocolVersion": protocol.LatestProtocolVersion,
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": name, "version": "1.0.0"},
				}
			case "tools/list":
				entries := make([]any, 0, len(tools))
				for _, tool := range tools {
					entries = append(entries, map[string]any{
						"name": tool.Name, "description": "test " + tool.Name,
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
					})
				}
				result = map[string]any{"tools": entries}
			case "tools/call":
				result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}}
			default:
				failure = &protocol.JsonRpcErrorObject{Code: protocol.JSONRPCErrorCode.MethodNotFound, Message: "Method not found"}
			}
			response := protocol.JsonRpcResponse{JSONRPC: protocol.JSONRPCVersion, ID: request.ID}
			if failure != nil {
				response.Error = failure
			} else {
				encoded, err := json.Marshal(result)
				if err != nil {
					return
				}
				response.Result = encoded
			}
			_ = server.Send(context.Background(), response)
		}()
	})
	_ = server.Start(context.Background())
	t.Cleanup(func() { _ = client.Close(context.Background()); _ = server.Close(context.Background()) })
	return client
}
