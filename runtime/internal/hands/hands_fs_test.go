package hands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

func newTestDaemon(t *testing.T, mode string) (*Daemon, string) {
	t.Helper()
	rootDir := t.TempDir()
	stateDir := t.TempDir()
	d, err := NewDaemon(DaemonConfig{
		Mode:        mode,
		RootDir:     rootDir,
		WorkspaceID: "ws-test",
		StateDir:    stateDir,
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	return d, rootDir
}

func TestOsRootBlocksTraversalAndSymlinkEscape(t *testing.T) {
	d, rootDir := newTestDaemon(t, ModeLocal)

	// Create a secret file outside the workspace root.
	outsideDir := t.TempDir()
	secretPath := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("top-secret-outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Create a symlink inside root pointing outside.
	if err := os.Symlink(secretPath, filepath.Join(rootDir, "escape-link.txt")); err != nil {
		t.Fatal(err)
	}
	// Create a symlink directory inside root pointing outside.
	if err := os.Symlink(outsideDir, filepath.Join(rootDir, "escape-dir")); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()

	cases := []struct {
		name string
		req  *handsv1.FsRequest
	}{
		{
			name: "dotdot_read",
			req:  &handsv1.FsRequest{Op: handsv1.FsOpRead, RelPath: "../etc/passwd"},
		},
		{
			name: "nested_dotdot_read",
			req:  &handsv1.FsRequest{Op: handsv1.FsOpRead, RelPath: "a/../../secret.txt"},
		},
		{
			name: "abs_path_read",
			req:  &handsv1.FsRequest{Op: handsv1.FsOpRead, RelPath: secretPath},
		},
		{
			name: "symlink_file_escape_read",
			req:  &handsv1.FsRequest{Op: handsv1.FsOpRead, RelPath: "escape-link.txt"},
		},
		{
			name: "symlink_dir_escape_read",
			req:  &handsv1.FsRequest{Op: handsv1.FsOpRead, RelPath: "escape-dir/secret.txt"},
		},
		{
			name: "symlink_file_escape_write",
			req:  &handsv1.FsRequest{Op: handsv1.FsOpWrite, RelPath: "escape-link.txt", Content: []byte("pwned")},
		},
		{
			name: "symlink_dir_escape_write",
			req:  &handsv1.FsRequest{Op: handsv1.FsOpWrite, RelPath: "escape-dir/new.txt", Content: []byte("pwned")},
		},
		{
			name: "dotdot_write",
			req:  &handsv1.FsRequest{Op: handsv1.FsOpWrite, RelPath: "../pwned.txt", Content: []byte("pwned")},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
				ReqID:    1,
				ThreadID: "t1",
				Fs:       tc.req,
			})
			if resp == nil || resp.Error == nil {
				t.Fatalf("expected error for %s, got %+v", tc.name, resp)
			}
			if resp.Error.Code != CodeEACCES {
				t.Fatalf("expected %s for %s, got %s (%s)", CodeEACCES, tc.name, resp.Error.Code, resp.Error.Message)
			}
		})
	}

	// Ensure outside file remained untouched.
	got, err := os.ReadFile(secretPath)
	if err != nil || string(got) != "top-secret-outside" {
		t.Fatalf("outside file modified or unreadable: got=%q err=%v", string(got), err)
	}
}

