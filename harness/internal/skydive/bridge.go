package skydive

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/king-ly01/lyon-harness/internal/cli"
)

// API is the minimal Lyon /v1 client surface required by Bridge.
// *cli.Client satisfies this interface directly.
type API interface {
	CreateSession(ctx context.Context, req cli.CreateSessionReq) (*cli.CreateSessionResp, error)
	SubmitTurn(ctx context.Context, threadID string, req cli.SubmitTurnReq) (*cli.SubmitTurnResp, error)
	ControlTurn(ctx context.Context, threadID, turnID string, req cli.ControlTurnReq) (*cli.ControlTurnResp, error)
	GetThreadSnapshot(ctx context.Context, threadID string) (*cli.ThreadSnapshot, error)
	ListInbox(ctx context.Context, status string) ([]cli.InboxItem, error)
	ResolveInbox(ctx context.Context, itemID string, req cli.ResolveInboxReq) (*cli.ResolveInboxResp, error)
	StreamThreadEvents(ctx context.Context, threadID string, cursor int64, onFrame func(cli.ThreadSSEFrame) error) error
	StreamInboxEvents(ctx context.Context, onEvent func(cli.SSEEvent)) error
}

var _ API = (*cli.Client)(nil)

// Options configures Bridge display metadata and optional initial session attachment.
type Options struct {
	Title         string
	Model         string
	ExecutionHint string
	SessionID     string
	ThreadID      string
	MaxReply      int
	Logger        *slog.Logger
}

type pendingQuestion struct {
	token        string
	item         cli.InboxItem
	msg          QuestionMsg
	configSHA256 string
}

// Bridge translates between dsh-skydive-win's HarnessPanel.exe NDJSON stdio protocol
// and the Lyon /v1 REST + Dual-Plane SSE contract.
type Bridge struct {
	api      API
	in       io.Reader
	out      io.Writer
	title    string
	model    string
	execHint string
	maxReply int
	logger   *slog.Logger

	writeMu sync.Mutex

	mu             sync.Mutex
	sid            string
	prevSID        string
	sessionID      string
	threadID       string
	activeTurnID   string
	activeRevision int64
	finishedTurns  map[string]bool
	busy           bool
	finished       bool
	steps          int
	replyBuf       strings.Builder
	reply          string
	sawTextDelta   bool
	status         string
	activity       *Activity
	visible        bool

	threadCancel context.CancelFunc
	threadGen    uint64

	activeToken    string
	activeItemID   string
	questionsByTok map[string]*pendingQuestion
	questionsByID  map[string]*pendingQuestion
	questionQueue  []string // item IDs waiting to be displayed

	runCtx context.Context
	wg     sync.WaitGroup
}

// NewBridge constructs a new Skydive <-> Lyon /v1 NDJSON bridge.
func NewBridge(api API, in io.Reader, out io.Writer, opts Options) *Bridge {
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = "电脑操作"
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = "Lyon Bruv /v1"
	}
	execHint := strings.ToUpper(strings.TrimSpace(opts.ExecutionHint))
	if execHint == "" {
		execHint = "AUTO"
	}
	maxReply := opts.MaxReply
	if maxReply <= 0 {
		maxReply = DefaultMaxReply
	}
	sid := strings.TrimSpace(opts.SessionID)
	if sid == "" {
		sid = "lyon-" + cli.NewUUIDv7()
	}
	return &Bridge{
		api:            api,
		in:             in,
		out:            out,
		title:          title,
		model:          model,
		execHint:       execHint,
		maxReply:       maxReply,
		logger:         opts.Logger,
		sid:            sid,
		sessionID:      strings.TrimSpace(opts.SessionID),
		threadID:       strings.TrimSpace(opts.ThreadID),
		status:         "就绪",
		visible:        true,
		finishedTurns:  make(map[string]bool),
		questionsByTok: make(map[string]*pendingQuestion),
		questionsByID:  make(map[string]*pendingQuestion),
	}
}

// SendControl writes a {"kind":"control","op":...} frame to the panel.
func (b *Bridge) SendControl(op string) error {
	return b.emit(ControlMsg{Kind: "control", Op: op})
}

func (b *Bridge) emit(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if b.out == nil {
		return nil
	}
	_, err = b.out.Write(raw)
	return err
}

func (b *Bridge) stateSnapshotLocked() StateMsg {
	var act *Activity
	if b.activity != nil {
		cp := *b.activity
		act = &cp
	}
	return StateMsg{
		Kind:     "state",
		SID:      b.sid,
		Model:    b.model,
		Title:    b.title,
		Busy:     b.busy,
		Status:   b.status,
		Reply:    b.reply,
		Steps:    b.steps,
		Activity: act,
		Finished: b.finished,
	}
}

