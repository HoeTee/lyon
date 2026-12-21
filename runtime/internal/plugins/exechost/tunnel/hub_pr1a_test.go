package tunnel

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestTunnelRelayRequiresInternalToken(t *testing.T) {
	sharedCache := rediscache.NewMemoryCache()

	relayLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hubB := NewHub(Config{
		SelfRelayAddr: relayLis.Addr().String(),
		InternalToken: "relay-secret-xyz",
		Cache:         sharedCache,
	})
	defer hubB.Close()

	// Register a mock local daemon on hubB so a valid Forward succeeds.
	d := newConnectedDaemon(ConnectedWorkspace{WorkspaceID: "ws-relay-auth"}, false)
	hubB.registerDaemon(d)
	go func() {
		f, err := d.nextFrame(context.Background())
		if err != nil {
			return
		}
		d.deliverResponse(&handsv1.DaemonFrame{
			ReqID:  f.ReqID,
			Result: &handsv1.ResultFrame{Status: "COMPLETED", PayloadJSON: []byte(`{"authed":true}`)},
		})
	}()
	_ = sharedCache.SetRoute(context.Background(), RouteKey("ws-relay-auth"), relayLis.Addr().String(), time.Minute)

	opts := append([]grpc.ServerOption{handsv1.ServerOptionForceCodec()}, hubB.RelayServerOptions()...)
	gs := grpc.NewServer(opts...)
	handsv1.RegisterTunnelRelayServer(gs, hubB)
	go func() { _ = gs.Serve(relayLis) }()
	defer gs.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// 1. Peer Hub with NO token must be rejected with Unauthenticated.
	hubNoTok := NewHub(Config{SelfRelayAddr: "cp-notok:9091", Cache: sharedCache})
	defer hubNoTok.Close()
	if _, err := hubNoTok.Call(ctx, "ws-relay-auth", &handsv1.HostFrame{StepID: "s1"}); err == nil {
		t.Fatal("expected unauthenticated relay call without token to fail")
	} else if st, ok := status.FromError(errors.Unwrap(err)); ok && st.Code() != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated, got %v", err)
	}

	// 2. Peer Hub with WRONG token must be rejected.
	hubBadTok := NewHub(Config{SelfRelayAddr: "cp-badtok:9091", InternalToken: "wrong-token", Cache: sharedCache})
	defer hubBadTok.Close()
	if _, err := hubBadTok.Call(ctx, "ws-relay-auth", &handsv1.HostFrame{StepID: "s2"}); err == nil {
		t.Fatal("expected relay call with wrong token to fail")
	}

	// 3. Peer Hub with MATCHING token succeeds end-to-end!
	hubGood := NewHub(Config{SelfRelayAddr: "cp-good:9091", InternalToken: "relay-secret-xyz", Cache: sharedCache})
	defer hubGood.Close()
	res, err := hubGood.Call(ctx, "ws-relay-auth", &handsv1.HostFrame{StepID: "s3"})
	if err != nil {
		t.Fatalf("expected authenticated relay call to succeed, got %v", err)
	}
	if res.Status != "COMPLETED" || string(res.PayloadJSON) != `{"authed":true}` {
		t.Fatalf("unexpected relay result: %+v", res)
	}
}

