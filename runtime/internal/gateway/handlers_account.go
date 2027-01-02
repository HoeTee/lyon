package gateway

import (
	"cmp"
	"context"
	"crypto/sha256"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/king-ly01/lyon-core/internal/core"
	"github.com/king-ly01/lyon-core/internal/desktopconfig"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type invalid string

func isInvalid(err error) bool  { _, ok := err.(invalid); return ok }
func (e invalid) Error() string { return string(e) }

// Serialize account read-modify-write operations without retaining per-user state.
func (s *PublicServer) lockAccount(uid string) func() {
	lock := &s.accountLocks[int(sha256.Sum256([]byte(uid))[0])%len(s.accountLocks)]
	lock.Lock()
	return lock.Unlock
}

func (s *PublicServer) accountSession(ctx context.Context, uid, sid string) (*seams.Session, error) {
	if sid != "" {
		return s.repo.GetSession(ctx, uid, sid)
	}
	sessions, err := s.repo.ListSessions(ctx, uid)
	if err != nil {
		return nil, err
	}
	for _, sess := range sessions {
		if sess.Status == "OPEN" {
			return &sess, nil
		}
	}
	return nil, seams.ErrNotFound
}

func (s *PublicServer) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	search := "fallback_free"
	if os.Getenv("WEB_SEARCH_API_KEY") != "" || os.Getenv("SEARXNG_URL") != "" {
		search = "configured"
	}
	if os.Getenv("LYON_WEBSEARCH_PROVIDER") == "mock" {
		search = "unavailable"
	}
	writeJSON(w, 200, map[string]any{
		"api_major": 1, "contract_version": "1.1.0", "runtime_version": "4.6.0",
		"features": map[string]bool{"point_context": true, "reply_to": true, "cloud_desktop": desktopconfig.Enabled(), "message_request_id": true, "message_reactions": true, "speech_provider_patch": true, "speech_provider_test": true, "voice_call_v2": true, "peer_bots": true, "swarm": true, "local": true, "cloud": true, "inbox": true, "project_threads": true, "user_feed": true, "memories": true, "schedules": true, "webhooks": true, "history": true, "turn_options": true, "voice_mode": true, "realtime_ws": true, "session_delete": true, "cookie_auth": true, "market_source_url": true, "dedicated_speech": true, "per_bot_bundles": true, "bot_templates": true},
		"routing":  map[string]string{"default_model": cmp.Or(strings.TrimSpace(os.Getenv("LLM_DEFAULT_MODEL")), "lyon-mock-1"), "vision": "unknown", "web_search": search},
		"budgets":  map[string]int{"max_steps": core.DefaultMaxStepsPerTurn, "max_tool_calls": 256},
		"streams":  map[string]any{"user_feed": true, "delta_resume": true, "usage_counters": 5},
	})
}

func (s *PublicServer) handlePrimaryBot(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := principalFromContext(ctx)
	if err := s.requireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	var req struct {
		RequestID string `json:"request_id"`
		BotID     string `json:"bot_id"`
	}
	if decodeStrictJSON(r, &req, false) != nil || req.BotID == "" {
		writeError(w, r, 400, "INVALID", "bot_id required")
		return
	}
	defer s.lockAccount(p.UserID)()
	if err := s.repo.SetPrimaryBot(ctx, p.UserID, req.BotID); err != nil {
		mapError(w, r, err)
		return
	}
	bot, err := s.repo.GetBot(ctx, p.UserID, req.BotID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	s.appendSessionFeed(ctx, p.UserID, bot.SessionID, "bot.updated", map[string]any{"bot_id": bot.BotID, "is_primary": true})
	writeJSON(w, 200, bot)
}

func (s *PublicServer) handleProjectThread(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := principalFromContext(ctx)
	var req struct {
		RequestID string `json:"request_id"`
		SessionID string `json:"session_id"`
		Key       string `json:"workspace_binding_key"`
	}
	if decodeStrictJSON(r, &req, false) != nil || req.SessionID == "" || strings.TrimSpace(req.Key) == "" {
		writeError(w, r, 400, "INVALID", "session_id and workspace_binding_key required")
		return
	}
	th, err := s.repo.GetOrCreateProjectThread(ctx, p.UserID, req.SessionID, r.PathValue("bid"), req.Key)
	if err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, 200, th)
}