func (b *Bridge) emitState() {
	b.mu.Lock()
	st := b.stateSnapshotLocked()
	b.mu.Unlock()
	_ = b.emit(st)
}

// Run starts Inbox SSE (and Thread SSE if attached), emits initial ready state, and
// processes incoming NDJSON frames until EOF or ctx cancellation.
func (b *Bridge) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		b.stopThreadStream()
		b.wg.Wait()
	}()

	b.mu.Lock()
	b.runCtx = runCtx
	initialTID := b.threadID
	b.mu.Unlock()

	// Start real-time Inbox SSE subscription.
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		if err := b.api.StreamInboxEvents(runCtx, b.onInboxEvent); err != nil && !errors.Is(err, context.Canceled) {
			if b.logger != nil {
				b.logger.Warn("inbox sse stopped", "err", err)
			}
		}
	}()

	if initialTID != "" {
		b.startThreadStream(runCtx, initialTID, 0)
	}

	// Emit initial ready state with non-empty sid so HarnessPanel.exe enables input immediately.
	b.emitState()

	type readResult struct {
		line []byte
		err  error
	}
	lines := make(chan readResult, 16)
	go func() {
		br := bufio.NewReaderSize(b.in, 32*1024)
		for {
			raw, err := br.ReadBytes('\n')
			if len(raw) > 0 {
				select {
				case lines <- readResult{line: raw}:
				case <-runCtx.Done():
					return
				}
			}
			if err != nil {
				select {
				case lines <- readResult{err: err}:
				case <-runCtx.Done():
				}
				return
			}
		}
	}()

	for {
		select {
		case <-runCtx.Done():
			return ctx.Err()
		case res := <-lines:
			if len(res.line) > 0 {
				trimmed := strings.TrimSpace(string(res.line))
				if trimmed != "" {
					var msg IncomingMsg
					if err := json.Unmarshal([]byte(trimmed), &msg); err == nil {
						b.handleMessage(runCtx, msg)
					}
				}
			}
			if res.err != nil {
				if errors.Is(res.err, io.EOF) {
					return nil
				}
				return res.err
			}
		}
	}
}

func (b *Bridge) stopThreadStream() {
	b.mu.Lock()
	cancel := b.threadCancel
	b.threadCancel = nil
	b.threadGen++
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (b *Bridge) startThreadStream(parentCtx context.Context, threadID string, cursor int64) {
	b.mu.Lock()
	if b.threadCancel != nil {
		b.threadCancel()
	}
	b.threadGen++
	gen := b.threadGen
	tCtx, tCancel := context.WithCancel(parentCtx)
	b.threadCancel = tCancel
	b.mu.Unlock()

	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer tCancel()
		err := b.api.StreamThreadEvents(tCtx, threadID, cursor, func(frame cli.ThreadSSEFrame) error {
			return b.onThreadFrame(tCtx, gen, threadID, frame)
		})
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, cli.ErrStopStream) {
			if b.logger != nil {
				b.logger.Warn("thread sse stopped", "thread_id", threadID, "err", err)
			}
		}
	}()
}

func (b *Bridge) handleMessage(ctx context.Context, msg IncomingMsg) {
	switch msg.Kind {
	case "visibility":
		b.mu.Lock()
		b.visible = msg.Visible
		b.mu.Unlock()

	case "send":
		b.handleSend(ctx, msg, false)

	case "steer":
		b.handleSteer(ctx, msg)

	case "interrupt":
		b.handleCancel(ctx, msg, true, "已暂停")

	case "stop":
		b.handleCancel(ctx, msg, true, "已暂停")

	case "takeover":
		b.handleCancel(ctx, msg, false, "已接管 · 自动操作已停止")

	case "new":
		b.handleNew(ctx, msg)

	case "answer":
		b.handleAnswer(ctx, msg)

	case "guide":
		// Clean degrade per lyon-v1-protocol Rule 3: Harness holds zero LLM keys and
		// never runs local LLM calls; read-only guide awaits a dedicated server endpoint.
		_ = b.emit(GuidedMsg{
			Kind:  "guided",
			Key:   msg.Key,
			Error: "只读引导需服务端无工具端点，暂未启用",
		})

	case "cancel-guide":
		// No in-flight guide call to cancel.
	}
}

