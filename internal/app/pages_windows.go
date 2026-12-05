package app

import (
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/motivated2die/flit/internal/logx"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/speakerid"
	"github.com/motivated2die/flit/internal/sysinfo"
	"github.com/motivated2die/flit/internal/transcript"
	"github.com/motivated2die/flit/internal/ui"
)

// Home, Recordings and a recording's page. Home is what's happening now
// plus the latest recordings; Recordings is all of them in the same rows;
// a row opens the recording's page with its player, speakers and
// transcript.

const homeRecent = 4 // recordings on Home

// --- home -----------------------------------------------------------------

// greeting is one Home header greeting, optionally limited to local hours
// [from, to) (wrapping across midnight when from > to; both 0 = anytime).
type greeting struct {
	text     string
	from, to int
}

func (g greeting) activeAt(hour int) bool {
	if g.from == g.to {
		return true
	}
	if g.from < g.to {
		return hour >= g.from && hour < g.to
	}
	return hour >= g.from || hour < g.to
}

var homeGreetings = []greeting{
	// Morning (05:00–12:00)
	{"Good morning", 5, 12},
	{"Morning", 5, 12},
	{"Rise and shine", 5, 11},
	{"Fresh start", 5, 11},
	{"Coffee first", 6, 11},
	{"Ready for the day", 6, 12},
	// Afternoon (12:00–18:00)
	{"Good afternoon", 12, 18},
	{"Afternoon", 12, 18},
	{"Hope the day's going well", 12, 17},
	{"Midday check-in", 11, 15},
	{"Cruising through the day", 13, 18},
	// Evening (18:00–23:00)
	{"Good evening", 18, 23},
	{"Evening", 18, 23},
	{"Wrapping up", 17, 21},
	{"Winding down", 19, 23},
	// Late night (23:00–05:00)
	{"Burning the midnight oil", 22, 5},
	{"Night owl mode", 23, 5},
	{"Quiet hours", 23, 5},
	// Anytime
	{"Welcome back", 0, 0},
	{"Hey there", 0, 0},
	{"What's up", 0, 0},
	{"Good to see you", 0, 0},
	{"Glad you're here", 0, 0},
	{"Let's dive in", 0, 0},
	{"All ears", 0, 0},
	{"Ready when you are", 0, 0},
	{"Hello again", 0, 0},
	{"Back in action", 0, 0},
}

// homeGreeting picks a greeting for now's local 2-hour window with zero
// timers or allocations, appending ", <name>" when a name is set or "!"
// otherwise.
func homeGreeting(now time.Time, name string) string {
	t := now.Local()
	// Quantise to the 2-hour window's start hour so the active pool never
	// changes mid-window.
	slotHour := (t.Hour() / 2) * 2
	n := uint64(0)
	for _, g := range homeGreetings {
		if g.activeAt(slotHour) {
			n++
		}
	}
	y, m, d := t.Date()
	bucket := uint64(y)*100000 + uint64(m)*1000 + uint64(d)*20 + uint64(slotHour/2)
	h := bucket * 0x9E3779B97F4A7C15
	h ^= h >> 30
	h *= 0xBF58476D1CE4E5B9
	h ^= h >> 27
	pick := h % n
	base := "Welcome back"
	idx := uint64(0)
	for _, g := range homeGreetings {
		if !g.activeAt(slotHour) {
			continue
		}
		if idx == pick {
			base = g.text
			break
		}
		idx++
	}
	if name != "" {
		return base + ", " + name
	}
	return base + "!"
}

func (a *App) homePage() ui.Node {
	status := []ui.Node{ui.Para{Text: a.homeStatus(), Muted: true}}
	head := ui.Node(ui.Title(homeGreeting(time.Now(), a.cfg.GreetingName())))
	items := []ui.Node{
		head,
		ui.HStack{Gap: 12, Items: append(status, a.homeActions()...)},
	}
	if card := a.liveCard(); card != nil {
		items = append(items, ui.Space(4), card)
	}
	if a.failed != nil && a.rec == nil && a.working == nil {
		items = append(items, ui.Card{Gap: 6, Items: []ui.Node{
			ui.Label{Text: "Something went wrong", Strong: true},
			ui.Para{Text: a.failed.Error(), Muted: true},
		}})
	}
	items = append(items, a.upcomingSection()...)
	items = append(items, ui.Space(8), ui.CaptionRow{Text: "Latest meetings",
		Right: ui.Link{ID: "home:all", Glyph: ui.GlyphArticle, Label: "All meetings", OnClick: func() { a.go_(pageRecordings) }}})
	if listed := a.listed(); len(listed) == 0 {
		items = append(items, ui.Card{Items: []ui.Node{
			ui.Para{Text: "Your meetings and their transcripts appear here once a meeting has been recorded.", Muted: true},
		}})
	} else {
		items = append(items, a.recordingList(listed[:min(homeRecent, len(listed))], "home"))
	}
	return ui.VStack{Gap: 12, Items: items}
}

