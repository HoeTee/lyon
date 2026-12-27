package gateway_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/gateway"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestMessageInteractionsAndColdReads(t *testing.T) {
	cloud := &cloudRecorder{calls: make(chan seams.WorkspaceSpec, 8)}
	e := newTestEnvWithCloud(t, cloud)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	_, raw := doJSON(t, "POST", e.pubURL+"/v1/sessions", e.humanToken, map[string]any{"execution_kind": "CLOUD", "wake_cloud": false})
	var sess struct {
		Thread    string          `json:"thread_id"`
		Bot       string          `json:"bot_id"`
		Workspace seams.Workspace `json:"workspace"`
	}
	if json.Unmarshal(raw, &sess) != nil || sess.Thread == "" {
		t.Fatal(string(raw))
	}
	if err := e.repo.UpdateWorkspaceStatus(ctx, sess.Workspace.WorkspaceID, "SLEEPING"); err != nil {
		t.Fatal(err)
	}
	base := e.pubURL + "/v1/threads/" + sess.Thread
	bot := e.pubURL + "/v1/bots/" + sess.Bot
	appendEvent := func(kind, payload string) {
		t.Helper()
		if _, err := e.repo.AppendThreadEvent(ctx, nil, seams.ThreadEvent{ThreadID: sess.Thread, UserID: "u_alice", Kind: kind, Payload: json.RawMessage(payload)}); err != nil {
			t.Fatal(err)
		}
	}
	appendEvent("assistant_message", `{"content":"same"}`)
	appendEvent("assistant_message", `{"content":"same"}`)
	appendEvent("assistant_message", `{"content":"private","private":true}`)
	post := func(path, token string, body any, status int) string {
		t.Helper()
		resp, b := doJSON(t, "POST", base+path, token, body)
		if resp.StatusCode != status {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, b)
		}
		return string(b)
	}
	toggle := "/messages/1/reactions/toggle"
	for _, bad := range []string{"", " ", "abc", "🎉🎉", "\x00", strings.Repeat("🎉", 10)} {
		post(toggle, e.humanToken, map[string]string{"emoji": bad}, 400)
	}
	req := map[string]string{"emoji": "👩🏽‍💻", "request_id": uuid.NewString()}
	post(toggle, e.botToken, req, 403)
	if r, _ := doJSON(t, "PATCH", e.pubURL+"/v1/speech/providers/missing", e.botToken, map[string]string{"name": "edit"}); r.StatusCode != 403 {
		t.Fatal(r.StatusCode)
	}
	post(toggle, e.adminToken, req, 404)
	post("/messages/3/reactions/toggle", e.humanToken, req, 404)
	for range 2 {
		if !strings.Contains(post(toggle, e.humanToken, req, 200), `"active":true`) {
			t.Fatal("replay changed toggle")
		}
	}
	req["emoji"] = "👍"
	post(toggle, e.humanToken, req, 409)
	delete(req, "request_id")
	post(toggle, e.humanToken, req, 200)
	if !strings.Contains(post(toggle, e.humanToken, req, 200), `"active":false`) {
		t.Fatal("remove failed")
	}
	type row struct {
		ID        string `json:"message_id"`
		Reactions []seams.Reaction
		Reply     *seams.ReplyTo `json:"reply_to"`
	}
	get := func(url string) []byte {
		t.Helper()
		r, b := doJSON(t, "GET", url, e.humanToken, nil)
		if r.StatusCode != 200 || strings.Contains(string(b), "private") {
			t.Fatalf("%s: %d %s", url, r.StatusCode, b)
		}
		return b
	}
	get(bot + "/progress")
	get(e.pubURL + "/v1/bots")
	var page struct{ Items []row }
	if json.Unmarshal(get(bot+"/history"), &page) != nil || len(page.Items) != 2 || page.Items[0].ID != "1" || page.Items[1].ID != "2" || len(page.Items[1].Reactions) != 0 || len(page.Items[0].Reactions) != 1 || page.Items[0].Reactions[0].Emoji != "👩🏽‍💻" {
		t.Fatal(page)
	}
	if json.Unmarshal(get(base+"/history?before_seq=2"), &page) != nil || len(page.Items) != 1 || len(page.Items[0].Reactions) != 1 {
		t.Fatal(page)
	}
	if ws, err := e.repo.GetWorkspace(ctx, "u_alice", sess.Workspace.WorkspaceID); err != nil || ws.Status != "SLEEPING" || len(cloud.calls) != 0 {
		t.Fatal("cold reads woke cloud", err)
	}
	reply := map[string]string{"message_id": "3", "excerpt": "same"}
	turn := map[string]any{"request_id": uuid.NewString(), "input": "reply body", "reply_to": reply}
	post("/turns", e.humanToken, turn, 404)
	reply["message_id"] = "2"
	reply["excerpt"] = strings.Repeat("界", 501)
	post("/turns", e.humanToken, turn, 400)
	reply["excerpt"] = "  same\n\tline\u0000"
	post("/turns", e.humanToken, turn, 202)
	reply["message_id"] = "1"
	post("/turns", e.humanToken, turn, 409)
	items, err := e.repo.ListPendingInbox(ctx, sess.Thread, 10)
	var submitted struct {
		Input string
		Reply seams.ReplyTo `json:"reply_to"`
	}
	if err != nil || len(items) != 1 || json.Unmarshal(items[0].Payload, &submitted) != nil || submitted.Input != "reply body" || submitted.Reply.MessageID != "2" || submitted.Reply.Excerpt != "same line" {
		t.Fatal(submitted, err)
	}
	payload, _ := json.Marshal(map[string]any{"content": submitted.Input, "reply_to": submitted.Reply})
	appendEvent("user_message", string(payload))
	for _, url := range []string{base + "/snapshot", bot + "/history"} {
		if !strings.Contains(string(get(url)), `"reply_to":{"message_id":"2","excerpt":"same line"}`) {
			t.Fatal(url)
		}
	}
	frames, err := readSSEFrames(ctx, base+"/events", e.humanToken, "2", 4)
	if err != nil || len(frames) != 4 || !strings.Contains(frames[0].Data, "message.reaction") || !strings.Contains(frames[2].Data, `"active":false`) || !strings.Contains(frames[3].Data, `"reply_to"`) || !strings.Contains(frames[3].Data, `"message_id":"7"`) {
		t.Fatal(frames, err)
	}
}

