package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestM2_ArtifactReadAndExecPty(t *testing.T) {
	env := setupTestEnv(t, "LOCAL", nil)
	ctx := t.Context()
	memArt := s3.NewMemoryArtifactStore("http://mem")
	env.brain.Artifacts = memArt

	// Store a 30-line artifact and read via artifact_read (offset/limit + query)
	var lines []string
	for i := 1; i <= 30; i++ {
		lines = append(lines, "line-"+string(rune('0'+i/10))+string(rune('0'+i%10))+" payload")
	}
	lines[14] = "NEEDLE_VERSION=v4.4.0 https://example.com/spec"
	raw := []byte(strings.Join(lines, "\n"))
	key := "users/" + env.userID + "/reports/art_r1/report.md"
	if err := memArt.PutObject(ctx, env.userID, key, raw); err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	if err := env.repo.CreateArtifact(ctx, seams.Artifact{
		ArtifactID: "art_r1",
		UserID:     env.userID,
		Kind:       "REPORT",
		Filename:   "report.md",
		SizeBytes:  int64(len(raw)),
		ContentSHA: "abc",
		OSSKey:     key,
	}); err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}

	resp, err := env.brain.execArtifactRead(ctx, &middleware.ToolReq{
		UserID:   env.userID,
		ToolName: "artifact_read",
		ArgsJSON: json.RawMessage(`{"artifact_id":"art_r1","query":"NEEDLE_VERSION"}`),
	})
	if err != nil || resp.IsError || !strings.Contains(resp.Output, "L15: NEEDLE_VERSION=v4.4.0") {
		t.Fatalf("artifact_read query failed: resp=%+v err=%v", resp, err)
	}

	// Verify exec_pty poll/write/kill frames reach ExecHost cleanly
	var ops []handsv1.ExecOp
	killed := false
	env.execHost.callFn = func(_ context.Context, _ string, frame *handsv1.HostFrame) (*seams.DaemonResult, error) {
		if frame.Exec != nil {
			ops = append(ops, frame.Exec.Op)
			return &seams.DaemonResult{Status: "COMPLETED", PayloadJSON: []byte(`{"output":"ok"}`)}, nil
		}
		if frame.Cancel != nil && frame.Cancel.TargetStepID == "pty_1" {
			killed = true
			return &seams.DaemonResult{Status: "COMPLETED"}, nil
		}
		return &seams.DaemonResult{Status: "COMPLETED"}, nil
	}
	for _, arg := range []string{
		`{"op":"poll","handle":"pty_1","output_offset":12}`,
		`{"op":"write","handle":"pty_1","input":"ls\n"}`,
		`{"op":"kill","handle":"pty_1"}`,
	} {
		r, err := env.brain.execPtyTool(ctx, &middleware.ToolReq{
			UserID:      env.userID,
			ThreadID:    env.threadID,
			WorkspaceID: env.wsID,
			ToolName:    "exec_pty",
			ArgsJSON:    json.RawMessage(arg),
		})
		if err != nil || r.IsError {
			t.Fatalf("exec_pty(%s) failed: resp=%+v err=%v", arg, r, err)
		}
	}
	if len(ops) != 2 || ops[0] != handsv1.ExecOpPtyAttach || ops[1] != handsv1.ExecOpPtyWrite || !killed {
		t.Fatalf("unexpected exec_pty ops=%v killed=%v", ops, killed)
	}
}

