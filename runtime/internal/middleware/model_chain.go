package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

var (
	ErrCircuitOpen      = errors.New("model circuit breaker open")
	ErrPrefixCacheDrift = errors.New("prefix cache drift: immutable core tool prefix modified")
)

// CoreFixedToolNames defines the 16 immutable core built-in tools from spec/06
// placed in the L3 KV-cacheable prompt prefix in fixed order.
var CoreFixedToolNames = []string{
	"fs_read",
	"fs_tree",
	"fs_search",
	"fs_write",
	"apply_patch",
	"exec",
	"web_search",
	"web_fetch",
	"tools_search",
	"tools_describe",
	"codemode_exec",
	"ask_question",
	"swarm_spawn",
	"swarm_wait",
	"swarm_cancel",
	"bot_dispatch",
}

// ModelHandler handles a single streaming model call.
type ModelHandler func(ctx context.Context, req *seams.ModelReq, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error)

// ModelMiddleware wraps a ModelHandler in an onion chain.
type ModelMiddleware func(next ModelHandler) ModelHandler

// ChainModel composes middlewares so mws[0] is outermost and mws[len-1] wraps final.
func ChainModel(final ModelHandler, mws ...ModelMiddleware) ModelHandler {
	h := final
	for i := len(mws) - 1; i >= 0; i-- {
		if mws[i] != nil {
			h = mws[i](h)
		}
	}
	return h
}

// ModelProviderHandler adapts a seams.ModelProvider to a terminal ModelHandler.
func ModelProviderHandler(p seams.ModelProvider) ModelHandler {
	return func(ctx context.Context, req *seams.ModelReq, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		if p == nil {
			return nil, errors.New("nil model provider")
		}
		return p.StreamChat(ctx, *req, onChunk)
	}
}

// ModelOtelEvent captures timing, token usage, and error telemetry for a model call.
type ModelOtelEvent struct {
	UserID       string
	BotID        string
	ThreadID     string
	Model        string
	Duration     time.Duration
	TokensIn     int
	TokensOut    int
	CachedTokens int
	CostMicros   int64
	Err          error
}

// ModelOtelMiddleware records structured logs, trace timing, and optional metrics callbacks.
func ModelOtelMiddleware(logger *slog.Logger, hook func(context.Context, ModelOtelEvent)) ModelMiddleware {
	return func(next ModelHandler) ModelHandler {
		return func(ctx context.Context, req *seams.ModelReq, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
			start := time.Now()
			resp, err := next(ctx, req, onChunk)
			dur := time.Since(start)

			evt := ModelOtelEvent{
				Duration: dur,
				Err:      err,
			}
			if req != nil {
				evt.UserID = req.UserID
				evt.BotID = req.BotID
				evt.ThreadID = req.ThreadID
				evt.Model = req.Model
			}
			if resp != nil {
				evt.TokensIn = resp.TokensIn
				evt.TokensOut = resp.TokensOut
				evt.CachedTokens = resp.CachedTokens
				evt.CostMicros = resp.CostMicros
			}
			if hook != nil {
				hook(ctx, evt)
			}
			if logger != nil {
				attrs := []any{
					slog.String("user_id", evt.UserID),
					slog.String("bot_id", evt.BotID),
					slog.String("thread_id", evt.ThreadID),
					slog.String("model", evt.Model),
					slog.Duration("duration", evt.Duration),
					slog.Int("tokens_in", evt.TokensIn),
					slog.Int("tokens_out", evt.TokensOut),
					slog.Int("cached_tokens", evt.CachedTokens),
					slog.Int64("cost_micros", evt.CostMicros),
				}
				if err != nil {
					attrs = append(attrs, slog.String("error", err.Error()))
					logger.WarnContext(ctx, "model.call.failed", attrs...)
				} else {
					logger.InfoContext(ctx, "model.call.completed", attrs...)
				}
			}
			return resp, err
		}
	}
}

