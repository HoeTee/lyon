package pluginbus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-sdk/pluginv1"
)

const (
	// HeartbeatKeyPrefix is the Redis/cache key prefix for dynamic plugin liveness TTLs.
	HeartbeatKeyPrefix = "rt:plugin:hb:"
	// VersionKey is the Redis/cache key broadcasting the latest registry snapshot version across replicas.
	VersionKey = "rt:plugin:ver"
	// DefaultHeartbeatTTL is the default dynamic plugin heartbeat TTL (30s).
	DefaultHeartbeatTTL = 30 * time.Second
	versionKeyTTL       = 24 * time.Hour
)

// CompiledTool is a single immutable tool entry inside a RegistrySnapshot with precompiled
// InputSchema and optional OutputSchema validators.
type CompiledTool struct {
	PluginID        string
	PluginName      string
	ServerID        string
	TenantScope     string // GLOBAL | USER
	OwnerUserID     string
	Transport       string // STREAMABLE_HTTP | HTTP_SSE | STDIO | IN_PROCESS
	Placement       string // CLOUD_GATEWAY | CLOUD_WORKSPACE | LOCAL_DAEMON | IN_PROCESS
	EndpointURL     string
	Headers         map[string]string
	Contract        pluginv1.ToolContract
	InputValidator  *CompiledSchema
	OutputValidator *CompiledSchema
	Dynamic         bool
	ExpiresAt       time.Time // non-zero only for dynamic heartbeat-backed plugins
}

// VisibleTo reports whether userID is permitted to access this tool under tenant isolation.
// GLOBAL tools are visible to everyone; USER tools are strictly restricted to OwnerUserID.
func (t *CompiledTool) VisibleTo(userID string) bool {
	if t == nil {
		return false
	}
	if strings.EqualFold(t.TenantScope, "GLOBAL") {
		return true
	}
	return userID != "" && t.OwnerUserID == userID
}

// RegistrySnapshot is an immutable, lock-free read-side snapshot of all registered
// persistent (PG17 RLS mcp_servers + mcp_tool_cache + user_packages) and dynamic plugins.
type RegistrySnapshot struct {
	Version       int64
	BuiltAt       time.Time
	ToolsByTarget map[string][]*CompiledTool
	hooksByEvent  map[string][]registeredHook
	Packages      map[string]seams.UserPackage // "<userID>:<packageID>" -> UserPackage
	DynamicIDs    map[string]bool
}

// Lookup resolves a tool by target ("<plugin>.<tool>", "mcp.<server>.<tool>", etc.)
// enforcing strict tenant isolation (GLOBAL or OwnerUserID == userID).
// It returns (tool, existsForOtherTenant).
func (s *RegistrySnapshot) Lookup(userID, pluginID, toolName string) (*CompiledTool, bool) {
	if s == nil {
		return nil, false
	}
	key := canonicalTargetKey(pluginID, toolName)
	candidates := s.ToolsByTarget[key]
	if len(candidates) == 0 {
		return nil, false
	}
	var globalMatch *CompiledTool
	sawOtherTenant := false
	for _, cand := range candidates {
		if strings.EqualFold(cand.TenantScope, "GLOBAL") {
			if globalMatch == nil {
				globalMatch = cand
			}
			continue
		}
		if userID != "" && cand.OwnerUserID == userID {
			// User's own USER-scoped tool takes precedence over GLOBAL of the same name.
			return cand, false
		}
		sawOtherTenant = true
	}
	if globalMatch != nil {
		return globalMatch, false
	}
	return nil, sawOtherTenant
}

type registeredHook struct {
	spec            pluginv1.HookSpec
	pluginID, owner string
}

func (s *RegistrySnapshot) hooks(event, userID string, allow Scope) []pluginv1.HookSpec {
	var out []pluginv1.HookSpec
	for _, h := range s.hooksByEvent[event] {
		if h.owner != "" && h.owner != userID {
			continue
		}
		if allow != nil && !allow(h.pluginID, nil) {
			continue
		}
		out = append(out, h.spec)
	}
	return out
}

