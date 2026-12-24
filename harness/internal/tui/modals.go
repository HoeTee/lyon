package tui

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	l "github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/king-ly01/lyon-harness/internal/i18n"
	"github.com/king-ly01/lyon-harness/internal/store"
)

func (m *AppModel) drawer() tea.Cmd {
	if m.modal == "drawer" || m.modal == "answer" {
		m.modal = ""
		return m.setFocus(FocusInput)
	}
	m.modal = "drawer"
	m.selected = 0
	m.input.Blur()
	return m.fetchInbox(false)
}

func (m *AppModel) openBotsDashboard() tea.Cmd {
	if m.modal == "bots_dashboard" {
		m.modal = ""
		return m.setFocus(FocusInput)
	}
	m.modal = "bots_dashboard"
	m.sideIndex = min(m.sideIndex, max(0, len(m.targets())-1))
	m.input.Blur()
	return tea.Batch(m.fetchBots(), dashTickCmd())
}

func (m *AppModel) activateDashboardItem() tea.Cmd {
	items := m.targets()
	if m.busy || m.sideIndex < 0 || m.sideIndex >= len(items) {
		return nil
	}
	item := items[m.sideIndex]
	m.modal = ""
	if item.newBot {
		return m.openNewBotModal()
	}
	if item.worker != nil {
		return m.openWorker(*item.worker)
	}
	m.leavePeek()
	m.setFocus(FocusInput)
	if item.bot != "" {
		if item.bot == m.BotID {
			delete(m.unreadDone, m.BotID)
			return nil
		}
		return m.fallback("/bot use " + item.bot)
	}
	if item.mode != "" {
		return m.workspace(item.mode)
	}
	return m.drawer()
}

func (m *AppModel) findBotByID(id string) *BotItem {
	for i := range m.Bots {
		if m.Bots[i].ID == id {
			return &m.Bots[i]
		}
	}
	return nil
}

func (m *AppModel) openNewBotModal() tea.Cmd {
	m.modal = "new_bot"
	m.newBotField = 0
	m.newBotSlug.Reset()
	m.newBotInstr.Reset()
	m.newBotInstr.Blur()
	m.input.Blur()
	return m.newBotSlug.Focus()
}

func (m *AppModel) createBot(slug, instructions string) tea.Cmd {
	if m.busy {
		return nil
	}
	slug = strings.TrimPrefix(strings.TrimSpace(slug), "@")
	if slug == "" {
		m.notice = "请输入 Bot 名称（例如 security）"
		return nil
	}
	m.busy = true
	m.notice = "正在创建 @" + slug + "…"
	ctx, b := m.ctx, m.backend
	return func() tea.Msg {
		bot, err := b.CreateBot(ctx, slug, instructions)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if err != nil {
				m.notice = "创建 Bot 失败: " + err.Error()
				return nil
			}
			m.modal = ""
			m.BotID = bot.ID
			m.Slug = bot.Slug
			m.notice = "已创建并切换到 @" + clean(bot.Slug)
			m.setFocus(FocusInput)
			return tea.Batch(m.fetchBots(), m.changeThread(bot.ThreadID))
		})
	}
}

func (m *AppModel) picker(title string, opts []PickerOption) {
	m.modal = title
	m.options = opts
	m.selected = 0
	m.input.Blur()
}

func (m *AppModel) botPickerOptions() []PickerOption {
	opts := make([]PickerOption, 0, len(m.Bots)+1)
	opts = append(opts, PickerOption{
		Label: m.t("+ 新建 Bot (Ctrl+N)", "+ New Bot (Ctrl+N)"),
		Value: "__new__",
	})
	for _, bot := range m.Bots {
		name := botDisplayName(bot.Slug, bot.IsPrimary)
		snippet := strings.TrimSpace(clean(bot.ThreadPreview))
		if snippet == "" {
			st := strings.TrimSpace(clean(bot.ProgressSummary))
			if st != "" && !strings.EqualFold(st, "idle") {
				snippet = st
			}
		}
		if snippet == "" {
			snippet = strings.TrimSpace(clean(bot.Instructions))
		}
		if snippet == "" {
			snippet = m.t("(空对话)", "(empty thread)")
		}
		statusTag := ""
		switch strings.ToUpper(clean(bot.Status)) {
		case "RUNNING", "WORKING", "QUEUED":
			statusTag = " [working]"
		case "FAILED", "CANCELLED", "CANCELED", "TIMED_OUT":
			statusTag = " [failed]"
		}
		label := fmt.Sprintf("%-18s%s  ·  %s", clip(name, 18), statusTag, clip(snippet, 44))
		opts = append(opts, PickerOption{Label: label, Value: bot.ID})
	}
	return opts
}

func (m *AppModel) openModelPicker() tea.Cmd {
	ctx, b := m.ctx, m.backend
	m.picker("/model", nil)
	return func() tea.Msg {
		o, err := b.ListModels(ctx)
		return result(func(m *AppModel) tea.Cmd {
			if m.modal == "/model" {
				if err != nil {
					m.notice = err.Error()
					m.modal = ""
					m.setFocus(FocusInput)
				} else {
					m.picker("/model", o)
				}
			}
			return nil
		})
	}
}

