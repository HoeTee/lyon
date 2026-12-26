package pg

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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

func sha256String(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// --- M4: Expired bot dispatches sweep ---

func (s *Store) ListExpiredBotDispatches(ctx context.Context, now time.Time, limit int) ([]seams.BotDispatch, error) {
	return list[seams.BotDispatch](ctx, s.withWorkerPGX,
		`SELECT `+dispatchColumns+` FROM bot_dispatches
		 WHERE status IN ('QUEUED','RUNNING') AND deadline_at IS NOT NULL AND deadline_at <= $1
		 ORDER BY deadline_at ASC, dispatch_id ASC LIMIT $2`, now, rowLimit(limit))
}

// --- M5: Three-layer Skills, Revisions & Bot Skill Bindings ---

const skillColumns = `skill_id, COALESCE(owner_user_id,'') AS owner_user_id, name,
 COALESCE(slug, lower(regexp_replace(name, '[^a-zA-Z0-9_-]+', '-', 'g'))) AS slug,
 version, content_sha, artifact_uri, summary,
 COALESCE(description, summary) AS description,
 COALESCE(body_md,'') AS body_md,
 default_global, environments, disable_model_invocation,
 COALESCE(source,'USER') AS source, COALESCE(status,'ACTIVE') AS status,
 COALESCE(package_id,'') AS package_id, COALESCE(source_repo,'') AS source_repo,
 COALESCE(local_rel_path,'') AS local_rel_path,
 enabled, created_at, updated_at`

func (s *Store) GetSkill(ctx context.Context, userID, idOrSlug string) (*seams.Skill, error) {
	return one[seams.Skill](ctx, s.withWorkerPGX, `
SELECT `+skillColumns+`
  FROM skills
 WHERE (owner_user_id IS NULL OR owner_user_id = $1)
   AND (skill_id = $2 OR slug = $2 OR lower(name) = lower($2))
 ORDER BY CASE WHEN owner_user_id = $1 THEN 0 ELSE 1 END, updated_at DESC
 LIMIT 1`, userID, idOrSlug)
}

func (s *Store) UpsertSkill(ctx context.Context, skill seams.Skill, authorKind, authorID string) (*seams.Skill, int, error) {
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
		skill.ContentSHA = sha256String(skill.BodyMD + "\n" + skill.Description + "\n" + skill.ArtifactURI)
	}
	if skill.ArtifactURI == "" {
		skill.ArtifactURI = "inline://skills/" + skill.Slug
	}
	if len(skill.Environments) == 0 {
		skill.Environments = []string{"CLOUD", "LOCAL"}
	}
	skill.Source = cmp.Or(skill.Source, "USER")
	skill.Status = cmp.Or(skill.Status, "ACTIVE")
	authorKind = cmp.Or(authorKind, "PERSON")

	var saved seams.Skill
	var rev int
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
INSERT INTO skills (
  skill_id, owner_user_id, name, slug, version, content_sha, artifact_uri, summary,
  description, body_md, default_global, environments, disable_model_invocation, source, status,
  package_id, source_repo, local_rel_path, enabled, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,now())
ON CONFLICT (skill_id) DO UPDATE SET
  name = EXCLUDED.name,
  slug = EXCLUDED.slug,
  version = EXCLUDED.version,
  content_sha = EXCLUDED.content_sha,
  artifact_uri = EXCLUDED.artifact_uri,
  summary = EXCLUDED.summary,
  description = EXCLUDED.description,
  body_md = EXCLUDED.body_md,
  default_global = EXCLUDED.default_global,
  environments = EXCLUDED.environments,
  disable_model_invocation = EXCLUDED.disable_model_invocation,
  source = EXCLUDED.source,
  status = EXCLUDED.status,
  package_id = EXCLUDED.package_id,
  source_repo = EXCLUDED.source_repo,
  local_rel_path = EXCLUDED.local_rel_path,
  enabled = EXCLUDED.enabled,
  updated_at = now()
RETURNING `+skillColumns,
			skill.SkillID, nullStr(skill.OwnerUserID), skill.Name, skill.Slug, skill.Version,
			skill.ContentSHA, skill.ArtifactURI, skill.Summary, skill.Description, skill.BodyMD,
			skill.DefaultGlobal, skill.Environments, skill.DisableModelInvocation, skill.Source,
			skill.Status, skill.PackageID, skill.SourceRepo, skill.LocalRelPath, skill.Enabled,
		)
		if err != nil {
			return mapPGErr(err)
		}
		saved, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[seams.Skill])
		if err != nil {
			return mapPGErr(err)
		}
		if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(revision), 0) + 1 FROM skill_revisions WHERE skill_id = $1`, saved.SkillID).Scan(&rev); err != nil {
			return mapPGErr(err)
		}
		_, err = tx.Exec(ctx, `
INSERT INTO skill_revisions (skill_id, revision, author_kind, author_id, description, body_md, content_sha)
VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			saved.SkillID, rev, authorKind, authorID, saved.Description, saved.BodyMD, saved.ContentSHA,
		)
		return mapPGErr(err)
	})
	if err != nil {
		return nil, 0, err
	}
	return &saved, rev, nil
}

func (s *Store) ListSkillRevisions(ctx context.Context, userID, skillID string) ([]seams.SkillRevision, error) {
	return list[seams.SkillRevision](ctx, s.account(userID), `
SELECT skill_id, revision, author_kind, author_id, description, body_md, content_sha, created_at
  FROM skill_revisions
 WHERE skill_id = $1
 ORDER BY revision DESC`, skillID)
}

func (s *Store) RevertSkill(ctx context.Context, userID, skillID string, revision int, authorID string) (*seams.Skill, error) {
	var saved seams.Skill
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		var revRow seams.SkillRevision
		rows, err := tx.Query(ctx, `
SELECT r.skill_id, r.revision, r.author_kind, r.author_id, r.description, r.body_md, r.content_sha, r.created_at
  FROM skill_revisions r
  JOIN skills s ON s.skill_id = r.skill_id
 WHERE r.skill_id = $1 AND r.revision = $2 AND (s.owner_user_id IS NULL OR s.owner_user_id = $3)`, skillID, revision, userID)
		if err != nil {
			return mapPGErr(err)
		}
		revRow, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[seams.SkillRevision])
		if err != nil {
			return mapPGErr(err)
		}
		srows, err := tx.Query(ctx, `
UPDATE skills
   SET description = $2, summary = $2, body_md = $3, content_sha = $4, status = 'ACTIVE', enabled = TRUE, updated_at = now()
 WHERE skill_id = $1 AND (owner_user_id IS NULL OR owner_user_id = $5)
RETURNING `+skillColumns, skillID, revRow.Description, revRow.BodyMD, revRow.ContentSHA, userID)
		if err != nil {
			return mapPGErr(err)
		}
		saved, err = pgx.CollectExactlyOneRow(srows, pgx.RowToStructByName[seams.Skill])
		if err != nil {
			return mapPGErr(err)
		}
		var nextRev int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(revision), 0) + 1 FROM skill_revisions WHERE skill_id = $1`, skillID).Scan(&nextRev); err != nil {
			return mapPGErr(err)
		}
		_, err = tx.Exec(ctx, `
INSERT INTO skill_revisions (skill_id, revision, author_kind, author_id, description, body_md, content_sha)
VALUES ($1,$2,'PERSON',$3,$4,$5,$6)`,
			skillID, nextRev, authorID, saved.Description, saved.BodyMD, saved.ContentSHA)
		return mapPGErr(err)
	})
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

