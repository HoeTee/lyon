package tunnel

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestHubPreDispatchOfflineVsInFlightDisconnect(t *testing.T) {
	ctx := context.Background()
	hub := NewHub(Config{AllowUnpairedForTest: true})
	defer func() { _ = hub.Close() }()

	// 1. Workspace is NOT connected at all -> ErrWorkspaceOfflinePreDispatch (which also matches ErrWorkspaceOffline).
	_, err := hub.Call(ctx, "ws-not-connected", &handsv1.HostFrame{StepID: "st_pre"})
	if !errors.Is(err, seams.ErrWorkspaceOfflinePreDispatch) {
		t.Fatalf("expected ErrWorkspaceOfflinePreDispatch when not connected, got %v", err)
	}
	if !errors.Is(err, seams.ErrWorkspaceOffline) {
		t.Fatalf("expected ErrWorkspaceOfflinePreDispatch to wrap ErrWorkspaceOffline, got %v", err)
	}

	// 2. Daemon IS connected, receives the frame on live stream, then disconnects mid-flight ->
	//    returns ErrWorkspaceOffline (NOT ErrWorkspaceOfflinePreDispatch) so EffectSandwich marks UNKNOWN!
	d := newConnectedDaemon(ConnectedWorkspace{WorkspaceID: "ws-inflight"}, false)
	hub.registerDaemon(d)

	errCh := make(chan error, 1)
	go func() {
		_, callErr := hub.Call(ctx, "ws-inflight", &handsv1.HostFrame{StepID: "st_inflight"})
		errCh <- callErr
	}()

	// Pull the frame off the daemon's queue (simulating transmission to live stream), then close the daemon.
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	frame, nErr := d.nextFrame(readCtx)
	if nErr != nil || frame == nil || frame.StepID != "st_inflight" {
		t.Fatalf("expected enqueued frame st_inflight, got frame=%+v err=%v", frame, nErr)
	}
	hub.unregisterDaemon(d)

	select {
	case callErr := <-errCh:
		if !errors.Is(callErr, seams.ErrWorkspaceOffline) {
			t.Fatalf("expected ErrWorkspaceOffline on in-flight disconnect, got %v", callErr)
		}
		if errors.Is(callErr, seams.ErrWorkspaceOfflinePreDispatch) {
			t.Fatalf("in-flight disconnect MUST NOT be classified as ErrWorkspaceOfflinePreDispatch: %v", callErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight Call to return on disconnect")
	}
}
