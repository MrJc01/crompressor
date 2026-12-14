package main

import (
	"fmt"

	"github.com/MrJc01/crompressor/pkg/cromlib"
	"github.com/spf13/cobra"
)

func grepCmd() *cobra.Command {
	var inputPath, codebookPath, encryptionKey, kdfSpec string
	var maxDisplay int

	cmd := &cobra.Command{
		Use:   "grep <query>",
		Short: "Search inside a .crom file (codebook chunks, literals, and across boundaries)",
		Long:  `Scans a .crom file for a query string across codebook references, literal chunks, encrypted payloads, and chunk/block boundaries without writing a decompressed file to disk.`,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if inputPath == "" {
				return fmt.Errorf("flag --input is required")
			}
			target := args[0]

			isCloud := len(inputPath) > 7 && (inputPath[:7] == "http://" || inputPath[:8] == "https://")

			fmt.Println("╔═══════════════════════════════════════════╗")
			if isCloud {
				fmt.Println("║       CROMPRESSOR GREP (Remote)           ║")
			} else {
				fmt.Println("║       CROMPRESSOR GREP (Local)            ║")
			}
			fmt.Println("╠═══════════════════════════════════════════╣")
			fmt.Printf("║  Target:   %-30s ║\n", target)
			fmt.Printf("║  Input:    %-30s ║\n", inputPath)
			if codebookPath != "" {
				fmt.Printf("║  Codebook: %-30s ║\n", codebookPath)
			}
			fmt.Println("╚═══════════════════════════════════════════╝")

			_, err := cromlib.GrepWithOptions(target, inputPath, codebookPath, cromlib.GrepOptions{
				EncryptionKey: encryptionKey,
				KDF:           kdfSpec,
				MaxDisplay:    maxDisplay,
			})
			return err
		},
	}

	cmd.Flags().StringVarP(&inputPath, "input", "i", "", "Input .crom file path (supports HTTP/HTTPS URLs)")
	cmd.Flags().StringVarP(&codebookPath, "codebook", "c", "", "Codebook path (.cromdb); optional for standalone/passthrough files")
	cmd.Flags().StringVar(&encryptionKey, "decrypt", "", "Passphrase for encrypted .crom files")
	cmd.Flags().StringVar(&kdfSpec, "kdf", "", "Custom KDF spec (only needed for custom --kdf files)")
	cmd.Flags().IntVar(&maxDisplay, "max", 20, "Maximum number of match snippets to display")

	return cmd
}
