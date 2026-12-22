package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/seams"
)

var usernameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{1,31}$`)

const (
	userTokenTTL      = 30 * 24 * time.Hour
	authRateWindow    = 10 * time.Minute
	authRateMaxFails  = 12
	oauthStateTTL     = 10 * time.Minute
)

type oauthPendingState struct {
	Provider  string    `json:"provider"`
	Device    string    `json:"device"`
	Status    string    `json:"status"` // pending | completed | failed
	Token     string    `json:"token,omitempty"`
	User      *seams.User `json:"user,omitempty"`
	Error     string    `json:"error,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

type authRateBucket struct {
	Fails   int
	ResetAt time.Time
}

func (s *PublicServer) platformStore() (seams.PlatformStore, bool) {
	ps, ok := s.repo.(seams.PlatformStore)
	return ps, ok && ps != nil
}

func (s *PublicServer) authAllowRegister() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("AUTH_ALLOW_REGISTER")))
	return v != "false" && v != "0" && v != "no"
}

func (s *PublicServer) githubClientID() string {
	return strings.TrimSpace(os.Getenv("GITHUB_CLIENT_ID"))
}

func (s *PublicServer) githubBaseURL() string {
	return strings.TrimRight(cmp.Or(strings.TrimSpace(os.Getenv("GITHUB_BASE_URL")), "https://github.com"), "/")
}

func (s *PublicServer) githubAPIBaseURL() string {
	return strings.TrimRight(cmp.Or(strings.TrimSpace(os.Getenv("GITHUB_API_BASE_URL")), "https://api.github.com"), "/")
}

func (s *PublicServer) googleClientID() string {
	return strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID"))
}

func (s *PublicServer) googleClientSecret() string {
	return strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_SECRET"))
}

func (s *PublicServer) oidcIssuer() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("OIDC_ISSUER")), "/")
}

func (s *PublicServer) oidcClientID() string {
	return strings.TrimSpace(os.Getenv("OIDC_CLIENT_ID"))
}

func (s *PublicServer) oidcClientSecret() string {
	return strings.TrimSpace(os.Getenv("OIDC_CLIENT_SECRET"))
}

func (s *PublicServer) checkAuthRateLimit(r *http.Request, key string) bool {
	ip, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		ip = strings.TrimSpace(r.RemoteAddr)
	}
	bucketKey := ip + "|" + strings.ToLower(strings.TrimSpace(key))
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.authRate[bucketKey]
	if ok && now.Before(b.ResetAt) && b.Fails >= authRateMaxFails {
		return false
	}
	return true
}

func (s *PublicServer) recordAuthFailure(r *http.Request, key string) {
	ip, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		ip = strings.TrimSpace(r.RemoteAddr)
	}
	bucketKey := ip + "|" + strings.ToLower(strings.TrimSpace(key))
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.authRate[bucketKey]
	if b.ResetAt.IsZero() || now.After(b.ResetAt) {
		b = authRateBucket{Fails: 1, ResetAt: now.Add(authRateWindow)}
	} else {
		b.Fails++
	}
	s.authRate[bucketKey] = b
}

func (s *PublicServer) clearAuthFailure(r *http.Request, key string) {
	ip, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		ip = strings.TrimSpace(r.RemoteAddr)
	}
	bucketKey := ip + "|" + strings.ToLower(strings.TrimSpace(key))
	s.mu.Lock()
	delete(s.authRate, bucketKey)
	s.mu.Unlock()
}

func isHTTPSRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if idx := strings.IndexByte(proto, ','); idx >= 0 {
		proto = strings.TrimSpace(proto[:idx])
	}
	return strings.EqualFold(proto, "https")
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPSRequest(r),
		MaxAge:   int(userTokenTTL.Seconds()),
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPSRequest(r),
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
	})
}

