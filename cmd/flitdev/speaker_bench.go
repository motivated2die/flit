package main

import (
	"archive/tar"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/motivated2die/flit/internal/audio/wav"
	"github.com/motivated2die/flit/internal/download"
	"github.com/motivated2die/flit/internal/engine/tcpp"
	"github.com/motivated2die/flit/internal/eval"
	"github.com/motivated2die/flit/internal/speakerid"
	"github.com/motivated2die/flit/internal/transcript"
)

const (
	sherpaVersion     = "v2.0.3"
	sherpaBundleName  = "sherpa-onnx-v2.0.3-win-x64-shared-MT-Release-no-tts-lib.tar.bz2"
	sherpaBundleURL   = "https://github.com/k2-fsa/sherpa-onnx/releases/download/" + sherpaVersion + "/" + sherpaBundleName
	sherpaBundleSize  = 8307815
	sherpaBundleHash  = "06bfa330d96cba1963fc7f43df1049db785e0662724a15ff8eb8467d3086db16"
	sherpaExtractedAt = "sherpa-onnx-v2.0.3-win-x64-shared-MT-Release-no-tts-lib"
)

type speakerModelSpec struct {
	ID      string
	Name    string
	File    string
	URL     string
	Size    int64
	SHA256  string
	License string
}

var speakerModelCandidates = []speakerModelSpec{
	{
		ID:      "wespeaker-resnet34-lm",
		Name:    "WeSpeaker ResNet34-LM",
		File:    "wespeaker_en_voxceleb_resnet34_LM.onnx",
		URL:     "https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/wespeaker_en_voxceleb_resnet34_LM.onnx",
		Size:    26530550,
		SHA256:  "e9848563da86f263117134dfd7ad63c92355b37de492b55e325400c9d9c39012",
		License: "Apache-2.0",
	},
	{
		ID:      "3dspeaker-campplus-en",
		Name:    "3D-Speaker CAM++ (VoxCeleb)",
		File:    "3dspeaker_speech_campplus_sv_en_voxceleb_16k.onnx",
		URL:     "https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/3dspeaker_speech_campplus_sv_en_voxceleb_16k.onnx",
		Size:    29596979,
		SHA256:  "98daf9bcf1c8abf3db374fec4c27a5eda7c58705bb3f180d057b085a72a88bb5",
		License: "Apache-2.0",
	},
	{
		ID:      "wespeaker-campplus-lm",
		Name:    "WeSpeaker CAM++-LM",
		File:    "wespeaker_en_voxceleb_CAM++_LM.onnx",
		URL:     "https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/wespeaker_en_voxceleb_CAM%2B%2B_LM.onnx",
		Size:    29281639,
		SHA256:  "231fe146b6ee64ffc39042e9953a1640fa3bd28c043ff3fcf0ea619e3aacb7ae",
		License: "Apache-2.0",
	},
	{
		ID:      "3dspeaker-eres2net-en",
		Name:    "3D-Speaker ERes2Net (VoxCeleb)",
		File:    "3dspeaker_speech_eres2net_sv_en_voxceleb_16k.onnx",
		URL:     "https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/3dspeaker_speech_eres2net_sv_en_voxceleb_16k.onnx",
		Size:    26485264,
		SHA256:  "c4947caf150b8502fdd75bbe4089b971ab1ec42e90ee3ba547faca2cde44d9ee",
		License: "Apache-2.0",
	},
	{
		ID:      "nemo-titanet-small",
		Name:    "NVIDIA NeMo TitaNet-Small",
		File:    "nemo_en_titanet_small.onnx",
		URL:     "https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/nemo_en_titanet_small.onnx",
		Size:    40257283,
		SHA256:  "ad4a1802485d8b34c722d2a9d04249662f2ece5d28a7a039063ca22f515a789e",
		License: "CC-BY-4.0",
	},
}

func speakerEngineDir(root string) string {
	return filepath.Join(root, ".cache", "speaker-engine", sherpaExtractedAt, "lib")
}

func speakerModelsDir(root string) string {
	return filepath.Join(root, ".cache", "speaker-models")
}

func fetchSpeakerModels(ctx context.Context, root string) error {
	fmt.Printf("speaker-engine: sherpa-onnx %s\n", sherpaVersion)
	bundle := filepath.Join(root, ".cache", "speaker-engine", sherpaBundleName)
	if err := get(ctx, download.File{URL: sherpaBundleURL, Dest: bundle, SHA256: sherpaBundleHash, Size: sherpaBundleSize}); err != nil {
		return err
	}
	dllDir := speakerEngineDir(root)
	if err := extractSherpaDLLs(bundle, dllDir); err != nil {
		return err
	}
	fmt.Printf("  DLLs ready in %s\n", dllDir)

	mDir := speakerModelsDir(root)
	for _, m := range speakerModelCandidates {
		dest := filepath.Join(mDir, m.File)
		fmt.Printf("model %s (%s, %s)\n", m.ID, mb(m.Size), m.License)
		if err := get(ctx, download.File{URL: m.URL, Dest: dest, SHA256: m.SHA256, Size: m.Size}); err != nil {
			return err
		}
		if h, err := fileSHA256(dest); err == nil {
			fmt.Printf("  sha256: %s\n", h)
		}
	}
	return nil
}

func extractSherpaDLLs(bundlePath, outDir string) error {
	want := map[string]bool{
		"sherpa-onnx-c-api.dll":            true,
		"onnxruntime.dll":                  true,
		"onnxruntime_providers_shared.dll": true,
	}
	allPresent := true
	for name := range want {
		if st, err := os.Stat(filepath.Join(outDir, name)); err != nil || st.Size() == 0 {
			allPresent = false
			break
		}
	}
	if allPresent {
		return nil
	}
	f, err := os.Open(bundlePath)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	tr := tar.NewReader(bzip2.NewReader(f))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		base := strings.ToLower(path.Base(h.Name))
		if !want[base] {
			continue
		}
		dest := filepath.Join(outDir, base)
		tmp := dest + ".tmp"
		w, err := os.Create(tmp)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, io.LimitReader(tr, 200<<20))
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, dest); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	return nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// --- Cross-meeting test datasets (flitdev speaker-data) ---------------------

func fetchSpeakerData(ctx context.Context, root string) error {
	out := filepath.Join(root, "testdata", "meetings")
	amiList := []amiSpec{
		amiSpecFor("IS1009b", amiIS1009Speakers, false, nil),
		amiSpecFor("IS1009c", amiIS1009Speakers, false, nil),
		amiSpecFor("IS1009d", amiIS1009Speakers, false, nil),
		amiSpecFor("ES2004a", amiES2004Speakers, false, nil),
		amiSpecFor("ES2004b", amiES2004Speakers, false, nil),
	}
	for _, spec := range amiList {
		if _, err := os.Stat(filepath.Join(out, "ami-"+spec.id, "meeting.json")); err == nil {
			fmt.Printf("  ami-%s: already built\n", spec.id)
			continue
		}
		if err := buildAMISpec(ctx, root, out, spec); err != nil {
			return fmt.Errorf("AMI %s: %w", spec.id, err)
		}
	}
	if err := buildGermanCrossMeetings(ctx, root, out); err != nil {
		return fmt.Errorf("German cross-meetings: %w", err)
	}
	fmt.Println("cross-meeting test data ready in", out)
	return nil
}