// homeActions is the page's main action: a fixed-width 3-state split pill
// (Start recording -> [Trash | Transcribe] -> Discard recording) so the
// header never shifts horizontally when toggling recording or discard.
func (a *App) homeActions() []ui.Node {
	if a.rec == nil && a.starting == nil && a.detected != nil {
		c := *a.detected
		cancel := "Not now"
		if a.counting() {
			cancel = "Cancel"
		}
		return []ui.Node{
			ui.Button{ID: "home:dismiss", Label: cancel, Large: true, OnClick: func() { a.onNotchButton("dismiss") }},
			ui.Button{ID: "home:record", MorphKey: "home:primary", Label: "Transcribe", Glyph: ui.GlyphRecord, Primary: true, Large: true, OnClick: func() { a.startRecording(&c) }},
		}
	}
	// A recording being started shows as recording from the click on, so
	// the pill moves once, at once, and nothing changes when the devices
	// have opened (beginRecording); its trash and Transcribe let go of it
	// until then (cancelRecording, stopRecording).
	state := ui.SplitIdle
	if a.rec != nil || a.starting != nil {
		state = ui.SplitLive
		if a.confirm == "home:cancel" && time.Since(a.confirmAt) < 2*time.Second {
			state = ui.SplitConfirm
		}
	}
	return []ui.Node{ui.SplitAction{
		ID:           "home:record-split",
		State:        state,
		IdleID:       "home:start",
		IdleLabel:    "Start recording",
		IdleGlyph:    ui.GlyphRecord,
		OnIdle:       func() { a.startRecording(nil) },
		LeftID:       "home:cancel",
		LeftGlyph:    ui.GlyphDelete,
		ConfirmLabel: "Discard recording",
		OnLeft: func() {
			a.confirm, a.confirmAt = "home:cancel", time.Now()
			a.invalidate()
			if a.tray != nil { // none in tests
				time.AfterFunc(2*time.Second, func() { a.tray.Post(a.invalidate) })
			}
		},
		OnConfirm: func() {
			a.confirm = ""
			a.cancelRecording()
		},
		RightID:    "home:stop",
		RightLabel: "Transcribe",
		RightGlyph: ui.GlyphStop,
		OnRight:    a.stopRecording,
	}}
}

// homeStatus says in a sentence what flit is doing. Every state is tuned to
// a consistent ~80–90 characters (2 lines beside the fixed-width action pill)
// so switching states never shifts the cards beneath.
func (a *App) homeStatus() string {
	switch {
	case a.rec != nil || a.starting != nil:
		return "Recording your mic and the meeting. Stop to transcribe, or use the trash to discard."
	case a.detected != nil && a.counting():
		return providerName(a.detected.Provider) + " is using your mic. Flit starts recording in a few seconds unless you cancel."
	case a.detected != nil:
		return providerName(a.detected.Provider) + " is using your mic. Start transcribing to capture and summarize this call."
	case a.working != nil:
		return "Transcribing the last meeting in the background. You can close this window meanwhile."
	case a.sumRun != nil:
		return "Writing a local summary on this PC in the background. You can close this window meanwhile."
	}
	return "Waiting for a meeting. Flit detects Teams, Zoom, Webex, Slack and Meet automatically."
}

// liveCard shows a recording's levels or a transcription's progress; nil
// when idle.
func (a *App) liveCard() ui.Node {
	since, recording := a.recordingShown()
	switch {
	case recording:
		// A recording being started shows as it will once it runs, so
		// nothing moves when its devices have opened.
		title, process, provider := "Recording", false, ""
		var onClick func()
		if r := a.rec; r != nil {
			if r.sess.Meta.Title != "" {
				title = r.sess.Meta.Title
			}
			process, provider = r.sess.Meta.ThemSource == "process", r.provider
			rec := r.sess
			onClick = func() { a.openNotes(rec) } // the recording, its notes ready to type in
		} else if p := a.starting; p != nil {
			if p.title != "" {
				title = p.title
			}
			if p.c != nil {
				process, provider = true, p.c.Provider
			}
		}
		source := "Your microphone and all audio this PC plays"
		if process {
			source = "Your microphone and " + providerName(provider) + "'s audio, nothing else"
		}
		if a.live != nil {
			source += ". Transcribing as it goes"
			if a.live.upTo > 0 {
				source += ": up to " + ui.Clock(a.live.upTo)
			}
		}
		// The voice meter stacked on the right; in a narrow window, wide
		// under the text.
		return ui.Card{ID: "home:live", OnClick: onClick, Items: []ui.Node{ui.Aside{
			Main: ui.VStack{Gap: 10, Items: []ui.Node{
				ui.LiveTitle{Text: title, Detail: ui.Clock(time.Since(since))},
				ui.Para{Text: source, Muted: true, Small: true},
			}},
			Side: a.voiceMeter(true), Below: a.voiceMeter(false), MinMain: 280, Gap: 16,
		}}}
	case len(a.downloads) > 0: // models first (a transcription waits for them)
		return ui.VStack{Gap: 8, Items: a.modelCards(true)}
	case a.working != nil:
		return a.transcribeCard(a.working, "home:working", "Transcribing "+sessionTitle(a.working))
	case a.sumRun != nil:
		return a.summaryCard(a.sumRun, "home:summary", "Summarising "+a.sumRun.title)
	}
	return nil
}

// transcribeCard is a running transcription on the card downloads and
// summaries use: its background fills up as it goes, showing where the
// speech model runs and any processor cap.
func (a *App) transcribeCard(s *session.Session, id, title string) ui.Node {
	d := a.sampleDebug()
	where := ""
	if m, ok := a.shownModel(d); ok {
		if a.transcribeOnGPU(d) {
			where = m.Name + " on the graphics processor"
		} else {
			where = m.Name + " on the processor"
		}
	}
	detail := sessionWhen(s)
	if where != "" {
		detail += " · " + where
	}
	if limit := a.finalLimit(); limit > 0 && !a.transcribeOnGPU(d) {
		detail += fmt.Sprintf(" · at most %d%% of the processor", limit)
	}
	return ui.ProgressCard{ID: id, Title: title, Detail: detail,
		Trailing: fmt.Sprintf("%d%%", int(a.progress*100)), Value: a.progress}
}

// --- recordings -----------------------------------------------------------

