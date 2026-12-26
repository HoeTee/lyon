package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type pairLocalReq struct {
	RequestID string `json:"request_id,omitempty"`
	SessionID string `json:"session_id"`
	RootHint  string `json:"root_hint,omitempty"`
	OSArch    string `json:"os_arch,omitempty"`
}

func (s *PublicServer) handlePairLocalWorkspace(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	var req pairLocalReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	req.SessionID = strings.TrimSpace(req.SessionID)
	if req.SessionID == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "session_id is required")
		return
	}
	if s.hub == nil {
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", "tunnel hub not configured")
		return
	}

	ctx := r.Context()
	sess, err := s.repo.GetSession(ctx, p.UserID, req.SessionID)
	if err != nil {
		mapError(w, r, err)
		return
	}

	var wsID string
	if sess.DefaultWorkspaceID != "" {
		if existing, wErr := s.repo.GetWorkspace(ctx, p.UserID, sess.DefaultWorkspaceID); wErr == nil && existing.ExecutionKind == "LOCAL" {
			wsID = existing.WorkspaceID
		}
	}
	if wsID == "" {
		wsID = newID("ws_loc")
		ws := seams.Workspace{
			WorkspaceID:   wsID,
			UserID:        p.UserID,
			SessionID:     req.SessionID,
			ExecutionKind: "LOCAL",
			Provisioner:   "local-daemon",
			Status:        "OFFLINE",
			LocalRootHint: req.RootHint,
			OSArch:        req.OSArch,
			PolicyProfile: "default",
			CreatedAt:     time.Now().UTC(),
		}
		if err := s.repo.CreateWorkspace(ctx, ws); err != nil {
			mapError(w, r, err)
			return
		}
		if err := s.repo.UpdateSessionWorkspaces(ctx, p.UserID, req.SessionID, wsID, ""); err != nil {
			mapError(w, r, err)
			return
		}
	}

	pairToken := s.hub.IssuePairToken(wsID, p.UserID, req.SessionID, defaultPairTokenTTL)
	writeJSON(w, http.StatusOK, map[string]any{
		"workspace_id":       wsID,
		"tunnel_endpoint":    s.tunnelEndpoint,
		"pair_token":         pairToken,
		"expires_in_seconds": int(defaultPairTokenTTL.Seconds()),
	})
}

func (s *PublicServer) workspaceOnline(wid string) bool {
	if s.hub == nil {
		return false
	}
	_, online := s.hub.GetConnectedWorkspace(wid)
	return online
}

func (s *PublicServer) handleListWorkspaces(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	ps, ok := s.repo.(seams.PackageStore)
	if !ok || ps == nil {
		writeJSON(w, http.StatusOK, map[string]any{"workspaces": []seams.Workspace{}})
		return
	}
	workspaces, err := ps.ListWorkspacesByUser(r.Context(), p.UserID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if workspaces == nil {
		workspaces = []seams.Workspace{}
	}
	cloudID, err := s.accountCloudID(r.Context(), p.UserID, "")
	if err != nil {
		mapError(w, r, err)
		return
	}
	for i := range workspaces {
		if workspaces[i].WorkspaceID == cloudID && workspaces[i].ExecutionKind == "CLOUD" {
			workspaces[i].SessionID = ""
		}
		if s.workspaceOnline(workspaces[i].WorkspaceID) {
			workspaces[i].Status = "RUNNING"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"workspaces": workspaces, "cloud_workspace_id": cloudID})
}

func (s *PublicServer) handleGetWorkspace(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	ws, err := s.repo.GetWorkspace(r.Context(), p.UserID, r.PathValue("wid"))
	if err != nil {
		mapError(w, r, err)
		return
	}
	if s.workspaceOnline(ws.WorkspaceID) {
		if ws.Status == "CREATING" || ws.Status == "OFFLINE" {
			if err := s.repo.UpdateWorkspaceStatus(r.Context(), ws.WorkspaceID, "RUNNING"); err != nil {
				mapError(w, r, err)
				return
			}
		}
		ws.Status = "RUNNING"
	}
	if ws.ExecutionKind == "CLOUD" {
		if id, _ := s.accountCloudID(r.Context(), p.UserID, ""); id == ws.WorkspaceID {
			ws.SessionID = ""
		}
	}
	writeJSON(w, http.StatusOK, ws)
}

type wakeCloudReq struct {
	SessionID     string `json:"session_id,omitempty"`
	RequestID     string `json:"request_id,omitempty"`
	ImageProfile  string `json:"image_profile,omitempty"`
	PolicyProfile string `json:"policy_profile,omitempty"`
}

func (s *PublicServer) handleWakeCloudWorkspace(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	sid := r.PathValue("sid")

	var req wakeCloudReq
	if err := decodeStrictJSON(r, &req, true); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}

	ctx := r.Context()
	defer s.lockAccount(p.UserID)()
	if sid == "" {
		sid = req.SessionID
	}
	ws, err := s.ensureCloudWorkspaceRunning(ctx, p.UserID, sid, req.ImageProfile, req.PolicyProfile)
	if err != nil {
		mapError(w, r, err)
		return
	}
	ws.SessionID = ""
	writeJSON(w, http.StatusOK, ws)
}

