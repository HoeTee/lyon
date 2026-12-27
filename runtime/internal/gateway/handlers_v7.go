package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/core"
	"github.com/king-ly01/lyon-core/internal/market"
	"github.com/king-ly01/lyon-core/internal/plugins/mcpclient"
	"github.com/king-ly01/lyon-core/internal/plugins/store/mcpconfig"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// ResolveMCPPlacement applies M6 auto-placement rules:
//   - Registered STDIO -> CLOUD_WORKSPACE
//   - STREAMABLE_HTTP / HTTP_SSE pointing to localhost/loopback -> LOCAL_DAEMON
//   - STREAMABLE_HTTP / HTTP_SSE pointing to remote host -> CLOUD_GATEWAY
func ResolveMCPPlacement(transport, placement, endpointURL string) string {
	t := strings.ToUpper(strings.TrimSpace(transport))
	p := strings.ToUpper(strings.TrimSpace(placement))
	if t == "STDIO" {
		return "CLOUD_WORKSPACE"
	}
	if mcpclient.IsLocalhostURL(endpointURL) {
		if p == "CLOUD_WORKSPACE" {
			return "CLOUD_WORKSPACE"
		}
		return "LOCAL_DAEMON"
	}
	if p != "" && p != "AUTO" {
		return p
	}
	return "CLOUD_GATEWAY"
}

// --- M5: Skills v2 REST Handlers ---

type createSkillV2Req struct {
	RequestID              string   `json:"request_id,omitempty"`
	SkillID                string   `json:"skill_id,omitempty"`
	Name                   string   `json:"name"`
	Slug                   string   `json:"slug,omitempty"`
	Version                string   `json:"version,omitempty"`
	Description            string   `json:"description,omitempty"`
	Summary                string   `json:"summary,omitempty"`
	BodyMD                 string   `json:"body_md"`
	DefaultGlobal          bool     `json:"default_global,omitempty"`
	Environments           []string `json:"environments,omitempty"`
	DisableModelInvocation bool     `json:"disable_model_invocation,omitempty"`
	Source                 string   `json:"source,omitempty"`
	Status                 string   `json:"status,omitempty"`
	Public                 bool     `json:"public,omitempty"`
}

func (s *PublicServer) handleCreateSkillV2(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	var req createSkillV2Req
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "name is required")
		return
	}
	if strings.TrimSpace(req.BodyMD) == "" && strings.TrimSpace(req.Description) == "" && strings.TrimSpace(req.Summary) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "body_md or description is required")
		return
	}
	owner := p.UserID
	if req.Public && p.Origin == seams.OriginHuman && p.Role == "admin" {
		owner = ""
	}
	desc := cmp.Or(strings.TrimSpace(req.Description), strings.TrimSpace(req.Summary))
	envs := req.Environments
	if len(envs) == 0 {
		envs = []string{"CLOUD", "LOCAL"}
	}
	sk := seams.Skill{
		SkillID:                strings.TrimSpace(req.SkillID),
		OwnerUserID:            owner,
		Name:                   name,
		Slug:                   strings.TrimSpace(req.Slug),
		Version:                cmp.Or(strings.TrimSpace(req.Version), "1.0.0"),
		Summary:                desc,
		Description:            desc,
		BodyMD:                 req.BodyMD,
		DefaultGlobal:          req.DefaultGlobal,
		Environments:           envs,
		DisableModelInvocation: req.DisableModelInvocation,
		Source:                 cmp.Or(strings.ToUpper(strings.TrimSpace(req.Source)), "USER"),
		Status:                 cmp.Or(strings.ToUpper(strings.TrimSpace(req.Status)), "ACTIVE"),
		Enabled:                true,
		CreatedAt:              time.Now().UTC(),
	}
	if sk.SkillID != "" {
		previous, err := s.repo.GetSkill(r.Context(), p.UserID, sk.SkillID)
		if err != nil && !errors.Is(err, seams.ErrNotFound) {
			mapError(w, r, err)
			return
		}
		if previous != nil && previous.SkillID == sk.SkillID && previous.PackageID != "" {
			sk.PackageID, sk.LocalRelPath, sk.SourceRepo = previous.PackageID, previous.LocalRelPath, previous.SourceRepo
			sk.RestrictPackageEnv()
		}
	}
	authorKind := "PERSON"
	if p.Origin != seams.OriginHuman {
		authorKind = "BOT"
	}
	saved, rev, err := s.repo.UpsertSkill(r.Context(), sk, authorKind, p.UserID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"skill":    saved,
		"skill_id": saved.SkillID,
		"slug":     saved.Slug,
		"revision": rev,
	})
}

