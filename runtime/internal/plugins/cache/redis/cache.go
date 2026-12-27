package redis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
	goredis "github.com/redis/go-redis/v9"
)

const (
	defaultDeltaMaxLen = 500
	defaultDeltaTTL    = 15 * time.Minute
	defaultToolTTL     = 10 * time.Minute
	defaultQuotaTTL    = 24 * time.Hour
)

// DeltaStreamEntry represents a single entry in the rt:delta:{tid} stream.
type DeltaStreamEntry struct {
	ID      string `json:"id"`
	Payload []byte `json:"payload"`
}

// CacheExt extends seams.CacheAndSignal with SSE delta reading, wake Pub/Sub, tool catalog caching,
// and route deletion. Both RedisCache and MemoryCache implement CacheExt.
type CacheExt interface {
	seams.CacheAndSignal
	seams.WakePubSub
	ReadDeltaStream(ctx context.Context, threadID, lastID string, block time.Duration) ([]DeltaStreamEntry, error)
	DeltaStreamTail(ctx context.Context, threadID string) (string, error)
	SetToolCatalog(ctx context.Context, sessionID string, payload []byte, ttl time.Duration) error
	GetToolCatalog(ctx context.Context, sessionID string) ([]byte, error)
	DeleteRoute(ctx context.Context, key string) error
}

// --- RedisCache (github.com/redis/go-redis/v9) ---

// RedisCache implements CacheExt and seams.CacheAndSignal using go-redis/v9.
type RedisCache struct {
	client *goredis.Client
}

var _ CacheExt = (*RedisCache)(nil)

// NewRedisCache wraps an existing go-redis client.
func NewRedisCache(client *goredis.Client) *RedisCache {
	return &RedisCache{client: client}
}

// NewRedisCacheFromURL parses a redis:// URL and returns a RedisCache.
func NewRedisCacheFromURL(rawURL string) (*RedisCache, error) {
	opts, err := goredis.ParseURL(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse redis url: %w", err)
	}
	return &RedisCache{client: goredis.NewClient(opts)}, nil
}

// Ping verifies Redis connectivity for /readyz checks.
func (c *RedisCache) Ping(ctx context.Context) error {
	if c.client == nil {
		return errors.New("redis client not initialized")
	}
	return c.client.Ping(ctx).Err()
}

// Close closes the underlying Redis client.
func (c *RedisCache) Close() error {
	if c.client != nil {
		return c.client.Close()
	}
	return nil
}

func (c *RedisCache) SetRoute(ctx context.Context, key, val string, ttl time.Duration) error {
	return c.client.Set(ctx, key, val, ttl).Err()
}

func (c *RedisCache) GetRoute(ctx context.Context, key string) (string, error) {
	val, err := c.client.Get(ctx, key).Result()
	if errors.Is(err, goredis.Nil) {
		return "", seams.ErrNotFound
	}
	return val, err
}

func (c *RedisCache) DeleteRoute(ctx context.Context, key string) error {
	return c.client.Del(ctx, key).Err()
}

func brainCtrlChannel(nodeID string) string {
	return "rt:brain:ctrl:" + nodeID
}

func deltaStreamKey(threadID string) string {
	return "rt:delta:" + threadID
}

func toolCatalogKey(sessionID string) string {
	return "rt:tools:" + sessionID
}

func (c *RedisCache) PublishBrainCtrl(ctx context.Context, nodeID string, env seams.CtrlEnvelope) error {
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return c.client.Publish(ctx, brainCtrlChannel(nodeID), b).Err()
}

func (c *RedisCache) SubscribeBrainCtrl(ctx context.Context, nodeID string, fn func(seams.CtrlEnvelope)) error {
	sub := c.client.Subscribe(ctx, brainCtrlChannel(nodeID))
	defer func() { _ = sub.Close() }()

	if _, err := sub.Receive(ctx); err != nil {
		return err
	}
	ch := sub.Channel()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg, ok := <-ch:
			if !ok {
				return nil
			}
			var env seams.CtrlEnvelope
			if err := json.Unmarshal([]byte(msg.Payload), &env); err == nil && fn != nil {
				fn(env)
			}
		}
	}
}

func (c *RedisCache) AppendDeltaStream(ctx context.Context, threadID string, payload []byte) (string, error) {
	key := deltaStreamKey(threadID)
	id, err := c.client.XAdd(ctx, &goredis.XAddArgs{
		Stream: key,
		MaxLen: defaultDeltaMaxLen,
		Approx: true,
		Values: map[string]any{"p": payload},
	}).Result()
	if err != nil {
		return "", err
	}
	_ = c.client.Expire(ctx, key, defaultDeltaTTL).Err()
	return id, nil
}

