package speakerid

import (
	"math"
	"slices"
)

// ScoreMode chooses how multiple stored fingerprints of a person are combined
// into one similarity score against a session speaker.
type ScoreMode int

const (
	// ScoreMax uses the single highest cosine similarity across all of a
	// person's stored fingerprints (handles distinct headsets/environments).
	ScoreMax ScoreMode = iota
	// ScoreTop2 averages the top-2 fingerprint similarities (or top-1 if only
	// one exists), smoothing single-fingerprint spikes.
	ScoreTop2
	// ScoreCentroid compares against the normalized mean of a person's
	// fingerprints.
	ScoreCentroid
)

// Decision classifies how confidently a meeting speaker matches a known person.
type Decision string

const (
	DecisionAuto    Decision = "auto"
	DecisionSuggest Decision = "suggest"
	DecisionUnknown Decision = "unknown"
)

// MatchConfig controls cross-meeting speaker matching and thresholding.
type MatchConfig struct {
	ModelID string
	Mode    ScoreMode

	AutoThreshold    float64
	AutoMargin       float64
	SuggestThreshold float64
	SuggestMargin    float64
	// SplitThreshold allows a second diarized label in the same track to
	// match an already-assigned person (repairing Sortformer speaker splits).
	SplitThreshold float64
	// MinMatchSpeech is the minimum clean speech duration (seconds) required
	// before allowing an automatic tag.
	MinMatchSpeech float64
	// SeriesBoost adds a small prior to people previously confirmed in the
	// same recurring calendar series.
	SeriesBoost float64
	// MaxCandidates caps the returned sorted candidate list per speaker.
	MaxCandidates int
}

// DefaultMatchConfig returns defaults calibrated on AMI IS1009a–d, ES2004a–b,
// and German synthetic cross-meeting benchmarks for 3dspeaker-campplus-en.
func DefaultMatchConfig(modelID string) MatchConfig {
	return MatchConfig{
		ModelID:          modelID,
		Mode:             ScoreMax,
		AutoThreshold:    0.70,
		AutoMargin:       0.10,
		SuggestThreshold: 0.45,
		SuggestMargin:    0.05,
		SplitThreshold:   0.72,
		MinMatchSpeech:   6.0,
		SeriesBoost:      0.02,
		MaxCandidates:    5,
	}
}

// SpeakerInput is one diarized (or single-speaker) slot from a recording.
type SpeakerInput struct {
	Track        string
	Speaker      int
	Vector       []float32
	SpeechSec    float64
	Purity       float64
	Contaminated bool
}

// Candidate is one ranked known-person match for a speaker slot.
type Candidate struct {
	PersonID   string  `json:"personId"`
	Name       string  `json:"name"`
	Score      float64 `json:"score"`
	Likelihood int     `json:"likelihood"` // 0..100 user-facing match %
}

// MatchResult is the cross-meeting matching output for one speaker slot.
type MatchResult struct {
	Track        string      `json:"track"`
	Speaker      int         `json:"speaker"`
	Decision     Decision    `json:"decision"`
	Best         *Candidate  `json:"best,omitempty"`
	Margin       float64     `json:"margin,omitempty"`
	Candidates   []Candidate `json:"candidates,omitempty"`
	Contaminated bool        `json:"contaminated,omitempty"`
}

// ScorePerson computes the similarity between query vector q and all
// fingerprints of p matching modelID. Returns (score, hasModelFingerprints).
func ScorePerson(q []float32, p Person, modelID string, mode ScoreMode) (float64, bool) {
	qn := Normalize(q)
	if qn == nil {
		return 0, false
	}
	var sims []float64
	var vecs [][]float32
	for _, fp := range p.Fingerprints {
		if modelID != "" && fp.ModelID != modelID {
			continue
		}
		if len(fp.Vector) != len(qn) {
			continue
		}
		sims = append(sims, Cosine(qn, fp.Vector))
		vecs = append(vecs, fp.Vector)
	}
	if len(sims) == 0 {
		return 0, false
	}
	switch mode {
	case ScoreTop2:
		return topKMean(sims, 2), true
	case ScoreCentroid:
		sum := make([]float32, len(qn))
		for _, v := range vecs {
			for i, x := range v {
				sum[i] += x
			}
		}
		return Cosine(qn, Normalize(sum)), true
	default: // ScoreMax
		best := sims[0]
		for _, s := range sims[1:] {
			if s > best {
				best = s
			}
		}
		return best, true
	}
}

