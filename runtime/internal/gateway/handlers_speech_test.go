package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type speechTestAuth struct{ marketTestAuth }

func (speechTestAuth) Authenticate(_ context.Context, auth string) (seams.Principal, error) {
	user := strings.TrimPrefix(auth, "Bearer ")
	role := "user"
	if user == "speech-admin" {
		role = "admin"
	}
	return seams.Principal{UserID: user, Role: role, Origin: seams.OriginHuman}, nil
}

type speechFixture struct {
	t       *testing.T
	server  *PublicServer
	handler http.Handler
	user    string
}

func newSpeechFixture(t *testing.T) *speechFixture {
	t.Helper()
	t.Setenv("LYON_SPEECH_MODELS_DIR", t.TempDir())
	t.Setenv("LYON_LOCAL_SPEECH_URL", "")
	t.Setenv("ALLOW_PRIVATE_LLM_ENDPOINTS", "true")
	box, err := secretbox.New(rand.Text() + rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	server := NewPublicServer(PublicConfig{Auth: speechTestAuth{}, SecretBox: box})
	return &speechFixture{t, server, server.Handler(), rand.Text()}
}

func (f *speechFixture) request(method, path, body string, status int) []byte {
	f.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+f.user)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != status {
		f.t.Fatalf("%s %s status %d, want %d", method, path, w.Code, status)
	}
	return w.Body.Bytes()
}

const speechModelsPath = "/v1/speech/models"
const speechProvidersPath = "/v1/speech/providers"

type speechReadProbe struct {
	io.Reader
	check func()
}

func (p speechReadProbe) Read(buf []byte) (int, error) {
	p.check()
	return p.Reader.Read(buf)
}

func TestSpeechBodyReadOutsideAccountLock(t *testing.T) {
	f := newSpeechFixture(t)
	t.Setenv("ALLOW_PRIVATE_SPEECH_ENDPOINTS", "true")
	lock := &f.server.accountLocks[int(sha256.Sum256([]byte(f.user))[0])%len(f.server.accountLocks)]
	path := speechProvidersPath
	for _, method := range []string{"POST", "PATCH"} {
		body := `{"name":"edited"}`
		if method == "POST" {
			body = `{"name":"test","protocol":"realtime_ws","base_url":"wss://example.org","api_key":"` + rand.Text() + `"}`
		}
		read := false
		r := httptest.NewRequest(method, path, speechReadProbe{strings.NewReader(body), func() {
			read = true
			if !lock.TryLock() {
				t.Fatalf("%s held account lock in Body.Read", method)
			}
			lock.Unlock()
		}})
		r.Header.Set("Authorization", "Bearer "+f.user)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		var provider speechProvider
		if !read || w.Code >= 300 || json.Unmarshal(w.Body.Bytes(), &provider) != nil || provider.ID == "" {
			t.Fatalf("%s status %d", method, w.Code)
		}
		path += "/" + provider.ID
	}
}

func (f *speechFixture) waitFor(status string, progress int) speechModel {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var list struct{ Models []speechModel }
		if json.Unmarshal(f.request("GET", speechModelsPath, "", 200), &list) != nil || len(list.Models) != 4 {
			f.t.Fatal("expected four speech models")
		}
		model := list.Models[0]
		if model.Status == status && model.Progress == progress {
			return model
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("got %s at %d%%, want %s at %d%%", model.Status, model.Progress, status, progress)
		}
		time.Sleep(time.Millisecond * 5)
	}
}

