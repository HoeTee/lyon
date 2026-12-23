package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	l "github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/king-ly01/lyon-harness/internal/ui"
)

type target struct {
	label, short, bot, mode string
	newBot                  bool
	inbox                   bool
	worker                  *worker
}

func (m *AppModel) sidebarVisible() bool {
	return m.width >= 96 && !m.sidebarCollapsed
}

func (m *AppModel) sidebarWidth() int {
	if !m.sidebarVisible() {
		return 0
	}
	return min(38, max(32, m.width/3))
}

func (m *AppModel) rightColOffset() int {
	if sw := m.sidebarWidth(); sw > 0 {
		return sw + 2 // sidebarW + "│ "
	}
	return 0
}

func (m *AppModel) chatWidth() int {
	if sw := m.sidebarWidth(); sw > 0 {
		return max(24, m.width-sw-2)
	}
	return max(24, m.width-2)
}

func (m *AppModel) contentWidth() int {
	return max(20, m.chatWidth()-1)
}

func (m *AppModel) viewportHeight() int {
	_, rows, _, _ := m.input.Render(m.styles)
	// Total height = topBar(1) + topRule(1) + vp + compTopRule(1) + compRows + compBotRule(1) + statusBar(1)
	return max(3, m.height-max(1, rows)-5)
}

func (m *AppModel) renderWelcome() string {
	s := m.styles
	wsLabel := clean(m.Workspace.Mode)
	if m.ActiveRepo != "" {
		wsLabel += " · " + clean(m.ActiveRepo)
	}
	userLabel := "Lyon Bruv / v1.1"
	if m.Username != "" {
		userLabel = "@" + clean(m.Username)
		if m.UserRole != "" {
			userLabel += " (" + clean(m.UserRole) + ")"
		}
	}
	banner := ui.RenderBanner(ui.BannerInfo{
		Version:    cmp.Or(m.Version, "4.6.0"),
		Model:      cmp.Or(clean(m.Model), "gateway-managed"),
		API:        userLabel,
		Workspace:  wsLabel,
		Mode:       clean(m.Workspace.Mode),
		Sandbox:    cmp.Or(clean(m.ActiveRepo), "AUTO"),
		Lang:       cmp.Or(m.Lang, "zh-CN"),
		Width:      min(82, max(32, m.contentWidth())),
		Theme:      cmp.Or(m.Theme, ThemeEdge),
		Density:    cmp.Or(m.Density, "rich"),
		Docked:     true,
		Configured: true,
	}, m.Color)
	lines := []string{
		strings.TrimRight(banner, "\n"),
		"",
		s.Muted.Render(m.t(
			"  · 直接自然语言派发多个 Bot 并行调研/编码；/market 能力市场 · /skill 技能 · /mcp 服务器 · /model 切换",
			"  · Dispatch parallel Bots in natural language; /market catalog · /skill skills · /mcp servers · /model switch",
		)),
		s.Muted.Render(m.t(
			"  · Ctrl+B 展开/收起左侧栏 · Ctrl+N 新建独立 Bot · Ctrl+O 工具详情 · Ctrl+Y 待办审批",
			"  · Ctrl+B toggle sidebar · Ctrl+N new Bot · Ctrl+O tool details · Ctrl+Y Needs You inbox",
		)),
	}
	return strings.Join(lines, "\n")
}

func (m *AppModel) renderUserBlock(text string) string {
	w := m.contentWidth()
	body := text
	if m.Density != "plain" {
		body = FormatMarkdownClean(text, w, m.Color)
	} else {
		body = ansi.Hardwrap(ui.NormalizePastedText(text), w, true)
	}
	return m.styles.Heading.Render(m.t("▎ 你", "▎ You")) + "\n" + body
}

func (m *AppModel) renderAssistantBlock(text string) string {
	w := m.contentWidth()
	if m.Density == "plain" {
		return ansi.Hardwrap(ui.NormalizePastedText(text), w, true)
	}
	return FormatMarkdownClean(text, w, m.Color)
}

func (m *AppModel) renderToolLine(tc ToolCallView) string {
	tc.Spinner = m.spin.View()
	if tc.Name == "swarm_wait" {
		job := parse([]byte(tc.Args)).str("job_id")
		tc.Total, tc.Completed = 0, 0
		for _, w := range m.workers {
			if w.bot == m.BotID && (job == "" || job == w.job) {
				tc.Total++
				if w.finished() {
					tc.Completed++
				}
			}
		}
	}
	return FormatToolRow(tc, m.contentWidth(), m.expanded, m.styles)
}

