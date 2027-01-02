package pg

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// --- AuditSink ---

func (s *Store) WriteRedacted(ctx context.Context, rec seams.AuditRecord) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO audit_transcripts (
    user_id, session_id, thread_id, bot_id, turn_id, trace_id, model, kind,
    redacted, tokens_in, tokens_out, cached_tokens, cost_micros
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
			rec.UserID, rec.SessionID, rec.ThreadID, nullStr(rec.BotID), nullStr(rec.TurnID),
			nullStr(rec.TraceID), nullStr(rec.Model), rec.Kind,
			jsonOrEmptyObj(rec.RedactedJSON), rec.TokensIn, rec.TokensOut, rec.CachedTokens, rec.CostMicros,
		)
		return mapPGErr(err)
	})
}

// --- Sessions & Workspaces ---

func (s *Store) CreateSessionWithPrimaryBot(ctx context.Context, userID string, sess seams.Session, primaryBot seams.Bot, mainThread seams.Thread, ws *seams.Workspace) error {
	return s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		status := sess.Status
		if status == "" {
			status = "OPEN"
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO sessions (session_id, user_id, default_workspace_id, cloud_workspace_id, channel_json, status)
VALUES ($1,$2,$3,$4,$5,$6)`,
			sess.SessionID, userID, nullStr(sess.DefaultWorkspaceID), nullStr(sess.CloudWorkspaceID),
			jsonOrEmptyObj(sess.ChannelJSON), status,
		); err != nil {
			return mapPGErr(err)
		}

		if ws != nil {
			profile := ws.PolicyProfile
			if profile == "" {
				profile = "default"
			}
			wsSessID := ws.SessionID
			if wsSessID == "" {
				wsSessID = sess.SessionID
			}
			if _, err := tx.Exec(ctx, `
INSERT INTO workspaces (workspace_id, user_id, session_id, execution_kind, provisioner, status, local_root_hint, os_arch, policy_profile, last_seen_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
				ws.WorkspaceID, userID, nullStr(wsSessID), ws.ExecutionKind, ws.Provisioner, ws.Status,
				nullStr(ws.LocalRootHint), nullStr(ws.OSArch), profile, ws.LastSeenAt,
			); err != nil {
				return mapPGErr(err)
			}
			if ws.ExecutionKind == "CLOUD" && sess.CloudWorkspaceID == ws.WorkspaceID {
				if _, err := tx.Exec(ctx, `INSERT INTO user_computers(user_id,cloud_workspace_id,state) VALUES($1,$2,$3)
    ON CONFLICT(user_id) DO UPDATE SET cloud_workspace_id=EXCLUDED.cloud_workspace_id,state=EXCLUDED.state WHERE user_computers.cloud_workspace_id IS NULL`, userID, ws.WorkspaceID, ws.Status); err != nil {
					return mapPGErr(err)
				}
			}
		}

		kind := mainThread.Kind
		if kind == "" {
			kind = "BOT_MAIN"
		}
		life := mainThread.LifecycleStatus
		if life == "" {
			life = "ACTIVE"
		}
		agentName := mainThread.AgentName
		if agentName == "" {
			agentName = "default"
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO threads (thread_id, user_id, session_id, parent_thread_id, agent_name, kind, lifecycle_status, owner_bot_id, parent_step_id, next_ready_at, workspace_binding_key)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			mainThread.ThreadID, userID, sess.SessionID, nullStr(mainThread.ParentThreadID), agentName,
			kind, life, nullStr(mainThread.OwnerBotID), nullStr(mainThread.ParentStepID), mainThread.NextReadyAt, nullStr(mainThread.WorkspaceBindingKey),
		); err != nil {
			return mapPGErr(err)
		}

		botLife := primaryBot.LifecycleStatus
		if botLife == "" {
			botLife = "ACTIVE"
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO bots (bot_id, user_id, session_id, thread_id, slug, is_primary, lifecycle_status, profile_json, progress_json, budget_micros, hidden, main_thread_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
ON CONFLICT (bot_id) DO NOTHING`,
			primaryBot.BotID, userID, sess.SessionID, mainThread.ThreadID, primaryBot.Slug, primaryBot.IsPrimary,
			botLife, jsonOrEmptyObj(primaryBot.ProfileJSON), jsonOrEmptyObj(primaryBot.ProgressJSON), primaryBot.BudgetMicros, primaryBot.Hidden, cmp.Or(primaryBot.MainThreadID, mainThread.ThreadID),
		); err != nil {
			return mapPGErr(err)
		}
		return nil
	})
}

func (s *Store) ListSessions(ctx context.Context, userID string) ([]seams.Session, error) {
	var out []seams.Session
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT s.session_id, s.user_id, COALESCE(s.default_workspace_id,''), COALESCE(s.cloud_workspace_id,''),
       s.channel_json, s.status, s.last_feed_seq, s.created_at,
       COALESCE(p.payload, '{}'::jsonb)
  FROM sessions s
  LEFT JOIN LATERAL (
      SELECT e.payload
        FROM threads t
        LEFT JOIN bots b ON b.session_id = s.session_id AND (b.thread_id = t.thread_id OR b.main_thread_id = t.thread_id)
        JOIN events e ON e.thread_id = t.thread_id
       WHERE t.session_id = s.session_id
         AND e.kind IN ('user_message', 'user.message')
         AND e.status = 'COMMITTED'
       ORDER BY COALESCE(b.is_primary, FALSE) DESC,
                (COALESCE(b.lifecycle_status, 'ACTIVE') <> 'REMOVED') DESC,
                t.created_at ASC,
                t.thread_id ASC,
                e.seq ASC
       LIMIT 1
  ) p ON TRUE
 WHERE s.user_id = $1 AND s.status <> 'DELETED'
 ORDER BY s.created_at DESC`, userID)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var sess seams.Session
			var previewPayload json.RawMessage
			if err := rows.Scan(&sess.SessionID, &sess.UserID, &sess.DefaultWorkspaceID, &sess.CloudWorkspaceID,
				&sess.ChannelJSON, &sess.Status, &sess.LastFeedSeq, &sess.CreatedAt, &previewPayload); err != nil {
				return mapPGErr(err)
			}
			sess.Preview = seams.ExtractSessionPreview(previewPayload)
			out = append(out, sess)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) GetSession(ctx context.Context, userID, sessionID string) (*seams.Session, error) {
	var sess seams.Session
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT session_id, user_id, COALESCE(default_workspace_id,''), COALESCE(cloud_workspace_id,''),
       channel_json, status, last_feed_seq, created_at
  FROM sessions
 WHERE session_id = $1 AND user_id = $2 AND status <> 'DELETED'`, sessionID, userID).Scan(
			&sess.SessionID, &sess.UserID, &sess.DefaultWorkspaceID, &sess.CloudWorkspaceID,
			&sess.ChannelJSON, &sess.Status, &sess.LastFeedSeq, &sess.CreatedAt,
		))
	})
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

func (s *Store) DeleteSession(ctx context.Context, userID, sessionID string) error {
	return s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE sessions
   SET status = 'DELETED'
 WHERE session_id = $1 AND user_id = $2 AND status <> 'DELETED'`, sessionID, userID)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

func (s *Store) UpdateSessionWorkspaces(ctx context.Context, userID, sessionID, defaultWSID, cloudWSID string) error {
	return s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE sessions
   SET default_workspace_id = COALESCE(NULLIF($3,''), default_workspace_id),
       cloud_workspace_id   = COALESCE(NULLIF($4,''), cloud_workspace_id)
 WHERE session_id = $1 AND user_id = $2`, sessionID, userID, defaultWSID, cloudWSID)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

func (s *Store) CreateWorkspace(ctx context.Context, ws seams.Workspace) error {
	return s.withUserPGX(ctx, ws.UserID, func(tx pgx.Tx) error {
		profile := ws.PolicyProfile
		if profile == "" {
			profile = "default"
		}
		_, err := tx.Exec(ctx, `
INSERT INTO workspaces (workspace_id, user_id, session_id, execution_kind, provisioner, status, local_root_hint, os_arch, policy_profile, last_seen_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			ws.WorkspaceID, ws.UserID, nullStr(ws.SessionID), ws.ExecutionKind, ws.Provisioner, ws.Status,
			nullStr(ws.LocalRootHint), nullStr(ws.OSArch), profile, ws.LastSeenAt,
		)
		return mapPGErr(err)
	})
}

func (s *Store) GetWorkspace(ctx context.Context, userID, workspaceID string) (*seams.Workspace, error) {
	var ws seams.Workspace
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT workspace_id, user_id, COALESCE(session_id,''), execution_kind, provisioner, status,
       COALESCE(local_root_hint,''), COALESCE(os_arch,''), policy_profile, last_seen_at, created_at
  FROM workspaces
 WHERE workspace_id = $1 AND user_id = $2`, workspaceID, userID).Scan(
			&ws.WorkspaceID, &ws.UserID, &ws.SessionID, &ws.ExecutionKind, &ws.Provisioner, &ws.Status,
			&ws.LocalRootHint, &ws.OSArch, &ws.PolicyProfile, &ws.LastSeenAt, &ws.CreatedAt,
		))
	})
	if err != nil {
		return nil, err
	}
	return &ws, nil
}

func (s *Store) UpdateWorkspaceStatus(ctx context.Context, workspaceID, status string) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE workspaces SET status = $2, last_seen_at = now()
 WHERE workspace_id = $1`, workspaceID, status)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

// sqlListIdleCloudWorkspaces finds RUNNING/CREATING CLOUD workspaces idle past $1.
// Only ACTIVE, non-blocked_unknown threads can be claimed by Brain (matching sqlAcquireLease);
// orphaned turns on REMOVED/QUARANTINED_UNKNOWN or blocked_unknown threads must NOT pin
// cloud workspaces awake forever.
const sqlListIdleCloudWorkspaces = `
SELECT w.workspace_id, w.user_id, COALESCE(w.session_id,''), w.execution_kind, w.provisioner, w.status,
       COALESCE(w.local_root_hint,''), COALESCE(w.os_arch,''), w.policy_profile, w.last_seen_at, w.created_at
  FROM workspaces w
 WHERE w.execution_kind = 'CLOUD'
   AND w.status IN ('RUNNING', 'CREATING')
   AND COALESCE(w.last_seen_at, w.created_at) < $1
   AND NOT EXISTS (
       SELECT 1
         FROM threads th
        WHERE th.user_id = w.user_id
          AND th.lifecycle_status = 'ACTIVE'
          AND NOT th.blocked_unknown
          AND th.lease_owner IS NOT NULL
          AND th.lease_expires_at > now()
          AND (
              (w.session_id IS NOT NULL AND w.session_id <> '' AND th.session_id = w.session_id)
              OR EXISTS (
                  SELECT 1 FROM sessions s
                   WHERE s.session_id = th.session_id
                     AND (s.cloud_workspace_id = w.workspace_id OR s.default_workspace_id = w.workspace_id)
              )
              OR EXISTS (
                  SELECT 1 FROM user_computers uc
                   WHERE uc.user_id = w.user_id
                     AND uc.cloud_workspace_id = w.workspace_id
              )
          )
   )
   AND NOT EXISTS (
       SELECT 1
         FROM turns tu
         JOIN threads th ON th.thread_id = tu.thread_id
        WHERE tu.user_id = w.user_id
          AND th.lifecycle_status = 'ACTIVE'
          AND (
              (NOT th.blocked_unknown AND tu.status IN ('QUEUED', 'RUNNING', 'WAITING', 'PAUSED'))
              OR tu.updated_at >= $1
          )
          AND (
              tu.target_workspace_id = w.workspace_id
              OR (w.session_id IS NOT NULL AND w.session_id <> '' AND th.session_id = w.session_id)
              OR EXISTS (
                  SELECT 1 FROM sessions s
                   WHERE s.session_id = th.session_id
                     AND (s.cloud_workspace_id = w.workspace_id OR s.default_workspace_id = w.workspace_id)
              )
              OR EXISTS (
                  SELECT 1 FROM user_computers uc
                   WHERE uc.user_id = w.user_id
                     AND uc.cloud_workspace_id = w.workspace_id
              )
          )
   )
 ORDER BY COALESCE(w.last_seen_at, w.created_at) ASC
 LIMIT $2`