type dynamicEntry struct {
	req          pluginv1.RegisterReq
	tools        []*CompiledTool
	hooks        []pluginv1.HookSpec
	registeredAt time.Time
	expiresAt    time.Time
	ttl          time.Duration
}

type userRepoSnapshot struct {
	tools    []*CompiledTool
	packages map[string]seams.UserPackage
}

// Registry is the single source of truth for Lyon's plugin bus, combining persistent
// PG17 RLS tables (mcp_servers + mcp_tool_cache + user_packages) with Redis-backed
// dynamic plugin registrations and lock-free atomic snapshot swaps.
type Registry struct {
	repo  seams.Repository
	cache seams.CacheAndSignal

	snap atomic.Pointer[RegistrySnapshot]

	mu       sync.Mutex
	version  int64
	dynamic  map[string]*dynamicEntry
	repoData map[string]*userRepoSnapshot // keyed by userID
	now      func() time.Time
}

// NewRegistry creates a Registry backed by the optional Repository and CacheAndSignal.
func NewRegistry(repo seams.Repository, cache seams.CacheAndSignal) *Registry {
	r := &Registry{
		repo:     repo,
		cache:    cache,
		dynamic:  make(map[string]*dynamicEntry),
		repoData: make(map[string]*userRepoSnapshot),
		now:      time.Now,
	}
	r.snap.Store(&RegistrySnapshot{
		BuiltAt:       time.Now().UTC(),
		ToolsByTarget: make(map[string][]*CompiledTool),
		hooksByEvent:  make(map[string][]registeredHook),
		Packages:      make(map[string]seams.UserPackage),
		DynamicIDs:    make(map[string]bool),
	})
	return r
}

// HasRepo reports whether this Registry is backed by a persistent Repository.
func (r *Registry) HasRepo() bool {
	return r != nil && r.repo != nil
}

// SetClock overrides the internal clock (for deterministic heartbeat expiry tests).
func (r *Registry) SetClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	r.now = fn
	r.mu.Unlock()
}

// Snapshot returns the current immutable RegistrySnapshot with zero locking.
func (r *Registry) Snapshot() *RegistrySnapshot {
	if r == nil {
		return nil
	}
	return r.snap.Load()
}

