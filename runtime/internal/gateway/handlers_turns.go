package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

type createTurnReq struct {
	ReplyTo               *seams.ReplyTo `json:"reply_to,omitempty"`
	RequestID             string         `json:"request_id"`
	Input                 string         `json:"input"`
	ExecutionHint         string         `json:"execution_hint,omitempty"` // AUTO | LOCAL | CLOUD
	TargetWorkspaceID     string         `json:"target_workspace_id,omitempty"`
	Options               map[string]any `json:"options,omitempty"`
	AttachmentArtifactIDs []string       `json:"attachment_artifact_ids,omitempty"`
}

type createTurnResp struct {
	TurnID   string `json:"turn_id"`
	ThreadID string `json:"thread_id"`
	Status   string `json:"status"`
	Cursor   int64  `json:"cursor"`
}

func (s *PublicServer) handleCreateTurn(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	tid := r.PathValue("tid")

	th, err := s.getAuthorizedThread(r.Context(), p, tid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if th.LifecycleStatus != "ACTIVE" {
		writeError(w, r, http.StatusConflict, "CONFLICT", "thread is not active")
		return
	}

	var req createTurnReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	req.RequestID = strings.TrimSpace(req.RequestID)
	if req.RequestID == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "request_id is required")
		return
	}
	if strings.TrimSpace(req.Input) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "input is required")
		return
	}
	if len(req.AttachmentArtifactIDs) > 16 {
		writeError(w, r, 400, "INVALID", "too many attachments")
		return
	}
	var pointIDs []string
	for _, id := range req.AttachmentArtifactIDs {
		a, err := s.repo.GetArtifact(r.Context(), p.UserID, id)
		if err != nil || a == nil || a.ArtifactID != id || a.UserID != th.UserID || a.UserID != p.UserID || (a.SessionID != "" || a.IsPointCapture()) && a.SessionID != th.SessionID {
			mapError(w, r, seams.ErrNotFound)
			return
		}
		if a.IsPointCapture() {
			pointIDs = append(pointIDs, id)
		}
	}
	hint := strings.ToUpper(strings.TrimSpace(req.ExecutionHint))
	if hint == "" {
		hint = "AUTO"
	}
	if hint != "AUTO" && hint != "LOCAL" && hint != "CLOUD" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "execution_hint must be AUTO, LOCAL, or CLOUD")
		return
	}

	if req.TargetWorkspaceID != "" {
		if _, err := s.repo.GetWorkspace(r.Context(), th.UserID, req.TargetWorkspaceID); err != nil {
			mapError(w, r, err)
			return
		}
	}
	if req.ReplyTo != nil {
		if !sanitizeReply(req.ReplyTo) {
			writeError(w, r, 400, "INVALID", "invalid reply_to")
			return
		}
		if err := s.publicMessage(r.Context(), th, req.ReplyTo.MessageID); err != nil {
			mapError(w, r, err)
			return
		}
	}
	canonicalPayload, err := json.Marshal(struct {
		ReplyTo               *seams.ReplyTo `json:"reply_to,omitempty"`
		Input                 string         `json:"input"`
		ExecutionHint         string         `json:"execution_hint"`
		TargetWorkspaceID     string         `json:"target_workspace_id,omitempty"`
		Options               map[string]any `json:"options,omitempty"`
		AttachmentArtifactIDs []string       `json:"attachment_artifact_ids,omitempty"`
	}{
		ReplyTo:           req.ReplyTo,
		Input:             req.Input,
		ExecutionHint:     hint,
		TargetWorkspaceID: req.TargetWorkspaceID, Options: req.Options,
		AttachmentArtifactIDs: req.AttachmentArtifactIDs,
	})
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", err.Error())
		return
	}
	payloadSHA := sha256Hex(canonicalPayload)

	candidateTurnID := newID("tn")
	receipt := createTurnResp{
		TurnID:   candidateTurnID,
		ThreadID: tid,
		Status:   "QUEUED",
		Cursor:   th.LastEventSeq,
	}
	receiptBytes, _ := json.Marshal(receipt)

	now := time.Now().UTC()
	existing, inserted, err := s.repo.EnqueueControl(r.Context(), seams.ControlInboxItem{
		PointArtifactIDs: pointIDs,
		UserID:           th.UserID,
		ThreadID:         tid,
		RequestID:        req.RequestID,
		PayloadSHA:       payloadSHA,
		TurnID:           candidateTurnID,
		Kind:             "SUBMIT",
		SenderKind:       senderKindFromPrincipal(p),
		SenderID:         senderIDFromPrincipal(p),
		Payload:          canonicalPayload,
		ResponseJSON:     receiptBytes,
		Status:           "PENDING",
		CreatedAt:        now,
	})
	if err != nil {
		mapError(w, r, err)
		return
	}
	if !inserted {
		if existing != nil && existing.RequestID == req.RequestID && len(existing.ResponseJSON) > 0 && json.Valid(existing.ResponseJSON) {
			writeRawJSON(w, http.StatusAccepted, existing.ResponseJSON)
			return
		}
		turnID := candidateTurnID
		if existing != nil && existing.TurnID != "" {
			turnID = existing.TurnID
		}
		writeJSON(w, http.StatusAccepted, createTurnResp{
			TurnID:   turnID,
			ThreadID: tid,
			Status:   "QUEUED",
			Cursor:   th.LastEventSeq,
		})
		return
	}

	var optionsJSON json.RawMessage
	if len(req.Options) > 0 {
		if b, mErr := json.Marshal(req.Options); mErr == nil {
			optionsJSON = b
		}
	}

	// If thread is currently idle (no active turn), create Turn(QUEUED) immediately.
	if _, activeErr := s.repo.GetActiveTurn(r.Context(), tid); errors.Is(activeErr, seams.ErrNotFound) {
		_ = s.repo.CreateTurn(r.Context(), nil, seams.Turn{
			TargetWorkspaceID: req.TargetWorkspaceID,
			ExecutionHint:     hint,
			OptionsJSON:       optionsJSON,
			TurnID:            candidateTurnID,
			UserID:            th.UserID,
			ThreadID:          tid,
			Status:            "QUEUED",
			Revision:          1,
			Serial:            0,
			MaxRetries:        3,
			CreatedAt:         now,
			UpdatedAt:         now,
		})
	}

	s.wakeThread(r.Context(), th.UserID, th.SessionID, tid, candidateTurnID, "WAKE_UP", 0, traceIDFromContext(r.Context()))
	writeJSON(w, http.StatusAccepted, receipt)
}

