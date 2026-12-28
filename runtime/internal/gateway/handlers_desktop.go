package gateway

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/gorilla/websocket"
	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/seams"
)

var desktopID = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)

func (s *PublicServer) desktopWorkspace(w http.ResponseWriter, r *http.Request) (*seams.Workspace, string) {
	p, _ := principalFromContext(r.Context())
	if s.requireHumanOrigin(p) != nil {
		mapError(w, r, seams.ErrForbidden)
		return nil, ""
	}
	ws, err := s.repo.GetWorkspace(r.Context(), p.UserID, r.PathValue("wid"))
	if err != nil {
		mapError(w, r, err)
		return nil, ""
	}
	if ws == nil || ws.UserID != p.UserID || ws.ExecutionKind != "CLOUD" || ws.WorkspaceID != r.PathValue("wid") {
		mapError(w, r, seams.ErrForbidden)
		return nil, ""
	}
	bot := r.URL.Query().Get("bot_id")
	if bot == "" {
		bot = "default"
	}
	if !desktopID.MatchString(bot) {
		writeError(w, r, 400, "INVALID", "invalid bot_id")
		return nil, ""
	}
	return ws, bot
}
func (s *PublicServer) desktopOnline(ws *seams.Workspace) bool {
	if s.hub == nil {
		return false
	}
	d, ok := s.hub.GetConnectedWorkspace(ws.WorkspaceID)
	return ok && d.UserID == ws.UserID && d.Mode == "CLOUD" && hasWorkspaceCap(d.Caps, "desktop")
}
func (s *PublicServer) handleDesktopThumbnail(w http.ResponseWriter, r *http.Request) {
	ws, bot := s.desktopWorkspace(w, r)
	if ws == nil {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if ws.Status != "RUNNING" || !s.desktopOnline(ws) {
		w.WriteHeader(204)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	res, err := s.hub.Call(ctx, ws.WorkspaceID, &handsv1.HostFrame{Priority: handsv1.PriorityNormal, ReadOnly: true, Desktop: &handsv1.DesktopReq{Op: "thumbnail", BotID: bot}})
	var data []byte
	if err != nil || res == nil || res.Status != "COMPLETED" || json.Unmarshal(res.PayloadJSON, &data) != nil {
		w.WriteHeader(204)
		return
	}
	mime := http.DetectContentType(data)
	if mime != "image/png" && mime != "image/jpeg" {
		w.WriteHeader(204)
		return
	}
	w.Header().Set("Content-Type", mime)
	_, _ = w.Write(data)
}
func (s *PublicServer) handleDesktopControl(w http.ResponseWriter, r *http.Request) {
	ws, _ := s.desktopWorkspace(w, r)
	if ws == nil {
		return
	}
	var req struct {
		Bot       string `json:"bot_id"`
		Session   string `json:"session_id"`
		Action    string `json:"action"`
		RequestID string `json:"request_id"`
	}
	if decodeStrictJSON(r, &req, false) != nil || !desktopID.MatchString(req.Bot) || !desktopID.MatchString(req.Session) || (req.Action != "take" && req.Action != "release" && req.Action != "heartbeat") {
		writeError(w, r, 400, "INVALID", "invalid control request")
		return
	}
	if !s.desktopOnline(ws) {
		mapError(w, r, seams.ErrWorkspaceOffline)
		return
	}
	lease, ok := s.hub.DesktopControl(ws.WorkspaceID, req.Bot, req.Session, req.Action)
	status := 200
	if !ok {
		status = 409
	}
	writeJSON(w, status, lease)
}
func (s *PublicServer) handleDesktopWS(w http.ResponseWriter, r *http.Request) {
	ws, bot := s.desktopWorkspace(w, r)
	if ws == nil {
		return
	}
	wid := ws.WorkspaceID
	session := r.URL.Query().Get("session_id")
	if len(r.Header.Values("Origin")) != 1 || !s.realtimeOrigin(r) {
		writeError(w, r, 403, "FORBIDDEN", "origin denied")
		return
	}
	if !websocket.IsWebSocketUpgrade(r) || session != "" && !desktopID.MatchString(session) {
		writeError(w, r, 400, "INVALID", "invalid desktop upgrade")
		return
	}
	ctx := r.Context()
	if !s.workspaceOnline(wid) && s.hub != nil && s.cloudProvisioner != nil {
		err := func() error {
			defer s.lockAccount(ws.UserID)()
			id, err := s.accountCloudID(ctx, ws.UserID, wid)
			if err != nil || id != wid {
				return seams.ErrForbidden
			}
			ready, err := s.ensureCloudWorkspaceRunning(ctx, ws.UserID, ws.SessionID, "", ws.PolicyProfile)
			if err != nil {
				return err
			}
			if ready.WorkspaceID != wid {
				return seams.ErrForbidden
			}
			return nil
		}()
		if err != nil {
			mapError(w, r, err)
			return
		}
		wait, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		for !s.workspaceOnline(wid) {
			select {
			case <-wait.Done():
				mapError(w, r, seams.ErrWorkspaceOffline)
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	if !s.desktopOnline(ws) {
		mapError(w, r, seams.ErrWorkspaceOffline)
		return
	}
	v, err := s.hub.OpenDesktop(ctx, wid, bot, session)
	if err != nil {
		writeError(w, r, 503, "UNAVAILABLE", "desktop unavailable")
		return
	}
	defer v.Close()
	up := websocket.Upgrader{CheckOrigin: s.realtimeOrigin, Subprotocols: []string{"bearer", "binary"}, HandshakeTimeout: 5 * time.Second}
	c, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer c.Close()
	c.SetReadLimit(1 << 20)
	refresh := func(string) error { return c.SetReadDeadline(time.Now().Add(45 * time.Second)) }
	_ = refresh("")
	c.SetPongHandler(refresh)
	go func() {
		defer v.Close()
		var filter rfbFilter
		for {
			kind, data, err := c.ReadMessage()
			if err != nil || kind != websocket.BinaryMessage {
				return
			}
			if filter.feed(data, func() bool { return s.hub.ControlsDesktop(wid, bot, session) }, func(msg []byte) error {
				select {
				case v.Input <- msg:
					return nil
				case <-v.Done:
					return context.Canceled
				case <-ctx.Done():
					return ctx.Err()
				}
			}) != nil {
				return
			}
		}
	}()
	tick := time.NewTicker(12 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-v.Done:
			return
		case <-tick.C:
			if c.WriteControl(websocket.PingMessage, nil, time.Now().Add(3*time.Second)) != nil {
				return
			}
		case data := <-v.Output:
			_ = c.SetWriteDeadline(time.Now().Add(8 * time.Second))
			if c.WriteMessage(websocket.BinaryMessage, data) != nil {
				return
			}
		}
	}
}

// Parse the byte stream, never WebSocket message boundaries. Pin None/3.8 and
// shared ClientInit; permitting arbitrary handshake bytes would desync the fence.
type rfbFilter struct {
	phase int
	buf   []byte
}

var errRFB = errors.New("invalid RFB client message")

func (f *rfbFilter) feed(data []byte, controls func() bool, send func([]byte) error) error {
	f.buf = append(f.buf, data...)
	for len(f.buf) > 0 {
		b := f.buf
		n := 0
		input := false
		switch f.phase {
		case 0:
			n = 12
			if len(b) >= n && string(b[:n]) != "RFB 003.008\n" {
				return errRFB
			}
		case 1, 2:
			n = 1
			if b[0] != 1 {
				return errRFB
			}
		default:
			switch b[0] {
			case 0:
				n = 20
			case 2:
				if len(b) < 4 {
					return nil
				}
				n = 4 + 4*int(binary.BigEndian.Uint16(b[2:4]))
				if n > 16388 {
					return errRFB
				}
			case 3:
				n = 10
			case 4:
				n = 8
				input = true
			case 5:
				n = 6
				input = true
			case 6:
				if len(b) < 8 {
					return nil
				}
				length := int64(int32(binary.BigEndian.Uint32(b[4:8])))
				if length < 0 {
					length = -length
				}
				if length > 512<<10 {
					return errRFB
				}
				n = 8 + int(length)
				input = true
			default:
				return errRFB
			}
		}
		if len(b) < n {
			return nil
		}
		if f.phase < 3 {
			f.phase++
		}
		if !input || controls() {
			if err := send(append([]byte(nil), b[:n]...)); err != nil {
				return err
			}
		}
		f.buf = b[n:]
	}
	f.buf = nil
	return nil
}
