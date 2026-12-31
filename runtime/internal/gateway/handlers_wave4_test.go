package gateway

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func waveFixture(t *testing.T) (*speechFixture, func(string, string, string, time.Time)) {
	t.Helper()
	f := newSpeechFixture(t)
	repo := memory.New()
	f.server.repo = repo
	if err := repo.CreateSessionWithPrimaryBot(t.Context(), f.user, seams.Session{SessionID: "s"}, seams.Bot{BotID: "b", Slug: "helper", ProfileJSON: json.RawMessage(`{"display_name":"Helper"}`)}, seams.Thread{ThreadID: "t"}, nil); err != nil {
		t.Fatal(err)
	}
	return f, func(turn, kind, payload string, at time.Time) {
		t.Helper()
		if _, err := repo.AppendThreadEvent(t.Context(), nil, seams.ThreadEvent{ThreadID: "t", TurnID: turn, Kind: kind, Payload: json.RawMessage(payload), CreatedAt: at, Status: "COMMITTED"}); err != nil {
			t.Fatal(err)
		}
	}
}

func waveDecode[T any](t *testing.T, data []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestWave4Artifacts(t *testing.T) {
	f, appendEvent := waveFixture(t)
	at := time.Now().UTC().Truncate(time.Second)
	if err := f.server.repo.CreateArtifact(t.Context(), seams.Artifact{UserID: f.user, ArtifactID: "upload", Filename: "notes.md", MimeType: "text/markdown", SizeBytes: 12}); err != nil {
		t.Fatal(err)
	}
	appendEvent("one", "user.message", `{"attachment_artifact_ids":["upload"]}`, at)
	appendEvent("one", "assistant.message", `{"content":"old","artifact_id":"a","filename":"clip.MP4"}`, at)
	appendEvent("two", "assistant.message", `{"content":"watch","artifacts":[{"artifact_id":"a","filename":"clip.MP4"},{"artifact_id":"b","filename":"clip.MP4"}]}`, at)
	appendEvent("two", "tool_result", `{"role":"tool","content":"{\"artifact_id\":\"c\",\"filename\":\"sound\",\"mime_type\":\"audio/flac\"}"}`, at)
	if _, err := f.server.repo.AppendThreadEvent(t.Context(), nil, seams.ThreadEvent{ThreadID: "t", Kind: "tool.result", Status: "ABORTED", Payload: json.RawMessage(`{"artifact_id":"failed"}`)}); err != nil {
		t.Fatal(err)
	}
	const path = "/v1/threads/t/artifacts"
	type page struct {
		Items []threadArtifactItem
		More  bool  `json:"has_more"`
		Next  int64 `json:"next_before_seq"`
	}
	get := func(query string) page { return waveDecode[page](t, f.request("GET", path+query, "", 200)) }
	all := get("")
	if len(all.Items) != 4 || all.Items[0].Origin != "tool" || all.Items[0].Kind != "media" || all.Items[0].TurnID != "two" || !all.Items[0].CreatedAt.Equal(at) {
		t.Fatal(all)
	}
	clips := get("?kind=media&q=CLip&limit=1")
	if len(clips.Items) != 2 || clips.Items[0].ID == clips.Items[1].ID || clips.More {
		t.Fatal(clips)
	}
	files := get("?kind=files")
	if len(files.Items) != 1 || files.Items[0].Filename != "notes.md" || files.Items[0].Size != 12 {
		t.Fatal(files)
	}
	first := get("?limit=2")
	if !first.More || first.Next != 3 || len(first.Items) != 3 {
		t.Fatal(first)
	}
	if last := get("?before_seq=3"); len(last.Items) != 1 || last.Items[0].ID != "upload" || last.More {
		t.Fatal(last)
	}
	for _, url := range []string{"/v1/threads/t/history", "/v1/bots/b/history"} {
		history := waveDecode[struct{ Items []historyMessage }](t, f.request("GET", url, "", 200)).Items
		if len(history) != 4 || history[2].CreatedAt == nil || !history[2].CreatedAt.Equal(at) || len(history[2].Artifacts) != 2 || history[3].Content != "" || len(history[3].Artifacts) != 1 {
			t.Fatal(history)
		}
		for i, turn := range []string{"one", "one", "two", "two"} {
			if history[i].TurnID != turn {
				t.Fatalf("%s item %d: got turn %q, want %q", url, i, history[i].TurnID, turn)
			}
		}
	}
	f.request("GET", path+"?kind=invalid", "", 400)
	f.user = rand.Text()
	f.request("GET", path, "", 404)
}

func TestWave4Usage(t *testing.T) {
	f, appendEvent := waveFixture(t)
	now := time.Now().UTC()
	appendEvent("old", "turn.usage", `{"total_tokens":1000}`, now.AddDate(0, 0, -7))
	appendEvent("one", "user_message", `{"content":"hello"}`, now)
	appendEvent("one", "turn.usage", `{"usage":{"tokens_in":2,"tokens_out":1,"total_tokens":3}}`, now)
	appendEvent("one", "turn.usage", `{"usage":{"tokens_in":5,"tokens_out":4,"total_tokens":9}}`, now)
	appendEvent("two", "user_message", `{"routine_id":"rt_1"}`, now)
	appendEvent("two", "turn.usage", `{"total_tokens":2}`, now)
	appendEvent("two", "bot_message", `{"content":"follow up"}`, now)
	appendEvent("two", "turn.usage", `{"input_tokens":2,"output_tokens":3}`, now)
	appendEvent("three", "bot_message", `{"content":"report"}`, now)
	appendEvent("three", "user_message", `{"content":"[From human] steer"}`, now)
	appendEvent("three", "turn.usage", `{"tokens_in":3,"tokens_out":1}`, now)
	get := func(q string) accountUsage {
		return waveDecode[accountUsage](t, f.request("GET", "/v1/me/usage"+q, "", 200))
	}
	u := get("")
	if u.Total != 18 || u.Turns != 3 || u.Input != 10 || u.Output != 8 || len(u.Daily) != 7 || u.Daily[0].Total != 0 || u.Daily[6].Total != 18 || u.Daily[6].Routines != 5 || u.Daily[6].Bot != 4 || u.Daily[6].You != 9 {
		t.Fatal(u)
	}
	if len(u.ByBot) != 1 || u.ByBot[0].DisplayName != "Helper" || u.ByBot[0].Tokens != 18 || u.ByBot[0].Turns != 3 || len(u.BySource) != 3 {
		t.Fatal(u)
	}
	for _, g := range u.BySource {
		if g.Turns != 1 || g.Tokens != map[string]int64{"you": 9, "routines": 5, "bot": 4}[g.Source] {
			t.Fatal(g)
		}
	}
	if len(get("?days=0").Daily) != 1 || len(get("?days=31").Daily) != 30 {
		t.Fatal("days not clamped")
	}
	f.user = rand.Text()
	if get("").Total != 0 {
		t.Fatal("usage crossed users")
	}
}

func TestWave4Preferences(t *testing.T) {
	f, _ := waveFixture(t)
	const path = "/v1/me/preferences"
	get := func() seams.AccountPreferences {
		return waveDecode[seams.AccountPreferences](t, f.request("GET", path, "", 200))
	}
	defaults := get()
	if defaults.Timezone != "auto" || defaults.Language != "auto" || defaults.Accent != "bot_color" || !defaults.SpellCheck {
		t.Fatal(defaults)
	}
	body := `{"request_id":"` + uuid.Must(uuid.NewV7()).String() + `","timezone":"Asia/Shanghai","accent":"#ABC123","language":"zh-CN","spell_check":false}`
	saved := waveDecode[seams.AccountPreferences](t, f.request("PUT", path, body, 200))
	if _, err := time.Parse(time.RFC3339, saved.UpdatedAt); err != nil || saved.Timezone != "Asia/Shanghai" || saved.SpellCheck || saved.Accent != "#ABC123" || saved.Language != "zh-CN" {
		t.Fatal(saved)
	}
	f.request("PUT", path, `{"timezone":"Mars/City"}`, 400)
	f.request("PUT", path, `{"accent":"url(bad)"}`, 400)
	f.request("PUT", path, `{"language":"invalid"}`, 400)
	f.request("PUT", path, strings.Replace(body, "false", "true", 1), 409)
	f.server = NewPublicServer(PublicConfig{Auth: speechTestAuth{}, Repo: f.server.repo})
	f.handler = f.server.Handler()
	if !reflect.DeepEqual(get(), saved) {
		t.Fatal("preferences lost on restart")
	}
	f.request("PUT", path, `{"timezone":"UTC"}`, 200)
	if !reflect.DeepEqual(waveDecode[seams.AccountPreferences](t, f.request("PUT", path, body, 200)), saved) || get().Timezone != "UTC" {
		t.Fatal("replay overwrote newer preferences")
	}
	f.user = rand.Text()
	if !reflect.DeepEqual(get(), defaults) {
		t.Fatal("preferences crossed users")
	}
}

func TestSidebarPreferences(t *testing.T) {
	f, _ := waveFixture(t)
	const path = "/v1/me/preferences"
	put := func(body string) seams.AccountPreferences {
		return waveDecode[seams.AccountPreferences](t, f.request("PUT", path, body, 200))
	}
	get := func() seams.AccountPreferences {
		return waveDecode[seams.AccountPreferences](t, f.request("GET", path, "", 200))
	}
	if p := get(); !reflect.DeepEqual(p.Sidebar, seams.SidebarPreferences{Sections: []seams.SidebarSection{}, PinnedBotIDs: []string{}}) {
		t.Fatal(p)
	}
	body := `{"request_id":"` + uuid.Must(uuid.NewV7()).String() + `","expected_sidebar_revision":0,"sidebar":{"sections":[{"id":" x ","name":" Work ","bot_ids":["a","b","a"],"collapsed":true}],"pinned_bot_ids":["b","b"]}}`
	first := put(body)
	want := seams.SidebarPreferences{Revision: 1, Sections: []seams.SidebarSection{{ID: "x", Name: "Work", BotIDs: []string{"a", "b"}, Collapsed: true}}, PinnedBotIDs: []string{"b"}}
	if !reflect.DeepEqual(first.Sidebar, want) {
		t.Fatal(first)
	}
	badCAS := `{"expected_sidebar_revision":null,"sidebar":{"pinned_bot_ids":["x"]}}`
	if e := waveDecode[APIError](t, f.request("PUT", path, badCAS, 400)); e.Code != "INVALID" || !reflect.DeepEqual(get(), first) {
		t.Fatal("null CAS must fail without changing preferences", e)
	}
	if p := put(`{"accent":"red","sidebar":{}}`); p.Accent != "red" || !reflect.DeepEqual(p.Sidebar, want) {
		t.Fatal(p)
	}
	latest := put(`{"sidebar":{"pinned_bot_ids":[]},"expected_sidebar_revision":1}`)
	want.Revision = 2
	want.PinnedBotIDs = []string{}
	if latest.Accent != "red" || !reflect.DeepEqual(latest.Sidebar, want) {
		t.Fatal(latest)
	}
	type conflict struct {
		APIError
		Preferences seams.AccountPreferences `json:"preferences"`
	}
	for _, stale := range []string{`{"expected_sidebar_revision":1,"sidebar":{"sections":[]}}`, `{"expected_sidebar_revision":0,"accent":"blue"}`} {
		c := waveDecode[conflict](t, f.request("PUT", path, stale, 409))
		if c.Code != "STALE_REVISION" || c.Message != "sidebar revision conflict" || c.TraceID == "" || !reflect.DeepEqual(c.Preferences, latest) {
			t.Fatal(c)
		}
	}
	if !reflect.DeepEqual(put(body), first) || !reflect.DeepEqual(get(), latest) {
		t.Fatal("replay changed state")
	}
	c := waveDecode[APIError](t, f.request("PUT", path, strings.Replace(body, "Work", "Other", 1), 409))
	if c.Code != "CONFLICT" || c.Message != "request_id already used" || c.TraceID == "" {
		t.Fatal(c)
	}
	if p := put(`{"sidebar":{"sections":[]}}`); p.Sidebar.Revision != 3 || p.Sidebar.Sections == nil || len(p.Sidebar.Sections) != 0 {
		t.Fatal(p)
	}
}

func TestSidebarInvalid(t *testing.T) {
	f, _ := waveFixture(t)
	const path = "/v1/me/preferences"
	sections := make([]seams.SidebarSection, 101)
	for i := range sections {
		sections[i] = seams.SidebarSection{ID: fmt.Sprint(i), Name: "n", BotIDs: []string{}}
	}
	tooMany, _ := json.Marshal(sections)
	ids := func(n int) string { return `[` + strings.Repeat(`"x",`, n-1) + `"x"]` }
	for _, payload := range []string{
		`{"request_id":null}`, `{"timezone":null}`, `{"accent":null}`, `{"language":null}`, `{"spell_check":null}`,
		`{"sidebar":null}`, `{"sidebar":{"sections":null}}`, `{"sidebar":{"pinned_bot_ids":null}}`,
		`{"expected_sidebar_revision":-1}`, `{"request_id":"bad"}`, `{"sidebar":{"revision":1}}`,
		`{"sidebar":{"sections":` + string(tooMany) + `}}`,
		`{"sidebar":{"sections":[{"id":"s","name":"n","bot_ids":[]},{"id":" s ","name":"n","bot_ids":[]}]}}`,
		`{"sidebar":{"sections":[{"id":"s","name":"n"}]}}`,
		`{"sidebar":{"sections":[{"id":" ","name":"x","bot_ids":[]}]}}`,
		`{"sidebar":{"sections":[{"id":"` + strings.Repeat("a", 129) + `","name":"x","bot_ids":[]}]}}`,
		`{"sidebar":{"sections":[{"id":"x","name":"` + strings.Repeat("界", 81) + `","bot_ids":[]}]}}`,
		`{"sidebar":{"sections":[{"id":"x","name":" ","bot_ids":[]}]}}`,
		`{"sidebar":{"sections":[{"id":"x","name":"n","bot_ids":` + ids(501) + `}]}}`,
		`{"sidebar":{"sections":[{"id":"x","name":"n","bot_ids":[""]}]}}`,
		`{"sidebar":{"pinned_bot_ids":` + ids(101) + `}}`,
		`{"sidebar":{"pinned_bot_ids":["` + strings.Repeat("x", 129) + `"]}}`,
		`{"sidebar":{"pinned_bot_ids":["a\u0000b"]}}`,
	} {
		if e := waveDecode[APIError](t, f.request("PUT", path, payload, 400)); e.Code != "INVALID" {
			t.Fatal(e)
		}
	}
	if _, err := f.server.repo.GetAccountPreferences(t.Context(), f.user); err != seams.ErrNotFound {
		t.Fatal("invalid update persisted", err)
	}
	sections[0].ID = strings.Repeat("a", 128)
	sections[0].Name = strings.Repeat("界", 80)
	sections[0].BotIDs = make([]string, 500)
	for i := range sections[0].BotIDs {
		sections[0].BotIDs[i] = fmt.Sprint(i)
	}
	valid, _ := json.Marshal(seams.SidebarUpdate{Sections: sections[:100], PinnedBotIDs: sections[0].BotIDs[:100]})
	f.request("PUT", path, `{"sidebar":`+string(valid)+`}`, 200)
}

func TestLegacyAccountPreferences(t *testing.T) {
	f, _ := waveFixture(t)
	const path = "/v1/me/preferences"
	file := filepath.Join(f.server.speech.dir, "preferences", sha256Hex([]byte(f.user))+".json")
	id := uuid.Must(uuid.NewV7()).String()
	digest := sha256Hex([]byte(`{"request_id":"` + id + `","timezone":"UTC","accent":null,"language":null,"spell_check":null}`))
	if err := saveSpeechJSON(file, map[string]any{"timezone": "Asia/Shanghai", "accent": "pink", "language": "zh-CN", "spell_check": false, "receipts": map[string]any{id: map[string]any{"digest": digest, "value": map[string]any{"timezone": "UTC", "accent": "blue", "language": "auto", "spell_check": true}}}}); err != nil {
		t.Fatal(err)
	}
	p := waveDecode[seams.AccountPreferences](t, f.request("GET", path, "", 200))
	if p.Timezone != "Asia/Shanghai" || p.Accent != "pink" || p.Language != "zh-CN" || p.SpellCheck || p.Sidebar.Sections == nil {
		t.Fatal(p)
	}
	if err := os.WriteFile(file, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	replay := waveDecode[seams.AccountPreferences](t, f.request("PUT", path, `{"request_id":"`+id+`","timezone":"UTC"}`, 200))
	if replay.Timezone != "UTC" || replay.Sidebar.PinnedBotIDs == nil || !reflect.DeepEqual(p, waveDecode[seams.AccountPreferences](t, f.request("GET", path, "", 200))) {
		t.Fatal(replay)
	}
}

func TestWave4Readiness(t *testing.T) {
	f := newSpeechFixture(t)
	var calls atomic.Int32
	var status atomic.Int32
	status.Store(200)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" {
			t.Error("unexpected probe method")
		}
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(int(status.Load()))
		case "/v1/models":
			w.WriteHeader(200)
		default:
			t.Error("unexpected probe path")
			w.WriteHeader(500)
		}
	}))
	defer host.Close()
	check := func(ready bool, reason string) {
		t.Helper()
		v := waveDecode[struct {
			Ready  bool   `json:"local_endpoint_ready"`
			Error  string `json:"local_endpoint_error"`
			Models []speechModel
		}](t, f.request("GET", speechModelsPath, "", 200))
		if v.Ready != ready || v.Error != reason || v.Models[0].LocalReady != ready {
			t.Fatal("wrong probe result")
		}
	}
	check(false, "not_configured")
	t.Setenv("LYON_LOCAL_SPEECH_URL", host.URL+"/v1")
	check(true, "")
	status.Store(500)
	check(true, "")
	if calls.Load() != 1 {
		t.Fatal("probe not cached")
	}
	reset := func() { m := f.server.speech; m.probeMu.Lock(); m.probeExpiry = time.Time{}; m.probeMu.Unlock() }
	reset()
	check(false, "unreachable")
	status.Store(404)
	reset()
	check(true, "")
	if calls.Load() != 4 {
		t.Fatal("expected 404 fallback only")
	}
}