func (s *PublicServer) accountCloudID(ctx context.Context, userID, fallback string) (string, error) {
	computer, err := s.repo.GetUserComputer(ctx, userID)
	if err == nil && computer.CloudWorkspaceID != "" {
		return computer.CloudWorkspaceID, nil
	}
	if err != nil && !errors.Is(err, seams.ErrNotFound) {
		return "", err
	}
	return fallback, nil
}

// Caller holds the account lock across workspace selection and binding.
func (s *PublicServer) ensureCloudWorkspaceRunning(ctx context.Context, userID, sid, imageProfile, policyProfile string) (*seams.Workspace, error) {
	sess, err := s.accountSession(ctx, userID, sid)
	if err != nil {
		return nil, err
	}
	sid = sess.SessionID
	cloudID, err := s.accountCloudID(ctx, userID, sess.CloudWorkspaceID)
	if err != nil {
		return nil, err
	}
	provKind := "k8s-pod"
	if s.cloudProvisioner != nil && s.cloudProvisioner.Kind() != "" {
		provKind = s.cloudProvisioner.Kind()
	}
	imageProfile = strings.TrimSpace(imageProfile)
	if imageProfile == "" {
		imageProfile = "dev"
	}
	policyProfile = strings.TrimSpace(policyProfile)
	if policyProfile == "" {
		policyProfile = "default"
	}

	var ws *seams.Workspace
	if cloudID != "" {
		ws, err = s.repo.GetWorkspace(ctx, userID, cloudID)
		if err != nil {
			return nil, err
		}
	}
	if ws == nil {
		created := seams.Workspace{
			WorkspaceID:   newID("ws_cld"),
			UserID:        userID,
			SessionID:     sid,
			ExecutionKind: "CLOUD",
			Provisioner:   provKind,
			Status:        "CREATING",
			PolicyProfile: policyProfile,
			CreatedAt:     time.Now().UTC(),
		}
		if err := s.repo.CreateWorkspace(ctx, created); err != nil {
			return nil, err
		}
		ws = &created
	}
	computer := seams.UserComputer{UserID: userID, CloudWorkspaceID: ws.WorkspaceID, State: ws.Status}
	if err := s.repo.UpsertUserComputer(ctx, computer); err != nil {
		return nil, err
	}
	if sess.CloudWorkspaceID != ws.WorkspaceID {
		if err := s.repo.UpdateSessionWorkspaces(ctx, userID, sid, "", ws.WorkspaceID); err != nil {
			return nil, err
		}
	}
	nextStatus := "RUNNING"
	if s.cloudProvisioner != nil {
		if s.hub == nil {
			return nil, seams.ErrWorkspaceOffline
		}
		pairToken := s.hub.IssuePairToken(ws.WorkspaceID, userID, sid, 5*time.Minute)
		ep, err := s.cloudProvisioner.EnsureRunning(ctx, seams.WorkspaceSpec{
			WorkspaceID:   ws.WorkspaceID,
			UserID:        userID,
			SessionID:     sid,
			ExecutionKind: "CLOUD",
			Provisioner:   provKind,
			ImageProfile:  imageProfile,
			PairToken:     pairToken,
		})
		if err != nil {
			return nil, err
		}
		if ep.Status != "" {
			nextStatus = ep.Status
		}
	}

	if s.workspaceOnline(ws.WorkspaceID) {
		nextStatus = "RUNNING"
	}
	if err := s.repo.UpdateWorkspaceStatus(ctx, ws.WorkspaceID, nextStatus); err != nil {
		return nil, err
	}
	ws.Status = nextStatus
	computer.State = nextStatus
	if err := s.repo.UpsertUserComputer(ctx, computer); err != nil {
		return nil, err
	}

	s.appendSessionFeed(ctx, userID, sid, "workspace.status", map[string]any{
		"workspace_id":   ws.WorkspaceID,
		"execution_kind": "CLOUD",
		"status":         ws.Status,
	})
	return ws, nil
}

