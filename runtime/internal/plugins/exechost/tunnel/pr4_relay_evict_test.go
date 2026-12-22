package tunnel

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
)

func TestPR4_IsDeadPeerErrClassification(t *testing.T) {
	if !isDeadPeerErr(io.EOF) {
		t.Fatal("expected io.EOF to be classified as dead peer error")
	}
	if !isDeadPeerErr(status.Error(codes.Unavailable, "pod gone")) {
		t.Fatal("expected codes.Unavailable to be classified as dead peer error")
	}
	if !isDeadPeerErr(status.Error(codes.DeadlineExceeded, "timeout")) {
		t.Fatal("expected codes.DeadlineExceeded to be classified as dead peer error")
	}
	if isDeadPeerErr(status.Error(codes.InvalidArgument, "bad req")) {
		t.Fatal("did not expect codes.InvalidArgument to be classified as dead peer error")
	}
	if isDeadPeerErr(nil) {
		t.Fatal("did not expect nil error to be classified as dead peer error")
	}
}

func TestPR4_DeadRelayPeerConnectionEvictedOnFailureAndIdle(t *testing.T) {
	ctx := context.Background()
	cache := rediscache.NewMemoryCache()

	// Spin up a real peer TunnelRelay gRPC server.
	peerHub := NewHub(Config{
		SelfRelayAddr: "127.0.0.1:0",
		InternalToken: "relay-tok-pr4",
		Cache:         cache,
	})
	defer func() { _ = peerHub.Close() }()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	peerAddr := ln.Addr().String()
	opts := append([]grpc.ServerOption{handsv1.ServerOptionForceCodec()}, peerHub.RelayServerOptions()...)
	peerSrv := grpc.NewServer(opts...)
	handsv1.RegisterTunnelRelayServer(peerSrv, peerHub)
	go func() { _ = peerSrv.Serve(ln) }()

	// Point ws-dead to peerAddr in cache.
	if err := cache.SetRoute(ctx, RouteKey("ws-dead"), peerAddr, time.Minute); err != nil {
		t.Fatalf("SetRoute: %v", err)
	}

	var nowMu sync.Mutex
	curNow := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	callerHub := NewHub(Config{
		SelfRelayAddr:       "127.0.0.1:19999",
		InternalToken:       "relay-tok-pr4",
		Cache:               cache,
		PeerIdleTTL:         5 * time.Minute,
		PeerCleanupInterval: 50 * time.Millisecond,
	})
	callerHub.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}
	defer func() { _ = callerHub.Close() }()

	// Prime the peer connection by performing a relay call (peer has no daemon so returns WORKSPACE_OFFLINE,
	// establishing the peer gRPC connection cleanly).
	_, _ = callerHub.relayToPeer(ctx, "ws-dead", &handsv1.HostFrame{WorkspaceID: "ws-dead"})
	callerHub.peerMu.Lock()
	_, cached := callerHub.peers[peerAddr]
	callerHub.peerMu.Unlock()
	if !cached {
		t.Fatalf("expected peerAddr %s to be cached in callerHub.peers", peerAddr)
	}

	// Kill the remote peer server to simulate a terminated K8s pod!
	peerSrv.Stop()
	_ = ln.Close()

	// Next relay attempt hits Unavailable / EOF and MUST immediately evict peerAddr from callerHub.peers.
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err = callerHub.relayToPeer(callCtx, "ws-dead", &handsv1.HostFrame{WorkspaceID: "ws-dead"})
	if err == nil {
		t.Fatal("expected relayToPeer to fail after peer server stopped")
	}

	callerHub.peerMu.Lock()
	_, stillCached := callerHub.peers[peerAddr]
	callerHub.peerMu.Unlock()
	if stillCached {
		t.Fatalf("expected dead peer %s to be evicted from callerHub.peers immediately on failure", peerAddr)
	}

	// Also verify evictDeadPeers evicts idle stale connections.
	idleAddr := "127.0.0.1:1"
	if _, err := callerHub.getPeerConn(idleAddr); err != nil {
		t.Fatalf("getPeerConn(idle): %v", err)
	}
	nowMu.Lock()
	curNow = curNow.Add(10 * time.Minute)
	nowMu.Unlock()

	evicted := callerHub.evictDeadPeers()
	if evicted < 1 {
		t.Fatalf("expected evictDeadPeers to evict stale idle peer, got %d", evicted)
	}
	callerHub.peerMu.Lock()
	_, idleStillCached := callerHub.peers[idleAddr]
	callerHub.peerMu.Unlock()
	if idleStillCached {
		t.Fatalf("expected stale idle peer %s to be evicted", idleAddr)
	}
}
