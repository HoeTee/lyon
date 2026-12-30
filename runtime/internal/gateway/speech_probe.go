package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/king-ly01/lyon-core/internal/netguard"
)

type speechProbeResult struct {
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	Protocol  string `json:"protocol"`
	Model     string `json:"model"`
	Detail    string `json:"detail"`
	Error     string `json:"error"`
}

func (s *PublicServer) handleTestSpeechProvider(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	id := r.PathValue("id")
	var stored storedSpeechProvider
	if id != "" {
		providers, err := s.speechProviders(p.UserID)
		if err != nil {
			writeError(w, r, 500, "INTERNAL", "cannot read speech providers")
			return
		}
		i := slices.IndexFunc(providers, func(v storedSpeechProvider) bool { return v.ID == id })
		if i < 0 {
			writeError(w, r, 404, "NOT_FOUND", "unknown speech provider")
			return
		}
		stored = providers[i]
	}
	req := struct {
		speechConfig
		APIKey      string `json:"api_key"`
		AccessToken string `json:"access_token"`
	}{speechConfig: stored.speechConfig}
	if decodeStrictJSON(r, &req, id != "") != nil {
		writeError(w, r, 400, "INVALID", "invalid speech provider")
		return
	}
	c := req.speechConfig
	c.BaseURL = strings.TrimSpace(c.BaseURL)
	key := strings.TrimSpace(req.APIKey)
	var u *url.URL
	switch c.Protocol {
	case realtimeWS:
		preset, ok := realtimePresets[c.Preset]
		if !ok && c.Preset != "" && c.Preset != "custom" {
			writeError(w, r, 400, "INVALID", "unknown realtime preset")
			return
		}
		c.BaseURL = cmp.Or(c.BaseURL, preset.url)
		c.RealtimeModel = cmp.Or(strings.TrimSpace(c.RealtimeModel), preset.model)
		u, _ = parseRealtimeEndpoint(c)
	case doubao, cliRelay, "openai_compatible":
		if c.Protocol == doubao {
			c.BaseURL = cmp.Or(c.BaseURL, "https://openspeech.bytedance.com")
			key = cmp.Or(key, strings.TrimSpace(req.AccessToken))
			if strings.TrimSpace(c.AppID) == "" || (strings.TrimSpace(c.ResourceID) == "" && strings.TrimSpace(c.ASRResourceID) == "" && strings.TrimSpace(c.TTSResourceID) == "") {
				writeError(w, r, 400, "INVALID", "app_id and a speech resource ID are required")
				return
			}
		}
		u, _ = netguard.ValidateURL(strings.TrimRight(c.BaseURL, "/"))
		if u != nil && (u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || c.Protocol == doubao && u.Scheme != "https" && !allowPrivateSpeech()) {
			u = nil
		}
	default:
		writeError(w, r, 400, "INVALID", "unsupported speech protocol")
		return
	}
	if u == nil || strings.HasSuffix(u.Host, ":") {
		writeError(w, r, 400, "INVALID", "invalid speech endpoint")
		return
	}
	if u.Port() != "" {
		if port, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || port == 0 {
			writeError(w, r, 400, "INVALID", "invalid speech endpoint port")
			return
		}
	}
	if key == "" {
		if stored.SecretEnc == "" || stored.Protocol != c.Protocol || !sameSpeechOrigin(stored.BaseURL, u) {
			writeError(w, r, 400, "INVALID", "a new credential is required for this protocol and origin")
			return
		}
		if s.secretBox != nil {
			key, _ = s.secretBox.Decrypt(stored.SecretEnc)
		}
	}
	if key == "" || strings.ContainsAny(key, "\r\n\x00") {
		writeError(w, r, 400, "INVALID", "valid speech credential required")
		return
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 9*time.Second)
	defer cancel()
	result := speechProbeResult{Protocol: c.Protocol, Model: cmp.Or(c.STTModel, c.TTSModel)}
	if c.Protocol == realtimeWS {
		result.Model = u.Query().Get("model")
	}
	if strings.Contains(result.Model, key) || req.AccessToken != "" && strings.Contains(result.Model, req.AccessToken) {
		result.Model = ""
	}
	var err error
	if !allowPrivateSpeech() {
		dnsCtx, stop := context.WithTimeout(ctx, 3*time.Second)
		_, err = netguard.CheckHostAllowed(dnsCtx, nil, u.Hostname())
		stop()
	}
	if err == nil {
		if c.Protocol == realtimeWS {
			result.Detail, err = probeRealtime(ctx, u, key, c.Voice)
		} else {
			result.Detail, err = probeSpeechHTTP(ctx, u, key, c)
		}
	}
	if errors.Is(err, netguard.ErrSSRFBlocked) {
		writeError(w, r, 403, "FORBIDDEN", "speech endpoint blocked")
		return
	}
	result.LatencyMS = time.Since(start).Milliseconds()
	result.OK = err == nil
	if err != nil {
		// Upstream bodies, close reasons, headers and transport errors may echo credentials.
		var timeout net.Error
		switch {
		case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout():
			result.Error = "Speech provider timed out; check endpoint connectivity"
		case result.Detail != "":
			result.Error, result.Detail = result.Detail, ""
		default:
			result.Error = "Speech connection failed or closed; check endpoint and TLS settings"
		}
	}
	writeJSON(w, 200, result)
}

