package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/motivated2die/flit/internal/download"
	"github.com/motivated2die/flit/internal/engine"
	"github.com/motivated2die/flit/internal/engine/native"
	"github.com/motivated2die/flit/internal/install"
	"github.com/motivated2die/flit/internal/logx"
	"github.com/motivated2die/flit/internal/models"
	"github.com/motivated2die/flit/internal/pipeline"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/speakerid"
)

// jobs transcribes sessions one after another on its own goroutine (the
// engine runs one job at a time anyway), owning the engine supervisor.
type jobs struct {
	a      *App
	queue  chan job
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	// fetchLocks let one download of a model finish before another of the
	// same model starts (the start-up download and the first job both
	// fetch; two at once collide on the file); different models download
	// at the same time.
	fetchMu    sync.Mutex
	fetchLocks map[string]*sync.Mutex

	// limit is the share of the processor a worker may use (0: no limit),
	// set from the UI thread; a worker started with another is replaced.
	limit     atomic.Int32
	limitUsed int32
	gpuFinal  atomic.Bool
	gpuUsed   bool

	mu    sync.Mutex
	sup   *engine.Supervisor
	spec  engine.LoadSpec
	asr   models.Model // what sup loads
	vad   models.Model
	diar  models.Model // ID "": speakers off
	spkID models.Model // ID "": voice recognition off
}

// job is a session to transcribe, (speakersOnly) to find speakers again, or
// (matchVoices/matchAll) to extract/match speaker voiceprints.
type job struct {
	s            *session.Session
	speakersOnly bool
	matchVoices  bool
	matchAll     bool
}

// engineState is what the debug view shows of the engine.
type engineState struct {
	ASR, VAD, Diar models.Model
	PID            int // 0: not loaded
	Info           engine.Info
}

func (j *jobs) engine() (st engineState, ok bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.sup == nil {
		return st, false
	}
	return engineState{ASR: j.asr, VAD: j.vad, Diar: j.diar, PID: j.sup.PID(), Info: j.sup.Info()}, true
}

func startJobs(a *App) *jobs {
	ctx, cancel := context.WithCancel(context.Background())
	j := &jobs{a: a, queue: make(chan job, 64), ctx: ctx, cancel: cancel, done: make(chan struct{})}
	go j.run()
	j.prepare()
	return j
}

func (j *jobs) add(s *session.Session) { j.enqueue(job{s: s}) }

// addFindSpeakers queues telling the speakers of a transcribed session
// apart (again).
func (j *jobs) addFindSpeakers(s *session.Session) { j.enqueue(job{s: s, speakersOnly: true}) }

// addMatchVoices queues voiceprint extraction and matching for s.
func (j *jobs) addMatchVoices(s *session.Session) { j.enqueue(job{s: s, matchVoices: true}) }

// addMatchAllVoices queues scanning all ready sessions for voice matches.
func (j *jobs) addMatchAllVoices() { j.enqueue(job{matchAll: true}) }

func (j *jobs) enqueue(jb job) {
	if j == nil {
		return // no worker (tests)
	}
	select {
	case j.queue <- jb:
	default:
		if jb.s != nil {
			logx.Printf("transcription queue full; %s waits for the next start", jb.s.Meta.ID)
		}
	}
}

// prepare downloads the current language's model (and optional backends
// when enabled) in the background, so the first meeting doesn't wait.
func (j *jobs) prepare() {
	lang, model, speakers, wantVK, wantVoices := j.a.cfg.Language, j.a.cfg.Model, j.a.cfg.Speakers, j.a.wantVulkan(), j.a.cfg.SpeakerVoices
	go func() {
		if _, _, _, _, err := j.models(lang, model, speakers, wantVK, wantVoices); err != nil && j.ctx.Err() == nil {
			logx.Printf("model download: %v", err)
		}
	}()
}

func (j *jobs) close() {
	j.cancel()
	close(j.queue)
	select {
	case <-j.done:
	case <-time.After(5 * time.Second):
		logx.Printf("transcription didn't stop in time")
	}
	j.mu.Lock()
	if j.sup != nil {
		j.sup.Close()
	}
	j.mu.Unlock()
}

func (j *jobs) post(fn func()) { j.a.tray.Post(fn) }

