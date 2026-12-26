package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/model"
	"github.com/king-ly01/lyon-core/internal/netguard"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type providerPreset struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	BaseURL       string   `json:"base_url"`
	APIType       string   `json:"api_type"`
	RequiresKey   bool     `json:"requires_key"`
	AdminOnly     bool     `json:"admin_only,omitempty"`
	Description   string   `json:"description"`
	DefaultModels []string `json:"default_models,omitempty"`
}

var builtInProviderPresets = []providerPreset{
	{ID: "openai", Name: "OpenAI", BaseURL: "https://api.openai.com/v1", APIType: "responses", RequiresKey: true, Description: "OpenAI 官方 API (Chat / Responses)", DefaultModels: []string{"gpt-4o", "gpt-4o-mini", "o3-mini"}},
	{ID: "deepseek", Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", APIType: "chat", RequiresKey: true, Description: "DeepSeek 官方 OpenAI 兼容 API", DefaultModels: []string{"deepseek-chat", "deepseek-reasoner"}},
	{ID: "openrouter", Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1", APIType: "chat", RequiresKey: true, Description: "OpenRouter 多模型聚合网关", DefaultModels: []string{"anthropic/claude-sonnet-4", "openai/gpt-4o", "google/gemini-2.5-pro"}},
	{ID: "gemini", Name: "Google Gemini (OpenAI 兼容)", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", APIType: "chat", RequiresKey: true, Description: "Google Gemini 官方 OpenAI 兼容端点", DefaultModels: []string{"gemini-2.5-pro", "gemini-2.5-flash"}},
	{ID: "siliconflow", Name: "SiliconFlow 硅基流动", BaseURL: "https://api.siliconflow.cn/v1", APIType: "chat", RequiresKey: true, Description: "国内高速 OpenAI 兼容推理网关", DefaultModels: []string{"deepseek-ai/DeepSeek-V3", "Qwen/Qwen2.5-Coder-32B-Instruct"}},
	{ID: "ollama", Name: "Ollama / 本地网关", BaseURL: "http://127.0.0.1:11434/v1", APIType: "chat", RequiresKey: false, AdminOnly: true, Description: "内网自建 Ollama / vLLM（仅管理员可配内网地址）"},
	{ID: "custom", Name: "Custom OpenAI-Compatible", BaseURL: "", APIType: "chat", RequiresKey: true, Description: "任意第三方 OpenAI 兼容中转站 / 私有网关"},
}

var providerSlugRe = regexp.MustCompile(`[^a-z0-9_-]+`)

func normalizeProviderSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = providerSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "custom"
	}
	if len(s) > 32 {
		s = s[:32]
	}
	return s
}

func allowPrivateLLMEndpoints(isAdmin bool) bool {
	return isAdmin || strings.EqualFold(strings.TrimSpace(os.Getenv("ALLOW_PRIVATE_LLM_ENDPOINTS")), "true")
}

func validateProviderBaseURL(ctx context.Context, rawURL string, isAdmin bool) error {
	u, err := netguard.ValidateURL(rawURL)
	if err != nil {
		return err
	}
	// SSRF defense: regular users cannot probe/register loopback, RFC1918, ClusterIP, or metadata hosts.
	if !allowPrivateLLMEndpoints(isAdmin) {
		if _, err := netguard.CheckHostAllowed(ctx, nil, u.Hostname()); err != nil {
			return fmt.Errorf("%w: private/local LLM endpoints require admin role", seams.ErrForbidden)
		}
	}
	return nil
}

func (s *PublicServer) triggerModelReload(ctx context.Context) {
	if rp, ok := s.models.(seams.ReloadableModelProvider); ok && rp != nil {
		_ = rp.NotifyReload(ctx)
	}
}

// GET /v1/providers/presets
func (s *PublicServer) handleListProviderPresets(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	isAdmin := isAdminPrincipal(p)
	out := make([]providerPreset, 0, len(builtInProviderPresets))
	for _, pr := range builtInProviderPresets {
		if pr.AdminOnly && !isAdmin {
			continue
		}
		out = append(out, pr)
	}
	writeJSON(w, http.StatusOK, map[string]any{"presets": out})
}

// POST /v1/providers/probe — tests connectivity & auto-discovers models (SSRF-checked, zero persistence)
func (s *PublicServer) handleProbeProvider(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	var req struct {
		BaseURL   string `json:"base_url"`
		APIKey    string `json:"api_key"`
		APIType   string `json:"api_type"`
		TestModel string `json:"test_model"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	req.BaseURL = strings.TrimSpace(req.BaseURL)
	if req.BaseURL == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "base_url is required")
		return
	}
	if err := validateProviderBaseURL(r.Context(), req.BaseURL, isAdminPrincipal(p)); err != nil {
		mapError(w, r, err)
		return
	}

	probeCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	apiType := cmp.Or(strings.ToLower(strings.TrimSpace(req.APIType)), "chat")
	client := model.NewClient(req.BaseURL, strings.TrimSpace(req.APIKey), apiType, "en")
	if !allowPrivateLLMEndpoints(isAdminPrincipal(p)) {
		client.HTTPClient = netguard.NewSSRFProtectedClient(15*time.Second, nil)
	}

	started := time.Now()
	modelsList, listErr := client.ListModels(probeCtx)
	latencyMs := time.Since(started).Milliseconds()

	if listErr == nil {
		ids := make([]string, 0, len(modelsList))
		for _, m := range modelsList {
			if id := strings.TrimSpace(m.ID); id != "" {
				ids = append(ids, id)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                true,
			"method":            "models_list",
			"latency_ms":        latencyMs,
			"discovered_models": ids,
		})
		return
	}

	// Fallback: if upstream disables GET /v1/models and caller provided test_model, run a lightweight chat ping.
	if testModel := strings.TrimSpace(req.TestModel); testModel != "" {
		pingStart := time.Now()
		_, pingErr := client.StreamChat(probeCtx, model.ChatRequest{
			Model:    testModel,
			Messages: []model.Message{{Role: "user", Content: "Reply with OK"}},
		}, nil)
		pingMs := time.Since(pingStart).Milliseconds()
		if pingErr == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                true,
				"method":            "chat_ping",
				"latency_ms":        pingMs,
				"discovered_models": []string{testModel},
				"note":              "upstream /v1/models unavailable; verified via chat ping",
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         false,
			"method":     "chat_ping",
			"latency_ms": pingMs,
			"error":      pingErr.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                false,
		"method":            "models_list",
		"latency_ms":        latencyMs,
		"discovered_models": []string{},
		"error":             listErr.Error(),
	})
}

// GET /v1/providers
func (s *PublicServer) handleListProviders(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	ps, ok := s.platformStore()
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"providers": []seams.LLMProvider{}})
		return
	}
	list, err := ps.ListLLMProviders(r.Context(), p.UserID, false)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if list == nil {
		list = []seams.LLMProvider{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": list})
}

// POST /v1/providers — register/update a provider + its enabled models (encrypted at rest, hot-reloaded)
func (s *PublicServer) handleUpsertProvider(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "provider store unavailable")
		return
	}
	type modelSpec struct {
		UpstreamModel string `json:"upstream_model"`
		DisplayName   string `json:"display_name"`
		ContextWindow int    `json:"context_window"`
		IsDefault     bool   `json:"is_default"`
	}
	var req struct {
		Name            string      `json:"name"`
		Slug            string      `json:"slug"`
		ProviderID      string      `json:"provider_id"`
		Preset          string      `json:"preset"`
		Scope           string      `json:"scope"` // USER | GLOBAL (admin only)
		BaseURL         string      `json:"base_url"`
		APIType         string      `json:"api_type"` // chat | responses
		APIKey          string      `json:"api_key"`
		Models          []modelSpec `json:"models"`
		ModelIDs        []string    `json:"model_ids"`
		SetDefaultModel string      `json:"set_default_model"`
		ContextWindow   int         `json:"context_window"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.BaseURL = strings.TrimSpace(req.BaseURL)
	if req.Name == "" || req.BaseURL == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "name and base_url are required")
		return
	}
	scope := cmp.Or(strings.ToUpper(strings.TrimSpace(req.Scope)), "USER")
	if scope != "USER" && scope != "GLOBAL" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "scope must be USER or GLOBAL")
		return
	}
	if scope == "GLOBAL" && !isAdminPrincipal(p) {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "only administrators can configure GLOBAL providers")
		return
	}
	allowPrivate := isAdminPrincipal(p) && scope == "GLOBAL"
	if err := validateProviderBaseURL(r.Context(), req.BaseURL, allowPrivate); err != nil {
		if isAdminPrincipal(p) && scope != "GLOBAL" && errors.Is(err, seams.ErrForbidden) {
			writeError(w, r, http.StatusForbidden, "FORBIDDEN", "private/local LLM endpoints require GLOBAL scope (or ALLOW_PRIVATE_LLM_ENDPOINTS=true)")
			return
		}
		mapError(w, r, err)
		return
	}

	var encKey, hint string
	if strings.TrimSpace(req.APIKey) != "" {
		if s.secretBox == nil {
			writeError(w, r, http.StatusInternalServerError, "INTERNAL", "credential encryption box unavailable")
			return
		}
		var err error
		encKey, err = s.secretBox.Encrypt(strings.TrimSpace(req.APIKey))
		if err != nil {
			mapError(w, r, err)
			return
		}
		hint = secretbox.MaskSecret(req.APIKey)
	}
	slug := normalizeProviderSlug(cmp.Or(req.Slug, req.Name))
	providers, err := ps.ListLLMProviders(r.Context(), p.UserID, false)
	if err != nil {
		mapError(w, r, err)
		return
	}
	used := map[string]bool{}
	found := false
	for _, old := range providers {
		used[old.Slug] = true
		if old.ProviderID == req.ProviderID && old.UserID == p.UserID && old.Scope == scope {
			found = true
			slug = old.Slug
		}
	}
	if req.ProviderID != "" && !found {
		mapError(w, r, seams.ErrNotFound)
		return
	}
	if !found {
		if used[slug] {
			slug = slug[:min(len(slug), 19)] + "-" + uuid.NewString()[24:]
		}
		req.ProviderID = "prv_" + uuid.NewString()
	}
	savedProv, err := ps.UpsertLLMProvider(r.Context(), seams.LLMProvider{
		ProviderID: req.ProviderID,
		UserID:     p.UserID,
		Scope:      scope,
		Slug:       slug,
		Name:       req.Name,
		Preset:     cmp.Or(strings.ToLower(strings.TrimSpace(req.Preset)), "custom"),
		BaseURL:    req.BaseURL,
		APIType:    cmp.Or(strings.ToLower(strings.TrimSpace(req.APIType)), "chat"),
		APIKeyEnc:  encKey,
		KeyHint:    hint,
		Enabled:    true,
	})
	if err != nil {
		mapError(w, r, err)
		return
	}

	specs := req.Models
	for _, mid := range req.ModelIDs {
		mid = strings.TrimSpace(mid)
		if mid != "" {
			specs = append(specs, modelSpec{UpstreamModel: mid, ContextWindow: req.ContextWindow})
		}
	}
	now := time.Now().UTC()
	savedModels := make([]seams.LLMModel, 0, len(specs))
	for _, ms := range specs {
		up := strings.TrimSpace(ms.UpstreamModel)
		if up == "" {
			continue
		}
		namespacedID := savedProv.Slug + "/" + up
		isDef := ms.IsDefault || (req.SetDefaultModel != "" && (req.SetDefaultModel == up || req.SetDefaultModel == namespacedID))
		cw := ms.ContextWindow
		if cw <= 0 {
			cw = cmp.Or(req.ContextWindow, 128000)
		}
		sm, err := ps.UpsertLLMModel(r.Context(), seams.LLMModel{
			ModelID:        namespacedID,
			ProviderID:     savedProv.ProviderID,
			UserID:         p.UserID,
			Scope:          scope,
			UpstreamModel:  up,
			DisplayName:    cmp.Or(strings.TrimSpace(ms.DisplayName), up),
			ContextWindow:  cw,
			IsDefault:      isDef,
			Enabled:        true,
			LastVerifiedAt: &now,
		})
		if err != nil {
			mapError(w, r, err)
			return
		}
		savedModels = append(savedModels, *sm)
	}

	s.triggerModelReload(r.Context())
	writeJSON(w, http.StatusCreated, map[string]any{
		"provider": savedProv,
		"models":   savedModels,
	})
}

