package tui

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/king-ly01/lyon-harness/internal/store"
)

type marketFakeBackend struct {
	*fakeBackend
	presets      []MarketPresetItem
	packages     []MarketPackageItem
	lastInstall  MarketInstallOption
	lastRemoved  string
}

func (f *marketFakeBackend) ListMarketPresets(context.Context) ([]MarketPresetItem, error) {
	return append([]MarketPresetItem(nil), f.presets...), nil
}

func (f *marketFakeBackend) ListMarketPackages(context.Context) ([]MarketPackageItem, error) {
	return append([]MarketPackageItem(nil), f.packages...), nil
}

func (f *marketFakeBackend) InstallMarketPackage(_ context.Context, opt MarketInstallOption) (MarketPackageItem, int, error) {
	f.lastInstall = opt
	id := opt.PresetID
	if id == "" {
		id = "custom"
	}
	for i := range f.presets {
		if f.presets[i].ID == id {
			f.presets[i].Installed = true
			f.presets[i].SyncStatus = "SYNCING"
		}
	}
	return MarketPackageItem{PackageID: id, DisplayName: id, SkillCount: 1, SyncStatus: "SYNCING"}, 1, nil
}

func (f *marketFakeBackend) RemoveMarketPackage(_ context.Context, pkgID string) error {
	f.lastRemoved = pkgID
	for i := range f.presets {
		if f.presets[i].ID == pkgID {
			f.presets[i].Installed = false
			f.presets[i].SyncStatus = ""
		}
	}
	return nil
}

func runMarketCmd(m *AppModel, cmd tea.Cmd) {
	for depth := 0; cmd != nil && depth < 4; depth++ {
		msg := cmd()
		if msg == nil {
			return
		}
		_, cmd = m.Update(msg)
	}
}