func buildGermanCrossMeetings(ctx context.Context, root, out string) error {
	if _, err1 := os.Stat(filepath.Join(out, "de-synth-4spk-b", "meeting.json")); err1 == nil {
		if _, err2 := os.Stat(filepath.Join(out, "de-synth-impostors", "meeting.json")); err2 == nil {
			fmt.Println("  de-synth-4spk-b & de-synth-impostors: already built")
			return nil
		}
	}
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
		if len(r.Audio) > 0 {
			bySpeaker[r.Speaker] = append(bySpeaker[r.Speaker], r)
		}
	}

	// 1. de-synth-4spk-b: held-out utterances [5..9] of the same 4 speakers.
	if _, err := os.Stat(filepath.Join(out, "de-synth-4spk-b", "meeting.json")); err != nil {
		chosen := map[string][]mlsRow{}
		for _, spk := range deSpeakers {
			list := bySpeaker[spk]
			if len(list) < 2*deTurnsPerPerson {
				return fmt.Errorf("speaker %s only has %d utterances, need %d for held-out session", spk, len(list), 2*deTurnsPerPerson)
			}
			chosen[spk] = list[deTurnsPerPerson : 2*deTurnsPerPerson]
		}
		if err := assembleGermanMeeting(ctx, ffmpeg, cache, out, "de-synth-4spk-b",
			"Second synthetic German meeting using held-out utterances (indices 5-9) of the same 4 speakers as de-synth-4spk.",
			deSpeakers, chosen, 99); err != nil {
			return err
		}
	}

	// 2. de-synth-impostors: 4 completely unseen German speakers.
	if _, err := os.Stat(filepath.Join(out, "de-synth-impostors", "meeting.json")); err != nil {
		known := map[string]bool{}
		for _, s := range deSpeakers {
			known[s] = true
		}
		var candSpk []string
		for spk, list := range bySpeaker {
			if !known[spk] && len(list) >= deTurnsPerPerson {
				candSpk = append(candSpk, spk)
			}
		}
		sort.Strings(candSpk)
		if len(candSpk) < 4 {
			return fmt.Errorf("found only %d unseen German speakers with >= %d utterances", len(candSpk), deTurnsPerPerson)
		}
		impSpeakers := candSpk[:4]
		chosen := map[string][]mlsRow{}
		for _, spk := range impSpeakers {
			chosen[spk] = bySpeaker[spk][:deTurnsPerPerson]
		}
		if err := assembleGermanMeeting(ctx, ffmpeg, cache, out, "de-synth-impostors",
			"Synthetic German impostor meeting of 4 unseen speakers from Multilingual LibriSpeech German.",
			impSpeakers, chosen, 137); err != nil {
			return err
		}
	}
	return nil
}

func mlsGermanRowsN(ctx context.Context, limit int) ([]mlsRow, error) {
	var rows []mlsRow
	for off := 0; off < limit; off += 100 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf(mlsRows, off), nil)
		req.Header.Set("User-Agent", "flitdev")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		var page struct {
			Rows []struct {
				Row mlsRow `json:"row"`
			} `json:"rows"`
		}
		err = json.NewDecoder(resp.Body).Decode(&page)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		for _, r := range page.Rows {
			rows = append(rows, r.Row)
		}
		if len(page.Rows) < 100 {
			break
		}
	}
	return rows, nil
}

func assembleGermanMeeting(ctx context.Context, ffmpeg, cache, out, name, desc string, spkOrder []string, bySpeaker map[string][]mlsRow, seed int64) error {
	clips := map[string][]float32{}
	for _, spk := range spkOrder {
		for _, r := range bySpeaker[spk] {
			pcm, err := mlsClip(ctx, ffmpeg, cache, r)
			if err != nil {
				return err
			}
			clips[r.ID] = normalize(pcm, 0.07)
		}
	}
	rng := rand.New(rand.NewSource(seed))
	var queue []mlsRow
	for _, spk := range spkOrder {
		queue = append(queue, bySpeaker[spk]...)
	}
	rng.Shuffle(len(queue), func(i, j int) { queue[i], queue[j] = queue[j], queue[i] })
	order := noRepeats(queue, rng)

	const rate = 16000
	at := int(0.5 * rate)
	type placed struct {
		row        mlsRow
		start, end int
	}
	var turns []placed
	prevEnd := at
	for i, r := range order {
		start := prevEnd + int((0.25+rng.Float64()*0.95)*rate)
		if i > 0 && rng.Float64() < 0.125 {
			start = prevEnd - rate/2
		}
		end := start + len(clips[r.ID])
		turns = append(turns, placed{r, start, end})
		prevEnd = max(prevEnd, end)
	}
	n := prevEnd + rate/2
	me, them := make([]float32, n), make([]float32, n)
	for _, t := range turns {
		dst := them
		if t.row.Speaker == spkOrder[0] {
			dst = me
		}
		for i, v := range clips[t.row.ID] {
			dst[t.start+i] += v
		}
	}
	mix := sum(me, them)
	bleed := addBleed(me, them, rate)

	speakers := []eval.Speaker{{ID: spkOrder[0], Track: "me", Label: "Me"}}
	var segs []eval.ReferenceSegment
	var rttm []eval.Turn
	label := map[string]string{}
	for _, t := range turns {
		spk := t.row.Speaker
		if spk != spkOrder[0] && label[spk] == "" {
			label[spk] = fmt.Sprintf("Them %d", len(label)+1)
			speakers = append(speakers, eval.Speaker{ID: spk, Track: "them", Label: label[spk]})
		}
		start, end := time.Duration(t.start)*time.Second/rate, time.Duration(t.end)*time.Second/rate
		segs = append(segs, eval.ReferenceSegment{Speaker: spk, Start: start, End: end, Text: t.row.Transcript})
		rttm = append(rttm, eval.Turn{Speaker: spk, Start: start, Duration: end - start})
	}
	m := eval.Manifest{
		Name: name, Description: desc, Language: "de",
		Source: "Multilingual LibriSpeech, German, 1-hour subset", License: "CC BY 4.0", Attribution: mlsAttribution,
		Seconds:  float64(n) / rate,
		Tracks:   map[string]string{"me": "me.wav", "them": "them.wav", "mix": "mix.wav", "me-bleed": "me-bleed.wav"},
		Speakers: speakers, Segments: segs,
	}
	if err := writeMeeting(filepath.Join(out, name), m, map[string][]float32{"me": me, "them": them, "mix": mix, "me-bleed": bleed}, rttm); err != nil {
		return err
	}
	fmt.Printf("  %s: %.0f s, %d turns\n", name, m.Seconds, len(turns))
	return nil
}

// --- Benchmark Harness (flitdev speaker-bench) ------------------------------

