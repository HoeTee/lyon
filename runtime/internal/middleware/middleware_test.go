package middleware_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// --- Test Doubles ---

type fakeCache struct {
	mu     sync.Mutex
	counts map[string]int64
}

func newFakeCache() *fakeCache {
	return &fakeCache{counts: make(map[string]int64)}
}

func (c *fakeCache) SetRoute(context.Context, string, string, time.Duration) error      { return nil }
func (c *fakeCache) GetRoute(context.Context, string) (string, error)                   { return "", nil }
func (c *fakeCache) PublishBrainCtrl(context.Context, string, seams.CtrlEnvelope) error { return nil }
func (c *fakeCache) SubscribeBrainCtrl(context.Context, string, func(seams.CtrlEnvelope)) error {
	return nil
}
func (c *fakeCache) AppendDeltaStream(context.Context, string, []byte) (string, error) {
	return "1-0", nil
}
func (c *fakeCache) CheckAndConsumeQuota(_ context.Context, scopeKey string, costMicros int64, limit int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur := c.counts[scopeKey]
	if costMicros == 0 {
		if cur >= limit {
			return seams.ErrQuotaExceeded
		}
		return nil
	}
	if cur+costMicros > limit {
		return seams.ErrQuotaExceeded
	}
	c.counts[scopeKey] = cur + costMicros
	return nil
}

type fakePolicy struct {
	decision seams.PolicyDecision
	err      error
}

func (p *fakePolicy) Evaluate(_ context.Context, _ seams.PolicyEvalReq) (seams.PolicyDecision, error) {
	return p.decision, p.err
}
func (p *fakePolicy) OpenInboxItem(context.Context, seams.InboxItemSpec) (string, error) {
	return "inbox_1", nil
}
func (p *fakePolicy) ResolveInboxItem(context.Context, seams.Principal, string, []byte) error {
	return nil
}

type fakeRepo struct {
	seams.Repository // embed interface for unused methods
	mu               sync.Mutex
	steps            map[string]seams.ToolStep
	artifacts        map[string]seams.Artifact
	createCount      int
	updateCount      int
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		steps:     make(map[string]seams.ToolStep),
		artifacts: make(map[string]seams.Artifact),
	}
}

func (r *fakeRepo) CreateToolStep(_ context.Context, _ *seams.LeaseGuard, step seams.ToolStep) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.createCount++
	r.steps[step.StepID] = step
	return nil
}

func (r *fakeRepo) GetToolStep(_ context.Context, stepID string) (*seams.ToolStep, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.steps[stepID]
	if !ok {
		return nil, seams.ErrNotFound
	}
	cp := s
	return &cp, nil
}

func (r *fakeRepo) UpdateToolStep(_ context.Context, _ *seams.LeaseGuard, step seams.ToolStep) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updateCount++
	r.steps[step.StepID] = step
	return nil
}

func (r *fakeRepo) CreateArtifact(_ context.Context, art seams.Artifact) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.artifacts[art.ArtifactID] = art
	return nil
}

type httpArtifactStore struct {
	server  *httptest.Server
	mu      sync.Mutex
	objects map[string][]byte
	lastKey string
}

func newHTTPArtifactStore(t *testing.T) *httpArtifactStore {
	t.Helper()
	store := &httpArtifactStore{
		objects: make(map[string][]byte),
	}
	store.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/")
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		store.mu.Lock()
		store.objects[key] = body
		store.lastKey = key
		store.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(store.server.Close)
	return store
}

func (s *httpArtifactStore) PresignPut(_ context.Context, _, key string, _ int64, _ time.Duration) (string, error) {
	return s.server.URL + "/" + key, nil
}
func (s *httpArtifactStore) PresignGet(_ context.Context, _, key string, _ time.Duration) (string, error) {
	return s.server.URL + "/" + key, nil
}
func (s *httpArtifactStore) DeletePrefix(context.Context, string, string) error { return nil }

// --- Model Chain Tests ---

