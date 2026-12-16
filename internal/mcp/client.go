package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/king-ly01/lyonex/internal/config"
	"github.com/king-ly01/lyonex/internal/tools"
)

const (
	defaultInputSchema = `{"type":"object","properties":{}}`
	maxStderrBytes     = 16 * 1024
	closeGracePeriod   = 250 * time.Millisecond
	killWaitTimeout    = 5 * time.Second
)

type MCPToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type boundedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func newBoundedBuffer(max int) *boundedBuffer {
	return &boundedBuffer{max: max}
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len()+len(p) > b.max {
		existing := b.buf.Bytes()
		combined := make([]byte, 0, len(existing)+len(p))
		combined = append(combined, existing...)
		combined = append(combined, p...)
		if len(combined) > b.max {
			combined = combined[len(combined)-b.max:]
		}
		b.buf.Reset()
		_, _ = b.buf.Write(combined)
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResult struct {
	result json.RawMessage
	err    error
}

type Client struct {
	name   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr *boundedBuffer

	writeMu sync.Mutex

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan rpcResult
	closed  bool

	readerDone chan struct{}
	waitDone   chan struct{}

	closeOnce sync.Once
	closeErr  error
}

func StartClient(ctx context.Context, name string, cfg config.MCPServerConfig) (*Client, error) {
	if strings.TrimSpace(cfg.Command) == "" {
		return nil, fmt.Errorf("mcp server %q: command is required", name)
	}

	cmd := exec.Command(cfg.Command, cfg.Args...)
	cmd.Env = mergeEnv(os.Environ(), cfg.Env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stderrBuf := newBoundedBuffer(maxStderrBytes)
	cmd.Stderr = stderrBuf

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp server %q: stdin pipe: %w", name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("mcp server %q: stdout pipe: %w", name, err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("mcp server %q: start: %w", name, err)
	}

	c := &Client{
		name:       name,
		cmd:        cmd,
		stdin:      stdin,
		stdout:     stdout,
		stderr:     stderrBuf,
		pending:    make(map[int64]chan rpcResult),
		readerDone: make(chan struct{}),
		waitDone:   make(chan struct{}),
	}

	go c.readLoop(bufio.NewReader(stdout))
	go func() {
		<-c.readerDone
		_ = cmd.Wait()
		close(c.waitDone)
	}()

	_, err = c.request(ctx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "lyonex",
			"version": "0.1.0",
		},
	})
	if err != nil {
		startErr := c.withStderr("initialize", err)
		_ = c.Close()
		return nil, startErr
	}

	if err := c.notify("notifications/initialized", nil); err != nil {
		startErr := c.withStderr("initialized notification", err)
		_ = c.Close()
		return nil, startErr
	}

	return c, nil
}

func mergeEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		key, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, exists := overrides[key]; exists {
				continue
			}
		}
		out = append(out, kv)
	}
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+overrides[k])
	}
	return out
}

func (c *Client) withStderr(stage string, err error) error {
	tail := strings.TrimSpace(c.stderr.String())
	if tail != "" {
		return fmt.Errorf("mcp server %q %s: %w (stderr: %s)", c.name, stage, err, tail)
	}
	return fmt.Errorf("mcp server %q %s: %w", c.name, stage, err)
}

func (c *Client) readLoop(r *bufio.Reader) {
	defer close(c.readerDone)
	for {
		line, err := r.ReadString('\n')
		if len(line) > 0 {
			if perr := c.processLine(r, line); perr != nil {
				c.failPending(perr)
				return
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				c.failPending(errors.New("mcp server closed stdout"))
			} else {
				c.failPending(fmt.Errorf("read mcp stdout: %w", err))
			}
			return
		}
	}
}

func (c *Client) processLine(r *bufio.Reader, line string) error {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return nil
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "content-length:") || strings.HasPrefix(lower, "content-type:") {
		contentLength := -1
		if n, ok := parseContentLength(trimmed); ok {
			contentLength = n
		}
		for {
			hdr, err := r.ReadString('\n')
			if len(hdr) > 0 {
				ht := strings.TrimSpace(hdr)
				if ht == "" {
					break
				}
				if n, ok := parseContentLength(ht); ok {
					contentLength = n
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					return fmt.Errorf("incomplete lsp header: %w", err)
				}
				return fmt.Errorf("read lsp header: %w", err)
			}
		}
		if contentLength < 0 {
			return nil
		}
		body := make([]byte, contentLength)
		if _, err := io.ReadFull(r, body); err != nil {
			return fmt.Errorf("read lsp body: %w", err)
		}
		c.handlePayload(body)
		return nil
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		c.handlePayload([]byte(trimmed))
	}
	return nil
}

func parseContentLength(line string) (int, bool) {
	colon := strings.IndexByte(line, ':')
	if colon < 0 {
		return 0, false
	}
	if !strings.EqualFold(strings.TrimSpace(line[:colon]), "content-length") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(line[colon+1:]))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func (c *Client) handlePayload(data []byte) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return
	}
	if trimmed[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			return
		}
		for _, item := range batch {
			c.handleMessage(item)
		}
		return
	}
	c.handleMessage(trimmed)
}

func (c *Client) handleMessage(data []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return
	}
	if msg.Method != "" {
		if len(msg.ID) > 0 && !isNullRaw(msg.ID) {
			c.respondServerRequest(&msg)
		}
		return
	}
	id, ok := parseRPCID(msg.ID)
	if !ok {
		return
	}
	res := rpcResult{result: msg.Result}
	if msg.Error != nil {
		res.err = fmt.Errorf("mcp error %d: %s", msg.Error.Code, msg.Error.Message)
	}
	c.mu.Lock()
	ch, exists := c.pending[id]
	if exists {
		delete(c.pending, id)
	}
	c.mu.Unlock()
	if exists {
		ch <- res
	}
}

