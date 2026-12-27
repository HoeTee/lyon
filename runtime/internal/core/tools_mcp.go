package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/pluginbus"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-sdk/pluginv1"
)

func (b *Brain) execPluginInvoke(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	if b.PluginInvoker == nil {
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: pluginbus.ErrCodeDispatchFailed,
			Output:    "plugin_invoke: pluginbus invoker not configured",
		}, nil
	}
	var a struct {
		Target    string          `json:"target"`
		PluginID  string          `json:"plugin_id,omitempty"`
		ToolName  string          `json:"tool_name,omitempty"`
		Arguments json.RawMessage `json:"arguments,omitempty"`
		Workspace string          `json:"workspace,omitempty"`
	}
	if err := json.Unmarshal(req.ArgsJSON, &a); err != nil {
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: pluginbus.ErrCodeInvalidArgs,
			Output:    "INVALID_ARGS: failed to decode plugin_invoke arguments",
		}, nil
	}

	var scope pluginbus.Scope
	if bid := getToolExecCtx(ctx).botID(); bid != "" {
		scope = b.snapshot(ctx, req.UserID, bid).allowsPlugin
	}
	invResp, err := b.PluginInvoker.InvokeScoped(ctx, pluginv1.InvokeReq{
		UserID:      req.UserID,
		SessionID:   req.SessionID,
		ThreadID:    req.ThreadID,
		TurnID:      req.TurnID,
		StepID:      req.StepID,
		WorkspaceID: req.WorkspaceID,
		Workspace:   a.Workspace,
		Target:      a.Target,
		PluginID:    a.PluginID,
		ToolName:    a.ToolName,
		Arguments:   a.Arguments,
	}, scope)
	if err != nil {
		if !req.Idempotent && ambiguousHostFailure(ctx, err) {
			return nil, fmt.Errorf("%w: %v", middleware.ErrStepOutcomeUnknown, err)
		}
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: cmp.Or(invResp.ErrorCode, pluginbus.ErrCodeDispatchFailed),
			Output:    cmp.Or(invResp.Output, err.Error()),
		}, nil
	}
	return &middleware.ToolResp{
		Output:     invResp.Output,
		Data:       invResp.Data,
		ArtifactID: invResp.ArtifactID,
		IsError:    invResp.IsError,
		ErrorCode:  invResp.ErrorCode,
	}, nil
}

