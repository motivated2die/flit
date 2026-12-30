package app

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/motivated2die/flit/internal/logx"
	"github.com/motivated2die/flit/internal/models"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/speakerid"
	"github.com/motivated2die/flit/internal/transcript"
	"github.com/motivated2die/flit/internal/ui"
)

// The speakers of a transcript: who was found, renaming them, voice
// suggestions/auto-tagging, enrolling voiceprints on confirmation, and
// finding them (again) for a recording whose audio was kept.

func (a *App) peoplePath() string {
	return filepath.Join(a.dataDir, speakerid.PeopleFile)
}

func (a *App) loadPeople() {
	lib, err := speakerid.LoadLibrary(a.peoplePath())
	if err != nil {
		logx.Printf("loading known people: %v", err)
	}
	a.people = lib
}

func (a *App) peopleLib() *speakerid.Library {
	if a.people == nil {
		a.loadPeople()
	}
	return a.people
}

func (a *App) savePeople() {
	if a.people == nil {
		return
	}
	if err := a.people.Save(a.peoplePath()); err != nil {
		logx.Printf("saving known people: %v", err)
	}
}

func (a *App) speakerModelID() string {
	if m, ok := models.Default(models.RoleSpeakerID, ""); ok {
		return m.ID
	}
	return "3dspeaker-campplus-en"
}

// sessionNames returns s's speaker names with known-person IDs resolved
// through the live People library, so renames appear immediately everywhere.
func (a *App) sessionNames(s *session.Session) transcript.Names {
	lib := a.peopleLib()
	return s.NamesShared().Resolve(func(id string) (string, bool) { // Resolve copies what it returns
		p := lib.ByID(id)
		if p == nil {
			return "", false
		}
		return p.Name, true
	})
}

// speakerSearchNames flattens resolved speaker labels for the Meetings search bar.
func speakerSearchNames(n transcript.Names) string {
	var parts []string
	if n.Me != "" {
		parts = append(parts, n.Me)
	}
	if n.Them != "" {
		parts = append(parts, n.Them)
	}
	for _, v := range n.MeSpeakers {
		if v != "" {
			parts = append(parts, v)
		}
	}
	for _, v := range n.Speakers {
		if v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, " ")
}

