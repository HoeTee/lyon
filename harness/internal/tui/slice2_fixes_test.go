package tui

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type slice2SkillMCPBackend struct {
	*pr2FullBackend

	skills      []SkillItem
	boundCalls  []string
	created     []string
	installed   []string
	addedPaths  []string
	syncCount   int
	skillErr    error
	mcpServers  []MCPServerItem
	mcpInstalled []string
	mcpDeleted  []string
	mcpErr      error
}

func newSlice2App(t *testing.T) (*AppModel, *slice2SkillMCPBackend) {
	t.Helper()
	base := newPR2Backend()
	base.base.history = map[string][]HistoryEntry{
		"th_sec": {{Seq: 1, Role: "assistant", Text: "Peer security audit complete: zero criticals"}},
	}
	base.sessions = []SessionItem{
		{SessionID: "s_01a2a0cc9999", Status: "OPEN", CreatedAt: "2026-12-22 14:30", Preview: "帮我重构登录流程"},
		{SessionID: "s_01empty00000", Status: "OPEN", CreatedAt: "2026-12-21 10:00", Preview: ""},
	}
	sb := &slice2SkillMCPBackend{
		pr2FullBackend: base,
		skills: []SkillItem{
			{SkillID: "sk_1", Name: "shipwright", Slug: "shipwright", Description: "Delivery workflow", BindMode: "ATTACHED"},
			{Name: "local-audit", Slug: "local-audit", Description: "Local workspace audit", IsLocal: true, LocalSource: ".agents/skills", BodyMD: "# Local Audit"},
		},
		syncCount: 2,
		mcpServers: []MCPServerItem{
			{ServerID: "mcp_gh", Name: "github-mcp", Transport: "STREAMABLE_HTTP", EndpointURL: "https://mcp.github.test/mcp", Enabled: true, Status: "enabled"},
		},
	}
	m := NewAppModel(context.Background(), sb, InitSnapshot{
		Session: Session{
			BotID:     "bot_main",
			Slug:      "main",
			ThreadID:  "th_main",
			Model:     "gpt-5.2",
			Theme:     ThemeEdge,
			Density:   "rich",
			Lang:      "zh-CN",
			Effort:    "none",
			UserRole:  "admin",
			Workspace: WorkspaceSummary{Mode: "AUTO", ThreadID: "th_main"},
		},
		Bots: []BotItem{
			{ID: "bot_main", Slug: "main", ThreadID: "th_main", IsPrimary: true, Status: "IDLE", Model: "gpt-5.2", ProgressSummary: "主控就绪"},
			{ID: "bot_sec", Slug: "security", ThreadID: "th_sec", IsPrimary: false, Status: "IDLE", Model: "claude-sonnet", ProgressSummary: "安全扫描完成"},
		},
		Commands: canonical16Commands(),
	})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	return m, sb
}

