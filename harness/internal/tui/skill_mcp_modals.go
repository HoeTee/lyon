package tui

import (
	"cmp"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

type skillModalState struct {
	items []SkillItem
	idx   int
}

type mcpModalState struct {
	items []MCPServerItem
	idx   int
}

func nextSkillBindMode(current string) string {
	switch strings.ToUpper(strings.TrimSpace(current)) {
	case "ATTACHED":
		return "PINNED_ALWAYS"
	case "PINNED_ALWAYS":
		return "DISABLED"
	default:
		return "ATTACHED"
	}
}

func (m *AppModel) openSkillModal() tea.Cmd {
	sb, ok := m.backend.(SkillBackend)
	if !ok {
		return m.fallback("/skill")
	}
	m.modal = "skill"
	m.skillModal = skillModalState{}
	m.input.Blur()
	return m.refreshSkillModal(sb, false)
}

func (m *AppModel) refreshSkillModal(sb SkillBackend, preserveNotice bool) tea.Cmd {
	m.busy = true
	loadingMsg := m.t("正在加载技能列表…", "Loading skills…")
	if !preserveNotice {
		m.notice = loadingMsg
	}
	ctx, botID := m.ctx, m.BotID
	return func() tea.Msg {
		items, err := sb.ListSkills(ctx, botID)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if err != nil {
				m.notice = err.Error()
				return nil
			}
			m.skillModal.items = items
			if m.skillModal.idx >= len(items) {
				m.skillModal.idx = max(0, len(items)-1)
			}
			if !preserveNotice && m.notice == loadingMsg {
				m.notice = ""
			}
			return nil
		})
	}
}

func (m *AppModel) skillKey(k tea.KeyMsg) tea.Cmd {
	sb, ok := m.backend.(SkillBackend)
	if !ok {
		m.modal = ""
		return m.setFocus(FocusInput)
	}
	key := k.String()
	st := &m.skillModal
	switch key {
	case "esc":
		m.modal = ""
		return m.setFocus(FocusInput)
	case "up", "k":
		if len(st.items) > 0 {
			st.idx = (st.idx - 1 + len(st.items)) % len(st.items)
		}
		return nil
	case "down", "j":
		if len(st.items) > 0 {
			st.idx = (st.idx + 1) % len(st.items)
		}
		return nil
	case "enter", " ":
		if m.busy || len(st.items) == 0 || st.idx >= len(st.items) {
			return nil
		}
		item := st.items[st.idx]
		ctx := m.ctx
		if item.IsLocal {
			m.busy = true
			m.notice = m.t("正在导入本地技能 ", "Importing local skill ") + clean(item.Name) + "…"
			return func() tea.Msg {
				created, err := sb.CreateSkill(ctx, item.Name, item.Description, item.BodyMD)
				return result(func(m *AppModel) tea.Cmd {
					m.busy = false
					if err != nil {
						m.notice = err.Error()
						return nil
					}
					m.notice = m.t("✓ 已导入本地技能 ", "✓ Imported local skill ") + clean(cmp.Or(created.Name, item.Name))
					return m.refreshSkillModal(sb, true)
				})
			}
		}
		nextMode := nextSkillBindMode(item.BindMode)
		botID := m.BotID
		skillID := cmp.Or(item.SkillID, item.Slug, item.Name)
		m.busy = true
		m.notice = m.t("正在更新技能绑定…", "Updating skill binding…")
		return func() tea.Msg {
			err := sb.BindBotSkill(ctx, botID, skillID, nextMode)
			return result(func(m *AppModel) tea.Cmd {
				m.busy = false
				if err != nil {
					m.notice = err.Error()
					return nil
				}
				if st.idx < len(st.items) && cmp.Or(st.items[st.idx].SkillID, st.items[st.idx].Slug, st.items[st.idx].Name) == skillID {
					st.items[st.idx].BindMode = nextMode
				}
				m.notice = fmt.Sprintf("✓ %s -> %s", clean(item.Name), nextMode)
				return nil
			})
		}
	}
	return nil
}

