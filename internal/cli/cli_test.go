package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/king-ly01/lyonex/internal/config"
	"github.com/king-ly01/lyonex/internal/i18n"
	"github.com/king-ly01/lyonex/internal/model"
	"github.com/king-ly01/lyonex/internal/permissions"
	"github.com/king-ly01/lyonex/internal/sandbox"
	"github.com/king-ly01/lyonex/internal/store"
	"github.com/king-ly01/lyonex/internal/ui"
)

var (
	cliDECSTBM = regexp.MustCompile(`\x1b\[[0-9;]*r`)
	cliAltSeq  = []string{"\x1b[?1049h", "\x1b[?1049l", "\x1b[?47h", "\x1b[?47l"}
)

func assertNoForbiddenCLI(t *testing.T, out string) {
	t.Helper()
	if loc := cliDECSTBM.FindString(out); loc != "" {
		t.Fatalf("output contains DECSTBM sequence %q", loc)
	}
	for _, seq := range cliAltSeq {
		if strings.Contains(out, seq) {
			t.Fatalf("output contains alternate-screen sequence %q", seq)
		}
	}
}

func setupEnv(t *testing.T, lang string) (workspace, cfgDir, dataDir string) {
	t.Helper()
	for _, key := range []string{
		"LYONEX_BASE_URL", "LYONEX_MODEL", "LYONEX_API", "LYONEX_API_KEY",
		"OPENAI_BASE_URL", "OPENAI_API_KEY", "DEEPSEEK_API_KEY", "OPENROUTER_API_KEY",
	} {
		t.Setenv(key, "")
	}
	cfgDir = filepath.Join(t.TempDir(), "config")
	dataDir = filepath.Join(t.TempDir(), "data")
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	t.Setenv("XDG_DATA_HOME", dataDir)
	lyonexCfg := filepath.Join(cfgDir, "lyonex")
	if err := os.MkdirAll(lyonexCfg, 0o700); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	if lang != "" {
		if err := os.WriteFile(filepath.Join(lyonexCfg, "language"), []byte(lang+"\n"), 0o600); err != nil {
			t.Fatalf("write language: %v", err)
		}
	}
	workspace = t.TempDir()
	return workspace, cfgDir, dataDir
}

func configureProfile(t *testing.T, baseURL, modelName string) {
	t.Helper()
	t.Setenv("LYONEX_TEST_API_KEY", "test-key")
	pf := &config.ProfilesFile{
		Active: "test",
		Profiles: []config.Profile{
			{
				Name:      "test",
				Provider:  "custom",
				BaseURL:   baseURL,
				Model:     modelName,
				API:       "chat",
				APIKeyEnv: "LYONEX_TEST_API_KEY",
			},
		},
	}
	if err := config.SaveProfiles(pf); err != nil {
		t.Fatalf("SaveProfiles: %v", err)
	}
}

type cliChatServer struct {
	t        *testing.T
	mu       sync.Mutex
	handlers []http.HandlerFunc
	calls    int
	bodies   []map[string]any
	paths    []string
	srv      *httptest.Server
}

func newCLIChatServer(t *testing.T, handlers ...http.HandlerFunc) *cliChatServer {
	t.Helper()
	s := &cliChatServer{t: t, handlers: handlers}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(raw, &parsed)
		s.mu.Lock()
		idx := s.calls
		s.calls++
		s.bodies = append(s.bodies, parsed)
		s.paths = append(s.paths, r.URL.Path)
		var h http.HandlerFunc
		if idx < len(s.handlers) {
			h = s.handlers[idx]
		}
		s.mu.Unlock()
		if h == nil {
			http.Error(w, "unexpected model call", http.StatusInternalServerError)
			return
		}
		h(w, r)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *cliChatServer) URL() string { return s.srv.URL }

func (s *cliChatServer) requestModels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.bodies))
	for _, body := range s.bodies {
		if m, ok := body["model"].(string); ok {
			out = append(out, m)
		}
	}
	return out
}

func (s *cliChatServer) requestPaths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

func sseDelta(content, reasoning string, calls []map[string]any) map[string]any {
	delta := map[string]any{}
	if content != "" {
		delta["content"] = content
	}
	if reasoning != "" {
		delta["reasoning_content"] = reasoning
	}
	if len(calls) > 0 {
		delta["tool_calls"] = calls
	}
	return map[string]any{"choices": []any{map[string]any{"delta": delta}}}
}

