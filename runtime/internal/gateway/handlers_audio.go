package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/netguard"
	"github.com/king-ly01/lyon-core/internal/seams"
)

const (
	maxAudioUploadBytes = 25 << 20 // 25 MiB (OpenAI Whisper/Transcribe limit)
	maxSpeechInputChars = 4096
)

type resolvedAudioProvider struct {
	Config   speechConfig
	Local    bool
	Language string
	BaseURL  string
	APIKey   string
	Label    string
}

func (s *PublicServer) resolveLLMAudioProvider(ctx context.Context, p seams.Principal, requestedProviderID string) (resolvedAudioProvider, error) {
	reqID := strings.TrimSpace(requestedProviderID)
	var providers []seams.LLMProvider
	if ps, ok := s.platformStore(); ok && ps != nil {
		if listed, err := ps.ListLLMProviders(ctx, p.UserID, true); err == nil {
			providers = listed
		}
	}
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
		var matches []seams.LLMProvider
		for _, cand := range providers {
			if cand.ProviderID == reqID {
				matches = []seams.LLMProvider{cand}
				break
			}
			if cand.Slug == reqID {
				matches = append(matches, cand)
			}
		}
		if got, ok := pick(matches); ok {
			return got, nil
		}
		return resolvedAudioProvider{}, fmt.Errorf("requested audio provider unavailable")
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
	return resolvedAudioProvider{}, fmt.Errorf("no OpenAI / ChatGPT audio provider configured; add an OpenAI provider in Settings -> Models & Providers")
}

func audioEndpointURL(baseURL, suffix string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return ""
	}
	if strings.Trim(u.Path, "/") == "" {
		u.Path = "/v1"
	}
	return u.JoinPath(suffix).String()
}

type audioOptions struct {
	ProviderID       string `json:"provider_id"`
	SpeechProviderID string `json:"speech_provider_id"`
	Mode             string `json:"mode"`
	PreferLocal      bool   `json:"prefer_local"`
}

type localAudioError struct{ code, message string }

func (e localAudioError) Error() string { return e.message }

func audioUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	code := "UNAVAILABLE"
	if local, ok := err.(localAudioError); ok {
		code = local.code
	}
	writeError(w, r, 503, code, err.Error())
}

func (prov resolvedAudioProvider) upstreamError(w http.ResponseWriter, r *http.Request, message string) {
	code := "UPSTREAM_ERROR"
	if prov.Local {
		code = "LOCAL_SIDECAR_UNREACHABLE"
	}
	writeError(w, r, 502, code, message)
}

func (s *PublicServer) resolveAudioProvider(ctx context.Context, p seams.Principal, kind string, opt audioOptions) (resolvedAudioProvider, error) {
	id := cmp.Or(strings.TrimSpace(opt.SpeechProviderID), strings.TrimSpace(opt.ProviderID))
	explicitLocal := id == "local" || opt.Mode == "local"
	if explicitLocal || id == "" {
		base := localSpeechURL()
		if base != "" {
			m := s.speech
			m.mu.Lock()
			for _, item := range speechCatalog {
				if item.Kind == kind && m.snapshot(item).Active {
					language := m.selection.Language
					m.mu.Unlock()
					if language == "auto" {
						language = ""
					}
					return resolvedAudioProvider{Local: true, Language: language, Label: "local", BaseURL: base, Config: speechConfig{STTModel: item.ID, TTSModel: item.ID}}, nil
				}
			}
			m.mu.Unlock()
		}
		if explicitLocal {
			if base == "" {
				return resolvedAudioProvider{}, localAudioError{"LOCAL_SIDECAR_UNCONFIGURED", "configure LYON_LOCAL_SPEECH_URL"}
			}
			return resolvedAudioProvider{}, localAudioError{"LOCAL_MODEL_NOT_ACTIVE", fmt.Sprintf("download and activate a local %s model first", kind)}
		}
	}
	if id != "" || !opt.PreferLocal {
		providers, err := s.speechProviders(p.UserID)
		if err != nil {
			return resolvedAudioProvider{}, fmt.Errorf("speech provider store unavailable")
		}
		for _, provider := range providers {
			if provider.ID != id && !(id == "" && provider.Default) {
				continue
			}
			if s.secretBox == nil {
				return resolvedAudioProvider{}, fmt.Errorf("credential encryption unavailable")
			}
			key, err := s.secretBox.Decrypt(provider.SecretEnc)
			if err != nil || key == "" {
				return resolvedAudioProvider{}, fmt.Errorf("speech provider credential unavailable")
			}
			return resolvedAudioProvider{Config: provider.speechConfig, Label: provider.Name, BaseURL: provider.BaseURL, APIKey: key}, nil
		}
		if opt.SpeechProviderID != "" {
			return resolvedAudioProvider{}, fmt.Errorf("requested speech provider unavailable")
		}
	}
	return s.resolveLLMAudioProvider(ctx, p, id)
}

