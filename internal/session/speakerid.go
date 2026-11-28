package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/motivated2die/flit/internal/audio/track"
	"github.com/motivated2die/flit/internal/pipeline"
	"github.com/motivated2die/flit/internal/speakerid"
	"github.com/motivated2die/flit/internal/transcript"
	"github.com/motivated2die/flit/internal/vault"
)

// SpeakerVector holds the centroid voiceprint and per-clip embeddings extracted
// for one diarized (or solo mic) speaker slot in a session. No audio is saved.
type SpeakerVector struct {
	Track        transcript.Track `json:"track"`
	Speaker      int              `json:"speaker"`
	Vector       []float32        `json:"vector"`
	ClipVectors  [][]float32      `json:"clipVectors,omitempty"`
	ModelID      string           `json:"modelId"`
	SpeechSec    float64          `json:"speechSec"`
	UsedClipSec  float64          `json:"usedClipSec"`
	ClipCount    int              `json:"clipCount"`
	Purity       float64          `json:"purity"`
	InlierRatio  float64          `json:"inlierRatio"`
	Contaminated bool             `json:"contaminated,omitempty"`
	DominantOnly bool             `json:"dominantOnly,omitempty"`
}

// VectorFile is speaker_vectors.json on disk.
type VectorFile struct {
	ModelID string          `json:"modelId"`
	Vectors []SpeakerVector `json:"vectors"`
}

// LoadSpeakerVectors reads speaker_vectors.json if present. Missing files
// return an empty VectorFile and nil error.
func (s *Session) LoadSpeakerVectors() (VectorFile, error) {
	b, err := vault.ReadFile(s.Path(SpeakerVectorsFile))
	if errors.Is(err, os.ErrNotExist) {
		return VectorFile{}, nil
	}
	if err != nil {
		return VectorFile{}, err
	}
	var vf VectorFile
	if err := json.Unmarshal(b, &vf); err != nil {
		return VectorFile{}, fmt.Errorf("%s: %w", SpeakerVectorsFile, err)
	}
	return vf, nil
}

// SaveSpeakerVectors writes speaker_vectors.json atomically.
func (s *Session) SaveSpeakerVectors(vf VectorFile) error {
	b, err := json.MarshalIndent(vf, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.Path(SpeakerVectorsFile), b)
}

// VectorForSlot returns the extracted SpeakerVector for track and speaker.
func (vf VectorFile) VectorForSlot(tr transcript.Track, speaker int) (SpeakerVector, bool) {
	for _, v := range vf.Vectors {
		if v.Track == tr && v.Speaker == speaker {
			return v, true
		}
	}
	return SpeakerVector{}, false
}

// ExtractSpeakerVectors computes centroid voiceprint vectors from the kept
// audio tracks of s using emb and stores them in speaker_vectors.json.
func (s *Session) ExtractSpeakerVectors(ctx context.Context, emb pipeline.Embedder, modelID string) (VectorFile, error) {
	if emb == nil {
		return VectorFile{}, errors.New("no speaker embedder")
	}
	segs, err := s.Segments()
	if err != nil {
		return VectorFile{}, err
	}
	if len(segs) == 0 {
		return VectorFile{ModelID: modelID}, nil
	}
	vf := VectorFile{ModelID: modelID}
	clipCfg := speakerid.DefaultClipConfig()
	aggCfg := speakerid.DefaultAggregateConfig()
	matchCfg := speakerid.DefaultMatchConfig(modelID)

	for _, tr := range []transcript.Track{transcript.Them, transcript.Me} {
		vecs, err := s.extractTrackVectors(ctx, emb, modelID, tr, segs, clipCfg, aggCfg, matchCfg.MinMatchSpeech)
		if err != nil {
			return vf, err
		}
		vf.Vectors = append(vf.Vectors, vecs...)
	}
	if err := s.SaveSpeakerVectors(vf); err != nil {
		return vf, err
	}
	return vf, nil
}

