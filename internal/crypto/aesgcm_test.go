package crypto

import (
	"bytes"
	"crypto/rand"
	"testing"
)

func TestEncryptDecryptStream_MultiFrame(t *testing.T) {
	salt, err := GenerateSalt()
	if err != nil {
		t.Fatalf("GenerateSalt: %v", err)
	}
	key := DeriveKey([]byte("test-passphrase"), salt)

	// 2.5 MiB -> spans 3 frames (1 MiB + 1 MiB + 0.5 MiB)
	plaintext := make([]byte, 2*1024*1024+512*1024)
	if _, err := rand.Read(plaintext); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}

	var encBuf bytes.Buffer
	if err := EncryptStream(key, bytes.NewReader(plaintext), &encBuf); err != nil {
		t.Fatalf("EncryptStream: %v", err)
	}

	var decBuf bytes.Buffer
	if err := DecryptStream(key, bytes.NewReader(encBuf.Bytes()), &decBuf); err != nil {
		t.Fatalf("DecryptStream: %v", err)
	}

	if !bytes.Equal(plaintext, decBuf.Bytes()) {
		t.Fatalf("decrypted output mismatch: got %d bytes, want %d", decBuf.Len(), len(plaintext))
	}
}

func TestDecryptStream_WrongKeyAndCorruption(t *testing.T) {
	salt, _ := GenerateSalt()
	key := DeriveKey([]byte("correct-key"), salt)
	wrongKey := DeriveKey([]byte("wrong-key"), salt)

	plaintext := []byte("sensitive passthrough data for crompressor streaming encryption test")
	var encBuf bytes.Buffer
	if err := EncryptStream(key, bytes.NewReader(plaintext), &encBuf); err != nil {
		t.Fatalf("EncryptStream: %v", err)
	}

	// Wrong key must fail
	var out bytes.Buffer
	if err := DecryptStream(wrongKey, bytes.NewReader(encBuf.Bytes()), &out); err == nil {
		t.Fatalf("expected error with wrong key, got nil")
	}

	// Bit flip in ciphertext must fail
	corrupted := bytes.Clone(encBuf.Bytes())
	corrupted[len(corrupted)-1] ^= 0xFF
	out.Reset()
	if err := DecryptStream(key, bytes.NewReader(corrupted), &out); err == nil {
		t.Fatalf("expected error on corrupted stream, got nil")
	}
}

func TestDecryptStream_LegacyFallback(t *testing.T) {
	salt, _ := GenerateSalt()
	key := DeriveKey([]byte("legacy-key"), salt)

	plaintext := []byte("legacy single-buffer encrypted passthrough payload")
	legacyCipher, err := Encrypt(key, plaintext)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}

	var decBuf bytes.Buffer
	if err := DecryptStream(key, bytes.NewReader(legacyCipher), &decBuf); err != nil {
		t.Fatalf("DecryptStream legacy fallback failed: %v", err)
	}
	if !bytes.Equal(plaintext, decBuf.Bytes()) {
		t.Fatalf("legacy decrypted output mismatch")
	}
}