func (m *AppModel) renderTurnFooter(kind string, p object) string {
	var bits []string
	if !m.turnStarted.IsZero() {
		bits = append(bits, fmt.Sprintf("%.1fs", time.Since(m.turnStarted).Seconds()))
	}
	if u := m.usage; u.TotalTokens > 0 {
		tok := fmt.Sprintf("%d tokens", u.TotalTokens)
		if u.CachedTokens > 0 && u.PromptTokens > 0 {
			tok += fmt.Sprintf(" · 缓存 %d%%", min(100, u.CachedTokens*100/u.PromptTokens))
		}
		bits = append(bits, tok)
	}
	if errMsg := p.str("error", "reason", "message"); errMsg != "" && !strings.Contains(kind, "succeed") {
		return m.styles.Bad.Render("× " + clean(errMsg))
	}
	if len(bits) == 0 {
		return ""
	}
	return m.styles.Muted.Render("── " + strings.Join(bits, " · "))
}

func (m *AppModel) renderChatBody() string {
	t := m.current()
	s := m.styles
	var blocks []string

	if m.peek != nil {
		if m.peekIsBot {
			blocks = append(blocks, s.Heading.Render(m.t(
				"── 👁 正在查看 Bot 详情 · "+clean(m.workerRole)+" [Esc 返回 "+m.activeBotLabel()+"] ──",
				"── 👁 Inspecting Bot · "+clean(m.workerRole)+" [Esc back to "+m.activeBotLabel()+"] ──",
			)))
		} else {
			blocks = append(blocks, s.Heading.Render(m.t(
				"── 👁 正在围观 Swarm 工兵 · "+clean(m.workerRole)+" [Esc 返回 "+m.activeBotLabel()+"] ──",
				"── 👁 Peeking Swarm Worker · "+clean(m.workerRole)+" [Esc back to "+m.activeBotLabel()+"] ──",
			)))
		}
	}
	for _, e := range t.rows {
		switch {
		case e.Tool != nil:
			blocks = append(blocks, m.renderToolLine(*e.Tool))
		case e.Role == "user":
			blocks = append(blocks, m.renderUserBlock(StripHumanProvenance(e.Text)))
		case e.Role == "bot":
			sender, body := ParseBotProvenance(e.Text)
			if sender == "dispatch" && strings.Contains(e.Text, "bot_batch_report") {
				blocks = append(blocks, s.Good.Render("── ✓ 全部协作 Bot 已完成，正在自动汇总最终报告 ──"))
				break
			}
			label := "▎ 来自协作 Bot"
			if sender != "" {
				label = "▎ 来自 @" + clean(sender)
			}
			blocks = append(blocks, s.Heading.Render(label)+"\n"+m.renderAssistantBlock(body))
		case e.Role == "steer":
			blocks = append(blocks, s.Wait.Render("↳ [Steer] "+clean(e.Text)))
		case e.Role == "dispatch_card":
			blocks = append(blocks, m.renderDispatchCard(decodeDispatchCard(e.Text)))
		case e.Role == "footer":
			blocks = append(blocks, e.Text)
		case e.Role == "notice":
			blocks = append(blocks, s.Muted.Render(e.Text))
		case strings.TrimSpace(e.Text) != "":
			blocks = append(blocks, m.renderAssistantBlock(e.Text))
		}
	}
	if t.optimistic != "" {
		blocks = append(blocks, m.renderUserBlock(t.optimistic))
	}
	for _, tc := range t.liveTools {
		blocks = append(blocks, m.renderToolLine(*tc))
	}
	if strings.TrimSpace(t.draft) != "" {
		blocks = append(blocks, m.renderAssistantBlock(t.draft))
	}
	if banner := m.renderCollabLoader(); banner != "" && m.peek == nil {
		blocks = append(blocks, banner)
	}
	for _, st := range t.pendingSteers {
		blocks = append(blocks, s.Wait.Render("↳ [Steer · 等待本步结束切入] "+clean(st)))
	}
	if len(blocks) == 0 {
		return m.renderWelcome()
	}
	return strings.Join(blocks, "\n\n")
}

func (m *AppModel) refreshViewport() {
	m.vp.Width = m.chatWidth()
	m.vp.Height = m.viewportHeight()
	m.vp.SetContent(m.renderChatBody())
	if m.followBottom {
		m.vp.GotoBottom()
	}
}

func (m *AppModel) botBlocked(b BotItem) bool {
	for _, it := range m.Inbox {
		if (b.ID != "" && it.BotID == b.ID) || (b.ThreadID != "" && it.ThreadID == b.ThreadID) {
			return true
		}
	}
	return false
}

func (m *AppModel) workerBlocked(w worker) bool {
	if w.thread == "" {
		return false
	}
	for _, it := range m.Inbox {
		if it.ThreadID == w.thread {
			return true
		}
	}
	return false
}

