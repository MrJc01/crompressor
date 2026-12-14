package delta

// SubArith computes a lossless byte-wise modular arithmetic residual from
// pattern to original, ZigZag-encoded so small positive and negative differences
// (e.g. -2, -1, 0, +1, +2 in pixels, audio PCM, or numeric tensors) map to
// small unsigned bytes (0, 1, 2, 3, 4...) that compress far better than XOR.
//
// Bijection over all 256 byte values:
//
//	d = int8(original[i] - pattern[i])
//	u = uint8((d << 1) ^ (d >> 7))
//
// If original is longer than pattern, trailing bytes are stored relative to 0.
func SubArith(original, pattern []byte) []byte {
	nOrig := len(original)
	nPat := len(pattern)
	out := make([]byte, nOrig)
	for i := 0; i < nOrig; i++ {
		var p byte
		if i < nPat {
			p = pattern[i]
		}
		d := int8(original[i] - p)
		out[i] = byte((uint8(d) << 1) ^ uint8(d>>7))
	}
	return out
}

// ApplyArith is the exact inverse of SubArith, restoring the original bytes
// bit-for-bit with zero loss.
func ApplyArith(pattern, residual []byte) []byte {
	nRes := len(residual)
	if nRes == 0 {
		return append([]byte(nil), pattern...)
	}
	nPat := len(pattern)
	out := make([]byte, nRes)
	for i := 0; i < nRes; i++ {
		var p byte
		if i < nPat {
			p = pattern[i]
		}
		u := residual[i]
		d := int8((u >> 1) ^ -(u & 1))
		out[i] = byte(int8(p) + d)
	}
	return out
}

// L1Distance computes the sum of absolute byte differences |a[i] - b[i]|
// (using signed modular distance in [-128, 127] so wrap-around stays consistent
// with SubArith). Lower is closer; 0 means byte-identical.
func L1Distance(a, b []byte) uint64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var sum uint64
	for i := 0; i < n; i++ {
		d := int(a[i]) - int(b[i])
		if d < 0 {
			d = -d
		}
		sum += uint64(d)
	}
	// Penalize length difference if any
	if len(a) > n {
		sum += uint64(len(a)-n) * 128
	} else if len(b) > n {
		sum += uint64(len(b)-n) * 128
	}
	return sum
}
