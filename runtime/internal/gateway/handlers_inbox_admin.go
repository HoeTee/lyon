package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func (s *PublicServer) handleGetInbox(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	item, err := s.repo.GetUserInboxItem(r.Context(), p.UserID, r.PathValue("item_id"))
	if err != nil {
		mapError(w, r, err)
		return
	}
	visible := publicInboxItem(*item)
	out := visible.DisplayFields()
	out["payload_json"], out["lineage_json"], out["created_at"] = visible.PayloadJSON, item.LineageJSON, item.CreatedAt
	out["resolved_by"], out["resolved_at"], out["dedup_key"] = item.ResolvedBy, item.ResolvedAt, item.DedupKey
	writeJSON(w, 200, out)
}

func (s *PublicServer) handleListInbox(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	status := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))
	if status == "" {
		status = "OPEN"
	}
	if status == "ALL" || status == "*" {
		status = ""
	}
	limit := 50
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n <= 0 {
			writeError(w, r, http.StatusBadRequest, "INVALID", "limit must be a positive integer")
			return
		}
		if n > 200 {
			n = 200
		}
		limit = n
	}
	var cursor *seams.InboxCursor
	if rawCursor := strings.TrimSpace(r.URL.Query().Get("cursor")); rawCursor != "" {
		c, err := seams.DecodeInboxCursor(rawCursor)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
			return
		}
		cursor = c
	}

	items, nextCursor, err := s.repo.ListUserInboxItemsPage(r.Context(), p.UserID, status, cursor, limit)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if items == nil {
		items = []seams.UserInboxItem{}
	}
	for i := range items {
		items[i] = publicInboxItem(items[i])
	}
	resp := map[string]any{"items": items}
	if nextCursor != nil {
		resp["next_cursor"] = nextCursor.Encode()
	}
	writeJSON(w, http.StatusOK, resp)
}

type resolveInboxReq struct {
	RequestID    string `json:"request_id,omitempty"`
	Decision     string `json:"decision,omitempty"`
	Comment      string `json:"comment,omitempty"`
	Answer       string `json:"answer,omitempty"`
	ConfigSHA256 string `json:"config_sha256,omitempty"`
}

