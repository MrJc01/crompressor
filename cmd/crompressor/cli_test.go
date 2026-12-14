package main

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
)

func TestCLI_TrainPackUnpackVerifyInfoAndDecrypt(t *testing.T) {
	dir := t.TempDir()
	corpusDir := filepath.Join(dir, "corpus")
	if err := os.MkdirAll(corpusDir, 0o755); err != nil {
		t.Fatal(err)
	}

	origPath := filepath.Join(corpusDir, "data.txt")
	origData := bytes.Repeat([]byte("crompressor cli roundtrip test payload 0123456789\n"), 500)
	if err := os.WriteFile(origPath, origData, 0o644); err != nil {
		t.Fatal(err)
	}

	brainPath := filepath.Join(dir, "brain.cromdb")
	cromPath := filepath.Join(dir, "data.crom")
	restoredPath := filepath.Join(dir, "restored.txt")

	// 1. train
	tCmd := trainCmd()
	tCmd.SetArgs([]string{"-i", corpusDir, "-o", brainPath, "-k", "1024", "-s", "100"})
	if err := tCmd.Execute(); err != nil {
		t.Fatalf("train failed: %v", err)
	}

	// 2. pack with encryption
	pCmd := packCmd()
	pCmd.SetArgs([]string{"-i", origPath, "-o", cromPath, "-c", brainPath, "--encrypt", "cli-secret"})
	if err := pCmd.Execute(); err != nil {
		t.Fatalf("pack failed: %v", err)
	}

	// 3. info with --decrypt
	iCmd := infoCmd()
	iCmd.SetArgs([]string{"-i", cromPath, "--decrypt", "cli-secret"})
	if err := iCmd.Execute(); err != nil {
		t.Fatalf("info failed: %v", err)
	}

	// 4. unpack with --decrypt
	uCmd := unpackCmd()
	uCmd.SetArgs([]string{"-i", cromPath, "-o", restoredPath, "-c", brainPath, "--decrypt", "cli-secret"})
	if err := uCmd.Execute(); err != nil {
		t.Fatalf("unpack with --decrypt failed: %v", err)
	}

	// 5. verify
	vCmd := verifyCmd()
	vCmd.SetArgs([]string{"--original", origPath, "--restored", restoredPath})
	if err := vCmd.Execute(); err != nil {
		t.Fatalf("verify failed: %v", err)
	}

	// 6. unpack with legacy --encrypt alias must still work
	restoredAlias := filepath.Join(dir, "restored_alias.txt")
	uAlias := unpackCmd()
	uAlias.SetArgs([]string{"-i", cromPath, "-o", restoredAlias, "-c", brainPath, "--encrypt", "cli-secret"})
	if err := uAlias.Execute(); err != nil {
		t.Fatalf("unpack with legacy --encrypt alias failed: %v", err)
	}

	// 7. encrypted passthrough streaming round-trip (incompressible random data, no brain)
	randPath := filepath.Join(dir, "random.bin")
	randData := make([]byte, 128*1024)
	if _, err := rand.Read(randData); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(randPath, randData, 0o644); err != nil {
		t.Fatal(err)
	}
	randCrom := filepath.Join(dir, "random.crom")
	randOut := filepath.Join(dir, "random_out.bin")

	pRand := packCmd()
	pRand.SetArgs([]string{"-i", randPath, "-o", randCrom, "--encrypt", "stream-pass"})
	if err := pRand.Execute(); err != nil {
		t.Fatalf("pack encrypted passthrough failed: %v", err)
	}
	uRand := unpackCmd()
	uRand.SetArgs([]string{"-i", randCrom, "-o", randOut, "--decrypt", "stream-pass"})
	if err := uRand.Execute(); err != nil {
		t.Fatalf("unpack encrypted passthrough failed: %v", err)
	}
	gotRand, err := os.ReadFile(randOut)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotRand, randData) {
		t.Fatalf("encrypted passthrough restored bytes mismatch")
	}

	// 8. --brain-encrypt (literals encrypted using brain hash; no passphrase needed if receiver has brain)
	brainEncCrom := filepath.Join(dir, "brain_enc.crom")
	brainEncOut := filepath.Join(dir, "brain_enc_out.txt")
	pBE := packCmd()
	pBE.SetArgs([]string{"-i", origPath, "-o", brainEncCrom, "-c", brainPath, "--brain-encrypt"})
	if err := pBE.Execute(); err != nil {
		t.Fatalf("pack --brain-encrypt failed: %v", err)
	}
	uBE := unpackCmd()
	uBE.SetArgs([]string{"-i", brainEncCrom, "-o", brainEncOut, "-c", brainPath})
	if err := uBE.Execute(); err != nil {
		t.Fatalf("unpack --brain-encrypt failed: %v", err)
	}
	gotBE, _ := os.ReadFile(brainEncOut)
	if !bytes.Equal(gotBE, origData) {
		t.Fatalf("--brain-encrypt restored bytes mismatch")
	}

	// 9. Custom exact --kdf parameters
	customKDF := "argon2id:time=2,memory=16MB,threads=2"
	kdfCrom := filepath.Join(dir, "custom_kdf.crom")
	kdfOut := filepath.Join(dir, "custom_kdf_out.txt")
	pKDF := packCmd()
	pKDF.SetArgs([]string{"-i", origPath, "-o", kdfCrom, "-c", brainPath, "--encrypt", "kdf-secret", "--kdf", customKDF})
	if err := pKDF.Execute(); err != nil {
		t.Fatalf("pack custom --kdf failed: %v", err)
	}
	uKDFBad := unpackCmd()
	uKDFBad.SetArgs([]string{"-i", kdfCrom, "-o", kdfOut, "-c", brainPath, "--decrypt", "kdf-secret"})
	if err := uKDFBad.Execute(); err == nil {
		t.Fatalf("expected custom --kdf unpack without --kdf flag to fail")
	}
	uKDFGood := unpackCmd()
	uKDFGood.SetArgs([]string{"-i", kdfCrom, "-o", kdfOut, "-c", brainPath, "--decrypt", "kdf-secret", "--kdf", customKDF})
	if err := uKDFGood.Execute(); err != nil {
		t.Fatalf("unpack custom --kdf failed: %v", err)
	}

	// 10. train --update --append-only preserves compatibility with old .crom files
	corpusDir2 := filepath.Join(dir, "corpus2")
	if err := os.MkdirAll(corpusDir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpusDir2, "extra.txt"), bytes.Repeat([]byte("NEW_GENERATION_DATA_XYZ_9876543210\n"), 400), 0o644); err != nil {
		t.Fatal(err)
	}
	brainV2 := filepath.Join(dir, "brain_v2.cromdb")
	tUpd := trainCmd()
	tUpd.SetArgs([]string{"-i", corpusDir2, "-o", brainV2, "--update", brainPath, "--append-only", "-k", "1024", "-s", "200"})
	if err := tUpd.Execute(); err != nil {
		t.Fatalf("train --update --append-only failed: %v", err)
	}
	// Old .crom packed with brainPath MUST still unpack bit-exact with brainV2!
	oldWithNewBrain := filepath.Join(dir, "restored_v2_brain.txt")
	uCompat := unpackCmd()
	uCompat.SetArgs([]string{"-i", cromPath, "-o", oldWithNewBrain, "-c", brainV2, "--decrypt", "cli-secret"})
	if err := uCompat.Execute(); err != nil {
		t.Fatalf("old .crom failed to unpack with --append-only updated brain: %v", err)
	}
	gotCompat, _ := os.ReadFile(oldWithNewBrain)
	if !bytes.Equal(gotCompat, origData) {
		t.Fatalf("--append-only compatibility restored bytes mismatch")
	}
}
