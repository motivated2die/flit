package speakerid

import (
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"
)

func TestNormalizeAndCosine(t *testing.T) {
	if Normalize(nil) != nil || Normalize([]float32{0, 0, 0}) != nil {
		t.Fatal("expected nil for empty/zero vectors")
	}
	n := Normalize([]float32{3, 4})
	if math.Abs(float64(n[0])-0.6) > 1e-6 || math.Abs(float64(n[1])-0.8) > 1e-6 {
		t.Fatalf("unexpected normalize: %v", n)
	}
	if got := Cosine([]float32{1, 0}, []float32{1, 0}); math.Abs(got-1) > 1e-6 {
		t.Fatalf("identical cosine = %v", got)
	}
	if got := Cosine([]float32{1, 0}, []float32{0, 1}); math.Abs(got) > 1e-6 {
		t.Fatalf("orthogonal cosine = %v", got)
	}
	if got := Cosine([]float32{1, 0}, []float32{-1, 0}); math.Abs(got+1) > 1e-6 {
		t.Fatalf("opposite cosine = %v", got)
	}
	if got := Cosine([]float32{1, 0}, []float32{1, 0, 0}); got != 0 {
		t.Fatalf("mismatched len cosine = %v", got)
	}
}

func TestAggregateClips(t *testing.T) {
	cfg := DefaultAggregateConfig()

	// Clean cluster with one bad outlier clip: outlier dropped, not contaminated.
	res := AggregateClips([][]float32{
		{1.0, 0.05, 0},
		{1.0, -0.05, 0},
		{1.0, 0.02, 0},
		{0.0, 0.0, 1.0}, // outlier
	}, cfg)
	if res.Contaminated {
		t.Fatalf("unexpected contamination on 3/4 agreement: %+v", res)
	}
	if res.Inliers != 3 || res.Total != 4 {
		t.Fatalf("inliers=%d total=%d, want 3/4", res.Inliers, res.Total)
	}
	if Cosine(res.Vector, []float32{1, 0, 0}) < 0.99 {
		t.Fatalf("aggregated vector drifted: %v", res.Vector)
	}

	// 50/50 merged speaker: must be flagged as contaminated.
	merged := AggregateClips([][]float32{
		{1, 0, 0, 0},
		{1, 0.05, 0, 0},
		{0, 0, 1, 0},
		{0, 0, 1, 0.05},
	}, cfg)
	if !merged.Contaminated {
		t.Fatalf("expected 50/50 split to be flagged contaminated: %+v", merged)
	}
}

