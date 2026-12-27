package gateway_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestLegacyPackageSkillInventory(t *testing.T) {
	env := newTestEnv(t)
	sk, _, err := env.repo.UpsertSkill(t.Context(), seams.Skill{OwnerUserID: "u_alice", Name: "Notes", PackageID: "office", Environments: []string{"CLOUD", "LOCAL"}, Enabled: true}, "PERSON", "u_alice")
	if err != nil {
		t.Fatal(err)
	}
	resp, raw := doJSON(t, "GET", env.pubURL+"/v1/skills", env.humanToken, nil)
	if resp.StatusCode != 200 || !bytes.Contains(raw, []byte(`"environments":["CLOUD"]`)) {
		t.Fatalf("legacy package inventory: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, "POST", env.pubURL+"/v1/skills", env.humanToken, map[string]any{"skill_id": sk.SkillID, "name": sk.Name, "body_md": "updated", "environments": []string{"LOCAL"}})
	if resp.StatusCode != 201 || !bytes.Contains(raw, []byte(`"package_id":"office"`)) || !bytes.Contains(raw, []byte(`"environments":["CLOUD"]`)) {
		t.Fatalf("package edit lost placement: %d %s", resp.StatusCode, raw)
	}
}

func TestRegisteredSTDIORequiresCloud(t *testing.T) {
	env := newTestEnv(t)
	resp, raw := doJSON(t, "POST", env.pubURL+"/v1/mcp/servers", env.humanToken, map[string]any{"name": "docs", "transport": "STDIO", "placement": "LOCAL_DAEMON"})
	if resp.StatusCode != 201 || !bytes.Contains(raw, []byte(`"effective_placement":"CLOUD_WORKSPACE"`)) || bytes.Contains(raw, []byte("LOCAL_DAEMON")) {
		t.Fatalf("registered STDIO placement: %d %s", resp.StatusCode, raw)
	}
}

func TestGlobalMCPPublicInventory(t *testing.T) {
	env := newTestEnv(t)
	_, err := env.repo.UpsertMCPServer(t.Context(), seams.MCPServer{UserID: "u_admin", TenantScope: "GLOBAL", Name: "shared", Transport: "STREAMABLE_HTTP", HeadersJSON: json.RawMessage(`{"X-Private":"header-marker"}`), CommandJSON: json.RawMessage(`{"args":["arg-marker"]}`), EndpointURL: "https://example.org/url-marker", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{env.adminToken, env.humanToken} {
		resp, raw := doJSON(t, "GET", env.pubURL+"/v1/mcp/servers", token, nil)
		if resp.StatusCode != 200 || !bytes.Contains(raw, []byte(`"has_credentials":true`)) || bytes.Contains(raw, []byte("marker")) || bytes.Contains(raw, []byte("headers_json")) {
			t.Fatal("unsafe or missing GLOBAL inventory metadata")
		}
	}
}

func TestV7SkillsAndMCPRESTRoutes(t *testing.T) {
	env := newTestEnv(t)

	doReq := func(method, path string, body any) (int, []byte) {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			var buf bytes.Buffer
			_ = json.NewEncoder(&buf).Encode(body)
			rdr = &buf
		}
		req, err := http.NewRequest(method, env.pubURL+path, rdr)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+env.humanToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do request %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}

	// Create session -> get primary bot_id
	code, raw := doReq(http.MethodPost, "/v1/sessions", map[string]any{"execution_mode": "CLOUD"})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create session: %d %s", code, string(raw))
	}
	var sessResp struct {
		BotID string `json:"bot_id"`
	}
	_ = json.Unmarshal(raw, &sessResp)
	if sessResp.BotID == "" {
		t.Fatalf("missing bot_id in session resp: %s", string(raw))
	}

	// 1. POST /v1/skills (direct markdown body_md, rev 1)
	code, raw = doReq(http.MethodPost, "/v1/skills", map[string]any{
		"name":           "Code Audit",
		"request_id":     "01960000-0000-7000-8000-000000000001",
		"description":    "First version",
		"body_md":        "# V1\nCheck inputs.",
		"default_global": true,
	})
	if code != http.StatusCreated {
		t.Fatalf("POST /v1/skills v1: %d %s", code, string(raw))
	}
	var sk1 struct {
		SkillID  string `json:"skill_id"`
		Slug     string `json:"slug"`
		Revision int    `json:"revision"`
	}
	_ = json.Unmarshal(raw, &sk1)
	if sk1.SkillID == "" || sk1.Slug != "code-audit" || sk1.Revision != 1 {
		t.Fatalf("unexpected skill v1 resp: %+v", sk1)
	}

	// 2. Update skill (rev 2) then revert to rev 1
	code, raw = doReq(http.MethodPost, "/v1/skills", map[string]any{
		"skill_id":       sk1.SkillID,
		"name":           "Code Audit",
		"description":    "Second version",
		"body_md":        "# V2\nBroken edit.",
		"default_global": true,
	})
	if code != http.StatusCreated {
		t.Fatalf("POST /v1/skills v2: %d %s", code, string(raw))
	}
	code, raw = doReq(http.MethodGet, "/v1/skills/"+sk1.SkillID+"/revisions", nil)
	if code != http.StatusOK || !bytes.Contains(raw, []byte("Broken edit")) {
		t.Fatalf("GET revisions: %d %s", code, string(raw))
	}
	code, raw = doReq(http.MethodPost, "/v1/skills/"+sk1.SkillID+"/revert", map[string]any{"revision": 1})
	if code != http.StatusOK || !bytes.Contains(raw, []byte("Check inputs.")) {
		t.Fatalf("POST revert: %d %s", code, string(raw))
	}

	// 3. PUT /v1/bots/{bid}/skills/{sid} -> DISABLED
	code, raw = doReq(http.MethodPut, "/v1/bots/"+sessResp.BotID+"/skills/"+sk1.SkillID, map[string]any{"mode": "DISABLED"})
	if code != http.StatusOK || !bytes.Contains(raw, []byte("DISABLED")) {
		t.Fatalf("PUT bot skill binding: %d %s", code, string(raw))
	}

	// 4. POST /v1/mcp/servers (localhost -> auto LOCAL_DAEMON)
	code, raw = doReq(http.MethodPost, "/v1/mcp/servers", map[string]any{
		"name":         "local-db",
		"transport":    "STREAMABLE_HTTP",
		"endpoint_url": "http://127.0.0.1:9091/mcp",
		"skip_probe":   true,
	})
	if code != http.StatusCreated || !bytes.Contains(raw, []byte("LOCAL_DAEMON")) {
		t.Fatalf("POST /v1/mcp/servers localhost: %d %s", code, string(raw))
	}
	var mcpResp struct {
		Server struct {
			ServerID string `json:"server_id"`
		} `json:"server"`
	}
	_ = json.Unmarshal(raw, &mcpResp)

	// 5. PUT /v1/bots/{bid}/mcp/{sid} -> per-tool permissions
	code, raw = doReq(http.MethodPut, "/v1/bots/"+sessResp.BotID+"/mcp/"+mcpResp.Server.ServerID, map[string]any{
		"enabled":            true,
		"disabled_tools":     []string{"drop_table"},
		"placement_override": "LOCAL_DAEMON",
		"tool_permissions":   map[string]string{"query": "ALLOW", "migrate": "ASK"},
	})
	if code != http.StatusOK || !bytes.Contains(raw, []byte("drop_table")) {
		t.Fatalf("PUT bot mcp binding: %d %s", code, string(raw))
	}

	// 6. GET /v1/mcp/servers & DELETE /v1/mcp/servers/{sid}
	for _, want := range []string{`"query":"ALLOW"`, `"tool_permissions":{}`} {
		if want == `"tool_permissions":{}` {
			code, raw = doReq("PUT", "/v1/bots/"+sessResp.BotID+"/mcps/"+mcpResp.Server.ServerID, map[string]any{"tool_permissions": map[string]string{}})
			if code != 200 {
				t.Fatalf("clear: %d %s", code, raw)
			}
		}
		code, raw = doReq("GET", "/v1/bots/"+sessResp.BotID+"/bundles", nil)
		if code != 200 || !bytes.Contains(raw, []byte(want)) || !bytes.Contains(raw, []byte("drop_table")) || !bytes.Contains(raw, []byte(`"placement_override":"LOCAL_DAEMON"`)) {
			t.Fatalf("binding: %d %s", code, raw)
		}
	}
	code, raw = doReq(http.MethodGet, "/v1/mcp/servers", nil)
	if code != http.StatusOK || !bytes.Contains(raw, []byte("local-db")) {
		t.Fatalf("GET /v1/mcp/servers: %d %s", code, string(raw))
	}
	code, raw = doReq(http.MethodDelete, "/v1/mcp/servers/"+mcpResp.Server.ServerID, nil)
	if code != http.StatusNoContent {
		t.Fatalf("DELETE /v1/mcp/servers: %d %s", code, string(raw))
	}

	// 7. Public one-line installers (/install.sh & /install.ps1)
	for _, path := range []string{"/install.sh", "/install.ps1"} {
		resp, err := http.Get(env.pubURL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("ws-daemon")) {
			t.Fatalf("GET %s unexpected: %d %s", path, resp.StatusCode, string(body))
		}
	}
}
