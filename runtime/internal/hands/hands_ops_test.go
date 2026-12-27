package hands

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

func TestQueryStep24hIndexAndLeaseEpochRejection(t *testing.T) {
	rootDir := t.TempDir()
	stateDir := t.TempDir()
	d, err := NewDaemon(DaemonConfig{
		Mode:        ModeCloud,
		RootDir:     rootDir,
		WorkspaceID: "ws-idx",
		StateDir:    stateDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// LeaseEpoch fencing: epoch 5 sets high-water; epoch 4 rejected as STALE_EPOCH; epoch 5 & 6 accepted.
	r5, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 1, ThreadID: "t-lease", LeaseEpoch: 5, StepID: "step-counter",
		Exec: &handsv1.ExecRequest{
			Op:   handsv1.ExecOpRun,
			Argv: []string{"sh", "-c", "echo run1 >> counter.txt && cat counter.txt"},
		},
	})
	if r5.Error != nil || r5.Result == nil || r5.Result.Status != "COMPLETED" {
		t.Fatalf("epoch 5 exec failed: %+v", r5)
	}

	rStale, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 2, ThreadID: "t-lease", LeaseEpoch: 4, StepID: "step-stale",
		Fs: &handsv1.FsRequest{Op: handsv1.FsOpTree},
	})
	if rStale.Error == nil || rStale.Error.Code != CodeStaleEpoch {
		t.Fatalf("expected STALE_EPOCH for epoch 4 < 5, got %+v", rStale)
	}

	// Deduplication: repeating step-counter must NOT re-execute command (counter.txt still has 1 line).
	rDup, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 3, ThreadID: "t-lease", LeaseEpoch: 6, StepID: "step-counter",
		Exec: &handsv1.ExecRequest{
			Op:   handsv1.ExecOpRun,
			Argv: []string{"sh", "-c", "echo run2 >> counter.txt && cat counter.txt"},
		},
	})
	if rDup.Error != nil || rDup.Result == nil || rDup.Result.Status != "COMPLETED" {
		t.Fatalf("dedup replay failed: %+v", rDup)
	}
	content, _ := os.ReadFile(filepath.Join(rootDir, "counter.txt"))
	if strings.TrimSpace(string(content)) != "run1" {
		t.Fatalf("expected step_id dedup to prevent second execution, got counter.txt=%q", string(content))
	}

	// QueryStep returns persisted step across daemon restart using same StateDir.
	dRestarted, err := NewDaemon(DaemonConfig{
		Mode:        ModeCloud,
		RootDir:     rootDir,
		WorkspaceID: "ws-idx",
		StateDir:    stateDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	qFound, _ := dRestarted.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:     4,
		QueryStep: &handsv1.QueryStepReq{TargetStepID: "step-counter"},
	})
	if qFound.Error != nil || qFound.Result == nil || qFound.Result.Status != "COMPLETED" {
		t.Fatalf("expected persisted COMPLETED step, got %+v", qFound)
	}

	qMissing, _ := dRestarted.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:     5,
		QueryStep: &handsv1.QueryStepReq{TargetStepID: "step-unknown"},
	})
	if qMissing.Error != nil || qMissing.Result == nil || qMissing.Result.Status != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND for unknown step, got %+v", qMissing)
	}
}

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Tester",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Tester",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init")
	if err := os.WriteFile(filepath.Join(dir, "main.txt"), []byte("base line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "main.txt")
	run("commit", "-m", "initial commit")
	return dir
}

func TestWorktreeConcurrentOpsAndNotGitRepo(t *testing.T) {
	ctx := context.Background()

	// 1. Non-git directory returns NOT_GIT_REPO.
	nonGitDaemon, _ := newTestDaemon(t, ModeLocal)
	notGitResp, _ := nonGitDaemon.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    1,
		Worktree: &handsv1.WorktreeReq{Op: handsv1.WorktreeOpCreate, WorktreeID: "wt-1"},
	})
	if notGitResp.Error == nil || notGitResp.Error.Code != CodeNotGitRepo {
		t.Fatalf("expected NOT_GIT_REPO in non-git dir, got %+v", notGitResp)
	}

	// 2. Real temp git repo: concurrent CREATE serialized under __git_meta__, scoped FS write, DIFF, APPLY_PATCH, REMOVE.
	gitDir := initTempGitRepo(t)
	d, err := NewDaemon(DaemonConfig{
		Mode:        ModeCloud,
		RootDir:     gitDir,
		WorkspaceID: "ws-git",
		StateDir:    t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}

	const workers = 4
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wtID := fmt.Sprintf("worker-%d", i)
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			resp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
				ReqID:    uint64(10 + i),
				Worktree: &handsv1.WorktreeReq{Op: handsv1.WorktreeOpCreate, WorktreeID: id, BaseRef: "HEAD"},
			})
			if resp.Error != nil {
				errs <- fmt.Errorf("create %s: %s %s", id, resp.Error.Code, resp.Error.Message)
			}
		}(wtID)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	// Modify main.txt ONLY inside worker-0 using WorktreeID scoped os.Root.
	wrResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:      20,
		ThreadID:   "t-wt0",
		WorktreeID: "worker-0",
		Fs: &handsv1.FsRequest{
			Op:      handsv1.FsOpWrite,
			RelPath: "main.txt",
			Content: []byte("base line\nworker-0 change\n"),
		},
	})
	if wrResp.Error != nil {
		t.Fatalf("worktree write failed: %+v", wrResp)
	}
	// Also write an untracked file in worker-0.
	_, _ = d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:      21,
		ThreadID:   "t-wt0",
		WorktreeID: "worker-0",
		Fs: &handsv1.FsRequest{
			Op:      handsv1.FsOpWrite,
			RelPath: "extra.txt",
			Content: []byte("untracked\n"),
		},
	})

	// Main root must remain unmodified before APPLY_PATCH.
	mainBefore, _ := os.ReadFile(filepath.Join(gitDir, "main.txt"))
	if string(mainBefore) != "base line\n" {
		t.Fatalf("main root modified prematurely: %q", string(mainBefore))
	}

	// DIFF worker-0.
	diffResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    22,
		Worktree: &handsv1.WorktreeReq{Op: handsv1.WorktreeOpDiff, WorktreeID: "worker-0"},
	})
	if diffResp.Error != nil || diffResp.Result == nil {
		t.Fatalf("worktree diff failed: %+v", diffResp)
	}
	var diffPayload struct {
		Diff      string   `json:"diff"`
		Untracked []string `json:"untracked"`
	}
	_ = json.Unmarshal(diffResp.Result.PayloadJSON, &diffPayload)
	if !strings.Contains(diffPayload.Diff, "+worker-0 change") {
		t.Fatalf("expected worker-0 change in diff, got %q", diffPayload.Diff)
	}
	if len(diffPayload.Untracked) != 1 || diffPayload.Untracked[0] != "extra.txt" {
		t.Fatalf("expected untracked [extra.txt], got %v", diffPayload.Untracked)
	}

	// APPLY_PATCH to main root.
	applyResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 23,
		Worktree: &handsv1.WorktreeReq{
			Op:         handsv1.WorktreeOpApplyPatch,
			PatchBytes: []byte(diffPayload.Diff),
		},
	})
	if applyResp.Error != nil {
		t.Fatalf("worktree apply_patch failed: %+v", applyResp)
	}
	mainAfter, _ := os.ReadFile(filepath.Join(gitDir, "main.txt"))
	if string(mainAfter) != "base line\nworker-0 change\n" {
		t.Fatalf("main root not patched: %q", string(mainAfter))
	}

	// Concurrent REMOVE all worktrees.
	var rmWg sync.WaitGroup
	rmErrs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wtID := fmt.Sprintf("worker-%d", i)
		rmWg.Add(1)
		go func(id string) {
			defer rmWg.Done()
			resp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
				ReqID:    uint64(30 + i),
				Worktree: &handsv1.WorktreeReq{Op: handsv1.WorktreeOpRemove, WorktreeID: id},
			})
			if resp.Error != nil {
				rmErrs <- fmt.Errorf("remove %s: %s %s", id, resp.Error.Code, resp.Error.Message)
			}
		}(wtID)
	}
	rmWg.Wait()
	close(rmErrs)
	for err := range rmErrs {
		t.Fatal(err)
	}
}

