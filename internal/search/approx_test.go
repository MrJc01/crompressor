package search

import (
	"crypto/sha256"
	"encoding/binary"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/MrJc01/crompressor/internal/codebook"
)

func buildTestCodebookPatterns(t *testing.T, patterns [][]byte) *codebook.Reader {
	t.Helper()
	cwSize := len(patterns[0])
	h := sha256.New()
	for _, p := range patterns {
		h.Write(p)
	}
	buildHash := h.Sum(nil)

	hdr := make([]byte, codebook.HeaderSize)
	copy(hdr[0:codebook.MagicSize], codebook.MagicString)
	binary.LittleEndian.PutUint16(hdr[6:8], codebook.Version1)
	binary.LittleEndian.PutUint16(hdr[8:10], uint16(cwSize))
	binary.LittleEndian.PutUint64(hdr[10:18], uint64(len(patterns)))
	binary.LittleEndian.PutUint64(hdr[18:26], codebook.HeaderSize)
	copy(hdr[26:58], buildHash[:])

	path := filepath.Join(t.TempDir(), "approx.cromdb")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(hdr)
	for _, p := range patterns {
		f.Write(p)
	}
	f.Close()

	cb, err := codebook.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cb.Close() })
	return cb
}

func TestMultiIndex_PigeonholeRecall(t *testing.T) {
	mi := NewMultiIndex()
	base := uint64(0x123456789ABCDEF0)
	mi.Insert(base, 42)
	// Flip 3 bits across different segments — guaranteed recall for Hamming <= 3
	perturbed := base ^ (1 << 5) ^ (1 << 22) ^ (1 << 51)
	ids := mi.Query(perturbed, 3)
	if len(ids) != 1 || ids[0] != 42 {
		t.Fatalf("MultiIndex missed Hamming-3 neighbor: got %v, want [42]", ids)
	}
}

func TestApproxSearcher_FindsNoisyPixelTileEvenWhenFirstBytesChange(t *testing.T) {
	// Build 512 distinct 768-byte (16x16 RGB) patterns with smooth spatial gradients
	const K = 512
	const D = 768
	rng := rand.New(rand.NewSource(99))
	patterns := make([][]byte, K)
	for k := 0; k < K; k++ {
		p := make([]byte, D)
		baseR := byte(rng.Intn(220) + 15)
		baseG := byte(rng.Intn(220) + 15)
		baseB := byte(rng.Intn(220) + 15)
		slope := rng.Intn(5) - 2
		for i := 0; i < D; i += 3 {
			px := i / 3
			p[i] = byte(int(baseR) + (px%16)*slope)
			p[i+1] = byte(int(baseG) + (px/16)*slope)
			p[i+2] = byte(int(baseB) + ((px%16)-(px/16))*slope/2)
		}
		patterns[k] = p
	}

	cb := buildTestCodebookPatterns(t, patterns)
	as := NewApproxSearcher(cb)

	// Pick pattern #237 and perturb EVERY byte by +/-2 (including byte 0 and byte 1,
	// which breaks the old 2-byte prefix LSH completely!).
	targetID := uint64(237)
	query := make([]byte, D)
	for i := 0; i < D; i++ {
		v := int(patterns[targetID][i]) + rng.Intn(5) - 2
		if v < 0 {
			v = 0
		} else if v > 255 {
			v = 255
		}
		query[i] = byte(v)
	}
	// Guarantee first 2 bytes differ so old prefix-LSH would miss its bucket
	query[0] = patterns[targetID][0] + 2
	query[1] = patterns[targetID][1] - 2

	match, ok := as.FindNearestL1(query, 16.0)
	if !ok {
		t.Fatal("ApproxSearcher failed to find noisy tile")
	}
	if match.CodebookID != targetID {
		t.Fatalf("ApproxSearcher returned wrong ID: got %d (avgDiff=%.2f), want %d", match.CodebookID, match.AvgByteDiff, targetID)
	}
	if match.AvgByteDiff > 2.5 {
		t.Fatalf("expected AvgByteDiff <= 2.5, got %.2f", match.AvgByteDiff)
	}
	t.Logf("ApproxSearcher found exact noisy tile #%d with AvgByteDiff=%.2f/255", match.CodebookID, match.AvgByteDiff)
}