// DELETE /v1/providers/{pid}
func (s *PublicServer) handleDeleteProvider(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "provider store unavailable")
		return
	}
	pid := strings.TrimSpace(r.PathValue("pid"))
	if err := ps.DeleteLLMProvider(r.Context(), p.UserID, pid, isAdminPrincipal(p)); err != nil {
		mapError(w, r, err)
		return
	}
	s.triggerModelReload(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// PATCH /v1/models/{id}/default (also supports query param ?id= for namespaced provider/model IDs)
func (s *PublicServer) handleSetDefaultModel(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "provider store unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if q := strings.TrimSpace(r.URL.Query().Get("id")); q != "" {
		id = q
	}
	if id == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "model id is required")
		return
	}
	if err := ps.SetDefaultLLMModel(r.Context(), p.UserID, id, isAdminPrincipal(p)); err != nil {
		mapError(w, r, err)
		return
	}
	s.triggerModelReload(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"default_model": id})
}

// DELETE /v1/models/{id} (supports query ?id= for namespaced IDs containing '/')
func (s *PublicServer) handleDeleteModel(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "provider store unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if q := strings.TrimSpace(r.URL.Query().Get("id")); q != "" {
		id = q
	}
	if id == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "model id is required")
		return
	}
	if err := ps.DeleteLLMModel(r.Context(), p.UserID, id, isAdminPrincipal(p)); err != nil {
		if errors.Is(err, seams.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "NOT_FOUND", "model not found (built-in env models cannot be deleted via API)")
			return
		}
		mapError(w, r, err)
		return
	}
	s.triggerModelReload(r.Context())
	w.WriteHeader(http.StatusNoContent)
}
