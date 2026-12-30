package pipeline

import (
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/motivated2die/flit/internal/transcript"
)

// Speech models can fall into a loop on audio that holds little or no
// speech and write one phrase until the audio ends ("you know, you know, …"
// two thousand times; docs/research/models.md, "Loops in silence").
// transcribePiece notices it, tries the audio again in two halves, which
// start the model afresh, and as a last resort keeps the phrase once. The
// same goes for a run the model broke off (Segment.Cut).
const (
	loopPeriod  = 20 // longest repeated phrase looked for, in words
	loopRepeats = 5  // at least this many times in a row ...
	loopWords   = 16 // ... and at least this many words in all
	loopSplits  = 2  // how often a looping piece is halved
	loopMinimum = 4 * Rate
)

// transcribePiece runs ASR on pcm and removes loops from the result.
func transcribePiece(ctx context.Context, e Engine, pcm []float32, opt Options, splits int) ([]Segment, error) {
	segs, err := e.Transcribe(ctx, pcm, opt)
	if err != nil {
		return nil, err
	}
	once, looped := dropLoops(segs)
	if !looped && !slices.ContainsFunc(segs, func(s Segment) bool { return s.Cut }) {
		return segs, nil
	}
	if splits <= 0 || len(pcm) < 2*loopMinimum {
		return once, nil
	}
	cut := quietest(pcm, len(pcm)/3, len(pcm)*2/3)
	first, err := transcribePiece(ctx, e, pcm[:cut], opt, splits-1)
	if err != nil {
		return nil, err
	}
	second, err := transcribePiece(ctx, e, pcm[cut:], opt, splits-1)
	if err != nil {
		return nil, err
	}
	shift := int64(cut) * 1000 / Rate
	for _, s := range second {
		s.T0, s.T1 = s.T0+shift, s.T1+shift
		words := make([]Word, len(s.Words))
		for i, w := range s.Words {
			words[i] = Word{T0: w.T0 + shift, T1: w.T1 + shift, Text: w.Text}
		}
		s.Words = words
		first = append(first, s)
	}
	return first, nil
}

// quietest returns the middle of the 100 ms with the least energy in
// pcm[from:to].
func quietest(pcm []float32, from, to int) int {
	const win = Rate / 10
	best, at := -1.0, (from+to)/2
	for i := from; i+win <= to; i += win / 2 {
		var e float64
		for _, v := range pcm[i : i+win] {
			e += float64(v) * float64(v)
		}
		if best < 0 || e < best {
			best, at = e, i+win/2
		}
	}
	return at
}

// dropLoops returns segs with every loop reduced to its phrase once, and
// whether there was one. Loops may run across segments.
func dropLoops(segs []Segment) ([]Segment, bool) {
	type ref struct{ seg, word int }
	var words []string
	var refs []ref
	texts := make([][]string, len(segs))
	for i, s := range segs {
		if len(s.Words) > 0 {
			for _, w := range s.Words {
				texts[i] = append(texts[i], strings.TrimSpace(w.Text))
			}
		} else {
			texts[i] = transcript.Words(s.Text)
		}
		for j, w := range texts[i] {
			if w = bare(w); w != "" {
				words, refs = append(words, w), append(refs, ref{i, j})
			}
		}
	}
	drop := map[ref]bool{}
	for i := 0; i < len(words); {
		period, run := loopAt(words[i:])
		if run == 0 {
			i++
			continue
		}
		for _, r := range refs[i+period : i+run] {
			drop[r] = true
		}
		i += run
	}
	if len(drop) == 0 {
		return segs, false
	}
	var out []Segment
	for i, s := range segs {
		text, n := "", 0
		var kept []Word
		for j, w := range texts[i] {
			if drop[ref{i, j}] {
				continue
			}
			text = transcript.Join(text, w)
			n++
			if len(s.Words) > 0 {
				kept = append(kept, s.Words[j])
			}
		}
		if n == 0 {
			continue
		}
		if n < len(texts[i]) {
			s.Text, s.Words = text, kept
			if len(kept) > 0 {
				s.T0, s.T1 = kept[0].T0, kept[len(kept)-1].T1
			}
		}
		out = append(out, s)
	}
	return out, true
}

// loopAt reports the loop words starts with: the phrase's length and the
// words it covers in all; 0, 0 without one. A trailing part of the phrase
// belongs to the loop.
func loopAt(words []string) (period, run int) {
	for p := 1; p <= loopPeriod && p*loopRepeats <= len(words); p++ {
		n := p
		for n < len(words) && words[n] == words[n-p] {
			n++
		}
		if n >= loopWords && n >= p*loopRepeats {
			return p, n
		}
	}
	return 0, 0
}

// bare is a word for comparing: lower case, letters and digits only.
func bare(w string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, w)
}