type controlTurnReq struct {
	RequestID        string `json:"request_id"`
	Kind             string `json:"kind"` // STEER | CANCEL | PAUSE | RESUME
	Text             string `json:"text,omitempty"`
	ExpectedRevision *int64 `json:"expected_revision,omitempty"`
}

func (s *PublicServer) handleControlTurn(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	tid := r.PathValue("tid")
	turnID := r.PathValue("turn_id")

	th, err := s.getAuthorizedThread(r.Context(), p, tid)
	if err != nil {
		mapError(w, r, err)
		return
	}

	var req controlTurnReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	req.RequestID = strings.TrimSpace(req.RequestID)
	if req.RequestID == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "request_id is required")
		return
	}
	kind := strings.ToUpper(strings.TrimSpace(req.Kind))
	switch kind {
	case "STEER", "CANCEL", "PAUSE", "RESUME":
	default:
		writeError(w, r, http.StatusBadRequest, "INVALID", "kind must be STEER, CANCEL, PAUSE, or RESUME")
		return
	}
	if kind == "STEER" && strings.TrimSpace(req.Text) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "text is required for STEER")
		return
	}

	turn, err := s.repo.GetTurnOrPending(r.Context(), th.UserID, tid, turnID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	receipt := func(t *seams.Turn) {
		writeJSON(w, 200, map[string]any{"request_id": req.RequestID, "turn_id": t.TurnID, "thread_id": tid, "kind": kind, "status": t.Status, "revision": t.Revision, "serial": t.Serial})
	}
	if turn.Terminal() {
		if kind == "CANCEL" {
			receipt(turn)
		} else {
			writeError(w, r, 409, "TURN_ALREADY_TERMINAL", "turn has already finished")
		}
		return
	}

	// Optimistic concurrency guard on expected_revision -> 409 CONFLICT on mismatch.
	if req.ExpectedRevision != nil && turn.Revision != *req.ExpectedRevision {
		writeError(w, r, http.StatusConflict, "CONFLICT", "expected_revision mismatch")
		return
	}

	payloadBytes, _ := json.Marshal(struct {
		Kind             string `json:"kind"`
		Text             string `json:"text,omitempty"`
		ExpectedRevision *int64 `json:"expected_revision,omitempty"`
	}{
		Kind:             kind,
		Text:             req.Text,
		ExpectedRevision: req.ExpectedRevision,
	})
	payloadSHA := sha256Hex(append([]byte(turnID+":"), payloadBytes...))

	existing, inserted, err := s.repo.EnqueueControl(r.Context(), seams.ControlInboxItem{
		ExpectedRevision: req.ExpectedRevision,
		UserID:           th.UserID,
		ThreadID:         tid,
		RequestID:        req.RequestID,
		PayloadSHA:       payloadSHA,
		TurnID:           turnID,
		Kind:             kind,
		SenderKind:       senderKindFromPrincipal(p),
		SenderID:         senderIDFromPrincipal(p),
		Payload:          payloadBytes,
		Status:           "PENDING",
		CreatedAt:        time.Now().UTC(),
	})
	if err != nil {
		if kind == "CANCEL" && errors.Is(err, seams.ErrConflict) {
			if latest, e := s.repo.GetTurn(r.Context(), turnID); e == nil && latest.Terminal() {
				receipt(latest)
				return
			}
		}
		mapError(w, r, err)
		return
	}
	if !inserted {
		if existing != nil && len(existing.ResponseJSON) > 0 && json.Valid(existing.ResponseJSON) {
			writeRawJSON(w, http.StatusOK, existing.ResponseJSON)
			return
		}
		receipt(turn)
		return
	}

	ctx := r.Context()
	traceID := traceIDFromContext(ctx)
	curTurn := *turn

	switch kind {
	case "CANCEL":
		// EnqueueControl commits the cancellation and scoped cleanup in the same transaction.
		updated, err := s.repo.GetTurn(ctx, turnID)
		if err != nil {
			mapError(w, r, err)
			return
		}
		curTurn = *updated
		if curTurn.Status != "CANCELLED" {
			receipt(updated)
			return
		}
		// Publish directed CANCEL to owner Brain node.
		s.publishBrainCtrl(ctx, th.UserID, th.SessionID, tid, turnID, "CANCEL", curTurn.Serial, traceID)
		// Cancel any in-flight workspace PGIDs immediately.
		if pendingSteps, pErr := s.repo.ListPendingStepsForTurn(ctx, turnID); pErr == nil && s.execHost != nil {
			for _, st := range pendingSteps {
				if st.WorkspaceID != "" && st.StepID != "" {
					_ = s.execHost.Cancel(ctx, st.WorkspaceID, tid, st.StepID)
				}
			}
		}

	case "PAUSE":
		if curTurn.Status == "QUEUED" || curTurn.Status == "WAITING" {
			curTurn.Status = "PAUSED"
			curTurn.Revision++
			_ = s.repo.UpdateTurn(ctx, nil, curTurn)
		}
		s.publishBrainCtrl(ctx, th.UserID, th.SessionID, tid, turnID, "PAUSE", curTurn.Serial, traceID)

	case "RESUME":
		if curTurn.Status == "PAUSED" {
			curTurn.Status = "QUEUED"
			curTurn.Revision++
			_ = s.repo.UpdateTurn(ctx, nil, curTurn)
		}
		s.wakeThread(ctx, th.UserID, th.SessionID, tid, turnID, "RESUME", curTurn.Serial, traceID)

	case "STEER":
		s.wakeThread(ctx, th.UserID, th.SessionID, tid, turnID, "WAKE_UP", curTurn.Serial, traceID)
	}

	receipt(&curTurn)
}

