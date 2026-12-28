package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// resolveWorkspaceForArgs resolves AUTO (prefer LOCAL if RUNNING, else CLOUD), explicit LOCAL, or explicit CLOUD.
func (b *Brain) resolveWorkspaceForArgs(ctx context.Context, userID, sessionID string, argsJSON json.RawMessage) (*seams.Workspace, error) {
	var pref struct {
		Workspace string `json:"workspace"`
	}
	_ = json.Unmarshal(argsJSON, &pref)
	mode := strings.ToUpper(strings.TrimSpace(pref.Workspace))
	var target string
	if tc := getToolExecCtx(ctx); tc != nil && tc.turn != nil {
		target = tc.turn.TargetWorkspaceID
		if mode != "LOCAL" && mode != "CLOUD" {
			if target != "" {
				return b.Repo.GetWorkspace(ctx, userID, target)
			}
			mode = tc.turn.ExecutionHint
		}
	}

	sess, err := b.Repo.GetSession(ctx, userID, sessionID)
	if err != nil {
		return nil, err
	}

	var defaultWS *seams.Workspace
	if sess.DefaultWorkspaceID != "" {
		defaultWS, err = b.Repo.GetWorkspace(ctx, userID, sess.DefaultWorkspaceID)
		if err != nil && !errors.Is(err, seams.ErrNotFound) {
			return nil, err
		}
	}
	if defaultWS != nil && defaultWS.ExecutionKind == "LOCAL" {
		if mode == "LOCAL" || (mode != "CLOUD" && (defaultWS.Status == "RUNNING" || defaultWS.Status == "ONLINE")) {
			return defaultWS, nil
		}
	}
	if mode != "LOCAL" {
		lookupCloud := func(id string) (*seams.Workspace, error) {
			if id == "" {
				return nil, nil
			}
			if defaultWS != nil && id == defaultWS.WorkspaceID && defaultWS.ExecutionKind == "CLOUD" {
				return defaultWS, nil
			}
			ws, err := b.Repo.GetWorkspace(ctx, userID, id)
			if errors.Is(err, seams.ErrNotFound) || (ws != nil && ws.ExecutionKind != "CLOUD") {
				return nil, nil
			}
			return ws, err
		}
		if ws, err := lookupCloud(sess.CloudWorkspaceID); ws != nil || err != nil {
			return ws, err
		}
		computer, err := b.Repo.GetUserComputer(ctx, userID)
		if err != nil && !errors.Is(err, seams.ErrNotFound) {
			return nil, err
		}
		if computer != nil {
			if ws, err := lookupCloud(computer.CloudWorkspaceID); ws != nil || err != nil {
				return ws, err
			}
		}
		if defaultWS != nil && (mode != "CLOUD" || defaultWS.ExecutionKind == "CLOUD") {
			return defaultWS, nil
		}
	}
	// Legacy single-workspace turns can have a pinned target but no cloud binding.
	if mode == "CLOUD" && target != "" {
		return b.Repo.GetWorkspace(ctx, userID, target)
	}
	return nil, seams.ErrWorkspaceOffline
}

func (b *Brain) resolveThreadMount(ctx context.Context, wsID, threadID string) (worktreeID string, readOnly bool) {
	if wsID == "" || threadID == "" {
		return "", false
	}
	mounts, err := b.Repo.ListActiveWorkspaceMounts(ctx, wsID)
	if err != nil {
		return "", false
	}
	for _, m := range mounts {
		if m.ThreadID == threadID && m.Status == "ACTIVE" {
			switch m.MountMode {
			case "BORROWED_RO":
				return "", true
			case "BORROWED_WORKTREE":
				wt := strings.TrimPrefix(m.WorktreeRelPath, ".worktrees/")
				if wt == "" {
					wt = m.MountID
				}
				return wt, false
			}
		}
	}
	return "", false
}

