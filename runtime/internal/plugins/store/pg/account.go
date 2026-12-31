package pg

import (
	"cmp"
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// Keep worker access explicit: an empty user ID must never switch pools.
type transaction func(context.Context, func(pgx.Tx) error) error

func (s *Store) account(userID string) transaction {
	return func(ctx context.Context, fn func(pgx.Tx) error) error { return s.withUserPGX(ctx, userID, fn) }
}

func list[T any](ctx context.Context, within transaction, sql string, args ...any) ([]T, error) {
	var result []T
	err := within(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return mapPGErr(err)
		}
		result, err = pgx.CollectRows(rows, pgx.RowToStructByName[T])
		return mapPGErr(err)
	})
	return result, err
}

func one[T any](ctx context.Context, within transaction, sql string, args ...any) (*T, error) {
	var result T
	err := within(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return mapPGErr(err)
		}
		result, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[T])
		return mapPGErr(err)
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func execOne(ctx context.Context, within transaction, sql string, args ...any) error {
	return within(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sql, args...)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

func rowLimit(n int) any {
	if n <= 0 {
		return nil
	}
	return n
}

func (s *Store) ListBotsByUser(ctx context.Context, u string, hidden bool) ([]seams.Bot, error) {
	var out []seams.Bot
	err := s.withUserPGX(ctx, u, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT b.bot_id, b.user_id, b.session_id, b.thread_id, b.slug, b.is_primary, b.lifecycle_status,
       b.profile_json, b.progress_json, b.budget_micros, b.created_at, b.hidden,
       COALESCE(b.main_thread_id, b.thread_id) AS main_thread_id,
       p.payload
  FROM bots b
  LEFT JOIN LATERAL (
      SELECT e.payload
        FROM threads t
        JOIN events e ON e.thread_id = t.thread_id
       WHERE (t.owner_bot_id = b.bot_id OR t.thread_id = COALESCE(b.main_thread_id, b.thread_id))
         AND e.kind IN ('user_message', 'user.message')
         AND COALESCE(e.status, 'COMMITTED') = 'COMMITTED'
       ORDER BY t.created_at DESC, t.thread_id DESC, e.seq ASC
       LIMIT 1
  ) p ON TRUE
 WHERE b.user_id = $1 AND ($2 OR NOT b.hidden) AND b.lifecycle_status <> 'REMOVED'
 ORDER BY b.created_at, b.bot_id`, u, hidden)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var b seams.Bot
			var previewPayload json.RawMessage
			if err := rows.Scan(&b.BotID, &b.UserID, &b.SessionID, &b.ThreadID, &b.Slug, &b.IsPrimary,
				&b.LifecycleStatus, &b.ProfileJSON, &b.ProgressJSON, &b.BudgetMicros, &b.CreatedAt, &b.Hidden,
				&b.MainThreadID, &previewPayload); err != nil {
				return mapPGErr(err)
			}
			b.ThreadPreview = seams.ExtractSessionPreview(previewPayload)
			out = append(out, b)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) SetPrimaryBot(ctx context.Context, u, id string) error {
	return s.withUserPGX(ctx, u, func(tx pgx.Tx) error {
		// Serialize transfers even when there is no previous primary.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, u); err != nil {
			return mapPGErr(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE bots SET is_primary=false WHERE user_id=$1 AND is_primary`, u); err != nil {
			return mapPGErr(err)
		}
		tag, err := tx.Exec(ctx, `UPDATE bots SET is_primary=true WHERE user_id=$1 AND bot_id=$2 AND lifecycle_status='ACTIVE'`, u, id)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

func (s *Store) GetOrCreateProjectThread(ctx context.Context, u, session, id, key string) (*seams.Thread, error) {
	if key == "" {
		return nil, seams.ErrConflict
	}
	return one[seams.Thread](ctx, s.account(u), `INSERT INTO threads(thread_id,user_id,session_id,agent_name,kind,owner_bot_id,workspace_binding_key)
 SELECT $1,b.user_id,s.session_id,b.slug,'BOT_PROJECT',b.bot_id,$5 FROM bots b
 JOIN sessions s ON s.user_id=b.user_id WHERE b.user_id=$2 AND s.session_id=$3 AND b.bot_id=$4 AND b.lifecycle_status='ACTIVE'
 ON CONFLICT(owner_bot_id,workspace_binding_key) WHERE workspace_binding_key IS NOT NULL AND lifecycle_status='ACTIVE'
 DO UPDATE SET workspace_binding_key=EXCLUDED.workspace_binding_key
 RETURNING thread_id,user_id,session_id,COALESCE(parent_thread_id,'') AS parent_thread_id,agent_name,kind,lifecycle_status,
 owner_bot_id,workspace_binding_key,COALESCE(parent_step_id,'') AS parent_step_id,COALESCE(lease_owner,'') AS lease_owner,
 lease_epoch,lease_expires_at,next_ready_at,blocked_unknown,last_event_seq,created_at`, uuid.NewString(), u, session, id, key)
}

func (s *Store) AppendUserFeed(ctx context.Context, u, kind string, payload []byte) (int64, error) {
	var seq int64
	err := s.withUserPGX(ctx, u, func(tx pgx.Tx) error {
		var err error
		seq, err = appendUserFeedTx(ctx, tx, u, kind, payload)
		return err
	})
	return seq, err
}

func appendUserFeedTx(ctx context.Context, tx pgx.Tx, u, kind string, payload []byte) (int64, error) {
	var seq int64
	err := tx.QueryRow(ctx, `WITH cursor_row AS (
 INSERT INTO user_feed_cursors(user_id,last_feed_seq) VALUES ($1,1)
 ON CONFLICT(user_id) DO UPDATE SET last_feed_seq=user_feed_cursors.last_feed_seq+1 RETURNING last_feed_seq)
 INSERT INTO user_feed(user_id,feed_seq,kind,payload) SELECT $1,last_feed_seq,$2,$3 FROM cursor_row RETURNING feed_seq`, u, kind, jsonOrEmptyObj(payload)).Scan(&seq)
	return seq, mapPGErr(err)
}

func (s *Store) ListUserFeed(ctx context.Context, u string, after int64, limit int) ([]seams.UserFeedEvent, error) {
	return list[seams.UserFeedEvent](ctx, s.account(u), `SELECT user_id,feed_seq,kind,payload,created_at FROM user_feed WHERE user_id=$1 AND feed_seq>$2 ORDER BY feed_seq LIMIT $3`, u, after, rowLimit(limit))
}

func (s *Store) LatestUserFeedSeq(ctx context.Context, u string) (int64, error) {
	var seq int64
	err := s.withUserPGX(ctx, u, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `SELECT COALESCE((SELECT last_feed_seq FROM user_feed_cursors WHERE user_id=$1), 0)`, u).Scan(&seq))
	})
	return seq, err
}

