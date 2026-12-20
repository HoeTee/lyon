package hands

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

// TestMockMcpServerHelper acts as a cross-platform mock stdio MCP server subprocess
// when invoked with GO_WANT_MOCK_MCP_SERVER=1.
func TestMockMcpServerHelper(t *testing.T) {
	if os.Getenv("GO_WANT_MOCK_MCP_SERVER") != "1" {
		return
	}
	runMockMcpStdioServer()
	os.Exit(0)
}

func runMockMcpStdioServer() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(os.Stdout)

	var (
		initCount int
		counter   int
		pid       = os.Getpid()
		initLog   = os.Getenv("MOCK_MCP_INIT_LOG")
	)

	appendInitLog := func() {
		if initLog == "" {
			return
		}
		f, err := os.OpenFile(initLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		_, _ = fmt.Fprintf(f, "pid=%d init=%d\n", pid, initCount)
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      *int64          `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			initCount++
			appendInitLog()
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "mock-mcp", "version": "1.0.0"},
				},
			})

		case "notifications/initialized":
			// Notification; no response.

		case "ping":
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"pid": pid, "init_count": initCount},
			})

		case "tools/list":
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "increment",
							"description": "Increments the in-memory stateful counter by delta.",
							"inputSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"delta": map[string]any{"type": "integer", "default": 1},
								},
							},
							"annotations": map[string]any{
								"readOnlyHint":    false,
								"destructiveHint": false,
							},
						},
						{
							"name":        "crash",
							"description": "Simulates an abrupt server crash without replying.",
							"inputSchema": map[string]any{"type": "object"},
							"annotations": map[string]any{"destructiveHint": true},
						},
					},
				},
			})

		case "tools/call":
			var params struct {
				Name      string `json:"name"`
				Arguments struct {
					Delta   int `json:"delta"`
					SleepMs int `json:"sleep_ms"`
				} `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &params)

			switch params.Name {
			case "increment":
				delta := params.Arguments.Delta
				if delta == 0 {
					delta = 1
				}
				counter += delta
				cwd, _ := os.Getwd()
				_ = enc.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"counter":    counter,
						"init_count": initCount,
						"pid":        pid,
						"rpc_id":     req.ID,
						"cwd":        cwd,
					},
				})

			case "crash":
				os.Exit(1)

			case "crash_after_reply":
				_ = enc.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"ok": true, "pid": pid},
				})
				os.Exit(0)

			case "sleep":
				ms := params.Arguments.SleepMs
				if ms <= 0 {
					ms = 500
				}
				time.Sleep(time.Duration(ms) * time.Millisecond)
				_ = enc.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"slept_ms": ms, "pid": pid},
				})

			default:
				_ = enc.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error": map[string]any{
						"code":    -32601,
						"message": "unknown tool: " + params.Name,
					},
				})
			}
		}
	}
}

func mockStdioServerConfig(initLogPath string) McpServerConfig {
	env := map[string]string{
		"GO_WANT_MOCK_MCP_SERVER": "1",
	}
	if initLogPath != "" {
		env["MOCK_MCP_INIT_LOG"] = initLogPath
	}
	return McpServerConfig{
		Command: os.Args[0],
		Args:    []string{"-test.run=^TestMockMcpServerHelper$"},
		Env:     env,
		Cwd:     ".",
	}
}

func writeRootMcpConfig(t *testing.T, rootDir string, servers map[string]McpServerConfig) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, ".mcp.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return ComputeETag(b)
}

func countFileLines(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	trimmed := strings.TrimSpace(string(b))
	if trimmed == "" {
		return 0
	}
	return len(strings.Split(trimmed, "\n"))
}

type mockIncrementResult struct {
	Counter   int   `json:"counter"`
	InitCount int   `json:"init_count"`
	PID       int   `json:"pid"`
	RPCID     int64 `json:"rpc_id"`
	Cwd       string `json:"cwd"`
}

