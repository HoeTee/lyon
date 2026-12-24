package tui

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/king-ly01/lyon-harness/internal/store"
	"github.com/king-ly01/lyon-harness/internal/ui"
	"golang.org/x/term"
)

type Focus int

const (
	FocusInput Focus = iota
	FocusSidebar
)

type dispatchedBotInfo struct {
	BotID   string `json:"bot_id,omitempty"`
	Slug    string `json:"slug"`
	Task    string `json:"task,omitempty"`
	Created bool   `json:"created,omitempty"`
}

type thread struct {
	id, turn, lastFinished, draft, optimistic string
	cursor                                    int64
	finishedTurns                             map[string]bool
	pendingSteers                             []string
	turnDispatches                            []dispatchedBotInfo
	rows                                      []HistoryEntry
	liveTools                                 []*ToolCallView
	cancel                                    context.CancelFunc
}

type dashTickMsg struct{}

func dashTickCmd() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return dashTickMsg{} })
}

type deltaFlushMsg struct{}

func deltaFlushCmd() tea.Cmd {
	return tea.Tick(50*time.Millisecond, func(time.Time) tea.Msg { return deltaFlushMsg{} })
}

type AppModel struct {
	InitSnapshot
	ctx                                    context.Context
	backend                                Backend
	send                                   func(tea.Msg)
	main, peek                             *thread
	workerRole                             string
	peekIsBot                              bool
	workers                                []worker
	width, height, sideIndex               int
	focus                                  Focus
	sidebarCollapsed                       bool
	panelOpen, expanded, turnRunning, busy bool
	turnWaiting                            bool
	turnWaitReason                         string
	confirmDeleteBotID                     string
	cancelPending                          bool
	synthesizing                           bool
	synthStarted                           time.Time
	dispatchedBots                         []dispatchedBotInfo
	deltaDirty, deltaFlushScheduled        bool
	followBottom                           bool
	vp                                     viewport.Model
	sideRowMap                             []int
	panelRowMap                            map[int]int
	dashRowMap                             map[int]int
	modelTargetBotID                       string
	input                                  composer
	unreadDone                             map[string]bool
	spin                                   spinner.Model
	styles                                 Styles
	history                                []string
	histIndex, menuIndex                   int
	savedInput, notice                     string
	modal                                  string
	options                                []PickerOption
	selected                               int
	settingsIdx                            int
	threadAutoApprove                      map[string]bool
	exitMessage                            string
	answer                                 textinput.Model
	newBotSlug                             textinput.Model
	newBotInstr                            textinput.Model
	newBotField                            int
	connect                                connectState
	market                                 marketState
	skillModal                             skillModalState
	mcpModal                               mcpModalState
	inboxVersion, botsVersion              int
	resolving                              string
	turnStarted                            time.Time
	usage                                  store.UsageSnapshot
	cursorTarget                           *cursorTarget
	cursorSync                             func()
	lastComposerRows                       int
	quitConfirmUntil                       time.Time
	now                                    func() time.Time
}

const doubleCtrlCQuitWindow = 2 * time.Second

func (m *AppModel) nowTime() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func RunApp(ctx context.Context, b Backend) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s, err := b.InitialState(ctx)
	if err != nil {
		return err
	}
	m := NewAppModel(ctx, b, s)
	if tw, th, err := term.GetSize(int(os.Stdout.Fd())); err == nil && tw > 0 && th > 0 {
		m.resize(tw, th)
	}
	cw := newCursorSyncWriter(os.Stdout, m.cursorTarget)
	m.cursorSync = cw.Sync
	defer cw.Cleanup()
	// Grok Bot AltScreen Multi-Bot Workbench:
	// - Persistent Left Sidebar (width >= 96) with live Bots, Swarm Workers, and [+ 新建 Bot] (Ctrl+N)
	// - Auto-collapses cleanly on narrow windows (< 96 cols) with Herdr top strip + Ctrl+B drawer
	// - Mouse click in Left Sidebar switches Bot/Worker; mouse wheel / trackpad scrolls chat smoothly
	// - Absolute hardware cursor positioning in AltScreen so Windows/macOS CJK IME tracks typing accurately
	// - Copy via Shift+drag (Windows Terminal / iTerm2) or /copy (OSC-52)
	p := tea.NewProgram(m, tea.WithContext(ctx), tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithOutput(cw))
	m.send = p.Send
	_, err = p.Run()
	if err == nil && strings.TrimSpace(m.exitMessage) != "" {
		_, _ = fmt.Fprintln(os.Stdout, strings.TrimSpace(m.exitMessage))
	}
	return err
}

