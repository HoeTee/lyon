-- migrations/0008_plugin_output_schema.sql
-- PR-3: Add optional output_schema_json to mcp_tool_cache for host-side strong output schema validation.

ALTER TABLE mcp_tool_cache
  ADD COLUMN IF NOT EXISTS output_schema_json JSONB NOT NULL DEFAULT '{}'::jsonb;