// ListIdleCloudWorkspaces returns active/creating CLOUD workspaces whose last activity
// precedes idleBefore and that have no active thread leases, no active/waiting/paused turns
// on claimable ACTIVE threads, and no recently updated turns across session,
// target_workspace_id, or user_computers bindings.
func (s *Store) ListIdleCloudWorkspaces(ctx context.Context, idleBefore time.Time, limit int) ([]seams.Workspace, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []seams.Workspace
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sqlListIdleCloudWorkspaces, idleBefore, limit)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var ws seams.Workspace
			if err := rows.Scan(
				&ws.WorkspaceID, &ws.UserID, &ws.SessionID, &ws.ExecutionKind, &ws.Provisioner, &ws.Status,
				&ws.LocalRootHint, &ws.OSArch, &ws.PolicyProfile, &ws.LastSeenAt, &ws.CreatedAt,
			); err != nil {
				return mapPGErr(err)
			}
			out = append(out, ws)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) ListActiveWorkspaceMounts(ctx context.Context, workspaceID string) ([]seams.WorkspaceMount, error) {
	var out []seams.WorkspaceMount
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT mount_id, user_id, workspace_id, thread_id, alias, mount_mode,
       COALESCE(worktree_rel_path,''), COALESCE(base_commit,''), status, created_at
  FROM workspace_mounts
 WHERE workspace_id = $1 AND status = 'ACTIVE'
 ORDER BY created_at ASC`, workspaceID)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var m seams.WorkspaceMount
			if err := rows.Scan(&m.MountID, &m.UserID, &m.WorkspaceID, &m.ThreadID, &m.Alias, &m.MountMode,
				&m.WorktreeRelPath, &m.BaseCommit, &m.Status, &m.CreatedAt); err != nil {
				return mapPGErr(err)
			}
			out = append(out, m)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) CreateWorkspaceMount(ctx context.Context, m seams.WorkspaceMount) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		alias := m.Alias
		if alias == "" {
			alias = "default"
		}
		status := m.Status
		if status == "" {
			status = "ACTIVE"
		}
		_, err := tx.Exec(ctx, `
INSERT INTO workspace_mounts (mount_id, user_id, workspace_id, thread_id, alias, mount_mode, worktree_rel_path, base_commit, status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			m.MountID, m.UserID, m.WorkspaceID, m.ThreadID, alias, m.MountMode,
			nullStr(m.WorktreeRelPath), nullStr(m.BaseCommit), status,
		)
		return mapPGErr(err)
	})
}

func (s *Store) UpdateWorkspaceMountStatus(ctx context.Context, userID, workspaceID, mountID, status string) error {
	return s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE workspace_mounts SET status = $4
 WHERE mount_id = $1 AND workspace_id = $2 AND user_id = $3`, mountID, workspaceID, userID, status)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

func (s *Store) GetWorkspaceMount(ctx context.Context, userID, workspaceID, mountID string) (*seams.WorkspaceMount, error) {
	var m seams.WorkspaceMount
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT mount_id, user_id, workspace_id, thread_id, alias, mount_mode,
       COALESCE(worktree_rel_path,''), COALESCE(base_commit,''), status, created_at
  FROM workspace_mounts
 WHERE mount_id = $1 AND workspace_id = $2 AND user_id = $3`, mountID, workspaceID, userID).Scan(
			&m.MountID, &m.UserID, &m.WorkspaceID, &m.ThreadID, &m.Alias, &m.MountMode,
			&m.WorktreeRelPath, &m.BaseCommit, &m.Status, &m.CreatedAt,
		))
	})
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// --- Bots & Threads ---

func (s *Store) ListBots(ctx context.Context, userID, sessionID string) ([]seams.Bot, error) {
	var out []seams.Bot
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT b.bot_id, b.user_id, b.session_id, b.thread_id, b.slug, b.is_primary, b.lifecycle_status,
       b.profile_json, b.progress_json, b.budget_micros, b.created_at, b.hidden,
       COALESCE(b.main_thread_id, b.thread_id),
       p.payload
  FROM bots b
  LEFT JOIN LATERAL (
      SELECT e.payload
        FROM threads t
        JOIN events e ON e.thread_id = t.thread_id
       WHERE (t.owner_bot_id = b.bot_id OR t.thread_id = COALESCE(b.main_thread_id, b.thread_id))
         AND e.kind IN ('user_message', 'user.message', 'bot_message', 'bot.message')
         AND COALESCE(e.status, 'COMMITTED') = 'COMMITTED'
       ORDER BY (t.session_id = b.session_id) DESC, t.created_at DESC, t.thread_id DESC, e.seq ASC
       LIMIT 1
  ) p ON TRUE
 WHERE b.user_id = $1 AND b.session_id = $2 AND b.lifecycle_status <> 'REMOVED'
 ORDER BY b.created_at ASC`, userID, sessionID)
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

func (s *Store) CountActiveBots(ctx context.Context, sessionID string) (int, error) {
	var n int
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT COUNT(*) FROM bots WHERE session_id = $1 AND lifecycle_status <> 'REMOVED'`, sessionID).Scan(&n))
	})
	return n, err
}

func (s *Store) CreateBot(ctx context.Context, bot seams.Bot, thread seams.Thread) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return insertBot(ctx, tx, bot, thread)
	})
}

func insertBot(ctx context.Context, tx pgx.Tx, bot seams.Bot, thread seams.Thread) error {
	kind := thread.Kind
	if kind == "" {
		kind = "BOT_MAIN"
	}
	tLife := thread.LifecycleStatus
	if tLife == "" {
		tLife = "ACTIVE"
	}
	agentName := thread.AgentName
	if agentName == "" {
		agentName = bot.Slug
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO threads (thread_id, user_id, session_id, parent_thread_id, agent_name, kind, lifecycle_status, owner_bot_id, parent_step_id, next_ready_at, workspace_binding_key)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		thread.ThreadID, bot.UserID, bot.SessionID, nullStr(thread.ParentThreadID), agentName,
		kind, tLife, nullStr(thread.OwnerBotID), nullStr(thread.ParentStepID), thread.NextReadyAt, nullStr(thread.WorkspaceBindingKey),
	); err != nil {
		return mapPGErr(err)
	}

	bLife := bot.LifecycleStatus
	if bLife == "" {
		bLife = "ACTIVE"
	}
	_, err := tx.Exec(ctx, `
INSERT INTO bots (bot_id, user_id, session_id, thread_id, slug, is_primary, lifecycle_status, profile_json, progress_json, budget_micros, hidden, main_thread_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		bot.BotID, bot.UserID, bot.SessionID, thread.ThreadID, bot.Slug, bot.IsPrimary,
		bLife, jsonOrEmptyObj(bot.ProfileJSON), jsonOrEmptyObj(bot.ProgressJSON), bot.BudgetMicros, bot.Hidden, cmp.Or(bot.MainThreadID, thread.ThreadID),
	)
	return mapPGErr(err)
}

func (s *Store) GetBot(ctx context.Context, userID, botID string) (*seams.Bot, error) {
	var b seams.Bot
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT bot_id, user_id, session_id, thread_id, slug, is_primary, lifecycle_status,
       profile_json, progress_json, budget_micros, created_at, hidden, COALESCE(main_thread_id,thread_id)
  FROM bots WHERE bot_id = $1 AND user_id = $2`, botID, userID).Scan(
			&b.BotID, &b.UserID, &b.SessionID, &b.ThreadID, &b.Slug, &b.IsPrimary,
			&b.LifecycleStatus, &b.ProfileJSON, &b.ProgressJSON, &b.BudgetMicros, &b.CreatedAt, &b.Hidden, &b.MainThreadID,
		))
	})
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *Store) GetBotBySlug(ctx context.Context, userID, sessionID, slug string) (*seams.Bot, error) {
	var b seams.Bot
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT bot_id, user_id, session_id, thread_id, slug, is_primary, lifecycle_status,
       profile_json, progress_json, budget_micros, created_at, hidden, COALESCE(main_thread_id,thread_id)
  FROM bots
 WHERE user_id = $1 AND session_id = $2 AND slug = $3 AND lifecycle_status <> 'REMOVED'`, userID, sessionID, slug).Scan(
			&b.BotID, &b.UserID, &b.SessionID, &b.ThreadID, &b.Slug, &b.IsPrimary,
			&b.LifecycleStatus, &b.ProfileJSON, &b.ProgressJSON, &b.BudgetMicros, &b.CreatedAt, &b.Hidden, &b.MainThreadID,
		))
	})
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *Store) GetBotByThread(ctx context.Context, threadID string) (*seams.Bot, error) {
	var b seams.Bot
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT bot_id, user_id, session_id, thread_id, slug, is_primary, lifecycle_status,
       profile_json, progress_json, budget_micros, created_at, hidden, COALESCE(main_thread_id,thread_id)
  FROM bots WHERE thread_id = $1 OR main_thread_id = $1 OR bot_id = (
 SELECT owner_bot_id FROM threads WHERE thread_id=$1 AND kind IN ('BOT_PROJECT','BOT_MAIN'))`, threadID).Scan(
			&b.BotID, &b.UserID, &b.SessionID, &b.ThreadID, &b.Slug, &b.IsPrimary,
			&b.LifecycleStatus, &b.ProfileJSON, &b.ProgressJSON, &b.BudgetMicros, &b.CreatedAt, &b.Hidden, &b.MainThreadID,
		))
	})
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *Store) UpdateBot(ctx context.Context, userID, botID string, profileJSON, progressJSON json.RawMessage, budgetMicros *int64, patches ...seams.BotPatch) (*seams.Bot, error) {
	var patch seams.BotPatch
	if len(patches) > 1 {
		return nil, seams.ErrConflict
	}
	if len(patches) == 1 {
		patch = patches[0]
	}
	var b seams.Bot
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		var prof, prog any
		if patch.ExpectedProgress != nil {
			var matches bool
			if err := tx.QueryRow(ctx, `SELECT progress_json=$3::jsonb FROM bots WHERE user_id=$1 AND bot_id=$2 FOR UPDATE`, userID, botID, patch.ExpectedProgress).Scan(&matches); err != nil {
				return mapPGErr(err)
			}
			if !matches {
				return seams.ErrConflict
			}
		}
		if patch.ExpectedProfile != nil {
			var matches bool
			if err := tx.QueryRow(ctx, `SELECT profile_json=$3::jsonb FROM bots WHERE user_id=$1 AND bot_id=$2 FOR UPDATE`, userID, botID, patch.ExpectedProfile).Scan(&matches); err != nil {
				return mapPGErr(err)
			}
			if !matches {
				return seams.ErrConflict
			}
		}
		if len(profileJSON) > 0 {
			prof = []byte(profileJSON)
		}
		if len(progressJSON) > 0 {
			if patch.ExpectedProgress == nil {
				var current json.RawMessage
				if err := tx.QueryRow(ctx, `SELECT progress_json FROM bots WHERE user_id=$1 AND bot_id=$2 FOR UPDATE`, userID, botID).Scan(&current); err != nil {
					return mapPGErr(err)
				}
				merged, err := seams.PreserveReplyCursor(current, progressJSON)
				if err != nil {
					return err
				}
				progressJSON = merged
			}
			prog = []byte(progressJSON)
		}
		return mapPGErr(tx.QueryRow(ctx, `
UPDATE bots
   SET profile_json  = CASE WHEN $9 AND $3::jsonb IS NOT NULL THEN
         ($3::jsonb - 'bundles') || CASE WHEN profile_json ? 'bundles' THEN jsonb_build_object('bundles',profile_json->'bundles') ELSE '{}'::jsonb END
         ELSE COALESCE($3::jsonb, profile_json) END,
       progress_json = COALESCE($4::jsonb, progress_json),
       budget_micros = COALESCE($5, budget_micros),
       hidden = COALESCE($6, hidden), is_primary = COALESCE($7,is_primary),
       lifecycle_status = COALESCE($8, lifecycle_status)
 WHERE bot_id = $1 AND user_id = $2
RETURNING bot_id, user_id, session_id, thread_id, slug, is_primary, lifecycle_status,
          profile_json, progress_json, budget_micros, created_at, hidden, COALESCE(main_thread_id,thread_id)`,
			botID, userID, prof, prog, budgetMicros, patch.Hidden, patch.IsPrimary, nullStr(patch.LifecycleStatus), patch.PreserveBundles).Scan(
			&b.BotID, &b.UserID, &b.SessionID, &b.ThreadID, &b.Slug, &b.IsPrimary,
			&b.LifecycleStatus, &b.ProfileJSON, &b.ProgressJSON, &b.BudgetMicros, &b.CreatedAt, &b.Hidden, &b.MainThreadID,
		))
	})
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *Store) SetBotLifecycle(ctx context.Context, botID, threadID, lifecycleStatus string) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE bots SET lifecycle_status = $2 WHERE bot_id = $1`, botID, lifecycleStatus)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		if threadID != "" {
			if _, err := tx.Exec(ctx, `UPDATE threads SET lifecycle_status = $2 WHERE thread_id = $1`, threadID, lifecycleStatus); err != nil {
				return mapPGErr(err)
			}
		}
		return nil
	})
}

func (s *Store) GetThread(ctx context.Context, threadID string) (*seams.Thread, error) {
	var t seams.Thread
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT thread_id, user_id, session_id, COALESCE(parent_thread_id,''), agent_name,
       kind, lifecycle_status, COALESCE(owner_bot_id,''), COALESCE(parent_step_id,''),
       COALESCE(lease_owner,''), lease_epoch, lease_expires_at, next_ready_at,
       blocked_unknown, last_event_seq, created_at, COALESCE(workspace_binding_key,'')
  FROM threads WHERE thread_id = $1`, threadID).Scan(
			&t.ThreadID, &t.UserID, &t.SessionID, &t.ParentThreadID, &t.AgentName,
			&t.Kind, &t.LifecycleStatus, &t.OwnerBotID, &t.ParentStepID,
			&t.LeaseOwner, &t.LeaseEpoch, &t.LeaseExpiresAt, &t.NextReadyAt,
			&t.BlockedUnknown, &t.LastEventSeq, &t.CreatedAt, &t.WorkspaceBindingKey,
		))
	})
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *Store) ListThreadsBySession(ctx context.Context, sessionID string) ([]seams.Thread, error) {
	var out []seams.Thread
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT thread_id, user_id, session_id, COALESCE(parent_thread_id,''), agent_name,
       kind, lifecycle_status, COALESCE(owner_bot_id,''), COALESCE(parent_step_id,''),
       COALESCE(lease_owner,''), lease_epoch, lease_expires_at, next_ready_at,
       blocked_unknown, last_event_seq, created_at, COALESCE(workspace_binding_key,'')
  FROM threads WHERE session_id = $1 ORDER BY created_at ASC`, sessionID)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var t seams.Thread
			if err := rows.Scan(
				&t.ThreadID, &t.UserID, &t.SessionID, &t.ParentThreadID, &t.AgentName,
				&t.Kind, &t.LifecycleStatus, &t.OwnerBotID, &t.ParentStepID,
				&t.LeaseOwner, &t.LeaseEpoch, &t.LeaseExpiresAt, &t.NextReadyAt,
				&t.BlockedUnknown, &t.LastEventSeq, &t.CreatedAt, &t.WorkspaceBindingKey,
			); err != nil {
				return mapPGErr(err)
			}
			out = append(out, t)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) ReleaseLease(ctx context.Context, threadID, ownerNode string, epoch int64, nextReadyAt *time.Time) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE threads
   SET lease_owner = NULL,
       lease_expires_at = NULL,
       next_ready_at = CASE
         WHEN $4::timestamptz IS NULL THEN next_ready_at
         WHEN next_ready_at IS NULL THEN $4::timestamptz
         ELSE LEAST(next_ready_at, $4::timestamptz)
       END
 WHERE thread_id = $1 AND lease_owner = $2 AND lease_epoch = $3`, threadID, ownerNode, epoch, nextReadyAt)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrFenced
		}
		return nil
	})
}

