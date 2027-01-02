package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/market"
	"github.com/king-ly01/lyon-core/internal/pluginbus"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/plugins/exechost/tunnel"
	"github.com/king-ly01/lyon-core/internal/seams"
)

const (
	defaultMaxBotsPerSession    = 8
	defaultMaxRequestBodyBytes  = 4 << 20 // 4 MiB
	defaultSSEPollInterval      = 5 * time.Second
	defaultSSEKeepaliveInterval = 15 * time.Second
	defaultPairTokenTTL         = 120 * time.Second
	defaultPresignTTL           = 15 * time.Minute
	defaultUploadMaxBytes       = 100 << 20 // 100 MiB
	sessionCookieName           = "lyon_session"
	spaIndexCSP                 = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' blob:; font-src 'self' data:; connect-src 'self' https: http: ws: wss:; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
)

type ctxKey string

const (
	ctxKeyPrincipal ctxKey = "lyon.principal"
	ctxKeyTraceID   ctxKey = "lyon.trace_id"
)

// APIError is the unified error body defined in spec/02-api-cli-contract.md §1.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	TraceID string `json:"trace_id"`
}

// PublicConfig configures the :8080 Public REST + Dual-Plane SSE Gateway.
type PublicConfig struct {
	Repo                 seams.Repository
	Auth                 seams.AuthAndRBAC
	Cache                seams.CacheAndSignal
	Hub                  *tunnel.Hub
	ExecHost             seams.ExecHost
	Artifacts            seams.ArtifactStore
	Models               seams.ModelProvider
	CloudProvisioner     seams.WorkspaceProvisioner
	Policy               seams.PolicyAndApproval
	SecretBox            *secretbox.Box
	PluginRegistry       *pluginbus.Registry
	PluginsDir           string
	WebDir               string
	CORSAllowedOrigins   []string
	TunnelEndpoint       string
	MaxBotsPerSession    int
	SSEPollInterval      time.Duration
	SSEKeepaliveInterval time.Duration
}

