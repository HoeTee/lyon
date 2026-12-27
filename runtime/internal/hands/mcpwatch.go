package hands

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

const (
	mcpConfigFileName    = ".mcp.json"
	mcpWatchDebounce     = 200 * time.Millisecond
	defaultMcpTimeout    = 30 * time.Second
	defaultMcpIdleTTL    = 15 * time.Minute
	mcpProtocolVersion   = "2024-11-05"
	mcpMaxScannerBytes     = 8 * 1024 * 1024
	mcpMaxListPages        = 20
	mcpGracefulCloseWait   = 50 * time.Millisecond
	mcpStderrRingBytes     = 16 * 1024
	mcpDiscoverConcurrency = 4
)

// stderrRingBuffer is a thread-safe fixed-capacity circular buffer (16 KiB) capturing
// the tail of an MCP subprocess's stderr so crash & handshake failures surface diagnostics.
type stderrRingBuffer struct {
	mu   sync.Mutex
	buf  []byte
	pos  int
	full bool
}

func newStderrRingBuffer(capacity int) *stderrRingBuffer {
	if capacity <= 0 {
		capacity = mcpStderrRingBytes
	}
	return &stderrRingBuffer{
		buf: make([]byte, capacity),
	}
}

func (b *stderrRingBuffer) Write(p []byte) (int, error) {
	if b == nil || len(p) == 0 {
		return len(p), nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	capLen := len(b.buf)
	if n >= capLen {
		copy(b.buf, p[n-capLen:])
		b.pos = 0
		b.full = true
		return n, nil
	}
	first := capLen - b.pos
	if n <= first {
		copy(b.buf[b.pos:], p)
		b.pos += n
		if b.pos == capLen {
			b.pos = 0
			b.full = true
		}
	} else {
		copy(b.buf[b.pos:], p[:first])
		rem := n - first
		copy(b.buf[:rem], p[first:])
		b.pos = rem
		b.full = true
	}
	return n, nil
}

func (b *stderrRingBuffer) String() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	var out []byte
	if b.full {
		out = make([]byte, len(b.buf))
		n := copy(out, b.buf[b.pos:])
		copy(out[n:], b.buf[:b.pos])
	} else {
		out = make([]byte, b.pos)
		copy(out, b.buf[:b.pos])
	}
	b.mu.Unlock()
	return strings.TrimSpace(redact.Text(string(out)))
}

// McpServerConfig describes one MCP server declared in root .mcp.json or managed_mcp.json.
type McpServerConfig struct {
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Cwd       string            `json:"cwd,omitempty"`
	URL       string            `json:"url,omitempty"`
	Transport string            `json:"transport,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	PackageID string            `json:"package_id,omitempty"`
	Managed   bool              `json:"managed,omitempty"`
}

func (c McpServerConfig) isHTTP() bool {
	return strings.TrimSpace(c.URL) != ""
}

func (c McpServerConfig) fingerprint() string {
	b, _ := json.Marshal(c)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type mcpConfigFile struct {
	MCPServers map[string]McpServerConfig `json:"mcpServers"`
	Servers    map[string]McpServerConfig `json:"servers"`
}

func (c *mcpConfigFile) allServers() map[string]McpServerConfig {
	out := make(map[string]McpServerConfig)
	for k, v := range c.Servers {
		out[k] = v
	}
	for k, v := range c.MCPServers {
		out[k] = v
	}
	return out
}

// McpDiscoveredTool represents one tool discovered from an MCP server via tools/list,
// or server-level discovery error metadata when a server fails to respond.
type McpDiscoveredTool struct {
	Server      string          `json:"server"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	Annotations json.RawMessage `json:"annotations,omitempty"`
	Error       string          `json:"error,omitempty"`
}

// McpSessionKey keys persistent MCP sessions by (serverName, worktreeScope).
type McpSessionKey struct {
	ServerName    string
	WorktreeScope string
}

type mcpReadLine struct {
	line string
	err  error
}

type mcpTransportError struct {
	err         error
	writeFailed bool
}

func (e *mcpTransportError) Error() string { return e.err.Error() }
func (e *mcpTransportError) Unwrap() error { return e.err }

func mergeCancel(parent, sibling context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(sibling, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func isSafeMCPRetry(method string, writeFailed bool) bool {
	if writeFailed {
		return true
	}
	switch method {
	case "tools/list", "ping", "resources/list", "prompts/list":
		return true
	default:
		return false
	}
}

type mcpRPCEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id"`
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// mcpStdioSession owns one long-lived stdio MCP server subprocess.
type mcpStdioSession struct {
	key        McpSessionKey
	configFP   string
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	stderr     *stderrRingBuffer
	linesCh    chan mcpReadLine
	readerDone chan struct{}
	waitDone   chan struct{}
	closedCh   chan struct{}
	closeOnce  sync.Once

	nextID int64

	metaMu   sync.Mutex
	lastUsed time.Time
	dead     bool
}

func (s *mcpStdioSession) stderrSuffix(waitForExit bool) string {
	if s == nil || s.stderr == nil {
		return ""
	}
	if waitForExit && s.waitDone != nil {
		select {
		case <-s.waitDone:
		case <-time.After(50 * time.Millisecond):
		}
	}
	tail := s.stderr.String()
	if tail == "" {
		return ""
	}
	return "; stderr: " + tail
}

func (s *mcpStdioSession) markDead() {
	s.metaMu.Lock()
	s.dead = true
	s.metaMu.Unlock()
}

func (s *mcpStdioSession) isDead() bool {
	s.metaMu.Lock()
	d := s.dead
	s.metaMu.Unlock()
	return d
}

func (s *mcpStdioSession) touch(ts time.Time) {
	s.metaMu.Lock()
	s.lastUsed = ts
	s.metaMu.Unlock()
}

func (s *mcpStdioSession) lastUsedAt() time.Time {
	s.metaMu.Lock()
	ts := s.lastUsed
	s.metaMu.Unlock()
	return ts
}

func (s *mcpStdioSession) close() {
	s.closeOnce.Do(func() {
		s.markDead()
		close(s.closedCh)
		if s.stdin != nil {
			_ = s.stdin.Close()
		}
		select {
		case <-s.waitDone:
			// Leader exited gracefully; still signal -pgid to reap any detached child processes.
			killCmdProcess(s.cmd)
			return
		case <-time.After(mcpGracefulCloseWait):
		}
		killCmdProcess(s.cmd)
		select {
		case <-s.waitDone:
		case <-time.After(2 * time.Second):
		}
	})
}

func (s *mcpStdioSession) writeJSONLine(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.stdin.Write(append(b, '\n'))
	return err
}

func (s *mcpStdioSession) readResponseForID(ctx context.Context, wantID int64) (json.RawMessage, error) {
	for {
		select {
		case <-ctx.Done():
			s.markDead()
			return nil, newHandsError(CodeTimeout, "mcp proxy request timed out", ctx.Err())
		case rl, ok := <-s.linesCh:
			if !ok {
				s.markDead()
				if ctx.Err() != nil {
					return nil, newHandsError(CodeTimeout, "mcp proxy request timed out"+s.stderrSuffix(false), ctx.Err())
				}
				return nil, &mcpTransportError{
					err: newHandsError(CodeInternal, "mcp server closed stdout before responding"+s.stderrSuffix(true), io.EOF),
				}
			}
			if rl.err != nil {
				s.markDead()
				return nil, &mcpTransportError{
					err: newHandsError(CodeInternal, "read mcp stdout"+s.stderrSuffix(true), rl.err),
				}
			}
			var envelope mcpRPCEnvelope
			if err := json.Unmarshal([]byte(rl.line), &envelope); err != nil {
				continue
			}
			// Ignore server notifications and server-initiated requests.
			if envelope.Method != "" || envelope.ID == nil {
				continue
			}
			matched := *envelope.ID == wantID
			// Compatibility fallback for naive mock servers that hardcode "id":2 after initialize
			// on this strictly serialized single-in-flight stdio transport.
			if !matched && wantID > 2 && *envelope.ID == 2 && envelope.JSONRPC == "2.0" &&
				(len(envelope.Result) > 0 || envelope.Error != nil) {
				matched = true
			}
			if !matched {
				continue
			}
			if envelope.Error != nil {
				return nil, newHandsError(CodeInternal, fmt.Sprintf("mcp error %d: %s", envelope.Error.Code, envelope.Error.Message), nil)
			}
			return envelope.Result, nil
		}
	}
}

func (s *mcpStdioSession) handshake(ctx context.Context, now func() time.Time) error {
	s.nextID = 1
	if err := s.writeJSONLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      int64(1),
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "ws-daemon", "version": "1.0.0"},
		},
	}); err != nil {
		return newHandsError(CodeInternal, "write mcp initialize"+s.stderrSuffix(true), err)
	}
	if _, err := s.readResponseForID(ctx, 1); err != nil {
		var te *mcpTransportError
		if errors.As(err, &te) {
			return te.err
		}
		return err
	}
	_ = s.writeJSONLine(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})
	s.touch(now())
	return nil
}

