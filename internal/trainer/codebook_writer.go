package trainer

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"sort"

	"github.com/MrJc01/crompressor/internal/codebook"
)

// WriteCodebook generates a .cromdb file from the selected patterns.
// Patterns are sorted by LSH bucket for optimal mmap locality during search.
func WriteCodebook(path string, patterns [][]byte) error {
	return WriteCodebookOrdered(path, patterns, false)
}

// WriteCodebookOrdered generates a .cromdb file from the selected patterns.
// When preserveOrder is true (used by --append-only), existing pattern indices
// are kept verbatim instead of being re-sorted by LSH bucket.
func WriteCodebookOrdered(path string, patterns [][]byte, preserveOrder bool) error {
	if len(patterns) == 0 {
		return fmt.Errorf("trainer: no patterns to write")
	}
	return WriteCodebookWithOptions(path, patterns, len(patterns[0]), preserveOrder, false)
}

// WriteCodebookWithOptions generates a .cromdb file with explicit slot size and
// optional Content-Defined Chunking (FlagCDC) length table.
func WriteCodebookWithOptions(path string, patterns [][]byte, slotSize int, preserveOrder bool, isCDC bool) error {
	if len(patterns) == 0 {
		return fmt.Errorf("trainer: no patterns to write")
	}

	cwSize := slotSize
	if cwSize <= 0 {
		cwSize = len(patterns[0])
	}
	if cwSize > 0xFFFF {
		return fmt.Errorf("trainer: codeword slot size %d exceeds uint16 max", cwSize)
	}

	if !preserveOrder {
		// Sort patterns by LSH bucket for spatial locality in mmap
		sort.SliceStable(patterns, func(i, j int) bool {
			return computeLSHBucket(patterns[i]) < computeLSHBucket(patterns[j])
		})
	}

	// Validate pattern lengths and compute build hash over stored slot data
	h := sha256.New()
	padBuf := make([]byte, cwSize)
	for i, p := range patterns {
		if len(p) > cwSize {
			return fmt.Errorf("trainer: pattern %d length %d exceeds slot size %d", i, len(p), cwSize)
		}
		if len(p) == cwSize {
			h.Write(p)
		} else {
			copy(padBuf, p)
			for j := len(p); j < cwSize; j++ {
				padBuf[j] = 0
			}
			h.Write(padBuf)
		}
	}
	buildHash := h.Sum(nil)

	dataOffset := uint64(codebook.HeaderSize)
	var flags uint8
	var lengthsTable []byte
	if isCDC {
		flags = codebook.FlagCDC
		tableBytes := len(patterns) * 2
		// 8-byte align DataOffset for clean mmap access
		aligned := ((codebook.HeaderSize + tableBytes + 7) / 8) * 8
		dataOffset = uint64(aligned)
		lengthsTable = make([]byte, aligned-codebook.HeaderSize)
		for i, p := range patterns {
			binary.LittleEndian.PutUint16(lengthsTable[i*2:i*2+2], uint16(len(p)))
		}
	}

	// Build header
	header := make([]byte, codebook.HeaderSize)
	copy(header[0:codebook.MagicSize], codebook.MagicString)
	binary.LittleEndian.PutUint16(header[6:8], codebook.Version1)
	binary.LittleEndian.PutUint16(header[8:10], uint16(cwSize))
	binary.LittleEndian.PutUint64(header[10:18], uint64(len(patterns)))
	binary.LittleEndian.PutUint64(header[18:26], dataOffset)
	copy(header[26:58], buildHash[:32])
	header[58] = flags

	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("trainer: create codebook: %w", err)
	}
	defer f.Close()

	if _, err := f.Write(header); err != nil {
		return err
	}

	if len(lengthsTable) > 0 {
		if _, err := f.Write(lengthsTable); err != nil {
			return err
		}
	}

	for _, p := range patterns {
		if len(p) == cwSize {
			if _, err := f.Write(p); err != nil {
				return err
			}
		} else {
			copy(padBuf, p)
			for j := len(p); j < cwSize; j++ {
				padBuf[j] = 0
			}
			if _, err := f.Write(padBuf); err != nil {
				return err
			}
		}
	}

	return nil
}
