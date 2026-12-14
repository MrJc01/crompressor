package crypto

import (
	"bytes"
	"crypto/sha256"
	"testing"
)

func TestParseKDFSpec_PresetsAndCustom(t *testing.T) {
	cases := []struct {
		spec string
		mode uint8
		alg  string
	}{
		{"", KDFArgon2Standard, "argon2id"},
		{"standard", KDFArgon2Standard, "argon2id"},
		{"high", KDFArgon2High, "argon2id"},
		{"paranoid", KDFArgon2Paranoid, "argon2id"},
		{"pbkdf2", KDFPBKDF2Strong, "pbkdf2"},
		{"legacy", KDFLegacyPBKDF2, "pbkdf2"},
		{"argon2id:time=2,memory=16MB,threads=2", KDFCustom, "argon2id"},
		{"pbkdf2:iter=150000", KDFCustom, "pbkdf2"},
	}

	salt, err := GenerateSalt()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range cases {
		cfg, err := ParseKDFSpec(tc.spec)
		if err != nil {
			t.Fatalf("ParseKDFSpec(%q) error: %v", tc.spec, err)
		}
		if cfg.Mode != tc.mode || cfg.Algorithm != tc.alg {
			t.Fatalf("ParseKDFSpec(%q) = (mode=%d, alg=%s), want (mode=%d, alg=%s)",
				tc.spec, cfg.Mode, cfg.Algorithm, tc.mode, tc.alg)
		}
		// Avoid running 256MiB paranoid in unit test loop; derive fast specs
		if tc.mode != KDFArgon2Paranoid && tc.mode != KDFArgon2High {
			k1 := DeriveKeyWithConfig([]byte("pass"), salt, cfg)
			k2, err := DeriveKeyForMode([]byte("pass"), salt, cfg.Mode, tc.spec)
			if err != nil {
				t.Fatalf("DeriveKeyForMode(%q): %v", tc.spec, err)
			}
			if !bytes.Equal(k1, k2) || len(k1) != 32 {
				t.Fatalf("derived key mismatch for %q", tc.spec)
			}
		}
	}

	if _, err := ParseKDFSpec("invalid-kdf"); err == nil {
		t.Fatalf("expected error on invalid KDF spec")
	}
	if _, err := ParseKDFSpec("argon2id:memory=1MB"); err == nil {
		t.Fatalf("expected error when argon2id memory < 8MB")
	}
	if _, err := DeriveKeyForMode([]byte("pass"), salt, KDFCustom, ""); err == nil {
		t.Fatalf("expected error for KDFCustom without customSpec")
	}
}

func TestCombineBrainSecret(t *testing.T) {
	bh := sha256.Sum256([]byte("brain-data"))
	s1 := CombineBrainSecret(bh, "")
	s2 := CombineBrainSecret(bh, "extra-pass")
	if bytes.Equal(s1, s2) {
		t.Fatalf("brain secret with passphrase must differ from brain-only secret")
	}
}