func (b *Bridge) checkSID(sid string) bool {
	if sid == "" {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return sid == b.sid
}

func (b *Bridge) handleSend(ctx context.Context, msg IncomingMsg, allowFromBusySteerFallback bool) {
	if !b.checkSID(msg.SID) {
		_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: "会话已变化，请重试"})
		return
	}
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: "输入不能为空"})
		return
	}

	b.mu.Lock()
	if b.busy && !allowFromBusySteerFallback {
		b.mu.Unlock()
		_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: "正在执行，请先停止"})
		return
	}
	tid := b.threadID
	b.mu.Unlock()

	// Ensure a Lyon session + primary thread exists.
	if tid == "" {
		resp, err := b.api.CreateSession(ctx, cli.CreateSessionReq{RequestID: cli.NewUUIDv7()})
		if err != nil {
			_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: formatError(err)})
			return
		}
		sessID := resp.GetSessionID()
		tid = resp.GetThreadID()
		if tid == "" {
			_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: "服务端未返回 thread_id"})
			return
		}
		b.mu.Lock()
		b.prevSID = b.sid
		b.sessionID = sessID
		b.threadID = tid
		if sessID != "" {
			b.sid = sessID
		} else {
			b.sid = tid
		}
		runCtx := b.runCtx
		b.mu.Unlock()
		b.startThreadStream(runCtx, tid, 0)
	}

	input := formatInputWithContext(msg.App, msg.Note, text)

	b.mu.Lock()
	b.busy = true
	b.finished = false
	b.steps = 0
	b.replyBuf.Reset()
	b.reply = ""
	b.sawTextDelta = false
	b.activity = nil
	b.activeTurnID = ""
	b.activeRevision = 0
	b.status = "正在处理…"
	b.mu.Unlock()

	turnResp, err := b.api.SubmitTurn(ctx, tid, cli.SubmitTurnReq{
		RequestID:     cli.NewUUIDv7(),
		Input:         input,
		ExecutionHint: b.execHint,
	})
	if err != nil {
		b.mu.Lock()
		b.busy = false
		b.finished = false
		b.status = "发送失败"
		st := b.stateSnapshotLocked()
		b.mu.Unlock()
		_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: formatError(err)})
		_ = b.emit(st)
		return
	}

	b.mu.Lock()
	if turnResp != nil && turnResp.TurnID != "" && !b.finishedTurns[turnResp.TurnID] {
		b.activeTurnID = turnResp.TurnID
		b.activeRevision = turnResp.Revision
	}
	if b.busy && b.activity == nil && b.activeToken == "" {
		b.status = "正在处理…"
	}
	st := b.stateSnapshotLocked()
	b.mu.Unlock()

	_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: ""})
	_ = b.emit(st)
}

func (b *Bridge) handleSteer(ctx context.Context, msg IncomingMsg) {
	if !b.checkSID(msg.SID) {
		_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: "会话已变化，请重试"})
		return
	}
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: "输入不能为空"})
		return
	}

	b.mu.Lock()
	busy := b.busy
	tid := b.threadID
	turnID := b.activeTurnID
	b.mu.Unlock()

	// Native step-boundary STEER when a turn is active.
	// Omit ExpectedRevision because live Brain increments turn.Revision on every FSM
	// transition without emitting revision on every durable SSE frame.
	if busy && tid != "" && turnID != "" {
		resp, err := b.api.ControlTurn(ctx, tid, turnID, cli.ControlTurnReq{
			RequestID: cli.NewUUIDv7(),
			Kind:      "STEER",
			Text:      text,
		})
		if err == nil {
			b.mu.Lock()
			if resp != nil && resp.Revision > 0 {
				b.activeRevision = resp.Revision
			}
			b.status = "已收到补充指令"
			st := b.stateSnapshotLocked()
			b.mu.Unlock()
			_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: ""})
			_ = b.emit(st)
			return
		}
		if !isTurnAlreadyTerminal(err) {
			_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: formatError(err)})
			return
		}
		// 409 TURN_ALREADY_TERMINAL: mark old turn finished before submitting a new turn
		// so late SSE events from the terminal turn cannot be adopted into the new turn.
		b.mu.Lock()
		b.finishedTurns[turnID] = true
		b.mu.Unlock()
		b.handleSend(ctx, msg, true)
		return
	}

	// Idle: treat steer as a regular send.
	b.handleSend(ctx, msg, false)
}

func (b *Bridge) handleCancel(ctx context.Context, msg IncomingMsg, sendAck bool, statusText string) {
	b.mu.Lock()
	validSID := msg.SID == "" || msg.SID == b.sid || (!sendAck && msg.SID == b.prevSID)
	if !validSID {
		b.mu.Unlock()
		if sendAck {
			_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: "会话已变化，请重试"})
		}
		return
	}
	tid := b.threadID
	turnID := b.activeTurnID
	b.mu.Unlock()

	if tid != "" && turnID != "" {
		_, err := b.api.ControlTurn(ctx, tid, turnID, cli.ControlTurnReq{
			RequestID: cli.NewUUIDv7(),
			Kind:      "CANCEL",
		})
		if err != nil && !isTurnAlreadyTerminal(err) && sendAck {
			_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: formatError(err)})
			return
		}
	}

	b.mu.Lock()
	b.busy = false
	b.finished = false
	b.activity = nil
	b.activeTurnID = ""
	b.status = statusText
	b.clearQuestionsLocked()
	st := b.stateSnapshotLocked()
	b.mu.Unlock()

	if sendAck {
		_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: ""})
	}
	_ = b.emit(DismissMsg{Kind: "dismiss"})
	_ = b.emit(st)
}

