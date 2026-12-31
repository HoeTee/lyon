CREATE TABLE IF NOT EXISTS account_preferences (
    user_id TEXT PRIMARY KEY,
    timezone TEXT NOT NULL DEFAULT 'auto',
    accent TEXT NOT NULL DEFAULT 'bot_color',
    language TEXT NOT NULL DEFAULT 'auto',
    spell_check BOOLEAN NOT NULL DEFAULT TRUE,
    sidebar_json JSONB NOT NULL DEFAULT '{"sections":[],"pinned_bot_ids":[]}',
    sidebar_revision INTEGER NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS account_preference_receipts (
    user_id TEXT NOT NULL,
    request_id TEXT NOT NULL,
    digest TEXT NOT NULL,
    response_json JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (user_id, request_id)
);

DO $$
DECLARE tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY['account_preferences','account_preference_receipts'] LOOP
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO app_user, brain_worker', tbl);
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS user_iso ON %I', tbl);
    EXECUTE format('CREATE POLICY user_iso ON %I FOR ALL TO app_user USING (user_id=current_setting(''app.current_user_id'',true))', tbl);
  END LOOP;
END $$;
