package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

type createSessionReq struct {
	RequestID       string          `json:"request_id,omitempty"`
	ExecutionKind   string          `json:"execution_kind,omitempty"` // LOCAL | CLOUD | NONE (default LOCAL)
	ExecutionMode   string          `json:"execution_mode,omitempty"` // alias for execution_kind
	WakeCloud       *bool           `json:"wake_cloud,omitempty"`
	LocalRootHint   string          `json:"local_root_hint,omitempty"`
	OSArch          string          `json:"os_arch,omitempty"`
	PolicyProfile   string          `json:"policy_profile,omitempty"`
	ChannelJSON     json.RawMessage `json:"channel_json,omitempty"`
	Model           string          `json:"model,omitempty"`
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
	Instructions    string          `json:"instructions,omitempty"`
}

func (s *PublicServer) handleListSessions(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	sessions, err := s.repo.ListSessions(r.Context(), p.UserID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if sessions == nil {
		sessions = []seams.Session{}
	}
	cloudID, err := s.accountCloudID(r.Context(), p.UserID, "")
	if err != nil {
		mapError(w, r, err)
		return
	}
	if cloudID != "" {
		for i := range sessions {
			sessions[i].CloudWorkspaceID = cloudID
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

func (s *PublicServer) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	var req createSessionReq
	if err := decodeStrictJSON(r, &req, true); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}

	execKind := strings.ToUpper(strings.TrimSpace(req.ExecutionKind))
	if execKind == "" {
		execKind = strings.ToUpper(strings.TrimSpace(req.ExecutionMode))
	}
	if execKind == "" {
		execKind = "LOCAL"
	}
	if execKind != "LOCAL" && execKind != "CLOUD" && execKind != "NONE" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "execution_kind must be LOCAL, CLOUD, or NONE")
		return
	}

	now := time.Now().UTC()
	sessID := newID("s")
	botID := newID("bot")
	threadID := newID("th")

	policyProfile := strings.TrimSpace(req.PolicyProfile)
	if policyProfile == "" {
		policyProfile = "default"
	}

	defer s.lockAccount(p.UserID)()
	cloudID, err := s.accountCloudID(r.Context(), p.UserID, "")
	if err != nil {
		mapError(w, r, err)
		return
	}
	var ws *seams.Workspace
	wake := execKind == "CLOUD"
	if req.WakeCloud != nil {
		wake = *req.WakeCloud
	}
	if execKind == "LOCAL" || (execKind == "CLOUD" && cloudID == "") {
		prefix := "ws_loc"
		provisioner := "local-daemon"
		status := "OFFLINE"
		if execKind == "CLOUD" {
			prefix = "ws_cld"
			provisioner = "k8s-pod"
			if s.cloudProvisioner != nil && s.cloudProvisioner.Kind() != "" {
				provisioner = s.cloudProvisioner.Kind()
			}
			status = "CREATING"
			if !wake {
				status = "SLEEPING"
			}
		}
		ws = &seams.Workspace{
			WorkspaceID:   newID(prefix),
			UserID:        p.UserID,
			SessionID:     sessID,
			ExecutionKind: execKind,
			Provisioner:   provisioner,
			Status:        status,
			LocalRootHint: req.LocalRootHint,
			OSArch:        req.OSArch,
			PolicyProfile: policyProfile,
			CreatedAt:     now,
		}
	}

	channelJSON := req.ChannelJSON
	if len(channelJSON) == 0 {
		channelJSON = json.RawMessage(`{}`)
	}

	sess := seams.Session{
		SessionID:        sessID,
		UserID:           p.UserID,
		CloudWorkspaceID: cloudID,
		ChannelJSON:      channelJSON,
		Status:           "OPEN",
		CreatedAt:        now,
	}
	if execKind == "CLOUD" {
		sess.DefaultWorkspaceID = cloudID
	}
	if ws != nil {
		sess.DefaultWorkspaceID = ws.WorkspaceID
		if ws.ExecutionKind == "CLOUD" {
			sess.CloudWorkspaceID = ws.WorkspaceID
		}
	}

	profileBytes := mergeBotProfile(nil, req.Model, req.ReasoningEffort, req.Instructions)
	bots, err := s.repo.ListBotsByUser(r.Context(), p.UserID, true)
	if err != nil {
		mapError(w, r, err)
		return
	}
	var existingPrimary *seams.Bot
	for i := range bots {
		if bots[i].IsPrimary && bots[i].LifecycleStatus == "ACTIVE" {
			b := bots[i]
			existingPrimary = &b
			break
		}
	}
	primaryBot := seams.Bot{
		BotID:           botID,
		UserID:          p.UserID,
		SessionID:       sessID,
		ThreadID:        threadID,
		Slug:            "main",
		IsPrimary:       true,
		MainThreadID:    threadID,
		LifecycleStatus: "ACTIVE",
		ProfileJSON:     profileBytes,
		ProgressJSON:    json.RawMessage(`{}`),
		CreatedAt:       now,
	}
	if existingPrimary != nil {
		// Reuse the account's single resident Primary Bot across sessions instead of creating duplicate @main bots.
		primaryBot = *existingPrimary
		botID = existingPrimary.BotID
		primaryBot.ThreadID = threadID
	}
	mainThread := seams.Thread{
		ThreadID:        threadID,
		UserID:          p.UserID,
		SessionID:       sessID,
		AgentName:       primaryBot.Slug,
		Kind:            "BOT_MAIN",
		LifecycleStatus: "ACTIVE",
		OwnerBotID:      botID,
		CreatedAt:       now,
	}

	if err := s.repo.CreateSessionWithPrimaryBot(r.Context(), p.UserID, sess, primaryBot, mainThread, ws); err != nil {
		mapError(w, r, err)
		return
	}

	feedPayload := map[string]any{
		"session_id": sessID,
		"bot_id":     botID,
		"thread_id":  threadID,
		"slug":       "main",
	}
	if sess.DefaultWorkspaceID != "" {
		feedPayload["workspace_id"] = sess.DefaultWorkspaceID
		feedPayload["execution_kind"] = execKind
	}
	s.appendSessionFeed(r.Context(), p.UserID, sessID, "session.created", feedPayload)
	wakeFailed := false
	if wake {
		cloud, err := s.ensureCloudWorkspaceRunning(r.Context(), p.UserID, sessID, "", policyProfile)
		if err != nil {
			wakeFailed = true
		} else {
			sess.CloudWorkspaceID = cloud.WorkspaceID
			if execKind == "CLOUD" {
				ws = cloud
			}
		}
	}
	if execKind == "CLOUD" && ws == nil {
		ws, _ = s.repo.GetWorkspace(r.Context(), p.UserID, cloudID)
	}

	resp := map[string]any{
		"session_id": sessID,
		"bot_id":     botID,
		"thread_id":  threadID,
		"session":    sess,
		"bot":        primaryBot,
		"thread":     mainThread,
	}
	if wakeFailed {
		resp["cloud_wake_failed"] = true
	}
	if sess.CloudWorkspaceID != "" {
		resp["cloud_workspace_id"] = sess.CloudWorkspaceID
	}
	if ws != nil {
		if ws.ExecutionKind == "CLOUD" {
			ws.SessionID = ""
			if s.workspaceOnline(ws.WorkspaceID) {
				ws.Status = "RUNNING"
			}
		}
		resp["workspace_id"] = ws.WorkspaceID
		resp["workspace"] = ws
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *PublicServer) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	sid := strings.TrimSpace(r.PathValue("sid"))
	if sid == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "session_id is required")
		return
	}
	defer s.lockAccount(p.UserID)()
	if err := s.repo.DeleteSession(r.Context(), p.UserID, sid); err != nil {
		mapError(w, r, err)
		return
	}
	if payload, err := json.Marshal(map[string]any{"session_id": sid}); err == nil {
		_, _ = s.repo.AppendUserFeed(r.Context(), p.UserID, "session.deleted", payload)
		s.publishWake(r.Context(), seams.WakeFeedChannel(p.UserID))
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *PublicServer) handleListBots(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	sid := r.PathValue("sid")
	if sid != "" {
		if _, err := s.repo.GetSession(r.Context(), p.UserID, sid); err != nil {
			mapError(w, r, err)
			return
		}
	}
	var hidden bool
	if v := r.URL.Query().Get("include_hidden"); v != "" {
		var err error
		hidden, err = strconv.ParseBool(v)
		if err != nil {
			writeError(w, r, 400, "INVALID", "invalid include_hidden")
			return
		}
	}
	bots, err := s.repo.ListBotsByUser(r.Context(), p.UserID, hidden)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if bots == nil {
		bots = []seams.Bot{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"bots": bots})
}

