package gateway

import (
	"cmp"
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
)

const (
	doubao   = "volcengine_doubao"
	cliRelay = "cliproxy_relay"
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
	Voice         string `json:"voice"`
	Default       bool   `json:"is_default"`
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
	if decodeStrictJSON(r, &req, false) != nil {
		writeError(w, r, 400, "INVALID", "invalid speech provider")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.BaseURL = strings.TrimRight(strings.TrimSpace(req.BaseURL), "/")
	secret := strings.TrimSpace(req.APIKey)
	switch req.Protocol {
	case doubao:
		req.BaseURL = cmp.Or(req.BaseURL, "https://openspeech.bytedance.com")
		secret = strings.TrimSpace(req.AccessToken)
	case cliRelay, "openai_compatible":
	default:
		writeError(w, r, 400, "INVALID", "unsupported speech protocol")
		return
	}
	u, err := url.Parse(req.BaseURL)
	if req.Name == "" || secret == "" || err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		writeError(w, r, 400, "INVALID", "name, credential and base URL without credentials are required")
		return
	}
	if err := validateProviderBaseURL(r.Context(), req.BaseURL, isAdminPrincipal(p)); err != nil {
		mapError(w, r, err)
		return
	}
	if s.secretBox == nil {
		writeError(w, r, 503, "UNAVAILABLE", "credential encryption unavailable")
		return
	}
	enc, err := s.secretBox.Encrypt(secret)
	if err != nil {
		writeError(w, r, 500, "INTERNAL", "credential encryption failed")
		return
	}
	provider := speechProvider{speechConfig: req.speechConfig, ID: uuid.NewString(), HasSecret: true, Hint: secretbox.MaskSecret(secret), CreatedAt: time.Now().UTC()}
	defer s.lockAccount(p.UserID)()
	providers, err := s.speechProviders(p.UserID)
	if err != nil {
		writeError(w, r, 500, "INTERNAL", "cannot read speech providers")
		return
	}
	if provider.Default {
		for i := range providers {
			providers[i].Default = false
		}
	}
	providers = append(providers, storedSpeechProvider{provider, enc})
	if saveSpeechJSON(s.speechProviderPath(p.UserID), providers) != nil {
		writeError(w, r, 500, "INTERNAL", "cannot save speech provider")
		return
	}
	writeJSON(w, 201, provider)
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