func (a *App) recordingsPage() ui.Node {
	items := []ui.Node{ui.Title("Meetings")}
	listed := a.listed()
	if len(listed) == 0 {
		return ui.VStack{Gap: 12, Items: append(items, ui.Para{Text: "No meetings yet.", Muted: true})}
	}
	n := fmt.Sprintf("%d meetings", len(listed))
	if len(listed) == 1 {
		n = "1 meeting"
	}
	items = append(items,
		ui.Para{Text: n + " · " + sysinfo.Bytes(uint64(a.storage)) + " on disk. Settings can free up space; a meeting's page can delete its audio or all of it.", Muted: true},
		a.searchBar())
	found, snippets := a.searchSessions()
	if strings.TrimSpace(a.search) != "" {
		line := fmt.Sprintf("%d of %d meetings match", len(found), len(listed))
		switch {
		case len(found) == 0:
			line = "No meeting matches “" + strings.TrimSpace(a.search) + "”"
			if !a.searchDeep {
				line += ". Also in transcripts searches what was said."
			}
		case len(found) == 1:
			line = fmt.Sprintf("1 of %d meetings matches", len(listed))
		}
		items = append(items, ui.Para{Text: line, Muted: true, Small: true})
	}
	thisWeek, lastWeek, older := groupSessionsByAge(found, time.Now())
	hasAbove := false
	addGroup := func(title string, group []*session.Session) {
		if len(group) == 0 {
			return
		}
		if title != "" {
			if hasAbove {
				items = append(items, ui.Space(4))
			}
			items = append(items, ui.Caption(title))
		}
		items = append(items, a.recordingRows(group, "rec", snippets))
		hasAbove = true
	}
	addGroup("", thisWeek)
	addGroup("Last week", lastWeek)
	addGroup("Older meetings", older)
	return ui.VStack{Gap: 10, Items: items}
}

func startOfWeek(t time.Time) time.Time {
	lt := t.Local()
	offset := (int(lt.Weekday()) + 6) % 7 // Monday = 0 .. Sunday = 6
	y, m, d := lt.Date()
	return time.Date(y, m, d-offset, 0, 0, 0, 0, lt.Location())
}

func groupSessionsByAge(list []*session.Session, now time.Time) (thisWeek, lastWeek, older []*session.Session) {
	thisWeekStart := startOfWeek(now)
	lastWeekStart := thisWeekStart.AddDate(0, 0, -7)
	for _, s := range list {
		started := s.Meta.Started.Local()
		switch {
		case !started.Before(thisWeekStart):
			thisWeek = append(thisWeek, s)
		case !started.Before(lastWeekStart):
			lastWeek = append(lastWeek, s)
		default:
			older = append(older, s)
		}
	}
	return thisWeek, lastWeek, older
}

// searchBar is the Meetings page's search field and what it searches.
func (a *App) searchBar() ui.Node {
	field := ui.TextField{ID: "rec:search", Glyph: ui.GlyphSearch, Value: a.search, Placeholder: "Search meetings", MaxLen: 100, H: 34, Round: true,
		OnCommit: a.setSearch, OnChange: a.setSearch, OnClear: func() { a.setSearch("") }}
	scope := 0
	if a.searchDeep {
		scope = 1
	}
	return ui.HStack{Gap: 8, Items: []ui.Node{
		ui.Group{field}, // takes the room the choice leaves
		ui.Segmented{ID: "rec:scope", Options: []string{"Name", "Fulltext"}, Selected: scope, OnSelect: func(i int) {
			a.searchDeep = i == 1
			a.invalidate()
		}},
	}}
}

func (a *App) setSearch(q string) {
	if q != a.search {
		a.search = q
		a.invalidate()
	}
}

// searchSessions returns the recordings matching the search: every word
// in the name or date, or, searching transcripts too, in what was said.
// For a match in the transcript, snippets holds the line it is on.
func (a *App) searchSessions() ([]*session.Session, map[string]string) {
	terms := strings.Fields(strings.ToLower(a.search))
	if len(terms) == 0 {
		return a.listed(), nil
	}
	var found []*session.Session
	snippets := map[string]string{}
	for _, s := range a.listed() {
		name := strings.ToLower(sessionTitle(s) + " " + sessionWhen(s) + " " + a.shown(s).search)
		var text string
		if a.searchDeep && s.Meta.State == session.Ready {
			text = a.lowerTranscript(s)
		}
		ok, inText := true, ""
		for _, t := range terms {
			switch {
			case strings.Contains(name, t):
			case text != "" && strings.Contains(text, t):
				if inText == "" {
					inText = t
				}
			default:
				ok = false
			}
			if !ok {
				break
			}
		}
		if !ok {
			continue
		}
		found = append(found, s)
		if inText != "" {
			snippets[s.Meta.ID] = matchLine(a.preview(s), inText)
		}
	}
	return found, snippets
}

// lowerTranscript is a transcript's text in lower case, for searching
// (cached until the transcript changes).
func (a *App) lowerTranscript(s *session.Session) string {
	if a.searchText == nil {
		a.searchText = map[string]string{}
	}
	if t, ok := a.searchText[s.Meta.ID]; ok {
		return t
	}
	t := strings.ToLower(a.preview(s))
	a.searchText[s.Meta.ID] = t
	return t
}

// matchLine is the transcript line holding term (lower case), as
// "Speaker: …words around it…" for a recording row.
func matchLine(text, term string) string {
	for _, line := range strings.Split(text, "\n") {
		low := strings.ToLower(line)
		i := strings.Index(low, term)
		if i < 0 {
			continue
		}
		if len(low) != len(line) { // lower case changed the bytes: show it whole
			i = 0
		}
		// "[01:12] Me: text" → "Me: text"
		if strings.HasPrefix(line, "[") {
			if j := strings.Index(line, "] "); j >= 0 && j < 12 {
				line, i = line[j+2:], max(0, i-j-2)
			}
		}
		speaker, rest := "", line
		if j := strings.Index(line, ": "); j > 0 && j < 40 && j < i {
			speaker, rest, i = line[:j+2], line[j+2:], i-j-2
		}
		// Start a few words before the match.
		if i > 40 {
			cut := strings.LastIndex(rest[:i-30], " ")
			if cut > 0 {
				rest = "…" + rest[cut:]
			}
		}
		return speaker + rest
	}
	return ""
}

