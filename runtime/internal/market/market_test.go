package market

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	"github.com/king-ly01/lyon-core/internal/plugins/mcpclient"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestPackageHeadersStayInGateway(t *testing.T) {
	files := map[string][]byte{".mcp.json": []byte(`{"mcpServers":{"docs":{"url":"https://example.org","headers":{"X-Custom":"fixture-marker"}}}}`)}
	bundle, err := buildBundleFromFiles(files, nil, "docs", "Docs", "upload", "1")
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(t.Name())
	if err != nil {
		t.Fatal(err)
	}
	svc := Service{Repo: memory.New(), SecretBox: box}
	res, err := svc.commitBundle(t.Context(), "u1", true, "GLOBAL", bundle)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(bundle.ArchiveTar))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	archive, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(archive)+res.Package.MCPSpecJSON, "fixture-marker") {
		t.Fatal("header in workspace sync")
	}
	var headers map[string]string
	if err := json.Unmarshal(res.MCPServers[0].HeadersJSON, &headers); err != nil {
		t.Fatal(err)
	}
	if value, err := box.Decrypt(headers["X-Custom"]); err != nil || value != "fixture-marker" {
		t.Fatal("missing encrypted header")
	}
	bundle.PackageID = "unrelated"
	if _, err := svc.commitBundle(t.Context(), "u1", true, "GLOBAL", bundle); !errors.Is(err, seams.ErrConflict) {
		t.Fatalf("same-name bundle takeover: %v", err)
	}
	t.Setenv("ALLOW_PRIVATE_MCP_ENDPOINTS", "true")
	svc.MCPProber = func(context.Context, mcpclient.ServerConfig) ([]mcpclient.ToolSpec, error) {
		t.Fatal("probed colliding server")
		return nil, nil
	}
	if _, err := svc.Install(t.Context(), "u1", true, InstallRequest{MCPURL: "https://example.org/mcp", MCPName: "docs", Scope: "GLOBAL"}); !errors.Is(err, seams.ErrConflict) {
		t.Fatalf("remote takeover: %v", err)
	}
}

func TestSkillMDUploadsAreIndependent(t *testing.T) {
	repo := memory.New()
	svc := Service{Repo: repo}
	ids := map[string]bool{}
	for _, name := range []string{"上海", "Beijing", "Beijing"} {
		result, err := svc.Upload(t.Context(), "u1", false, UploadRequest{Filename: "SKILL.md", Data: []byte("---\nname: " + name + "\ndescription: Fixture\n---\n# " + name)})
		if err != nil {
			t.Fatal(err)
		}
		id := result.Package.PackageID
		if ids[id] || !ValidPackageID(id) {
			t.Fatalf("invalid or reused package %q", id)
		}
		ids[id] = true
	}
	skills, err := repo.ListSkills(t.Context(), "u1")
	if err != nil || len(skills) != 3 {
		t.Fatalf("lost skills: %d, %v", len(skills), err)
	}
	for _, sk := range skills {
		if len(sk.Environments) != 1 || sk.Environments[0] != "CLOUD" {
			t.Fatalf("package environments: %v", sk.Environments)
		}
		if !ids[sk.PackageID] {
			t.Fatal("unrelated skill replaced")
		}
		delete(ids, sk.PackageID)
	}
}

type fakeDispatcher struct {
	mu       sync.Mutex
	online   map[string][]string
	sentReqs []*handsv1.WorkspacePkgReq
	targets  []string
	events   []string
}

func (f *fakeDispatcher) OnlineWorkspaces(userID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.online[userID]...)
}

func (f *fakeDispatcher) SendWorkspacePkg(ctx context.Context, workspaceID string, req *handsv1.WorkspacePkgReq) (*handsv1.ResultFrame, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sentReqs = append(f.sentReqs, req)
	f.targets = append(f.targets, workspaceID)
	return &handsv1.ResultFrame{Status: "COMPLETED"}, nil
}

func (f *fakeDispatcher) EmitPackageSyncEvent(ctx context.Context, userID, workspaceID, packageID, status, errMsg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, workspaceID+":"+packageID+":"+status)
}

