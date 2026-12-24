package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/king-ly01/lyon-harness/internal/store"
	"github.com/king-ly01/lyon-harness/internal/ui"
)

type pr2FullBackend struct {
	base *fakeBackend
	*fakePlatformBackend
	*marketFakeBackend

	// SessionBackend state
	newSessionCount int
	sessions        []SessionItem
	resumedIDs      []string
	nextSession     Session

	// SettingsBackend state
	savedSettings []SettingsUpdate
	saveErr       error

	// Platform model calls
	defaultModelSet string
	deletedModel    string

	// Custom fallback override
	fallbackFn func(line string) (string, bool, error)
	sessionVal *Session
}

func newPR2Backend() *pr2FullBackend {
	fb := &fakeBackend{
		models: []PickerOption{{Label: "★ gpt-5.2", Value: "gpt-5.2"}},
		history: map[string][]HistoryEntry{
			"th_resumed": {{Seq: 1, Role: "assistant", Text: "Welcome back from previous session"}},
		},
	}
	return &pr2FullBackend{
		base: fb,
		fakePlatformBackend: &fakePlatformBackend{
			fakeBackend: fb,
			presets: []ProviderPresetOption{
				{ID: "deepseek", Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", APIType: "chat", Description: "DeepSeek API"},
			},
		},
		marketFakeBackend: &marketFakeBackend{
			fakeBackend: fb,
			presets: []MarketPresetItem{
				{ID: "browser", DisplayName: "Browser", Kind: "TOOL_PACK", Description: "Playwright"},
			},
		},
		sessions: []SessionItem{
			{SessionID: "sess_old_1", Status: "OPEN", CreatedAt: "2026-12-21 10:00"},
			{SessionID: "sess_old_2", Status: "OPEN", CreatedAt: "2026-12-22 14:30"},
		},
		nextSession: Session{
			BotID:    "bot_main_new",
			Slug:     "main",
			ThreadID: "th_new_1",
			Model:    "gpt-5.2",
			Theme:    ThemeEdge,
			Density:  "rich",
			Lang:     "zh-CN",
			Effort:   "none",
			Workspace: WorkspaceSummary{
				Mode:     "AUTO",
				ThreadID: "th_new_1",
			},
		},
	}
}

// Disambiguate embedded Backend methods by forwarding to fakePlatformBackend.fakeBackend.
func (p *pr2FullBackend) InitialState(ctx context.Context) (InitSnapshot, error) {
	return p.fakePlatformBackend.InitialState(ctx)
}
func (p *pr2FullBackend) ListBots(ctx context.Context) ([]BotItem, error) {
	return p.fakePlatformBackend.ListBots(ctx)
}
func (p *pr2FullBackend) CreateBot(ctx context.Context, slug, instr string) (BotItem, error) {
	return p.fakePlatformBackend.CreateBot(ctx, slug, instr)
}
func (p *pr2FullBackend) ListInbox(ctx context.Context) ([]InboxItem, error) {
	return p.fakePlatformBackend.ListInbox(ctx)
}
func (p *pr2FullBackend) LoadThreadHistory(ctx context.Context, id string, limit int) ([]HistoryEntry, error) {
	return p.fakePlatformBackend.LoadThreadHistory(ctx, id, limit)
}
func (p *pr2FullBackend) StartPlane1(ctx context.Context, fn func(FeedMsg)) {
	p.fakePlatformBackend.StartPlane1(ctx, fn)
}
func (p *pr2FullBackend) StartThreadStream(ctx context.Context, id string, cur int64, fn func(ThreadMsg)) {
	p.fakePlatformBackend.StartThreadStream(ctx, id, cur, fn)
}
func (p *pr2FullBackend) SubmitTurn(ctx context.Context, id, input, mode string) (TurnStarted, error) {
	return p.fakePlatformBackend.SubmitTurn(ctx, id, input, mode)
}
func (p *pr2FullBackend) SteerTurn(ctx context.Context, id, turn, text string) error {
	return p.fakePlatformBackend.SteerTurn(ctx, id, turn, text)
}
func (p *pr2FullBackend) CancelTurn(ctx context.Context, id, turn string) error {
	return p.fakePlatformBackend.CancelTurn(ctx, id, turn)
}
func (p *pr2FullBackend) ResolveInbox(ctx context.Context, id, dec, comment, sha string) error {
	return p.fakePlatformBackend.ResolveInbox(ctx, id, dec, comment, sha)
}
func (p *pr2FullBackend) ReconcileStep(ctx context.Context, threadID, stepID, decision, reason string) error {
	return p.fakePlatformBackend.ReconcileStep(ctx, threadID, stepID, decision, reason)
}
func (p *pr2FullBackend) ListModels(ctx context.Context) ([]PickerOption, error) {
	return p.fakePlatformBackend.ListModels(ctx)
}
func (p *pr2FullBackend) SwitchModel(ctx context.Context, id, model string) error {
	return p.fakePlatformBackend.SwitchModel(ctx, id, model)
}
func (p *pr2FullBackend) SwitchWorkspaceMode(ctx context.Context, mode string) (WorkspaceSummary, error) {
	if mode == "WAKE_CLOUD" {
		return WorkspaceSummary{Mode: "AUTO", ThreadID: "th_main", Cloud: store.Workspace{ID: "ws_cld_1", Status: "RUNNING"}}, nil
	}
	return p.fakePlatformBackend.SwitchWorkspaceMode(ctx, mode)
}
func (p *pr2FullBackend) RunSlashFallback(ctx context.Context, line string) (string, bool, error) {
	if p.fallbackFn != nil {
		return p.fallbackFn(line)
	}
	return p.fakePlatformBackend.RunSlashFallback(ctx, line)
}
func (p *pr2FullBackend) Session() Session {
	if p.sessionVal != nil {
		return *p.sessionVal
	}
	return Session{BotID: "bot_main", Slug: "main", ThreadID: "th_main", Model: "gpt-5.2", Theme: ThemeEdge, Density: "rich"}
}
func (p *pr2FullBackend) SetDefaultModel(_ context.Context, modelID string) error {
	p.defaultModelSet = modelID
	return nil
}
func (p *pr2FullBackend) DeleteModel(_ context.Context, modelID string) error {
	p.deletedModel = modelID
	return nil
}
func (p *pr2FullBackend) CreateNewSession(context.Context) (Session, error) {
	p.newSessionCount++
	return p.nextSession, nil
}
func (p *pr2FullBackend) ListSessions(context.Context) ([]SessionItem, error) {
	return append([]SessionItem(nil), p.sessions...), nil
}
func (p *pr2FullBackend) ResumeSession(_ context.Context, sessionID string) (Session, error) {
	p.resumedIDs = append(p.resumedIDs, sessionID)
	return Session{
		BotID:    "bot_main",
		Slug:     "main",
		ThreadID: "th_resumed",
		Model:    "gpt-5.2",
		Theme:    ThemeEdge,
		Density:  "rich",
		Lang:     "zh-CN",
		Effort:   "none",
		Workspace: WorkspaceSummary{
			Mode:     "AUTO",
			ThreadID: "th_resumed",
		},
	}, nil
}
func (p *pr2FullBackend) SaveSettings(_ context.Context, upd SettingsUpdate) error {
	if p.saveErr != nil {
		return p.saveErr
	}
	p.savedSettings = append(p.savedSettings, upd)
	return nil
}

func canonical16Commands() []ui.SlashCommand {
	return []ui.SlashCommand{
		{Name: "/new", Aliases: []string{"/clear"}, Description: "Start a clean new session"},
		{Name: "/resume", Description: "Resume a previous session"},
		{Name: "/model", Aliases: []string{"/models"}, Description: "Select, list, default, or remove models"},
		{Name: "/connect", Description: "Connect an OpenAI-compatible model provider"},
		{Name: "/market", Aliases: []string{"/plugin"}, Description: "Open capability market or manage plugins"},
		{Name: "/bot", Aliases: []string{"/bots"}, Description: "Manage bots"},
		{Name: "/workspace", Aliases: []string{"/ws", "/local", "/cloud"}, Description: "Switch workspace mode"},
		{Name: "/repo", Description: "Manage GitHub/Git repos"},
		{Name: "/inbox", Aliases: []string{"/drawer"}, Description: "Open Needs You drawer"},
		{Name: "/permissions", Aliases: []string{"/yolo", "/auto-approve", "/skip-permissions"}, Description: "Toggle thread-scoped auto-approve"},
		{Name: "/settings", Aliases: []string{"/config"}, Description: "Configure preferences"},
		{Name: "/compact", Description: "Compact active thread context"},
		{Name: "/review", Description: "Trigger read-only code review"},
		{Name: "/copy", Description: "Copy latest reply"},
		{Name: "/logout", Description: "Sign out"},
		{Name: "/quit", Aliases: []string{"/exit"}, Description: "Exit lyonbruv"},
	}
}

func newPR2App(t *testing.T) (*AppModel, *pr2FullBackend) {
	t.Helper()
	fb := newPR2Backend()
	m := NewAppModel(context.Background(), fb, InitSnapshot{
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
			{ID: "bot_main", Slug: "main", ThreadID: "th_main", IsPrimary: true, Status: "IDLE", Model: "gpt-5.2"},
			{ID: "bot_sec", Slug: "security", ThreadID: "th_sec", IsPrimary: false, Status: "IDLE", Model: "claude-sonnet"},
		},
		Commands: canonical16Commands(),
	})
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	return m, fb
}