func callMockIncrement(t *testing.T, ctx context.Context, m *McpManager, serverName string) mockIncrementResult {
	t.Helper()
	res, err := m.CallTool(ctx, serverName, "increment", []byte(`{"delta":1}`))
	if err != nil {
		t.Fatalf("CallTool increment failed: %v", err)
	}
	var out mockIncrementResult
	if err := json.Unmarshal(res.PayloadJSON, &out); err != nil {
		t.Fatalf("unmarshal increment payload %q: %v", string(res.PayloadJSON), err)
	}
	return out
}

func TestMcpSessionPoolPersistentReuseAndDiscovery(t *testing.T) {
	rootDir := t.TempDir()
	initLog := filepath.Join(t.TempDir(), "init.log")
	sha := writeRootMcpConfig(t, rootDir, map[string]McpServerConfig{
		"counter": mockStdioServerConfig(initLog),
	})

	mgr := NewMcpManager(rootDir)
	defer mgr.Close()
	mgr.Trust(sha)

	ctx := context.Background()

	// 1. Call tools/call 5 consecutive times on the same server.
	var (
		firstPID  int
		prevRPCID int64 = 1
	)
	for i := 1; i <= 5; i++ {
		got := callMockIncrement(t, ctx, mgr, "counter")
		if got.InitCount != 1 {
			t.Fatalf("call %d: expected init_count=1, got %d", i, got.InitCount)
		}
		if got.Counter != i {
			t.Fatalf("call %d: expected stateful counter=%d, got %d", i, i, got.Counter)
		}
		if firstPID == 0 {
			firstPID = got.PID
		} else if got.PID != firstPID {
			t.Fatalf("call %d: expected persistent pid=%d, got %d", i, firstPID, got.PID)
		}
		if got.RPCID <= prevRPCID {
			t.Fatalf("call %d: expected monotonic rpc_id > %d, got %d", i, prevRPCID, got.RPCID)
		}
		prevRPCID = got.RPCID
	}

	if lines := countFileLines(t, initLog); lines != 1 {
		t.Fatalf("expected initialize to run ONLY ONCE across 5 calls, got %d lines in init log", lines)
	}

	// 2. Real tools/list discovery reuses the exact same persistent subprocess and returns real schemas.
	tools, err := mgr.DiscoverTools(ctx)
	if err != nil {
		t.Fatalf("DiscoverTools failed: %v", err)
	}
	if len(tools) != 2 {
		t.Fatalf("expected 2 discovered tools, got %+v", tools)
	}
	var incTool *McpDiscoveredTool
	for i := range tools {
		if tools[i].Server == "counter" && tools[i].Name == "increment" {
			incTool = &tools[i]
		}
	}
	if incTool == nil {
		t.Fatalf("increment tool missing from DiscoverTools result: %+v", tools)
	}
	if !strings.Contains(incTool.Description, "stateful counter") {
		t.Fatalf("expected real description, got %q", incTool.Description)
	}
	if !strings.Contains(string(incTool.InputSchema), `"delta"`) {
		t.Fatalf("expected real input_schema containing delta, got %s", string(incTool.InputSchema))
	}
	if !strings.Contains(string(incTool.Annotations), `"readOnlyHint":false`) {
		t.Fatalf("expected real annotations, got %s", string(incTool.Annotations))
	}

	// Confirm ToolsJSON and CurrentCatalog().ServersJSON both contain real schemas.
	toolsJSON := mgr.ToolsJSON()
	if !strings.Contains(string(toolsJSON), `"input_schema"`) || !strings.Contains(string(toolsJSON), `"delta"`) {
		t.Fatalf("expected ToolsJSON to carry discovered schema, got %s", string(toolsJSON))
	}
	cat := mgr.CurrentCatalog()
	if cat == nil || cat.NeedsTrust || !strings.Contains(string(cat.ServersJSON), `"delta"`) {
		t.Fatalf("expected CurrentCatalog to carry discovered tools, got %+v servers=%s", cat, string(cat.ServersJSON))
	}

	// Still ONLY ONE initialize across 5 tool calls + DiscoverTools!
	if lines := countFileLines(t, initLog); lines != 1 {
		t.Fatalf("expected initialize count to remain 1 after DiscoverTools, got %d", lines)
	}

	// 3. Concurrent calls on the same session serialize cleanly without data races.
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, callErr := mgr.CallTool(ctx, "counter", "increment", []byte(`{"delta":1}`))
			if callErr != nil {
				errs <- callErr
			}
		}()
	}
	wg.Wait()
	close(errs)
	for callErr := range errs {
		t.Fatalf("concurrent call failed: %v", callErr)
	}
	afterConcurrent := callMockIncrement(t, ctx, mgr, "counter")
	if afterConcurrent.Counter != 11 || afterConcurrent.PID != firstPID {
		t.Fatalf("expected counter=11 on same pid=%d after 5+5+1 calls, got %+v", firstPID, afterConcurrent)
	}

	// 4. Separate worktree scope gets its own isolated persistent session.
	wtDir := filepath.Join(rootDir, WorktreeBaseDir(ModeLocal), "wt-isolated")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wtRes, err := mgr.proxyScoped(ctx, &handsv1.McpProxyReq{
		ServerName: "counter",
		Method:     "increment",
		ParamsJSON: []byte(`{"delta":1}`),
	}, ModeLocal, "wt-isolated")
	if err != nil {
		t.Fatalf("worktree scoped call failed: %v", err)
	}
	var wtOut mockIncrementResult
	if err := json.Unmarshal(wtRes.PayloadJSON, &wtOut); err != nil {
		t.Fatal(err)
	}
	if wtOut.PID == firstPID {
		t.Fatalf("expected separate subprocess for worktree scope, got same pid %d", wtOut.PID)
	}
	if wtOut.Counter != 1 {
		t.Fatalf("expected fresh counter=1 in worktree session, got %d", wtOut.Counter)
	}
	if mgr.Pool().ActiveSessions() != 2 {
		t.Fatalf("expected 2 active sessions (root + worktree), got %d", mgr.Pool().ActiveSessions())
	}
}

