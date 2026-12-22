package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLysenSkydiveCLIBrandingAndStdio(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := run(nil, strings.NewReader(""), &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 when neither --stdio nor --panel-dir given, got %d (%s)", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "lysen-skydive:") {
		t.Fatalf("expected lysen-skydive error prefix, got %q", errBuf.String())
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"session_id": "s_lysen", "thread_id": "t_lysen"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/threads/t_lysen/turns":
			_ = json.NewEncoder(w).Encode(map[string]any{"turn_id": "tn_1", "thread_id": "t_lysen", "status": "RUNNING", "revision": 1})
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

	out.Reset()
	errBuf.Reset()
	code := run([]string{"--stdio", "--server", srv.URL, "--token", "tok_test"}, strings.NewReader(`{"kind":"send","key":"s1","text":"hi"}`+"\n"), &out, &errBuf)
	if code != 0 {
		t.Fatalf("stdio run failed with code %d: stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"model":"Lysen /v1"`) {
		t.Fatalf("expected default display model Lysen /v1 in state frame, got:\n%s", out.String())
	}
}
