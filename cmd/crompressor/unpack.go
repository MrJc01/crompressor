package main

import (
	"fmt"

	"github.com/MrJc01/crompressor/pkg/cromlib"
	"github.com/spf13/cobra"
)

func unpackCmd() *cobra.Command {
	var input, output, codebookPath string
	var fuzziness float64
	var encryptionKey, kdfSpec string
	var strict bool

	cmd := &cobra.Command{
		Use:   "unpack",
		Short: "Decompress a .crom file",
		Long:  `Reads the .crom file, looks up patterns in the codebook, and reconstructs the original file.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if input == "" || output == "" {
				return fmt.Errorf("flags --input and --output are required")
			}

			fmt.Println("╔═══════════════════════════════════════════╗")
			fmt.Println("║            CROMPRESSOR UNPACK             ║")
			fmt.Println("╠═══════════════════════════════════════════╣")
			fmt.Printf("║  Input:    %-30s ║\n", input)
			fmt.Printf("║  Output:   %-30s ║\n", output)
			if codebookPath != "" {
				fmt.Printf("║  Codebook: %-30s ║\n", codebookPath)
			}
			if fuzziness > 0 {
				fmt.Printf("║  Fuzziness: %-29.2f ║\n", fuzziness)
			}
			if encryptionKey != "" {
				fmt.Printf("║  Security: AES-256-GCM Enabled            ║\n")
			}
			fmt.Println("╚═══════════════════════════════════════════╝")

			opts := cromlib.DefaultUnpackOptions()
			opts.Fuzziness = fuzziness
			opts.Strict = strict
			if encryptionKey != "" {
				opts.EncryptionKey = encryptionKey
			}
			opts.KDF = kdfSpec
			if err := cromlib.Unpack(input, output, codebookPath, opts); err != nil {
				return fmt.Errorf("unpack error: %v", err)
			}
			return nil
		},
	}

	cmd.Flags().StringVarP(&input, "input", "i", "", "Input .crom file path")
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output restored file path")
	cmd.Flags().StringVarP(&codebookPath, "codebook", "c", "", "Codebook path (.cromdb); optional if the file carries its own")
	cmd.Flags().Float64Var(&fuzziness, "fuzziness", 0.0, "Reconstruction variance (0 = lossless)")
	cmd.Flags().StringVar(&encryptionKey, "decrypt", "", "Passphrase for AES-256-GCM decryption")
	cmd.Flags().StringVar(&kdfSpec, "kdf", "", "Custom KDF spec (only needed if packed with custom --kdf parameters; presets are auto-detected)")
	cmd.Flags().StringVar(&encryptionKey, "encrypt", "", "Alias for --decrypt (kept for compatibility)")
	_ = cmd.Flags().MarkHidden("encrypt")
	cmd.Flags().BoolVar(&strict, "strict", true, "Abort on any corrupted block; --strict=false keeps a damaged output")

	return cmd
}
