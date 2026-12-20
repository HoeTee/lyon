package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/plugins/websearch"
)

func TestStreamableHTTPJSON(t *testing.T) {
	const wantSessionID = "sess-streamable-123"
	const wantToken = "secret-mcp-token"

	var (
		mu              sync.Mutex
		methodsSeen     []string
		gotInitNotif    bool
		gotSessionOnAll = true
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+wantToken {
			http.Error(w, "missing bearer token", http.StatusUnauthorized)
			return
		}
		if got := r.Header.Get("X-Custom-Header"); got != "lyon-test" {
			http.Error(w, "missing custom header", http.StatusBadRequest)
			return
		}

		var env struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}

		mu.Lock()
		methodsSeen = append(methodsSeen, env.Method)
		if env.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != wantSessionID {
			gotSessionOnAll = false
		}
		mu.Unlock()

		switch env.Method {
		case "initialize":
			var params struct {
				ProtocolVersion string `json:"protocolVersion"`
				ClientInfo      struct {
					Name    string `json:"name"`
					Version string `json:"version"`
				} `json:"clientInfo"`
			}
			if err := json.Unmarshal(env.Params, &params); err != nil {
				http.Error(w, "bad init params", http.StatusBadRequest)
				return
			}
			if params.ProtocolVersion != "2024-11-05" || params.ClientInfo.Name != "lyon-core" || params.ClientInfo.Version != "4.4.0" {
				http.Error(w, "unexpected init params", http.StatusBadRequest)
				return
			}
			w.Header().Set("Mcp-Session-Id", wantSessionID)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{"tools":{}},"serverInfo":{"name":"mock-mcp","version":"1.0.0"}}}`, string(env.ID))

		case "notifications/initialized":
			if len(env.ID) != 0 {
				http.Error(w, "notification must not have id", http.StatusBadRequest)
				return
			}
			mu.Lock()
			gotInitNotif = true
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)

		case "tools/list":
			var params struct {
				Cursor string `json:"cursor"`
			}
			_ = json.Unmarshal(env.Params, &params)
			w.Header().Set("Content-Type", "application/json")
			if params.Cursor == "" {
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"search_docs","description":"Search docs","inputSchema":{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]},"annotations":{"readOnlyHint":true,"destructiveHint":false,"title":"Search"}}],"nextCursor":"page-2"}}`, string(env.ID))
			} else if params.Cursor == "page-2" {
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"delete_doc","description":"Delete a doc","inputSchema":{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]},"annotations":{"readOnlyHint":false,"destructiveHint":true}}]}}`, string(env.ID))
			}

		case "tools/call":
			var params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.Unmarshal(env.Params, &params); err != nil {
				http.Error(w, "bad call params", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch params.Name {
			case "search_docs":
				q, _ := params.Arguments["query"].(string)
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"found: %s"},{"type":"resource","resource":{"uri":"doc://1","text":"excerpt"}}],"isError":false}}`, string(env.ID), q)
			case "delete_doc":
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"permission denied"}],"isError":true}}`, string(env.ID))
			default:
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"tool not found"}}`, string(env.ID))
			}
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	client := NewClient(ServerConfig{
		EndpointURL:       srv.URL,
		Transport:         TransportStreamableHTTP,
		Headers:           map[string]string{"X-Custom-Header": "lyon-test"},
		BearerToken:       wantToken,
		Timeout:           5 * time.Second,
		AllowPrivateHosts: true,
	})
	defer client.Close()

	ctx := context.Background()

	sid, err := client.Initialize(ctx)
	if err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}
	if sid != wantSessionID {
		t.Fatalf("Initialize sessionID = %q, want %q", sid, wantSessionID)
	}
	if client.SessionID() != wantSessionID {
		t.Fatalf("SessionID() = %q, want %q", client.SessionID(), wantSessionID)
	}

	tools, err := client.ListTools(ctx)
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	if len(tools) != 2 {
		t.Fatalf("len(tools) = %d, want 2", len(tools))
	}

	if tools[0].Name != "search_docs" || tools[0].Description != "Search docs" {
		t.Fatalf("unexpected tools[0]: %+v", tools[0])
	}
	if !tools[0].ReadOnlyHint || tools[0].DestructiveHint {
		t.Fatalf("unexpected tools[0] hints: readOnly=%v destructive=%v", tools[0].ReadOnlyHint, tools[0].DestructiveHint)
	}
	if !strings.Contains(string(tools[0].InputSchema), `"query"`) {
		t.Fatalf("unexpected tools[0] inputSchema: %s", string(tools[0].InputSchema))
	}
	if !strings.Contains(string(tools[0].Annotations), `"readOnlyHint":true`) {
		t.Fatalf("unexpected tools[0] annotations: %s", string(tools[0].Annotations))
	}

	if tools[1].Name != "delete_doc" || tools[1].ReadOnlyHint || !tools[1].DestructiveHint {
		t.Fatalf("unexpected tools[1]: %+v", tools[1])
	}

	out, isErr, err := client.CallTool(ctx, "search_docs", json.RawMessage(`{"query":"mcp"}`))
	if err != nil {
		t.Fatalf("CallTool search_docs failed: %v", err)
	}
	if isErr {
		t.Fatalf("CallTool search_docs isError = true, want false")
	}
	if out != "found: mcp\nexcerpt" {
		t.Fatalf("CallTool search_docs output = %q, want %q", out, "found: mcp\nexcerpt")
	}

	out, isErr, err = client.CallTool(ctx, "delete_doc", json.RawMessage(`{"id":"99"}`))
	if err != nil {
		t.Fatalf("CallTool delete_doc failed: %v", err)
	}
	if !isErr || out != "permission denied" {
		t.Fatalf("CallTool delete_doc = (%q, %v), want (%q, true)", out, isErr, "permission denied")
	}

	_, _, err = client.CallTool(ctx, "unknown_tool", nil)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32601 {
		t.Fatalf("expected RPCError -32601, got: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !gotInitNotif {
		t.Fatalf("server did not receive notifications/initialized")
	}
	if !gotSessionOnAll {
		t.Fatalf("Mcp-Session-Id header missing on subsequent requests")
	}
	if len(methodsSeen) < 6 {
		t.Fatalf("unexpected methodsSeen: %v", methodsSeen)
	}
}

func TestStreamableHTTPSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var env struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}

		if env.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		if env.Method == "initialize" {
			w.Header().Set("Mcp-Session-Id", "sess-sse-456")
		}
		flusher, _ := w.(http.Flusher)

		switch env.Method {
		case "initialize":
			_, _ = fmt.Fprintf(w, ": keepalive comment\n\n")
			_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"protocolVersion\":\"2024-11-05\",\"capabilities\":{}}}\n\n", string(env.ID))
		case "tools/list":
			_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{\"level\":\"info\",\"data\":\"listing\"}}\n\n")
			_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\ndata: \"result\":{\"tools\":[{\"name\":\"stream_echo\",\"description\":\"Echo via SSE\",\"inputSchema\":{\"type\":\"object\"},\"annotations\":{\"readOnlyHint\":true}}]}}\n\n", string(env.ID))
		case "tools/call":
			var params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(env.Params, &params)
			_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progress\":1,\"total\":2}}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			msg, _ := params.Arguments["msg"].(string)
			_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"sse-echo: %s\"}],\"isError\":false}}\n\n", string(env.ID), msg)
		}
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	// Do not call Initialize explicitly to verify auto-initialization on ListTools/CallTool.
	client := NewClient(ServerConfig{
		EndpointURL:       srv.URL,
		Transport:         TransportStreamableHTTP,
		Timeout:           5 * time.Second,
		AllowPrivateHosts: true,
	})
	defer client.Close()

	ctx := context.Background()
	tools, err := client.ListTools(ctx)
	if err != nil {
		t.Fatalf("ListTools via Streamable HTTP SSE failed: %v", err)
	}
	if client.SessionID() != "sess-sse-456" {
		t.Fatalf("SessionID() = %q, want %q", client.SessionID(), "sess-sse-456")
	}
	if len(tools) != 1 || tools[0].Name != "stream_echo" || !tools[0].ReadOnlyHint {
		t.Fatalf("unexpected tools: %+v", tools)
	}

	out, isErr, err := client.CallTool(ctx, "stream_echo", json.RawMessage(`{"msg":"hello-sse"}`))
	if err != nil {
		t.Fatalf("CallTool via Streamable HTTP SSE failed: %v", err)
	}
	if isErr || out != "sse-echo: hello-sse" {
		t.Fatalf("CallTool = (%q, %v), want (%q, false)", out, isErr, "sse-echo: hello-sse")
	}
}