func (j *jobs) run() {
	defer close(j.done)
	for jb := range j.queue {
		if j.ctx.Err() != nil {
			return
		}
		if jb.matchAll {
			j.post(func() { j.a.matching = true; j.a.invalidate() })
			matched, err := j.matchAllSessions()
			j.post(func() { j.a.onVoicesMatched(matched, err) })
			continue
		}
		s := jb.s
		if jb.matchVoices {
			j.post(func() { j.a.matching = true; j.a.invalidate() })
			err := j.matchOneSession(s)
			var matched []*session.Session
			if err == nil && s != nil {
				matched = []*session.Session{s}
			}
			j.post(func() { j.a.onVoicesMatched(matched, err) })
			continue
		}
		if jb.speakersOnly {
			j.post(func() { j.a.finding = s; j.a.invalidate() })
			err := j.findSpeakers(s)
			j.post(func() { j.a.onSpeakersFound(s, err) })
			continue
		}
		j.post(func() { j.a.working, j.a.progress, j.a.failed = s, 0, nil; j.a.refresh() })
		err := j.transcribe(s)
		j.post(func() { j.a.onTranscribed(s, err) })
	}
}

func (j *jobs) transcribe(s *session.Session) error {
	speakers, wantVoices := j.a.cfg.Speakers, j.a.cfg.SpeakerVoices
	asr, vad, diar, spkID, err := j.models(s.Meta.Language, s.Meta.Model, speakers, j.gpuFinal.Load(), wantVoices)
	if err != nil {
		return err
	}
	sup, err := j.supervisor(asr, vad, diar, spkID)
	if err != nil {
		return err
	}
	opt := pipeline.Options{Language: s.Meta.Language, Vocabulary: j.a.vocabulary(), Speakers: diar.ID != ""}
	start := time.Now()
	last := time.Time{}
	err = s.Transcribe(j.ctx, sup, opt, "", func(p float64) {
		if time.Since(last) < 200*time.Millisecond && p < 1 {
			return
		}
		last = time.Now()
		j.post(func() { j.a.progress = p; j.a.refresh(); j.a.showWorking(false) })
	})
	logx.Printf("transcribed %s in %.0f s: %v", s.Meta.ID, time.Since(start).Seconds(), err)
	if err == nil && wantVoices && spkID.ID != "" {
		if verr := j.runVoiceMatch(s, sup, spkID); verr != nil {
			logx.Printf("voiceprints for %s: %v", s.Meta.ID, verr)
		}
	}
	return err
}

// findSpeakers tells the speakers of a transcribed session apart again.
func (j *jobs) findSpeakers(s *session.Session) error {
	wantVoices := j.a.cfg.SpeakerVoices
	asr, vad, diar, spkID, err := j.models(s.Meta.Language, s.Meta.Model, true, j.gpuFinal.Load(), wantVoices)
	if err != nil {
		return err
	}
	if diar.ID == "" {
		return fmt.Errorf("the speaker model couldn't be downloaded")
	}
	sup, err := j.supervisor(asr, vad, diar, spkID)
	if err != nil {
		return err
	}
	start := time.Now()
	err = s.FindSpeakers(j.ctx, sup)
	logx.Printf("found %d remote / %d mic speakers in %s in %.0f s: %v", s.Meta.Speakers, s.Meta.MeSpeakers, s.Meta.ID, time.Since(start).Seconds(), err)
	if err == nil && wantVoices && spkID.ID != "" {
		if verr := j.runVoiceMatch(s, sup, spkID); verr != nil {
			logx.Printf("voiceprints for %s: %v", s.Meta.ID, verr)
		}
	}
	return err
}

func (j *jobs) matchOneSession(s *session.Session) error {
	if s == nil {
		return nil
	}
	asr, vad, diar, spkID, err := j.models(s.Meta.Language, s.Meta.Model, false, j.gpuFinal.Load(), true)
	if err != nil {
		return err
	}
	if spkID.ID == "" || !speakerid.HasRuntime(j.a.dataDir) {
		return fmt.Errorf("the voice recognition model couldn't be downloaded")
	}
	sup, err := j.supervisor(asr, vad, diar, spkID)
	if err != nil {
		return err
	}
	return j.runVoiceMatch(s, sup, spkID)
}

