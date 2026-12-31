package gateway

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/king-ly01/lyon-core/internal/netguard"
)

const realtimePath = "/v1/audio/realtime"

var (
	realtimeReadTimeout  = 120 * time.Second
	realtimePingInterval = 25 * time.Second
	realtimeWriteTimeout = 15 * time.Second
)

type realtimeCapability struct {
	Ready        bool   `json:"ready"`
	ProviderID   string `json:"provider_id"`
	ProviderName string `json:"provider_name"`
	Model        string `json:"model"`
	Voice        string `json:"voice"`
	WSPath       string `json:"ws_path"`
}

func validRealtimeModel(model string) bool {
	return len(model) <= 256 && !strings.ContainsAny(model, "\r\n\x00")
}

func (s *PublicServer) resolveRealtime(ctx context.Context, user string, query url.Values) (realtimeCapability, *url.URL, string) {
	off := realtimeCapability{WSPath: realtimePath}
	providers, err := s.speechProviders(user)
	if err != nil || s.secretBox == nil {
		return off, nil, ""
	}
	id, model := query.Get("provider_id"), strings.TrimSpace(query.Get("model"))
	if len(query["provider_id"]) > 1 || len(query["model"]) > 1 || !validRealtimeModel(model) {
		return off, nil, ""
	}
	for _, p := range providers {
		if (id == "" && !p.Default) || (id != "" && id != p.ID) {
			continue
		}
		if p.Protocol != realtimeWS || (p.Enabled != nil && !*p.Enabled) || p.SecretEnc == "" {
			continue
		}
		if model != "" {
			p.RealtimeModel = model
		}
		u, ok := realtimeEndpoint(ctx, p.speechConfig)
		if !ok {
			continue
		}
		key, err := s.secretBox.Decrypt(p.SecretEnc)
		if err != nil || key == "" {
			continue
		}
		return realtimeCapability{Ready: true, ProviderID: p.ID, ProviderName: p.Name, Model: u.Query().Get("model"), Voice: p.Voice, WSPath: realtimePath}, u, key
	}
	return off, nil, ""
}

func realtimeBearer(r *http.Request) string {
	protocols := websocket.Subprotocols(r)
	if websocket.IsWebSocketUpgrade(r) && len(protocols) == 2 && protocols[0] == "bearer" && protocols[1] != "" {
		return "Bearer " + protocols[1]
	}
	return ""
}

func (s *PublicServer) realtimeOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	return len(origins) == 0 || len(origins) == 1 && s.isAllowedOriginForRequest(r, origins[0])
}

func (s *PublicServer) handleRealtime(w http.ResponseWriter, r *http.Request) {
	if !websocket.IsWebSocketUpgrade(r) || r.Method != http.MethodGet {
		writeError(w, r, 400, "INVALID", "WebSocket upgrade required")
		return
	}
	if !s.realtimeOrigin(r) {
		writeError(w, r, 403, "FORBIDDEN", "origin denied")
		return
	}
	p, _ := principalFromContext(r.Context())
	capability, u, key := s.resolveRealtime(r.Context(), p.UserID, r.URL.Query())
	if !capability.Ready {
		writeError(w, r, 503, "UNAVAILABLE", "realtime provider unavailable")
		return
	}
	up, resp, err := dialRealtime(r.Context(), u, key)
	if err != nil {
		if resp != nil {
			resp.Body.Close()
		}
		writeError(w, r, 502, "UPSTREAM", "realtime connection failed")
		return
	}
	upgrade := websocket.Upgrader{CheckOrigin: s.realtimeOrigin, Subprotocols: []string{"bearer"}, HandshakeTimeout: 5 * time.Second}
	client, err := upgrade.Upgrade(w, r, nil)
	if err != nil {
		up.Close()
		return
	}
	relayRealtime(r.Context(), client, up, []byte(key))
}

func dialRealtime(ctx context.Context, u *url.URL, key string) (*websocket.Conn, *http.Response, error) {
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	if !allowPrivateSpeech() {
		dialer.NetDialContext = netguard.NewSSRFProtectedTransport(10*time.Second, nil).DialContext
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer "+key)
	if strings.Contains(strings.ToLower(u.Query().Get("model")), "realtime-preview") {
		h.Set("OpenAI-Beta", "realtime=v1")
	}
	return dialer.DialContext(ctx, u.String(), h)
}

func relayRealtime(ctx context.Context, client, up *websocket.Conn, key []byte) {
	readTimeout, writeTimeout := realtimeReadTimeout, realtimeWriteTimeout
	refresh := func(c *websocket.Conn) error { return c.SetReadDeadline(time.Now().Add(readTimeout)) }
	peers := []*websocket.Conn{client, up}
	for _, c := range peers {
		c.SetReadLimit(2 << 20)
		_ = refresh(c)
		c.SetPongHandler(func(string) error { return refresh(c) })
		handlePing := c.PingHandler()
		c.SetPingHandler(func(data string) error {
			if err := refresh(c); err != nil {
				return err
			}
			return handlePing(data)
		})
	}
	type result struct {
		conn *websocket.Conn
		err  error
	}
	closeCode := func(conn *websocket.Conn, err error) int {
		peer := "client"
		if conn == up {
			peer = "upstream"
		}
		code, safeClass := websocket.CloseGoingAway, "relay_error"
		var ce *websocket.CloseError
		var ne net.Error
		switch {
		case errors.As(err, &ce):
			code, safeClass = ce.Code, "close"
		case errors.As(err, &ne) && ne.Timeout():
			safeClass = "timeout"
		case errors.Is(err, websocket.ErrReadLimit):
			code, safeClass = websocket.CloseMessageTooBig, "read_limit"
		}
		if code != websocket.CloseNormalClosure {
			slog.Warn("realtime relay closed", "peer", peer, "code", code, "err", safeClass)
		}
		if code == websocket.CloseAbnormalClosure {
			return websocket.CloseGoingAway // 1006 cannot be sent on the wire.
		}
		return code
	}
	// Each connection has one reader and one data writer. Control writes are concurrent-safe.
	done := make(chan result, 2)
	pump := func(src, dst *websocket.Conn) {
		for {
			kind, data, err := src.ReadMessage()
			if err != nil {
				done <- result{src, err}
				return
			}
			if err := refresh(src); err != nil {
				done <- result{src, err}
				return
			}
			if src == up && bytes.Contains(data, key) {
				done <- result{src, errors.New("credential in upstream frame")}
				return
			}
			_ = dst.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := dst.WriteMessage(kind, data); err != nil {
				done <- result{dst, err}
				return
			}
		}
	}
	go pump(client, up)
	go pump(up, client)
	tick := time.NewTicker(realtimePingInterval)
	defer tick.Stop()
	remaining, code := 2, websocket.CloseGoingAway
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case r := <-done:
			remaining--
			code = closeCode(r.conn, r.err)
			break loop
		case <-tick.C:
			for _, c := range peers {
				if err := c.WriteControl(websocket.PingMessage, nil, time.Now().Add(3*time.Second)); err != nil {
					code = closeCode(c, err)
					break loop
				}
			}
		}
	}
	for _, c := range peers {
		// Never forward upstream diagnostic strings or handshake headers.
		_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, ""), time.Now().Add(time.Second))
		_ = c.Close()
	}
	for range remaining {
		<-done
	}
}