func sseHandler(content, reasoning string, calls []model.ToolCall) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		var chunks []map[string]any
		if reasoning != "" {
			chunks = append(chunks, sseDelta("", reasoning, nil))
		}
		if content != "" {
			chunks = append(chunks, sseDelta(content, "", nil))
		}
		if len(calls) > 0 {
			parts := make([]map[string]any, 0, len(calls))
			for i, tc := range calls {
				parts = append(parts, map[string]any{
					"index": i,
					"id":    tc.ID,
					"type":  "function",
					"function": map[string]any{
						"name":      tc.Function.Name,
						"arguments": tc.Function.Arguments,
					},
				})
			}
			chunks = append(chunks, sseDelta("", "", parts))
		}
		for _, chunk := range chunks {
			b, _ := json.Marshal(chunk)
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}
}

func toolCall(id, name, args string) model.ToolCall {
	return model.ToolCall{
		ID:   id,
		Type: "function",
		Function: model.FunctionCall{
			Name:      name,
			Arguments: args,
		},
	}
}

func runHeadlessCLI(t *testing.T, args []string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	term := ui.NewTestTerminal(strings.NewReader(""), &stdout, 80, 24, false)
	code := Run(args, term, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func runInteractiveCLI(t *testing.T, args []string, script string) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	term := ui.NewTestTerminal(strings.NewReader(script), &out, 100, 30, false)
	code := Run(args, term, &out, &stderr)
	return code, out.String(), stderr.String()
}

func TestVersionAndHelp(t *testing.T) {
	var out, stderr bytes.Buffer
	term := ui.NewTestTerminal(strings.NewReader(""), &out, 80, 24, false)
	if code := Run([]string{"--version"}, term, &out, &stderr); code != 0 {
		t.Fatalf("--version exit code = %d, want 0", code)
	}
	wantVersion := fmt.Sprintf("Lyonex %s (%s/%s)", Version, runtime.GOOS, runtime.GOARCH)
	if !strings.Contains(out.String(), wantVersion) {
		t.Fatalf("version output = %q, want %q", out.String(), wantVersion)
	}

	out.Reset()
	term = ui.NewTestTerminal(strings.NewReader(""), &out, 80, 24, false)
	if code := Run([]string{"-v"}, term, &out, &stderr); code != 0 {
		t.Fatalf("-v exit code = %d, want 0", code)
	}
	if !strings.Contains(out.String(), wantVersion) {
		t.Fatalf("-v output = %q, want %q", out.String(), wantVersion)
	}

	for _, flag := range []string{"--help", "-h"} {
		out.Reset()
		stderr.Reset()
		term = ui.NewTestTerminal(strings.NewReader(""), &out, 80, 24, false)
		if code := Run([]string{flag}, term, &out, &stderr); code != 0 {
			t.Fatalf("%s exit code = %d, want 0", flag, code)
		}
		help := out.String()
		for _, want := range []string{"Usage:", "--plan", "--workdir", "--sandbox", "/language", "/cd", "/plugins", "/exit"} {
			if !strings.Contains(help, want) {
				t.Errorf("%s output missing %q", flag, want)
			}
		}
	}
}

func TestHeadlessNoModel(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	code, stdout, stderr := runHeadlessCLI(t, []string{"-p", "hello", "-C", ws})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, i18n.T("en", "no_model_hint")) {
		t.Errorf("stderr missing no_model_hint: %q", stderr)
	}
}

func TestHeadlessToolCallAuto(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	srv := newCLIChatServer(t,
		sseHandler("", "planning", []model.ToolCall{
			toolCall("c1", "write_file", `{"path":"out.txt","content":"hello"}`),
		}),
		sseHandler("file written", "", nil),
	)
	configureProfile(t, srv.URL(), "mock-model")

	code, stdout, stderr := runHeadlessCLI(t, []string{"-p", "write the file", "--auto", "-C", ws})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if stdout != "file written\n" {
		t.Errorf("stdout = %q, want %q", stdout, "file written\n")
	}
	if strings.Contains(stdout, "write_file") || strings.Contains(stdout, "Running tool") {
		t.Errorf("stdout should only contain assistant text: %q", stdout)
	}
	if !strings.Contains(stderr, "write_file") {
		t.Errorf("stderr missing tool notice: %q", stderr)
	}
	data, err := os.ReadFile(filepath.Join(ws, "out.txt"))
	if err != nil {
		t.Fatalf("read out.txt: %v", err)
	}
	if string(data) != "hello" {
		t.Errorf("out.txt = %q, want hello", string(data))
	}
	if srv.calls != 2 {
		t.Errorf("model calls = %d, want 2", srv.calls)
	}
}

