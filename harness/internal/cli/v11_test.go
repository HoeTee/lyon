package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestV11CapabilitiesFallbackAndResyncDownward(t *testing.T) {
	var (
		mu             sync.Mutex
		eventReqCount  int
		seenLastEvents []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/capabilities":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"legacy"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/threads/th_1/snapshot":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"thread_id":"th_1","applied_seq":2,"last_seq":2,"delta_cursor":"100-1","turn":{"turn_id":"tn_1","status":"RUNNING","revision":3}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/threads/th_1/events":
			mu.Lock()
			eventReqCount++
			n := eventReqCount
			seenLastEvents = append(seenLastEvents, r.Header.Get("Last-Event-ID"))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				_, _ = w.Write([]byte("event: resync\ndata: {\"reason\":\"CURSOR_EXPIRED\",\"snapshot_url\":\"/v1/threads/th_1/snapshot\"}\n\n"))
			} else {
				_, _ = w.Write([]byte("event: durable\nid: 3\ndata: {\"seq\":3,\"thread_id\":\"th_1\",\"turn_id\":\"tn_1\",\"kind\":\"turn.succeeded\",\"payload\":{\"content\":\"RECOVERED\"}}\n\n"))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(Config{RuntimeURL: srv.URL, UserAPIKey: "k"})
	caps, err := client.GetCapabilities(context.Background())
	if err != nil {
		t.Fatalf("GetCapabilities legacy 404 fallback failed: %v", err)
	}
	if caps.APIMajor != 1 || caps.ContractVersion != "1.0.0" {
		t.Fatalf("unexpected fallback caps: %+v", caps)
	}

	snap, err := client.GetThreadSnapshot(context.Background(), "th_1")
	if err != nil {
		t.Fatalf("GetThreadSnapshot: %v", err)
	}
	if snap.LastSeq != 2 || snap.TurnID != "tn_1" || snap.Revision != 3 {
		t.Fatalf("canonical snapshot decode failed: %+v", snap)
	}

	var gotDone bool
	err = client.StreamThreadEvents(context.Background(), "th_1", 99, func(frame ThreadSSEFrame) error {
		if frame.EventType == "resync" && frame.Resync != nil {
			s, serr := client.GetThreadSnapshot(context.Background(), "th_1")
			if serr != nil {
				return serr
			}
			frame.Resync.Snapshot = s
			return nil
		}
		if frame.EventType == "durable" && frame.Durable != nil && frame.Durable.Kind == "turn.succeeded" {
			gotDone = true
			return ErrStopStream
		}
		return nil
	})
	if err != nil {
		t.Fatalf("StreamThreadEvents resync error: %v", err)
	}
	if !gotDone {
		t.Fatalf("expected turn.succeeded after downward resync")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seenLastEvents) < 2 || seenLastEvents[1] != "2" {
		t.Fatalf("expected second SSE request to reset Last-Event-ID downward to 2, got %v", seenLastEvents)
	}
}

func TestV11YoloNeverAutoApprovesBotCreateProposal(t *testing.T) {
	var resolvedCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"session_id":"s_1","thread_id":"th_1","bot_id":"b_1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/capabilities":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"api_major":1,"contract_version":"1.1.0","features":{}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/workspaces/local/pair":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"workspace_id":"ws_1","tunnel_endpoint":"127.0.0.1:9090","pair_token":"tok"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/threads/th_1/turns":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"turn_id":"tn_1","thread_id":"th_1","status":"QUEUED","cursor":0}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/threads/th_1/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: durable\nid: 1\ndata: {\"seq\":1,\"thread_id\":\"th_1\",\"turn_id\":\"tn_1\",\"kind\":\"turn.waiting\",\"payload\":{}}\n\n"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/inbox":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"item_id":"inb_prop","thread_id":"th_1","kind":"BOT_CREATE_PROPOSAL","title":"Create bot ai-scout","status":"OPEN"}]}`))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/inbox/"):
			resolvedCount++
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	workDir := t.TempDir()
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{
		"--runtime-url", srv.URL, "--api-key", "k",
		"--local", workDir, "--no-daemon",
		"--yolo", "-p", "create 3 bots",
	}, strings.NewReader(""), &out, &errOut)
	if code == 0 {
		t.Fatalf("expected waiting non-zero exit for BOT_CREATE_PROPOSAL under --yolo")
	}
	if resolvedCount != 0 {
		t.Fatalf("SECURITY VIOLATION: --yolo auto-resolved BOT_CREATE_PROPOSAL (%d calls)", resolvedCount)
	}
}

func TestV11REPLNewSlashCommands(t *testing.T) {
	var (
		mu       sync.Mutex
		memCalls int
		rotCalls int
		priCalls int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/me/memories":
			mu.Lock()
			memCalls++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"memory_id":"mem_1","key":"lang","content":"Go 1.24","scope":"USER"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/me/memories":
			_, _ = w.Write([]byte(`{"memories":[{"memory_id":"mem_1","key":"lang","content":"Go 1.24","scope":"USER"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/b_1/schedules":
			mu.Lock()
			rotCalls++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"routine_id":"rt_1","cron_expr":"30 8 * * *","timezone":"Asia/Shanghai","enabled":true,"prompt":"daily news"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots":
			_, _ = w.Write([]byte(`{"bots":[{"bot_id":"b_1","slug":"assistant","is_primary":true,"thread_id":"th_1"},{"bot_id":"b_2","slug":"reviewer","is_primary":false,"thread_id":"th_2"}]}`))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/me/primary-bot":
			mu.Lock()
			priCalls++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"status":"OK"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/threads/th_1/history":
			_, _ = w.Write([]byte(`{"messages":[{"seq":1,"role":"user","content":"hi"},{"seq":2,"role":"assistant","content":"hello"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	r := NewREPL(REPLOptions{
		Client:        NewClient(Config{RuntimeURL: srv.URL, UserAPIKey: "k"}),
		Config:        Config{RuntimeURL: srv.URL, Lang: "en"},
		Out:           &out,
		SessionID:     "s_1",
		ThreadID:      "th_1",
		BotID:         "b_1",
		BotSlug:       "assistant",
		ExecutionMode: "CLOUD",
		DisablePlane1: true,
	})

	for _, cmd := range []string{
		"/remember lang Go 1.24",
		"/memory",
		"/routine add 30 8 * * * Asia/Shanghai daily news",
		"/bot primary reviewer",
		"/history 5",
		"/theme sigil",
		"/density compact",
	} {
		if _, err := r.HandleSlashCommand(context.Background(), cmd); err != nil {
			t.Fatalf("command %q failed: %v (out=%s)", cmd, err, out.String())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if memCalls != 1 || rotCalls != 1 || priCalls != 1 {
		t.Fatalf("expected mem=1 rot=1 pri=1, got mem=%d rot=%d pri=%d\nout=%s", memCalls, rotCalls, priCalls, out.String())
	}
	if !strings.Contains(out.String(), "hello") {
		t.Fatalf("expected /history output to contain 'hello', got:\n%s", fmt.Sprint(out.String()))
	}
}