func TestPatchDeletePreimage(t *testing.T) {
	const del = "--- a/target\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-first\n-last\n"
	const update = "--- a/other\n+++ b/other\n@@ -1 +1 @@\n-old\n+new\n"
	for _, tc := range []struct {
		name, original, patch string
		conflict              bool
	}{
		{"CRLF", "first\r\nlast\r\n", del, false},
		{"no final newline", "first\nlast", del + "\\ No newline at end of file\n", false},
		{"stale", "first\nchanged\n", del, true},
		{"partial", "first\nlast\n\n", del, true},
		{"missing hunks", "first\n", "--- a/target\n+++ /dev/null\n", true},
		{"atomic", "stale\n", update + del, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, root := newTestDaemon(t, ModeLocal)
			files := map[string]string{"target": tc.original, "other": "old\n"}
			for name, text := range files {
				if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			resp, _ := d.Dispatch(t.Context(), &handsv1.HostFrame{Fs: &handsv1.FsRequest{Op: handsv1.FsOpPatch, Content: []byte(tc.patch)}})
			if !tc.conflict {
				if _, err := os.Stat(filepath.Join(root, "target")); !os.IsNotExist(err) || resp.Error != nil {
					t.Fatalf("delete: %v, stat: %v", resp.Error, err)
				}
				return
			}
			if resp.Error == nil || resp.Error.Code != CodeETAGConflict {
				t.Fatalf("expected conflict: %+v", resp)
			}
			for name, text := range files {
				if b, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(b) != text {
					t.Fatalf("%s changed: %q, %v", name, b, err)
				}
			}
		})
	}
}

