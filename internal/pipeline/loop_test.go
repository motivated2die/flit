package pipeline

import (
	"context"
	"strings"
	"testing"

	"github.com/motivated2die/flit/internal/transcript"
)

func withWords(text string) Segment {
	s := Segment{Text: text}
	for i, w := range strings.Fields(text) {
		s.Words = append(s.Words, Word{T0: int64(i * 100), T1: int64(i*100 + 90), Text: w})
	}
	s.T1 = int64(len(s.Words) * 100)
	return s
}

func TestDropLoops(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"phrase", "at the wheel, " + strings.Repeat("you know, ", 40) + "right then", "at the wheel, you know, right then"},
		{"cut off inside the phrase", "so " + strings.Repeat("die wir hier haben, ", 9) + "die wir", "so die wir hier haben,"},
		{"one word", strings.Repeat("ja ", 30), "ja"},
		{"people do repeat themselves", "no no no no no, " + strings.Repeat("ja ", 12) + "genau genau", ""},
		{"a list", "one two three four five six seven eight nine ten one two three four five six seven eight nine ten", ""},
	} {
		segs := []Segment{withWords(strings.TrimSpace(c.in))}
		got, looped := dropLoops(segs)
		if looped != (c.want != "") {
			t.Errorf("%s: looped %v", c.name, looped)
			continue
		}
		if looped && got[0].Text != c.want {
			t.Errorf("%s: %q, want %q", c.name, got[0].Text, c.want)
		}
		if looped && len(got[0].Words) != len(strings.Fields(c.want)) {
			t.Errorf("%s: %d words", c.name, len(got[0].Words))
		}
	}
	// Across segments, without word times.
	got, looped := dropLoops([]Segment{{Text: "well " + strings.Repeat("and then ", 5)}, {Text: strings.Repeat("and then ", 5)}, {Text: "we left"}})
	if !looped || len(got) != 2 || got[0].Text != "well and then" || got[1].Text != "we left" {
		t.Errorf("across segments: %v %+v", looped, got)
	}
}

// loopEngine loops on audio longer than limit samples.
type loopEngine struct {
	fakeEngine
	limit int
	calls int
}

func (l *loopEngine) Transcribe(_ context.Context, pcm []float32, _ Options) ([]Segment, error) {
	l.calls++
	if len(pcm) > l.limit {
		return []Segment{withWords(strings.Repeat("you know ", 50))}, nil
	}
	return []Segment{withWords("fine")}, nil
}

func TestLoopIsRetriedInHalves(t *testing.T) {
	pcm := track(12, 0.1, 0.5, 0, 11.5, 0.1)
	e := &loopEngine{limit: 13 * Rate}
	segs, err := Track(context.Background(), e, pcm, transcript.Me, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.calls != 3 || len(segs) != 2 || segs[0].Text != "fine" || segs[1].Text != "fine" {
		t.Fatalf("%d calls, %+v", e.calls, segs)
	}
	// Cut in the pause, times shifted.
	if s := segs[1].Start.Seconds(); s < 12 || s > 12.5 {
		t.Errorf("second half starts at %.2f s", s)
	}
	// A model that never recovers: a few more tries, then the phrase once.
	e = &loopEngine{}
	segs, err = Track(context.Background(), e, pcm, transcript.Me, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.calls != 7 {
		t.Errorf("%d calls", e.calls)
	}
	for _, s := range segs {
		if s.Text != "you know" {
			t.Errorf("%q", s.Text)
		}
	}
}

func TestLongSilenceIsNotTranscribed(t *testing.T) {
	// 6 s of speech, 20 s of silence, 6 s of speech: one chunk, two runs.
	e := &fakeEngine{}
	segs, err := Track(context.Background(), e, track(6, 0.1, 20, 0, 6, 0.2), transcript.Me, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, c := range e.chunks {
		total += c[0]
	}
	if len(e.chunks) != 2 || total > 14*Rate {
		t.Fatalf("runs %v", e.chunks)
	}
	if s := segs[1].Start.Seconds(); s < 25 || s > 26.5 {
		t.Errorf("second stretch starts at %.2f s", s)
	}
}

// cutEngine breaks off on audio longer than limit samples.
type cutEngine struct {
	fakeEngine
	limit int
}

func (c *cutEngine) Transcribe(_ context.Context, pcm []float32, _ Options) ([]Segment, error) {
	s := withWords("fine")
	s.Cut = len(pcm) > c.limit
	return []Segment{s}, nil
}

func TestBrokenOffRunIsRetriedInHalves(t *testing.T) {
	segs, err := Track(context.Background(), &cutEngine{limit: 17 * Rate}, track(24, 0.1), transcript.Me, Options{}, nil)
	if err != nil || len(segs) != 2 {
		t.Fatalf("%v, %+v", err, segs)
	}
}