func TestModelCircuitBreakerTransitions(t *testing.T) {
	cb := middleware.NewCircuitBreaker(2, 100*time.Millisecond)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cb.SetClock(func() time.Time { return now })

	if got := cb.State(); got != middleware.CircuitClosed {
		t.Fatalf("initial state = %s, want CLOSED", got)
	}

	var shouldFail atomic.Bool
	shouldFail.Store(true)
	var calls atomic.Int32

	handler := middleware.ChainModel(
		func(ctx context.Context, req *seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
			calls.Add(1)
			if shouldFail.Load() {
				return nil, errors.New("upstream 503")
			}
			return &seams.ModelResp{Text: "ok"}, nil
		},
		cb.Middleware(),
	)

	req := &seams.ModelReq{UserID: "u1", Model: "gpt-test"}

	// Failure 1 -> still CLOSED
	if _, err := handler(context.Background(), req, nil); err == nil {
		t.Fatalf("expected failure 1")
	}
	if got := cb.State(); got != middleware.CircuitClosed {
		t.Fatalf("after 1 failure state = %s, want CLOSED", got)
	}

	// Failure 2 -> hits threshold, trips to OPEN
	if _, err := handler(context.Background(), req, nil); err == nil {
		t.Fatalf("expected failure 2")
	}
	if got := cb.State(); got != middleware.CircuitOpen {
		t.Fatalf("after 2 failures state = %s, want OPEN", got)
	}

	// While OPEN before cooldown: fast-fails without calling underlying handler
	prevCalls := calls.Load()
	if _, err := handler(context.Background(), req, nil); !errors.Is(err, middleware.ErrCircuitOpen) {
		t.Fatalf("expected ErrCircuitOpen, got %v", err)
	}
	if calls.Load() != prevCalls {
		t.Fatalf("underlying handler should not be called while OPEN")
	}

	// Advance clock past cooldown -> HALF_OPEN
	now = now.Add(150 * time.Millisecond)
	if got := cb.State(); got != middleware.CircuitHalfOpen {
		t.Fatalf("after cooldown state = %s, want HALF_OPEN", got)
	}

	// Probe fails -> back to OPEN
	if _, err := handler(context.Background(), req, nil); err == nil || errors.Is(err, middleware.ErrCircuitOpen) {
		t.Fatalf("expected upstream error during failed HALF_OPEN probe, got %v", err)
	}
	if got := cb.State(); got != middleware.CircuitOpen {
		t.Fatalf("after failed probe state = %s, want OPEN", got)
	}

	// Advance clock past cooldown again -> HALF_OPEN, probe succeeds -> CLOSED
	now = now.Add(150 * time.Millisecond)
	if got := cb.State(); got != middleware.CircuitHalfOpen {
		t.Fatalf("after second cooldown state = %s, want HALF_OPEN", got)
	}
	shouldFail.Store(false)
	resp, err := handler(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("expected successful HALF_OPEN probe, got %v", err)
	}
	if resp.Text != "ok" {
		t.Fatalf("resp.Text = %q, want ok", resp.Text)
	}
	if got := cb.State(); got != middleware.CircuitClosed {
		t.Fatalf("after successful probe state = %s, want CLOSED", got)
	}
}

func TestPrefixCacheGuardCatchesDrift(t *testing.T) {
	fixedNames := []string{"fs_read", "fs_write", "exec"}
	baseTools := []seams.ModelToolDef{
		{Name: "fs_read", Description: "read file", Parameters: json.RawMessage(`{"type":"object"}`)},
		{Name: "fs_write", Description: "write file", Parameters: json.RawMessage(`{"type":"object"}`)},
		{Name: "exec", Description: "run command", Parameters: json.RawMessage(`{"type":"object"}`)},
	}

	handler := middleware.ChainModel(
		func(ctx context.Context, req *seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
			return &seams.ModelResp{Text: "ok"}, nil
		},
		middleware.PrefixCacheGuard(fixedNames),
	)

	// Turn 1: exact fixed tools -> OK
	if _, err := handler(context.Background(), &seams.ModelReq{Tools: baseTools}, nil); err != nil {
		t.Fatalf("turn 1 failed: %v", err)
	}
	// Turn 2: byte-identical -> OK
	if _, err := handler(context.Background(), &seams.ModelReq{Tools: baseTools}, nil); err != nil {
		t.Fatalf("turn 2 failed: %v", err)
	}

	subset := []seams.ModelToolDef{baseTools[0], baseTools[2]}
	modified := subset[0]
	modified.Parameters = json.RawMessage(`{"type":"string"}`)
	if _, err := handler(t.Context(), &seams.ModelReq{Tools: []seams.ModelToolDef{modified, subset[1]}}, nil); !errors.Is(err, middleware.ErrPrefixCacheDrift) {
		t.Fatalf("first use of a new subset accepted schema drift: %v", err)
	}
	for _, tools := range [][]seams.ModelToolDef{subset, baseTools[1:], baseTools, subset, nil} {
		if _, err := handler(t.Context(), &seams.ModelReq{Tools: tools}, nil); err != nil {
			t.Fatalf("valid tool subset: %v", err)
		}
	}
	subset[0].Parameters = json.RawMessage(`{"type":"string"}`)
	for _, invalid := range [][]seams.ModelToolDef{subset, {baseTools[0], baseTools[0]}, {{Name: "unknown"}}} {
		if _, err := handler(t.Context(), &seams.ModelReq{Tools: invalid}, nil); !errors.Is(err, middleware.ErrPrefixCacheDrift) {
			t.Fatalf("accepted invalid subset: %v", err)
		}
	}

	// Turn 3: dynamic tool injected -> REJECTED
	injected := append(append([]seams.ModelToolDef{}, baseTools...), seams.ModelToolDef{Name: "mcp_extra"})
	if _, err := handler(context.Background(), &seams.ModelReq{Tools: injected}, nil); !errors.Is(err, middleware.ErrPrefixCacheDrift) {
		t.Fatalf("expected ErrPrefixCacheDrift for dynamic injection, got %v", err)
	}

	// Turn 4: order swapped -> REJECTED
	swapped := []seams.ModelToolDef{baseTools[1], baseTools[0], baseTools[2]}
	if _, err := handler(context.Background(), &seams.ModelReq{Tools: swapped}, nil); !errors.Is(err, middleware.ErrPrefixCacheDrift) {
		t.Fatalf("expected ErrPrefixCacheDrift for swapped order, got %v", err)
	}

	// Turn 5: description mutated across turns -> REJECTED (breaks KV cache)
	mutated := []seams.ModelToolDef{
		{Name: "fs_read", Description: "read file v2 CHANGED", Parameters: json.RawMessage(`{"type":"object"}`)},
		baseTools[1],
		baseTools[2],
	}
	if _, err := handler(context.Background(), &seams.ModelReq{Tools: mutated}, nil); !errors.Is(err, middleware.ErrPrefixCacheDrift) {
		t.Fatalf("expected ErrPrefixCacheDrift for mutated tool definition, got %v", err)
	}
}

