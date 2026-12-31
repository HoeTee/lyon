package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

// PeerOrigin is runtime metadata, never decoded from model arguments or human input.
type PeerOrigin struct {
	FromBotID    string `json:"from_bot_id,omitempty"`
	ToBotID      string `json:"to_bot_id,omitempty"`
	FromThreadID string `json:"from_thread_id,omitempty"`
	RequestID    string `json:"request_id,omitempty"`
	SourceTurnID string `json:"source_turn_id,omitempty"`
	Origin       string `json:"origin,omitempty"`
	Subtype      string `json:"subtype,omitempty"`
}

type peerEnvelope struct {
	PeerOrigin
	FromSlug string `json:"from_slug"`
	Content  string `json:"content"`
	HopCount int    `json:"hop_count"`
}

func delegatedTurn(ctx context.Context) bool {
	tc := getToolExecCtx(ctx)
	return tc != nil && tc.delegated
}

func peerSendError(err error) (*middleware.ToolResp, error) {
	if errors.Is(err, seams.ErrFenced) {
		return nil, err
	}
	return &middleware.ToolResp{IsError: true, ErrorCode: "BOT_SEND_FAILED", Output: err.Error()}, nil
}

func (b *Brain) deliverTask(ctx context.Context, req *middleware.ToolReq, target *seams.Bot, id, text string, hop, timeout int) error {
	sender, err := b.Repo.GetBotByThread(ctx, req.ThreadID)
	if err != nil {
		return err
	}
	if sender.UserID != req.UserID || sender.BotID == target.BotID || target.UserID != req.UserID {
		return seams.ErrForbidden
	}
	thread, err := b.Repo.GetThread(ctx, target.ThreadID)
	if err != nil {
		return err
	}
	if thread.UserID != req.UserID || thread.LifecycleStatus != "ACTIVE" || thread.BlockedUnknown {
		return fmt.Errorf("bot unavailable")
	}
	if req.LeaseGuard == nil || req.LeaseGuard.ThreadID != req.ThreadID {
		return seams.ErrFenced
	}
	if err := b.Repo.ExtendLease(ctx, *req.LeaseGuard); err != nil {
		return err
	}
	// A send back to the delegator is the result of this request. Keep it in
	// the same batch instead of creating a reverse dispatch and a second wake.
	pending, err := b.Repo.ListBotDispatchesByTarget(ctx, req.UserID, sender.BotID)
	if err != nil {
		return err
	}
	var reply *seams.BotDispatch
	for _, d := range pending {
		if d.TargetTurnID == req.TurnID && d.SenderBotID == target.BotID && d.Status == "RUNNING" {
			if reply != nil {
				return fmt.Errorf("ambiguous reply: multiple requests from this bot")
			}
			reply = &d
		}
	}
	if reply != nil {
		if reply.DeadlineAt != nil && !time.Now().Before(*reply.DeadlineAt) {
			return fmt.Errorf("dispatch expired")
		}
		reply.ResultSummary = redact.Text(text)
		return b.Repo.UpdateBotDispatch(ctx, *reply)
	}
	d, err := b.recordBotDispatch(ctx, req.UserID, sender.BotID, req.TurnID, target.BotID, id, timeout)
	if err != nil {
		return err
	}
	if d.TargetBotID != target.BotID || d.SourceTurnID != req.TurnID {
		return seams.ErrConflict
	}
	origin := PeerOrigin{FromBotID: sender.BotID, ToBotID: target.BotID, FromThreadID: req.ThreadID, SourceTurnID: req.TurnID, RequestID: id, Origin: "INFORMATION_ONLY", Subtype: "task"}
	payload, _ := json.Marshal(peerEnvelope{origin, sender.Slug, WrapProvenance("bot:"+sender.Slug, "bot_message", origin.Origin, text), hop})
	marker := peerWrite(*req.LeaseGuard, req.TurnID, "message_to_bot", target, id)
	targetTurnID := "trn_" + d.DispatchID
	// The runner can poll the inbox even before a wake. Serialize delivery
	// through QUEUED publication with the target's turn claim.
	defer b.lockProgress(target.BotID)()
	err = b.Repo.DeliverCrossBotMessage(ctx, req.ThreadID, target.ThreadID, seams.ControlInboxItem{TurnID: targetTurnID, UserID: req.UserID, ThreadID: target.ThreadID, RequestID: id, Kind: "BOT_MESSAGE", SenderKind: "BOT", SenderID: sender.BotID, HopCount: hop, Payload: payload, Status: "PENDING", CreatedAt: time.Now().UTC()}, marker)
	if err != nil {
		if d.Status == "QUEUED" && !errors.Is(err, seams.ErrConflict) {
			d.Status, d.OutcomeCode = "FAILED", "FAILED"
			_ = b.Repo.UpdateBotDispatch(ctx, *d)
		}
		return err
	}
	if d.Status == "QUEUED" {
		b.setProgressLocked(ctx, &seams.Turn{UserID: req.UserID, ThreadID: target.ThreadID, TurnID: targetTurnID}, progressUpdate{status: "QUEUED"})
	}
	b.publishWake(ctx, seams.WakeThreadChannel(req.ThreadID))
	b.publishWake(ctx, seams.WakeFeedChannel(req.UserID))
	return nil
}

