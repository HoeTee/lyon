package gateway_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/gateway"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	authdefault "github.com/king-ly01/lyon-core/internal/plugins/auth/default"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/plugins/llm/openai"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/plugins/websearch"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type fakeModelProvider struct {
	models []seams.ModelInfo
	chunks []seams.ModelChunk
	resp   *seams.ModelResp
}

func (f *fakeModelProvider) ListModels(ctx context.Context, userID string) ([]seams.ModelInfo, error) {
	return f.models, nil
}

func (f *fakeModelProvider) StreamChat(ctx context.Context, req seams.ModelReq, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
	for _, ch := range f.chunks {
		if onChunk != nil {
			if err := onChunk(ch); err != nil {
				return nil, err
			}
		}
	}
	if f.resp != nil {
		cp := *f.resp
		return &cp, nil
	}
	return &seams.ModelResp{Text: "ok"}, nil
}

type testEnv struct {
	repo       *memory.Store
	auth       *authdefault.Provider
	cache      *rediscache.MemoryCache
	artifacts  *s3.MemoryArtifactStore
	cp         *gateway.ControlPlane
	pubURL     string
	aiURL      string
	humanToken string
	adminToken string
	botToken   string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	return newTestEnvWithCloud(t, nil)
}

func newTestEnvWithCloud(t *testing.T, cloud seams.WorkspaceProvisioner) *testEnv {
	t.Helper()
	repo := memory.New()
	cache := rediscache.NewMemoryCache()
	artifacts := s3.NewMemoryArtifactStore("http://memory-s3.local/bucket")
	authProv := authdefault.New(authdefault.Config{
		JWTSecret: "test-secret-key-for-gateway-tests",
		Repo:      repo,
	})

	humanTok, err := authProv.IssueHumanToken("u_alice", "user", time.Hour)
	if err != nil {
		t.Fatalf("issue human token: %v", err)
	}
	adminTok, err := authProv.IssueHumanToken("u_admin", "admin", time.Hour)
	if err != nil {
		t.Fatalf("issue admin token: %v", err)
	}
	botTok, err := authProv.IssueBotToken("u_alice", "bot_peer_1", time.Hour)
	if err != nil {
		t.Fatalf("issue bot token: %v", err)
	}

	models := &fakeModelProvider{
		models: []seams.ModelInfo{
			{ID: "gpt-5.4", Provider: "openai", API: "responses"},
		},
		chunks: []seams.ModelChunk{
			{Kind: "thinking", Text: "planning..."},
			{Kind: "text", Text: "hello "},
			{Kind: "text", Text: "world"},
			{Kind: "usage", In: 120, Out: 15},
		},
		resp: &seams.ModelResp{
			Text:       "hello world",
			Thinking:   "planning...",
			TokensIn:   120,
			TokensOut:  15,
			CostMicros: 420,
		},
	}
	wsSvc := websearch.NewService(websearch.Config{
		Provider: "mock",
		MockHits: []seams.WebSearchHit{
			{Title: "Lyon Docs", URL: "https://example.com/lyon", Snippet: "Workspace agent runtime"},
		},
	})

	sbox, err := secretbox.New("test-gateway-credential-key")
	if err != nil {
		t.Fatalf("secretbox.New: %v", err)
	}
	cp := gateway.NewControlPlane(gateway.Config{
		PublicAddr:           "127.0.0.1:0",
		InternalAIAddr:       "127.0.0.1:0",
		TunnelGRPCAddr:       "127.0.0.1:0",
		RelayGRPCAddr:        "127.0.0.1:0",
		SelfRelayAddr:        "127.0.0.1:9091",
		TunnelEndpoint:       "grpcs://tunnel.test.local:9090",
		InternalToken:        "internal-secret-token",
		SecretBox:            sbox,
		SSEPollInterval:      15 * time.Millisecond,
		SSEKeepaliveInterval: 5 * time.Second,
		Repo:                 repo,
		Auth:                 authProv,
		Cache:                cache,
		Artifacts:            artifacts,
		Models:               models,
		WebSearch:            wsSvc,
		CloudProvisioner:     cloud,
	})
	if err := cp.Start(context.Background()); err != nil {
		t.Fatalf("start control plane: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = cp.Shutdown(ctx)
	})

	return &testEnv{
		repo:       repo,
		auth:       authProv,
		cache:      cache,
		artifacts:  artifacts,
		cp:         cp,
		pubURL:     "http://" + cp.PublicAddr(),
		aiURL:      "http://" + cp.InternalAIAddr(),
		humanToken: humanTok,
		adminToken: adminTok,
		botToken:   botTok,
	}
}

func doJSON(t *testing.T, method, url, token string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp, raw
}

