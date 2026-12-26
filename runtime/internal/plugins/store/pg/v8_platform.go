package pg

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/king-ly01/lyon-core/internal/seams"
)

var _ seams.PlatformStore = (*Store)(nil)

// --- Phase 0: Users, AuthIdentities & UserTokens ---

const userCols = `user_id, username, COALESCE(email,'') AS email, COALESCE(display_name,'') AS display_name,
 COALESCE(password_hash,'') AS password_hash, role, status, created_at, updated_at`

func (s *Store) CreateUser(ctx context.Context, u seams.User) (*seams.User, error) {
	if u.UserID == "" {
		u.UserID = "usr_" + uuid.NewString()[:12]
	}
	u.Username = strings.TrimSpace(u.Username)
	u.Role = cmp.Or(strings.TrimSpace(u.Role), "user")
	u.Status = cmp.Or(strings.TrimSpace(u.Status), "ACTIVE")
	return one[seams.User](ctx, s.withWorkerPGX, `
INSERT INTO users (user_id, username, email, display_name, password_hash, role, status)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING `+userCols,
		u.UserID, u.Username, u.Email, u.DisplayName, u.PasswordHash, u.Role, u.Status)
}

func (s *Store) GetUserByID(ctx context.Context, userID string) (*seams.User, error) {
	return one[seams.User](ctx, s.withWorkerPGX,
		`SELECT `+userCols+` FROM users WHERE user_id = $1`, userID)
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (*seams.User, error) {
	return one[seams.User](ctx, s.withWorkerPGX,
		`SELECT `+userCols+` FROM users WHERE lower(username) = lower($1)`, strings.TrimSpace(username))
}

func (s *Store) ListUsers(ctx context.Context) ([]seams.User, error) {
	return list[seams.User](ctx, s.withWorkerPGX,
		`SELECT `+userCols+` FROM users ORDER BY created_at ASC`)
}

func (s *Store) UpdateUserStatus(ctx context.Context, userID, status, role string) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE users
   SET status = COALESCE(NULLIF($2,''), status),
       role   = COALESCE(NULLIF($3,''), role),
       updated_at = now()
 WHERE user_id = $1`, userID, status, role)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

const authIdentityCols = `identity_id, user_id, provider, provider_subject,
 COALESCE(username,'') AS username, COALESCE(email,'') AS email,
 COALESCE(access_token_enc,'') AS access_token_enc, created_at, updated_at`

func (s *Store) UpsertAuthIdentity(ctx context.Context, id seams.AuthIdentity) (*seams.AuthIdentity, error) {
	if id.IdentityID == "" {
		id.IdentityID = "aid_" + uuid.NewString()[:12]
	}
	return one[seams.AuthIdentity](ctx, s.withWorkerPGX, `
INSERT INTO auth_identities (identity_id, user_id, provider, provider_subject, username, email, access_token_enc)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (provider, provider_subject) DO UPDATE SET
  username = COALESCE(NULLIF(EXCLUDED.username,''), auth_identities.username),
  email = COALESCE(NULLIF(EXCLUDED.email,''), auth_identities.email),
  access_token_enc = CASE WHEN EXCLUDED.access_token_enc <> '' THEN EXCLUDED.access_token_enc ELSE auth_identities.access_token_enc END,
  updated_at = now()
RETURNING `+authIdentityCols,
		id.IdentityID, id.UserID, id.Provider, id.ProviderSubject, id.Username, id.Email, id.AccessTokenEnc)
}

func (s *Store) GetAuthIdentity(ctx context.Context, provider, subject string) (*seams.AuthIdentity, error) {
	return one[seams.AuthIdentity](ctx, s.withWorkerPGX,
		`SELECT `+authIdentityCols+` FROM auth_identities WHERE provider = $1 AND provider_subject = $2`,
		provider, subject)
}

func (s *Store) ListAuthIdentitiesByUser(ctx context.Context, userID string) ([]seams.AuthIdentity, error) {
	return list[seams.AuthIdentity](ctx, s.withWorkerPGX,
		`SELECT `+authIdentityCols+` FROM auth_identities WHERE user_id = $1 ORDER BY provider ASC`, userID)
}

const userTokenCols = `token_id, user_id, device_name, token_hash, last_used_at, expires_at, revoked_at, created_at`

func (s *Store) CreateUserToken(ctx context.Context, tok seams.UserToken) (*seams.UserToken, error) {
	if tok.TokenID == "" {
		tok.TokenID = "tok_" + uuid.NewString()[:12]
	}
	tok.DeviceName = cmp.Or(strings.TrimSpace(tok.DeviceName), "cli")
	return one[seams.UserToken](ctx, s.withWorkerPGX, `
INSERT INTO user_tokens (token_id, user_id, device_name, token_hash, expires_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING `+userTokenCols,
		tok.TokenID, tok.UserID, tok.DeviceName, tok.TokenHash, tok.ExpiresAt)
}

func (s *Store) LookupUserToken(ctx context.Context, tokenHash string) (*seams.UserToken, *seams.User, error) {
	tok, err := one[seams.UserToken](ctx, s.withWorkerPGX, `
SELECT `+userTokenCols+` FROM user_tokens WHERE token_hash = $1 AND revoked_at IS NULL`, tokenHash)
	if err != nil {
		return nil, nil, err
	}
	u, err := s.GetUserByID(ctx, tok.UserID)
	if err != nil {
		return nil, nil, err
	}
	return tok, u, nil
}

func (s *Store) TouchUserToken(ctx context.Context, tokenID string, now, newExpires time.Time) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE user_tokens SET last_used_at = $2, expires_at = GREATEST(expires_at, $3) WHERE token_id = $1`,
			tokenID, now, newExpires)
		return mapPGErr(err)
	})
}