func (s *Store) GetUserComputer(ctx context.Context, u string) (*seams.UserComputer, error) {
	return one[seams.UserComputer](ctx, s.account(u), `SELECT user_id,COALESCE(cloud_workspace_id,'') AS cloud_workspace_id,state,updated_at FROM user_computers WHERE user_id=$1`, u)
}

func (s *Store) UpsertUserComputer(ctx context.Context, c seams.UserComputer) error {
	return execOne(ctx, s.account(c.UserID), `INSERT INTO user_computers(user_id,cloud_workspace_id,state)
 SELECT $1,$2,$3 WHERE $2::text IS NULL OR EXISTS(SELECT 1 FROM workspaces WHERE workspace_id=$2 AND user_id=$1)
 ON CONFLICT(user_id) DO UPDATE SET cloud_workspace_id=EXCLUDED.cloud_workspace_id,state=EXCLUDED.state,updated_at=now()`, c.UserID, nullStr(c.CloudWorkspaceID), cmp.Or(c.State, "STOPPED"))
}

const dispatchColumns = `dispatch_id,user_id,sender_bot_id,source_turn_id,target_bot_id,COALESCE(target_turn_id,'') AS target_turn_id,
 request_id,status,COALESCE(result_summary,'') AS result_summary,COALESCE(report_artifact_id,'') AS report_artifact_id,
 COALESCE(shared_path,'') AS shared_path,deadline_at,COALESCE(outcome_code,'') AS outcome_code,created_at,updated_at`

func (s *Store) CreateBotDispatch(ctx context.Context, d seams.BotDispatch) (*seams.BotDispatch, error) {
	if d.DispatchID == "" {
		d.DispatchID = uuid.NewString()
	}
	return one[seams.BotDispatch](ctx, s.account(d.UserID), `INSERT INTO bot_dispatches(dispatch_id,user_id,sender_bot_id,source_turn_id,target_bot_id,target_turn_id,request_id,status,result_summary,report_artifact_id,shared_path,deadline_at,outcome_code)
 SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13 WHERE EXISTS(SELECT 1 FROM bots WHERE bot_id=$3 AND user_id=$2)
 AND EXISTS(SELECT 1 FROM bots WHERE bot_id=$5 AND user_id=$2)
 ON CONFLICT(sender_bot_id,request_id) DO UPDATE SET request_id=EXCLUDED.request_id RETURNING `+dispatchColumns,
		d.DispatchID, d.UserID, d.SenderBotID, d.SourceTurnID, d.TargetBotID, nullStr(d.TargetTurnID), d.RequestID, cmp.Or(d.Status, "QUEUED"), nullStr(d.ResultSummary), nullStr(d.ReportArtifactID), d.SharedPath, d.DeadlineAt, d.OutcomeCode)
}