func (m *AppModel) renderSkillBody(w int) (string, []string, string) {
	s := m.styles
	st := &m.skillModal
	title := m.t("技能管理 (/skill)", "Skills (/skill)")
	footer := m.t(
		"↑↓ 选择 · Enter/Space 切换绑定/导入 · /skill install <url> · /skill add <path> · /skill sync · Esc 关闭",
		"↑↓ select · Enter/Space bind/import · /skill install <url> · /skill add <path> · /skill sync · Esc close",
	)
	var body []string
	body = append(body, s.Muted.Render(m.t(
		"云端技能按 Enter/Space 循环切换绑定 (ATTACHED→PINNED_ALWAYS→DISABLED)；本地 SKILL.md 按 Enter 导入：",
		"Press Enter/Space on cloud skills to cycle binding (ATTACHED→PINNED_ALWAYS→DISABLED), or Enter on local SKILL.md to import:",
	)))
	if len(st.items) == 0 {
		if m.busy {
			body = append(body, "", s.Muted.Render(m.t("正在加载技能列表…", "Loading skills…")))
		} else {
			body = append(body, "", s.Muted.Render(m.t(
				"暂无已安装或本地发现的技能。可使用 /skill install <url> 或 /skill add <path> 安装。",
				"No installed or local skills found. Run /skill install <url> or /skill add <path>.",
			)))
		}
	} else {
		shownCloudHdr := false
		shownLocalHdr := false
		maxShow := 10
		start := max(0, st.idx-maxShow/2)
		end := min(len(st.items), start+maxShow)
		for i := start; i < end; i++ {
			it := st.items[i]
			if !it.IsLocal && !shownCloudHdr {
				shownCloudHdr = true
				body = append(body, "", s.Heading.Render(m.t("云端 / 已安装技能", "Cloud / Installed Skills")))
			}
			if it.IsLocal && !shownLocalHdr {
				shownLocalHdr = true
				body = append(body, "", s.Heading.Render(m.t("本地工作区发现 (按 Enter 导入)", "Local Workspace Skills (Enter to import)")))
			}
			badge := "[" + cmp.Or(strings.ToUpper(clean(it.BindMode)), "GLOBAL") + "]"
			if it.IsLocal {
				badge = "[LOCAL · " + cmp.Or(clean(it.LocalSource), "disk") + "]"
			}
			prefix := "  "
			if i == st.idx {
				prefix = "› "
			}
			line := fmt.Sprintf("%s%-22s %s", prefix, clip(clean(it.Name), 22), badge)
			if i == st.idx {
				body = append(body, s.Selected.Render(clip(line, max(12, w-4))))
				if it.Description != "" {
					body = append(body, s.Muted.Render("   "+clip(clean(it.Description), max(12, w-7))))
				}
			} else {
				body = append(body, clip(line, max(12, w-4)))
			}
		}
	}
	if m.notice != "" {
		body = append(body, "", s.Wait.Render(clip(clean(m.notice), max(12, w-4))))
	}
	return title, body, footer
}

func (m *AppModel) handleSkillSlash(fields []string, rawLine string) tea.Cmd {
	if len(fields) == 1 {
		return m.openSkillModal()
	}
	sb, ok := m.backend.(SkillBackend)
	if !ok {
		return m.fallback(rawLine)
	}
	sub := strings.ToLower(fields[1])
	ctx := m.ctx
	switch sub {
	case "install":
		if len(fields) < 3 {
			m.notice = m.t("用法: /skill install <url|github:owner/repo>", "Usage: /skill install <url|github:owner/repo>")
			return nil
		}
		target := strings.TrimSpace(fields[2])
		m.busy = true
		m.notice = m.t("正在安装技能 ", "Installing skill ") + target + "…"
		return func() tea.Msg {
			summary, err := sb.InstallSkillURL(ctx, target)
			return result(func(m *AppModel) tea.Cmd {
				m.busy = false
				if err != nil {
					// Surface exact backend error verbatim!
					m.notice = err.Error()
					m.main.append("notice", err.Error())
					return nil
				}
				msg := m.t("✓ 已安装技能: ", "✓ Installed skill: ") + summary
				m.notice = msg
				m.main.append("notice", msg)
				return nil
			})
		}
	case "add":
		if len(fields) < 3 {
			m.notice = m.t("用法: /skill add <path/to/SKILL.md>", "Usage: /skill add <path/to/SKILL.md>")
			return nil
		}
		idx := strings.Index(rawLine, fields[1])
		srcPath := strings.TrimSpace(fields[2])
		if idx >= 0 {
			if rest := strings.TrimSpace(rawLine[idx+len(fields[1]):]); rest != "" {
				srcPath = rest
			}
		}
		m.busy = true
		m.notice = m.t("正在上传本地技能 ", "Uploading local skill ") + srcPath + "…"
		return func() tea.Msg {
			sk, err := sb.AddLocalSkillFile(ctx, srcPath)
			return result(func(m *AppModel) tea.Cmd {
				m.busy = false
				if err != nil {
					m.notice = err.Error()
					m.main.append("notice", err.Error())
					return nil
				}
				msg := m.t("✓ 已导入技能: ", "✓ Imported skill: ") + clean(sk.Name)
				m.notice = msg
				m.main.append("notice", msg)
				return nil
			})
		}
	case "sync":
		m.busy = true
		m.notice = m.t("正在同步本地工作区技能…", "Syncing local workspace skills…")
		return func() tea.Msg {
			count, err := sb.SyncLocalSkills(ctx)
			return result(func(m *AppModel) tea.Cmd {
				m.busy = false
				if err != nil {
					m.notice = err.Error()
					m.main.append("notice", err.Error())
					return nil
				}
				msg := fmt.Sprintf(m.t("✓ 已同步 %d 个本地技能", "✓ Synced %d local skill(s)"), count)
				m.notice = msg
				m.main.append("notice", msg)
				return nil
			})
		}
	default:
		return m.fallback(rawLine)
	}
}

