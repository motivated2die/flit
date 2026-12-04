package app

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/motivated2die/flit/internal/logx"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/speakerid"
	"github.com/motivated2die/flit/internal/transcript"
	"github.com/motivated2die/flit/internal/ui"
)

const pagePeople = "people"

type personMeeting struct {
	s          *session.Session
	autoTagged bool
}

func (a *App) enableSpeakerVoices() {
	a.cfg.SpeakerVoices = true
	a.save()
	if a.jobs != nil {
		a.jobs.prepare()
	}
	a.invalidate()
}

func (a *App) renameKnownPerson(id, newName string) {
	lib := a.peopleLib()
	if err := lib.RenamePerson(id, newName); err != nil {
		a.personErr = err.Error()
		a.invalidate()
		return
	}
	a.personErr = ""
	a.savePeople()
	for _, s := range a.sessions {
		if s.Meta.State != session.Ready {
			continue
		}
		if !slices.Contains(s.Names().TaggedPersonIDs(), id) {
			continue
		}
		if err := s.Reformat(a.sessionNames(s)); err != nil {
			logx.Printf("updating transcripts after person rename in %s: %v", s.Meta.ID, err)
		}
		a.forget(s)
	}
	a.invalidate()
}

func (a *App) unlinkPersonFromSessions(personID string) {
	for _, s := range a.sessions {
		n := s.Names()
		if len(n.Meta) == 0 {
			continue
		}
		resolved := a.sessionNames(s)
		changed := false
		for slot, m := range n.Meta {
			tr, spk, valid := transcript.ParseSlotKey(slot)
			if personID == "" || m.PersonID == personID {
				if valid && m.AutoTagged && !m.Confirmed {
					n.SetSlot(tr, spk, "")
				} else if valid && m.Confirmed {
					// Preserve user-confirmed speaker label as plain text when unlinking.
					n.SetSlot(tr, spk, resolved.Label(tr, spk))
				}
				if personID == "" {
					delete(n.Meta, slot)
				} else {
					m.PersonID = ""
					m.AutoTagged = false
					m.Confirmed = false
					m.Confidence = 0
					m.FingerprintID = ""
					n.Meta[slot] = m
				}
				changed = true
			}
			if len(m.Candidates) > 0 {
				var kept []transcript.SpeakerCandidate
				if personID != "" {
					for _, c := range m.Candidates {
						if c.PersonID != personID {
							kept = append(kept, c)
						}
					}
				}
				if len(kept) != len(m.Candidates) {
					m.Candidates = kept
					if personID == "" || m.PersonID != personID {
						n.Meta[slot] = m
					}
					changed = true
				}
			}
		}
		if len(n.Meta) == 0 {
			n.Meta = nil
		}
		if changed {
			if err := s.SetNames(n); err != nil {
				logx.Printf("unlinking person from %s: %v", s.Meta.ID, err)
			}
			a.forget(s)
		}
	}
}

func (a *App) deleteKnownPerson(id string) {
	if !a.peopleLib().DeletePerson(id) {
		return
	}
	a.personErr = ""
	a.savePeople()
	a.unlinkPersonFromSessions(id)
	a.countUsage()
	a.invalidate()
}

func (a *App) deletePersonFingerprint(personID, fpID string) {
	if !a.peopleLib().DeleteFingerprint(personID, fpID) {
		return
	}
	a.savePeople()
	a.countUsage()
	a.invalidate()
}

func (a *App) deleteAllPeople() {
	a.people = speakerid.NewLibrary()
	a.personErr = ""
	if err := os.Remove(a.peoplePath()); err != nil && !os.IsNotExist(err) {
		logx.Printf("deleting known people: %v", err)
	}
	a.unlinkPersonFromSessions("")
	a.afterCleanup()
}

// personMeetings returns ready meetings in which personID is either
// user-confirmed or high-confidence auto-tagged (suggestions are excluded).
func (a *App) personMeetings(personID string) []personMeeting {
	return a.meetingsByPerson()[personID]
}

// meetingsByPerson is personMeetings for everyone at once, in one pass over
// the meetings (the People page needs every person's on every frame).
func (a *App) meetingsByPerson() map[string][]personMeeting {
	out := map[string][]personMeeting{}
	for _, s := range a.sessions {
		if s.Meta.State != session.Ready {
			continue
		}
		n := s.NamesShared()           // only read
		confirmed := map[string]bool{} // person → confirmed somewhere in s (false: only auto-tagged)
		var order []string
		for _, m := range n.Meta {
			if m.PersonID == "" || (!m.Confirmed && !m.AutoTagged) {
				continue
			}
			c, seen := confirmed[m.PersonID]
			if !seen {
				order = append(order, m.PersonID)
			}
			confirmed[m.PersonID] = c || m.Confirmed
		}
		for _, id := range order {
			out[id] = append(out[id], personMeeting{s: s, autoTagged: !confirmed[id]})
		}
	}
	return out
}