func (s *Session) extractTrackVectors(
	ctx context.Context,
	emb pipeline.Embedder,
	modelID string,
	tr transcript.Track,
	allSegs []transcript.Segment,
	clipCfg speakerid.ClipConfig,
	aggCfg speakerid.AggregateConfig,
	minSpeechSec float64,
) ([]SpeakerVector, error) {
	file := s.TrackFile(string(tr))
	if file == "" {
		return nil, nil
	}
	var segs []transcript.Segment
	speakers := map[int]float64{}
	hasDiarized := false
	for _, seg := range allSegs {
		if seg.Track != tr {
			continue
		}
		segs = append(segs, seg)
		if seg.Speaker > 0 {
			hasDiarized = true
			speakers[seg.Speaker] += (seg.End - seg.Start).Seconds()
		}
	}
	if len(segs) == 0 {
		return nil, nil
	}
	if !hasDiarized {
		// On an undiarized mic track we can still fingerprint the user ("me:0")
		// when there is enough speech. An undiarized "them" track may contain
		// multiple unknown callers, so skip it unless diarization ran.
		if tr != transcript.Me {
			return nil, nil
		}
		dur := trackTalk(segs).Seconds()
		if dur < minSpeechSec {
			return nil, nil
		}
		speakers[0] = dur
	}

	pcm, err := track.ReadAllMono(s.Path(file), pipeline.Rate)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if len(pcm) == 0 {
		return nil, nil
	}
	trackEnd := time.Duration(len(pcm)) * time.Second / pipeline.Rate

	spans := make([]speakerid.Span, 0, len(segs))
	rawBySpk := map[int][]speakerid.Span{}
	for _, seg := range segs {
		if seg.End <= seg.Start {
			continue
		}
		if hasDiarized && seg.Speaker <= 0 {
			continue
		}
		sp := speakerid.Span{
			Start:   seg.Start,
			End:     seg.End,
			Speaker: strconv.Itoa(seg.Speaker),
		}
		spans = append(spans, sp)
		rawBySpk[seg.Speaker] = append(rawBySpk[seg.Speaker], sp)
	}

	spkIDs := make([]int, 0, len(speakers))
	for spk := range speakers {
		spkIDs = append(spkIDs, spk)
	}
	sort.Ints(spkIDs)

	var out []SpeakerVector
	for _, spk := range spkIDs {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		target := strconv.Itoa(spk)
		selected := speakerid.ExtractSoloSpans(spans, target, 0, trackEnd, clipCfg)
		dominantOnly := false
		if len(selected) == 0 {
			selected = fallbackSpans(rawBySpk[spk], clipCfg)
			dominantOnly = len(selected) > 0
		}
		if len(selected) == 0 {
			continue
		}
		var clipVecs [][]float32
		var usedSec float64
		for _, sp := range selected {
			i0 := max(0, int(sp.Start.Seconds()*pipeline.Rate))
			i1 := min(len(pcm), int(sp.End.Seconds()*pipeline.Rate))
			if i1-i0 < int(clipCfg.MinClip.Seconds()*pipeline.Rate) {
				continue
			}
			clip := pcm[i0:i1]
			if speakerid.ClipRMS(clip) < clipCfg.MinRMS {
				continue
			}
			vec, err := emb.Embed(ctx, clip)
			if err != nil {
				return out, err
			}
			clipVecs = append(clipVecs, vec)
			usedSec += sp.End.Seconds() - sp.Start.Seconds()
		}
		if len(clipVecs) == 0 {
			continue
		}
		agg := speakerid.AggregateClips(clipVecs, aggCfg)
		if len(agg.Vector) == 0 {
			continue
		}
		inlierRatio := 0.0
		if agg.Total > 0 {
			inlierRatio = float64(agg.Inliers) / float64(agg.Total)
		}
		out = append(out, SpeakerVector{
			Track:        tr,
			Speaker:      spk,
			Vector:       agg.Vector,
			ClipVectors:  clipVecs,
			ModelID:      modelID,
			SpeechSec:    speakers[spk],
			UsedClipSec:  usedSec,
			ClipCount:    agg.Inliers,
			Purity:       agg.Purity,
			InlierRatio:  inlierRatio,
			Contaminated: agg.Contaminated,
			DominantOnly: dominantOnly,
		})
	}
	return out, nil
}