type benchMeeting struct {
	name  string
	dir   string
	meta  eval.Manifest
	rttm  []eval.Turn
	me    []float32
	them  []float32
	mix   []float32
	diarT []transcript.Turn // Sortformer turns on them.wav
	diarM []transcript.Turn // Sortformer turns on mix.wav (via AssignMicSpeakers)
}

type benchClip struct {
	pcm      []float32
	duration time.Duration
}

type speakerSample struct {
	speakerID string
	speechSec float64
	res       speakerid.AggregateResult
}

func runSpeakerBench(ctx context.Context, root string, args []string) error {
	fs := flag.NewFlagSet("speaker-bench", flag.ContinueOnError)
	threads := fs.Int("threads", 4, "inference threads per embedder")
	maxClips := fs.Int("clips", 6, "max solo clips per speaker")
	maxClipSec := fs.Float64("clip-sec", 8.0, "max seconds per solo clip")
	onlyModel := fs.String("model", "", "run only this model ID (optional)")
	skipDiarize := fs.Bool("no-diarize", false, "skip Sortformer E2E suites")
	verbose := fs.Bool("v", false, "print per-speaker diagnostic details")
	if err := fs.Parse(args); err != nil {
		return err
	}

	dllDir := speakerEngineDir(root)
	if _, err := os.Stat(filepath.Join(dllDir, "sherpa-onnx-c-api.dll")); err != nil {
		return fmt.Errorf("missing sherpa-onnx DLLs (run: go run ./cmd/flitdev speaker-models): %w", err)
	}

	meetingsDir := filepath.Join(root, "testdata", "meetings")
	needed := []string{"ami-IS1009a", "ami-IS1009b", "ami-IS1009c", "ami-IS1009d", "ami-ES2004a", "ami-ES2004b", "de-synth-4spk", "de-synth-4spk-b", "de-synth-impostors"}
	loaded := map[string]*benchMeeting{}
	for _, name := range needed {
		dir := filepath.Join(meetingsDir, name)
		bm, err := loadBenchMeeting(name, dir)
		if err != nil {
			return fmt.Errorf("load %s (run `go run ./cmd/flitdev testdata` and `speaker-data`): %w", name, err)
		}
		loaded[name] = bm
	}

	// Run or load cached Sortformer diarization for E2E suites.
	if !*skipDiarize {
		if err := ensureSortformerTurns(root, loaded); err != nil {
			fmt.Printf("warning: Sortformer E2E skipped (%v)\n", err)
			*skipDiarize = true
		}
	}

	var specs []speakerModelSpec
	for _, m := range speakerModelCandidates {
		if *onlyModel != "" && m.ID != *onlyModel {
			continue
		}
		p := filepath.Join(speakerModelsDir(root), m.File)
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("missing model %s (run: go run ./cmd/flitdev speaker-models): %w", m.File, err)
		}
		specs = append(specs, m)
	}

	maxClipDur := time.Duration(*maxClipSec * float64(time.Second))
	type modelSummary struct {
		id, name                string
		sizeMB                  float64
		dim                     int
		clipMs                  float64
		enEER, enTAR0           float64
		deEER, deTAR0           float64
		sfThemTop1, sfThemTotal int
		sfThemEER               float64
		sfMixTop1, sfMixTotal   int
		sfMixEER                float64
		shift1Min, shift2Min    float64
		shift2ImpMax            float64
		cleanFlag, cleanTot     int
		mergeFlag, mergeTot     int
	}
	var summaries []modelSummary

	for _, m := range specs {
		fmt.Printf("\n====================================================================\n")
		fmt.Printf("MODEL: %s (%s, %.1f MB, %s)\n", m.Name, m.ID, float64(m.Size)/1e6, m.License)
		fmt.Printf("====================================================================\n")

		emb, err := speakerid.OpenEmbedder(dllDir, filepath.Join(speakerModelsDir(root), m.File), *threads)
		if err != nil {
			return fmt.Errorf("%s: %w", m.ID, err)
		}
		fmt.Printf("Embedding dim: %d\n", emb.Dim())
		sumRow := modelSummary{id: m.ID, name: m.Name, sizeMB: float64(m.Size) / 1e6, dim: emb.Dim()}

		// 1. Same-recording temporal split (IS1009a & de-synth-4spk).
		runTemporalSplitBench(emb, loaded["ami-IS1009a"], *maxClips, maxClipDur)
		runTemporalSplitBench(emb, loaded["de-synth-4spk"], *maxClips, maxClipDur)

		// 2. Cross-meeting English (Oracle RTTM).
		enTrials, clipMs := runEnglishOracleBench(emb, m.ID, loaded, *maxClips, maxClipDur, *verbose)
		sumRow.clipMs = clipMs
		sumRow.enEER, sumRow.enTAR0 = summarizeTrials(enTrials)
		fmt.Printf("Avg inference time per clip: %.1f ms (CPU %d threads)\n", clipMs, *threads)
		printTrialSummary("EN Oracle Cross-Meeting (8-spk gallery)", enTrials)
		printOperatingSweep(enTrials)

		// 3. Cross-recording German (Oracle RTTM).
		deTrials := runGermanOracleBench(emb, m.ID, loaded, *maxClips, maxClipDur)
		sumRow.deEER, sumRow.deTAR0 = summarizeTrials(deTrials)
		printTrialSummary("DE Oracle Cross-Meeting", deTrials)

		// 4. End-to-End Sortformer Diarized (them.wav & mix.wav room-mic).
		if !*skipDiarize {
			sfRes := runSortformerE2EBench(emb, m.ID, loaded, *maxClips, maxClipDur)
			sumRow.sfThemTop1, sumRow.sfThemTotal, sumRow.sfThemEER = sfRes.themTop1, sfRes.themTot, sfRes.themEER
			sumRow.sfMixTop1, sumRow.sfMixTotal, sumRow.sfMixEER = sfRes.mixTop1, sfRes.mixTot, sfRes.mixEER
		}

		// 5. Acoustic shift & multi-fingerprint adaptation (T_novel).
		sumRow.shift1Min, sumRow.shift2Min, sumRow.shift2ImpMax = runAcousticShiftBench(emb, m.ID, loaded, *maxClips, maxClipDur)

		// 6. Contamination / merge guard.
		sumRow.cleanFlag, sumRow.cleanTot, sumRow.mergeFlag, sumRow.mergeTot = runContaminationBench(emb, loaded["ami-IS1009a"], loaded["ami-IS1009b"], *maxClips, maxClipDur)

		// 7. Optional private recording split check (prints numeric cosines only, zero PII).
		privDir := filepath.Join(root, "testdata", "private", "interview-2026-11-22")
		if _, err := os.Stat(filepath.Join(privDir, "them.wav")); err == nil {
			runPrivateSplitCheck(emb, privDir)
		}

		summaries = append(summaries, sumRow)
		emb.Close()
	}

	if len(summaries) > 1 {
		fmt.Printf("\n====================================================================\n")
		fmt.Printf("SIDE-BY-SIDE SUMMARY\n")
		fmt.Printf("====================================================================\n")
		fmt.Printf("| Model | Size | Dim | ms/clip | EN EER / TAR@0%% | DE EER / TAR@0%% | SF Them | SF Mix | Shift 1->2 min / imp | Merge Guard |\n")
		fmt.Printf("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
		for _, r := range summaries {
			fmt.Printf("| %s | %.1f MB | %d | %.1f | %.2f%% / %.0f%% | %.2f%% / %.0f%% | %d/%d (%.1f%% EER) | %d/%d (%.1f%% EER) | %.3f->%.3f / %.3f | %d/%d (fp %d/%d) |\n",
				r.id, r.sizeMB, r.dim, r.clipMs,
				100*r.enEER, 100*r.enTAR0, 100*r.deEER, 100*r.deTAR0,
				r.sfThemTop1, r.sfThemTotal, 100*r.sfThemEER,
				r.sfMixTop1, r.sfMixTotal, 100*r.sfMixEER,
				r.shift1Min, r.shift2Min, r.shift2ImpMax,
				r.mergeFlag, r.mergeTot, r.cleanFlag, r.cleanTot)
		}
	}
	return nil
}