// pruneOrphanPerson removes a known-person record when clearing or replacing a
// speaker slot leaves them with no tagged meetings and no saved voiceprints
// (for instance after a typo while naming a new speaker).
func (a *App) pruneOrphanPerson(id string) {
	if id == "" {
		return
	}
	lib := a.peopleLib()
	p := lib.ByID(id)
	if p == nil || len(p.Fingerprints) > 0 || len(a.personMeetings(id)) > 0 {
		return
	}
	if !lib.DeletePerson(id) {
		return
	}
	a.savePeople()
	a.unlinkPersonFromSessions(id)
	a.countUsage()
}

func (a *App) toggleExpandPerson(id string) {
	if a.expandedPeople == nil {
		a.expandedPeople = map[string]bool{}
	}
	a.expandedPeople[id] = !a.expandedPeople[id]
	a.invalidate()
}

func (a *App) setPeopleSearch(q string) {
	if q != a.peopleSearch {
		a.peopleSearch = q
		a.invalidate()
	}
}

func (a *App) filteredPeople() []speakerid.Person {
	lib := a.peopleLib()
	terms := strings.Fields(strings.ToLower(a.peopleSearch))
	var out []speakerid.Person
	for _, p := range lib.People {
		if len(terms) > 0 {
			low := strings.ToLower(p.Name)
			ok := true
			for _, t := range terms {
				if !strings.Contains(low, t) {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
		}
		out = append(out, p)
	}
	lower := make(map[string]string, len(out))
	for _, p := range out {
		lower[p.ID] = strings.ToLower(p.Name)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsMe != out[j].IsMe {
			return out[i].IsMe
		}
		return lower[out[i].ID] < lower[out[j].ID]
	})
	return out
}

// personCard builds a compact collapsible card: collapsed by default with a
// person icon, inline-editable larger name heading, summary meta line, and a
// hover chevron that expands to reveal recent meetings, voiceprints, and delete.
func (a *App) personCard(p speakerid.Person, meetings []personMeeting, expanded bool) ui.Node {
	cardID := "person:card:" + p.ID
	nameID := "person:name:" + p.ID
	header := ui.PersonHeader{
		ID:       cardID,
		NameID:   nameID,
		NameText: p.Name,
		Glyph:    ui.GlyphUser,
		Expanded: expanded,
		Detail:   fmt.Sprintf("%s · %s", plural(len(meetings), "meeting"), plural(len(p.Fingerprints), "voiceprint")),
		OnToggle: func() { a.toggleExpandPerson(p.ID) },
		Title: ui.TextField{
			ID:          nameID,
			Heading:     true,
			Value:       p.Name,
			Placeholder: "Unnamed",
			MaxLen:      40,
			OnCommit:    func(v string) { a.renameKnownPerson(p.ID, v) },
		},
	}

	cardItems := []ui.Node{header}
	if expanded {
		var body []ui.Node
		if len(meetings) > 0 {
			body = append(body, ui.Caption("Recent meetings"))
			limit := min(5, len(meetings))
			for i := 0; i < limit; i++ {
				pm := meetings[i]
				s := pm.s
				label := sessionTitle(s) + " · " + s.Meta.Started.Format("2 Jan 2006")
				if pm.autoTagged {
					label += " · auto"
				}
				body = append(body, ui.Link{
					ID:      fmt.Sprintf("person:sess:%s:%s", p.ID, s.Meta.ID),
					Label:   label,
					OnClick: func() { a.go_(pageSession + s.Meta.ID) },
				})
			}
			if len(meetings) > limit {
				body = append(body, ui.Label{
					Text:  fmt.Sprintf("…and %d earlier", len(meetings)-limit),
					Muted: true,
				})
			}
		}
		if len(p.Fingerprints) > 0 {
			if len(body) > 0 {
				body = append(body, ui.Divider{})
			}
			body = append(body, ui.Caption("Voiceprints"))
			for _, fp := range p.Fingerprints {
				fp := fp
				fpLabel := fp.CreatedAt.Local().Format("2 Jan 2006 · 15:04")
				if fp.SessionID != "" {
					if sess := a.sessionByID(fp.SessionID); sess != nil {
						fpLabel = sessionTitle(sess) + " · " + fpLabel
					}
				}
				fpDetail := fmt.Sprintf("%.0fs speech", fp.SpeechSec)
				if fp.DeviceHint != "" {
					fpDetail += " · " + fp.DeviceHint
				}
				body = append(body, ui.SettingRow{
					Label:   fpLabel,
					Detail:  fpDetail,
					Control: a.confirmButtonAs("person:delfp:"+p.ID+":"+fp.ID, "Delete", "Click again", false, func() { a.deletePersonFingerprint(p.ID, fp.ID) }),
				})
			}
		}
		if len(body) > 0 {
			body = append(body, ui.Divider{})
		}
		body = append(body, ui.SettingRow{
			Label:   "Remove person",
			Detail:  "Removes them and all saved voiceprints",
			Control: a.confirmButtonAs("person:del:"+p.ID, "Delete", "Click again", false, func() { a.deleteKnownPerson(p.ID) }),
		})
		cardItems = append(cardItems, ui.Divider{}, ui.Inset{Left: 12, Right: 12, Bottom: 4, Child: ui.VStack{Gap: 6, Items: body}})
	}
	return ui.Card{Gap: 4, Pad: ui.ListCardPad, Items: cardItems}
}

func (a *App) peoplePage() ui.Node {
	lib := a.peopleLib()
	items := []ui.Node{ui.Title("People")}

	if !a.cfg.SpeakerVoices && len(lib.People) == 0 {
		items = append(items,
			ui.Para{Text: "Recognize returning speakers across meetings with local voiceprints.", Muted: true},
			ui.Card{Gap: 10, Items: []ui.Node{
				ui.Para{Text: "When enabled, flit computes compact voiceprint numbers from your transcribed meetings and matches speakers automatically above the confidence threshold, or suggests them inline. No cropped user audio is saved."},
				ui.Para{Text: "Opting in downloads sherpa-onnx (8 MB) and the 3D-Speaker CAM++ voice model (30 MB) to run offline on your processor.", Muted: true, Small: true},
				ui.HStack{Gap: 8, Items: []ui.Node{
					ui.Button{ID: "people:enable", Label: "Turn on voice recognition", Primary: true, OnClick: a.enableSpeakerVoices},
				}},
			}},
		)
		return ui.VStack{Gap: 12, Items: items}
	}

	var totalFPs int
	for _, p := range lib.People {
		totalFPs += len(p.Fingerprints)
	}
	summary := fmt.Sprintf("%s · %s saved locally (no audio)", plural(len(lib.People), "person"), plural(totalFPs, "voiceprint"))
	var rightAction ui.Node
	if !a.cfg.SpeakerVoices {
		summary += " · voice recognition paused in Settings"
		rightAction = ui.Link{ID: "people:enable", Label: "Turn on", OnClick: a.enableSpeakerVoices}
	} else if a.matching {
		summary = "Matching voices across kept recordings…"
	} else if a.jobs != nil {
		rightAction = ui.Link{ID: "people:matchall", Glyph: ui.GlyphRefresh, Label: "Match kept recordings", OnClick: a.matchAllVoices}
	}
	items = append(items, ui.CaptionRow{Text: summary, Right: rightAction})

	if a.cfg.SpeakerVoices {
		if dls := a.modelCards(true); len(dls) > 0 {
			items = append(items, dls...)
		}
	}

	items = append(items, ui.TextField{
		ID:          "people:search",
		Glyph:       ui.GlyphSearch,
		Value:       a.peopleSearch,
		Placeholder: "Search people",
		MaxLen:      80,
		H:           34,
		Round:       true,
		OnChange:    a.setPeopleSearch,
		OnCommit:    a.setPeopleSearch,
		OnClear:     func() { a.setPeopleSearch("") },
	})

	if a.personErr != "" {
		items = append(items, ui.Para{Text: a.personErr, Small: true})
	}

	people := a.filteredPeople()
	if len(people) == 0 {
		msg := "No known people yet. Name speakers on any transcribed meeting to start learning their voiceprint."
		if len(lib.People) > 0 {
			msg = "No one matches your search."
		}
		items = append(items, ui.Card{Items: []ui.Node{ui.Para{Text: msg, Muted: true}}})
		return ui.VStack{Gap: 12, Items: items}
	}

	byPerson := a.meetingsByPerson()
	for _, p := range people {
		p := p
		meetings := byPerson[p.ID]
		expanded := a.expandedPeople[p.ID]
		items = append(items, a.personCard(p, meetings, expanded))
	}
	return ui.VStack{Gap: 10, Items: items}
}
