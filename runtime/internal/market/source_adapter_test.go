package market

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	"github.com/king-ly01/lyon-core/internal/plugins/mcpclient"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func buildTestTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("WriteHeader %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("Write %s: %v", name, err)
		}
	}
	_ = tw.Close()
	_ = gzw.Close()
	return buf.Bytes()
}

func assertMarketErrCode(t *testing.T, err error, wantCode string, wantStatus int) *MarketError {
	t.Helper()
	if err == nil {
		t.Fatalf("expected MarketError(%s), got nil", wantCode)
	}
	var me *MarketError
	if !errors.As(err, &me) {
		t.Fatalf("expected *MarketError(%s), got %T: %v", wantCode, err, err)
	}
	if me.Code != wantCode {
		t.Fatalf("MarketError.Code = %q, want %q (msg=%q)", me.Code, wantCode, me.Message)
	}
	if wantStatus > 0 && me.HTTPStatus != wantStatus {
		t.Fatalf("MarketError.HTTPStatus = %d, want %d (msg=%q)", me.HTTPStatus, wantStatus, me.Message)
	}
	return me
}

func TestParseSourceURLAndUnsupportedErrors(t *testing.T) {
	// Supported sources
	cases := []struct {
		raw        string
		hasMCPHint bool
		wantKind   SourceKind
		wantOwner  string
		wantRepo   string
		wantRef    string
		wantSub    string
		wantSkill  string
	}{
		{raw: "github:anthropics/skills@v1", wantKind: SourceGitHub, wantOwner: "anthropics", wantRepo: "skills", wantRef: "v1"},
		{raw: "https://github.com/anthropics/skills", wantKind: SourceGitHub, wantOwner: "anthropics", wantRepo: "skills"},
		{raw: "https://github.com/anthropics/skills/tree/main/skills/pdf", wantKind: SourceGitHub, wantOwner: "anthropics", wantRepo: "skills", wantRef: "main", wantSub: "skills/pdf"},
		{raw: "https://github.com/anthropics/skills/blob/main/skills/pdf/SKILL.md", wantKind: SourceGitHub, wantOwner: "anthropics", wantRepo: "skills", wantRef: "main", wantSub: "skills/pdf"},
		{raw: "https://skills.sh/anthropics/skills/pdf", wantKind: SourceGitHub, wantOwner: "anthropics", wantRepo: "skills", wantSkill: "pdf"},
		{raw: "https://skills.sh/anthropics/skills", wantKind: SourceGitHub, wantOwner: "anthropics", wantRepo: "skills"},
		{raw: "anthropics/skills@pdf", wantKind: SourceGitHub, wantOwner: "anthropics", wantRepo: "skills", wantSkill: "pdf"},
		{raw: "anthropics/skills", wantKind: SourceGitHub, wantOwner: "anthropics", wantRepo: "skills"},
		{raw: "https://raw.githubusercontent.com/anthropics/skills/main/skills/pdf/SKILL.md", wantKind: SourceRawSkillMD},
		{raw: "https://docs.example.org/agent/SKILL.md", wantKind: SourceRawSkillMD},
		{raw: "https://mcp.example.com/v1/sse", wantKind: SourceRemoteMCP},
		{raw: "https://api.example.com/mcp", wantKind: SourceRemoteMCP},
		{raw: "https://custom.example.com/endpoint", hasMCPHint: true, wantKind: SourceRemoteMCP},
	}

	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			got, err := ParseSourceURL(tc.raw, tc.hasMCPHint)
			if err != nil {
				t.Fatalf("ParseSourceURL(%q): %v", tc.raw, err)
			}
			if got.Kind != tc.wantKind {
				t.Fatalf("Kind = %q, want %q", got.Kind, tc.wantKind)
			}
			if tc.wantKind == SourceGitHub {
				if got.GitHub.Owner != tc.wantOwner || got.GitHub.Repo != tc.wantRepo ||
					got.GitHub.Ref != tc.wantRef || got.GitHub.Subpath != tc.wantSub ||
					got.GitHub.SkillFilter != tc.wantSkill {
					t.Fatalf("GitHubRef = %+v, want owner=%q repo=%q ref=%q sub=%q skill=%q",
						got.GitHub, tc.wantOwner, tc.wantRepo, tc.wantRef, tc.wantSub, tc.wantSkill)
				}
			}
		})
	}

	// Unsupported source formats must return UNSUPPORTED_SOURCE (400) with supported formats hint.
	badUnsupported := []string{
		"ftp://example.com/SKILL.md",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"https://example.com/about",
		"https://github.com/owner/repo/issues/42",
		"https://github.com/owner/repo/blob/main/README.md",
		"https://skills.sh/onlyowner",
		"example.com/not-a-github-owner",
		"just-a-random-word",
	}
	for _, raw := range badUnsupported {
		t.Run("unsupported/"+raw, func(t *testing.T) {
			_, err := ParseSourceURL(raw, false)
			me := assertMarketErrCode(t, err, ErrCodeUnsupportedSource, http.StatusBadRequest)
			if !strings.Contains(me.Message, "Supported formats:") {
				t.Fatalf("expected Supported formats hint in message, got %q", me.Message)
			}
		})
	}

	// Private/loopback literal hosts must return SSRF_BLOCKED (400).
	for _, raw := range []string{
		"http://127.0.0.1:8080/page",
		"http://169.254.169.254/latest/meta-data/",
		"http://localhost:9000/secret",
	} {
		t.Run("ssrf/"+raw, func(t *testing.T) {
			_, err := ParseSourceURL(raw, false)
			assertMarketErrCode(t, err, ErrCodeSSRFBlocked, http.StatusBadRequest)
		})
	}
}

