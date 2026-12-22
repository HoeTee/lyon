package middleware

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestToolKeyedCircuitBreakerIsolationAndRecovery(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	cb := NewToolKeyedCircuitBreaker(2, 10*time.Second, nil)
	cb.SetClock(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})

	var badCalls atomic.Int32
	handler := ChainTool(func(ctx context.Context, req *ToolReq) (*ToolResp, error) {
		key := ToolPluginKey(req)
		if key == "flaky" {
			n := badCalls.Add(1)
			if n <= 2 {
				return &ToolResp{IsError: true, ErrorCode: "MCP_CALL_ERROR", Output: "upstream 502"}, nil
			}
			return &ToolResp{Output: "recovered"}, nil
		}
		return &ToolResp{Output: "healthy"}, nil
	}, cb.Middleware())

	flakyReq := &ToolReq{ToolName: "plugin_invoke", ArgsJSON: json.RawMessage(`{"target":"flaky.do"}`)}
	healthyReq := &ToolReq{ToolName: "plugin_invoke", ArgsJSON: json.RawMessage(`{"target":"healthy.do"}`)}

	// Two consecutive failures trip "flaky" circuit breaker.
	for i := 0; i < 2; i++ {
		resp, err := handler(context.Background(), flakyReq)
		if err != nil || !resp.IsError || resp.ErrorCode != "MCP_CALL_ERROR" {
			t.Fatalf("attempt %d: unexpected resp=%+v err=%v", i, resp, err)
		}
	}
	if cb.State("flaky") != CircuitOpen {
		t.Fatalf("expected flaky circuit OPEN, got %s", cb.State("flaky"))
	}

	// Next call to flaky is fast-rejected with CIRCUIT_OPEN without hitting handler!
	resp, err := handler(context.Background(), flakyReq)
	if err != nil || !resp.IsError || resp.ErrorCode != "CIRCUIT_OPEN" {
		t.Fatalf("expected CIRCUIT_OPEN, got resp=%+v err=%v", resp, err)
	}
	if badCalls.Load() != 2 {
		t.Fatalf("handler must not be invoked while circuit is OPEN, calls=%d", badCalls.Load())
	}

	// Healthy plugin is completely unaffected!
	okResp, err := handler(context.Background(), healthyReq)
	if err != nil || okResp.IsError || okResp.Output != "healthy" {
		t.Fatalf("healthy plugin should remain unaffected, got resp=%+v err=%v", okResp, err)
	}

	// After cooldown, half-open probe succeeds and closes circuit.
	mu.Lock()
	now = now.Add(11 * time.Second)
	mu.Unlock()
	recResp, err := handler(context.Background(), flakyReq)
	if err != nil || recResp.IsError || recResp.Output != "recovered" {
		t.Fatalf("expected half-open recovery, got resp=%+v err=%v", recResp, err)
	}
	if cb.State("flaky") != CircuitClosed {
		t.Fatalf("expected flaky circuit CLOSED after recovery, got %s", cb.State("flaky"))
	}
}

func TestToolBulkheadPerKeyConcurrencyLimit(t *testing.T) {
	bh := NewToolBulkhead(2, nil)
	bh.SetFailFast(true)

	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	handler := ChainTool(func(ctx context.Context, req *ToolReq) (*ToolResp, error) {
		if ToolPluginKey(req) == "slow" {
			entered <- struct{}{}
			<-release
		}
		return &ToolResp{Output: "ok"}, nil
	}, bh.Middleware())

	slowReq := &ToolReq{ToolName: "mcp.slow.run"}
	fastReq := &ToolReq{ToolName: "mcp.fast.run"}

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = handler(context.Background(), slowReq)
		}()
	}
	<-entered
	<-entered

	// 3rd concurrent call on "slow" is rejected immediately by bulkhead!
	rej, err := handler(context.Background(), slowReq)
	if err != nil || !rej.IsError || rej.ErrorCode != "BULKHEAD_REJECTED" {
		t.Fatalf("expected BULKHEAD_REJECTED for 3rd concurrent slow call, got resp=%+v err=%v", rej, err)
	}

	// Distinct key "fast" still runs unblocked!
	fastResp, err := handler(context.Background(), fastReq)
	if err != nil || fastResp.IsError || fastResp.Output != "ok" {
		t.Fatalf("expected fast key unblocked, got resp=%+v err=%v", fastResp, err)
	}

	close(release)
	wg.Wait()
}
