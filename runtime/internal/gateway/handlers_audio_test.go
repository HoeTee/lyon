package gateway_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAudioTranscriptionsAndSpeech_EncryptedProviderAndEnv(t *testing.T) {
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