// listed are the recordings the lists show: all but the one being
// recorded, which has Home's recording card until it stops; then it joins
// the lists, being transcribed.
func (a *App) listed() []*session.Session {
	if a.rec == nil {
		return a.sessions
	}
	out := make([]*session.Session, 0, len(a.sessions))
	for _, s := range a.sessions {
		if s.Dir != a.rec.sess.Dir {
			out = append(out, s)
		}
	}
	return out
}

// recordingList is a card of recording rows.
func (a *App) recordingList(list []*session.Session, scope string) ui.Node {
	return a.recordingRows(list, scope, nil)
}

// recordingRows is a card of recording rows; snippets replace the
// transcript's first words (a search's match).
func (a *App) recordingRows(list []*session.Session, scope string, snippets map[string]string) ui.Node {
	var rows []ui.Node
	for i, s := range list {
		s := s
		if i > 0 {
			rows = append(rows, ui.Divider{})
		}
		snippet := a.snippet(s)
		if sn, ok := snippets[s.Meta.ID]; ok {
			snippet = sn
		}
		glyph, spinning := a.meetingRowIcon(s)
		rows = append(rows, ui.RecordingRow{
			ID: scope + ":" + s.Meta.ID, Glyph: glyph, Live: a.rec != nil && a.rec.sess.Dir == s.Dir, Spinning: spinning,
			Title: sessionTitle(s), Facts: a.factsBase(s), SpeakersLabel: a.speakersLabel(s), SpeakerNames: a.namedSpeakers(s),
			Snippet: snippet, Trailing: a.stateText(s),
			OnClick: func() {
				if a.isRecording(s) {
					a.openNotes(s) // the running meeting: straight to its title or notes
					return
				}
				a.go_(pageSession + s.Meta.ID)
			},
		})
	}
	return ui.Card{Gap: 0, Pad: ui.ListCardPad, Items: rows}
}

// hasNotes reports whether meeting s has non-empty notes (in memory or on disk).
func (a *App) hasNotes(s *session.Session) bool {
	if ns := a.notes[s.Meta.ID]; ns != nil {
		return !ns.ed.Doc.Empty()
	}
	return s.HasNotes()
}

// hasSummary reports whether meeting s has a non-empty summary (in memory or on disk).
func (a *App) hasSummary(s *session.Session) bool {
	if ns, ok := a.summaries[s.Meta.ID]; ok {
		return ns != nil && !ns.ed.Doc.Empty()
	}
	return s.HasSummary()
}

// wordCount returns the cached word count of session s's transcript.
func (a *App) wordCount(s *session.Session) int {
	if n, ok := a.wordCounts[s.Meta.ID]; ok {
		return n
	}
	n := len(strings.Fields(a.preview(s)))
	if a.wordCounts == nil {
		a.wordCounts = map[string]int{}
	}
	a.wordCounts[s.Meta.ID] = n
	return n
}

// meetingRowIcon chooses the leading icon (or spinner) for a meeting row based
// on its status and collected content:
//   - transcribing → loading spinner
//   - summarized   → file-text-ai
//   - has notes    → file-text
//   - transcribed  → file-signal
//   - failed       → alert-triangle
func (a *App) meetingRowIcon(s *session.Session) (glyph string, spinning bool) {
	if (a.working != nil && a.working.Dir == s.Dir) || s.Meta.State == session.Transcribing {
		return "", true
	}
	if s.Meta.State == session.Failed {
		return ui.GlyphWarning, false
	}
	if s.Meta.State == session.Ready {
		if a.hasSummary(s) {
			return ui.GlyphFileTextAI, false
		}
		if a.hasNotes(s) {
			return ui.GlyphArticle, false
		}
	}
	return ui.GlyphFileSignal, false
}

// facts is a recording's when, words and speakers.
func (a *App) facts(s *session.Session) string {
	base := a.factsBase(s)
	if sp := a.speakersLabel(s); sp != "" {
		return base + " · " + sp
	}
	return base
}

func (a *App) factsBase(s *session.Session) string {
	parts := []string{sessionWhen(s)}
	if s.Meta.State == session.Ready {
		if w := a.wordCount(s); w > 0 {
			parts = append(parts, plural(w, "word"))
		}
	}
	return strings.Join(parts, " · ")
}

func (a *App) speakersLabel(s *session.Session) string {
	if s.Meta.State != session.Ready {
		return ""
	}
	if n := a.speakerCount(s); n > 1 {
		return plural(n, "speaker")
	}
	return ""
}

// namedSpeakers lists resolved/named speakers in s (skipping unnamed default
// slots) for the Meetings overview hover preview.
func (a *App) namedSpeakers(s *session.Session) []string {
	if s.Meta.State != session.Ready {
		return nil
	}
	return a.shown(s).named
}

// shownNamesOf is what a recording's row shows of its speakers' names,
// kept while the names and the people library are unchanged (every row
// resolved them on every frame).
type shownNamesOf struct {
	lib      *speakerid.Library
	rev, gen uint64
	named    []string // namedSpeakers
	search   string   // speakerSearchNames
}

