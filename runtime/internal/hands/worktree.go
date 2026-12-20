package hands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

func (d *Daemon) handleWorktree(ctx context.Context, frame *handsv1.HostFrame) (*handsv1.ResultFrame, error) {
	req := frame.Worktree
	if req == nil {
		return nil, newHandsError(CodeInvalidArg, "missing worktree request", nil)
	}

	// Serialize all worktree & git metadata operations under "__git_meta__".
	unlock := d.mutQueue.Lock(GitMetaLockKey)
	defer unlock()

	if !hasGitMetadata(d.rootDir) {
		return nil, newHandsError(CodeNotGitRepo, "workspace root is not a git repository", nil)
	}

	switch req.Op {
	case handsv1.WorktreeOpCreate:
		return d.worktreeCreate(ctx, req)
	case handsv1.WorktreeOpDiff:
		return d.worktreeDiff(ctx, req)
	case handsv1.WorktreeOpApplyPatch:
		return d.worktreeApplyPatch(ctx, frame, req)
	case handsv1.WorktreeOpRemove:
		return d.worktreeRemove(ctx, req)
	default:
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("unsupported worktree op: %q", req.Op), nil)
	}
}

func hasGitMetadata(rootDir string) bool {
	_, err := os.Stat(filepath.Join(rootDir, ".git"))
	return err == nil
}

func (d *Daemon) worktreeDir(id string) (rel string, abs string, err error) {
	if err := ValidateWorktreeID(id); err != nil {
		return "", "", err
	}
	base := WorktreeBaseDir(d.mode)
	rel = path.Join(base, id)
	abs = filepath.Join(d.rootDir, filepath.FromSlash(rel))
	return rel, abs, nil
}

func (d *Daemon) worktreeCreate(ctx context.Context, req *handsv1.WorktreeReq) (*handsv1.ResultFrame, error) {
	rel, wtAbs, err := d.worktreeDir(req.WorktreeID)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(wtAbs), 0o755); err != nil {
		return nil, newHandsError(CodeInternal, "create worktree base dir", err)
	}

	baseRef := strings.TrimSpace(req.BaseRef)
	if baseRef == "" {
		baseRef = "HEAD"
	}

	out, err := runGit(ctx, d.rootDir, "worktree", "add", "-d", wtAbs, baseRef)
	if err != nil {
		return nil, newHandsError(CodeInternal, fmt.Sprintf("git worktree add failed: %s", strings.TrimSpace(out)), err)
	}

	payload, _ := json.Marshal(map[string]any{
		"worktree_id": req.WorktreeID,
		"rel_path":    rel,
		"base_ref":    baseRef,
	})
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: payload,
	}, nil
}

func (d *Daemon) worktreeDiff(ctx context.Context, req *handsv1.WorktreeReq) (*handsv1.ResultFrame, error) {
	_, wtAbs, err := d.worktreeDir(req.WorktreeID)
	if err != nil {
		return nil, err
	}
	if _, serr := os.Stat(wtAbs); serr != nil {
		if os.IsNotExist(serr) {
			return nil, newHandsError(CodeENOENT, fmt.Sprintf("worktree %q does not exist", req.WorktreeID), serr)
		}
		return nil, newHandsError(CodeEACCES, "stat worktree", serr)
	}

	diffOut, err := runGit(ctx, wtAbs, "diff", "HEAD")
	if err != nil {
		return nil, newHandsError(CodeInternal, fmt.Sprintf("git diff HEAD failed: %s", strings.TrimSpace(diffOut)), err)
	}

	untrackedOut, err := runGit(ctx, wtAbs, "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return nil, newHandsError(CodeInternal, fmt.Sprintf("git ls-files failed: %s", strings.TrimSpace(untrackedOut)), err)
	}
	var untracked []string
	for _, line := range strings.Split(strings.TrimSpace(untrackedOut), "\n") {
		if line != "" {
			untracked = append(untracked, line)
		}
	}

	payload, _ := json.Marshal(map[string]any{
		"worktree_id": req.WorktreeID,
		"diff":        diffOut,
		"untracked":   untracked,
	})
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: payload,
	}, nil
}

func (d *Daemon) worktreeApplyPatch(ctx context.Context, frame *handsv1.HostFrame, req *handsv1.WorktreeReq) (*handsv1.ResultFrame, error) {
	if len(bytes.TrimSpace(req.PatchBytes)) == 0 {
		payload, _ := json.Marshal(map[string]any{"applied": false, "empty": true})
		return &handsv1.ResultFrame{Status: "COMPLETED", PayloadJSON: payload}, nil
	}

	// Support Codex patch format via os.Root patcher or standard git diff via `git apply`.
	if strings.Contains(string(req.PatchBytes), "*** Begin Patch") {
		root, _, err := openScope(d.rootDir, d.mode, "")
		if err != nil {
			return nil, err
		}
		defer root.Close()
		subFrame := *frame
		subFrame.WorktreeID = ""
		return d.handleFsPatch(root, &subFrame, &handsv1.FsRequest{
			Op:      handsv1.FsOpPatch,
			Content: req.PatchBytes,
		})
	}

	cmd := exec.CommandContext(ctx, "git", "-C", d.rootDir, "apply", "--whitespace=nowarn", "-")
	cmd.Stdin = bytes.NewReader(req.PatchBytes)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, newHandsError(CodeETAGConflict, fmt.Sprintf("git apply failed: %s", strings.TrimSpace(string(out))), err)
	}

	payload, _ := json.Marshal(map[string]any{
		"applied": true,
		"bytes":   len(req.PatchBytes),
	})
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: payload,
	}, nil
}

func (d *Daemon) worktreeRemove(ctx context.Context, req *handsv1.WorktreeReq) (*handsv1.ResultFrame, error) {
	_, wtAbs, err := d.worktreeDir(req.WorktreeID)
	if err != nil {
		return nil, err
	}

	out, err := runGit(ctx, d.rootDir, "worktree", "remove", "--force", wtAbs)
	if err != nil {
		return nil, newHandsError(CodeInternal, fmt.Sprintf("git worktree remove failed: %s", strings.TrimSpace(out)), err)
	}
	_, _ = runGit(ctx, d.rootDir, "worktree", "prune")

	payload, _ := json.Marshal(map[string]any{
		"worktree_id": req.WorktreeID,
		"removed":     true,
	})
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: payload,
	}, nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