func (s *Store) RevokeUserToken(ctx context.Context, tokenHash string) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE user_tokens SET revoked_at = now() WHERE token_hash = $1 AND revoked_at IS NULL`, tokenHash)
		return mapPGErr(err)
	})
}

// --- Phase 1: Dynamic LLM Providers & Models ---

const llmProviderCols = `provider_id, user_id, scope, slug, name, preset, base_url, api_type, api_key_enc, key_hint, enabled, created_at, updated_at`

func (s *Store) UpsertLLMProvider(ctx context.Context, p seams.LLMProvider) (*seams.LLMProvider, error) {
	allowSlugUpdate := p.ProviderID == ""
	if p.ProviderID == "" {
		p.ProviderID = "prv_" + uuid.NewString()[:12]
	}
	p.Scope = cmp.Or(strings.ToUpper(strings.TrimSpace(p.Scope)), "USER")
	p.APIType = cmp.Or(strings.ToLower(strings.TrimSpace(p.APIType)), "chat")
	p.Preset = cmp.Or(strings.ToLower(strings.TrimSpace(p.Preset)), "custom")
	p.Slug = normalizeSkillSlug(p.Slug, p.Name)
	return one[seams.LLMProvider](ctx, s.withWorkerPGX, `
INSERT INTO llm_providers (provider_id, user_id, scope, slug, name, preset, base_url, api_type, api_key_enc, key_hint, enabled)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (user_id, scope, slug) DO UPDATE SET
  name = EXCLUDED.name,
  preset = EXCLUDED.preset,
  base_url = EXCLUDED.base_url,
  api_type = EXCLUDED.api_type,
  api_key_enc = CASE WHEN EXCLUDED.api_key_enc <> '' OR EXCLUDED.base_url IS DISTINCT FROM llm_providers.base_url THEN EXCLUDED.api_key_enc ELSE llm_providers.api_key_enc END,
  key_hint = CASE WHEN EXCLUDED.api_key_enc <> '' OR EXCLUDED.base_url IS DISTINCT FROM llm_providers.base_url THEN EXCLUDED.key_hint ELSE llm_providers.key_hint END,
  enabled = EXCLUDED.enabled,
  updated_at = now()