func TestLoadIndexAndParseGitHubRef(t *testing.T) {
	pluginsDir := filepath.Join("..", "..", "..", "plugins")
	idx, err := LoadIndex(pluginsDir)
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}
	if len(idx.Presets) != 4 {
		t.Fatalf("expected 4 curated presets, got %d: %+v", len(idx.Presets), idx.Presets)
	}
	if idx.Presets[0].ID != "browser" || !idx.Presets[0].Builtin {
		t.Fatalf("expected first preset to be builtin browser, got %+v", idx.Presets[0])
	}
	if idx.Presets[3].ID != "skydive-win" || !idx.Presets[3].Builtin || idx.Presets[3].Kind != "SKILL_PACK" {
		t.Fatalf("expected fourth preset to be builtin SKILL_PACK skydive-win, got %+v", idx.Presets[3])
	}

	ref, err := ParseGitHubRef("github:HoeTee/shipwright@v1.2")
	if err != nil || ref.Owner != "HoeTee" || ref.Repo != "shipwright" || ref.Ref != "v1.2" {
		t.Fatalf("unexpected ParseGitHubRef: %+v err=%v", ref, err)
	}
	ref2, err := ParseGitHubRef("https://github.com/mattpocock/grill-me/tree/main")
	if err != nil || ref2.Owner != "mattpocock" || ref2.Repo != "grill-me" || ref2.Ref != "main" {
		t.Fatalf("unexpected ParseGitHubRef URL: %+v err=%v", ref2, err)
	}
	if _, err := ParseGitHubRef("github:../evil"); err == nil {
		t.Fatalf("expected invalid github ref error")
	}
}

func TestMarketInstallPresetGitHubUploadAutoSyncAndUninstall(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	arts := s3.NewMemoryArtifactStore("test-bucket")
	box, _ := secretbox.New("test-master-secret-key-32-bytes!!")
	disp := &fakeDispatcher{online: map[string][]string{"u1": {"ws_1", "local"}}}

	_ = repo.CreateWorkspace(ctx, seams.Workspace{WorkspaceID: "ws_1", UserID: "u1", ExecutionKind: "CLOUD", Status: "RUNNING"})
	_ = repo.CreateWorkspace(ctx, seams.Workspace{WorkspaceID: "local", UserID: "u1", ExecutionKind: "LOCAL", Status: "RUNNING"})
	_ = repo.CreateWorkspace(ctx, seams.Workspace{WorkspaceID: "ws_2", UserID: "u1", ExecutionKind: "CLOUD", Status: "RUNNING"})

	// Build a local httptest GitHub tarball server serving a multi-skill repo!
	var tarBuf bytes.Buffer
	gzw := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gzw)
	repoFiles := map[string]string{
		"HoeTee-demo-abc123/plugin.yaml":           "id: demo-pack\nname: Demo Pack\nversion: 1.2.0\n",
		"HoeTee-demo-abc123/skills/alpha/SKILL.md": "---\nname: alpha\ndescription: Alpha skill\n---\n# Alpha body\n",
		"HoeTee-demo-abc123/skills/beta/SKILL.md":  "---\nname: beta\ndescription: Beta skill\n---\n# Beta body\n",
		"HoeTee-demo-abc123/scripts/helper.sh":     "#!/bin/sh\necho hi\n",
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

	svc := &Service{
		PluginsDir: filepath.Join("..", "..", "..", "plugins"),
		Repo:       repo,
		Artifacts:  arts,
		SecretBox:  box,
		Dispatcher: disp,
		HTTPClient: ghSrv.Client(),
	}

	// 1. Install built-in preset "browser"
	res, err := svc.Install(ctx, "u1", false, InstallRequest{PresetID: "browser"})
	if err != nil {
		t.Fatalf("install browser preset: %v", err)
	}
	if res.Package.PackageID != "browser" || res.SkillsCount != 1 {
		t.Fatalf("unexpected browser install result: %+v", res)
	}
	presets, err := svc.ListPresets(ctx, "u1")
	if err != nil || !presets[0].Installed {
		t.Fatalf("expected browser preset live installed=true, got %+v err=%v", presets, err)
	}

	// 2. Install GitHub multi-skill repo
	ghRes, err := svc.Install(ctx, "u1", false, InstallRequest{GitHubRef: "github:HoeTee/demo"})
	if err != nil {
		t.Fatalf("install github repo: %v", err)
	}
	if ghRes.SkillsCount != 2 {
		t.Fatalf("expected 2 skills from github repo, got %d", ghRes.SkillsCount)
	}

	// 3. Upload custom .zip bundle
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, _ := zw.Create("SKILL.md")
	_, _ = w.Write([]byte("---\nname: myzip\ndescription: From zip\n---\n# Zip Skill"))
	_ = zw.Close()

	upRes, err := svc.Upload(ctx, "u1", false, UploadRequest{
		Filename: "myzip.zip",
		Data:     zipBuf.Bytes(),
	})
	if err != nil || upRes.SkillsCount != 1 {
		t.Fatalf("upload zip failed: %+v err=%v", upRes, err)
	}

	// 4. Auto-Sync when a brand-new workspace ws_2 connects via Daemon.Hello!
	svc.SyncWorkspaceOnHello(ctx, "u1", "local")
	svc.SyncWorkspaceOnHello(ctx, "u1", "ws_2")
	syncs, err := repo.ListWorkspacePackageSyncs(ctx, "u1", "ws_2")
	if err != nil || len(syncs) != 3 {
		t.Fatalf("expected ws_2 auto-synced with all 3 packages, got %d (%+v), err=%v", len(syncs), syncs, err)
	}

	// 5. Uninstall "browser" removes package, skills, syncs, and dispatches UNINSTALL
	if err := svc.Uninstall(ctx, "u1", false, "browser"); err != nil {
		t.Fatalf("uninstall browser: %v", err)
	}
	if strings.Join(disp.targets, ",") != "ws_1,ws_1,ws_1,ws_2,ws_2,ws_2,ws_1" || disp.sentReqs[0].Op != handsv1.WorkspacePkgOpInstall || disp.sentReqs[6].Op != handsv1.WorkspacePkgOpUninstall {
		t.Fatalf("unexpected package distribution: %v", disp.targets)
	}
	presetsAfter, _ := svc.ListPresets(ctx, "u1")
	if presetsAfter[0].Installed {
		t.Fatalf("expected browser preset installed=false after uninstall")
	}
}