func (m *AppModel) startNewSession() tea.Cmd {
	if m.busy {
		return nil
	}
	sb, ok := m.backend.(SessionBackend)
	if !ok {
		return m.fallback("/new")
	}
	m.busy = true
	m.notice = "正在创建干净新会话…"
	ctx := m.ctx
	return func() tea.Msg {
		sess, err := sb.CreateNewSession(ctx)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if err != nil {
				m.notice = "创建新会话失败: " + err.Error()
				return nil
			}
			m.leavePeek()
			if m.main != nil && m.main.cancel != nil {
				m.main.cancel()
			}
			if m.main != nil && m.main.id != "" {
				delete(m.threadAutoApprove, m.main.id)
			}
			delete(m.threadAutoApprove, sess.ThreadID)
			m.AutoApprove = false
			m.Session = sess
			m.main = &thread{id: sess.ThreadID}
			m.turnRunning = false
			m.turnWaiting = false
			m.turnWaitReason = ""
			m.cancelPending = false
			m.synthesizing = false
			m.synthStarted = time.Time{}
			m.turnStarted = time.Time{}
			m.dispatchedBots = nil
			m.usage = store.UsageSnapshot{}
			m.followBottom = true
			m.modal = ""
			m.syncInputPlaceholder()
			m.setFocus(FocusInput)
			m.notice = m.t("已开启新会话", "Started a new session")
			return tea.Batch(m.fetchBots(), m.fetchInbox(false), m.stream(m.main, false))
		})
	}
}

func shortSessionTime(ts string) string {
	ts = strings.TrimSpace(ts)
	// Strip leading "YYYY-" from "2006-01-02 15:04" to save horizontal space.
	if len(ts) == 16 && ts[4] == '-' && ts[7] == '-' && ts[10] == ' ' {
		return ts[5:]
	}
	return clip(ts, 14)
}

func shortSessionID(id string) string {
	id = clean(id)
	if len(id) <= 12 {
		return id
	}
	return clip(id, 12)
}

func (m *AppModel) openResumeModal() tea.Cmd {
	sb, ok := m.backend.(SessionBackend)
	if !ok {
		return m.fallback("/resume")
	}
	ctx := m.ctx
	m.picker("/resume", nil)
	return func() tea.Msg {
		sessions, err := sb.ListSessions(ctx)
		return result(func(m *AppModel) tea.Cmd {
			if m.modal == "/resume" {
				if err != nil {
					m.notice = m.t("加载历史会话失败: ", "Failed to load sessions: ") + err.Error()
					m.modal = ""
					m.setFocus(FocusInput)
					return nil
				}
				opts := make([]PickerOption, 0, len(sessions))
				for _, s := range sessions {
					preview := strings.TrimSpace(clean(s.Preview))
					if preview == "" {
						preview = m.t("(空会话)", "(empty session)")
					} else {
						preview = clip(preview, 28)
					}
					ts := shortSessionTime(s.CreatedAt)
					sid := shortSessionID(s.SessionID)
					var label string
					if ts != "" {
						label = fmt.Sprintf("%s  ·  %s  (%s)", preview, ts, sid)
					} else {
						label = fmt.Sprintf("%s  (%s)", preview, sid)
					}
					opts = append(opts, PickerOption{Label: label, Value: s.SessionID})
				}
				m.picker("/resume", opts)
			}
			return nil
		})
	}
}

func (m *AppModel) resumeSession(sessionID string) tea.Cmd {
	if m.busy {
		return nil
	}
	sb, ok := m.backend.(SessionBackend)
	if !ok {
		return m.fallback("/resume " + sessionID)
	}
	m.busy = true
	m.notice = "正在恢复会话 " + clean(sessionID) + "…"
	ctx := m.ctx
	return func() tea.Msg {
		sess, err := sb.ResumeSession(ctx, sessionID)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if err != nil {
				m.notice = "恢复会话失败: " + err.Error()
				return nil
			}
			m.leavePeek()
			if m.main != nil && m.main.id != "" {
				delete(m.threadAutoApprove, m.main.id)
			}
			delete(m.threadAutoApprove, sess.ThreadID)
			m.AutoApprove = false
			m.Session = sess
			m.modal = ""
			m.setFocus(FocusInput)
			m.notice = "已恢复会话 " + clean(sessionID)
			if m.main != nil && m.main.cancel != nil {
				m.main.cancel()
			}
			m.main = &thread{id: sess.ThreadID}
			m.turnRunning = false
			m.turnWaiting = false
			m.turnWaitReason = ""
			m.cancelPending = false
			m.synthesizing = false
			m.synthStarted = time.Time{}
			m.turnStarted = time.Time{}
			m.dispatchedBots = nil
			m.usage = store.UsageSnapshot{}
			m.followBottom = true
			m.syncInputPlaceholder()
			return tea.Batch(m.fetchBots(), m.fetchInbox(false), m.stream(m.main, true))
		})
	}
}

func (m *AppModel) submitReview(line string) tea.Cmd {
	if m.busy {
		return nil
	}
	m.busy = true
	m.turnRunning = true
	m.turnStarted = time.Now()
	m.notice = "正在启动只读代码审查…"
	t := m.main
	ctx, b := m.ctx, m.backend
	return func() tea.Msg {
		out, quit, err := b.RunSlashFallback(ctx, line)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if t != m.main {
				return nil
			}
			if err != nil {
				m.turnRunning = false
				m.turnStarted = time.Time{}
				m.notice = err.Error()
				return nil
			}
			if quit {
				return tea.Quit
			}
			trimmed := strings.TrimSpace(out)
			if strings.HasPrefix(trimmed, "Review started:") {
				tid := strings.TrimSpace(strings.TrimPrefix(trimmed, "Review started:"))
				if tid != "" && t.lastFinished != tid {
					t.turn = tid
				}
			}
			if trimmed != "" {
				m.main.append("notice", trimmed)
			}
			return nil
		})
	}
}

