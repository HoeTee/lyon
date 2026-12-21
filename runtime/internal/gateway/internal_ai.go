package gateway

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/king-ly01/lyon-core/internal/plugins/llm/openai"
	"github.com/king-ly01/lyon-core/internal/plugins/websearch"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

// InternalAIConfig configures the :8081 Internal AI Gateway & WebSearch server.
// Only this server holds upstream LLM and web search API keys (Brain holds zero keys).
type InternalAIConfig struct {
	Models        seams.ModelProvider
	WebSearch     seams.WebSearchProvider
	InternalToken string
	Audit         seams.AuditSink
}

// InternalAIServer implements the :8081 internal endpoints called by Brain's
// openai.GatewayClient and websearch.GatewayClient.
type InternalAIServer struct {
	models        seams.ModelProvider
	webSearch     seams.WebSearchProvider
	internalToken string
	audit         seams.AuditSink
}

// NewInternalAIServer creates an InternalAIServer.
func NewInternalAIServer(cfg InternalAIConfig) *InternalAIServer {
	return &InternalAIServer{
		models:        cfg.Models,
		webSearch:     cfg.WebSearch,
		internalToken: strings.TrimSpace(cfg.InternalToken),
		audit:         cfg.Audit,
	}
}

// Models returns the active ModelProvider wired into the Internal AI Gateway.
func (s *InternalAIServer) Models() seams.ModelProvider { return s.models }

// Handler returns the :8081 HTTP handler.
func (s *InternalAIServer) Handler() http.Handler {
	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	internal := http.NewServeMux()
	internal.HandleFunc("GET /internal/v1/models", s.handleListModels)
	internal.HandleFunc("POST /internal/v1/chat/stream", s.handleChatStream)
	internal.HandleFunc("POST /internal/v1/web/search", s.handleWebSearch)
	internal.HandleFunc("POST /internal/v1/web/fetch", s.handleWebFetch)

	root.Handle("/internal/", s.internalTokenMiddleware(internal))
	return traceMiddleware(root)
}

func (s *InternalAIServer) internalTokenMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.internalToken != "" {
			got := strings.TrimSpace(r.Header.Get("X-Internal-Token"))
			if len(got) != len(s.internalToken) || subtle.ConstantTimeCompare([]byte(got), []byte(s.internalToken)) != 1 {
				writeError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid internal token")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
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
	hits, err := s.webSearch.Search(r.Context(), req)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if hits == nil {
		hits = []seams.WebSearchHit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}

func (s *InternalAIServer) handleWebFetch(w http.ResponseWriter, r *http.Request) {
	if s.webSearch == nil {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "web search provider not configured")
		return
	}
	var req websearch.FetchReq
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	res, err := s.webSearch.FetchClean(r.Context(), req.URL, req.MaxBytes)
	if err != nil {
		if errors.Is(err, seams.ErrForbidden) {
			writeError(w, r, http.StatusForbidden, "FORBIDDEN", err.Error())
			return
		}
		mapError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
