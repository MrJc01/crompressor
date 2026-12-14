//go:build js && wasm

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"syscall/js"
	"time"

	"github.com/MrJc01/crompressor/pkg/cromlib"
	"github.com/MrJc01/crompressor/pkg/format"
	"github.com/MrJc01/crompressor/pkg/trainer"
)

func jsErr(msg string) map[string]any {
	return map[string]any{"error": msg}
}

func bytesToJS(b []byte) js.Value {
	arr := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(arr, b)
	return arr
}

func jsToBytes(v js.Value) []byte {
	n := v.Get("byteLength").Int()
	b := make([]byte, n)
	js.CopyBytesToGo(b, v)
	return b
}

func main() {
	js.Global().Set("CromVersion", js.FuncOf(func(this js.Value, args []js.Value) any {
		return "Crompressor v2.0 WASM (AlignedChunker + Archive SHA-256)"
	}))

	// CromTrain(inputUint8Array, chunkSize, maxCodewords) -> { codebook: Uint8Array, size, durationMs }
	js.Global().Set("CromTrain", js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return jsErr("CromTrain requires at least 1 argument: Uint8Array")
		}
		start := time.Now()
		data := jsToBytes(args[0])
		chunkSize := 4096
		maxCodewords := 8192
		if len(args) >= 2 && args[1].Type() == js.TypeNumber {
			chunkSize = args[1].Int()
		}
		if len(args) >= 3 && args[2].Type() == js.TypeNumber {
			maxCodewords = args[2].Int()
		}
		cbBytes, err := trainer.TrainBytes(data, chunkSize, maxCodewords)
		if err != nil {
			return jsErr(err.Error())
		}
		return map[string]any{
			"codebook":   bytesToJS(cbBytes),
			"size":       len(cbBytes),
			"chunkSize":  chunkSize,
			"durationMs": float64(time.Since(start).Microseconds()) / 1000.0,
		}
	}))

	// CromPack(inputUint8Array, codebookUint8Array) -> { originalSize, compressedSize, chunks, hitRate, entropy, ratio, durationMs, data }
	js.Global().Set("CromPack", js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 2 {
			return jsErr("CromPack requires 2 arguments: (inputUint8Array, codebookUint8Array)")
		}
		input := jsToBytes(args[0])
		cb := jsToBytes(args[1])
		if len(cb) == 0 {
			return jsErr("codebook is empty: train or load a .cromdb first")
		}

		opts := cromlib.DefaultPackOptions()
		packed, metrics, err := cromlib.PackBytes(input, cb, opts)
		if err != nil {
			return jsErr(err.Error())
		}

		ratio := 0.0
		if metrics.OriginalSize > 0 {
			ratio = (1.0 - float64(metrics.PackedSize)/float64(metrics.OriginalSize)) * 100.0
		}
		return map[string]any{
			"originalSize":   int(metrics.OriginalSize),
			"compressedSize": int(metrics.PackedSize),
			"chunks":         metrics.TotalChunks,
			"hitRate":        fmt.Sprintf("%.2f%%", metrics.HitRate),
			"entropy":        fmt.Sprintf("%.2f bits/B", metrics.Entropy),
			"ratio":          fmt.Sprintf("%.2f%% redução", ratio),
			"durationMs":     float64(metrics.Duration.Microseconds()) / 1000.0,
			"data":           bytesToJS(packed),
		}
	}))

	// CromUnpack(cromUint8Array, codebookUint8Array) -> { size, sha256, durationMs, data }
	js.Global().Set("CromUnpack", js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 2 {
			return jsErr("CromUnpack requires 2 arguments: (cromUint8Array, codebookUint8Array)")
		}
		start := time.Now()
		cromData := jsToBytes(args[0])
		cb := jsToBytes(args[1])

		restored, err := cromlib.UnpackBytes(cromData, cb, cromlib.DefaultUnpackOptions())
		if err != nil {
			return jsErr(err.Error())
		}
		sum := sha256.Sum256(restored)
		return map[string]any{
			"size":       len(restored),
			"sha256":     hex.EncodeToString(sum[:]),
			"durationMs": float64(time.Since(start).Microseconds()) / 1000.0,
			"data":       bytesToJS(restored),
		}
	}))

	// CromInspect(cromUint8Array) -> parses the real .crom chunk table and returns
	// exact per-chunk spans [originalSize, isLiteral] so the UI can visually highlight
	// brain hits vs literals directly on files or decoded video frames.
	js.Global().Set("CromInspect", js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return jsErr("CromInspect requires 1 argument: cromUint8Array")
		}
		cromData := jsToBytes(args[0])
		reader := format.NewReader(bytes.NewReader(cromData))
		header, blockTable, entries, err := reader.ReadMetadata("")
		if err != nil {
			return jsErr(err.Error())
		}

		// Pack chunk map tightly: for each chunk -> [uint32 originalSize, uint32 isLiteral (0=brain hit, 1=literal)]
		chunkMap := js.Global().Get("Uint32Array").New(len(entries) * 2)
		hits := 0
		literals := 0
		hitBytes := 0
		litBytes := 0
		for i, e := range entries {
			isLit := uint32(0)
			if e.CodebookID == format.LiteralCodebookID || e.CodebookIndex == format.LiteralCodebookIndex {
				isLit = 1
				literals++
				litBytes += int(e.OriginalSize)
			} else {
				hits++
				hitBytes += int(e.OriginalSize)
			}
			chunkMap.SetIndex(i*2, e.OriginalSize)
			chunkMap.SetIndex(i*2+1, isLit)
		}

		return map[string]any{
			"version":       int(header.Version),
			"originalSize":  int(header.OriginalSize),
			"chunkCount":    int(header.ChunkCount),
			"chunkSize":     int(header.ChunkSize),
			"blocks":        len(blockTable),
			"isPassthrough": header.IsPassthrough,
			"hits":          hits,
			"literals":      literals,
			"hitBytes":      hitBytes,
			"literalBytes":  litBytes,
			"chunks":        chunkMap,
		}
	}))

	// Keep Go WASM runtime alive
	select {}
}
