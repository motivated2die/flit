package transcript

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Header describes the session at the top of a formatted transcript.
type Header struct {
	Title    string // e.g. "Teams meeting"
	Start    time.Time
	End      time.Time
	Language string // display name, e.g. "German"
}

// Names labels speakers. Empty fields fall back to "Me", "Them",
// "Room 1", "Room 2", … (for diarized Me) and "Speaker 1", "Speaker 2", …
// (for diarized Them). Two speakers given the same name read as one person
// (their consecutive turns join into one paragraph).
type Names struct {
	Me         string                 `json:"me,omitempty"`
	Them       string                 `json:"them,omitempty"`
	MeSpeakers map[int]string         `json:"meSpeakers,omitempty"` // Me's diarized speakers by number
	Speakers   map[int]string         `json:"speakers,omitempty"`   // Them's diarized speakers by number
	Meta       map[string]SpeakerMeta `json:"meta,omitempty"`       // voice identity metadata by SlotKey
}

// SpeakerCandidate is a ranked voice-match suggestion for an unconfirmed slot.
type SpeakerCandidate struct {
	PersonID   string `json:"personId"`
	PersonName string `json:"personName,omitempty"`
	Confidence int    `json:"confidence"`
}

// SpeakerMeta records how a diarized speaker slot links to a known person
// and what voice matches were found.
type SpeakerMeta struct {
	PersonID      string             `json:"personId,omitempty"`
	Confidence    int                `json:"confidence,omitempty"`
	AutoTagged    bool               `json:"autoTagged,omitempty"`
	Confirmed     bool               `json:"confirmed,omitempty"`
	Contaminated  bool               `json:"contaminated,omitempty"`
	FingerprintID string             `json:"fingerprintId,omitempty"`
	Candidates    []SpeakerCandidate `json:"candidates,omitempty"`
}

// SlotKey identifies a speaker slot (e.g. "them:1", "me:2", "me", "them").
func SlotKey(track Track, speaker int) string {
	if speaker <= 0 {
		return string(track)
	}
	return fmt.Sprintf("%s:%d", track, speaker)
}

