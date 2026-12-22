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
	"strings"
	"sync"
	"testing"
)

func TestOneShotPrintExecContinueAutoApproveAndDoctor(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpHome)
	workDir := filepath.Join(tmpHome, "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}

	var (
		mu             sync.Mutex
		createCount    int
		submitCount    int
		resolvedItems  []string
		approvalParked bool
		approvalDone   bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/healthz":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		case r.Method == http.MethodGet && r.URL.Path == "/v1/auth/me":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"user_id":"u_1","username":"alice","role":"user"}`))
			return
		case r.Method == http.MethodGet && r.URL.Path == "/v1/capabilities":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"api_major":1,"contract_version":"1.1.0","runtime_version":"4.6.0","features":{"session_delete":true},"routing":{"default_model":"business-gpt-6.3-astra","web_search":"configured"},"streams":{"user_feed":true,"delta_resume":true,"usage_counters":5}}`))
			return
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"id":"business-gpt-6.3-astra","provider":"openai"}]}`))
			return
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions":
			mu.Lock()
			createCount++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"session_id":"sess_1","thread_id":"thr_1","bot_id":"bot_1","status":"ACTIVE"}`))
			return
		case r.Method == http.MethodPost && r.URL.Path == "/v1/workspaces/local/pair":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"workspace_id":"ws_1","tunnel_endpoint":"127.0.0.1:9090","pair_token":"tok_1","expires_in_seconds":300}`))
			return
		case r.Method == http.MethodPost && r.URL.Path == "/v1/threads/thr_1/turns":
			mu.Lock()
			submitCount++
			n := submitCount
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			prompt, _ := body["input"].(string)
			approvalParked = strings.Contains(prompt, "NEEDS_APPROVAL")
			approvalDone = false
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"turn_id":"turn_%d","thread_id":"thr_1","status":"RUNNING","cursor":0}`, n)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/v1/inbox":
			mu.Lock()
			parked := approvalParked && !approvalDone
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if parked {
				_, _ = w.Write([]byte(`{"items":[{"item_id":"inb_1","thread_id":"thr_1","kind":"APPROVAL","title":"approve exec","status":"OPEN","payload_json":{"command":"git commit"}}]}`))
			} else {
				_, _ = w.Write([]byte(`{"items":[]}`))
			}
			return
		case r.Method == http.MethodPost && r.URL.Path == "/v1/inbox/inb_1/resolve":
			mu.Lock()
			resolvedItems = append(resolvedItems, "inb_1")
			approvalDone = true
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"RESOLVED"}`))
			return
		case r.Method == http.MethodGet && r.URL.Path == "/v1/threads/thr_1/events":
			mu.Lock()
			n := submitCount
			parked := approvalParked && !approvalDone
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			if parked {
				_, _ = fmt.Fprintf(w, "event: durable\nid: 1\ndata: {\"seq\":1,\"thread_id\":\"thr_1\",\"turn_id\":\"turn_%d\",\"kind\":\"turn.waiting\",\"payload\":{}}\n\n", n)
			} else {
				_, _ = fmt.Fprintf(w, "event: delta\ndata: {\"turn_id\":\"turn_%d\",\"kind\":\"assistant.text.delta\",\"text\":\"DONE_%d\"}\n\n", n, n)
				_, _ = fmt.Fprintf(w, "event: delta\ndata: {\"turn_id\":\"turn_%d\",\"kind\":\"turn.usage\",\"tokens_in\":120,\"tokens_out\":30}\n\n", n)
				_, _ = fmt.Fprintf(w, "event: durable\nid: 2\ndata: {\"seq\":2,\"thread_id\":\"thr_1\",\"turn_id\":\"turn_%d\",\"kind\":\"turn.succeeded\",\"payload\":{\"content\":\"DONE_%d\"}}\n\n", n, n)
			}
			if flusher != nil {
				flusher.Flush()
			}
			return
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. lyonbruv doctor
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{"--runtime-url", srv.URL, "--api-key", "test-key", "doctor"}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("doctor exit=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "healthz         : OK") || !strings.Contains(out.String(), "business-gpt-6.3-astra") {
		t.Fatalf("unexpected doctor output:\n%s", out.String())
	}

	// Seed an existing cwd anchor (as an interactive session would) so we can verify
	// isolated `-p` does NOT overwrite it, while `-c -p -` reuses it cleanly.
	saveWorkspaceSession(workDir, workspaceSessionEntry{
		SessionID: "sess_anchor",
		BotID:     "bot_1",
		ThreadID:  "thr_1",
	})

	// 2. lyonbruv -p --output-format json runs in an isolated fresh session WITHOUT overwriting cwd anchor
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{
		"--runtime-url", srv.URL, "--api-key", "test-key",
		"--local", workDir, "--no-daemon",
		"--output-format", "json",
		"-p", "hello world",
	}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("-p json exit=%d err=%s", code, errOut.String())
	}
	var jsonResp map[string]any
	if err := json.Unmarshal(out.Bytes(), &jsonResp); err != nil {
		t.Fatalf("invalid json output: %v\nraw=%s", err, out.String())
	}
	if jsonResp["status"] != "SUCCEEDED" || jsonResp["output"] != "DONE_1" {
		t.Fatalf("unexpected json response: %+v", jsonResp)
	}
	if anchor, ok := loadWorkspaceSession(workDir); !ok || anchor.SessionID != "sess_anchor" {
		t.Fatalf("isolated -p overwrote cwd anchor: ok=%v anchor=%+v", ok, anchor)
	}

	// 3. lyonbruv -c -p - (reads prompt from stdin & reuses saved cwd anchor without POST /v1/sessions)
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{
		"--runtime-url", srv.URL, "--api-key", "test-key",
		"--local", workDir, "--no-daemon",
		"-c", "-p", "-",
	}, strings.NewReader("follow up via stdin\n"), &out, &errOut)
	if code != 0 {
		t.Fatalf("-c -p - exit=%d err=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "DONE_2") {
		t.Fatalf("expected DONE_2 in stdout, got: %s", out.String())
	}
	mu.Lock()
	if createCount != 1 {
		t.Fatalf("expected -c to reuse session (createCount=1), got %d", createCount)
	}
	mu.Unlock()

	// 4. lyonex exec -y auto-approves APPROVAL item and completes cleanly
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{
		"--runtime-url", srv.URL, "--api-key", "test-key",
		"exec", "--local", workDir, "--no-daemon", "-c", "-y", "NEEDS_APPROVAL task",
	}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("exec -y exit=%d err=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "DONE_3") {
		t.Fatalf("expected DONE_3 after auto-approve, got: %s", out.String())
	}
	mu.Lock()
	if len(resolvedItems) != 1 || resolvedItems[0] != "inb_1" {
		t.Fatalf("expected inb_1 auto-approved, got %v", resolvedItems)
	}
	mu.Unlock()

	// 5. --output-format stream-json outputs valid single-line NDJSON (not indented multi-line)
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{
		"--runtime-url", srv.URL, "--api-key", "test-key",
		"--local", workDir, "--no-daemon", "-c",
		"--output-format", "stream-json", "-p", "ndjson check",
	}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("stream-json exit=%d err=%s", code, errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 3 {
		t.Fatalf("expected >=3 NDJSON lines, got %d:\n%s", len(lines), out.String())
	}
	for i, ln := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(ln), &obj); err != nil {
			t.Fatalf("line %d is not valid single-line NDJSON: %v (line=%q)", i, err, ln)
		}
	}

	// 6. --local /nonexistent/path fails fast BEFORE creating a session
	mu.Lock()
	beforeCreate := createCount
	mu.Unlock()
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{
		"--runtime-url", srv.URL, "--api-key", "test-key",
		"--local", filepath.Join(tmpHome, "does-not-exist"), "--no-daemon",
		"-p", "hello",
	}, strings.NewReader(""), &out, &errOut)
	if code == 0 {
		t.Fatalf("expected non-zero exit for nonexistent --local dir")
	}
	mu.Lock()
	if createCount != beforeCreate {
		t.Fatalf("expected no session created for nonexistent dir (before=%d after=%d)", beforeCreate, createCount)
	}
	mu.Unlock()

	// 7. lyonex review --uncommitted submits read-only review prompt
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{
		"--runtime-url", srv.URL, "--api-key", "test-key",
		"review", "--local", workDir, "--no-daemon", "--uncommitted",
	}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("review exit=%d err=%s", code, errOut.String())
	}

	// 8. formatToolArgs preserves && without HTML escaping
	gotArgs := formatToolArgs("exec", map[string]any{"command": "gofmt -l . && go test -race ./..."})
	if gotArgs != "gofmt -l . && go test -race ./..." {
		t.Fatalf("formatToolArgs(exec) = %q", gotArgs)
	}
}

