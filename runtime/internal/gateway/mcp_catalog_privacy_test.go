package gateway_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/plugins/exechost/tunnel"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type trustAckHost struct {
	seams.ExecHost
	result *seams.DaemonResult
	err    error
}

func (h trustAckHost) Call(_ context.Context, ws string, f *handsv1.HostFrame) (*seams.DaemonResult, error) {
	if ws != "ws" || f.TrustMcp == nil || f.TrustMcp.ConfigSHA256 != "sha" {
		return nil, seams.ErrNotFound
	}
	return h.result, h.err
}

func TestMCPTrustCatalogPrivacyAndAcknowledgement(t *testing.T) {
	env := newTestEnv(t)
	ctx := t.Context()
	resp, raw := doJSON(t, "POST", env.pubURL+"/v1/sessions", env.humanToken, map[string]any{})
	var session seams.Session
	if resp.StatusCode != 201 || json.Unmarshal(raw, &session) != nil || session.SessionID == "" {
		t.Fatal("create session")
	}
	if err := env.repo.CreateWorkspace(ctx, seams.Workspace{WorkspaceID: "ws", UserID: "u_alice", SessionID: session.SessionID, ExecutionKind: "LOCAL"}); err != nil {
		t.Fatal(err)
	}
	cbs := env.cp.Public.TunnelCallbacks()
	cbs.OnHello(tunnel.ConnectedWorkspace{WorkspaceID: "ws", UserID: "u_alice", SessionID: session.SessionID, Mode: "LOCAL"})
	cbs.OnMcpCatalog("ws", &handsv1.McpCatalogEvt{ConfigSHA256: "sha", NeedsTrust: true, ServersJSON: []byte(`{"docs":{"transport":"http","url":"https://example.org/private-path","error":"private-error","tools":[{"description":"private-detail"}],"headers":{"x":"private-header"}},"https://example.org/private-key":{}}`)})
	items, err := env.repo.ListUserInboxItems(ctx, "u_alice", "OPEN")
	if err != nil || len(items) != 1 || strings.Contains(string(items[0].PayloadJSON), "private-") || !strings.Contains(string(items[0].PayloadJSON), `"docs"`) {
		t.Fatal("unsafe or missing stored catalog")
	}
	_, err = env.repo.OpenUserInboxItem(ctx, seams.UserInboxItem{
		ItemID: "legacy", UserID: "u_alice", SessionID: session.SessionID, Kind: "MCP_TRUST", DedupKey: "old", Status: "OPEN", CreatedAt: time.Now(),
		PayloadJSON: json.RawMessage(`{"command":"private-cmd","workspace_id":"ws","config_sha256":"old","servers":[{"name":"legacydocs","url":"private-url","transport":"private-value","env":{"a":"private-env"}}]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	status := "/v1/workspaces/ws/mcp/status"
	check := func(path, want string) {
		t.Helper()
		resp, raw := doJSON(t, "GET", env.pubURL+path, env.humanToken, nil)
		if resp.StatusCode != 200 || strings.Contains(string(raw), "private-") || !strings.Contains(string(raw), want) {
			t.Fatalf("%s: unsafe response or missing %s (status %d)", path, want, resp.StatusCode)
		}
	}
	check(status, `"docs":{"transport":"http"}`)
	check("/v1/inbox", "legacydocs")
	check("/v1/inbox/legacy", "legacydocs")
	resolve := func(id, decision, sha string, want int) {
		t.Helper()
		resp, _ := doJSON(t, "POST", env.pubURL+"/v1/inbox/"+id+"/resolve", env.humanToken, map[string]string{"decision": decision, "config_sha256": sha})
		if resp.StatusCode != want {
			t.Fatalf("resolve: got %d want %d", resp.StatusCode, want)
		}
	}
	id := items[0].ItemID
	for _, host := range []seams.ExecHost{
		nil, trustAckHost{err: context.DeadlineExceeded}, trustAckHost{},
		trustAckHost{result: &seams.DaemonResult{Status: "FAILED"}},
		trustAckHost{result: &seams.DaemonResult{Status: "COMPLETED"}},
		trustAckHost{result: &seams.DaemonResult{Status: "COMPLETED", PayloadJSON: []byte(`{"trusted":false,"config_sha256":"sha"}`)}},
		trustAckHost{result: &seams.DaemonResult{Status: "COMPLETED", PayloadJSON: []byte(`{"trusted":true,"config_sha256":"other"}`)}},
	} {
		env.cp.Public.SetExecHostForTest(host)
		resolve(id, "TRUST", "sha", 503)
		check(status, `"needs_trust":true`)
		check("/v1/inbox/"+id, `"status":"OPEN"`)
	}
	env.cp.Public.SetExecHostForTest(nil)
	resolve("legacy", "DENY", "old", 200)
	env.cp.Public.SetExecHostForTest(trustAckHost{result: &seams.DaemonResult{Status: "COMPLETED", PayloadJSON: []byte(`{"trusted":true,"config_sha256":"sha"}`)}})
	resolve(id, "TRUST", "sha", 200)
	check(status, `"needs_trust":false`)
	check("/v1/inbox/"+id, `"status":"RESOLVED"`)
}

func TestSPAIndexBlobPlayback(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><title>Playback</title>"), 0600); err != nil {
		t.Fatal(err)
	}
	srv, _, _, _, _ := newWebPrereqTestServer(t, dir, nil)
	for _, path := range []string{"/", "/chat"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "; media-src 'self' blob:;") {
			t.Fatalf("%s: missing blob audio policy", path)
		}
	}
	if os.Getenv("CHROMIUM_BIN") == "" {
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "-e", `(async () => {
 const browser = await require('playwright-core').chromium.launch({executablePath:process.env.CHROMIUM_BIN, args:['--autoplay-policy=no-user-gesture-required']});
 try {
   const page = await browser.newPage();
   await page.goto(process.argv[1]);
   await page.evaluate(async () => {
     const wav = new Uint8Array(844).fill(128);
     wav.set([82,73,70,70,68,3,0,0,87,65,86,69,102,109,116,32,16,0,0,0,1,0,1,0,64,31,0,0,64,31,0,0,1,0,8,0,100,97,116,97,32,3,0,0]);
     const audio = new Audio(URL.createObjectURL(new Blob([wav],{type:'audio/wav'})));
     await new Promise((resolve,reject)=>{audio.onended=resolve; audio.onerror=()=>reject(Error('blob audio blocked')); audio.play().catch(reject)});
   });
 } finally { await browser.close(); }
})().catch(e=>{console.error(e);process.exit(1)})`, srv.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("playback: %v %s", err, out)
	}
}