func TestSpeechSidecarActivationWithoutArchive(t *testing.T) {
	f := newSpeechFixture(t)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"models":{"sensevoice-small":{"installed":true,"loadable":true},"kokoro-zh":{"installed":true,"loadable":false}}}`)
	}))
	defer host.Close()
	t.Setenv("LYON_LOCAL_SPEECH_URL", host.URL)
	f.request("PUT", speechModelsPath+"/kokoro-zh/activate", "", 409)
	if m := f.waitFor("ready", 100); !m.LocalReady || m.Downloaded != 0 {
		t.Fatal(m)
	}
	m := waveDecode[speechModel](t, f.request("PUT", speechModelsPath+"/sensevoice-small/activate", `{"mode":"local"}`, 200))
	if !m.Active || !m.LocalReady || m.Status != "in_use" {
		t.Fatal(m)
	}
	f.server.speech = newSpeechModelManager()
	if !f.waitFor("in_use", 100).Active {
		t.Fatal("sidecar selection lost on restart")
	}
}

func TestSpeechModelLifecycle(t *testing.T) {
	f := newSpeechFixture(t)
	release := make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "8")
		io.WriteString(w, "abcd")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			io.WriteString(w, "efgh")
		case <-r.Context().Done():
		}
	}))
	defer host.Close()
	defer host.CloseClientConnections()
	m := f.server.speech
	m.urls = map[string]string{"sensevoice-small": host.URL}
	m.client = host.Client()
	path := speechModelsPath + "/sensevoice-small"
	f.waitFor("not_downloaded", 0)
	f.request("POST", speechModelsPath+"/invalid/download", "", 404)
	f.request("PUT", path+"/activate", "", 409)
	f.request("POST", path+"/download", "", 202)
	if f.waitFor("downloading", 50).Downloaded != 4 {
		t.Fatal("expected four bytes on disk")
	}
	f.request("POST", path+"/download", "", 202)
	f.request("PUT", path+"/activate", "", 409)
	file := m.path(speechCatalog[0])
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("partial download published")
	}
	close(release)
	f.waitFor("ready", 100)
	if data, err := os.ReadFile(file); err != nil || string(data) != "abcdefgh" {
		t.Fatal("incorrect weights on disk")
	}
	f.request("POST", path+"/download", "", 200)
	f.request("PUT", path+"/activate", `{"language":"zh"}`, 200)
	f.server.speech = newSpeechModelManager()
	if !f.waitFor("in_use", 100).Active || f.server.speech.stateFor(f.user).Language != "zh" {
		t.Fatal("selection not restored")
	}
	f.request("DELETE", path, "", 403)
	owner := f.user
	f.user = "speech-admin"
	f.request("DELETE", path, "", 204)
	f.user = owner
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("weights remain on disk")
	}
	f.waitFor("not_downloaded", 0)
	if newSpeechModelManager().stateFor(f.user).STT != "" {
		t.Fatal("selection not cleared")
	}
}

func TestSpeechDownloadCancelAndRetry(t *testing.T) {
	f := newSpeechFixture(t)
	f.user = "speech-admin"
	m := f.server.speech
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cancel":
			w.Header().Set("Content-Length", "2")
			io.WriteString(w, "x")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case "/fail":
			w.Header().Set("Content-Length", "2")
			io.WriteString(w, "x")
		default:
			io.WriteString(w, "done")
		}
	}))
	defer host.Close()
	defer host.CloseClientConnections()
	model := speechCatalog[0]
	path := speechModelsPath + "/" + model.ID
	for _, suffix := range []string{"/cancel", "/fail", "/retry"} {
		m.urls = map[string]string{model.ID: host.URL + suffix}
		f.request("POST", path+"/download", "", 202)
		switch suffix {
		case "/cancel":
			f.waitFor("downloading", 50)
			f.request("DELETE", path, "", 204)
			f.waitFor("not_downloaded", 0)
		case "/fail":
			if f.waitFor("error", 0).Error == "" {
				t.Fatal("expected download error")
			}
		default:
			f.waitFor("ready", 100)
		}
		if _, err := os.Stat(m.path(model) + ".part"); !os.IsNotExist(err) {
			t.Fatal("partial file left behind")
		}
	}
}

func TestSpeechProviderCRUD(t *testing.T) {
	f := newSpeechFixture(t)
	for _, protocol := range []string{doubao, cliRelay, "openai_compatible"} {
		t.Run(protocol, func(t *testing.T) {
			secret := rand.Text()
			req := map[string]any{"name": protocol, "protocol": protocol, "is_default": true}
			if protocol == doubao {
				req["access_token"] = secret
			} else {
				req["api_key"] = secret
				req["base_url"] = "https://example.org"
			}
			payload, _ := json.Marshal(req)
			created := f.request("POST", speechProvidersPath, string(payload), 201)
			var provider speechProvider
			if json.Unmarshal(created, &provider) != nil || provider.ID == "" || !provider.HasSecret || !strings.HasSuffix(provider.Hint, secret[len(secret)-4:]) {
				t.Fatal("invalid masked provider")
			}
			disk, err := os.ReadFile(f.server.speechProviderPath(f.user))
			if err != nil || bytes.Contains(disk, []byte(secret)) {
				t.Fatal("expected encrypted provider storage")
			}
			stored, err := f.server.speechProviders(f.user)
			if err != nil || len(stored) != 1 {
				t.Fatal("provider missing")
			}
			if value, err := f.server.secretBox.Decrypt(stored[0].SecretEnc); err != nil || value != secret {
				t.Fatal("credential did not round trip")
			}
			listed := f.request("GET", speechProvidersPath, "", 200)
			for _, data := range [][]byte{created, listed} {
				for _, bad := range []string{secret, "api_key", "access_token", "secret_enc"} {
					if bytes.Contains(data, []byte(bad)) {
						t.Fatal("credential leak")
					}
				}
			}
			path := speechProvidersPath + "/" + provider.ID
			field := "api_key"
			if protocol == doubao {
				field = "access_token"
			}
			rotated := rand.Text()
			patch, _ := json.Marshal(map[string]any{field: rotated, "name": "edited", "voice": "voice", "stt_model": "in", "tts_model": "out", "app_id": "app", "asr_resource_id": "asr", "tts_resource_id": "tts", "is_default": false})
			raw := f.request("PATCH", path, string(patch), 200)
			updated, _ := f.server.speechProviders(f.user)
			if len(updated) != 1 || updated[0].STTModel != "in" || updated[0].TTSModel != "out" || updated[0].ASRResourceID != "asr" || updated[0].TTSResourceID != "tts" || updated[0].AppID != "app" || updated[0].Default || bytes.Contains(raw, []byte(rotated)) {
				t.Fatal("patch failed")
			}
			if v, err := f.server.secretBox.Decrypt(updated[0].SecretEnc); err != nil || v != rotated {
				t.Fatal("rotation failed")
			}
			owner := f.user
			f.user = rand.Text()
			if bytes.Contains(f.request("GET", speechProvidersPath, "", 200), []byte(provider.ID)) {
				t.Fatal("cross-user read")
			}
			f.request("DELETE", path, "", 404)
			f.user = owner
			f.request("DELETE", path, "", 204)
			f.request("DELETE", path, "", 404)
		})
	}
}