func (s *PublicServer) handleResolveInbox(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	// Invariant I6: BOT_ORIGIN can NEVER resolve Needs You inbox items.
	if err := s.requireHumanOrigin(p); err != nil {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "HUMAN_ORIGIN required to resolve inbox item")
		return
	}

	itemID := r.PathValue("item_id")
	var req resolveInboxReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}

	ctx := r.Context()
	defer s.lockAccount(p.UserID)()
	item, err := s.repo.GetUserInboxItem(ctx, p.UserID, itemID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if item.Kind == "UNKNOWN_RECONCILE" {
		writeError(w, r, 400, "INVALID", "UNKNOWN_RECONCILE requires POST /v1/threads/{tid}/steps/{step_id}/reconcile (or /admin/threads/{tid}/steps/{step_id}/reconcile)")
		return
	}
	if item.Status != "OPEN" {
		writeJSON(w, http.StatusOK, map[string]any{
			"item_id":     item.ItemID,
			"kind":        item.Kind,
			"status":      item.Status,
			"resolved_by": item.ResolvedBy,
		})
		return
	}

	resolutionBytes, _ := json.Marshal(req)

	var itemPayload struct {
		InteractionID string `json:"interaction_id"`
		TurnID        string `json:"turn_id"`
		WorkspaceID   string `json:"workspace_id"`
		ConfigSHA256  string `json:"config_sha256"`
	}
	if len(item.PayloadJSON) > 0 {
		_ = json.Unmarshal(item.PayloadJSON, &itemPayload)
	}

	decision := strings.ToUpper(strings.TrimSpace(req.Decision))
	if item.Kind == "MCP_TRUST" && ((decision != "TRUST" && decision != "DENY") || itemPayload.ConfigSHA256 == "" || req.ConfigSHA256 != itemPayload.ConfigSHA256) {
		writeError(w, r, 400, "INVALID", "TRUST or DENY and matching config_sha256 required")
		return
	}
	approved := decision == "APPROVE" || decision == "CONFIRM" || decision == "ALLOW_ONCE"
	proposal := item.Kind == "BOT_CREATE_PROPOSAL" || item.Kind == "ROUTINE_CREATE_PROPOSAL"
	if proposal && !approved && decision != "DENY" && decision != "REJECT" && decision != "CANCEL" {
		writeError(w, r, 400, "INVALID", "invalid proposal decision")
		return
	}
	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" || proposal {
		reqID = "inbox_resolved:" + item.ItemID
	}
	control := seams.ControlInboxItem{UserID: item.UserID, ThreadID: item.ThreadID, RequestID: reqID, PayloadSHA: sha256Hex(resolutionBytes), TurnID: itemPayload.TurnID, Kind: "RESPOND", SenderKind: "HUMAN", SenderID: p.UserID, Payload: resolutionBytes, Status: "PENDING", CreatedAt: time.Now().UTC()}
	if itemPayload.InteractionID != "" {
		inter, err := s.repo.GetInteraction(ctx, itemPayload.InteractionID)
		if err != nil {
			mapError(w, r, err)
			return
		}
		if inter.UserID != p.UserID || inter.ThreadID != item.ThreadID {
			mapError(w, r, seams.ErrForbidden)
			return
		}
	}
	resolution := inboxResolution{item: *item, interactionID: itemPayload.InteractionID, control: control, decision: req.Decision}
	if proposal && approved {
		if err := s.prepareProposal(ctx, &resolution); err != nil {
			mapError(w, r, err)
			return
		}
	}
	trust := item.Kind == "MCP_TRUST" && decision == "TRUST"
	if trust {
		if itemPayload.WorkspaceID == "" && item.SessionID != "" {
			if sess, err := s.repo.GetSession(ctx, p.UserID, item.SessionID); err == nil && sess != nil {
				itemPayload.WorkspaceID = sess.DefaultWorkspaceID
			}
		}
		if !s.confirmMCPTrust(ctx, itemPayload.WorkspaceID, itemPayload.ConfigSHA256) {
			writeError(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "Workspace daemon did not confirm this MCP configuration; refresh and retry")
			return
		}
	}
	if err := s.commitResolution(ctx, resolution); err != nil {
		mapError(w, r, err)
		return
	}

	// For SKILL_CREATE_PROPOSAL approval, activate the DRAFT skill and record a PERSON revision.
	if item.Kind == "SKILL_CREATE_PROPOSAL" && approved {
		var sp struct {
			SkillID string `json:"skill_id"`
			BotID   string `json:"bot_id"`
			Scope   string `json:"scope"`
		}
		if len(item.PayloadJSON) > 0 {
			_ = json.Unmarshal(item.PayloadJSON, &sp)
		}
		if sp.SkillID != "" {
			if sk, sErr := s.repo.GetSkill(ctx, p.UserID, sp.SkillID); sErr == nil && sk != nil {
				sk.Status = "ACTIVE"
				sk.Enabled = true
				if strings.EqualFold(sp.Scope, "GLOBAL") {
					sk.DefaultGlobal = true
				}
				_, _, _ = s.repo.UpsertSkill(ctx, *sk, "PERSON", p.UserID)
				if sp.BotID != "" && !sk.DefaultGlobal {
					_, _ = s.repo.UpsertBotSkillBinding(ctx, seams.BotSkillBinding{
						UserID:  p.UserID,
						BotID:   sp.BotID,
						SkillID: sk.SkillID,
						Mode:    "ATTACHED",
					})
				}
			}
		}
	}

	if trust {
		s.markMcpCatalogTrusted(itemPayload.WorkspaceID, itemPayload.ConfigSHA256)
	}

	s.publishWake(ctx, seams.WakeInboxChannel(item.UserID))
	if item.ThreadID != "" {
		s.publishWake(ctx, seams.WakeThreadChannel(item.ThreadID))
		s.wakeThread(ctx, item.UserID, item.SessionID, item.ThreadID, itemPayload.TurnID, "APPROVAL_RESOLVED", 0, traceIDFromContext(ctx))
	}
	writeJSON(w, 200, map[string]any{"item_id": item.ItemID, "kind": item.Kind, "status": "RESOLVED", "resolved_by": p.UserID})
}

func (s *PublicServer) confirmMCPTrust(ctx context.Context, workspaceID, sha string) bool {
	if workspaceID == "" || s.execHost == nil {
		return false
	}
	if current, ok := s.getMcpCatalog(workspaceID); ok && current.ConfigSHA256 != sha {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result, err := s.execHost.Call(ctx, workspaceID, &handsv1.HostFrame{
		Priority: handsv1.PriorityNormal, WorkspaceID: workspaceID,
		TrustMcp: &handsv1.TrustMcpReq{ConfigSHA256: sha},
	})
	if err != nil || ctx.Err() != nil || result == nil || result.Status != "COMPLETED" || result.ErrorCode != "" || result.ExitCode != 0 {
		return false
	}
	var ack struct {
		Trusted      bool   `json:"trusted"`
		ConfigSHA256 string `json:"config_sha256"`
	}
	return json.Unmarshal(result.PayloadJSON, &ack) == nil && ack.Trusted && ack.ConfigSHA256 == sha
}

type reconcileReq struct {
	RequestID     string `json:"request_id,omitempty"`
	Outcome       string `json:"outcome,omitempty"`  // COMPLETED | FAILED | CANCELLED
	Decision      string `json:"decision,omitempty"` // MARK_COMPLETED | MARK_FAILED | MARK_CANCELLED (or COMPLETED | FAILED | CANCELLED)
	Evidence      string `json:"evidence,omitempty"`
	Reason        string `json:"reason,omitempty"`
	ResultSummary string `json:"result_summary,omitempty"`
}

func normalizeReconcileOutcome(req reconcileReq) (string, bool) {
	raw := strings.ToUpper(strings.TrimSpace(cmp.Or(req.Outcome, req.Decision)))
	switch raw {
	case "COMPLETED", "MARK_COMPLETED":
		return "COMPLETED", true
	case "FAILED", "MARK_FAILED":
		return "FAILED", true
	case "CANCELLED", "MARK_CANCELLED":
		return "CANCELLED", true
	default:
		return "", false
	}
}

func (s *PublicServer) handleOwnerReconcile(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	// Invariant I6: Only HUMAN_ORIGIN thread owner (or admin) can reconcile UNKNOWN steps.
	if err := s.requireHumanOrigin(p); err != nil {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "HUMAN_ORIGIN required for reconciliation")
		return
	}

	tid := r.PathValue("tid")
	stepID := r.PathValue("step_id")

	var req reconcileReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	outcome, ok := normalizeReconcileOutcome(req)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "INVALID", "decision/outcome must be MARK_COMPLETED/COMPLETED, MARK_FAILED/FAILED, or MARK_CANCELLED/CANCELLED")
		return
	}
	evidence := strings.TrimSpace(cmp.Or(req.Reason, req.Evidence))
	if evidence == "" {
		evidence = "reconciled by thread owner"
	}

	ctx := r.Context()
	th, err := s.repo.GetThread(ctx, tid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if !isAdminPrincipal(p) && th.UserID != p.UserID {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "thread ownership or admin role required for reconciliation")
		return
	}

	s.reconcileStepCore(w, r, p, th, tid, stepID, outcome, evidence, req.ResultSummary)
}