func NewAppModel(ctx context.Context, b Backend, s InitSnapshot) *AppModel {
	in := newComposer("› ", "Message "+botDisplayName(s.Slug, strings.EqualFold(clean(s.Slug), "main"))+"  ·  / commands  ·  Shift+Enter 换行")

	ans := textinput.New()
	ans.Prompt = "› "
	ans.Cursor.SetMode(cursor.CursorStatic)

	slugIn := textinput.New()
	slugIn.Prompt = "名称 @ "
	slugIn.Placeholder = "例如 security、coding、reviewer"
	slugIn.CharLimit = 32
	slugIn.Cursor.SetMode(cursor.CursorStatic)

	instrIn := textinput.New()
	instrIn.Prompt = "人设   "
	instrIn.Placeholder = "可选：例如 专攻安全审计与风险分析"
	instrIn.CharLimit = 240
	instrIn.Cursor.SetMode(cursor.CursorStatic)

	vp := viewport.New(70, 20)
	vp.MouseWheelEnabled = false // handled explicitly so sidebar & right pane scroll independently

	m := &AppModel{
		ctx:               ctx,
		backend:           b,
		InitSnapshot:      s,
		width:             108,
		height:            30,
		sidebarCollapsed:  true, // Wide screen starts clean; Ctrl+B toggles detailed left pane open/closed
		followBottom:      true,
		vp:                vp,
		input:             in,
		unreadDone:        map[string]bool{},
		threadAutoApprove: map[string]bool{},
		answer:            ans,
		newBotSlug:        slugIn,
		newBotInstr:       instrIn,
		spin:              spinner.New(spinner.WithSpinner(spinner.Dot)),
		styles:            NewStyles(s.Theme),
		cursorTarget:      &cursorTarget{},
	}
	m.main = &thread{id: s.ThreadID}
	if s.AutoApprove && s.ThreadID != "" {
		m.threadAutoApprove[s.ThreadID] = true
	}
	m.main.replace(s.History)
	m.History = nil
	m.syncInputPlaceholder()
	m.resize(m.width, m.height)
	return m
}

func (m *AppModel) isAutoApproveActive() bool {
	if m.main == nil || m.main.id == "" {
		return m.AutoApprove
	}
	return m.threadAutoApprove[m.main.id]
}

func (m *AppModel) resize(w, h int) {
	m.width = max(32, w)
	m.height = max(12, h)
	m.input.SetWidth(max(10, m.chatWidth()))
	m.answer.Width = max(10, min(60, m.width-12))
	m.newBotSlug.Width = max(10, min(52, m.width-16))
	m.newBotInstr.Width = max(10, min(52, m.width-16))
	if m.sidebarVisible() {
		m.panelOpen = false
	} else if m.focus == FocusSidebar && !m.panelOpen {
		m.focus = FocusInput
		m.input.Focus()
	}
	m.refreshViewport()
	m.syncCursorTarget()
}

func (t *thread) replace(rows []HistoryEntry) {
	t.rows = rows
	t.draft = ""
	t.liveTools = nil
	t.pendingSteers = nil
	t.cursor = 0
	for _, r := range rows {
		t.cursor = max(t.cursor, r.Seq)
	}
}

func (m *AppModel) current() *thread {
	if m.peek != nil {
		return m.peek
	}
	return m.main
}

func (m *AppModel) Init() tea.Cmd {
	send, b, ctx := m.send, m.backend, m.ctx
	return tea.Batch(
		m.spin.Tick,
		m.stream(m.main, false),
		func() tea.Msg {
			if send != nil {
				b.StartPlane1(ctx, func(e FeedMsg) { send(e) })
			}
			return nil
		},
	)
}

type incoming struct {
	target *thread
	event  ThreadMsg
}
type loaded struct {
	target *thread
	rows   []HistoryEntry
	err    error
}