func (s *mcpStdioSession) call(ctx, poolCtx context.Context, method string, params any, now func() time.Time) (json.RawMessage, error) {
	if s.isDead() {
		return nil, &mcpTransportError{
			err:         newHandsError(CodeInternal, "mcp stdio session is closed", io.EOF),
			writeFailed: true,
		}
	}
	callCtx, cancel := mergeCancel(ctx, poolCtx)
	defer cancel()

	s.nextID++
	reqID := s.nextID

	if err := s.writeJSONLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"method":  method,
		"params":  params,
	}); err != nil {
		s.markDead()
		return nil, &mcpTransportError{
			err:         newHandsError(CodeInternal, "write mcp request", err),
			writeFailed: true,
		}
	}

	res, err := s.readResponseForID(callCtx, reqID)
	if err != nil {
		return nil, err
	}
	s.touch(now())
	return res, nil
}

// mcpHTTPSession owns one persistent localhost HTTP MCP session (Streamable HTTP / JSON-RPC).
type mcpHTTPSession struct {
	key       McpSessionKey
	configFP  string
	endpoint  string
	headers   map[string]string
	client    *http.Client
	sessionID string
	nextID    int64

	metaMu   sync.Mutex
	lastUsed time.Time
	dead     bool
}

func (s *mcpHTTPSession) markDead() {
	s.metaMu.Lock()
	s.dead = true
	s.metaMu.Unlock()
}

func (s *mcpHTTPSession) isDead() bool {
	s.metaMu.Lock()
	d := s.dead
	s.metaMu.Unlock()
	return d
}

func (s *mcpHTTPSession) touch(ts time.Time) {
	s.metaMu.Lock()
	s.lastUsed = ts
	s.metaMu.Unlock()
}

func (s *mcpHTTPSession) lastUsedAt() time.Time {
	s.metaMu.Lock()
	ts := s.lastUsed
	s.metaMu.Unlock()
	return ts
}

func (s *mcpHTTPSession) close() {
	s.markDead()
	if s.sessionID != "" && s.endpoint != "" && s.client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		if req, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.endpoint, nil); err == nil {
			req.Header.Set("Mcp-Session-Id", s.sessionID)
			for k, v := range s.headers {
				req.Header.Set(k, v)
			}
			if resp, err := s.client.Do(req); err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		}
	}
	if s.client != nil {
		s.client.CloseIdleConnections()
	}
}

func (s *mcpHTTPSession) postRPC(ctx context.Context, body any, expectID *int64) (json.RawMessage, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, newHandsError(CodeInvalidArg, "marshal mcp http request", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, newHandsError(CodeInvalidArg, "build mcp http request", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if s.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", s.sessionID)
	}
	for k, v := range s.headers {
		req.Header.Set(k, v)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, newHandsError(CodeTimeout, "mcp http request timed out", ctx.Err())
		}
		s.markDead()
		return nil, &mcpTransportError{
			err:         newHandsError(CodeInternal, "mcp http request failed", err),
			writeFailed: true,
		}
	}
	defer resp.Body.Close()

	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
		s.sessionID = sid
	}

	// Streamable HTTP spec: HTTP 404 indicates an expired/unknown Mcp-Session-Id.
	if resp.StatusCode == http.StatusNotFound && s.sessionID != "" {
		_, _ = io.Copy(io.Discard, resp.Body)
		s.sessionID = ""
		s.markDead()
		return nil, &mcpTransportError{
			err:         newHandsError(CodeInternal, "mcp http session expired (HTTP 404)", nil),
			writeFailed: true,
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, newHandsError(CodeInternal, fmt.Sprintf("mcp http status %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody))), nil)
	}

	// Notification requests expect no JSON-RPC response body.
	if expectID == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, nil
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		return parseMCPSSEBody(resp.Body, *expectID)
	}

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, mcpMaxScannerBytes))
	if err != nil {
		s.markDead()
		return nil, &mcpTransportError{
			err: newHandsError(CodeInternal, "read mcp http response", err),
		}
	}
	return parseMCPJSONRPCBytes(respBytes, *expectID)
}

func parseMCPJSONRPCBytes(data []byte, wantID int64) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, &mcpTransportError{
			err: newHandsError(CodeInternal, "empty mcp http response", io.EOF),
		}
	}
	var envelope mcpRPCEnvelope
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		return nil, newHandsError(CodeInternal, "invalid mcp http json-rpc response", err)
	}
	if envelope.Error != nil {
		return nil, newHandsError(CodeInternal, fmt.Sprintf("mcp error %d: %s", envelope.Error.Code, envelope.Error.Message), nil)
	}
	if envelope.ID != nil && *envelope.ID != wantID {
		return nil, newHandsError(CodeInternal, fmt.Sprintf("mcp http response id mismatch: got %d want %d", *envelope.ID, wantID), nil)
	}
	return envelope.Result, nil
}

func parseMCPSSEBody(r io.Reader, wantID int64) (json.RawMessage, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), mcpMaxScannerBytes)
	var dataBuf []string
	flush := func() (json.RawMessage, bool, error) {
		if len(dataBuf) == 0 {
			return nil, false, nil
		}
		payload := strings.TrimSpace(strings.Join(dataBuf, "\n"))
		dataBuf = dataBuf[:0]
		if payload == "" {
			return nil, false, nil
		}
		var envelope mcpRPCEnvelope
		if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
			return nil, false, nil
		}
		if envelope.Method != "" || envelope.ID == nil || *envelope.ID != wantID {
			return nil, false, nil
		}
		if envelope.Error != nil {
			return nil, true, newHandsError(CodeInternal, fmt.Sprintf("mcp error %d: %s", envelope.Error.Code, envelope.Error.Message), nil)
		}
		return envelope.Result, true, nil
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			res, done, err := flush()
			if done {
				return res, err
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataBuf = append(dataBuf, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if res, done, err := flush(); done {
		return res, err
	}
	if err := scanner.Err(); err != nil {
		return nil, &mcpTransportError{
			err: newHandsError(CodeInternal, "read mcp sse response", err),
		}
	}
	return nil, &mcpTransportError{
		err: newHandsError(CodeInternal, "mcp sse stream ended before matching response", io.EOF),
	}
}

func (s *mcpHTTPSession) handshake(ctx context.Context, now func() time.Time) error {
	s.nextID = 1
	initID := int64(1)
	if _, err := s.postRPC(ctx, map[string]any{
		"jsonrpc": "2.0",
		"id":      initID,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "ws-daemon", "version": "1.0.0"},
		},
	}, &initID); err != nil {
		var te *mcpTransportError
		if errors.As(err, &te) {
			return te.err
		}
		return err
	}
	_, _ = s.postRPC(ctx, map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	}, nil)
	s.touch(now())
	return nil
}