func TestInstallOnlineSourcesAndStrictErrors(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	arts := s3.NewMemoryArtifactStore("test-bucket")
	box, _ := secretbox.New("test-source-adapter-key-32bytes!")

	multiSkillTar := buildTestTarGz(t, map[string]string{
		"acme-skills-main/skills/alpha/SKILL.md": "---\nname: alpha\ndescription: Alpha skill\n---\n# Alpha instructions\n",
		"acme-skills-main/skills/beta/SKILL.md":  "---\nname: beta\ndescription: Beta skill\n---\n# Beta instructions\n",
	})
	emptyRepoTar := buildTestTarGz(t, map[string]string{
		"acme-empty-main/README.md": "# Not a skill package\n",
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/skills/tarball", "/repos/acme/skills/tarball/main":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(multiSkillTar)
		case "/repos/acme/empty/tarball":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(emptyRepoTar)
		case "/raw/ok/SKILL.md":
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			_, _ = w.Write([]byte("---\nname: raw-linter\ndescription: Lints code\n---\n# Raw Linter\n"))
		case "/raw/html/SKILL.md":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Sign in to continue</body></html>"))
		case "/raw/missing/SKILL.md":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("not found"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("GITHUB_API_BASE_URL", srv.URL)
	t.Setenv("GITHUB_BASE_URL", srv.URL)

	svc := &Service{
		Repo:       repo,
		Artifacts:  arts,
		SecretBox:  box,
		HTTPClient: srv.Client(),
		MCPProber: func(ctx context.Context, cfg mcpclient.ServerConfig) ([]mcpclient.ToolSpec, error) {
			if strings.Contains(cfg.EndpointURL, "auth-fail") {
				return nil, errors.New("HTTP 401 Unauthorized upstream-marker")
			}
			return []mcpclient.ToolSpec{{Name: "search_docs", Description: "Search docs"}}, nil
		},
	}

	// 1. GitHub tree subpath installs ONLY alpha
	resTree, err := svc.Install(ctx, "u1", false, InstallRequest{
		SourceURL: "https://github.com/acme/skills/tree/main/skills/alpha",
	})
	if err != nil {
		t.Fatalf("install github tree subpath: %v", err)
	}
	if resTree.SkillsCount != 1 || resTree.Package.PackageID != "alpha" {
		t.Fatalf("expected 1 skill (alpha), got %+v", resTree)
	}

	// 2. GitHub blob SKILL.md installs ONLY beta
	resBlob, err := svc.Install(ctx, "u1", false, InstallRequest{
		SourceURL: "https://github.com/acme/skills/blob/main/skills/beta/SKILL.md",
	})
	if err != nil {
		t.Fatalf("install github blob SKILL.md: %v", err)
	}
	if resBlob.SkillsCount != 1 || resBlob.Package.PackageID != "beta" {
		t.Fatalf("expected 1 skill (beta), got %+v", resBlob)
	}

	// 3. skills.sh link installs ONLY alpha
	resSkillsSh, err := svc.Install(ctx, "u1", false, InstallRequest{
		SourceURL: "https://skills.sh/acme/skills/alpha",
	})
	if err != nil {
		t.Fatalf("install skills.sh: %v", err)
	}
	if resSkillsSh.SkillsCount != 1 || resSkillsSh.Package.PackageID != "alpha" {
		t.Fatalf("expected 1 skill from skills.sh, got %+v", resSkillsSh)
	}

	// 4. Shorthand owner/repo@beta installs ONLY beta
	resShort, err := svc.Install(ctx, "u1", false, InstallRequest{
		SourceURL: "acme/skills@beta",
	})
	if err != nil {
		t.Fatalf("install shorthand: %v", err)
	}
	if resShort.SkillsCount != 1 || resShort.Package.PackageID != "beta" {
		t.Fatalf("expected 1 skill from shorthand, got %+v", resShort)
	}

	// 5. Direct raw SKILL.md URL
	resRaw, err := svc.Install(ctx, "u1", false, InstallRequest{
		SourceURL: srv.URL + "/raw/ok/SKILL.md",
	})
	if err != nil {
		t.Fatalf("install raw SKILL.md: %v", err)
	}
	if resRaw.SkillsCount != 1 || resRaw.Package.PackageID != "raw-linter" {
		t.Fatalf("expected raw-linter skill, got %+v", resRaw)
	}

	// 6. Invalid package: raw SKILL.md returning HTML
	_, err = svc.Install(ctx, "u1", false, InstallRequest{SourceURL: srv.URL + "/raw/html/SKILL.md"})
	assertMarketErrCode(t, err, ErrCodeInvalidPackage, http.StatusBadRequest)

	// 7. Invalid package: raw SKILL.md returning 404
	_, err = svc.Install(ctx, "u1", false, InstallRequest{SourceURL: srv.URL + "/raw/missing/SKILL.md"})
	assertMarketErrCode(t, err, ErrCodeInvalidPackage, http.StatusBadRequest)

	// 8. Invalid package: GitHub subpath matches 0 skills
	_, err = svc.Install(ctx, "u1", false, InstallRequest{SourceURL: "https://github.com/acme/skills/tree/main/skills/nonexistent"})
	assertMarketErrCode(t, err, ErrCodeInvalidPackage, http.StatusBadRequest)

	// 9. Invalid package: skills.sh skill filter matches 0 skills
	_, err = svc.Install(ctx, "u1", false, InstallRequest{SourceURL: "https://skills.sh/acme/skills/does-not-exist"})
	assertMarketErrCode(t, err, ErrCodeInvalidPackage, http.StatusBadRequest)

	// 10. Invalid package: repo with no SKILL.md, plugin.yaml, or .mcp.json
	_, err = svc.Install(ctx, "u1", false, InstallRequest{SourceURL: "github:acme/empty"})
	assertMarketErrCode(t, err, ErrCodeInvalidPackage, http.StatusBadRequest)

	// 11. SSRF_BLOCKED on raw SKILL.md URL without test HTTPClient override
	svcProdSSRF := &Service{Repo: repo, SecretBox: box}
	_, err = svcProdSSRF.Install(ctx, "u1", false, InstallRequest{SourceURL: "http://127.0.0.1:9999/SKILL.md"})
	assertMarketErrCode(t, err, ErrCodeSSRFBlocked, http.StatusBadRequest)
	_, err = svcProdSSRF.Install(ctx, "u1", false, InstallRequest{MCPURL: "http://169.254.169.254/mcp"})
	assertMarketErrCode(t, err, ErrCodeSSRFBlocked, http.StatusBadRequest)

	// 12. Remote MCP via source_url + MCP_UNREACHABLE with 401 auth hint
	t.Setenv("ALLOW_PRIVATE_MCP_ENDPOINTS", "true")
	_, err = svc.Install(ctx, "u1", false, InstallRequest{
		SourceURL: "https://mcp.auth-fail.example/path-marker/mcp?query-marker",
	})
	meAuth := assertMarketErrCode(t, err, ErrCodeMCPUnreachable, http.StatusBadGateway)
	if strings.Contains(meAuth.Message, "marker") || strings.Contains(meAuth.Message, "auth-fail") {
		t.Fatal("remote probe disclosed request or upstream error")
	}
	if !strings.Contains(meAuth.Message, "401") || !strings.Contains(meAuth.Message, "Auth Token") {
		t.Fatalf("expected 401 Auth Token hint in MCP_UNREACHABLE, got %q", meAuth.Message)
	}

	resMCP, err := svc.Install(ctx, "u1", false, InstallRequest{
		SourceURL: "https://mcp.docs.example/mcp",
	})
	if err != nil || len(resMCP.MCPServers) != 1 {
		t.Fatalf("install remote MCP via source_url failed: %+v err=%v", resMCP, err)
	}

	// Reject the entire mixed import before even the first remote entry is saved.
	_, err = svc.Install(ctx, "u1", false, InstallRequest{
		MCPServersJSON: `{
			"mcpServers": {
				"remote-docs": {"url": "https://mcp.docs.example/sse", "transport": "sse"},
				"z-local-fs": {"command": "npx", "args": ["arg-marker"], "env":{"X":"env-marker"}}
			}
		}`,
	})
	assertMarketErrCode(t, err, ErrCodeUnsupportedTransport, http.StatusBadRequest)
	for _, name := range []string{"remote-docs", "z-local-fs"} {
		if _, err := repo.GetMCPServer(ctx, "u1", name); !errors.Is(err, seams.ErrNotFound) {
			t.Fatal("mixed import saved a server")
		}
		if _, err := repo.GetUserPackage(ctx, "u1", "mcp-"+name); !errors.Is(err, seams.ErrNotFound) {
			t.Fatal("mixed import saved a package")
		}
	}
	resJSON, err := svc.Install(ctx, "u1", false, InstallRequest{MCPServersJSON: `{"servers":{"remote-docs":{"url":"https://mcp.docs.example/sse","transport":"sse"}}}`})
	if err != nil || len(resJSON.MCPServers) != 1 || resJSON.MCPServers[0].Transport != "HTTP_SSE" {
		t.Fatalf("remote JSON import failed: %v", err)
	}

	// 14. Malformed / invalid mcp_servers_json
	for _, badJSON := range []string{
		`{not-json`,
		`{"mcpServers": {}}`,
		`{"mcpServers": {"empty-srv": {}}}`,
	} {
		_, err := svc.Install(ctx, "u1", false, InstallRequest{MCPServersJSON: badJSON})
		assertMarketErrCode(t, err, ErrCodeInvalidPackage, http.StatusBadRequest)
	}
}