func (s *Store) SaveBotBundle(ctx context.Context, bot seams.Bot, profile json.RawMessage, skill *seams.BotSkillBinding, server *seams.BotMCPBinding) error {
	if skill != nil && server != nil {
		return seams.ErrConflict
	}
	return s.withUserPGX(ctx, bot.UserID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE bots SET profile_json=$3 WHERE user_id=$1 AND bot_id=$2 AND profile_json=$4::jsonb`, bot.UserID, bot.BotID, profile, bot.ProfileJSON)
		if err != nil {
			return mapPGErr(err)
		}
		if tag.RowsAffected() != 1 {
			return seams.ErrConflict
		}
		within := func(_ context.Context, fn func(pgx.Tx) error) error { return fn(tx) }
		if skill != nil {
			skill.UserID, skill.BotID = bot.UserID, bot.BotID
			saved, err := saveSkillBinding(ctx, within, *skill)
			if err != nil {
				return err
			}
			*skill = *saved
		}
		if server != nil {
			server.UserID, server.BotID = bot.UserID, bot.BotID
			saved, err := saveMCPBinding(ctx, within, *server)
			if err != nil {
				return err
			}
			*server = *saved
		}
		return err
	})
}

func (s *Store) UpsertBotSkillBinding(ctx context.Context, b seams.BotSkillBinding) (*seams.BotSkillBinding, error) {
	return saveSkillBinding(ctx, s.account(b.UserID), b)
}

func saveSkillBinding(ctx context.Context, within transaction, b seams.BotSkillBinding) (*seams.BotSkillBinding, error) {
	b.Mode = cmp.Or(b.Mode, "ATTACHED")
	return one[seams.BotSkillBinding](ctx, within, `
INSERT INTO bot_skill_bindings (user_id, bot_id, skill_id, mode, pinned_rev, updated_at)
SELECT $1,$2,$3,$4,$5,now()
 WHERE EXISTS (SELECT 1 FROM bots WHERE bot_id = $2 AND user_id = $1)
   AND EXISTS (SELECT 1 FROM skills WHERE skill_id = $3 AND (owner_user_id IS NULL OR owner_user_id = $1))
ON CONFLICT (bot_id, skill_id) DO UPDATE SET
  mode = EXCLUDED.mode,
  pinned_rev = EXCLUDED.pinned_rev,
  updated_at = now()
RETURNING user_id, bot_id, skill_id, mode, pinned_rev, updated_at`,
		b.UserID, b.BotID, b.SkillID, b.Mode, b.PinnedRev)
}

func (s *Store) ListBotSkillBindings(ctx context.Context, userID, botID string) ([]seams.BotSkillBinding, error) {
	return list[seams.BotSkillBinding](ctx, s.account(userID), `
SELECT user_id, bot_id, skill_id, mode, pinned_rev, updated_at
  FROM bot_skill_bindings
 WHERE user_id = $1 AND ($2 = '' OR bot_id = $2)
 ORDER BY bot_id, skill_id`, userID, botID)
}

// --- M6: Three-dimensional MCP Servers, Bot MCP Bindings & Tool Cache ---

const mcpServerColumns = `server_id, user_id, name, scope_default,
 COALESCE(tenant_scope,'USER') AS tenant_scope, COALESCE(package_id,'') AS package_id,
 transport, placement, endpoint_url, command_json, headers_json, secret_ref,
 COALESCE(auth_enc,'') AS auth_enc, COALESCE(auth_hint,'') AS auth_hint, COALESCE(oauth_enc,'') AS oauth_enc,
 custom_instructions, config_sha256, enabled, created_at, updated_at`

func (s *Store) ListMCPServers(ctx context.Context, userID string) ([]seams.MCPServer, error) {
	return list[seams.MCPServer](ctx, s.account(userID), `
SELECT `+mcpServerColumns+` FROM mcp_servers
 WHERE tenant_scope = 'GLOBAL' OR user_id = $1
 ORDER BY name ASC`, userID)
}

func (s *Store) GetMCPServer(ctx context.Context, userID, serverID string) (*seams.MCPServer, error) {
	return one[seams.MCPServer](ctx, s.account(userID), `
SELECT `+mcpServerColumns+` FROM mcp_servers
 WHERE (tenant_scope = 'GLOBAL' OR user_id = $1) AND (server_id = $2 OR name = $2)
 ORDER BY CASE WHEN user_id = $1 THEN 0 ELSE 1 END
 LIMIT 1`, userID, serverID)
}

func (s *Store) UpsertMCPServer(ctx context.Context, srv seams.MCPServer) (*seams.MCPServer, error) {
	srv.ScopeDefault = cmp.Or(srv.ScopeDefault, "GLOBAL")
	srv.TenantScope = strings.ToUpper(cmp.Or(srv.TenantScope, "USER"))
	srv.Placement = cmp.Or(srv.Placement, "AUTO")
	txFn := s.account(srv.UserID)
	if srv.TenantScope == "GLOBAL" {
		txFn = s.withWorkerPGX
	}
	var saved *seams.MCPServer
	err := txFn(ctx, func(tx pgx.Tx) error {
		within := func(_ context.Context, fn func(pgx.Tx) error) error { return fn(tx) }
		old, err := one[seams.MCPServer](ctx, within, `SELECT `+mcpServerColumns+` FROM mcp_servers WHERE user_id=$1 AND name=$2 FOR UPDATE`, srv.UserID, srv.Name)
		switch err {
		case nil:
			moved, err := mcpconfig.Merge(*old, &srv)
			if err != nil {
				return err
			}
			if moved {
				if _, err := tx.Exec(ctx, `DELETE FROM mcp_tool_cache WHERE server_id=$1`, old.ServerID); err != nil {
					return mapPGErr(err)
				}
			}
		case seams.ErrNotFound:
			if srv.ServerID == "" {
				srv.ServerID = "mcp_" + uuid.NewString()[:12]
			}
		default:
			return err
		}
		saved, err = one[seams.MCPServer](ctx, within, `
INSERT INTO mcp_servers (
  server_id, user_id, name, scope_default, tenant_scope, package_id, transport, placement,
  endpoint_url, command_json, headers_json, secret_ref, auth_enc, auth_hint, oauth_enc,
  custom_instructions, config_sha256, enabled, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,now())
ON CONFLICT (user_id, name) DO UPDATE SET
  scope_default = EXCLUDED.scope_default,
  tenant_scope = EXCLUDED.tenant_scope,
  package_id = EXCLUDED.package_id,
  transport = EXCLUDED.transport,
  placement = EXCLUDED.placement,
  endpoint_url = EXCLUDED.endpoint_url,
  command_json = EXCLUDED.command_json,
  headers_json = EXCLUDED.headers_json,
  secret_ref = EXCLUDED.secret_ref,
  auth_enc = EXCLUDED.auth_enc,
  auth_hint = EXCLUDED.auth_hint,
  oauth_enc = EXCLUDED.oauth_enc,
  custom_instructions = EXCLUDED.custom_instructions,
  config_sha256 = EXCLUDED.config_sha256,
  enabled = EXCLUDED.enabled,
  updated_at = now()
WHERE $19 AND mcp_servers.server_id = EXCLUDED.server_id
RETURNING `+mcpServerColumns,
			srv.ServerID, srv.UserID, srv.Name, srv.ScopeDefault, srv.TenantScope, srv.PackageID,
			srv.Transport, srv.Placement, srv.EndpointURL, jsonOrEmptyObj(srv.CommandJSON),
			jsonOrEmptyObj(srv.HeadersJSON), srv.SecretRef, srv.AuthEnc, srv.AuthHint, srv.OAuthEnc,
			srv.CustomInstructions, srv.ConfigSHA256, srv.Enabled, old != nil)
		if err == seams.ErrNotFound {
			return seams.ErrConflict
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}

func (s *Store) DeleteMCPServer(ctx context.Context, userID, serverID string) error {
	return execOne(ctx, s.account(userID), `DELETE FROM mcp_servers WHERE user_id = $1 AND (server_id = $2 OR name = $2)`, userID, serverID)
}

func (s *Store) UpsertBotMCPBinding(ctx context.Context, b seams.BotMCPBinding) (*seams.BotMCPBinding, error) {
	return saveMCPBinding(ctx, s.account(b.UserID), b)
}

func saveMCPBinding(ctx context.Context, within transaction, b seams.BotMCPBinding) (*seams.BotMCPBinding, error) {
	disabled := b.DisabledTools
	if disabled == nil {
		disabled = []string{}
	}
	return one[seams.BotMCPBinding](ctx, within, `
INSERT INTO bot_mcp_bindings (user_id, bot_id, server_id, enabled, placement_override, disabled_tools, tool_permissions_json, updated_at)
SELECT $1,$2,$3,$4,$5,$6,$7,now()
 WHERE EXISTS (SELECT 1 FROM bots WHERE bot_id = $2 AND user_id = $1)
   AND EXISTS (SELECT 1 FROM mcp_servers WHERE server_id = $3 AND (tenant_scope = 'GLOBAL' OR user_id = $1))
ON CONFLICT (bot_id, server_id) DO UPDATE SET
  enabled = EXCLUDED.enabled,
  placement_override = EXCLUDED.placement_override,
  disabled_tools = EXCLUDED.disabled_tools,
  tool_permissions_json = EXCLUDED.tool_permissions_json,
  updated_at = now()
RETURNING user_id, bot_id, server_id, enabled, COALESCE(placement_override,'') AS placement_override, disabled_tools, tool_permissions_json, updated_at`,
		b.UserID, b.BotID, b.ServerID, b.Enabled, nullStr(b.PlacementOverride), disabled, jsonOrEmptyObj(b.ToolPermissionsJSON))
}

func (s *Store) ListBotMCPBindings(ctx context.Context, userID, botID string) ([]seams.BotMCPBinding, error) {
	return list[seams.BotMCPBinding](ctx, s.account(userID), `
SELECT user_id, bot_id, server_id, enabled, COALESCE(placement_override,'') AS placement_override, disabled_tools, tool_permissions_json, updated_at
  FROM bot_mcp_bindings
 WHERE user_id = $1 AND ($2 = '' OR bot_id = $2)
 ORDER BY bot_id, server_id`, userID, botID)
}

func (s *Store) ReplaceMCPToolCache(ctx context.Context, userID, serverID string, tools []seams.MCPToolCacheEntry) error {
	var ownerID, tenantScope string
	if err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		return mapPGErr(tx.QueryRow(ctx, `
SELECT user_id, COALESCE(tenant_scope, 'USER')
  FROM mcp_servers
 WHERE server_id = $1`, serverID).Scan(&ownerID, &tenantScope))
	}); err != nil {
		return err
	}
	if ownerID != userID {
		return seams.ErrForbidden
	}

	replaceFn := func(tx pgx.Tx) error {
		var updatedAt time.Time
		if err := tx.QueryRow(ctx, `SELECT updated_at FROM mcp_servers WHERE server_id=$1 AND user_id=$2 FOR UPDATE`, serverID, userID).Scan(&updatedAt); err != nil {
			return mapPGErr(err)
		}
		if mcpconfig.StaleProbe(ctx, updatedAt) {
			return seams.ErrConflict
		}
		if _, err := tx.Exec(ctx, `DELETE FROM mcp_tool_cache WHERE server_id = $1`, serverID); err != nil {
			return mapPGErr(err)
		}
		for _, t := range tools {
			if t.ToolName == "" {
				continue
			}
			if _, err := tx.Exec(ctx, `
INSERT INTO mcp_tool_cache (server_id, tool_name, description, input_schema_json, output_schema_json, annotations_json, fetched_at)
VALUES ($1,$2,$3,$4,$5,$6,now())
ON CONFLICT (server_id, tool_name) DO UPDATE SET
  description = EXCLUDED.description,
  input_schema_json = EXCLUDED.input_schema_json,
  output_schema_json = EXCLUDED.output_schema_json,
  annotations_json = EXCLUDED.annotations_json,
  fetched_at = now()`,
				serverID, t.ToolName, t.Description, jsonOrEmptyObj(t.InputSchemaJSON), jsonOrEmptyObj(t.OutputSchemaJSON), jsonOrEmptyObj(t.AnnotationsJSON),
			); err != nil {
				return mapPGErr(err)
			}
		}
		return nil
	}

	if strings.EqualFold(tenantScope, "GLOBAL") {
		return s.withWorkerPGX(ctx, replaceFn)
	}
	return s.withUserPGX(ctx, userID, replaceFn)
}

func (s *Store) ListMCPToolCache(ctx context.Context, userID, serverID string) ([]seams.MCPToolCacheEntry, error) {
	return list[seams.MCPToolCacheEntry](ctx, s.account(userID), `
SELECT c.server_id, c.tool_name, c.description, c.input_schema_json, c.output_schema_json, c.annotations_json, c.fetched_at
  FROM mcp_tool_cache c
  JOIN mcp_servers m ON m.server_id = c.server_id
 WHERE (m.tenant_scope = 'GLOBAL' OR m.user_id = $1) AND ($2 = '' OR c.server_id = $2)
 ORDER BY c.server_id, c.tool_name`, userID, serverID)
}