func (m *AppModel) openMCPModal() tea.Cmd {
	mb, ok := m.backend.(MCPBackend)
	if !ok {
		return m.fallback("/mcp")
	}
	m.modal = "mcp"
	m.mcpModal = mcpModalState{}
	m.input.Blur()
	return m.refreshMCPModal(mb, false)
}

func (m *AppModel) refreshMCPModal(mb MCPBackend, preserveNotice bool) tea.Cmd {
	m.busy = true
	loadingMsg := m.t("正在加载 MCP 服务器…", "Loading MCP servers…")
	if !preserveNotice {
		m.notice = loadingMsg
	}
	ctx := m.ctx
	return func() tea.Msg {
		items, err := mb.ListMCPServers(ctx)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if err != nil {
				m.notice = err.Error()
				return nil
			}
			m.mcpModal.items = items
			if m.mcpModal.idx >= len(items) {
				m.mcpModal.idx = max(0, len(items)-1)
			}
			if !preserveNotice && m.notice == loadingMsg {
				m.notice = ""
			}
			return nil
		})
	}
}

func (m *AppModel) mcpKey(k tea.KeyMsg) tea.Cmd {
	mb, ok := m.backend.(MCPBackend)
	if !ok {
		m.modal = ""
		return m.setFocus(FocusInput)
	}
	key := k.String()
	st := &m.mcpModal
	switch key {
	case "esc":
		m.modal = ""
		return m.setFocus(FocusInput)
	case "up", "k":
		if len(st.items) > 0 {
			st.idx = (st.idx - 1 + len(st.items)) % len(st.items)
		}
		return nil
	case "down", "j":
		if len(st.items) > 0 {
			st.idx = (st.idx + 1) % len(st.items)
		}
		return nil
	case "d", "delete":
		if m.busy || len(st.items) == 0 || st.idx >= len(st.items) {
			return nil
		}
		srv := st.items[st.idx]
		srvID := cmp.Or(srv.ServerID, srv.Name)
		m.busy = true
		m.notice = m.t("正在卸载 MCP 服务器 ", "Removing MCP server ") + clean(srv.Name) + "…"
		ctx := m.ctx
		return func() tea.Msg {
			err := mb.DeleteMCPServer(ctx, srvID)
			return result(func(m *AppModel) tea.Cmd {
				m.busy = false
				if err != nil {
					m.notice = err.Error()
					return nil
				}
				m.notice = m.t("✓ 已卸载 MCP 服务器 ", "✓ Removed MCP server ") + clean(srv.Name)
				return m.refreshMCPModal(mb, true)
			})
		}
	}
	return nil
}

