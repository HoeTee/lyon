package redis

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestMemoryCacheRoutesAndToolCatalog(t *testing.T) {
	c := NewMemoryCache()
	ctx := context.Background()

	if _, err := c.GetRoute(ctx, "rt:ws:tunnel:ws1"); !errors.Is(err, seams.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if err := c.SetRoute(ctx, "rt:ws:tunnel:ws1", "cp-1:9091", 50*time.Millisecond); err != nil {
		t.Fatalf("SetRoute failed: %v", err)
	}
	got, err := c.GetRoute(ctx, "rt:ws:tunnel:ws1")
	if err != nil || got != "cp-1:9091" {
		t.Fatalf("GetRoute got %q err=%v", got, err)
	}
	if err := c.DeleteRoute(ctx, "rt:ws:tunnel:ws1"); err != nil {
		t.Fatalf("DeleteRoute failed: %v", err)
	}
	if _, err := c.GetRoute(ctx, "rt:ws:tunnel:ws1"); !errors.Is(err, seams.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}

	// TTL expiry
	_ = c.SetRoute(ctx, "rt:exp", "val", 20*time.Millisecond)
	time.Sleep(35 * time.Millisecond)
	if _, err := c.GetRoute(ctx, "rt:exp"); !errors.Is(err, seams.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after TTL expiry, got %v", err)
	}

	// Tool catalog
	if err := c.SetToolCatalog(ctx, "s1", []byte(`[{"name":"mcp.foo"}]`), time.Minute); err != nil {
		t.Fatalf("SetToolCatalog failed: %v", err)
	}
	cat, err := c.GetToolCatalog(ctx, "s1")
	if err != nil || string(cat) != `[{"name":"mcp.foo"}]` {
		t.Fatalf("unexpected tool catalog: %q err=%v", string(cat), err)
	}
}

func TestMemoryCachePubSub(t *testing.T) {
	c := NewMemoryCache()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gotCh := make(chan seams.CtrlEnvelope, 1)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- c.SubscribeBrainCtrl(ctx, "brain-1", func(env seams.CtrlEnvelope) {
			gotCh <- env
		})
	}()

	// Wait briefly for subscription to register
	time.Sleep(15 * time.Millisecond)
	want := seams.CtrlEnvelope{EventID: "ev1", Type: "CANCEL", ThreadID: "th1", ActiveSerial: 2}
	if err := c.PublishBrainCtrl(ctx, "brain-1", want); err != nil {
		t.Fatalf("PublishBrainCtrl failed: %v", err)
	}

	select {
	case got := <-gotCh:
		if got.EventID != want.EventID || got.Type != want.Type || got.ActiveSerial != want.ActiveSerial {
			t.Fatalf("unexpected envelope: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for pubsub message")
	}

	cancel()
	select {
	case err := <-doneCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("subscriber did not exit on cancel")
	}
}

func TestMemoryCacheDeltaStreamAndBlockingRead(t *testing.T) {
	c := NewMemoryCache()
	ctx := context.Background()

	id1, err := c.AppendDeltaStream(ctx, "th1", []byte(`{"delta":"a"}`))
	if err != nil {
		t.Fatalf("AppendDeltaStream 1 failed: %v", err)
	}
	id2, err := c.AppendDeltaStream(ctx, "th1", []byte(`{"delta":"b"}`))
	if err != nil {
		t.Fatalf("AppendDeltaStream 2 failed: %v", err)
	}

	entries, err := c.ReadDeltaStream(ctx, "th1", "0-0", 0)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d err=%v", len(entries), err)
	}
	if entries[0].ID != id1 || entries[1].ID != id2 || string(entries[1].Payload) != `{"delta":"b"}` {
		t.Fatalf("unexpected entries: %+v", entries)
	}

	// Blocking read waiting for id3
	go func() {
		time.Sleep(25 * time.Millisecond)
		_, _ = c.AppendDeltaStream(ctx, "th1", []byte(`{"delta":"c"}`))
	}()
	next, err := c.ReadDeltaStream(ctx, "th1", id2, 500*time.Millisecond)
	if err != nil || len(next) != 1 || string(next[0].Payload) != `{"delta":"c"}` {
		t.Fatalf("blocking read failed: entries=%+v err=%v", next, err)
	}
}

func TestMemoryCacheQuota(t *testing.T) {
	c := NewMemoryCache()
	ctx := context.Background()

	if err := c.CheckAndConsumeQuota(ctx, "rt:spend:u1:2026-12-18", 600, 1000); err != nil {
		t.Fatalf("first consume failed: %v", err)
	}
	if err := c.CheckAndConsumeQuota(ctx, "rt:spend:u1:2026-12-18", 400, 1000); err != nil {
		t.Fatalf("second consume failed: %v", err)
	}
	if err := c.CheckAndConsumeQuota(ctx, "rt:spend:u1:2026-12-18", 1, 1000); !errors.Is(err, seams.ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded, got %v", err)
	}
}
