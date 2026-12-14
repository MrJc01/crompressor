package crypto_test

import (
	"bytes"
	"crypto/sha256"
	"testing"

	"github.com/MrJc01/crompressor/pkg/crypto"
)

func TestCryptoWrapper_AESGCMAndConvergent(t *testing.T) {
	salt, err := crypto.GenerateSalt()
	if err != nil {
		t.Fatalf("GenerateSalt: %v", err)
	}
	if len(salt) != 16 {
		t.Fatalf("expected 16-byte salt, got %d", len(salt))
	}

	key := crypto.DeriveKey([]byte("secret-password"), salt)
	plain := []byte("hello crompressor public crypto wrapper")

	ct, err := crypto.Encrypt(key, plain)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	got, err := crypto.Decrypt(key, ct)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("Decrypt mismatch: got %q, want %q", got, plain)
	}

	globalSecret := []byte("org-secret")
	c1, err := crypto.ConvergentEncrypt(globalSecret, plain)
	if err != nil {
		t.Fatalf("ConvergentEncrypt: %v", err)
	}
	c2, err := crypto.ConvergentEncrypt(globalSecret, plain)
	if err != nil {
		t.Fatalf("ConvergentEncrypt second call: %v", err)
	}
	if !bytes.Equal(c1, c2) {
		t.Fatalf("ConvergentEncrypt should be deterministic for identical input")
	}
	dec, err := crypto.ConvergentDecryptWithHash(globalSecret, sha256.Sum256(plain), c1)
	if err != nil {
		t.Fatalf("ConvergentDecryptWithHash: %v", err)
	}
	if !bytes.Equal(dec, plain) {
		t.Fatalf("ConvergentDecryptWithHash mismatch")
	}

	var encStream, decStream bytes.Buffer
	if err := crypto.EncryptStream(key, bytes.NewReader(plain), &encStream); err != nil {
		t.Fatalf("EncryptStream: %v", err)
	}
	if err := crypto.DecryptStream(key, bytes.NewReader(encStream.Bytes()), &decStream); err != nil {
		t.Fatalf("DecryptStream: %v", err)
	}
	if !bytes.Equal(decStream.Bytes(), plain) {
		t.Fatalf("DecryptStream mismatch")
	}
}
