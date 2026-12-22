package gateway

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/king-ly01/lyon-core/internal/plugins/store/pg"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type inboxResolution struct {
	item                    seams.UserInboxItem
	interactionID, decision string
	control                 seams.ControlInboxItem
	bot                     *seams.Bot
	thread                  seams.Thread
	routine                 *seams.Routine
}

func (s *PublicServer) prepareProposal(ctx context.Context, res *inboxResolution) error {
	item := res.item
	th, err := s.repo.GetThread(ctx, item.ThreadID)
	if err != nil {
		return err
	}
	if th.UserID != item.UserID || th.SessionID != item.SessionID {
		return seams.ErrForbidden
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(item.PayloadJSON, &fields) != nil {
		return invalid("invalid proposal")
	}
	payload := item.PayloadJSON
	for _, key := range []string{"proposal", "bot", "routine", "args"} {
		if fields[key] != nil {
			payload = fields[key]
			break
		}
	}
	if item.Kind == "BOT_CREATE_PROPOSAL" {
		var req createBotReq
		if json.Unmarshal(payload, &req) != nil {
			return invalid("invalid bot proposal")
		}
		bot, thread, err := s.prepareBot(ctx, item.UserID, item.SessionID, req)
		if err != nil {
			return err
		}
		res.bot, res.thread = &bot, thread
		return nil
	}
	var req struct {
		scheduleReq
		BotID string `json:"bot_id"`
	}
	if json.Unmarshal(payload, &req) != nil {
		return invalid("invalid routine proposal")
	}
	bot, err := s.repo.GetBot(ctx, item.UserID, cmp.Or(req.BotID, item.BotID, th.OwnerBotID))
	if err != nil {
		return err
	}
	if bot.LifecycleStatus != "ACTIVE" {
		return seams.ErrConflict
	}
	rt := newRoutine(item.UserID, bot.BotID)
	if err := req.apply(&rt); err != nil {
		return err
	}
	res.routine = &rt
	return nil
}

type resolutionEvent struct {
	kind    string
	payload json.RawMessage
}

func (res inboxResolution) events() []resolutionEvent {
	var events []resolutionEvent
	add := func(kind string, data any) {
		raw, _ := json.Marshal(data)
		events = append(events, resolutionEvent{kind, raw})
	}
	if res.bot != nil {
		add("bot.created", botEvent(*res.bot))
	}
	if rt := res.routine; rt != nil {
		add("schedule.updated", map[string]any{"routine_id": rt.RoutineID, "bot_id": rt.BotID, "enabled": rt.Enabled})
	}
	it := res.item
	add("inbox.resolved", map[string]any{"item_id": it.ItemID, "item_kind": it.Kind, "thread_id": it.ThreadID, "resolved_by": it.UserID, "decision": res.decision})
	return events
}

func (s *PublicServer) commitResolution(ctx context.Context, res inboxResolution) error {
	if _, ok := s.repo.(*pg.Store); ok {
		return s.repo.WithUserTx(ctx, res.item.UserID, func(tx seams.Tx) error { return res.commitTx(ctx, tx) })
	}
	// Memory has no SQL transaction. The account lock serializes decisions; finish
	// the validated writes even if the client disconnects halfway through.
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	it := res.item
	if res.bot != nil {
		if err := s.repo.CreateBot(ctx, *res.bot, res.thread); err != nil {
			return err
		}
	}
	if res.routine != nil {
		if _, err := s.repo.CreateRoutine(ctx, *res.routine); err != nil {
			return err
		}
	}
	if res.interactionID != "" {
		if err := s.repo.ResolveInteraction(ctx, res.interactionID, "RESOLVED", it.UserID, res.control.Payload); err != nil {
			return err
		}
	}
	if it.ThreadID != "" {
		if _, _, err := s.repo.EnqueueControl(ctx, res.control); err != nil {
			return err
		}
	}
	if _, err := s.repo.ResolveUserInboxItem(ctx, it.UserID, it.ItemID, "RESOLVED", it.UserID); err != nil {
		return err
	}
	for _, e := range res.events() {
		if _, err := s.repo.AppendSessionFeed(ctx, it.UserID, it.SessionID, e.kind, e.payload); err != nil {
			return err
		}
		if _, err := s.repo.AppendUserFeed(ctx, it.UserID, e.kind, e.payload); err != nil {
			return err
		}
	}
	if len(res.events()) > 0 {
		s.publishWake(ctx, seams.WakeFeedChannel(it.UserID))
	}
	return nil
}

// Repository write methods start independent transactions. Use the user-scoped
// transaction directly so a failed insert rolls back the claim and both feeds.
func (res inboxResolution) commitTx(ctx context.Context, tx seams.Tx) error {
	it := res.item
	exec := func(sql string, args ...any) error {
		n, err := tx.Exec(ctx, sql, args...)
		if err != nil {
			return err
		}
		if n != 1 {
			return seams.ErrConflict
		}
		return nil
	}
	if err := exec(`UPDATE user_inbox_items SET status='RESOLVED',resolved_by=$1,resolved_at=now()
 WHERE user_id=$1 AND item_id=$2 AND status='OPEN'`, it.UserID, it.ItemID); err != nil {
		return err
	}
	if b := res.bot; b != nil {
		if err := exec(`INSERT INTO threads(thread_id,user_id,session_id,agent_name,owner_bot_id)
 VALUES($1,$2,$3,$4,$5)`, b.ThreadID, b.UserID, b.SessionID, b.Slug, b.BotID); err != nil {
			return err
		}
		if err := exec(`INSERT INTO bots(bot_id,user_id,session_id,thread_id,main_thread_id,slug,profile_json,budget_micros)
 VALUES($1,$2,$3,$4,$4,$5,$6,$7)`, b.BotID, b.UserID, b.SessionID, b.ThreadID, b.Slug, b.ProfileJSON, b.BudgetMicros); err != nil {
			return err
		}
	}
	if rt := res.routine; rt != nil {
		if err := exec(`INSERT INTO routines(routine_id,user_id,bot_id,cron_expr,timezone,execution_hint,prompt,enabled,next_fire_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, rt.RoutineID, rt.UserID, rt.BotID, rt.CronExpr, rt.Timezone, rt.ExecutionHint, rt.Prompt, rt.Enabled, rt.NextFireAt); err != nil {
			return err
		}
	}
	c := res.control
	if res.interactionID != "" {
		if err := exec(`UPDATE interactions SET status='RESOLVED',decision_json=$1,resolved_by=$2,resolved_at=now()
 WHERE user_id=$2 AND interaction_id=$3 AND thread_id=$4 AND status='PENDING'`, c.Payload, it.UserID, res.interactionID, it.ThreadID); err != nil {
			return err
		}
	}
	if err := exec(`INSERT INTO control_inbox(user_id,thread_id,request_id,payload_sha,turn_id,kind,payload,sender_id)
 VALUES($1,$2,$3,$4,NULLIF($5,''),'RESPOND',$6,$1)`, it.UserID, it.ThreadID, c.RequestID, c.PayloadSHA, c.TurnID, c.Payload); err != nil {
		return err
	}
	if err := exec(`UPDATE threads SET next_ready_at=now() WHERE thread_id=$1 AND user_id=$2`, it.ThreadID, it.UserID); err != nil {
		return err
	}
	for _, e := range res.events() {
		if err := exec(`WITH seq AS (UPDATE sessions SET last_feed_seq=last_feed_seq+1 WHERE user_id=$1 AND session_id=$2 RETURNING last_feed_seq)
 INSERT INTO session_feed(user_id,session_id,feed_seq,kind,payload) SELECT $1,$2,last_feed_seq,$3,$4 FROM seq`, it.UserID, it.SessionID, e.kind, e.payload); err != nil {
			return err
		}
		if err := exec(`WITH seq AS (INSERT INTO user_feed_cursors(user_id,last_feed_seq) VALUES($1,1)
 ON CONFLICT(user_id) DO UPDATE SET last_feed_seq=user_feed_cursors.last_feed_seq+1 RETURNING last_feed_seq)
 INSERT INTO user_feed(user_id,feed_seq,kind,payload) SELECT $1,last_feed_seq,$2,$3 FROM seq`, it.UserID, e.kind, e.payload); err != nil {
			return err
		}
	}
	return nil
}
