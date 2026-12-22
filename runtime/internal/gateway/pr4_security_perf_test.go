package gateway_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/gateway"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	authdefault "github.com/king-ly01/lyon-core/internal/plugins/auth/default"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type spyAuditSink struct {
	mu      sync.Mutex
	records []seams.AuditRecord
}

func (s *spyAuditSink) WriteRedacted(_ context.Context, rec seams.AuditRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, rec)
	return nil
}

func (s *spyAuditSink) snapshot() []seams.AuditRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]seams.AuditRecord, len(s.records))
	copy(out, s.records)
	return out
}

type stubWebSearch struct {
	searchErr error
	fetchErr  error
}

func (w *stubWebSearch) Search(ctx context.Context, req seams.WebSearchReq) ([]seams.WebSearchHit, error) {
	return w.SearchWithOptions(ctx, req)
}

func (w *stubWebSearch) SearchWithOptions(_ context.Context, req seams.WebSearchReq) ([]seams.WebSearchHit, error) {
	if w.searchErr != nil {
		return nil, w.searchErr
	}
	return []seams.WebSearchHit{{Title: "Result", URL: "https://example.com", Snippet: "ok"}}, nil
}

func (w *stubWebSearch) FetchClean(_ context.Context, rawURL string, _ int64) (*seams.WebFetchResult, error) {
	if w.fetchErr != nil {
		return nil, w.fetchErr
	}
	return &seams.WebFetchResult{URL: rawURL, StatusCode: 200, Body: "hello"}, nil
}

func (w *stubWebSearch) FetchPage(_ context.Context, rawURL string, _ int64) (*seams.WebFetchPageResult, error) {
	if w.fetchErr != nil {
		return nil, w.fetchErr
	}
	return &seams.WebFetchPageResult{
		WebFetchResult: seams.WebFetchResult{URL: rawURL, StatusCode: 200, Body: "hello"},
	}, nil
}

func TestPR4_ControlPlaneFailClosedWithoutCredentialKey(t *testing.T) {
	t.Setenv("LYON_CREDENTIAL_KEY", "")
	t.Setenv("JWT_SECRET", "")
	t.Setenv("LYON_DEV_MODE", "")

	repo := memory.New()
	authProv := authdefault.New(authdefault.Config{JWTSecret: "test-jwt", Repo: repo})
	cp := gateway.NewControlPlane(gateway.Config{
		PublicAddr:     "127.0.0.1:0",
		InternalAIAddr: "disabled",
		TunnelGRPCAddr: "disabled",
		RelayGRPCAddr:  "disabled",
		Repo:           repo,
		Auth:           authProv,
	})
	if err := cp.Start(context.Background()); err == nil {
		_ = cp.Shutdown(context.Background())
		t.Fatal("expected ControlPlane.Start to fail closed when SecretBox and LYON_CREDENTIAL_KEY are unset outside dev mode")
	}

	// Explicit LYON_DEV_MODE=true opts into local dev fallback cleanly.
	t.Setenv("LYON_DEV_MODE", "true")
	cpDev := gateway.NewControlPlane(gateway.Config{
		PublicAddr:     "127.0.0.1:0",
		InternalAIAddr: "disabled",
		TunnelGRPCAddr: "disabled",
		RelayGRPCAddr:  "disabled",
		Repo:           repo,
		Auth:           authProv,
	})
	if err := cpDev.Start(context.Background()); err != nil {
		t.Fatalf("expected ControlPlane.Start to succeed with LYON_DEV_MODE=true, got %v", err)
	}
	_ = cpDev.Shutdown(context.Background())
}

