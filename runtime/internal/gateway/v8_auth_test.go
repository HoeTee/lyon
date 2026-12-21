package gateway_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestPhase0_MultiUserAuthAndBootstrap(t *testing.T) {
	env := newTestEnv(t)

	// 1. Public methods endpoint only lists actually configured methods (password + register by default)
	resp, raw := doJSON(t, http.MethodGet, env.pubURL+"/v1/auth/methods", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/auth/methods = %d: %s", resp.StatusCode, raw)
	}
	var methodsResp struct {
		AllowRegister bool `json:"allow_register"`
		Methods       []struct {
			ID string `json:"id"`
		} `json:"methods"`
	}
	_ = json.Unmarshal(raw, &methodsResp)
	if !methodsResp.AllowRegister || len(methodsResp.Methods) != 2 {
		t.Fatalf("expected password+register only when OAuth unset, got %s", raw)
	}

	// 2. Explicit admin bootstrap claims user-1 as linyang (admin)
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/admin/bootstrap", env.adminToken, map[string]any{
		"username": "linyang",
		"password": "AdminPassword123!",
		"email":    "linyang@example.com",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/admin/bootstrap = %d: %s", resp.StatusCode, raw)
	}
	var bootResp struct {
		User struct {
			UserID   string `json:"user_id"`
			Username string `json:"username"`
			Role     string `json:"role"`
		} `json:"user"`
	}
	_ = json.Unmarshal(raw, &bootResp)
	if bootResp.User.UserID != "user-1" || bootResp.User.Role != "admin" {
		t.Fatalf("expected linyang to claim user-1 as admin, got %+v", bootResp.User)
	}

	// 3. Self-registered user gets fresh usr_... ID and regular 'user' role (never admin, never user-1)
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/auth/register", "", map[string]any{
		"username": "bob",
		"password": "BobPassword123!",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/auth/register = %d: %s", resp.StatusCode, raw)
	}
	var regResp struct {
		Token string `json:"token"`
		User  struct {
			UserID string `json:"user_id"`
			Role   string `json:"role"`
		} `json:"user"`
	}
	_ = json.Unmarshal(raw, &regResp)
	if !strings.HasPrefix(regResp.Token, "lyon_u_") || regResp.User.Role != "user" || regResp.User.UserID == "user-1" {
		t.Fatalf("unexpected register response: %+v", regResp)
	}

	// 4. Bob authenticates with his personal token and sees his own identity
	resp, raw = doJSON(t, http.MethodGet, env.pubURL+"/v1/auth/me", regResp.Token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"username":"bob"`) {
		t.Fatalf("GET /v1/auth/me failed: %d %s", resp.StatusCode, raw)
	}

	// 5. Bob cannot call admin endpoints
	resp, _ = doJSON(t, http.MethodGet, env.pubURL+"/v1/admin/users", regResp.Token, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for regular user on /v1/admin/users, got %d", resp.StatusCode)
	}

	// 6. Logout revokes Bob's token immediately
	resp, _ = doJSON(t, http.MethodPost, env.pubURL+"/v1/auth/logout", regResp.Token, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /v1/auth/logout = %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodGet, env.pubURL+"/v1/auth/me", regResp.Token, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", resp.StatusCode)
	}

	// 7. Login works with password and returns a fresh token
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/auth/login", "", map[string]any{
		"username": "linyang",
		"password": "AdminPassword123!",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"user_id":"user-1"`) {
		t.Fatalf("POST /v1/auth/login failed: %d %s", resp.StatusCode, raw)
	}
}

func TestPhase0_GitHubDeviceFlowBridgesGitConnection(t *testing.T) {
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/login/device/code":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":      "dev_123",
				"user_code":        "ABCD-1234",
				"verification_uri": "https://github.com/login/device",
				"expires_in":       900,
				"interval":         5,
			})
		case "/login/oauth/access_token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "gho_mocktoken987654321",
				"scope":        "read:user,repo",
			})
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":    424242,
				"login": "HoeTee",
				"name":  "HoeTee",
				"email": "hoetee@example.com",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ghSrv.Close()

	t.Setenv("GITHUB_CLIENT_ID", "gh_client_test")
	t.Setenv("GITHUB_BASE_URL", ghSrv.URL)
	t.Setenv("GITHUB_API_BASE_URL", ghSrv.URL)

	env := newTestEnv(t)
	resp, raw := doJSON(t, http.MethodPost, env.pubURL+"/v1/auth/github/start", "", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"user_code":"ABCD-1234"`) {
		t.Fatalf("github start failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/auth/github/poll", "", map[string]any{
		"device_code": "dev_123",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"status":"completed"`) {
		t.Fatalf("github poll failed: %d %s", resp.StatusCode, raw)
	}
	var pollResp struct {
		Token string `json:"token"`
		User  struct {
			UserID string `json:"user_id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(raw, &pollResp)
	conns, err := env.repo.ListGitConnections(t.Context(), pollResp.User.UserID)
	if err != nil || len(conns) != 1 || conns[0].Provider != "github" || conns[0].Username != "HoeTee" {
		t.Fatalf("expected GitHub login to seamlessly bridge git_connections, got %+v err=%v", conns, err)
	}
}

func TestPhase0_GoogleOAuthCallbackAndPoll(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "goog_access_tok"})
		case "/userinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sub":   "google-sub-99",
				"email": "alice@gmail.com",
				"name":  "Alice",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer oauthSrv.Close()

	t.Setenv("GOOGLE_CLIENT_ID", "goog_cid")
	t.Setenv("GOOGLE_CLIENT_SECRET", "goog_sec")
	t.Setenv("GOOGLE_AUTH_URL", oauthSrv.URL+"/auth")
	t.Setenv("GOOGLE_TOKEN_URL", oauthSrv.URL+"/token")
	t.Setenv("GOOGLE_USERINFO_URL", oauthSrv.URL+"/userinfo")

	env := newTestEnv(t)
	resp, raw := doJSON(t, http.MethodPost, env.pubURL+"/v1/auth/oauth/google/start", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("google start = %d: %s", resp.StatusCode, raw)
	}
	var startResp struct {
		State   string `json:"state"`
		AuthURL string `json:"auth_url"`
	}
	_ = json.Unmarshal(raw, &startResp)
	if startResp.State == "" || !strings.Contains(startResp.AuthURL, "goog_cid") {
		t.Fatalf("unexpected start response: %+v", startResp)
	}

	// Simulate browser callback hitting Control Plane
	cbURL := env.pubURL + "/v1/auth/oauth/google/callback?state=" + url.QueryEscape(startResp.State) + "&code=authcode123"
	cbResp, err := http.Get(cbURL)
	if err != nil || cbResp.StatusCode != http.StatusOK {
		t.Fatalf("callback failed: resp=%v err=%v", cbResp, err)
	}
	_ = cbResp.Body.Close()

	// CLI polls and receives personal token
	resp, raw = doJSON(t, http.MethodGet, env.pubURL+"/v1/auth/oauth-poll/"+startResp.State, "", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"status":"completed"`) || !strings.Contains(string(raw), `"alice"`) {
		t.Fatalf("poll failed: %d %s", resp.StatusCode, raw)
	}
}