func (j *jobs) matchAllSessions() ([]*session.Session, error) {
	lang, model := j.a.cfg.Language, j.a.cfg.Model
	asr, vad, diar, spkID, err := j.models(lang, model, false, j.gpuFinal.Load(), true)
	if err != nil {
		return nil, err
	}
	if spkID.ID == "" || !speakerid.HasRuntime(j.a.dataDir) {
		return nil, fmt.Errorf("the voice recognition model couldn't be downloaded")
	}
	sup, err := j.supervisor(asr, vad, diar, spkID)
	if err != nil {
		return nil, err
	}
	var updated []*session.Session
	for _, s := range session.List(j.a.dataDir) {
		if j.ctx.Err() != nil {
			return updated, j.ctx.Err()
		}
		if s.Meta.State != session.Ready {
			continue
		}
		if err := j.runVoiceMatch(s, sup, spkID); err != nil {
			logx.Printf("voiceprints for %s: %v", s.Meta.ID, err)
			continue
		}
		updated = append(updated, s)
	}
	return updated, nil
}

func (j *jobs) runVoiceMatch(s *session.Session, sup *engine.Supervisor, spkID models.Model) error {
	if s == nil || spkID.ID == "" || !speakerid.HasRuntime(j.a.dataDir) {
		return nil
	}
	vf, err := s.LoadSpeakerVectors()
	if err != nil {
		logx.Printf("reading speaker vectors for %s: %v", s.Meta.ID, err)
	}
	if len(vf.Vectors) == 0 || vf.ModelID != spkID.ID {
		if s.HasTrack("them") || s.HasTrack("me") {
			if _, err := s.ExtractSpeakerVectors(j.ctx, sup, spkID.ID); err != nil {
				return err
			}
		}
	}
	lib, err := speakerid.LoadLibrary(filepath.Join(j.a.dataDir, speakerid.PeopleFile))
	if err != nil || len(lib.People) == 0 {
		return nil
	}
	_, err = s.MatchSpeakers(lib, nil, spkID.ID, j.a.cfg.SpeakerAutoTag)
	return err
}

// models makes sure the ASR model for lang (or the chosen one), the VAD
// model, with speakers the diarization model, with wantVulkan the Vulkan
// engine module, and with wantVoices the sherpa-onnx speaker embedding runtime
// and model are on disk, downloading them with progress in the tray.
// Failed optional downloads are non-fatal.
func (j *jobs) models(lang, chosen string, speakers, wantVulkan, wantVoices bool) (asr, vad, diar, spkID models.Model, err error) {
	asr, ok := models.ByID(chosen)
	if chosen == "" || !ok {
		if asr, ok = models.Default(models.RoleASR, lang); !ok {
			return asr, vad, diar, spkID, fmt.Errorf("no speech model for %q", lang)
		}
	}
	vad, _ = models.Default(models.RoleVAD, "")
	need := []models.Model{vad, asr}
	diarIdx, spkIdx := -1, -1
	if speakers {
		if d, ok := models.Default(models.RoleDiarize, ""); ok {
			diarIdx = len(need)
			need = append(need, d)
		}
	}
	if wantVoices {
		if m, ok := models.Default(models.RoleSpeakerID, ""); ok {
			spkIdx = len(need)
			need = append(need, m)
		}
	}
	// All at once: a slow server for one doesn't hold up the others.
	errs := make([]error, len(need))
	var vkErr, rtErr error
	var wg sync.WaitGroup
	for i, m := range need {
		wg.Go(func() { errs[i] = j.fetch(m) })
	}
	if wantVulkan {
		wg.Go(func() { vkErr = j.fetchVulkan() })
	}
	if wantVoices {
		wg.Go(func() { rtErr = j.fetchSpeakerRuntime() })
	}
	wg.Wait()
	for i := range 2 {
		if errs[i] != nil {
			return asr, vad, diar, spkID, errs[i]
		}
	}
	if diarIdx >= 0 {
		if errs[diarIdx] != nil {
			logx.Printf("speakers off for now: %v", errs[diarIdx])
		} else {
			diar = need[diarIdx]
		}
	}
	if spkIdx >= 0 {
		switch {
		case errs[spkIdx] != nil:
			logx.Printf("voice recognition off for now: %v", errs[spkIdx])
		case rtErr != nil:
			logx.Printf("voice recognition runtime off for now: %v", rtErr)
		default:
			spkID = need[spkIdx]
		}
	}
	if vkErr != nil && j.ctx.Err() == nil {
		logx.Printf("graphics engine off for now: %v", vkErr)
	}
	return asr, vad, diar, spkID, nil
}

