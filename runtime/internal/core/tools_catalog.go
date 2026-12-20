package core

import (
	"encoding/json"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// FixedBuiltinToolNames returns the exact 16 immutable prefix built-in tools
// in canonical order so L3 prompt KV cache hits remain stable across turns (spec/06 §1).
var FixedBuiltinToolNames = []string{
	"fs_read",
	"fs_tree",
	"fs_search",
	"fs_write",
	"apply_patch",
	"exec",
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
}

// FixedBuiltinToolDefs returns the 16 immutable built-in tool schemas placed in the prompt prefix.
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
			Description: "Execute a command in the workspace sandbox (supports keptPty for long-running processes).",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"},"argv":{"type":"array","items":{"type":"string"}},"cwd":{"type":"string"},"keep_pty":{"type":"boolean"},"timeout_sec":{"type":"integer"},"workspace":{"type":"string","enum":["AUTO","LOCAL","CLOUD"]}}}`),
		},
		{
			Name:        "web_search",
			Description: "Search the web via the Control Plane AI Gateway (no API keys inside workspace).",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"max_results":{"type":"integer"}},"required":["query"]}`),
		},
		{
			Name:        "web_fetch",
			Description: "Fetch and clean an HTTP/HTTPS web page via the SSRF-protected Control Plane gateway.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"},"max_bytes":{"type":"integer"}},"required":["url"]}`),
		},
		{
			Name:        "tools_search",
			Description: "Search dynamic workspace .mcp.json and remote MCP tools cached for this session.",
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
			Description: "Manage and collaborate with persistent peer Bots visible in the user's sidebar: 'spawn' creates one or more named peer Bots and optionally dispatches tasks to them in parallel immediately; 'send' sends a message to an existing Bot; 'progress' cold-reads progress_json; 'list' lists all Bots; 'create' proposes a single Bot for explicit confirmation (deleting bots is forbidden).",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["spawn","send","progress","list","create"]},"target_slug":{"type":"string"},"message":{"type":"string"},"task":{"type":"string"},"instructions":{"type":"string"},"role_prompt":{"type":"string"},"model":{"type":"string"},"reasoning_effort":{"type":"string"},"bots":{"type":"array","items":{"type":"object","properties":{"slug":{"type":"string"},"instructions":{"type":"string"},"role_prompt":{"type":"string"},"task":{"type":"string"},"message":{"type":"string"},"model":{"type":"string"},"reasoning_effort":{"type":"string"}},"required":["slug"]}}},"required":["action"]}`),
		},
	}
}

// IsIdempotentTool reports whether a built-in tool has no irreversible external write side effects.
func IsIdempotentTool(name string) bool {
	switch name {
	case "fs_read", "fs_tree", "fs_search", "web_search", "web_fetch",
		"tools_search", "tools_describe", "ask_question", "swarm_wait":
		return true
	default:
		return false
	}
}