// RateLimitAndSpendCap enforces per-user and per-bot RPM and daily spend caps via CacheAndSignal.
func RateLimitAndSpendCap(cache seams.CacheAndSignal, rpmLimit int64, dailyMicrosLimit int64) ModelMiddleware {
	return func(next ModelHandler) ModelHandler {
		return func(ctx context.Context, req *seams.ModelReq, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
			if cache == nil || req == nil {
				return next(ctx, req, onChunk)
			}
			now := time.Now().UTC()
			minuteBucket := now.Format("200601021504")
			dayBucket := now.Format("20060102")

			if rpmLimit > 0 {
				userRPMKey := fmt.Sprintf("rpm:user:%s:%s", req.UserID, minuteBucket)
				if err := cache.CheckAndConsumeQuota(ctx, userRPMKey, 1, rpmLimit); err != nil {
					return nil, err
				}
				if req.BotID != "" {
					botRPMKey := fmt.Sprintf("rpm:bot:%s:%s:%s", req.UserID, req.BotID, minuteBucket)
					if err := cache.CheckAndConsumeQuota(ctx, botRPMKey, 1, rpmLimit); err != nil {
						return nil, err
					}
				}
			}

			userSpendKey := fmt.Sprintf("spend:user:%s:%s", req.UserID, dayBucket)
			botSpendKey := fmt.Sprintf("spend:bot:%s:%s:%s", req.UserID, req.BotID, dayBucket)

			if dailyMicrosLimit > 0 {
				if err := cache.CheckAndConsumeQuota(ctx, userSpendKey, 0, dailyMicrosLimit); err != nil {
					return nil, err
				}
				if req.BotID != "" {
					if err := cache.CheckAndConsumeQuota(ctx, botSpendKey, 0, dailyMicrosLimit); err != nil {
						return nil, err
					}
				}
			}

			resp, err := next(ctx, req, onChunk)
			if err != nil {
				return resp, err
			}

			if dailyMicrosLimit > 0 && resp != nil && resp.CostMicros > 0 {
				if qErr := cache.CheckAndConsumeQuota(ctx, userSpendKey, resp.CostMicros, dailyMicrosLimit); qErr != nil {
					return resp, qErr
				}
				if req.BotID != "" {
					if qErr := cache.CheckAndConsumeQuota(ctx, botSpendKey, resp.CostMicros, dailyMicrosLimit); qErr != nil {
						return resp, qErr
					}
				}
			}
			return resp, nil
		}
	}
}

// CircuitState represents the 3-state circuit breaker state machine.
type CircuitState string

const (
	CircuitClosed   CircuitState = "CLOSED"
	CircuitOpen     CircuitState = "OPEN"
	CircuitHalfOpen CircuitState = "HALF_OPEN"
)

// CircuitBreaker implements a thread-safe 3-state CLOSED -> OPEN -> HALF_OPEN -> CLOSED breaker.
type CircuitBreaker struct {
	mu                  sync.Mutex
	state               CircuitState
	failureThreshold    int
	cooldown            time.Duration
	consecutiveFailures int
	openedAt            time.Time
	halfOpenInFlight    bool
	now                 func() time.Time
}

// NewCircuitBreaker creates a 3-state circuit breaker.
func NewCircuitBreaker(failureThreshold int, cooldown time.Duration) *CircuitBreaker {
	if failureThreshold <= 0 {
		failureThreshold = 5
	}
	if cooldown <= 0 {
		cooldown = 30 * time.Second
	}
	return &CircuitBreaker{
		state:            CircuitClosed,
		failureThreshold: failureThreshold,
		cooldown:         cooldown,
		now:              time.Now,
	}
}

// SetClock overrides the internal clock (useful for deterministic unit tests).
func (cb *CircuitBreaker) SetClock(now func() time.Time) {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	if now != nil {
		cb.now = now
	}
}