// LikelihoodPercent maps a raw cosine similarity score onto an intuitive
// 0..100 user-facing match percentage calibrated against 3D-Speaker CAM++
// genuine and impostor distributions (~18% at 0.30, ~44% at 0.45 suggest,
// ~87% at 0.70 auto, ~96% at 0.85).
func LikelihoodPercent(score float64) int {
	p := 1.0 / (1.0 + math.Exp(-8.5*(score-0.48)))
	pct := int(math.Round(p * 100))
	return max(0, min(100, pct))
}

// MatchSession matches a meeting's speaker embeddings against lib. Assignment is
// one-to-one within each track unless a second speaker label strongly exceeds
// SplitThreshold (repairing intra-meeting Sortformer splits).
func MatchSession(inputs []SpeakerInput, lib *Library, seriesPersonIDs map[string]bool, cfg MatchConfig) []MatchResult {
	results := make([]MatchResult, len(inputs))
	if lib == nil || len(inputs) == 0 {
		for i, in := range inputs {
			results[i] = MatchResult{Track: in.Track, Speaker: in.Speaker, Decision: DecisionUnknown, Contaminated: in.Contaminated}
		}
		return results
	}
	if cfg.MaxCandidates <= 0 {
		cfg.MaxCandidates = 5
	}

	type scored struct {
		cands []Candidate
	}
	perInput := make([]scored, len(inputs))
	for i, in := range inputs {
		results[i] = MatchResult{
			Track:        in.Track,
			Speaker:      in.Speaker,
			Decision:     DecisionUnknown,
			Contaminated: in.Contaminated,
		}
		if Normalize(in.Vector) == nil {
			continue
		}
		var cands []Candidate
		for _, p := range lib.People {
			s, ok := ScorePerson(in.Vector, p, cfg.ModelID, cfg.Mode)
			if !ok {
				continue
			}
			if seriesPersonIDs[p.ID] {
				s += cfg.SeriesBoost
			}
			cands = append(cands, Candidate{
				PersonID:   p.ID,
				Name:       p.Name,
				Score:      s,
				Likelihood: LikelihoodPercent(s),
			})
		}
		slices.SortFunc(cands, func(a, b Candidate) int {
			if a.Score > b.Score {
				return -1
			}
			if a.Score < b.Score {
				return 1
			}
			return 0
		})
		if len(cands) > cfg.MaxCandidates {
			cands = cands[:cfg.MaxCandidates]
		}
		perInput[i].cands = cands
		results[i].Candidates = cands
	}

	// Greedy one-to-one assignment per track, highest raw score first.
	type pair struct {
		inIdx    int
		candIdx  int
		personID string
		score    float64
	}
	var pairs []pair
	for i := range inputs {
		for ci, c := range perInput[i].cands {
			pairs = append(pairs, pair{inIdx: i, candIdx: ci, personID: c.PersonID, score: c.Score})
		}
	}
	slices.SortFunc(pairs, func(a, b pair) int {
		if a.score > b.score {
			return -1
		}
		if a.score < b.score {
			return 1
		}
		return 0
	})

	assignedInput := make([]bool, len(inputs))
	claimedOnTrack := map[string]map[string]bool{}
	for _, pr := range pairs {
		if assignedInput[pr.inIdx] {
			continue
		}
		track := inputs[pr.inIdx].Track
		if claimedOnTrack[track] == nil {
			claimedOnTrack[track] = map[string]bool{}
		}
		if claimedOnTrack[track][pr.personID] && pr.score < cfg.SplitThreshold {
			continue
		}

		cands := perInput[pr.inIdx].cands
		best := cands[pr.candIdx]
		runnerUp := -1.0
		for ci, c := range cands {
			if ci == pr.candIdx {
				continue
			}
			if c.Score > runnerUp {
				runnerUp = c.Score
			}
		}
		margin := 1.0
		if runnerUp >= 0 {
			margin = best.Score - runnerUp
		}

		in := inputs[pr.inIdx]
		dec := DecisionUnknown
		switch {
		case !in.Contaminated &&
			in.SpeechSec >= cfg.MinMatchSpeech &&
			best.Score >= cfg.AutoThreshold &&
			margin >= cfg.AutoMargin:
			dec = DecisionAuto
		case best.Score >= cfg.SuggestThreshold && margin >= cfg.SuggestMargin:
			dec = DecisionSuggest
		}

		assignedInput[pr.inIdx] = true
		if dec != DecisionUnknown {
			claimedOnTrack[track][pr.personID] = true
			bestCopy := best
			results[pr.inIdx].Best = &bestCopy
		}
		results[pr.inIdx].Decision = dec
		results[pr.inIdx].Margin = margin
	}
	return results
}
