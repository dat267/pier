package coding

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dat267/pier/mcp"
	"github.com/dat267/pier/mcp/protocol"
)

// Port of the "MCP connections" cases of upstream
// packages/coding-agent/test/mcp-extension.test.ts, plus the tool definition
// from createMcpToolDefinition.

// mcpFakeServer answers initialize, tools/list and tools/call (upstream's
// in-memory server).
type mcpFakeServer struct {
	mu           sync.Mutex
	methods      []string
	noTools      bool
	hasResources bool
	calls        int
	onCall       func()
	instructions string
	transport    *mcp.InMemoryTransport
}

func (s *mcpFakeServer) recordedMethods() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.methods...)
}

// failingTransport injects one error into the next request of one method
// (upstream's send-override tests). An empty method fails the next request.
type failingTransport struct {
	mcp.Transport
	mu     sync.Mutex
	failed bool
	method string
	err    error
}

type closeTrackingTransport struct {
	mcp.Transport
	closed chan struct{}
	once   sync.Once
}

// mcpTestConnection builds a connection whose transports come from the factory
// list, in order (upstream's connect()).
func mcpTestConnection(t *testing.T, config McpServerConfig, transports []func() mcp.Transport) (*McpServerConnection, func() int) {
	t.Helper()
	var mu sync.Mutex
	opened := 0
	connection := NewMcpServerConnection(McpServerConnectionOptions{
		Entry: McpServerEntry{Name: "fake", Config: &config, Source: "test", Scope: McpScopeExtension},
		Cwd:   t.TempDir(),
		CreateTransport: func(McpServerEntry, string, mcp.AuthProvider) (mcp.Transport, error) {
			mu.Lock()
			defer mu.Unlock()
			if opened >= len(transports) {
				t.Errorf("transport factory called %d times, only %d prepared", opened+1, len(transports))
				return nil, errors.New("no transport")
			}
			transport := transports[opened]()
			opened++
			return transport, nil
		},
		Credentials: NewMemoryMcpOAuthCredentialStore(),
	})
	t.Cleanup(func() { _ = connection.Close(context.Background()) })
	return connection, func() int {
		mu.Lock()
		defer mu.Unlock()
		return opened
	}
}

func TestMcpConnectionCloseWaitsForInFlightConnect(t *testing.T) {
	clientTransport, serverTransport := mcp.CreateInMemoryTransportPair()
	initializeReceived := make(chan struct{})
	var initializeOnce sync.Once
	serverTransport.OnMessage(func(message mcp.Message) {
		request, ok := message.(*protocol.JsonRpcRequest)
		if ok && request.Method == "initialize" {
			initializeOnce.Do(func() { close(initializeReceived) })
		}
	})
	if err := serverTransport.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	transport := &closeTrackingTransport{Transport: clientTransport, closed: make(chan struct{})}
	connection := NewMcpServerConnection(McpServerConnectionOptions{
		Entry: McpServerEntry{Name: "slow", Config: &McpServerConfig{Command: "unused"}},
		CreateTransport: func(McpServerEntry, string, mcp.AuthProvider) (mcp.Transport, error) {
			return transport, nil
		},
		Credentials: NewMemoryMcpOAuthCredentialStore(),
	})
	t.Cleanup(func() { _ = connection.Close(context.Background()) })
	t.Cleanup(func() { _ = transport.Close(context.Background()) })
	getDone := make(chan error, 1)
	go func() { _, err := connection.GetClient(context.Background()); getDone <- err }()
	select {
	case <-initializeReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("connect never reached initialize")
	}

	if err := connection.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-transport.closed:
	default:
		t.Fatal("Close returned before closing in-flight transport")
	}
	select {
	case <-getDone:
	case <-time.After(time.Second):
		t.Fatal("Close returned before in-flight connect settled")
	}
}

