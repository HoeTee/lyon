package authdefault

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// ErrUnauthorized indicates missing, malformed, or expired credentials.
var ErrUnauthorized = errors.New("unauthorized")

// StaticKey defines a static API key mapped to a human user or admin principal.
type StaticKey struct {
	UserID string `json:"user_id"`
	Role   string `json:"role"` // "user" | "admin"
}

// Config configures the default AuthAndRBAC provider.
type Config struct {
	JWTSecret  string
	StaticKeys map[string]StaticKey // apiKey -> StaticKey
	Repo       seams.Repository     // optional repository for AuthorizeResource ownership checks
	Now        func() time.Time
}

// Provider implements seams.AuthAndRBAC using static API keys and HS256 JWTs.
type Provider struct {
	mu         sync.RWMutex
	jwtSecret  []byte
	staticKeys map[string]StaticKey
	repo       seams.Repository
	now        func() time.Time
}

var _ seams.AuthAndRBAC = (*Provider)(nil)

// New creates a new default AuthAndRBAC provider.
func New(cfg Config) *Provider {
	keys := make(map[string]StaticKey, len(cfg.StaticKeys))
	for k, v := range cfg.StaticKeys {
		role := strings.TrimSpace(v.Role)
		if role == "" {
			role = "user"
		}
		keys[k] = StaticKey{UserID: v.UserID, Role: role}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Provider{
		jwtSecret:  []byte(cfg.JWTSecret),
		staticKeys: keys,
		repo:       cfg.Repo,
		now:        nowFn,
	}
}

// AddStaticKey registers or updates a static API key dynamically.
func (p *Provider) AddStaticKey(apiKey, userID, role string) {
	if role == "" {
		role = "user"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.staticKeys[apiKey] = StaticKey{UserID: userID, Role: role}
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

type jwtClaims struct {
	Sub    string       `json:"sub"`
	Role   string       `json:"role"`
	Origin seams.Origin `json:"origin"`
	BotID  string       `json:"bot_id,omitempty"`
	Iat    int64        `json:"iat"`
	Exp    int64        `json:"exp"`
}

// IssueHumanToken mints an HS256 JWT with HUMAN_ORIGIN.
func (p *Provider) IssueHumanToken(userID, role string, ttl time.Duration) (string, error) {
	if userID == "" {
		return "", errors.New("userID is required")
	}
	if role == "" {
		role = "user"
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return p.signJWT(jwtClaims{
		Sub:    userID,
		Role:   role,
		Origin: seams.OriginHuman,
		Iat:    p.now().UTC().Unix(),
		Exp:    p.now().UTC().Add(ttl).Unix(),
	})
}

// IssueBotToken mints an HS256 JWT with BOT_ORIGIN (strictly blocked from human-only endpoints).
func (p *Provider) IssueBotToken(userID, botID string, ttl time.Duration) (string, error) {
	if userID == "" || botID == "" {
		return "", errors.New("userID and botID are required")
	}
	if ttl <= 0 {
		ttl = time.Hour
	}
	return p.signJWT(jwtClaims{
		Sub:    userID,
		Role:   "user",
		Origin: seams.OriginBot,
		BotID:  botID,
		Iat:    p.now().UTC().Unix(),
		Exp:    p.now().UTC().Add(ttl).Unix(),
	})
}

func (p *Provider) signJWT(claims jwtClaims) (string, error) {
	if len(p.jwtSecret) == 0 {
		return "", errors.New("jwt secret not configured")
	}
	hdrBytes, err := json.Marshal(jwtHeader{Alg: "HS256", Typ: "JWT"})
	if err != nil {
		return "", err
	}
	claimBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(claimBytes)
	mac := hmac.New(sha256.New, p.jwtSecret)
	mac.Write([]byte(signingInput))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sig, nil
}

// Authenticate validates a bearer token (static API key or HS256 JWT).
func (p *Provider) Authenticate(ctx context.Context, bearer string) (seams.Principal, error) {
	if err := ctx.Err(); err != nil {
		return seams.Principal{}, err
	}
	tok := strings.TrimSpace(bearer)
	if len(tok) >= 7 && strings.EqualFold(tok[:7], "bearer ") {
		tok = strings.TrimSpace(tok[7:])
	}
	if tok == "" {
		return seams.Principal{}, ErrUnauthorized
	}

	// 1. Check static API keys (constant-time scan to avoid timing leaks).
	p.mu.RLock()
	var matched StaticKey
	found := false
	for k, v := range p.staticKeys {
		if len(k) == len(tok) && subtle.ConstantTimeCompare([]byte(k), []byte(tok)) == 1 {
			matched = v
			found = true
		}
	}
	p.mu.RUnlock()
	if found {
		return seams.Principal{
			UserID: matched.UserID,
			Role:   matched.Role,
			Origin: seams.OriginHuman,
		}, nil
	}

	// 1b. Check revocable database user tokens (lyon_u_... / PATs).
	if ps, ok := p.repo.(seams.PlatformStore); ok && ps != nil {
		if ut, u, err := ps.LookupUserToken(ctx, secretbox.HashToken(tok)); err == nil && ut != nil && u != nil {
			now := p.now().UTC()
			if u.Status != "ACTIVE" || (!ut.ExpiresAt.IsZero() && !ut.ExpiresAt.After(now)) {
				return seams.Principal{}, ErrUnauthorized
			}
			if now.Sub(ut.LastUsedAt) > time.Hour {
				_ = ps.TouchUserToken(ctx, ut.TokenID, now, now.Add(30*24*time.Hour))
			}
			role := strings.TrimSpace(u.Role)
			if role == "" {
				role = "user"
			}
			return seams.Principal{
				UserID: u.UserID,
				Role:   role,
				Origin: seams.OriginHuman,
			}, nil
		}
	}

	// 2. Parse and verify HS256 JWT.
	if len(p.jwtSecret) == 0 {
		return seams.Principal{}, ErrUnauthorized
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return seams.Principal{}, ErrUnauthorized
	}
	hdrRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return seams.Principal{}, ErrUnauthorized
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hdrRaw, &hdr); err != nil || hdr.Alg != "HS256" {
		return seams.Principal{}, ErrUnauthorized
	}

	signingInput := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, p.jwtSecret)
	mac.Write([]byte(signingInput))
	expectedSig := mac.Sum(nil)

	gotSig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(expectedSig, gotSig) {
		return seams.Principal{}, ErrUnauthorized
	}

	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return seams.Principal{}, ErrUnauthorized
	}
	var claims jwtClaims
	if err := json.Unmarshal(claimsRaw, &claims); err != nil {
		return seams.Principal{}, ErrUnauthorized
	}
	if claims.Sub == "" || claims.Exp <= p.now().UTC().Unix() {
		return seams.Principal{}, ErrUnauthorized
	}
	if claims.Origin == "" {
		claims.Origin = seams.OriginHuman
	}
	if claims.Origin != seams.OriginHuman && claims.Origin != seams.OriginBot {
		return seams.Principal{}, ErrUnauthorized
	}
	if claims.Origin == seams.OriginBot && claims.Role == "admin" {
		return seams.Principal{}, seams.ErrForbidden
	}
	if claims.Role == "" {
		claims.Role = "user"
	}

	return seams.Principal{
		UserID: claims.Sub,
		Role:   claims.Role,
		Origin: claims.Origin,
		BotID:  claims.BotID,
	}, nil
}

// RequireHumanOrigin blocks BOT_ORIGIN tokens from invoking human-only endpoints (Invariant I6).
func (p *Provider) RequireHumanOrigin(pr seams.Principal) error {
	if pr.Origin == seams.OriginHuman {
		return nil
	}
	return seams.ErrForbidden
}

// RequireAdmin verifies that the caller is a human administrator.
func (p *Provider) RequireAdmin(pr seams.Principal) error {
	if pr.Origin == seams.OriginHuman && pr.Role == "admin" {
		return nil
	}
	return seams.ErrForbidden
}

// AuthorizeResource enforces per-user resource ownership (admins with HUMAN_ORIGIN bypass).
func (p *Provider) AuthorizeResource(ctx context.Context, pr seams.Principal, kind, resourceID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if pr.UserID == "" {
		return seams.ErrForbidden
	}
	if pr.Origin == seams.OriginHuman && pr.Role == "admin" {
		return nil
	}
	if kind == "user" {
		if resourceID != pr.UserID {
			return seams.ErrForbidden
		}
		return nil
	}
	if p.repo == nil {
		return nil
	}
	switch kind {
	case "session":
		if _, err := p.repo.GetSession(ctx, pr.UserID, resourceID); err != nil {
			if errors.Is(err, seams.ErrNotFound) {
				return seams.ErrForbidden
			}
			return err
		}
		return nil
	case "workspace":
		if _, err := p.repo.GetWorkspace(ctx, pr.UserID, resourceID); err != nil {
			if errors.Is(err, seams.ErrNotFound) {
				return seams.ErrForbidden
			}
			return err
		}
		return nil
	case "bot":
		if _, err := p.repo.GetBot(ctx, pr.UserID, resourceID); err != nil {
			if errors.Is(err, seams.ErrNotFound) {
				return seams.ErrForbidden
			}
			return err
		}
		return nil
	case "inbox_item":
		if _, err := p.repo.GetUserInboxItem(ctx, pr.UserID, resourceID); err != nil {
			if errors.Is(err, seams.ErrNotFound) {
				return seams.ErrForbidden
			}
			return err
		}
		return nil
	case "artifact":
		if _, err := p.repo.GetArtifact(ctx, pr.UserID, resourceID); err != nil {
			if errors.Is(err, seams.ErrNotFound) {
				return seams.ErrForbidden
			}
			return err
		}
		return nil
	case "thread":
		th, err := p.repo.GetThread(ctx, resourceID)
		if err != nil {
			if errors.Is(err, seams.ErrNotFound) {
				return seams.ErrForbidden
			}
			return err
		}
		if th.UserID != pr.UserID {
			return seams.ErrForbidden
		}
		return nil
	default:
		return fmt.Errorf("%w: unknown resource kind %q", seams.ErrForbidden, kind)
	}
}