func (b *Bridge) handleNew(ctx context.Context, msg IncomingMsg) {
	if !b.checkSID(msg.SID) {
		_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: "会话已变化，请重试"})
		return
	}
	resp, err := b.api.CreateSession(ctx, cli.CreateSessionReq{RequestID: cli.NewUUIDv7()})
	if err != nil {
		_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: formatError(err)})
		return
	}
	sessID := resp.GetSessionID()
	tid := resp.GetThreadID()
	if tid == "" {
		_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: "服务端未返回 thread_id"})
		return
	}

	b.stopThreadStream()

	b.mu.Lock()
	hadQuestion := b.activeToken != ""
	b.prevSID = b.sid
	b.sessionID = sessID
	b.threadID = tid
	if sessID != "" {
		b.sid = sessID
	} else {
		b.sid = tid
	}
	b.activeTurnID = ""
	b.activeRevision = 0
	clear(b.finishedTurns)
	b.busy = false
	b.finished = false
	b.steps = 0
	b.replyBuf.Reset()
	b.reply = ""
	b.sawTextDelta = false
	b.activity = nil
	b.status = "就绪"
	b.clearQuestionsLocked()
	runCtx := b.runCtx
	st := b.stateSnapshotLocked()
	b.mu.Unlock()

	b.startThreadStream(runCtx, tid, 0)

	_ = b.emit(AckMsg{Kind: "ack", Key: msg.Key, Error: ""})
	if hadQuestion {
		_ = b.emit(DismissMsg{Kind: "dismiss"})
	}
	_ = b.emit(st)
}

func (b *Bridge) handleAnswer(ctx context.Context, msg IncomingMsg) {
	if msg.Token == "" {
		return
	}

	b.mu.Lock()
	pq, ok := b.questionsByTok[msg.Token]
	if !ok {
		b.mu.Unlock()
		return
	}
	delete(b.questionsByTok, msg.Token)
	delete(b.questionsByID, pq.item.ItemID)
	if b.activeToken == msg.Token {
		b.activeToken = ""
		b.activeItemID = ""
	}
	b.removeFromQueueLocked(pq.item.ItemID)
	b.mu.Unlock()

	// Rule 4 / Security invariant: NEVER call generic /v1/inbox/{id}/resolve for UNKNOWN_RECONCILE.
	if strings.EqualFold(strings.TrimSpace(pq.item.Kind), "UNKNOWN_RECONCILE") {
		b.mu.Lock()
		b.status = "需管理员对账 · 请使用 /admin reconcile 处理"
		st := b.stateSnapshotLocked()
		b.mu.Unlock()
		_ = b.emit(DismissMsg{Kind: "dismiss"})
		_ = b.emit(st)
		b.showNextQuestion()
		return
	}

	req := buildResolveInboxReq(pq, msg)
	_, err := b.api.ResolveInbox(ctx, pq.item.ItemID, req)
	_ = b.emit(DismissMsg{Kind: "dismiss"})

	if err != nil {
		b.mu.Lock()
		b.status = "提交失败：" + formatError(err)
		st := b.stateSnapshotLocked()
		b.mu.Unlock()
		_ = b.emit(st)
		b.showNextQuestion()
		return
	}

	if !b.showNextQuestion() {
		b.mu.Lock()
		if b.busy {
			b.status = "正在处理…"
		} else {
			b.status = "就绪"
		}
		st := b.stateSnapshotLocked()
		b.mu.Unlock()
		_ = b.emit(st)
	}
}

