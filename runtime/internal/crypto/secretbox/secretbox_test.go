package secretbox

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/scrypt"
)

func TestEncryptDecryptAndTamper(t *testing.T) {
	box, err := New("super-secret-master-key")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ct1, err := box.Encrypt("sk-live-1234567890abcdef")
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	ct2, err := box.Encrypt("sk-live-1234567890abcdef")
	if err != nil {
		t.Fatalf("Encrypt 2: %v", err)
	}
	if ct1 == ct2 {
		t.Fatal("expected random nonces to produce distinct ciphertexts")
	}
	pt, err := box.Decrypt(ct1)
	if err != nil || pt != "sk-live-1234567890abcdef" {
		t.Fatalf("Decrypt mismatch: pt=%q err=%v", pt, err)
	}
	if _, err := box.Decrypt(ct1 + "x"); err == nil {
		t.Fatal("expected tampered ciphertext to fail authentication")
	}
	other, _ := New("different-master-key")
	if _, err := other.Decrypt(ct1); err == nil {
		t.Fatal("expected wrong master key to fail decryption")
	}
}

func TestPasswordHashAndMask(t *testing.T) {
	h, err := HashPassword("correct-horse-battery")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !VerifyPassword("correct-horse-battery", h) {
		t.Fatal("expected valid password to verify")
	}
	if VerifyPassword("wrong-password", h) {
		t.Fatal("expected invalid password to fail")
	}
	if got := MaskSecret("sk-proj-abcdef123456"); got != "sk-p***3456" {
		t.Fatalf("unexpected mask: %q", got)
	}
	tok, err := GenerateToken("lyon_u_")
	if err != nil || !strings.HasPrefix(tok, "lyon_u_") || len(tok) < 40 {
		t.Fatalf("unexpected token: %q err=%v", tok, err)
	}
}

func TestVerifyPasswordCustomScryptParamsAndBounds(t *testing.T) {
	salt := []byte("0123456789abcdef")
	dk, err := scrypt.Key([]byte("custom-pass-42"), salt, 16384, 4, 2, 32)
	if err != nil {
		t.Fatalf("scrypt.Key: %v", err)
	}
	stored := fmt.Sprintf("scrypt$16384$4$2$%s$%s",
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk),
	)
	if !VerifyPassword("custom-pass-42", stored) {
		t.Fatal("expected VerifyPassword to honor custom scrypt N=16384/r=4/p=2")
	}
	if VerifyPassword("wrong-pass", stored) {
		t.Fatal("expected wrong password to fail with custom scrypt params")
	}

	// Out-of-bounds / DoS parameters must be rejected safely without OOM or panic.
	badHashes := []string{
		fmt.Sprintf("scrypt$%d$8$1$%s$%s", 1<<24, base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(dk)), // huge N
		fmt.Sprintf("scrypt$30000$8$1$%s$%s", base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(dk)),     // non power-of-2 N
		fmt.Sprintf("scrypt$512$8$1$%s$%s", base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(dk)),       // too small N
		fmt.Sprintf("scrypt$32768$99$1$%s$%s", base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(dk)),    // huge r
		fmt.Sprintf("scrypt$32768$8$99$%s$%s", base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(dk)),    // huge p
	}
	for _, h := range badHashes {
		if VerifyPassword("custom-pass-42", h) {
			t.Errorf("expected unsafe scrypt hash %q to be rejected", h)
		}
	}
}
