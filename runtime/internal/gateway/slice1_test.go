package gateway_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/gateway"
	"github.com/king-ly01/lyon-core/internal/market"
	"github.com/king-ly01/lyon-core/internal/plugins/mcpclient"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestSlice1_SessionPreviewAndOwnerReconcileAndMarketErrors(t *testing.T) {
	e := newTestEnv(t)
	ctx := t.Context()

	// 1. Capabilities advertises market_source_url: true
	resp, raw := doJSON(t, "GET", e.pubURL+"/v1/capabilities", e.humanToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("capabilities: %d %s", resp.StatusCode, raw)
	}
	var caps struct {
		Features map[string]bool `json:"features"`
	}
	if err := json.Unmarshal(raw, &caps); err != nil {
		t.Fatalf("decode capabilities: %v", err)
	}
	if !caps.Features["market_source_url"] {
		t.Fatalf("expected features.market_source_url=true, got %+v", caps.Features)
	}

	// 2. Create session & verify GET /v1/sessions populates opening preview
	resp, raw = doJSON(t, "POST", e.pubURL+"/v1/sessions", e.humanToken, map[string]any{
		"request_id":     uuid.Must(uuid.NewV7()).String(),
		"execution_kind": "NONE",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session: %d %s", resp.StatusCode, raw)
	}
	var created struct {
		SessionID string `json:"session_id"`
		ThreadID  string `json:"thread_id"`
		BotID     string `json:"bot_id"`
	}
	_ = json.Unmarshal(raw, &created)

	// Before any user message, preview is empty / omitted
	resp, raw = doJSON(t, "GET", e.pubURL+"/v1/sessions", e.humanToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list sessions before msg: %d %s", resp.StatusCode, raw)
	}
	var listBefore struct {
		Sessions []seams.Session `json:"sessions"`
	}
	_ = json.Unmarshal(raw, &listBefore)
	if len(listBefore.Sessions) != 1 || listBefore.Sessions[0].Preview != "" {
		t.Fatalf("expected empty preview before message, got %+v", listBefore.Sessions)
	}

	// Append opening user_message with provenance header -> preview populated cleanly
	if _, err := e.repo.AppendThreadEvent(ctx, nil, seams.ThreadEvent{
		UserID:   "u_alice",
		ThreadID: created.ThreadID,
		Kind:     "user_message",
		Status:   "COMMITTED",
		Payload:  json.RawMessage(`{"content":"[From human:u_alice · submit · HUMAN_ORIGIN]\nInvestigate   checkout\nlatency"}`),
	}); err != nil {
		t.Fatalf("AppendThreadEvent: %v", err)
	}
	resp, raw = doJSON(t, "GET", e.pubURL+"/v1/sessions", e.humanToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list sessions after msg: %d %s", resp.StatusCode, raw)
	}
	var listAfter struct {
		Sessions []seams.Session `json:"sessions"`
	}
	_ = json.Unmarshal(raw, &listAfter)
	if len(listAfter.Sessions) != 1 || listAfter.Sessions[0].Preview != "Investigate checkout latency" {
		t.Fatalf("expected preview 'Investigate checkout latency', got %+v", listAfter.Sessions)
	}

	// 3. Owner Self-Rescue Route POST /v1/threads/{tid}/steps/{step_id}/reconcile
	if err := e.repo.CreateTurn(ctx, nil, seams.Turn{
		TurnID: "trn_unk_1", UserID: "u_alice", ThreadID: created.ThreadID, Status: "WAITING", Revision: 1, Serial: 1,
	}); err != nil {
		t.Fatalf("CreateTurn: %v", err)
	}
	if err := e.repo.CreateToolStep(ctx, nil, seams.ToolStep{
		StepID: "st_unk_1", UserID: "u_alice", ThreadID: created.ThreadID, TurnID: "trn_unk_1", RunID: "run_1",
		ToolName: "fs_write", Idempotent: false, Status: "UNKNOWN",
	}); err != nil {
		t.Fatalf("CreateToolStep: %v", err)
	}
	_ = e.repo.SetThreadBlockedUnknown(ctx, created.ThreadID, true)
	if _, err := e.repo.OpenUserInboxItem(ctx, seams.UserInboxItem{
		ItemID: "inb_unk_1", UserID: "u_alice", SessionID: created.SessionID, ThreadID: created.ThreadID,
		Kind: "UNKNOWN_RECONCILE", DedupKey: "unknown_reconcile:st_unk_1", Status: "OPEN",
	}); err != nil {
		t.Fatalf("OpenUserInboxItem: %v", err)
	}

	recPath := e.pubURL + "/v1/threads/" + created.ThreadID + "/steps/st_unk_1/reconcile"

	// 3a. BOT_ORIGIN gets 403
	resp, raw = doJSON(t, "POST", recPath, e.botToken, map[string]any{
		"request_id": uuid.Must(uuid.NewV7()).String(),
		"decision":   "MARK_FAILED",
		"reason":     "bot attempt",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for BOT_ORIGIN owner reconcile, got %d: %s", resp.StatusCode, raw)
	}

	// 3b. Non-owner human (u_bob) gets 403
	bobTok, err := e.auth.IssueHumanToken("u_bob", "user", time.Hour)
	if err != nil {
		t.Fatalf("issue bob token: %v", err)
	}
	resp, raw = doJSON(t, "POST", recPath, bobTok, map[string]any{
		"request_id": uuid.Must(uuid.NewV7()).String(),
		"decision":   "MARK_FAILED",
		"reason":     "bob attempt",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner human reconcile, got %d: %s", resp.StatusCode, raw)
	}

	// 3c. Generic /v1/inbox/{id}/resolve still rejects UNKNOWN_RECONCILE with 400
	resp, raw = doJSON(t, "POST", e.pubURL+"/v1/inbox/inb_unk_1/resolve", e.humanToken, map[string]any{
		"request_id": uuid.Must(uuid.NewV7()).String(),
		"decision":   "CONFIRM",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on generic inbox resolve for UNKNOWN_RECONCILE, got %d: %s", resp.StatusCode, raw)
	}

	// 3d. Thread owner (u_alice, HUMAN_ORIGIN) succeeds with MARK_FAILED
	resp, raw = doJSON(t, "POST", recPath, e.humanToken, map[string]any{
		"request_id":     uuid.Must(uuid.NewV7()).String(),
		"decision":       "MARK_FAILED",
		"reason":         "verified file not modified",
		"result_summary": "marked failed by owner",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for owner reconcile, got %d: %s", resp.StatusCode, raw)
	}
	th, _ := e.repo.GetThread(ctx, created.ThreadID)
	if th.BlockedUnknown {
		t.Fatalf("expected thread blocked_unknown=false after owner reconcile")
	}
	st, _ := e.repo.GetToolStep(ctx, "st_unk_1")
	if st.Status != "FAILED" || st.ReconciledBy != "u_alice" {
		t.Fatalf("expected step FAILED by u_alice, got %+v", st)
	}
	openInbox, _ := e.repo.ListUserInboxItems(ctx, "u_alice", "OPEN")
	if len(openInbox) != 0 {
		t.Fatalf("expected UNKNOWN_RECONCILE inbox item resolved, got %+v", openInbox)
	}

	// 4. Market strict structured error responses over HTTP
	pub := gateway.NewPublicServer(gateway.PublicConfig{
		Repo:      e.repo,
		Auth:      e.auth,
		Artifacts: e.artifacts,
	})
	pub.SetMarketService(&market.Service{
		Repo:      e.repo,
		Artifacts: e.artifacts,
		MCPProber: func(ctx context.Context, cfg mcpclient.ServerConfig) ([]mcpclient.ToolSpec, error) {
			return nil, errors.New("HTTP 401 Unauthorized")
		},
	})
	marketSrv := httptest.NewServer(pub.Handler())
	defer marketSrv.Close()

	checkMarketErr := func(body map[string]any, wantStatus int, wantCode string) {
		t.Helper()
		body["request_id"] = uuid.Must(uuid.NewV7()).String()
		resp, raw := doJSON(t, "POST", marketSrv.URL+"/v1/market/install", e.humanToken, body)
		if resp.StatusCode != wantStatus {
			t.Fatalf("POST /v1/market/install(%v): got HTTP %d %s, want %d", body, resp.StatusCode, raw, wantStatus)
		}
		var errBody struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(raw, &errBody); err != nil {
			t.Fatalf("decode error body: %v", err)
		}
		if errBody.Code != wantCode {
			t.Fatalf("error code = %q, want %q (msg=%q)", errBody.Code, wantCode, errBody.Message)
		}
	}

	checkMarketErr(map[string]any{"source_url": "ftp://example.com/SKILL.md"}, http.StatusBadRequest, market.ErrCodeUnsupportedSource)
	checkMarketErr(map[string]any{"source_url": "https://example.com/not-a-skill"}, http.StatusBadRequest, market.ErrCodeUnsupportedSource)
	checkMarketErr(map[string]any{"source_url": "http://127.0.0.1:8080/SKILL.md"}, http.StatusBadRequest, market.ErrCodeSSRFBlocked)
	checkMarketErr(map[string]any{"mcp_servers_json": `{"mcpServers":{}}`}, http.StatusBadRequest, market.ErrCodeInvalidPackage)

	t.Setenv("ALLOW_PRIVATE_MCP_ENDPOINTS", "true")
	checkMarketErr(map[string]any{"source_url": "https://mcp.broken.example/mcp"}, http.StatusBadGateway, market.ErrCodeMCPUnreachable)

	// Valid stdio mcp_servers_json succeeds with 201
	resp, raw = doJSON(t, "POST", marketSrv.URL+"/v1/market/install", e.humanToken, map[string]any{
		"request_id":       uuid.Must(uuid.NewV7()).String(),
		"mcp_servers_json": `{"mcpServers":{"git-helper":{"command":"uvx","args":["mcp-server-git"]}}}`,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for valid mcp_servers_json, got %d: %s", resp.StatusCode, raw)
	}
}