func (s *PublicServer) mintUserSessionToken(ctx context.Context, ps seams.PlatformStore, u *seams.User, deviceName string) (string, *seams.UserToken, error) {
	rawTok, err := secretbox.GenerateToken("lyon_u_")
	if err != nil {
		return "", nil, err
	}
	now := time.Now().UTC()
	ut, err := ps.CreateUserToken(ctx, seams.UserToken{
		UserID:     u.UserID,
		DeviceName: cmp.Or(strings.TrimSpace(deviceName), "cli"),
		TokenHash:  secretbox.HashToken(rawTok),
		LastUsedAt: now,
		ExpiresAt:  now.Add(userTokenTTL),
	})
	if err != nil {
		return "", nil, err
	}
	return rawTok, ut, nil
}

// GET /v1/auth/methods (public)
func (s *PublicServer) handleAuthMethods(w http.ResponseWriter, r *http.Request) {
	type methodItem struct {
		ID      string `json:"id"`
		Label   string `json:"label"`
		Flow    string `json:"flow"` // password | device | oauth_poll
		Enabled bool   `json:"enabled"`
	}
	methods := []methodItem{
		{ID: "password", Label: "账号密码登录", Flow: "password", Enabled: true},
	}
	if s.authAllowRegister() {
		methods = append(methods, methodItem{ID: "register", Label: "注册新账号", Flow: "password", Enabled: true})
	}
	if s.githubClientID() != "" {
		methods = append(methods, methodItem{ID: "github", Label: "GitHub 账号登录", Flow: "device", Enabled: true})
	}
	if s.googleClientID() != "" && s.googleClientSecret() != "" {
		methods = append(methods, methodItem{ID: "google", Label: "Google 账号登录", Flow: "oauth_poll", Enabled: true})
	}
	if s.oidcIssuer() != "" && s.oidcClientID() != "" {
		label := cmp.Or(strings.TrimSpace(os.Getenv("OIDC_DISPLAY_NAME")), "统一身份认证 (OIDC)")
		methods = append(methods, methodItem{ID: "oidc", Label: label, Flow: "oauth_poll", Enabled: true})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"allow_register": s.authAllowRegister(),
		"cookie_auth":    true,
		"methods":        methods,
	})
}

// POST /v1/auth/register (public)
func (s *PublicServer) handleAuthRegister(w http.ResponseWriter, r *http.Request) {
	if !s.authAllowRegister() {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "self-registration is disabled on this server")
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "auth store unavailable")
		return
	}
	var req struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
		InviteCode  string `json:"invite_code"`
		DeviceName  string `json:"device_name"`
		CookieOnly  bool   `json:"cookie_only"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if !usernameRe.MatchString(req.Username) {
		writeError(w, r, http.StatusBadRequest, "INVALID", "username must be 2-32 chars (letters, digits, ., _, -)")
		return
	}
	if !s.checkAuthRateLimit(r, "reg:"+req.Username) {
		writeError(w, r, http.StatusTooManyRequests, "RATE_LIMITED", "too many registration attempts, please retry later")
		return
	}
	if needInvite := strings.TrimSpace(os.Getenv("AUTH_INVITE_CODE")); needInvite != "" && req.InviteCode != needInvite {
		s.recordAuthFailure(r, "reg:"+req.Username)
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "invalid invite code")
		return
	}
	hash, err := secretbox.HashPassword(req.Password)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	// Self-registration ALWAYS creates a regular user with a brand-new usr_... ID (never auto-admin, never claims user-1).
	u, err := ps.CreateUser(r.Context(), seams.User{
		Username:     req.Username,
		Email:        strings.TrimSpace(req.Email),
		DisplayName:  cmp.Or(strings.TrimSpace(req.DisplayName), req.Username),
		PasswordHash: hash,
		Role:         "user",
		Status:       "ACTIVE",
	})
	if err != nil {
		if errors.Is(err, seams.ErrConflict) {
			writeError(w, r, http.StatusConflict, "CONFLICT", "username already exists")
			return
		}
		mapError(w, r, err)
		return
	}
	tok, ut, err := s.mintUserSessionToken(r.Context(), ps, u, req.DeviceName)
	if err != nil {
		mapError(w, r, err)
		return
	}
	setSessionCookie(w, r, tok)
	resp := map[string]any{
		"token_id":   ut.TokenID,
		"expires_at": ut.ExpiresAt,
		"user":       u,
	}
	if !req.CookieOnly {
		resp["token"] = tok
	}
	writeJSON(w, http.StatusCreated, resp)
}

// POST /v1/auth/login (public)
func (s *PublicServer) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "auth store unavailable")
		return
	}
	var req struct {
		Username   string `json:"username"`
		Password   string `json:"password"`
		DeviceName string `json:"device_name"`
		CookieOnly bool   `json:"cookie_only"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" || req.Password == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "username and password are required")
		return
	}
	if !s.checkAuthRateLimit(r, "login:"+req.Username) {
		writeError(w, r, http.StatusTooManyRequests, "RATE_LIMITED", "too many failed login attempts, please wait 10 minutes")
		return
	}
	u, err := ps.GetUserByUsername(r.Context(), req.Username)
	if err != nil || u.PasswordHash == "" || !secretbox.VerifyPassword(req.Password, u.PasswordHash) {
		s.recordAuthFailure(r, "login:"+req.Username)
		writeError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid username or password")
		return
	}
	if u.Status != "ACTIVE" {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "user account is disabled")
		return
	}
	s.clearAuthFailure(r, "login:"+req.Username)
	tok, ut, err := s.mintUserSessionToken(r.Context(), ps, u, req.DeviceName)
	if err != nil {
		mapError(w, r, err)
		return
	}
	setSessionCookie(w, r, tok)
	resp := map[string]any{
		"token_id":   ut.TokenID,
		"expires_at": ut.ExpiresAt,
		"user":       u,
	}
	if !req.CookieOnly {
		resp["token"] = tok
	}
	writeJSON(w, http.StatusOK, resp)
}