func TestREPLInlineApprovalAndQuestionResume(t *testing.T) {
	var (
		mu       sync.Mutex
		resolved string
		stage    int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/threads/thr_1/turns":
			mu.Lock()
			stage = 1
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"turn_id":"turn_1","thread_id":"thr_1","status":"RUNNING","cursor":0}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/inbox":
			mu.Lock()
			st := stage
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if st == 1 {
				_, _ = w.Write([]byte(`{"items":[{"item_id":"inb_app","thread_id":"thr_1","kind":"APPROVAL","title":"Approve exec","status":"OPEN","payload_json":{"tool_name":"exec","args":{"command":"git commit -m ok"}}}]}`))
			} else {
				_, _ = w.Write([]byte(`{"items":[]}`))
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v1/inbox/inb_app/resolve":
			var body ResolveInboxReq
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			resolved = body.Decision
			stage = 2
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"RESOLVED"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/threads/thr_1/events":
			mu.Lock()
			st := stage
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			if st == 1 {
				_, _ = w.Write([]byte("event: durable\nid: 1\ndata: {\"seq\":1,\"thread_id\":\"thr_1\",\"turn_id\":\"turn_1\",\"kind\":\"turn.waiting\",\"payload\":{}}\n\n"))
			} else {
				_, _ = w.Write([]byte("event: delta\ndata: {\"turn_id\":\"turn_1\",\"kind\":\"assistant.text.delta\",\"text\":\"RESUMED_OK\"}\n\n"))
				_, _ = w.Write([]byte("event: durable\nid: 2\ndata: {\"seq\":2,\"thread_id\":\"thr_1\",\"turn_id\":\"turn_1\",\"kind\":\"turn.succeeded\",\"payload\":{\"content\":\"RESUMED_OK\"}}\n\n"))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	client := NewClient(Config{RuntimeURL: srv.URL, UserAPIKey: "k"})
	repl := NewREPL(REPLOptions{
		Client:        client,
		Config:        Config{RuntimeURL: srv.URL, Lang: "en"},
		In:            strings.NewReader("a\n"), // choose ALWAYS_ALLOW_IN_SESSION
		Out:           &out,
		SessionID:     "s_1",
		ThreadID:      "thr_1",
		BotID:         "b_1",
		BotSlug:       "main",
		ExecutionMode: "LOCAL",
		DisablePlane1: true,
	})
	if err := repl.RunTurn(context.Background(), "commit changes"); err != nil {
		t.Fatalf("RunTurn inline approval error: %v", err)
	}
	mu.Lock()
	gotDec := resolved
	mu.Unlock()
	if gotDec != "ALWAYS_ALLOW_IN_SESSION" {
		t.Fatalf("expected ALWAYS_ALLOW_IN_SESSION, got %q", gotDec)
	}
	if !strings.Contains(out.String(), "RESUMED_OK") {
		t.Fatalf("expected RESUMED_OK after inline approval resume, got:\n%s", out.String())
	}
}
