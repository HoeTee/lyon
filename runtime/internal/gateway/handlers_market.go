package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/market"
	"github.com/king-ly01/lyon-core/internal/netguard"
	"github.com/king-ly01/lyon-core/internal/seams"
)

const maxMarketUploadBytes = 24 << 20 // 24 MiB (safe for 512Mi Control Plane pods)

// gatewayMarketDispatcher bridges market.Service to PublicServer's tunnel hub and Plane-1 SSE feed.
type gatewayMarketDispatcher struct {
	s *PublicServer
}

func (d *gatewayMarketDispatcher) OnlineWorkspaces(userID string) []string {
	if d.s == nil || userID == "" {
		return nil
	}
	seen := make(map[string]bool)
	var out []string

	d.s.mu.RLock()
	for _, ws := range d.s.connectedWS {
		if ws.UserID == userID && ws.Mode == "CLOUD" && hasWorkspaceCap(ws.Caps, "workspace_pkg") {
			if !seen[ws.WorkspaceID] {
				seen[ws.WorkspaceID] = true
				out = append(out, ws.WorkspaceID)
			}
		}
	}
	d.s.mu.RUnlock()

	if ps, ok := d.s.repo.(seams.PackageStore); ok && ps != nil && d.s.hub != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if workspaces, err := ps.ListWorkspacesByUser(ctx, userID); err == nil {
			for _, ws := range workspaces {
				if ws.ExecutionKind != "CLOUD" || seen[ws.WorkspaceID] {
					continue
				}
				if conn, online := d.s.hub.GetConnectedWorkspace(ws.WorkspaceID); online && conn.Mode == "CLOUD" && hasWorkspaceCap(conn.Caps, "workspace_pkg") {
					seen[ws.WorkspaceID] = true
					out = append(out, ws.WorkspaceID)
				}
			}
		}
	}
	return out
}

func (d *gatewayMarketDispatcher) SendWorkspacePkg(ctx context.Context, workspaceID string, req *handsv1.WorkspacePkgReq) (*handsv1.ResultFrame, error) {
	if d.s == nil || d.s.hub == nil {
		return nil, seams.ErrWorkspaceOffline
	}
	res, err := d.s.hub.Call(ctx, workspaceID, &handsv1.HostFrame{
		WorkspaceID:  workspaceID,
		Priority:     handsv1.PriorityNormal,
		WorkspacePkg: req,
	})
	if err != nil {
		return nil, err
	}
	return &handsv1.ResultFrame{
		Status:      res.Status,
		PayloadJSON: res.PayloadJSON,
	}, nil
}

func (d *gatewayMarketDispatcher) EmitPackageSyncEvent(ctx context.Context, userID, workspaceID, packageID, status, errMsg string) {
	if d.s == nil || d.s.repo == nil || userID == "" {
		return
	}
	payloadMap := map[string]any{
		"package_id":   packageID,
		"workspace_id": workspaceID,
		"status":       status,
		"error":        errMsg,
	}
	if ws, ok := d.s.getTrackedWorkspace(workspaceID); ok && ws.SessionID != "" {
		// appendSessionFeed already forwards to AppendUserFeed; avoid duplicate Plane-1 SSE frames.
		d.s.appendSessionFeed(ctx, userID, ws.SessionID, "workspace.package.sync", payloadMap)
		return
	}
	payload, _ := json.Marshal(payloadMap)
	_, _ = d.s.repo.AppendUserFeed(ctx, userID, "workspace.package.sync", payload)
	d.s.publishWake(ctx, seams.WakeFeedChannel(userID))
}

func hasWorkspaceCap(caps []string, want string) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}

func (s *PublicServer) marketService() *market.Service {
	if s.market != nil {
		return s.market
	}
	return &market.Service{
		PluginsDir: s.pluginsDir,
		Repo:       s.repo,
		Artifacts:  s.artifacts,
		SecretBox:  s.secretBox,
		Dispatcher: &gatewayMarketDispatcher{s: s},
		Registry:   s.pluginRegistry,
	}
}

// SetMarketService overrides the market service (useful in tests with custom HTTP clients).
func (s *PublicServer) SetMarketService(svc *market.Service) {
	if svc != nil && svc.Dispatcher == nil {
		svc.Dispatcher = &gatewayMarketDispatcher{s: s}
	}
	s.market = svc
}

func (s *PublicServer) handleListMarketPresets(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	presets, err := s.marketService().ListPresets(r.Context(), p.UserID)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"presets": presets})
}

