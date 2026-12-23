package openai

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/model"
	"github.com/king-ly01/lyon-core/internal/netguard"
	"github.com/king-ly01/lyon-core/internal/seams"
)

const modelsVersionRouteKey = "lyon:models:ver"

type dynamicEntry struct {
	info          seams.ModelInfo
	userID        string
	scope         string
	adapter       *Adapter
	upstreamModel string
}

// DynamicRegistry wraps a base env-configured ModelProvider with PostgreSQL-backed
// user/global providers & models (AES-256-GCM encrypted at rest) and cross-replica hot reload.
type DynamicRegistry struct {
	base  seams.ModelProvider
	store seams.PlatformStore
	box   *secretbox.Box
	cache seams.CacheAndSignal

	mu          sync.RWMutex
	version     string
	lastSync    time.Time
	loaded      bool
	globalOrder []string
	globalMap   map[string]dynamicEntry
	userOrder   map[string][]string
	userMap     map[string]map[string]dynamicEntry
	globalDef   string
	userDef     map[string]string
}

var (
	_ seams.ModelProvider           = (*DynamicRegistry)(nil)
	_ seams.ReloadableModelProvider = (*DynamicRegistry)(nil)
)

// NewDynamicRegistry creates a hot-reloadable multi-provider ModelProvider.
func NewDynamicRegistry(base seams.ModelProvider, repo seams.Repository, box *secretbox.Box, cache seams.CacheAndSignal) *DynamicRegistry {
	var ps seams.PlatformStore
	if p, ok := repo.(seams.PlatformStore); ok {
		ps = p
	}
	return &DynamicRegistry{
		base:      base,
		store:     ps,
		box:       box,
		cache:     cache,
		globalMap: make(map[string]dynamicEntry),
		userOrder: make(map[string][]string),
		userMap:   make(map[string]map[string]dynamicEntry),
		userDef:   make(map[string]string),
	}
}

// NotifyReload forces an immediate reload on this replica and bumps the shared Redis version
// so peer Control Plane replicas refresh on their next request (within 1s, zero restart).
func (d *DynamicRegistry) NotifyReload(ctx context.Context) error {
	ver := uuid.NewString()
	if d.cache != nil {
		_ = d.cache.SetRoute(ctx, modelsVersionRouteKey, ver, 24*time.Hour)
	}
	return d.reload(ctx, ver)
}

func (d *DynamicRegistry) ensureFresh(ctx context.Context) {
	if d.store == nil {
		return
	}
	d.mu.RLock()
	needCheck := !d.loaded || time.Since(d.lastSync) > time.Second
	curVer := d.version
	d.mu.RUnlock()
	if !needCheck {
		return
	}
	remoteVer := curVer
	if d.cache != nil {
		if v, err := d.cache.GetRoute(ctx, modelsVersionRouteKey); err == nil && v != "" {
			remoteVer = v
		}
	}
	if !d.loaded || remoteVer != curVer {
		_ = d.reload(ctx, remoteVer)
		return
	}
	d.mu.Lock()
	d.lastSync = time.Now()
	d.mu.Unlock()
}

func (d *DynamicRegistry) reload(ctx context.Context, ver string) error {
	if d.store == nil {
		return nil
	}
	providers, err := d.store.ListLLMProviders(ctx, "", true)
	if err != nil {
		return err
	}
	models, err := d.store.ListLLMModels(ctx, "", true)
	if err != nil {
		return err
	}

	provByID := make(map[string]seams.LLMProvider, len(providers))
	clientsByProv := make(map[string]*model.Client, len(providers))
	for _, p := range providers {
		provByID[p.ProviderID] = p
		apiKey := ""
		if p.APIKeyEnc != "" && d.box != nil {
			if pt, err := d.box.Decrypt(p.APIKeyEnc); err == nil {
				apiKey = pt
			}
		}
		c := model.NewClient(p.BaseURL, apiKey, cmp.Or(p.APIType, "chat"), "en")
		if p.Scope != "GLOBAL" && !strings.EqualFold(strings.TrimSpace(os.Getenv("ALLOW_PRIVATE_LLM_ENDPOINTS")), "true") {
			c.HTTPClient = netguard.NewSSRFProtectedClient(5*time.Minute, nil)
		}
		clientsByProv[p.ProviderID] = c
	}

	globalMap := make(map[string]dynamicEntry)
	var globalOrder []string
	userMap := make(map[string]map[string]dynamicEntry)
	userOrder := make(map[string][]string)
	globalDef := ""
	userDef := make(map[string]string)

	for _, m := range models {
		p, ok := provByID[m.ProviderID]
		if !ok || !p.Enabled || !m.Enabled {
			continue
		}
		c := clientsByProv[m.ProviderID]
		info := seams.ModelInfo{
			ID:            m.ModelID,
			Provider:      p.Slug,
			API:           cmp.Or(p.APIType, "chat"),
			DisplayName:   cmp.Or(m.DisplayName, m.UpstreamModel),
			ProviderID:    p.ProviderID,
			ProviderName:  p.Name,
			UpstreamModel: m.UpstreamModel,
			ContextWindow: m.ContextWindow,
			IsDefault:     m.IsDefault,
			Scope:         m.Scope,
			Source:        "db",
			KeyHint:       p.KeyHint,
		}
		ad := NewAdapter(c, ModelEntry{
			Info:          info,
			Client:        c,
			UpstreamModel: m.UpstreamModel,
		})
		ent := dynamicEntry{
			info:          info,
			userID:        m.UserID,
			scope:         m.Scope,
			adapter:       ad,
			upstreamModel: m.UpstreamModel,
		}
		if m.Scope == "GLOBAL" {
			if _, exists := globalMap[m.ModelID]; !exists {
				globalOrder = append(globalOrder, m.ModelID)
			}
			globalMap[m.ModelID] = ent
			if m.IsDefault {
				globalDef = m.ModelID
			}
		} else {
			if userMap[m.UserID] == nil {
				userMap[m.UserID] = make(map[string]dynamicEntry)
			}
			if _, exists := userMap[m.UserID][m.ModelID]; !exists {
				userOrder[m.UserID] = append(userOrder[m.UserID], m.ModelID)
			}
			userMap[m.UserID][m.ModelID] = ent
			if m.IsDefault {
				userDef[m.UserID] = m.ModelID
			}
		}
	}

	d.mu.Lock()
	d.version = ver
	d.lastSync = time.Now()
	d.loaded = true
	d.globalOrder = globalOrder
	d.globalMap = globalMap
	d.userOrder = userOrder
	d.userMap = userMap
	d.globalDef = globalDef
	d.userDef = userDef
	d.mu.Unlock()
	return nil
}

