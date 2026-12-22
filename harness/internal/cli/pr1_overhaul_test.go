package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPR1_GlobalBoolFlagEqualsFalseAndSubcommandHelpNeverMutates(t *testing.T) {
	// 1. Boolean flags with =false MUST parse as false, not true.
	gf, sub, _, err := parseLeadingGlobalFlags([]string{
		"--yolo=false", "--cloud=false", "--no-daemon=false",
		"--ephemeral-daemon=false", "--json=false", "-c=false", "--inline=false",
		"status",
	})
	if err != nil {
		t.Fatalf("parseLeadingGlobalFlags: %v", err)
	}
	if sub != "status" || gf.autoApprove || gf.cloud || gf.noDaemon || gf.ephemeralDaemon || gf.jsonOut || gf.continueLast || gf.inline {
		t.Fatalf("expected all =false flags to be false, got sub=%q gf=%+v", sub, gf)
	}

	// 2. `lyonbruv logout --help` MUST print help and NEVER call /v1/auth/logout or wipe config.json.
	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "config.json")
	if err := SaveConfig(cfgPath, Config{RuntimeURL: "https://keep.example.test", UserAPIKey: "keep_token"}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	var mu sync.Mutex
	var mutatingCalls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		mutatingCalls = append(mutatingCalls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	for _, args := range [][]string{
		{"--config", cfgPath, "--runtime-url", srv.URL, "logout", "--help"},
		{"--config", cfgPath, "--runtime-url", srv.URL, "logout", "-h"},
		{"--config", cfgPath, "--runtime-url", srv.URL, "plugin", "remove", "--help"},
		{"--config", cfgPath, "--runtime-url", srv.URL, "sessions", "rm", "--help"},
		{"--config", cfgPath, "--runtime-url", srv.URL, "models", "rm", "--help"},
		{"--config", cfgPath, "--runtime-url", srv.URL, "bot", "rm", "--help"},
	} {
		var out, errOut bytes.Buffer
		code := Run(context.Background(), args, strings.NewReader(""), &out, &errOut)
		if code != 0 {
			t.Fatalf("help args %v failed: code=%d out=%q err=%q", args, code, out.String(), errOut.String())
		}
		if !strings.Contains(out.String(), "Usage:") {
			t.Fatalf("help args %v did not print Usage, got %q", args, out.String())
		}
	}
	mu.Lock()
	if len(mutatingCalls) != 0 {
		t.Fatalf("help flags triggered HTTP calls: %v", mutatingCalls)
	}
	mu.Unlock()
	diskAfter, err := LoadDiskConfig(cfgPath)
	if err != nil || diskAfter.UserAPIKey != "keep_token" {
		t.Fatalf("logout --help wiped config token: %+v err=%v", diskAfter, err)
	}
}

func TestPR1_LoginLogoutDoNotPolluteDiskConfig(t *testing.T) {
	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "config.json")
	if err := SaveConfig(cfgPath, Config{
		RuntimeURL:  "https://disk-runtime.example.test",
		UserAPIKey:  "old_token",
		Lang:        "en",
		WSDaemonBin: "/disk/ws-daemon",
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	t.Setenv("LYONBRUV_RUNTIME_URL", "https://transient-env.example.test")
	t.Setenv("LYONBRUV_WS_DAEMON", "/transient/ws-daemon")
	t.Setenv("LYONBRUV_LANG", "zh-CN")
	t.Setenv("LYONBRUV_DAEMON_DIR", t.TempDir())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/auth/me":
			_, _ = w.Write([]byte(`{"user_id":"u_1","username":"alice","role":"user"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/logout":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Login with transient --runtime-url and env vars MUST ONLY update user_api_key on disk.
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{
		"--config", cfgPath, "--runtime-url", srv.URL,
		"login", "--token", "new_tok_123",
	}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("login --token failed: code=%d err=%s", code, errOut.String())
	}
	diskAfterLogin, err := LoadDiskConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadDiskConfig after login: %v", err)
	}
	if diskAfterLogin.UserAPIKey != "new_tok_123" ||
		diskAfterLogin.RuntimeURL != "https://disk-runtime.example.test" ||
		diskAfterLogin.WSDaemonBin != "/disk/ws-daemon" ||
		diskAfterLogin.Lang != "en" {
		t.Fatalf("login polluted disk config with transient flags/env: %+v", diskAfterLogin)
	}

	// Logout MUST ONLY clear user_api_key without polluting other fields.
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{
		"--config", cfgPath, "--runtime-url", srv.URL,
		"logout", "--json",
	}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), `"logged_out"`) {
		t.Fatalf("logout --json failed: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
	diskAfterLogout, err := LoadDiskConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadDiskConfig after logout: %v", err)
	}
	if diskAfterLogout.UserAPIKey != "" ||
		diskAfterLogout.RuntimeURL != "https://disk-runtime.example.test" ||
		diskAfterLogout.WSDaemonBin != "/disk/ws-daemon" ||
		diskAfterLogout.Lang != "en" {
		t.Fatalf("logout polluted disk config: %+v", diskAfterLogout)
	}
}

func TestPR1_RootHelpSlimmingLoginHelpAndFriendlyAuthHints(t *testing.T) {
	// 1. Default help is slim (shows status, hides Advanced daemon/ask/wait until --all).
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"help"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("help failed: %d", code)
	}
	slim := out.String()
	if !strings.Contains(slim, "status") || !strings.Contains(slim, "sessions") || !strings.Contains(slim, "help --all") {
		t.Fatalf("slim help missing core commands:\n%s", slim)
	}
	if strings.Contains(slim, "Advanced (Automation") {
		t.Fatalf("slim help should fold Advanced commands behind --all:\n%s", slim)
	}

	out.Reset()
	if code := Run(context.Background(), []string{"help", "--all"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("help --all failed: %d", code)
	}
	full := out.String()
	for _, want := range []string{"Advanced", "daemon", "ask", "inbox", "wait", "exec"} {
		if !strings.Contains(full, want) {
			t.Fatalf("help --all missing %q:\n%s", want, full)
		}
	}

	// 2. login --help hides unimplemented --google/--github/--oidc; passing --google checks /v1/auth/methods.
	out.Reset()
	if code := Run(context.Background(), []string{"login", "--help"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("login --help failed: %d", code)
	}
	for _, hidden := range []string{"--google", "--github", "--oidc"} {
		if strings.Contains(out.String(), hidden) {
			t.Fatalf("login --help should hide %s:\n%s", hidden, out.String())
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/auth/methods" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"methods":[{"id":"password","label":"Password","flow":"password","enabled":true},{"id":"google","label":"Google","flow":"oauth_poll","enabled":false}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	out.Reset()
	errOut.Reset()
	code := Run(context.Background(), []string{"--runtime-url", srv.URL, "login", "--google"}, strings.NewReader(""), &out, &errOut)
	if code == 0 || !strings.Contains(errOut.String(), `not enabled`) {
		t.Fatalf("expected disabled auth method error for --google, got code=%d err=%q", code, errOut.String())
	}

	// 3. Unauthenticated post-login commands show friendly "请先运行 lyonbruv login" hint.
	emptyCfg := filepath.Join(t.TempDir(), "empty.json")
	for _, k := range []string{"LYONBRUV_API_KEY", "LYON_API_KEY"} {
		t.Setenv(k, "")
	}
	for _, cmdArgs := range [][]string{
		{"--config", emptyCfg, "models", "list"},
		{"--config", emptyCfg, "plugin", "list"},
		{"--config", emptyCfg, "repo", "list"},
		{"--config", emptyCfg, "bot", "list"},
		{"--config", emptyCfg, "review"},
		{"--config", emptyCfg, "sessions", "list"},
	} {
		out.Reset()
		errOut.Reset()
		code := Run(context.Background(), cmdArgs, strings.NewReader(""), &out, &errOut)
		if code == 0 || !strings.Contains(errOut.String(), "请先运行 lyonbruv login") {
			t.Fatalf("cmd %v expected friendly login hint, got code=%d err=%q", cmdArgs, code, errOut.String())
		}
	}
}

func TestPR1_StatusSessionsDoctorFailExitAndModelOverride(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpHome)
	t.Setenv("LYONBRUV_DAEMON_DIR", filepath.Join(tmpHome, "daemon"))
	workDir := filepath.Join(tmpHome, "proj")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	var (
		mu              sync.Mutex
		deletedSID      string
		gotTurnModel    string
		projectThreadOp int
		gotFromTail     bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/healthz":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/auth/me":
			_, _ = w.Write([]byte(`{"user_id":"u_alice","username":"alice","role":"user"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/capabilities":
			_, _ = w.Write([]byte(`{"api_major":1,"contract_version":"1.1.0","runtime_version":"4.6.0","features":{"project_threads":true,"session_delete":true},"routing":{"default_model":"gpt-default","web_search":"configured"},"streams":{"user_feed":true,"delta_resume":true,"usage_counters":5}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			_, _ = w.Write([]byte(`{"models":[{"id":"gpt-default","is_default":true},{"id":"claude-override"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`{"sessions":[{"session_id":"s_100","status":"OPEN","default_workspace_id":"ws_1"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`{"session_id":"s_new","thread_id":"th_new","bot_id":"bot_main"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/sessions/s_100":
			mu.Lock()
			deletedSID = "s_100"
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/threads/project"):
			mu.Lock()
			projectThreadOp++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"thread_id":"th_hijacked"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/workspaces/local/pair":
			_, _ = w.Write([]byte(`{"workspace_id":"ws_loc_1","tunnel_endpoint":"127.0.0.1:9090","pair_token":"pt"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/threads/th_new/turns":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if opts, ok := req["options"].(map[string]any); ok {
				mu.Lock()
				gotTurnModel, _ = opts["model"].(string)
				mu.Unlock()
			}
			_, _ = w.Write([]byte(`{"turn_id":"tn_1","thread_id":"th_new","status":"RUNNING","cursor":0}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/threads/th_new/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: durable\nid: 1\ndata: {\"seq\":1,\"thread_id\":\"th_new\",\"turn_id\":\"tn_1\",\"kind\":\"turn.succeeded\",\"payload\":{\"content\":\"OK\"}}\n\n"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/events":
			mu.Lock()
			gotFromTail = r.URL.Query().Get("from") == "tail"
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: user_feed\nid: 9\ndata: {\"feed_seq\":9,\"kind\":\"ping\",\"payload\":{}}\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. `lyonbruv status --json` (trailing --json!)
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{"--runtime-url", srv.URL, "--api-key", "k", "status", "--json"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), `"default_model": "gpt-default"`) || !strings.Contains(out.String(), `"logged_in": true`) {
		t.Fatalf("status --json failed: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}

	// 2. `lyonbruv sessions list --json` and `lyonbruv sessions rm s_100`
	saveWorkspaceSession(workDir, workspaceSessionEntry{SessionID: "s_100", ThreadID: "th_100"})
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{"--runtime-url", srv.URL, "--api-key", "k", "sessions", "list", "--json"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "s_100") {
		t.Fatalf("sessions list --json failed: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{"--runtime-url", srv.URL, "--api-key", "k", "sessions", "rm", "s_100"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || deletedSID != "s_100" {
		t.Fatalf("sessions rm failed: code=%d deletedSID=%q err=%s", code, deletedSID, errOut.String())
	}
	if _, ok := loadWorkspaceSession(workDir); ok {
		t.Fatalf("sessions rm should remove matching cwd anchor from sessions.json")
	}

	// 3. Bare startSession creates clean new session and NEVER hijacks via /threads/project
	//    AND `--model claude-override` sends options.model in SubmitTurnReq!
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{
		"--runtime-url", srv.URL, "--api-key", "k",
		"--local", workDir, "--no-daemon",
		"--model", "claude-override",
		"-p", "hello",
	}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("-p --model failed: code=%d err=%s", code, errOut.String())
	}
	mu.Lock()
	if projectThreadOp != 0 {
		t.Fatalf("bare startup must NOT call /threads/project (called %d times)", projectThreadOp)
	}
	if gotTurnModel != "claude-override" {
		t.Fatalf("expected turn options.model=claude-override, got %q", gotTurnModel)
	}
	mu.Unlock()

	// 4. Plane-1 StreamUserEventsFromTail sends ?from=tail
	c := NewClient(Config{RuntimeURL: srv.URL, UserAPIKey: "k"})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = c.StreamUserEventsFromTail(ctx, func(SessionFeedEvent) error { return ErrStopStream })
	mu.Lock()
	if !gotFromTail {
		t.Fatalf("expected StreamUserEventsFromTail to pass ?from=tail")
	}
	mu.Unlock()

	// 5. `lyonbruv doctor` fails with non-zero exit code when unauthenticated or when config has forbidden LLM key
	badCfg := filepath.Join(tmpHome, "bad-config.json")
	if err := os.WriteFile(badCfg, []byte(`{"runtime_url":"`+srv.URL+`","user_api_key":"k","openai_api_key":"sk-bad"}`), 0o600); err != nil {
		t.Fatalf("write bad config: %v", err)
	}
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{"--config", badCfg, "doctor", "--json"}, strings.NewReader(""), &out, &errOut)
	if code == 0 || !strings.Contains(out.String(), `"ok": false`) || !strings.Contains(out.String(), "forbidden LLM/WebSearch key") {
		t.Fatalf("doctor must fail non-zero on forbidden LLM key in config: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
}

func TestPR1_PerDirDaemonIsolationAndStopAll(t *testing.T) {
	stateRoot := filepath.Join(t.TempDir(), "state")
	t.Setenv("XDG_STATE_HOME", stateRoot)
	t.Setenv("LYONBRUV_DAEMON_DIR", "")
	t.Setenv("LYON_DAEMON_DIR", "")

	// Default DaemonDir MUST live under XDG_STATE_HOME/lyonbruv/daemon (NEVER ~/.lyon/daemon)
	dd := DaemonDir()
	wantDir := filepath.Join(stateRoot, "lyonbruv", "daemon")
	if dd != wantDir {
		t.Fatalf("DaemonDir() = %q, want %q", dd, wantDir)
	}
	if strings.Contains(dd, ".lyon") {
		t.Fatalf("DaemonDir must never touch ~/.lyon: %q", dd)
	}

	dirA := filepath.Join(t.TempDir(), "repo-a")
	dirB := filepath.Join(t.TempDir(), "repo-b")
	if err := SaveSupervisorStateFor(dirA, SupervisorState{PID: 999991, WorkspaceID: "ws_a", RootDir: dirA}); err != nil {
		t.Fatalf("SaveSupervisorStateFor A: %v", err)
	}
	if err := SaveSupervisorStateFor(dirB, SupervisorState{PID: 999992, WorkspaceID: "ws_b", RootDir: dirB}); err != nil {
		t.Fatalf("SaveSupervisorStateFor B: %v", err)
	}

	stA, err := LoadSupervisorStateFor(dirA)
	if err != nil || stA.WorkspaceID != "ws_a" {
		t.Fatalf("dir A state corrupted: %+v err=%v", stA, err)
	}
	stB, err := LoadSupervisorStateFor(dirB)
	if err != nil || stB.WorkspaceID != "ws_b" {
		t.Fatalf("dir B state corrupted: %+v err=%v", stB, err)
	}
	all := ListAllSupervisorStates()
	if len(all) != 2 {
		t.Fatalf("expected 2 isolated dir states, got %d", len(all))
	}

	// `lyonbruv daemon status --all --json` lists both
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{"daemon", "status", "--all", "--json"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "ws_a") || !strings.Contains(out.String(), "ws_b") {
		t.Fatalf("daemon status --all failed: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}

	// `stopLocalDaemonForAccountChange` clears ALL per-dir daemon states
	stopLocalDaemonForAccountChange()
	if rem := ListAllSupervisorStates(); len(rem) != 0 {
		t.Fatalf("expected all dir daemon states cleared, got %+v", rem)
	}
}
