package hands

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

func TestPR4_MCPSandboxPolicyResolution(t *testing.T) {
	origProbe := bwrapProbeFn
	t.Cleanup(func() { bwrapProbeFn = origProbe })

	t.Run("cloud mode prefers bwrap when available", func(t *testing.T) {
		t.Setenv("LYON_SANDBOX_WRAPPER", "")
		t.Setenv("LYON_MCP_SANDBOX_REQUIRED", "")
		bwrapProbeFn = func() bool { return true }

		cmd, err := resolveMCPSandboxCmd(ModeCloud, "")
		if err != nil || cmd != "bwrap" {
			t.Fatalf("expected (bwrap, nil), got (%q, %v)", cmd, err)
		}
	})

	t.Run("cloud mode fails closed when LYON_MCP_SANDBOX_REQUIRED=true and bwrap unavailable", func(t *testing.T) {
		t.Setenv("LYON_SANDBOX_WRAPPER", "")
		t.Setenv("LYON_MCP_SANDBOX_REQUIRED", "true")
		bwrapProbeFn = func() bool { return false }

		_, err := resolveMCPSandboxCmd(ModeCloud, "")
		if err == nil {
			t.Fatal("expected fail-closed error when LYON_MCP_SANDBOX_REQUIRED=true and bwrap unavailable")
		}
		he, ok := err.(*HandsError)
		if !ok || he.Code != CodeEACCES {
			t.Fatalf("expected HandsError(CodeEACCES), got %T %v", err, err)
		}
	})

	t.Run("local mode activates sandbox only when configured", func(t *testing.T) {
		t.Setenv("LYON_SANDBOX_WRAPPER", "")
		bwrapProbeFn = func() bool { return true }

		cmd, err := resolveMCPSandboxCmd(ModeLocal, "")
		if err != nil || cmd != "" {
			t.Fatalf("expected local mode without wrapper to return empty, got (%q, %v)", cmd, err)
		}

		t.Setenv("LYON_SANDBOX_WRAPPER", "/usr/bin/env")
		cmd, err = resolveMCPSandboxCmd(ModeLocal, "")
		if err != nil || cmd != "/usr/bin/env" {
			t.Fatalf("expected local mode with LYON_SANDBOX_WRAPPER to use it, got (%q, %v)", cmd, err)
		}
	})
}

func TestPR4_MCPStdioLaunchUsesSandboxWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell wrapper test skipped on Windows")
	}
	dir := t.TempDir()
	markerFile := filepath.Join(dir, "sandbox-invoked.marker")
	wrapperPath := filepath.Join(dir, "fake-sandbox.sh")
	wrapperScript := "#!/bin/sh\n" +
		"echo wrapped > " + markerFile + "\n" +
		"exec \"$@\"\n"
	if err := os.WriteFile(wrapperPath, []byte(wrapperScript), 0o755); err != nil {
		t.Fatalf("write wrapper: %v", err)
	}

	mcpScriptPath := filepath.Join(dir, "mock-mcp.sh")
	mcpScript := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*)
      printf '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"sb","version":"1"}}}\n'
      ;;
    *'"tools/list"'*)
      printf '{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"echo","description":"echo"}]}}\n'
      ;;
  esac
