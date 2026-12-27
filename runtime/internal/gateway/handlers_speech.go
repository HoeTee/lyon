package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

type speechModel struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Engine      string   `json:"engine"`
	Quality     string   `json:"quality"`
	SizeMB      int64    `json:"size_mb"`
	SizeBytes   int64    `json:"size_bytes"`
	Languages   []string `json:"languages"`
	Description string   `json:"description"`
	DownloadURL string   `json:"-"`
	Status      string   `json:"status"`
	Progress    int      `json:"progress"`
	Downloaded  int64    `json:"downloaded_bytes"`
	Error       string   `json:"error,omitempty"`
	LocalReady  bool     `json:"local_endpoint_ready"`
	Active      bool     `json:"active"`
}

var speechCatalog = []speechModel{
	{ID: "sensevoice-small", Name: "SenseVoice", Kind: "stt", Engine: "sherpa-onnx", Quality: "Good", SizeBytes: 253000000,
		Languages: []string{"zh", "yue", "en", "ja", "ko"}, Description: "Fast. For Chinese, Japanese, Korean and English.",
		DownloadURL: "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17.tar.bz2"},
	{ID: "whisper-tiny", Name: "Whisper Tiny", Kind: "stt", Engine: "whisper.cpp", Quality: "Fair", SizeBytes: 77700000,
		Languages: []string{"auto", "zh", "en", "ja", "ko", "multilingual"}, Description: "Smallest download. Good for trying dictation out.",
		DownloadURL: "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-tiny-q5_1.bin"},
	{ID: "whisper-large-v3-turbo", Name: "Whisper Large v3 Turbo", Kind: "stt", Engine: "whisper.cpp", Quality: "Very good", SizeBytes: 574000000,
		Languages: []string{"auto", "zh", "en", "100+ languages"}, Description: "Most languages, about 100. Best with GPU (RTX 4060 Ti).",
		DownloadURL: "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-large-v3-turbo-q5_0.bin"},
	{ID: "kokoro-zh", Name: "Kokoro 82M (ZH/EN)", Kind: "tts", Engine: "sherpa-onnx", Quality: "Very good", SizeBytes: 364828737,
		Languages: []string{"zh", "en"}, Description: "Natural Chinese & English local speech synthesis.",
		DownloadURL: "https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/kokoro-multi-lang-v1_1.tar.bz2"},
}

type speechSelection struct {
	STT      string `json:"active_stt"`
	TTS      string `json:"active_tts"`
	Language string `json:"language"`
}

type speechState struct {
	speechSelection
	Users map[string]speechSelection `json:"users"`
}

type speechDownload struct {
	cancel       context.CancelFunc
	bytes, total int64
	failure      string
}

type SpeechModelManager struct {
	probeMu     sync.Mutex
	probeExpiry time.Time
	probeURL    string
	probe       sidecarHealth
	mu          sync.Mutex
	dir         string
	client      *http.Client
	urls        map[string]string
	jobs        map[string]*speechDownload
	selection   speechSelection // legacy server defaults
	users       map[string]speechSelection
}

func checkSpeechRedirect(r *http.Request, via []*http.Request) error {
	if len(via) < 10 && r.URL.Scheme == "https" && r.URL.User == nil && r.URL.Port() == "" {
		switch r.URL.Hostname() {
		case "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com", "huggingface.co", "us.aws.cdn.hf.co", "cas-bridge.xethub.hf.co":
			return nil
		}
	}
	return errors.New("untrusted model redirect")
}

func newSpeechModelManager() *SpeechModelManager {
	dir := cmp.Or(strings.TrimSpace(os.Getenv("LYON_SPEECH_MODELS_DIR")), filepath.Join(os.TempDir(), "lyon-speech-models"))
	m := &SpeechModelManager{dir: dir, client: &http.Client{Timeout: 2 * time.Hour, CheckRedirect: checkSpeechRedirect}, jobs: make(map[string]*speechDownload)}
	if data, err := os.ReadFile(filepath.Join(dir, "state.json")); err == nil {
		var state speechState
		if json.Unmarshal(data, &state) == nil {
			m.selection, m.users = state.speechSelection, state.Users
		}
	}
	m.selection.Language = cmp.Or(m.selection.Language, "auto")
	return m
}

func saveSpeechJSON(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".speech-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(v)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func (m *SpeechModelManager) stateFor(user string) speechSelection {
	if state, ok := m.users[user]; ok {
		return state
	}
	return m.selection
}

