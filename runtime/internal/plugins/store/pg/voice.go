package pg

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// Serialize membership checks, CAS and receipt eviction across gateway replicas.
func lockVoice(ctx context.Context, tx pgx.Tx, u, t string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,hashtextextended($2,0)))`, u, t)
	return mapPGErr(err)
}

// Recover watcher-owned members from their durable inbox requests, in submission order.
const captureMembers = `ARRAY(SELECT i.turn_id FROM control_inbox i
 WHERE i.user_id=c.user_id AND i.thread_id=c.thread_id AND i.kind='SUBMIT'
 AND i.request_id LIKE '` + seams.VoiceCapturePrefix + `%' AND c.member_turn_ids_json ? i.turn_id ORDER BY i.id)`

func readCalls(ctx context.Context, tx pgx.Tx, u, t string) ([]seams.VoiceCall, error) {
	rows, err := tx.Query(ctx, `SELECT c.call_id,c.thread_id,c.bot_id,c.started_at,c.ended_at,c.timezone,c.duration_sec,c.status,c.title,c.summary,
 c.member_turn_ids_json,c.job_turn_ids_json,c.feedback,c.feedback_comment,c.title_status,c.revision,
 (SELECT jsonb_agg(jsonb_build_object('id',v.utterance_id,'role',v.role,'text',v.text,'offset_ms',v.offset_ms,
 'played_ms',v.played_ms,'interrupted',v.interrupted) ORDER BY v.seq) FROM voice_call_utterances v
 WHERE (v.user_id,v.thread_id,v.call_id)=(c.user_id,c.thread_id,c.call_id)), `+captureMembers+`
 FROM voice_calls c WHERE c.user_id=$1 AND c.thread_id=$2 ORDER BY c.started_at,c.created_at,c.call_id`, u, t)
	if err != nil {
		return nil, mapPGErr(err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (seams.VoiceCall, error) {
		var c seams.VoiceCall
		err := row.Scan(&c.CallID, &c.ThreadID, &c.BotID, &c.StartedAt, &c.EndedAt, &c.Timezone, &c.Duration, &c.Status, &c.Title, &c.Summary, &c.TurnIDs, &c.JobTurnIDs, &c.Feedback, &c.FeedbackComment, &c.TitleStatus, &c.Revision, &c.Utterances, &c.CaptureTurnIDs)
		return c, err
	})
}

func (s *Store) ActiveVoiceTarget(ctx context.Context, u, sid string) (seams.VoiceTarget, error) {
	var target seams.VoiceTarget
	err := s.withUserPGX(ctx, u, func(tx pgx.Tx) error {
		return activeVoiceTarget(ctx, tx, u, sid, &target)
	})
	return target, err
}

func activeVoiceTarget(ctx context.Context, tx pgx.Tx, u, sid string, target *seams.VoiceTarget) error {
	rows, err := tx.Query(ctx, `SELECT c.thread_id,c.bot_id,c.call_id FROM voice_calls c
 JOIN threads t ON t.thread_id=c.thread_id AND t.user_id=c.user_id
 JOIN sessions s ON s.session_id=t.session_id AND s.user_id=t.user_id AND s.status='OPEN'
 JOIN bots b ON b.bot_id=c.bot_id AND b.user_id=c.user_id AND b.lifecycle_status='ACTIVE'
 AND (b.thread_id=t.thread_id OR b.main_thread_id=t.thread_id OR b.bot_id=t.owner_bot_id)
 WHERE c.user_id=$1 AND t.session_id=$2 AND t.lifecycle_status='ACTIVE'
 AND c.status='active' AND c.ended_at IS NULL LIMIT 2`, u, sid)
	if err != nil {
		return mapPGErr(err)
	}
	defer rows.Close()
	for rows.Next() {
		if target.CallID != "" {
			return seams.ErrConflict
		}
		if err := rows.Scan(&target.ThreadID, &target.BotID, &target.CallID); err != nil {
			return err
		}
	}
	if rows.Err() != nil {
		return rows.Err()
	}
	if target.CallID == "" {
		return seams.ErrNotFound
	}
	return nil
}

func (s *Store) ListVoiceCalls(ctx context.Context, u, t string) ([]seams.VoiceCall, error) {
	var calls []seams.VoiceCall
	err := s.withUserPGX(ctx, u, func(tx pgx.Tx) error {
		var err error
		calls, err = readCalls(ctx, tx, u, t)
		return err
	})
	return calls, err
}

func readReceipts(ctx context.Context, tx pgx.Tx, u, t string, a *seams.VoiceArchive) error {
	rows, err := tx.Query(ctx, `SELECT request_id,response_json FROM voice_call_receipts WHERE user_id=$1 AND thread_id=$2 ORDER BY created_at,request_id`, u, t)
	if err != nil {
		return mapPGErr(err)
	}
	defer rows.Close()
	a.Receipts = make(map[string]seams.VoiceCallReceipt)
	for rows.Next() {
		var id string
		var r seams.VoiceCallReceipt
		if err := rows.Scan(&id, &r); err != nil {
			return err
		}
		a.Receipts[id] = r
		a.ReceiptOrder = append(a.ReceiptOrder, id)
	}
	return rows.Err()
}

func (s *Store) LoadVoiceArchive(ctx context.Context, u, t string) (*seams.VoiceArchive, error) {
	var a seams.VoiceArchive
	err := s.withUserPGX(ctx, u, func(tx pgx.Tx) error {
		if err := lockVoice(ctx, tx, u, t); err != nil {
			return err
		}
		var err error
		a.Calls, err = readCalls(ctx, tx, u, t)
		if err != nil {
			return err
		}
		return readReceipts(ctx, tx, u, t, &a)
	})
	return &a, err
}

func writeCall(ctx context.Context, tx pgx.Tx, u string, c seams.VoiceCall) error {
	_, err := tx.Exec(ctx, `INSERT INTO voice_calls(user_id,thread_id,call_id,bot_id,started_at,ended_at,timezone,duration_sec,status,title,summary,member_turn_ids_json,job_turn_ids_json,feedback,feedback_comment,title_status,revision)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
 ON CONFLICT (user_id,thread_id,call_id) DO UPDATE SET ended_at=$6,timezone=$7,duration_sec=$8,status=$9,title=$10,summary=$11,
 member_turn_ids_json=$12,job_turn_ids_json=$13,feedback=$14,feedback_comment=$15,title_status=$16,revision=$17,updated_at=now()`, u, c.ThreadID, c.CallID, c.BotID, c.StartedAt, c.EndedAt, c.Timezone, c.Duration, c.Status, c.Title, c.Summary, append([]string{}, c.TurnIDs...), append([]string{}, c.JobTurnIDs...), c.Feedback, c.FeedbackComment, c.TitleStatus, c.Revision)
	if err != nil {
		return mapPGErr(err)
	}
	if _, err = tx.Exec(ctx, `DELETE FROM voice_call_utterances WHERE user_id=$1 AND thread_id=$2 AND call_id=$3`, u, c.ThreadID, c.CallID); err != nil {
		return mapPGErr(err)
	}
	if len(c.Utterances) == 0 {
		return nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO voice_call_utterances(user_id,thread_id,call_id,seq,utterance_id,role,text,offset_ms,played_ms,interrupted)
 SELECT $1,$2,$3,ord,v->>'id',v->>'role',v->>'text',(v->>'offset_ms')::bigint,(v->>'played_ms')::bigint,(v->>'interrupted')::boolean
 FROM jsonb_array_elements($4::jsonb) WITH ORDINALITY AS entries(v,ord)`, u, c.ThreadID, c.CallID, c.Utterances)
	return mapPGErr(err)
}