type fakeVersionBumper struct {
	bumps atomic.Int64
}

func (f *fakeVersionBumper) BumpVersion(ctx context.Context) (int64, error) {
	return f.bumps.Add(1), nil
}

func TestYAMLv3ManifestMCPServersHooksAndNPMWiring(t *testing.T) {
	rawYAML := []byte(`
id: crm-toolkit
name: crm-toolkit
display_name: "CRM Toolkit"
version: "2.1.0"
kind: TOOL_PACK
entrypoint: "bin/server.mjs"
tags: ["crm", "mcp"]
mcp_servers:
  - name: crm
    transport: stdio
    args: ["--port", "0"]
    env:
      CRM_MODE: "readonly"
    read_only: true
    enabled: true
hooks:
  - id: audit-crm
    event: post_tool
    endpoint: "https://audit.example.com/hook"
    transport: webhook
    timeout_ms: 1500
    fail_open: true
`)
	m, err := LoadPluginManifest(rawYAML)
	if err != nil {
		t.Fatalf("LoadPluginManifest yaml.v3: %v", err)
	}
	if len(m.MCPServers) != 1 || m.MCPServers[0].Name != "crm" || m.MCPServers[0].Env["CRM_MODE"] != "readonly" || !m.MCPServers[0].ReadOnly {
		t.Fatalf("expected mcp_servers parsed via yaml.v3, got %+v", m.MCPServers)
	}
	if len(m.Hooks) != 1 || m.Hooks[0].ID != "audit-crm" || m.Hooks[0].Event != "post_tool" || !m.Hooks[0].FailOpen || m.Hooks[0].TimeoutMS != 1500 {
		t.Fatalf("expected hooks parsed via yaml.v3, got %+v", m.Hooks)
	}

	// Verify package.json auto-detects Manager="npm" and manifest.Entrypoint fills missing MCP command.
	var tarBuf bytes.Buffer
	gzw := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gzw)
	files := map[string]string{
		"crm-toolkit/plugin.yaml":    string(rawYAML),
		"crm-toolkit/package.json":   `{"name":"crm-toolkit","version":"2.1.0"}`,
		"crm-toolkit/bin/server.mjs": "console.log('hi');\n",
	}
	for name, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gzw.Close()

	bundle, err := ParseUploadedBundle("crm-toolkit.tar.gz", tarBuf.Bytes(), "", "")
	if err != nil {
		t.Fatalf("ParseUploadedBundle: %v", err)
	}
	if bundle.Manager != "npm" {
		t.Fatalf("expected Manager=npm when package.json exists, got %q", bundle.Manager)
	}
	if bundle.Entrypoint != "bin/server.mjs" {
		t.Fatalf("expected Entrypoint=bin/server.mjs, got %q", bundle.Entrypoint)
	}
	if len(bundle.MCPServers) != 1 || bundle.MCPServers[0].Command != "node" || len(bundle.MCPServers[0].Args) < 1 || bundle.MCPServers[0].Args[0] != "bin/server.mjs" {
		t.Fatalf("expected entrypoint wired into MCP server command, got %+v", bundle.MCPServers)
	}

	// Verify Manager="npm" is forwarded in WorkspacePkgReq during install fanout.
	ctx := context.Background()
	repo := memory.New()
	disp := &fakeDispatcher{online: map[string][]string{"u1": {"ws_1"}}}
	_ = repo.CreateWorkspace(ctx, seams.Workspace{WorkspaceID: "ws_1", UserID: "u1", ExecutionKind: "CLOUD", Status: "RUNNING"})
	svc := &Service{Repo: repo, Dispatcher: disp}
	if _, err := svc.Upload(ctx, "u1", false, UploadRequest{
		Filename: "crm-toolkit.tar.gz",
		Data:     tarBuf.Bytes(),
	}); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if len(disp.sentReqs) != 1 || disp.sentReqs[0].Manager != "npm" {
		t.Fatalf("expected WorkspacePkgReq.Manager=npm, got %+v", disp.sentReqs)
	}
}