func (s *Store) ExtendLease(ctx context.Context, guard seams.LeaseGuard) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return verifyGuardPGX(ctx, tx, &guard)
	})
}

func (s *Store) SetThreadBlockedUnknown(ctx context.Context, threadID string, blocked bool) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE threads SET blocked_unknown = $2 WHERE thread_id = $1`, threadID, blocked)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

func (s *Store) SetThreadLifecycle(ctx context.Context, threadID, lifecycle string) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE threads SET lifecycle_status = $2 WHERE thread_id = $1`, threadID, lifecycle)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

func (s *Store) MarkThreadReady(ctx context.Context, threadID string, at time.Time) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE threads
   SET next_ready_at = LEAST(COALESCE(next_ready_at, $2), $2)
 WHERE thread_id = $1`, threadID, at)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

// --- Control Inbox & Turns (Atomic Guards #2 and #3) ---

func (s *Store) EnqueueControl(ctx context.Context, item seams.ControlInboxItem) (*seams.ControlInboxItem, bool, error) {
	var res seams.ControlInboxItem
	var inserted bool
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if item.PayloadSHA == "" {
			item.PayloadSHA = sha256Hex(item.Payload)
		}
		if keys := item.CaptureKeys(); len(keys) > 0 {
			if err := lockVoice(ctx, tx, item.UserID, item.ThreadID); err != nil {
				return err
			}
			// The inbox row is the claim. Prefer request replay/conflict over attachment reuse.
			err := tx.QueryRow(ctx, `SELECT id,user_id,thread_id,request_id,payload_sha,COALESCE(turn_id,''),kind,
 sender_kind,COALESCE(sender_id,''),hop_count,payload,response_json,status,created_at FROM control_inbox
 WHERE thread_id=$1 AND user_id=$2 AND (request_id=$3 OR (kind='SUBMIT' AND payload->'attachment_artifact_ids' ?| $4::text[]))
 ORDER BY (request_id=$3) DESC,id LIMIT 1`, item.ThreadID, item.UserID, item.RequestID, keys).Scan(
				&res.ID, &res.UserID, &res.ThreadID, &res.RequestID, &res.PayloadSHA, &res.TurnID,
				&res.Kind, &res.SenderKind, &res.SenderID, &res.HopCount, &res.Payload, &res.ResponseJSON, &res.Status, &res.CreatedAt)
			if err == nil {
				if res.RequestID == item.RequestID && res.PayloadSHA != item.PayloadSHA {
					return seams.ErrConflict
				}
				return nil
			}
			if err != pgx.ErrNoRows {
				return mapPGErr(err)
			}
		}
		if capture := item.VoiceCapture; capture != nil {
			var target seams.VoiceTarget
			if err := activeVoiceTarget(ctx, tx, item.UserID, capture.SessionID, &target); err != nil {
				return err
			}
			if target != capture.VoiceTarget || target.ThreadID != item.ThreadID {
				return seams.ErrConflict
			}
		}
		senderKind := item.SenderKind
		if senderKind == "" {
			senderKind = "HUMAN"
		}
		status := item.Status
		if status == "" {
			status = "PENDING"
		}
		if item.Kind == "STEER" && item.TurnID == "" {
			if err := tx.QueryRow(ctx, `SELECT turn_id FROM turns WHERE thread_id=$1 AND user_id=$2 AND status IN ('RUNNING','WAITING','PAUSED')`, item.ThreadID, item.UserID).Scan(&item.TurnID); err != nil {
				return mapPGErr(err)
			}
		}
		err := tx.QueryRow(ctx, `
