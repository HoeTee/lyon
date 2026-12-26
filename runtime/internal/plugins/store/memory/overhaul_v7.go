package memory

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/plugins/store/mcpconfig"
	"github.com/king-ly01/lyon-core/internal/seams"
)

var nonSlugRe = regexp.MustCompile(`[^a-z0-9_-]+`)

func normalizeSkillSlug(slug, name string) string {
	raw := strings.TrimSpace(strings.ToLower(cmp.Or(slug, name)))
	raw = nonSlugRe.ReplaceAllString(raw, "-")
	raw = strings.Trim(raw, "-")
	if raw == "" {
		return "skill-" + uuid.NewString()[:8]
	}
	return raw
}

func cloneStringSlice(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneSkill(sk seams.Skill) seams.Skill {
	sk.Environments = cloneStringSlice(sk.Environments)
	return sk
}

func cloneMCPServer(m seams.MCPServer) seams.MCPServer {
	m.CommandJSON = cloneBytes(m.CommandJSON)
	m.HeadersJSON = cloneBytes(m.HeadersJSON)
	return m
}

func cloneBotMCPBinding(b seams.BotMCPBinding) seams.BotMCPBinding {
	b.DisabledTools = cloneStringSlice(b.DisabledTools)
	b.ToolPermissionsJSON = cloneBytes(b.ToolPermissionsJSON)
	return b
}

func cloneMCPToolCache(e seams.MCPToolCacheEntry) seams.MCPToolCacheEntry {
	e.InputSchemaJSON = cloneBytes(e.InputSchemaJSON)
	e.OutputSchemaJSON = cloneBytes(e.OutputSchemaJSON)
	e.AnnotationsJSON = cloneBytes(e.AnnotationsJSON)
	return e
}

// --- M4: Expired bot dispatches ---

func (s *Store) ListExpiredBotDispatches(ctx context.Context, now time.Time, limit int) ([]seams.BotDispatch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.BotDispatch
	for _, d := range s.dispatches {
		if (d.Status == "QUEUED" || d.Status == "RUNNING") && d.DeadlineAt != nil && !d.DeadlineAt.After(now) {
			cp := d
			cp.DeadlineAt = cloneTimePtr(d.DeadlineAt)
			out = append(out, cp)
		}
	}
	slices.SortFunc(out, func(a, b seams.BotDispatch) int {
		if !a.DeadlineAt.Equal(*b.DeadlineAt) {
			return a.DeadlineAt.Compare(*b.DeadlineAt)
		}
		return cmp.Compare(a.DispatchID, b.DispatchID)
	})
	return limited(out, limit), nil
}

// --- M5: Skills v2 ---

func (s *Store) GetSkill(ctx context.Context, userID, idOrSlug string) (*seams.Skill, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var best *seams.Skill
	for _, sk := range s.skills {
		if sk.OwnerUserID != "" && sk.OwnerUserID != userID {
			continue
		}
		slug := normalizeSkillSlug(sk.Slug, sk.Name)
		if sk.SkillID == idOrSlug || slug == idOrSlug || strings.EqualFold(sk.Name, idOrSlug) {
			if best == nil || (best.OwnerUserID == "" && sk.OwnerUserID == userID) || sk.UpdatedAt.After(best.UpdatedAt) {
				cp := cloneSkill(*sk)
				cp.Slug = slug
				best = &cp
			}
		}
	}
	if best == nil {
		return nil, seams.ErrNotFound
	}
	return best, nil
}

func (s *Store) UpsertSkill(ctx context.Context, skill seams.Skill, authorKind, authorID string) (*seams.Skill, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	if skill.SkillID == "" {
		skill.SkillID = "sk_" + uuid.NewString()[:12]
	}
	skill.Slug = normalizeSkillSlug(skill.Slug, skill.Name)
	if skill.Version == "" {
		skill.Version = "1.0.0"
	}
	if skill.Description == "" {
		skill.Description = skill.Summary
	}
	if skill.Summary == "" {
		skill.Summary = skill.Description
	}
	if skill.ContentSHA == "" {
		skill.ContentSHA = sha256Hex([]byte(skill.BodyMD + "\n" + skill.Description + "\n" + skill.ArtifactURI))
	}
	if skill.ArtifactURI == "" {
		skill.ArtifactURI = "inline://skills/" + skill.Slug
	}
	if len(skill.Environments) == 0 {
		skill.Environments = []string{"CLOUD", "LOCAL"}
	}
	skill.Source = cmp.Or(skill.Source, "USER")
	skill.Status = cmp.Or(skill.Status, "ACTIVE")
	if prev, ok := s.skills[skill.SkillID]; ok {
		skill.CreatedAt = prev.CreatedAt
	} else if skill.CreatedAt.IsZero() {
		skill.CreatedAt = now
	}
	skill.UpdatedAt = now
	cp := cloneSkill(skill)
	s.skills[cp.SkillID] = &cp

	revs := s.skillRevisions[cp.SkillID]
	nextRev := len(revs) + 1
	revs = append(revs, seams.SkillRevision{
		SkillID:     cp.SkillID,
		Revision:    nextRev,
		AuthorKind:  cmp.Or(authorKind, "PERSON"),
		AuthorID:    authorID,
		Description: cp.Description,
		BodyMD:      cp.BodyMD,
		ContentSHA:  cp.ContentSHA,
		CreatedAt:   now,
	})
	s.skillRevisions[cp.SkillID] = revs
	ret := cloneSkill(cp)
	return &ret, nextRev, nil
}

func (s *Store) ListSkillRevisions(ctx context.Context, userID, skillID string) ([]seams.SkillRevision, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	sk, ok := s.skills[skillID]
	if !ok || (sk.OwnerUserID != "" && sk.OwnerUserID != userID) {
		return nil, seams.ErrNotFound
	}
	revs := s.skillRevisions[skillID]
	out := make([]seams.SkillRevision, len(revs))
	copy(out, revs)
	sort.Slice(out, func(i, j int) bool { return out[i].Revision > out[j].Revision })
	return out, nil
}

func (s *Store) RevertSkill(ctx context.Context, userID, skillID string, revision int, authorID string) (*seams.Skill, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sk, ok := s.skills[skillID]
	if !ok || (sk.OwnerUserID != "" && sk.OwnerUserID != userID) {
		return nil, seams.ErrNotFound
	}
	revs := s.skillRevisions[skillID]
	var target *seams.SkillRevision
	for i := range revs {
		if revs[i].Revision == revision {
			target = &revs[i]
			break
		}
	}
	if target == nil {
		return nil, seams.ErrNotFound
	}
	now := s.currentTime()
	sk.Description = target.Description
	sk.Summary = target.Description
	sk.BodyMD = target.BodyMD
	sk.ContentSHA = target.ContentSHA
	sk.Status = "ACTIVE"
	sk.Enabled = true
	sk.UpdatedAt = now
	nextRev := len(revs) + 1
	s.skillRevisions[skillID] = append(revs, seams.SkillRevision{
		SkillID:     skillID,
		Revision:    nextRev,
		AuthorKind:  "PERSON",
		AuthorID:    authorID,
		Description: sk.Description,
		BodyMD:      sk.BodyMD,
		ContentSHA:  sk.ContentSHA,
		CreatedAt:   now,
	})
	ret := cloneSkill(*sk)
	return &ret, nil
}

func (s *Store) SaveBotBundle(ctx context.Context, bot seams.Bot, profile json.RawMessage, skill *seams.BotSkillBinding, server *seams.BotMCPBinding) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.bots[bot.BotID]
	if current == nil || current.UserID != bot.UserID {
		return seams.ErrNotFound
	}
	if !bytes.Equal(current.ProfileJSON, bot.ProfileJSON) {
		return seams.ErrConflict
	}
	if skill != nil && server != nil {
		return seams.ErrConflict
	}
	if skill != nil {
		skill.UserID, skill.BotID = bot.UserID, bot.BotID
		saved, err := s.saveSkillBinding(*skill)
		if err != nil {
			return err
		}
		*skill = *saved
	}
	if server != nil {
		server.UserID, server.BotID = bot.UserID, bot.BotID
		saved, err := s.saveMCPBinding(*server)
		if err != nil {
			return err
		}
		*server = *saved
	}
	current.ProfileJSON = cloneBytes(profile)
	return nil
}

