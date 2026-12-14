// Package nd provides a general N-dimensional row-major tensor tiler for CROM.
//
// Any 1D, 2D (images), 3D (video volumes / voxels), 4D, or N-D byte array can be
// rearranged into contiguous N-dimensional tiles of uniform byte size for codebook
// training and approximate-search compression, then reconstructed bit-for-bit
// via Untile — even when dimensions are not exact multiples of the tile size.
package nd

import (
	"fmt"
	"strconv"
	"strings"
)

// Spec defines an N-dimensional tensor shape and tile geometry.
type Spec struct {
	Shape     []int // Outer dimensions in row-major order, e.g. [H, W, C] or [T, H, W, C]
	Tile      []int // Tile dimensions along each axis, same rank as Shape
	ElemBytes int   // Bytes per element (default 1)
}

// ParseDims parses a dimension string like "1080x1920x3", "16x16x3", or "30,360,640,3".
func ParseDims(s string) ([]int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, fmt.Errorf("nd: empty dimension string")
	}
	replacer := strings.NewReplacer("X", "x", ",", "x", "*", "x")
	parts := strings.Split(replacer.Replace(s), "x")
	dims := make([]int, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			return nil, fmt.Errorf("nd: invalid dimension syntax %q", s)
		}
		v, err := strconv.Atoi(p)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("nd: dimension %q must be a positive integer", p)
		}
		dims = append(dims, v)
	}
	return dims, nil
}

// NewSpec validates and constructs an N-D tiling specification.
func NewSpec(shape, tile []int, elemBytes int) (*Spec, error) {
	if len(shape) == 0 {
		return nil, fmt.Errorf("nd: shape must have at least 1 dimension")
	}
	if len(shape) != len(tile) {
		return nil, fmt.Errorf("nd: shape rank (%d) must match tile rank (%d)", len(shape), len(tile))
	}
	if elemBytes <= 0 {
		elemBytes = 1
	}
	for i := range shape {
		if shape[i] <= 0 || tile[i] <= 0 {
			return nil, fmt.Errorf("nd: dimensions must be positive (axis %d: shape=%d tile=%d)", i, shape[i], tile[i])
		}
	}
	sCopy := append([]int(nil), shape...)
	tCopy := append([]int(nil), tile...)
	return &Spec{Shape: sCopy, Tile: tCopy, ElemBytes: elemBytes}, nil
}

// RawBytes returns the exact byte length of the untiled row-major tensor.
func (s *Spec) RawBytes() int {
	n := s.ElemBytes
	for _, d := range s.Shape {
		n *= d
	}
	return n
}

// TileBytes returns the byte length of one N-D tile (suitable as CodewordSize).
func (s *Spec) TileBytes() int {
	n := s.ElemBytes
	for _, t := range s.Tile {
		n *= t
	}
	return n
}

// Grid returns the number of tiles along each axis.
func (s *Spec) Grid() []int {
	g := make([]int, len(s.Shape))
	for i := range s.Shape {
		g[i] = (s.Shape[i] + s.Tile[i] - 1) / s.Tile[i]
	}
	return g
}

// NumTiles returns the total number of tiles covering the tensor.
func (s *Spec) NumTiles() int {
	n := 1
	for _, g := range s.Grid() {
		n *= g
	}
	return n
}

// TiledBytes returns NumTiles() * TileBytes().
func (s *Spec) TiledBytes() int {
	return s.NumTiles() * s.TileBytes()
}

func computeStrides(dims []int, elemBytes int) []int {
	strides := make([]int, len(dims))
	cur := elemBytes
	for i := len(dims) - 1; i >= 0; i-- {
		strides[i] = cur
		cur *= dims[i]
	}
	return strides
}