func TestLibraryLifecycleAndMultiPrototypeEnroll(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, PeopleFile)

	lib, err := LoadLibrary(path)
	if err != nil {
		t.Fatalf("LoadLibrary missing: %v", err)
	}
	anna, err := lib.AddPerson(" Anna  Schmidt ", false)
	if err != nil {
		t.Fatalf("AddPerson: %v", err)
	}
	if anna.Name != "Anna Schmidt" {
		t.Fatalf("normalized name = %q", anna.Name)
	}
	if _, err := lib.AddPerson("anna schmidt", false); !errors.Is(err, ErrDuplicateName) {
		t.Fatalf("expected ErrDuplicateName, got %v", err)
	}
	bob, err := lib.AddPerson("Bob", false)
	if err != nil {
		t.Fatalf("AddPerson Bob: %v", err)
	}
	if err := lib.RenamePerson(bob.ID, "ANNA SCHMIDT"); !errors.Is(err, ErrDuplicateName) {
		t.Fatalf("expected ErrDuplicateName on rename, got %v", err)
	}

	// Enroll first fingerprint.
	added, _, err := lib.Enroll(anna.ID, Fingerprint{
		ModelID:   "m1",
		Vector:    []float32{1, 0, 0},
		SessionID: "sess-1",
		Track:     "them",
		Speaker:   1,
	}, 0.80, 3)
	if err != nil || !added {
		t.Fatalf("first enroll: added=%v err=%v", added, err)
	}

	// Near-identical vector should NOT add a duplicate fingerprint.
	added, maxSim, err := lib.Enroll(anna.ID, Fingerprint{
		ModelID:   "m1",
		Vector:    []float32{0.99, 0.14, 0},
		SessionID: "sess-2",
		Track:     "them",
		Speaker:   2,
	}, 0.80, 3)
	if err != nil || added || maxSim < 0.95 {
		t.Fatalf("redundant enroll: added=%v maxSim=%v err=%v", added, maxSim, err)
	}

	// Distinct acoustic condition (< 0.80) SHOULD add a second fingerprint.
	added, _, err = lib.Enroll(anna.ID, Fingerprint{
		ModelID:   "m1",
		Vector:    []float32{0.6, 0.8, 0},
		SessionID: "sess-3",
		Track:     "them",
		Speaker:   1,
	}, 0.80, 3)
	if err != nil || !added {
		t.Fatalf("novel enroll: added=%v err=%v", added, err)
	}
	if len(lib.ByID(anna.ID).Fingerprints) != 2 {
		t.Fatalf("fingerprints = %d, want 2", len(lib.ByID(anna.ID).Fingerprints))
	}

	// UnlinkSession must keep the fingerprints while clearing SessionID.
	if n := lib.UnlinkSession("sess-1"); n != 1 {
		t.Fatalf("UnlinkSession = %d, want 1", n)
	}
	if len(lib.ByID(anna.ID).Fingerprints) != 2 || lib.ByID(anna.ID).Fingerprints[0].SessionID != "" {
		t.Fatalf("expected fingerprint preserved with empty SessionID: %+v", lib.ByID(anna.ID).Fingerprints)
	}

	// RemoveBySlot removes only the matching slot.
	if n := lib.RemoveBySlot("sess-3", "them", 1); n != 1 {
		t.Fatalf("RemoveBySlot = %d, want 1", n)
	}
	if len(lib.ByID(anna.ID).Fingerprints) != 1 {
		t.Fatalf("fingerprints after RemoveBySlot = %d, want 1", len(lib.ByID(anna.ID).Fingerprints))
	}

	// Cap eviction: max 2 per person.
	for i, vec := range [][]float32{{0, 1, 0}, {0, 0, 1}} {
		_, _, err := lib.Enroll(anna.ID, Fingerprint{
			ModelID:   "m1",
			Vector:    vec,
			CreatedAt: time.Now().Add(time.Duration(i+1) * time.Minute),
		}, 0.80, 2)
		if err != nil {
			t.Fatalf("cap enroll %d: %v", i, err)
		}
	}
	if got := len(lib.ByID(anna.ID).Fingerprints); got != 2 {
		t.Fatalf("capped fingerprints = %d, want 2", got)
	}

	// Individual fingerprint delete & persistence roundtrip.
	fpID := lib.ByID(anna.ID).Fingerprints[0].ID
	if err := lib.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reloaded, err := LoadLibrary(path)
	if err != nil {
		t.Fatalf("LoadLibrary: %v", err)
	}
	if !reloaded.DeleteFingerprint(anna.ID, fpID) {
		t.Fatal("DeleteFingerprint failed")
	}
	if len(reloaded.ByID(anna.ID).Fingerprints) != 1 {
		t.Fatalf("remaining fingerprints = %d, want 1", len(reloaded.ByID(anna.ID).Fingerprints))
	}
	if !reloaded.DeletePerson(bob.ID) || reloaded.ByID(bob.ID) != nil {
		t.Fatal("DeletePerson failed")
	}
}

