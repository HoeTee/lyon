package pluginbus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/netguard"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
	"github.com/king-ly01/lyon-sdk/pluginv1"
)

const (
	defaultHookTimeout = 3 * time.Second
	maxHookTimeout     = 10 * time.Second
	maxHookBodyBytes   = 256 * 1024
)

// DispatchFunc sends a schema-validated request over the single wire protocol
// (remote :8081 MCP pool or workspace gRPC McpProxy tunnel).
type DispatchFunc func(ctx context.Context, tool *CompiledTool, req pluginv1.InvokeReq) (pluginv1.InvokeResp, error)

// HookDispatcher executes an out-of-process HookSpec (pre_tool / post_tool / audit).
type HookDispatcher func(ctx context.Context, hook pluginv1.HookSpec, hreq pluginv1.HookRequest) (pluginv1.HookResponse, error)

// InvokerConfig configures a single compiled Invoker instance.
type InvokerConfig struct {
	Registry       *Registry
	Dispatch       DispatchFunc
	HookDispatch   HookDispatcher
	HookHTTPClient *http.Client // optional override for webhook tests; nil uses SSRF-protected client
	Audit          seams.AuditSink
}

// Invoker is the single compiled hot-path entry point for invoking any plugin capability.
// Every invocation runs:
//  1. Lock-free RegistrySnapshot lookup + strict tenant isolation
//  2. Precompiled InputSchema validation BEFORE network dispatch
//  3. Optional out-of-process pre_tool HookSpec execution (bounded timeout + fail-open/closed)
//  4. Single wire protocol dispatch (MCP remote pool or workspace tunnel)
//  5. Precompiled OutputSchema validation (if declared)
//  6. Optional out-of-process post_tool / audit HookSpec execution + secret redaction + AuditSink
type Invoker struct {
	registry       *Registry
	dispatch       DispatchFunc
	hookDispatch   HookDispatcher
	hookHTTPClient *http.Client
	audit          seams.AuditSink
}

// NewInvoker creates an Invoker wired to cfg.Registry and cfg.Dispatch.
func NewInvoker(cfg InvokerConfig) *Invoker {
	inv := &Invoker{
		registry:       cfg.Registry,
		dispatch:       cfg.Dispatch,
		hookDispatch:   cfg.HookDispatch,
		hookHTTPClient: cfg.HookHTTPClient,
		audit:          cfg.Audit,
	}
	if inv.hookDispatch == nil {
		inv.hookDispatch = inv.defaultWebhookHookDispatch
	}
	return inv
}

// Invoke executes a single plugin capability through the full validation, hook, and dispatch pipeline.
func (inv *Invoker) Invoke(ctx context.Context, req pluginv1.InvokeReq) (pluginv1.InvokeResp, error) {
	return inv.InvokeScoped(ctx, req, nil)
}

// Scope checks the resolved target before validation or hooks. For a hook, tool
// is nil and pluginID identifies the plugin that registered it.
type Scope func(pluginID string, tool *CompiledTool) bool

