package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/jsnum"

	"github.com/dat267/pier/mcp/protocol"
)

// Client defaults (upstream client.ts).
const (
	DefaultRequestTimeoutMs = 30000
	MaxListPages            = 1000
)

// ClientState is the connection lifecycle (upstream ClientState).
type ClientState = string

// Client states.
const (
	StateIdle       ClientState = "idle"
	StateConnecting ClientState = "connecting"
	StateConnected  ClientState = "connected"
	StateClosed     ClientState = "closed"
)

// ClientOptions configures a Client (upstream McpClientOptions).
type ClientOptions struct {
	Name    string
	Version string
	Title   *string

	Capabilities     *protocol.ClientCapabilities
	ProtocolVersion  string
	RequestTimeoutMs int64
	// RequestTimeoutMsSet distinguishes an explicit zero (no timeout) from
	// the omitted option that selects the default timeout.
	RequestTimeoutMsSet bool
	// Roots are served from the roots/list handler; RootsFunc, when set,
	// is called instead so the answer can change per request.
	Roots     []protocol.Root
	RootsFunc func(ctx context.Context) ([]protocol.Root, error)
}

// RequestOptions mirrors McpRequestOptions. Cancellation is the request's
// context (upstream's AbortSignal).
type RequestOptions struct {
	TimeoutMs int64
	// TimeoutMsSet distinguishes an explicit zero (no timeout) from an
	// omitted per-request timeout that inherits ClientOptions.
	TimeoutMsSet bool
	OnProgress   func(*protocol.ProgressNotification)
}

// RequestHandler serves a server-to-client request (upstream RequestHandler).
// The returned value is marshaled as the response result; a nil result is
// sent as `{}`.
type RequestHandler func(ctx context.Context, params json.RawMessage) (any, error)

type pendingResult struct {
	result json.RawMessage
	err    error
}

type pendingRequest struct {
	ch            chan pendingResult
	timeoutMs     int64
	timer         *time.Timer
	cancellable   bool
	onProgress    func(*protocol.ProgressNotification)
	progressToken *int64
}

// Client is one MCP connection (upstream McpClient). Methods are safe for
// concurrent use; listeners are delivered outside the internal lock.
type Client struct {
	options ClientOptions

	mu                    sync.Mutex
	state                 ClientState
	transport             Transport
	nextRequestId         int64
	serverInfo            *protocol.Implementation
	serverCapabilities    *protocol.ServerCapabilities
	instructions          *string
	protocolVersionValue  string
	pending               map[int64]*pendingRequest
	progressRequests      map[int64]int64
	incoming              map[protocol.JsonRpcId]context.CancelFunc
	requestHandlers       map[string]RequestHandler
	notificationListeners map[string][]*listenerEntry[func(json.RawMessage)]
	notificationMu        sync.Mutex
	errorListeners        []*listenerEntry[func(error)]
	closeListeners        []*listenerEntry[func()]
	transportDisposers    []func()
}

// NewClient builds a client in the idle state.
func NewClient(options ClientOptions) *Client {
	c := &Client{
		options:               options,
		state:                 StateIdle,
		nextRequestId:         1,
		pending:               map[int64]*pendingRequest{},
		progressRequests:      map[int64]int64{},
		incoming:              map[protocol.JsonRpcId]context.CancelFunc{},
		requestHandlers:       map[string]RequestHandler{},
		notificationListeners: map[string][]*listenerEntry[func(json.RawMessage)]{},
	}
	c.requestHandlers["ping"] = func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{}, nil
	}
	if options.Roots != nil || options.RootsFunc != nil {
		c.requestHandlers["roots/list"] = func(ctx context.Context, _ json.RawMessage) (any, error) {
			roots := options.Roots
			if options.RootsFunc != nil {
				resolved, err := options.RootsFunc(ctx)
				if err != nil {
					return nil, err
				}
				roots = resolved
			}
			list := make([]protocol.Root, 0, len(roots))
			list = append(list, roots...)
			return map[string]any{"roots": list}, nil
		}
	}
	return c
}

// ConnectionState returns the lifecycle state.
func (c *Client) ConnectionState() ClientState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// ServerInfo returns what initialize reported, after Connect.
func (c *Client) ServerInfo() *protocol.Implementation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.serverInfo
}

// ServerCapabilities returns the server's capabilities, after Connect.
func (c *Client) ServerCapabilities() *protocol.ServerCapabilities {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.serverCapabilities
}