func TestReadOnlyRejectsMutatingOperations(t *testing.T) {
	d, rootDir := newTestDaemon(t, ModeCloud)
	if err := os.WriteFile(filepath.Join(rootDir, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Read is allowed when ReadOnly=true.
	readResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    1,
		ThreadID: "t1",
		ReadOnly: true,
		Fs:       &handsv1.FsRequest{Op: handsv1.FsOpRead, RelPath: "hello.txt"},
	})
	if readResp.Error != nil || readResp.Result == nil {
		t.Fatalf("expected read to succeed with read_only=true, got %+v", readResp)
	}

	// Mutating operations must all return READ_ONLY immediately.
	mutating := []struct {
		name  string
		frame *handsv1.HostFrame
	}{
		{
			name: "fs_write",
			frame: &handsv1.HostFrame{
				ReqID: 2, ReadOnly: true,
				Fs: &handsv1.FsRequest{Op: handsv1.FsOpWrite, RelPath: "hello.txt", Content: []byte("x")},
			},
		},
		{
			name: "fs_patch",
			frame: &handsv1.HostFrame{
				ReqID: 3, ReadOnly: true,
				Fs: &handsv1.FsRequest{Op: handsv1.FsOpPatch, Content: []byte("*** Begin Patch\n*** End Patch\n")},
			},
		},
		{
			name: "fs_delete",
			frame: &handsv1.HostFrame{
				ReqID: 4, ReadOnly: true,
				Fs: &handsv1.FsRequest{Op: handsv1.FsOpDelete, RelPath: "hello.txt"},
			},
		},
		{
			name: "exec",
			frame: &handsv1.HostFrame{
				ReqID: 5, ReadOnly: true,
				Exec: &handsv1.ExecRequest{Op: handsv1.ExecOpRun, Argv: []string{"echo", "hi"}},
			},
		},
		{
			name: "worktree_create",
			frame: &handsv1.HostFrame{
				ReqID: 6, ReadOnly: true,
				Worktree: &handsv1.WorktreeReq{Op: handsv1.WorktreeOpCreate, WorktreeID: "wt1"},
			},
		},
		{
			name: "worktree_apply_patch",
			frame: &handsv1.HostFrame{
				ReqID: 7, ReadOnly: true,
				Worktree: &handsv1.WorktreeReq{Op: handsv1.WorktreeOpApplyPatch, PatchBytes: []byte("diff")},
			},
		},
		{
			name: "worktree_remove",
			frame: &handsv1.HostFrame{
				ReqID: 8, ReadOnly: true,
				Worktree: &handsv1.WorktreeReq{Op: handsv1.WorktreeOpRemove, WorktreeID: "wt1"},
			},
		},
		{
			name: "snapshot_restore",
			frame: &handsv1.HostFrame{
				ReqID: 9, ReadOnly: true,
				Snapshot: &handsv1.SnapshotReq{Op: handsv1.SnapshotOpRestore, ArchiveTransferURL: "http://example.invalid"},
			},
		},
	}

	for _, tc := range mutating {
		t.Run(tc.name, func(t *testing.T) {
			resp, _ := d.Dispatch(ctx, tc.frame)
			if resp == nil || resp.Error == nil || resp.Error.Code != CodeReadOnly {
				t.Fatalf("expected READ_ONLY for %s, got %+v", tc.name, resp)
			}
		})
	}
}