done
`
	if err := os.WriteFile(mcpScriptPath, []byte(mcpScript), 0o755); err != nil {
		t.Fatalf("write mock mcp: %v", err)
	}

	pool := NewMcpSessionPool(5 * time.Minute)
	defer func() { _ = pool.Close() }()
	pool.SetSandboxPolicy(ModeCloud, wrapperPath)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := pool.CallStdio(ctx, McpSessionKey{ServerName: "sb-test"}, McpServerConfig{
		Command: mcpScriptPath,
	}, dir, "tools/list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CallStdio through sandbox wrapper failed: %v", err)
	}
	if !strings.Contains(string(res), `"echo"`) {
		t.Fatalf("unexpected tools/list result: %s", string(res))
	}
	marker, err := os.ReadFile(markerFile)
	if err != nil || strings.TrimSpace(string(marker)) != "wrapped" {
		t.Fatalf("expected sandbox wrapper to execute and write marker, got %q err=%v", string(marker), err)
	}
}

func TestPR4_PackageDownloadSSRFAndTrustedHosts(t *testing.T) {
	ctx := context.Background()

	// 1. Untrusted private/loopback IPs are blocked.
	t.Setenv("LYON_ARTIFACT_TRUSTED_HOSTS", "")
	for _, blocked := range []string{
		"http://127.0.0.1:9000/pkg.tar.gz",
		"http://localhost:9000/pkg.tar.gz",
		"http://10.0.0.5:9000/pkg.tar.gz",
		"http://172.16.0.10:9000/pkg.tar.gz",
		"http://192.168.1.20:9000/pkg.tar.gz",
		"http://169.254.169.254/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://[fe80::1]/meta",
		"http://[::1]:9000/pkg.tar.gz",
		"file:///etc/passwd",
	} {
		if err := validatePackageDownloadURL(ctx, blocked); err == nil {
			t.Errorf("expected SSRF block for untrusted URL %q, got nil", blocked)
		}
	}

	// 2. Metadata IPs MUST remain unconditionally blocked even if explicitly put into LYON_ARTIFACT_TRUSTED_HOSTS!
	t.Setenv("LYON_ARTIFACT_TRUSTED_HOSTS", "169.254.169.254:80,169.254.169.254,[fd00:ec2::254]:80,fe80::1,100.100.100.200:80,metadata.google.internal:80")
	for _, metaURL := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://169.254.169.254:80/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://[fe80::1]/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
	} {
		if err := validatePackageDownloadURL(ctx, metaURL); err == nil {
			t.Errorf("expected metadata URL %q to be unconditionally blocked even when listed in LYON_ARTIFACT_TRUSTED_HOSTS", metaURL)
		}
	}

	// 3. Trusted in-cluster MinIO host IS allowed, while untrusted sibling private hosts stay blocked.
	archive, sha := makeTestTarGz(t, []struct {
		name     string
		body     string
		mode     int64
		typeflag byte
		linkname string
	}{
		{name: "SKILL.md", body: "# Trusted MinIO Skill"},
	})

	minioSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.tar.gz":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(archive)
		case "/redirect-meta":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		case "/redirect-private":
			http.Redirect(w, r, "http://10.0.0.5:9000/secret", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer minioSrv.Close()

	rootDir := t.TempDir()
	stateDir := t.TempDir()
	d, err := NewDaemon(DaemonConfig{WorkspaceID: "ws_ssrf", Mode: ModeCloud, RootDir: rootDir, StateDir: stateDir})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	defer d.Mcp().Close()

	// Without LYON_ARTIFACT_TRUSTED_HOSTS, loopback MinIO server is blocked!
	t.Setenv("LYON_ARTIFACT_TRUSTED_HOSTS", "")
	blockedResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 1,
		WorkspacePkg: &handsv1.WorkspacePkgReq{
			Op:            handsv1.WorkspacePkgOpInstall,
			PackageID:     "minio-pkg",
			Version:       "1.0.0",
			DownloadURL:   minioSrv.URL + "/ok.tar.gz",
			ArchiveFormat: "tar.gz",
			ChecksumSHA:   sha,
		},
	})
	if blockedResp.Error == nil || blockedResp.Error.Code != CodeEACCES {
		t.Fatalf("expected CodeEACCES for untrusted loopback MinIO URL, got %+v", blockedResp)
	}

	// With LYON_ARTIFACT_TRUSTED_HOSTS set to exact host:port, download succeeds!
	t.Setenv("LYON_ARTIFACT_TRUSTED_HOSTS", minioSrv.Listener.Addr().String())
	okResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 2,
		WorkspacePkg: &handsv1.WorkspacePkgReq{
			Op:            handsv1.WorkspacePkgOpInstall,
			PackageID:     "minio-pkg",
			Version:       "1.0.0",
			DownloadURL:   minioSrv.URL + "/ok.tar.gz",
			ArchiveFormat: "tar.gz",
			ChecksumSHA:   sha,
		},
	})
	if okResp.Error != nil || okResp.Result == nil || okResp.Result.Status != "COMPLETED" {
		t.Fatalf("expected trusted MinIO host download to succeed, got %+v", okResp)
	}

	// Redirect from trusted MinIO host to metadata IP MUST be blocked!
	redirMetaResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 3,
		WorkspacePkg: &handsv1.WorkspacePkgReq{
			Op:            handsv1.WorkspacePkgOpInstall,
			PackageID:     "redir-meta",
			Version:       "1.0.0",
			DownloadURL:   minioSrv.URL + "/redirect-meta",
			ArchiveFormat: "tar.gz",
			ChecksumSHA:   sha,
		},
	})
	if redirMetaResp.Error == nil {
		t.Fatalf("expected redirect to metadata IP to be blocked, got %+v", redirMetaResp)
	}

	// Redirect from trusted MinIO host to untrusted RFC1918 private IP MUST be blocked!
	redirPrivResp, _ := d.Dispatch(ctx, &handsv1.HostFrame{
		ReqID: 4,
		WorkspacePkg: &handsv1.WorkspacePkgReq{
			Op:            handsv1.WorkspacePkgOpInstall,
			PackageID:     "redir-priv",
			Version:       "1.0.0",
			DownloadURL:   minioSrv.URL + "/redirect-private",
			ArchiveFormat: "tar.gz",
			ChecksumSHA:   sha,
		},
	})
	if redirPrivResp.Error == nil {
		t.Fatalf("expected redirect to untrusted private IP to be blocked, got %+v", redirPrivResp)
	}
}