func TestHeadlessLandlockReadOnly(t *testing.T) {
	if !sandbox.Supported() {
		t.Skip("Landlock unavailable")
	}
	ws, _, _ := setupEnv(t, "en")
	srv := newCLIChatServer(t, sseHandler("", "", []model.ToolCall{
		toolCall("shell-write", "shell", `{"command":"echo hello > blocked.txt"}`),
	}), sseHandler("done", "", nil))
	configureProfile(t, srv.URL(), "mock-model")
	code, _, stderr := runHeadlessCLI(t, []string{"-C", ws, "--allow-shell", "--sandbox", "read-only", "-p", "write via shell"})
	if code != 0 || len(srv.bodies) != 2 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if result, ok := findToolMessage(srv.bodies[1], "shell-write"); !ok || !strings.Contains(strings.ToLower(result), "permission denied") {
		t.Fatalf("expected Landlock denial, got %q", result)
	}
	if _, err := os.Stat(filepath.Join(ws, "blocked.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected no file, got %v", err)
	}
}

func TestHeadlessQuotaError(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	srv := newCLIChatServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"insufficient quota","code":"insufficient_quota"}}`)
	})
	configureProfile(t, srv.URL(), "mock-model")

	code, stdout, stderr := runHeadlessCLI(t, []string{"-p", "hello", "-C", ws})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	want := i18n.T("en", "quota_error_advice", "insufficient_quota")
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr = %q, want quota advice %q", stderr, want)
	}
}

func TestInteractiveHelpAndExit(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, "/help\r/exit\r")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	for _, want := range []string{
		"Lyonex 0.2.0 · Go",
		"Lyonex Commands",
		"/help",
		"/language",
		"/permissions",
		"/plugins",
		"/status",
		"/exit",
		"Goodbye!",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	assertNoForbiddenCLI(t, out)
}

func TestInteractiveLanguageAndPermissionsAndMode(t *testing.T) {
	ws, _, _ := setupEnv(t, "zh-CN")
	// /language opens picker: zh-CN (selected), down -> zh-TW, enter.
	// Then switch directly to en with an argument.
	script := "/language\r\x1b[B\r/language en\r/exit\r"
	code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, script)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(out, "zh-TW") || !strings.Contains(out, "en (English)") {
		t.Errorf("language output missing expected switches:\n%s", out)
	}
	if got := config.LoadLanguage(); got != "en" {
		t.Errorf("persisted language = %q, want en", got)
	}

	ws2, _, _ := setupEnv(t, "en")
	// scope: Project (index 0); capability: write (down); decision: allow (up from ask).
	script = "/permissions\r\r\x1b[B\r\x1b[A\r/mode\r\x1b[B\r/status\r/exit\r"
	code, out, _ = runInteractiveCLI(t, []string{"-C", ws2}, script)
	if code != 0 {
		t.Fatalf("interactive commands exit code = %d", code)
	}
	for _, want := range []string{
		"Saved permission (project): write = allow",
		"Mode switched to: plan",
		"Lyonex Status",
		"Mode: plan",
		"Permissions: read=allow write=deny shell=deny web=ask mcp=ask",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	permData, err := os.ReadFile(filepath.Join(ws2, ".lyonex", "permissions.json"))
	if err != nil {
		t.Fatalf("read project permissions: %v", err)
	}
	if !strings.Contains(string(permData), `"write": "allow"`) {
		t.Errorf("permissions.json = %q, want write allow", string(permData))
	}

	// Verify Global and Session scopes in /permissions as well.
	// Global (down) -> shell (down x2) -> allow (up from ask).
	// Session (down x2) -> web (down x3) -> deny (down from ask).
	scriptScopes := "/permissions\r\x1b[B\r\x1b[B\x1b[B\r\x1b[A\r" +
		"/permissions\r\x1b[B\x1b[B\r\x1b[B\x1b[B\x1b[B\r\x1b[B\r" +
		"/status\r/exit\r"
	code, out, _ = runInteractiveCLI(t, []string{"-C", ws2}, scriptScopes)
	if code != 0 {
		t.Fatalf("all-scopes exit code = %d", code)
	}
	for _, want := range []string{
		"Saved permission (global): shell = allow",
		"Saved permission (session): web = deny",
		"Permissions: read=allow write=allow shell=allow web=deny mcp=ask",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("all-scopes output missing %q:\n%s", want, out)
		}
	}
	assertNoForbiddenCLI(t, out)
}

func TestInteractiveModelsDiscoveryFallback(t *testing.T) {
	t.Run("models 404 retries v1 models", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		var mu sync.Mutex
		var paths []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			switch r.URL.Path {
			case "/models":
				http.NotFound(w, r)
			case "/v1/models":
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"data":[{"id":"alpha","owned_by":"demo"},{"id":"beta","owned_by":"demo"}]}`)
			default:
				http.Error(w, "unexpected path", http.StatusInternalServerError)
			}
		}))
		defer srv.Close()
		configureProfile(t, srv.URL, "mock-model")

		// /models -> enter selects the first discovered model.
		code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, "/models\r\r/exit\r")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
		}
		if !strings.Contains(out, "Switched model to: alpha") {
			t.Errorf("output missing model switch:\n%s", out)
		}
		mu.Lock()
		gotPaths := append([]string(nil), paths...)
		mu.Unlock()
		if len(gotPaths) < 2 || gotPaths[0] != "/models" || gotPaths[1] != "/v1/models" {
			t.Errorf("requested paths = %v, want [/models /v1/models]", gotPaths)
		}
		pf, err := config.LoadProfiles()
		if err != nil {
			t.Fatalf("LoadProfiles: %v", err)
		}
		active, ok := pf.ActiveProfile()
		if !ok || active.Model != "alpha" {
			t.Errorf("active profile model = %+v, want alpha", active)
		}
	})

	t.Run("both endpoints 404 falls back to preset and manual", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}))
		defer srv.Close()
		configureProfile(t, srv.URL, "mock-model")

		// fallback picker lists current model first; enter selects it.
		code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, "/models\r\r/exit\r")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
		}
		if !strings.Contains(out, "Model discovery unavailable") {
			t.Errorf("output missing fallback notice:\n%s", out)
		}
		if !strings.Contains(out, "Switched model to: mock-model") {
			t.Errorf("output missing fallback model switch:\n%s", out)
		}
	})

	t.Run("custom input and upsert without prior profiles.json", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}))
		defer srv.Close()
		// No profiles.json yet; configured via CLI flags (--base-url + --model).
		// Filter "Custom input" -> Enter -> type "manual-model-v2\r" -> /exit.
		script := "/models\rCustom input\rmanual-model-v2\r/exit\r"
		code, out, stderr := runInteractiveCLI(t, []string{"-C", ws, "--base-url", srv.URL, "--model", "custom-init"}, script)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
		}
		if !strings.Contains(out, "Switched model to: manual-model-v2") {
			t.Errorf("output missing custom model switch:\n%s", out)
		}
		pf, err := config.LoadProfiles()
		if err != nil {
			t.Fatalf("LoadProfiles: %v", err)
		}
		active, ok := pf.ActiveProfile()
		if !ok || active.Model != "manual-model-v2" {
			t.Errorf("active profile after upsert = %+v, want manual-model-v2", active)
		}
	})
}

