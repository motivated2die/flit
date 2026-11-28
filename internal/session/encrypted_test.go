package session

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/motivated2die/flit/internal/audio/m4a"
	"github.com/motivated2die/flit/internal/notes"
	"github.com/motivated2die/flit/internal/pipeline"
	"github.com/motivated2die/flit/internal/transcript"
	"github.com/motivated2die/flit/internal/vault"
)

type encTestEngine struct{}

func (encTestEngine) VAD(_ context.Context, pcm []float32) ([]float32, int, error) {
	const frameSamples = 512
	n := max(1, len(pcm)/frameSamples)
	probs := make([]float32, n)
	for i := range probs {
		probs[i] = 0.9
	}
	return probs, frameSamples, nil
}

func (encTestEngine) Transcribe(_ context.Context, _ []float32, _ pipeline.Options) ([]pipeline.Segment, error) {
	return []pipeline.Segment{{
		T0:    0,
		T1:    2000,
		Text:  "Secret project roadmap discussion",
		Words: []pipeline.Word{{Text: "Secret", T0: 0, T1: 400}},
	}}, nil
}

func TestEncryptedSessionLifecycleZeroPlaintextAndFailClosed(t *testing.T) {
	dir := t.TempDir()
	p, err := vault.PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	v, err := p.Commit(dir)
	if err != nil {
		t.Fatal(err)
	}
	unreg := vault.RegisterDir(dir, v)
	defer func() {
		unreg()
		v.Close()
	}()

	s, err := Create(dir, Meta{
		Provider: "teams",
		Title:    "Confidential Board Review",
		Language: "en",
		Started:  time.Date(2026, 11, 28, 15, 0, 0, 0, time.Local),
		Meeting:  &MeetingInfo{Title: "Confidential Board Review", Link: "https://teams.example/secret-join"},
	})
	if err != nil {
		t.Fatal(err)
	}

	writeWAV(t, s.Path(MeFile), 2.0, 0.1)
	writeWAV(t, s.Path(ThemFile), 2.0, 0.2)

	if err := s.Transcribe(context.Background(), encTestEngine{}, pipeline.Options{Language: "en"}, "", nil); err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if err := s.SetNames(transcript.Names{
		Me:       "Alice",
		Speakers: map[int]string{1: "Bob Confidential"},
	}); err != nil {
		t.Fatal(err)
	}
	doc := notes.Parse("## Decisions\n- Approve Secret Alpha")
	if err := s.SaveNotes(doc); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSummary("Summary of Confidential Board Review", SummaryInfo{
		Model:       "qwen3.5-4b",
		Instruction: "Focus on Secret Alpha",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSpeakerVectors(VectorFile{
		ModelID: "test",
		Vectors: []SpeakerVector{{Track: transcript.Me, Speaker: 0, Vector: []float32{0.1, 0.2, 0.3}}},
	}); err != nil {
		t.Fatal(err)
	}

	// Verify every file inside the session directory is FLIT-encrypted and contains ZERO plaintext secrets.
	forbidden := []string{
		"Confidential Board Review",
		"secret-join",
		"Secret project roadmap",
		"Alice",
		"Bob Confidential",
		"Approve Secret Alpha",
		"Focus on Secret Alpha",
		"RIFF",
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 10 {
		t.Fatalf("expected >= 10 files in session dir, got %d", len(entries))
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		raw, err := os.ReadFile(s.Path(e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if !vault.IsEncryptedHeader(raw) {
			t.Fatalf("session file %s is NOT encrypted", e.Name())
		}
		for _, word := range forbidden {
			if bytes.Contains(raw, []byte(word)) {
				t.Fatalf("session file %s leaked plaintext %q", e.Name(), word)
			}
		}
	}

	// Verify reading everything back through Session APIs works seamlessly.
	list := List(dir)
	if len(list) != 1 || list[0].Meta.Title != "Confidential Board Review" {
		t.Fatalf("List mismatch: %+v", list)
	}
	txt, err := list[0].Transcript(false)
	if err != nil || !strings.Contains(txt, "Secret project roadmap discussion") {
		t.Fatalf("Transcript: %q err=%v", txt, err)
	}
	loadedNotes, err := list[0].Notes()
	if err != nil || !strings.Contains(loadedNotes.Markdown(), "Approve Secret Alpha") {
		t.Fatalf("Notes: %q err=%v", loadedNotes.Markdown(), err)
	}
	loadedSum, sumInfo, err := list[0].Summary()
	if err != nil || !strings.Contains(loadedSum, "Confidential Board Review") || sumInfo.Instruction != "Focus on Secret Alpha" {
		t.Fatalf("Summary: %q %+v err=%v", loadedSum, sumInfo, err)
	}
	if vf, err := list[0].LoadSpeakerVectors(); err != nil || len(vf.Vectors) != 1 {
		t.Fatalf("LoadSpeakerVectors: %+v err=%v", vf, err)
	}

	// Crash recovery of an encrypted .aac recording also works.
	if m4a.Available() {
		s2, err := Create(dir, Meta{Language: "en", Started: time.Now(), State: Recording})
		if err != nil {
			t.Fatal(err)
		}
		w, err := m4a.Create(s2.Path(MeM4A), m4a.Format{SampleRate: 48000, Channels: 1})
		if err != nil {
			t.Fatal(err)
		}
		_ = w.Write(make([]float32, 48000))
		_ = w.Sync()
		// Close underlying writer only by removing/renaming? Wait: w.Close remuxes; simulate crash via Recover directly after closing?
		// Instead write a fresh encrypted .aac via w and keep a copy before Close.
		aacCopy, _ := os.ReadFile(s2.Path(MeM4A + m4a.ScratchSuffix))
		_ = w.Close()
		_ = os.Remove(s2.Path(MeM4A))
		_ = os.WriteFile(s2.Path(MeM4A+m4a.ScratchSuffix), aacCopy, 0o600)
		s2.Meta.State = Recording
		_ = s2.Save()

		todo := Recover(dir)
		if len(todo) != 1 || !s2.Has(MeM4A) || !vault.IsEncryptedFile(s2.Path(MeM4A)) {
			t.Fatalf("Recover encrypted .aac failed: todo=%d hasM4A=%v", len(todo), s2.Has(MeM4A))
		}
	}

	// When locked (unregistered), Load/Segments/Notes/Summary fail closed with ErrVaultLocked.
	unreg()
	if _, err := Load(s.Dir); !errors.Is(err, vault.ErrVaultLocked) {
		t.Fatalf("locked Load: got %v, want ErrVaultLocked", err)
	}
	if _, err := s.Transcript(false); !errors.Is(err, vault.ErrVaultLocked) {
		t.Fatalf("locked Transcript: got %v, want ErrVaultLocked", err)
	}
	if _, err := s.Notes(); !errors.Is(err, vault.ErrVaultLocked) {
		t.Fatalf("locked Notes: got %v, want ErrVaultLocked", err)
	}
	if _, _, err := s.Summary(); !errors.Is(err, vault.ErrVaultLocked) {
		t.Fatalf("locked Summary: got %v, want ErrVaultLocked", err)
	}
	if got := List(dir); len(got) != 0 {
		t.Fatalf("locked List should skip unreadable encrypted sessions, got %d", len(got))
	}
	_ = filepath.Base(dir)
}