type createBotReq struct {
	RequestID       string          `json:"request_id,omitempty"`
	Slug            string          `json:"slug"`
	Model           string          `json:"model,omitempty"`
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
	Instructions    string          `json:"instructions,omitempty"`
	ProfileJSON     json.RawMessage `json:"profile_json,omitempty"`
	BudgetMicros    *int64          `json:"budget_micros,omitempty"`
}

func (s *PublicServer) handleCreateBot(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	defer s.lockAccount(p.UserID)()
	ctx := r.Context()
	sess, err := s.accountSession(ctx, p.UserID, r.PathValue("sid"))
	if err != nil {
		mapError(w, r, err)
		return
	}
	sid := sess.SessionID
	var req createBotReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	bot, thread, err := s.prepareBot(ctx, p.UserID, sid, req)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if err := s.repo.CreateBot(ctx, bot, thread); err != nil {
		mapError(w, r, err)
		return
	}
	s.appendSessionFeed(ctx, p.UserID, sid, "bot.created", botEvent(bot))
	writeJSON(w, http.StatusCreated, bot)
}

func botEvent(b seams.Bot) map[string]any {
	return map[string]any{"bot_id": b.BotID, "thread_id": b.ThreadID, "slug": b.Slug, "session_id": b.SessionID}
}