func TestRateLimitAndSpendCapAndOtel(t *testing.T) {
	cache := newFakeCache()
	var events []middleware.ModelOtelEvent

	handler := middleware.ChainModel(
		func(ctx context.Context, req *seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
			return &seams.ModelResp{Text: "hi", TokensIn: 10, TokensOut: 5, CostMicros: 600}, nil
		},
		middleware.ModelOtelMiddleware(nil, func(_ context.Context, evt middleware.ModelOtelEvent) {
			events = append(events, evt)
		}),
		middleware.RateLimitAndSpendCap(cache, 2, 1000),
	)

	req := &seams.ModelReq{UserID: "u1", BotID: "b1", ThreadID: "t1", Model: "m1"}

	// Call 1: 1/2 RPM, 600/1000 micros -> OK
	if _, err := handler(context.Background(), req, nil); err != nil {
		t.Fatalf("call 1 unexpected err: %v", err)
	}
	// Call 2: 2/2 RPM, 1200/1000 micros -> ErrQuotaExceeded on spend cap
	if _, err := handler(context.Background(), req, nil); !errors.Is(err, seams.ErrQuotaExceeded) {
		t.Fatalf("call 2 expected ErrQuotaExceeded, got %v", err)
	}
	// Call 3: 3/2 RPM -> ErrQuotaExceeded on RPM before reaching next
	if _, err := handler(context.Background(), req, nil); !errors.Is(err, seams.ErrQuotaExceeded) {
		t.Fatalf("call 3 expected ErrQuotaExceeded, got %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 otel events, got %d", len(events))
	}
	if events[0].TokensIn != 10 || events[0].CostMicros != 600 {
		t.Fatalf("unexpected otel event[0]: %+v", events[0])
	}
}

// --- Tool Chain Tests ---

func TestPolicyAndHitlFailClosedAndPark(t *testing.T) {
	t.Run("SWARM_WORKER ASK fails closed without opening inbox", func(t *testing.T) {
		var parkCalled, nextCalled bool
		h := middleware.ChainTool(
			func(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
				nextCalled = true
				return &middleware.ToolResp{Output: "ran"}, nil
			},
			middleware.PolicyAndHitl(&fakePolicy{decision: seams.PolicyAsk}, func(context.Context, *middleware.ToolReq, seams.PolicyDecision) error {
				parkCalled = true
				return nil
			}),
		)

		resp, err := h(context.Background(), &middleware.ToolReq{
			ThreadKind: "SWARM_WORKER",
			ToolName:   "exec",
		})
		if err != nil {
			t.Fatalf("expected nil error for fail-closed ToolResp, got %v", err)
		}
		if parkCalled {
			t.Fatalf("onPark MUST NOT be called for SWARM_WORKER")
		}
		if nextCalled {
			t.Fatalf("next MUST NOT be called when blocked")
		}
		if !resp.IsError || resp.ErrorCode != "POLICY_REQUIRES_USER_APPROVAL" {
			t.Fatalf("unexpected resp: %+v", resp)
		}
		if !strings.Contains(resp.Output, "POLICY_REQUIRES_USER_APPROVAL") {
			t.Fatalf("unexpected output: %q", resp.Output)
		}
	})

	t.Run("BOT_MAIN ASK calls onPark and returns seams.ErrParked", func(t *testing.T) {
		var parkCalled, nextCalled bool
		h := middleware.ChainTool(
			func(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
				nextCalled = true
				return &middleware.ToolResp{Output: "ran"}, nil
			},
			middleware.PolicyAndHitl(&fakePolicy{decision: seams.PolicyAsk}, func(_ context.Context, req *middleware.ToolReq, dec seams.PolicyDecision) error {
				parkCalled = true
				if dec != seams.PolicyAsk || req.ToolName != "exec" {
					t.Errorf("unexpected onPark args: dec=%s tool=%s", dec, req.ToolName)
				}
				return nil
			}),
		)

		_, err := h(context.Background(), &middleware.ToolReq{
			ThreadKind: "BOT_MAIN",
			ToolName:   "exec",
		})
		if !errors.Is(err, seams.ErrParked) {
			t.Fatalf("expected seams.ErrParked, got %v", err)
		}
		if !parkCalled {
			t.Fatalf("expected onPark to be called for BOT_MAIN")
		}
		if nextCalled {
			t.Fatalf("next MUST NOT be called when parked")
		}
	})

	t.Run("DENY returns POLICY_DENIED", func(t *testing.T) {
		h := middleware.ChainTool(
			func(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
				t.Fatalf("next should not be invoked on DENY")
				return nil, nil
			},
			middleware.PolicyAndHitl(&fakePolicy{decision: seams.PolicyDeny}, nil),
		)
		resp, err := h(context.Background(), &middleware.ToolReq{ThreadKind: "BOT_MAIN", ToolName: "exec"})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !resp.IsError || resp.ErrorCode != "POLICY_DENIED" {
			t.Fatalf("unexpected resp: %+v", resp)
		}
	})
}

