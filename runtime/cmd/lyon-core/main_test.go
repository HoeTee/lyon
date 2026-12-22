package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/bootstrap"
	"github.com/king-ly01/lyon-core/internal/core"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/gateway"
	"github.com/king-ly01/lyon-core/internal/hands"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	authdefault "github.com/king-ly01/lyon-core/internal/plugins/auth/default"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/plugins/llm/openai"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/plugins/websearch"
)

// TestEndToEnd_ControlPlane_Brain_Daemon_ThinCLI exercises the full stack in-process:
// Control Plane (:8080/:8081/:9090/:9091) + Brain + ws-daemon (LOCAL mode) + lyonex thin CLI client.
func TestEndToEnd_ControlPlane_Brain_Daemon_ThinCLI(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	repo := memory.New()
	cache := rediscache.NewMemoryCache()
	artifacts := s3.NewMemoryArtifactStore("http://127.0.0.1:8080/artifacts")
	authProv := authdefault.New(authdefault.Config{
		JWTSecret: "e2e-secret",
		StaticKeys: map[string]authdefault.StaticKey{
			"user-key":  {UserID: "u1", Role: "user"},
			"admin-key": {UserID: "admin-1", Role: "admin"},
		},
		Repo: repo,
	})
	policyEng := core.NewPolicyEngine(repo, authProv)

	const testInternalTok = "e2e-internal-token"
	sbox, err := secretbox.New("e2e-test-credential-key")
	if err != nil {
		t.Fatalf("secretbox.New: %v", err)
	}
	cp := gateway.NewControlPlane(gateway.Config{
		PublicAddr:     "127.0.0.1:0",
		InternalAIAddr: "127.0.0.1:0",
		TunnelGRPCAddr: "127.0.0.1:0",
		RelayGRPCAddr:  "127.0.0.1:0",
		SelfRelayAddr:  "127.0.0.1:0",
		InternalToken:  testInternalTok,
		SecretBox:      sbox,
		Repo:           repo,
		Auth:           authProv,
		Cache:          cache,
		Artifacts:      artifacts,
		Models:         bootstrap.NewBuiltInMockModel("lyon-mock-1"),
		WebSearch:      websearch.NewService(websearch.Config{Provider: "mock"}),
		Policy:         policyEng,
		Audit:          repo,
	})
	if err := cp.Start(ctx); err != nil {
		t.Fatalf("start control plane: %v", err)
	}
	defer func() { _ = cp.Shutdown(context.Background()) }()

	// Brain talks ONLY to :8081 internal AI Gateway (zero LLM keys) & Hub
	internalURL := "http://" + cp.InternalAIAddr()
	brain := core.NewBrain(core.BrainConfig{
		NodeID:            "brain-e2e-1",
		PollInterval:      30 * time.Millisecond,
		InternalAIBaseURL: internalURL,
		InternalAIToken:   testInternalTok,
	}, core.BrainDeps{
		Repo:      repo,
		Cache:     cache,
		Model:     openai.NewGatewayClient(internalURL, testInternalTok),
		WebSearch: websearch.NewGatewayClient(internalURL, testInternalTok),
		ExecHost:  cp.Hub,
		Policy:    policyEng,
		Artifacts: artifacts,
		Audit:     repo,
	})
	if err := brain.Start(ctx); err != nil {
		t.Fatalf("start brain: %v", err)
	}
	defer func() { _ = brain.Shutdown(context.Background()) }()

	// Thin HTTP client (zero dependency on harness/cli) creates session & pairs local workspace
	baseURL := "http://" + cp.PublicAddr()
	doPost := func(path string, body any, dst any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatalf("new req %s: %v", path, err)
		}
		req.Header.Set("Authorization", "Bearer user-key")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			t.Fatalf("POST %s status=%d body=%s", path, resp.StatusCode, string(raw))
		}
		if dst != nil {
			if err := json.Unmarshal(raw, dst); err != nil {
				t.Fatalf("decode %s: %v (%s)", path, err, string(raw))
			}
		}
	}
	var sess struct {
		SessionID string `json:"session_id"`
		ThreadID  string `json:"thread_id"`
	}
	doPost("/v1/sessions", map[string]any{"execution_mode": "LOCAL"}, &sess)
	var pair struct {
		WorkspaceID string `json:"workspace_id"`
		PairToken   string `json:"pair_token"`
	}
	doPost("/v1/workspaces/local/pair", map[string]any{
		"session_id": sess.SessionID,
		"root_hint":  "demo",
		"os_arch":    "linux/amd64",
	}, &pair)

	// Start a real ws-daemon in LOCAL mode connected to Control Plane gRPC tunnel!
	wsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(wsDir, "hello.txt"), []byte("hello from local ws-daemon\n"), 0o644); err != nil {
		t.Fatalf("write hello.txt: %v", err)
	}
	daemon, err := hands.NewDaemon(hands.DaemonConfig{
		Mode:        "LOCAL",
		RootDir:     wsDir,
		TunnelAddr:  cp.TunnelGRPCAddr(),
		WorkspaceID: pair.WorkspaceID,
		PairToken:   pair.PairToken,
	})
	if err != nil {
		t.Fatalf("new ws-daemon: %v", err)
	}
	dCtx, dCancel := context.WithCancel(ctx)
	defer dCancel()
	go func() { _ = daemon.Run(dCtx) }()

	// Wait until daemon is connected in Hub
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ws, err := repo.GetWorkspace(ctx, "u1", pair.WorkspaceID); err == nil && ws != nil && ws.Status == "RUNNING" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	mainThreadID := sess.ThreadID
	// Submit a turn asking mock model to read hello.txt from LOCAL ws-daemon!
	var turnResp struct {
		TurnID string `json:"turn_id"`
	}
	doPost(fmt.Sprintf("/v1/threads/%s/turns", mainThreadID), map[string]any{
		"request_id": "req-e2e-1",
		"input":      "[READ] hello.txt",
	}, &turnResp)

	// Poll until turn reaches SUCCEEDED
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if turn, err := repo.GetTurn(ctx, turnResp.TurnID); err == nil && turn != nil && turn.Status == "SUCCEEDED" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	turn, err := repo.GetTurn(ctx, turnResp.TurnID)
	if err != nil || turn == nil || turn.Status != "SUCCEEDED" {
		t.Fatalf("expected turn %s to reach SUCCEEDED, got %+v err=%v", turnResp.TurnID, turn, err)
	}
	evts, err := repo.ListThreadEvents(ctx, mainThreadID, 0, true, 50)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	raw, _ := json.Marshal(evts)
	if !strings.Contains(string(raw), "hello from local ws-daemon") {
		t.Fatalf("expected assistant output to contain local file content; turn=%s events=%s", turnResp.TurnID, string(raw))
	}

	// Verify /healthz works
	resp, err := http.Get("http://" + cp.PublicAddr() + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "ok") {
		t.Fatalf("unexpected healthz: %d %s", resp.StatusCode, string(body))
	}
}
