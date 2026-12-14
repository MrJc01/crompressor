package crypto

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/pbkdf2"
)

// KDFMode identifies the key derivation algorithm stored in the .crom header.
const (
	KDFNone           uint8 = 0
	KDFLegacyPBKDF2   uint8 = 1 // PBKDF2-HMAC-SHA256, 100,000 iterations (legacy v2-v9 default)
	KDFArgon2Standard uint8 = 2 // Argon2id: time=3, memory=64 MiB, threads=4
	KDFArgon2High     uint8 = 3 // Argon2id: time=4, memory=128 MiB, threads=4
	KDFArgon2Paranoid uint8 = 4 // Argon2id: time=6, memory=256 MiB, threads=4
	KDFPBKDF2Strong   uint8 = 5 // PBKDF2-HMAC-SHA256, 600,000 iterations (OWASP 2023)
	KDFCustom         uint8 = 6 // User-specified exact parameters via --kdf
)

// KDFConfig holds the exact parameters for password-based key derivation.
type KDFConfig struct {
	Mode       uint8
	Algorithm  string // "argon2id" or "pbkdf2"
	Time       uint32 // Argon2id iterations
	MemoryKiB  uint32 // Argon2id memory in KiB
	Threads    uint8  // Argon2id parallelism
	Iterations int    // PBKDF2 iterations
}

// DefaultKDFConfig returns the recommended Argon2id Standard configuration.
func DefaultKDFConfig() KDFConfig {
	return KDFConfig{
		Mode:      KDFArgon2Standard,
		Algorithm: "argon2id",
		Time:      3,
		MemoryKiB: 64 * 1024, // 64 MiB
		Threads:   4,
	}
}

// ParseKDFSpec parses either a named preset or exact user-defined KDF parameters.
//
// Supported presets:
//   - "" or "standard" : Argon2id (time=3, memory=64 MiB, threads=4)
//   - "high"           : Argon2id (time=4, memory=128 MiB, threads=4)
//   - "paranoid"       : Argon2id (time=6, memory=256 MiB, threads=4)
//   - "pbkdf2" / "pbkdf2-600k" : PBKDF2-HMAC-SHA256 (600,000 iterations)
//   - "legacy"         : PBKDF2-HMAC-SHA256 (100,000 iterations)
//
// Supported exact specs:
//   - "argon2id:time=5,memory=131072,threads=4" (memory in KiB, or suffix MB/MiB)
//   - "pbkdf2:iter=800000"
func ParseKDFSpec(spec string) (KDFConfig, error) {
	s := strings.TrimSpace(strings.ToLower(spec))
	switch s {
	case "", "standard", "argon2id":
		return DefaultKDFConfig(), nil
	case "high":
		return KDFConfig{
			Mode:      KDFArgon2High,
			Algorithm: "argon2id",
			Time:      4,
			MemoryKiB: 128 * 1024,
			Threads:   4,
		}, nil
	case "paranoid":
		return KDFConfig{
			Mode:      KDFArgon2Paranoid,
			Algorithm: "argon2id",
			Time:      6,
			MemoryKiB: 256 * 1024,
			Threads:   4,
		}, nil
	case "pbkdf2", "pbkdf2-600k":
		return KDFConfig{
			Mode:       KDFPBKDF2Strong,
			Algorithm:  "pbkdf2",
			Iterations: 600000,
		}, nil
	case "legacy", "pbkdf2-100k":
		return KDFConfig{
			Mode:       KDFLegacyPBKDF2,
			Algorithm:  "pbkdf2",
			Iterations: 100000,
		}, nil
	}

	if strings.HasPrefix(s, "argon2id:") {
		cfg := DefaultKDFConfig()
		cfg.Mode = KDFCustom
		params := strings.TrimPrefix(s, "argon2id:")
		for _, kv := range strings.Split(params, ",") {
			kv = strings.TrimSpace(kv)
			if kv == "" {
				continue
			}
			parts := strings.SplitN(kv, "=", 2)
			if len(parts) != 2 {
				return KDFConfig{}, fmt.Errorf("kdf: invalid argon2id parameter %q", kv)
			}
			k, v := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			switch k {
			case "time", "t", "iter":
				n, err := strconv.ParseUint(v, 10, 32)
				if err != nil || n < 1 {
					return KDFConfig{}, fmt.Errorf("kdf: invalid time %q (must be >= 1)", v)
				}
				cfg.Time = uint32(n)
			case "memory", "mem", "m":
				memKiB, err := parseMemoryKiB(v)
				if err != nil || memKiB < 8*1024 {
					return KDFConfig{}, fmt.Errorf("kdf: invalid memory %q (must be >= 8192 KiB / 8MB)", v)
				}
				cfg.MemoryKiB = memKiB
			case "threads", "p", "parallelism":
				n, err := strconv.ParseUint(v, 10, 8)
				if err != nil || n < 1 {
					return KDFConfig{}, fmt.Errorf("kdf: invalid threads %q (must be 1..255)", v)
				}
				cfg.Threads = uint8(n)
			default:
				return KDFConfig{}, fmt.Errorf("kdf: unknown argon2id parameter %q", k)
			}
		}
		return cfg, nil
	}

	if strings.HasPrefix(s, "pbkdf2:") {
		cfg := KDFConfig{
			Mode:       KDFCustom,
			Algorithm:  "pbkdf2",
			Iterations: 600000,
		}
		params := strings.TrimPrefix(s, "pbkdf2:")
		for _, kv := range strings.Split(params, ",") {
			kv = strings.TrimSpace(kv)
			if kv == "" {
				continue
			}
			parts := strings.SplitN(kv, "=", 2)
			if len(parts) != 2 {
				return KDFConfig{}, fmt.Errorf("kdf: invalid pbkdf2 parameter %q", kv)
			}
			k, v := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			switch k {
			case "iter", "iterations", "i":
				n, err := strconv.Atoi(v)
				if err != nil || n < 10000 {
					return KDFConfig{}, fmt.Errorf("kdf: invalid pbkdf2 iterations %q (must be >= 10000)", v)
				}
				cfg.Iterations = n
			default:
				return KDFConfig{}, fmt.Errorf("kdf: unknown pbkdf2 parameter %q", k)
			}
		}
		return cfg, nil
	}

	return KDFConfig{}, fmt.Errorf("kdf: unknown spec %q (use standard, high, paranoid, pbkdf2, legacy, argon2id:time=...,memory=...,threads=..., or pbkdf2:iter=...)", spec)
}