func TestMcpDiscoverToolsGracefulErrorMetadata(t *testing.T) {
	rootDir := t.TempDir()
	sha := writeRootMcpConfig(t, rootDir, map[string]McpServerConfig{
		"good": mockStdioServerConfig(""),
		"broken": {
			Command: filepath.Join(rootDir, "does-not-exist-mcp-bin"),
			Cwd:     ".",
		},
	})

	mgr := NewMcpManager(rootDir)
	defer mgr.Close()
	mgr.Trust(sha)

	tools, err := mgr.DiscoverTools(context.Background())
	if err != nil {
		t.Fatalf("DiscoverTools should not crash on partial server failure, got err: %v", err)
	}

	var sawGood, sawBrokenErr bool
	for _, tool := range tools {
		if tool.Server == "good" && tool.Name == "increment" {
			sawGood = true
		}
		if tool.Server == "broken" && tool.Error != "" {
			sawBrokenErr = true
		}
	}
	if !sawGood || !sawBrokenErr {
		t.Fatalf("expected both healthy tools and broken error metadata, got %+v", tools)
	}

	cat := mgr.CurrentCatalog()
	if cat == nil || !strings.Contains(string(cat.ServersJSON), `"broken"`) || !strings.Contains(string(cat.ServersJSON), `"error"`) {
		t.Fatalf("expected ServersJSON to preserve broken server error metadata, got %s", string(cat.ServersJSON))
	}
}

