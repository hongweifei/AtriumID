package crypto

import (
	"encoding/base64"
	"testing"
)

func newCipher(t *testing.T) *FieldCipher {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	cipher, err := NewFieldCipher(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatalf("new cipher: %v", err)
	}
	return cipher
}

func TestSealOpenRoundTrip(t *testing.T) {
	cipher := newCipher(t)
	sealed, err := cipher.Seal([]byte("JBSWY3DPEHPK3PXP"), []byte("user-1"))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	plaintext, err := cipher.Open(sealed, []byte("user-1"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if string(plaintext) != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("plaintext = %q", plaintext)
	}
}

func TestOpenRejectsWrongAssociatedData(t *testing.T) {
	cipher := newCipher(t)
	sealed, err := cipher.Seal([]byte("secret"), []byte("user-1"))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if _, err := cipher.Open(sealed, []byte("user-2")); err == nil {
		t.Fatal("expected associated data mismatch")
	}
}

func TestNewFieldCipherRejectsShortKey(t *testing.T) {
	if _, err := NewFieldCipher(base64.StdEncoding.EncodeToString([]byte("short"))); err == nil {
		t.Fatal("expected key length error")
	}
}
