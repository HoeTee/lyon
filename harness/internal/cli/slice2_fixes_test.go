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

	"github.com/king-ly01/lyon-harness/internal/ui"
)

func TestSlice2_DiscoverLocalSkillsAndFrontmatter(t *testing.T) {
	root := t.TempDir()
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1. .agents/skills with multiline folded description
	write(filepath.Join(root, ".agents", "skills", "proto-guard", "SKILL.md"), `---
name: proto-guard
description: >
  Enforce wire protocol
  and contract safety.
---
# Body here
`)
	// 2. .lyon/skills with duplicate slug (should lose to .agents/skills) + unique skill
	write(filepath.Join(root, ".lyon", "skills", "proto-guard", "SKILL.md"), `---
name: proto-guard
description: duplicate lower-priority copy
---
`)
	write(filepath.Join(root, ".lyon", "skills", "code-audit", "SKILL.md"), `---
name: "code-audit"
description: 'Audit Go services'
---
# Audit checklist
`)
	// 3. ~/.config/lyonbruv/skills without frontmatter (fallback to dir name)
	write(filepath.Join(fakeHome, ".config", "lyonbruv", "skills", "personal-helper", "SKILL.md"), "# Just markdown\nUse carefully.\n")

	skills := DiscoverLocalSkills(root)
	if len(skills) != 3 {
		t.Fatalf("expected 3 deduplicated local skills, got %d: %+v", len(skills), skills)
	}
	byName := map[string]LocalSkill{}
	for _, s := range skills {
		byName[s.Name] = s
	}
	if got := byName["proto-guard"]; got.SourceDir != ".agents/skills" || !strings.Contains(got.Description, "Enforce wire protocol and contract safety.") {
		t.Fatalf("unexpected proto-guard skill: %+v", got)
	}
	if got := byName["code-audit"]; got.SourceDir != ".lyon/skills" || got.Description != "Audit Go services" {
		t.Fatalf("unexpected code-audit skill: %+v", got)
	}
	if got := byName["personal-helper"]; got.SourceDir != "~/.config/lyonbruv/skills" || !strings.Contains(got.BodyMD, "# Just markdown") {
		t.Fatalf("unexpected personal-helper skill: %+v", got)
	}
}

