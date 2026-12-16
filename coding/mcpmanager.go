package coding

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/mcp"
	"github.com/dat267/pier/mcp/protocol"
)

// McpManager owns the configured MCP servers for one session: it connects the
// enabled ones, exposes their `direct` tools as agent tools, and closes every
// connection.
//
// Upstream's extension runtime manages the same connections and additionally
// gives tools to codemode and to `tool_search`; the port has neither, so
// `codemode`, `deferred` and `hidden` tools are registered but not exposed
// (D185). Connections start without blocking the boot (NewMcpManagerAsync);
// the first prompt waits for the direct-tool servers, bounded, and late tools
// attach to the live session through the CLI wiring (D195).

// McpManagerOptions are McpManager inputs.
type McpManagerOptions struct {
	// Config is the merged mcp.json configuration.
	Config LoadedMcpConfig
	Cwd    string
	// CreateTransport builds a server's transport (default: McpDefaultTransport).
	CreateTransport McpTransportFactory
	Credentials     McpOAuthCredentialStore
	// ProviderToken returns the token of a `/login` provider.
	ProviderToken func(ctx context.Context, provider string) (string, error)
	// OnToolsChange fires after every tool-set rebuild (the CLI wiring attaches
	// late tools to the live session with it).
	OnToolsChange func()
}

// McpManager is the per-session MCP server set.
type McpManager struct {
	mu          sync.Mutex
	connections []*McpServerConnection
	tools       []agent.AgentTool
	options     McpManagerOptions
	// onToolsChange fires after every tool-set rebuild: the CLI wiring attaches
	// late tools to the live session; the session-attached manager re-attaches
	// after every rebuild, `/reload` included (upstream _pendingToolNames).
	onToolsChange func()
	// rebuildStarted numbers each rebuild as it starts; published is the
	// number of the newest rebuild whose tool set is in tools.
	rebuildStarted uint64
	published      uint64
	// attachMu orders AttachTo's read-and-attach steps.
	attachMu sync.Mutex
	// rebuildMu serializes tool-set rebuilds so toolOwners stays consistent.
	rebuildMu sync.Mutex
	// toolOwners maps each assigned MCP tool name to the <server>\x00<tool> it
	// belongs to, persisting across rebuilds like upstream toolOwners so a
	// colliding tool keeps its hashed name when the owner withdraws.
	toolOwners map[string]string
}

// NewMcpManager connects every enabled server (in configuration order), waits
// for the connections to settle, and builds the direct tool set. Connections
// are attempted concurrently; a server that fails stays in the set with its
// failed state and error.
func NewMcpManager(ctx context.Context, options McpManagerOptions) *McpManager {
	manager, wait := newMcpManager(ctx, options)
	wait.Wait()
	manager.rebuildTools()
	return manager
}

// NewMcpManagerAsync starts every enabled connection (in configuration order)
// and returns before they settle: the CLI boots the UI while the connects run
// in the background, the first prompt waits for the direct-tool servers, and
// late tools attach live (upstream extensions/mcp: the connections start
// asynchronously and the ready promises are awaited, bounded, at
// before_agent_start).
func NewMcpManagerAsync(ctx context.Context, options McpManagerOptions) *McpManager {
	manager, _ := newMcpManager(ctx, options)
	manager.rebuildTools()
	return manager
}

// newMcpManager builds the manager and starts every connect, returning the
// WaitGroup the synchronous variant waits on.
func newMcpManager(ctx context.Context, options McpManagerOptions) (*McpManager, *sync.WaitGroup) {
	manager := &McpManager{options: options, onToolsChange: options.OnToolsChange, toolOwners: map[string]string{}}
	if manager.options.CreateTransport == nil {
		manager.options.CreateTransport = McpDefaultTransport
	}
	if manager.options.Credentials == nil {
		manager.options.Credentials = NewMemoryMcpOAuthCredentialStore()
	}
	entries := make([]McpServerEntry, 0, len(options.Config.Servers))
	for _, entry := range options.Config.Servers {
		if entry.Config.Enabled != nil && !*entry.Config.Enabled {
			continue
		}
		entries = append(entries, entry)
	}
	connections := make([]*McpServerConnection, len(entries))
	var wait sync.WaitGroup
	for index, entry := range entries {
		connection := NewMcpServerConnection(McpServerConnectionOptions{
			Entry:           entry,
			Cwd:             options.Cwd,
			CreateTransport: manager.options.CreateTransport,
			Credentials:     manager.options.Credentials,
			ProviderToken:   options.ProviderToken,
			OnTools:         func(*McpServerConnection) { manager.rebuildTools() },
		})
		connections[index] = connection
		wait.Go(func() {
			_, _ = connection.GetClient(ctx)
		})
	}
	// The connections publish before any can settle, so both variants see the
	// full set immediately; the write takes the manager mutex because a connect
	// goroutine can settle and call rebuildTools before this returns.
	manager.mu.Lock()
	manager.connections = connections
	manager.mu.Unlock()
	return manager, &wait
}

