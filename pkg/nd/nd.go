// Package nd re-exports the N-dimensional tensor tiler for satellite repositories
// (crompressor-sql-image, crompressor-video, crompressor-neuronio, etc).
package nd

import "github.com/MrJc01/crompressor/internal/nd"

// Spec defines an N-dimensional tensor shape and tile geometry.
type Spec = nd.Spec

// ParseDims parses a dimension string like "1080x1920x3" or "30,360,640,3".
func ParseDims(s string) ([]int, error) {
	return nd.ParseDims(s)
}

// NewSpec validates and constructs an N-D tiling specification.
func NewSpec(shape, tile []int, elemBytes int) (*Spec, error) {
	return nd.NewSpec(shape, tile, elemBytes)
}