func (s *PublicServer) handleListSkillRevisions(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	sid := r.PathValue("sid")
	revs, err := s.repo.ListSkillRevisions(r.Context(), p.UserID, sid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if revs == nil {
		revs = []seams.SkillRevision{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"skill_id": sid, "revisions": revs})
}

type revertSkillReq struct {
	Revision int `json:"revision"`
}

func (s *PublicServer) handleRevertSkill(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if p.Origin != seams.OriginHuman {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "HUMAN_ORIGIN required to revert skills")
		return
	}
	sid := r.PathValue("sid")
	var req revertSkillReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	if req.Revision <= 0 {
		writeError(w, r, http.StatusBadRequest, "INVALID", "revision must be > 0")
		return
	}
	saved, err := s.repo.RevertSkill(r.Context(), p.UserID, sid, req.Revision, p.UserID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	saved.RestrictPackageEnv()
	writeJSON(w, http.StatusOK, saved)
}

type botSkillBindingReq struct {
	Mode      string `json:"mode"` // ATTACHED | PINNED_ALWAYS | DISABLED
	PinnedRev *int   `json:"pinned_rev,omitempty"`
}

func (s *PublicServer) handleUpsertBotSkillBinding(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	bid := r.PathValue("bid")
	sid := r.PathValue("sid")
	var req botSkillBindingReq
	if err := decodeStrictJSON(r, &req, true); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	mode := strings.ToUpper(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "ATTACHED"
	}
	switch mode {
	case "ATTACHED", "PINNED_ALWAYS", "DISABLED":
	default:
		writeError(w, r, http.StatusBadRequest, "INVALID", "mode must be ATTACHED, PINNED_ALWAYS, or DISABLED")
		return
	}
	// Resolve skill by ID or slug so callers can pass either.
	if sk, err := s.repo.GetSkill(r.Context(), p.UserID, sid); err == nil && sk != nil {
		sid = sk.SkillID
	}
	bot, err := s.repo.GetBot(r.Context(), p.UserID, bid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	binding := seams.BotSkillBinding{
		UserID:    p.UserID,
		BotID:     bid,
		SkillID:   sid,
		Mode:      mode,
		PinnedRev: req.PinnedRev,
	}
	v := core.BotBundles{Explicit: core.ParseBotBundleBindings(bot.ProfileJSON)}.Binding("skill:"+sid, "")
	v.Enabled, v.Mode = mode != "DISABLED", mode
	err = s.saveBundle(r.Context(), bot, "skill:"+sid, v, &binding, nil)
	if err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, binding)
}

// --- M6: MCP v2 REST Handlers ---

func (s *PublicServer) handleListMCPServers(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	ctx := r.Context()
	servers, err := s.repo.ListMCPServers(ctx, p.UserID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	cachedTools, _ := s.repo.ListMCPToolCache(ctx, p.UserID, "")
	toolsByServer := map[string][]seams.MCPToolCacheEntry{}
	for _, t := range cachedTools {
		toolsByServer[t.ServerID] = append(toolsByServer[t.ServerID], t)
	}
	type serverView struct {
		publicMCPServer
		EffectivePlacement string                    `json:"effective_placement"`
		Tools              []seams.MCPToolCacheEntry `json:"tools"`
	}
	views := make([]serverView, 0, len(servers))
	for _, srv := range servers {
		tools := toolsByServer[srv.ServerID]
		if tools == nil {
			tools = []seams.MCPToolCacheEntry{}
		}
		views = append(views, serverView{
			publicMCPServer:    publicServerMetadata(srv),
			EffectivePlacement: srv.WithMarketPlacement(ResolveMCPPlacement(srv.Transport, srv.Placement, srv.EndpointURL)),
			Tools:              tools,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": views})
}

type upsertMCPServerReq struct {
	ServerID           string          `json:"server_id,omitempty"`
	Name               string          `json:"name"`
	ScopeDefault       string          `json:"scope_default,omitempty"` // GLOBAL | OPT_IN
	Transport          string          `json:"transport"`               // STDIO | STREAMABLE_HTTP | HTTP_SSE
	Placement          string          `json:"placement,omitempty"`     // AUTO | CLOUD_GATEWAY | CLOUD_WORKSPACE | LOCAL_DAEMON
	EndpointURL        string          `json:"endpoint_url,omitempty"`
	CommandJSON        json.RawMessage `json:"command_json,omitempty"`
	HeadersJSON        json.RawMessage `json:"headers_json,omitempty"`
	SecretRef          string          `json:"secret_ref,omitempty"`
	CustomInstructions string          `json:"custom_instructions,omitempty"`
	ConfigSHA256       string          `json:"config_sha256,omitempty"`
	Enabled            *bool           `json:"enabled,omitempty"`
	SkipProbe          bool            `json:"skip_probe,omitempty"`
}

func validateMCPSecretRef(p seams.Principal, secretRef string) error {
	ref := strings.TrimSpace(secretRef)
	if strings.HasPrefix(ref, "env:") {
		envKey := strings.TrimSpace(strings.TrimPrefix(ref, "env:"))
		if !isAdminPrincipal(p) || !strings.HasPrefix(envKey, mcpSecretEnvPrefix) {
			return fmt.Errorf("%w: env: secret_ref requires admin role and %s prefix", seams.ErrForbidden, mcpSecretEnvPrefix)
		}
	}
	return nil
}

func (s *PublicServer) handleUpsertMCPServer(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "HUMAN_ORIGIN required to configure MCP servers")
		return
	}
	var req upsertMCPServerReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	transport := strings.ToUpper(strings.TrimSpace(req.Transport))
	if name == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "name is required")
		return
	}
	switch transport {
	case "STDIO", "STREAMABLE_HTTP", "HTTP_SSE":
	default:
		writeError(w, r, http.StatusBadRequest, "INVALID", "transport must be STDIO, STREAMABLE_HTTP, or HTTP_SSE")
		return
	}
	if transport != "STDIO" && strings.TrimSpace(req.EndpointURL) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "endpoint_url is required for HTTP transports")
		return
	}
	scopeDefault := strings.ToUpper(strings.TrimSpace(req.ScopeDefault))
	if scopeDefault == "" {
		scopeDefault = "GLOBAL"
	}
	if scopeDefault != "GLOBAL" && scopeDefault != "OPT_IN" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "scope_default must be GLOBAL or OPT_IN")
		return
	}
	placement := strings.ToUpper(strings.TrimSpace(req.Placement))
	if transport == "STDIO" {
		placement = "CLOUD_WORKSPACE"
	} else if placement == "" {
		placement = "AUTO"
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	secretRef := strings.TrimSpace(req.SecretRef)
	if secretRef == "***" {
		secretRef = ""
	}
	if err := validateMCPSecretRef(p, secretRef); err != nil {
		mapError(w, r, err)
		return
	}
	if secretRef != "" && !strings.HasPrefix(secretRef, "v1:") && !strings.HasPrefix(secretRef, "env:") {
		if s.secretBox == nil {
			writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "credential encryption not configured")
			return
		}
		enc, encErr := s.secretBox.Encrypt(secretRef)
		if encErr != nil {
			writeError(w, r, http.StatusInternalServerError, "INTERNAL", "encrypt secret_ref failed")
			return
		}
		secretRef = enc
	}
	headers, ok := s.protectHeaders(w, r, req.HeadersJSON)
	if !ok {
		return
	}
	saved, err := s.repo.UpsertMCPServer(r.Context(), seams.MCPServer{
		UserID:             p.UserID,
		Name:               name,
		ScopeDefault:       scopeDefault,
		Transport:          transport,
		Placement:          placement,
		EndpointURL:        strings.TrimSpace(req.EndpointURL),
		CommandJSON:        req.CommandJSON,
		HeadersJSON:        headers,
		SecretRef:          secretRef,
		CustomInstructions: req.CustomInstructions,
		ConfigSHA256:       strings.TrimSpace(req.ConfigSHA256),
		Enabled:            enabled,
	})
	if err != nil {
		mapError(w, r, err)
		return
	}

	effPlacement := saved.WithMarketPlacement(ResolveMCPPlacement(saved.Transport, saved.Placement, saved.EndpointURL))
	var probeErrStr string
	var probedTools []seams.MCPToolCacheEntry
	if enabled && !req.SkipProbe && effPlacement == "CLOUD_GATEWAY" && saved.EndpointURL != "" {
		probedTools, probeErrStr = s.probeRemoteMCPTools(r.Context(), *saved)
	}
	if probedTools == nil {
		probedTools = []seams.MCPToolCacheEntry{}
	}
	masked := publicServerMetadata(*saved)
	writeJSON(w, http.StatusCreated, map[string]any{
		"server":              &masked,
		"effective_placement": effPlacement,
		"tools":               probedTools,
		"probe_error":         probeErrStr,
	})
}

