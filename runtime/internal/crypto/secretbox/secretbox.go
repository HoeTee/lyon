package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"golang.org/x/crypto/scrypt"
)

const (
	encPrefix        = "v1:"
	scryptN          = 32768
	scryptR          = 8
	scryptP          = 1
	scryptKeyLn      = 32
	minScryptN       = 1024
	maxScryptN       = 1 << 20
	maxScryptR       = 32
	maxScryptP       = 16
	maxScryptMemByte = 256 << 20 // 256 MiB DoS cap
)

// Box provides authenticated AES-256-GCM encryption for Control Plane stored credentials
// (LLM API keys, Git PATs, OAuth tokens). Brain and CLI clients never possess the key.
type Box struct {
	aead cipher.AEAD
}

// New derives a 32-byte AES-256-GCM key from masterSecret via HKDF-SHA256.
func New(masterSecret string) (*Box, error) {
	if strings.TrimSpace(masterSecret) == "" {
		return nil, errors.New("secretbox: master secret is required")
	}
	key, err := hkdf.Key(sha256.New, []byte(masterSecret), []byte("lyon-core-secretbox-salt-v1"), "lyon-credentials", 32)
	if err != nil {
		return nil, fmt.Errorf("secretbox hkdf: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secretbox cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secretbox gcm: %w", err)
	}
	return &Box{aead: aead}, nil
}

// Encrypt encrypts plaintext into a versioned base64 token ("v1:...").
// Empty plaintext returns empty string (e.g., keyless Ollama endpoints).
func (b *Box) Encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("secretbox nonce: %w", err)
	}
	ct := b.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return encPrefix + base64.RawStdEncoding.EncodeToString(ct), nil
}

// Decrypt decrypts a versioned token produced by Encrypt.
func (b *Box) Decrypt(encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	if !strings.HasPrefix(encoded, encPrefix) {
		return "", errors.New("secretbox: unsupported ciphertext version")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(encoded, encPrefix))
	if err != nil {
		return "", fmt.Errorf("secretbox decode: %w", err)
	}
	ns := b.aead.NonceSize()
	if len(raw) < ns {
		return "", errors.New("secretbox: ciphertext too short")
	}
	pt, err := b.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", fmt.Errorf("secretbox open: %w", err)
	}
	return string(pt), nil
}

// HashPassword hashes a user password with scrypt and a random 16-byte salt.
func HashPassword(password string) (string, error) {
	if len(password) < 6 {
		return "", errors.New("password must be at least 6 characters")
	}
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return "", err
	}
	dk, err := scrypt.Key([]byte(password), salt, scryptN, scryptR, scryptP, scryptKeyLn)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("scrypt$%d$%d$%d$%s$%s",
		scryptN, scryptR, scryptP,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk),
	), nil
}

// VerifyPassword compares a plaintext password against a stored scrypt hash in constant time,
// honoring the stored N/r/p cost parameters within safe DoS bounds.
func VerifyPassword(password, stored string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		return false
	}
	n, errN := strconv.Atoi(parts[1])
	r, errR := strconv.Atoi(parts[2])
	p, errP := strconv.Atoi(parts[3])
	if errN != nil || errR != nil || errP != nil {
		return false
	}
	if n < minScryptN || n > maxScryptN || (n&(n-1)) != 0 {
		return false
	}
	if r < 1 || r > maxScryptR || p < 1 || p > maxScryptP {
		return false
	}
	if int64(n)*int64(r)*128 > maxScryptMemByte {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) < 16 || len(want) > 64 {
		return false
	}
	dk, err := scrypt.Key([]byte(password), salt, n, r, p, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(dk, want) == 1
}

// HashToken returns a SHA-256 hex digest suitable for indexing bearer tokens in PostgreSQL.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// GenerateToken mints a cryptographically random bearer token with the given prefix (e.g. "lyon_u_").
func GenerateToken(prefix string) (string, error) {
	buf := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// MaskSecret returns a safe preview hint (e.g. "sk-***9f2a") without leaking the full secret.
func MaskSecret(secret string) string {
	s := strings.TrimSpace(secret)
	if s == "" {
		return "(none)"
	}
	if len(s) <= 8 {
		return "****"
	}
	prefixLen := 3
	if strings.HasPrefix(s, "sk-") || strings.HasPrefix(s, "ghp_") || strings.HasPrefix(s, "gho_") {
		prefixLen = 4
	}
	return s[:prefixLen] + "***" + s[len(s)-4:]
}
