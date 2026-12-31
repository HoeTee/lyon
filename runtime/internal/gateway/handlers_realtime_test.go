package gateway

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func (f *speechFixture) addRealtime(endpoint, key string, def, enabled bool, status int) string {
	f.t.Helper()
	body := fmt.Sprintf(`{"name":"phone","protocol":"realtime_ws","base_url":%q,"api_key":%q,"realtime_model":"voice-live","voice":"nova","is_default":%t,"enabled":%t}`, endpoint, key, def, enabled)
	raw := f.request("POST", speechProvidersPath, body, status)
	if bytes.Contains(raw, []byte(key)) {
		f.t.Fatal("provider secret exposed")
	}
	if status != 201 {
		return ""
	}
	var p speechProvider
	if json.Unmarshal(raw, &p) != nil || !p.HasSecret || p.ID == "" {
		f.t.Fatal("invalid provider metadata")
	}
	return p.ID
}

func TestRealtimeProviderSelection(t *testing.T) {
	f := newSpeechFixture(t)
	key := rand.Text()
	t.Setenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS", "false")
	f.addRealtime("wss://127.0.0.1/", key, false, true, 400)
	f.addRealtime("ws://127.0.0.1/", key, false, true, 400)
	t.Setenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS", "true")
	f.addRealtime("ws://127.0.0.1/?token=invalid", key, false, true, 400)
	first := f.addRealtime("ws://127.0.0.1/?model=existing", key, false, true, 201)
	for query, want := range map[string]string{"": "", "?model=override": "", "?provider_id=" + first + "&model=override": "override"} {
		var out struct{ Realtime realtimeCapability }
		raw := f.request("GET", "/v1/speech/capabilities"+query, "", 200)
		if json.Unmarshal(raw, &out) != nil || out.Realtime.Ready != (want != "") || out.Realtime.Model != want {
			t.Errorf("%s: unexpected selection %+v", query, out.Realtime)
		}
	}
	def := f.addRealtime("ws://127.0.0.1/", key, true, true, 201)
	disabled := f.addRealtime("ws://127.0.0.1/", key, false, false, 201)
	for _, path := range []string{speechModelsPath, "/v1/speech/capabilities"} {
		for query, want := range map[string]string{"": def, first: first, disabled: "", "missing": ""} {
			var out struct{ Realtime realtimeCapability }
			raw := f.request("GET", path+"?provider_id="+query, "", 200)
			if json.Unmarshal(raw, &out) != nil || bytes.Contains(raw, []byte(key)) {
				t.Fatal("invalid capabilities")
			}
			rt := out.Realtime
			if rt.Ready != (want != "") || rt.ProviderID != want || rt.WSPath != realtimePath || (rt.Ready && (rt.Voice != "nova" || rt.ProviderName != "phone" || rt.Model != "voice-live")) {
				t.Fatalf("wrong capability: %+v", rt)
			}
		}
	}
	for preset, config := range realtimePresets {
		raw := f.request("POST", speechProvidersPath, fmt.Sprintf(`{"name":"test","preset":%q,"protocol":"realtime_ws","api_key":%q}`, preset, key), 201)
		var p speechProvider
		if json.Unmarshal(raw, &p) != nil || p.BaseURL != config.url || p.RealtimeModel != config.model {
			t.Fatal(preset)
		}
	}
	t.Setenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS", "false")
	if rt, _, _ := f.server.resolveRealtime(t.Context(), f.user, url.Values{"provider_id": {first}}); rt.Ready {
		t.Fatal("private endpoint not rechecked")
	}
}