func loadBenchMeeting(name, dir string) (*benchMeeting, error) {
	m, err := eval.Load(dir)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(dir, "reference.rttm"))
	if err != nil {
		return nil, err
	}
	rttm, err := eval.ReadRTTM(f)
	f.Close()
	if err != nil {
		return nil, err
	}
	me, err := wav.ReadFile(filepath.Join(dir, "me.wav"))
	if err != nil {
		return nil, err
	}
	them, err := wav.ReadFile(filepath.Join(dir, "them.wav"))
	if err != nil {
		return nil, err
	}
	mix, err := wav.ReadFile(filepath.Join(dir, "mix.wav"))
	if err != nil {
		return nil, err
	}
	return &benchMeeting{name: name, dir: dir, meta: m, rttm: rttm, me: me.Samples, them: them.Samples, mix: mix.Samples}, nil
}

func ensureSortformerTurns(root string, meetings map[string]*benchMeeting) error {
	cacheDir := filepath.Join(root, ".cache", "speaker-bench")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	var lib *tcpp.Lib
	var diar *tcpp.Diarizer
	loadDiar := func() error {
		if diar != nil {
			return nil
		}
		var err error
		lib, err = tcpp.Load(filepath.Join(root, "internal", "engine", "native", "files"), false)
		if err != nil {
			return err
		}
		m, err := lib.LoadModel(filepath.Join(root, "models", "sortformer-4spk-v2.1", "diar_streaming_sortformer_4spk-v2.1-Q8_0.gguf"), tcpp.BackendAuto)
		if err != nil {
			return err
		}
		diar, err = m.NewDiarizer(0)
		return err
	}
	defer func() {
		if diar != nil {
			diar.Close()
		}
	}()

	getOrRun := func(key string, pcm []float32) ([]transcript.Turn, error) {
		p := filepath.Join(cacheDir, key+".turns.json")
		if b, err := os.ReadFile(p); err == nil {
			var turns []transcript.Turn
			if json.Unmarshal(b, &turns) == nil {
				return turns, nil
			}
		}
		if err := loadDiar(); err != nil {
			return nil, err
		}
		fmt.Printf("  diarizing %s...\n", key)
		raw, err := diar.Run(pcm)
		if err != nil {
			return nil, err
		}
		turns := make([]transcript.Turn, len(raw))
		for i, r := range raw {
			turns[i] = transcript.Turn{
				Start:   time.Duration(r.T0) * time.Millisecond,
				End:     time.Duration(r.T1) * time.Millisecond,
				Speaker: r.Speaker,
			}
		}
		b, _ := json.Marshal(turns)
		_ = os.WriteFile(p, b, 0o644)
		return turns, nil
	}

	for name, bm := range meetings {
		var err error
		bm.diarT, err = getOrRun(name+"-them", bm.them)
		if err != nil {
			return err
		}
		bm.diarM, err = getOrRun(name+"-mix", bm.mix)
		if err != nil {
			return err
		}
	}
	return nil
}

// trackSpans converts turns on a track (or all tracks if track == "") into
// speakerid.Spans for solo clip extraction.
func trackSpans(bm *benchMeeting, track string) []speakerid.Span {
	allow := map[string]bool{}
	for _, sp := range bm.meta.Speakers {
		if track == "" || sp.Track == track {
			allow[sp.ID] = true
		}
	}
	var out []speakerid.Span
	for _, t := range bm.rttm {
		if allow[t.Speaker] {
			out = append(out, speakerid.Span{Speaker: t.Speaker, Start: t.Start, End: t.End()})
		}
	}
	return out
}

// extractSoloClips uses speakerid.ExtractSoloSpans and filters out silent/near-
// silent clips below MinRMS so up to maxClips active solo clips are embedded.
func extractSoloClips(pcm []float32, spans []speakerid.Span, targetSpeaker string, from, to time.Duration, n int, maxLen time.Duration) ([]benchClip, float64) {
	const rate = 16000
	var totalSpeech float64
	for _, sp := range spans {
		if sp.Speaker != targetSpeaker {
			continue
		}
		s, e := max(sp.Start, from), min(sp.End, to)
		if e > s {
			totalSpeech += (e - s).Seconds()
		}
	}
	cfg := speakerid.DefaultClipConfig()
	cfg.MaxClips = n
	cfg.MaxClip = maxLen
	cands := speakerid.ExtractSoloSpans(spans, targetSpeaker, from, to, cfg)
	var out []benchClip
	for _, c := range cands {
		a := max(0, int(c.Start.Seconds()*rate))
		b := min(len(pcm), int(c.End.Seconds()*rate))
		if b-a < int(cfg.MinClip.Seconds()*rate) {
			continue
		}
		slice := pcm[a:b]
		if speakerid.ClipRMS(slice) < cfg.MinRMS {
			continue
		}
		out = append(out, benchClip{pcm: slice, duration: c.End - c.Start})
		if len(out) >= n {
			break
		}
	}
	return out, totalSpeech
}

func embedSpeaker(emb *speakerid.Embedder, pcm []float32, spans []speakerid.Span, spk string, from, to time.Duration, maxClips int, maxLen time.Duration, timer *time.Duration, clipCount *int) speakerSample {
	clips, speech := extractSoloClips(pcm, spans, spk, from, to, maxClips, maxLen)
	var vecs [][]float32
	for _, c := range clips {
		t0 := time.Now()
		v, err := emb.Embed(c.pcm, 16000)
		if timer != nil {
			*timer += time.Since(t0)
			*clipCount++
		}
		if err == nil {
			vecs = append(vecs, v)
		}
	}
	res := speakerid.AggregateClips(vecs, speakerid.DefaultAggregateConfig())
	return speakerSample{speakerID: spk, speechSec: speech, res: res}
}

type trial struct {
	genuine bool
	score   float64
	margin  float64
}

