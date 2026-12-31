package core

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func runV43(t *testing.T, e *testEnv, input string) {
	t.Helper()
	enqueueSubmit(t, e.repo, e.userID, e.threadID, "submit", input)
	if err := e.brain.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.brain.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
}
func waitV43Event(t *testing.T, e *testEnv, kind string) seams.ThreadEvent {
	t.Helper()
	var found seams.ThreadEvent
	waitUntil(t, 3*time.Second, kind, func() bool {
		events, _ := e.repo.ListThreadEvents(t.Context(), e.threadID, 0, true, 100)
		for _, ev := range events {
			if ev.Kind == kind {
				found = ev
				return true
			}
		}
		return false
	})
	return found
}
func TestV43CreateProposalProgressAndUsage(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	e.model.OnCall(func(_ context.Context, _ seams.ModelReq, emit func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		if err := emit(seams.ModelChunk{Kind: "usage", In: 12, CachedTokens: 4, Out: 7, ReasoningTokens: 3, TotalTokens: 19}); err != nil {
			return nil, err
		}
		return &seams.ModelResp{TokensIn: 12, TokensOut: 7, ToolCalls: []seams.ModelToolCall{{ID: "proposal", Name: "bot_dispatch", Arguments: json.RawMessage(`{"action":"create","target_slug":"reviewer","role_prompt":"check code","model":"demo","reasoning_effort":"high"}`)}}}, nil
	})
	runV43(t, e, "create a reviewer")
	waitV43Event(t, e, "turn.waiting")
	items, err := e.repo.ListUserInboxItems(ctx, e.userID, "OPEN")
	if err != nil || len(items) != 1 || items[0].Kind != "BOT_CREATE_PROPOSAL" || items[0].Title != "Create persistent Bot: reviewer" {
		t.Fatal(items, err)
	}
	var p map[string]string
	if json.Unmarshal(items[0].PayloadJSON, &p) != nil || p["slug"] != "reviewer" || p["instructions"] != "check code" || p["reasoning_effort"] != "high" || p["model"] != "demo" {
		t.Fatal(p)
	}
	if bots, _ := e.repo.ListBots(ctx, e.userID, e.sessionID); len(bots) != 1 {
		t.Fatal("created without confirmation")
	}
	if step, err := e.repo.GetToolStep(ctx, p["step_id"]); err != nil || step.Status != "WAITING_APPROVAL" {
		t.Fatal(step, err)
	}
	if inter, err := e.repo.GetInteraction(ctx, p["interaction_id"]); err != nil || inter.Status != "PENDING" {
		t.Fatal(inter, err)
	}
	bot, _ := e.repo.GetBot(ctx, e.userID, e.botID)
	if !strings.Contains(string(bot.ProgressJSON), "WAITING") {
		t.Fatal(string(bot.ProgressJSON))
	}
	entries, err := e.cache.ReadDeltaStream(ctx, e.threadID, "0-0", time.Millisecond)
	if err != nil || len(entries) == 0 {
		t.Fatal(entries, err)
	}
	var delta seams.ModelUsage
	if json.Unmarshal(entries[0].Payload, &delta) != nil || delta != (seams.ModelUsage{TokensIn: 12, TokensOut: 7, CachedTokens: 4, ReasoningTokens: 3, TotalTokens: 19}) {
		t.Fatal(string(entries[0].Payload))
	}
	if err := e.policy.ResolveInboxItem(ctx, seams.Principal{Origin: seams.OriginHuman, UserID: e.userID}, items[0].ItemID, []byte(`{"decision":"DENY"}`)); err != nil {
		t.Fatal(err)
	}
	ev := waitV43Event(t, e, "turn.succeeded")
	var terminal struct{ Usage seams.ModelUsage }
	if json.Unmarshal(ev.Payload, &terminal) != nil || terminal.Usage != (seams.ModelUsage{TokensIn: 22, TokensOut: 12, CachedTokens: 4, ReasoningTokens: 3, TotalTokens: 34}) {
		t.Fatal(string(ev.Payload))
	}
	feed, _ := e.repo.ListUserFeed(ctx, e.userID, 0, 50)
	var statuses []string
	var final botProgress
	for _, f := range feed {
		if f.Kind == "bot.progress" {
			var v botProgress
			if json.Unmarshal(f.Payload, &v) != nil {
				t.Fatal(f)
			}
			statuses = append(statuses, v.Status+":"+v.Action)
			final = v
		}
	}
	if strings.Join(statuses, ",") != "RUNNING:thinking,RUNNING:dispatching_peers,WAITING:,RUNNING:thinking,IDLE:" {
		t.Fatal(statuses)
	}
	events, err := e.repo.ListThreadEvents(ctx, e.threadID, 0, true, 100)
	var replies int64
	var last string
	for _, event := range events {
		if event.PublicReply() {
			replies++
			last = event.CreatedAt.Format(time.RFC3339Nano)
		}
	}
	if err != nil || replies != 1 || final.LastReplySeq != replies || final.LastReplyAt != last {
		t.Fatal(err, final)
	}
}