INSERT INTO control_inbox (user_id, thread_id, request_id, payload_sha, turn_id, kind, sender_kind, sender_id, hop_count, payload, status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
ON CONFLICT (thread_id, request_id) DO NOTHING
RETURNING id, user_id, thread_id, request_id, payload_sha, COALESCE(turn_id,''), kind, sender_kind, COALESCE(sender_id,''), hop_count, payload, response_json, status, created_at`,
			item.UserID, item.ThreadID, item.RequestID, item.PayloadSHA, nullStr(item.TurnID),
			item.Kind, senderKind, nullStr(item.SenderID), item.HopCount, jsonOrEmptyObj(item.Payload), status,
		).Scan(
			&res.ID, &res.UserID, &res.ThreadID, &res.RequestID, &res.PayloadSHA, &res.TurnID,
			&res.Kind, &res.SenderKind, &res.SenderID, &res.HopCount, &res.Payload, &res.ResponseJSON, &res.Status, &res.CreatedAt,
		)
		if err == nil {
			inserted = true
			if capture := item.VoiceCapture; capture != nil {
				tag, err := tx.Exec(ctx, `UPDATE voice_calls SET member_turn_ids_json=COALESCE(NULLIF(member_turn_ids_json,'null'::jsonb),'[]'::jsonb) || jsonb_build_array($4::text), revision=revision+1, updated_at=now()
 WHERE user_id=$1 AND thread_id=$2 AND call_id=$3 AND ended_at IS NULL AND status='active'`, item.UserID, item.ThreadID, capture.CallID, item.TurnID)
				if err != nil {
					return mapPGErr(err)
				}
				if tag.RowsAffected() != 1 {
					return seams.ErrConflict
				}
			}
			// Match the guarded claim's thread -> turn lock order. The unique turn ID
			// arbitrates a concurrent first claim of a previously rowless SUBMIT.
			if _, err := tx.Exec(ctx, sqlNotifySwarmDoneWake, item.ThreadID); err != nil {
				return mapPGErr(err)
			}
			switch item.Kind {
			case "CANCEL", "STEER", "PAUSE", "RESUME":
				if _, err := tx.Exec(ctx, `INSERT INTO turns (turn_id,user_id,thread_id,status,created_at,request_id)
 SELECT turn_id,user_id,thread_id,'QUEUED',created_at,request_id FROM control_inbox
 WHERE thread_id=$1 AND turn_id=$2 AND user_id=$3 AND kind='SUBMIT' AND status='PENDING'
 ON CONFLICT (turn_id) DO NOTHING`, item.ThreadID, item.TurnID, item.UserID); err != nil {
					return mapPGErr(err)
				}
			default:
				return nil
			}
			if item.Kind == "CANCEL" {
				return cancelTurnTx(ctx, tx, item.ThreadID, item.TurnID, item.UserID, item.ExpectedRevision)
			}
			var id string
			err := tx.QueryRow(ctx, `SELECT turn_id FROM turns WHERE thread_id=$1 AND turn_id=$2 AND user_id=$3
 AND status IN ('QUEUED','RUNNING','WAITING','PAUSED') AND ($4::bigint IS NULL OR revision=$4) FOR UPDATE`, item.ThreadID, item.TurnID, item.UserID, item.ExpectedRevision).Scan(&id)
			if err == pgx.ErrNoRows {
				return seams.ErrConflict
			}
			return mapPGErr(err)
		}
		if err != pgx.ErrNoRows {
			return mapPGErr(err)
		}
		// Conflict: load existing and compare payload_sha
		if err := tx.QueryRow(ctx, `
SELECT id, user_id, thread_id, request_id, payload_sha, COALESCE(turn_id,''), kind, sender_kind, COALESCE(sender_id,''), hop_count, payload, response_json, status, created_at
  FROM control_inbox
 WHERE thread_id = $1 AND request_id = $2`, item.ThreadID, item.RequestID).Scan(
			&res.ID, &res.UserID, &res.ThreadID, &res.RequestID, &res.PayloadSHA, &res.TurnID,
			&res.Kind, &res.SenderKind, &res.SenderID, &res.HopCount, &res.Payload, &res.ResponseJSON, &res.Status, &res.CreatedAt,
		); err != nil {
			return mapPGErr(err)
		}
		if res.PayloadSHA != item.PayloadSHA {
			return seams.ErrConflict
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return &res, inserted, nil
}

// Guard #2: Cross-bot delivery locking threads ORDER BY thread_id ASC FOR NO KEY UPDATE.
func (s *Store) DeliverCrossBotMessage(ctx context.Context, fromThreadID, toThreadID string, item seams.ControlInboxItem, marker ...seams.PeerWrite) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		lockA, lockB := fromThreadID, toThreadID
		if lockA == "" {
			lockA = toThreadID
		}
		rows, err := tx.Query(ctx, sqlLockThreadsAsc, lockA, lockB)
		if err != nil {
			return mapPGErr(err)
		}
		foundTarget := false
		targetActive := false
		for rows.Next() {
			var tid, life, owner string
			if err := rows.Scan(&tid, &life, &owner); err != nil {
				rows.Close()
				return mapPGErr(err)
			}
			if owner != item.UserID {
				rows.Close()
				return seams.ErrForbidden
			}
			if tid == toThreadID {
				foundTarget = true
				targetActive = (life == "ACTIVE")
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return mapPGErr(err)
		}
		if !foundTarget {
			return seams.ErrNotFound
		}
		if !targetActive {
			return seams.ErrConflict
		}
		if len(marker) > 0 {
			if marker[0].Guard.ThreadID != fromThreadID || marker[0].Event.ThreadID != fromThreadID || marker[0].Event.UserID != item.UserID {
				return seams.ErrForbidden
			}
			if err := verifyGuardPGX(ctx, tx, &marker[0].Guard); err != nil {
				return err
			}
		}

		kind := item.Kind
		if kind == "" {
			kind = "BOT_MESSAGE"
		}
		senderKind := item.SenderKind
		if senderKind == "" {
			senderKind = "BOT"
		}
		sha := item.PayloadSHA
		if sha == "" {
			sha = sha256Hex(item.Payload)
		}
		var insertedID int64
		err = tx.QueryRow(ctx, `
INSERT INTO control_inbox (user_id, thread_id, request_id, payload_sha, turn_id, kind, sender_kind, sender_id, hop_count, payload, status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'PENDING')
ON CONFLICT (thread_id, request_id) DO NOTHING
RETURNING id`,
			item.UserID, toThreadID, item.RequestID, sha, nullStr(item.TurnID),
			kind, senderKind, nullStr(item.SenderID), item.HopCount, jsonOrEmptyObj(item.Payload),
		).Scan(&insertedID)
		if err == pgx.ErrNoRows {
			var existingSHA string
			if qErr := tx.QueryRow(ctx, `SELECT payload_sha FROM control_inbox WHERE thread_id = $1 AND request_id = $2`, toThreadID, item.RequestID).Scan(&existingSHA); qErr != nil {
				return mapPGErr(qErr)
			}
			if existingSHA != sha {
				return seams.ErrConflict
			}
		} else if err != nil {
			return mapPGErr(err)
		} else if len(marker) > 0 {
			if _, err = appendThreadEventTx(ctx, tx, marker[0].Event); err != nil {
				return err
			}
		}

		_, err = tx.Exec(ctx, sqlNotifySwarmDoneWake, toThreadID)
		return mapPGErr(err)
	})
}

// Guard #3: Deterministic swarm_done:<workerID> ON CONFLICT DO NOTHING + parent wake.
func (s *Store) NotifySwarmWorkerDone(ctx context.Context, userID, parentThreadID, workerID string, payload json.RawMessage) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		body := jsonOrEmptyObj(payload)
		if _, err := tx.Exec(ctx, sqlNotifySwarmDoneInsert, userID, parentThreadID, workerID, sha256Hex(body), body); err != nil {
			return mapPGErr(err)
		}
		_, err := tx.Exec(ctx, sqlNotifySwarmDoneWake, parentThreadID)
		return mapPGErr(err)
	})
}

func (s *Store) ListPendingInbox(ctx context.Context, threadID string, limit int, prioritizeTurn ...string) ([]seams.ControlInboxItem, error) {
	var active string
	if len(prioritizeTurn) > 0 {
		active = prioritizeTurn[0]
	}
	if limit <= 0 {
		limit = 100
	}
	var out []seams.ControlInboxItem
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, user_id, thread_id, request_id, payload_sha, COALESCE(turn_id,''), kind,
       sender_kind, COALESCE(sender_id,''), hop_count, payload, response_json, status, created_at
  FROM control_inbox
 WHERE thread_id = $1 AND status = 'PENDING'
 ORDER BY CASE WHEN $3::text <> '' AND kind <> 'SUBMIT' AND (turn_id=$3 OR (kind='RESPOND' AND turn_id IS NULL)) THEN 0 ELSE 1 END, id ASC
 LIMIT $2`, threadID, limit, active)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var it seams.ControlInboxItem
			if err := rows.Scan(&it.ID, &it.UserID, &it.ThreadID, &it.RequestID, &it.PayloadSHA, &it.TurnID,
				&it.Kind, &it.SenderKind, &it.SenderID, &it.HopCount, &it.Payload, &it.ResponseJSON, &it.Status, &it.CreatedAt); err != nil {
				return mapPGErr(err)
			}
			out = append(out, it)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) MarkInboxStatus(ctx context.Context, guard *seams.LeaseGuard, id int64, status string, responseJSON json.RawMessage) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if err := verifyGuardPGX(ctx, tx, guard); err != nil {
			return err
		}
		var resp any
		if len(responseJSON) > 0 {
			resp = []byte(responseJSON)
		}
		tag, err := tx.Exec(ctx, `
UPDATE control_inbox SET status = $2, response_json = COALESCE($3::jsonb, response_json)
 WHERE id = $1`, id, status, resp)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

func (s *Store) CreateTurn(ctx context.Context, guard *seams.LeaseGuard, turn seams.Turn) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if err := verifyGuardPGX(ctx, tx, guard); err != nil {
			return err
		}
		rev := turn.Revision
		if rev == 0 {
			rev = 1
		}
		maxRetries := turn.MaxRetries
		if maxRetries == 0 {
			maxRetries = 3
		}
		_, err := tx.Exec(ctx, `
INSERT INTO turns (turn_id, user_id, thread_id, status, revision, serial, failures, max_retries,
                   no_progress_streak, last_error_digest, same_error_streak, retry_at, target_workspace_id, execution_hint, options_json,request_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
			turn.TurnID, turn.UserID, turn.ThreadID, turn.Status, rev, turn.Serial, turn.Failures, maxRetries,
			turn.NoProgressStreak, nullStr(turn.LastErrorDigest), turn.SameErrorStreak, turn.RetryAt, nullStr(turn.TargetWorkspaceID), turn.ExecutionHint, jsonOrEmptyObj(turn.OptionsJSON), turn.RequestID,
		)
		return mapPGErr(err)
	})
}

func (s *Store) GetTurn(ctx context.Context, turnID string) (*seams.Turn, error) {
	var t seams.Turn
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT turn_id, user_id, thread_id, status, revision, serial, failures, max_retries,
       no_progress_streak, COALESCE(last_error_digest,''), same_error_streak, retry_at, created_at, updated_at, COALESCE(target_workspace_id,''), execution_hint, options_json, request_id
  FROM turns WHERE turn_id = $1`, turnID).Scan(
			&t.TurnID, &t.UserID, &t.ThreadID, &t.Status, &t.Revision, &t.Serial, &t.Failures, &t.MaxRetries,
			&t.NoProgressStreak, &t.LastErrorDigest, &t.SameErrorStreak, &t.RetryAt, &t.CreatedAt, &t.UpdatedAt, &t.TargetWorkspaceID, &t.ExecutionHint, &t.OptionsJSON, &t.RequestID,
		))
	})
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *Store) GetTurnOrPending(ctx context.Context, userID, threadID, turnID string) (*seams.Turn, error) {
	t, err := s.GetTurn(ctx, turnID)
	if err == nil {
		if t.ThreadID != threadID || t.UserID != userID {
			return nil, seams.ErrNotFound
		}
		return t, nil
	}
	if !errors.Is(err, seams.ErrNotFound) || turnID == "" {
		return nil, err
	}
	queued := &seams.Turn{TurnID: turnID, ThreadID: threadID, UserID: userID, Status: "QUEUED", Revision: 1, MaxRetries: 3}
	err = s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `SELECT created_at,request_id FROM control_inbox
 WHERE thread_id=$1 AND turn_id=$2 AND user_id=$3 AND kind='SUBMIT' AND status='PENDING'
 AND NOT EXISTS (SELECT 1 FROM turns WHERE turn_id=$2) LIMIT 1`, threadID, turnID, userID).Scan(&queued.CreatedAt, &queued.RequestID))
	})
	if errors.Is(err, seams.ErrNotFound) {
		// Claim or cancellation may have committed between the two reads.
		t, err = s.GetTurn(ctx, turnID)
		if err == nil && (t.ThreadID != threadID || t.UserID != userID) {
			return nil, seams.ErrNotFound
		}
		return t, err
	}
	if err != nil {
		return nil, err
	}
	queued.UpdatedAt = queued.CreatedAt
	return queued, nil
}

func (s *Store) GetActiveTurn(ctx context.Context, threadID string) (*seams.Turn, error) {
	var t seams.Turn
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT turn_id, user_id, thread_id, status, revision, serial, failures, max_retries,
       no_progress_streak, COALESCE(last_error_digest,''), same_error_streak, retry_at, created_at, updated_at, COALESCE(target_workspace_id,''), execution_hint, options_json, request_id
  FROM turns
 WHERE thread_id = $1 AND status IN ('RUNNING','WAITING','PAUSED')
 LIMIT 1`, threadID).Scan(
			&t.TurnID, &t.UserID, &t.ThreadID, &t.Status, &t.Revision, &t.Serial, &t.Failures, &t.MaxRetries,
			&t.NoProgressStreak, &t.LastErrorDigest, &t.SameErrorStreak, &t.RetryAt, &t.CreatedAt, &t.UpdatedAt, &t.TargetWorkspaceID, &t.ExecutionHint, &t.OptionsJSON, &t.RequestID,
		))
	})
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *Store) ListTurnsByThread(ctx context.Context, threadID string) ([]seams.Turn, error) {
	var out []seams.Turn
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT turn_id, user_id, thread_id, status, revision, serial, failures, max_retries,
       no_progress_streak, COALESCE(last_error_digest,''), same_error_streak, retry_at, created_at, updated_at, COALESCE(target_workspace_id,''), execution_hint, options_json, request_id
  FROM turns WHERE thread_id = $1 ORDER BY created_at ASC`, threadID)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var t seams.Turn
			if err := rows.Scan(
				&t.TurnID, &t.UserID, &t.ThreadID, &t.Status, &t.Revision, &t.Serial, &t.Failures, &t.MaxRetries,
				&t.NoProgressStreak, &t.LastErrorDigest, &t.SameErrorStreak, &t.RetryAt, &t.CreatedAt, &t.UpdatedAt, &t.TargetWorkspaceID, &t.ExecutionHint, &t.OptionsJSON, &t.RequestID,
			); err != nil {
				return mapPGErr(err)
			}
			out = append(out, t)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) UpdateTurn(ctx context.Context, guard *seams.LeaseGuard, turn seams.Turn) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if err := verifyGuardPGX(ctx, tx, guard); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
