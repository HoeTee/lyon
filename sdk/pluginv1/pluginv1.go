// Package pluginv1 defines pure-stdlib contracts for Lyon plugins, market presets,
// SKILL.md frontmatter, MCP server specifications, workspace package sync status,
// and reserved out-of-process Hook contracts.
package pluginv1

import (
	"encoding/json"
	"time"
)

// PackageKind enumerates supported plugin/capability package categories.
const (
	PackageKindSkillPack = "SKILL_PACK"
	PackageKindToolPack  = "TOOL_PACK"
)

// SyncStatus values for workspace package synchronization.
const (
	SyncStatusPending = "PENDING"
	SyncStatusSynced  = "SYNCED"
	SyncStatusFailed  = "FAILED"
)

// CLICommandSpec declares a human-facing `/` slash command contributed by a plugin.
// Slash commands are strictly separated from LLM model tools and declare their
// Brain/Hands/Harness routing plane explicitly.
type CLICommandSpec struct {
	Name        string   `json:"name" yaml:"name"`
	Aliases     []string `json:"aliases,omitempty" yaml:"aliases,omitempty"`
	Description string   `json:"description,omitempty" yaml:"description,omitempty"`
	Route       string   `json:"route,omitempty" yaml:"route,omitempty"`         // LOCAL_BRIDGE | BRAIN | HANDS
	ArgsMode    string   `json:"args_mode,omitempty" yaml:"args_mode,omitempty"` // none | optional | required
}

// PluginManifest describes a standard plugin.json / plugin.yaml package manifest.
type PluginManifest struct {
	ID              string           `json:"id" yaml:"id"`
	Name            string           `json:"name" yaml:"name"`
	DisplayName     string           `json:"display_name,omitempty" yaml:"display_name,omitempty"`
	Version         string           `json:"version,omitempty" yaml:"version,omitempty"`
	Kind            string           `json:"kind,omitempty" yaml:"kind,omitempty"` // SKILL_PACK | TOOL_PACK
	Description     string           `json:"description,omitempty" yaml:"description,omitempty"`
	Author          string           `json:"author,omitempty" yaml:"author,omitempty"`
	Homepage        string           `json:"homepage,omitempty" yaml:"homepage,omitempty"`
	License         string           `json:"license,omitempty" yaml:"license,omitempty"`
	SourceRef       string           `json:"source_ref,omitempty" yaml:"source_ref,omitempty"`
	Entrypoint      string           `json:"entrypoint,omitempty" yaml:"entrypoint,omitempty"`
	Provides        []string         `json:"provides,omitempty" yaml:"provides,omitempty"`
	Requires        []string         `json:"requires,omitempty" yaml:"requires,omitempty"`
	Placement       string           `json:"placement,omitempty" yaml:"placement,omitempty"` // shared | tenant
	EgressAllowlist []string         `json:"egress_allowlist,omitempty" yaml:"egress_allowlist,omitempty"`
	SecretRefs      []string         `json:"secret_refs,omitempty" yaml:"secret_refs,omitempty"`
	CLICommands     []CLICommandSpec `json:"cli_commands,omitempty" yaml:"cli_commands,omitempty"`
	Tags            []string         `json:"tags,omitempty" yaml:"tags,omitempty"`
	Skills          []string         `json:"skills,omitempty" yaml:"skills,omitempty"`
	MCPServers      []MCPServerSpec  `json:"mcp_servers,omitempty" yaml:"mcp_servers,omitempty"`
	Hooks           []HookSpec       `json:"hooks,omitempty" yaml:"hooks,omitempty"`
	ChecksumSHA     string           `json:"checksum_sha,omitempty" yaml:"checksum_sha,omitempty"`
}

// MarketIndex represents the top-level plugins/index.yaml preset catalog.
type MarketIndex struct {
	Version   string         `json:"version" yaml:"version"`
	UpdatedAt string         `json:"updated_at,omitempty" yaml:"updated_at,omitempty"`
	Presets   []MarketPreset `json:"presets" yaml:"presets"`
}