// Tile rearranges an N-dimensional row-major byte slice into contiguous N-D tiles.
// Boundary tiles that extend past Shape are edge-replicated so every tile has exact
// length TileBytes() without artificial zero edges.
func (s *Spec) TileData(raw []byte) ([]byte, error) {
	want := s.RawBytes()
	if len(raw) != want {
		return nil, fmt.Errorf("nd: raw length %d does not match shape %v (%d bytes)", len(raw), s.Shape, want)
	}
	rank := len(s.Shape)
	grid := s.Grid()
	rawStrides := computeStrides(s.Shape, s.ElemBytes)
	tileBytes := s.TileBytes()
	out := make([]byte, s.TiledBytes())

	// Precompute innermost contiguous run length (axis rank-1)
	innerTile := s.Tile[rank-1]
	innerShape := s.Shape[rank-1]
	elem := s.ElemBytes

	tileCoords := make([]int, rank)
	localCoords := make([]int, rank)
	tileIdx := 0

	var walkTiles func(axis int)
	walkTiles = func(axis int) {
		if axis == rank {
			outPos := tileIdx * tileBytes
			// Walk all local coordinates within this tile (fast inner loop on last axis)
			var walkLocal func(ax int, baseRawOff int)
			walkLocal = func(ax int, baseRawOff int) {
				if ax == rank-1 {
					gStart := tileCoords[ax] * innerTile
					for l := 0; l < innerTile; l++ {
						c := gStart + l
						if c >= innerShape {
							c = innerShape - 1 // edge-replicate boundary
						}
						src := baseRawOff + c*elem
						copy(out[outPos:outPos+elem], raw[src:src+elem])
						outPos += elem
					}
					return
				}
				gStart := tileCoords[ax] * s.Tile[ax]
				lim := s.Shape[ax]
				st := rawStrides[ax]
				for l := 0; l < s.Tile[ax]; l++ {
					c := gStart + l
					if c >= lim {
						c = lim - 1
					}
					localCoords[ax] = l
					walkLocal(ax+1, baseRawOff+c*st)
				}
			}
			walkLocal(0, 0)
			tileIdx++
			return
		}
		for g := 0; g < grid[axis]; g++ {
			tileCoords[axis] = g
			walkTiles(axis + 1)
		}
	}
	walkTiles(0)
	return out, nil
}

// UntileData reverses TileData, restoring the exact original N-D row-major byte slice
// bit-for-bit and discarding any boundary padding.
func (s *Spec) UntileData(tiled []byte) ([]byte, error) {
	want := s.TiledBytes()
	if len(tiled) != want {
		return nil, fmt.Errorf("nd: tiled length %d does not match expected %d bytes", len(tiled), want)
	}
	rank := len(s.Shape)
	grid := s.Grid()
	rawStrides := computeStrides(s.Shape, s.ElemBytes)
	tileBytes := s.TileBytes()
	out := make([]byte, s.RawBytes())

	innerTile := s.Tile[rank-1]
	innerShape := s.Shape[rank-1]
	elem := s.ElemBytes

	tileCoords := make([]int, rank)
	tileIdx := 0

	var walkTiles func(axis int)
	walkTiles = func(axis int) {
		if axis == rank {
			inPos := tileIdx * tileBytes
			var walkLocal func(ax int, baseRawOff int, oob bool)
			walkLocal = func(ax int, baseRawOff int, oob bool) {
				if ax == rank-1 {
					if oob {
						inPos += innerTile * elem
						return
					}
					gStart := tileCoords[ax] * innerTile
					valid := innerTile
					if gStart+valid > innerShape {
						valid = innerShape - gStart
					}
					if valid > 0 {
						dst := baseRawOff + gStart*elem
						copy(out[dst:dst+valid*elem], tiled[inPos:inPos+valid*elem])
					}
					inPos += innerTile * elem
					return
				}
				gStart := tileCoords[ax] * s.Tile[ax]
				lim := s.Shape[ax]
				st := rawStrides[ax]
				for l := 0; l < s.Tile[ax]; l++ {
					c := gStart + l
					walkLocal(ax+1, baseRawOff+c*st, oob || c >= lim)
				}
			}
			walkLocal(0, 0, false)
			tileIdx++
			return
		}
		for g := 0; g < grid[axis]; g++ {
			tileCoords[axis] = g
			walkTiles(axis + 1)
		}
	}
	walkTiles(0)
	return out, nil
}