func TestTunnelReconnectPersistsAfterPairTokenTTLAndControlPlaneRestart(t *testing.T) {
	sharedCache := rediscache.NewMemoryCache()

	// Control Plane Replica #1 before rolling upgrade.
	hub1 := NewHub(Config{SelfRelayAddr: "cp-old:9091", Cache: sharedCache})
	defer hub1.Close()

	// Issue a very short-lived PairToken (50ms) to simulate 120s expiry cleanly.
	usedTok := hub1.IssuePairToken("ws-roll-1", "u_alice", "sess_1", 50*time.Millisecond)
	unusedTok := hub1.IssuePairToken("ws-unused", "u_alice", "sess_1", 50*time.Millisecond)

	// Daemon performs initial handshake BEFORE PairToken expires.
	ws1, err := hub1.authenticateHello(&handsv1.Hello{
		WorkspaceID: "ws-roll-1",
		PairToken:   usedTok,
		Mode:        "LOCAL",
	})
	if err != nil {
		t.Fatalf("initial handshake failed: %v", err)
	}
	if ws1.WorkspaceID != "ws-roll-1" || ws1.UserID != "u_alice" || ws1.SessionID != "sess_1" {
		t.Fatalf("unexpected ws1: %+v", ws1)
	}

	// Wait until the initial PairToken TTL has completely expired!
	time.Sleep(80 * time.Millisecond)

	// Simulate `kubectl rollout restart deploy/lyon-control-plane`: brand-new Hub with empty in-memory maps,
	// sharing only Redis cache.
	hub2 := NewHub(Config{SelfRelayAddr: "cp-new:9091", Cache: sharedCache})
	defer hub2.Close()

	// 1. Active daemon reconnects after rolling restart & expired PairToken TTL -> MUST succeed!
	ws2, err := hub2.authenticateHello(&handsv1.Hello{
		WorkspaceID: "ws-roll-1",
		PairToken:   usedTok,
		Mode:        "LOCAL",
	})
	if err != nil {
		t.Fatalf("expected post-pair reconnect after TTL + rolling restart to succeed, got %v", err)
	}
	if ws2.WorkspaceID != "ws-roll-1" || ws2.UserID != "u_alice" || ws2.SessionID != "sess_1" {
		t.Fatalf("unexpected ws2 after reconnect: %+v", ws2)
	}

	// 2. Wrong token for the same workspace MUST still be rejected!
	if _, err := hub2.authenticateHello(&handsv1.Hello{
		WorkspaceID: "ws-roll-1",
		PairToken:   "pair_wrong_token_value",
		Mode:        "LOCAL",
	}); !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("expected wrong token to be rejected with ErrForbidden, got %v", err)
	}

	// 3. A PairToken that was NEVER used before TTL expiry MUST still be rejected!
	if _, err := hub2.authenticateHello(&handsv1.Hello{
		WorkspaceID: "ws-unused",
		PairToken:   unusedTok,
		Mode:        "LOCAL",
	}); !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("expected never-used expired PairToken to fail with ErrForbidden, got %v", err)
	}

	// 4. Verify live gRPC Connect works on hub2 with the expired-TTL token after restart.
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer(handsv1.ServerOptionForceCodec())
	handsv1.RegisterWorkspaceTunnelServer(gs, hub2)
	go func() { _ = gs.Serve(lis) }()
	defer gs.Stop()

	cc, err := grpc.NewClient(lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(handsv1.CallOptionForceCodec()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()

	streamCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stream, err := handsv1.NewWorkspaceTunnelClient(cc).Connect(streamCtx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&handsv1.DaemonFrame{
		Hello: &handsv1.Hello{WorkspaceID: "ws-roll-1", PairToken: usedTok, Mode: "LOCAL"},
	}); err != nil {
		t.Fatalf("send reconnect hello: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, ok := hub2.GetConnectedWorkspace("ws-roll-1"); ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected reconnected daemon to register on hub2 after PairToken TTL expiry")
}

func TestTunnelMultiReplicaRevokeWorkspaceAuth(t *testing.T) {
	sharedCache := rediscache.NewMemoryCache()

	hub1 := NewHub(Config{SelfRelayAddr: "cp-1:9091", Cache: sharedCache})
	defer hub1.Close()
	hub2 := NewHub(Config{SelfRelayAddr: "cp-2:9091", Cache: sharedCache})
	defer hub2.Close()

	// 1. Pair on Hub #1 with a long pair token TTL (5m) so we also verify
	// that the one-time initial pair token is consumed upon first handshake.
	tok := hub1.IssuePairToken("ws-rev-1", "u_alice", "sess_rev", 5*time.Minute)
	if _, err := hub1.authenticateHello(&handsv1.Hello{
		WorkspaceID: "ws-rev-1",
		PairToken:   tok,
		Mode:        "LOCAL",
	}); err != nil {
		t.Fatalf("initial handshake on hub1 failed: %v", err)
	}

	// Verify reconnect works BEFORE revocation.
	if _, err := hub1.authenticateHello(&handsv1.Hello{
		WorkspaceID: "ws-rev-1",
		PairToken:   tok,
		Mode:        "LOCAL",
	}); err != nil {
		t.Fatalf("pre-revoke reconnect on hub1 failed: %v", err)
	}

	// 2. Peer replica Hub #2 revokes ws-rev-1 (Hub #1 still has stale local wsAuth entry!).
	hub2.RevokeWorkspaceAuth("ws-rev-1")

	// 3. Reconnect to Hub #1 with explicit WorkspaceID MUST fail with ErrForbidden.
	if _, err := hub1.authenticateHello(&handsv1.Hello{
		WorkspaceID: "ws-rev-1",
		PairToken:   tok,
		Mode:        "LOCAL",
	}); !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("expected ErrForbidden on hub1 after hub2 revoke (with wsID), got %v", err)
	}

	// 4. Reconnect to Hub #1 with empty WorkspaceID MUST ALSO fail with ErrForbidden.
	if _, err := hub1.authenticateHello(&handsv1.Hello{
		WorkspaceID: "",
		PairToken:   tok,
		Mode:        "LOCAL",
	}); !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("expected ErrForbidden on hub1 after hub2 revoke (empty wsID), got %v", err)
	}
}