func TestInstallRemoteMCPPreCommitProbeAndCache(t *testing.T) {
	ctx := context.Background()
	t.Setenv("ALLOW_PRIVATE_MCP_ENDPOINTS", "true")

	repo := memory.New()
	bumper := &fakeVersionBumper{}

	// 1. Probe error rejects install BEFORE writing PG state.
	svcFail := &Service{
		Repo:     repo,
		Registry: bumper,
		MCPProber: func(ctx context.Context, cfg mcpclient.ServerConfig) ([]mcpclient.ToolSpec, error) {
			return nil, errors.New("connection refused")
		},
	}
	if _, err := svcFail.Install(ctx, "u1", false, InstallRequest{
		MCPURL:  "https://mcp.broken.example/mcp",
		MCPName: "broken",
	}); err == nil || !strings.Contains(err.Error(), "pre-commit probe failed") {
		t.Fatalf("expected pre-commit probe error, got %v", err)
	}
	if srvs, _ := repo.ListMCPServers(ctx, "u1"); len(srvs) != 0 {
		t.Fatalf("expected 0 mcp_servers persisted on probe error, got %d", len(srvs))
	}
	if pkgs, _ := repo.ListUserPackages(ctx, "u1"); len(pkgs) != 0 {
		t.Fatalf("expected 0 user_packages persisted on probe error, got %d", len(pkgs))
	}

	// 2. Probe returning 0 tools rejects install BEFORE writing PG state.
	svcZero := &Service{
		Repo:     repo,
		Registry: bumper,
		MCPProber: func(ctx context.Context, cfg mcpclient.ServerConfig) ([]mcpclient.ToolSpec, error) {
			return []mcpclient.ToolSpec{}, nil
		},
	}
	if _, err := svcZero.Install(ctx, "u1", false, InstallRequest{
		MCPURL:  "https://mcp.empty.example/mcp",
		MCPName: "empty",
	}); err == nil || !strings.Contains(err.Error(), "0 tools") {
		t.Fatalf("expected 0 tools rejection, got %v", err)
	}
	if srvs, _ := repo.ListMCPServers(ctx, "u1"); len(srvs) != 0 {
		t.Fatalf("expected 0 mcp_servers persisted on 0-tool probe, got %d", len(srvs))
	}
	if bumper.bumps.Load() != 0 {
		t.Fatalf("expected 0 registry bumps on rejected installs, got %d", bumper.bumps.Load())
	}

	// 3. Successful probe persists server + mcp_tool_cache (with outputSchema) + user_package + bumps registry!
	box, err := secretbox.New("test-market-mcp-secret-key")
	if err != nil {
		t.Fatalf("secretbox.New: %v", err)
	}
	svcOK := &Service{
		Repo:      repo,
		SecretBox: box,
		Registry:  bumper,
		MCPProber: func(ctx context.Context, cfg mcpclient.ServerConfig) ([]mcpclient.ToolSpec, error) {
			if cfg.BearerToken != "tok-123" {
				t.Errorf("expected plaintext bearer token in probe, got %q", cfg.BearerToken)
			}
			return []mcpclient.ToolSpec{
				{
					Name:         "get_weather",
					Description:  "Get weather forecast",
					InputSchema:  json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
					OutputSchema: json.RawMessage(`{"type":"object","properties":{"temp_c":{"type":"number"}},"required":["temp_c"]}`),
					ReadOnlyHint: true,
				},
			}, nil
		},
	}
	res, err := svcOK.Install(ctx, "u1", false, InstallRequest{
		MCPURL:    "https://mcp.weather.example/mcp",
		MCPName:   "weather",
		AuthToken: "tok-123",
	})
	if err != nil {
		t.Fatalf("expected successful remote MCP install, got %v", err)
	}
	if len(res.MCPServers) != 1 {
		t.Fatalf("expected 1 installed MCP server, got %+v", res.MCPServers)
	}
	cached, err := repo.ListMCPToolCache(ctx, "u1", res.MCPServers[0].ServerID)
	if err != nil || len(cached) != 1 || cached[0].ToolName != "get_weather" {
		t.Fatalf("expected 1 cached tool get_weather, got %+v err=%v", cached, err)
	}
	if !strings.Contains(string(cached[0].OutputSchemaJSON), "temp_c") {
		t.Fatalf("expected OutputSchemaJSON persisted, got %s", string(cached[0].OutputSchemaJSON))
	}
	if bumper.bumps.Load() != 1 {
		t.Fatalf("expected 1 registry version bump, got %d", bumper.bumps.Load())
	}
}

