package main

import (
	"fmt"

	"github.com/MrJc01/crompressor/internal/trainer"
	"github.com/schollz/progressbar/v3"
	"github.com/spf13/cobra"
)

func trainCmd() *cobra.Command {
	var inputDir, outputPath, updatePath, basePath string
	var shapeStr, tileStr string
	var maxCodewords, concurrency, chunkSize int
	var augmentTrain, useBPE, appendOnly, useCDC bool

	cmd := &cobra.Command{
		Use:   "train",
		Short: "Train a codebook from data in a directory",
		Long:  `Scans files in batch, extracts frequent patterns, and selects an elite set with LSH diversity to form a universal .cromdb codebook.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if inputDir == "" || outputPath == "" {
				return fmt.Errorf("flags --input and --output are required")
			}

			ndSpec, err := parseNDSpec(shapeStr, tileStr)
			if err != nil {
				return err
			}
			trainInputDir := inputDir
			if ndSpec != nil {
				tmpDir, cleanup, err := tileDirectoryToTemp(inputDir, ndSpec)
				if err != nil {
					return err
				}
				defer cleanup()
				trainInputDir = tmpDir
				if chunkSize == 0 {
					chunkSize = ndSpec.TileBytes()
				}
			}

			fmt.Println("╔═══════════════════════════════════════════╗")
			fmt.Println("║            CROMPRESSOR TRAIN              ║")
			fmt.Println("╠═══════════════════════════════════════════╣")
			fmt.Printf("║  Input Dir: %-29s ║\n", inputDir)
			fmt.Printf("║  Output:    %-29s ║\n", outputPath)
			fmt.Printf("║  Target:    %-29d ║\n", maxCodewords)
			if updatePath != "" {
				if appendOnly {
					fmt.Printf("║  Mode:      %-29s ║\n", "Update (Append-Only)")
				} else {
					fmt.Printf("║  Mode:      %-29s ║\n", "Incremental Update")
				}
			} else if basePath != "" {
				fmt.Printf("║  Mode:      %-29s ║\n", "Transfer Learning")
			} else {
				fmt.Printf("║  Mode:      %-29s ║\n", "Standard")
			}
			if useBPE {
				fmt.Printf("║  Engine:    %-29s ║\n", "BPE (Neural Tokenizer)")
			}
			if useCDC {
				fmt.Printf("║  Chunking:  %-29s ║\n", "FastCDC (Content-Defined)")
			}
			if ndSpec != nil {
				fmt.Printf("║  N-D Grid:  %-29s ║\n", fmt.Sprintf("%s / %s", shapeStr, tileStr))
			}
			fmt.Println("╚═══════════════════════════════════════════╝")

			bar := progressbar.DefaultBytes(-1, "Extracting Patterns")

			opts := trainer.DefaultTrainOptions()
			opts.InputDir = trainInputDir
			opts.OutputPath = outputPath
			if maxCodewords > 0 {
				opts.MaxCodewords = maxCodewords
			}
			if concurrency > 0 {
				opts.Concurrency = concurrency
			}
			if chunkSize > 0 {
				opts.ChunkSize = chunkSize
			} else if updatePath != "" {
				opts.ChunkSize = 0 // inherit CodewordSize from the existing codebook
			}
			opts.UpdatePath = updatePath
			opts.AppendOnly = appendOnly
			opts.BasePath = basePath
			opts.DataAugmentation = augmentTrain
			opts.UseBPE = useBPE
			opts.UseCDC = useCDC
			opts.OnProgress = func(n int) {
				bar.Add(n)
			}

			res, err := trainer.Train(opts)
			if err != nil {
				return fmt.Errorf("training error: %v", err)
			}

			fmt.Printf("\n✔ Training completed in %v\n", res.Duration)
			fmt.Printf("  Files Parsed:    %d\n", res.TotalFiles)
			fmt.Printf("  Total Bytes:     %d\n", res.TotalBytes)
			fmt.Printf("  Unique Patterns: %d\n", res.UniquePatterns)
			fmt.Printf("  Elite Selected:  %d\n", res.SelectedElite)
			if res.MergedPatterns > 0 {
				fmt.Printf("  Merged Patterns: %d\n", res.MergedPatterns)
				fmt.Printf("  Replaced Slots:  %d\n", res.ReplacedSlots)
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&inputDir, "input", "i", "", "Directory with training data")
	cmd.Flags().StringVarP(&outputPath, "output", "o", "", "Output .cromdb path")
	cmd.Flags().IntVarP(&maxCodewords, "size", "s", 8192, "Maximum codebook entries")
	cmd.Flags().IntVarP(&chunkSize, "chunk-size", "k", 0, "Base chunk size (0 = auto)")
	cmd.Flags().IntVar(&concurrency, "concurrency", 4, "Number of parallel goroutines")
	cmd.Flags().StringVar(&updatePath, "update", "", "Existing .cromdb for incremental update")
	cmd.Flags().BoolVar(&appendOnly, "append-only", false, "With --update: keep existing IDs 0..N-1 intact and append new patterns (preserves old .crom compatibility)")
	cmd.Flags().StringVar(&basePath, "base", "", "Base .cromdb for transfer learning")
	cmd.Flags().BoolVar(&augmentTrain, "augment", false, "Apply stochastic bit-shift augmentation")
	cmd.Flags().BoolVar(&useBPE, "use-bpe", false, "Use BPE tokenizer engine instead of raw frequency")
	cmd.Flags().BoolVar(&useCDC, "cdc", false, "Use bounded FastCDC Content-Defined Chunking (matches pack --cdc on shifted/concatenated files)")
	cmd.Flags().StringVar(&shapeStr, "shape", "", "N-dimensional tensor shape (e.g. 1080x1920x3 or 30x360x640x3)")
	cmd.Flags().StringVar(&tileStr, "tile", "", "N-dimensional tile shape matching --shape rank (e.g. 16x16x3 or 2x16x16x3)")

	return cmd
}
