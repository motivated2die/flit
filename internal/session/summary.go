package session

import (
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/motivated2die/flit/internal/vault"
)

// SummaryInfo is how a recording's summary was written (summary.json):
// enough to show it, judge it and write it again, never its text.
type SummaryInfo struct {
	Written     time.Time `json:"written"`
	Model       string    `json:"model"`   // models.Model ID
	Runtime     string    `json:"runtime"` // llama.cpp build
	Device      string    `json:"device"`  // cpu, gpu-prefill, gpu
	Approach    string    `json:"approach"`
	Language    string    `json:"language"`
	Instruction string    `json:"instruction,omitempty"` // the user's own addition
	Seconds     float64   `json:"seconds"`               // how long writing it took
	Read        int       `json:"read"`                  // tokens read
	Wrote       int       `json:"wrote"`                 // tokens written
	Edited      bool      `json:"edited,omitempty"`      // the user changed it since
}

// HasSummary reports whether the recording has a non-empty summary on disk.
func (s *Session) HasSummary() bool {
	if s.summaryState != 0 {
		return s.summaryState == 2
	}
	st, err := os.Stat(s.Path(SummaryFile))
	if err == nil && st.Size() > 0 {
		s.summaryState = 2
		return true
	}
	s.summaryState = 1
	return false
}

// Summary returns the recording's summary Markdown and how it was written;
// "" when there is none.
func (s *Session) Summary() (string, SummaryInfo, error) {
	var info SummaryInfo
	b, err := vault.ReadFile(s.Path(SummaryFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", info, nil
	}
	if err != nil {
		return "", info, err
	}
	if ib, err := vault.ReadFile(s.Path(SummaryInfoFile)); err == nil {
		json.Unmarshal(ib, &info)
	}
	return string(b), info, nil
}

// SaveSummary writes the summary and how it was written.
func (s *Session) SaveSummary(md string, info SummaryInfo) error {
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	if err := writeAtomic(s.Path(SummaryInfoFile), append(b, '\n')); err != nil {
		return err
	}
	if err := writeAtomic(s.Path(SummaryFile), []byte(md)); err != nil {
		return err
	}
	if len(md) > 0 {
		s.summaryState = 2
	} else {
		s.summaryState = 1
	}
	return nil
}

// RemoveSummary deletes the summary.
func (s *Session) RemoveSummary() error {
	for _, f := range []string{SummaryFile, SummaryInfoFile} {
		if err := os.Remove(s.Path(f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	s.summaryState = 1
	return nil
}