func (a *App) shown(s *session.Session) shownNamesOf {
	lib, gen := a.peopleLib(), session.NamesGeneration()
	if k, ok := a.shownNames[s.Meta.ID]; ok && k.lib == lib && k.rev == lib.Rev() && k.gen == gen {
		return k
	}
	names := a.sessionNames(s)
	k := shownNamesOf{lib: lib, rev: lib.Rev(), gen: gen, named: a.namedFrom(s, names), search: speakerSearchNames(names)}
	if a.shownNames == nil {
		a.shownNames = map[string]shownNamesOf{}
	}
	a.shownNames[s.Meta.ID] = k
	return k
}

// namedFrom lists s's named speakers from its resolved names.
func (a *App) namedFrom(s *session.Session, names transcript.Names) []string {
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		v := strings.TrimSpace(raw)
		if v == "" {
			return
		}
		k := strings.ToLower(v)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, v)
	}
	for _, sp := range a.speakers(s) {
		switch {
		case sp.Track == transcript.Me && sp.Speaker == 0:
			add(names.Me)
		case sp.Track == transcript.Me:
			add(names.MeSpeakers[sp.Speaker])
		case sp.Speaker == 0:
			add(names.Them)
		default:
			add(names.Speakers[sp.Speaker])
		}
	}
	return out
}

// speakerCount counts Me and Them's speakers (Them as one undiarized).
func (a *App) speakerCount(s *session.Session) int {
	return len(a.speakers(s))
}

// snippet is the beginning of a transcript, on one line.
func (a *App) snippet(s *session.Session) string {
	if s.Meta.State != session.Ready {
		return ""
	}
	if t, ok := a.snippets[s.Meta.ID]; ok { // dropped with the paragraphs (forget)
		return t
	}
	t := a.firstLine(s)
	if a.snippets == nil {
		a.snippets = map[string]string{}
	}
	a.snippets[s.Meta.ID] = t
	return t
}

// firstLine is a recording's first paragraph, speaker first, cut at 160
// characters.
func (a *App) firstLine(s *session.Session) string {
	paras := a.paragraphs(s)
	if len(paras) == 0 {
		return ""
	}
	p := paras[0]
	text := p.Speaker + ": " + p.Text
	if r := []rune(text); len(r) > 160 {
		text = string(r[:160]) + " …"
	}
	return text
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	s := fmt.Sprint(n)
	if n >= 1000 {
		s = fmt.Sprintf("%d,%03d", n/1000, n%1000)
	}
	return s + " " + what + "s"
}

// --- a recording ----------------------------------------------------------

func (a *App) sessionPage(id string) ui.Node {
	s := a.sessionByID(id)
	back := ui.Node(ui.HStack{Items: []ui.Node{ui.Link{ID: "session:back", Glyph: ui.GlyphBack, Label: "Meetings", OnClick: func() { a.go_(pageRecordings) }}}})
	if s == nil {
		return ui.VStack{Gap: 8, Items: []ui.Node{back, ui.Para{Text: "This recording is gone.", Muted: true}}}
	}
	live := a.isRecording(s)
	if live {
		// The running meeting is not in Recordings yet: back goes Home; a
		// small button on the right ends it.
		back = ui.HStack{Items: []ui.Node{
			ui.VStack{Items: []ui.Node{ui.HStack{Items: []ui.Node{ui.Link{ID: "session:back", Glyph: ui.GlyphBack, Label: "Home", OnClick: func() { a.go_(pageHome) }}}}}},
			ui.Button{ID: "session:stop", Label: "Transcribe", Glyph: ui.GlyphStop, Primary: true, Small: true, OnClick: a.stopRecording},
		}}
	}
	ready := s.Meta.State == session.Ready
	focusTitle := a.focusTitle == id
	if focusTitle {
		a.focusTitle = "" // asked for once
	}
	title := ui.TextField{ID: "session:title", Title: true, Value: s.Meta.Title, Placeholder: defaultTitle(s), MaxLen: 80,
		OnCommit: func(t string) { a.renameSession(s, t) }, Focus: focusTitle, Next: "notes:" + id}
	var titleRow ui.Node = title
	if badge := a.meetingBadge(s); badge != nil {
		titleRow = ui.HStack{Gap: 10, Items: []ui.Node{badge, ui.VStack{Items: []ui.Node{title}}}}
	}
	items := []ui.Node{back, titleRow,
		ui.Label{Text: a.facts(s) + " · " + a.stateText(s), Muted: true}}
	if card := a.meetingCard(s); card != nil {
		items = append(items, card)
	}
	if a.working != nil && a.working.Dir == s.Dir {
		items = append(items, a.transcribeCard(s, "session:working", "Transcribing"))
	}
	if s.Meta.State == session.Failed && s.Meta.Error != "" {
		failItems := []ui.Node{ui.Para{Text: "Transcription failed: " + s.Meta.Error, Muted: true}}
		busy := (a.working != nil && a.working.Dir == s.Dir) || (a.rec != nil && a.rec.sess.Dir == s.Dir) || (a.finding != nil && a.finding.Dir == s.Dir)
		if !busy && a.hasAudio(s) {
			failItems = append(failItems, ui.HStack{Items: []ui.Node{
				ui.Button{ID: "session:again", Label: "Transcribe again", Glyph: ui.GlyphRefresh, OnClick: func() { a.retranscribe(s) }},
			}})
		}
		items = append(items, ui.Card{Gap: 8, Items: failItems})
	}
	if live {
		// While it records: the notes, with room to write.
		items = append(items, ui.Space(4))
		items = append(items, a.notesSection(s, false)...)
		return ui.VStack{Gap: 10, Items: items}
	}
	items = append(items, a.sessionActions(s)) // the player is docked below the page (frame)
	items = append(items, ui.Space(8))
	items = append(items, a.notesSection(s, true)...)
	if ready {
		items = append(items, ui.Space(8))
		items = append(items, a.summarySection(s)...)
		items = append(items, ui.Space(8), ui.CaptionRow{Text: "Speakers", Right: a.analyzeLink(s)}, a.speakersCard(s))
		items = append(items, ui.Space(8), ui.CaptionRow{Text: "Transcript", Right: a.transcriptLinks(s)}, a.transcriptBlocks(s))
	}
	if files := a.filesCard(s); files != nil {
		items = append(items, ui.Space(8), ui.Caption("Files"), files)
	}
	return ui.VStack{Gap: 10, Items: items}
}

