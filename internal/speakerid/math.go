// Package speakerid handles cross-meeting speaker voiceprints: extracting
// normalized embeddings via an on-demand runtime, checking clip coherence,
// storing per-person multi-prototype fingerprints (without storing audio), and
// matching meeting speakers to known people.
package speakerid

import (
	"math"
	"slices"
)

// Normalize returns an L2-normalized copy of v, or nil if v is empty or has
// zero norm.
func Normalize(v []float32) []float32 {
	if len(v) == 0 {
		return nil
	}
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum <= 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
		return nil
	}
	inv := float32(1.0 / math.Sqrt(sum))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}

// Cosine returns the cosine similarity of two vectors, or 0 if either is
// empty, zero-norm, or their dimensions differ.
func Cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		fa, fb := float64(a[i]), float64(b[i])
		dot += fa * fb
		na += fa * fa
		nb += fb * fb
	}
	if na <= 0 || nb <= 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// AggregateConfig controls outlier rejection and contamination detection when
// combining multiple clean speech clips from one speaker in a session.
type AggregateConfig struct {
	// MinClipSim is the minimum cosine similarity to the cluster medoid for a
	// clip to be kept in the averaged speaker vector.
	MinClipSim float64
	// MinPurity is the minimum mean pairwise cosine among kept clips before
	// flagging the speaker as potentially contaminated (e.g. merged voices).
	MinPurity float64
	// MinInlierRatio is the minimum fraction of valid clips that must agree
	// with the medoid before flagging the speaker as contaminated.
	MinInlierRatio float64
}

// DefaultAggregateConfig returns conservative clip-coherence defaults.
func DefaultAggregateConfig() AggregateConfig {
	return AggregateConfig{
		MinClipSim:     0.45,
		MinPurity:      0.50,
		MinInlierRatio: 0.60,
	}
}

// AggregateResult summarizes a speaker's aggregated session embedding.
type AggregateResult struct {
	Vector       []float32
	Purity       float64
	Inliers      int
	Total        int
	Contaminated bool
}

// AggregateClips combines one or more clip embeddings for a single speaker
// label into one normalized vector, rejecting outlier clips and flagging
// low-coherence speakers that likely merge multiple people.
func AggregateClips(vecs [][]float32, cfg AggregateConfig) AggregateResult {
	var clean [][]float32
	for _, v := range vecs {
		if n := Normalize(v); n != nil {
			clean = append(clean, n)
		}
	}
	n := len(clean)
	if n == 0 {
		return AggregateResult{}
	}
	if n == 1 {
		return AggregateResult{
			Vector:  clean[0],
			Purity:  1.0,
			Inliers: 1,
			Total:   1,
		}
	}

	// Pairwise cosine matrix.
	sim := make([][]float64, n)
	for i := range n {
		sim[i] = make([]float64, n)
		sim[i][i] = 1.0
	}
	for i := range n {
		for j := i + 1; j < n; j++ {
			c := Cosine(clean[i], clean[j])
			sim[i][j] = c
			sim[j][i] = c
		}
	}

	// Pick the medoid (clip with highest mean cosine to all other clips).
	medoid := 0
	bestMean := math.Inf(-1)
	for i := range n {
		var sum float64
		for j := range n {
			if i != j {
				sum += sim[i][j]
			}
		}
		mean := sum / float64(n-1)
		if mean > bestMean {
			bestMean = mean
			medoid = i
		}
	}

	// Keep clips consistent with the medoid.
	var kept []int
	for i := range n {
		if i == medoid || sim[i][medoid] >= cfg.MinClipSim {
			kept = append(kept, i)
		}
	}

	var purity float64
	if len(kept) == 1 {
		// Only the medoid survived: purity equals its closest neighbor.
		maxOther := -1.0
		for j := range n {
			if j != medoid && sim[medoid][j] > maxOther {
				maxOther = sim[medoid][j]
			}
		}
		purity = maxOther
	} else {
		var sum float64
		var pairs int
		for a := range len(kept) {
			for b := a + 1; b < len(kept); b++ {
				sum += sim[kept[a]][kept[b]]
				pairs++
			}
		}
		purity = sum / float64(pairs)
	}

	dim := len(clean[0])
	avg := make([]float32, dim)
	for _, idx := range kept {
		for d, val := range clean[idx] {
			avg[d] += val
		}
	}
	normed := Normalize(avg)
	ratio := float64(len(kept)) / float64(n)
	contaminated := ratio < cfg.MinInlierRatio || purity < cfg.MinPurity

	return AggregateResult{
		Vector:       normed,
		Purity:       purity,
		Inliers:      len(kept),
		Total:        n,
		Contaminated: contaminated,
	}
}

// meanCosineToAll returns the mean pairwise cosine between v and group.
func meanCosineToAll(v []float32, group [][]float32) float64 {
	if len(group) == 0 {
		return 0
	}
	var sum float64
	for _, g := range group {
		sum += Cosine(v, g)
	}
	return sum / float64(len(group))
}

// topKMean returns the mean of the k largest values in xs.
func topKMean(xs []float64, k int) float64 {
	if len(xs) == 0 || k <= 0 {
		return 0
	}
	cp := slices.Clone(xs)
	slices.SortFunc(cp, func(a, b float64) int {
		if a > b {
			return -1
		}
		if a < b {
			return 1
		}
		return 0
	})
	m := min(k, len(cp))
	var sum float64
	for i := range m {
		sum += cp[i]
	}
	return sum / float64(m)
}
