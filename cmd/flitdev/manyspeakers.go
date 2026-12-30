package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/motivated2die/flit/internal/audio/wav"
	"github.com/motivated2die/flit/internal/download"
	"github.com/motivated2die/flit/internal/eval"
)

// Meetings with more than four people (docs/testing/test-data.md), for
// diarization models that go beyond four speakers:
//
//	notsofar-<id>       real meetings of 5-7 people, everyone's headset mixed, as a call delivers it
//	notsofar-<id>-room  the same meetings through one conference-room microphone
//	de-synth-8spk       synthetic German meeting, 1 Me and 7 Them
const (
	notsofarBase        = "https://huggingface.co/datasets/microsoft/NOTSOFAR/resolve/ba8fd0f034ce185fe4d24f47e53b4b8194795f07/benchmark-datasets/eval_set/240825.1_eval_full_with_GT/MTG/"
	notsofarAttribution = "NOTSOFAR-1 Recorded Meeting Dataset (Vinnikov et al., 2024, Microsoft), https://huggingface.co/datasets/microsoft/NOTSOFAR — CC BY 4.0."
	notsofarRoomMic     = "sc_plaza_0/ch0.wav"
)

// Two meetings each of 5, 6 and 7 people: one with natural turn-taking, one
// recorded with deliberate overlaps or short turns.
var notsofarMeetings = []string{"32040", "32048", "32180", "32185", "32100", "32107"}

func fetchManySpeakers(ctx context.Context, root string) error {
	out := filepath.Join(root, "testdata", "meetings")
	for _, id := range notsofarMeetings {
		if err := buildNotsofar(ctx, root, out, id); err != nil {
			return fmt.Errorf("NOTSOFAR %s: %w", id, err)
		}
	}
	if err := buildGermanEight(ctx, root, out); err != nil {
		return fmt.Errorf("German 8-speaker meeting: %w", err)
	}
	return nil
}

type notsofarSegment struct {
	Speaker string  `json:"speaker_id"`
	Wav     string  `json:"ct_wav_file_name"`
	Start   float64 `json:"start_time"`
	End     float64 `json:"end_time"`
	Text    string  `json:"text"`
}

// notsofarTag matches the transcript's markers (<ST/>, <FILL/>, <PName>…).
var notsofarTag = regexp.MustCompile(`<[^>]*>`)

func buildNotsofar(ctx context.Context, root, out, id string) error {
	cache := filepath.Join(root, ".cache", "notsofar", "MTG_"+id)
	fetch := func(name string) error {
		dest := filepath.Join(cache, filepath.FromSlash(name))
		if _, err := os.Stat(dest); err == nil {
			return nil
		}
		return client.Get(ctx, download.File{URL: notsofarBase + "MTG_" + id + "/" + name, Dest: dest}, nil)
	}
	if err := fetch("gt_transcription.json"); err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(cache, "gt_transcription.json"))
	if err != nil {
		return err
	}
	var gt []notsofarSegment
	if err := json.Unmarshal(b, &gt); err != nil {
		return err
	}
	sort.SliceStable(gt, func(i, j int) bool { return gt[i].Start < gt[j].Start })
	files := map[string]bool{notsofarRoomMic: true}
	var segs []eval.ReferenceSegment
	var turns []eval.Turn
	for _, s := range gt {
		files[s.Wav] = true
		start, end := secs(s.Start), secs(s.End)
		turns = append(turns, eval.Turn{Speaker: s.Speaker, Start: start, Duration: end - start})
		if text := strings.Join(strings.Fields(notsofarTag.ReplaceAllString(s.Text, " ")), " "); text != "" {
			segs = append(segs, eval.ReferenceSegment{Speaker: s.Speaker, Start: start, End: end, Text: text})
		}
	}
	names := make([]string, 0, len(files))
	for f := range files {
		names = append(names, f)
	}
	sort.Strings(names)
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, f := range names {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = fetch(f) }()
	}
	wg.Wait()
	var headsets [][]float32
	var room []float32
	for i, f := range names {
		if errs[i] != nil {
			return errs[i]
		}
		a, err := wav.ReadFile(filepath.Join(cache, filepath.FromSlash(f)))
		if err != nil {
			return err
		}
		if a.SampleRate != 16000 || a.Channels != 1 {
			return fmt.Errorf("%s: %+v", f, a.Format)
		}
		if f == notsofarRoomMic {
			room = a.Samples
		} else {
			headsets = append(headsets, a.Samples)
		}
	}
	var speakers []eval.Speaker
	for i, s := range firstAppearance(segs, "") {
		speakers = append(speakers, eval.Speaker{ID: s, Track: "them", Label: fmt.Sprintf("Them %d", i+1)})
	}
	for _, v := range []struct {
		suffix, desc string
		pcm          []float32
	}{
		{"", "All headsets mixed (not gated: each also hears the room).", sum(headsets...)},
		{"-room", "One single-channel conference-room microphone (" + notsofarRoomMic + ").", room},
	} {
		m := eval.Manifest{
			Name:        "notsofar-" + id + v.suffix,
			Description: fmt.Sprintf("Real English meeting of %d people in one room; everyone is on the meeting track, there is no Me. %s", len(speakers), v.desc),
			Language:    "en", Source: "NOTSOFAR-1 eval set, MTG_" + id, License: "CC BY 4.0", Attribution: notsofarAttribution,
			Seconds:  float64(len(v.pcm)) / 16000,
			Tracks:   map[string]string{"them": "them.wav"},
			Speakers: speakers, Segments: segs,
		}
		if err := writeMeeting(filepath.Join(out, m.Name), m, map[string][]float32{"them": v.pcm}, turns); err != nil {
			return err
		}
		fmt.Printf("  %s: %.0f s, %d people, %d reference segments\n", m.Name, m.Seconds, len(speakers), len(segs))
	}
	return nil
}

// buildGermanEight assembles a German meeting of 8 people, 4 turns each.
func buildGermanEight(ctx context.Context, root, out string) error {
	const people, turnsEach = 8, 4
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		return fmt.Errorf("ffmpeg is needed for German Opus clips: %w", err)
	}
	cache := filepath.Join(root, ".cache", "mls-de")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return err
	}
	rows, err := mlsGermanRowsN(ctx, 800)
	if err != nil {
		return err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	bySpeaker := map[string][]mlsRow{}
	for _, r := range rows {
		if len(r.Audio) > 0 && len(bySpeaker[r.Speaker]) < turnsEach {
			bySpeaker[r.Speaker] = append(bySpeaker[r.Speaker], r)
		}
	}
	var ids []string
	for s, list := range bySpeaker {
		if len(list) == turnsEach {
			ids = append(ids, s)
		}
	}
	sort.Strings(ids)
	if len(ids) < people {
		return fmt.Errorf("only %d speakers with %d utterances", len(ids), turnsEach)
	}
	return assembleGermanMeeting(ctx, ffmpeg, cache, out, "de-synth-8spk",
		"Synthetic German meeting of 8 people (Multilingual LibriSpeech German): Me = one speaker; Them = the other seven. References are exact.",
		ids[:people], bySpeaker, 211)
}