func (m *AppModel) slash(line string) tea.Cmd {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return nil
	}
	name := strings.ToLower(fields[0])
	ctx, b := m.ctx, m.backend

	// Commands intercepted regardless of argument count (P0 #1: /inbox & /drawer NEVER fall through).
	switch name {
	case "/inbox", "/drawer":
		return m.drawer()
	case "/copy":
		m.copyLastReply()
		return nil
	case "/connect":
		return m.openConnectModal()
	case "/new":
		return m.startNewSession()
	case "/clear":
		// Clear viewport ONLY while preserving active session & thread (lyon-business alignment).
		if m.main != nil {
			m.main.rows = nil
			m.main.liveTools = nil
		}
		m.followBottom = true
		return nil
	case "/review":
		return m.submitReview(line)
	case "/permissions", "/perm", "/yolo", "/auto-approve", "/skip-permissions":
		arg := ""
		if len(fields) > 1 {
			arg = fields[1]
		}
		return m.toggleAutoApprove(arg)
	case "/settings", "/config":
		if len(fields) == 1 {
			return m.openSettingsModal()
		}
		return m.applySettingsArgs(fields[1:])
	case "/resume":
		if len(fields) == 1 {
			return m.openResumeModal()
		}
		return m.resumeSession(fields[1])
	case "/skill", "/skills":
		return m.handleSkillSlash(fields, line)
	case "/mcp", "/mcps":
		return m.handleMCPSlash(fields, line)
	}

	if len(fields) == 1 {
		var opts []PickerOption
		switch name {
		case "/market", "/plugin", "/plugins":
			return m.openMarketModal()
		case "/model", "/models":
			return m.openModelPicker()
		case "/bot", "/bots", "/agents":
			name = "/bot"
			opts = m.botPickerOptions()
			m.picker(name, opts)
			return m.fetchBots()
		case "/lang", "/language":
			name = "/lang"
			for _, lang := range i18n.AllLanguages() {
				opts = append(opts, PickerOption{lang.NativeName + " · " + lang.Code, lang.Code})
			}
		case "/workspace", "/ws":
			name = "/workspace"
			opts = []PickerOption{
				{Label: "模式 · 自动路由 (Auto)", Value: "AUTO"},
				{Label: "模式 · 本地工作区 (Local)", Value: "LOCAL"},
				{Label: "模式 · 云端电脑 (Cloud)", Value: "CLOUD"},
				{Label: "动作 · 唤醒云端电脑", Value: "WAKE_CLOUD"},
				{Label: "动作 · 挂载本地目录", Value: "ATTACH_LOCAL"},
			}
		case "/local":
			return m.workspace("LOCAL")
		case "/cloud":
			return m.workspace("CLOUD")
		case "/theme", "/density", "/effort":
			for _, v := range strings.Fields(map[string]string{"/theme": "edge sigil", "/density": "rich compact plain", "/effort": "none low medium high"}[name]) {
				opts = append(opts, PickerOption{v, v})
			}
		default:
			return m.fallback(line)
		}
		m.picker(name, opts)
		return nil
	}
	if name == "/workspace" || name == "/ws" {
		return m.workspace(strings.ToUpper(strings.ReplaceAll(fields[1], "-", "_")))
	}
	if name == "/model" || name == "/models" {
		sub := strings.ToLower(fields[1])
		switch sub {
		case "list":
			return m.fallback("/model list")
		case "default":
			if len(fields) < 3 {
				m.notice = "用法: /model default <model_id>"
				return nil
			}
			target := fields[2]
			if pb, ok := b.(PlatformBackend); ok {
				m.busy = true
				return func() tea.Msg {
					err := pb.SetDefaultModel(ctx, target)
					return result(func(m *AppModel) tea.Cmd {
						m.busy = false
						if err != nil {
							m.notice = "设置默认失败: " + err.Error()
						} else {
							m.Model = target
							m.notice = "已设默认模型为 " + target
						}
						return nil
					})
				}
			}
			return m.fallback("/model default " + target)
		case "rm", "delete":
			if len(fields) < 3 {
				m.notice = "用法: /model rm <model_id>"
				return nil
			}
			target := fields[2]
			if pb, ok := b.(PlatformBackend); ok {
				m.busy = true
				return func() tea.Msg {
					err := pb.DeleteModel(ctx, target)
					return result(func(m *AppModel) tea.Cmd {
						m.busy = false
						if err != nil {
							m.notice = "删除失败: " + err.Error()
						} else {
							m.notice = "已删除模型 " + target
						}
						return nil
					})
				}
			}
			return m.fallback("/model rm " + target)
		}
		id := cmp.Or(m.modelTargetBotID, m.BotID)
		m.modelTargetBotID = ""
		v := fields[1]
		m.busy = true
		return func() tea.Msg {
			err := b.SwitchModel(ctx, id, v)
			return result(func(m *AppModel) tea.Cmd {
				m.busy = false
				if err != nil {
					m.notice = err.Error()
				} else {
					if id == m.BotID {
						m.Model = v
					}
					for i := range m.Bots {
						if m.Bots[i].ID == id {
							m.Bots[i].Model = v
						}
					}
					m.notice = "已切换模型为 " + v
				}
				return nil
			})
		}
	}
	return m.fallback(line)
}