func (s *Store) GetBotDispatch(ctx context.Context, id string) (*seams.BotDispatch, error) {
	return one[seams.BotDispatch](ctx, s.withWorkerPGX, `SELECT `+dispatchColumns+` FROM bot_dispatches WHERE dispatch_id=$1`, id)
}

func (s *Store) UpdateBotDispatch(ctx context.Context, d seams.BotDispatch, marker ...seams.PeerWrite) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if len(marker) > 0 {
			m := marker[0]
			if m.Guard.ThreadID != m.Event.ThreadID || m.Event.UserID != d.UserID || m.Event.TurnID != d.TargetTurnID {
				return seams.ErrForbidden
			}
			if err := verifyGuardPGX(ctx, tx, &m.Guard); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE bot_dispatches SET target_turn_id=$3,status=$4,result_summary=$5,report_artifact_id=COALESCE($6,report_artifact_id),shared_path=CASE WHEN $7<>'' THEN $7 ELSE shared_path END,deadline_at=COALESCE($8,deadline_at),outcome_code=CASE WHEN $9<>'' THEN $9 ELSE outcome_code END,updated_at=now() WHERE user_id=$1 AND dispatch_id=$2 AND status IN ('QUEUED','RUNNING')
			AND ($4 <> 'RUNNING' OR ((deadline_at IS NULL OR deadline_at > clock_timestamp()) AND (target_turn_id IS NULL OR target_turn_id=$3)))`,
			d.UserID, d.DispatchID, nullStr(d.TargetTurnID), d.Status, nullStr(d.ResultSummary), nullStr(d.ReportArtifactID), d.SharedPath, d.DeadlineAt, d.OutcomeCode)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() != 1 {
			return seams.ErrConflict
		}
		if len(marker) > 0 {
			_, err = appendThreadEventTx(ctx, tx, marker[0].Event)
		}
		return err
	})
}

func (s *Store) ListBotDispatchesByTarget(ctx context.Context, userID, targetBotID string) ([]seams.BotDispatch, error) {
	return list[seams.BotDispatch](ctx, s.account(userID), `SELECT `+dispatchColumns+` FROM bot_dispatches WHERE user_id=$1 AND target_bot_id=$2 AND status IN ('QUEUED','RUNNING') ORDER BY created_at,dispatch_id`, userID, targetBotID)
}

func (s *Store) ListBotDispatchesBySourceTurn(ctx context.Context, userID, sourceTurnID string) ([]seams.BotDispatch, error) {
	return list[seams.BotDispatch](ctx, s.account(userID), `SELECT `+dispatchColumns+` FROM bot_dispatches WHERE user_id=$1 AND source_turn_id=$2 ORDER BY created_at,dispatch_id`, userID, sourceTurnID)
}

const memoryColumns = `memory_id,user_id,kind,scope,COALESCE(bot_id,'') AS bot_id,key,content,revision,created_at,updated_at,deleted_at`

func (s *Store) ListUserMemories(ctx context.Context, u, scope, bot, q string, limit int, kinds ...string) ([]seams.UserMemory, error) {
	return list[seams.UserMemory](ctx, s.account(u), `SELECT `+memoryColumns+` FROM user_memories WHERE user_id=$1 AND deleted_at IS NULL
 AND ($2='' OR scope=$2) AND ($3='' OR bot_id=$3) AND (strpos(lower(key),lower($4))>0 OR strpos(lower(content),lower($4))>0)
 AND ($6::text[] IS NULL OR kind=ANY($6)) ORDER BY updated_at DESC,memory_id LIMIT $5`, u, scope, bot, q, rowLimit(limit), kinds)
}

func (s *Store) UpsertUserMemory(ctx context.Context, m seams.UserMemory) (*seams.UserMemory, error) {
	m.Kind = cmp.Or(m.Kind, "FACT")
	if m.Kind != "RULE" && m.Kind != "FACT" {
		return nil, seams.ErrConflict
	}
	conflict := "(memory_id)"
	if m.MemoryID == "" {
		m.MemoryID = uuid.NewString()
		conflict = "(user_id,scope,coalesce(bot_id,''),lower(key)) WHERE deleted_at IS NULL"
	}
	return one[seams.UserMemory](ctx, s.account(m.UserID), `INSERT INTO user_memories(memory_id,user_id,scope,bot_id,key,content,kind)
 SELECT $1,$2,$3,$4,$5,$6,$7 WHERE $4::text IS NULL OR EXISTS(SELECT 1 FROM bots WHERE bot_id=$4 AND user_id=$2)
 ON CONFLICT `+conflict+` DO UPDATE SET scope=EXCLUDED.scope,bot_id=EXCLUDED.bot_id,key=EXCLUDED.key,content=EXCLUDED.content,kind=EXCLUDED.kind,
 revision=user_memories.revision+1,updated_at=now() WHERE user_memories.user_id=EXCLUDED.user_id AND user_memories.deleted_at IS NULL
 RETURNING `+memoryColumns, m.MemoryID, m.UserID, cmp.Or(m.Scope, "USER"), nullStr(m.BotID), m.Key, m.Content, m.Kind)
}

func (s *Store) DeleteUserMemory(ctx context.Context, u, id string) error {
	return execOne(ctx, s.account(u), `UPDATE user_memories SET deleted_at=now(),updated_at=now(),revision=revision+1 WHERE user_id=$1 AND memory_id=$2 AND deleted_at IS NULL`, u, id)
}

const routineColumns = `routine_id,user_id,bot_id,cron_expr,timezone,execution_hint,prompt,enabled,next_fire_at,last_fire_at,revision,created_at`

func (s *Store) ListRoutines(ctx context.Context, u, bot string) ([]seams.Routine, error) {
	return list[seams.Routine](ctx, s.account(u), `SELECT `+routineColumns+` FROM routines WHERE user_id=$1 AND ($2='' OR bot_id=$2) ORDER BY created_at,routine_id`, u, bot)
}

func (s *Store) GetRoutine(ctx context.Context, u, id string) (*seams.Routine, error) {
	return one[seams.Routine](ctx, s.account(u), `SELECT `+routineColumns+` FROM routines WHERE user_id=$1 AND routine_id=$2`, u, id)
}

func (s *Store) CreateRoutine(ctx context.Context, r seams.Routine) (*seams.Routine, error) {
	if r.RoutineID == "" {
		r.RoutineID = uuid.NewString()
	}
	return one[seams.Routine](ctx, s.account(r.UserID), `INSERT INTO routines(routine_id,user_id,bot_id,cron_expr,timezone,execution_hint,prompt,enabled,next_fire_at,last_fire_at)
 SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10 WHERE EXISTS(SELECT 1 FROM bots WHERE bot_id=$3 AND user_id=$2) RETURNING `+routineColumns, r.RoutineID, r.UserID, r.BotID, r.CronExpr, cmp.Or(r.Timezone, "Asia/Shanghai"), cmp.Or(r.ExecutionHint, "CLOUD"), r.Prompt, r.Enabled, r.NextFireAt, r.LastFireAt)
}

func (s *Store) UpdateRoutine(ctx context.Context, r seams.Routine) error {
	return execOne(ctx, s.account(r.UserID), `UPDATE routines SET bot_id=$3,cron_expr=$4,timezone=$5,execution_hint=$6,prompt=$7,enabled=$8,next_fire_at=$9,last_fire_at=$10,revision=revision+1
 WHERE routine_id=$1 AND user_id=$2 AND EXISTS(SELECT 1 FROM bots WHERE bot_id=$3 AND user_id=$2)`, r.RoutineID, r.UserID, r.BotID, r.CronExpr, r.Timezone, r.ExecutionHint, r.Prompt, r.Enabled, r.NextFireAt, r.LastFireAt)
}

func (s *Store) DeleteRoutine(ctx context.Context, u, id string) error {
	return execOne(ctx, s.account(u), `DELETE FROM routines WHERE user_id=$1 AND routine_id=$2`, u, id)
}

func (s *Store) ListDueRoutines(ctx context.Context, now time.Time, limit int) ([]seams.Routine, error) {
	return list[seams.Routine](ctx, s.withWorkerPGX, `SELECT `+routineColumns+` FROM routines WHERE enabled AND next_fire_at<=$1 ORDER BY next_fire_at,routine_id LIMIT $2`, now, rowLimit(limit))
}

func (s *Store) RecordRoutineRun(ctx context.Context, r seams.RoutineRun) (bool, error) {
	var inserted bool
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO routine_runs(routine_id,scheduled_at,turn_id,status) VALUES($1,$2,$3,$4) ON CONFLICT(routine_id,scheduled_at) DO NOTHING`, r.RoutineID, r.ScheduledAt, nullStr(r.TurnID), r.Status)
		inserted = tag.RowsAffected() == 1
		return mapPGErr(err)
	})
	return inserted && err == nil, err
}