func (inv *Invoker) InvokeScoped(ctx context.Context, req pluginv1.InvokeReq, allow Scope) (pluginv1.InvokeResp, error) {
	start := time.Now()
	if inv == nil || inv.registry == nil {
		return pluginv1.InvokeResp{
			IsError:   true,
			ErrorCode: ErrCodeDispatchFailed,
			Output:    "pluginbus: registry not configured",
		}, nil
	}

	pluginID, toolName := ParseTarget(req.Target, req.PluginID, req.ToolName)
	if pluginID == "" || toolName == "" {
		return pluginv1.InvokeResp{
			IsError:   true,
			ErrorCode: ErrCodeInvalidArgs,
			Output:    fmt.Sprintf("%s: target %q must be formatted as <plugin>.<tool>", ErrCodeInvalidArgs, req.Target),
		}, nil
	}

	// 1. Lock-free snapshot lookup + tenant isolation.
	snap := inv.registry.Snapshot()
	tool, otherTenant := snap.Lookup(req.UserID, pluginID, toolName)
	if tool == nil && !otherTenant && inv.registry.HasRepo() && req.UserID != "" {
		// Lazy one-shot repo hydration so newly installed PG tools work immediately.
		if refreshed, err := inv.registry.SyncUserFromRepo(ctx, req.UserID); err == nil && refreshed != nil {
			snap = refreshed
			tool, otherTenant = snap.Lookup(req.UserID, pluginID, toolName)
		}
	}
	if tool == nil {
		if otherTenant {
			return pluginv1.InvokeResp{
				PluginID:  pluginID,
				ToolName:  toolName,
				IsError:   true,
				ErrorCode: ErrCodeForbidden,
				Output:    fmt.Sprintf("%s: access denied to plugin capability %s.%s", ErrCodeForbidden, pluginID, toolName),
			}, nil
		}
		return pluginv1.InvokeResp{
			PluginID:  pluginID,
			ToolName:  toolName,
			IsError:   true,
			ErrorCode: ErrCodeToolNotFound,
			Output:    fmt.Sprintf("%s: capability %s.%s not found in plugin registry", ErrCodeToolNotFound, pluginID, toolName),
		}, nil
	}

	if allow != nil && !allow(tool.PluginID, tool) {
		return pluginv1.InvokeResp{IsError: true, ErrorCode: ErrCodeForbidden, Output: "Plugin tool unavailable for this bot"}, nil
	}
	// Guard against stale dynamic entries whose heartbeat TTL just expired before background eviction.
	if tool.Dynamic && !tool.ExpiresAt.IsZero() && !inv.registry.nowUTC().Before(tool.ExpiresAt) {
		inv.registry.EvictExpired(ctx)
		return pluginv1.InvokeResp{
			PluginID:  tool.PluginID,
			ToolName:  tool.Contract.Name,
			IsError:   true,
			ErrorCode: ErrCodeToolNotFound,
			Output:    fmt.Sprintf("%s: dynamic plugin %q heartbeat expired", ErrCodeToolNotFound, tool.PluginID),
		}, nil
	}

	// Normalize request fields and arguments.
	req.PluginID = tool.PluginID
	req.ToolName = tool.Contract.Name
	args := bytes.TrimSpace(req.Arguments)
	if len(args) == 0 || bytes.Equal(args, []byte("null")) {
		args = json.RawMessage(`{}`)
	}
	req.Arguments = args

	// 2. Precompiled InputSchema validation BEFORE any network dispatch or hooks.
	if err := tool.InputValidator.Validate(req.Arguments, ErrCodeInvalidArgs); err != nil {
		return pluginv1.InvokeResp{
			PluginID:   tool.PluginID,
			ToolName:   tool.Contract.Name,
			IsError:    true,
			ErrorCode:  ErrCodeInvalidArgs,
			Output:     err.Error(),
			DurationMS: time.Since(start).Milliseconds(),
		}, nil
	}

	// 3. Out-of-process pre_tool HookSpec execution.
	if preHooks := snap.hooks("pre_tool", req.UserID, allow); len(preHooks) > 0 {
		for _, hook := range preHooks {
			hresp, herr := inv.runHook(ctx, hook, "pre_tool", req, req.Arguments)
			if herr != nil {
				if hook.FailOpen {
					continue
				}
				return pluginv1.InvokeResp{
					PluginID:   tool.PluginID,
					ToolName:   tool.Contract.Name,
					IsError:    true,
					ErrorCode:  ErrCodeHookFailed,
					Output:     fmt.Sprintf("%s: pre_tool hook %q failed: %v", ErrCodeHookFailed, hook.ID, herr),
					DurationMS: time.Since(start).Milliseconds(),
				}, nil
			}
			if !hresp.Allow || strings.EqualFold(hresp.Action, "deny") {
				reason := strings.TrimSpace(hresp.Reason)
				if reason == "" {
					reason = "denied by pre_tool hook " + hook.ID
				}
				return pluginv1.InvokeResp{
					PluginID:   tool.PluginID,
					ToolName:   tool.Contract.Name,
					IsError:    true,
					ErrorCode:  ErrCodeHookDenied,
					Output:     fmt.Sprintf("%s: %s", ErrCodeHookDenied, reason),
					DurationMS: time.Since(start).Milliseconds(),
				}, nil
			}
			if strings.EqualFold(hresp.Action, "modify") && len(bytes.TrimSpace(hresp.ModifiedPayload)) > 0 {
				req.Arguments = append(json.RawMessage(nil), bytes.TrimSpace(hresp.ModifiedPayload)...)
				// Re-validate modified arguments against InputSchema.
				if err := tool.InputValidator.Validate(req.Arguments, ErrCodeInvalidArgs); err != nil {
					return pluginv1.InvokeResp{
						PluginID:   tool.PluginID,
						ToolName:   tool.Contract.Name,
						IsError:    true,
						ErrorCode:  ErrCodeInvalidArgs,
						Output:     fmt.Sprintf("pre_tool hook %q produced invalid arguments: %v", hook.ID, err),
						DurationMS: time.Since(start).Milliseconds(),
					}, nil
				}
			}
		}
	}

	// 4. Single wire protocol dispatch with optional per-tool bounded timeout.
	if inv.dispatch == nil {
		return pluginv1.InvokeResp{
			PluginID:   tool.PluginID,
			ToolName:   tool.Contract.Name,
			IsError:    true,
			ErrorCode:  ErrCodeDispatchFailed,
			Output:     "pluginbus: no wire dispatcher configured",
			DurationMS: time.Since(start).Milliseconds(),
		}, nil
	}
	callCtx := ctx
	var cancel context.CancelFunc
	if tool.Contract.TimeoutMS > 0 {
		callCtx, cancel = context.WithTimeout(ctx, time.Duration(tool.Contract.TimeoutMS)*time.Millisecond)
		defer cancel()
	}

	resp, err := inv.dispatch(callCtx, tool, req)
	if err != nil {
		err = redact.Error(err)
		return pluginv1.InvokeResp{
			PluginID:   tool.PluginID,
			ToolName:   tool.Contract.Name,
			IsError:    true,
			ErrorCode:  ErrCodeDispatchFailed,
			Output:     err.Error(),
			DurationMS: time.Since(start).Milliseconds(),
		}, err
	}
	if resp.PluginID == "" {
		resp.PluginID = tool.PluginID
	}
	if resp.ToolName == "" {
		resp.ToolName = tool.Contract.Name
	}

	// 5. Precompiled OutputSchema validation if declared.
	if !resp.IsError && tool.OutputValidator != nil {
		outPayload := bytes.TrimSpace(resp.Data)
		if len(outPayload) == 0 {
			outPayload = bytes.TrimSpace([]byte(resp.Output))
		}
		if err := tool.OutputValidator.Validate(outPayload, ErrCodePluginOutputInvalid); err != nil {
			return pluginv1.InvokeResp{
				PluginID:   tool.PluginID,
				ToolName:   tool.Contract.Name,
				IsError:    true,
				ErrorCode:  ErrCodePluginOutputInvalid,
				Output:     err.Error(),
				DurationMS: time.Since(start).Milliseconds(),
			}, nil
		}
	}

	// 6. Out-of-process post_tool HookSpec execution.
	if postHooks := snap.hooks("post_tool", req.UserID, allow); len(postHooks) > 0 {
		hookPayload := resp.Data
		if len(bytes.TrimSpace(hookPayload)) == 0 {
			hookPayload, _ = json.Marshal(map[string]any{
				"output":     resp.Output,
				"is_error":   resp.IsError,
				"error_code": resp.ErrorCode,
			})
		}
		for _, hook := range postHooks {
			hresp, herr := inv.runHook(ctx, hook, "post_tool", req, hookPayload)
			if herr != nil {
				if hook.FailOpen {
					continue
				}
				return pluginv1.InvokeResp{
					PluginID:   tool.PluginID,
					ToolName:   tool.Contract.Name,
					IsError:    true,
					ErrorCode:  ErrCodeHookFailed,
					Output:     fmt.Sprintf("%s: post_tool hook %q failed: %v", ErrCodeHookFailed, hook.ID, herr),
					DurationMS: time.Since(start).Milliseconds(),
				}, nil
			}
			if !hresp.Allow || strings.EqualFold(hresp.Action, "deny") {
				reason := strings.TrimSpace(hresp.Reason)
				if reason == "" {
					reason = "denied by post_tool hook " + hook.ID
				}
				return pluginv1.InvokeResp{
					PluginID:   tool.PluginID,
					ToolName:   tool.Contract.Name,
					IsError:    true,
					ErrorCode:  ErrCodeHookDenied,
					Output:     fmt.Sprintf("%s: %s", ErrCodeHookDenied, reason),
					DurationMS: time.Since(start).Milliseconds(),
				}, nil
			}
			if strings.EqualFold(hresp.Action, "modify") && len(bytes.TrimSpace(hresp.ModifiedPayload)) > 0 {
				mod := append(json.RawMessage(nil), bytes.TrimSpace(hresp.ModifiedPayload)...)
				if !resp.IsError && tool.OutputValidator != nil {
					if err := tool.OutputValidator.Validate(mod, ErrCodePluginOutputInvalid); err != nil {
						return pluginv1.InvokeResp{
							PluginID:   tool.PluginID,
							ToolName:   tool.Contract.Name,
							IsError:    true,
							ErrorCode:  ErrCodePluginOutputInvalid,
							Output:     fmt.Sprintf("post_tool hook %q produced invalid output: %v", hook.ID, err),
							DurationMS: time.Since(start).Milliseconds(),
						}, nil
					}
				}
				resp.Data = mod
				resp.Output = string(mod)
				hookPayload = mod
			}
		}
	}

	// Redact secrets before returning and optionally record audit trail.
	resp.Output, resp.Data, _ = redact.ToolOutput(resp.Output, resp.Data)
	resp.DurationMS = time.Since(start).Milliseconds()

	if inv.audit != nil {
		summary, _ := json.Marshal(map[string]any{
			"plugin_id":   resp.PluginID,
			"tool_name":   resp.ToolName,
			"is_error":    resp.IsError,
			"error_code":  resp.ErrorCode,
			"duration_ms": resp.DurationMS,
		})
		_ = inv.audit.WriteRedacted(ctx, seams.AuditRecord{
			UserID:       req.UserID,
			ThreadID:     req.ThreadID,
			TraceID:      req.TraceID,
			Kind:         "plugin.invoke",
			RedactedJSON: summary,
		})
	}

	return resp, nil
}

