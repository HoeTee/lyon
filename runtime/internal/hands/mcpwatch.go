package hands

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

const (
	mcpConfigFileName = ".mcp.json"
	mcpWatchDebounce  = 200 * time.Millisecond
	defaultMcpTimeout = 30 * time.Second
)

// McpServerConfig describes one stdio MCP server declared in root .mcp.json.
type McpServerConfig struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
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

// McpManager manages root-only .mcp.json watching, trust approval by SHA-256, and stdio JSON-RPC proxying.
type McpManager struct {
	rootDir string

	mu          sync.RWMutex
	trustedSHAs map[string]bool
	lastSHA     string
	servers     map[string]McpServerConfig
	catalogJSON []byte
}

func NewMcpManager(rootDir string) *McpManager {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		absRoot = rootDir
	}
	return &McpManager{
		rootDir:     absRoot,
		trustedSHAs: make(map[string]bool),
		servers:     make(map[string]McpServerConfig),
	}
}

// Trust marks a specific .mcp.json SHA-256 digest as trusted.
func (m *McpManager) Trust(configSHA256 string) {
	if configSHA256 == "" {
		return
	}
	m.mu.Lock()
	m.trustedSHAs[configSHA256] = true
	m.mu.Unlock()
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
			m.lastSHA = ""
			m.servers = make(map[string]McpServerConfig)
			m.catalogJSON = nil
			m.mu.Unlock()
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
	catalog := make(map[string]map[string]string, len(servers))
	for name, srv := range servers {
		catalog[name] = map[string]string{"transport": "stdio", "command": filepath.Base(srv.Command)}
	}
	serversJSON, _ := json.Marshal(catalog)

	m.mu.Lock()
	changed := sha != m.lastSHA
	m.lastSHA = sha
	m.servers = servers
	m.catalogJSON = serversJSON
	trusted := m.trustedSHAs[sha]
	m.mu.Unlock()

	if !changed {
		return nil, nil
	}
	return &handsv1.McpCatalogEvt{
		ConfigSHA256: sha,
		ServersJSON:  serversJSON,
		NeedsTrust:   !trusted,
	}, nil
}

// CurrentCatalog returns the current root .mcp.json catalog snapshot (scanning if needed).
func (m *McpManager) CurrentCatalog() *handsv1.McpCatalogEvt {
	_, _ = m.ScanRoot()
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.lastSHA == "" {
		return nil
	}
	return &handsv1.McpCatalogEvt{
		ConfigSHA256: m.lastSHA,
		ServersJSON:  append([]byte(nil), m.catalogJSON...),
		NeedsTrust:   !m.trustedSHAs[m.lastSHA],
	}
}

