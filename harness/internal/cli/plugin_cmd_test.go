package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPluginCLICommands(t *testing.T) {
	var (
		gotInstallBody map[string]any
		gotUploadFile  string
		gotUploadReqID string
		gotDeletePath  string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/market/presets":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"presets": []map[string]any{
					{"id": "browser", "display_name": "无头浏览器 (browser)", "kind": "TOOL_PACK", "installed": true, "sync_status": "SYNCED"},
					{"id": "shipwright", "display_name": "Shipwright 工程流", "kind": "SKILL_PACK", "installed": false},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/market/packages":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"packages": []map[string]any{
					{"package_id": "browser", "kind": "TOOL_PACK", "scope": "USER", "skill_count": 1, "display_name": "无头浏览器"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/market/install":
			_ = json.NewDecoder(r.Body).Decode(&gotInstallBody)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"package":      map[string]any{"package_id": "shipwright", "kind": "SKILL_PACK", "scope": "USER"},
				"skills_count": 55,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/market/upload":
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				t.Fatalf("parse multipart: %v", err)
			}
			gotUploadReqID = r.FormValue("request_id")
			_, hdr, err := r.FormFile("file")
			if err != nil {
				t.Fatalf("form file: %v", err)
			}
			gotUploadFile = hdr.Filename
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"package":      map[string]any{"package_id": "custom", "kind": "SKILL_PACK", "scope": "USER"},
				"skills_count": 1,
			})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/market/packages/"):
			gotDeletePath = r.URL.Path
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	runCLI := func(args ...string) (int, string) {
		var out, errBuf bytes.Buffer
		full := append([]string{"--runtime-url", srv.URL, "--api-key", "test-key"}, args...)
		code := Run(context.Background(), full, strings.NewReader(""), &out, &errBuf)
		return code, out.String() + errBuf.String()
	}

	// 1. lyon plugin market
	if code, out := runCLI("plugin", "market"); code != 0 || !strings.Contains(out, "browser") || !strings.Contains(out, "SYNCED") {
		t.Fatalf("plugin market failed (code=%d): %s", code, out)
	}

	// 2. lyon plugin list
	if code, out := runCLI("plugin", "list"); code != 0 || !strings.Contains(out, "browser") {
		t.Fatalf("plugin list failed (code=%d): %s", code, out)
	}

	// 3. lyon plugin install github:HoeTee/shipwright (must send UUIDv7 request_id)
	if code, out := runCLI("plugin", "install", "github:HoeTee/shipwright"); code != 0 || !strings.Contains(out, "skills=55") {
		t.Fatalf("plugin install failed (code=%d): %s", code, out)
	}
	if gotInstallBody["github_ref"] != "github:HoeTee/shipwright" || gotInstallBody["request_id"] == "" {
		t.Fatalf("unexpected install payload: %+v", gotInstallBody)
	}

	// 4. lyon plugin upload <file>
	tmpFile := filepath.Join(t.TempDir(), "my-skill.md")
	_ = os.WriteFile(tmpFile, []byte("# My Skill"), 0o644)
	if code, out := runCLI("plugin", "upload", tmpFile); code != 0 || !strings.Contains(out, "custom") {
		t.Fatalf("plugin upload failed (code=%d): %s", code, out)
	}
	if gotUploadFile != "my-skill.md" || gotUploadReqID == "" {
		t.Fatalf("unexpected upload multipart: file=%q reqID=%q", gotUploadFile, gotUploadReqID)
	}

	// 5. lyon plugin remove shipwright
	if code, out := runCLI("plugin", "remove", "shipwright"); code != 0 || gotDeletePath != "/v1/market/packages/shipwright" {
		t.Fatalf("plugin remove failed (code=%d, path=%q): %s", code, gotDeletePath, out)
	}
}
