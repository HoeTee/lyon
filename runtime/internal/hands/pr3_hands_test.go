package hands

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

func TestWorkspacePkgAtomicDualRollbackAndPrevPreservation(t *testing.T) {
	rootDir := t.TempDir()
	stateDir := t.TempDir()
	d, err := NewDaemon(DaemonConfig{WorkspaceID: "ws_rb", Mode: ModeCloud, RootDir: rootDir, StateDir: stateDir})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer d.Mcp().Close()

	v1Archive, v1SHA := makeTestTarGz(t, []struct {
		name     string
		body     string
		mode     int64
		typeflag byte
		linkname string
	}{
		{name: "ver.txt", body: "v1"},
	})
	v1MCP := []byte(`{"mcpServers":{"mytool":{"command":"echo","args":["v1"]}}}`)

	// 1. Install v1 cleanly.
	res1, err := d.installWorkspacePkg(context.Background(), &handsv1.WorkspacePkgReq{
		Op:            handsv1.WorkspacePkgOpInstall,
		PackageID:     "mytool",
		Version:       "1.0.0",
		ArchiveFormat: "tar.gz",
		ChecksumSHA:   v1SHA,
		InlineArchive: v1Archive,
		MCPSpecJSON:   v1MCP,
	})
	if err != nil || res1.Status != "COMPLETED" {
		t.Fatalf("install v1 failed: res=%+v err=%v", res1, err)
	}

	// 2. Attempt upgrade to v2 with invalid MCPSpecJSON -> must atomically roll back directory AND managed_mcp.json!
	v2BadArchive, v2BadSHA := makeTestTarGz(t, []struct {
		name     string
		body     string
		mode     int64
		typeflag byte
		linkname string
	}{
		{name: "ver.txt", body: "v2-broken"},
	})
	_, err = d.installWorkspacePkg(context.Background(), &handsv1.WorkspacePkgReq{
		Op:            handsv1.WorkspacePkgOpInstall,
		PackageID:     "mytool",
		Version:       "2.0.0-bad",
		ArchiveFormat: "tar.gz",
		ChecksumSHA:   v2BadSHA,
		InlineArchive: v2BadArchive,
		MCPSpecJSON:   []byte(`{not-valid-json`),
	})
	if err == nil {
		t.Fatalf("expected error on corrupt mcp_spec_json")
	}

	// Directory MUST be rolled back to v1!
	gotVer, err := os.ReadFile(filepath.Join(stateDir, "pkgs", "mytool", "ver.txt"))
	if err != nil || string(gotVer) != "v1" {
		t.Fatalf("expected directory rolled back to v1, got %q err=%v", string(gotVer), err)
	}
	// managed_mcp.json MUST still have v1's server entry!
	managedCfg := d.readManagedMCPConfig()
	if srv, ok := managedCfg.MCPServers["mytool"]; !ok || len(srv.Args) != 1 || srv.Args[0] != "v1" {
		t.Fatalf("expected managed_mcp.json rolled back to v1, got %+v", managedCfg.MCPServers)
	}

	// 3. Valid upgrade to v2 preserves <pkg>.prev (with v1) and hides .prev from listWorkspacePkgs!
	v2GoodArchive, v2GoodSHA := makeTestTarGz(t, []struct {
		name     string
		body     string
		mode     int64
		typeflag byte
		linkname string
	}{
		{name: "ver.txt", body: "v2-good"},
	})
	v2MCP := []byte(`{"mcpServers":{"mytool":{"command":"echo","args":["v2"]}}}`)
	if _, err := d.installWorkspacePkg(context.Background(), &handsv1.WorkspacePkgReq{
		Op:            handsv1.WorkspacePkgOpInstall,
		PackageID:     "mytool",
		Version:       "2.0.0",
		ArchiveFormat: "tar.gz",
		ChecksumSHA:   v2GoodSHA,
		InlineArchive: v2GoodArchive,
		MCPSpecJSON:   v2MCP,
	}); err != nil {
		t.Fatalf("install valid v2 failed: %v", err)
	}

	gotV2, _ := os.ReadFile(filepath.Join(stateDir, "pkgs", "mytool", "ver.txt"))
	gotPrev, _ := os.ReadFile(filepath.Join(stateDir, "pkgs", "mytool.prev", "ver.txt"))
	if string(gotV2) != "v2-good" || string(gotPrev) != "v1" {
		t.Fatalf("expected dst=v2-good and .prev=v1, got dst=%q prev=%q", string(gotV2), string(gotPrev))
	}

	listRes, err := d.listWorkspacePkgs()
	if err != nil {
		t.Fatalf("listWorkspacePkgs: %v", err)
	}
	var listed struct {
		Packages []struct {
			PackageID string `json:"package_id"`
		} `json:"packages"`
	}
	_ = json.Unmarshal(listRes.PayloadJSON, &listed)
	if len(listed.Packages) != 1 || listed.Packages[0].PackageID != "mytool" {
		t.Fatalf("expected only [mytool] without .prev in list, got %+v", listed.Packages)
	}
}

