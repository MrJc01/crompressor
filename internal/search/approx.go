package search

import (
	"math"
	"math/bits"
	"sort"

	"github.com/MrJc01/crompressor/internal/codebook"
	"github.com/MrJc01/crompressor/internal/delta"
)

const sketchDim = 64

// simHashPlanes holds 64 deterministic Rademacher hyperplanes (+1 / -1) in R^64.
var simHashPlanes [64][sketchDim]float32

func init() {
	// Deterministic splitmix64 PRNG so SimHash signatures are reproducible across runs.
	var state uint64 = 0x9E3779B97F4A7C15
	nextBit := func() float32 {
		state += 0x9E3779B97F4A7C15
		z := state
		z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
		z = (z ^ (z >> 27)) * 0x94D049BB133111EB
		z = z ^ (z >> 31)
		if z&1 == 0 {
			return -1.0
		}
		return 1.0
	}
	for b := 0; b < 64; b++ {
		for d := 0; d < sketchDim; d++ {
			simHashPlanes[b][d] = nextBit()
		}
	}
}

// Sketch64 reduces any byte slice into a fixed 64-D mean-pooled profile.
// Unlike prefix-byte hashing, small numeric shifts (e.g. pixel 127 -> 128 or
// sensor/camera noise on byte 0) barely move the sketch.
func Sketch64(data []byte) [sketchDim]float32 {
	var sk [sketchDim]float32
	n := len(data)
	if n == 0 {
		return sk
	}
	if n < sketchDim {
		for i := 0; i < sketchDim; i++ {
			sk[i] = float32(data[i%n])
		}
		return sk
	}
	for b := 0; b < sketchDim; b++ {
		start := (b * n) / sketchDim
		end := ((b + 1) * n) / sketchDim
		if end <= start {
			end = start + 1
		}
		var sum uint32
		for i := start; i < end; i++ {
			sum += uint32(data[i])
		}
		sk[b] = float32(sum) / float32(end-start)
	}
	return sk
}

// SimHash64 projects a 64-D sketch (mean-centered) into a 64-bit locality-sensitive
// signature. Similar patterns produce hashes with small Hamming distance.
func SimHash64(sk [sketchDim]float32) uint64 {
	var mean float32
	for i := 0; i < sketchDim; i++ {
		mean += sk[i]
	}
	mean /= sketchDim

	var centered [sketchDim]float32
	for i := 0; i < sketchDim; i++ {
		centered[i] = sk[i] - mean
	}

	var hash uint64
	for b := 0; b < 64; b++ {
		var dot float32
		plane := &simHashPlanes[b]
		for d := 0; d < sketchDim; d++ {
			dot += centered[d] * plane[d]
		}
		if dot >= 0 {
			hash |= 1 << uint(b)
		}
	}
	return hash
}

type miEntry struct {
	hash uint64
	id   uint64
}

// MultiIndex implements 4x16-bit Multi-Index Hashing (ported from crompressor-semantico).
// By the Pigeonhole Principle, any two 64-bit hashes within Hamming distance <= 3
// share at least one identical 16-bit segment, guaranteeing 100% recall in O(1) lookup.
type MultiIndex struct {
	tables [4]map[uint16][]miEntry
}

// NewMultiIndex creates an empty 4x16 Multi-Index table.
func NewMultiIndex() *MultiIndex {
	mi := &MultiIndex{}
	for i := 0; i < 4; i++ {
		mi.tables[i] = make(map[uint16][]miEntry)
	}
	return mi
}

func splitSegments(h uint64) [4]uint16 {
	return [4]uint16{
		uint16(h >> 48),
		uint16((h >> 32) & 0xFFFF),
		uint16((h >> 16) & 0xFFFF),
		uint16(h & 0xFFFF),
	}
}

// Insert registers a (hash, id) pair across all 4 segment tables.
func (mi *MultiIndex) Insert(hash, id uint64) {
	segs := splitSegments(hash)
	entry := miEntry{hash: hash, id: id}
	for i := 0; i < 4; i++ {
		mi.tables[i][segs[i]] = append(mi.tables[i][segs[i]], entry)
	}
}

// Query returns unique IDs whose stored 64-bit hash is within maxHamming bits of target.
func (mi *MultiIndex) Query(target uint64, maxHamming int) []uint64 {
	segs := splitSegments(target)
	var out []uint64
	seen := make(map[uint64]struct{}, 16)
	for i := 0; i < 4; i++ {
		for _, e := range mi.tables[i][segs[i]] {
			if _, ok := seen[e.id]; ok {
				continue
			}
			if bits.OnesCount64(e.hash^target) <= maxHamming {
				seen[e.id] = struct{}{}
				out = append(out, e.id)
			}
		}
	}
	return out
}

// IVFIndex implements a sublinear O(sqrt(K)) Inverted File Index over 64-D sketches
// (ported and upgraded from crompressor-matematica/scripts/22_test_hnsw.go).
type IVFIndex struct {
	centers [][sketchDim]float32
	lists   [][]uint64
}