func (s *slice2SkillMCPBackend) ListSkills(_ context.Context, _ string) ([]SkillItem, error) {
	return append([]SkillItem(nil), s.skills...), nil
}
func (s *slice2SkillMCPBackend) CreateSkill(_ context.Context, name, desc, body string) (SkillItem, error) {
	if s.skillErr != nil {
		return SkillItem{}, s.skillErr
	}
	s.created = append(s.created, name)
	item := SkillItem{SkillID: "sk_imp_" + name, Name: name, Slug: name, Description: desc, BindMode: "ATTACHED"}
	s.skills = []SkillItem{s.skills[0], item}
	return item, nil
}
func (s *slice2SkillMCPBackend) BindBotSkill(_ context.Context, botID, skillID, mode string) error {
	s.boundCalls = append(s.boundCalls, botID+":"+skillID+":"+mode)
	return nil
}
func (s *slice2SkillMCPBackend) InstallSkillURL(_ context.Context, rawURL string) (string, error) {
	if s.skillErr != nil {
		return "", s.skillErr
	}
	s.installed = append(s.installed, rawURL)
	return "Installed " + rawURL, nil
}
func (s *slice2SkillMCPBackend) AddLocalSkillFile(_ context.Context, path string) (SkillItem, error) {
	if s.skillErr != nil {
		return SkillItem{}, s.skillErr
	}
	s.addedPaths = append(s.addedPaths, path)
	return SkillItem{SkillID: "sk_add", Name: "custom-skill"}, nil
}
func (s *slice2SkillMCPBackend) SyncLocalSkills(_ context.Context) (int, error) {
	if s.skillErr != nil {
		return 0, s.skillErr
	}
	return s.syncCount, nil
}
func (s *slice2SkillMCPBackend) ListMCPServers(_ context.Context) ([]MCPServerItem, error) {
	return append([]MCPServerItem(nil), s.mcpServers...), nil
}
func (s *slice2SkillMCPBackend) InstallMCPURL(_ context.Context, rawURL, name string, useSourceURL bool) (string, error) {
	if s.mcpErr != nil {
		return "", s.mcpErr
	}
	tag := "mcp_url"
	if useSourceURL {
		tag = "source_url"
	}
	s.mcpInstalled = append(s.mcpInstalled, tag+":"+rawURL+":"+name)
	return rawURL, nil
}
func (s *slice2SkillMCPBackend) DeleteMCPServer(_ context.Context, serverID string) error {
	s.mcpDeleted = append(s.mcpDeleted, serverID)
	s.mcpServers = nil
	return nil
}

