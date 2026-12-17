# Lyonex

Pure Linux Go CLI AI coding agent (`Lyonex 0.3.0 · Go`), built with the Go standard library only (`CGO_ENABLED=0`, zero external dependencies).

## Highlights

- **Linux Kernel Landlock LSM Sandbox**: Pure-Go `landlock_create_ruleset` / `landlock_add_rule` / `landlock_restrict_self` isolation with thread-safe self-exec (`__sandbox-exec`) for `shell` and `background_run` — no `bwrap` or CGO required. Supports `workspace-write` (default: `/` read-only, `/tmp` & workspace writable), `read-only` (only `/dev/null` writable), and `off`. Fail-closed: when the kernel cannot enforce a non-`off` mode the command is refused before anything is spawned (`sandbox: cannot start shell:`, exit `126`) rather than run unsandboxed — only `--sandbox off` / `sandbox=off` opts out.
- **Native Terminal UX**: Preserves native terminal scrollback (never uses DECSTBM scroll regions or alternate screen buffers), renders a colored pixel `K` banner, folds thinking streams cleanly, and supports `↑`/`↓` + `Enter` interactive menus and approval prompts.
- **OpenAI-Compatible Streaming**: Supports both Chat Completions (`/chat/completions`) and Responses API (`/responses`) over SSE, automatic endpoint suffix normalization, `/v1/models` 404 fallback, and clear quota/restriction diagnostics. Transient failures (`429`/`502`/`503`/`504` responses and transport errors) retry up to 6 times with capped exponential backoff (`0.5s`, `1s`, `2s`, `4s`, `8s`, `16s`, so 7 attempts in total). A `Retry-After` header with delta-seconds or an HTTP date is honored up to `30s` when it exceeds the computed delay. Quota errors never retry, and `Ctrl+C` cancels a pending retry immediately.
- **Live Runtime Model Switching**: `/models` (`/model`) switches the model while the session keeps running. The switch applies to the next model call, including the next step of a multi-step turn, auto-compaction, and `delegate` children created after it, and it is safe under `go test -race`. Session history, background tasks, and the session id stay intact; `profiles.json` and the session's `index.json` model are updated.
- **ReAct Agent Engine (`MaxSteps = 64`)**:
  - **Files & Patches**: `read_file` (text, or multimodal images — `.png`, `.jpg`, `.jpeg`, `.webp`, `.gif` up to 4 MiB, verified by magic bytes), `write_file`, `edit_file`, `apply_patch` (Codex-style and unified diffs with atomic rollback), `list_dir`, `find_files`, `grep_search`
  - **Shell & Background Tasks**: `shell` (Linux Landlock sandbox + process-group `SIGKILL` on timeout/cancel), `background_run` (at most 16 concurrent tasks — `background task limit reached` beyond that; free a slot with `manage_task`), `manage_task`
  - **Web**: `web_fetch` (HTTPS + SSRF protection) and `web_search` (multi-source automatic fallback; optional `TAVILY_API_KEY`, `BRAVE_API_KEY`, `SEARXNG_URL`)
  - **Planning, Memory & Skills**: `ask_question`, `update_tasks`, `read_tasks`, `load_skill`, `remember`, `recall_memory`
  - **Sub-Agents, Custom Agents & Concurrency**: `delegate` (`task` alias) supporting read-only exploration, isolated `git worktree` execution, and named `.lyonex/agents/*.md` agents, plus concurrent read-only tool batches within a step
  - **Extensions**: MCP stdio JSON-RPC 2.0 client plus Streamable HTTP transport (`url`, `bearer_env`, `headers`; JSON and SSE responses, HTTPS or loopback HTTP only, `Mcp-Session-Id` resumption, credentials never forwarded across redirects), multimodal image outputs, `pre_tool` / `post_tool` hooks (`hooks.json`), custom agents (`agents/*.md`), and `SKILL.md` discovery
- **3-Scope Permissions, Workspace Trust & 12 Languages**:
  - `Session > CLI > Global Deny > Project > Global > Default` capability precedence (`read`, `write`, `shell`, `web`, `mcp`) and strictness-preserving `Sandbox` policy (`Session > CLI > Stricter(Global, Project)`), plus read-only `plan` mode.
  - `/trust`: only workspaces listed in `trusted.json` may let project settings relax permissions; everywhere else project settings can only tighten them. An explicit global `deny` is a floor that no project setting lowers, and a project sandbox setting can only be stricter than the global one.
  - Built-in UI and model language switching across 12 languages (`zh-CN`, `zh-TW`, `en`, `ja`, `ko`, `es`, `fr`, `de`, `pt`, `ru`, `ar`, `hi`).