// GET /v1/auth/me (authenticated)
func (s *PublicServer) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	resp := map[string]any{
		"user_id":      p.UserID,
		"username":     p.UserID,
		"display_name": p.UserID,
		"role":         p.Role,
		"identities":   []map[string]any{},
	}
	if ps, ok := s.platformStore(); ok {
		if u, err := ps.GetUserByID(r.Context(), p.UserID); err == nil && u != nil {
			resp["username"] = u.Username
			resp["display_name"] = cmp.Or(u.DisplayName, u.Username)
			resp["email"] = u.Email
			resp["role"] = u.Role
			resp["status"] = u.Status
		}
		if ids, err := ps.ListAuthIdentitiesByUser(r.Context(), p.UserID); err == nil {
			list := make([]map[string]any, 0, len(ids))
			for _, id := range ids {
				list = append(list, map[string]any{
					"provider": id.Provider,
					"username": id.Username,
					"email":    id.Email,
				})
			}
			resp["identities"] = list
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// POST /v1/auth/logout (authenticated)
func (s *PublicServer) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	clearSessionCookie(w, r)
	ps, ok := s.platformStore()
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	tok := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(tok) >= 7 && strings.EqualFold(tok[:7], "bearer ") {
		tok = strings.TrimSpace(tok[7:])
	} else {
		tok = ""
	}
	if tok == "" {
		if c, err := r.Cookie(sessionCookieName); err == nil {
			tok = strings.TrimSpace(c.Value)
		}
	}
	if tok != "" {
		_ = ps.RevokeUserToken(r.Context(), secretbox.HashToken(tok))
	}
	w.WriteHeader(http.StatusNoContent)
}

func isAdminPrincipal(p seams.Principal) bool {
	return p.Origin == seams.OriginHuman && strings.EqualFold(p.Role, "admin")
}

// POST /v1/admin/bootstrap (admin only — explicitly claims user-1 for the initial admin)
func (s *PublicServer) handleAdminBootstrap(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if !isAdminPrincipal(p) {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "admin privileges required")
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "auth store unavailable")
		return
	}
	var req struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
		ClaimUserID string `json:"claim_user_id"` // defaults to "user-1"
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	req.Username = cmp.Or(strings.TrimSpace(req.Username), "linyang")
	claimID := cmp.Or(strings.TrimSpace(req.ClaimUserID), "user-1")
	if !usernameRe.MatchString(req.Username) {
		writeError(w, r, http.StatusBadRequest, "INVALID", "invalid username")
		return
	}
	if existing, err := ps.GetUserByID(r.Context(), claimID); err == nil && existing != nil {
		writeJSON(w, http.StatusOK, map[string]any{"user": existing, "claimed": true, "already_bootstrapped": true})
		return
	}
	hash, err := secretbox.HashPassword(req.Password)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	u, err := ps.CreateUser(r.Context(), seams.User{
		UserID:       claimID,
		Username:     req.Username,
		Email:        strings.TrimSpace(req.Email),
		DisplayName:  cmp.Or(strings.TrimSpace(req.DisplayName), req.Username),
		PasswordHash: hash,
		Role:         "admin",
		Status:       "ACTIVE",
	})
	if err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": u, "claimed": true, "already_bootstrapped": false})
}