// TestMcpConnectionRetriesExpiredSession covers upstream's session-expiry
// retry: the call was not run, so it starts a new session and retries once.
func TestMcpConnectionRetriesExpiredSession(t *testing.T) {
	config := McpServerConfig{Command: "unused"}
	connection, opened := mcpTestConnection(t, config, []func() mcp.Transport{
		func() mcp.Transport {
			_, client := newMCPFakeServer(t, false)
			return &failingTransport{Transport: client, method: "tools/call", err: &mcp.McpSessionExpiredError{Status: 404, Msg: "gone"}}
		},
		func() mcp.Transport {
			_, client := newMCPFakeServer(t, false)
			return client
		},
	})
	resultA, errA := connection.CallTool(context.Background(), "echo", map[string]any{}, mcp.RequestOptions{})
	resultB, errB := connection.CallTool(context.Background(), "echo", map[string]any{}, mcp.RequestOptions{})
	for _, err := range []error{errA, errB} {
		if err != nil {
			t.Fatalf("call: %v", err)
		}
	}
	for _, result := range []*protocol.CallToolResult{resultA, resultB} {
		if len(result.Content) != 1 || result.Content[0].Text != "ok" {
			t.Fatalf("result = %+v", result)
		}
	}
	if opened() != 2 {
		t.Fatalf("opened = %d", opened())
	}
}