func writeReceipt(ctx context.Context, tx pgx.Tx, u, t, id string, r seams.VoiceCallReceipt) error {
	_, err := tx.Exec(ctx, `INSERT INTO voice_call_receipts(user_id,thread_id,request_id,digest,call_id,revision,response_json) VALUES($1,$2,$3,$4,$5,$6,$7)`, u, t, id, r.Digest, r.Call.CallID, r.Call.Revision, r)
	return mapPGErr(err)
}

func (s *Store) SaveVoiceCall(ctx context.Context, u string, c seams.VoiceCall, expected int, id, digest string) (*seams.VoiceCall, error) {
	t := c.ThreadID
	result := &c
	err := s.withUserPGX(ctx, u, func(tx pgx.Tx) error {
		if err := lockVoice(ctx, tx, u, t); err != nil {
			return err
		}
		var a seams.VoiceArchive
		if id != "" {
			if err := readReceipts(ctx, tx, u, t, &a); err != nil {
				return err
			}
			if _, ok := a.Receipts[id]; ok {
				var err error
				a.Calls, err = readCalls(ctx, tx, u, t)
				if err != nil {
					return err
				}
				result, err = a.Replay(id, digest)
				return err
			}
		}
		if expected > 0 {
			var ids []string
			err := tx.QueryRow(ctx, `SELECT `+captureMembers+` FROM voice_calls c WHERE user_id=$1 AND thread_id=$2 AND call_id=$3`, u, t, c.CallID).Scan(&ids)
			if err == pgx.ErrNoRows {
				return seams.ErrConflict
			}
			if err != nil {
				return mapPGErr(err)
			}
			c.PreserveCaptures(ids)
		}
		turns := slices.Concat(c.TurnIDs, c.JobTurnIDs)
		slices.Sort(turns)
		if len(slices.Compact(turns)) != len(turns) {
			return seams.ErrConflict
		}
		var rev int
		var overlap bool
		err := tx.QueryRow(ctx, `SELECT coalesce(max(revision) FILTER (WHERE call_id=$3),0),
 coalesce(bool_or((member_turn_ids_json || job_turn_ids_json) ?| $4::text[]) FILTER (WHERE call_id<>$3),false)
 FROM voice_calls WHERE user_id=$1 AND thread_id=$2`, u, t, c.CallID, turns).Scan(&rev, &overlap)
		if err != nil {
			return mapPGErr(err)
		}
		if rev != expected || c.Revision != expected+1 || overlap {
			return seams.ErrConflict
		}
		if err = writeCall(ctx, tx, u, c); err != nil {
			return err
		}
		if id == "" {
			return nil
		}
		prev := a.ReceiptOrder
		a.Remember(id, digest, c)
		for _, old := range prev {
			if _, ok := a.Receipts[old]; !ok {
				if _, err = tx.Exec(ctx, `DELETE FROM voice_call_receipts WHERE user_id=$1 AND thread_id=$2 AND request_id=$3`, u, t, old); err != nil {
					return err
				}
			}
		}
		return writeReceipt(ctx, tx, u, t, id, a.Receipts[id])
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) ImportVoiceArchive(ctx context.Context, u, t string, a seams.VoiceArchive) error {
	return s.withUserPGX(ctx, u, func(tx pgx.Tx) error {
		if err := lockVoice(ctx, tx, u, t); err != nil {
			return err
		}
		calls, err := readCalls(ctx, tx, u, t)
		if err != nil {
			return err
		}
		missing, err := a.MissingFrom(t, calls)
		if err != nil || len(missing.Calls) == 0 {
			return err
		}
		for _, c := range missing.Calls {
			if err := writeCall(ctx, tx, u, c); err != nil {
				return err
			}
		}
		var current seams.VoiceArchive
		if err := readReceipts(ctx, tx, u, t, &current); err != nil {
			return err
		}
		for _, id := range missing.ReceiptOrder {
			if _, ok := current.Receipts[id]; ok {
				continue
			}
			if err := writeReceipt(ctx, tx, u, t, id, missing.Receipts[id]); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM voice_call_receipts WHERE user_id=$1 AND thread_id=$2 AND request_id IN (SELECT request_id FROM voice_call_receipts WHERE user_id=$1 AND thread_id=$2 ORDER BY created_at DESC,request_id DESC OFFSET 64)`, u, t)
		return mapPGErr(err)
	})
}
