package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-sdk/pointcontext"
)

type presignUploadReq struct {
	PointContext json.RawMessage `json:"point_context,omitempty"`
	RequestID    string          `json:"request_id,omitempty"`
	Filename     string          `json:"filename"`
	MimeType     string          `json:"mime_type,omitempty"`
	SizeBytes    int64           `json:"size_bytes,omitempty"`
	ContentSHA   string          `json:"content_sha,omitempty"`
	WorkspaceID  string          `json:"workspace_id,omitempty"`
	SessionID    string          `json:"session_id,omitempty"`
	Kind         string          `json:"kind,omitempty"`
}

func (s *PublicServer) handlePresignUpload(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if s.artifacts == nil {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "artifact store not configured")
		return
	}

	var req presignUploadReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", "invalid upload request")
		return
	}
	var observation *pointcontext.PointContext
	if req.PointContext != nil {
		var pc pointcontext.PointContext
		dec := json.NewDecoder(bytes.NewReader(req.PointContext))
		dec.DisallowUnknownFields()
		if req.SessionID == "" || !utf8.Valid(req.PointContext) || dec.Decode(&pc) != nil {
			writeError(w, r, 400, "INVALID", "invalid point_context or missing session_id")
			return
		}
		clean, err := pointcontext.SanitizePointContext(pc)
		if err != nil {
			writeError(w, r, 400, "INVALID", err.Error())
			return
		}
		observation = &clean
	}
	if req.SessionID != "" {
		if _, err := s.repo.GetSession(r.Context(), p.UserID, req.SessionID); err != nil {
			mapError(w, r, err)
			return
		}
	}
	cleanName, err := sanitizeFilename(req.Filename)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	maxBytes := req.SizeBytes
	if maxBytes <= 0 {
		maxBytes = defaultUploadMaxBytes
	}
	kind := strings.ToUpper(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = "UPLOAD"
	}

	artifactID := newID("art")
	ossKey := fmt.Sprintf("users/%s/uploads/%s/%s", p.UserID, artifactID, cleanName)
	putURL, err := s.artifacts.PresignPut(r.Context(), p.UserID, ossKey, maxBytes, defaultPresignTTL)
	if err != nil {
		mapError(w, r, err)
		return
	}

	now := time.Now().UTC()
	exp := now.Add(24 * time.Hour)
	art := seams.Artifact{
		PointContext: observation,
		ArtifactID:   artifactID,
		UserID:       p.UserID,
		WorkspaceID:  req.WorkspaceID,
		SessionID:    req.SessionID,
		Kind:         kind,
		Filename:     cleanName,
		MimeType:     req.MimeType,
		SizeBytes:    req.SizeBytes,
		ContentSHA:   req.ContentSHA,
		OSSKey:       ossKey,
		ExpiresAt:    &exp,
		CreatedAt:    now,
	}
	if err := s.repo.CreateArtifact(r.Context(), art); err != nil {
		mapError(w, r, err)
		return
	}

	if p.Origin == seams.OriginHuman && art.SessionID != "" && art.IsPointCapture() {
		s.watchVoiceCapture(r.Context(), art)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"artifact_id":        artifactID,
		"oss_key":            ossKey,
		"upload_url":         putURL,
		"method":             http.MethodPut,
		"expires_in_seconds": int(defaultPresignTTL.Seconds()),
	})
}

const (
	maxInlineArtifactBytes = 20 << 20 // 20 MiB
	artifactSandboxCSP     = "sandbox; default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'"
)

var safeInlineMIMETypes = map[string]bool{
	"image/png":        true,
	"image/jpeg":       true,
	"image/webp":       true,
	"image/gif":        true,
	"application/pdf":  true,
	"text/plain":       true,
	"text/markdown":    true,
	"text/csv":         true,
	"application/json": true,
}