func TestWave4AudioErrors(t *testing.T) {
	f := newSpeechFixture(t)
	check := func(status int, code string) {
		t.Helper()
		data := f.request("POST", "/v1/audio/speech", `{"input":"hello","mode":"local"}`, status)
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("mode", "local")
		part, err := mw.CreateFormFile("file", "test.wav")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write([]byte("audio"))
		_ = mw.Close()
		r := httptest.NewRequest("POST", "/v1/audio/transcriptions", &buf)
		r.Header.Set("Authorization", "Bearer "+f.user)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatal(w.Code)
		}
		for _, body := range [][]byte{data, w.Body.Bytes()} {
			if waveDecode[struct{ Code string }](t, body).Code != code {
				t.Fatalf("expected %s", code)
			}
		}
	}
	check(503, "LOCAL_SIDECAR_UNCONFIGURED")
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer host.Close()
	t.Setenv("LYON_LOCAL_SPEECH_URL", host.URL)
	check(503, "LOCAL_MODEL_NOT_ACTIVE")
	for _, model := range []speechModel{speechCatalog[0], speechCatalog[3]} {
		if err := os.WriteFile(f.server.speech.path(model), []byte("weights"), 0600); err != nil {
			t.Fatal(err)
		}
		f.request("PUT", speechModelsPath+"/"+model.ID+"/activate", "", 200)
	}
	check(502, "LOCAL_SIDECAR_UNREACHABLE")
	host.Close()
	check(502, "LOCAL_SIDECAR_UNREACHABLE")
}
