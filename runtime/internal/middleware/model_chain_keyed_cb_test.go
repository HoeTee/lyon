package middleware_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestKeyedCircuitBreakerIsolatesProviders(t *testing.T) {
	now := time.Now()
	kcb := middleware.NewKeyedCircuitBreaker(3, 30*time.Second, nil)
	kcb.SetClock(func() time.Time { return now })

	handler := middleware.ChainModel(func(_ context.Context, req *seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		if req.Model == "deepseek/deepseek-chat" {
			return nil, errors.New("HTTP 503 upstream overloaded")
		}
		return &seams.ModelResp{Text: "healthy-" + req.Model}, nil
	}, kcb.Middleware())

	// Trip deepseek circuit with 3 failures.
	for i := 0; i < 3; i++ {
		if _, err := handler(context.Background(), &seams.ModelReq{Model: "deepseek/deepseek-chat"}, nil); err == nil {
			t.Fatalf("expected deepseek failure on call %d", i+1)
		}
	}
	if got := kcb.State("deepseek"); got != middleware.CircuitOpen {
		t.Fatalf("expected deepseek circuit OPEN, got %s", got)
	}
	// Next deepseek call must fail fast with ErrCircuitOpen.
	if _, err := handler(context.Background(), &seams.ModelReq{Model: "deepseek/deepseek-reasoner"}, nil); !errors.Is(err, middleware.ErrCircuitOpen) {
		t.Fatalf("expected ErrCircuitOpen for deepseek provider, got %v", err)
	}

	// OpenAI provider MUST remain CLOSED and serve traffic normally!
	if got := kcb.State("openai"); got != middleware.CircuitClosed {
		t.Fatalf("expected openai circuit CLOSED, got %s", got)
	}
	resp, err := handler(context.Background(), &seams.ModelReq{Model: "openai/gpt-4o"}, nil)
	if err != nil || resp.Text != "healthy-openai/gpt-4o" {
		t.Fatalf("expected healthy openai response while deepseek is open, resp=%+v err=%v", resp, err)
	}
}
