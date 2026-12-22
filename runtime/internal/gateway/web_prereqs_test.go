package gateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/gateway"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	authdefault "github.com/king-ly01/lyon-core/internal/plugins/auth/default"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func newWebPrereqTestServer(t *testing.T, webDir string, corsOrigins []string) (*httptest.Server, *memory.Store, *s3.MemoryArtifactStore, *authdefault.Provider, *gateway.ControlPlane) {
	t.Helper()
	repo := memory.New()
	cache := rediscache.NewMemoryCache()
	artifacts := s3.NewMemoryArtifactStore("http://memory-s3.local/bucket")
	authProv := authdefault.New(authdefault.Config{
		JWTSecret: "test-web-prereqs-jwt-secret",
		Repo:      repo,
	})
	sbox, err := secretbox.New("test-web-prereqs-credential-key")
	if err != nil {
		t.Fatalf("secretbox.New: %v", err)
	}
	cp := gateway.NewControlPlane(gateway.Config{
		PublicAddr:           "disabled",
		InternalAIAddr:       "disabled",
		TunnelGRPCAddr:       "127.0.0.1:0",
		RelayGRPCAddr:        "disabled",
		WebDir:               webDir,
		CORSAllowedOrigins:   corsOrigins,
		AllowUnpairedForTest: true,
		SecretBox:            sbox,
		Repo:                 repo,
		Auth:                 authProv,
		Cache:                cache,
		Artifacts:            artifacts,
	})
	if err := cp.Start(context.Background()); err != nil {
		t.Fatalf("start control plane: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = cp.Shutdown(ctx)
	})
	srv := httptest.NewServer(cp.Public.Handler())
	t.Cleanup(srv.Close)
	return srv, repo, artifacts, authProv, cp
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestPR5_CookieAuth_BearerPrecedence_CookieOnly_And_Logout(t *testing.T) {
	srv, _, _, authProv, _ := newWebPrereqTestServer(t, "", nil)
	client := &http.Client{Timeout: 5 * time.Second}

	// 1. Capabilities advertises features.cookie_auth = true
	aliceTok, err := authProv.IssueHumanToken("u_alice", "user", time.Hour)
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	capReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/capabilities", nil)
	capReq.Header.Set("Authorization", "Bearer "+aliceTok)
	capResp, err := client.Do(capReq)
	if err != nil {
		t.Fatalf("capabilities req: %v", err)
	}
	var capBody struct {
		Features map[string]bool `json:"features"`
	}
	_ = json.NewDecoder(capResp.Body).Decode(&capBody)
	capResp.Body.Close()
	if capResp.StatusCode != http.StatusOK || !capBody.Features["cookie_auth"] {
		t.Fatalf("expected cookie_auth=true in capabilities, status=%d features=%+v", capResp.StatusCode, capBody.Features)
	}

	// 2. Register with default payload sets HttpOnly SameSite=Lax cookie AND keeps token in body
	regReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/auth/register", strings.NewReader(`{"username":"webalice","password":"Password123!"}`))
	regReq.Header.Set("Content-Type", "application/json")
	regReq.Header.Set("X-Forwarded-Proto", "https")
	regResp, err := client.Do(regReq)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	rawReg, _ := io.ReadAll(regResp.Body)
	regResp.Body.Close()
	if regResp.StatusCode != http.StatusCreated {
		t.Fatalf("register status=%d body=%s", regResp.StatusCode, rawReg)
	}
	var regJSON map[string]any
	_ = json.Unmarshal(rawReg, &regJSON)
	regTok, _ := regJSON["token"].(string)
	if regTok == "" {
		t.Fatalf("expected default register to include token in JSON body: %s", rawReg)
	}
	regCookie := findCookie(regResp.Cookies(), "lyon_session")
	if regCookie == nil {
		t.Fatalf("expected lyon_session Set-Cookie on register")
	}
	if !regCookie.HttpOnly || regCookie.SameSite != http.SameSiteLaxMode || !regCookie.Secure || regCookie.Path != "/" || regCookie.MaxAge <= 0 {
		t.Fatalf("unexpected cookie attributes: %+v", regCookie)
	}
	if regCookie.Value != regTok {
		t.Fatalf("cookie value does not match issued token")
	}

	// 3. Register with cookie_only=true omits token from JSON body
	coRegReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/auth/register", strings.NewReader(`{"username":"cookiebob","password":"Password123!","cookie_only":true}`))
	coRegReq.Header.Set("Content-Type", "application/json")
	coRegResp, err := client.Do(coRegReq)
	if err != nil {
		t.Fatalf("cookie_only register: %v", err)
	}
	rawCOReg, _ := io.ReadAll(coRegResp.Body)
	coRegResp.Body.Close()
	if coRegResp.StatusCode != http.StatusCreated {
		t.Fatalf("cookie_only register status=%d body=%s", coRegResp.StatusCode, rawCOReg)
	}
	var coRegJSON map[string]any
	_ = json.Unmarshal(rawCOReg, &coRegJSON)
	if _, hasToken := coRegJSON["token"]; hasToken {
		t.Fatalf("expected token to be omitted when cookie_only=true, got %s", rawCOReg)
	}
	bobCookie := findCookie(coRegResp.Cookies(), "lyon_session")
	if bobCookie == nil || bobCookie.Value == "" || bobCookie.Secure {
		t.Fatalf("expected non-empty non-secure cookie on plain HTTP, got %+v", bobCookie)
	}

	// 4. Login with cookie_only=true sets cookie and omits token
	loginReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/auth/login", strings.NewReader(`{"username":"cookiebob","password":"Password123!","cookie_only":true}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginResp, err := client.Do(loginReq)
	if err != nil {
		t.Fatalf("cookie_only login: %v", err)
	}
	rawLogin, _ := io.ReadAll(loginResp.Body)
	loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("cookie_only login status=%d body=%s", loginResp.StatusCode, rawLogin)
	}
	var loginJSON map[string]any
	_ = json.Unmarshal(rawLogin, &loginJSON)
	if _, hasToken := loginJSON["token"]; hasToken {
		t.Fatalf("expected login token omitted when cookie_only=true, got %s", rawLogin)
	}
	loginCookie := findCookie(loginResp.Cookies(), "lyon_session")
	if loginCookie == nil || loginCookie.Value == "" {
		t.Fatalf("expected lyon_session cookie on login")
	}

	// 5. Cookie authenticates GET /v1/auth/me without Authorization header
	meReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/auth/me", nil)
	meReq.AddCookie(&http.Cookie{Name: "lyon_session", Value: loginCookie.Value})
	meResp, err := client.Do(meReq)
	if err != nil {
		t.Fatalf("cookie auth/me: %v", err)
	}
	rawMe, _ := io.ReadAll(meResp.Body)
	meResp.Body.Close()
	if meResp.StatusCode != http.StatusOK || !strings.Contains(string(rawMe), `"username":"cookiebob"`) {
		t.Fatalf("expected cookiebob identity via cookie, got %d %s", meResp.StatusCode, rawMe)
	}

	// 6. Bearer ALWAYS takes priority over Cookie (even on POST without CSRF headers)
	bothReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/auth/me", nil)
	bothReq.Header.Set("Authorization", "Bearer "+regTok)
	bothReq.AddCookie(&http.Cookie{Name: "lyon_session", Value: loginCookie.Value})
	bothResp, err := client.Do(bothReq)
	if err != nil {
		t.Fatalf("bearer precedence: %v", err)
	}
	rawBoth, _ := io.ReadAll(bothResp.Body)
	bothResp.Body.Close()
	if bothResp.StatusCode != http.StatusOK || !strings.Contains(string(rawBoth), `"username":"webalice"`) {
		t.Fatalf("expected Bearer (webalice) to take priority over Cookie (cookiebob), got %d %s", bothResp.StatusCode, rawBoth)
	}

	// Bearer POST without Origin or Sec-Fetch-Site must succeed even if cookie is also attached
	bearerPost, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/sessions", strings.NewReader(`{"execution_kind":"NONE"}`))
	bearerPost.Header.Set("Content-Type", "application/json")
	bearerPost.Header.Set("Authorization", "Bearer "+regTok)
	bearerPost.AddCookie(&http.Cookie{Name: "lyon_session", Value: loginCookie.Value})
	bpResp, err := client.Do(bearerPost)
	if err != nil {
		t.Fatalf("bearer post: %v", err)
	}
	bpResp.Body.Close()
	if bpResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected Bearer POST to succeed without CSRF headers, got %d", bpResp.StatusCode)
	}

	// 7. Cookie-only logout revokes DB token AND clears cookie
	logoutReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/auth/logout", nil)
	logoutReq.AddCookie(&http.Cookie{Name: "lyon_session", Value: loginCookie.Value})
	logoutReq.Header.Set("Origin", srv.URL)
	logoutReq.Header.Set("Sec-Fetch-Site", "same-origin")
	logoutResp, err := client.Do(logoutReq)
	if err != nil {
		t.Fatalf("cookie logout: %v", err)
	}
	logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 on cookie logout, got %d", logoutResp.StatusCode)
	}
	cleared := findCookie(logoutResp.Cookies(), "lyon_session")
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("expected MaxAge<0 clear cookie on logout, got %+v", cleared)
	}

	// Revoked token must fail both as Cookie and as Bearer
	afterReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/auth/me", nil)
	afterReq.AddCookie(&http.Cookie{Name: "lyon_session", Value: loginCookie.Value})
	afterResp, _ := client.Do(afterReq)
	afterResp.Body.Close()
	if afterResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after cookie logout, got %d", afterResp.StatusCode)
	}
	afterBearerReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/auth/me", nil)
	afterBearerReq.Header.Set("Authorization", "Bearer "+loginCookie.Value)
	afterBearerResp, _ := client.Do(afterBearerReq)
	afterBearerResp.Body.Close()
	if afterBearerResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked cookie token used as Bearer, got %d", afterBearerResp.StatusCode)
	}
}