func buildResolveInboxReq(pq *pendingQuestion, msg IncomingMsg) cli.ResolveInboxReq {
	req := cli.ResolveInboxReq{RequestID: cli.NewUUIDv7()}
	switch strings.ToUpper(strings.TrimSpace(pq.item.Kind)) {
	case "APPROVAL":
		if msg.Allow && !msg.Cancel {
			req.Decision = "ALLOW_ONCE"
		} else {
			req.Decision = "DENY"
		}
	case "QUESTION", "BOT_ESCALATION":
		if msg.Cancel {
			req.Answer = "[USER_CANCELLED]"
		} else {
			var parts []string
			if len(msg.Selected) > 0 {
				parts = append(parts, strings.Join(msg.Selected, ", "))
			}
			if custom := strings.TrimSpace(msg.Custom); custom != "" {
				parts = append(parts, custom)
			}
			ans := strings.Join(parts, "; ")
			if ans == "" {
				ans = "[USER_CANCELLED]"
			}
			req.Answer = ans
		}
	case "BOT_CREATE_PROPOSAL", "SKILL_CREATE_PROPOSAL":
		if msg.Allow && !msg.Cancel {
			req.Decision = "APPROVE"
		} else {
			req.Decision = "DENY"
		}
	case "ROUTINE_CREATE_PROPOSAL":
		if msg.Allow && !msg.Cancel {
			req.Decision = "CONFIRM"
		} else {
			req.Decision = "DENY"
		}
	case "MCP_TRUST":
		if msg.Allow && !msg.Cancel {
			req.Decision = "TRUST"
		} else {
			req.Decision = "REJECT"
		}
		req.ConfigSHA256 = pq.configSHA256
	default:
		if msg.Allow && !msg.Cancel {
			req.Decision = "APPROVE"
		} else {
			req.Decision = "DENY"
		}
	}
	return req
}

func (b *Bridge) onThreadFrame(ctx context.Context, gen uint64, threadID string, frame cli.ThreadSSEFrame) error {
	b.mu.Lock()
	if b.threadGen != gen || b.threadID != threadID {
		b.mu.Unlock()
		return cli.ErrStopStream
	}
	b.mu.Unlock()

	switch frame.EventType {
	case "delta":
		if frame.Delta == nil {
			return nil
		}
		b.handleDeltaEvent(frame.Delta)

	case "durable":
		if frame.Durable == nil {
			return nil
		}
		b.handleDurableEvent(frame.Durable)

	case "resync":
		if frame.Resync == nil {
			return nil
		}
		snap, err := b.api.GetThreadSnapshot(ctx, threadID)
		if err != nil || snap == nil {
			return nil
		}
		// Rule 5: Replace local durable cursor & delta cursor on StreamThreadEvents.
		frame.Resync.Snapshot = snap
		b.applyThreadSnapshot(snap)
	}
	return nil
}

func (b *Bridge) handleDeltaEvent(dl *cli.ThreadDeltaEvent) {
	b.mu.Lock()
	if dl.TurnID != "" && b.finishedTurns[dl.TurnID] {
		b.mu.Unlock()
		return
	}
	if dl.TurnID != "" && b.activeTurnID != "" && dl.TurnID != b.activeTurnID {
		b.mu.Unlock()
		return
	}
	switch dl.Kind {
	case "draft.reset":
		b.replyBuf.Reset()
		b.reply = ""
		b.sawTextDelta = false
		b.mu.Unlock()
	case "assistant.text.delta":
		if dl.Text == "" {
			b.mu.Unlock()
			return
		}
		b.replyBuf.WriteString(dl.Text)
		b.sawTextDelta = true
		b.reply = FoldReply(b.replyBuf.String(), b.maxReply)
		st := b.stateSnapshotLocked()
		b.mu.Unlock()
		_ = b.emit(st)
	case "assistant.thinking.delta":
		if b.busy && b.status == "正在处理…" {
			b.status = "正在思考…"
			st := b.stateSnapshotLocked()
			b.mu.Unlock()
			_ = b.emit(st)
			return
		}
		b.mu.Unlock()
	default:
		b.mu.Unlock()
	}
}

