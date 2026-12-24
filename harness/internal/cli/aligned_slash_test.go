package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/king-ly01/lyon-harness/internal/ui"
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

func TestAlignedSlashParity_LyonBusinessAndFreefall(t *testing.T) {
	// Complete parity matrix from king-ly01/lyon-business@53ce674 (internal/cli/commands.go lines 67-128)
	// plus /freefall (/ff), mapped to ADR-0002 Brain/Hands/Harness route planes.
	paritySpecs := []struct {
		token string
		plane SlashRoutePlane
	}{
		// LOCAL_UI
		{"/help", SlashRouteLocalUI},
		{"/?", SlashRouteLocalUI},
		{"/exit", SlashRouteLocalUI},
		{"/quit", SlashRouteLocalUI},
		{"/q", SlashRouteLocalUI},
		{"/clear", SlashRouteLocalUI},
		{"/verbose", SlashRouteLocalUI},
		{"/language", SlashRouteLocalUI},
		{"/lang", SlashRouteLocalUI},
		{"/theme", SlashRouteLocalUI},
		{"/copy", SlashRouteLocalUI},
		{"/copy-mode", SlashRouteLocalUI},
		{"/density", SlashRouteLocalUI},
		{"/export", SlashRouteLocalUI},
		{"/update", SlashRouteLocalUI},

		// LOCAL_BRIDGE
		{"/freefall", SlashRouteLocalBridge},
		{"/ff", SlashRouteLocalBridge},
		{"/voice", SlashRouteLocalBridge},
		{"/desktop", SlashRouteLocalBridge},

		// BRAIN
		{"/connect", SlashRouteBrain},
		{"/list", SlashRouteBrain},
		{"/new", SlashRouteBrain},
		{"/models", SlashRouteBrain},
		{"/model", SlashRouteBrain},
		{"/effort", SlashRouteBrain},
		{"/thinking", SlashRouteBrain},
		{"/think", SlashRouteBrain},
		{"/permissions", SlashRouteBrain},
		{"/perm", SlashRouteBrain},
		{"/trust", SlashRouteBrain},
		{"/mode", SlashRouteBrain},
		{"/sessions", SlashRouteBrain},
		{"/resume", SlashRouteBrain},
		{"/compact", SlashRouteBrain},
		{"/skills", SlashRouteBrain},
		{"/hooks", SlashRouteBrain},
		{"/agents", SlashRouteBrain},
		{"/mcps", SlashRouteBrain},
		{"/mcp", SlashRouteBrain},
		{"/swarm", SlashRouteBrain},
		{"/plugins", SlashRouteBrain},
		{"/workflow", SlashRouteBrain},
		{"/memory", SlashRouteBrain},
		{"/remember", SlashRouteBrain},
		{"/forget", SlashRouteBrain},
		{"/fork", SlashRouteBrain},
		{"/pin", SlashRouteBrain},
		{"/unpin", SlashRouteBrain},
		{"/btw", SlashRouteBrain},
		{"/rename", SlashRouteBrain},
		{"/handoff", SlashRouteBrain},
		{"/timeline", SlashRouteBrain},
		{"/context", SlashRouteBrain},
		{"/usage", SlashRouteBrain},
		{"/boost", SlashRouteBrain},
		{"/review", SlashRouteBrain},
		{"/status", SlashRouteBrain},

		// HANDS
		{"/diff", SlashRouteHands},
		{"/cd", SlashRouteHands},
		{"/tasks", SlashRouteHands},
		{"/undo", SlashRouteHands},
		{"/redo", SlashRouteHands},
		{"/worktrees", SlashRouteHands},
		{"/worktree", SlashRouteHands},
		{"/add-dir", SlashRouteHands},
		{"/add_dir", SlashRouteHands},
		{"/sandbox", SlashRouteHands},

		// AGGREGATE
		{"/doctor", SlashRouteAggregate},
	}

	catalog := AlignedSlashCatalog()

	// 1. Catalog has zero duplicate command/alias tokens and every entry has a valid route plane.
	seen := make(map[string]string, len(catalog)*2)
	for _, sc := range catalog {
		if sc.Name == "" || !strings.HasPrefix(sc.Name, "/") {
			t.Fatalf("invalid catalog command name: %q", sc.Name)
		}
		if _, ok := AlignedSlashRoutePlane(sc.Name); !ok {
			t.Errorf("catalog entry %q missing route plane tag in description %q", sc.Name, sc.Description)
		}
		tokens := append([]string{sc.Name}, sc.Aliases...)
		for _, tok := range tokens {
			norm := strings.ToLower(strings.TrimSpace(tok))
			if prev, dup := seen[norm]; dup {
				t.Errorf("duplicate slash token %q in %q and %q", norm, prev, sc.Name)
			}
			seen[norm] = sc.Name
		}
	}

	// 2. Every lyon-business canonical command & alias + /freefall (/ff) exists in catalog,
	//    matches fuzzy search, and maps to its ADR-0002 Brain/Hands/Harness plane.
	for _, spec := range paritySpecs {
		canon, ok := seen[spec.token]
		if !ok {
			t.Errorf("missing required parity command/alias %q in AlignedSlashCatalog()", spec.token)
			continue
		}
		plane, ok := AlignedSlashRoutePlane(spec.token)
		if !ok || plane != spec.plane {
			t.Errorf("command %q (canonical %q) route plane = (%q, %v), want %q", spec.token, canon, plane, ok, spec.plane)
		}
		matches := ui.FuzzyMatchCommands(spec.token, catalog)
		found := false
		for _, m := range matches {
			if m.Name == canon {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("ui.FuzzyMatchCommands(%q) did not return canonical %q", spec.token, canon)
		}
	}

	// 3. Every parity token is recognized by REPL.HandleSlashCommand (never falls through to "unknown command").
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	cfg := Config{RuntimeURL: srv.URL, UserAPIKey: "tok_test", Lang: "en"}
	var out bytes.Buffer
	r := NewREPL(REPLOptions{
		Client:           NewClient(cfg),
		Config:           cfg,
		ConfigPath:       filepath.Join(t.TempDir(), "config.json"),
		Out:              &out,
		SessionID:        "sess_parity",
		ThreadID:         "thr_parity",
		BotID:            "bot_parity",
		LocalWorkspaceID: "ws_parity",
		ExecutionMode:    "AUTO",
		DisablePlane1:    true,
	})
	for _, spec := range paritySpecs {
		// /review triggers RunTurn which streams SSE; verify /review routing separately without hanging SSE.
		if spec.token == "/review" {
			continue
		}
		out.Reset()
		_, err := r.HandleSlashCommand(context.Background(), spec.token)
		if err != nil && strings.Contains(err.Error(), "unknown command") {
			t.Errorf("REPL.HandleSlashCommand(%q) returned unknown command: %v", spec.token, err)
		}
	}
}
