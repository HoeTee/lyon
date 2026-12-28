package tunnel

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/desktopconfig"
	"github.com/king-ly01/lyon-core/internal/seams"
	"google.golang.org/grpc"
)

type DesktopResult struct {
	Viewer    *Desktop `json:"-"`
	Lease     DesktopLease
	Granted   bool
	Thumbnail []byte
}

// RouteDesktop only reports pre-dispatch offline on a missing route or an
// explicit owner miss. A failed relay must never trigger a second pod launch.
func (h *Hub) RouteDesktop(ctx context.Context, req handsv1.DesktopRelayFrame) (DesktopResult, error) {
	if !desktopconfig.Enabled() {
		return DesktopResult{}, seams.ErrForbidden
	}
	if d := h.getLocalDaemon(req.WorkspaceID); d != nil {
		return h.localDesktop(ctx, d, &req)
	}
	addr, cc, err := h.relayPeer(ctx, req.WorkspaceID)
	if err != nil {
		return DesktopResult{}, err
	}
	ctx, cancel := context.WithCancel(h.relayContext(ctx))
	// Bound the opening handshake without setting a deadline on the video stream.
	timer := time.AfterFunc(20*time.Second, cancel)
	defer timer.Stop()
	keep := false
	defer func() {
		if !keep {
			cancel()
		}
	}()
	stream, err := handsv1.OpenDesktopRelay(ctx, cc)
	if err != nil {
		return DesktopResult{}, err
	}
	if err = stream.Send(&req); err != nil {
		return DesktopResult{}, err
	}
	reply, err := stream.Recv()
	if err != nil {
		return DesktopResult{}, err
	}
	switch reply.Kind {
	case "offline":
		return DesktopResult{}, seams.ErrWorkspaceOfflinePreDispatch
	case "result":
		if req.Kind == "thumbnail" {
			return DesktopResult{Thumbnail: reply.Data}, nil
		}
		var result DesktopResult
		err = json.Unmarshal(reply.Data, &result)
		return result, err
	case "ready":
		if req.Kind != "attach" {
			return DesktopResult{}, seams.ErrForbidden
		}
		v := &Desktop{Input: make(chan []byte, 8), Output: make(chan []byte, 8), Done: make(chan struct{})}
		// A passive viewer can outlive the peer cache idle TTL without heartbeats.
		h.peerMu.Lock()
		entry := h.peers[addr]
		if entry == nil || entry.cc != cc {
			h.peerMu.Unlock()
			return DesktopResult{}, seams.ErrWorkspaceOffline
		}
		entry.viewers++
		h.peerMu.Unlock()
		v.close = func() {
			cancel()
			close(v.Done)
			h.peerMu.Lock()
			entry.viewers--
			h.peerMu.Unlock()
		}
		// The owner checks each complete input message against its live lease.
		v.Controls = func() bool { return true }
		keep = true
		go func() { defer v.Close(); pumpDesktop(ctx, stream, v.Output, v.Input, v.Done, nil) }()
		return DesktopResult{Viewer: v}, nil
	default:
		return DesktopResult{}, seams.ErrWorkspaceOffline
	}
}

func (h *Hub) localDesktop(ctx context.Context, d *connectedDaemon, r *handsv1.DesktopRelayFrame) (DesktopResult, error) {
	if !desktopconfig.Enabled() || d.info.UserID != r.UserID || d.info.Mode != "CLOUD" || !slices.Contains(d.info.Caps, "desktop") {
		return DesktopResult{}, seams.ErrForbidden
	}
	switch r.Kind {
	case "attach":
		if d.isHTTP {
			return DesktopResult{}, seams.ErrWorkspaceOffline
		}
		v, err := h.openLocalDesktop(ctx, d, r.BotID, r.SessionID)
		return DesktopResult{Viewer: v}, err
	case "take", "heartbeat", "release":
		lease, ok := d.desktop.control(r.BotID, r.SessionID, r.Kind, time.Now().UTC())
		return DesktopResult{Lease: lease, Granted: ok}, nil
	case "thumbnail":
		resp, err := d.dispatch(ctx, h.reqSeq.Add(1), &handsv1.HostFrame{WorkspaceID: r.WorkspaceID, Priority: handsv1.PriorityNormal, ReadOnly: true, Desktop: &handsv1.DesktopReq{Op: "thumbnail", BotID: r.BotID}})
		if err != nil {
			return DesktopResult{}, err
		}
		var data []byte
		if resp.Result != nil && resp.Result.Status == "COMPLETED" {
			err = json.Unmarshal(resp.Result.PayloadJSON, &data)
		}
		return DesktopResult{Thumbnail: data}, err
	default:
		return DesktopResult{}, seams.ErrForbidden
	}
}

type relayStream = grpc.BidiStreamingServer[handsv1.DesktopRelayFrame, handsv1.DesktopRelayFrame]

func (h *Hub) RelayDesktop(stream relayStream) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	d := h.getLocalDaemon(req.WorkspaceID)
	if d == nil {
		return stream.Send(&handsv1.DesktopRelayFrame{Kind: "offline"})
	}
	result, err := h.localDesktop(stream.Context(), d, req)
	if err != nil {
		return err
	}
	v := result.Viewer
	if v == nil {
		if req.Kind == "thumbnail" {
			return stream.Send(&handsv1.DesktopRelayFrame{Kind: "result", Data: result.Thumbnail})
		}
		data, err := json.Marshal(result)
		if err != nil {
			return err
		}
		return stream.Send(&handsv1.DesktopRelayFrame{Kind: "result", Data: data})
	}
	defer v.Close()
	if err = stream.Send(&handsv1.DesktopRelayFrame{Kind: "ready"}); err != nil {
		return err
	}
	return pumpDesktop(stream.Context(), stream, v.Input, v.Output, v.Done, v.Controls)
}

type desktopPipe interface {
	Send(*handsv1.DesktopRelayFrame) error
	Recv() (*handsv1.DesktopRelayFrame, error)
}

func pumpDesktop(ctx context.Context, stream desktopPipe, in chan<- []byte, out <-chan []byte, done <-chan struct{}, controls func() bool) error {
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			m, err := stream.Recv()
			if err != nil || m.Kind != "data" || len(m.Data) == 0 || len(m.Data) > 1<<20 {
				return
			}
			if controls != nil && m.Data[0] >= 4 && m.Data[0] <= 6 && !controls() {
				continue
			}
			select {
			case in <- m.Data:
			case <-done:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case <-stopped:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			return nil
		case data := <-out:
			if err := stream.Send(&handsv1.DesktopRelayFrame{Kind: "data", Data: data}); err != nil {
				return err
			}
		}
	}
}