func runTemporalSplitBench(emb *speakerid.Embedder, bm *benchMeeting, maxClips int, maxLen time.Duration) {
	half := time.Duration(bm.meta.Seconds/2) * time.Second
	full := time.Duration(bm.meta.Seconds) * time.Second
	enroll := map[string]speakerSample{}
	test := map[string]speakerSample{}
	for _, sp := range bm.meta.Speakers {
		pcm := bm.them
		if sp.Track == "me" {
			pcm = bm.me
		}
		spans := trackSpans(bm, sp.Track)
		enroll[sp.ID] = embedSpeaker(emb, pcm, spans, sp.ID, 0, half, maxClips, maxLen, nil, nil)
		test[sp.ID] = embedSpeaker(emb, pcm, spans, sp.ID, half, full, maxClips, maxLen, nil, nil)
	}
	var gen, imp []float64
	correct := 0
	for sid, ts := range test {
		if ts.res.Vector == nil {
			continue
		}
		bestID, bestSim := "", -1.0
		for eid, es := range enroll {
			if es.res.Vector == nil {
				continue
			}
			c := speakerid.Cosine(ts.res.Vector, es.res.Vector)
			if eid == sid {
				gen = append(gen, c)
			} else {
				imp = append(imp, c)
			}
			if c > bestSim {
				bestSim, bestID = c, eid
			}
		}
		if bestID == sid {
			correct++
		}
	}
	fmt.Printf("Temporal split %-16s: %d/%d top-1 | gen=[%.3f..%.3f] imp_max=%.3f\n",
		bm.name, correct, len(test), minVal(gen), maxVal(gen), maxVal(imp))
}

func runEnglishOracleBench(emb *speakerid.Embedder, modelID string, meetings map[string]*benchMeeting, maxClips int, maxLen time.Duration, verbose bool) ([]trial, float64) {
	var totalTime time.Duration
	var totalClips int

	extractAll := func(bm *benchMeeting) map[string]speakerSample {
		out := map[string]speakerSample{}
		full := time.Duration(bm.meta.Seconds) * time.Second
		for _, sp := range bm.meta.Speakers {
			pcm := bm.them
			if sp.Track == "me" {
				pcm = bm.me
			}
			spans := trackSpans(bm, sp.Track)
			sm := embedSpeaker(emb, pcm, spans, sp.ID, 0, full, maxClips, maxLen, &totalTime, &totalClips)
			if verbose {
				clips, _ := extractSoloClips(pcm, spans, sp.ID, 0, full, maxClips, maxLen)
				var rms float64
				var samp int
				for _, c := range clips {
					for _, x := range c.pcm {
						rms += float64(x) * float64(x)
						samp++
					}
				}
				if samp > 0 {
					rms = math.Sqrt(rms / float64(samp))
				}
				fmt.Printf("  [v] %s %-6s (%s): speech=%.1fs clips=%d inliers=%d/%d purity=%.3f rms=%.4f\n",
					bm.name, sp.ID, sp.Track, sm.speechSec, len(clips), sm.res.Inliers, sm.res.Total, sm.res.Purity, rms)
			}
			out[sp.ID] = sm
		}
		return out
	}

	isA := extractAll(meetings["ami-IS1009a"])
	isB := extractAll(meetings["ami-IS1009b"])
	isC := extractAll(meetings["ami-IS1009c"])
	isD := extractAll(meetings["ami-IS1009d"])
	esA := extractAll(meetings["ami-ES2004a"])
	esB := extractAll(meetings["ami-ES2004b"])

	// Combined 8-person gallery from IS1009a + ES2004a; test on IS1009b/c/d + ES2004b.
	lib := speakerid.NewLibrary()
	enrollMap := func(samples map[string]speakerSample) {
		for sid, sm := range samples {
			p, _, _ := lib.EnsurePerson(sid, false)
			_, _, _ = lib.Enroll(p.ID, speakerid.Fingerprint{
				ModelID:   modelID,
				Vector:    sm.res.Vector,
				SpeechSec: sm.speechSec,
				Purity:    sm.res.Purity,
			}, 0.80, 16)
		}
	}
	enrollMap(isA)
	enrollMap(esA)

	var trials []trial
	evalSet := func(tag string, samples map[string]speakerSample) {
		for sid, sm := range samples {
			if sm.res.Vector == nil {
				continue
			}
			var bestSame, bestOther float64 = -1, -1
			bestOtherName := ""
			for _, p := range lib.People {
				sc, ok := speakerid.ScorePerson(sm.res.Vector, p, modelID, speakerid.ScoreMax)
				if !ok {
					continue
				}
				if p.Name == sid {
					trials = append(trials, trial{genuine: true, score: sc})
					if sc > bestSame {
						bestSame = sc
					}
				} else {
					trials = append(trials, trial{genuine: false, score: sc})
					if sc > bestOther {
						bestOther = sc
						bestOtherName = p.Name
					}
				}
			}
			if verbose {
				fmt.Printf("  [v] match %-11s %-6s: self=%.3f best_other=%s(%.3f)\n", tag, sid, bestSame, bestOtherName, bestOther)
			}
		}
	}
	evalSet("ami-IS1009b", isB)
	evalSet("ami-IS1009c", isC)
	evalSet("ami-IS1009d", isD)
	evalSet("ami-ES2004b", esB)

	// Also add cross-series impostor trials (IS1009a-only gallery vs ES2004a/b).
	libIS := speakerid.NewLibrary()
	for sid, sm := range isA {
		p, _, _ := libIS.EnsurePerson(sid, false)
		_, _, _ = libIS.Enroll(p.ID, speakerid.Fingerprint{ModelID: modelID, Vector: sm.res.Vector}, 0.80, 16)
	}
	for _, impSet := range []map[string]speakerSample{esA, esB} {
		for _, sm := range impSet {
			for _, p := range libIS.People {
				sc, _ := speakerid.ScorePerson(sm.res.Vector, p, modelID, speakerid.ScoreMax)
				trials = append(trials, trial{genuine: false, score: sc})
			}
		}
	}

	avgMs := 0.0
	if totalClips > 0 {
		avgMs = float64(totalTime.Milliseconds()) / float64(totalClips)
	}
	return trials, avgMs
}

func runGermanOracleBench(emb *speakerid.Embedder, modelID string, meetings map[string]*benchMeeting, maxClips int, maxLen time.Duration) []trial {
	extract := func(bm *benchMeeting) map[string]speakerSample {
		out := map[string]speakerSample{}
		full := time.Duration(bm.meta.Seconds) * time.Second
		for _, sp := range bm.meta.Speakers {
			pcm := bm.them
			if sp.Track == "me" {
				pcm = bm.me
			}
			out[sp.ID] = embedSpeaker(emb, pcm, trackSpans(bm, sp.Track), sp.ID, 0, full, maxClips, maxLen, nil, nil)
		}
		return out
	}
	enr := extract(meetings["de-synth-4spk"])
	tst := extract(meetings["de-synth-4spk-b"])
	imp := extract(meetings["de-synth-impostors"])

	lib := speakerid.NewLibrary()
	for sid, sm := range enr {
		p, _, _ := lib.EnsurePerson(sid, false)
		_, _, _ = lib.Enroll(p.ID, speakerid.Fingerprint{ModelID: modelID, Vector: sm.res.Vector}, 0.80, 16)
	}
	var trials []trial
	for sid, sm := range tst {
		for _, p := range lib.People {
			sc, _ := speakerid.ScorePerson(sm.res.Vector, p, modelID, speakerid.ScoreMax)
			trials = append(trials, trial{genuine: p.Name == sid, score: sc})
		}
	}
	for _, sm := range imp {
		for _, p := range lib.People {
			sc, _ := speakerid.ScorePerson(sm.res.Vector, p, modelID, speakerid.ScoreMax)
			trials = append(trials, trial{genuine: false, score: sc})
		}
	}
	return trials
}