// GET /v1/admin/users & POST /v1/admin/users (admin only)
func (s *PublicServer) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if !isAdminPrincipal(p) {
		writeError(w, r, http.StatusForbidden, "FORBIDDEN", "admin privileges required")
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "auth store unavailable")
		return
	}
	if r.Method == http.MethodGet {
		users, err := ps.ListUsers(r.Context())
		if err != nil {
			mapError(w, r, err)
			return
		}
		if users == nil {
			users = []seams.User{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"users": users})
		return
	}
	var req struct {
		UserID      string `json:"user_id"`
		Username    string `json:"username"`
		Password    string `json:"password"`
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
		Role        string `json:"role"`
		Status      string `json:"status"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	if req.UserID != "" && req.Username == "" && (req.Status != "" || req.Role != "") {
		if err := ps.UpdateUserStatus(r.Context(), req.UserID, strings.ToUpper(req.Status), strings.ToLower(req.Role)); err != nil {
			mapError(w, r, err)
			return
		}
		u, err := ps.GetUserByID(r.Context(), req.UserID)
		if err != nil {
			mapError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"user": u})
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if !usernameRe.MatchString(req.Username) {
		writeError(w, r, http.StatusBadRequest, "INVALID", "invalid username")
		return
	}
	hash := ""
	if req.Password != "" {
		var err error
		hash, err = secretbox.HashPassword(req.Password)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
			return
		}
	}
	role := cmp.Or(strings.ToLower(strings.TrimSpace(req.Role)), "user")
	if role != "user" && role != "admin" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "role must be user or admin")
		return
	}
	u, err := ps.CreateUser(r.Context(), seams.User{
		UserID:       strings.TrimSpace(req.UserID),
		Username:     req.Username,
		Email:        strings.TrimSpace(req.Email),
		DisplayName:  cmp.Or(strings.TrimSpace(req.DisplayName), req.Username),
		PasswordHash: hash,
		Role:         role,
		Status:       cmp.Or(strings.ToUpper(strings.TrimSpace(req.Status)), "ACTIVE"),
	})
	if err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"user": u})
}

// --- GitHub Device Flow (Intranet-safe, seamlessly bridges Phase 2 /repo) ---

func (s *PublicServer) handleAuthGitHubStart(w http.ResponseWriter, r *http.Request) {
	clientID := s.githubClientID()
	if clientID == "" {
		writeError(w, r, http.StatusNotImplemented, "UNAVAILABLE", "GitHub login is not configured (GITHUB_CLIENT_ID unset)")
		return
	}
	form := url.Values{
		"client_id": {clientID},
		"scope":     {"read:user user:email repo"},
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, s.githubBaseURL()+"/login/device/code", strings.NewReader(form.Encode()))
	if err != nil {
		mapError(w, r, err)
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", "failed to reach GitHub device flow: "+err.Error())
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 400 {
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", fmt.Sprintf("GitHub device code error (%d): %s", resp.StatusCode, strings.TrimSpace(string(body))))
		return
	}
	var gh struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
		Error           string `json:"error"`
		ErrorDesc       string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &gh); err != nil || gh.DeviceCode == "" {
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", cmp.Or(gh.ErrorDesc, gh.Error, "invalid GitHub device response"))
		return
	}
	if gh.Interval <= 0 {
		gh.Interval = 5
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device_code":      gh.DeviceCode,
		"user_code":        gh.UserCode,
		"verification_uri": gh.VerificationURI,
		"expires_in":       gh.ExpiresIn,
		"interval":         gh.Interval,
	})
}

func (s *PublicServer) handleAuthGitHubPoll(w http.ResponseWriter, r *http.Request) {
	clientID := s.githubClientID()
	if clientID == "" {
		writeError(w, r, http.StatusNotImplemented, "UNAVAILABLE", "GitHub login is not configured")
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "auth store unavailable")
		return
	}
	var req struct {
		DeviceCode string `json:"device_code"`
		DeviceName string `json:"device_name"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil || strings.TrimSpace(req.DeviceCode) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "device_code is required")
		return
	}
	form := url.Values{
		"client_id":   {clientID},
		"device_code": {req.DeviceCode},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
	}
	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, s.githubBaseURL()+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		mapError(w, r, err)
		return
	}
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	httpReq.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(httpReq)
	if err != nil {
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", err.Error())
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var tokResp struct {
		AccessToken string `json:"access_token"`
		Scope       string `json:"scope"`
		Error       string `json:"error"`
		ErrorDesc   string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &tokResp)
	switch tokResp.Error {
	case "authorization_pending", "slow_down":
		writeJSON(w, http.StatusOK, map[string]any{"status": "pending", "reason": tokResp.Error})
		return
	case "":
		if tokResp.AccessToken == "" {
			writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", "empty GitHub access token")
			return
		}
	default:
		writeError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", cmp.Or(tokResp.ErrorDesc, tokResp.Error))
		return
	}

	// Fetch GitHub profile
	uReq, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, s.githubAPIBaseURL()+"/user", nil)
	uReq.Header.Set("Authorization", "Bearer "+tokResp.AccessToken)
	uReq.Header.Set("Accept", "application/vnd.github+json")
	uReq.Header.Set("User-Agent", "lyon-core")
	uResp, err := client.Do(uReq)
	if err != nil {
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", err.Error())
		return
	}
	defer uResp.Body.Close()
	uBody, _ := io.ReadAll(io.LimitReader(uResp.Body, 64<<10))
	if uResp.StatusCode >= 400 {
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", "failed to fetch GitHub user profile")
		return
	}
	var ghUser struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if err := json.Unmarshal(uBody, &ghUser); err != nil || ghUser.ID == 0 || ghUser.Login == "" {
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", "invalid GitHub user profile")
		return
	}
	// Optional allowlist check
	if allowRaw := strings.TrimSpace(os.Getenv("ALLOWED_GITHUB_USERS")); allowRaw != "" {
		allowed := false
		for _, item := range strings.Split(allowRaw, ",") {
			if strings.EqualFold(strings.TrimSpace(item), ghUser.Login) {
				allowed = true
				break
			}
		}
		if !allowed {
			writeError(w, r, http.StatusForbidden, "FORBIDDEN", "GitHub user is not in ALLOWED_GITHUB_USERS")
			return
		}
	}

	user, err := s.resolveOrCreateExternalUser(r.Context(), ps, "github", fmt.Sprintf("%d", ghUser.ID), ghUser.Login, cmp.Or(ghUser.Name, ghUser.Login), ghUser.Email, tokResp.AccessToken, tokResp.Scope)
	if err != nil {
		mapError(w, r, err)
		return
	}
	tok, ut, err := s.mintUserSessionToken(r.Context(), ps, user, req.DeviceName)
	if err != nil {
		mapError(w, r, err)
		return
	}
	setSessionCookie(w, r, tok)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "completed",
		"token":      tok,
		"token_id":   ut.TokenID,
		"expires_at": ut.ExpiresAt,
		"user":       user,
	})
}