func (s *PublicServer) handleMemories(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := principalFromContext(ctx)
	id := r.PathValue("mid")
	if r.Method == http.MethodGet {
		q := r.URL.Query()
		kinds := q["kind"]
		for _, kind := range kinds {
			if kind != "FACT" && kind != "RULE" {
				writeError(w, r, 400, "INVALID", "expected FACT or RULE")
				return
			}
		}
		items, err := s.repo.ListUserMemories(ctx, p.UserID, q.Get("scope"), q.Get("bot_id"), q.Get("q"), 200, kinds...)
		if err != nil {
			mapError(w, r, err)
			return
		}
		if items == nil {
			items = []seams.UserMemory{}
		}
		writeJSON(w, 200, map[string]any{"memories": items})
		return
	}
	defer s.lockAccount(p.UserID)()
	if r.Method == http.MethodDelete {
		if err := s.repo.DeleteUserMemory(ctx, p.UserID, id); err != nil {
			mapError(w, r, err)
			return
		}
		w.WriteHeader(204)
		return
	}
	var req struct {
		RequestID string  `json:"request_id"`
		Scope     *string `json:"scope"`
		BotID     *string `json:"bot_id"`
		Kind      *string `json:"kind"`
		Key       *string `json:"key"`
		Content   *string `json:"content"`
		Expected  *int64  `json:"expected_revision"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, 400, "INVALID", err.Error())
		return
	}
	m := seams.UserMemory{UserID: p.UserID, Scope: "USER"}
	status := 201
	if id != "" {
		items, err := s.repo.ListUserMemories(ctx, p.UserID, "", "", "", 0)
		if err != nil {
			mapError(w, r, err)
			return
		}
		for _, item := range items {
			if item.MemoryID == id {
				m = item
				break
			}
		}
		if m.MemoryID == "" {
			mapError(w, r, seams.ErrNotFound)
			return
		}
		if req.Expected != nil && *req.Expected != m.Revision {
			mapError(w, r, seams.ErrConflict)
			return
		}
		status = 200
	}
	if req.Kind != nil {
		if *req.Kind != "FACT" && *req.Kind != "RULE" {
			writeError(w, r, 400, "INVALID", "expected FACT or RULE")
			return
		}
		m.Kind = *req.Kind
	}
	if req.Scope != nil {
		m.Scope = cmp.Or(strings.ToUpper(*req.Scope), "USER")
	}
	if req.BotID != nil {
		m.BotID = *req.BotID
	}
	if req.Key != nil {
		m.Key = strings.TrimSpace(*req.Key)
	}
	if req.Content != nil {
		m.Content = *req.Content
	}
	if m.Key == "" || strings.TrimSpace(m.Content) == "" || !(m.Scope == "USER" && m.BotID == "" || m.Scope == "BOT" && m.BotID != "") {
		writeError(w, r, 400, "INVALID", "key, content and valid memory scope required")
		return
	}
	saved, err := s.repo.UpsertUserMemory(ctx, m)
	if err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, status, saved)
}

func (s *PublicServer) handleWebhooks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := principalFromContext(ctx)
	if err := s.requireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	defer s.lockAccount(p.UserID)()
	if r.Method == http.MethodDelete {
		if err := s.repo.DeleteUserWebhook(ctx, p.UserID, r.PathValue("id")); err != nil {
			mapError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	hooks, err := s.repo.ListUserWebhooks(ctx, p.UserID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if r.Method == http.MethodGet {
		if hooks == nil {
			hooks = []seams.UserWebhook{}
		}
		for i := range hooks {
			if hooks[i].SecretRef != "" {
				hooks[i].SecretRef = "***"
			}
		}
		writeJSON(w, 200, map[string]any{"webhooks": hooks})
		return
	}
	var req struct {
		RequestID string  `json:"request_id"`
		ID        string  `json:"webhook_id"`
		Channel   string  `json:"channel"`
		URL       string  `json:"url"`
		SecretRef *string `json:"secret_ref"`
		Secret    *string `json:"secret"`
		Enabled   *bool   `json:"enabled"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, 400, "INVALID", err.Error())
		return
	}
	hook := seams.UserWebhook{UserID: p.UserID, Enabled: true}
	for _, h := range hooks {
		if req.ID == h.WebhookID || req.ID == "" && req.Channel == h.Channel && req.URL == h.URL {
			hook = h
			break
		}
	}
	if req.ID != "" && hook.WebhookID == "" {
		mapError(w, r, seams.ErrNotFound)
		return
	}
	hook.Channel, hook.URL = cmp.Or(req.Channel, hook.Channel), cmp.Or(req.URL, hook.URL)
	u, err := url.Parse(hook.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || strings.TrimSpace(hook.Channel) == "" {
		writeError(w, r, 400, "INVALID", "channel and HTTP(S) URL required")
		return
	}
	secret := cmp.Or(req.Secret, req.SecretRef)
	if secret == nil || *secret == "***" {
		secret = nil
		if hook.SecretRef != "" && !strings.HasPrefix(hook.SecretRef, "v1:") {
			secret = &hook.SecretRef
		}
	}
	if secret != nil {
		if s.secretBox == nil {
			writeError(w, r, 503, "INTERNAL", "credential encryption unavailable")
			return
		}
		hook.SecretRef, err = s.secretBox.Encrypt(*secret)
		if err != nil {
			writeError(w, r, 500, "INTERNAL", "webhook encryption failed")
			return
		}
	}
	if req.Enabled != nil {
		hook.Enabled = *req.Enabled
	}
	saved, err := s.repo.UpsertUserWebhook(ctx, hook)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if saved.SecretRef != "" {
		saved.SecretRef = "***"
	}
	writeJSON(w, 200, saved)
}