// Connections are the configured connections, in mcp.json order.
func (m *McpManager) Connections() []*McpServerConnection {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*McpServerConnection{}, m.connections...)
}

// DirectTools are the tools exposed to the model (exposure `direct`).
func (m *McpManager) DirectTools() []agent.AgentTool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]agent.AgentTool{}, m.tools...)
}

// McpStartupWaitMs bounds the first prompt's wait for the direct-tool servers
// (upstream DEFAULT_STARTUP_WAIT_MS = 10_000).
const McpStartupWaitMs = 10_000

// SetOnToolsChange installs (or clears) the tool-set-change callback. When
// installed before AttachSession, it owns updates so interactive callers can
// marshal session mutations to the UI loop; otherwise AttachSession installs
// direct session attachment.
func (m *McpManager) SetOnToolsChange(onToolsChange func()) {
	m.mu.Lock()
	m.onToolsChange = onToolsChange
	m.mu.Unlock()
}

// AttachSession binds the session the manager serves. If no callback was
// supplied, every tool-set build activates into the live session directly
// (upstream the extension's registry refresh). A callback installed first
// owns that update, allowing interactive callers to post it to the UI loop.
// The manager is CLI-owned, so the session holds no reference back.
func (m *McpManager) AttachSession(session *AgentSession) {
	m.mu.Lock()
	if m.onToolsChange == nil {
		m.onToolsChange = func() { _ = m.AttachTo(session) }
	}
	m.mu.Unlock()
	_ = m.AttachTo(session)
}

// AttachTo attaches the manager's current direct tools to the session. The
// rebuild callbacks of servers that connect at once call it concurrently; the
// tool set is read under attachMu, so the attach that runs last attaches the
// newest set, and an older set read earlier cannot land after it.
func (m *McpManager) AttachTo(session *AgentSession) []string {
	m.attachMu.Lock()
	defer m.attachMu.Unlock()
	return session.AttachExtraTools(m.DirectTools())
}

// McpSessionFactory builds a fresh manager from re-read config (upstream the
// extension's session_start handler re-running loadConfig).
type McpSessionFactory func(ctx context.Context, config LoadedMcpConfig) *McpManager

// ReloadMCPExchange shuts the old manager down and starts a fresh one from a
// re-read config (upstream reload(): session_shutdown invalidates the old
// extension's connections and session_start reconnects them). The factory
// carries the CLI's transport/provider wiring; nil keeps the old manager's
// options with new config.
func ReloadMCPExchange(ctx context.Context, manager *McpManager, factory McpSessionFactory, config LoadedMcpConfig, fallback func(entry McpServerEntry, cwd string, auth mcp.AuthProvider) (mcp.Transport, error)) *McpManager {
	_ = manager.Close(ctx)
	if factory != nil {
		return factory(ctx, config)
	}
	options := manager.options
	options.Config = config
	if options.CreateTransport == nil && fallback != nil {
		options.CreateTransport = fallback
	}
	return NewMcpManagerAsync(ctx, options)
}

// Errors reports the config errors plus every failed connection's message.
func (m *McpManager) Errors() []string {
	errors := append([]string{}, m.options.Config.Errors...)
	return append(errors, m.ConnectionErrors()...)
}

// ConnectionErrors reports only the failed connections' messages (the config
// errors surface at boot, before any connection can have settled).
func (m *McpManager) ConnectionErrors() []string {
	var errors []string
	for _, connection := range m.Connections() {
		connection.mu.Lock()
		message := connection.Error
		failed := connection.State == McpServerFailed && message != ""
		connection.mu.Unlock()
		if failed {
			errors = append(errors, "MCP server \""+connection.Name()+"\" failed to connect: "+message)
		}
	}
	return errors
}

// Close stops every connection.
func (m *McpManager) Close(ctx context.Context) error {
	for _, connection := range m.Connections() {
		_ = connection.Close(ctx)
	}
	return nil
}

