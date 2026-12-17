package config

import (
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// CachedModelInfo represents a model entry stored in the supplier model cache.
type CachedModelInfo struct {
	ID      string `json:"id"`
	OwnedBy string `json:"owned_by,omitempty"`
}

// EndpointModelCache stores cached models and metadata for a canonical endpoint.
type EndpointModelCache struct {
	Endpoint  string            `json:"endpoint"`
	Provider  string            `json:"provider,omitempty"`
	Profile   string            `json:"profile,omitempty"`
	Models    []CachedModelInfo `json:"models"`
	UpdatedAt time.Time         `json:"updated_at"`
}

// ModelCache stores cached supplier models keyed by canonical endpoint URL.
type ModelCache struct {
	Endpoints map[string]EndpointModelCache `json:"endpoints"`
}

// CanonicalModelEndpoint normalizes a provider base URL for model cache indexing.
func CanonicalModelEndpoint(rawBaseURL string) string {
	raw := strings.TrimSpace(rawBaseURL)
	if raw == "" {
		return ""
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") && !strings.HasPrefix(raw, "/") {
		raw = "//" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "" && u.Host == "") {
		return ""
	}
	base := strings.ToLower(u.Host)
	if u.Scheme != "" {
		base = strings.ToLower(u.Scheme) + "://" + base
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	for {
		previous := path
		for _, suffix := range []string{"/chat/completions", "/responses", "/models"} {
			if n := len(path) - len(suffix); n >= 0 && strings.EqualFold(path[n:], suffix) {
				path = strings.TrimRight(path[:n], "/")
			}
		}
		if path == previous {
			return base + path
		}
	}
}

var modelCacheMu sync.Mutex

// LoadModelCache reads model-cache.json from ConfigDir under lock.
// A missing file returns an empty initialized ModelCache.
func LoadModelCache() (*ModelCache, error) {
	return accessModelCache(nil)
}

func accessModelCache(update func(*ModelCache)) (*ModelCache, error) {
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()

	dir, err := ConfigDir()
	if err != nil {
		return nil, err
	}
	if err := EnsureDir(dir); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, ".model-cache.lock"), os.O_CREATE|os.O_RDWR, FileMode)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EINTR) {
			return nil, err
		}
	}
	defer func() {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	}()

	path := filepath.Join(dir, "model-cache.json")
	cache := &ModelCache{}
	data, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(data, cache); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if cache.Endpoints == nil {
		cache.Endpoints = make(map[string]EndpointModelCache)
	}
	if update == nil {
		return cache, nil
	}
	update(cache)
	data, err = json.MarshalIndent(cache, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if err := WriteFileSecure(path, data); err != nil {
		return nil, err
	}
	return cache, nil
}

// MergeEndpointModels append-only merges discovered models into the cached entry
// for CanonicalModelEndpoint(baseURL) and persists model-cache.json with 0600 permissions.
func MergeEndpointModels(baseURL, provider, profileName string, discovered []CachedModelInfo) (*EndpointModelCache, error) {
	endpoint := CanonicalModelEndpoint(baseURL)
	if endpoint == "" {
		return nil, errors.New("empty model endpoint")
	}
	cache, err := accessModelCache(func(cache *ModelCache) {
		entry := cache.Endpoints[endpoint]
		entry.Endpoint = endpoint
		if p := strings.TrimSpace(provider); p != "" {
			entry.Provider = p
		}
		if prof := strings.TrimSpace(profileName); prof != "" {
			entry.Profile = prof
		}
		owners := make(map[string]string, len(entry.Models)+len(discovered))
		mergeModel := func(m CachedModelInfo) {
			id := strings.TrimSpace(m.ID)
			if id == "" {
				return
			}
			owner := strings.TrimSpace(m.OwnedBy)
			if _, exists := owners[id]; !exists || owner != "" {
				owners[id] = owner
			}
		}
		for _, model := range entry.Models {
			mergeModel(model)
		}
		for _, model := range discovered {
			mergeModel(model)
		}
		entry.Models = make([]CachedModelInfo, 0, len(owners))
		for _, id := range slices.Sorted(maps.Keys(owners)) {
			entry.Models = append(entry.Models, CachedModelInfo{ID: id, OwnedBy: owners[id]})
		}
		entry.UpdatedAt = time.Now().UTC()
		cache.Endpoints[endpoint] = entry
	})
	if err != nil {
		return nil, err
	}
	entry := cache.Endpoints[endpoint]
	entry.Models = slices.Clone(entry.Models)
	return &entry, nil
}

// ModelsForEndpoint returns a copy of the cached models for baseURL.
func (c *ModelCache) ModelsForEndpoint(baseURL string) []CachedModelInfo {
	if c == nil || c.Endpoints == nil {
		return nil
	}
	return slices.Clone(c.Endpoints[CanonicalModelEndpoint(baseURL)].Models)
}

// IsStale reports whether the cached entry for baseURL is missing, expired, or invalid.
func (c *ModelCache) IsStale(baseURL string, ttl time.Duration) bool {
	if c == nil || c.Endpoints == nil || ttl <= 0 {
		return true
	}
	entry, ok := c.Endpoints[CanonicalModelEndpoint(baseURL)]
	return !ok || entry.UpdatedAt.IsZero() || time.Since(entry.UpdatedAt) >= ttl
}

// HasAnyStale reports whether any non-empty canonical endpoint in endpoints is stale.
func (c *ModelCache) HasAnyStale(endpoints []string, ttl time.Duration) bool {
	for _, endpoint := range endpoints {
		if CanonicalModelEndpoint(endpoint) == "" {
			continue
		}
		if c.IsStale(endpoint, ttl) {
			return true
		}
	}
	return false
}