func (m *AppModel) workspace(mode string) tea.Cmd {
	if m.busy {
		return nil
	}
	m.busy = true
	ctx, b := m.ctx, m.backend
	return func() tea.Msg {
		ws, err := b.SwitchWorkspaceMode(ctx, mode)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if err != nil {
				m.notice = err.Error()
				return nil
			}
			m.Workspace = ws
			if mode == "WAKE_CLOUD" {
				m.notice = "云端电脑已唤醒（当前模式保持 " + clean(ws.Mode) + "）"
			} else {
				m.notice = "Workspace 模式已切换为 " + clean(ws.Mode)
			}
			return m.changeThread(ws.ThreadID)
		})
	}
}

func (m *AppModel) changeThread(id string) tea.Cmd {
	if id == "" || id == m.main.id {
		return nil
	}
	m.leavePeek()
	if m.main.cancel != nil {
		m.main.cancel()
	}
	// Thread-scoped YOLO: auto-clear on thread switch.
	if m.main != nil && m.main.id != "" {
		delete(m.threadAutoApprove, m.main.id)
	}
	delete(m.threadAutoApprove, id)
	m.AutoApprove = false
	m.ThreadID = id
	m.main = &thread{id: id}
	m.turnRunning = false
	m.turnWaiting = false
	m.turnWaitReason = ""
	m.synthesizing = false
	m.synthStarted = time.Time{}
	m.turnStarted = time.Time{}
	m.usage = store.UsageSnapshot{}
	m.cancelPending = false
	m.followBottom = true
	delete(m.unreadDone, m.BotID)
	m.syncInputPlaceholder()
	return m.stream(m.main, true)
}

// toggleAutoApprove toggles (or explicitly sets "on"/"off") thread-scoped skip-permissions mode
// for the current thread (m.main.id) ONLY.
// Strictly follows lyon-v1-protocol Rule 4: ONLY auto-resolves non-catastrophic APPROVAL items
// (it.AutoAllowed && it.Kind == "APPROVAL" && it.ThreadID == m.main.id); NEVER auto-resolves
// BOT_CREATE_PROPOSAL, ROUTINE_CREATE_PROPOSAL, MCP_TRUST, QUESTION, or UNKNOWN_RECONCILE.
func (m *AppModel) toggleAutoApprove(arg string) tea.Cmd {
	if m.threadAutoApprove == nil {
		m.threadAutoApprove = map[string]bool{}
	}
	tid := ""
	if m.main != nil {
		tid = m.main.id
	}
	next := !m.isAutoApproveActive()
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "on", "true", "1", "enable":
		next = true
	case "off", "false", "0", "disable":
		next = false
	}
	m.AutoApprove = next
	if tid != "" {
		if next {
			m.threadAutoApprove[tid] = true
		} else {
			delete(m.threadAutoApprove, tid)
		}
	}
	if next {
		m.notice = "⚡ 已为当前线程开启自动放行 (仅放行当前线程非灾难性 APPROVAL，提案/提问仍需确认)"
		if m.resolving == "" && m.main != nil {
			for _, it := range m.Inbox {
				if it.ThreadID == m.main.id && it.AutoAllowed && it.Kind == "APPROVAL" {
					if m.modal == "drawer" {
						m.modal = ""
					}
					return m.resolve(it, "ALLOW_ONCE", "")
				}
			}
		}
		return nil
	}
	m.notice = "已关闭当前线程自动放行（敏感命令将恢复手动确认）"
	return nil
}

func (m *AppModel) fallback(line string) tea.Cmd {
	if m.busy {
		return nil
	}
	m.busy = true
	ctx, b := m.ctx, m.backend
	return func() tea.Msg {
		out, quit, err := b.RunSlashFallback(ctx, line)
		var state *Session
		if provider, ok := b.(interface{ Session() Session }); ok {
			s := provider.Session()
			state = &s
		}
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			// P0 #4: Check err != nil BEFORE quit so /logout errors are never swallowed!
			if err != nil {
				m.notice = err.Error()
				return nil
			}
			if quit {
				if trimmed := strings.TrimSpace(out); trimmed != "" {
					m.exitMessage = trimmed
					m.notice = trimmed
					m.main.append("notice", trimmed)
				}
				return tea.Quit
			}
			var cmds []tea.Cmd
			fields := strings.Fields(line)
			if state != nil {
				m.Session = *state
				delete(m.unreadDone, m.BotID)
				// P0 #6: Always format placeholder with activeBotLabel() (Lyon Bruv for primary), never "@main".
				m.syncInputPlaceholder()
				cmds = append(cmds, m.changeThread(state.ThreadID))
			}
			if len(fields) > 0 {
				switch strings.ToLower(fields[0]) {
				case "/theme":
					if len(fields) > 1 {
						m.Theme = fields[1]
					}
					m.styles = NewStyles(m.Theme)
				case "/density":
					if len(fields) > 1 {
						m.Density = fields[1]
					}
				case "/lang", "/language":
					if len(fields) > 1 {
						m.Lang = i18n.NormalizeLang(fields[1])
						m.syncInputPlaceholder()
					}
				case "/effort":
					if len(fields) > 1 {
						m.Effort = fields[1]
					}
				case "/thinking", "/think":
					if state != nil {
						m.ShowThinking = state.ShowThinking
					} else if len(fields) > 1 {
						m.ShowThinking = strings.EqualFold(fields[1], "on") || strings.EqualFold(fields[1], "true") || fields[1] == "1"
					} else {
						m.ShowThinking = !m.ShowThinking
					}
				case "/bot", "/bots", "/agents":
					cmds = append(cmds, m.fetchBots())
				case "/inbox", "/drawer":
					cmds = append(cmds, m.fetchInbox(false))
				}
			}
			if out != "" {
				trimmed := strings.TrimSpace(out)
				m.main.append("notice", trimmed)
			}
			return tea.Batch(cmds...)
		})
	}
}

