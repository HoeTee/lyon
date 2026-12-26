package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/model"
	"github.com/king-ly01/lyon-core/internal/plugins/llm/openai"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestM1_SameTurnReasoningPreservedAndOlderTurnStripped(t *testing.T) {
	p1, _ := json.Marshal(ThreadEventPayload{
		Role:            "assistant",
		Content:         "Old turn answer",
		Thinking:        "old turn private reasoning that must be stripped",
		ReasoningSource: "https://api.example/v1|chat|deepseek-r1",
	})
	p2, _ := json.Marshal(ThreadEventPayload{
		Role:            "assistant",
		Content:         "",
		Thinking:        "active turn step 1 reasoning that must be preserved",
		ReasoningSource: "https://api.example/v1|chat|deepseek-r1",
		ToolCalls:       []seams.ModelToolCall{{ID: "tc_1", Name: "web_search", Arguments: json.RawMessage(`{"query":"go"}`)}},
	})
	u1, _ := json.Marshal(ThreadEventPayload{Role: "user", Content: "Turn 1 prompt"})
	u2, _ := json.Marshal(ThreadEventPayload{Role: "user", Content: "Turn 2 prompt"})
	tr, _ := json.Marshal(ThreadEventPayload{Role: "tool", ToolCallID: "tc_1", Name: "web_search", Content: `[]`})

	events := []seams.ThreadEvent{
		{Seq: 1, TurnID: "trn_old", Kind: "user_message", Status: "COMMITTED", Payload: u1},
		{Seq: 2, TurnID: "trn_old", Kind: "assistant_message", Status: "COMMITTED", Payload: p1},
		{Seq: 3, TurnID: "trn_active", Kind: "user_message", Status: "COMMITTED", Payload: u2},
		{Seq: 4, TurnID: "trn_active", Kind: "assistant_message", Status: "COMMITTED", Payload: p2},
		{Seq: 5, TurnID: "trn_active", Kind: "tool_result", Status: "COMMITTED", Payload: tr},
	}

	msgs := BuildChatMessages(events, "trn_active")
	if len(msgs) != 5 {
		t.Fatalf("expected 5 messages, got %d", len(msgs))
	}
	// Older finished turn assistant message MUST have reasoning stripped.
	if msgs[1].ReasoningContent != "" || msgs[1].ReasoningSource != "" {
		t.Fatalf("expected older turn reasoning stripped, got content=%q source=%q", msgs[1].ReasoningContent, msgs[1].ReasoningSource)
	}
	// Active turn assistant message MUST preserve both ReasoningContent and ReasoningSource.
	if msgs[3].ReasoningContent != "active turn step 1 reasoning that must be preserved" {
		t.Fatalf("expected active turn reasoning preserved, got %q", msgs[3].ReasoningContent)
	}
	if msgs[3].ReasoningSource != "https://api.example/v1|chat|deepseek-r1" {
		t.Fatalf("expected active turn reasoning source preserved, got %q", msgs[3].ReasoningSource)
	}

	// End-to-end check inside Brain: step 2 of active turn receives step 1's ReasoningContent & ReasoningSource,
	// while a subsequent turn strips it.
	env := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()

	var step2SawReasoning, step2SawSource string
	var turn2SawOldReasoning bool

	env.model.OnCall(func(_ context.Context, _ seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{
			Thinking:        "turn1-step1-thought",
			ReasoningSource: "https://gw/v1|chat|r1",
			ToolCalls:       []seams.ModelToolCall{{ID: "tc_r1", Name: "fs_read", Arguments: json.RawMessage(`{"path":"a.txt"}`)}},
		}, nil
	})
	env.model.OnCall(func(_ context.Context, req seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		for _, m := range req.Messages {
			if m.Role == "assistant" && m.ReasoningContent != "" {
				step2SawReasoning = m.ReasoningContent
				step2SawSource = m.ReasoningSource
			}
		}
		return &seams.ModelResp{
			Text:            "turn1-done",
			Thinking:        "turn1-step2-thought",
			ReasoningSource: "https://gw/v1|chat|r1",
		}, nil
	})
	env.model.OnCall(func(_ context.Context, req seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		for _, m := range req.Messages {
			if m.Role == "assistant" && (m.ReasoningContent != "" || m.ReasoningSource != "") {
				turn2SawOldReasoning = true
			}
		}
		return &seams.ModelResp{Text: "turn2-done"}, nil
	})

	if err := env.brain.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = env.brain.Shutdown(context.Background()) }()

	enqueueSubmit(t, env.repo, env.userID, env.threadID, "req_r1", "first turn")
	waitUntil(t, 3*time.Second, "turn 1 succeeded", func() bool {
		turns, _ := env.repo.ListTurnsByThread(ctx, env.threadID)
		return len(turns) == 1 && turns[0].Status == string(TurnSucceeded)
	})

	if step2SawReasoning != "turn1-step1-thought" || step2SawSource != "https://gw/v1|chat|r1" {
		t.Fatalf("expected step 2 to receive same-turn reasoning, got content=%q source=%q", step2SawReasoning, step2SawSource)
	}

	enqueueSubmit(t, env.repo, env.userID, env.threadID, "req_r2", "second turn")
	waitUntil(t, 3*time.Second, "turn 2 succeeded", func() bool {
		turns, _ := env.repo.ListTurnsByThread(ctx, env.threadID)
		return len(turns) == 2 && turns[1].Status == string(TurnSucceeded)
	})

	if turn2SawOldReasoning {
		t.Fatalf("expected turn 2 to strip reasoning_content from completed turn 1")
	}
}

