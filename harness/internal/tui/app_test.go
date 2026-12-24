package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	xterm "github.com/charmbracelet/x/term"
	"github.com/king-ly01/lyon-harness/internal/store"
	"github.com/king-ly01/lyon-harness/internal/ui"
)

type fakeBackend struct {
	models                                      []PickerOption
	inbox                                       []InboxItem
	history                                     map[string][]HistoryEntry
	resolvedID, resolvedDecision, switchedModel string
	reconciledThread, reconciledStep, reconciledDecision, reconciledReason string
	slashLines, cancelled, streamed             []string
	submitted, steered                          []string
	createdBots                                 []string
}

func (f *fakeBackend) InitialState(context.Context) (InitSnapshot, error) { return InitSnapshot{}, nil }
func (f *fakeBackend) ListBots(context.Context) ([]BotItem, error)        { return nil, nil }
func (f *fakeBackend) CreateBot(_ context.Context, slug, instr string) (BotItem, error) {
	f.createdBots = append(f.createdBots, slug+":"+instr)
	return BotItem{ID: "bot_" + slug, Slug: slug, ThreadID: "th_" + slug, Status: "IDLE"}, nil
}
func (f *fakeBackend) ListInbox(context.Context) ([]InboxItem, error) { return f.inbox, nil }
func (f *fakeBackend) LoadThreadHistory(_ context.Context, id string, _ int) ([]HistoryEntry, error) {
	return f.history[id], nil
}
func (f *fakeBackend) StartPlane1(context.Context, func(FeedMsg)) {}
func (f *fakeBackend) StartThreadStream(_ context.Context, id string, _ int64, _ func(ThreadMsg)) {
	f.streamed = append(f.streamed, id)
}
func (f *fakeBackend) SubmitTurn(_ context.Context, _, input, _ string) (TurnStarted, error) {
	f.submitted = append(f.submitted, input)
	return TurnStarted{TurnID: "turn_1"}, nil
}
func (f *fakeBackend) SteerTurn(_ context.Context, _, turn, text string) error {
	f.steered = append(f.steered, turn+":"+text)
	return nil
}
func (f *fakeBackend) CancelTurn(_ context.Context, _, turn string) error {
	f.cancelled = append(f.cancelled, turn)
	return nil
}
func (f *fakeBackend) ResolveInbox(_ context.Context, id, decision, _, _ string) error {
	f.resolvedID, f.resolvedDecision = id, decision
	f.inbox = nil
	return nil
}
func (f *fakeBackend) ReconcileStep(_ context.Context, threadID, stepID, decision, reason string) error {
	f.reconciledThread, f.reconciledStep, f.reconciledDecision, f.reconciledReason = threadID, stepID, decision, reason
	f.inbox = nil
	return nil
}
func (f *fakeBackend) ListModels(context.Context) ([]PickerOption, error) { return f.models, nil }
func (f *fakeBackend) SwitchModel(_ context.Context, _, model string) error {
	f.switchedModel = model
	return nil
}
func (f *fakeBackend) SwitchWorkspaceMode(_ context.Context, mode string) (WorkspaceSummary, error) {
	return WorkspaceSummary{Mode: mode, ThreadID: "th_main"}, nil
}
func (f *fakeBackend) RunSlashFallback(_ context.Context, line string) (string, bool, error) {
	f.slashLines = append(f.slashLines, line)
	return "help output", false, nil
}

func app(t *testing.T) (*AppModel, *fakeBackend) {
	t.Helper()
	fb := &fakeBackend{
		models:  []PickerOption{{Label: "grok", Value: "grok"}},
		history: map[string][]HistoryEntry{"thr_w_1": {{Seq: 1, Role: "assistant", Text: "Worker findings"}}},
	}
	m := NewAppModel(context.Background(), fb, InitSnapshot{
		Session: Session{BotID: "bot_main", Slug: "main", ThreadID: "th_main", Model: "grok", Theme: ThemeEdge, Density: "rich", Workspace: WorkspaceSummary{Mode: "AUTO", Local: store.Workspace{Status: "ONLINE"}, Cloud: store.Workspace{Status: "RUNNING"}}},
		Bots:    []BotItem{{ID: "bot_main", Slug: "main", ThreadID: "th_main", IsPrimary: true, Status: "IDLE"}},
		Commands: []ui.SlashCommand{
			{Name: "/help", Description: "Help"},
			{Name: "/theme", Description: "Theme"},
			{Name: "/remember", Description: "Save", TakesArg: true},
		},
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	return m, fb
}

func press(m *AppModel, kind tea.KeyType, r ...rune) tea.Cmd {
	_, cmd := m.Update(tea.KeyMsg{Type: kind, Runes: r})
	return cmd
}

func run(m *AppModel, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			run(m, c)
		}
		return
	}
	if msg != nil {
		_, next := m.Update(msg)
		if next != nil {
			// Stop before spawning infinite stream goroutines
			_ = next
		}
	}
}