func (m *AppModel) stream(t *thread, load bool) tea.Cmd {
	ctx, cancel := context.WithCancel(m.ctx)
	t.cancel = cancel
	b, id, send, cursor := m.backend, t.id, m.send, t.cursor
	return func() tea.Msg {
		if load {
			rows, err := b.LoadThreadHistory(ctx, id, 100)
			return loaded{t, rows, err}
		}
		if send == nil {
			return nil
		}
		b.StartThreadStream(ctx, id, cursor, func(e ThreadMsg) {
			if ctx.Err() == nil {
				send(incoming{t, e})
			}
		})
		return nil
	}
}

func (m *AppModel) leavePeek() {
	if m.peek != nil {
		if m.peek.cancel != nil {
			m.peek.cancel()
		}
		m.peek = nil
		m.peekIsBot = false
		m.workerRole = ""
		m.followBottom = true
	}
}

func (m *AppModel) openWorker(w worker) tea.Cmd {
	if w.thread == "" {
		m.notice = m.t("工兵线程尚未就绪", "Worker thread is not ready yet")
		return nil
	}
	m.leavePeek()
	m.panelOpen = false
	m.confirmDeleteBotID = ""
	delete(m.unreadDone, w.id)
	m.peek = &thread{id: w.thread}
	m.peekIsBot = false
	m.workerRole = w.role
	m.followBottom = true
	if m.sidebarVisible() {
		m.setFocus(FocusSidebar)
	} else {
		m.setFocus(FocusInput)
	}
	m.refreshViewport()
	return m.stream(m.peek, true)
}

func (m *AppModel) openBotPeek(bt BotItem) tea.Cmd {
	if bt.ThreadID == "" {
		m.notice = m.t("该 Bot 线程尚未就绪", "Bot thread is not ready yet")
		return nil
	}
	m.leavePeek()
	m.panelOpen = false
	m.confirmDeleteBotID = ""
	delete(m.unreadDone, bt.ID)
	m.peek = &thread{id: bt.ThreadID}
	m.peekIsBot = true
	m.workerRole = botDisplayName(bt.Slug, bt.IsPrimary)
	m.followBottom = true
	if m.sidebarVisible() {
		m.setFocus(FocusSidebar)
	} else {
		m.setFocus(FocusInput)
	}
	m.refreshViewport()
	return m.stream(m.peek, true)
}

func (m *AppModel) setFocus(f Focus) tea.Cmd {
	m.focus = f
	if f == FocusInput && m.modal == "" && m.peek == nil {
		m.input.Focus()
		return nil
	}
	m.input.Blur()
	return nil
}

func (m *AppModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch x := msg.(type) {
	case tea.WindowSizeMsg:
		m.resize(x.Width, x.Height)
	case spinner.TickMsg:
		m.spin, cmd = m.spin.Update(x)
		if (m.turnRunning && !m.turnWaiting) || m.synthesizing || m.peek != nil || m.hasActiveWorkers() || m.hasWorkingBots() || m.hasActiveDispatchedBots() {
			m.refreshViewport()
		}
	case deltaFlushMsg:
		m.deltaFlushScheduled = false
		if m.deltaDirty {
			m.deltaDirty = false
			m.refreshViewport()
		}
	case dashTickMsg:
		if m.sidebarVisible() || m.modal == "bots_dashboard" || m.hasActiveDispatchedBots() || m.hasWorkingBots() {
			cmd = tea.Batch(m.fetchBots(), dashTickCmd())
		}
	case tea.MouseMsg:
		cmd = m.mouse(x)
	case tea.KeyMsg:
		m.deltaDirty = false
		cmd = m.key(x)
		m.refreshViewport()
	case loaded:
		if x.target != m.main && x.target != m.peek {
			return m, nil
		}
		if x.target.cancel != nil {
			x.target.cancel()
		}
		x.target.replace(x.rows)
		if x.err != nil {
			m.notice = x.err.Error()
		}
		m.followBottom = true
		m.refreshViewport()
		cmd = m.stream(x.target, false)
	case incoming:
		if x.target == m.main || x.target == m.peek {
			cmd = m.threadEvent(x.target, x.event)
			if x.event.Kind == "assistant.text.delta" {
				m.deltaDirty = true
				if !m.deltaFlushScheduled {
					m.deltaFlushScheduled = true
					cmd = tea.Batch(cmd, deltaFlushCmd())
				}
			} else {
				m.deltaDirty = false
				m.refreshViewport()
			}
		}
	case ThreadMsg:
		if x.ThreadID == m.current().id || x.ThreadID == "" {
			cmd = m.threadEvent(m.current(), x)
		} else if x.ThreadID == m.main.id {
			cmd = m.threadEvent(m.main, x)
		}
		if x.Kind == "assistant.text.delta" {
			m.deltaDirty = true
			if !m.deltaFlushScheduled {
				m.deltaFlushScheduled = true
				cmd = tea.Batch(cmd, deltaFlushCmd())
			}
		} else {
			m.deltaDirty = false
			m.refreshViewport()
		}
	case FeedMsg:
		cmd = m.feed(x)
		m.refreshViewport()
	case result:
		cmd = x(m)
		m.refreshViewport()
	default:
		if seq, ok := msg.(fmt.Stringer); ok && seq.String() == "?CSI[49 48 53 59 53 117]?" {
			cmd = m.drawer()
		} else if m.modal == "answer" {
			m.answer, cmd = m.answer.Update(msg)
		} else if m.modal == "new_bot" {
			if m.newBotField == 0 {
				m.newBotSlug, cmd = m.newBotSlug.Update(msg)
			} else {
				m.newBotInstr, cmd = m.newBotInstr.Update(msg)
			}
		}
	}
	m.syncCursorTarget()
	return m, cmd
}