func TestLegacyHTTPSSE(t *testing.T) {
	const sessionParam = "legacy-sess-77"
	eventsCh := make(chan string, 32)
	var initNotifReceived atomic.Bool

	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Authorization") != "Bearer legacy-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}

		// Advertise relative messages endpoint per MCP 2024-11-05 HTTP+SSE spec.
		_, _ = fmt.Fprintf(w, "event: endpoint\ndata: /messages?sessionId=%s\n\n", sessionParam)
		flusher.Flush()

		for {
			select {
			case <-r.Context().Done():
				return
			case msg := <-eventsCh:
				_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
				flusher.Flush()
			}
		}
	})

	mux.HandleFunc("/messages", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Query().Get("sessionId") != sessionParam {
			http.Error(w, "invalid sessionId", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer legacy-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		var env struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}

		switch env.Method {
		case "initialize":
			w.WriteHeader(http.StatusAccepted)
			eventsCh <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{"tools":{}}}}`, string(env.ID))
		case "notifications/initialized":
			initNotifReceived.Store(true)
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.WriteHeader(http.StatusAccepted)
			// Interleave a server notification before the actual response.
			eventsCh <- `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`
			eventsCh <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"legacy_calc","description":"Add numbers","inputSchema":{"type":"object","properties":{"a":{"type":"number"},"b":{"type":"number"}}},"annotations":{"readOnlyHint":true,"destructiveHint":false}}]}}`, string(env.ID))
		case "tools/call":
			var params struct {
				Name      string             `json:"name"`
				Arguments map[string]float64 `json:"arguments"`
			}
			_ = json.Unmarshal(env.Params, &params)
			w.WriteHeader(http.StatusAccepted)
			sum := params.Arguments["a"] + params.Arguments["b"]
			eventsCh <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"sum=%.0f"}],"isError":false}}`, string(env.ID), sum)
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := NewClient(ServerConfig{
		EndpointURL:       srv.URL + "/sse",
		Transport:         TransportHTTPSSE,
		BearerToken:       "legacy-token",
		Timeout:           5 * time.Second,
		AllowPrivateHosts: true,
	})
	defer client.Close()

	ctx := context.Background()
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("Legacy HTTP+SSE Initialize failed: %v", err)
	}
	if !initNotifReceived.Load() {
		t.Fatalf("expected notifications/initialized to be sent")
	}

	tools, err := client.ListTools(ctx)
	if err != nil {
		t.Fatalf("Legacy HTTP+SSE ListTools failed: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "legacy_calc" || !tools[0].ReadOnlyHint {
		t.Fatalf("unexpected legacy tools: %+v", tools)
	}

	// Verify concurrent CallTool multiplexing over the persistent SSE stream.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 1; i <= 4; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			args := json.RawMessage(fmt.Sprintf(`{"a":%d,"b":10}`, i))
			out, isErr, err := client.CallTool(ctx, "legacy_calc", args)
			if err != nil {
				errs <- fmt.Errorf("call %d error: %w", i, err)
				return
			}
			want := fmt.Sprintf("sum=%d", i+10)
			if isErr || out != want {
				errs <- fmt.Errorf("call %d = (%q, %v), want (%q, false)", i, out, isErr, want)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestSSRFProtection(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05"}}`))
	}))
	defer srv.Close()

	blockedTargets := []struct {
		name      string
		url       string
		transport string
	}{
		{name: "loopback_httptest_streamable", url: srv.URL, transport: TransportStreamableHTTP},
		{name: "loopback_httptest_legacy_sse", url: srv.URL, transport: TransportHTTPSSE},
		{name: "localhost", url: "http://localhost:8080/mcp", transport: TransportStreamableHTTP},
		{name: "ipv6_loopback", url: "http://[::1]:8080/mcp", transport: TransportStreamableHTTP},
		{name: "cloud_metadata", url: "http://169.254.169.254/latest/meta-data", transport: TransportStreamableHTTP},
		{name: "rfc1918_10", url: "http://10.0.0.1:8080/mcp", transport: TransportStreamableHTTP},
		{name: "rfc1918_192", url: "http://192.168.1.1:8080/mcp", transport: TransportStreamableHTTP},
		{name: "file_scheme", url: "file:///etc/passwd", transport: TransportStreamableHTTP},
	}

	ctx := context.Background()
	for _, tc := range blockedTargets {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient(ServerConfig{
				EndpointURL:       tc.url,
				Transport:         tc.transport,
				Timeout:           3 * time.Second,
				AllowPrivateHosts: false, // default SSRF protection enabled
			})
			defer client.Close()

			_, err := client.Initialize(ctx)
			if err == nil {
				t.Fatalf("expected SSRF error for %s, got nil", tc.url)
			}
			if !errors.Is(err, websearch.ErrSSRFBlocked) {
				t.Fatalf("expected errors.Is(err, websearch.ErrSSRFBlocked) for %s, got: %v", tc.url, err)
			}
		})
	}

	if hits.Load() != 0 {
		t.Fatalf("SSRF-blocked server received %d requests, want 0", hits.Load())
	}

	// Verify AllowPrivateHosts: true permits the loopback httptest server.
	allowedClient := NewClient(ServerConfig{
		EndpointURL:       srv.URL,
		Transport:         TransportStreamableHTTP,
		Timeout:           3 * time.Second,
		AllowPrivateHosts: true,
	})
	defer allowedClient.Close()
	if _, err := allowedClient.Initialize(ctx); err != nil {
		t.Fatalf("expected AllowPrivateHosts=true to succeed, got: %v", err)
	}
	if hits.Load() == 0 {
		t.Fatalf("expected server to receive requests when AllowPrivateHosts=true")
	}
}