func peerWrite(guard seams.LeaseGuard, turn, kind string, peer *seams.Bot, id string) seams.PeerWrite {
	payload, _ := json.Marshal(map[string]string{"kind": kind, "peer_bot_id": peer.BotID, "peer_slug": peer.Slug, "peer_display_name": botLabel(*peer), "delivery_id": id})
	return seams.PeerWrite{Guard: guard, Event: seams.ThreadEvent{UserID: peer.UserID, ThreadID: guard.ThreadID, TurnID: turn, Kind: kind, Status: "COMMITTED", Payload: payload}}
}

// Only the thread's leased runner writes its markers. Replaying a consumed
// delivery after an interrupted inbox acknowledgement is harmless.
func (b *Brain) appendPeerMarker(ctx context.Context, guard *seams.LeaseGuard, uid, turn, kind string, peer *seams.Bot, id string) error {
	if guard == nil || guard.ThreadID == "" {
		return seams.ErrFenced
	}
	if peer == nil || peer.UserID != uid || id == "" {
		return seams.ErrForbidden
	}
	var duplicate bool
	if err := b.walkEvents(ctx, guard.ThreadID, func(e seams.ThreadEvent) {
		if e.Kind != kind {
			return
		}
		var p struct {
			DeliveryID string `json:"delivery_id"`
		}
		if json.Unmarshal(e.Payload, &p) == nil && p.DeliveryID == id {
			duplicate = true
		}
	}); err != nil || duplicate {
		return err
	}
	_, err := b.Repo.AppendThreadEvent(ctx, guard, peerWrite(*guard, turn, kind, peer, id).Event)
	if err == nil {
		b.publishWake(ctx, seams.WakeThreadChannel(guard.ThreadID))
	}
	return err
}

var errStalePeerTask = errors.New("stale peer task")

func (b *Brain) claimIdlePeer(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, th *seams.Thread, it seams.ControlInboxItem) (*resumePlan, error) {
	// Reserve a stable ID so a retry after binding the dispatch but before
	// creating the turn can finish the same claim.
	id := it.TurnID
	if id == "" {
		id = "trn_" + uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("peer:%s:%d", lt.ThreadID, it.ID))).String()
	}
	var turn *seams.Turn
	err := b.consumePeerWithClaim(ctx, guard, lt, id, it, func() error {
		var err error
		turn, err = b.createOrClaimTurn(ctx, guard, lt, th, id, it.Payload)
		return err
	})
	if err != nil && !errors.Is(err, errStalePeerTask) {
		return nil, err
	}
	if err := b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil); err != nil {
		return nil, err
	}
	if turn == nil {
		return nil, nil
	}
	return &resumePlan{turn: turn, hopCount: it.HopCount}, nil
}

func (b *Brain) consumePeer(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, turn string, it seams.ControlInboxItem) error {
	return b.consumePeerWithClaim(ctx, guard, lt, turn, it, nil)
}

