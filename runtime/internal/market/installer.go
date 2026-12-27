package market

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/netguard"
	"github.com/king-ly01/lyon-core/internal/plugins/mcpclient"
	"github.com/king-ly01/lyon-core/internal/plugins/store/mcpconfig"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-sdk/pluginv1"
)

const (
	inlineArchiveThreshold = 512 * 1024 // 512 KiB
	packagePresignTTL      = 15 * time.Minute
	remoteMCPProbeTimeout  = 10 * time.Second
)

// RemoteMCPProber probes a remote MCP endpoint via tools/list before committing an install.
type RemoteMCPProber func(ctx context.Context, cfg mcpclient.ServerConfig) ([]mcpclient.ToolSpec, error)

// RegistryVersionBumper notifies the pluginbus registry that capability metadata changed.
type RegistryVersionBumper interface {
	BumpVersion(ctx context.Context) (int64, error)
}

func defaultRemoteMCPProber(ctx context.Context, cfg mcpclient.ServerConfig) ([]mcpclient.ToolSpec, error) {
	cl := mcpclient.NewClient(cfg)
	defer func() { _ = cl.Close() }()
	return cl.ListTools(ctx)
}

// WorkspaceDispatcher abstracts tunnel dispatch and Plane-1 SSE emission implemented by Control Plane.
type WorkspaceDispatcher interface {
	OnlineWorkspaces(userID string) []string
	SendWorkspacePkg(ctx context.Context, workspaceID string, req *handsv1.WorkspacePkgReq) (*handsv1.ResultFrame, error)
	EmitPackageSyncEvent(ctx context.Context, userID, workspaceID, packageID, status, errMsg string)
}

// Service manages the capability market catalog, GitHub/upload bundling,
// atomic persistence across skills/mcp_servers/user_packages, and workspace fanout sync.
type Service struct {
	PluginsDir string
	Repo       seams.Repository
	Artifacts  seams.ArtifactStore
	SecretBox  *secretbox.Box
	Dispatcher WorkspaceDispatcher
	HTTPClient *http.Client          // optional override for tests; nil uses netguard.NewSSRFProtectedClient
	MCPProber  RemoteMCPProber       // optional override for tests; nil uses SSRF-protected mcpclient.ListTools
	Registry   RegistryVersionBumper // optional; notified on install/uninstall to trigger snapshot rebuild
}

// PresetView enriches a curated MarketPreset with live installation and sync state.
type PresetView struct {
	pluginv1.MarketPreset
	Installed        bool   `json:"installed"`
	InstalledVersion string `json:"installed_version,omitempty"`
	SkillCount       int    `json:"skill_count,omitempty"`
	SyncStatus       string `json:"sync_status,omitempty"`
}

// PackageView represents an installed UserPackage along with per-workspace sync statuses.
type PackageView struct {
	seams.UserPackage
	WorkspaceSyncs []seams.WorkspacePackageSync `json:"workspace_syncs,omitempty"`
}