func TestSessionCreateAndTurnIdempotency(t *testing.T) {
	env := newTestEnv(t)

	// 1. Healthz check (public)
	resp, raw := doJSON(t, http.MethodGet, env.pubURL+"/healthz", "", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"status":"ok"`) {
		t.Fatalf("unexpected healthz: %d %s", resp.StatusCode, raw)
	}

	// 2. Strict JSON decoding rejects unknown fields
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/sessions", env.humanToken, map[string]any{
		"unknown_field": true,
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown JSON field, got %d: %s", resp.StatusCode, raw)
	}
	var apiErr gateway.APIError
	if err := json.Unmarshal(raw, &apiErr); err != nil || apiErr.Code != "INVALID" || apiErr.TraceID == "" {
		t.Fatalf("expected unified APIError, got %+v (%s)", apiErr, raw)
	}

	// 3. Create Session with primary main bot & default LOCAL workspace
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/sessions", env.humanToken, map[string]any{
		"execution_kind":  "LOCAL",
		"local_root_hint": "~/projects/demo",
		"model":           "gpt-5.4",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session failed: %d %s", resp.StatusCode, raw)
	}
	var created struct {
		SessionID   string          `json:"session_id"`
		BotID       string          `json:"bot_id"`
		ThreadID    string          `json:"thread_id"`
		WorkspaceID string          `json:"workspace_id"`
		Bot         seams.Bot       `json:"bot"`
		Workspace   seams.Workspace `json:"workspace"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("decode session response: %v", err)
	}
	if created.SessionID == "" || created.BotID == "" || created.ThreadID == "" || created.WorkspaceID == "" {
		t.Fatalf("missing IDs in create session response: %+v", created)
	}
	if !created.Bot.IsPrimary || created.Bot.Slug != "main" {
		t.Fatalf("expected primary main bot, got %+v", created.Bot)
	}

	// Subscribe to brain ctrl doorbell to verify WAKE_UP publication.
	ownerNode := "brain-node-1"
	if err := env.cache.SetRoute(context.Background(), "rt:thread:owner:"+created.ThreadID, ownerNode, time.Minute); err != nil {
		t.Fatalf("set route: %v", err)
	}
	ctrlCh := make(chan seams.CtrlEnvelope, 4)
	subCtx, cancelSub := context.WithCancel(context.Background())
	defer cancelSub()
	go func() {
		_ = env.cache.SubscribeBrainCtrl(subCtx, ownerNode, func(e seams.CtrlEnvelope) {
			ctrlCh <- e
		})
	}()
	time.Sleep(25 * time.Millisecond)

	// 4. POST /v1/threads/{tid}/turns (initial submission -> 202 Accepted)
	turnURL := fmt.Sprintf("%s/v1/threads/%s/turns", env.pubURL, created.ThreadID)
	reqBody := map[string]any{
		"request_id":     "0194b8c1-7d2a-7000-8a11-000000000001",
		"input":          "run unit tests",
		"execution_hint": "AUTO",
	}
	resp, raw = doJSON(t, http.MethodPost, turnURL, env.humanToken, reqBody)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", resp.StatusCode, raw)
	}
	var turnReceipt1 struct {
		TurnID   string `json:"turn_id"`
		ThreadID string `json:"thread_id"`
		Status   string `json:"status"`
		Cursor   int64  `json:"cursor"`
	}
	if err := json.Unmarshal(raw, &turnReceipt1); err != nil || turnReceipt1.TurnID == "" || turnReceipt1.Status != "QUEUED" {
		t.Fatalf("unexpected turn receipt: %+v (%s)", turnReceipt1, raw)
	}
	if turn, err := env.repo.GetTurn(t.Context(), turnReceipt1.TurnID); err != nil || turn.ExecutionHint != "AUTO" {
		t.Fatalf("queued execution hint: %+v, %v", turn, err)
	}

	// Verify WAKE_UP doorbell was published.
	select {
	case envMsg := <-ctrlCh:
		if envMsg.Type != "WAKE_UP" || envMsg.ThreadID != created.ThreadID || envMsg.TurnID != turnReceipt1.TurnID {
			t.Fatalf("unexpected ctrl envelope: %+v", envMsg)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for WAKE_UP doorbell")
	}

	// 5. Idempotent replay (same request_id + same payload -> 202 with exact same turn_id)
	resp, raw = doJSON(t, http.MethodPost, turnURL, env.humanToken, reqBody)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 replay, got %d: %s", resp.StatusCode, raw)
	}
	var turnReceipt2 struct {
		TurnID string `json:"turn_id"`
	}
	_ = json.Unmarshal(raw, &turnReceipt2)
	if turnReceipt2.TurnID != turnReceipt1.TurnID {
		t.Fatalf("idempotent replay returned different turn_id: want %s got %s", turnReceipt1.TurnID, turnReceipt2.TurnID)
	}

	// 6. Conflicting payload with same request_id -> 409 CONFLICT
	conflictBody := map[string]any{
		"request_id":     "0194b8c1-7d2a-7000-8a11-000000000001",
		"input":          "DIFFERENT PAYLOAD",
		"execution_hint": "AUTO",
	}
	resp, raw = doJSON(t, http.MethodPost, turnURL, env.humanToken, conflictBody)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 CONFLICT for payload mismatch, got %d: %s", resp.StatusCode, raw)
	}

	// 7. Turn control expected_revision mismatch -> 409 CONFLICT
	ctrlURL := fmt.Sprintf("%s/v1/threads/%s/turns/%s/control", env.pubURL, created.ThreadID, turnReceipt1.TurnID)
	resp, raw = doJSON(t, http.MethodPost, ctrlURL, env.humanToken, map[string]any{
		"request_id":        "ctrl_rev_mismatch",
		"kind":              "PAUSE",
		"expected_revision": 999,
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on revision mismatch, got %d: %s", resp.StatusCode, raw)
	}

	// 8. LOCAL workspace snapshot -> 400 LOCAL_UNSUPPORTED
	snapURL := fmt.Sprintf("%s/v1/workspaces/%s/snapshots", env.pubURL, created.WorkspaceID)
	resp, raw = doJSON(t, http.MethodPost, snapURL, env.humanToken, map[string]any{})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "LOCAL_UNSUPPORTED") {
		t.Fatalf("expected 400 LOCAL_UNSUPPORTED, got %d: %s", resp.StatusCode, raw)
	}
}

