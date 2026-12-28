package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/mcp"
	"github.com/dat267/pier/mcp/oauth"
	"github.com/dat267/pier/mcp/protocol"
)

// Port of extensions/mcp/runtime.ts: the part that talks to servers
// (connections, transports, OAuth sign-in) plus createMcpToolDefinition from
// tools.ts.
//
// Divergences (D185): upstream reads a provider token and persists OAuth
// credentials in auth.json; the port keeps OAuth credentials in a per-process
// store (a later `/mcp` sign-in can add file backing), and the tool definition
// carries no renderers (the interactive layer's generic fallback draws MCP
// calls) and no output schema/annotations.

// McpDefaultTimeoutSeconds is the per-request timeout (upstream
// DEFAULT_TIMEOUT_SECONDS).
const McpDefaultTimeoutSeconds = 60

// mcpStderrTailChars bounds the stderr a failed stdio connect reports.
const mcpStderrTailChars = 2000

// errMCPShutDownWhileConnecting is returned when the runtime closes during a
// server connect.
var errMCPShutDownWhileConnecting = errors.New("shut down while connecting")

// mcpConnectRetryDelaysMs are the delays between HTTP connect attempts.
var mcpConnectRetryDelaysMs = []int64{250, 1000}

// McpServerState is a connection's lifecycle state (upstream ServerState).
type McpServerState string

// The connection states.
const (
	McpServerConnecting   McpServerState = "connecting"
	McpServerConnected    McpServerState = "connected"
	McpServerDisconnected McpServerState = "disconnected"
	McpServerNeedsAuth    McpServerState = "needs-auth"
	McpServerFailed       McpServerState = "failed"
	McpServerClosed       McpServerState = "closed"
)

// McpTransportFactory builds a transport for one entry (upstream
// McpTransportFactory).
type McpTransportFactory func(entry McpServerEntry, cwd string, authProvider mcp.AuthProvider) (mcp.Transport, error)

// McpOAuthCredentialStore hands out the OAuth state store of one server URL
// (upstream McpOAuthCredentialStore).
type McpOAuthCredentialStore interface {
	ForServer(name string, url string) oauth.McpOAuthStateStore
}

// MemoryMcpOAuthCredentialStore keeps credentials for one process. Upstream
// persists them in auth.json; a later `/mcp` sign-in can add that backing.
type MemoryMcpOAuthCredentialStore struct {
	mu     sync.Mutex
	stores map[string]*oauth.MemoryOAuthStateStore
}

// NewMemoryMcpOAuthCredentialStore creates an empty store.
func NewMemoryMcpOAuthCredentialStore() *MemoryMcpOAuthCredentialStore {
	return &MemoryMcpOAuthCredentialStore{stores: map[string]*oauth.MemoryOAuthStateStore{}}
}

// ForServer returns the store for one server URL.
func (s *MemoryMcpOAuthCredentialStore) ForServer(name string, serverURL string) oauth.McpOAuthStateStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := name + "\x00" + serverURL
	store, ok := s.stores[key]
	if !ok {
		store = &oauth.MemoryOAuthStateStore{}
		s.stores[key] = store
	}
	return store
}

// McpServerConnectionOptions are McpServerConnection inputs.
type McpServerConnectionOptions struct {
	Entry           McpServerEntry
	Cwd             string
	CreateTransport McpTransportFactory
	Credentials     McpOAuthCredentialStore
	// ProviderToken returns the current token of a `/login` provider, for
	// servers with auth.provider.
	ProviderToken func(ctx context.Context, provider string) (string, error)
	// OnTools is called when the tool list changed.
	OnTools func(connection *McpServerConnection)
	// OnChange is called when state, error, or tools changed.
	OnChange func(connection *McpServerConnection)
}

// mcpOpenResult publishes one shared attempt's immutable outcome by closing done.
// Waiters must not read a later attachment, disconnect, or retry's outcome.
type mcpOpenResult struct {
	done   chan struct{}
	client *mcp.Client
	err    error
}