type sfBenchSummary struct {
	themTop1, themTot int
	themEER           float64
	mixTop1, mixTot   int
	mixEER            float64
}

func runSortformerE2EBench(emb *speakerid.Embedder, modelID string, meetings map[string]*benchMeeting, maxClips int, maxLen time.Duration) sfBenchSummary {
	var res sfBenchSummary
	// Convert diarized transcript.Turns to speakerid.Spans and map each cluster
	// to its dominant ground-truth RTTM speaker so we can score cluster purity
	// and cross-meeting attribution.
	diarizeSamples := func(bm *benchMeeting, pcm []float32, dTurns []transcript.Turn) (map[string]speakerSample, map[string]string, float64) {
		var spans []speakerid.Span
		bySpk := map[int]bool{}
		for _, dt := range dTurns {
			label := fmt.Sprintf("SPK_%d", dt.Speaker)
			spans = append(spans, speakerid.Span{Speaker: label, Start: dt.Start, End: dt.End})
			bySpk[dt.Speaker] = true
		}
		// Map each diarized cluster to dominant RTTM speaker by overlap duration.
		clusterToGT := map[string]string{}
		var puritySum float64
		var clusterCount int
		for spk := range bySpk {
			label := fmt.Sprintf("SPK_%d", spk)
			overlap := map[string]time.Duration{}
			var totalDur time.Duration
			for _, dt := range dTurns {
				if dt.Speaker != spk {
					continue
				}
				for _, rt := range bm.rttm {
					o := min(dt.End, rt.End()) - max(dt.Start, rt.Start)
					if o > 0 {
						overlap[rt.Speaker] += o
						totalDur += o
					}
				}
			}
			bestGT := ""
			var bestO time.Duration
			for gt, o := range overlap {
				if o > bestO {
					bestO, bestGT = o, gt
				}
			}
			if bestGT != "" {
				clusterToGT[label] = bestGT
				if totalDur > 0 {
					puritySum += float64(bestO) / float64(totalDur)
					clusterCount++
				}
			}
		}
		meanPurity := 0.0
		if clusterCount > 0 {
			meanPurity = puritySum / float64(clusterCount)
		}
		full := time.Duration(bm.meta.Seconds) * time.Second
		samples := map[string]speakerSample{}
		for label := range clusterToGT {
			samples[label] = embedSpeaker(emb, pcm, spans, label, 0, full, maxClips, maxLen, nil, nil)
		}
		return samples, clusterToGT, meanPurity
	}

	// Enroll oracle gallery (8 speakers: IS1009a + ES2004a) and test Sortformer
	// diarized clusters on IS1009b/c/d + ES2004b for both them.wav and mix.wav.
	lib := speakerid.NewLibrary()
	for _, enrName := range []string{"ami-IS1009a", "ami-ES2004a"} {
		bm := meetings[enrName]
		full := time.Duration(bm.meta.Seconds) * time.Second
		for _, sp := range bm.meta.Speakers {
			pcm := bm.them
			if sp.Track == "me" {
				pcm = bm.me
			}
			sm := embedSpeaker(emb, pcm, trackSpans(bm, sp.Track), sp.ID, 0, full, maxClips, maxLen, nil, nil)
			p, _, _ := lib.EnsurePerson(sp.ID, false)
			_, _, _ = lib.Enroll(p.ID, speakerid.Fingerprint{ModelID: modelID, Vector: sm.res.Vector}, 0.80, 16)
		}
	}

	for _, trackMode := range []string{"them", "mix"} {
		var trials []trial
		top1Hit, totalClusters, flaggedMerge := 0, 0, 0
		var purityAcc float64
		testNames := []string{"ami-IS1009b", "ami-IS1009c", "ami-IS1009d", "ami-ES2004b"}
		for _, name := range testNames {
			bm := meetings[name]
			pcm := bm.them
			turns := bm.diarT
			if trackMode == "mix" {
				pcm = bm.mix
				// Exercise AssignMicSpeakers' 20% secondary-speaker gate on mix.wav.
				var segs []transcript.Segment
				for _, dt := range bm.diarM {
					segs = append(segs, transcript.Segment{Track: transcript.Me, Start: dt.Start, End: dt.End})
				}
				kept := transcript.AssignMicSpeakers(segs, bm.diarM, transcript.MicDiarizeMinShare)
				if len(kept) == 0 || kept[0].Speaker == 0 {
					turns = nil
				} else {
					turns = bm.diarM
				}
			}
			samples, mapGT, meanPur := diarizeSamples(bm, pcm, turns)
			purityAcc += meanPur
			for label, sm := range samples {
				gt := mapGT[label]
				if sm.res.Vector == nil || gt == "" {
					continue
				}
				totalClusters++
				if sm.res.Contaminated {
					flaggedMerge++
				}
				bestName, bestScore := "", -1.0
				for _, p := range lib.People {
					sc, _ := speakerid.ScorePerson(sm.res.Vector, p, modelID, speakerid.ScoreMax)
					trials = append(trials, trial{genuine: p.Name == gt, score: sc})
					if sc > bestScore {
						bestScore, bestName = sc, p.Name
					}
				}
				if bestName == gt {
					top1Hit++
				}
			}
		}
		eer, _ := summarizeTrials(trials)
		if trackMode == "them" {
			res.themTop1, res.themTot, res.themEER = top1Hit, totalClusters, eer
		} else {
			res.mixTop1, res.mixTot, res.mixEER = top1Hit, totalClusters, eer
		}
		fmt.Printf("EN Sortformer %-4s: %d/%d clusters top-1 | avg cluster purity=%.1f%% | flagged=%d\n",
			trackMode, top1Hit, totalClusters, 100*purityAcc/float64(len(testNames)), flaggedMerge)
		printTrialSummary("EN Sortformer "+trackMode, trials)
	}
	return res
}

