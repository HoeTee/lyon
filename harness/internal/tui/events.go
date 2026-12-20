package tui

import (
	"cmp"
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
			if open && m.resolving == "" {
				for i, it := range items {
					if it.ThreadID == m.main.id && it.Kind != "UNKNOWN_RECONCILE" {
						m.selected = i
						m.modal = "drawer"
						m.panelOpen = false
						if m.AutoApprove && it.AutoAllowed && it.Kind == "APPROVAL" && m.turnRunning {
							return m.resolve(it, "ALLOW_ONCE", "")
						}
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
	tc.Elapsed = time.Since(tc.Started)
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
			m.turnRunning = e.Text == "RUNNING" || e.Text == "WAITING" || e.Text == "QUEUED"
			if e.Text == "WAITING" {
				return m.fetchInbox(true)
			}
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
	case "user_message", "user.message", "turn.started", "turn.running", "assistant.text.delta", "assistant_message", "assistant.message", "turn.waiting", "tool.started", "step.started":
		if e.TurnID != "" {
			t.turn = e.TurnID
			if main {
				if !m.turnRunning {
					m.turnStarted = time.Now()
				}
				m.turnRunning = true
			}
		}
	}

	var cmds []tea.Cmd
	switch e.Kind {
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
		t.append("bot", text)
	case "assistant.text.delta":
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
			cmds = append(cmds, m.fetchBots())
		}
	case "swarm.worker.updated", "worker.progress", "swarm.updated", "swarm_spawn":
		m.updateWorkers(p, t.id)
	case "inbox.opened", "interaction.opened", "turn.waiting":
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
			tc.Elapsed = time.Since(tc.Started)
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
			m.turnRunning = false
			m.turnStarted = time.Time{}
			m.cancelPending = false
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
