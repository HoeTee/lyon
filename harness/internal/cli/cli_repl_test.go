package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockControlPlane struct {
	mu              sync.Mutex
	calls           []string
	lastAuthByPath  map[string]string
	lastBodies      map[string]map[string]any
	cancelReceived  chan ControlTurnReq
	blockThreadSSE  bool
	sendResyncFrame bool
	snapshotCalls   int
}

func newMockControlPlane() *mockControlPlane {
	return &mockControlPlane{
		lastAuthByPath: make(map[string]string),
		lastBodies:     make(map[string]map[string]any),
		cancelReceived: make(chan ControlTurnReq, 4),
	}
}

func (m *mockControlPlane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + r.URL.Path
	m.mu.Lock()
	m.calls = append(m.calls, key)
	m.lastAuthByPath[key] = r.Header.Get("Authorization")
	blockSSE := m.blockThreadSSE
	sendResync := m.sendResyncFrame
	m.mu.Unlock()

	var body map[string]any
	if r.Body != nil && r.Method != http.MethodGet && r.Method != http.MethodDelete {
		_ = json.NewDecoder(r.Body).Decode(&body)
		m.mu.Lock()
		m.lastBodies[key] = body
		m.mu.Unlock()
	}

	switch key {
	case "POST /v1/sessions":
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id":           "s_01",
			"thread_id":            "th_1",
			"bot_id":               "bot_main",
			"default_workspace_id": "ws_loc_1",
			"status":               "OPEN",
		})
	case "GET /v1/sessions":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sessions": []Session{{SessionID: "s_01", Status: "OPEN", DefaultWorkspaceID: "ws_loc_1"}},
		})
	case "POST /v1/workspaces/local/pair":
		_ = json.NewEncoder(w).Encode(PairLocalResp{
			WorkspaceID:      "ws_loc_1",
			TunnelEndpoint:   "grpcs://tunnel:9090",
			PairToken:        "pt_1",
			ExpiresInSeconds: 120,
		})
	case "POST /v1/sessions/s_01/workspaces/cloud/wake":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"workspace_id":   "ws_cld_1",
			"session_id":     "s_01",
			"execution_kind": "CLOUD",
			"status":         "RUNNING",
		})
	case "GET /v1/sessions/s_01/bots":
		_ = json.NewEncoder(w).Encode([]Bot{
			{BotID: "bot_main", SessionID: "s_01", ThreadID: "th_1", Slug: "main", IsPrimary: true, LifecycleStatus: "ACTIVE"},
			{BotID: "bot_rev", SessionID: "s_01", ThreadID: "th_2", Slug: "reviewer", LifecycleStatus: "ACTIVE"},
		})
	case "POST /v1/sessions/s_01/bots":
		w.WriteHeader(http.StatusCreated)
		slug, _ := body["slug"].(string)
		_ = json.NewEncoder(w).Encode(Bot{BotID: "bot_new", SessionID: "s_01", ThreadID: "th_3", Slug: slug, LifecycleStatus: "ACTIVE"})
	case "DELETE /v1/bots/bot_rev":
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"status":"REMOVING"}`))
	case "GET /v1/bots/bot_rev/progress":
		_ = json.NewEncoder(w).Encode(BotProgress{BotID: "bot_rev", Slug: "reviewer", LifecycleStatus: "ACTIVE", Summary: "reviewed 4 files"})
	case "PATCH /v1/bots/bot_main":
		_ = json.NewEncoder(w).Encode(Bot{BotID: "bot_main", Slug: "main", ThreadID: "th_1", LifecycleStatus: "ACTIVE"})
	case "POST /v1/threads/th_1/turns":
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(SubmitTurnResp{TurnID: "tn_9", ThreadID: "th_1", Status: "QUEUED", Cursor: 1041, Revision: 3})
	case "POST /v1/threads/th_1/turns/tn_9/control":
		kind, _ := body["kind"].(string)
		if kind == "CANCEL" {
			var cr ControlTurnReq
			b, _ := json.Marshal(body)
			_ = json.Unmarshal(b, &cr)
			select {
			case m.cancelReceived <- cr:
			default:
			}
		}
		_ = json.NewEncoder(w).Encode(ControlTurnResp{Status: "ACCEPTED", TurnID: "tn_9", Revision: 4})
	case "POST /v1/threads/th_1/compact":
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(CompactThreadResp{Status: "QUEUED", ThreadID: "th_1", Seq: 1050})
	case "GET /v1/threads/th_1/snapshot":
		m.mu.Lock()
		m.snapshotCalls++
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(ThreadSnapshot{ThreadID: "th_1", TurnID: "tn_9", LastSeq: 2000, Status: "IDLE", Revision: 5})
	case "GET /v1/inbox":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []InboxItem{{ItemID: "inb_9", Kind: "APPROVAL", Status: "OPEN", Title: "git push origin feat/auth"}},
		})
	case "POST /v1/inbox/inb_9/resolve":
		_ = json.NewEncoder(w).Encode(ResolveInboxResp{ItemID: "inb_9", Status: "RESOLVED"})
	case "GET /v1/workspaces/ws_loc_1/worktrees":
		_ = json.NewEncoder(w).Encode([]WorktreeMount{
			{MountID: "mt_1", WorkspaceID: "ws_loc_1", Alias: "api-worker", MountMode: "BORROWED_WORKTREE", WorktreeRelPath: ".worktrees/api", Status: "ACTIVE"},
		})
	case "POST /v1/workspaces/ws_loc_1/worktrees/mt_1/merge":
		_ = json.NewEncoder(w).Encode(WorktreeActionResp{MountID: "mt_1", Status: "MERGED", Summary: "2 files merged"})
	case "POST /v1/workspaces/ws_loc_1/worktrees/mt_1/discard":
		_ = json.NewEncoder(w).Encode(WorktreeActionResp{MountID: "mt_1", Status: "DISCARDED"})
	case "GET /v1/models":
		_ = json.NewEncoder(w).Encode([]ModelInfo{{ID: "gpt-5.2", Provider: "openai", API: "responses"}})
	case "POST /v1/workspaces/ws_loc_1/snapshots":
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(WorkspaceSnapshot{SnapshotID: "snap_7", WorkspaceID: "ws_loc_1", Status: "QUEUED"})
	case "GET /v1/skills":
		_ = json.NewEncoder(w).Encode([]Skill{{SkillID: "sk_1", Name: "go-test", Version: "1.0.0", Summary: "Run go tests"}})
	case "POST /v1/skills/publish":
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(Skill{SkillID: "sk_2", Name: fmt.Sprint(body["name"]), Version: fmt.Sprint(body["version"]), Summary: fmt.Sprint(body["summary"])})
	case "GET /v1/workspaces/ws_loc_1/mcp/status":
		_ = json.NewEncoder(w).Encode(MCPStatusResp{WorkspaceID: "ws_loc_1", Trusted: true, Servers: []MCPServerStatus{{Name: "docs", Transport: "STREAMABLE_HTTP", Status: "CONNECTED", ToolCount: 3}}})
	case "POST /v1/sessions/s_01/mcps":
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(MCPBinding{BindingID: "mcp_1", Name: fmt.Sprint(body["name"]), EndpointURL: fmt.Sprint(body["endpoint_url"]), Enabled: true})
	case "GET /v1/artifacts/art_1/download":
		_ = json.NewEncoder(w).Encode(ArtifactDownloadResp{ArtifactID: "art_1", DownloadURL: "https://minio.local/users/u1/art_1?sig=ok"})
	case "POST /admin/threads/th_1/steps/st_3/reconcile":
		_ = json.NewEncoder(w).Encode(ReconcileStepResp{ThreadID: "th_1", StepID: "st_3", Outcome: fmt.Sprint(body["outcome"]), Status: "RECONCILED"})
	case "GET /v1/sessions/s_01/events":
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "id: 1\nevent: session_feed\ndata: {\"feed_seq\":1,\"session_id\":\"s_01\",\"kind\":\"inbox.opened\",\"payload\":{\"item_id\":\"inb_9\",\"item_kind\":\"APPROVAL\",\"title\":\"git push\"}}\n\n")
		flusher.Flush()
		<-r.Context().Done()
	case "GET /v1/threads/th_1/events":
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if blockSSE {
			_, _ = fmt.Fprint(w, "event: delta\ndata: {\"turn_id\":\"tn_9\",\"kind\":\"assistant.text.delta\",\"text\":\"working...\"}\n\n")
			flusher.Flush()
			<-r.Context().Done()
			return
		}
		if sendResync {
			_, _ = fmt.Fprint(w, "event: resync\ndata: {\"reason\":\"CURSOR_EXPIRED\",\"snapshot_url\":\"/v1/threads/th_1/snapshot\"}\n\n")
			flusher.Flush()
		}
		_, _ = fmt.Fprint(w, "event: delta\ndata: {\"turn_id\":\"tn_9\",\"kind\":\"assistant.thinking.delta\",\"text\":\"checking Dockerfile\"}\n\n")
		_, _ = fmt.Fprint(w, "id: 1042\nevent: durable\ndata: {\"seq\":1042,\"thread_id\":\"th_1\",\"turn_id\":\"tn_9\",\"step_id\":\"st_3\",\"kind\":\"tool.completed\",\"payload\":{\"tool\":\"apply_patch\",\"summary\":\"updated 2 files\"}}\n\n")
		_, _ = fmt.Fprint(w, "event: delta\ndata: {\"turn_id\":\"tn_9\",\"kind\":\"assistant.text.delta\",\"text\":\"All checks passed.\"}\n\n")
		_, _ = fmt.Fprint(w, "event: delta\ndata: {\"turn_id\":\"tn_9\",\"kind\":\"turn.usage\",\"tokens_in\":3200,\"tokens_out\":480,\"cache_read_tokens\":2800}\n\n")
		_, _ = fmt.Fprint(w, "id: 1043\nevent: durable\ndata: {\"seq\":1043,\"thread_id\":\"th_1\",\"turn_id\":\"tn_9\",\"kind\":\"turn.succeeded\"}\n\n")
		flusher.Flush()
	default:
		http.Error(w, "unhandled route: "+key, http.StatusNotFound)
	}
}

func TestScriptedSubcommandsEndToEnd(t *testing.T) {
	mock := newMockControlPlane()
	srv := httptest.NewServer(mock)
	defer srv.Close()

	runCLI := func(args ...string) (int, string, string) {
		t.Helper()
		fullArgs := append([]string{"--runtime-url", srv.URL, "--api-key", "usr_tok", "--admin-api-key", "adm_tok"}, args...)
		var out, errOut bytes.Buffer
		code := Run(context.Background(), fullArgs, strings.NewReader(""), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	// 1. session create & list
	code, out, errOut := runCLI("session", "create", "--cloud")
	if code != 0 || !strings.Contains(out, "session_id=s_01") || !strings.Contains(out, "thread_id=th_1") {
		t.Fatalf("session create failed: code=%d out=%q err=%q", code, out, errOut)
	}
	code, out, errOut = runCLI("session", "list")
	if code != 0 || !strings.Contains(out, "s_01") {
		t.Fatalf("session list failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// 2. ask --wait streaming thinking + text + usage + durable tool.completed
	code, out, errOut = runCLI("ask", "--thread", "th_1", "--wait", "run integration tests")
	if code != 0 {
		t.Fatalf("ask --wait failed: code=%d out=%q err=%q", code, out, errOut)
	}
	for _, want := range []string{"apply_patch", "updated 2 files", "All checks passed.", "3200 in", "2800 cache read"} {
		if !strings.Contains(out, want) {
			t.Errorf("ask --wait output missing %q:\n%s", want, out)
		}
	}
	// Verify auto-generated UUID v7 request_id was sent.
	mock.mu.Lock()
	askBody := mock.lastBodies["POST /v1/threads/th_1/turns"]
	mock.mu.Unlock()
	if rid, _ := askBody["request_id"].(string); len(rid) != 36 || rid[14] != '7' {
		t.Fatalf("expected UUID v7 request_id on SubmitTurn, got %q", rid)
	}

	// 3. steer / cancel / pause / resume / compact
	if code, _, errOut = runCLI("steer", "--thread", "th_1", "--turn", "tn_9", "use alpine:3.21"); code != 0 {
		t.Fatalf("steer failed: %s", errOut)
	}
	if code, _, errOut = runCLI("cancel", "--thread", "th_1", "--turn", "tn_9"); code != 0 {
		t.Fatalf("cancel failed: %s", errOut)
	}
	if code, _, errOut = runCLI("pause", "--thread", "th_1", "--turn", "tn_9"); code != 0 {
		t.Fatalf("pause failed: %s", errOut)
	}
	if code, _, errOut = runCLI("resume", "--thread", "th_1", "--turn", "tn_9", "--revision", "4"); code != 0 {
		t.Fatalf("resume failed: %s", errOut)
	}
	if code, _, errOut = runCLI("compact", "--thread", "th_1"); code != 0 {
		t.Fatalf("compact failed: %s", errOut)
	}

	// 4. inbox list & resolve (positional item_id before flags!)
	code, out, errOut = runCLI("inbox", "list")
	if code != 0 || !strings.Contains(out, "inb_9") {
		t.Fatalf("inbox list failed: code=%d out=%q err=%q", code, out, errOut)
	}
	code, out, errOut = runCLI("inbox", "resolve", "inb_9", "--decision", "ALLOW_ONCE", "--config-sha", "abc123")
	if code != 0 || !strings.Contains(out, "RESOLVED") {
		t.Fatalf("inbox resolve failed: code=%d out=%q err=%q", code, out, errOut)
	}
	mock.mu.Lock()
	resBody := mock.lastBodies["POST /v1/inbox/inb_9/resolve"]
	mock.mu.Unlock()
	if resBody["decision"] != "ALLOW_ONCE" || resBody["config_sha256"] != "abc123" {
		t.Fatalf("unexpected inbox resolve body: %+v", resBody)
	}

	// 5. admin reconcile uses AdminAPIKey Bearer token
	code, out, errOut = runCLI("admin", "reconcile", "--thread", "th_1", "--step", "st_3", "--outcome", "COMPLETED", "--evidence", "pod logs verified")
	if code != 0 || !strings.Contains(out, "RECONCILED") {
		t.Fatalf("admin reconcile failed: code=%d out=%q err=%q", code, out, errOut)
	}
	mock.mu.Lock()
	adminAuth := mock.lastAuthByPath["POST /admin/threads/th_1/steps/st_3/reconcile"]
	userAuth := mock.lastAuthByPath["GET /v1/sessions"]
	mock.mu.Unlock()
	if adminAuth != "Bearer adm_tok" {
		t.Fatalf("admin reconcile auth = %q, want Bearer adm_tok", adminAuth)
	}
	if userAuth != "Bearer usr_tok" {
		t.Fatalf("user auth = %q, want Bearer usr_tok", userAuth)
	}

	// 6. bot, swarm, cloud wake, models, snapshot, skill, artifact, version
	for _, cmdArgs := range [][]string{
		{"bot", "list", "--session", "s_01"},
		{"bot", "new", "--session", "s_01", "--slug", "qa", "--prompt", "write tests"},
		{"bot", "progress", "bot_rev"},
		{"bot", "rm", "bot_rev"},
		{"swarm", "list", "--workspace", "ws_loc_1"},
		{"swarm", "merge", "--workspace", "ws_loc_1", "mt_1"},
		{"swarm", "discard", "--workspace", "ws_loc_1", "mt_1"},
		{"cloud", "wake", "--session", "s_01"},
		{"models"},
		{"snapshot", "--workspace", "ws_loc_1"},
		{"skill", "list"},
		{"skill", "publish", "--name", "lint", "--version", "1.0.0", "--summary", "golangci-lint"},
		{"artifact", "download", "art_1"},
		{"version"},
	} {
		code, _, errOut = runCLI(cmdArgs...)
		if code != 0 {
			t.Fatalf("command %v failed (code=%d): %s", cmdArgs, code, errOut)
		}
	}

	// 7. attach --from-cursor with resync triggers snapshot fetch
	mock.mu.Lock()
	mock.sendResyncFrame = true
	mock.mu.Unlock()
	code, out, errOut = runCLI("attach", "--thread", "th_1", "--from-cursor", "100", "--once")
	if code != 0 || !strings.Contains(out, "synced snapshot seq=2000") {
		t.Fatalf("attach with resync failed: code=%d out=%q err=%q", code, out, errOut)
	}
	mock.mu.Lock()
	snaps := mock.snapshotCalls
	mock.mu.Unlock()
	if snaps < 1 {
		t.Fatalf("expected resync to fetch thread snapshot, snapshotCalls=%d", snaps)
	}
}

func TestREPLSlashCommandsAndCtrlCCancel(t *testing.T) {
	mock := newMockControlPlane()
	srv := httptest.NewServer(mock)
	defer srv.Close()

	cfg := Config{RuntimeURL: srv.URL, UserAPIKey: "usr_tok", Lang: "en"}
	client := NewClient(cfg)
	client.ReconnectMinDelay = 5 * time.Millisecond
	client.ReconnectMaxDelay = 20 * time.Millisecond

	t.Run("all slash commands", func(t *testing.T) {
		var out bytes.Buffer
		r := NewREPL(REPLOptions{
			Client:           client,
			Config:           cfg,
			In:               strings.NewReader(""),
			Out:              &out,
			SessionID:        "s_01",
			ThreadID:         "th_1",
			BotID:            "bot_main",
			BotSlug:          "main",
			LocalWorkspaceID: "ws_loc_1",
			ExecutionMode:    "LOCAL",
			DisablePlane1:    true,
		})
		r.activeTurnID = "tn_9"
		r.activeTurnRev = 4

		cmds := []string{
			"/cloud wake",
			"/local",
			"/bot list",
			"/bot new qa check edge cases",
			"/bot use reviewer",
			"/bot use main",
			"/bot progress reviewer",
			"/bot rm reviewer",
			"/swarm",
			"/swarm merge mt_1",
			"/swarm discard mt_1",
			"/inbox",
			"/inbox resolve inb_9 ALLOW_ONCE looks safe",
			"/models",
			"/models gpt-5.2",
			"/steer switch to alpine:3.21",
			"/pause",
			"/turn resume 4",
			"/compact",
			"/snapshot",
			"/skill list",
			"/skill publish deploy 1.2.0 Deploy helper",
			"/mcp status",
			"/mcp bind docs https://mcp.example.test",
			"/thinking on",
			"/status",
			"/help",
		}
		for _, c := range cmds {
			quit, err := r.HandleSlashCommand(context.Background(), c)
			if err != nil {
				t.Fatalf("slash command %q error: %v", c, err)
			}
			if quit {
				t.Fatalf("slash command %q unexpectedly requested quit", c)
			}
		}
		quit, err := r.HandleSlashCommand(context.Background(), "/quit")
		if err != nil || !quit {
			t.Fatalf("/quit returned quit=%v err=%v", quit, err)
		}

		text := out.String()
		for _, want := range []string{
			"Cloud workspace ready: ws_cld_1",
			"Created bot qa",
			"Switched active bot to reviewer",
			"Merged worktree mt_1",
			"Discarded worktree mt_1",
			"Resolved inbox item inb_9",
			"gpt-5.2",
			"Steer accepted",
			"Turn paused",
			"Turn resumed",
			"Compaction queued",
			"Snapshot created: snap_7",
			"Published skill deploy@1.2.0",
			"Bound MCP server docs",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("REPL output missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("Ctrl+C during active turn sends CANCEL immediately", func(t *testing.T) {
		mock.mu.Lock()
		mock.blockThreadSSE = true
		mock.mu.Unlock()
		defer func() {
			mock.mu.Lock()
			mock.blockThreadSSE = false
			mock.mu.Unlock()
		}()

		sigCh := make(chan os.Signal, 1)
		var out bytes.Buffer
		r := NewREPL(REPLOptions{
			Client:           client,
			Config:           cfg,
			In:               strings.NewReader(""),
			Out:              &out,
			SessionID:        "s_01",
			ThreadID:         "th_1",
			BotID:            "bot_main",
			BotSlug:          "main",
			LocalWorkspaceID: "ws_loc_1",
			DisablePlane1:    true,
			InterruptCh:      sigCh,
		})

		done := make(chan error, 1)
		go func() {
			done <- r.RunTurn(context.Background(), "long running command")
		}()

		// Trigger simulated Ctrl+C shortly after turn starts.
		time.Sleep(40 * time.Millisecond)
		sigCh <- os.Interrupt

		select {
		case ctrl := <-mock.cancelReceived:
			if ctrl.Kind != "CANCEL" {
				t.Fatalf("expected CANCEL control, got %+v", ctrl)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for CANCEL control request on Ctrl+C")
		}

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("RunTurn did not exit after Ctrl+C")
		}
	})

	t.Run("interactive Run receives Plane-1 session_feed and exits on /quit", func(t *testing.T) {
		var out bytes.Buffer
		r := NewREPL(REPLOptions{
			Client:           client,
			Config:           cfg,
			In:               strings.NewReader("/status\n/quit\n"),
			Out:              &out,
			SessionID:        "s_01",
			ThreadID:         "th_1",
			BotID:            "bot_main",
			BotSlug:          "main",
			LocalWorkspaceID: "ws_loc_1",
		})
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := r.Run(ctx); err != nil {
			t.Fatalf("REPL.Run: %v", err)
		}
		if !strings.Contains(out.String(), "Session: s_01") || !strings.Contains(out.String(), "Goodbye!") {
			t.Fatalf("unexpected REPL output:\n%s", out.String())
		}
	})
}