func (b *Bridge) handleDurableEvent(d *cli.DurableThreadEvent) {
	var payload map[string]any
	if len(d.Payload) > 0 {
		_ = json.Unmarshal(d.Payload, &payload)
	}

	b.mu.Lock()
	if d.TurnID != "" && b.finishedTurns[d.TurnID] {
		b.mu.Unlock()
		return
	}
	if d.TurnID != "" && b.activeTurnID != "" && d.TurnID != b.activeTurnID {
		b.mu.Unlock()
		return
	}
	if d.TurnID != "" && b.activeTurnID == "" && b.busy {
		b.activeTurnID = d.TurnID
	}
	if d.Revision > 0 {
		b.activeRevision = d.Revision
	} else if v, ok := payload["revision"].(float64); ok && int64(v) > 0 {
		b.activeRevision = int64(v)
	}

	emitDismiss := false
	emitState := false

	switch d.Kind {
	case "tool.started", "step.started":
		b.steps++
		name := firstNonEmpty(strField(payload, "tool", "tool_name", "name"), "tool")
		rawArgs := payload["arguments"]
		if rawArgs == nil {
			rawArgs = payload["args"]
		}
		act := ClassifyToolActivity(name, rawArgs, b.steps)
		b.activity = &act
		b.status = act.Label
		emitState = true

	case "tool.completed", "step.completed", "tool_result":
		b.replyBuf.Reset()
		b.sawTextDelta = false
		b.activity = nil
		if isErr, _ := payload["is_error"].(bool); isErr {
			b.status = "操作未成功 · 正在检查"
		} else {
			b.status = "正在核对结果…"
		}
		emitState = true

	case "tool.failed", "step.failed":
		b.replyBuf.Reset()
		b.sawTextDelta = false
		b.activity = nil
		b.status = "操作未成功 · 正在检查"
		emitState = true

	case "assistant.message", "assistant_message":
		if rawTCs, ok := payload["tool_calls"].([]any); ok && len(rawTCs) > 0 {
			for _, rawTC := range rawTCs {
				tcMap, ok := rawTC.(map[string]any)
				if !ok {
					continue
				}
				b.steps++
				name := firstNonEmpty(strField(tcMap, "name", "tool", "tool_name"), "tool")
				rawArgs := tcMap["arguments"]
				if rawArgs == nil {
					rawArgs = tcMap["args"]
				}
				act := ClassifyToolActivity(name, rawArgs, b.steps)
				b.activity = &act
				b.status = act.Label
				emitState = true
			}
		}
		txt := strField(payload, "text", "content")
		if txt != "" && (!b.sawTextDelta || b.replyBuf.Len() == 0) {
			b.replyBuf.Reset()
			b.replyBuf.WriteString(txt)
			b.reply = FoldReply(txt, b.maxReply)
			emitState = true
		}

	case "turn.waiting":
		b.activity = nil
		b.status = "等待确认…"
		emitState = true

	case "turn.succeeded", "turn.completed", "turn.done":
		if d.TurnID != "" {
			b.finishedTurns[d.TurnID] = true
		}
		if !b.sawTextDelta && b.replyBuf.Len() == 0 {
			if txt := strField(payload, "content", "text"); txt != "" {
				b.replyBuf.WriteString(txt)
				b.reply = FoldReply(txt, b.maxReply)
			}
		}
		if b.reply == "" {
			b.reply = "本次未收到操作结果。"
		}
		if b.activeToken != "" {
			emitDismiss = true
			b.clearQuestionsLocked()
		}
		b.busy = false
		b.finished = true
		b.activity = nil
		b.activeTurnID = ""
		b.status = "就绪"
		emitState = true

	case "turn.failed", "turn_failed":
		if d.TurnID != "" {
			b.finishedTurns[d.TurnID] = true
		}
		errMsg := strField(payload, "error", "reason", "message")
		if b.reply == "" {
			if errMsg != "" {
				b.reply = FoldReply(errMsg, b.maxReply)
			} else {
				b.reply = "操作失败，请检查模型连接或授权。"
			}
		}
		if b.activeToken != "" {
			emitDismiss = true
			b.clearQuestionsLocked()
		}
		b.busy = false
		b.finished = false
		b.activity = nil
		b.activeTurnID = ""
		b.status = "执行失败"
		emitState = true

	case "turn.cancelled", "turn.canceled":
		if d.TurnID != "" {
			b.finishedTurns[d.TurnID] = true
		}
		if b.activeToken != "" {
			emitDismiss = true
			b.clearQuestionsLocked()
		}
		b.busy = false
		b.finished = false
		b.activity = nil
		b.activeTurnID = ""
		b.status = "已暂停"
		emitState = true

	case "turn.paused":
		b.busy = false
		b.finished = false
		b.activity = nil
		b.status = "已暂停"
		emitState = true
	}

	var st StateMsg
	if emitState {
		st = b.stateSnapshotLocked()
	}
	b.mu.Unlock()

	if emitDismiss {
		_ = b.emit(DismissMsg{Kind: "dismiss"})
	}
	if emitState {
		_ = b.emit(st)
	}
}

func (b *Bridge) applyThreadSnapshot(snap *cli.ThreadSnapshot) {
	b.mu.Lock()
	if snap.Revision > 0 {
		b.activeRevision = snap.Revision
	}
	switch strings.ToUpper(strings.TrimSpace(snap.Status)) {
	case "RUNNING":
		b.busy = true
		if snap.TurnID != "" {
			b.activeTurnID = snap.TurnID
		}
		b.status = "正在处理…"
	case "WAITING":
		b.busy = true
		if snap.TurnID != "" {
			b.activeTurnID = snap.TurnID
		}
		b.status = "等待确认…"
	case "SUCCEEDED", "COMPLETED":
		if snap.TurnID != "" {
			b.finishedTurns[snap.TurnID] = true
		}
		b.busy = false
		b.finished = true
		b.activeTurnID = ""
		b.activity = nil
		b.status = "就绪"
	case "FAILED":
		if snap.TurnID != "" {
			b.finishedTurns[snap.TurnID] = true
		}
		b.busy = false
		b.finished = false
		b.activeTurnID = ""
		b.activity = nil
		b.status = "执行失败"
	case "CANCELLED", "CANCELED", "PAUSED":
		if snap.TurnID != "" && strings.ToUpper(strings.TrimSpace(snap.Status)) != "PAUSED" {
			b.finishedTurns[snap.TurnID] = true
		}
		b.busy = false
		b.finished = false
		b.activeTurnID = ""
		b.activity = nil
		b.status = "已暂停"
	}
	st := b.stateSnapshotLocked()
	b.mu.Unlock()
	_ = b.emit(st)
}

