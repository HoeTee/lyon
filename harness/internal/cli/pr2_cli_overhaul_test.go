package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/king-ly01/lyon-harness/internal/tui"
	"github.com/king-ly01/lyon-harness/internal/ui"
)

func TestPR2_CanonicalSlashCommands(t *testing.T) {
	r := NewREPL(REPLOptions{Out: &bytes.Buffer{}, DisablePlane1: true})
	cmds := r.slashCommands()
	if len(cmds) != 18 {
		names := make([]string, len(cmds))
		for i, c := range cmds {
			names[i] = c.Name
		}
		t.Fatalf("expected exactly 18 canonical slash commands, got %d: %v", len(cmds), names)
	}
	want := []string{
		"/new", "/resume", "/model", "/connect",
		"/market", "/skill", "/mcp", "/bot",
		"/workspace", "/repo", "/inbox", "/permissions",
		"/settings", "/compact", "/review", "/copy",
		"/logout", "/quit",
	}
	got := make([]string, len(cmds))
	for i, c := range cmds {
		got[i] = c.Name
	}
	if !slices.Equal(got, want) {
		t.Fatalf("canonical slash commands mismatch:\ngot:  %v\nwant: %v", got, want)
	}
	// Verify removed commands are NOT in primary menu.
	for _, removed := range []string{"/history", "/snapshot"} {
		if slices.Contains(got, removed) {
			t.Errorf("command %q must be removed from primary / autocomplete menu", removed)
		}
	}
}

