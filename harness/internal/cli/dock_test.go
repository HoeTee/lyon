package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/king-ly01/lyon-harness/internal/ui"
)

func TestInteractiveAliasesAndTurnRouting(t *testing.T) {
	mock := newMockControlPlane()
	srv := httptest.NewServer(mock)
	defer srv.Close()
	var out bytes.Buffer
	term := ui.NewTestTerminal(strings.NewReader("\r\x1b[B\r\x1b[B\r"), &out, 100, 24, false)
	r := NewREPL(REPLOptions{Client: NewClient(Config{RuntimeURL: srv.URL}), Term: term, Out: &out, SessionID: "s_01", ThreadID: "th_1", BotID: "bot_main", LocalWorkspaceID: "ws_loc_1", CloudWorkspaceID: "ws_cld_1"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	run := func(cmd string) {
		t.Helper()
		if _, err := r.HandleSlashCommand(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	run("/models")
	if r.defaultModel != "gpt-5.2" {
		t.Fatal(r.defaultModel)
	}
	run("/model test-model")
	run("/theme")
	if _, theme := term.Display(); theme != "sigil" || !strings.Contains(r.dockStatusLeft(), "test-model · local+cloud") {
		t.Fatal(r.dockStatusLeft(), theme)
	}
	for _, tc := range []struct{ cmd, mode, target string }{{"", "AUTO", ""}, {"/workspace", "LOCAL", "ws_loc_1"}, {"/cloud", "CLOUD", "ws_cld_1"}, {"/ws auto", "AUTO", ""}} {
		if tc.cmd != "" {
			run(tc.cmd)
		}
		out.Reset()
		if err := r.RunTurn(ctx, "hi"); err != nil {
			t.Fatal(err)
		}
		mock.mu.Lock()
		body := mock.lastBodies["POST /v1/threads/th_1/turns"]
		mock.mu.Unlock()
		target, _ := body["target_workspace_id"].(string)
		if body["execution_hint"] != tc.mode || target != tc.target {
			t.Fatalf("%s: %v", tc.cmd, body)
		}
		if got := out.String(); strings.Count(got, "3680 tokens") != 1 || strings.Contains(got, "⛁ Tokens:") {
			t.Fatalf("turn footer: %q", got)
		}
	}
}

func TestWaitingTurnStops(t *testing.T) {
	for _, tc := range []struct {
		name, reason, snapshot string
		blocked                bool
	}{
		{"blocked event", "BLOCKED_UNKNOWN", "", true},
		{"blocked snapshot", "", `{"turn":{"status":"WAITING"},"blocked_unknown":true}`, true},
		{"completed snapshot", "", `{"status":"SUCCEEDED"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var streams atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/v1/threads/t/turns":
					fmt.Fprint(w, `{"turn_id":"a"}`)
				case "/v1/threads/t/events":
					streams.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "event: durable\ndata: {\"kind\":\"tool.started\",\"payload\":{\"tool\":\"read\"}}\n\n")
					w.(http.Flusher).Flush()
					if tc.reason != "" {
						time.Sleep(300 * time.Millisecond)
					}
					fmt.Fprintf(w, "event: durable\ndata: {\"kind\":\"turn.waiting\",\"payload\":{\"reason\":%q}}\n\n", tc.reason)
				case "/v1/inbox":
					if tc.reason != "" {
						t.Error("blocked event queried inbox")
					}
					fmt.Fprint(w, `[]`)
				case "/v1/threads/t/snapshot":
					fmt.Fprint(w, tc.snapshot)
				default:
					http.NotFound(w, req)
				}
			}))
			defer srv.Close()
			var out bytes.Buffer
			r := NewREPL(REPLOptions{Client: NewClient(Config{RuntimeURL: srv.URL}), Term: ui.NewTestTerminal(nil, &out, 100, 24, false), Out: &out, ThreadID: "t"})
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err := r.RunTurn(ctx, "run")
			if tc.blocked && !errors.Is(err, errTurnBlockedUnknown) || !tc.blocked && err != nil || streams.Load() != 1 || r.activity != nil {
				t.Fatalf("err=%v streams=%d", err, streams.Load())
			}
			if strings.Count(out.String(), "╰─ read") != 1 {
				t.Fatal(out.String())
			}
			if tc.reason != "" && (!strings.Contains(out.String(), "运行 read…") || !strings.Contains(out.String(), "[ × blocked ]")) {
				t.Fatal(out.String())
			}
		})
	}
}

func TestCloudStartupAndFallback(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("LYONBRUV_WS_DAEMON", "")
	t.Setenv("LYON_WS_DAEMON", "")
	for _, cloud := range []bool{true, false} {
		t.Run(fmt.Sprintf("cloud=%t", cloud), func(t *testing.T) {
			var wakes, probes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/sessions":
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if cloud && (body["execution_kind"] != "CLOUD" || body["wake_cloud"] != true) || !cloud && body["execution_kind"] != "LOCAL" {
						t.Error(body)
					}
					fmt.Fprint(w, `{"session_id":"s","thread_id":"t","cloud_workspace_id":"c","status":"CREATING"}`)
				case "/v1/me/computer/wake":
					wakes.Add(1)
					fmt.Fprint(w, `{"workspace_id":"c","status":"STARTING"}`)
				case "/v1/workspaces/c":
					probes.Add(1)
					fmt.Fprint(w, `{"status":"RUNNING"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			var notices bytes.Buffer
			opts, err := startSession(context.Background(), NewClient(Config{RuntimeURL: srv.URL}), Config{}, globalFlags{cloud: cloud}, true, &notices)
			if err != nil || opts.CloudWorkspaceID != "c" || opts.LocalWorkspaceID != "" || wakes.Load() != 1 || probes.Load() != 1 {
				t.Fatalf("%+v %v %s", opts, err, notices.String())
			}
			if !cloud && (opts.ExecutionMode != "AUTO" || strings.Count(notices.String(), "ws-daemon") != 1) {
				t.Fatal(opts.ExecutionMode, notices.String())
			}
		})
	}
}