func TestV43DynamicToolsAndMemoryTail(t *testing.T) {
	e := setupTestEnv(t, "LOCAL", nil)
	ctx := t.Context()
	bot, _ := e.repo.GetBot(ctx, e.userID, e.botID)
	th, _ := e.repo.GetThread(ctx, e.threadID)
	bot.ProfileJSON = json.RawMessage(`{"system_prompt":"base","instructions":"be concise"}`)
	tc := &toolExecCtx{thread: th, bot: bot, turn: &seams.Turn{TurnID: "t"}, activeRun: &ActiveRun{RunID: "run"}}
	call := func(name, args string) string {
		t.Helper()
		resp, err := e.brain.dispatchToolCall(ctx, nil, tc, name, "", 1, name, json.RawMessage(args))
		if err != nil || resp == nil || resp.IsError {
			t.Fatalf("%s: %+v %v", name, resp, err)
		}
		return resp.Output
	}
	if err := e.brain.appendUserMessageEvent(ctx, nil, seams.LeasedThread{ThreadID: e.threadID, UserID: e.userID}, "t", "user_message", "previous question", 0); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.PublishSkill(ctx, seams.Skill{SkillID: "s", OwnerUserID: e.userID, Enabled: true, Name: "lint", Summary: "run vet"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.UpsertBotSkillBinding(ctx, seams.BotSkillBinding{UserID: e.userID, BotID: e.botID, SkillID: "s", Mode: "ATTACHED"}); err != nil {
		t.Fatal(err)
	}
	search := call("tools_search", `{"query":"brain."}`)
	desc := call("tools_describe", `{"names":["brain.remember","brain.recall_memory","brain.bot_read_history","brain.load_skill","brain.schedule"]}`)
	for _, name := range []string{"brain.remember", "brain.recall_memory", "brain.bot_read_history", "brain.load_skill", "brain.schedule"} {
		if !strings.Contains(search, name) || !strings.Contains(desc, name) {
			t.Fatal(search, desc)
		}
	}
	call("brain.remember", `{"key":"language","content":"Portuguese"}`)
	if !strings.Contains(call("brain.recall_memory", `{"query":"language"}`), "Portuguese") || !strings.Contains(call("brain.bot_read_history", `{}`), "previous question") || !strings.Contains(call("brain.load_skill", `{"name":"lint"}`), "run vet") {
		t.Fatal("missing dynamic result")
	}
	req, _, err := e.brain.buildContextAndCompact(ctx, nil, seams.LeasedThread{UserID: e.userID, ThreadID: e.threadID}, th, bot, false)
	if err != nil {
		t.Fatal(err)
	}
	first, last := req.Messages[0].Content, req.Messages[len(req.Messages)-1].Content
	if len(req.Tools) != len(FixedBuiltinToolNames) || !strings.Contains(first, "be concise") || strings.Contains(first, "Portuguese") || !strings.Contains(last, "<runtime_context>") || !strings.Contains(last, "Portuguese") {
		t.Fatal(first, last)
	}
	_, err = e.brain.dispatchToolCall(ctx, nil, tc, "routine", "", 1, "brain.schedule", json.RawMessage(`{"cron_expr":"0 9 * * *","prompt":"report"}`))
	if !errors.Is(err, seams.ErrParked) {
		t.Fatal(err)
	}
	items, _ := e.repo.ListUserInboxItems(ctx, e.userID, "OPEN")
	if len(items) != 1 || items[0].Kind != "ROUTINE_CREATE_PROPOSAL" {
		t.Fatal(items)
	}
}

func TestV43WorkspaceAndPolicyScope(t *testing.T) {
	e := setupTestEnv(t, "LOCAL", nil)
	ctx := t.Context()
	th, _ := e.repo.GetThread(ctx, e.threadID)
	bot, _ := e.repo.GetBot(ctx, e.userID, e.botID)
	tc := &toolExecCtx{thread: th, bot: bot, turn: &seams.Turn{TurnID: "t", TargetWorkspaceID: e.wsID}, activeRun: &ActiveRun{RunID: "run"}}
	patch := func(id string) error {
		_, err := e.brain.dispatchToolCall(ctx, nil, tc, id, "", 1, "apply_patch", json.RawMessage(`{"patch":"example","workspace":"CLOUD"}`))
		return err
	}
	th.Kind = "SWARM_WORKER"
	if err := patch("worker"); err == nil || !strings.Contains(err.Error(), "workspace_mount") {
		t.Fatal(err)
	}
	th.Kind = "BOT_MAIN"
	if err := patch("main"); err != nil {
		t.Fatal(err)
	}
	if frames := e.execHost.callFrames; len(frames) != 1 || !frames[0].Fs.RefuseUnread || frames[0].WorkspaceID != e.wsID {
		t.Fatal(frames)
	}
	_, err := e.brain.dispatchToolCall(ctx, nil, tc, "exec", "", 1, "exec", json.RawMessage(`{"command":"git push"}`))
	if !errors.Is(err, seams.ErrParked) {
		t.Fatal(err)
	}
	items, _ := e.repo.ListUserInboxItems(ctx, e.userID, "OPEN")
	if err := e.policy.ResolveInboxItem(ctx, seams.Principal{Origin: seams.OriginHuman, UserID: e.userID}, items[0].ItemID, []byte(`{"decision":"ALWAYS_ALLOW_IN_SESSION"}`)); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{e.botID, e.wsID}, {"peer", e.wsID}, {e.botID, "other"}} {
		tc.bot.BotID, tc.workspaceID = pair[0], pair[1]
		if e.policy.hasSessionAlwaysAllow(withToolExecCtx(ctx, tc), e.userID, e.sessionID, "exec") != (pair[0] == e.botID && pair[1] == e.wsID) {
			t.Fatal(pair)
		}
	}
}

func TestV43NoFabricatedCompletion(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	e.model.SetFallback(func(context.Context, seams.ModelReq, func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{Text: "I ran go test and all tests passed", TokensOut: 7}, nil
	})
	runV43(t, e, "Please run go test ./...")
	ev := waitV43Event(t, e, "turn.failed")
	if e.model.CallCount() != 2 || !strings.Contains(string(ev.Payload), "UNVERIFIED") || !strings.Contains(string(ev.Payload), `"tokens_out":14`) {
		t.Fatal(string(ev.Payload))
	}
}

func TestV43RoutineAndOutbox(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	now := time.Now().UTC()
	r, err := e.repo.CreateRoutine(ctx, seams.Routine{UserID: e.userID, BotID: e.botID, CronExpr: "*/5 * * * *", Prompt: "report", Enabled: true, NextFireAt: now})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.brain.fireRoutine(ctx, *r, now); err != nil {
			t.Fatal(err)
		}
	}
	pending, _ := e.repo.ListPendingInbox(ctx, e.threadID, 10)
	if len(pending) != 1 || pending[0].TurnID == "" || pending[0].SenderKind == "HUMAN" {
		t.Fatal(pending)
	}
	updated, _ := e.repo.GetRoutine(ctx, e.userID, r.RoutineID)
	if !updated.NextFireAt.After(now) || updated.NextFireAt.Minute()%5 != 0 {
		t.Fatal(updated)
	}
	box, err := secretbox.New(t.Name())
	if err != nil {
		t.Fatal(err)
	}
	enc, err := box.Encrypt("fixture")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mac := hmac.New(sha256.New, []byte("fixture"))
		_, _ = io.Copy(mac, r.Body)
		if r.Header.Get("X-Lyon-Signature-256") != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
			t.Error("invalid webhook signature")
		}
		if r.Method != "POST" || r.Header.Get("Idempotency-Key") != "notice" {
			t.Error("invalid notification")
		}
		w.WriteHeader(204)
	}))
	defer server.Close()
	if _, err = e.repo.UpsertUserWebhook(ctx, seams.UserWebhook{UserID: e.userID, Enabled: true, URL: server.URL, Channel: "test", SecretRef: enc}); err != nil {
		t.Fatal(err)
	}
	if err = e.repo.EnqueueNotification(ctx, seams.NotificationItem{UserID: e.userID, NotifID: "notice", Payload: json.RawMessage(`{"ok":true}`), NextTryAt: now}); err != nil {
		t.Fatal(err)
	}
	WebhookDelivery{Repo: e.repo}.deliverNotifications(ctx, server.Client(), now)
	now = now.Add(time.Minute)
	if items, err := e.repo.ListPendingNotifications(ctx, now, 10); err != nil || len(items) != 1 {
		t.Fatal("signed notification must remain pending without a key", err)
	}
	WebhookDelivery{Repo: e.repo, Decrypt: box.Decrypt}.deliverNotifications(ctx, server.Client(), now)
	if items, err := e.repo.ListPendingNotifications(ctx, now, 10); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
}

