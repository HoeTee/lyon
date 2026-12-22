---
name: lyon-v1-protocol
description: >
  Enforce the Lyon / Lyon Bruv /v1 wire protocol and Runtime/Harness decoupling contract in this
  Multi-Module Monorepo (sdk/ + runtime/ + harness/ + contracts/v1/). Activate whenever adding or
  changing /v1 REST routes, Dual-Plane SSE events, contracts/v1/openapi.yaml,
  runtime/internal/gateway/, runtime/api/proto/handsv1/, harness/internal/cli|store|tui/,
  or integrating any new Harness (CLI, Web, App, IM) with lyon-core.
---

# Lyon `/v1` Protocol & Decoupling Guardrails

`runtime/` (`github.com/king-ly01/lyon-core`) and `harness/` (`github.com/king-ly01/lyon-harness`) are
independent Go modules connected **exclusively** by the versioned `/v1` REST + Dual-Plane SSE
contract in `contracts/v1/openapi.yaml`. Any future Web, Desktop, Mobile, or IM Harness speaks this exact
same protocol.

## 5 Non-Negotiable Rules

1. **Contract-First**: Update `contracts/v1/openapi.yaml` BEFORE changing routes or DTOs in
   `runtime/internal/gateway/` or `harness/internal/cli/`. Never ship undocumented fields.
2. **Additive & Negotiated Evolution**:
   - Within `/v1`, ONLY add optional response fields or new SSE event kinds. Never change field
     types, meanings, or remove existing routes (breaking changes require parallel `/v2`).
   - Clients MUST negotiate new optional request fields via `GET /v1/capabilities` before sending
     them (older cores use strict JSON decoding and reject unknown request keys).
   - Clients MUST ignore unknown SSE event kinds and extra JSON response properties without failing.
3. **Zero Internal Package Coupling & Zero Client Secrets**:
   - `harness/` MUST NEVER import `runtime/internal/*`, DB/Redis/gRPC/K8s/goja packages, or any
     local agent engine.
   - Harnesses store ONLY `runtime_url`, user/admin Bearer tokens, and UI preferences — **zero LLM
     or WebSearch API keys**, and never maintain a second local memory/permission/workflow authority.
4. **Idempotent Writes & `HUMAN_ORIGIN` Authority**:
   - Every write endpoint requires a client-generated UUIDv7 `request_id` (replaying the same
     payload returns the original receipt; changed payload returns `409`).
   - `DELETE /v1/bots/{bid}`, `PUT /v1/me/primary-bot`, `POST /v1/inbox/{id}/resolve`,
     `MCP_TRUST`, `POST /v1/bots/{bid}/schedules`, and `/admin/.../reconcile` MUST enforce
     `HUMAN_ORIGIN` on the server.
   - `DELETE /v1/bots/{bid}` MUST reject deleting an active Primary Bot (`409`) until primary
     status is transferred. Generic `/v1/inbox/{id}/resolve` MUST reject `UNKNOWN_RECONCILE`.
   - `--yolo` / `--auto-approve` may ONLY resolve `APPROVAL` items; NEVER auto-resolve
     `BOT_CREATE_PROPOSAL`, `ROUTINE_CREATE_PROPOSAL`, `MCP_TRUST`, `QUESTION`, or `UNKNOWN_RECONCILE`.
5. **Dual-Plane SSE & Cursor Recovery**:
   - Plane 1 (`GET /v1/events` account `user_feed` or `GET /v1/sessions/{sid}/events`) and Plane 2
     (`GET /v1/threads/{tid}/events`) maintain independent int64 cursors (`Last-Event-ID`).
   - `event: delta` carries `delta_id` and resumes via `?delta_cursor=`.
   - On `event: resync`, clients MUST fetch `/v1/threads/{tid}/snapshot` and **replace** their local
     durable cursor and `Last-Event-ID` with `applied_seq` (even downward!).

## Change Workflow

1. Edit `contracts/v1/openapi.yaml` (and `references/sse-events.md` if SSE payloads change).
2. Implement server handlers/tests in `runtime/` and client/reducer/tests in `harness/`.
3. Run the executable contract gate before reporting done:
   ```bash
   bash .agents/skills/lyon-v1-protocol/scripts/check_contract.sh
   ```

## References

- SSE event frames & cursor rules: [references/sse-events.md](./references/sse-events.md)
- Backward-compatibility matrix & `/v2` triggers: [references/compatibility.md](./references/compatibility.md)