// McpServerConnection is one configured server (upstream McpServerConnection).
// It reconnects lazily when a call finds the connection gone.
type McpServerConnection struct {
	mu sync.Mutex

	Entry        McpServerEntry
	State        McpServerState
	Error        string
	Tools        []protocol.Tool
	HasResources bool
	// Instructions is the server's initialize instructions.
	Instructions *string
	// Challenge is the last OAuth challenge, for sign-in.
	Challenge *oauth.OAuthChallenge

	client        *mcp.Client
	opening       *mcpOpenResult
	openingCancel context.CancelFunc
	openingClient *mcp.Client
	toolsReady    bool
	// settled records that the current connect attempt finished, either by
	// connecting and publishing its tools or by failing. Upstream keeps a
	// per-attempt `ready` promise, so a connection that drops after it settled
	// does not make the next first-prompt wait start over.
	settled         bool
	closed          bool
	stderrTail      string
	cwd             string
	createTransport McpTransportFactory
	credentials     McpOAuthCredentialStore
	providerToken   func(ctx context.Context, provider string) (string, error)
	onTools         func(*McpServerConnection)
	onChange        func(*McpServerConnection)
	authProvider    *oauth.McpOAuthProvider
	// authAdapter is the AuthProvider handed to the transport, kept so Close can
	// wait for an in-flight token refresh (D726).
	authAdapter mcp.AuthProvider
}

// NewMcpServerConnection builds a connection (upstream constructor).
func NewMcpServerConnection(options McpServerConnectionOptions) *McpServerConnection {
	connection := &McpServerConnection{
		Entry:           options.Entry,
		State:           McpServerConnecting,
		cwd:             options.Cwd,
		createTransport: options.CreateTransport,
		credentials:     options.Credentials,
		providerToken:   options.ProviderToken,
		onTools:         options.OnTools,
		onChange:        options.OnChange,
	}
	if url := connection.oauthURL(); url != "" {
		options := connection.oauthSettings()
		connection.authProvider = oauth.NewMcpOAuthProvider(oauth.McpOAuthProviderOptions{
			ServerURL:      url,
			ClientMetadata: oauth.OAuthClientMetadata{ClientName: mcpOptionalString(options.ClientName)},
			ClientID:       options.ClientID,
			ClientSecret:   options.ClientSecret,
			Store:          connection.credentials.ForServer(connection.Entry.Name, url),
			OnRedirect: func(context.Context, string) error {
				// The interactive sign-in that would open this URL is not
				// ported (D259); declining the redirect keeps the pending
				// state and verifier untouched.
				return nil
			},
		})
		// With no sign-in flow (D259) the OAuth challenge stays nil; the config
		// and transport layers surface the 401 as an McpAuthRequiredError.
	}
	return connection
}

// Name is the server name.
func (c *McpServerConnection) Name() string { return c.Entry.Name }

// TimeoutMs is the request timeout in milliseconds.
func (c *McpServerConnection) TimeoutMs() int64 {
	if c.Entry.Config.TimeoutSeconds != nil {
		return mcpTimeoutMilliseconds(*c.Entry.Config.TimeoutSeconds)
	}
	return McpDefaultTimeoutSeconds * 1000
}

// mcpTimeoutMilliseconds converts a configured timeout to the MCP client's
// millisecond range. D330: preserve finite positive timers and non-finite no-timeout values.
func mcpTimeoutMilliseconds(seconds float64) int64 {
	milliseconds := seconds * 1000
	if math.IsNaN(milliseconds) || math.IsInf(milliseconds, 0) {
		return 0
	}
	if milliseconds <= 0 {
		return int64(milliseconds)
	}
	if milliseconds < 1 {
		return 1
	}
	if milliseconds >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(milliseconds)
}

// oauthURL is the server URL when the server authenticates with OAuth: HTTP
// without an Authorization header and without provider auth (upstream
// usesOAuth).
func (c *McpServerConnection) oauthURL() string {
	if !c.Entry.Config.IsHTTP() || c.Entry.Config.Auth != nil {
		return ""
	}
	for header := range c.Entry.Config.Headers {
		if strings.EqualFold(header, "authorization") {
			return ""
		}
	}
	return c.Entry.Config.URL
}

