package codebook

import (
	"encoding/binary"
	"fmt"
)

// Lookup returns the raw bytes of the codeword at the given ID.
// This is an O(1) direct access operation: offset = DataOffset + (id × CodewordSize).
// The returned slice is a view into the mmap'd region — do NOT modify it.
func (r *Reader) Lookup(id uint64) ([]byte, error) {
	if id >= r.header.CodewordCount {
		return nil, fmt.Errorf(
			"codebook: lookup out of bounds: id=%d, count=%d",
			id, r.header.CodewordCount,
		)
	}

	cwSize := uint64(r.header.CodewordSize)
	offset := r.header.DataOffset + (id * cwSize)
	end := offset + cwSize

	// Safety check (should not happen if Open validated the file size)
	if end > uint64(len(r.data)) {
		return nil, fmt.Errorf(
			"codebook: lookup would read past end of file: offset=%d, end=%d, file_size=%d",
			offset, end, len(r.data),
		)
	}

	return r.data[offset:end], nil
}

// LookupUnsafe returns the codeword at the given ID without bounds checking.
// Only use this in hot paths where the ID has already been validated.
func (r *Reader) LookupUnsafe(id uint64) []byte {
	cwSize := uint64(r.header.CodewordSize)
	offset := r.header.DataOffset + (id * cwSize)
	return r.data[offset : offset+cwSize]
}

// CodewordLen returns the exact byte length of the codeword at the given ID.
// For fixed-size codebooks this is always CodewordSize; for CDC codebooks it
// reads the uint16 length stored in the length table right after the header.
func (r *Reader) CodewordLen(id uint64) uint16 {
	if !r.header.IsCDC() {
		return r.header.CodewordSize
	}
	pos := uint64(HeaderSize) + id*2
	if pos+2 > r.header.DataOffset || pos+2 > uint64(len(r.data)) {
		return r.header.CodewordSize
	}
	l := binary.LittleEndian.Uint16(r.data[pos : pos+2])
	if l > r.header.CodewordSize {
		return r.header.CodewordSize
	}
	return l
}

// LookupExact returns the exact unpadded pattern bytes of the codeword at id.
// For fixed-size codebooks this is identical to LookupUnsafe; for CDC codebooks
// it trims any slot padding according to the stored length table.
func (r *Reader) LookupExact(id uint64) []byte {
	slot := r.LookupUnsafe(id)
	if !r.header.IsCDC() {
		return slot
	}
	return slot[:r.CodewordLen(id)]
}
