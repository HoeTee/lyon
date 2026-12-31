package pg

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func botReceipt(ctx context.Context, tx pgx.Tx, uid, scope, id, digest string) (json.RawMessage, error) {
	var stored string
	var response json.RawMessage
	err := tx.QueryRow(ctx, `SELECT payload_sha,response_json FROM idempotency_keys WHERE user_id=$1 AND scope_key=$2 AND request_id=$3`, uid, scope, id).Scan(&stored, &response)
	if err != nil {
		return nil, mapPGErr(err)
	}
	if stored != digest {
		return nil, seams.ErrConflict
	}
	return response, nil
}

func (s *Store) BotCreationReceipt(ctx context.Context, uid, scope, id, digest string) (response json.RawMessage, err error) {
	err = s.withUserPGX(ctx, uid, func(tx pgx.Tx) error {
		var e error
		response, e = botReceipt(ctx, tx, uid, scope, id, digest)
		return e
	})
	return
}

func (s *Store) CommitBotCreation(ctx context.Context, c seams.BotCreation) (response json.RawMessage, created bool, err error) {
	b := c.Bot
	err = s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		// Reserve the scoped receipt before checking quota so retries replay even at capacity.
		tag, e := tx.Exec(ctx, `INSERT INTO idempotency_keys(user_id,scope_key,request_id,payload_sha,status_code,response_json,expires_at)
 VALUES($1,$2,$3,$4,201,$5,'infinity') ON CONFLICT DO NOTHING`, b.UserID, c.Scope, c.RequestID, c.Digest, c.Response)
		if e != nil {
			return e
		}
		if tag.RowsAffected() == 0 {
			response, e = botReceipt(ctx, tx, b.UserID, c.Scope, c.RequestID, c.Digest)
			return e
		}
		var status string
		if e = tx.QueryRow(ctx, `SELECT status FROM sessions WHERE session_id = $1 AND user_id = $2 FOR UPDATE`, b.SessionID, b.UserID).Scan(&status); e != nil {
			return mapPGErr(e)
		}
		if status == "DELETED" {
			return seams.ErrNotFound
		}
		var active int
		if e = tx.QueryRow(ctx, `SELECT COUNT(*) FROM bots WHERE session_id = $1 AND user_id = $2 AND lifecycle_status <> 'REMOVED'`, b.SessionID, b.UserID).Scan(&active); e != nil {
			return mapPGErr(e)
		}
		if active >= c.MaxBotsPerSession {
			return seams.ErrQuotaExceeded
		}
		if e = insertBot(ctx, tx, b, c.Thread); e != nil {
			return e
		}
		for _, m := range c.Memories {
			if _, e = tx.Exec(ctx, `INSERT INTO user_memories(memory_id,user_id,scope,bot_id,key,content,kind) VALUES($1,$2,'BOT',$3,$4,$5,COALESCE(NULLIF($6,''),'FACT'))`, m.MemoryID, b.UserID, b.BotID, m.Key, m.Content, m.Kind); e != nil {
				return mapPGErr(e)
			}
		}
		for _, r := range c.Routines {
			if _, e = tx.Exec(ctx, `INSERT INTO routines(routine_id,user_id,bot_id,cron_expr,timezone,execution_hint,prompt,enabled,next_fire_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, r.RoutineID, b.UserID, b.BotID, r.CronExpr, r.Timezone, r.ExecutionHint, r.Prompt, r.Enabled, r.NextFireAt); e != nil {
				return mapPGErr(e)
			}
		}
		response, created = c.Response, true
		return nil
	})
	return
}
