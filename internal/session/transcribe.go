package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/motivated2die/flit/internal/audio/track"
	"github.com/motivated2die/flit/internal/pipeline"
	"github.com/motivated2die/flit/internal/transcript"
	"github.com/motivated2die/flit/internal/vault"
)

// minMicDiarizeSpeech is the minimum post-echo speech on the microphone
// track before running diarization on it. Short utterances ("hi", "bye")
// aren't worth diarizing and can't reliably separate multiple speakers.
const minMicDiarizeSpeech = 10 * time.Second

// Languages names the meeting languages for transcript headers.
var Languages = map[string]string{"de": "German", "en": "English"}

// Result is transcript.json.
type Result struct {
	Segments []transcript.Segment `json:"segments"`
}

// Transcribe turns the session's tracks into a transcript: both tracks
// through the pipeline, echo removed from the mic track, merged, and saved
// as transcript.json, .txt and .md. progress gets 0..1 over both tracks,
// weighted by their chunk counts. The session's state is saved along the
// way; on failure it is Failed with the error and one more retry counted.
func (s *Session) Transcribe(ctx context.Context, e pipeline.Engine, opt pipeline.Options, title string, progress func(float64)) (err error) {
	s.Meta.State, s.Meta.Progress, s.Meta.Error = Transcribing, 0, ""
	if opt.Language == "" {
		opt.Language = s.Meta.Language
	}
	_ = s.Save()
	defer func() {
		switch {
		case err != nil && ctx.Err() != nil:
			// Stopped (flit quitting), not failed: picked up again next time.
			s.Meta.State, s.Meta.Progress = Recorded, 0
		case err != nil:
			s.Meta.State, s.Meta.Error = Failed, err.Error()
			s.Meta.Retries++
		default:
			s.Meta.State, s.Meta.Progress, s.Meta.Error = Ready, 1, ""
		}
		_ = s.Save()
	}()

	tracks := []struct {
		side  string
		track transcript.Track
	}{{"me", transcript.Me}, {"them", transcript.Them}}
	var results [2][]transcript.Segment
	diar, canDiarize := e.(pipeline.Diarizer)
	speakers := opt.Speakers && canDiarize
	// Each track gets half of the bar; with speakers, 40% each and the
	// last 20% for telling them apart (it runs about as fast as ASR).
	share := 0.5
	if speakers {
		share = 0.4
	}
	setProgress := func(p float64) {
		s.Meta.Progress = p
		if progress != nil {
			progress(p)
		}
	}
	report := func(trackIdx int, done, total int64) {
		setProgress(share * (float64(trackIdx) + float64(done)/float64(max(1, total))))
	}
	// Whatever was transcribed during the meeting (or before a stop) is
	// kept; the rest is transcribed now, chunk by chunk, read from the
	// files, saving the state after each chunk.
	live := s.loadLive(opt.Language)
	for i, t := range tracks {
		file := s.TrackFile(t.side)
		if file == "" {
			continue
		}
		f, err := track.OpenMono(s.Path(file), pipeline.Rate)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		p := live.track(t.track)
		_, err = p.Step(ctx, e, f, true, opt, func() { _ = s.saveLive(live) }, func(done, total int64) { report(i, done, total) })
		f.Close()
		if err != nil {
			return err
		}
		results[i] = p.Segments
	}
	// Remove remote loudspeaker bleed from the mic track before evaluating
	// mic diarization, so echo never triggers multi-speaker mode on "Me".
	me := transcript.SuppressEcho(results[0], results[1], transcript.DefaultEcho())
	them := results[1]

	s.Meta.Speakers, s.Meta.MeSpeakers, s.Meta.SpeakersError = 0, 0, ""
	if speakers {
		themFile := s.TrackFile("them")
		meFile := s.TrackFile("me")
		wantThem := len(them) > 0 && themFile != ""
		wantMe := len(me) > 0 && meFile != "" && trackTalk(me) >= minMicDiarizeSpeech
		if wantThem {
			setProgress(2 * share)
			pcm, rerr := track.ReadAllMono(s.Path(themFile), pipeline.Rate)
			if rerr != nil {
				return fmt.Errorf("%s: %w", themFile, rerr)
			}
			them, err = s.assignSpeakers(ctx, diar, pcm, them)
			if err != nil {
				if ctx.Err() != nil {
					return err
				}
				// The transcript stands without speakers; say why.
				s.Meta.SpeakersError = err.Error()
				err = nil
			}
		}
		if wantMe && s.Meta.SpeakersError == "" {
			if wantThem {
				setProgress(2*share + (1-2*share)/2)
			} else {
				setProgress(2 * share)
			}
			pcm, rerr := track.ReadAllMono(s.Path(meFile), pipeline.Rate)
			if rerr != nil {
				return fmt.Errorf("%s: %w", meFile, rerr)
			}
			me, err = s.assignMicSpeakers(ctx, diar, pcm, me)
			if err != nil {
				if ctx.Err() != nil {
					return err
				}
				s.Meta.SpeakersError = err.Error()
				err = nil
			}
		}
	}
	merged := transcript.Merge(me, them)
	if err := s.writeTranscript(merged, title); err != nil {
		return err
	}
	s.DiscardLive() // done: a new transcription starts from the beginning
	return nil
}

