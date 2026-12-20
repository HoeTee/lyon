package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func startGRPCReplica(t *testing.T, cache seams.CacheAndSignal) (*Hub, string, string, func()) {
	t.Helper()
	tunnelLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tunnel: %v", err)
	}
	relayLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen relay: %v", err)
	}

	hub := NewHub(Config{
		SelfRelayAddr: relayLis.Addr().String(),
		Cache:         cache,
		RouteTTL:      30 * time.Second,
		PingInterval:  5 * time.Second,
	})

	tunnelOpts := append([]grpc.ServerOption{handsv1.ServerOptionForceCodec()}, KeepaliveServerOptions()...)
	tunnelSrv := grpc.NewServer(tunnelOpts...)
	handsv1.RegisterWorkspaceTunnelServer(tunnelSrv, hub)
	go func() { _ = tunnelSrv.Serve(tunnelLis) }()

	relayOpts := append([]grpc.ServerOption{handsv1.ServerOptionForceCodec()}, KeepaliveServerOptions()...)
	relaySrv := grpc.NewServer(relayOpts...)
	handsv1.RegisterTunnelRelayServer(relaySrv, hub)
	go func() { _ = relaySrv.Serve(relayLis) }()

	cleanup := func() {
		_ = hub.Close()
		tunnelSrv.Stop()
		relaySrv.Stop()
		_ = tunnelLis.Close()
		_ = relayLis.Close()
	}
	return hub, tunnelLis.Addr().String(), relayLis.Addr().String(), cleanup
}

