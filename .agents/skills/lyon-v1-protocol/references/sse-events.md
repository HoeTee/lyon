# Dual-Plane SSE Event Reference (`/v1`)

## Plane 1 — Account / Global Board (`GET /v1/events`, fallback `GET /v1/sessions/{sid}/events`)

- Event name: `user_feed` (account-level, aggregated by `user_id`) or `session_feed` (legacy session-scoped).
- SSE `id`: strictly monotonic decimal `feed_seq` (reconnect with `Last-Event-ID`).
- Purpose: drives left Bot Roster sidebar, Swarm counts, workspace online status, and Needs You badge without interrupting the active chat stream.

Common `kind` values:
- `bot.created`, `bot.updated`, `bot.removed`, `bot.progress`
- `workspace.status` (`{workspace_id, execution_kind, status}`)
- `workspace.package.sync` (`{package_id, workspace_id, status: "SYNCING"|"SYNCED"|"FAILED", error}`)
- `swarm.updated` (`workers[]` on spawn, `worker_id` + `status` on terminal, `cancelled[]` on cancel)
- `inbox.opened`, `inbox.resolved`, `inbox.cancelled`
- `schedule.updated`, `schedule.fired`

## Plane 2 — Selected Thread (`GET /v1/threads/{tid}/events`)

Three outer SSE event types:

1. `event: durable` (has `id: <seq>`):
   - Authoritative PG-committed events: `user.message`, `assistant.message`/`assistant_message`, `tool.started`, `tool.completed`/`tool_result`, `turn.started`, `turn.waiting`, `turn.paused`, `turn.succeeded`, `turn.failed`, `turn.cancelled`.
   - Terminal events embed the authoritative final 5-counter `usage` snapshot (`prompt_tokens`, `cached_tokens`, `completion_tokens`, `reasoning_tokens`, `total_tokens`).
2. `event: delta` (NO SSE `id`, JSON carries `delta_id`):
   - Ephemeral Redis Stream frames: `assistant.text.delta`, `assistant.thinking.delta`, `turn.usage`, `workspace.fs.changed`, `exec.output.delta`.
   - Reconnect passes `?delta_cursor=<last_delta_id>` separately from `Last-Event-ID`.
3. `event: resync` (NO SSE `id`):
   - Payload: `{"reason":"CURSOR_EXPIRED|DELTA_EXPIRED|PROJECTION_GAP","snapshot_url":"/v1/threads/{tid}/snapshot"}`.
   - Client MUST fetch the snapshot, reconcile rendered state, replace both `cursor` and `Last-Event-ID` with `applied_seq` (even downward), update `delta_cursor`, and reconnect.
