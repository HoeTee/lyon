package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newMockPoolMCPServer(t *testing.T, onInit func(), failCallOnce *atomic.Bool) *httptest.Server {
	t.Helper()
	var sessSeq atomic.Int64
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch req.Method {
		case "initialize":
			if onInit != nil {
				onInit()
			}
			sid := fmt.Sprintf("sess-%d", sessSeq.Add(1))
			w.Header().Set("Mcp-Session-Id", sid)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"mock","version":"1.0"}}}`, string(req.ID))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			if failCallOnce != nil && failCallOnce.CompareAndSwap(true, false) {
				// Simulate expired session (HTTP 404) / dropped connection.
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("session not found"))
				return
			}
			sid := r.Header.Get("Mcp-Session-Id")
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"sid=%s"}]}}`, string(req.ID), sid)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"ping"}]}}`, string(req.ID))
		}
	}))
}

func TestPoolTenantIsolationSingleflightAndReconnect(t *testing.T) {
	ctx := context.Background()
	var initCount atomic.Int32
	var failOnce atomic.Bool
	srv := newMockPoolMCPServer(t, func() {
		time.Sleep(25 * time.Millisecond)
		initCount.Add(1)
	}, &failOnce)
	defer srv.Close()

	pool := NewPool(PoolConfig{IdleTTL: 15 * time.Minute, MaxSessions: 16})
	defer func() { _ = pool.Close() }()

	cfg := ServerConfig{
		EndpointURL:       srv.URL,
		Transport:         TransportStreamableHTTP,
		AllowPrivateHosts: true,
		Timeout:           5 * time.Second,
	}

	// 1. Singleflight: 6 concurrent calls for the same (userA, srv1, cfg) trigger ONLY 1 initialize!
	var wg sync.WaitGroup
	results := make([]string, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			out, isErr, err := pool.CallTool(ctx, "user-a", "srv-1", cfg, "ping", json.RawMessage(`{}`))
			if err != nil || isErr {
				t.Errorf("call %d failed: isErr=%v err=%v", idx, isErr, err)
				return
			}
			results[idx] = out
		}(i)
	}
	wg.Wait()
	if initCount.Load() != 1 {
		t.Fatalf("expected singleflight to initialize exactly once, got %d", initCount.Load())
	}
	for i := 1; i < len(results); i++ {
		if results[i] != results[0] || results[0] == "" {
			t.Fatalf("expected all user-a calls to reuse same session, got %v", results)
		}
	}

	// 2. Tenant isolation: user-b MUST get a separate session, NEVER user-a's!
	outB, isErr, err := pool.CallTool(ctx, "user-b", "srv-1", cfg, "ping", json.RawMessage(`{}`))
	if err != nil || isErr {
		t.Fatalf("user-b call failed: isErr=%v err=%v", isErr, err)
	}
	if outB == results[0] {
		t.Fatalf("tenant isolation violated: user-b reused user-a session %q", outB)
	}
	if initCount.Load() != 2 {
		t.Fatalf("expected 2 total initializations (user-a + user-b), got %d", initCount.Load())
	}

	// 3. Auto-reconnect on expired session (HTTP 404): retries once transparently and gets a new session ID!
	failOnce.Store(true)
	outReconnect, isErr, err := pool.CallTool(ctx, "user-a", "srv-1", cfg, "ping", json.RawMessage(`{}`))
	if err != nil || isErr {
		t.Fatalf("auto-reconnect call failed: isErr=%v err=%v", isErr, err)
	}
	if outReconnect == results[0] {
		t.Fatalf("expected new session after reconnect, still got %q", outReconnect)
	}
	if initCount.Load() != 3 {
		t.Fatalf("expected 3 total initializations after reconnect, got %d", initCount.Load())
	}
}

func TestPoolIdleTTLEvictionAndMaxCap(t *testing.T) {
	ctx := context.Background()
	srv := newMockPoolMCPServer(t, nil, nil)
	defer srv.Close()

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	pool := NewPool(PoolConfig{IdleTTL: 15 * time.Minute, MaxSessions: 2})
	pool.SetClock(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	defer func() { _ = pool.Close() }()

	cfg := ServerConfig{EndpointURL: srv.URL, Transport: TransportStreamableHTTP, AllowPrivateHosts: true}

	// Fill up to MaxSessions=2
	if _, _, err := pool.CallTool(ctx, "u1", "s1", cfg, "ping", nil); err != nil {
		t.Fatalf("u1: %v", err)
	}
	mu.Lock()
	now = now.Add(1 * time.Minute)
	mu.Unlock()
	if _, _, err := pool.CallTool(ctx, "u2", "s1", cfg, "ping", nil); err != nil {
		t.Fatalf("u2: %v", err)
	}
	if pool.ActiveSessions() != 2 {
		t.Fatalf("expected 2 active sessions, got %d", pool.ActiveSessions())
	}

	// Adding u3 evicts LRU u1 and stays capped at 2!
	mu.Lock()
	now = now.Add(1 * time.Minute)
	mu.Unlock()
	if _, _, err := pool.CallTool(ctx, "u3", "s1", cfg, "ping", nil); err != nil {
		t.Fatalf("u3: %v", err)
	}
	if pool.ActiveSessions() != 2 {
		t.Fatalf("expected max cap 2 maintained, got %d", pool.ActiveSessions())
	}

	// Advance clock by 20m -> ReapIdle evicts all idle sessions.
	mu.Lock()
	now = now.Add(20 * time.Minute)
	mu.Unlock()
	reaped := pool.ReapIdle()
	if reaped != 2 || pool.ActiveSessions() != 0 {
		t.Fatalf("expected 2 reaped and 0 active, got reaped=%d active=%d", reaped, pool.ActiveSessions())
	}
}