type result func(*AppModel) tea.Cmd

func (m *AppModel) mouse(ev tea.MouseMsg) tea.Cmd {
	if m.modal == "bots_dashboard" {
		items := m.targets()
		switch ev.Button {
		case tea.MouseButtonWheelUp:
			if len(items) > 0 {
				m.sideIndex = max(0, m.sideIndex-1)
			}
		case tea.MouseButtonWheelDown:
			if len(items) > 0 {
				m.sideIndex = min(len(items)-1, m.sideIndex+1)
			}
		case tea.MouseButtonLeft:
			if ev.Action == tea.MouseActionPress {
				if idx, ok := m.dashRowMap[ev.Y]; ok && idx >= 0 && idx < len(items) {
					m.sideIndex = idx
					return m.activateDashboardItem()
				}
				// Clicking outside dashboard items does NOT dismiss the dashboard (use Esc or Ctrl+B).
			}
		}
		return nil
	}
	if m.modal != "" {
		return nil
	}
	// P0 #6: Wire narrow-screen Ctrl+B overlay panel mouse scroll & row click via m.panelRowMap.
	if !m.sidebarVisible() && m.panelOpen {
		items := m.targets()
		switch ev.Button {
		case tea.MouseButtonWheelUp:
			m.confirmDeleteBotID = ""
			if len(items) > 0 {
				m.sideIndex = max(0, m.sideIndex-1)
			}
		case tea.MouseButtonWheelDown:
			m.confirmDeleteBotID = ""
			if len(items) > 0 {
				m.sideIndex = min(len(items)-1, m.sideIndex+1)
			}
		case tea.MouseButtonLeft:
			if ev.Action == tea.MouseActionPress {
				m.confirmDeleteBotID = ""
				if idx, ok := m.panelRowMap[ev.Y]; ok && idx >= 0 && idx < len(items) {
					m.sideIndex = idx
					return m.selectSide()
				}
				m.panelOpen = false
				return m.setFocus(FocusInput)
			}
		}
		return nil
	}
	sw := m.sidebarWidth()
	inSidebar := sw > 0 && ev.X < sw
	switch ev.Button {
	case tea.MouseButtonWheelUp:
		if inSidebar {
			m.confirmDeleteBotID = ""
			items := m.targets()
			if len(items) > 0 {
				m.sideIndex = max(0, m.sideIndex-1)
			}
			return nil
		}
		m.vp.LineUp(3)
		m.followBottom = m.vp.AtBottom()
		return nil
	case tea.MouseButtonWheelDown:
		if inSidebar {
			m.confirmDeleteBotID = ""
			items := m.targets()
			if len(items) > 0 {
				m.sideIndex = min(len(items)-1, m.sideIndex+1)
			}
			return nil
		}
		m.vp.LineDown(3)
		m.followBottom = m.vp.AtBottom()
		return nil
	case tea.MouseButtonLeft:
		if ev.Action != tea.MouseActionPress {
			return nil
		}
		if inSidebar {
			m.confirmDeleteBotID = ""
			if ev.Y == 0 {
				return m.openBotsDashboard()
			}
			if idx := m.sideRowTarget(ev.Y); idx >= 0 {
				m.sideIndex = idx
				return m.selectSide()
			}
			return m.setFocus(FocusSidebar)
		}
		m.confirmDeleteBotID = ""
		return m.setFocus(FocusInput)
	}
	return nil
}

