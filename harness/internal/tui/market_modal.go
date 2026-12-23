package tui

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

type marketRow struct {
	packageID   string
	presetID    string
	displayName string
	description string
	kind        string
	installed   bool
	skillCount  int
	syncStatus  string
}

type marketState struct {
	view      string // home | github | mcp
	presets   []MarketPresetItem
	packages  []MarketPackageItem
	rows      []marketRow
	idx       int
	ghIn      textinput.Model
	mcpURLIn  textinput.Model
	mcpNameIn textinput.Model
	mcpTokIn  textinput.Model
	mcpField  int
}

func newMarketState() marketState {
	gh := textinput.New()
	gh.Placeholder = "github:owner/repo[@ref] 或 https://github.com/owner/repo"
	gh.CharLimit = 256

	mu := textinput.New()
	mu.Placeholder = "远端 MCP URL（如 https://mcp.example.com/mcp）"
	mu.CharLimit = 256

	mn := textinput.New()
	mn.Placeholder = "显示名称（可选，默认域名）"
	mn.CharLimit = 64

	mt := textinput.New()
	mt.Placeholder = "Auth Token（可选，掩码输入，加密存库）"
	mt.EchoMode = textinput.EchoPassword
	mt.EchoCharacter = '•'
	mt.CharLimit = 256

	return marketState{
		view:      "home",
		ghIn:      gh,
		mcpURLIn:  mu,
		mcpNameIn: mn,
		mcpTokIn:  mt,
	}
}

func (st *marketState) rebuildRows() {
	seen := map[string]bool{}
	rows := make([]marketRow, 0, len(st.presets)+len(st.packages))
	for _, p := range st.presets {
		seen[p.ID] = true
		rows = append(rows, marketRow{
			packageID:   p.ID,
			presetID:    p.ID,
			displayName: cmp.Or(p.DisplayName, p.Name, p.ID),
			description: p.Description,
			kind:        p.Kind,
			installed:   p.Installed,
			skillCount:  p.SkillCount,
			syncStatus:  p.SyncStatus,
		})
	}
	for _, pkg := range st.packages {
		if seen[pkg.PackageID] {
			continue
		}
		rows = append(rows, marketRow{
			packageID:   pkg.PackageID,
			displayName: cmp.Or(pkg.DisplayName, pkg.PackageID),
			description: pkg.SourceRef,
			kind:        pkg.Kind,
			installed:   true,
			skillCount:  pkg.SkillCount,
			syncStatus:  pkg.SyncStatus,
		})
	}
	st.rows = rows
	if st.idx >= len(st.rows) {
		st.idx = max(0, len(st.rows)-1)
	}
}

func (st *marketState) applySyncStatus(pkgID, status string) {
	if pkgID == "" || status == "" {
		return
	}
	for i := range st.presets {
		if st.presets[i].ID == pkgID {
			st.presets[i].SyncStatus = status
		}
	}
	for i := range st.packages {
		if st.packages[i].PackageID == pkgID {
			st.packages[i].SyncStatus = status
		}
	}
	for i := range st.rows {
		if st.rows[i].packageID == pkgID {
			st.rows[i].syncStatus = status
		}
	}
}

func (m *AppModel) openMarketModal() tea.Cmd {
	mb, ok := m.backend.(MarketBackend)
	if !ok {
		m.notice = "当前后端不支持 /market 能力市场"
		return nil
	}
	m.market = newMarketState()
	m.modal = "market"
	m.input.Blur()
	return m.refreshMarketData(mb)
}

func (m *AppModel) refreshMarketData(mb MarketBackend) tea.Cmd {
	m.busy = true
	m.notice = "正在加载能力市场…"
	ctx := m.ctx
	return func() tea.Msg {
		presets, pErr := mb.ListMarketPresets(ctx)
		pkgs, kErr := mb.ListMarketPackages(ctx)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if pErr != nil {
				m.notice = "加载市场失败: " + pErr.Error()
				return nil
			}
			if kErr == nil {
				m.market.packages = pkgs
			}
			m.market.presets = presets
			m.market.rebuildRows()
			if m.notice == "正在加载能力市场…" {
				m.notice = ""
			}
			return nil
		})
	}
}

func (m *AppModel) focusMarketMCPField(idx int) {
	m.market.mcpField = idx
	m.market.mcpURLIn.Blur()
	m.market.mcpNameIn.Blur()
	m.market.mcpTokIn.Blur()
	switch idx {
	case 0:
		m.market.mcpURLIn.Focus()
	case 1:
		m.market.mcpNameIn.Focus()
	case 2:
		m.market.mcpTokIn.Focus()
	}
}

