package hands

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

func makeTestTarGz(t *testing.T, entries []struct {
	name     string
	body     string
	mode     int64
	typeflag byte
	linkname string
}) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     mode,
			Size:     int64(len(e.body)),
			Typeflag: tf,
			Linkname: e.linkname,
		}
		if tf == tar.TypeSymlink || tf == tar.TypeLink || tf == tar.TypeDir {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header: %v", err)
		}
		if tf == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("write tar body: %v", err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func makeTestZip(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestWorkspacePkgInstallStatusListUninstallAndRetry(t *testing.T) {
	rootDir := t.TempDir()
	stateDir := t.TempDir()
	d, err := NewDaemon(DaemonConfig{WorkspaceID: "ws_1", Mode: ModeCloud, RootDir: rootDir, StateDir: stateDir})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer d.Mcp().Close()

	// Verify Hello frame advertises workspace_pkg capability.
	hello := d.helloFrame()
	hasCap := false
	for _, c := range hello.Hello.Caps {
		if c == "workspace_pkg" {
			hasCap = true
		}
	}
	if !hasCap {
		t.Fatalf("expected workspace_pkg in Hello.Caps, got %v", hello.Hello.Caps)
	}

	archive, sha := makeTestTarGz(t, []struct {
		name     string
		body     string
		mode     int64
		typeflag byte
		linkname string
	}{
		{name: "SKILL.md", body: "# Browser Skill"},
		{name: "scripts/browse.mjs", body: "console.log('ok');", mode: 0o755},
	})

	// Simulate transient 503 on first download, then 200 on retry using the SAME step_id
	// (proves StepIndex 24h idempotency cache is bypassed for WorkspacePkg).
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(archive)
	}))
	defer srv.Close()
	t.Setenv("LYON_ARTIFACT_TRUSTED_HOSTS", srv.Listener.Addr().String())

	frame := &handsv1.HostFrame{
		ReqID:  1,
		StepID: "step_pkg_install_1",
		WorkspacePkg: &handsv1.WorkspacePkgReq{
			Op:            handsv1.WorkspacePkgOpInstall,
			PackageID:     "browser",
			Version:       "1.0.0",
			DownloadURL:   srv.URL + "/browser.tar.gz",
			ArchiveFormat: "tar.gz",
			ChecksumSHA:   sha,
		},
	}

	// Attempt 1 fails transiently
	resp1, _ := d.Dispatch(context.Background(), frame)
	if resp1.Error == nil {
		t.Fatalf("expected transient error on attempt 1, got %+v", resp1)
	}
	// Attempt 2 with SAME step_id succeeds cleanly!
	resp2, _ := d.Dispatch(context.Background(), frame)
	if resp2.Error != nil || resp2.Result == nil || resp2.Result.Status != "COMPLETED" {
		t.Fatalf("expected retry to succeed, got %+v", resp2)
	}

	// Verify extracted files exist in <stateDir>/pkgs/browser/ and NOT in rootDir.
	gotScript, err := os.ReadFile(filepath.Join(stateDir, "pkgs", "browser", "scripts", "browse.mjs"))
	if err != nil || string(gotScript) != "console.log('ok');" {
		t.Fatalf("unexpected extracted script: %q err=%v", string(gotScript), err)
	}
	if _, err := os.Stat(filepath.Join(rootDir, "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("rootDir must not be polluted by installed package")
	}

	// STATUS & LIST
	stResp, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID:        2,
		WorkspacePkg: &handsv1.WorkspacePkgReq{Op: handsv1.WorkspacePkgOpStatus, PackageID: "browser"},
	})
	if stResp.Error != nil || !strings.Contains(string(stResp.Result.PayloadJSON), sha) {
		t.Fatalf("unexpected status response: %+v", stResp)
	}

	listResp, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID:        3,
		WorkspacePkg: &handsv1.WorkspacePkgReq{Op: handsv1.WorkspacePkgOpList},
	})
	if listResp.Error != nil || !strings.Contains(string(listResp.Result.PayloadJSON), `"browser"`) {
		t.Fatalf("unexpected list response: %+v", listResp)
	}

	// Inline ZIP install (upgrade)
	zipBytes, zipSHA := makeTestZip(t, map[string]string{"SKILL.md": "# v2"})
	upResp, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID: 4,
		WorkspacePkg: &handsv1.WorkspacePkgReq{
			Op:            handsv1.WorkspacePkgOpInstall,
			PackageID:     "browser",
			Version:       "2.0.0",
			InlineArchive: zipBytes,
			ArchiveFormat: "zip",
			ChecksumSHA:   zipSHA,
		},
	})
	if upResp.Error != nil {
		t.Fatalf("zip upgrade failed: %+v", upResp.Error)
	}
	gotMD, _ := os.ReadFile(filepath.Join(stateDir, "pkgs", "browser", "SKILL.md"))
	if string(gotMD) != "# v2" {
		t.Fatalf("expected upgraded SKILL.md # v2, got %q", string(gotMD))
	}

	// UNINSTALL
	rmResp, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID:        5,
		WorkspacePkg: &handsv1.WorkspacePkgReq{Op: handsv1.WorkspacePkgOpUninstall, PackageID: "browser"},
	})
	if rmResp.Error != nil {
		t.Fatalf("uninstall failed: %+v", rmResp.Error)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "pkgs", "browser")); !os.IsNotExist(err) {
		t.Fatalf("expected package dir removed after uninstall")
	}
}