func TestSlice2_SidebarDeleteConfirmAndPeekAndSwitchHistory(t *testing.T) {
	m, sb := newSlice2App(t)

	// Open wide sidebar (Ctrl+B focuses sidebar on bot_main at index 0)
	press(m, tea.KeyCtrlB)
	v := m.View()
	if !strings.Contains(v, "Enter 切 · v 详情 · d 删 · n 新建") || !strings.Contains(v, "th_sec") {
		t.Fatalf("sidebar missing enriched footer hint or thread ID:\n%s", v)
	}

	// 1. Pressing 'd' on primary Bot is rejected with clear notice
	press(m, tea.KeyRunes, 'd')
	if m.confirmDeleteBotID != "" || !strings.Contains(m.notice, "不能删除") {
		t.Fatalf("expected primary bot deletion blocked, confirm=%q notice=%q", m.confirmDeleteBotID, m.notice)
	}

	// 2. Move down to @security -> 'd' sets 2-step confirmation; Esc cancels cleanly
	press(m, tea.KeyDown)
	press(m, tea.KeyRunes, 'd')
	if m.confirmDeleteBotID != "bot_sec" || !strings.Contains(m.notice, "再次按 d / Enter") {
		t.Fatalf("expected 2-step delete confirmation for bot_sec, confirm=%q notice=%q", m.confirmDeleteBotID, m.notice)
	}
	press(m, tea.KeyEsc)
	if m.confirmDeleteBotID != "" || m.focus != FocusSidebar {
		t.Fatalf("expected Esc to cancel delete confirmation while staying in sidebar, confirm=%q focus=%v", m.confirmDeleteBotID, m.focus)
	}

	// 3. 'd' then moving cursor cancels confirmation
	press(m, tea.KeyRunes, 'd')
	if m.confirmDeleteBotID != "bot_sec" {
		t.Fatal("expected confirmDeleteBotID=bot_sec")
	}
	press(m, tea.KeyUp)
	if m.confirmDeleteBotID != "" {
		t.Fatalf("moving cursor did not cancel confirmDeleteBotID: %q", m.confirmDeleteBotID)
	}

	// 4. Move back to @security -> 'v' opens read-only peek with full thread history, Esc exits
	press(m, tea.KeyDown)
	run(m, press(m, tea.KeyRunes, 'v'))
	if m.peek == nil || !m.peekIsBot || m.peek.id != "th_sec" {
		t.Fatalf("expected bot peek on th_sec, peek=%+v peekIsBot=%v", m.peek, m.peekIsBot)
	}
	if pv := m.View(); !strings.Contains(pv, "Peer security audit complete: zero criticals") {
		t.Fatalf("bot peek did not render peer thread history:\n%s", pv)
	}
	press(m, tea.KeyEsc)
	if m.peek != nil || m.peekIsBot {
		t.Fatal("Esc did not exit bot peek")
	}

	// 5. Focus remains on sidebar after exiting peek -> 'd' then 'd' immediately confirms deletion via /bot rm bot_sec
	if m.focus != FocusSidebar {
		t.Fatalf("expected focus to stay on FocusSidebar after exiting peek, got %v", m.focus)
	}
	press(m, tea.KeyRunes, 'd')
	run(m, press(m, tea.KeyRunes, 'd'))
	if len(sb.base.slashLines) == 0 || sb.base.slashLines[len(sb.base.slashLines)-1] != "/bot rm bot_sec" {
		t.Fatalf("expected /bot rm bot_sec after 2nd 'd', got %v", sb.base.slashLines)
	}

	// 6. Narrow-screen Ctrl+B panel also supports 'd' 2-step confirm + Enter confirmation
	m.Update(tea.WindowSizeMsg{Width: 72, Height: 24})
	press(m, tea.KeyCtrlB)
	press(m, tea.KeyDown) // bot_sec
	press(m, tea.KeyRunes, 'd')
	if m.confirmDeleteBotID != "bot_sec" {
		t.Fatalf("narrow panel 'd' did not arm confirmation")
	}
	run(m, press(m, tea.KeyEnter))
	if len(sb.base.slashLines) < 2 || sb.base.slashLines[len(sb.base.slashLines)-1] != "/bot rm bot_sec" {
		t.Fatalf("narrow panel Enter confirmation did not dispatch /bot rm bot_sec: %v", sb.base.slashLines)
	}

	// 7. Enter on peer bot switches to it AND reliably loads & renders its thread history!
	sb.sessionVal = &Session{BotID: "bot_sec", Slug: "security", ThreadID: "th_sec", Model: "claude-sonnet", Theme: ThemeEdge, Density: "rich"}
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	if m.sidebarCollapsed {
		press(m, tea.KeyCtrlB)
	} else {
		m.setFocus(FocusSidebar)
	}
	m.sideIndex = 1 // bot_sec
	var drain func(tea.Cmd, int)
	drain = func(c tea.Cmd, depth int) {
		if c == nil || depth > 4 {
			return
		}
		msg := c()
		if msg == nil {
			return
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, bc := range batch {
				drain(bc, depth+1)
			}
			return
		}
		_, next := m.Update(msg)
		drain(next, depth+1)
	}
	drain(press(m, tea.KeyEnter), 0)
	if m.main.id != "th_sec" {
		t.Fatalf("expected main thread switched to th_sec, got %q", m.main.id)
	}
	if !strings.Contains(m.View(), "Peer security audit complete: zero criticals") {
		t.Fatalf("switching to peer bot did not load & render its history:\n%s", m.View())
	}
}

func TestSlice2_ResumeModalShowsPreviewSnippet(t *testing.T) {
	m, _ := newSlice2App(t)
	run(m, m.slash("/resume"))
	if m.modal != "/resume" || len(m.options) != 2 {
		t.Fatalf("expected /resume modal with 2 options, got modal=%q opts=%+v", m.modal, m.options)
	}
	if !strings.HasPrefix(m.options[0].Label, "帮我重构登录流程") || !strings.Contains(m.options[0].Label, "12-22 14:30") || !strings.Contains(m.options[0].Label, "(s_01a2a0cc") {
		t.Fatalf("unexpected formatted session label with preview: %q", m.options[0].Label)
	}
	if !strings.HasPrefix(m.options[1].Label, "(空会话)") {
		t.Fatalf("expected (空会话) fallback for empty preview in zh, got: %q", m.options[1].Label)
	}

	// Switch to English -> empty preview label becomes (empty session)
	m.Lang = "en"
	run(m, m.slash("/resume"))
	if !strings.HasPrefix(m.options[1].Label, "(empty session)") {
		t.Fatalf("expected (empty session) fallback in en, got: %q", m.options[1].Label)
	}
}

