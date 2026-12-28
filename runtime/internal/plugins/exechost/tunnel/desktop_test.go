package tunnel

import (
	"context"
	"errors"
	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"testing"
	"time"
)

func TestDesktopModelFenceAndCancellation(t *testing.T) {
	for _, op := range []string{"action", "screenshot"} {
		t.Run(op, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
			defer stop()
			d := newConnectedDaemon(ConnectedWorkspace{Mode: "CLOUD"}, false)
			defer d.close()
			ready := make(chan struct{})
			close(ready)
			d.desktop.viewers = map[string]*Desktop{"viewer": {bot: "b", session: "s", ready: ready}}
			control := func(action string) bool { _, ok := d.desktop.control("b", "s", action, time.Now()); return ok }
			run := func(ctx context.Context, id uint64, op string) <-chan error {
				done := make(chan error, 1)
				go func() {
					_, err := d.dispatch(ctx, id, &handsv1.HostFrame{Priority: handsv1.PriorityNormal, Desktop: &handsv1.DesktopReq{BotID: "b", Op: op}})
					done <- err
				}()
				return done
			}
			queued, cancel := context.WithCancel(ctx)
			done := run(queued, 1, op)
			for len(d.normalCh) == 0 {
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(time.Millisecond):
				}
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("queued cancellation stalled")
			}
			if !control("take") {
				t.Fatal("unclaimed generation still busy")
			}
			blocked := run(ctx, 2, op)
			thumb := run(ctx, 3, "thumbnail")
			f, err := d.nextFrame(ctx)
			if err != nil || f.ReqID != 3 {
				t.Fatal("stale or human-excluded work reached writer", f, err)
			}
			d.deliverResponse(&handsv1.DaemonFrame{ReqID: 3})
			if err := <-thumb; err != nil {
				t.Fatal(err)
			}
			select {
			case <-d.normalCh:
				t.Fatal("model bypassed takeover")
			case <-time.After(20 * time.Millisecond):
			}
			if !control("release") {
				t.Fatal("release")
			}
			f, err = d.nextFrame(ctx)
			if err != nil || f.ReqID != 2 || control("take") {
				t.Fatal("take raced in-flight operation", f, err)
			}
			d.deliverResponse(&handsv1.DaemonFrame{ReqID: 2})
			if err := <-blocked; err != nil {
				t.Fatal(err)
			}
			claimed, cancel := context.WithCancel(ctx)
			done = run(claimed, 4, op)
			if _, err = d.nextFrame(ctx); err != nil {
				t.Fatal(err)
			}
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) || control("take") {
				t.Fatal("caller cancellation released claimed generation", err)
			}
			if !d.deliverResponse(&handsv1.DaemonFrame{ReqID: 4}) {
				t.Fatal("lost completion")
			}
			for !control("take") {
				select {
				case <-ctx.Done():
					t.Fatal("completion did not release fence")
				case <-time.After(time.Millisecond):
				}
			}
		})
	}
}

func TestDesktopLeaseExclusionExpiryAndBotResume(t *testing.T) {
	d := newConnectedDaemon(ConnectedWorkspace{Mode: "CLOUD"}, false)
	s := &d.desktop
	ready := make(chan struct{})
	close(ready)
	s.viewers = map[string]*Desktop{"a": {bot: "bot", session: "a", ready: ready}, "b": {bot: "bot", session: "b", ready: ready}}
	now := time.Now()
	l, ok := s.control("bot", "a", "take", now)
	if !ok || l.Expires.Sub(now) != 15*time.Second {
		t.Fatal(l)
	}
	for _, action := range []string{"take", "heartbeat", "release"} {
		if _, ok = s.control("bot", "b", action, now); ok {
			t.Fatal(action)
		}
	}
	if _, ok = s.control("bot", "a", "heartbeat", now.Add(time.Second)); !ok {
		t.Fatal("heartbeat")
	}
	if _, ok = s.control("bot", "b", "take", now.Add(15*time.Second)); ok {
		t.Fatal("expired early")
	}
	if _, ok = s.control("bot", "b", "take", now.Add(16*time.Second)); !ok {
		t.Fatal("did not expire")
	}
	end, err := d.beginAction(t.Context(), "other")
	if err != nil {
		t.Fatal(err)
	}
	end()
	done := make(chan func(), 1)
	go func() { end, _ := d.beginAction(t.Context(), "bot"); done <- end }()
	select {
	case <-done:
		t.Fatal("bot ran during takeover")
	case <-time.After(30 * time.Millisecond):
	}
	s.control("bot", "b", "release", now)
	select {
	case end := <-done:
		if _, ok = s.control("bot", "a", "take", now); ok {
			t.Fatal("human raced active bot")
		}
		end()
	case <-time.After(time.Second):
		t.Fatal("bot remained paused")
	}
}
func TestDesktopStreamBackpressureAndDisconnect(t *testing.T) {
	h, addr, _, stop := startGRPCReplica(t, nil)
	defer stop()
	d := newConnectedDaemon(ConnectedWorkspace{WorkspaceID: "w", Mode: "CLOUD"}, false)
	h.registerDaemon(d)
	defer d.close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	stream, err := handsv1.NewWorkspaceTunnelClient(cc).DesktopStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan *Desktop, 1)
	go func() { v, _ := h.OpenDesktop(ctx, "w", "b", "s"); opened <- v }()
	req, err := d.nextFrame(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f := handsv1.DesktopFrame{Kind: "OPEN", StreamID: req.Desktop.StreamID, BotID: "b", WorkspaceID: "w"}
	if err = stream.Send(&f); err != nil {
		t.Fatal(err)
	}
	v := <-opened
	if v == nil {
		t.Fatal("no viewer")
	}
	defer v.Close()
	sent := make(chan error, 1)
	go func() {
		m := f
		m.Kind = "DATA"
		m.Data = make([]byte, 32768)
		for i := 0; i < 2048; i++ {
			if err := stream.Send(&m); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()
	for len(v.Output) < cap(v.Output) {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	if cap(v.Output) > 8 {
		t.Fatal("unbounded")
	}
	if err = d.enqueue(ctx, &handsv1.HostFrame{Ping: &handsv1.Ping{}}); err != nil {
		t.Fatal(err)
	}
	if got, err := d.nextFrame(ctx); err != nil || got.Ping == nil {
		t.Fatal("control blocked")
	}
	select {
	case <-sent:
		t.Fatal("expected backpressure")
	default:
	}
	d.close()
	select {
	case <-v.Done:
	case <-ctx.Done():
		t.Fatal("viewer leak")
	}
	select {
	case err := <-sent:
		if err == nil {
			t.Fatal("sender survived disconnect")
		}
	case <-ctx.Done():
		t.Fatal("sender leaked")
	}
}