func TestPR5_CookieCSRFGuard(t *testing.T) {
	allowedDevOrigin := "http://localhost:5173"
	srv, _, _, _, _ := newWebPrereqTestServer(t, "", []string{allowedDevOrigin})
	client := &http.Client{Timeout: 5 * time.Second}

	regReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/auth/register", strings.NewReader(`{"username":"csrfuser","password":"Password123!","cookie_only":true}`))
	regReq.Header.Set("Content-Type", "application/json")
	regResp, err := client.Do(regReq)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	regResp.Body.Close()
	cookie := findCookie(regResp.Cookies(), "lyon_session")
	if cookie == nil {
		t.Fatalf("missing session cookie")
	}

	cases := []struct {
		name           string
		origin         string
		referer        string
		secFetchSite   string
		expectedStatus int
	}{
		{
			name:           "missing both Origin and Sec-Fetch-Site blocked",
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "missing Origin and Sec-Fetch-Site even with same-origin Referer blocked",
			referer:        srv.URL + "/chat",
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "cross-site Sec-Fetch-Site blocked",
			origin:         "https://evil.example",
			secFetchSite:   "cross-site",
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "same-site Sec-Fetch-Site blocked",
			origin:         srv.URL,
			secFetchSite:   "same-site",
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "same-origin Sec-Fetch-Site with mismatched Origin blocked",
			origin:         "https://evil.example",
			secFetchSite:   "same-origin",
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "same-origin Sec-Fetch-Site with mismatched Referer blocked",
			referer:        "https://evil.example/page",
			secFetchSite:   "same-origin",
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "Origin null blocked",
			origin:         "null",
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "same-origin Origin + Sec-Fetch-Site same-origin allowed",
			origin:         srv.URL,
			secFetchSite:   "same-origin",
			expectedStatus: http.StatusCreated,
		},
		{
			name:           "same-origin Origin + Sec-Fetch-Site none allowed",
			origin:         srv.URL,
			secFetchSite:   "none",
			expectedStatus: http.StatusCreated,
		},
		{
			name:           "same-origin Sec-Fetch-Site + same-origin Referer fallback allowed",
			referer:        srv.URL + "/bots/1",
			secFetchSite:   "same-origin",
			expectedStatus: http.StatusCreated,
		},
		{
			name:           "allowed dev CORS Origin without Sec-Fetch-Site allowed",
			origin:         allowedDevOrigin,
			expectedStatus: http.StatusCreated,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/sessions", strings.NewReader(`{"execution_kind":"NONE"}`))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: "lyon_session", Value: cookie.Value})
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.referer != "" {
				req.Header.Set("Referer", tc.referer)
			}
			if tc.secFetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tc.secFetchSite)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("request error: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != tc.expectedStatus {
				t.Fatalf("status=%d want=%d body=%s", resp.StatusCode, tc.expectedStatus, body)
			}
		})
	}
}