// InstallRequest describes a POST /v1/market/install request body.
type InstallRequest struct {
	RequestID      string            `json:"request_id"`
	PresetID       string            `json:"preset_id,omitempty"`
	GitHubRef      string            `json:"github_ref,omitempty"`
	SourceURL      string            `json:"source_url,omitempty"`
	MCPServersJSON string            `json:"mcp_servers_json,omitempty"`
	MCPURL         string            `json:"mcp_url,omitempty"`
	MCPName        string            `json:"mcp_name,omitempty"`
	MCPTransport   string            `json:"mcp_transport,omitempty"` // STREAMABLE_HTTP | HTTP_SSE
	AuthToken      string            `json:"auth_token,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	Scope          string            `json:"scope,omitempty"` // USER | GLOBAL
}

// UploadRequest describes a POST /v1/market/upload operation.
type UploadRequest struct {
	RequestID   string
	PackageID   string
	DisplayName string
	Filename    string
	Data        []byte
	Scope       string // USER | GLOBAL
}

// InstallResult summarizes the installed package, registered skills/MCPs, and sync results.
type InstallResult struct {
	Package        *seams.UserPackage           `json:"package"`
	SkillsCount    int                          `json:"skills_count"`
	MCPServers     []seams.MCPServer            `json:"mcp_servers,omitempty"`
	WorkspaceSyncs []seams.WorkspacePackageSync `json:"workspace_syncs,omitempty"`
}

func (s *Service) pkgStore() (seams.PackageStore, error) {
	ps, ok := s.Repo.(seams.PackageStore)
	if !ok || ps == nil {
		return nil, fmt.Errorf("repository does not implement PackageStore")
	}
	return ps, nil
}

// ListPresets returns plugins/index.yaml enriched live from user_packages and workspace_package_sync.
func (s *Service) ListPresets(ctx context.Context, userID string) ([]PresetView, error) {
	idx, err := LoadIndex(s.PluginsDir)
	if err != nil {
		return nil, err
	}
	pkgByID := make(map[string]seams.UserPackage)
	syncByPkg := make(map[string]string)

	if ps, err := s.pkgStore(); err == nil && userID != "" {
		if pkgs, pErr := ps.ListUserPackages(ctx, userID); pErr == nil {
			for _, pkg := range pkgs {
				if _, exists := pkgByID[pkg.PackageID]; !exists || pkg.UserID == userID {
					pkgByID[pkg.PackageID] = pkg
				}
			}
		}
		if syncs, sErr := ps.ListWorkspacePackageSyncs(ctx, userID, ""); sErr == nil {
			for _, st := range syncs {
				prev := syncByPkg[st.PackageID]
				if prev == "" || st.Status == "SYNCED" || (prev != "SYNCED" && st.Status == "SYNCING") {
					syncByPkg[st.PackageID] = st.Status
				}
			}
		}
	}

	out := make([]PresetView, 0, len(idx.Presets))
	for _, p := range idx.Presets {
		pv := PresetView{MarketPreset: p}
		if pkg, ok := pkgByID[p.ID]; ok {
			pv.Installed = true
			pv.InstalledVersion = pkg.Version
			pv.SkillCount = pkg.SkillCount
			pv.SyncStatus = syncByPkg[p.ID]
		}
		out = append(out, pv)
	}
	return out, nil
}

// ListPackages returns all packages visible to userID (own USER + GLOBAL) with workspace sync states.
func (s *Service) ListPackages(ctx context.Context, userID string) ([]PackageView, error) {
	ps, err := s.pkgStore()
	if err != nil {
		return nil, err
	}
	pkgs, err := ps.ListUserPackages(ctx, userID)
	if err != nil {
		return nil, err
	}
	syncs, _ := ps.ListWorkspacePackageSyncs(ctx, userID, "")
	syncMap := make(map[string][]seams.WorkspacePackageSync)
	for _, st := range syncs {
		syncMap[st.PackageID] = append(syncMap[st.PackageID], st)
	}
	out := make([]PackageView, 0, len(pkgs))
	for _, pkg := range pkgs {
		out = append(out, PackageView{
			UserPackage:    pkg,
			WorkspaceSyncs: syncMap[pkg.PackageID],
		})
	}
	return out, nil
}

// Install installs a curated preset, a GitHub repo, or a remote MCP server.
func (s *Service) Install(ctx context.Context, userID string, isAdmin bool, req InstallRequest) (*InstallResult, error) {
	scope := strings.ToUpper(strings.TrimSpace(req.Scope))
	if scope == "" {
		scope = "USER"
	}
	if scope != "USER" && scope != "GLOBAL" {
		return nil, fmt.Errorf("invalid scope %q: must be USER or GLOBAL", req.Scope)
	}
	if scope == "GLOBAL" && !isAdmin {
		return nil, seams.ErrForbidden
	}

	presetID := strings.TrimSpace(req.PresetID)
	ghRefRaw := strings.TrimSpace(req.GitHubRef)
	sourceURL := strings.TrimSpace(req.SourceURL)
	mcpServersJSON := strings.TrimSpace(req.MCPServersJSON)
	mcpURL := strings.TrimSpace(req.MCPURL)

	switch {
	case presetID != "":
		return s.installPreset(ctx, userID, isAdmin, scope, presetID)
	case mcpServersJSON != "":
		return s.installMCPServersJSON(ctx, userID, isAdmin, scope, req)
	case sourceURL != "":
		return s.installSourceURL(ctx, userID, isAdmin, scope, req)
	case ghRefRaw != "":
		ref, err := ParseGitHubRef(ghRefRaw)
		if err != nil {
			return nil, err
		}
		tok := s.lookupGitHubToken(ctx, userID)
		bundle, err := FetchGitHubBundle(ctx, ref, FetchOptions{
			Token:      tok,
			HTTPClient: s.HTTPClient,
		})
		if err != nil {
			return nil, err
		}
		return s.commitBundle(ctx, userID, isAdmin, scope, bundle)
	case mcpURL != "":
		return s.installRemoteMCP(ctx, userID, scope, req)
	default:
		return nil, errUnsupportedSource("one of preset_id, source_url, github_ref, mcp_url, or mcp_servers_json is required")
	}
}

func (s *Service) installSourceURL(ctx context.Context, userID string, isAdmin bool, scope string, req InstallRequest) (*InstallResult, error) {
	hasMCPHint := strings.TrimSpace(req.MCPTransport) != "" ||
		strings.TrimSpace(req.MCPName) != "" ||
		strings.TrimSpace(req.AuthToken) != "" ||
		len(req.Headers) > 0
	parsed, err := ParseSourceURL(req.SourceURL, hasMCPHint)
	if err != nil {
		return nil, err
	}
	switch parsed.Kind {
	case SourceGitHub:
		tok := s.lookupGitHubToken(ctx, userID)
		bundle, err := FetchGitHubBundle(ctx, parsed.GitHub, FetchOptions{
			Token:      tok,
			HTTPClient: s.HTTPClient,
		})
		if err != nil {
			return nil, err
		}
		return s.commitBundle(ctx, userID, isAdmin, scope, bundle)
	case SourceRawSkillMD:
		bundle, err := FetchRawSkillBundle(ctx, parsed.URL, FetchOptions{
			HTTPClient: s.HTTPClient,
		})
		if err != nil {
			return nil, err
		}
		return s.commitBundle(ctx, userID, isAdmin, scope, bundle)
	case SourceRemoteMCP:
		mcpReq := req
		mcpReq.MCPURL = parsed.URL
		return s.installRemoteMCP(ctx, userID, scope, mcpReq)
	default:
		return nil, errUnsupportedSource(fmt.Sprintf("unsupported source %q", req.SourceURL))
	}
}

func (s *Service) installPreset(ctx context.Context, userID string, isAdmin bool, scope, presetID string) (*InstallResult, error) {
	dir := ResolvePluginsDir(s.PluginsDir)
	idx, err := LoadIndex(dir)
	if err != nil {
		return nil, err
	}
	var preset *pluginv1.MarketPreset
	for i := range idx.Presets {
		if idx.Presets[i].ID == presetID || idx.Presets[i].Name == presetID {
			preset = &idx.Presets[i]
			break
		}
	}
	if preset == nil {
		return nil, fmt.Errorf("%w: preset %q not found", seams.ErrNotFound, presetID)
	}

	if preset.Builtin || strings.HasPrefix(strings.ToLower(preset.SourceRef), "builtin:") {
		bundleDir := filepath.Join(dir, preset.ID)
		bundle, err := BuildLocalBundle(bundleDir, *preset)
		if err != nil {
			return nil, fmt.Errorf("build builtin preset %q: %w", preset.ID, err)
		}
		return s.commitBundle(ctx, userID, isAdmin, scope, bundle)
	}

	if strings.HasPrefix(strings.ToLower(preset.SourceRef), "github:") || strings.HasPrefix(preset.SourceRef, "https://github.com/") {
		ref, err := ParseGitHubRef(preset.SourceRef)
		if err != nil {
			return nil, err
		}
		tok := s.lookupGitHubToken(ctx, userID)
		bundle, err := FetchGitHubBundle(ctx, ref, FetchOptions{
			Token:      tok,
			HTTPClient: s.HTTPClient,
		})
		if err != nil {
			return nil, err
		}
		// Keep canonical preset ID & display name so live preset status matches.
		bundle.PackageID = preset.ID
		if preset.DisplayName != "" {
			bundle.DisplayName = preset.DisplayName
		}
		if preset.Kind != "" {
			bundle.Kind = preset.Kind
		}
		return s.commitBundle(ctx, userID, isAdmin, scope, bundle)
	}

	return nil, fmt.Errorf("unsupported preset source_ref %q", preset.SourceRef)
}

func (s *Service) checkMCPName(ctx context.Context, userID, scope, name, packageID string) error {
	old, err := s.Repo.GetMCPServer(ctx, userID, name)
	if errors.Is(err, seams.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if old.PackageID != packageID || old.TenantScope != scope || old.UserID != userID || old.Name != name {
		return seams.ErrConflict
	}
	return nil
}

func (s *Service) installRemoteMCP(ctx context.Context, userID, scope string, req InstallRequest) (*InstallResult, error) {
	ps, err := s.pkgStore()
	if err != nil {
		return nil, err
	}
	rawURL := strings.TrimSpace(req.MCPURL)
	if !strings.EqualFold(strings.TrimSpace(os.Getenv("ALLOW_PRIVATE_MCP_ENDPOINTS")), "true") {
		if _, _, err := netguard.ValidatePublicURL(ctx, nil, rawURL); err != nil {
			if errors.Is(err, netguard.ErrSSRFBlocked) {
				return nil, errSSRFBlocked(err, "MCP endpoint blocked by network policy")
			}
			return nil, errMCPUnreachable("remote MCP endpoint could not be resolved", err)
		}
	} else {
		if _, err := netguard.ValidateURL(rawURL); err != nil {
			return nil, errUnsupportedSource("invalid MCP URL")
		}
	}

	u, _ := url.Parse(rawURL)
	name := strings.TrimSpace(req.MCPName)
	if name == "" && u != nil {
		name = u.Hostname()
	}
	pkgID := SanitizePackageID("mcp-" + name)
	if name == "" {
		name = pkgID
	}
	if err := s.checkMCPName(ctx, userID, scope, name, pkgID); err != nil {
		return nil, err
	}

	transport := strings.ToUpper(strings.TrimSpace(req.MCPTransport))
	if transport == "" {
		transport = "STREAMABLE_HTTP"
	}
	if transport != "STREAMABLE_HTTP" && transport != "HTTP_SSE" {
		return nil, errUnsupportedSource("expected STREAMABLE_HTTP or HTTP_SSE")
	}

	var authEnc, authHint string
	if tok := strings.TrimSpace(req.AuthToken); tok != "" {
		authHint = secretbox.MaskSecret(tok)
		if s.SecretBox == nil {
			return nil, errors.New("secret box unavailable: refusing to store mcp auth_token in plaintext")
		}
		enc, err := s.SecretBox.Encrypt(tok)
		if err != nil {
			return nil, fmt.Errorf("encrypt mcp auth_token: %w", err)
		}
		authEnc = enc
	}

	plainHeaders := make(map[string]string, len(req.Headers))
	for k, v := range req.Headers {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		plainHeaders[k] = v
	}
	headersJSON, err := ProtectMCPHeaders(s.SecretBox, plainHeaders)
	if err != nil {
		return nil, err
	}

	// Pre-commit 10s SSRF-protected MCP tools/list probe before writing PG state.
	probeCtx, cancelProbe := context.WithTimeout(ctx, remoteMCPProbeTimeout)
	defer cancelProbe()
	prober := s.MCPProber
	if prober == nil {
		prober = defaultRemoteMCPProber
	}
	discoveredTools, err := prober(probeCtx, mcpclient.ServerConfig{
		EndpointURL:       rawURL,
		Transport:         transport,
		Headers:           plainHeaders,
		BearerToken:       strings.TrimSpace(req.AuthToken),
		Timeout:           remoteMCPProbeTimeout,
		AllowPrivateHosts: strings.EqualFold(strings.TrimSpace(os.Getenv("ALLOW_PRIVATE_MCP_ENDPOINTS")), "true"),
	})
	if err != nil {
		if errors.Is(err, netguard.ErrSSRFBlocked) {
			return nil, errSSRFBlocked(err, "remote MCP probe blocked by network policy")
		}
		return nil, errMCPUnreachable("remote MCP pre-commit probe failed"+formatMCPProbeHint(err), err)
	}
	if len(discoveredTools) == 0 {
		return nil, errInvalidPackage("remote MCP server advertised 0 tools", nil)
	}

	srv, err := s.Repo.UpsertMCPServer(ctx, seams.MCPServer{
		UserID:       userID,
		Name:         name,
		ScopeDefault: "GLOBAL",
		TenantScope:  scope,
		PackageID:    pkgID,
		Transport:    transport,
		Placement:    "CLOUD_GATEWAY",
		EndpointURL:  rawURL,
		HeadersJSON:  headersJSON,
		AuthEnc:      authEnc,
		AuthHint:     authHint,
		Enabled:      true,
	})
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	cacheRows := make([]seams.MCPToolCacheEntry, 0, len(discoveredTools))
	for _, spec := range discoveredTools {
		if strings.TrimSpace(spec.Name) == "" {
			continue
		}
		annJSON := spec.Annotations
		if len(bytes.TrimSpace(annJSON)) == 0 {
			annJSON, _ = json.Marshal(map[string]any{
				"readOnlyHint":    spec.ReadOnlyHint,
				"destructiveHint": spec.DestructiveHint,
			})
		}
		cacheRows = append(cacheRows, seams.MCPToolCacheEntry{
			ServerID:         srv.ServerID,
			ToolName:         spec.Name,
			Description:      spec.Description,
			InputSchemaJSON:  spec.InputSchema,
			OutputSchemaJSON: spec.OutputSchema,
			AnnotationsJSON:  annJSON,
			FetchedAt:        now,
		})
	}
	if err := mcpconfig.CacheProbe(ctx, s.Repo, *srv, cacheRows); err != nil {
		return nil, fmt.Errorf("persist probed mcp tools: %w", err)
	}

	pkg, err := ps.UpsertUserPackage(ctx, seams.UserPackage{
		UserID:      userID,
		PackageID:   pkgID,
		Kind:        pluginv1.PackageKindToolPack,
		Scope:       scope,
		DisplayName: name,
		SourceRef:   rawURL,
		Version:     "remote",
		SkillCount:  0,
	})
	if err != nil {
		return nil, err
	}

	if s.Registry != nil {
		_, _ = s.Registry.BumpVersion(ctx)
	}

	return &InstallResult{
		Package:    pkg,
		MCPServers: []seams.MCPServer{*srv},
	}, nil
}

// Upload validates, bundles, stores, and syncs a user-uploaded .zip / .tar.gz / SKILL.md package.
func (s *Service) Upload(ctx context.Context, userID string, isAdmin bool, req UploadRequest) (*InstallResult, error) {
	scope := strings.ToUpper(strings.TrimSpace(req.Scope))
	if scope == "" {
		scope = "USER"
	}
	if scope != "USER" && scope != "GLOBAL" {
		return nil, fmt.Errorf("invalid scope %q", req.Scope)
	}
	if scope == "GLOBAL" && !isAdmin {
		return nil, seams.ErrForbidden
	}
	bundle, err := ParseUploadedBundle(req.Filename, req.Data, req.PackageID, req.DisplayName)
	if err != nil {
		return nil, err
	}
	return s.commitBundle(ctx, userID, isAdmin, scope, bundle)
}

func (s *Service) commitBundle(ctx context.Context, userID string, isAdmin bool, scope string, bundle *FetchedBundle) (*InstallResult, error) {
	ps, err := s.pkgStore()
	if err != nil {
		return nil, err
	}

	protected := make([]json.RawMessage, len(bundle.MCPServers))
	seen := make(map[string]bool, len(bundle.MCPServers))
	for i, m := range bundle.MCPServers {
		// Check before writing the archive or any skills. Stores recheck under lock.
		name := cmp.Or(m.Name, bundle.PackageID)
		if seen[name] {
			return nil, seams.ErrConflict
		}
		seen[name] = true
		if err := s.checkMCPName(ctx, userID, scope, name, bundle.PackageID); err != nil {
			return nil, err
		}
		protected[i], err = ProtectMCPHeaders(s.SecretBox, m.Headers)
		if err != nil {
			return nil, err
		}
	}
	archiveKey := fmt.Sprintf("users/%s/packages/%s/%s.tar.gz", userID, bundle.PackageID, bundle.ChecksumSHA)
	if s.Artifacts != nil && len(bundle.ArchiveTar) > 0 {
		if err := putArtifactObject(ctx, s.Artifacts, userID, archiveKey, bundle.ArchiveTar, "application/gzip"); err != nil {
			return nil, fmt.Errorf("store package archive: %w", err)
		}
	}

	// Clean any prior skills/MCP servers belonging to this package within the target scope only.
	deleteGlobal := isAdmin && scope == "GLOBAL"
	_, _ = ps.DeleteSkillsByPackage(ctx, userID, bundle.PackageID, deleteGlobal)
	_, _ = ps.DeleteMCPServersByPackage(ctx, userID, bundle.PackageID, deleteGlobal)

	ownerUserID := userID
	if scope == "GLOBAL" {
		ownerUserID = ""
	}

	// Register all discovered skills into 0005 skills table.
	skillsCount := 0
	for _, sk := range bundle.Skills {
		slug := SanitizePackageID(sk.Frontmatter.Name)
		if len(bundle.Skills) == 1 && strings.HasPrefix(bundle.SourceRef, "upload:") && strings.HasSuffix(strings.ToLower(bundle.SourceRef), ".md") {
			slug = bundle.PackageID
		}
		if len(bundle.Skills) > 1 && !strings.HasPrefix(slug, bundle.PackageID) {
			slug = SanitizePackageID(bundle.PackageID + "-" + sk.Frontmatter.Name)
		}
		_, _, err := s.Repo.UpsertSkill(ctx, seams.Skill{
			OwnerUserID:   ownerUserID,
			Name:          cmp.Or(sk.Frontmatter.Name, slug),
			Slug:          slug,
			Version:       cmp.Or(sk.Frontmatter.Version, bundle.Version, "1.0.0"),
			Summary:       sk.Frontmatter.Description,
			Description:   sk.Frontmatter.Description,
			BodyMD:        sk.BodyMD,
			DefaultGlobal: true,
			Environments:  []string{"CLOUD", "LOCAL"},
			Source:        "MARKET",
			Status:        "ACTIVE",
			PackageID:     bundle.PackageID,
			SourceRepo:    bundle.SourceRef,
			LocalRelPath:  sk.LocalRelPath,
			Enabled:       true,
		}, "PERSON", userID)
		if err != nil {
			return nil, fmt.Errorf("register skill %q: %w", sk.Frontmatter.Name, err)
		}
		skillsCount++
	}

	// Register discovered MCP servers into 0005 mcp_servers table.
	var savedMCP []seams.MCPServer
	for i, m := range bundle.MCPServers {
		transport := strings.ToUpper(strings.TrimSpace(m.Transport))
		placement := "CLOUD_WORKSPACE"
		if strings.TrimSpace(m.URL) != "" {
			if transport == "" {
				transport = "STREAMABLE_HTTP"
			}
			placement = "CLOUD_GATEWAY"
		} else {
			transport = "STDIO"
		}
		cmdJSON, _ := json.Marshal(map[string]any{
			"command":  m.Command,
			"args":     m.Args,
			"work_dir": m.WorkDir,
		})
		srv, err := s.Repo.UpsertMCPServer(ctx, seams.MCPServer{
			UserID:       userID,
			Name:         cmp.Or(m.Name, bundle.PackageID),
			ScopeDefault: "GLOBAL",
			TenantScope:  scope,
			PackageID:    bundle.PackageID,
			Transport:    transport,
			Placement:    placement,
			EndpointURL:  m.URL,
			CommandJSON:  cmdJSON,
			HeadersJSON:  protected[i],
			Enabled:      true,
		})
		if err != nil {
			return nil, fmt.Errorf("register mcp server %q: %w", m.Name, err)
		}
		savedMCP = append(savedMCP, *srv)
	}

	pkg, err := ps.UpsertUserPackage(ctx, seams.UserPackage{
		UserID:      userID,
		PackageID:   bundle.PackageID,
		Kind:        bundle.Kind,
		Scope:       scope,
		DisplayName: bundle.DisplayName,
		SourceRef:   bundle.SourceRef,
		Version:     bundle.Version,
		ArchiveKey:  archiveKey,
		ChecksumSHA: bundle.ChecksumSHA,
		MCPSpecJSON: bundle.MCPSpecJSON,
		SkillCount:  skillsCount,
	})
	if err != nil {
		return nil, fmt.Errorf("save user package: %w", err)
	}

	// Fanout HostFrame=22 (INSTALL) to user's online workspaces.
	syncs := s.fanoutInstall(ctx, userID, *pkg, bundle.ArchiveTar, bundle.Manager)

	if s.Registry != nil {
		_, _ = s.Registry.BumpVersion(ctx)
	}

	return &InstallResult{
		Package:        pkg,
		SkillsCount:    skillsCount,
		MCPServers:     savedMCP,
		WorkspaceSyncs: syncs,
	}, nil
}

func (s *Service) cloudWorkspace(ctx context.Context, userID, wsID string) bool {
	ws, err := s.Repo.GetWorkspace(ctx, userID, wsID)
	return err == nil && ws != nil && ws.ExecutionKind == "CLOUD"
}

// Uninstall removes a capability package, its skills, MCP servers, archive, sync rows,
// and fans out HostFrame=22 (UNINSTALL) to all online workspaces.
func (s *Service) Uninstall(ctx context.Context, userID string, isAdmin bool, pkgID string) error {
	ps, err := s.pkgStore()
	if err != nil {
		return err
	}
	pkg, err := ps.GetUserPackage(ctx, userID, pkgID)
	if err != nil {
		return err
	}
	if strings.EqualFold(pkg.Scope, "GLOBAL") && !isAdmin {
		return seams.ErrForbidden
	}

	if _, err := ps.DeleteSkillsByPackage(ctx, userID, pkgID, isAdmin); err != nil {
		return fmt.Errorf("delete package skills: %w", err)
	}
	if _, err := ps.DeleteMCPServersByPackage(ctx, userID, pkgID, isAdmin); err != nil {
		return fmt.Errorf("delete package mcp servers: %w", err)
	}
	_ = ps.DeleteWorkspacePackageSyncByPackage(ctx, userID, pkgID)
	if err := ps.DeleteUserPackage(ctx, userID, pkgID, isAdmin); err != nil {
		return err
	}
	if s.Artifacts != nil && pkg.ArchiveKey != "" {
		_ = s.Artifacts.DeletePrefix(ctx, pkg.UserID, fmt.Sprintf("users/%s/packages/%s/", pkg.UserID, pkgID))
	}

	if s.Dispatcher != nil {
		for _, wsID := range s.Dispatcher.OnlineWorkspaces(userID) {
			if !s.cloudWorkspace(ctx, userID, wsID) {
				continue
			}
			unCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			_, _ = s.Dispatcher.SendWorkspacePkg(unCtx, wsID, &handsv1.WorkspacePkgReq{
				Op:        handsv1.WorkspacePkgOpUninstall,
				PackageID: pkgID,
			})
			cancel()
		}
	}
	if s.Registry != nil {
		_, _ = s.Registry.BumpVersion(ctx)
	}
	return nil
}

// SyncWorkspaceOnHello reconciles all user/global packages onto a newly connected workspace
// that advertises the "workspace_pkg" capability.
func (s *Service) SyncWorkspaceOnHello(ctx context.Context, userID, wsID string) {
	if userID == "" || wsID == "" || s.Dispatcher == nil || !s.cloudWorkspace(ctx, userID, wsID) {
		return
	}
	ps, err := s.pkgStore()
	if err != nil {
		return
	}
	pkgs, err := ps.ListUserPackages(ctx, userID)
	if err != nil || len(pkgs) == 0 {
		return
	}
	existingSyncs, _ := ps.ListWorkspacePackageSyncs(ctx, userID, wsID)
	syncByPkg := make(map[string]seams.WorkspacePackageSync, len(existingSyncs))
	for _, st := range existingSyncs {
		syncByPkg[st.PackageID] = st
	}

	// Deduplicate by package_id (user package overrides global of same id).
	seen := make(map[string]bool)
	for _, pkg := range pkgs {
		if seen[pkg.PackageID] {
			continue
		}
		seen[pkg.PackageID] = true
		if pkg.ArchiveKey == "" && pkg.ChecksumSHA == "" {
			continue // Remote-only MCP server; no archive to extract in workspace.
		}
		if prev, ok := syncByPkg[pkg.PackageID]; ok && prev.Status == pluginv1.SyncStatusSynced && prev.ChecksumSHA == pkg.ChecksumSHA {
			continue
		}
		archiveBytes := s.loadPackageArchiveForSync(ctx, pkg)
		manager := ""
		if archiveHasPackageJSON(archiveBytes) {
			manager = "npm"
		}
		s.syncSingleWorkspacePackage(ctx, userID, wsID, pkg, archiveBytes, manager)
	}
}

func (s *Service) fanoutInstall(ctx context.Context, userID string, pkg seams.UserPackage, archiveBytes []byte, manager string) []seams.WorkspacePackageSync {
	if s.Dispatcher == nil {
		return nil
	}
	wsIDs := s.Dispatcher.OnlineWorkspaces(userID)
	if len(wsIDs) == 0 {
		return nil
	}
	out := make([]seams.WorkspacePackageSync, 0, len(wsIDs))
	for _, wsID := range wsIDs {
		if !s.cloudWorkspace(ctx, userID, wsID) {
			continue
		}
		if st := s.syncSingleWorkspacePackage(ctx, userID, wsID, pkg, archiveBytes, manager); st != nil {
			out = append(out, *st)
		}
	}
	return out
}

func (s *Service) syncSingleWorkspacePackage(ctx context.Context, userID, wsID string, pkg seams.UserPackage, archiveBytes []byte, manager string) *seams.WorkspacePackageSync {
	ps, err := s.pkgStore()
	if err != nil {
		return nil
	}

	// 1. Mark SYNCING + emit Plane-1 SSE event
	_, _ = ps.UpsertWorkspacePackageSync(ctx, seams.WorkspacePackageSync{
		WorkspaceID: wsID,
		UserID:      userID,
		PackageID:   pkg.PackageID,
		ChecksumSHA: pkg.ChecksumSHA,
		Status:      "SYNCING",
	})
	s.Dispatcher.EmitPackageSyncEvent(ctx, userID, wsID, pkg.PackageID, "SYNCING", "")

	req := &handsv1.WorkspacePkgReq{
		Op:            handsv1.WorkspacePkgOpInstall,
		PackageID:     pkg.PackageID,
		Version:       pkg.Version,
		ArchiveFormat: "tar.gz",
		ChecksumSHA:   pkg.ChecksumSHA,
		Manager:       manager,
	}
	if pkg.MCPSpecJSON != "" {
		req.MCPSpecJSON = []byte(pkg.MCPSpecJSON)
	}

	// Prefer presigned HTTP(S) URL for large bundles; fall back to inline archive when small or local/memory store.
	var presignedURL string
	if s.Artifacts != nil && pkg.ArchiveKey != "" {
		if u, uErr := s.Artifacts.PresignGet(ctx, pkg.UserID, pkg.ArchiveKey, packagePresignTTL); uErr == nil {
			if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
				presignedURL = u
			}
		}
	}
	if len(archiveBytes) > 0 && (len(archiveBytes) <= inlineArchiveThreshold || presignedURL == "") {
		req.InlineArchive = archiveBytes
	} else if presignedURL != "" {
		req.DownloadURL = presignedURL
	} else if len(archiveBytes) > 0 {
		req.InlineArchive = archiveBytes
	} else {
		errMsg := "package archive unavailable for workspace sync"
		saved, _ := ps.UpsertWorkspacePackageSync(ctx, seams.WorkspacePackageSync{
			WorkspaceID: wsID, UserID: userID, PackageID: pkg.PackageID,
			ChecksumSHA: pkg.ChecksumSHA, Status: "FAILED", LastError: errMsg,
		})
		s.Dispatcher.EmitPackageSyncEvent(ctx, userID, wsID, pkg.PackageID, "FAILED", errMsg)
		return saved
	}

	sendCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	_, sendErr := s.Dispatcher.SendWorkspacePkg(sendCtx, wsID, req)
	cancel()

	if sendErr != nil {
		errMsg := sendErr.Error()
		saved, _ := ps.UpsertWorkspacePackageSync(ctx, seams.WorkspacePackageSync{
			WorkspaceID: wsID, UserID: userID, PackageID: pkg.PackageID,
			ChecksumSHA: pkg.ChecksumSHA, Status: "FAILED", LastError: errMsg,
		})
		s.Dispatcher.EmitPackageSyncEvent(ctx, userID, wsID, pkg.PackageID, "FAILED", errMsg)
		return saved
	}

	saved, _ := ps.UpsertWorkspacePackageSync(ctx, seams.WorkspacePackageSync{
		WorkspaceID: wsID, UserID: userID, PackageID: pkg.PackageID,
		ChecksumSHA: pkg.ChecksumSHA, Status: "SYNCED",
	})
	s.Dispatcher.EmitPackageSyncEvent(ctx, userID, wsID, pkg.PackageID, "SYNCED", "")
	return saved
}

func (s *Service) loadPackageArchiveForSync(ctx context.Context, pkg seams.UserPackage) []byte {
	if s.Artifacts != nil && pkg.ArchiveKey != "" {
		if raw, err := getArtifactObject(ctx, s.Artifacts, pkg.UserID, pkg.ArchiveKey); err == nil && len(raw) > 0 {
			return raw
		}
	}
	if strings.HasPrefix(strings.ToLower(pkg.SourceRef), "builtin:") {
		dir := ResolvePluginsDir(s.PluginsDir)
		if raw, _, _, err := PackLocalDir(filepath.Join(dir, pkg.PackageID)); err == nil {
			return raw
		}
	}
	return nil
}

func (s *Service) lookupGitHubToken(ctx context.Context, userID string) string {
	if ps, ok := s.Repo.(seams.PlatformStore); ok && ps != nil && s.SecretBox != nil && userID != "" {
		if conns, err := ps.ListGitConnections(ctx, userID); err == nil {
			for _, c := range conns {
				if strings.EqualFold(c.Provider, "github") && c.TokenEnc != "" {
					if pt, dErr := s.SecretBox.Decrypt(c.TokenEnc); dErr == nil && strings.TrimSpace(pt) != "" {
						return strings.TrimSpace(pt)
					}
				}
			}
		}
	}
	return strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
}

// ProtectMCPHeaders treats custom header names as potentially credential-bearing.
func ProtectMCPHeaders(box *secretbox.Box, headers map[string]string) (json.RawMessage, error) {
	sealed := make(map[string]string, len(headers))
	for name, value := range headers {
		if box == nil {
			return nil, fmt.Errorf("refusing to store MCP headers in plaintext")
		}
		enc, err := box.Encrypt(value)
		if err != nil {
			return nil, err
		}
		sealed[name] = enc
	}
	return json.Marshal(sealed)
}

func putArtifactObject(ctx context.Context, store seams.ArtifactStore, userID, key string, data []byte, contentType string) error {
	if store == nil {
		return nil
	}
	if p, ok := store.(interface {
		PutObject(context.Context, string, string, []byte, string) error
	}); ok {
		return p.PutObject(ctx, userID, key, data, contentType)
	}
	if p, ok := store.(interface {
		PutObject(context.Context, string, string, []byte) error
	}); ok {
		return p.PutObject(ctx, userID, key, data)
	}
	u, err := store.PresignPut(ctx, userID, key, int64(len(data))+1024, packagePresignTTL)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("presigned put failed: HTTP " + resp.Status)
	}
	return nil
}

func getArtifactObject(ctx context.Context, store seams.ArtifactStore, userID, key string) ([]byte, error) {
	if store == nil {
		return nil, seams.ErrNotFound
	}
	if g, ok := store.(interface {
		GetObject(context.Context, string, string) ([]byte, error)
	}); ok {
		return g.GetObject(ctx, userID, key)
	}
	return nil, seams.ErrNotFound
}