func TestSlice2_SkillAndMCPModalsAndSubcommands(t *testing.T) {
	m, sb := newSlice2App(t)

	// 1. /skill modal lists cloud + local skills, cycles bind mode, imports local skill
	run(m, m.slash("/skill"))
	if m.modal != "skill" || len(m.skillModal.items) != 2 {
		t.Fatalf("expected /skill modal with 2 items, got modal=%q items=%+v", m.modal, m.skillModal.items)
	}
	sv := m.View()
	for _, want := range []string{"shipwright", "local-audit", "/skill install <url>", "/skill add <path>", "/skill sync"} {
		if !strings.Contains(sv, want) {
			t.Fatalf("/skill modal missing %q:\n%s", want, sv)
		}
	}
	// Enter on cloud skill cycles ATTACHED -> PINNED_ALWAYS -> DISABLED
	run(m, press(m, tea.KeyEnter))
	run(m, press(m, tea.KeyRunes, ' '))
	if len(sb.boundCalls) != 2 || sb.boundCalls[0] != "bot_main:sk_1:PINNED_ALWAYS" || sb.boundCalls[1] != "bot_main:sk_1:DISABLED" {
		t.Fatalf("unexpected bind cycle calls: %v", sb.boundCalls)
	}
	// Down to local skill + Enter imports it via POST /v1/skills
	press(m, tea.KeyDown)
	runMarketCmd(m, press(m, tea.KeyEnter))
	if len(sb.created) != 1 || sb.created[0] != "local-audit" || !strings.Contains(m.notice, "已导入本地技能") {
		t.Fatalf("local skill import failed: created=%v notice=%q", sb.created, m.notice)
	}
	press(m, tea.KeyEsc)

	// 2. /skill install <url> surfaces verbatim backend error
	sb.skillErr = errors.New("UNSUPPORTED_URL: missing SKILL.md frontmatter")
	run(m, m.slash("/skill install https://example.com/nope"))
	if !strings.Contains(m.notice, "UNSUPPORTED_URL: missing SKILL.md frontmatter") {
		t.Fatalf("expected verbatim error surfaced in notice, got: %q", m.notice)
	}
	sb.skillErr = nil
	run(m, m.slash("/skill install https://github.com/org/skills"))
	run(m, m.slash("/skill add ./my/SKILL.md"))
	run(m, m.slash("/skill sync"))
	if len(sb.installed) != 1 || len(sb.addedPaths) != 1 || !strings.Contains(m.notice, "2") {
		t.Fatalf("skill subcommands failed: installed=%v added=%v notice=%q", sb.installed, sb.addedPaths, m.notice)
	}

	// 3. /mcp modal lists servers, 'd' removes, /mcp add & /mcp install surface verbatim errors
	run(m, m.slash("/mcp"))
	if m.modal != "mcp" || len(m.mcpModal.items) != 1 {
		t.Fatalf("expected /mcp modal with 1 server, got modal=%q items=%+v", m.modal, m.mcpModal.items)
	}
	mv := m.View()
	for _, want := range []string{"github-mcp", "STREAMABLE_HTTP", "/mcp add <url> [name]", "/mcp install <url>"} {
		if !strings.Contains(mv, want) {
			t.Fatalf("/mcp modal missing %q:\n%s", want, mv)
		}
	}
	runMarketCmd(m, press(m, tea.KeyRunes, 'd'))
	if len(sb.mcpDeleted) != 1 || sb.mcpDeleted[0] != "mcp_gh" {
		t.Fatalf("expected DeleteMCPServer(mcp_gh), got %v", sb.mcpDeleted)
	}
	press(m, tea.KeyEsc)

	sb.mcpErr = errors.New("MCP_PROBE_FAILED: HTTP 401 unauthorized")
	run(m, m.slash("/mcp add https://mcp.bad.test/mcp bad"))
	if !strings.Contains(m.notice, "MCP_PROBE_FAILED: HTTP 401 unauthorized") {
		t.Fatalf("expected verbatim MCP error, got %q", m.notice)
	}
	sb.mcpErr = nil
	run(m, m.slash("/mcp add https://mcp.good.test/mcp good"))
	run(m, m.slash("/mcp install https://github.com/org/mcp-config"))
	if len(sb.mcpInstalled) != 2 || sb.mcpInstalled[0] != "mcp_url:https://mcp.good.test/mcp:good" || sb.mcpInstalled[1] != "source_url:https://github.com/org/mcp-config:" {
		t.Fatalf("unexpected MCP installs: %v", sb.mcpInstalled)
	}
}