func (s *PublicServer) resolveOrCreateExternalUser(ctx context.Context, ps seams.PlatformStore, provider, subject, username, displayName, email, accessToken, scopes string) (*seams.User, error) {
	var encTok string
	if accessToken != "" && s.secretBox != nil {
		var err error
		encTok, err = s.secretBox.Encrypt(accessToken)
		if err != nil {
			return nil, err
		}
	}
	var user *seams.User
	if id, err := ps.GetAuthIdentity(ctx, provider, subject); err == nil && id != nil {
		u, err := ps.GetUserByID(ctx, id.UserID)
		if err != nil {
			return nil, err
		}
		if u.Status != "ACTIVE" {
			return nil, seams.ErrForbidden
		}
		user = u
	} else {
		baseName := sanitizeUsername(username, provider)
		candidate := baseName
		for i := 0; i < 10; i++ {
			created, cErr := ps.CreateUser(ctx, seams.User{
				Username:    candidate,
				Email:       email,
				DisplayName: cmp.Or(displayName, candidate),
				Role:        "user",
				Status:      "ACTIVE",
			})
			if cErr == nil {
				user = created
				break
			}
			if errors.Is(cErr, seams.ErrConflict) {
				candidate = fmt.Sprintf("%s-%s", baseName, uuid.NewString()[:4])
				continue
			}
			return nil, cErr
		}
		if user == nil {
			return nil, errors.New("could not allocate unique username")
		}
	}
	_, _ = ps.UpsertAuthIdentity(ctx, seams.AuthIdentity{
		UserID:          user.UserID,
		Provider:        provider,
		ProviderSubject: subject,
		Username:        username,
		Email:           email,
		AccessTokenEnc:  encTok,
	})
	// Seamlessly bridge GitHub OAuth token into Phase 2 git_connections so /repo works immediately!
	if provider == "github" && encTok != "" {
		_, _ = ps.UpsertGitConnection(ctx, seams.GitConnection{
			UserID:    user.UserID,
			Provider:  "github",
			Host:      "github.com",
			Username:  username,
			Email:     email,
			TokenEnc:  encTok,
			TokenHint: secretbox.MaskSecret(accessToken),
			Scopes:    scopes,
		})
	}
	return user, nil
}