// Instructions returns the server's instructions, after Connect.
func (c *Client) Instructions() *string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.instructions
}

// ProtocolVersion returns the negotiated version, after Connect.
func (c *Client) ProtocolVersion() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.protocolVersionValue
}

// Connect starts the transport and runs the initialize handshake, returning the
// server's initialize result.
func (c *Client) Connect(ctx context.Context, transport Transport) (*protocol.InitializeResult, error) {
	c.mu.Lock()
	if c.state != StateIdle {
		state := c.state
		c.mu.Unlock()
		return nil, fmt.Errorf("Cannot connect MCP client in %s state", state)
	}
	c.state = StateConnecting
	c.transport = transport
	c.mu.Unlock()

	disposeMessage := transport.OnMessage(func(message Message) { c.handleMessage(message) })
	disposeError := transport.OnError(func(err error) { c.emitError(err) })
	disposeClose := transport.OnClose(func() { c.handleTransportClose() })
	c.mu.Lock()
	c.transportDisposers = []func(){disposeMessage, disposeError, disposeClose}
	c.mu.Unlock()

	result, err := c.connectInitialize(ctx, transport)
	if err != nil {
		_ = c.Close(ctx)
		return nil, err
	}
	return result, nil
}

func (c *Client) connectInitialize(ctx context.Context, transport Transport) (*protocol.InitializeResult, error) {
	if err := transport.Start(ctx); err != nil {
		return nil, err
	}
	capabilities := protocol.ClientCapabilities{}
	if c.options.Capabilities != nil {
		capabilities = *c.options.Capabilities
	}
	c.mu.Lock()
	hasRoots := c.options.Roots != nil || c.options.RootsFunc != nil
	c.mu.Unlock()
	if hasRoots && capabilities.Roots == nil {
		capabilities.Roots = &struct {
			ListChanged bool `json:"listChanged,omitempty"`
		}{}
	}
	clientInfo := protocol.Implementation{Name: c.options.Name, Version: c.options.Version, Title: c.options.Title}
	requested := cmp.Or(c.options.ProtocolVersion, protocol.LatestProtocolVersion)
	params := map[string]any{
		"protocolVersion": requested,
		"capabilities":    capabilities,
		"clientInfo":      clientInfo,
	}
	raw, err := c.request(ctx, "initialize", params, RequestOptions{}, true)
	if err != nil {
		return nil, err
	}
	result, err := validateInitializeResult(raw)
	if err != nil {
		return nil, err
	}
	supported := slices.Contains(protocol.SupportedProtocolVersions, result.ProtocolVersion)
	if !supported {
		return nil, fmt.Errorf("MCP server selected unsupported protocol version %s", result.ProtocolVersion)
	}
	transport.SetProtocolVersion(result.ProtocolVersion)
	if err := c.notifyInternal(ctx, "notifications/initialized", nil, true); err != nil {
		return nil, err
	}
	c.mu.Lock()
	// D302: Close/drop may win while the initialized notification completes.
	// Do not resurrect a closed client when an already-dispatched send returns.
	if c.state != StateConnecting {
		c.mu.Unlock()
		return nil, &protocol.McpConnectionClosedError{}
	}
	c.protocolVersionValue = result.ProtocolVersion
	c.serverInfo = &result.ServerInfo
	c.serverCapabilities = &result.Capabilities
	c.instructions = result.Instructions
	c.state = StateConnected
	c.mu.Unlock()
	return result, nil
}

// Request sends a request and waits for the response.
func (c *Client) Request(ctx context.Context, method string, params any, options RequestOptions) (json.RawMessage, error) {
	return c.request(ctx, method, params, options, false)
}

func (c *Client) notifyInternal(ctx context.Context, method string, params any, allowConnecting bool) error {
	transport, err := c.requireTransport(allowConnecting)
	if err != nil {
		return err
	}
	message := protocol.JsonRpcNotification{JSONRPC: protocol.JSONRPCVersion, Method: method}
	if params != nil {
		enc, err := ai.MarshalJSON(params)
		if err != nil {
			return err
		}
		message.Params = enc
	}
	return transport.Send(ctx, &message)
}

// Notify sends a notification.
func (c *Client) Notify(ctx context.Context, method string, params any) error {
	return c.notifyInternal(ctx, method, params, false)
}

// SetRequestHandler registers a server-to-client request handler.
func (c *Client) SetRequestHandler(method string, handler RequestHandler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requestHandlers[method] = handler
}

