ALTER TABLE user_memories ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'FACT' CHECK (kind IN ('FACT','RULE'));

-- Retain superseded preferences as soft-deleted history before enforcing uniqueness.
WITH ranked AS (
    SELECT memory_id, row_number() OVER (
        PARTITION BY user_id, scope, coalesce(bot_id,''), lower(key)
        ORDER BY updated_at DESC, revision DESC, memory_id
    ) AS n FROM user_memories WHERE deleted_at IS NULL
)
UPDATE user_memories SET deleted_at=now() WHERE memory_id IN (SELECT memory_id FROM ranked WHERE n>1);
CREATE UNIQUE INDEX IF NOT EXISTS user_memories_live_key ON user_memories
    (user_id,scope,coalesce(bot_id,''),lower(key)) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS voice_calls (
    user_id TEXT NOT NULL, thread_id TEXT NOT NULL, bot_id TEXT NOT NULL, call_id TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL, ended_at TIMESTAMPTZ, timezone TEXT NOT NULL DEFAULT 'UTC',
    duration_sec BIGINT NOT NULL DEFAULT 0, title TEXT NOT NULL DEFAULT '', title_status TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '', status TEXT NOT NULL,
    member_turn_ids_json JSONB NOT NULL DEFAULT '[]', job_turn_ids_json JSONB NOT NULL DEFAULT '[]',
    feedback TEXT NOT NULL DEFAULT '', feedback_comment TEXT NOT NULL DEFAULT '', revision INTEGER NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id,thread_id,call_id),
    FOREIGN KEY (thread_id) REFERENCES threads(thread_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS voice_calls_thread ON voice_calls(user_id,thread_id,started_at DESC);
CREATE INDEX IF NOT EXISTS voice_calls_bot ON voice_calls(user_id,bot_id,started_at DESC);
CREATE TABLE IF NOT EXISTS voice_call_utterances (
    user_id TEXT NOT NULL, thread_id TEXT NOT NULL, call_id TEXT NOT NULL, seq INTEGER NOT NULL,
    utterance_id TEXT NOT NULL, role TEXT NOT NULL CHECK (role IN ('user','assistant')), text TEXT NOT NULL,
    offset_ms BIGINT NOT NULL, played_ms BIGINT NOT NULL, interrupted BOOLEAN NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY (user_id,thread_id,call_id,seq),
    FOREIGN KEY (user_id,thread_id,call_id) REFERENCES voice_calls ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS voice_call_receipts (
    user_id TEXT NOT NULL, thread_id TEXT NOT NULL, request_id TEXT NOT NULL, digest TEXT NOT NULL,
    call_id TEXT NOT NULL, revision INTEGER NOT NULL, response_json JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY (user_id,thread_id,request_id),
    FOREIGN KEY (user_id,thread_id,call_id) REFERENCES voice_calls(user_id,thread_id,call_id) ON DELETE CASCADE
);
DO $$
DECLARE tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY['voice_calls','voice_call_utterances','voice_call_receipts'] LOOP
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO app_user, brain_worker', tbl);
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS user_iso ON %I', tbl);
    EXECUTE format('CREATE POLICY user_iso ON %I FOR ALL TO app_user USING (user_id=current_setting(''app.current_user_id'',true))', tbl);
  END LOOP;
END $$;
