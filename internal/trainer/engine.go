package trainer

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/MrJc01/crompressor/internal/chunker"
	"github.com/MrJc01/crompressor/internal/codebook"
	"github.com/MrJc01/crompressor/internal/search"
)

// TrainOptions configures the training process.
type TrainOptions struct {
	InputDir     string
	OutputPath   string
	MaxCodewords int // Number of codewords in the final codebook
	MaxPerBucket int // Max codewords per LSH bucket (diversity control)
	Concurrency  int
	ChunkSize    int // Size of chunks used for pattern extraction
	OnProgress   func(bytesProcessed int)
	DataAugmentation bool // Applies bit shifts before elite selection to combat overfitting
	UseBPE           bool // Uses Byte-Pair Encoding abstraction instead of raw frequencies
	UseCDC           bool // Uses bounded FastCDC Content-Defined Chunking (aligned with pack --cdc)

	// UpdatePath: path to an existing .cromdb to update incrementally.
	// By default, existing patterns are seeded with a high initial count and
	// rebalanced into a new generation. Set AppendOnly to preserve existing
	// IDs 0..N-1 in place so older .crom files remain valid.
	UpdatePath string
	AppendOnly bool

	// BasePath: path to a base .cromdb for transfer learning.
	// Base patterns are used as initial elite seeds. New patterns from
	// InputDir replace the least-frequent base patterns.
	BasePath string
}

// TrainResult contains metrics from the training run.
type TrainResult struct {
	TotalBytes      uint64
	TotalFiles      int
	UniquePatterns  int
	SelectedElite   int
	Duration        time.Duration
	MergedPatterns  int  // Patterns carried over from --update or --base
	ReplacedSlots   int  // Patterns replaced by new data during merge
}

// DefaultTrainOptions returns sensible defaults.
func DefaultTrainOptions() TrainOptions {
	return TrainOptions{
		MaxCodewords: 8192,
		MaxPerBucket: 64,
		Concurrency:  4,
		ChunkSize:    chunker.DefaultChunkSize,
		OnProgress:   func(n int) {},
	}
}