type publicMCPServer struct {
	ServerID       string `json:"server_id"`
	Name           string `json:"name"`
	ScopeDefault   string `json:"scope_default"`
	TenantScope    string `json:"tenant_scope,omitempty"`
	PackageID      string `json:"package_id,omitempty"`
	Transport      string `json:"transport"`
	Placement      string `json:"placement"`
	Enabled        bool   `json:"enabled"`
	HasCredentials bool   `json:"has_credentials"`
	SecretHint     string `json:"secret_hint,omitempty"`
}

func publicServerMetadata(s seams.MCPServer) publicMCPServer {
	s.Placement = s.WithMarketPlacement(s.Placement)
	var headers map[string]json.RawMessage
	_ = json.Unmarshal(s.HeadersJSON, &headers)
	v := publicMCPServer{ServerID: s.ServerID, Name: s.Name, ScopeDefault: s.ScopeDefault, TenantScope: s.TenantScope, PackageID: s.PackageID, Transport: s.Transport, Placement: s.Placement, Enabled: s.Enabled,
		HasCredentials: len(headers) > 0 || s.SecretRef != "" || s.AuthEnc != "" || s.OAuthEnc != "" || s.AuthHint != ""}
	if v.HasCredentials {
		v.SecretHint = "****"
	}
	return v
}