func TestBotDispatchBatchSpawnAndAutoWake(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()

	args, _ := json.Marshal(map[string]any{
		"action": "spawn",
		"bots": []map[string]any{
			{"slug": "security", "instructions": "Focus on security", "task": "Investigate Anthropic security"},
			{"slug": "coding", "instructions": "Focus on languages", "task": "Investigate Rust migration"},
			{"slug": "review", "instructions": "Focus on code review", "task": "Investigate code review"},
		},
	})
	e.model.OnThreadCall(e.threadID, func(_ context.Context, _ seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{
			ToolCalls: []seams.ModelToolCall{{ID: "tc_spawn_bots", Name: "bot_dispatch", Arguments: args}},
		}, nil
	})
	e.model.OnThreadCall(e.threadID, func(_ context.Context, _ seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{Text: "Spawned @security, @coding, @review"}, nil
	})

	runV43(t, e, "用三个 bot 分别调查 security、coding、review")
	waitV43Event(t, e, "turn.succeeded")

	bots, err := e.repo.ListBots(ctx, e.userID, e.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(bots) != 4 { // main + 3 spawned
		t.Fatalf("expected 4 active bots (main + 3 spawned), got %d", len(bots))
	}
	slugs := map[string]seams.Bot{}
	for _, bt := range bots {
		slugs[bt.Slug] = bt
	}
	for _, want := range []string{"security", "coding", "review"} {
		bt, ok := slugs[want]
		if !ok {
			t.Fatalf("missing spawned bot %q", want)
		}
		profile := ParseBotProfile(bt.ProfileJSON)
		if profile.Instructions == "" || profile.RolePrompt != "" {
			t.Fatalf("expected only instructions in spawned profile for %s", want)
		}
		waitUntil(t, 3*time.Second, "bot "+want+" ran its dispatched task", func() bool {
			turns, _ := e.repo.ListTurnsByThread(ctx, bt.ThreadID)
			return len(turns) == 1 && turns[0].Status == string(TurnSucceeded)
		})
	}
}

func TestBotDispatchCrossSessionLookup(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()

	// Create a persistent bot in an OLDER session (different from e.sessionID!)
	oldBot := seams.Bot{
		BotID:           "bot_old_sec",
		UserID:          e.userID,
		SessionID:       "ses_previous_run",
		ThreadID:        "th_old_sec",
		MainThreadID:    "th_old_sec",
		Slug:            "security",
		LifecycleStatus: "ACTIVE",
		ProgressJSON:    json.RawMessage(`{"status":"IDLE","summary":"ready"}`),
		CreatedAt:       time.Now().UTC(),
	}
	oldThread := seams.Thread{
		ThreadID:        "th_old_sec",
		UserID:          e.userID,
		SessionID:       "ses_previous_run",
		AgentName:       "security",
		Kind:            "BOT_MAIN",
		LifecycleStatus: "ACTIVE",
		OwnerBotID:      oldBot.BotID,
		CreatedAt:       time.Now().UTC(),
	}
	if err := e.repo.CreateBot(ctx, oldBot, oldThread); err != nil {
		t.Fatal(err)
	}

	// bot_dispatch(list) and bot_dispatch(send) from e.sessionID MUST find "security" across sessions!
	listArgs := json.RawMessage(`{"action":"list"}`)
	sendArgs := json.RawMessage(`{"action":"send","target_slug":"security","message":"audit cross session"}`)
	e.model.OnThreadCall(e.threadID, func(_ context.Context, _ seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{
			ToolCalls: []seams.ModelToolCall{
				{ID: "tc_list", Name: "bot_dispatch", Arguments: listArgs},
				{ID: "tc_send", Name: "bot_dispatch", Arguments: sendArgs},
			},
		}, nil
	})
	e.model.OnThreadCall(e.threadID, func(_ context.Context, _ seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{Text: "dispatched to existing @security"}, nil
	})

	runV43(t, e, "发任务给 @security")
	waitV43Event(t, e, "turn.succeeded")

	waitUntil(t, 3*time.Second, "cross-session @security received and executed turn", func() bool {
		turns, _ := e.repo.ListTurnsByThread(ctx, oldThread.ThreadID)
		return len(turns) == 1 && turns[0].Status == string(TurnSucceeded)
	})
}

func TestBotDispatchAutoSynthesizesOnMainAfterAllPeersFinish(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()

	spawnArgs, _ := json.Marshal(map[string]any{
		"action": "spawn",
		"bots": []map[string]any{
			{"slug": "sec", "task": "check security"},
			{"slug": "lang", "task": "check languages"},
		},
	})
	var mainSawBatchReport bool
	e.model.OnThreadCall(e.threadID, func(_ context.Context, _ seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{
			ToolCalls: []seams.ModelToolCall{{ID: "tc_batch", Name: "bot_dispatch", Arguments: spawnArgs}},
		}, nil
	})
	e.model.OnThreadCall(e.threadID, func(_ context.Context, _ seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{Text: "Dispatched to @sec and @lang"}, nil
	})
	e.model.OnThreadCall(e.threadID, func(_ context.Context, req seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		// 3rd call MUST be the automatic wakeup with consolidated bot_batch_report!
		for _, m := range req.Messages {
			if strings.Contains(m.Content, "bot_batch_report") && strings.Contains(m.Content, "@sec") && strings.Contains(m.Content, "@lang") {
				mainSawBatchReport = true
			}
		}
		return &seams.ModelResp{Text: "FINAL_SYNTHESIS: combined sec + lang findings"}, nil
	})

	runV43(t, e, "派两个 bot 调查完总结给我")

	// Wait for @main to complete BOTH its dispatch turn AND its automatic synthesis wakeup turn!
	waitUntil(t, 5*time.Second, "@main auto-woke with consolidated batch report and produced final synthesis", func() bool {
		turns, _ := e.repo.ListTurnsByThread(ctx, e.threadID)
		if len(turns) < 2 {
			return false
		}
		for _, tn := range turns {
			if tn.Status != string(TurnSucceeded) {
				return false
			}
		}
		return true
	})
	if !mainSawBatchReport {
		t.Fatal("expected @main to receive consolidated bot_batch_report containing @sec and @lang")
	}
	events, _ := e.repo.ListThreadEvents(ctx, e.threadID, 0, true, 100)
	foundFinal := false
	for _, ev := range events {
		if ev.Kind == "assistant_message" && strings.Contains(string(ev.Payload), "FINAL_SYNTHESIS") {
			foundFinal = true
		}
	}
	if !foundFinal {
		t.Fatal("missing FINAL_SYNTHESIS assistant_message on @main thread")
	}
}