func TestMatchSession(t *testing.T) {
	lib := NewLibrary()
	anna, _ := lib.AddPerson("Anna", false)
	bob, _ := lib.AddPerson("Bob", false)
	carol, _ := lib.AddPerson("Carol", false)

	_, _, _ = lib.Enroll(anna.ID, Fingerprint{ModelID: "m1", Vector: []float32{1, 0, 0, 0}}, 0.8, 16)
	_, _, _ = lib.Enroll(bob.ID, Fingerprint{ModelID: "m1", Vector: []float32{0, 1, 0, 0}}, 0.8, 16)
	_, _, _ = lib.Enroll(carol.ID, Fingerprint{ModelID: "m1", Vector: []float32{0, 0, 1, 0}}, 0.8, 16)

	cfg := DefaultMatchConfig("m1")
	cfg.AutoThreshold = 0.75
	cfg.AutoMargin = 0.08
	cfg.SuggestThreshold = 0.50
	cfg.SuggestMargin = 0.04
	cfg.SplitThreshold = 0.75
	cfg.MinMatchSpeech = 6.0

	inputs := []SpeakerInput{
		// 1: Clear Anna (Auto)
		{Track: "them", Speaker: 1, Vector: []float32{0.95, 0.10, 0, 0}, SpeechSec: 20},
		// 2: Moderate Bob (Suggest)
		{Track: "them", Speaker: 2, Vector: []float32{0.10, 0.60, 0, 0.79}, SpeechSec: 15},
		// 3: Contaminated Carol (blocked from Auto, downgraded to Suggest)
		{Track: "them", Speaker: 3, Vector: []float32{0, 0, 0.95, 0.10}, SpeechSec: 20, Contaminated: true},
		// 4: Unknown person
		{Track: "them", Speaker: 4, Vector: []float32{0, 0, 0, 1}, SpeechSec: 20},
		// 5: Split Anna on same track above SplitThreshold (Auto)
		{Track: "them", Speaker: 5, Vector: []float32{0.92, 0, 0.10, 0}, SpeechSec: 12},
	}

	res := MatchSession(inputs, lib, nil, cfg)
	if len(res) != len(inputs) {
		t.Fatalf("results = %d", len(res))
	}
	if res[0].Decision != DecisionAuto || res[0].Best == nil || res[0].Best.PersonID != anna.ID {
		t.Fatalf("speaker 1 got %+v", res[0])
	}
	if res[1].Decision != DecisionSuggest || res[1].Best == nil || res[1].Best.PersonID != bob.ID {
		t.Fatalf("speaker 2 got %+v", res[1])
	}
	if res[2].Decision != DecisionSuggest || !res[2].Contaminated {
		t.Fatalf("speaker 3 contaminated should not auto-tag: %+v", res[2])
	}
	if res[3].Decision != DecisionUnknown || res[3].Best != nil {
		t.Fatalf("speaker 4 should be unknown: %+v", res[3])
	}
	if res[4].Decision != DecisionAuto || res[4].Best == nil || res[4].Best.PersonID != anna.ID {
		t.Fatalf("speaker 5 split Anna should still auto-match: %+v", res[4])
	}
}

func TestExtractSoloSpansAndRMS(t *testing.T) {
	cfg := DefaultClipConfig()
	turns := []Span{
		// 20 s monologue interrupted briefly at 9.0..9.2 s by speaker B.
		{Speaker: "A", Start: 0, End: 20 * time.Second},
		{Speaker: "B", Start: 9 * time.Second, End: 9200 * time.Millisecond},
	}
	spans := ExtractSoloSpans(turns, "A", 0, 25*time.Second, cfg)
	// Margin 0.5 s around B leaves [0..8.5s] and [9.7s..20s] (10.3 s -> split into 8s + 2.3s).
	if len(spans) != 3 {
		t.Fatalf("got %d spans, want 3: %+v", len(spans), spans)
	}
	if spans[0].End-spans[0].Start != 8*time.Second || spans[1].End-spans[1].Start != 8*time.Second {
		t.Fatalf("unexpected span lengths: %+v", spans)
	}
	for _, sp := range spans {
		if sp.End > 8500*time.Millisecond && sp.Start < 9700*time.Millisecond {
			t.Fatalf("span overlaps margin around B: %+v", sp)
		}
	}

	if ClipRMS(nil) != 0 || ClipRMS([]float32{0, 0, 0}) != 0 {
		t.Fatal("expected 0 RMS for silence")
	}
	if r := ClipRMS([]float32{0.5, -0.5}); math.Abs(r-0.5) > 1e-6 {
		t.Fatalf("ClipRMS = %v, want 0.5", r)
	}
	if pLow, pAuto := LikelihoodPercent(0.30), LikelihoodPercent(0.70); pLow >= 25 || pAuto < 80 {
		t.Fatalf("unexpected calibrated likelihoods: 0.30->%d%%, 0.70->%d%%", pLow, pAuto)
	}
}