// rebuildTools recomputes the direct tool set from the current tool lists
// (upstream registers a definition per tool and exposes the direct ones).
func (m *McpManager) rebuildTools() {
	m.rebuildMu.Lock()
	m.mu.Lock()
	m.rebuildStarted++
	generation := m.rebuildStarted
	connections := append([]*McpServerConnection{}, m.connections...)
	owners := maps.Clone(m.toolOwners)
	m.mu.Unlock()
	tools := []agent.AgentTool{}
	for _, connection := range connections {
		connection.mu.Lock()
		connected := connection.State == McpServerConnected
		connection.mu.Unlock()
		if !connected {
			continue
		}
		name := connection.Name()
		config := connection.Entry.Config
		connection.mu.Lock()
		serverTools := append([]protocol.Tool{}, connection.Tools...)
		timeoutMs := connection.TimeoutMs()
		connection.mu.Unlock()
		// Upstream's `plain` list: every distinct name the server offers, mapped
		// through createMcpToolName with no taken check. A candidate it holds
		// twice means two of the server's tools sanitize to one name, and both
		// get the hash suffix, so the plain name never depends on the order of
		// the list (index.ts registerTools).
		plainCounts := map[string]int{}
		seenPlain := map[string]bool{}
		for _, tool := range serverTools {
			if seenPlain[tool.Name] {
				continue
			}
			seenPlain[tool.Name] = true
			plainCounts[CreateMcpToolName(name, tool.Name, nil)]++
		}
		current := map[string]bool{}
		for _, tool := range serverTools {
			owner := name + "\x00" + tool.Name
			toolName := CreateMcpToolName(name, tool.Name, func(candidate string) bool {
				existing, assigned := owners[candidate]
				return (assigned && existing != owner) || current[candidate] || plainCounts[candidate] > 1
			})
			owners[toolName] = owner
			current[toolName] = true
			// A direct tool whose parameter names providers reject would make every
			// request fail, so it is never declared: upstream demotes it to
			// codemode, which this port has no scripts for, so it is left out
			// (extensions/mcp/index.ts isDemoted).
			if McpToolExposure(config, tool.Name) != McpExposureDirect || !McpInputSchemaDeclarable(tool.InputSchema) {
				continue
			}
			connection := connection
			tool := tool
			tools = append(tools, CreateMcpToolDefinition(McpToolDefinitionOptions{
				Server:    name,
				Tool:      tool,
				Name:      toolName,
				TimeoutMs: timeoutMs,
				GetClient: func(ctx context.Context) (McpToolCaller, error) {
					client, err := connection.GetClient(ctx)
					if err != nil {
						return nil, err
					}
					return mcpClientCaller{client: client}, nil
				},
				ReadableResources: func() bool {
					connection.mu.Lock()
					defer connection.mu.Unlock()
					return connection.HasResources
				},
			}))
		}
	}
	m.mu.Lock()
	// Servers that connect at once rebuild concurrently. A rebuild that started
	// later read every connection after this one began, and each connect
	// rebuilds after it settles, so once a later rebuild has published, this
	// older set may lack a server and must not replace it.
	if generation < m.published {
		m.mu.Unlock()
		m.rebuildMu.Unlock()
		return
	}
	m.published = generation
	m.tools = tools
	m.toolOwners = owners
	changed := m.onToolsChange
	m.mu.Unlock()
	m.rebuildMu.Unlock()
	// Delivered outside the lock: the callback re-enters the manager via
	// DirectTools (the no-user-code-under-a-lock rule).
	if changed != nil {
		changed()
	}
}

// HasMcpDirectTools reports whether any of the entry's tools are declared to
// the model, so the first prompt waits for the connection (upstream
// hasDirectTools: the configured exposures contain "direct" — the server-level
// exposure or any toolExposure value, including a `*` pattern).
func HasMcpDirectTools(entry McpServerEntry) bool {
	if entry.Config == nil {
		return false
	}
	if entry.Config.Exposure != nil && *entry.Config.Exposure == McpExposureDirect {
		return true
	}
	for _, exposure := range entry.Config.ToolExposure {
		if exposure == McpExposureDirect {
			return true
		}
	}
	return false
}

// WaitForDirectTools waits until every connection whose configured exposures
// contain `direct` has settled (connected, failed, needs-auth or closed —
// upstream awaits the ready promises, which settle on connect or failure and
// are not restarted by a later drop). It reports false when the timeout
// expires or ctx is canceled first; the still-connecting servers keep
// connecting in the background either way.
func (m *McpManager) WaitForDirectTools(ctx context.Context, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		pending := false
		for _, connection := range m.Connections() {
			if !HasMcpDirectTools(connection.Entry) {
				continue
			}
			connection.mu.Lock()
			state := connection.State
			toolsReady := connection.toolsReady
			settled := connection.settled
			connection.mu.Unlock()
			if settled {
				// The attempt already connected or failed, as upstream's
				// ready promise did. A later drop keeps it settled: waiting
				// again would stall the first prompt on a server that answered.
				continue
			}
			switch state {
			case McpServerConnecting, McpServerDisconnected:
				pending = true
			case McpServerConnected:
				if !toolsReady {
					pending = true
				}
			}
		}
		if !pending {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// mcpClientCaller adapts a connected mcp.Client to McpToolCaller.
type mcpClientCaller struct {
	client *mcp.Client
}

// CallTool runs one tool call on the client.
func (c mcpClientCaller) CallTool(ctx context.Context, name string, args map[string]any, options mcp.RequestOptions) (*protocol.CallToolResult, error) {
	return c.client.CallTool(ctx, name, args, options)
}