func (b *Brain) execWorkspaceTool(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	if b.ExecHost == nil || req.WorkspaceID == "" {
		return workspaceOfflineNotDispatchedResponse(), nil
	}

	tc := getToolExecCtx(ctx)
	worktreeID, readOnly := b.resolveThreadMount(ctx, req.WorkspaceID, req.ThreadID)
	if (req.ThreadKind == "SWARM_WORKER" || (tc != nil && tc.thread != nil && tc.thread.Kind == "SWARM_WORKER")) && !readOnly && worktreeID == "" {
		return nil, errors.New("SWARM_WORKER: missing or inaccessible active workspace_mount")
	}
	if readOnly && (req.ToolName == "fs_write" || req.ToolName == "apply_patch") {
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "READ_ONLY_MOUNT",
			Output:    "READ_ONLY_MOUNT: cannot mutate files on a BORROWED_RO workspace mount",
		}, nil
	}

	var epoch int64
	if req.LeaseGuard != nil {
		epoch = req.LeaseGuard.LeaseEpoch
	}
	frame := &handsv1.HostFrame{
		StepID:      req.StepID,
		Priority:    handsv1.PriorityNormal,
		ThreadID:    req.ThreadID,
		LeaseEpoch:  epoch,
		WorktreeID:  worktreeID,
		ReadOnly:    readOnly,
		WorkspaceID: req.WorkspaceID,
	}

	switch req.ToolName {
	case "fs_read":
		var a struct {
			Path   string `json:"path"`
			Offset int64  `json:"offset"`
			Limit  int32  `json:"limit"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &a)
		frame.Fs = &handsv1.FsRequest{Op: handsv1.FsOpRead, RelPath: a.Path, Offset: a.Offset, Limit: a.Limit}
	case "fs_tree":
		var a struct {
			Path  string `json:"path"`
			Glob  string `json:"glob"`
			Limit int32  `json:"limit"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &a)
		frame.Fs = &handsv1.FsRequest{Op: handsv1.FsOpTree, RelPath: a.Path, GlobFilter: a.Glob, Limit: a.Limit, RespectIgnore: true}
	case "fs_search":
		var a struct {
			Pattern string `json:"pattern"`
			Query   string `json:"query"`
			Glob    string `json:"glob"`
			Path    string `json:"path"`
			Limit   int32  `json:"limit"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &a)
		pat := a.Pattern
		if pat == "" {
			pat = a.Query
		}
		if pat == "" {
			return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: pattern is required for fs_search"}, nil
		}
		frame.Fs = &handsv1.FsRequest{Op: handsv1.FsOpSearch, RelPath: a.Path, QueryPattern: pat, GlobFilter: a.Glob, Limit: a.Limit, RespectIgnore: true}
	case "fs_write":
		var a struct {
			Path         string `json:"path"`
			Content      string `json:"content"`
			ExpectedETag string `json:"expected_etag"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &a)
		frame.Fs = &handsv1.FsRequest{Op: handsv1.FsOpWrite, RelPath: a.Path, Content: []byte(a.Content), ExpectedETag: a.ExpectedETag}
	case "apply_patch":
		var a struct {
			Patch string `json:"patch"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &a)
		frame.Fs = &handsv1.FsRequest{Op: handsv1.FsOpPatch, RefuseUnread: true, Content: []byte(a.Patch)}
	case "exec":
		var a struct {
			Command    string   `json:"command"`
			Argv       []string `json:"argv"`
			Cwd        string   `json:"cwd"`
			KeepPty    bool     `json:"keep_pty"`
			TimeoutSec uint32   `json:"timeout_sec"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &a)
		argv := a.Argv
		if len(argv) == 0 && strings.TrimSpace(a.Command) != "" {
			argv = []string{"sh", "-c", a.Command}
		}
		if len(argv) == 0 {
			return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: command or argv is required for exec"}, nil
		}
		frame.Exec = &handsv1.ExecRequest{
			Op:         handsv1.ExecOpRun,
			Argv:       argv,
			CwdRel:     a.Cwd,
			KeepPty:    a.KeepPty,
			TimeoutSec: a.TimeoutSec,
		}
		stepApproved := tc != nil && tc.approvedSteps[req.StepID] != ""
		if !stepApproved {
			if pe, ok := b.Policy.(*PolicyEngine); ok {
				stepApproved = pe.hasSessionAlwaysAllow(ctx, req.UserID, req.SessionID, "exec")
			}
		}
		if stepApproved {
			frame.ApprovalID = "apr_" + req.StepID
			frame.ActionSHA = computeExecActionSHA(argv, a.Cwd)
		}
	}

	if tc != nil && tc.activeRun != nil {
		tc.activeRun.InFlight.Store(req.StepID, req.WorkspaceID)
		defer tc.activeRun.InFlight.Delete(req.StepID)
	}

	res, err := b.ExecHost.Call(ctx, req.WorkspaceID, frame)
	// A daemon result or an in-flight read failure can also carry WORKSPACE_OFFLINE.
	if tc != nil {
		tc.dispatched = !errors.Is(err, seams.ErrWorkspaceOfflinePreDispatch)
	}
	if err != nil {
		if errors.Is(err, seams.ErrWorkspaceOfflinePreDispatch) {
			return workspaceOfflineNotDispatchedResponse(), nil
		}
		if req.Idempotent && errors.Is(err, seams.ErrWorkspaceOffline) {
			return workspaceOfflineResponse(), nil
		}
		if !req.Idempotent && ambiguousHostFailure(ctx, err) {
			// Any transport/offline/timeout error after PENDING on a non-idempotent step
			// yields UNKNOWN so it is NEVER blindly re-executed (D5 / Invariant I4).
			return nil, fmt.Errorf("%w: %v", middleware.ErrStepOutcomeUnknown, err)
		}
		return nil, err
	}
	if res == nil {
		return &middleware.ToolResp{Output: "ok"}, nil
	}

	out := formatDaemonResult(res)
	if res.ErrorCode != "" || res.Status == "FAILED" || res.ExitCode != 0 {
		code := res.ErrorCode
		if code == "" {
			code = "EXEC_FAILED"
		}
		return &middleware.ToolResp{
			IsError:    true,
			ErrorCode:  code,
			Output:     out,
			Data:       res.PayloadJSON,
			ArtifactID: res.ArtifactID,
		}, nil
	}
	return &middleware.ToolResp{
		Output:     out,
		Data:       res.PayloadJSON,
		ArtifactID: res.ArtifactID,
	}, nil
}

// computeExecActionSHA matches hands.ComputeActionSHA(argv, cwdRel) byte-for-byte
// so human-approved exec frames pass ws-daemon's one-shot approval anti-replay verification.
func computeExecActionSHA(argv []string, cwdRel string) string {
	b, _ := json.Marshal(struct {
		Argv   []string `json:"argv"`
		CwdRel string   `json:"cwd_rel"`
	}{
		Argv:   argv,
		CwdRel: cwdRel,
	})
	return hashDigest(string(b))
}

func formatDaemonResult(res *seams.DaemonResult) string {
	if res == nil {
		return ""
	}
	if len(res.PayloadJSON) > 0 {
		return string(res.PayloadJSON)
	}
	if res.ErrorMessage != "" {
		return res.ErrorMessage
	}
	if res.ErrorCode != "" {
		return res.ErrorCode
	}
	if res.ETag != "" {
		return fmt.Sprintf(`{"status":"%s","etag":"%s"}`, res.Status, res.ETag)
	}
	return fmt.Sprintf(`{"status":"%s","exit_code":%d}`, res.Status, res.ExitCode)
}