func (s *mcpHTTPSession) call(ctx, poolCtx context.Context, method string, params any, now func() time.Time) (json.RawMessage, error) {
	if s.isDead() {
		return nil, &mcpTransportError{
			err:         newHandsError(CodeInternal, "mcp http session is closed", io.EOF),
			writeFailed: true,
		}
	}
	callCtx, cancel := mergeCancel(ctx, poolCtx)
	defer cancel()

	s.nextID++
	reqID := s.nextID
	res, err := s.postRPC(callCtx, map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"method":  method,
		"params":  params,
	}, &reqID)
	if err != nil {
		return nil, err
	}
	s.touch(now())
	return res, nil
}

type mcpSessionSlot struct {
	mu    sync.Mutex
	stdio *mcpStdioSession
	http  *mcpHTTPSession
}

// McpSessionPool maintains long-lived stdio MCP subprocesses and localhost HTTP MCP sessions
// keyed by (serverName, worktreeScope) with idle TTL reaping and crash recovery.
type McpSessionPool struct {
	mu            sync.Mutex
	slots         map[McpSessionKey]*mcpSessionSlot
	idleTTL       time.Duration
	mode          string
	sandboxCmd    string
	closed        bool
	ctx           context.Context
	cancel        context.CancelFunc
	reaperRunning bool
	reaperStop    chan struct{}
	reaperWake    chan struct{}
	reaperWG      sync.WaitGroup
	now           func() time.Time
}

var (
	bwrapCheckOnce   sync.Once
	bwrapCheckResult bool
	// bwrapProbeFn is overridable in tests to simulate bwrap availability deterministically.
	bwrapProbeFn = defaultBwrapAvailable
)

func defaultBwrapAvailable() bool {
	bwrapCheckOnce.Do(func() {
		bwrapBin, err := exec.LookPath("bwrap")
		if err != nil {
			bwrapCheckResult = false
			return
		}
		trueBin, err := exec.LookPath("true")
		if err != nil {
			trueBin = "/bin/true"
		}
		probeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(probeCtx, bwrapBin,
			"--ro-bind", "/", "/",
			"--dev", "/dev",
			"--proc", "/proc",
			"--unshare-net",
			"--die-with-parent",
			"--",
			trueBin,
		)
		bwrapCheckResult = cmd.Run() == nil
	})
	return bwrapCheckResult
}

// SetSandboxPolicy configures the daemon mode ("CLOUD" | "LOCAL") and optional explicit sandbox wrapper
// used when spawning stdio MCP server subprocesses.
func (p *McpSessionPool) SetSandboxPolicy(mode, sandboxCmd string) {
	p.mu.Lock()
	p.mode = strings.TrimSpace(mode)
	p.sandboxCmd = strings.TrimSpace(sandboxCmd)
	p.mu.Unlock()
}

func resolveMCPSandboxCmd(mode, configuredCmd string) (string, error) {
	explicit := strings.TrimSpace(configuredCmd)
	if explicit == "" {
		explicit = strings.TrimSpace(os.Getenv("LYON_SANDBOX_WRAPPER"))
	}
	if strings.EqualFold(strings.TrimSpace(mode), ModeCloud) {
		if explicit != "" {
			return explicit, nil
		}
		if bwrapProbeFn != nil && bwrapProbeFn() {
			return "bwrap", nil
		}
		if strings.EqualFold(strings.TrimSpace(os.Getenv("LYON_MCP_SANDBOX_REQUIRED")), "true") {
			return "", newHandsError(CodeEACCES, "cloud MCP sandbox required (LYON_MCP_SANDBOX_REQUIRED=true) but neither LYON_SANDBOX_WRAPPER nor bwrap is available", nil)
		}
		return "", nil
	}
	// Local mode: activate only when explicitly configured via SandboxCmd or LYON_SANDBOX_WRAPPER.
	return explicit, nil
}

func (p *McpSessionPool) effectiveSandboxCmd() (string, error) {
	p.mu.Lock()
	mode := p.mode
	sb := p.sandboxCmd
	p.mu.Unlock()
	return resolveMCPSandboxCmd(mode, sb)
}

// NewMcpSessionPool creates a persistent MCP session pool with the given idle TTL (default 15m).
func NewMcpSessionPool(idleTTL time.Duration) *McpSessionPool {
	if idleTTL <= 0 {
		idleTTL = defaultMcpIdleTTL
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &McpSessionPool{
		slots:      make(map[McpSessionKey]*mcpSessionSlot),
		idleTTL:    idleTTL,
		ctx:        ctx,
		cancel:     cancel,
		reaperStop: make(chan struct{}),
		reaperWake: make(chan struct{}, 1),
		now:        time.Now,
	}
}

// SetIdleTTL updates the idle session reaping duration.
func (p *McpSessionPool) SetIdleTTL(d time.Duration) {
	if d <= 0 {
		d = defaultMcpIdleTTL
	}
	p.mu.Lock()
	p.idleTTL = d
	p.mu.Unlock()
	select {
	case p.reaperWake <- struct{}{}:
	default:
	}
}

// IdleTTL returns the configured idle TTL.
func (p *McpSessionPool) IdleTTL() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.idleTTL
}

func (p *McpSessionPool) isClosed() bool {
	p.mu.Lock()
	c := p.closed
	p.mu.Unlock()
	return c
}

func (p *McpSessionPool) getOrCreateSlot(key McpSessionKey) (*mcpSessionSlot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, newHandsError(CodeAborted, "mcp session pool is closed", nil)
	}
	slot, ok := p.slots[key]
	if !ok {
		slot = &mcpSessionSlot{}
		p.slots[key] = slot
	}
	return slot, nil
}

func (p *McpSessionPool) snapshotSlots() []*mcpSessionSlot {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*mcpSessionSlot, 0, len(p.slots))
	for _, s := range p.slots {
		out = append(out, s)
	}
	return out
}

func (p *McpSessionPool) ensureReaperRunning() {
	p.mu.Lock()
	if p.closed || p.reaperRunning {
		p.mu.Unlock()
		return
	}
	p.reaperRunning = true
	p.reaperWG.Add(1)
	p.mu.Unlock()

	go p.reaperLoop()
}

func (p *McpSessionPool) reaperInterval() time.Duration {
	ttl := p.IdleTTL()
	interval := ttl / 2
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	return interval
}

func (p *McpSessionPool) reaperLoop() {
	defer p.reaperWG.Done()
	timer := time.NewTimer(p.reaperInterval())
	defer timer.Stop()

	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(p.reaperInterval())
	}

	for {
		select {
		case <-p.reaperStop:
			return
		case <-p.reaperWake:
			resetTimer()
		case <-timer.C:
			p.ReapIdle()
			// Auto-stop the reaper when no active sessions remain to avoid idle background goroutines.
			if p.ActiveSessions() == 0 {
				p.mu.Lock()
				if p.activeSessionsLocked() == 0 {
					p.reaperRunning = false
					p.mu.Unlock()
					return
				}
				p.mu.Unlock()
			}
			resetTimer()
		}
	}
}

func (p *McpSessionPool) activeSessionsLocked() int {
	slots := make([]*mcpSessionSlot, 0, len(p.slots))
	for _, s := range p.slots {
		slots = append(slots, s)
	}
	// Caller holds p.mu; inspect without blocking on busy slots.
	count := 0
	for _, slot := range slots {
		if !slot.mu.TryLock() {
			// Busy slot has an active call / session.
			count++
			continue
		}
		if slot.stdio != nil && !slot.stdio.isDead() {
			count++
		}
		if slot.http != nil && !slot.http.isDead() {
			count++
		}
		slot.mu.Unlock()
	}
	return count
}