func (inv *Invoker) runHook(ctx context.Context, hook pluginv1.HookSpec, event string, req pluginv1.InvokeReq, payload json.RawMessage) (pluginv1.HookResponse, error) {
	timeout := defaultHookTimeout
	if hook.TimeoutMS > 0 {
		timeout = time.Duration(hook.TimeoutMS) * time.Millisecond
		if timeout > maxHookTimeout {
			timeout = maxHookTimeout
		}
	}
	hookCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	hreq := pluginv1.HookRequest{
		HookID:      hook.ID,
		Event:       event,
		TraceID:     req.TraceID,
		UserID:      req.UserID,
		SessionID:   req.SessionID,
		ThreadID:    req.ThreadID,
		TurnID:      req.TurnID,
		WorkspaceID: req.WorkspaceID,
		Payload:     payload,
		Timestamp:   time.Now().UTC(),
	}
	resp, err := inv.hookDispatch(hookCtx, hook, hreq)
	return resp, redact.Error(err)
}

func (inv *Invoker) defaultWebhookHookDispatch(ctx context.Context, hook pluginv1.HookSpec, hreq pluginv1.HookRequest) (pluginv1.HookResponse, error) {
	endpoint := strings.TrimSpace(hook.Endpoint)
	if endpoint == "" {
		return pluginv1.HookResponse{}, errors.New("hook endpoint is empty")
	}
	if hook.Transport != "" && !strings.EqualFold(hook.Transport, "webhook") {
		return pluginv1.HookResponse{}, fmt.Errorf("unsupported hook transport %q", hook.Transport)
	}
	client := inv.hookHTTPClient
	if client == nil {
		client = netguard.NewSSRFProtectedClient(defaultHookTimeout, nil)
	}
	body, err := json.Marshal(hreq)
	if err != nil {
		return pluginv1.HookResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return pluginv1.HookResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return pluginv1.HookResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return pluginv1.HookResponse{}, redact.Error(fmt.Errorf("hook HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet))))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHookBodyBytes+1))
	if err != nil {
		return pluginv1.HookResponse{}, err
	}
	if len(raw) > maxHookBodyBytes {
		return pluginv1.HookResponse{}, fmt.Errorf("hook response exceeds %d bytes", maxHookBodyBytes)
	}
	var out pluginv1.HookResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return pluginv1.HookResponse{}, fmt.Errorf("decode hook response: %w", err)
	}
	return out, nil
}
