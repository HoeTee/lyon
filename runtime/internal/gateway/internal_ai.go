package gateway

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/pluginbus"
	"github.com/king-ly01/lyon-core/internal/plugins/llm/openai"
	"github.com/king-ly01/lyon-core/internal/plugins/mcpclient"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
	"github.com/king-ly01/lyon-sdk/pluginv1"
)

const mcpSecretEnvPrefix = "LYON_MCP_SECRET_"

// InternalAIConfig configures the :8081 Internal AI Gateway, WebSearch, and Remote MCP proxy server.
// Only this server holds upstream LLM, web search, and remote MCP credentials (Brain holds zero keys).
type InternalAIConfig struct {
	WakeCloud      func(context.Context, string, string) (*seams.Workspace, error)
	Models         seams.ModelProvider
	WebSearch      seams.WebSearchProvider
	Repo           seams.Repository
	Cache          seams.CacheAndSignal
	SecretBox      *secretbox.Box
	InternalToken  string
	Audit          seams.AuditSink
	PluginRegistry *pluginbus.Registry
	MCPPool        *mcpclient.Pool
}

// InternalAIServer implements the :8081 internal endpoints called by Brain's
// openai.GatewayClient, websearch.GatewayClient, and remote MCP D6 proxy.
type InternalAIServer struct {
	wakeCloud      func(context.Context, string, string) (*seams.Workspace, error)
	models         seams.ModelProvider
	webSearch      seams.WebSearchProvider
	repo           seams.Repository
	secretBox      *secretbox.Box
	internalToken  string
	audit          seams.AuditSink
	pluginRegistry *pluginbus.Registry
	mcpPool        *mcpclient.Pool
}

// NewInternalAIServer creates an InternalAIServer.
func NewInternalAIServer(cfg InternalAIConfig) *InternalAIServer {
	reg := cfg.PluginRegistry
	if reg == nil {
		reg = pluginbus.NewRegistry(cfg.Repo, cfg.Cache)
	}
	pool := cfg.MCPPool
	if pool == nil {
		pool = mcpclient.NewPool(mcpclient.PoolConfig{})
	}
	return &InternalAIServer{
		wakeCloud:      cfg.WakeCloud,
		models:         cfg.Models,
		webSearch:      cfg.WebSearch,
		repo:           cfg.Repo,
		secretBox:      cfg.SecretBox,
		internalToken:  strings.TrimSpace(cfg.InternalToken),
		audit:          cfg.Audit,
		pluginRegistry: reg,
		mcpPool:        pool,
	}
}

// Close releases pooled remote MCP sessions held by the internal gateway.
func (s *InternalAIServer) Close() error {
	if s.mcpPool != nil {
		return s.mcpPool.Close()
	}
	return nil
}

// PluginRegistry returns the internal pluginbus.Registry exposed on :8081.
func (s *InternalAIServer) PluginRegistry() *pluginbus.Registry { return s.pluginRegistry }

// MCPPool returns the tenant-isolated remote MCP session pool.
func (s *InternalAIServer) MCPPool() *mcpclient.Pool { return s.mcpPool }

// Models returns the active ModelProvider wired into the Internal AI Gateway.
func (s *InternalAIServer) Models() seams.ModelProvider { return s.models }

// Handler returns the :8081 HTTP handler.
func (s *InternalAIServer) Handler() http.Handler {
	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	internal := http.NewServeMux()
	internal.HandleFunc("POST /internal/workspaces/wake-cloud", s.handleWakeCloud)
	internal.HandleFunc("GET /internal/v1/models", s.handleListModels)
	internal.HandleFunc("POST /internal/v1/chat/stream", s.handleChatStream)
	internal.HandleFunc("POST /internal/v1/web/search", s.handleWebSearch)
	internal.HandleFunc("POST /internal/v1/web/fetch", s.handleWebFetch)
	internal.HandleFunc("POST /internal/v1/mcp/call", s.handleMCPCall)
	internal.HandleFunc("POST /internal/v1/registry/register", s.handleRegistryRegister)
	internal.HandleFunc("POST /internal/v1/registry/heartbeat", s.handleRegistryHeartbeat)

	root.Handle("/internal/", s.internalTokenMiddleware(internal))
	return traceMiddleware(root)
}

