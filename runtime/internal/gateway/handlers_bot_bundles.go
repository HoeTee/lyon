package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/king-ly01/lyon-core/internal/core"
	"github.com/king-ly01/lyon-core/internal/market"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type BotBundleView struct {
	ToolPermissions   *map[string]string `json:"tool_permissions,omitempty"`
	PlacementOverride string             `json:"placement_override,omitempty"`
	ID                string             `json:"id"`
	Kind              string             `json:"kind"`
	DisplayName       string             `json:"display_name"`
	Description       string             `json:"description"`
	Version           string             `json:"version"`
	Isolated          bool               `json:"isolated"`
	ToolsCount        int                `json:"tools_count"`
	ToolNames         []string           `json:"tool_names,omitempty"`
	core.BundleBinding
	packageID string
	alias     string
	backed    bool
}

type botBundlesResponse struct {
	BotID     string          `json:"bot_id"`
	Mounted   []BotBundleView `json:"mounted"`
	Available []BotBundleView `json:"available"`
	Bundle    *BotBundleView  `json:"bundle,omitempty"`
}

type bundlePool struct {
	bot *seams.Bot
	core.BotBundles
	views   map[string]BotBundleView
	aliases map[string]string
}

func (p *bundlePool) add(id, name, desc, version, pkg string, aliases ...string) {
	prefix, raw, _ := strings.Cut(id, ":")
	kind := prefix
	if kind == "pkg" {
		kind = "package"
	}
	p.views[id] = BotBundleView{ID: id, Kind: kind, DisplayName: cmp.Or(name, raw), Description: desc, Version: version, Isolated: true, packageID: pkg}
	if len(aliases) > 0 {
		v := p.views[id]
		v.alias = aliases[0]
		v.backed = true
		p.views[id] = v
	}
	for _, key := range append(aliases, raw, id) {
		if key == "" {
			continue
		}
		if old, ok := p.aliases[key]; ok && old != id {
			p.aliases[key] = ""
		} else {
			p.aliases[key] = id
		}
	}
}

