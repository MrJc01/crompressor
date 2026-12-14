package entropy_test

import (
	"bytes"
	"testing"

	"github.com/MrJc01/crompressor/pkg/entropy"
)

func TestEntropyWrapper(t *testing.T) {
	zeroScore := entropy.Shannon(bytes.Repeat([]byte{0x00}, 1024))
	if zeroScore != 0.0 {
		t.Fatalf("expected 0.0 entropy for constant bytes, got %f", zeroScore)
	}
	if !entropy.IsLowEntropy(zeroScore) {
		t.Fatalf("expected IsLowEntropy(0.0) to be true")
	}

	uniform := make([]byte, 256)
	for i := range uniform {
		uniform[i] = byte(i)
	}
	highScore := entropy.Shannon(uniform)
	if highScore < 7.99 {
		t.Fatalf("expected ~8.0 entropy for uniform bytes, got %f", highScore)
	}
	if entropy.IsLowEntropy(highScore) {
		t.Fatalf("expected IsLowEntropy(8.0) to be false")
	}
}