func (m *AppModel) copyLastReply() {
	t := m.current()
	var text string
	for i := len(t.rows) - 1; i >= 0; i-- {
		if t.rows[i].Tool == nil && t.rows[i].Role != "user" && t.rows[i].Role != "steer" && strings.TrimSpace(t.rows[i].Text) != "" {
			text = t.rows[i].Text
			break
		}
	}
	if text == "" {
		text = strings.TrimSpace(t.draft)
	}
	if text == "" {
		m.notice = "暂无可复制的回复"
		return
	}
	seq := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
	if tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0); err == nil {
		_, _ = tty.WriteString(seq)
		_ = tty.Close()
	} else {
		_, _ = os.Stdout.WriteString(seq)
	}
	m.notice = fmt.Sprintf("已复制最新回复到剪贴板 (%d 字)", len([]rune(text)))
}

func (m *AppModel) key(k tea.KeyMsg) tea.Cmd {
	key := k.String()
	// P0 #2: Only ctrl+c is handled before modal dispatch, and it closes an open modal FIRST.
	if key == "ctrl+c" {
		if m.modal != "" {
			m.quitConfirmUntil = time.Time{}
			m.modal = ""
			m.modelTargetBotID = ""
			return m.setFocus(FocusInput)
		}
		if m.turnRunning {
			m.quitConfirmUntil = time.Time{}
			return m.cancelTurn()
		}
		if m.panelOpen {
			m.quitConfirmUntil = time.Time{}
			m.panelOpen = false
			return m.setFocus(FocusInput)
		}
		if m.input.Value() != "" {
			m.quitConfirmUntil = time.Time{}
			m.input.Reset()
			return nil
		}
		now := m.nowTime()
		if !m.quitConfirmUntil.IsZero() && !now.After(m.quitConfirmUntil) {
			m.quitConfirmUntil = time.Time{}
			return tea.Quit
		}
		m.quitConfirmUntil = now.Add(doubleCtrlCQuitWindow)
		m.notice = m.t("再按一次 Ctrl+C 退出", "Press Ctrl+C again to exit")
		return nil
	}
	m.quitConfirmUntil = time.Time{}
	if m.modal != "" {
		return m.modalKey(k)
	}
	// Global shortcuts ONLY run outside modals so Shift+Tab / Ctrl+B / Ctrl+N / Ctrl+Y / Ctrl+O never hijack forms.
	switch key {
	case "shift+tab":
		return m.toggleAutoApprove("")
	case "ctrl+y":
		m.panelOpen = false
		return m.drawer()
	case "ctrl+n":
		m.panelOpen = false
		return m.openNewBotModal()
	case "ctrl+b":
		m.confirmDeleteBotID = ""
		if m.width >= 96 {
			m.panelOpen = false
			if !m.sidebarCollapsed && m.focus == FocusSidebar {
				// Already focused on the left pane -> collapse sidebar and return to chat input.
				m.sidebarCollapsed = true
				m.setFocus(FocusInput)
				m.resize(m.width, m.height)
				return nil
			}
			// Either sidebar was collapsed, OR sidebar is visible while focus is in chat input:
			// open (if needed) and move focus straight onto the left pane!
			m.sidebarCollapsed = false
			items := m.targets()
			if m.sideIndex < 0 || m.sideIndex >= len(items) {
				m.sideIndex = 0
			}
			for i, it := range items {
				if it.bot != "" && it.bot == m.BotID {
					m.sideIndex = i
					break
				}
			}
			m.setFocus(FocusSidebar)
			m.resize(m.width, m.height)
			return tea.Batch(m.fetchBots(), dashTickCmd())
		}
		m.panelOpen = !m.panelOpen
		if m.panelOpen {
			items := m.targets()
			m.sideIndex = min(m.sideIndex, max(0, len(items)-1))
			for i, it := range items {
				if it.bot != "" && it.bot == m.BotID {
					m.sideIndex = i
					break
				}
			}
			m.setFocus(FocusSidebar)
			return m.fetchBots()
		}
		return m.setFocus(FocusInput)
	case "ctrl+o":
		m.expanded = !m.expanded
		if m.expanded {
			m.notice = "工具详情已展开"
		} else {
			m.notice = "工具详情已折叠"
		}
		return nil
	}
	// Chat viewport scrolling keys (available anytime outside modals)
	switch key {
	case "pgup":
		m.vp.ViewUp()
		m.followBottom = m.vp.AtBottom()
		return nil
	case "pgdown":
		m.vp.ViewDown()
		m.followBottom = m.vp.AtBottom()
		return nil
	case "alt+up":
		m.vp.LineUp(3)
		m.followBottom = m.vp.AtBottom()
		return nil
	case "alt+down":
		m.vp.LineDown(3)
		m.followBottom = m.vp.AtBottom()
		return nil
	case "end":
		if m.focus == FocusSidebar || m.input.Value() == "" {
			m.vp.GotoBottom()
			m.followBottom = true
			return nil
		}
	}
	if key == "esc" {
		if m.confirmDeleteBotID != "" {
			m.confirmDeleteBotID = ""
			m.notice = m.t("已取消删除 Bot", "Bot deletion cancelled")
			return nil
		}
		if m.panelOpen {
			m.panelOpen = false
			return m.setFocus(FocusInput)
		}
		if m.peek != nil {
			role := m.workerRole
			m.leavePeek()
			m.notice = m.t("已退出查看 ", "Exited inspect ") + clean(role) + m.t("，回到 ", ", back to ") + m.activeBotLabel()
			if m.focus == FocusSidebar && m.sidebarVisible() {
				return nil
			}
			return m.setFocus(FocusInput)
		}
		if m.focus == FocusSidebar {
			return m.setFocus(FocusInput)
		}
		if len(m.menu()) > 0 {
			m.input.Reset()
		}
		return nil
	}
	if key == "tab" {
		m.confirmDeleteBotID = ""
		if menu := m.menu(); len(menu) > 0 && m.focus == FocusInput {
			choice := menu[m.menuIndex]
			suffix := ""
			if choice.TakesArg {
				suffix = " "
			}
			m.input.SetValue(choice.Name + suffix)
			m.input.CursorEnd()
			return nil
		}
		if m.sidebarVisible() {
			if m.focus == FocusSidebar {
				return m.setFocus(FocusInput)
			}
			m.sideIndex = min(m.sideIndex, max(0, len(m.targets())-1))
			return m.setFocus(FocusSidebar)
		}
		if m.panelOpen {
			if m.focus == FocusSidebar {
				return m.setFocus(FocusInput)
			}
			return m.setFocus(FocusSidebar)
		}
		if strings.TrimSpace(m.input.Value()) == "" {
			m.panelOpen = true
			m.sideIndex = min(m.sideIndex, max(0, len(m.targets())-1))
			return m.setFocus(FocusSidebar)
		}
		return nil
	}
	if m.panelOpen || (m.focus == FocusSidebar && m.sidebarVisible()) {
		items := m.targets()
		switch key {
		case "up", "k":
			m.confirmDeleteBotID = ""
			if len(items) > 0 {
				m.sideIndex = (m.sideIndex - 1 + len(items)) % len(items)
			}
		case "down", "j":
			m.confirmDeleteBotID = ""
			if len(items) > 0 {
				m.sideIndex = (m.sideIndex + 1) % len(items)
			}
		case "n":
			m.confirmDeleteBotID = ""
			m.panelOpen = false
			return m.openNewBotModal()
		case "v":
			m.confirmDeleteBotID = ""
			if m.sideIndex >= 0 && m.sideIndex < len(items) {
				item := items[m.sideIndex]
				if item.bot != "" {
					if bt := m.findBotByID(item.bot); bt != nil {
						return m.openBotPeek(*bt)
					}
				} else if item.worker != nil {
					return m.openWorker(*item.worker)
				}
			}
		case "d", "delete":
			if m.busy || m.sideIndex < 0 || m.sideIndex >= len(items) {
				return nil
			}
			item := items[m.sideIndex]
			if item.bot == "" {
				m.confirmDeleteBotID = ""
				return nil
			}
			bt := m.findBotByID(item.bot)
			if bt == nil {
				m.confirmDeleteBotID = ""
				return nil
			}
			if bt.IsPrimary || strings.EqualFold(clean(bt.Slug), "main") {
				m.confirmDeleteBotID = ""
				m.notice = m.t("主 Bot (Lyon Bruv) 不能删除", "Primary Bot (Lyon Bruv) cannot be deleted")
				return nil
			}
			if m.confirmDeleteBotID == bt.ID {
				m.confirmDeleteBotID = ""
				m.panelOpen = false
				m.notice = m.t("正在删除 @", "Deleting @") + clean(bt.Slug) + "…"
				return m.fallback("/bot rm " + bt.ID)
			}
			m.confirmDeleteBotID = bt.ID
			m.notice = m.t(
				"再次按 d / Enter 确认删除 @"+clean(bt.Slug)+"，按 Esc 取消",
				"Press d / Enter again to confirm deleting @"+clean(bt.Slug)+", Esc to cancel",
			)
		case "enter":
			if m.sideIndex >= 0 && m.sideIndex < len(items) && items[m.sideIndex].bot != "" && m.confirmDeleteBotID != "" && m.confirmDeleteBotID == items[m.sideIndex].bot {
				bt := m.findBotByID(items[m.sideIndex].bot)
				m.confirmDeleteBotID = ""
				m.panelOpen = false
				if bt != nil {
					m.notice = m.t("正在删除 @", "Deleting @") + clean(bt.Slug) + "…"
					return m.fallback("/bot rm " + bt.ID)
				}
				return nil
			}
			m.confirmDeleteBotID = ""
			return m.selectSide()
		}
		return nil
	}
	if m.peek != nil {
		return nil
	}
	menu := m.menu()
	switch key {
	case "up", "down":
		step := 1
		if key == "up" {
			step = -1
		}
		if len(menu) > 0 {
			m.menuIndex = (m.menuIndex + step + len(menu)) % len(menu)
			return nil
		}
		if m.input.MoveVertical(step) {
			return nil
		}
		if len(m.history) == 0 {
			return nil
		}
		if m.histIndex == len(m.history) {
			m.savedInput = m.input.Value()
		}
		m.histIndex = max(0, min(len(m.history), m.histIndex+step))
		s := m.savedInput
		if m.histIndex < len(m.history) {
			s = m.history[m.histIndex]
		}
		m.input.SetValue(s)
		m.input.CursorEnd()
		return nil
	case "enter":
		if m.busy {
			return nil
		}
		line := strings.TrimSpace(m.input.Value())
		if line == "" {
			return nil
		}
		if len(menu) > 0 && !strings.EqualFold(line, "/local") && !strings.EqualFold(line, "/cloud") {
			choice := menu[m.menuIndex]
			line = choice.Name
			if choice.TakesArg {
				m.input.SetValue(line + " ")
				m.input.CursorEnd()
				return nil
			}
		}
		if line == "/" {
			line = "/help"
		}
		if m.turnRunning && !strings.HasPrefix(line, "/") {
			if m.main.turn == "" {
				m.notice = "当前 Turn 尚未分配 ID · Ctrl+C 可取消"
				return nil
			}
			m.history = append(m.history, line)
			m.histIndex = len(m.history)
			m.menuIndex = 0
			m.input.Reset()
			m.notice = ""
			m.followBottom = true
			return m.steer(line)
		}
		m.history = append(m.history, line)
		m.histIndex = len(m.history)
		m.menuIndex = 0
		m.input.Reset()
		m.notice = ""
		m.followBottom = true
		if strings.HasPrefix(line, "/") {
			return m.slash(line)
		}
		return m.submit(line)
	}
	m.menuIndex = 0
	m.input.Update(k)
	return nil
}