func (s *PublicServer) prepareBot(ctx context.Context, uid, sid string, req createBotReq) (seams.Bot, seams.Thread, error) {
	slug := strings.TrimSpace(req.Slug)
	if slug == "" {
		return seams.Bot{}, seams.Thread{}, invalid("slug is required")
	}
	n, err := s.repo.CountActiveBots(ctx, sid)
	if err != nil {
		return seams.Bot{}, seams.Thread{}, err
	}
	if n >= s.maxBotsPerSession {
		return seams.Bot{}, seams.Thread{}, seams.ErrQuotaExceeded
	}
	profileJSON := mergeBotProfile(req.ProfileJSON, req.Model, req.ReasoningEffort, req.Instructions)
	var profile map[string]json.RawMessage
	if json.Unmarshal(profileJSON, &profile) == nil && profile["bundles"] != nil {
		return seams.Bot{}, seams.Thread{}, invalid("Mount bundles through the bot bundles endpoint after creation")
	}

	now := time.Now().UTC()
	botID := newID("bot")
	threadID := newID("th")
	bot := seams.Bot{
		BotID:     botID,
		UserID:    uid,
		SessionID: sid,
		ThreadID:  threadID,
		Slug:      slug, MainThreadID: threadID,
		IsPrimary:       false,
		LifecycleStatus: "ACTIVE",
		ProfileJSON:     profileJSON,
		ProgressJSON:    json.RawMessage(`{}`),
		BudgetMicros:    req.BudgetMicros,
		CreatedAt:       now,
	}
	thread := seams.Thread{
		ThreadID:        threadID,
		UserID:          uid,
		SessionID:       sid,
		AgentName:       slug,
		Kind:            "BOT_MAIN",
		LifecycleStatus: "ACTIVE",
		OwnerBotID:      botID,
		CreatedAt:       now,
	}
	return bot, thread, nil
}

