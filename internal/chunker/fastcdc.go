package chunker

import (
	"github.com/cespare/xxhash/v2"
)

// gearTable is a precomputed table of 256 random 64-bit integers for Gear Hash.
var gearTable [256]uint64

func init() {
	// Initialize gear table with pseudo-random numbers
	h := xxhash.New()
	for i := 0; i < 256; i++ {
		h.Write([]byte{byte(i)})
		gearTable[i] = h.Sum64()
		h.Reset()
	}
}

type FastCDCChunker struct {
	targetSize int
	minSize    int
	maxSize    int
	mask       uint64
}

func NewFastCDCChunker(targetSize int) *FastCDCChunker {
	if targetSize <= 0 {
		targetSize = DefaultChunkSize
	}
	
	// FastCDC uses a mask to find boundaries where hash & mask == 0
	mask := uint64(targetSize) - 1

	return &FastCDCChunker{
		targetSize: targetSize,
		minSize:    targetSize / 4,
		maxSize:    targetSize * 4,
		mask:       mask,
	}
}

// NewBoundedFastCDCChunker returns a FastCDC chunker whose chunks never exceed
// maxSize bytes, matching a codebook's fixed slot stride so every emitted CDC
// chunk can be stored intact in .cromdb and matched verbatim on pack.
func NewBoundedFastCDCChunker(maxSize int) *FastCDCChunker {
	if maxSize <= 0 {
		maxSize = DefaultChunkSize
	}
	minSize := maxSize / 4
	if minSize < 1 {
		minSize = 1
	}
	// Choose the largest power of two <= maxSize/2 so most chunks terminate
	// on natural content-defined boundaries well before hitting maxSize.
	target := 1
	for target*2 <= maxSize/2 {
		target *= 2
	}
	if target < 16 && maxSize >= 32 {
		target = 16
	}
	mask := uint64(target) - 1

	return &FastCDCChunker{
		targetSize: target,
		minSize:    minSize,
		maxSize:    maxSize,
		mask:       mask,
	}
}

func (c *FastCDCChunker) Split(data []byte) []Chunk {
	if len(data) == 0 {
		return nil
	}

	n := len(data)
	if n <= c.minSize {
		return []Chunk{makeChunk(data, 0, n)}
	}

	var chunks []Chunk
	start := 0
	
	var hash uint64

	for i := 0; i < n; i++ {
		hash = (hash << 1) + gearTable[data[i]]
		
		chunkLen := i - start + 1
		
		if chunkLen >= c.minSize {
			if chunkLen >= c.maxSize || (hash&c.mask) == 0 {
				chunks = append(chunks, makeChunk(data, start, i+1))
				start = i + 1
				hash = 0
			}
		}
	}

	if start < n {
		chunks = append(chunks, makeChunk(data, start, n))
	}

	return chunks
}
