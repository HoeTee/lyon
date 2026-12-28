package gateway_test

import (
	"context"
	"encoding/json"
	"github.com/gorilla/websocket"
	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/plugins/exechost/tunnel"
	"github.com/king-ly01/lyon-core/internal/seams"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestDesktopColdThumbnailAndAccess(t *testing.T) {
	cloud := &cloudRecorder{calls: make(chan seams.WorkspaceSpec, 1)}
	env := newTestEnvWithCloud(t, cloud)
	base := env.pubURL + "/v1/workspaces/"
	for _, ws := range []seams.Workspace{{WorkspaceID: "cold", UserID: "u_alice", ExecutionKind: "CLOUD", Status: "SLEEPING"}, {WorkspaceID: "other", UserID: "else", ExecutionKind: "CLOUD"}, {WorkspaceID: "local", UserID: "u_alice", ExecutionKind: "LOCAL"}} {
		if err := env.repo.CreateWorkspace(t.Context(), ws); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		id, token string
		status    int
	}{{"cold", env.humanToken, 204}, {"other", env.humanToken, 404}, {"local", env.humanToken, 403}, {"cold", env.botToken, 403}, {"cold", "", 401}} {
		resp, _ := doJSON(t, "GET", base+tc.id+"/desktop/thumbnail", tc.token, nil)
		if resp.StatusCode != tc.status {
			t.Fatalf("%s got %d want %d", tc.id, resp.StatusCode, tc.status)
		}
	}
	d := websocket.Dialer{Subprotocols: []string{"bearer", env.humanToken}}
	for _, origin := range []string{"", "https://denied.invalid"} {
		hdr := http.Header{}
		if origin != "" {
			hdr.Set("Origin", origin)
		}
		_, resp, err := d.Dial("ws"+strings.TrimPrefix(base, "http")+"cold/desktop/ws", hdr)
		if err == nil || resp == nil || resp.StatusCode != 403 {
			t.Fatal(err, resp)
		}
		resp.Body.Close()
	}
	if len(cloud.calls) != 0 {
		t.Fatal("cold read or forbidden origin woke pod")
	}
}
func TestDesktopBridgeControl(t *testing.T) {
	for _, remote := range []bool{false, true} {
		name := "local"
		if remote {
			name = "cross-replica"
		}
		t.Run(name, func(t *testing.T) { testDesktopBridge(t, remote) })
	}
}

func testDesktopBridge(t *testing.T, remote bool) {
	e := newTestEnv(t)
	edge := e
	if remote {
		edge = newTestEnvWithCloud(t, &cloudRecorder{calls: make(chan seams.WorkspaceSpec, 1)})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	wid := "live"
	if err := edge.repo.CreateWorkspace(ctx, seams.Workspace{WorkspaceID: wid, UserID: "u_alice", ExecutionKind: "CLOUD", Status: "RUNNING"}); err != nil {
		t.Fatal(err)
	}
	cc, err := grpc.NewClient(e.cp.TunnelGRPCAddr(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	client := handsv1.NewWorkspaceTunnelClient(cc)
	main, err := client.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = main.Send(&handsv1.DaemonFrame{Hello: &handsv1.Hello{Mode: "CLOUD", WorkspaceID: wid, Caps: []string{"desktop"}, PairToken: e.cp.Hub.IssuePairToken(wid, "u_alice", "session", time.Minute)}}); err != nil {
		t.Fatal(err)
	}
	for {
		if _, ok := e.cp.Hub.GetConnectedWorkspace(wid); ok {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	if remote {
		if err := edge.cache.SetRoute(ctx, tunnel.RouteKey(wid), e.cp.RelayGRPCAddr(), time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	got := make(chan []byte, 10)
	png := []byte("\x89PNG\r\n\x1a\n")
	go func() {
		f, err := main.Recv()
		if err != nil || f.Desktop == nil || f.Desktop.Op != "thumbnail" || !f.ReadOnly {
			return
		}
		payload, _ := json.Marshal(png)
		if main.Send(&handsv1.DaemonFrame{ReqID: f.ReqID, Result: &handsv1.ResultFrame{Status: "COMPLETED", PayloadJSON: payload}}) != nil {
			return
		}
		f, err = main.Recv()
		if err != nil || f.Desktop == nil {
			return
		}
		stream, err := client.DesktopStream(ctx)
		if err != nil {
			return
		}
		m := &handsv1.DesktopFrame{Kind: "OPEN", BotID: f.Desktop.BotID, WorkspaceID: wid, StreamID: f.Desktop.StreamID}
		if stream.Send(m) != nil {
			return
		}
		data := *m
		data.Kind = "DATA"
		data.Data = []byte("RFB 003.008\n")
		if stream.Send(&data) != nil {
			return
		}
		for {
			r, err := stream.Recv()
			if err != nil {
				return
			}
			got <- r.Data
		}
	}()
	base := edge.pubURL + "/v1/workspaces/live/desktop/"
	thumb, raw := doJSON(t, "GET", base+"thumbnail?bot_id=b", edge.humanToken, nil)
	if thumb.StatusCode != 200 || string(raw) != string(png) {
		t.Fatal(thumb.StatusCode, raw)
	}
	d := websocket.Dialer{Subprotocols: []string{"bearer", edge.humanToken}}
	c, resp, err := d.DialContext(ctx, "ws"+strings.TrimPrefix(base, "http")+"ws?bot_id=b&session_id=s", http.Header{"Origin": {edge.pubURL}})
	if err != nil {
		t.Fatal(err, resp)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, msg, err := c.ReadMessage()
	if err != nil || string(msg) != "RFB 003.008\n" {
		t.Fatal(err, string(msg))
	}
	send := func(data string) {
		if err := c.WriteMessage(websocket.BinaryMessage, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(b byte) {
		select {
		case m := <-got:
			if m[0] != b {
				t.Fatal(m)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	key := "\x04\x01\x00\x00\x00\x00\x00A"
	send(string(msg) + "\x01\x01" + key + "\x02\x00\x00\x00")
	for _, b := range []byte{'R', 1, 1, 2} {
		expect(b)
	}
	for _, action := range []string{"take", "heartbeat"} {
		res, body := doJSON(t, "POST", base+"control", edge.humanToken, map[string]string{"action": action, "bot_id": "b", "session_id": "s"})
		if res.StatusCode != 200 || !strings.Contains(string(body), `"active":true`) {
			t.Fatal(res.StatusCode, string(body))
		}
		if !e.cp.Hub.ControlsDesktop(wid, "b", "s") {
			t.Fatal("lease not held on owner")
		}
	}
	send(key)
	expect(4)
	c.Close()
	for e.cp.Hub.ControlsDesktop(wid, "b", "s") {
		select {
		case <-ctx.Done():
			t.Fatal("control leaked")
		case <-time.After(time.Millisecond):
		}
	}
}
func TestDesktopDisabledCapability(t *testing.T) {
	t.Setenv("WORKSPACE_DESKTOP_ENABLED", "false")
	e := newTestEnv(t)
	_, body := doJSON(t, "GET", e.pubURL+"/v1/capabilities", e.humanToken, nil)
	if !strings.Contains(string(body), `"cloud_desktop":false`) {
		t.Fatal(string(body))
	}
	resp, _ := doJSON(t, "GET", e.pubURL+"/v1/workspaces/w/desktop/thumbnail", e.humanToken, nil)
	if resp.StatusCode != 403 {
		t.Fatal(resp.StatusCode)
	}
}
func TestMessageSubmissionIDHistorySnapshotSSE(t *testing.T) {
	e := newTestEnv(t)
	_, raw := doJSON(t, "POST", e.pubURL+"/v1/sessions", e.humanToken, map[string]any{})
	var session struct {
		ThreadID string    `json:"thread_id"`
		Bot      seams.Bot `json:"bot"`
	}
	if json.Unmarshal(raw, &session) != nil || session.ThreadID == "" {
		t.Fatal(string(raw))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	base := e.pubURL + "/v1/threads/" + session.ThreadID
	if err := e.repo.CreateTurn(ctx, nil, seams.Turn{TurnID: "t", ThreadID: session.ThreadID, UserID: "u_alice", RequestID: "original-id", Status: "SUCCEEDED"}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"user_message", "assistant_message"} {
		if _, err := e.repo.AppendThreadEvent(ctx, nil, seams.ThreadEvent{ThreadID: session.ThreadID, UserID: "u_alice", TurnID: "t", Kind: kind, Status: "COMMITTED", Payload: json.RawMessage(`{"content":"text"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"steer-1", "steer-2"} {
		if _, err := e.repo.AppendThreadEvent(ctx, nil, seams.ThreadEvent{ThreadID: session.ThreadID, UserID: "u_alice", TurnID: "t", Kind: "user_message", Status: "COMMITTED", Payload: json.RawMessage(`{"content":"text","request_id":"` + id + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, url := range []string{base + "/snapshot", e.pubURL + "/v1/bots/" + session.Bot.BotID + "/history"} {
		_, body := doJSON(t, "GET", url, e.humanToken, nil)
		if strings.Count(string(body), `"request_id":"original-id"`) < 2 || !strings.Contains(string(body), `"request_id":"steer-1"`) || !strings.Contains(string(body), `"request_id":"steer-2"`) {
			t.Fatal(string(body))
		}
	}
	frames, err := readSSEFrames(ctx, base+"/events", e.humanToken, "0", 4)
	if err != nil || len(frames) != 4 {
		t.Fatal(err, frames)
	}
	for i, f := range frames {
		id := []string{"original-id", "original-id", "steer-1", "steer-2"}[i]
		if !strings.Contains(f.Data, `"request_id":"`+id+`"`) {
			t.Fatal(f)
		}
	}
}
