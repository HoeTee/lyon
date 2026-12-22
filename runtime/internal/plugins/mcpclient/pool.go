package mcpclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultPoolIdleTTL is the idle eviction duration for pooled remote MCP sessions (15m).
	DefaultPoolIdleTTL = 15 * time.Minute
	// DefaultPoolMaxSessions caps total concurrent pooled MCP sessions on :8081.
	DefaultPoolMaxSessions = 256
)

var (
	// ErrPoolClosed is returned when acquiring a session from a closed Pool.
	ErrPoolClosed = errors.New("mcpclient: session pool closed")
	// ErrPoolFull is returned when the pool reaches MaxSessions and every slot is actively in use.
	ErrPoolFull = errors.New("mcpclient: session pool at max capacity")
)

// SessionPoolKey strictly isolates pooled MCP sessions by tenant (UserID), ServerID,
// and ConfigFingerprint so credentials and sessions are never shared across tenants.
type SessionPoolKey struct {
	UserID            string
	ServerID          string
	ConfigFingerprint string
}

// ConfigFingerprint returns a deterministic SHA-256 digest of a ServerConfig's endpoint,
// transport, headers, bearer token, and host policy.
func ConfigFingerprint(cfg ServerConfig) string {
	h := sha256.New()
	writeField := func(k, v string) {
		_, _ = io.WriteString(h, k)
		_, _ = io.WriteString(h, "=")
		_, _ = io.WriteString(h, v)
		_, _ = io.WriteString(h, "\n")
	}
	transport := strings.ToUpper(strings.TrimSpace(cfg.Transport))
	if transport == "" {
		transport = TransportStreamableHTTP
	}
	writeField("endpoint", strings.TrimSpace(cfg.EndpointURL))
	writeField("transport", transport)
	writeField("bearer", cfg.BearerToken)
	if cfg.AllowPrivateHosts {
		writeField("private", "1")
	} else {
		writeField("private", "0")
	}
	if len(cfg.Headers) > 0 {
		keys := make([]string, 0, len(cfg.Headers))
		for k := range cfg.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			writeField("hdr:"+k, cfg.Headers[k])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// PoolConfig configures a tenant-isolated remote MCP session pool.
type PoolConfig struct {
	IdleTTL     time.Duration
	MaxSessions int
}

type poolEntry struct {
	key      SessionPoolKey
	client   *Client
	lastUsed time.Time
	inUse    int
	evicted  bool
}

type initFlight struct {
	done  chan struct{}
	entry *poolEntry
	err   error
}

// Pool manages long-lived remote MCP Client sessions keyed by (UserID, ServerID, ConfigFingerprint)
// with singleflight initialization, 15m idle TTL eviction, max capacity cap, and EOF auto-reconnect.
type Pool struct {
	mu          sync.Mutex
	entries     map[SessionPoolKey]*poolEntry
	flights     map[SessionPoolKey]*initFlight
	idleTTL     time.Duration
	maxSessions int
	closed      bool
	now         func() time.Time

	reaperRunning bool
	reaperStop    chan struct{}
	reaperWG      sync.WaitGroup
}

// NewPool creates a new tenant-isolated MCP session pool.
func NewPool(cfg PoolConfig) *Pool {
	ttl := cfg.IdleTTL
	if ttl <= 0 {
		ttl = DefaultPoolIdleTTL
	}
	maxSess := cfg.MaxSessions
	if maxSess <= 0 {
		maxSess = DefaultPoolMaxSessions
	}
	return &Pool{
		entries:     make(map[SessionPoolKey]*poolEntry),
		flights:     make(map[SessionPoolKey]*initFlight),
		idleTTL:     ttl,
		maxSessions: maxSess,
		now:         time.Now,
		reaperStop:  make(chan struct{}),
	}
}

// SetClock overrides the pool clock (useful for deterministic idle TTL tests).
func (p *Pool) SetClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	p.mu.Lock()
	p.now = fn
	p.mu.Unlock()
}

// ActiveSessions returns the number of currently pooled sessions.
func (p *Pool) ActiveSessions() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

// Evict closes and removes a specific session key from the pool.
func (p *Pool) Evict(key SessionPoolKey) {
	p.mu.Lock()
	ent, ok := p.entries[key]
	if ok {
		delete(p.entries, key)
		ent.evicted = true
	}
	p.mu.Unlock()
	if ok && ent.inUse == 0 && ent.client != nil {
		_ = ent.client.Close()
	}
}

// EvictServer closes and removes all pooled sessions for (userID, serverID).
func (p *Pool) EvictServer(userID, serverID string) {
	p.mu.Lock()
	var toClose []*Client
	for k, ent := range p.entries {
		if k.UserID == userID && k.ServerID == serverID {
			delete(p.entries, k)
			ent.evicted = true
			if ent.inUse == 0 && ent.client != nil {
				toClose = append(toClose, ent.client)
			}
		}
	}
	p.mu.Unlock()
	for _, cl := range toClose {
		_ = cl.Close()
	}
}

// ReapIdle evicts all idle sessions whose lastUsed age >= idleTTL.
func (p *Pool) ReapIdle() int {
	p.mu.Lock()
	now := p.now()
	var toClose []*Client
	for k, ent := range p.entries {
		if ent.inUse == 0 && now.Sub(ent.lastUsed) >= p.idleTTL {
			delete(p.entries, k)
			ent.evicted = true
			if ent.client != nil {
				toClose = append(toClose, ent.client)
			}
		}
	}
	p.mu.Unlock()

	for _, cl := range toClose {
		_ = cl.Close()
	}
	return len(toClose)
}

// Close shuts down the reaper goroutine and closes every pooled MCP client.
func (p *Pool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	close(p.reaperStop)
	toClose := make([]*Client, 0, len(p.entries))
	for k, ent := range p.entries {
		delete(p.entries, k)
		ent.evicted = true
		if ent.client != nil {
			toClose = append(toClose, ent.client)
		}
	}
	p.mu.Unlock()

	p.reaperWG.Wait()
	for _, cl := range toClose {
		_ = cl.Close()
	}
	return nil
}

// CallTool invokes tools/call on a pooled tenant-isolated session, auto-reconnecting once
// if the existing session fails with a transport/EOF/expired-session error.
func (p *Pool) CallTool(ctx context.Context, userID, serverID string, cfg ServerConfig, toolName string, args json.RawMessage) (string, bool, error) {
	key := SessionPoolKey{
		UserID:            strings.TrimSpace(userID),
		ServerID:          strings.TrimSpace(serverID),
		ConfigFingerprint: ConfigFingerprint(cfg),
	}
	for attempt := 0; attempt < 2; attempt++ {
		ent, reused, err := p.acquire(ctx, key, cfg)
		if err != nil {
			return "", false, err
		}
		out, isErr, callErr := ent.client.CallTool(ctx, toolName, args)
		if callErr == nil {
			p.release(ent, false)
			return out, isErr, nil
		}
		shouldDrop := isReconnectableError(callErr)
		p.release(ent, shouldDrop)
		if attempt == 0 && reused && shouldDrop && ctx.Err() == nil {
			continue
		}
		return out, isErr, callErr
	}
	return "", false, errors.New("mcpclient: call exhausted retries")
}

// ListTools invokes tools/list on a pooled tenant-isolated session with EOF auto-reconnect.
func (p *Pool) ListTools(ctx context.Context, userID, serverID string, cfg ServerConfig) ([]ToolSpec, error) {
	key := SessionPoolKey{
		UserID:            strings.TrimSpace(userID),
		ServerID:          strings.TrimSpace(serverID),
		ConfigFingerprint: ConfigFingerprint(cfg),
	}
	for attempt := 0; attempt < 2; attempt++ {
		ent, reused, err := p.acquire(ctx, key, cfg)
		if err != nil {
			return nil, err
		}
		tools, callErr := ent.client.ListTools(ctx)
		if callErr == nil {
			p.release(ent, false)
			return tools, nil
		}
		shouldDrop := isReconnectableError(callErr)
		p.release(ent, shouldDrop)
		if attempt == 0 && reused && shouldDrop && ctx.Err() == nil {
			continue
		}
		return nil, callErr
	}
	return nil, errors.New("mcpclient: list tools exhausted retries")
}

func (p *Pool) acquire(ctx context.Context, key SessionPoolKey, cfg ServerConfig) (*poolEntry, bool, error) {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, false, ErrPoolClosed
		}
		now := p.now()
		if ent, ok := p.entries[key]; ok {
			if ent.inUse == 0 && now.Sub(ent.lastUsed) >= p.idleTTL {
				delete(p.entries, key)
				ent.evicted = true
				cl := ent.client
				p.mu.Unlock()
				if cl != nil {
					_ = cl.Close()
				}
				continue
			}
			ent.inUse++
			ent.lastUsed = now
			p.mu.Unlock()
			return ent, true, nil
		}

		// Singleflight: if another goroutine is already initializing this exact key, wait for it.
		if fl, inFlight := p.flights[key]; inFlight {
			p.mu.Unlock()
			select {
			case <-fl.done:
				if fl.err != nil {
					return nil, false, fl.err
				}
				// Re-loop to safely increment inUse under lock.
				continue
			case <-ctx.Done():
				return nil, false, ctx.Err()
			}
		}

		// Capacity enforcement: reap idle entries first, then evict oldest idle LRU if still full.
		var evictedClients []*Client
		if len(p.entries) >= p.maxSessions {
			for k, ent := range p.entries {
				if ent.inUse == 0 && now.Sub(ent.lastUsed) >= p.idleTTL {
					delete(p.entries, k)
					ent.evicted = true
					if ent.client != nil {
						evictedClients = append(evictedClients, ent.client)
					}
				}
			}
		}
		if len(p.entries) >= p.maxSessions {
			var oldestKey SessionPoolKey
			var oldestEnt *poolEntry
			for k, ent := range p.entries {
				if ent.inUse != 0 {
					continue
				}
				if oldestEnt == nil || ent.lastUsed.Before(oldestEnt.lastUsed) {
					oldestEnt = ent
					oldestKey = k
				}
			}
			if oldestEnt == nil {
				p.mu.Unlock()
				for _, cl := range evictedClients {
					_ = cl.Close()
				}
				return nil, false, ErrPoolFull
			}
			delete(p.entries, oldestKey)
			oldestEnt.evicted = true
			if oldestEnt.client != nil {
				evictedClients = append(evictedClients, oldestEnt.client)
			}
		}

		fl := &initFlight{done: make(chan struct{})}
		p.flights[key] = fl
		p.mu.Unlock()

		for _, cl := range evictedClients {
			_ = cl.Close()
		}

		cl := NewClient(cfg)
		if _, err := cl.Initialize(ctx); err != nil {
			_ = cl.Close()
			p.mu.Lock()
			delete(p.flights, key)
			fl.err = fmt.Errorf("mcpclient pool initialize %s: %w", key.ServerID, err)
			close(fl.done)
			p.mu.Unlock()
			return nil, false, fl.err
		}

		p.mu.Lock()
		delete(p.flights, key)
		if p.closed {
			fl.err = ErrPoolClosed
			close(fl.done)
			p.mu.Unlock()
			_ = cl.Close()
			return nil, false, ErrPoolClosed
		}
		ent := &poolEntry{
			key:      key,
			client:   cl,
			lastUsed: p.now(),
			inUse:    1,
		}
		p.entries[key] = ent
		fl.entry = ent
		close(fl.done)
		p.ensureReaperLocked()
		p.mu.Unlock()
		return ent, false, nil
	}
}