// OnNotification registers a notification listener; the returned func
// removes it.
func (c *Client) OnNotification(method string, listener func(json.RawMessage)) func() {
	c.notificationMu.Lock()
	defer c.notificationMu.Unlock()
	entry := &listenerEntry[func(json.RawMessage)]{fn: listener}
	c.notificationListeners[method] = append(c.notificationListeners[method], entry)
	return func() {
		c.notificationMu.Lock()
		defer c.notificationMu.Unlock()
		listeners := removeListener(c.notificationListeners[method], entry)
		if len(listeners) == 0 {
			delete(c.notificationListeners, method)
		} else {
			c.notificationListeners[method] = listeners
		}
	}
}

// OnError registers an error listener; the returned func removes it.
func (c *Client) OnError(listener func(error)) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	token := &listenerEntry[func(error)]{fn: listener}
	c.errorListeners = append(c.errorListeners, token)
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.errorListeners = removeListener(c.errorListeners, token)
	}
}

// OnClose registers a listener called once when the connection closes,
// whether the transport dropped or Close was called.
func (c *Client) OnClose(listener func()) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	token := &listenerEntry[func()]{fn: listener}
	c.closeListeners = append(c.closeListeners, token)
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.closeListeners = removeListener(c.closeListeners, token)
	}
}

// Ping sends a ping request.
func (c *Client) Ping(ctx context.Context, options RequestOptions) error {
	_, err := c.Request(ctx, "ping", nil, options)
	return err
}

// ListTools returns every tool, following nextCursor through all pages.
func (c *Client) ListTools(ctx context.Context, options RequestOptions) ([]protocol.Tool, error) {
	items, err := c.listAll(ctx, "tools/list", "tools", isTool, options)
	if err != nil {
		return nil, err
	}
	return decodeItems[protocol.Tool](items)
}

// ListResources returns every resource (upstream listResources).
func (c *Client) ListResources(ctx context.Context, options RequestOptions) ([]protocol.Resource, error) {
	items, err := c.listAll(ctx, "resources/list", "resources", isResource, options)
	if err != nil {
		return nil, err
	}
	pages := make([]protocol.Resource, 0, len(items))
	for _, item := range items {
		resource, err := decodeResource(item)
		if err != nil {
			return nil, err
		}
		pages = append(pages, resource)
	}
	return pages, nil
}

// ListResourcesPage returns one page of resources.
func (c *Client) ListResourcesPage(ctx context.Context, cursor *string, options RequestOptions) (*protocol.ListResourcesResult, error) {
	items, next, err := c.listPage(ctx, "resources/list", "resources", isResource, cursor, options)
	if err != nil {
		return nil, err
	}
	result := &protocol.ListResourcesResult{
		Resources: make([]protocol.Resource, 0, len(items)), NextCursor: next,
	}
	for _, item := range items {
		resource, err := decodeResource(item)
		if err != nil {
			return nil, err
		}
		result.Resources = append(result.Resources, resource)
	}
	return result, nil
}

// ListResourceTemplates returns every resource template.
func (c *Client) ListResourceTemplates(ctx context.Context, options RequestOptions) ([]protocol.ResourceTemplate, error) {
	items, err := c.listAll(ctx, "resources/templates/list", "resourceTemplates", isResourceTemplate, options)
	if err != nil {
		return nil, err
	}
	templates := make([]protocol.ResourceTemplate, 0, len(items))
	for _, item := range items {
		template, err := decodeResourceTemplate(item)
		if err != nil {
			return nil, err
		}
		templates = append(templates, template)
	}
	return templates, nil
}

// ListResourceTemplatesPage returns one page of resource templates.
func (c *Client) ListResourceTemplatesPage(ctx context.Context, cursor *string, options RequestOptions) (*protocol.ListResourceTemplatesResult, error) {
	items, next, err := c.listPage(ctx, "resources/templates/list", "resourceTemplates", isResourceTemplate, cursor, options)
	if err != nil {
		return nil, err
	}
	result := &protocol.ListResourceTemplatesResult{
		ResourceTemplates: make([]protocol.ResourceTemplate, 0, len(items)), NextCursor: next,
	}
	for _, item := range items {
		template, err := decodeResourceTemplate(item)
		if err != nil {
			return nil, err
		}
		result.ResourceTemplates = append(result.ResourceTemplates, template)
	}
	return result, nil
}