// seriesPeopleFor returns person IDs previously tagged in other sessions from
// the same recurring calendar meeting series.
func (a *App) seriesPeopleFor(s *session.Session) map[string]bool {
	if s == nil || s.Meta.Meeting == nil || !s.Meta.Meeting.Recurring {
		return nil
	}
	m := s.Meta.Meeting
	if m.Title == "" && m.UID == "" {
		return nil
	}
	out := map[string]bool{}
	for _, other := range a.sessions {
		if other.Meta.ID == s.Meta.ID || other.Meta.Meeting == nil || !other.Meta.Meeting.Recurring {
			continue
		}
		om := other.Meta.Meeting
		same := (m.UID != "" && om.UID == m.UID) || (m.Title != "" && strings.EqualFold(om.Title, m.Title))
		if !same {
			continue
		}
		for _, id := range other.Names().TaggedPersonIDs() {
			out[id] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// speakers returns the session's speakers, read once per change.
func (a *App) speakers(s *session.Session) []transcript.SpeakerSummary {
	if a.speakerCache == nil {
		a.speakerCache = map[string][]transcript.SpeakerSummary{}
	}
	if sp, ok := a.speakerCache[s.Meta.ID]; ok {
		return sp
	}
	segs, err := s.TrimmedSegments()
	if err != nil {
		return nil
	}
	sp := transcript.Speakers(segs)
	a.speakerCache[s.Meta.ID] = sp
	return sp
}

// forget drops what is cached of a session's transcript.
func (a *App) forget(s *session.Session) {
	delete(a.snippets, s.Meta.ID)
	delete(a.shownNames, s.Meta.ID)
	delete(a.previews, s.Meta.ID)
	delete(a.wordCounts, s.Meta.ID)
	delete(a.hasAudioMap, s.Meta.ID)
	delete(a.speakerCache, s.Meta.ID)
	delete(a.paraCache, s.Meta.ID)
	delete(a.searchText, s.Meta.ID)
}

// rename gives one speaker a name ("" goes back to the default) and
// rewrites the session's transcripts.
func (a *App) rename(s *session.Session, track transcript.Track, speaker int, name string) {
	a.assignSpeakerPerson(s, track, speaker, "", name)
}

// assignSpeakerPerson confirms a speaker label for a session slot and, when
// voice recognition is enabled (or an existing person is chosen), links it to a
// unique Person ID and enrolls a new distinct voiceprint vector (never saving audio).
func (a *App) assignSpeakerPerson(s *session.Session, track transcript.Track, speaker int, personID, rawName string) {
	name := strings.Join(strings.Fields(rawName), " ")
	names := s.Names()
	slot := transcript.SlotKey(track, speaker)
	var prevPersonID string
	if names.Meta != nil {
		prevPersonID = names.Meta[slot].PersonID
	}

	if name == "" && personID == "" {
		if a.cfg.SpeakerVoices || prevPersonID != "" {
			if a.peopleLib().RemoveBySlot(s.Meta.ID, string(track), speaker) > 0 {
				a.savePeople()
			}
		}
		names.SetSlot(track, speaker, "")
		if names.Meta != nil {
			prev := names.Meta[slot]
			names.Meta[slot] = transcript.SpeakerMeta{Contaminated: prev.Contaminated}
		}
		if err := s.SetNames(names); err != nil {
			logx.Printf("clearing speaker of %s: %v", s.Meta.ID, err)
		}
		a.pruneOrphanPerson(prevPersonID)
		a.forget(s)
		a.invalidate()
		return
	}

	if !a.cfg.SpeakerVoices && personID == "" {
		if prevPersonID != "" {
			if a.peopleLib().RemoveBySlot(s.Meta.ID, string(track), speaker) > 0 {
				a.savePeople()
			}
		}
		names.SetSlot(track, speaker, name)
		if names.Meta != nil {
			delete(names.Meta, slot)
		}
		if err := s.SetNames(names); err != nil {
			logx.Printf("renaming a speaker of %s: %v", s.Meta.ID, err)
		}
		a.pruneOrphanPerson(prevPersonID)
		a.forget(s)
		a.invalidate()
		return
	}

	lib := a.peopleLib()
	var person *speakerid.Person
	if personID != "" {
		person = lib.ByID(personID)
	}
	if person == nil && name != "" {
		p, _, err := lib.EnsurePerson(name, track == transcript.Me && speaker == 0)
		if err != nil {
			logx.Printf("creating known person in %s: %v", s.Meta.ID, err)
		} else {
			person = p
		}
	}

	if person == nil {
		names.SetSlot(track, speaker, name)
		if err := s.SetNames(names); err != nil {
			logx.Printf("renaming a speaker of %s: %v", s.Meta.ID, err)
		}
		a.forget(s)
		a.invalidate()
		return
	}

	// If this slot was previously enrolled under another name, detach it first.
	lib.RemoveBySlot(s.Meta.ID, string(track), speaker)

	names.SetSlot(track, speaker, person.Name)
	vf, _ := s.LoadSpeakerVectors()
	v, hasVec := vf.VectorForSlot(track, speaker)

	if names.Meta == nil {
		names.Meta = map[string]transcript.SpeakerMeta{}
	}
	prev := names.Meta[slot]
	meta := transcript.SpeakerMeta{
		PersonID:     person.ID,
		Confidence:   prev.Confidence,
		Confirmed:    true,
		Contaminated: hasVec && v.Contaminated,
	}
	if meta.Confidence == 0 {
		for _, c := range prev.Candidates {
			if c.PersonID == person.ID {
				meta.Confidence = c.Confidence
				break
			}
		}
	}
	if hasVec && len(v.Vector) > 0 && !v.Contaminated {
		var devHint string
		for _, d := range s.Meta.Devices {
			if d.Track == string(track) && d.Device != "" {
				devHint = d.Device
			}
		}
		added, _, err := lib.Enroll(person.ID, speakerid.Fingerprint{
			ModelID:    v.ModelID,
			Vector:     v.Vector,
			SessionID:  s.Meta.ID,
			Track:      string(track),
			Speaker:    speaker,
			DeviceHint: devHint,
			SpeechSec:  v.SpeechSec,
			Purity:     v.Purity,
		}, speakerid.DefaultNovelThreshold, speakerid.DefaultMaxFingerprintsPerPerson)
		if err != nil {
			logx.Printf("enrolling voiceprint for %s: %v", s.Meta.ID, err)
		} else if added && len(person.Fingerprints) > 0 {
			meta.FingerprintID = person.Fingerprints[len(person.Fingerprints)-1].ID
		}
	}
	names.Meta[slot] = meta

	a.savePeople()
	if err := s.SetNames(names); err != nil {
		logx.Printf("saving speaker of %s: %v", s.Meta.ID, err)
	}
	if prevPersonID != "" && prevPersonID != person.ID {
		a.pruneOrphanPerson(prevPersonID)
	}
	if a.cfg.SpeakerVoices {
		if _, err := s.MatchSpeakers(lib, a.seriesPeopleFor(s), a.speakerModelID(), a.cfg.SpeakerAutoTag); err != nil {
			logx.Printf("re-matching speakers of %s: %v", s.Meta.ID, err)
		}
	}
	a.forget(s)
	a.invalidate()
}

func (a *App) findSpeakers(s *session.Session) {
	if a.jobs == nil || a.finding != nil {
		return
	}
	a.finding = s
	a.jobs.addFindSpeakers(s)
	a.invalidate()
}

func (a *App) matchSessionVoices(s *session.Session) {
	if a.jobs == nil || a.matching {
		return
	}
	a.matching = true
	a.jobs.addMatchVoices(s)
	a.invalidate()
}

func (a *App) matchAllVoices() {
	if a.jobs == nil || a.matching {
		return
	}
	a.matching = true
	a.jobs.addMatchAllVoices()
	a.invalidate()
}

// onSpeakersFound runs on the UI thread when a find-speakers job is done.
func (a *App) onSpeakersFound(s *session.Session, err error) {
	a.finding = nil
	if err != nil {
		logx.Printf("finding speakers in %s: %v", s.Meta.ID, err)
	}
	a.forget(s)
	a.reloadSessions()
	a.invalidate()
}

// onVoicesMatched runs on the UI thread when voice extraction/matching completes.
func (a *App) onVoicesMatched(updated []*session.Session, err error) {
	a.matching = false
	if err != nil {
		logx.Printf("matching voices: %v", err)
	}
	for _, s := range updated {
		if s != nil {
			a.forget(s)
		}
	}
	a.reloadSessions()
	a.invalidate()
}

// minInlineSuggestConfidence is the minimum voice-match confidence percentage
// shown as a pre-filled inline suggestion inside a speaker's text box.
// Lower-confidence candidates still appear in the dropdown popover on click.
const minInlineSuggestConfidence = 60

// speakersCard lists the transcript's speakers, each with a field to name
// them, autocomplete suggestions from known people, and one-click voice hints.
func (a *App) speakersCard(s *session.Session) ui.Node {
	names := a.sessionNames(s)
	lib := a.peopleLib()
	audio := a.hasAudio(s)
	sps := a.speakers(s)
	ids := make([]string, len(sps))
	for i, sp := range sps {
		ids[i] = fmt.Sprintf("speaker:%s:%s:%d", s.Meta.ID, sp.Track, sp.Speaker)
	}
	var rows []ui.Node
	for i, sp := range sps {
		sp := sp
		if i > 0 {
			rows = append(rows, ui.Divider{})
		}
		slot := transcript.SlotKey(sp.Track, sp.Speaker)
		meta := names.Meta[slot]
		value, placeholder := "", names.Label(sp.Track, sp.Speaker)
		switch {
		case sp.Track == transcript.Me && sp.Speaker == 0:
			value = names.Me
		case sp.Track == transcript.Me:
			value = names.MeSpeakers[sp.Speaker]
		case sp.Speaker == 0:
			value = names.Them
		default:
			value = names.Speakers[sp.Speaker]
		}

		detail := fmt.Sprintf("%s · first at %s", roughDuration(sp.Talk), transcript.Clock(sp.First))
		if sp.Track == transcript.Me {
			detail = "Your microphone · " + detail
		}
		hasInline := value == "" && !meta.Confirmed && !meta.AutoTagged && len(meta.Candidates) > 0 && meta.Candidates[0].Confidence >= minInlineSuggestConfidence
		if meta.AutoTagged && meta.Confidence > 0 {
			detail += fmt.Sprintf(" · %d%% auto-matched", meta.Confidence)
		}
		if meta.Contaminated {
			detail += " · Mixed voices (not fingerprinted)"
		}

		quote := "“" + sp.Quote + "”"
		if sp.Quote == "" {
			quote = "(nothing said)"
		}
		id := ids[i]
		prevID, nextID := "", ""
		if i > 0 {
			prevID = ids[i-1]
		}
		if i+1 < len(ids) {
			nextID = ids[i+1]
		}

		var suggestFn func(string) []ui.Suggestion
		if a.cfg.SpeakerVoices || len(lib.People) > 0 {
			cands := meta.Candidates
			suggestFn = func(query string) []ui.Suggestion {
				q := strings.ToLower(strings.TrimSpace(query))
				var out []ui.Suggestion
				used := map[string]bool{}
				for _, c := range cands {
					c := c
					if q != "" && !strings.Contains(strings.ToLower(c.PersonName), q) {
						continue
					}
					used[c.PersonID] = true
					out = append(out, ui.Suggestion{
						Label:  c.PersonName,
						Detail: fmt.Sprintf("%d%% match", c.Confidence),
						OnSelect: func() {
							a.assignSpeakerPerson(s, sp.Track, sp.Speaker, c.PersonID, c.PersonName)
						},
					})
				}
				for _, p := range lib.People {
					p := p
					if used[p.ID] {
						continue
					}
					if q != "" && !strings.Contains(strings.ToLower(p.Name), q) {
						continue
					}
					out = append(out, ui.Suggestion{
						Label:  p.Name,
						Detail: "known",
						OnSelect: func() {
							a.assignSpeakerPerson(s, sp.Track, sp.Speaker, p.ID, p.Name)
						},
					})
				}
				return out
			}
		}

		field := ui.TextField{
			ID: id, Value: value, Placeholder: placeholder, W: 220, MaxLen: 40,
			ShowEditIcon: true,
			TabPrev:      prevID, TabNext: nextID,
			Suggestions: suggestFn,
			OnCommit:    func(name string) { a.rename(s, sp.Track, sp.Speaker, name) },
		}
		if hasInline {
			top := meta.Candidates[0]
			field.InlineSuggest = top.PersonName
			field.InlineSuggestDetail = fmt.Sprintf("%d%%", top.Confidence)
			field.OnAccept = func() {
				a.assignSpeakerPerson(s, sp.Track, sp.Speaker, top.PersonID, top.PersonName)
			}
		}

		row := ui.Node(ui.SettingRow{Label: quote, Detail: detail, Control: field})
		if audio {
			glyph := ui.GlyphPlay
			playing := a.speakerPlaying(s, sp.Track, sp.Speaker)
			if playing {
				glyph = ui.GlyphPause
			}
			label := names.Label(sp.Track, sp.Speaker)
			row = ui.HStack{Gap: 12, Items: []ui.Node{
				ui.RoundButton{ID: id + ":play", Glyph: glyph, Active: playing, H: 52, OnClick: func() { a.toggleSpeaker(s, sp.Track, sp.Speaker, label) }},
				row,
			}}
		}
		rows = append(rows, row)
	}
	items := []ui.Node{ui.Card{Gap: 2, Items: rows}}

	hint := "Click a name to change it. Two speakers with the same name read as one person."
	if audio {
		hint = "Play a speaker to hear them where nobody else talks, and click a name to change it. Two speakers with the same name read as one person."
	}
	switch {
	case a.matching:
		hint = "Matching voices against known people…"
	case a.finding != nil && a.finding.Dir == s.Dir:
		if a.transcribeOnGPU(a.sampleDebug()) {
			hint = "Analyzing the audio for speakers on the graphics processor…"
		} else {
			hint = "Analyzing the audio for speakers…"
		}
	case s.Meta.SpeakersError != "":
		hint = "Telling the speakers apart failed: " + s.Meta.SpeakersError
	case s.Meta.Speakers == 0 && s.Meta.MeSpeakers == 0 && a.hasAudio(s):
		hint = "Each track is one speaker here. Analyzing the audio again tells up to eight people apart per track (about 2 minutes per hour of audio on CPU)."
	}
	items = append(items, ui.Para{Text: hint, Muted: true, Small: true})
	return ui.VStack{Gap: 8, Items: items}
}

// analyzeLink runs speaker analysis (and opt-in voice matching) beside the
// Speakers caption; nil when there is no audio or it is busy.
func (a *App) analyzeLink(s *session.Session) ui.Node {
	busy := a.finding != nil || a.matching || (a.working != nil && a.working.Dir == s.Dir)
	if !a.hasAudio(s) || busy { // cached: this is built every frame
		return nil
	}
	label := "Analyze speakers"
	if s.Meta.Speakers > 0 || s.Meta.MeSpeakers > 0 {
		label = "Analyze speakers again"
	}
	links := []ui.Node{
		ui.Link{ID: "session:speakers", Glyph: ui.GlyphRefresh, Label: label, OnClick: func() { a.findSpeakers(s) }},
	}
	if a.cfg.SpeakerVoices {
		links = append([]ui.Node{
			ui.Link{ID: "session:matchvoices", Glyph: ui.GlyphPeople, Label: "Match voices", OnClick: func() { a.matchSessionVoices(s) }},
		}, links...)
	}
	if len(links) == 1 {
		return links[0]
	}
	return ui.HStack{Gap: 14, Right: true, Items: links}
}

// hasSpeakerVectors reports whether s already extracted speaker vectors on disk.
func hasSpeakerVectors(s *session.Session) bool {
	vf, err := s.LoadSpeakerVectors()
	return err == nil && len(vf.Vectors) > 0
}

var _ = slices.Contains[[]string, string]