func (m *AppModel) menu() []ui.SlashCommand {
	s := strings.ToLower(m.input.Value())
	if m.focus != FocusInput || !strings.HasPrefix(s, "/") || strings.ContainsAny(s, " \t\n") {
		return nil
	}
	return ui.FuzzyMatchCommands(s, m.Commands)
}

func (m *AppModel) submit(line string) tea.Cmd {
	m.busy = true
	m.turnRunning = true
	m.turnStarted = time.Now()
	t := m.main
	t.optimistic = line
	t.liveTools = nil
	ctx, b, id, mode := m.ctx, m.backend, t.id, m.Workspace.Mode
	return func() tea.Msg {
		v, err := b.SubmitTurn(ctx, id, line, mode)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if t != m.main {
				return nil
			}
			if err != nil {
				m.notice = err.Error()
				m.turnRunning = false
				m.turnStarted = time.Time{}
				t.optimistic = ""
				m.cancelPending = false
				if m.input.Value() == "" {
					m.input.SetValue(line)
				}
				return nil
			}
			if t.lastFinished != v.TurnID {
				if m.cancelPending {
					m.cancelPending = false
					if t.finishedTurns == nil {
						t.finishedTurns = map[string]bool{}
					}
					t.finishedTurns[v.TurnID] = true
					t.lastFinished = v.TurnID
					return func() tea.Msg {
						_ = b.CancelTurn(ctx, id, v.TurnID)
						return nil
					}
				}
				t.turn = v.TurnID
				m.turnRunning = true
			}
			return nil
		})
	}
}

