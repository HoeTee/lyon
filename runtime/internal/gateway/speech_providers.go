package gateway

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/netguard"
)

const (
	doubao     = "volcengine_doubao"
	cliRelay   = "cliproxy_relay"
	realtimeWS = "realtime_ws"
)

type speechConfig struct {
	Name          string `json:"name"`
	Protocol      string `json:"protocol"`
	BaseURL       string `json:"base_url"`
	AppID         string `json:"app_id"`
	ASRResourceID string `json:"asr_resource_id,omitempty"`
	TTSResourceID string `json:"tts_resource_id,omitempty"`
	ResourceID    string `json:"resource_id"`
	Cluster       string `json:"cluster"`
	STTModel      string `json:"stt_model"`
	TTSModel      string `json:"tts_model"`
	RealtimeModel string `json:"realtime_model,omitempty"`
	Preset        string `json:"preset,omitempty"`
	Enabled       *bool  `json:"enabled,omitempty"`
	Voice         string `json:"voice"`
	Default       bool   `json:"is_default"`
}

var realtimePresets = map[string]struct{ url, model string }{
	"qwen_realtime":   {"wss://dashscope.aliyuncs.com/api-ws/v1/realtime", "qwen-omni-turbo-realtime"},
	"glm_realtime":    {"wss://open.bigmodel.cn/api/paas/v4/realtime", "glm-realtime"},
	"openai_realtime": {"wss://api.openai.com/v1/realtime", "gpt-realtime"},
}

func allowPrivateSpeech() bool {
	return strings.EqualFold(os.Getenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS"), "true")
}

func realtimeEndpoint(ctx context.Context, c speechConfig) (*url.URL, bool) {
	u, ok := parseRealtimeEndpoint(c)
	if !ok {
		return nil, false
	}
	if !allowPrivateSpeech() {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if _, err := netguard.CheckHostAllowed(ctx, nil, u.Hostname()); err != nil {
			return nil, false
		}
	}
	return u, true
}

func parseRealtimeEndpoint(c speechConfig) (*url.URL, bool) {
	u, err := url.Parse(c.BaseURL)
	private := allowPrivateSpeech()
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "wss" && !(private && u.Scheme == "ws")) {
		return nil, false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q) > 0 && (len(q) != 1 || len(q["model"]) != 1) {
		return nil, false
	}
	if !validRealtimeModel(c.RealtimeModel) || !validRealtimeModel(q.Get("model")) {
		return nil, false
	}
	if c.RealtimeModel != "" {
		q.Set("model", c.RealtimeModel)
		u.RawQuery = q.Encode()
	}
	return u, true
}

func (c speechConfig) resource(tts bool) string {
	legacy := strings.TrimSpace(c.ResourceID)
	if tts {
		if strings.HasPrefix(legacy, "volc.bigasr.") || strings.HasPrefix(legacy, "volc.asr.") {
			legacy = ""
		}
		return cmp.Or(strings.TrimSpace(c.TTSResourceID), legacy, "volc.service_type.10029")
	}
	if strings.HasPrefix(legacy, "volc.service_type.") || strings.HasPrefix(legacy, "seed-tts") {
		legacy = ""
	}
	return cmp.Or(strings.TrimSpace(c.ASRResourceID), legacy, "volc.bigasr.auc_turbo")
}

type speechProvider struct {
	speechConfig
	ID        string    `json:"id"`
	HasSecret bool      `json:"has_secret"`
	Hint      string    `json:"secret_hint"`
	CreatedAt time.Time `json:"created_at"`
}

type storedSpeechProvider struct {
	speechProvider
	SecretEnc string `json:"secret_enc"`
}

func (s *PublicServer) speechProviderPath(user string) string {
	return filepath.Join(s.speech.dir, "providers", fmt.Sprintf("%x.json", sha256.Sum256([]byte(user))))
}