UPDATE turns
   SET status = $2, revision = $3, serial = $4, failures = $5, max_retries = $6,
       no_progress_streak = $7, last_error_digest = $8, same_error_streak = $9,
       retry_at = $10, target_workspace_id=$11, execution_hint=$12, options_json=$13, updated_at = now()
 WHERE turn_id = $1 AND (status IN ('RUNNING','WAITING','PAUSED','QUEUED') OR status=$2)`,
			turn.TurnID, turn.Status, turn.Revision, turn.Serial, turn.Failures, turn.MaxRetries,
			turn.NoProgressStreak, nullStr(turn.LastErrorDigest), turn.SameErrorStreak, turn.RetryAt, nullStr(turn.TargetWorkspaceID), turn.ExecutionHint, jsonOrEmptyObj(turn.OptionsJSON),
		)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		if turn.Terminal() {
			if err := notifyTx(ctx, tx, seams.TurnNotification(turn)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, retireTurnControlsSQL, turn.ThreadID, turn.TurnID)
			return mapPGErr(err)
		}
		return nil
	})
}

func (s *Store) IncrementTurnSerialAndCancel(ctx context.Context, guard *seams.LeaseGuard, threadID, turnID string) (*seams.Turn, error) {
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if err := verifyGuardPGX(ctx, tx, guard); err != nil {
			return err
		}
		return cancelTurnTx(ctx, tx, threadID, turnID, "", nil)
	})
	if err != nil && !errors.Is(err, seams.ErrConflict) {
		return nil, err
	}
	t, err := s.GetTurn(ctx, turnID)
	if err == nil && t.ThreadID != threadID {
		return nil, seams.ErrNotFound
	}
	return t, err
}

// CANCEL remains a durable signal for the runner to publish turn.cancelled.
const retireTurnControlsSQL = `UPDATE control_inbox SET status='CONSUMED' WHERE thread_id=$1 AND turn_id=$2
 AND kind IN ('SUBMIT','STEER','PAUSE','RESUME','RESPOND') AND status='PENDING'`

func cancelTurnTx(ctx context.Context, tx pgx.Tx, threadID, turnID, userID string, revision *int64) error {
	tag, err := tx.Exec(ctx, `UPDATE turns SET serial=serial+1,revision=revision+1,status='CANCELLED',updated_at=now()
 WHERE thread_id=$1 AND turn_id=$2 AND ($3='' OR user_id=$3) AND ($4::bigint IS NULL OR revision=$4)
 AND status IN ('QUEUED','RUNNING','WAITING','PAUSED')`, threadID, turnID, userID, revision)
	if err != nil {
		return mapPGErr(err)
	}
	if tag.RowsAffected() != 1 {
		return seams.ErrConflict
	}
	for _, query := range []string{
		`UPDATE interactions SET status='CANCELLED',resolved_at=now() WHERE thread_id=$1 AND turn_id=$2 AND status='PENDING'`,
		`UPDATE user_inbox_items SET status='CANCELLED',resolved_at=now() WHERE thread_id=$1 AND payload_json->>'turn_id'=$2 AND status='OPEN'`,
		retireTurnControlsSQL,
	} {
		if _, err := tx.Exec(ctx, query, threadID, turnID); err != nil {
			return mapPGErr(err)
		}
	}
	return nil
}

func (s *Store) CreateRun(ctx context.Context, run seams.Run) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO runs (run_id, user_id, turn_id, previous_run_id, owner_node, lease_epoch, status)
VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			run.RunID, run.UserID, run.TurnID, nullStr(run.PreviousRunID), run.OwnerNode, run.LeaseEpoch, run.Status,
		)
		return mapPGErr(err)
	})
}

func (s *Store) UpdateRunStatus(ctx context.Context, runID, status string) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE runs SET status = $2, ended_at = CASE WHEN $2 <> 'RUNNING' THEN now() ELSE ended_at END
 WHERE run_id = $1`, runID, status)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

// --- Checkpoints, Events, Projections ---

func (s *Store) SaveCheckpoint(ctx context.Context, guard *seams.LeaseGuard, cp seams.Checkpoint) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if err := verifyGuardPGX(ctx, tx, guard); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
INSERT INTO checkpoints (thread_id, seq, user_id, state_json)
VALUES ($1,$2,$3,$4)
ON CONFLICT (thread_id, seq) DO UPDATE SET state_json = EXCLUDED.state_json`,
			cp.ThreadID, cp.Seq, cp.UserID, jsonOrEmptyObj(cp.StateJSON),
		)
		return mapPGErr(err)
	})
}

func (s *Store) GetLatestCheckpoint(ctx context.Context, threadID string) (*seams.Checkpoint, error) {
	var cp seams.Checkpoint
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT thread_id, seq, user_id, state_json, created_at
  FROM checkpoints WHERE thread_id = $1 ORDER BY seq DESC LIMIT 1`, threadID).Scan(
			&cp.ThreadID, &cp.Seq, &cp.UserID, &cp.StateJSON, &cp.CreatedAt,
		))
	})
	if err != nil {
		return nil, err
	}
	return &cp, nil
}

func (s *Store) ToggleReaction(ctx context.Context, tid, requestID string, r seams.Reaction) (seams.Reaction, error) {
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		// Serialize the read/flip/append with the same row that allocates event sequences.
		var seq int64
		if err := tx.QueryRow(ctx, `SELECT last_event_seq FROM threads WHERE thread_id=$1 AND user_id=$2 FOR UPDATE`, tid, r.UserID).Scan(&seq); err != nil {
			return mapPGErr(err)
		}
		var replay, active, same bool
		err := tx.QueryRow(ctx, `SELECT COALESCE(step_id=$5 AND $5<>'',false), (payload->>'active')::boolean,
   payload->>'message_id'=$3 AND payload->>'emoji'=$4 FROM events
   WHERE thread_id=$1 AND user_id=$2 AND kind='message.reaction' AND status='COMMITTED'
   AND ((payload->>'message_id'=$3 AND payload->>'emoji'=$4) OR ($5<>'' AND step_id=$5))
   ORDER BY COALESCE(step_id=$5 AND $5<>'',false) DESC, seq DESC LIMIT 1`, tid, r.UserID, r.MessageID, r.Emoji, requestID).Scan(&replay, &active, &same)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return mapPGErr(err)
		}
		if replay {
			if !same {
				return seams.ErrConflict
			}
			r.Active = active
			return nil
		}
		r.Active = !active
		payload, _ := json.Marshal(r)
		_, err = appendThreadEventTx(ctx, tx, seams.ThreadEvent{ThreadID: tid, UserID: r.UserID, Kind: "message.reaction", Status: "COMMITTED", StepID: requestID, Payload: payload})
		return err
	})
	return r, err
}

func (s *Store) AppendThreadEvent(ctx context.Context, guard *seams.LeaseGuard, evt seams.ThreadEvent) (int64, error) {
	var seq int64
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if err := verifyGuardPGX(ctx, tx, guard); err != nil {
			return err
		}
		var err error
		seq, err = appendThreadEventTx(ctx, tx, evt)
		return err
	})
	return seq, err
}

func appendThreadEventTx(ctx context.Context, tx pgx.Tx, evt seams.ThreadEvent) (int64, error) {
	var seq int64
	var userID string
	if err := tx.QueryRow(ctx, `
UPDATE threads SET last_event_seq = last_event_seq + 1
 WHERE thread_id = $1 RETURNING last_event_seq, user_id`, evt.ThreadID).Scan(&seq, &userID); err != nil {
		return 0, mapPGErr(err)
	}
	if evt.UserID != "" {
		userID = evt.UserID
	}
	status := evt.Status
	if status == "" {
		status = "COMMITTED"
	}
	publicReply := evt.PublicReply()
	if evt.CreatedAt.IsZero() && publicReply {
		evt.CreatedAt = time.Now().UTC().Truncate(time.Microsecond)
	}
	var createdAt *time.Time
	if !evt.CreatedAt.IsZero() {
		createdAt = &evt.CreatedAt
	}
	_, err := tx.Exec(ctx, `
INSERT INTO events (thread_id, seq, user_id, turn_id, run_id, step_id, kind, status, payload, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,COALESCE($10::timestamptz,now()))`,
		evt.ThreadID, seq, userID, nullStr(evt.TurnID), nullStr(evt.RunID), nullStr(evt.StepID),
		evt.Kind, status, jsonOrEmptyObj(evt.Payload), createdAt,
	)
	if err == nil && publicReply {
		_, err = tx.Exec(ctx, `UPDATE bots SET progress_json = progress_json || jsonb_build_object(
          'last_reply_seq', COALESCE((progress_json->>'last_reply_seq')::bigint,0)+1,
          'last_reply_at', $3::text)
          WHERE user_id=$2 AND (thread_id=$1 OR main_thread_id=$1 OR bot_id=(
            SELECT owner_bot_id FROM threads WHERE thread_id=$1 AND kind IN ('BOT_PROJECT','BOT_MAIN')))`, evt.ThreadID, userID, evt.CreatedAt.Format(time.RFC3339Nano))
	}
	return seq, mapPGErr(err)
}

func (s *Store) ListThreadEvents(ctx context.Context, threadID string, afterSeq int64, committedOnly bool, limit int) ([]seams.ThreadEvent, error) {
	if limit <= 0 {
		limit = 500
	}
	var out []seams.ThreadEvent
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		q := `
SELECT thread_id, seq, user_id, COALESCE(turn_id,''), COALESCE(run_id,''), COALESCE(step_id,''),
       kind, status, payload, created_at
  FROM events
 WHERE thread_id = $1 AND seq > $2`
		if committedOnly {
			q += ` AND status = 'COMMITTED'`
		}
		q += ` ORDER BY seq ASC LIMIT $3`
		rows, err := tx.Query(ctx, q, threadID, afterSeq, limit)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var e seams.ThreadEvent
			if err := rows.Scan(&e.ThreadID, &e.Seq, &e.UserID, &e.TurnID, &e.RunID, &e.StepID,
				&e.Kind, &e.Status, &e.Payload, &e.CreatedAt); err != nil {
				return mapPGErr(err)
			}
			out = append(out, e)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) UpsertProjection(ctx context.Context, guard *seams.LeaseGuard, proj seams.Projection) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if err := verifyGuardPGX(ctx, tx, guard); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
INSERT INTO projections (thread_id, user_id, last_seq, snapshot_json, updated_at)
VALUES ($1,$2,$3,$4,now())
ON CONFLICT (thread_id) DO UPDATE
   SET last_seq = EXCLUDED.last_seq, snapshot_json = EXCLUDED.snapshot_json, updated_at = now()`,
			proj.ThreadID, proj.UserID, proj.LastSeq, jsonOrEmptyObj(proj.SnapshotJSON),
		)
		return mapPGErr(err)
	})
}

func (s *Store) GetProjection(ctx context.Context, userID, threadID string) (*seams.Projection, error) {
	var p seams.Projection
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT thread_id, user_id, last_seq, snapshot_json, updated_at
  FROM projections WHERE thread_id = $1 AND user_id = $2`, threadID, userID).Scan(
			&p.ThreadID, &p.UserID, &p.LastSeq, &p.SnapshotJSON, &p.UpdatedAt,
		))
	})
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// --- Session Feed (Guard #4: strict monotonic last_feed_seq) ---

func (s *Store) AppendSessionFeed(ctx context.Context, userID, sessionID, kind string, payload json.RawMessage) (seams.SessionFeedEvent, error) {
	var evt seams.SessionFeedEvent
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		var feedSeq int64
		if err := tx.QueryRow(ctx, sqlNextSessionFeedSeq, sessionID).Scan(&feedSeq); err != nil {
			return mapPGErr(err)
		}
		body := jsonOrEmptyObj(payload)
		var createdAt time.Time
		if err := tx.QueryRow(ctx, `
INSERT INTO session_feed (session_id, feed_seq, user_id, kind, payload)
VALUES ($1,$2,$3,$4,$5)
RETURNING created_at`, sessionID, feedSeq, userID, kind, body).Scan(&createdAt); err != nil {
			return mapPGErr(err)
		}
		evt = seams.SessionFeedEvent{
			FeedSeq:    feedSeq,
			SessionID:  sessionID,
			Kind:       kind,
			Payload:    body,
			OccurredAt: createdAt,
		}
		return nil
	})
	return evt, err
}

