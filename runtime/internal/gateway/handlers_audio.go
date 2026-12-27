package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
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
	ID, Engine string
	Config     speechConfig
	Local      bool
	Language   string
	BaseURL    string
	APIKey     string
	Label      string
}

func (s *PublicServer) resolveLLMAudioProvider(ctx context.Context, p seams.Principal, requestedProviderID, requestedModel string) (resolvedAudioProvider, error) {
	reqID := strings.TrimSpace(requestedProviderID)
	var providers []seams.LLMProvider
	if ps, ok := s.platformStore(); ok && ps != nil {
		if listed, err := ps.ListLLMProviders(ctx, p.UserID, false); err == nil {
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
				ID: cand.ProviderID, Engine: "llm", BaseURL: strings.TrimRight(strings.TrimSpace(cand.BaseURL), "/"),
				APIKey: apiKey,
				Label:  cmp.Or(cand.Name, cand.Slug, cand.ProviderID),
			}, true
		}
		return resolvedAudioProvider{}, false
	}

	if reqID != "" && reqID != "openai-env" {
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

	// Only implicitly route recordings to recognized OpenAI destinations.
	var openaiFirst []seams.LLMProvider
	model := strings.ToLower(strings.TrimSpace(requestedModel))
	audioModel := strings.HasSuffix(model, "-asr") || strings.HasSuffix(model, "-tts") || strings.HasSuffix(model, "-transcribe") || model == "whisper-1"
	for _, cand := range providers {
		u, err := url.Parse(cand.BaseURL)
		// Legacy OpenAI-labelled custom relays require an explicit audio model.
		name := strings.ToLower(strings.TrimSpace(cand.Name))
		legacyRelay := audioModel && cand.Preset == "custom" && (name == "openai" || name == "chatgpt" || name == "openai chatgpt")
		if legacyRelay || strings.EqualFold(cand.Preset, "openai") || err == nil && strings.EqualFold(u.Hostname(), "api.openai.com") {
			openaiFirst = append(openaiFirst, cand)
		}
	}
	if got, ok := pick(openaiFirst); ok && reqID == "" {
		return got, nil
	}
	audioKey := strings.TrimSpace(os.Getenv("OPENAI_AUDIO_API_KEY"))
	if envKey := cmp.Or(audioKey, strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))); envKey != "" {
		base := strings.TrimRight(cmp.Or(
			strings.TrimSpace(os.Getenv("OPENAI_AUDIO_BASE_URL")),
			strings.TrimSpace(os.Getenv("OPENAI_BASE_URL")),
			"https://api.openai.com/v1",
		), "/")
		u, err := url.Parse(base)
		if err != nil || u.Hostname() == "" || audioKey == "" && os.Getenv("OPENAI_AUDIO_BASE_URL") == "" && !strings.EqualFold(u.Hostname(), "api.openai.com") {
			return resolvedAudioProvider{}, errors.New("no audio-capable endpoint configured")
		}
		return resolvedAudioProvider{ID: "openai-env", Engine: "llm", BaseURL: base, APIKey: envKey, Label: "openai-env"}, nil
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
	requestedModel   string
}

type localAudioError struct{ code, message string }

func (e localAudioError) Error() string { return e.message }

func audioUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	if e, ok := err.(localAudioError); ok {
		status := 503
		switch e.code {
		case "INVALID_AUDIO", "INVALID_VOICE":
			status = 400
		case "PAYLOAD_TOO_LARGE":
			status = 413
		case "EMPTY_AUDIO":
			status = 422
		case "UPSTREAM_ERROR", "LOCAL_SIDECAR_UNREACHABLE":
			status = 502
		}
		writeError(w, r, status, e.code, e.message)
		return
	}
	writeError(w, r, 503, "UNAVAILABLE", err.Error())
}