// Register validates and precompiles all tool schemas in req, stores the dynamic plugin
// with a Redis heartbeat TTL (default 30s at rt:plugin:hb:{id}), broadcasts a version
// bump to rt:plugin:ver, and atomically swaps the RegistrySnapshot.
func (r *Registry) Register(ctx context.Context, req pluginv1.RegisterReq) (int64, error) {
	pluginID := strings.TrimSpace(req.PluginID)
	if pluginID == "" {
		return 0, fmt.Errorf("plugin_id is required")
	}
	pluginName := strings.TrimSpace(req.Name)
	if pluginName == "" {
		pluginName = pluginID
	}
	tenantScope := strings.ToUpper(strings.TrimSpace(req.TenantScope))
	if tenantScope == "" {
		if strings.TrimSpace(req.OwnerUserID) != "" {
			tenantScope = "USER"
		} else {
			tenantScope = "GLOBAL"
		}
	}
	if tenantScope != "GLOBAL" && tenantScope != "USER" {
		return 0, fmt.Errorf("invalid tenant_scope %q: expected GLOBAL or USER", req.TenantScope)
	}
	if tenantScope == "USER" && strings.TrimSpace(req.OwnerUserID) == "" {
		return 0, fmt.Errorf("owner_user_id is required when tenant_scope=USER")
	}

	transport := strings.ToUpper(strings.TrimSpace(req.Transport))
	if transport == "" {
		if strings.TrimSpace(req.EndpointURL) != "" {
			transport = "STREAMABLE_HTTP"
		} else {
			transport = "IN_PROCESS"
		}
	}
	placement := strings.ToUpper(strings.TrimSpace(req.Placement))
	if placement == "" {
		if strings.TrimSpace(req.EndpointURL) != "" {
			placement = "CLOUD_GATEWAY"
		} else {
			placement = "IN_PROCESS"
		}
	}

	ttl := DefaultHeartbeatTTL
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
	}

	now := r.nowUTC()
	exp := now.Add(ttl)

	headersCopy := make(map[string]string, len(req.Headers))
	for k, v := range req.Headers {
		headersCopy[k] = v
	}

	compiledTools := make([]*CompiledTool, 0, len(req.Tools))
	for _, tc := range req.Tools {
		toolName := strings.TrimSpace(tc.Name)
		if toolName == "" {
			return 0, fmt.Errorf("plugin %q declares tool with empty name", pluginID)
		}
		inVal, err := CompileSchema(pluginID+"."+toolName+".input", tc.InputSchema)
		if err != nil {
			return 0, fmt.Errorf("plugin %q tool %q input_schema: %w", pluginID, toolName, err)
		}
		outVal, err := CompileSchema(pluginID+"."+toolName+".output", tc.OutputSchema)
		if err != nil {
			return 0, fmt.Errorf("plugin %q tool %q output_schema: %w", pluginID, toolName, err)
		}
		compiledTools = append(compiledTools, &CompiledTool{
			PluginID:        pluginID,
			PluginName:      pluginName,
			ServerID:        pluginID,
			TenantScope:     tenantScope,
			OwnerUserID:     strings.TrimSpace(req.OwnerUserID),
			Transport:       transport,
			Placement:       placement,
			EndpointURL:     strings.TrimSpace(req.EndpointURL),
			Headers:         headersCopy,
			Contract:        tc,
			InputValidator:  inVal,
			OutputValidator: outVal,
			Dynamic:         true,
			ExpiresAt:       exp,
		})
	}

	hooksCopy := make([]pluginv1.HookSpec, len(req.Hooks))
	copy(hooksCopy, req.Hooks)

	if r.cache != nil {
		hbVal := strconv.FormatInt(exp.UnixMilli(), 10)
		if err := r.cache.SetRoute(ctx, HeartbeatKeyPrefix+pluginID, hbVal, ttl); err != nil {
			return 0, fmt.Errorf("write plugin heartbeat %s: %w", pluginID, err)
		}
	}

	r.mu.Lock()
	r.dynamic[pluginID] = &dynamicEntry{
		req:          req,
		tools:        compiledTools,
		hooks:        hooksCopy,
		registeredAt: now,
		expiresAt:    exp,
		ttl:          ttl,
	}
	ver := r.bumpAndSwapLocked(ctx)
	r.mu.Unlock()

	return ver, nil
}

// Heartbeat extends the liveness TTL (rt:plugin:hb:{id}) for an already-registered dynamic plugin.
func (r *Registry) Heartbeat(ctx context.Context, req pluginv1.HeartbeatReq) error {
	pluginID := strings.TrimSpace(req.PluginID)
	if pluginID == "" {
		return fmt.Errorf("plugin_id is required")
	}

	r.mu.Lock()
	ent, ok := r.dynamic[pluginID]
	if !ok {
		r.mu.Unlock()
		return fmt.Errorf("%w: plugin %q not registered", seams.ErrNotFound, pluginID)
	}
	ttl := ent.ttl
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
		ent.ttl = ttl
	}
	if ttl <= 0 {
		ttl = DefaultHeartbeatTTL
	}
	now := r.nowUTC()
	exp := now.Add(ttl)
	ent.expiresAt = exp
	for _, t := range ent.tools {
		t.ExpiresAt = exp
	}
	r.mu.Unlock()

	if r.cache != nil {
		hbVal := strconv.FormatInt(exp.UnixMilli(), 10)
		if err := r.cache.SetRoute(ctx, HeartbeatKeyPrefix+pluginID, hbVal, ttl); err != nil {
			return fmt.Errorf("refresh plugin heartbeat %s: %w", pluginID, err)
		}
	}
	return nil
}

