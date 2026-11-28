package session

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/motivated2die/flit/internal/audio/wav"
	"github.com/motivated2die/flit/internal/pipeline"
	"github.com/motivated2die/flit/internal/speakerid"
	"github.com/motivated2die/flit/internal/transcript"
)

type fakeSessionEmbedder struct{}

func (fakeSessionEmbedder) Embed(_ context.Context, pcm []float32) ([]float32, error) {
	// Distinguish two deterministic voices by zero-crossing rate.
	zcr := 0
	for i := 1; i < len(pcm); i++ {
		if (pcm[i-1] >= 0) != (pcm[i] >= 0) {
			zcr++
		}
	}
	if zcr > len(pcm)/25 {
		return []float32{0, 1, 0, 0}, nil
	}
	return []float32{1, 0, 0, 0}, nil
}

func writeTestToneWAV(t *testing.T, path string, sr int, totalSec float64, regionFn func(sec float64) float64) {
	t.Helper()
	w, err := wav.Create(path, wav.Format{SampleRate: sr, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	n := int(totalSec * float64(sr))
	buf := make([]float32, n)
	for i := range buf {
		sec := float64(i) / float64(sr)
		freq := regionFn(sec)
		if freq > 0 {
			buf[i] = float32(0.2 * math.Sin(2*math.Pi*freq*sec))
		}
	}
	if err := w.Write(buf); err != nil {
		t.Fatal(err)
	}
}

func setupSpeakerIDTestSession(t *testing.T) *Session {
	t.Helper()
	root := t.TempDir()
	now := time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC)
	s, err := Create(root, Meta{Language: "de", Started: now})
	if err != nil {
		t.Fatal(err)
	}
	s.Meta.State = Ready
	s.Meta.Speakers = 2
	s.Meta.Title = "Weekly Sync"
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	// 0-8s: speaker 1 (low tone 200Hz), 8-16s: speaker 2 (high tone 1200Hz).
	writeTestToneWAV(t, s.Path(ThemFile), pipeline.Rate, 16, func(sec float64) float64 {
		if sec < 8 {
			return 200
		}
		return 1200
	})
	segs := []transcript.Segment{
		{Track: transcript.Them, Speaker: 1, Start: 0, End: 8 * time.Second, Text: "Hello from Alice."},
		{Track: transcript.Them, Speaker: 2, Start: 8 * time.Second, End: 16 * time.Second, Text: "Hi from Bob."},
	}
	if err := s.writeTranscript(segs, ""); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestExtractAndMatchSpeakers(t *testing.T) {
	s := setupSpeakerIDTestSession(t)
	vf, err := s.ExtractSpeakerVectors(context.Background(), fakeSessionEmbedder{}, "3dspeaker-campplus-en")
	if err != nil {
		t.Fatalf("ExtractSpeakerVectors: %v", err)
	}
	if len(vf.Vectors) != 2 {
		t.Fatalf("got %d vectors, want 2", len(vf.Vectors))
	}
	v1, ok1 := vf.VectorForSlot(transcript.Them, 1)
	v2, ok2 := vf.VectorForSlot(transcript.Them, 2)
	if !ok1 || !ok2 || len(v1.Vector) != 4 || len(v2.Vector) != 4 {
		t.Fatalf("unexpected vectors: %+v", vf.Vectors)
	}
	if v1.Vector[0] < 0.99 || v2.Vector[1] < 0.99 {
		t.Fatalf("unexpected centroids: v1=%v v2=%v", v1.Vector, v2.Vector)
	}

	// Build a library: Alice matches Speaker 1 closely (>=0.70, auto-tag),
	// Bob has mid-similarity to Speaker 2 (~0.60 cosine, suggest only).
	lib, err := speakerid.LoadLibrary(t.TempDir() + "/people.json")
	if err != nil {
		t.Fatal(err)
	}
	alice, err := lib.AddPerson("Alice", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := lib.Enroll(alice.ID, speakerid.Fingerprint{
		ModelID: "3dspeaker-campplus-en",
		Vector:  []float32{0.98, 0.19, 0, 0},
	}, 0.78, 16); err != nil {
		t.Fatal(err)
	}
	bob, err := lib.AddPerson("Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	// cos([0,1,0,0], [0,0.60,0.80,0]) = 0.60 -> mid-confidence suggestion.
	if _, _, err := lib.Enroll(bob.ID, speakerid.Fingerprint{
		ModelID: "3dspeaker-campplus-en",
		Vector:  []float32{0, 0.60, 0.80, 0},
	}, 0.78, 16); err != nil {
		t.Fatal(err)
	}

	updated, err := s.MatchSpeakers(lib, nil, "3dspeaker-campplus-en", true)
	if err != nil || !updated {
		t.Fatalf("MatchSpeakers: updated=%v err=%v", updated, err)
	}
	names := s.Names()
	m1 := names.Meta[transcript.SlotKey(transcript.Them, 1)]
	m2 := names.Meta[transcript.SlotKey(transcript.Them, 2)]
	if !m1.AutoTagged || m1.PersonID != alice.ID || names.Speakers[1] != "Alice" {
		t.Fatalf("speaker 1 not auto-tagged as Alice: meta=%+v name=%q", m1, names.Speakers[1])
	}
	if m2.AutoTagged || m2.PersonID != "" || names.Speakers[2] != "" || len(m2.Candidates) == 0 || m2.Candidates[0].PersonID != bob.ID {
		t.Fatalf("speaker 2 should only suggest Bob: meta=%+v name=%q", m2, names.Speakers[2])
	}
	tagged := names.TaggedPersonIDs()
	if len(tagged) != 1 || tagged[0] != alice.ID {
		t.Fatalf("TaggedPersonIDs = %v, want [%s] (Bob must be excluded)", tagged, alice.ID)
	}

	// Renaming Alice retroactively resolves via Names.Resolve and Session.Reformat.
	if err := lib.RenamePerson(alice.ID, "Alice Smith"); err != nil {
		t.Fatal(err)
	}
	resolved := s.Names().Resolve(func(id string) (string, bool) {
		p := lib.ByID(id)
		if p == nil {
			return "", false
		}
		return p.Name, true
	})
	if err := s.Reformat(resolved); err != nil {
		t.Fatal(err)
	}
	txt, err := s.Transcript(false)
	if err != nil || !strings.Contains(txt, "Alice Smith") {
		t.Fatalf("reformatted transcript missing Alice Smith: %q (err=%v)", txt, err)
	}

	// Pin Speaker 2 manually and ensure MatchSpeakers never overwrites confirmed slots.
	names = s.Names()
	names.Speakers[2] = "Charlie"
	names.Meta[transcript.SlotKey(transcript.Them, 2)] = transcript.SpeakerMeta{Confirmed: true}
	if err := s.SetNames(names); err != nil {
		t.Fatal(err)
	}
	// Make Bob an exact match now; confirmed slot 2 must remain Charlie, while slot 1 stays Alice.
	if _, _, err := lib.Enroll(bob.ID, speakerid.Fingerprint{
		ModelID: "3dspeaker-campplus-en",
		Vector:  []float32{0, 1, 0, 0},
	}, 0.78, 16); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MatchSpeakers(lib, nil, "3dspeaker-campplus-en", false); err != nil {
		t.Fatal(err)
	}
	names = s.Names()
	if names.Speakers[2] != "Charlie" || !names.Meta[transcript.SlotKey(transcript.Them, 2)].Confirmed {
		t.Fatalf("confirmed slot overwritten: %+v", names.Meta)
	}

	// Clearing track identity drops speaker metadata and cached vectors for that track.
	s.clearTrackVectors(transcript.Them)
	if _, err := os.Stat(s.Path(SpeakerVectorsFile)); !os.IsNotExist(err) {
		b, _ := os.ReadFile(s.Path(SpeakerVectorsFile))
		var remaining VectorFile
		_ = json.Unmarshal(b, &remaining)
		if len(remaining.Vectors) != 0 {
			t.Fatalf("expected 0 vectors after clear, got %d", len(remaining.Vectors))
		}
	}
}