func (s *Store) ListSessionFeed(ctx context.Context, userID, sessionID string, afterSeq int64, limit int) ([]seams.SessionFeedEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	var out []seams.SessionFeedEvent
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT feed_seq, session_id, kind, payload, created_at
  FROM session_feed
 WHERE session_id = $1 AND user_id = $2 AND feed_seq > $3
 ORDER BY feed_seq ASC
 LIMIT $4`, sessionID, userID, afterSeq, limit)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var e seams.SessionFeedEvent
			if err := rows.Scan(&e.FeedSeq, &e.SessionID, &e.Kind, &e.Payload, &e.OccurredAt); err != nil {
				return mapPGErr(err)
			}
			out = append(out, e)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

// --- Tool Steps & Codemode Journal & UNKNOWN ---

var errInvalidToolResult = errors.New("internal: invalid tool result JSONB")

func validateToolResult(step seams.ToolStep) error {
	raw := step.ResultJSON
	if len(raw) == 0 {
		return nil
	}
	if validateJSONBBytes(raw) {
		return nil
	}
	return fmt.Errorf("%w: tool_name=%q step_id=%q payload_byte_count=%d", errInvalidToolResult, step.ToolName, step.StepID, len(raw))
}

// Scan escapes before decoding loses duplicate keys or replaces lone surrogates.
func validateJSONBBytes(raw []byte) bool {
	if !json.Valid(raw) || !utf8.Valid(raw) {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		// json.Valid guarantees four hexadecimal digits after each unescaped \u.
		unit, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		switch {
		case unit == 0 || (unit >= 0xdc00 && unit <= 0xdfff):
			return false
		case unit >= 0xd800 && unit <= 0xdbff:
			if i+7 > len(raw) || string(raw[i+1:i+3]) != `\u` {
				return false
			}
			low, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if low < 0xdc00 || low > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}

func (s *Store) CreateToolStep(ctx context.Context, guard *seams.LeaseGuard, step seams.ToolStep) error {
	if err := validateToolResult(step); err != nil {
		return err
	}
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if err := verifyGuardPGX(ctx, tx, guard); err != nil {
			return err
		}
		var resJSON any
		if len(step.ResultJSON) > 0 {
			resJSON = []byte(step.ResultJSON)
		}
		_, err := tx.Exec(ctx, `
INSERT INTO tool_steps (
    step_id, user_id, thread_id, turn_id, run_id, workspace_id, parent_step_id, call_seq,
    is_codemode, script_source, tool_name, idempotent, status, args_digest, remote_handle,
    output_offset, unknown_probes, next_probe_at, reconciled_by, reconcile_evidence,
    artifact_id, result_summary, codemode_result_json
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)`,
			step.StepID, step.UserID, step.ThreadID, step.TurnID, step.RunID,
			nullStr(step.WorkspaceID), nullStr(step.ParentStepID), step.CallSeq,
			step.IsCodemode, nullStr(step.ScriptSource), step.ToolName, step.Idempotent,
			step.Status, step.ArgsDigest, nullStr(step.RemoteHandle), step.OutputOffset,
			step.UnknownProbes, step.NextProbeAt, nullStr(step.ReconciledBy), nullStr(step.ReconcileEvidence),
			nullStr(step.ArtifactID), nullStr(step.ResultSummary), resJSON,
		)
		return mapPGErr(err)
	})
}

const selectToolStepCols = `
SELECT step_id, user_id, thread_id, turn_id, run_id, COALESCE(parent_step_id,''), call_seq,
       is_codemode, COALESCE(script_source,''), tool_name, idempotent, status, args_digest,
       COALESCE(workspace_id,''), COALESCE(remote_handle,''), output_offset, unknown_probes,
       next_probe_at, COALESCE(reconciled_by,''), COALESCE(reconcile_evidence,''),
       COALESCE(artifact_id,''), COALESCE(result_summary,''), codemode_result_json, updated_at
  FROM tool_steps`

func scanToolStep(row pgx.Row) (seams.ToolStep, error) {
	var st seams.ToolStep
	err := row.Scan(
		&st.StepID, &st.UserID, &st.ThreadID, &st.TurnID, &st.RunID, &st.ParentStepID, &st.CallSeq,
		&st.IsCodemode, &st.ScriptSource, &st.ToolName, &st.Idempotent, &st.Status, &st.ArgsDigest,
		&st.WorkspaceID, &st.RemoteHandle, &st.OutputOffset, &st.UnknownProbes,
		&st.NextProbeAt, &st.ReconciledBy, &st.ReconcileEvidence,
		&st.ArtifactID, &st.ResultSummary, &st.ResultJSON, &st.UpdatedAt,
	)
	return st, mapPGErr(err)
}

func (s *Store) GetToolStep(ctx context.Context, stepID string) (*seams.ToolStep, error) {
	var st seams.ToolStep
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		var err error
		st, err = scanToolStep(tx.QueryRow(ctx, selectToolStepCols+` WHERE step_id = $1`, stepID))
		return err
	})
	if err != nil {
		return nil, err
	}
	return &st, nil
}

func (s *Store) GetCodemodeJournalStep(ctx context.Context, parentStepID string, callSeq int) (*seams.ToolStep, error) {
	var st seams.ToolStep
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		var err error
		st, err = scanToolStep(tx.QueryRow(ctx, selectToolStepCols+` WHERE parent_step_id = $1 AND call_seq = $2`, parentStepID, callSeq))
		return err
	})
	if err != nil {
		return nil, err
	}
	return &st, nil
}

func (s *Store) UpdateToolStep(ctx context.Context, guard *seams.LeaseGuard, step seams.ToolStep) error {
	if err := validateToolResult(step); err != nil {
		return err
	}
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if err := verifyGuardPGX(ctx, tx, guard); err != nil {
			return err
		}
		var resJSON any
		if len(step.ResultJSON) > 0 {
			resJSON = []byte(step.ResultJSON)
		}
		tag, err := tx.Exec(ctx, `
UPDATE tool_steps
   SET status = $2, remote_handle = $3, output_offset = $4, unknown_probes = $5,
       next_probe_at = $6, reconciled_by = $7, reconcile_evidence = $8,
       artifact_id = $9, result_summary = $10, codemode_result_json = COALESCE($11::jsonb, codemode_result_json),
       updated_at = now()
 WHERE step_id = $1`,
			step.StepID, step.Status, nullStr(step.RemoteHandle), step.OutputOffset, step.UnknownProbes,
			step.NextProbeAt, nullStr(step.ReconciledBy), nullStr(step.ReconcileEvidence),
			nullStr(step.ArtifactID), nullStr(step.ResultSummary), resJSON,
		)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

func (s *Store) ListPendingStepsForTurn(ctx context.Context, turnID string) ([]seams.ToolStep, error) {
	var out []seams.ToolStep
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, selectToolStepCols+` WHERE turn_id = $1 AND status IN ('PENDING','WAITING_APPROVAL') ORDER BY step_id ASC`, turnID)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			st, err := scanToolStep(rows)
			if err != nil {
				return err
			}
			out = append(out, st)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) ListUnknownStepsDue(ctx context.Context, now time.Time, maxProbes, limit int) ([]seams.ToolStep, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []seams.ToolStep
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, selectToolStepCols+`
 WHERE status = 'UNKNOWN' AND unknown_probes < $1
   AND (next_probe_at IS NULL OR next_probe_at <= $2)
 ORDER BY next_probe_at ASC NULLS FIRST
 LIMIT $3`, maxProbes, now, limit)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			st, err := scanToolStep(rows)
			if err != nil {
				return err
			}
			out = append(out, st)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) CountUnknownStepsForThread(ctx context.Context, threadID string) (int, error) {
	var n int
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `SELECT COUNT(*) FROM tool_steps WHERE thread_id = $1 AND status = 'UNKNOWN'`, threadID).Scan(&n))
	})
	return n, err
}

func (s *Store) ReconcileUnknownStep(ctx context.Context, threadID, stepID, outcome, adminUser, evidence, resultSummary string) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE tool_steps
   SET status = $3, reconciled_by = $4, reconcile_evidence = $5, result_summary = $6, updated_at = now()
 WHERE step_id = $1 AND thread_id = $2`,
			stepID, threadID, outcome, adminUser, evidence, resultSummary)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		var remaining int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM tool_steps WHERE thread_id = $1 AND status = 'UNKNOWN'`, threadID).Scan(&remaining); err != nil {
			return mapPGErr(err)
		}
		if remaining == 0 {
			if _, err := tx.Exec(ctx, `
UPDATE threads
   SET blocked_unknown = FALSE,
       next_ready_at = CASE WHEN lifecycle_status = 'ACTIVE' THEN LEAST(COALESCE(next_ready_at, now()), now()) ELSE next_ready_at END
 WHERE thread_id = $1`, threadID); err != nil {
				return mapPGErr(err)
			}
			if _, err := tx.Exec(ctx, `
UPDATE user_inbox_items
   SET status = 'RESOLVED', resolved_by = $2, resolved_at = now()
 WHERE thread_id = $1 AND kind = 'UNKNOWN_RECONCILE' AND status = 'OPEN'`, threadID, adminUser); err != nil {
				return mapPGErr(err)
			}
		}
		return nil
	})
}

// --- Interactions & Unified User Inbox ---

func (s *Store) CreateInteraction(ctx context.Context, guard *seams.LeaseGuard, inter seams.Interaction) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if err := verifyGuardPGX(ctx, tx, guard); err != nil {
			return err
		}
		status := inter.Status
		if status == "" {
			status = "PENDING"
		}
		_, err := tx.Exec(ctx, `
INSERT INTO interactions (interaction_id, user_id, thread_id, turn_id, step_id, kind, prompt_json, status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			inter.InteractionID, inter.UserID, inter.ThreadID, inter.TurnID, nullStr(inter.StepID),
			inter.Kind, jsonOrEmptyObj(inter.PromptJSON), status,
		)
		if err == nil {
			return notifyTx(ctx, tx, seams.InteractionNotification(inter))
		}
		return mapPGErr(err)
	})
}

func (s *Store) GetInteraction(ctx context.Context, interactionID string) (*seams.Interaction, error) {
	var in seams.Interaction
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT interaction_id, user_id, thread_id, turn_id, COALESCE(step_id,''), kind, prompt_json,
       status, decision_json, COALESCE(resolved_by,''), created_at, resolved_at
  FROM interactions WHERE interaction_id = $1`, interactionID).Scan(
			&in.InteractionID, &in.UserID, &in.ThreadID, &in.TurnID, &in.StepID, &in.Kind, &in.PromptJSON,
			&in.Status, &in.DecisionJSON, &in.ResolvedBy, &in.CreatedAt, &in.ResolvedAt,
		))
	})
	if err != nil {
		return nil, err
	}
	return &in, nil
}

func (s *Store) SupersedeDesktopTakeover(ctx context.Context, guard *seams.LeaseGuard, steerID int64, interactionID, summary string, ev seams.ThreadEvent) error {
	if guard == nil || guard.ThreadID != ev.ThreadID {
		return seams.ErrFenced
	}
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if err := verifyGuardPGX(ctx, tx, guard); err != nil {
			return err
		}
		var itemID, sessionID string
		err := tx.QueryRow(ctx, `UPDATE user_inbox_items SET status='CANCELLED',resolved_at=now()
 WHERE user_id=$1 AND thread_id=$2 AND kind='DESKTOP_TAKEOVER' AND status='OPEN'
 AND dedup_key='DESKTOP_TAKEOVER:' || $3 AND payload_json->>'interaction_id'=$4
 AND EXISTS (SELECT 1 FROM turns WHERE turn_id=$5 AND thread_id=$2 AND user_id=$1 AND status='WAITING')
 AND EXISTS (SELECT 1 FROM control_inbox WHERE id=$6 AND thread_id=$2 AND turn_id=$5 AND kind='STEER' AND status='PENDING')
 AND NOT EXISTS (SELECT 1 FROM tool_steps WHERE thread_id=$2 AND (status='UNKNOWN' OR
   (turn_id=$5 AND step_id<>$3 AND status IN ('PENDING','WAITING_APPROVAL'))))
 RETURNING item_id,session_id`, ev.UserID, ev.ThreadID, ev.StepID, interactionID, ev.TurnID, steerID).Scan(&itemID, &sessionID)
		if errors.Is(err, pgx.ErrNoRows) {
			return seams.ErrConflict
		}
		if err != nil {
			return mapPGErr(err)
		}
		tag, err := tx.Exec(ctx, `UPDATE interactions SET status='CANCELLED',resolved_at=now(),decision_json=$1
 WHERE interaction_id=$2 AND user_id=$3 AND thread_id=$4 AND turn_id=$5 AND step_id=$6
 AND kind='DESKTOP_TAKEOVER' AND status='PENDING'`, seams.SupersededTakeover, interactionID, ev.UserID, ev.ThreadID, ev.TurnID, ev.StepID)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() != 1 {
			return seams.ErrConflict
		}
		tag, err = tx.Exec(ctx, `UPDATE tool_steps SET status='COMPLETED',result_summary=$1,codemode_result_json=$2,updated_at=now()
 WHERE step_id=$3 AND turn_id=$4 AND thread_id=$5 AND tool_name='desktop_action' AND status='WAITING_APPROVAL'`, summary, seams.SupersededTakeover, ev.StepID, ev.TurnID, ev.ThreadID)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() != 1 {
			return seams.ErrConflict
		}
		if _, err := appendThreadEventTx(ctx, tx, ev); err != nil {
			return err
		}
		payload := seams.TakeoverClosedPayload(itemID, ev.ThreadID)
		var seq int64
		if err := tx.QueryRow(ctx, sqlNextSessionFeedSeq, sessionID).Scan(&seq); err != nil {
			return mapPGErr(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO session_feed(session_id,feed_seq,user_id,kind,payload) VALUES($1,$2,$3,'inbox.resolved',$4)`, sessionID, seq, ev.UserID, payload); err != nil {
			return mapPGErr(err)
		}
		_, err = appendUserFeedTx(ctx, tx, ev.UserID, "inbox.resolved", payload)
		return err
	})
}