func TestPR5_OAuthWebCallbackRedirectAndGitHubCookie(t *testing.T) {
	oauthUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "mock_google_tok"})
		case "/userinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sub":                "g_sub_1",
				"email":              "webuser@example.com",
				"name":               "Web User",
				"preferred_username": "webuser",
			})
		case "/login/oauth/access_token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "gho_web_tok", "scope": "read:user"})
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 999, "login": "ghweb", "name": "GH Web", "email": "gh@example.com"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer oauthUpstream.Close()

	t.Setenv("GOOGLE_CLIENT_ID", "g_cid")
	t.Setenv("GOOGLE_CLIENT_SECRET", "g_sec")
	t.Setenv("GOOGLE_AUTH_URL", oauthUpstream.URL+"/auth")
	t.Setenv("GOOGLE_TOKEN_URL", oauthUpstream.URL+"/token")
	t.Setenv("GOOGLE_USERINFO_URL", oauthUpstream.URL+"/userinfo")
	t.Setenv("GITHUB_CLIENT_ID", "gh_cid")
	t.Setenv("GITHUB_BASE_URL", oauthUpstream.URL)
	t.Setenv("GITHUB_API_BASE_URL", oauthUpstream.URL)

	srv, _, _, _, _ := newWebPrereqTestServer(t, "", nil)
	noRedirectClient := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. OAuth start with device_name="web" -> callback redirects 302 to "/" with Set-Cookie
	startReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/auth/oauth/google/start", strings.NewReader(`{"device_name":"web"}`))
	startReq.Header.Set("Content-Type", "application/json")
	startResp, err := noRedirectClient.Do(startReq)
	if err != nil {
		t.Fatalf("oauth start: %v", err)
	}
	var startBody struct {
		State string `json:"state"`
	}
	_ = json.NewDecoder(startResp.Body).Decode(&startBody)
	startResp.Body.Close()
	if startResp.StatusCode != http.StatusOK || startBody.State == "" {
		t.Fatalf("unexpected oauth start: %d %+v", startResp.StatusCode, startBody)
	}

	cbURL := srv.URL + "/v1/auth/oauth/google/callback?state=" + url.QueryEscape(startBody.State) + "&code=authcode123"
	cbResp, err := noRedirectClient.Get(cbURL)
	if err != nil {
		t.Fatalf("oauth callback: %v", err)
	}
	cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusFound || cbResp.Header.Get("Location") != "/" {
		t.Fatalf("expected 302 redirect to / for web oauth callback, got %d location=%q", cbResp.StatusCode, cbResp.Header.Get("Location"))
	}
	webCookie := findCookie(cbResp.Cookies(), "lyon_session")
	if webCookie == nil || webCookie.Value == "" || !webCookie.HttpOnly {
		t.Fatalf("expected HttpOnly lyon_session cookie on web oauth redirect, got %+v", webCookie)
	}

	// 2. GitHub device poll sets Set-Cookie AND preserves token in response body
	ghReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/auth/github/poll", strings.NewReader(`{"device_code":"dev_xyz"}`))
	ghReq.Header.Set("Content-Type", "application/json")
	ghResp, err := noRedirectClient.Do(ghReq)
	if err != nil {
		t.Fatalf("github poll: %v", err)
	}
	rawGH, _ := io.ReadAll(ghResp.Body)
	ghResp.Body.Close()
	if ghResp.StatusCode != http.StatusOK || !strings.Contains(string(rawGH), `"token":`) {
		t.Fatalf("expected github poll token, got %d %s", ghResp.StatusCode, rawGH)
	}
	if findCookie(ghResp.Cookies(), "lyon_session") == nil {
		t.Fatalf("expected lyon_session cookie on github poll")
	}
}