func (p *Pool) release(ent *poolEntry, evict bool) {
	if ent == nil {
		return
	}
	var toClose *Client
	p.mu.Lock()
	if ent.inUse > 0 {
		ent.inUse--
	}
	ent.lastUsed = p.now()
	if evict {
		if cur, ok := p.entries[ent.key]; ok && cur == ent {
			delete(p.entries, ent.key)
		}
		ent.evicted = true
	}
	if ent.evicted && ent.inUse == 0 {
		toClose = ent.client
		ent.client = nil
	}
	p.mu.Unlock()
	if toClose != nil {
		_ = toClose.Close()
	}
}

func (p *Pool) ensureReaperLocked() {
	if p.closed || p.reaperRunning {
		return
	}
	p.reaperRunning = true
	p.reaperWG.Add(1)
	go p.reaperLoop()
}

func (p *Pool) reaperLoop() {
	defer p.reaperWG.Done()
	p.mu.Lock()
	interval := p.idleTTL / 2
	p.mu.Unlock()
	if interval > time.Minute {
		interval = time.Minute
	}
	if interval < 20*time.Millisecond {
		interval = 20 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.reaperStop:
			return
		case <-ticker.C:
			p.ReapIdle()
			p.mu.Lock()
			if len(p.entries) == 0 && len(p.flights) == 0 {
				p.reaperRunning = false
				p.mu.Unlock()
				return
			}
			p.mu.Unlock()
		}
	}
}

func isReconnectableError(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"eof",
		"connection reset",
		"broken pipe",
		"connection refused",
		"use of closed network connection",
		"mcp sse stream closed",
		"mcp http 404",
		"mcp http 410",
		"session expired",
		"session not found",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}
