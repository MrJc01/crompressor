// Package cromlib orchestrates the complete encode/decode pipeline for CROM.
package cromlib

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/MrJc01/crompressor/internal/chunker"
	"github.com/MrJc01/crompressor/internal/codebook"
	"github.com/MrJc01/crompressor/internal/crypto"
	"github.com/MrJc01/crompressor/internal/delta"
	"github.com/MrJc01/crompressor/internal/entropy"
	"github.com/MrJc01/crompressor/internal/fractal"
	"github.com/MrJc01/crompressor/internal/merkle"
	"github.com/MrJc01/crompressor/internal/metrics"
	"github.com/MrJc01/crompressor/internal/search"
	"github.com/MrJc01/crompressor/internal/semantic"
	"github.com/MrJc01/crompressor/pkg/format"
)

// PackOptions defines the compiler settings.
type PackOptions struct {
	Mode          string   // "edge" (lossy) or "archive" (lossless, default)
	CodebookPaths []string // [0]=L3, [1]=L2, [2]=L1 (up to 3 supported)
	Concurrency   int
	EncryptionKey string // Passphrase for AES-256-GCM. If empty, no encryption.
	KDF           string // Key derivation spec: "", "standard", "high", "paranoid", "pbkdf2", "legacy", "argon2id:time=...,memory=...,threads=...", "pbkdf2:iter=..."
	BrainEncrypt  bool   // Derive encryption key from the codebook's BuildHash (+ optional EncryptionKey) so literals cannot be read without the brain.
	UseConvergentEncryption bool // If true, encrypts chunks individually via Hash-Derived Key
	GlobalSecret  string // Secret for Convergent Encryption (avoids brute-forcing small chunks)
	ChunkSize      int     // Size of the chunks (default 128)
	UseCDC         bool    // If true, uses FastCDC Content-Defined Chunking instead of FixedChunker
	UseApprox      bool    // If true, uses Multi-Index SimHash + IVF approximate search with lossless arithmetic delta (SubArith)
	ApproxEffort   string  // "fast", "balanced" (default), or "thorough"
	MaxAvgByteDiff float64 // Maximum average per-byte L1 diff (0..255) for approximate arithmetic matching (default 24.0)
	UseACAC        bool    // If true, overrides CDC and uses Advanced Content-Aware Chunking
	ACACDelimiter byte   // Delimiter char for ACAC (e.g. '\n' or ',')
	MultiPass     bool   // If true, restricts codebook usage to Top-256 patterns via two-pass
	MaxCompression bool  // If true, compresses blocks at zstd level 19: much slower, smaller output
	EmbedBrain    bool   // If true, stores the codebook inside the .crom, which then restores on its own (V8)
	// Callback for progress bar integration, called with bytes processed
	OnProgress func(bytesProcessed int)
}

// Metrics holds the output telemetry of the compilation process.
type Metrics struct {
	OriginalSize   uint64
	PackedSize     uint64
	Duration       time.Duration
	HitRate        float64 // Percentage of chunks perfectly matching or with < 50% bit delta
	LiteralChunks  int     // Number of chunks stored verbatim (no codebook match)
	MostFrequentLiteral uint64 // FNV-1a Hash of the most repeated pure literal
	LiteralRepetitions  int    // How many times this verbatim chunk was bypassed
	SuggestedMicroBrain bool   // O(1) Telemetry flag hinting an Epigenetic spawn is justified (> 1000 repetitions)
	TotalChunks    int     // Total number of chunks processed
	AvgSimilarity  float64 // Average similarity across all chunks (0.0-1.0)
	Entropy        float64 // Detected Shannon Entropy
}

// DefaultPackOptions returns sensible defaults.
func DefaultPackOptions() PackOptions {
	return PackOptions{
		Mode:        "archive",
		Concurrency: 4,
		ChunkSize:   chunker.DefaultChunkSize,
		UseCDC:      false,
		OnProgress:  func(n int) {},
	}
}

type progressWriter struct {
	w io.Writer
	onProgress func(int)
}

func (pw *progressWriter) Write(p []byte) (int, error) {
	n, err := pw.w.Write(p)
	if n > 0 && pw.onProgress != nil {
		pw.onProgress(n)
	}
	return n, err
}