func TestPR5_SPAHosting_And_UnknownAPI404JSON(t *testing.T) {
	parentDir := t.TempDir()
	webDir := filepath.Join(parentDir, "web")
	assetsDir := filepath.Join(webDir, "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatalf("mkdir webDir: %v", err)
	}
	secretFile := filepath.Join(parentDir, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("TOP_SECRET"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("<!doctype html><html><body>Lyon Bruv SPA</body></html>"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "app.hash123.js"), []byte("console.log('lyon bruv');"), 0o644); err != nil {
		t.Fatalf("write asset: %v", err)
	}
	// Symlink inside webDir pointing outside webDir must be rejected
	_ = os.Symlink(secretFile, filepath.Join(webDir, "escape.txt"))

	srv, _, _, authProv, _ := newWebPrereqTestServer(t, webDir, nil)
	client := &http.Client{Timeout: 5 * time.Second}

	// 1. Root serves index.html with no-cache + strict security headers
	resp, err := client.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Lyon Bruv SPA") {
		t.Fatalf("GET / = %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("index Cache-Control = %q, want no-cache", resp.Header.Get("Cache-Control"))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		resp.Header.Get("X-Frame-Options") != "DENY" ||
		resp.Header.Get("Referrer-Policy") != "strict-origin-when-cross-origin" ||
		resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("missing security headers on index.html: %+v", resp.Header)
	}

	// 2. Client-side route falls back to index.html
	spaResp, err := client.Get(srv.URL + "/bots/main/chat")
	if err != nil {
		t.Fatalf("GET /bots/main/chat: %v", err)
	}
	spaBody, _ := io.ReadAll(spaResp.Body)
	spaResp.Body.Close()
	if spaResp.StatusCode != http.StatusOK || !strings.Contains(string(spaBody), "Lyon Bruv SPA") {
		t.Fatalf("SPA fallback failed: %d %s", spaResp.StatusCode, spaBody)
	}

	// 3. /assets/* served with immutable cache header
	assetResp, err := client.Get(srv.URL + "/assets/app.hash123.js")
	if err != nil {
		t.Fatalf("GET asset: %v", err)
	}
	assetBody, _ := io.ReadAll(assetResp.Body)
	assetResp.Body.Close()
	if assetResp.StatusCode != http.StatusOK || !strings.Contains(string(assetBody), "lyon bruv") {
		t.Fatalf("asset response: %d %s", assetResp.StatusCode, assetBody)
	}
	if assetResp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("asset Cache-Control = %q", assetResp.Header.Get("Cache-Control"))
	}

	// 4. Missing /assets/* returns 404 JSON (not index.html)
	missAssetResp, _ := client.Get(srv.URL + "/assets/does-not-exist.js")
	missAssetBody, _ := io.ReadAll(missAssetResp.Body)
	missAssetResp.Body.Close()
	if missAssetResp.StatusCode != http.StatusNotFound || strings.Contains(string(missAssetBody), "Lyon Bruv SPA") {
		t.Fatalf("missing asset should 404 JSON, got %d %s", missAssetResp.StatusCode, missAssetBody)
	}

	// 5. Unknown /v1/unknown returns 404 JSON when authenticated (NEVER index.html)
	tok, _ := authProv.IssueHumanToken("u_alice", "user", time.Hour)
	unkReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/unknown", nil)
	unkReq.Header.Set("Authorization", "Bearer "+tok)
	unkResp, err := client.Do(unkReq)
	if err != nil {
		t.Fatalf("GET /v1/unknown: %v", err)
	}
	unkBody, _ := io.ReadAll(unkResp.Body)
	unkResp.Body.Close()
	if unkResp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /v1/unknown = %d, want 404 (body=%s)", unkResp.StatusCode, unkBody)
	}
	if !strings.HasPrefix(unkResp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("GET /v1/unknown Content-Type = %q, want application/json", unkResp.Header.Get("Content-Type"))
	}
	var errBody gateway.APIError
	if err := json.Unmarshal(unkBody, &errBody); err != nil || errBody.Code != "NOT_FOUND" {
		t.Fatalf("GET /v1/unknown body = %s, want NOT_FOUND APIError", unkBody)
	}

	// 6. Reserved endpoints (/healthz, /install.sh, /admin/unknown) never fall back to index.html
	hzResp, _ := client.Get(srv.URL + "/healthz")
	hzBody, _ := io.ReadAll(hzResp.Body)
	hzResp.Body.Close()
	if hzResp.StatusCode != http.StatusOK || !strings.Contains(string(hzBody), `"status":"ok"`) {
		t.Fatalf("/healthz broken with webDir: %d %s", hzResp.StatusCode, hzBody)
	}
	admReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/admin/unknown", nil)
	admReq.Header.Set("Authorization", "Bearer "+tok)
	admResp, _ := client.Do(admReq)
	admBody, _ := io.ReadAll(admResp.Body)
	admResp.Body.Close()
	if admResp.StatusCode != http.StatusNotFound || !strings.HasPrefix(admResp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("/admin/unknown expected 404 JSON, got %d %q %s", admResp.StatusCode, admResp.Header.Get("Content-Type"), admBody)
	}

	// 7. Path traversal & symlink escape NEVER leak files outside webDir
	for _, badPath := range []string{"/%2e%2e/secret.txt", "/assets/%2e%2e/%2e%2e/secret.txt", "/escape.txt"} {
		tResp, err := client.Get(srv.URL + badPath)
		if err != nil {
			t.Fatalf("traversal req %s: %v", badPath, err)
		}
		tBody, _ := io.ReadAll(tResp.Body)
		tResp.Body.Close()
		if strings.Contains(string(tBody), "TOP_SECRET") {
			t.Fatalf("SECURITY: path %s leaked secret file!", badPath)
		}
	}
}