func resolveArtifactMediaType(mimeType, filename string, data []byte) string {
	if raw := strings.TrimSpace(mimeType); raw != "" {
		if mt, _, err := mime.ParseMediaType(raw); err == nil && mt != "" {
			return strings.ToLower(mt)
		}
	}
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".md", ".markdown":
		return "text/markdown"
	case ".csv":
		return "text/csv"
	case ".json":
		return "application/json"
	case ".svg":
		return "image/svg+xml"
	case ".html", ".htm":
		return "text/html"
	case ".xhtml":
		return "application/xhtml+xml"
	case ".js", ".mjs":
		return "application/javascript"
	}
	if ext != "" {
		if byExt := mime.TypeByExtension(ext); byExt != "" {
			if mt, _, err := mime.ParseMediaType(byExt); err == nil && mt != "" {
				return strings.ToLower(mt)
			}
		}
	}
	if len(data) > 0 {
		if mt, _, err := mime.ParseMediaType(http.DetectContentType(data)); err == nil && mt != "" {
			return strings.ToLower(mt)
		}
	}
	return "application/octet-stream"
}

func safeContentDispositionFilename(name string) string {
	cleaned := strings.NewReplacer("\r", "", "\n", "", `"`, "", "\\", "").Replace(strings.TrimSpace(name))
	if cleaned == "" {
		return "artifact"
	}
	return cleaned
}

func setArtifactSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", artifactSandboxCSP)
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Cache-Control", "private, max-age=300")
}

type artifactObjectReader interface {
	GetObject(ctx context.Context, userID, key string) ([]byte, error)
}

func (s *PublicServer) handleDownloadArtifact(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if s.artifacts == nil {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "artifact store not configured")
		return
	}
	artifactID := r.PathValue("artifact_id")
	art, err := s.repo.GetArtifact(r.Context(), p.UserID, artifactID)
	if err != nil {
		mapError(w, r, err)
		return
	}

	wantInline := r.URL.Query().Get("inline") == "1"
	wantRaw := r.URL.Query().Get("raw") == "1"

	if wantInline || wantRaw {
		if wantInline && art.SizeBytes > maxInlineArtifactBytes {
			writeError(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "artifact exceeds 20MiB inline preview limit")
			return
		}
		if reader, ok := s.artifacts.(artifactObjectReader); ok {
			data, err := reader.GetObject(r.Context(), p.UserID, art.OSSKey)
			if err != nil {
				mapError(w, r, err)
				return
			}
			if wantInline && int64(len(data)) > maxInlineArtifactBytes {
				writeError(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "artifact exceeds 20MiB inline preview limit")
				return
			}
			setArtifactSecurityHeaders(w)
			dispName := safeContentDispositionFilename(art.Filename)
			if wantInline {
				mediaType := resolveArtifactMediaType(art.MimeType, art.Filename, data)
				if safeInlineMIMETypes[mediaType] {
					ct := mediaType
					if strings.HasPrefix(mediaType, "text/") || mediaType == "application/json" {
						ct = mediaType + "; charset=utf-8"
					}
					w.Header().Set("Content-Type", ct)
					w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", dispName))
				} else {
					w.Header().Set("Content-Type", "application/octet-stream")
					w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", dispName))
				}
			} else {
				ct := strings.TrimSpace(art.MimeType)
				if ct == "" {
					ct = "application/octet-stream"
				}
				w.Header().Set("Content-Type", ct)
				w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", dispName))
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
		if wantInline {
			writeError(w, r, http.StatusNotImplemented, "UNAVAILABLE", "inline artifact streaming not supported by artifact store")
			return
		}
	}

	getURL, err := s.artifacts.PresignGet(r.Context(), p.UserID, art.OSSKey, defaultPresignTTL)
	if err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"artifact_id":        art.ArtifactID,
		"filename":           art.Filename,
		"mime_type":          art.MimeType,
		"size_bytes":         art.SizeBytes,
		"download_url":       getURL,
		"expires_in_seconds": int(defaultPresignTTL.Seconds()),
	})
}