func (b *Brain) dispatchPluginBusTool(ctx context.Context, tool *pluginbus.CompiledTool, req pluginv1.InvokeReq) (pluginv1.InvokeResp, error) {
	if tool == nil {
		return pluginv1.InvokeResp{IsError: true, ErrorCode: pluginbus.ErrCodeToolNotFound, Output: "nil compiled tool"}, nil
	}
	// Remote / gateway-hosted MCP plugins route via Control Plane :8081 MCP Session Pool (zero-secret Brain).
	if strings.EqualFold(tool.Placement, "CLOUD_GATEWAY") || (tool.EndpointURL != "" && !strings.EqualFold(tool.Transport, "STDIO")) {
		srv := seams.MCPServer{
			ServerID:    cmp.Or(tool.ServerID, tool.PluginID),
			UserID:      cmp.Or(tool.OwnerUserID, req.UserID),
			Name:        cmp.Or(tool.PluginName, tool.PluginID),
			Transport:   tool.Transport,
			Placement:   "CLOUD_GATEWAY",
			EndpointURL: tool.EndpointURL,
			Enabled:     true,
		}
		if len(tool.Headers) > 0 {
			srv.HeadersJSON, _ = json.Marshal(tool.Headers)
		}
		tr, err := b.execRemoteMCPViaGateway(ctx, srv, tool.Contract.Name, req.Arguments)
		if err != nil {
			return pluginv1.InvokeResp{IsError: true, ErrorCode: pluginbus.ErrCodeDispatchFailed, Output: err.Error()}, err
		}
		return pluginv1.InvokeResp{
			PluginID:   tool.PluginID,
			ToolName:   tool.Contract.Name,
			Output:     tr.Output,
			Data:       tr.Data,
			ArtifactID: tr.ArtifactID,
			IsError:    tr.IsError,
			ErrorCode:  tr.ErrorCode,
		}, nil
	}

	// Workspace-hosted plugins route through gRPC tunnel McpProxyReq to ws-daemon.
	wsID := req.WorkspaceID
	targetHint := strings.ToUpper(strings.TrimSpace(req.Workspace))
	if strings.EqualFold(tool.Placement, "CLOUD_WORKSPACE") {
		targetHint, wsID = "CLOUD", ""
	} else if targetHint == "" {
		targetHint = "LOCAL"
	}
	if ws, wErr := b.resolveWorkspaceForArgs(ctx, req.UserID, req.SessionID, json.RawMessage(fmt.Sprintf(`{"workspace":%q}`, targetHint))); wErr == nil && ws != nil && (targetHint != "CLOUD" || ws.ExecutionKind == "CLOUD") {
		wsID = ws.WorkspaceID
	}
	if b.ExecHost == nil || wsID == "" {
		return pluginv1.InvokeResp{
			PluginID:  tool.PluginID,
			ToolName:  tool.Contract.Name,
			IsError:   true,
			ErrorCode: "MCP_UNAVAILABLE",
			Output:    fmt.Sprintf("plugin %q requires %s workspace which is offline", tool.PluginID, tool.Placement),
		}, nil
	}

	var epoch int64
	if tc := getToolExecCtx(ctx); tc != nil && tc.activeRun != nil {
		epoch = tc.activeRun.LeaseEpoch
	}
	callParams, _ := json.Marshal(map[string]any{
		"name":      tool.Contract.Name,
		"arguments": json.RawMessage(req.Arguments),
	})
	res, err := b.ExecHost.Call(ctx, wsID, &handsv1.HostFrame{
		StepID:      req.StepID,
		ThreadID:    req.ThreadID,
		LeaseEpoch:  epoch,
		WorkspaceID: wsID,
		McpProxy: &handsv1.McpProxyReq{
			RequiredPlacement: strings.ToUpper(strings.TrimSpace(tool.Placement)),
			ServerName:        cmp.Or(tool.PluginName, tool.PluginID),
			Method:            "tools/call",
			ParamsJSON:        callParams,
		},
	})
	if err != nil {
		return pluginv1.InvokeResp{
			PluginID:  tool.PluginID,
			ToolName:  tool.Contract.Name,
			IsError:   true,
			ErrorCode: pluginbus.ErrCodeDispatchFailed,
			Output:    err.Error(),
		}, err
	}
	if res == nil {
		return pluginv1.InvokeResp{PluginID: tool.PluginID, ToolName: tool.Contract.Name, Output: "ok"}, nil
	}
	out := formatDaemonResult(res)
	if res.ErrorCode != "" || res.Status == "FAILED" {
		return pluginv1.InvokeResp{
			PluginID:  tool.PluginID,
			ToolName:  tool.Contract.Name,
			IsError:   true,
			ErrorCode: cmp.Or(res.ErrorCode, pluginbus.ErrCodeDispatchFailed),
			Output:    out,
			Data:      res.PayloadJSON,
		}, nil
	}
	return pluginv1.InvokeResp{
		PluginID:   tool.PluginID,
		ToolName:   tool.Contract.Name,
		Output:     out,
		Data:       res.PayloadJSON,
		ArtifactID: res.ArtifactID,
	}, nil
}

