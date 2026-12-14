package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/MrJc01/crompressor/internal/nd"
)

// parseNDSpec validates optional --shape and --tile flags together.
// Returns (nil, nil) if neither flag was set.
func parseNDSpec(shapeStr, tileStr string) (*nd.Spec, error) {
	if shapeStr == "" && tileStr == "" {
		return nil, nil
	}
	if shapeStr == "" || tileStr == "" {
		return nil, fmt.Errorf("flags --shape and --tile must be provided together (e.g. --shape 1080x1920x3 --tile 16x16x3)")
	}
	shape, err := nd.ParseDims(shapeStr)
	if err != nil {
		return nil, fmt.Errorf("invalid --shape: %w", err)
	}
	tile, err := nd.ParseDims(tileStr)
	if err != nil {
		return nil, fmt.Errorf("invalid --tile: %w", err)
	}
	return nd.NewSpec(shape, tile, 1)
}

// tileDirectoryToTemp copies all files in inputDir transformed through spec.TileData
// into a temporary directory, returning its path and cleanup function.
func tileDirectoryToTemp(inputDir string, spec *nd.Spec) (string, func(), error) {
	tmpDir, err := os.MkdirTemp("", "crom_nd_train_*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(tmpDir) }

	idx := 0
	err = filepath.WalkDir(inputDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		tiled, err := spec.TileData(raw)
		if err != nil {
			return fmt.Errorf("nd tile %s: %w", path, err)
		}
		outPath := filepath.Join(tmpDir, fmt.Sprintf("tile_%06d.bin", idx))
		idx++
		return os.WriteFile(outPath, tiled, 0644)
	})
	if err != nil {
		cleanup()
		return "", nil, err
	}
	if idx == 0 {
		cleanup()
		return "", nil, fmt.Errorf("no files found in %s for N-D tiling", inputDir)
	}
	return tmpDir, cleanup, nil
}
