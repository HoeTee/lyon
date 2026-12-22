package mcpclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/king-ly01/lyon-core/internal/netguard"
)

const (
	// TransportStreamableHTTP uses MCP Streamable HTTP (POST JSON-RPC, JSON or SSE response).
	TransportStreamableHTTP = "STREAMABLE_HTTP"
	// TransportHTTPSSE uses MCP Legacy HTTP+SSE (GET SSE stream + POST to advertised endpoint).
	TransportHTTPSSE = "HTTP_SSE"

	protocolVersion = "2024-11-05"
	clientName      = "lyon-core"
	clientVersion   = "4.4.0"

	defaultTimeout      = 30 * time.Second
	maxResponseBodySize = 16 << 20 // 16 MiB
	maxErrorBodySize    = 4 << 10  // 4 KiB
	maxListToolsPages   = 50
)

// ToolSpec describes a single tool advertised by a remote MCP server via tools/list.
type ToolSpec struct {
	Name            string          `json:"name"`
	Description     string          `json:"description,omitempty"`
	InputSchema     json.RawMessage `json:"inputSchema,omitempty"`
	OutputSchema    json.RawMessage `json:"outputSchema,omitempty"`
	ReadOnlyHint    bool            `json:"readOnlyHint,omitempty"`
	DestructiveHint bool            `json:"destructiveHint,omitempty"`
	Annotations     json.RawMessage `json:"annotations,omitempty"`
}

// ServerConfig configures a remote HTTP/SSE MCP client.
type ServerConfig struct {
	EndpointURL       string
	Transport         string // STREAMABLE_HTTP | HTTP_SSE
	Headers           map[string]string
	BearerToken       string
	Timeout           time.Duration
	AllowPrivateHosts bool
}

// RPCError represents a JSON-RPC 2.0 error object returned by an MCP server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	if len(bytes.TrimSpace(e.Data)) > 0 {
		return fmt.Sprintf("mcp rpc error %d: %s (%s)", e.Code, e.Message, string(bytes.TrimSpace(e.Data)))
	}
	return fmt.Sprintf("mcp rpc error %d: %s", e.Code, e.Message)
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type ssePendingResult struct {
	resp rpcResponse
	err  error
}

// Client is a Control Plane native HTTP/SSE MCP client supporting both
// Streamable HTTP and Legacy HTTP+SSE transports.
type Client struct {
	cfg        ServerConfig
	transport  string
	timeout    time.Duration
	httpClient *http.Client
	sseClient  *http.Client

	nextID atomic.Int64

	initMu sync.Mutex

	mu          sync.Mutex
	initialized bool
	sessionID   string

	// Legacy HTTP+SSE state (protected by mu).
	sseConnected bool
	messagesURL  string
	sseCancel    context.CancelFunc
	sseBody      io.ReadCloser
	sseDone      chan struct{}
	sseErr       error
	pending      map[string]chan ssePendingResult
}

// NewClient constructs a new MCP Client for the provided server configuration.
func NewClient(cfg ServerConfig) *Client {
	transport := strings.ToUpper(strings.TrimSpace(cfg.Transport))
	if transport == "" {
		transport = TransportStreamableHTTP
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	headersCopy := make(map[string]string, len(cfg.Headers))
	for k, v := range cfg.Headers {
		headersCopy[k] = v
	}

	normalizedCfg := cfg
	normalizedCfg.EndpointURL = strings.TrimSpace(cfg.EndpointURL)
	normalizedCfg.Transport = transport
	normalizedCfg.Headers = headersCopy
	normalizedCfg.Timeout = timeout

	var httpClient *http.Client
	var sseClient *http.Client
	if normalizedCfg.AllowPrivateHosts {
		tr := &http.Transport{
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: timeout,
		}
		checkRedirect := func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if _, err := netguard.ValidateURL(req.URL.String()); err != nil {
				return err
			}
			return nil
		}
		httpClient = &http.Client{
			Timeout:       timeout,
			Transport:     tr,
			CheckRedirect: checkRedirect,
		}
		sseClient = &http.Client{
			Transport:     tr,
			CheckRedirect: checkRedirect,
		}
	} else {
		protected := netguard.NewSSRFProtectedClient(timeout, nil)
		httpClient = protected
		sseClient = &http.Client{
			Transport:     protected.Transport,
			CheckRedirect: protected.CheckRedirect,
		}
	}

	return &Client{
		cfg:        normalizedCfg,
		transport:  transport,
		timeout:    timeout,
		httpClient: httpClient,
		sseClient:  sseClient,
		pending:    make(map[string]chan ssePendingResult),
	}
}