func (b *Brain) execDynamicMCPTool(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	botID := getToolExecCtx(ctx).botID()

	// M6: Resolve via three-dimensional EffectiveMCPServers (Scope x Placement x Per-Tool Permissions).
	snapshot := b.snapshot(ctx, req.UserID, botID)
	eff, toolName, ok := snapshot.resolveMCP(req.ToolName)
	if !ok {
		return &middleware.ToolResp{IsError: true, ErrorCode: "MCP_TOOL_DISABLED", Output: "MCP tool unavailable for this bot"}, nil
	}
	if eff != nil {
		if eff.DisabledTools[toolName] || strings.EqualFold(strings.TrimSpace(eff.ToolPermissions[toolName]), "DENY") {
			return &middleware.ToolResp{
				IsError:   true,
				ErrorCode: "MCP_TOOL_DISABLED",
				Output:    fmt.Sprintf("MCP tool %s.%s is disabled for this bot", eff.Server.Name, toolName),
			}, nil
		}
		if eff.EffectivePlacement == "CLOUD_GATEWAY" {
			return b.execRemoteMCPViaGateway(ctx, eff.Server, toolName, req.ArgsJSON)
		}
		// Route to LOCAL_DAEMON or CLOUD_WORKSPACE via ws-daemon persistent McpSessionPool.
		targetHint := "LOCAL"
		wsID := req.WorkspaceID
		if eff.EffectivePlacement == "CLOUD_WORKSPACE" {
			targetHint, wsID = "CLOUD", ""
		}
		if ws, wErr := b.resolveWorkspaceForArgs(ctx, req.UserID, req.SessionID, json.RawMessage(fmt.Sprintf(`{"workspace":%q}`, targetHint))); wErr == nil && ws != nil && ws.ExecutionKind == targetHint {
			wsID = ws.WorkspaceID
		}
		if b.ExecHost == nil || wsID == "" {
			return &middleware.ToolResp{
				IsError:   true,
				ErrorCode: "MCP_UNAVAILABLE",
				Output:    fmt.Sprintf("MCP server %q requires %s workspace which is offline", eff.Server.Name, eff.EffectivePlacement),
			}, nil
		}
		var epoch int64
		if req.LeaseGuard != nil {
			epoch = req.LeaseGuard.LeaseEpoch
		}
		callParams, _ := json.Marshal(map[string]any{
			"name":      toolName,
			"arguments": json.RawMessage(req.ArgsJSON),
		})
		res, err := b.ExecHost.Call(ctx, wsID, &handsv1.HostFrame{
			StepID:      req.StepID,
			ThreadID:    req.ThreadID,
			LeaseEpoch:  epoch,
			WorkspaceID: wsID,
			McpProxy: &handsv1.McpProxyReq{
				RequiredPlacement: eff.EffectivePlacement,
				ServerName:        eff.Server.Name,
				Method:            "tools/call",
				ParamsJSON:        callParams,
			},
		})
		if err != nil {
			if errors.Is(err, seams.ErrWorkspaceOfflinePreDispatch) {
				return workspaceOfflineNotDispatchedResponse(), nil
			}
			if !req.Idempotent && ambiguousHostFailure(ctx, err) {
				return nil, fmt.Errorf("%w: %v", middleware.ErrStepOutcomeUnknown, err)
			}
			return nil, err
		}
		if res == nil {
			return &middleware.ToolResp{Output: "ok"}, nil
		}
		out := formatDaemonResult(res)
		if res.ErrorCode != "" || res.Status == "FAILED" {
			return &middleware.ToolResp{IsError: true, ErrorCode: res.ErrorCode, Output: out, Data: res.PayloadJSON}, nil
		}
		return &middleware.ToolResp{Output: out, Data: res.PayloadJSON, ArtifactID: res.ArtifactID}, nil
	}

	serverName, _ := parseMCPToolName(req.ToolName)
	if snapshot.disabled[req.ToolName] || snapshot.disabled[toolName] {
		return &middleware.ToolResp{IsError: true, ErrorCode: "MCP_TOOL_DISABLED", Output: "MCP tool unavailable for this bot"}, nil
	}
	// Legacy fallback: workspace .mcp.json stdio server or session binding
	if b.ExecHost == nil || req.WorkspaceID == "" {
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "MCP_UNAVAILABLE",
			Output:    fmt.Sprintf("MCP tool %q unavailable: no active workspace exec host", req.ToolName),
		}, nil
	}
	var epoch int64
	if req.LeaseGuard != nil {
		epoch = req.LeaseGuard.LeaseEpoch
	}
	res, err := b.ExecHost.Call(ctx, req.WorkspaceID, &handsv1.HostFrame{
		StepID:      req.StepID,
		ThreadID:    req.ThreadID,
		LeaseEpoch:  epoch,
		WorkspaceID: req.WorkspaceID,
		McpProxy: &handsv1.McpProxyReq{
			ServerName: serverName,
			Method:     toolName,
			ParamsJSON: req.ArgsJSON,
		},
	})
	if err != nil {
		if errors.Is(err, seams.ErrWorkspaceOfflinePreDispatch) {
			return workspaceOfflineNotDispatchedResponse(), nil
		}
		if !req.Idempotent && ambiguousHostFailure(ctx, err) {
			return nil, fmt.Errorf("%w: %v", middleware.ErrStepOutcomeUnknown, err)
		}
		return nil, err
	}
	if res == nil {
		return &middleware.ToolResp{Output: "ok"}, nil
	}
	out := formatDaemonResult(res)
	if res.ErrorCode != "" || res.Status == "FAILED" {
		return &middleware.ToolResp{IsError: true, ErrorCode: res.ErrorCode, Output: out, Data: res.PayloadJSON}, nil
	}
	return &middleware.ToolResp{Output: out, Data: res.PayloadJSON, ArtifactID: res.ArtifactID}, nil
}