// Unregister removes a dynamic plugin and atomically swaps the RegistrySnapshot.
func (r *Registry) Unregister(ctx context.Context, pluginID string) (int64, error) {
	pluginID = strings.TrimSpace(pluginID)
	if pluginID == "" {
		return 0, fmt.Errorf("plugin_id is required")
	}
	if r.cache != nil {
		if del, ok := r.cache.(interface {
			DeleteRoute(context.Context, string) error
		}); ok {
			_ = del.DeleteRoute(ctx, HeartbeatKeyPrefix+pluginID)
		} else {
			_ = r.cache.SetRoute(ctx, HeartbeatKeyPrefix+pluginID, "", time.Nanosecond)
		}
	}
	r.mu.Lock()
	delete(r.dynamic, pluginID)
	ver := r.bumpAndSwapLocked(ctx)
	r.mu.Unlock()
	return ver, nil
}

// EvictExpired evicts any dynamic plugins whose heartbeat TTL has elapsed (locally or in Redis)
// and swaps the RegistrySnapshot atomically if anything changed.
func (r *Registry) EvictExpired(ctx context.Context) int {
	now := r.nowUTC()
	r.mu.Lock()
	defer r.mu.Unlock()

	evicted := 0
	for id, ent := range r.dynamic {
		expired := !ent.expiresAt.IsZero() && !now.Before(ent.expiresAt)
		if !expired && r.cache != nil {
			if _, err := r.cache.GetRoute(ctx, HeartbeatKeyPrefix+id); err != nil {
				expired = true
			}
		}
		if expired {
			delete(r.dynamic, id)
			evicted++
		}
	}
	if evicted > 0 {
		r.bumpAndSwapLocked(ctx)
	}
	return evicted
}

// SyncUserFromRepo loads mcp_servers, mcp_tool_cache, and user_packages for userID
// from the single-source-of-truth Repository, precompiles all tool schemas, and
// atomically swaps the RegistrySnapshot.
func (r *Registry) SyncUserFromRepo(ctx context.Context, userID string) (*RegistrySnapshot, error) {
	if r.repo == nil {
		return r.Snapshot(), nil
	}
	servers, err := r.repo.ListMCPServers(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list mcp_servers for %q: %w", userID, err)
	}
	cachedTools, err := r.repo.ListMCPToolCache(ctx, userID, "")
	if err != nil {
		return nil, fmt.Errorf("list mcp_tool_cache for %q: %w", userID, err)
	}
	toolsByServer := make(map[string][]seams.MCPToolCacheEntry, len(servers))
	for _, entry := range cachedTools {
		toolsByServer[entry.ServerID] = append(toolsByServer[entry.ServerID], entry)
	}

	pkgsMap := make(map[string]seams.UserPackage)
	if ps, ok := r.repo.(seams.PackageStore); ok && ps != nil {
		if pkgs, pErr := ps.ListUserPackages(ctx, userID); pErr == nil {
			for _, pkg := range pkgs {
				pkgsMap[pkg.UserID+":"+pkg.PackageID] = pkg
			}
		}
	}

	var compiled []*CompiledTool
	for _, srv := range servers {
		if !srv.Enabled {
			continue
		}
		tenantScope := strings.ToUpper(strings.TrimSpace(srv.TenantScope))
		if tenantScope == "" {
			tenantScope = "USER"
		}
		placement := strings.ToUpper(strings.TrimSpace(srv.Placement))
		if placement == "" || placement == "AUTO" {
			if strings.EqualFold(srv.Transport, "STDIO") {
				placement = "LOCAL_DAEMON"
			} else {
				placement = "CLOUD_GATEWAY"
			}
		}
		for _, tc := range toolsByServer[srv.ServerID] {
			if strings.TrimSpace(tc.ToolName) == "" {
				continue
			}
			inVal, _ := CompileSchema(srv.Name+"."+tc.ToolName+".input", tc.InputSchemaJSON)
			outVal, _ := CompileSchema(srv.Name+"."+tc.ToolName+".output", tc.OutputSchemaJSON)

			var readOnly, destructive bool
			if len(bytes.TrimSpace(tc.AnnotationsJSON)) > 0 {
				var ann struct {
					ReadOnlyHint    bool `json:"readOnlyHint"`
					DestructiveHint bool `json:"destructiveHint"`
				}
				if json.Unmarshal(tc.AnnotationsJSON, &ann) == nil {
					readOnly = ann.ReadOnlyHint
					destructive = ann.DestructiveHint
				}
			}

			compiled = append(compiled, &CompiledTool{
				PluginID:    srv.Name,
				PluginName:  srv.Name,
				ServerID:    srv.ServerID,
				TenantScope: tenantScope,
				OwnerUserID: srv.UserID,
				Transport:   strings.ToUpper(strings.TrimSpace(srv.Transport)),
				Placement:   srv.WithMarketPlacement(placement),
				EndpointURL: srv.EndpointURL,
				Contract: pluginv1.ToolContract{
					Name:            tc.ToolName,
					Description:     tc.Description,
					InputSchema:     append(json.RawMessage(nil), tc.InputSchemaJSON...),
					OutputSchema:    append(json.RawMessage(nil), tc.OutputSchemaJSON...),
					ReadOnlyHint:    readOnly,
					DestructiveHint: destructive,
				},
				InputValidator:  inVal,
				OutputValidator: outVal,
			})
		}
	}

	r.mu.Lock()
	r.repoData[userID] = &userRepoSnapshot{
		tools:    compiled,
		packages: pkgsMap,
	}
	r.rebuildAndSwapLocked()
	snap := r.snap.Load()
	r.mu.Unlock()
	return snap, nil
}

