package tui

import (
	"cmp"
	"encoding/json"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type worker struct{ id, bot, thread, role, status, summary, job string }

func (w worker) finished() bool {
	switch w.status {
	case "SUCCEEDED", "DONE", "COMPLETED", "FAILED", "CANCELLED", "CANCELED":
		return true
	}
	return false
}

func (m *AppModel) hasActiveWorkers() bool {
	for _, w := range m.workers {
		if !w.finished() {
			return true
		}
	}
	return false
}

func (m *AppModel) hasWorkingBots() bool {
	for _, b := range m.Bots {
		st := strings.ToUpper(clean(b.Status))
		if st == "RUNNING" || st == "WORKING" || st == "QUEUED" {
			return true
		}
	}
	return false
}

func (m *AppModel) hasWorkingPeerBots() bool {
	for _, b := range m.Bots {
		if b.ID == m.BotID {
			continue
		}
		st := strings.ToUpper(clean(b.Status))
		if st == "RUNNING" || st == "WORKING" || st == "QUEUED" {
			return true
		}
	}
	return false
}

func (m *AppModel) hasActiveDispatchedBots() bool {
	if len(m.dispatchedBots) == 0 {
		return false
	}
	for _, d := range m.dispatchedBots {
		if b := m.findDispatchedBot(d); b != nil {
			st := strings.ToUpper(clean(b.Status))
			if st == "RUNNING" || st == "WORKING" || st == "QUEUED" {
				return true
			}
		} else {
			// Newly spawned bot not yet reflected in m.Bots -> still active
			return true
		}
	}
	return false
}

func (m *AppModel) findDispatchedBot(d dispatchedBotInfo) *BotItem {
	for i := range m.Bots {
		if (d.BotID != "" && m.Bots[i].ID == d.BotID) || (d.Slug != "" && strings.EqualFold(m.Bots[i].Slug, d.Slug)) {
			return &m.Bots[i]
		}
	}
	return nil
}

func parseDispatchedBots(argsRaw, outRaw string) []dispatchedBotInfo {
	ap := parse([]byte(argsRaw))
	act := strings.ToLower(strings.TrimSpace(ap.str("action")))
	if act != "spawn" && act != "send" {
		return nil
	}
	taskBySlug := map[string]string{}
	if act == "spawn" {
		for _, item := range ap.list("bots") {
			if mm, ok := item.(map[string]any); ok {
				obj := object(mm)
				sl := strings.TrimPrefix(strings.TrimSpace(obj.str("slug")), "@")
				if sl != "" {
					taskBySlug[strings.ToLower(sl)] = cmp.Or(obj.str("task", "message", "instructions", "role_prompt"))
				}
			}
		}
		if sl := strings.TrimPrefix(strings.TrimSpace(ap.str("target_slug")), "@"); sl != "" {
			taskBySlug[strings.ToLower(sl)] = cmp.Or(ap.str("task", "message", "instructions", "role_prompt"))
		}
	} else if act == "send" {
		if sl := strings.TrimPrefix(strings.TrimSpace(ap.str("target_slug", "slug")), "@"); sl != "" {
			taskBySlug[strings.ToLower(sl)] = cmp.Or(ap.str("message", "task"))
		}
	}

	var list []dispatchedBotInfo
	op := parse([]byte(outRaw))
	for _, item := range op.list("bots") {
		if mm, ok := item.(map[string]any); ok {
			obj := object(mm)
			sl := strings.TrimPrefix(strings.TrimSpace(obj.str("slug")), "@")
			if sl == "" {
				continue
			}
			created, _ := obj["created"].(bool)
			list = append(list, dispatchedBotInfo{
				BotID:   obj.str("bot_id"),
				Slug:    sl,
				Task:    taskBySlug[strings.ToLower(sl)],
				Created: created,
			})
		}
	}
	if len(list) == 0 && act == "send" {
		if sl := strings.TrimPrefix(strings.TrimSpace(cmp.Or(op.str("target"), ap.str("target_slug"))), "@"); sl != "" {
			list = append(list, dispatchedBotInfo{
				Slug: sl,
				Task: taskBySlug[strings.ToLower(sl)],
			})
		}
	}
	return list
}

func encodeDispatchCard(items []dispatchedBotInfo) string {
	raw, _ := json.Marshal(items)
	return string(raw)
}

func decodeDispatchCard(s string) []dispatchedBotInfo {
	var items []dispatchedBotInfo
	_ = json.Unmarshal([]byte(s), &items)
	return items
}

func (m *AppModel) updateWorkers(p object, parent string) {
	bot := p.str("parent_bot_id", "bot_id")
	if parent != "" && m.main != nil && parent == m.main.id {
		bot = m.BotID
	}
	for _, b := range m.Bots {
		if parent != "" && b.ThreadID == parent {
			bot = b.ID
		}
	}
	update := func(v object) {
		id := v.str("worker_id")
		if id == "" {
			return
		}
		var w *worker
		isNew := false
		for i := range m.workers {
			if m.workers[i].id == id {
				w = &m.workers[i]
				break
			}
		}
		if w == nil {
			m.workers = append(m.workers, worker{id: id})
			w = &m.workers[len(m.workers)-1]
			isNew = true
		}
		wasFinished := !isNew && w.finished()
		w.bot = cmp.Or(bot, w.bot, m.BotID)
		w.thread = cmp.Or(v.str("worker_thread_id", "thread_id"), w.thread)
		w.role = cmp.Or(v.str("role_desc", "role"), w.role, id)
		w.status = cmp.Or(v.str("status"), w.status, "RUNNING")
		w.summary = cmp.Or(v.str("summary_text", "summary"), w.summary)
		w.job = cmp.Or(v.str("job_id"), p.str("job_id"), w.job)
		if w.finished() && !wasFinished && (m.peek == nil || m.peek.id != w.thread) {
			if m.unreadDone == nil {
				m.unreadDone = map[string]bool{}
			}
			m.unreadDone[w.id] = true
		} else if !w.finished() {
			delete(m.unreadDone, w.id)
		}
	}
	update(p)
	for _, raw := range p.list("workers") {
		if v, ok := raw.(map[string]any); ok {
			update(v)
		}
	}
}

func (m *AppModel) feed(e FeedMsg) tea.Cmd {
	if e.Err != nil {
		m.notice = e.Err.Error()
		return nil
	}
	p := parse(e.Payload)
	switch e.Kind {
	case "swarm.updated", "swarm_spawn", "swarm.worker.updated", "worker.progress":
		m.updateWorkers(p, e.ThreadID)
	case "workspace.status", "workspace.updated":
		w := &m.Workspace.Local
		switch p.str("execution_kind", "kind") {
		case "CLOUD":
			w = &m.Workspace.Cloud
		case "LOCAL":
		default:
			return nil
		}
		id := p.str("workspace_id")
		if w.ID == "" || id == "" || id == w.ID {
			w.ID = cmp.Or(id, w.ID)
			w.Status = p.str("status")
		}
	case "workspace.package.sync":
		pkgID := p.str("package_id")
		wsID := p.str("workspace_id")
		st := strings.ToUpper(p.str("status"))
		errMsg := p.str("error")
		if pkgID != "" {
			m.market.applySyncStatus(pkgID, st)
			switch st {
			case "SYNCING":
				m.notice = "正在同步能力包 " + pkgID + " -> " + cmp.Or(wsID, "workspace") + "…"
			case "SYNCED":
				m.notice = "能力包 " + pkgID + " 已同步至工作区"
			case "FAILED":
				m.notice = "能力包 " + pkgID + " 同步失败: " + cmp.Or(errMsg, "unknown error")
			}
		}
	case "inbox.opened", "interaction.opened", "inbox.updated", "inbox.resolved", "inbox.cancelled":
		return m.fetchInbox(e.Kind == "inbox.opened" || e.Kind == "interaction.opened")
	case "bot.created", "bot.updated", "bot.removed", "bot.deleted", "bot.progress", "bot.primary_changed":
		if e.Kind == "bot.progress" {
			botID := p.str("bot_id")
			st := strings.ToUpper(p.str("status"))
			sum := strings.TrimSpace(p.str("summary"))
			if botID != "" {
				for i := range m.Bots {
					if m.Bots[i].ID == botID {
						if st != "" {
							m.Bots[i].Status = st
						}
						if sum != "" {
							m.Bots[i].ProgressSummary = sum
						}
					}
				}
			}
			if botID != "" && botID != m.BotID && (st == "IDLE" || st == "SUCCEEDED" || st == "DONE" || st == "COMPLETED") {
				if m.unreadDone == nil {
					m.unreadDone = map[string]bool{}
				}
				m.unreadDone[botID] = true
			} else if botID != "" && (st == "RUNNING" || st == "WORKING" || st == "QUEUED") {
				delete(m.unreadDone, botID)
			}
		}
		return m.fetchBots()
	}
	return nil
}

func (m *AppModel) fetchBots() tea.Cmd {
	m.botsVersion++
	version, ctx, b := m.botsVersion, m.ctx, m.backend
	return func() tea.Msg {
		items, err := b.ListBots(ctx)
		return result(func(m *AppModel) tea.Cmd {
			if version != m.botsVersion {
				return nil
			}
			if err != nil {
				m.notice = err.Error()
			} else {
				m.Bots = items
				if m.modal == "/bot" {
					prevIdx := m.selected
					m.options = m.botPickerOptions()
					if len(m.options) > 0 {
						m.selected = min(prevIdx, len(m.options)-1)
					} else {
						m.selected = 0
					}
				}
			}
			return nil
		})
	}
}

func (m *AppModel) fetchInbox(open bool) tea.Cmd {
	m.inboxVersion++
	version, ctx, b := m.inboxVersion, m.ctx, m.backend
	return func() tea.Msg {
		items, err := b.ListInbox(ctx)
		return result(func(m *AppModel) tea.Cmd {
			if version != m.inboxVersion {
				return nil
			}
			if err != nil {
				m.notice = err.Error()
				return nil
			}
			previous := ""
			if m.selected < len(m.Inbox) && (m.modal == "drawer" || m.modal == "answer") {
				previous = m.Inbox[m.selected].ItemID
			}
			m.Inbox = items
			if previous != "" {
				m.modal = "drawer"
				m.selected = 0
				for i, it := range items {
					if it.ItemID == previous {
						m.selected = i
						break
					}
				}
			}
			if m.isAutoApproveActive() && m.resolving == "" && m.main != nil {
				for _, it := range items {
					if it.ThreadID == m.main.id && it.AutoAllowed && it.Kind == "APPROVAL" {
						return m.resolve(it, "ALLOW_ONCE", "")
					}
				}
			}
			if open && m.resolving == "" {
				for i, it := range items {
					if it.ThreadID == m.main.id {
						m.selected = i
						m.modal = "drawer"
						m.panelOpen = false
						break
					}
				}
			}
			return nil
		})
	}
}

func (t *thread) append(role, text string) {
	if text != "" {
		t.rows = append(t.rows, HistoryEntry{Role: role, Text: text})
	}
}

func (t *thread) startTool(p object, id string) *ToolCallView {
	id = cmp.Or(p.str("tool_call_id", "id"), id)
	name := p.str("name", "tool", "tool_name")
	for i := len(t.liveTools) - 1; i >= 0; i-- {
		x := t.liveTools[i]
		if !x.Done && ((id != "" && x.ID == id) || ((id == "" || x.ID == "") && x.Name == name)) {
			x.Args = cmp.Or(p.raw("arguments", "args"), x.Args)
			x.Name = cmp.Or(name, x.Name)
			return x
		}
	}
	tc := &ToolCallView{ID: id, Name: name, Args: p.raw("arguments", "args"), Started: time.Now()}
	t.liveTools = append(t.liveTools, tc)
	return tc
}

func (t *thread) finishTool(p object, id string, failed bool) (*ToolCallView, bool) {
	id = cmp.Or(p.str("tool_call_id", "id"), id)
	name := p.str("name", "tool", "tool_name")
	idx := -1
	for i := len(t.liveTools) - 1; i >= 0; i-- {
		x := t.liveTools[i]
		if !x.Done && ((id != "" && x.ID == id) || ((id == "" || x.ID == "") && x.Name == name)) {
			idx = i
			break
		}
	}
	var tc *ToolCallView
	if idx >= 0 {
		tc = t.liveTools[idx]
	} else {
		tc = &ToolCallView{ID: id, Name: name, Started: time.Now()}
	}
	tc.Args = cmp.Or(p.raw("arguments", "args"), tc.Args)
	tc.Name = cmp.Or(name, tc.Name)
	tc.Output = p.str("error", "output", "content", "summary", "message")
	tc.IsError = failed || p["is_error"] == true
	stillWaiting := tc.Name == "swarm_wait" && strings.EqualFold(strings.TrimSpace(tc.Output), "waiting")
	tc.Done = !stillWaiting
	if !tc.Waiting || tc.Elapsed == 0 {
		tc.Elapsed = time.Since(tc.Started)
	}
	tc.Waiting = false
	tc.WaitReason = ""
	if stillWaiting {
		if idx < 0 {
			t.liveTools = append(t.liveTools, tc)
		}
		return tc, false
	}
	if idx >= 0 {
		t.liveTools = append(t.liveTools[:idx], t.liveTools[idx+1:]...)
	}
	t.rows = append(t.rows, HistoryEntry{Tool: tc})
	return tc, true
}

func (m *AppModel) threadEvent(t *thread, e ThreadMsg) tea.Cmd {
	if e.Err != nil {
		m.notice = e.Err.Error()
		return nil
	}
	main := t == m.main
	if e.Usage != nil && main {
		m.usage = *e.Usage
	}
	if e.Kind == "resync" {
		t.replace(e.History)
		t.cursor = e.Seq
		t.turn = e.TurnID
		t.optimistic = ""
		if main {
			m.turnRunning = e.Text == "RUNNING" || e.Text == "WAITING" || e.Text == "QUEUED" || e.Text == "BLOCKED_UNKNOWN"
			m.turnWaiting = e.Text == "WAITING" || e.Text == "BLOCKED_UNKNOWN"
			if m.turnWaiting {
				m.turnWaitReason = e.Text
				return m.fetchInbox(true)
			}
			m.turnWaitReason = ""
		}
		return nil
	}
	if e.Seq > 0 && e.Seq <= t.cursor {
		return nil
	}
	// Never let stale Redis delta frames (Seq==0) re-open or pollute an already-finished turn!
	if e.Seq == 0 && e.TurnID != "" && (e.TurnID == t.lastFinished || t.finishedTurns[e.TurnID]) {
		return nil
	}
	t.cursor = max(t.cursor, e.Seq)
	p := parse(e.Payload)
	text := cmp.Or(e.Text, p.str("content", "text"))

	switch e.Kind {
	case "user_message", "user.message", "bot_message", "bot.message", "turn.started", "turn.running", "assistant.text.delta", "assistant_message", "assistant.message", "turn.waiting", "tool.started", "step.started":
		if e.TurnID != "" && !t.finishedTurns[e.TurnID] {
			t.turn = e.TurnID
			if main {
				if !m.turnRunning {
					m.turnStarted = time.Now()
				}
				m.turnRunning = true
				if e.Kind != "turn.waiting" {
					m.turnWaiting = false
					m.turnWaitReason = ""
				}
			}
		}
	}

	var cmds []tea.Cmd
	switch e.Kind {
	case "draft.reset":
		t.draft = ""
	case "user_message", "user.message":
		t.optimistic = ""
		isSteer := strings.Contains(text, "· steer ·")
		cleanUser := StripHumanProvenance(text)
		if isSteer {
			t.dropPendingSteer(cleanUser)
			t.append("steer", cleanUser)
		} else {
			t.append("user", cleanUser)
		}
	case "bot_message", "bot.message":
		if main && strings.Contains(text, "bot_batch_report") {
			m.synthesizing = true
			m.synthStarted = time.Now()
			if !m.turnRunning {
				m.turnRunning = true
				m.turnStarted = time.Now()
			}
		}
		t.append("bot", text)
	case "assistant.text.delta":
		if e.TurnID != "" && t.finishedTurns[e.TurnID] {
			return nil
		}
		t.draft += text
	case "assistant_message", "assistant.message":
		body := cmp.Or(text, t.draft)
		t.draft = ""
		if body != "" {
			t.append("assistant", body)
		}
		for _, v := range p.list("tool_calls") {
			if c, ok := v.(map[string]any); ok {
				t.startTool(c, "")
			}
		}
	case "tool.started", "step.started":
		t.startTool(p, e.StepID)
	case "tool.completed", "step.completed", "tool_result", "tool.failed", "step.failed":
		tc, _ := t.finishTool(p, e.StepID, strings.HasSuffix(e.Kind, ".failed"))
		if tc.Name == "swarm_spawn" {
			m.updateWorkers(parse([]byte(tc.Output)), t.id)
		}
		if tc.Name == "bot_dispatch" {
			if !tc.IsError {
				if spawned := parseDispatchedBots(tc.Args, tc.Output); len(spawned) > 0 {
					t.turnDispatches = append(t.turnDispatches, spawned...)
					if main {
						m.dispatchedBots = append(m.dispatchedBots, spawned...)
					}
					cmds = append(cmds, dashTickCmd())
				}
			}
			cmds = append(cmds, m.fetchBots())
		}
	case "swarm.worker.updated", "worker.progress", "swarm.updated", "swarm_spawn":
		m.updateWorkers(p, t.id)
	case "inbox.opened", "interaction.opened":
		cmds = append(cmds, m.fetchInbox(main))
	case "turn.waiting":
		reason := p.str("reason")
		for _, tc := range t.liveTools {
			if !tc.Done && !tc.Waiting {
				tc.Waiting = true
				tc.WaitReason = reason
				if !tc.Started.IsZero() {
					tc.Elapsed = time.Since(tc.Started)
				}
			}
		}
		if main {
			m.turnWaiting = true
			m.turnWaitReason = reason
			if strings.EqualFold(reason, "BLOCKED_UNKNOWN") {
				m.notice = m.t(
					"⚠ 工具步骤状态未知 (BLOCKED_UNKNOWN) · 按 Ctrl+Y 打开 Needs You 处理",
					"⚠ Tool step state unknown (BLOCKED_UNKNOWN) · Press Ctrl+Y to open Needs You",
				)
			}
		}
		cmds = append(cmds, m.fetchInbox(main))
	case "turn.succeeded", "turn.completed", "turn.done", "turn.failed", "turn_failed", "turn.cancelled", "turn.canceled", "turn.paused":
		if t.turn != "" && e.TurnID != "" && e.TurnID != t.turn {
			return nil
		}
		if t.optimistic != "" {
			t.append("user", t.optimistic)
			t.optimistic = ""
		}
		if t.draft != "" {
			t.append("assistant", t.draft)
			t.draft = ""
		} else if text != "" && (len(t.rows) == 0 || t.rows[len(t.rows)-1].Text != text) {
			t.append("assistant", text)
		}
		failedTurn := !strings.Contains(e.Kind, "succeed") && e.Kind != "turn.completed" && e.Kind != "turn.done"
		for _, tc := range t.liveTools {
			tc.Done = true
			if !tc.Waiting || tc.Elapsed == 0 {
				tc.Elapsed = time.Since(tc.Started)
			}
			tc.Waiting = false
			tc.WaitReason = ""
			if failedTurn {
				tc.IsError = true
				if tc.Output == "" {
					tc.Output = e.Kind
				}
			}
			t.rows = append(t.rows, HistoryEntry{Tool: tc})
		}
		t.liveTools = nil
		t.pendingSteers = nil
		if len(t.turnDispatches) > 0 {
			t.append("dispatch_card", encodeDispatchCard(t.turnDispatches))
			t.turnDispatches = nil
		}
		if footer := m.renderTurnFooter(e.Kind, p); footer != "" && main {
			t.append("footer", footer)
		}
		t.lastFinished = cmp.Or(e.TurnID, t.turn)
		if t.lastFinished != "" {
			if t.finishedTurns == nil {
				t.finishedTurns = map[string]bool{}
			}
			t.finishedTurns[t.lastFinished] = true
		}
		t.turn = ""
		if main {
			wasSynth := m.synthesizing
			m.turnRunning = false
			m.turnWaiting = false
			m.turnWaitReason = ""
			m.synthesizing = false
			m.synthStarted = time.Time{}
			m.turnStarted = time.Time{}
			m.cancelPending = false
			if wasSynth {
				m.dispatchedBots = nil
			}
			if msg := p.str("error", "reason", "message"); msg != "" {
				m.notice = msg
			} else if !failedTurn {
				m.notice = ""
			} else {
				m.notice = e.Kind
			}
		}
	}
	return tea.Batch(cmds...)
}