// Memory block size to process per batch (16 MB)
const BlockSize = format.BlockSize

// minNearMatchSimilarity is the bit similarity below which XOR against a pattern
// is not worth it: unrelated text already shares about 75-80% of its bits, and
// that XOR hides from zstd the structure it would have compressed.
const minNearMatchSimilarity = 0.90

// Pack reads an input file iteratively, searches the spatial index in parallel,
// and streams compressed/encrypted deltas to disk in block frames without blowing up RAM.
// The output only appears at outputPath once it is complete.
func Pack(inputPath, outputPath, codebookPath string, opts PackOptions) (m *Metrics, err error) {
	start := time.Now()

	opts.OnProgress(0)

	inFile, err := os.Open(inputPath)
	if err != nil {
		return nil, fmt.Errorf("pack: open input file: %w", err)
	}
	defer inFile.Close()

	// 1. Analyze Entropy (Use 64KB for better representation)
	eScore, startBytes, err := entropy.Analyze(inFile, 65536)
	if err != nil {
		return nil, fmt.Errorf("pack: entropy analysis: %w", err)
	}
	// With a brain, even high-entropy data may already be known to the receiver.
	hasBrain := codebookPath != "" || len(opts.CodebookPaths) > 0
	isPassthrough := !hasBrain && opts.Mode != "edge" && entropy.DetectHeuristicBypass(eScore, startBytes)

	// Adaptive Chunk Size Configuration
	if opts.ChunkSize <= 0 {
		if eScore < 3.0 {
			opts.ChunkSize = 64
		} else if eScore < 6.0 {
			opts.ChunkSize = 128
		} else {
			opts.ChunkSize = 512
		}
	}

	// Rewind file to start
	inFile.Seek(0, 0)
	
	var cbs []*codebook.Reader
	if !isPassthrough {
		if len(opts.CodebookPaths) > 0 {
			for _, p := range opts.CodebookPaths {
				cb, err := codebook.Open(p)
				if err != nil {
					return nil, fmt.Errorf("pack: failed to open codebook %s: %w", p, err)
				}
				cbs = append(cbs, cb)
			}
		} else if codebookPath != "" {
			cb, err := codebook.Open(codebookPath)
			if err != nil {
				return nil, fmt.Errorf("pack: failed to open codebook: %w", err)
			}
			cbs = append(cbs, cb)
		}
		defer func() {
			for _, cb := range cbs {
				cb.Close()
			}
		}()
	}

	// Match chunker mode and slot sizing to the codebook.
	if len(cbs) > 0 && !opts.UseACAC {
		if cbs[0].IsCDC() {
			opts.UseCDC = true
		}
		opts.ChunkSize = int(cbs[0].CodewordSize())
	}

	info, err := inFile.Stat()
	if err != nil {
		return nil, err
	}
	originalSize := uint64(info.Size())

	// Small File Guard: don't bother compressing if it adds overhead
	if originalSize < 256 {
		isPassthrough = true
	}

	// Pre-calculate an estimate for dummy space allocation.
	// The REAL chunk count will be set after the processing loop.
	numEstimatedChunks := uint32((originalSize + uint64(opts.ChunkSize) - 1) / uint64(opts.ChunkSize))

	tmpPath := outputPath + ".tmp"
	outFile, err := os.Create(tmpPath)
	if err != nil {
		return nil, err
	}
	defer func() {
		outFile.Close()
		if err != nil {
			os.Remove(tmpPath)
			return
		}
		err = os.Rename(tmpPath, outputPath)
	}()

	// 2. Setup Header
	header := &format.Header{
		Version:       format.Version5, // Merkle sync capable
		OriginalSize:  originalSize,
		ChunkCount:    numEstimatedChunks,
		IsPassthrough: isPassthrough,
		ChunkSize:     uint32(opts.ChunkSize),
		IsLossy:       hasBrain && opts.Mode == "edge",
		UsesBrainDict: len(cbs) > 0,
	}
	var brainDict []byte
	if len(cbs) > 0 {
		brainDict = cbs[0].Dictionary()
	}
	// With large codewords, whatever is not identical goes as a literal: compressing
	// it against the brain dictionary beats XOR against a single pattern.
	literalIfNotExact := opts.ChunkSize >= search.AlignedMinCodewordSize && !opts.UseACAC

	if len(cbs) > 0 {
		cbHashFull := cbs[0].BuildHash()
		copy(header.CodebookHash[:], cbHashFull[:8]) // Legacy CodebookHash slot covered by serialize logic
		for i, cb := range cbs {
			if i < 3 {
				hash := cb.BuildHash()
				copy(header.CodebookHashes[i][:], hash[:8])
			}
		}
	} else {
		cbHashFull := sha256.Sum256([]byte(codebookPath))
		copy(header.CodebookHash[:], cbHashFull[:8])
	}

	var derivedKey []byte
	if opts.BrainEncrypt && len(cbs) == 0 {
		return nil, fmt.Errorf("pack: --brain-encrypt requires a codebook (.cromdb)")
	}
	if opts.EncryptionKey != "" || opts.BrainEncrypt {
		kdfCfg, err := crypto.ParseKDFSpec(opts.KDF)
		if err != nil {
			return nil, fmt.Errorf("pack: %w", err)
		}
		header.IsEncrypted = true
		header.KDFMode = kdfCfg.Mode
		header.BrainEncrypted = opts.BrainEncrypt
		salt, err := crypto.GenerateSalt()
		if err != nil {
			return nil, fmt.Errorf("pack: generate salt: %w", err)
		}
		copy(header.Salt[:], salt)
		var secret []byte
		if opts.BrainEncrypt {
			secret = crypto.CombineBrainSecret(cbs[0].BuildHash(), opts.EncryptionKey)
		} else {
			secret = []byte(opts.EncryptionKey)
		}
		derivedKey = crypto.DeriveKeyWithConfig(secret, salt, kdfCfg)
	}

	// 3. Write Metadata or Passthrough Dump
	if isPassthrough {
		// Just copy the whole file into delta pool encrypted or plain!
		header.ChunkCount = 0
		header.OriginalHash = sha256.Sum256(startBytes) // Optional hash
		
		if _, err := outFile.Write(header.Serialize()); err != nil { return nil, err }
		
		hasher := sha256.New()
		
		if header.IsEncrypted {
			pw := &progressWriter{w: outFile, onProgress: opts.OnProgress}
			if err := crypto.EncryptStream(derivedKey, io.TeeReader(inFile, hasher), pw); err != nil {
				return nil, fmt.Errorf("pack: encrypt passthrough stream: %w", err)
			}
		} else {
			pw := &progressWriter{w: outFile, onProgress: opts.OnProgress}
			if _, err := io.Copy(io.MultiWriter(pw, hasher), inFile); err != nil {
				return nil, fmt.Errorf("pack: copy passthrough: %w", err)
			}
		}
		
		// Update header hash
		copy(header.OriginalHash[:], hasher.Sum(nil))
		outFile.Seek(0, 0)
		outFile.Write(header.Serialize())
		
		packedInfo, _ := outFile.Stat()
		packedSize := uint64(packedInfo.Size())
		duration := time.Since(start)
		metrics.RecordPack(originalSize, packedSize, duration)
		
		return &Metrics{
			OriginalSize: originalSize,
			PackedSize:   packedSize,
			Duration:     duration,
			HitRate:      100,
			Entropy:      eScore,
		}, nil
	}

	if _, err := outFile.Write(header.Serialize()); err != nil {
		return nil, err
	}

	numBlocks := header.NumBlocks()
	blockTableSpace := make([]byte, numBlocks*4)
	if _, err := outFile.Write(blockTableSpace); err != nil {
		return nil, err
	}

	chunkTableSize := numEstimatedChunks * format.GetEntrySize(header.Version)
	if header.IsEncrypted {
		chunkTableSize += 28 // AES-GCM overhead
	}
	chunkTableSpace := make([]byte, chunkTableSize)
	if _, err := outFile.Write(chunkTableSpace); err != nil {
		return nil, err
	}

	// Remember the offset where the Delta Pool starts, so we can
	// truncate and rewrite if the estimated sizes were wrong.
	headerBytes := header.Serialize()
	deltaPoolStartOffset := int64(len(headerBytes)) + int64(len(blockTableSpace)) + int64(len(chunkTableSpace))

	// 4. Process Stream
	hasher := sha256.New()
	
	var searchers []*search.LSHSearcher
	var approxSearchers []*search.ApproxSearcher
	for _, cb := range cbs {
		searchers = append(searchers, search.NewLSHSearcher(cb))
		if opts.UseApprox {
			approxSearchers = append(approxSearchers, search.NewApproxSearcherWithEffort(cb, search.ApproxEffort(opts.ApproxEffort)))
		}
	}
	maxAvgDiff := opts.MaxAvgByteDiff
	if maxAvgDiff <= 0 {
		maxAvgDiff = 24.0
	}
	
	var fc chunker.Chunker
	if opts.UseACAC {
		fileType := semantic.DetectHeuristicExtension(startBytes)
		fc = semantic.NewContextualChunker(fileType, opts.ChunkSize*8) // allow longer max size for context chunker
	} else if opts.UseCDC {
		if len(cbs) > 0 {
			fc = chunker.NewBoundedFastCDCChunker(opts.ChunkSize)
		} else {
			fc = chunker.NewFastCDCChunker(opts.ChunkSize)
		}
	} else if opts.UseApprox {
		// Approximate numeric/N-D matching keeps fixed tile/chunk boundaries intact.
		fc = chunker.NewFixedChunker(opts.ChunkSize)
	} else if len(cbs) > 0 && opts.ChunkSize >= search.AlignedMinCodewordSize {
		fc = search.NewAlignedChunker(cbs[0])
	} else {
		fc = chunker.NewFixedChunker(opts.ChunkSize)
	}

	if opts.MultiPass && len(cbs) > 0 {
		searcher := searchers[0]
		freq := make(map[uint64]int)
		bufP1 := make([]byte, BlockSize)
		for {
			n, errRead := io.ReadFull(inFile, bufP1)
			if errRead == io.ErrUnexpectedEOF {
				errRead = nil
			}
			if n > 0 {
				chunks := fc.Split(bufP1[:n])
				for _, c := range chunks {
					match, err := searcher.FindBestMatch(c.Data)
					if err == nil {
						freq[match.CodebookID]++
					}
				}
			}
			if errRead == io.EOF || errRead != nil {
				break
			}
		}

		type idFreq struct {
			id    uint64
			count int
		}
		var s []idFreq
		for id, c := range freq {
			s = append(s, idFreq{id, c})
		}
		sort.Slice(s, func(i, j int) bool { return s[i].count > s[j].count })

		limit := 256 // Top-256 gives a very constrained vocabulary for strong Delta Compression
		if len(s) < limit {
			limit = len(s)
		}

		var allowed []uint64
		for i := 0; i < limit; i++ {
			allowed = append(allowed, s[i].id)
		}

		for _, s := range searchers {
			s.Restrict(allowed)
		}
		inFile.Seek(0, 0)
		opts.OnProgress(0) // Reset Progress Bar after quick pass
	}

	var finalEntries []format.ChunkEntry
	var blockTable []uint32
	var blockHashes [][]byte

	currentOffset := uint64(0)
	buf := make([]byte, BlockSize)

	var hitCount int
	var literalCount int
	var totalSimilarity float64
	var totalChunks int

	literalFreq := make(map[uint64]int) // Telemetria Metamórfica O(1)

	for {
		// Use io.ReadFull to guarantee complete 16MB block reads.
		// Regular Read() can return partial reads, causing block boundary
		// misalignment that corrupts the delta pool on decompression.
		n, errRead := io.ReadFull(inFile, buf)
		if errRead == io.ErrUnexpectedEOF {
			errRead = nil // Partial read is OK for the last block
		}
		if n > 0 {
			blockData := buf[:n]
			hasher.Write(blockData)
			opts.OnProgress(n)

			chunks := fc.Split(blockData)
			numChunks := len(chunks)

			type processedChunk struct {
				entry format.ChunkEntry
				res   []byte
				sim   float64
				err   error
			}
			results := make([]processedChunk, numChunks)
			jobs := make(chan int, numChunks)
			var wg sync.WaitGroup

			for w := 0; w < opts.Concurrency; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := range jobs {
						chunk := chunks[i]

						if len(searchers) == 0 {
							results[i] = processedChunk{
								res: chunk.Data,
								entry: format.ChunkEntry{
									CodebookID:    format.LiteralCodebookID,
									CodebookIndex: format.LiteralCodebookIndex,
									DeltaSize:     uint32(len(chunk.Data)),
									OriginalSize:  uint32(chunk.Size),
								},
							}
							continue
						}

						// The receiver already has this chunk: only its ID travels.
						exactFound := false
						for cbIdx, searcher := range searchers {
							if id, ok := searcher.FindExact(chunk.Data); ok {
								results[i] = processedChunk{
									res: []byte{},
									sim: 1.0,
									entry: format.ChunkEntry{
										CodebookID:    id,
										CodebookIndex: uint8(cbIdx),
										OriginalSize:  uint32(chunk.Size),
									},
								}
								exactFound = true
								break
							}
						}
						if exactFound {
							continue
						}

						// Approximate search (Multi-Index SimHash + IVF) + lossless arithmetic delta (SubArith).
						if opts.UseApprox && len(approxSearchers) > 0 {
							var bestApprox search.ApproxMatch
							bestApproxFound := false
							var bestApproxCb uint8
							for cbIdx, as := range approxSearchers {
								if m, ok := as.FindNearestL1(chunk.Data, maxAvgDiff); ok {
									if !bestApproxFound || m.L1Distance < bestApprox.L1Distance {
										bestApprox = m
										bestApproxFound = true
										bestApproxCb = uint8(cbIdx)
									}
								}
							}
							if bestApproxFound {
								var residual []byte
								codeID := bestApprox.CodebookID
								if opts.Mode != "edge" && bestApprox.L1Distance > 0 {
									residual = delta.SubArith(chunk.Data, bestApprox.Pattern)
									codeID = bestApprox.CodebookID | format.FlagIsArith
								}
								if opts.UseConvergentEncryption && opts.GlobalSecret != "" {
									encryptedRes, errCrypto := crypto.ConvergentEncrypt([]byte(opts.GlobalSecret), residual)
									if errCrypto != nil {
										results[i] = processedChunk{err: errCrypto}
										return
									}
									residual = encryptedRes
								}
								sim := 1.0 - (bestApprox.AvgByteDiff / 255.0)
								if sim < 0 {
									sim = 0
								}
								results[i] = processedChunk{
									res: residual,
									sim: sim,
									entry: format.ChunkEntry{
										CodebookID:    codeID,
										CodebookIndex: bestApproxCb,
										DeltaSize:     uint32(len(residual)),
										OriginalSize:  uint32(chunk.Size),
									},
								}
								continue
							}
							// No close numeric neighbor: store as literal compressed with BrainDict.
							results[i] = processedChunk{
								res: chunk.Data,
								sim: 0.0,
								entry: format.ChunkEntry{
									CodebookID:    format.LiteralCodebookID,
									CodebookIndex: format.LiteralCodebookIndex,
									DeltaSize:     uint32(len(chunk.Data)),
									OriginalSize:  uint32(chunk.Size),
								},
							}
							continue
						}

						// EXPERT ROUTING: Entropy-based Passthrough
						chunkEntropy := entropy.Shannon(chunk.Data)
						if chunkEntropy <= 3.00 {
							// V26 Fractal Lab: Polinomial Routing O(1)
							if match, seed := fractal.FindPolynomial(chunk.Data); match {
								results[i] = processedChunk{
									res: []byte{}, // No delta needed!
									sim: 1.0,
									entry: format.ChunkEntry{
										CodebookID:    uint64(seed),
										CodebookIndex: format.FractalCodebookIndex,
										DeltaSize:     0,
										OriginalSize:  uint32(chunk.Size),
									},
								}
								continue
							}
						}

						if opts.Mode != "edge" && (literalIfNotExact || chunkEntropy > 7.8 || entropy.DetectHeuristicBypass(chunkEntropy, chunk.Data)) {
							// Passthrough High-Entropy Chunk (Treat as Literal immediately)
							results[i] = processedChunk{
								res: chunk.Data,
								sim: 0.0, // Irrelevant for literals
								entry: format.ChunkEntry{
									CodebookID:    format.LiteralCodebookID,
									CodebookIndex: format.LiteralCodebookIndex,
									DeltaSize:     uint32(len(chunk.Data)),
									OriginalSize:  uint32(chunk.Size),
								},
							}
							continue
						}

						var bestRes []byte
						var bestSim float64 = -1.0
						var bestCodeID uint64
						var bestCbIdx uint8 = 0
						var bestErr error

						for cbIdx, searcher := range searchers {
							match, err := searcher.FindBestMatch(chunk.Data)
							if err != nil {
								// error searching this codebook, try others
								bestErr = err
								continue
							}

							chunkBits := len(chunk.Data) * 8
							sim := match.Similarity(chunkBits)
							if sim > bestSim {
								bestSim = sim
								bestCbIdx = uint8(cbIdx)
								
								// Usable pattern trunc
								usablePattern := match.Pattern
								if len(usablePattern) > len(chunk.Data) {
									usablePattern = usablePattern[:len(chunk.Data)]
								}

								bestCodeID = match.CodebookID
								dynamicPatchThreshold := 0.80
								if chunkEntropy > 6.0 {
									dynamicPatchThreshold = 0.95
								}
								
								if bytes.Equal(chunk.Data, usablePattern) {
									bestRes = []byte{}
								} else if sim < minNearMatchSimilarity && opts.Mode != "edge" {
									bestRes = chunk.Data
									bestCodeID = format.LiteralCodebookID
									bestCbIdx = format.LiteralCodebookIndex
								} else if sim >= dynamicPatchThreshold {
									patchStr := delta.Diff(chunk.Data, usablePattern)
									xorFallback := delta.XOR(chunk.Data, usablePattern)
									
									const maxPatchSize = 256
									if len(patchStr) < len(xorFallback) && len(patchStr) <= maxPatchSize {
										bestRes = patchStr
										bestCodeID = match.CodebookID | format.FlagIsPatch
									} else {
										bestRes = xorFallback
										bestCodeID = match.CodebookID
									}
								} else {
									bestRes = delta.XOR(chunk.Data, usablePattern)
								}

								// BIFURCAÇÃO DE SHANNON: No modo Edge, descartamos a diferença (Lossy)
								if opts.Mode == "edge" && bestCodeID != format.LiteralCodebookID {
									bestRes = []byte{}
									bestCodeID = match.CodebookID
								}
							}
							
							// Early Exit heuristic
							if bestSim >= 0.95 {
								break
							}
						}

						if bestSim == -1.0 && bestErr != nil {
							results[i] = processedChunk{err: bestErr}
							continue
						}

						// ZK Convergent Encryption (per-chunk rather than monolithic)
						residual := bestRes
						if opts.UseConvergentEncryption && opts.GlobalSecret != "" {
							encryptedRes, errCrypto := crypto.ConvergentEncrypt([]byte(opts.GlobalSecret), residual)
							if errCrypto != nil {
								results[i] = processedChunk{err: errCrypto}
								return
							}
							residual = encryptedRes
						}

						results[i] = processedChunk{
							res: residual,
							sim: bestSim,
							entry: format.ChunkEntry{
								CodebookID:    bestCodeID,
								CodebookIndex: bestCbIdx,
								DeltaSize:     uint32(len(residual)),
								OriginalSize:  uint32(chunk.Size),
							},
						}
					}
				}()
			}

			for i := 0; i < numChunks; i++ {
				jobs <- i
			}
			close(jobs)
			wg.Wait()

			// Gather the residuals for this Block
			var blockPlainDeltas []byte

			for i := 0; i < numChunks; i++ {
				res := results[i]
				if res.err != nil {
					return nil, res.err
				}

				res.entry.DeltaOffset = currentOffset
				finalEntries = append(finalEntries, res.entry)

				blockPlainDeltas = append(blockPlainDeltas, res.res...)
				currentOffset += uint64(len(res.res))

				totalChunks++
				totalSimilarity += res.sim

				if res.entry.CodebookID == format.LiteralCodebookID {
					literalCount++
					
					// V14 O(1) Termômetro: Marcar Dedo Criptográfico (FNV) do Literal falho
					h64 := fnv.New64a()
					h64.Write(res.res)
					literalFreq[h64.Sum64()]++

				} else if res.entry.DeltaSize == 0 {
					hitCount++
				} else if res.entry.DeltaSize > 0 {
					zeroes := 0
					for _, b := range res.res {
						if b == 0 {
							zeroes++
						}
					}
					if zeroes > (int(res.entry.DeltaSize) * 95 / 100) {
						hitCount++
					}
				}
			}

			// Compress this independent block
			compress := delta.CompressPoolDict
			if opts.MaxCompression {
				compress = delta.CompressPoolMax
			}
			compBlock, err := compress(blockPlainDeltas, brainDict)
			if err != nil {
				return nil, fmt.Errorf("pack: compress block: %w", err)
			}

			// Encrypt if required
			if header.IsEncrypted {
				compBlock, err = crypto.Encrypt(derivedKey, compBlock)
				if err != nil {
					return nil, fmt.Errorf("pack: encrypt block: %w", err)
				}
			}

			blockTable = append(blockTable, uint32(len(compBlock)))
			h := sha256.Sum256(compBlock)
			blockHashes = append(blockHashes, h[:])

			if _, err := outFile.Write(compBlock); err != nil {
				return nil, err
			}
		}

		if errRead == io.EOF {
			break
		}
		if errRead != nil {
			return nil, errRead
		}
	}

	// 4. Finalize — Update header with REAL chunk count (may differ from estimate)
	actualChunkCount := uint32(len(finalEntries))
	header.ChunkCount = actualChunkCount
	header.Version = format.Version7 // Default to V7 (Multi-Brain Routing)
	if opts.UseConvergentEncryption {
		header.IsConvergentEncrypted = true
	}

	// V14 Epigenetic Spawning: Build in-band Micro-Brain from frequent literals
	var mostFreqHash uint64
	var maxReps int
	for h, c := range literalFreq {
		if c > maxReps {
			maxReps = c
			mostFreqHash = h
		}
	}
	suggestMicroBrain := maxReps > 1000

	if opts.EmbedBrain {
		brain, err := os.ReadFile(codebookPath)
		if err != nil {
			return nil, fmt.Errorf("pack: read brain to embed: %w", err)
		}
		micro, err := delta.CompressPool(brain)
		if err != nil {
			return nil, fmt.Errorf("pack: compress embedded brain: %w", err)
		}
		if header.IsEncrypted {
			if micro, err = crypto.Encrypt(derivedKey, micro); err != nil {
				return nil, fmt.Errorf("pack: encrypt embedded brain: %w", err)
			}
		}
		if uint64(len(micro)) > uint64(format.MaxMicroDictSize) {
			return nil, fmt.Errorf("pack: embedded brain of %d bytes exceeds the format limit", len(micro))
		}
		header.Version = format.Version8
		header.MicroDictSize = uint32(len(micro))
		header.MicroDictionaryData = micro
	}

	if header.Version < format.Version8 && opts.UseConvergentEncryption {
		// Ensure Convergent Encryption at minimum uses V6
		if header.Version < format.Version6 {
			header.Version = format.Version6
		}
	}
	copy(header.OriginalHash[:], hasher.Sum(nil))

	if len(blockHashes) > 0 {
		mTree := merkle.BuildFromHashes(blockHashes)
		root := mTree.Root()
		copy(header.MerkleRoot[:], root[:])
	}

	header.CompressedTable = true
	tableData, err := format.EncodeCompressedTable(finalEntries, header.Version, derivedKey)
	if err != nil {
		return nil, fmt.Errorf("pack: encode chunk table: %w", err)
	}

	// Build actual block table bytes
	blockTableRaw := make([]byte, len(blockTable)*4)
	for i, size := range blockTable {
		binary.LittleEndian.PutUint32(blockTableRaw[i*4:], size)
	}

	// Calculate the actual metadata size
	actualHeaderSize := int64(len(header.Serialize()))
	actualBlockTableSize := int64(len(blockTableRaw))
	actualChunkTableSize := int64(len(tableData))
	actualMetadataSize := actualHeaderSize + actualBlockTableSize + actualChunkTableSize

	// If actual metadata size differs from what we reserved, we need to
	if actualMetadataSize != deltaPoolStartOffset {
		deltaPoolSize, _ := outFile.Seek(0, 2)
		deltaPoolSize -= deltaPoolStartOffset
		
		// Use Temp File to prevent MASSIVE MEMORY ALLOCATION which causes Delta Pool Overflow in 4K imagery.
		tempFile, err := os.CreateTemp("", "crom_delta_*")
		if err != nil { return nil, err }
		outFile.Seek(deltaPoolStartOffset, 0)
		io.Copy(tempFile, outFile)
		tempFile.Seek(0, 0)
		
		outFile.Truncate(actualMetadataSize + deltaPoolSize)
		outFile.Seek(0, 0)

		if _, err := outFile.Write(header.Serialize()); err != nil { return nil, err }
		if _, err := outFile.Write(blockTableRaw); err != nil { return nil, err }
		if _, err := outFile.Write(tableData); err != nil { return nil, err }
		
		io.Copy(outFile, tempFile)
		tempFile.Close()
		os.Remove(tempFile.Name())
	} else {
		// Metadata size matches estimate — just seek back and overwrite in place
		outFile.Seek(0, 0)
		if _, err := outFile.Write(header.Serialize()); err != nil {
			return nil, err
		}
		if _, err := outFile.Write(blockTableRaw); err != nil {
			return nil, err
		}
		if _, err := outFile.Write(tableData); err != nil {
			return nil, err
		}
	}

	packedInfo, _ := outFile.Stat()

	var avgSim float64
	if totalChunks > 0 {
		avgSim = totalSimilarity / float64(totalChunks)
	}

	packedSize := uint64(packedInfo.Size())
	duration := time.Since(start)

	// V16: Smart Passthrough — if the packed file is LARGER than the original,
	// the codebook was ineffective. Rewrite as passthrough to guarantee zero expansion.
	// Only for files larger than the header size (141B), since micro-files always expand.
	headerOverhead := uint64(format.HeaderSizeV8)
	if opts.Mode != "edge" && packedSize > originalSize && originalSize > headerOverhead {
		// Rewind and rewrite as passthrough
		outFile.Truncate(0)
		outFile.Seek(0, 0)

		header.ChunkCount = 0 // Mark as passthrough
		header.MicroDictSize = 0
		header.MicroDictionaryData = nil
		header.CompressedTable = false
		header.UsesBrainDict = false

		// Write placeholder header first
		if _, err := outFile.Write(header.Serialize()); err != nil {
			return nil, err
		}

		// Re-read input and compute hash simultaneously
		inFile.Seek(0, 0)
		ptHasher := sha256.New()
		if header.IsEncrypted {
			fullData, err := io.ReadAll(io.TeeReader(inFile, ptHasher))
			if err != nil {
				return nil, err
			}
			enc, err := crypto.Encrypt(derivedKey, fullData)
			if err != nil {
				return nil, err
			}
			if _, err := outFile.Write(enc); err != nil {
				return nil, err
			}
		} else if _, err := io.Copy(io.MultiWriter(outFile, ptHasher), inFile); err != nil {
			return nil, err
		}

		// Update header with correct hash
		copy(header.OriginalHash[:], ptHasher.Sum(nil))
		outFile.Seek(0, 0)
		outFile.Write(header.Serialize())

		ptInfo, _ := outFile.Stat()
		packedSize = uint64(ptInfo.Size())
		duration = time.Since(start)

		metrics.RecordPack(originalSize, packedSize, duration)
		return &Metrics{
			OriginalSize:  originalSize,
			PackedSize:    packedSize,
			Duration:      duration,
			HitRate:       100,
			AvgSimilarity: 0,
			TotalChunks:   0,
			Entropy:       eScore,
		}, nil
	}
	
	metrics.RecordPack(originalSize, packedSize, duration)

	return &Metrics{
		OriginalSize:  originalSize,
		PackedSize:    packedSize,
		Duration:      duration,
		HitRate:       (float64(hitCount) / float64(actualChunkCount)) * 100,
		LiteralChunks: literalCount,
		MostFrequentLiteral: mostFreqHash,
		LiteralRepetitions:  maxReps,
		SuggestedMicroBrain: suggestMicroBrain,
		TotalChunks:   totalChunks,
		AvgSimilarity: avgSim,
		Entropy:       eScore,
	}, nil
}