// SessionID returns the Mcp-Session-Id captured during initialization, if any.
func (c *Client) SessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID
}

// Close terminates any open legacy SSE stream and releases idle HTTP connections.
func (c *Client) Close() error {
	c.closeLegacySSE(errors.New("mcp client closed"))
	c.httpClient.CloseIdleConnections()
	c.sseClient.CloseIdleConnections()
	return nil
}

// Initialize performs the MCP JSON-RPC 2.0 initialize handshake, captures any
// Mcp-Session-Id response header, and sends notifications/initialized.
func (c *Client) Initialize(ctx context.Context) (string, error) {
	c.initMu.Lock()
	defer c.initMu.Unlock()
	return c.initializeLocked(ctx)
}

func (c *Client) ensureInitialized(ctx context.Context) error {
	c.mu.Lock()
	ready := c.initialized && (c.transport != TransportHTTPSSE || c.sseConnected)
	c.mu.Unlock()
	if ready {
		return nil
	}

	c.initMu.Lock()
	defer c.initMu.Unlock()

	c.mu.Lock()
	ready = c.initialized && (c.transport != TransportHTTPSSE || c.sseConnected)
	c.mu.Unlock()
	if ready {
		return nil
	}

	_, err := c.initializeLocked(ctx)
	return err
}

func (c *Client) initializeLocked(ctx context.Context) (string, error) {
	if _, err := c.validateTargetURL(ctx, c.cfg.EndpointURL); err != nil {
		return "", err
	}

	switch c.transport {
	case TransportStreamableHTTP:
		// No persistent pre-connection needed.
	case TransportHTTPSSE:
		c.closeLegacySSE(errors.New("reinitializing mcp sse session"))
		if err := c.connectLegacySSE(ctx); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unsupported mcp transport %q", c.transport)
	}

	initParams := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    clientName,
			"version": clientVersion,
		},
	}

	if _, err := c.callRPC(ctx, "initialize", initParams); err != nil {
		if c.transport == TransportHTTPSSE {
			c.closeLegacySSE(err)
		}
		return "", fmt.Errorf("mcp initialize: %w", err)
	}

	if err := c.notifyRPC(ctx, "notifications/initialized", nil); err != nil {
		if c.transport == TransportHTTPSSE {
			c.closeLegacySSE(err)
		}
		return "", fmt.Errorf("mcp notifications/initialized: %w", err)
	}

	c.mu.Lock()
	c.initialized = true
	sid := c.sessionID
	c.mu.Unlock()

	return sid, nil
}

