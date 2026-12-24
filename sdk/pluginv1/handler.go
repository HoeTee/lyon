package pluginv1

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// RawToolHandler is the wire-level tool invocation function signature operating on raw JSON.
type RawToolHandler func(ctx context.Context, args json.RawMessage) (json.RawMessage, error)

// Handle wraps a compile-time strongly-typed Go function into a RawToolHandler so plugin
// authors never touch map[string]any on their hot path.
func Handle[Req, Resp any](fn func(ctx context.Context, req Req) (Resp, error)) RawToolHandler {
	return func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		if fn == nil {
			return nil, errors.New("pluginv1: nil tool handler")
		}
		var req Req
		trimmed := bytes.TrimSpace(args)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			if err := json.Unmarshal(trimmed, &req); err != nil {
				return nil, fmt.Errorf("pluginv1: decode tool request: %w", err)
			}
		}
		resp, err := fn(ctx, req)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(resp)
		if err != nil {
			return nil, fmt.Errorf("pluginv1: encode tool response: %w", err)
		}
		return json.RawMessage(raw), nil
	}
}

// ToolContract declares an individual capability's explicit input/output JSON Schemas
// and behavioral safety hints for host-side precompiled validation and policy enforcement.
type ToolContract struct {
	Name            string          `json:"name" yaml:"name"`
	Description     string          `json:"description,omitempty" yaml:"description,omitempty"`
	InputSchema     json.RawMessage `json:"input_schema,omitempty" yaml:"input_schema,omitempty"`
	OutputSchema    json.RawMessage `json:"output_schema,omitempty" yaml:"output_schema,omitempty"`
	ToolLoading     string          `json:"tool_loading,omitempty" yaml:"tool_loading,omitempty"` // eager | on-demand
	RiskLevel       string          `json:"risk_level,omitempty" yaml:"risk_level,omitempty"`     // safe | confirm | blocked
	ReadOnlyHint    bool            `json:"read_only_hint,omitempty" yaml:"read_only_hint,omitempty"`
	DestructiveHint bool            `json:"destructive_hint,omitempty" yaml:"destructive_hint,omitempty"`
	TimeoutMS       int             `json:"timeout_ms,omitempty" yaml:"timeout_ms,omitempty"`
}

// RegisterReq is sent by out-of-process plugins to register tools and hooks with the
// Control Plane internal registry (:8081 /internal/v1/registry/register).
type RegisterReq struct {
	PluginID    string            `json:"plugin_id"`
	Name        string            `json:"name,omitempty"`
	Version     string            `json:"version,omitempty"`
	TenantScope string            `json:"tenant_scope,omitempty"` // GLOBAL | USER
	OwnerUserID string            `json:"owner_user_id,omitempty"`
	Transport   string            `json:"transport,omitempty"` // STREAMABLE_HTTP | HTTP_SSE | STDIO
	Placement   string            `json:"placement,omitempty"` // CLOUD_GATEWAY | CLOUD_WORKSPACE | LOCAL_DAEMON
	EndpointURL string            `json:"endpoint_url,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Tools       []ToolContract    `json:"tools,omitempty"`
	Hooks       []HookSpec        `json:"hooks,omitempty"`
	TTLSeconds  int               `json:"ttl_seconds,omitempty"`
}

// HeartbeatReq renews a dynamically registered plugin's Redis liveness TTL
// (:8081 /internal/v1/registry/heartbeat).
type HeartbeatReq struct {
	PluginID   string `json:"plugin_id"`
	Version    string `json:"version,omitempty"`
	TTLSeconds int    `json:"ttl_seconds,omitempty"`
	Status     string `json:"status,omitempty"` // HEALTHY | DEGRADED
}

// InvokeReq is the unified single-entry request envelope for runtime/internal/pluginbus.Invoker.
type InvokeReq struct {
	UserID      string          `json:"user_id,omitempty"`
	SessionID   string          `json:"session_id,omitempty"`
	ThreadID    string          `json:"thread_id,omitempty"`
	TurnID      string          `json:"turn_id,omitempty"`
	StepID      string          `json:"step_id,omitempty"`
	WorkspaceID string          `json:"workspace_id,omitempty"`
	Workspace   string          `json:"workspace,omitempty"` // AUTO | LOCAL | CLOUD
	Target      string          `json:"target"`              // <plugin>.<tool> | mcp.<server>.<tool>
	PluginID    string          `json:"plugin_id,omitempty"`
	ToolName    string          `json:"tool_name,omitempty"`
	Arguments   json.RawMessage `json:"arguments,omitempty"`
	TraceID     string          `json:"trace_id,omitempty"`
}

// InvokeResp is the normalized response envelope returned by runtime/internal/pluginbus.Invoker.
type InvokeResp struct {
	PluginID   string          `json:"plugin_id,omitempty"`
	ToolName   string          `json:"tool_name,omitempty"`
	Output     string          `json:"output,omitempty"`
	Data       json.RawMessage `json:"data,omitempty"`
	IsError    bool            `json:"is_error,omitempty"`
	ErrorCode  string          `json:"error_code,omitempty"`
	ArtifactID string          `json:"artifact_id,omitempty"`
	DurationMS int64           `json:"duration_ms,omitempty"`
}