func (m *SpeechModelManager) save(defaults speechSelection, users map[string]speechSelection) error {
	state := speechState{defaults, users}
	if err := saveSpeechJSON(filepath.Join(m.dir, "state.json"), state); err != nil {
		return err
	}
	m.selection, m.users = defaults, users
	return nil
}

func localSpeechURL() string { return strings.TrimSpace(os.Getenv("LYON_LOCAL_SPEECH_URL")) }

type speechHealth struct {
	Installed  bool   `json:"installed"`
	Loadable   bool   `json:"loadable"`
	Device     string `json:"execution_provider"`
	Generation string `json:"loaded_generation"`
}

type sidecarHealth struct {
	legacy     bool
	Configured bool                    `json:"configured"`
	Reachable  bool                    `json:"reachable"`
	Models     map[string]speechHealth `json:"models"`
	Device     string                  `json:"provider_device"`
}

func (h sidecarHealth) ready(id string) bool {
	m := h.Models[id]
	return h.Reachable && m.Installed && m.Loadable
}

func sidecarGet(ctx context.Context, path string, dst any) error {
	base := strings.TrimSuffix(strings.TrimRight(localSpeechURL(), "/"), "/v1")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil || req.URL.User != nil || req.URL.RawQuery != "" || req.URL.Fragment != "" {
		return errors.New("invalid sidecar URL")
	}
	client := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return localAudioError{"LOCAL_SIDECAR_UNREACHABLE", "speech sidecar unreachable"}
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 && path == "/health" {
		return sidecarGet(ctx, "/v1/models", nil)
	}
	if resp.StatusCode != 200 {
		return sidecarFailure(resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if dst == nil || len(data) == 0 && path == "/health" {
		return nil
	}
	if json.Unmarshal(data, dst) != nil {
		return localAudioError{"UPSTREAM_ERROR", "invalid speech sidecar response"}
	}
	return nil
}

func (m *SpeechModelManager) probeSpeech(ctx context.Context) sidecarHealth {
	m.probeMu.Lock()
	defer m.probeMu.Unlock()
	base := localSpeechURL()
	if base == m.probeURL && time.Now().Before(m.probeExpiry) {
		return m.probe
	}
	h := sidecarHealth{Configured: localSpeechURL() != "", Models: map[string]speechHealth{}}
	var probe struct {
		Models map[string]speechHealth `json:"models"`
		Device string                  `json:"provider_device"`
	}
	if h.Configured && sidecarGet(ctx, "/health", &probe) == nil {
		h.Reachable = true
		if probe.Models == nil {
			h.legacy = true
		} else {
			h.Models = probe.Models
		}
		h.Device = probe.Device
	}
	if ctx.Err() == nil {
		m.probeURL = base
		m.probe = h
		m.probeExpiry = time.Now().Add(time.Second)
	}
	return h
}

type speechVoice struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Gender      string `json:"gender,omitempty"`
	Language    string `json:"language,omitempty"`
	SpeakerID   *int   `json:"speaker_id,omitempty"`
	Description string `json:"description,omitempty"`
}
type voiceCatalog struct {
	Voices  []speechVoice `json:"voices"`
	Count   int           `json:"num_speakers"`
	Default string        `json:"default_voice"`
}

const doubaoVoice = "zh_female_cancan_mars_bigtts"

func (prov resolvedAudioProvider) voices(ctx context.Context) (voiceCatalog, error) {
	v := voiceCatalog{Voices: []speechVoice{}, Default: prov.Config.Voice}
	if prov.Local {
		if err := sidecarGet(ctx, "/v1/audio/voices", &v); err != nil {
			return v, err
		}
		if v.Count <= 0 || len(v.Voices) == 0 {
			return v, errors.New("empty speaker bank")
		}
		for _, voice := range v.Voices {
			if voice.Name == "" || voice.SpeakerID == nil || *voice.SpeakerID < 0 || *voice.SpeakerID >= v.Count || strconv.Itoa(*voice.SpeakerID) != voice.ID {
				return v, errors.New("invalid speaker catalog")
			}
		}
		if strings.HasPrefix(strings.ToLower(prov.Language), "en") || v.Count <= 3 {
			v.Default = "0"
		} else {
			v.Default = "3"
		}
		return v, nil
	}
	if prov.Config.Protocol == doubao {
		v.Default = cmp.Or(v.Default, doubaoVoice)
		v.Voices = []speechVoice{{ID: doubaoVoice, Name: "灿灿", Language: "zh", Gender: "female"}, {ID: "zh_female_shuangkuaisisi_moon_bigtts", Name: "爽快思思", Language: "zh", Gender: "female"}, {ID: "zh_male_wennuanahu_moon_bigtts", Name: "温暖阿虎", Language: "zh", Gender: "male"}}
	} else if prov.Config.Protocol != cliRelay {
		v.Default = cmp.Or(v.Default, "alloy")
		names := "alloy echo fable onyx nova shimmer"
		if prov.Config.TTSModel == "" || strings.HasPrefix(prov.Config.TTSModel, "gpt-4o-mini-tts") {
			names += " ash ballad coral sage verse marin cedar"
		}
		for _, name := range strings.Fields(names) {
			v.Voices = append(v.Voices, speechVoice{ID: name, Name: strings.ToUpper(name[:1]) + name[1:]})
		}
	}
	if v.Default != "" && !slices.ContainsFunc(v.Voices, func(item speechVoice) bool { return item.ID == v.Default }) {
		v.Voices = append(v.Voices, speechVoice{ID: v.Default, Name: v.Default, Description: "Configured speaker"})
	}
	v.Count = len(v.Voices)
	return v, nil
}

func (s *PublicServer) handleAudioVoices(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	q := r.URL.Query()
	switch q.Get("engine") {
	case "", "auto", "local", "cloud", "dedicated", "llm":
	default:
		writeError(w, r, 400, "INVALID", "unknown speech engine")
		return
	}
	opt := audioOptions{ProviderID: q.Get("provider_id"), SpeechProviderID: q.Get("speech_provider_id"), Mode: cmp.Or(q.Get("engine"), q.Get("mode"))}
	prov, err := s.resolveAudioProvider(r.Context(), p, "tts", opt)
	if err != nil {
		audioUnavailable(w, r, err)
		return
	}
	v, err := prov.voices(r.Context())
	if err != nil {
		audioUnavailable(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (m *SpeechModelManager) path(model speechModel) string {
	return filepath.Join(m.dir, filepath.Base(model.DownloadURL))
}

// Call under mu. Download jobs only track archives owned by this gateway.
func (m *SpeechModelManager) snapshot(model speechModel, state speechSelection) speechModel {
	model.SizeMB = (model.SizeBytes + 500000) / 1000000
	model.Status = "not_downloaded"
	if job := m.jobs[model.ID]; job != nil {
		if job.failure != "" {
			model.Status = "error"
			model.Error = job.failure
			return model
		}
		model.Status = "downloading"
		model.Downloaded = job.bytes
		model.Progress = int(min(99, job.bytes*100/job.total))
	} else if file, err := os.Lstat(m.path(model)); err == nil && file.Mode().IsRegular() && file.Size() > 0 {
		model.Downloaded = file.Size()
		model.markReady(state)
	}
	return model
}

func (model *speechModel) markReady(state speechSelection) {
	model.Status, model.Progress, model.Error = "ready", 100, ""
	model.Active = model.Kind == "stt" && model.ID == state.STT || model.Kind == "tts" && model.ID == state.TTS
	if model.Active {
		model.Status = "in_use"
	}
}

// A sidecar can load an extracted model without a gateway-owned archive.
func (m *SpeechModelManager) availableModel(item speechModel, state speechSelection, h sidecarHealth) speechModel {
	model := m.snapshot(item, state)
	model.LocalReady = h.legacy || h.ready(item.ID)
	if h.ready(item.ID) && model.Progress != 100 {
		model.markReady(state)
	}
	return model
}

func (s *PublicServer) speechLeg(ctx context.Context, p seams.Principal, kind string, state speechSelection, h sidecarHealth) map[string]any {
	leg := map[string]any{"ready": false, "effective_engine": "none", "active_model_id": "", "active_provider_id": "", "provider_name": "", "reason": "unconfigured"}
	if kind == "tts" {
		leg["voices"] = []speechVoice{}
		leg["default_voice"] = ""
	}
	prov, err := s.resolveSpeechRoute(ctx, p, kind, audioOptions{}, state, &h)
	if err != nil {
		if e, ok := err.(localAudioError); ok {
			leg["reason"] = e.code
		} else if h.Configured && !h.Reachable {
			leg["reason"] = "LOCAL_SIDECAR_UNREACHABLE"
		} else if h.Reachable {
			leg["reason"] = "LOCAL_MODEL_NOT_ACTIVE"
		}
		return leg
	}
	model := prov.Config.STTModel
	if prov.Config.Protocol == doubao {
		model = "bigmodel"
	} else if prov.Engine == "llm" || prov.Config.Protocol == "openai_compatible" {
		model = cmp.Or(model, "gpt-4o-mini-transcribe")
	}
	if kind == "tts" {
		model = prov.Config.TTSModel
		if prov.Engine == "llm" || prov.Config.Protocol == "openai_compatible" {
			model = cmp.Or(model, "gpt-4o-mini-tts")
		}
		voices, err := prov.voices(ctx)
		if err != nil {
			leg["reason"] = "voices_unavailable"
			return leg
		}
		leg["voices"] = voices.Voices
		leg["default_voice"] = voices.Default
	}
	leg["ready"] = true
	leg["reason"] = ""
	leg["effective_engine"] = prov.Engine
	leg["active_model_id"] = model
	leg["active_provider_id"] = prov.ID
	leg["provider_name"] = prov.Label
	return leg
}

func (s *PublicServer) handleSpeechModels(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	m := s.speech
	h := s.speech.probeSpeech(r.Context())
	m.mu.Lock()
	state := m.stateFor(p.UserID)
	var models []speechModel
	for _, item := range speechCatalog {
		models = append(models, m.availableModel(item, state, h))
	}
	m.mu.Unlock()
	out := map[string]any{"local_sidecar": h, "stt": s.speechLeg(r.Context(), p, "stt", state, h), "tts": s.speechLeg(r.Context(), p, "tts", state, h)}
	rt, _, _ := s.resolveRealtime(r.Context(), p.UserID, r.URL.Query().Get("provider_id"))
	out["realtime"] = rt
	if r.URL.Path == "/v1/speech/models" {
		out["models"] = models
		out["language"] = state.Language
		out["active_stt_id"] = state.STT
		out["active_tts_id"] = state.TTS
		out["active_stt_model_id"] = state.STT
		out["active_tts_model_id"] = state.TTS
		out["local_endpoint_ready"] = h.legacy || slices.ContainsFunc(models, func(m speechModel) bool { return m.LocalReady })
		if !h.Configured {
			out["local_endpoint_error"] = "not_configured"
		} else if !h.Reachable {
			out["local_endpoint_error"] = "unreachable"
		}
	}
	writeJSON(w, 200, out)
}

func (s *PublicServer) speechModelForWrite(w http.ResponseWriter, r *http.Request) (speechModel, bool) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return speechModel{}, false
	}
	for _, model := range speechCatalog {
		if model.ID == r.PathValue("id") {
			return model, true
		}
	}
	writeError(w, r, 404, "NOT_FOUND", "unknown speech model")
	return speechModel{}, false
}

func (s *PublicServer) handleDownloadSpeechModel(w http.ResponseWriter, r *http.Request) {
	model, ok := s.speechModelForWrite(w, r)
	if !ok {
		return
	}
	p, _ := principalFromContext(r.Context())
	current, status := s.speech.start(model, p.UserID)
	current.LocalReady = s.speech.probeSpeech(r.Context()).ready(model.ID)
	writeJSON(w, status, current)
}

func (m *SpeechModelManager) start(model speechModel, user string) (speechModel, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.snapshot(model, m.stateFor(user))
	switch current.Status {
	case "ready", "in_use":
		return current, 200
	case "downloading":
		return current, 202
	}
	ctx, cancel := context.WithCancel(context.Background())
	job := &speechDownload{cancel: cancel, total: model.SizeBytes}
	m.jobs[model.ID] = job
	go m.download(ctx, model, job)
	return m.snapshot(model, m.stateFor(user)), 202
}

func (m *SpeechModelManager) download(ctx context.Context, model speechModel, job *speechDownload) {
	defer job.cancel()
	part := m.path(model) + ".part"
	err := m.stream(ctx, model, job, part)
	m.mu.Lock()
	defer m.mu.Unlock()
	// DELETE may have unlinked this job's open file and started another generation.
	if m.jobs[model.ID] != job {
		return
	}
	if err == nil {
		err = os.Rename(part, m.path(model))
	}
	if err != nil {
		_ = os.Remove(part)
		job.failure = "model download failed"
		var status *downloadHTTPError
		if errors.As(err, &status) {
			job.failure = status.Error()
		}
		return
	}
	delete(m.jobs, model.ID)
}

type downloadHTTPError struct{ status int }

func (e *downloadHTTPError) Error() string {
	return fmt.Sprintf("model host returned HTTP %d", e.status)
}

func (m *SpeechModelManager) stream(ctx context.Context, model speechModel, job *speechDownload, part string) error {
	// Initial URLs come exclusively from the compiled catalog (tests inject a loopback fixture).
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cmp.Or(m.urls[model.ID], model.DownloadURL), nil)
	if err != nil {
		return err
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return &downloadHTTPError{resp.StatusCode}
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		return errors.New("unexpected model content")
	}
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return err
	}
	m.mu.Lock()
	if ctx.Err() != nil {
		m.mu.Unlock()
		return ctx.Err()
	}
	if resp.ContentLength > 0 {
		job.total = resp.ContentLength
	}
	_ = os.Remove(part)
	f, err := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	m.mu.Unlock()
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 128<<10)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				return err
			}
			m.mu.Lock()
			job.bytes += int64(n)
			m.mu.Unlock()
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if job.bytes == 0 || resp.ContentLength >= 0 && job.bytes != resp.ContentLength {
		return io.ErrUnexpectedEOF
	}
	return f.Close()
}