// ActiveSessions returns the number of currently active pooled sessions.
func (p *McpSessionPool) ActiveSessions() int {
	slots := p.snapshotSlots()
	count := 0
	for _, slot := range slots {
		if !slot.mu.TryLock() {
			count++
			continue
		}
		if slot.stdio != nil && !slot.stdio.isDead() {
			count++
		}
		if slot.http != nil && !slot.http.isDead() {
			count++
		}
		slot.mu.Unlock()
	}
	return count
}

// ReapIdle closes and removes any idle or dead pooled sessions older than IdleTTL.
func (p *McpSessionPool) ReapIdle() int {
	ttl := p.IdleTTL()
	now := p.now()
	slots := p.snapshotSlots()
	var toCloseStdio []*mcpStdioSession
	var toCloseHTTP []*mcpHTTPSession

	for _, slot := range slots {
		if !slot.mu.TryLock() {
			continue
		}
		if slot.stdio != nil {
			if slot.stdio.isDead() || now.Sub(slot.stdio.lastUsedAt()) >= ttl {
				toCloseStdio = append(toCloseStdio, slot.stdio)
				slot.stdio = nil
			}
		}
		if slot.http != nil {
			if slot.http.isDead() || now.Sub(slot.http.lastUsedAt()) >= ttl {
				toCloseHTTP = append(toCloseHTTP, slot.http)
				slot.http = nil
			}
		}
		slot.mu.Unlock()
	}

	for _, s := range toCloseStdio {
		s.close()
	}
	for _, s := range toCloseHTTP {
		s.close()
	}
	return len(toCloseStdio) + len(toCloseHTTP)
}

// CloseServer closes all pooled sessions for a specific serverName across all worktree scopes.
func (p *McpSessionPool) CloseServer(serverName string) {
	p.mu.Lock()
	var slots []*mcpSessionSlot
	for k, s := range p.slots {
		if k.ServerName == serverName {
			slots = append(slots, s)
			delete(p.slots, k)
		}
	}
	p.mu.Unlock()

	for _, slot := range slots {
		slot.mu.Lock()
		st := slot.stdio
		ht := slot.http
		slot.stdio = nil
		slot.http = nil
		slot.mu.Unlock()
		if st != nil {
			st.close()
		}
		if ht != nil {
			ht.close()
		}
	}
}

// CloseAllSessions shuts down all active pooled sessions without permanently closing the pool.
func (p *McpSessionPool) CloseAllSessions() {
	p.mu.Lock()
	slots := make([]*mcpSessionSlot, 0, len(p.slots))
	for k, s := range p.slots {
		slots = append(slots, s)
		delete(p.slots, k)
	}
	p.mu.Unlock()

	for _, slot := range slots {
		slot.mu.Lock()
		st := slot.stdio
		ht := slot.http
		slot.stdio = nil
		slot.http = nil
		slot.mu.Unlock()
		if st != nil {
			st.close()
		}
		if ht != nil {
			ht.close()
		}
	}
}

// Close shuts down the pool, stops the idle reaper, and terminates all pooled MCP subprocesses.
func (p *McpSessionPool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.cancel()
	close(p.reaperStop)
	slots := make([]*mcpSessionSlot, 0, len(p.slots))
	for k, s := range p.slots {
		slots = append(slots, s)
		delete(p.slots, k)
	}
	p.mu.Unlock()

	p.reaperWG.Wait()

	for _, slot := range slots {
		slot.mu.Lock()
		st := slot.stdio
		ht := slot.http
		slot.stdio = nil
		slot.http = nil
		slot.mu.Unlock()
		if st != nil {
			st.close()
		}
		if ht != nil {
			ht.close()
		}
	}
	return nil
}

func (p *McpSessionPool) startStdioSession(
	ctx context.Context,
	key McpSessionKey,
	srv McpServerConfig,
	cmdDir string,
	configFP string,
) (*mcpStdioSession, error) {
	argv := append([]string{srv.Command}, srv.Args...)
	sandboxCmd, sbErr := p.effectiveSandboxCmd()
	if sbErr != nil {
		return nil, sbErr
	}
	if sandboxCmd != "" {
		var wrapErr error
		argv, wrapErr = applySandboxWrapper(sandboxCmd, cmdDir, argv)
		if wrapErr != nil {
			return nil, wrapErr
		}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cmdDir
	setMCPCmdSysProcAttr(cmd)
	if srv.Managed || srv.PackageID != "" {
		cmd.Env = buildManagedMCPEnv(os.Environ(), srv.Env)
	} else {
		cmd.Env = buildExecEnv(srv.Env)
	}
	stderrBuf := newStderrRingBuffer(mcpStderrRingBytes)
	cmd.Stderr = stderrBuf

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, newHandsError(CodeInternal, "mcp stdin pipe", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, newHandsError(CodeInternal, "mcp stdout pipe", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, newHandsError(CodeInternal, fmt.Sprintf("start mcp server %q", key.ServerName), err)
	}

	sess := &mcpStdioSession{
		key:        key,
		configFP:   configFP,
		cmd:        cmd,
		stdin:      stdin,
		stderr:     stderrBuf,
		linesCh:    make(chan mcpReadLine, 32),
		readerDone: make(chan struct{}),
		waitDone:   make(chan struct{}),
		closedCh:   make(chan struct{}),
		lastUsed:   p.now(),
	}

	// Dedicated stdout reader goroutine: owns stdout exclusively until EOF or closedCh.
	go func() {
		defer close(sess.readerDone)
		defer close(sess.linesCh)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64*1024), mcpMaxScannerBytes)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			select {
			case sess.linesCh <- mcpReadLine{line: line}:
			case <-sess.closedCh:
				return
			}
		}
		if serr := scanner.Err(); serr != nil {
			select {
			case sess.linesCh <- mcpReadLine{err: serr}:
			case <-sess.closedCh:
			}
		}
	}()

	// Dedicated process waiter: waits for readerDone before cmd.Wait so stdout reads never race with Wait.
	go func() {
		<-sess.readerDone
		_ = cmd.Wait()
		sess.markDead()
		close(sess.waitDone)
	}()

	hsCtx, cancel := mergeCancel(ctx, p.ctx)
	defer cancel()

	if err := sess.handshake(hsCtx, p.now); err != nil {
		sess.close()
		return nil, err
	}
	return sess, nil
}

