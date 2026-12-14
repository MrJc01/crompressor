package trainer

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"sort"

	"github.com/MrJc01/crompressor/internal/chunker"
	"github.com/MrJc01/crompressor/internal/codebook"
	"github.com/MrJc01/crompressor/internal/search"
)

// TrainBytes trains a .cromdb codebook entirely in memory from raw bytes,
// without touching the filesystem. Ideal for WASM and embedded callers.
func TrainBytes(data []byte, chunkSize int, maxCodewords int) ([]byte, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("trainer: empty input")
	}
	if chunkSize <= 0 {
		chunkSize = 4096
	}
	if len(data) < chunkSize {
		chunkSize = 128
		if len(data) < chunkSize {
			return nil, fmt.Errorf("trainer: input too small (%d bytes < %d)", len(data), chunkSize)
		}
	}
	if maxCodewords <= 0 {
		maxCodewords = 4096
	}

	ft := NewFrequencyTable()
	fc := chunker.NewFixedChunker(chunkSize)
	for _, c := range fc.Split(data) {
		if len(c.Data) == chunkSize {
			ft.Record(c.Data)
		}
	}

	maxPerBucket := 64
	if chunkSize >= search.AlignedMinCodewordSize {
		maxPerBucket = 0
	}
	picked := selectPicked(ft, maxCodewords, maxPerBucket)
	if len(picked) == 0 {
		return nil, fmt.Errorf("trainer: no patterns extracted")
	}

	patterns := make([][]byte, len(picked))
	for i, p := range picked {
		patterns[i] = p.Data
	}
	sort.SliceStable(patterns, func(i, j int) bool {
		return computeLSHBucket(patterns[i]) < computeLSHBucket(patterns[j])
	})

	h := sha256.New()
	for _, p := range patterns {
		h.Write(p)
	}
	buildHash := h.Sum(nil)

	header := make([]byte, codebook.HeaderSize)
	copy(header[0:codebook.MagicSize], codebook.MagicString)
	binary.LittleEndian.PutUint16(header[6:8], codebook.Version1)
	binary.LittleEndian.PutUint16(header[8:10], uint16(chunkSize))
	binary.LittleEndian.PutUint64(header[10:18], uint64(len(patterns)))
	binary.LittleEndian.PutUint64(header[18:26], codebook.HeaderSize)
	copy(header[26:58], buildHash[:32])

	var buf bytes.Buffer
	buf.Grow(codebook.HeaderSize + len(patterns)*chunkSize)
	buf.Write(header)
	for _, p := range patterns {
		buf.Write(p)
	}
	return buf.Bytes(), nil
}