func (b *Brain) consumePeerWithClaim(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, turn string, it seams.ControlInboxItem, claim func() error) error {
	var env peerEnvelope
	if err := json.Unmarshal(it.Payload, &env); err != nil {
		return err
	}
	target, err := b.Repo.GetBotByThread(ctx, lt.ThreadID)
	if err != nil {
		return err
	}
	if it.SenderKind != "BOT" || it.UserID != lt.UserID || target.UserID != lt.UserID || it.ThreadID != lt.ThreadID {
		return seams.ErrForbidden
	}
	// A crash can leave a committed model input with an unacknowledged inbox row.
	var consumed bool
	if err := b.walkEvents(ctx, lt.ThreadID, func(e seams.ThreadEvent) {
		if e.Kind != "bot_message" || e.TurnID != turn {
			return
		}
		var prev PeerOrigin
		if json.Unmarshal(e.Payload, &prev) == nil && prev.RequestID == it.RequestID && prev.FromBotID == it.SenderID {
			consumed = true
		}
	}); err != nil || consumed {
		return err
	}
	origin := PeerOrigin{FromBotID: it.SenderID, ToBotID: target.BotID, RequestID: it.RequestID, Origin: "INFORMATION_ONLY", Subtype: "task"}
	slug, what := "dispatch", "bot_batch_report"
	if env.Subtype != "task" && it.SenderID == "dispatch" && it.RequestID == "botbatch:"+env.SourceTurnID {
		if claim != nil {
			if err := claim(); err != nil {
				return err
			}
		}
		origin.Subtype, origin.SourceTurnID = "batch", env.SourceTurnID
		ds, err := b.Repo.ListBotDispatchesBySourceTurn(ctx, lt.UserID, env.SourceTurnID)
		if err != nil {
			return err
		}
		for _, d := range ds {
			if d.SenderBotID != target.BotID || dispatchOutcomeCode(d.Status) != "OK" || strings.TrimSpace(d.ResultSummary) == "" {
				continue
			}
			peer, err := b.Repo.GetBot(ctx, lt.UserID, d.TargetBotID)
			if err != nil {
				return err
			}
			if len(ds) == 1 {
				origin.FromThreadID = peer.ThreadID
			}
			if err = b.appendPeerMarker(ctx, guard, lt.UserID, turn, "message_from_bot", peer, "return:"+d.DispatchID); err != nil {
				return err
			}
		}
	} else {
		modern := env.Subtype == "task"
		if modern && claim != nil {
			// Wait for delivery to publish QUEUED before binding the dispatch.
			defer b.lockProgress(target.BotID)()
		}
		ds, err := b.Repo.ListBotDispatchesByTarget(ctx, lt.UserID, target.BotID)
		if err != nil {
			return err
		}
		for _, d := range ds {
			if d.RequestID != it.RequestID || d.SenderBotID != it.SenderID {
				continue
			}
			if modern && (env.SourceTurnID != d.SourceTurnID || env.RequestID != d.RequestID || env.FromBotID != d.SenderBotID || env.ToBotID != target.BotID) {
				return errStalePeerTask
			}
			if (d.TargetTurnID != "" && d.TargetTurnID != turn) || (d.DeadlineAt != nil && !time.Now().Before(*d.DeadlineAt)) {
				return errStalePeerTask
			}
			source, err := b.Repo.GetTurn(ctx, d.SourceTurnID)
			if err != nil {
				return err
			}
			if modern && source.ThreadID != env.FromThreadID {
				return errStalePeerTask
			}
			// Idle claims bind before the guarded turn write, so check the
			// lease here as well before mutating the dispatch.
			if claim != nil && guard != nil {
				if err := b.Repo.ExtendLease(ctx, *guard); err != nil {
					return err
				}
			}
			if d.DeadlineAt != nil && !time.Now().Before(*d.DeadlineAt) {
				return errStalePeerTask
			}
			origin.SourceTurnID, origin.FromThreadID = d.SourceTurnID, source.ThreadID
			d.TargetTurnID, d.Status = turn, "RUNNING"
			if err = b.Repo.UpdateBotDispatch(ctx, d); err != nil {
				if errors.Is(err, seams.ErrConflict) {
					return errStalePeerTask
				}
				return err
			}
			break
		}
		// Only legacy messages may lack a dispatch. Terminal rows disappear
		// from the active target lookup even while delivery is still pending.
		if modern && origin.SourceTurnID == "" {
			return errStalePeerTask
		}
		sender, err := b.Repo.GetBot(ctx, lt.UserID, it.SenderID)
		if err != nil {
			return err
		}
		slug, what = sender.Slug, "bot_message"
		if origin.FromThreadID == "" {
			origin.FromThreadID = sender.ThreadID
		}
		if claim != nil {
			if err := claim(); err != nil {
				return err
			}
		}
		if err := b.appendPeerMarker(ctx, guard, lt.UserID, turn, "message_from_bot", sender, it.RequestID); err != nil {
			return err
		}
	}
	body := extractInboxPayloadText(it.Payload)
	if header, rest, ok := strings.Cut(body, "\n"); ok && strings.HasPrefix(header, "[From bot:") && strings.HasSuffix(header, " · INFORMATION_ONLY]") {
		body = rest
	}
	slug = strings.Join(strings.Fields(slug), " ")
	payload, _ := json.Marshal(ThreadEventPayload{PeerOrigin: origin, Role: "user", Private: true, HopCount: it.HopCount, ModelContent: WrapProvenance("bot:"+slug, what, origin.Origin, body)})
	_, err = b.Repo.AppendThreadEvent(ctx, guard, seams.ThreadEvent{ThreadID: lt.ThreadID, UserID: lt.UserID, TurnID: turn, Kind: "bot_message", Status: "COMMITTED", Payload: payload})
	return err
}
