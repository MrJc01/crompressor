package delta_test

import (
	"bytes"
	"testing"

	"github.com/MrJc01/crompressor/pkg/delta"
)

func TestDeltaWrapper_XORPatchAndPool(t *testing.T) {
	pattern := []byte("abcdefgh12345678")
	original := []byte("abcdEFGH12345679")

	d := delta.XOR(original, pattern)
	restored := delta.Apply(pattern, d)
	if !bytes.Equal(restored, original) {
		t.Fatalf("XOR/Apply mismatch: got %q, want %q", restored, original)
	}

	patch := delta.Diff(original, pattern)
	patched, err := delta.ApplyPatch(pattern, patch)
	if err != nil {
		t.Fatalf("ApplyPatch: %v", err)
	}
	if !bytes.Equal(patched, original) {
		t.Fatalf("Diff/ApplyPatch mismatch: got %q, want %q", patched, original)
	}

	pool := bytes.Repeat([]byte("crompressor-delta-pool-test-"), 200)
	comp, err := delta.CompressPool(pool)
	if err != nil {
		t.Fatalf("CompressPool: %v", err)
	}
	decomp, err := delta.DecompressPool(comp)
	if err != nil {
		t.Fatalf("DecompressPool: %v", err)
	}
	if !bytes.Equal(decomp, pool) {
		t.Fatalf("CompressPool/DecompressPool mismatch")
	}
}