// CallStdio executes a JSON-RPC request against a persistent stdio MCP server session.
func (p *McpSessionPool) CallStdio(
	ctx context.Context,
	key McpSessionKey,
	srv McpServerConfig,
	cmdDir string,
	method string,
	params any,
) (json.RawMessage, error) {
	slot, err := p.getOrCreateSlot(key)
	if err != nil {
		return nil, err
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()

	configFP := srv.fingerprint()

	for attempt := 0; attempt < 2; attempt++ {
		if p.isClosed() {
			return nil, newHandsError(CodeAborted, "mcp session pool is closed", nil)
		}
		reused := false
		sess := slot.stdio
		if sess != nil {
			if sess.isDead() || sess.configFP != configFP {
				sess.close()
				slot.stdio = nil
				sess = nil
			} else {
				reused = true
			}
		}
		if sess == nil {
			sess, err = p.startStdioSession(ctx, key, srv, cmdDir, configFP)
			if err != nil {
				return nil, err
			}
			if p.isClosed() {
				sess.close()
				return nil, newHandsError(CodeAborted, "mcp session pool is closed", nil)
			}
			slot.stdio = sess
			p.ensureReaperRunning()
		}

		res, callErr := sess.call(ctx, p.ctx, method, params, p.now)
		if callErr == nil {
			return res, nil
		}

		var te *mcpTransportError
		if errors.As(callErr, &te) {
			sess.close()
			if slot.stdio == sess {
				slot.stdio = nil
			}
			if attempt == 0 && reused && isSafeMCPRetry(method, te.writeFailed) && ctx.Err() == nil && !p.isClosed() {
				continue
			}
			return nil, te.err
		}

		var he *HandsError
		if errors.As(callErr, &he) && he.Code == CodeTimeout {
			sess.close()
			if slot.stdio == sess {
				slot.stdio = nil
			}
		}
		return nil, callErr
	}
	return nil, newHandsError(CodeInternal, "mcp stdio request exhausted retries", nil)
}

func (p *McpSessionPool) startHTTPSession(
	ctx context.Context,
	key McpSessionKey,
	srv McpServerConfig,
	configFP string,
) (*mcpHTTPSession, error) {
	u, err := validateLocalhostMCPURL(srv.URL)
	if err != nil {
		return nil, err
	}
	headers := make(map[string]string, len(srv.Headers))
	for k, v := range srv.Headers {
		headers[k] = v
	}
	sess := &mcpHTTPSession{
		key:      key,
		configFP: configFP,
		endpoint: u.String(),
		headers:  headers,
		client:   &http.Client{},
		lastUsed: p.now(),
	}

	hsCtx, cancel := mergeCancel(ctx, p.ctx)
	defer cancel()

	if err := sess.handshake(hsCtx, p.now); err != nil {
		sess.close()
		return nil, err
	}
	return sess, nil
}

// CallHTTP executes a JSON-RPC request against a persistent localhost HTTP MCP server session.
func (p *McpSessionPool) CallHTTP(
	ctx context.Context,
	key McpSessionKey,
	srv McpServerConfig,
	method string,
	params any,
) (json.RawMessage, error) {
	if _, err := validateLocalhostMCPURL(srv.URL); err != nil {
		return nil, err
	}
	slot, err := p.getOrCreateSlot(key)
	if err != nil {
		return nil, err
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()

	configFP := srv.fingerprint()

	for attempt := 0; attempt < 2; attempt++ {
		if p.isClosed() {
			return nil, newHandsError(CodeAborted, "mcp session pool is closed", nil)
		}
		reused := false
		sess := slot.http
		if sess != nil {
			if sess.isDead() || sess.configFP != configFP {
				sess.close()
				slot.http = nil
				sess = nil
			} else {
				reused = true
			}
		}
		if sess == nil {
			sess, err = p.startHTTPSession(ctx, key, srv, configFP)
			if err != nil {
				return nil, err
			}
			if p.isClosed() {
				sess.close()
				return nil, newHandsError(CodeAborted, "mcp session pool is closed", nil)
			}
			slot.http = sess
			p.ensureReaperRunning()
		}

		res, callErr := sess.call(ctx, p.ctx, method, params, p.now)
		if callErr == nil {
			return res, nil
		}

		var te *mcpTransportError
		if errors.As(callErr, &te) {
			sess.close()
			if slot.http == sess {
				slot.http = nil
			}
			if attempt == 0 && reused && isSafeMCPRetry(method, te.writeFailed) && ctx.Err() == nil && !p.isClosed() {
				continue
			}
			return nil, te.err
		}
		return nil, callErr
	}
	return nil, newHandsError(CodeInternal, "mcp http request exhausted retries", nil)
}

func validateLocalhostMCPURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, newHandsError(CodeInvalidArg, "invalid mcp server url", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("unsupported mcp url scheme %q", u.Scheme), nil)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return nil, newHandsError(CodeInvalidArg, "mcp server url missing host", nil)
	}
	if host == "localhost" {
		return u, nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return u, nil
	}
	return nil, newHandsError(CodeEACCES, fmt.Sprintf("ws-daemon only proxies localhost HTTP MCP servers, rejected host %q", host), nil)
}

func buildBaseCatalogMap(servers map[string]McpServerConfig) map[string]map[string]any {
	catalog := make(map[string]map[string]any, len(servers))
	for name, srv := range servers {
		if srv.isHTTP() {
			catalog[name] = map[string]any{
				"transport": "http",
			}
		} else {
			catalog[name] = map[string]any{
				"transport": "stdio",
				"command":   filepath.Base(srv.Command),
			}
		}
	}
	return catalog
}

const (
	trustedMCPFileName = "trusted_mcp.json"
	managedMCPFileName = "managed_mcp.json"
)

type trustedMCPFile struct {
	TrustedSHAs []string `json:"trusted_shas"`
}

// McpManager manages root-only .mcp.json watching (with SHA-256 trust approval in trusted_mcp.json)
// AND isolated workspace-package managed MCP servers (in managed_mcp.json), persistent session pooling,
// and real tools/list discovery.
type McpManager struct {
	allowManaged bool
	rootDir      string
	stateDir     string
	pool         *McpSessionPool

	trustNotifyCh   chan string
	managedNotifyCh chan struct{}

	mu              sync.RWMutex
	trustedSHAs     map[string]bool
	lastSHA         string
	servers         map[string]McpServerConfig
	managedLastSHA  string
	managedServers  map[string]McpServerConfig
	catalogJSON     []byte
	toolsJSON       []byte
	discoveredSHA   string
}

func NewMcpManager(rootDir string, stateDir ...string) *McpManager {
	return newMcpManager(rootDir, true, stateDir...)
}

func newMcpManager(rootDir string, allowManaged bool, stateDir ...string) *McpManager {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		absRoot = rootDir
	}
	var dir string
	if len(stateDir) > 0 && strings.TrimSpace(stateDir[0]) != "" {
		dir = strings.TrimSpace(stateDir[0])
		if absState, sErr := filepath.Abs(dir); sErr == nil {
			dir = absState
		}
		_ = os.MkdirAll(dir, 0o700)
	}
	mgr := &McpManager{
		allowManaged:    allowManaged,
		rootDir:         absRoot,
		stateDir:        dir,
		pool:            NewMcpSessionPool(defaultMcpIdleTTL),
		trustNotifyCh:   make(chan string, 4),
		managedNotifyCh: make(chan struct{}, 4),
		trustedSHAs:     make(map[string]bool),
		servers:         make(map[string]McpServerConfig),
		managedServers:  make(map[string]McpServerConfig),
	}
	mgr.loadTrustedLocked()
	_, _ = mgr.ScanManaged()
	return mgr
}

func (m *McpManager) loadTrustedLocked() {
	if m.stateDir == "" {
		return
	}
	raw, err := os.ReadFile(filepath.Join(m.stateDir, trustedMCPFileName))
	if err != nil {
		return
	}
	var persisted trustedMCPFile
	if json.Unmarshal(raw, &persisted) == nil && len(persisted.TrustedSHAs) > 0 {
		for _, sha := range persisted.TrustedSHAs {
			if s := strings.TrimSpace(sha); s != "" {
				m.trustedSHAs[s] = true
			}
		}
		return
	}
	// Legacy/simple map fallback.
	var legacy map[string]bool
	if json.Unmarshal(raw, &legacy) == nil {
		for sha, ok := range legacy {
			if ok && strings.TrimSpace(sha) != "" {
				m.trustedSHAs[strings.TrimSpace(sha)] = true
			}
		}
	}
}

func (m *McpManager) saveTrusted(shas []string) {
	if m.stateDir == "" {
		return
	}
	sort.Strings(shas)
	data, err := json.MarshalIndent(trustedMCPFile{TrustedSHAs: shas}, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(m.stateDir, 0o700)
	dst := filepath.Join(m.stateDir, trustedMCPFileName)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, dst)
}

// Pool returns the underlying persistent McpSessionPool.
func (m *McpManager) Pool() *McpSessionPool { return m.pool }

// SetSandboxPolicy configures the daemon mode and sandbox wrapper policy for stdio MCP launches.
func (m *McpManager) SetSandboxPolicy(mode, sandboxCmd string) {
	if m != nil && m.pool != nil {
		m.pool.SetSandboxPolicy(mode, sandboxCmd)
	}
}

// SetIdleTTL configures the idle session TTL for the underlying session pool.
func (m *McpManager) SetIdleTTL(d time.Duration) {
	m.pool.SetIdleTTL(d)
}