func (t *thread) dropPendingSteer(line string) {
	for i, s := range t.pendingSteers {
		if s == line {
			t.pendingSteers = append(t.pendingSteers[:i], t.pendingSteers[i+1:]...)
			return
		}
	}
}

func (m *AppModel) steer(line string) tea.Cmd {
	ctx, b, id, turn := m.ctx, m.backend, m.main.id, m.main.turn
	t := m.main
	t.pendingSteers = append(t.pendingSteers, line)
	m.notice = "正在发送 Steer…"
	return func() tea.Msg {
		err := b.SteerTurn(ctx, id, turn, line)
		return result(func(m *AppModel) tea.Cmd {
			if err != nil {
				t.dropPendingSteer(line)
				// If the turn already finished right as the user pressed Enter, seamlessly submit as a new Turn!
				if strings.Contains(err.Error(), "TURN_ALREADY_TERMINAL") || strings.Contains(err.Error(), "409") || strings.Contains(err.Error(), "already finished") {
					if t == m.main {
						m.turnRunning = false
						m.turnStarted = time.Time{}
						t.turn = ""
						if t.finishedTurns == nil {
							t.finishedTurns = map[string]bool{}
						}
						if turn != "" {
							t.finishedTurns[turn] = true
						}
						m.notice = ""
						return m.submit(line)
					}
				}
				m.notice = "Steer 失败: " + err.Error()
			} else {
				m.notice = "Steer 已入队，将在本步完成后切入"
			}
			return nil
		})
	}
}