func mergeBotProfile(base json.RawMessage, model, effort, instructions string) json.RawMessage {
	m := map[string]any{}
	if len(base) > 0 {
		_ = json.Unmarshal(base, &m)
	}
	if m == nil {
		m = map[string]any{}
	}
	if model != "" {
		m["model"] = model
	}
	if effort != "" {
		m["reasoning_effort"] = effort
	}
	if instructions != "" {
		m["instructions"] = instructions
		m["system_prompt"] = instructions
	}
	b, err := json.Marshal(m)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return b
}

func (s *PublicServer) handleGetBot(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	bid := r.PathValue("bid")
	bot, err := s.repo.GetBot(r.Context(), p.UserID, bid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	w.Header().Set("ETag", strconv.Quote(sha256Hex(bot.ProfileJSON)))
	writeJSON(w, http.StatusOK, bot)
}

type patchBotReq struct {
	Hidden          *bool           `json:"hidden,omitempty"`
	Model           *string         `json:"model,omitempty"`
	ReasoningEffort *string         `json:"reasoning_effort,omitempty"`
	Instructions    *string         `json:"instructions,omitempty"`
	ProfileJSON     json.RawMessage `json:"profile_json,omitempty"`
	ProgressJSON    json.RawMessage `json:"progress_json,omitempty"`
	BudgetMicros    *int64          `json:"budget_micros,omitempty"`
}

func (s *PublicServer) handlePatchBot(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	defer s.lockAccount(p.UserID)()
	bid := r.PathValue("bid")

	existing, err := s.repo.GetBot(r.Context(), p.UserID, bid)
	if err != nil {
		mapError(w, r, err)
		return
	}

	var req patchBotReq
	if match := r.Header.Get("If-Match"); match != "" && match != "*" && match != strconv.Quote(sha256Hex(existing.ProfileJSON)) {
		writeError(w, r, 412, "CONFLICT", "profile has changed")
		return
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}

	var nextProfile json.RawMessage
	if len(req.ProfileJSON) > 0 {
		var profile map[string]json.RawMessage
		if json.Unmarshal(req.ProfileJSON, &profile) != nil || profile == nil {
			writeError(w, r, 400, "INVALID", "profile must be an object")
			return
		}
		current := map[string]json.RawMessage{}
		if json.Unmarshal(existing.ProfileJSON, &current) != nil || current == nil {
			mapError(w, r, seams.ErrConflict)
			return
		}
		for key, val := range profile {
			current[key] = val
		}
		nextProfile, _ = json.Marshal(current)
	}
	if req.Model != nil || req.ReasoningEffort != nil || req.Instructions != nil {
		m := map[string]any{}
		if len(nextProfile) == 0 {
			nextProfile = existing.ProfileJSON
		}
		if json.Unmarshal(nextProfile, &m) != nil || m == nil {
			writeError(w, r, 400, "INVALID", "profile must be an object")
			return
		}
		if req.Model != nil {
			m["model"] = *req.Model
		}
		if req.ReasoningEffort != nil {
			m["reasoning_effort"] = *req.ReasoningEffort
		}
		if req.Instructions != nil {
			m["instructions"] = *req.Instructions
			m["system_prompt"] = *req.Instructions
		}
		nextProfile, _ = json.Marshal(m)
	}

	patch := seams.BotPatch{Hidden: req.Hidden, PreserveBundles: true}
	if len(nextProfile) > 0 {
		patch.ExpectedProfile = existing.ProfileJSON
	}
	updated, err := s.repo.UpdateBot(r.Context(), p.UserID, bid, nextProfile, req.ProgressJSON, req.BudgetMicros, patch)
	if err != nil {
		mapError(w, r, err)
		return
	}

	s.appendSessionFeed(r.Context(), p.UserID, updated.SessionID, "bot.updated", map[string]any{
		"bot_id":    updated.BotID,
		"thread_id": updated.ThreadID,
		"slug":      updated.Slug,
	})
	writeJSON(w, http.StatusOK, updated)
}

func (s *PublicServer) handleDeleteBot(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	// Invariant I6: BOT_ORIGIN can NEVER delete peer bots.
	if err := s.requireHumanOrigin(p); err != nil {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "HUMAN_ORIGIN required to delete a bot")
		return
	}

	defer s.lockAccount(p.UserID)()
	bid := r.PathValue("bid")
	bot, err := s.repo.GetBot(r.Context(), p.UserID, bid)
	if err != nil {
		mapError(w, r, err)
		return
	}

	if bot.IsPrimary {
		writeError(w, r, 409, "CONFLICT", "cannot delete active Primary Bot; transfer primary status via PUT /v1/me/primary-bot first")
		return
	}
	// Idempotent tombstone if already removed.
	if bot.LifecycleStatus == "REMOVED" {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"unresolved_count": 0,
			"bot_id":           bot.BotID,
			"thread_id":        bot.ThreadID,
			"lifecycle_status": "REMOVED",
		})
		return
	}

	ctx := r.Context()
	// Phase 1: ACTIVE -> REMOVING
	if bot.LifecycleStatus == "ACTIVE" || bot.LifecycleStatus == "REMOVING" {
		if err := s.repo.SetBotLifecycle(ctx, bot.BotID, bot.ThreadID, "REMOVING"); err != nil {
			mapError(w, r, err)
			return
		}
	}

	if err := s.cancelBotWork(ctx, bot); err != nil {
		mapError(w, r, err)
		return
	}
	// Phase 2: Check D5 UNKNOWN steps before archiving/removing (Invariant I8).
	unknownCount, err := s.repo.CountUnknownStepsForThread(ctx, bot.ThreadID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if unknownCount > 0 {
		if err := s.repo.SetBotLifecycle(ctx, bot.BotID, bot.ThreadID, "QUARANTINED_UNKNOWN"); err != nil {
			mapError(w, r, err)
			return
		}
		_ = s.repo.SetThreadBlockedUnknown(ctx, bot.ThreadID, true)
		s.appendSessionFeed(ctx, bot.UserID, bot.SessionID, "bot.quarantined", map[string]any{
			"bot_id":        bot.BotID,
			"thread_id":     bot.ThreadID,
			"slug":          bot.Slug,
			"unknown_steps": unknownCount,
		})
		writeJSON(w, http.StatusAccepted, map[string]any{
			"bot_id":           bot.BotID,
			"thread_id":        bot.ThreadID,
			"lifecycle_status": "QUARANTINED_UNKNOWN",
			"unresolved_count": unknownCount,
			"unknown_steps":    unknownCount,
		})
		return
	}

	// No UNKNOWN steps -> ARCHIVING -> release mounts -> REMOVED.
	if err := s.archiveAndRemoveBot(ctx, bot); err != nil {
		mapError(w, r, err)
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"bot_id":           bot.BotID,
		"thread_id":        bot.ThreadID,
		"lifecycle_status": "REMOVED",
		"unresolved_count": 0,
	})
}