func TestM1_OpenAIAdapterReasoningRoundTrip(t *testing.T) {
	var capturedBodies []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		capturedBodies = append(capturedBodies, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"chain-of-thought-1\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	mc := model.NewClient(srv.URL+"/v1", "sk-test", "chat", "en")
	adapter := openai.NewAdapter(mc, openai.ModelEntry{
		Info:   seams.ModelInfo{ID: "deepseek-r1", Provider: "deepseek", API: "chat"},
		Client: mc,
	})

	ctx := t.Context()
	resp1, err := adapter.StreamChat(ctx, seams.ModelReq{
		UserID:   "u1",
		ThreadID: "th1",
		Model:    "deepseek-r1",
		Messages: []seams.ChatMessage{{Role: "user", Content: "step 1"}},
	}, nil)
	if err != nil {
		t.Fatalf("StreamChat step 1: %v", err)
	}
	if resp1.Thinking != "chain-of-thought-1" {
		t.Fatalf("expected thinking preserved, got %q", resp1.Thinking)
	}
	if resp1.ReasoningSource == "" {
		t.Fatalf("expected ReasoningSource populated by openai adapter")
	}

	// Step 2: send step 1's ReasoningContent + ReasoningSource back through adapter.
	_, err = adapter.StreamChat(ctx, seams.ModelReq{
		UserID:   "u1",
		ThreadID: "th1",
		Model:    "deepseek-r1",
		Messages: []seams.ChatMessage{
			{Role: "user", Content: "step 1"},
			{Role: "assistant", Content: "ok", ReasoningContent: resp1.Thinking, ReasoningSource: resp1.ReasoningSource},
			{Role: "user", Content: "step 2"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("StreamChat step 2: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(capturedBodies) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(capturedBodies))
	}
	if !strings.Contains(capturedBodies[1], `"reasoning_content":"chain-of-thought-1"`) {
		t.Fatalf("expected second upstream request to replay reasoning_content, got: %s", capturedBodies[1])
	}
}

func TestM1_RuntimeContextNoTrailingSystemAndBotPlusUserMemories(t *testing.T) {
	env := setupTestEnv(t, "LOCAL", nil)
	ctx := t.Context()

	bot, _ := env.repo.GetBot(ctx, env.userID, env.botID)
	th, _ := env.repo.GetThread(ctx, env.threadID)

	// Seed a second bot so we can verify BOT memory isolation.
	otherBotID := "bot_other_iso"
	_ = env.repo.CreateBot(ctx, seams.Bot{
		BotID:           otherBotID,
		UserID:          env.userID,
		SessionID:       env.sessionID,
		ThreadID:        "thr_other_iso",
		MainThreadID:    "thr_other_iso",
		Slug:            "other",
		LifecycleStatus: string(LifecycleActive),
		CreatedAt:       time.Now().UTC(),
	}, seams.Thread{
		ThreadID:        "thr_other_iso",
		UserID:          env.userID,
		SessionID:       env.sessionID,
		AgentName:       "other",
		Kind:            "BOT_MAIN",
		LifecycleStatus: string(LifecycleActive),
		OwnerBotID:      otherBotID,
		CreatedAt:       time.Now().UTC(),
	})

	// Seed USER memory, this BOT's memory, another BOT's memory, a skill, and an MCP binding.
	_, err := env.repo.UpsertUserMemory(ctx, seams.UserMemory{
		UserID:  env.userID,
		Scope:   "USER",
		Key:     "preferred_lang",
		Content: "Bilingual EN/ZH",
	})
	if err != nil {
		t.Fatalf("upsert USER memory: %v", err)
	}
	_, err = env.repo.UpsertUserMemory(ctx, seams.UserMemory{
		UserID:  env.userID,
		Scope:   "BOT",
		BotID:   env.botID,
		Key:     "research_focus",
		Content: "Primary source verification",
	})
	if err != nil {
		t.Fatalf("upsert BOT memory: %v", err)
	}
	_, err = env.repo.UpsertUserMemory(ctx, seams.UserMemory{
		UserID:  env.userID,
		Scope:   "BOT",
		BotID:   otherBotID,
		Key:     "other_secret",
		Content: "MUST_NOT_LEAK_INTO_MAIN",
	})
	if err != nil {
		t.Fatalf("upsert other BOT memory: %v", err)
	}
	_ = env.repo.PublishSkill(ctx, seams.Skill{
		SkillID:     "sk_deep",
		OwnerUserID: env.userID,
		Name:        "deep-research",
		Summary:     "Multi-source verification checklist",
		Enabled:     true,
	})
	if _, err := env.repo.UpsertBotSkillBinding(ctx, seams.BotSkillBinding{UserID: env.userID, BotID: env.botID, SkillID: "sk_deep", Mode: "ATTACHED"}); err != nil {
		t.Fatal(err)
	}
	bot.ProfileJSON = json.RawMessage(`{"bundles":{"mcp:github":{"enabled":true}}}`)
	_ = env.repo.CreateMCPBinding(ctx, seams.MCPBinding{
		BindingID:   "mcp_gh",
		ScopeKind:   "SESSION",
		ScopeID:     env.sessionID,
		UserID:      env.userID,
		Name:        "github",
		Transport:   "STREAMABLE_HTTP",
		EndpointURL: "https://mcp.example.com/github",
		Enabled:     true,
	})

	// Add an active turn with user -> assistant(tool_call) -> tool_result so tail is role:tool.
	lt := seams.LeasedThread{ThreadID: env.threadID, UserID: env.userID, SessionID: env.sessionID}
	_ = env.brain.appendUserMessageEvent(ctx, nil, lt, "trn_ctx_1", "user_message", "Investigate latest releases", 0)
	_ = env.brain.appendAssistantEvent(ctx, nil, lt, "trn_ctx_1", "run_1", &seams.ModelResp{
		ToolCalls: []seams.ModelToolCall{{ID: "tc_a", Name: "web_search", Arguments: json.RawMessage(`{"query":"releases"}`)}},
	})
	_ = env.brain.appendToolResultEvent(ctx, nil, lt, "trn_ctx_1", "run_1", "st_1", "tc_a", "web_search", `[{"url":"https://example.com"}]`, false)

	req, _, err := env.brain.buildContextAndCompactForTurn(ctx, nil, lt, th, bot, "trn_ctx_1", false)
	if err != nil {
		t.Fatalf("buildContextAndCompactForTurn: %v", err)
	}

	// Verify ZERO trailing role:system messages!
	seenNonSystem := false
	for i, m := range req.Messages {
		if m.Role != "system" {
			seenNonSystem = true
		} else if seenNonSystem {
			t.Fatalf("found trailing role:system message at index %d: %q", i, m.Content)
		}
	}
	if req.Messages[len(req.Messages)-1].Role != "tool" {
		t.Fatalf("expected last message to remain role=tool, got %q", req.Messages[len(req.Messages)-1].Role)
	}

	// Verify immutable system prompt (index 0) does NOT contain dynamic runtime context values or memories.
	sys := req.Messages[0].Content
	if strings.Contains(sys, "current_date:") || strings.Contains(sys, "execution_env:") || strings.Contains(sys, "Bilingual EN/ZH") || strings.Contains(sys, "Primary source verification") {
		t.Fatalf("dynamic runtime context polluted immutable system prompt")
	}

	// Verify active user message carries <runtime_context> with date (YYYY-MM-DD, no time-of-day),
	// execution_env, BOTH BOT and USER memories, skills, MCP servers, and NO leaked other-bot memory.
	userMsg := req.Messages[1]
	if userMsg.Role != "user" {
		t.Fatalf("expected user message at index 1, got role=%q", userMsg.Role)
	}
	for _, want := range []string{
		"<runtime_context>",
		"</runtime_context>",
		"current_date: " + time.Now().UTC().Format("2006-01-02"),
		"execution_env: LOCAL",
		"[Bot Memories]",
		"Primary source verification",
		"[Global User Memories]",
		"Bilingual EN/ZH",
		"deep-research",
		"github (STREAMABLE_HTTP)",
		"Investigate latest releases",
	} {
		if !strings.Contains(userMsg.Content, want) {
			t.Fatalf("missing %q in user message runtime_context:\n%s", want, userMsg.Content)
		}
	}
	if strings.Contains(userMsg.Content, "MUST_NOT_LEAK_INTO_MAIN") {
		t.Fatalf("other bot's BOT-scoped memory leaked into this bot's runtime_context")
	}
	// Ensure current_date is day-granularity only (no HH:MM:SS timestamp that would bust L3 KV cache).
	if regexp.MustCompile(`current_date:.*\d{2}:\d{2}`).MatchString(userMsg.Content) {
		t.Fatalf("current_date must be day-granularity only for KV cache stability: %s", userMsg.Content)
	}
}

func TestM1_FiveSectionSystemPromptAndNoConcisely(t *testing.T) {
	mainPrompt := BuildImmutableSystemPrompt(&seams.Bot{BotID: "b1"}, &seams.Thread{Kind: "BOT_MAIN"})
	for _, want := range []string{
		"1. Security & Provenance Discipline",
		"2. Deep Research & Evidence Verification Discipline",
		"3. High-Density Synthesis & Reporting Standard",
		"4. Multi-Bot, Swarm, Memory & Skill Routing Discipline",
		"5. Exact Tool Semantics",
		"web_fetch",
		"artifact_read",
		"exec_pty",
		"skill_load",
		"memory_save",
		"memory_recall",
		"bot_read_history",
		"0-based line number",
		"6000 characters",
	} {
		if !strings.Contains(mainPrompt, want) {
			t.Fatalf("expected 5-section system prompt to contain %q", want)
		}
	}
	if strings.Contains(strings.ToLower(mainPrompt), "concisely") {
		t.Fatalf("system prompt must NOT contain 'concisely'")
	}

	swarmPrompt := BuildImmutableSystemPrompt(nil, &seams.Thread{Kind: "SWARM_WORKER", AgentName: "researcher"})
	if strings.Contains(strings.ToLower(swarmPrompt), "concisely") {
		t.Fatalf("SWARM_WORKER system prompt must NOT contain 'concisely'")
	}
	if !strings.Contains(swarmPrompt, "6000 characters") || !strings.Contains(swarmPrompt, "Assigned Role: researcher") {
		t.Fatalf("SWARM_WORKER prompt missing evidence-rich report instructions or role")
	}
}

func TestM3_StalledCountersExternalTransientVsLogicRepeat(t *testing.T) {
	t.Run("ExternalTransientDoesNotKillAfter2PlusErrors", func(t *testing.T) {
		turn := &seams.Turn{TurnID: "trn_tr"}
		transientRounds := [][]toolCallOutcome{
			{{toolName: "web_fetch", isError: true, errorCode: "WEBFETCH_ERROR", output: "HTTP 403 Forbidden", errDigest: hashDigest("wf:u1:403")}},
			{{toolName: "web_fetch", isError: true, errorCode: "WEBFETCH_ERROR", output: "HTTP 404 Not Found", errDigest: hashDigest("wf:u2:404")}},
			{{toolName: "web_fetch", isError: true, output: "status 429 Too Many Requests", errDigest: hashDigest("wf:u3:429")}},
			{{toolName: "web_search", isError: true, errorCode: "WEBSEARCH_ERROR", output: "i/o timeout", errDigest: hashDigest("ws:q1:timeout")}},
			{{toolName: "fs_read", isError: true, errorCode: "WORKSPACE_OFFLINE", output: "WORKSPACE_OFFLINE: offline", errDigest: hashDigest("fs:offline")}},
			{{toolName: "web_fetch", isError: true, output: "connection reset by peer (503 Service Unavailable)", errDigest: hashDigest("wf:u4:503")}},
		}
		for i, outcomes := range transientRounds {
			stalled, reason := updateStalledCounters(turn, outcomes)
			if stalled {
				t.Fatalf("round %d: external transient error must NOT stall turn (reason=%q, noProgress=%d, sameErr=%d)",
					i+1, reason, turn.NoProgressStreak, turn.SameErrorStreak)
			}
			if turn.NoProgressStreak != 0 {
				t.Fatalf("round %d: expected NoProgressStreak == 0 for external transient error, got %d", i+1, turn.NoProgressStreak)
			}
		}
	})

	t.Run("ThreeIdenticalErrorsStillCaught", func(t *testing.T) {
		turn := &seams.Turn{TurnID: "trn_loop"}
		sameOutcome := []toolCallOutcome{
			{toolName: "web_fetch", isError: true, errorCode: "WEBFETCH_ERROR", output: "HTTP 403 Forbidden", errDigest: hashDigest("wf:same_url:403")},
		}
		for round := 1; round <= 3; round++ {
			stalled, _ := updateStalledCounters(turn, sameOutcome)
			if round < 3 && stalled {
				t.Fatalf("should not stall on round %d", round)
			}
			if round == 3 && !stalled {
				t.Fatalf("expected stalled on 3rd identical error loop, SameErrorStreak=%d", turn.SameErrorStreak)
			}
		}
		if turn.SameErrorStreak != 3 {
			t.Fatalf("expected SameErrorStreak == 3, got %d", turn.SameErrorStreak)
		}
	})

	t.Run("LogicRepeatThresholdRaisedFrom2To5", func(t *testing.T) {
		turn := &seams.Turn{TurnID: "trn_logic"}
		for round := 1; round <= 5; round++ {
			stalled, _ := updateStalledCounters(turn, []toolCallOutcome{
				{
					toolName:  "fs_write",
					isError:   true,
					errorCode: "INVALID_ARGS",
					output:    fmt.Sprintf("bad args round %d", round),
					errDigest: hashDigest(fmt.Sprintf("fs_write:bad:%d", round)),
				},
			})
			if round < 5 && stalled {
				t.Fatalf("should not stall on logic error round %d (threshold is 5)", round)
			}
			if round == 5 && !stalled {
				t.Fatalf("expected stalled on 5th consecutive non-transient no-progress round")
			}
		}
		if turn.NoProgressStreak != 5 {
			t.Fatalf("expected NoProgressStreak == 5, got %d", turn.NoProgressStreak)
		}
	})
}

type fakeWebSearchProvider struct {
	fetchFn func(ctx context.Context, rawURL string, maxBytes int64) (*seams.WebFetchResult, error)
}

func (f *fakeWebSearchProvider) Search(_ context.Context, _ seams.WebSearchReq) ([]seams.WebSearchHit, error) {
	return nil, nil
}

func (f *fakeWebSearchProvider) SearchWithOptions(_ context.Context, _ seams.WebSearchReq) ([]seams.WebSearchHit, error) {
	return nil, nil
}

func (f *fakeWebSearchProvider) FetchClean(ctx context.Context, rawURL string, maxBytes int64) (*seams.WebFetchResult, error) {
	return f.fetchFn(ctx, rawURL, maxBytes)
}

func (f *fakeWebSearchProvider) FetchPage(ctx context.Context, rawURL string, maxBytes int64) (*seams.WebFetchPageResult, error) {
	res, err := f.fetchFn(ctx, rawURL, maxBytes)
	if err != nil {
		return nil, err
	}
	return &seams.WebFetchPageResult{WebFetchResult: *res}, nil
}

func TestM3_BrainSurvivesMultiple403WebFetchesAndEmitsSettlementCode(t *testing.T) {
	env := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()

	env.brain.WebSearch = &fakeWebSearchProvider{
		fetchFn: func(_ context.Context, rawURL string, _ int64) (*seams.WebFetchResult, error) {
			if strings.Contains(rawURL, "blocked") {
				return nil, errors.New("HTTP 403 Forbidden")
			}
			return &seams.WebFetchResult{URL: rawURL, StatusCode: 200, Body: "Verified primary release v2.5.0"}, nil
		},
	}

	urls := []string{
		"https://blocked-1.example.com/a",
		"https://blocked-2.example.com/b",
		"https://blocked-3.example.com/c",
		"https://good.example.com/release",
	}
	for i, u := range urls {
		u := u
		idx := i
		env.model.OnCall(func(_ context.Context, _ seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
			args, _ := json.Marshal(map[string]any{"url": u})
			return &seams.ModelResp{
				ToolCalls: []seams.ModelToolCall{{ID: fmt.Sprintf("tc_wf_%d", idx), Name: "web_fetch", Arguments: args}},
			}, nil
		})
	}
	env.model.OnCall(func(_ context.Context, _ seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{Text: "Final report with v2.5.0 from https://good.example.com/release"}, nil
	})

	if err := env.brain.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = env.brain.Shutdown(context.Background()) }()

	enqueueSubmit(t, env.repo, env.userID, env.threadID, "req_403_resilient", "fetch release notes")
	ev := waitV43Event(t, env, "turn.succeeded")

	var payload map[string]any
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		t.Fatalf("unmarshal turn.succeeded payload: %v", err)
	}
	if payload["settlement_code"] != string(SettlementTerminateSuccess) {
		t.Fatalf("expected settlement_code=%q, got %v", SettlementTerminateSuccess, payload["settlement_code"])
	}
}

func TestM3_MaxStepsDefault40ProfileOverrideSoftLandingAndTurnLimitSettlement(t *testing.T) {
	cfg := BrainConfig{}
	cfg.applyDefaults()
	if cfg.MaxStepsPerTurn != 40 {
		t.Fatalf("expected default MaxStepsPerTurn == 40, got %d", cfg.MaxStepsPerTurn)
	}

	// Test BotProfile.MaxStepsPerTurn override = 4, soft landing injected at stepIter == 2 (maxSteps - 2),
	// and turn_limit settlement_code when all 4 steps are exhausted.
	env := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()

	_, err := env.repo.UpdateBot(ctx, env.userID, env.botID, json.RawMessage(`{"max_steps_per_turn":4}`), nil, nil)
	if err != nil {
		t.Fatalf("UpdateBot: %v", err)
	}

	var softLandingSeenAtStep []int
	var callNum atomic.Int32
	env.model.SetFallback(func(_ context.Context, req seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		step := int(callNum.Add(1)) - 1 // 0-based stepIter
		for _, m := range req.Messages {
			if strings.Contains(m.Content, "Runtime Soft-Landing Notice") {
				softLandingSeenAtStep = append(softLandingSeenAtStep, step)
			}
		}
		return &seams.ModelResp{
			ToolCalls: []seams.ModelToolCall{{
				ID:        fmt.Sprintf("tc_step_%d", step),
				Name:      "fs_read",
				Arguments: json.RawMessage(fmt.Sprintf(`{"path":"file_%d.txt"}`, step)),
			}},
		}, nil
	})

	if err := env.brain.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = env.brain.Shutdown(context.Background()) }()

	enqueueSubmit(t, env.repo, env.userID, env.threadID, "req_soft_land", "keep exploring")
	ev := waitV43Event(t, env, "turn.failed")

	if got := int(callNum.Load()); got != 4 {
		t.Fatalf("expected BotProfile.MaxStepsPerTurn=4 to cap loop at 4 calls, got %d", got)
	}
	if len(softLandingSeenAtStep) == 0 || softLandingSeenAtStep[0] != 2 {
		t.Fatalf("expected soft-landing reminder first at stepIter=2 (maxSteps-2), got %v", softLandingSeenAtStep)
	}

	var payload map[string]any
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		t.Fatalf("unmarshal turn.failed payload: %v", err)
	}
	if payload["settlement_code"] != string(SettlementTurnLimit) {
		t.Fatalf("expected settlement_code=%q, got %v", SettlementTurnLimit, payload["settlement_code"])
	}
}

func TestM3_ConcurrencyClassesParallelCapAndExclusiveSerial(t *testing.T) {
	// 1. Verify classification table.
	for _, name := range []string{
		"fs_read", "fs_tree", "fs_search", "artifact_read",
		"web_search", "web_fetch", "tools_search", "tools_describe",
		"brain.load_skill", "skill_load", "brain.recall_memory", "brain.bot_read_history",
	} {
		if got := ClassifyToolConcurrency(name); got != ClassReadParallel {
			t.Fatalf("ClassifyToolConcurrency(%q) = %s, want %s", name, got, ClassReadParallel)
		}
	}
	for _, name := range []string{"fs_write", "apply_patch"} {
		if got := ClassifyToolConcurrency(name); got != ClassScopedWrite {
			t.Fatalf("ClassifyToolConcurrency(%q) = %s, want %s", name, got, ClassScopedWrite)
		}
	}
	for _, name := range []string{"exec", "exec_pty", "codemode_exec", "swarm_spawn", "swarm_wait", "bot_dispatch", "ask_question", "mcp.srv.do"} {
		if got := ClassifyToolConcurrency(name); got != ClassExclusive {
			t.Fatalf("ClassifyToolConcurrency(%q) = %s, want %s", name, got, ClassExclusive)
		}
	}

	// 2. Verify CLASS_READ_PARALLEL runs concurrently with semaphore cap 8 (12 fs_read calls).
	env := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	th, _ := env.repo.GetThread(ctx, env.threadID)
	bot, _ := env.repo.GetBot(ctx, env.userID, env.botID)
	lt := seams.LeasedThread{ThreadID: env.threadID, UserID: env.userID, SessionID: env.sessionID}
	tc := &toolExecCtx{
		thread:        th,
		bot:           bot,
		turn:          &seams.Turn{TurnID: "trn_conc"},
		activeRun:     &ActiveRun{RunID: "run_conc"},
		approvedSteps: map[string]string{},
	}

	var curRead, peakRead atomic.Int32
	env.execHost.callFn = func(_ context.Context, _ string, frame *handsv1.HostFrame) (*seams.DaemonResult, error) {
		c := curRead.Add(1)
		for {
			prev := peakRead.Load()
			if c <= prev || peakRead.CompareAndSwap(prev, c) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
		curRead.Add(-1)
		return &seams.DaemonResult{Status: "COMPLETED", PayloadJSON: []byte(`{"ok":true}`)}, nil
	}

	readCalls := make([]seams.ModelToolCall, 12)
	for i := range readCalls {
		readCalls[i] = seams.ModelToolCall{
			ID:        fmt.Sprintf("rc_%d", i),
			Name:      "fs_read",
			Arguments: json.RawMessage(fmt.Sprintf(`{"path":"f%d.txt"}`, i)),
		}
	}
	outcomes, parked, hitUnk, err := env.brain.executeToolBatch(ctx, nil, lt, tc, 0, readCalls)
	if err != nil || parked || hitUnk || len(outcomes) != 12 {
		t.Fatalf("read batch failed: err=%v parked=%v unk=%v len=%d", err, parked, hitUnk, len(outcomes))
	}
	if peak := peakRead.Load(); peak < 2 || peak > readParallelMaxConcurrency {
		t.Fatalf("expected CLASS_READ_PARALLEL peak concurrency in [2, %d], got %d", readParallelMaxConcurrency, peak)
	}

	// 3. Verify CLASS_EXCLUSIVE (exec) runs strictly serially in exact call order.
	var curExec, peakExec atomic.Int32
	var execOrderMu sync.Mutex
	var execOrder []string
	env.execHost.callFn = func(_ context.Context, _ string, frame *handsv1.HostFrame) (*seams.DaemonResult, error) {
		c := curExec.Add(1)
		for {
			prev := peakExec.Load()
			if c <= prev || peakExec.CompareAndSwap(prev, c) {
				break
			}
		}
		cmd := ""
		if frame.Exec != nil && len(frame.Exec.Argv) > 0 {
			cmd = frame.Exec.Argv[len(frame.Exec.Argv)-1]
		}
		execOrderMu.Lock()
		execOrder = append(execOrder, "start:"+cmd)
		execOrderMu.Unlock()
		time.Sleep(20 * time.Millisecond)
		execOrderMu.Lock()
		execOrder = append(execOrder, "end:"+cmd)
		execOrderMu.Unlock()
		curExec.Add(-1)
		return &seams.DaemonResult{Status: "COMPLETED", PayloadJSON: []byte(`{"exit_code":0}`)}, nil
	}

	execCalls := []seams.ModelToolCall{
		{ID: "ex_1", Name: "exec", Arguments: json.RawMessage(`{"command":"echo first"}`)},
		{ID: "ex_2", Name: "exec", Arguments: json.RawMessage(`{"command":"echo second"}`)},
		{ID: "ex_3", Name: "exec", Arguments: json.RawMessage(`{"command":"echo third"}`)},
	}
	outcomes, parked, hitUnk, err = env.brain.executeToolBatch(ctx, nil, lt, tc, 1, execCalls)
	if err != nil || parked || hitUnk || len(outcomes) != 3 {
		t.Fatalf("exclusive batch failed: err=%v parked=%v unk=%v len=%d", err, parked, hitUnk, len(outcomes))
	}
	if peak := peakExec.Load(); peak != 1 {
		t.Fatalf("CLASS_EXCLUSIVE must never overlap; expected peak concurrency == 1, got %d", peak)
	}
	wantOrder := []string{
		"start:echo first", "end:echo first",
		"start:echo second", "end:echo second",
		"start:echo third", "end:echo third",
	}
	if strings.Join(execOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("CLASS_EXCLUSIVE order violated: got %v, want %v", execOrder, wantOrder)
	}
}

func TestM3_LosslessSixSectionCompactionPreservesURLsVersionsAndArtifactIDs(t *testing.T) {
	// Construct a long assistant message (> 500 runes) with version numbers + URLs
	// AND a long tool_result (> 2500 runes) whose artifact_id and critical URLs sit well past rune 1500.
	padding := strings.Repeat("detailed architectural evidence and benchmark commentary ", 40) // > 2200 chars
	toolPayload := fmt.Sprintf(
		"Release analysis start: Claude Code v2.4.1 benchmark latency 142ms.\n%s\n"+
			"Primary documentation: https://docs.anthropic.com/en/release-notes/2026-12-01\n"+
			"GitHub Release: https://github.com/anthropics/claude-code/releases/tag/v2.4.1\n"+
			`{"spilled":true,"artifact_id":"art_spill_report_998877","total_bytes":128000}`,
		padding,
	)

	older := []seams.ChatMessage{
		{Role: "user", Content: "Audit release v2.4.1 and preserve all primary URLs and artifact IDs."},
		{Role: "assistant", Content: "Fetched primary release page and verified version v2.4.1 with 142ms p95 latency at https://docs.anthropic.com/en/release-notes/2026-12-01. " + strings.Repeat("context ", 40)},
		{Role: "tool", Name: "web_fetch", ToolCallID: "tc_1", Content: toolPayload},
	}

	// 1. Check lossless transcript formatting directly (no 200-char chopping!).
	transcript := formatChatTranscriptForCompaction(older, compactInputBudgetTokens)
	for _, mustKeep := range []string{
		"v2.4.1",
		"142ms",
		"https://docs.anthropic.com/en/release-notes/2026-12-01",
		"https://github.com/anthropics/claude-code/releases/tag/v2.4.1",
		"art_spill_report_998877",
	} {
		if !strings.Contains(transcript, mustKeep) {
			t.Fatalf("compaction transcript lost %q:\n%s", mustKeep, transcript)
		}
	}

	// 2. Check deterministic fallback summary preserves everything too.
	det := deterministicChatSummary(older)
	for _, mustKeep := range []string{
		"v2.4.1",
		"https://github.com/anthropics/claude-code/releases/tag/v2.4.1",
		"art_spill_report_998877",
	} {
		if !strings.Contains(det, mustKeep) {
			t.Fatalf("deterministic compaction summary lost %q", mustKeep)
		}
	}

	// 3. Check summarizeOlderHistory sends the 6-section lossless prompt + lossless transcript to LLM.
	env := setupTestEnv(t, "CLOUD", nil)
	var gotSysPrompt, gotUserPrompt string
	env.model.OnCall(func(_ context.Context, req seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		if len(req.Messages) >= 2 {
			gotSysPrompt = req.Messages[0].Content
			gotUserPrompt = req.Messages[1].Content
		}
		return &seams.ModelResp{Text: "1. Goal\n2. Verified Facts: v2.4.1 https://docs.anthropic.com/en/release-notes/2026-12-01\n3. Artifacts: art_spill_report_998877\n4. Excluded\n5. Multi-Bot\n6. Next Steps"}, nil
	})

	lt := seams.LeasedThread{ThreadID: env.threadID, UserID: env.userID, SessionID: env.sessionID}
	summary := env.brain.summarizeOlderHistory(t.Context(), lt, nil, "fake-model", older)
	for _, sec := range []string{
		"1. Goal & Constraints",
		"2. Verified Facts & Evidence",
		"3. File Paths, Artifact IDs & Changes",
		"4. Excluded Options & Failed/Unreachable Sources",
		"5. Multi-Bot / Swarm Delegation Status",
		"6. Next Steps",
	} {
		if !strings.Contains(gotSysPrompt, sec) {
			t.Fatalf("compaction system prompt missing section %q", sec)
		}
	}
	if !strings.Contains(gotUserPrompt, "art_spill_report_998877") || !strings.Contains(gotUserPrompt, "https://github.com/anthropics/claude-code/releases/tag/v2.4.1") {
		t.Fatalf("compaction LLM user prompt lost artifact_id or URL")
	}
	if !strings.Contains(summary, "art_spill_report_998877") {
		t.Fatalf("expected summarized output returned verbatim, got %q", summary)
	}
}