func (c *Client) respondServerRequest(msg *rpcMessage) {
	var payload any
	if msg.Method == "ping" {
		payload = map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result":  map[string]any{},
		}
	} else {
		payload = map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"error": map[string]any{
				"code":    -32601,
				"message": "Method not found",
			},
		}
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_ = c.writeLine(data)
}

func isNullRaw(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func parseRPCID(raw json.RawMessage) (int64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	var num json.Number
	if err := json.Unmarshal(trimmed, &num); err == nil {
		if id, err := strconv.ParseInt(num.String(), 10, 64); err == nil {
			return id, true
		}
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		if id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			return id, true
		}
	}
	return 0, false
}

func (c *Client) writeLine(data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	buf := make([]byte, 0, len(data)+1)
	buf = append(buf, data...)
	buf = append(buf, '\n')
	_, err := c.stdin.Write(buf)
	return err
}

func (c *Client) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errors.New("mcp client closed")
	}
	c.nextID++
	id := c.nextID
	ch := make(chan rpcResult, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		payload["params"] = params
	}
	data, err := json.Marshal(payload)
	if err != nil {
		c.removePending(id)
		return nil, err
	}
	if err := c.writeLine(data); err != nil {
		c.removePending(id)
		return nil, fmt.Errorf("write mcp request %s: %w", method, err)
	}

	select {
	case <-ctx.Done():
		c.removePending(id)
		return nil, ctx.Err()
	case res := <-ch:
		if res.err != nil {
			return nil, res.err
		}
		return res.result, nil
	}
}

func (c *Client) notify(method string, params any) error {
	payload := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		payload["params"] = params
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if err := c.writeLine(data); err != nil {
		return fmt.Errorf("write mcp notification %s: %w", method, err)
	}
	return nil
}

func (c *Client) removePending(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *Client) failPending(err error) {
	c.mu.Lock()
	c.closed = true
	pending := c.pending
	c.pending = make(map[int64]chan rpcResult)
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- rpcResult{err: err}
	}
}

func (c *Client) ListTools(ctx context.Context) ([]MCPToolInfo, error) {
	var out []MCPToolInfo
	cursor := ""
	seen := make(map[string]bool)
	for page := 0; page < 1000; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.request(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var res struct {
			Tools      []MCPToolInfo `json:"tools"`
			NextCursor string        `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, fmt.Errorf("parse tools/list result: %w", err)
		}
		for _, t := range res.Tools {
			schema := bytes.TrimSpace(t.InputSchema)
			if len(schema) == 0 || bytes.Equal(schema, []byte("null")) {
				t.InputSchema = json.RawMessage(defaultInputSchema)
			}
			out = append(out, t)
		}
		if res.NextCursor == "" || seen[res.NextCursor] {
			break
		}
		seen[res.NextCursor] = true
		cursor = res.NextCursor
	}
	return out, nil
}

func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (tools.RichOutput, bool, error) {
	argsObj := json.RawMessage(`{}`)
	trimmedArgs := bytes.TrimSpace(args)
	if len(trimmedArgs) > 0 && !bytes.Equal(trimmedArgs, []byte("null")) {
		argsObj = trimmedArgs
	}
	raw, err := c.request(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": argsObj,
	})
	if err != nil {
		return tools.RichOutput{}, false, err
	}

	var res struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
			Resource *struct {
				URI      string `json:"uri"`
				MimeType string `json:"mimeType"`
				Text     string `json:"text"`
				Blob     string `json:"blob"`
			} `json:"resource"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return tools.RichOutput{}, false, fmt.Errorf("parse tools/call result: %w", err)
	}

	var parts []string
	var images []tools.ImageAttachment
	for _, item := range res.Content {
		switch item.Type {
		case "text":
			parts = append(parts, item.Text)
		case "image":
			mime := item.MimeType
			if mime == "" {
				mime = "application/octet-stream"
			}
			images = append(images, tools.ImageAttachment{
				MIMEType:   mime,
				Base64Data: item.Data,
			})
			parts = append(parts, fmt.Sprintf("[image: %s, %d bytes]", mime, base64ByteLen(item.Data)))
		case "resource":
			if item.Resource != nil {
				parts = append(parts, formatResource(item.Resource.URI, item.Resource.Text, item.Resource.Blob))
			}
		}
	}

	out := tools.RichOutput{
		Text:   strings.Join(parts, "\n"),
		Images: images,
	}
	return out, res.IsError, nil
}

func formatResource(uri, text, blob string) string {
	if text != "" {
		return fmt.Sprintf("[resource: %s]\n%s", uri, text)
	}
	if blob != "" {
		return fmt.Sprintf("[resource: %s, blob: %d bytes]", uri, base64ByteLen(blob))
	}
	return fmt.Sprintf("[resource: %s]", uri)
}

func base64ByteLen(data string) int {
	if decoded, err := base64.StdEncoding.DecodeString(data); err == nil {
		return len(decoded)
	}
	return base64.StdEncoding.DecodedLen(len(data))
}

func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		if c.stdin != nil {
			_ = c.stdin.Close()
		}

		exited := false
		select {
		case <-c.waitDone:
			exited = true
		case <-time.After(closeGracePeriod):
		}
		if !exited {
			if c.cmd != nil && c.cmd.Process != nil {
				_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
			}
			select {
			case <-c.waitDone:
			case <-time.After(killWaitTimeout):
				c.closeErr = errors.New("timed out waiting for mcp server to exit")
			}
		}
		c.failPending(errors.New("mcp client closed"))
		if c.stdout != nil {
			_ = c.stdout.Close()
		}
	})
	return c.closeErr
}