func sanitizeUsername(raw, fallback string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), "._-")
	if len(out) < 2 {
		out = fallback + "-" + uuid.NewString()[:6]
	}
	if len(out) > 26 {
		out = out[:26]
	}
	return out
}

// --- Google OAuth2 & Generic OIDC (Server-side callback + CLI polling; works local AND over SSH) ---

type oidcEndpoints struct {
	AuthURL     string `json:"authorization_endpoint"`
	TokenURL    string `json:"token_endpoint"`
	UserInfoURL string `json:"userinfo_endpoint"`
}

func (s *PublicServer) resolveOAuthProvider(ctx context.Context, provider string) (clientID, clientSecret string, ep oidcEndpoints, scopes string, err error) {
	switch provider {
	case "google":
		clientID = s.googleClientID()
		clientSecret = s.googleClientSecret()
		if clientID == "" || clientSecret == "" {
			return "", "", ep, "", errors.New("google OAuth not configured")
		}
		ep = oidcEndpoints{
			AuthURL:     cmp.Or(strings.TrimSpace(os.Getenv("GOOGLE_AUTH_URL")), "https://accounts.google.com/o/oauth2/v2/auth"),
			TokenURL:    cmp.Or(strings.TrimSpace(os.Getenv("GOOGLE_TOKEN_URL")), "https://oauth2.googleapis.com/token"),
			UserInfoURL: cmp.Or(strings.TrimSpace(os.Getenv("GOOGLE_USERINFO_URL")), "https://openidconnect.googleapis.com/v1/userinfo"),
		}
		return clientID, clientSecret, ep, "openid email profile", nil
	case "oidc":
		issuer := s.oidcIssuer()
		clientID = s.oidcClientID()
		clientSecret = s.oidcClientSecret()
		if issuer == "" || clientID == "" {
			return "", "", ep, "", errors.New("OIDC not configured")
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, issuer+"/.well-known/openid-configuration", nil)
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			return "", "", ep, "", fmt.Errorf("discover OIDC: %w", err)
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&ep); err != nil || ep.AuthURL == "" || ep.TokenURL == "" {
			return "", "", ep, "", errors.New("invalid OIDC discovery document")
		}
		return clientID, clientSecret, ep, cmp.Or(strings.TrimSpace(os.Getenv("OIDC_SCOPES")), "openid email profile"), nil
	default:
		return "", "", ep, "", errors.New("unsupported oauth provider")
	}
}

