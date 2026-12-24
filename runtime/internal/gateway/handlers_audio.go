package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/netguard"
	"github.com/king-ly01/lyon-core/internal/seams"
)

const (
	maxAudioUploadBytes = 25 << 20 // 25 MiB (OpenAI Whisper/Transcribe limit)
	maxSpeechInputChars = 4096
)

type resolvedAudioProvider struct {
	BaseURL string
	APIKey  string
	Label   string
}

func (s *PublicServer) resolveAudioProvider(ctx context.Context, p seams.Principal, requestedProviderID string) (resolvedAudioProvider, error) {
	reqID := strings.TrimSpace(requestedProviderID)
	if ps, ok := s.platformStore(); ok && ps != nil {
		providers, err := ps.ListLLMProviders(ctx, p.UserID, true)
		if err == nil && len(providers) > 0 {
			pick := func(candidates []seams.LLMProvider) (resolvedAudioProvider, bool) {
				for _, cand := range candidates {
					if !cand.Enabled || strings.TrimSpace(cand.BaseURL) == "" {
						continue
					}
					apiKey := ""
					if strings.TrimSpace(cand.APIKeyEnc) != "" && s.secretBox != nil {
						if pt, derr := s.secretBox.Decrypt(cand.APIKeyEnc); derr == nil {
							apiKey = strings.TrimSpace(pt)
						}
					}
					if apiKey == "" {
						continue
					}
					return resolvedAudioProvider{
						BaseURL: strings.TrimRight(strings.TrimSpace(cand.BaseURL), "/"),
						APIKey:  apiKey,
						Label:   cmp.Or(cand.Name, cand.Slug, cand.ProviderID),
					}, true
				}
				return resolvedAudioProvider{}, false
			}

			if reqID != "" {
				var exact []seams.LLMProvider
				for _, cand := range providers {
					if cand.ProviderID == reqID || cand.Slug == reqID {
						exact = append(exact, cand)
					}
				}
				if got, ok := pick(exact); ok {
					return got, nil
				}
			}

			// Prefer explicit OpenAI / ChatGPT provider
			var openaiFirst []seams.LLMProvider
			var others []seams.LLMProvider
			for _, cand := range providers {
				lowerURL := strings.ToLower(cand.BaseURL)
				if strings.EqualFold(cand.Preset, "openai") ||
					strings.Contains(lowerURL, "api.openai.com") ||
					strings.Contains(strings.ToLower(cand.Name), "openai") ||
					strings.Contains(strings.ToLower(cand.Name), "chatgpt") {
					openaiFirst = append(openaiFirst, cand)
				} else {
					others = append(others, cand)
				}
			}
			if got, ok := pick(openaiFirst); ok {
				return got, nil
			}
			if envKey := cmp.Or(strings.TrimSpace(os.Getenv("OPENAI_AUDIO_API_KEY")), strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))); envKey != "" {
				base := strings.TrimRight(cmp.Or(
					strings.TrimSpace(os.Getenv("OPENAI_AUDIO_BASE_URL")),
					strings.TrimSpace(os.Getenv("OPENAI_BASE_URL")),
					"https://api.openai.com/v1",
				), "/")
				return resolvedAudioProvider{BaseURL: base, APIKey: envKey, Label: "openai-env"}, nil
			}
			if got, ok := pick(others); ok {
				return got, nil
			}
		}
	}

	if envKey := cmp.Or(strings.TrimSpace(os.Getenv("OPENAI_AUDIO_API_KEY")), strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))); envKey != "" {
		base := strings.TrimRight(cmp.Or(
			strings.TrimSpace(os.Getenv("OPENAI_AUDIO_BASE_URL")),
			strings.TrimSpace(os.Getenv("OPENAI_BASE_URL")),
			"https://api.openai.com/v1",
		), "/")
		return resolvedAudioProvider{BaseURL: base, APIKey: envKey, Label: "openai-env"}, nil
	}

	return resolvedAudioProvider{}, fmt.Errorf("no OpenAI / ChatGPT audio provider configured; add an OpenAI provider in Settings -> Models & Providers")
}

func newAudioHTTPClient(isAdmin bool) *http.Client {
	if allowPrivateLLMEndpoints(isAdmin) {
		return &http.Client{Timeout: 60 * time.Second}
	}
	return netguard.NewSSRFProtectedClient(60*time.Second, nil)
}