func (b *Bridge) onInboxEvent(evt cli.SSEEvent) {
	var item cli.InboxItem
	if evt.Item != nil {
		item = *evt.Item
	} else if evt.EventType == "inbox_item" && evt.Data != "" {
		if err := json.Unmarshal([]byte(evt.Data), &item); err != nil {
			return
		}
	}
	if item.ItemID == "" {
		return
	}

	status := strings.ToUpper(strings.TrimSpace(item.Status))
	switch status {
	case "OPEN":
		b.handleInboxOpen(item)
	case "RESOLVED", "CANCELLED", "CANCELED":
		b.handleInboxClosed(item)
	}
}

func (b *Bridge) handleInboxOpen(item cli.InboxItem) {
	b.mu.Lock()
	if !b.matchesActiveScopeLocked(item) {
		b.mu.Unlock()
		return
	}
	if _, exists := b.questionsByID[item.ItemID]; exists {
		b.mu.Unlock()
		return
	}

	pq := buildPendingQuestion(item)
	b.questionsByID[item.ItemID] = pq
	b.questionsByTok[pq.token] = pq

	if b.activeToken == "" {
		b.activeToken = pq.token
		b.activeItemID = item.ItemID
		if pq.msg.Secure {
			b.status = "需要你确认"
		} else {
			b.status = "需要你回答"
		}
		st := b.stateSnapshotLocked()
		qMsg := pq.msg
		b.mu.Unlock()
		_ = b.emit(st)
		_ = b.emit(qMsg)
		return
	}

	b.questionQueue = append(b.questionQueue, item.ItemID)
	b.mu.Unlock()
}

func (b *Bridge) handleInboxClosed(item cli.InboxItem) {
	b.mu.Lock()
	pq, tracked := b.questionsByID[item.ItemID]
	if !tracked {
		b.mu.Unlock()
		return
	}
	wasActive := b.activeItemID == item.ItemID
	delete(b.questionsByID, item.ItemID)
	delete(b.questionsByTok, pq.token)
	b.removeFromQueueLocked(item.ItemID)
	if wasActive {
		b.activeToken = ""
		b.activeItemID = ""
	}
	b.mu.Unlock()

	if !wasActive {
		return
	}
	// Multi-device auto-dismiss (e.g. resolved from TUI or another device).
	_ = b.emit(DismissMsg{Kind: "dismiss"})
	if !b.showNextQuestion() {
		b.mu.Lock()
		if b.busy {
			b.status = "正在处理…"
		} else {
			b.status = "就绪"
		}
		st := b.stateSnapshotLocked()
		b.mu.Unlock()
		_ = b.emit(st)
	}
}

func (b *Bridge) showNextQuestion() bool {
	b.mu.Lock()
	if b.activeToken != "" {
		b.mu.Unlock()
		return true
	}
	for len(b.questionQueue) > 0 {
		nextID := b.questionQueue[0]
		b.questionQueue = b.questionQueue[1:]
		pq, ok := b.questionsByID[nextID]
		if !ok {
			continue
		}
		b.activeToken = pq.token
		b.activeItemID = pq.item.ItemID
		if pq.msg.Secure {
			b.status = "需要你确认"
		} else {
			b.status = "需要你回答"
		}
		st := b.stateSnapshotLocked()
		qMsg := pq.msg
		b.mu.Unlock()
		_ = b.emit(st)
		_ = b.emit(qMsg)
		return true
	}
	b.mu.Unlock()
	return false
}

func (b *Bridge) matchesActiveScopeLocked(item cli.InboxItem) bool {
	if item.ThreadID != "" {
		return b.threadID != "" && item.ThreadID == b.threadID
	}
	if item.SessionID != "" {
		return b.sessionID != "" && item.SessionID == b.sessionID
	}
	return b.threadID != ""
}

func (b *Bridge) clearQuestionsLocked() {
	b.activeToken = ""
	b.activeItemID = ""
	clear(b.questionsByTok)
	clear(b.questionsByID)
	b.questionQueue = nil
}