func (s *PublicServer) handleWorkspaceFSTree(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	wid := r.PathValue("wid")
	if _, err := s.repo.GetWorkspace(r.Context(), p.UserID, wid); err != nil {
		mapError(w, r, err)
		return
	}
	if s.execHost == nil {
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", "exec host not configured")
		return
	}

	relPath := r.URL.Query().Get("path")
	var limit int32
	if rawLim := r.URL.Query().Get("limit"); rawLim != "" {
		if n, err := strconv.Atoi(rawLim); err == nil && n > 0 {
			limit = int32(n)
		}
	}

	res, err := s.execHost.Call(r.Context(), wid, &handsv1.HostFrame{
		Priority:    handsv1.PriorityNormal,
		WorkspaceID: wid,
		ReadOnly:    true,
		Fs: &handsv1.FsRequest{
			Op:            handsv1.FsOpTree,
			RelPath:       relPath,
			Limit:         limit,
			RespectIgnore: true,
		},
	})
	if err != nil {
		mapError(w, r, err)
		return
	}
	if mapDaemonResultError(w, r, res) {
		return
	}
	type treeEntry struct {
		Path  string `json:"path"`
		Name  string `json:"name"`
		IsDir bool   `json:"is_dir"`
		Size  int64  `json:"size"`
	}
	var tree struct {
		Root      string      `json:"root"`
		Total     int         `json:"total"`
		Truncated bool        `json:"truncated"`
		Entries   []treeEntry `json:"entries"`
	}
	if len(res.PayloadJSON) > 0 && json.Unmarshal(res.PayloadJSON, &tree) != nil {
		writeError(w, r, 502, "INVALID", "invalid file tree")
		return
	}
	for i := range tree.Entries {
		e := &tree.Entries[i]
		if e.Path == "" {
			e.Path = path.Join(relPath, e.Name)
		}
		e.Name = path.Base(e.Path)
	}
	if tree.Entries == nil {
		tree.Entries = []treeEntry{}
	}
	writeJSON(w, 200, map[string]any{"workspace_id": wid, "path": relPath, "root": tree.Root, "total": max(tree.Total, len(tree.Entries)), "truncated": tree.Truncated, "entries": tree.Entries})
}