func (s *Store) UpsertBotSkillBinding(ctx context.Context, b seams.BotSkillBinding) (*seams.BotSkillBinding, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveSkillBinding(b)
}

func (s *Store) saveSkillBinding(b seams.BotSkillBinding) (*seams.BotSkillBinding, error) {
	if !s.ownsBot(b.UserID, b.BotID) {
		return nil, seams.ErrNotFound
	}
	sk, ok := s.skills[b.SkillID]
	if !ok || (sk.OwnerUserID != "" && sk.OwnerUserID != b.UserID) {
		return nil, seams.ErrNotFound
	}
	b.Mode = cmp.Or(b.Mode, "ATTACHED")
	b.UpdatedAt = s.currentTime()
	b.PinnedRev = cloneIntPtr(b.PinnedRev)
	s.botSkills[b.BotID+"\x00"+b.SkillID] = b
	ret := b
	ret.PinnedRev = cloneIntPtr(b.PinnedRev)
	return &ret, nil
}

func (s *Store) ListBotSkillBindings(ctx context.Context, userID, botID string) ([]seams.BotSkillBinding, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.BotSkillBinding
	for _, b := range s.botSkills {
		if b.UserID != userID {
			continue
		}
		if botID != "" && b.BotID != botID {
			continue
		}
		cp := b
		cp.PinnedRev = cloneIntPtr(b.PinnedRev)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].BotID != out[j].BotID {
			return out[i].BotID < out[j].BotID
		}
		return out[i].SkillID < out[j].SkillID
	})
	return out, nil
}

