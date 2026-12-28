package tunnel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/desktopconfig"
	"github.com/king-ly01/lyon-core/internal/seams"
	"google.golang.org/grpc"
)

// A ticket is delivered only over the authenticated Connect stream and consumed
// exactly once by the outbound desktop RPC. Each viewer gets its own HTTP/2 flow control.
type Desktop struct {
	bot, session string
	ready        chan struct{}
	Input        chan []byte
	Output       chan []byte
	Done         chan struct{}
	once         sync.Once
	close        func()
	Controls     func() bool
}

func (v *Desktop) Close() { v.once.Do(v.close) }

type DesktopLease struct {
	Active  bool      `json:"active"`
	Holder  string    `json:"holder_session_id"`
	Expires time.Time `json:"expires_at"`
}
type desktopState struct {
	sync.Mutex
	viewers map[string]*Desktop
	leases  map[string]DesktopLease
	busy    map[string]bool
	changed chan struct{}
}

func (s *desktopState) notify() {
	if s.changed != nil {
		close(s.changed)
	}
	s.changed = make(chan struct{})
}
func (s *desktopState) release(bot, session string) {
	if s.leases[bot].Holder == session {
		delete(s.leases, bot)
		s.notify()
	}
}
func (s *desktopState) control(bot, session, action string, now time.Time) (DesktopLease, bool) {
	s.Lock()
	defer s.Unlock()
	l := s.leases[bot]
	if !now.Before(l.Expires) {
		l = DesktopLease{}
		delete(s.leases, bot)
	}
	live := false
	for _, v := range s.viewers {
		if v.bot == bot && v.session == session && session != "" {
			select {
			case <-v.ready:
				live = true
			default:
			}
		}
	}
	if !live {
		return l, false
	}
	switch action {
	case "release":
		if l.Active && l.Holder != session {
			return l, false
		}
		s.release(bot, session)
		return DesktopLease{}, true
	case "heartbeat":
		if l.Holder != session {
			return l, false
		}
	case "take":
		if s.busy[bot] || l.Active && l.Holder != session {
			return l, false
		}
	default:
		return l, false
	}
	if s.leases == nil {
		s.leases = make(map[string]DesktopLease)
	}
	l = DesktopLease{true, session, now.Add(15 * time.Second)}
	s.leases[bot] = l
	s.notify()
	return l, true
}
func (h *Hub) DesktopControl(wid, bot, session, action string) (DesktopLease, bool) {
	d := h.getLocalDaemon(wid)
	if d == nil || !desktopconfig.Enabled() {
		return DesktopLease{}, false
	}
	return d.desktop.control(bot, session, action, time.Now().UTC())
}
func (h *Hub) ControlsDesktop(wid, bot, session string) bool {
	d := h.getLocalDaemon(wid)
	if d == nil || !desktopconfig.Enabled() {
		return false
	}
	s := &d.desktop
	s.Lock()
	defer s.Unlock()
	l := s.leases[bot]
	return session != "" && l.Holder == session && time.Now().Before(l.Expires)
}

// Serialize bot effects with control grants on the tunnel owner, including relayed calls.
func (d *connectedDaemon) beginAction(ctx context.Context, bot string) (func(), error) {
	s := &d.desktop
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.Lock()
		delay := time.Until(s.leases[bot].Expires)
		if delay <= 0 && !s.busy[bot] {
			if s.busy == nil {
				s.busy = map[string]bool{}
			}
			s.busy[bot] = true
			s.Unlock()
			return func() { s.Lock(); delete(s.busy, bot); s.notify(); s.Unlock() }, nil
		}
		if s.changed == nil {
			s.notify()
		}
		wake := s.changed
		s.Unlock()
		var timer <-chan time.Time
		if delay > 0 {
			timer = time.After(delay)
		}
		select {
		case <-wake:
		case <-timer:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-d.done:
			return nil, seams.ErrWorkspaceOfflinePreDispatch
		}
	}
}
func (h *Hub) OpenDesktop(ctx context.Context, wid, bot, session string) (*Desktop, error) {
	d := h.getLocalDaemon(wid)
	if d == nil || d.isHTTP || d.info.Mode != "CLOUD" || !desktopconfig.Enabled() {
		return nil, seams.ErrWorkspaceOffline
	}
	return h.openLocalDesktop(ctx, d, bot, session)
}