func TestMcpConnectionDoesNotListResourcesAtConnect(t *testing.T) {
	fake, client := newMCPFakeServer(t, false)
	fake.hasResources = true
	connection, _ := mcpTestConnection(t, McpServerConfig{Command: "unused"}, []func() mcp.Transport{
		func() mcp.Transport { return client },
	})
	if _, err := connection.GetClient(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !connection.HasResources {
		t.Fatal("server resource capability was not retained")
	}
	if got, want := fake.recordedMethods(), []string{"initialize", "tools/list"}; !slices.Equal(got, want) {
		t.Fatalf("connect methods = %v, want %v", got, want)
	}
}

// TestMcpConnectionWithoutToolsCapability covers a server that does not answer
// tools/list.
func TestMcpConnectionWithoutToolsCapability(t *testing.T) {
	fake, client := newMCPFakeServer(t, true)
	config := McpServerConfig{Command: "unused"}
	connection, _ := mcpTestConnection(t, config, []func() mcp.Transport{func() mcp.Transport { return client }})
	if _, err := connection.GetClient(context.Background()); err != nil {
		t.Fatal(err)
	}
	if connection.State != McpServerConnected {
		t.Fatalf("state = %s", connection.State)
	}
	if len(connection.Tools) != 0 {
		t.Fatalf("tools = %+v", connection.Tools)
	}
	if got, want := fake.recordedMethods(), []string{"initialize"}; !slices.Equal(got, want) {
		t.Fatalf("methods = %v, want %v", got, want)
	}
	if !connection.HasResources == false {
		t.Fatalf("hasResources = %v", connection.HasResources)
	}
}

// TestMcpConnectionMarksDropAndReconnects covers a dropped transport: the next
// call reconnects.
func TestMcpConnectionMarksDropAndReconnects(t *testing.T) {
	servers := []*mcpFakeServer{}
	makeTransport := func(t *testing.T) mcp.Transport {
		fake, client := newMCPFakeServer(t, false)
		servers = append(servers, fake)
		return client
	}
	config := McpServerConfig{Command: "unused"}
	var first mcp.Transport
	connection, opened := mcpTestConnection(t, config, []func() mcp.Transport{
		func() mcp.Transport { first = makeTransport(t); return first },
		func() mcp.Transport { return makeTransport(t) },
	})
	if _, err := connection.GetClient(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The server side drops, which closes the client transport.
	_ = first.Close(context.Background())
	waitFor(t, func() bool { return connection.State == McpServerDisconnected })
	if connection.Error != "Connection closed" {
		t.Fatalf("error = %q", connection.Error)
	}
	result, err := connection.CallTool(context.Background(), "echo", map[string]any{}, mcp.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 1 || result.Content[0].Text != "ok" {
		t.Fatalf("result = %+v", result)
	}
	if connection.State != McpServerConnected {
		t.Fatalf("state = %s", connection.State)
	}
	if opened() != 2 {
		t.Fatalf("opened = %d", opened())
	}
}

// TestMcpConnectionRetriesTransientHTTPConnect covers the HTTP connect retry
// and the non-transient failure path.
func TestMcpConnectionRetriesTransientHTTPConnect(t *testing.T) {
	config := McpServerConfig{URL: "http://unused.invalid", Headers: map[string]string{"Authorization": "x"}}
	connection, opened := mcpTestConnection(t, config, []func() mcp.Transport{
		func() mcp.Transport {
			_, client := newMCPFakeServer(t, false)
			return &failingTransport{
				Transport: client, method: "initialize",
				err: &mcp.McpHttpError{Status: 503, Msg: "MCP HTTP request failed with status 503"},
			}
		},
		func() mcp.Transport {
			_, client := newMCPFakeServer(t, false)
			return client
		},
	})
	if _, err := connection.GetClient(context.Background()); err != nil {
		t.Fatal(err)
	}
	if connection.State != McpServerConnected {
		t.Fatalf("state = %s", connection.State)
	}
	if opened() != 2 {
		t.Fatalf("opened = %d", opened())
	}

	failing, failingOpened := mcpTestConnection(t, config, []func() mcp.Transport{
		func() mcp.Transport {
			_, client := newMCPFakeServer(t, false)
			return &failingTransport{
				Transport: client, method: "initialize",
				err: &mcp.McpHttpError{Status: 400, Msg: "MCP HTTP request failed with status 400: bad"},
			}
		},
	})
	_, err := failing.GetClient(context.Background())
	if err == nil || !strings.Contains(err.Error(), "status 400: bad") {
		t.Fatalf("err = %v", err)
	}
	if failing.State != McpServerFailed {
		t.Fatalf("state = %s", failing.State)
	}
	if failingOpened() != 1 {
		t.Fatalf("opened = %d", failingOpened())
	}
}

// TestMcpConnectionAsksOAuthServersToSignIn covers the 401 -> needs-auth path:
// OAuth servers that keep rejecting requests ask for a new sign-in.
func TestMcpConnectionAsksOAuthServersToSignIn(t *testing.T) {
	config := McpServerConfig{URL: "http://unused.invalid"}
	challenge := "Bearer resource_metadata=\"https://example.com/meta\""
	connection, _ := mcpTestConnection(t, config, []func() mcp.Transport{
		func() mcp.Transport {
			_, client := newMCPFakeServer(t, false)
			return &failingTransport{
				Transport: client, method: "initialize",
				err: &mcp.McpAuthRequiredError{
					Status: 401, Msg: "unauthorized",
					WWWAuthenticate: challenge,
				},
			}
		},
	})
	_, err := connection.GetClient(context.Background())
	if err == nil || !strings.Contains(err.Error(), "requires sign-in") {
		t.Fatalf("err = %v", err)
	}
	if connection.State != McpServerNeedsAuth {
		t.Fatalf("state = %s", connection.State)
	}
	// The port has no /mcp sign-in command (D185), so the message must not send
	// the user to one: it names the mcp.json fields that authenticate a server.
	if message := err.Error(); strings.Contains(message, "/mcp") || !strings.Contains(message, "mcp.json") {
		t.Fatalf("message = %q", message)
	}
}

func (f mcpToolCallerFunc) CallTool(ctx context.Context, name string, args map[string]any, options mcp.RequestOptions) (*protocol.CallToolResult, error) {
	return f(ctx, name, args, options)
}

// waitFor polls a condition (the port has no async event loop in these tests).
func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// runtime.ts advertises the cwd with pathToFileURL(cwd).href, which escapes
// spaces and `#`, and stores JSTrim(instructions) or undefined.
func TestMcpConnectionAdvertisesRootsAsFileURLAndTrimsInstructions(t *testing.T) {
	fake, client := newMCPFakeServer(t, false)
	fake.instructions = "\uFEFFUse me."
	cwd := filepath.Join(t.TempDir(), "a b#c")
	connection := NewMcpServerConnection(McpServerConnectionOptions{
		Entry: McpServerEntry{Name: "fake", Config: &McpServerConfig{Command: "unused"}, Source: "test", Scope: McpScopeExtension},
		Cwd:   cwd,
		CreateTransport: func(McpServerEntry, string, mcp.AuthProvider) (mcp.Transport, error) {
			return client, nil
		},
		Credentials: NewMemoryMcpOAuthCredentialStore(),
	})
	t.Cleanup(func() { _ = connection.Close(context.Background()) })
	if _, err := connection.GetClient(context.Background()); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *protocol.JsonRpcResponse, 1)
	fake.transport.OnMessage(func(message mcp.Message) {
		if response, ok := message.(*protocol.JsonRpcResponse); ok && response.ID.Num == 99 {
			responses <- response
		}
	})
	if err := fake.transport.Send(context.Background(), &protocol.JsonRpcRequest{
		JSONRPC: protocol.JSONRPCVersion, ID: protocol.NumberId(99), Method: "roots/list",
		Params: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	var response *protocol.JsonRpcResponse
	select {
	case response = <-responses:
	case <-time.After(2 * time.Second):
		t.Fatal("roots/list was not answered")
	}
	var listed struct {
		Roots []protocol.Root `json:"roots"`
	}
	if err := json.Unmarshal(response.Result, &listed); err != nil || len(listed.Roots) != 1 {
		t.Fatalf("roots = %s, err = %v", response.Result, err)
	}
	wantURI := (&url.URL{Scheme: "file", Path: cwd}).String()
	if listed.Roots[0].URI != wantURI {
		t.Fatalf("root uri = %s; want %s", listed.Roots[0].URI, wantURI)
	}
	if connection.Instructions == nil || *connection.Instructions != "Use me." {
		t.Fatalf("instructions = %v; want JavaScript-trimmed text", connection.Instructions)
	}
}

// pi v1.4.0 runtime.ts getClient shares one in-flight connect that is aborted
// only by close(); a caller's own signal does not drive it. Two concurrent
// first calls therefore both connect when one caller cancels.
func TestMcpConcurrentConnectSurvivesInitiatorCancellation(t *testing.T) {
	clientTransport, serverTransport := mcp.CreateInMemoryTransportPair()
	initializeStarted := make(chan struct{})
	releaseInitialize := make(chan struct{})
	var startedOnce sync.Once
	serverTransport.OnMessage(func(message mcp.Message) {
		request, ok := message.(*protocol.JsonRpcRequest)
		if !ok {
			return
		}
		var result any
		var failure *protocol.McpError
		switch request.Method {
		case "initialize":
			startedOnce.Do(func() { close(initializeStarted) })
			<-releaseInitialize
			result = map[string]any{
				"protocolVersion": protocol.LatestProtocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "fake", "version": "1.0.0"},
			}
		case "tools/list":
			result = map[string]any{"tools": []any{}}
		default:
			failure = &protocol.McpError{Code: protocol.JSONRPCErrorCode.MethodNotFound, Msg: "Method not found"}
		}
		replyJSONRPC(serverTransport, request.ID, result, failure)
	})
	if err := serverTransport.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	connection := NewMcpServerConnection(McpServerConnectionOptions{
		Entry: McpServerEntry{Name: "slow", Config: &McpServerConfig{Command: "unused"}},
		CreateTransport: func(McpServerEntry, string, mcp.AuthProvider) (mcp.Transport, error) {
			return clientTransport, nil
		},
		Credentials: NewMemoryMcpOAuthCredentialStore(),
	})
	t.Cleanup(func() { _ = connection.Close(context.Background()) })

	initiatorCtx, cancelInitiator := context.WithCancel(context.Background())
	initiatorDone := make(chan error, 1)
	go func() {
		_, err := connection.GetClient(initiatorCtx)
		initiatorDone <- err
	}()
	select {
	case <-initializeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("connect never reached initialize")
	}

	waiterDone := make(chan error, 1)
	go func() {
		_, err := connection.GetClient(context.Background())
		waiterDone <- err
	}()
	// The waiter has joined the in-flight connect.
	deadline := time.Now().Add(2 * time.Second)
	for {
		connection.mu.Lock()
		waiting := connection.opening != nil
		connection.mu.Unlock()
		if waiting || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}

	cancelInitiator()
	close(releaseInitialize)
	select {
	case <-initiatorDone:
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled initiator did not return")
	}
	select {
	case err := <-waiterDone:
		if err != nil {
			t.Fatalf("concurrent caller failed because another caller cancelled: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent caller did not settle")
	}
	connection.mu.Lock()
	state := connection.State
	connection.mu.Unlock()
	if state != McpServerConnected {
		t.Fatalf("state after a concurrent connect = %q, want connected", state)
	}
}

// The connection-scoped connect outlives an initiator that already returned on
// its own context; Close must still abort it and wait for it (CR-097 follow-up).
func TestMcpConnectionCloseAbortsConnectAfterInitiatorLeft(t *testing.T) {
	clientTransport, serverTransport := mcp.CreateInMemoryTransportPair()
	initializeStarted := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	var startedOnce sync.Once
	serverTransport.OnMessage(func(message mcp.Message) {
		request, ok := message.(*protocol.JsonRpcRequest)
		if ok && request.Method == "initialize" {
			startedOnce.Do(func() { close(initializeStarted) })
			<-release
		}
	})
	if err := serverTransport.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	connection := NewMcpServerConnection(McpServerConnectionOptions{
		Entry: McpServerEntry{Name: "slow", Config: &McpServerConfig{Command: "unused"}},
		CreateTransport: func(McpServerEntry, string, mcp.AuthProvider) (mcp.Transport, error) {
			return clientTransport, nil
		},
		Credentials: NewMemoryMcpOAuthCredentialStore(),
	})
	t.Cleanup(func() { _ = connection.Close(context.Background()) })

	initiatorCtx, cancelInitiator := context.WithCancel(context.Background())
	initiatorDone := make(chan error, 1)
	go func() {
		_, err := connection.GetClient(initiatorCtx)
		initiatorDone <- err
	}()
	select {
	case <-initializeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("connect never reached initialize")
	}
	cancelInitiator()
	select {
	case <-initiatorDone:
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled initiator did not return")
	}

	closeDone := make(chan error, 1)
	go func() { closeDone <- connection.Close(context.Background()) }()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not abort the abandoned connect")
	}
	connection.mu.Lock()
	state := connection.State
	opening := connection.opening
	connection.mu.Unlock()
	if state != McpServerClosed || opening != nil {
		t.Fatalf("state=%q opening=%v after Close", state, opening)
	}
}

// pi v1.4.0 (4a080252), extensions/mcp/runtime.ts getClient returns the shared
// open promise's result, not whatever client remains attached when a waiter
// resumes. A server can drop after publication but before open returns.
func TestMcpConnectRetainsItsResultAfterTransportDrop(t *testing.T) {
	server, transport := newMCPFakeServer(t, false)
	defer server.transport.Close(context.Background())
	connection := NewMcpServerConnection(McpServerConnectionOptions{
		Entry: McpServerEntry{Name: "fake", Config: &McpServerConfig{Command: "unused"}},
		CreateTransport: func(McpServerEntry, string, mcp.AuthProvider) (mcp.Transport, error) {
			return transport, nil
		},
		OnTools: func(*McpServerConnection) {
			// Drop the actual transport at this publication boundary; do not
			// mutate private connection fields to manufacture the interleaving.
			_ = server.transport.Close(context.Background())
		},
	})
	defer connection.Close(context.Background())
	client, err := connection.GetClient(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if client == nil {
		t.Fatal("a completed connect returned (nil, nil) after the transport dropped")
	}
	if client.ConnectionState() != mcp.StateClosed {
		t.Fatalf("dropped client state = %s, want closed", client.ConnectionState())
	}
}

// TestMcpServerConnectionCloseWaitsForATokenRefresh covers the reference's
// MCP server close(): after closing the client it awaits
// `authProvider?.settled()` — "A refresh the server already answered may have
// rotated the refresh token; exiting before the new tokens are saved would lose
// the grant" (packages/coding-agent/src/extensions/mcp/runtime.ts:451-454).
// D726.
func TestMcpServerConnectionCloseWaitsForATokenRefresh(t *testing.T) {
	connection := NewMcpServerConnection(McpServerConnectionOptions{
		Entry: McpServerEntry{
			Name:   "fake",
			Config: &McpServerConfig{URL: "https://mcp.example.invalid/sse"},
			Source: "test", Scope: McpScopeExtension,
		},
		Cwd:         t.TempDir(),
		Credentials: NewMemoryMcpOAuthCredentialStore(),
	})
	if connection.authProvider == nil {
		t.Fatal("the connection has no OAuth provider, so the test cannot exercise the auth path")
	}
	// A refresh the server already answered is still saving its rotated tokens.
	release := make(chan struct{})
	stored := make(chan struct{})
	connection.authAdapter = blockingSettler{release: release, stored: stored}
	if connection.mcpAuthProvider() == nil {
		t.Fatal("the adapter was not kept on the connection")
	}

	done := make(chan struct{})
	go func() {
		_ = connection.Close(context.Background())
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("Close returned while a refresh was still saving its rotated tokens")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-stored
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not return after the refresh finished")
	}
}

// blockingSettler parks Close until the simulated refresh saves its tokens.
type blockingSettler struct {
	release chan struct{}
	stored  chan struct{}
}

func (b blockingSettler) Token(context.Context) (string, error) { return "", nil }
func (b blockingSettler) OnUnauthorized(context.Context, mcp.UnauthorizedInfo) error {
	return nil
}
func (b blockingSettler) Settled(timeout time.Duration) bool {
	select {
	case <-b.release:
		close(b.stored)
		return true
	case <-time.After(timeout):
		return false
	}
}

// TestMcpStdioHelperServer is the child process fixture for
// TestMcpStdioFailureAfterConnectKeepsStderrTail: it answers initialize, then
// writes a diagnostic to stderr and exits when tools/list arrives.
func TestMcpStdioHelperServer(t *testing.T) {
	if os.Getenv("PI_TEST_MCP_STDIO_HELPER") != "tool-list-failure" {
		return
	}
	reader := bufio.NewReader(os.Stdin)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			os.Exit(0)
		}
		switch {
		case strings.Contains(line, `"method":"initialize"`):
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"%s","capabilities":{"tools":{}},"serverInfo":{"name":"helper","version":"1"}}}`+"\n", protocol.LatestProtocolVersion)
		case strings.Contains(line, `"method":"tools/list"`):
			fmt.Fprintln(os.Stderr, "boom-from-stderr")
			os.Exit(1)
		}
	}
}

// Reference: pi v1.10.0 23b38e60d extensions/mcp/runtime.ts connectOnce:
// the catch block records transport.stderr for every failure in connectOnce,
// including a tools/list failure after initialize. The port only captured it
// on initialize failures, so a stdio server that died during tools/list lost
// its stderr diagnostics.
func TestMcpStdioFailureAfterConnectKeepsStderrTail(t *testing.T) {
	t.Setenv("PI_TEST_MCP_STDIO_HELPER", "tool-list-failure")
	connection := NewMcpServerConnection(McpServerConnectionOptions{
		Entry: McpServerEntry{Name: "helper", Config: &McpServerConfig{
			Command: os.Args[0],
			Args:    []string{"-test.run=^TestMcpStdioHelperServer$"},
		}, Source: "test", Scope: McpScopeExtension},
		Cwd:             t.TempDir(),
		CreateTransport: McpDefaultTransport,
		Credentials:     NewMemoryMcpOAuthCredentialStore(),
	})
	t.Cleanup(func() { _ = connection.Close(context.Background()) })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := connection.GetClient(ctx); err == nil {
		t.Fatal("GetClient succeeded, want the tools/list failure")
	} else if !strings.Contains(err.Error(), "boom-from-stderr") {
		t.Fatalf("GetClient error = %q, want it to include the stderr tail", err)
	}
}