// ReadResource reads one resource.
func (c *Client) ReadResource(ctx context.Context, uri string, options RequestOptions) (*protocol.ReadResourceResult, error) {
	raw, err := c.Request(ctx, "resources/read", map[string]any{"uri": uri}, options)
	if err != nil {
		return nil, err
	}
	if err := validateReadResourceResult(raw); err != nil {
		return nil, err
	}
	var result protocol.ReadResourceResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// CallTool invokes a tool.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any, options RequestOptions) (*protocol.CallToolResult, error) {
	params := map[string]any{"name": name}
	if args != nil {
		params["arguments"] = args
	}
	raw, err := c.Request(ctx, "tools/call", params, options)
	if err != nil {
		return nil, err
	}
	result, err := validateCallToolResult(raw)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Close rejects in-flight requests, aborts served server requests, and
// closes the transport.
func (c *Client) Close(ctx context.Context) error {
	c.mu.Lock()
	transport := c.transport
	c.transport = nil
	disposers := c.transportDisposers
	c.transportDisposers = nil
	c.mu.Unlock()
	for _, dispose := range disposers {
		dispose()
	}
	c.markClosed(&protocol.McpConnectionClosedError{})
	if transport != nil {
		return transport.Close(ctx)
	}
	return nil
}

// request is requestInternal (upstream requestInternal).
func (c *Client) request(ctx context.Context, method string, params any, options RequestOptions, allowConnecting bool) (json.RawMessage, error) {
	transport, err := c.requireTransport(allowConnecting)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, &protocol.McpAbortError{}
	}
	c.mu.Lock()
	id := c.nextRequestId
	c.nextRequestId++
	timeoutMs := c.options.RequestTimeoutMs
	if timeoutMs == 0 && !c.options.RequestTimeoutMsSet {
		timeoutMs = DefaultRequestTimeoutMs
	}
	if options.TimeoutMsSet || options.TimeoutMs != 0 {
		timeoutMs = options.TimeoutMs
	}
	entry := &pendingRequest{
		ch:          make(chan pendingResult, 1),
		timeoutMs:   timeoutMs,
		cancellable: method != "initialize",
		onProgress:  options.OnProgress,
	}
	c.pending[id] = entry
	if options.OnProgress != nil {
		entry.progressToken = &id
		c.progressRequests[id] = id
	}
	c.mu.Unlock()

	c.armTimeout(id, entry)

	var message protocol.JsonRpcRequest
	message.JSONRPC = protocol.JSONRPCVersion
	message.ID = protocol.NumberId(float64(id))
	message.Method = method
	var marshalErr error
	if entry.progressToken != nil {
		message.Params, marshalErr = withProgressToken(params, id)
	} else if params != nil {
		message.Params, marshalErr = ai.MarshalJSON(params)
	}
	if marshalErr != nil {
		c.cancelPending(id, marshalErr, false, "")
		return nil, marshalErr
	}
	sendCtx, cancelSend := context.WithCancel(ctx)
	defer cancelSend()
	sendDone := make(chan error, 1)
	go func() { sendDone <- transport.Send(sendCtx, &message) }()
	select {
	case sendErr := <-sendDone:
		if sendErr != nil {
			if ctx.Err() != nil {
				reason := "Aborted"
				if cause := context.Cause(ctx); cause != nil {
					reason = cause.Error()
				}
				c.cancelPending(id, &protocol.McpAbortError{}, entry.cancellable, reason)
				return nil, &protocol.McpAbortError{}
			}
			c.cancelPending(id, sendErr, false, "")
			<-entry.ch
			return nil, sendErr
		}
	case r := <-entry.ch:
		return r.result, r.err
	case <-ctx.Done():
		reason := "Aborted"
		if cause := context.Cause(ctx); cause != nil {
			reason = cause.Error()
		}
		c.cancelPending(id, &protocol.McpAbortError{}, entry.cancellable, reason)
		r := <-entry.ch
		return r.result, r.err
	}
	select {
	case r := <-entry.ch:
		return r.result, r.err
	case <-ctx.Done():
		reason := "Aborted"
		if cause := context.Cause(ctx); cause != nil {
			reason = cause.Error()
		}
		c.cancelPending(id, &protocol.McpAbortError{}, entry.cancellable, reason)
		r := <-entry.ch
		return r.result, r.err
	}
}