func (s *PublicServer) archiveAndRemoveBot(ctx context.Context, bot *seams.Bot) error {
	if err := s.repo.SetBotLifecycle(ctx, bot.BotID, bot.ThreadID, "ARCHIVING"); err != nil {
		return err
	}
	s.releaseThreadMounts(ctx, bot.UserID, bot.SessionID, bot.ThreadID)
	if err := s.repo.SetBotLifecycle(ctx, bot.BotID, bot.ThreadID, "REMOVED"); err != nil {
		return err
	}
	s.appendSessionFeed(ctx, bot.UserID, bot.SessionID, "bot.removed", map[string]any{
		"bot_id":    bot.BotID,
		"thread_id": bot.ThreadID,
		"slug":      bot.Slug,
	})
	return nil
}

func (s *PublicServer) releaseThreadMounts(ctx context.Context, userID, sessionID, threadID string) {
	if s.repo == nil || sessionID == "" {
		return
	}
	sess, err := s.repo.GetSession(ctx, userID, sessionID)
	if err != nil {
		return
	}
	for _, wid := range []string{sess.DefaultWorkspaceID, sess.CloudWorkspaceID} {
		if wid == "" {
			continue
		}
		mounts, err := s.repo.ListActiveWorkspaceMounts(ctx, wid)
		if err != nil {
			continue
		}
		for _, m := range mounts {
			if m.ThreadID == threadID && m.Status == "ACTIVE" {
				_ = s.repo.UpdateWorkspaceMountStatus(ctx, userID, wid, m.MountID, "DISCARDED")
			}
		}
	}
}