// --- M6: MCP v2 ---

func (s *Store) ListMCPServers(ctx context.Context, userID string) ([]seams.MCPServer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.MCPServer
	for _, srv := range s.mcpServers {
		if srv.UserID == userID || strings.EqualFold(srv.TenantScope, "GLOBAL") {
			out = append(out, cloneMCPServer(*srv))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Store) GetMCPServer(ctx context.Context, userID, serverID string) (*seams.MCPServer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var best *seams.MCPServer
	for _, srv := range s.mcpServers {
		if (srv.UserID == userID || strings.EqualFold(srv.TenantScope, "GLOBAL")) && (srv.ServerID == serverID || srv.Name == serverID) {
			if best == nil || (best.UserID != userID && srv.UserID == userID) {
				cp := cloneMCPServer(*srv)
				best = &cp
			}
		}
	}
	if best == nil {
		return nil, seams.ErrNotFound
	}
	return best, nil
}

func (s *Store) UpsertMCPServer(ctx context.Context, srv seams.MCPServer) (*seams.MCPServer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	srv.ScopeDefault = cmp.Or(srv.ScopeDefault, "GLOBAL")
	srv.TenantScope = strings.ToUpper(cmp.Or(srv.TenantScope, "USER"))
	srv.Placement = cmp.Or(srv.Placement, "AUTO")
	if prior := s.mcpServers[srv.ServerID]; prior != nil && (prior.UserID != srv.UserID || prior.Name != srv.Name) {
		return nil, seams.ErrConflict
	}
	for _, existing := range s.mcpServers {
		if existing.UserID == srv.UserID && existing.Name == srv.Name {
			moved, err := mcpconfig.Merge(*existing, &srv)
			if err != nil {
				return nil, err
			}
			if moved {
				delete(s.mcpToolCache, existing.ServerID)
			}
			srv.CreatedAt = existing.CreatedAt
			break
		}
	}
	if srv.ServerID == "" {
		srv.ServerID = "mcp_" + uuid.NewString()[:12]
	}
	if srv.CreatedAt.IsZero() {
		srv.CreatedAt = now
	}
	srv.UpdatedAt = now
	cp := cloneMCPServer(srv)
	s.mcpServers[cp.ServerID] = &cp
	ret := cloneMCPServer(cp)
	return &ret, nil
}

func (s *Store) DeleteMCPServer(ctx context.Context, userID, serverID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, srv := range s.mcpServers {
		if srv.UserID == userID && (id == serverID || srv.Name == serverID) {
			delete(s.mcpServers, id)
			delete(s.mcpToolCache, id)
			for k, b := range s.botMCPs {
				if b.ServerID == id {
					delete(s.botMCPs, k)
				}
			}
			return nil
		}
	}
	return seams.ErrNotFound
}

func (s *Store) UpsertBotMCPBinding(ctx context.Context, b seams.BotMCPBinding) (*seams.BotMCPBinding, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveMCPBinding(b)
}

func (s *Store) saveMCPBinding(b seams.BotMCPBinding) (*seams.BotMCPBinding, error) {
	if !s.ownsBot(b.UserID, b.BotID) {
		return nil, seams.ErrNotFound
	}
	srv, ok := s.mcpServers[b.ServerID]
	if !ok || (srv.UserID != b.UserID && !strings.EqualFold(srv.TenantScope, "GLOBAL")) {
		return nil, seams.ErrNotFound
	}
	b.UpdatedAt = s.currentTime()
	cp := cloneBotMCPBinding(b)
	s.botMCPs[b.BotID+"\x00"+b.ServerID] = cp
	ret := cloneBotMCPBinding(cp)
	return &ret, nil
}

func (s *Store) ListBotMCPBindings(ctx context.Context, userID, botID string) ([]seams.BotMCPBinding, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.BotMCPBinding
	for _, b := range s.botMCPs {
		if b.UserID != userID {
			continue
		}
		if botID != "" && b.BotID != botID {
			continue
		}
		out = append(out, cloneBotMCPBinding(b))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].BotID != out[j].BotID {
			return out[i].BotID < out[j].BotID
		}
		return out[i].ServerID < out[j].ServerID
	})
	return out, nil
}