// MarketPreset represents a single out-of-the-box capability card in MarketIndex.
type MarketPreset struct {
	ID          string   `json:"id" yaml:"id"`
	Name        string   `json:"name" yaml:"name"`
	DisplayName string   `json:"display_name,omitempty" yaml:"display_name,omitempty"`
	Kind        string   `json:"kind,omitempty" yaml:"kind,omitempty"` // SKILL_PACK | TOOL_PACK
	Description string   `json:"description,omitempty" yaml:"description,omitempty"`
	SourceRef   string   `json:"source_ref,omitempty" yaml:"source_ref,omitempty"`
	Version     string   `json:"version,omitempty" yaml:"version,omitempty"`
	PluginFile  string   `json:"plugin_file,omitempty" yaml:"plugin_file,omitempty"`
	Tags        []string `json:"tags,omitempty" yaml:"tags,omitempty"`
	Featured    bool     `json:"featured,omitempty" yaml:"featured,omitempty"`
	Builtin     bool     `json:"builtin,omitempty" yaml:"builtin,omitempty"`
}

// SkillFrontmatter captures standard metadata parsed from SKILL.md / skills/*/SKILL.md.
type SkillFrontmatter struct {
	Name         string            `json:"name" yaml:"name"`
	Description  string            `json:"description,omitempty" yaml:"description,omitempty"`
	Version      string            `json:"version,omitempty" yaml:"version,omitempty"`
	Trigger      string            `json:"trigger,omitempty" yaml:"trigger,omitempty"`
	Tags         []string          `json:"tags,omitempty" yaml:"tags,omitempty"`
	AllowedTools []string          `json:"allowed_tools,omitempty" yaml:"allowed_tools,omitempty"`
	ReadOnly     bool              `json:"read_only,omitempty" yaml:"read_only,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty" yaml:"metadata,omitempty"`
}

// MCPServerSpec declares a managed local or remote MCP server endpoint.
type MCPServerSpec struct {
	Name      string            `json:"name" yaml:"name"`
	Transport string            `json:"transport,omitempty" yaml:"transport,omitempty"` // stdio | http | sse
	Command   string            `json:"command,omitempty" yaml:"command,omitempty"`
	Args      []string          `json:"args,omitempty" yaml:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	URL       string            `json:"url,omitempty" yaml:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`
	WorkDir   string            `json:"work_dir,omitempty" yaml:"work_dir,omitempty"`
	PackageID string            `json:"package_id,omitempty" yaml:"package_id,omitempty"`
	ReadOnly  bool              `json:"read_only,omitempty" yaml:"read_only,omitempty"`
	Enabled   bool              `json:"enabled,omitempty" yaml:"enabled,omitempty"`
}

// PackageSyncStatus tracks whether a user's capability package has been synchronized
// into a specific workspace's isolated state directory.
type PackageSyncStatus struct {
	WorkspaceID string    `json:"workspace_id"`
	UserID      string    `json:"user_id"`
	PackageID   string    `json:"package_id"`
	ChecksumSHA string    `json:"checksum_sha,omitempty"`
	Status      string    `json:"status"` // PENDING | SYNCED | FAILED
	LastError   string    `json:"last_error,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// HookSpec declares an out-of-process Webhook/gRPC hook subscription (reserved contract).
type HookSpec struct {
	ID        string `json:"id" yaml:"id"`
	Event     string `json:"event" yaml:"event"`
	Endpoint  string `json:"endpoint" yaml:"endpoint"`
	Transport string `json:"transport,omitempty" yaml:"transport,omitempty"` // webhook | grpc
	TimeoutMS int    `json:"timeout_ms,omitempty" yaml:"timeout_ms,omitempty"`
	FailOpen  bool   `json:"fail_open,omitempty" yaml:"fail_open,omitempty"`
}

// HookRequest is the reserved out-of-process Hook invocation envelope.
type HookRequest struct {
	HookID      string          `json:"hook_id"`
	Event       string          `json:"event"`
	TraceID     string          `json:"trace_id,omitempty"`
	UserID      string          `json:"user_id,omitempty"`
	SessionID   string          `json:"session_id,omitempty"`
	ThreadID    string          `json:"thread_id,omitempty"`
	TurnID      string          `json:"turn_id,omitempty"`
	WorkspaceID string          `json:"workspace_id,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	Timestamp   time.Time       `json:"timestamp"`
}

// HookResponse is the reserved out-of-process Hook decision envelope.
type HookResponse struct {
	Allow           bool              `json:"allow"`
	Action          string            `json:"action,omitempty"` // allow | deny | modify
	Reason          string            `json:"reason,omitempty"`
	ModifiedPayload json.RawMessage   `json:"modified_payload,omitempty"`
	Annotations     map[string]string `json:"annotations,omitempty"`
}