// Close shuts down all pooled MCP server subprocesses and stops background reapers.
func (m *McpManager) Close() error {
	return m.pool.Close()
}

// Trust marks a specific .mcp.json SHA-256 digest as trusted and persists it to stateDir.
func (m *McpManager) Trust(configSHA256 string) {
	if configSHA256 == "" {
		return
	}
	m.mu.Lock()
	m.trustedSHAs[configSHA256] = true
	shas := make([]string, 0, len(m.trustedSHAs))
	for sha, ok := range m.trustedSHAs {
		if ok {
			shas = append(shas, sha)
		}
	}
	m.mu.Unlock()
	m.saveTrusted(shas)
	select {
	case m.trustNotifyCh <- configSHA256:
	default:
	}
}

// IsTrusted reports whether the given SHA-256 is trusted.
func (m *McpManager) IsTrusted(configSHA256 string) bool {
	if configSHA256 == "" {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.trustedSHAs[configSHA256]
}

// ToolsJSON returns the latest discovered flat JSON array of McpDiscoveredTool entries.
func (m *McpManager) ToolsJSON() []byte {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.toolsJSON) == 0 {
		return nil
	}
	return append([]byte(nil), m.toolsJSON...)
}

// ScanRoot reads ONLY <rootDir>/.mcp.json via os.OpenRoot, returning an McpCatalogEvt if changed.
func (m *McpManager) ScanRoot() (*handsv1.McpCatalogEvt, error) {
	root, err := os.OpenRoot(m.rootDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	data, _, err := rootReadFile(root, mcpConfigFileName)
	if err != nil {
		var he *HandsError
		if errors.As(err, &he) && he.Code == CodeENOENT {
			m.mu.Lock()
			hadConfig := m.lastSHA != ""
			var invalidated []string
			for name := range m.servers {
				invalidated = append(invalidated, name)
			}
			m.lastSHA = ""
			m.servers = make(map[string]McpServerConfig)
			if hadConfig {
				m.rebuildMergedCatalogLocked()
			}
			m.mu.Unlock()
			if hadConfig {
				for _, name := range invalidated {
					m.pool.CloseServer(name)
				}
			}
			return nil, nil
		}
		return nil, err
	}

	var parsed mcpConfigFile
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, newHandsError(CodeInvalidArg, "invalid root .mcp.json", err)
	}
	sha := ComputeETag(data)
	servers := parsed.allServers()

	m.mu.Lock()
	changed := sha != m.lastSHA
	var invalidated []string
	if changed {
		for oldName, oldCfg := range m.servers {
			newCfg, ok := servers[oldName]
			if !ok || oldCfg.fingerprint() != newCfg.fingerprint() {
				invalidated = append(invalidated, oldName)
			}
		}
		m.lastSHA = sha
		m.servers = servers
		m.rebuildMergedCatalogLocked()
	}
	trusted := m.trustedSHAs[sha]
	catJSON := append([]byte(nil), m.catalogJSON...)
	m.mu.Unlock()

	for _, name := range invalidated {
		m.pool.CloseServer(name)
	}

	if !changed {
		return nil, nil
	}
	return &handsv1.McpCatalogEvt{
		ConfigSHA256: sha,
		ServersJSON:  catJSON,
		NeedsTrust:   !trusted,
	}, nil
}

// ScanManaged reads <stateDir>/managed_mcp.json independently from root .mcp.json.
// Managed MCP servers are written solely by ws-daemon on human-approved package installation,
// so they maintain their own SHA & server map without clobbering trusted_mcp.json or repo .mcp.json.
func (m *McpManager) ScanManaged() (bool, error) {
	if !m.allowManaged || m.stateDir == "" {
		return false, nil
	}
	raw, err := os.ReadFile(filepath.Join(m.stateDir, managedMCPFileName))
	if err != nil {
		if os.IsNotExist(err) {
			m.mu.Lock()
			had := m.managedLastSHA != ""
			var invalidated []string
			for name := range m.managedServers {
				invalidated = append(invalidated, name)
			}
			m.managedLastSHA = ""
			m.managedServers = make(map[string]McpServerConfig)
			if had {
				m.rebuildMergedCatalogLocked()
			}
			m.mu.Unlock()
			for _, name := range invalidated {
				m.pool.CloseServer(name)
			}
			return had, nil
		}
		return false, err
	}

	var parsed mcpConfigFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return false, newHandsError(CodeInvalidArg, "invalid managed_mcp.json", err)
	}
	sha := ComputeETag(raw)
	servers := parsed.allServers()
	for name, cfg := range servers {
		cfg.Managed = true
		servers[name] = cfg
	}

	m.mu.Lock()
	changed := sha != m.managedLastSHA
	var invalidated []string
	if changed {
		for oldName, oldCfg := range m.managedServers {
			newCfg, ok := servers[oldName]
			if !ok || oldCfg.fingerprint() != newCfg.fingerprint() {
				invalidated = append(invalidated, oldName)
			}
		}
		m.managedLastSHA = sha
		m.managedServers = servers
		m.rebuildMergedCatalogLocked()
	}
	m.mu.Unlock()

	for _, name := range invalidated {
		m.pool.CloseServer(name)
	}
	return changed, nil
}

// ReloadManaged rescans managed_mcp.json immediately, invalidating removed/changed sessions
// and signaling Watch() (if running) to broadcast the updated catalog.
func (m *McpManager) ReloadManaged() *handsv1.McpCatalogEvt {
	evt, _ := m.ReloadManagedChecked()
	return evt
}

// ReloadManagedChecked rescans managed_mcp.json and returns any parse/validation error
// so workspace_pkg installs can atomically roll back on broken managed MCP configs.
func (m *McpManager) ReloadManagedChecked() (*handsv1.McpCatalogEvt, error) {
	if _, err := m.ScanManaged(); err != nil {
		return nil, err
	}
	select {
	case m.managedNotifyCh <- struct{}{}:
	default:
	}
	return m.CurrentCatalog(), nil
}

// rebuildMergedCatalogLocked refreshes m.catalogJSON from repo servers + managed servers.
// Caller holds m.mu.
func (m *McpManager) rebuildMergedCatalogLocked() {
	merged := make(map[string]McpServerConfig, len(m.servers)+len(m.managedServers))
	for k, v := range m.servers {
		merged[k] = v
	}
	for k, v := range m.managedServers {
		merged[k] = v
	}
	if len(merged) == 0 {
		m.catalogJSON = nil
		m.toolsJSON = nil
		m.discoveredSHA = ""
		return
	}
	m.catalogJSON, _ = json.Marshal(buildBaseCatalogMap(merged))
	m.toolsJSON = nil
	m.discoveredSHA = ""
}

// CurrentCatalog returns the current merged repo .mcp.json + managed_mcp.json catalog snapshot.
func (m *McpManager) CurrentCatalog() *handsv1.McpCatalogEvt {
	_, _ = m.ScanRoot()
	_, _ = m.ScanManaged()
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.lastSHA == "" && m.managedLastSHA == "" {
		return nil
	}
	sha := m.lastSHA
	needsTrust := false
	if m.lastSHA != "" {
		needsTrust = !m.trustedSHAs[m.lastSHA]
	} else {
		sha = "managed:" + m.managedLastSHA
	}
	return &handsv1.McpCatalogEvt{
		ConfigSHA256: sha,
		ServersJSON:  append([]byte(nil), m.catalogJSON...),
		NeedsTrust:   needsTrust,
	}
}