func TestPR5_CORSExactAllowlist(t *testing.T) {
	// Include "*" in config to prove it is strictly ignored (never returned with credentials).
	srv, _, _, _, _ := newWebPrereqTestServer(t, "", []string{"http://localhost:5173", "*"})
	client := &http.Client{Timeout: 5 * time.Second}

	// 1. Exact allowed origin on OPTIONS preflight -> 204 + credentials + Vary: Origin
	preReq, _ := http.NewRequest(http.MethodOptions, srv.URL+"/v1/bots", nil)
	preReq.Header.Set("Origin", "http://localhost:5173")
	preReq.Header.Set("Access-Control-Request-Method", "POST")
	preResp, err := client.Do(preReq)
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	preResp.Body.Close()
	if preResp.StatusCode != http.StatusNoContent {
		t.Fatalf("allowed preflight status = %d, want 204", preResp.StatusCode)
	}
	if preResp.Header.Get("Access-Control-Allow-Origin") != "http://localhost:5173" {
		t.Fatalf("ACAO = %q, want http://localhost:5173", preResp.Header.Get("Access-Control-Allow-Origin"))
	}
	if preResp.Header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("ACAC = %q, want true", preResp.Header.Get("Access-Control-Allow-Credentials"))
	}
	if !strings.Contains(strings.Join(preResp.Header.Values("Vary"), ","), "Origin") {
		t.Fatalf("expected Vary: Origin, got %v", preResp.Header.Values("Vary"))
	}

	// 2. Disallowed origin on GET and OPTIONS -> NEVER returns ACAO or "*"
	for _, badOrigin := range []string{"http://evil.example", "http://localhost:5173.evil.com", "*"} {
		badGet, _ := http.NewRequest(http.MethodGet, srv.URL+"/healthz", nil)
		badGet.Header.Set("Origin", badOrigin)
		bgResp, _ := client.Do(badGet)
		bgResp.Body.Close()
		if got := bgResp.Header.Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("disallowed origin %q received ACAO=%q", badOrigin, got)
		}

		badOpt, _ := http.NewRequest(http.MethodOptions, srv.URL+"/v1/bots", nil)
		badOpt.Header.Set("Origin", badOrigin)
		boResp, _ := client.Do(badOpt)
		boResp.Body.Close()
		if boResp.StatusCode != http.StatusForbidden || boResp.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("disallowed preflight %q status=%d ACAO=%q", badOrigin, boResp.StatusCode, boResp.Header.Get("Access-Control-Allow-Origin"))
		}
	}

	// 3. When CORSAllowedOrigins is empty, CORS middleware is inactive
	srvNoCORS, _, _, _, _ := newWebPrereqTestServer(t, "", nil)
	noCORSReq, _ := http.NewRequest(http.MethodGet, srvNoCORS.URL+"/healthz", nil)
	noCORSReq.Header.Set("Origin", "http://localhost:5173")
	ncResp, _ := client.Do(noCORSReq)
	ncResp.Body.Close()
	if ncResp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("expected no CORS headers when CORSAllowedOrigins is empty, got %q", ncResp.Header.Get("Access-Control-Allow-Origin"))
	}
}