func TestInteractiveSessionsNewResumeCompact(t *testing.T) {
	t.Run("new and list sessions", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		st, err := store.Open()
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		old, err := st.Create(ws, "old-model", "old session")
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, "/new\r/sessions\r/exit\r")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
		}
		for _, want := range []string{"Started new session:", "Saved Sessions", old.ID, "old session"} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		}
		list, err := st.List()
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(list) < 3 {
			t.Errorf("session count = %d, want at least 3", len(list))
		}
	})

	t.Run("resume via picker", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		st, err := store.Open()
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		old, err := st.Create(ws, "old-model", "resume me")
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := st.AppendMessage(old.ID, model.Message{Role: "user", Content: "hi old"}); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
		if err := st.AppendMessage(old.ID, model.Message{Role: "assistant", Content: "hello old"}); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
		// Startup session is newest and selected; down selects the older session.
		code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, "/resume\r\x1b[B\r/status\r/exit\r")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
		}
		if !strings.Contains(out, "Resumed session: "+old.ID+" (2 messages)") {
			t.Errorf("output missing resume notice:\n%s", out)
		}
		if !strings.Contains(out, "Session: "+old.ID+" (2 messages)") {
			t.Errorf("status did not reflect resumed session:\n%s", out)
		}
	})

	t.Run("resume by id argument", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		st, err := store.Open()
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		old, err := st.Create(ws, "old-model", "direct")
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := st.AppendMessage(old.ID, model.Message{Role: "user", Content: "hello"}); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
		code, out, _ := runInteractiveCLI(t, []string{"-C", ws}, "/resume "+old.ID+"\r/exit\r")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !strings.Contains(out, "Resumed session: "+old.ID+" (1 messages)") {
			t.Errorf("output missing direct resume notice:\n%s", out)
		}
	})

	t.Run("compact with model summary", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		st, err := store.Open()
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		old, err := st.Create(ws, "mock-model", "compact me")
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		msgs := make([]model.Message, 0, 8)
		for i := 0; i < 8; i++ {
			role := "user"
			if i%2 == 1 {
				role = "assistant"
			}
			msgs = append(msgs, model.Message{Role: role, Content: fmt.Sprintf("message %d", i)})
		}
		if err := st.ReplaceMessages(old.ID, msgs); err != nil {
			t.Fatalf("ReplaceMessages: %v", err)
		}
		srv := newCLIChatServer(t, sseHandler("summary from model", "", nil))
		configureProfile(t, srv.URL(), "mock-model")

		code, out, stderr := runInteractiveCLI(t, []string{"-C", ws, "--resume", old.ID}, "/compact\r/exit\r")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
		}
		if !strings.Contains(out, "Compacted session context (8 -> 5 messages).") {
			t.Errorf("output missing compact notice:\n%s", out)
		}
		loaded, err := st.LoadMessages(old.ID)
		if err != nil {
			t.Fatalf("LoadMessages: %v", err)
		}
		if len(loaded) != 5 {
			t.Errorf("stored messages = %d, want 5", len(loaded))
		}
		if len(loaded) > 0 && loaded[0].Role != "system" {
			t.Errorf("first compacted message role = %q, want system", loaded[0].Role)
		}
	})

	t.Run("compact nothing", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		code, out, _ := runInteractiveCLI(t, []string{"-C", ws}, "/compact\r/exit\r")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !strings.Contains(out, "Session is already compact.") {
			t.Errorf("output missing compact-nothing notice:\n%s", out)
		}
	})
}