func TestHerdrStripAndNarrowCtrlBAndCtrlO(t *testing.T) {
	m, _ := app(t)
	// Narrow 72-column window (like user's screenshot!)
	m.Update(tea.WindowSizeMsg{Width: 72, Height: 24})
	m.Update(ThreadMsg{ThreadID: "th_main", Kind: "swarm.worker.updated", Payload: json.RawMessage(`{"job_id":"j1","worker_id":"w1","thread_id":"thr_w_1","role_desc":"语言设计","status":"RUNNING"}`)})

	// Herdr strip always visible at 72 cols!
	view := m.View()
	if !strings.Contains(view, "★ Lyon Bruv") || !strings.Contains(view, "语言设计") || !strings.Contains(view, "Ctrl+O 详情:关") {
		t.Fatalf("missing Herdr strip or Ctrl+O state on narrow window:\n%s", view)
	}

	// Ctrl+B opens compact Bot/Swarm panel on narrow 72-col window!
	press(m, tea.KeyCtrlB)
	view = m.View()
	if !m.panelOpen || !strings.Contains(view, "BOTS · SWARM") || !strings.Contains(view, "语言设计") {
		t.Fatalf("Ctrl+B failed to open narrow panel on 72-col window:\n%s", view)
	}

	// Select worker in Ctrl+B panel -> enters read-only peek mode!
	press(m, tea.KeyDown)
	cmd := press(m, tea.KeyEnter)
	if m.peek == nil || m.workerRole != "语言设计" || cmd == nil {
		t.Fatalf("failed to peek worker from Ctrl+B panel: peek=%v role=%q", m.peek, m.workerRole)
	}

	// Esc exits peek cleanly
	press(m, tea.KeyEsc)
	if m.peek != nil {
		t.Fatal("Esc did not exit worker peek")
	}

	// Ctrl+O visibly flips status indicator to 详情:开
	press(m, tea.KeyCtrlO)
	if !m.expanded || !strings.Contains(m.View(), "Ctrl+O 详情:开") {
		t.Fatalf("Ctrl+O indicator missing:\n%s", m.View())
	}
}

func TestCursorSyncWriterForChineseIME(t *testing.T) {
	var raw bytes.Buffer
	target := &cursorTarget{}
	w := newCursorSyncWriter(&raw, target)
	target.Set(2, 10, true)

	if _, err := w.Write([]byte("frame1\r")); err != nil {
		t.Fatal(err)
	}
	got1 := raw.String()
	// Moves hardware cursor UP 2 rows, col 10, shows cursor
	if !strings.Contains(got1, "\x1b[2A\x1b[10G\x1b[?25h") {
		t.Fatalf("expected hardware cursor positioning for IME, got %q", got1)
	}

	raw.Reset()
	target.Set(2, 14, true)
	if _, err := w.Write([]byte("frame2\r")); err != nil {
		t.Fatal(err)
	}
	got2 := raw.String()
	// Restores cursor DOWN 2 rows to bottom-left BEFORE Bubble Tea writes frame2, then re-parks at col 14!
	if !strings.HasPrefix(got2, "\x1b[2B\rframe2\r") || !strings.HasSuffix(got2, "\x1b[2A\x1b[14G\x1b[?25h") {
		t.Fatalf("cursor sync did not restore before next frame: %q", got2)
	}

	// Also verify AppModel updates AltScreen absolute cursorTarget accurately as CJK characters are typed!
	m, _ := app(t)
	// app(t) has width=100, height=30 -> persistent left sidebar visible (sw=25, rightColOffset=27)
	m.input.SetValue("你好")
	m.input.CursorEnd()
	m.syncCursorTarget()
	// Row: height(30) - 1 - totalRows(1) + visRow(0) = 28; Col: rightColOffset(27) + 1 + "› "(2) + "你好"(4) = 34
	wantCol := int32(m.rightColOffset() + 1 + 2 + 4)
	if m.cursorTarget.row.Load() != 28 || m.cursorTarget.col.Load() != wantCol || m.cursorTarget.show.Load() != 1 {
		t.Fatalf("unexpected CJK cursor target: row=%d col=%d (want %d) show=%d", m.cursorTarget.row.Load(), m.cursorTarget.col.Load(), wantCol, m.cursorTarget.show.Load())
	}
}

func TestFormatToolRowAndProvenanceStrip(t *testing.T) {
	s := NewStyles(ThemeEdge)
	errRow := FormatToolRow(ToolCallView{Name: "web_fetch", Args: `{"url":"https://raw.githubusercontent.com/a/b"}`, Output: "gateway web fetch HTTP 500: boom", Done: true, IsError: true}, 80, false, s)
	if !strings.Contains(errRow, "×") || strings.Contains(errRow, "✓") {
		t.Fatal(errRow)
	}
	waitRow := FormatToolRow(ToolCallView{Name: "swarm_wait", Output: "waiting", Completed: 2, Total: 3}, 80, false, s)
	if !strings.Contains(waitRow, "◐ Swarm") || !strings.Contains(waitRow, "2/3") || strings.Contains(waitRow, "×") {
		t.Fatal(waitRow)
	}
	if got := StripHumanProvenance("[From human:user-1 · submit · HUMAN_ORIGIN]\nhello world"); got != "hello world" {
		t.Fatalf("provenance not stripped: %q", got)
	}
}

func TestSlashPickerAndNeedsYouDrawer(t *testing.T) {
	m, fb := app(t)
	// '/' + Enter -> executes /help
	press(m, tea.KeyRunes, '/')
	run(m, press(m, tea.KeyEnter))
	if len(fb.slashLines) != 1 || fb.slashLines[0] != "/help" {
		t.Fatalf("slash lines: %v", fb.slashLines)
	}
	// /theme -> inline picker -> Down + Enter
	for _, r := range "/theme" {
		press(m, tea.KeyRunes, r)
	}
	press(m, tea.KeyEnter)
	if m.modal != "/theme" || !strings.Contains(m.View(), "edge") || !strings.Contains(m.View(), "sigil") {
		t.Fatalf("theme modal missing:\n%s", m.View())
	}
	press(m, tea.KeyDown)
	run(m, press(m, tea.KeyEnter))
	if m.Theme != ThemeSigil {
		t.Fatalf("expected sigil theme, got %q", m.Theme)
	}
	// Needs You drawer (Ctrl+Y) -> 'a' approves
	fb.inbox = []InboxItem{{ItemID: "inb_1", Kind: "BOT_CREATE_PROPOSAL", Title: "Create bot", ThreadID: "th_main", PayloadJSON: json.RawMessage(`{"slug":"news"}`)}}
	run(m, press(m, tea.KeyCtrlY))
	if m.modal != "drawer" || !strings.Contains(m.View(), "Create bot") {
		t.Fatalf("drawer not opened:\n%s", m.View())
	}
	run(m, press(m, tea.KeyRunes, 'a'))
	if fb.resolvedID != "inb_1" || fb.resolvedDecision != "APPROVE" {
		t.Fatalf("resolved: %s %s", fb.resolvedID, fb.resolvedDecision)
	}
}