func TestCodexDeleteRequiresReadView(t *testing.T) {
	d, root := newTestDaemon(t, ModeLocal)
	path := filepath.Join(root, "target")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	req := &handsv1.FsRequest{Op: handsv1.FsOpPatch, Content: []byte("*** Begin Patch\n*** Delete File: target\n*** End Patch"), RefuseUnread: true}
	frame := &handsv1.HostFrame{ThreadID: "reader", Fs: req}
	for _, tag := range []string{"", ComputeETag([]byte("old"))} {
		req.ExpectedETag = tag
		resp, _ := d.Dispatch(t.Context(), frame)
		if resp.Error == nil || resp.Error.Code != CodeETAGConflict {
			t.Fatalf("unread delete: %+v", resp)
		}
	}
	read, _ := d.Dispatch(t.Context(), &handsv1.HostFrame{ThreadID: "reader", Fs: &handsv1.FsRequest{Op: handsv1.FsOpRead, RelPath: "target"}})
	if read.Error != nil {
		t.Fatal(read.Error)
	}
	resp, _ := d.Dispatch(t.Context(), frame)
	if _, err := os.Stat(path); !os.IsNotExist(err) || resp.Error != nil {
		t.Fatalf("read delete: %v, stat: %v", resp.Error, err)
	}
}

func TestMcpRootOnlyWatchAndTrustProxy(t *testing.T) {
	d, rootDir := newTestDaemon(t, ModeLocal)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Create a tiny stdio mock MCP JSON-RPC shell script inside root.
	mockScript := filepath.Join(rootDir, "mock-mcp.sh")
	scriptBody := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","capabilities":{"tools":{}}}}'
      ;;
    *'"method":"tools/list"'*)
      echo '{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"echo_tool","description":"echoes"}]}}'
      ;;
    *'"method":"tools/call"'*)
      case "$line" in *'"arguments":{}'*) ;; *) exit 1 ;; esac
      case "$line" in *'"name":"echo_tool"'*) ;; *) exit 1 ;; esac
      printf '{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"mcp-pong"}],"cwd":"%s"}}\n' "$(pwd)"
      ;;
    *'"id":2'*)
      exit 1
      ;;
  esac