func TestPR5_ListWorkspacesWithLiveStatusProjection(t *testing.T) {
	srv, repo, _, authProv, cp := newWebPrereqTestServer(t, "", nil)
	ctx := context.Background()

	// Seed two workspaces for u_alice and one for u_other
	now := time.Now().UTC()
	_ = repo.CreateWorkspace(ctx, seams.Workspace{
		WorkspaceID:   "ws_loc_live",
		UserID:        "u_alice",
		SessionID:     "sess_1",
		ExecutionKind: "LOCAL",
		Provisioner:   "local-daemon",
		Status:        "OFFLINE",
		CreatedAt:     now.Add(-2 * time.Minute),
	})
	_ = repo.CreateWorkspace(ctx, seams.Workspace{
		WorkspaceID:   "ws_cld_idle",
		UserID:        "u_alice",
		SessionID:     "sess_1",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "HIBERNATED",
		CreatedAt:     now.Add(-1 * time.Minute),
	})
	_ = repo.CreateWorkspace(ctx, seams.Workspace{
		WorkspaceID:   "ws_other_user",
		UserID:        "u_other",
		SessionID:     "sess_other",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "RUNNING",
		CreatedAt:     now,
	})

	// Connect a live gRPC tunnel daemon for ws_loc_live so hub reports it online
	pairTok := cp.Hub.IssuePairToken("ws_loc_live", "u_alice", "sess_1", time.Minute)
	conn, err := grpc.NewClient(cp.TunnelGRPCAddr(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(handsv1.CallOptionForceCodec()),
	)
	if err != nil {
		t.Fatalf("dial tunnel: %v", err)
	}
	defer conn.Close()
	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()
	stream, err := handsv1.NewWorkspaceTunnelClient(conn).Connect(streamCtx)
	if err != nil {
		t.Fatalf("connect tunnel: %v", err)
	}
	if err := stream.Send(&handsv1.DaemonFrame{
		Hello: &handsv1.Hello{
			WorkspaceID: "ws_loc_live",
			Mode:        "LOCAL",
			PairToken:   pairTok,
		},
	}); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	// Wait briefly for hub to register the connected workspace
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, online := cp.Hub.GetConnectedWorkspace("ws_loc_live"); online {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Explicitly reset DB status to OFFLINE to prove GET /v1/workspaces projects live hub status as RUNNING
	_ = repo.UpdateWorkspaceStatus(ctx, "ws_loc_live", "OFFLINE")

	tok, _ := authProv.IssueHumanToken("u_alice", "user", time.Hour)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/workspaces", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("GET /v1/workspaces: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/workspaces status=%d body=%s", resp.StatusCode, raw)
	}
	var listResp struct {
		Workspaces []seams.Workspace `json:"workspaces"`
	}
	if err := json.Unmarshal(raw, &listResp); err != nil {
		t.Fatalf("decode workspaces: %v", err)
	}
	if len(listResp.Workspaces) != 2 {
		t.Fatalf("expected 2 workspaces for u_alice, got %d: %s", len(listResp.Workspaces), raw)
	}
	byID := map[string]seams.Workspace{}
	for _, ws := range listResp.Workspaces {
		byID[ws.WorkspaceID] = ws
	}
	if byID["ws_loc_live"].Status != "RUNNING" {
		t.Fatalf("expected live workspace ws_loc_live projected as RUNNING, got %q", byID["ws_loc_live"].Status)
	}
	if byID["ws_cld_idle"].Status != "HIBERNATED" {
		t.Fatalf("expected offline cloud workspace ws_cld_idle to remain HIBERNATED, got %q", byID["ws_cld_idle"].Status)
	}
	if _, leaked := byID["ws_other_user"]; leaked {
		t.Fatalf("tenant isolation breach: ws_other_user returned to u_alice")
	}
}

func TestPR5_ArtifactInlinePreview_SafeMIME_Downgrade_And_20MiBCap(t *testing.T) {
	srv, repo, artifacts, authProv, _ := newWebPrereqTestServer(t, "", nil)
	ctx := context.Background()
	tok, _ := authProv.IssueHumanToken("u_alice", "user", time.Hour)
	client := &http.Client{Timeout: 5 * time.Second}

	seedArtifact := func(id, filename, mimeType string, sizeBytes int64, data []byte) {
		key := "users/u_alice/uploads/" + id + "/" + filename
		if data != nil {
			if err := artifacts.PutObject(ctx, "u_alice", key, data); err != nil {
				t.Fatalf("put object %s: %v", id, err)
			}
		}
		if err := repo.CreateArtifact(ctx, seams.Artifact{
			ArtifactID: id,
			UserID:     "u_alice",
			Kind:       "UPLOAD",
			Filename:   filename,
			MimeType:   mimeType,
			SizeBytes:  sizeBytes,
			OSSKey:     key,
			CreatedAt:  time.Now().UTC(),
		}); err != nil {
			t.Fatalf("create artifact %s: %v", id, err)
		}
	}

	// Safe MIME types -> inline
	seedArtifact("art_png", "chart.png", "image/png", 8, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	seedArtifact("art_md", "notes.md", "text/markdown", 11, []byte("# Hello MD\n"))
	seedArtifact("art_pdf", "report.pdf", "application/pdf", 8, []byte("%PDF-1.7"))

	// Unsafe MIME types -> MUST downgrade to attachment + application/octet-stream
	seedArtifact("art_html", "evil.html", "text/html", 25, []byte("<script>alert(1)</script>"))
	seedArtifact("art_svg", "evil.svg", "image/svg+xml", 40, []byte(`<svg onload="alert(1)"></svg>`))
	seedArtifact("art_xhtml", "evil.xhtml", "application/xhtml+xml", 20, []byte("<html/>"))
	seedArtifact("art_js", "evil.js", "application/javascript", 15, []byte("alert(1);"))

	// Oversized artifacts -> 413
	seedArtifact("art_big_meta", "huge.pdf", "application/pdf", (20<<20)+1, []byte("%PDF-1.7"))
	bigBytes := bytes.Repeat([]byte("a"), (20<<20)+1)
	seedArtifact("art_big_actual", "huge_unreported.txt", "text/plain", 0, bigBytes)

	wantCSP := "sandbox; default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'"

	// 1. Safe MIME inline checks
	for _, tc := range []struct {
		id         string
		wantPrefix string
	}{
		{"art_png", "image/png"},
		{"art_md", "text/markdown"},
		{"art_pdf", "application/pdf"},
	} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/artifacts/"+tc.id+"/download?inline=1", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("inline %s: %v", tc.id, err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("inline %s status=%d", tc.id, resp.StatusCode)
		}
		if !strings.HasPrefix(resp.Header.Get("Content-Type"), tc.wantPrefix) {
			t.Fatalf("inline %s Content-Type=%q want prefix %q", tc.id, resp.Header.Get("Content-Type"), tc.wantPrefix)
		}
		if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "inline;") {
			t.Fatalf("inline %s Content-Disposition=%q want inline", tc.id, resp.Header.Get("Content-Disposition"))
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
			resp.Header.Get("Content-Security-Policy") != wantCSP ||
			resp.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" ||
			resp.Header.Get("Cache-Control") != "private, max-age=300" {
			t.Fatalf("inline %s missing security headers: %+v", tc.id, resp.Header)
		}
	}

	// 2. Unsafe MIME downgrade checks (NEVER inline HTML/SVG/XHTML/JS)
	for _, id := range []string{"art_html", "art_svg", "art_xhtml", "art_js"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/artifacts/"+id+"/download?inline=1", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("unsafe inline %s: %v", id, err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("unsafe inline %s status=%d", id, resp.StatusCode)
		}
		if resp.Header.Get("Content-Type") != "application/octet-stream" {
			t.Fatalf("unsafe inline %s Content-Type=%q want application/octet-stream", id, resp.Header.Get("Content-Type"))
		}
		if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment;") {
			t.Fatalf("unsafe inline %s Content-Disposition=%q want attachment", id, resp.Header.Get("Content-Disposition"))
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
			resp.Header.Get("Content-Security-Policy") != wantCSP ||
			resp.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
			t.Fatalf("unsafe inline %s missing security headers: %+v", id, resp.Header)
		}
	}

	// 3. 20 MiB cap enforced on both declared SizeBytes and actual payload size
	for _, id := range []string{"art_big_meta", "art_big_actual"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/artifacts/"+id+"/download?inline=1", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("big inline %s: %v", id, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("big inline %s status=%d, want 413", id, resp.StatusCode)
		}
	}

	// 4. Default (no raw/inline) still returns presigned URL JSON
	defReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/artifacts/art_png/download", nil)
	defReq.Header.Set("Authorization", "Bearer "+tok)
	defResp, err := client.Do(defReq)
	if err != nil {
		t.Fatalf("default download: %v", err)
	}
	defBody, _ := io.ReadAll(defResp.Body)
	defResp.Body.Close()
	if defResp.StatusCode != http.StatusOK || !strings.Contains(string(defBody), `"download_url":`) {
		t.Fatalf("default download broken: %d %s", defResp.StatusCode, defBody)
	}

	// 5. ?raw=1 still returns attachment with security headers
	rawReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/artifacts/art_png/download?raw=1", nil)
	rawReq.Header.Set("Authorization", "Bearer "+tok)
	rawResp, err := client.Do(rawReq)
	if err != nil {
		t.Fatalf("raw download: %v", err)
	}
	_, _ = io.ReadAll(rawResp.Body)
	rawResp.Body.Close()
	if rawResp.StatusCode != http.StatusOK ||
		!strings.HasPrefix(rawResp.Header.Get("Content-Disposition"), "attachment;") ||
		rawResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("raw download unexpected: status=%d hdr=%+v", rawResp.StatusCode, rawResp.Header)
	}
}