- **Automatic Context Compaction**: `EstimateTokens` estimates the prompt before every step (Han, Hiragana, Katakana, and Hangul runes count as one token, every other rune as a quarter, plus 1000 per image). When the estimate exceeds the token budget (default `50,000`), the older messages are summarized by the model first. If the summarizer fails or returns nothing, the oldest bulky tool outputs are pruned (`[pruned earlier tool output …]`) until the history fits, and a deterministic summary is used only when pruning cannot get there. Single tool outputs are trimmed head/tail to `24,000` characters.
- **Crash-Safe Tool WAL**: Every tool call is journaled to `<session>.wal.jsonl` before it runs and cleared once the turn finishes. After a crash, `--resume` / `--continue` / `/resume` replay the interrupted calls into the transcript as `Recovered from interrupted session: …` tool results and report `Recovered N interrupted tool WAL record(s)`, so the model never sees a dangling tool call.

## Build

Requires Go 1.24+ on Linux:

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/lyonex ./cmd/lyonex
install -m 0755 bin/lyonex ~/.local/bin/lyonex
```

## Usage

```bash
# Interactive mode
lyonex

# Headless single-shot mode
lyonex -p "Inspect go.mod and summarize dependencies" --auto

# Start in read-only plan mode or custom Landlock sandbox
lyonex --plan
lyonex --sandbox read-only

# Show version or help
lyonex --version
lyonex --help
```

### Environment Variables (Optional)

- `LYONEX_BASE_URL`, `LYONEX_MODEL`, `LYONEX_API` (`chat` or `responses`), `LYONEX_API_KEY`
- Standard provider fallbacks: `OPENAI_API_KEY`, `DEEPSEEK_API_KEY`, `OPENROUTER_API_KEY`
- Optional search backends: `TAVILY_API_KEY`, `BRAVE_API_KEY`, `SEARXNG_URL`

## Interactive Slash Commands

| Command | Description |
| --- | --- |
| `/help` (`/?`) | Show available commands |
| `/connect` | Configure provider connection (`OpenAI`, `DeepSeek`, `OpenRouter`, `Ollama`, `Custom`) |
| `/models` (`/model`) | Discover and switch the active model at runtime. The switch applies to the next model call, keeps session history, background tasks, and the session id, and updates `profiles.json` and the session's `index.json` model. `Ctrl+C` aborts a slow or retrying discovery and keeps the current model. |
| `/permissions` (`/perm`) | Edit `Project`, `Global`, or `Session` permissions and Landlock `sandbox` mode |
| `/trust [allow\|revoke]` | Show workspace trust status, grant trust, or revoke it |
| `/language` (`/lang`) | Switch UI and assistant language (12 languages) |
| `/mode` | Switch between `auto` and `plan` modes |
| `/cd <dir>` | Change workspace directory and reload permissions/hooks/agents/skills (an invalid `hooks.json` falls back to global hooks) |
| `/mcps` (`/mcp`) | Inspect MCP servers (state, transport, URL with any embedded `user:password` removed), view MCP tools, or reload servers |
| `/hooks` | View or reload `pre_tool` / `post_tool` hooks (`hooks.json`) |
| `/agents` | List or inspect custom agents (`agents/*.md`) |
| `/plugins` | Overview and reload all Lyonex native extensions |
| `/swarm [goal]` | Launch structured multi-agent coordinator turn |
| `/memory [query]` | List or search persistent project memories (`.lyonex/memory.json`) |
| `/remember [key content]` | Save or update a project memory entry |
| `/forget [key]` | Delete a project memory entry |
| `/undo` / `/redo` | Undo or redo the previous turn's messages and tracked file changes |
| `/fork [title]` | Fork the current session into a new session |
| `/pin [item]` / `/unpin [item]` | Pin or unpin models or custom items (`pinned.json`) |
| `/export [path]` | Export the current session transcript to Markdown |
| `/worktrees [prune]` | List or prune `git worktree` checkouts |
| `/update [apply]` | Check GitHub Releases and verify SHA-256 to self-update (manual only; nothing is checked at startup) |
| `/new` | Start a new session |
| `/resume` | Resume a saved session (replaying interrupted tool calls from its WAL) |
| `/sessions` | List saved sessions |
| `/compact` | Compact session conversation context (also triggered automatically near the token budget) |
| `/diff` | Show workspace `git diff` summary |
| `/tasks` | Inspect or kill background tasks |
| `/skills` | List discovered project and global skills |
| `/clear` | Clear terminal screen and redraw banner |
| `/status` | Show active provider, model, sandbox, permissions, workspace trust, extensions, and session status |
| `/exit` (`/quit`, `/q`) | Exit Lyonex cleanly |

## Configuration & Storage

- Global config & keys (`0700`/`0600`): `$XDG_CONFIG_HOME/lyonex/` (`profiles.json`, `keys/<name>.key`, `permissions.json`, `trusted.json`, `language`, `mcp.json`, `hooks.json`, `pinned.json`, `agents/`, `skills/`)
- Session history: `$XDG_DATA_HOME/lyonex/sessions/` (`index.json`, `<id>.jsonl` transcripts, `<id>.wal.jsonl` tool journals)
- Project config: `<workspace>/.lyonex/` (`permissions.json`, `mcp.json`, `hooks.json`, `agents/`, `skills/`, `memory.json`)

## Verification

```bash
gofmt -l .
go vet ./...
CGO_ENABLED=0 go test ./...
go test -race ./...
```