func TestTwoReplicaCrossPodTunnelRelayAndPriorityCancel(t *testing.T) {
	sharedCache := rediscache.NewMemoryCache()

	cp1, cp1TunnelAddr, _, stop1 := startGRPCReplica(t, sharedCache)
	defer stop1()
	cp2, _, _, stop2 := startGRPCReplica(t, sharedCache)
	defer stop2()

	// Issue server-side pair token on CP #1 binding ws-1 -> alice / sess-1
	pairToken := cp1.IssuePairToken("ws-1", "alice", "sess-1", 2*time.Minute)

	// Connect mock ws-daemon to CP #1 (:9090)
	cc, err := grpc.NewClient(cp1TunnelAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(handsv1.CallOptionForceCodec()),
	)
	if err != nil {
		t.Fatalf("dial cp1 tunnel: %v", err)
	}
	defer cc.Close()

	daemonCtx, daemonCancel := context.WithCancel(context.Background())
	defer daemonCancel()

	stream, err := handsv1.NewWorkspaceTunnelClient(cc).Connect(daemonCtx)
	if err != nil {
		t.Fatalf("connect stream: %v", err)
	}
	if err := stream.Send(&handsv1.DaemonFrame{
		Hello: &handsv1.Hello{
			WorkspaceID: "ws-1",
			Mode:        "CLOUD",
			PairToken:   pairToken,
			OSArch:      "linux/amd64",
		},
	}); err != nil {
		t.Fatalf("send hello: %v", err)
	}

	var mu sync.Mutex
	var gotCancel *handsv1.HostFrame

	// Mock daemon receive loop
	go func() {
		for {
			hf, err := stream.Recv()
			if err != nil {
				return
			}
			switch {
			case hf.Ping != nil:
				_ = stream.Send(&handsv1.DaemonFrame{Pong: &handsv1.Pong{UnixMs: hf.Ping.UnixMs}})
			case hf.Fs != nil:
				_ = stream.Send(&handsv1.DaemonFrame{
					ReqID: hf.ReqID,
					Result: &handsv1.ResultFrame{
						Status:      "COMPLETED",
						ETag:        "etag-123",
						PayloadJSON: []byte(`{"content":"relayed-ok"}`),
					},
				})
			case hf.QueryStep != nil:
				_ = stream.Send(&handsv1.DaemonFrame{
					ReqID: hf.ReqID,
					Result: &handsv1.ResultFrame{
						Status:       "COMPLETED",
						ExitCode:     0,
						RemoteHandle: "pty-9",
						OutputOffset: 4096,
					},
				})
			case hf.Cancel != nil:
				mu.Lock()
				cp := *hf
				gotCancel = &cp
				mu.Unlock()
				_ = stream.Send(&handsv1.DaemonFrame{
					ReqID:  hf.ReqID,
					Result: &handsv1.ResultFrame{Status: "CANCELLED"},
				})
			}
		}
	}()

	// Wait until CP #1 registers ws-1 in shared cache
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ws, ok := cp1.GetConnectedWorkspace("ws-1"); ok {
			if ws.UserID != "alice" || ws.SessionID != "sess-1" {
				t.Fatalf("expected authoritative user/session from pair token, got %+v", ws)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Brain calls ExecHost.Call on CP #2 -> relayed via :9091 to CP #1 -> Daemon -> back to CP #2!
	res, err := cp2.Call(ctx, "ws-1", &handsv1.HostFrame{
		StepID:   "st-1",
		Priority: handsv1.PriorityNormal,
		ThreadID: "th-1",
		Fs:       &handsv1.FsRequest{Op: handsv1.FsOpRead, RelPath: "README.md"},
	})
	if err != nil {
		t.Fatalf("cross-pod Call via CP #2 failed: %v", err)
	}
	if res.Status != "COMPLETED" || res.ETag != "etag-123" || string(res.PayloadJSON) != `{"content":"relayed-ok"}` {
		t.Fatalf("unexpected relayed result: %+v", res)
	}

	// 2. Brain calls ExecHost.QueryStep on CP #2 -> relayed via :9091
	probe, err := cp2.QueryStep(ctx, "ws-1", "th-1", 3, "st-1")
	if err != nil {
		t.Fatalf("cross-pod QueryStep failed: %v", err)
	}
	if probe.Status != "COMPLETED" || probe.RemoteHandle != "pty-9" || probe.OutputOffset != 4096 {
		t.Fatalf("unexpected relayed QueryStep probe: %+v", probe)
	}

	// 3. Brain calls Priority-0 ExecHost.Cancel on CP #2 -> relayed via :9091 -> CP #1 -> Daemon!
	if err := cp2.Cancel(ctx, "ws-1", "th-1", "st-long"); err != nil {
		t.Fatalf("cross-pod Cancel failed: %v", err)
	}
	mu.Lock()
	cFrame := gotCancel
	mu.Unlock()
	if cFrame == nil || cFrame.Priority != handsv1.PriorityControl || cFrame.Cancel == nil ||
		cFrame.Cancel.TargetThreadID != "th-1" || cFrame.Cancel.TargetStepID != "st-long" {
		t.Fatalf("expected Priority-0 Cancel frame on daemon, got %+v", cFrame)
	}

	// 4. Offline workspace returns ErrWorkspaceOffline
	if _, err := cp2.Call(ctx, "ws-missing", &handsv1.HostFrame{}); !errors.Is(err, seams.ErrWorkspaceOffline) {
		t.Fatalf("expected ErrWorkspaceOffline for unknown ws, got %v", err)
	}
}

func TestPairTokenValidationAndHTTPFallback(t *testing.T) {
	cache := rediscache.NewMemoryCache()
	hub := NewHub(Config{SelfRelayAddr: "cp-1:9091", Cache: cache})
	defer hub.Close()

	tok := hub.IssuePairToken("ws-http", "u1", "s1", time.Minute)
	if _, err := hub.VerifyPairToken("bad-token", "ws-http"); !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for bad token, got %v", err)
	}
	if _, err := hub.VerifyPairToken(tok, "ws-other"); !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for wrong workspace, got %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/tunnel/poll", hub.ServeHTTPPoll)
	mux.HandleFunc("/v1/tunnel/reply", hub.ServeHTTPReply)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Start mock HTTP polling daemon
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/tunnel/poll?wait_ms=2000", nil)
		req.Header.Set("X-Workspace-ID", "ws-http")
		req.Header.Set("X-Pair-Token", tok)
		resp, err := srv.Client().Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		var hf handsv1.HostFrame
		if err := json.NewDecoder(resp.Body).Decode(&hf); err != nil {
			return
		}
		replyBody, _ := json.Marshal(handsv1.DaemonFrame{
			ReqID:  hf.ReqID,
			Result: &handsv1.ResultFrame{Status: "COMPLETED", PayloadJSON: []byte(`{"http":true}`)},
		})
		postReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/tunnel/reply", bytes.NewReader(replyBody))
		postReq.Header.Set("X-Workspace-ID", "ws-http")
		postReq.Header.Set("X-Pair-Token", tok)
		pResp, err := srv.Client().Do(postReq)
		if err == nil {
			_ = pResp.Body.Close()
		}
	}()

	// Wait until HTTP daemon registers
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := hub.GetConnectedWorkspace("ws-http"); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, err := hub.Call(ctx, "ws-http", &handsv1.HostFrame{
		StepID: "st-http",
		Exec:   &handsv1.ExecRequest{Op: handsv1.ExecOpRun, Argv: []string{"echo", "ok"}},
	})
	if err != nil {
		t.Fatalf("HTTP tunnel Call failed: %v", err)
	}
	if res.Status != "COMPLETED" || string(res.PayloadJSON) != `{"http":true}` {
		t.Fatalf("unexpected HTTP tunnel result: %+v", res)
	}
	<-pollDone
}