// Herdr triage priority: 0=blocked > 1=working > 2=unread done > 3=idle.
func (m *AppModel) botPriority(b BotItem) (int, string, string) {
	if m.botBlocked(b) {
		return 0, "⚑ blocked", "⚑"
	}
	st := strings.ToUpper(clean(b.Status))
	if (b.ID == m.BotID && m.turnRunning) || st == "RUNNING" || st == "WORKING" || st == "QUEUED" {
		return 1, m.spin.View() + " working", m.spin.View()
	}
	if m.unreadDone[b.ID] {
		return 2, "● done 未读", "●done"
	}
	return 3, "○ " + strings.ToLower(cmp.Or(clean(b.Status), "idle")), "○"
}

func (m *AppModel) workerPriority(w worker) (int, string, string) {
	if m.workerBlocked(w) {
		return 0, "⚑", "blocked"
	}
	if !w.finished() {
		return 1, m.spin.View(), "working"
	}
	if w.status == "FAILED" || strings.HasPrefix(w.status, "CANCEL") {
		if m.unreadDone[w.id] {
			return 2, "×", "failed 未读"
		}
		return 3, "×", "failed"
	}
	if m.unreadDone[w.id] {
		return 2, "●", "done 未读"
	}
	return 3, "✓", "done"
}

func botDisplayName(slug string, isPrimary bool) string {
	cl := clean(slug)
	if isPrimary || strings.EqualFold(cl, "main") {
		return "Lyon Bruv"
	}
	return "@" + cl
}

func (m *AppModel) activeBotLabel() string {
	for _, b := range m.Bots {
		if b.ID == m.BotID {
			return botDisplayName(b.Slug, b.IsPrimary)
		}
	}
	return botDisplayName(m.Slug, strings.EqualFold(clean(m.Slug), "main"))
}

func (m *AppModel) targets() []target {
	type rankedBot struct {
		bot   BotItem
		prio  int
		tag   string
		badge string
	}
	ranked := make([]rankedBot, 0, len(m.Bots))
	for _, b := range m.Bots {
		p, tag, badge := m.botPriority(b)
		ranked = append(ranked, rankedBot{bot: b, prio: p, tag: tag, badge: badge})
	}
	slices.SortStableFunc(ranked, func(a, b rankedBot) int {
		// Primary Bot (Lyon Bruv) is ALWAYS pinned strictly at the top of the sidebar.
		if a.bot.IsPrimary != b.bot.IsPrimary {
			if a.bot.IsPrimary {
				return -1
			}
			return 1
		}
		if a.prio != b.prio {
			return cmp.Compare(a.prio, b.prio)
		}
		return 0
	})

	var items []target
	for _, rb := range ranked {
		b := rb.bot
		mark := "○"
		if b.ID == m.BotID {
			mark = "●"
		}
		if b.IsPrimary {
			mark = "★"
		}
		name := botDisplayName(b.Slug, b.IsPrimary)
		items = append(items, target{
			label: fmt.Sprintf("%s %s  [%s]", mark, name, rb.tag),
			short: fmt.Sprintf("%s %s %s", mark, name, rb.badge),
			bot:   b.ID,
		})

		type rankedWorker struct {
			idx  int
			prio int
			icon string
			tag  string
		}
		var ws []rankedWorker
		for i := range m.workers {
			if m.workers[i].bot != b.ID {
				continue
			}
			p, icon, tag := m.workerPriority(m.workers[i])
			ws = append(ws, rankedWorker{idx: i, prio: p, icon: icon, tag: tag})
		}
		slices.SortStableFunc(ws, func(a, b rankedWorker) int {
			return cmp.Compare(a.prio, b.prio)
		})
		for _, rw := range ws {
			w := &m.workers[rw.idx]
			items = append(items, target{
				label:  fmt.Sprintf("   ├─ %s %s  [%s]", rw.icon, clean(w.role), rw.tag),
				short:  fmt.Sprintf(" ├─ %s %s", rw.icon, clean(w.role)),
				worker: w,
			})
		}
	}

	items = append(items, target{
		label:  m.t("+ 新建 Bot (Ctrl+N)", "+ New Bot (Ctrl+N)"),
		short:  m.t("+ 新建 Bot  Ctrl+N", "+ New Bot  Ctrl+N"),
		newBot: true,
	})
	items = append(items, target{
		label: fmt.Sprintf("⚑ Needs You (%d)", len(m.Inbox)),
		short: fmt.Sprintf("⚑ Needs You (%d)", len(m.Inbox)),
		inbox: true,
	})
	return items
}