// withProgressToken injects `_meta.progressToken` into the params,
// preserving an existing `_meta` object (upstream requestInternal).
func withProgressToken(params any, token int64) (json.RawMessage, error) {
	var merged map[string]any
	if object, ok := params.(map[string]any); ok && object != nil {
		merged = make(map[string]any, len(object)+1)
		maps.Copy(merged, object)
	} else if params != nil {
		var decoded any
		enc, err := ai.MarshalJSON(params)
		if err != nil {
			return nil, err
		}
		if json.Unmarshal(enc, &decoded) == nil {
			// Upstream spreads the value into an object literal
			// (client.js:526-528), so a non-object with enumerable keys still
			// contributes them: an array becomes {"0":…,"1":…} and a string
			// becomes its characters. Only a primitive spread contributes
			// nothing (D812).
			merged = spreadIntoObject(decoded)
		}
	}
	if merged == nil {
		return ai.MarshalJSON(map[string]any{"_meta": map[string]any{"progressToken": token}})
	}
	// client.ts spreads the caller's _meta first and the request's own token
	// last, so the token always wins.
	meta := map[string]any{}
	if existing, ok := merged["_meta"].(map[string]any); ok && existing != nil {
		maps.Copy(meta, existing)
	}
	meta["progressToken"] = token
	merged["_meta"] = meta
	return ai.MarshalJSON(merged)
}

// spreadIntoObject reproduces `{ ...value }` for a decoded JSON value: an
// object's members, an array's indexes, a string's characters, and nothing for a
// number, boolean or null.
func spreadIntoObject(value any) map[string]any {
	switch typed := value.(type) {
	case map[string]any:
		merged := make(map[string]any, len(typed)+1)
		maps.Copy(merged, typed)
		return merged
	case []any:
		merged := make(map[string]any, len(typed)+1)
		for index, item := range typed {
			merged[strconv.Itoa(index)] = item
		}
		return merged
	case string:
		// JavaScript spreads a string per UTF-16 code unit, so an astral
		// character appears as its two lone surrogates.
		units := utf16.Encode([]rune(typed))
		merged := make(map[string]any, len(units)+1)
		for index, unit := range units {
			merged[strconv.Itoa(index)] = string(utf16.Decode([]uint16{unit}))
		}
		return merged
	}
	return nil
}

func (c *Client) requireTransport(allowConnecting bool) (Transport, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.transport != nil && (c.state == StateConnected || (allowConnecting && c.state == StateConnecting)) {
		return c.transport, nil
	}
	return nil, &protocol.McpConnectionClosedError{Msg: fmt.Sprintf("MCP client is %s", c.state)}
}

// handleMessage dispatches an inbound message (upstream handleMessage).
func (c *Client) handleMessage(message Message) {
	switch m := message.(type) {
	case *protocol.JsonRpcResponse:
		c.handleResponse(m)
	case *protocol.JsonRpcRequest:
		c.handleRequest(m)
	case *protocol.JsonRpcNotification:
		c.handleNotification(m)
	default:
		c.emitError(&protocol.McpError{Code: protocol.JSONRPCErrorCode.InvalidRequest, Msg: "Received invalid JSON-RPC message"})
	}
}

// handleResponse resolves or rejects the pending request (upstream
// handleResponse).
func (c *Client) handleResponse(message *protocol.JsonRpcResponse) {
	// client.ts looks the response up by its exact id; truncating a fractional
	// number would resolve the integer request it rounds down to.
	id, integral := integralRequestID(protocol.NormalizeOwnRequestID(message.ID))
	c.mu.Lock()
	var entry *pendingRequest
	if integral {
		entry = c.pending[id]
	}
	if entry == nil {
		c.mu.Unlock()
		c.emitError(fmt.Errorf("Received response for unknown MCP request %s", message.ID.String()))
		return
	}
	c.removePendingLocked(id, entry)
	c.mu.Unlock()
	if message.Error != nil {
		entry.ch <- pendingResult{err: &protocol.McpError{Code: message.Error.Code, Msg: message.Error.Message, Data: message.Error.Data}}
		return
	}
	entry.ch <- pendingResult{result: message.Result}
}