func sketchL2Sq(a, b *[sketchDim]float32) float32 {
	var sum float32
	for i := 0; i < sketchDim; i++ {
		d := a[i] - b[i]
		sum += d * d
	}
	return sum
}

// BuildIVF trains nlist coarse centroids with deterministic K-Means++ seeding
// and assigns each codeword ID to its nearest inverted list.
func BuildIVF(sketches [][sketchDim]float32, nlist int, iters int) *IVFIndex {
	k := len(sketches)
	if k == 0 {
		return &IVFIndex{}
	}
	if nlist <= 0 {
		nlist = int(math.Sqrt(float64(k)))
	}
	if nlist < 1 {
		nlist = 1
	}
	if nlist > k {
		nlist = k
	}
	if nlist > 256 {
		nlist = 256
	}
	if iters <= 0 {
		iters = 6
	}

	// Deterministic K-Means++ farthest-first initialization (no RNG variance).
	centers := make([][sketchDim]float32, nlist)
	centers[0] = sketches[0]
	minDist := make([]float32, k)
	for i := 0; i < k; i++ {
		minDist[i] = sketchL2Sq(&sketches[i], &centers[0])
	}
	for c := 1; c < nlist; c++ {
		farthest := 0
		var maxD float32 = -1
		for i := 0; i < k; i++ {
			if minDist[i] > maxD {
				maxD = minDist[i]
				farthest = i
			}
		}
		centers[c] = sketches[farthest]
		for i := 0; i < k; i++ {
			d := sketchL2Sq(&sketches[i], &centers[c])
			if d < minDist[i] {
				minDist[i] = d
			}
		}
	}

	labels := make([]int, k)
	sums := make([][sketchDim]float32, nlist)
	counts := make([]int, nlist)

	for it := 0; it < iters; it++ {
		for c := 0; c < nlist; c++ {
			sums[c] = [sketchDim]float32{}
			counts[c] = 0
		}
		for i := 0; i < k; i++ {
			bestC := 0
			bestD := float32(math.MaxFloat32)
			for c := 0; c < nlist; c++ {
				d := sketchL2Sq(&sketches[i], &centers[c])
				if d < bestD {
					bestD = d
					bestC = c
				}
			}
			labels[i] = bestC
			counts[bestC]++
			for d := 0; d < sketchDim; d++ {
				sums[bestC][d] += sketches[i][d]
			}
		}
		for c := 0; c < nlist; c++ {
			if counts[c] > 0 {
				inv := 1.0 / float32(counts[c])
				for d := 0; d < sketchDim; d++ {
					centers[c][d] = sums[c][d] * inv
				}
			}
		}
	}

	lists := make([][]uint64, nlist)
	for i := 0; i < k; i++ {
		lists[labels[i]] = append(lists[labels[i]], uint64(i))
	}
	return &IVFIndex{centers: centers, lists: lists}
}

// QueryIDs returns candidate codeword IDs from the top nprobe closest coarse clusters.
func (idx *IVFIndex) QueryIDs(sk [sketchDim]float32, nprobe int) []uint64 {
	nlist := len(idx.centers)
	if nlist == 0 {
		return nil
	}
	if nprobe <= 0 {
		nprobe = 4
	}
	if nprobe > nlist {
		nprobe = nlist
	}

	type clusterDist struct {
		c int
		d float32
	}
	dists := make([]clusterDist, nlist)
	for c := 0; c < nlist; c++ {
		dists[c] = clusterDist{c: c, d: sketchL2Sq(&sk, &idx.centers[c])}
	}
	sort.Slice(dists, func(i, j int) bool { return dists[i].d < dists[j].d })

	total := 0
	for p := 0; p < nprobe; p++ {
		total += len(idx.lists[dists[p].c])
	}
	out := make([]uint64, 0, total)
	for p := 0; p < nprobe; p++ {
		out = append(out, idx.lists[dists[p].c]...)
	}
	return out
}

// ApproxMatch represents a nearest-neighbor match scored by byte L1 distance.
type ApproxMatch struct {
	CodebookID  uint64
	Pattern     []byte
	L1Distance  uint64
	AvgByteDiff float64 // L1Distance / len(chunk), in [0, 255]
}

// ApproxEffort controls the speed-vs-compression trade-off in ApproxSearcher.
type ApproxEffort string

const (
	// ApproxEffortFast prioritizes encoding speed (nprobe=1, early MultiIndex stop).
	ApproxEffortFast ApproxEffort = "fast"
	// ApproxEffortBalanced balances speed and recall (nprobe=3, exact L1 early-exit + ByteSum lower bound).
	ApproxEffortBalanced ApproxEffort = "balanced"
	// ApproxEffortThorough maximizes recall/compression quality (nprobe=8, full IVF scan without MultiIndex early stop).
	ApproxEffortThorough ApproxEffort = "thorough"
)

// ApproxSearcher combines Multi-Index SimHash (O(1) for very close neighbors)
// with an IVF coarse-to-fine index (O(sqrt(K)) for general numeric/media blocks),
// accelerated by exact ByteSum lower-bound pruning and bounded L1 early-exit.
// Safe for concurrent reads after construction.
type ApproxSearcher struct {
	cb         *codebook.Reader
	mi         *MultiIndex
	ivf        *IVFIndex
	byteSums   []uint64
	nprobe     int
	earlyRatio float64 // MultiIndex early-exit threshold as fraction of maxAvgByteDiff (0 = disabled)
}

