package memory

import (
	"cmp"
	"context"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// --- Phase 0: Users, AuthIdentities & UserTokens ---

func (s *Store) CreateUser(ctx context.Context, u seams.User) (*seams.User, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(u.Username) == "" {
		return nil, seams.ErrConflict
	}
	lower := strings.ToLower(strings.TrimSpace(u.Username))
	for _, ex := range s.users {
		if strings.ToLower(ex.Username) == lower {
			return nil, seams.ErrConflict
		}
	}
	if u.UserID == "" {
		u.UserID = "usr_" + uuid.NewString()[:12]
	}
	if _, exists := s.users[u.UserID]; exists {
		return nil, seams.ErrConflict
	}
	now := s.now().UTC()
	u.Username = strings.TrimSpace(u.Username)
	u.Role = cmp.Or(strings.TrimSpace(u.Role), "user")
	u.Status = cmp.Or(strings.TrimSpace(u.Status), "ACTIVE")
	u.CreatedAt = now
	u.UpdatedAt = now
	s.users[u.UserID] = u
	cp := u
	return &cp, nil
}

func (s *Store) GetUserByID(ctx context.Context, userID string) (*seams.User, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[userID]
	if !ok {
		return nil, seams.ErrNotFound
	}
	cp := u
	return &cp, nil
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (*seams.User, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lower := strings.ToLower(strings.TrimSpace(username))
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.users {
		if strings.ToLower(u.Username) == lower {
			cp := u
			return &cp, nil
		}
	}
	return nil, seams.ErrNotFound
}

func (s *Store) ListUsers(ctx context.Context) ([]seams.User, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]seams.User, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (s *Store) UpdateUserStatus(ctx context.Context, userID, status, role string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[userID]
	if !ok {
		return seams.ErrNotFound
	}
	if status != "" {
		u.Status = status
	}
	if role != "" {
		u.Role = role
	}
	u.UpdatedAt = s.now().UTC()
	s.users[userID] = u
	return nil
}

func (s *Store) UpsertAuthIdentity(ctx context.Context, id seams.AuthIdentity) (*seams.AuthIdentity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := id.Provider + "\x00" + id.ProviderSubject
	now := s.now().UTC()
	if ex, ok := s.authIdentities[key]; ok {
		id.IdentityID = ex.IdentityID
		id.CreatedAt = ex.CreatedAt
		if id.AccessTokenEnc == "" {
			id.AccessTokenEnc = ex.AccessTokenEnc
		}
	} else {
		if id.IdentityID == "" {
			id.IdentityID = "aid_" + uuid.NewString()[:12]
		}
		id.CreatedAt = now
	}
	id.UpdatedAt = now
	s.authIdentities[key] = id
	cp := id
	return &cp, nil
}

func (s *Store) GetAuthIdentity(ctx context.Context, provider, subject string) (*seams.AuthIdentity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, ok := s.authIdentities[provider+"\x00"+subject]
	if !ok {
		return nil, seams.ErrNotFound
	}
	cp := id
	return &cp, nil
}

func (s *Store) ListAuthIdentitiesByUser(ctx context.Context, userID string) ([]seams.AuthIdentity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.AuthIdentity
	for _, id := range s.authIdentities {
		if id.UserID == userID {
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out, nil
}

func (s *Store) CreateUserToken(ctx context.Context, tok seams.UserToken) (*seams.UserToken, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if tok.TokenID == "" {
		tok.TokenID = "tok_" + uuid.NewString()[:12]
	}
	now := s.now().UTC()
	if tok.CreatedAt.IsZero() {
		tok.CreatedAt = now
	}
	if tok.LastUsedAt.IsZero() {
		tok.LastUsedAt = now
	}
	tok.DeviceName = cmp.Or(strings.TrimSpace(tok.DeviceName), "cli")
	s.userTokens[tok.TokenHash] = tok
	cp := tok
	return &cp, nil
}

func (s *Store) LookupUserToken(ctx context.Context, tokenHash string) (*seams.UserToken, *seams.User, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	tok, ok := s.userTokens[tokenHash]
	if !ok || tok.RevokedAt != nil {
		return nil, nil, seams.ErrNotFound
	}
	u, ok := s.users[tok.UserID]
	if !ok {
		return nil, nil, seams.ErrNotFound
	}
	tcp, ucp := tok, u
	return &tcp, &ucp, nil
}

func (s *Store) TouchUserToken(ctx context.Context, tokenID string, now, newExpires time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for h, tok := range s.userTokens {
		if tok.TokenID == tokenID {
			tok.LastUsedAt = now
			if !newExpires.IsZero() {
				tok.ExpiresAt = newExpires
			}
			s.userTokens[h] = tok
			return nil
		}
	}
	return seams.ErrNotFound
}

func (s *Store) RevokeUserToken(ctx context.Context, tokenHash string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tok, ok := s.userTokens[tokenHash]
	if !ok {
		return nil
	}
	now := s.now().UTC()
	tok.RevokedAt = &now
	s.userTokens[tokenHash] = tok
	return nil
}

// --- Phase 1: Dynamic LLM Providers & Models ---

func (s *Store) UpsertLLMProvider(ctx context.Context, p seams.LLMProvider) (*seams.LLMProvider, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	p.Scope = cmp.Or(strings.ToUpper(strings.TrimSpace(p.Scope)), "USER")
	p.APIType = cmp.Or(strings.ToLower(strings.TrimSpace(p.APIType)), "chat")
	p.Preset = cmp.Or(strings.ToLower(strings.TrimSpace(p.Preset)), "custom")
	p.Slug = normalizeSkillSlug(p.Slug, p.Name)
	for id, ex := range s.llmProviders {
		if ex.UserID == p.UserID && ex.Scope == p.Scope && ex.Slug == p.Slug {
			if p.ProviderID != "" && p.ProviderID != id {
				return nil, seams.ErrConflict
			}
			p.ProviderID = id
			p.CreatedAt = ex.CreatedAt
			if p.APIKeyEnc == "" && ex.BaseURL == p.BaseURL {
				p.APIKeyEnc = ex.APIKeyEnc
				p.KeyHint = ex.KeyHint
			}
			break
		}
	}
	if p.ProviderID == "" {
		p.ProviderID = "prv_" + uuid.NewString()[:12]
	}
	if p.CreatedAt.IsZero() {
		if _, exists := s.llmProviders[p.ProviderID]; exists {
			return nil, seams.ErrConflict
		}
		p.CreatedAt = now
	}
	p.UpdatedAt = now
	s.llmProviders[p.ProviderID] = p
	cp := p
	return &cp, nil
}

func (s *Store) ListLLMProviders(ctx context.Context, userID string, includeAll bool) ([]seams.LLMProvider, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.LLMProvider
	for _, p := range s.llmProviders {
		if !p.Enabled {
			continue
		}
		if includeAll || p.Scope == "GLOBAL" || p.UserID == userID {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Scope != out[j].Scope {
			return out[i].Scope == "GLOBAL"
		}
		return out[i].Slug < out[j].Slug
	})
	return out, nil
}

func (s *Store) DeleteLLMProvider(ctx context.Context, userID, providerID string, isAdmin bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.llmProviders[providerID]
	if !ok {
		return seams.ErrNotFound
	}
	if p.Scope == "GLOBAL" && !isAdmin {
		return seams.ErrForbidden
	}
	if p.Scope != "GLOBAL" && p.UserID != userID && !isAdmin {
		return seams.ErrForbidden
	}
	delete(s.llmProviders, providerID)
	for uid, m := range s.llmModels {
		if m.ProviderID == providerID {
			delete(s.llmModels, uid)
		}
	}
	return nil
}

func (s *Store) UpsertLLMModel(ctx context.Context, m seams.LLMModel) (*seams.LLMModel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	m.Scope = cmp.Or(strings.ToUpper(strings.TrimSpace(m.Scope)), "USER")
	if m.ContextWindow <= 0 {
		m.ContextWindow = 128000
	}
	for uid, ex := range s.llmModels {
		if ex.UserID == m.UserID && ex.Scope == m.Scope && ex.ModelID == m.ModelID {
			m.ModelUID = uid
			m.CreatedAt = ex.CreatedAt
			break
		}
	}
	if m.ModelUID == "" {
		m.ModelUID = "mdl_" + uuid.NewString()[:12]
		m.CreatedAt = now
	}
	if m.IsDefault {
		for uid, ex := range s.llmModels {
			if ex.Scope == m.Scope && (m.Scope == "GLOBAL" || ex.UserID == m.UserID) {
				ex.IsDefault = false
				s.llmModels[uid] = ex
			}
		}
	}
	m.UpdatedAt = now
	s.llmModels[m.ModelUID] = m
	cp := m
	return &cp, nil
}

func (s *Store) ListLLMModels(ctx context.Context, userID string, includeAll bool) ([]seams.LLMModel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.LLMModel
	for _, m := range s.llmModels {
		if !m.Enabled {
			continue
		}
		if includeAll || m.Scope == "GLOBAL" || m.UserID == userID {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDefault != out[j].IsDefault {
			return out[i].IsDefault
		}
		return out[i].ModelID < out[j].ModelID
	})
	return out, nil
}

func (s *Store) SetDefaultLLMModel(ctx context.Context, userID, modelID string, isAdmin bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	targetUID := ""
	targetScope := ""
	for uid, m := range s.llmModels {
		if m.ModelID != modelID && m.ModelUID != modelID {
			continue
		}
		if m.UserID == userID && m.Scope == "USER" {
			targetUID = uid
			targetScope = "USER"
			break
		}
		if m.Scope == "GLOBAL" && targetUID == "" {
			targetUID = uid
			targetScope = "GLOBAL"
		}
	}
	if targetUID == "" {
		return seams.ErrNotFound
	}
	if targetScope == "GLOBAL" && !isAdmin {
		return seams.ErrForbidden
	}
	for uid, m := range s.llmModels {
		if m.Scope == targetScope && (targetScope == "GLOBAL" || m.UserID == userID) {
			m.IsDefault = (uid == targetUID)
			s.llmModels[uid] = m
		}
	}
	return nil
}

func (s *Store) DeleteLLMModel(ctx context.Context, userID, modelID string, isAdmin bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for uid, m := range s.llmModels {
		if m.ModelID != modelID && m.ModelUID != modelID {
			continue
		}
		if m.Scope == "GLOBAL" && !isAdmin {
			return seams.ErrForbidden
		}
		if m.Scope != "GLOBAL" && m.UserID != userID && !isAdmin {
			continue
		}
		delete(s.llmModels, uid)
		return nil
	}
	return seams.ErrNotFound
}

// --- Phase 2: Git Connections & Multi-Repo Workspace Bindings ---

func (s *Store) UpsertGitConnection(ctx context.Context, c seams.GitConnection) (*seams.GitConnection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	c.Provider = cmp.Or(strings.ToLower(strings.TrimSpace(c.Provider)), "github")
	c.Host = cmp.Or(strings.ToLower(strings.TrimSpace(c.Host)), "github.com")
	for id, ex := range s.gitConns {
		if ex.UserID == c.UserID && ex.Provider == c.Provider && ex.Host == c.Host && strings.EqualFold(ex.Username, c.Username) {
			c.ConnID = id
			c.CreatedAt = ex.CreatedAt
			if c.TokenEnc == "" {
				c.TokenEnc = ex.TokenEnc
				c.TokenHint = ex.TokenHint
			}
			break
		}
	}
	if c.ConnID == "" {
		c.ConnID = "git_" + uuid.NewString()[:12]
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	s.gitConns[c.ConnID] = c
	cp := c
	return &cp, nil
}

func (s *Store) GetGitConnection(ctx context.Context, userID, connID string) (*seams.GitConnection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.gitConns[connID]
	if !ok || c.UserID != userID {
		return nil, seams.ErrNotFound
	}
	cp := c
	return &cp, nil
}

func (s *Store) ListGitConnections(ctx context.Context, userID string) ([]seams.GitConnection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.GitConnection
	for _, c := range s.gitConns {
		if c.UserID == userID {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (s *Store) DeleteGitConnection(ctx context.Context, userID, connID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.gitConns[connID]
	if !ok || c.UserID != userID {
		return seams.ErrNotFound
	}
	delete(s.gitConns, connID)
	return nil
}

func (s *Store) UpsertWorkspaceRepo(ctx context.Context, r seams.WorkspaceRepo) (*seams.WorkspaceRepo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	r.DefaultBranch = cmp.Or(strings.TrimSpace(r.DefaultBranch), "main")
	r.ActiveBranch = cmp.Or(strings.TrimSpace(r.ActiveBranch), r.DefaultBranch)
	for id, ex := range s.wsRepos {
		if ex.WorkspaceID == r.WorkspaceID && ex.MountDir == r.MountDir {
			r.RepoID = id
			r.CreatedAt = ex.CreatedAt
			break
		}
	}
	if r.RepoID == "" {
		r.RepoID = "rep_" + uuid.NewString()[:12]
		r.CreatedAt = now
	}
	if r.IsActive {
		for id, ex := range s.wsRepos {
			if ex.WorkspaceID == r.WorkspaceID && ex.UserID == r.UserID {
				ex.IsActive = false
				s.wsRepos[id] = ex
			}
		}
	}
	r.UpdatedAt = now
	s.wsRepos[r.RepoID] = r
	cp := r
	return &cp, nil
}

func (s *Store) ListWorkspaceRepos(ctx context.Context, userID, workspaceID string) ([]seams.WorkspaceRepo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.WorkspaceRepo
	for _, r := range s.wsRepos {
		if r.UserID == userID && r.WorkspaceID == workspaceID {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsActive != out[j].IsActive {
			return out[i].IsActive
		}
		return out[i].MountDir < out[j].MountDir
	})
	return out, nil
}

func (s *Store) SetActiveWorkspaceRepo(ctx context.Context, userID, workspaceID, repoID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	for _, r := range s.wsRepos {
		if r.UserID == userID && r.WorkspaceID == workspaceID && (r.RepoID == repoID || r.Name == repoID || r.MountDir == repoID) {
			found = true
			repoID = r.RepoID
			break
		}
	}
	if !found {
		return seams.ErrNotFound
	}
	for id, r := range s.wsRepos {
		if r.UserID == userID && r.WorkspaceID == workspaceID {
			r.IsActive = (id == repoID)
			r.UpdatedAt = s.now().UTC()
			s.wsRepos[id] = r
		}
	}
	return nil
}

func (s *Store) DeleteWorkspaceRepo(ctx context.Context, userID, workspaceID, repoID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.wsRepos[repoID]
	if !ok || r.UserID != userID || r.WorkspaceID != workspaceID {
		return seams.ErrNotFound
	}
	delete(s.wsRepos, repoID)
	return nil
}