func TestMcpSessionPoolCrashRecovery(t *testing.T) {
	rootDir := t.TempDir()
	initLog := filepath.Join(t.TempDir(), "init.log")
	sha := writeRootMcpConfig(t, rootDir, map[string]McpServerConfig{
		"counter": mockStdioServerConfig(initLog),
	})

	mgr := NewMcpManager(rootDir)
	defer mgr.Close()
	mgr.Trust(sha)
	ctx := context.Background()

	// Warm up persistent session: counter 1 -> 2.
	r1 := callMockIncrement(t, ctx, mgr, "counter")
	r2 := callMockIncrement(t, ctx, mgr, "counter")
	if r1.PID != r2.PID || r2.Counter != 2 {
		t.Fatalf("expected persistent counter=2 before crash, got r1=%+v r2=%+v", r1, r2)
	}

	// Trigger abrupt crash (process exits without replying -> EOF).
	if _, err := mgr.CallTool(ctx, "counter", "crash", nil); err == nil {
		t.Fatalf("expected error from abrupt crash tool")
	}

	// Next call must automatically respawn, re-handshake, and succeed with a fresh process.
	r3 := callMockIncrement(t, ctx, mgr, "counter")
	if r3.PID == r1.PID {
		t.Fatalf("expected new subprocess PID after crash, still got %d", r3.PID)
	}
	if r3.Counter != 1 || r3.InitCount != 1 {
		t.Fatalf("expected fresh restarted server state (counter=1, init_count=1), got %+v", r3)
	}
	if lines := countFileLines(t, initLog); lines != 2 {
		t.Fatalf("expected 2 total initialize calls (initial + post-crash), got %d", lines)
	}

	// Test process exit right after replying -> safe tools/list auto-restarts and succeeds transparently.
	if _, err := mgr.CallTool(ctx, "counter", "crash_after_reply", nil); err != nil {
		t.Fatalf("crash_after_reply failed: %v", err)
	}
	tools, err := mgr.ListServerTools(ctx, "counter")
	if err != nil || len(tools) == 0 {
		t.Fatalf("expected tools/list to auto-restart after server exit, got tools=%+v err=%v", tools, err)
	}
	if lines := countFileLines(t, initLog); lines != 3 {
		t.Fatalf("expected 3 total initialize calls after second restart, got %d", lines)
	}
}

func TestMcpSessionPoolIdleTTLReapingAndClose(t *testing.T) {
	rootDir := t.TempDir()
	initLog := filepath.Join(t.TempDir(), "init.log")
	sha := writeRootMcpConfig(t, rootDir, map[string]McpServerConfig{
		"counter": mockStdioServerConfig(initLog),
	})

	mgr := NewMcpManager(rootDir)
	mgr.SetIdleTTL(100 * time.Millisecond)
	mgr.Trust(sha)
	ctx := context.Background()

	r1 := callMockIncrement(t, ctx, mgr, "counter")
	if r1.Counter != 1 || mgr.Pool().ActiveSessions() != 1 {
		t.Fatalf("expected 1 active session with counter=1, got r1=%+v active=%d", r1, mgr.Pool().ActiveSessions())
	}

	// Wait for background idle reaper to reap the idle session.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Pool().ActiveSessions() == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if mgr.Pool().ActiveSessions() != 0 {
		t.Fatalf("expected idle session to be reaped after TTL, still have %d active", mgr.Pool().ActiveSessions())
	}

	// Next call spawns a fresh subprocess with reset counter.
	r2 := callMockIncrement(t, ctx, mgr, "counter")
	if r2.PID == r1.PID || r2.Counter != 1 {
		t.Fatalf("expected fresh process after idle reap, got r1=%+v r2=%+v", r1, r2)
	}
	if lines := countFileLines(t, initLog); lines != 2 {
		t.Fatalf("expected 2 initialize entries (before + after idle reap), got %d", lines)
	}

	// Close shuts down all active sessions cleanly and is idempotent.
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if err := mgr.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
	if mgr.Pool().ActiveSessions() != 0 {
		t.Fatalf("expected 0 active sessions after Close, got %d", mgr.Pool().ActiveSessions())
	}

	// Subsequent call after Close fails cleanly with CodeAborted.
	_, err := mgr.CallTool(ctx, "counter", "increment", nil)
	var he *HandsError
	if !errors.As(err, &he) || he.Code != CodeAborted {
		t.Fatalf("expected ABORTED after Close, got %v", err)
	}
}