func TestBotOriginForbiddenInvariantI6(t *testing.T) {
	env := newTestEnv(t)

	// Create session as human
	resp, raw := doJSON(t, http.MethodPost, env.pubURL+"/v1/sessions", env.humanToken, map[string]any{})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session failed: %d %s", resp.StatusCode, raw)
	}
	var created struct {
		SessionID string `json:"session_id"`
		BotID     string `json:"bot_id"`
		ThreadID  string `json:"thread_id"`
	}
	_ = json.Unmarshal(raw, &created)

	// Seed an OPEN inbox item and an UNKNOWN tool step
	item, err := env.repo.OpenUserInboxItem(context.Background(), seams.UserInboxItem{
		ItemID:    "inb_test_i6",
		UserID:    "u_alice",
		SessionID: created.SessionID,
		ThreadID:  created.ThreadID,
		BotID:     created.BotID,
		Kind:      "APPROVAL",
		DedupKey:  "approval:i6",
		Title:     "Approve git push",
	})
	if err != nil {
		t.Fatalf("open inbox item: %v", err)
	}
	if err := env.repo.CreateToolStep(context.Background(), nil, seams.ToolStep{
		StepID:   "st_unknown_i6",
		UserID:   "u_alice",
		ThreadID: created.ThreadID,
		TurnID:   "tn_i6",
		RunID:    "rn_i6",
		ToolName: "exec",
		Status:   "UNKNOWN",
	}); err != nil {
		t.Fatalf("create tool step: %v", err)
	}

	// 1. BOT_ORIGIN rejected with 403 on DELETE /v1/bots/{bid}
	resp, raw = doJSON(t, http.MethodDelete, fmt.Sprintf("%s/v1/bots/%s", env.pubURL, created.BotID), env.botToken, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for BOT_ORIGIN DELETE /v1/bots, got %d: %s", resp.StatusCode, raw)
	}

	// 2. BOT_ORIGIN rejected with 403 on POST /v1/inbox/{id}/resolve
	resp, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/v1/inbox/%s/resolve", env.pubURL, item.ItemID), env.botToken, map[string]any{
		"decision": "ALLOW_ONCE",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for BOT_ORIGIN POST /v1/inbox/resolve, got %d: %s", resp.StatusCode, raw)
	}

	// 3. BOT_ORIGIN rejected with 403 on POST /admin/threads/{tid}/steps/{sid}/reconcile
	recURL := fmt.Sprintf("%s/admin/threads/%s/steps/st_unknown_i6/reconcile", env.pubURL, created.ThreadID)
	resp, raw = doJSON(t, http.MethodPost, recURL, env.botToken, map[string]any{
		"outcome":  "COMPLETED",
		"evidence": "bot tried to reconcile",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for BOT_ORIGIN admin reconcile, got %d: %s", resp.StatusCode, raw)
	}

	// 4. Normal HUMAN_ORIGIN (non-admin) also rejected with 403 on admin reconcile
	resp, raw = doJSON(t, http.MethodPost, recURL, env.humanToken, map[string]any{
		"outcome":  "COMPLETED",
		"evidence": "normal user tried to reconcile",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin user on admin reconcile, got %d: %s", resp.StatusCode, raw)
	}
}

func TestDeleteBotQuarantineAndAdminReconcileInvariantI8(t *testing.T) {
	env := newTestEnv(t)

	// Create session and a peer bot
	resp, raw := doJSON(t, http.MethodPost, env.pubURL+"/v1/sessions", env.humanToken, map[string]any{})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session: %d %s", resp.StatusCode, raw)
	}
	var sessResp struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(raw, &sessResp)

	resp, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/v1/sessions/%s/bots", env.pubURL, sessResp.SessionID), env.humanToken, map[string]any{
		"slug":  "db-migrator",
		"model": "gpt-5.4",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create peer bot: %d %s", resp.StatusCode, raw)
	}
	var peerBot seams.Bot
	_ = json.Unmarshal(raw, &peerBot)

	// Seed an unsettled UNKNOWN step on peerBot's thread
	if err := env.repo.CreateToolStep(context.Background(), nil, seams.ToolStep{
		StepID:   "st_unsettled_1",
		UserID:   "u_alice",
		ThreadID: peerBot.ThreadID,
		TurnID:   "tn_mig_1",
		RunID:    "rn_mig_1",
		ToolName: "exec",
		Status:   "UNKNOWN",
	}); err != nil {
		t.Fatalf("create unknown tool step: %v", err)
	}

	// DELETE /v1/bots/{bid} as HUMAN_ORIGIN -> must quarantine in QUARANTINED_UNKNOWN!
	resp, raw = doJSON(t, http.MethodDelete, fmt.Sprintf("%s/v1/bots/%s", env.pubURL, peerBot.BotID), env.humanToken, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("delete bot failed: %d %s", resp.StatusCode, raw)
	}
	var delResp struct {
		LifecycleStatus string `json:"lifecycle_status"`
		UnknownSteps    int    `json:"unknown_steps"`
		Unresolved      int    `json:"unresolved_count"`
	}
	_ = json.Unmarshal(raw, &delResp)
	if delResp.LifecycleStatus != "QUARANTINED_UNKNOWN" || delResp.UnknownSteps != 1 || delResp.Unresolved != 1 {
		t.Fatalf("expected QUARANTINED_UNKNOWN with 1 unknown step, got %+v (%s)", delResp, raw)
	}

	// Verify bot & thread are quarantined in repository
	gotBot, err := env.repo.GetBot(context.Background(), "u_alice", peerBot.BotID)
	if err != nil || gotBot.LifecycleStatus != "QUARANTINED_UNKNOWN" {
		t.Fatalf("expected persisted QUARANTINED_UNKNOWN, got %+v err=%v", gotBot, err)
	}

	// Admin reconciles the UNKNOWN step -> unlocks and transitions QUARANTINED_UNKNOWN -> ARCHIVING -> REMOVED!
	recURL := fmt.Sprintf("%s/admin/threads/%s/steps/st_unsettled_1/reconcile", env.pubURL, peerBot.ThreadID)
	resp, raw = doJSON(t, http.MethodPost, recURL, env.adminToken, map[string]any{
		"outcome":        "COMPLETED",
		"evidence":       "verified migration committed in db_migrations table",
		"result_summary": "migration applied cleanly",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin reconcile failed: %d %s", resp.StatusCode, raw)
	}
	var recResp struct {
		RemainingUnknown int    `json:"remaining_unknown"`
		LifecycleStatus  string `json:"lifecycle_status"`
	}
	_ = json.Unmarshal(raw, &recResp)
	if recResp.RemainingUnknown != 0 || recResp.LifecycleStatus != "REMOVED" {
		t.Fatalf("expected remaining_unknown=0 and lifecycle_status=REMOVED, got %+v (%s)", recResp, raw)
	}

	gotBot, err = env.repo.GetBot(context.Background(), "u_alice", peerBot.BotID)
	if err != nil || gotBot.LifecycleStatus != "REMOVED" {
		t.Fatalf("expected persisted REMOVED, got %+v err=%v", gotBot, err)
	}
	gotThread, err := env.repo.GetThread(context.Background(), peerBot.ThreadID)
	if err != nil || gotThread.LifecycleStatus != "REMOVED" {
		t.Fatalf("expected thread REMOVED, got %+v err=%v", gotThread, err)
	}
}

