package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func findBotTemplate(id string) *botTemplate {
	for i, t := range botTemplates {
		if t.ID == id || t.Slug == id {
			return &botTemplates[i]
		}
	}
	return nil
}

func (s *PublicServer) handleBotTemplates(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	q := strings.ToLower(strings.TrimSpace(params.Get("q")))
	featured := params.Get("featured")
	if featured != "" && featured != "true" && featured != "false" {
		mapError(w, r, invalid("expected boolean featured"))
		return
	}
	categories := slices.Clone(galleryCategories)
	templates := []templateSummary{}
	for _, t := range botTemplates {
		if featured != "" && (featured == "true") != t.Featured {
			continue
		}
		text := strings.Join([]string{t.DisplayName, t.Author, t.Description, t.Category, strings.Join(t.Teams, " ")}, " ")
		if !strings.Contains(strings.ToLower(text), q) {
			continue
		}
		// Keep counts for sibling tabs when selecting a category.
		for i, c := range categories {
			if t.matchesCategory(c.ID) {
				categories[i].Count++
			}
		}
		if t.matchesCategory(params.Get("category")) {
			templates = append(templates, t.templateSummary)
		}
	}
	writeJSON(w, 200, map[string]any{"templates": templates, "categories": categories})
}

func (s *PublicServer) handleBotTemplate(w http.ResponseWriter, r *http.Request) {
	t := findBotTemplate(r.PathValue("id"))
	if t == nil {
		mapError(w, r, seams.ErrNotFound)
		return
	}
	writeJSON(w, 200, t)
}