func TestMcpLocalhostHTTPProxyAndSessionRecovery(t *testing.T) {
	var (
		mu          sync.Mutex
		initCount   int32
		counter     int
		validSessID = "sess-1"
		sessSeq     = 1
	)

	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      *int64          `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		switch req.Method {
		case "initialize":
			n := atomic.AddInt32(&initCount, 1)
			mu.Lock()
			sessSeq++
			validSessID = fmt.Sprintf("sess-%d", sessSeq)
			sid := validSessID
			mu.Unlock()
			w.Header().Set("Mcp-Session-Id", sid)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"init_num":        n,
				},
			})

		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)

		case "tools/list":
			mu.Lock()
			sid := validSessID
			mu.Unlock()
			if r.Header.Get("Mcp-Session-Id") != sid {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			// Return Streamable HTTP text/event-stream response to verify SSE parsing too.
			w.Header().Set("Content-Type", "text/event-stream")
			payload, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "http_inc",
							"description": "Localhost HTTP stateful increment tool",
							"inputSchema": map[string]any{
								"type":       "object",
								"properties": map[string]any{"step": map[string]any{"type": "integer"}},
							},
							"annotations": map[string]any{"readOnlyHint": false},
						},
					},
				},
			})
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", string(payload))

		case "tools/call":
			mu.Lock()
			sid := validSessID
			if r.Header.Get("Mcp-Session-Id") != sid {
				mu.Unlock()
				w.WriteHeader(http.StatusNotFound)
				return
			}
			counter++
			cur := counter
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"counter":    cur,
					"session_id": sid,
					"init_count": atomic.LoadInt32(&initCount),
				},
			})
		}
	}))
	defer httpSrv.Close()

	rootDir := t.TempDir()
	sha := writeRootMcpConfig(t, rootDir, map[string]McpServerConfig{
		"local_http": {URL: httpSrv.URL},
		"remote_bad": {URL: "https://example.com/mcp"},
	})

	mgr := NewMcpManager(rootDir)
	defer mgr.Close()
	mgr.Trust(sha)
	ctx := context.Background()

	// Non-localhost HTTP URL must be rejected by LOCAL_DAEMON with EACCES.
	_, err := mgr.CallTool(ctx, "remote_bad", "any", nil)
	var he *HandsError
	if !errors.As(err, &he) || he.Code != CodeEACCES {
		t.Fatalf("expected EACCES for non-localhost HTTP MCP URL, got %v", err)
	}

	// 3 consecutive calls to localhost HTTP MCP reuse the same initialized session.
	var firstSess string
	for i := 1; i <= 3; i++ {
		res, callErr := mgr.CallTool(ctx, "local_http", "http_inc", []byte(`{"step":1}`))
		if callErr != nil {
			t.Fatalf("localhost http CallTool %d failed: %v", i, callErr)
		}
		var out struct {
			Counter   int    `json:"counter"`
			SessionID string `json:"session_id"`
			InitCount int32  `json:"init_count"`
		}
		if err := json.Unmarshal(res.PayloadJSON, &out); err != nil {
			t.Fatal(err)
		}
		if out.Counter != i || out.InitCount != 1 {
			t.Fatalf("call %d: expected counter=%d init_count=1, got %+v", i, i, out)
		}
		if firstSess == "" {
			firstSess = out.SessionID
		} else if out.SessionID != firstSess {
			t.Fatalf("call %d: expected reused session %q, got %q", i, firstSess, out.SessionID)
		}
	}

	// DiscoverTools discovers real schema over SSE while recording error metadata for remote_bad.
	tools, err := mgr.DiscoverTools(ctx)
	if err != nil {
		t.Fatalf("DiscoverTools failed: %v", err)
	}
	var sawHTTP, sawRemoteErr bool
	for _, tool := range tools {
		if tool.Server == "local_http" && tool.Name == "http_inc" && strings.Contains(string(tool.InputSchema), `"step"`) {
			sawHTTP = true
		}
		if tool.Server == "remote_bad" && tool.Error != "" {
			sawRemoteErr = true
		}
	}
	if !sawHTTP || !sawRemoteErr {
		t.Fatalf("expected discovered localhost http tool + remote error metadata, got %+v", tools)
	}

	// Expire session server-side (HTTP 404) -> pool must automatically re-handshake and succeed!
	mu.Lock()
	validSessID = "expired-by-server"
	mu.Unlock()
	res, err := mgr.CallTool(ctx, "local_http", "http_inc", []byte(`{"step":1}`))
	if err != nil {
		t.Fatalf("expected automatic recovery after HTTP 404 session expiry, got %v", err)
	}
	if !strings.Contains(string(res.PayloadJSON), `"counter":4`) {
		t.Fatalf("expected counter=4 after HTTP 404 recovery, got %s", string(res.PayloadJSON))
	}
	if got := atomic.LoadInt32(&initCount); got != 2 {
		t.Fatalf("expected 2 total HTTP initializations (initial + 404 recovery), got %d", got)
	}
}

func TestMcpWatchTrustAutoDiscoversTools(t *testing.T) {
	rootDir := t.TempDir()
	initLog := filepath.Join(t.TempDir(), "init.log")
	mgr := NewMcpManager(rootDir)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	evtCh := make(chan *handsv1.McpCatalogEvt, 8)
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- mgr.Watch(ctx, func(evt *handsv1.McpCatalogEvt) {
			evtCh <- evt
		})
	}()
	time.Sleep(80 * time.Millisecond)

	// Write untrusted .mcp.json -> emits NeedsTrust=true WITHOUT spawning server.
	sha := writeRootMcpConfig(t, rootDir, map[string]McpServerConfig{
		"counter": mockStdioServerConfig(initLog),
	})

	var firstEvt *handsv1.McpCatalogEvt
	select {
	case firstEvt = <-evtCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial untrusted McpCatalogEvt")
	}
	if !firstEvt.NeedsTrust || firstEvt.ConfigSHA256 != sha {
		t.Fatalf("unexpected untrusted catalog event: %+v", firstEvt)
	}
	if lines := countFileLines(t, initLog); lines != 0 {
		t.Fatalf("untrusted server must NOT be spawned before Trust, got %d inits", lines)
	}

	// Trust config -> Watch automatically runs tools/list and emits enriched McpCatalogEvt.
	mgr.Trust(sha)

	var enrichedEvt *handsv1.McpCatalogEvt
	select {
	case enrichedEvt = <-evtCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-trust discovered McpCatalogEvt")
	}
	if enrichedEvt.NeedsTrust {
		t.Fatalf("expected NeedsTrust=false after Trust, got %+v", enrichedEvt)
	}
	if !strings.Contains(string(enrichedEvt.ServersJSON), `"increment"`) ||
		!strings.Contains(string(enrichedEvt.ServersJSON), `"input_schema"`) ||
		!strings.Contains(string(enrichedEvt.ServersJSON), `"delta"`) {
		t.Fatalf("expected enriched ServersJSON with real discovered tools, got %s", string(enrichedEvt.ServersJSON))
	}

	// Cancelling Watch shuts down all pooled sessions cleanly.
	cancel()
	<-watchDone
	if mgr.Pool().ActiveSessions() != 0 {
		t.Fatalf("expected 0 active sessions after Watch shutdown, got %d", mgr.Pool().ActiveSessions())
	}
}