func TestMarketModalAndWorkspaceLabelsAndCtrlY(t *testing.T) {
	fb := &marketFakeBackend{
		fakeBackend: &fakeBackend{},
		presets: []MarketPresetItem{
			{ID: "browser", DisplayName: "无头浏览器 (browser)", Kind: "TOOL_PACK", Description: "Playwright", Installed: false},
			{ID: "shipwright", DisplayName: "Shipwright 工程流", Kind: "SKILL_PACK", Description: "55 skills", Installed: false},
			{ID: "grill-me", DisplayName: "Grill-Me 需求拷问", Kind: "SKILL_PACK", Description: "Grill", Installed: false},
		},
	}
	m := NewAppModel(context.Background(), fb, InitSnapshot{
		Session: Session{BotID: "bot_main", Slug: "main", ThreadID: "th_main", Model: "grok", Theme: ThemeEdge, Density: "rich"},
		Bots:    []BotItem{{ID: "bot_main", Slug: "main", ThreadID: "th_main", IsPrimary: true, Status: "IDLE"}},
	})
	m.resize(120, 40)

	// 1. Open /market modal -> lists browser, Shipwright, Grill-Me
	run(m, m.slash("/market"))
	if m.modal != "market" || len(m.market.rows) != 3 {
		t.Fatalf("expected /market modal with 3 presets, got modal=%q rows=%d", m.modal, len(m.market.rows))
	}
	title, body, footer := m.renderMarketBody(64)
	rendered := title + "\n" + strings.Join(body, "\n") + "\n" + footer
	for _, want := range []string{"无头浏览器 (browser)", "Shipwright 工程流", "Grill-Me 需求拷问", "自定义MCP"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("market modal missing %q:\n%s", want, rendered)
		}
	}

	// 2. Press Enter -> installs browser preset
	runMarketCmd(m, m.marketKey(tea.KeyMsg{Type: tea.KeyEnter}))
	if fb.lastInstall.PresetID != "browser" {
		t.Fatalf("expected browser install, got %+v", fb.lastInstall)
	}

	// 3. Receive Plane-1 SSE workspace.package.sync -> updates live sync state & notice
	m.Update(FeedMsg{
		Kind:    "workspace.package.sync",
		Payload: json.RawMessage(`{"package_id":"browser","workspace_id":"ws_1","status":"SYNCED"}`),
	})
	if m.market.rows[0].syncStatus != "SYNCED" || !strings.Contains(m.notice, "browser") {
		t.Fatalf("expected live SYNCED update, got status=%q notice=%q", m.market.rows[0].syncStatus, m.notice)
	}

	// 4. Press 'd' -> uninstalls browser
	runMarketCmd(m, m.marketKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")}))
	if fb.lastRemoved != "browser" {
		t.Fatalf("expected remove browser, got %q", fb.lastRemoved)
	}

	// 5. Press 'g' -> Esc via modalKey returns to /market home (does NOT close modal!)
	runMarketCmd(m, m.modalKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("g")}))
	if m.modal != "market" || m.market.view != "github" {
		t.Fatalf("expected github subview, got modal=%q view=%q", m.modal, m.market.view)
	}
	runMarketCmd(m, m.modalKey(tea.KeyMsg{Type: tea.KeyEsc}))
	if m.modal != "market" || m.market.view != "home" {
		t.Fatalf("Esc in github subview must return to market home, got modal=%q view=%q", m.modal, m.market.view)
	}

	// 6. Press 'm' -> Esc via modalKey returns to /market home, then reopen 'm' and submit remote MCP
	runMarketCmd(m, m.modalKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("m")}))
	if m.market.view != "mcp" {
		t.Fatalf("expected mcp subview, got %q", m.market.view)
	}
	runMarketCmd(m, m.modalKey(tea.KeyMsg{Type: tea.KeyEsc}))
	if m.modal != "market" || m.market.view != "home" {
		t.Fatalf("Esc in mcp subview must return to market home, got modal=%q view=%q", m.modal, m.market.view)
	}
	runMarketCmd(m, m.modalKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("m")}))
	m.market.mcpURLIn.SetValue("https://mcp.example.com/mcp")
	m.market.mcpTokIn.SetValue("secret-token-123")
	runMarketCmd(m, m.modalKey(tea.KeyMsg{Type: tea.KeyEnter}))
	if fb.lastInstall.MCPURL != "https://mcp.example.com/mcp" || fb.lastInstall.AuthToken != "secret-token-123" {
		t.Fatalf("expected remote MCP install, got %+v", fb.lastInstall)
	}

	// Close market modal from home view via modalKey Esc
	runMarketCmd(m, m.modalKey(tea.KeyMsg{Type: tea.KeyEsc}))
	if m.modal != "" {
		t.Fatalf("expected modal closed, got %q", m.modal)
	}

	// 6. Verify /workspace picker uses human labels (Mode vs Action, not raw WAKE_CLOUD / ATTACH_LOCAL labels)
	run(m, m.slash("/workspace"))
	if m.modal != "/workspace" || len(m.options) != 5 {
		t.Fatalf("expected 5 /workspace options, got %+v", m.options)
	}
	for _, opt := range m.options {
		if strings.Contains(opt.Label, "WAKE_CLOUD") || strings.Contains(opt.Label, "ATTACH_LOCAL") {
			t.Fatalf("workspace picker leaked raw enum in label: %+v", opt)
		}
	}
	run(m, m.modalKey(tea.KeyMsg{Type: tea.KeyEsc}))

	// 7. Verify Ctrl+Y opens drawer while Ctrl+I does NOT trigger drawer conflict
	run(m, m.key(tea.KeyMsg{Type: tea.KeyCtrlI}))
	if m.modal == "drawer" {
		t.Fatalf("Ctrl+I must no longer hijack Tab/open drawer")
	}
	run(m, m.key(tea.KeyMsg{Type: tea.KeyCtrlY}))
	if m.modal != "drawer" {
		t.Fatalf("Ctrl+Y should open Needs You drawer, got modal=%q", m.modal)
	}

	// 8. Verify store handles workspace.package.sync SSE event
	st := &store.Store{}
	st.Reduce(store.Event{
		Kind:    "workspace.package.sync",
		Payload: json.RawMessage(`{"package_id":"browser","workspace_id":"ws_1","status":"SYNCED"}`),
	})
	snap := st.Snapshot()
	if snap.PackageSyncs["browser"].Status != "SYNCED" {
		t.Fatalf("expected store PackageSyncs[browser]=SYNCED, got %+v", snap.PackageSyncs)
	}
}
