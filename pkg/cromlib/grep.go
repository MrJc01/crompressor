package cromlib

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/MrJc01/crompressor/internal/codebook"
	"github.com/MrJc01/crompressor/internal/crypto"
	"github.com/MrJc01/crompressor/internal/delta"
	"github.com/MrJc01/crompressor/internal/fractal"
	"github.com/MrJc01/crompressor/internal/remote"
	"github.com/MrJc01/crompressor/pkg/format"
)

// GrepOptions configures full search inside a .crom file.
type GrepOptions struct {
	EncryptionKey string
	KDF           string
	MaxDisplay    int // Max matches to print snippets for (default 20)
	Quiet         bool
}

// GrepMatch describes a single occurrence of the target query inside a .crom file.
type GrepMatch struct {
	Offset  uint64 // Exact byte offset in the original uncompressed stream
	Snippet string // Context around the match
}

// Grep scans a .crom file for target across codebook references, literals, and
// chunk/block boundaries, printing results to stdout.
func Grep(target string, inputPath string, codebookPath string) error {
	_, err := GrepWithOptions(target, inputPath, codebookPath, GrepOptions{MaxDisplay: 20})
	return err
}

// GrepWithOptions performs a complete streaming search over a .crom file (codebook
// chunks, literal chunks, passthrough files, encrypted files, and matches split across
// chunk/block boundaries) in O(block) memory and returns every match offset.
func GrepWithOptions(target string, inputPath string, codebookPath string, opts GrepOptions) ([]GrepMatch, error) {
	start := time.Now()
	if target == "" {
		return nil, fmt.Errorf("grep: target query cannot be empty")
	}
	if opts.MaxDisplay <= 0 {
		opts.MaxDisplay = 20
	}

	var cb *codebook.Reader
	var brainHashPtr *[32]byte
	if codebookPath != "" {
		var err error
		cb, err = codebook.Open(codebookPath)
		if err != nil {
			return nil, fmt.Errorf("grep: falha ao abrir codebook: %w", err)
		}
		defer cb.Close()
		bh := cb.BuildHash()
		brainHashPtr = &bh
	}

	var r io.Reader
	var closer io.Closer
	isCloud := len(inputPath) > 7 && (inputPath[:7] == "http://" || inputPath[:8] == "https://")
	if isCloud {
		cr, err := remote.NewCloudReader(inputPath)
		if err != nil {
			return nil, fmt.Errorf("grep remote: %w", err)
		}
		r = cr
		closer = io.NopCloser(nil)
	} else {
		f, err := os.Open(inputPath)
		if err != nil {
			return nil, err
		}
		r = f
		closer = f
	}
	defer closer.Close()

	reader := format.NewReader(r)
	header, blockTable, entries, rStream, err := reader.ReadStreamWithKDF(opts.EncryptionKey, opts.KDF, brainHashPtr)
	if err != nil {
		return nil, fmt.Errorf("grep: parse format: %w", err)
	}

	// Open embedded brain if present and no external codebook was provided.
	if cb == nil && header.MicroDictSize > 0 {
		cb, err = codebook.OpenForFile(header.MicroDictSize, header.MicroDictionaryData, header.IsEncrypted, header.Salt[:], codebookPath, opts.EncryptionKey)
		if err != nil {
			return nil, fmt.Errorf("grep: open embedded codebook: %w", err)
		}
		defer cb.Close()
	}

	var derivedKey []byte
	if header.IsEncrypted {
		var secret []byte
		if header.BrainEncrypted {
			if brainHashPtr == nil {
				return nil, fmt.Errorf("grep: file is brain-encrypted; provide --codebook")
			}
			secret = crypto.CombineBrainSecret(*brainHashPtr, opts.EncryptionKey)
		} else {
			secret = []byte(opts.EncryptionKey)
		}
		derivedKey, err = crypto.DeriveKeyForMode(secret, header.Salt[:], header.KDFMode, opts.KDF)
		if err != nil {
			return nil, fmt.Errorf("grep: derive key: %w", err)
		}
	}

	targetBytes := []byte(target)
	overlapLen := len(targetBytes) - 1
	var tail []byte
	var streamPos uint64
	var matches []GrepMatch

	// scanChunk scans data seamlessly across chunk/block boundaries using a tail overlap.
	scanChunk := func(data []byte) {
		if len(data) == 0 {
			return
		}
		var window []byte
		windowStart := streamPos
		if len(tail) > 0 {
			window = make([]byte, len(tail)+len(data))
			copy(window, tail)
			copy(window[len(tail):], data)
			windowStart = streamPos - uint64(len(tail))
		} else {
			window = data
		}

		searchFrom := 0
		for searchFrom <= len(window)-len(targetBytes) {
			idx := bytes.Index(window[searchFrom:], targetBytes)
			if idx < 0 {
				break
			}
			pos := searchFrom + idx
			absOffset := windowStart + uint64(pos)

			// Avoid duplicating a match that started completely inside the previous tail.
			if len(tail) == 0 || pos+len(targetBytes) > len(tail) {
				snipStart := pos - 24
				if snipStart < 0 {
					snipStart = 0
				}
				snipEnd := pos + len(targetBytes) + 24
				if snipEnd > len(window) {
					snipEnd = len(window)
				}
				snip := bytes.ReplaceAll(window[snipStart:snipEnd], []byte("\n"), []byte(" "))
				snip = bytes.ReplaceAll(snip, []byte("\r"), []byte(" "))
				m := GrepMatch{
					Offset:  absOffset,
					Snippet: string(snip),
				}
				matches = append(matches, m)
				if !opts.Quiet {
					if len(matches) <= opts.MaxDisplay {
						fmt.Printf("  -> [Match #%d] Offset %d | ...%s...\n", len(matches), m.Offset, m.Snippet)
					} else if len(matches) == opts.MaxDisplay+1 {
						fmt.Printf("  ... (exibição limitada aos primeiros %d resultados)\n", opts.MaxDisplay)
					}
				}
			}
			searchFrom = pos + 1
		}

		streamPos += uint64(len(data))
		if overlapLen > 0 {
			if len(window) >= overlapLen {
				tail = append(tail[:0], window[len(window)-overlapLen:]...)
			} else {
				tail = append(tail[:0], window...)
			}
		}
	}

	// Case 1: Passthrough file
	if header.IsPassthrough || header.ChunkCount == 0 {
		var src io.Reader = rStream
		if header.IsEncrypted {
			pr, pw := io.Pipe()
			go func() {
				pw.CloseWithError(crypto.DecryptStream(derivedKey, rStream, pw))
			}()
			src = pr
		}
		buf := make([]byte, 256*1024)
		for {
			n, readErr := src.Read(buf)
			if n > 0 {
				scanChunk(buf[:n])
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				return nil, fmt.Errorf("grep: read passthrough: %w", readErr)
			}
		}
	} else {
		// Case 2: Chunked V2+ stream
		var brainDict []byte
		if header.UsesBrainDict && cb != nil {
			brainDict = cb.Dictionary()
		}
		blockStarts := format.BlockStarts(entries)
		if len(blockStarts) != len(blockTable) {
			return nil, fmt.Errorf("grep: chunk table describes %d blocks, block table has %d", len(blockStarts), len(blockTable))
		}

		for bIdx, compSize := range blockTable {
			first, end := format.BlockRange(blockStarts, bIdx, len(entries))

			var pool []byte
			if compSize > 0 {
				compBlock := make([]byte, compSize)
				if _, err := io.ReadFull(rStream, compBlock); err != nil {
					return nil, fmt.Errorf("grep: read block %d: %w", bIdx, err)
				}
				if header.IsEncrypted {
					dec, err := crypto.Decrypt(derivedKey, compBlock)
					if err != nil {
						return nil, fmt.Errorf("grep: decrypt block %d: %w", bIdx, err)
					}
					compBlock = dec
				}
				pool, err = delta.DecompressPoolDict(compBlock, brainDict)
				if err != nil {
					return nil, fmt.Errorf("grep: decompress block %d: %w", bIdx, err)
				}
			}

			blockStartOffset := entries[first].DeltaOffset
			for i := first; i < end; i++ {
				e := entries[i]
				var chunk []byte
				if e.CodebookID == format.LiteralCodebookID || e.CodebookIndex == format.LiteralCodebookIndex {
					loc := e.DeltaOffset - blockStartOffset
					endLoc := loc + uint64(e.DeltaSize)
					if endLoc <= uint64(len(pool)) {
						chunk = pool[loc:endLoc]
					}
				} else if e.CodebookIndex == format.FractalCodebookIndex {
					chunk = fractal.GeneratePolynomial(int64(e.CodebookID), int(e.OriginalSize))
				} else {
					if cb == nil {
						return nil, fmt.Errorf("grep: chunk %d references codebook ID %d but no codebook was provided", i, e.CodebookID)
					}
					isPatch := (e.CodebookID & format.FlagIsPatch) != 0
					isArith := (e.CodebookID & format.FlagIsArith) != 0
					cleanID := e.CodebookID & 0x0FFFFFFFFFFFFFFF
					pattern, err := cb.Lookup(cleanID)
					if err != nil {
						return nil, fmt.Errorf("grep: codebook lookup %d: %w", cleanID, err)
					}
					usable := pattern
					if uint32(len(usable)) > e.OriginalSize {
						usable = usable[:e.OriginalSize]
					}
					if e.DeltaSize == 0 {
						chunk = usable
					} else {
						loc := e.DeltaOffset - blockStartOffset
						endLoc := loc + uint64(e.DeltaSize)
						if endLoc > uint64(len(pool)) {
							return nil, fmt.Errorf("grep: delta out of bounds in block %d", bIdx)
						}
						res := pool[loc:endLoc]
						if isPatch {
							chunk, err = delta.ApplyPatch(usable, res)
							if err != nil {
								return nil, fmt.Errorf("grep: apply patch chunk %d: %w", i, err)
							}
						} else if isArith {
							if uint32(len(res)) > e.OriginalSize {
								res = res[:e.OriginalSize]
							}
							chunk = delta.ApplyArith(usable, res)
						} else {
							if uint32(len(res)) > e.OriginalSize {
								res = res[:e.OriginalSize]
							}
							chunk = delta.Apply(usable, res)
						}
					}
				}
				if uint32(len(chunk)) > e.OriginalSize {
					chunk = chunk[:e.OriginalSize]
				}
				scanChunk(chunk)
			}
		}
	}

	if !opts.Quiet {
		fmt.Printf("\n✔ Grep completo concluído em %v.\n", time.Since(start))
		fmt.Printf("  Ocorrências encontradas: %d (inclui cérebro, literais e fronteiras entre blocos)\n", len(matches))
	}
	return matches, nil
}