func (s *PublicServer) handleGetBotProgress(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	bid := r.PathValue("bid")
	// Cold-read strictly from PostgreSQL repository; never wakes any sleeping workspace!
	bot, err := s.repo.GetBot(r.Context(), p.UserID, bid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	progress := bot.ProgressJSON
	if len(progress) == 0 {
		progress = json.RawMessage(`{}`)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bot_id":           bot.BotID,
		"thread_id":        bot.ThreadID,
		"slug":             bot.Slug,
		"lifecycle_status": bot.LifecycleStatus,
		"progress":         progress,
	})
}

func senderKindFromPrincipal(p seams.Principal) string {
	if p.Origin == seams.OriginBot {
		return "BOT"
	}
	return "HUMAN"
}

func senderIDFromPrincipal(p seams.Principal) string {
	if p.Origin == seams.OriginBot && p.BotID != "" {
		return p.BotID
	}
	return p.UserID
}

func (s *PublicServer) cancelBotWork(ctx context.Context, b *seams.Bot) error {
	sessions, err := s.repo.ListSessions(ctx, b.UserID)
	if err != nil {
		return err
	}
	for _, sess := range sessions {
		threads, err := s.repo.ListThreadsBySession(ctx, sess.SessionID)
		if err != nil {
			return err
		}
		for _, th := range threads {
			if th.UserID != b.UserID || (th.ThreadID != b.ThreadID && th.OwnerBotID != b.BotID && !(th.Kind == "SWARM_WORKER" && th.ParentThreadID == b.ThreadID)) {
				continue
			}
			if th.Kind == "SWARM_WORKER" {
				worker, err := s.repo.GetSwarmWorkerByThread(ctx, th.ThreadID)
				if err != nil {
					return err
				}
				if worker.Status != "RUNNING" && worker.Status != "QUEUED" {
					continue
				}
				worker.Status = "CANCELLED"
				if err := s.repo.UpdateSwarmWorker(ctx, *worker); err != nil {
					return err
				}
			}
			if err := s.repo.CancelPendingInteractionsForThread(ctx, th.ThreadID); err != nil {
				return err
			}
			if err := s.repo.CancelOpenInboxItemsForThread(ctx, th.ThreadID); err != nil {
				return err
			}
			s.publishWake(ctx, seams.WakeInboxChannel(th.UserID))
			var target string
			active, err := s.repo.GetActiveTurn(ctx, th.ThreadID)
			if err == nil {
				target = active.TargetWorkspaceID
				cancelled, err := s.repo.IncrementTurnSerialAndCancel(ctx, nil, th.ThreadID, active.TurnID)
				if err != nil {
					return err
				}
				s.publishBrainCtrl(ctx, b.UserID, th.SessionID, th.ThreadID, cancelled.TurnID, "CANCEL", cancelled.Serial, traceIDFromContext(ctx))
			} else if !errors.Is(err, seams.ErrNotFound) {
				return err
			}
			s.cancelThreadWorkspaces(ctx, b.UserID, th.SessionID, th.ThreadID, target)
			if th.ThreadID != b.ThreadID {
				if err := s.repo.SetThreadLifecycle(ctx, th.ThreadID, "REMOVED"); err != nil {
					return err
				}
				s.releaseThreadMounts(ctx, b.UserID, th.SessionID, th.ThreadID)
			}
		}
	}
	return nil
}