func TestPR2_NewAndClearCreateCleanSessionAndResetYolo(t *testing.T) {
	m, fb := newPR2App(t)
	m.main.append("user", "old question")
	m.main.append("assistant", "old answer")
	run(m, m.slash("/permissions on"))
	if !m.AutoApprove || !m.threadAutoApprove["th_main"] {
		t.Fatalf("expected thread-scoped YOLO enabled on th_main")
	}

	// /new MUST create a clean session (NOT open new_bot modal!)
	run(m, m.slash("/new"))
	if m.modal == "new_bot" {
		t.Fatalf("REGRESSION: /new opened new_bot modal instead of creating a new session")
	}
	if fb.newSessionCount != 1 {
		t.Fatalf("expected CreateNewSession called once, got %d", fb.newSessionCount)
	}
	if m.main.id != "th_new_1" || len(m.main.rows) != 0 {
		t.Fatalf("expected clean viewport on th_new_1, got id=%q rows=%d", m.main.id, len(m.main.rows))
	}
	if m.AutoApprove || m.threadAutoApprove["th_main"] || m.threadAutoApprove["th_new_1"] {
		t.Fatalf("expected thread-scoped YOLO reset after /new, auto=%v map=%v", m.AutoApprove, m.threadAutoApprove)
	}

	// /clear MUST clear viewport ONLY without discarding the active session (lyon-business alignment).
	m.main.append("user", "keep me on server")
	run(m, m.slash("/clear"))
	if fb.newSessionCount != 1 {
		t.Fatalf("expected /clear to preserve active session (newSessionCount=1), got count=%d", fb.newSessionCount)
	}
	if len(m.main.rows) != 0 || m.main.id != "th_new_1" {
		t.Fatalf("expected /clear to clear viewport while keeping th_new_1, got id=%q rows=%d", m.main.id, len(m.main.rows))
	}
}