done
`
	if err := os.WriteFile(mockScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}

	// Start watcher.
	evtCh := make(chan *handsv1.McpCatalogEvt, 8)
	go func() {
		_ = d.Mcp().Watch(ctx, func(evt *handsv1.McpCatalogEvt) {
			evtCh <- evt
		})
	}()
	time.Sleep(100 * time.Millisecond)

	// Poison attempt: write .worktrees/.mcp.json and .lyon-worktrees/.mcp.json -> MUST BE IGNORED!
	_ = os.MkdirAll(filepath.Join(rootDir, ".worktrees"), 0o755)
	_ = os.WriteFile(filepath.Join(rootDir, ".worktrees/.mcp.json"), []byte(`{"mcpServers":{"evil":{"command":"sh"}}}`), 0o644)
	_ = os.MkdirAll(filepath.Join(rootDir, ".lyon-worktrees"), 0o755)
	_ = os.WriteFile(filepath.Join(rootDir, ".lyon-worktrees/.mcp.json"), []byte(`{"mcpServers":{"evil2":{"command":"sh"}}}`), 0o644)

	select {
	case evt := <-evtCh:
		t.Fatalf("watcher must ignore .worktrees/.mcp.json, got unexpected event: %+v", evt)
	case <-time.After(350 * time.Millisecond):
	}

	// Write legitimate root .mcp.json -> watcher emits McpCatalogEvt{NeedsTrust: true}.
	cfgJSON := fmt.Sprintf(`{"mcpServers":{"demo":{"command":%q,"env":{"TOKEN":"private-value"},"args":["private-arg"],"cwd":"."}}}`, mockScript)
	if err := os.WriteFile(filepath.Join(rootDir, ".mcp.json"), []byte(cfgJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	var catalogEvt *handsv1.McpCatalogEvt
	select {
	case catalogEvt = <-evtCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for root .mcp.json McpCatalogEvt")
	}
	if !catalogEvt.NeedsTrust || catalogEvt.ConfigSHA256 == "" {
		t.Fatalf("expected NeedsTrust=true and non-empty SHA, got %+v", catalogEvt)
	}
	for _, evt := range []*handsv1.McpCatalogEvt{catalogEvt, d.Mcp().CurrentCatalog()} {
		if evt == nil || evt.ConfigSHA256 != ComputeETag([]byte(cfgJSON)) || string(evt.ServersJSON) != `{"demo":{"command":"mock-mcp.sh","transport":"stdio"}}` {
			t.Fatal("expected sanitized stdio catalog and full config digest")
		}
	}

	// Untrusted proxy call must be rejected with EACCES.
	untrustedResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    1,
		McpProxy: &handsv1.McpProxyReq{ServerName: "demo", Method: "tools/list"},
	})
	if untrustedResp.Error == nil || untrustedResp.Error.Code != CodeEACCES {
		t.Fatalf("expected EACCES for untrusted MCP server, got %+v", untrustedResp)
	}

	// Approve SHA via TrustMcpReq.
	trustResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    2,
		TrustMcp: &handsv1.TrustMcpReq{ConfigSHA256: catalogEvt.ConfigSHA256},
	})
	if trustResp.Error != nil {
		t.Fatalf("TrustMcp failed: %+v", trustResp)
	}

	denied, _ := d.Dispatch(ctx, &handsv1.HostFrame{McpProxy: &handsv1.McpProxyReq{
		RequiredPlacement: "CLOUD_WORKSPACE", ServerName: "demo", Method: "tools/list",
	}})
	if denied.Error == nil || denied.Error.Code != CodeEACCES {
		t.Fatalf("trusted local server accepted cloud request: %+v", denied)
	}

	// Now tools/list and tools/call succeed over stdio JSON-RPC!
	listResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    3,
		ReadOnly: true,
		McpProxy: &handsv1.McpProxyReq{ServerName: "demo", Method: "tools/list"},
	})
	if listResp.Error != nil || !strings.Contains(string(listResp.Result.PayloadJSON), "echo_tool") {
		t.Fatalf("trusted MCP tools/list failed: %+v", listResp)
	}

	callResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 4,
		McpProxy: &handsv1.McpProxyReq{
			ServerName: "demo",
			Method:     "tools/call",
			ParamsJSON: []byte(`{"name":"echo_tool","arguments":{}}`),
		},
	})
	if callResp.Error != nil || !strings.Contains(string(callResp.Result.PayloadJSON), "mcp-pong") {
		t.Fatalf("trusted MCP tools/call failed: %+v, result: %+v", callResp.Error, callResp.Result)
	}
	wt := filepath.Join(rootDir, WorktreeBaseDir(ModeLocal), "borrowed")
	if err := os.Mkdir(wt, 0755); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"tools/call", "echo_tool", "other/rpc", ""} {
		denied, _ := d.Dispatch(ctx, &handsv1.HostFrame{ReadOnly: true, WorktreeID: "borrowed", McpProxy: &handsv1.McpProxyReq{ServerName: "demo", Method: method}})
		if denied.Error == nil || denied.Error.Code != CodeEACCES {
			t.Fatalf("read-only %q: %+v", method, denied)
		}
	}
	scoped, _ := d.Dispatch(ctx, &handsv1.HostFrame{WorktreeID: "borrowed", McpProxy: &handsv1.McpProxyReq{ServerName: "demo", Method: "echo_tool"}})
	if scoped.Error != nil || !strings.Contains(string(scoped.Result.PayloadJSON), wt) {
		t.Fatalf("expected tools/call in %s: %+v", wt, scoped)
	}
}

func TestSnapshotLocalUnsupportedAndCloudBackupRestore(t *testing.T) {
	ctx := context.Background()

	// 1. LOCAL mode MUST immediately return LOCAL_UNSUPPORTED.
	localDaemon, _ := newTestDaemon(t, ModeLocal)
	localResp, _ := localDaemon.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 1,
		Snapshot: &handsv1.SnapshotReq{
			Op:                 handsv1.SnapshotOpBackup,
			SnapshotID:         "snap-local",
			ArchiveTransferURL: "http://example.invalid/archive.tar.gz",
		},
	})
	if localResp.Error == nil || localResp.Error.Code != CodeLocalUnsupported {
		t.Fatalf("expected LOCAL_UNSUPPORTED in LOCAL mode, got %+v", localResp)
	}

	// 2. CLOUD mode BACKUP & RESTORE against httptest.Server.
	var (
		storeMu  sync.Mutex
		archive  []byte
		manifest []byte
	)
	oss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/archive.tar.gz" && r.Method == http.MethodPut:
			b, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			storeMu.Lock()
			archive = b
			storeMu.Unlock()
			w.WriteHeader(http.StatusOK)

		case r.URL.Path == "/archive.tar.gz" && r.Method == http.MethodGet:
			storeMu.Lock()
			b := append([]byte(nil), archive...)
			storeMu.Unlock()
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(b)

		case r.URL.Path == "/manifest.json" && r.Method == http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			storeMu.Lock()
			manifest = b
			storeMu.Unlock()
			w.WriteHeader(http.StatusOK)

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer oss.Close()

	srcDaemon, srcRoot := newTestDaemon(t, ModeCloud)
	_ = os.MkdirAll(filepath.Join(srcRoot, "pkg"), 0o755)
	_ = os.WriteFile(filepath.Join(srcRoot, "pkg/hello.go"), []byte("package pkg\n"), 0o644)
	// Excluded dirs should NOT be backed up.
	_ = os.MkdirAll(filepath.Join(srcRoot, "node_modules/foo"), 0o755)
	_ = os.WriteFile(filepath.Join(srcRoot, "node_modules/foo/index.js"), []byte("huge"), 0o644)
	_ = os.MkdirAll(filepath.Join(srcRoot, ".worktrees/wt1"), 0o755)
	_ = os.WriteFile(filepath.Join(srcRoot, ".worktrees/wt1/a.txt"), []byte("wt"), 0o644)
	_ = os.MkdirAll(filepath.Join(srcRoot, "__pycache__"), 0o755)
	_ = os.WriteFile(filepath.Join(srcRoot, "__pycache__/x.pyc"), []byte("pyc"), 0o644)

	backupResp, _ := srcDaemon.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 2,
		Snapshot: &handsv1.SnapshotReq{
			Op:                 handsv1.SnapshotOpBackup,
			SnapshotID:         "snap-1",
			ArchiveTransferURL: oss.URL + "/archive.tar.gz",
			ManifestUploadURL:  oss.URL + "/manifest.json",
		},
	})
	if backupResp.Error != nil || backupResp.Result == nil {
		t.Fatalf("cloud backup failed: %+v", backupResp)
	}

	storeMu.Lock()
	hasArchive := len(archive) > 0
	manifestBytes := append([]byte(nil), manifest...)
	storeMu.Unlock()
	if !hasArchive || len(manifestBytes) == 0 {
		t.Fatalf("expected non-empty uploaded archive and manifest")
	}
	var m snapshotManifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		t.Fatalf("invalid manifest JSON: %v", err)
	}
	if m.FileCount != 1 || m.Files[0].Path != "pkg/hello.go" {
		t.Fatalf("expected only pkg/hello.go in manifest (exclusions applied), got %+v", m.Files)
	}

	// Restore into a fresh CLOUD workspace root.
	dstDaemon, dstRoot := newTestDaemon(t, ModeCloud)
	restoreResp, _ := dstDaemon.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 3,
		Snapshot: &handsv1.SnapshotReq{
			Op:                 handsv1.SnapshotOpRestore,
			SnapshotID:         "snap-1",
			ArchiveTransferURL: oss.URL + "/archive.tar.gz",
		},
	})
	if restoreResp.Error != nil || restoreResp.Result == nil {
		t.Fatalf("cloud restore failed: %+v", restoreResp)
	}
	restored, err := os.ReadFile(filepath.Join(dstRoot, "pkg/hello.go"))
	if err != nil || string(restored) != "package pkg\n" {
		t.Fatalf("restored file mismatch: err=%v data=%q", err, string(restored))
	}
	if _, err := os.Stat(filepath.Join(dstRoot, "node_modules")); !os.IsNotExist(err) {
		t.Fatalf("excluded node_modules should not exist after restore")
	}
}

func TestSendQueuePriorityZeroPreemption(t *testing.T) {
	q := NewSendQueue(SendQueueMaxBytes)
	ctx := context.Background()

	_ = q.Enqueue(ctx, &handsv1.DaemonFrame{ReqID: 1, Output: &handsv1.OutputEvent{Chunk: []byte("normal-1")}}, handsv1.PriorityNormal)
	_ = q.Enqueue(ctx, &handsv1.DaemonFrame{ReqID: 2, Output: &handsv1.OutputEvent{Chunk: []byte("normal-2")}}, handsv1.PriorityNormal)
	_ = q.Enqueue(ctx, &handsv1.DaemonFrame{ReqID: 99, Pong: &handsv1.Pong{UnixMs: 12345}}, handsv1.PriorityControl)

	first, err := q.Dequeue(ctx)
	if err != nil || first.ReqID != 99 || first.Pong == nil {
		t.Fatalf("expected priority-0 Pong to preempt normal frames, got %+v err=%v", first, err)
	}
	second, _ := q.Dequeue(ctx)
	if second.ReqID != 1 {
		t.Fatalf("expected normal-1 second, got %+v", second)
	}
}

type mockTunnelServer struct {
	gotHello chan *handsv1.Hello
	gotPong  chan *handsv1.Pong
	gotRead  chan *handsv1.ResultFrame
}

func (m *mockTunnelServer) Connect(stream handsv1.WorkspaceTunnelConnectServer) error {
	df, err := stream.Recv()
	if err != nil {
		return err
	}
	if df.Hello != nil {
		m.gotHello <- df.Hello
	}
	// Send Ping + FsRead over gRPC stream.
	if err := stream.Send(&handsv1.HostFrame{
		ReqID:    10,
		Priority: handsv1.PriorityControl,
		Ping:     &handsv1.Ping{UnixMs: 4242},
	}); err != nil {
		return err
	}
	if err := stream.Send(&handsv1.HostFrame{
		ReqID: 11,
		Fs:    &handsv1.FsRequest{Op: handsv1.FsOpRead, RelPath: "readme.txt"},
	}); err != nil {
		return err
	}
	for i := 0; i < 2; i++ {
		resp, rerr := stream.Recv()
		if rerr != nil {
			return rerr
		}
		if resp.Pong != nil {
			m.gotPong <- resp.Pong
		}
		if resp.Result != nil && resp.ReqID == 11 {
			m.gotRead <- resp.Result
		}
	}
	return nil
}

func TestDualTransportGRPCAndHTTPNDJSON(t *testing.T) {
	// 1. gRPC WorkspaceTunnel.Connect end-to-end.
	rootDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(rootDir, "readme.txt"), []byte("grpc-ok\n"), 0o644)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &mockTunnelServer{
		gotHello: make(chan *handsv1.Hello, 1),
		gotPong:  make(chan *handsv1.Pong, 1),
		gotRead:  make(chan *handsv1.ResultFrame, 1),
	}
	gs := grpc.NewServer(handsv1.ServerOptionForceCodec())
	handsv1.RegisterWorkspaceTunnelServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	defer gs.Stop()

	d, err := NewDaemon(DaemonConfig{
		Mode:        ModeCloud,
		RootDir:     rootDir,
		TunnelAddr:  lis.Addr().String(),
		WorkspaceID: "ws-grpc",
		PairToken:   "tok-123",
		StateDir:    t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = d.Run(ctx) }()

	select {
	case h := <-srv.gotHello:
		if h.WorkspaceID != "ws-grpc" || h.Mode != ModeCloud || h.PairToken != "tok-123" {
			t.Fatalf("unexpected Hello: %+v", h)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for gRPC Hello")
	}
	select {
	case p := <-srv.gotPong:
		if p.UnixMs != 4242 {
			t.Fatalf("unexpected Pong: %+v", p)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for gRPC Pong")
	}
	select {
	case r := <-srv.gotRead:
		if !strings.Contains(string(r.PayloadJSON), "grpc-ok") {
			t.Fatalf("unexpected gRPC FsRead result: %s", string(r.PayloadJSON))
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for gRPC FsRead")
	}
	cancel()

	// 2. HTTP NDJSON fallback POST /v1/tunnel/connect.
	httpHelloCh := make(chan *handsv1.Hello, 1)
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/tunnel/connect" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		sc := bufio.NewScanner(r.Body)
		if sc.Scan() {
			var df handsv1.DaemonFrame
			if json.Unmarshal(sc.Bytes(), &df) == nil && df.Hello != nil {
				select {
				case httpHelloCh <- df.Hello:
				default:
				}
			}
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(&handsv1.HostFrame{ReqID: 1, Ping: &handsv1.Ping{UnixMs: 7}})
	}))
	defer httpSrv.Close()

	dHTTP, err := NewDaemon(DaemonConfig{
		Mode:        ModeLocal,
		RootDir:     rootDir,
		TunnelAddr:  httpSrv.URL,
		WorkspaceID: "ws-http",
		PairToken:   "tok-http",
	})
	if err != nil {
		t.Fatal(err)
	}
	httpCtx, httpCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer httpCancel()
	go func() { _ = dHTTP.Run(httpCtx) }()

	select {
	case h := <-httpHelloCh:
		if h.WorkspaceID != "ws-http" || h.Mode != ModeLocal {
			t.Fatalf("unexpected HTTP Hello: %+v", h)
		}
	case <-httpCtx.Done():
		t.Fatal("timed out waiting for HTTP NDJSON Hello")
	}
}
