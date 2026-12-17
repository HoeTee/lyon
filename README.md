# Lyonex

Pure Linux Go CLI AI coding agent (`Lyonex 0.2.0 · Go`), built with the Go standard library only (`CGO_ENABLED=0`, zero external dependencies).

## Highlights

- **Linux Kernel Landlock LSM Sandbox**: Pure-Go `landlock_create_ruleset` / `landlock_add_rule` / `landlock_restrict_self` isolation with thread-safe self-exec (`__sandbox-exec`) for `shell` and `background_run` — no `bwrap` or CGO required. Supports `workspace-write` (default: `/` read-only, `/tmp` & workspace writable), `read-only` (only `/dev/null` writable), and `off`.
- **Native Terminal UX**: Preserves native terminal scrollback (never uses DECSTBM scroll regions or alternate screen buffers), renders a colored pixel `K` banner, folds thinking streams cleanly, and supports `↑`/`↓` + `Enter` interactive menus and approval prompts.
- **OpenAI-Compatible Streaming**: Supports both Chat Completions (`/chat/completions`) and Responses API (`/responses`) over SSE, automatic endpoint suffix normalization, `/v1/models` 404 fallback, exponential backoff for transient `429`/`503` responses, and clear quota/restriction diagnostics.
- **ReAct Agent Engine (`MaxSteps = 64`)**:
  - **Files & Patches**: `read_file`, `write_file`, `edit_file`, `apply_patch` (Codex-style and unified diffs with atomic rollback), `list_dir`, `find_files`, `grep_search`
  - **Shell & Background Tasks**: `shell` (Linux Landlock sandbox + process-group `SIGKILL` on timeout/cancel), `background_run`, `manage_task`
  - **Web**: `web_fetch` (HTTPS + SSRF protection) and `web_search` (multi-source automatic fallback; optional `TAVILY_API_KEY`, `BRAVE_API_KEY`, `SEARXNG_URL`)
  - **Planning, Memory & Skills**: `ask_question`, `update_tasks`, `read_tasks`, `load_skill`, `remember`, `recall_memory`
  - **Sub-Agents, Custom Agents & Concurrency**: `delegate` (`task` alias) supporting read-only exploration, isolated `git worktree` execution, and named `.lyonex/agents/*.md` agents, plus concurrent read-only tool batches within a step
  - **Extensions**: MCP stdio JSON-RPC 2.0 client (including multimodal image outputs), `pre_tool` / `post_tool` hooks (`hooks.json`), custom agents (`agents/*.md`), and `SKILL.md` discovery
- **3-Scope Permissions & 12 Languages**:
  - `Session > CLI > Global Deny > Project > Global > Default` capability precedence (`read`, `write`, `shell`, `web`, `mcp`) and strictness-preserving `Sandbox` policy (`Session > CLI > Stricter(Global, Project)`), plus read-only `plan` mode.
  - Built-in UI and model language switching across 12 languages (`zh-CN`, `zh-TW`, `en`, `ja`, `ko`, `es`, `fr`, `de`, `pt`, `ru`, `ar`, `hi`).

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
| `/models` (`/model`) | Discover and switch active model |
| `/permissions` (`/perm`) | Edit `Project`, `Global`, or `Session` permissions and Landlock `sandbox` mode |
| `/language` (`/lang`) | Switch UI and assistant language (12 languages) |
| `/mode` | Switch between `auto` and `plan` modes |
| `/cd <dir>` | Change workspace directory and reload permissions/hooks/agents/skills |
| `/mcps` (`/mcp`) | Inspect MCP servers, view MCP tools, or reload servers |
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
| `/update [apply]` | Check GitHub Releases and verify SHA-256 to self-update |
| `/new` | Start a new session |
| `/resume` | Resume a saved session |
| `/sessions` | List saved sessions |
| `/compact` | Compact session conversation context |
| `/diff` | Show workspace `git diff` summary |
| `/tasks` | Inspect or kill background tasks |
| `/skills` | List discovered project and global skills |
| `/clear` | Clear terminal screen and redraw banner |
| `/status` | Show active provider, model, sandbox, permissions, extensions, and session status |
| `/exit` (`/quit`, `/q`) | Exit Lyonex cleanly |

## Configuration & Storage

- Global config & keys (`0700`/`0600`): `$XDG_CONFIG_HOME/lyonex/` (`profiles.json`, `keys/<name>.key`, `permissions.json`, `language`, `mcp.json`, `hooks.json`, `pinned.json`, `agents/`, `skills/`)
- Session history: `$XDG_DATA_HOME/lyonex/sessions/`
- Project config: `<workspace>/.lyonex/` (`permissions.json`, `mcp.json`, `hooks.json`, `agents/`, `skills/`, `memory.json`)

## Verification

```bash
gofmt -l .
go vet ./...
CGO_ENABLED=0 go test ./...
go test -race ./...
```
