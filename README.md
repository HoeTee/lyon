# Lyonex

Pure Linux Go CLI AI coding agent (`Lyonex 0.1.0 · Go`), built with the Go standard library only (`CGO_ENABLED=0`, zero external dependencies).

## Highlights

- **Native Terminal UX**: Preserves native terminal scrollback (never uses DECSTBM scroll regions or alternate screen buffers), renders a colored pixel `K` banner, folds thinking streams cleanly, and supports `↑`/`↓` + `Enter` interactive menus and approval prompts.
- **OpenAI-Compatible Streaming**: Supports both Chat Completions (`/chat/completions`) and Responses API (`/responses`) over SSE, automatic endpoint suffix normalization, `/v1/models` 404 fallback, exponential backoff for transient `429`/`503` responses, and clear quota/restriction diagnostics.
- **ReAct Agent Engine (`MaxSteps = 64`)**:
  - **Files & Patches**: `read_file`, `write_file`, `edit_file`, `apply_patch` (Codex-style and unified diffs with atomic rollback), `list_dir`, `find_files`, `grep_search`
  - **Shell & Background Tasks**: `shell` (Linux process-group `SIGKILL` on timeout/cancel), `background_run`, `manage_task`
  - **Web**: `web_fetch` (HTTPS + SSRF protection) and `web_search` (multi-source automatic fallback; optional `TAVILY_API_KEY`, `BRAVE_API_KEY`, `SEARXNG_URL`)
  - **Planning, Memory & Skills**: `ask_question`, `update_tasks`, `read_tasks`, `load_skill`, `remember`, `recall_memory`
  - **Sub-Agents & Concurrency**: `delegate` (`task` alias) supporting read-only exploration and isolated `git worktree` execution, plus concurrent read-only tool batches within a step
  - **Extensions**: MCP stdio JSON-RPC 2.0 client (including multimodal image outputs) and `SKILL.md` discovery
- **3-Scope Permissions & 12 Languages**:
  - `Session > CLI > Global Deny > Project > Global > Default` permission precedence (`read`, `write`, `shell`, `web`, `mcp`), plus read-only `plan` mode.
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

# Start in read-only plan mode
lyonex --plan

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
| `/permissions` (`/perm`) | Edit `Project`, `Global`, or `Session` permissions |
| `/language` (`/lang`) | Switch UI and assistant language (12 languages) |
| `/mode` | Switch between `auto` and `plan` modes |
| `/cd <dir>` | Change workspace directory and reload project permissions/skills |
| `/new` | Start a new session |
| `/resume` | Resume a saved session |
| `/sessions` | List saved sessions |
| `/compact` | Compact session conversation context |
| `/diff` | Show workspace `git diff` summary |
| `/tasks` | Inspect or kill background tasks |
| `/skills` | List discovered project and global skills |
| `/clear` | Clear terminal screen and redraw banner |
| `/status` | Show active provider, model, permissions, session, MCP, and skills status |
| `/exit` (`/quit`, `/q`) | Exit Lyonex cleanly |

## Configuration & Storage

- Global config & keys (`0700`/`0600`): `$XDG_CONFIG_HOME/lyonex/` (`profiles.json`, `keys/<name>.key`, `permissions.json`, `language`, `mcp.json`, `skills/`)
- Session history: `$XDG_DATA_HOME/lyonex/sessions/`
- Project config: `<workspace>/.lyonex/` (`permissions.json`, `mcp.json`, `skills/`, `memory.json`)

## Verification

```bash
gofmt -l .
go vet ./...
CGO_ENABLED=0 go test ./...
go test -race ./...
```
