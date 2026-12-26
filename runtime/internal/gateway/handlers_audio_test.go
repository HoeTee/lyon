package gateway_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestAudioTranscriptionsAndSpeech_EncryptedProviderAndEnv(t *testing.T) {
	t.Setenv("LYON_SPEECH_MODELS_DIR", t.TempDir())
	t.Setenv("ALLOW_PRIVATE_LLM_ENDPOINTS", "true")
	t.Setenv("OPENAI_AUDIO_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	srv, _, _, _, _ := newWebPrereqTestServer(t, "", nil)
	var token string
	post := func(t *testing.T, path, contentType string, body io.Reader, status int) []byte {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", contentType)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("%s: got HTTP %d, want %d", path, resp.StatusCode, status)
		}
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	registration, _ := json.Marshal(map[string]string{"username": "voicetester", "password": rand.Text() + "Aa1!"})
	raw := post(t, "/v1/auth/register", "application/json", bytes.NewReader(registration), http.StatusCreated)
	var reg struct{ Token string }
	if json.Unmarshal(raw, &reg) != nil || reg.Token == "" {
		t.Fatal("missing registration token")
	}
	token = reg.Token

	const sttModel, ttsModel, voice = "doubao-asr", "doubao-tts", "zh_female_custom"
	for _, tc := range []struct {
		name, base, prefix, selection string
	}{
		{"unconfigured", "", "", "unavailable"},
		{"environment", "", "/v1", "env"},
		{"OpenAI ChatGPT", "/v1", "/v1", "implicit"},
		{"Volcengine", "/api/v3///", "/api/v3", "id"},
		{"relay", "", "/v1", "id"},
		{"relay-slashes", "///", "/v1", "slug"},
		{"relay-versioned", "/v1/", "/v1", "id"},
		{"keyless", "", "", "keyless"},
		{"missing", "", "", "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := rand.Text()
			if tc.selection == "keyless" {
				key = ""
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.prefix == "" || r.Header.Get("Authorization") != "Bearer "+key {
					t.Error("unexpected upstream request or credential")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				switch r.URL.Path {
				case tc.prefix + "/audio/transcriptions":
					f, _, err := r.FormFile("file")
					if err != nil {
						t.Error("missing audio file")
						return
					}
					defer f.Close()
					clip, _ := io.ReadAll(f)
					if string(clip) != "clip" || r.FormValue("model") != sttModel {
						t.Error("transcription payload mismatch")
					}
					io.WriteString(w, `{"text":"hello"}`)
				case tc.prefix + "/audio/speech":
					var req struct{ Model, Voice, Input string }
					if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != ttsModel || req.Voice != voice || req.Input != "hello" {
						t.Error("speech payload mismatch")
					}
					w.Header().Set("Content-Type", "audio/mpeg")
					io.WriteString(w, "audio")
				default:
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()

			var providerID string
			status := http.StatusOK
			label := tc.name
			switch tc.selection {
			case "unavailable":
				status = http.StatusServiceUnavailable
			case "env":
				t.Setenv("OPENAI_AUDIO_API_KEY", key)
				t.Setenv("OPENAI_AUDIO_BASE_URL", upstream.URL)
				label = "openai-env"
			case "missing":
				providerID = tc.name
				status = http.StatusServiceUnavailable
			default:
				payload, _ := json.Marshal(map[string]string{"name": tc.name, "preset": "custom", "base_url": upstream.URL + tc.base, "api_key": key})
				data := post(t, "/v1/providers", "application/json", bytes.NewReader(payload), http.StatusCreated)
				var saved struct {
					Provider struct {
						ID string `json:"provider_id"`
					}
				}
				if json.Unmarshal(data, &saved) != nil || saved.Provider.ID == "" {
					t.Fatal("missing provider ID")
				}
				providerID = saved.Provider.ID
				switch tc.selection {
				case "implicit":
					providerID = ""
				case "slug":
					providerID = tc.name
				case "keyless":
					status = http.StatusServiceUnavailable
				}
			}
			if providerID != "" {
				t.Setenv("OPENAI_AUDIO_API_KEY", rand.Text())
				t.Setenv("OPENAI_AUDIO_BASE_URL", upstream.URL+"/fallback")
			}
			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			part, err := mw.CreateFormFile("file", "clip.webm")
			if err != nil {
				t.Fatal(err)
			}
			io.WriteString(part, "clip")
			mw.WriteField("model", sttModel)
			mw.WriteField("provider_id", providerID)
			mw.Close()
			stt := post(t, "/v1/audio/transcriptions", mw.FormDataContentType(), &body, status)
			payload, _ := json.Marshal(map[string]string{"input": "hello", "model": ttsModel, "voice": voice, "provider_id": providerID})
			tts := post(t, "/v1/audio/speech", "application/json", bytes.NewReader(payload), status)
			if status == http.StatusServiceUnavailable {
				for _, data := range [][]byte{stt, tts} {
					var failure struct{ Code string }
					if json.Unmarshal(data, &failure) != nil || failure.Code != "UNAVAILABLE" {
						t.Error("expected UNAVAILABLE")
					}
				}
				return
			}
			var out struct{ Text, Model, Provider string }
			if json.Unmarshal(stt, &out) != nil || out.Text != "hello" || out.Model != sttModel || out.Provider != label {
				t.Error("unexpected transcription response")
			}
			if string(tts) != "audio" {
				t.Error("unexpected speech bytes")
			}
		})
	}
}

func TestDedicatedAudioRouting(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LYON_SPEECH_MODELS_DIR", dir)
	t.Setenv("LYON_LOCAL_SPEECH_URL", "")
	t.Setenv("ALLOW_PRIVATE_LLM_ENDPOINTS", "true")
	srv, _, _, _, _ := newWebPrereqTestServer(t, "", nil)
	var token string
	request := func(method, path, ct string, body []byte, status int) []byte {
		t.Helper()
		r, err := http.NewRequest(method, srv.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		r.Header.Set("Content-Type", ct)
		response, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			t.Fatalf("%s returned %d, want %d", path, response.StatusCode, status)
		}
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	post := func(path string, v any, status int) []byte {
		t.Helper()
		data, _ := json.Marshal(v)
		return request("POST", path, "application/json", data, status)
	}
	var registration struct{ Token string }
	if json.Unmarshal(post("/v1/auth/register", map[string]string{"username": "speechtester", "password": rand.Text() + "Aa1!"}, 201), &registration) != nil || registration.Token == "" {
		t.Fatal("registration failed")
	}
	token = registration.Token
	key := rand.Text()
	var relayAttempts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Error("expected POST")
		}
		switch r.URL.Path {
		case "/api/v3/auc/bigmodel/recognize/flash", "/api/v3/tts/unidirectional":
			if r.Header.Get("X-Api-Key") != key || r.Header.Get("X-Api-App-Key") != "app" || uuid.Validate(r.Header.Get("X-Api-Request-Id")) != nil {
				t.Error("bad Doubao headers")
			}
			if r.URL.Path == "/api/v3/tts/unidirectional" {
				if r.Header.Get("X-Api-Resource-Id") != "volc.service_type.10029" {
					t.Error("bad TTS resource")
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"code":0,"data":"YXVkaW8="}{"code":20000000}`)
				return
			}
			var payload struct {
				User    struct{ UID string }
				Audio   struct{ Data string }
				Request struct {
					Model string `json:"model_name"`
				}
			}
			if r.Header.Get("X-Api-Resource-Id") != "volc.bigasr.auc_turbo" || json.NewDecoder(r.Body).Decode(&payload) != nil || payload.User.UID != "lyon" || payload.Audio.Data != base64.StdEncoding.EncodeToString([]byte("clip")) || payload.Request.Model != "bigmodel" {
				t.Error("bad flash ASR request")
			}
			io.WriteString(w, `{"result":{"text":"flash"}}`)
		case "/v1/audio/speech", "/v1/tts":
			var payload struct{ Model, Voice, Language string }
			if json.NewDecoder(r.Body).Decode(&payload) != nil {
				t.Error("invalid synthesis request")
			}
			if r.Header.Get("Authorization") == "" {
				if payload.Model != "kokoro-zh" || payload.Language != "zh" {
					t.Error("invalid local synthesis request")
				}
				w.Header().Set("Content-Type", "audio/mpeg")
				io.WriteString(w, "local")
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+key || payload.Model != "relay-model" || payload.Voice != "custom" {
				t.Error("invalid relay request")
			}
			if r.URL.Path == "/v1/audio/speech" {
				relayAttempts.Add(1)
				http.NotFound(w, r)
				return
			}
			if relayAttempts.Load() != 1 {
				t.Error("relay fallback order")
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			io.WriteString(w, "relay")
		case "/v1/audio/transcriptions":
			if r.FormValue("model") != "sensevoice-small" || r.FormValue("language") != "zh" || r.Header.Get("Authorization") != "" {
				t.Error("invalid local STT request")
			}
			io.WriteString(w, `{"text":"local"}`)
		default:
			t.Error("unexpected request")
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	create := func(config map[string]any) string {
		t.Helper()
		config["base_url"] = upstream.URL
		config["name"] = config["protocol"]
		var saved struct{ ID string }
		if json.Unmarshal(post("/v1/speech/providers", config, 201), &saved) != nil || saved.ID == "" {
			t.Fatal("provider creation failed")
		}
		return saved.ID
	}
	doubao := create(map[string]any{"protocol": "volcengine_doubao", "access_token": key, "app_id": "app", "is_default": true})
	relay := create(map[string]any{"protocol": "cliproxy_relay", "api_key": key, "tts_model": "relay-model", "voice": "custom"})
	transcribe := func(id, expected string) {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		file, _ := mw.CreateFormFile("file", "voice.wav")
		io.WriteString(file, "clip")
		mw.WriteField("speech_provider_id", id)
		mw.Close()
		var out struct{ Text string }
		if json.Unmarshal(request("POST", "/v1/audio/transcriptions", mw.FormDataContentType(), buf.Bytes(), 200), &out) != nil || out.Text != expected {
			t.Fatal("unexpected transcription")
		}
	}
	transcribe("", "flash")
	if string(post("/v1/audio/speech", map[string]string{"input": "hi", "provider_id": relay}, 200)) != "relay" {
		t.Fatal("missing relay audio")
	}
	if string(post("/v1/audio/speech", map[string]string{"input": "hi", "speech_provider_id": doubao}, 200)) != "audio" {
		t.Fatal("missing Doubao audio")
	}
	for id, file := range map[string]string{"sensevoice-small": "sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17.tar.bz2", "kokoro-zh": "kokoro-multi-lang-v1_1.tar.bz2"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("weights"), 0600); err != nil {
			t.Fatal(err)
		}
		request("PUT", "/v1/speech/models/"+id+"/activate", "application/json", []byte(`{"language":"zh"}`), 200)
	}
	if !bytes.Contains(post("/v1/audio/speech", map[string]string{"input": "hi", "mode": "local"}, 503), []byte("LYON_LOCAL_SPEECH_URL")) {
		t.Fatal("missing sidecar diagnostic")
	}
	t.Setenv("LYON_LOCAL_SPEECH_URL", upstream.URL)
	transcribe("", "local")
	transcribe(doubao, "flash")
	if string(post("/v1/audio/speech", map[string]string{"input": "hi"}, 200)) != "local" {
		t.Fatal("missing local audio")
	}
}