// assignSpeakers diarizes the meeting track and labels its segments.
func (s *Session) assignSpeakers(ctx context.Context, d pipeline.Diarizer, pcm []float32, segs []transcript.Segment) ([]transcript.Segment, error) {
	turns, err := d.Diarize(ctx, pcm)
	if err != nil {
		return segs, fmt.Errorf("telling speakers apart: %w", err)
	}
	segs = transcript.AssignSpeakers(segs, pipeline.Turns(turns))
	s.Meta.Speakers = countDistinctSpeakers(segs)
	// Numbers from an earlier run may now be other people.
	s.clearTrackVectors(transcript.Them)
	names := s.Names()
	if clearTrackMeta(&names, transcript.Them) || names.Speakers != nil {
		names.Speakers = nil
		if err := s.saveNames(names); err != nil {
			return segs, err
		}
	}
	return segs, nil
}

// assignMicSpeakers diarizes the microphone track and labels its segments
// when non-dominant speakers cross transcript.MicDiarizeMinShare.
func (s *Session) assignMicSpeakers(ctx context.Context, d pipeline.Diarizer, pcm []float32, segs []transcript.Segment) ([]transcript.Segment, error) {
	turns, err := d.Diarize(ctx, pcm)
	if err != nil {
		return segs, fmt.Errorf("telling speakers apart: %w", err)
	}
	segs = transcript.AssignMicSpeakers(segs, pipeline.Turns(turns), transcript.MicDiarizeMinShare)
	s.Meta.MeSpeakers = countDistinctSpeakers(segs)
	s.clearTrackVectors(transcript.Me)
	names := s.Names()
	if clearTrackMeta(&names, transcript.Me) || names.MeSpeakers != nil {
		names.MeSpeakers = nil
		if err := s.saveNames(names); err != nil {
			return segs, err
		}
	}
	return segs, nil
}

func clearTrackMeta(names *transcript.Names, tr transcript.Track) bool {
	if len(names.Meta) == 0 {
		return false
	}
	changed := false
	prefix := string(tr) + ":"
	for k := range names.Meta {
		if k == string(tr) || strings.HasPrefix(k, prefix) {
			delete(names.Meta, k)
			changed = true
		}
	}
	if len(names.Meta) == 0 {
		names.Meta = nil
	}
	return changed
}

func (s *Session) clearTrackVectors(tr transcript.Track) {
	vf, err := s.LoadSpeakerVectors()
	if err != nil || len(vf.Vectors) == 0 {
		return
	}
	kept := vf.Vectors[:0]
	for _, v := range vf.Vectors {
		if v.Track != tr {
			kept = append(kept, v)
		}
	}
	if len(kept) == len(vf.Vectors) {
		return
	}
	if len(kept) == 0 {
		_ = os.Remove(s.Path(SpeakerVectorsFile))
		return
	}
	vf.Vectors = kept
	_ = s.SaveSpeakerVectors(vf)
}

func countDistinctSpeakers(segs []transcript.Segment) int {
	n := map[int]bool{}
	for _, seg := range segs {
		if seg.Speaker > 0 {
			n[seg.Speaker] = true
		}
	}
	return len(n)
}

func trackTalk(segs []transcript.Segment) time.Duration {
	var total time.Duration
	for _, seg := range segs {
		if seg.End > seg.Start {
			total += seg.End - seg.Start
		}
	}
	return total
}

