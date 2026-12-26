package gateway_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestDistinctProviderCreatesAndEndpointRotation(t *testing.T) {
	e := newTestEnv(t)
	save := func(name, base, id, key string) seams.LLMProvider {
		t.Helper()
		resp, raw := doJSON(t, "POST", e.pubURL+"/v1/providers", e.adminToken, map[string]any{"scope": "GLOBAL", "name": name, "base_url": base, "provider_id": id, "api_key": key, "model_ids": []string{"model"}})
		var out struct {
			Provider seams.LLMProvider `json:"provider"`
		}
		if resp.StatusCode != 201 || json.Unmarshal(raw, &out) != nil || out.Provider.ProviderID == "" {
			t.Fatalf("provider save: %d", resp.StatusCode)
		}
		return out.Provider
	}
	a := save("上海", "http://127.0.0.1:3001", "", "fixture")
	b := save("北京", "http://127.0.0.1:3002", "", "")
	if a.ProviderID == b.ProviderID || a.Slug == b.Slug || b.KeyHint != "" || a.KeyHint == "" {
		t.Fatal("provider collision")
	}
	save("上海", "http://127.0.0.1:3003", a.ProviderID, "")
	rows, err := e.repo.ListLLMProviders(t.Context(), "u_admin", false)
	if err != nil || len(rows) != 2 {
		t.Fatal("unexpected provider count")
	}
	for _, row := range rows {
		if row.APIKeyEnc != "" || row.KeyHint != "" {
			t.Fatal("credential followed changed URL")
		}
	}
}

func TestPhase1_DynamicModelsProbeSSRFAndHotReload(t *testing.T) {
	// Fake OpenAI-compatible upstream server
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer sk-upstream-secret-9999" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"bad key"}`))
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "deepseek-chat", "owned_by": "deepseek"},
					{"id": "deepseek-reasoner", "owned_by": "deepseek"},
				},
			})
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"pong-from-dynamic\"}}]}\n\ndata: [DONE]\n\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	env := newTestEnv(t)

	// 1. Regular user MUST be blocked by SSRF guard from probing localhost/private IP
	resp, raw := doJSON(t, http.MethodPost, env.pubURL+"/v1/providers/probe", env.humanToken, map[string]any{
		"base_url": upstream.URL + "/v1",
		"api_key":  "sk-upstream-secret-9999",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected SSRF 403 for regular user probing localhost, got %d: %s", resp.StatusCode, raw)
	}

	// 2. Admin CAN probe private/local endpoints and auto-discover models
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/providers/probe", env.adminToken, map[string]any{
		"base_url": upstream.URL + "/v1",
		"api_key":  "sk-upstream-secret-9999",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"deepseek-chat"`) {
		t.Fatalf("admin probe failed: %d %s", resp.StatusCode, raw)
	}

	// 3. Admin registers GLOBAL provider + models (key encrypted at rest, never echoed)
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/providers", env.adminToken, map[string]any{
		"name":              "DeepSeek Test",
		"slug":              "deepseek",
		"preset":            "deepseek",
		"scope":             "GLOBAL",
		"base_url":          upstream.URL + "/v1",
		"api_key":           "sk-upstream-secret-9999",
		"model_ids":         []string{"deepseek-chat", "deepseek-reasoner"},
		"set_default_model": "deepseek-chat",
		"context_window":    64000,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register provider failed: %d %s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "sk-upstream-secret-9999") {
		t.Fatalf("plaintext API key leaked in response: %s", raw)
	}

	// 4. Regular user immediately sees GLOBAL models in GET /v1/models (namespaced deepseek/deepseek-chat)
	resp, raw = doJSON(t, http.MethodGet, env.pubURL+"/v1/models", env.humanToken, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"deepseek/deepseek-chat"`) {
		t.Fatalf("GET /v1/models missing global model: %d %s", resp.StatusCode, raw)
	}

	// 5. StreamChat routes dynamically to the registered upstream with decrypted key!
	out, err := env.cp.InternalAI.Models().StreamChat(t.Context(), seams.ModelReq{
		UserID:   "u_alice",
		ThreadID: "th_test",
		Model:    "deepseek/deepseek-chat",
		Messages: []seams.ChatMessage{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil || !strings.Contains(out.Text, "pong-from-dynamic") {
		t.Fatalf("dynamic StreamChat failed: out=%+v err=%v", out, err)
	}

	// 6. Regular user cannot delete GLOBAL model (403); Admin can delete it (204)
	delURL := env.pubURL + "/v1/models?id=" + url.QueryEscape("deepseek/deepseek-reasoner")
	resp, _ = doJSON(t, http.MethodDelete, delURL, env.humanToken, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for regular user deleting GLOBAL model, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodDelete, delURL, env.adminToken, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 for admin deleting GLOBAL model, got %d", resp.StatusCode)
	}
}