func (m *AppModel) modalKey(k tea.KeyMsg) tea.Cmd {
	if m.modal == "connect" {
		return m.connectKey(k)
	}
	if m.modal == "market" {
		return m.marketKey(k)
	}
	if m.modal == "settings" {
		return m.settingsKey(k)
	}
	if m.modal == "skill" {
		return m.skillKey(k)
	}
	if m.modal == "mcp" {
		return m.mcpKey(k)
	}
	key := k.String()
	if key == "esc" || (key == "tab" && m.modal == "drawer") || (key == "ctrl+b" && m.modal == "bots_dashboard") {
		m.modal = ""
		m.modelTargetBotID = ""
		return m.setFocus(FocusInput)
	}
	if m.modal == "bots_dashboard" {
		items := m.targets()
		switch key {
		case "up", "k":
			if len(items) > 0 {
				m.sideIndex = (m.sideIndex - 1 + len(items)) % len(items)
			}
			return nil
		case "down", "j":
			if len(items) > 0 {
				m.sideIndex = (m.sideIndex + 1) % len(items)
			}
			return nil
		case "enter":
			return m.activateDashboardItem()
		case "n":
			return m.openNewBotModal()
		case "r":
			m.notice = "正在刷新 Bot 状态…"
			return m.fetchBots()
		case "w":
			next := map[string]string{"AUTO": "LOCAL", "LOCAL": "CLOUD", "CLOUD": "AUTO"}[m.Workspace.Mode]
			if next == "" {
				next = "AUTO"
			}
			return m.workspace(next)
		case "d", "delete":
			if m.sideIndex >= 0 && m.sideIndex < len(items) && items[m.sideIndex].bot != "" {
				bt := m.findBotByID(items[m.sideIndex].bot)
				if bt == nil {
					return nil
				}
				if bt.IsPrimary || strings.EqualFold(clean(bt.Slug), "main") {
					m.notice = m.t("主 Bot (Lyon Bruv) 不能删除", "Primary Bot (Lyon Bruv) cannot be deleted")
					return nil
				}
				m.notice = "正在移除 @" + clean(bt.Slug) + "…"
				return m.fallback("/bot rm " + bt.Slug)
			}
			return nil
		case "p":
			if m.sideIndex >= 0 && m.sideIndex < len(items) && items[m.sideIndex].bot != "" {
				bt := m.findBotByID(items[m.sideIndex].bot)
				if bt != nil {
					m.notice = "正在设 @" + clean(bt.Slug) + " 为主 Bot…"
					return m.fallback("/bot primary " + bt.Slug)
				}
			}
			return nil
		case "m":
			if m.sideIndex >= 0 && m.sideIndex < len(items) && items[m.sideIndex].bot != "" {
				m.modelTargetBotID = items[m.sideIndex].bot
			} else {
				m.modelTargetBotID = m.BotID
			}
			return m.slash("/model")
		}
		return nil
	}
	if m.modal == "new_bot" {
		switch key {
		case "tab", "shift+tab", "down", "up":
			if m.newBotField == 0 {
				m.newBotField = 1
				m.newBotSlug.Blur()
				return m.newBotInstr.Focus()
			}
			m.newBotField = 0
			m.newBotInstr.Blur()
			return m.newBotSlug.Focus()
		case "enter":
			slug := strings.TrimSpace(m.newBotSlug.Value())
			if slug == "" {
				m.notice = "请输入 Bot 名称（例如 security）"
				return nil
			}
			return m.createBot(slug, m.newBotInstr.Value())
		}
		var cmd tea.Cmd
		if m.newBotField == 0 {
			m.newBotSlug, cmd = m.newBotSlug.Update(k)
		} else {
			m.newBotInstr, cmd = m.newBotInstr.Update(k)
		}
		return cmd
	}
	if m.modal == "answer" {
		if key == "enter" {
			v := strings.TrimSpace(m.answer.Value())
			if v != "" && m.selected < len(m.Inbox) {
				return m.resolve(m.Inbox[m.selected], "ANSWER", v)
			}
			return nil
		}
		var cmd tea.Cmd
		m.answer, cmd = m.answer.Update(k)
		return cmd
	}
	// P0 #3: Allow 'c' to open /connect inside /model modal even when 0 models exist!
	if m.modal == "/model" && key == "c" {
		m.modelTargetBotID = ""
		return m.openConnectModal()
	}
	n := len(m.options)
	if m.modal == "drawer" {
		n = len(m.Inbox)
	}
	if n == 0 {
		return nil
	}
	switch key {
	case "up":
		m.selected = (m.selected + n - 1) % n
		return nil
	case "down":
		m.selected = (m.selected + 1) % n
		return nil
	}
	if m.modal != "drawer" {
		if m.modal == "/model" {
			switch key {
			case "c":
				return m.openConnectModal()
			case "s":
				if pb, ok := m.backend.(PlatformBackend); ok && m.selected < len(m.options) {
					val := m.options[m.selected].Value
					ctx := m.ctx
					return func() tea.Msg {
						err := pb.SetDefaultModel(ctx, val)
						return result(func(m *AppModel) tea.Cmd {
							if err != nil {
								m.notice = "设置默认失败: " + err.Error()
							} else {
								m.Model = val
								m.notice = "已设默认模型为 " + val
							}
							return nil
						})
					}
				}
				return nil
			case "d", "delete":
				if pb, ok := m.backend.(PlatformBackend); ok && m.selected < len(m.options) {
					val := m.options[m.selected].Value
					ctx := m.ctx
					return func() tea.Msg {
						err := pb.DeleteModel(ctx, val)
						return result(func(m *AppModel) tea.Cmd {
							if err != nil {
								m.notice = "删除失败: " + err.Error()
								return nil
							}
							m.notice = "已删除模型 " + val
							m.modal = ""
							return m.slash("/model")
						})
					}
				}
				return nil
			}
		}
		if key != "enter" {
			return nil
		}
		cmd, v := m.modal, m.options[m.selected].Value
		m.modal = ""
		m.setFocus(FocusInput)
		if cmd == "/bot" && v == "__new__" {
			return m.openNewBotModal()
		}
		if cmd == "/bot" {
			cmd = "/bot use"
		}
		return m.slash(cmd + " " + v)
	}
	it := m.Inbox[m.selected]
	if m.resolving != "" {
		return nil
	}
	if it.Kind == "UNKNOWN_RECONCILE" {
		switch key {
		case "1":
			return m.reconcileUnknown(it, "MARK_FAILED", "owner marked unknown step as failed via TUI")
		case "2":
			return m.reconcileUnknown(it, "MARK_COMPLETED", "owner marked unknown step as completed via TUI")
		}
		return nil
	}
	if it.Kind == "QUESTION" || it.Kind == "BOT_ESCALATION" {
		opts := parse(it.PayloadJSON).list("options")
		for i, v := range opts {
			if key == fmt.Sprint(i+1) {
				return m.resolve(it, "ANSWER", fmt.Sprint(v))
			}
		}
		if key == "a" || key == "enter" {
			m.modal = "answer"
			m.answer.Reset()
			return m.answer.Focus()
		}
		return nil
	}
	decision := map[string]string{"APPROVAL": "ALLOW_ONCE", "MCP_TRUST": "TRUST", "BOT_CREATE_PROPOSAL": "APPROVE", "ROUTINE_CREATE_PROPOSAL": "CONFIRM"}[it.Kind]
	if decision == "" {
		return nil
	}
	switch key {
	case "a", "enter":
	case "s":
		if it.Kind != "APPROVAL" {
			return nil
		}
		decision = "ALWAYS_ALLOW_IN_SESSION"
	case "d":
		decision = "DENY"
		if it.Kind == "MCP_TRUST" {
			decision = "REJECT"
		}
	default:
		return nil
	}
	return m.resolve(it, decision, "")
}