func (s *PublicServer) handleActivateSpeechModel(w http.ResponseWriter, r *http.Request) {
	model, ok := s.speechModelForWrite(w, r)
	if !ok {
		return
	}
	var req struct {
		Language *string `json:"language"`
		Mode     string  `json:"mode"`
	}
	if decodeStrictJSON(r, &req, true) != nil {
		writeError(w, r, 400, "INVALID", "invalid speech settings")
		return
	}
	p, _ := principalFromContext(r.Context())
	m := s.speech
	h := m.probeSpeech(r.Context())
	m.mu.Lock()
	state := m.stateFor(p.UserID)
	if req.Mode == "" || req.Mode == "local" {
		if !h.ready(model.ID) && m.snapshot(model, state).Progress != 100 {
			m.mu.Unlock()
			writeError(w, r, 409, "CONFLICT", "download the model before activation")
			return
		}
		if model.Kind == "stt" {
			state.STT = model.ID
		} else {
			state.TTS = model.ID
		}
	} else if req.Mode != "browser" && req.Mode != "cloud" {
		m.mu.Unlock()
		writeError(w, r, 400, "INVALID", "invalid speech mode")
		return
	}
	if req.Language != nil {
		state.Language = cmp.Or(strings.TrimSpace(*req.Language), "auto")
	}
	users := maps.Clone(m.users)
	if users == nil {
		users = map[string]speechSelection{}
	}
	users[p.UserID] = state
	err := m.save(m.selection, users)
	current := m.availableModel(model, state, h)
	m.mu.Unlock()
	if err != nil {
		writeError(w, r, 500, "INTERNAL", "cannot persist speech selection")
		return
	}
	writeJSON(w, 200, current)
}