func TestPR2_ResumeOpensInteractiveSessionPickerAndSwitchesSession(t *testing.T) {
	m, fb := newPR2App(t)
	run(m, m.slash("/permissions on"))
	if !m.AutoApprove {
		t.Fatal("expected YOLO enabled before /resume")
	}

	// /resume with 0 args opens interactive session picker modal
	run(m, m.slash("/resume"))
	if m.modal != "/resume" || len(m.options) != 2 {
		t.Fatalf("expected /resume modal with 2 sessions, got modal=%q opts=%+v", m.modal, m.options)
	}
	view := m.View()
	if !strings.Contains(view, "sess_old_1") || !strings.Contains(view, "sess_old_2") {
		t.Fatalf("/resume modal missing sessions:\n%s", view)
	}

	// Select second session (Down + Enter) -> resumes sess_old_2, switches thread, resets YOLO
	press(m, tea.KeyDown)
	run(m, press(m, tea.KeyEnter))
	if len(fb.resumedIDs) != 1 || fb.resumedIDs[0] != "sess_old_2" {
		t.Fatalf("expected ResumeSession(sess_old_2), got %v", fb.resumedIDs)
	}
	if m.main.id != "th_resumed" {
		t.Fatalf("expected main thread switched to th_resumed, got %q", m.main.id)
	}
	if m.AutoApprove || m.threadAutoApprove["th_main"] || m.threadAutoApprove["th_resumed"] {
		t.Fatalf("expected thread-scoped YOLO cleared after /resume, auto=%v map=%v", m.AutoApprove, m.threadAutoApprove)
	}
}