type botResponseDTO struct {
	ID              string `json:"id"`
	DisplayName     string `json:"display_name"`
	MainThreadID    string `json:"main_thread_id"`
	Instructions    string `json:"instructions,omitempty"`
	AvatarShape     string `json:"avatar_shape,omitempty"`
	AvatarColor     string `json:"avatar_color,omitempty"`
	AccentTint      string `json:"accent_tint,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type botCreationRequest struct {
	id, scope, digest, name string
	enable                  bool
}

func decodeBotCreation(r *http.Request) (botCreationRequest, error) {
	var req botCreationRequest
	var fields map[string]any
	if err := decodeStrictJSON(r, &fields, false); err != nil {
		return req, invalid("invalid bot creation request")
	}
	raw, _ := fields["request_id"].(string)
	id, err := uuid.Parse(raw)
	if err != nil || len(raw) != 36 || id.Version() != 7 || id.Variant() != uuid.RFC4122 {
		return req, invalid("expected UUIDv7 request_id")
	}
	req.id = id.String()
	req.scope = "bot_duplicate"
	if r.PathValue("id") != "" {
		req.scope = "bot_template_install"
	}
	delete(fields, "request_id")
	for k, v := range fields {
		var ok bool
		switch k {
		case "display_name":
			req.name, ok = v.(string)
			if strings.ContainsRune(req.name, 0) {
				return req, invalid("display_name cannot contain NUL")
			}
		case "enable_routines":
			if r.PathValue("id") != "" {
				req.enable, ok = v.(bool)
			}
		}
		if !ok {
			return req, invalid("unexpected field or invalid value")
		}
	}
	payload, err := json.Marshal([]any{r.PathValue("id"), r.PathValue("bid"), fields})
	if err != nil {
		return req, err
	}
	req.digest = sha256Hex(payload)
	return req, nil
}

func (s *PublicServer) handleBotCreation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := principalFromContext(ctx)
	if err := s.requireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	req, err := decodeBotCreation(r)
	if err != nil {
		mapError(w, r, err)
		return
	}
	uid := p.UserID
	defer s.lockAccount(uid)()
	raw, err := s.repo.BotCreationReceipt(ctx, uid, req.scope, req.id, req.digest)
	if err == nil {
		writeRawJSON(w, 201, raw)
		return
	}
	if !errors.Is(err, seams.ErrNotFound) {
		mapError(w, r, err)
		return
	}
	creation, err := s.prepareBotCreation(ctx, uid, r.PathValue("id"), r.PathValue("bid"), req)
	if err != nil {
		// Another gateway may have filled the last slot after our first lookup.
		if errors.Is(err, seams.ErrQuotaExceeded) {
			replay, lookupErr := s.repo.BotCreationReceipt(ctx, uid, req.scope, req.id, req.digest)
			if lookupErr == nil {
				writeRawJSON(w, 201, replay)
				return
			}
			if !errors.Is(lookupErr, seams.ErrNotFound) {
				err = lookupErr
			}
		}
		mapError(w, r, err)
		return
	}
	raw, created, err := s.repo.CommitBotCreation(ctx, creation)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if created {
		s.appendSessionFeed(ctx, uid, creation.Bot.SessionID, "bot.created", botEvent(creation.Bot))
	}
	writeRawJSON(w, 201, raw)
}

// Only scalar, portable settings may cross the copy boundary. In particular,
// a nested object under an appearance key cannot smuggle credentials through.
func portableBotProfile(src *seams.Bot) map[string]string {
	var source map[string]any
	_ = json.Unmarshal(src.ProfileJSON, &source)
	out := map[string]string{}
	for _, key := range []string{"display_name", "description", "instructions", "avatar_shape", "avatar_color", "shape", "hue", "hue_id", "accent_tint", "model", "reasoning_effort"} {
		if value, ok := source[key].(string); ok {
			out[key] = value
		}
	}
	if legacy, ok := source["system_prompt"].(string); ok && out["instructions"] == "" {
		out["instructions"] = legacy
	}
	out["display_name"] = cmp.Or(out["display_name"], src.Slug) + " (Copy)"
	return out
}

func (s *PublicServer) prepareBotCreation(ctx context.Context, uid, templateID, bid string, req botCreationRequest) (seams.BotCreation, error) {
	c := seams.BotCreation{Scope: req.scope, RequestID: req.id, Digest: req.digest, MaxBotsPerSession: s.maxBotsPerSession}
	var profile map[string]string
	var sid string
	slug := "copy"
	t := findBotTemplate(templateID)
	if bid != "" {
		src, err := s.repo.GetBot(ctx, uid, bid)
		if err != nil {
			return c, err
		}
		if src.UserID != uid || src.LifecycleStatus == "REMOVED" {
			return c, seams.ErrNotFound
		}
		sess, err := s.repo.GetSession(ctx, uid, src.SessionID)
		if err != nil {
			return c, err
		}
		if sess.UserID != uid || sess.Status == "DELETED" {
			return c, seams.ErrNotFound
		}
		profile = portableBotProfile(src)
		sid = src.SessionID
	} else {
		if t == nil {
			return c, seams.ErrNotFound
		}
		sess, err := s.accountSession(ctx, uid, "")
		if err != nil {
			return c, err
		}
		sid, slug = sess.SessionID, t.Slug
		profile = map[string]string{"display_name": t.DisplayName, "description": t.Description, "instructions": t.Instructions,
			"avatar_shape": t.AvatarShape, "shape": t.AvatarShape, "avatar_color": t.AvatarColor, "hue_id": t.hue, "hue": t.hue, "accent_tint": t.AccentTint}
	}
	profile["display_name"] = cmp.Or(strings.TrimSpace(req.name), profile["display_name"])
	data, err := json.Marshal(profile)
	if err != nil {
		return c, err
	}
	c.Bot, c.Thread, err = s.prepareBot(ctx, uid, sid, createBotReq{Slug: slug + "-" + uuid.NewString()[:8], ProfileJSON: data, Instructions: profile["instructions"]})
	if err != nil {
		return c, err
	}
	bot := botResponseDTO{
		ID: c.Bot.BotID, MainThreadID: c.Bot.MainThreadID, DisplayName: profile["display_name"],
		Instructions: profile["instructions"], AvatarShape: cmp.Or(profile["avatar_shape"], profile["shape"]),
		AvatarColor: profile["avatar_color"], AccentTint: profile["accent_tint"],
		Model: profile["model"], ReasoningEffort: profile["reasoning_effort"],
	}
	response := map[string]any{"bot": bot, "thread_id": c.Thread.ThreadID}
	if t != nil {
		missing, err := s.missingTemplateApps(ctx, uid, t.RequiredApps)
		if err != nil {
			return c, err
		}
		for i, content := range t.SeedMemories {
			c.Memories = append(c.Memories, seams.UserMemory{MemoryID: uuid.NewString(), UserID: uid, BotID: c.Bot.BotID, Scope: "BOT", Key: fmt.Sprintf("%s-%d", t.Slug, i+1), Content: content})
		}
		for _, spec := range t.Routines {
			rt := newRoutine(uid, c.Bot.BotID)
			rt.Enabled, rt.CronExpr, rt.Timezone, rt.Prompt = req.enable, spec.Cron, spec.Timezone, spec.Prompt
			if err := (scheduleReq{}).apply(&rt); err != nil {
				return c, err
			}
			c.Routines = append(c.Routines, rt)
		}
		response["missing_apps"] = missing
		response["installed_skills"] = []string{}
		response["created_routines"] = len(c.Routines)
	}
	c.Response, err = json.Marshal(response)
	return c, err
}

func (s *PublicServer) missingTemplateApps(ctx context.Context, uid string, required []string) ([]string, error) {
	servers, err := s.repo.ListMCPServers(ctx, uid)
	if err != nil {
		return nil, err
	}
	normalize := func(name string) string {
		return strings.Join(strings.Fields(strings.ToLower(name)), "-")
	}
	available, disabled := map[string]bool{}, map[string]bool{}
	for _, server := range servers {
		apps := available
		if !server.Enabled {
			apps = disabled
			disabled[normalize(server.PackageID)] = true
		}
		apps[normalize(server.Name)] = true
		apps[normalize(server.ServerID)] = true
	}
	if store, ok := s.repo.(seams.PackageStore); ok {
		packages, err := store.ListUserPackages(ctx, uid)
		if err != nil {
			return nil, err
		}
		for _, pkg := range packages {
			if !strings.EqualFold(pkg.Kind, "TOOL_PACK") {
				continue
			}
			id := strings.TrimPrefix(normalize(pkg.PackageID), "pkg:")
			if !disabled[id] {
				available[id] = true
				available[normalize(pkg.DisplayName)] = true
			}
		}
	}
	missing := []string{}
	for _, id := range required {
		key := normalize(id)
		if disabled[key] || !available[key] {
			missing = append(missing, id)
		}
	}
	return missing, nil
}
