package codebook

import "os"

// Reader provides read-only access to a .cromdb file.
// On native targets, the data comes from mmap. On WASM, it's read into memory.
type Reader struct {
	file   *os.File
	data   []byte // mmap'd region (depreciating) or in-memory config for WASM
	header *Header

	// V20: Paging B-Tree / LRU Cache mechanism for 50GB Codebooks
	pageSize int
	lruCache map[uint64][]byte
	pageReqs uint64
}

// Header returns the parsed header of the codebook.
func (r *Reader) Header() *Header {
	return r.header
}

// CodewordCount returns the number of codewords in the codebook.
func (r *Reader) CodewordCount() uint64 {
	return r.header.CodewordCount
}

// CodewordSize returns the size of each codeword in bytes.
func (r *Reader) CodewordSize() uint16 {
	return r.header.CodewordSize
}

// BuildHash returns the SHA-256 hash of the codeword data section.
func (r *Reader) BuildHash() [BuildHashSize]byte {
	return r.header.BuildHash
}

// IsCDC reports whether this codebook contains Content-Defined Chunking patterns.
func (r *Reader) IsCDC() bool {
	return r.header.IsCDC()
}

// Dictionary returns up to maxDictionarySize bytes of codeword data for use as a
// zstd compression dictionary.
//
// Codewords 0..min(total, maxEntries)-1 are placed in reverse ID order so that
// appending new codewords via `train --update --append-only` never invalidates
// zstd back-references (whether the codebook is smaller or larger than 32 MiB).
func (r *Reader) Dictionary() []byte {
	data := r.data[r.header.DataOffset:]
	cwSize := int(r.header.CodewordSize)
	total := int(r.header.CodewordCount)
	if cwSize <= 0 || total <= 0 {
		if len(data) > maxDictionarySize {
			return data[len(data)-maxDictionarySize:]
		}
		return data
	}
	maxEntries := maxDictionarySize / cwSize
	if maxEntries <= 0 {
		if len(data) > maxDictionarySize {
			return data[len(data)-maxDictionarySize:]
		}
		return data
	}
	count := total
	if count > maxEntries {
		count = maxEntries
	}
	dict := make([]byte, count*cwSize)
	for i := 0; i < count; i++ {
		id := uint64(count - 1 - i)
		copy(dict[i*cwSize:(i+1)*cwSize], r.LookupUnsafe(id))
	}
	return dict
}

// maxDictionarySize matches the compression window, beyond which a dictionary is unreachable.
const maxDictionarySize = 32*1024*1024 - 1024
