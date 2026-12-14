package crypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"

	"golang.org/x/crypto/pbkdf2"
)

const (
	// streamMagic identifies a framed streaming AES-256-GCM payload.
	streamMagic = "CSTR"
	// streamChunkSize is the plaintext chunk size per AEAD frame (1 MiB).
	streamChunkSize = 1 << 20
	// maxStreamFrameSize bounds a single encrypted frame to prevent OOM on forged lengths.
	maxStreamFrameSize = (16 << 20) + 1024
)

// DeriveKey implements PBKDF2 for password-based key derivation.
// Uses 100,000 iterations of SHA-256 for resistance to brute-force.
func DeriveKey(password []byte, salt []byte) []byte {
	return pbkdf2.Key(password, salt, 100000, 32, sha256.New)
}

// GenerateSalt creates a cryptographically secure random 16-byte salt.
func GenerateSalt() ([]byte, error) {
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, err
	}
	return salt, nil
}

// Encrypt payload with AES-256-GCM.
// Returns a byte slice containing: [nonce (12 bytes)][ciphertext + tag]
func Encrypt(key []byte, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	aesgcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	// Never use more than 2^32 random nonces with a given key because of the risk of a repeat.
	nonce := make([]byte, aesgcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}

	// seal appends the ciphertext and Mac tag directly to the nonce
	ciphertext := aesgcm.Seal(nonce, nonce, plaintext, nil)
	return ciphertext, nil
}

// Decrypt an AES-256-GCM payload formatted by Encrypt.
func Decrypt(key []byte, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	aesgcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	nonceSize := aesgcm.NonceSize()
	if len(ciphertext) < nonceSize {
		return nil, fmt.Errorf("crypto: ciphertext too short")
	}

	nonce, encryptedData := ciphertext[:nonceSize], ciphertext[nonceSize:]

	plaintext, err := aesgcm.Open(nil, nonce, encryptedData, nil)
	if err != nil {
		return nil, fmt.Errorf("crypto: decryption failed (wrong key or corrupted data): %w", err)
	}

	return plaintext, nil
}

// EncryptStream encrypts data from r into w in fixed-size AES-256-GCM frames,
// keeping memory usage O(1) regardless of input size.
// Frame layout: "CSTR" followed by zero or more [uint32 frameLen][nonce(12) + ciphertext + tag],
// with the 8-byte little-endian frame index authenticated as AAD.
func EncryptStream(key []byte, r io.Reader, w io.Writer) error {
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	aesgcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}

	if _, err := w.Write([]byte(streamMagic)); err != nil {
		return err
	}

	buf := make([]byte, streamChunkSize)
	nonce := make([]byte, aesgcm.NonceSize())
	var lenBuf [4]byte
	var aad [8]byte
	var frameIdx uint64

	for {
		n, readErr := io.ReadFull(r, buf)
		if readErr == io.ErrUnexpectedEOF {
			readErr = io.EOF
		}
		if n > 0 {
			if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
				return err
			}
			binary.LittleEndian.PutUint64(aad[:], frameIdx)
			frameIdx++

			sealed := aesgcm.Seal(nil, nonce, buf[:n], aad[:])
			frameLen := uint32(len(nonce) + len(sealed))
			binary.LittleEndian.PutUint32(lenBuf[:], frameLen)

			if _, err := w.Write(lenBuf[:]); err != nil {
				return err
			}
			if _, err := w.Write(nonce); err != nil {
				return err
			}
			if _, err := w.Write(sealed); err != nil {
				return err
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	return nil
}

// DecryptStream decrypts a stream written by EncryptStream in O(1) memory.
// If the stream does not start with the "CSTR" magic, it falls back to legacy
// single-buffer Decrypt for backwards compatibility with older files.
func DecryptStream(key []byte, r io.Reader, w io.Writer) error {
	var magic [4]byte
	n, err := io.ReadFull(r, magic[:])
	if err == io.EOF && n == 0 {
		return fmt.Errorf("crypto: empty ciphertext")
	}
	if err != nil && err != io.ErrUnexpectedEOF {
		return err
	}

	if n < 4 || string(magic[:]) != streamMagic {
		// Legacy single-buffer ciphertext fallback
		rest, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		full := append(bytes.Clone(magic[:n]), rest...)
		plain, err := Decrypt(key, full)
		if err != nil {
			return err
		}
		_, err = w.Write(plain)
		return err
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	aesgcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonceSize := aesgcm.NonceSize()

	var lenBuf [4]byte
	var aad [8]byte
	var frameIdx uint64

	for {
		_, err := io.ReadFull(r, lenBuf[:])
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("crypto: truncated stream frame header: %w", err)
		}
		frameLen := binary.LittleEndian.Uint32(lenBuf[:])
		if frameLen < uint32(nonceSize) || frameLen > maxStreamFrameSize {
			return fmt.Errorf("crypto: invalid stream frame size %d", frameLen)
		}

		frame := make([]byte, frameLen)
		if _, err := io.ReadFull(r, frame); err != nil {
			return fmt.Errorf("crypto: truncated stream frame payload: %w", err)
		}

		binary.LittleEndian.PutUint64(aad[:], frameIdx)
		frameIdx++

		plain, err := aesgcm.Open(nil, frame[:nonceSize], frame[nonceSize:], aad[:])
		if err != nil {
			return fmt.Errorf("crypto: stream decryption failed at frame %d (wrong key or corrupted data): %w", frameIdx-1, err)
		}
		if _, err := w.Write(plain); err != nil {
			return err
		}
	}
	return nil
}