// filesCard manages what a recording keeps on disk: its audio and itself.
func (a *App) filesCard(s *session.Session) ui.Node {
	busy := (a.working != nil && a.working.Dir == s.Dir) || (a.rec != nil && a.rec.sess.Dir == s.Dir) || (a.finding != nil && a.finding.Dir == s.Dir)
	if busy {
		return nil
	}
	var rows []ui.Node
	if a.hasAudio(s) {
		size := audioSize(s)
		detail := "Both tracks, " + sysinfo.Bytes(uint64(size)) + "; needed to listen and to transcribe again"
		rows = append(rows, ui.SettingRow{Label: "Audio", Detail: detail, Control: a.confirmButton("session:delaudio", "Delete audio", false, func() { a.deleteAudio(s) })}, ui.Divider{})
	}
	rows = append(rows, ui.SettingRow{Label: "This recording", Detail: "Its folder with audio, transcript and speaker names", Control: a.confirmButton("session:delete", "Delete", false, func() { a.deleteRecording(s) })})
	return ui.Card{Gap: 2, Items: rows}
}

// sessionActions are a recording's top actions: Copy menu (summary, notes,
// transcript variants) and Open folder.
func (a *App) sessionActions(s *session.Session) ui.Node {
	var btns []ui.Node
	ready := s.Meta.State == session.Ready
	hasSummary := a.hasSummary(s)
	hasNotesText := a.hasNotes(s)
	hasImages := false
	if a.vaultReady() {
		if gc := a.galleryFor(s); gc != nil && len(gc.images) > 0 {
			hasImages = true
		}
	}
	hasNotes := hasNotesText || hasImages
	if hasSummary || hasNotes || ready {
		id := s.Meta.ID
		label := "Copy"
		if a.copied == "session:copy:"+id && time.Since(a.copiedAt) < copiedFor {
			label = "Copied"
		}
		btns = append(btns, ui.MenuButton{
			ID:       "session:copy",
			Label:    label,
			Glyph:    ui.GlyphCopy,
			Primary:  hasSummary,
			Chevron:  true,
			Open:     a.copyMenuOpen,
			OnToggle: func() { a.notesCopyMenuOpen = false; a.copyMenuOpen = !a.copyMenuOpen; a.invalidate() },
			OnClose:  func() { a.copyMenuOpen = false; a.invalidate() },
			Items:    a.copyMenuOptions(s, hasSummary, hasNotesText, hasImages, ready),
		})
	}
	btns = append(btns, ui.Button{ID: "session:folder", Label: "Open folder", Glyph: ui.GlyphFolder, OnClick: func() { openFolder(s.Dir) }})
	return ui.HStack{Gap: 8, Items: btns}
}

func (a *App) copyMenuOptions(s *session.Session, hasSummary, hasNotesText, hasImages, ready bool) []ui.MenuOption {
	id := s.Meta.ID
	key := "session:copy:" + id
	closeAndCopy := func(fn func()) func() {
		return func() {
			a.copyMenuOpen = false
			fn()
		}
	}
	var items []ui.MenuOption
	if hasSummary {
		items = append(items,
			ui.MenuOption{Label: "Summary", Heading: true},
			ui.MenuOption{ID: "summary:md", Glyph: ui.GlyphFileTextAI, Label: "Markdown",
				OnClick: closeAndCopy(func() { a.copySummary(id, true, key) })},
			ui.MenuOption{ID: "summary:text", Glyph: ui.GlyphArticle, Label: "Plain text",
				OnClick: closeAndCopy(func() { a.copySummary(id, false, key) })},
		)
	}
	if hasNotesText || hasImages {
		if len(items) > 0 {
			items = append(items, ui.MenuOption{Divider: true})
		}
		items = append(items, ui.MenuOption{Label: "Notes", Heading: true})
		if hasNotesText {
			items = append(items,
				ui.MenuOption{ID: "notes:md", Glyph: ui.GlyphArticle, Label: "Markdown",
					OnClick: closeAndCopy(func() { a.copyNotesAs(id, true, key) })},
				ui.MenuOption{ID: "notes:text", Glyph: ui.GlyphCopy, Label: "Plain text",
					OnClick: closeAndCopy(func() { a.copyNotesAs(id, false, key) })},
			)
		}
		if hasImages {
			items = append(items,
				ui.MenuOption{ID: "notes:rich-images", Glyph: ui.GlyphNotes, Label: "Rich text with images",
					OnClick: closeAndCopy(func() { a.copyNotesWithImages(s, false, key) })},
			)
		}
	}
	if ready {
		if len(items) > 0 {
			items = append(items, ui.MenuOption{Divider: true})
		}
		items = append(items,
			ui.MenuOption{Label: "Transcript", Heading: true},
			ui.MenuOption{ID: "transcript:text", Glyph: ui.GlyphFileSignal, Label: "Plain text",
				OnClick: closeAndCopy(func() { a.copyTranscriptAs(s, false, key) })},
			ui.MenuOption{ID: "transcript:md", Glyph: ui.GlyphArticle, Label: "Markdown",
				OnClick: closeAndCopy(func() { a.copyTranscriptAs(s, true, key) })},
		)
	}
	return items
}