func TestSlice2_SettingsLiveLanguageSwitchAndAutoSaveFeedback(t *testing.T) {
	m, sb := newSlice2App(t)

	// Open /settings (starts in zh-CN)
	run(m, m.slash("/settings"))
	if !strings.Contains(m.View(), "设置 (/settings)") {
		t.Fatalf("expected Chinese /settings title initially")
	}

	// Move down to row 2 (lang): zh-CN -> zh-TW -> en
	press(m, tea.KeyDown) // density
	press(m, tea.KeyDown) // lang
	run(m, press(m, tea.KeyRight)) // zh-TW
	run(m, press(m, tea.KeyRight)) // en
	if m.Lang != "en" {
		t.Fatalf("expected Lang=en, got %q", m.Lang)
	}
	// Modal immediately re-renders in English AND shows auto-save feedback banner!
	vEn := m.View()
	for _, want := range []string{"Settings (/settings)", "Theme (theme)", "Language (lang)", "Auto-saved to ~/.config/lyonbruv/config.json"} {
		if !strings.Contains(vEn, want) {
			t.Fatalf("settings modal did not immediately switch to English (missing %q):\n%s", want, vEn)
		}
	}
	if len(sb.savedSettings) == 0 || sb.savedSettings[len(sb.savedSettings)-1].Lang != "en" {
		t.Fatalf("expected Lang=en persisted via SaveSettings, got %+v", sb.savedSettings)
	}

	// Close settings -> main TUI chrome (placeholder, sidebar footer, status bar) is now in English!
	press(m, tea.KeyEsc)
	press(m, tea.KeyCtrlB) // open sidebar
	mainView := m.View()
	for _, want := range []string{"Shift+Enter newline", "Enter use · v view · d del · n new", "Ctrl+O details:off", "Ctrl+N new bot"} {
		if !strings.Contains(mainView, want) {
			t.Fatalf("main TUI chrome did not update to English (missing %q):\n%s", want, mainView)
		}
	}
}