func TestRealtimeBridge(t *testing.T) {
	f := newSpeechFixture(t)
	t.Setenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS", "true")
	t.Setenv("PUBLIC_BASE_URL", "")
	key := rand.Text()
	closed := make(chan error, 1)
	frames := []struct {
		kind    int
		in, out string
	}{
		{websocket.TextMessage, `{"type":"session.update"}`, `{"type":"session.updated"}`},
		{websocket.TextMessage, `{"type":"input_audio_buffer.append","audio":"AA=="}`, `{"type":"response.audio.delta","delta":"AQ=="}`},
		{websocket.BinaryMessage, "\x00\x01", "\xff\x00"},
		{websocket.TextMessage, `{"type":"response.create"}`, `{"type":"response.done"}`},
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key || r.URL.RawQuery != "model=qwen3.8-omni-flash-realtime" || r.Header.Get("OpenAI-Beta") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Sec-WebSocket-Protocol") != "" {
			t.Error("incorrect upstream authentication or model")
		}
		var upgrader websocket.Upgrader
		c, err := upgrader.Upgrade(w, r, http.Header{"X-Private": {key}})
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		for _, frame := range frames {
			kind, data, err := c.ReadMessage()
			if err != nil || kind != frame.kind || string(data) != frame.in {
				t.Error("invalid client frame")
				return
			}
			if err := c.WriteMessage(kind, []byte(frame.out)); err != nil {
				t.Error(err)
				return
			}
		}
		_, _, err = c.ReadMessage()
		closed <- err
	}))
	defer up.Close()
	id := f.addRealtime("ws"+strings.TrimPrefix(up.URL, "http")+"?model=stale", key, false, true, 201)
	f.request("PATCH", speechProvidersPath+"/"+id, `{"preset":"custom","realtime_model":"qwen3.8-omni-flash-realtime","api_key":""}`, 200)
	finished := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.handler.ServeHTTP(w, r)
		if r.Header.Get("Origin") == "" && r.Header.Get("Cookie") != "" {
			finished <- struct{}{}
		}
	}))
	defer srv.Close()
	endpoint := "ws" + strings.TrimPrefix(srv.URL, "http") + realtimePath + "?provider_id=" + id
	for status, h := range map[int]http.Header{401: {}, 403: {"Authorization": {"Bearer " + f.user}, "Origin": {"https://other.invalid"}}, 503: {"Authorization": {"Bearer " + rand.Text()}}} {
		c, resp, err := websocket.DefaultDialer.Dial(endpoint, h)
		if err == nil {
			c.Close()
			t.Fatal("unexpected upgrade")
		}
		if resp == nil || resp.StatusCode != status {
			t.Fatalf("expected %d: %v", status, err)
		}
		resp.Body.Close()
	}
	for _, headers := range []http.Header{{"Authorization": {"Bearer " + f.user}, "Origin": {srv.URL}}, {"Sec-Websocket-Protocol": {"bearer, " + f.user}}, {"Cookie": {sessionCookieName + "=" + f.user}}} {
		c, resp, err := websocket.DefaultDialer.Dial(endpoint, headers)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(fmt.Sprint(resp.Header), key) || strings.Contains(fmt.Sprint(resp.Header), f.user) {
			t.Fatal("credentials in upgrade")
		}
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		for _, frame := range frames {
			if err := c.WriteMessage(frame.kind, []byte(frame.in)); err != nil {
				t.Fatal(err)
			}
			kind, data, err := c.ReadMessage()
			if err != nil || kind != frame.kind || string(data) != frame.out {
				t.Fatal("incorrect upstream frame", err)
			}
		}
		if err := c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(1000, ""), time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-closed:
			if !websocket.IsCloseError(err, 1000) {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("upstream still connected")
		}
		c.Close()
	}
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not return")
	}
}