func (s *PublicServer) handleListMarketPackages(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	pkgs, err := s.marketService().ListPackages(r.Context(), p.UserID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if pkgs == nil {
		pkgs = []market.PackageView{}
	}
	for i := range pkgs {
		redactPackage(&pkgs[i].UserPackage)
	}
	writeJSON(w, http.StatusOK, map[string]any{"packages": pkgs})
}

func redactPackage(pkg *seams.UserPackage) {
	if pkg.Version == "remote" || pkg.MCPSpecJSON != "" {
		pkg.SourceRef = ""
	}
	pkg.MCPSpecJSON = ""
}

func writeMarketInstall(w http.ResponseWriter, res *market.InstallResult) {
	pkg := *res.Package
	redactPackage(&pkg)
	out := map[string]any{"package": pkg, "skills_count": res.SkillsCount, "workspace_syncs": res.WorkspaceSyncs}
	if len(res.MCPServers) > 0 {
		servers := make([]publicMCPServer, 0, len(res.MCPServers))
		for _, srv := range res.MCPServers {
			servers = append(servers, publicServerMetadata(srv))
		}
		out["mcp_servers"] = servers
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *PublicServer) handleInstallMarketPackage(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "HUMAN_ORIGIN required to install capability packages")
		return
	}

	var req market.InstallRequest
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	if strings.TrimSpace(req.RequestID) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "request_id is required")
		return
	}
	if strings.EqualFold(strings.TrimSpace(req.Scope), "GLOBAL") && !isAdminPrincipal(p) {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "admin role required for GLOBAL package scope")
		return
	}

	res, err := s.marketService().Install(r.Context(), p.UserID, isAdminPrincipal(p), req)
	if err != nil {
		mapMarketError(w, r, err)
		return
	}
	writeMarketInstall(w, res)
}

func (s *PublicServer) handleUploadMarketPackage(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "HUMAN_ORIGIN required to upload capability packages")
		return
	}

	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	var req market.UploadRequest

	if strings.HasPrefix(ct, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, maxMarketUploadBytes)
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			writeError(w, r, http.StatusBadRequest, "INVALID", "invalid multipart form: "+err.Error())
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		req.RequestID = strings.TrimSpace(r.FormValue("request_id"))
		req.PackageID = strings.TrimSpace(r.FormValue("package_id"))
		req.DisplayName = strings.TrimSpace(r.FormValue("display_name"))
		req.Scope = strings.TrimSpace(r.FormValue("scope"))
		file, hdr, err := r.FormFile("file")
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "INVALID", "multipart field 'file' is required")
			return
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, maxMarketUploadBytes+1))
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "INVALID", "read uploaded file: "+err.Error())
			return
		}
		if len(data) > maxMarketUploadBytes {
			writeError(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "upload exceeds 24 MiB limit")
			return
		}
		req.Filename = hdr.Filename
		req.Data = data
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, maxMarketUploadBytes)
		var body struct {
			RequestID     string `json:"request_id"`
			PackageID     string `json:"package_id,omitempty"`
			DisplayName   string `json:"display_name,omitempty"`
			Filename      string `json:"filename"`
			ArchiveBase64 string `json:"archive_base64"`
			Scope         string `json:"scope,omitempty"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
			return
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(body.ArchiveBase64))
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "INVALID", "invalid archive_base64: "+err.Error())
			return
		}
		req = market.UploadRequest{
			RequestID:   strings.TrimSpace(body.RequestID),
			PackageID:   strings.TrimSpace(body.PackageID),
			DisplayName: strings.TrimSpace(body.DisplayName),
			Filename:    strings.TrimSpace(body.Filename),
			Data:        raw,
			Scope:       strings.TrimSpace(body.Scope),
		}
	}

	if req.RequestID == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "request_id is required")
		return
	}
	if req.Filename == "" {
		req.Filename = "SKILL.md"
	}
	if strings.EqualFold(req.Scope, "GLOBAL") && !isAdminPrincipal(p) {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "admin role required for GLOBAL package scope")
		return
	}

	res, err := s.marketService().Upload(r.Context(), p.UserID, isAdminPrincipal(p), req)
	if err != nil {
		mapMarketError(w, r, err)
		return
	}
	writeMarketInstall(w, res)
}

func (s *PublicServer) handleDeleteMarketPackage(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.requireHumanOrigin(p); err != nil {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "HUMAN_ORIGIN required to uninstall capability packages")
		return
	}
	pkgID := strings.TrimSpace(r.PathValue("pkg_id"))
	if !market.ValidPackageID(pkgID) {
		writeError(w, r, http.StatusBadRequest, "INVALID", "invalid pkg_id")
		return
	}
	if err := s.marketService().Uninstall(r.Context(), p.UserID, isAdminPrincipal(p), pkgID); err != nil {
		mapMarketError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func mapMarketError(w http.ResponseWriter, r *http.Request, err error) {
	var me *market.MarketError
	if errors.As(err, &me) {
		status := me.HTTPStatus
		if status <= 0 {
			status = http.StatusBadRequest
		}
		code := me.Code
		if code == "" {
			code = "INVALID"
		}
		message := me.Message
		switch code {
		case market.ErrCodeSSRFBlocked:
			message = "Endpoint blocked by network policy"
		case market.ErrCodeUnsupportedSource:
			message = "Unsupported source. " + market.SupportedSourcesHint
		}
		writeError(w, r, status, code, message)
		return
	}
	switch {
	case errors.Is(err, netguard.ErrSSRFBlocked):
		writeError(w, r, http.StatusBadRequest, market.ErrCodeSSRFBlocked, "Endpoint blocked by network policy")
	case errors.Is(err, seams.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", err.Error())
	case errors.Is(err, seams.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, seams.ErrConflict):
		writeError(w, r, http.StatusConflict, "CONFLICT", err.Error())
	default:
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
	}
}
