package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestNotificationTransitionsAndDestinationRetries(t *testing.T) {
	ctx := t.Context()
	s := memory.New()
	var ok, flaky atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["turn_id"] != "turn" || body["thread_id"] != "thread" || body["summary"] == "" || len(body) > 5 {
			t.Error("unexpected summary", body, err)
		}
		switch r.Header.Get("X-Lyon-Event") {
		case "turn.succeeded":
			if body["status"] != "SUCCEEDED" {
				t.Error(body)
			}
		case "interaction.pending":
			if body["interaction_id"] != "ask" || body["kind"] != "APPROVAL" {
				t.Error(body)
			}
		default:
			t.Error("unexpected event")
		}
		if r.URL.Path == "/ok" {
			ok.Add(1)
		} else if flaky.Add(1) <= 2 {
			w.WriteHeader(503)
		}
	}))
	defer server.Close()
	for _, id := range []string{"a-flaky", "ok"} {
		if _, err := s.UpsertUserWebhook(ctx, seams.UserWebhook{WebhookID: id, UserID: "u", Enabled: true, URL: server.URL + "/" + id}); err != nil {
			t.Fatal(err)
		}
	}
	turn := seams.Turn{UserID: "u", ThreadID: "thread", TurnID: "turn", Status: "RUNNING"}
	if err := s.CreateTurn(ctx, nil, turn); err != nil {
		t.Fatal(err)
	}
	turn.Status = "WAITING"
	if err := s.UpdateTurn(ctx, nil, turn); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateInteraction(ctx, nil, seams.Interaction{UserID: "u", ThreadID: "thread", TurnID: "turn", InteractionID: "ask", Kind: "APPROVAL", PromptJSON: json.RawMessage(`{"private":"omit"}`)}); err != nil {
		t.Fatal(err)
	}
	turn.Status = "SUCCEEDED"
	for range 2 {
		if err := s.UpdateTurn(ctx, nil, turn); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	d := WebhookDelivery{Repo: s}
	d.deliverNotifications(ctx, server.Client(), now)
	d.deliverNotifications(ctx, server.Client(), now)
	if ok.Load() != 2 || flaky.Load() != 2 {
		t.Fatalf("first attempts: ok=%d flaky=%d", ok.Load(), flaky.Load())
	}
	later := now.Add(time.Minute)
	pending, err := s.ListPendingNotifications(ctx, later, 10)
	if err != nil || len(pending) != 2 {
		t.Fatal(pending, err)
	}
	for _, n := range pending {
		if n.WebhookID != "a-flaky" || n.Attempts != 1 || !n.NextTryAt.After(now) {
			t.Fatal(n)
		}
		if claimed, err := s.ClaimNotification(ctx, n.NotifID, 0, later, later.Add(time.Minute)); err != nil || claimed {
			t.Fatal("stale claim", err)
		}
	}
	d.deliverNotifications(ctx, server.Client(), later)
	if ok.Load() != 2 || flaky.Load() != 4 {
		t.Fatalf("retry: ok=%d flaky=%d", ok.Load(), flaky.Load())
	}
	if rows, err := s.ListPendingNotifications(ctx, later.Add(time.Hour), 10); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestNotificationDisabledBatchDoesNotStarveNextAccount(t *testing.T) {
	ctx := t.Context()
	s := memory.New()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer server.Close()
	now := time.Now().UTC()
	for _, user := range []string{"first", "next"} {
		h, err := s.UpsertUserWebhook(ctx, seams.UserWebhook{UserID: user, URL: server.URL, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		count := 1
		if user == "first" {
			count = 32
		}
		for range count {
			if err := s.EnqueueNotification(ctx, seams.NotificationItem{UserID: user, NextTryAt: now}); err != nil {
				t.Fatal(err)
			}
		}
		if user == "first" {
			h.Enabled = false
			if _, err := s.UpsertUserWebhook(ctx, *h); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Second)
		}
	}
	d := WebhookDelivery{Repo: s}
	for range 2 {
		d.deliverNotifications(ctx, server.Client(), now)
	}
	if rows, err := s.ListPendingNotifications(ctx, now.Add(time.Hour), 100); err != nil || len(rows) != 0 || calls.Load() != 1 {
		t.Fatal(len(rows), err, calls.Load())
	}
}