// DefaultModelForUser returns the active default model ID for userID
// (user default > global default > first connected user model > first global model > base).
func (d *DynamicRegistry) DefaultModelForUser(ctx context.Context, userID string) string {
	d.ensureFresh(ctx)
	d.mu.RLock()
	if id := d.preferredDBModelLocked(userID); id != "" {
		d.mu.RUnlock()
		return id
	}
	d.mu.RUnlock()
	if list, err := d.baseList(ctx, userID); err == nil && len(list) > 0 {
		return list[0].ID
	}
	return ""
}

func (d *DynamicRegistry) preferredDBModelLocked(userID string) string {
	if id := d.userDef[userID]; id != "" {
		return id
	}
	if d.globalDef != "" {
		return d.globalDef
	}
	if len(d.userOrder[userID]) > 0 {
		return d.userOrder[userID][0]
	}
	if len(d.globalOrder) > 0 {
		return d.globalOrder[0]
	}
	return ""
}

func (d *DynamicRegistry) baseList(ctx context.Context, userID string) ([]seams.ModelInfo, error) {
	if d.base == nil {
		return nil, nil
	}
	return d.base.ListModels(ctx, userID)
}

// ListModels returns merged models visible to userID: user private > global shared > env default.
func (d *DynamicRegistry) ListModels(ctx context.Context, userID string) ([]seams.ModelInfo, error) {
	d.ensureFresh(ctx)
	d.mu.RLock()
	seen := make(map[string]bool)
	var out []seams.ModelInfo
	activeDef := d.preferredDBModelLocked(userID)

	for _, id := range d.userOrder[userID] {
		ent := d.userMap[userID][id]
		info := ent.info
		info.IsDefault = (activeDef == info.ID)
		out = append(out, info)
		seen[info.ID] = true
	}
	for _, id := range d.globalOrder {
		if seen[id] {
			continue
		}
		ent := d.globalMap[id]
		info := ent.info
		info.IsDefault = (activeDef == info.ID)
		out = append(out, info)
		seen[info.ID] = true
	}
	d.mu.RUnlock()

	if d.base != nil {
		baseModels, err := d.base.ListModels(ctx, userID)
		if err == nil {
			for i, bm := range baseModels {
				if seen[bm.ID] {
					continue
				}
				if bm.Source == "" {
					bm.Source = "env"
				}
				if bm.ProviderName == "" {
					bm.ProviderName = "env-default"
				}
				if bm.ContextWindow == 0 {
					bm.ContextWindow = 128000
				}
				if activeDef == "" && i == 0 {
					bm.IsDefault = true
				}
				out = append(out, bm)
			}
		}
	}
	return out, nil
}

// StreamChat routes to the matching user private, global shared, or base env model provider.
func (d *DynamicRegistry) StreamChat(ctx context.Context, req seams.ModelReq, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
	d.ensureFresh(ctx)
	modelID := strings.TrimSpace(req.Model)

	d.mu.RLock()
	if modelID == "" || strings.EqualFold(modelID, "default") {
		if def := d.preferredDBModelLocked(req.UserID); def != "" {
			modelID = def
		}
	}
	if um := d.userMap[req.UserID]; um != nil {
		if ent, ok := um[modelID]; ok {
			d.mu.RUnlock()
			req.Model = ent.info.ID
			return ent.adapter.StreamChat(ctx, req, onChunk)
		}
	}
	if ent, ok := d.globalMap[modelID]; ok {
		d.mu.RUnlock()
		req.Model = ent.info.ID
		return ent.adapter.StreamChat(ctx, req, onChunk)
	}
	d.mu.RUnlock()

	if d.base != nil {
		return d.base.StreamChat(ctx, req, onChunk)
	}
	return nil, fmt.Errorf("unknown model %q", req.Model)
}
