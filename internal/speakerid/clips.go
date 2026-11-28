package speakerid

import (
	"math"
	"slices"
	"time"
)

// Span is a speaker's speech interval on a timeline.
type Span struct {
	Speaker string
	Start   time.Duration
	End     time.Duration
}

// ClipConfig controls how clean solo stretches are carved out of diarized turns.
type ClipConfig struct {
	MaxClips int           // max active clips to embed per speaker (0 = unlimited)
	MinClip  time.Duration // minimum usable solo clip length
	MaxClip  time.Duration // maximum length of a single clip window
	Margin   time.Duration // safety margin subtracted around other speakers' turns
	MinRMS   float64       // minimum PCM RMS amplitude to accept a clip
}

// DefaultClipConfig returns production defaults for clean solo clip selection.
func DefaultClipConfig() ClipConfig {
	return ClipConfig{
		MaxClips: 6,
		MinClip:  1500 * time.Millisecond,
		MaxClip:  8 * time.Second,
		Margin:   500 * time.Millisecond,
		MinRMS:   0.003,
	}
}

type interval struct{ start, end time.Duration }

// ExtractSoloSpans returns candidate solo speech spans for targetSpeaker within
// [from, to), sorted longest-first. Overlapping speech from other speakers
// (expanded by ±cfg.Margin) is subtracted out of long turns rather than
// discarding the whole turn; spans longer than cfg.MaxClip are split into
// non-overlapping windows so a single monologue still yields multiple clips for
// coherence checking. If no clean spans survive subtraction, unsubtracted
// target turns >= cfg.MinClip are returned as a fallback.
func ExtractSoloSpans(turns []Span, targetSpeaker string, from, to time.Duration, cfg ClipConfig) []Span {
	if cfg.MinClip <= 0 {
		cfg.MinClip = 1500 * time.Millisecond
	}
	if cfg.MaxClip <= 0 {
		cfg.MaxClip = 8 * time.Second
	}

	var own []interval
	var excl []interval
	for _, t := range turns {
		s, e := max(t.Start, from), min(t.End, to)
		if e <= s {
			continue
		}
		if t.Speaker == targetSpeaker {
			own = append(own, interval{s, e})
		} else {
			es := max(from, s-cfg.Margin)
			ee := min(to, e+cfg.Margin)
			if ee > es {
				excl = append(excl, interval{es, ee})
			}
		}
	}
	if len(own) == 0 {
		return nil
	}

	mergedExcl := mergeIntervals(excl)
	var clean []interval
	for _, iv := range own {
		for _, sub := range subtractIntervals(iv, mergedExcl) {
			if sub.end-sub.start >= cfg.MinClip {
				clean = append(clean, sub)
			}
		}
	}

	pick := clean
	if len(pick) == 0 {
		for _, iv := range own {
			if iv.end-iv.start >= cfg.MinClip {
				pick = append(pick, iv)
			}
		}
	}

	// Split long stretches into non-overlapping <= MaxClip windows so a single
	// long monologue provides multiple independent samples for purity checks.
	var windows []Span
	for _, iv := range pick {
		cur := iv.start
		for cur < iv.end {
			end := min(iv.end, cur+cfg.MaxClip)
			if end-cur >= cfg.MinClip {
				windows = append(windows, Span{Speaker: targetSpeaker, Start: cur, End: end})
			}
			if end >= iv.end {
				break
			}
			cur = end
		}
	}

	slices.SortStableFunc(windows, func(a, b Span) int {
		da, db := a.End-a.Start, b.End-b.Start
		if da > db {
			return -1
		}
		if da < db {
			return 1
		}
		if a.Start < b.Start {
			return -1
		}
		if a.Start > b.Start {
			return 1
		}
		return 0
	})
	return windows
}

// ClipRMS returns the root-mean-square amplitude of mono PCM samples.
func ClipRMS(pcm []float32) float64 {
	if len(pcm) == 0 {
		return 0
	}
	var sum float64
	for _, s := range pcm {
		f := float64(s)
		sum += f * f
	}
	return math.Sqrt(sum / float64(len(pcm)))
}

func mergeIntervals(ivs []interval) []interval {
	if len(ivs) == 0 {
		return nil
	}
	cp := slices.Clone(ivs)
	slices.SortFunc(cp, func(a, b interval) int {
		if a.start < b.start {
			return -1
		}
		if a.start > b.start {
			return 1
		}
		return 0
	})
	out := []interval{cp[0]}
	for _, iv := range cp[1:] {
		last := &out[len(out)-1]
		if iv.start <= last.end {
			if iv.end > last.end {
				last.end = iv.end
			}
		} else {
			out = append(out, iv)
		}
	}
	return out
}

func subtractIntervals(iv interval, excl []interval) []interval {
	if len(excl) == 0 {
		return []interval{iv}
	}
	var out []interval
	cur := iv.start
	for _, ex := range excl {
		if ex.end <= cur {
			continue
		}
		if ex.start >= iv.end {
			break
		}
		if ex.start > cur {
			out = append(out, interval{cur, ex.start})
		}
		if ex.end > cur {
			cur = ex.end
		}
		if cur >= iv.end {
			break
		}
	}
	if cur < iv.end {
		out = append(out, interval{cur, iv.end})
	}
	return out
}
