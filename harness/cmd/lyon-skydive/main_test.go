package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIFlagsAndIntegrityRefusal(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := run(nil, strings.NewReader(""), &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 when neither --stdio nor --panel-dir given, got %d (%s)", code, errBuf.String())
	}

	errBuf.Reset()
	if code := run([]string{"--stdio", "--panel-dir", "/tmp"}, strings.NewReader(""), &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 when both --stdio and --panel-dir given, got %d", code)
	}

	// Tampered panel directory MUST be refused with non-zero exit before exec.
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "HarnessPanel.exe"), []byte("tampered"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "integrity.json"), []byte(`{"HarnessPanel.exe":"0000000000000000000000000000000000000000000000000000000000000000"}`), 0o600)
	errBuf.Reset()
	if code := run([]string{"--panel-dir", dir, "--server", "http://127.0.0.1:1"}, strings.NewReader(""), &out, &errBuf); code == 0 {
		t.Fatalf("expected tamper refusal exit code != 0, stderr=%s", errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "已拒绝启动") {
		t.Fatalf("expected refusal message in stderr, got %q", errBuf.String())
	}
}

func TestCLIStdioGuideAndSend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"session_id": "s_stdio", "thread_id": "t_stdio"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/threads/t_stdio/turns":
			_ = json.NewEncoder(w).Encode(map[string]any{"turn_id": "tn_1", "thread_id": "t_stdio", "status": "RUNNING", "revision": 1})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
			w.Header().Set("Content-Type", "text/event-stream")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	input := strings.Join([]string{
		`{"kind":"guide","key":"g1","text":"hi"}`,
		`{"kind":"send","key":"s1","text":"ping"}`,
	}, "\n") + "\n"

	var out, errBuf bytes.Buffer
	code := run([]string{"--stdio", "--server", srv.URL, "--token", "tok_test"}, strings.NewReader(input), &out, &errBuf)
	if code != 0 {
		t.Fatalf("stdio run failed with code %d: stderr=%s", code, errBuf.String())
	}
	got := out.String()
	if !strings.Contains(got, `"kind":"guided"`) || !strings.Contains(got, `"只读引导需服务端无工具端点，暂未启用"`) {
		t.Fatalf("expected guide degrade frame in stdout, got:\n%s", got)
	}
	if !strings.Contains(got, `"kind":"ack","key":"s1","error":""`) {
		t.Fatalf("expected send ack in stdout, got:\n%s", got)
	}
	if !strings.Contains(got, `"sid":"s_stdio"`) {
		t.Fatalf("expected session state in stdout, got:\n%s", got)
	}
}