func runAcousticShiftBench(emb *speakerid.Embedder, modelID string, meetings map[string]*benchMeeting, maxClips int, maxLen time.Duration) (shift1Min, shift2Min, shift2ImpMax float64) {
	extractShifted := func(bm *benchMeeting, snrDB float64, seed uint64) map[string]speakerSample {
		out := map[string]speakerSample{}
		full := time.Duration(bm.meta.Seconds) * time.Second
		for _, sp := range bm.meta.Speakers {
			pcm := bm.them
			if sp.Track == "me" {
				pcm = bm.me
			}
			shifted := applyPhoneChannel(pcm, 16000, snrDB, seed)
			out[sp.ID] = embedSpeaker(emb, shifted, trackSpans(bm, sp.Track), sp.ID, 0, full, maxClips, maxLen, nil, nil)
		}
		return out
	}
	extractClean := func(bm *benchMeeting) map[string]speakerSample {
		out := map[string]speakerSample{}
		full := time.Duration(bm.meta.Seconds) * time.Second
		for _, sp := range bm.meta.Speakers {
			pcm := bm.them
			if sp.Track == "me" {
				pcm = bm.me
			}
			out[sp.ID] = embedSpeaker(emb, pcm, trackSpans(bm, sp.Track), sp.ID, 0, full, maxClips, maxLen, nil, nil)
		}
		return out
	}

	cleanA := extractClean(meetings["ami-IS1009a"])
	shiftB := extractShifted(meetings["ami-IS1009b"], 16, 1)
	shiftC := extractShifted(meetings["ami-IS1009c"], 14, 2)
	shiftImp := extractShifted(meetings["ami-ES2004a"], 14, 3)

	// Library A: single clean fingerprint from IS1009a.
	lib1 := speakerid.NewLibrary()
	for sid, sm := range cleanA {
		p, _, _ := lib1.EnsurePerson(sid, false)
		_, _, _ = lib1.Enroll(p.ID, speakerid.Fingerprint{ModelID: modelID, Vector: sm.res.Vector}, 0.80, 16)
	}

	// Library B: add shifted IS1009b with T_novel = 0.78.
	lib2 := speakerid.NewLibrary()
	for sid, sm := range cleanA {
		p, _, _ := lib2.EnsurePerson(sid, false)
		_, _, _ = lib2.Enroll(p.ID, speakerid.Fingerprint{ModelID: modelID, Vector: sm.res.Vector}, 0.78, 16)
	}
	addedCount := 0
	var bSims []float64
	for sid, sm := range shiftB {
		p := lib2.ByName(sid)
		added, maxSim, _ := lib2.Enroll(p.ID, speakerid.Fingerprint{ModelID: modelID, Vector: sm.res.Vector}, 0.78, 16)
		if added {
			addedCount++
		}
		bSims = append(bSims, maxSim)
	}

	evalLib := func(label string, lib *speakerid.Library, mode speakerid.ScoreMode) (genMin, impMax float64) {
		var gen, imp []float64
		for sid, sm := range shiftC {
			for _, p := range lib.People {
				sc, _ := speakerid.ScorePerson(sm.res.Vector, p, modelID, mode)
				if p.Name == sid {
					gen = append(gen, sc)
				} else {
					imp = append(imp, sc)
				}
			}
		}
		for _, sm := range shiftImp {
			for _, p := range lib.People {
				sc, _ := speakerid.ScorePerson(sm.res.Vector, p, modelID, mode)
				imp = append(imp, sc)
			}
		}
		fmt.Printf("  %-26s: gen med=%.3f min=%.3f | imp max=%.3f p95=%.3f\n",
			label, quantile(gen, 0.50), minVal(gen), maxVal(imp), quantile(imp, 0.95))
		return minVal(gen), maxVal(imp)
	}

	fmt.Printf("Acoustic shift (300-3400Hz + noise): shiftB vs cleanA med=%.3f (novel<0.78 added %d/%d)\n",
		quantile(bSims, 0.50), addedCount, len(bSims))
	shift1Min, _ = evalLib("1-FP (clean only)", lib1, speakerid.ScoreMax)
	shift2Min, shift2ImpMax = evalLib("2-FP (ScoreMax)", lib2, speakerid.ScoreMax)
	evalLib("2-FP (ScoreTop2)", lib2, speakerid.ScoreTop2)
	evalLib("2-FP (ScoreCentroid)", lib2, speakerid.ScoreCentroid)
	return shift1Min, shift2Min, shift2ImpMax
}

func runContaminationBench(emb *speakerid.Embedder, bmA, bmB *benchMeeting, maxClips int, maxLen time.Duration) (cleanFlagged, cleanTotal, mergeFlagged, mergeTotal int) {
	cfg := speakerid.DefaultAggregateConfig()
	allClips := map[string][][]float32{}
	for _, bm := range []*benchMeeting{bmA, bmB} {
		full := time.Duration(bm.meta.Seconds) * time.Second
		for _, sp := range bm.meta.Speakers {
			pcm := bm.them
			if sp.Track == "me" {
				pcm = bm.me
			}
			clips, _ := extractSoloClips(pcm, trackSpans(bm, sp.Track), sp.ID, 0, full, maxClips, maxLen)
			var vecs [][]float32
			for _, c := range clips {
				if v, err := emb.Embed(c.pcm, 16000); err == nil {
					vecs = append(vecs, v)
				}
			}
			if len(vecs) >= 4 {
				cleanTotal++
				res := speakerid.AggregateClips(vecs, cfg)
				if res.Contaminated {
					cleanFlagged++
				}
				allClips[bm.name+":"+sp.ID] = vecs
			}
		}
	}

	// Synthetic 50/50 merged pairs from bmA's 4 speakers.
	var spks []string
	for k := range allClips {
		if strings.HasPrefix(k, bmA.name+":") {
			spks = append(spks, k)
		}
	}
	sort.Strings(spks)
	for i := range spks {
		for j := i + 1; j < len(spks); j++ {
			v1, v2 := allClips[spks[i]], allClips[spks[j]]
			mix := append(append([][]float32{}, v1[:min(3, len(v1))]...), v2[:min(3, len(v2))]...)
			mergeTotal++
			if speakerid.AggregateClips(mix, cfg).Contaminated {
				mergeFlagged++
			}
		}
	}
	fmt.Printf("Contamination guard: clean false-flags=%d/%d | merged caught=%d/%d\n",
		cleanFlagged, cleanTotal, mergeFlagged, mergeTotal)
	return cleanFlagged, cleanTotal, mergeFlagged, mergeTotal
}