func TestMultilineComposerAndIMETracking(t *testing.T) {
	m, fb := app(t)
	// Type line 1, Ctrl+J newline, type line 2 ("你好")
	for _, r := range "line1" {
		press(m, tea.KeyRunes, r)
	}
	press(m, tea.KeyCtrlJ)
	for _, r := range "你好" {
		press(m, tea.KeyRunes, r)
	}
	if got := m.input.Value(); got != "line1\n你好" {
		t.Fatalf("unexpected multiline value: %q", got)
	}
	// Cursor on bottom line (line 1 of 2, height=30): row = 30 - 1 - 2 + 1 = 28, col = rightColOffset + 1 + 2 + 4
	wantCol := int32(m.rightColOffset() + 1 + 2 + 4)
	if m.cursorTarget.row.Load() != 28 || m.cursorTarget.col.Load() != wantCol {
		t.Fatalf("line 2 cursor target wrong: row=%d col=%d (want %d)", m.cursorTarget.row.Load(), m.cursorTarget.col.Load(), wantCol)
	}
	// Press Up -> moves cursor to line 0 (does NOT overwrite with history!), row becomes 27
	press(m, tea.KeyUp)
	if m.cursorTarget.row.Load() != 27 {
		t.Fatalf("expected row=27 on line 1 of 2, got row=%d col=%d", m.cursorTarget.row.Load(), m.cursorTarget.col.Load())
	}
	// View renders both lines inside the box
	v := m.View()
	if !strings.Contains(v, "line1") || !strings.Contains(v, "你好") {
		t.Fatalf("multiline view missing content:\n%s", v)
	}
	// Enter submits full multi-line prompt
	run(m, press(m, tea.KeyEnter))
	if len(fb.submitted) != 1 || fb.submitted[0] != "line1\n你好" {
		t.Fatalf("expected multiline submit, got %#v", fb.submitted)
	}
}

func TestMidTurnAutoSteer(t *testing.T) {
	m, fb := app(t)
	// Start a turn
	for _, r := range "start task" {
		press(m, tea.KeyRunes, r)
	}
	run(m, press(m, tea.KeyEnter))
	if !m.turnRunning || m.main.turn != "turn_1" {
		t.Fatalf("expected turn_1 running, got running=%v turn=%q", m.turnRunning, m.main.turn)
	}
	// Type mid-turn steer while draft is streaming -> pending steer renders BELOW draft (never floating above!)
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "turn_1", Seq: 0, Kind: "assistant.text.delta", Text: "streaming draft body"})
	for _, r := range "focus on Go" {
		press(m, tea.KeyRunes, r)
	}
	run(m, press(m, tea.KeyEnter))
	if len(fb.steered) != 1 || fb.steered[0] != "turn_1:focus on Go" {
		t.Fatalf("expected mid-turn auto-STEER, got %#v", fb.steered)
	}
	body := m.renderChatBody()
	if idxDraft, idxSteer := strings.Index(body, "streaming draft body"), strings.Index(body, "focus on Go"); idxDraft < 0 || idxSteer < idxDraft {
		t.Fatalf("steer floated above streaming draft! draft=%d steer=%d\n%s", idxDraft, idxSteer, body)
	}
	// When Brain consumes STEER and emits durable user_message with steer provenance, pending steer graduates cleanly without duplicating!
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "turn_1", Seq: 2, Kind: "user_message", Text: "[From human:u1 · steer · HUMAN_ORIGIN]\nfocus on Go"})
	if len(m.main.pendingSteers) != 0 {
		t.Fatalf("expected pendingSteers cleared after durable steer event, got %v", m.main.pendingSteers)
	}
	if m.input.Value() != "" {
		t.Fatalf("expected input cleared after steer, got %q", m.input.Value())
	}
}

func TestColoredInlineDiffPreview(t *testing.T) {
	s := NewStyles(ThemeEdge)
	args := `{"path":"main.go","patch":"@@ -1,3 +1,4 @@\n-oldLine()\n+newLine()\n+extraLine()"}`
	row := FormatToolRow(ToolCallView{Name: "apply_patch", Args: args, Done: true}, 80, false, s)
	if !strings.Contains(row, "Edit") || !strings.Contains(row, "main.go") ||
		!strings.Contains(row, "@@ -1,3 +1,4 @@") || !strings.Contains(row, "-oldLine()") || !strings.Contains(row, "+newLine()") {
		t.Fatalf("colored diff missing expected hunks:\n%s", row)
	}
	// Compact cap at 10 lines with Ctrl+O expansion hint
	var big strings.Builder
	for i := 0; i < 15; i++ {
		big.WriteString("+line\n")
	}
	bigArgs, _ := json.Marshal(map[string]string{"path": "big.go", "patch": big.String()})
	compact := FormatToolRow(ToolCallView{Name: "apply_patch", Args: string(bigArgs), Done: true}, 80, false, s)
	if !strings.Contains(compact, "Ctrl+O") {
		t.Fatalf("expected 10-line compact truncation hint:\n%s", compact)
	}
}

