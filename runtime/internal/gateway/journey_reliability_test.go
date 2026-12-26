package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type fileViewHost struct{ seams.ExecHost }

func TestSessionBindingMetadataOnly(t *testing.T) {
	f, _ := waveFixture(t)
	if err := f.server.repo.CreateWorkspace(t.Context(), seams.Workspace{UserID: f.user, SessionID: "s", WorkspaceID: "w", ExecutionKind: "LOCAL"}); err != nil {
		t.Fatal(err)
	}
	created := f.request("POST", "/v1/sessions/s/mcps", `{"name":"example","endpoint_url":"https://example.org/fixture-marker","secret_ref":"fixture-marker"}`, 201)
	for _, body := range [][]byte{created, f.request("GET", "/v1/workspaces/w/mcp/status", "", 200)} {
		if strings.Contains(string(body), "fixture-marker") || !strings.Contains(string(body), `"has_credentials":true`) {
			t.Fatal("expected only binding metadata")
		}
	}
}

func TestInboxQuestionAndApprovalDetail(t *testing.T) {
	f, _ := waveFixture(t)
	for kind, payload := range map[string]string{"QUESTION": `{"question":"Which?","options":["A","B"]}`, "APPROVAL": `{"tool_name":"exec","args":{"command":"pwd"}}`} {
		item, err := f.server.repo.OpenUserInboxItem(t.Context(), seams.UserInboxItem{UserID: f.user, ItemID: kind, Kind: kind, DedupKey: kind, SessionID: "s", ThreadID: "t", Title: kind, PayloadJSON: json.RawMessage(payload)})
		if err != nil {
			t.Fatal(err)
		}
		got := waveDecode[map[string]any](t, f.request("GET", "/v1/inbox/"+item.ItemID, "", 200))
		if got["kind"] != kind || got["item_kind"] != kind {
			t.Fatal(got)
		}
		if kind == "QUESTION" {
			options, _ := got["options"].([]any)
			if got["prompt"] != "Which?" || len(options) != 2 || options[1] != "B" {
				t.Fatal(got)
			}
		} else if got["tool"] != "exec" || got["command"] != "pwd" {
			t.Fatal(got)
		}
	}
}

func (fileViewHost) Call(_ context.Context, _ string, f *handsv1.HostFrame) (*seams.DaemonResult, error) {
	data := `{"entries":[{"path":"dir/file.md","size":7},{"path":"dir","is_dir":true}],"truncated":true}`
	if f.Fs.Op == handsv1.FsOpRead {
		data = `{"rel_path":"dir/file.md","content":"example"}`
		if f.Fs.RelPath == "legacy" {
			data = `{"content":"old"}`
		}
	}
	return &seams.DaemonResult{PayloadJSON: json.RawMessage(data), ETag: "rev", Status: "COMPLETED"}, nil
}

func TestFileViewResponseAliases(t *testing.T) {
	f, _ := waveFixture(t)
	f.server.execHost = fileViewHost{}
	if err := f.server.repo.CreateWorkspace(t.Context(), seams.Workspace{UserID: f.user, SessionID: "s", WorkspaceID: "w", ExecutionKind: "LOCAL"}); err != nil {
		t.Fatal(err)
	}
	const prefix = "/v1/workspaces/w/fs/"
	for _, p := range []string{"dir/file.md", "legacy"} {
		result := waveDecode[map[string]any](t, f.request("GET", prefix+"read?path="+p, "", 200))
		if result["path"] != p || result["rel_path"] != p || result["etag"] != "rev" {
			t.Fatal(result)
		}
	}
	tree := waveDecode[struct {
		Entries   []map[string]any
		Truncated bool
	}](t, f.request("GET", prefix+"tree", "", 200))
	if !tree.Truncated || len(tree.Entries) != 2 || tree.Entries[0]["name"] != "file.md" || tree.Entries[0]["path"] != "dir/file.md" || tree.Entries[0]["size"] != float64(7) || tree.Entries[1]["is_dir"] != true || tree.Entries[1]["size"] != float64(0) {
		t.Fatal(tree)
	}
}

func TestCancelIsTurnScopedAndTerminalSafe(t *testing.T) {
	f, _ := waveFixture(t)
	repo := f.server.repo
	ctx := t.Context()
	for id, status := range map[string]string{"old": "SUCCEEDED", "live": "WAITING", "next": "QUEUED"} {
		if err := repo.CreateTurn(ctx, nil, seams.Turn{TurnID: id, ThreadID: "t", UserID: f.user, Status: status, Revision: 3}); err != nil {
			t.Fatal(err)
		}
		if err := repo.CreateInteraction(ctx, nil, seams.Interaction{UserID: f.user, ThreadID: "t", TurnID: id, InteractionID: id, Status: "PENDING"}); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.OpenUserInboxItem(ctx, seams.UserInboxItem{ItemID: id, UserID: f.user, ThreadID: "t", SessionID: "s", Kind: "QUESTION", DedupKey: id, PayloadJSON: json.RawMessage(`{"turn_id":"` + id + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	cancel := func(id, revision string, code int) string {
		return string(f.request("POST", "/v1/threads/t/turns/"+id+"/control", `{"kind":"CANCEL","request_id":"req-`+id+`","expected_revision":`+revision+`}`, code))
	}
	if !strings.Contains(cancel("old", "1", 200), "SUCCEEDED") {
		t.Fatal("late cancel flipped success")
	}
	cancel("live", "2", 409)
	cancel("live", "3", 200)
	cancel("live", "3", 200)
	for _, id := range []string{"old", "live", "next"} {
		it, err := repo.GetUserInboxItem(ctx, f.user, id)
		if err != nil {
			t.Fatal(err)
		}
		interaction, err := repo.GetInteraction(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if (it.Status == "CANCELLED") != (id == "live") || (interaction.Status == "CANCELLED") != (id == "live") {
			t.Fatal(id, it.Status, interaction.Status)
		}
	}
	turn, _ := repo.GetTurn(ctx, "live")
	if turn.Serial != 1 || turn.Revision != 4 {
		t.Fatal(turn)
	}
}

func TestBotProfileMergeAndStaleETag(t *testing.T) {
	f, _ := waveFixture(t)
	const path = "/v1/bots/b"
	req := func(method, tag, body string, code int) string {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("If-Match", tag)
		r.Header.Set("Authorization", "Bearer "+f.user)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s: %d %s", method, w.Code, w.Body.String())
		}
		return w.Header().Get("ETag")
	}
	tag := req("GET", "", "", 200)
	req("PATCH", tag, `{"profile_json":{"description":"patched"}}`, 200)
	req("PATCH", tag, `{"instructions":"stale"}`, 412)
	b, _ := f.server.repo.GetBot(t.Context(), f.user, "b")
	if !strings.Contains(string(b.ProfileJSON), "Helper") || !strings.Contains(string(b.ProfileJSON), "patched") {
		t.Fatal(string(b.ProfileJSON))
	}
}
