//go:build !wasm

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/MrJc01/crompressor/internal/crypto"
	"github.com/MrJc01/crompressor/pkg/cromlib"
	"github.com/MrJc01/crompressor/pkg/format"
	"github.com/MrJc01/crompressor/pkg/trainer"
	"github.com/spf13/cobra"
)

const maxWebBodyBytes = 64 << 20 // 64 MiB safety cap per request

func newWebHandler(staticDir string) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "ok",
			"version": version,
			"engine":  "crompressor",
		})
	})

	// POST /api/train?chunkSize=4096&maxCodewords=8192 (raw body = training data)
	// Returns raw .cromdb bytes.
	mux.HandleFunc("/api/train", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "use POST"})
			return
		}
		start := time.Now()
		chunkSize, _ := strconv.Atoi(r.URL.Query().Get("chunkSize"))
		maxCodewords, _ := strconv.Atoi(r.URL.Query().Get("maxCodewords"))

		body, err := io.ReadAll(io.LimitReader(r.Body, maxWebBodyBytes))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		cb, err := trainer.TrainBytes(body, chunkSize, maxCodewords)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Crom-Duration-Ms", fmt.Sprintf("%.2f", float64(time.Since(start).Microseconds())/1000.0))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(cb)
	})

	// POST /api/pack (JSON: { "data": "<base64>", "codebook": "<base64>" })
	// Returns JSON with real metrics + base64 .crom payload.
	mux.HandleFunc("/api/pack", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "use POST"})
			return
		}
		var req struct {
			Data     string `json:"data"`
			Codebook string `json:"codebook"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, maxWebBodyBytes)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		rawData, err := base64.StdEncoding.DecodeString(req.Data)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid base64 data"})
			return
		}
		rawCB, err := base64.StdEncoding.DecodeString(req.Codebook)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid base64 codebook"})
			return
		}

		packed, metrics, err := cromlib.PackBytes(rawData, rawCB, cromlib.DefaultPackOptions())
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"originalSize":   metrics.OriginalSize,
			"compressedSize": metrics.PackedSize,
			"chunks":         metrics.TotalChunks,
			"hitRate":        metrics.HitRate,
			"entropy":        metrics.Entropy,
			"durationMs":     float64(metrics.Duration.Microseconds()) / 1000.0,
			"crom":           base64.StdEncoding.EncodeToString(packed),
		})
	})

	// POST /api/unpack (JSON: { "crom": "<base64>", "codebook": "<base64>" })
	mux.HandleFunc("/api/unpack", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "use POST"})
			return
		}
		start := time.Now()
		var req struct {
			Crom     string `json:"crom"`
			Codebook string `json:"codebook"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, maxWebBodyBytes)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		rawCrom, err := base64.StdEncoding.DecodeString(req.Crom)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid base64 crom"})
			return
		}
		rawCB, err := base64.StdEncoding.DecodeString(req.Codebook)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid base64 codebook"})
			return
		}

		restored, err := cromlib.UnpackBytes(rawCrom, rawCB, cromlib.DefaultUnpackOptions())
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		sum := sha256.Sum256(restored)
		writeJSON(w, http.StatusOK, map[string]any{
			"size":       len(restored),
			"sha256":     hex.EncodeToString(sum[:]),
			"durationMs": float64(time.Since(start).Microseconds()) / 1000.0,
			"data":       base64.StdEncoding.EncodeToString(restored),
		})
	})

	// POST /api/info (raw body = .crom bytes)
	mux.HandleFunc("/api/info", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "use POST"})
			return
		}
		rawCrom, err := io.ReadAll(io.LimitReader(r.Body, maxWebBodyBytes))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		reader := format.NewReader(bytes.NewReader(rawCrom))
		header, blockTable, entries, err := reader.ReadMetadata("")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"version":        header.Version,
			"originalSize":   header.OriginalSize,
			"originalHash":   hex.EncodeToString(header.OriginalHash[:]),
			"chunkCount":     header.ChunkCount,
			"chunkSize":      header.ChunkSize,
			"blocks":         len(blockTable),
			"entries":        len(entries),
			"isEncrypted":    header.IsEncrypted,
			"kdf":            crypto.KDFModeName(header.KDFMode),
			"brainEncrypted": header.BrainEncrypted,
			"isPassthrough":  header.IsPassthrough,
			"isLossy":        header.IsLossy,
			"usesBrainDict":  header.UsesBrainDict,
		})
	})

	if staticDir != "" {
		mux.Handle("/", http.FileServer(http.Dir(staticDir)))
	}
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func webCmd() *cobra.Command {
	var port int
	var staticDir string

	cmd := &cobra.Command{
		Use:   "web",
		Short: "Inicia o servidor web local com a interface WASM e API real do Crompressor",
		RunE: func(cmd *cobra.Command, args []string) error {
			addr := fmt.Sprintf(":%d", port)
			fmt.Printf("✔ Crompressor Web rodando em http://localhost%s (static: %s)\n", addr, staticDir)
			fmt.Println("  Endpoints reais: /api/health, /api/train, /api/pack, /api/unpack, /api/info")
			return http.ListenAndServe(addr, newWebHandler(staticDir))
		},
	}

	cmd.Flags().IntVarP(&port, "port", "p", 8080, "Porta HTTP local")
	cmd.Flags().StringVar(&staticDir, "static", "./examples/www", "Diretório de arquivos estáticos (HTML/WASM)")
	return cmd
}