// fetchSpeakerRuntime downloads and extracts sherpa-onnx DLLs unless already present.
func (j *jobs) fetchSpeakerRuntime() error {
	j.fetchMu.Lock()
	if j.fetchLocks == nil {
		j.fetchLocks = map[string]*sync.Mutex{}
	}
	lock := j.fetchLocks[speakerEngineItem.ID]
	if lock == nil {
		lock = &sync.Mutex{}
		j.fetchLocks[speakerEngineItem.ID] = lock
	}
	j.fetchMu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	if speakerid.HasRuntime(j.a.dataDir) {
		return nil
	}
	logx.Printf("downloading %s (%d MB)", speakerEngineItem.ID, speakerEngineItem.Size/1e6)
	j.post(func() { j.a.downloadProgress(speakerEngineItem, 0, speakerEngineItem.Size) })
	last := time.Time{}
	err := speakerid.EnsureRuntime(j.ctx, j.a.dataDir, func(done, total int64) {
		if time.Since(last) < 250*time.Millisecond {
			return
		}
		last = time.Now()
		j.post(func() { j.a.downloadProgress(speakerEngineItem, done, total) })
	})
	j.post(func() { j.a.downloadEnded(speakerEngineItem, err) })
	return err
}

// fetchVulkan downloads and extracts transcribe.cpp's ggml-vulkan.dll unless
// it is already present for this engine version.
func (j *jobs) fetchVulkan() error {
	j.fetchMu.Lock()
	if j.fetchLocks == nil {
		j.fetchLocks = map[string]*sync.Mutex{}
	}
	lock := j.fetchLocks[vulkanEngineItem.ID]
	if lock == nil {
		lock = &sync.Mutex{}
		j.fetchLocks[vulkanEngineItem.ID] = lock
	}
	j.fetchMu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	if native.HasVulkan(j.a.dataDir) {
		return nil
	}
	logx.Printf("downloading %s (%d MB)", vulkanEngineItem.ID, vulkanEngineItem.Size/1e6)
	j.post(func() { j.a.downloadProgress(vulkanEngineItem, 0, vulkanEngineItem.Size) })
	last := time.Time{}
	err := native.EnsureVulkan(j.ctx, j.a.dataDir, func(done, total int64) {
		if time.Since(last) < 250*time.Millisecond {
			return
		}
		last = time.Now()
		j.post(func() { j.a.downloadProgress(vulkanEngineItem, done, total) })
	})
	j.post(func() { j.a.downloadEnded(vulkanEngineItem, err) })
	return err
}

// fetch downloads a model unless it is on disk.
func (j *jobs) fetch(m models.Model) error {
	j.fetchMu.Lock()
	if j.fetchLocks == nil {
		j.fetchLocks = map[string]*sync.Mutex{}
	}
	lock := j.fetchLocks[m.ID]
	if lock == nil {
		lock = &sync.Mutex{}
		j.fetchLocks[m.ID] = lock
	}
	j.fetchMu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	dir := modelsDir(j.a.dataDir)
	f := download.File{URL: m.URL(), Dest: m.Path(dir), SHA256: m.SHA256, Size: m.Size}
	if st, err := os.Stat(f.Dest); err == nil && st.Size() == m.Size {
		return nil
	}
	logx.Printf("downloading %s (%d MB)", m.ID, m.Size/1e6)
	j.post(func() { j.a.downloadProgress(m, 0, m.Size) })
	last := time.Time{}
	err := download.Client{UserAgent: "flit"}.Get(j.ctx, f, func(done, total int64) {
		if time.Since(last) < 250*time.Millisecond {
			return
		}
		last = time.Now()
		j.post(func() { j.a.downloadProgress(m, done, total) })
	})
	j.post(func() { j.a.downloadEnded(m, err) })
	if err != nil {
		return fmt.Errorf("downloading %s: %w", m.Name, err)
	}
	return nil
}

