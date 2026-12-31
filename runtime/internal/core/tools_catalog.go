package core

import (
	"encoding/json"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// FixedBuiltinToolNames returns the immutable prefix built-in tools
// in canonical order so L3 prompt KV cache hits remain stable across turns.
var FixedBuiltinToolNames = []string{
	"fs_read",
	"fs_tree",
	"fs_search",
	"fs_write",
	"apply_patch",
	"exec",
	"exec_pty",
	"artifact_read",
	"web_search",
	"web_fetch",
	"tools_search",
	"tools_describe",
	"codemode_exec",
	"ask_question",
	"swarm_spawn",
	"swarm_wait",
	"swarm_cancel",
	"bot_dispatch",
	"bot_read_history",
	"memory_save",
	"memory_recall",
	"skill_load",
	"skill_propose",
	"plugin_invoke",
	"desktop_screenshot", "desktop_action",
}

// FixedBuiltinToolDefs returns the immutable built-in tool schemas placed in the prompt prefix.
func FixedBuiltinToolDefs() []seams.ModelToolDef {
	return []seams.ModelToolDef{
		{
			Name:        "fs_read",
			Description: "Read a file inside the workspace root with optional line offset and limit. Returns content and ETag.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"integer"},"limit":{"type":"integer"},"workspace":{"type":"string","enum":["AUTO","LOCAL","CLOUD"]}},"required":["path"]}`),
		},
		{
			Name:        "fs_tree",
			Description: "List directory tree inside the workspace root honoring .gitignore.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"glob":{"type":"string"},"limit":{"type":"integer"},"workspace":{"type":"string","enum":["AUTO","LOCAL","CLOUD"]}}}`),
		},
		{
			Name:        "fs_search",
			Description: "Search workspace files by glob filter and keyword/regex pattern.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string"},"glob":{"type":"string"},"path":{"type":"string"},"limit":{"type":"integer"},"workspace":{"type":"string","enum":["AUTO","LOCAL","CLOUD"]}},"required":["pattern"]}`),
		},
		{
			Name:        "fs_write",
			Description: "Write a file atomically inside the workspace root with optional expected_etag optimistic lock.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"},"expected_etag":{"type":"string"},"workspace":{"type":"string","enum":["AUTO","LOCAL","CLOUD"]}},"required":["path","content"]}`),
		},
		{
			Name:        "apply_patch",
			Description: "Apply a multi-file structured patch (Codex *** Begin Patch or unified diff) atomically with rollback.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"patch":{"type":"string"},"workspace":{"type":"string","enum":["AUTO","LOCAL","CLOUD"]}},"required":["patch"]}`),
		},
		{
			Name:        "exec",
			Description: "Execute a command in the workspace sandbox (supports keep_pty for long-running processes; inspect output via exec_pty).",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"},"argv":{"type":"array","items":{"type":"string"}},"cwd":{"type":"string"},"keep_pty":{"type":"boolean"},"timeout_sec":{"type":"integer"},"workspace":{"type":"string","enum":["AUTO","LOCAL","CLOUD"]}}}`),
		},
		{
			Name:        "exec_pty",
			Description: "Interact with a background PTY started by exec(keep_pty=true): poll incremental output, write stdin, resize, or kill.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"op":{"type":"string","enum":["poll","write","resize","kill"]},"handle":{"type":"string"},"input":{"type":"string"},"output_offset":{"type":"integer"},"cols":{"type":"integer"},"rows":{"type":"integer"},"workspace":{"type":"string","enum":["AUTO","LOCAL","CLOUD"]}},"required":["op","handle"]}`),
		},
		{
			Name:        "artifact_read",
			Description: "Read spilled tool outputs, peer Bot REPORT artifacts, or uploaded text artifacts by artifact_id with line range or keyword search.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"artifact_id":{"type":"string"},"offset_bytes":{"type":"integer","minimum":0},"max_bytes":{"type":"integer","maximum":32768},"offset_line":{"type":"integer"},"limit_lines":{"type":"integer"},"query":{"type":"string"}},"required":["artifact_id"]}`),
		},
		{
			Name:        "web_search",
			Description: "Start public_read here for public posts, news and research. Search multiple providers with time_range and topic filters, then verify with web_fetch before considering desktop access.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"max_results":{"type":"integer"},"time_range":{"type":"string","enum":["day","week","month","year"]},"topic":{"type":"string","enum":["general","news"]}},"required":["query"]}`),
		},
		{
			Name:        "web_fetch",
			Description: "Fetch and extract clean Readability Markdown plus page metadata (title, published_at, author, links, tables) via SSRF-protected gateway.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"},"max_bytes":{"type":"integer"}},"required":["url"]}`),
		},
		{
			Name:        "tools_search",
			Description: "Search dynamic workspace .mcp.json and remote MCP tools cached for this Bot/session.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer"}},"required":["query"]}`),
		},
		{
			Name:        "tools_describe",
			Description: "Retrieve the full JSON schema for one or more dynamic MCP tools discovered via tools_search.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"names":{"type":"array","items":{"type":"string"}}},"required":["names"]}`),
		},
		{
			Name:        "codemode_exec",
			Description: "Execute a deterministic pure-JS orchestration script inside an isolated goja worker with PG journal replay.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"script":{"type":"string"}},"required":["script"]}`),
		},
		{
			Name:        "ask_question",
			Description: "Ask the human user a clarifying question via the Needs You inbox (Primary Bot only).",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"question":{"type":"string"},"options":{"type":"array","items":{"type":"string"}}},"required":["question"]}`),
		},
		{
			Name:        "swarm_spawn",
			Description: "Spawn ephemeral background swarm workers on isolated git worktrees (or read-only mounts for non-git repos).",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"tasks":{"type":"array","items":{"type":"object","properties":{"role":{"type":"string"},"prompt":{"type":"string"},"read_only":{"type":"boolean"}},"required":["role","prompt"]}}},"required":["tasks"]}`),
		},
		{
			Name:        "swarm_wait",
			Description: "Park the current turn until workers in a swarm job reach terminal states (zero Brain memory while waiting).",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"job_id":{"type":"string"},"wait_all":{"type":"boolean"}},"required":["job_id"]}`),
		},
		{
			Name:        "swarm_cancel",
			Description: "Cancel a running swarm job or specific worker and kill its workspace process group.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"job_id":{"type":"string"},"worker_id":{"type":"string"},"reason":{"type":"string"}}}`),
		},
		{
			Name:        "bot_dispatch",
			Description: "Manage and collaborate with persistent peer Bots visible in the user's sidebar: 'spawn' creates one or more named peer Bots and optionally dispatches tasks in parallel immediately; 'send' sends a message to an existing Bot; 'progress' cold-reads progress_json; 'list' lists all Bots; 'create' proposes a single Bot for explicit confirmation (deleting bots is forbidden).",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["spawn","send","progress","list","create"]},"target_slug":{"type":"string"},"message":{"type":"string"},"task":{"type":"string"},"instructions":{"type":"string"},"role_prompt":{"type":"string"},"model":{"type":"string"},"reasoning_effort":{"type":"string"},"timeout_sec":{"type":"integer"},"bots":{"type":"array","items":{"type":"object","properties":{"slug":{"type":"string"},"instructions":{"type":"string"},"role_prompt":{"type":"string"},"task":{"type":"string"},"message":{"type":"string"},"model":{"type":"string"},"reasoning_effort":{"type":"string"}},"required":["slug"]}}},"required":["action"]}`),
		},
		{
			Name:        "bot_read_history",
			Description: "Search committed history including compacted messages and archived voice calls. Default current thread; target_slug=* searches your Bots.",
			Parameters:  json.RawMessage(historySchema),
		},
		{
			Name:        "memory_save",
			Description: "Persist a FACT or formatting/style RULE. Rules default to this BOT; facts default to USER.",
			Parameters:  json.RawMessage(memorySaveSchema),
		},
		{
			Name:        "memory_recall",
			Description: "Search durable USER or BOT memories by keyword.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"scope":{"type":"string","enum":["USER","BOT"]},"limit":{"type":"integer"}}}`),
		},
		{
			Name:        "skill_load",
			Description: "Load the full Markdown instructions of an active Skill available to this Bot by slug, name, or skill_id.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"slug_or_name":{"type":"string"},"skill_id":{"type":"string"}},"required":["slug_or_name"]}`),
		},
		{
			Name:        "skill_propose",
			Description: "Propose a reusable Skill draft (saved as DRAFT) for human review and approval in the Needs You inbox.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"description":{"type":"string"},"body_md":{"type":"string"},"scope":{"type":"string","enum":["BOT","GLOBAL"]}},"required":["name","body_md"]}`),
		},
		{
			Name:        "plugin_invoke",
			Description: "Invoke a registered MCP or out-of-process plugin capability through the unified schema-validated plugin bus.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"target":{"type":"string"},"arguments":{"type":"object"},"workspace":{"type":"string","enum":["AUTO","LOCAL","CLOUD"]}},"required":["target"]}`),
		},
		{Name: "desktop_screenshot", Description: "Observe this bot's CLOUD desktop (1280x800). A screenshot is attached to the next model request.", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)},
		{Name: "desktop_action", Description: "Operate this bot's CLOUD desktop. Exhaust web_search/web_fetch for public information first. Only request_takeover for necessary account access after open_url and observing a real blocker with desktop_screenshot. Explain why, shared persistent login and next steps in the user's language. Never request takeover for rate limits or temporary bans; stop and give the URL. Positive scroll delta moves down.", Parameters: json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"enum":["open_url","click","double_click","type","key","scroll","wait","request_takeover"]},"url":{"type":"string"},"x":{"type":"integer"},"y":{"type":"integer"},"text":{"type":"string"},"key":{"type":"string"},"delta":{"type":"integer"},"duration_ms":{"type":"integer"},"reason":{"type":"string"}}}`)},
	}
}

// IsIdempotentTool reports whether a built-in tool has no irreversible external write side effects.
func IsIdempotentTool(name string) bool {
	switch name {
	case "desktop_screenshot", "fs_read", "fs_tree", "fs_search", "artifact_read", "web_search", "web_fetch",
		"tools_search", "tools_describe", "ask_question", "swarm_wait",
		"bot_read_history", "memory_recall", "skill_load":
		return true
	default:
		return false
	}
}

const historySchema = `{"type":"object","properties":{"source":{"type":"string","enum":["conversation","voice","all"],"default":"conversation"},"query":{"type":"string"},"before_seq":{"type":"integer","description":"Exclusive conversation event cursor; use with limit=1 to recover an earlier tool result."},"target_slug":{"type":"string"},"bot_id":{"type":"string"},"thread_id":{"type":"string"},"limit":{"type":"integer","default":20}}}`
const memorySaveSchema = `{"type":"object","properties":{"key":{"type":"string"},"content":{"type":"string"},"scope":{"type":"string","enum":["USER","BOT"]},"kind":{"type":"string","enum":["FACT","RULE"]}},"required":["key","content"]}`