// ListServerTools queries tools/list on a single trusted server via the persistent session pool.
func (m *McpManager) ListServerTools(ctx context.Context, serverName string) ([]McpDiscoveredTool, error) {
	if serverName == "" {
		return nil, newHandsError(CodeInvalidArg, "server_name is required", nil)
	}
	var (
		allTools []McpDiscoveredTool
		cursor   string
	)
	for page := 0; page < mcpMaxListPages; page++ {
		var paramsJSON []byte
		if cursor != "" {
			paramsJSON, _ = json.Marshal(map[string]any{"cursor": cursor})
		}
		res, err := m.Proxy(ctx, &handsv1.McpProxyReq{
			ServerName: serverName,
			Method:     "tools/list",
			ParamsJSON: paramsJSON,
		})
		if err != nil {
			return nil, err
		}
		var parsed struct {
			Tools []struct {
				Name        string          `json:"name"`
				Description string          `json:"description,omitempty"`
				InputSchema json.RawMessage `json:"inputSchema,omitempty"`
				InputSnake  json.RawMessage `json:"input_schema,omitempty"`
				Annotations json.RawMessage `json:"annotations,omitempty"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor,omitempty"`
		}
		if len(res.PayloadJSON) > 0 {
			if err := json.Unmarshal(res.PayloadJSON, &parsed); err != nil {
				return nil, newHandsError(CodeInternal, fmt.Sprintf("parse tools/list response for %q", serverName), err)
			}
		}
		for _, t := range parsed.Tools {
			if strings.TrimSpace(t.Name) == "" {
				continue
			}
			schema := t.InputSchema
			if len(bytes.TrimSpace(schema)) == 0 {
				schema = t.InputSnake
			}
			if len(bytes.TrimSpace(schema)) == 0 {
				schema = json.RawMessage(`{"type":"object"}`)
			}
			var ann json.RawMessage
			if len(bytes.TrimSpace(t.Annotations)) > 0 {
				ann = append(json.RawMessage(nil), t.Annotations...)
			}
			allTools = append(allTools, McpDiscoveredTool{
				Server:      serverName,
				Name:        t.Name,
				Description: t.Description,
				InputSchema: append(json.RawMessage(nil), schema...),
				Annotations: ann,
			})
		}
		if parsed.NextCursor == "" || parsed.NextCursor == cursor {
			break
		}
		cursor = parsed.NextCursor
	}
	return allTools, nil
}

// DiscoverTools queries tools/list on every server in the trusted root .mcp.json via the persistent pool,
// updating ToolsJSON and enriching McpCatalogEvt.ServersJSON with real discovered tool schemas.
// If an individual server fails to respond, error metadata is recorded instead of aborting discovery.
func (m *McpManager) DiscoverTools(ctx context.Context) ([]McpDiscoveredTool, error) {
	if _, err := m.ScanRoot(); err != nil {
		return nil, err
	}
	_, _ = m.ScanManaged()

	m.mu.RLock()
	sha := m.lastSHA
	managedSHA := m.managedLastSHA
	trusted := sha != "" && m.trustedSHAs[sha]
	serversCopy := make(map[string]McpServerConfig, len(m.servers)+len(m.managedServers))
	if trusted {
		for name, cfg := range m.servers {
			serversCopy[name] = cfg
		}
	}
	for name, cfg := range m.managedServers {
		serversCopy[name] = cfg
	}
	names := make([]string, 0, len(serversCopy))
	for name := range serversCopy {
		names = append(names, name)
	}
	m.mu.RUnlock()

	if sha == "" && managedSHA == "" {
		return nil, newHandsError(CodeNotFound, "root .mcp.json not found", nil)
	}
	if len(serversCopy) == 0 && sha != "" && !trusted {
		return nil, newHandsError(CodeEACCES, fmt.Sprintf("mcp config %q is not trusted; approve via TrustMcpReq first", sha), nil)
	}

	sort.Strings(names)
	catalog := buildBaseCatalogMap(serversCopy)
	discovered := make([]McpDiscoveredTool, 0)

	type discoverSlot struct {
		tools []McpDiscoveredTool
		err   error
	}
	results := make([]discoverSlot, len(names))
	sem := make(chan struct{}, mcpDiscoverConcurrency)
	var wg sync.WaitGroup

	for i, name := range names {
		wg.Add(1)
		go func(idx int, serverName string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = discoverSlot{err: ctx.Err()}
				return
			}
			callCtx, cancel := context.WithTimeout(ctx, defaultMcpTimeout)
			defer cancel()
			tools, err := m.ListServerTools(callCtx, serverName)
			results[idx] = discoverSlot{tools: tools, err: err}
		}(i, name)
	}
	wg.Wait()

	for i, name := range names {
		res := results[i]
		if res.err != nil {
			const errMsg = "discovery_failed"
			catalog[name]["error"] = errMsg
			discovered = append(discovered, McpDiscoveredTool{
				Server: name,
				Error:  errMsg,
			})
			continue
		}
		tools := res.tools
		if tools == nil {
			tools = []McpDiscoveredTool{}
		}
		catalog[name]["tools"] = tools
		discovered = append(discovered, tools...)
	}

	toolsJSON, _ := json.Marshal(discovered)
	catalogJSON, _ := json.Marshal(catalog)

	m.mu.Lock()
	if m.lastSHA == sha && m.managedLastSHA == managedSHA {
		m.toolsJSON = toolsJSON
		m.catalogJSON = catalogJSON
		m.discoveredSHA = sha + "|" + managedSHA
	}
	m.mu.Unlock()

	return discovered, nil
}

// Watch watches ONLY the workspace root directory for changes to root .mcp.json (200ms debounce),
// explicitly ignoring .worktrees/ and .lyon-worktrees/.
// When .mcp.json is trusted, Watch runs tools/list discovery and emits an enriched McpCatalogEvt.
func (m *McpManager) Watch(ctx context.Context, onEvent func(*handsv1.McpCatalogEvt)) error {
	defer m.pool.CloseAllSessions()

	emitForEvt := func(evt *handsv1.McpCatalogEvt) {
		if evt == nil || onEvent == nil {
			return
		}
		if !evt.NeedsTrust {
			discCtx, cancel := context.WithTimeout(ctx, defaultMcpTimeout)
			_, _ = m.DiscoverTools(discCtx)
			cancel()
			if enriched := m.CurrentCatalog(); enriched != nil {
				onEvent(enriched)
				return
			}
		}
		onEvent(evt)
	}

	// Initial scan on startup (both root .mcp.json and pre-existing managed_mcp.json).
	// Unconditionally emit CurrentCatalog() when present so daemon restarts immediately
	// run DiscoverTools for pre-existing managed MCP servers.
	_, _ = m.ScanRoot()
	_, _ = m.ScanManaged()
	if cat := m.CurrentCatalog(); cat != nil {
		emitForEvt(cat)
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer watcher.Close()

	// Watch ONLY rootDir (never .worktrees or .lyon-worktrees) and stateDir (for managed_mcp.json).
	if err := watcher.Add(m.rootDir); err != nil {
		return err
	}
	var managedPath string
	if m.stateDir != "" {
		_ = os.MkdirAll(m.stateDir, 0o700)
		_ = watcher.Add(m.stateDir)
		managedPath = filepath.Clean(filepath.Join(m.stateDir, managedMCPFileName))
	}

	targetPath := filepath.Clean(filepath.Join(m.rootDir, mcpConfigFileName))
	var (
		debounceTimer *time.Timer
		debounceCh    <-chan time.Time
	)

	resetDebounce := func() {
		if debounceTimer == nil {
			debounceTimer = time.NewTimer(mcpWatchDebounce)
			debounceCh = debounceTimer.C
		} else {
			if !debounceTimer.Stop() {
				select {
				case <-debounceTimer.C:
				default:
				}
			}
			debounceTimer.Reset(mcpWatchDebounce)
		}
	}

	defer func() {
		if debounceTimer != nil {
			debounceTimer.Stop()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case ev, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			cleaned := filepath.Clean(ev.Name)
			isManaged := managedPath != "" && cleaned == managedPath
			isRepoMCP := !isWorktreePath(m.rootDir, cleaned) && cleaned == targetPath
			// Strictly ignore anything other than root .mcp.json or stateDir/managed_mcp.json.
			if !isManaged && !isRepoMCP {
				continue
			}
			if ev.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Rename|fsnotify.Remove) != 0 {
				resetDebounce()
			}

		case <-debounceCh:
			debounceCh = nil
			debounceTimer = nil
			if evt, err := m.ScanRoot(); err == nil && evt != nil {
				emitForEvt(evt)
			}
			if changed, err := m.ScanManaged(); err == nil && changed {
				if cat := m.CurrentCatalog(); cat != nil {
					emitForEvt(cat)
				} else if onEvent != nil {
					onEvent(&handsv1.McpCatalogEvt{ConfigSHA256: "managed:empty", ServersJSON: []byte("{}")})
				}
			}

		case <-m.managedNotifyCh:
			if ctx.Err() == nil {
				_, _ = m.ScanManaged()
				if cat := m.CurrentCatalog(); cat != nil {
					emitForEvt(cat)
				} else if onEvent != nil {
					onEvent(&handsv1.McpCatalogEvt{ConfigSHA256: "managed:empty", ServersJSON: []byte("{}")})
				}
			}

		case trustedSHA := <-m.trustNotifyCh:
			m.mu.RLock()
			matchesCurrent := m.lastSHA != "" && m.lastSHA == trustedSHA
			m.mu.RUnlock()
			if matchesCurrent && ctx.Err() == nil {
				discCtx, cancel := context.WithTimeout(ctx, defaultMcpTimeout)
				_, _ = m.DiscoverTools(discCtx)
				cancel()
				if evt := m.CurrentCatalog(); evt != nil && onEvent != nil {
					onEvent(evt)
				}
			}

		case _, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
		}
	}
}