func (s *PublicServer) handleAdminReconcile(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	// Invariant I6: Only HUMAN_ORIGIN admin can reconcile D5 UNKNOWN steps via /admin.
	if err := requireAdminPrincipal(p); err != nil {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "admin HUMAN_ORIGIN required for reconciliation")
		return
	}

	tid := r.PathValue("tid")
	stepID := r.PathValue("step_id")

	var req reconcileReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	outcome, ok := normalizeReconcileOutcome(req)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "INVALID", "outcome must be COMPLETED, FAILED, or CANCELLED")
		return
	}
	evidence := strings.TrimSpace(cmp.Or(req.Evidence, req.Reason))
	if evidence == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "evidence is required")
		return
	}

	ctx := r.Context()
	th, err := s.repo.GetThread(ctx, tid)
	if err != nil {
		mapError(w, r, err)
		return
	}

	s.reconcileStepCore(w, r, p, th, tid, stepID, outcome, evidence, req.ResultSummary)
}

func (s *PublicServer) reconcileStepCore(w http.ResponseWriter, r *http.Request, p seams.Principal, th *seams.Thread, tid, stepID, outcome, evidence, resultSummary string) {
	ctx := r.Context()
	if err := s.repo.ReconcileUnknownStep(ctx, tid, stepID, outcome, p.UserID, evidence, resultSummary); err != nil {
		mapError(w, r, err)
		return
	}

	unknownCount, err := s.repo.CountUnknownStepsForThread(ctx, tid)
	if err != nil {
		mapError(w, r, err)
		return
	}

	// Re-read thread to see current lifecycle status.
	th, err = s.repo.GetThread(ctx, tid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	finalLifecycle := th.LifecycleStatus

	if unknownCount == 0 {
		if th.LifecycleStatus == "QUARANTINED_UNKNOWN" {
			// Invariant I8: Once all UNKNOWN steps are reconciled, advance QUARANTINED_UNKNOWN -> ARCHIVING -> REMOVED.
			if bot, bErr := s.repo.GetBotByThread(ctx, tid); bErr == nil && bot != nil {
				if err := s.archiveAndRemoveBot(ctx, bot); err != nil {
					mapError(w, r, err)
					return
				}
			} else {
				_ = s.repo.SetThreadLifecycle(ctx, tid, "ARCHIVING")
				s.releaseThreadMounts(ctx, th.UserID, th.SessionID, tid)
				_ = s.repo.SetThreadLifecycle(ctx, tid, "REMOVED")
			}
			finalLifecycle = "REMOVED"
		} else {
			_ = s.repo.SetThreadBlockedUnknown(ctx, tid, false)
			s.wakeThread(ctx, th.UserID, th.SessionID, tid, "", "RECONCILED", 0, traceIDFromContext(ctx))
		}
	}

	// Always publish RECONCILED doorbell if an owner Brain node is listening.
	s.publishWake(ctx, seams.WakeInboxChannel(th.UserID))
	s.publishWake(ctx, seams.WakeThreadChannel(tid))
	s.publishBrainCtrl(ctx, th.UserID, th.SessionID, tid, "", "RECONCILED", 0, traceIDFromContext(ctx))
	s.appendSessionFeed(ctx, th.UserID, th.SessionID, "step.reconciled", map[string]any{
		"thread_id":         tid,
		"step_id":           stepID,
		"outcome":           outcome,
		"reconciled_by":     p.UserID,
		"remaining_unknown": unknownCount,
		"lifecycle_status":  finalLifecycle,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"thread_id":         tid,
		"step_id":           stepID,
		"outcome":           outcome,
		"reconciled_by":     p.UserID,
		"remaining_unknown": unknownCount,
		"lifecycle_status":  finalLifecycle,
	})
}