func TestSlice2_SessionsPreviewCLIAndBackend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/sessions" {
			_, _ = w.Write([]byte(`{"sessions":[
				{"session_id":"s_01a2a0cc9999","status":"OPEN","created_at":"2026-12-22T09:30:00Z","preview":"帮我重构登录流程并补单测"},
				{"session_id":"s_01empty00000","status":"OPEN","created_at":"2026-12-21T08:00:00Z"}
			]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	var out bytes.Buffer
	cfg := Config{RuntimeURL: srv.URL, UserAPIKey: "tok"}
	client := NewClient(cfg)
	if err := cmdSessions(context.Background(), client, cfg, globalFlags{}, nil, &out); err != nil {
		t.Fatalf("cmdSessions: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "帮我重构登录流程并补单测") || !strings.Contains(got, "s_01a2a0cc9999") {
		t.Fatalf("expected preview snippet in `lyonbruv sessions` output, got:\n%s", got)
	}

	// Verify tuiBackend.ListSessions forwards Preview to tui.SessionItem
	term := ui.NewTestTerminal(strings.NewReader(""), &bytes.Buffer{}, 100, 24, false)
	b := newTUIBackend(REPLOptions{Client: client, Config: cfg, Term: term, DisablePlane1: true})
	items, err := b.ListSessions(context.Background())
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(items) != 2 || items[0].Preview != "帮我重构登录流程并补单测" || items[1].Preview != "" {
		t.Fatalf("unexpected SessionItems: %+v", items)
	}
}

func TestSlice2_SkillMCPAndReconcileWireContracts(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	localSkillPath := filepath.Join(root, ".agents", "skills", "local-lint", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(localSkillPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localSkillPath, []byte("---\nname: local-lint\ndescription: Run custom linter\n---\n# Lint\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var (
		mu              sync.Mutex
		createdSkills   []CreateSkillV2Req
		boundMode       string
		marketReqs      []MarketInstallReq
		deletedMCPID    string
		reconcileReq    UserReconcileStepReq
		reconcilePath   string
		genericResolved bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/skills":
			_, _ = w.Write([]byte(`{"skills":[{"skill_id":"sk_cloud_1","name":"shipwright","slug":"shipwright","description":"Workflow","bind_mode":"ATTACHED"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/skills":
			var req CreateSkillV2Req
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			createdSkills = append(createdSkills, req)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"skill_id":"sk_new_1","slug":"local-lint","revision":1}`))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/bots/bot_main/skills/sk_cloud_1":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			boundMode = body["mode"]
			mu.Unlock()
			_, _ = w.Write([]byte(`{"status":"OK"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/market/install":
			var req MarketInstallReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			marketReqs = append(marketReqs, req)
			mu.Unlock()
			if strings.Contains(req.SourceURL, "bad-url") || strings.Contains(req.MCPURL, "bad-mcp") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"UNSUPPORTED_SOURCE","message":"URL does not expose SKILL.md or Streamable HTTP MCP"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"package":{"package_id":"pkg_1","display_name":"Remote Pack","kind":"SKILL_PACK"},"skills_count":2}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/mcp/servers":
			_, _ = w.Write([]byte(`{"servers":[{"server_id":"mcp_1","name":"github","transport":"STREAMABLE_HTTP","effective_placement":"CLOUD_GATEWAY","endpoint_url":"https://mcp.github.test/mcp","enabled":true}]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/mcp/servers/mcp_1":
			mu.Lock()
			deletedMCPID = "mcp_1"
			mu.Unlock()
			_, _ = w.Write([]byte(`{"status":"DELETED"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/threads/th_main/steps/step_9/reconcile":
			var req UserReconcileStepReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			reconcilePath = r.URL.Path
			reconcileReq = req
			mu.Unlock()
			_, _ = w.Write([]byte(`{"thread_id":"th_main","step_id":"step_9","decision":"MARK_FAILED","status":"RECONCILED"}`))
		case strings.HasPrefix(r.URL.Path, "/v1/inbox/") && strings.HasSuffix(r.URL.Path, "/resolve"):
			mu.Lock()
			genericResolved = true
			mu.Unlock()
			w.WriteHeader(http.StatusConflict)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := Config{RuntimeURL: srv.URL, UserAPIKey: "tok", Lang: "en"}
	client := NewClient(cfg)
	term := ui.NewTestTerminal(strings.NewReader(""), &bytes.Buffer{}, 100, 24, false)
	b := newTUIBackend(REPLOptions{
		Client:        client,
		Config:        cfg,
		Term:          term,
		SessionID:     "s_1",
		ThreadID:      "th_main",
		BotID:         "bot_main",
		BotSlug:       "main",
		LocalRootDir:  root,
		DisablePlane1: true,
	})

	// 1. ListSkills merges cloud + local workspace SKILL.md
	skills, err := b.ListSkills(context.Background(), "bot_main")
	if err != nil {
		t.Fatalf("ListSkills: %v", err)
	}
	if len(skills) != 2 || skills[0].IsLocal || !skills[1].IsLocal || skills[1].Name != "local-lint" {
		t.Fatalf("expected 1 cloud + 1 local skill, got: %+v", skills)
	}

	// 2. BindBotSkill sends PUT /v1/bots/{bid}/skills/{sid}
	if err := b.BindBotSkill(context.Background(), "bot_main", "sk_cloud_1", "PINNED_ALWAYS"); err != nil {
		t.Fatalf("BindBotSkill: %v", err)
	}
	if boundMode != "PINNED_ALWAYS" {
		t.Fatalf("expected boundMode=PINNED_ALWAYS, got %q", boundMode)
	}

	// 3. SyncLocalSkills uploads discovered local skill via POST /v1/skills
	count, err := b.SyncLocalSkills(context.Background())
	if err != nil || count != 1 {
		t.Fatalf("SyncLocalSkills: count=%d err=%v", count, err)
	}
	if len(createdSkills) != 1 || createdSkills[0].Name != "local-lint" {
		t.Fatalf("unexpected createdSkills: %+v", createdSkills)
	}

	// 4. InstallSkillURL sends source_url & surfaces backend error verbatim
	if _, err := b.InstallSkillURL(context.Background(), "https://example.com/bad-url"); err == nil || !strings.Contains(err.Error(), "URL does not expose SKILL.md or Streamable HTTP MCP") {
		t.Fatalf("expected verbatim backend error, got: %v", err)
	}
	if summary, err := b.InstallSkillURL(context.Background(), "https://github.com/org/skills"); err != nil || !strings.Contains(summary, "Remote Pack") {
		t.Fatalf("InstallSkillURL success case failed: summary=%q err=%v", summary, err)
	}

	// 5. MCP list, add (mcp_url), install (source_url), delete, and verbatim error
	srvs, err := b.ListMCPServers(context.Background())
	if err != nil || len(srvs) != 1 || srvs[0].Name != "github" {
		t.Fatalf("ListMCPServers: %+v err=%v", srvs, err)
	}
	if _, err := b.InstallMCPURL(context.Background(), "https://bad-mcp.test/mcp", "bad", false); err == nil || !strings.Contains(err.Error(), "UNSUPPORTED_SOURCE") {
		t.Fatalf("expected verbatim MCP probe error, got: %v", err)
	}
	if _, err := b.InstallMCPURL(context.Background(), "https://mcp.good.test/mcp", "good", false); err != nil {
		t.Fatalf("InstallMCPURL mcp_url failed: %v", err)
	}
	if _, err := b.InstallMCPURL(context.Background(), "https://github.com/org/mcp-pack", "", true); err != nil {
		t.Fatalf("InstallMCPURL source_url failed: %v", err)
	}
	if err := b.DeleteMCPServer(context.Background(), "mcp_1"); err != nil || deletedMCPID != "mcp_1" {
		t.Fatalf("DeleteMCPServer: err=%v deleted=%q", err, deletedMCPID)
	}

	// Verify wire fields sent to /v1/market/install
	mu.Lock()
	if len(marketReqs) < 5 || marketReqs[1].SourceURL != "https://github.com/org/skills" || marketReqs[3].MCPURL != "https://mcp.good.test/mcp" || marketReqs[4].SourceURL != "https://github.com/org/mcp-pack" {
		t.Fatalf("unexpected /v1/market/install wire payloads: %+v", marketReqs)
	}
	mu.Unlock()

	// 6. ReconcileStep calls POST /v1/threads/{tid}/steps/{step_id}/reconcile with request_id + decision + reason
	if err := b.ReconcileStep(context.Background(), "th_main", "step_9", "MARK_FAILED", "user self-rescue"); err != nil {
		t.Fatalf("ReconcileStep: %v", err)
	}
	if reconcilePath != "/v1/threads/th_main/steps/step_9/reconcile" || reconcileReq.Decision != "MARK_FAILED" || reconcileReq.RequestID == "" || reconcileReq.Reason != "user self-rescue" || genericResolved {
		t.Fatalf("unexpected reconcile wire request: path=%q req=%+v genericResolved=%v", reconcilePath, reconcileReq, genericResolved)
	}
}