func (s *PublicServer) saveOAuthState(state string, st oauthPendingState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	for k, v := range s.oauthStates {
		if now.After(v.ExpiresAt) {
			delete(s.oauthStates, k)
		}
	}
	s.oauthStates[state] = st
	if s.cache != nil {
		if raw, err := json.Marshal(st); err == nil {
			_ = s.cache.SetRoute(context.Background(), "lyon:oauth:state:"+state, string(raw), oauthStateTTL)
		}
	}
}

func (s *PublicServer) loadOAuthState(ctx context.Context, state string) (oauthPendingState, bool) {
	if s.cache != nil {
		if raw, err := s.cache.GetRoute(ctx, "lyon:oauth:state:"+state); err == nil && raw != "" {
			var st oauthPendingState
			if json.Unmarshal([]byte(raw), &st) == nil && time.Now().UTC().Before(st.ExpiresAt) {
				return st, true
			}
		}
	}
	s.mu.RLock()
	st, ok := s.oauthStates[state]
	s.mu.RUnlock()
	if !ok || time.Now().UTC().After(st.ExpiresAt) {
		return oauthPendingState{}, false
	}
	return st, true
}

func (s *PublicServer) handleAuthOAuthStart(w http.ResponseWriter, r *http.Request) {
	provider := strings.ToLower(strings.TrimSpace(r.PathValue("provider")))
	clientID, _, ep, scopes, err := s.resolveOAuthProvider(r.Context(), provider)
	if err != nil {
		writeError(w, r, http.StatusNotImplemented, "UNAVAILABLE", err.Error())
		return
	}
	var req struct {
		DeviceName string `json:"device_name"`
		Device     string `json:"device"`
	}
	_ = decodeStrictJSON(r, &req, true)

	state := "st_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	callbackBase := strings.TrimRight(cmp.Or(strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL")), requestOrigin(r)), "/")
	redirectURI := fmt.Sprintf("%s/v1/auth/oauth/%s/callback", callbackBase, provider)

	q := url.Values{
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"scope":         {scopes},
		"state":         {state},
	}
	s.saveOAuthState(state, oauthPendingState{
		Provider:  provider,
		Device:    cmp.Or(strings.TrimSpace(req.DeviceName), strings.TrimSpace(req.Device), "cli"),
		Status:    "pending",
		ExpiresAt: time.Now().UTC().Add(oauthStateTTL),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"state":        state,
		"auth_url":     ep.AuthURL + "?" + q.Encode(),
		"redirect_uri": redirectURI,
		"expires_in":   int(oauthStateTTL.Seconds()),
	})
}