func (c *RedisCache) DeltaStreamTail(ctx context.Context, threadID string) (string, error) {
	entries, err := c.client.XRevRangeN(ctx, deltaStreamKey(threadID), "+", "-", 1).Result()
	if err != nil || len(entries) == 0 {
		return "0-0", err
	}
	return entries[0].ID, nil
}

func (c *RedisCache) ReadDeltaStream(ctx context.Context, threadID, lastID string, block time.Duration) ([]DeltaStreamEntry, error) {
	if lastID == "" {
		lastID = "0-0"
	}
	args := &goredis.XReadArgs{
		Streams: []string{deltaStreamKey(threadID), lastID},
		Count:   100,
		Block:   block,
	}
	if block <= 0 {
		args.Block = -1 // non-blocking in go-redis
	}
	res, err := c.client.XRead(ctx, args).Result()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []DeltaStreamEntry
	for _, stream := range res {
		for _, msg := range stream.Messages {
			var payload []byte
			switch v := msg.Values["p"].(type) {
			case string:
				payload = []byte(v)
			case []byte:
				payload = v
			}
			out = append(out, DeltaStreamEntry{ID: msg.ID, Payload: payload})
		}
	}
	return out, nil
}

func (c *RedisCache) SetToolCatalog(ctx context.Context, sessionID string, payload []byte, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = defaultToolTTL
	}
	return c.client.Set(ctx, toolCatalogKey(sessionID), payload, ttl).Err()
}

func (c *RedisCache) GetToolCatalog(ctx context.Context, sessionID string) ([]byte, error) {
	b, err := c.client.Get(ctx, toolCatalogKey(sessionID)).Bytes()
	if errors.Is(err, goredis.Nil) {
		return nil, seams.ErrNotFound
	}
	return b, err
}

var quotaLuaScript = goredis.NewScript(`
local cur = tonumber(redis.call('GET', KEYS[1]) or '0')
local add = tonumber(ARGV[1])
local lim = tonumber(ARGV[2])
local ttl = tonumber(ARGV[3])
if cur + add > lim then
    return -1
end
local nextVal = redis.call('INCRBY', KEYS[1], add)
if redis.call('TTL', KEYS[1]) < 0 then
    redis.call('EXPIRE', KEYS[1], ttl)
end
return nextVal
`)

func (c *RedisCache) CheckAndConsumeQuota(ctx context.Context, scopeKey string, costMicros int64, limit int64) error {
	if limit <= 0 {
		return nil
	}
	res, err := quotaLuaScript.Run(ctx, c.client, []string{scopeKey}, costMicros, limit, int(defaultQuotaTTL.Seconds())).Int64()
	if err != nil {
		return err
	}
	if res < 0 {
		return seams.ErrQuotaExceeded
	}
	return nil
}

// PublishWake publishes a lightweight wakeup pulse on the given Redis Pub/Sub channel.
func (c *RedisCache) PublishWake(ctx context.Context, channel string) error {
	if c == nil || c.client == nil || strings.TrimSpace(channel) == "" {
		return nil
	}
	return c.client.Publish(ctx, channel, "1").Err()
}

// SubscribeWake subscribes to a Redis Pub/Sub wakeup channel, returning a coalesced
// buffered(1) signal channel and an idempotent unsubscribe cleanup function.
func (c *RedisCache) SubscribeWake(ctx context.Context, channel string) (<-chan struct{}, func(), error) {
	if c == nil || c.client == nil || strings.TrimSpace(channel) == "" {
		return nil, func() {}, nil
	}
	sub := c.client.Subscribe(ctx, channel)
	if _, err := sub.Receive(ctx); err != nil {
		_ = sub.Close()
		return nil, func() {}, err
	}
	wakeCh := make(chan struct{}, 1)
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	unsub := func() {
		stopOnce.Do(func() {
			close(stopCh)
			_ = sub.Close()
		})
	}
	go func() {
		defer unsub()
		msgCh := sub.Channel()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case _, ok := <-msgCh:
				if !ok {
					return
				}
				select {
				case wakeCh <- struct{}{}:
				default:
				}
			}
		}
	}()
	return wakeCh, unsub, nil
}

// --- MemoryCache (standalone & tests without Redis) ---

type routeEntry struct {
	val       string
	expiresAt time.Time // zero means no expiry
}

type blobEntry struct {
	data      []byte
	expiresAt time.Time
}

type memStream struct {
	entries   []DeltaStreamEntry
	expiresAt time.Time
	lastMs    int64
	lastSeq   int64
	notify    chan struct{} // closed and replaced on every append
}

type quotaEntry struct {
	used      int64
	expiresAt time.Time
}