func (s *Store) ReplaceMCPToolCache(ctx context.Context, userID, serverID string, tools []seams.MCPToolCacheEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	srv, ok := s.mcpServers[serverID]
	if !ok || srv.UserID != userID {
		return seams.ErrNotFound
	}
	if mcpconfig.StaleProbe(ctx, srv.UpdatedAt) {
		return seams.ErrConflict
	}
	now := s.currentTime()
	cp := make([]seams.MCPToolCacheEntry, 0, len(tools))
	for _, t := range tools {
		if t.ToolName == "" {
			continue
		}
		item := cloneMCPToolCache(t)
		item.ServerID = serverID
		if item.FetchedAt.IsZero() {
			item.FetchedAt = now
		}
		cp = append(cp, item)
	}
	sort.Slice(cp, func(i, j int) bool { return cp[i].ToolName < cp[j].ToolName })
	s.mcpToolCache[serverID] = cp
	return nil
}

func (s *Store) ListMCPToolCache(ctx context.Context, userID, serverID string) ([]seams.MCPToolCacheEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.MCPToolCacheEntry
	for id, entries := range s.mcpToolCache {
		if serverID != "" && id != serverID {
			continue
		}
		srv, ok := s.mcpServers[id]
		if !ok || (srv.UserID != userID && !strings.EqualFold(srv.TenantScope, "GLOBAL")) {
			continue
		}
		for _, e := range entries {
			out = append(out, cloneMCPToolCache(e))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ServerID != out[j].ServerID {
			return out[i].ServerID < out[j].ServerID
		}
		return out[i].ToolName < out[j].ToolName
	})
	return out, nil
}
