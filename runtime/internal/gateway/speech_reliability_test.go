package gateway

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestSpeechSelectionIsolation(t *testing.T) {
	f, _ := waveFixture(t)
	store, _ := f.server.platformStore()
	for _, m := range speechCatalog {
		if err := os.WriteFile(f.server.speech.path(m), []byte("weights"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.CreateUser(t.Context(), seams.User{UserID: f.user, Username: "owner"}); err != nil {
		t.Fatal(err)
	}
	f.request("DELETE", speechModelsPath+"/whisper-large-v3-turbo", "", 204)
	f.request("PUT", speechModelsPath+"/sensevoice-small/activate", `{"language":"zh"}`, 200)
	owner := f.user
	f.user = rand.Text()
	if _, err := store.CreateUser(t.Context(), seams.User{UserID: f.user, Username: "second"}); err != nil {
		t.Fatal(err)
	}
	f.request("DELETE", speechModelsPath+"/sensevoice-small", "", 403)
	f.request("PUT", speechModelsPath+"/whisper-tiny/activate", `{"language":"ja"}`, 200)
	f.request("PUT", speechModelsPath+"/sensevoice-small/activate", `{"mode":"browser","language":"en"}`, 200)
	m := newSpeechModelManager()
	if a, b := m.stateFor(owner), m.stateFor(f.user); a.STT != "sensevoice-small" || a.Language != "zh" || b.STT != "whisper-tiny" || b.Language != "en" || m.stateFor("new").STT != "" {
		t.Fatal(a, b)
	}
}

func TestSpeechDualLegCapabilities(t *testing.T) {
	f, _ := waveFixture(t)
	t.Setenv("OPENAI_AUDIO_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	ps, _ := f.server.platformStore()
	key, _ := f.server.secretBox.Encrypt(rand.Text())
	for _, provider := range []seams.LLMProvider{{UserID: f.user, Name: "chat only", BaseURL: "https://example.org", Enabled: true, APIKeyEnc: key}, {UserID: "other", Preset: "openai", BaseURL: "https://api.openai.com", Enabled: true, APIKeyEnc: key}} {
		if _, err := ps.UpsertLLMProvider(t.Context(), provider); err != nil {
			t.Fatal(err)
		}
	}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			io.WriteString(w, `{"provider_device":"cpu","models":{"kokoro-zh":{"installed":true,"loadable":true,"execution_provider":"cpu","loaded_generation":"1"},"sensevoice-small":{"installed":true,"loadable":false}}}`)
		case "/v1/audio/voices":
			io.WriteString(w, `{"num_speakers":103,"voices":[{"id":"3","name":"zf_001","speaker_id":3}]}`)
		case "/v1/audio/speech":
			var payload map[string]string
			json.NewDecoder(r.Body).Decode(&payload)
			if payload["model"] != "kokoro-zh" || payload["voice"] != "" {
				t.Error(payload)
			}
			w.Header().Set("Content-Type", "audio/wav")
			io.WriteString(w, "RIFF")
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer host.Close()
	t.Setenv("LYON_LOCAL_SPEECH_URL", host.URL+"/v1")
	const caps = "/v1/speech/capabilities"
	type leg struct {
		Ready  bool
		Engine string `json:"effective_engine"`
		Voice  string `json:"default_voice"`
		Voices []speechVoice
	}
	type result struct {
		STT, TTS leg
		Models   []speechModel
	}
	got := waveDecode[result](t, f.request("GET", caps, "", 200))
	if got.STT.Ready || got.TTS.Engine != "local" || got.TTS.Voice != "3" || len(got.TTS.Voices) != 1 {
		t.Fatal(got)
	}
	f.request("POST", "/v1/audio/speech", `{"input":"hello","voice":"alloy","model":"gpt-4o-mini-tts"}`, 200)
	f.request("POST", speechProvidersPath, `{"name":"ASR","protocol":"volcengine_doubao","is_default":true,"access_token":"`+rand.Text()+`","asr_resource_id":"asr","tts_resource_id":"tts"}`, 201)
	got = waveDecode[result](t, f.request("GET", speechModelsPath, "", 200))
	if got.STT.Engine != "dedicated" || got.TTS.Engine != "local" || got.Models[3].SizeMB != 365 || got.Models[0].LocalReady {
		t.Fatal(got)
	}
	local := waveDecode[voiceCatalog](t, f.request("GET", "/v1/audio/voices?engine=local", "", 200))
	if local.Count != 103 {
		t.Fatal(local)
	}
	cloud := waveDecode[voiceCatalog](t, f.request("GET", "/v1/audio/voices?engine=dedicated", "", 200))
	if cloud.Default != doubaoVoice || cloud.Count < 2 {
		t.Fatal(cloud)
	}
}

func TestSpeechErrorsAndLanguage(t *testing.T) {
	f := newSpeechFixture(t)
	f.server.speech.selection = speechSelection{STT: "sensevoice-small", TTS: "kokoro-zh", Language: "zh"}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/audio/transcriptions" {
			lang := r.FormValue("language")
			if lang != "en" && r.Form.Has("language") {
				t.Error("unexpected language", lang)
			}
			if lang == "en" {
				io.WriteString(w, `{"text":"ok"}`)
			} else {
				http.Error(w, "<html>oops</html>", 200)
			}
			return
		}
		var req struct{ Input string }
		json.NewDecoder(r.Body).Decode(&req)
		switch req.Input {
		case "html":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<html>")
		case "empty":
			w.Header().Set("Content-Type", "audio/wav")
		default:
			var status int
			var code string
			fmt.Sscan(req.Input, &status, &code)
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"error":{"code":%q,"message":"private"}}`, code)
		}
	}))
	defer host.Close()
	t.Setenv("LYON_LOCAL_SPEECH_URL", host.URL)
	for code, status := range map[string]int{"INVALID_AUDIO": 400, "INVALID_VOICE": 400, "PAYLOAD_TOO_LARGE": 413, "EMPTY_AUDIO": 422, "MODEL_NOT_FOUND": 503, "SIDECAR_BUSY": 503} {
		data := f.request("POST", "/v1/audio/speech", fmt.Sprintf(`{"input":"%d %s"}`, status, code), status)
		if !bytes.Contains(data, []byte(code)) || bytes.Contains(data, []byte("private")) {
			t.Fatal(string(data))
		}
	}
	for _, input := range []string{"html", "empty"} {
		f.request("POST", "/v1/audio/speech", `{"input":"`+input+`"}`, 502)
	}
	for lang, status := range map[string]int{"en": 200, "auto": 502, "": 502} {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		file, _ := mw.CreateFormFile("file", "audio.wav")
		io.WriteString(file, "clip")
		mw.WriteField("language", lang)
		mw.Close()
		r := httptest.NewRequest("POST", "/v1/audio/transcriptions", &buf)
		r.Header.Set("Authorization", "Bearer "+f.user)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatal(w.Code)
		}
	}
}

func TestSpeechResourceIDs(t *testing.T) {
	cfg := speechConfig{ResourceID: "volc.bigasr.auc_turbo", ASRResourceID: "asr", TTSResourceID: "tts"}
	if cfg.resource(false) != "asr" || cfg.resource(true) != "tts" {
		t.Fatal("per-leg overrides ignored")
	}
	cfg.ASRResourceID = ""
	cfg.TTSResourceID = ""
	if cfg.resource(true) != "volc.service_type.10029" {
		t.Fatal("ASR sent to TTS")
	}
	cfg.ResourceID = "volc.service_type.10029"
	if cfg.resource(false) != "volc.bigasr.auc_turbo" {
		t.Fatal("TTS sent to ASR")
	}
}

func TestSpeechDedicatedDefaultsAndRelay(t *testing.T) {
	f := newSpeechFixture(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Voice, Model string }
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Voice != "saved" || req.Model != "custom-tts" {
			t.Error("implicit defaults overrode relay settings")
		}
		switch r.URL.Path {
		case "/v1/audio/speech":
			http.NotFound(w, r)
		case "/v1/tts":
			w.Header().Set("Content-Type", "audio/mpeg")
			io.WriteString(w, "ID3")
		default:
			t.Error("unexpected path")
		}
	}))
	defer upstream.Close()
	f.request("POST", speechProvidersPath, `{"name":"relay","protocol":"cliproxy_relay","base_url":"`+upstream.URL+`","api_key":"`+rand.Text()+`","is_default":true,"tts_model":"custom-tts","voice":"saved"}`, 201)
	for _, body := range []string{`{"input":"hi"}`, `{"input":"hi","model":"gpt-4o-mini-tts","voice":"alloy"}`} {
		if got := string(f.request("POST", "/v1/audio/speech", body, 200)); got != "ID3" {
			t.Fatal("relay audio lost")
		}
	}
}
