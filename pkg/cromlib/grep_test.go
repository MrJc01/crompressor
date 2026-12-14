package cromlib_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/MrJc01/crompressor/internal/trainer"
	"github.com/MrJc01/crompressor/pkg/cromlib"
)

func TestGrep_CodebookLiteralsBoundaryAndEncrypted(t *testing.T) {
	dir := t.TempDir()
	corpusDir := filepath.Join(dir, "corpus")
	if err := os.MkdirAll(corpusDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Build a file where:
	// - "BRAIN_TOKEN_ALPHA" is inside trained 1024-byte blocks
	// - "BOUNDARY_SPLIT_QUERY" intentionally crosses the 1024-byte boundary!
	// - "RARE_LITERAL_OMEGA" only exists in the test input (never seen by trainer)
	blockA := bytes.Repeat([]byte("A"), 1024)
	copy(blockA[100:], "BRAIN_TOKEN_ALPHA")
	copy(blockA[1016:], "BOUNDARY") // last 8 bytes of block 0

	blockB := bytes.Repeat([]byte("B"), 1024)
	copy(blockB[0:], "_SPLIT_QUERY") // first 12 bytes of block 1

	seedData := append(bytes.Clone(blockA), blockB...)
	seedData = append(seedData, bytes.Repeat(blockA, 3)...)
	if err := os.WriteFile(filepath.Join(corpusDir, "seed.bin"), seedData, 0o644); err != nil {
		t.Fatal(err)
	}

	brainPath := filepath.Join(dir, "brain.cromdb")
	tOpts := trainer.DefaultTrainOptions()
	tOpts.InputDir = corpusDir
	tOpts.OutputPath = brainPath
	tOpts.ChunkSize = 1024
	tOpts.MaxCodewords = 64
	if _, err := trainer.Train(tOpts); err != nil {
		t.Fatalf("Train: %v", err)
	}

	// Input to pack = blockA + blockB + unseen literal tail
	inputData := append(bytes.Clone(blockA), blockB...)
	inputData = append(inputData, []byte("...prefix RARE_LITERAL_OMEGA suffix...")...)
	inPath := filepath.Join(dir, "input.bin")
	if err := os.WriteFile(inPath, inputData, 0o644); err != nil {
		t.Fatal(err)
	}

	cromPath := filepath.Join(dir, "input.crom")
	pOpts := cromlib.DefaultPackOptions()
	pOpts.EncryptionKey = "grep-secret"
	if _, err := cromlib.Pack(inPath, cromPath, brainPath, pOpts); err != nil {
		t.Fatalf("Pack: %v", err)
	}

	gOpts := cromlib.GrepOptions{EncryptionKey: "grep-secret", Quiet: true}

	// 1. Inside codebook block
	m1, err := cromlib.GrepWithOptions("BRAIN_TOKEN_ALPHA", cromPath, brainPath, gOpts)
	if err != nil {
		t.Fatalf("Grep BRAIN_TOKEN_ALPHA: %v", err)
	}
	if len(m1) != 1 || m1[0].Offset != 100 {
		t.Fatalf("BRAIN_TOKEN_ALPHA matches = %+v, want 1 match at offset 100", m1)
	}

	// 2. Split across chunk boundary (bytes 1016..1036)
	m2, err := cromlib.GrepWithOptions("BOUNDARY_SPLIT_QUERY", cromPath, brainPath, gOpts)
	if err != nil {
		t.Fatalf("Grep BOUNDARY_SPLIT_QUERY: %v", err)
	}
	if len(m2) != 1 || m2[0].Offset != 1016 {
		t.Fatalf("BOUNDARY_SPLIT_QUERY matches = %+v, want 1 match at offset 1016", m2)
	}

	// 3. Inside pure literal chunk (never seen by brain)
	m3, err := cromlib.GrepWithOptions("RARE_LITERAL_OMEGA", cromPath, brainPath, gOpts)
	if err != nil {
		t.Fatalf("Grep RARE_LITERAL_OMEGA: %v", err)
	}
	if len(m3) != 1 || m3[0].Offset != uint64(2048+len("...prefix ")) {
		t.Fatalf("RARE_LITERAL_OMEGA matches = %+v, want 1 match at offset %d", m3, 2048+len("...prefix "))
	}
}