// NewApproxSearcher builds the Multi-Index SimHash + IVF index over cb with balanced effort.
func NewApproxSearcher(cb *codebook.Reader) *ApproxSearcher {
	return NewApproxSearcherWithEffort(cb, ApproxEffortBalanced)
}

// NewApproxSearcherWithEffort builds the index configured for fast, balanced, or thorough search.
func NewApproxSearcherWithEffort(cb *codebook.Reader, effort ApproxEffort) *ApproxSearcher {
	count := int(cb.CodewordCount())
	mi := NewMultiIndex()
	sketches := make([][sketchDim]float32, count)
	byteSums := make([]uint64, count)
	for id := 0; id < count; id++ {
		pat := cb.LookupExact(uint64(id))
		sk := Sketch64(pat)
		sketches[id] = sk
		byteSums[id] = delta.ByteSum(pat)
		mi.Insert(SimHash64(sk), uint64(id))
	}
	nlist := int(math.Sqrt(float64(count)))
	if nlist < 4 {
		nlist = 4
	}
	if nlist > count {
		nlist = count
	}
	ivf := BuildIVF(sketches, nlist, 6)

	nprobe := 3
	earlyRatio := 0.35
	switch effort {
	case ApproxEffortFast:
		nprobe = 1
		earlyRatio = 0.65
	case ApproxEffortThorough:
		nprobe = 8
		earlyRatio = 0.0
	}

	return &ApproxSearcher{
		cb:         cb,
		mi:         mi,
		ivf:        ivf,
		byteSums:   byteSums,
		nprobe:     nprobe,
		earlyRatio: earlyRatio,
	}
}

// FindNearestL1 finds the codebook pattern minimizing byte L1 distance to chunk.
// Returns (match, true) only if AvgByteDiff <= maxAvgByteDiff (e.g. 24.0 out of 255).
func (as *ApproxSearcher) FindNearestL1(chunk []byte, maxAvgByteDiff float64) (ApproxMatch, bool) {
	if as == nil || as.cb == nil || len(chunk) == 0 || as.cb.CodewordCount() == 0 {
		return ApproxMatch{}, false
	}

	sk := Sketch64(chunk)
	sh := SimHash64(sk)
	qSum := delta.ByteSum(chunk)
	qLen := len(chunk)
	maxAllowedL1 := uint64(maxAvgByteDiff * float64(qLen))

	var bestID uint64
	var bestPat []byte
	// Tight upper bound: never care about candidates worse than maxAllowedL1 + 1.
	bestL1 := maxAllowedL1 + 1
	found := false
	checked := make(map[uint64]struct{}, 32)

	eval := func(id uint64) {
		if _, done := checked[id]; done {
			return
		}
		checked[id] = struct{}{}

		// Exact triangle-inequality lower bound: |sum(a) - sum(b)| <= L1(a, b).
		// Only valid when candidate has same length as chunk (true for all full tiles).
		pat := as.cb.LookupExact(id)
		if len(pat) == qLen {
			cSum := as.byteSums[id]
			var diffSum uint64
			if qSum >= cSum {
				diffSum = qSum - cSum
			} else {
				diffSum = cSum - qSum
			}
			if diffSum >= bestL1 {
				return
			}
		}

		usable := pat
		if len(usable) > qLen {
			usable = usable[:qLen]
		}
		l1 := delta.L1DistanceBounded(chunk, usable, bestL1)
		if l1 < bestL1 {
			bestL1 = l1
			bestID = id
			bestPat = usable
			found = true
		}
	}

	// Stage 1: O(1) Multi-Index SimHash lookup (Hamming <= 3)
	for _, id := range as.mi.Query(sh, 3) {
		eval(id)
		if found && bestL1 == 0 {
			return ApproxMatch{CodebookID: bestID, Pattern: bestPat, L1Distance: 0, AvgByteDiff: 0}, true
		}
	}
	if found && as.earlyRatio > 0 {
		avg := float64(bestL1) / float64(qLen)
		if avg <= maxAvgByteDiff*as.earlyRatio {
			return ApproxMatch{CodebookID: bestID, Pattern: bestPat, L1Distance: bestL1, AvgByteDiff: avg}, true
		}
	}

	// Stage 2: O(sqrt(K)) IVF coarse-to-fine scan
	for _, id := range as.ivf.QueryIDs(sk, as.nprobe) {
		eval(id)
		if found && bestL1 == 0 {
			break
		}
	}

	if !found {
		return ApproxMatch{}, false
	}
	avg := float64(bestL1) / float64(qLen)
	if avg > maxAvgByteDiff {
		return ApproxMatch{}, false
	}
	return ApproxMatch{
		CodebookID:  bestID,
		Pattern:     bestPat,
		L1Distance:  bestL1,
		AvgByteDiff: avg,
	}, true
}