func (s *PublicServer) handleWorkspaceFSRead(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	wid := r.PathValue("wid")
	if _, err := s.repo.GetWorkspace(r.Context(), p.UserID, wid); err != nil {
		mapError(w, r, err)
		return
	}
	if s.execHost == nil {
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", "exec host not configured")
		return
	}

	relPath := r.URL.Query().Get("path")
	if strings.TrimSpace(relPath) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "path query parameter is required")
		return
	}
	var offset int64
	if rawOff := r.URL.Query().Get("offset"); rawOff != "" {
		if n, err := strconv.ParseInt(rawOff, 10, 64); err == nil && n >= 0 {
			offset = n
		}
	}
	var limit int32
	if rawLim := r.URL.Query().Get("limit"); rawLim != "" {
		if n, err := strconv.Atoi(rawLim); err == nil && n > 0 {
			limit = int32(n)
		}
	}

	res, err := s.execHost.Call(r.Context(), wid, &handsv1.HostFrame{
		Priority:    handsv1.PriorityNormal,
		WorkspaceID: wid,
		ReadOnly:    true,
		Fs: &handsv1.FsRequest{
			Op:      handsv1.FsOpRead,
			RelPath: relPath,
			Offset:  offset,
			Limit:   limit,
		},
	})
	if err != nil {
		mapError(w, r, err)
		return
	}
	if mapDaemonResultError(w, r, res) {
		return
	}
	if len(res.PayloadJSON) > 0 && json.Valid(res.PayloadJSON) {
		var m map[string]any
		if err := json.Unmarshal(res.PayloadJSON, &m); err == nil && m != nil {
			file, _ := m["rel_path"].(string)
			if file == "" {
				file = relPath
			}
			m["path"], m["rel_path"] = file, file
			if _, hasETag := m["etag"]; !hasETag && res.ETag != "" {
				m["etag"] = res.ETag
			}
			writeJSON(w, http.StatusOK, m)
			return
		}
		writeError(w, r, 502, "INVALID", "invalid file response")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":     relPath,
		"rel_path": relPath,
		"etag":     res.ETag,
		"content":  "",
	})
}

type fsWriteReq struct {
	RequestID    string `json:"request_id,omitempty"`
	Path         string `json:"path"`
	Content      string `json:"content"`
	ExpectedETag string `json:"expected_etag,omitempty"`
	RefuseUnread bool   `json:"refuse_unread,omitempty"`
}

func (s *PublicServer) handleWorkspaceFSWrite(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	wid := r.PathValue("wid")
	if _, err := s.repo.GetWorkspace(r.Context(), p.UserID, wid); err != nil {
		mapError(w, r, err)
		return
	}
	if s.execHost == nil {
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", "exec host not configured")
		return
	}

	var req fsWriteReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "path is required")
		return
	}

	res, err := s.execHost.Call(r.Context(), wid, &handsv1.HostFrame{
		Priority:    handsv1.PriorityNormal,
		WorkspaceID: wid,
		Fs: &handsv1.FsRequest{
			Op:           handsv1.FsOpWrite,
			RelPath:      req.Path,
			Content:      []byte(req.Content),
			ExpectedETag: req.ExpectedETag,
			RefuseUnread: req.RefuseUnread,
		},
	})
	if err != nil {
		mapError(w, r, err)
		return
	}
	if mapDaemonResultError(w, r, res) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"workspace_id": wid,
		"path":         req.Path,
		"etag":         res.ETag,
		"status":       res.Status,
	})
}

func (s *PublicServer) handleListWorktrees(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	wid := r.PathValue("wid")
	if _, err := s.repo.GetWorkspace(r.Context(), p.UserID, wid); err != nil {
		mapError(w, r, err)
		return
	}

	mounts, err := s.repo.ListActiveWorkspaceMounts(r.Context(), wid)
	if err != nil {
		mapError(w, r, err)
		return
	}

	type worktreeEntry struct {
		Mount  seams.WorkspaceMount `json:"mount"`
		Worker *seams.SwarmWorker   `json:"worker,omitempty"`
	}
	out := make([]worktreeEntry, 0, len(mounts))
	for _, m := range mounts {
		entry := worktreeEntry{Mount: m}
		if worker, wErr := s.repo.GetSwarmWorkerByThread(r.Context(), m.ThreadID); wErr == nil && worker != nil {
			entry.Worker = worker
		}
		out = append(out, entry)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"workspace_id": wid,
		"worktrees":    out,
	})
}

func worktreeIDFromMount(m *seams.WorkspaceMount) string {
	if m.WorktreeRelPath != "" {
		base := path.Base(strings.TrimRight(m.WorktreeRelPath, "/"))
		if base != "" && base != "." && base != "/" {
			return base
		}
	}
	return m.MountID
}

