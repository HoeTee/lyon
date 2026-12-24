package gateway_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAudioTranscriptionsAndSpeech_EncryptedProviderAndEnv(t *testing.T) {
	t.Setenv("ALLOW_PRIVATE_LLM_ENDPOINTS", "true")

	var gotAuthSTT, gotModelSTT, gotAuthTTS, gotModelTTS, gotVoiceTTS, gotInputTTS string
	mockOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/audio/transcriptions":
			gotAuthSTT = r.Header.Get("Authorization")
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			gotModelSTT = r.FormValue("model")
			f, _, err := r.FormFile("file")
			if err != nil {
				http.Error(w, "missing file", http.StatusBadRequest)
				return
			}
			defer f.Close()
			b, _ := io.ReadAll(f)
			if len(b) == 0 {
				http.Error(w, "empty file", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"hello from chatgpt audio"}`))
		case "/v1/audio/speech":
			gotAuthTTS = r.Header.Get("Authorization")
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			gotModelTTS, _ = req["model"].(string)
			gotVoiceTTS, _ = req["voice"].(string)
			gotInputTTS, _ = req["input"].(string)
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte("FAKE_MP3_BYTES"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockOpenAI.Close()

	srv, _, _, _, _ := newWebPrereqTestServer(t, "", nil)

	// 1. Register a real user and get bearer token
	regResp, err := http.Post(srv.URL+"/v1/auth/register", "application/json",
		strings.NewReader(`{"username":"voicetester","password":"StrongPassword123!"}`))
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	defer regResp.Body.Close()
	if regResp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(regResp.Body)
		t.Fatalf("register status=%d body=%s", regResp.StatusCode, string(b))
	}
	var regBody struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(regResp.Body).Decode(&regBody)
	if regBody.Token == "" {
		t.Fatalf("expected bearer token")
	}

	// 2. Without configured provider or env key -> 503 UNAVAILABLE
	noProvReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/audio/speech",
		strings.NewReader(`{"input":"hello"}`))
	noProvReq.Header.Set("Authorization", "Bearer "+regBody.Token)
	noProvReq.Header.Set("Content-Type", "application/json")
	noProvResp, err := http.DefaultClient.Do(noProvReq)
	if err != nil {
		t.Fatalf("no-provider speech req: %v", err)
	}
	noProvResp.Body.Close()
	if noProvResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 without audio provider, got %d", noProvResp.StatusCode)
	}

	// 3. Register an encrypted OpenAI provider via POST /v1/providers (zero plaintext keys stored in client)
	provPayload, _ := json.Marshal(map[string]any{
		"name":      "OpenAI ChatGPT",
		"preset":    "openai",
		"base_url":  mockOpenAI.URL + "/v1",
		"api_key":   "sk-test-encrypted-chatgpt-key",
		"model_ids": []string{"gpt-4o-mini"},
	})
	provReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/providers", bytes.NewReader(provPayload))
	provReq.Header.Set("Authorization", "Bearer "+regBody.Token)
	provReq.Header.Set("Content-Type", "application/json")
	provResp, err := http.DefaultClient.Do(provReq)
	if err != nil {
		t.Fatalf("upsert provider: %v", err)
	}
	provRaw, _ := io.ReadAll(provResp.Body)
	provResp.Body.Close()
	if provResp.StatusCode != http.StatusCreated {
		t.Fatalf("upsert provider status=%d body=%s", provResp.StatusCode, string(provRaw))
	}

	// 4. Test POST /v1/audio/transcriptions (STT) using decrypted user OpenAI key
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "clip.webm")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	_, _ = part.Write([]byte("WEBM_AUDIO_DATA"))
	_ = mw.WriteField("model", "gpt-4o-mini-transcribe")
	_ = mw.Close()

	sttReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/audio/transcriptions", &body)
	sttReq.Header.Set("Authorization", "Bearer "+regBody.Token)
	sttReq.Header.Set("Content-Type", mw.FormDataContentType())
	sttResp, err := http.DefaultClient.Do(sttReq)
	if err != nil {
		t.Fatalf("transcriptions request: %v", err)
	}
	defer sttResp.Body.Close()
	if sttResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(sttResp.Body)
		t.Fatalf("transcriptions status=%d body=%s", sttResp.StatusCode, string(raw))
	}
	var sttOut struct {
		Text     string `json:"text"`
		Model    string `json:"model"`
		Provider string `json:"provider"`
	}
	if err := json.NewDecoder(sttResp.Body).Decode(&sttOut); err != nil {
		t.Fatalf("decode stt output: %v", err)
	}
	if sttOut.Text != "hello from chatgpt audio" || sttOut.Model != "gpt-4o-mini-transcribe" || sttOut.Provider != "OpenAI ChatGPT" {
		t.Fatalf("unexpected stt response: %+v", sttOut)
	}
	if gotAuthSTT != "Bearer sk-test-encrypted-chatgpt-key" || gotModelSTT != "gpt-4o-mini-transcribe" {
		t.Fatalf("upstream stt mismatch: auth=%q model=%q", gotAuthSTT, gotModelSTT)
	}

	// 5. Test POST /v1/audio/speech (TTS) using decrypted user OpenAI key
	ttsReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/audio/speech",
		strings.NewReader(`{"input":"Testing ChatGPT TTS","model":"gpt-4o-mini-tts","voice":"coral","response_format":"mp3"}`))
	ttsReq.Header.Set("Authorization", "Bearer "+regBody.Token)
	ttsReq.Header.Set("Content-Type", "application/json")
	ttsResp, err := http.DefaultClient.Do(ttsReq)
	if err != nil {
		t.Fatalf("speech request: %v", err)
	}
	defer ttsResp.Body.Close()
	if ttsResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(ttsResp.Body)
		t.Fatalf("speech status=%d body=%s", ttsResp.StatusCode, string(raw))
	}
	audioData, _ := io.ReadAll(ttsResp.Body)
	if string(audioData) != "FAKE_MP3_BYTES" {
		t.Fatalf("unexpected tts audio bytes: %q", string(audioData))
	}
	if gotAuthTTS != "Bearer sk-test-encrypted-chatgpt-key" || gotModelTTS != "gpt-4o-mini-tts" || gotVoiceTTS != "coral" || gotInputTTS != "Testing ChatGPT TTS" {
		t.Fatalf("upstream tts mismatch: auth=%q model=%q voice=%q input=%q", gotAuthTTS, gotModelTTS, gotVoiceTTS, gotInputTTS)
	}
}