func (prov resolvedAudioProvider) post(ctx context.Context, admin bool, suffix, contentType string, body []byte) (*http.Response, error) {
	endpoint := audioEndpointURL(prov.BaseURL, suffix)
	if prov.Config.Protocol == doubao {
		endpoint = strings.TrimSuffix(prov.BaseURL, "/api/v3") + "/api/v3" + suffix
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	if prov.Config.Protocol == doubao {
		resource := "volc.bigasr.auc_turbo"
		if suffix == "/tts/unidirectional" {
			resource = "volc.service_type.10029"
		}
		req.Header.Set("X-Api-Key", prov.APIKey)
		req.Header.Set("X-Api-Resource-Id", cmp.Or(prov.Config.ResourceID, resource))
		req.Header.Set("X-Api-Request-Id", uuid.NewString())
		if prov.Config.AppID != "" {
			req.Header.Set("X-Api-App-Key", prov.Config.AppID)
		}
	} else if prov.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+prov.APIKey)
	}
	client := &http.Client{Timeout: 60 * time.Second}
	if !prov.Local && !allowPrivateLLMEndpoints(admin) {
		client = netguard.NewSSRFProtectedClient(60*time.Second, nil)
	}
	// Never forward credentials or recordings to a redirect destination.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client.Do(req)
}

// POST /v1/audio/transcriptions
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

	opt := audioOptions{ProviderID: r.FormValue("provider_id"), SpeechProviderID: r.FormValue("speech_provider_id"), Mode: r.FormValue("mode"), PreferLocal: r.FormValue("prefer_local") == "true"}
	prov, err := s.resolveAudioProvider(r.Context(), p, "stt", opt)
	if err != nil {
		audioUnavailable(w, r, err)
		return
	}
	if err := validateProviderBaseURL(r.Context(), prov.BaseURL, prov.Local || isAdminPrincipal(p)); err != nil {
		if prov.Local {
			prov.upstreamError(w, r, "invalid local endpoint")
			return
		}
		mapError(w, r, err)
		return
	}

	modelName := cmp.Or(strings.TrimSpace(r.FormValue("model")), prov.Config.STTModel, "gpt-4o-mini-transcribe")
	language := strings.TrimSpace(r.FormValue("language"))
	if prov.Local {
		modelName = prov.Config.STTModel
		language = cmp.Or(prov.Language, language)
	}
	var resp *http.Response
	if prov.Config.Protocol == doubao {
		modelName = "bigmodel"
		payload, _ := json.Marshal(map[string]any{"user": map[string]string{"uid": "lyon"}, "audio": map[string][]byte{"data": audioBytes}, "request": map[string]string{"model_name": modelName}})
		resp, err = prov.post(r.Context(), isAdminPrincipal(p), "/auc/bigmodel/recognize/flash", "application/json", payload)
	} else {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		filename := "recording.webm"
		if header != nil && strings.TrimSpace(header.Filename) != "" {
			filename = filepath.Base(header.Filename)
		}
		part, createErr := mw.CreateFormFile("file", filename)
		if createErr != nil {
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

		resp, err = prov.post(r.Context(), isAdminPrincipal(p), "/audio/transcriptions", mw.FormDataContentType(), body.Bytes())
	}
	if err != nil {
		prov.upstreamError(w, r, "audio transcription upstream unreachable")
		return
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode != 200 || err != nil {
		prov.upstreamError(w, r, fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode))
		return
	}

	var parsed struct {
		Text         string `json:"text"`
		Result, Resp struct{ Text *string }
	}
	err = json.Unmarshal(rawResp, &parsed)
	if prov.Local {
		var local struct {
			Text *string `json:"text"`
		}
		if json.Unmarshal(rawResp, &local) != nil || local.Text == nil {
			prov.upstreamError(w, r, "invalid transcription response")
			return
		}
	}
	if prov.Config.Protocol == doubao {
		text := cmp.Or(parsed.Result.Text, parsed.Resp.Text)
		if err != nil || text == nil {
			writeError(w, r, 502, "UPSTREAM_ERROR", "invalid Doubao transcription response")
			return
		}
		parsed.Text = *text
	} else if err != nil {
		parsed.Text = strings.TrimSpace(string(rawResp))
	}
	if prov.APIKey != "" && strings.Contains(parsed.Text, prov.APIKey) {
		writeError(w, r, 502, "UPSTREAM_ERROR", "invalid transcription response")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"text":     strings.TrimSpace(parsed.Text),
		"model":    modelName,
		"provider": prov.Label,
	})
}

