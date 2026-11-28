package session

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/motivated2die/flit/internal/notes"
	"github.com/motivated2die/flit/internal/vault"
)

// HasNotes reports whether the recording has non-empty notes on disk.
func (s *Session) HasNotes() bool {
	if s.notesState != 0 {
		return s.notesState == 2
	}
	st, err := os.Stat(s.Path(NotesFile))
	if err == nil && st.Size() > 0 {
		s.notesState = 2
		return true
	}
	s.notesState = 1
	return false
}

// Notes reads the recording's notes: notes.md, with the lines' typing
// times from notes.json (an empty doc when there are none).
func (s *Session) Notes() (notes.Doc, error) {
	b, err := vault.ReadFile(s.Path(NotesFile))
	if errors.Is(err, os.ErrNotExist) {
		return notes.Doc{}, nil
	}
	if err != nil {
		return notes.Doc{}, err
	}
	d := notes.Parse(string(b))
	var t notes.Times
	if tb, err := vault.ReadFile(s.Path(NotesTimesFile)); err == nil && json.Unmarshal(tb, &t) == nil {
		d.ApplyTimes(t)
	}
	return d, nil
}

// SaveNotes writes the notes (each file replaced whole); empty notes
// remove both files.
func (s *Session) SaveNotes(d notes.Doc) error {
	if d.Empty() {
		for _, f := range []string{NotesFile, NotesTimesFile} {
			if err := os.Remove(s.Path(f)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		s.notesState = 1
		return nil
	}
	if err := writeAtomic(s.Path(NotesFile), []byte(d.Markdown())); err != nil {
		return err
	}
	b, err := json.MarshalIndent(d.Times(), "", " ")
	if err != nil {
		return err
	}
	if err := writeAtomic(s.Path(NotesTimesFile), append(b, '\n')); err != nil {
		return err
	}
	s.notesState = 2
	return nil
}