func (s *PublicServer) handleListSkills(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	skills, err := s.repo.ListSkills(r.Context(), p.UserID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if skills == nil {
		skills = []seams.Skill{}
	}
	for i := range skills {
		skills[i].RestrictPackageEnv()
	}
	writeJSON(w, http.StatusOK, map[string]any{"skills": skills})
}

type publishSkillReq struct {
	RequestID   string `json:"request_id,omitempty"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	ContentSHA  string `json:"content_sha"`
	ArtifactURI string `json:"artifact_uri"`
	Summary     string `json:"summary,omitempty"`
	Public      bool   `json:"public,omitempty"`
}

func (s *PublicServer) handlePublishSkill(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	var req publishSkillReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.Version) == "" ||
		strings.TrimSpace(req.ContentSHA) == "" || strings.TrimSpace(req.ArtifactURI) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "name, version, content_sha, and artifact_uri are required")
		return
	}

	owner := p.UserID
	if req.Public && p.Origin == seams.OriginHuman && p.Role == "admin" {
		owner = ""
	}
	skill := seams.Skill{
		SkillID:     newID("sk"),
		OwnerUserID: owner,
		Name:        strings.TrimSpace(req.Name),
		Version:     strings.TrimSpace(req.Version),
		ContentSHA:  strings.TrimSpace(req.ContentSHA),
		ArtifactURI: strings.TrimSpace(req.ArtifactURI),
		Summary:     req.Summary,
		Enabled:     true,
		CreatedAt:   time.Now().UTC(),
	}
	if err := s.repo.PublishSkill(r.Context(), skill); err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, skill)
}

type createSnapshotReq struct {
	RequestID   string `json:"request_id,omitempty"`
	TriggerKind string `json:"trigger_kind,omitempty"`
	ParentID    string `json:"parent_id,omitempty"`
}

func (s *PublicServer) handleCreateSnapshot(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	wid := r.PathValue("wid")

	ctx := r.Context()
	ws, err := s.repo.GetWorkspace(ctx, p.UserID, wid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if strings.EqualFold(ws.ExecutionKind, "LOCAL") {
		writeError(w, r, http.StatusBadRequest, "LOCAL_UNSUPPORTED", "snapshots are unsupported for LOCAL workspaces")
		return
	}

	var req createSnapshotReq
	if err := decodeStrictJSON(r, &req, true); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	if s.artifacts == nil {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "artifact store not configured")
		return
	}
	if s.execHost == nil {
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", "exec host not configured")
		return
	}

	triggerKind := strings.ToUpper(strings.TrimSpace(req.TriggerKind))
	if triggerKind == "" {
		triggerKind = "MANUAL"
	}

	snapID := newID("snap")
	manifestKey := fmt.Sprintf("users/%s/snapshots/%s/%s/manifest.json", p.UserID, wid, snapID)
	archiveKey := fmt.Sprintf("users/%s/snapshots/%s/%s/archive.tar.gz", p.UserID, wid, snapID)

	manifestURL, err := s.artifacts.PresignPut(ctx, p.UserID, manifestKey, 16<<20, defaultPresignTTL)
	if err != nil {
		mapError(w, r, err)
		return
	}
	archiveURL, err := s.artifacts.PresignPut(ctx, p.UserID, archiveKey, 1<<30, defaultPresignTTL)
	if err != nil {
		mapError(w, r, err)
		return
	}

	res, err := s.execHost.Call(ctx, wid, &handsv1.HostFrame{
		Priority:    handsv1.PriorityNormal,
		WorkspaceID: wid,
		Snapshot: &handsv1.SnapshotReq{
			Op:                 handsv1.SnapshotOpBackup,
			SnapshotID:         snapID,
			ParentSnapshotID:   req.ParentID,
			ManifestUploadURL:  manifestURL,
			ArchiveTransferURL: archiveURL,
		},
	})
	if err != nil {
		mapError(w, r, err)
		return
	}
	if mapDaemonResultError(w, r, res) {
		return
	}

	var meta struct {
		FileCount  int   `json:"file_count"`
		TotalBytes int64 `json:"total_bytes"`
	}
	if len(res.PayloadJSON) > 0 {
		_ = json.Unmarshal(res.PayloadJSON, &meta)
	}

	snap := seams.WorkspaceSnapshot{
		SnapshotID:  snapID,
		UserID:      p.UserID,
		WorkspaceID: wid,
		TriggerKind: triggerKind,
		ParentID:    req.ParentID,
		ManifestKey: manifestKey,
		ArchiveKey:  archiveKey,
		FileCount:   meta.FileCount,
		SizeBytes:   meta.TotalBytes,
		CreatedAt:   time.Now().UTC(),
	}
	if err := s.repo.CreateWorkspaceSnapshot(ctx, snap); err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, snap)
}

func (s *PublicServer) handleListModels(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if s.models == nil {
		writeJSON(w, http.StatusOK, map[string]any{"models": []seams.ModelInfo{}})
		return
	}
	models, err := s.models.ListModels(r.Context(), p.UserID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if models == nil {
		models = []seams.ModelInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *PublicServer) handleWorkspaceMCPStatus(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	wid := r.PathValue("wid")
	ws, err := s.repo.GetWorkspace(r.Context(), p.UserID, wid)
	if err != nil {
		mapError(w, r, err)
		return
	}

	cat, found := s.getMcpCatalog(wid)
	servers := json.RawMessage(`[]`)
	if found && len(cat.Servers) > 0 {
		servers = publicCatalogServers(cat.Servers)
	}
	bindings := []map[string]any{}
	if ws.SessionID != "" {
		if list, bErr := s.repo.ListMCPBindings(r.Context(), p.UserID, ws.SessionID); bErr == nil {
			for _, binding := range list {
				bindings = append(bindings, publicMCPBinding(binding))
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"workspace_id":  wid,
		"config_sha256": cat.ConfigSHA256,
		"needs_trust":   cat.NeedsTrust,
		"servers":       servers,
		"bindings":      bindings,
	})
}

type bindMCPReq struct {
	Name        string `json:"name"`
	Transport   string `json:"transport,omitempty"` // HTTP_SSE | STREAMABLE_HTTP
	EndpointURL string `json:"endpoint_url"`
	SecretRef   string `json:"secret_ref,omitempty"`
}

func (s *PublicServer) handleBindSessionMCP(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	sid := r.PathValue("sid")
	if _, err := s.repo.GetSession(r.Context(), p.UserID, sid); err != nil {
		mapError(w, r, err)
		return
	}

	var req bindMCPReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.EndpointURL) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "name and endpoint_url are required")
		return
	}
	transport := strings.ToUpper(strings.TrimSpace(req.Transport))
	if transport == "" {
		transport = "STREAMABLE_HTTP"
	}
	if transport != "HTTP_SSE" && transport != "STREAMABLE_HTTP" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "transport must be HTTP_SSE or STREAMABLE_HTTP")
		return
	}

	binding := seams.MCPBinding{
		BindingID:   newID("mcp"),
		ScopeKind:   "SESSION",
		ScopeID:     sid,
		UserID:      p.UserID,
		Name:        strings.TrimSpace(req.Name),
		Transport:   transport,
		EndpointURL: strings.TrimSpace(req.EndpointURL),
		SecretRef:   req.SecretRef,
		Enabled:     true,
		CreatedAt:   time.Now().UTC(),
	}
	if err := s.repo.CreateMCPBinding(r.Context(), binding); err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, publicMCPBinding(binding))
}

func publicMCPBinding(b seams.MCPBinding) map[string]any {
	return map[string]any{"binding_id": b.BindingID, "scope_kind": b.ScopeKind, "scope_id": b.ScopeID, "user_id": b.UserID, "name": b.Name, "transport": b.Transport, "enabled": b.Enabled, "created_at": b.CreatedAt, "has_credentials": b.SecretRef != ""}
}