// POST /v1/audio/speech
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
		audioOptions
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

	format := strings.ToLower(cmp.Or(strings.TrimSpace(req.ResponseFormat), "mp3"))
	switch format {
	case "mp3", "opus", "wav":
	default:
		format = "mp3"
	}

	prov, err := s.resolveAudioProvider(r.Context(), p, "tts", req.audioOptions)
	if err != nil {
		audioUnavailable(w, r, err)
		return
	}
	if err := validateProviderBaseURL(r.Context(), prov.BaseURL, prov.Local || isAdminPrincipal(p)); err != nil {
		if prov.Local {
			prov.upstreamError(w, r, "invalid local endpoint")
			return
		}
		mapError(w, r, err)
		return
	}

	modelName := cmp.Or(strings.TrimSpace(req.Model), prov.Config.TTSModel, "gpt-4o-mini-tts")
	voice := cmp.Or(strings.TrimSpace(req.Voice), prov.Config.Voice, "alloy")
	params := map[string]any{
		"model":           modelName,
		"voice":           voice,
		"input":           req.Input,
		"response_format": format,
	}
	suffix := "/audio/speech"
	if prov.Local {
		params["model"] = prov.Config.TTSModel
		if prov.Language != "" {
			params["language"] = prov.Language
		}
	}
	if prov.Config.Protocol == doubao {
		suffix = "/tts/unidirectional"
		params = map[string]any{"user": map[string]string{"uid": "lyon"}, "req_params": map[string]any{"text": req.Input, "speaker": voice, "audio_params": map[string]any{"format": format, "sample_rate": 24000}}}
	}
	payload, _ := json.Marshal(params)
	resp, err := prov.post(r.Context(), isAdminPrincipal(p), suffix, "application/json", payload)
	if err == nil && prov.Config.Protocol == cliRelay && (resp.StatusCode == 404 || resp.StatusCode == 405) {
		resp.Body.Close()
		resp, err = prov.post(r.Context(), isAdminPrincipal(p), "/tts", "application/json", payload)
	}
	if err != nil {
		prov.upstreamError(w, r, "speech synthesis upstream unreachable")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		prov.upstreamError(w, r, fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode))
		return
	}
	var audio io.Reader = resp.Body
	if strings.Contains(resp.Header.Get("Content-Type"), "json") {
		var decoded bytes.Buffer
		if prov.Config.Protocol != doubao || decodeDoubaoSpeech(resp.Body, &decoded) != nil {
			prov.upstreamError(w, r, "invalid speech response")
			return
		}
		audio = &decoded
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
	_, _ = io.Copy(w, io.LimitReader(audio, 20<<20))
}

func decodeDoubaoSpeech(body io.Reader, out *bytes.Buffer) error {
	decoder := json.NewDecoder(io.LimitReader(body, 32<<20))
	for {
		var frame struct {
			Code int
			Data string
		}
		err := decoder.Decode(&frame)
		if err == io.EOF || frame.Code == 20000000 {
			break
		}
		if err != nil || frame.Code != 0 {
			return fmt.Errorf("invalid speech frame")
		}
		chunk, err := base64.StdEncoding.DecodeString(frame.Data)
		if err != nil {
			return err
		}
		out.Write(chunk)
	}
	if out.Len() == 0 {
		return fmt.Errorf("empty speech response")
	}
	return nil
}