func TestInteractiveDiffTasksSkillsStatusClear(t *testing.T) {
	t.Run("diff in git repo", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		runGitCmd := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", ws}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v (%s)", args, err, out)
			}
		}
		runGitCmd("init")
		runGitCmd("config", "user.email", "test@example.com")
		runGitCmd("config", "user.name", "Test")
		filePath := filepath.Join(ws, "hello.txt")
		if err := os.WriteFile(filePath, []byte("one\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGitCmd("add", "hello.txt")
		runGitCmd("commit", "-m", "init")
		if err := os.WriteFile(filePath, []byte("two\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out, _ := runInteractiveCLI(t, []string{"-C", ws}, "/diff\r/exit\r")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		for _, want := range []string{"Workspace Git Diff Summary", "hello.txt", "-one", "+two"} {
			if !strings.Contains(out, want) {
				t.Errorf("diff output missing %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "not a git repository") {
			t.Errorf("diff output unexpectedly reports non-git:\n%s", out)
		}
	})

	t.Run("diff clean git repo", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		runGitCmd := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", ws}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v (%s)", args, err, out)
			}
		}
		runGitCmd("init")
		runGitCmd("config", "user.email", "test@example.com")
		runGitCmd("config", "user.name", "Test")
		if err := os.WriteFile(filepath.Join(ws, "clean.txt"), []byte("ok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGitCmd("add", "clean.txt")
		runGitCmd("commit", "-m", "init")
		code, out, _ := runInteractiveCLI(t, []string{"-C", ws}, "/diff\r/exit\r")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !strings.Contains(out, i18n.T("en", "diff_empty")) {
			t.Errorf("clean repo output missing diff_empty:\n%s", out)
		}
	})

	t.Run("diff not a git repo", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		code, out, _ := runInteractiveCLI(t, []string{"-C", ws}, "/diff\r/exit\r")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !strings.Contains(out, "not a git repository") {
			t.Errorf("output missing non-git notice:\n%s", out)
		}
	})

	t.Run("tasks empty and running with interactive inspect and kill", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		srv := newCLIChatServer(t,
			sseHandler("", "", []model.ToolCall{
				toolCall("c1", "background_run", `{"command":"echo task-hello && sleep 30"}`),
			}),
			sseHandler("task started", "", nil),
		)
		configureProfile(t, srv.URL(), "mock-model")
		// /tasks opens SelectOne: Enter selects task-1, Enter selects "Kill task", then /exit.
		script := "start task\r/tasks\r\r\r/exit\r"
		code, out, stderr := runInteractiveCLI(t, []string{"-C", ws, "--auto"}, script)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
		}
		for _, want := range []string{"task started", "Background Tasks", "task-1", "sleep 30", "killed task-1"} {
			if !strings.Contains(out, want) {
				t.Errorf("tasks output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("tasks empty", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		code, out, _ := runInteractiveCLI(t, []string{"-C", ws}, "/tasks\r/exit\r")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !strings.Contains(out, "No background tasks.") {
			t.Errorf("output missing empty tasks notice:\n%s", out)
		}
	})

	t.Run("skills status clear", func(t *testing.T) {
		ws, _, _ := setupEnv(t, "en")
		skillDir := filepath.Join(ws, ".lyonex", "skills", "demo")
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatal(err)
		}
		skillFile := filepath.Join(skillDir, "SKILL.md")
		if err := os.WriteFile(skillFile, []byte("---\nname: demo-skill\ndescription: Demo helper\n---\nDo demo work.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		configureProfile(t, "https://example.invalid/v1", "mock-model")
		script := "/skills\r/status\r/clear\r/exit\r"
		code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, script)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
		}
		for _, want := range []string{
			"Loaded Skills",
			"demo-skill",
			"Demo helper",
			"Lyonex Status",
			"Model: mock-model",
			"Workspace: " + ws,
			"Mode: auto",
			"Language: en",
			"Session:",
			"Tokens:",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		}
		if !strings.Contains(out, "\x1b[H\x1b[2J") {
			t.Errorf("clear did not emit clear sequence: %q", out)
		}
		if count := strings.Count(out, "Lyonex 0.2.0 · Go"); count < 2 {
			t.Errorf("banner count = %d, want at least 2 after clear", count)
		}
		assertNoForbiddenCLI(t, out)
	})
}

