package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/pluginbus"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-sdk/pluginv1"
)

func TestBrainPluginInvokeEndToEnd(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()

	// Mock :8081 /internal/v1/mcp/call gateway endpoint.
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/mcp/call" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("X-Internal-Token") != "tok-test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			UserID   string          `json:"user_id"`
			ServerID string          `json:"server_id"`
			ToolName string          `json:"tool_name"`
			ArgsJSON json.RawMessage `json:"args_json"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"output":"{\"sum\":7}","is_error":false}`)
	}))
	defer gw.Close()

	srv, err := repo.UpsertMCPServer(ctx, seams.MCPServer{
		UserID:      "u1",
		Name:        "calc",
		TenantScope: "USER",
		Transport:   "STREAMABLE_HTTP",
		Placement:   "CLOUD_GATEWAY",
		EndpointURL: "https://calc.example/mcp",
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer: %v", err)
	}
	if err := repo.ReplaceMCPToolCache(ctx, "u1", srv.ServerID, []seams.MCPToolCacheEntry{
		{
			ToolName:         "add",
			Description:      "Add two integers",
			InputSchemaJSON:  json.RawMessage(`{"type":"object","properties":{"a":{"type":"integer"},"b":{"type":"integer"}},"required":["a","b"]}`),
			OutputSchemaJSON: json.RawMessage(`{"type":"object","properties":{"sum":{"type":"integer"}},"required":["sum"]}`),
			AnnotationsJSON:  json.RawMessage(`{"readOnlyHint":true}`),
		},
	}); err != nil {
		t.Fatalf("ReplaceMCPToolCache: %v", err)
	}

	b := NewBrain(BrainConfig{
		InternalAIBaseURL: gw.URL,
		InternalAIToken:   "tok-test",
	}, BrainDeps{
		Repo: repo,
	})

	// 1. Invalid input type blocked in-process by pluginbus precompiled schema BEFORE gateway!
	badResp, err := b.execPluginInvoke(ctx, &middleware.ToolReq{
		UserID:   "u1",
		ToolName: "plugin_invoke",
		ArgsJSON: json.RawMessage(`{"target":"calc.add","arguments":{"a":"bad","b":2}}`),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !badResp.IsError || badResp.ErrorCode != pluginbus.ErrCodeInvalidArgs {
		t.Fatalf("expected INVALID_ARGS, got %+v", badResp)
	}

	// 2. Valid args dispatch to :8081 gateway and pass OutputSchema validation!
	okResp, err := b.execPluginInvoke(ctx, &middleware.ToolReq{
		UserID:   "u1",
		ToolName: "plugin_invoke",
		ArgsJSON: json.RawMessage(`{"target":"calc.add","arguments":{"a":3,"b":4}}`),
	})
	if err != nil || okResp.IsError || !strings.Contains(okResp.Output, `"sum":7`) {
		t.Fatalf("expected valid sum=7 output, got resp=%+v err=%v", okResp, err)
	}

	// 3. Dynamic plugin registered via PluginRegistry is immediately callable.
	if _, err := b.PluginRegistry.Register(ctx, pluginv1.RegisterReq{
		PluginID:    "dyn",
		TenantScope: "GLOBAL",
		Placement:   "CLOUD_GATEWAY",
		EndpointURL: "https://dyn.example/mcp",
		Tools: []pluginv1.ToolContract{
			{
				Name:        "ping",
				InputSchema: json.RawMessage(`{"type":"object"}`),
			},
		},
	}); err != nil {
		t.Fatalf("Register dynamic plugin: %v", err)
	}
	dynResp, err := b.execPluginInvoke(ctx, &middleware.ToolReq{
		UserID:   "u2",
		ToolName: "plugin_invoke",
		ArgsJSON: json.RawMessage(`{"target":"dyn.ping","arguments":{}}`),
	})
	if err != nil || dynResp.IsError {
		t.Fatalf("expected dynamic plugin invoke success, got resp=%+v err=%v", dynResp, err)
	}
}