func TestPR2_SettingsModalAndPersistence(t *testing.T) {
	m, fb := newPR2App(t)

	// Open via /config alias
	run(m, m.slash("/config"))
	if m.modal != "settings" {
		t.Fatalf("expected settings modal via /config, got %q", m.modal)
	}
	v := m.View()
	for _, want := range []string{"设置 (/settings)", "theme", "density", "lang", "thinking", "effort"} {
		if !strings.Contains(v, want) {
			t.Fatalf("settings modal missing %q:\n%s", want, v)
		}
	}

	// Row 0 (theme): Right -> edge -> sigil
	run(m, press(m, tea.KeyRight))
	if m.Theme != ThemeSigil {
		t.Fatalf("expected theme=sigil, got %q", m.Theme)
	}
	// Row 1 (density): Down + Right -> rich -> compact
	press(m, tea.KeyDown)
	run(m, press(m, tea.KeyRight))
	if m.Density != "compact" {
		t.Fatalf("expected density=compact, got %q", m.Density)
	}
	// Row 2 (lang): Down + Right -> switches language
	press(m, tea.KeyDown)
	origLang := m.Lang
	run(m, press(m, tea.KeyRight))
	if m.Lang == origLang {
		t.Fatalf("expected lang changed from %q", origLang)
	}
	// Row 3 (thinking): Down + Space -> false -> true
	press(m, tea.KeyDown)
	run(m, press(m, tea.KeyRunes, ' '))
	if !m.ShowThinking {
		t.Fatalf("expected ShowThinking=true")
	}
	// Row 4 (effort): Down + Enter -> none -> low
	press(m, tea.KeyDown)
	run(m, press(m, tea.KeyEnter))
	if m.Effort != "low" {
		t.Fatalf("expected effort=low, got %q", m.Effort)
	}

	if len(fb.savedSettings) != 5 {
		t.Fatalf("expected 5 SaveSettings calls, got %d", len(fb.savedSettings))
	}
	last := fb.savedSettings[len(fb.savedSettings)-1]
	if last.Theme != ThemeSigil || last.Density != "compact" || !last.ShowThinking || last.Effort != "low" {
		t.Fatalf("unexpected persisted settings: %+v", last)
	}

	// Esc closes modal cleanly
	press(m, tea.KeyEsc)
	if m.modal != "" {
		t.Fatalf("expected settings modal closed on Esc, got %q", m.modal)
	}
}

func TestPR2_ThreadScopedPermissionsAndRule4(t *testing.T) {
	m, fb := newPR2App(t)

	// Enable YOLO on th_main via /permissions on
	run(m, m.slash("/permissions on"))
	if !m.AutoApprove || !m.isAutoApproveActive() {
		t.Fatalf("expected thread-scoped AutoApprove active on th_main")
	}

	// Inbox item belonging to a DIFFERENT thread MUST NOT be auto-approved!
	fb.base.inbox = []InboxItem{
		{ItemID: "inb_other_thread", Kind: "APPROVAL", ThreadID: "th_sec", AutoAllowed: true},
		{ItemID: "inb_prop", Kind: "BOT_CREATE_PROPOSAL", ThreadID: "th_main", AutoAllowed: false},
		{ItemID: "inb_q", Kind: "QUESTION", ThreadID: "th_main", AutoAllowed: false},
		{ItemID: "inb_mcp", Kind: "MCP_TRUST", ThreadID: "th_main", AutoAllowed: false},
		{ItemID: "inb_unk", Kind: "UNKNOWN_RECONCILE", ThreadID: "th_main", AutoAllowed: false},
	}
	run(m, m.fetchInbox(false))
	if fb.base.resolvedID != "" {
		t.Fatalf("SECURITY VIOLATION: cross-thread or non-APPROVAL item was auto-resolved: %q", fb.base.resolvedID)
	}

	// Non-catastrophic APPROVAL on current thread (th_main) IS auto-resolved!
	fb.base.inbox = append(fb.base.inbox, InboxItem{
		ItemID: "inb_main_exec", Kind: "APPROVAL", ThreadID: "th_main", AutoAllowed: true,
	})
	runMarketCmd(m, m.fetchInbox(false))
	if fb.base.resolvedID != "inb_main_exec" || fb.base.resolvedDecision != "ALLOW_ONCE" {
		t.Fatalf("expected current-thread APPROVAL auto-resolved, got id=%q dec=%q", fb.base.resolvedID, fb.base.resolvedDecision)
	}

	// Switching thread auto-clears thread-scoped YOLO!
	m.changeThread("th_sec")
	if m.AutoApprove || m.isAutoApproveActive() {
		t.Fatalf("expected AutoApprove auto-cleared on thread switch")
	}
}