func (m *AppModel) marketKey(k tea.KeyMsg) tea.Cmd {
	mb, ok := m.backend.(MarketBackend)
	if !ok {
		m.modal = ""
		return m.setFocus(FocusInput)
	}
	key := k.String()
	st := &m.market

	if key == "esc" {
		if st.view != "home" {
			st.view = "home"
			st.ghIn.Blur()
			st.mcpURLIn.Blur()
			st.mcpNameIn.Blur()
			st.mcpTokIn.Blur()
			return nil
		}
		m.modal = ""
		return m.setFocus(FocusInput)
	}

	switch st.view {
	case "home":
		switch key {
		case "up", "k":
			if len(st.rows) > 0 {
				st.idx = (st.idx - 1 + len(st.rows)) % len(st.rows)
			}
		case "down", "j":
			if len(st.rows) > 0 {
				st.idx = (st.idx + 1) % len(st.rows)
			}
		case "enter":
			if m.busy || len(st.rows) == 0 || st.idx >= len(st.rows) {
				return nil
			}
			row := st.rows[st.idx]
			if row.presetID == "" {
				m.notice = "已安装自定义包 " + row.packageID + "（按 d 卸载）"
				return nil
			}
			return m.installMarketOption(mb, MarketInstallOption{PresetID: row.presetID}, row.displayName)
		case "g":
			st.view = "github"
			st.ghIn.Reset()
			return st.ghIn.Focus()
		case "m":
			st.view = "mcp"
			st.mcpURLIn.Reset()
			st.mcpNameIn.Reset()
			st.mcpTokIn.Reset()
			m.focusMarketMCPField(0)
			return nil
		case "d":
			if m.busy || len(st.rows) == 0 || st.idx >= len(st.rows) {
				return nil
			}
			row := st.rows[st.idx]
			if !row.installed {
				m.notice = row.displayName + " 尚未安装"
				return nil
			}
			return m.removeMarketPackage(mb, row.packageID, row.displayName)
		}
		return nil

	case "github":
		if key == "enter" {
			ref := strings.TrimSpace(st.ghIn.Value())
			if ref == "" {
				m.notice = "请输入 GitHub 仓库（如 github:HoeTee/shipwright）"
				return nil
			}
			if !strings.HasPrefix(strings.ToLower(ref), "github:") && !strings.HasPrefix(ref, "http") {
				ref = "github:" + ref
			}
			st.view = "home"
			st.ghIn.Blur()
			return m.installMarketOption(mb, MarketInstallOption{GitHubRef: ref}, ref)
		}
		var cmd tea.Cmd
		st.ghIn, cmd = st.ghIn.Update(k)
		return cmd

	case "mcp":
		switch key {
		case "tab", "down":
			m.focusMarketMCPField((st.mcpField + 1) % 3)
			return nil
		case "shift+tab", "up":
			m.focusMarketMCPField((st.mcpField + 2) % 3)
			return nil
		case "enter":
			u := strings.TrimSpace(st.mcpURLIn.Value())
			if u == "" {
				m.notice = "请输入远端 MCP URL"
				return nil
			}
			opt := MarketInstallOption{
				MCPURL:    u,
				MCPName:   strings.TrimSpace(st.mcpNameIn.Value()),
				AuthToken: strings.TrimSpace(st.mcpTokIn.Value()),
			}
			st.view = "home"
			st.mcpURLIn.Blur()
			st.mcpNameIn.Blur()
			st.mcpTokIn.Blur()
			return m.installMarketOption(mb, opt, cmp.Or(opt.MCPName, u))
		}
		var cmd tea.Cmd
		switch st.mcpField {
		case 0:
			st.mcpURLIn, cmd = st.mcpURLIn.Update(k)
		case 1:
			st.mcpNameIn, cmd = st.mcpNameIn.Update(k)
		case 2:
			st.mcpTokIn, cmd = st.mcpTokIn.Update(k)
		}
		return cmd
	}
	return nil
}

func (m *AppModel) installMarketOption(mb MarketBackend, opt MarketInstallOption, label string) tea.Cmd {
	if m.busy {
		return nil
	}
	m.busy = true
	m.notice = "正在安装 " + label + "…"
	ctx := m.ctx
	return func() tea.Msg {
		pkg, skills, err := mb.InstallMarketPackage(ctx, opt)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if err != nil {
				m.notice = "安装失败: " + err.Error()
				return nil
			}
			m.notice = fmt.Sprintf("已安装 %s（注册 %d 个技能）", cmp.Or(pkg.DisplayName, pkg.PackageID), skills)
			return m.refreshMarketData(mb)
		})
	}
}

