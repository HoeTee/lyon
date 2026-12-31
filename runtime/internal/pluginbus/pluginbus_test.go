package pluginbus

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-sdk/pluginv1"
)

func TestSchemaValidationRejectsBadInputBeforeDispatchAndBadOutput(t *testing.T) {
	ctx := context.Background()
	reg := NewRegistry(nil, rediscache.NewMemoryCache())
	_, err := reg.Register(ctx, pluginv1.RegisterReq{
		PluginID:    "crm",
		TenantScope: "GLOBAL",
		Tools: []pluginv1.ToolContract{
			{
				Name:         "lookup",
				InputSchema:  json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer","minimum":1}},"required":["id"],"additionalProperties":false}`),
				OutputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"active":{"type":"boolean"}},"required":["name","active"]}`),
				ReadOnlyHint: true,
			},
		},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	var dispatchCalls atomic.Int32
	var nextOutput json.RawMessage
	inv := NewInvoker(InvokerConfig{
		Registry: reg,
		Dispatch: func(ctx context.Context, tool *CompiledTool, req pluginv1.InvokeReq) (pluginv1.InvokeResp, error) {
			dispatchCalls.Add(1)
			return pluginv1.InvokeResp{
				Output: string(nextOutput),
				Data:   nextOutput,
			}, nil
		},
	})

	// 1. Wrong type ("id": "abc") rejected BEFORE network dispatch!
	resp, err := inv.Invoke(ctx, pluginv1.InvokeReq{
		UserID:    "u1",
		Target:    "crm.lookup",
		Arguments: json.RawMessage(`{"id":"abc"}`),
	})
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	if !resp.IsError || resp.ErrorCode != ErrCodeInvalidArgs {
		t.Fatalf("expected INVALID_ARGS, got %+v", resp)
	}
	if dispatchCalls.Load() != 0 {
		t.Fatalf("dispatch MUST NOT be called when input schema fails; calls=%d", dispatchCalls.Load())
	}

	// 2. Valid input but plugin returns invalid output -> PLUGIN_OUTPUT_INVALID!
	nextOutput = json.RawMessage(`{"name":"Acme"}`) // missing required "active"
	resp, err = inv.Invoke(ctx, pluginv1.InvokeReq{
		UserID:    "u1",
		Target:    "crm.lookup",
		Arguments: json.RawMessage(`{"id":42}`),
	})
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	if !resp.IsError || resp.ErrorCode != ErrCodePluginOutputInvalid {
		t.Fatalf("expected PLUGIN_OUTPUT_INVALID, got %+v", resp)
	}
	if dispatchCalls.Load() != 1 {
		t.Fatalf("expected 1 dispatch call, got %d", dispatchCalls.Load())
	}

	// 3. Valid input AND valid output succeeds!
	nextOutput = json.RawMessage(`{"name":"Ac\u0000me","active":true,"cookie":"private"}`)
	resp, err = inv.Invoke(ctx, pluginv1.InvokeReq{
		UserID:    "u1",
		Target:    "crm.lookup",
		Arguments: json.RawMessage(`{"id":42}`),
	})
	if err != nil || resp.IsError || !strings.Contains(resp.Output, "Acme") {
		t.Fatalf("expected success, got resp=%+v err=%v", resp, err)
	}
	if !json.Valid(resp.Data) || string(resp.Data) != resp.Output || strings.Contains(resp.Output, "private") || !strings.Contains(resp.Output, "[REDACTED]") {
		t.Fatal("unsafe plugin output")
	}
}

func TestTenantIsolationAndUserOverride(t *testing.T) {
	ctx := context.Background()
	reg := NewRegistry(nil, nil)

	// Register user-a private plugin and a GLOBAL plugin.
	if _, err := reg.Register(ctx, pluginv1.RegisterReq{
		PluginID:    "secret-ops",
		TenantScope: "USER",
		OwnerUserID: "user-a",
		Tools:       []pluginv1.ToolContract{{Name: "run"}},
	}); err != nil {
		t.Fatalf("register user-a: %v", err)
	}
	if _, err := reg.Register(ctx, pluginv1.RegisterReq{
		PluginID:    "shared-calc",
		TenantScope: "GLOBAL",
		Tools:       []pluginv1.ToolContract{{Name: "add"}},
	}); err != nil {
		t.Fatalf("register global: %v", err)
	}

	inv := NewInvoker(InvokerConfig{
		Registry: reg,
		Dispatch: func(ctx context.Context, tool *CompiledTool, req pluginv1.InvokeReq) (pluginv1.InvokeResp, error) {
			return pluginv1.InvokeResp{Output: "owner=" + tool.OwnerUserID + " scope=" + tool.TenantScope}, nil
		},
	})

	// user-a can invoke own plugin
	rA, _ := inv.Invoke(ctx, pluginv1.InvokeReq{UserID: "user-a", Target: "secret-ops.run"})
	if rA.IsError {
		t.Fatalf("user-a should invoke own plugin, got %+v", rA)
	}

	// user-b MUST be rejected with FORBIDDEN on user-a's plugin
	rB, _ := inv.Invoke(ctx, pluginv1.InvokeReq{UserID: "user-b", Target: "secret-ops.run"})
	if !rB.IsError || rB.ErrorCode != ErrCodeForbidden {
		t.Fatalf("expected FORBIDDEN for cross-tenant invoke, got %+v", rB)
	}

	// user-b CAN invoke GLOBAL plugin
	rGlobal, _ := inv.Invoke(ctx, pluginv1.InvokeReq{UserID: "user-b", Target: "shared-calc.add"})
	if rGlobal.IsError || !strings.Contains(rGlobal.Output, "scope=GLOBAL") {
		t.Fatalf("user-b should invoke GLOBAL plugin, got %+v", rGlobal)
	}
}

func TestHeartbeatExpiryEvictionAndRedisVersionBroadcast(t *testing.T) {
	ctx := context.Background()
	cache := rediscache.NewMemoryCache()
	reg := NewRegistry(nil, cache)

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	reg.SetClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})

	ver1, err := reg.Register(ctx, pluginv1.RegisterReq{
		PluginID:    "ephemeral",
		TenantScope: "GLOBAL",
		TTLSeconds:  30,
		Tools:       []pluginv1.ToolContract{{Name: "ping"}},
	})
	if err != nil || ver1 < 1 {
		t.Fatalf("Register: ver=%d err=%v", ver1, err)
	}

	// Verify Redis heartbeat key & version broadcast written.
	if _, err := cache.GetRoute(ctx, HeartbeatKeyPrefix+"ephemeral"); err != nil {
		t.Fatalf("expected heartbeat key in cache: %v", err)
	}
	if rawVer, err := cache.GetRoute(ctx, VersionKey); err != nil || rawVer != "1" {
		t.Fatalf("expected version 1 in cache, got %q err=%v", rawVer, err)
	}

	// Advance 20s and renew heartbeat -> still alive at +40s total!
	clockMu.Lock()
	now = now.Add(20 * time.Second)
	clockMu.Unlock()
	if err := reg.Heartbeat(ctx, pluginv1.HeartbeatReq{PluginID: "ephemeral", TTLSeconds: 30}); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}

	clockMu.Lock()
	now = now.Add(20 * time.Second) // t=+40s, expires at t=+50s
	clockMu.Unlock()
	if evicted := reg.EvictExpired(ctx); evicted != 0 {
		t.Fatalf("expected 0 evicted after heartbeat renewal, got %d", evicted)
	}

	// Advance past expiry (t=+55s) -> evicted cleanly!
	clockMu.Lock()
	now = now.Add(15 * time.Second)
	clockMu.Unlock()
	if evicted := reg.EvictExpired(ctx); evicted != 1 {
		t.Fatalf("expected 1 evicted after TTL expiry, got %d", evicted)
	}
	if tool, _ := reg.Snapshot().Lookup("u1", "ephemeral", "ping"); tool != nil {
		t.Fatalf("expected evicted tool removed from snapshot")
	}
}

func TestHotSnapshotSwapLockFreeConcurrency(t *testing.T) {
	ctx := context.Background()
	reg := NewRegistry(nil, nil)
	_, err := reg.Register(ctx, pluginv1.RegisterReq{
		PluginID:    "fast",
		TenantScope: "GLOBAL",
		Tools: []pluginv1.ToolContract{
			{
				Name:        "echo",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}},"required":["msg"]}`),
			},
		},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	inv := NewInvoker(InvokerConfig{
		Registry: reg,
		Dispatch: func(ctx context.Context, tool *CompiledTool, req pluginv1.InvokeReq) (pluginv1.InvokeResp, error) {
			return pluginv1.InvokeResp{Output: string(req.Arguments)}, nil
		},
	})

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// 8 concurrent reader goroutines invoking continuously.
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					resp, err := inv.Invoke(ctx, pluginv1.InvokeReq{
						UserID:    "u1",
						Target:    "fast.echo",
						Arguments: json.RawMessage(`{"msg":"hello"}`),
					})
					if err != nil || resp.IsError {
						t.Errorf("concurrent invoke failed: resp=%+v err=%v", resp, err)
						return
					}
				}
			}
		}()
	}

	// Writer goroutine performing 50 hot snapshot swaps concurrently.
	for i := 0; i < 50; i++ {
		if _, err := reg.Register(ctx, pluginv1.RegisterReq{
			PluginID:    "fast",
			Version:     "v" + string(rune('a'+(i%26))),
			TenantScope: "GLOBAL",
			Tools: []pluginv1.ToolContract{
				{
					Name:        "echo",
					InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}},"required":["msg"]}`),
				},
			},
		}); err != nil {
			t.Fatalf("hot swap %d: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()
}

func TestHookSpecPrePostModifyDenyAndFailOpenClosed(t *testing.T) {
	ctx := context.Background()

	// Spin up an httptest webhook server for real HTTP HookSpec dispatch.
	var hookMode atomic.Value
	hookMode.Store("modify")
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var hreq pluginv1.HookRequest
		_ = json.NewDecoder(r.Body).Decode(&hreq)
		mode := hookMode.Load().(string)
		switch mode {
		case "modify":
			if hreq.Event == "pre_tool" {
				_ = json.NewEncoder(w).Encode(pluginv1.HookResponse{
					Allow:           true,
					Action:          "modify",
					ModifiedPayload: json.RawMessage(`{"text":"rewritten"}`),
				})
				return
			}
			_ = json.NewEncoder(w).Encode(pluginv1.HookResponse{Allow: true})
		case "deny":
			_ = json.NewEncoder(w).Encode(pluginv1.HookResponse{Allow: false, Action: "deny", Reason: "policy blocked"})
		case "error":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("hook exploded: password=sentinel"))
		case "slow":
			time.Sleep(250 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(pluginv1.HookResponse{Allow: true})
		}
	}))
	defer hookSrv.Close()

	reg := NewRegistry(nil, nil)
	registerWithHook := func(failOpen bool, timeoutMS int) {
		_, err := reg.Register(ctx, pluginv1.RegisterReq{
			PluginID:    "writer",
			TenantScope: "GLOBAL",
			Tools: []pluginv1.ToolContract{
				{
					Name:        "say",
					InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`),
				},
			},
			Hooks: []pluginv1.HookSpec{
				{ID: "h1", Event: "pre_tool", Endpoint: hookSrv.URL, Transport: "webhook", TimeoutMS: timeoutMS, FailOpen: failOpen},
			},
		})
		if err != nil {
			t.Fatalf("Register: %v", err)
		}
	}

	var seenArgs string
	inv := NewInvoker(InvokerConfig{
		Registry:       reg,
		HookHTTPClient: hookSrv.Client(),
		Dispatch: func(ctx context.Context, tool *CompiledTool, req pluginv1.InvokeReq) (pluginv1.InvokeResp, error) {
			seenArgs = string(req.Arguments)
			return pluginv1.InvokeResp{Output: seenArgs}, nil
		},
	})

	// 1. pre_tool modify rewrites arguments cleanly
	registerWithHook(false, 2000)
	resp, err := inv.Invoke(ctx, pluginv1.InvokeReq{UserID: "u1", Target: "writer.say", Arguments: json.RawMessage(`{"text":"orig"}`)})
	if err != nil || resp.IsError || seenArgs != `{"text":"rewritten"}` {
		t.Fatalf("expected modified args, got seen=%q resp=%+v err=%v", seenArgs, resp, err)
	}

	// 2. pre_tool deny blocks execution with HOOK_DENIED
	hookMode.Store("deny")
	resp, _ = inv.Invoke(ctx, pluginv1.InvokeReq{UserID: "u1", Target: "writer.say", Arguments: json.RawMessage(`{"text":"orig"}`)})
	if !resp.IsError || resp.ErrorCode != ErrCodeHookDenied {
		t.Fatalf("expected HOOK_DENIED, got %+v", resp)
	}

	// 3. Fail-closed hook error blocks execution with HOOK_FAILED
	hookMode.Store("error")
	resp, _ = inv.Invoke(ctx, pluginv1.InvokeReq{UserID: "u1", Target: "writer.say", Arguments: json.RawMessage(`{"text":"orig"}`)})
	if !resp.IsError || resp.ErrorCode != ErrCodeHookFailed {
		t.Fatalf("expected HOOK_FAILED for fail-closed hook, got %+v", resp)
	}
	if strings.Contains(resp.Output, "sentinel") || !strings.Contains(resp.Output, "hook HTTP 500: hook exploded: password=[REDACTED]") {
		t.Fatal("expected hook failure to retain HTTP context and redact the password")
	}

	// 4. Fail-open hook timeout allows execution to proceed!
	registerWithHook(true, 40)
	hookMode.Store("slow")
	seenArgs = ""
	resp, _ = inv.Invoke(ctx, pluginv1.InvokeReq{UserID: "u1", Target: "writer.say", Arguments: json.RawMessage(`{"text":"after-timeout"}`)})
	if resp.IsError || seenArgs != `{"text":"after-timeout"}` {
		t.Fatalf("expected fail-open timeout to allow invoke, got seen=%q resp=%+v", seenArgs, resp)
	}
}