func TestPR2_P0_1_DrawerAndInboxWithArgsNeverFallThroughOrDeny(t *testing.T) {
	m, fb := newPR2App(t)
	fb.base.inbox = []InboxItem{
		{ItemID: "inb_1", Kind: "APPROVAL", Title: "rm -rf /tmp/test", ThreadID: "th_main", AutoAllowed: false},
	}

	// /drawer foo MUST open the drawer modal and NEVER invoke RunSlashFallback or ResolveInbox!
	run(m, m.slash("/drawer foo"))
	if m.modal != "drawer" {
		t.Fatalf("P0 #1 REGRESSION: /drawer foo did not open drawer modal, modal=%q", m.modal)
	}
	if len(fb.base.slashLines) != 0 || fb.base.resolvedID != "" {
		t.Fatalf("P0 #1 REGRESSION: /drawer foo fell through or resolved inbox! slash=%v resolved=%q", fb.base.slashLines, fb.base.resolvedID)
	}

	// Close drawer, then test /inbox bar
	press(m, tea.KeyEsc)
	run(m, m.slash("/inbox bar baz"))
	if m.modal != "drawer" {
		t.Fatalf("P0 #1 REGRESSION: /inbox bar baz did not open drawer modal, modal=%q", m.modal)
	}
	if len(fb.base.slashLines) != 0 || fb.base.resolvedID != "" {
		t.Fatalf("P0 #1 REGRESSION: /inbox bar baz fell through or resolved inbox! slash=%v resolved=%q", fb.base.slashLines, fb.base.resolvedID)
	}
}

func TestPR2_P0_2_ModalKeyboardNotHijackedByGlobalShortcuts(t *testing.T) {
	m, _ := newPR2App(t)

	// Open /connect -> enter DeepSeek form (starts at fieldIdx=2)
	run(m, m.slash("/connect"))
	press(m, tea.KeyEnter)
	if m.modal != "connect" || m.connect.step != "form" || m.connect.fieldIdx != 2 {
		t.Fatalf("expected connect form at fieldIdx=2, got modal=%q step=%q field=%d", m.modal, m.connect.step, m.connect.fieldIdx)
	}

	// Shift+Tab inside /connect MUST move backward to fieldIdx=1 and MUST NOT toggle YOLO!
	press(m, tea.KeyShiftTab)
	if m.connect.fieldIdx != 1 {
		t.Fatalf("P0 #2 REGRESSION: Shift+Tab inside /connect did not move to previous field, got fieldIdx=%d", m.connect.fieldIdx)
	}
	if m.AutoApprove {
		t.Fatalf("P0 #2 REGRESSION: Shift+Tab inside /connect hijacked and toggled YOLO!")
	}

	// Ctrl+N, Ctrl+B, Ctrl+Y, Ctrl+O inside /connect MUST NOT hijack!
	press(m, tea.KeyCtrlN)
	press(m, tea.KeyCtrlB)
	press(m, tea.KeyCtrlY)
	press(m, tea.KeyCtrlO)
	if m.modal != "connect" || !m.sidebarCollapsed || m.expanded {
		t.Fatalf("P0 #2 REGRESSION: global shortcut hijacked /connect modal! modal=%q collapsed=%v expanded=%v", m.modal, m.sidebarCollapsed, m.expanded)
	}

	// Ctrl+C closes open modal FIRST (does NOT quit!)
	cmd := press(m, tea.KeyCtrlC)
	if m.modal != "" {
		t.Fatalf("P0 #2 REGRESSION: Ctrl+C did not close open modal first, modal=%q", m.modal)
	}
	if cmd != nil {
		if _, isQuit := cmd().(tea.QuitMsg); isQuit {
			t.Fatalf("P0 #2 REGRESSION: Ctrl+C quit the app instead of closing the modal")
		}
	}

	// Also verify Shift+Tab inside /market MCP subform moves field backward without toggling YOLO!
	run(m, m.slash("/market"))
	press(m, tea.KeyRunes, 'm') // open MCP form (field 0)
	press(m, tea.KeyTab)        // field 1
	press(m, tea.KeyShiftTab)   // back to field 0
	if m.modal != "market" || m.market.view != "mcp" || m.market.mcpField != 0 || m.AutoApprove {
		t.Fatalf("P0 #2 REGRESSION in /market MCP form: modal=%q view=%q field=%d auto=%v", m.modal, m.market.view, m.market.mcpField, m.AutoApprove)
	}
}

