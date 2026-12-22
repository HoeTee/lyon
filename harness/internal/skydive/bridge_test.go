package skydive

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/king-ly01/lyon-harness/internal/cli"
)

func TestVerifyPanelIntegrity(t *testing.T) {
	payload := []byte("fake-harness-panel-binary-payload-v2.4")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])

	t.Run("valid manifest and binary", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, PanelExecutableName), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"HarnessPanel.exe": %q}`, hexSum)
		if err := os.WriteFile(filepath.Join(dir, IntegrityManifestName), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := VerifyPanelIntegrity(dir); err != nil {
			t.Fatalf("expected pass, got %v", err)
		}
	})

	t.Run("strips UTF-8 BOM from integrity.json", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, PanelExecutableName), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		bom := []byte{0xEF, 0xBB, 0xBF}
		manifest := append(bom, []byte(fmt.Sprintf(`{"HarnessPanel.exe": %q}`, hexSum))...)
		if err := os.WriteFile(filepath.Join(dir, IntegrityManifestName), manifest, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := VerifyPanelIntegrity(dir); err != nil {
			t.Fatalf("expected BOM manifest to pass, got %v", err)
		}
	})

	t.Run("rejects tampered executable", func(t *testing.T) {
		dir := t.TempDir()
		tampered := append([]byte(nil), payload...)
		tampered[0] ^= 0xFF
		if err := os.WriteFile(filepath.Join(dir, PanelExecutableName), tampered, 0o600); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"HarnessPanel.exe": %q}`, hexSum)
		if err := os.WriteFile(filepath.Join(dir, IntegrityManifestName), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		err := VerifyPanelIntegrity(dir)
		if err == nil || !strings.Contains(err.Error(), "已拒绝启动") {
			t.Fatalf("expected tamper rejection error, got %v", err)
		}
	})

	t.Run("rejects malformed digest and missing files", func(t *testing.T) {
		dir := t.TempDir()
		if err := VerifyPanelIntegrity(dir); err == nil {
			t.Fatal("expected error for missing integrity.json")
		}
		if err := os.WriteFile(filepath.Join(dir, IntegrityManifestName), []byte(`{"HarnessPanel.exe":"NOTHEX"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := VerifyPanelIntegrity(dir); err == nil {
			t.Fatal("expected error for invalid hex digest")
		}
	})
}

func TestFoldReplyAndClassifyToolActivity(t *testing.T) {
	short := "操作完成。"
	if got := FoldReply(short, 4000); got != short {
		t.Fatalf("short reply modified: %q", got)
	}

	long := strings.Repeat("中", 4500)
	folded := FoldReply(long, 4000)
	if len([]rune(folded)) > 4000 {
		t.Fatalf("folded reply exceeded max runes: %d", len([]rune(folded)))
	}
	if !strings.Contains(folded, "已折叠") {
		t.Fatalf("expected Chinese fold marker in %q", folded[:80])
	}

	cuaAct := ClassifyToolActivity("cua_run_code", map[string]any{
		"code": `app.getAXState(); app.click(120, 340); app.typeText("secret-password")`,
	}, 2)
	if cuaAct.Icon != "click" || !strings.Contains(cuaAct.Label, "点击控件") || strings.Contains(cuaAct.Label, "secret-password") {
		t.Fatalf("unexpected CUA activity: %+v", cuaAct)
	}

	toolAct := ClassifyToolActivity("bash", map[string]any{"cmd": "rm -rf /tmp/x"}, 3)
	if toolAct.Icon != "tool" || toolAct.Label != "运行命令" || toolAct.Step != 3 {
		t.Fatalf("unexpected bash activity: %+v", toolAct)
	}
}

// mockV1Server simulates a full Lyon /v1 REST + Dual-Plane SSE + Inbox SSE server.
type mockV1Server struct {
	t   *testing.T
	srv *httptest.Server

	mu               sync.Mutex
	sessionSeq       int
	turnSeq          int
	submitted        []cli.SubmitTurnReq
	controls         []cli.ControlTurnReq
	controlRawBodies []string
	serverRev        int64
	onSubmitTurn     func(tid, turnID string)
	resolved         map[string]cli.ResolveInboxReq
	resolveCount     atomic.Int32
	steerTerminal    bool

	threadStreams map[string]chan string
	threadLastIDs map[string][]string
	inboxCh       chan string
	snapshotResp  *cli.ThreadSnapshot
	snapshotHits  atomic.Int32
}

func newMockV1Server(t *testing.T) *mockV1Server {
	t.Helper()
	m := &mockV1Server{
		t:             t,
		resolved:      make(map[string]cli.ResolveInboxReq),
		threadStreams: make(map[string]chan string),
		threadLastIDs: make(map[string][]string),
		inboxCh:       make(chan string, 64),
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockV1Server) threadChan(tid string) chan string {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch, ok := m.threadStreams[tid]
	if !ok {
		ch = make(chan string, 64)
		m.threadStreams[tid] = ch
	}
	return ch
}

func (m *mockV1Server) pushThreadSSE(tid, rawFrame string) {
	m.threadChan(tid) <- rawFrame
}

func (m *mockV1Server) pushInboxSSE(item cli.InboxItem) {
	b, _ := json.Marshal(item)
	m.inboxCh <- fmt.Sprintf("id: %s\nevent: inbox_item\ndata: %s\n\n", item.ItemID, b)
}

func (m *mockV1Server) handle(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && path == "/v1/sessions":
		m.mu.Lock()
		m.sessionSeq++
		seq := m.sessionSeq
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(cli.CreateSessionResp{
			SessionID: fmt.Sprintf("sess_%d", seq),
			ThreadID:  fmt.Sprintf("th_%d", seq),
			BotID:     fmt.Sprintf("bot_%d", seq),
		})

	case r.Method == http.MethodPost && strings.HasPrefix(path, "/v1/threads/") && strings.HasSuffix(path, "/turns"):
		tid := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/threads/"), "/turns")
		var req cli.SubmitTurnReq
		_ = json.NewDecoder(r.Body).Decode(&req)
		m.mu.Lock()
		m.turnSeq++
		seq := m.turnSeq
		m.submitted = append(m.submitted, req)
		hook := m.onSubmitTurn
		m.mu.Unlock()
		turnID := fmt.Sprintf("turn_%d", seq)
		if hook != nil {
			hook(tid, turnID)
		}
		_ = json.NewEncoder(w).Encode(cli.SubmitTurnResp{
			TurnID:   turnID,
			ThreadID: tid,
			Status:   "RUNNING",
			Revision: 1,
		})

	case r.Method == http.MethodPost && strings.HasPrefix(path, "/v1/threads/") && strings.HasSuffix(path, "/control"):
		rawBody, _ := io.ReadAll(r.Body)
		var req cli.ControlTurnReq
		_ = json.Unmarshal(rawBody, &req)
		m.mu.Lock()
		m.controls = append(m.controls, req)
		m.controlRawBodies = append(m.controlRawBodies, string(rawBody))
		term := m.steerTerminal && req.Kind == "STEER"
		srvRev := m.serverRev
		m.mu.Unlock()
		if srvRev > 0 && req.ExpectedRevision > 0 && req.ExpectedRevision != srvRev {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "CONFLICT",
				"message": "expected_revision mismatch",
			})
			return
		}
		if term {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "TURN_ALREADY_TERMINAL",
				"message": "turn already terminal",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(cli.ControlTurnResp{
			Status:   "OK",
			Revision: srvRev + 1,
		})

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/threads/") && strings.HasSuffix(path, "/snapshot"):
		m.snapshotHits.Add(1)
		m.mu.Lock()
		snap := m.snapshotResp
		m.mu.Unlock()
		if snap == nil {
			snap = &cli.ThreadSnapshot{ThreadID: "th_1", LastSeq: 5, Status: "RUNNING", TurnID: "turn_1", Revision: 2}
		}
		_ = json.NewEncoder(w).Encode(snap)

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/threads/") && strings.HasSuffix(path, "/events"):
		tid := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/threads/"), "/events")
		m.mu.Lock()
		m.threadLastIDs[tid] = append(m.threadLastIDs[tid], r.Header.Get("Last-Event-ID"))
		m.mu.Unlock()
		ch := m.threadChan(tid)
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		fl.Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case frame := <-ch:
				if frame == "__DROP__" {
					return
				}
				_, _ = io.WriteString(w, frame)
				fl.Flush()
			}
		}

	case r.Method == http.MethodGet && path == "/v1/inbox/events":
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		fl.Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case frame := <-m.inboxCh:
				_, _ = io.WriteString(w, frame)
				fl.Flush()
			}
		}

	case r.Method == http.MethodPost && strings.HasPrefix(path, "/v1/inbox/") && strings.HasSuffix(path, "/resolve"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/inbox/"), "/resolve")
		var req cli.ResolveInboxReq
		_ = json.NewDecoder(r.Body).Decode(&req)
		m.resolveCount.Add(1)
		m.mu.Lock()
		m.resolved[id] = req
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(cli.ResolveInboxResp{ItemID: id, Status: "RESOLVED"})

	default:
		http.NotFound(w, r)
	}
}

type panelHarness struct {
	t      *testing.T
	bridge *Bridge
	inW    *io.PipeWriter
	frames chan map[string]any
	cancel context.CancelFunc
	done   chan error
}

func startPanelHarness(t *testing.T, srv *mockV1Server) *panelHarness {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	client := cli.NewClient(cli.Config{RuntimeURL: srv.srv.URL, UserAPIKey: "tok_test"})
	client.ReconnectMinDelay = 10 * time.Millisecond
	client.ReconnectMaxDelay = 30 * time.Millisecond

	b := NewBridge(client, inR, outW, Options{Title: "电脑操作", Model: "lyon-test"})
	ctx, cancel := context.WithCancel(context.Background())

	h := &panelHarness{
		t:      t,
		bridge: b,
		inW:    inW,
		frames: make(chan map[string]any, 128),
		cancel: cancel,
		done:   make(chan error, 1),
	}

	go func() {
		sc := bufio.NewReaderSize(outR, 32*1024)
		for {
			line, err := sc.ReadBytes('\n')
			if len(line) > 0 {
				var m map[string]any
				if json.Unmarshal(line, &m) == nil {
					h.frames <- m
				}
			}
			if err != nil {
				return
			}
		}
	}()

	go func() {
		h.done <- b.Run(ctx)
		_ = outW.Close()
	}()

	t.Cleanup(func() {
		cancel()
		_ = inW.Close()
		select {
		case <-h.done:
		case <-time.After(2 * time.Second):
		}
	})
	return h
}

func (h *panelHarness) sendPanel(v any) {
	h.t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.inW.Write(append(raw, '\n')); err != nil {
		h.t.Fatal(err)
	}
}

func (h *panelHarness) waitFor(desc string, pred func(map[string]any) bool) map[string]any {
	h.t.Helper()
	deadline := time.After(3 * time.Second)
	var seen []map[string]any
	for {
		select {
		case f := <-h.frames:
			seen = append(seen, f)
			if pred(f) {
				return f
			}
		case <-deadline:
			h.t.Fatalf("timed out waiting for %s; saw %d frames: %+v", desc, len(seen), seen)
		}
	}
}

func TestBridgeFullProtocolLifecycle(t *testing.T) {
	srv := newMockV1Server(t)
	h := startPanelHarness(t, srv)

	// 1. Initial ready state frame with non-empty sid and explicit steps=0.
	initState := h.waitFor("initial ready state", func(m map[string]any) bool {
		return m["kind"] == "state" && m["status"] == "就绪"
	})
	initSID, _ := initState["sid"].(string)
	if initSID == "" {
		t.Fatalf("expected non-empty initial sid, got %+v", initState)
	}
	if _, hasSteps := initState["steps"]; !hasSteps {
		t.Fatalf("expected explicit steps field for Conversation.cs canTake, got %+v", initState)
	}

	// 2. Visibility message + guide clean degrade + cancel-guide no-op.
	h.sendPanel(IncomingMsg{Kind: "visibility", Visible: false})
	h.sendPanel(IncomingMsg{Kind: "guide", SID: initSID, Key: "g1", Text: "点设置", Labels: []string{"设置"}})
	guided := h.waitFor("guide clean degrade", func(m map[string]any) bool {
		return m["kind"] == "guided" && m["key"] == "g1"
	})
	if guided["error"] != "只读引导需服务端无工具端点，暂未启用" {
		t.Fatalf("unexpected guide error: %+v", guided)
	}
	h.sendPanel(IncomingMsg{Kind: "cancel-guide", SID: initSID, Key: "g1"})

	// 3. Send with app & note -> CreateSession + SubmitTurn + ack + busy state.
	h.sendPanel(IncomingMsg{
		Kind: "send",
		SID:  initSID,
		Key:  "k_send1",
		App:  "notepad.exe",
		Note: "保存为 UTF-8",
		Text: "帮我整理文档",
	})
	h.waitFor("send ack", func(m map[string]any) bool {
		return m["kind"] == "ack" && m["key"] == "k_send1" && m["error"] == ""
	})
	busyState := h.waitFor("send busy state", func(m map[string]any) bool {
		return m["kind"] == "state" && m["busy"] == true && m["sid"] == "sess_1"
	})
	sid1 := busyState["sid"].(string)

	srv.mu.Lock()
	if len(srv.submitted) != 1 || !strings.Contains(srv.submitted[0].Input, "notepad.exe") || !strings.Contains(srv.submitted[0].Input, "保存为 UTF-8") || srv.submitted[0].ExecutionHint != "AUTO" || srv.submitted[0].RequestID == "" {
		t.Fatalf("unexpected SubmitTurnReq: %+v", srv.submitted)
	}
	srv.mu.Unlock()

	// 4. Plane-2 SSE: tool.started, tool.completed, delta, assistant.message, turn.waiting, resync, turn.succeeded.
	srv.pushThreadSSE("th_1", "id: 1\nevent: durable\ndata: {\"seq\":1,\"thread_id\":\"th_1\",\"turn_id\":\"turn_1\",\"revision\":1,\"kind\":\"tool.started\",\"payload\":{\"tool\":\"cua_run_code\",\"arguments\":{\"code\":\"app.click(10,20)\"}}}\n\n")
	h.waitFor("tool.started activity", func(m map[string]any) bool {
		act, _ := m["activity"].(map[string]any)
		return m["kind"] == "state" && m["steps"] == float64(1) && act != nil && act["icon"] == "click"
	})

	srv.pushThreadSSE("th_1", "id: 2\nevent: durable\ndata: {\"seq\":2,\"thread_id\":\"th_1\",\"turn_id\":\"turn_1\",\"kind\":\"tool.completed\",\"payload\":{\"tool\":\"cua_run_code\"}}\n\n")
	h.waitFor("tool.completed", func(m map[string]any) bool {
		return m["kind"] == "state" && m["status"] == "正在核对结果…"
	})

	srv.pushThreadSSE("th_1", "event: delta\ndata: {\"delta_id\":\"d1\",\"turn_id\":\"turn_1\",\"kind\":\"assistant.text.delta\",\"text\":\"文档已\"}\n\n")
	srv.pushThreadSSE("th_1", "event: delta\ndata: {\"delta_id\":\"d2\",\"turn_id\":\"turn_1\",\"kind\":\"assistant.text.delta\",\"text\":\"整理完成！\"}\n\n")
	h.waitFor("delta reply accumulated", func(m map[string]any) bool {
		return m["kind"] == "state" && m["reply"] == "文档已整理完成！"
	})

	// 5. Native STEER while busy!
	h.sendPanel(IncomingMsg{Kind: "steer", SID: sid1, Key: "k_steer1", Text: "顺便加个标题"})
	h.waitFor("steer ack", func(m map[string]any) bool {
		return m["kind"] == "ack" && m["key"] == "k_steer1" && m["error"] == ""
	})
	h.waitFor("steer status", func(m map[string]any) bool {
		return m["kind"] == "state" && m["status"] == "已收到补充指令"
	})
	srv.mu.Lock()
	if len(srv.controls) != 1 || srv.controls[0].Kind != "STEER" || srv.controls[0].Text != "顺便加个标题" {
		t.Fatalf("expected native STEER control, got %+v", srv.controls)
	}
	srv.mu.Unlock()

	// 6. Resync resets cursor downwards via GET /v1/threads/{tid}/snapshot!
	srv.mu.Lock()
	srv.snapshotResp = &cli.ThreadSnapshot{ThreadID: "th_1", LastSeq: 1, Status: "RUNNING", TurnID: "turn_1", Revision: 2}
	srv.mu.Unlock()
	srv.pushThreadSSE("th_1", "event: resync\ndata: {\"reason\":\"CURSOR_EXPIRED\"}\n\n")
	// Force SSE drop to verify reconnect sends replaced Last-Event-ID: 1!
	srv.pushThreadSSE("th_1", "__DROP__")
	srv.pushThreadSSE("th_1", "id: 3\nevent: durable\ndata: {\"seq\":3,\"thread_id\":\"th_1\",\"turn_id\":\"turn_1\",\"kind\":\"turn.succeeded\"}\n\n")
	h.waitFor("turn.succeeded", func(m map[string]any) bool {
		return m["kind"] == "state" && m["busy"] == false && m["finished"] == true && m["status"] == "就绪"
	})
	if srv.snapshotHits.Load() < 1 {
		t.Fatalf("expected GetThreadSnapshot on resync")
	}
	srv.mu.Lock()
	lastIDs := append([]string(nil), srv.threadLastIDs["th_1"]...)
	srv.mu.Unlock()
	if len(lastIDs) < 2 || lastIDs[1] != "1" {
		t.Fatalf("expected resync to replace reconnect Last-Event-ID to 1, got %v", lastIDs)
	}

	// 7. SendControl("exit") emits control frame.
	if err := h.bridge.SendControl("exit"); err != nil {
		t.Fatal(err)
	}
	h.waitFor("control exit", func(m map[string]any) bool {
		return m["kind"] == "control" && m["op"] == "exit"
	})
}

func TestBridgeSteer409FallbackAndCancelAndNew(t *testing.T) {
	srv := newMockV1Server(t)
	h := startPanelHarness(t, srv)

	initState := h.waitFor("init", func(m map[string]any) bool { return m["kind"] == "state" })
	initSID := initState["sid"].(string)

	// Start turn 1.
	h.sendPanel(IncomingMsg{Kind: "send", SID: initSID, Key: "s1", Text: "first"})
	st := h.waitFor("busy sess_1", func(m map[string]any) bool {
		return m["kind"] == "state" && m["busy"] == true && m["sid"] == "sess_1"
	})
	sid1 := st["sid"].(string)

	// Configure server to return 409 TURN_ALREADY_TERMINAL on STEER -> must fall back to SubmitTurn!
	srv.mu.Lock()
	srv.steerTerminal = true
	srv.mu.Unlock()

	h.sendPanel(IncomingMsg{Kind: "steer", SID: sid1, Key: "st_409", Text: "follow-up after terminal"})
	h.waitFor("steer 409 fallback ack", func(m map[string]any) bool {
		return m["kind"] == "ack" && m["key"] == "st_409" && m["error"] == ""
	})
	srv.mu.Lock()
	if len(srv.submitted) != 2 || srv.submitted[1].Input != "follow-up after terminal" {
		t.Fatalf("expected 409 STEER to fall back to SubmitTurn, submitted=%+v", srv.submitted)
	}
	srv.mu.Unlock()

	// Interrupt emits ack + dismiss + state{busy:false, status:"已暂停"}.
	h.sendPanel(IncomingMsg{Kind: "interrupt", SID: sid1, Key: "int1"})
	h.waitFor("interrupt ack", func(m map[string]any) bool {
		return m["kind"] == "ack" && m["key"] == "int1" && m["error"] == ""
	})
	h.waitFor("interrupt dismiss", func(m map[string]any) bool { return m["kind"] == "dismiss" })
	h.waitFor("interrupt paused", func(m map[string]any) bool {
		return m["kind"] == "state" && m["busy"] == false && m["finished"] == false && m["status"] == "已暂停"
	})

	// Start another turn and test takeover (NO ack, dismiss + "已接管 · 自动操作已停止").
	h.sendPanel(IncomingMsg{Kind: "send", SID: sid1, Key: "s2", Text: "second"})
	h.waitFor("s2 busy", func(m map[string]any) bool { return m["kind"] == "state" && m["busy"] == true })
	h.sendPanel(IncomingMsg{Kind: "takeover", SID: sid1, Key: "tk1"})
	h.waitFor("takeover dismiss", func(m map[string]any) bool { return m["kind"] == "dismiss" })
	h.waitFor("takeover state", func(m map[string]any) bool {
		return m["kind"] == "state" && m["busy"] == false && m["status"] == "已接管 · 自动操作已停止"
	})

	// New session rotation -> rebinds to th_2, resets sid/steps/reply.
	h.sendPanel(IncomingMsg{Kind: "new", SID: sid1, Key: "n1"})
	h.waitFor("new ack", func(m map[string]any) bool {
		return m["kind"] == "ack" && m["key"] == "n1" && m["error"] == ""
	})
	h.waitFor("new state sess_2", func(m map[string]any) bool {
		return m["kind"] == "state" && m["sid"] == "sess_2" && m["busy"] == false && m["steps"] == float64(0) && m["reply"] == "" && m["status"] == "就绪"
	})

	// Verify Plane-2 SSE is bound to th_2 now!
	srv.pushThreadSSE("th_2", "id: 1\nevent: durable\ndata: {\"seq\":1,\"thread_id\":\"th_2\",\"kind\":\"assistant.message\",\"payload\":{\"text\":\"hello from th_2\"}}\n\n")
	h.waitFor("th_2 assistant.message", func(m map[string]any) bool {
		return m["kind"] == "state" && m["sid"] == "sess_2" && m["reply"] == "hello from th_2"
	})
}

func TestBridgeInboxAllKindsAndRemoteAutoDismiss(t *testing.T) {
	srv := newMockV1Server(t)
	h := startPanelHarness(t, srv)

	initState := h.waitFor("init", func(m map[string]any) bool { return m["kind"] == "state" })
	initSID := initState["sid"].(string)

	// Activate sess_1 / th_1.
	h.sendPanel(IncomingMsg{Kind: "send", SID: initSID, Key: "s1", Text: "run task"})
	h.waitFor("busy sess_1", func(m map[string]any) bool { return m["kind"] == "state" && m["sid"] == "sess_1" && m["busy"] == true })

	// 1. APPROVAL -> ALLOW_ONCE
	srv.pushInboxSSE(cli.InboxItem{
		ItemID:      "inb_app",
		ThreadID:    "th_1",
		Kind:        "APPROVAL",
		Title:       "允许执行命令 rm -rf?",
		Status:      "OPEN",
		PayloadJSON: json.RawMessage(`{"tool_name":"bash","reason":"cleanup"}`),
	})
	qApp := h.waitFor("approval question", func(m map[string]any) bool {
		return m["kind"] == "question" && m["secure"] == true
	})
	h.sendPanel(IncomingMsg{Kind: "answer", Token: qApp["token"].(string), Allow: true})
	h.waitFor("approval dismiss", func(m map[string]any) bool { return m["kind"] == "dismiss" })
	srv.mu.Lock()
	if srv.resolved["inb_app"].Decision != "ALLOW_ONCE" {
		t.Fatalf("expected ALLOW_ONCE, got %+v", srv.resolved["inb_app"])
	}
	srv.mu.Unlock()

	// 2. QUESTION -> selected options
	srv.pushInboxSSE(cli.InboxItem{
		ItemID:      "inb_q",
		ThreadID:    "th_1",
		Kind:        "QUESTION",
		Title:       "选择输出格式",
		Status:      "OPEN",
		PayloadJSON: json.RawMessage(`{"question":"选择输出格式","options":["Markdown","JSON"],"multi_select":true}`),
	})
	qQ := h.waitFor("question card", func(m map[string]any) bool {
		return m["kind"] == "question" && m["secure"] == false && m["multi"] == true
	})
	h.sendPanel(IncomingMsg{Kind: "answer", Token: qQ["token"].(string), Allow: true, Selected: []string{"Markdown", "JSON"}})
	h.waitFor("question dismiss", func(m map[string]any) bool { return m["kind"] == "dismiss" })
	srv.mu.Lock()
	if srv.resolved["inb_q"].Answer != "Markdown, JSON" {
		t.Fatalf("expected 'Markdown, JSON', got %+v", srv.resolved["inb_q"])
	}
	srv.mu.Unlock()

	// 3. QUESTION cancel -> [USER_CANCELLED]
	srv.pushInboxSSE(cli.InboxItem{
		ItemID:   "inb_q_cancel",
		ThreadID: "th_1",
		Kind:     "BOT_ESCALATION",
		Title:    "是否继续？",
		Status:   "OPEN",
	})
	qCancel := h.waitFor("escalation card", func(m map[string]any) bool { return m["kind"] == "question" })
	h.sendPanel(IncomingMsg{Kind: "answer", Token: qCancel["token"].(string), Cancel: true})
	h.waitFor("escalation dismiss", func(m map[string]any) bool { return m["kind"] == "dismiss" })
	srv.mu.Lock()
	if srv.resolved["inb_q_cancel"].Answer != "[USER_CANCELLED]" {
		t.Fatalf("expected [USER_CANCELLED], got %+v", srv.resolved["inb_q_cancel"])
	}
	srv.mu.Unlock()

	// 4. Proposals & MCP_TRUST
	cases := []struct {
		id, kind, wantDec, wantSHA string
		payload                    string
	}{
		{"inb_bot", "BOT_CREATE_PROPOSAL", "APPROVE", "", `{"summary":"create scout"}`},
		{"inb_rtn", "ROUTINE_CREATE_PROPOSAL", "CONFIRM", "", `{"summary":"daily check"}`},
		{"inb_skl", "SKILL_CREATE_PROPOSAL", "APPROVE", "", `{"summary":"new skill"}`},
		{"inb_mcp", "MCP_TRUST", "TRUST", "deadbeef1234", `{"config_sha256":"deadbeef1234"}`},
	}
	for _, tc := range cases {
		srv.pushInboxSSE(cli.InboxItem{
			ItemID:      tc.id,
			ThreadID:    "th_1",
			Kind:        tc.kind,
			Title:       tc.kind,
			Status:      "OPEN",
			PayloadJSON: json.RawMessage(tc.payload),
		})
		q := h.waitFor(tc.kind+" card", func(m map[string]any) bool { return m["kind"] == "question" })
		h.sendPanel(IncomingMsg{Kind: "answer", Token: q["token"].(string), Allow: true})
		h.waitFor(tc.kind+" dismiss", func(m map[string]any) bool { return m["kind"] == "dismiss" })
		srv.mu.Lock()
		got := srv.resolved[tc.id]
		srv.mu.Unlock()
		if got.Decision != tc.wantDec || got.ConfigSHA256 != tc.wantSHA {
			t.Fatalf("%s: got %+v, want decision=%q sha=%q", tc.kind, got, tc.wantDec, tc.wantSHA)
		}
	}

	// 5. UNKNOWN_RECONCILE MUST NEVER call POST /v1/inbox/{id}/resolve!
	beforeCount := srv.resolveCount.Load()
	srv.pushInboxSSE(cli.InboxItem{
		ItemID:   "inb_unk",
		ThreadID: "th_1",
		Kind:     "UNKNOWN_RECONCILE",
		Title:    "D5 unknown step",
		Status:   "OPEN",
	})
	qUnk := h.waitFor("unknown reconcile card", func(m map[string]any) bool { return m["kind"] == "question" })
	h.sendPanel(IncomingMsg{Kind: "answer", Token: qUnk["token"].(string), Allow: true})
	h.waitFor("unknown dismiss", func(m map[string]any) bool { return m["kind"] == "dismiss" })
	stUnk := h.waitFor("unknown admin status", func(m map[string]any) bool {
		status, _ := m["status"].(string)
		return m["kind"] == "state" && strings.Contains(status, "/admin reconcile")
	})
	if stUnk == nil || srv.resolveCount.Load() != beforeCount {
		t.Fatalf("SECURITY VIOLATION: UNKNOWN_RECONCILE called generic ResolveInbox! count=%d->%d", beforeCount, srv.resolveCount.Load())
	}

	// 6. Remote RESOLVED on Inbox SSE -> auto-emits dismiss without user clicking panel!
	srv.pushInboxSSE(cli.InboxItem{
		ItemID:   "inb_remote",
		ThreadID: "th_1",
		Kind:     "APPROVAL",
		Title:    "Resolved on TUI",
		Status:   "OPEN",
	})
	h.waitFor("remote approval card", func(m map[string]any) bool { return m["kind"] == "question" })
	srv.pushInboxSSE(cli.InboxItem{
		ItemID:   "inb_remote",
		ThreadID: "th_1",
		Kind:     "APPROVAL",
		Title:    "Resolved on TUI",
		Status:   "RESOLVED",
	})
	h.waitFor("remote auto-dismiss", func(m map[string]any) bool { return m["kind"] == "dismiss" })
}

func TestBridgeControlTurnOmitsExpectedRevisionAfterServerBump(t *testing.T) {
	srv := newMockV1Server(t)
	h := startPanelHarness(t, srv)

	initState := h.waitFor("init", func(m map[string]any) bool { return m["kind"] == "state" })
	initSID := initState["sid"].(string)

	// Start turn 1 (SubmitTurn returns revision=1).
	h.sendPanel(IncomingMsg{Kind: "send", SID: initSID, Key: "s1", Text: "start"})
	st := h.waitFor("busy sess_1", func(m map[string]any) bool {
		return m["kind"] == "state" && m["sid"] == "sess_1" && m["busy"] == true
	})
	sid1 := st["sid"].(string)

	// Simulate live Brain advancing turn.Revision to 7 without emitting revision in durable SSE.
	srv.mu.Lock()
	srv.serverRev = 7
	srv.mu.Unlock()

	// 1. STEER must omit expected_revision and succeed despite serverRev=7!
	h.sendPanel(IncomingMsg{Kind: "steer", SID: sid1, Key: "st1", Text: "change plan"})
	h.waitFor("steer ack ok", func(m map[string]any) bool {
		return m["kind"] == "ack" && m["key"] == "st1" && m["error"] == ""
	})

	// 2. interrupt (CANCEL) must omit expected_revision and succeed!
	srv.mu.Lock()
	srv.serverRev = 12
	srv.mu.Unlock()
	h.sendPanel(IncomingMsg{Kind: "interrupt", SID: sid1, Key: "int1"})
	h.waitFor("interrupt ack ok", func(m map[string]any) bool {
		return m["kind"] == "ack" && m["key"] == "int1" && m["error"] == ""
	})

	// 3. Start turn 2, bump serverRev again, and takeover (CANCEL) must omit expected_revision!
	h.sendPanel(IncomingMsg{Kind: "send", SID: sid1, Key: "s2", Text: "second"})
	h.waitFor("turn2 busy", func(m map[string]any) bool { return m["kind"] == "state" && m["busy"] == true })
	srv.mu.Lock()
	srv.serverRev = 25
	srv.mu.Unlock()
	h.sendPanel(IncomingMsg{Kind: "takeover", SID: sid1, Key: "tk1"})
	h.waitFor("takeover paused", func(m map[string]any) bool {
		return m["kind"] == "state" && m["busy"] == false && m["status"] == "已接管 · 自动操作已停止"
	})

	srv.mu.Lock()
	raws := append([]string(nil), srv.controlRawBodies...)
	ctrls := append([]cli.ControlTurnReq(nil), srv.controls...)
	srv.mu.Unlock()
	if len(ctrls) != 3 {
		t.Fatalf("expected 3 control calls (STEER, CANCEL, CANCEL), got %d: %+v", len(ctrls), ctrls)
	}
	for i, raw := range raws {
		if strings.Contains(raw, "expected_revision") || ctrls[i].ExpectedRevision != 0 {
			t.Fatalf("control[%d] MUST omit expected_revision, got raw=%s req=%+v", i, raw, ctrls[i])
		}
	}
}

func TestBridgeRealBrainEventShapes(t *testing.T) {
	srv := newMockV1Server(t)
	h := startPanelHarness(t, srv)

	initState := h.waitFor("init", func(m map[string]any) bool { return m["kind"] == "state" })
	initSID := initState["sid"].(string)

	h.sendPanel(IncomingMsg{Kind: "send", SID: initSID, Key: "s1", Text: "multi-step"})
	h.waitFor("busy sess_1", func(m map[string]any) bool { return m["kind"] == "state" && m["sid"] == "sess_1" && m["busy"] == true })

	// 1. Step 1 streams text delta, then assistant_message carries tool_calls (real Brain shape).
	srv.pushThreadSSE("th_1", "event: delta\ndata: {\"delta_id\":\"d1\",\"turn_id\":\"turn_1\",\"kind\":\"assistant.text.delta\",\"text\":\"step1 draft\"}\n\n")
	h.waitFor("step1 draft", func(m map[string]any) bool { return m["kind"] == "state" && m["reply"] == "step1 draft" })

	srv.pushThreadSSE("th_1", "id: 1\nevent: durable\ndata: {\"seq\":1,\"thread_id\":\"th_1\",\"turn_id\":\"turn_1\",\"kind\":\"assistant_message\",\"payload\":{\"tool_calls\":[{\"name\":\"cua_run_code\",\"arguments\":{\"code\":\"app.click(5,5)\"}},{\"name\":\"bash\",\"arguments\":{\"cmd\":\"ls\"}}]}}\n\n")
	h.waitFor("assistant_message tool_calls activity", func(m map[string]any) bool {
		act, _ := m["activity"].(map[string]any)
		return m["kind"] == "state" && m["steps"] == float64(2) && act != nil && act["icon"] == "tool" && act["label"] == "运行命令"
	})

	// 2. tool_result with is_error=true sets failure-checking status and resets replyBuf.
	srv.pushThreadSSE("th_1", "id: 2\nevent: durable\ndata: {\"seq\":2,\"thread_id\":\"th_1\",\"turn_id\":\"turn_1\",\"kind\":\"tool_result\",\"payload\":{\"tool\":\"bash\",\"is_error\":true}}\n\n")
	h.waitFor("tool_result is_error", func(m map[string]any) bool {
		return m["kind"] == "state" && m["status"] == "操作未成功 · 正在检查"
	})

	// 3. Step 2 streams a tentative draft, receives draft.reset, then streams final clean reply.
	srv.pushThreadSSE("th_1", "event: delta\ndata: {\"delta_id\":\"d2\",\"turn_id\":\"turn_1\",\"kind\":\"assistant.text.delta\",\"text\":\"wrong draft\"}\n\n")
	h.waitFor("wrong draft", func(m map[string]any) bool { return m["kind"] == "state" && m["reply"] == "wrong draft" })

	srv.pushThreadSSE("th_1", "event: delta\ndata: {\"delta_id\":\"d3\",\"turn_id\":\"turn_1\",\"kind\":\"draft.reset\"}\n\n")
	srv.pushThreadSSE("th_1", "event: delta\ndata: {\"delta_id\":\"d4\",\"turn_id\":\"turn_1\",\"kind\":\"assistant.text.delta\",\"text\":\"final clean answer\"}\n\n")
	srv.pushThreadSSE("th_1", "id: 3\nevent: durable\ndata: {\"seq\":3,\"thread_id\":\"th_1\",\"turn_id\":\"turn_1\",\"kind\":\"turn.succeeded\"}\n\n")
	done := h.waitFor("turn succeeded clean reply", func(m map[string]any) bool {
		return m["kind"] == "state" && m["finished"] == true && m["busy"] == false
	})
	if done["reply"] != "final clean answer" {
		t.Fatalf("expected clean final reply without glued step1/wrong drafts, got %q", done["reply"])
	}
}

func TestBridgeFinishedTurnsGuardAndSubmitRace(t *testing.T) {
	srv := newMockV1Server(t)
	h := startPanelHarness(t, srv)

	initState := h.waitFor("init", func(m map[string]any) bool { return m["kind"] == "state" })
	initSID := initState["sid"].(string)

	// Part A: 409 TURN_ALREADY_TERMINAL steer marks turn_1 finished so late SSE events from turn_1
	// cannot pollute or prematurely complete turn_2!
	h.sendPanel(IncomingMsg{Kind: "send", SID: initSID, Key: "s1", Text: "first"})
	st := h.waitFor("busy sess_1", func(m map[string]any) bool { return m["kind"] == "state" && m["sid"] == "sess_1" && m["busy"] == true })
	sid1 := st["sid"].(string)

	srv.mu.Lock()
	srv.steerTerminal = true
	srv.mu.Unlock()

	h.sendPanel(IncomingMsg{Kind: "steer", SID: sid1, Key: "st_term", Text: "second via fallback"})
	h.waitFor("steer fallback ack", func(m map[string]any) bool { return m["kind"] == "ack" && m["key"] == "st_term" && m["error"] == "" })

	// Inject late delta + turn.succeeded for already-terminal turn_1 -> MUST be ignored!
	srv.pushThreadSSE("th_1", "event: delta\ndata: {\"delta_id\":\"d_late\",\"turn_id\":\"turn_1\",\"kind\":\"assistant.text.delta\",\"text\":\"STALE\"}\n\n")
	srv.pushThreadSSE("th_1", "id: 9\nevent: durable\ndata: {\"seq\":9,\"thread_id\":\"th_1\",\"turn_id\":\"turn_1\",\"kind\":\"turn.succeeded\"}\n\n")

	// Now push real reply & completion for turn_2 -> must succeed with turn_2's reply only.
	srv.pushThreadSSE("th_1", "event: delta\ndata: {\"delta_id\":\"d_t2\",\"turn_id\":\"turn_2\",\"kind\":\"assistant.text.delta\",\"text\":\"turn2 ok\"}\n\n")
	srv.pushThreadSSE("th_1", "id: 10\nevent: durable\ndata: {\"seq\":10,\"thread_id\":\"th_1\",\"turn_id\":\"turn_2\",\"kind\":\"turn.succeeded\"}\n\n")
	done2 := h.waitFor("turn2 succeeded", func(m map[string]any) bool {
		return m["kind"] == "state" && m["finished"] == true && m["busy"] == false && m["reply"] == "turn2 ok"
	})
	if done2["reply"] != "turn2 ok" {
		t.Fatalf("unexpected turn2 reply: %+v", done2)
	}

	// Part B: SSE delivers turn.succeeded for turn_3 BEFORE SubmitTurn HTTP response returns.
	// handleSend must NOT re-adopt turn_3 or overwrite status back to "正在处理…".
	srv.mu.Lock()
	srv.onSubmitTurn = func(tid, turnID string) {
		srv.pushThreadSSE(tid, fmt.Sprintf("event: delta\ndata: {\"delta_id\":\"d_fast\",\"turn_id\":%q,\"kind\":\"assistant.text.delta\",\"text\":\"fast done\"}\n\n", turnID))
		srv.pushThreadSSE(tid, fmt.Sprintf("id: 11\nevent: durable\ndata: {\"seq\":11,\"thread_id\":%q,\"turn_id\":%q,\"kind\":\"turn.succeeded\"}\n\n", tid, turnID))
		time.Sleep(30 * time.Millisecond)
	}
	srv.mu.Unlock()

	h.sendPanel(IncomingMsg{Kind: "send", SID: sid1, Key: "s3", Text: "fast turn"})
	h.waitFor("s3 ack", func(m map[string]any) bool { return m["kind"] == "ack" && m["key"] == "s3" && m["error"] == "" })
	postAckState := h.waitFor("s3 post-ack state stays ready", func(m map[string]any) bool {
		return m["kind"] == "state" && m["reply"] == "fast done" && m["busy"] == false && m["finished"] == true && m["status"] == "就绪"
	})
	if postAckState["status"] != "就绪" {
		t.Fatalf("expected status to remain 就绪 after fast SSE completion, got %+v", postAckState)
	}
}

func TestBridgeQuestionCombinesSelectedAndCustomAndCaseInsensitiveUnknownReconcile(t *testing.T) {
	srv := newMockV1Server(t)
	h := startPanelHarness(t, srv)

	initState := h.waitFor("init", func(m map[string]any) bool { return m["kind"] == "state" })
	initSID := initState["sid"].(string)
	h.sendPanel(IncomingMsg{Kind: "send", SID: initSID, Key: "s1", Text: "run"})
	h.waitFor("busy sess_1", func(m map[string]any) bool { return m["kind"] == "state" && m["sid"] == "sess_1" && m["busy"] == true })

	// 1. Both Selected and Custom provided -> combined with "; ".
	srv.pushInboxSSE(cli.InboxItem{
		ItemID:      "inb_both",
		ThreadID:    "th_1",
		Kind:        "QUESTION",
		Title:       "选择并补充",
		Status:      "OPEN",
		PayloadJSON: json.RawMessage(`{"options":["A","B"],"multi_select":true}`),
	})
	q := h.waitFor("question both", func(m map[string]any) bool { return m["kind"] == "question" })
	h.sendPanel(IncomingMsg{Kind: "answer", Token: q["token"].(string), Allow: true, Selected: []string{"A", "B"}, Custom: "extra note"})
	h.waitFor("both dismiss", func(m map[string]any) bool { return m["kind"] == "dismiss" })
	srv.mu.Lock()
	gotAns := srv.resolved["inb_both"].Answer
	srv.mu.Unlock()
	if gotAns != "A, B; extra note" {
		t.Fatalf("expected combined Selected+Custom 'A, B; extra note', got %q", gotAns)
	}

	// 2. Lowercase/whitespace " unknown_reconcile " still refused without ResolveInbox.
	before := srv.resolveCount.Load()
	srv.pushInboxSSE(cli.InboxItem{
		ItemID:   "inb_unk_lc",
		ThreadID: "th_1",
		Kind:     " unknown_reconcile ",
		Title:    "D5 unknown",
		Status:   "OPEN",
	})
	qUnk := h.waitFor("unknown lc card", func(m map[string]any) bool { return m["kind"] == "question" })
	h.sendPanel(IncomingMsg{Kind: "answer", Token: qUnk["token"].(string), Allow: true})
	h.waitFor("unknown lc dismiss", func(m map[string]any) bool { return m["kind"] == "dismiss" })
	h.waitFor("unknown lc admin status", func(m map[string]any) bool {
		s, _ := m["status"].(string)
		return m["kind"] == "state" && strings.Contains(s, "/admin reconcile")
	})
	if srv.resolveCount.Load() != before {
		t.Fatalf("SECURITY VIOLATION: lowercase unknown_reconcile called ResolveInbox")
	}
}
