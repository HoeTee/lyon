package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPairAndStartLocalDaemon(t *testing.T) {
	var gotReq PairLocalReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/workspaces/local/pair" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(PairLocalResp{
			WorkspaceID:      "ws_loc_99",
			TunnelEndpoint:   "grpcs://tunnel.lyon.internal:9090",
			PairToken:        "pt_secret_123",
			ExpiresInSeconds: 120,
		})
	}))
	defer srv.Close()

	c := NewClient(Config{RuntimeURL: srv.URL, UserAPIKey: "tok_user"})
	workDir := t.TempDir()

	t.Run("NoDaemon mode pairs without spawning", func(t *testing.T) {
		d, pairResp, err := PairAndStartLocalDaemon(context.Background(), c, LocalDaemonOptions{
			SessionID: "s_local_1",
			RootDir:   workDir,
			NoDaemon:  true,
		})
		if err != nil {
			t.Fatalf("PairAndStartLocalDaemon: %v", err)
		}
		if d != nil {
			t.Fatalf("expected nil daemon when NoDaemon=true")
		}
		if pairResp.WorkspaceID != "ws_loc_99" || pairResp.PairToken != "pt_secret_123" {
			t.Fatalf("unexpected pairResp: %+v", pairResp)
		}
		if gotReq.SessionID != "s_local_1" || gotReq.RootHint != workDir {
			t.Fatalf("unexpected pair request: %+v", gotReq)
		}
	})

	t.Run("spawns fake ws-daemon with exact flags and terminates cleanly on Stop", func(t *testing.T) {
		argsFile := filepath.Join(t.TempDir(), "args.txt")
		fakeBin := filepath.Join(t.TempDir(), "ws-daemon")
		script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\ntrap 'exit 0' TERM INT\nsleep 30 &\nwait $!\n"
		if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
			t.Fatalf("write fake ws-daemon: %v", err)
		}

		d, pairResp, err := PairAndStartLocalDaemon(context.Background(), c, LocalDaemonOptions{
			SessionID:   "s_local_2",
			RootDir:     workDir,
			FlagBinPath: fakeBin,
		})
		if err != nil {
			t.Fatalf("PairAndStartLocalDaemon: %v", err)
		}
		if d == nil || pairResp.WorkspaceID != "ws_loc_99" {
			t.Fatalf("expected running daemon, got d=%v pair=%+v", d, pairResp)
		}

		// Wait briefly for fake script to flush args file.
		deadline := time.Now().Add(2 * time.Second)
		var argsRaw []byte
		for time.Now().Before(deadline) {
			if b, rerr := os.ReadFile(argsFile); rerr == nil && len(b) > 0 {
				argsRaw = b
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		lines := strings.Split(strings.TrimSpace(string(argsRaw)), "\n")
		want := []string{
			"--mode=local",
			"--root", workDir,
			"--tunnel", "grpcs://tunnel.lyon.internal:9090",
			"--workspace-id", "ws_loc_99",
			"--pair-token", "pt_secret_123",
		}
		if strings.Join(lines, "|") != strings.Join(want, "|") {
			d.Stop()
			t.Fatalf("ws-daemon args = %v, want %v", lines, want)
		}

		d.Stop()
		select {
		case <-d.Done():
		case <-time.After(3 * time.Second):
			t.Fatalf("daemon did not exit after Stop")
		}
	})
}