// POST /v1/audio/transcriptions — Speech-to-Text backed by server-managed OpenAI / ChatGPT audio models.
func (s *PublicServer) handleAudioTranscriptions(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxAudioUploadBytes+64<<10)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", "multipart form with audio file is required")
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", "audio file field 'file' is required")
		return
	}
	defer file.Close()

	audioBytes, err := io.ReadAll(io.LimitReader(file, maxAudioUploadBytes+1))
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", "failed to read audio file")
		return
	}
	if len(audioBytes) == 0 {
		writeError(w, r, http.StatusBadRequest, "INVALID", "audio file is empty")
		return
	}
	if len(audioBytes) > maxAudioUploadBytes {
		writeError(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "audio file exceeds 25 MiB limit")
		return
	}

	modelName := cmp.Or(strings.TrimSpace(r.FormValue("model")), "gpt-4o-mini-transcribe")
	language := strings.TrimSpace(r.FormValue("language"))
	providerID := strings.TrimSpace(r.FormValue("provider_id"))

	prov, err := s.resolveAudioProvider(r.Context(), p, providerID)
	if err != nil {
		writeError(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", err.Error())
		return
	}
	if err := validateProviderBaseURL(r.Context(), prov.BaseURL, isAdminPrincipal(p)); err != nil {
		mapError(w, r, err)
		return
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	filename := "recording.webm"
	if header != nil && strings.TrimSpace(header.Filename) != "" {
		filename = filepath.Base(header.Filename)
	}
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "failed to build upstream audio payload")
		return
	}
	if _, err := part.Write(audioBytes); err != nil {
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "failed to write audio bytes")
		return
	}
	_ = mw.WriteField("model", modelName)
	if language != "" {
		_ = mw.WriteField("language", language)
	}
	if err := mw.Close(); err != nil {
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "failed to finalize audio payload")
		return
	}

	upURL := prov.BaseURL + "/audio/transcriptions"
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upURL, &body)
	if err != nil {
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", "invalid upstream audio URL")
		return
	}
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	if prov.APIKey != "" {
		upReq.Header.Set("Authorization", "Bearer "+prov.APIKey)
	}

	resp, err := newAudioHTTPClient(isAdminPrincipal(p)).Do(upReq)
	if err != nil {
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", "audio transcription upstream unreachable: "+err.Error())
		return
	}
	defer resp.Body.Close()

	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode >= 400 {
		msg := strings.TrimSpace(string(rawResp))
		if len(msg) > 400 {
			msg = msg[:400]
		}
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", cmp.Or(msg, fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode)))
		return
	}

	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		parsed.Text = strings.TrimSpace(string(rawResp))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"text":     strings.TrimSpace(parsed.Text),
		"model":    modelName,
		"provider": prov.Label,
	})
}

// POST /v1/audio/speech — Text-to-Speech backed by server-managed OpenAI / ChatGPT TTS models.
func (s *PublicServer) handleAudioSpeech(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}

	var req struct {
		Input          string `json:"input"`
		Model          string `json:"model"`
		Voice          string `json:"voice"`
		ResponseFormat string `json:"response_format"`
		ProviderID     string `json:"provider_id"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	req.Input = strings.TrimSpace(req.Input)
	if req.Input == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "input text is required")
		return
	}
	if len([]rune(req.Input)) > maxSpeechInputChars {
		runes := []rune(req.Input)
		req.Input = string(runes[:maxSpeechInputChars])
	}

	modelName := cmp.Or(strings.TrimSpace(req.Model), "gpt-4o-mini-tts")
	voice := cmp.Or(strings.TrimSpace(req.Voice), "alloy")
	format := strings.ToLower(cmp.Or(strings.TrimSpace(req.ResponseFormat), "mp3"))
	switch format {
	case "mp3", "opus", "wav":
	default:
		format = "mp3"
	}

	prov, err := s.resolveAudioProvider(r.Context(), p, req.ProviderID)
	if err != nil {
		writeError(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", err.Error())
		return
	}
	if err := validateProviderBaseURL(r.Context(), prov.BaseURL, isAdminPrincipal(p)); err != nil {
		mapError(w, r, err)
		return
	}

	payload, _ := json.Marshal(map[string]any{
		"model":           modelName,
		"voice":           voice,
		"input":           req.Input,
		"response_format": format,
	})

	upURL := prov.BaseURL + "/audio/speech"
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upURL, bytes.NewReader(payload))
	if err != nil {
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", "invalid upstream speech URL")
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	if prov.APIKey != "" {
		upReq.Header.Set("Authorization", "Bearer "+prov.APIKey)
	}

	resp, err := newAudioHTTPClient(isAdminPrincipal(p)).Do(upReq)
	if err != nil {
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", "speech synthesis upstream unreachable: "+err.Error())
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		msg := strings.TrimSpace(string(rawErr))
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", cmp.Or(msg, fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode)))
		return
	}

	contentType := "audio/mpeg"
	if format == "opus" {
		contentType = "audio/ogg"
	} else if format == "wav" {
		contentType = "audio/wav"
	}
	if ct := strings.TrimSpace(resp.Header.Get("Content-Type")); ct != "" && strings.HasPrefix(ct, "audio/") {
		contentType = ct
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 20<<20))
}