// FindSpeakers tells the speakers of an already transcribed session apart
// (at least one audio track must still be there) and rewrites the
// transcript. The words stay as they are.
func (s *Session) FindSpeakers(ctx context.Context, d pipeline.Diarizer) error {
	themFile := s.TrackFile("them")
	meFile := s.TrackFile("me")
	if themFile == "" && meFile == "" {
		return fmt.Errorf("the recording's audio was not kept")
	}
	segs, err := s.Segments()
	if err != nil {
		return err
	}
	var me, them []transcript.Segment
	for _, seg := range segs {
		if seg.Track == transcript.Me {
			me = append(me, seg)
		} else {
			them = append(them, seg)
		}
	}
	if themFile != "" && len(them) > 0 {
		pcm, err := track.ReadAllMono(s.Path(themFile), pipeline.Rate)
		if err != nil {
			return fmt.Errorf("%s: %w", themFile, err)
		}
		them, err = s.assignSpeakers(ctx, d, pcm, them)
		if err != nil {
			s.Meta.SpeakersError = err.Error()
			_ = s.Save()
			return err
		}
	}
	if meFile != "" && len(me) > 0 && trackTalk(me) >= minMicDiarizeSpeech {
		pcm, err := track.ReadAllMono(s.Path(meFile), pipeline.Rate)
		if err != nil {
			return fmt.Errorf("%s: %w", meFile, err)
		}
		me, err = s.assignMicSpeakers(ctx, d, pcm, me)
		if err != nil {
			s.Meta.SpeakersError = err.Error()
			_ = s.Save()
			return err
		}
	}
	s.Meta.SpeakersError = ""
	if err := s.Save(); err != nil {
		return err
	}
	return s.writeTranscript(transcript.Merge(me, them), "")
}

// Segments reads transcript.json (the full, untrimmed transcript).
func (s *Session) Segments() ([]transcript.Segment, error) {
	b, err := vault.ReadFile(s.Path(TranscriptJSON))
	if err != nil {
		return nil, err
	}
	var r Result
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", TranscriptJSON, err)
	}
	return r.Segments, nil
}

// TrimmedSegments returns Segments filtered to [Meta.TrimStart, Meta.TrimEnd].
func (s *Session) TrimmedSegments() ([]transcript.Segment, error) {
	segs, err := s.Segments()
	if err != nil {
		return nil, err
	}
	return transcript.Trim(segs, s.Meta.TrimStart, s.Meta.TrimEnd), nil
}

// SetTrim sets the non-destructive transcript trim range (0 = untrimmed at
// that end), persists meta.json, and rewrites transcript.txt and .md.
func (s *Session) SetTrim(start, end time.Duration) error {
	if start < 0 {
		start = 0
	}
	if end < 0 || (end > 0 && end <= start) {
		end = 0
	}
	s.Meta.TrimStart, s.Meta.TrimEnd = start, end
	return s.saveAndReformat()
}

// SetTitle renames the session and rewrites its transcripts' header line.
// An empty title goes back to the default (the meeting app's name).
func (s *Session) SetTitle(title string) error {
	s.Meta.Title = strings.TrimSpace(title)
	s.Meta.TitleByUser = s.Meta.Title != ""
	return s.saveAndReformat()
}

// SetMeeting records which calendar meeting this was (nil: none), or the
// choices when it isn't clear. A meeting names the recording unless the
// user named it. byUser marks the user's choice, which later matching
// leaves alone.
func (s *Session) SetMeeting(m *MeetingInfo, choices []MeetingInfo, byUser bool) error {
	s.Meta.Meeting, s.Meta.MeetingChoices = m, choices
	if byUser {
		s.Meta.MeetingChosen, s.Meta.MeetingChoices = true, nil
	}
	if m != nil && !s.Meta.TitleByUser {
		s.Meta.Title = m.Title
	}
	return s.saveAndReformat()
}

// saveAndReformat saves meta.json and, when there is a transcript,
// rewrites its header line.
func (s *Session) saveAndReformat() error {
	if err := s.Save(); err != nil {
		return err
	}
	if !s.Has(TranscriptJSON) {
		return nil
	}
	segs, err := s.Segments()
	if err != nil {
		return err
	}
	return s.writeFormatted(segs, "")
}

// NamesShared is Names without the copy, for reading only: the kept
// names themselves, which must not be changed (the window reads every
// meeting's names on some pages' every frame).
func (s *Session) NamesShared() transcript.Names {
	path := s.Path(SpeakersFile)
	if n, ok := cachedNames(path); ok {
		return n
	}
	s.Names() // reads and keeps them
	if n, ok := cachedNames(path); ok {
		return n
	}
	return s.Names()
}