func (m *AppModel) resolve(it InboxItem, decision, comment string) tea.Cmd {
	if m.resolving != "" {
		return nil
	}
	m.resolving = it.ItemID
	ctx, b := m.ctx, m.backend
	sha := parse(it.PayloadJSON).str("config_sha256", "config_sha")
	return func() tea.Msg {
		err := b.ResolveInbox(ctx, it.ItemID, decision, comment, sha)
		return result(func(m *AppModel) tea.Cmd {
			m.resolving = ""
			if err != nil {
				m.notice = err.Error()
				return nil
			}
			if m.modal == "drawer" || m.modal == "answer" {
				m.modal = ""
				m.setFocus(FocusInput)
			}
			m.notice = "Resolved · " + decision
			return tea.Batch(m.fetchInbox(true), m.fetchBots())
		})
	}
}

func (m *AppModel) reconcileUnknown(it InboxItem, decision, reason string) tea.Cmd {
	if m.resolving != "" {
		return nil
	}
	p := parse(it.PayloadJSON)
	stepID := p.str("step_id", "tool_step_id", "id")
	threadID := cmp.Or(it.ThreadID, p.str("thread_id"))
	if threadID == "" && m.main != nil {
		threadID = m.main.id
	}
	if stepID == "" || threadID == "" {
		m.notice = m.t("无法自救：缺少 thread_id 或 step_id", "Cannot reconcile: missing thread_id or step_id")
		return nil
	}
	m.resolving = it.ItemID
	ctx, b := m.ctx, m.backend
	return func() tea.Msg {
		err := b.ReconcileStep(ctx, threadID, stepID, decision, reason)
		return result(func(m *AppModel) tea.Cmd {
			m.resolving = ""
			if err != nil {
				m.notice = err.Error()
				return nil
			}
			m.turnWaiting = false
			m.turnWaitReason = ""
			if m.modal == "drawer" || m.modal == "answer" {
				m.modal = ""
				m.setFocus(FocusInput)
			}
			m.notice = m.t("✓ 已处理未知步骤 · ", "✓ Reconciled step · ") + decision
			return tea.Batch(m.fetchInbox(true), m.fetchBots())
		})
	}
}