type compactThreadReq struct {
	RequestID string `json:"request_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type threadCommandReq struct {
	Command string `json:"command"`
	Args    string `json:"args,omitempty"`
	Realm   string `json:"realm,omitempty"`
	UserID  string `json:"user_id,omitempty"`
}

// POST /v1/threads/{tid}/commands
func (s *PublicServer) handleThreadCommand(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	tid := r.PathValue("tid")

	if _, err := s.getAuthorizedThread(r.Context(), p, tid); err != nil {
		mapError(w, r, err)
		return
	}

	var req threadCommandReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	cmd := strings.TrimSpace(req.Command)
	if cmd == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "command is required")
		return
	}
	writeError(w, r, http.StatusNotFound, "UNKNOWN_PLUGIN_COMMAND", "unknown plugin command: "+cmd)
}

func (s *PublicServer) handleCompactThread(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	tid := r.PathValue("tid")

	th, err := s.getAuthorizedThread(r.Context(), p, tid)
	if err != nil {
		mapError(w, r, err)
		return
	}

	var req compactThreadReq
	if err := decodeStrictJSON(r, &req, true); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" {
		reqID = newID("compact")
	}

	payload, _ := json.Marshal(map[string]any{
		"action": "compact",
		"reason": req.Reason,
	})
	_, _, err = s.repo.EnqueueControl(r.Context(), seams.ControlInboxItem{
		UserID:     th.UserID,
		ThreadID:   tid,
		RequestID:  reqID,
		PayloadSHA: sha256Hex(payload),
		Kind:       "SYSTEM_EVENT",
		SenderKind: senderKindFromPrincipal(p),
		SenderID:   senderIDFromPrincipal(p),
		Payload:    payload,
		Status:     "PENDING",
		CreatedAt:  time.Now().UTC(),
	})
	if err != nil {
		mapError(w, r, err)
		return
	}

	s.wakeThread(r.Context(), th.UserID, th.SessionID, tid, "", "WAKE_UP", 0, traceIDFromContext(r.Context()))
	writeJSON(w, http.StatusAccepted, map[string]any{
		"thread_id":  tid,
		"request_id": reqID,
		"status":     "QUEUED",
	})
}

func (s *PublicServer) handleThreadSnapshot(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	tid := r.PathValue("tid")

	th, err := s.getAuthorizedThread(r.Context(), p, tid)
	if err != nil {
		mapError(w, r, err)
		return
	}

	messages, err := s.recentMessages(r.Context(), th, 0, 50)
	if err != nil {
		mapError(w, r, err)
		return
	}
	var lastSeq int64
	snapshotJSON := json.RawMessage(`{}`)
	if proj, err := s.repo.GetProjection(r.Context(), th.UserID, tid); err == nil && proj != nil {
		lastSeq = proj.LastSeq
		if len(proj.SnapshotJSON) > 0 {
			snapshotJSON = proj.SnapshotJSON
		}
	} else if err != nil && !errors.Is(err, seams.ErrNotFound) {
		mapError(w, r, err)
		return
	}

	var latestTurn *seams.Turn
	if active, err := s.repo.GetActiveTurn(r.Context(), tid); err == nil && active != nil {
		latestTurn = active
	} else if turns, err := s.repo.ListTurnsByThread(r.Context(), tid); err == nil && len(turns) > 0 {
		t := turns[len(turns)-1]
		latestTurn = &t
	}

	var cursor struct {
		Delta string `json:"delta_cursor"`
	}
	_ = json.Unmarshal(snapshotJSON, &cursor)
	if cursor.Delta == "" {
		cursor.Delta = "0-0"
	}
	var turnID string
	var revision int64
	status := "IDLE"
	if latestTurn != nil {
		turnID, revision, status = latestTurn.TurnID, latestTurn.Revision, latestTurn.Status
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"thread_id": tid, "session_id": th.SessionID, "applied_seq": lastSeq, "last_seq": lastSeq,
		"turn": latestTurn, "turn_id": turnID, "revision": revision, "status": status, "turn_status": status,
		"lifecycle_status": th.LifecycleStatus, "blocked_unknown": th.BlockedUnknown,
		"messages": messages,
		"snapshot": snapshotJSON, "snapshot_json": snapshotJSON, "delta_cursor": cursor.Delta,
	})
}

// Older committed events predate the payload field; consult only their owning turn.
func (s *PublicServer) originalRequestID(ctx context.Context, e seams.ThreadEvent, id string) string {
	if id != "" || e.TurnID == "" || s.repo == nil {
		return id
	}
	if t, err := s.repo.GetTurn(ctx, e.TurnID); err == nil && t != nil && t.ThreadID == e.ThreadID && t.UserID == e.UserID {
		return t.RequestID
	}
	return ""
}