func TestInteractiveConnect(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	script := "/connect\r" +
		"\r" +
		"demo\r" +
		"https://example.invalid/v1/chat/completions/\r" +
		"\r" +
		"demo-model\r" +
		"test-key\r" +
		"/exit\r"
	code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, script)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(out, `Saved profile "demo" (https://example.invalid/v1 / demo-model)`) {
		t.Errorf("output missing saved profile notice:\n%s", out)
	}
	if strings.Contains(out, "test-key") {
		t.Errorf("secret key leaked into output:\n%s", out)
	}
	pf, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles: %v", err)
	}
	active, ok := pf.ActiveProfile()
	if !ok {
		t.Fatal("no active profile after /connect")
	}
	if active.Name != "demo" || active.Provider != "openai" || active.BaseURL != "https://example.invalid/v1" || active.Model != "demo-model" || active.API != "chat" {
		t.Errorf("saved profile = %+v", active)
	}
	if got := config.ResolveAPIKey(*active); got != "test-key" {
		t.Errorf("resolved API key = %q, want saved key", got)
	}
	assertNoForbiddenCLI(t, out)
}

func TestInteractiveChatToolApproval(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	srv := newCLIChatServer(t,
		sseHandler("", "", []model.ToolCall{
			toolCall("c1", "write_file", `{"path":"approved.txt","content":"approved"}`),
		}),
		sseHandler("approved done", "", nil),
	)
	configureProfile(t, srv.URL(), "mock-model")

	// y approves the tool once; the next prompt reads /exit.
	code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, "write it\ry/exit\r")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(out, "approved.txt") {
		t.Errorf("approval prompt missing argument preview:\n%s", out)
	}
	if !strings.Contains(out, "allow once: write_file") {
		t.Errorf("approval summary missing:\n%s", out)
	}
	if !strings.Contains(out, "approved done") {
		t.Errorf("assistant response missing:\n%s", out)
	}
	data, err := os.ReadFile(filepath.Join(ws, "approved.txt"))
	if err != nil {
		t.Fatalf("read approved.txt: %v", err)
	}
	if string(data) != "approved" {
		t.Errorf("approved.txt = %q, want approved", string(data))
	}
	assertNoForbiddenCLI(t, out)
}

