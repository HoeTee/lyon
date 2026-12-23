package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/model"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestDynamicRegistryDefaultModelResolutionAvoidsUnconfiguredBase(t *testing.T) {
	t.Setenv("ALLOW_PRIVATE_LLM_ENDPOINTS", "true")
	ctx := context.Background()

	var baseHits atomic.Int32
	baseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		baseHits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"Missing API key"}}`))
	}))
	defer baseSrv.Close()

	var userHits atomic.Int32
	var gotUpstreamModel string
	userSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userHits.Add(1)
		if r.Header.Get("Authorization") != "Bearer sk-user-real-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"Missing API key"}}`))
			return
		}
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotUpstreamModel = body.Model
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"resolved cleanly"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	defer userSrv.Close()

	repo := memory.New()
	box, err := secretbox.New("test-dynamic-registry-secret-32b")
	if err != nil {
		t.Fatalf("secretbox: %v", err)
	}
	encKey, err := box.Encrypt("sk-user-real-key")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}

	// User connected a provider & model, WITHOUT explicitly toggling is_default=true.
	prov, err := repo.UpsertLLMProvider(ctx, seams.LLMProvider{
		ProviderID: "prov_u1",
		UserID:     "u1",
		Scope:      "USER",
		Slug:       "openai",
		Name:       "My OpenAI",
		BaseURL:    userSrv.URL + "/v1",
		APIType:    "chat",
		APIKeyEnc:  encKey,
		KeyHint:    "sk-...key",
		Enabled:    true,
	})
	if err != nil {
		t.Fatalf("UpsertLLMProvider: %v", err)
	}
	if _, err := repo.UpsertLLMModel(ctx, seams.LLMModel{
		ModelUID:      "mu_1",
		ProviderID:    prov.ProviderID,
		UserID:        "u1",
		Scope:         "USER",
		ModelID:       "openai/gpt-4.1",
		UpstreamModel: "gpt-4.1",
		DisplayName:   "GPT 4.1",
		IsDefault:     false,
		Enabled:       true,
	}); err != nil {
		t.Fatalf("UpsertLLMModel: %v", err)
	}

	// Unconfigured base adapter (no API key) that would return HTTP 401 if hit!
	baseClient := model.NewClient(baseSrv.URL+"/v1", "", "chat", "en")
	baseAdapter := NewAdapter(baseClient, ModelEntry{
		Info:   seams.ModelInfo{ID: "default", Provider: "env", API: "chat"},
		Client: baseClient,
	})

	reg := NewDynamicRegistry(baseAdapter, repo, box, nil)

	if got := reg.DefaultModelForUser(ctx, "u1"); got != "openai/gpt-4.1" {
		t.Fatalf("DefaultModelForUser(u1) = %q, want openai/gpt-4.1", got)
	}

	resp, err := reg.StreamChat(ctx, seams.ModelReq{
		UserID:   "u1",
		ThreadID: "th_1",
		Model:    "default",
		Messages: []seams.ChatMessage{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("StreamChat(\"default\") failed: %v", err)
	}
	if resp.Text != "resolved cleanly" {
		t.Fatalf("unexpected response text: %q", resp.Text)
	}
	if gotUpstreamModel != "gpt-4.1" {
		t.Fatalf("expected upstream model gpt-4.1, got %q", gotUpstreamModel)
	}
	if baseHits.Load() != 0 {
		t.Fatalf("expected unconfigured base provider NOT to be called, got %d hits", baseHits.Load())
	}
	if userHits.Load() != 1 {
		t.Fatalf("expected user provider called once, got %d hits", userHits.Load())
	}
}