func (m *AppModel) inboxDetails(it InboxItem) (string, string) {
	p := parse(it.PayloadJSON)
	args := parse([]byte(p.raw("args", "arguments")))
	var details []string
	keys := "slug instructions role_prompt cron_expr timezone prompt command question step_id tool_name tool reason config_sha256 config_sha"
	for _, k := range strings.Fields(keys) {
		if v := cmp.Or(p.str(k), args.str(k)); v != "" {
			details = append(details, k+": "+clean(v))
		}
	}
	for i, opt := range p.list("options") {
		details = append(details, fmt.Sprintf("%d · %s", i+1, clean(fmt.Sprint(opt))))
	}
	hints := m.t("a/Enter 确认 · d 拒绝", "a/Enter Confirm · d Deny")
	switch it.Kind {
	case "APPROVAL":
		hints = m.t("a/Enter 允许 · s 本会话放行 · d 拒绝", "a/Enter Allow · s Session · d Deny")
	case "QUESTION", "BOT_ESCALATION":
		hints = m.t("1–9 选择 · Enter 自定义回答", "1–9 Choose · Enter Write answer")
	case "UNKNOWN_RECONCILE":
		details = append(details,
			"",
			m.t("[1] 标记为失败并继续 (MARK_FAILED)", "[1] Mark as Failed & Continue (MARK_FAILED)"),
			m.t("[2] 标记为已完成 (MARK_COMPLETED)", "[2] Mark as Completed (MARK_COMPLETED)"),
		)
		hints = m.t("1 标记失败继续 · 2 标记已完成", "1 Mark Failed · 2 Mark Completed")
	}
	return strings.Join(details, "\n"), hints
}

func (m *AppModel) inlineModalView(avail int) string {
	w := max(20, min(68, avail-4))
	s := m.styles
	body := []string{}
	title := m.modal
	footer := m.t("↑↓ 选择 · Enter 确认 · Esc 关闭", "↑↓ select · Enter confirm · Esc close")
	if title == "connect" {
		title, body, footer = m.renderConnectBody(w)
	} else if title == "market" {
		title, body, footer = m.renderMarketBody(w)
	} else if title == "settings" {
		title, body, footer = m.renderSettingsBody(w)
	} else if title == "skill" {
		title, body, footer = m.renderSkillBody(w)
	} else if title == "mcp" {
		title, body, footer = m.renderMCPBody(w)
	} else if title == "new_bot" {
		title = m.t("+ 新建独立 Bot", "+ New Bot")
		m.newBotSlug.Width = max(10, w-12)
		m.newBotInstr.Width = max(10, w-12)
		body = append(body,
			s.Muted.Render(m.t(
				"每个 Bot 拥有独立线程与记忆，创建后将常驻左侧栏并自动切换进入：",
				"Each Bot has its own thread and memory. Created bots appear in the sidebar:",
			)),
			"",
			m.newBotSlug.View(),
			m.newBotInstr.View(),
		)
		if m.notice != "" {
			body = append(body, "", s.Wait.Render(clip(clean(m.notice), w-4)))
		}
		footer = m.t("Tab 切换输入框 · Enter 创建 · Esc 取消", "Tab switch field · Enter create · Esc cancel")
	} else if title == "drawer" || title == "answer" {
		title = "NEEDS YOU"
		footer = m.t("↑↓ 切换 · Esc 关闭", "↑↓ switch · Esc close")
		if len(m.Inbox) == 0 {
			body = append(body, m.t("暂无待办事项", "No pending items"))
		} else {
			it := m.Inbox[m.selected]
			title += fmt.Sprintf("  %d/%d · %s", m.selected+1, len(m.Inbox), clean(it.Kind))
			details, hints := m.inboxDetails(it)
			body = append(body, clean(it.Title))
			if details != "" {
				body = append(body, details)
			}
			if m.modal == "answer" {
				m.answer.Width = max(10, w-6)
				body = append(body, m.answer.View())
				hints = m.t("Enter 发送回答", "Enter submit answer")
			}
			footer = hints + " · " + footer
		}
		if m.notice != "" {
			body = append(body, s.Wait.Render(clip(clean(m.notice), w-4)))
		}
	} else {
		start := max(0, m.selected-5)
		for i := start; i < min(len(m.options), start+8); i++ {
			row := clip(clean(m.options[i].Label), max(10, w-6))
			if i == m.selected {
				row = s.Selected.Render("› " + row)
			} else {
				row = "  " + row
			}
			body = append(body, row)
		}
		if len(body) == 0 {
			if title == "/resume" {
				body = append(body, m.t("暂无历史会话（按 Esc 关闭，或运行 /new 创建新会话）", "No previous sessions (press Esc to close, or run /new)"))
			} else {
				body = append(body, m.t("暂无可选项", "No options available"))
			}
		}
		if title == "/model" {
			title = m.t("选择模型 (/model)", "Select Model (/model)")
			footer = m.t("↑↓ 选择 · Enter 切换 · c 接入供应商 · s 设默认 · d 删除 · Esc 关闭", "↑↓ select · Enter switch · c connect · s default · d delete · Esc close")
		} else if title == "/resume" {
			title = m.t("恢复历史会话 (/resume)", "Resume Session (/resume)")
			footer = m.t("↑↓ 选择会话 · Enter 恢复会话 · Esc 关闭", "↑↓ select session · Enter resume · Esc close")
		}
	}
	text := ansi.Hardwrap(strings.Join(body, "\n"), max(12, w-4), true)
	return s.Card.Width(w).Render(s.Heading.Render(title) + "\n\n" + text + "\n\n" + s.Muted.Render(footer))
}