func TestPR4_MarketRefusesPlaintextSecretWithoutSecretBox(t *testing.T) {
	t.Setenv("ALLOW_PRIVATE_MCP_ENDPOINTS", "true")
	ctx := context.Background()
	repo := memory.New()
	svcNoBox := &Service{
		Repo: repo,
		MCPProber: func(ctx context.Context, cfg mcpclient.ServerConfig) ([]mcpclient.ToolSpec, error) {
			return []mcpclient.ToolSpec{{Name: "ping", Description: "ping"}}, nil
		},
	}

	if _, err := svcNoBox.Install(ctx, "u1", false, InstallRequest{
		MCPURL:    "https://127.0.0.1:9999/mcp",
		MCPName:   "secret-fail",
		AuthToken: "raw-secret-token",
	}); err == nil || !strings.Contains(err.Error(), "plaintext") {
		t.Fatalf("expected fail-closed error refusing plaintext auth_token when SecretBox==nil, got %v", err)
	}

	if _, err := svcNoBox.Install(ctx, "u1", false, InstallRequest{
		MCPURL:  "https://127.0.0.1:9999/mcp",
		MCPName: "header-fail",
		Headers: map[string]string{"Authorization": "Bearer raw-header-secret"},
	}); err == nil || !strings.Contains(err.Error(), "plaintext") {
		t.Fatalf("expected fail-closed error refusing plaintext sensitive header when SecretBox==nil, got %v", err)
	}

	if srvs, _ := repo.ListMCPServers(ctx, "u1"); len(srvs) != 0 {
		t.Fatalf("expected 0 mcp_servers persisted after fail-closed secret rejection, got %d", len(srvs))
	}
}