// Train crawls a directory, extracts pattern frequencies, selects the elite
// patterns, and writes a .cromdb codebook file.
func Train(opts TrainOptions) (*TrainResult, error) {
	start := time.Now()

	if opts.InputDir == "" || opts.OutputPath == "" {
		return nil, fmt.Errorf("trainer: InputDir and OutputPath are required")
	}
	if opts.MaxCodewords <= 0 {
		opts.MaxCodewords = 8192
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = 4
	}
	if opts.UpdatePath != "" {
		// Preserve CDC mode and slot size when updating an existing CDC codebook.
		if existingCB, errOpen := codebook.Open(opts.UpdatePath); errOpen == nil {
			if existingCB.IsCDC() {
				opts.UseCDC = true
			}
			if opts.ChunkSize <= 0 {
				opts.ChunkSize = int(existingCB.CodewordSize())
			}
			existingCB.Close()
		}
	}
	if opts.ChunkSize <= 0 {
		opts.ChunkSize = chunker.DefaultChunkSize
	}

	// Large codewords are matched whole, by hash: limiting buckets would only discard them.
	if opts.ChunkSize >= search.AlignedMinCodewordSize {
		opts.MaxPerBucket = 0
	}

	// Phase 1: Discover all files
	var files []string
	err := filepath.WalkDir(opts.InputDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // Skip unreadable
		}
		if !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("trainer: walk directory: %w", err)
	}

	if len(files) == 0 {
		return nil, fmt.Errorf("trainer: no files found in %s", opts.InputDir)
	}

	// Phase 2: Concurrent chunking and frequency counting
	ft := NewFrequencyTable()
	var fc chunker.Chunker
	if opts.UseCDC {
		fc = chunker.NewBoundedFastCDCChunker(opts.ChunkSize)
	} else {
		fc = chunker.NewFixedChunker(opts.ChunkSize)
	}

	type trainFile struct {
		path string
		base uint64 // Files keep their order: each one gets its own range of positions
	}
	fileChan := make(chan trainFile, len(files))
	for i, f := range files {
		fileChan <- trainFile{f, uint64(i) << 44}
	}
	close(fileChan)

	var totalBytes uint64
	var mu sync.Mutex
	var wg sync.WaitGroup

	// BPE Memory Sandbox
	var bpeCorpus []byte
	var bpeLimit = 50 * 1024 * 1024 // Limit BPE memory representation to 50MB to prevent CPU hang

	for w := 0; w < opts.Concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 16*1024*1024) // 16MB read buffer

			for tf := range fileChan {
				pos := tf.base
				f, err := os.Open(tf.path)
				if err != nil {
					continue
				}

				for {
					// Full reads keep chunk boundaries identical on the second pass.
					n, errRead := io.ReadFull(f, buf)
					if errRead == io.ErrUnexpectedEOF {
						errRead = io.EOF
					}
					if n > 0 {
						if opts.UseBPE {
							mu.Lock()
							if len(bpeCorpus) < bpeLimit {
								add := n
								if len(bpeCorpus)+add > bpeLimit {
									add = bpeLimit - len(bpeCorpus)
								}
								bpeCorpus = append(bpeCorpus, buf[:add]...)
							}
							totalBytes += uint64(n)
							mu.Unlock()
						} else {
							chunks := fc.Split(buf[:n])
							for _, c := range chunks {
								if opts.UseCDC {
									if len(c.Data) == 0 || len(c.Data) > opts.ChunkSize {
										continue
									}
								} else if len(c.Data) != opts.ChunkSize {
									continue
								}
								if opts.DataAugmentation {
									ft.Record(c.Data) // Augmentation needs the bytes
								} else {
									ft.RecordAt(c.Data, pos+c.Offset)
								}
							}
							mu.Lock()
							totalBytes += uint64(n)
							mu.Unlock()
						}
						pos += uint64(n)
						opts.OnProgress(n)
					}
					if errRead == io.EOF {
						break
					}
					if errRead != nil {
						break
					}
				}
				f.Close()
			}
		}()
	}
	wg.Wait()

	// elite picks the patterns and, on a second pass, reads the bytes of the chosen ones.
	elite := func() ([][]byte, error) {
		picked := selectPicked(ft, opts.MaxCodewords, opts.MaxPerBucket)
		if err := readPickedData(picked, files, fc); err != nil {
			return nil, err
		}
		out := make([][]byte, len(picked))
		for i, entry := range picked {
			out[i] = entry.Data
		}
		return out, nil
	}

	var selected [][]byte
	var uniquePatterns int
	var mergedPatterns, replacedSlots int

	if opts.UseBPE {
		// --- BPE TRAINING PHASE ---
		bpe := NewBPEBuilder(opts.MaxCodewords, opts.ChunkSize)
		vocab := bpe.Train(bpeCorpus)
		
		uniquePatterns = len(vocab)
		selected = make([][]byte, 0, len(vocab))
		for id := uint32(0); id < uint32(len(vocab)); id++ {
			if word, ok := vocab[id]; ok {
				// Pad with zeros to fit LSH constraints
				padded := make([]byte, opts.ChunkSize)
				copy(padded, word)
				selected = append(selected, padded)
			}
		}
	} else {
		uniquePatterns = ft.Len()

		// Phase 2.5: Data Augmentation (Sprint 5.3)
		if opts.DataAugmentation {
			// Augment top 50% of the target words
			AugmentPatterns(ft, opts.MaxCodewords/2)
		}

		// Phase 3: Merge logic
		if opts.UpdatePath != "" {
			// --- INCREMENTAL UPDATE ---
			existingPatterns, err := codebook.ReadPatterns(opts.UpdatePath)
			if err != nil {
				return nil, fmt.Errorf("trainer: load update codebook: %w", err)
			}

			if opts.AppendOnly {
				// Append-only mode: keep existing patterns at their exact IDs 0..N-1
				// so previously packed .crom files remain 100% compatible.
				seen := make(map[uint64]bool, len(existingPatterns))
				selected = make([][]byte, 0, max(len(existingPatterns), opts.MaxCodewords))
				for _, p := range existingPatterns {
					validLen := len(p) == opts.ChunkSize
					if opts.UseCDC {
						validLen = len(p) > 0 && len(p) <= opts.ChunkSize
					}
					if validLen {
						selected = append(selected, p)
						seen[hashPattern(p)] = true
						mergedPatterns++
					}
				}
				newElite, err := elite()
				if err != nil {
					return nil, err
				}
				for _, p := range newElite {
					if len(selected) >= opts.MaxCodewords && opts.MaxCodewords > len(existingPatterns) {
						break
					}
					if opts.MaxCodewords <= len(existingPatterns) {
						break
					}
					h := hashPattern(p)
					if !seen[h] {
						seen[h] = true
						selected = append(selected, p)
					}
				}
				replacedSlots = 0
			} else {
				for _, p := range existingPatterns {
					validLen := len(p) == opts.ChunkSize
					if opts.UseCDC {
						validLen = len(p) > 0 && len(p) <= opts.ChunkSize
					}
					if validLen {
						ft.RecordWithCount(p, 100)
						mergedPatterns++
					}
				}

				// Now select the best of old + new combined
				if selected, err = elite(); err != nil {
					return nil, err
				}
				replacedSlots = mergedPatterns - countOverlap(existingPatterns, selected)
			}

		} else if opts.BasePath != "" {
			// --- TRANSFER LEARNING ---
			basePatterns, err := codebook.ReadPatterns(opts.BasePath)
			if err != nil {
				return nil, fmt.Errorf("trainer: load base codebook: %w", err)
			}

			mergedPatterns = len(basePatterns)

			// Select new elite from fresh data only
			newElite, err := elite()
			if err != nil {
				return nil, err
			}

			// Merge: base patterns fill the codebook first, then the best new patterns replace the weakest base slots.
			selected = mergeBaseWithNew(basePatterns, newElite, opts.MaxCodewords)
			replacedSlots = len(selected) - countPresent(basePatterns, selected)

		} else {
			// --- STANDARD TRAINING ---
			if selected, err = elite(); err != nil {
				return nil, err
			}
		}
	}

	// Phase 4: Write codebook
	if err := WriteCodebookWithOptions(opts.OutputPath, selected, opts.ChunkSize, opts.AppendOnly, opts.UseCDC); err != nil {
		return nil, err
	}

	return &TrainResult{
		TotalBytes:     totalBytes,
		TotalFiles:     len(files),
		UniquePatterns: uniquePatterns,
		SelectedElite:  len(selected),
		MergedPatterns: mergedPatterns,
		ReplacedSlots:  replacedSlots,
		Duration:       time.Since(start),
	}, nil
}

