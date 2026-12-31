package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

type staticExecHost struct {
	payload []byte
}

func (s *staticExecHost) Call(_ context.Context, _ string, _ *handsv1.HostFrame) (*seams.DaemonResult, error) {
	return &seams.DaemonResult{Status: "COMPLETED", PayloadJSON: s.payload}, nil
}
func (s *staticExecHost) QueryStep(_ context.Context, _, _ string, _ int64, _ string) (*seams.StepProbeResult, error) {
	return &seams.StepProbeResult{Status: "NOT_FOUND"}, nil
}
func (s *staticExecHost) Cancel(_ context.Context, _, _, _ string) error { return nil }

func TestSecretRedactionRunsInnerToSpillPolicy(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	cache := rediscache.NewMemoryCache()

	var (
		mu          sync.Mutex
		spilledBody []byte
	)
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			spilledBody = raw
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer s3Srv.Close()
	artifacts := s3.NewMemoryArtifactStore(s3Srv.URL)

	// Construct >64 KiB tool output containing OpenAI, Lyon user, and Pair secrets.
	secretOpenAI := "sk-proj-AbCdEf1234567890GhIjKlMnOpQrStUv"
	secretLyon := "lyon_u_SecretUserToken1234567890"
	secretPair := "pair_0123456789abcdef0123456789abcdef"
	bigOutput := strings.Repeat("safe log line\n", 5000) + // ~70 KiB
		"LEAK1=" + secretOpenAI + "\n" +
		"LEAK2=" + secretLyon + "\n" +
		"LEAK3=" + secretPair + "\n" +
		strings.Repeat("tail line\n", 1000)

	if err := repo.CreateSessionWithPrimaryBot(
		ctx,
		"u1",
		seams.Session{SessionID: "s1", UserID: "u1", DefaultWorkspaceID: "ws1", Status: "OPEN"},
		seams.Bot{BotID: "b1", UserID: "u1", SessionID: "s1", ThreadID: "th1", Slug: "main", IsPrimary: true, LifecycleStatus: "ACTIVE"},
		seams.Thread{ThreadID: "th1", UserID: "u1", SessionID: "s1", AgentName: "main", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE"},
		&seams.Workspace{WorkspaceID: "ws1", UserID: "u1", SessionID: "s1", ExecutionKind: "CLOUD", Provisioner: "k8s-pod", Status: "RUNNING", PolicyProfile: "default"},
	); err != nil {
		t.Fatalf("CreateSessionWithPrimaryBot: %v", err)
	}
	if err := repo.CreateTurn(ctx, nil, seams.Turn{TurnID: "turn1", UserID: "u1", ThreadID: "th1", Status: "RUNNING", Serial: 1}); err != nil {
		t.Fatalf("CreateTurn: %v", err)
	}

	payload, err := json.Marshal(map[string]string{"content": bigOutput})
	if err != nil {
		t.Fatal(err)
	}
	b := NewBrain(BrainConfig{NodeID: "brain-spill-test"}, BrainDeps{
		Repo:      repo,
		Cache:     cache,
		Artifacts: artifacts,
		ExecHost:  &staticExecHost{payload: payload},
	})

	tc := &toolExecCtx{
		workspaceID: "ws1",
		thread:      &seams.Thread{ThreadID: "th1", UserID: "u1", SessionID: "s1", Kind: "BOT_MAIN"},
		turn:        &seams.Turn{TurnID: "turn1", Serial: 1},
		activeRun:   &ActiveRun{RunID: "run1"},
	}

	resp, err := b.dispatchToolCall(ctx, nil, tc, "step_big_1", "", 0, "fs_read", json.RawMessage(`{"path":"big.log"}`))
	if err != nil {
		t.Fatalf("dispatchToolCall failed: %v", err)
	}
	if resp.ArtifactID == "" {
		t.Fatalf("expected >64KiB output to spill to artifact store, got empty ArtifactID")
	}

	mu.Lock()
	spilled := string(spilledBody)
	mu.Unlock()
	if len(spilled) == 0 {
		t.Fatal("expected spilled bytes uploaded to S3/COS server")
	}
	for _, secret := range []string{secretOpenAI, secretLyon, secretPair} {
		if strings.Contains(spilled, secret) {
			t.Fatalf("UNREDACTED secret %q leaked into spilled artifact in COS/MinIO!", secret)
		}
	}
	if !strings.Contains(spilled, redact.Placeholder) {
		t.Fatalf("expected %q placeholder in spilled artifact", redact.Placeholder)
	}
}

type blockingModel struct {
	inFlight  atomic.Int32
	maxSeen   atomic.Int32
	releaseCh chan struct{}
	enteredCh chan struct{}
}

func (m *blockingModel) ListModels(context.Context, string) ([]seams.ModelInfo, error) {
	return []seams.ModelInfo{{ID: "test-model"}}, nil
}

func (m *blockingModel) StreamChat(ctx context.Context, _ seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
	cur := m.inFlight.Add(1)
	for {
		prev := m.maxSeen.Load()
		if cur <= prev || m.maxSeen.CompareAndSwap(prev, cur) {
			break
		}
	}
	select {
	case m.enteredCh <- struct{}{}:
	default:
	}
	select {
	case <-m.releaseCh:
	case <-ctx.Done():
	}
	m.inFlight.Add(-1)
	return &seams.ModelResp{Text: "done"}, nil
}

func TestBrainConfigDefaultMaxConcurrentRuns(t *testing.T) {
	cfg := BrainConfig{}
	cfg.applyDefaults()
	if cfg.MaxConcurrentRuns != 40 {
		t.Fatalf("expected default BrainConfig.MaxConcurrentRuns == 40, got %d", cfg.MaxConcurrentRuns)
	}
}

func TestBrainPollOnceRespectsMaxConcurrentRuns(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	cache := rediscache.NewMemoryCache()
	bm := &blockingModel{
		releaseCh: make(chan struct{}),
		enteredCh: make(chan struct{}, 16),
	}

	const maxConcurrent = 2
	b := NewBrain(BrainConfig{
		NodeID:            "brain-cap",
		PollInterval:      10 * time.Second, // manual PollOnce driving
		LeaseBatchSize:    8,
		MaxConcurrentRuns: maxConcurrent,
	}, BrainDeps{
		Repo:  repo,
		Cache: cache,
		Model: bm,
	})

	now := time.Now().UTC()
	if err := repo.CreateSessionWithPrimaryBot(
		ctx,
		"u1",
		seams.Session{SessionID: "s_cap", UserID: "u1", Status: "OPEN"},
		seams.Bot{BotID: "bot_cap_0", UserID: "u1", SessionID: "s_cap", ThreadID: "th_cap_0", Slug: "b0", IsPrimary: true, LifecycleStatus: "ACTIVE", ProfileJSON: json.RawMessage(`{"model":"test-model"}`)},
		seams.Thread{ThreadID: "th_cap_0", UserID: "u1", SessionID: "s_cap", AgentName: "b0", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE", NextReadyAt: &now},
		nil,
	); err != nil {
		t.Fatalf("CreateSessionWithPrimaryBot: %v", err)
	}
	for i := 1; i < 5; i++ {
		tid := fmt.Sprintf("th_cap_%d", i)
		bid := fmt.Sprintf("bot_cap_%d", i)
		slug := fmt.Sprintf("b%d", i)
		if err := repo.CreateBot(
			ctx,
			seams.Bot{BotID: bid, UserID: "u1", SessionID: "s_cap", ThreadID: tid, Slug: slug, LifecycleStatus: "ACTIVE", ProfileJSON: json.RawMessage(`{"model":"test-model"}`)},
			seams.Thread{ThreadID: tid, UserID: "u1", SessionID: "s_cap", AgentName: slug, Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE", NextReadyAt: &now},
		); err != nil {
			t.Fatalf("CreateBot %d: %v", i, err)
		}
	}
	for i := 0; i < 5; i++ {
		tid := fmt.Sprintf("th_cap_%d", i)
		_, _, _ = repo.EnqueueControl(ctx, seams.ControlInboxItem{
			UserID:    "u1",
			ThreadID:  tid,
			RequestID: "req_" + tid,
			Kind:      "SUBMIT",
			Payload:   json.RawMessage(`{"content":"hi"}`),
			Status:    "PENDING",
			CreatedAt: now,
		})
		_ = repo.MarkThreadReady(ctx, tid, now)
	}

	// First PollOnce should lease at most 2 threads even though LeaseBatchSize=8 and 5 are ready.
	b.PollOnce(ctx)
	for i := 0; i < maxConcurrent; i++ {
		select {
		case <-bm.enteredCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for run %d to start", i+1)
		}
	}

	// Second PollOnce while 2 runs are active MUST NOT start any additional runs!
	b.PollOnce(ctx)
	time.Sleep(50 * time.Millisecond)

	if got := bm.maxSeen.Load(); got > maxConcurrent {
		t.Fatalf("expected max concurrent runs <= %d, got %d", maxConcurrent, got)
	}
	if cur := bm.inFlight.Load(); cur != maxConcurrent {
		t.Fatalf("expected %d in-flight runs, got %d", maxConcurrent, cur)
	}

	close(bm.releaseCh)
	b.wg.Wait()
}

func TestInboxOpenedDualAppendSessionAndUserFeed(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	cache := rediscache.NewMemoryCache()
	b := NewBrain(BrainConfig{NodeID: "brain-feed"}, BrainDeps{
		Repo:  repo,
		Cache: cache,
	})

	if err := repo.CreateSessionWithPrimaryBot(
		ctx,
		"u_feed",
		seams.Session{SessionID: "s_feed", UserID: "u_feed", Status: "OPEN"},
		seams.Bot{BotID: "b_feed", UserID: "u_feed", SessionID: "s_feed", ThreadID: "th_feed", Slug: "main", IsPrimary: true, LifecycleStatus: "ACTIVE"},
		seams.Thread{ThreadID: "th_feed", UserID: "u_feed", SessionID: "s_feed", AgentName: "main", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE"},
		nil,
	); err != nil {
		t.Fatalf("CreateSessionWithPrimaryBot: %v", err)
	}

	// 1. Approval park
	err := b.onApprovalPark(ctx, &middleware.ToolReq{
		UserID:        "u_feed",
		SessionID:     "s_feed",
		ThreadID:      "th_feed",
		TurnID:        "trn_1",
		RunID:         "run_1",
		StepID:        "stp_apr_1",
		ToolName:      "exec",
		ExecutionKind: "LOCAL",
		ArgsJSON:      json.RawMessage(`{"command":"git push"}`),
	}, seams.PolicyAsk)
	if err != nil {
		t.Fatalf("onApprovalPark: %v", err)
	}

	// 2. Unknown reconcile inbox
	err = b.openUnknownReconcileInbox(ctx, &seams.Thread{
		ThreadID:  "th_feed",
		UserID:    "u_feed",
		SessionID: "s_feed",
	}, seams.ToolStep{
		StepID:        "stp_unk_1",
		ThreadID:      "th_feed",
		TurnID:        "trn_1",
		ToolName:      "exec",
		UnknownProbes: 8,
	})
	if err != nil {
		t.Fatalf("openUnknownReconcileInbox: %v", err)
	}

	sessEvts, _ := repo.ListSessionFeed(ctx, "u_feed", "s_feed", 0, 20)
	userEvts, _ := repo.ListUserFeed(ctx, "u_feed", 0, 20)

	countKind := func(evts []seams.SessionFeedEvent, kind string) int {
		n := 0
		for _, e := range evts {
			if e.Kind == kind {
				n++
			}
		}
		return n
	}
	countUserKind := func(evts []seams.UserFeedEvent, kind string) int {
		n := 0
		for _, e := range evts {
			if e.Kind == kind {
				n++
			}
		}
		return n
	}
	if countKind(sessEvts, "inbox.opened") != 2 {
		t.Fatalf("expected 2 inbox.opened in session_feed, got %d", countKind(sessEvts, "inbox.opened"))
	}
	if countUserKind(userEvts, "inbox.opened") != 2 {
		t.Fatalf("expected 2 inbox.opened in user_feed, got %d", countUserKind(userEvts, "inbox.opened"))
	}
}

func TestPolicyEngineInjectableConfig(t *testing.T) {
	pol := NewPolicyEngineWithConfig(nil, nil, PolicyConfig{
		CatastrophicCmdPatterns: []string{"drop database"},
		LocalAskCmdPatterns:     []string{"deploy-prod"},
		LocalSafePrefixes:       []string{"custom-safe "},
	})

	dec, err := pol.Evaluate(context.Background(), seams.PolicyEvalReq{
		ToolName:      "exec",
		ExecutionKind: "LOCAL",
		ArgsJSON:      json.RawMessage(`{"command":"drop database users"}`),
	})
	if err != nil || dec != seams.PolicyDeny {
		t.Fatalf("expected DENY for custom catastrophic rule, got %s err=%v", dec, err)
	}
	dec, err = pol.Evaluate(context.Background(), seams.PolicyEvalReq{
		ToolName:      "exec",
		ExecutionKind: "LOCAL",
		ArgsJSON:      json.RawMessage(`{"command":"custom-safe --check"}`),
	})
	if err != nil || dec != seams.PolicyAllow {
		t.Fatalf("expected ALLOW for custom safe prefix, got %s err=%v", dec, err)
	}
	dec, err = pol.Evaluate(context.Background(), seams.PolicyEvalReq{
		ToolName:      "exec",
		ExecutionKind: "LOCAL",
		ArgsJSON:      json.RawMessage(`{"command":"deploy-prod now"}`),
	})
	if err != nil || dec != seams.PolicyAsk {
		t.Fatalf("expected ASK for custom ask pattern, got %s err=%v", dec, err)
	}
}

func TestRemoteMCPProxiesThroughControlPlaneInternalAPI(t *testing.T) {
	var (
		mu       sync.Mutex
		gotToken string
		gotBody  map[string]any
	)
	cpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/mcp/call" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		gotToken = r.Header.Get("X-Internal-Token")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"output":"proxied-mcp-result","is_error":false}`))
	}))
	defer cpSrv.Close()

	b := NewBrain(BrainConfig{
		NodeID:            "brain-d6",
		InternalAIBaseURL: cpSrv.URL,
		InternalAIToken:   "d6-internal-tok",
	}, BrainDeps{Repo: memory.New()})

	resp, err := b.execRemoteMCPViaGateway(context.Background(), seams.MCPServer{
		ServerID:    "srv_1",
		UserID:      "u_alice",
		Name:        "github-mcp",
		EndpointURL: "https://mcp.example.com",
		SecretRef:   "v1:encrypted-blob-brain-cannot-decrypt",
	}, "list_issues", json.RawMessage(`{"repo":"lyon"}`))
	if err != nil || resp.IsError || resp.Output != "proxied-mcp-result" {
		t.Fatalf("unexpected proxied MCP response: resp=%+v err=%v", resp, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotToken != "d6-internal-tok" {
		t.Fatalf("expected X-Internal-Token=d6-internal-tok, got %q", gotToken)
	}
	if gotBody["user_id"] != "u_alice" || gotBody["server_id"] != "srv_1" || gotBody["tool_name"] != "list_issues" {
		t.Fatalf("unexpected proxy request body: %+v", gotBody)
	}
}

func TestLoadDynamicToolCatalogKeyedByWorkspaceWithSessionFallback(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	cache := rediscache.NewMemoryCache()
	b := NewBrain(BrainConfig{NodeID: "brain-cat"}, BrainDeps{Repo: repo, Cache: cache})

	_ = cache.SetToolCatalog(ctx, "ws_local", []byte(`[{"name":"mcp.local.ping","server":"local","description":"local tool"}]`), time.Minute)
	_ = cache.SetToolCatalog(ctx, "ws_cloud", []byte(`[{"name":"mcp.cloud.ping","server":"cloud","description":"cloud tool"}]`), time.Minute)
	_ = cache.SetToolCatalog(ctx, "sess_legacy", []byte(`[{"name":"mcp.legacy.ping","server":"legacy","description":"legacy tool"}]`), time.Minute)

	hasTool := func(list []dynamicToolEntry, name string) bool {
		for _, e := range list {
			if e.Name == name {
				return true
			}
		}
		return false
	}

	// LOCAL workspace sees only local tools (not clobbered by cloud).
	localCtx := withToolExecCtx(ctx, &toolExecCtx{workspaceID: "ws_local"})
	localTools := b.loadDynamicToolCatalog(localCtx, "u1", "sess_legacy")
	if !hasTool(localTools, "mcp.local.ping") || hasTool(localTools, "mcp.cloud.ping") {
		t.Fatalf("expected only local workspace tools, got %+v", localTools)
	}

	// CLOUD workspace sees only cloud tools.
	cloudCtx := withToolExecCtx(ctx, &toolExecCtx{workspaceID: "ws_cloud"})
	cloudTools := b.loadDynamicToolCatalog(cloudCtx, "u1", "sess_legacy")
	if !hasTool(cloudTools, "mcp.cloud.ping") || hasTool(cloudTools, "mcp.local.ping") {
		t.Fatalf("expected only cloud workspace tools, got %+v", cloudTools)
	}

	// Workspace without its own catalog falls back to sessionID key.
	fallbackCtx := withToolExecCtx(ctx, &toolExecCtx{workspaceID: "ws_empty"})
	fallbackTools := b.loadDynamicToolCatalog(fallbackCtx, "u1", "sess_legacy")
	if !hasTool(fallbackTools, "mcp.legacy.ping") {
		t.Fatalf("expected fallback to sessionID catalog, got %+v", fallbackTools)
	}
}

type staticListModel struct {
	models []seams.ModelInfo
}

func (s staticListModel) ListModels(context.Context, string) ([]seams.ModelInfo, error) {
	return s.models, nil
}
func (s staticListModel) StreamChat(context.Context, seams.ModelReq, func(seams.ModelChunk) error) (*seams.ModelResp, error) {
	return &seams.ModelResp{}, nil
}

func TestResolvePeerBotModelRejectsHallucinatedModelAndInheritsParent(t *testing.T) {
	b := NewBrain(BrainConfig{NodeID: "brain-model"}, BrainDeps{
		Repo: memory.New(),
		Model: staticListModel{models: []seams.ModelInfo{
			{ID: "ai-union/glm-5.4", IsDefault: true},
			{ID: "business-gpt-6.3-astra"},
		}},
	})
	parent := &seams.Bot{
		BotID:       "bot_main",
		IsPrimary:   true,
		ProfileJSON: json.RawMessage(`{"model":"ai-union/glm-5.4"}`),
	}
	// Hallucinated model like "gpt-5.1-codex" must NOT be stored; inherit parent's valid model.
	if got := b.resolvePeerBotModel(context.Background(), "u1", "gpt-5.1-codex", parent); got != "ai-union/glm-5.4" {
		t.Fatalf("expected parent model ai-union/glm-5.4 on hallucinated model, got %q", got)
	}
	// Valid explicitly requested model is preserved with canonical ID.
	if got := b.resolvePeerBotModel(context.Background(), "u1", "BUSINESS-GPT-6.3-ASTRA", parent); got != "business-gpt-6.3-astra" {
		t.Fatalf("expected canonical business-gpt-6.3-astra, got %q", got)
	}
	// Without a parent model, hallucinated model falls back to "" (user default).
	if got := b.resolvePeerBotModel(context.Background(), "u1", "gpt-5.1-codex", nil); got != "" {
		t.Fatalf("expected empty fallback to user default, got %q", got)
	}
}

func TestPR1_TurnOptionsModelOverridesBotProfile(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	b := NewBrain(BrainConfig{NodeID: "brain-opt"}, BrainDeps{
		Repo: repo,
		Model: staticListModel{models: []seams.ModelInfo{
			{ID: "ai-union/glm-5.4", IsDefault: true},
			{ID: "business-gpt-6.3-astra"},
		}},
	})
	sess := seams.Session{SessionID: "s_opt", UserID: "u_opt", Status: "OPEN"}
	bot := seams.Bot{
		BotID:           "bot_opt",
		UserID:          "u_opt",
		SessionID:       "s_opt",
		ThreadID:        "th_opt",
		MainThreadID:    "th_opt",
		Slug:            "main",
		IsPrimary:       true,
		LifecycleStatus: "ACTIVE",
		ProfileJSON:     json.RawMessage(`{"model":"ai-union/glm-5.4"}`),
	}
	th := seams.Thread{
		ThreadID:        "th_opt",
		UserID:          "u_opt",
		SessionID:       "s_opt",
		AgentName:       "main",
		Kind:            "BOT_MAIN",
		LifecycleStatus: "ACTIVE",
		OwnerBotID:      "bot_opt",
	}
	if err := repo.CreateSessionWithPrimaryBot(ctx, "u_opt", sess, bot, th, nil); err != nil {
		t.Fatalf("CreateSessionWithPrimaryBot: %v", err)
	}
	if err := repo.CreateTurn(ctx, nil, seams.Turn{
		TurnID:      "tn_opt",
		UserID:      "u_opt",
		ThreadID:    "th_opt",
		Status:      "RUNNING",
		OptionsJSON: json.RawMessage(`{"model":"business-gpt-6.3-astra","reasoning_effort":"high"}`),
	}); err != nil {
		t.Fatalf("CreateTurn: %v", err)
	}

	req, _, err := b.buildContextAndCompactForTurn(ctx, nil, seams.LeasedThread{
		ThreadID: "th_opt",
		UserID:   "u_opt",
	}, &th, &bot, "tn_opt", false)
	if err != nil {
		t.Fatalf("buildContextAndCompactForTurn: %v", err)
	}
	if req.Model != "business-gpt-6.3-astra" {
		t.Fatalf("expected turn options model override business-gpt-6.3-astra, got %q", req.Model)
	}
	if req.ReasoningEffort != "high" {
		t.Fatalf("expected turn options reasoning_effort high, got %q", req.ReasoningEffort)
	}
}

func TestVoiceModeTurnPrompt(t *testing.T) {
	ctx := t.Context()
	th := seams.Thread{UserID: "u", ThreadID: "th"}
	for id, options := range map[string]string{"spoken": `{"voice_mode":true}`, "silent": `{"voice_mode":false}`, "omitted": `{}`} {
		t.Run(id, func(t *testing.T) {
			repo := memory.New()
			b := NewBrain(BrainConfig{}, BrainDeps{Repo: repo})
			lt := seams.LeasedThread{ThreadID: th.ThreadID, UserID: th.UserID}
			if _, err := b.createOrClaimTurn(ctx, nil, lt, &th, id, json.RawMessage(`{"options":`+options+`}`)); err != nil {
				t.Fatal(err)
			}
			got, _, err := b.buildContextAndCompactForTurn(ctx, nil, lt, &th, nil, id, false)
			if err != nil {
				t.Fatal(err)
			}
			if got.Messages[0].Role != "system" || strings.Contains(got.Messages[0].Content, "real-time phone call") != (id == "spoken") {
				t.Fatal("incorrect voice guidance")
			}
		})
	}
}