const webhookColumns = `webhook_id,user_id,channel,url,COALESCE(secret_ref,'') AS secret_ref,enabled,updated_at`

func (s *Store) ListUserWebhooks(ctx context.Context, u string) ([]seams.UserWebhook, error) {
	return list[seams.UserWebhook](ctx, s.account(u), `SELECT `+webhookColumns+` FROM user_webhooks WHERE user_id=$1 ORDER BY webhook_id`, u)
}

func (s *Store) DeleteUserWebhook(ctx context.Context, u, id string) error {
	return execOne(ctx, s.account(u), `DELETE FROM user_webhooks WHERE user_id=$1 AND webhook_id=$2`, u, id)
}

func (s *Store) UpsertUserWebhook(ctx context.Context, w seams.UserWebhook) (*seams.UserWebhook, error) {
	if w.WebhookID == "" {
		w.WebhookID = uuid.NewString()
	}
	return one[seams.UserWebhook](ctx, s.account(w.UserID), `INSERT INTO user_webhooks(webhook_id,user_id,channel,url,secret_ref,enabled) VALUES($1,$2,$3,$4,$5,$6)
 ON CONFLICT(webhook_id) DO UPDATE SET channel=EXCLUDED.channel,url=EXCLUDED.url,secret_ref=EXCLUDED.secret_ref,enabled=EXCLUDED.enabled,updated_at=now()
 WHERE user_webhooks.user_id=EXCLUDED.user_id RETURNING `+webhookColumns, w.WebhookID, w.UserID, w.Channel, w.URL, nullStr(w.SecretRef), w.Enabled)
}