func parseMemoryKiB(v string) (uint32, error) {
	if strings.HasSuffix(v, "mib") || strings.HasSuffix(v, "mb") {
		numStr := strings.TrimSuffix(strings.TrimSuffix(v, "mib"), "mb")
		n, err := strconv.ParseUint(numStr, 10, 32)
		if err != nil {
			return 0, err
		}
		return uint32(n * 1024), nil
	}
	if strings.HasSuffix(v, "kib") || strings.HasSuffix(v, "kb") {
		numStr := strings.TrimSuffix(strings.TrimSuffix(v, "kib"), "kb")
		n, err := strconv.ParseUint(numStr, 10, 32)
		if err != nil {
			return 0, err
		}
		return uint32(n), nil
	}
	n, err := strconv.ParseUint(v, 10, 32)
	if err != nil {
		return 0, err
	}
	return uint32(n), nil
}

// KDFModeName returns a human-readable name for a header KDFMode byte.
func KDFModeName(mode uint8) string {
	switch mode {
	case KDFNone:
		return "none"
	case KDFLegacyPBKDF2:
		return "pbkdf2-100k (legacy)"
	case KDFArgon2Standard:
		return "argon2id (standard: t=3, 64MiB, p=4)"
	case KDFArgon2High:
		return "argon2id (high: t=4, 128MiB, p=4)"
	case KDFArgon2Paranoid:
		return "argon2id (paranoid: t=6, 256MiB, p=4)"
	case KDFPBKDF2Strong:
		return "pbkdf2-600k"
	case KDFCustom:
		return "custom (--kdf)"
	default:
		return fmt.Sprintf("unknown(%d)", mode)
	}
}

// DeriveKeyWithConfig derives a 32-byte AES-256 key using the given KDFConfig.
func DeriveKeyWithConfig(password []byte, salt []byte, cfg KDFConfig) []byte {
	if cfg.Algorithm == "argon2id" {
		return argon2.IDKey(password, salt, cfg.Time, cfg.MemoryKiB, cfg.Threads, 32)
	}
	iter := cfg.Iterations
	if iter <= 0 {
		iter = 100000
	}
	return pbkdf2.Key(password, salt, iter, 32, sha256.New)
}

// DeriveKeyForMode derives a 32-byte AES-256 key according to the header's KDFMode.
// For KDFCustom, customSpec must be provided (matching the --kdf used at pack time).
func DeriveKeyForMode(password []byte, salt []byte, mode uint8, customSpec string) ([]byte, error) {
	switch mode {
	case KDFLegacyPBKDF2, KDFNone:
		return pbkdf2.Key(password, salt, 100000, 32, sha256.New), nil
	case KDFArgon2Standard:
		cfg, _ := ParseKDFSpec("standard")
		return DeriveKeyWithConfig(password, salt, cfg), nil
	case KDFArgon2High:
		cfg, _ := ParseKDFSpec("high")
		return DeriveKeyWithConfig(password, salt, cfg), nil
	case KDFArgon2Paranoid:
		cfg, _ := ParseKDFSpec("paranoid")
		return DeriveKeyWithConfig(password, salt, cfg), nil
	case KDFPBKDF2Strong:
		cfg, _ := ParseKDFSpec("pbkdf2")
		return DeriveKeyWithConfig(password, salt, cfg), nil
	case KDFCustom:
		if customSpec == "" {
			return nil, fmt.Errorf("kdf: file uses custom KDF parameters; pass the same --kdf spec used at pack time")
		}
		cfg, err := ParseKDFSpec(customSpec)
		if err != nil {
			return nil, err
		}
		return DeriveKeyWithConfig(password, salt, cfg), nil
	default:
		return nil, fmt.Errorf("kdf: unsupported KDF mode %d", mode)
	}
}

// CombineBrainSecret derives a deterministic passphrase material from a codebook's
// BuildHash and an optional user passphrase, used for --brain-encrypt.
func CombineBrainSecret(brainHash [32]byte, userPassphrase string) []byte {
	h := sha256.New()
	h.Write([]byte("crom-brain-encrypt-v1:"))
	h.Write(brainHash[:])
	if userPassphrase != "" {
		h.Write([]byte(":"))
		h.Write([]byte(userPassphrase))
	}
	return h.Sum(nil)
}