func TestJsonSchemaValidate(t *testing.T) {
	schemas := map[string]middleware.RequiredFields{
		"fs_write": {Required: []string{"path", "content"}},
	}
	h := middleware.ChainTool(
		func(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
			return &middleware.ToolResp{Output: "ok"}, nil
		},
		middleware.JsonSchemaValidate(schemas),
	)

	// Invalid JSON
	resp, err := h(context.Background(), &middleware.ToolReq{ToolName: "fs_write", ArgsJSON: json.RawMessage(`{bad`)})
	if err != nil || !resp.IsError || resp.ErrorCode != "INVALID_ARGS" {
		t.Fatalf("expected INVALID_ARGS for malformed json, got resp=%+v err=%v", resp, err)
	}

	// Missing required field
	resp, err = h(context.Background(), &middleware.ToolReq{ToolName: "fs_write", ArgsJSON: json.RawMessage(`{"path":"a.txt"}`)})
	if err != nil || !resp.IsError || resp.ErrorCode != "INVALID_ARGS" {
		t.Fatalf("expected INVALID_ARGS for missing field, got resp=%+v err=%v", resp, err)
	}

	// Valid
	resp, err = h(context.Background(), &middleware.ToolReq{ToolName: "fs_write", ArgsJSON: json.RawMessage(`{"path":"a.txt","content":"hello"}`)})
	if err != nil || resp.IsError || resp.Output != "ok" {
		t.Fatalf("expected valid call to pass, got resp=%+v err=%v", resp, err)
	}
}

func TestToolErrorRedaction(t *testing.T) {
	repo := newFakeRepo()
	cause := errors.New("password=secret123\x00")
	h := middleware.ChainTool(func(context.Context, *middleware.ToolReq) (*middleware.ToolResp, error) {
		return nil, errors.Join(cause, middleware.ErrStepOutcomeUnknown)
	}, middleware.EffectSandwich(repo), middleware.SecretRedaction())
	_, err := h(t.Context(), &middleware.ToolReq{StepID: "failed", ToolName: "write", ArgsJSON: json.RawMessage(`{}`)})
	step, readErr := repo.GetToolStep(t.Context(), "failed")
	if readErr != nil || step.Status != "UNKNOWN" || !errors.Is(err, cause) || !errors.Is(err, middleware.ErrStepOutcomeUnknown) {
		t.Fatal("lost error identity or unknown outcome")
	}
	if step.ResultSummary != err.Error() || strings.Contains(err.Error(), "secret123") || strings.ContainsRune(err.Error(), 0) || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatal("unsafe tool error")
	}
}

func TestMalformedMirroredToolData(t *testing.T) {
	h := middleware.SecretRedaction()(func(context.Context, *middleware.ToolReq) (*middleware.ToolResp, error) {
		const raw = `{"cookie":"private"`
		return &middleware.ToolResp{Data: []byte(raw), Output: raw}, nil
	})
	resp, err := h(t.Context(), &middleware.ToolReq{})
	if err != nil || len(resp.Data) != 0 || resp.Output != "[REDACTED]" {
		t.Fatal("malformed data exposed")
	}
}

