package gateway

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestSpeechProbeRealtime(t *testing.T) {
	t.Setenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS", "true")
	f := newSpeechFixture(t)
	key := rand.Text()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("wrong authorization")
		}
		model := r.URL.Query().Get("model")
		if model == "unauthorized" {
			http.Error(w, key, 401)
			return
		}
		if (model == "gpt-4o-realtime-preview") != (r.Header.Get("OpenAI-Beta") == "realtime=v1") {
			t.Error("unexpected beta header")
		}
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.Close()
		ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		ws.WriteJSON(map[string]string{"type": "session.created"})
		var msg struct {
			Type    string
			Session map[string]any
		}
		if ws.ReadJSON(&msg) != nil || msg.Type != "session.update" {
			t.Error("missing update")
			return
		}
		if model == "gpt-realtime" {
			if msg.Session["type"] != "realtime" || msg.Session["audio"] == nil {
				t.Error("missing GA settings")
			}
		} else if msg.Session["modalities"] == nil || msg.Session["voice"] != "nova" {
			t.Error("missing voice or modalities")
		}
		switch model {
		case "bad", "delayed-error", "duplicate-created":
			if model == "delayed-error" {
				time.Sleep(2500 * time.Millisecond)
			}
			if model == "duplicate-created" {
				ws.WriteJSON(map[string]string{"type": "session.created"})
			}
			ws.WriteJSON(map[string]string{"type": "error", "message": key})
		case "close":
			ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(1008, key))
			return
		default:
			ws.WriteJSON(map[string]string{"type": "session.updated"})
		}
		ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, _, err = ws.ReadMessage()
		if !websocket.IsCloseError(err, 1000) {
			t.Error("missing clean close")
		}
	}))
	defer up.Close()
	endpoint := "ws" + strings.TrimPrefix(up.URL, "http")
	const path = speechProvidersPath + "/test"
	for _, model := range []string{"qwen3.8-omni-flash-realtime", "glm-realtime", "gpt-realtime", "gpt-4o-realtime-preview", "unauthorized", "bad", "close", "duplicate-created", "delayed-error"} {
		body := fmt.Sprintf(`{"protocol":"realtime_ws","base_url":%q,"api_key":%q,"realtime_model":%q,"voice":"nova"}`, endpoint, key, model)
		raw := f.request("POST", path, body, 200)
		got := waveDecode[speechProbeResult](t, raw)
		rejected := model == "bad" || model == "duplicate-created" || model == "delayed-error"
		if rejected && got.Error != "Realtime session rejected; check credential, model and voice" {
			t.Errorf("expected sanitized rejection for %s", model)
		}
		ok := model != "unauthorized" && !rejected && model != "close"
		if strings.Contains(string(raw), key) || got.OK != ok || got.Model != model || got.Protocol != realtimeWS || got.LatencyMS < 0 || ok != (got.Error == "") || ok != (got.Detail != "") || model == "unauthorized" && !strings.Contains(got.Error, "401") {
			t.Errorf("bad probe outcome for %s", model)
		}
	}
	if list, err := f.server.speechProviders(f.user); err != nil || len(list) != 0 {
		t.Fatal("draft was saved")
	}
	id := f.addRealtime(endpoint, key, false, true, 201)
	saved := speechProvidersPath + "/" + id + "/test"
	for _, body := range []string{"", `{"realtime_model":"gpt-realtime"}`} {
		if !waveDecode[speechProbeResult](t, f.request("POST", saved, body, 200)).OK {
			t.Fatal("saved probe failed")
		}
	}
	f.request("POST", saved, `{"base_url":"ws://127.0.0.1:1/"}`, 400)
	fresh := rand.Text()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fresh {
			t.Error("stored credential sent to new origin")
		}
		w.WriteHeader(401)
	}))
	defer other.Close()
	override := fmt.Sprintf(`{"base_url":%q,"api_key":%q}`, "ws"+strings.TrimPrefix(other.URL, "http"), fresh)
	if got := waveDecode[speechProbeResult](t, f.request("POST", saved, override, 200)); got.OK || !strings.Contains(got.Error, "401") {
		t.Fatal("fresh credential override did not reach new origin")
	}
	if !waveDecode[speechProbeResult](t, f.request("POST", saved, "", 200)).OK {
		t.Fatal("probe persisted an override")
	}
	f.request("POST", saved, `{"protocol":"openai_compatible","base_url":"http://127.0.0.1/"}`, 400)
	f.user = rand.Text()
	f.request("POST", saved, "", 404)
}

func TestSpeechProbeValidation(t *testing.T) {
	f := newSpeechFixture(t)
	t.Setenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS", "false")
	const path = speechProvidersPath + "/test"
	key := rand.Text()
	for _, tc := range []struct {
		protocol, endpoint string
		status             int
	}{
		{realtimeWS, "wss://127.0.0.1", 403}, {"openai_compatible", "http://169.254.169.254", 403}, {realtimeWS, "wss://example.org/?token=x", 400}, {realtimeWS, "https://example.org", 400}, {cliRelay, "file:///test", 400}, {doubao, "https://example.org", 400}, {"unknown", "https://example.org", 400},
	} {
		f.request("POST", path, fmt.Sprintf(`{"protocol":%q,"base_url":%q,"api_key":%q}`, tc.protocol, tc.endpoint, key), tc.status)
	}
	f.request("POST", path, `{"protocol":"realtime_ws","base_url":"wss://example.org"}`, 400)
	f.server.auth = marketTestAuth{}
	f.user = "bot-tok"
	f.request("POST", path, "{}", 403)
	f.request("POST", speechProvidersPath+"/missing/test", "", 403)
}

func TestSpeechProbeHTTP(t *testing.T) {
	f := newSpeechFixture(t)
	t.Setenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS", "true")
	key := rand.Text()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/auc/bigmodel/recognize/flash" {
			if r.Method != "POST" || r.Header.Get("X-Api-Key") != key || r.Header.Get("X-Api-App-Key") != "app" || r.Header.Get("X-Api-Resource-Id") != "resource" {
				t.Error("incorrect Doubao probe")
			}
			return
		}
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("incorrect model request")
		}
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(204)
		case "/redirect/models":
			http.Redirect(w, r, "/unexpected", 302)
		case "/bad/models":
			http.Error(w, key, 403)
		default:
			t.Error("unexpected path")
		}
	}))
	defer up.Close()
	for _, tc := range []struct {
		protocol, path string
		ok             bool
	}{{cliRelay, "/v1", true}, {"openai_compatible", "/v1/", true}, {cliRelay, "/redirect", false}, {cliRelay, "/bad", false}, {doubao, "", true}} {
		body := fmt.Sprintf(`{"protocol":%q,"base_url":%q,"api_key":%q,"app_id":"app","asr_resource_id":"resource"}`, tc.protocol, up.URL+tc.path, key)
		raw := f.request("POST", speechProvidersPath+"/test", body, 200)
		if strings.Contains(string(raw), key) || waveDecode[speechProbeResult](t, raw).OK != tc.ok {
			t.Fatal("incorrect HTTP result")
		}
	}
}