WHERE $12 OR llm_providers.provider_id=EXCLUDED.provider_id
RETURNING `+llmProviderCols,
		p.ProviderID, p.UserID, p.Scope, p.Slug, p.Name, p.Preset, p.BaseURL, p.APIType, p.APIKeyEnc, p.KeyHint, p.Enabled, allowSlugUpdate)
}

func (s *Store) ListLLMProviders(ctx context.Context, userID string, includeAll bool) ([]seams.LLMProvider, error) {
	if includeAll {
		return list[seams.LLMProvider](ctx, s.withWorkerPGX,
			`SELECT `+llmProviderCols+` FROM llm_providers WHERE enabled = TRUE ORDER BY CASE WHEN scope = 'GLOBAL' THEN 0 ELSE 1 END, slug ASC`)
	}
	return list[seams.LLMProvider](ctx, s.withWorkerPGX,
		`SELECT `+llmProviderCols+` FROM llm_providers WHERE enabled = TRUE AND (scope = 'GLOBAL' OR user_id = $1) ORDER BY CASE WHEN scope = 'GLOBAL' THEN 0 ELSE 1 END, slug ASC`, userID)
}

func (s *Store) DeleteLLMProvider(ctx context.Context, userID, providerID string, isAdmin bool) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		var scope, owner string
		if err := tx.QueryRow(ctx, `SELECT scope, user_id FROM llm_providers WHERE provider_id = $1`, providerID).Scan(&scope, &owner); err != nil {
			return mapPGErr(err)
		}
		if scope == "GLOBAL" && !isAdmin {
			return seams.ErrForbidden
		}
		if scope != "GLOBAL" && owner != userID && !isAdmin {
			return seams.ErrForbidden
		}
		_, err := tx.Exec(ctx, `DELETE FROM llm_providers WHERE provider_id = $1`, providerID)
		return mapPGErr(err)
	})
}

const llmModelCols = `model_uid, model_id, provider_id, user_id, scope, upstream_model,
 COALESCE(display_name,'') AS display_name, context_window, is_default, enabled, last_verified_at, created_at, updated_at`

func (s *Store) UpsertLLMModel(ctx context.Context, m seams.LLMModel) (*seams.LLMModel, error) {
	if m.ModelUID == "" {
		m.ModelUID = "mdl_" + uuid.NewString()[:12]
	}
	m.Scope = cmp.Or(strings.ToUpper(strings.TrimSpace(m.Scope)), "USER")
	if m.ContextWindow <= 0 {
		m.ContextWindow = 128000
	}
	var out *seams.LLMModel
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		if m.IsDefault {
			if m.Scope == "GLOBAL" {
				if _, err := tx.Exec(ctx, `UPDATE llm_models SET is_default = FALSE WHERE scope = 'GLOBAL'`); err != nil {
					return mapPGErr(err)
				}
			} else {
				if _, err := tx.Exec(ctx, `UPDATE llm_models SET is_default = FALSE WHERE scope = 'USER' AND user_id = $1`, m.UserID); err != nil {
					return mapPGErr(err)
				}
			}
		}
		rows, err := tx.Query(ctx, `
