package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestBotBundlesIsolation(t *testing.T) {
	ctx := t.Context()
	repo := memory.New()
	handler := NewPublicServer(PublicConfig{Repo: repo, Auth: marketTestAuth{}, PluginsDir: t.TempDir()}).Handler()
	const initial = `{"display_name":"Peer","avatar":"owl","persona":{"id":9007199254740993}}`
	for _, id := range []string{"botA", "botB"} {
		if err := repo.CreateBot(ctx, seams.Bot{UserID: "u1", BotID: id, Slug: id, ProfileJSON: json.RawMessage(initial)}, seams.Thread{ThreadID: "thread-" + id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := repo.UpsertSkill(ctx, seams.Skill{SkillID: "s1", Name: "Notes", Enabled: true, DefaultGlobal: true, OwnerUserID: "u1"}, "PERSON", "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.UpsertMCPServer(ctx, seams.MCPServer{UserID: "u1", ServerID: "m1", Name: "docs", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := repo.ReplaceMCPToolCache(ctx, "u1", "m1", []seams.MCPToolCacheEntry{{ToolName: "query"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.UpsertUserPackage(ctx, seams.UserPackage{UserID: "u1", PackageID: "office", DisplayName: "Office"}); err != nil {
		t.Fatal(err)
	}
	request := func(token, path, body string, status int) botBundlesResponse {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "PUT"
		}
		if path == "botA" {
			method = "PATCH"
		}
		r := httptest.NewRequest(method, "/v1/bots/"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		var out botBundlesResponse
		if status == 200 && strings.Contains(path, "bundles") {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	const user = "user-tok"
	const mount = `{"enabled":true}`
	request("admin-tok", "botA/bundles", "", 404)
	request("admin-tok", "botA/bundles/s1", mount, 404)
	request("bot-tok", "botA/bundles/s1", mount, 403)
	for _, body := range []string{`{}`, `{"enabled":true,"unknown":1}`, `{"enabled":true,"mode":"MAYBE"}`, `{"enabled":null}`, `{"enabled":true,"mode":null}`, `{"enabled":true,"disabled_tools":[null]}`} {
		request(user, "botA/bundles/s1", body, 400)
	}
	request(user, "botA/bundles/%01", mount, 400)
	request(user, "botA/bundles/unknown", mount, 404)
	out := request(user, "botA/bundles/notes", `{"enabled":true,"mode":"PINNED_ALWAYS"}`, 200)
	if out.Bundle == nil || out.Bundle.ID != "skill:s1" || !out.Bundle.Isolated || out.Bundle.UpdatedAt == "" {
		t.Fatalf("skill: %+v", out)
	}
	out = request(user, "botA/bundles/mcp:m1", `{"enabled":true,"disabled_tools":["query"]}`, 200)
	if out.Bundle.ToolsCount != 1 || out.Bundle.ToolNames[0] != "mcp.docs.query" {
		t.Fatalf("server: %+v", out)
	}
	request(user, "botA/bundles/office", mount, 200)
	a := request(user, "botA/bundles", "", 200)
	b := request(user, "botB/bundles", "", 200)
	if len(a.Mounted) != 3 || len(b.Mounted) != 0 || len(b.Available) != len(a.Available)+3 || b.BotID != "botB" {
		t.Fatalf("A=%+v B=%+v", a, b)
	}
	for _, v := range a.Mounted {
		if !slices.ContainsFunc(b.Available, func(peer BotBundleView) bool { return peer.ID == v.ID && !peer.Enabled && peer.Mode == "DISABLED" }) {
			t.Fatalf("missing available %s on B", v.ID)
		}
	}
	skills, _ := repo.ListBotSkillBindings(ctx, "u1", "botA")
	servers, _ := repo.ListBotMCPBindings(ctx, "u1", "botA")
	if len(skills) != 1 || skills[0].Mode != "PINNED_ALWAYS" || len(servers) != 1 || !servers[0].Enabled || len(servers[0].DisabledTools) != 1 {
		t.Fatal(skills, servers)
	}
	bot, _ := repo.GetBot(ctx, "u1", "botA")
	peer, _ := repo.GetBot(ctx, "u1", "botB")
	if string(peer.ProfileJSON) != initial || !strings.Contains(string(bot.ProfileJSON), `"display_name":"Peer"`) || !strings.Contains(string(bot.ProfileJSON), `"avatar":"owl"`) || !strings.Contains(string(bot.ProfileJSON), "9007199254740993") {
		t.Fatal(string(bot.ProfileJSON), string(peer.ProfileJSON))
	}
	feed, err := repo.ListUserFeed(ctx, "u1", 0, 10)
	if err != nil || len(feed) != 3 || feed[0].Kind != "bot.updated" {
		t.Fatal(feed, err)
	}
	for _, id := range []string{"skill:s1", "m1", "pkg:office"} {
		request(user, "botA/bundles/"+id, `{"enabled":false}`, 200)
	}
	a = request(user, "botA/bundles", "", 200)
	if len(a.Mounted) != 0 || len(a.Available) != len(b.Available) {
		t.Fatal(a)
	}
	skills, _ = repo.ListBotSkillBindings(ctx, "u1", "botA")
	servers, _ = repo.ListBotMCPBindings(ctx, "u1", "botA")
	if skills[0].Mode != "DISABLED" || servers[0].Enabled {
		t.Fatal(skills, servers)
	}
	request(user, "botA/skills/s1", `{"mode":"ATTACHED"}`, 200)
	request(user, "botA/mcp/m1", `{"enabled":true}`, 200)
	if a = request(user, "botA/bundles", "", 200); len(a.Mounted) != 2 {
		t.Fatal(a)
	}
	request(user, "botA", `{"profile_json":{"display_name":"Renamed","bundles":{"pkg:office":{"enabled":true}}}}`, 200)
	if a = request(user, "botA/bundles", "", 200); len(a.Mounted) != 2 {
		t.Fatal("profile patch changed mounts", a)
	}
	if err := repo.CreateMCPBinding(ctx, seams.MCPBinding{BindingID: "old", Name: "legacy", UserID: "u1", ScopeKind: "USER", ScopeID: "u1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if a = request(user, "botA/bundles/mcp:legacy", mount, 200); len(a.Mounted) != 3 || a.Bundle.ID != "mcp:legacy" {
		t.Fatal(a)
	}
	if _, err := repo.UpsertMCPServer(ctx, seams.MCPServer{UserID: "u1", ServerID: "child", Name: "child", PackageID: "office", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	request(user, "botB/bundles/office", mount, 200)
	request(user, "botB/bundles/mcp:child", `{"enabled":true,"disabled_tools":[]}`, 409)
	request(user, "botB/mcps/child", `{"enabled":true,"tool_permissions":{"query":"ALLOW"}}`, 409)
	request(user, "botB/bundles/office", `{"enabled":false}`, 200)
	if rows := request(user, "botB/bundles", "", 200).Mounted; len(rows) != 0 {
		t.Fatal("child survived parent removal", rows)
	}
	request(user, "botB/bundles/office", mount, 200)
	request(user, "botB/mcps/child", mount, 200)
	request(user, "botB/bundles/office", `{"enabled":false}`, 200)
	if rows := request(user, "botB/bundles", "", 200).Mounted; len(rows) != 1 || rows[0].ID != "mcp:child" || rows[0].Inherited {
		t.Fatal("direct child lost", rows)
	}
}