// State returns the current effective state of the circuit breaker.
func (cb *CircuitBreaker) State() CircuitState {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	if cb.state == CircuitOpen && cb.now().Sub(cb.openedAt) >= cb.cooldown {
		return CircuitHalfOpen
	}
	return cb.state
}

func (cb *CircuitBreaker) allow() (isProbe bool, err error) {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	switch cb.state {
	case CircuitClosed:
		return false, nil
	case CircuitOpen:
		if cb.now().Sub(cb.openedAt) >= cb.cooldown {
			cb.state = CircuitHalfOpen
			cb.halfOpenInFlight = true
			return true, nil
		}
		return false, ErrCircuitOpen
	case CircuitHalfOpen:
		if cb.halfOpenInFlight {
			return false, ErrCircuitOpen
		}
		cb.halfOpenInFlight = true
		return true, nil
	default:
		return false, nil
	}
}

func (cb *CircuitBreaker) onSuccess(isProbe bool) {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.consecutiveFailures = 0
	if isProbe || cb.state == CircuitHalfOpen {
		cb.state = CircuitClosed
		cb.halfOpenInFlight = false
	}
}

func (cb *CircuitBreaker) onFailure(isProbe bool) {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	if isProbe || cb.state == CircuitHalfOpen {
		cb.state = CircuitOpen
		cb.openedAt = cb.now()
		cb.halfOpenInFlight = false
		return
	}
	cb.consecutiveFailures++
	if cb.consecutiveFailures >= cb.failureThreshold {
		cb.state = CircuitOpen
		cb.openedAt = cb.now()
	}
}

// Middleware returns a ModelMiddleware backed by this CircuitBreaker instance.
func (cb *CircuitBreaker) Middleware() ModelMiddleware {
	return func(next ModelHandler) ModelHandler {
		return func(ctx context.Context, req *seams.ModelReq, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
			isProbe, err := cb.allow()
			if err != nil {
				return nil, err
			}
			resp, callErr := next(ctx, req, onChunk)
			if callErr != nil {
				errStr := callErr.Error()
				isNonTrip := errors.Is(callErr, context.Canceled) ||
					strings.Contains(errStr, "HTTP 400") ||
					strings.Contains(errStr, "HTTP 422") ||
					strings.Contains(errStr, "invalid_request_error")
				if isNonTrip {
					if isProbe {
						cb.mu.Lock()
						cb.halfOpenInFlight = false
						cb.mu.Unlock()
					}
					return resp, callErr
				}
				cb.onFailure(isProbe)
				return resp, callErr
			}
			cb.onSuccess(isProbe)
			return resp, nil
		}
	}
}

// ModelCircuitBreaker constructs a ModelMiddleware with its own 3-state CircuitBreaker.
func ModelCircuitBreaker(failureThreshold int, cooldown time.Duration) ModelMiddleware {
	return NewCircuitBreaker(failureThreshold, cooldown).Middleware()
}

// ProviderKeyFromModel extracts the provider namespace from a model identifier
// (e.g. "deepseek/deepseek-chat" -> "deepseek"; "gpt-4o" -> "gpt-4o"; "" -> "default").
func ProviderKeyFromModel(modelID string) string {
	m := strings.TrimSpace(modelID)
	if m == "" {
		return "default"
	}
	if idx := strings.IndexByte(m, '/'); idx > 0 {
		return strings.ToLower(strings.TrimSpace(m[:idx]))
	}
	return strings.ToLower(m)
}

// KeyedCircuitBreaker isolates circuit breakers per provider_id so one unhealthy
// upstream provider never trips healthy providers on the same Brain pod.
type KeyedCircuitBreaker struct {
	mu               sync.Mutex
	failureThreshold int
	cooldown         time.Duration
	keyFn            func(*seams.ModelReq) string
	now              func() time.Time
	breakers         map[string]*CircuitBreaker
}