// handleRequest serves a server-to-client request (upstream handleRequest).
func (c *Client) handleRequest(message *protocol.JsonRpcRequest) {
	c.mu.Lock()
	transport := c.transport
	if transport == nil {
		c.mu.Unlock()
		return
	}
	handler := c.requestHandlers[message.Method]
	if handler == nil {
		c.mu.Unlock()
		errorResponse := protocol.JsonRpcResponse{
			JSONRPC: protocol.JSONRPCVersion,
			ID:      message.ID,
			Error:   &protocol.JsonRpcErrorObject{Code: protocol.JSONRPCErrorCode.MethodNotFound, Message: fmt.Sprintf("Method not found: %s", message.Method)},
		}
		// Like a registered handler's response, this write must not retain
		// the inbound reader while the transport waits for output capacity.
		go func() {
			if err := transport.Send(context.Background(), errorResponse); err != nil {
				c.emitError(err)
			}
		}()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.incoming[message.ID] = cancel
	c.mu.Unlock()
	// Register cancellation before returning to the read pump, then await the
	// handler off-pump like upstream's async handleRequest.
	go func() {
		defer func() {
			cancel()
			c.mu.Lock()
			delete(c.incoming, message.ID)
			c.mu.Unlock()
		}()
		result, err := func() (result any, err error) {
			defer func() {
				if recovered := recover(); recovered != nil {
					err = ai.JSRecoveredError(recovered)
				}
			}()
			return handler(ctx, message.Params)
		}()
		if err == nil {
			if isNullishResult(result) {
				result = map[string]any{}
			}
			enc, marshalErr := ai.MarshalJSON(result)
			if marshalErr == nil {
				err = transport.Send(context.Background(), protocol.JsonRpcResponse{
					JSONRPC: protocol.JSONRPCVersion, ID: message.ID, Result: enc,
				})
			} else {
				err = marshalErr
			}
		}
		if err != nil {
			responseError := &protocol.JsonRpcErrorObject{Code: protocol.JSONRPCErrorCode.InternalError}
			if mcpErr, ok := errors.AsType[*protocol.McpError](err); ok {
				responseError.Code = mcpErr.Code
				responseError.Message = mcpErr.Msg
				if mcpErr.Data != nil {
					data, marshalErr := ai.MarshalJSON(mcpErr.Data)
					if marshalErr != nil {
						c.emitError(marshalErr)
						return
					}
					responseError.Data = data
				}
			} else {
				responseError.Message = err.Error()
			}
			if sendErr := transport.Send(context.Background(), protocol.JsonRpcResponse{
				JSONRPC: protocol.JSONRPCVersion, ID: message.ID, Error: responseError,
			}); sendErr != nil {
				c.emitError(sendErr)
			}
		}
	}()
}

// isNullishResult mirrors `result ?? {}` in client.ts handleRequest. A typed
// nil Go value also serializes as JSON null, so normalize it like a nil result.
func isNullishResult(result any) bool {
	if result == nil {
		return true
	}
	switch value := reflect.ValueOf(result); value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

// handleNotification dispatches notifications (upstream handleNotification).
func (c *Client) handleNotification(message *protocol.JsonRpcNotification) {
	switch message.Method {
	case "notifications/progress":
		c.handleProgress(message.Params)
	case "notifications/cancelled":
		c.handleCancelled(message.Params)
	}
	c.notificationMu.Lock()
	// D312: listeners removed by an earlier callback remain admitted for this
	// notification; callbacks run from the snapshot after unlocking.
	entries := make([]*listenerEntry[func(json.RawMessage)], 0, len(c.notificationListeners[message.Method]))
	for _, entry := range c.notificationListeners[message.Method] {
		if !entry.removed {
			entries = append(entries, entry)
		}
	}
	c.notificationMu.Unlock()
	for _, entry := range entries {
		c.safeListener(entry.fn, message.Params)
	}
}

// safeListener runs a notification listener; a panic becomes an error
// report, matching upstream's try/catch.
func (c *Client) safeListener(fn func(json.RawMessage), params json.RawMessage) {
	defer func() {
		if recovered := recover(); recovered != nil {
			c.emitError(ai.JSRecoveredError(recovered))
		}
	}()
	fn(params)
}

// handleProgress renews the timeout and reports progress (upstream
// handleProgress).
func (c *Client) handleProgress(params json.RawMessage) {
	// client.ts:890 requires only a JSON-RPC-id `progressToken` and a numeric
	// `progress`; `total` and `message` are forwarded whatever their type. A typed
	// decode failed on any wrongly typed optional field and dropped the whole
	// notification, which also skipped the timeout renewal below.
	var decoded struct {
		ProgressToken any             `json:"progressToken"`
		Progress      json.RawMessage `json:"progress"`
		Total         json.RawMessage `json:"total"`
		Message       json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(params, &decoded); err != nil {
		return
	}
	// client.ts accepts any isJsonRpcId progressToken, which includes a string,
	// and looks the request up by the token it sent. The client issues integer
	// tokens, so a token that is not a number can only be the same token echoed
	// back as text; accept both forms rather than drop the notification.
	token, hasToken := progressTokenNumber(decoded.ProgressToken)
	progress, hasProgress := rawJSONNumber(decoded.Progress)
	if !hasToken || !hasProgress {
		return
	}
	c.mu.Lock()
	requestId := c.progressRequests[token]
	entry := c.pending[requestId]
	if requestId == 0 || entry == nil {
		c.mu.Unlock()
		return
	}
	c.armTimeoutLocked(requestId, entry)
	c.mu.Unlock()
	if entry.onProgress != nil {
		notification := &protocol.ProgressNotification{
			ProgressToken: strconv.FormatInt(token, 10),
			Progress:      progress,
			Total:         rawJSONNumberOrNil(decoded.Total),
			Message:       rawJSONStringOrNil(decoded.Message),
		}
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					c.emitError(ai.JSRecoveredError(recovered))
				}
			}()
			entry.onProgress(notification)
		}()
	}
}