func (h *Hub) openLocalDesktop(ctx context.Context, d *connectedDaemon, bot, session string) (*Desktop, error) {
	wid := d.info.WorkspaceID
	var ticket [32]byte
	if _, err := rand.Read(ticket[:]); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(ticket[:])
	s := &d.desktop
	v := &Desktop{bot: bot, session: session, ready: make(chan struct{}), Input: make(chan []byte, 8), Output: make(chan []byte, 8), Done: make(chan struct{})}
	v.Controls = func() bool { return h.ControlsDesktop(wid, bot, session) }
	v.close = func() { s.Lock(); defer s.Unlock(); delete(s.viewers, id); s.release(bot, session); close(v.Done) }
	s.Lock()
	if s.viewers == nil {
		s.viewers = map[string]*Desktop{}
	}
	for _, other := range s.viewers {
		if session != "" && other.bot == bot && other.session == session {
			s.Unlock()
			return nil, errors.New("duplicate desktop session")
		}
	}
	if len(s.viewers) >= 24 {
		s.Unlock()
		return nil, errors.New("viewer limit")
	}
	s.viewers[id] = v
	s.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := d.enqueue(ctx, &handsv1.HostFrame{WorkspaceID: wid, Desktop: &handsv1.DesktopReq{Op: "attach", BotID: bot, StreamID: id}}); err != nil {
		v.Close()
		return nil, err
	}
	select {
	case <-v.ready:
		return v, nil
	case <-v.Done:
	case <-ctx.Done():
	case <-d.done:
	}
	v.Close()
	return nil, seams.ErrWorkspaceOffline
}
func (h *Hub) DesktopStream(stream grpc.BidiStreamingServer[handsv1.DesktopFrame, handsv1.DesktopFrame]) error {
	f, err := stream.Recv()
	if err != nil {
		return err
	}
	d := h.getLocalDaemon(f.WorkspaceID)
	if d == nil || f.Kind != "OPEN" {
		return seams.ErrForbidden
	}
	s := &d.desktop
	s.Lock()
	v := s.viewers[f.StreamID]
	if v == nil || f.BotID != v.bot {
		s.Unlock()
		return seams.ErrForbidden
	}
	select {
	case <-v.ready:
		s.Unlock()
		return seams.ErrForbidden
	default:
	}
	if f.Error != "" {
		s.Unlock()
		v.Close()
		return nil
	}
	close(v.ready)
	s.Unlock()
	defer v.Close()
	// Returning from the RPC interrupts both blocked Recv and Send, even on a silent desktop.
	go func() {
		defer v.Close()
		for {
			m, err := stream.Recv()
			if err != nil || m.StreamID != f.StreamID || m.WorkspaceID != f.WorkspaceID || m.BotID != v.bot {
				return
			}
			if m.Kind == "PING" {
				continue
			}
			if m.Kind != "DATA" || len(m.Data) > 32768 {
				return
			}
			select {
			case v.Output <- m.Data:
			case <-v.Done:
				return
			case <-stream.Context().Done():
				return
			}
		}
	}()
	go func() {
		defer v.Close()
		for {
			select {
			case <-v.Done:
				return
			case <-stream.Context().Done():
				return
			case data := <-v.Input:
				// The lease can expire while a complete RFB message waits in the queue.
				if len(data) > 0 && data[0] >= 4 && data[0] <= 6 && !h.ControlsDesktop(f.WorkspaceID, v.bot, v.session) {
					continue
				}
				if err := stream.Send(&handsv1.DesktopFrame{StreamID: f.StreamID, WorkspaceID: f.WorkspaceID, BotID: v.bot, Kind: "DATA", Data: data}); err != nil {
					return
				}
			}
		}
	}()
	select {
	case <-v.Done:
	case <-d.done:
	case <-stream.Context().Done():
	}
	return nil
}