func TestInteractiveRecoverableToolError(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	if err := os.WriteFile(filepath.Join(ws, "fallback.txt"), []byte("ok-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := newCLIChatServer(t,
		sseHandler("", "", []model.ToolCall{
			toolCall("c1", "read_file", `{"path":"missing.txt"}`),
		}),
		sseHandler("", "", []model.ToolCall{
			toolCall("c2", "read_file", `{"path":"fallback.txt"}`),
		}),
		sseHandler("Recovered via fallback.txt", "", nil),
	)
	configureProfile(t, srv.URL(), "mock-model")

	code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, "read missing and fallback\r/exit\r")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(out, "Recovered via fallback.txt") {
		t.Errorf("output missing recovered response:\n%s", out)
	}
	if !strings.Contains(out, "read_file") {
		t.Errorf("output missing tool notice:\n%s", out)
	}
	if srv.calls != 3 {
		t.Errorf("model calls = %d, want 3", srv.calls)
	}
	assertNoForbiddenCLI(t, out)
}

func TestInteractiveQuotaErrorKeepsREPL(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	srv := newCLIChatServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"insufficient quota","code":"insufficient_quota"}}`)
	})
	configureProfile(t, srv.URL(), "mock-model")

	code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, "hello\r/exit\r")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	want := i18n.T("en", "quota_error_advice", "insufficient_quota")
	if !strings.Contains(out, want) {
		t.Errorf("output missing quota advice %q:\n%s", want, out)
	}
	if !strings.Contains(out, "Goodbye!") {
		t.Errorf("REPL did not continue to /exit:\n%s", out)
	}
}

func TestInteractiveMemoryAndPinPickers(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	script := "/remember\rbuild\ruse make\rgo, ci\r/memory ci\r/forget\r\r/memory\r" +
		"/pin first\r/pin second\r/unpin\r\x1b[B\r/exit\r"
	code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, script)
	if code != 0 || !strings.Contains(out, "[build] (tags: go, ci): use make") || !strings.Contains(out, "(no matching memories)") {
		t.Fatalf("code=%d %s %s", code, out, stderr)
	}
	if pins, err := config.LoadPinned(); err != nil || len(pins) != 1 || pins[0] != "first" {
		t.Fatalf("unexpected pins: %v %v", pins, err)
	}
}

func TestExportRejectsSymlinkParent(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, "/export link/session.md\r/exit\r")
	if code != 0 || !strings.Contains(out, "symlink") {
		t.Fatalf("code=%d %s %s", code, out, stderr)
	}
	if _, err := os.Stat(filepath.Join(outside, "session.md")); !os.IsNotExist(err) {
		t.Fatalf("expected no export outside the workspace, got %v", err)
	}
}

func TestUpdateRejectsInvalidOrOlderTags(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	oldURL, oldPath := releaseAPIURL, executablePath
	t.Cleanup(func() { releaseAPIURL, executablePath = oldURL, oldPath })
	executablePath = func() (string, error) { return filepath.Join(ws, "missing"), nil }
	for tag, want := range map[string]string{"v0.1.9": "newer than release", "v0.2.0": "up to date", "v0.2.invalid": "invalid release version", "v0.10.0": "has no lyonex-"} {
		t.Run(tag, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"tag_name":%q}`, tag)
			}))
			defer srv.Close()
			releaseAPIURL = srv.URL
			code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, "/update apply\r/exit\r")
			if code != 0 || !strings.Contains(out, want) {
				t.Fatalf("code=%d %s %s", code, out, stderr)
			}
		})
	}
}

func TestInteractiveNoModelHint(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	code, out, _ := runInteractiveCLI(t, []string{"-C", ws}, "hello\r/exit\r")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !strings.Contains(out, i18n.T("en", "no_model_hint")) {
		t.Errorf("output missing no_model_hint:\n%s", out)
	}
	if !strings.Contains(out, "Goodbye!") {
		t.Errorf("REPL did not continue to /exit:\n%s", out)
	}
}