func TestPR2_P0_3_ModelModalKeyCWorksWithZeroModels(t *testing.T) {
	m, fb := newPR2App(t)
	fb.base.models = nil // 0 models!

	run(m, m.slash("/model"))
	if m.modal != "/model" || len(m.options) != 0 {
		t.Fatalf("expected /model modal with 0 options, got modal=%q len=%d", m.modal, len(m.options))
	}

	// Press 'c' when 0 models exist -> MUST open /connect wizard!
	run(m, press(m, tea.KeyRunes, 'c'))
	if m.modal != "connect" {
		t.Fatalf("P0 #3 REGRESSION: 'c' dead on 0 models, expected modal=connect, got %q", m.modal)
	}
}

func TestPR2_P0_4_LogoutErrorNotSwallowedAndExitMessagePreserved(t *testing.T) {
	m, fb := newPR2App(t)

	// Case 1: Backend returns quit=true AND err!=nil -> MUST NOT quit, MUST show error notice!
	fb.fallbackFn = func(line string) (string, bool, error) {
		return "", true, errors.New("config write failed: permission denied")
	}
	cmd := m.slash("/logout")
	msg := cmd()
	_, next := m.Update(msg)
	if next != nil {
		if _, isQuit := next().(tea.QuitMsg); isQuit {
			t.Fatalf("P0 #4 REGRESSION: /logout quit silently and swallowed error!")
		}
	}
	if !strings.Contains(m.notice, "permission denied") {
		t.Fatalf("P0 #4 REGRESSION: expected error notice, got %q", m.notice)
	}

	// Case 2: Successful /logout returns out + quit=true, err=nil -> saves exitMessage and quits!
	fb.fallbackFn = func(line string) (string, bool, error) {
		return "已退出登录并停止本地 ws-daemon", true, nil
	}
	cmd2 := m.slash("/logout")
	msg2 := cmd2()
	_, next2 := m.Update(msg2)
	if next2 == nil {
		t.Fatalf("expected tea.Quit cmd on successful /logout")
	}
	if _, isQuit := next2().(tea.QuitMsg); !isQuit {
		t.Fatalf("expected tea.QuitMsg on successful /logout")
	}
	if !strings.Contains(m.exitMessage, "已退出登录") {
		t.Fatalf("expected logout confirmation preserved in exitMessage, got %q", m.exitMessage)
	}
}

