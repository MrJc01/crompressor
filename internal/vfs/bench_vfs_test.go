package vfs

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/MrJc01/crompressor/internal/codebook"
	"github.com/MrJc01/crompressor/internal/trainer"
	"github.com/MrJc01/crompressor/pkg/cromlib"
	"github.com/MrJc01/crompressor/pkg/format"
)

// BenchmarkVFS_SequentialAndRandomRead measures VFS RandomReader throughput
// on a trained .crom file (ported from archive/benchmark-v1 without FUSE dependency).
func BenchmarkVFS_SequentialAndRandomRead(b *testing.B) {
	dir := b.TempDir()
	corpusDir := filepath.Join(dir, "corpus")
	if err := os.MkdirAll(corpusDir, 0o755); err != nil {
		b.Fatal(err)
	}

	// 4 MB deterministic Go-like payload
	line := []byte("func handleRequest(ctx context.Context, id uint64) error { return nil }\n")
	payload := bytes.Repeat(line, (4*1024*1024)/len(line))
	inPath := filepath.Join(corpusDir, "source.go")
	if err := os.WriteFile(inPath, payload, 0o644); err != nil {
		b.Fatal(err)
	}

	brainPath := filepath.Join(dir, "brain.cromdb")
	tOpts := trainer.DefaultTrainOptions()
	tOpts.InputDir = corpusDir
	tOpts.OutputPath = brainPath
	tOpts.ChunkSize = 4096
	tOpts.MaxCodewords = 4096
	if _, err := trainer.Train(tOpts); err != nil {
		b.Fatalf("Train: %v", err)
	}

	cromPath := filepath.Join(dir, "source.crom")
	if _, err := cromlib.Pack(inPath, cromPath, brainPath, cromlib.DefaultPackOptions()); err != nil {
		b.Fatalf("Pack: %v", err)
	}

	cb, err := codebook.Open(brainPath)
	if err != nil {
		b.Fatalf("codebook.Open: %v", err)
	}
	defer cb.Close()

	f, err := os.Open(cromPath)
	if err != nil {
		b.Fatalf("os.Open: %v", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		b.Fatal(err)
	}

	r := format.NewReader(f)
	header, blockTable, entries, err := r.ReadMetadata("")
	if err != nil {
		b.Fatalf("ReadMetadata: %v", err)
	}

	rr, err := NewRandomReader(f, st.Size(), header, blockTable, entries, cb, "", 32)
	if err != nil {
		b.Fatalf("NewRandomReader: %v", err)
	}

	buf := make([]byte, 64*1024)
	b.SetBytes(int64(len(buf)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		off := int64((i * len(buf)) % (len(payload) - len(buf)))
		if _, err := rr.ReadAt(buf, off); err != nil {
			b.Fatalf("ReadAt(%d): %v", off, err)
		}
	}
}