// transcriptLinks are the actions beside the Transcript caption: Transcribe
// again (when audio is kept and idle), Copy as Markdown, and Copy.
func (a *App) transcriptLinks(s *session.Session) ui.Node {
	id := s.Meta.ID
	var links []ui.Node
	busy := (a.working != nil && a.working.Dir == s.Dir) || (a.rec != nil && a.rec.sess.Dir == s.Dir) || (a.finding != nil && a.finding.Dir == s.Dir)
	if !busy && a.hasAudio(s) {
		links = append(links, ui.Link{ID: "session:again", Glyph: ui.GlyphRefresh, Label: "Transcribe again", OnClick: func() { a.retranscribe(s) }})
	}
	mdLabel, copyLabel := "Copy as Markdown", "Copy"
	if a.copied == "transcript:md:"+id && time.Since(a.copiedAt) < copiedFor {
		mdLabel = "Copied"
	}
	if a.copied == "transcript:copy:"+id && time.Since(a.copiedAt) < copiedFor {
		copyLabel = "Copied"
	}
	links = append(links,
		ui.Link{ID: "transcript:md:" + id, Label: mdLabel, OnClick: func() { a.copyTranscriptAs(s, true, "transcript:md:"+id) }},
		ui.Link{ID: "transcript:copy:" + id, Glyph: ui.GlyphCopy, Label: copyLabel, OnClick: func() { a.copyTranscriptAs(s, false, "transcript:copy:"+id) }},
	)
	return ui.HStack{Gap: 14, Right: true, Items: links}
}

// confirmButton is a destructive button that asks for a second click
// (within 5 s) before it acts.
func (a *App) confirmButton(id, label string, large bool, act func()) ui.Node {
	return a.confirmButtonAs(id, label, "Click again to "+strings.ToLower(label), large, act)
}

// confirmButtonAs is confirmButton with its own label for the second
// click (a short one where room is tight).
func (a *App) confirmButtonAs(id, label, again string, large bool, act func()) ui.Node {
	armed := a.confirm == id && time.Since(a.confirmAt) < 5*time.Second
	if armed {
		return ui.Button{ID: id, Label: again, Glyph: ui.GlyphDelete, Danger: true, Large: large, OnClick: func() {
			a.confirm = ""
			act()
		}}
	}
	return ui.Button{ID: id, Label: label, Glyph: ui.GlyphDelete, Large: large, OnClick: func() {
		a.confirm, a.confirmAt = id, time.Now()
		a.invalidate()
		time.AfterFunc(5*time.Second, func() { a.tray.Post(a.invalidate) })
	}}
}

func (a *App) hasAudio(s *session.Session) bool {
	if a.isRecording(s) {
		return s.HasAudio()
	}
	if v, ok := a.hasAudioMap[s.Meta.ID]; ok {
		return v
	}
	v := s.HasAudio()
	if a.hasAudioMap == nil {
		a.hasAudioMap = map[string]bool{}
	}
	a.hasAudioMap[s.Meta.ID] = v
	return v
}

// deleteAudio removes a recording's tracks and keeps its transcript.
func (a *App) deleteAudio(s *session.Session) {
	a.stopPlayer(s)
	for _, f := range s.AudioFiles() {
		if err := os.Remove(s.Path(f)); err != nil && !os.IsNotExist(err) {
			logx.Printf("deleting %s of %s: %v", f, s.Meta.ID, err)
		}
	}
	logx.Printf("deleted the audio of %s", s.Meta.ID)
	a.reloadSessions()
	a.invalidate()
}

// deleteRecording removes a recording's folder and goes back to the list.
func (a *App) deleteRecording(s *session.Session) {
	a.removeSession(s)
	a.go_(pageRecordings)
}

// renameSession gives a recording a title ("" goes back to the default).
func (a *App) renameSession(s *session.Session, title string) {
	if err := s.SetTitle(title); err != nil {
		logx.Printf("renaming %s: %v", s.Meta.ID, err)
	}
	// The running recording keeps its own copy of the session, saved again
	// when it ends: it must carry the new name, or the name would be lost.
	if a.rec != nil && a.rec.sess != s && a.rec.sess.Dir == s.Dir {
		a.rec.sess.Meta.Title, a.rec.sess.Meta.TitleByUser = s.Meta.Title, s.Meta.TitleByUser
	}
	a.forget(s)
	a.invalidate()
}

// cancelRecording stops the recording and throws it away.
func (a *App) cancelRecording() {
	rec := a.rec
	if rec == nil {
		a.abandonStart("discarded") // still starting: it goes before it began
		return
	}
	logx.Printf("recording cancelled")
	a.endRecording(false, false, func() { // once its files are closed and live transcription let go
		a.removeSession(rec.sess)
		a.reloadSessions()
		a.invalidate()
	})
}

// --- transcript blocks ------------------------------------------------------

// paragraphs are a transcript's speaker paragraphs with the given names.
func (a *App) paragraphs(s *session.Session) []transcript.Paragraph {
	if a.paraCache == nil {
		a.paraCache = map[string][]transcript.Paragraph{}
	}
	if p, ok := a.paraCache[s.Meta.ID]; ok {
		return p
	}
	segs, err := s.TrimmedSegments()
	if err != nil {
		return nil
	}
	p := transcript.Paragraphs(segs, a.sessionNames(s), 3*time.Second)
	a.paraCache[s.Meta.ID] = p
	return p
}