func (s *PublicServer) probeRemoteMCPTools(ctx context.Context, srv seams.MCPServer) ([]seams.MCPToolCacheEntry, string) {
	headers := resolveMCPHeaders(s.secretBox, srv.HeadersJSON)
	bearer, err := resolveMCPSecret(s.secretBox, cmp.Or(srv.SecretRef, srv.AuthEnc))
	if err != nil {
		return nil, "MCP credential unavailable"
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cl := mcpclient.NewClient(mcpclient.ServerConfig{
		EndpointURL:       srv.EndpointURL,
		Transport:         srv.Transport,
		Headers:           headers,
		BearerToken:       bearer,
		Timeout:           10 * time.Second,
		AllowPrivateHosts: allowPrivateMCPEndpoints(),
	})
	defer func() { _ = cl.Close() }()
	specs, err := cl.ListTools(probeCtx)
	if err != nil {
		return nil, "MCP tools probe failed"
	}
	entries := make([]seams.MCPToolCacheEntry, 0, len(specs))
	now := time.Now().UTC()
	for _, sp := range specs {
		ann := sp.Annotations
		if len(ann) == 0 {
			ann, _ = json.Marshal(map[string]any{
				"readOnlyHint":    sp.ReadOnlyHint,
				"destructiveHint": sp.DestructiveHint,
			})
		}
		entries = append(entries, seams.MCPToolCacheEntry{
			ServerID:        srv.ServerID,
			ToolName:        sp.Name,
			Description:     sp.Description,
			InputSchemaJSON: sp.InputSchema,
			AnnotationsJSON: ann,
			FetchedAt:       now,
		})
	}
	if err := mcpconfig.CacheProbe(ctx, s.repo, srv, entries); err != nil {
		return nil, "MCP tool cache update failed"
	}
	return entries, ""
}

type patchMCPServerReq struct {
	Transport          *string         `json:"transport,omitempty"`
	ScopeDefault       *string         `json:"scope_default,omitempty"`
	Placement          *string         `json:"placement,omitempty"`
	EndpointURL        *string         `json:"endpoint_url,omitempty"`
	CommandJSON        json.RawMessage `json:"command_json,omitempty"`
	HeadersJSON        json.RawMessage `json:"headers_json,omitempty"`
	SecretRef          *string         `json:"secret_ref,omitempty"`
	CustomInstructions *string         `json:"custom_instructions,omitempty"`
	Enabled            *bool           `json:"enabled,omitempty"`
	RefreshTools       bool            `json:"refresh_tools,omitempty"`
}

func (s *PublicServer) handlePatchMCPServer(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "HUMAN_ORIGIN required to update MCP servers")
		return
	}
	sid := r.PathValue("sid")
	srv, err := s.repo.GetMCPServer(r.Context(), p.UserID, sid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if (strings.EqualFold(srv.TenantScope, "GLOBAL") && !isAdminPrincipal(p)) ||
		(!strings.EqualFold(srv.TenantScope, "GLOBAL") && srv.UserID != p.UserID) {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "insufficient permissions to modify this MCP server")
		return
	}
	var req patchMCPServerReq
	if err := decodeStrictJSON(r, &req, true); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	original := *srv
	if req.ScopeDefault != nil {
		srv.ScopeDefault = strings.ToUpper(strings.TrimSpace(*req.ScopeDefault))
	}
	if req.Placement != nil {
		srv.Placement = strings.ToUpper(strings.TrimSpace(*req.Placement))
	}
	if req.EndpointURL != nil {
		srv.EndpointURL = strings.TrimSpace(*req.EndpointURL)
	}
	if req.Transport != nil {
		srv.Transport = strings.ToUpper(strings.TrimSpace(*req.Transport))
		switch srv.Transport {
		case "STDIO":
		case "STREAMABLE_HTTP", "HTTP_SSE":
			if srv.EndpointURL == "" {
				writeError(w, r, http.StatusBadRequest, "INVALID", "endpoint_url is required for HTTP transports")
				return
			}
		default:
			writeError(w, r, http.StatusBadRequest, "INVALID", "unsupported MCP transport")
			return
		}
	}
	if len(req.CommandJSON) > 0 {
		srv.CommandJSON = req.CommandJSON
	}
	if mcpconfig.DestinationChanged(original, *srv) {
		srv.HeadersJSON = nil
		srv.SecretRef, srv.AuthEnc, srv.AuthHint, srv.OAuthEnc = "", "", "", ""
	}
	if len(req.HeadersJSON) > 0 {
		headers, ok := s.protectHeaders(w, r, req.HeadersJSON)
		if !ok {
			return
		}
		srv.HeadersJSON = headers
	}
	if req.SecretRef != nil {
		sr := strings.TrimSpace(*req.SecretRef)
		if err := validateMCPSecretRef(p, sr); err != nil {
			mapError(w, r, err)
			return
		}
		if sr != "" && sr != "***" {
			if !strings.HasPrefix(sr, "v1:") && !strings.HasPrefix(sr, "env:") {
				if s.secretBox == nil {
					writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "credential encryption not configured")
					return
				}
				enc, encErr := s.secretBox.Encrypt(sr)
				if encErr != nil {
					writeError(w, r, http.StatusInternalServerError, "INTERNAL", "encrypt secret_ref failed")
					return
				}
				sr = enc
			}
			srv.SecretRef = sr
			srv.AuthEnc, srv.AuthHint, srv.OAuthEnc = "", "", ""
		}
	}
	if req.CustomInstructions != nil {
		srv.CustomInstructions = *req.CustomInstructions
	}
	if req.Enabled != nil {
		srv.Enabled = *req.Enabled
	}
	srv.Placement = srv.WithMarketPlacement(srv.Placement)
	saved, err := s.repo.UpsertMCPServer(r.Context(), *srv)
	if err != nil {
		mapError(w, r, err)
		return
	}
	effPlacement := saved.WithMarketPlacement(ResolveMCPPlacement(saved.Transport, saved.Placement, saved.EndpointURL))
	var probeErrStr string
	if req.RefreshTools && saved.Enabled && effPlacement == "CLOUD_GATEWAY" {
		_, probeErrStr = s.probeRemoteMCPTools(r.Context(), *saved)
	}
	masked := publicServerMetadata(*saved)
	writeJSON(w, http.StatusOK, map[string]any{
		"server":              &masked,
		"effective_placement": effPlacement,
		"probe_error":         probeErrStr,
	})
}