func (m *AppModel) renderBotsDashboard() string {
	s := m.styles
	w := max(36, min(92, m.width-4))
	innerW := max(28, w-4)
	items := m.targets()
	if m.sideIndex >= len(items) {
		m.sideIndex = max(0, len(items)-1)
	}

	title := fmt.Sprintf("BOT 指挥台  ·  %d 个 Bot  ·  Workspace: %s  ·  待办: %d",
		len(m.Bots), clean(m.Workspace.Mode), len(m.Inbox))

	var body []string
	// Track each selectable item's relative line index inside body for exact mouse clicking
	bodyRowToIdx := map[int]int{}
	maxRows := max(6, min(len(items), m.height-14))
	start := 0
	if m.sideIndex >= maxRows {
		start = m.sideIndex - maxRows + 1
	}
	end := min(len(items), start+maxRows)

	for i := start; i < end; i++ {
		it := items[i]
		rowText := it.label
		if it.bot != "" {
			if bt := m.findBotByID(it.bot); bt != nil {
				_, tag, _ := m.botPriority(*bt)
				mark := "○"
				if bt.ID == m.BotID {
					mark = "●"
				}
				if bt.IsPrimary {
					mark = "★"
				}
				meta := []string{tag}
				if bt.Model != "" {
					meta = append(meta, clip(clean(bt.Model), 22))
				}
				if bt.ActiveSwarmCount > 0 {
					meta = append(meta, fmt.Sprintf("Swarm:%d", bt.ActiveSwarmCount))
				}
				if ps := clean(bt.ProgressSummary); ps != "" {
					meta = append(meta, clip(ps, 26))
				}
				rowText = fmt.Sprintf("%s @%-14s  %s", mark, clip(clean(bt.Slug), 14), strings.Join(meta, " · "))
			}
		}
		rowText = clip(rowText, max(12, innerW-3))
		bodyRowToIdx[len(body)] = i
		if i == m.sideIndex {
			body = append(body, s.Selected.Render("› "+rowText))
		} else if it.bot != "" && m.unreadDone[it.bot] {
			body = append(body, s.Heading.Render("  "+rowText))
		} else if it.newBot {
			body = append(body, s.Good.Render("  "+rowText))
		} else {
			body = append(body, "  "+rowText)
		}
	}

	// Detail section for currently highlighted Bot / Worker
	body = append(body, s.Muted.Render(strings.Repeat("─", innerW)))
	if m.sideIndex >= 0 && m.sideIndex < len(items) {
		sel := items[m.sideIndex]
		if sel.bot != "" {
			if bt := m.findBotByID(sel.bot); bt != nil {
				model := cmp.Or(clean(bt.Model), clean(m.Model), "gateway-managed")
				body = append(body, s.Heading.Render("@"+clean(bt.Slug))+"  "+s.Muted.Render("模型: "+model+"  ·  线程: "+clip(clean(bt.ThreadID), 24)))
				if bt.Instructions != "" {
					body = append(body, s.Muted.Render("人设: "+clip(clean(bt.Instructions), max(12, innerW-6))))
				}
				prog := cmp.Or(clean(bt.ProgressSummary), "暂无最新进度摘要")
				body = append(body, "进度: "+clip(prog, max(12, innerW-6)))
			}
		} else if sel.worker != nil {
			wk := sel.worker
			body = append(body, s.Heading.Render("Swarm 工兵 · "+clean(wk.role))+"  "+s.Muted.Render("["+clean(wk.status)+"]"))
			prog := cmp.Or(clean(wk.summary), "后台运行中，按 Enter 实时围观输出")
			body = append(body, "摘要: "+clip(prog, max(12, innerW-6)))
		} else if sel.newBot {
			body = append(body, s.Muted.Render("按 Enter 或 n 创建新的独立 Bot（拥有独立线程与记忆）"))
		} else if sel.mode != "" {
			body = append(body, s.Muted.Render(fmt.Sprintf("Workspace 状态: LOCAL=%s · CLOUD=%s  ·  按 Enter 切换至 %s",
				strings.ToLower(cmp.Or(m.Workspace.Local.Status, "offline")),
				strings.ToLower(cmp.Or(m.Workspace.Cloud.Status, "offline")),
				sel.mode)))
		} else if sel.inbox {
			body = append(body, s.Muted.Render(fmt.Sprintf("当前有 %d 条待办审批/提问，按 Enter 打开 Needs You", len(m.Inbox))))
		}
	}
	if m.notice != "" {
		body = append(body, s.Wait.Render(clip(clean(m.notice), innerW)))
	}

	footer := "↑↓/滚轮 选择 · Enter/点击 切换 · n 新建 · d 删除 · p 设主Bot · m 换模型 · w 切WS · r 刷新 · Esc/Ctrl+B 关"
	card := s.Card.Width(w).Render(
		s.Heading.Render(clip(title, innerW)) + "\n\n" +
			strings.Join(body, "\n") + "\n\n" +
			s.Muted.Render(clip(footer, innerW)),
	)

	// Map exact screen Y coordinates for mouse click inside the centered card
	cardLines := strings.Split(card, "\n")
	topY := max(0, (m.height-len(cardLines))/2)
	// Inside s.Card: row 0 = top border, row 1 = title, row 2 = blank line, row 3 = body[0]
	m.dashRowMap = make(map[int]int, len(bodyRowToIdx))
	for relRow, idx := range bodyRowToIdx {
		m.dashRowMap[topY+3+relRow] = idx
	}
	return l.Place(m.width, m.height, l.Center, l.Center, card)
}

func (m *AppModel) modalView() string {
	if m.modal == "bots_dashboard" {
		return m.renderBotsDashboard()
	}
	return l.Place(m.width, m.height, l.Center, l.Center, m.inlineModalView(m.width))
}
