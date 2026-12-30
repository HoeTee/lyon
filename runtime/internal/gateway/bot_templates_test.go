package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

const installDesk = "/v1/bot-templates/research-desk/install"
const copyMain = "/v1/bots/main/duplicate"
const creationBody = `{"request_id":"01912345-1234-7123-8123-123456789abc"}`

func templateStore(t *testing.T) *memory.Store {
	t.Helper()
	repo := memory.New()
	src := seams.Bot{BotID: "main", Slug: "main", IsPrimary: true,
		ProfileJSON: json.RawMessage(`{"display_name":"Desk","instructions":"Check dates","description":"Briefs","avatar_shape":"circle","shape":"circle","hue_id":"blue","hue":"blue","avatar_color":"#5B8FF9","model":"small","reasoning_effort":"high","bundles":["private"],"credentials":"private","extra":{"secret":"private"},"accent_tint":{"key":"private"}}`), ProgressJSON: json.RawMessage(`{"summary":"private"}`)}
	if err := repo.CreateSessionWithPrimaryBot(t.Context(), "u1", seams.Session{SessionID: "s1"}, src, seams.Thread{ThreadID: "original", OwnerBotID: "main", LastEventSeq: 9, LeaseOwner: "worker"}, nil); err != nil {
		t.Fatal(err)
	}
	return repo
}

func templateHandler(repo seams.Repository) http.Handler {
	return NewPublicServer(PublicConfig{Repo: repo, Auth: marketTestAuth{}}).Handler()
}