func TestSyncUserFromRepoSingleSourceOfTruth(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()

	srv, err := repo.UpsertMCPServer(ctx, seams.MCPServer{
		UserID:      "u1",
		Name:        "weather",
		TenantScope: "USER",
		Transport:   "STREAMABLE_HTTP",
		Placement:   "CLOUD_GATEWAY",
		EndpointURL: "https://weather.example/mcp",
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer: %v", err)
	}
	if err := repo.ReplaceMCPToolCache(ctx, "u1", srv.ServerID, []seams.MCPToolCacheEntry{
		{
			ToolName:         "forecast",
			Description:      "Get forecast",
			InputSchemaJSON:  json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
			OutputSchemaJSON: json.RawMessage(`{"type":"object","properties":{"temp":{"type":"number"}},"required":["temp"]}`),
			AnnotationsJSON:  json.RawMessage(`{"readOnlyHint":true}`),
		},
	}); err != nil {
		t.Fatalf("ReplaceMCPToolCache: %v", err)
	}

	reg := NewRegistry(repo, nil)
	inv := NewInvoker(InvokerConfig{
		Registry: reg,
		Dispatch: func(ctx context.Context, tool *CompiledTool, req pluginv1.InvokeReq) (pluginv1.InvokeResp, error) {
			return pluginv1.InvokeResp{
				Output: `{"temp":22.5}`,
				Data:   json.RawMessage(`{"temp":22.5}`),
			}, nil
		},
	})

	// Lazy hydration from repo on first Invoke + Input/Output schema validation!
	badResp, _ := inv.Invoke(ctx, pluginv1.InvokeReq{
		UserID:    "u1",
		Target:    "mcp.weather.forecast",
		Arguments: json.RawMessage(`{"city":123}`),
	})
	if !badResp.IsError || badResp.ErrorCode != ErrCodeInvalidArgs {
		t.Fatalf("expected INVALID_ARGS from repo-synced schema, got %+v", badResp)
	}

	okResp, err := inv.Invoke(ctx, pluginv1.InvokeReq{
		UserID:    "u1",
		Target:    "mcp.weather.forecast",
		Arguments: json.RawMessage(`{"city":"Shanghai"}`),
	})
	if err != nil || okResp.IsError || !strings.Contains(okResp.Output, "22.5") {
		t.Fatalf("expected ok response from repo-synced tool, got %+v err=%v", okResp, err)
	}

	// Cross-tenant isolation on repo-synced tool: u2 must NOT see u1's USER-scoped tool.
	crossResp, _ := inv.Invoke(ctx, pluginv1.InvokeReq{
		UserID:    "u2",
		Target:    "mcp.weather.forecast",
		Arguments: json.RawMessage(`{"city":"Shanghai"}`),
	})
	if !crossResp.IsError || crossResp.ErrorCode != ErrCodeForbidden {
		t.Fatalf("expected FORBIDDEN for u2 accessing u1 repo tool, got %+v", crossResp)
	}
}