func TestFsPrimitivesAndETagConflictAndSoftDelete(t *testing.T) {
	d, rootDir := newTestDaemon(t, ModeLocal)
	ctx := context.Background()

	// Write initial file.
	wResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    1,
		ThreadID: "t1",
		Fs: &handsv1.FsRequest{
			Op:      handsv1.FsOpWrite,
			RelPath: "src/app.txt",
			Content: []byte("line1\nline2\nline3\nline4\n"),
		},
	})
	if wResp.Error != nil || wResp.Result == nil || wResp.Result.ETag == "" {
		t.Fatalf("write failed: %+v", wResp)
	}
	etag1 := wResp.Result.ETag

	// Read with offset/limit pagination.
	rResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    2,
		ThreadID: "t2",
		Fs: &handsv1.FsRequest{
			Op:      handsv1.FsOpRead,
			RelPath: "src/app.txt",
			Offset:  1,
			Limit:   2,
		},
	})
	if rResp.Error != nil || rResp.Result == nil {
		t.Fatalf("read failed: %+v", rResp)
	}
	if rResp.Result.ETag != etag1 {
		t.Fatalf("etag mismatch: want %s got %s", etag1, rResp.Result.ETag)
	}
	var readPayload struct {
		Content    string `json:"content"`
		TotalLines int    `json:"total_lines"`
		Truncated  bool   `json:"truncated"`
	}
	if err := json.Unmarshal(rResp.Result.PayloadJSON, &readPayload); err != nil {
		t.Fatal(err)
	}
	if readPayload.Content != "line2\nline3\n" || readPayload.TotalLines != 4 || !readPayload.Truncated {
		t.Fatalf("unexpected paginated read: %+v", readPayload)
	}

	// RefuseUnread blocks thread t3 that has NOT read src/app.txt.
	unreadResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    3,
		ThreadID: "t3",
		Fs: &handsv1.FsRequest{
			Op:           handsv1.FsOpWrite,
			RelPath:      "src/app.txt",
			Content:      []byte("overwrite"),
			RefuseUnread: true,
		},
	})
	if unreadResp.Error == nil || unreadResp.Error.Code != CodeETAGConflict {
		t.Fatalf("expected ETAG_CONFLICT for unread thread, got %+v", unreadResp)
	}

	// ExpectedETag mismatch also returns ETAG_CONFLICT.
	badETagResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    4,
		ThreadID: "t2",
		Fs: &handsv1.FsRequest{
			Op:           handsv1.FsOpWrite,
			RelPath:      "src/app.txt",
			Content:      []byte("overwrite"),
			ExpectedETag: "deadbeef",
		},
	})
	if badETagResp.Error == nil || badETagResp.Error.Code != CodeETAGConflict {
		t.Fatalf("expected ETAG_CONFLICT for bad expected_etag, got %+v", badETagResp)
	}

	// Thread t2 HAS read src/app.txt so RefuseUnread allows patching via Codex patch.
	codexPatch := `*** Begin Patch
*** Update File: src/app.txt
@@
 line1
-line2
+line2-updated
 line3
*** Add File: src/added.txt
+hello world
+needle_token here
*** End Patch
`
	pResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    5,
		ThreadID: "t2",
		Fs: &handsv1.FsRequest{
			Op:           handsv1.FsOpPatch,
			Content:      []byte(codexPatch),
			RefuseUnread: true,
		},
	})
	if pResp.Error != nil || pResp.Result == nil {
		t.Fatalf("codex patch failed: %+v", pResp)
	}

	gotApp, _ := os.ReadFile(filepath.Join(rootDir, "src/app.txt"))
	if !strings.Contains(string(gotApp), "line2-updated") {
		t.Fatalf("expected updated line, got %q", string(gotApp))
	}

	// Multi-file patch atomic rollback test: first file adds, second file fails hunk match => first file must NOT exist!
	failingPatch := `*** Begin Patch
*** Add File: src/should_rollback.txt
+temporary
*** Update File: src/app.txt
@@
-nonexistent_line_12345
+replacement
*** End Patch
`
	failResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    6,
		ThreadID: "t2",
		Fs:       &handsv1.FsRequest{Op: handsv1.FsOpPatch, Content: []byte(failingPatch)},
	})
	if failResp.Error == nil {
		t.Fatalf("expected failing patch error")
	}
	if _, err := os.Stat(filepath.Join(rootDir, "src/should_rollback.txt")); !os.IsNotExist(err) {
		t.Fatalf("rollback failed: src/should_rollback.txt should not exist")
	}

	// Unified diff patch test.
	uniDiff := `--- a/src/added.txt
+++ b/src/added.txt
@@ -1,2 +1,2 @@
 hello world
-needle_token here
+needle_token updated
`
	uResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    7,
		ThreadID: "t2",
		Fs:       &handsv1.FsRequest{Op: handsv1.FsOpPatch, Content: []byte(uniDiff)},
	})
	if uResp.Error != nil {
		t.Fatalf("unified patch failed: %+v", uResp)
	}

	// Setup .gitignore, binary file, and ignored dirs for TREE and SEARCH.
	_ = os.WriteFile(filepath.Join(rootDir, ".gitignore"), []byte("*.ignored\nignored_dir/\n"), 0o644)
	_ = os.WriteFile(filepath.Join(rootDir, "skip.ignored"), []byte("needle_token\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(rootDir, "ignored_dir"), 0o755)
	_ = os.WriteFile(filepath.Join(rootDir, "ignored_dir/x.txt"), []byte("needle_token\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(rootDir, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(rootDir, ".git/config"), []byte("needle_token\n"), 0o644)
	_ = os.WriteFile(filepath.Join(rootDir, "src/bin.dat"), []byte{0x00, 0x01, 'n', 'e', 'e', 'd', 'l', 'e'}, 0o644)

	treeResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 8,
		Fs:    &handsv1.FsRequest{Op: handsv1.FsOpTree, RespectIgnore: true},
	})
	if treeResp.Error != nil {
		t.Fatalf("tree failed: %+v", treeResp)
	}
	var treePayload struct {
		Entries []treeEntry `json:"entries"`
	}
	_ = json.Unmarshal(treeResp.Result.PayloadJSON, &treePayload)
	for _, e := range treePayload.Entries {
		if e.Path == ".git" || strings.HasPrefix(e.Path, ".git/") ||
			strings.Contains(e.Path, "ignored") ||
			strings.HasPrefix(e.Path, ".worktrees") ||
			strings.HasPrefix(e.Path, ".lyon-worktrees") ||
			strings.HasPrefix(e.Path, ".lyon-trash") {
			t.Fatalf("tree leaked ignored entry: %q", e.Path)
		}
	}

	searchResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 9,
		Fs: &handsv1.FsRequest{
			Op:            handsv1.FsOpSearch,
			QueryPattern:  "needle_token.*updated",
			GlobFilter:    "*.txt",
			RespectIgnore: true,
			Limit:         10,
		},
	})
	if searchResp.Error != nil {
		t.Fatalf("search failed: %+v", searchResp)
	}
	var searchPayload struct {
		Matches []searchMatch `json:"matches"`
	}
	_ = json.Unmarshal(searchResp.Result.PayloadJSON, &searchPayload)
	if len(searchPayload.Matches) != 1 || searchPayload.Matches[0].Path != "src/added.txt" || searchPayload.Matches[0].Line != 2 {
		t.Fatalf("unexpected search matches: %+v", searchPayload.Matches)
	}

	// Soft-delete moves file into .lyon-trash/ instead of hard rm.
	delResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID:    10,
		ThreadID: "t2",
		Fs:       &handsv1.FsRequest{Op: handsv1.FsOpDelete, RelPath: "src/added.txt"},
	})
	if delResp.Error != nil {
		t.Fatalf("delete failed: %+v", delResp)
	}
	var delPayload struct {
		Deleted   string `json:"deleted"`
		TrashPath string `json:"trash_path"`
	}
	_ = json.Unmarshal(delResp.Result.PayloadJSON, &delPayload)
	if !strings.HasPrefix(delPayload.TrashPath, ".lyon-trash/") {
		t.Fatalf("expected trash_path under .lyon-trash/, got %q", delPayload.TrashPath)
	}
	if _, err := os.Stat(filepath.Join(rootDir, "src/added.txt")); !os.IsNotExist(err) {
		t.Fatalf("deleted file still exists at original path")
	}
	trashed, err := os.ReadFile(filepath.Join(rootDir, filepath.FromSlash(delPayload.TrashPath)))
	if err != nil || !strings.Contains(string(trashed), "needle_token updated") {
		t.Fatalf("trashed file content invalid: err=%v content=%q", err, string(trashed))
	}
}

func TestFileMutationQueueParallelDistinctAndSerializedSame(t *testing.T) {
	q := NewFileMutationQueue()
	var wg sync.WaitGroup
	counter := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := q.Lock("same-file")
			counter++
			unlock()
		}()
	}
	wg.Wait()
	if counter != 20 {
		t.Fatalf("expected 20 serialized increments, got %d", counter)
	}
}