func TestHerdrUnreadDoneBadgeAndPrioritySort(t *testing.T) {
	m, _ := app(t)
	m.Bots = []BotItem{
		{ID: "bot_main", Slug: "main", ThreadID: "th_main", IsPrimary: true, Status: "IDLE"},
		{ID: "bot_done", Slug: "research", ThreadID: "th_res", Status: "IDLE"},
		{ID: "bot_work", Slug: "coder", ThreadID: "th_cod", Status: "RUNNING"},
		{ID: "bot_blk", Slug: "deploy", ThreadID: "th_dep", Status: "IDLE"},
	}
	m.Inbox = []InboxItem{{ItemID: "inb_dep", Kind: "APPROVAL", Title: "Approve deploy", BotID: "bot_blk", ThreadID: "th_dep"}}
	// Non-active bot finishes -> marked unread done
	m.Update(FeedMsg{Kind: "bot.progress", Payload: json.RawMessage(`{"bot_id":"bot_done","status":"IDLE"}`)})
	if !m.unreadDone["bot_done"] {
		t.Fatal("expected bot_done to be marked unread done")
	}

	// Workers under bot_main: w_read (done, read), w_unread (done, unread), w_work (running)
	m.Update(ThreadMsg{ThreadID: "th_main", Kind: "swarm.worker.updated", Payload: json.RawMessage(`{"worker_id":"w_read","thread_id":"thr_r","role_desc":"已完成已读","status":"SUCCEEDED"}`)})
	delete(m.unreadDone, "w_read")
	m.Update(ThreadMsg{ThreadID: "th_main", Kind: "swarm.worker.updated", Payload: json.RawMessage(`{"worker_id":"w_work","thread_id":"thr_w","role_desc":"运行中","status":"RUNNING"}`)})
	m.Update(ThreadMsg{ThreadID: "th_main", Kind: "swarm.worker.updated", Payload: json.RawMessage(`{"worker_id":"w_unread","thread_id":"thr_u","role_desc":"新完成","status":"RUNNING"}`)})
	m.Update(ThreadMsg{ThreadID: "th_main", Kind: "swarm.worker.updated", Payload: json.RawMessage(`{"worker_id":"w_unread","thread_id":"thr_u","role_desc":"新完成","status":"SUCCEEDED"}`)})

	if !m.unreadDone["w_unread"] {
		t.Fatal("expected w_unread to be marked unread done on transition to SUCCEEDED")
	}
	// Strip displays unread done indicator
	strip := m.herdrStrip(120)
	if !strings.Contains(strip, "●新完成 done") || !strings.Contains(strip, "●1 done") {
		t.Fatalf("herdrStrip missing unread done badges: %s", strip)
	}

	// Verify Herdr priority sort in targets(): blocked > working > unread done > idle
	items := m.targets()
	var botOrder []string
	var workerOrder []string
	for _, it := range items {
		if it.bot != "" {
			botOrder = append(botOrder, it.bot)
		}
		if it.worker != nil {
			workerOrder = append(workerOrder, it.worker.id)
		}
	}
	// Primary Bot (Lyon Bruv) is always pinned strictly first; peer bots follow blocked > working > unread done > idle.
	wantBots := []string{"bot_main", "bot_blk", "bot_work", "bot_done"}
	if strings.Join(botOrder, ",") != strings.Join(wantBots, ",") {
		t.Fatalf("bot priority order = %v, want %v", botOrder, wantBots)
	}
	wantWorkers := []string{"w_work", "w_unread", "w_read"}
	if strings.Join(workerOrder, ",") != strings.Join(wantWorkers, ",") {
		t.Fatalf("worker priority order = %v, want %v", workerOrder, wantWorkers)
	}

	// Peeking w_unread clears its unread badge!
	m.openWorker(worker{id: "w_unread", thread: "thr_u", role: "新完成", status: "SUCCEEDED"})
	if m.unreadDone["w_unread"] {
		t.Fatal("expected unreadDone cleared after peeking worker")
	}
}

func TestCursorSyncWriterImplementsTermFileAndResizeNoOverflow(t *testing.T) {
	// Compile-time & runtime guarantee: Bubble Tea v1 requires output.(term.File) for SIGWINCH resize!
	var w any = newCursorSyncWriter(&bytes.Buffer{}, &cursorTarget{})
	if _, ok := w.(xterm.File); !ok {
		t.Fatal("cursorSyncWriter MUST implement github.com/charmbracelet/x/term.File for SIGWINCH resize")
	}

	m, _ := app(t)
	m.Bots = append(m.Bots, BotItem{ID: "bot_sec", Slug: "security", ThreadID: "th_sec", Status: "RUNNING"})
	// Expand left pane via Ctrl+B on wide screen, then verify resize across widths with zero overflow
	m.Update(tea.WindowSizeMsg{Width: 130, Height: 24})
	press(m, tea.KeyCtrlB)
	for _, width := range []int{130, 100, 96, 95, 72, 60} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		v := m.View()
		if width >= 96 && !strings.Contains(v, "BOTS (2)") {
			t.Fatalf("expected detailed left pane at width=%d:\n%s", width, v)
		}
		if width < 96 && m.sidebarVisible() {
			t.Fatalf("expected left pane auto-collapsed at width=%d", width)
		}
		for idx, ln := range strings.Split(v, "\n") {
			if sw := ansi.StringWidth(ln); sw > width {
				t.Fatalf("width=%d line %d overflowed (%d > %d): %q", width, idx, sw, width, ln)
			}
		}
	}
}