type sseFrame struct {
	ID    string
	Event string
	Data  string
}

func readSSEFrames(ctx context.Context, url, token, lastEventID string, wantCount int) ([]sseFrame, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("SSE HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var frames []sseFrame
	var cur sseFrame
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if cur.Event != "" || cur.Data != "" || cur.ID != "" {
				frames = append(frames, cur)
				cur = sseFrame{}
				if len(frames) >= wantCount {
					return frames, nil
				}
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "id:") {
			cur.ID = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		} else if strings.HasPrefix(line, "event:") {
			cur.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			cur.Data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
	return frames, scanner.Err()
}

func TestDualPlaneSSEAndLastEventIDResume(t *testing.T) {
	env := newTestEnv(t)

	// Create session (produces feed_seq=1: session.created)
	resp, raw := doJSON(t, http.MethodPost, env.pubURL+"/v1/sessions", env.humanToken, map[string]any{})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session: %d %s", resp.StatusCode, raw)
	}
	var sessResp struct {
		SessionID string `json:"session_id"`
		ThreadID  string `json:"thread_id"`
	}
	_ = json.Unmarshal(raw, &sessResp)

	// Append two more session feed events (feed_seq=2 and feed_seq=3)
	if _, err := env.repo.AppendSessionFeed(context.Background(), "u_alice", sessResp.SessionID, "bot.created", json.RawMessage(`{"slug":"reviewer"}`)); err != nil {
		t.Fatalf("append feed 2: %v", err)
	}
	if _, err := env.repo.AppendSessionFeed(context.Background(), "u_alice", sessResp.SessionID, "swarm.updated", json.RawMessage(`{"running":2}`)); err != nil {
		t.Fatalf("append feed 3: %v", err)
	}

	// Plane 1 SSE with Last-Event-ID: 1 should skip seq 1 and stream seq 2 & 3!
	ctx1, cancel1 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel1()
	p1Frames, err := readSSEFrames(ctx1, fmt.Sprintf("%s/v1/sessions/%s/events", env.pubURL, sessResp.SessionID), env.humanToken, "1", 2)
	if err != nil {
		t.Fatalf("plane 1 SSE failed: %v", err)
	}
	if len(p1Frames) != 2 {
		t.Fatalf("expected 2 resumed session_feed frames, got %d: %+v", len(p1Frames), p1Frames)
	}
	if p1Frames[0].ID != "2" || p1Frames[0].Event != "session_feed" || !strings.Contains(p1Frames[0].Data, "bot.created") {
		t.Fatalf("unexpected frame 0: %+v", p1Frames[0])
	}
	if p1Frames[1].ID != "3" || p1Frames[1].Event != "session_feed" || !strings.Contains(p1Frames[1].Data, "swarm.updated") {
		t.Fatalf("unexpected frame 1: %+v", p1Frames[1])
	}

	// Plane 2 SSE: seed 1 durable event, then stream 1 live delta + 1 live durable event
	if _, err := env.repo.AppendThreadEvent(context.Background(), nil, seams.ThreadEvent{
		ThreadID: sessResp.ThreadID,
		UserID:   "u_alice",
		TurnID:   "tn_1",
		Kind:     "turn.started",
		Status:   "COMMITTED",
		Payload:  json.RawMessage(`{"step":1}`),
	}); err != nil {
		t.Fatalf("append thread event 1: %v", err)
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel2()
	var wg sync.WaitGroup
	var p2Frames []sseFrame
	var p2Err error
	wg.Add(1)
	go func() {
		defer wg.Done()
		p2Frames, p2Err = readSSEFrames(ctx2, fmt.Sprintf("%s/v1/threads/%s/events?cursor=0", env.pubURL, sessResp.ThreadID), env.humanToken, "", 3)
	}()

	// Give SSE stream a moment to attach, then push a live Redis delta and a second durable event
	time.Sleep(40 * time.Millisecond)
	if _, err := env.cache.AppendDeltaStream(context.Background(), sessResp.ThreadID, []byte(`{"turn_id":"tn_1","kind":"assistant.text.delta","text":"streaming token"}`)); err != nil {
		t.Fatalf("append delta: %v", err)
	}
	if _, err := env.repo.AppendThreadEvent(context.Background(), nil, seams.ThreadEvent{
		ThreadID: sessResp.ThreadID,
		UserID:   "u_alice",
		TurnID:   "tn_1",
		Kind:     "turn.completed",
		Status:   "COMMITTED",
		Payload:  json.RawMessage(`{"ok":true}`),
	}); err != nil {
		t.Fatalf("append thread event 2: %v", err)
	}
	wg.Wait()
	if p2Err != nil {
		t.Fatalf("plane 2 SSE failed: %v", p2Err)
	}
	if len(p2Frames) != 3 {
		t.Fatalf("expected 3 plane-2 frames, got %d: %+v", len(p2Frames), p2Frames)
	}
	var sawDurable1, sawDurable2, sawDelta bool
	for _, f := range p2Frames {
		if f.Event == "durable" && f.ID == "1" {
			sawDurable1 = true
		}
		if f.Event == "durable" && f.ID == "2" {
			sawDurable2 = true
		}
		if f.Event == "delta" && strings.Contains(f.Data, "streaming token") {
			sawDelta = true
		}
	}
	if !sawDurable1 || !sawDurable2 || !sawDelta {
		t.Fatalf("missing expected plane-2 events (d1=%v d2=%v delta=%v): %+v", sawDurable1, sawDurable2, sawDelta, p2Frames)
	}

	// Plane 2 SSE with cursor ahead of ledger -> emits resync event
	ctx3, cancel3 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel3()
	resyncFrames, err := readSSEFrames(ctx3, fmt.Sprintf("%s/v1/threads/%s/events?cursor=999", env.pubURL, sessResp.ThreadID), env.humanToken, "", 1)
	if err != nil {
		t.Fatalf("resync SSE failed: %v", err)
	}
	if len(resyncFrames) != 1 || resyncFrames[0].Event != "resync" || !strings.Contains(resyncFrames[0].Data, "CURSOR_EXPIRED") {
		t.Fatalf("expected resync event, got %+v", resyncFrames)
	}
}

func TestInternalAIGatewayRoundTripAndSSRF403(t *testing.T) {
	env := newTestEnv(t)

	// 1. Real openai.NewGatewayClient against :8081
	llmClient := openai.NewGatewayClient(env.aiURL, "internal-secret-token")
	models, err := llmClient.ListModels(context.Background(), "u_alice")
	if err != nil {
		t.Fatalf("gateway ListModels failed: %v", err)
	}
	if len(models) != 1 || models[0].ID != "gpt-5.4" {
		t.Fatalf("unexpected models: %+v", models)
	}

	var gotChunks []seams.ModelChunk
	chatResp, err := llmClient.StreamChat(context.Background(), seams.ModelReq{
		UserID:   "u_alice",
		ThreadID: "th_llm_1",
		Model:    "gpt-5.4",
		Messages: []seams.ChatMessage{{Role: "user", Content: "say hello"}},
	}, func(c seams.ModelChunk) error {
		gotChunks = append(gotChunks, c)
		return nil
	})
	if err != nil {
		t.Fatalf("gateway StreamChat failed: %v", err)
	}
	if chatResp.Text != "hello world" || chatResp.Thinking != "planning..." || chatResp.TokensIn != 120 || chatResp.TokensOut != 15 {
		t.Fatalf("unexpected chatResp: %+v", chatResp)
	}
	if len(gotChunks) != 4 {
		t.Fatalf("expected 4 streamed chunks, got %d: %+v", len(gotChunks), gotChunks)
	}

	// Verify wrong internal token is rejected
	badClient := openai.NewGatewayClient(env.aiURL, "wrong-token")
	if _, err := badClient.ListModels(context.Background(), "u_alice"); err == nil {
		t.Fatalf("expected unauthorized error for wrong internal token")
	}

	// 2. Real websearch.NewGatewayClient against :8081
	wsClient := websearch.NewGatewayClient(env.aiURL, "internal-secret-token")
	hits, err := wsClient.Search(context.Background(), seams.WebSearchReq{Query: "lyon runtime", MaxResults: 3})
	if err != nil {
		t.Fatalf("gateway web search failed: %v", err)
	}
	if len(hits) != 1 || hits[0].Title != "Lyon Docs" {
		t.Fatalf("unexpected search hits: %+v", hits)
	}

	// 3. SSRF protection on metadata IP -> 403 -> seams.ErrForbidden propagated!
	_, err = wsClient.FetchClean(context.Background(), "http://169.254.169.254/latest/meta-data/", 4096)
	if !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("expected seams.ErrForbidden on SSRF metadata IP, got: %v", err)
	}
}

func TestLocalPairAndDaemonCallbackUpdatesWorkspaceStatus(t *testing.T) {
	env := newTestEnv(t)

	// 1. Create session with LOCAL workspace (starts OFFLINE)
	resp, raw := doJSON(t, http.MethodPost, env.pubURL+"/v1/sessions", env.humanToken, map[string]any{
		"execution_kind": "LOCAL",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session: %d %s", resp.StatusCode, raw)
	}
	var created struct {
		SessionID   string `json:"session_id"`
		WorkspaceID string `json:"workspace_id"`
	}
	_ = json.Unmarshal(raw, &created)

	wsBefore, err := env.repo.GetWorkspace(context.Background(), "u_alice", created.WorkspaceID)
	if err != nil || wsBefore.Status != "OFFLINE" {
		t.Fatalf("expected initial LOCAL workspace OFFLINE, got %+v err=%v", wsBefore, err)
	}

	// 2. POST /v1/workspaces/local/pair
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/workspaces/local/pair", env.humanToken, map[string]any{
		"session_id": created.SessionID,
		"root_hint":  "~/repo",
		"os_arch":    "linux/amd64",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pair local failed: %d %s", resp.StatusCode, raw)
	}
	var pairResp struct {
		WorkspaceID      string `json:"workspace_id"`
		TunnelEndpoint   string `json:"tunnel_endpoint"`
		PairToken        string `json:"pair_token"`
		ExpiresInSeconds int    `json:"expires_in_seconds"`
	}
	if err := json.Unmarshal(raw, &pairResp); err != nil {
		t.Fatalf("decode pair response: %v", err)
	}
	if pairResp.WorkspaceID != created.WorkspaceID || pairResp.PairToken == "" || pairResp.ExpiresInSeconds != 120 {
		t.Fatalf("unexpected pair response: %+v", pairResp)
	}

	// 3. Connect simulated ws-daemon over real gRPC :9090 tunnel using issued pair_token
	conn, err := grpc.NewClient(
		env.cp.TunnelGRPCAddr(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(handsv1.CallOptionForceCodec()),
	)
	if err != nil {
		t.Fatalf("dial tunnel grpc: %v", err)
	}
	defer conn.Close()

	streamCtx, cancelStream := context.WithCancel(context.Background())
	client := handsv1.NewWorkspaceTunnelClient(conn)
	stream, err := client.Connect(streamCtx)
	if err != nil {
		t.Fatalf("open tunnel stream: %v", err)
	}

	if err := stream.Send(&handsv1.DaemonFrame{
		Hello: &handsv1.Hello{
			WorkspaceID: pairResp.WorkspaceID,
			Mode:        "LOCAL",
			PairToken:   pairResp.PairToken,
			OSArch:      "linux/amd64",
			RootHint:    "~/repo",
		},
	}); err != nil {
		t.Fatalf("send hello: %v", err)
	}

	// Poll until OnHello callback updates workspace status to RUNNING
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ws, err := env.repo.GetWorkspace(context.Background(), "u_alice", pairResp.WorkspaceID)
		if err == nil && ws.Status == "RUNNING" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	wsAfterHello, err := env.repo.GetWorkspace(context.Background(), "u_alice", pairResp.WorkspaceID)
	if err != nil || wsAfterHello.Status != "RUNNING" {
		t.Fatalf("expected workspace RUNNING after daemon Hello, got %+v err=%v", wsAfterHello, err)
	}

	// Send McpCatalogEvt with NeedsTrust=true -> should open MCP_TRUST inbox item
	if err := stream.Send(&handsv1.DaemonFrame{
		McpCatalog: &handsv1.McpCatalogEvt{
			ConfigSHA256: "abc123sha",
			ServersJSON:  []byte(`[{"name":"sqlite"}]`),
			NeedsTrust:   true,
		},
	}); err != nil {
		t.Fatalf("send mcp catalog: %v", err)
	}

	deadline = time.Now().Add(2 * time.Second)
	var mcpInboxFound bool
	for time.Now().Before(deadline) {
		items, _ := env.repo.ListUserInboxItems(context.Background(), "u_alice", "OPEN")
		for _, it := range items {
			if it.Kind == "MCP_TRUST" {
				mcpInboxFound = true
				break
			}
		}
		if mcpInboxFound {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !mcpInboxFound {
		t.Fatalf("expected MCP_TRUST inbox item opened on NeedsTrust catalog event")
	}

	// Check GET /v1/workspaces/{wid}/mcp/status
	resp, raw = doJSON(t, http.MethodGet, fmt.Sprintf("%s/v1/workspaces/%s/mcp/status", env.pubURL, pairResp.WorkspaceID), env.humanToken, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"needs_trust":true`) {
		t.Fatalf("unexpected mcp status: %d %s", resp.StatusCode, raw)
	}

	// Disconnect daemon -> OnDisconnect callback transitions LOCAL workspace back to OFFLINE
	cancelStream()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ws, err := env.repo.GetWorkspace(context.Background(), "u_alice", pairResp.WorkspaceID)
		if err == nil && ws.Status == "OFFLINE" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	wsAfterDisc, err := env.repo.GetWorkspace(context.Background(), "u_alice", pairResp.WorkspaceID)
	if err != nil || wsAfterDisc.Status != "OFFLINE" {
		t.Fatalf("expected workspace OFFLINE after daemon disconnect, got %+v err=%v", wsAfterDisc, err)
	}
}

func TestUploadsPresignRawDownloadAndBotQuota(t *testing.T) {
	env := newTestEnv(t)

	// Presign upload
	resp, raw := doJSON(t, http.MethodPost, env.pubURL+"/v1/uploads/presign", env.humanToken, map[string]any{
		"filename":  "report.txt",
		"mime_type": "text/plain",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("presign upload failed: %d %s", resp.StatusCode, raw)
	}
	var upResp struct {
		ArtifactID string `json:"artifact_id"`
		OSSKey     string `json:"oss_key"`
		UploadURL  string `json:"upload_url"`
	}
	_ = json.Unmarshal(raw, &upResp)
	if !strings.HasPrefix(upResp.OSSKey, "users/u_alice/uploads/") {
		t.Fatalf("unexpected oss_key: %s", upResp.OSSKey)
	}

	// Put content directly into MemoryArtifactStore and test ?raw=1 download
	if err := env.artifacts.PutObject(context.Background(), "u_alice", upResp.OSSKey, []byte("artifact-payload")); err != nil {
		t.Fatalf("put object: %v", err)
	}
	resp, raw = doJSON(t, http.MethodGet, fmt.Sprintf("%s/v1/artifacts/%s/download?raw=1", env.pubURL, upResp.ArtifactID), env.humanToken, nil)
	if resp.StatusCode != http.StatusOK || string(raw) != "artifact-payload" {
		t.Fatalf("expected raw artifact bytes, got %d %q", resp.StatusCode, string(raw))
	}

	// Verify max 8 active bots per session enforcement (1 primary + 7 peer = 8, 9th fails with 429)
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/sessions", env.humanToken, map[string]any{})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session: %d %s", resp.StatusCode, raw)
	}
	var sess struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(raw, &sess)

	for i := 1; i <= 7; i++ {
		resp, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/v1/sessions/%s/bots", env.pubURL, sess.SessionID), env.humanToken, map[string]any{
			"slug": fmt.Sprintf("peer-%d", i),
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create peer %d failed: %d %s", i, resp.StatusCode, raw)
		}
	}
	resp, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/v1/sessions/%s/bots", env.pubURL, sess.SessionID), env.humanToken, map[string]any{
		"slug": "peer-8-overflow",
	})
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(raw), "QUOTA_EXCEEDED") {
		t.Fatalf("expected 429 QUOTA_EXCEEDED on 9th bot, got %d: %s", resp.StatusCode, raw)
	}
}

func TestCancelInboxResolveCloudWakeAndSkills(t *testing.T) {
	env := newTestEnv(t)

	// Create session
	resp, raw := doJSON(t, http.MethodPost, env.pubURL+"/v1/sessions", env.humanToken, map[string]any{})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session: %d %s", resp.StatusCode, raw)
	}
	var created struct {
		SessionID   string `json:"session_id"`
		BotID       string `json:"bot_id"`
		ThreadID    string `json:"thread_id"`
		WorkspaceID string `json:"workspace_id"`
	}
	_ = json.Unmarshal(raw, &created)

	// Pair & connect a simulated ws-daemon that responds to Cancel and TrustMcp frames
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/workspaces/local/pair", env.humanToken, map[string]any{
		"session_id": created.SessionID,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pair: %d %s", resp.StatusCode, raw)
	}
	var pairResp struct {
		WorkspaceID string `json:"workspace_id"`
		PairToken   string `json:"pair_token"`
	}
	_ = json.Unmarshal(raw, &pairResp)

	conn, err := grpc.NewClient(
		env.cp.TunnelGRPCAddr(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(handsv1.CallOptionForceCodec()),
	)
	if err != nil {
		t.Fatalf("dial grpc: %v", err)
	}
	defer conn.Close()

	streamCtx, cancelStream := context.WithCancel(context.Background())
	defer cancelStream()
	stream, err := handsv1.NewWorkspaceTunnelClient(conn).Connect(streamCtx)
	if err != nil {
		t.Fatalf("connect tunnel: %v", err)
	}
	_ = stream.Send(&handsv1.DaemonFrame{
		Hello: &handsv1.Hello{
			WorkspaceID: pairResp.WorkspaceID,
			Mode:        "LOCAL",
			PairToken:   pairResp.PairToken,
		},
	})

	cancelReceived := make(chan *handsv1.CancelRequest, 2)
	trustReceived := make(chan *handsv1.TrustMcpReq, 2)
	go func() {
		for {
			hf, rErr := stream.Recv()
			if rErr != nil {
				return
			}
			if hf.Cancel != nil {
				cancelReceived <- hf.Cancel
				_ = stream.Send(&handsv1.DaemonFrame{ReqID: hf.ReqID, Result: &handsv1.ResultFrame{Status: "CANCELLED"}})
			} else if hf.TrustMcp != nil {
				trustReceived <- hf.TrustMcp
				_ = stream.Send(&handsv1.DaemonFrame{ReqID: hf.ReqID, Result: &handsv1.ResultFrame{Status: "COMPLETED", PayloadJSON: []byte(`{"trusted":true,"config_sha256":"sha_trust_999"}`)}})
			} else if hf.Ping != nil {
				_ = stream.Send(&handsv1.DaemonFrame{Pong: &handsv1.Pong{UnixMs: hf.Ping.UnixMs}})
			}
		}
	}()

	// Wait for daemon hello to register
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ws, err := env.repo.GetWorkspace(context.Background(), "u_alice", pairResp.WorkspaceID); err == nil && ws.Status == "RUNNING" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Submit turn & CANCEL it -> should trigger Priority-0 Cancel on ws-daemon!
	resp, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/v1/threads/%s/turns", env.pubURL, created.ThreadID), env.humanToken, map[string]any{
		"request_id": "req_cancel_test_1",
		"input":      "long running command",
	})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("submit turn: %d %s", resp.StatusCode, raw)
	}
	var turnResp struct {
		TurnID string `json:"turn_id"`
	}
	_ = json.Unmarshal(raw, &turnResp)

	if err := env.repo.CreateToolStep(t.Context(), nil, seams.ToolStep{TurnID: turnResp.TurnID, ThreadID: created.ThreadID, WorkspaceID: pairResp.WorkspaceID, StepID: "target-step", Status: "PENDING"}); err != nil {
		t.Fatal(err)
	}
	resp, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/v1/threads/%s/turns/%s/control", env.pubURL, created.ThreadID, turnResp.TurnID), env.humanToken, map[string]any{
		"request_id": "req_cancel_ctrl_1",
		"kind":       "CANCEL",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"CANCELLED"`) {
		t.Fatalf("cancel turn failed: %d %s", resp.StatusCode, raw)
	}
	select {
	case c := <-cancelReceived:
		if c.TargetThreadID != created.ThreadID || c.TargetStepID != "target-step" {
			t.Fatalf("unexpected cancel target thread: %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for CancelRequest on ws-daemon")
	}

	// Open MCP_TRUST inbox via daemon McpCatalogEvt and resolve as HUMAN_ORIGIN -> forwards TrustMcpReq!
	_ = stream.Send(&handsv1.DaemonFrame{
		McpCatalog: &handsv1.McpCatalogEvt{
			ConfigSHA256: "sha_trust_999",
			ServersJSON:  []byte(`[{"name":"github"}]`),
			NeedsTrust:   true,
		},
	})
	var mcpItemID string
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		items, _ := env.repo.ListUserInboxItems(context.Background(), "u_alice", "OPEN")
		for _, it := range items {
			if it.Kind == "MCP_TRUST" {
				mcpItemID = it.ItemID
				break
			}
		}
		if mcpItemID != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if mcpItemID == "" {
		t.Fatalf("expected MCP_TRUST inbox item")
	}
	itemURL := env.pubURL + "/v1/inbox/" + mcpItemID
	resp, raw = doJSON(t, "GET", itemURL, env.humanToken, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(raw), `"item_kind":"MCP_TRUST"`) || !strings.Contains(string(raw), `"config_sha256":"sha_trust_999"`) {
		t.Fatalf("hydrate: %s", raw)
	}
	if r, _ := doJSON(t, "GET", itemURL, env.adminToken, nil); r.StatusCode != 404 {
		t.Fatal("cross-account inbox access")
	}
	for _, body := range []map[string]string{{"decision": "ALLOW_ONCE", "config_sha256": "sha_trust_999"}, {"decision": "TRUST"}, {"decision": "DENY", "config_sha256": "wrong"}} {
		if r, _ := doJSON(t, "POST", itemURL+"/resolve", env.humanToken, body); r.StatusCode != 400 {
			t.Fatalf("invalid trust resolution: %d", r.StatusCode)
		}
	}

	resp, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/v1/inbox/%s/resolve", env.pubURL, mcpItemID), env.humanToken, map[string]any{
		"request_id":    "req_trust_mcp_1",
		"decision":      "TRUST",
		"config_sha256": "sha_trust_999",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resolve mcp inbox failed: %d %s", resp.StatusCode, raw)
	}
	select {
	case tr := <-trustReceived:
		if tr.ConfigSHA256 != "sha_trust_999" {
			t.Fatalf("unexpected TrustMcpReq: %+v", tr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for TrustMcpReq on ws-daemon")
	}

	// Cloud wake + models + skills + cold progress read
	resp, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/v1/sessions/%s/workspaces/cloud/wake", env.pubURL, created.SessionID), env.humanToken, map[string]any{})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"CLOUD"`) {
		t.Fatalf("cloud wake failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, env.pubURL+"/v1/models", env.humanToken, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"gpt-5.4"`) {
		t.Fatalf("list models failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/skills/publish", env.humanToken, map[string]any{
		"name":         "go-tdd",
		"version":      "1.0.0",
		"content_sha":  "deadbeef",
		"artifact_uri": "s3://bucket/skills/go-tdd.tar.gz",
		"summary":      "Go TDD workflow",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("publish skill failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, env.pubURL+"/v1/skills", env.humanToken, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"go-tdd"`) {
		t.Fatalf("list skills failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, fmt.Sprintf("%s/v1/bots/%s/progress", env.pubURL, created.BotID), env.humanToken, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), created.BotID) {
		t.Fatalf("bot progress failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, fmt.Sprintf("%s/v1/threads/%s/snapshot", env.pubURL, created.ThreadID), env.humanToken, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), created.ThreadID) {
		t.Fatalf("thread snapshot failed: %d %s", resp.StatusCode, raw)
	}
}

func TestPatchBotPreservesReplyCursor(t *testing.T) {
	e := newTestEnv(t)
	resp, raw := doJSON(t, "POST", e.pubURL+"/v1/sessions", e.humanToken, map[string]any{"execution_kind": "LOCAL", "local_root_hint": "~/projects/demo"})
	var sess struct {
		BotID    string `json:"bot_id"`
		ThreadID string `json:"thread_id"`
	}
	if resp.StatusCode != 201 || json.Unmarshal(raw, &sess) != nil {
		t.Fatal(resp.StatusCode, string(raw))
	}
	at := time.Now().UTC()
	if _, err := e.repo.AppendThreadEvent(t.Context(), nil, seams.ThreadEvent{ThreadID: sess.ThreadID, Kind: "assistant_message", Payload: json.RawMessage(`{"content":"reply"}`), CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
	for _, patch := range []map[string]any{{"summary": "changed"}, {"summary": "changed", "last_reply_seq": 999, "last_reply_at": "forged"}} {
		resp, raw = doJSON(t, "PATCH", e.pubURL+"/v1/bots/"+sess.BotID, e.humanToken, map[string]any{"progress_json": patch})
		var bot seams.Bot
		var p seams.BotProgress
		if resp.StatusCode != 200 || json.Unmarshal(raw, &bot) != nil || json.Unmarshal(bot.ProgressJSON, &p) != nil || p.LastReplySeq != 1 || p.LastReplyAt != at.Format(time.RFC3339Nano) || p.Summary != "changed" {
			t.Fatal(resp.StatusCode, string(raw))
		}
	}
}