func (s *PublicServer) speechProviders(user string) ([]storedSpeechProvider, error) {
	data, err := os.ReadFile(s.speechProviderPath(user))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var providers []storedSpeechProvider
	err = json.Unmarshal(data, &providers)
	return providers, err
}

func (s *PublicServer) handleSpeechProviders(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	stored, err := s.speechProviders(p.UserID)
	if err != nil {
		writeError(w, r, 500, "INTERNAL", "cannot read speech providers")
		return
	}
	providers := make([]speechProvider, len(stored))
	for i, item := range stored {
		providers[i] = item.speechProvider
	}
	writeJSON(w, 200, map[string]any{"providers": providers})
}

func (s *PublicServer) handleCreateSpeechProvider(w http.ResponseWriter, r *http.Request) {
	s.writeSpeechProvider(w, r, "")
}
func (s *PublicServer) handlePatchSpeechProvider(w http.ResponseWriter, r *http.Request) {
	s.writeSpeechProvider(w, r, r.PathValue("id"))
}

func sameSpeechOrigin(previous string, next *url.URL) bool {
	old, err := url.Parse(previous)
	if err != nil || old.Scheme != next.Scheme || strings.ToLower(old.Hostname()) != strings.ToLower(next.Hostname()) {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" || u.Scheme == "wss" {
			return "443"
		}
		return "80"
	}
	return port(old) == port(next)
}