func (s *Store) EnqueueNotification(ctx context.Context, n seams.NotificationItem) error {
	if n.NotifID == "" {
		n.NotifID = uuid.NewString()
	}
	var next *time.Time
	if !n.NextTryAt.IsZero() {
		next = &n.NextTryAt
	}
	return s.withUserPGX(ctx, n.UserID, func(tx pgx.Tx) error {
		return insertNotifications(ctx, tx, n, next, true)
	})
}

func notifyTx(ctx context.Context, tx pgx.Tx, n seams.NotificationItem) error {
	if n.NotifID == "" {
		return nil
	}
	return insertNotifications(ctx, tx, n, nil, false)
}

func insertNotifications(ctx context.Context, tx pgx.Tx, n seams.NotificationItem, next *time.Time, manual bool) error {
	_, err := tx.Exec(ctx, `INSERT INTO notification_outbox(notif_id,user_id,event_kind,payload,attempts,next_try_at,webhook_id)
 SELECT CASE WHEN $7 AND row_number() OVER (ORDER BY h.webhook_id)=1 THEN $1::text ELSE $1::text || ':' || h.webhook_id END,
        $2,$3,$4,$5,COALESCE($6,now()),COALESCE(h.webhook_id,'')
 FROM (VALUES (1)) AS seed(x) LEFT JOIN user_webhooks h ON h.user_id=$2 AND h.enabled
 WHERE $7 OR h.webhook_id IS NOT NULL ON CONFLICT (notif_id) DO NOTHING`, n.NotifID, n.UserID, n.EventKind, jsonOrEmptyObj(n.Payload), n.Attempts, next, manual)
	return mapPGErr(err)
}

func (s *Store) ClaimNotification(ctx context.Context, id string, attempts int, now, retryAt time.Time) (bool, error) {
	var claimed bool
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE notification_outbox SET attempts=attempts+1,next_try_at=$4 WHERE notif_id=$1 AND attempts=$2 AND delivered_at IS NULL AND next_try_at<=$3`, id, attempts, now, retryAt)
		claimed = tag.RowsAffected() == 1
		return mapPGErr(err)
	})
	return claimed, err
}

func (s *Store) ListPendingNotifications(ctx context.Context, now time.Time, limit int) ([]seams.NotificationItem, error) {
	return list[seams.NotificationItem](ctx, s.withWorkerPGX, `SELECT notif_id,user_id,event_kind,payload,attempts,next_try_at,delivered_at,created_at,webhook_id FROM notification_outbox WHERE delivered_at IS NULL AND next_try_at<=$1 ORDER BY next_try_at,notif_id LIMIT $2`, now, rowLimit(limit))
}

func (s *Store) MarkNotificationDelivered(ctx context.Context, id string, at time.Time) error {
	return execOne(ctx, s.withWorkerPGX, `UPDATE notification_outbox SET delivered_at=COALESCE(delivered_at,$2) WHERE notif_id=$1`, id, at)
}
