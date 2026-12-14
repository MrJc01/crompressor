package delta

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestSubArith_AllBytePairsBijective(t *testing.T) {
	// Exhaustive proof over all 256 x 256 = 65,536 possible (orig, pat) pairs.
	orig := make([]byte, 256)
	pat := make([]byte, 256)
	for p := 0; p < 256; p++ {
		for o := 0; o < 256; o++ {
			orig[o] = byte(o)
			pat[o] = byte(p)
		}
		res := SubArith(orig, pat)
		got := ApplyArith(pat, res)
		if !bytes.Equal(got, orig) {
			t.Fatalf("roundtrip mismatch for pattern byte %d", p)
		}
	}
}

func TestSubArith_BeatsXOROnSmoothPixelShift(t *testing.T) {
	// Classic pixel boundary case: 127 -> 128 flips all 8 bits in XOR (0xFF),
	// whereas SubArith encodes +1 as 0x02 and -1 as 0x01.
	rng := rand.New(rand.NewSource(7))
	n := 4096
	pat := make([]byte, n)
	orig := make([]byte, n)
	for i := 0; i < n; i++ {
		base := byte(127 + (i % 3)) // hovers around 127..129
		pat[i] = base
		orig[i] = byte(int(base) + rng.Intn(3) - 1) // -1, 0, or +1 noise
	}

	arithRes := SubArith(orig, pat)
	xorRes := XOR(orig, pat)

	if got := ApplyArith(pat, arithRes); !bytes.Equal(got, orig) {
		t.Fatal("ApplyArith failed to reconstruct pixel block")
	}

	compArith, err := CompressPool(arithRes)
	if err != nil {
		t.Fatal(err)
	}
	compXOR, err := CompressPool(xorRes)
	if err != nil {
		t.Fatal(err)
	}
	if len(compArith) >= len(compXOR) {
		t.Fatalf("expected compressed SubArith (%d B) < compressed XOR (%d B) on +/-1 pixel noise", len(compArith), len(compXOR))
	}
	t.Logf("Smooth +/-1 pixel noise (4096 B): Arith+zstd=%d B vs XOR+zstd=%d B", len(compArith), len(compXOR))
}

func TestSubArith_EmptyAndMismatchedLengths(t *testing.T) {
	pat := []byte{10, 20, 30, 40}
	orig := []byte{11, 19, 30, 42, 99, 250}
	res := SubArith(orig, pat)
	got := ApplyArith(pat, res)
	if !bytes.Equal(got, orig) {
		t.Fatalf("mismatched length roundtrip failed: got %v want %v", got, orig)
	}
	if gotEmpty := ApplyArith(pat, nil); !bytes.Equal(gotEmpty, pat) {
		t.Fatalf("empty residual should return pattern copy: got %v want %v", gotEmpty, pat)
	}
}
