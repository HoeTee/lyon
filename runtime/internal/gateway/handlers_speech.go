package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type speechModel struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Engine      string   `json:"engine"`
	Quality     string   `json:"quality"`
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
	{ID: "kokoro-zh", Name: "Kokoro 82M (ZH/EN)", Kind: "tts", Engine: "sherpa-onnx", Quality: "Very good", SizeBytes: 168000000,
		Languages: []string{"zh", "en"}, Description: "Natural Chinese & English local speech synthesis.",
		DownloadURL: "https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/kokoro-multi-lang-v1_1.tar.bz2"},
}

type speechSelection struct {
	STT      string `json:"active_stt"`
	TTS      string `json:"active_tts"`
	Language string `json:"language"`
}

type speechDownload struct {
	cancel       context.CancelFunc
	bytes, total int64
	failure      string
}

type SpeechModelManager struct {
	probeMu     sync.Mutex
	probeURL    string
	probeExpiry time.Time
	probeReady  bool
	mu          sync.Mutex
	dir         string
	client      *http.Client
	urls        map[string]string
	jobs        map[string]*speechDownload
	selection   speechSelection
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
		var state speechSelection
		if json.Unmarshal(data, &state) == nil {
			m.selection = state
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

func (m *SpeechModelManager) save(state speechSelection) error {
	if err := saveSpeechJSON(filepath.Join(m.dir, "state.json"), state); err != nil {
		return err
	}
	m.selection = state
	return nil
}

func localSpeechURL() string { return strings.TrimSpace(os.Getenv("LYON_LOCAL_SPEECH_URL")) }

// Keep network waits outside the model selection and download lock.
func (m *SpeechModelManager) endpointReady(ctx context.Context) (bool, string) {
	base := strings.TrimRight(localSpeechURL(), "/")
	if base == "" {
		return false, "not_configured"
	}
	m.probeMu.Lock()
	defer m.probeMu.Unlock()
	if base != m.probeURL || time.Now().After(m.probeExpiry) {
		ready := probeSpeech(ctx, strings.TrimSuffix(base, "/v1"))
		if ctx.Err() != nil {
			return false, "unreachable"
		}
		m.probeReady, m.probeURL, m.probeExpiry = ready, base, time.Now().Add(10*time.Second)
	}
	if !m.probeReady {
		return false, "unreachable"
	}
	return true, ""
}

func probeSpeech(parent context.Context, base string) bool {
	ctx, cancel := context.WithTimeout(parent, 1500*time.Millisecond)
	defer cancel()
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, suffix := range []string{"/health", "/v1/models"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+suffix, nil)
		if err != nil || req.URL.User != nil || req.URL.RawQuery != "" || req.URL.Fragment != "" {
			return false
		}
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			return resp.StatusCode == 200
		}
	}
	return false
}

func (m *SpeechModelManager) path(model speechModel) string {
	return filepath.Join(m.dir, filepath.Base(model.DownloadURL))
}

// Call under mu. Only published, nonempty files count as available to the runner.
func (m *SpeechModelManager) snapshot(model speechModel) speechModel {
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
		model.Status = "ready"
		model.Progress = 100
		model.Downloaded = file.Size()
		model.Active = model.Kind == "stt" && model.ID == m.selection.STT || model.Kind == "tts" && model.ID == m.selection.TTS
		if model.Active {
			model.Status = "in_use"
		}
	}
	return model
}

func (s *PublicServer) handleSpeechModels(w http.ResponseWriter, r *http.Request) {
	m := s.speech
	ready, reason := m.endpointReady(r.Context())
	m.mu.Lock()
	var models []speechModel
	var stt, tts string
	for _, item := range speechCatalog {
		model := m.snapshot(item)
		model.LocalReady = ready
		models = append(models, model)
		if model.Active {
			if model.Kind == "stt" {
				stt = model.ID
			} else {
				tts = model.ID
			}
		}
	}
	language := m.selection.Language
	m.mu.Unlock()
	out := map[string]any{"models": models, "active_stt_id": stt, "active_tts_id": tts, "language": language, "local_endpoint_ready": ready}
	if reason != "" {
		out["local_endpoint_error"] = reason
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
	current, status := s.speech.start(model)
	current.LocalReady, _ = s.speech.endpointReady(r.Context())
	writeJSON(w, status, current)
}

func (m *SpeechModelManager) start(model speechModel) (speechModel, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.snapshot(model)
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
	return m.snapshot(model), 202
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
		Language string `json:"language"`
	}
	if decodeStrictJSON(r, &req, true) != nil {
		writeError(w, r, 400, "INVALID", "invalid speech settings")
		return
	}
	m := s.speech
	m.mu.Lock()
	if m.snapshot(model).Progress != 100 {
		m.mu.Unlock()
		writeError(w, r, 409, "CONFLICT", "download the model before activation")
		return
	}
	state := m.selection
	if model.Kind == "stt" {
		state.STT = model.ID
	} else {
		state.TTS = model.ID
	}
	state.Language = cmp.Or(strings.TrimSpace(req.Language), state.Language)
	err := m.save(state)
	current := m.snapshot(model)
	m.mu.Unlock()
	if err != nil {
		writeError(w, r, 500, "INTERNAL", "cannot persist speech selection")
		return
	}
	current.LocalReady, _ = m.endpointReady(r.Context())
	writeJSON(w, 200, current)
}

func (s *PublicServer) handleDeleteSpeechModel(w http.ResponseWriter, r *http.Request) {
	model, ok := s.speechModelForWrite(w, r)
	if !ok {
		return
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
	state := m.selection
	if state.STT == model.ID {
		state.STT = ""
	}
	if state.TTS == model.ID {
		state.TTS = ""
	}
	if state != m.selection {
		if err := m.save(state); err != nil {
			return err
		}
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