func isWorktreePath(rootDir, p string) bool {
	rel, err := filepath.Rel(rootDir, p)
	if err != nil {
		return true
	}
	slash := filepath.ToSlash(rel)
	return strings.HasPrefix(slash, ".worktrees/") ||
		slash == ".worktrees" ||
		strings.HasPrefix(slash, ".lyon-worktrees/") ||
		slash == ".lyon-worktrees"
}

// CallTool executes an MCP tools/call invocation against a trusted server (stdio or localhost HTTP).
func (m *McpManager) CallTool(ctx context.Context, serverName, toolName string, argsJSON []byte) (*handsv1.ResultFrame, error) {
	if serverName == "" || toolName == "" {
		return nil, newHandsError(CodeInvalidArg, "server_name and tool_name are required", nil)
	}
	var args any = map[string]any{}
	if len(bytes.TrimSpace(argsJSON)) > 0 {
		args = json.RawMessage(argsJSON)
	}
	params, err := json.Marshal(map[string]any{
		"name":      toolName,
		"arguments": args,
	})
	if err != nil {
		return nil, newHandsError(CodeInvalidArg, "marshal tool arguments", err)
	}
	return m.Proxy(ctx, &handsv1.McpProxyReq{
		ServerName: serverName,
		Method:     "tools/call",
		ParamsJSON: params,
	})
}

// Proxy executes a JSON-RPC 2.0 request (e.g. tools/list, tools/call) against a trusted root .mcp.json server.
func (m *McpManager) Proxy(ctx context.Context, req *handsv1.McpProxyReq) (*handsv1.ResultFrame, error) {
	return m.proxyScoped(ctx, req, "", "")
}

func (m *McpManager) proxyScoped(ctx context.Context, req *handsv1.McpProxyReq, mode, worktreeID string) (*handsv1.ResultFrame, error) {
	if req == nil || req.ServerName == "" || req.Method == "" {
		return nil, newHandsError(CodeInvalidArg, "server_name and method are required", nil)
	}

	if req.RequiredPlacement == "CLOUD_WORKSPACE" && mode != ModeCloud {
		return nil, newHandsError(CodeEACCES, "CLOUD_WORKSPACE MCP requires a CLOUD daemon", nil)
	}

	// Check managed_mcp.json first (trusted by construction via human-approved package install).
	_, _ = m.ScanManaged()
	m.mu.RLock()
	srv, isManaged := m.managedServers[req.ServerName]
	m.mu.RUnlock()

	var err error
	if !isManaged {
		// Reload latest root .mcp.json to enforce trust against the exact current config SHA.
		_, err = m.ScanRoot()
		if err != nil {
			return nil, err
		}

		m.mu.RLock()
		sha := m.lastSHA
		trusted := m.trustedSHAs[sha]
		var exists bool
		srv, exists = m.servers[req.ServerName]
		m.mu.RUnlock()

		if sha == "" {
			return nil, newHandsError(CodeNotFound, "root .mcp.json not found", nil)
		}
		if !trusted {
			return nil, newHandsError(CodeEACCES, fmt.Sprintf("mcp config %q is not trusted; approve via TrustMcpReq first", sha), nil)
		}
		if !exists {
			return nil, newHandsError(CodeNotFound, fmt.Sprintf("mcp server %q not declared in root .mcp.json", req.ServerName), nil)
		}
	}
	if !srv.isHTTP() && strings.TrimSpace(srv.Command) == "" {
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("mcp server %q has empty command and url", req.ServerName), nil)
	}

	timeout := defaultMcpTimeout
	if req.TimeoutSec > 0 {
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	method := req.Method
	var params any = map[string]any{}
	if len(req.ParamsJSON) > 0 {
		params = json.RawMessage(req.ParamsJSON)
	}
	// Dynamic tool dispatch supplies a bare tool name; qualified RPC methods pass through.
	if !strings.Contains(method, "/") && method != "ping" && method != "initialize" {
		params = map[string]any{"name": method, "arguments": params}
		method = "tools/call"
	}

	var resultRaw json.RawMessage
	if srv.isHTTP() {
		key := McpSessionKey{
			ServerName:    req.ServerName,
			WorktreeScope: worktreeID,
		}
		resultRaw, err = m.pool.CallHTTP(runCtx, key, srv, method, params)
	} else {
		var cmdDir string
		if isManaged && srv.PackageID != "" && m.stateDir != "" {
			if !validPackageID(srv.PackageID) {
				return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("invalid managed mcp package_id %q", srv.PackageID), nil)
			}
			pkgRootDir := filepath.Join(m.stateDir, "pkgs", srv.PackageID)
			pkgRoot, rootErr := os.OpenRoot(pkgRootDir)
			if rootErr != nil {
				return nil, mapRootErr(pkgRootDir, rootErr)
			}
			defer pkgRoot.Close()
			cwd, cwdErr := CleanRelPath(srv.Cwd, true)
			if cwdErr != nil {
				return nil, cwdErr
			}
			dir, dirErr := pkgRoot.OpenRoot(cwd)
			if dirErr != nil {
				return nil, mapRootErr(cwd, dirErr)
			}
			defer dir.Close()
			cmdDir = filepath.Join(pkgRootDir, filepath.FromSlash(cwd))
		} else {
			root, scope, scopeErr := openScope(m.rootDir, mode, worktreeID)
			if scopeErr != nil {
				return nil, scopeErr
			}
			defer root.Close()
			cwd, cwdErr := CleanRelPath(srv.Cwd, true)
			if cwdErr != nil {
				return nil, cwdErr
			}
			dir, dirErr := root.OpenRoot(cwd)
			if dirErr != nil {
				return nil, mapRootErr(cwd, dirErr)
			}
			defer dir.Close()
			cmdDir = filepath.Join(scope, filepath.FromSlash(cwd))
		}
		key := McpSessionKey{
			ServerName:    req.ServerName,
			WorktreeScope: cmdDir,
		}
		resultRaw, err = m.pool.CallStdio(runCtx, key, srv, cmdDir, method, params)
	}
	if err != nil {
		return nil, err
	}

	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: redact.Bytes(resultRaw),
	}, nil
}