// oauthSettings maps the config's oauth section (upstream oauthSettings).
func (c *McpServerConnection) oauthSettings() McpOAuthSettings {
	oauthConfig := c.Entry.Config.OAuth
	if oauthConfig == nil {
		return McpOAuthSettings{}
	}
	settings := McpOAuthSettings{}
	if oauthConfig.ClientID != nil {
		settings.ClientID = *oauthConfig.ClientID
	}
	if oauthConfig.ClientSecret != nil {
		settings.ClientSecret = resolveMcpConfigValue(*oauthConfig.ClientSecret)
	}
	if oauthConfig.CallbackPort != nil {
		settings.CallbackPort = oauthConfig.CallbackPort
	}
	if oauthConfig.CallbackURL != nil {
		settings.CallbackURL = oauthConfig.CallbackURL
	}
	if oauthConfig.Scope != nil {
		settings.Scope = oauthConfig.Scope
	}
	if oauthConfig.ClientName != nil {
		settings.ClientName = *oauthConfig.ClientName
	}
	if oauthConfig.AuthServerMetadataURL != nil {
		if parsed, err := url.Parse(*oauthConfig.AuthServerMetadataURL); err == nil {
			settings.AuthServerMetadataURL = parsed
		}
	}
	return settings
}

// mcpAuthProvider adapts the oauth provider to the transport's AuthProvider, or
// reports a provider-token auth for `auth.provider` (upstream's constructor
// branch).
func (c *McpServerConnection) mcpAuthProvider() mcp.AuthProvider {
	if c.Entry.Config.IsHTTP() && c.Entry.Config.Auth != nil {
		provider := c.Entry.Config.Auth.Provider
		return providerTokenAuthProvider{token: func(ctx context.Context) (string, error) {
			if c.providerToken == nil {
				return "", nil
			}
			return c.providerToken(ctx, provider)
		}}
	}
	if c.authProvider != nil {
		// Kept on the connection so Close can wait for a refresh whose rotated
		// tokens still need saving (D726).
		if c.authAdapter == nil {
			c.authAdapter = mcp.AdaptOAuthProvider(c.authProvider)
		}
		return c.authAdapter
	}
	return nil
}

// providerTokenAuthProvider serves the token of a `/login` provider.
type providerTokenAuthProvider struct {
	token func(ctx context.Context) (string, error)
}

func (p providerTokenAuthProvider) Token(ctx context.Context) (string, error) { return p.token(ctx) }
func (p providerTokenAuthProvider) OnUnauthorized(context.Context, mcp.UnauthorizedInfo) error {
	return nil
}