// transcriptBlocks shows the transcript paragraph by paragraph; a click
// plays from there, and the paragraph playing is marked.
func (a *App) transcriptBlocks(s *session.Session) ui.Node {
	paras := a.paragraphs(s)
	if len(paras) == 0 {
		return ui.Card{Items: []ui.Node{ui.Para{Text: a.preview(s)}}}
	}
	current := -1
	if p := a.playerOf(s); p != nil && (p.Playing() || p.Position() > 0) {
		at := toDuration(p.Position())
		for i, para := range paras {
			if para.Start <= at {
				current = i
			}
		}
	}
	audio := a.hasAudio(s)
	// The search: every match in red, the one shown underlined too, and
	// the page scrolled to it after typing or an arrow.
	q := strings.TrimSpace(a.tsQuery)
	tb := a.transcriptBits(paras, q)
	found, total := tb.found, tb.total
	if total > 0 {
		a.tsIndex = (a.tsIndex%total + total) % total
	}
	n := 0 // matches so far, to find the shown one
	var blocks []ui.Node
	for i, p := range paras {
		p := p
		key := tb.ids[i]
		b := ui.TranscriptBlock{ID: key, Speaker: p.Speaker, Time: tb.times[i], Text: p.Text,
			Me: p.Track == transcript.Me, Current: i == current}
		for _, at := range found[i] {
			shown := n == a.tsIndex
			b.Marks = append(b.Marks, ui.TextMark{From: at, To: at + len(q), Color: ui.RGBA(ui.ColLive, 1), Underline: shown})
			if shown && a.tsJump {
				b.ScrollTo = true
			}
			n++
		}
		if audio {
			b.OnPlay = func() { a.toggleSection(s, p, key) }
			b.Playing = a.sectionPlaying(s, key)
		}
		b.OnCopy = func() { a.copySection(p.Text, key) }
		b.Copied = a.copied == key && time.Since(a.copiedAt) < copiedFor
		blocks = append(blocks, b)
	}
	a.tsJump = false
	return ui.CornerCard{Corner: a.transcriptSearch(q, total), Sticky: q != "", Gap: 2, Items: blocks}
}

// transcriptBitsOf is what transcriptBlocks works out from a transcript's
// paragraphs on every frame, kept while they and the search are the same:
// the blocks' IDs and times, and the search's matches (lower-casing every
// paragraph for each frame of scrolling to a result).
type transcriptBitsOf struct {
	paras      []transcript.Paragraph // the slice they are of (paraCache's)
	q          string
	searched   bool // found and total are for q
	ids, times []string
	found      [][]int
	total      int
}

func (a *App) transcriptBits(paras []transcript.Paragraph, q string) *transcriptBitsOf {
	tb := &a.tsBits
	same := len(tb.paras) == len(paras) && len(paras) > 0 && &tb.paras[0] == &paras[0]
	if !same {
		*tb = transcriptBitsOf{paras: paras}
		tb.ids, tb.times = make([]string, len(paras)), make([]string, len(paras))
		for i, p := range paras {
			tb.ids[i], tb.times[i] = fmt.Sprintf("para:%d", i), transcript.Clock(p.Start)
		}
	}
	if !tb.searched || tb.q != q {
		tb.q, tb.searched, tb.found, tb.total = q, true, make([][]int, len(paras)), 0
		if q != "" {
			for i, p := range paras {
				tb.found[i] = findFold(p.Text, q)
				tb.total += len(tb.found[i])
			}
		}
	}
	return tb
}

// transcriptSearch is the search in the transcript's top right corner:
// while searching, how many results and arrows to go through them.
func (a *App) transcriptSearch(q string, total int) []ui.Node {
	field := ui.TextField{ID: "session:search", Glyph: ui.GlyphSearch, Value: a.tsQuery, Placeholder: "Search transcript", W: 220, MaxLen: 100, Round: true,
		OnChange: a.setTranscriptSearch, OnCommit: a.setTranscriptSearch, OnClear: func() { a.setTranscriptSearch("") }}
	if q == "" {
		return []ui.Node{field}
	}
	count := "No results"
	if total > 0 {
		count = fmt.Sprintf("%d of %d", a.tsIndex+1, total)
	}
	return []ui.Node{
		ui.Label{Text: count, Muted: true},
		ui.IconButton{ID: "session:search:prev", Glyph: ui.GlyphUp, Disabled: total == 0, OnClick: func() { a.stepResult(-1) }},
		ui.IconButton{ID: "session:search:next", Glyph: ui.GlyphDown, Disabled: total == 0, OnClick: func() { a.stepResult(1) }},
		field,
	}
}

// setTranscriptSearch changes the words searched for: back to the first
// result, shown.
func (a *App) setTranscriptSearch(q string) {
	if q == a.tsQuery {
		return
	}
	a.tsQuery, a.tsIndex, a.tsJump = q, 0, strings.TrimSpace(q) != ""
	a.invalidate()
}

// stepResult shows the next (1) or previous (-1) result, round the end.
func (a *App) stepResult(d int) {
	a.tsIndex += d // wrapped into range when the blocks are built
	a.tsJump = true
	a.invalidate()
}

// findFold returns the byte offsets in s where q starts, ignoring case
// (not overlapping).
func findFold(s, q string) []int {
	if q == "" {
		return nil
	}
	var out []int
	ls, lq := strings.ToLower(s), strings.ToLower(q)
	if len(ls) != len(s) || len(lq) != len(q) {
		// Lower case changed the bytes (rare letters): compare rune by
		// rune on the original.
		for i := 0; i+len(q) <= len(s); {
			if strings.EqualFold(s[i:i+len(q)], q) {
				out = append(out, i)
				i += len(q)
				continue
			}
			_, size := utf8.DecodeRuneInString(s[i:])
			i += size
		}
		return out
	}
	for i := 0; ; {
		j := strings.Index(ls[i:], lq)
		if j < 0 {
			return out
		}
		out = append(out, i+j)
		i += j + len(lq)
	}
}