func runPrivateSplitCheck(emb *speakerid.Embedder, dir string) {
	a, err := wav.ReadFile(filepath.Join(dir, "them.wav"))
	if err != nil {
		return
	}
	var res struct {
		Segments []transcript.Segment `json:"segments"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "transcript.json"))
	if err != nil || json.Unmarshal(b, &res) != nil {
		return
	}
	var spans []speakerid.Span
	talk := map[string]time.Duration{}
	for _, s := range res.Segments {
		if s.Track != transcript.Them || s.End <= s.Start {
			continue
		}
		lbl := fmt.Sprintf("T%d", s.Speaker)
		spans = append(spans, speakerid.Span{Speaker: lbl, Start: s.Start, End: s.End})
		talk[lbl] += s.End - s.Start
	}
	var bestLbl string
	var bestDur time.Duration
	for lbl, d := range talk {
		if d > bestDur {
			bestDur, bestLbl = d, lbl
		}
	}
	if bestLbl == "" {
		return
	}
	total := time.Duration(len(a.Samples)) * time.Second / 16000
	half := total / 2
	s1 := embedSpeaker(emb, a.Samples, spans, bestLbl, 0, half, 4, 8*time.Second, nil, nil)
	s2 := embedSpeaker(emb, a.Samples, spans, bestLbl, half, total, 4, 8*time.Second, nil, nil)
	if s1.res.Vector != nil && s2.res.Vector != nil {
		fmt.Printf("Private recording split cosine (them half1 vs half2): %.3f (inliers %d/%d)\n",
			speakerid.Cosine(s1.res.Vector, s2.res.Vector), s1.res.Inliers, s2.res.Inliers)
	}
}

func summarizeTrials(trials []trial) (eer, tar0 float64) {
	var gen, imp []float64
	for _, t := range trials {
		if t.genuine {
			gen = append(gen, t.score)
		} else {
			imp = append(imp, t.score)
		}
	}
	if len(gen) == 0 || len(imp) == 0 {
		return 0, 0
	}
	eer, _ = computeEER(gen, imp)
	maxImp := maxVal(imp)
	hits := 0
	for _, g := range gen {
		if g > maxImp {
			hits++
		}
	}
	return eer, float64(hits) / float64(len(gen))
}

// applyPhoneChannel simulates a different headset/codec: 300-3400 Hz 2nd-order
// Butterworth bandpass + additive noise at target snrDB.
func applyPhoneChannel(pcm []float32, rate int, snrDB float64, seed uint64) []float32 {
	out := make([]float32, len(pcm))
	// High-pass @ 300 Hz, then low-pass @ 3400 Hz (biquads).
	hp := biquadHP(pcm, float64(rate), 300, 0.707)
	bp := biquadLP(hp, float64(rate), 3400, 0.707)

	var sigPow float64
	for _, v := range bp {
		sigPow += float64(v) * float64(v)
	}
	sigRMS := math.Sqrt(sigPow / float64(max(1, len(bp))))
	noiseRMS := sigRMS / math.Pow(10, snrDB/20)
	rng := rand.New(rand.NewSource(int64(seed)))
	for i, v := range bp {
		n := float32(rng.NormFloat64() * noiseRMS)
		out[i] = max(-1, min(1, v+n))
	}
	return out
}

func biquadHP(in []float32, fs, f0, q float64) []float32 {
	w0 := 2 * math.Pi * f0 / fs
	cosW := math.Cos(w0)
	alpha := math.Sin(w0) / (2 * q)
	b0, b1, b2 := (1+cosW)/2, -(1 + cosW), (1+cosW)/2
	a0, a1, a2 := 1+alpha, -2*cosW, 1-alpha
	return applyBiquad(in, b0/a0, b1/a0, b2/a0, a1/a0, a2/a0)
}

func biquadLP(in []float32, fs, f0, q float64) []float32 {
	w0 := 2 * math.Pi * f0 / fs
	cosW := math.Cos(w0)
	alpha := math.Sin(w0) / (2 * q)
	b0, b1, b2 := (1-cosW)/2, 1-cosW, (1-cosW)/2
	a0, a1, a2 := 1+alpha, -2*cosW, 1-alpha
	return applyBiquad(in, b0/a0, b1/a0, b2/a0, a1/a0, a2/a0)
}

func applyBiquad(in []float32, b0, b1, b2, a1, a2 float64) []float32 {
	out := make([]float32, len(in))
	var x1, x2, y1, y2 float64
	for i, s := range in {
		x0 := float64(s)
		y0 := b0*x0 + b1*x1 + b2*x2 - a1*y1 - a2*y2
		x2, x1 = x1, x0
		y2, y1 = y1, y0
		out[i] = float32(y0)
	}
	return out
}

func printTrialSummary(label string, trials []trial) {
	var gen, imp []float64
	for _, t := range trials {
		if t.genuine {
			gen = append(gen, t.score)
		} else {
			imp = append(imp, t.score)
		}
	}
	if len(gen) == 0 || len(imp) == 0 {
		fmt.Printf("%s: insufficient trials (gen=%d imp=%d)\n", label, len(gen), len(imp))
		return
	}
	eer, eerThresh := computeEER(gen, imp)
	maxImp := maxVal(imp)
	tarAtZeroFAR := 0
	for _, g := range gen {
		if g > maxImp {
			tarAtZeroFAR++
		}
	}
	fmt.Printf("%-38s: gen=%d (min=%.3f p10=%.3f med=%.3f) | imp=%d (med=%.3f p95=%.3f max=%.3f) | EER=%.2f%% @ %.3f | TAR@0%%FAR=%.1f%%\n",
		label,
		len(gen), minVal(gen), quantile(gen, 0.10), quantile(gen, 0.50),
		len(imp), quantile(imp, 0.50), quantile(imp, 0.95), maxImp,
		100*eer, eerThresh, 100*float64(tarAtZeroFAR)/float64(len(gen)),
	)
}

func printOperatingSweep(trials []trial) {
	var gen, imp []float64
	for _, t := range trials {
		if t.genuine {
			gen = append(gen, t.score)
		} else {
			imp = append(imp, t.score)
		}
	}
	fmt.Print("  Threshold sweep (TAR / FAR): ")
	for _, th := range []float64{0.40, 0.45, 0.50, 0.55, 0.60, 0.65, 0.70, 0.75} {
		var tp, fp int
		for _, g := range gen {
			if g >= th {
				tp++
			}
		}
		for _, im := range imp {
			if im >= th {
				fp++
			}
		}
		fmt.Printf("[%.2f: %.0f%%/%.1f%%] ", th, 100*float64(tp)/float64(len(gen)), 100*float64(fp)/float64(len(imp)))
	}
	fmt.Println()
}

func computeEER(gen, imp []float64) (eer, thresh float64) {
	bestDiff := 1e9
	for i := 0; i <= 400; i++ {
		th := -0.2 + 1.2*float64(i)/400.0
		var fn, fp int
		for _, g := range gen {
			if g < th {
				fn++
			}
		}
		for _, im := range imp {
			if im >= th {
				fp++
			}
		}
		frr := float64(fn) / float64(len(gen))
		far := float64(fp) / float64(len(imp))
		if d := math.Abs(frr - far); d < bestDiff {
			bestDiff = d
			eer = (frr + far) / 2
			thresh = th
		}
	}
	return eer, thresh
}

func minVal(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	m := xs[0]
	for _, x := range xs[1:] {
		if x < m {
			m = x
		}
	}
	return m
}

func maxVal(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	m := xs[0]
	for _, x := range xs[1:] {
		if x > m {
			m = x
		}
	}
	return m
}

func quantile(xs []float64, q float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	cp := slices.Clone(xs)
	slices.Sort(cp)
	pos := q * float64(len(cp)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return cp[lo]
	}
	frac := pos - float64(lo)
	return cp[lo]*(1-frac) + cp[hi]*frac
}
