package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWaitSubcommandIdleBlockedAndTimeout(t *testing.T) {
	var polls atomic.Int32
	var inboxOpen atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sessions":
			_, _ = w.Write([]byte(`{"sessions":[{"session_id":"s_1"}]}`))
		case "/v1/sessions/s_1/bots":
			_, _ = w.Write([]byte(`{"bots":[{"bot_id":"b_1","slug":"main","thread_id":"th_1","is_primary":true}]}`))
		case "/v1/threads/th_1/snapshot":
			n := polls.Add(1)
			status := "RUNNING"
			if n >= 2 {
				status = "IDLE"
			}
			_, _ = w.Write([]byte(`{"thread_id":"th_1","status":"` + status + `","last_seq":5}`))
		case "/v1/threads/th_stuck/snapshot":
			_, _ = w.Write([]byte(`{"thread_id":"th_stuck","status":"RUNNING","last_seq":1}`))
		case "/v1/inbox":
			if inboxOpen.Load() {
				_, _ = w.Write([]byte(`{"items":[{"item_id":"inb_1","thread_id":"th_1","bot_id":"b_1","kind":"APPROVAL","status":"OPEN"}]}`))
			} else {
				_, _ = w.Write([]byte(`{"items":[]}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Resolves primary bot automatically and waits until RUNNING -> IDLE
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{"--runtime-url", srv.URL, "wait", "--until", "idle", "--interval", "10ms", "--timeout", "2s", "--json"}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%s)", code, errOut.String())
	}
	var res waitResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("invalid json %q: %v", out.String(), err)
	}
	if res.ThreadID != "th_1" || res.BotSlug != "main" || res.State != "idle" {
		t.Fatalf("unexpected wait result: %+v", res)
	}

	// 2. Detects --until blocked when open inbox item exists
	inboxOpen.Store(true)
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{"--runtime-url", srv.URL, "wait", "--thread", "th_1", "--until", "blocked", "--interval", "10ms", "--timeout", "1s", "--json"}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("expected exit 0 for blocked, got %d (stderr=%s)", code, errOut.String())
	}
	res = waitResult{}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if res.State != "blocked" || res.OpenInbox != 1 {
		t.Fatalf("expected blocked with open_inbox=1, got %+v", res)
	}

	// 3. Returns deterministic exit code 124 on timeout
	inboxOpen.Store(false)
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{"--runtime-url", srv.URL, "wait", "--thread", "th_stuck", "--until", "idle", "--interval", "10ms", "--timeout", "60ms"}, strings.NewReader(""), &out, &errOut)
	if code != 124 {
		t.Fatalf("expected exit 124 on timeout, got %d (stderr=%s)", code, errOut.String())
	}
}
