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
	"testing"
)

func TestLyonCommandVersionAndSkillInstallAndDaemonStatus(t *testing.T) {
	// 1. Verify `lyonbruv version` prints `lyonbruv <Version>`
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{"version"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.HasPrefix(out.String(), "lyonbruv "+Version) {
		t.Fatalf("expected lyonbruv %s, got code=%d out=%q err=%q", Version, code, out.String(), errOut.String())
	}

	// 2. Verify `lyonbruv daemon status` with isolated LYONBRUV_DAEMON_DIR / LYON_DAEMON_DIR reports stopped cleanly
	tmpDir := t.TempDir()
	t.Setenv("LYONBRUV_DAEMON_DIR", "")
	t.Setenv("LYON_DAEMON_DIR", tmpDir)

	var gotSkillBody map[string]any
	var gotBindPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/skills":
			_ = json.NewDecoder(r.Body).Decode(&gotSkillBody)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"skill_id": "sk_test_1",
				"slug":     "audit-skill",
				"revision": 1,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"bots": []map[string]any{
					{"bot_id": "bot_sec_1", "slug": "security", "thread_id": "th_sec"},
				},
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/bots/"):
			gotBindPath = r.URL.Path
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": "PINNED_ALWAYS"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{"--runtime-url", srv.URL, "--api-key", "k", "daemon", "status"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "stopped") {
		t.Fatalf("daemon status failed: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}

	// 3. Verify `lyon skill install <SKILL.md> --bot @security --pinned`
	skillMD := filepath.Join(tmpDir, "SKILL.md")
	if err := os.WriteFile(skillMD, []byte("---\nname: Audit Skill\ndescription: Security audit rules\n---\n# Rules\nAlways verify CVE.\n"), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), []string{
		"--runtime-url", srv.URL, "--api-key", "k",
		"skill", "install", skillMD, "--bot", "@security", "--pinned",
	}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "sk_test_1") {
		t.Fatalf("skill install failed: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
	if gotSkillBody["name"] != "Audit Skill" || gotBindPath != "/v1/bots/bot_sec_1/skills/sk_test_1" {
		t.Fatalf("unexpected skill install requests: body=%+v bindPath=%q", gotSkillBody, gotBindPath)
	}
}