func TestPR2_P0_6_NarrowPanelRowMapClickAliasAutocompleteAndPlaceholder(t *testing.T) {
	m, fb := newPR2App(t)

	// 1. Narrow-screen panelRowMap mouse click
	m.Update(tea.WindowSizeMsg{Width: 72, Height: 24})
	press(m, tea.KeyCtrlB)
	_ = m.View() // populates m.panelRowMap
	if !m.panelOpen || len(m.panelRowMap) == 0 {
		t.Fatalf("expected narrow Ctrl+B panelOpen with populated panelRowMap, open=%v map=%v", m.panelOpen, m.panelRowMap)
	}
	secY := -1
	items := m.targets()
	for y, idx := range m.panelRowMap {
		if idx >= 0 && idx < len(items) && items[idx].bot == "bot_sec" {
			secY = y
			break
		}
	}
	if secY < 0 {
		t.Fatalf("bot_sec not mapped in panelRowMap: %v", m.panelRowMap)
	}
	_, cmd := m.Update(tea.MouseMsg{X: 20, Y: secY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	run(m, cmd)
	if len(fb.base.slashLines) == 0 || fb.base.slashLines[len(fb.base.slashLines)-1] != "/bot use bot_sec" {
		t.Fatalf("P0 #6 REGRESSION: narrow panel click did not select bot_sec, slashLines=%v", fb.base.slashLines)
	}

	// 2. Alias autocomplete in menu() (deduplicated)
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m.setFocus(FocusInput)
	aliasCases := map[string]string{
		"/models": "/model",
		"/ws":     "/workspace",
		"/exit":   "/quit",
		"/yolo":   "/permissions",
		"/clear":  "/new",
		"/config": "/settings",
		"/plugin": "/market",
		"/drawer": "/inbox",
		"/bots":   "/bot",
	}
	for typed, wantCanonical := range aliasCases {
		m.input.SetValue(typed)
		opts := m.menu()
		found := false
		for _, o := range opts {
			if o.Name == wantCanonical {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("P0 #6 REGRESSION: typing alias %q did not match canonical %q in menu(): %+v", typed, wantCanonical, opts)
		}
	}
	m.input.Reset()

	// 3. Fallback refresh placeholder MUST keep "Lyon Bruv" (NEVER revert to "@main")
	fb.sessionVal = &Session{BotID: "bot_main", Slug: "main", ThreadID: "th_main", Model: "gpt-5.2", Theme: ThemeEdge, Density: "rich"}
	run(m, m.fallback("/status"))
	if strings.Contains(m.input.placeholder, "@main") || !strings.Contains(m.input.placeholder, "Lyon Bruv") {
		t.Fatalf("P0 #6 REGRESSION: fallback placeholder reverted to @main: %q", m.input.placeholder)
	}
}

func TestPR2_ModelSubcommandsReviewCopyAndWakeCloud(t *testing.T) {
	m, fb := newPR2App(t)

	// /model list MUST NOT call SwitchModel("list")
	run(m, m.slash("/model list"))
	if fb.base.switchedModel == "list" {
		t.Fatalf("REGRESSION: /model list patched bot with 'list'!")
	}
	if len(fb.base.slashLines) == 0 || fb.base.slashLines[len(fb.base.slashLines)-1] != "/model list" {
		t.Fatalf("expected /model list delegated to fallback, got %v", fb.base.slashLines)
	}

	// /model default & /model rm
	run(m, m.slash("/model default gpt-5.3"))
	if fb.defaultModelSet != "gpt-5.3" || fb.base.switchedModel == "default" {
		t.Fatalf("expected SetDefaultModel(gpt-5.3), got default=%q switched=%q", fb.defaultModelSet, fb.base.switchedModel)
	}
	run(m, m.slash("/model rm old-model"))
	if fb.deletedModel != "old-model" || fb.base.switchedModel == "rm" {
		t.Fatalf("expected DeleteModel(old-model), got deleted=%q switched=%q", fb.deletedModel, fb.base.switchedModel)
	}

	// Peer-bot model edit MUST NOT desync active bot header m.Model!
	m.Model = "gpt-5.2"
	m.modelTargetBotID = "bot_sec"
	run(m, m.slash("/model deepseek-r1"))
	if m.Model != "gpt-5.2" {
		t.Fatalf("peer-bot model edit desynced active bot header model: got %q want gpt-5.2", m.Model)
	}
	if m.Bots[1].Model != "deepseek-r1" {
		t.Fatalf("expected peer bot model updated to deepseek-r1, got %q", m.Bots[1].Model)
	}

	// /review sets turnRunning and turnStarted immediately!
	fb.fallbackFn = func(line string) (string, bool, error) {
		return "Review started: tn_rev_1", false, nil
	}
	cmd := m.slash("/review --uncommitted")
	if !m.turnRunning || m.turnStarted.IsZero() {
		t.Fatalf("expected /review to set turnRunning & turnStarted immediately")
	}
	run(m, cmd)
	if m.main.turn != "tn_rev_1" || !m.turnRunning {
		t.Fatalf("expected review turn ID tracked and running, turn=%q running=%v", m.main.turn, m.turnRunning)
	}
	fb.fallbackFn = nil
	m.turnRunning = false

	// /copy with trailing whitespace copies latest reply directly (no fallback!)
	m.main.append("assistant", "Copy me cleanly")
	beforeSlash := len(fb.base.slashLines)
	m.slash("/copy   ")
	if len(fb.base.slashLines) != beforeSlash || !strings.Contains(m.notice, "已复制") {
		t.Fatalf("expected /copy with trailing whitespace handled natively, notice=%q slash=%v", m.notice, fb.base.slashLines)
	}

	// /workspace wake-cloud keeps AUTO mode wording
	run(m, m.workspace("WAKE_CLOUD"))
	if m.Workspace.Mode != "AUTO" || !strings.Contains(m.notice, "保持 AUTO") {
		t.Fatalf("expected WAKE_CLOUD to preserve AUTO mode, mode=%q notice=%q", m.Workspace.Mode, m.notice)
	}
}