// GetClient returns the connected client, connecting when needed (upstream
// getClient).
func (c *McpServerConnection) GetClient(ctx context.Context) (*mcp.Client, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("MCP server \"%s\" is shut down", c.Entry.Name)
	}
	if c.client != nil && c.client.ConnectionState() == mcp.StateConnected {
		client := c.client
		c.mu.Unlock()
		return client, nil
	}
	opening := c.opening
	if opening == nil {
		opening = &mcpOpenResult{done: make(chan struct{})}
		// The shared connect outlives individual callers. Only Close cancels
		// its work; each caller can still stop waiting on its own context.
		connectCtx, cancel := context.WithCancel(context.Background())
		c.opening = opening
		c.openingCancel = cancel
		c.toolsReady = false
		c.settled = false
		c.mu.Unlock()

		go func() {
			client, err := c.open(connectCtx)
			c.mu.Lock()
			if c.closed && err == nil {
				client = nil
				err = fmt.Errorf("MCP server \"%s\" is shut down", c.Entry.Name)
			}
			c.opening = nil
			c.openingCancel = nil
			c.openingClient = nil
			// The attempt is over whether it connected or failed, which is what
			// the first-prompt wait needs to know (upstream's ready promise).
			c.settled = true
			opening.client, opening.err = client, err
			c.mu.Unlock()
			cancel()
			close(opening.done)
		}()
	} else {
		c.mu.Unlock()
	}

	select {
	case <-opening.done:
		return opening.client, opening.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// CallTool runs a tool call, reconnecting when needed (upstream callTool).
func (c *McpServerConnection) CallTool(ctx context.Context, name string, args map[string]any, options mcp.RequestOptions) (*protocol.CallToolResult, error) {
	return c.withClient(ctx, func(client *mcp.Client) (*protocol.CallToolResult, error) {
		return client.CallTool(ctx, name, args, options)
	}, false)
}

// withClient runs a request, reconnecting on a dropped or expired session
// (upstream withClient).
func (c *McpServerConnection) withClient(
	ctx context.Context,
	run func(client *mcp.Client) (*protocol.CallToolResult, error),
	readOnly bool,
) (*protocol.CallToolResult, error) {
	for attempt := 1; ; attempt++ {
		client, err := c.GetClient(ctx)
		if err != nil {
			return nil, err
		}
		result, err := run(client)
		if err == nil {
			return result, nil
		}
		var httpError *mcp.McpHttpError
		if readOnly && attempt == 1 && errors.As(err, &httpError) && isMcpTransientError(err) {
			select {
			case <-time.After(time.Duration(mcpConnectRetryDelaysMs[0]) * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			continue
		}
		var expired *mcp.McpSessionExpiredError
		if attempt == 1 && errors.As(err, &expired) {
			// The server no longer knows the session (restart, deploy), so it
			// did not run the request. Retry once on a new session.
			c.mu.Lock()
			if c.client == client {
				c.client = nil
			}
			c.mu.Unlock()
			continue
		}
		if !c.needsSignIn(err) {
			return nil, err
		}
		c.dropClient(ctx, client)
		c.markNeedsAuth()
		return nil, errors.New(c.signInRequiredMessage())
	}
}

// needsSignIn reports whether the error requires a sign-in (upstream
// needsSignIn).
func (c *McpServerConnection) needsSignIn(err error) bool {
	if _, ok := errors.AsType[*oauth.McpOAuthAuthorizationRequiredError](err); ok {
		return true
	}
	var authRequired *mcp.McpAuthRequiredError
	return c.oAuthProviderActive() && errors.As(err, &authRequired)
}

func (c *McpServerConnection) oAuthProviderActive() bool { return c.authProvider != nil }

// signInRequiredMessage is the user-facing sign-in hint (upstream
// signInRequiredMessage).
//
// D259: upstream sends the user to its `/mcp` command. The port has no `/mcp`
// command and no OAuth sign-in entry point, so naming one would name a command
// that does not exist; the hint points at the config that authenticates a
// server instead. The provider form is unchanged because `/login` exists.
func (c *McpServerConnection) signInRequiredMessage() string {
	provider := ""
	if c.Entry.Config.Auth != nil {
		provider = c.Entry.Config.Auth.Provider
	}
	if provider != "" {
		return fmt.Sprintf("MCP server \"%s\" requires sign-in. Run /login %s to sign in.", c.Entry.Name, provider)
	}
	return fmt.Sprintf("MCP server \"%s\" requires sign-in. Configure its oauth credentials in mcp.json to sign in.", c.Entry.Name)
}

// markNeedsAuth moves the connection into the sign-in state.
func (c *McpServerConnection) markNeedsAuth() {
	c.mu.Lock()
	c.State = McpServerNeedsAuth
	c.Error = ""
	c.mu.Unlock()
	c.changed()
}

func (c *McpServerConnection) changed() {
	if c.onChange != nil {
		c.onChange(c)
	}
}

func (c *McpServerConnection) dropClient(ctx context.Context, client *mcp.Client) {
	c.mu.Lock()
	if c.client == client {
		c.client = nil
	}
	c.mu.Unlock()
	_ = client.Close(ctx)
}

// open connects with retries for transient HTTP failures (upstream open).
func (c *McpServerConnection) open(ctx context.Context) (*mcp.Client, error) {
	c.mu.Lock()
	c.State = McpServerConnecting
	c.mu.Unlock()
	c.changed()

	retries := []int64(nil)
	if c.Entry.Config.IsHTTP() {
		retries = mcpConnectRetryDelaysMs
	}
	for attempt := 0; ; attempt++ {
		c.mu.Lock()
		c.stderrTail = ""
		c.mu.Unlock()
		client, err := c.connectOnce(ctx)
		if err == nil {
			return client, nil
		}
		if c.isClosed() || attempt >= len(retries) || !isMcpTransientError(err) {
			return nil, c.connectFailed(err)
		}
		select {
		case <-time.After(time.Duration(retries[attempt]) * time.Millisecond):
		case <-ctx.Done():
			return nil, c.connectFailed(ctx.Err())
		}
		if c.isClosed() {
			return nil, c.connectFailed(err)
		}
	}
}

// connectOnce builds the client, connects and lists the server's tools (upstream connectOnce).
func (c *McpServerConnection) connectOnce(ctx context.Context) (connectedClient *mcp.Client, err error) {
	roots := []protocol.Root{}
	if c.cwd != "" {
		name := filepath.Base(c.cwd)
		roots = append(roots, protocol.Root{URI: pathToFileURL(c.cwd), Name: &name})
	}
	client := mcp.NewClient(mcp.ClientOptions{
		Name:                "pi",
		Version:             Version,
		RequestTimeoutMs:    c.TimeoutMs(),
		RequestTimeoutMsSet: true,
		Roots:               roots,
	})
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errMCPShutDownWhileConnecting
	}
	c.openingClient = client
	c.mu.Unlock()
	if c.createTransport == nil {
		return nil, errors.New("no transport factory")
	}
	transport, err := c.createTransport(c.Entry, c.cwd, c.mcpAuthProvider())
	if err != nil {
		return nil, err
	}
	// Upstream's connectOnce catch records transport.stderr for every failure
	// after the transport exists, including tools/list and setup failures.
	defer func() {
		if err == nil {
			return
		}
		if tail := mcpStderrTail(transport); tail != "" {
			c.mu.Lock()
			c.stderrTail = tail
			c.mu.Unlock()
		}
	}()
	if c.isClosed() || ctx.Err() != nil {
		_ = transport.Close(context.Background())
		return nil, errMCPShutDownWhileConnecting
	}
	if _, err := client.Connect(ctx, transport); err != nil {
		_ = client.Close(ctx)
		return nil, err
	}
	client.OnNotification("notifications/tools/list_changed", func(json.RawMessage) {
		// Keep the transport reader free and outlive the opening context.
		// The client owns the request: Close fails any pending refresh.
		go c.refreshTools(context.Background(), client)
	})
	client.OnClose(func() {
		c.handleClientClose(client, transport)
	})

	capabilities := client.ServerCapabilities()
	hasResources := capabilities != nil && capabilities.Resources != nil
	tools := []protocol.Tool{}
	if capabilities != nil && capabilities.Tools != nil {
		listed, err := client.ListTools(ctx, mcp.RequestOptions{})
		if err != nil {
			_ = client.Close(ctx)
			return nil, err
		}
		tools = listed
	}
	if c.isClosed() {
		_ = client.Close(ctx)
		return nil, errMCPShutDownWhileConnecting
	}
	if client.ConnectionState() != mcp.StateConnected {
		_ = client.Close(ctx)
		return nil, errors.New("connection closed during setup")
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = client.Close(ctx)
		return nil, errMCPShutDownWhileConnecting
	}
	c.client = client
	c.Tools = tools
	c.HasResources = hasResources
	instructions := client.Instructions()
	if instructions != nil {
		trimmed := ai.JSTrim(*instructions)
		if trimmed == "" {
			instructions = nil
		} else {
			instructions = &trimmed
		}
	}
	c.Instructions = instructions
	c.State = McpServerConnected
	c.Error = ""
	c.mu.Unlock()
	if c.onTools != nil {
		c.onTools(c)
	}
	// The connection is ready for MCP tool use only after the manager has
	// published this tool snapshot (upstream's ready promise includes onTools).
	c.mu.Lock()
	if c.client == client && !c.closed {
		c.toolsReady = true
	}
	c.mu.Unlock()
	c.changed()
	return client, nil
}

// connectFailed records the failure and returns the user-facing error
// (upstream connectFailed).
func (c *McpServerConnection) connectFailed(err error) error {
	if c.needsSignIn(err) && !c.isClosed() {
		c.markNeedsAuth()
		return errors.New(c.signInRequiredMessage())
	}
	c.mu.Lock()
	if c.closed {
		c.State = McpServerClosed
	} else {
		c.State = McpServerFailed
	}
	message := err.Error()
	if c.stderrTail != "" {
		message = message + "\n" + c.stderrTail
	}
	c.Error = message
	c.mu.Unlock()
	c.changed()
	return fmt.Errorf("MCP server \"%s\" failed to connect: %s", c.Entry.Name, message)
}

// handleClientClose records a dropped connection; the next call reconnects
// (upstream handleClientClose).
func (c *McpServerConnection) handleClientClose(client *mcp.Client, transport mcp.Transport) {
	c.mu.Lock()
	if c.client != client || c.closed {
		c.mu.Unlock()
		return
	}
	c.client = nil
	c.State = McpServerDisconnected
	message := "Connection closed"
	if tail := mcpStderrTail(transport); tail != "" {
		message = "Connection closed\n" + tail
	}
	c.Error = message
	c.mu.Unlock()
	c.changed()
}

// refreshTools re-lists the tools after a list_changed notification (upstream
// refreshTools).
func (c *McpServerConnection) refreshTools(ctx context.Context, client *mcp.Client) {
	tools, err := client.ListTools(ctx, mcp.RequestOptions{})
	c.mu.Lock()
	if c.client != client || c.closed {
		c.mu.Unlock()
		return
	}
	if err != nil {
		c.Error = "Failed to refresh tools: " + err.Error()
	} else {
		c.Tools = tools
	}
	c.mu.Unlock()
	if err == nil && c.onTools != nil {
		c.onTools(c)
	}
	c.changed()
}

// Close stops the connection (upstream close).
func (c *McpServerConnection) Close(ctx context.Context) error {
	c.mu.Lock()
	c.closed = true
	c.State = McpServerClosed
	client := c.client
	openingClient := c.openingClient
	opening := c.opening
	cancelOpening := c.openingCancel
	c.client = nil
	c.mu.Unlock()
	c.changed()
	if cancelOpening != nil {
		cancelOpening()
	}
	if client != nil {
		_ = client.Close(ctx)
	}
	if openingClient != nil && openingClient != client {
		_ = openingClient.Close(ctx)
	}
	if opening != nil {
		<-opening.done
	}
	// A refresh the server already answered may have rotated the refresh token;
	// returning before it is saved would lose the grant, so shutdown waits for
	// it, as the reference's close() awaits authProvider.settled()
	// (packages/coding-agent/src/extensions/mcp/runtime.ts:454). D726.
	if settler, ok := c.authAdapter.(interface{ Settled(time.Duration) bool }); ok && settler != nil {
		_ = settler.Settled(5 * time.Second)
	}
	return nil
}

func (c *McpServerConnection) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// isMcpTransientError reports network failures and overloaded or restarting
// servers (upstream isTransientError).
func isMcpTransientError(err error) bool {
	if httpError, ok := errors.AsType[*mcp.McpHttpError](err); ok {
		status := httpError.Status
		return status == 408 || status == 429 || (status >= 500 && status != 501)
	}
	// Go reports network failures as *url.Error or net.Error; upstream checks
	// for a fetch TypeError (D183).
	if _, ok := errors.AsType[*url.Error](err); ok {
		return true
	}
	var networkError interface{ Timeout() bool }
	return errors.As(err, &networkError)
}

// mcpStderrTail extracts the stderr tail of a stdio transport.
func mcpStderrTail(transport mcp.Transport) string {
	stdio, ok := transport.(*mcp.StdioTransport)
	if !ok {
		return ""
	}
	return truncateMcpStderr(stdio.Stderr())
}

// truncateMcpStderr keeps the last mcpStderrTailChars UTF-16 units of the
// JavaScript-trimmed stderr tail (upstream stderr.trim().slice(-2000)).
func truncateMcpStderr(stderr string) string {
	tail := ai.JSTrim(stderr)
	if length := ai.JSLength(tail); length > mcpStderrTailChars {
		tail = ai.JSSlice(tail, length-mcpStderrTailChars, length)
	}
	return tail
}

// McpOAuthSettings are the settings a sign-in uses (upstream McpOAuthSettings).
type McpOAuthSettings struct {
	ClientID              string
	ClientSecret          string
	CallbackPort          *int
	CallbackURL           *string
	Scope                 *string
	ClientName            string
	AuthServerMetadataURL *url.URL
}

// resolveMcpConfigValue expands a config value: `${NAME}` reads an environment
// variable, `!cmd` runs a command (upstream resolveConfigValue).
func resolveMcpConfigValue(value string) string {
	resolved, err := ResolveMcpConfigValue(value)
	if err != nil {
		return ""
	}
	return resolved
}

// ResolveMcpConfigValue expands `${NAME}` (environment) and `!command`
// (command substitution) values, like a shell (upstream resolveConfigValue).
// A missing environment variable yields an empty value rather than an error.
func ResolveMcpConfigValue(value string) (string, error) {
	resolved, _ := ResolveConfigValueUncached(value, nil)
	return resolved, nil
}

// McpDefaultTransport builds the transport of one entry (upstream
// createDefaultTransport).
func McpDefaultTransport(entry McpServerEntry, cwd string, authProvider mcp.AuthProvider) (mcp.Transport, error) {
	if entry.Config.IsHTTP() {
		headers, err := ResolveHeadersOrThrow(entry.Config.Headers, "MCP server \""+entry.Name+"\"", nil)
		if err != nil {
			return nil, err
		}
		return mcp.NewStreamableHttpTransport(mcp.StreamableHttpTransportOptions{
			URL:          entry.Config.URL,
			Headers:      headers,
			AuthProvider: authProvider,
		}), nil
	}
	env := map[string]string{}
	for key, value := range entry.Config.Env {
		expanded, err := ResolveConfigValueOrThrow(value, fmt.Sprintf("MCP server \"%s\" env \"%s\"", entry.Name, key), nil)
		if err != nil {
			return nil, err
		}
		env[key] = expanded
	}
	resolvedCwd := resolveMcpCwd(cwd, entry.Config.Cwd)
	args := make([]string, 0, len(entry.Config.Args))
	for _, arg := range entry.Config.Args {
		args = append(args, expandMcpHome(arg))
	}
	return mcp.NewStdioTransport(mcp.StdioTransportOptions{
		Command: expandMcpHome(entry.Config.Command),
		Args:    args,
		Cwd:     resolvedCwd,
		Env:     env,
		Stderr:  "pipe",
	}), nil
}

// resolveMcpCwd resolves a stdio server's working directory like Node's
// `resolve(cwd, expandHome(config.cwd ?? "."))`: an absolute config cwd is
// already final and a relative one resolves against the session cwd (D591).
func resolveMcpCwd(cwd string, configCwd string) string {
	if configCwd == "" {
		configCwd = "."
	}
	return ResolvePath(expandMcpHome(configCwd), cwd, PathInputOptions{})
}

// expandMcpHome expands `~` and `~/…` (upstream expandHome).
func expandMcpHome(value string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return value
	}
	return expandMcpHomeOn(value, home, runtime.GOOS)
}

// expandMcpHomeOn is expandHome for one platform: Windows also accepts `~\…`.
func expandMcpHomeOn(value string, home string, goos string) string {
	if value == "~" {
		return home
	}
	if strings.HasPrefix(value, "~/") || (goos == "windows" && strings.HasPrefix(value, `~\`)) {
		return filepath.Join(home, value[2:])
	}
	return value
}

// --- createMcpToolDefinition (tools.ts) ---

// McpToolCaller is the connection surface a tool definition calls (upstream
// McpToolCaller).
type McpToolCaller interface {
	CallTool(ctx context.Context, name string, args map[string]any, options mcp.RequestOptions) (*protocol.CallToolResult, error)
}

// McpToolDefinitionOptions are CreateMcpToolDefinition inputs.
type McpToolDefinitionOptions struct {
	Server    string
	Tool      protocol.Tool
	Name      string
	Exposure  McpExposure
	TimeoutMs int64
	GetClient func(ctx context.Context) (McpToolCaller, error)
	// ReadableResources reports whether read_mcp_resource can read the server's
	// resources.
	ReadableResources func() bool
}

// CreateMcpToolDefinition converts one MCP tool into an agent tool (upstream
// createMcpToolDefinition, minus the renderers the port's AgentTool does not
// carry).
func CreateMcpToolDefinition(options McpToolDefinitionOptions) agent.AgentTool {
	label := options.Server + "/" + options.Tool.Name
	description := ""
	if options.Tool.Description != nil {
		description = ai.JSTrim(*options.Tool.Description)
	}
	title := options.Tool.Title
	if title == nil && options.Tool.Annotations != nil {
		title = options.Tool.Annotations.Title
	}
	if description == "" && title != nil {
		description = *title
	}
	if description == "" {
		description = "MCP tool " + options.Tool.Name + " from server " + options.Server
	}
	timeoutMs := options.TimeoutMs
	if timeoutMs == 0 {
		timeoutMs = McpDefaultTimeoutSeconds * 1000
	}
	// Progress updates carry the same server/tool details as the final result
	// (upstream passes them inside onUpdate without waiting for completion).
	progressDetails, _ := ai.MarshalJSON(mcpToolDetails{Server: options.Server, Tool: options.Tool.Name})
	return agent.AgentTool{
		Name:        options.Name,
		Label:       label,
		Description: description,
		Parameters:  mcpToolParameters(options.Tool.InputSchema),
		Execute: func(ctx context.Context, _ string, params json.RawMessage, onUpdate func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			client, err := options.GetClient(ctx)
			if err != nil {
				return agent.AgentToolResult{}, err
			}
			args := map[string]any{}
			if len(params) > 0 {
				if err := json.Unmarshal(params, &args); err != nil {
					return agent.AgentToolResult{}, err
				}
			}
			requestOptions := mcp.RequestOptions{TimeoutMs: timeoutMs}
			// The callback stays registered even without an update sink: its presence
			// asks the client to attach a progress token (upstream always passes one).
			requestOptions.OnProgress = func(progress *protocol.ProgressNotification) {
				if onUpdate == nil {
					return
				}
				total := ""
				if progress.Total != nil {
					total = "/" + formatMcpNumber(*progress.Total)
				}
				message := "Progress " + formatMcpNumber(progress.Progress) + total
				if progress.Message != nil {
					message = *progress.Message
				}
				onUpdate(agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: message}}, Details: progressDetails})
			}
			result, err := client.CallTool(ctx, options.Tool.Name, args, requestOptions)
			if err != nil {
				return agent.AgentToolResult{}, err
			}
			// An isError result is already flagged on the converted result, so the
			// loop keeps its content and details and reports the failure.
			converted, _, err := ConvertMcpResult(options.Server, options.Tool.Name, result, ConvertMcpResultOptions{
				ReadableResources: options.ReadableResources != nil && options.ReadableResources(),
			})
			if err != nil {
				return agent.AgentToolResult{}, err
			}
			return converted, nil
		},
	}
}

// mcpToolParameters normalizes a tool input schema: objects need a `type` and
// `properties` for some providers (upstream toParameters).
func mcpToolParameters(schema json.RawMessage) json.RawMessage {
	object := map[string]any{}
	if len(schema) > 0 {
		var decoded map[string]any
		if err := json.Unmarshal(schema, &decoded); err != nil || decoded == nil {
			decoded = map[string]any{}
		}
		object = decoded
	}
	if value, ok := object["type"]; !ok || value == nil {
		object["type"] = "object"
	}
	if _, ok := object["properties"]; !ok {
		object["properties"] = map[string]any{}
	}
	encoded, err := ai.MarshalJSON(object)
	if err != nil {
		return schema
	}
	return encoded
}

// formatMcpNumber renders a progress number the way the reference's template
// string does: JavaScript's String(number), with full precision and exponent
// notation outside 1e-6..1e21 (ai.JSNumberToString).
// mcpPropertyName is the property-name shape every provider accepts. Anthropic
// rejects a whole request whose tool schema names another (packages/mcp/src/
// input-schema.ts PROPERTY_NAME).
var mcpPropertyName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)

// McpInputSchemaDeclarable reports whether every property name in an input
// schema, at any depth, is one LLM tool APIs accept, so the tool can be declared
// to the model (packages/mcp/src/input-schema.ts isMcpInputSchemaDeclarable).
// The values of `const`, `enum`, `default` and `examples` are data, not property
// names, so they are not walked.
func McpInputSchemaDeclarable(schema json.RawMessage) bool {
	if len(schema) == 0 {
		return true
	}
	var value any
	if err := json.Unmarshal(schema, &value); err != nil {
		return true
	}
	return mcpSchemaValueDeclarable(value)
}

func mcpSchemaValueDeclarable(value any) bool {
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			if !mcpSchemaValueDeclarable(item) {
				return false
			}
		}
		return true
	case map[string]any:
		for key, item := range typed {
			if key == "properties" {
				if properties, ok := item.(map[string]any); ok {
					for name, property := range properties {
						if !mcpPropertyName.MatchString(name) || !mcpSchemaValueDeclarable(property) {
							return false
						}
					}
					continue
				}
			}
			if key == "const" || key == "enum" || key == "default" || key == "examples" {
				continue
			}
			if !mcpSchemaValueDeclarable(item) {
				return false
			}
		}
		return true
	}
	return true
}

func formatMcpNumber(value float64) string { return ai.JSNumberToString(value) }

// mcpOptionalString takes the address of a non-empty string.
func mcpOptionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