type mcpCatalogState struct {
	ConfigSHA256 string          `json:"config_sha256,omitempty"`
	Servers      json.RawMessage `json:"servers,omitempty"`
	NeedsTrust   bool            `json:"needs_trust"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

// PublicServer serves the :8080 public REST API, Dual-Plane SSE streams,
// and HTTP tunnel fallback endpoints.
type PublicServer struct {
	repo                 seams.Repository
	auth                 seams.AuthAndRBAC
	cache                seams.CacheAndSignal
	cacheExt             rediscache.CacheExt
	hub                  *tunnel.Hub
	execHost             seams.ExecHost
	artifacts            seams.ArtifactStore
	models               seams.ModelProvider
	cloudProvisioner     seams.WorkspaceProvisioner
	policy               seams.PolicyAndApproval
	secretBox            *secretbox.Box
	speech               *SpeechModelManager
	pluginRegistry       *pluginbus.Registry
	pluginsDir           string
	webDir               string
	corsAllowedOrigins   map[string]bool
	market               *market.Service
	tunnelEndpoint       string
	maxBotsPerSession    int
	ssePollInterval      time.Duration
	sseKeepaliveInterval time.Duration

	shutdownOnce sync.Once
	shutdownCh   chan struct{}

	voiceTitles       sync.WaitGroup
	voiceCaptures     sync.WaitGroup
	voiceCaptureSlots chan struct{}
	voiceTitleMu      sync.Mutex
	voiceTitleJobs    map[string]*voiceTitleJob
	voiceTitleSlots   chan struct{}
	accountLocks      [64]sync.Mutex
	mu                sync.RWMutex
	connectedWS       map[string]tunnel.ConnectedWorkspace
	mcpCatalogs       map[string]mcpCatalogState
	oauthStates       map[string]oauthPendingState
	authRate          map[string]authRateBucket
}

// NewPublicServer creates a configured PublicServer.
func NewPublicServer(cfg PublicConfig) *PublicServer {
	maxBots := cfg.MaxBotsPerSession
	if maxBots <= 0 {
		maxBots = defaultMaxBotsPerSession
	}
	pollInterval := cfg.SSEPollInterval
	if pollInterval <= 0 {
		pollInterval = defaultSSEPollInterval
	}
	keepalive := cfg.SSEKeepaliveInterval
	if keepalive <= 0 {
		keepalive = defaultSSEKeepaliveInterval
	}
	execHost := cfg.ExecHost
	if execHost == nil && cfg.Hub != nil {
		execHost = cfg.Hub
	}
	tunnelEP := strings.TrimSpace(cfg.TunnelEndpoint)
	if tunnelEP == "" {
		tunnelEP = "grpcs://tunnel.lyon.internal:9090"
	}
	var cacheExt rediscache.CacheExt
	if ext, ok := cfg.Cache.(rediscache.CacheExt); ok {
		cacheExt = ext
	}
	sbox := cfg.SecretBox
	if sbox == nil {
		sbox = resolveGatewaySecretBox()
	}
	webDir := strings.TrimSpace(cfg.WebDir)
	if webDir != "" {
		if abs, err := filepath.Abs(webDir); err == nil {
			webDir = abs
		}
	}
	corsOrigins := make(map[string]bool, len(cfg.CORSAllowedOrigins))
	for _, raw := range cfg.CORSAllowedOrigins {
		trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
		if trimmed == "" || trimmed == "*" {
			continue
		}
		if safe, ok := sanitizeExactOrigin(trimmed); ok {
			corsOrigins[safe] = true
		}
	}
	srv := &PublicServer{
		repo:                 cfg.Repo,
		auth:                 cfg.Auth,
		cache:                cfg.Cache,
		cacheExt:             cacheExt,
		hub:                  cfg.Hub,
		execHost:             execHost,
		artifacts:            cfg.Artifacts,
		models:               cfg.Models,
		voiceTitleSlots:      make(chan struct{}, 8),
		voiceCaptureSlots:    make(chan struct{}, 16),
		voiceTitleJobs:       make(map[string]*voiceTitleJob),
		cloudProvisioner:     cfg.CloudProvisioner,
		policy:               cfg.Policy,
		secretBox:            sbox,
		speech:               newSpeechModelManager(),
		pluginRegistry:       cfg.PluginRegistry,
		pluginsDir:           market.ResolvePluginsDir(cfg.PluginsDir),
		webDir:               webDir,
		corsAllowedOrigins:   corsOrigins,
		tunnelEndpoint:       tunnelEP,
		maxBotsPerSession:    maxBots,
		ssePollInterval:      pollInterval,
		sseKeepaliveInterval: keepalive,
		shutdownCh:           make(chan struct{}),
		connectedWS:          make(map[string]tunnel.ConnectedWorkspace),
		mcpCatalogs:          make(map[string]mcpCatalogState),
		oauthStates:          make(map[string]oauthPendingState),
		authRate:             make(map[string]authRateBucket),
	}
	srv.market = &market.Service{
		PluginsDir: srv.pluginsDir,
		Repo:       srv.repo,
		Artifacts:  srv.artifacts,
		SecretBox:  srv.secretBox,
		Dispatcher: &gatewayMarketDispatcher{s: srv},
		Registry:   srv.pluginRegistry,
	}
	return srv
}

// BeginShutdown signals SSE streams and cancels and drains title workers.
// Safe to call multiple times.
func (s *PublicServer) BeginShutdown() {
	if s == nil {
		return
	}
	s.shutdownOnce.Do(func() {
		s.voiceTitleMu.Lock()
		if s.shutdownCh != nil {
			close(s.shutdownCh)
		}
		for _, job := range s.voiceTitleJobs {
			job.cancel()
		}
		s.voiceTitleMu.Unlock()
		s.voiceTitles.Wait()
		s.voiceCaptures.Wait()
	})
}

func (s *PublicServer) publishWake(ctx context.Context, channel string) {
	if s == nil || s.cache == nil || strings.TrimSpace(channel) == "" {
		return
	}
	wp, ok := s.cache.(seams.WakePubSub)
	if !ok || wp == nil {
		return
	}
	_ = wp.PublishWake(ctx, channel)
}

func (s *PublicServer) subscribeWake(ctx context.Context, channel string) (<-chan struct{}, func()) {
	if s == nil || s.cache == nil || strings.TrimSpace(channel) == "" {
		return nil, func() {}
	}
	wp, ok := s.cache.(seams.WakePubSub)
	if !ok || wp == nil {
		return nil, func() {}
	}
	ch, unsub, err := wp.SubscribeWake(ctx, channel)
	if err != nil {
		return nil, func() {}
	}
	if unsub == nil {
		unsub = func() {}
	}
	return ch, unsub
}

// SetHub binds a Tunnel Hub after construction (used by ControlPlane wiring).
func (s *PublicServer) SetHub(h *tunnel.Hub) {
	s.hub = h
	if s.execHost == nil && h != nil {
		s.execHost = h
	}
}

// SetExecHostForTest injects a mock ExecHost in gateway unit tests.
func (s *PublicServer) SetExecHostForTest(h seams.ExecHost) {
	s.execHost = h
}

// Handler returns the complete :8080 HTTP handler.
func (s *PublicServer) Handler() http.Handler {
	root := http.NewServeMux()

	// Public unauthenticated endpoints
	root.HandleFunc("GET /healthz", s.handleHealthz)
	root.HandleFunc("GET /readyz", s.handleReadyz)
	root.HandleFunc("GET /install.sh", s.handleInstallSh)
	root.HandleFunc("GET /install.ps1", s.handleInstallPS1)
	root.HandleFunc("GET /downloads/{platform}/{file}", s.handleDownloadBinary)
	root.HandleFunc("GET /v1/auth/methods", s.handleAuthMethods)
	root.HandleFunc("POST /v1/auth/register", s.handleAuthRegister)
	root.HandleFunc("POST /v1/auth/login", s.handleAuthLogin)
	root.HandleFunc("POST /v1/auth/github/start", s.handleAuthGitHubStart)
	root.HandleFunc("POST /v1/auth/github/poll", s.handleAuthGitHubPoll)
	root.HandleFunc("POST /v1/auth/oauth/{provider}/start", s.handleAuthOAuthStart)
	root.HandleFunc("GET /v1/auth/oauth/{provider}/callback", s.handleAuthOAuthCallback)
	root.HandleFunc("GET /v1/auth/oauth-poll/{state}", s.handleAuthOAuthPoll)
	root.HandleFunc("POST /v1/tunnel/connect", s.handleTunnelConnect)
	root.HandleFunc("GET /v1/tunnel/connect", s.handleTunnelConnect)
	root.HandleFunc("GET /v1/tunnel/poll", s.handleTunnelPoll)
	root.HandleFunc("POST /v1/tunnel/reply", s.handleTunnelReply)

	// Authenticated REST + SSE routes
	authed := http.NewServeMux()

	authed.HandleFunc("GET /v1/capabilities", s.handleCapabilities)
	authed.HandleFunc("GET /v1/auth/me", s.handleAuthMe)
	authed.HandleFunc("POST /v1/auth/logout", s.handleAuthLogout)
	authed.HandleFunc("POST /v1/admin/bootstrap", s.handleAdminBootstrap)
	authed.HandleFunc("GET /v1/admin/users", s.handleAdminUsers)
	authed.HandleFunc("POST /v1/admin/users", s.handleAdminUsers)
	authed.HandleFunc("GET /v1/events", s.handleFeedSSE)
	authed.HandleFunc("GET /v1/bots", s.handleListBots)
	authed.HandleFunc("GET /v1/bot-templates", s.handleBotTemplates)
	authed.HandleFunc("GET /v1/bot-templates/{id}", s.handleBotTemplate)
	authed.HandleFunc("POST /v1/bot-templates/{id}/install", s.handleBotCreation)
	authed.HandleFunc("POST /v1/bots/{bid}/duplicate", s.handleBotCreation)
	authed.HandleFunc("POST /v1/bots", s.handleCreateBot)
	authed.HandleFunc("PUT /v1/me/primary-bot", s.handlePrimaryBot)
	authed.HandleFunc("POST /v1/bots/{bid}/threads/project", s.handleProjectThread)
	authed.HandleFunc("GET /v1/bots/{bid}/history", s.handleHistory)
	authed.HandleFunc("GET /v1/threads/{tid}/history", s.handleHistory)
	authed.HandleFunc("GET /v1/threads/{tid}/artifacts", s.handleThreadArtifacts)
	authed.HandleFunc("GET /v1/me/usage", s.handleUsage)
	authed.HandleFunc("GET /v1/me/preferences", s.handlePreferences)
	authed.HandleFunc("PUT /v1/me/preferences", s.handlePreferences)
	authed.HandleFunc("POST /v1/me/computer/wake", s.handleWakeCloudWorkspace)
	authed.HandleFunc("GET /v1/me/memories", s.handleMemories)
	authed.HandleFunc("POST /v1/me/memories", s.handleMemories)
	authed.HandleFunc("PATCH /v1/me/memories/{mid}", s.handleMemories)
	authed.HandleFunc("DELETE /v1/me/memories/{mid}", s.handleMemories)
	authed.HandleFunc("GET /v1/bots/{bid}/schedules", s.handleSchedules)
	authed.HandleFunc("POST /v1/bots/{bid}/schedules", s.handleSchedules)
	authed.HandleFunc("PATCH /v1/schedules/{id}", s.handleSchedules)
	authed.HandleFunc("DELETE /v1/schedules/{id}", s.handleSchedules)
	authed.HandleFunc("GET /v1/me/webhooks", s.handleWebhooks)
	authed.HandleFunc("PUT /v1/me/webhooks", s.handleWebhooks)
	authed.HandleFunc("DELETE /v1/me/webhooks/{id}", s.handleWebhooks)

	// Sessions & Plane 1 SSE
	authed.HandleFunc("GET /v1/sessions", s.handleListSessions)
	authed.HandleFunc("POST /v1/sessions", s.handleCreateSession)
	authed.HandleFunc("DELETE /v1/sessions/{sid}", s.handleDeleteSession)
	authed.HandleFunc("GET /v1/sessions/{sid}/events", s.handleFeedSSE)

	// Peer Bots
	authed.HandleFunc("GET /v1/sessions/{sid}/bots", s.handleListBots)
	authed.HandleFunc("POST /v1/sessions/{sid}/bots", s.handleCreateBot)
	authed.HandleFunc("GET /v1/bots/{bid}", s.handleGetBot)
	authed.HandleFunc("PATCH /v1/bots/{bid}", s.handlePatchBot)
	authed.HandleFunc("DELETE /v1/bots/{bid}", s.handleDeleteBot)
	authed.HandleFunc("GET /v1/bots/{bid}/progress", s.handleGetBotProgress)

	// Turns, Controls & Plane 2 SSE
	authed.HandleFunc("POST /v1/threads/{tid}/messages/{message_id}/reactions/toggle", s.handleToggleReaction)
	authed.HandleFunc("POST /v1/threads/{tid}/turns", s.handleCreateTurn)
	authed.HandleFunc("POST /v1/threads/{tid}/turns/{turn_id}/control", s.handleControlTurn)
	authed.HandleFunc("POST /v1/threads/{tid}/compact", s.handleCompactThread)
	authed.HandleFunc("POST /v1/threads/{tid}/commands", s.handleThreadCommand)
	authed.HandleFunc("GET /v1/threads/{tid}/snapshot", s.handleThreadSnapshot)
	authed.HandleFunc("GET /v1/threads/{tid}/events", s.handleThreadEventsSSE)

	// Unified Needs You Inbox
	authed.HandleFunc("GET /v1/inbox", s.handleListInbox)
	authed.HandleFunc("GET /v1/inbox/{item_id}", s.handleGetInbox)
	authed.HandleFunc("GET /v1/inbox/events", s.handleInboxEventsSSE)
	authed.HandleFunc("POST /v1/inbox/{item_id}/resolve", s.handleResolveInbox)

	// Dual Execution Plane & Worktrees
	authed.HandleFunc("GET /v1/workspaces", s.handleListWorkspaces)
	authed.HandleFunc("POST /v1/workspaces/local/pair", s.handlePairLocalWorkspace)
	authed.HandleFunc("POST /v1/sessions/{sid}/workspaces/cloud/wake", s.handleWakeCloudWorkspace)
	authed.HandleFunc("GET /v1/workspaces/{wid}/desktop/ws", s.handleDesktopWS)
	authed.HandleFunc("GET /v1/workspaces/{wid}/desktop/thumbnail", s.handleDesktopThumbnail)
	authed.HandleFunc("POST /v1/workspaces/{wid}/desktop/control", s.handleDesktopControl)
	authed.HandleFunc("GET /v1/workspaces/{wid}", s.handleGetWorkspace)
	authed.HandleFunc("GET /v1/workspaces/{wid}/fs/tree", s.handleWorkspaceFSTree)
	authed.HandleFunc("GET /v1/workspaces/{wid}/fs/read", s.handleWorkspaceFSRead)
	authed.HandleFunc("PUT /v1/workspaces/{wid}/fs/write", s.handleWorkspaceFSWrite)
	authed.HandleFunc("GET /v1/workspaces/{wid}/worktrees", s.handleListWorktrees)
	authed.HandleFunc("POST /v1/workspaces/{wid}/worktrees/{mid}/merge", s.handleMergeWorktree)
	authed.HandleFunc("POST /v1/workspaces/{wid}/worktrees/{mid}/discard", s.handleDiscardWorktree)
	authed.HandleFunc("POST /v1/git/connections/probe", s.handleProbeGitConnection)
	authed.HandleFunc("GET /v1/git/connections", s.handleGitConnections)
	authed.HandleFunc("POST /v1/git/connections", s.handleGitConnections)
	authed.HandleFunc("DELETE /v1/git/connections/{cid}", s.handleDeleteGitConnection)
	authed.HandleFunc("GET /v1/git/connections/{cid}/repos", s.handleListRemoteRepos)
	authed.HandleFunc("GET /v1/workspaces/{wid}/repos", s.handleListWorkspaceRepos)
	authed.HandleFunc("POST /v1/workspaces/{wid}/repo/clone", s.handleCloneWorkspaceRepo)
	authed.HandleFunc("PATCH /v1/workspaces/{wid}/repo/{rid}/active", s.handleSetActiveWorkspaceRepo)
	authed.HandleFunc("DELETE /v1/workspaces/{wid}/repo/{rid}", s.handleDeleteWorkspaceRepo)
	authed.HandleFunc("POST /v1/workspaces/{wid}/repo/push", s.handlePushWorkspaceRepo)
	authed.HandleFunc("POST /v1/workspaces/{wid}/repo/pr", s.handleCreateWorkspaceRepoPR)

	// Uploads, Artifacts, Skills, Snapshots, Models, MCP
	authed.HandleFunc("POST /v1/uploads/presign", s.handlePresignUpload)
	authed.HandleFunc("GET /v1/artifacts/{artifact_id}/download", s.handleDownloadArtifact)
	authed.HandleFunc("GET /v1/skills", s.handleListSkills)
	authed.HandleFunc("POST /v1/skills", s.handleCreateSkillV2)
	authed.HandleFunc("POST /v1/skills/publish", s.handlePublishSkill)
	authed.HandleFunc("GET /v1/skills/{sid}/revisions", s.handleListSkillRevisions)
	authed.HandleFunc("POST /v1/skills/{sid}/revert", s.handleRevertSkill)
	authed.HandleFunc("GET /v1/bots/{bid}/bundles", s.handleListBotBundles)
	authed.HandleFunc("PUT /v1/bots/{bid}/bundles/{bundle_id}", s.handlePutBotBundle)
	authed.HandleFunc("PUT /v1/bots/{bid}/skills/{sid}", s.handleUpsertBotSkillBinding)
	authed.HandleFunc("POST /v1/workspaces/{wid}/snapshots", s.handleCreateSnapshot)
	authed.HandleFunc("GET /v1/models", s.handleListModels)
	authed.HandleFunc("PATCH /v1/models/default", s.handleSetDefaultModel)
	authed.HandleFunc("PATCH /v1/models/{id}/default", s.handleSetDefaultModel)
	authed.HandleFunc("DELETE /v1/models", s.handleDeleteModel)
	authed.HandleFunc("DELETE /v1/models/{id}", s.handleDeleteModel)
	authed.HandleFunc("GET /v1/providers/presets", s.handleListProviderPresets)
	authed.HandleFunc("POST /v1/providers/probe", s.handleProbeProvider)
	authed.HandleFunc("GET /v1/providers", s.handleListProviders)
	authed.HandleFunc("POST /v1/providers", s.handleUpsertProvider)
	authed.HandleFunc("DELETE /v1/providers/{pid}", s.handleDeleteProvider)
	authed.HandleFunc("GET /v1/threads/{tid}/voice-calls", s.handleVoiceCalls)
	authed.HandleFunc("POST /v1/threads/{tid}/voice-calls", s.handleVoiceCalls)
	authed.HandleFunc("PATCH /v1/threads/{tid}/voice-calls/{cid}", s.handleVoiceCalls)
	authed.HandleFunc("GET /v1/audio/voices", s.handleAudioVoices)
	authed.HandleFunc("GET /v1/audio/realtime", s.handleRealtime)
	authed.HandleFunc("GET /v1/speech/capabilities", s.handleSpeechModels)
	authed.HandleFunc("GET /v1/speech/models", s.handleSpeechModels)
	authed.HandleFunc("POST /v1/speech/models/{id}/download", s.handleDownloadSpeechModel)
	authed.HandleFunc("PUT /v1/speech/models/{id}/activate", s.handleActivateSpeechModel)
	authed.HandleFunc("DELETE /v1/speech/models/{id}", s.handleDeleteSpeechModel)
	authed.HandleFunc("GET /v1/speech/providers", s.handleSpeechProviders)
	authed.HandleFunc("POST /v1/speech/providers", s.handleCreateSpeechProvider)
	authed.HandleFunc("POST /v1/speech/providers/test", s.handleTestSpeechProvider)
	authed.HandleFunc("POST /v1/speech/providers/{id}/test", s.handleTestSpeechProvider)
	authed.HandleFunc("PATCH /v1/speech/providers/{id}", s.handlePatchSpeechProvider)
	authed.HandleFunc("DELETE /v1/speech/providers/{id}", s.handleDeleteSpeechProvider)
	authed.HandleFunc("POST /v1/audio/transcriptions", s.handleAudioTranscriptions)
	authed.HandleFunc("POST /v1/audio/speech", s.handleAudioSpeech)
	authed.HandleFunc("GET /v1/workspaces/{wid}/mcp/status", s.handleWorkspaceMCPStatus)
	authed.HandleFunc("POST /v1/sessions/{sid}/mcps", s.handleBindSessionMCP)
	authed.HandleFunc("GET /v1/mcp/servers", s.handleListMCPServers)
	authed.HandleFunc("POST /v1/mcp/servers", s.handleUpsertMCPServer)
	authed.HandleFunc("PATCH /v1/mcp/servers/{sid}", s.handlePatchMCPServer)
	authed.HandleFunc("DELETE /v1/mcp/servers/{sid}", s.handleDeleteMCPServer)
	authed.HandleFunc("PUT /v1/bots/{bid}/mcp/{sid}", s.handleUpsertBotMCPBinding)
	authed.HandleFunc("PUT /v1/bots/{bid}/mcps/{mid}", s.handleUpsertBotMCPBinding)

	// Capability Market & Hot-Pluggable Packages
	authed.HandleFunc("GET /v1/market/presets", s.handleListMarketPresets)
	authed.HandleFunc("GET /v1/market/packages", s.handleListMarketPackages)
	authed.HandleFunc("POST /v1/market/install", s.handleInstallMarketPackage)
	authed.HandleFunc("POST /v1/market/upload", s.handleUploadMarketPackage)
	authed.HandleFunc("DELETE /v1/market/packages/{pkg_id}", s.handleDeleteMarketPackage)

	// Thread-owner self-rescue & Privileged Admin Reconcile for D5 UNKNOWN steps
	authed.HandleFunc("POST /v1/threads/{tid}/steps/{step_id}/reconcile", s.handleOwnerReconcile)
	authed.HandleFunc("POST /admin/threads/{tid}/steps/{step_id}/reconcile", s.handleAdminReconcile)

	// Ensure unknown /v1/* and /admin/* routes always return structured 404 JSON (never HTML fallback).
	authed.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", "route not found")
	})

	authHandler := s.authMiddleware(authed)
	root.Handle("/v1/", authHandler)
	root.Handle("/admin/", authHandler)

	if s.webDir != "" {
		root.Handle("/", s.spaHandler())
	}

	return traceMiddleware(s.corsMiddleware(root))
}

func (s *PublicServer) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type pinger interface {
	Ping(ctx context.Context) error
}

func (s *PublicServer) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if p, ok := s.repo.(pinger); ok && p != nil {
		if err := p.Ping(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "not_ready",
				"check":  "postgres",
				"error":  err.Error(),
			})
			return
		}
	}
	if p, ok := s.cache.(pinger); ok && p != nil {
		if err := p.Ping(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "not_ready",
				"check":  "redis",
				"error":  err.Error(),
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *PublicServer) handleTunnelConnect(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil {
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", "tunnel hub not configured")
		return
	}
	s.hub.ServeHTTPTunnel(w, r)
}

func (s *PublicServer) handleTunnelPoll(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil {
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", "tunnel hub not configured")
		return
	}
	s.hub.ServeHTTPPoll(w, r)
}

func (s *PublicServer) handleTunnelReply(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil {
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", "tunnel hub not configured")
		return
	}
	s.hub.ServeHTTPReply(w, r)
}

// --- Middleware & Helpers ---

func traceMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceID := strings.TrimSpace(r.Header.Get("X-Trace-Id"))
		if traceID == "" {
			traceID = generateTraceID()
		}
		w.Header().Set("X-Trace-Id", traceID)
		ctx := context.WithValue(r.Context(), ctxKeyTraceID, traceID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func traceIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(ctxKeyTraceID).(string); ok && v != "" {
		return v
	}
	return generateTraceID()
}

func generateTraceID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func sanitizeExactOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.User != nil || !isSafeOriginHost(u.Host) {
		return "", false
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return scheme + "://" + u.Host, true
}

func (s *PublicServer) isAllowedCORSOrigin(origin string) bool {
	if len(s.corsAllowedOrigins) == 0 || origin == "" {
		return false
	}
	return s.corsAllowedOrigins[origin]
}

func (s *PublicServer) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(s.corsAllowedOrigins) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Add("Vary", "Origin")
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		allowed := origin != "" && s.isAllowedCORSOrigin(origin)
		if allowed {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Expose-Headers", "X-Trace-Id, Content-Disposition")
		}
		if r.Method == http.MethodOptions {
			w.Header().Add("Vary", "Access-Control-Request-Method")
			w.Header().Add("Vary", "Access-Control-Request-Headers")
			if !allowed {
				writeError(w, r, http.StatusForbidden, "FORBIDDEN", "origin not allowed")
				return
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Last-Event-ID, X-Trace-Id")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isReservedNonSPAPath(p string) bool {
	return p == "/v1" || strings.HasPrefix(p, "/v1/") ||
		p == "/admin" || strings.HasPrefix(p, "/admin/") ||
		p == "/healthz" || p == "/readyz" ||
		p == "/install.sh" || p == "/install.ps1" ||
		p == "/downloads" || strings.HasPrefix(p, "/downloads/")
}

func hasDotDotSegment(p string) bool {
	if p == "" {
		return false
	}
	if unesc, err := url.PathUnescape(p); err == nil {
		p = unesc
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func openSafeFileInDir(baseDir, candidate string) (*os.File, os.FileInfo, bool) {
	cleanBase := filepath.Clean(baseDir)
	cleanCand := filepath.Clean(candidate)
	rel, err := filepath.Rel(cleanBase, cleanCand)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, nil, false
	}
	resolved, err := filepath.EvalSymlinks(cleanCand)
	if err != nil {
		return nil, nil, false
	}
	relResolved, err := filepath.Rel(cleanBase, resolved)
	if err != nil || relResolved == "." || relResolved == ".." || strings.HasPrefix(relResolved, ".."+string(filepath.Separator)) {
		return nil, nil, false
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		return nil, nil, false
	}
	f, err := os.Open(resolved)
	if err != nil {
		return nil, nil, false
	}
	return f, info, true
}

func acceptsGzip(h http.Header) bool {
	for _, line := range h.Values("Accept-Encoding") {
		for _, item := range strings.Split(line, ",") {
			coding, param, weighted := strings.Cut(item, ";")
			if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
				continue
			}
			if !weighted {
				return true
			}
			key, value, _ := strings.Cut(param, "=")
			q, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			return strings.EqualFold(strings.TrimSpace(key), "q") && err == nil && q > 0 && q <= 1
		}
	}
	return false
}

type spaGzipWriter struct {
	http.ResponseWriter
	z    *gzip.Writer
	head bool
}

func (w *spaGzipWriter) WriteHeader(status int) {
	if status == http.StatusOK {
		w.Header().Del("Content-Length")
		w.Header().Del("Accept-Ranges")
		w.Header().Set("Content-Encoding", "gzip")
		if !w.head {
			w.z, _ = gzip.NewWriterLevel(w.ResponseWriter, gzip.BestSpeed)
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *spaGzipWriter) Write(p []byte) (int, error) {
	if w.z != nil {
		return w.z.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func serveSPAFile(w http.ResponseWriter, r *http.Request, name string, info os.FileInfo, f *os.File) {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".js", ".mjs", ".css", ".html", ".svg", ".json", ".txt", ".map":
		if info.Size() >= 512 {
			w.Header().Add("Vary", "Accept-Encoding")
			if r.Header.Get("Range") == "" && acceptsGzip(r.Header) {
				gz := &spaGzipWriter{ResponseWriter: w, head: r.Method == http.MethodHead}
				http.ServeContent(gz, r, name, info.ModTime(), f)
				if gz.z != nil {
					_ = gz.z.Close()
				}
				return
			}
		}
	}
	http.ServeContent(w, r, name, info.ModTime(), f)
}

func (s *PublicServer) spaHandler() http.Handler {
	baseDir := s.webDir
	if resolved, err := filepath.EvalSymlinks(baseDir); err == nil {
		baseDir = resolved
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawPath := r.URL.Path
		if isReservedNonSPAPath(rawPath) {
			writeError(w, r, http.StatusNotFound, "NOT_FOUND", "route not found")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
			return
		}
		if strings.ContainsAny(rawPath, "\\\x00") || strings.ContainsAny(r.URL.RawPath, "\\\x00") ||
			hasDotDotSegment(rawPath) || hasDotDotSegment(r.URL.RawPath) {
			writeError(w, r, http.StatusNotFound, "NOT_FOUND", "not found")
			return
		}
		cleanURLPath := path.Clean("/" + rawPath)
		if isReservedNonSPAPath(cleanURLPath) {
			writeError(w, r, http.StatusNotFound, "NOT_FOUND", "route not found")
			return
		}

		serveIndex := func() {
			indexPath := filepath.Join(baseDir, "index.html")
			f, info, ok := openSafeFileInDir(baseDir, indexPath)
			if !ok {
				writeError(w, r, http.StatusNotFound, "NOT_FOUND", "SPA index.html not found")
				return
			}
			defer f.Close()
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
			w.Header().Set("Content-Security-Policy", spaIndexCSP)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			serveSPAFile(w, r, "index.html", info, f)
		}

		if cleanURLPath == "/" || cleanURLPath == "/index.html" {
			serveIndex()
			return
		}

		rel := strings.TrimPrefix(cleanURLPath, "/")
		candidate := filepath.Join(baseDir, filepath.FromSlash(rel))
		if f, info, ok := openSafeFileInDir(baseDir, candidate); ok {
			defer f.Close()
			w.Header().Set("X-Content-Type-Options", "nosniff")
			if strings.HasPrefix(cleanURLPath, "/assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else if strings.HasSuffix(strings.ToLower(info.Name()), ".html") {
				w.Header().Set("Cache-Control", "no-cache")
				w.Header().Set("X-Frame-Options", "DENY")
				w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
				w.Header().Set("Content-Security-Policy", spaIndexCSP)
			} else {
				w.Header().Set("Cache-Control", "public, max-age=3600")
			}
			serveSPAFile(w, r, info.Name(), info, f)
			return
		}

		if strings.HasPrefix(cleanURLPath, "/assets/") {
			writeError(w, r, http.StatusNotFound, "NOT_FOUND", "asset not found")
			return
		}
		serveIndex()
	})
}

func isSafeHTTPMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

func extractOriginFromReferer(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" || u.User != nil {
		return "", false
	}
	return scheme + "://" + u.Host, true
}

func (s *PublicServer) isAllowedOriginForRequest(r *http.Request, origin string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(origin), "/")
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return false
	}
	if strings.EqualFold(trimmed, requestOrigin(r)) {
		return true
	}
	return s.isAllowedCORSOrigin(trimmed)
}

func (s *PublicServer) validateCookieCSRF(r *http.Request) bool {
	secFetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	originHeader := strings.TrimSpace(r.Header.Get("Origin"))
	refererHeader := strings.TrimSpace(r.Header.Get("Referer"))

	if originHeader == "" && secFetchSite == "" {
		return false
	}
	if secFetchSite != "" && secFetchSite != "same-origin" && secFetchSite != "none" {
		return false
	}
	if originHeader != "" {
		return s.isAllowedOriginForRequest(r, originHeader)
	}
	if refererHeader != "" {
		refOrigin, ok := extractOriginFromReferer(refererHeader)
		if !ok {
			return false
		}
		return s.isAllowedOriginForRequest(r, refOrigin)
	}
	return true
}

func (s *PublicServer) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.auth == nil {
			writeError(w, r, http.StatusInternalServerError, "INVALID", "auth provider not configured")
			return
		}
		authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
		if authHeader == "" && (r.URL.Path == realtimePath || strings.HasPrefix(r.URL.Path, "/v1/workspaces/") && strings.HasSuffix(r.URL.Path, "/desktop/ws")) {
			authHeader = realtimeBearer(r)
		}
		viaCookie := false
		if authHeader != "" {
			if !strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
				writeError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Authorization header must use Bearer scheme")
				return
			}
		} else {
			c, err := r.Cookie(sessionCookieName)
			if err != nil || strings.TrimSpace(c.Value) == "" {
				writeError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "missing Authorization header")
				return
			}
			authHeader = "Bearer " + strings.TrimSpace(c.Value)
			viaCookie = true
		}
		p, err := s.auth.Authenticate(r.Context(), authHeader)
		if err != nil {
			if errors.Is(err, seams.ErrForbidden) {
				writeError(w, r, http.StatusForbidden, "FORBIDDEN", "forbidden credential")
				return
			}
			writeError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid or expired token")
			return
		}
		if viaCookie && !isSafeHTTPMethod(r.Method) && !s.validateCookieCSRF(r) {
			writeError(w, r, http.StatusForbidden, "FORBIDDEN", "CSRF check failed for cookie-authenticated request")
			return
		}
		ctx := context.WithValue(r.Context(), ctxKeyPrincipal, p)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func principalFromContext(ctx context.Context) (seams.Principal, bool) {
	p, ok := ctx.Value(ctxKeyPrincipal).(seams.Principal)
	return p, ok
}

func (s *PublicServer) requireHumanOrigin(p seams.Principal) error {
	if s.auth != nil {
		return s.auth.RequireHumanOrigin(p)
	}
	if p.Origin == seams.OriginHuman {
		return nil
	}
	return seams.ErrForbidden
}

func requireAdminPrincipal(p seams.Principal) error {
	if p.Origin == seams.OriginHuman && p.Role == "admin" {
		return nil
	}
	return seams.ErrForbidden
}

func decodeStrictJSON(r *http.Request, dst any, allowEmpty bool) error {
	if r.Body == nil {
		if allowEmpty {
			return nil
		}
		return errors.New("request body is required")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, defaultMaxRequestBodyBytes+1))
	if err != nil {
		return fmt.Errorf("read body: %w", err)
	}
	if len(raw) > defaultMaxRequestBodyBytes {
		return errors.New("request body too large")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if allowEmpty {
			return nil
		}
		return errors.New("request body is empty")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	// Ensure no trailing JSON tokens exist.
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("unexpected trailing data after JSON body")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeRawJSON(w http.ResponseWriter, status int, raw []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	writeJSON(w, status, APIError{
		Code:    code,
		Message: msg,
		TraceID: traceIDFromContext(r.Context()),
	})
}

func mapError(w http.ResponseWriter, r *http.Request, err error) {
	if err == nil {
		return
	}
	switch {
	case isInvalid(err):
		writeError(w, r, 400, "INVALID", err.Error())
	case errors.Is(err, seams.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, seams.ErrConflict):
		writeError(w, r, http.StatusConflict, "CONFLICT", err.Error())
	case errors.Is(err, seams.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", err.Error())
	case errors.Is(err, seams.ErrQuotaExceeded):
		writeError(w, r, http.StatusTooManyRequests, "QUOTA_EXCEEDED", err.Error())
	case errors.Is(err, seams.ErrWorkspaceOffline):
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", err.Error())
	case errors.Is(err, seams.ErrFenced):
		writeError(w, r, http.StatusConflict, "CONFLICT", err.Error())
	default:
		writeError(w, r, http.StatusInternalServerError, "INTERNAL", err.Error())
	}
}

func mapDaemonResultError(w http.ResponseWriter, r *http.Request, res *seams.DaemonResult) bool {
	if res == nil || res.ErrorCode == "" {
		return false
	}
	switch res.ErrorCode {
	case "ENOENT", "NOT_FOUND":
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", res.ErrorMessage)
	case "ETAG_CONFLICT", "CONFLICT":
		writeError(w, r, http.StatusConflict, "CONFLICT", res.ErrorMessage)
	case "WORKSPACE_OFFLINE":
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", res.ErrorMessage)
	case "LOCAL_UNSUPPORTED":
		writeError(w, r, http.StatusBadRequest, "LOCAL_UNSUPPORTED", res.ErrorMessage)
	case "INVALID_ARG", "PATH_ESCAPE", "NOT_GIT_REPO":
		writeError(w, r, http.StatusBadRequest, "INVALID", res.ErrorMessage)
	case "EACCES", "FORBIDDEN":
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", res.ErrorMessage)
	default:
		writeError(w, r, http.StatusBadGateway, res.ErrorCode, res.ErrorMessage)
	}
	return true
}

func newID(prefix string) string {
	id, err := uuid.NewV7()
	if err != nil {
		id = uuid.New()
	}
	return prefix + "_" + strings.ReplaceAll(id.String(), "-", "")[:16]
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func threadOwnerRouteKey(threadID string) string {
	return "rt:thread:owner:" + threadID
}

func (s *PublicServer) getAuthorizedThread(ctx context.Context, p seams.Principal, threadID string) (*seams.Thread, error) {
	th, err := s.repo.GetThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	if p.Origin == seams.OriginHuman && p.Role == "admin" {
		return th, nil
	}
	if th.UserID != p.UserID {
		return nil, seams.ErrNotFound
	}
	return th, nil
}

// wakeThread marks a thread ready in PG and publishes a directed CtrlEnvelope to the
// current owner Brain node if rt:thread:owner:{tid} is set in Redis.
func (s *PublicServer) wakeThread(ctx context.Context, userID, sessionID, threadID, turnID, ctrlType string, activeSerial int64, traceID string) {
	if threadID == "" {
		return
	}
	if s.repo != nil {
		_ = s.repo.MarkThreadReady(ctx, threadID, time.Now().UTC())
	}
	s.publishBrainCtrl(ctx, userID, sessionID, threadID, turnID, ctrlType, activeSerial, traceID)
}

func (s *PublicServer) publishBrainCtrl(ctx context.Context, userID, sessionID, threadID, turnID, ctrlType string, activeSerial int64, traceID string) {
	if s.cache == nil || threadID == "" {
		return
	}
	ownerNode, err := s.cache.GetRoute(ctx, threadOwnerRouteKey(threadID))
	if err != nil || strings.TrimSpace(ownerNode) == "" {
		return
	}
	env := seams.CtrlEnvelope{
		EventID:      newID("evt"),
		Type:         ctrlType,
		UserID:       userID,
		SessionID:    sessionID,
		ThreadID:     threadID,
		TurnID:       turnID,
		ActiveSerial: activeSerial,
		TraceID:      traceID,
		OccurredAt:   time.Now().UTC(),
	}
	_ = s.cache.PublishBrainCtrl(ctx, ownerNode, env)
}

// cancelThreadWorkspaces broadcasts Priority-0 Cancel to every workspace associated with
// a session/thread, ignoring offline workspaces.
func (s *PublicServer) cancelThreadWorkspaces(ctx context.Context, userID, sessionID, threadID string, extraWorkspaceIDs ...string) {
	if s.execHost == nil {
		return
	}
	seen := make(map[string]struct{})
	add := func(wid string) {
		if wid != "" {
			seen[wid] = struct{}{}
		}
	}
	for _, wid := range extraWorkspaceIDs {
		add(wid)
	}
	if s.repo != nil && sessionID != "" {
		if sess, err := s.repo.GetSession(ctx, userID, sessionID); err == nil {
			add(sess.DefaultWorkspaceID)
			add(sess.CloudWorkspaceID)
		}
	}
	for wid := range seen {
		cancelCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_ = s.execHost.Cancel(cancelCtx, wid, threadID, "")
		cancel()
	}
}

func (s *PublicServer) appendSessionFeed(ctx context.Context, userID, sessionID, kind string, payload any) {
	if s.repo == nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = []byte(`{}`)
	}
	if sessionID != "" {
		_, _ = s.repo.AppendSessionFeed(ctx, userID, sessionID, kind, raw)
	}
	if userID != "" {
		_, _ = s.repo.AppendUserFeed(ctx, userID, kind, raw)
		s.publishWake(ctx, seams.WakeFeedChannel(userID))
	}
}

func sanitizeFilename(name string) (string, error) {
	name = strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))
	if name == "" {
		return "", errors.New("filename is required")
	}
	base := path.Base(name)
	if base == "" || base == "." || base == ".." || base == "/" || strings.ContainsAny(base, "\x00/") {
		return "", errors.New("invalid filename")
	}
	return base, nil
}

// --- Tunnel Hub Callbacks ---

// TunnelCallbacks returns the tunnel.Callbacks bridging ws-daemon events into Control Plane state.
func (s *PublicServer) TunnelCallbacks() tunnel.Callbacks {
	return tunnel.Callbacks{
		OnHello:      s.onDaemonHello,
		OnDisconnect: s.onDaemonDisconnect,
		OnOutput:     s.onDaemonOutput,
		OnMcpCatalog: s.onDaemonMcpCatalog,
		OnFsChanged:  s.onDaemonFsChanged,
		OnUploadReq:  s.onDaemonUploadReq,
	}
}

func (s *PublicServer) recordConnectedWorkspace(ws tunnel.ConnectedWorkspace) {
	s.mu.Lock()
	s.connectedWS[ws.WorkspaceID] = ws
	s.mu.Unlock()
}

func (s *PublicServer) getTrackedWorkspace(workspaceID string) (tunnel.ConnectedWorkspace, bool) {
	s.mu.RLock()
	ws, ok := s.connectedWS[workspaceID]
	s.mu.RUnlock()
	return ws, ok
}

func (s *PublicServer) setMcpCatalog(workspaceID string, evt *handsv1.McpCatalogEvt) json.RawMessage {
	servers := publicCatalogServers(evt.ServersJSON)
	s.mu.Lock()
	s.mcpCatalogs[workspaceID] = mcpCatalogState{
		ConfigSHA256: evt.ConfigSHA256,
		Servers:      servers,
		NeedsTrust:   evt.NeedsTrust,
		UpdatedAt:    time.Now().UTC(),
	}
	s.mu.Unlock()
	return servers
}

func (s *PublicServer) markMcpCatalogTrusted(workspaceID, configSHA string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.mcpCatalogs[workspaceID]
	if ok && (configSHA == "" || st.ConfigSHA256 == configSHA) {
		st.NeedsTrust = false
		st.UpdatedAt = time.Now().UTC()
		s.mcpCatalogs[workspaceID] = st
	}
}

func (s *PublicServer) getMcpCatalog(workspaceID string) (mcpCatalogState, bool) {
	s.mu.RLock()
	st, ok := s.mcpCatalogs[workspaceID]
	s.mu.RUnlock()
	return st, ok
}

func (s *PublicServer) onDaemonHello(ws tunnel.ConnectedWorkspace) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	s.recordConnectedWorkspace(ws)
	if s.repo != nil {
		_ = s.repo.UpdateWorkspaceStatus(ctx, ws.WorkspaceID, "RUNNING")
		if ws.SessionID != "" {
			s.appendSessionFeed(ctx, ws.UserID, ws.SessionID, "workspace.status", map[string]any{
				"workspace_id": ws.WorkspaceID,
				"status":       "RUNNING",
				"mode":         ws.Mode,
				"os_arch":      ws.OSArch,
				"root_hint":    ws.RootHint,
			})
		}
	}

	if ws.Mode == "CLOUD" && ws.UserID != "" && hasWorkspaceCap(ws.Caps, "workspace_pkg") {
		svc := s.marketService()
		go func(userID, wsID string) {
			syncCtx, syncCancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer syncCancel()
			svc.SyncWorkspaceOnHello(syncCtx, userID, wsID)
		}(ws.UserID, ws.WorkspaceID)
	}
}

func (s *PublicServer) onDaemonDisconnect(workspaceID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ws, tracked := s.getTrackedWorkspace(workspaceID)
	s.mu.Lock()
	delete(s.connectedWS, workspaceID)
	s.mu.Unlock()

	if s.repo == nil {
		return
	}
	isLocal := !tracked || ws.Mode == "" || strings.EqualFold(ws.Mode, "LOCAL")
	if isLocal {
		_ = s.repo.UpdateWorkspaceStatus(ctx, workspaceID, "OFFLINE")
		if tracked && ws.SessionID != "" {
			s.appendSessionFeed(ctx, ws.UserID, ws.SessionID, "workspace.status", map[string]any{
				"workspace_id": workspaceID,
				"status":       "OFFLINE",
				"mode":         ws.Mode,
			})
		}
	}
}

func (s *PublicServer) onDaemonOutput(workspaceID string, evt *handsv1.OutputEvent) {
	if evt == nil || s.cache == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	payload, err := json.Marshal(map[string]any{
		"kind":         "exec.output.delta",
		"workspace_id": workspaceID,
		"step_id":      evt.StepID,
		"terminal_id":  evt.TerminalID,
		"stream":       evt.Stream,
		"abs_offset":   evt.AbsOffset,
		"chunk":        string(evt.Chunk),
		"eof":          evt.EOF,
	})
	if err != nil {
		return
	}
	if s.repo != nil && evt.StepID != "" {
		if st, err := s.repo.GetToolStep(ctx, evt.StepID); err == nil && st.ThreadID != "" {
			_, _ = s.cache.AppendDeltaStream(ctx, st.ThreadID, payload)
			return
		}
	}
	if ws, ok := s.getTrackedWorkspace(workspaceID); ok && ws.SessionID != "" && s.repo != nil {
		if threads, err := s.repo.ListThreadsBySession(ctx, ws.SessionID); err == nil {
			for _, th := range threads {
				if th.LifecycleStatus == "ACTIVE" {
					_, _ = s.cache.AppendDeltaStream(ctx, th.ThreadID, payload)
				}
			}
		}
	}
}

type daemonCatalogToolEntry struct {
	Name        string          `json:"name"`
	Server      string          `json:"server,omitempty"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type daemonDiscoveredTool struct {
	Server      string          `json:"server,omitempty"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Annotations json.RawMessage `json:"annotations,omitempty"`
	Error       string          `json:"error,omitempty"`
}

// parseDaemonMcpServersJSON converts ws-daemon's McpCatalogEvt.ServersJSON map
// into flat []daemonCatalogToolEntry matching core.loadDynamicToolCatalog plus
// per-server discovered tools for mcp_tool_cache sync.
func parseDaemonMcpServersJSON(raw []byte) ([]daemonCatalogToolEntry, map[string][]daemonDiscoveredTool) {
	if len(raw) == 0 || !json.Valid(raw) {
		return nil, nil
	}
	var serverMap map[string]struct {
		Tools []daemonDiscoveredTool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &serverMap); err == nil && serverMap != nil {
		names := make([]string, 0, len(serverMap))
		for name := range serverMap {
			names = append(names, name)
		}
		sort.Strings(names)
		entries := make([]daemonCatalogToolEntry, 0)
		byServer := make(map[string][]daemonDiscoveredTool, len(names))
		for _, srvName := range names {
			srv := serverMap[srvName]
			for _, t := range srv.Tools {
				if strings.TrimSpace(t.Name) == "" || strings.TrimSpace(t.Error) != "" {
					continue
				}
				schema := t.InputSchema
				if len(bytes.TrimSpace(schema)) == 0 {
					schema = t.Parameters
				}
				if len(bytes.TrimSpace(schema)) == 0 {
					schema = json.RawMessage(`{"type":"object"}`)
				}
				fullName := t.Name
				if !strings.HasPrefix(fullName, "mcp.") {
					fullName = "mcp." + srvName + "." + t.Name
				}
				entries = append(entries, daemonCatalogToolEntry{
					Name:        fullName,
					Server:      srvName,
					Description: t.Description,
					Parameters:  schema,
				})
				byServer[srvName] = append(byServer[srvName], t)
			}
		}
		return entries, byServer
	}

	// Defensive fallback if an older daemon sends a flat array of tools directly.
	var flat []daemonCatalogToolEntry
	if err := json.Unmarshal(raw, &flat); err == nil && len(flat) > 0 {
		return flat, nil
	}
	return nil, nil
}

func (s *PublicServer) onDaemonMcpCatalog(workspaceID string, evt *handsv1.McpCatalogEvt) {
	if evt == nil {
		return
	}
	servers := s.setMcpCatalog(workspaceID, evt)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ws, tracked := s.getTrackedWorkspace(workspaceID)

	// Multi-replica sync: when trusted, convert ServersJSON into []dynamicToolEntry,
	// persist to Redis keyed by workspaceID (so LOCAL/CLOUD never clobber each other),
	// and sync mcp_tool_cache for matching registered mcp_servers rows.
	if !evt.NeedsTrust && len(evt.ServersJSON) > 0 {
		entries, byServer := parseDaemonMcpServersJSON(evt.ServersJSON)
		if s.cacheExt != nil && len(entries) > 0 {
			if raw, err := json.Marshal(entries); err == nil {
				_ = s.cacheExt.SetToolCatalog(ctx, workspaceID, raw, 0)
			}
		}
		if s.repo != nil && tracked && ws.UserID != "" && len(byServer) > 0 {
			now := time.Now().UTC()
			for srvName, tools := range byServer {
				srv, err := s.repo.GetMCPServer(ctx, ws.UserID, srvName)
				if err != nil || srv == nil {
					continue
				}
				cacheRows := make([]seams.MCPToolCacheEntry, 0, len(tools))
				for _, t := range tools {
					schema := t.InputSchema
					if len(bytes.TrimSpace(schema)) == 0 {
						schema = json.RawMessage(`{"type":"object"}`)
					}
					cacheRows = append(cacheRows, seams.MCPToolCacheEntry{
						ServerID:        srv.ServerID,
						ToolName:        t.Name,
						Description:     t.Description,
						InputSchemaJSON: schema,
						AnnotationsJSON: t.Annotations,
						FetchedAt:       now,
					})
				}
				_ = s.repo.ReplaceMCPToolCache(ctx, ws.UserID, srv.ServerID, cacheRows)
			}
		}
	}

	if !evt.NeedsTrust || s.repo == nil {
		return
	}
	if !tracked || ws.UserID == "" || ws.SessionID == "" {
		return
	}
	var threadID, botID string
	if bots, err := s.repo.ListBots(ctx, ws.UserID, ws.SessionID); err == nil {
		for _, b := range bots {
			if b.IsPrimary {
				threadID = b.ThreadID
				botID = b.BotID
				break
			}
		}
		if threadID == "" && len(bots) > 0 {
			threadID = bots[0].ThreadID
			botID = bots[0].BotID
		}
	}
	payloadBytes, _ := json.Marshal(mcpTrustPayload{
		WorkspaceID: workspaceID, ConfigSHA256: evt.ConfigSHA256, Servers: servers,
	})
	item, err := s.repo.OpenUserInboxItem(ctx, seams.UserInboxItem{
		ItemID:      newID("inb"),
		UserID:      ws.UserID,
		SessionID:   ws.SessionID,
		ThreadID:    threadID,
		BotID:       botID,
		Kind:        "MCP_TRUST",
		Priority:    80,
		DedupKey:    fmt.Sprintf("mcp_trust:%s:%s", workspaceID, evt.ConfigSHA256),
		Title:       fmt.Sprintf("Trust workspace .mcp.json (%s)", workspaceID),
		PayloadJSON: payloadBytes,
		LineageJSON: json.RawMessage(`{}`),
		Status:      "OPEN",
		CreatedAt:   time.Now().UTC(),
	})
	if err == nil && item != nil {
		s.publishWake(ctx, seams.WakeInboxChannel(ws.UserID))
		s.appendSessionFeed(ctx, ws.UserID, ws.SessionID, "inbox.opened", item.DisplayFields())
	}
}

func (s *PublicServer) onDaemonFsChanged(workspaceID string, evt *handsv1.FsChangedEvt) {
	if evt == nil || s.cache == nil || s.repo == nil {
		return
	}
	ws, ok := s.getTrackedWorkspace(workspaceID)
	if !ok || ws.SessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	payload, err := json.Marshal(map[string]any{
		"kind":         "workspace.fs.changed",
		"workspace_id": workspaceID,
		"paths":        evt.RelPaths,
		"unix_ms":      evt.UnixMs,
	})
	if err != nil {
		return
	}
	threads, err := s.repo.ListThreadsBySession(ctx, ws.SessionID)
	if err != nil {
		return
	}
	for _, th := range threads {
		if th.LifecycleStatus == "ACTIVE" {
			_, _ = s.cache.AppendDeltaStream(ctx, th.ThreadID, payload)
		}
	}
}

func (s *PublicServer) onDaemonUploadReq(workspaceID string, req *handsv1.RequestUploadGrant) {
	if req == nil || s.artifacts == nil || s.execHost == nil {
		return
	}
	ws, ok := s.getTrackedWorkspace(workspaceID)
	if !ok || ws.UserID == "" {
		return
	}
	cleanName, err := sanitizeFilename(req.Filename)
	if err != nil {
		cleanName = "upload.bin"
	}
	maxBytes := req.SizeBytes
	if maxBytes <= 0 {
		maxBytes = defaultUploadMaxBytes
	}
	artifactID := newID("art")
	ossKey := fmt.Sprintf("users/%s/uploads/%s/%s", ws.UserID, artifactID, cleanName)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		putURL, err := s.artifacts.PresignPut(ctx, ws.UserID, ossKey, maxBytes, defaultPresignTTL)
		if err != nil {
			return
		}
		artKind := "UPLOAD"
		localRel := req.Filename
		if req.StepID != "" && strings.HasSuffix(cleanName, ".log") {
			artKind = "SPILL_LOG"
			localRel = "" // memory spill grant -> wake waiting exec goroutine
		}
		if s.repo != nil {
			exp := time.Now().UTC().Add(24 * time.Hour)
			_ = s.repo.CreateArtifact(ctx, seams.Artifact{
				ArtifactID:  artifactID,
				UserID:      ws.UserID,
				WorkspaceID: workspaceID,
				SessionID:   ws.SessionID,
				Kind:        artKind,
				Filename:    cleanName,
				MimeType:    req.MimeType,
				SizeBytes:   req.SizeBytes,
				ContentSHA:  req.ContentSHA,
				OSSKey:      ossKey,
				ExpiresAt:   &exp,
				CreatedAt:   time.Now().UTC(),
			})
		}
		_, _ = s.execHost.Call(ctx, workspaceID, &handsv1.HostFrame{
			StepID:      req.StepID,
			Priority:    handsv1.PriorityControl,
			WorkspaceID: workspaceID,
			UploadGrant: &handsv1.UploadGrant{
				ArtifactID:   artifactID,
				PresignedURL: putURL,
				Method:       http.MethodPut,
				LocalRelPath: localRel,
				MaxBytes:     maxBytes,
			},
		})
	}()
}