func sidecarFailure(resp *http.Response) error {
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&body)
	switch body.Error.Code {
	case "INVALID_AUDIO", "INVALID_VOICE", "PAYLOAD_TOO_LARGE", "EMPTY_AUDIO", "SIDECAR_BUSY", "MODEL_NOT_FOUND", "INFERENCE_FAILED":
		return localAudioError{body.Error.Code, "local speech request failed: " + body.Error.Code}
	}
	switch resp.StatusCode {
	case 400:
		return localAudioError{"INVALID_AUDIO", "invalid audio request"}
	case 413:
		return localAudioError{"PAYLOAD_TOO_LARGE", "audio exceeds limit"}
	case 422:
		return localAudioError{"EMPTY_AUDIO", "no usable audio"}
	}
	if resp.StatusCode >= 500 {
		return localAudioError{"LOCAL_SIDECAR_UNREACHABLE", "speech sidecar unavailable"}
	}
	return localAudioError{"UPSTREAM_ERROR", "invalid sidecar response"}
}

func (prov resolvedAudioProvider) responseError(w http.ResponseWriter, r *http.Request, resp *http.Response) {
	if prov.Local {
		audioUnavailable(w, r, sidecarFailure(resp))
		return
	}
	writeError(w, r, 502, "UPSTREAM_ERROR", fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode))
}

func (prov resolvedAudioProvider) upstreamError(w http.ResponseWriter, r *http.Request, message string) {
	code := "UPSTREAM_ERROR"
	if prov.Local {
		code = "LOCAL_SIDECAR_UNREACHABLE"
	}
	writeError(w, r, 502, code, message)
}

func (s *PublicServer) resolveAudioProvider(ctx context.Context, p seams.Principal, kind string, opt audioOptions) (resolvedAudioProvider, error) {
	s.speech.mu.Lock()
	state := s.speech.stateFor(p.UserID)
	s.speech.mu.Unlock()
	return s.resolveSpeechRoute(ctx, p, kind, opt, state, nil)
}

