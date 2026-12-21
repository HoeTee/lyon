package secretbox

import (
	"strings"
	"testing"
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