// BumpVersion increments the registry version, broadcasts it to Redis (rt:plugin:ver),
// and rebuilds the in-memory snapshot. Implements market.RegistryVersionBumper.
func (r *Registry) BumpVersion(ctx context.Context) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cache != nil {
		if raw, err := r.cache.GetRoute(ctx, VersionKey); err == nil {
			if remote, pErr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); pErr == nil && remote > r.version {
				r.version = remote
			}
		}
	}
	ver := r.bumpAndSwapLocked(ctx)
	return ver, nil
}

// CheckRemoteVersion inspects rt:plugin:ver in Redis/cache and reports whether another
// replica bumped the registry version ahead of this instance's current snapshot.
func (r *Registry) CheckRemoteVersion(ctx context.Context) (bool, int64) {
	if r.cache == nil {
		return false, r.Snapshot().Version
	}
	raw, err := r.cache.GetRoute(ctx, VersionKey)
	if err != nil {
		return false, r.Snapshot().Version
	}
	remote, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return false, r.Snapshot().Version
	}
	cur := r.Snapshot().Version
	return remote > cur, remote
}

// StartSyncLoop runs periodic heartbeat expiry eviction and cross-replica version polling
// until ctx is cancelled.
func (r *Registry) StartSyncLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.EvictExpired(ctx)
				if behind, remoteVer := r.CheckRemoteVersion(ctx); behind {
					r.mu.Lock()
					users := make([]string, 0, len(r.repoData))
					for uid := range r.repoData {
						users = append(users, uid)
					}
					if remoteVer > r.version {
						r.version = remoteVer
					}
					r.mu.Unlock()
					for _, uid := range users {
						_, _ = r.SyncUserFromRepo(ctx, uid)
					}
				}
			}
		}
	}()
}

func (r *Registry) nowUTC() time.Time {
	if r.now != nil {
		return r.now().UTC()
	}
	return time.Now().UTC()
}

// bumpAndSwapLocked increments version, writes rt:plugin:ver, and swaps snapshot.
// Caller holds r.mu.
func (r *Registry) bumpAndSwapLocked(ctx context.Context) int64 {
	r.version++
	ver := r.version
	if r.cache != nil {
		_ = r.cache.SetRoute(ctx, VersionKey, strconv.FormatInt(ver, 10), versionKeyTTL)
	}
	r.rebuildAndSwapLocked()
	return ver
}

