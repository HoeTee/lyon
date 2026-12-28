package pg

import (
	"context"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// Repository write methods start independent transactions. Use the user-scoped
// transaction directly so a failed insert rolls back the claim and both feeds.
func (s *Store) CommitResolution(ctx context.Context, res seams.InboxResolution) error {
	return s.WithUserTx(ctx, res.Item.UserID, func(tx seams.Tx) error {
		it := res.Item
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
		// Match the thread-first lock order of cancellation and fenced desktop redirection.
		if it.ThreadID != "" {
			if err := exec(`UPDATE threads SET next_ready_at=now() WHERE thread_id=$1 AND user_id=$2`, it.ThreadID, it.UserID); err != nil {
				return err
			}
		}
		if err := exec(`UPDATE user_inbox_items SET status='RESOLVED',resolved_by=$1,resolved_at=now()
 WHERE user_id=$1 AND item_id=$2 AND status='OPEN'`, it.UserID, it.ItemID); err != nil {
			return err
		}
		if b := res.Bot; b != nil {
			if err := exec(`INSERT INTO threads(thread_id,user_id,session_id,agent_name,owner_bot_id)
 VALUES($1,$2,$3,$4,$5)`, b.ThreadID, b.UserID, b.SessionID, b.Slug, b.BotID); err != nil {
				return err
			}
			if err := exec(`INSERT INTO bots(bot_id,user_id,session_id,thread_id,main_thread_id,slug,profile_json,budget_micros)
 VALUES($1,$2,$3,$4,$4,$5,$6,$7)`, b.BotID, b.UserID, b.SessionID, b.ThreadID, b.Slug, b.ProfileJSON, b.BudgetMicros); err != nil {
				return err
			}
		}
		if rt := res.Routine; rt != nil {
			if err := exec(`INSERT INTO routines(routine_id,user_id,bot_id,cron_expr,timezone,execution_hint,prompt,enabled,next_fire_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, rt.RoutineID, rt.UserID, rt.BotID, rt.CronExpr, rt.Timezone, rt.ExecutionHint, rt.Prompt, rt.Enabled, rt.NextFireAt); err != nil {
				return err
			}
		}
		c := res.Control
		if res.InteractionID != "" {
			if err := exec(`UPDATE interactions SET status='RESOLVED',decision_json=$1,resolved_by=$2,resolved_at=now()
 WHERE user_id=$2 AND interaction_id=$3 AND thread_id=$4 AND status='PENDING'`, c.Payload, it.UserID, res.InteractionID, it.ThreadID); err != nil {
				return err
			}
		}
		if it.ThreadID != "" {
			if err := exec(`INSERT INTO control_inbox(user_id,thread_id,request_id,payload_sha,turn_id,kind,payload,sender_id)
 VALUES($1,$2,$3,$4,NULLIF($5,''),'RESPOND',$6,$1)`, it.UserID, it.ThreadID, c.RequestID, c.PayloadSHA, c.TurnID, c.Payload); err != nil {
				return err
			}
		}
		for _, e := range res.Events {
			if err := exec(`WITH seq AS (UPDATE sessions SET last_feed_seq=last_feed_seq+1 WHERE user_id=$1 AND session_id=$2 RETURNING last_feed_seq)
 INSERT INTO session_feed(user_id,session_id,feed_seq,kind,payload) SELECT $1,$2,last_feed_seq,$3,$4 FROM seq`, it.UserID, it.SessionID, e.Kind, e.Payload); err != nil {
				return err
			}
			if err := exec(`WITH seq AS (INSERT INTO user_feed_cursors(user_id,last_feed_seq) VALUES($1,1)
 ON CONFLICT(user_id) DO UPDATE SET last_feed_seq=user_feed_cursors.last_feed_seq+1 RETURNING last_feed_seq)
 INSERT INTO user_feed(user_id,feed_seq,kind,payload) SELECT $1,last_feed_seq,$2,$3 FROM seq`, it.UserID, e.Kind, e.Payload); err != nil {
				return err
			}
		}
		return nil
	})
}