func (s *PublicServer) handleDeleteMCPServer(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "HUMAN_ORIGIN required to delete MCP servers")
		return
	}
	sid := r.PathValue("sid")
	if err := s.repo.DeleteMCPServer(r.Context(), p.UserID, sid); err != nil {
		mapError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *PublicServer) protectHeaders(w http.ResponseWriter, r *http.Request, raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	var headers map[string]string
	if json.Unmarshal(raw, &headers) != nil {
		writeError(w, r, 400, "INVALID", "expected a header map")
		return nil, false
	}
	data, err := market.ProtectMCPHeaders(s.secretBox, headers)
	if err != nil {
		writeError(w, r, 503, "INTERNAL", "cannot protect MCP headers")
		return nil, false
	}
	return data, true
}

type botMCPBindingReq struct {
	Enabled             *bool             `json:"enabled,omitempty"`
	PlacementOverride   *string           `json:"placement_override,omitempty"`
	DisabledTools       []string          `json:"disabled_tools,omitempty"`
	ToolPermissions     map[string]string `json:"tool_permissions,omitempty"`
	ToolPermissionsJSON json.RawMessage   `json:"tool_permissions_json,omitempty"`
}

func (s *PublicServer) handleUpsertBotMCPBinding(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	bid := r.PathValue("bid")
	srv, err := s.repo.GetMCPServer(r.Context(), p.UserID, cmp.Or(r.PathValue("sid"), r.PathValue("mid")))
	if err != nil {
		mapError(w, r, err)
		return
	}
	sid := srv.ServerID
	var req botMCPBindingReq
	if err := decodeStrictJSON(r, &req, true); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	pool, err := s.bundlePool(r.Context(), p.UserID, bid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	saved, exists := pool.Servers[sid]
	id := "mcp:" + sid
	binding := pool.Binding(id, srv.PackageID, srv.Name)
	if !exists {
		if binding.Inherited && (req.Enabled == nil || req.DisabledTools != nil || req.ToolPermissions != nil || req.ToolPermissionsJSON != nil || req.PlacementOverride != nil) {
			writeError(w, r, 409, "CONFLICT", "explicit mount required to override an inherited server")
			return
		}
		saved = seams.BotMCPBinding{UserID: p.UserID, BotID: bid, ServerID: sid, Enabled: true, DisabledTools: binding.DisabledTools}
		if binding.UpdatedAt != "" {
			saved.Enabled = binding.Enabled
		}
	}
	if req.Enabled != nil {
		saved.Enabled = *req.Enabled
	}
	if req.DisabledTools != nil {
		saved.DisabledTools = req.DisabledTools
	}
	if req.PlacementOverride != nil {
		saved.PlacementOverride = strings.ToUpper(strings.TrimSpace(*req.PlacementOverride))
		if saved.PlacementOverride != "" {
			saved.PlacementOverride = srv.WithMarketPlacement(saved.PlacementOverride)
		}
	}
	if len(req.ToolPermissionsJSON) > 0 && (req.ToolPermissions != nil || json.Unmarshal(req.ToolPermissionsJSON, &req.ToolPermissions) != nil || req.ToolPermissions == nil) {
		writeError(w, r, 400, "INVALID", "expected one permission map")
		return
	}
	if req.ToolPermissions != nil {
		clean := make(map[string]string, len(req.ToolPermissions))
		for k, v := range req.ToolPermissions {
			uv := strings.ToUpper(strings.TrimSpace(v))
			switch uv {
			case "ALLOW", "ASK", "DENY":
				clean[k] = uv
			default:
				writeError(w, r, http.StatusBadRequest, "INVALID", "tool_permissions values must be ALLOW, ASK, or DENY")
				return
			}
		}
		saved.ToolPermissionsJSON, _ = json.Marshal(clean)
	}
	mode := "ATTACHED"
	if binding.Mode == "PINNED_ALWAYS" {
		mode = binding.Mode
	}
	err = s.saveBundle(r.Context(), pool.bot, id, core.BundleBinding{Enabled: saved.Enabled, Mode: mode, DisabledTools: saved.DisabledTools}, nil, &saved, srv.Name)
	if err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}
