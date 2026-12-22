-- migrations/0008_turn_options.sql
ALTER TABLE turns ADD COLUMN IF NOT EXISTS options_json JSONB NOT NULL DEFAULT '{}'::jsonb;