func (s *PublicServer) resolveSpeechRoute(ctx context.Context, p seams.Principal, kind string, opt audioOptions, state speechSelection, h *sidecarHealth) (resolvedAudioProvider, error) {
	id := cmp.Or(strings.TrimSpace(opt.SpeechProviderID), strings.TrimSpace(opt.ProviderID))
	explicitLocal := id == "local" || opt.Mode == "local"
	if explicitLocal || id == "" && opt.Mode != "cloud" && opt.Mode != "dedicated" && opt.Mode != "llm" {
		base := localSpeechURL()
		model := state.STT
		preferred := "sensevoice-small"
		if kind == "tts" {
			model = state.TTS
			preferred = "kokoro-zh"
		}
		if base != "" {
			if model == "" && h == nil {
				probe := s.speech.probeSpeech(ctx)
				h = &probe
			}
			if model == "" && h != nil && h.ready(preferred) {
				model = preferred
			}
			if model != "" {
				if h != nil && !h.ready(model) {
					if !h.Reachable {
						return resolvedAudioProvider{}, localAudioError{"LOCAL_SIDECAR_UNREACHABLE", "speech sidecar unavailable"}
					}
					return resolvedAudioProvider{}, localAudioError{"MODEL_NOT_FOUND", "selected model not loadable"}
				}
				return resolvedAudioProvider{ID: "local", Engine: "local", Local: true, Language: state.Language, Label: "local", BaseURL: base, Config: speechConfig{STTModel: model, TTSModel: model}}, nil
			}
		}
		if explicitLocal {
			if base == "" {
				return resolvedAudioProvider{}, localAudioError{"LOCAL_SIDECAR_UNCONFIGURED", "configure LYON_LOCAL_SPEECH_URL"}
			}
			return resolvedAudioProvider{}, localAudioError{"LOCAL_MODEL_NOT_ACTIVE", fmt.Sprintf("download and activate a local %s model first", kind)}
		}
	}
	if opt.Mode != "llm" {
		providers, err := s.speechProviders(p.UserID)
		if err != nil {
			return resolvedAudioProvider{}, fmt.Errorf("speech provider store unavailable")
		}
		for _, provider := range providers {
			if provider.Protocol == realtimeWS || provider.Enabled != nil && !*provider.Enabled {
				continue
			}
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
			return resolvedAudioProvider{ID: provider.ID, Engine: "dedicated", Config: provider.speechConfig, Label: provider.Name, BaseURL: provider.BaseURL, APIKey: key}, nil
		}
		if opt.SpeechProviderID != "" || opt.Mode == "dedicated" {
			return resolvedAudioProvider{}, fmt.Errorf("requested speech provider unavailable")
		}
	}
	return s.resolveLLMAudioProvider(ctx, p, id, opt.requestedModel)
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
		req.Header.Set("X-Api-Key", prov.APIKey)
		req.Header.Set("X-Api-Resource-Id", prov.Config.resource(suffix == "/tts/unidirectional"))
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
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, r, 413, "PAYLOAD_TOO_LARGE", "audio exceeds limit")
			return
		}
		writeError(w, r, http.StatusBadRequest, "INVALID_AUDIO", "multipart form with audio file is required")
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID_AUDIO", "audio file field 'file' is required")
		return
	}
	defer file.Close()

	audioBytes, err := io.ReadAll(io.LimitReader(file, maxAudioUploadBytes+1))
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", "failed to read audio file")
		return
	}
	if len(audioBytes) == 0 {
		writeError(w, r, 422, "EMPTY_AUDIO", "audio file is empty")
		return
	}
	if len(audioBytes) > maxAudioUploadBytes {
		writeError(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "audio file exceeds 25 MiB limit")
		return
	}

	opt := audioOptions{ProviderID: r.FormValue("provider_id"), SpeechProviderID: r.FormValue("speech_provider_id"), Mode: r.FormValue("mode"), PreferLocal: r.FormValue("prefer_local") == "true"}
	opt.requestedModel = r.FormValue("model")
	prov, err := s.resolveAudioProvider(r.Context(), p, "stt", opt)
	if err != nil {
		audioUnavailable(w, r, err)
		return
	}
	if err := validateProviderBaseURL(r.Context(), prov.BaseURL, prov.Local || isAdminPrincipal(p)); err != nil {
		if prov.Local {
			writeError(w, r, 503, "LOCAL_SIDECAR_UNCONFIGURED", "invalid local endpoint")
			return
		}
		mapError(w, r, err)
		return
	}

	modelName := cmp.Or(strings.TrimSpace(r.FormValue("model")), prov.Config.STTModel)
	if prov.Engine == "dedicated" && opt.ProviderID == "" && opt.SpeechProviderID == "" && modelName == "gpt-4o-mini-transcribe" {
		modelName = prov.Config.STTModel
	}
	language := strings.TrimSpace(r.FormValue("language"))
	if prov.Local {
		modelName = prov.Config.STTModel
		if !r.Form.Has("language") {
			language = prov.Language
		}
	}
	if strings.EqualFold(language, "auto") {
		language = ""
	}
	if prov.Engine == "llm" || prov.Config.Protocol == "openai_compatible" {
		modelName = cmp.Or(modelName, "gpt-4o-mini-transcribe")
	}
	var resp *http.Response
	if prov.Config.Protocol == doubao {
		modelName = "bigmodel"
		clip := map[string]any{"data": audioBytes}
		if language != "" {
			clip["language"] = language
		}
		payload, _ := json.Marshal(map[string]any{"user": map[string]string{"uid": "lyon"}, "audio": clip, "request": map[string]string{"model_name": modelName}})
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
		if modelName != "" {
			_ = mw.WriteField("model", modelName)
		}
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

	if resp.StatusCode != 200 {
		prov.responseError(w, r, resp)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	var parsed struct {
		Text         *string
		Result, Resp struct{ Text *string }
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || len(raw) > 2<<20 || ct == "text/html" || json.Unmarshal(raw, &parsed) != nil {
		writeError(w, r, 502, "UPSTREAM_ERROR", "invalid transcription response")
		return
	}
	if prov.Config.Protocol == doubao {
		parsed.Text = cmp.Or(parsed.Result.Text, parsed.Resp.Text)
	}
	if parsed.Text == nil || prov.APIKey != "" && strings.Contains(*parsed.Text, prov.APIKey) {
		writeError(w, r, 502, "UPSTREAM_ERROR", "invalid transcription response")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"text":     strings.TrimSpace(*parsed.Text),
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
		Input          string  `json:"input"`
		Language       *string `json:"language"`
		Model          string  `json:"model"`
		Voice          string  `json:"voice"`
		ResponseFormat string  `json:"response_format"`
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

	req.requestedModel = req.Model
	prov, err := s.resolveAudioProvider(r.Context(), p, "tts", req.audioOptions)
	if err != nil {
		audioUnavailable(w, r, err)
		return
	}
	if err := validateProviderBaseURL(r.Context(), prov.BaseURL, prov.Local || isAdminPrincipal(p)); err != nil {
		if prov.Local {
			writeError(w, r, 503, "LOCAL_SIDECAR_UNCONFIGURED", "invalid local endpoint")
			return
		}
		mapError(w, r, err)
		return
	}

	modelName := cmp.Or(strings.TrimSpace(req.Model), prov.Config.TTSModel)
	voice := cmp.Or(strings.TrimSpace(req.Voice), prov.Config.Voice)
	// Older clients always supply OpenAI defaults even for automatic routing.
	if prov.Engine == "dedicated" && req.ProviderID == "" && req.SpeechProviderID == "" {
		if modelName == "gpt-4o-mini-tts" {
			modelName = prov.Config.TTSModel
		}
		if voice == "alloy" {
			voice = prov.Config.Voice
		}
	}
	params := map[string]any{"input": req.Input, "response_format": format}
	suffix := "/audio/speech"
	if prov.Local {
		modelName = prov.Config.TTSModel
		language := prov.Language
		if req.Language != nil {
			language = strings.TrimSpace(*req.Language)
		}
		if language != "" && !strings.EqualFold(language, "auto") {
			params["language"] = language
		}
		if voice == "alloy" {
			voice = ""
		}
	} else if prov.Engine == "llm" || prov.Config.Protocol == "openai_compatible" {
		modelName = cmp.Or(modelName, "gpt-4o-mini-tts")
		voice = cmp.Or(voice, "alloy")
	}
	if modelName != "" {
		params["model"] = modelName
	}
	if voice != "" {
		params["voice"] = voice
	}
	if prov.Config.Protocol == doubao {
		suffix = "/tts/unidirectional"
		if voice == "alloy" {
			voice = prov.Config.Voice
		}
		voice = cmp.Or(voice, doubaoVoice)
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
		prov.responseError(w, r, resp)
		return
	}
	contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var data []byte
	if prov.Config.Protocol == doubao && strings.Contains(contentType, "json") {
		var decoded bytes.Buffer
		err = decodeDoubaoSpeech(resp.Body, &decoded)
		data = decoded.Bytes()
		contentType = map[string]string{"mp3": "audio/mpeg", "opus": "audio/ogg", "wav": "audio/wav"}[format]
	} else if strings.HasPrefix(contentType, "audio/") && contentType != "audio/*" {
		data, err = io.ReadAll(io.LimitReader(resp.Body, (20<<20)+1))
	}
	trimmed := bytes.TrimSpace(data)
	if err != nil || len(trimmed) == 0 || len(data) > 20<<20 || trimmed[0] == '<' || trimmed[0] == '{' {
		writeError(w, r, 502, "UPSTREAM_ERROR", "invalid speech response")
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func decodeDoubaoSpeech(body io.Reader, out *bytes.Buffer) error {
	decoder := json.NewDecoder(io.LimitReader(body, 32<<20))
	for {
		var frame struct {
			Code int
			Data string
		}
		err := decoder.Decode(&frame)
		if err == nil && frame.Code == 20000000 {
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