func TestPersistentSidebarMouseClickAndCtrlNNewBot(t *testing.T) {
	m, fb := app(t)
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 28})
	// Toggle left pane open with Ctrl+B first
	press(m, tea.KeyCtrlB)
	v := m.View()
	if !strings.Contains(v, "BOTS (1)") || !strings.Contains(v, "+ 新建 Bot") {
		t.Fatalf("left pane missing BOTS header or + 新建 Bot:\n%s", v)
	}

	// Find row of "+ 新建 Bot" in sideRowMap and click it with mouse!
	clickRow := -1
	items := m.targets()
	for row, idx := range m.sideRowMap {
		if idx >= 0 && idx < len(items) && items[idx].newBot {
			clickRow = row
			break
		}
	}
	if clickRow < 0 {
		t.Fatalf("could not find + 新建 Bot row in sideRowMap: %v", m.sideRowMap)
	}
	m.Update(tea.MouseMsg{X: 5, Y: clickRow, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.modal != "new_bot" {
		t.Fatalf("clicking + 新建 Bot did not open modal, modal=%q", m.modal)
	}

	// Type slug + Tab + instructions + Enter -> calls CreateBot and switches into @security!
	for _, r := range "security" {
		press(m, tea.KeyRunes, r)
	}
	press(m, tea.KeyTab)
	for _, r := range "audit" {
		press(m, tea.KeyRunes, r)
	}
	run(m, press(m, tea.KeyEnter))
	if len(fb.createdBots) != 1 || fb.createdBots[0] != "security:audit" {
		t.Fatalf("expected CreateBot security:audit, got %#v", fb.createdBots)
	}
	if m.Slug != "security" || m.modal != "" {
		t.Fatalf("expected switched to @security with closed modal, got slug=%q modal=%q", m.Slug, m.modal)
	}
}

func TestComposerReadlineAndWindowsShortcuts(t *testing.T) {
	c := newComposer("› ", "placeholder")
	c.SetValue("调查 anthropic 安全")
	// pos at end (15 runes): "调查 "(3) + "anthropic"(9) + " "(1) + "安全"(2) = 15
	// Ctrl+Left -> jumps before "安全"
	c.Update(tea.KeyMsg{Type: tea.KeyCtrlLeft})
	if got := string(c.buf[:c.pos]); got != "调查 anthropic " {
		t.Fatalf("after 1st Ctrl+Left: %q", got)
	}
	// Ctrl+Left -> jumps before "anthropic"
	c.Update(tea.KeyMsg{Type: tea.KeyCtrlLeft})
	if got := string(c.buf[:c.pos]); got != "调查 " {
		t.Fatalf("after 2nd Ctrl+Left: %q", got)
	}
	// Ctrl+Right -> jumps past "anthropic "
	c.Update(tea.KeyMsg{Type: tea.KeyCtrlRight})
	if got := string(c.buf[:c.pos]); got != "调查 anthropic " {
		t.Fatalf("after Ctrl+Right: %q", got)
	}
	// Ctrl+K kills to end of line ("安全")
	c.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	if c.Value() != "调查 anthropic " {
		t.Fatalf("after Ctrl+K: %q", c.Value())
	}
	// Ctrl+Z undoes Ctrl+K!
	c.Update(tea.KeyMsg{Type: tea.KeyCtrlZ})
	if c.Value() != "调查 anthropic 安全" {
		t.Fatalf("after Ctrl+Z undo: %q", c.Value())
	}
	// Alt+Z redoes Ctrl+K!
	c.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'z'}, Alt: true})
	if c.Value() != "调查 anthropic " {
		t.Fatalf("after Alt+Z redo: %q", c.Value())
	}
	// Ctrl+W deletes previous word ("anthropic ")
	c.Update(tea.KeyMsg{Type: tea.KeyCtrlW})
	if c.Value() != "调查 " {
		t.Fatalf("after Ctrl+W: %q", c.Value())
	}
	// Alt+D at pos=0 deletes forward word ("调查 ")
	c.Update(tea.KeyMsg{Type: tea.KeyHome})
	c.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}, Alt: true})
	if c.Value() != "" {
		t.Fatalf("after Alt+D: %q", c.Value())
	}
}