// NewKeyedCircuitBreaker creates a per-key circuit breaker registry.
func NewKeyedCircuitBreaker(failureThreshold int, cooldown time.Duration, keyFn func(*seams.ModelReq) string) *KeyedCircuitBreaker {
	if failureThreshold <= 0 {
		failureThreshold = 5
	}
	if cooldown <= 0 {
		cooldown = 30 * time.Second
	}
	if keyFn == nil {
		keyFn = func(req *seams.ModelReq) string {
			if req == nil {
				return "default"
			}
			return ProviderKeyFromModel(req.Model)
		}
	}
	return &KeyedCircuitBreaker{
		failureThreshold: failureThreshold,
		cooldown:         cooldown,
		keyFn:            keyFn,
		now:              time.Now,
		breakers:         make(map[string]*CircuitBreaker),
	}
}

// SetClock overrides the clock used by existing and future per-key circuit breakers.
func (k *KeyedCircuitBreaker) SetClock(now func() time.Time) {
	if now == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.now = now
	for _, cb := range k.breakers {
		cb.SetClock(now)
	}
}

// Breaker returns (or lazily creates) the CircuitBreaker for key.
func (k *KeyedCircuitBreaker) Breaker(key string) *CircuitBreaker {
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		key = "default"
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	cb, ok := k.breakers[key]
	if !ok {
		cb = NewCircuitBreaker(k.failureThreshold, k.cooldown)
		if k.now != nil {
			cb.SetClock(k.now)
		}
		k.breakers[key] = cb
	}
	return cb
}

// State returns the effective CircuitState for key (CircuitClosed if unseen).
func (k *KeyedCircuitBreaker) State(key string) CircuitState {
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		key = "default"
	}
	k.mu.Lock()
	cb, ok := k.breakers[key]
	k.mu.Unlock()
	if !ok {
		return CircuitClosed
	}
	return cb.State()
}

// Middleware returns a ModelMiddleware routing each request through its provider-specific CircuitBreaker.
func (k *KeyedCircuitBreaker) Middleware() ModelMiddleware {
	return func(next ModelHandler) ModelHandler {
		return func(ctx context.Context, req *seams.ModelReq, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
			cb := k.Breaker(k.keyFn(req))
			return cb.Middleware()(next)(ctx, req, onChunk)
		}
	}
}

// PrefixCacheGuard allows bots to disable builtins, but pins the serialized
// definition of each builtin across all ordered subsets, bots and turns.
func PrefixCacheGuard(fixedToolNames []string) ModelMiddleware {
	expected := append([]string(nil), fixedToolNames...)
	var mu sync.Mutex
	pinned := make([]string, len(expected))

	return func(next ModelHandler) ModelHandler {
		return func(ctx context.Context, req *seams.ModelReq, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
			if req == nil {
				return next(ctx, req, onChunk)
			}

			digests := make([]string, len(expected))
			pos := 0
			for i, tool := range req.Tools {
				for pos < len(expected) && expected[pos] != tool.Name {
					pos++
				}
				if pos == len(expected) {
					return nil, fmt.Errorf("%w: unexpected or out-of-order tool[%d] %q", ErrPrefixCacheDrift, i, tool.Name)
				}
				digest, err := hashToolDefs([]seams.ModelToolDef{tool})
				if err != nil {
					return nil, fmt.Errorf("%w: marshal tool: %v", ErrPrefixCacheDrift, err)
				}
				digests[pos] = digest
				pos++
			}

			// A rejected request must not pin any previously unseen definitions.
			mu.Lock()
			for i, digest := range digests {
				if digest != "" && pinned[i] != "" && pinned[i] != digest {
					mu.Unlock()
					return nil, fmt.Errorf("%w: definition changed for %q", ErrPrefixCacheDrift, expected[i])
				}
			}
			for i, digest := range digests {
				if digest != "" {
					pinned[i] = digest
				}
			}
			mu.Unlock()

			return next(ctx, req, onChunk)
		}
	}
}

func hashToolDefs(tools []seams.ModelToolDef) (string, error) {
	if len(tools) == 0 {
		tools = nil
	}
	b, err := json.Marshal(tools)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}
