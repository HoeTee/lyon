package gateway_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestV11AccountAndProposals(t *testing.T) {
	e := newTestEnv(t)
	ctx := t.Context()
	call := func(method, path string, body map[string]any, status int) map[string]any {
		t.Helper()
		var in any
		if body != nil {
			if method != "PATCH" {
				body["request_id"] = uuid.Must(uuid.NewV7()).String()
			}
			in = body
		}
		resp, raw := doJSON(t, method, e.pubURL+"/v1"+path, e.humanToken, in)
		if resp.StatusCode != status {
			t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, raw)
		}
		var result map[string]any
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	caps := call("GET", "/capabilities", nil, 200)
	if caps["contract_version"] != "1.1.0" || caps["streams"].(map[string]any)["usage_counters"] != float64(5) {
		t.Fatal(caps)
	}
	session := call("POST", "/sessions", map[string]any{"execution_kind": "NONE"}, 201)
	sid, bid, tid := session["session_id"].(string), session["bot_id"].(string), session["thread_id"].(string)
	call("DELETE", "/bots/"+bid, nil, 409)
	for _, kind := range []string{"UNKNOWN_RECONCILE", "BOT_CREATE_PROPOSAL", "ROUTINE_CREATE_PROPOSAL"} {
		payload := json.RawMessage(`{"slug":"peer","instructions":"answer briefly"}`)
		if kind == "ROUTINE_CREATE_PROPOSAL" {
			payload = json.RawMessage(`{"cron_expr":"0 9 * * *","prompt":"daily"}`)
		}
		item, err := e.repo.OpenUserInboxItem(ctx, seams.UserInboxItem{UserID: "u_alice", SessionID: sid, BotID: bid, ThreadID: tid, ItemID: kind, DedupKey: kind, Kind: kind, PayloadJSON: payload})
		if err != nil {
			t.Fatal(err)
		}
		path := "/inbox/" + item.ItemID + "/resolve"
		body := map[string]any{"decision": "CONFIRM"}
		if kind == "UNKNOWN_RECONCILE" {
			call("POST", path, body, 400)
			continue
		}
		resp, _ := doJSON(t, "POST", e.pubURL+"/v1"+path, e.botToken, body)
		if resp.StatusCode != 403 {
			t.Fatalf("bot confirmed %s", kind)
		}
		call("POST", path, body, 200)
	}
	peer, err := e.repo.GetBotBySlug(ctx, "u_alice", sid, "peer")
	if err != nil || !strings.Contains(string(peer.ProfileJSON), "answer briefly") {
		t.Fatalf("peer %v %v", peer, err)
	}
	if got := call("GET", "/bots/"+bid+"/schedules", nil, 200); len(got["schedules"].([]any)) != 1 {
		t.Fatal(got)
	}
	path := "/bots/" + peer.BotID
	if got := call("PATCH", path, map[string]any{"hidden": true}, 200); got["hidden"] != true {
		t.Fatal(got)
	}
	project := map[string]any{"session_id": sid, "workspace_binding_key": "demo"}
	th := call("POST", path+"/threads/project", project, 200)
	if th["kind"] != "BOT_PROJECT" || th["thread_id"] != call("POST", path+"/threads/project", project, 200)["thread_id"] {
		t.Fatal(th)
	}
	call("POST", "/me/memories", map[string]any{"key": "language", "content": "Go"}, 201)
	if got := call("GET", "/me/memories", nil, 200); got["memories"].([]any)[0].(map[string]any)["content"] != "Go" {
		t.Fatal(got)
	}
	call("POST", path+"/schedules", map[string]any{"cron_expr": "*/5 * * * *", "prompt": "check"}, 201)
	if got := call("GET", path+"/schedules", nil, 200); len(got["schedules"].([]any)) != 1 {
		t.Fatal(got)
	}
	call("PUT", "/me/webhooks", map[string]any{"channel": "alerts", "url": "https://example.org/notify", "secret_ref": "private"}, 200)
	hooks := call("GET", "/me/webhooks", nil, 200)["webhooks"].([]any)
	if len(hooks) != 1 || hooks[0].(map[string]any)["secret_ref"] != "***" {
		t.Fatal(hooks)
	}
	stored, err := e.repo.ListUserWebhooks(ctx, "u_alice")
	if err != nil || len(stored) != 1 || !strings.HasPrefix(stored[0].SecretRef, "v1:") {
		t.Fatal("webhook secret not encrypted")
	}
	id := stored[0].WebhookID
	call("PUT", "/me/webhooks", map[string]any{"webhook_id": id, "url": "https://example.org/new"}, 200)
	call("PUT", "/me/webhooks", map[string]any{"webhook_id": id, "enabled": false}, 200)
	edited, err := e.repo.ListUserWebhooks(ctx, "u_alice")
	if err != nil || len(edited) != 1 || edited[0].Enabled || edited[0].SecretRef != stored[0].SecretRef || edited[0].URL != "https://example.org/new" {
		t.Fatal("partial webhook edit failed")
	}
	for _, method := range []string{"DELETE", "PUT"} {
		if resp, _ := doJSON(t, method, e.pubURL+"/v1/me/webhooks"+map[string]string{"DELETE": "/" + id}[method], e.adminToken, map[string]any{"webhook_id": id, "enabled": true}); resp.StatusCode != 404 {
			t.Fatalf("foreign webhook %s: %d", method, resp.StatusCode)
		}
	}
	if resp, _ := doJSON(t, "DELETE", e.pubURL+"/v1/me/webhooks/"+id, e.humanToken, nil); resp.StatusCode != 204 {
		t.Fatal(resp.StatusCode)
	}
	if rows := call("GET", "/me/webhooks", nil, 200)["webhooks"].([]any); len(rows) != 0 {
		t.Fatal("webhook not deleted")
	}
	for _, kind := range []string{"user_message", "tool_result"} {
		if _, err := e.repo.AppendThreadEvent(ctx, nil, seams.ThreadEvent{UserID: "u_alice", ThreadID: tid, Kind: kind, Status: "COMMITTED", Payload: json.RawMessage(`{"content":"hello"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	history := call("GET", "/threads/"+tid+"/history", nil, 200)["items"].([]any)
	if len(history) != 1 || history[0].(map[string]any)["content"] != "hello" {
		t.Fatal(history)
	}
	call("PUT", "/me/primary-bot", map[string]any{"bot_id": peer.BotID}, 200)
	if got := call("DELETE", "/bots/"+bid, nil, 202); got["lifecycle_status"] != "REMOVED" || got["unresolved_count"] != float64(0) {
		t.Fatal(got)
	}
}

func TestV11AccountSSECursor(t *testing.T) {
	e := newTestEnv(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var seq int64
	for _, kind := range []string{"bot.created", "bot.progress"} {
		var err error
		seq, err = e.repo.AppendUserFeed(ctx, "u_alice", kind, []byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, "GET", e.pubURL+"/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.humanToken)
	req.Header.Set("Last-Event-ID", strconv.FormatInt(seq-1, 10))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatal(resp.Status)
	}
	scanner := bufio.NewScanner(resp.Body)
	var id, event string
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "id: "):
			id = line[4:]
		case strings.HasPrefix(line, "event: "):
			event = line[7:]
		case strings.HasPrefix(line, "data: "):
			var feed seams.UserFeedEvent
			if json.Unmarshal([]byte(line[6:]), &feed) != nil || feed.Kind != "bot.progress" || feed.FeedSeq != seq || event != "user_feed" || id != strconv.FormatInt(seq, 10) {
				t.Fatal(id, event, line)
			}
			return
		}
	}
	t.Fatalf("missing user feed: %v", scanner.Err())
}