func (s *Store) ResolveInteraction(ctx context.Context, interactionID, status, resolvedBy string, decisionJSON json.RawMessage) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		var dec any
		if len(decisionJSON) > 0 {
			dec = []byte(decisionJSON)
		}
		tag, err := tx.Exec(ctx, `
UPDATE interactions SET status = $2, resolved_by = $3, decision_json = COALESCE($4::jsonb, decision_json), resolved_at = now()
 WHERE interaction_id = $1 AND (kind <> 'DESKTOP_TAKEOVER' OR status='PENDING')`, interactionID, status, resolvedBy, dec)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

func (s *Store) CancelPendingInteractionsForThread(ctx context.Context, threadID string) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE interactions SET status = 'CANCELLED', resolved_at = now() WHERE thread_id = $1 AND status = 'PENDING'`, threadID)
		return mapPGErr(err)
	})
}

func (s *Store) OpenUserInboxItem(ctx context.Context, item seams.UserInboxItem) (*seams.UserInboxItem, error) {
	var out seams.UserInboxItem
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		prio := item.Priority
		if prio == 0 {
			prio = 50
		}
		_, err := tx.Exec(ctx, `
INSERT INTO user_inbox_items (item_id, user_id, session_id, thread_id, bot_id, kind, priority, dedup_key, title, payload_json, lineage_json, status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'OPEN')
ON CONFLICT (user_id, dedup_key) WHERE status = 'OPEN' DO NOTHING`,
			item.ItemID, item.UserID, item.SessionID, item.ThreadID, nullStr(item.BotID),
			item.Kind, prio, item.DedupKey, item.Title, jsonOrEmptyObj(item.PayloadJSON), jsonOrEmptyObj(item.LineageJSON),
		)
		if err != nil {
			return mapPGErr(err)
		}
		return mapPGErr(tx.QueryRow(ctx, `
SELECT item_id, user_id, session_id, thread_id, COALESCE(bot_id,''), kind, priority, dedup_key,
       title, payload_json, lineage_json, status, COALESCE(resolved_by,''), created_at, resolved_at
  FROM user_inbox_items
 WHERE user_id = $1 AND dedup_key = $2 AND status = 'OPEN'`, item.UserID, item.DedupKey).Scan(
			&out.ItemID, &out.UserID, &out.SessionID, &out.ThreadID, &out.BotID, &out.Kind, &out.Priority, &out.DedupKey,
			&out.Title, &out.PayloadJSON, &out.LineageJSON, &out.Status, &out.ResolvedBy, &out.CreatedAt, &out.ResolvedAt,
		))
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) GetUserInboxItem(ctx context.Context, userID, itemID string) (*seams.UserInboxItem, error) {
	var out seams.UserInboxItem
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT item_id, user_id, session_id, thread_id, COALESCE(bot_id,''), kind, priority, dedup_key,
       title, payload_json, lineage_json, status, COALESCE(resolved_by,''), created_at, resolved_at
  FROM user_inbox_items WHERE item_id = $1 AND user_id = $2`, itemID, userID).Scan(
			&out.ItemID, &out.UserID, &out.SessionID, &out.ThreadID, &out.BotID, &out.Kind, &out.Priority, &out.DedupKey,
			&out.Title, &out.PayloadJSON, &out.LineageJSON, &out.Status, &out.ResolvedBy, &out.CreatedAt, &out.ResolvedAt,
		))
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) ListUserInboxItems(ctx context.Context, userID, status string) ([]seams.UserInboxItem, error) {
	var out []seams.UserInboxItem
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		q := `
SELECT item_id, user_id, session_id, thread_id, COALESCE(bot_id,''), kind, priority, dedup_key,
       title, payload_json, lineage_json, status, COALESCE(resolved_by,''), created_at, resolved_at
  FROM user_inbox_items
 WHERE user_id = $1`
		args := []any{userID}
		if status != "" {
			q += ` AND status = $2`
			args = append(args, status)
		}
		q += ` ORDER BY priority DESC, created_at ASC, item_id ASC`
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var it seams.UserInboxItem
			if err := rows.Scan(
				&it.ItemID, &it.UserID, &it.SessionID, &it.ThreadID, &it.BotID, &it.Kind, &it.Priority, &it.DedupKey,
				&it.Title, &it.PayloadJSON, &it.LineageJSON, &it.Status, &it.ResolvedBy, &it.CreatedAt, &it.ResolvedAt,
			); err != nil {
				return mapPGErr(err)
			}
			out = append(out, it)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) ListUserInboxItemsPage(ctx context.Context, userID, status string, after *seams.InboxCursor, limit int) ([]seams.UserInboxItem, *seams.InboxCursor, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	var out []seams.UserInboxItem
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		q := `
SELECT item_id, user_id, session_id, thread_id, COALESCE(bot_id,''), kind, priority, dedup_key,
       title, payload_json, lineage_json, status, COALESCE(resolved_by,''), created_at, resolved_at
  FROM user_inbox_items
 WHERE user_id = $1`
		args := []any{userID}
		idx := 2
		if status != "" {
			q += fmt.Sprintf(` AND status = $%d`, idx)
			args = append(args, status)
			idx++
		}
		if after != nil {
			q += fmt.Sprintf(` AND (priority < $%d OR (priority = $%d AND created_at > $%d) OR (priority = $%d AND created_at = $%d AND item_id > $%d))`,
				idx, idx, idx+1, idx, idx+1, idx+2)
			args = append(args, after.Priority, after.CreatedAt, after.ItemID)
			idx += 3
		}
		q += fmt.Sprintf(` ORDER BY priority DESC, created_at ASC, item_id ASC LIMIT $%d`, idx)
		args = append(args, limit+1)

		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var it seams.UserInboxItem
			if err := rows.Scan(
				&it.ItemID, &it.UserID, &it.SessionID, &it.ThreadID, &it.BotID, &it.Kind, &it.Priority, &it.DedupKey,
				&it.Title, &it.PayloadJSON, &it.LineageJSON, &it.Status, &it.ResolvedBy, &it.CreatedAt, &it.ResolvedAt,
			); err != nil {
				return mapPGErr(err)
			}
			out = append(out, it)
		}
		return mapPGErr(rows.Err())
	})
	if err != nil {
		return nil, nil, err
	}
	var next *seams.InboxCursor
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		next = &seams.InboxCursor{
			Priority:  last.Priority,
			CreatedAt: last.CreatedAt,
			ItemID:    last.ItemID,
		}
	}
	return out, next, nil
}

func (s *Store) HasSessionAlwaysAllow(ctx context.Context, userID, sessionID, botID, workspaceID, toolName string) (bool, error) {
	if userID == "" || sessionID == "" || toolName == "" {
		return false, nil
	}
	var exists bool
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1
      FROM user_inbox_items it
      JOIN interactions inter
        ON inter.interaction_id = it.payload_json->>'interaction_id'
       AND inter.user_id = $1
     WHERE it.user_id = $1
       AND it.session_id = $2
       AND it.kind = 'APPROVAL'
       AND it.status = 'RESOLVED'
       AND LOWER(COALESCE(it.payload_json->>'tool_name', '')) = LOWER($5)
       AND (COALESCE(it.bot_id, '') = '' OR it.bot_id = $3)
       AND (COALESCE(inter.prompt_json->>'bot_id', '') = '' OR inter.prompt_json->>'bot_id' = $3)
       AND (COALESCE(inter.prompt_json->>'workspace_id', '') = '' OR inter.prompt_json->>'workspace_id' = $4)
       AND COALESCE(NULLIF(it.payload_json->>'bot_id', ''), NULLIF(it.bot_id, ''), NULLIF(inter.prompt_json->>'bot_id', ''), '') = $3
       AND COALESCE(NULLIF(it.payload_json->>'workspace_id', ''), NULLIF(inter.prompt_json->>'workspace_id', ''), '') = $4
       AND UPPER(BTRIM(COALESCE(inter.decision_json->>'decision', ''))) = 'ALWAYS_ALLOW_IN_SESSION'
)`, userID, sessionID, botID, workspaceID, toolName).Scan(&exists))
	})
	return exists, err
}

func (s *Store) ResolveUserInboxItem(ctx context.Context, userID, itemID, status, resolvedBy string) (*seams.UserInboxItem, error) {
	var out seams.UserInboxItem
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
UPDATE user_inbox_items
 SET status = $3, resolved_by = $4, resolved_at = now()
 WHERE item_id = $1 AND user_id = $2 AND (kind <> 'DESKTOP_TAKEOVER' OR status='OPEN')
RETURNING item_id, user_id, session_id, thread_id, COALESCE(bot_id,''), kind, priority, dedup_key,
          title, payload_json, lineage_json, status, COALESCE(resolved_by,''), created_at, resolved_at`,
			itemID, userID, status, resolvedBy).Scan(
			&out.ItemID, &out.UserID, &out.SessionID, &out.ThreadID, &out.BotID, &out.Kind, &out.Priority, &out.DedupKey,
			&out.Title, &out.PayloadJSON, &out.LineageJSON, &out.Status, &out.ResolvedBy, &out.CreatedAt, &out.ResolvedAt,
		))
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) CancelOpenInboxItemsForThread(ctx context.Context, threadID string) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE user_inbox_items SET status = 'CANCELLED', resolved_at = now() WHERE thread_id = $1 AND status = 'OPEN'`, threadID)
		return mapPGErr(err)
	})
}

// --- Swarm ---

func (s *Store) CreateSwarmJob(ctx context.Context, job seams.SwarmJob) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		status := job.Status
		if status == "" {
			status = "RUNNING"
		}
		_, err := tx.Exec(ctx, `