func (b *Bridge) removeFromQueueLocked(itemID string) {
	if len(b.questionQueue) == 0 {
		return
	}
	out := b.questionQueue[:0]
	for _, id := range b.questionQueue {
		if id != itemID {
			out = append(out, id)
		}
	}
	b.questionQueue = out
}

func buildPendingQuestion(item cli.InboxItem) *pendingQuestion {
	var payload map[string]any
	if len(item.PayloadJSON) > 0 {
		_ = json.Unmarshal(item.PayloadJSON, &payload)
	}
	tok := cli.NewUUIDv7()
	cfgSHA := strField(payload, "config_sha256", "config_sha")

	q := QuestionMsg{
		Kind:    "question",
		Token:   tok,
		Options: []string{},
	}

	switch strings.ToUpper(strings.TrimSpace(item.Kind)) {
	case "APPROVAL":
		toolName := firstNonEmpty(strField(payload, "tool_name", "tool"), "工具")
		q.Secure = true
		q.Title = firstNonEmpty(item.Title, "允许调用 "+toolName+" 吗？")
		q.Detail = firstNonEmpty(strField(payload, "reason", "detail", "command", "summary"), "")
		q.Yes = "允许一次"
		q.No = "拒绝"

	case "QUESTION", "BOT_ESCALATION":
		q.Secure = false
		q.Title = firstNonEmpty(strField(payload, "question"), item.Title, "需要你回答")
		q.Detail = strField(payload, "detail", "context", "reason")
		q.Options = extractStringSlice(payload["options"])
		if q.Options == nil {
			q.Options = []string{}
		}
		q.Multi, _ = payload["multi_select"].(bool)
		q.Yes = "回复"
		q.No = "取消"

	case "BOT_CREATE_PROPOSAL", "ROUTINE_CREATE_PROPOSAL", "SKILL_CREATE_PROPOSAL":
		q.Secure = true
		q.Title = firstNonEmpty(item.Title, "确认提案："+item.Kind)
		q.Detail = firstNonEmpty(strField(payload, "description", "summary", "reason"), "")
		q.Yes = "确认"
		q.No = "拒绝"

	case "MCP_TRUST":
		q.Secure = true
		q.Title = firstNonEmpty(item.Title, "信任 MCP 配置吗？")
		detail := strField(payload, "detail", "reason")
		if cfgSHA != "" {
			if detail != "" {
				detail += " · "
			}
			shortSHA := cfgSHA
			if len(shortSHA) > 12 {
				shortSHA = shortSHA[:12]
			}
			detail += "SHA-256: " + shortSHA
		}
		q.Detail = detail
		q.Yes = "信任"
		q.No = "拒绝"

	case "UNKNOWN_RECONCILE":
		q.Secure = true
		q.Title = firstNonEmpty(item.Title, "步骤状态未知（需管理员对账）")
		q.Detail = "此步骤无法通过普通审批解决，请由管理员执行 /admin reconcile。"
		q.Yes = "知道了"
		q.No = "关闭"

	default:
		q.Secure = true
		q.Title = firstNonEmpty(item.Title, item.Kind)
		q.Detail = strField(payload, "detail", "reason")
		q.Yes = "确认"
		q.No = "拒绝"
	}

	return &pendingQuestion{
		token:        tok,
		item:         item,
		msg:          q,
		configSHA256: cfgSHA,
	}
}

func formatInputWithContext(app, note, text string) string {
	app = strings.TrimSpace(app)
	note = strings.TrimSpace(note)
	switch {
	case app != "" && note != "":
		return fmt.Sprintf("[app:%s | note:%s]\n%s", app, note, text)
	case app != "":
		return fmt.Sprintf("[app:%s]\n%s", app, text)
	case note != "":
		return fmt.Sprintf("[note:%s]\n%s", note, text)
	default:
		return text
	}
}

func isTurnAlreadyTerminal(err error) bool {
	var apiErr *cli.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
		code := strings.ToUpper(strings.TrimSpace(apiErr.Code))
		msg := strings.ToUpper(apiErr.Message)
		return code == "" || code == "TURN_ALREADY_TERMINAL" || strings.Contains(code, "TERMINAL") || strings.Contains(msg, "TERMINAL")
	}
	return false
}

func formatError(err error) string {
	if err == nil {
		return ""
	}
	s := strings.TrimSpace(err.Error())
	if runes := []rune(s); len(runes) > 120 {
		return string(runes[:120]) + "…"
	}
	return s
}

func strField(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func extractStringSlice(raw any) []string {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		switch item := v.(type) {
		case string:
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		case map[string]any:
			if lbl := strField(item, "label", "text", "value"); lbl != "" {
				out = append(out, lbl)
			}
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