func TestIsLocalhostURL(t *testing.T) {
	tests := []struct {
		rawURL string
		want   bool
	}{
		// Localhost / loopback / unspecified -> LOCAL_DAEMON
		{"http://localhost:3000/mcp", true},
		{"https://localhost/sse", true},
		{"http://LOCALHOST.:8080/mcp", true},
		{"http://sub.localhost:8080/mcp", true},
		{"http://127.0.0.1:8080/mcp", true},
		{"https://127.0.0.1/sse", true},
		{"http://127.0.1.1:9000/mcp", true},
		{"http://[::1]:8080/mcp", true},
		{"http://[::1]/mcp", true},
		{"::1", true},
		{"[::1]:8080", true},
		{"localhost:3000", true},
		{"127.0.0.1:3000", true},
		{"http://0.0.0.0:8080/mcp", true},
		{"0.0.0.0", true},
		{"http://[::]:8080/mcp", true},
		{"http://[::ffff:127.0.0.1]:8080/mcp", true},

		// Public / non-loopback / invalid -> CLOUD_GATEWAY (false)
		{"https://mcp.example.com/v1", false},
		{"https://1.1.1.1/mcp", false},
		{"http://10.0.0.5:8080/mcp", false},
		{"http://192.168.1.20:8080/mcp", false},
		{"http://localhost.example.com/mcp", false},
		{"http://notlocalhost:8080/mcp", false},
		{"", false},
		{"   ", false},
		{"://invalid", false},
	}

	for _, tc := range tests {
		if got := IsLocalhostURL(tc.rawURL); got != tc.want {
			t.Errorf("IsLocalhostURL(%q) = %v, want %v", tc.rawURL, got, tc.want)
		}
	}
}