func TestRealtimeRelayReadDeadline(t *testing.T) {
	oldRead, oldPing := realtimeReadTimeout, realtimePingInterval
	realtimeReadTimeout, realtimePingInterval = 160*time.Millisecond, 40*time.Millisecond
	defer func() { realtimeReadTimeout, realtimePingInterval = oldRead, oldPing }()

	accepted := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var upgrader websocket.Upgrader
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		accepted <- c
	}))
	defer srv.Close()
	pair := func() (*websocket.Conn, *websocket.Conn) {
		t.Helper()
		c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		return c, <-accepted
	}
	client, relayClient := pair()
	relayUp, upstream := pair()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		relayRealtime(t.Context(), relayClient, relayUp, []byte(rand.Text()))
	}()
	defer func() {
		client.Close()
		upstream.Close()
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
			t.Error("relay did not return")
		}
	}()

	// Neither side answers pings. The client sends only pings, upstream only data.
	client.SetPingHandler(func(string) error { return nil })
	upstream.SetPingHandler(func(string) error { return nil })
	gotPong := false
	client.SetPongHandler(func(data string) error {
		gotPong = data == "probe"
		return nil
	})
	deadline := time.Now().Add(3 * time.Second)
	_ = upstream.SetReadDeadline(deadline)
	_ = client.SetReadDeadline(deadline)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	start := time.Now()
	for time.Since(start) < 3*realtimeReadTimeout {
		<-tick.C
		if err := client.WriteControl(websocket.PingMessage, []byte("probe"), deadline); err != nil {
			t.Fatal(err)
		}
		if err := upstream.WriteMessage(websocket.BinaryMessage, []byte{1}); err != nil {
			t.Fatal(err)
		}
		kind, data, err := client.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage || !bytes.Equal(data, []byte{1}) {
			t.Fatalf("active stream interrupted: %v", err)
		}
	}
	if !gotPong {
		t.Fatal("relay did not echo the ping payload")
	}
	// Resume automatic client pongs so only upstream is silent.
	client.SetPingHandler(nil)
	last := time.Now()
	for _, c := range []*websocket.Conn{client, upstream} {
		_, _, err := c.ReadMessage()
		if !websocket.IsCloseError(err, websocket.CloseGoingAway) {
			t.Fatalf("expected idle close: %v", err)
		}
	}
	if time.Since(last) < realtimeReadTimeout/2 {
		t.Fatal("relay closed before upstream went idle")
	}
}

func TestRealtimeUpstreamCloseAndLimits(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
	}{{"close", 4001}, {"oversize", 1009}, {"reflected credential", 1001}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSpeechFixture(t)
			t.Setenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS", "true")
			key := rand.Text()
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var upgrader websocket.Upgrader
				c, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer c.Close()
				switch tc.name {
				case "close":
					_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(tc.code, key), time.Now().Add(time.Second))
				case "oversize":
					_ = c.WriteMessage(websocket.BinaryMessage, make([]byte, (2<<20)+1))
				default:
					_ = c.WriteJSON(map[string]string{"error": key})
				}
			}))
			defer up.Close()
			f.addRealtime("ws"+strings.TrimPrefix(up.URL, "http"), key, true, true, 201)
			srv := httptest.NewServer(f.handler)
			defer srv.Close()
			c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+realtimePath, http.Header{"Authorization": {"Bearer " + f.user}})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			_, _, err = c.ReadMessage()
			if !websocket.IsCloseError(err, tc.code) || strings.Contains(err.Error(), key) {
				t.Fatal("unexpected close or credential disclosure")
			}
		})
	}
}

func TestRealtimeUpstreamFailure(t *testing.T) {
	f := newSpeechFixture(t)
	t.Setenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS", "true")
	key := rand.Text()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, key, 401) }))
	defer up.Close()
	f.addRealtime("ws"+strings.TrimPrefix(up.URL, "http"), key, true, true, 201)
	srv := httptest.NewServer(f.handler)
	defer srv.Close()
	_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+realtimePath, http.Header{"Authorization": {"Bearer " + f.user}})
	if err == nil || resp == nil || resp.StatusCode != 502 {
		t.Fatal("expected gateway error")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if bytes.Contains(raw, []byte(key)) {
		t.Fatal("upstream error leaked")
	}
}

