package trainer_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/MrJc01/crompressor/pkg/codebook"
	"github.com/MrJc01/crompressor/pkg/trainer"
)

func TestTrainerAndCodebookWrappers(t *testing.T) {
	dir := t.TempDir()
	corpusDir := filepath.Join(dir, "corpus")
	if err := os.MkdirAll(corpusDir, 0o755); err != nil {
		t.Fatal(err)
	}

	sample := bytes.Repeat([]byte("CROMPRESSOR_PATTERN_BLOCK_0123456789\n"), 200)
	if err := os.WriteFile(filepath.Join(corpusDir, "sample.txt"), sample, 0o644); err != nil {
		t.Fatal(err)
	}

	outDB := filepath.Join(dir, "brain.cromdb")
	opts := trainer.DefaultTrainOptions()
	opts.InputDir = corpusDir
	opts.OutputPath = outDB
	opts.ChunkSize = 128
	opts.MaxCodewords = 64

	res, err := trainer.Train(opts)
	if err != nil {
		t.Fatalf("trainer.Train: %v", err)
	}
	if res.SelectedElite == 0 {
		t.Fatalf("expected at least 1 selected codeword")
	}

	cb, err := codebook.Open(outDB)
	if err != nil {
		t.Fatalf("codebook.Open: %v", err)
	}
	defer cb.Close()
	if cb.CodewordCount() == 0 {
		t.Fatalf("expected non-empty codebook")
	}

	raw, err := os.ReadFile(outDB)
	if err != nil {
		t.Fatal(err)
	}
	cbMem, err := codebook.OpenFromBytes(raw)
	if err != nil {
		t.Fatalf("codebook.OpenFromBytes: %v", err)
	}
	defer cbMem.Close()
	if cbMem.CodewordCount() != cb.CodewordCount() {
		t.Fatalf("OpenFromBytes count %d != Open count %d", cbMem.CodewordCount(), cb.CodewordCount())
	}
}