// ListTools executes tools/list (auto-initializing the session if needed) and returns
// the server's advertised tool specifications.
func (c *Client) ListTools(ctx context.Context) ([]ToolSpec, error) {
	if err := c.ensureInitialized(ctx); err != nil {
		return nil, err
	}

	var allTools []ToolSpec
	seenCursors := make(map[string]struct{})
	var cursor string

	for page := 0; page < maxListToolsPages; page++ {
		var params any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		}

		rawResult, err := c.callRPC(ctx, "tools/list", params)
		if err != nil {
			return nil, fmt.Errorf("mcp tools/list: %w", err)
		}

		var listResp struct {
			Tools []struct {
				Name         string          `json:"name"`
				Description  string          `json:"description"`
				InputSchema  json.RawMessage `json:"inputSchema"`
				OutputSchema json.RawMessage `json:"outputSchema"`
				Annotations  json.RawMessage `json:"annotations"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(rawResult, &listResp); err != nil {
			return nil, fmt.Errorf("decode mcp tools/list result: %w", err)
		}

		for _, t := range listResp.Tools {
			spec := ToolSpec{
				Name:        t.Name,
				Description: t.Description,
			}

			trimmedSchema := bytes.TrimSpace(t.InputSchema)
			if len(trimmedSchema) > 0 && !bytes.Equal(trimmedSchema, []byte("null")) {
				spec.InputSchema = append(json.RawMessage(nil), trimmedSchema...)
			} else {
				spec.InputSchema = json.RawMessage(`{"type":"object"}`)
			}

			trimmedOut := bytes.TrimSpace(t.OutputSchema)
			if len(trimmedOut) > 0 && !bytes.Equal(trimmedOut, []byte("null")) {
				spec.OutputSchema = append(json.RawMessage(nil), trimmedOut...)
			}

			trimmedAnn := bytes.TrimSpace(t.Annotations)
			if len(trimmedAnn) > 0 && !bytes.Equal(trimmedAnn, []byte("null")) {
				spec.Annotations = append(json.RawMessage(nil), trimmedAnn...)
				var ann struct {
					ReadOnlyHint    *bool `json:"readOnlyHint"`
					DestructiveHint *bool `json:"destructiveHint"`
				}
				if err := json.Unmarshal(trimmedAnn, &ann); err == nil {
					if ann.ReadOnlyHint != nil {
						spec.ReadOnlyHint = *ann.ReadOnlyHint
					}
					if ann.DestructiveHint != nil {
						spec.DestructiveHint = *ann.DestructiveHint
					}
				}
			}

			allTools = append(allTools, spec)
		}

		next := strings.TrimSpace(listResp.NextCursor)
		if next == "" {
			break
		}
		if _, dup := seenCursors[next]; dup {
			break
		}
		seenCursors[next] = struct{}{}
		cursor = next
	}

	return allTools, nil
}

// CallTool executes tools/call (auto-initializing if needed) and returns the formatted
// output string, the MCP isError flag, and any transport/protocol error.
func (c *Client) CallTool(ctx context.Context, toolName string, args json.RawMessage) (output string, isError bool, err error) {
	if strings.TrimSpace(toolName) == "" {
		return "", false, errors.New("mcp tools/call: empty tool name")
	}
	if err := c.ensureInitialized(ctx); err != nil {
		return "", false, err
	}

	trimmedArgs := bytes.TrimSpace(args)
	if len(trimmedArgs) == 0 || bytes.Equal(trimmedArgs, []byte("null")) {
		trimmedArgs = []byte("{}")
	}

	params := struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}{
		Name:      toolName,
		Arguments: trimmedArgs,
	}

	rawResult, err := c.callRPC(ctx, "tools/call", params)
	if err != nil {
		return "", false, fmt.Errorf("mcp tools/call %q: %w", toolName, err)
	}

	return parseToolCallResult(rawResult)
}

func parseToolCallResult(raw json.RawMessage) (string, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false, nil
	}

	var res struct {
		Content           []json.RawMessage `json:"content"`
		StructuredContent json.RawMessage   `json:"structuredContent"`
		IsError           bool              `json:"isError"`
	}
	if err := json.Unmarshal(trimmed, &res); err != nil {
		return "", false, fmt.Errorf("decode mcp tools/call result: %w", err)
	}

	if len(res.Content) > 0 {
		parts := make([]string, 0, len(res.Content))
		for _, itemRaw := range res.Content {
			var item struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Data     string `json:"data"`
				MimeType string `json:"mimeType"`
				Resource *struct {
					URI      string `json:"uri"`
					Text     string `json:"text"`
					Blob     string `json:"blob"`
					MimeType string `json:"mimeType"`
				} `json:"resource"`
			}
			if err := json.Unmarshal(itemRaw, &item); err != nil {
				parts = append(parts, string(bytes.TrimSpace(itemRaw)))
				continue
			}

			switch item.Type {
			case "text":
				parts = append(parts, item.Text)
			case "resource":
				if item.Resource != nil {
					if item.Resource.Text != "" {
						parts = append(parts, item.Resource.Text)
					} else if item.Resource.URI != "" {
						parts = append(parts, fmt.Sprintf("[resource: %s]", item.Resource.URI))
					} else {
						parts = append(parts, string(bytes.TrimSpace(itemRaw)))
					}
				}
			case "image":
				parts = append(parts, fmt.Sprintf("[image: %s (%d bytes base64)]", item.MimeType, len(item.Data)))
			case "audio":
				parts = append(parts, fmt.Sprintf("[audio: %s (%d bytes base64)]", item.MimeType, len(item.Data)))
			default:
				if item.Text != "" {
					parts = append(parts, item.Text)
				} else {
					parts = append(parts, string(bytes.TrimSpace(itemRaw)))
				}
			}
		}
		return strings.Join(parts, "\n"), res.IsError, nil
	}

	structured := bytes.TrimSpace(res.StructuredContent)
	if len(structured) > 0 && !bytes.Equal(structured, []byte("null")) {
		return string(structured), res.IsError, nil
	}

	// Check if the result object had a content key explicitly (e.g. {"content":[]}).
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err == nil {
		if _, hasContent := obj["content"]; hasContent {
			return "", res.IsError, nil
		}
	}

	return string(trimmed), res.IsError, nil
}

func (c *Client) callRPC(ctx context.Context, method string, params any) (json.RawMessage, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	id := c.nextID.Add(1)
	idKey := strconv.FormatInt(id, 10)
	payload, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal json-rpc request: %w", err)
	}

	var resp rpcResponse
	switch c.transport {
	case TransportStreamableHTTP:
		resp, err = c.doStreamableHTTPRequest(reqCtx, payload, idKey)
	case TransportHTTPSSE:
		resp, err = c.doLegacySSERequest(reqCtx, payload, idKey)
	default:
		return nil, fmt.Errorf("unsupported mcp transport %q", c.transport)
	}
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, resp.Error
	}
	return resp.Result, nil
}

func (c *Client) notifyRPC(ctx context.Context, method string, params any) error {
	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	payload, err := json.Marshal(rpcNotification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return fmt.Errorf("marshal json-rpc notification: %w", err)
	}

	targetURL := c.cfg.EndpointURL
	if c.transport == TransportHTTPSSE {
		c.mu.Lock()
		targetURL = c.messagesURL
		c.mu.Unlock()
		if targetURL == "" {
			return errors.New("mcp legacy sse messages endpoint not established")
		}
	}

	if _, err := c.validateTargetURL(reqCtx, targetURL); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	c.applyCommonHeaders(req, "application/json", "application/json, text/event-stream")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	c.captureSessionID(resp.Header)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))
		return fmt.Errorf("mcp notification http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodySize))
	return nil
}

func (c *Client) doStreamableHTTPRequest(ctx context.Context, payload []byte, expectedID string) (rpcResponse, error) {
	if _, err := c.validateTargetURL(ctx, c.cfg.EndpointURL); err != nil {
		return rpcResponse{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.EndpointURL, bytes.NewReader(payload))
	if err != nil {
		return rpcResponse{}, err
	}
	c.applyCommonHeaders(req, "application/json", "application/json, text/event-stream")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return rpcResponse{}, err
	}
	defer resp.Body.Close()

	c.captureSessionID(resp.Header)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))
		return rpcResponse{}, fmt.Errorf("mcp http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	if isSSEContentType(resp.Header.Get("Content-Type")) {
		return readMatchingSSEResponse(resp.Body, expectedID)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodySize+1))
	if err != nil {
		return rpcResponse{}, fmt.Errorf("read mcp response body: %w", err)
	}
	if len(body) > maxResponseBodySize {
		return rpcResponse{}, fmt.Errorf("mcp response exceeds max size (%d bytes)", maxResponseBodySize)
	}

	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return rpcResponse{}, errors.New("empty json-rpc response body")
	}

	var rpcResp rpcResponse
	if err := json.Unmarshal(trimmed, &rpcResp); err != nil {
		return rpcResponse{}, fmt.Errorf("decode json-rpc response: %w", err)
	}
	return rpcResp, nil
}

func (c *Client) connectLegacySSE(ctx context.Context) error {
	if _, err := c.validateTargetURL(ctx, c.cfg.EndpointURL); err != nil {
		return err
	}

	handshakeCtx, handshakeCancel := context.WithTimeout(ctx, c.timeout)
	defer handshakeCancel()

	sseCtx, sseCancel := context.WithCancel(context.Background())

	// Abort the initial GET if handshakeCtx cancels before the endpoint event arrives.
	stopCancel := context.AfterFunc(handshakeCtx, sseCancel)

	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, c.cfg.EndpointURL, nil)
	if err != nil {
		stopCancel()
		sseCancel()
		return err
	}
	c.applyCommonHeaders(req, "", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")

	resp, err := c.sseClient.Do(req)
	if err != nil {
		stopCancel()
		sseCancel()
		if handshakeCtx.Err() != nil {
			return fmt.Errorf("mcp sse connect: %w", handshakeCtx.Err())
		}
		return fmt.Errorf("mcp sse connect: %w", err)
	}

	c.captureSessionID(resp.Header)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))
		_ = resp.Body.Close()
		stopCancel()
		sseCancel()
		return fmt.Errorf("mcp sse connect http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	reader := newSSEReader(resp.Body)
	var rawEndpoint string
	for {
		evt, err := reader.Next()
		if err != nil {
			_ = resp.Body.Close()
			stopCancel()
			sseCancel()
			if handshakeCtx.Err() != nil {
				return fmt.Errorf("mcp sse await endpoint: %w", handshakeCtx.Err())
			}
			return fmt.Errorf("mcp sse await endpoint: %w", err)
		}
		if strings.EqualFold(evt.Event, "endpoint") && strings.TrimSpace(evt.Data) != "" {
			rawEndpoint = strings.TrimSpace(evt.Data)
			break
		}
	}
	if !stopCancel() {
		_ = resp.Body.Close()
		sseCancel()
		if handshakeCtx.Err() != nil {
			return fmt.Errorf("mcp sse await endpoint: %w", handshakeCtx.Err())
		}
		return errors.New("mcp sse handshake cancelled")
	}

	baseURL, err := url.Parse(c.cfg.EndpointURL)
	if err != nil {
		_ = resp.Body.Close()
		sseCancel()
		return fmt.Errorf("parse base endpoint url: %w", err)
	}
	relURL, err := baseURL.Parse(rawEndpoint)
	if err != nil {
		_ = resp.Body.Close()
		sseCancel()
		return fmt.Errorf("resolve advertised mcp endpoint %q: %w", rawEndpoint, err)
	}
	resolvedMessagesURL := relURL.String()
	if _, err := c.validateTargetURL(ctx, resolvedMessagesURL); err != nil {
		_ = resp.Body.Close()
		sseCancel()
		return fmt.Errorf("validate advertised mcp endpoint: %w", err)
	}

	doneCh := make(chan struct{})
	c.mu.Lock()
	c.sseConnected = true
	c.messagesURL = resolvedMessagesURL
	c.sseCancel = sseCancel
	c.sseBody = resp.Body
	c.sseDone = doneCh
	c.sseErr = nil
	if c.pending == nil {
		c.pending = make(map[string]chan ssePendingResult)
	}
	c.mu.Unlock()

	go c.runLegacySSEReader(reader, resp.Body, doneCh)
	return nil
}

func (c *Client) runLegacySSEReader(reader *sseReader, body io.ReadCloser, doneCh chan struct{}) {
	defer close(doneCh)
	defer body.Close()

	var readErr error
	for {
		evt, err := reader.Next()
		if err != nil {
			readErr = err
			break
		}
		if evt.Event != "" && !strings.EqualFold(evt.Event, "message") {
			continue
		}
		trimmed := bytes.TrimSpace([]byte(evt.Data))
		if len(trimmed) == 0 {
			continue
		}
		var rpcResp rpcResponse
		if err := json.Unmarshal(trimmed, &rpcResp); err != nil {
			continue
		}
		idKey, hasID := normalizeRPCID(rpcResp.ID)
		if !hasID {
			// Server-initiated notification (e.g. notifications/tools/list_changed).
			continue
		}

		c.mu.Lock()
		ch, ok := c.pending[idKey]
		if ok {
			delete(c.pending, idKey)
		}
		c.mu.Unlock()

		if ok {
			ch <- ssePendingResult{resp: rpcResp}
		}
	}

	if readErr == nil {
		readErr = io.EOF
	}

	c.mu.Lock()
	// Only update state if this goroutine still owns the active SSE stream.
	if c.sseDone == doneCh {
		c.sseConnected = false
		c.initialized = false
		c.sseErr = readErr
		for idKey, ch := range c.pending {
			ch <- ssePendingResult{err: fmt.Errorf("mcp sse stream closed: %w", readErr)}
			delete(c.pending, idKey)
		}
	}
	c.mu.Unlock()
}

func (c *Client) closeLegacySSE(reason error) {
	c.mu.Lock()
	cancel := c.sseCancel
	body := c.sseBody
	done := c.sseDone
	c.sseConnected = false
	c.initialized = false
	c.messagesURL = ""
	c.sseCancel = nil
	c.sseBody = nil
	c.sseDone = nil
	for idKey, ch := range c.pending {
		ch <- ssePendingResult{err: reason}
		delete(c.pending, idKey)
	}
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if body != nil {
		_ = body.Close()
	}
	if done != nil {
		<-done
	}
}

func (c *Client) doLegacySSERequest(ctx context.Context, payload []byte, idKey string) (rpcResponse, error) {
	ch := make(chan ssePendingResult, 1)

	c.mu.Lock()
	if !c.sseConnected || c.messagesURL == "" {
		sseErr := c.sseErr
		c.mu.Unlock()
		if sseErr != nil {
			return rpcResponse{}, fmt.Errorf("mcp sse stream not connected: %w", sseErr)
		}
		return rpcResponse{}, errors.New("mcp sse stream not connected")
	}
	targetURL := c.messagesURL
	c.pending[idKey] = ch
	c.mu.Unlock()

	removePending := func() {
		c.mu.Lock()
		if cur, ok := c.pending[idKey]; ok && cur == ch {
			delete(c.pending, idKey)
		}
		c.mu.Unlock()
	}

	if _, err := c.validateTargetURL(ctx, targetURL); err != nil {
		removePending()
		return rpcResponse{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		removePending()
		return rpcResponse{}, err
	}
	c.applyCommonHeaders(req, "application/json", "application/json, text/event-stream")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		removePending()
		return rpcResponse{}, err
	}
	defer resp.Body.Close()

	c.captureSessionID(resp.Header)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))
		removePending()
		return rpcResponse{}, fmt.Errorf("mcp sse post http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	// Some hybrid servers return the JSON-RPC response directly in the POST body.
	if resp.StatusCode == http.StatusOK && isJSONContentType(resp.Header.Get("Content-Type")) {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodySize+1))
		if readErr == nil && len(body) <= maxResponseBodySize {
			trimmed := bytes.TrimSpace(body)
			if len(trimmed) > 0 {
				var inlineResp rpcResponse
				if json.Unmarshal(trimmed, &inlineResp) == nil {
					if gotID, ok := normalizeRPCID(inlineResp.ID); ok && gotID == idKey {
						removePending()
						return inlineResp, nil
					}
				}
			}
		}
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodySize))
	}

	select {
	case res := <-ch:
		return res.resp, res.err
	case <-ctx.Done():
		removePending()
		return rpcResponse{}, ctx.Err()
	}
}

func (c *Client) validateTargetURL(ctx context.Context, rawURL string) (*url.URL, error) {
	u, err := netguard.ValidateURL(rawURL)
	if err != nil {
		return nil, err
	}
	if !c.cfg.AllowPrivateHosts {
		if _, err := netguard.CheckHostAllowed(ctx, nil, u.Hostname()); err != nil {
			return nil, err
		}
	}
	return u, nil
}

func (c *Client) applyCommonHeaders(req *http.Request, contentType, accept string) {
	for k, v := range c.cfg.Headers {
		if strings.TrimSpace(k) == "" {
			continue
		}
		req.Header.Set(k, v)
	}
	if c.cfg.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.BearerToken)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	c.mu.Lock()
	sid := c.sessionID
	c.mu.Unlock()
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
}

func (c *Client) captureSessionID(h http.Header) {
	sid := strings.TrimSpace(h.Get("Mcp-Session-Id"))
	if sid == "" {
		return
	}
	c.mu.Lock()
	c.sessionID = sid
	c.mu.Unlock()
}

// IsLocalhostURL detects localhost, 127.0.0.1, [::1], ::1, 0.0.0.0 (and loopback/unspecified
// equivalents) for automatic LOCAL_DAEMON vs CLOUD_GATEWAY MCP placement routing.
func IsLocalhostURL(rawURL string) bool {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return false
	}

	// Handle bare IP literals such as "::1", "127.0.0.1", "0.0.0.0".
	if ip, err := netip.ParseAddr(trimmed); err == nil {
		unmapped := ip.Unmap()
		return unmapped.IsLoopback() || unmapped.IsUnspecified()
	}

	toParse := trimmed
	if !strings.Contains(toParse, "://") {
		toParse = "http://" + toParse
	}

	u, err := url.Parse(toParse)
	if err != nil {
		return false
	}

	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	if host == "" {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		unmapped := ip.Unmap()
		return unmapped.IsLoopback() || unmapped.IsUnspecified()
	}
	return false
}

// --- SSE parsing helpers ---

type sseEvent struct {
	Event string
	Data  string
}

type sseReader struct {
	br *bufio.Reader
}

func newSSEReader(r io.Reader) *sseReader {
	return &sseReader{br: bufio.NewReaderSize(r, 16*1024)}
}

func (r *sseReader) Next() (sseEvent, error) {
	var eventType string
	var dataLines []string
	var totalBytes int

	for {
		line, err := r.br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return sseEvent{}, err
		}

		if len(line) > 0 {
			totalBytes += len(line)
			if totalBytes > maxResponseBodySize {
				return sseEvent{}, fmt.Errorf("sse event exceeds max size (%d bytes)", maxResponseBodySize)
			}

			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if len(dataLines) > 0 {
					return sseEvent{
						Event: eventType,
						Data:  strings.Join(dataLines, "\n"),
					}, nil
				}
				// Reset event type on blank line even if no data was present.
				eventType = ""
			} else if !strings.HasPrefix(line, ":") {
				field := line
				value := ""
				if idx := strings.IndexByte(line, ':'); idx >= 0 {
					field = line[:idx]
					value = line[idx+1:]
					if strings.HasPrefix(value, " ") {
						value = value[1:]
					}
				}
				switch field {
				case "event":
					eventType = value
				case "data":
					dataLines = append(dataLines, value)
				}
			}
		}

		if errors.Is(err, io.EOF) {
			if len(dataLines) > 0 {
				return sseEvent{
					Event: eventType,
					Data:  strings.Join(dataLines, "\n"),
				}, nil
			}
			return sseEvent{}, io.EOF
		}
	}
}

func readMatchingSSEResponse(body io.Reader, expectedID string) (rpcResponse, error) {
	reader := newSSEReader(body)
	for {
		evt, err := reader.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return rpcResponse{}, fmt.Errorf("sse stream ended before response for id %s", expectedID)
			}
			return rpcResponse{}, fmt.Errorf("read sse response: %w", err)
		}
		if evt.Event != "" && !strings.EqualFold(evt.Event, "message") {
			continue
		}
		trimmed := bytes.TrimSpace([]byte(evt.Data))
		if len(trimmed) == 0 {
			continue
		}
		var rpcResp rpcResponse
		if err := json.Unmarshal(trimmed, &rpcResp); err != nil {
			return rpcResponse{}, fmt.Errorf("decode sse json-rpc payload: %w", err)
		}
		gotID, hasID := normalizeRPCID(rpcResp.ID)
		if !hasID {
			// Skip server-sent notifications interleaved in the SSE stream.
			continue
		}
		if gotID == expectedID {
			return rpcResp, nil
		}
	}
}

func normalizeRPCID(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	var num int64
	if err := json.Unmarshal(trimmed, &num); err == nil {
		return strconv.FormatInt(num, 10), true
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err == nil {
		return strconv.FormatInt(int64(f), 10), true
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		return s, true
	}
	return string(trimmed), true
}

func isSSEContentType(ct string) bool {
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "text/event-stream")
	}
	return strings.EqualFold(mediaType, "text/event-stream")
}

func isJSONContentType(ct string) bool {
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "application/json")
	}
	return strings.EqualFold(mediaType, "application/json")
}
