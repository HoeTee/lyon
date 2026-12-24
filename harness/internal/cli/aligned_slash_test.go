package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAlignedSlashCommands_BrainHandsHarnessDecoupling(t *testing.T) {
	var out bytes.Buffer
	r := NewREPL(REPLOptions{
		Out:              &out,
		SessionID:        "sess_keep",
		ThreadID:         "thr_keep",
		LocalWorkspaceID: "ws_loc_1",
		ExecutionMode:    "AUTO",
		DisablePlane1:    true,
	})

	// 1. /clear clears screen ONLY and preserves active session & thread
	quit, err := r.HandleSlashCommand(context.Background(), "/clear")
	if err != nil || quit {
		t.Fatalf("/clear failed: quit=%v err=%v", quit, err)
	}
	if r.sessionID != "sess_keep" || r.activeThreadID != "thr_keep" {
		t.Fatalf("/clear unexpectedly altered session/thread: %q / %q", r.sessionID, r.activeThreadID)
	}

	// 2. /freefall & /ff alias work locally without mutating Brain state or adding model tools
	out.Reset()
	if _, err := r.HandleSlashCommand(context.Background(), "/ff mode dry-run"); err != nil {
		t.Fatalf("/ff mode dry-run: %v", err)
	}
	if !strings.Contains(out.String(), "dry-run") {
		t.Fatalf("expected dry-run confirmation, got %q", out.String())
	}

	out.Reset()
	if _, err := r.HandleSlashCommand(context.Background(), "/freefall stop"); err != nil {
		t.Fatalf("/freefall stop: %v", err)
	}
	if !strings.Contains(out.String(), "emergency stop") {
		t.Fatalf("expected stop confirmation, got %q", out.String())
	}
	if _, err := r.HandleSlashCommand(context.Background(), "/freefall run open mail"); err == nil {
		t.Fatalf("expected /freefall run to fail while halted")
	}

	// 3. Hands commands (/diff, /worktree, /undo) route through Brain -> Hands (never raw local exec)
	for _, handsCmd := range []string{"/diff", "/worktree", "/undo", "/tasks"} {
		out.Reset()
		if _, err := r.HandleSlashCommand(context.Background(), handsCmd); err != nil {
			t.Fatalf("%s failed: %v", handsCmd, err)
		}
		if !strings.Contains(out.String(), "BRAIN -> HANDS") {
			t.Errorf("%s did not route via BRAIN -> HANDS: %q", handsCmd, out.String())
		}
	}

	// 4. /q alias exits cleanly, /? prints help
	out.Reset()
	if quit, err := r.HandleSlashCommand(context.Background(), "/?"); err != nil || quit {
		t.Fatalf("/? failed: quit=%v err=%v", quit, err)
	}
	if !strings.Contains(out.String(), "/freefall") {
		t.Fatalf("expected /freefall in /? help output")
	}
	if quit, err := r.HandleSlashCommand(context.Background(), "/q"); err != nil || !quit {
		t.Fatalf("expected /q to quit cleanly, got quit=%v err=%v", quit, err)
	}
}

func TestAlignedDoctorAggregatesHarnessAndBrain(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	var out bytes.Buffer
	r := NewREPL(REPLOptions{
		Config:           Config{RuntimeURL: srv.URL},
		Out:              &out,
		SessionID:        "sess_1",
		ThreadID:         "thr_1",
		LocalWorkspaceID: "ws_1",
		DisablePlane1:    true,
	})
	if _, err := r.HandleSlashCommand(context.Background(), "/doctor"); err != nil {
		t.Fatalf("/doctor failed: %v", err)
	}
	got := out.String()
	for _, must := range []string{"HTTP 200", "Freefall", "zero LLM API keys"} {
		if !strings.Contains(got, must) {
			t.Errorf("expected %q in /doctor output, got:\n%s", must, got)
		}
	}
}