func TestPatchCustomRealtime(t *testing.T) {
	f := newSpeechFixture(t)
	t.Setenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS", "true")
	key := rand.Text()
	f.addRealtime("wss://example.org/one", key, true, true, 201)
	id := f.addRealtime("wss://llm-dz86nh60blqtpysi.cn-beijing.maas.aliyuncs.com/two", key, false, true, 201)
	path := speechProvidersPath + "/" + id
	before, _ := f.server.speechProviders(f.user)
	const base = "wss://llm-dz86nh60blqtpysi.cn-beijing.maas.aliyuncs.com/api-ws/v1/realtime"
	const model = "qwen3.8-omni-flash-realtime"
	raw := f.request("PATCH", path, fmt.Sprintf(`{"name":"MaaS","base_url":%q,"preset":"custom","realtime_model":%q,"voice":"test","api_key":"","is_default":true}`, base, model), 200)
	after, _ := f.server.speechProviders(f.user)
	if after[0].Default || !after[1].Default || after[1].SecretEnc != before[1].SecretEnc || !after[1].CreatedAt.Equal(before[1].CreatedAt) || bytes.Contains(raw, []byte(key)) || bytes.Contains(raw, []byte("secret_enc")) {
		t.Fatal("invalid provider update")
	}
	rt, u, got := f.server.resolveRealtime(t.Context(), f.user, nil)
	if !rt.Ready || rt.ProviderID != id || rt.ProviderName != "MaaS" || rt.Voice != "test" || u.String() != base+"?model="+model || got != key {
		t.Fatal("incorrect custom realtime selection")
	}
	rotated := rand.Text()
	raw = f.request("PATCH", path, fmt.Sprintf(`{"base_url":"wss://example.org/new","preset":"","api_key":%q}`, rotated), 200)
	_, _, got = f.server.resolveRealtime(t.Context(), f.user, nil)
	if got != rotated || bytes.Contains(raw, []byte(rotated)) {
		t.Fatal("rotation failed")
	}
	for _, bad := range []string{`{"base_url":"https://example.org"}`, `{"protocol":"openai_compatible"}`, `{"base_url":"wss://example.org?other=1"}`, `{"realtime_model":"bad\nvalue"}`, `{"preset":"unknown"}`} {
		f.request("PATCH", path, bad, 400)
	}
	f.user = rand.Text()
	f.request("PATCH", path, `{"name":"other"}`, 404)
}

func TestSpeechPatchCredentialBoundary(t *testing.T) {
	f := newSpeechFixture(t)
	t.Setenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS", "true")
	f.user = "speech-admin"
	id := f.addRealtime("wss://example.org/one", rand.Text(), true, true, 201)
	path := speechProvidersPath + "/" + id
	before, _ := f.server.speechProviders(f.user)
	for _, patch := range []string{
		`{"base_url":"wss://other.example.org/one"}`,
		`{"base_url":"ws://example.org:443/one","api_key":"  "}`,
		`{"base_url":"wss://example.org:444/one","api_key":""}`,
		`{"base_url":"","preset":"qwen_realtime"}`,
	} {
		if !bytes.Contains(f.request("PATCH", path, patch, 400), []byte(`"INVALID"`)) {
			t.Fatal("expected INVALID")
		}
	}
	f.request("PATCH", path, `{"base_url":"wss://EXAMPLE.org:443/two","api_key":" "}`, 200)
	after, _ := f.server.speechProviders(f.user)
	if after[0].SecretEnc != before[0].SecretEnc {
		t.Fatal("same-origin patch lost credential")
	}
	f.request("PATCH", path, fmt.Sprintf(`{"protocol":"openai_compatible","base_url":"https://example.org","api_key":%q}`, rand.Text()), 200)
	f.request("PATCH", path, `{"protocol":"cliproxy_relay"}`, 400)
	f.request("PATCH", path, `{"protocol":"volcengine_doubao","access_token":" "}`, 400)
	f.request("PATCH", path, fmt.Sprintf(`{"protocol":"volcengine_doubao","access_token":%q}`, rand.Text()), 200)
}