func (m *AppModel) removeMarketPackage(mb MarketBackend, pkgID, label string) tea.Cmd {
	if m.busy {
		return nil
	}
	m.busy = true
	m.notice = "正在卸载 " + label + "…"
	ctx := m.ctx
	return func() tea.Msg {
		err := mb.RemoveMarketPackage(ctx, pkgID)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if err != nil {
				m.notice = "卸载失败: " + err.Error()
				return nil
			}
			m.notice = "已整包卸载 " + pkgID
			return m.refreshMarketData(mb)
		})
	}
}

func (m *AppModel) renderMarketBody(w int) (string, []string, string) {
	s := m.styles
	st := &m.market
	var body []string

	switch st.view {
	case "github":
		st.ghIn.Width = max(16, w-8)
		body = append(body,
			s.Muted.Render(m.t(
				"输入任意 GitHub Skill / Plugin 仓库，一键拉取并同步至所有在线工作区：",
				"Enter a GitHub Skill / Plugin repo to install and sync across active workspaces:",
			)),
			"",
			st.ghIn.View(),
		)
		if m.notice != "" {
			body = append(body, "", s.Wait.Render(clip(clean(m.notice), w-4)))
		}
		return m.t("能力市场 · 安装 GitHub 仓库", "Market · Install GitHub Repo"), body, m.t("Enter 安装 · Esc 返回市场", "Enter install · Esc back")

	case "mcp":
		st.mcpURLIn.Width = max(16, w-12)
		st.mcpNameIn.Width = max(16, w-12)
		st.mcpTokIn.Width = max(16, w-12)
		body = append(body,
			s.Muted.Render(m.t(
				"高级选配：接入自定义远端 MCP（凭据 AES-256-GCM 加密存库，由 Control Plane 代理转发）：",
				"Connect a custom remote MCP server (credentials encrypted at rest, proxied via Control Plane):",
			)),
			"",
			"URL:   "+st.mcpURLIn.View(),
			m.t("名称:  ", "Name:  ")+st.mcpNameIn.View(),
			"Token: "+st.mcpTokIn.View(),
		)
		if m.notice != "" {
			body = append(body, "", s.Wait.Render(clip(clean(m.notice), w-4)))
		}
		return m.t("能力市场 · 接入自定义远端 MCP", "Market · Connect Custom Remote MCP"), body, m.t("Tab 切换字段 · Enter 接入 · Esc 返回市场", "Tab switch field · Enter connect · Esc back")

	default:
		body = append(body, s.Muted.Render(m.t(
			"一键安装即生效，能力包自动跟人走（云端/本地工作区上线自动同步）：",
			"One-click install synced automatically across your cloud & local workspaces:",
		)))
		if len(st.rows) == 0 {
			if m.busy {
				body = append(body, "", s.Muted.Render(m.t("正在加载能力目录…", "Loading catalog…")))
			} else {
				body = append(body, "", s.Muted.Render(m.t("暂无可用预设", "No presets available")))
			}
		} else {
			for i, row := range st.rows {
				prefix := "  "
				if i == st.idx {
					prefix = "› "
				}
				badge := m.t("[未安装]", "[not installed]")
				if row.installed {
					badge = m.t("[已安装", "[installed")
					if row.syncStatus != "" {
						badge += " · " + row.syncStatus
					}
					badge += "]"
				}
				line := fmt.Sprintf("%s%-24s %s", prefix, row.displayName, badge)
				if i == st.idx {
					body = append(body, s.Selected.Render(clip(line, w-4)))
				} else {
					body = append(body, clip(line, w-4))
				}
				if row.description != "" && i == st.idx {
					body = append(body, s.Muted.Render("  "+clip(clean(row.description), w-6)))
				}
			}
		}
		if m.notice != "" {
			body = append(body, "", s.Wait.Render(clip(clean(m.notice), w-4)))
		}
		return m.t("能力市场 (/market)", "Capability Market (/market)"),
			body,
			m.t("↑↓ 选择 · Enter 安装/更新 · g GitHub仓 · d 卸载 · m 自定义MCP · Esc 关闭", "↑↓ select · Enter install · g GitHub · d remove · m custom MCP · Esc close")
	}
}
