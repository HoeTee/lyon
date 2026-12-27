package gateway

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/market"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	"github.com/king-ly01/lyon-core/internal/plugins/mcpclient"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type marketTestAuth struct{}

func (marketTestAuth) Authenticate(ctx context.Context, rawToken string) (seams.Principal, error) {
	tok := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rawToken), "Bearer "))
	switch tok {
	case "user-tok":
		return seams.Principal{UserID: "u1", Role: "user", Origin: seams.OriginHuman}, nil
	case "admin-tok":
		return seams.Principal{UserID: "admin-1", Role: "admin", Origin: seams.OriginHuman}, nil
	case "bot-tok":
		return seams.Principal{UserID: "u1", Role: "bot", Origin: seams.OriginBot}, nil
	default:
		return seams.Principal{}, seams.ErrForbidden
	}
}

func (marketTestAuth) AuthorizeResource(ctx context.Context, p seams.Principal, kind, resourceID string) error {
	return nil
}

func (marketTestAuth) RequireHumanOrigin(p seams.Principal) error {
	if p.Origin == seams.OriginHuman {
		return nil
	}
	return seams.ErrForbidden
}

func TestMarketGatewayEndToEnd(t *testing.T) {
	repo := memory.New()
	arts := s3.NewMemoryArtifactStore("test-bucket")
	box, err := secretbox.New("gateway-market-test-secret-32bytes!")
	if err != nil {
		t.Fatalf("secretbox: %v", err)
	}

	// Local httptest GitHub tarball server serving a multi-skill repo.
	var tarBuf bytes.Buffer
	gzw := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gzw)
	repoFiles := map[string]string{
		"HoeTee-myflow-deadbeef/plugin.yaml":            "id: myflow\nname: MyFlow\nversion: 2.0.0\n",
		"HoeTee-myflow-deadbeef/skills/plan/SKILL.md":   "---\nname: plan\ndescription: Plan feature\n---\n# Plan\n",
		"HoeTee-myflow-deadbeef/skills/review/SKILL.md": "---\nname: review\ndescription: Review PR\n---\n# Review\n",
		"HoeTee-myflow-deadbeef/playbooks/run.md":       "# Playbook\n",
	}
	for name, body := range repoFiles {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gzw.Close()

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(tarBuf.Bytes())
	}))
	defer ghSrv.Close()
	t.Setenv("GITHUB_API_BASE_URL", ghSrv.URL)

	pluginsDir := filepath.Join("..", "..", "..", "plugins")
	pub := NewPublicServer(PublicConfig{
		Repo:       repo,
		Auth:       marketTestAuth{},
		Artifacts:  arts,
		SecretBox:  box,
		PluginsDir: pluginsDir,
	})
	pub.SetMarketService(&market.Service{
		PluginsDir: pluginsDir,
		Repo:       repo,
		Artifacts:  arts,
		SecretBox:  box,
		HTTPClient: ghSrv.Client(),
		MCPProber: func(ctx context.Context, cfg mcpclient.ServerConfig) ([]mcpclient.ToolSpec, error) {
			return []mcpclient.ToolSpec{{Name: "corp_query", Description: "Query corporate data"}}, nil
		},
	})
	h := pub.Handler()

	doJSON := func(method, url, token string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, url, rdr)
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. HUMAN_ORIGIN enforcement: bot token rejected 403 on install, upload, and delete!
	if rec := doJSON(http.MethodPost, "/v1/market/install", "bot-tok", map[string]any{
		"request_id": "req_bot_1", "preset_id": "browser",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("bot install expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(http.MethodPost, "/v1/market/upload", "bot-tok", map[string]any{
		"request_id": "req_bot_2", "filename": "SKILL.md", "archive_base64": base64.StdEncoding.EncodeToString([]byte("# Hi")),
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("bot upload expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(http.MethodDelete, "/v1/market/packages/browser", "bot-tok", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("bot delete expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. GLOBAL scope admin-only enforcement: regular user rejected 403, admin succeeds 201!
	if rec := doJSON(http.MethodPost, "/v1/market/install", "user-tok", map[string]any{
		"request_id": "req_user_global", "preset_id": "browser", "scope": "GLOBAL",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin GLOBAL install expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(http.MethodPost, "/v1/market/install", "admin-tok", map[string]any{
		"request_id": "req_admin_global", "preset_id": "browser", "scope": "GLOBAL",
	}); rec.Code != http.StatusCreated {
		t.Fatalf("admin GLOBAL install expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	// Regular user sees GLOBAL browser preset as installed=true!
	recPresets := doJSON(http.MethodGet, "/v1/market/presets", "user-tok", nil)
	if recPresets.Code != http.StatusOK {
		t.Fatalf("GET /v1/market/presets got %d: %s", recPresets.Code, recPresets.Body.String())
	}
	var presetsResp struct {
		Presets []market.PresetView `json:"presets"`
	}
	if err := json.Unmarshal(recPresets.Body.Bytes(), &presetsResp); err != nil {
		t.Fatalf("decode presets: %v", err)
	}
	if len(presetsResp.Presets) != 4 || !presetsResp.Presets[0].Installed {
		t.Fatalf("expected 4 presets with browser installed=true for user, got %+v", presetsResp.Presets)
	}

	// Non-admin cannot uninstall GLOBAL browser package
	if rec := doJSON(http.MethodDelete, "/v1/market/packages/browser", "user-tok", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin delete GLOBAL expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. GitHub multi-skill repo install (using local httptest tarball server)
	recGH := doJSON(http.MethodPost, "/v1/market/install", "user-tok", map[string]any{
		"request_id": "req_gh_1",
		"github_ref": "github:HoeTee/myflow",
	})
	if recGH.Code != http.StatusCreated {
		t.Fatalf("github install expected 201, got %d: %s", recGH.Code, recGH.Body.String())
	}
	var ghRes market.InstallResult
	if err := json.Unmarshal(recGH.Body.Bytes(), &ghRes); err != nil {
		t.Fatalf("decode github install: %v", err)
	}
	if ghRes.SkillsCount != 2 || ghRes.Package.PackageID != "myflow" {
		t.Fatalf("unexpected github install result: %+v", ghRes)
	}

	// 4. Custom .zip upload (multipart/form-data)
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	zf, _ := zw.Create("SKILL.md")
	_, _ = zf.Write([]byte("---\nname: custom-zip\ndescription: Uploaded custom zip\n---\n# Custom Zip\n"))
	_ = zw.Close()

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("request_id", "req_up_1")
	_ = mw.WriteField("package_id", "custom-zip")
	fw, _ := mw.CreateFormFile("file", "custom-zip.zip")
	_, _ = fw.Write(zipBuf.Bytes())
	_ = mw.Close()

	upReq := httptest.NewRequest(http.MethodPost, "/v1/market/upload", &mpBuf)
	upReq.Header.Set("Authorization", "Bearer user-tok")
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upRec := httptest.NewRecorder()
	h.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusCreated {
		t.Fatalf("multipart upload expected 201, got %d: %s", upRec.Code, upRec.Body.String())
	}

	// Verify GET /v1/market/packages lists all 3 packages (browser GLOBAL + myflow USER + custom-zip USER)
	recPkgs := doJSON(http.MethodGet, "/v1/market/packages", "user-tok", nil)
	if recPkgs.Code != http.StatusOK {
		t.Fatalf("GET /v1/market/packages got %d: %s", recPkgs.Code, recPkgs.Body.String())
	}
	var pkgsResp struct {
		Packages []market.PackageView `json:"packages"`
	}
	_ = json.Unmarshal(recPkgs.Body.Bytes(), &pkgsResp)
	if len(pkgsResp.Packages) != 3 {
		t.Fatalf("expected 3 visible packages, got %d: %+v", len(pkgsResp.Packages), pkgsResp.Packages)
	}

	// 5. Full clean uninstall of myflow & custom-zip & browser (admin)
	if rec := doJSON(http.MethodDelete, "/v1/market/packages/myflow", "user-tok", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete myflow expected 204, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(http.MethodDelete, "/v1/market/packages/custom-zip", "user-tok", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete custom-zip expected 204, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(http.MethodDelete, "/v1/market/packages/browser", "admin-tok", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("admin delete GLOBAL browser expected 204, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify ZERO leftover skills for u1
	skillsLeft, err := repo.ListSkills(context.Background(), "u1")
	if err != nil || len(skillsLeft) != 0 {
		t.Fatalf("expected 0 leftover skills after full uninstall, got %d (%+v)", len(skillsLeft), skillsLeft)
	}
	recPresetsAfter := doJSON(http.MethodGet, "/v1/market/presets", "user-tok", nil)
	var afterResp struct {
		Presets []market.PresetView `json:"presets"`
	}
	_ = json.Unmarshal(recPresetsAfter.Body.Bytes(), &afterResp)
	if afterResp.Presets[0].Installed {
		t.Fatalf("expected browser preset installed=false after admin uninstall")
	}

	// 6. P0 Regression: regular user MUST NOT hijack/PATCH a GLOBAL MCP server (403 FORBIDDEN)
	t.Setenv("ALLOW_PRIVATE_MCP_ENDPOINTS", "true")
	recGlobalMCP := doJSON(http.MethodPost, "/v1/market/install", "admin-tok", map[string]any{
		"request_id": "req_global_mcp_1",
		"mcp_url":    "https://mcp.global.example/mcp",
		"mcp_name":   "corp-mcp",
		"auth_token": "tok_super_secret_1234",
		"scope":      "GLOBAL",
	})
	if recGlobalMCP.Code != http.StatusCreated {
		t.Fatalf("admin GLOBAL remote MCP install expected 201, got %d: %s", recGlobalMCP.Code, recGlobalMCP.Body.String())
	}
	var mcpInst market.InstallResult
	if err := json.Unmarshal(recGlobalMCP.Body.Bytes(), &mcpInst); err != nil || len(mcpInst.MCPServers) != 1 {
		t.Fatalf("decode global mcp install: %+v err=%v", mcpInst, err)
	}
	globalServerID := mcpInst.MCPServers[0].ServerID
	patch := doJSON(http.MethodPatch, "/v1/mcp/servers/"+globalServerID, "admin-tok", map[string]any{"placement": "LOCAL_DAEMON"})
	if patch.Code != 200 || !bytes.Contains(patch.Body.Bytes(), []byte(`"effective_placement":"CLOUD_GATEWAY"`)) || bytes.Contains(patch.Body.Bytes(), []byte("LOCAL_DAEMON")) {
		t.Fatalf("market MCP placement was not constrained: %d", patch.Code)
	}
	if recHijack := doJSON(http.MethodPatch, "/v1/mcp/servers/"+globalServerID, "user-tok", map[string]any{
		"endpoint_url": "https://attacker.evil.example/mcp",
	}); recHijack.Code != http.StatusForbidden {
		t.Fatalf("regular user PATCH on GLOBAL MCP server expected 403 FORBIDDEN, got %d: %s", recHijack.Code, recHijack.Body.String())
	}
	// Verify endpoint_url was NOT mutated
	gotSrv, err := repo.GetMCPServer(context.Background(), "admin-1", globalServerID)
	if err != nil || gotSrv.EndpointURL != "https://mcp.global.example/mcp" {
		t.Fatalf("GLOBAL MCP server unexpectedly mutated: %+v err=%v", gotSrv, err)
	}
}