// countOverlap counts how many patterns from 'original' are still present in 'selected'.
func countOverlap(original [][]byte, selected [][]byte) int {
	set := make(map[uint64]bool, len(selected))
	for _, p := range selected {
		set[hashPattern(p)] = true
	}
	count := 0
	for _, p := range original {
		if set[hashPattern(p)] {
			count++
		}
	}
	return count
}

// countPresent counts how many base patterns survived into the final selection.
func countPresent(base [][]byte, selected [][]byte) int {
	return countOverlap(base, selected)
}

// mergeBaseWithNew combines base patterns with new patterns.
// Base patterns get priority; new patterns fill remaining slots.
// If there are more new candidates than remaining slots, only the best survive.
func mergeBaseWithNew(base, newPatterns [][]byte, maxCodewords int) [][]byte {
	// Deduplicate: build a set of base hashes
	baseSet := make(map[uint64]bool, len(base))
	for _, p := range base {
		baseSet[hashPattern(p)] = true
	}

	// Start with all base patterns (up to maxCodewords)
	result := make([][]byte, 0, maxCodewords)
	for i, p := range base {
		if i >= maxCodewords {
			break
		}
		result = append(result, p)
	}

	// Fill remaining slots with new patterns not in base
	for _, p := range newPatterns {
		if len(result) >= maxCodewords {
			break
		}
		if !baseSet[hashPattern(p)] {
			result = append(result, p)
		}
	}

	return result
}

// hashPattern returns a quick hash of a pattern for set operations.
func hashPattern(data []byte) uint64 {
	// Simple FNV-1a style hash for dedup
	var h uint64 = 14695981039346656037
	for _, b := range data {
		h ^= uint64(b)
		h *= 1099511628211
	}
	return h
}

// readPickedData fills in the bytes of the chosen entries by reading the corpus again.
func readPickedData(picked []*PatternEntry, files []string, fc chunker.Chunker) error {
	missing := make(map[uint64]*PatternEntry)
	for _, entry := range picked {
		if entry.Data == nil {
			missing[entry.Hash] = entry
		}
	}
	buf := make([]byte, 16*1024*1024)
	for _, path := range files {
		if len(missing) == 0 {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		for len(missing) > 0 {
			n, errRead := io.ReadFull(f, buf)
			for _, c := range fc.Split(buf[:n]) {
				if entry, ok := missing[c.Hash]; ok {
					entry.Data = append([]byte(nil), c.Data...)
					delete(missing, c.Hash)
				}
			}
			if errRead != nil {
				break
			}
		}
		f.Close()
	}
	if len(missing) > 0 {
		return fmt.Errorf("trainer: %d patterns disappeared from the corpus during training", len(missing))
	}
	return nil
}