func (s *InternalAIServer) internalTokenMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Fail-closed: :8081 internal endpoints require a configured INTERNAL_AI_TOKEN.
		if s.internalToken == "" {
			writeError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "internal token not configured")
			return
		}
		got := strings.TrimSpace(r.Header.Get("X-Internal-Token"))
		if len(got) != len(s.internalToken) || subtle.ConstantTimeCompare([]byte(got), []byte(s.internalToken)) != 1 {
			writeError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid internal token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *InternalAIServer) handleWakeCloud(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UserID    string `json:"user_id"`
		SessionID string `json:"session_id"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil || strings.TrimSpace(req.UserID) == "" || strings.TrimSpace(req.SessionID) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "user_id and session_id required")
		return
	}
	if s.wakeCloud == nil {
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", "cloud wake unavailable")
		return
	}
	ws, err := s.wakeCloud(r.Context(), strings.TrimSpace(req.UserID), strings.TrimSpace(req.SessionID))
	if errors.Is(err, seams.ErrWorkspaceOffline) || errors.Is(err, context.DeadlineExceeded) {
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", "cloud workspace unavailable")
		return
	}
	if err != nil || ws == nil {
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", "cloud wake failed")
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

func (s *InternalAIServer) handleListModels(w http.ResponseWriter, r *http.Request) {
	if s.models == nil {
		writeJSON(w, http.StatusOK, map[string]any{"models": []seams.ModelInfo{}})
		return
	}
	userID := strings.TrimSpace(r.Header.Get("X-User-ID"))
	models, err := s.models.ListModels(r.Context(), userID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if models == nil {
		models = []seams.ModelInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *InternalAIServer) handleChatStream(w http.ResponseWriter, r *http.Request) {
	if s.models == nil {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "model provider not configured")
		return
	}
	var req seams.ModelReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	if req.UserID == "" {
		req.UserID = strings.TrimSpace(r.Header.Get("X-User-ID"))
	}

	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	fl, _ := w.(http.Flusher)
	enc := json.NewEncoder(w)
	writeFrame := func(frame openai.StreamFrame) error {
		if err := enc.Encode(frame); err != nil {
			return err
		}
		if fl != nil {
			fl.Flush()
		}
		return nil
	}

	resp, err := s.models.StreamChat(r.Context(), req, func(chunk seams.ModelChunk) error {
		cp := chunk
		return writeFrame(openai.StreamFrame{
			Type:  "chunk",
			Chunk: &cp,
		})
	})
	if err != nil {
		_ = writeFrame(openai.StreamFrame{
			Type:  "error",
			Error: err.Error(),
		})
		return
	}
	if resp == nil {
		resp = &seams.ModelResp{}
	}
	_ = writeFrame(openai.StreamFrame{
		Type: "final",
		Resp: resp,
	})

	if s.audit != nil {
		summary, _ := json.Marshal(map[string]any{
			"model":      req.Model,
			"tool_calls": len(resp.ToolCalls),
			"usage":      seams.ModelUsage{TokensIn: resp.TokensIn, CachedTokens: resp.CachedTokens, TokensOut: resp.TokensOut, ReasoningTokens: resp.ReasoningTokens, TotalTokens: resp.TotalTokens},
			"text":       redact.Text(resp.Text),
		})
		_ = s.audit.WriteRedacted(r.Context(), seams.AuditRecord{
			UserID:       req.UserID,
			ThreadID:     req.ThreadID,
			BotID:        req.BotID,
			TraceID:      traceIDFromContext(r.Context()),
			Model:        req.Model,
			Kind:         "llm.chat",
			RedactedJSON: summary,
			TokensIn:     resp.TokensIn,
			TokensOut:    resp.TokensOut,
			CachedTokens: resp.CachedTokens,
			CostMicros:   resp.CostMicros,
		})
	}
}

func (s *InternalAIServer) writeInternalAudit(ctx context.Context, userID, kind string, fields map[string]any) {
	if s.audit == nil {
		return
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return
	}
	_ = s.audit.WriteRedacted(ctx, seams.AuditRecord{
		UserID:       userID,
		TraceID:      traceIDFromContext(ctx),
		Kind:         kind,
		RedactedJSON: raw,
	})
}

func auditErrorCode(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, seams.ErrForbidden):
		return "FORBIDDEN"
	case errors.Is(err, seams.ErrNotFound):
		return "NOT_FOUND"
	case errors.Is(err, seams.ErrConflict):
		return "CONFLICT"
	case errors.Is(err, seams.ErrQuotaExceeded):
		return "QUOTA_EXCEEDED"
	case errors.Is(err, context.DeadlineExceeded):
		return "TIMEOUT"
	default:
		return "INTERNAL"
	}
}

func (s *InternalAIServer) handleWebSearch(w http.ResponseWriter, r *http.Request) {
	if s.webSearch == nil {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "web search provider not configured")
		return
	}
	var req seams.WebSearchReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	start := time.Now()
	userID := strings.TrimSpace(r.Header.Get("X-User-ID"))
	hits, err := s.webSearch.SearchWithOptions(r.Context(), req)
	latencyMS := time.Since(start).Milliseconds()
	if err != nil {
		s.writeInternalAudit(r.Context(), userID, "web.search", map[string]any{
			"query":      redact.Text(req.Query),
			"topic":      req.Topic,
			"time_range": req.TimeRange,
			"latency_ms": latencyMS,
			"error_code": auditErrorCode(err),
			"error":      redact.Text(err.Error()),
		})
		mapError(w, r, err)
		return
	}
	if hits == nil {
		hits = []seams.WebSearchHit{}
	}
	s.writeInternalAudit(r.Context(), userID, "web.search", map[string]any{
		"query":      redact.Text(req.Query),
		"topic":      req.Topic,
		"time_range": req.TimeRange,
		"hits_count": len(hits),
		"latency_ms": latencyMS,
		"error_code": "",
	})
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}

func (s *InternalAIServer) handleWebFetch(w http.ResponseWriter, r *http.Request) {
	if s.webSearch == nil {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "web search provider not configured")
		return
	}
	var req seams.WebFetchReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	start := time.Now()
	userID := strings.TrimSpace(r.Header.Get("X-User-ID"))
	res, err := s.webSearch.FetchPage(r.Context(), req.URL, req.MaxBytes)
	latencyMS := time.Since(start).Milliseconds()
	if err != nil {
		errCode := auditErrorCode(err)
		s.writeInternalAudit(r.Context(), userID, "web.fetch", map[string]any{
			"url":        redact.Text(req.URL),
			"latency_ms": latencyMS,
			"error_code": errCode,
			"error":      redact.Text(err.Error()),
		})
		if errors.Is(err, seams.ErrForbidden) {
			writeError(w, r, http.StatusForbidden, "FORBIDDEN", err.Error())
			return
		}
		mapError(w, r, err)
		return
	}
	statusCode := 0
	bodyBytes := 0
	truncated := false
	if res != nil {
		statusCode = res.StatusCode
		bodyBytes = len(res.Body)
		truncated = res.Truncated
	}
	s.writeInternalAudit(r.Context(), userID, "web.fetch", map[string]any{
		"url":         redact.Text(req.URL),
		"status_code": statusCode,
		"bytes":       bodyBytes,
		"truncated":   truncated,
		"latency_ms":  latencyMS,
		"error_code":  "",
	})
	writeJSON(w, http.StatusOK, res)
}

func resolveMCPSecret(box *secretbox.Box, secretRef string) (string, error) {
	ref := strings.TrimSpace(secretRef)
	if ref == "" {
		return "", nil
	}
	if strings.HasPrefix(ref, "v1:") {
		if box == nil {
			return "", errors.New("secret box unavailable to decrypt v1: mcp secret")
		}
		pt, err := box.Decrypt(ref)
		if err != nil {
			return "", fmt.Errorf("decrypt v1: mcp secret: %w", err)
		}
		return strings.TrimSpace(pt), nil
	}
	if strings.HasPrefix(ref, "env:") {
		envKey := strings.TrimSpace(strings.TrimPrefix(ref, "env:"))
		// Strictly allowlist LYON_MCP_SECRET_* so internal Control Plane secrets
		// (LLM_API_KEY, INTERNAL_AI_TOKEN, JWT_SECRET, PG_ADMIN_DSN, etc.) can never be exfiltrated.
		if !strings.HasPrefix(envKey, mcpSecretEnvPrefix) {
			return "", fmt.Errorf("mcp secret env %q is outside %s* allowlist", envKey, mcpSecretEnvPrefix)
		}
		return strings.TrimSpace(os.Getenv(envKey)), nil
	}
	return "", errors.New("plaintext mcp secret_ref is forbidden; expected v1: ciphertext or env:LYON_MCP_SECRET_*")
}

func resolveMCPHeaders(box *secretbox.Box, raw json.RawMessage) map[string]string {
	headers := map[string]string{}
	if len(raw) == 0 {
		return headers
	}
	_ = json.Unmarshal(raw, &headers)
	for k, v := range headers {
		if strings.HasPrefix(strings.TrimSpace(v), "v1:") && box != nil {
			if pt, err := box.Decrypt(strings.TrimSpace(v)); err == nil {
				headers[k] = pt
			}
		}
	}
	return headers
}

func allowPrivateMCPEndpoints() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("ALLOW_PRIVATE_MCP_ENDPOINTS")), "true")
}

func (s *InternalAIServer) handleMCPCall(w http.ResponseWriter, r *http.Request) {
	if s.repo == nil {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "mcp repository not configured")
		return
	}
	var req struct {
		UserID   string          `json:"user_id"`
		ServerID string          `json:"server_id"`
		ToolName string          `json:"tool_name"`
		ArgsJSON json.RawMessage `json:"args_json,omitempty"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	req.UserID = strings.TrimSpace(req.UserID)
	req.ServerID = strings.TrimSpace(req.ServerID)
	req.ToolName = strings.TrimSpace(req.ToolName)
	if req.UserID == "" || req.ServerID == "" || req.ToolName == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "user_id, server_id, and tool_name are required")
		return
	}

	start := time.Now()
	srv, err := s.repo.GetMCPServer(r.Context(), req.UserID, req.ServerID)
	// The repository also accepts display names. A stale ID must not be
	// rebound to an unrelated server that happens to have that name.
	if err == nil && srv.ServerID != req.ServerID {
		err = seams.ErrNotFound
	}
	if err != nil {
		s.writeInternalAudit(r.Context(), req.UserID, "mcp.call", map[string]any{
			"server_id":  req.ServerID,
			"tool_name":  req.ToolName,
			"latency_ms": time.Since(start).Milliseconds(),
			"error_code": auditErrorCode(err),
			"error":      redact.Text(err.Error()),
		})
		mapError(w, r, err)
		return
	}
	if !srv.Enabled {
		s.writeInternalAudit(r.Context(), req.UserID, "mcp.call", map[string]any{
			"server_id":  req.ServerID,
			"tool_name":  req.ToolName,
			"latency_ms": time.Since(start).Milliseconds(),
			"error_code": "FORBIDDEN",
			"error":      "mcp server is disabled",
		})
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "mcp server is disabled")
		return
	}
	if strings.TrimSpace(srv.EndpointURL) == "" {
		s.writeInternalAudit(r.Context(), req.UserID, "mcp.call", map[string]any{
			"server_id":  req.ServerID,
			"tool_name":  req.ToolName,
			"latency_ms": time.Since(start).Milliseconds(),
			"error_code": "INVALID",
			"error":      "mcp server has no endpoint_url",
		})
		writeError(w, r, http.StatusBadRequest, "INVALID", "mcp server has no endpoint_url")
		return
	}

	headers := resolveMCPHeaders(s.secretBox, srv.HeadersJSON)
	bearer, secretErr := resolveMCPSecret(s.secretBox, cmp.Or(srv.SecretRef, srv.AuthEnc))
	if secretErr != nil {
		s.writeInternalAudit(r.Context(), req.UserID, "mcp.call", map[string]any{
			"server_id":  req.ServerID,
			"tool_name":  req.ToolName,
			"latency_ms": time.Since(start).Milliseconds(),
			"error_code": "FORBIDDEN",
			"error":      redact.Text(secretErr.Error()),
		})
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", secretErr.Error())
		return
	}
	argsJSON := req.ArgsJSON
	if len(argsJSON) == 0 {
		argsJSON = json.RawMessage(`{}`)
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	srvCfg := mcpclient.ServerConfig{
		EndpointURL:       srv.EndpointURL,
		Transport:         srv.Transport,
		Headers:           headers,
		BearerToken:       bearer,
		Timeout:           30 * time.Second,
		AllowPrivateHosts: allowPrivateMCPEndpoints(),
	}
	out, isErr, err := s.mcpPool.CallTool(callCtx, req.UserID, cmp.Or(srv.ServerID, req.ServerID), srvCfg, req.ToolName, argsJSON)
	latencyMS := time.Since(start).Milliseconds()
	if err != nil {
		errCode := "MCP_CALL_ERROR"
		if errors.Is(err, seams.ErrForbidden) {
			errCode = "FORBIDDEN"
		}
		s.writeInternalAudit(r.Context(), req.UserID, "mcp.call", map[string]any{
			"server_id":  req.ServerID,
			"tool_name":  req.ToolName,
			"latency_ms": latencyMS,
			"error_code": errCode,
		})
		if errors.Is(err, seams.ErrForbidden) {
			writeError(w, r, http.StatusForbidden, "FORBIDDEN", "MCP call blocked")
			return
		}
		writeError(w, r, http.StatusBadGateway, "MCP_CALL_ERROR", "MCP call failed")
		return
	}
	s.writeInternalAudit(r.Context(), req.UserID, "mcp.call", map[string]any{
		"server_id":  req.ServerID,
		"tool_name":  req.ToolName,
		"is_error":   isErr,
		"latency_ms": latencyMS,
		"error_code": "",
		"output":     redact.Text(out),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"output":   out,
		"is_error": isErr,
	})
}

func (s *InternalAIServer) handleRegistryRegister(w http.ResponseWriter, r *http.Request) {
	if s.pluginRegistry == nil {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "plugin registry not configured")
		return
	}
	var req pluginv1.RegisterReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	ver, err := s.pluginRegistry.Register(r.Context(), req)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin_id": req.PluginID,
		"version":   ver,
		"status":    "registered",
	})
}

func (s *InternalAIServer) handleRegistryHeartbeat(w http.ResponseWriter, r *http.Request) {
	if s.pluginRegistry == nil {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "plugin registry not configured")
		return
	}
	var req pluginv1.HeartbeatReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	if err := s.pluginRegistry.Heartbeat(r.Context(), req); err != nil {
		if errors.Is(err, seams.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "NOT_FOUND", err.Error())
			return
		}
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin_id": req.PluginID,
		"status":    "ok",
	})
}