func (m *AppModel) cancelTurn() tea.Cmd {
	ctx, b, t := m.ctx, m.backend, m.main
	id, turn := t.id, t.turn

	// Optimistically freeze the UI immediately so Ctrl+C stops streaming in <1ms
	// without waiting for buffered SSE deltas to drain.
	if t.optimistic != "" {
		t.append("user", t.optimistic)
		t.optimistic = ""
	}
	if strings.TrimSpace(t.draft) != "" {
		t.append("assistant", t.draft+"\n\n_[已中断]_")
		t.draft = ""
	} else {
		t.append("notice", "── × 已中断当前回复")
	}
	for _, tc := range t.liveTools {
		tc.Done = true
		tc.IsError = true
		if tc.Output == "" {
			tc.Output = "cancelled"
		}
		tc.Elapsed = time.Since(tc.Started)
		t.rows = append(t.rows, HistoryEntry{Tool: tc})
	}
	t.liveTools = nil
	t.pendingSteers = nil
	t.turnDispatches = nil
	if turn != "" {
		if t.finishedTurns == nil {
			t.finishedTurns = map[string]bool{}
		}
		t.finishedTurns[turn] = true
		t.lastFinished = turn
	}
	t.turn = ""
	m.turnRunning = false
	m.synthesizing = false
	m.synthStarted = time.Time{}
	m.turnStarted = time.Time{}
	m.busy = false
	m.deltaDirty = false

	if turn == "" {
		m.cancelPending = true
		m.notice = "已中断（正在通知后端取消）"
		return nil
	}
	m.cancelPending = false
	m.notice = "已中断当前回复"
	return func() tea.Msg {
		err := b.CancelTurn(ctx, id, turn)
		return result(func(m *AppModel) tea.Cmd {
			if err != nil && !strings.Contains(err.Error(), "TURN_ALREADY_TERMINAL") && !strings.Contains(err.Error(), "409") {
				m.notice = "取消请求失败: " + err.Error()
			}
			return nil
		})
	}
}