func (s *PublicServer) handleMergeWorktree(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "HUMAN_ORIGIN required to merge worktree")
		return
	}

	wid := r.PathValue("wid")
	mid := r.PathValue("mid")
	ctx := r.Context()

	ws, err := s.repo.GetWorkspace(ctx, p.UserID, wid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	mount, err := s.repo.GetWorkspaceMount(ctx, p.UserID, wid, mid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if s.execHost == nil {
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", "exec host not configured")
		return
	}

	wtID := worktreeIDFromMount(mount)
	diffRes, err := s.execHost.Call(ctx, wid, &handsv1.HostFrame{
		Priority:    handsv1.PriorityNormal,
		WorkspaceID: wid,
		Worktree: &handsv1.WorktreeReq{
			Op:         handsv1.WorktreeOpDiff,
			WorktreeID: wtID,
		},
	})
	if err != nil {
		mapError(w, r, err)
		return
	}
	if mapDaemonResultError(w, r, diffRes) {
		return
	}

	var diffPayload struct {
		Diff string `json:"diff"`
	}
	if len(diffRes.PayloadJSON) > 0 {
		_ = json.Unmarshal(diffRes.PayloadJSON, &diffPayload)
	}

	if strings.TrimSpace(diffPayload.Diff) != "" {
		applyRes, err := s.execHost.Call(ctx, wid, &handsv1.HostFrame{
			Priority:    handsv1.PriorityNormal,
			WorkspaceID: wid,
			Worktree: &handsv1.WorktreeReq{
				Op:         handsv1.WorktreeOpApplyPatch,
				WorktreeID: wtID,
				PatchBytes: []byte(diffPayload.Diff),
			},
		})
		if err != nil {
			mapError(w, r, err)
			return
		}
		if mapDaemonResultError(w, r, applyRes) {
			return
		}
	}

	if err := s.repo.UpdateWorkspaceMountStatus(ctx, p.UserID, wid, mid, "MERGED"); err != nil {
		mapError(w, r, err)
		return
	}
	s.appendSessionFeed(ctx, p.UserID, ws.SessionID, "worktree.merged", map[string]any{
		"workspace_id": wid,
		"mount_id":     mid,
		"worktree_id":  wtID,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"workspace_id": wid,
		"mount_id":     mid,
		"worktree_id":  wtID,
		"status":       "MERGED",
		"diff_bytes":   len(diffPayload.Diff),
	})
}

func (s *PublicServer) handleDiscardWorktree(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "HUMAN_ORIGIN required to discard worktree")
		return
	}

	wid := r.PathValue("wid")
	mid := r.PathValue("mid")
	ctx := r.Context()

	ws, err := s.repo.GetWorkspace(ctx, p.UserID, wid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	mount, err := s.repo.GetWorkspaceMount(ctx, p.UserID, wid, mid)
	if err != nil {
		mapError(w, r, err)
		return
	}

	wtID := worktreeIDFromMount(mount)
	if s.execHost != nil {
		remRes, err := s.execHost.Call(ctx, wid, &handsv1.HostFrame{
			Priority:    handsv1.PriorityNormal,
			WorkspaceID: wid,
			Worktree: &handsv1.WorktreeReq{
				Op:         handsv1.WorktreeOpRemove,
				WorktreeID: wtID,
			},
		})
		if err != nil {
			mapError(w, r, err)
			return
		}
		if remRes != nil && remRes.ErrorCode != "" && remRes.ErrorCode != "ENOENT" {
			mapDaemonResultError(w, r, remRes)
			return
		}
	}

	if err := s.repo.UpdateWorkspaceMountStatus(ctx, p.UserID, wid, mid, "DISCARDED"); err != nil {
		mapError(w, r, err)
		return
	}
	s.appendSessionFeed(ctx, p.UserID, ws.SessionID, "worktree.discarded", map[string]any{
		"workspace_id": wid,
		"mount_id":     mid,
		"worktree_id":  wtID,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"workspace_id": wid,
		"mount_id":     mid,
		"worktree_id":  wtID,
		"status":       "DISCARDED",
	})
}