// Names reads the names the user gave the speakers (none: the defaults).
// They are read from disk once and then kept (names.go): the window asks
// for them on every frame. The result is the caller's to change.
func (s *Session) Names() transcript.Names {
	path := s.Path(SpeakersFile)
	if n, ok := cachedNames(path); ok {
		return n.Clone()
	}
	gen := namesGeneration()
	stamp := stampOf(path) // before reading: a change after it shows as a new stamp
	var n transcript.Names
	b, err := vault.ReadFile(path)
	switch {
	case err == nil:
		_ = json.Unmarshal(b, &n)
	case !errors.Is(err, fs.ErrNotExist):
		return n // locked or unreadable: try again next time
	}
	keepNames(path, n, stamp, gen)
	return n.Clone()
}

// SetNames saves the speakers' names and rewrites the formatted
// transcripts with them. Giving two speakers the same name merges them in
// the text.
func (s *Session) SetNames(n transcript.Names) error {
	if err := s.saveNames(n); err != nil {
		return err
	}
	segs, err := s.Segments()
	if err != nil {
		return err
	}
	return s.writeFormatted(segs, "")
}

func (s *Session) saveNames(n transcript.Names) error {
	n.Me, n.Them = strings.TrimSpace(n.Me), strings.TrimSpace(n.Them)
	for _, m := range []map[int]string{n.MeSpeakers, n.Speakers} {
		for k, v := range m {
			if v = strings.TrimSpace(v); v == "" {
				delete(m, k)
			} else {
				m[k] = v
			}
		}
	}
	for k, m := range n.Meta {
		if m.PersonID == "" && !m.Confirmed && !m.AutoTagged && !m.Contaminated && len(m.Candidates) == 0 {
			delete(n.Meta, k)
		}
	}
	if len(n.Meta) == 0 {
		n.Meta = nil
	}
	b, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return err
	}
	path := s.Path(SpeakersFile)
	gen := forgetNames(path)
	if err := writeAtomic(path, b); err != nil {
		return err
	}
	// Kept as it will read back from disk (empty maps dropped, as JSON
	// leaves them out).
	var saved transcript.Names
	if json.Unmarshal(b, &saved) == nil {
		keepNames(path, saved, stampOf(path), gen)
	}
	return nil
}

// Reformat rewrites transcript.txt and transcript.md using names without
// altering speakers.json. Used when renaming a known person across meetings.
func (s *Session) Reformat(names transcript.Names) error {
	segs, err := s.Segments()
	if err != nil {
		return err
	}
	return s.writeFormattedWith(segs, "", names)
}

func (s *Session) writeTranscript(segs []transcript.Segment, title string) error {
	b, err := json.MarshalIndent(Result{Segments: segs}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeAtomic(s.Path(TranscriptJSON), b); err != nil {
		return err
	}
	return s.writeFormatted(segs, title)
}

// writeFormatted writes transcript.txt and .md with the speakers' names and
// active trim range applied.
func (s *Session) writeFormatted(segs []transcript.Segment, title string) error {
	return s.writeFormattedWith(segs, title, s.Names())
}

func (s *Session) writeFormattedWith(segs []transcript.Segment, title string, names transcript.Names) error {
	trimmed := transcript.Trim(segs, s.Meta.TrimStart, s.Meta.TrimEnd)
	h := s.Header(title)
	if err := writeAtomic(s.Path(TranscriptText), []byte(transcript.Format(h, trimmed, names, transcript.Plain))); err != nil {
		return err
	}
	return writeAtomic(s.Path(TranscriptMD), []byte(transcript.Format(h, trimmed, names, transcript.Markdown)))
}

// writeAtomic replaces a file through a temporary one, encrypting when a
// vault is active for path.
func writeAtomic(path string, b []byte) error {
	return vault.WriteFileAtomic(path, b)
}

// Header is the transcript's first line.
func (s *Session) Header(title string) transcript.Header {
	if title == "" {
		title = s.Meta.Title
	}
	return transcript.Header{Title: strings.TrimSpace(title), Start: s.Meta.Started, End: s.Meta.Ended, Language: Languages[s.Meta.Language]}
}

// Transcript reads the formatted transcript (markdown or plain).
func (s *Session) Transcript(markdown bool) (string, error) {
	name := TranscriptText
	if markdown {
		name = TranscriptMD
	}
	b, err := vault.ReadFile(s.Path(name))
	return string(b), err
}