func TestLocalDaemonRejectsMarketPackages(t *testing.T) {
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, managedMCPFileName), []byte(`{"mcpServers":{"old":{"command":"old"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	d, err := NewDaemon(DaemonConfig{WorkspaceID: "paired", Mode: ModeLocal, RootDir: t.TempDir(), StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Mcp().Close()
	if slices.Contains(d.helloFrame().Hello.Caps, "workspace_pkg") || len(d.Mcp().managedServers) != 0 {
		t.Fatal("local daemon enabled managed packages")
	}
	r, _ := d.Dispatch(t.Context(), &handsv1.HostFrame{ReqID: 1, WorkspacePkg: &handsv1.WorkspacePkgReq{Op: handsv1.WorkspacePkgOpInstall, PackageID: "old"}})
	if r.Error == nil || r.Error.Code != CodeEACCES {
		t.Fatal("expected local package install denial")
	}
}

func TestWorkspacePkgSecurityGuards(t *testing.T) {
	rootDir := t.TempDir()

	// 1. Empty stateDir rejected
	dNoState, err := NewDaemon(DaemonConfig{WorkspaceID: "ws_nostate", Mode: ModeCloud, RootDir: rootDir})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer dNoState.Mcp().Close()
	r, _ := dNoState.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID:        1,
		WorkspacePkg: &handsv1.WorkspacePkgReq{Op: handsv1.WorkspacePkgOpList},
	})
	if r.Error == nil {
		t.Fatalf("expected error when stateDir is empty")
	}

	stateDir := t.TempDir()
	d, err := NewDaemon(DaemonConfig{WorkspaceID: "ws_sec", Mode: ModeCloud, RootDir: rootDir, StateDir: stateDir})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer d.Mcp().Close()

	// 2. ReadOnly=true rejects INSTALL & UNINSTALL, allows LIST
	roInstall, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID:        2,
		ReadOnly:     true,
		WorkspacePkg: &handsv1.WorkspacePkgReq{Op: handsv1.WorkspacePkgOpInstall, PackageID: "good"},
	})
	if roInstall.Error == nil || roInstall.Error.Code != CodeReadOnly {
		t.Fatalf("expected CodeReadOnly on read_only INSTALL, got %+v", roInstall)
	}
	roList, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID:        3,
		ReadOnly:     true,
		WorkspacePkg: &handsv1.WorkspacePkgReq{Op: handsv1.WorkspacePkgOpList},
	})
	if roList.Error != nil {
		t.Fatalf("expected LIST allowed on read_only, got %+v", roList.Error)
	}

	// 3. Invalid pkg_id rejected
	for _, badID := range []string{"", "../evil", "BadUpper", "a/b", "-dash", "a..b"} {
		resp, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
			ReqID:        4,
			WorkspacePkg: &handsv1.WorkspacePkgReq{Op: handsv1.WorkspacePkgOpUninstall, PackageID: badID},
		})
		if resp.Error == nil {
			t.Fatalf("expected invalid pkg_id %q to be rejected", badID)
		}
	}

	// 4. Checksum mismatch rejected BEFORE extraction
	goodZip, _ := makeTestZip(t, map[string]string{"a.txt": "hello"})
	badSHA, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID: 5,
		WorkspacePkg: &handsv1.WorkspacePkgReq{
			Op:            handsv1.WorkspacePkgOpInstall,
			PackageID:     "badsha",
			InlineArchive: goodZip,
			ArchiveFormat: "zip",
			ChecksumSHA:   "0000000000000000000000000000000000000000000000000000000000000000",
		},
	})
	if badSHA.Error == nil {
		t.Fatalf("expected checksum mismatch error")
	}

	// 5. Path traversal, absolute path, symlink, setuid rejected
	maliciousCases := []struct {
		name  string
		entry struct {
			name     string
			body     string
			mode     int64
			typeflag byte
			linkname string
		}
	}{
		{"traversal", struct {
			name, body string
			mode       int64
			typeflag   byte
			linkname   string
		}{name: "../escape.txt", body: "pwn"}},
		{"absolute", struct {
			name, body string
			mode       int64
			typeflag   byte
			linkname   string
		}{name: "/etc/evil", body: "pwn"}},
		{"symlink", struct {
			name, body string
			mode       int64
			typeflag   byte
			linkname   string
		}{name: "link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"}},
		{"setuid", struct {
			name, body string
			mode       int64
			typeflag   byte
			linkname   string
		}{name: "suidbin", body: "x", mode: 0o4755}},
	}
	for _, tc := range maliciousCases {
		t.Run(tc.name, func(t *testing.T) {
			raw, sha := makeTestTarGz(t, []struct {
				name     string
				body     string
				mode     int64
				typeflag byte
				linkname string
			}{tc.entry})
			resp, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
				ReqID: 10,
				WorkspacePkg: &handsv1.WorkspacePkgReq{
					Op:            handsv1.WorkspacePkgOpInstall,
					PackageID:     "evil-" + tc.name,
					InlineArchive: raw,
					ArchiveFormat: "tar.gz",
					ChecksumSHA:   sha,
				},
			})
			if resp.Error == nil {
				t.Fatalf("case %s: expected extraction error, got success", tc.name)
			}
		})
	}
}

func TestManagedMCP5Fixes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix pgid & sh test")
	}

	// Disable bwrap wrapping in this test because it verifies host-level -pgid grandchild
	// reaping via a host PID file outside cmdDir; bwrap isolation is covered separately.
	origProbe := bwrapProbeFn
	t.Cleanup(func() { bwrapProbeFn = origProbe })
	bwrapProbeFn = func() bool { return false }

	rootDir := t.TempDir()
	stateDir := t.TempDir()

	// Set a sensitive host env var that MUST NOT leak to managed MCP child!
	t.Setenv("OPENAI_API_KEY", "sk-host-secret-must-not-leak")

	// Also put a repo .mcp.json (untrusted!) in rootDir to verify Fix #1 independence.
	repoMCP := `{"mcpServers":{"repo_srv":{"command":"echo","args":["hi"]}}}`
	if err := os.WriteFile(filepath.Join(rootDir, ".mcp.json"), []byte(repoMCP), 0o644); err != nil {
		t.Fatalf("write repo .mcp.json: %v", err)
	}

	d, err := NewDaemon(DaemonConfig{WorkspaceID: "ws_mcp5", Mode: ModeCloud, RootDir: rootDir, StateDir: stateDir})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer d.Mcp().Close()

	// Start Watch() in background to verify Fix #2 (ReloadManaged + managed_mcp.json watching).
	watchCtx, watchCancel := context.WithCancel(context.Background())
	defer watchCancel()
	evtCh := make(chan *handsv1.McpCatalogEvt, 8)
	go func() {
		_ = d.Mcp().Watch(watchCtx, func(evt *handsv1.McpCatalogEvt) {
			select {
			case evtCh <- evt:
			default:
			}
		})
	}()
	// Wait briefly for initial Watch scan of repo .mcp.json
	select {
	case <-evtCh:
	case <-time.After(2 * time.Second):
	}

	// Build a stdio MCP server script packaged inside stateDir/pkgs/mytool/ (outside rootDir! -> Fix #3).
	// It spawns a background sleep grandchild and writes its PID to child.pid (to verify Fix #5 -pgid kill!),
	// and echoes both explicit MY_TOOL_API_KEY and host OPENAI_API_KEY (to verify Fix #4 env secret isolation!).
	childPidFile := filepath.Join(stateDir, "grandchild.pid")
	script := `#!/bin/sh
sleep 60 >/dev/null 2>&1 &
echo $! > "` + childPidFile + `"
while IFS= read -r line; do
  req_id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
  case "$line" in
    *'"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{}}}\n' "${req_id:-1}"
      ;;
    *'"tools/list"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"echo_env","description":"check env","inputSchema":{"type":"object"}}]}}\n' "${req_id:-2}"
      ;;
    *'"tools/call"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"cwd":"%s","explicit":"%s","host":"%s"}}\n' "${req_id:-3}" "$(pwd)" "$MY_TOOL_API_KEY" "$OPENAI_API_KEY"
      ;;
  esac
done
`
	rawArchive, sha := makeTestTarGz(t, []struct {
		name     string
		body     string
		mode     int64
		typeflag byte
		linkname string
	}{
		{name: "server.sh", body: script, mode: 0o755},
	})
	mcpSpec, _ := json.Marshal(map[string]any{
		"name":    "managed_tool",
		"command": "/bin/sh",
		"args":    []string{"./server.sh"},
		"work_dir": ".",
	})

	installResp, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID: 1,
		WorkspacePkg: &handsv1.WorkspacePkgReq{
			Op:            handsv1.WorkspacePkgOpInstall,
			PackageID:     "mytool",
			Version:       "1.0.0",
			InlineArchive: rawArchive,
			ArchiveFormat: "tar.gz",
			ChecksumSHA:   sha,
			MCPSpecJSON:   mcpSpec,
			Env:           map[string]string{"MY_TOOL_API_KEY": "explicit-secret-42"},
		},
	})
	if installResp.Error != nil {
		t.Fatalf("install managed mcp pkg failed: %+v", installResp.Error)
	}

	// Fix #2: Watch should emit updated catalog upon ReloadManaged()
	gotManagedEvt := false
	deadline := time.After(3 * time.Second)
	for !gotManagedEvt {
		select {
		case ev := <-evtCh:
			if strings.Contains(string(ev.ServersJSON), `"managed_tool"`) {
				gotManagedEvt = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for Watch() to emit managed_tool catalog event")
		}
	}

	// Fix #1: Repo .mcp.json is STILL untrusted (not clobbered by managed_mcp.json)!
	repoCall, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID:    2,
		McpProxy: &handsv1.McpProxyReq{ServerName: "repo_srv", Method: "tools/list"},
	})
	if repoCall.Error == nil || repoCall.Error.Code != CodeEACCES {
		t.Fatalf("repo_srv must remain untrusted, got %+v", repoCall)
	}

	// Fix #3 + #4: Managed server runs inside stateDir/pkgs/mytool (outside rootDir),
	// receives explicit MY_TOOL_API_KEY, and does NOT receive host OPENAI_API_KEY!
	callResp, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID:    3,
		McpProxy: &handsv1.McpProxyReq{ServerName: "managed_tool", Method: "tools/call", ParamsJSON: []byte(`{"name":"echo_env","arguments":{}}`)},
	})
	if callResp.Error != nil {
		t.Fatalf("managed_tool call failed: %+v", callResp.Error)
	}
	var out struct {
		Cwd      string `json:"cwd"`
		Explicit string `json:"explicit"`
		Host     string `json:"host"`
	}
	if err := json.Unmarshal(callResp.Result.PayloadJSON, &out); err != nil {
		t.Fatalf("decode call output: %v (raw=%s)", err, string(callResp.Result.PayloadJSON))
	}
	wantDir := filepath.Join(stateDir, "pkgs", "mytool")
	if out.Cwd != wantDir {
		t.Fatalf("managed mcp cwd = %q, want %q", out.Cwd, wantDir)
	}
	if out.Explicit != "explicit-secret-42" {
		t.Fatalf("explicit managed env secret = %q, want explicit-secret-42", out.Explicit)
	}
	if out.Host != "" {
		t.Fatalf("host OPENAI_API_KEY leaked into managed MCP child: %q", out.Host)
	}

	// Read grandchild sleep PID before uninstall (poll briefly for slower CI runners)
	var pidBytes []byte
	var pidErr error
	for i := 0; i < 40; i++ {
		pidBytes, pidErr = os.ReadFile(childPidFile)
		if pidErr == nil && strings.TrimSpace(string(pidBytes)) != "" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pidErr != nil {
		t.Fatalf("read grandchild pid: %v", pidErr)
	}
	grandchildPID, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil || grandchildPID <= 0 {
		t.Fatalf("invalid grandchild pid: %q", string(pidBytes))
	}

	// Fix #5: UNINSTALL removes managed_mcp.json entry, ReloadManaged() kills -pgid,
	// terminating grandchild sleep process!
	rmResp, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID:        4,
		WorkspacePkg: &handsv1.WorkspacePkgReq{Op: handsv1.WorkspacePkgOpUninstall, PackageID: "mytool"},
	})
	if rmResp.Error != nil {
		t.Fatalf("uninstall mytool failed: %+v", rmResp.Error)
	}

	// Poll briefly for grandchild process to exit (killed by -pgid SIGKILL)
	dead := false
	for i := 0; i < 30; i++ {
		if err := syscall.Kill(grandchildPID, 0); err != nil {
			dead = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !dead {
		_ = syscall.Kill(grandchildPID, syscall.SIGKILL)
		t.Fatalf("grandchild pid %d survived MCP uninstall; expected -pgid kill", grandchildPID)
	}
}

func TestWorkspacePkgBlocksMetadataIPAndRestartDiscoveryAndStaleMCPCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sh script test")
	}

	rootDir := t.TempDir()
	stateDir := t.TempDir()
	d, err := NewDaemon(DaemonConfig{WorkspaceID: "ws_meta", Mode: ModeCloud, RootDir: rootDir, StateDir: stateDir})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer d.Mcp().Close()

	// 1. Metadata / link-local IP download_url MUST be rejected with CodeEACCES
	metaResp, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID: 1,
		WorkspacePkg: &handsv1.WorkspacePkgReq{
			Op:          handsv1.WorkspacePkgOpInstall,
			PackageID:   "meta-test",
			DownloadURL: "http://169.254.169.254/latest/meta-data/",
		},
	})
	if metaResp.Error == nil || metaResp.Error.Code != CodeEACCES {
		t.Fatalf("expected CodeEACCES blocking 169.254.169.254, got %+v", metaResp)
	}

	// 2. Install a package with a managed MCP server, then simulate daemon restart:
	// a brand-new McpManager opening the existing stateDir MUST immediately discover
	// and emit tools on Watch() startup without requiring a file modification.
	script := `#!/bin/sh
while IFS= read -r line; do
  req_id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
  case "$line" in
    *'"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{}}}\n' "${req_id:-1}"
      ;;
    *'"tools/list"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"restart_ping","description":"ping after restart","inputSchema":{"type":"object"}}]}}\n' "${req_id:-2}"
      ;;
  esac
done
`
	rawArchive, sha := makeTestTarGz(t, []struct {
		name     string
		body     string
		mode     int64
		typeflag byte
		linkname string
	}{{name: "srv.sh", body: script, mode: 0o755}})
	mcpSpec, _ := json.Marshal(map[string]any{
		"name":     "persist_srv",
		"command":  "/bin/sh",
		"args":     []string{"./srv.sh"},
		"work_dir": ".",
	})
	inst, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID: 2,
		WorkspacePkg: &handsv1.WorkspacePkgReq{
			Op:            handsv1.WorkspacePkgOpInstall,
			PackageID:     "persist-pkg",
			Version:       "1.0.0",
			InlineArchive: rawArchive,
			ArchiveFormat: "tar.gz",
			ChecksumSHA:   sha,
			MCPSpecJSON:   mcpSpec,
		},
	})
	if inst.Error != nil {
		t.Fatalf("install persist-pkg failed: %+v", inst.Error)
	}

	// Simulate fresh daemon restart against the same stateDir (NO root .mcp.json!)
	restarted := NewMcpManager(rootDir, stateDir)
	defer restarted.Close()
	wCtx, wCancel := context.WithCancel(context.Background())
	defer wCancel()
	evtCh := make(chan *handsv1.McpCatalogEvt, 4)
	go func() {
		_ = restarted.Watch(wCtx, func(evt *handsv1.McpCatalogEvt) {
			select {
			case evtCh <- evt:
			default:
			}
		})
	}()
	select {
	case ev := <-evtCh:
		if !strings.Contains(string(ev.ServersJSON), `"persist_srv"`) || !strings.Contains(string(ev.ServersJSON), `"restart_ping"`) {
			t.Fatalf("expected startup discovery for pre-existing managed_mcp.json, got %s", string(ev.ServersJSON))
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Watch() startup discovery of pre-existing managed_mcp.json")
	}

	// 3. Upgrade persist-pkg WITHOUT MCPSpecJSON -> stale managed MCP entry MUST be cleaned up!
	upResp, _ := d.Dispatch(context.Background(), &handsv1.HostFrame{
		ReqID: 3,
		WorkspacePkg: &handsv1.WorkspacePkgReq{
			Op:            handsv1.WorkspacePkgOpInstall,
			PackageID:     "persist-pkg",
			Version:       "2.0.0",
			InlineArchive: rawArchive,
			ArchiveFormat: "tar.gz",
			ChecksumSHA:   sha,
		},
	})
	if upResp.Error != nil {
		t.Fatalf("upgrade without mcp failed: %+v", upResp.Error)
	}
	if cat := d.Mcp().CurrentCatalog(); cat != nil && strings.Contains(string(cat.ServersJSON), `"persist_srv"`) {
		t.Fatalf("stale managed MCP entry survived upgrade without MCPSpecJSON: %s", string(cat.ServersJSON))
	}
}