func TestMCPFailureIsNonFatal(t *testing.T) {
	ws, cfgDir, _ := setupEnv(t, "en")
	lyonexCfg := filepath.Join(cfgDir, "lyonex")
	if err := os.WriteFile(filepath.Join(lyonexCfg, "mcp.json"), []byte(`{"mcpServers":{"broken":{"command":"/nonexistent/lyonex-mcp-test"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var code int
	var out, stderr string
	go func() {
		code, out, stderr = runInteractiveCLI(t, []string{"-C", ws}, "/exit\r")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("interactive run did not finish with broken MCP server")
	}
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !strings.Contains(stderr, "MCP server") {
		t.Errorf("stderr missing MCP warning: %q", stderr)
	}
	if !strings.Contains(out, "Goodbye!") {
		t.Errorf("output missing goodbye:\n%s", out)
	}
}

func TestInteractiveSigintCancelsTurnOnly(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	started := make(chan struct{})
	reqCanceled := make(chan struct{})
	srv := newCLIChatServer(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(reqCanceled)
	})
	configureProfile(t, srv.URL(), "mock-model")

	pr, pw := io.Pipe()
	var out, stderr bytes.Buffer
	term := ui.NewTestTerminal(pr, &out, 100, 30, false)

	done := make(chan int, 1)
	go func() {
		done <- Run([]string{"-C", ws}, term, &out, &stderr)
	}()

	if _, err := io.WriteString(pw, "long turn\r"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("model turn did not start")
	}

	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatalf("send SIGINT: %v", err)
	}

	select {
	case <-reqCanceled:
	case <-time.After(5 * time.Second):
		t.Fatal("request context was not canceled by SIGINT")
	}
	if _, err := io.WriteString(pw, "/exit\r"); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close()

	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("REPL did not exit after SIGINT + /exit")
	}

	got := out.String()
	if !strings.Contains(got, i18n.T("en", "cancelled")) {
		t.Errorf("output missing localized cancelled notice:\n%s", got)
	}
	if !strings.Contains(got, i18n.T("en", "goodbye")) {
		t.Errorf("REPL did not return to prompt after SIGINT:\n%s", got)
	}
}

func TestFlagsContinuePlanAndOverrides(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	st, err := store.Open()
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	prev, err := st.Create(ws, "prev-model", "earlier")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := st.AppendMessage(prev.ID, model.Message{Role: "user", Content: "prior message"}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	srv := newCLIChatServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"from responses\"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":2,\"total_tokens\":5}}}\n\n")
	})

	code, stdout, stderr := runHeadlessCLI(t, []string{
		"--continue",
		"--plan",
		"--allow-write",
		"--allow-shell",
		"--allow-web",
		"--show-thinking",
		"-m", "override-model",
		"--base-url", srv.URL(),
		"--api", "responses",
		"--workdir", ws,
		"--prompt", "check continue",
	})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if stdout != "from responses\n" {
		t.Errorf("stdout = %q, want %q", stdout, "from responses\n")
	}
	if paths := srv.requestPaths(); len(paths) != 1 || paths[0] != "/responses" {
		t.Errorf("requestPaths = %v, want [/responses]", paths)
	}
	if models := srv.requestModels(); len(models) != 1 || models[0] != "override-model" {
		t.Errorf("requestModels = %v, want [override-model]", models)
	}
	msgs, err := st.LoadMessages(prev.ID)
	if err != nil {
		t.Fatalf("LoadMessages: %v", err)
	}
	if len(msgs) != 3 {
		t.Errorf("continued session message count = %d, want 3", len(msgs))
	}
}

func TestInteractiveLanguageUpdatesClientLang(t *testing.T) {
	ws, _, _ := setupEnv(t, "en")
	srv := newCLIChatServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"insufficient quota","code":"insufficient_quota"}}`)
	})
	configureProfile(t, srv.URL(), "mock-model")

	code, out, stderr := runInteractiveCLI(t, []string{"-C", ws}, "/lang ja\rhello\r/exit\r")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	wantQuotaJA := i18n.T("ja", "quota_error_advice", "insufficient_quota")
	if !strings.Contains(out, wantQuotaJA) {
		t.Errorf("output missing Japanese quota advice %q:\n%s", wantQuotaJA, out)
	}
	if !strings.Contains(out, i18n.T("ja", "goodbye")) {
		t.Errorf("output missing Japanese goodbye:\n%s", out)
	}
}

func TestInteractiveCDReloadsProjectPermissions(t *testing.T) {
	ws1, _, _ := setupEnv(t, "en")
	ws2 := t.TempDir()
	pm2, err := permissions.NewManager(ws2, permissions.CLIOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pm2.SetRule(permissions.ScopeProject, permissions.CapWrite, permissions.Deny); err != nil {
		t.Fatal(err)
	}
	configureProfile(t, "https://example.invalid/v1", "mock-model")

	script := "/status\r/cd " + ws2 + "\r/status\r/exit\r"
	code, out, stderr := runInteractiveCLI(t, []string{"-C", ws1}, script)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(out, "Workspace switched to: "+ws2) {
		t.Fatalf("missing workspace switch output:\n%s", out)
	}
	if !strings.Contains(out, "Workspace: "+ws2) {
		t.Fatalf("status after /cd did not update workspace:\n%s", out)
	}
	if !strings.Contains(out, "write=deny") {
		t.Fatalf("permissions after /cd did not reload write=deny from ws2:\n%s", out)
	}
}
