package gateway_test

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/king-ly01/lyon-core/internal/gateway"
	"github.com/king-ly01/lyon-core/internal/market"
	"github.com/king-ly01/lyon-core/internal/plugins/mcpclient"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestMCPMarketErrorsAreSafe(t *testing.T) {
	t.Setenv("ALLOW_PRIVATE_MCP_ENDPOINTS", "true")
	e := newTestEnv(t)
	pub := gateway.NewPublicServer(gateway.PublicConfig{Repo: e.repo, Auth: e.auth})
	pub.SetMarketService(&market.Service{Repo: e.repo, MCPProber: func(context.Context, mcpclient.ServerConfig) ([]mcpclient.ToolSpec, error) {
		return nil, errors.New("HTTP 403 upstream-marker")
	}})
	srv := httptest.NewServer(pub.Handler())
	defer srv.Close()
	for _, tc := range []struct {
		key, value string
		status     int
		hint       string
	}{
		{"mcp_url", "https://example.org/path-marker/mcp?query-marker", 502, "HTTP 403"},
		{"mcp_servers_json", `{"mcpServers":{"local":{"command":"uvx","env":{"X":"env-marker"}}}}`, 400, "UNSUPPORTED_TRANSPORT"},
	} {
		resp, raw := doJSON(t, "POST", srv.URL+"/v1/market/install", e.humanToken, map[string]any{"request_id": "01960000-0000-7000-8000-000000000001", tc.key: tc.value})
		if resp.StatusCode != tc.status || bytes.Contains(raw, []byte("marker")) || !bytes.Contains(raw, []byte(tc.hint)) {
			t.Errorf("%s: unexpected or unsafe response (%d)", tc.key, resp.StatusCode)
		}
	}
}

func TestMCPBindingRequiresHumanBeforeLookup(t *testing.T) {
	e := newTestEnv(t)
	for _, route := range []string{"skills", "mcp", "mcps", "bundles"} {
		resp, _ := doJSON(t, "PUT", e.pubURL+"/v1/bots/missing/"+route+"/missing", e.botToken, map[string]any{})
		if resp.StatusCode != 403 {
			t.Errorf("%s: %d", route, resp.StatusCode)
		}
	}
}

func TestMCPServerReplacementContainment(t *testing.T) {
	e := newTestEnv(t)
	ctx := t.Context()
	shared, err := e.repo.UpsertMCPServer(ctx, seams.MCPServer{UserID: "u_admin", Name: "shared", TenantScope: "GLOBAL", Transport: "HTTP_SSE"})
	if err != nil {
		t.Fatal(err)
	}
	url := e.pubURL + "/v1/mcp/servers"
	resp, _ := doJSON(t, "POST", url, e.humanToken, map[string]any{"server_id": shared.ServerID, "name": "private", "transport": "HTTP_SSE", "endpoint_url": "https://example.org/a", "skip_probe": true})
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	own, err := e.repo.GetMCPServer(ctx, "u_alice", "private")
	if err != nil || own.ServerID == shared.ServerID {
		t.Fatal("client selected server ID")
	}
	own.HeadersJSON = []byte(`{"X-Private":"marker"}`)
	own.AuthEnc, own.AuthHint, own.OAuthEnc = "old", "hint", "oauth"
	if _, err = e.repo.UpsertMCPServer(ctx, *own); err != nil {
		t.Fatal(err)
	}
	if err = e.repo.ReplaceMCPToolCache(ctx, own.UserID, own.ServerID, []seams.MCPToolCacheEntry{{ToolName: "old"}}); err != nil {
		t.Fatal(err)
	}
	patch := func(body map[string]any) *seams.MCPServer {
		t.Helper()
		resp, _ := doJSON(t, "PATCH", url+"/"+own.ServerID, e.humanToken, body)
		if resp.StatusCode != 200 {
			t.Fatalf("patch: %d", resp.StatusCode)
		}
		got, err := e.repo.GetMCPServer(ctx, own.UserID, own.ServerID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	rotated := patch(map[string]any{"secret_ref": "v1:replacement"})
	if rotated.SecretRef != "v1:replacement" || rotated.AuthEnc != "" || rotated.AuthHint != "" || rotated.OAuthEnc != "" || len(rotated.HeadersJSON) == 0 {
		t.Error("new reference shadowed or headers lost")
	}
	moved := patch(map[string]any{"endpoint_url": "https://example.org/b", "secret_ref": "***"})
	if moved.SecretRef != "" || moved.AuthEnc != "" || moved.AuthHint != "" || moved.OAuthEnc != "" || len(moved.HeadersJSON) > 2 {
		t.Error("credentials followed URL change")
	}
	if tools, err := e.repo.ListMCPToolCache(ctx, own.UserID, own.ServerID); err != nil || len(tools) != 0 {
		t.Error("stale tool cache")
	}
	patch(map[string]any{"secret_ref": "v1:explicit"})
	if changed := patch(map[string]any{"transport": "STREAMABLE_HTTP"}); changed.SecretRef != "" || changed.Transport != "STREAMABLE_HTTP" {
		t.Fatal("credential followed a PATCH transport change")
	}
}
