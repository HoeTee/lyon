package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-sdk/pluginv1"
)

func TestInternalRegistryEndpointsAndPooledMCPCall(t *testing.T) {
	t.Setenv("ALLOW_PRIVATE_MCP_ENDPOINTS", "true")
	ctx := context.Background()
	repo := memory.New()
	cache := rediscache.NewMemoryCache()

	var initCount atomic.Int32
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "initialize":
			initCount.Add(1)
			w.Header().Set("Mcp-Session-Id", "pooled-sess-1")
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"test","version":"1.0"}}}`, string(req.ID))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"ok:%s"}]}}`, string(req.ID), r.Header.Get("Mcp-Session-Id"))
		}
	}))
	defer mcpSrv.Close()

	srvRecord, err := repo.UpsertMCPServer(ctx, seams.MCPServer{
		UserID:      "u1",
		Name:        "demo",
		TenantScope: "USER",
		Transport:   "STREAMABLE_HTTP",
		Placement:   "CLOUD_GATEWAY",
		EndpointURL: mcpSrv.URL,
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer: %v", err)
	}

	ai := NewInternalAIServer(InternalAIConfig{
		Repo:          repo,
		Cache:         cache,
		InternalToken: "secret-internal-tok",
	})
	defer func() { _ = ai.Close() }()
	h := ai.Handler()

	doReq := func(path, token string, body any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("X-Internal-Token", token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Missing/invalid internal token rejected 401
	if rec := doReq("/internal/v1/registry/register", "", pluginv1.RegisterReq{PluginID: "p1"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// 2. Register plugin behind internalTokenMiddleware
	rec := doReq("/internal/v1/registry/register", "secret-internal-tok", pluginv1.RegisterReq{
		PluginID:    "crm-ext",
		TenantScope: "GLOBAL",
		TTLSeconds:  30,
		Tools: []pluginv1.ToolContract{
			{
				Name:        "get_deal",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
			},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("register expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if tool, _ := ai.PluginRegistry().Snapshot().Lookup("u1", "crm-ext", "get_deal"); tool == nil {
		t.Fatalf("expected crm-ext.get_deal in registry snapshot")
	}

	// 3. Heartbeat succeeds for registered plugin and returns 404 for unknown plugin
	if rec := doReq("/internal/v1/registry/heartbeat", "secret-internal-tok", pluginv1.HeartbeatReq{PluginID: "crm-ext", TTLSeconds: 30}); rec.Code != http.StatusOK {
		t.Fatalf("heartbeat expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doReq("/internal/v1/registry/heartbeat", "secret-internal-tok", pluginv1.HeartbeatReq{PluginID: "missing"}); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown heartbeat expected 404, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Pooled handleMCPCall reuses the same session across repeated calls (only 1 initialize)!
	for i := 0; i < 3; i++ {
		callRec := doReq("/internal/v1/mcp/call", "secret-internal-tok", map[string]any{
			"user_id":   "u1",
			"server_id": srvRecord.ServerID,
			"tool_name": "ping",
			"args_json": map[string]any{},
		})
		if callRec.Code != http.StatusOK {
			t.Fatalf("mcp call %d expected 200, got %d: %s", i, callRec.Code, callRec.Body.String())
		}
	}
	if initCount.Load() != 1 {
		t.Fatalf("expected pooled MCP session to initialize once across 3 calls, got %d", initCount.Load())
	}
}