// MemoryCache is a complete thread-safe in-memory implementation of CacheExt & seams.CacheAndSignal.
type MemoryCache struct {
	mu       sync.RWMutex
	routes   map[string]routeEntry
	tools    map[string]blobEntry
	streams  map[string]*memStream
	subs     map[string]map[int]chan seams.CtrlEnvelope
	wakeSubs map[string]map[int]chan struct{}
	nextSub  int
	quotas   map[string]*quotaEntry
}

var _ CacheExt = (*MemoryCache)(nil)

// NewMemoryCache creates a new in-memory CacheExt.
func NewMemoryCache() *MemoryCache {
	return &MemoryCache{
		routes:   make(map[string]routeEntry),
		tools:    make(map[string]blobEntry),
		streams:  make(map[string]*memStream),
		subs:     make(map[string]map[int]chan seams.CtrlEnvelope),
		wakeSubs: make(map[string]map[int]chan struct{}),
		quotas:   make(map[string]*quotaEntry),
	}
}

// Ping implements readiness checks for MemoryCache.
func (m *MemoryCache) Ping(ctx context.Context) error {
	return ctx.Err()
}

func (m *MemoryCache) SetRoute(ctx context.Context, key, val string, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	m.routes[key] = routeEntry{val: val, expiresAt: exp}
	return nil
}

func (m *MemoryCache) GetRoute(ctx context.Context, key string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.mu.RLock()
	ent, ok := m.routes[key]
	m.mu.RUnlock()
	if !ok {
		return "", seams.ErrNotFound
	}
	if !ent.expiresAt.IsZero() && time.Now().After(ent.expiresAt) {
		m.mu.Lock()
		if cur, exists := m.routes[key]; exists && !cur.expiresAt.IsZero() && time.Now().After(cur.expiresAt) {
			delete(m.routes, key)
		}
		m.mu.Unlock()
		return "", seams.ErrNotFound
	}
	return ent.val, nil
}

func (m *MemoryCache) DeleteRoute(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.routes, key)
	return nil
}

func (m *MemoryCache) PublishBrainCtrl(ctx context.Context, nodeID string, env seams.CtrlEnvelope) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.RLock()
	subs := make([]chan seams.CtrlEnvelope, 0, len(m.subs[nodeID]))
	for _, ch := range m.subs[nodeID] {
		subs = append(subs, ch)
	}
	m.mu.RUnlock()

	for _, ch := range subs {
		select {
		case ch <- env:
		default:
		}
	}
	return nil
}

func (m *MemoryCache) SubscribeBrainCtrl(ctx context.Context, nodeID string, fn func(seams.CtrlEnvelope)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ch := make(chan seams.CtrlEnvelope, 64)
	m.mu.Lock()
	m.nextSub++
	subID := m.nextSub
	if m.subs[nodeID] == nil {
		m.subs[nodeID] = make(map[int]chan seams.CtrlEnvelope)
	}
	m.subs[nodeID][subID] = ch
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.subs[nodeID], subID)
		if len(m.subs[nodeID]) == 0 {
			delete(m.subs, nodeID)
		}
		m.mu.Unlock()
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case env := <-ch:
			if fn != nil {
				fn(env)
			}
		}
	}
}

func (m *MemoryCache) AppendDeltaStream(ctx context.Context, threadID string, payload []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	st, ok := m.streams[threadID]
	if !ok || (!st.expiresAt.IsZero() && now.After(st.expiresAt)) {
		st = &memStream{notify: make(chan struct{})}
		m.streams[threadID] = st
	}
	ms := now.UnixMilli()
	if ms <= st.lastMs {
		st.lastSeq++
	} else {
		st.lastMs = ms
		st.lastSeq = 0
	}
	id := fmt.Sprintf("%d-%d", st.lastMs, st.lastSeq)
	cp := make([]byte, len(payload))
	copy(cp, payload)
	st.entries = append(st.entries, DeltaStreamEntry{ID: id, Payload: cp})
	if len(st.entries) > defaultDeltaMaxLen {
		st.entries = st.entries[len(st.entries)-defaultDeltaMaxLen:]
	}
	st.expiresAt = now.Add(defaultDeltaTTL)
	close(st.notify)
	st.notify = make(chan struct{})
	return id, nil
}

// CompareStreamID orders Redis millisecond-sequence cursors numerically.
func CompareStreamID(a, b string) int {
	aMs, aSeq := parseStreamID(a)
	bMs, bSeq := parseStreamID(b)
	if aMs < bMs {
		return -1
	}
	if aMs > bMs {
		return 1
	}
	if aSeq < bSeq {
		return -1
	}
	if aSeq > bSeq {
		return 1
	}
	return 0
}