func (s *PublicServer) bundlePool(ctx context.Context, uid, bid string) (*bundlePool, error) {
	bot, err := s.repo.GetBot(ctx, uid, bid)
	if err != nil {
		return nil, err
	}
	state, err := core.LoadBotBundles(ctx, s.repo, bot)
	if err != nil {
		return nil, err
	}
	p := &bundlePool{bot: bot, BotBundles: state, views: map[string]BotBundleView{}, aliases: map[string]string{}}
	if idx, e := market.LoadIndex(s.pluginsDir); e == nil {
		for _, v := range idx.Presets {
			if v.Builtin {
				p.add("pkg:"+v.ID, v.DisplayName, v.Description, v.Version, "")
			}
		}
	}
	if store, ok := s.repo.(seams.PackageStore); ok {
		packages, err := store.ListUserPackages(ctx, uid)
		if err != nil {
			return nil, err
		}
		for _, v := range packages {
			id := "pkg:" + v.PackageID
			p.add(id, v.DisplayName, p.views[id].Description, v.Version, "")
		}
	}
	if snapshot := s.pluginRegistry.Snapshot(); snapshot != nil {
		for _, tools := range snapshot.ToolsByTarget {
			for _, tool := range tools {
				if !tool.Dynamic || !tool.VisibleTo(uid) {
					continue
				}
				id := "pkg:" + tool.PluginID
				if _, ok := p.views[id]; !ok {
					p.add(id, tool.PluginName, "", "", "")
				}
				v := p.views[id]
				v.ToolNames = append(v.ToolNames, tool.PluginID+"."+tool.Contract.Name)
				p.views[id] = v
			}
		}
	}
	skills, err := s.repo.ListSkills(ctx, uid)
	if err != nil {
		return nil, err
	}
	for _, v := range skills {
		p.add("skill:"+v.SkillID, v.Name, cmp.Or(v.Description, v.Summary), v.Version, v.PackageID, v.Slug, "skill:"+v.Slug)
	}
	servers, err := s.repo.ListMCPServers(ctx, uid)
	if err != nil {
		return nil, err
	}
	for _, v := range servers {
		p.add("mcp:"+v.ServerID, v.Name, "", "", v.PackageID, v.Name, "mcp:"+v.Name)
	}
	// Older session and workspace catalogs have names but no mcp_servers row.
	legacy := func(name, tool string) {
		if name == "" {
			return
		}
		id := "mcp:" + name
		if _, exists := p.aliases[id]; !exists {
			p.add(id, name, "", "", "")
		}
		v, ok := p.views[id]
		if !ok || v.backed {
			return
		}
		if tool != "" {
			v.ToolNames = append(v.ToolNames, tool)
		}
		p.views[id] = v
	}
	bindings, err := s.repo.ListMCPBindings(ctx, uid, bot.SessionID)
	if err != nil {
		return nil, err
	}
	for _, binding := range bindings {
		if binding.Enabled {
			legacy(binding.Name, "")
		}
	}
	if store, ok := s.repo.(seams.PackageStore); ok && s.cacheExt != nil {
		workspaces, err := store.ListWorkspacesByUser(ctx, uid)
		if err != nil {
			return nil, err
		}
		for _, ws := range workspaces {
			raw, err := s.cacheExt.GetToolCatalog(ctx, ws.WorkspaceID)
			if err != nil {
				continue
			}
			var catalog []daemonCatalogToolEntry
			if json.Unmarshal(raw, &catalog) != nil {
				continue
			}
			for _, t := range catalog {
				legacy(t.Server, t.Name)
			}
		}
	}
	tools, err := s.repo.ListMCPToolCache(ctx, uid, "")
	if err != nil {
		return nil, err
	}
	for _, t := range tools {
		id := "mcp:" + t.ServerID
		v, ok := p.views[id]
		if !ok {
			continue
		}
		name := "mcp." + v.DisplayName + "." + t.ToolName
		v.ToolNames = append(v.ToolNames, name)
		p.views[id] = v
		if pkg, ok := p.views["pkg:"+v.packageID]; ok {
			pkg.ToolNames = append(pkg.ToolNames, name)
			p.views[pkg.ID] = pkg
		}
	}
	for key := range p.Explicit {
		if _, ok := p.aliases[key]; ok {
			continue
		}
		id := key
		if !strings.HasPrefix(key, "pkg:") && !strings.HasPrefix(key, "skill:") && !strings.HasPrefix(key, "mcp:") {
			id = "pkg:" + key
		}
		p.add(id, "", "", "", "")
	}
	return p, nil
}

func (p *bundlePool) response(updated string) botBundlesResponse {
	out := botBundlesResponse{BotID: p.bot.BotID, Mounted: []BotBundleView{}, Available: []BotBundleView{}}
	for _, id := range slices.Sorted(maps.Keys(p.views)) {
		v := p.views[id]
		v.BundleBinding = p.Binding(id, v.packageID, v.alias)
		if v.Kind == "mcp" && v.backed {
			srv := p.Servers[strings.TrimPrefix(id, "mcp:")]
			rules := map[string]string{}
			if json.Unmarshal(srv.ToolPermissionsJSON, &rules) != nil || rules == nil {
				rules = map[string]string{}
			}
			v.ToolPermissions = &rules
			v.PlacementOverride = srv.PlacementOverride
		}
		slices.Sort(v.ToolNames)
		v.ToolNames = slices.Compact(v.ToolNames)
		v.ToolsCount = len(v.ToolNames)
		if v.Enabled {
			out.Mounted = append(out.Mounted, v)
		} else {
			out.Available = append(out.Available, v)
		}
		if id == updated {
			out.Bundle = &v
		}
	}
	return out
}

func (s *PublicServer) handleListBotBundles(w http.ResponseWriter, r *http.Request) {
	principal, _ := principalFromContext(r.Context())
	pool, err := s.bundlePool(r.Context(), principal.UserID, r.PathValue("bid"))
	if err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, 200, pool.response(""))
}