func (s *PublicServer) writeSpeechProvider(w http.ResponseWriter, r *http.Request, id string) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	var req struct {
		speechConfig
		APIKey      string `json:"api_key"`
		AccessToken string `json:"access_token"`
	}
	var patch []byte
	if id != "" {
		var fields map[string]json.RawMessage
		if decodeStrictJSON(r, &fields, false) != nil || len(fields) == 0 {
			writeError(w, r, 400, "INVALID", "invalid speech provider patch")
			return
		}
		for key, value := range fields {
			if string(value) == "null" {
				writeError(w, r, 400, "INVALID", "null speech provider field")
				return
			}
			switch key {
			case "name", "protocol", "base_url", "preset", "realtime_model", "stt_model", "tts_model", "voice", "app_id", "asr_resource_id", "tts_resource_id", "is_default", "api_key", "access_token":
			default:
				writeError(w, r, 400, "INVALID", "unknown speech provider field")
				return
			}
		}
		patch, _ = json.Marshal(fields)
		if json.Unmarshal(patch, &req) != nil {
			writeError(w, r, 400, "INVALID", "invalid speech provider patch")
			return
		}
	} else if decodeStrictJSON(r, &req, false) != nil {
		writeError(w, r, 400, "INVALID", "invalid speech provider")
		return
	}
	defer s.lockAccount(p.UserID)()
	providers, err := s.speechProviders(p.UserID)
	if err != nil {
		writeError(w, r, 500, "INTERNAL", "cannot read speech providers")
		return
	}
	index := len(providers)
	stored := storedSpeechProvider{speechProvider: speechProvider{ID: uuid.NewString(), CreatedAt: time.Now().UTC(), HasSecret: true}}
	if id != "" {
		index = slices.IndexFunc(providers, func(item storedSpeechProvider) bool { return item.ID == id })
		if index < 0 {
			writeError(w, r, 404, "NOT_FOUND", "unknown speech provider")
			return
		}
		stored = providers[index]
		req.speechConfig = stored.speechConfig
		// Apply only the already validated fields to the latest stored config.
		_ = json.Unmarshal(patch, &req.speechConfig)
	}
	req.Name = strings.TrimSpace(req.Name)
	req.BaseURL = strings.TrimSpace(req.BaseURL)
	if req.Protocol != realtimeWS {
		req.BaseURL = strings.TrimRight(req.BaseURL, "/")
	}
	secret := strings.TrimSpace(req.APIKey)
	switch req.Protocol {
	case realtimeWS:
		preset, ok := realtimePresets[req.Preset]
		if req.Preset != "" && req.Preset != "custom" && !ok {
			writeError(w, r, 400, "INVALID", "unknown realtime preset")
			return
		}
		req.BaseURL = cmp.Or(req.BaseURL, preset.url)
		req.RealtimeModel = cmp.Or(strings.TrimSpace(req.RealtimeModel), preset.model)
	case doubao:
		req.BaseURL = cmp.Or(req.BaseURL, "https://openspeech.bytedance.com")
		secret = strings.TrimSpace(req.AccessToken)
	case cliRelay, "openai_compatible":
	default:
		writeError(w, r, 400, "INVALID", "unsupported speech protocol")
		return
	}
	u, err := url.Parse(req.BaseURL)
	if req.Name == "" || (secret == "" && stored.SecretEnc == "") || err != nil || u.Host == "" || u.User != nil || (req.Protocol != realtimeWS && u.RawQuery != "") || u.Fragment != "" {
		writeError(w, r, 400, "INVALID", "name, credential and base URL without credentials are required")
		return
	}
	if secret == "" && (stored.Protocol != req.Protocol || !sameSpeechOrigin(stored.BaseURL, u)) {
		writeError(w, r, 400, "INVALID", "changing speech protocol or origin requires a new credential")
		return
	}
	if req.Protocol == realtimeWS {
		if _, ok := realtimeEndpoint(r.Context(), req.speechConfig); !ok {
			writeError(w, r, 400, "INVALID", "invalid or blocked realtime endpoint")
			return
		}
	} else if err := validateProviderBaseURL(r.Context(), req.BaseURL, isAdminPrincipal(p)); err != nil {
		mapError(w, r, err)
		return
	}
	if id != "" && ((req.Protocol == doubao && strings.TrimSpace(req.APIKey) != "") || (req.Protocol != doubao && strings.TrimSpace(req.AccessToken) != "")) {
		writeError(w, r, 400, "INVALID", "wrong credential for protocol")
		return
	}
	if secret != "" {
		if s.secretBox == nil {
			writeError(w, r, 503, "UNAVAILABLE", "credential encryption unavailable")
			return
		}
		stored.SecretEnc, err = s.secretBox.Encrypt(secret)
		if err != nil {
			writeError(w, r, 500, "INTERNAL", "credential encryption failed")
			return
		}
		stored.Hint = secretbox.MaskSecret(secret)
		if req.Protocol == realtimeWS {
			stored.Hint = "****"
		}
	}
	stored.speechConfig = req.speechConfig
	provider := stored.speechProvider
	if provider.Default {
		for i := range providers {
			if (provider.Protocol == realtimeWS) == (providers[i].Protocol == realtimeWS) {
				providers[i].Default = false
			}
		}
	}
	status := http.StatusOK
	if id == "" {
		providers = append(providers, stored)
		status = http.StatusCreated
	} else {
		providers[index] = stored
	}
	if saveSpeechJSON(s.speechProviderPath(p.UserID), providers) != nil {
		writeError(w, r, 500, "INTERNAL", "cannot save speech provider")
		return
	}
	writeJSON(w, status, provider)
}

func (s *PublicServer) handleDeleteSpeechProvider(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	defer s.lockAccount(p.UserID)()
	providers, err := s.speechProviders(p.UserID)
	if err != nil {
		writeError(w, r, 500, "INTERNAL", "cannot read speech providers")
		return
	}
	i := slices.IndexFunc(providers, func(item storedSpeechProvider) bool { return item.ID == r.PathValue("id") })
	if i < 0 {
		writeError(w, r, 404, "NOT_FOUND", "unknown speech provider")
		return
	}
	if saveSpeechJSON(s.speechProviderPath(p.UserID), slices.Delete(providers, i, i+1)) != nil {
		writeError(w, r, 500, "INTERNAL", "cannot delete speech provider")
		return
	}
	w.WriteHeader(204)
}