INSERT INTO llm_models (model_uid, model_id, provider_id, user_id, scope, upstream_model, display_name, context_window, is_default, enabled, last_verified_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (user_id, scope, model_id) DO UPDATE SET
  provider_id = EXCLUDED.provider_id,
  upstream_model = EXCLUDED.upstream_model,
  display_name = EXCLUDED.display_name,
  context_window = EXCLUDED.context_window,
  is_default = EXCLUDED.is_default,
  enabled = EXCLUDED.enabled,
  last_verified_at = COALESCE(EXCLUDED.last_verified_at, llm_models.last_verified_at),
  updated_at = now()
RETURNING `+llmModelCols,
			m.ModelUID, m.ModelID, m.ProviderID, m.UserID, m.Scope, m.UpstreamModel, m.DisplayName, m.ContextWindow, m.IsDefault, m.Enabled, m.LastVerifiedAt)
		if err != nil {
			return mapPGErr(err)
		}
		v, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[seams.LLMModel])
		if err != nil {
			return mapPGErr(err)
		}
		out = &v
		return nil
	})
	return out, err
}

func (s *Store) ListLLMModels(ctx context.Context, userID string, includeAll bool) ([]seams.LLMModel, error) {
	if includeAll {
		return list[seams.LLMModel](ctx, s.withWorkerPGX,
			`SELECT `+llmModelCols+` FROM llm_models WHERE enabled = TRUE ORDER BY is_default DESC, model_id ASC`)
	}
	return list[seams.LLMModel](ctx, s.withWorkerPGX,
		`SELECT `+llmModelCols+` FROM llm_models WHERE enabled = TRUE AND (scope = 'GLOBAL' OR user_id = $1) ORDER BY is_default DESC, model_id ASC`, userID)
}

func (s *Store) SetDefaultLLMModel(ctx context.Context, userID, modelID string, isAdmin bool) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		var uid, scope string
		err := tx.QueryRow(ctx, `
SELECT model_uid, scope FROM llm_models
 WHERE (model_id = $1 OR model_uid = $1) AND (user_id = $2 OR scope = 'GLOBAL')
 ORDER BY CASE WHEN scope = 'USER' AND user_id = $2 THEN 0 ELSE 1 END
 LIMIT 1`, modelID, userID).Scan(&uid, &scope)
		if err != nil {
			return mapPGErr(err)
		}
		if scope == "GLOBAL" && !isAdmin {
			return seams.ErrForbidden
		}
		if scope == "GLOBAL" {
			if _, err := tx.Exec(ctx, `UPDATE llm_models SET is_default = (model_uid = $1) WHERE scope = 'GLOBAL'`, uid); err != nil {
				return mapPGErr(err)
			}
		} else {
			if _, err := tx.Exec(ctx, `UPDATE llm_models SET is_default = (model_uid = $1) WHERE scope = 'USER' AND user_id = $2`, uid, userID); err != nil {
				return mapPGErr(err)
			}
		}
		return nil
	})
}

func (s *Store) DeleteLLMModel(ctx context.Context, userID, modelID string, isAdmin bool) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		var uid, scope, owner string
		err := tx.QueryRow(ctx, `
SELECT model_uid, scope, user_id FROM llm_models
 WHERE (model_id = $1 OR model_uid = $1) AND (user_id = $2 OR scope = 'GLOBAL')
 ORDER BY CASE WHEN scope = 'USER' AND user_id = $2 THEN 0 ELSE 1 END
 LIMIT 1`, modelID, userID).Scan(&uid, &scope, &owner)
		if err != nil {
			return mapPGErr(err)
		}
		if scope == "GLOBAL" && !isAdmin {
			return seams.ErrForbidden
		}
		if scope != "GLOBAL" && owner != userID && !isAdmin {
			return seams.ErrForbidden
		}
		_, err = tx.Exec(ctx, `DELETE FROM llm_models WHERE model_uid = $1`, uid)
		return mapPGErr(err)
	})
}

// --- Phase 2: Git Connections & Workspace Multi-Repo Bindings ---

const gitConnCols = `conn_id, user_id, provider, host, COALESCE(username,'') AS username,
 COALESCE(email,'') AS email, COALESCE(token_enc,'') AS token_enc, COALESCE(token_hint,'') AS token_hint,
 COALESCE(scopes,'') AS scopes, created_at, updated_at`

func (s *Store) UpsertGitConnection(ctx context.Context, c seams.GitConnection) (*seams.GitConnection, error) {
	if c.ConnID == "" {
		c.ConnID = "git_" + uuid.NewString()[:12]
	}
	c.Provider = cmp.Or(strings.ToLower(strings.TrimSpace(c.Provider)), "github")
	c.Host = cmp.Or(strings.ToLower(strings.TrimSpace(c.Host)), "github.com")
	return one[seams.GitConnection](ctx, func(ctx context.Context, fn func(pgx.Tx) error) error {
		return s.withUserPGX(ctx, c.UserID, fn)
	}, `
INSERT INTO git_connections (conn_id, user_id, provider, host, username, email, token_enc, token_hint, scopes)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (user_id, provider, host, username) DO UPDATE SET
  email = COALESCE(NULLIF(EXCLUDED.email,''), git_connections.email),
  token_enc = CASE WHEN EXCLUDED.token_enc <> '' THEN EXCLUDED.token_enc ELSE git_connections.token_enc END,
  token_hint = CASE WHEN EXCLUDED.token_hint <> '' THEN EXCLUDED.token_hint ELSE git_connections.token_hint END,
  scopes = COALESCE(NULLIF(EXCLUDED.scopes,''), git_connections.scopes),
  updated_at = now()
RETURNING `+gitConnCols,
		c.ConnID, c.UserID, c.Provider, c.Host, c.Username, c.Email, c.TokenEnc, c.TokenHint, c.Scopes)
}

func (s *Store) GetGitConnection(ctx context.Context, userID, connID string) (*seams.GitConnection, error) {
	return one[seams.GitConnection](ctx, func(ctx context.Context, fn func(pgx.Tx) error) error {
		return s.withUserPGX(ctx, userID, fn)
	}, `SELECT `+gitConnCols+` FROM git_connections WHERE user_id = $1 AND conn_id = $2`, userID, connID)
}

func (s *Store) ListGitConnections(ctx context.Context, userID string) ([]seams.GitConnection, error) {
	return list[seams.GitConnection](ctx, func(ctx context.Context, fn func(pgx.Tx) error) error {
		return s.withUserPGX(ctx, userID, fn)
	}, `SELECT `+gitConnCols+` FROM git_connections WHERE user_id = $1 ORDER BY created_at ASC`, userID)
}

func (s *Store) DeleteGitConnection(ctx context.Context, userID, connID string) error {
	return s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM git_connections WHERE user_id = $1 AND conn_id = $2`, userID, connID)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}