// supervisor returns the engine worker's supervisor for these models,
// replacing it when the models changed.
func (j *jobs) supervisor(asr, vad, diar, spkID models.Model) (*engine.Supervisor, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	dir := modelsDir(j.a.dataDir)
	useGPU := j.gpuFinal.Load() && native.HasVulkan(j.a.dataDir)
	spec := engine.LoadSpec{ASRModel: asr.Path(dir), VADModel: vad.Path(dir), CPUOnly: !useGPU}
	if diar.ID != "" {
		spec.DiarModel = diar.Path(dir)
	}
	if spkID.ID != "" && speakerid.HasRuntime(j.a.dataDir) {
		spec.EmbedEngineDir = speakerid.RuntimeDir(j.a.dataDir)
		spec.EmbedModel = spkID.Path(dir)
	}
	limit := j.limit.Load()
	if limit > 0 {
		spec.Threads = capThreads(int(limit))
	}
	if j.sup != nil &&
		j.spec.ASRModel == spec.ASRModel &&
		j.spec.VADModel == spec.VADModel &&
		j.spec.DiarModel == spec.DiarModel &&
		j.spec.EmbedEngineDir == spec.EmbedEngineDir &&
		j.spec.EmbedModel == spec.EmbedModel &&
		j.limitUsed == limit &&
		j.gpuUsed == useGPU {
		return j.sup, nil
	}
	if j.sup != nil {
		j.sup.Close()
		j.sup = nil
	}
	engineDir, err := engineDir(j.a.dataDir)
	if err != nil {
		return nil, err
	}
	exe, err := install.Current()
	if err != nil {
		return nil, err
	}
	spec.EngineDir = engineDir
	j.spec, j.asr, j.vad, j.diar, j.spkID = spec, asr, vad, diar, spkID
	j.limitUsed, j.gpuUsed = limit, useGPU
	j.sup = &engine.Supervisor{
		Command:     engine.WorkerCommand(exe),
		Spec:        spec,
		IdleTimeout: 2 * time.Minute,
		Logf:        engineLog,
	}
	if limit > 0 {
		// As live: a Windows job object caps it, below normal priority.
		j.sup.CPULimit, j.sup.Background = int(limit), true
		logx.Printf("transcription limited: at most %d%% of the processor, %d thread(s)", limit, spec.Threads)
	}
	return j.sup, nil
}

// releaseEngine stops the engine worker (it holds the models open); the
// next job starts a new one.
func (j *jobs) releaseEngine() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.sup != nil {
		j.sup.Close()
		j.sup = nil
	}
}

// engineLog logs an engine worker's lines, leaving out its info chatter.
func engineLog(f string, args ...any) {
	msg := fmt.Sprintf(f, args...)
	if strings.HasPrefix(msg, "engine: ") && !strings.Contains(strings.ToLower(msg), "error") && !strings.Contains(strings.ToLower(msg), "warn") {
		return // the engine's info lines are noise in the app's log
	}
	logx.Printf("%s", msg)
}

func modelsDir(dataDir string) string { return dataDir + `\models` }

// onTranscribed runs on the UI thread when a session is done.
func (a *App) onTranscribed(s *session.Session, err error) {
	a.working, a.progress = nil, 0
	if err != nil {
		if s.Meta.State == session.Recorded {
			a.refresh() // stopped by quitting; picked up next time
			return
		}
		a.reloadSessions()
		a.fail("Transcription failed", err)
		return
	}
	a.lastReady = s
	a.forget(s)
	if !a.cfg.KeepAudio {
		for _, f := range s.AudioFiles() {
			if err := os.Remove(s.Path(f)); err != nil && !os.IsNotExist(err) {
				logx.Printf("removing %s of %s: %v", f, s.Meta.ID, err)
			}
		}
	}
	a.reloadSessions()
	text, _ := s.Transcript(false)
	a.showReady(s, countWordsIn(text))
	a.refresh()
}

func countWordsIn(text string) int { return len(strings.Fields(text)) }