func TestStderrRingBufferAndCrashDiagnostics(t *testing.T) {
	// 1. Ring buffer wrap test (16 byte buffer receiving 26 bytes keeps exact last 16 bytes).
	rb := newStderrRingBuffer(16)
	_, _ = rb.Write([]byte("0123456789"))
	_, _ = rb.Write([]byte("abcdefghijklmnop"))
	if got := rb.String(); got != "abcdefghijklmnop" {
		t.Fatalf("expected exact 16-byte tail, got %q", got)
	}

	// 2. Crashing stdio MCP subprocess surfaces stderr in handshake failure error!
	if runtime.GOOS == "windows" {
		t.Skip("sh crash script test skipped on windows")
	}
	rootDir := t.TempDir()
	stateDir := t.TempDir()
	cfgBytes := []byte(`{"mcpServers":{"crasher":{"command":"sh","args":["-c","echo FATAL_CRASH_DIAG_42 >&2; exit 1"]}}}`)
	if err := os.WriteFile(filepath.Join(rootDir, ".mcp.json"), cfgBytes, 0o644); err != nil {
		t.Fatalf("write .mcp.json: %v", err)
	}

	mgr := NewMcpManager(rootDir, stateDir)
	defer mgr.Close()
	evt, err := mgr.ScanRoot()
	if err != nil || evt == nil {
		t.Fatalf("ScanRoot: evt=%+v err=%v", evt, err)
	}
	mgr.Trust(evt.ConfigSHA256)

	_, err = mgr.ListServerTools(context.Background(), "crasher")
	if err == nil || !strings.Contains(err.Error(), "FATAL_CRASH_DIAG_42") {
		t.Fatalf("expected stderr diagnostic in crash error, got: %v", err)
	}
}

func TestDiscoverToolsBoundedParallelDeterministicOrder(t *testing.T) {
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	makeSlowMCP := func(toolName string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req.Method {
			case "initialize":
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"slow","version":"1.0"}}}`, string(req.ID))
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/list":
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(60 * time.Millisecond)
				inFlight.Add(-1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":%q,"description":"tool"}]}}`, string(req.ID), toolName)
			}
		}))
	}

	servers := make(map[string]McpServerConfig)
	var closers []*httptest.Server
	for i := 1; i <= 6; i++ {
		name := fmt.Sprintf("srv-%d", i)
		s := makeSlowMCP(fmt.Sprintf("tool_%d", i))
		closers = append(closers, s)
		servers[name] = McpServerConfig{URL: s.URL, Transport: "http"}
	}
	defer func() {
		for _, s := range closers {
			s.Close()
		}
	}()

	rootDir := t.TempDir()
	stateDir := t.TempDir()
	cfgBytes, _ := json.Marshal(map[string]any{"mcpServers": servers})
	if err := os.WriteFile(filepath.Join(rootDir, ".mcp.json"), cfgBytes, 0o644); err != nil {
		t.Fatalf("write .mcp.json: %v", err)
	}

	mgr := NewMcpManager(rootDir, stateDir)
	defer mgr.Close()
	evt, err := mgr.ScanRoot()
	if err != nil || evt == nil {
		t.Fatalf("ScanRoot: %v", err)
	}
	mgr.Trust(evt.ConfigSHA256)

	discovered, err := mgr.DiscoverTools(context.Background())
	if err != nil {
		t.Fatalf("DiscoverTools: %v", err)
	}
	if len(discovered) != 6 {
		t.Fatalf("expected 6 discovered tools, got %d: %+v", len(discovered), discovered)
	}
	for i := 0; i < 6; i++ {
		wantServer := fmt.Sprintf("srv-%d", i+1)
		wantTool := fmt.Sprintf("tool_%d", i+1)
		if discovered[i].Server != wantServer || discovered[i].Name != wantTool {
			t.Fatalf("deterministic order mismatch at %d: got %s.%s want %s.%s", i, discovered[i].Server, discovered[i].Name, wantServer, wantTool)
		}
	}
	peak := maxInFlight.Load()
	if peak < 2 || peak > mcpDiscoverConcurrency {
		t.Fatalf("expected bounded concurrency in [2,%d], got peak=%d", mcpDiscoverConcurrency, peak)
	}
}