// rawJSONNumber decodes a JSON number, reporting false for any other value,
// absent included.
func rawJSONNumber(raw json.RawMessage) (float64, bool) {
	// The first byte decides: decoding into a float64 succeeds for `null` too,
	// and `typeof null !== "number"` upstream, so it must not become 0.
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '-' && (trimmed[0] < '0' || trimmed[0] > '9')) {
		return 0, false
	}
	var number float64
	if err := json.Unmarshal(trimmed, &number); err != nil {
		return 0, false
	}
	return number, true
}

// rawJSONNumberOrNil decodes a JSON number or reports nil, the way a wrongly
// typed optional member is forwarded as absent.
func rawJSONNumberOrNil(raw json.RawMessage) *float64 {
	number, ok := rawJSONNumber(raw)
	if !ok {
		return nil
	}
	return &number
}

// rawJSONStringOrNil decodes a JSON string or reports nil.
func rawJSONStringOrNil(raw json.RawMessage) *string {
	if len(raw) == 0 {
		return nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return nil
	}
	return &text
}

// integralRequestID narrows a JSON-RPC id to a generated request id: the
// client only issues integers, and an id that is not exactly representable as
// one cannot match a pending entry.
func integralRequestID(id protocol.JsonRpcId) (int64, bool) {
	if id.IsStr || math.IsNaN(id.Num) || math.IsInf(id.Num, 0) || id.Num != math.Trunc(id.Num) {
		return 0, false
	}
	value := int64(id.Num)
	if float64(value) != id.Num {
		return 0, false
	}
	return value, true
}

// progressTokenNumber narrows a decoded progressToken to the integer id it
// names. jsonrpc.ts isJsonRpcId accepts a string or a finite number, so a server
// may answer with either form of the token the client sent; a numeric string is
// the same token written as text.
func progressTokenNumber(value any) (int64, bool) {
	switch v := value.(type) {
	case string:
		// normalizeOwnRequestId converts only canonical decimal strings
		// (^(0|[1-9]\d*)$); "07" or "+7" stay string ids and match no
		// numeric request id.
		return integralRequestID(protocol.NormalizeOwnRequestID(protocol.StringId(v)))
	}
	return jsonRpcIdNumber(value)
}

// jsonRpcIdNumber narrows a decoded progressToken to a generated request id.
func jsonRpcIdNumber(value any) (int64, bool) {
	switch v := value.(type) {
	case json.Number:
		n, err := v.Float64()
		if err != nil {
			return 0, false
		}
		return integralRequestID(protocol.NumberId(n))
	case float64:
		return integralRequestID(protocol.NumberId(v))
	}
	return 0, false
}