func parseStreamID(id string) (int64, int64) {
	parts := strings.SplitN(id, "-", 2)
	ms, _ := strconv.ParseInt(parts[0], 10, 64)
	var seq int64
	if len(parts) == 2 {
		seq, _ = strconv.ParseInt(parts[1], 10, 64)
	}
	return ms, seq
}

func (m *MemoryCache) DeltaStreamTail(ctx context.Context, threadID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.streams[threadID]
	if st == nil || len(st.entries) == 0 || time.Now().After(st.expiresAt) {
		return "0-0", ctx.Err()
	}
	return st.entries[len(st.entries)-1].ID, ctx.Err()
}

func (m *MemoryCache) ReadDeltaStream(ctx context.Context, threadID, lastID string, block time.Duration) ([]DeltaStreamEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if lastID == "" {
		lastID = "0-0"
	}

	readAfter := func(anchor string) ([]DeltaStreamEntry, <-chan struct{}, string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		now := time.Now()
		st, ok := m.streams[threadID]
		if !ok || (!st.expiresAt.IsZero() && now.After(st.expiresAt)) {
			st = &memStream{notify: make(chan struct{})}
			m.streams[threadID] = st
		}
		if anchor == "$" {
			if len(st.entries) > 0 {
				anchor = st.entries[len(st.entries)-1].ID
			} else {
				anchor = "0-0"
			}
			return nil, st.notify, anchor
		}
		var out []DeltaStreamEntry
		for _, e := range st.entries {
			if CompareStreamID(e.ID, anchor) > 0 {
				cp := make([]byte, len(e.Payload))
				copy(cp, e.Payload)
				out = append(out, DeltaStreamEntry{ID: e.ID, Payload: cp})
			}
		}
		return out, st.notify, anchor
	}

	entries, notify, anchor := readAfter(lastID)
	if len(entries) > 0 || block <= 0 {
		return entries, nil
	}

	timer := time.NewTimer(block)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, nil
		case <-notify:
			entries, notify, anchor = readAfter(anchor)
			if len(entries) > 0 {
				return entries, nil
			}
		}
	}
}

func (m *MemoryCache) SetToolCatalog(ctx context.Context, sessionID string, payload []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ttl <= 0 {
		ttl = defaultToolTTL
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(payload))
	copy(cp, payload)
	m.tools[sessionID] = blobEntry{data: cp, expiresAt: time.Now().Add(ttl)}
	return nil
}

func (m *MemoryCache) GetToolCatalog(ctx context.Context, sessionID string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	ent, ok := m.tools[sessionID]
	m.mu.RUnlock()
	if !ok || time.Now().After(ent.expiresAt) {
		return nil, seams.ErrNotFound
	}
	cp := make([]byte, len(ent.data))
	copy(cp, ent.data)
	return cp, nil
}

func (m *MemoryCache) CheckAndConsumeQuota(ctx context.Context, scopeKey string, costMicros int64, limit int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if limit <= 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	q, ok := m.quotas[scopeKey]
	if !ok || now.After(q.expiresAt) {
		q = &quotaEntry{expiresAt: now.Add(defaultQuotaTTL)}
		m.quotas[scopeKey] = q
	}
	if q.used+costMicros > limit {
		return seams.ErrQuotaExceeded
	}
	q.used += costMicros
	return nil
}

// PublishWake signals all active in-memory subscribers on channel without blocking.
func (m *MemoryCache) PublishWake(ctx context.Context, channel string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(channel) == "" {
		return nil
	}
	m.mu.RLock()
	targets := make([]chan struct{}, 0, len(m.wakeSubs[channel]))
	for _, ch := range m.wakeSubs[channel] {
		targets = append(targets, ch)
	}
	m.mu.RUnlock()
	for _, ch := range targets {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return nil
}

// SubscribeWake registers an in-memory wakeup channel listener.
func (m *MemoryCache) SubscribeWake(ctx context.Context, channel string) (<-chan struct{}, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, func() {}, err
	}
	if strings.TrimSpace(channel) == "" {
		return nil, func() {}, nil
	}
	ch := make(chan struct{}, 1)
	m.mu.Lock()
	m.nextSub++
	subID := m.nextSub
	if m.wakeSubs[channel] == nil {
		m.wakeSubs[channel] = make(map[int]chan struct{})
	}
	m.wakeSubs[channel][subID] = ch
	m.mu.Unlock()

	var unsubOnce sync.Once
	unsub := func() {
		unsubOnce.Do(func() {
			m.mu.Lock()
			delete(m.wakeSubs[channel], subID)
			if len(m.wakeSubs[channel]) == 0 {
				delete(m.wakeSubs, channel)
			}
			m.mu.Unlock()
		})
	}
	return ch, unsub, nil
}