func TestWithdrawPresenceAndRetireApproval(t *testing.T) {
	sharedCache := rediscache.NewMemoryCache()
	withdrawnCh := make(chan *handsv1.WithdrawPresenceEvt, 1)
	disconnectedCh := make(chan string, 1)

	tunnelLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub(Config{
		SelfRelayAddr: "cp-withdraw:9091",
		Cache:         sharedCache,
		RouteTTL:      30 * time.Second,
		PingInterval:  5 * time.Second,
		Callbacks: Callbacks{
			OnWithdrawPresence: func(wsID string, evt *handsv1.WithdrawPresenceEvt) {
				withdrawnCh <- evt
			},
			OnDisconnect: func(wsID string) {
				disconnectedCh <- wsID
			},
		},
	})
	defer hub.Close()

	srvOpts := append([]grpc.ServerOption{handsv1.ServerOptionForceCodec()}, KeepaliveServerOptions()...)
	gs := grpc.NewServer(srvOpts...)
	handsv1.RegisterWorkspaceTunnelServer(gs, hub)
	go func() { _ = gs.Serve(tunnelLis) }()
	defer gs.Stop()

	tok := hub.IssuePairToken("ws-graceful", "u1", "s1", time.Minute)
	cc, err := grpc.NewClient(tunnelLis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(handsv1.CallOptionForceCodec()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()

	streamCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := handsv1.NewWorkspaceTunnelClient(cc).Connect(streamCtx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&handsv1.DaemonFrame{
		Hello: &handsv1.Hello{
			WorkspaceID:      "ws-graceful",
			Mode:             "LOCAL",
			PairToken:        tok,
			OSArch:           "linux/amd64",
			PresenceToken:    "pres-abc",
			LastAckedStepIDs: []string{"step-1", "step-2"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Wait for registration and verify Hello metadata.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ws, ok := hub.GetConnectedWorkspace("ws-graceful"); ok {
			if ws.PresenceToken != "pres-abc" || len(ws.LastAckedStepIDs) != 2 {
				t.Fatalf("unexpected Hello metadata: %+v", ws)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Respond to RetireApprovalReq.
	retireGot := make(chan *handsv1.RetireApprovalReq, 1)
	go func() {
		for {
			hf, rerr := stream.Recv()
			if rerr != nil {
				return
			}
			if hf.RetireApproval != nil {
				retireGot <- hf.RetireApproval
				_ = stream.Send(&handsv1.DaemonFrame{
					ReqID:  hf.ReqID,
					Result: &handsv1.ResultFrame{Status: "COMPLETED"},
				})
			}
		}
	}()

	callCtx, callCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer callCancel()
	if err := hub.RetireApproval(callCtx, "ws-graceful", "appr-99", "revoked by user"); err != nil {
		t.Fatalf("RetireApproval failed: %v", err)
	}
	select {
	case req := <-retireGot:
		if req.ApprovalID != "appr-99" || req.Reason != "revoked by user" {
			t.Fatalf("unexpected retire request: %+v", req)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RetireApprovalReq")
	}

	// Send WithdrawPresence -> must immediately mark workspace OFFLINE!
	if err := stream.Send(&handsv1.DaemonFrame{
		WithdrawPresence: &handsv1.WithdrawPresenceEvt{
			WorkspaceID:   "ws-graceful",
			PresenceToken: "pres-abc",
			Reason:        "shutdown",
		},
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case evt := <-withdrawnCh:
		if evt.PresenceToken != "pres-abc" || evt.Reason != "shutdown" {
			t.Fatalf("unexpected withdraw evt: %+v", evt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnWithdrawPresence")
	}
	select {
	case wsID := <-disconnectedCh:
		if wsID != "ws-graceful" {
			t.Fatalf("unexpected disconnected ws: %q", wsID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnDisconnect")
	}

	if _, ok := hub.GetConnectedWorkspace("ws-graceful"); ok {
		t.Fatal("expected workspace to be immediately OFFLINE after WithdrawPresence")
	}
	if _, err := hub.Call(callCtx, "ws-graceful", &handsv1.HostFrame{}); !errors.Is(err, seams.ErrWorkspaceOffline) {
		t.Fatalf("expected ErrWorkspaceOffline after WithdrawPresence, got %v", err)
	}
}