func (m *AppModel) renderMCPBody(w int) (string, []string, string) {
	s := m.styles
	st := &m.mcpModal
	title := m.t("MCP 服务器 (/mcp)", "MCP Servers (/mcp)")
	footer := m.t(
		"↑↓ 选择 · d 卸载 · /mcp add <url> [name] · /mcp install <url> · Esc 关闭",
		"↑↓ select · d remove · /mcp add <url> [name] · /mcp install <url> · Esc close",
	)
	var body []string
	body = append(body, s.Muted.Render(m.t(
		"已连接的 MCP 服务器（按 d 卸载，或运行 /mcp add <url> [name] 接入）：",
		"Connected MCP servers (press d to remove, or run /mcp add <url> [name]):",
	)))
	if len(st.items) == 0 {
		if m.busy {
			body = append(body, "", s.Muted.Render(m.t("正在加载 MCP 服务器…", "Loading MCP servers…")))
		} else {
			body = append(body, "", s.Muted.Render(m.t(
				"暂无已连接的 MCP 服务器。使用 /mcp add <url> [name] 或 /mcp install <url> 接入。",
				"No MCP servers connected. Run /mcp add <url> [name] or /mcp install <url>.",
			)))
		}
	} else {
		body = append(body, "")
		maxShow := 10
		start := max(0, st.idx-maxShow/2)
		end := min(len(st.items), start+maxShow)
		for i := start; i < end; i++ {
			srv := st.items[i]
			prefix := "  "
			if i == st.idx {
				prefix = "› "
			}
			stLabel := cmp.Or(clean(srv.Status), "enabled")
			if !srv.Enabled && srv.Status == "" {
				stLabel = "disabled"
			}
			meta := strings.TrimSpace(cmp.Or(clean(srv.Transport), "HTTP") + " · " + stLabel)
			line := fmt.Sprintf("%s%-18s [%s]", prefix, clip(clean(srv.Name), 18), meta)
			if i == st.idx {
				body = append(body, s.Selected.Render(clip(line, max(12, w-4))))
				if srv.EndpointURL != "" {
					body = append(body, s.Muted.Render("   "+clip(clean(srv.EndpointURL), max(12, w-7))))
				}
			} else {
				body = append(body, clip(line, max(12, w-4)))
			}
		}
	}
	if m.notice != "" {
		body = append(body, "", s.Wait.Render(clip(clean(m.notice), max(12, w-4))))
	}
	return title, body, footer
}

func (m *AppModel) handleMCPSlash(fields []string, rawLine string) tea.Cmd {
	if len(fields) == 1 {
		return m.openMCPModal()
	}
	mb, ok := m.backend.(MCPBackend)
	if !ok {
		return m.fallback(rawLine)
	}
	sub := strings.ToLower(fields[1])
	ctx := m.ctx
	switch sub {
	case "add", "install":
		if len(fields) < 3 {
			m.notice = m.t("用法: /mcp "+sub+" <url> [name]", "Usage: /mcp "+sub+" <url> [name]")
			return nil
		}
		rawURL := strings.TrimSpace(fields[2])
		name := ""
		if len(fields) >= 4 {
			name = strings.TrimSpace(fields[3])
		}
		useSourceURL := sub == "install"
		m.busy = true
		m.notice = m.t("正在接入 MCP ", "Connecting MCP ") + cmp.Or(name, rawURL) + "…"
		return func() tea.Msg {
			installed, err := mb.InstallMCPURL(ctx, rawURL, name, useSourceURL)
			return result(func(m *AppModel) tea.Cmd {
				m.busy = false
				if err != nil {
					// Surface exact backend incompatibility/probe error verbatim!
					m.notice = err.Error()
					m.main.append("notice", err.Error())
					return nil
				}
				msg := m.t("✓ 已接入 MCP: ", "✓ Connected MCP: ") + installed
				m.notice = msg
				m.main.append("notice", msg)
				return nil
			})
		}
	case "rm", "delete", "remove":
		if len(fields) < 3 {
			m.notice = m.t("用法: /mcp rm <server_id>", "Usage: /mcp rm <server_id>")
			return nil
		}
		target := strings.TrimSpace(fields[2])
		m.busy = true
		return func() tea.Msg {
			err := mb.DeleteMCPServer(ctx, target)
			return result(func(m *AppModel) tea.Cmd {
				m.busy = false
				if err != nil {
					m.notice = err.Error()
					m.main.append("notice", err.Error())
					return nil
				}
				msg := m.t("✓ 已卸载 MCP: ", "✓ Removed MCP: ") + target
				m.notice = msg
				m.main.append("notice", msg)
				return nil
			})
		}
	default:
		return m.fallback(rawLine)
	}
}