func (m *AppModel) selectSide() tea.Cmd {
	items := m.targets()
	if m.busy || m.sideIndex < 0 || m.sideIndex >= len(items) {
		return nil
	}
	item := items[m.sideIndex]
	m.panelOpen = false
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

func (m *AppModel) sideRowTarget(y int) int {
	if y < 0 || y >= len(m.sideRowMap) {
		return -1
	}
	return m.sideRowMap[y]
}

// renderDispatchCard renders a persistent summary card at the end of a Bot-dispatch turn
// listing every spawned/dispatched Bot, its assigned task, and its live status.
func (m *AppModel) renderDispatchCard(items []dispatchedBotInfo) string {
	if len(items) == 0 {
		return ""
	}
	s := m.styles
	w := max(24, m.contentWidth()-2)
	var lines []string
	lines = append(lines, s.Heading.Render(fmt.Sprintf("⚡ 已派发 %d 个协作 Bot（按 Ctrl+B 查看侧栏详情）", len(items))))
	for _, it := range items {
		icon := m.spin.View()
		stLabel := "执行中"
		stStyle := s.Wait
		summaryText := ""
		if b := m.findDispatchedBot(it); b != nil {
			st := strings.ToUpper(clean(b.Status))
			switch st {
			case "RUNNING", "WORKING", "QUEUED":
				icon = m.spin.View()
				stLabel = "执行中"
				stStyle = s.Wait
			case "FAILED", "CANCELLED", "CANCELED", "TIMED_OUT":
				icon = "×"
				stLabel = strings.ToLower(st)
				stStyle = s.Bad
			default:
				icon = "✓"
				stLabel = "已完成"
				stStyle = s.Good
			}
			summaryText = strings.TrimSpace(clean(b.ProgressSummary))
		}
		tag := "派发"
		if it.Created {
			tag = "新建"
		}
		head := fmt.Sprintf("  %s @%s [%s · %s]", stStyle.Render(icon), clean(it.Slug), tag, stLabel)
		lines = append(lines, clip(head, w))
		taskLine := strings.TrimSpace(clean(it.Task))
		if taskLine != "" {
			lines = append(lines, s.Muted.Render("     任务: "+clip(taskLine, max(12, w-10))))
		}
		if summaryText != "" && !strings.EqualFold(summaryText, "idle") {
			lines = append(lines, s.Muted.Render("     进度: "+clip(summaryText, max(12, w-10))))
		}
	}
	return strings.Join(lines, "\n")
}

// renderCollabLoader renders a Grok-Bot-style live activity bar at the bottom of the chat
// while peer Bots are executing in parallel or while @main is synthesizing their final report.
func (m *AppModel) renderCollabLoader() string {
	s := m.styles
	w := max(24, m.contentWidth())
	if m.synthesizing && m.turnRunning {
		elapsed := ""
		if !m.synthStarted.IsZero() {
			elapsed = fmt.Sprintf(" %.0fs", time.Since(m.synthStarted).Seconds())
		}
		var pills []string
		failedCount := 0
		for _, d := range m.dispatchedBots {
			mark := "✓"
			if b := m.findDispatchedBot(d); b != nil {
				st := strings.ToUpper(clean(b.Status))
				if st == "FAILED" || st == "ERROR" || st == "CANCELLED" {
					mark = "✗"
					failedCount++
				}
			}
			pills = append(pills, "@"+clean(d.Slug)+" "+mark)
		}
		header := "协作 Bot 已全部完成 · 正在交叉核对并汇总最终报告"
		if failedCount > 0 {
			header = fmt.Sprintf("协作 Bot 已结束 (%d 失败) · 正在汇总可用结果", failedCount)
		}
		line := fmt.Sprintf("%s %s%s…", m.spin.View(), header, elapsed)
		if len(pills) > 0 {
			line += "  (" + strings.Join(pills, " · ") + ")"
		}
		return s.Heading.Render(clip(line, w))
	}
	if len(m.dispatchedBots) > 0 && m.hasActiveDispatchedBots() {
		done := 0
		var pills []string
		for _, d := range m.dispatchedBots {
			if b := m.findDispatchedBot(d); b != nil {
				st := strings.ToUpper(clean(b.Status))
				if st == "RUNNING" || st == "WORKING" || st == "QUEUED" {
					sum := clip(strings.TrimSpace(clean(b.ProgressSummary)), 18)
					if sum != "" {
						pills = append(pills, fmt.Sprintf("@%s %s %s", clean(d.Slug), m.spin.View(), sum))
					} else {
						pills = append(pills, fmt.Sprintf("@%s %s", clean(d.Slug), m.spin.View()))
					}
				} else if st == "FAILED" || st == "ERROR" || st == "CANCELLED" {
					done++
					pills = append(pills, "@"+clean(d.Slug)+" ✗")
				} else {
					done++
					pills = append(pills, "@"+clean(d.Slug)+" ✓")
				}
			} else {
				pills = append(pills, fmt.Sprintf("@%s %s", clean(d.Slug), m.spin.View()))
			}
		}
		line := fmt.Sprintf("%s 协作执行中 (%d/%d 已完成) · %s · 全部完成后将自动汇总", m.spin.View(), done, len(m.dispatchedBots), strings.Join(pills, " · "))
		return s.Wait.Render(clip(line, w))
	}
	if !m.turnRunning && m.hasWorkingPeerBots() {
		var working []string
		for _, b := range m.Bots {
			if b.ID == m.BotID {
				continue
			}
			st := strings.ToUpper(clean(b.Status))
			if st == "RUNNING" || st == "WORKING" || st == "QUEUED" {
				working = append(working, "@"+clean(b.Slug))
			}
		}
		if len(working) > 0 {
			line := fmt.Sprintf("%s 后台协作 Bot 运行中: %s · 按 Ctrl+B 查看进度", m.spin.View(), strings.Join(working, " · "))
			return s.Wait.Render(clip(line, w))
		}
	}
	return ""
}

// renderLeftSidebar renders the detailed Grok Bot + Herdr left pane (toggled by Ctrl+B on wide screens).
func (m *AppModel) renderLeftSidebar(sw int) string {
	s := m.styles
	items := m.targets()
	lines := make([]string, 0, m.height)
	rowMap := make([]int, 0, m.height)
	push := func(text string, idx int) {
		lines = append(lines, text)
		rowMap = append(rowMap, idx)
	}

	hdrText := m.t(
		fmt.Sprintf(" BOTS (%d) · Ctrl+B操作", len(m.Bots)),
		fmt.Sprintf(" BOTS (%d) · Ctrl+B focus", len(m.Bots)),
	)
	hdrStyle := s.Heading
	if m.focus == FocusSidebar {
		hdrText = fmt.Sprintf(" ▶ BOTS (%d) ↑↓/Enter", len(m.Bots))
		hdrStyle = s.Selected
	}
	push(hdrStyle.Render(clip(hdrText, sw)), -1)
	push(s.Muted.Render(strings.Repeat("─", sw)), -1)

	prevSection := "bot"
	for i, it := range items {
		if len(lines) >= m.height-1 {
			break
		}
		sec := "bot"
		if it.newBot {
			sec = "new"
		} else if it.mode != "" {
			sec = "ws"
		} else if it.inbox {
			sec = "inbox"
		}
		if sec != prevSection && (sec == "new" || sec == "ws") && len(lines) < m.height-2 {
			push(s.Muted.Render(strings.Repeat("─", sw)), -1)
		}
		prevSection = sec

		rowText := it.label
		if it.bot != "" && sw >= 34 {
			if bt := m.findBotByID(it.bot); bt != nil && bt.ThreadID != "" {
				shortTID := clip(clean(bt.ThreadID), 10)
				cand := rowText + " (" + shortTID + ")"
				if ui.DisplayWidth(cand) <= max(12, sw-2) {
					rowText = cand
				}
			}
		}
		raw := clip(rowText, max(12, sw-2))
		var styled string
		switch {
		case m.focus == FocusSidebar && i == m.sideIndex:
			styled = s.Selected.Render("› " + raw)
		case it.bot != "" && it.bot == m.BotID && m.peek == nil:
			styled = s.Heading.Render("▎ " + raw)
		case it.bot != "" && m.peek != nil && m.peekIsBot:
			if bt := m.findBotByID(it.bot); bt != nil && bt.ThreadID == m.peek.id {
				styled = s.Heading.Render("👁" + raw)
			} else {
				styled = "  " + raw
			}
		case it.worker != nil && m.peek != nil && m.peek.id == it.worker.thread:
			styled = s.Heading.Render("👁" + raw)
		case it.newBot:
			styled = s.Good.Render("  " + raw)
		case it.inbox && len(m.Inbox) > 0:
			styled = s.Wait.Render("  " + raw)
		case it.bot != "" && m.unreadDone[it.bot]:
			styled = s.Heading.Render("  " + raw)
		case it.worker != nil && m.unreadDone[it.worker.id]:
			styled = s.Heading.Render("  " + raw)
		default:
			styled = "  " + raw
		}
		push(styled, i)

		// Detailed second line for each Bot: show delete confirmation, or short thread ID + live ProgressSummary/instructions.
		if it.bot != "" && len(lines) < m.height-2 {
			if m.confirmDeleteBotID != "" && m.confirmDeleteBotID == it.bot {
				push(s.Bad.Render("   ⚠ "+clip(m.t("再按 d/Enter 确认删除 · Esc取消", "Press d/Enter to delete · Esc"), max(10, sw-6))), i)
			} else {
				detail := ""
				shortTID := ""
				if bt := m.findBotByID(it.bot); bt != nil {
					if sw >= 34 && bt.ThreadID != "" {
						shortTID = clip(clean(bt.ThreadID), 12)
					}
					stUpper := strings.ToUpper(clean(bt.Status))
					activeOrFailed := stUpper == "RUNNING" || stUpper == "WORKING" || stUpper == "QUEUED" || stUpper == "FAILED"
					prog := strings.TrimSpace(clean(bt.ProgressSummary))
					if activeOrFailed && prog != "" && !strings.EqualFold(prog, "idle") {
						detail = prog
					}
					if detail == "" {
						detail = strings.TrimSpace(clean(bt.ThreadPreview))
					}
					if detail == "" && prog != "" && !strings.EqualFold(prog, "idle") {
						detail = prog
					}
					if detail == "" {
						detail = strings.TrimSpace(clean(bt.Instructions))
					}
				}
				if detail == "" {
					for _, d := range m.dispatchedBots {
						if d.BotID == it.bot && strings.TrimSpace(d.Task) != "" {
							detail = strings.TrimSpace(clean(d.Task))
							break
						}
					}
				}
				if detail != "" {
					push(s.Muted.Render("   ↳ "+clip(detail, max(10, sw-6))), i)
				} else if shortTID != "" {
					push(s.Muted.Render("   ↳ "+shortTID), i)
				}
			}
		}
	}

	for len(lines) < m.height-1 {
		push("", -1)
	}
	if len(lines) < m.height {
		push(s.Muted.Render(clip(m.t(" Enter 切 · v 详情 · d 删 · n 新建", " Enter use · v view · d del · n new"), sw)), -1)
	}

	m.sideRowMap = rowMap
	// Pad/clip every line strictly to sw cells so lipgloss JoinHorizontal aligns cleanly!
	for i := range lines {
		ln := ansi.Truncate(lines[i], sw, "")
		if pad := sw - ansi.StringWidth(ln); pad > 0 {
			ln += strings.Repeat(" ", pad)
		}
		lines[i] = ln
	}
	return strings.Join(lines[:min(len(lines), m.height)], "\n")
}

// herdrStrip renders a single always-visible Herdr-style agent/swarm lifecycle bar
// that fits cleanly at ANY window width.
func (m *AppModel) herdrStrip(w int) string {
	s := m.styles
	state := s.Good.Render("○ idle")
	if len(m.Inbox) > 0 {
		state = s.Wait.Render(fmt.Sprintf("⚑ blocked(%d)", len(m.Inbox)))
	} else if m.turnWaiting {
		if strings.EqualFold(m.turnWaitReason, "BLOCKED_UNKNOWN") {
			state = s.Bad.Render("⚠ blocked")
		} else {
			state = s.Wait.Render("⏸ waiting")
		}
	} else if m.synthesizing && m.turnRunning {
		elapsed := ""
		if !m.synthStarted.IsZero() {
			elapsed = fmt.Sprintf(" %.0fs", time.Since(m.synthStarted).Seconds())
		}
		state = s.Heading.Render(m.spin.View() + " " + m.t("汇总报告", "synthesizing") + elapsed)
	} else if m.turnRunning {
		elapsed := ""
		if !m.turnStarted.IsZero() {
			elapsed = fmt.Sprintf(" %.0fs", time.Since(m.turnStarted).Seconds())
		}
		state = s.Wait.Render(m.spin.View() + " working" + elapsed)
	} else if m.hasActiveDispatchedBots() || m.hasWorkingPeerBots() {
		running := 0
		for _, b := range m.Bots {
			if b.ID == m.BotID {
				continue
			}
			st := strings.ToUpper(clean(b.Status))
			if st == "RUNNING" || st == "WORKING" || st == "QUEUED" {
				running++
			}
		}
		if running == 0 {
			running = len(m.dispatchedBots)
		}
		state = s.Wait.Render(fmt.Sprintf("%s %s(%d)", m.spin.View(), m.t("协作中", "collab"), running))
	}
	prefix := "★ "
	for _, b := range m.Bots {
		if b.ID == m.BotID && !b.IsPrimary {
			prefix = "● "
		}
	}
	parts := []string{s.Heading.Render(prefix + m.activeBotLabel()), state}
	if m.AutoApprove {
		parts = append(parts, s.Wait.Render("⚡ yolo"))
	}

	var sw []string
	for _, wk := range m.workers {
		if wk.bot != m.BotID {
			continue
		}
		icon := m.spin.View()
		st := s.Wait
		suffix := ""
		if wk.finished() {
			if wk.status == "FAILED" || strings.HasPrefix(wk.status, "CANCEL") {
				icon = "×"
				st = s.Bad
			} else if m.unreadDone[wk.id] {
				icon = "●"
				st = s.Heading
				suffix = " done"
			} else {
				icon = "✓"
				st = s.Good
			}
		}
		sw = append(sw, st.Render(icon+clip(clean(wk.role), 10)+suffix))
	}
	if len(sw) > 0 {
		parts = append(parts, s.Muted.Render("Swarm:")+strings.Join(sw, " "))
	}
	unreadBots := 0
	for _, b := range m.Bots {
		if b.ID != m.BotID && m.unreadDone[b.ID] {
			unreadBots++
		}
	}
	if unreadBots > 0 {
		parts = append(parts, s.Heading.Render(fmt.Sprintf("●%d done", unreadBots)))
	}

	ws := strings.ToLower(clean(m.Workspace.Mode))
	if ws == "auto" && m.Workspace.Local.Status != "" && m.Workspace.Cloud.Status != "" {
		ws = "local+cloud"
	}
	if m.Username != "" {
		parts = append(parts, s.Muted.Render("user:"+clean(m.Username)))
	}
	if m.ActiveRepo != "" {
		parts = append(parts, s.Active.Render(clip(clean(m.ActiveRepo), 22)))
	}
	parts = append(parts, s.Muted.Render(ws))
	if m.Model != "" {
		parts = append(parts, s.Muted.Render(clip(clean(m.Model), 24)))
	}
	if u := m.usage; u.TotalTokens > 0 {
		tok := fmt.Sprintf("%.1fk", float64(u.TotalTokens)/1000)
		if u.TotalTokens < 1000 {
			tok = fmt.Sprintf("%d", u.TotalTokens)
		}
		parts = append(parts, s.Muted.Render(tok+" tok"))
	}
	return ansi.Truncate(strings.Join(parts, s.Muted.Render(" · ")), max(10, w), "…")
}

func (m *AppModel) panelView(w int) string {
	box, _ := m.panelViewWithRows(w)
	return box
}

func (m *AppModel) panelViewWithRows(w int) (string, map[int]int) {
	s := m.styles
	boxW := max(16, min(w-4, 72))
	items := m.targets()
	var lines []string
	rowMap := map[int]int{}
	lines = append(lines, clip(s.Heading.Render("BOTS · SWARM")+"  "+s.Muted.Render(m.t(
		"Enter 切 · v 详情 · d 删 · n 新建 · Esc 关",
		"Enter switch · v inspect · d del · n new · Esc close",
	)), max(12, boxW-2)))
	maxShow := min(len(items), max(4, m.height/2))
	start := max(0, m.sideIndex-maxShow+1)
	for i := start; i < min(len(items), start+maxShow); i++ {
		lbl := clip(items[i].label, max(10, boxW-4))
		// Inside Active box: row 0 is top border, row 1 is heading, so item row = 1 + len(lines)
		rowMap[1+len(lines)] = i
		if i == m.sideIndex {
			lines = append(lines, s.Selected.Render("› "+lbl))
		} else {
			lines = append(lines, "  "+lbl)
		}
	}
	return s.Active.Width(boxW).Render(strings.Join(lines, "\n")), rowMap
}

func (m *AppModel) buildStatusLine(avail int) string {
	var parts []string
	if m.peek != nil {
		if m.peekIsBot {
			parts = append(parts, m.t("👁 查看 "+clean(m.workerRole)+" [Esc 返回]", "👁 Inspect "+clean(m.workerRole)+" [Esc back]"))
		} else {
			parts = append(parts, m.t("👁 围观 "+clean(m.workerRole)+" [Esc 返回]", "👁 Peek "+clean(m.workerRole)+" [Esc back]"))
		}
	}
	if !m.followBottom && m.vp.TotalLineCount() > m.vp.Height {
		parts = append(parts, fmt.Sprintf(m.t("▲ %d%% · End 回到底部", "▲ %d%% · End bottom"), int(m.vp.ScrollPercent()*100)))
	}
	if m.notice != "" {
		parts = append(parts, clean(m.notice))
	}
	detailTag := m.t("Ctrl+O 详情:关", "Ctrl+O details:off")
	if m.expanded {
		detailTag = m.t("Ctrl+O 详情:开", "Ctrl+O details:on")
	}
	panelTag := m.t("Ctrl+B 侧栏", "Ctrl+B sidebar")
	if m.sidebarVisible() || m.panelOpen {
		panelTag = m.t("Ctrl+B 收起侧栏", "Ctrl+B hide")
	}
	yoloTag := m.t("Shift+Tab 放行:关", "Shift+Tab yolo:off")
	if m.AutoApprove {
		yoloTag = m.t("Shift+Tab 放行:开", "Shift+Tab yolo:on")
	}
	hints := []string{
		panelTag,
		detailTag,
		yoloTag,
		m.t("Ctrl+N 新建Bot", "Ctrl+N new bot"),
		fmt.Sprintf(m.t("Ctrl+Y 待办(%d)", "Ctrl+Y inbox(%d)"), len(m.Inbox)),
		m.t("/copy 复制", "/copy"),
		m.t("Shift+拖选", "Shift+drag"),
	}
	if m.turnRunning {
		hints = append([]string{m.t("Enter 插话(Steer)", "Enter steer"), m.t("Ctrl+C 中断", "Ctrl+C cancel")}, hints...)
	}
	line := strings.Join(parts, " · ")
	for _, h := range hints {
		cand := h
		if line != "" {
			cand = line + " · " + h
		}
		if ui.DisplayWidth(cand) <= max(10, avail-1) {
			line = cand
		}
	}
	return line
}

func (m *AppModel) syncCursorTarget() {
	if m.cursorTarget == nil {
		return
	}
	// In AltScreen mode, position the real hardware cursor with absolute (row, col)
	// directly inside the right-pane composer so Windows/macOS CJK IME tracks typing accurately.
	if m.focus == FocusInput && m.modal == "" && !m.panelOpen && m.peek == nil {
		_, totalRows, visRow, visCol := m.input.Render(m.styles)
		// Bottom layout: status(H), bottomRule(H-1), composer(H-1-totalRows .. H-2)
		row := max(1, m.height-1-totalRows+visRow)
		col := m.rightColOffset() + 1 + visCol
		maxCol := max(4, m.width-1)
		if col > maxCol {
			col = maxCol
		}
		sameRows := m.lastComposerRows == totalRows
		m.lastComposerRows = totalRows
		m.cursorTarget.SetAbs(row, col, true)
		if sameRows && m.cursorSync != nil {
			m.cursorSync()
		}
		return
	}
	m.lastComposerRows = 0
	m.cursorTarget.SetAbs(1, 1, false)
}

func (m *AppModel) renderRightPane(rw int) string {
	s := m.styles
	header := m.herdrStrip(rw)
	topRule := s.Muted.Render(strings.Repeat("─", max(10, rw)))

	// Overlay '/' slash menu or narrow-mode Ctrl+B panel at the bottom of the viewport area
	vpStr := m.vp.View()
	m.panelRowMap = nil
	if !m.sidebarVisible() && m.panelOpen {
		box, itemRows := m.panelViewWithRows(rw)
		boxLines := strings.Split(box, "\n")
		// Viewport starts at screen row Y=2 (row 0=header, row 1=topRule) and panel is bottom-aligned inside vp.Height
		topY := 2 + max(0, m.vp.Height-len(boxLines))
		m.panelRowMap = make(map[int]int, len(itemRows))
		for relY, targetIdx := range itemRows {
			m.panelRowMap[topY+relY] = targetIdx
		}
		vpStr = l.Place(rw, m.vp.Height, l.Center, l.Bottom, box)
	} else if opts := m.menu(); len(opts) > 0 && m.modal == "" {
		boxW := max(16, min(rw-2, 70))
		count := min(6, len(opts))
		start := max(0, m.menuIndex-count+1)
		var mLines []string
		for i := start; i < start+count; i++ {
			v := clip(fmt.Sprintf("%-12s %s", opts[i].Name, opts[i].Description), max(10, boxW-4))
			if i == m.menuIndex {
				mLines = append(mLines, s.Selected.Render("› "+v))
			} else {
				mLines = append(mLines, "  "+v)
			}
		}
		menuBox := s.Active.Width(boxW).Render(strings.Join(mLines, "\n"))
		menuLines := strings.Split(menuBox, "\n")
		vpLines := strings.Split(vpStr, "\n")
		if len(vpLines) > len(menuLines) {
			vpStr = strings.Join(append(vpLines[:len(vpLines)-len(menuLines)], menuLines...), "\n")
		} else {
			vpStr = l.Place(rw, m.vp.Height, l.Left, l.Bottom, menuBox)
		}
	}

	inputText, _, _, _ := m.input.Render(s)
	if m.peek != nil {
		inputText = s.Muted.Render(m.t(
			"👁 只读查看模式 · 按 Esc 返回 "+m.activeBotLabel(),
			"👁 Read-only inspect mode · Press Esc to return to "+m.activeBotLabel(),
		))
	}
	ruleStyle := s.Muted
	if m.focus == FocusInput && m.modal == "" && !m.panelOpen {
		ruleStyle = s.Heading
	}
	compRule := ruleStyle.Render(strings.Repeat("─", max(10, rw)))
	status := s.Muted.Render(clip(m.buildStatusLine(rw), max(10, rw)))

	return strings.Join([]string{header, topRule, vpStr, compRule, inputText, compRule, status}, "\n")
}

func (m *AppModel) View() string {
	if m.modal != "" {
		return m.modalView()
	}
	rw := m.chatWidth()
	right := m.renderRightPane(rw)
	if !m.sidebarVisible() {
		m.sideRowMap = nil
		return right
	}
	sw := m.sidebarWidth()
	left := m.renderLeftSidebar(sw)
	divCol := make([]string, m.height)
	divCh := m.styles.Muted.Render("│ ")
	for i := range divCol {
		divCol[i] = divCh
	}
	return l.JoinHorizontal(l.Top, left, strings.Join(divCol, "\n"), right)
}
