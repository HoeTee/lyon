package gateway_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type recordingExecHost struct {
	seams.ExecHost
	mu     sync.Mutex
	frames []*handsv1.HostFrame
}

func (r *recordingExecHost) Call(_ context.Context, _ string, frame *handsv1.HostFrame) (*seams.DaemonResult, error) {
	r.mu.Lock()
	r.frames = append(r.frames, frame)
	r.mu.Unlock()
	return &seams.DaemonResult{ExitCode: 0, Status: "COMPLETED"}, nil
}

func (r *recordingExecHost) ProbeStep(_ context.Context, _, _ string) (*seams.StepProbeResult, error) {
	return &seams.StepProbeResult{Status: "COMPLETED"}, nil
}

func (r *recordingExecHost) Cancel(_ context.Context, _, _, _ string) error { return nil }

func TestPhase2_MultiRepoConnectionsGuardrailsAndPR(t *testing.T) {
	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer ghp_secret_pat_987654" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/user":
			w.Header().Set("X-OAuth-Scopes", "repo, read:user")
			_ = json.NewEncoder(w).Encode(map[string]any{"login": "HoeTee", "email": "hoetee@example.com"})
		case r.Method == http.MethodGet && r.URL.Path == "/user/repos":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"full_name": "HoeTee/lyon", "clone_url": "https://github.com/HoeTee/lyon.git", "default_branch": "main", "private": true},
				{"full_name": "HoeTee/docs", "clone_url": "https://github.com/HoeTee/docs.git", "default_branch": "main", "private": false},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/HoeTee/lyon/pulls":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "html_url": "https://github.com/HoeTee/lyon/pull/7", "state": "open"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ghAPI.Close()
	t.Setenv("GITHUB_API_BASE_URL", ghAPI.URL)

	env := newTestEnv(t)
	rec := &recordingExecHost{}
	env.cp.Public.SetExecHostForTest(rec)

	// 1. Create a CLOUD workspace
	ws := seams.Workspace{WorkspaceID: "ws_repo_1", UserID: "u_alice", ExecutionKind: "CLOUD", Provisioner: "k8s-pod", Status: "RUNNING", PolicyProfile: "default"}
	if err := env.repo.CreateWorkspace(t.Context(), ws); err != nil {
		t.Fatalf("create ws: %v", err)
	}

	// 2. Probe & save encrypted GitHub PAT (never leaked in response)
	resp, raw := doJSON(t, http.MethodPost, env.pubURL+"/v1/git/connections", env.humanToken, map[string]any{
		"provider": "github",
		"token":    "ghp_secret_pat_987654",
	})
	if resp.StatusCode != http.StatusCreated || strings.Contains(string(raw), "ghp_secret_pat_987654") {
		t.Fatalf("save git connection failed or leaked secret: %d %s", resp.StatusCode, raw)
	}
	var connResp struct {
		Connection struct {
			ConnID   string `json:"conn_id"`
			Username string `json:"username"`
		} `json:"connection"`
	}
	_ = json.Unmarshal(raw, &connResp)
	if connResp.Connection.Username != "HoeTee" {
		t.Fatalf("unexpected conn: %+v", connResp)
	}

	// 3. List remote repos via Control Plane
	resp, raw = doJSON(t, http.MethodGet, env.pubURL+"/v1/git/connections/"+connResp.Connection.ConnID+"/repos?q=lyon", env.humanToken, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"HoeTee/lyon"`) || strings.Contains(string(raw), `"HoeTee/docs"`) {
		t.Fatalf("remote repos query failed: %d %s", resp.StatusCode, raw)
	}

	// 4. Reject embedded credentials in repo URL
	resp, _ = doJSON(t, http.MethodPost, env.pubURL+"/v1/workspaces/ws_repo_1/repo/clone", env.humanToken, map[string]any{
		"repo": "https://user:pass@github.com/HoeTee/lyon.git",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for embedded credentials in repo_url, got %d", resp.StatusCode)
	}

	// 5. Clone 2 repos into the same workspace -> verify ephemeral header (not in argv!) and OS-level chmod write fence!
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/workspaces/ws_repo_1/repo/clone", env.humanToken, map[string]any{
		"repo": "HoeTee/lyon",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("clone repo 1 failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/workspaces/ws_repo_1/repo/clone", env.humanToken, map[string]any{
		"repo": "HoeTee/docs",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("clone repo 2 failed: %d %s", resp.StatusCode, raw)
	}

	sawChmodRO := false
	sawChmodRW := false
	sawEphemeralEnv := false
	rec.mu.Lock()
	for _, f := range rec.frames {
		if f.Exec == nil {
			continue
		}
		cmd := strings.Join(f.Exec.Argv, " ")
		if strings.Contains(cmd, "ghp_secret_pat_987654") {
			t.Fatalf("secret PAT leaked into argv: %s", cmd)
		}
		if f.Exec.EnvExtra["GIT_CONFIG_KEY_0"] == "http.extraHeader" {
			sawEphemeralEnv = true
		}
		if cmd == "chmod -R a-w repos/HoeTee--lyon" {
			sawChmodRO = true
		}
		if cmd == "chmod -R u+w repos/HoeTee--docs" {
			sawChmodRW = true
		}
	}
	rec.mu.Unlock()
	if !sawEphemeralEnv || !sawChmodRO || !sawChmodRW {
		t.Fatalf("missing multi-repo security guardrails: ephemeral=%v chmodRO=%v chmodRW=%v", sawEphemeralEnv, sawChmodRO, sawChmodRW)
	}

	// 6. Direct push to default branch 'main' MUST be blocked (409)
	resp, _ = doJSON(t, http.MethodPost, env.pubURL+"/v1/workspaces/ws_repo_1/repo/push", env.humanToken, map[string]any{
		"repo_id": "lyon",
		"branch":  "main",
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 blocking blind push to default branch, got %d", resp.StatusCode)
	}

	// 7. Push to working branch succeeds + Create PR via Control Plane returns PR URL
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/workspaces/ws_repo_1/repo/push", env.humanToken, map[string]any{
		"repo_id": "lyon",
		"branch":  "lyon/feat-auth",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"pushed":true`) {
		t.Fatalf("push working branch failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/workspaces/ws_repo_1/repo/pr", env.humanToken, map[string]any{
		"repo_id": "lyon",
		"title":   "Add multi-user auth",
		"head":    "lyon/feat-auth",
		"base":    "main",
	})
	if resp.StatusCode != http.StatusCreated || !strings.Contains(string(raw), `"https://github.com/HoeTee/lyon/pull/7"`) {
		t.Fatalf("create PR failed: %d %s", resp.StatusCode, raw)
	}
}