func templateCall(h http.Handler, path, token, body string) *httptest.ResponseRecorder {
	method := "GET"
	if body != "" {
		method = "POST"
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func galleryCall(t *testing.T, h http.Handler, path, body string, status int) string {
	t.Helper()
	w := templateCall(h, path, "user-tok", body)
	if w.Code != status {
		t.Fatalf("%s: want %d, got %d: %s", path, status, w.Code, w.Body)
	}
	return w.Body.String()
}

func TestBotTemplateGallery(t *testing.T) {
	h := templateHandler(memory.New())
	if !strings.Contains(galleryCall(t, h, "/v1/capabilities", "", 200), `"bot_templates":true`) {
		t.Fatal("missing feature")
	}
	for query, want := range map[string]int{"": 10, "?category=all": 10, "?category=lyon_team": 10, "?category=engineering": 2, "?category=featured": 4, "?featured=true": 4, "?featured=false": 6, "?q=LyOn": 10, "?q=ReSeArCh%20DeSk": 2, "?q=spamming": 1, "?q=研发": 1, "?q=launch&category=sales": 0, "?category=engineering&featured=true": 1} {
		raw := galleryCall(t, h, "/v1/bot-templates"+query, "", 200)
		var listing struct {
			Templates  []templateSummary
			Categories []templateCategory
		}
		if err := json.Unmarshal([]byte(raw), &listing); err != nil || listing.Templates == nil || len(listing.Templates) != want || strings.Contains(raw, `"instructions"`) {
			t.Fatalf("%s: %v %s", query, err, raw)
		}
		if query != "" {
			continue
		}
		counts := map[string]int{"all": 10, "featured": 4, "lyon_team": 10, "design": 1, "engineering": 2, "research": 1, "product": 2, "operations": 2, "sales": 1, "personal": 1}
		for _, cat := range listing.Categories {
			if cat.Label == "" || cat.Count != counts[cat.ID] {
				t.Fatalf("category %+v", cat)
			}
			delete(counts, cat.ID)
		}
		if len(counts) != 0 {
			t.Fatal(counts)
		}
		shapes := map[string]bool{}
		for _, card := range listing.Templates {
			detail := galleryCall(t, h, "/v1/bot-templates/"+card.ID, "", 200)
			var d botTemplate
			if err := json.Unmarshal([]byte(detail), &d); err != nil || d.Slug != card.Slug || d.Instructions == "" || len(d.Playbooks) == 0 || len(d.Routines) == 0 || len(d.SeedMemories) == 0 || len(d.RequiredApps) == 0 || d.GuardrailsNote == "" {
				t.Fatal(detail)
			}
			if card.Featured {
				if shapes[card.AvatarShape] {
					t.Fatal("reused showcase shape")
				}
				shapes[card.AvatarShape] = true
			}
			for _, p := range d.Playbooks {
				if !strings.HasPrefix(p.Instructions, "Use when") {
					t.Fatal(p)
				}
			}
			for _, r := range d.Routines {
				if _, err := nextFire(r.Cron, r.Timezone, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	galleryCall(t, h, "/v1/bot-templates/unknown", "", 404)
	galleryCall(t, h, "/v1/bot-templates/unknown/install", creationBody, 404)
}

func TestBotCreationValidation(t *testing.T) {
	h := templateHandler(templateStore(t))
	for _, path := range []string{installDesk, copyMain} {
		badName := strings.Replace(creationBody, "}", `,"display_name":"a\u0000b"}`, 1)
		if raw := galleryCall(t, h, path, badName, 400); !strings.Contains(raw, `"INVALID"`) {
			t.Fatal(raw)
		}
		if w := templateCall(h, path, "bot-tok", creationBody); w.Code != 403 {
			t.Fatal(w.Code)
		}
		for _, body := range []string{`{}`, `{"request_id":"bad"}`, strings.Replace(creationBody, "-7123", "-4123", 1), strings.Replace(creationBody, "-8123", "-0123", 1), creationBody + `{}`, strings.Replace(creationBody, "}", `,"extra":1}`, 1), strings.Replace(creationBody, "}", `,"display_name":null}`, 1)} {
			galleryCall(t, h, path, body, 400)
		}
	}
	galleryCall(t, h, copyMain, strings.Replace(creationBody, "}", `,"enable_routines":false}`, 1), 400)
	for _, path := range []string{"/v1/bot-templates", "/v1/bot-templates/research-desk", installDesk, copyMain} {
		body := ""
		if path == installDesk || path == copyMain {
			body = creationBody
		}
		if w := templateCall(h, path, "", body); w.Code != 401 {
			t.Fatal(path, w.Code)
		}
	}
}

type creationResult struct {
	Bot      seams.Bot `json:"-"`
	ThreadID string    `json:"thread_id"`
	Missing  []string  `json:"missing_apps"`
	Routines int       `json:"created_routines"`
}

func checkNewBot(t *testing.T, repo *memory.Store, raw string) creationResult {
	t.Helper()
	var result creationResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		t.Fatal(err)
	}
	bot, _ := wire["bot"].(map[string]any)
	id, _ := bot["id"].(string)
	b, err := repo.GetBot(t.Context(), "u1", id)
	if err != nil || id == "" || result.ThreadID == "" {
		t.Fatal(raw, err)
	}
	result.Bot = *b
	var profile map[string]string
	if err := json.Unmarshal(b.ProfileJSON, &profile); err != nil {
		t.Fatal(err)
	}
	wantBot := map[string]any{"id": b.BotID, "display_name": profile["display_name"], "main_thread_id": result.ThreadID}
	for _, key := range []string{"instructions", "avatar_shape", "avatar_color", "accent_tint", "model", "reasoning_effort"} {
		if profile[key] != "" {
			wantBot[key] = profile[key]
		}
	}
	want := map[string]any{"bot": wantBot, "thread_id": result.ThreadID}
	if result.Missing != nil {
		apps := []any{}
		for _, app := range result.Missing {
			apps = append(apps, app)
		}
		want["missing_apps"], want["installed_skills"], want["created_routines"] = apps, []any{}, float64(result.Routines)
	}
	if !reflect.DeepEqual(wire, want) {
		t.Fatalf("wire: %s, want %+v", raw, want)
	}
	if b.UserID != "u1" || b.BotID == "main" || b.IsPrimary || b.MainThreadID != result.ThreadID || b.ThreadID != result.ThreadID || b.ThreadID == "original" || string(b.ProgressJSON) != "{}" || strings.Contains(raw, `"private"`) {
		t.Fatal(raw)
	}
	th, err := repo.GetThread(t.Context(), result.ThreadID)
	if err != nil || th.OwnerBotID != b.BotID || th.Kind != "BOT_MAIN" || th.LastEventSeq != 0 || th.LeaseOwner != "" {
		t.Fatal(th, err)
	}
	turns, err := repo.ListTurnsByThread(t.Context(), result.ThreadID)
	if err != nil || len(turns) != 0 {
		t.Fatal(turns, err)
	}
	return result
}

func TestBotTemplateInstall(t *testing.T) {
	repo := templateStore(t)
	h := templateHandler(repo)
	ctx := t.Context()
	if _, err := repo.UpsertMCPServer(ctx, seams.MCPServer{UserID: "u1", Name: "Web Search", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	raw := galleryCall(t, h, installDesk, creationBody, 201)
	res := checkNewBot(t, repo, raw)
	if !slices.Equal(res.Missing, []string{"notion"}) || res.Routines != 1 {
		t.Fatal(raw)
	}
	var profile map[string]string
	if err := json.Unmarshal(res.Bot.ProfileJSON, &profile); err != nil || profile["display_name"] != "Research Desk" || profile["shape"] != "six-star" || profile["hue_id"] != "indigo" || profile["instructions"] == "" || profile["description"] == "" {
		t.Fatal(raw)
	}
	if _, err := repo.UpsertUserPackage(ctx, seams.UserPackage{UserID: "u1", PackageID: "notion", Kind: "TOOL_PACK"}); err != nil {
		t.Fatal(err)
	}
	if replay := galleryCall(t, templateHandler(repo), installDesk, creationBody, 201); replay != raw {
		t.Fatal("receipt changed after app install")
	}
	galleryCall(t, h, installDesk, strings.Replace(creationBody, "}", `,"enable_routines":true}`, 1), 409)
	galleryCall(t, h, "/v1/bot-templates/inbox-manager/install", creationBody, 409)
	bots, err := repo.ListBotsByUser(ctx, "u1", true)
	if err != nil || len(bots) != 2 {
		t.Fatal(bots, err)
	}
	enabled := checkNewBot(t, repo, galleryCall(t, h, installDesk, `{"request_id":"01912345-1234-7123-8123-123456789abd","enable_routines":true,"display_name":"研究组"}`, 201))
	if enabled.Missing == nil || len(enabled.Missing) != 0 || !strings.Contains(string(enabled.Bot.ProfileJSON), "研究组") {
		t.Fatal(enabled)
	}
	for id, on := range map[string]bool{res.Bot.BotID: false, enabled.Bot.BotID: true} {
		routines, err := repo.ListRoutines(ctx, "u1", id)
		if err != nil || len(routines) != 1 || routines[0].Enabled != on || routines[0].NextFireAt.IsZero() {
			t.Fatal(routines, err)
		}
		memories, err := repo.ListUserMemories(ctx, "u1", "BOT", id, "", 50)
		if err != nil || len(memories) != 2 {
			t.Fatal(memories, err)
		}
		for _, m := range memories {
			if m.BotID != id || m.Scope != "BOT" || !slices.Contains(findBotTemplate("research-desk").SeedMemories, m.Content) {
				t.Fatal(m)
			}
		}
	}
}

func TestBotDuplicate(t *testing.T) {
	repo := templateStore(t)
	h := templateHandler(repo)
	ctx := t.Context()
	if _, err := repo.UpsertUserMemory(ctx, seams.UserMemory{UserID: "u1", Scope: "BOT", BotID: "main", Key: "note", Content: "private"}); err != nil {
		t.Fatal(err)
	}
	galleryCall(t, h, "/v1/bots/absent/duplicate", creationBody, 404)
	if w := templateCall(h, copyMain, "admin-tok", creationBody); w.Code != 404 {
		t.Fatal(w.Code)
	}
	raw := galleryCall(t, h, copyMain, creationBody, 201)
	res := checkNewBot(t, repo, raw)
	if strings.Contains(raw, "bundles") || strings.Contains(raw, "credentials") || strings.Contains(raw, "missing_apps") {
		t.Fatal(raw)
	}
	var profile map[string]string
	if err := json.Unmarshal(res.Bot.ProfileJSON, &profile); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"display_name": "Desk (Copy)", "description": "Briefs", "instructions": "Check dates", "model": "small", "reasoning_effort": "high", "avatar_shape": "circle", "shape": "circle", "avatar_color": "#5B8FF9", "hue": "blue", "hue_id": "blue"} {
		if profile[k] != v {
			t.Fatal(k, profile)
		}
	}
	memories, err := repo.ListUserMemories(ctx, "u1", "BOT", res.Bot.BotID, "", 50)
	if err != nil || len(memories) != 0 {
		t.Fatal(memories, err)
	}
	if replay := galleryCall(t, templateHandler(repo), copyMain, creationBody, 201); replay != raw {
		t.Fatal(replay)
	}
	custom := strings.Replace(creationBody, "}", `,"display_name":"Review"}`, 1)
	galleryCall(t, h, copyMain, custom, 409)
	bots, err := repo.ListBotsByUser(ctx, "u1", true)
	if err != nil || len(bots) != 2 {
		t.Fatal(bots, err)
	}
	other := galleryCall(t, h, copyMain, strings.Replace(custom, "abc", "abd", 1), 201)
	if !strings.Contains(other, `"display_name":"Review"`) {
		t.Fatal(other)
	}
}

func TestBotCreationScopes(t *testing.T) {
	h := templateHandler(templateStore(t))
	install := galleryCall(t, h, installDesk, creationBody, 201)
	duplicate := galleryCall(t, h, copyMain, creationBody, 201)
	if install == duplicate {
		t.Fatal("shared receipt")
	}
	for path, receipt := range map[string]string{installDesk: install, copyMain: duplicate} {
		if galleryCall(t, h, path, creationBody, 201) != receipt {
			t.Fatal(path)
		}
		galleryCall(t, h, path, strings.Replace(creationBody, "}", `,"display_name":"changed"}`, 1), 409)
	}
}

func TestTemplateRequiredApps(t *testing.T) {
	for _, tc := range []struct {
		name, kind, server string
		missing            bool
	}{
		{"skill", "SKILL_PACK", "", true},
		{"disabled", "", "disabled", true},
		{"disabled overrides package", "TOOL_PACK", "disabled", true},
		{"enabled", "", "enabled", false},
		{"tool", "tool_pack", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := templateStore(t)
			if tc.kind != "" {
				if _, err := repo.UpsertUserPackage(t.Context(), seams.UserPackage{UserID: "u1", PackageID: "github", DisplayName: "GitHub", Kind: tc.kind}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.server != "" {
				if _, err := repo.UpsertMCPServer(t.Context(), seams.MCPServer{UserID: "u1", ServerID: "github", Name: "GitHub", Enabled: tc.server == "enabled"}); err != nil {
					t.Fatal(err)
				}
			}
			raw := galleryCall(t, templateHandler(repo), "/v1/bot-templates/engineer-supervisor/install", creationBody, 201)
			var res creationResult
			if err := json.Unmarshal([]byte(raw), &res); err != nil || res.Missing == nil || slices.Contains(res.Missing, "github") != tc.missing {
				t.Fatal(raw, err)
			}
		})
	}
}

type beforeBotCommit struct {
	*memory.Store
	before func()
}

func (s beforeBotCommit) CommitBotCreation(ctx context.Context, c seams.BotCreation) (json.RawMessage, bool, error) {
	s.before()
	return s.Store.CommitBotCreation(ctx, c)
}

func TestDuplicateDeletedSession(t *testing.T) {
	for _, timing := range []string{"before request", "before commit"} {
		t.Run(timing, func(t *testing.T) {
			repo := templateStore(t)
			remove := func() {
				if err := repo.DeleteSession(t.Context(), "u1", "s1"); err != nil {
					t.Fatal(err)
				}
			}
			if timing == "before request" {
				remove()
				remove = func() { t.Fatal("attempted creation in deleted session") }
			}
			galleryCall(t, templateHandler(beforeBotCommit{repo, remove}), copyMain, creationBody, 404)
			bots, err := repo.ListBotsByUser(t.Context(), "u1", true)
			if err != nil || len(bots) != 1 {
				t.Fatal(bots, err)
			}
			threads, err := repo.ListThreadsBySession(t.Context(), "s1")
			if err != nil || len(threads) != 1 {
				t.Fatal(threads, err)
			}
		})
	}
}

func TestConcurrentBotQuota(t *testing.T) {
	ready, release := make(chan struct{}, 2), make(chan struct{})
	repo := beforeBotCommit{templateStore(t), func() { ready <- struct{}{}; <-release }}
	results := make(chan int, 2)
	for _, body := range []string{creationBody, strings.Replace(creationBody, "abc", "abd", 1)} {
		h := NewPublicServer(PublicConfig{Repo: repo, Auth: marketTestAuth{}, MaxBotsPerSession: 2}).Handler()
		go func() { results <- templateCall(h, installDesk, "user-tok", body).Code }()
	}
	for range 2 {
		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("both requests must reach commit")
		}
	}
	close(release)
	codes := []int{<-results, <-results}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{201, 429}) {
		t.Fatal(codes)
	}
	if n, err := repo.CountActiveBots(t.Context(), "s1"); err != nil || n != 2 {
		t.Fatal(n, err)
	}
}

func TestConcurrentTemplateInstall(t *testing.T) {
	repo := templateStore(t)
	responses := make(chan *httptest.ResponseRecorder, 12)
	for range cap(responses) {
		h := NewPublicServer(PublicConfig{Repo: repo, Auth: marketTestAuth{}, MaxBotsPerSession: 2}).Handler()
		go func() { responses <- templateCall(h, installDesk, "user-tok", creationBody) }()
	}
	var receipt string
	for range cap(responses) {
		w := <-responses
		if w.Code != 201 || receipt != "" && receipt != w.Body.String() {
			t.Fatal(w.Code, w.Body)
		}
		receipt = w.Body.String()
	}
	bots, err := repo.ListBotsByUser(t.Context(), "u1", true)
	if err != nil || len(bots) != 2 {
		t.Fatal(bots, err)
	}
}