// rebuildAndSwapLocked constructs a brand-new immutable RegistrySnapshot and publishes it
// via atomic.Pointer.Store(). Caller holds r.mu.
func (r *Registry) rebuildAndSwapLocked() {
	now := r.nowUTC()
	toolsByTarget := make(map[string][]*CompiledTool)
	hooksByEvent := make(map[string][]registeredHook)
	packages := make(map[string]seams.UserPackage)
	dynamicIDs := make(map[string]bool)

	seenTool := make(map[string]bool)
	addTool := func(t *CompiledTool) {
		if t == nil {
			return
		}
		dedupKey := strings.ToLower(t.TenantScope + "|" + t.OwnerUserID + "|" + t.ServerID + "|" + t.PluginID + "|" + t.Contract.Name)
		if seenTool[dedupKey] {
			return
		}
		seenTool[dedupKey] = true

		// Index by primary "<plugin>.<tool>" key and also "<server_id>.<tool>" if distinct.
		primaryKey := canonicalTargetKey(t.PluginID, t.Contract.Name)
		toolsByTarget[primaryKey] = append(toolsByTarget[primaryKey], t)
		if t.ServerID != "" && !strings.EqualFold(t.ServerID, t.PluginID) {
			srvKey := canonicalTargetKey(t.ServerID, t.Contract.Name)
			toolsByTarget[srvKey] = append(toolsByTarget[srvKey], t)
		}
	}

	// 1. Add persistent repo-synced tools & packages (deterministic user order).
	userIDs := make([]string, 0, len(r.repoData))
	for uid := range r.repoData {
		userIDs = append(userIDs, uid)
	}
	sort.Strings(userIDs)
	for _, uid := range userIDs {
		us := r.repoData[uid]
		for _, t := range us.tools {
			addTool(t)
		}
		for k, pkg := range us.packages {
			packages[k] = pkg
		}
	}

	// 2. Add active non-expired dynamic plugins (deterministic pluginID order).
	pluginIDs := make([]string, 0, len(r.dynamic))
	for pid := range r.dynamic {
		pluginIDs = append(pluginIDs, pid)
	}
	sort.Strings(pluginIDs)
	for _, pid := range pluginIDs {
		ent := r.dynamic[pid]
		if !ent.expiresAt.IsZero() && !now.Before(ent.expiresAt) {
			continue
		}
		dynamicIDs[pid] = true
		for _, t := range ent.tools {
			addTool(t)
		}
		for _, h := range ent.hooks {
			ev := strings.ToLower(strings.TrimSpace(h.Event))
			if ev == "" {
				continue
			}
			owner := strings.TrimSpace(ent.req.OwnerUserID)
			if strings.EqualFold(strings.TrimSpace(ent.req.TenantScope), "GLOBAL") {
				owner = ""
			}
			hooksByEvent[ev] = append(hooksByEvent[ev], registeredHook{h, pid, owner})
		}
	}

	next := &RegistrySnapshot{
		Version:       r.version,
		BuiltAt:       now,
		ToolsByTarget: toolsByTarget,
		hooksByEvent:  hooksByEvent,
		Packages:      packages,
		DynamicIDs:    dynamicIDs,
	}
	r.snap.Store(next)
}

// ParseTarget splits a unified plugin target ("crm.lookup", "mcp.github.list_issues",
// "github:list_issues", "github/list_issues") into (pluginID, toolName).
func ParseTarget(target, explicitPlugin, explicitTool string) (pluginID, toolName string) {
	if p := strings.TrimSpace(explicitPlugin); p != "" {
		if t := strings.TrimSpace(explicitTool); t != "" {
			return p, t
		}
	}
	trimmed := strings.TrimSpace(target)
	trimmed = strings.TrimPrefix(trimmed, "mcp.")
	if idx := strings.IndexAny(trimmed, ".:/"); idx > 0 && idx+1 < len(trimmed) {
		return strings.TrimSpace(trimmed[:idx]), strings.TrimSpace(trimmed[idx+1:])
	}
	if p := strings.TrimSpace(explicitPlugin); p != "" {
		return p, trimmed
	}
	return "", trimmed
}

func canonicalTargetKey(pluginID, toolName string) string {
	return strings.ToLower(strings.TrimSpace(pluginID)) + "." + strings.ToLower(strings.TrimSpace(toolName))
}