func (s *PublicServer) handleAuthOAuthCallback(w http.ResponseWriter, r *http.Request) {
	provider := strings.ToLower(strings.TrimSpace(r.PathValue("provider")))
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	errParam := strings.TrimSpace(r.URL.Query().Get("error"))

	st, ok := s.loadOAuthState(r.Context(), state)
	if !ok || st.Provider != provider {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "<h3>Lyon 登录链接已过期或无效，请返回终端重新登录。</h3>")
		return
	}
	fail := func(msg string) {
		st.Status = "failed"
		st.Error = msg
		s.saveOAuthState(state, st)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, "<h3>Lyon 登录失败</h3><p>%s</p>", html.EscapeString(msg))
	}
	if errParam != "" {
		fail(errParam)
		return
	}
	if code == "" {
		fail("missing authorization code")
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		fail("auth store unavailable")
		return
	}
	clientID, clientSecret, ep, _, err := s.resolveOAuthProvider(r.Context(), provider)
	if err != nil {
		fail(err.Error())
		return
	}
	callbackBase := strings.TrimRight(cmp.Or(strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL")), requestOrigin(r)), "/")
	redirectURI := fmt.Sprintf("%s/v1/auth/oauth/%s/callback", callbackBase, provider)

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"client_secret": {clientSecret},
	}
	tReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, ep.TokenURL, bytes.NewBufferString(form.Encode()))
	tReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tReq.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: 15 * time.Second}
	tResp, err := client.Do(tReq)
	if err != nil {
		fail("token exchange failed: " + err.Error())
		return
	}
	defer tResp.Body.Close()
	var tBody struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(tResp.Body, 64<<10)).Decode(&tBody)
	if tResp.StatusCode >= 400 || tBody.AccessToken == "" {
		fail(cmp.Or(tBody.Error, "token exchange rejected"))
		return
	}

	uReq, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, ep.UserInfoURL, nil)
	uReq.Header.Set("Authorization", "Bearer "+tBody.AccessToken)
	uResp, err := client.Do(uReq)
	if err != nil {
		fail("userinfo fetch failed: " + err.Error())
		return
	}
	defer uResp.Body.Close()
	var ui struct {
		Sub               string `json:"sub"`
		Email             string `json:"email"`
		Name              string `json:"name"`
		PreferredUsername string `json:"preferred_username"`
	}
	_ = json.NewDecoder(io.LimitReader(uResp.Body, 64<<10)).Decode(&ui)
	if ui.Sub == "" {
		fail("missing subject in userinfo")
		return
	}
	uname := cmp.Or(ui.PreferredUsername, strings.Split(ui.Email, "@")[0], ui.Name)
	user, err := s.resolveOrCreateExternalUser(r.Context(), ps, provider, ui.Sub, uname, cmp.Or(ui.Name, uname), ui.Email, "", "")
	if err != nil {
		fail(err.Error())
		return
	}
	rawTok, _, err := s.mintUserSessionToken(r.Context(), ps, user, st.Device)
	if err != nil {
		fail(err.Error())
		return
	}
	if strings.EqualFold(strings.TrimSpace(st.Device), "web") {
		s.mu.Lock()
		delete(s.oauthStates, state)
		s.mu.Unlock()
		if s.cacheExt != nil {
			_ = s.cacheExt.DeleteRoute(r.Context(), "lyon:oauth:state:"+state)
		}
		setSessionCookie(w, r, rawTok)
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	st.Status = "completed"
	st.Token = rawTok
	st.User = user
	s.saveOAuthState(state, st)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, "<h2>✓ Lyon 登录成功</h2><p>欢迎回来，<strong>%s</strong>！现在可以关闭此页面并回到终端。</p>", html.EscapeString(user.Username))
}

func (s *PublicServer) handleAuthOAuthPoll(w http.ResponseWriter, r *http.Request) {
	state := strings.TrimSpace(r.PathValue("state"))
	st, ok := s.loadOAuthState(r.Context(), state)
	if !ok {
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", "oauth login state expired or unknown")
		return
	}
	if st.Status == "completed" {
		// One-time retrieval: clear token after successful poll
		s.mu.Lock()
		delete(s.oauthStates, state)
		s.mu.Unlock()
		if s.cacheExt != nil {
			_ = s.cacheExt.DeleteRoute(r.Context(), "lyon:oauth:state:"+state)
		}
		setSessionCookie(w, r, st.Token)
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "completed",
			"token":  st.Token,
			"user":   st.User,
		})
		return
	}
	if st.Status == "failed" {
		writeError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", cmp.Or(st.Error, "oauth login failed"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "pending"})
}