// handleCancelled aborts a served server request (upstream handleCancelled).
func (c *Client) handleCancelled(params json.RawMessage) {
	var decoded struct {
		RequestID any `json:"requestId"`
		// client.ts:904 aborts whatever type `reason` has, so it stays raw: a
		// typed field for an unread member failed the whole notification, and
		// decoding it as `any` failed on an out-of-range number JSON.parse keeps.
		Reason json.RawMessage `json:"reason"`
	}
	if err := json.Unmarshal(params, &decoded); err != nil {
		return
	}
	var id protocol.JsonRpcId
	switch v := decoded.RequestID.(type) {
	case string:
		id = protocol.StringId(v)
	case float64:
		id = protocol.NumberId(v)
	case json.Number:
		n, err := v.Float64()
		if err != nil {
			return
		}
		id = protocol.NumberId(n)
	default:
		return
	}
	c.mu.Lock()
	cancel := c.incoming[id]
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// armTimeout (re)starts the request timer (upstream armTimeout).
func (c *Client) armTimeout(id int64, entry *pendingRequest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.armTimeoutLocked(id, entry)
}

func (c *Client) armTimeoutLocked(id int64, entry *pendingRequest) {
	if entry.timer != nil {
		entry.timer.Stop()
	}
	if entry.timeoutMs <= 0 {
		return
	}
	entry.timer = time.AfterFunc(jsnum.TimeoutDuration(entry.timeoutMs), func() {
		c.cancelPending(id, &protocol.McpTimeoutError{TimeoutMs: entry.timeoutMs}, entry.cancellable, "Request timed out")
	})
}

// cancelPending rejects one pending request and notifies the server when
// the request was cancellable (upstream cancelPending).
func (c *Client) cancelPending(id int64, err error, notifyServer bool, reason string) {
	c.mu.Lock()
	entry := c.pending[id]
	if entry == nil {
		c.mu.Unlock()
		return
	}
	c.removePendingLocked(id, entry)
	c.mu.Unlock()
	entry.ch <- pendingResult{err: err}
	if notifyServer {
		c.mu.Lock()
		transport := c.transport
		c.mu.Unlock()
		if transport != nil {
			params := map[string]any{"requestId": id}
			if reason != "" {
				params["reason"] = reason
			}
			enc, _ := ai.MarshalJSON(params)
			notification := protocol.JsonRpcNotification{
				JSONRPC: protocol.JSONRPCVersion,
				Method:  "notifications/cancelled",
				Params:  enc,
			}
			go func() {
				if sendErr := transport.Send(context.Background(), notification); sendErr != nil {
					c.emitError(sendErr)
				}
			}()
		}
	}
}

// removePendingLocked unregisters the entry; the caller holds c.mu.
func (c *Client) removePendingLocked(id int64, entry *pendingRequest) {
	delete(c.pending, id)
	if entry.timer != nil {
		entry.timer.Stop()
	}
	if entry.progressToken != nil {
		delete(c.progressRequests, *entry.progressToken)
	}
}

// markClosed rejects in-flight requests, aborts served server requests,
// and flips the state (upstream markClosed).
func (c *Client) markClosed(err error) {
	c.mu.Lock()
	wasClosed := c.state == StateClosed
	c.state = StateClosed
	for id, entry := range c.pending {
		c.removePendingLocked(id, entry)
		entry.ch <- pendingResult{err: err}
	}
	incoming := c.incoming
	c.incoming = map[protocol.JsonRpcId]context.CancelFunc{}
	c.mu.Unlock()
	for _, cancel := range incoming {
		cancel()
	}
	if wasClosed {
		return
	}
	c.mu.Lock()
	listeners := make([]func(), 0, len(c.closeListeners))
	for _, entry := range c.closeListeners {
		if !entry.removed {
			listeners = append(listeners, entry.fn)
		}
	}
	c.mu.Unlock()
	for _, listener := range listeners {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					c.emitError(ai.JSRecoveredError(recovered))
				}
			}()
			listener()
		}()
	}
}

// handleTransportClose mirrors upstream handleTransportClose.
func (c *Client) handleTransportClose() {
	c.markClosed(&protocol.McpConnectionClosedError{})
}

// emitError fans out to the error listeners.
func (c *Client) emitError(err error) {
	c.mu.Lock()
	listeners := make([]func(error), 0, len(c.errorListeners))
	for _, entry := range c.errorListeners {
		if !entry.removed {
			listeners = append(listeners, entry.fn)
		}
	}
	c.mu.Unlock()
	for _, listener := range listeners {
		listener(err)
	}
}

// decodeItems turns validated raw page entries into typed results without
// rebuilding their nested JSON objects through unordered Go maps.
func decodeItems[T any](items []validatedListItem) ([]T, error) {
	out := make([]T, 0, len(items))
	for _, item := range items {
		var decoded T
		if err := json.Unmarshal(item.Raw, &decoded); err != nil {
			return nil, err
		}
		out = append(out, decoded)
	}
	return out, nil
}