func TestSlice2_TurnWaitingFreezesToolTimerAndUnknownReconcileSelfRescue(t *testing.T) {
	m, sb := newSlice2App(t)

	// 1. Tool starts, then turn.waiting with BLOCKED_UNKNOWN arrives -> liveTool freezes & shows ⚠ blocked!
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_1", Seq: 1, Kind: "tool.started", StepID: "step_42", Payload: json.RawMessage(`{"name":"exec","arguments":{"command":"deploy.sh"}}`)})
	time.Sleep(15 * time.Millisecond)
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_1", Seq: 2, Kind: "turn.waiting", Payload: json.RawMessage(`{"reason":"BLOCKED_UNKNOWN"}`)})

	if len(m.main.liveTools) != 1 || !m.main.liveTools[0].Waiting {
		t.Fatalf("expected liveTool frozen in Waiting state, got %+v", m.main.liveTools)
	}
	frozenElapsed := m.main.liveTools[0].Elapsed
	if frozenElapsed <= 0 {
		t.Fatalf("expected positive frozen elapsed duration, got %v", frozenElapsed)
	}
	if !strings.Contains(m.notice, "BLOCKED_UNKNOWN") || !strings.Contains(m.notice, "Ctrl+Y") {
		t.Fatalf("expected clear BLOCKED_UNKNOWN notice, got %q", m.notice)
	}

	// Render immediately and again after 30ms -> duration MUST remain identical (frozen, not ticking forever!)
	row1 := m.renderToolLine(*m.main.liveTools[0])
	time.Sleep(30 * time.Millisecond)
	row2 := m.renderToolLine(*m.main.liveTools[0])
	if row1 != row2 {
		t.Fatalf("liveTool timer kept ticking while waiting!\nrow1: %s\nrow2: %s", row1, row2)
	}
	if !strings.Contains(row1, "⚠ blocked") {
		t.Fatalf("expected ⚠ blocked badge for BLOCKED_UNKNOWN tool, got: %s", row1)
	}

	// Also verify non-BLOCKED_UNKNOWN waiting renders ⏸ waiting
	waitRow := FormatToolRow(ToolCallView{Name: "exec", Args: `{"command":"rm -rf /tmp/x"}`, Waiting: true, Elapsed: 500 * time.Millisecond}, 80, false, m.styles)
	if !strings.Contains(waitRow, "⏸ waiting") {
		t.Fatalf("expected ⏸ waiting badge, got: %s", waitRow)
	}

	// 2. fetchInbox(true) MUST open Needs You drawer for UNKNOWN_RECONCILE and NEVER auto-approve it!
	run(m, m.slash("/permissions on")) // even with YOLO enabled!
	sb.base.inbox = []InboxItem{{
		ItemID:      "inb_unk_42",
		Kind:        "UNKNOWN_RECONCILE",
		Title:       "Tool step outcome unknown after reconnect",
		ThreadID:    "th_main",
		PayloadJSON: json.RawMessage(`{"step_id":"step_42","tool_name":"exec","reason":"BLOCKED_UNKNOWN"}`),
		AutoAllowed: false,
	}}
	run(m, m.fetchInbox(true))
	if sb.base.resolvedID != "" {
		t.Fatalf("SECURITY VIOLATION: UNKNOWN_RECONCILE was auto-resolved via ResolveInbox!")
	}
	if m.modal != "drawer" {
		t.Fatalf("expected Needs You drawer auto-opened for UNKNOWN_RECONCILE, got modal=%q", m.modal)
	}
	dv := m.View()
	if !strings.Contains(dv, "MARK_FAILED") || !strings.Contains(dv, "MARK_COMPLETED") || !strings.Contains(dv, "step_42") {
		t.Fatalf("Needs You drawer missing UNKNOWN_RECONCILE actions:\n%s", dv)
	}

	// 3. Pressing '1' calls Backend.ReconcileStep with MARK_FAILED (NEVER ResolveInbox!)
	run(m, press(m, tea.KeyRunes, '1'))
	if sb.base.resolvedID != "" {
		t.Fatalf("UNKNOWN_RECONCILE must NEVER call generic ResolveInbox")
	}
	if sb.base.reconciledThread != "th_main" || sb.base.reconciledStep != "step_42" || sb.base.reconciledDecision != "MARK_FAILED" {
		t.Fatalf("expected ReconcileStep(th_main, step_42, MARK_FAILED), got thread=%q step=%q dec=%q",
			sb.base.reconciledThread, sb.base.reconciledStep, sb.base.reconciledDecision)
	}

	// 4. Reopen with another UNKNOWN_RECONCILE and press '2' -> MARK_COMPLETED
	sb.base.inbox = []InboxItem{{
		ItemID:      "inb_unk_43",
		Kind:        "UNKNOWN_RECONCILE",
		Title:       "Check deploy result",
		ThreadID:    "th_main",
		PayloadJSON: json.RawMessage(`{"step_id":"step_43","tool_name":"exec"}`),
	}}
	run(m, m.fetchInbox(true))
	run(m, press(m, tea.KeyRunes, '2'))
	if sb.base.reconciledStep != "step_43" || sb.base.reconciledDecision != "MARK_COMPLETED" {
		t.Fatalf("expected ReconcileStep(th_main, step_43, MARK_COMPLETED), got step=%q dec=%q",
			sb.base.reconciledStep, sb.base.reconciledDecision)
	}
}