func (s *PublicServer) handlePutBotBundle(w http.ResponseWriter, r *http.Request) {
	principal, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(principal); err != nil {
		mapError(w, r, err)
		return
	}
	key := r.PathValue("bundle_id")
	if key == "" || strings.TrimSpace(key) != key || !utf8.ValidString(key) || utf8.RuneCountInString(key) > 256 || strings.ContainsAny(key, "/\\") || strings.IndexFunc(key, unicode.IsControl) >= 0 {
		writeError(w, r, 400, "INVALID", "Invalid bundle ID")
		return
	}
	var req struct {
		Enabled       *bool      `json:"enabled"`
		Mode          *string    `json:"mode"`
		DisabledTools *[]*string `json:"disabled_tools"`
	}
	mode := "ATTACHED"
	req.Mode = &mode
	req.DisabledTools = new([]*string)
	if err := decodeStrictJSON(r, &req, false); err != nil || req.Enabled == nil || req.Mode == nil || req.DisabledTools == nil || (mode != "ATTACHED" && mode != "PINNED_ALWAYS" && mode != "DISABLED") {
		writeError(w, r, 400, "INVALID", "Expected enabled and optional mode and disabled_tools")
		return
	}
	var disabled []string
	for _, name := range *req.DisabledTools {
		if name == nil || strings.TrimSpace(*name) == "" {
			writeError(w, r, 400, "INVALID", "Expected nonempty tool names")
			return
		}
		disabled = append(disabled, strings.TrimSpace(*name))
	}
	pool, err := s.bundlePool(r.Context(), principal.UserID, r.PathValue("bid"))
	if err != nil {
		mapError(w, r, err)
		return
	}
	id := pool.aliases[key]
	if _, ok := pool.views[key]; ok {
		id = key
	}
	if id == "" {
		mapError(w, r, seams.ErrNotFound)
		return
	}
	v := core.BundleBinding{Enabled: *req.Enabled, Mode: mode, DisabledTools: disabled}.Normalized()
	kind, raw, _ := strings.Cut(id, ":")
	var skill *seams.BotSkillBinding
	var server *seams.BotMCPBinding
	switch kind {
	case "skill":
		if !pool.views[id].backed {
			break
		}
		bind := pool.Skills[raw]
		bind.SkillID = raw
		bind.Mode = v.Mode
		skill = &bind
	case "mcp":
		if !pool.views[id].backed {
			break
		}
		if pool.Binding(id, pool.views[id].packageID, pool.views[id].alias).Inherited && v.Enabled && *req.DisabledTools != nil {
			writeError(w, r, 409, "CONFLICT", "edit inherited tools on the package or mount the server directly first")
			return
		}
		bind := pool.Servers[raw]
		bind.ServerID = raw
		bind.Enabled = v.Enabled
		bind.DisabledTools = v.DisabledTools
		server = &bind
	}
	if err := s.saveBundle(r.Context(), pool.bot, id, v, skill, server, pool.views[id].alias); err != nil {
		mapError(w, r, err)
		return
	}
	pool.Explicit = core.ParseBotBundleBindings(pool.bot.ProfileJSON)
	writeJSON(w, 200, pool.response(id))
}

func (s *PublicServer) saveBundle(ctx context.Context, bot *seams.Bot, id string, v core.BundleBinding, skill *seams.BotSkillBinding, server *seams.BotMCPBinding, aliases ...string) error {
	principal, _ := principalFromContext(ctx)
	if err := s.requireHumanOrigin(principal); err != nil {
		return err
	}
	var profile, entries map[string]json.RawMessage
	if json.Unmarshal(bot.ProfileJSON, &profile) != nil || profile == nil {
		return seams.ErrConflict
	}
	if raw := profile["bundles"]; len(raw) > 0 && json.Unmarshal(raw, &entries) != nil {
		return seams.ErrConflict
	}
	if entries == nil {
		entries = map[string]json.RawMessage{}
	}
	kind, raw, _ := strings.Cut(id, ":")
	delete(entries, raw)
	for _, alias := range aliases {
		if alias != "" {
			delete(entries, alias)
			delete(entries, kind+":"+alias)
		}
	}
	v.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	entries[id], _ = json.Marshal(v.Normalized())
	profile["bundles"], _ = json.Marshal(entries)
	next, err := json.Marshal(profile)
	if err != nil {
		return err
	}
	if err = s.repo.SaveBotBundle(ctx, *bot, next, skill, server); err != nil {
		return err
	}
	bot.ProfileJSON = next
	s.appendSessionFeed(ctx, bot.UserID, bot.SessionID, "bot.updated", map[string]any{"bot_id": bot.BotID, "thread_id": bot.ThreadID, "slug": bot.Slug})
	return nil
}