func probeStatus(code int) string {
	switch code {
	case 401, 403:
		return fmt.Sprintf("Authentication rejected (HTTP %d); check credential and permissions", code)
	case 404:
		return "Endpoint or model not found (HTTP 404); check base URL and model"
	}
	return fmt.Sprintf("Speech provider returned HTTP %d; check endpoint and configuration", code)
}

func probeSpeechHTTP(ctx context.Context, u *url.URL, key string, c speechConfig) (string, error) {
	method, endpoint := http.MethodGet, u.String()+"/models"
	body := strings.NewReader("")
	if c.Protocol == doubao {
		// Empty input exercises the credential/resource checks without submitting audio.
		method = http.MethodPost
		endpoint = strings.TrimSuffix(u.String(), "/api/v3") + "/api/v3/auc/bigmodel/recognize/flash"
		if c.ASRResourceID == "" && (c.TTSResourceID != "" || strings.HasPrefix(c.ResourceID, "volc.service_type.") || strings.HasPrefix(c.ResourceID, "seed-tts")) {
			endpoint = strings.TrimSuffix(u.String(), "/api/v3") + "/api/v3/tts/unidirectional"
		}
		body = strings.NewReader("{}")
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return "", err
	}
	if c.Protocol == doubao {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Api-Key", key)
		req.Header.Set("X-Api-App-Key", c.AppID)
		req.Header.Set("X-Api-Resource-Id", c.resource(strings.HasSuffix(endpoint, "/tts/unidirectional")))
		req.Header.Set("X-Api-Request-Id", uuid.NewString())
	} else {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := &http.Client{}
	if !allowPrivateSpeech() {
		client = netguard.NewSSRFProtectedClient(9*time.Second, nil)
		defer client.CloseIdleConnections()
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return probeStatus(resp.StatusCode), errors.New("HTTP probe rejected")
	}
	if c.Protocol == doubao {
		switch resp.Header.Get("X-Api-Status-Code") {
		case "", "20000000", "45000001":
			return "Doubao endpoint reachable; no audio submitted", nil
		}
		return "Doubao rejected probe; check app, credential and resource ID", errors.New("resource rejected")
	}
	return "Model list reachable", nil
}

func probeRealtime(ctx context.Context, u *url.URL, key, voice string) (string, error) {
	conn, resp, err := dialRealtime(ctx, u, key)
	if err != nil {
		if resp != nil {
			resp.Body.Close()
			return probeStatus(resp.StatusCode), err
		}
		return "", err
	}
	defer conn.Close()
	defer func() {
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(100*time.Millisecond))
	}()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	conn.SetReadDeadline(deadline)
	conn.SetWriteDeadline(deadline)
	conn.SetReadLimit(256 << 10)
	sentUpdate := false
	for {
		var event struct {
			Type string `json:"type"`
		}
		if err := conn.ReadJSON(&event); err != nil {
			return "", err
		}
		switch event.Type {
		case "error":
			return "Realtime session rejected; check credential, model and voice", errors.New("error event")
		case "session.updated":
			if sentUpdate {
				return "session.updated received", nil
			}
		case "session.created":
			if sentUpdate {
				continue
			}
			model := strings.ToLower(u.Query().Get("model"))
			session := map[string]any{}
			if strings.HasPrefix(model, "gpt-realtime") || model == "" && u.Hostname() == "api.openai.com" {
				session["type"] = "realtime"
				if voice != "" {
					session["audio"] = map[string]any{"output": map[string]string{"voice": voice}}
				}
			} else {
				session["modalities"] = []string{"text", "audio"}
				if voice != "" {
					session["voice"] = voice
				}
			}
			if err := conn.WriteJSON(map[string]any{"type": "session.update", "session": session}); err != nil {
				return "", err
			}
			sentUpdate = true
		}
	}
}