func TestPR2_P0_1_NonTTYDrawerNeverResolvesInbox(t *testing.T) {
	var resolveCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/inbox":
			_, _ = w.Write([]byte(`{"items":[{"item_id":"inb_1","kind":"APPROVAL","status":"OPEN","title":"dangerous cmd","thread_id":"th_1"}]}`))
		case strings.HasPrefix(r.URL.Path, "/v1/inbox/"):
			resolveCalls++
			_, _ = w.Write([]byte(`{"item_id":"inb_1","status":"RESOLVED"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	r := NewREPL(REPLOptions{
		Client:        NewClient(Config{RuntimeURL: srv.URL, UserAPIKey: "tok"}),
		Config:        Config{RuntimeURL: srv.URL, Lang: "en"},
		In:            strings.NewReader(""), // EOF non-TTY
		Out:           &out,
		AutoApprove:   true, // even with AutoApprove=true, non-TTY /drawer MUST NOT resolve!
		SessionID:     "s_1",
		ThreadID:      "th_1",
		BotID:         "b_1",
		DisablePlane1: true,
	})
	if _, err := r.HandleSlashCommand(context.Background(), "/drawer foo"); err != nil {
		t.Fatalf("/drawer foo failed: %v", err)
	}
	if resolveCalls != 0 {
		t.Fatalf("P0 #1 REGRESSION: non-TTY /drawer resolved %d inbox items on EOF!", resolveCalls)
	}
	if !strings.Contains(out.String(), "dangerous cmd") {
		t.Fatalf("expected non-TTY /drawer to print inbox list, got:\n%s", out.String())
	}
}

func TestPR2_P0_4_LogoutReturnsQuitOnlyOnNilError(t *testing.T) {
	dirAsFile := t.TempDir() // passing a directory path makes LoadDiskConfig/SaveConfig fail!
	var out bytes.Buffer
	r := NewREPL(REPLOptions{
		Config:        Config{RuntimeURL: "http://127.0.0.1:1", UserAPIKey: ""},
		ConfigPath:    dirAsFile,
		Out:           &out,
		DisablePlane1: true,
	})
	quit, err := r.HandleSlashCommand(context.Background(), "/logout")
	if err == nil {
		t.Fatalf("expected error when config path is a directory")
	}
	if quit {
		t.Fatalf("P0 #4 REGRESSION: /logout returned quit=true despite err=%v", err)
	}

	// Valid config path -> clears token, returns quit=true, err=nil
	cfgFile := filepath.Join(t.TempDir(), "config.json")
	if err := SaveConfig(cfgFile, Config{RuntimeURL: "https://keep.test", UserAPIKey: "secret_tok", Lang: "en"}); err != nil {
		t.Fatal(err)
	}
	r2 := NewREPL(REPLOptions{
		Config:        Config{RuntimeURL: "https://keep.test", UserAPIKey: "", Lang: "en"},
		ConfigPath:    cfgFile,
		Out:           &out,
		DisablePlane1: true,
	})
	quit2, err2 := r2.HandleSlashCommand(context.Background(), "/logout")
	if err2 != nil || !quit2 {
		t.Fatalf("expected /logout success quit=true err=nil, got quit=%v err=%v", quit2, err2)
	}
}

func TestPR2_P0_5_ActiveTurnIDCacheAndModelDesyncAndWakeCloudAndBotRm(t *testing.T) {
	var (
		mu             sync.Mutex
		patchedModels  = map[string]string{}
		defaultModelID string
		deletedModelID string
		activeBots     = []Bot{
			{BotID: "bot_main", SessionID: "s_1", ThreadID: "th_main", Slug: "main", IsPrimary: true, LifecycleStatus: "ACTIVE", ProfileJSON: json.RawMessage(`{"model":"gpt-5.2"}`)},
			{BotID: "bot_sec", SessionID: "s_1", ThreadID: "th_sec", Slug: "security", IsPrimary: false, LifecycleStatus: "ACTIVE", ProfileJSON: json.RawMessage(`{"model":"claude-4"}`)},
		}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		key := r.Method + " " + r.URL.Path
		switch {
		case key == "POST /v1/threads/th_main/turns":
			_, _ = w.Write([]byte(`{"turn_id":"tn_42","thread_id":"th_main","status":"QUEUED","cursor":10,"revision":2}`))
		case key == "GET /v1/threads/th_main/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "id: 11\nevent: durable\ndata: {\"seq\":11,\"thread_id\":\"th_main\",\"turn_id\":\"tn_42\",\"kind\":\"turn.succeeded\"}\n\n")
		case key == "POST /v1/sessions/s_1/bots":
			_, _ = w.Write([]byte(`{"bot_id":"bot_qa","session_id":"s_1","thread_id":"th_qa","slug":"qa","lifecycle_status":"ACTIVE"}`))
		case key == "GET /v1/bots":
			mu.Lock()
			_ = json.NewEncoder(w).Encode(map[string]any{"bots": activeBots})
			mu.Unlock()
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/v1/bots/"):
			bid := strings.TrimPrefix(r.URL.Path, "/v1/bots/")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			if m, ok := body["model"].(string); ok {
				patchedModels[bid] = m
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{"bot_id":"` + bid + `"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/bots/bot_sec":
			mu.Lock()
			activeBots = activeBots[:1] // keep primary only
			mu.Unlock()
			_, _ = w.Write([]byte(`{"status":"REMOVING"}`))
		case key == "GET /v1/models":
			_, _ = w.Write([]byte(`[{"id":"gpt-5.2","provider":"openai","is_default":true}]`))
		case key == "PATCH /v1/models/default":
			mu.Lock()
			defaultModelID = r.URL.Query().Get("id")
			mu.Unlock()
			_, _ = w.Write([]byte(`{"status":"OK"}`))
		case key == "DELETE /v1/models":
			mu.Lock()
			deletedModelID = r.URL.Query().Get("id")
			mu.Unlock()
			_, _ = w.Write([]byte(`{"status":"OK"}`))
		case key == "POST /v1/me/computer/wake":
			_, _ = w.Write([]byte(`{"workspace_id":"ws_cld_9","status":"RUNNING"}`))
		case key == "GET /v1/capabilities":
			_, _ = w.Write([]byte(`{"api_major":1,"contract_version":"1.1.0","features":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	term := ui.NewTestTerminal(strings.NewReader(""), &bytes.Buffer{}, 100, 24, false)
	b := newTUIBackend(REPLOptions{
		Client:        NewClient(Config{RuntimeURL: srv.URL, UserAPIKey: "tok"}),
		Config:        Config{RuntimeURL: srv.URL, Lang: "en"},
		Term:          term,
		SessionID:     "s_1",
		ThreadID:      "th_main",
		BotID:         "bot_main",
		BotSlug:       "main",
		DefaultModel:  "gpt-5.2",
		ExecutionMode: "AUTO",
		DisablePlane1: true,
	})

	// 1. P0 #5: SubmitTurn populates activeTurnID
	if _, err := b.SubmitTurn(context.Background(), "th_main", "hello", "AUTO"); err != nil {
		t.Fatalf("SubmitTurn: %v", err)
	}
	b.r.mu.Lock()
	gotTurn := b.r.activeTurnID
	b.r.mu.Unlock()
	if gotTurn != "tn_42" {
		t.Fatalf("P0 #5 REGRESSION: SubmitTurn did not update r.activeTurnID, got %q", gotTurn)
	}

	// 2. P0 #5: StartThreadStream terminal event clears activeTurnID
	ctx, cancel := context.WithCancel(context.Background())
	b.StartThreadStream(ctx, "th_main", 10, func(msg tui.ThreadMsg) {
		if msg.Kind == "turn.succeeded" {
			cancel()
		}
	})
	b.r.mu.Lock()
	gotTurnAfter := b.r.activeTurnID
	b.r.mu.Unlock()
	if gotTurnAfter != "" {
		t.Fatalf("P0 #5 REGRESSION: terminal turn event did not clear r.activeTurnID, got %q", gotTurnAfter)
	}

	// 3. P0 #5: CreateBot clears stale activeTurnID
	b.r.mu.Lock()
	b.r.activeTurnID = "tn_stale"
	b.r.mu.Unlock()
	if _, err := b.CreateBot(context.Background(), "qa", "test"); err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	b.r.mu.Lock()
	if b.r.activeTurnID != "" {
		t.Fatalf("P0 #5 REGRESSION: CreateBot left stale activeTurnID=%q", b.r.activeTurnID)
	}
	b.r.activeBotID = "bot_main"
	b.r.activeBotSlug = "main"
	b.r.activeThreadID = "th_main"
	b.r.activeBotModel = "gpt-5.2"
	b.r.mu.Unlock()

	// 4. Peer-bot SwitchModel MUST NOT desync active bot header model
	if err := b.SwitchModel(context.Background(), "bot_sec", "deepseek-r1"); err != nil {
		t.Fatalf("SwitchModel peer: %v", err)
	}
	if sess := b.Session(); sess.Model != "gpt-5.2" {
		t.Fatalf("peer-bot SwitchModel desynced active session model: got %q want gpt-5.2", sess.Model)
	}

	// 5. /bot use security syncs active bot model to claude-4; /bot rm security resets to primary bot!
	if _, _, err := b.RunSlashFallback(context.Background(), "/bot use security"); err != nil {
		t.Fatalf("/bot use security: %v", err)
	}
	if sess := b.Session(); sess.Slug != "security" || sess.Model != "claude-4" {
		t.Fatalf("expected active bot security with model claude-4, got %+v", sess)
	}
	if _, _, err := b.RunSlashFallback(context.Background(), "/bot rm security"); err != nil {
		t.Fatalf("/bot rm security: %v", err)
	}
	if sess := b.Session(); sess.BotID != "bot_main" || sess.Slug != "main" || sess.Model != "gpt-5.2" {
		t.Fatalf("deleting active bot did not reset to primary bot: %+v", sess)
	}

	// 6. /model list, /model default, /model rm MUST NOT patch bot with "list"/"default"/"rm"!
	for _, cmd := range []string{"/model list", "/model default gpt-5.3", "/model rm old-model"} {
		if _, _, err := b.RunSlashFallback(context.Background(), cmd); err != nil {
			t.Fatalf("%q failed: %v", cmd, err)
		}
	}
	mu.Lock()
	if patchedModels["bot_main"] != "" {
		t.Fatalf("REGRESSION: /model subcommand patched bot_main with %q!", patchedModels["bot_main"])
	}
	if defaultModelID != "gpt-5.3" || deletedModelID != "old-model" {
		t.Fatalf("unexpected model ops: default=%q deleted=%q", defaultModelID, deletedModelID)
	}
	mu.Unlock()

	// 7. /workspace wake-cloud MUST NOT silently flip AUTO -> CLOUD!
	ws, err := b.SwitchWorkspaceMode(context.Background(), "WAKE_CLOUD")
	if err != nil {
		t.Fatalf("SwitchWorkspaceMode WAKE_CLOUD: %v", err)
	}
	if ws.Mode != "AUTO" || ws.Cloud.ID != "ws_cld_9" {
		t.Fatalf("WAKE_CLOUD silently flipped mode or missed cloud ID: %+v", ws)
	}
}

func TestPR2_SettingsPersistenceViaLoadDiskConfigAndInlineCommands(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := SaveConfig(cfgPath, Config{
		RuntimeURL: "https://disk.example.test",
		UserAPIKey: "disk_key",
		Lang:       "zh-CN",
	}); err != nil {
		t.Fatal(err)
	}
	// Set transient env vars that MUST NOT be persisted by SaveSettings!
	t.Setenv("LYONBRUV_RUNTIME_URL", "https://transient-env.example.test")
	t.Setenv("LYONBRUV_API_KEY", "transient_env_key")

	term := ui.NewTestTerminal(strings.NewReader(""), &bytes.Buffer{}, 100, 24, false)
	b := newTUIBackend(REPLOptions{
		Config:        Config{RuntimeURL: "https://transient-env.example.test", UserAPIKey: "transient_env_key", Lang: "zh-CN"},
		ConfigPath:    cfgPath,
		Term:          term,
		DisablePlane1: true,
	})
	if err := b.SaveSettings(context.Background(), tui.SettingsUpdate{
		Theme:        "sigil",
		Density:      "compact",
		Lang:         "en",
		ShowThinking: true,
		Effort:       "high",
	}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	disk, err := LoadDiskConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadDiskConfig: %v", err)
	}
	if disk.Theme != "sigil" || disk.Density != "compact" || disk.Lang != "en" || !disk.ShowThinking || disk.Effort != "high" {
		t.Fatalf("settings not persisted accurately: %+v", disk)
	}
	if disk.RuntimeURL != "https://disk.example.test" || disk.UserAPIKey != "disk_key" {
		t.Fatalf("SaveSettings polluted disk config with transient env vars: %+v", disk)
	}
	if raw, err := os.ReadFile(cfgPath); err != nil || !strings.Contains(string(raw), `"effort": "high"`) {
		t.Fatalf("expected effort persisted in JSON file, got: %s", string(raw))
	}

	// Verify /connect, /copy, /permissions, /settings work cleanly in --inline REPL (no unknown command!)
	var out bytes.Buffer
	r := NewREPL(REPLOptions{
		Inline:        true,
		Config:        Config{Lang: "en"},
		ConfigPath:    cfgPath,
		Out:           &out,
		DisablePlane1: true,
	})
	for _, cmd := range []string{"/connect", "/copy", "/permissions on", "/permissions off", "/settings"} {
		if _, err := r.HandleSlashCommand(context.Background(), cmd); err != nil {
			t.Fatalf("inline REPL command %q returned error: %v", cmd, err)
		}
	}
	if !strings.Contains(out.String(), "lyonbruv models connect") || !strings.Contains(out.String(), "No reply available") {
		t.Fatalf("unexpected inline REPL output:\n%s", out.String())
	}
}
