package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientDualPlaneSSEReconnectAndResync(t *testing.T) {
	t.Run("Plane-1 session_feed reconnects with Last-Event-ID", func(t *testing.T) {
		var attempts atomic.Int32
		var seenLastIDs []string
		var mu sync.Mutex

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/sessions/s_01/events" {
				http.NotFound(w, r)
				return
			}
			mu.Lock()
			seenLastIDs = append(seenLastIDs, r.Header.Get("Last-Event-ID"))
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			n := attempts.Add(1)
			if n == 1 {
				_, _ = fmt.Fprint(w, "id: 42\nevent: session_feed\ndata: {\"feed_seq\":42,\"session_id\":\"s_01\",\"kind\":\"inbox.opened\",\"payload\":{\"item_id\":\"inb_1\",\"title\":\"approve git push\"}}\n\n")
				flusher.Flush()
				return // drop connection to force reconnect
			}
			_, _ = fmt.Fprint(w, "id: 43\nevent: session_feed\ndata: {\"feed_seq\":43,\"session_id\":\"s_01\",\"kind\":\"swarm.updated\",\"payload\":{\"job_id\":\"job_3\",\"running\":1,\"succeeded\":1,\"failed\":0}}\n\n")
			flusher.Flush()
		}))
		defer srv.Close()

		c := NewClient(Config{RuntimeURL: srv.URL, UserAPIKey: "tok_user"})
		c.ReconnectMinDelay = 5 * time.Millisecond
		c.ReconnectMaxDelay = 20 * time.Millisecond

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		var got []SessionFeedEvent
		err := c.StreamSessionEvents(ctx, "s_01", 0, func(evt SessionFeedEvent) error {
			got = append(got, evt)
			if len(got) == 2 {
				return ErrStopStream
			}
			return nil
		})
		if err != nil {
			t.Fatalf("StreamSessionEvents: %v", err)
		}
		if len(got) != 2 || got[0].FeedSeq != 42 || got[1].FeedSeq != 43 {
			t.Fatalf("unexpected events: %+v", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(seenLastIDs) < 2 || seenLastIDs[1] != "42" {
			t.Fatalf("expected reconnect with Last-Event-ID=42, got %v", seenLastIDs)
		}
	})

	t.Run("Plane-2 thread stream handles reconnect, deltas, >64KB payload, and resync", func(t *testing.T) {
		var attempts atomic.Int32
		var reconnectLastID string
		var mu sync.Mutex
		bigText := strings.Repeat("A", 80*1024) // >64KB to verify no bufio.Scanner truncation

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/threads/th_1/events" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			n := attempts.Add(1)
			if n == 1 {
				_, _ = fmt.Fprint(w, "id: 100\nevent: durable\ndata: {\"seq\":100,\"thread_id\":\"th_1\",\"turn_id\":\"tn_1\",\"kind\":\"tool.started\",\"payload\":{\"tool\":\"exec\"}}\n\n")
				flusher.Flush()
				return
			}
			mu.Lock()
			reconnectLastID = r.Header.Get("Last-Event-ID")
			mu.Unlock()
			deltaJSON, _ := json.Marshal(map[string]any{
				"turn_id": "tn_1",
				"kind":    "assistant.text.delta",
				"text":    bigText,
			})
			_, _ = fmt.Fprintf(w, "event: delta\ndata: %s\n\n", deltaJSON)
			_, _ = fmt.Fprint(w, "event: delta\ndata: {\"turn_id\":\"tn_1\",\"kind\":\"assistant.thinking.delta\",\"text\":\"reasoning...\"}\n\n")
			_, _ = fmt.Fprint(w, "event: delta\ndata: {\"turn_id\":\"tn_1\",\"kind\":\"turn.usage\",\"tokens_in\":3200,\"tokens_out\":480,\"cache_read_tokens\":2800}\n\n")
			_, _ = fmt.Fprint(w, "event: resync\ndata: {\"reason\":\"CURSOR_EXPIRED\",\"snapshot_url\":\"/v1/threads/th_1/snapshot\"}\n\n")
			_, _ = fmt.Fprint(w, "id: 101\nevent: durable\ndata: {\"seq\":101,\"thread_id\":\"th_1\",\"turn_id\":\"tn_1\",\"kind\":\"turn.succeeded\"}\n\n")
			flusher.Flush()
		}))
		defer srv.Close()

		c := NewClient(Config{RuntimeURL: srv.URL, UserAPIKey: "tok_user"})
		c.ReconnectMinDelay = 5 * time.Millisecond
		c.ReconnectMaxDelay = 20 * time.Millisecond

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		var frames []ThreadSSEFrame
		err := c.StreamThreadEvents(ctx, "th_1", 0, func(f ThreadSSEFrame) error {
			frames = append(frames, f)
			if f.EventType == "durable" && f.Durable != nil && f.Durable.Kind == "turn.succeeded" {
				return ErrStopStream
			}
			return nil
		})
		if err != nil {
			t.Fatalf("StreamThreadEvents: %v", err)
		}
		mu.Lock()
		gotLastID := reconnectLastID
		mu.Unlock()
		if gotLastID != "100" {
			t.Fatalf("reconnect Last-Event-ID = %q, want 100", gotLastID)
		}
		if len(frames) != 6 {
			t.Fatalf("expected 6 frames, got %d", len(frames))
		}
		if frames[1].Delta == nil || len(frames[1].Delta.Text) != len(bigText) {
			t.Fatalf("big text delta mismatch: got len %d, want %d", len(frames[1].Delta.Text), len(bigText))
		}
		if frames[3].Delta == nil || frames[3].Delta.CacheReadTokens != 2800 {
			t.Fatalf("usage delta mismatch: %+v", frames[3].Delta)
		}
		if frames[4].EventType != "resync" || frames[4].Resync == nil || frames[4].Resync.Reason != "CURSOR_EXPIRED" {
			t.Fatalf("resync frame mismatch: %+v", frames[4])
		}
	})
}

func TestNewUUIDv7Format(t *testing.T) {
	u1 := NewUUIDv7()
	u2 := NewUUIDv7()
	if len(u1) != 36 || u1[14] != '7' {
		t.Fatalf("invalid UUID v7: %q", u1)
	}
	if u1 == u2 {
		t.Fatalf("expected distinct UUID v7 values, got duplicate %q", u1)
	}
}