func TestPR4_InternalAIAuditSinkCoverageAndNoPlaintextMCPSecret(t *testing.T) {
	t.Setenv("ALLOW_PRIVATE_MCP_ENDPOINTS", "true")
	repo := memory.New()
	cache := rediscache.NewMemoryCache()
	audit := &spyAuditSink{}
	box, err := secretbox.New("pr4-audit-secret-key")
	if err != nil {
		t.Fatalf("secretbox.New: %v", err)
	}

	// Mock remote MCP server returning a response containing a secret-shaped token.
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}},
			})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": "ok token=sk-1234567890abcdefghijklmnop"}}},
			})
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer mcpSrv.Close()

	encBearer, err := box.Encrypt("valid-mcp-bearer")
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	_, err = repo.UpsertMCPServer(context.Background(), seams.MCPServer{
		ServerID:    "srv_ok",
		UserID:      "u_alice",
		Name:        "ok-mcp",
		Transport:   "STREAMABLE_HTTP",
		EndpointURL: mcpSrv.URL,
		AuthEnc:     encBearer,
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer(ok): %v", err)
	}
	// Seed a server with a raw plaintext SecretRef — :8081 MUST reject it!
	_, err = repo.UpsertMCPServer(context.Background(), seams.MCPServer{
		ServerID:    "srv_plain",
		UserID:      "u_alice",
		Name:        "plain-mcp",
		Transport:   "STREAMABLE_HTTP",
		EndpointURL: mcpSrv.URL,
		SecretRef:   "raw-plaintext-secret-forbidden",
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer(plain): %v", err)
	}

	wsStub := &stubWebSearch{}
	aiSrv := gateway.NewInternalAIServer(gateway.InternalAIConfig{
		WebSearch:     wsStub,
		Repo:          repo,
		Cache:         cache,
		SecretBox:     box,
		InternalToken: "int-tok-pr4",
		Audit:         audit,
	})
	defer func() { _ = aiSrv.Close() }()
	ts := httptest.NewServer(aiSrv.Handler())
	defer ts.Close()

	postInternal := func(path string, body any) *http.Response {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Internal-Token", "int-tok-pr4")
		req.Header.Set("X-User-ID", "u_alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp
	}

	// 1. web.search success (with secret in query -> must be redacted in audit)
	if r := postInternal("/internal/v1/web/search", map[string]any{"query": "check sk-1234567890abcdefghijklmnop"}); r.StatusCode != 200 {
		t.Fatalf("web.search = %d", r.StatusCode)
	}
	// 2. web.fetch success + forbidden error
	if r := postInternal("/internal/v1/web/fetch", map[string]any{"url": "https://example.com/?api_key=sk-1234567890abcdefghijklmnop"}); r.StatusCode != 200 {
		t.Fatalf("web.fetch = %d", r.StatusCode)
	}
	wsStub.fetchErr = errors.Join(seams.ErrForbidden, errors.New("ssrf blocked"))
	if r := postInternal("/internal/v1/web/fetch", map[string]any{"url": "http://169.254.169.254/"}); r.StatusCode != 403 {
		t.Fatalf("web.fetch forbidden = %d", r.StatusCode)
	}
	// 3. mcp.call success (encrypted v1:)
	if r := postInternal("/internal/v1/mcp/call", map[string]any{"user_id": "u_alice", "server_id": "srv_ok", "tool_name": "ping"}); r.StatusCode != 200 {
		t.Fatalf("mcp.call ok = %d", r.StatusCode)
	}
	// 4. mcp.call with plaintext secret_ref MUST be rejected with 403 AND audited!
	if r := postInternal("/internal/v1/mcp/call", map[string]any{"user_id": "u_alice", "server_id": "srv_plain", "tool_name": "ping"}); r.StatusCode != 403 {
		t.Fatalf("expected 403 rejecting plaintext secret_ref, got %d", r.StatusCode)
	}

	recs := audit.snapshot()
	if len(recs) != 5 {
		t.Fatalf("expected 5 audit records (web.search, 2x web.fetch, 2x mcp.call), got %d", len(recs))
	}
	kinds := map[string]int{}
	for _, rec := range recs {
		kinds[rec.Kind]++
		raw := string(rec.RedactedJSON)
		if strings.Contains(raw, "sk-1234567890abcdefghijklmnop") {
			t.Fatalf("audit record %s leaked unredacted secret: %s", rec.Kind, raw)
		}
		if !strings.Contains(raw, `"latency_ms"`) {
			t.Fatalf("audit record %s missing latency_ms: %s", rec.Kind, raw)
		}
	}
	if kinds["web.search"] != 1 || kinds["web.fetch"] != 2 || kinds["mcp.call"] != 2 {
		t.Fatalf("unexpected audit kind counts: %+v", kinds)
	}
}

func TestPR4_SSEGracefulDrainAndPubSubWakeups(t *testing.T) {
	repo := memory.New()
	cache := rediscache.NewMemoryCache()
	artifacts := s3.NewMemoryArtifactStore("http://memory-s3.local/bucket")
	authProv := authdefault.New(authdefault.Config{JWTSecret: "pr4-sse-jwt", Repo: repo})
	box, _ := secretbox.New("pr4-sse-cred-key")
	tok, err := authProv.IssueHumanToken("u_sse", "user", time.Hour)
	if err != nil {
		t.Fatalf("IssueHumanToken: %v", err)
	}

	// Set a VERY slow fallback poll interval (30s) to prove BOTH:
	//  (a) Pub/Sub wakeups deliver SSE frames in milliseconds (not 30s!)
	//  (b) ControlPlane.Shutdown drains all 3 open SSE streams immediately (not 35s!)
	cp := gateway.NewControlPlane(gateway.Config{
		PublicAddr:           "127.0.0.1:0",
		InternalAIAddr:       "disabled",
		TunnelGRPCAddr:       "disabled",
		RelayGRPCAddr:        "disabled",
		SecretBox:            box,
		SSEPollInterval:      30 * time.Second,
		SSEKeepaliveInterval: 30 * time.Second,
		Repo:                 repo,
		Auth:                 authProv,
		Cache:                cache,
		Artifacts:            artifacts,
	})
	if err := cp.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pubURL := "http://" + cp.PublicAddr()

	// Create session + thread.
	sessResp, raw := doJSON(t, http.MethodPost, pubURL+"/v1/sessions", tok, map[string]any{"execution_kind": "CLOUD"})
	if sessResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/sessions = %d: %s", sessResp.StatusCode, raw)
	}
	var created struct {
		SessionID string `json:"session_id"`
		ThreadID  string `json:"thread_id"`
	}
	_ = json.Unmarshal(raw, &created)

	openSSE := func(path string) (*http.Response, *bufio.Reader) {
		req, _ := http.NewRequest(http.MethodGet, pubURL+path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("open SSE %s: %v", path, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("SSE %s status = %d", path, resp.StatusCode)
		}
		return resp, bufio.NewReader(resp.Body)
	}

	waitForEvent := func(rd *bufio.Reader, substr string) {
		t.Helper()
		done := make(chan string, 1)
		go func() {
			for {
				line, err := rd.ReadString('\n')
				if err != nil {
					done <- "EOF:" + err.Error()
					return
				}
				if strings.Contains(line, substr) {
					done <- line
					return
				}
			}
		}()
		select {
		case got := <-done:
			if strings.HasPrefix(got, "EOF:") {
				t.Fatalf("SSE closed before seeing %q (%s)", substr, got)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for SSE wake event containing %q (poll interval is 30s)", substr)
		}
	}

	// Open all 3 SSE endpoints concurrently.
	feedResp, feedRd := openSSE("/v1/events")
	defer feedResp.Body.Close()
	threadResp, threadRd := openSSE(fmt.Sprintf("/v1/threads/%s/events?cursor=0", created.ThreadID))
	defer threadResp.Body.Close()
	inboxResp, inboxRd := openSSE("/v1/inbox/events")
	defer inboxResp.Body.Close()

	// Give handlers a moment to register their wake subscriptions.
	time.Sleep(40 * time.Millisecond)

	// 1. Trigger instant Feed wakeup via rt:wake:feed:{uid}.
	_, _ = repo.AppendUserFeed(context.Background(), "u_sse", "wake.test", json.RawMessage(`{"fast":"feed_wake"}`))
	_ = cache.PublishWake(context.Background(), seams.WakeFeedChannel("u_sse"))
	waitForEvent(feedRd, "feed_wake")

	// 2. Trigger instant Thread wakeup via rt:wake:thread:{tid}.
	_, _ = repo.AppendThreadEvent(context.Background(), nil, seams.ThreadEvent{
		ThreadID: created.ThreadID,
		UserID:   "u_sse",
		Kind:     "assistant_message",
		Status:   "COMMITTED",
		Payload:  json.RawMessage(`{"content":"thread_wake"}`),
	})
	_ = cache.PublishWake(context.Background(), seams.WakeThreadChannel(created.ThreadID))
	waitForEvent(threadRd, "thread_wake")

	// 3. Trigger instant Inbox wakeup via rt:wake:inbox:{uid}.
	_, _ = repo.OpenUserInboxItem(context.Background(), seams.UserInboxItem{
		ItemID:      "inb_wake_1",
		UserID:      "u_sse",
		SessionID:   created.SessionID,
		ThreadID:    created.ThreadID,
		Kind:        "APPROVAL",
		Priority:    90,
		DedupKey:    "wake:1",
		Title:       "inbox_wake_title",
		PayloadJSON: json.RawMessage(`{}`),
		Status:      "OPEN",
		CreatedAt:   time.Now().UTC(),
	})
	_ = cache.PublishWake(context.Background(), seams.WakeInboxChannel("u_sse"))
	waitForEvent(inboxRd, "inbox_wake_title")

	// 4. Graceful Shutdown MUST drain all 3 active SSE streams in < 1s (not block for 35s!).
	start := time.Now()
	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := cp.Shutdown(shutCtx); err != nil {
		t.Fatalf("ControlPlane.Shutdown with 3 active SSE streams failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("expected immediate SSE drain on Shutdown, took %v", elapsed)
	}
}

func TestPR4_InboxKeysetCursorPagination(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Seed 5 OPEN inbox items with mixed priorities and timestamps (including equal priority + equal timestamp tie-break on item_id).
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	seed := []seams.UserInboxItem{
		{ItemID: "inb_a", UserID: "u_alice", SessionID: "s1", ThreadID: "t1", Kind: "APPROVAL", Priority: 100, DedupKey: "k1", Title: "P100-first", PayloadJSON: json.RawMessage(`{}`), Status: "OPEN", CreatedAt: base},
		{ItemID: "inb_b", UserID: "u_alice", SessionID: "s1", ThreadID: "t1", Kind: "APPROVAL", Priority: 80, DedupKey: "k2", Title: "P80-tie-a", PayloadJSON: json.RawMessage(`{}`), Status: "OPEN", CreatedAt: base.Add(time.Second)},
		{ItemID: "inb_c", UserID: "u_alice", SessionID: "s1", ThreadID: "t1", Kind: "APPROVAL", Priority: 80, DedupKey: "k3", Title: "P80-tie-b", PayloadJSON: json.RawMessage(`{}`), Status: "OPEN", CreatedAt: base.Add(time.Second)},
		{ItemID: "inb_d", UserID: "u_alice", SessionID: "s1", ThreadID: "t1", Kind: "APPROVAL", Priority: 80, DedupKey: "k4", Title: "P80-later", PayloadJSON: json.RawMessage(`{}`), Status: "OPEN", CreatedAt: base.Add(2 * time.Second)},
		{ItemID: "inb_e", UserID: "u_alice", SessionID: "s1", ThreadID: "t1", Kind: "APPROVAL", Priority: 50, DedupKey: "k5", Title: "P50-last", PayloadJSON: json.RawMessage(`{}`), Status: "OPEN", CreatedAt: base},
	}
	for _, it := range seed {
		if _, err := env.repo.OpenUserInboxItem(ctx, it); err != nil {
			t.Fatalf("OpenUserInboxItem(%s): %v", it.ItemID, err)
		}
	}

	type inboxPage struct {
		Items      []seams.UserInboxItem `json:"items"`
		NextCursor string                `json:"next_cursor"`
	}

	// Page 1 (limit=2) -> [inb_a, inb_b] + next_cursor
	resp, raw := doJSON(t, http.MethodGet, env.pubURL+"/v1/inbox?limit=2", env.humanToken, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("GET /v1/inbox page1 = %d: %s", resp.StatusCode, raw)
	}
	var p1 inboxPage
	_ = json.Unmarshal(raw, &p1)
	if len(p1.Items) != 2 || p1.Items[0].ItemID != "inb_a" || p1.Items[1].ItemID != "inb_b" || p1.NextCursor == "" {
		t.Fatalf("unexpected page 1: %+v", p1)
	}

	// Page 2 (limit=2&cursor=p1.NextCursor) -> [inb_c, inb_d] + next_cursor
	resp, raw = doJSON(t, http.MethodGet, env.pubURL+"/v1/inbox?limit=2&cursor="+url.QueryEscape(p1.NextCursor), env.humanToken, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("GET /v1/inbox page2 = %d: %s", resp.StatusCode, raw)
	}
	var p2 inboxPage
	_ = json.Unmarshal(raw, &p2)
	if len(p2.Items) != 2 || p2.Items[0].ItemID != "inb_c" || p2.Items[1].ItemID != "inb_d" || p2.NextCursor == "" {
		t.Fatalf("unexpected page 2: %+v", p2)
	}

	// Page 3 (limit=2&cursor=p2.NextCursor) -> [inb_e], NO next_cursor!
	resp, raw = doJSON(t, http.MethodGet, env.pubURL+"/v1/inbox?limit=2&cursor="+url.QueryEscape(p2.NextCursor), env.humanToken, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("GET /v1/inbox page3 = %d: %s", resp.StatusCode, raw)
	}
	var p3 inboxPage
	_ = json.Unmarshal(raw, &p3)
	if len(p3.Items) != 1 || p3.Items[0].ItemID != "inb_e" || p3.NextCursor != "" {
		t.Fatalf("unexpected page 3: %+v", p3)
	}
	if strings.Contains(string(raw), "next_cursor") {
		t.Fatalf("expected next_cursor omitted on final page, got %s", string(raw))
	}

	// Default (no limit, no cursor) returns all 5 items and omits next_cursor.
	resp, raw = doJSON(t, http.MethodGet, env.pubURL+"/v1/inbox", env.humanToken, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("GET /v1/inbox default = %d: %s", resp.StatusCode, raw)
	}
	var pAll inboxPage
	_ = json.Unmarshal(raw, &pAll)
	if len(pAll.Items) != 5 || pAll.NextCursor != "" {
		t.Fatalf("unexpected default inbox response: %+v", pAll)
	}

	// Invalid cursor or invalid limit returns 400.
	resp, _ = doJSON(t, http.MethodGet, env.pubURL+"/v1/inbox?cursor=!!!not-base64!!!", env.humanToken, nil)
	if resp.StatusCode != 400 {
		t.Fatalf("expected 400 for bad cursor, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodGet, env.pubURL+"/v1/inbox?limit=0", env.humanToken, nil)
	if resp.StatusCode != 400 {
		t.Fatalf("expected 400 for limit=0, got %d", resp.StatusCode)
	}
}
