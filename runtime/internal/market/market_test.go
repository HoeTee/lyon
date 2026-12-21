package market

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type fakeDispatcher struct {
	mu       sync.Mutex
	online   map[string][]string
	sentReqs []*handsv1.WorkspacePkgReq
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
	disp := &fakeDispatcher{online: map[string][]string{"u1": {"ws_1"}}}

	_ = repo.CreateWorkspace(ctx, seams.Workspace{WorkspaceID: "ws_1", UserID: "u1", ExecutionKind: "CLOUD", Status: "RUNNING"})
	_ = repo.CreateWorkspace(ctx, seams.Workspace{WorkspaceID: "ws_2", UserID: "u1", ExecutionKind: "LOCAL", Status: "RUNNING"})

	// Build a local httptest GitHub tarball server serving a multi-skill repo!
	var tarBuf bytes.Buffer
	gzw := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gzw)
	repoFiles := map[string]string{
		"HoeTee-demo-abc123/plugin.yaml":            "id: demo-pack\nname: Demo Pack\nversion: 1.2.0\n",
		"HoeTee-demo-abc123/skills/alpha/SKILL.md":  "---\nname: alpha\ndescription: Alpha skill\n---\n# Alpha body\n",
		"HoeTee-demo-abc123/skills/beta/SKILL.md":   "---\nname: beta\ndescription: Beta skill\n---\n# Beta body\n",
		"HoeTee-demo-abc123/scripts/helper.sh":      "#!/bin/sh\necho hi\n",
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
	svc.SyncWorkspaceOnHello(ctx, "u1", "ws_2")
	syncs, err := repo.ListWorkspacePackageSyncs(ctx, "u1", "ws_2")
	if err != nil || len(syncs) != 3 {
		t.Fatalf("expected ws_2 auto-synced with all 3 packages, got %d (%+v), err=%v", len(syncs), syncs, err)
	}

	// 5. Uninstall "browser" removes package, skills, syncs, and dispatches UNINSTALL
	if err := svc.Uninstall(ctx, "u1", false, "browser"); err != nil {
		t.Fatalf("uninstall browser: %v", err)
	}
	presetsAfter, _ := svc.ListPresets(ctx, "u1")
	if presetsAfter[0].Installed {
		t.Fatalf("expected browser preset installed=false after uninstall")
	}
}