// Watch watches ONLY the workspace root directory for changes to root .mcp.json (200ms debounce),
// explicitly ignoring .worktrees/ and .lyon-worktrees/.
func (m *McpManager) Watch(ctx context.Context, onEvent func(*handsv1.McpCatalogEvt)) error {
	// Initial scan on startup.
	if evt, err := m.ScanRoot(); err == nil && evt != nil && onEvent != nil {
		onEvent(evt)
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer watcher.Close()

	// Watch ONLY rootDir — never add .worktrees or .lyon-worktrees.
	if err := watcher.Add(m.rootDir); err != nil {
		return err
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
			// Strictly ignore anything other than root .mcp.json (including .worktrees/.mcp.json).
			if isWorktreePath(m.rootDir, cleaned) || cleaned != targetPath {
				continue
			}
			if ev.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Rename|fsnotify.Remove) != 0 {
				resetDebounce()
			}

		case <-debounceCh:
			debounceCh = nil
			debounceTimer = nil
			if evt, err := m.ScanRoot(); err == nil && evt != nil && onEvent != nil {
				onEvent(evt)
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

// Proxy executes a JSON-RPC 2.0 request (e.g. tools/list, tools/call) against a trusted root .mcp.json stdio server.
func (m *McpManager) Proxy(ctx context.Context, req *handsv1.McpProxyReq) (*handsv1.ResultFrame, error) {
	return m.proxyScoped(ctx, req, "", "")
}

func (m *McpManager) proxyScoped(ctx context.Context, req *handsv1.McpProxyReq, mode, worktreeID string) (*handsv1.ResultFrame, error) {
	if req == nil || req.ServerName == "" || req.Method == "" {
		return nil, newHandsError(CodeInvalidArg, "server_name and method are required", nil)
	}

	// Reload latest root .mcp.json to enforce trust against the exact current config SHA.
	_, err := m.ScanRoot()
	if err != nil {
		return nil, err
	}

	m.mu.RLock()
	sha := m.lastSHA
	trusted := m.trustedSHAs[sha]
	srv, exists := m.servers[req.ServerName]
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
	if srv.Command == "" {
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("mcp server %q has empty command", req.ServerName), nil)
	}

	timeout := defaultMcpTimeout
	if req.TimeoutSec > 0 {
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	root, scope, err := openScope(m.rootDir, mode, worktreeID)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	cwd, err := CleanRelPath(srv.Cwd, true)
	if err != nil {
		return nil, err
	}
	dir, err := root.OpenRoot(cwd)
	if err != nil {
		return nil, mapRootErr(cwd, err)
	}
	defer dir.Close()
	cmd := exec.Command(srv.Command, srv.Args...)
	cmd.Dir = filepath.Join(scope, filepath.FromSlash(cwd))
	cmd.Env = buildExecEnv(srv.Env)
	// Isolate MCP child into its own process group so npx/node grandchildren are cleanly killed.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, newHandsError(CodeInternal, "mcp stdin pipe", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, newHandsError(CodeInternal, "mcp stdout pipe", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, newHandsError(CodeInternal, fmt.Sprintf("start mcp server %q", req.ServerName), err)
	}
	pgid := cmd.Process.Pid
	defer func() {
		_ = stdin.Close()
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()

	// Kill PGID if context expires while waiting for JSON-RPC response.
	stopWatch := context.AfterFunc(runCtx, func() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	})
	defer stopWatch()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	readResponseForID := func(wantID int) (json.RawMessage, error) {
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var envelope struct {
				JSONRPC string          `json:"jsonrpc"`
				ID      *int            `json:"id"`
				Result  json.RawMessage `json:"result"`
				Error   *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(line), &envelope); err != nil {
				continue
			}
			if envelope.ID == nil || *envelope.ID != wantID {
				continue
			}
			if envelope.Error != nil {
				return nil, newHandsError(CodeInternal, fmt.Sprintf("mcp error %d: %s", envelope.Error.Code, envelope.Error.Message), nil)
			}
			return envelope.Result, nil
		}
		if runCtx.Err() != nil {
			return nil, newHandsError(CodeTimeout, "mcp proxy request timed out", runCtx.Err())
		}
		if serr := scanner.Err(); serr != nil {
			return nil, newHandsError(CodeInternal, "read mcp stdout", serr)
		}
		return nil, newHandsError(CodeInternal, "mcp server closed stdout before responding", io.EOF)
	}

	writeJSONLine := func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = stdin.Write(append(b, '\n'))
		return err
	}

	// Step 1: MCP initialize handshake.
	if err := writeJSONLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "ws-daemon", "version": "1.0.0"},
		},
	}); err != nil {
		return nil, newHandsError(CodeInternal, "write mcp initialize", err)
	}
	if _, err := readResponseForID(1); err != nil {
		return nil, err
	}
	_ = writeJSONLine(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})

	// Step 2: Actual proxied method call (e.g. tools/list, tools/call).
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
	if err := writeJSONLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  method,
		"params":  params,
	}); err != nil {
		return nil, newHandsError(CodeInternal, "write mcp request", err)
	}

	resultRaw, err := readResponseForID(2)
	if err != nil {
		return nil, err
	}

	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: redact.Bytes(resultRaw),
	}, nil
}