func fallbackSpans(raw []speakerid.Span, cfg speakerid.ClipConfig) []speakerid.Span {
	var cands []speakerid.Span
	for _, sp := range raw {
		if sp.End-sp.Start >= cfg.MinClip {
			if cfg.MaxClip > 0 && sp.End-sp.Start > cfg.MaxClip {
				sp.End = sp.Start + cfg.MaxClip
			}
			cands = append(cands, sp)
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		return (cands[i].End - cands[i].Start) > (cands[j].End - cands[j].Start)
	})
	if cfg.MaxClips > 0 && len(cands) > cfg.MaxClips {
		cands = cands[:cfg.MaxClips]
	}
	return cands
}

// MatchSpeakers compares this session's extracted vectors against lib and
// updates unconfirmed speaker slots in speakers.json (plus formatted transcripts).
// Confirmed slots are never overwritten.
func (s *Session) MatchSpeakers(lib *speakerid.Library, seriesPersonIDs map[string]bool, modelID string, autoTag bool) (bool, error) {
	if lib == nil || len(lib.People) == 0 {
		return false, nil
	}
	vf, err := s.LoadSpeakerVectors()
	if err != nil || len(vf.Vectors) == 0 {
		return false, err
	}
	if modelID != "" && vf.ModelID != "" && vf.ModelID != modelID {
		return false, nil
	}
	names := s.Names()
	if names.Meta == nil {
		names.Meta = map[string]transcript.SpeakerMeta{}
	}

	var inputs []speakerid.SpeakerInput
	contaminatedBySlot := map[string]bool{}
	for _, v := range vf.Vectors {
		slot := transcript.SlotKey(v.Track, v.Speaker)
		contaminatedBySlot[slot] = v.Contaminated
		if m, ok := names.Meta[slot]; ok && m.Confirmed {
			// User-confirmed slots stay pinned, though we can refresh contamination flag.
			if m.Contaminated != v.Contaminated {
				m.Contaminated = v.Contaminated
				names.Meta[slot] = m
			}
			continue
		}
		inputs = append(inputs, speakerid.SpeakerInput{
			Track:        string(v.Track),
			Speaker:      v.Speaker,
			Vector:       v.Vector,
			SpeechSec:    v.SpeechSec,
			Purity:       v.Purity,
			Contaminated: v.Contaminated,
		})
	}
	if len(inputs) == 0 {
		return false, nil
	}

	cfg := speakerid.DefaultMatchConfig(modelID)
	results := speakerid.MatchSession(inputs, lib, seriesPersonIDs, cfg)
	for _, r := range results {
		tr := transcript.Track(r.Track)
		slot := transcript.SlotKey(tr, r.Speaker)
		prev := names.Meta[slot]
		if prev.Confirmed {
			continue
		}
		meta := transcript.SpeakerMeta{
			Contaminated: contaminatedBySlot[slot],
		}
		for _, c := range r.Candidates {
			meta.Candidates = append(meta.Candidates, transcript.SpeakerCandidate{
				PersonID:   c.PersonID,
				PersonName: c.Name,
				Confidence: c.Likelihood,
			})
		}
		dec := r.Decision
		if !autoTag && dec == speakerid.DecisionAuto {
			dec = speakerid.DecisionSuggest
		}
		if dec == speakerid.DecisionAuto && r.Best != nil && r.Best.PersonID != "" {
			meta.PersonID = r.Best.PersonID
			meta.Confidence = r.Best.Likelihood
			meta.AutoTagged = true
			names.SetSlot(tr, r.Speaker, r.Best.Name)
		} else if prev.AutoTagged {
			// A previously auto-tagged slot no longer meets auto-tag criteria; clear the auto label.
			names.SetSlot(tr, r.Speaker, "")
		}
		names.Meta[slot] = meta
	}

	if err := s.SetNames(names); err != nil {
		return false, err
	}
	return true, nil
}