const wsRepoCols = `repo_id, workspace_id, user_id, COALESCE(conn_id,'') AS conn_id, mount_dir, repo_url,
 COALESCE(owner,'') AS owner, COALESCE(name,'') AS name, default_branch, active_branch, is_active, last_synced_at, created_at, updated_at`

func (s *Store) UpsertWorkspaceRepo(ctx context.Context, r seams.WorkspaceRepo) (*seams.WorkspaceRepo, error) {
	if r.RepoID == "" {
		r.RepoID = "rep_" + uuid.NewString()[:12]
	}
	r.DefaultBranch = cmp.Or(strings.TrimSpace(r.DefaultBranch), "main")
	r.ActiveBranch = cmp.Or(strings.TrimSpace(r.ActiveBranch), r.DefaultBranch)
	var connID any
	if strings.TrimSpace(r.ConnID) != "" {
		connID = r.ConnID
	}
	var out *seams.WorkspaceRepo
	err := s.withUserPGX(ctx, r.UserID, func(tx pgx.Tx) error {
		if r.IsActive {
			if _, err := tx.Exec(ctx, `UPDATE workspace_repos SET is_active = FALSE WHERE user_id = $1 AND workspace_id = $2`, r.UserID, r.WorkspaceID); err != nil {
				return mapPGErr(err)
			}
		}
		rows, err := tx.Query(ctx, `
INSERT INTO workspace_repos (repo_id, workspace_id, user_id, conn_id, mount_dir, repo_url, owner, name, default_branch, active_branch, is_active, last_synced_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
ON CONFLICT (workspace_id, mount_dir) DO UPDATE SET
  conn_id = COALESCE(EXCLUDED.conn_id, workspace_repos.conn_id),
  repo_url = EXCLUDED.repo_url,
  owner = EXCLUDED.owner,
  name = EXCLUDED.name,
  default_branch = EXCLUDED.default_branch,
  active_branch = EXCLUDED.active_branch,
  is_active = EXCLUDED.is_active,
  last_synced_at = COALESCE(EXCLUDED.last_synced_at, workspace_repos.last_synced_at),
  updated_at = now()
RETURNING `+wsRepoCols,
			r.RepoID, r.WorkspaceID, r.UserID, connID, r.MountDir, r.RepoURL, r.Owner, r.Name, r.DefaultBranch, r.ActiveBranch, r.IsActive, r.LastSyncedAt)
		if err != nil {
			return mapPGErr(err)
		}
		v, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[seams.WorkspaceRepo])
		if err != nil {
			return mapPGErr(err)
		}
		out = &v
		return nil
	})
	return out, err
}

func (s *Store) ListWorkspaceRepos(ctx context.Context, userID, workspaceID string) ([]seams.WorkspaceRepo, error) {
	return list[seams.WorkspaceRepo](ctx, func(ctx context.Context, fn func(pgx.Tx) error) error {
		return s.withUserPGX(ctx, userID, fn)
	}, `SELECT `+wsRepoCols+` FROM workspace_repos WHERE user_id = $1 AND workspace_id = $2 ORDER BY is_active DESC, mount_dir ASC`, userID, workspaceID)
}

func (s *Store) SetActiveWorkspaceRepo(ctx context.Context, userID, workspaceID, repoID string) error {
	return s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		var resolved string
		err := tx.QueryRow(ctx, `
SELECT repo_id FROM workspace_repos
 WHERE user_id = $1 AND workspace_id = $2 AND (repo_id = $3 OR name = $3 OR mount_dir = $3)
 LIMIT 1`, userID, workspaceID, repoID).Scan(&resolved)
		if err != nil {
			return mapPGErr(err)
		}
		_, err = tx.Exec(ctx, `
UPDATE workspace_repos SET is_active = (repo_id = $3), updated_at = now()
 WHERE user_id = $1 AND workspace_id = $2`, userID, workspaceID, resolved)
		return mapPGErr(err)
	})
}

func (s *Store) DeleteWorkspaceRepo(ctx context.Context, userID, workspaceID, repoID string) error {
	return s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM workspace_repos WHERE user_id = $1 AND workspace_id = $2 AND repo_id = $3`, userID, workspaceID, repoID)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() == 0 {
			return seams.ErrNotFound
		}
		return nil
	})
}