func TestM4_DualChannelReportArtifactAndTimeoutSweep(t *testing.T) {
	env := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	memArt := s3.NewMemoryArtifactStore("http://mem")
	env.brain.Artifacts = memArt

	// Create 2 peer bots
	now := time.Now().UTC()
	for _, slug := range []string{"peer-fast", "peer-slow"} {
		bid := "bot_" + slug
		tid := "th_" + slug
		if err := env.repo.CreateBot(ctx, seams.Bot{
			BotID: bid, UserID: env.userID, SessionID: env.sessionID, ThreadID: tid, MainThreadID: tid,
			Slug: slug, LifecycleStatus: "ACTIVE", CreatedAt: now,
		}, seams.Thread{
			ThreadID: tid, UserID: env.userID, SessionID: env.sessionID, AgentName: slug, Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE", OwnerBotID: bid, CreatedAt: now,
		}); err != nil {
			t.Fatalf("CreateBot %s: %v", slug, err)
		}
	}

	// Sender turn already finished dispatching
	if err := env.repo.CreateTurn(ctx, nil, seams.Turn{
		TurnID: "trn_src", UserID: env.userID, ThreadID: env.threadID, Status: "SUCCEEDED", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTurn: %v", err)
	}

	past := now.Add(-10 * time.Second)
	future := now.Add(10 * time.Minute)
	if _, err := env.repo.CreateBotDispatch(ctx, seams.BotDispatch{
		DispatchID: "dsp_fast", UserID: env.userID, SenderBotID: env.botID, SourceTurnID: "trn_src",
		TargetBotID: "bot_peer-fast", TargetTurnID: "trn_fast", RequestID: "r_fast", Status: "RUNNING", DeadlineAt: &future,
	}); err != nil {
		t.Fatalf("CreateBotDispatch fast: %v", err)
	}
	if _, err := env.repo.CreateBotDispatch(ctx, seams.BotDispatch{
		DispatchID: "dsp_slow", UserID: env.userID, SenderBotID: env.botID, SourceTurnID: "trn_src",
		TargetBotID: "bot_peer-slow", RequestID: "r_slow", Status: "RUNNING", DeadlineAt: &past,
	}); err != nil {
		t.Fatalf("CreateBotDispatch slow: %v", err)
	}

	// Fast peer completes with a 18,000-char report -> must persist REPORT artifact & keep 16,000-rune summary
	longReport := strings.Repeat("A", 9000) + "\nMIDDLE_FACT=42\n" + strings.Repeat("Z", 9000)
	fastBot, _ := env.repo.GetBot(ctx, env.userID, "bot_peer-fast")
	fastTh, _ := env.repo.GetThread(ctx, fastBot.ThreadID)
	env.brain.finalizeBotDispatches(ctx, seams.LeasedThread{
		ThreadID: fastBot.ThreadID, UserID: env.userID, SessionID: env.sessionID,
	}, fastTh, fastBot, "trn_fast", "SUCCEEDED", longReport)

	dspFast, err := env.repo.GetBotDispatch(ctx, "dsp_fast")
	if err != nil {
		t.Fatalf("GetBotDispatch fast: %v", err)
	}
	if dspFast.ReportArtifactID == "" || dspFast.OutcomeCode != "OK" {
		t.Fatalf("expected REPORT artifact and OutcomeCode=OK, got %+v", dspFast)
	}
	if len([]rune(dspFast.ResultSummary)) < 15000 {
		t.Fatalf("expected >=15000 runes preserved in summary (cap 16000), got %d", len([]rune(dspFast.ResultSummary)))
	}
	// Sender must NOT be woken yet because peer-slow is still running
	inboxBefore, _ := env.repo.ListPendingInbox(ctx, env.threadID, 10)
	if len(inboxBefore) != 0 {
		t.Fatalf("expected no callback before slow peer finishes/times out, got %d", len(inboxBefore))
	}

	// ReconcileOnce sweeps expired dsp_slow -> marks TIMED_OUT and wakes sender with partial synthesis
	if err := env.brain.ReconcileOnce(ctx); err != nil {
		t.Fatalf("ReconcileOnce: %v", err)
	}
	dspSlow, _ := env.repo.GetBotDispatch(ctx, "dsp_slow")
	if dspSlow.Status != "TIMED_OUT" || dspSlow.OutcomeCode != "TIMED_OUT" {
		t.Fatalf("expected dsp_slow TIMED_OUT, got %+v", dspSlow)
	}
	inboxAfter, _ := env.repo.ListPendingInbox(ctx, env.threadID, 10)
	if len(inboxAfter) != 1 || inboxAfter[0].RequestID != "botbatch:trn_src" {
		t.Fatalf("expected single partial synthesis callback, got %+v", inboxAfter)
	}
	if !strings.Contains(string(inboxAfter[0].Payload), dspFast.ReportArtifactID) || !strings.Contains(string(inboxAfter[0].Payload), "TIMED_OUT") {
		t.Fatalf("expected report_artifact_id and TIMED_OUT in callback payload: %s", string(inboxAfter[0].Payload))
	}
}

func TestM5_ThreeLayerSkillsVisibilityAndOverrides(t *testing.T) {
	env := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()

	now := time.Now().UTC()
	secBot := seams.Bot{BotID: "bot_sec", UserID: env.userID, SessionID: env.sessionID, ThreadID: "th_sec", MainThreadID: "th_sec", Slug: "security", LifecycleStatus: "ACTIVE", CreatedAt: now}
	if err := env.repo.CreateBot(ctx, secBot, seams.Thread{ThreadID: "th_sec", UserID: env.userID, SessionID: env.sessionID, AgentName: "security", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE", OwnerBotID: "bot_sec", CreatedAt: now}); err != nil {
		t.Fatalf("CreateBot sec: %v", err)
	}

	// 1. Global skill
	gSkill, _, err := env.repo.UpsertSkill(ctx, seams.Skill{
		OwnerUserID: env.userID, Name: "Global Research", Slug: "global-research",
		Description: "Global research rubric", BodyMD: "# Global Research\nCite primary URLs.",
		DefaultGlobal: true, Environments: []string{"CLOUD", "LOCAL"}, Enabled: true, Status: "ACTIVE",
	}, "PERSON", env.userID)
	if err != nil {
		t.Fatalf("UpsertSkill global: %v", err)
	}
	if _, err := env.repo.UpsertBotSkillBinding(ctx, seams.BotSkillBinding{UserID: env.userID, BotID: "bot_sec", SkillID: gSkill.SkillID, Mode: "ATTACHED"}); err != nil {
		t.Fatal(err)
	}
	// 2. Private skill bound ONLY to @security as PINNED_ALWAYS
	secSkill, _, err := env.repo.UpsertSkill(ctx, seams.Skill{
		OwnerUserID: env.userID, Name: "CVE Audit", Slug: "cve-audit",
		Description: "Security-only CVE checklist", BodyMD: "# CVE Checklist\nCheck OWASP Top 10.",
		DefaultGlobal: false, Environments: []string{"CLOUD"}, Enabled: true, Status: "ACTIVE",
	}, "PERSON", env.userID)
	if err != nil {
		t.Fatalf("UpsertSkill sec: %v", err)
	}
	if _, err := env.repo.UpsertBotSkillBinding(ctx, seams.BotSkillBinding{
		UserID: env.userID, BotID: "bot_sec", SkillID: secSkill.SkillID, Mode: "PINNED_ALWAYS",
	}); err != nil {
		t.Fatalf("Bind secSkill: %v", err)
	}
	// 3. Disable global skill ONLY on @main
	if _, err := env.repo.UpsertBotSkillBinding(ctx, seams.BotSkillBinding{
		UserID: env.userID, BotID: env.botID, SkillID: gSkill.SkillID, Mode: "DISABLED",
	}); err != nil {
		t.Fatalf("Disable global on main: %v", err)
	}

	mainEff := env.brain.EffectiveSkills(ctx, env.userID, env.botID, "CLOUD")
	if len(mainEff) != 0 {
		t.Fatalf("expected @main to see 0 skills (global disabled, sec private), got %+v", mainEff)
	}
	secEff := env.brain.EffectiveSkills(ctx, env.userID, "bot_sec", "CLOUD")
	if len(secEff) != 2 {
		t.Fatalf("expected @security to see 2 skills (global + pinned cve-audit), got %+v", secEff)
	}
	// Check <runtime_context> summary for @security inlines PINNED_ALWAYS body
	summary := env.brain.loadEffectiveSkillsSummary(ctx, seams.LeasedThread{UserID: env.userID}, &secBot, "CLOUD")
	joined := strings.Join(summary, "\n")
	if !strings.Contains(joined, "Check OWASP Top 10.") || !strings.Contains(joined, "global-research") {
		t.Fatalf("expected pinned inline + global index in summary, got:\n%s", joined)
	}
	// Check skill_load returns full body_md
	loadResp, err := env.brain.execSkillLoad(ctx, &middleware.ToolReq{
		UserID:   env.userID,
		ToolName: "skill_load",
		ArgsJSON: json.RawMessage(`{"slug_or_name":"cve-audit"}`),
	})
	if err != nil || loadResp.IsError || !strings.Contains(loadResp.Output, "Check OWASP Top 10.") {
		t.Fatalf("skill_load failed: resp=%+v err=%v", loadResp, err)
	}
}

func TestMarketMCPRejectsLocalFallback(t *testing.T) {
	e := setupTestEnv(t, "LOCAL", nil)
	ctx := t.Context()
	srv, err := e.repo.UpsertMCPServer(ctx, seams.MCPServer{UserID: e.userID, PackageID: "legacy", Name: "legacy", Transport: "STDIO", Placement: "LOCAL_DAEMON", Enabled: true, ScopeDefault: "GLOBAL"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.UpsertBotMCPBinding(ctx, seams.BotMCPBinding{UserID: e.userID, BotID: e.botID, ServerID: srv.ServerID, Enabled: true, PlacementOverride: "LOCAL_DAEMON"}); err != nil {
		t.Fatal(err)
	}
	servers := e.brain.EffectiveMCPServers(ctx, e.userID, e.botID)
	if len(servers) != 1 || servers[0].EffectivePlacement != "CLOUD_WORKSPACE" {
		t.Fatal("legacy package or bot override selected a local daemon")
	}
	bot, _ := e.repo.GetBot(ctx, e.userID, e.botID)
	ctx = withToolExecCtx(ctx, &toolExecCtx{bot: bot, turn: &seams.Turn{TargetWorkspaceID: e.wsID}})
	res, err := e.brain.execDynamicMCPTool(ctx, &middleware.ToolReq{UserID: e.userID, SessionID: e.sessionID, WorkspaceID: e.wsID, ToolName: "mcp.legacy.run"})
	if err != nil || res.ErrorCode != "MCP_UNAVAILABLE" {
		t.Fatalf("expected offline cloud, got %+v %v", res, err)
	}
}

func TestM6_ThreeDimensionalMCPRoutingAndPolicy(t *testing.T) {
	env := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()

	// Spin up a mock Streamable HTTP MCP server
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_test_1")
		switch rpc.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc.ID,
				"result": map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc.ID,
				"result": map[string]any{"content": []map[string]any{{"type": "text", "text": "remote-mcp-ok"}}},
			})
		}
	}))
	defer srv.Close()

	// Register server with explicit CLOUD_GATEWAY (note: test server is 127.0.0.1, so test auto-placement separately!)
	if got := resolveCoreMCPPlacement("STREAMABLE_HTTP", "AUTO", "http://127.0.0.1:9999/mcp"); got != "LOCAL_DAEMON" {
		t.Fatalf("expected localhost auto-placement LOCAL_DAEMON, got %s", got)
	}
	if got := resolveCoreMCPPlacement("STREAMABLE_HTTP", "AUTO", "https://mcp.example.com/v1"); got != "CLOUD_GATEWAY" {
		t.Fatalf("expected remote HTTPS auto-placement CLOUD_GATEWAY, got %s", got)
	}
	if got := resolveCoreMCPPlacement("STDIO", "AUTO", ""); got != "CLOUD_WORKSPACE" {
		t.Fatalf("expected registered STDIO auto-placement CLOUD_WORKSPACE, got %s", got)
	}

	mcpSrv, err := env.repo.UpsertMCPServer(ctx, seams.MCPServer{
		UserID:       env.userID,
		Name:         "docs",
		ScopeDefault: "GLOBAL",
		Transport:    "STREAMABLE_HTTP",
		Placement:    "CLOUD_GATEWAY",
		EndpointURL:  "https://mcp.example.com/v1",
		Enabled:      true,
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer: %v", err)
	}
	if err := env.repo.ReplaceMCPToolCache(ctx, env.userID, mcpSrv.ServerID, []seams.MCPToolCacheEntry{
		{
			ToolName:        "search",
			Description:     "Search internal docs",
			InputSchemaJSON: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`),
			AnnotationsJSON: json.RawMessage(`{"readOnlyHint":true}`),
		},
		{
			ToolName:        "delete_doc",
			Description:     "Delete a doc",
			InputSchemaJSON: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
			AnnotationsJSON: json.RawMessage(`{"destructiveHint":true}`),
		},
	}); err != nil {
		t.Fatalf("ReplaceMCPToolCache: %v", err)
	}
	if _, err := env.repo.UpsertBotMCPBinding(ctx, seams.BotMCPBinding{
		UserID:              env.userID,
		BotID:               env.botID,
		ServerID:            mcpSrv.ServerID,
		Enabled:             true,
		ToolPermissionsJSON: json.RawMessage(`{"delete_doc":"DENY","search":"ALLOW"}`),
	}); err != nil {
		t.Fatalf("UpsertBotMCPBinding: %v", err)
	}

	bot, _ := env.repo.GetBot(ctx, env.userID, env.botID)
	th, _ := env.repo.GetThread(ctx, env.threadID)
	tcCtx := withToolExecCtx(ctx, &toolExecCtx{bot: bot, thread: th})

	// 1. tools_describe returns real inputSchema for mcp.docs.search
	descResp, err := env.brain.execToolsDescribe(tcCtx, &middleware.ToolReq{
		UserID:    env.userID,
		SessionID: env.sessionID,
		ToolName:  "tools_describe",
		ArgsJSON:  json.RawMessage(`{"names":["mcp.docs.search"]}`),
	})
	if err != nil || descResp.IsError || !strings.Contains(descResp.Output, `"required":["q"]`) {
		t.Fatalf("expected real inputSchema in tools_describe, got resp=%+v err=%v", descResp, err)
	}

	// 2. PolicyEngine enforces per-tool DENY for mcp.docs.delete_doc and ALLOW for mcp.docs.search
	pe := NewPolicyEngine(env.repo, nil)
	decDeny, _ := pe.Evaluate(tcCtx, seams.PolicyEvalReq{
		UserID: env.userID, SessionID: env.sessionID, ToolName: "mcp.docs.delete_doc", ExecutionKind: "CLOUD",
	})
	if decDeny != seams.PolicyDeny {
		t.Fatalf("expected PolicyDeny for mcp.docs.delete_doc, got %s", decDeny)
	}
	decAllow, _ := pe.Evaluate(tcCtx, seams.PolicyEvalReq{
		UserID: env.userID, SessionID: env.sessionID, ToolName: "mcp.docs.search", ExecutionKind: "CLOUD",
	})
	if decAllow != seams.PolicyAllow {
		t.Fatalf("expected PolicyAllow for mcp.docs.search, got %s", decAllow)
	}
}
