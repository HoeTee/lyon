package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/pluginbus"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-sdk/pluginv1"
)

func TestCloudPlacementReachesMCPProxy(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	host := newFakeExecHost()
	e.brain.ExecHost = host
	_, err := e.repo.UpsertMCPServer(ctx, seams.MCPServer{UserID: e.userID, Name: "docs", PackageID: "office", Enabled: true, ScopeDefault: "GLOBAL", Transport: "STDIO"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := e.brain.execDynamicMCPTool(ctx, &middleware.ToolReq{UserID: e.userID, SessionID: e.sessionID, ToolName: "mcp.docs.run", ArgsJSON: json.RawMessage(`{}`)})
	if err != nil || resp.IsError {
		t.Fatal(resp, err)
	}
	tool := &pluginbus.CompiledTool{PluginID: "docs", Placement: "CLOUD_WORKSPACE", Transport: "STDIO", Contract: pluginv1.ToolContract{Name: "run"}}
	result, err := e.brain.dispatchPluginBusTool(ctx, tool, pluginv1.InvokeReq{UserID: e.userID, SessionID: e.sessionID, Arguments: json.RawMessage(`{}`)})
	if err != nil || result.IsError || host.CallCount() != 2 {
		t.Fatal(result, err, host.CallCount())
	}
	for _, frame := range host.callFrames {
		if frame.McpProxy == nil || frame.McpProxy.RequiredPlacement != "CLOUD_WORKSPACE" {
			t.Fatalf("lost cloud placement: %+v", frame.McpProxy)
		}
	}
}

func TestDottedMCPPolicyAndDispatch(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	bot, err := e.repo.GetBot(t.Context(), e.userID, e.botID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withToolExecCtx(t.Context(), &toolExecCtx{bot: bot})
	host := newFakeExecHost()
	e.brain.ExecHost = host
	for _, name := range []string{"docs", "docs.example.org"} {
		srv, err := e.repo.UpsertMCPServer(ctx, seams.MCPServer{UserID: e.userID, Name: name, Enabled: true, Placement: "LOCAL_DAEMON", Transport: "STDIO"})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.repo.ReplaceMCPToolCache(ctx, e.userID, srv.ServerID, []seams.MCPToolCacheEntry{{ToolName: "search.all"}, {ToolName: "remove"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.repo.UpsertBotMCPBinding(ctx, seams.BotMCPBinding{UserID: e.userID, BotID: e.botID, ServerID: srv.ServerID, Enabled: true, ToolPermissionsJSON: json.RawMessage(`{"remove":"DENY","search.all":"ASK"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	policy := NewPolicyEngine(e.repo, nil)
	for name, want := range map[string]seams.PolicyDecision{"mcp.docs.example.org.remove": seams.PolicyDeny, "mcp.docs.example.org.search.all": seams.PolicyAsk} {
		if got, err := policy.Evaluate(ctx, seams.PolicyEvalReq{UserID: e.userID, ToolName: name, ExecutionKind: "CLOUD"}); err != nil || got != want {
			t.Errorf("%s: got %s, %v; want %s", name, got, err, want)
		}
	}
	resp, err := e.brain.execDynamicMCPTool(ctx, &middleware.ToolReq{UserID: e.userID, SessionID: e.sessionID, WorkspaceID: e.wsID, ToolName: "mcp.docs.example.org.search.all", ArgsJSON: json.RawMessage(`{}`)})
	if err != nil || resp.IsError || host.CallCount() != 1 {
		t.Fatal(resp, err)
	}
	proxy := host.callFrames[0].McpProxy
	var args struct{ Name string }
	if proxy.RequiredPlacement != "CLOUD_WORKSPACE" || proxy.ServerName != "docs.example.org" || json.Unmarshal(proxy.ParamsJSON, &args) != nil || args.Name != "search.all" {
		t.Fatalf("wrong routing: %+v", proxy)
	}
}

func TestBotBundlePluginHooks(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	reg := e.brain.PluginRegistry
	for _, id := range []string{"writer", "other"} {
		if _, err := reg.Register(ctx, pluginv1.RegisterReq{PluginID: id, OwnerUserID: e.userID, Tools: []pluginv1.ToolContract{{Name: "say", InputSchema: json.RawMessage(`{"type":"object"}`)}}, Hooks: []pluginv1.HookSpec{{ID: id, Event: "pre_tool"}}}); err != nil {
			t.Fatal(err)
		}
	}
	var hooks, calls []string
	e.brain.PluginInvoker = pluginbus.NewInvoker(pluginbus.InvokerConfig{Registry: reg,
		HookDispatch: func(_ context.Context, h pluginv1.HookSpec, _ pluginv1.HookRequest) (pluginv1.HookResponse, error) {
			hooks = append(hooks, h.ID)
			return pluginv1.HookResponse{Allow: true}, nil
		},
		Dispatch: func(_ context.Context, tool *pluginbus.CompiledTool, _ pluginv1.InvokeReq) (pluginv1.InvokeResp, error) {
			calls = append(calls, tool.PluginID)
			return pluginv1.InvokeResp{}, nil
		},
	})
	bot, err := e.repo.UpdateBot(ctx, e.userID, e.botID, json.RawMessage(`{"bundles":{"pkg:writer":{"enabled":true}}}`), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"other", "writer"} {
		resp, err := e.brain.execPluginInvoke(withToolExecCtx(ctx, &toolExecCtx{bot: bot}), &middleware.ToolReq{UserID: e.userID, ArgsJSON: json.RawMessage(`{"target":"` + id + `.say"}`)})
		if err != nil || resp.IsError != (id == "other") {
			t.Fatal(resp, err)
		}
	}
	if !slices.Equal(hooks, []string{"writer"}) || !slices.Equal(calls, []string{"writer"}) {
		t.Fatal(hooks, calls)
	}
}

func TestBotBundleTurnIsolation(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	if err := e.repo.CreateBot(ctx, seams.Bot{UserID: e.userID, SessionID: e.sessionID, BotID: "peer", Slug: "peer"}, seams.Thread{ThreadID: "peer-thread"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.repo.UpsertSkill(ctx, seams.Skill{SkillID: "notes", Name: "Notes", PackageID: "office", OwnerUserID: e.userID, DefaultGlobal: true, Enabled: true, BodyMD: "private instructions"}, "PERSON", e.userID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.UpsertMCPServer(ctx, seams.MCPServer{ServerID: "docs", Name: "docs", PackageID: "office", UserID: e.userID, ScopeDefault: "GLOBAL", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.ReplaceMCPToolCache(ctx, e.userID, "docs", []seams.MCPToolCacheEntry{{ToolName: "read"}, {ToolName: "edit"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.cache.SetToolCatalog(ctx, e.sessionID, []byte(`[{"name":"mcp.docs.edit"},{"name":"mcp.docs.read"}]`), time.Minute); err != nil {
		t.Fatal(err)
	}
	set := func(profile string) *seams.Bot {
		t.Helper()
		bot, err := e.repo.UpdateBot(ctx, e.userID, e.botID, json.RawMessage(profile), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return bot
	}
	bot := set(`{"bundles":{"pkg:office":{"enabled":true,"mode":"PINNED_ALWAYS","disabled_tools":["fs_read","mcp.docs.edit"]}}}`)
	turn := context.WithValue(ctx, bundleSnapshotKey{}, e.brain.snapshot(ctx, e.userID, e.botID))
	check := func(c context.Context, bot *seams.Bot, enabled bool) {
		t.Helper()
		tc := &toolExecCtx{bot: bot, thread: &seams.Thread{UserID: e.userID, SessionID: e.sessionID}}
		c = withToolExecCtx(c, tc)
		skills := e.brain.EffectiveSkills(c, e.userID, bot.BotID, "CLOUD")
		if (len(skills) == 1) != enabled || enabled && skills[0].Mode != "PINNED_ALWAYS" {
			t.Fatalf("%s: %+v", bot.BotID, skills)
		}
		catalog := e.brain.loadDynamicToolCatalog(c, e.userID, e.sessionID)
		has := func(name string) bool {
			return slices.ContainsFunc(catalog, func(v dynamicToolEntry) bool { return v.Name == name })
		}
		if has("mcp.docs.read") != enabled || has("mcp.docs.edit") {
			t.Fatalf("%s leaked or missing MCP tools", bot.BotID)
		}
		for _, env := range []string{"LOCAL", "LOCAL (running)", ""} {
			if len(e.brain.EffectiveSkills(c, e.userID, bot.BotID, env)) != 0 {
				t.Fatalf("package advertised in %q", env)
			}
			resp, err := e.brain.execSkillLoad(c, &middleware.ToolReq{UserID: e.userID, ExecutionKind: env, ArgsJSON: json.RawMessage(`{"skill_id":"notes"}`)})
			if err != nil || !resp.IsError || len(resp.Data) != 0 {
				t.Fatal(resp, err)
			}
		}
		resp, err := e.brain.execSkillLoad(c, &middleware.ToolReq{UserID: e.userID, ExecutionKind: "CLOUD", ArgsJSON: json.RawMessage(`{"skill_id":"notes"}`)})
		if err != nil || resp.IsError == enabled {
			t.Fatal(resp, err)
		}
		name := "mcp.docs.read"
		if enabled {
			name = "mcp.docs.edit"
		}
		resp, err = e.brain.execDynamicMCPTool(c, &middleware.ToolReq{UserID: e.userID, ToolName: name, WorkspaceID: e.wsID})
		if err != nil || resp.ErrorCode != "MCP_TOOL_DISABLED" {
			t.Fatal(resp, err)
		}
	}
	peer, _ := e.repo.GetBot(ctx, e.userID, "peer")
	check(turn, bot, true)
	check(ctx, peer, false)
	th, _ := e.repo.GetThread(ctx, e.threadID)
	req, _, err := e.brain.buildContextAndCompact(turn, nil, seams.LeasedThread{UserID: e.userID, ThreadID: e.threadID}, th, bot, false)
	if err != nil || slices.ContainsFunc(req.Tools, func(d seams.ModelToolDef) bool { return d.Name == "fs_read" }) {
		t.Fatal("disabled tool in model request", err)
	}
	peerThread, _ := e.repo.GetThread(ctx, peer.ThreadID)
	full, _, err := e.brain.buildContextAndCompact(ctx, nil, seams.LeasedThread{UserID: e.userID, ThreadID: peer.ThreadID}, peerThread, peer, false)
	if err != nil || len(full.Tools) != len(FixedBuiltinToolNames) {
		t.Fatal("expected full peer toolset", err)
	}
	for _, request := range []*seams.ModelReq{full, req, full, req} {
		if _, err := e.brain.modelChain(ctx, request, nil); err != nil {
			t.Fatal(err)
		}
	}
	req.Tools[0].Parameters = json.RawMessage(`{"type":"string"}`)
	if _, err := e.brain.modelChain(ctx, req, nil); !errors.Is(err, middleware.ErrPrefixCacheDrift) {
		t.Fatalf("schema drift: %v", err)
	}
	resp, err := e.brain.dispatchToolCall(turn, nil, &toolExecCtx{bot: bot, thread: th}, "step", "", 1, "fs_read", nil)
	if err != nil || resp.ErrorCode != "TOOL_DISABLED" {
		t.Fatal(resp, err)
	}
	next := set(`{"bundles":{"pkg:office":{"enabled":false}}}`)
	check(ctx, next, false)
	check(turn, bot, true)
	check(ctx, peer, false)
	next = set(`{"bundles":{"skill:notes":{"enabled":true,"mode":"PINNED_ALWAYS"},"mcp:docs":{"enabled":true,"disabled_tools":["edit"]}}}`)
	check(ctx, next, true)
	next = set(`{"bundles":{"skill:notes":{"enabled":false},"mcp:docs":{"enabled":true,"mode":"DISABLED"}}}`)
	check(ctx, next, false)
	if err := e.cache.SetToolCatalog(ctx, e.sessionID, []byte(`[{"name":"mcp.legacy.query","server":"legacy"}]`), time.Minute); err != nil {
		t.Fatal(err)
	}
	next = set(`{"bundles":{"mcp:legacy":{"enabled":true}}}`)
	for _, candidate := range []*seams.Bot{peer, next} {
		tools := e.brain.loadDynamicToolCatalog(withToolExecCtx(ctx, &toolExecCtx{bot: candidate}), e.userID, e.sessionID)
		if slices.ContainsFunc(tools, func(v dynamicToolEntry) bool { return v.Name == "mcp.legacy.query" }) != (candidate == next) {
			t.Fatalf("legacy MCP visibility on %s", candidate.BotID)
		}
	}
}