INSERT INTO swarm_jobs (job_id, user_id, session_id, parent_thread_id, parent_turn_id, status)
VALUES ($1,$2,$3,$4,$5,$6)`,
			job.JobID, job.UserID, job.SessionID, job.ParentThreadID, job.ParentTurnID, status,
		)
		return mapPGErr(err)
	})
}

func (s *Store) GetSwarmJob(ctx context.Context, jobID string) (*seams.SwarmJob, error) {
	var j seams.SwarmJob
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT job_id, user_id, session_id, parent_thread_id, parent_turn_id, status, created_at, ended_at
  FROM swarm_jobs WHERE job_id = $1`, jobID).Scan(
			&j.JobID, &j.UserID, &j.SessionID, &j.ParentThreadID, &j.ParentTurnID, &j.Status, &j.CreatedAt, &j.EndedAt,
		))
	})
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func (s *Store) UpdateSwarmJobStatus(ctx context.Context, jobID, status string) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE swarm_jobs SET status = $2, ended_at = CASE WHEN $2 <> 'RUNNING' THEN now() ELSE ended_at END
 WHERE job_id = $1`, jobID, status)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

func (s *Store) CreateSwarmWorker(ctx context.Context, worker seams.SwarmWorker, thread seams.Thread) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		kind := thread.Kind
		if kind == "" {
			kind = "SWARM_WORKER"
		}
		life := thread.LifecycleStatus
		if life == "" {
			life = "ACTIVE"
		}
		agentName := thread.AgentName
		if agentName == "" {
			agentName = "swarm-worker"
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO threads (thread_id, user_id, session_id, parent_thread_id, agent_name, kind, lifecycle_status, owner_bot_id, parent_step_id, next_ready_at, workspace_binding_key)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			thread.ThreadID, worker.UserID, thread.SessionID, nullStr(thread.ParentThreadID), agentName,
			kind, life, nullStr(thread.OwnerBotID), nullStr(thread.ParentStepID), thread.NextReadyAt, nullStr(thread.WorkspaceBindingKey),
		); err != nil {
			return mapPGErr(err)
		}
		status := worker.Status
		if status == "" {
			status = "QUEUED"
		}
		_, err := tx.Exec(ctx, `
INSERT INTO swarm_workers (worker_id, job_id, user_id, thread_id, mount_id, role_desc, status, telemetry_json, summary_text, diff_artifact_id, report_artifact_id, shared_path, deadline_at, outcome_code)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
			worker.WorkerID, worker.JobID, worker.UserID, thread.ThreadID, nullStr(worker.MountID),
			worker.RoleDesc, status, jsonOrEmptyObj(worker.TelemetryJSON), nullStr(worker.SummaryText), nullStr(worker.DiffArtifactID),
			nullStr(worker.ReportArtifactID), worker.SharedPath, worker.DeadlineAt, worker.OutcomeCode,
		)
		return mapPGErr(err)
	})
}

func (s *Store) GetSwarmWorker(ctx context.Context, workerID string) (*seams.SwarmWorker, error) {
	var w seams.SwarmWorker
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT worker_id, job_id, user_id, thread_id, COALESCE(mount_id,''), role_desc, status,
       telemetry_json, COALESCE(summary_text,''), COALESCE(diff_artifact_id,''),
       COALESCE(report_artifact_id,''), COALESCE(shared_path,''), deadline_at, COALESCE(outcome_code,''), updated_at
  FROM swarm_workers WHERE worker_id = $1`, workerID).Scan(
			&w.WorkerID, &w.JobID, &w.UserID, &w.ThreadID, &w.MountID, &w.RoleDesc, &w.Status,
			&w.TelemetryJSON, &w.SummaryText, &w.DiffArtifactID,
			&w.ReportArtifactID, &w.SharedPath, &w.DeadlineAt, &w.OutcomeCode, &w.UpdatedAt,
		))
	})
	if err != nil {
		return nil, err
	}
	return &w, nil
}

func (s *Store) GetSwarmWorkerByThread(ctx context.Context, threadID string) (*seams.SwarmWorker, error) {
	var w seams.SwarmWorker
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT worker_id, job_id, user_id, thread_id, COALESCE(mount_id,''), role_desc, status,
       telemetry_json, COALESCE(summary_text,''), COALESCE(diff_artifact_id,''),
       COALESCE(report_artifact_id,''), COALESCE(shared_path,''), deadline_at, COALESCE(outcome_code,''), updated_at
  FROM swarm_workers WHERE thread_id = $1`, threadID).Scan(
			&w.WorkerID, &w.JobID, &w.UserID, &w.ThreadID, &w.MountID, &w.RoleDesc, &w.Status,
			&w.TelemetryJSON, &w.SummaryText, &w.DiffArtifactID,
			&w.ReportArtifactID, &w.SharedPath, &w.DeadlineAt, &w.OutcomeCode, &w.UpdatedAt,
		))
	})
	if err != nil {
		return nil, err
	}
	return &w, nil
}

func (s *Store) ListSwarmWorkersByJob(ctx context.Context, jobID string) ([]seams.SwarmWorker, error) {
	var out []seams.SwarmWorker
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT worker_id, job_id, user_id, thread_id, COALESCE(mount_id,''), role_desc, status,
       telemetry_json, COALESCE(summary_text,''), COALESCE(diff_artifact_id,''),
       COALESCE(report_artifact_id,''), COALESCE(shared_path,''), deadline_at, COALESCE(outcome_code,''), updated_at
  FROM swarm_workers WHERE job_id = $1 ORDER BY worker_id ASC`, jobID)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var w seams.SwarmWorker
			if err := rows.Scan(
				&w.WorkerID, &w.JobID, &w.UserID, &w.ThreadID, &w.MountID, &w.RoleDesc, &w.Status,
				&w.TelemetryJSON, &w.SummaryText, &w.DiffArtifactID,
				&w.ReportArtifactID, &w.SharedPath, &w.DeadlineAt, &w.OutcomeCode, &w.UpdatedAt,
			); err != nil {
				return mapPGErr(err)
			}
			out = append(out, w)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) CountActiveSwarmWorkers(ctx context.Context, sessionID string) (int, error) {
	var n int
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT COUNT(*)
  FROM swarm_workers w
  JOIN swarm_jobs j ON j.job_id = w.job_id
 WHERE j.session_id = $1 AND w.status IN ('QUEUED','RUNNING')`, sessionID).Scan(&n))
	})
	return n, err
}

func (s *Store) UpdateSwarmWorker(ctx context.Context, worker seams.SwarmWorker) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE swarm_workers
   SET status = $2, telemetry_json = $3, summary_text = $4, diff_artifact_id = $5,
       mount_id = COALESCE($6, mount_id),
       report_artifact_id = COALESCE($7, report_artifact_id),
       shared_path = CASE WHEN $8 <> '' THEN $8 ELSE shared_path END,
       deadline_at = COALESCE($9, deadline_at),
       outcome_code = CASE WHEN $10 <> '' THEN $10 ELSE outcome_code END,
       updated_at = now()
 WHERE worker_id = $1`,
			worker.WorkerID, worker.Status, jsonOrEmptyObj(worker.TelemetryJSON),
			nullStr(worker.SummaryText), nullStr(worker.DiffArtifactID), nullStr(worker.MountID),
			nullStr(worker.ReportArtifactID), worker.SharedPath, worker.DeadlineAt, worker.OutcomeCode,
		)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

// --- Artifacts, Skills, MCP Bindings, Snapshots ---

func (s *Store) CreateArtifact(ctx context.Context, art seams.Artifact) error {
	return s.withUserPGX(ctx, art.UserID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO artifacts (artifact_id, user_id, workspace_id, session_id, kind, filename, mime_type, size_bytes, content_sha, oss_key, expires_at, point_context)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
			art.ArtifactID, art.UserID, nullStr(art.WorkspaceID), nullStr(art.SessionID),
			art.Kind, art.Filename, nullStr(art.MimeType), art.SizeBytes, art.ContentSHA, art.OSSKey, art.ExpiresAt, art.PointContext,
		)
		return mapPGErr(err)
	})
}

func (s *Store) GetArtifact(ctx context.Context, userID, artifactID string) (*seams.Artifact, error) {
	var a seams.Artifact
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT artifact_id, user_id, COALESCE(workspace_id,''), COALESCE(session_id,''), kind, filename,
       COALESCE(mime_type,''), size_bytes, content_sha, oss_key, expires_at, created_at, point_context
  FROM artifacts WHERE artifact_id = $1 AND user_id = $2`, artifactID, userID).Scan(
			&a.ArtifactID, &a.UserID, &a.WorkspaceID, &a.SessionID, &a.Kind, &a.Filename,
			&a.MimeType, &a.SizeBytes, &a.ContentSHA, &a.OSSKey, &a.ExpiresAt, &a.CreatedAt, &a.PointContext,
		))
	})
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *Store) ListSkills(ctx context.Context, userID string) ([]seams.Skill, error) {
	return list[seams.Skill](ctx, s.withWorkerPGX, `
SELECT `+skillColumns+`
  FROM skills
 WHERE enabled = TRUE AND status <> 'ARCHIVED' AND (owner_user_id IS NULL OR owner_user_id = $1)
 ORDER BY name ASC, version ASC`, userID)
}

func (s *Store) PublishSkill(ctx context.Context, skill seams.Skill) error {
	skill.DefaultGlobal = true
	_, _, err := s.UpsertSkill(ctx, skill, "PERSON", skill.OwnerUserID)
	return err
}

func (s *Store) ListMCPBindings(ctx context.Context, userID, sessionID string) ([]seams.MCPBinding, error) {
	var out []seams.MCPBinding
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT binding_id, scope_kind, scope_id, COALESCE(user_id,''), name, transport,
       endpoint_url, COALESCE(secret_ref,''), enabled, created_at
  FROM mcp_bindings
 WHERE enabled = TRUE
   AND (
        scope_kind = 'GLOBAL'
     OR (scope_kind = 'USER' AND (scope_id = $1 OR user_id = $1))
     OR (scope_kind = 'SESSION' AND scope_id = $2 AND (user_id IS NULL OR user_id = $1))
   )
 ORDER BY name ASC`, userID, sessionID)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var b seams.MCPBinding
			if err := rows.Scan(&b.BindingID, &b.ScopeKind, &b.ScopeID, &b.UserID, &b.Name,
				&b.Transport, &b.EndpointURL, &b.SecretRef, &b.Enabled, &b.CreatedAt); err != nil {
				return mapPGErr(err)
			}
			out = append(out, b)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) CreateMCPBinding(ctx context.Context, b seams.MCPBinding) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO mcp_bindings (binding_id, scope_kind, scope_id, user_id, name, transport, endpoint_url, secret_ref, enabled)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			b.BindingID, b.ScopeKind, b.ScopeID, nullStr(b.UserID), b.Name,
			b.Transport, b.EndpointURL, nullStr(b.SecretRef), b.Enabled,
		)
		return mapPGErr(err)
	})
}

func (s *Store) CreateWorkspaceSnapshot(ctx context.Context, snap seams.WorkspaceSnapshot) error {
	return s.withUserPGX(ctx, snap.UserID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO workspace_snapshots (snapshot_id, user_id, workspace_id, trigger_kind, parent_id, manifest_key, archive_key, file_count, size_bytes)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			snap.SnapshotID, snap.UserID, snap.WorkspaceID, snap.TriggerKind, nullStr(snap.ParentID),
			snap.ManifestKey, snap.ArchiveKey, snap.FileCount, snap.SizeBytes,
		)
		return mapPGErr(err)
	})
}

func (s *Store) ListWorkspaceSnapshots(ctx context.Context, userID, workspaceID string) ([]seams.WorkspaceSnapshot, error) {
	var out []seams.WorkspaceSnapshot
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT snapshot_id, user_id, workspace_id, trigger_kind, COALESCE(parent_id,''),
       manifest_key, archive_key, file_count, size_bytes, created_at
  FROM workspace_snapshots
 WHERE user_id = $1 AND workspace_id = $2
 ORDER BY created_at DESC`, userID, workspaceID)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var sn seams.WorkspaceSnapshot
			if err := rows.Scan(&sn.SnapshotID, &sn.UserID, &sn.WorkspaceID, &sn.TriggerKind, &sn.ParentID,
				&sn.ManifestKey, &sn.ArchiveKey, &sn.FileCount, &sn.SizeBytes, &sn.CreatedAt); err != nil {
				return mapPGErr(err)
			}
			out = append(out, sn)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

func (s *Store) HasCompletedScreenshot(ctx context.Context, userID, threadID, turnID, workspaceID string) (bool, error) {
	var found bool
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tool_steps WHERE user_id=$1 AND thread_id=$2 AND turn_id=$3 AND workspace_id=$4 AND tool_name='desktop_screenshot' AND status='COMPLETED')`, userID, threadID, turnID, workspaceID).Scan(&found)
	})
	return found, err
}
