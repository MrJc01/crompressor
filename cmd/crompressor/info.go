package main

import (
	"fmt"
	"io"
	"math"
	"os"
	"sort"

	"github.com/MrJc01/crompressor/internal/codebook"
	"github.com/MrJc01/crompressor/internal/crypto"
	"github.com/MrJc01/crompressor/pkg/format"
	"github.com/spf13/cobra"
)

func infoCmd() *cobra.Command {
	var input, codebookPath, encryptionKey, kdfSpec string

	cmd := &cobra.Command{
		Use:   "info",
		Short: "Display detailed statistics of a .crom file",
		Long:  `Analyzes the .crom file and displays header, block table, fragmentation, entropy, and CodebookID distribution.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if input == "" {
				return fmt.Errorf("flag --input is required")
			}

			fmt.Println("╔═══════════════════════════════════════════╗")
			fmt.Println("║             CROMPRESSOR INFO              ║")
			fmt.Println("╠═══════════════════════════════════════════╣")
			fmt.Printf("║  Input:    %-30s ║\n", input)
			fmt.Println("╚═══════════════════════════════════════════╝")

			f, err := os.Open(input)
			if err != nil {
				return fmt.Errorf("error opening %s: %w", input, err)
			}
			defer f.Close()

			fileStat, err := f.Stat()
			if err != nil {
				return err
			}

			var brainHashPtr *[32]byte
			if codebookPath != "" {
				cb, err := codebook.Open(codebookPath)
				if err != nil {
					return fmt.Errorf("error opening codebook %s: %w", codebookPath, err)
				}
				bh := cb.BuildHash()
				cb.Close()
				brainHashPtr = &bh
			}

			reader := format.NewReader(f)
			header, blockTable, entries, rStream, err := reader.ReadStreamWithKDF(encryptionKey, kdfSpec, brainHashPtr)
			if err != nil {
				return fmt.Errorf("format parse error: %w", err)
			}
			compDeltaPool, _ := io.ReadAll(rStream)

			// Header
			fmt.Println("\n═══ Header ═══")
			fmt.Printf("  Version:       %d\n", header.Version)
			fmt.Printf("  Encrypted:     %v\n", header.IsEncrypted)
			if header.IsEncrypted {
				fmt.Printf("  KDF:           %s\n", crypto.KDFModeName(header.KDFMode))
				fmt.Printf("  Brain Encrypt: %v\n", header.BrainEncrypted)
			}
			fmt.Printf("  Passthrough:   %v\n", header.IsPassthrough)
			fmt.Printf("  Lossy (Edge):  %v\n", header.IsLossy)
			fmt.Printf("  Brain Dict:    %v\n", header.UsesBrainDict)
			fmt.Printf("  Comp. Table:   %v\n", header.CompressedTable)
			if header.ChunkSize > 0 {
				fmt.Printf("  Chunk Size:    %d bytes\n", header.ChunkSize)
			}
			fmt.Printf("  Original Size: %d bytes\n", header.OriginalSize)
			fmt.Printf("  Original Hash: %x\n", header.OriginalHash[:16])
			fmt.Printf("  Chunk Count:   %d\n", header.ChunkCount)
			fmt.Printf("  File Size:     %d bytes\n", fileStat.Size())

			// Block Table
			if header.Version >= format.Version2 && len(blockTable) > 0 {
				fmt.Printf("\n═══ Block Table (%d blocks) ═══\n", len(blockTable))

				var totalCompressed uint64
				minBlock := uint32(^uint32(0))
				maxBlock := uint32(0)

				for _, size := range blockTable {
					totalCompressed += uint64(size)
					if size < minBlock {
						minBlock = size
					}
					if size > maxBlock {
						maxBlock = size
					}
				}

				avgBlock := totalCompressed / uint64(len(blockTable))
				fmt.Printf("  Total Compressed: %d bytes\n", totalCompressed)
				fmt.Printf("  Average Block:    %d bytes\n", avgBlock)
				fmt.Printf("  Min Block:        %d bytes\n", minBlock)
				fmt.Printf("  Max Block:        %d bytes\n", maxBlock)

				if header.OriginalSize > 0 {
					fragmentationRatio := float64(fileStat.Size()) / float64(header.OriginalSize)
					fmt.Printf("  Compression Ratio: %.4f (packed/original)\n", fragmentationRatio)
				}
			}

			// Shannon Entropy
			if len(compDeltaPool) > 0 {
				ent := shannonEntropy(compDeltaPool)
				fmt.Printf("\n═══ Entropy ═══\n")
				fmt.Printf("  Shannon Entropy (Delta Pool): %.4f bits/byte\n", ent)
				fmt.Printf("  Max Possible:                 8.0000 bits/byte\n")
				fmt.Printf("  Randomness:                   %.2f%%\n", ent/8.0*100)
			}

			// CodebookID Distribution (Top-10)
			if len(entries) > 0 {
				fmt.Printf("\n═══ CodebookID Distribution (Top-10) ═══\n")

				freq := make(map[uint64]int)
				literalCount := 0
				for _, e := range entries {
					if e.CodebookIndex == format.LiteralCodebookIndex || e.CodebookID == format.LiteralCodebookID {
						literalCount++
						continue
					}
					id := e.CodebookID &^ format.FlagIsPatch // Internal flag, not part of the ID
					freq[id]++
				}

				if literalCount > 0 {
					litPct := float64(literalCount) / float64(len(entries)) * 100
					fmt.Printf("  Literals: %d/%d (%.2f%%)\n", literalCount, len(entries), litPct)
				}

				type idCount struct {
					ID    uint64
					Count int
				}
				sorted := make([]idCount, 0, len(freq))
				for id, c := range freq {
					sorted = append(sorted, idCount{id, c})
				}
				sort.Slice(sorted, func(i, j int) bool {
					if sorted[i].Count != sorted[j].Count {
						return sorted[i].Count > sorted[j].Count
					}
					return sorted[i].ID < sorted[j].ID
				})

				limit := 10
				if len(sorted) < limit {
					limit = len(sorted)
				}
				for i := 0; i < limit; i++ {
					pct := float64(sorted[i].Count) / float64(len(entries)) * 100
					fmt.Printf("  #%02d  CodebookID: %-10d  Count: %-6d  (%.2f%%)\n",
						i+1, sorted[i].ID, sorted[i].Count, pct)
				}
				fmt.Printf("  ... %d unique CodebookIDs total\n", len(freq))
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&input, "input", "i", "", "Input .crom file path")
	cmd.Flags().StringVarP(&codebookPath, "codebook", "c", "", "Codebook path (.cromdb)")
	cmd.Flags().StringVar(&encryptionKey, "decrypt", "", "Passphrase for AES-256-GCM decryption")
	cmd.Flags().StringVar(&kdfSpec, "kdf", "", "Custom KDF spec (only needed for custom --kdf files)")
	cmd.Flags().StringVar(&encryptionKey, "encrypt", "", "Alias for --decrypt (kept for compatibility)")
	_ = cmd.Flags().MarkHidden("encrypt")

	return cmd
}

// shannonEntropy calculates the Shannon Entropy (bits per byte) of a byte slice.
func shannonEntropy(data []byte) float64 {
	if len(data) == 0 {
		return 0
	}
	var freq [256]float64
	for _, b := range data {
		freq[b]++
	}
	total := float64(len(data))
	entropy := 0.0
	for _, f := range freq {
		if f > 0 {
			p := f / total
			entropy -= p * math.Log2(p)
		}
	}
	return entropy
}