func TestWideScreenCtrlBTogglesDetailedLeftPane(t *testing.T) {
	m, fb := app(t)
	m.Bots = []BotItem{
		{ID: "bot_main", Slug: "main", ThreadID: "th_main", IsPrimary: true, Status: "IDLE", Model: "business-gpt-6.3-astra", ProgressSummary: "主控待命"},
		{ID: "bot_sec", Slug: "security", ThreadID: "th_sec", Status: "RUNNING", Model: "business-gpt-6.3-astra", Instructions: "专攻安全审计", ProgressSummary: "正在分析 Anthropic 沙箱机制"},
	}
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})

	// Starts collapsed on wide screen
	if m.sidebarVisible() {
		t.Fatal("expected left pane collapsed by default")
	}

	// 1st Ctrl+B expands detailed left pane with 2-line progress summary (NO modal overlay)
	press(m, tea.KeyCtrlB)
	view := m.View()
	if !m.sidebarVisible() || m.modal != "" || !strings.Contains(view, "正在分析 Anthropic 沙箱机制") {
		t.Fatalf("1st Ctrl+B did not open detailed left pane:\n%s", view)
	}

	// Clicking peer bot row in left pane dispatches /bot use (and sidebar has NO Workspace rows)
	secRow := -1
	items := m.targets()
	for y, idx := range m.sideRowMap {
		if idx >= 0 && idx < len(items) && items[idx].bot == "bot_sec" {
			secRow = y
			break
		}
	}
	if secRow < 0 {
		t.Fatalf("bot_sec row missing in sideRowMap: %v", m.sideRowMap)
	}
	_, cmd := m.Update(tea.MouseMsg{X: 5, Y: secRow, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	run(m, cmd)
	if len(fb.slashLines) == 0 || fb.slashLines[len(fb.slashLines)-1] != "/bot use bot_sec" {
		t.Fatalf("clicking bot_sec in left pane failed: slashLines=%v", fb.slashLines)
	}

	// Clicking bot_sec moved focus to chat input; next Ctrl+B refocuses the left pane so user can keep operating,
	// and pressing Ctrl+B once more while already focused on the left pane hides it.
	press(m, tea.KeyCtrlB)
	if !m.sidebarVisible() || m.focus != FocusSidebar {
		t.Fatalf("expected Ctrl+B after selecting bot to refocus left pane, visible=%v focus=%v", m.sidebarVisible(), m.focus)
	}
	press(m, tea.KeyCtrlB)
	if m.sidebarVisible() {
		t.Fatal("Ctrl+B while already focused on left pane did not hide left pane")
	}
	_ = fb
}

func TestCtrlCInstantOptimisticCancelAndDraftReset(t *testing.T) {
	m, fb := app(t)
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_long", Seq: 1, Kind: "turn.running"})
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_long", Seq: 0, Kind: "assistant.text.delta", Text: "first partial"})
	// draft.reset clears stale partial text before retry
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_long", Seq: 0, Kind: "draft.reset"})
	if m.main.draft != "" {
		t.Fatalf("draft.reset did not clear draft: %q", m.main.draft)
	}
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_long", Seq: 0, Kind: "assistant.text.delta", Text: "second stream"})

	// Pressing Ctrl+C MUST immediately stop streaming, freeze draft with [已中断], and drop subsequent deltas!
	cmd := press(m, tea.KeyCtrlC)
	if m.turnRunning {
		t.Fatal("Ctrl+C did not optimistically stop turnRunning")
	}
	run(m, cmd)
	if len(fb.cancelled) != 1 || fb.cancelled[0] != "tn_long" {
		t.Fatalf("expected backend CancelTurn(tn_long), got %v", fb.cancelled)
	}
	// Trailing buffered delta for tn_long MUST be ignored!
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_long", Seq: 0, Kind: "assistant.text.delta", Text: "SHOULD_BE_DROPPED"})
	if m.turnRunning || m.main.draft != "" {
		t.Fatalf("trailing delta leaked after Ctrl+C! running=%v draft=%q", m.turnRunning, m.main.draft)
	}
	v := m.View()
	if !strings.Contains(v, "second stream") || !strings.Contains(v, "已中断") {
		t.Fatalf("expected frozen draft with [已中断]:\n%s", v)
	}
}

func TestDispatchCardAndGrokBotSynthesisLoader(t *testing.T) {
	m, _ := app(t)
	m.Bots = []BotItem{
		{ID: "bot_main", Slug: "main", ThreadID: "th_main", IsPrimary: true, Status: "IDLE"},
		{ID: "bot_sec", Slug: "security", ThreadID: "th_sec", Status: "RUNNING", ProgressSummary: "检索安全公告"},
	}
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_spawn", Seq: 1, Kind: "tool.started", StepID: "s1", Payload: json.RawMessage(`{"name":"bot_dispatch","arguments":{"action":"spawn","bots":[{"slug":"security","task":"调查 Anthropic 安全更新"}]}}`)})
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_spawn", Seq: 2, Kind: "tool.completed", StepID: "s1", Payload: json.RawMessage(`{"name":"bot_dispatch","output":"{\"bots\":[{\"bot_id\":\"bot_sec\",\"slug\":\"security\",\"created\":true,\"dispatched\":true}]}"}`)})
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_spawn", Seq: 3, Kind: "turn.succeeded"})

	v := m.View()
	if !strings.Contains(v, "已派发 1 个协作 Bot") || !strings.Contains(v, "调查 Anthropic 安全更新") || !strings.Contains(v, "协作执行中") {
		t.Fatalf("missing dispatch summary card or live collab loader:\n%s", v)
	}

	// Now peer finishes and bot_batch_report arrives -> synthesizing loader must appear!
	m.Bots[1].Status = "IDLE"
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_synth", Seq: 4, Kind: "bot_message", Text: "[From bot:dispatch · bot_batch_report · INFORMATION_ONLY]\nreport"})
	v2 := m.View()
	if !m.synthesizing || !m.turnRunning || !strings.Contains(v2, "正在交叉核对并汇总最终报告") || !strings.Contains(v2, "汇总报告") {
		t.Fatalf("missing synthesis loader after bot_batch_report:\n%s", v2)
	}
}

func TestStaleDeltaAfterTurnSucceededDoesNotReopenWorking(t *testing.T) {
	m, _ := app(t)
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_old", Seq: 75, Kind: "turn.succeeded"})
	if m.turnRunning {
		t.Fatal("turn should not be running after turn.succeeded")
	}
	// Simulate stale Redis delta replay (Seq==0) arriving AFTER turn.succeeded
	m.Update(ThreadMsg{ThreadID: "th_main", TurnID: "tn_old", Seq: 0, Kind: "assistant.text.delta", Text: "stale replayed text"})
	if m.turnRunning || m.main.draft != "" {
		t.Fatalf("stale delta re-opened finished turn! running=%v draft=%q", m.turnRunning, m.main.draft)
	}
}

type fakePlatformBackend struct {
	*fakeBackend
	presets []ProviderPresetOption
	probed  bool
	saved   *ConnectProviderReq
}

func (f *fakePlatformBackend) ListProviderPresets(context.Context) ([]ProviderPresetOption, error) {
	return f.presets, nil
}
func (f *fakePlatformBackend) ProbeProvider(_ context.Context, _, _, _, _ string) (ProviderProbeResult, error) {
	f.probed = true
	return ProviderProbeResult{OK: true, Method: "models_list", LatencyMs: 42, DiscoveredModels: []string{"deepseek-chat", "deepseek-reasoner"}}, nil
}
func (f *fakePlatformBackend) UpsertProvider(_ context.Context, req ConnectProviderReq) ([]string, error) {
	cp := req
	f.saved = &cp
	return []string{"deepseek/" + req.ModelIDs[0]}, nil
}
func (f *fakePlatformBackend) SetDefaultModel(context.Context, string) error { return nil }
func (f *fakePlatformBackend) DeleteModel(context.Context, string) error     { return nil }

func TestIconicLyonBannerAndConnectWizard(t *testing.T) {
	fb := &fakePlatformBackend{
		fakeBackend: &fakeBackend{models: []PickerOption{{Label: "★ env-model", Value: "env-model"}}},
		presets: []ProviderPresetOption{
			{ID: "deepseek", Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", APIType: "chat", Description: "DeepSeek API"},
		},
	}
	m := NewAppModel(context.Background(), fb, InitSnapshot{
		Session: Session{BotID: "bot_main", Slug: "main", ThreadID: "th_main", Model: "env-model", Theme: ThemeEdge, Density: "rich", Username: "linyang", UserRole: "admin", ActiveRepo: "HoeTee/lyon@main", Version: "4.6.0", Workspace: WorkspaceSummary{Mode: "AUTO"}},
		Bots:    []BotItem{{ID: "bot_main", Slug: "main", ThreadID: "th_main", IsPrimary: true, Status: "IDLE"}},
	})
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 34})
	v := m.View()
	if !strings.Contains(v, "Lyon Bruv 4.6.0") || !strings.Contains(v, "╱╱") || !strings.Contains(v, "╱─────╲") || !strings.Contains(v, "╰───────╱") || !strings.Contains(v, "HoeTee/lyon@main") || !strings.Contains(v, "user:linyang") {
		t.Fatalf("expected iconic LYON ASCII banner, user:linyang, and active repo in welcome view:\n%s", v)
	}

	// Open /connect wizard -> choose DeepSeek -> submit probe -> save discovered model
	run(m, m.slash("/connect"))
	if m.modal != "connect" || m.connect.step != "presets" {
		t.Fatalf("expected /connect presets modal, got modal=%q step=%q", m.modal, m.connect.step)
	}
	press(m, tea.KeyEnter) // pick deepseek -> form
	if m.connect.step != "form" || m.connect.urlIn.Value() != "https://api.deepseek.com/v1" {
		t.Fatalf("expected deepseek form prefilled, got step=%q url=%q", m.connect.step, m.connect.urlIn.Value())
	}
	m.connect.keyIn.SetValue("sk-test-key")
	run(m, press(m, tea.KeyEnter)) // runs probe -> pick_models
	if !fb.probed || m.connect.step != "pick_models" || len(m.connect.discovered) != 2 {
		t.Fatalf("expected probe success and pick_models, got probed=%v step=%q discovered=%v", fb.probed, m.connect.step, m.connect.discovered)
	}
	run(m, press(m, tea.KeyEnter)) // saves provider & hot-reloads
	if fb.saved == nil || fb.saved.Scope != "GLOBAL" || m.Model != "deepseek/deepseek-chat" {
		t.Fatalf("expected GLOBAL provider saved & active model updated, got saved=%+v model=%q", fb.saved, m.Model)
	}
}

func TestWideScreenCtrlBFocusesSidebarAndSelectsBotAndFailedCollabMark(t *testing.T) {
	m, fb := app(t)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	m.Bots = []BotItem{
		{ID: "bot_main", Slug: "main", ThreadID: "th_main", IsPrimary: true, Status: "IDLE"},
		{ID: "bot_watch", Slug: "lauren-tan-twitter-watch", ThreadID: "th_watch", Status: "FAILED", ProgressSummary: "model error"},
	}

	// Wide screen starts with sidebar collapsed; Ctrl+B opens it AND focuses sidebar.
	press(m, tea.KeyCtrlB)
	if m.sidebarCollapsed || m.focus != FocusSidebar {
		t.Fatalf("expected Ctrl+B on wide screen to open and focus sidebar, collapsed=%v focus=%v", m.sidebarCollapsed, m.focus)
	}
	v := m.View()
	if !strings.Contains(v, "▶ BOTS (2) ↑↓/Enter") {
		t.Fatalf("expected focused sidebar header in view:\n%s", v)
	}

	// Pressing Down selects the second bot; Enter invokes /bot use bot_watch and returns focus to input!
	press(m, tea.KeyDown)
	run(m, press(m, tea.KeyEnter))
	if len(fb.slashLines) == 0 || fb.slashLines[len(fb.slashLines)-1] != "/bot use bot_watch" {
		t.Fatalf("expected Enter in sidebar to dispatch '/bot use bot_watch', got slashLines=%v", fb.slashLines)
	}
	if m.focus != FocusInput {
		t.Fatalf("expected focus returned to FocusInput after selecting bot, got %v", m.focus)
	}
	// Sidebar stays open; pressing Ctrl+B again refocuses the left pane instead of hiding it!
	press(m, tea.KeyCtrlB)
	if m.sidebarCollapsed || m.focus != FocusSidebar {
		t.Fatalf("expected Ctrl+B when sidebar visible & unfocused to refocus sidebar, collapsed=%v focus=%v", m.sidebarCollapsed, m.focus)
	}
	// Pressing 'v' peeks bot details while KEEPING focus on the left pane so user can keep operating!
	run(m, press(m, tea.KeyRunes, 'v'))
	if m.peek == nil || m.focus != FocusSidebar {
		t.Fatalf("expected 'v' in wide sidebar to open peek and keep FocusSidebar, peek=%v focus=%v", m.peek, m.focus)
	}
	// Esc exits peek first while staying on left pane; Ctrl+B when already on FocusSidebar collapses sidebar.
	press(m, tea.KeyEsc)
	if m.peek != nil || m.focus != FocusSidebar {
		t.Fatalf("expected Esc to exit peek while keeping FocusSidebar, peek=%v focus=%v", m.peek, m.focus)
	}
	press(m, tea.KeyCtrlB)
	if !m.sidebarCollapsed || m.focus != FocusInput {
		t.Fatalf("expected Ctrl+B while already on FocusSidebar to collapse sidebar, collapsed=%v focus=%v", m.sidebarCollapsed, m.focus)
	}

	// /bot picker must display each bot's ThreadPreview opening snippet!
	m.Bots = []BotItem{
		{ID: "bot_main", Slug: "main", ThreadID: "th_main", IsPrimary: true, Status: "IDLE", ThreadPreview: "调查下 Tailscale Funnel 配置"},
		{ID: "bot_watch", Slug: "lauren-tan-twitter-watch", ThreadID: "th_watch", Status: "FAILED", ProgressSummary: "model error", ThreadPreview: "追踪 Lauren Tan 最近 24 小时动态"},
	}
	m.slash("/bot")
	if m.modal != "/bot" || len(m.options) != 3 {
		t.Fatalf("expected /bot modal with 3 options, got modal=%q opts=%+v", m.modal, m.options)
	}
	if !strings.Contains(m.options[1].Label, "调查下 Tailscale Funnel 配置") || !strings.Contains(m.options[2].Label, "追踪 Lauren Tan") {
		t.Fatalf("expected /bot picker options to include ThreadPreview, got %+v", m.options)
	}

	// Failed dispatched bot must display ✗ (never ✓) in synthesis bar.
	m.dispatchedBots = []dispatchedBotInfo{{BotID: "bot_watch", Slug: "lauren-tan-twitter-watch"}}
	m.synthesizing = true
	m.turnRunning = true
	loader := m.renderCollabLoader()
	if !strings.Contains(loader, "@lauren-tan-twitter-watch ✗") || strings.Contains(loader, "✓") {
		t.Fatalf("expected failed bot pill with ✗ and no ✓, got: %q", loader)
	}
}

func TestLyonBruvAlwaysTopNoSidebarWorkspaceAndYoloToggle(t *testing.T) {
	m, fb := app(t)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	// Peer bot is RUNNING (higher priority than IDLE), yet Primary Bot (Lyon Bruv) MUST remain strictly #1!
	m.Bots = []BotItem{
		{ID: "bot_peer", Slug: "researcher", ThreadID: "th_peer", IsPrimary: false, Status: "RUNNING"},
		{ID: "bot_main", Slug: "main", ThreadID: "th_main", IsPrimary: true, Status: "IDLE"},
	}

	press(m, tea.KeyCtrlB)
	items := m.targets()
	if len(items) < 2 || items[0].bot != "bot_main" || !strings.Contains(items[0].label, "★ Lyon Bruv") {
		t.Fatalf("expected Primary Bot '★ Lyon Bruv' pinned first even when peer is RUNNING, got: %+v", items)
	}
	for _, it := range items {
		if strings.Contains(it.label, "Workspace:") {
			t.Fatalf("unexpected Workspace row in left sidebar: %+v", it)
		}
	}

	// Shift+Tab toggles AutoApprove (skip-permissions) ON and shows ⚡ yolo badge.
	press(m, tea.KeyShiftTab)
	if !m.AutoApprove || !strings.Contains(m.View(), "⚡ yolo") {
		t.Fatalf("expected Shift+Tab to enable AutoApprove and show ⚡ yolo badge, auto=%v", m.AutoApprove)
	}
	// /yolo off disables it cleanly.
	run(m, m.slash("/yolo off"))
	if m.AutoApprove {
		t.Fatalf("expected /yolo off to disable AutoApprove")
	}

	// Rule 4 check: /yolo on auto-resolves APPROVAL (AutoAllowed) but NEVER BOT_CREATE_PROPOSAL.
	fb.inbox = []InboxItem{
		{ItemID: "inb_prop", Kind: "BOT_CREATE_PROPOSAL", ThreadID: "th_main", AutoAllowed: false},
	}
	m.Inbox = fb.inbox
	run(m, m.slash("/yolo on"))
	if fb.resolvedID != "" {
		t.Fatalf("SECURITY VIOLATION: /yolo auto-resolved BOT_CREATE_PROPOSAL: %q", fb.resolvedID)
	}
	fb.inbox = []InboxItem{
		{ItemID: "inb_exec", Kind: "APPROVAL", ThreadID: "th_main", AutoAllowed: true},
	}
	m.Inbox = fb.inbox
	run(m, m.toggleAutoApprove("on"))
	if fb.resolvedID != "inb_exec" || fb.resolvedDecision != "ALLOW_ONCE" {
		t.Fatalf("expected /yolo on to auto-resolve APPROVAL item, got id=%q dec=%q", fb.resolvedID, fb.resolvedDecision)
	}
}

func TestDoubleCtrlCQuitGuard(t *testing.T) {
	m, _ := app(t)
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }

	// 1. First Ctrl+C when idle arms 2s quit window and shows hint notice without quitting.
	cmd := press(m, tea.KeyCtrlC)
	if cmd != nil {
		if _, isQuit := cmd().(tea.QuitMsg); isQuit {
			t.Fatalf("first Ctrl+C should arm quit guard, not exit immediately")
		}
	}
	if !strings.Contains(m.notice, "Ctrl+C") {
		t.Fatalf("expected Ctrl+C quit hint notice, got %q", m.notice)
	}
	if m.quitConfirmUntil.IsZero() {
		t.Fatalf("expected quitConfirmUntil to be armed")
	}

	// 2. Second Ctrl+C within 2s window exits cleanly.
	now = now.Add(1500 * time.Millisecond)
	cmd2 := press(m, tea.KeyCtrlC)
	if cmd2 == nil {
		t.Fatalf("expected tea.Quit cmd on second Ctrl+C within 2s")
	}
	if _, isQuit := cmd2().(tea.QuitMsg); !isQuit {
		t.Fatalf("expected tea.QuitMsg on second Ctrl+C within 2s")
	}

	// 3. After >2s window expires, Ctrl+C re-arms instead of quitting.
	cmd3 := press(m, tea.KeyCtrlC)
	if cmd3 != nil {
		if _, isQuit := cmd3().(tea.QuitMsg); isQuit {
			t.Fatalf("expected fresh Ctrl+C to arm guard")
		}
	}
	now = now.Add(2500 * time.Millisecond)
	cmd4 := press(m, tea.KeyCtrlC)
	if cmd4 != nil {
		if _, isQuit := cmd4().(tea.QuitMsg); isQuit {
			t.Fatalf("expected Ctrl+C after 2s expiry to re-arm instead of quitting")
		}
	}

	// 4. Any non-Ctrl+C key disarms the quit guard.
	press(m, tea.KeyEsc)
	if !m.quitConfirmUntil.IsZero() {
		t.Fatalf("expected Esc to disarm double Ctrl+C guard")
	}
	now = now.Add(500 * time.Millisecond)
	cmd5 := press(m, tea.KeyCtrlC)
	if cmd5 != nil {
		if _, isQuit := cmd5().(tea.QuitMsg); isQuit {
			t.Fatalf("expected Ctrl+C after disarm to arm instead of quitting")
		}
	}
}