type stalledDeltaReader struct {
	*rediscache.MemoryCache
	started chan string
}

func (c *stalledDeltaReader) ReadDeltaStream(ctx context.Context, tid, anchor string, block time.Duration) ([]rediscache.DeltaStreamEntry, error) {
	if block > 0 {
		c.started <- anchor
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c.MemoryCache.ReadDeltaStream(ctx, tid, anchor, block)
}

func TestDeltaWatermarks(t *testing.T) {
	e := newTestEnv(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, raw := doJSON(t, "POST", e.pubURL+"/v1/sessions", e.humanToken, map[string]any{})
	var sess struct {
		Thread string `json:"thread_id"`
	}
	if json.Unmarshal(raw, &sess) != nil || sess.Thread == "" {
		t.Fatal("missing thread")
	}
	path := "/v1/threads/" + sess.Thread + "/events"
	delta := func(text string) string {
		id, err := e.cache.AppendDeltaStream(ctx, sess.Thread, fmt.Appendf(nil, `{"turn_id":"reply","text":%q}`, text))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	commit := func(kind, body string) {
		if _, err := e.repo.AppendThreadEvent(ctx, nil, seams.ThreadEvent{ThreadID: sess.Thread, TurnID: "reply", Kind: kind, Payload: json.RawMessage(body)}); err != nil {
			t.Fatal(err)
		}
	}
	first := delta("first")
	commit("assistant_message", fmt.Sprintf(`{"content":"first","delta_cursor":%q}`, first))
	second := delta("second")
	frames, err := readSSEFrames(ctx, e.pubURL+path, e.humanToken, "", 2)
	if err != nil || len(frames) != 2 || frames[0].Event != "durable" || frames[1].Event != "delta" || !strings.Contains(frames[1].Data, `"delta_id":"`+second+`"`) {
		t.Fatal(frames, err)
	}
	cache := &stalledDeltaReader{e.cache, make(chan string, 1)}
	srv := httptest.NewServer(gateway.NewPublicServer(gateway.PublicConfig{Repo: e.repo, Auth: e.auth, Cache: cache, SSEPollInterval: 10 * time.Millisecond}).Handler())
	defer srv.Close()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+path+"?delta_cursor=$", nil)
	req.Header.Set("Authorization", "Bearer "+e.humanToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	select {
	case anchor := <-cache.started:
		if anchor != second {
			t.Fatalf("live anchor %q, want %q", anchor, second)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	third := delta("return")
	commit("assistant_message", fmt.Sprintf(`{"content":"return","delta_cursor":%q}`, third))
	commit("turn.succeeded", `{}`)
	_ = e.cache.PublishWake(ctx, seams.WakeThreadChannel(sess.Thread))
	scanner := bufio.NewScanner(resp.Body)
	for _, want := range []string{"assistant_message", `"delta_id":"` + third + `"`, "assistant_message", "turn.succeeded"} {
		for scanner.Scan() && !strings.HasPrefix(scanner.Text(), "data: ") {
		}
		if !strings.Contains(scanner.Text(), want) {
			t.Fatalf("want %s, got %s (%v)", want, scanner.Text(), scanner.Err())
		}
	}
}

func TestLiveDeltaFlushAcrossToolsAndPeerReturn(t *testing.T) {
	e := newTestEnv(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, raw := doJSON(t, "POST", e.pubURL+"/v1/sessions", e.humanToken, map[string]any{})
	var sess struct {
		Thread string `json:"thread_id"`
	}
	_ = json.Unmarshal(raw, &sess)
	req, _ := http.NewRequestWithContext(ctx, "GET", e.pubURL+"/v1/threads/"+sess.Thread+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+e.humanToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewScanner(resp.Body)
	next := func() string {
		t.Helper()
		for reader.Scan() {
			if strings.HasPrefix(reader.Text(), "data: ") {
				return reader.Text()
			}
		}
		t.Fatal(reader.Err())
		return ""
	}
	for round, turn := range []string{"parent", "parent", "return"} {
		var ids []string
		for i := range 96 {
			kind := "text"
			if i == 0 {
				kind = "thinking"
			}
			payload := fmt.Sprintf(`{"turn_id":%q,"kind":"assistant.%s.delta","text":"%d"}`, turn, kind, i)
			id, err := e.cache.AppendDeltaStream(ctx, sess.Thread, []byte(payload))
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
			if i == 0 {
				if line := next(); !strings.Contains(line, "assistant.thinking.delta") || !strings.Contains(line, id) {
					t.Fatal(line)
				}
			}
		}
		commit := func(kind, body string) {
			if _, err := e.repo.AppendThreadEvent(ctx, nil, seams.ThreadEvent{ThreadID: sess.Thread, TurnID: turn, Kind: kind, Payload: json.RawMessage(body)}); err != nil {
				t.Fatal(err)
			}
		}
		commit("assistant_message", fmt.Sprintf(`{"content":"draft","delta_cursor":%q}`, ids[len(ids)-1]))
		if round != 0 {
			commit("turn.succeeded", `{}`)
		}
		_ = e.cache.PublishWake(ctx, seams.WakeThreadChannel(sess.Thread))
		for _, id := range ids[1:] {
			if line := next(); !strings.Contains(line, `"delta_id":"`+id+`"`) || !strings.Contains(line, "assistant.text.delta") {
				t.Fatal(round, id, line)
			}
		}
		if line := next(); !strings.Contains(line, "assistant_message") {
			t.Fatal(line)
		}
		if round != 0 {
			if line := next(); !strings.Contains(line, "turn.succeeded") {
				t.Fatal(line)
			}
		}
	}
}
