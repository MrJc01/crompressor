package nd

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestTiler_1D_2D_3D_4D_ExactRoundTrip(t *testing.T) {
	cases := []struct {
		name  string
		shape []int
		tile  []int
		elem  int
	}{
		{"1D_exact", []int{1024}, []int{128}, 1},
		{"1D_non_multiple", []int{1000}, []int{128}, 1},
		{"2D_RGB_image_non_multiple", []int{53, 71, 3}, []int{16, 16, 3}, 1},
		{"3D_video_volume", []int{5, 37, 49, 3}, []int{2, 16, 16, 3}, 1},
		{"4D_float32_tensor", []int{3, 5, 7, 9}, []int{2, 4, 4, 4}, 4},
	}

	rng := rand.New(rand.NewSource(42))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := NewSpec(tc.shape, tc.tile, tc.elem)
			if err != nil {
				t.Fatal(err)
			}
			raw := make([]byte, spec.RawBytes())
			rng.Read(raw)

			tiled, err := spec.TileData(raw)
			if err != nil {
				t.Fatalf("TileData: %v", err)
			}
			if len(tiled) != spec.TiledBytes() {
				t.Fatalf("tiled len %d != expected %d", len(tiled), spec.TiledBytes())
			}
			restored, err := spec.UntileData(tiled)
			if err != nil {
				t.Fatalf("UntileData: %v", err)
			}
			if !bytes.Equal(restored, raw) {
				t.Fatalf("UntileData did not match raw input bit-for-bit")
			}
		})
	}
}

func TestParseDims(t *testing.T) {
	got, err := ParseDims("1080x1920x3")
	if err != nil {
		t.Fatal(err)
	}
	want := []int{1080, 1920, 3}
	if len(got) != len(want) || got[0] != 1080 || got[1] != 1920 || got[2] != 3 {
		t.Fatalf("got %v want %v", got, want)
	}
}