func TestWebSearchRedactionBeforeStepUpdate(t *testing.T) {
	token := strings.Repeat("aBcDeFgHiJkLmNoPqRsTuVwXyZ012345", 2)
	raw, err := json.Marshal([]map[string]string{{"url": "https://example.org/?q=weather&key=" + token, "snippet": "北\x00京"}})
	if err != nil || !strings.Contains(string(raw), `\u0026`) {
		t.Fatal("bad fixture")
	}
	for _, malformed := range []bool{false, true} {
		repo := newFakeRepo()
		h := middleware.ChainTool(func(context.Context, *middleware.ToolReq) (*middleware.ToolResp, error) {
			if malformed {
				return &middleware.ToolResp{Output: "weather\x00 " + token, Data: []byte("invalid " + token)}, nil
			}
			return &middleware.ToolResp{Output: string(raw), Data: raw}, nil
		}, middleware.EffectSandwich(repo), middleware.SecretRedaction())
		req := &middleware.ToolReq{StepID: "weather", ToolName: "web_search", ArgsJSON: json.RawMessage(`{}`)}
		resp, err := h(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		step, err := repo.GetToolStep(t.Context(), req.StepID)
		if err != nil || repo.updateCount != 1 || step.Status != "COMPLETED" || step.ResultSummary != resp.Output || string(step.ResultJSON) != string(resp.Data) {
			t.Fatal("missing completed step update")
		}
		if strings.Contains(step.ResultSummary, token) || strings.ContainsRune(step.ResultSummary, 0) || !strings.Contains(step.ResultSummary, "[REDACTED]") {
			t.Fatal("unsafe summary")
		}
		if malformed {
			if len(step.ResultJSON) != 0 || !strings.Contains(resp.Output, "weather") {
				t.Fatal("invalid data retained or output lost")
			}
			continue
		}
		var hits []map[string]string
		if !json.Valid(step.ResultJSON) || json.Unmarshal(step.ResultJSON, &hits) != nil || len(hits) != 1 || hits[0]["snippet"] != "北京" || hits[0]["url"] != "https://example.org/?q=weather&[REDACTED]" || string(step.ResultJSON) != step.ResultSummary {
			t.Fatal("unsafe or corrupted search JSON")
		}
	}
}

func TestEffectSandwichCachingAndUnknown(t *testing.T) {
	repo := newFakeRepo()
	var execCount int

	h := middleware.ChainTool(
		func(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
			execCount++
			if req.ToolName == "flaky_write" {
				return nil, seams.ErrWorkspaceOffline
			}
			return &middleware.ToolResp{Output: "computed-result", Data: json.RawMessage(`{"n":42}`)}, nil
		},
		middleware.EffectSandwich(repo),
	)

	req1 := &middleware.ToolReq{
		UserID:   "u1",
		ThreadID: "th1",
		TurnID:   "tn1",
		RunID:    "run1",
		StepID:   "step_1",
		ToolName: "fs_read",
		ArgsJSON: json.RawMessage(`{"b":2,"a":1}`),
	}

	resp1, err := h(context.Background(), req1)
	if err != nil {
		t.Fatalf("first call err: %v", err)
	}
	if resp1.Output != "computed-result" || execCount != 1 {
		t.Fatalf("unexpected first result: resp=%+v execCount=%d", resp1, execCount)
	}

	// Replay same StepID with semantically identical (differently ordered) JSON -> cache hit, ZERO re-execution!
	req1Replay := *req1
	req1Replay.ArgsJSON = json.RawMessage(`{ "a": 1, "b": 2 }`)
	resp2, err := h(context.Background(), &req1Replay)
	if err != nil {
		t.Fatalf("replay err: %v", err)
	}
	if resp2.Output != "computed-result" || execCount != 1 {
		t.Fatalf("expected cached replay without re-exec: resp=%+v execCount=%d", resp2, execCount)
	}

	// Non-idempotent step losing workspace connectivity -> UNKNOWN
	reqUnknown := &middleware.ToolReq{
		UserID:     "u1",
		ThreadID:   "th1",
		TurnID:     "tn1",
		RunID:      "run1",
		StepID:     "step_unknown",
		ToolName:   "flaky_write",
		Idempotent: false,
		ArgsJSON:   json.RawMessage(`{"path":"x.txt"}`),
	}
	if _, err := h(context.Background(), reqUnknown); !errors.Is(err, seams.ErrWorkspaceOffline) {
		t.Fatalf("expected ErrWorkspaceOffline, got %v", err)
	}
	stored, err := repo.GetToolStep(context.Background(), "step_unknown")
	if err != nil {
		t.Fatalf("get step_unknown: %v", err)
	}
	if stored.Status != "UNKNOWN" {
		t.Fatalf("expected UNKNOWN status, got %s", stored.Status)
	}
}

func TestEffectSandwichPreDispatchOfflineVsInFlightUnknown(t *testing.T) {
	repo := newFakeRepo()

	h := middleware.ChainTool(
		func(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
			switch req.ToolName {
			case "pre_dispatch_err":
				return nil, seams.ErrWorkspaceOfflinePreDispatch
			case "pre_dispatch_resp":
				return &middleware.ToolResp{
					IsError:   true,
					ErrorCode: "WORKSPACE_OFFLINE",
					Output:    "workspace offline (not dispatched)",
				}, nil
			case "in_flight_unknown":
				return nil, middleware.ErrStepOutcomeUnknown
			case "in_flight_timeout":
				return nil, context.DeadlineExceeded
			default:
				return &middleware.ToolResp{Output: "ok"}, nil
			}
		},
		middleware.EffectSandwich(repo),
	)

	// (a) Pre-dispatch offline error on non-idempotent step -> FAILED (NOT UNKNOWN)
	if _, err := h(context.Background(), &middleware.ToolReq{
		UserID: "u1", ThreadID: "th1", TurnID: "tn1", RunID: "run1",
		StepID: "st_pre_err", ToolName: "pre_dispatch_err", Idempotent: false,
	}); !errors.Is(err, seams.ErrWorkspaceOfflinePreDispatch) {
		t.Fatalf("expected ErrWorkspaceOfflinePreDispatch, got %v", err)
	}
	if st, _ := repo.GetToolStep(context.Background(), "st_pre_err"); st.Status != "FAILED" {
		t.Fatalf("expected FAILED for pre-dispatch offline error, got %s", st.Status)
	}

	// (b) Pre-dispatch offline deterministic ToolResp -> FAILED (NOT UNKNOWN)
	resp, err := h(context.Background(), &middleware.ToolReq{
		UserID: "u1", ThreadID: "th1", TurnID: "tn1", RunID: "run1",
		StepID: "st_pre_resp", ToolName: "pre_dispatch_resp", Idempotent: false,
	})
	if err != nil || !resp.IsError || resp.ErrorCode != "WORKSPACE_OFFLINE" {
		t.Fatalf("unexpected pre_dispatch_resp: resp=%+v err=%v", resp, err)
	}
	if st, _ := repo.GetToolStep(context.Background(), "st_pre_resp"); st.Status != "FAILED" {
		t.Fatalf("expected FAILED for deterministic offline resp, got %s", st.Status)
	}

	// (c) In-flight ErrStepOutcomeUnknown on non-idempotent step -> STILL UNKNOWN
	if _, err := h(context.Background(), &middleware.ToolReq{
		UserID: "u1", ThreadID: "th1", TurnID: "tn1", RunID: "run1",
		StepID: "st_inflight_unk", ToolName: "in_flight_unknown", Idempotent: false,
	}); !errors.Is(err, middleware.ErrStepOutcomeUnknown) {
		t.Fatalf("expected ErrStepOutcomeUnknown, got %v", err)
	}
	if st, _ := repo.GetToolStep(context.Background(), "st_inflight_unk"); st.Status != "UNKNOWN" {
		t.Fatalf("expected UNKNOWN for ErrStepOutcomeUnknown, got %s", st.Status)
	}

	// (d) In-flight DeadlineExceeded on non-idempotent step -> STILL UNKNOWN
	if _, err := h(context.Background(), &middleware.ToolReq{
		UserID: "u1", ThreadID: "th1", TurnID: "tn1", RunID: "run1",
		StepID: "st_inflight_timeout", ToolName: "in_flight_timeout", Idempotent: false,
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if st, _ := repo.GetToolStep(context.Background(), "st_inflight_timeout"); st.Status != "UNKNOWN" {
		t.Fatalf("expected UNKNOWN for DeadlineExceeded, got %s", st.Status)
	}
}

func TestSecretRedactionAndSpillPolicy(t *testing.T) {
	repo := newFakeRepo()
	artStore := newHTTPArtifactStore(t)

	secret := "sk-proj-ABCDEFGHIJKLMNOPQRSTUVWX123456"
	hugeBody := "HEADER_START\nAuthorization: Bearer super_secret_token_9999\n" +
		"leaked key: " + secret + "\n" +
		strings.Repeat("normal build output log line 0123456789abcdef\n", 2000) +
		"tail secret: " + secret + "\nFOOTER_END"
	if len(hugeBody) <= middleware.DefaultMaxInlineBytes {
		t.Fatalf("test fixture must exceed 64 KiB, got %d", len(hugeBody))
	}

	// Onion order: SpillPolicy outer -> SecretRedaction inner -> final
	// Response flows: final -> SecretRedaction -> SpillPolicy
	h := middleware.ChainTool(
		func(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
			return &middleware.ToolResp{
				Output: hugeBody,
				Data:   json.RawMessage(`{"token":"` + secret + `"}`),
			}, nil
		},
		middleware.SpillPolicy(repo, artStore, middleware.DefaultMaxInlineBytes),
		middleware.SecretRedaction(),
	)

	req := &middleware.ToolReq{
		UserID:      "u42",
		WorkspaceID: "ws9",
		SessionID:   "sess1",
		StepID:      "st_big_01",
		ToolName:    "exec",
	}

	resp, err := h(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resp.Truncated {
		t.Fatalf("expected resp.Truncated = true")
	}
	if resp.ArtifactID == "" {
		t.Fatalf("expected non-empty resp.ArtifactID")
	}
	if len(resp.Output) > middleware.DefaultMaxInlineBytes {
		t.Fatalf("preview exceeded maxInlineBytes: len=%d", len(resp.Output))
	}
	if !strings.Contains(resp.Output, "[spilled to artifact_id="+resp.ArtifactID) {
		t.Fatalf("preview missing spill marker: %q", resp.Output)
	}
	if !strings.Contains(resp.Output, "HEADER_START") || !strings.Contains(resp.Output, "FOOTER_END") {
		t.Fatalf("preview missing head/tail content: %q", resp.Output)
	}
	if strings.Contains(resp.Output, secret) || strings.Contains(string(resp.Data), secret) {
		t.Fatalf("secret leaked in response output or data")
	}

	wantKey := "users/u42/workspaces/ws9/spill/st_big_01.log"
	artStore.mu.Lock()
	uploaded, ok := artStore.objects[wantKey]
	artStore.mu.Unlock()
	if !ok {
		t.Fatalf("expected artifact uploaded at key %q, lastKey=%q", wantKey, artStore.lastKey)
	}
	if strings.Contains(string(uploaded), secret) || strings.Contains(string(uploaded), "super_secret_token_9999") {
		t.Fatalf("secret leaked into spilled artifact!")
	}
	if !strings.Contains(string(uploaded), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] marker in spilled artifact")
	}

	repo.mu.Lock()
	artRow, hasRow := repo.artifacts[resp.ArtifactID]
	repo.mu.Unlock()
	if !hasRow {
		t.Fatalf("expected artifact row recorded in repo")
	}
	if artRow.OSSKey != wantKey || artRow.Kind != "SPILL_LOG" || artRow.SizeBytes != int64(len(uploaded)) {
		t.Fatalf("unexpected artifact row: %+v", artRow)
	}
}

func TestSpillPolicyPreview12KiBHead4KiBTailAndHint(t *testing.T) {
	// Build a >70 KiB multi-line payload with distinct markers at ~10 KiB (inside 12 KiB head)
	// and ~3 KiB from end (inside 4 KiB tail) plus a middle section that should be omitted.
	var sb strings.Builder
	for i := 1; i <= 1500; i++ {
		fmt.Fprintf(&sb, "line-%04d: %s\n", i, strings.Repeat("x", 45))
	}
	payload := sb.String()
	if len(payload) <= middleware.DefaultMaxInlineBytes {
		t.Fatalf("fixture must exceed DefaultMaxInlineBytes, got %d", len(payload))
	}
	// Each line is 57 bytes:
	//   line-0180 starts around byte 10,203 (inside 12288-byte head, beyond old 2048-byte head!)
	//   line-0750 is in the middle (~byte 42,700, must be omitted)
	//   line-1445 starts ~3,192 bytes before end (inside 4096-byte tail, beyond old 2048-byte tail!)

	t.Run("default 64 KiB cap yields 12 KiB head + 4 KiB tail with total_lines and artifact_read hint", func(t *testing.T) {
		repo := newFakeRepo()
		artStore := newHTTPArtifactStore(t)

		h := middleware.ChainTool(
			func(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
				return &middleware.ToolResp{Output: payload}, nil
			},
			middleware.SpillPolicy(repo, artStore, middleware.DefaultMaxInlineBytes),
		)

		resp, err := h(context.Background(), &middleware.ToolReq{
			UserID:      "u1",
			WorkspaceID: "ws1",
			StepID:      "st_12_4",
			ToolName:    "exec",
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !resp.Truncated || resp.ArtifactID == "" {
			t.Fatalf("expected spilled response, got truncated=%v art=%q", resp.Truncated, resp.ArtifactID)
		}
		if len(resp.Output) > middleware.DefaultMaxInlineBytes {
			t.Fatalf("preview exceeded DefaultMaxInlineBytes: %d", len(resp.Output))
		}

		wantMarkerPrefix := fmt.Sprintf("[spilled to artifact_id=%s total_bytes=%d total_lines=%d.", resp.ArtifactID, len(payload), 1500)
		wantHint := fmt.Sprintf(`Use artifact_read(artifact_id=%q, offset_line=..., limit_lines=...) or query="..." to inspect spilled content.`, resp.ArtifactID)
		if !strings.Contains(resp.Output, wantMarkerPrefix) {
			t.Fatalf("missing total_bytes/total_lines marker %q in:\n%s", wantMarkerPrefix, resp.Output)
		}
		if !strings.Contains(resp.Output, wantHint) {
			t.Fatalf("missing artifact_read hint %q in:\n%s", wantHint, resp.Output)
		}

		// Verify 12 KiB head & 4 KiB tail boundaries.
		if !strings.Contains(resp.Output, "line-0001:") || !strings.Contains(resp.Output, "line-0180:") {
			t.Fatalf("expected 12 KiB head preview to retain line-0001 and line-0180")
		}
		if strings.Contains(resp.Output, "line-0750:") {
			t.Fatalf("expected middle line-0750 to be omitted from spill preview")
		}
		if !strings.Contains(resp.Output, "line-1445:") || !strings.Contains(resp.Output, "line-1500:") {
			t.Fatalf("expected 4 KiB tail preview to retain line-1445 and line-1500")
		}

		// Split on marker to verify exact head (~12 KiB) and tail (~4 KiB) byte lengths.
		idx := strings.Index(resp.Output, "\n... [spilled to artifact_id=")
		endIdx := strings.Index(resp.Output, "] ...\n")
		if idx < 0 || endIdx < 0 {
			t.Fatalf("could not locate spill marker boundaries")
		}
		headPart := resp.Output[:idx]
		tailPart := resp.Output[endIdx+len("] ...\n"):]
		if len(headPart) != middleware.DefaultSpillPreviewHeadBytes {
			t.Errorf("head preview len = %d, want %d", len(headPart), middleware.DefaultSpillPreviewHeadBytes)
		}
		if len(tailPart) != middleware.DefaultSpillPreviewTailBytes {
			t.Errorf("tail preview len = %d, want %d", len(tailPart), middleware.DefaultSpillPreviewTailBytes)
		}
	})

	t.Run("custom smaller maxInlineBytes is strictly respected", func(t *testing.T) {
		const smallCap = 2048
		repo := newFakeRepo()
		artStore := newHTTPArtifactStore(t)

		h := middleware.ChainTool(
			func(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
				return &middleware.ToolResp{Output: payload}, nil
			},
			middleware.SpillPolicy(repo, artStore, smallCap),
		)

		resp, err := h(context.Background(), &middleware.ToolReq{
			UserID:      "u1",
			WorkspaceID: "ws1",
			StepID:      "st_small_cap",
			ToolName:    "exec",
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !resp.Truncated {
			t.Fatalf("expected Truncated=true")
		}
		if len(resp.Output) > smallCap {
			t.Fatalf("preview exceeded custom smallCap=%d: got %d", smallCap, len(resp.Output))
		}
		if !strings.Contains(resp.Output, "line-0001:") || !strings.Contains(resp.Output, "line-1500:") {
			t.Fatalf("expected smallCap preview to keep both head start and tail end")
		}
		if !strings.Contains(resp.Output, "Use artifact_read(artifact_id=") {
			t.Fatalf("expected smallCap preview to include artifact_read hint")
		}
	})
}

func TestFileMutationQueueSerializationAndParallelism(t *testing.T) {
	q := middleware.NewFileMutationQueue()

	t.Run("same canonical path serializes strictly", func(t *testing.T) {
		var active atomic.Int32
		var maxActive atomic.Int32

		h := middleware.ChainTool(
			func(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
				cur := active.Add(1)
				for {
					prev := maxActive.Load()
					if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(40 * time.Millisecond)
				active.Add(-1)
				return &middleware.ToolResp{Output: "ok"}, nil
			},
			q.Middleware(),
		)

		var wg sync.WaitGroup
		paths := []string{"src/main.go", "./src/../src/main.go", "src/./main.go"}
		for _, p := range paths {
			wg.Add(1)
			go func(path string) {
				defer wg.Done()
				_, err := h(context.Background(), &middleware.ToolReq{
					WorkspaceID: "ws1",
					ToolName:    "fs_write",
					ArgsJSON:    json.RawMessage(`{"path":"` + path + `"}`),
				})
				if err != nil {
					t.Errorf("unexpected err: %v", err)
				}
			}(p)
		}
		wg.Wait()

		if maxActive.Load() != 1 {
			t.Fatalf("expected maxActive=1 for same canonical path, got %d", maxActive.Load())
		}
	})

	t.Run("git_meta virtual lock serializes git operations", func(t *testing.T) {
		var active atomic.Int32
		var maxActive atomic.Int32

		h := middleware.ChainTool(
			func(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
				cur := active.Add(1)
				for {
					prev := maxActive.Load()
					if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(40 * time.Millisecond)
				active.Add(-1)
				return &middleware.ToolResp{Output: "ok"}, nil
			},
			q.Middleware(),
		)

		reqs := []*middleware.ToolReq{
			{WorkspaceID: "ws1", ToolName: "exec", ArgsJSON: json.RawMessage(`{"command":"git worktree add wt1"}`)},
			{WorkspaceID: "ws1", ToolName: "fs_write", ArgsJSON: json.RawMessage(`{"path":".git/config"}`)},
			{WorkspaceID: "ws1", ToolName: "git_commit", ArgsJSON: json.RawMessage(`{}`)},
		}

		var wg sync.WaitGroup
		for _, req := range reqs {
			wg.Add(1)
			go func(r *middleware.ToolReq) {
				defer wg.Done()
				if _, err := h(context.Background(), r); err != nil {
					t.Errorf("unexpected err: %v", err)
				}
			}(req)
		}
		wg.Wait()

		if maxActive.Load() != 1 {
			t.Fatalf("expected maxActive=1 for __git_meta__ ops, got %d", maxActive.Load())
		}
	})

	t.Run("distinct paths run concurrently", func(t *testing.T) {
		// Use a 2-party rendezvous barrier: if paths serialized, this would time out!
		arrived := make(chan struct{}, 2)
		release := make(chan struct{})

		h := middleware.ChainTool(
			func(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
				arrived <- struct{}{}
				select {
				case <-release:
					return &middleware.ToolResp{Output: "ok"}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
			q.Middleware(),
		)

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		var wg sync.WaitGroup
		for _, p := range []string{"dir/a.go", "dir/b.go"} {
			wg.Add(1)
			go func(path string) {
				defer wg.Done()
				if _, err := h(ctx, &middleware.ToolReq{
					WorkspaceID: "ws1",
					ToolName:    "fs_write",
					ArgsJSON:    json.RawMessage(`{"path":"` + path + `"}`),
				}); err != nil {
					t.Errorf("path %s failed: %v", path, err)
				}
			}(p)
		}

		// Both must enter handler concurrently before either exits.
		for i := 0; i < 2; i++ {
			select {
			case <-arrived:
			case <-ctx.Done():
				t.Fatalf("distinct paths did not execute concurrently (deadlocked waiting for worker %d)", i+1)
			}
		}
		close(release)
		wg.Wait()
	})
}