// ParseSlotKey splits a SlotKey back into track and speaker number.
func ParseSlotKey(slot string) (Track, int, bool) {
	if slot == string(Me) {
		return Me, 0, true
	}
	if slot == string(Them) {
		return Them, 0, true
	}
	t, s, ok := strings.Cut(slot, ":")
	if !ok {
		return "", 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	if t == string(Me) {
		return Me, n, true
	}
	if t == string(Them) {
		return Them, n, true
	}
	return "", 0, false
}

// SetSlot stores a display label on the appropriate field of Names.
func (n *Names) SetSlot(track Track, speaker int, name string) {
	name = strings.TrimSpace(name)
	if speaker > 0 {
		if track == Me {
			if n.MeSpeakers == nil {
				n.MeSpeakers = map[int]string{}
			}
			if name == "" {
				delete(n.MeSpeakers, speaker)
			} else {
				n.MeSpeakers[speaker] = name
			}
			return
		}
		if n.Speakers == nil {
			n.Speakers = map[int]string{}
		}
		if name == "" {
			delete(n.Speakers, speaker)
		} else {
			n.Speakers[speaker] = name
		}
		return
	}
	if track == Me {
		n.Me = name
	} else {
		n.Them = name
	}
}

// Clone returns a deep copy of n: changing it leaves n as it was. Nil maps
// stay nil, so JSON from the copy matches JSON from n.
func (n Names) Clone() Names {
	out := n
	if n.MeSpeakers != nil {
		out.MeSpeakers = make(map[int]string, len(n.MeSpeakers))
		for k, v := range n.MeSpeakers {
			out.MeSpeakers[k] = v
		}
	}
	if n.Speakers != nil {
		out.Speakers = make(map[int]string, len(n.Speakers))
		for k, v := range n.Speakers {
			out.Speakers[k] = v
		}
	}
	if n.Meta != nil {
		out.Meta = make(map[string]SpeakerMeta, len(n.Meta))
		for k, m := range n.Meta {
			if m.Candidates != nil {
				m.Candidates = append([]SpeakerCandidate(nil), m.Candidates...)
			}
			out.Meta[k] = m
		}
	}
	return out
}

// Resolve returns a copy of n whose known person IDs and candidate names are
// updated from lookup, so renaming a person retroactively updates all meetings.
// It never changes n (callers resolve names kept in memory).
func (n Names) Resolve(lookup func(personID string) (string, bool)) Names {
	out := n
	if n.MeSpeakers != nil { // also an empty one: SetSlot below may add to it
		out.MeSpeakers = make(map[int]string, len(n.MeSpeakers))
		for k, v := range n.MeSpeakers {
			out.MeSpeakers[k] = v
		}
	}
	if n.Speakers != nil {
		out.Speakers = make(map[int]string, len(n.Speakers))
		for k, v := range n.Speakers {
			out.Speakers[k] = v
		}
	}
	if len(n.Meta) == 0 || lookup == nil {
		return out
	}
	out.Meta = make(map[string]SpeakerMeta, len(n.Meta))
	for k, m := range n.Meta {
		if m.PersonID != "" {
			if name, ok := lookup(m.PersonID); ok && name != "" {
				if track, spk, valid := ParseSlotKey(k); valid {
					out.SetSlot(track, spk, name)
				}
			}
		}
		if len(m.Candidates) > 0 {
			cands := make([]SpeakerCandidate, 0, len(m.Candidates))
			for _, c := range m.Candidates {
				if name, ok := lookup(c.PersonID); ok && name != "" {
					c.PersonName = name
				}
				cands = append(cands, c)
			}
			m.Candidates = cands
		}
		out.Meta[k] = m
	}
	return out
}

// TaggedPersonIDs returns the unique known-person IDs that are either
// user-confirmed or high-confidence auto-tagged in this session.
func (n Names) TaggedPersonIDs() []string {
	if len(n.Meta) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var ids []string
	for _, m := range n.Meta {
		if m.PersonID == "" || (!m.Confirmed && !m.AutoTagged) || seen[m.PersonID] {
			continue
		}
		seen[m.PersonID] = true
		ids = append(ids, m.PersonID)
	}
	return ids
}

// Of is the label of a segment's speaker.
func (n Names) Of(s Segment) string { return n.of(s) }

// Label is the label of Me (track Me, speaker 0), one of Me's diarized
// speakers, an undiarized Them (speaker 0), or one of Them's speakers.
func (n Names) Label(track Track, speaker int) string {
	return n.of(Segment{Track: track, Speaker: speaker})
}

func (n Names) of(s Segment) string {
	if s.Track == Me {
		if s.Speaker > 0 {
			if name := n.MeSpeakers[s.Speaker]; name != "" {
				return name
			}
			return fmt.Sprintf("Room %d", s.Speaker)
		}
		return or(n.Me, "Me")
	}
	if s.Speaker > 0 {
		if name := n.Speakers[s.Speaker]; name != "" {
			return name
		}
		return fmt.Sprintf("Speaker %d", s.Speaker)
	}
	return or(n.Them, "Them")
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Paragraph is consecutive speech of one speaker.
type Paragraph struct {
	Speaker string
	Track   Track
	Start   time.Duration
	End     time.Duration // the end of its last segment
	Text    string
}

// Paragraphs joins consecutive segments of the same speaker that are less
// than maxGap apart (segments must be in time order, as Merge returns them).
func Paragraphs(segs []Segment, names Names, maxGap time.Duration) []Paragraph {
	var out []Paragraph
	var lastEnd time.Duration
	for _, s := range segs {
		text := strings.TrimSpace(s.Text)
		if text == "" {
			continue
		}
		who := names.of(s)
		if n := len(out); n > 0 && out[n-1].Speaker == who && s.Start-lastEnd < maxGap {
			out[n-1].Text += " " + text
			out[n-1].End = max(out[n-1].End, s.End)
		} else {
			out = append(out, Paragraph{Speaker: who, Track: s.Track, Start: s.Start, End: s.End, Text: text})
		}
		lastEnd = max(lastEnd, s.End)
	}
	return out
}

// Style selects the output format.
type Style int

const (
	Plain    Style = iota // [00:06] Speaker 1: text
	Markdown              // **Them 1** · 00:06 \n text
)

// Format renders the transcript for the clipboard.
func Format(h Header, segs []Segment, names Names, style Style) string {
	var b strings.Builder
	if line := headerLine(h); line != "" {
		if style == Markdown {
			b.WriteString("### ")
		}
		b.WriteString(line)
		b.WriteString("\n\n")
	}
	paras := Paragraphs(segs, names, 3*time.Second)
	for i, p := range paras {
		if style == Markdown {
			fmt.Fprintf(&b, "**%s** · %s  \n%s\n", p.Speaker, Clock(p.Start), p.Text)
			if i < len(paras)-1 {
				b.WriteString("\n")
			}
		} else {
			fmt.Fprintf(&b, "[%s] %s: %s\n", Clock(p.Start), p.Speaker, p.Text)
		}
	}
	return b.String()
}

func headerLine(h Header) string {
	var parts []string
	if h.Title != "" {
		parts = append(parts, h.Title)
	}
	if !h.Start.IsZero() {
		when := h.Start.Format("2006-01-02 15:04")
		if !h.End.IsZero() {
			when += "–" + h.End.Format("15:04")
		}
		parts = append(parts, when)
	}
	if h.Language != "" {
		parts = append(parts, h.Language)
	}
	return strings.Join(parts, " · ")
}

// Clock formats an offset as m:ss under an hour, h:mm:ss beyond.
func Clock(d time.Duration) string {
	s := int(d / time.Second)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}