func (s *PublicServer) handleDeleteSpeechModel(w http.ResponseWriter, r *http.Request) {
	model, ok := s.speechModelForWrite(w, r)
	if !ok {
		return
	}
	p, _ := principalFromContext(r.Context())
	if !isAdminPrincipal(p) {
		owner := false
		if ps, ok := s.platformStore(); ok {
			users, err := ps.ListUsers(r.Context())
			owner = err == nil && len(users) == 1 && users[0].UserID == p.UserID
		}
		if !owner {
			writeError(w, r, 403, "FORBIDDEN", "only an administrator or sole account can remove shared models")
			return
		}
	}
	if err := s.speech.remove(model); err != nil {
		writeError(w, r, 500, "INTERNAL", "cannot remove speech model")
		return
	}
	w.WriteHeader(204)
}

func (m *SpeechModelManager) remove(model speechModel) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	clearModel := func(state speechSelection) speechSelection {
		if state.STT == model.ID {
			state.STT = ""
		}
		if state.TTS == model.ID {
			state.TTS = ""
		}
		return state
	}
	users := maps.Clone(m.users)
	for id, state := range users {
		users[id] = clearModel(state)
	}
	if err := m.save(clearModel(m.selection), users); err != nil {
		return err
	}
	if job := m.jobs[model.ID]; job != nil {
		job.cancel()
		delete(m.jobs, model.ID)
	}
	for _, path := range []string{m.path(model) + ".part", m.path(model)} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
