package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/middleware"
)

func (b *Brain) execDynamicMCPTool(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	serverName, toolName := parseMCPToolName(req.ToolName)
	botID := getToolExecCtx(ctx).botID()

	// M6: Resolve via three-dimensional EffectiveMCPServers (Scope x Placement x Per-Tool Permissions).
	for _, eff := range b.EffectiveMCPServers(ctx, req.UserID, botID) {
		if !strings.EqualFold(eff.Server.Name, serverName) {
			continue
		}
		if eff.DisabledTools[toolName] {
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
		if eff.EffectivePlacement == "CLOUD_WORKSPACE" {
			targetHint = "CLOUD"
		}
		wsID := req.WorkspaceID
		if ws, wErr := b.resolveWorkspaceForArgs(ctx, req.UserID, req.SessionID, json.RawMessage(fmt.Sprintf(`{"workspace":%q}`, targetHint))); wErr == nil && ws != nil {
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
				ServerName: eff.Server.Name,
				Method:     "tools/call",
				ParamsJSON: callParams,
			},
		})
		if err != nil {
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
