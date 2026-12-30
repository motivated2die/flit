package app

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/motivated2die/flit/internal/audio/m4a"
	"github.com/motivated2die/flit/internal/capture"
	"github.com/motivated2die/flit/internal/detect"
	"github.com/motivated2die/flit/internal/install"
	"github.com/motivated2die/flit/internal/logx"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/ui"
)

// The main window: setup, home, recordings and settings. Pages are built
// from the app's state on every repaint (internal/ui/view.go).

const (
	pageWelcome    = "welcome"
	pageHome       = "home"
	pageRecordings = "recordings"
	pageSettings   = "settings"
	pageSession    = "session:" // + session ID
)

func (a *App) initWindow() {
	w, err := ui.NewWindow("flit")
	if err != nil {
		logx.Printf("main window unavailable: %v", err)
		return
	}
	a.win = w
	logx.Printf("main window ready")
	a.previews = map[string]string{}
	switch {
	case a.vaultState == vaultLocked || a.vaultState == vaultMissingData:
		a.page = pageUnlock
	case !a.vaultReady() || !a.cfg.SetupComplete:
		a.page = pageWelcome
	default:
		a.page = pageHome
	}
	w.Build = a.frame
	w.OnEscape = a.closePopover
	w.OnBack = a.navigateBack
	w.OnDropFiles = a.onWindowDropFiles
	w.OnPasteImage = a.onWindowPasteImage
	w.OnHide = func() {
		a.saveAllNotes()
		a.syncMeters()
		if !w.Visible() {
			a.closePlayer() // closed (not minimised): nothing plays on
		}
	}
	if fw, err := ui.NewFloatWindow("flit notes"); err != nil {
		logx.Printf("floating notes window unavailable: %v", err)
	} else {
		fw.Build = a.pinnedNotesNode
		fw.BuildFooter = a.pinnedNotesFooter
		fw.OnClose = a.unpinNotes
		fw.OnDragMove = a.onFloatDragMove
		fw.OnDragEnd = a.onFloatDragEnd
		fw.OnDropFiles = a.onFloatDropFiles
		fw.OnPasteImage = a.onFloatPasteImage
		a.notesFloat = fw
	}
	a.initLightbox()
}

// openWindow shows the main window. If notes are currently pinned in the
// floating panel, they auto-unpin back into the main window.
func (a *App) openWindow() {
	if a.pinnedNotes != "" {
		id := a.pinnedNotes
		a.saveNotes(id)
		a.pinnedNotes = ""
		if a.notesFloat != nil {
			a.notesFloat.FadeHide()
		}
		if a.page == "" || a.page == pageHome || a.page == pageSession+id {
			a.page = pageSession + id
			a.focusNotes = id
		}
	}
	if a.stashedNotes != "" && a.page == pageSession+a.stashedNotes {
		a.stashedNotes = ""
		a.syncNotch()
	}
	if a.lastReady != nil && a.page == pageSession+a.lastReady.Meta.ID {
		a.clearLastReady()
	}
	if a.win == nil {
		if a.tray != nil { // none in tests
			a.showStatus()
		}
		return
	}
	if a.vaultReady() {
		a.reloadSessions()
	}
	a.refreshDevices() // off the UI thread: the Audio page has them at once
	a.win.Show()
	a.syncMeters()
	logx.Printf("main window opened (%s)", a.page)
}

// invalidate repaints the window, the floating notes panel and the tray panel
// if they are open.
func (a *App) invalidate() {
	if a.win != nil && a.win.Visible() {
		a.win.Invalidate()
	}
	if a.notesFloat != nil && a.notesFloat.Visible() {
		a.notesFloat.Invalidate()
	}
	if a.panel != nil && a.panel.Visible() {
		a.panel.Invalidate()
	}
}

func (a *App) go_(page string) {
	if a.player != nil && page != pageSession+a.player.sessID {
		a.closePlayer()
	}
	a.confirm = ""
	a.uninstallAsk = false
	a.copyMenuOpen = false
	a.notesCopyMenuOpen = false
	a.saveAllNotes()
	if page != a.page {
		a.tsQuery, a.tsIndex, a.tsJump = "", 0, false // a search belongs to its page
	}
	a.personErr = ""
	a.page = page
	if a.lastReady != nil && page == pageSession+a.lastReady.Meta.ID {
		a.clearLastReady()
	}
	if page == pageRecordings || page == pagePeople || strings.HasPrefix(page, pageSession) {
		if a.vaultReady() {
			a.reloadSessionsSoon()
		}
	}
	if page == pageAudio {
		a.refreshDevices() // the page shows the last list meanwhile
	}
	if page == pageSettings {
		a.countUsageSoon()
	}
	if page == pageCalendar || page == pageHome {
		a.onCalendar()
	}
	a.syncMeters()
	a.invalidate()
}

// navigateBack handles the mouse browser Back button: closes a modal popover
// if open, returns from a meeting detail page to Meetings (or Home while
// actively recording), and returns from any other page to Home.
func (a *App) navigateBack() {
	if !a.vaultReady() || a.page == pageWelcome || a.page == pageUnlock {
		return
	}
	if a.uninstallAsk || a.copyMenuOpen || a.notesCopyMenuOpen {
		a.closePopover()
		return
	}
	if id, ok := strings.CutPrefix(a.page, pageSession); ok {
		if s := a.sessionByID(id); s != nil && a.isRecording(s) {
			a.go_(pageHome)
			return
		}
		a.go_(pageRecordings)
		return
	}
	if a.page != pageHome && a.page != pageWelcome {
		a.go_(pageHome)
	}
}

// reloadSessions re-reads the session list (on navigation and events, not
// on every repaint). Unchanged meta files and speakers' names aren't read
// again (one stat each tells, session.RevalidateNames); word counts follow
// the cached previews, which forget drops with them.
func (a *App) reloadSessions() {
	a.sessionsGen++           // a reload still running off the UI thread is now out of date
	session.RevalidateNames() // the folders may have changed outside saveNames (an import)
	a.sessions = a.withoutGone(session.List(a.dataDir))
	a.measureStorage()
	clear(a.hasAudioMap)
}

// markGone takes a session folder out of the app's lists for good: it is
// deleted or being deleted, and a listing made before (a reload under way)
// must not bring it back.
func (a *App) markGone(dir string) {
	if a.gone == nil {
		a.gone = map[string]bool{}
	}
	a.gone[dir] = true
	a.sessions = a.withoutGone(a.sessions)
}

// withoutGone is list without the folders markGone took out: a new slice,
// so a loop over the old one (deleting every recording) goes on unharmed.
func (a *App) withoutGone(list []*session.Session) []*session.Session {
	if len(a.gone) == 0 {
		return list
	}
	out := make([]*session.Session, 0, len(list))
	for _, s := range list {
		if !a.gone[s.Dir] {
			out = append(out, s)
		}
	}
	return out
}

// reloadSessionsSoon is reloadSessions off the UI thread, for navigating:
// the list is refreshed in case something changed it unnoticed, and the
// pages show the current list meanwhile. Listing the folders, checking
// which kept names and meta files changed, which recordings have audio and
// how big the folder is took a stat or more per recording, several
// milliseconds per click with a hundred recordings. A reloadSessions on
// the UI thread (after the app changed something) wins over one running
// here; clicks while one runs are coalesced into one more.
func (a *App) reloadSessionsSoon() {
	post := a.postLater()
	if post == nil {
		a.reloadSessions()
		return
	}
	if a.reloadBusy {
		a.reloadAgain = true
		return
	}
	a.reloadBusy = true
	gen, dir := a.sessionsGen, a.dataDir
	go func() {
		session.RevalidateNames()
		list := session.List(dir)
		audio := make(map[string]bool, len(list))
		for _, s := range list {
			audio[s.Meta.ID] = s.HasAudio()
			s.HasNotes() // kept on the new Session values, which rows ask for on every frame
			s.HasSummary()
		}
		size := dirSize(session.Root(dir))
		post(func() {
			a.reloadBusy = false
			if gen == a.sessionsGen && a.dataDir == dir && a.vaultReady() {
				a.sessions = a.withoutGone(list) // a folder deleted while it listed stays out
				a.hasAudioMap = audio
				a.storage, a.storageKnown = size, true
				a.invalidate()
			}
			if a.reloadAgain {
				a.reloadAgain = false
				a.reloadSessionsSoon()
			}
		})
	}()
}

// postLater is how work done off the UI thread hands its result back (nil:
// no message loop, as in tests: do it at once).
func (a *App) postLater() func(func()) {
	if a.poster != nil {
		return a.poster
	}
	if a.tray != nil {
		return a.tray.Post
	}
	return nil
}

// measureStorage counts the sessions folder's bytes off the UI thread (it
// walks every file) and repaints when done; the first count, or one
// without a tray to post back through (tests), is done at once.
func (a *App) measureStorage() {
	root := session.Root(a.dataDir)
	post := a.postLater()
	if post == nil || !a.storageKnown {
		a.storage, a.storageKnown = dirSize(root), true
		return
	}
	if a.storageBusy {
		a.storageAgain = true
		return
	}
	a.storageBusy = true
	go func() {
		n := dirSize(root)
		post(func() {
			a.storageBusy = false
			a.storage = n
			if a.storageAgain {
				a.storageAgain = false
				a.measureStorage()
			}
			a.invalidate()
		})
	}()
}

// dirSize adds up the sizes of the files under dir.
func dirSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

func (a *App) frame() ui.Frame {
	var nav []ui.NavEntry
	if !a.vaultReady() {
		if a.vaultState == vaultLocked || a.vaultState == vaultMissingData {
			nav = []ui.NavEntry{{ID: pageUnlock, Label: "Unlock", Glyph: ui.GlyphPower}}
		} else {
			nav = []ui.NavEntry{{ID: pageWelcome, Label: "Welcome", Glyph: ui.GlyphPower}}
		}
	} else {
		nav = []ui.NavEntry{
			{ID: pageHome, Label: "Home", Glyph: ui.GlyphHome},
			{ID: pageRecordings, Label: "Meetings", Glyph: ui.GlyphArticle},
			{ID: pagePeople, Label: "People", Glyph: ui.GlyphPeople},
			{ID: pageCalendar, Label: "Calendar", Glyph: ui.GlyphCalendar},
			{ID: pageAudio, Label: "Audio", Glyph: ui.GlyphMic},
			{ID: pageSettings, Label: "Settings", Glyph: ui.GlyphSettings},
		}
	}
	hideSidebar := !a.vaultReady() || a.page == pageWelcome || a.page == pageUnlock
	selected := a.page
	if id, ok := strings.CutPrefix(selected, pageSession); ok {
		selected = pageRecordings
		if s := a.sessionByID(id); s != nil && a.isRecording(s) {
			selected = pageHome // the running meeting belongs to Home
		}
	}
	var page ui.Node
	switch {
	case a.page == pageUnlock:
		page = a.unlockPage()
	case a.page == pageWelcome:
		page = a.welcomePage()
	case a.page == pageRecordings:
		page = a.recordingsPage()
	case a.page == pagePeople:
		page = a.peoplePage()
	case a.page == pageSettings:
		page = a.settingsPage()
	case a.page == pageAudio:
		page = a.audioPage()
	case a.page == pageDebug:
		page = a.debugPage()
	case a.page == pageCalendar:
		page = a.calendarPage()
	case a.page == pageUpdate:
		page = a.updatePage()
	case strings.HasPrefix(a.page, pageSession):
		page = a.sessionPage(strings.TrimPrefix(a.page, pageSession))
	default:
		page = a.homePage()
	}
	gpu, gpuShown := a.debugGPU()
	var onStatus func()
	if a.rec != nil && a.rec.sess != nil {
		id := a.rec.sess.Meta.ID
		onStatus = func() { a.go_(pageSession + id) }
	}
	f := ui.Frame{Nav: nav, Selected: selected, HideSidebar: hideSidebar, OnNav: func(id string) {
		if a.vaultReady() {
			a.go_(id)
		}
	}, Page: page, PageID: a.page,
		Status: a.sidebarStatus(), Live: a.rec != nil || a.starting != nil, OnStatus: onStatus,
		LightTheme: a.cfg.LightTheme, OnToggleTheme: a.toggleTheme,
		Debug: a.debugLines(), DebugCores: a.debugCores(), DebugGPU: gpu, DebugGPUShown: gpuShown, OnDebug: func() {
			if a.vaultReady() {
				a.go_(pageDebug)
			}
		},
		Update: a.updateBadge(), OnUpdate: func() {
			if a.vaultReady() {
				a.go_(pageUpdate)
			}
		}}
	if a.uninstallAsk && a.page == pageSettings {
		f.Modal = a.uninstallPopover()
	} else if a.rotateModal && a.page == pageSettings {
		f.Modal = a.rotateRecoveryPopover()
	}
	if a.page == pageWelcome && a.welcomeStep == welcomeStepName {
		f.Footer = a.welcomeIntroFooter()
	}
	// A recording's player is docked at the bottom, always in reach.
	if id, ok := strings.CutPrefix(a.page, pageSession); ok {
		if s := a.sessionByID(id); s != nil && a.hasAudio(s) && !a.isRecording(s) { // nothing to play while it records
			f.Dock, f.DockID = a.playerBar(s), "player:"+id
		}
	}
	return f
}

// sessionByID finds a session in the list.
func (a *App) sessionByID(id string) *session.Session {
	for _, s := range a.sessions {
		if s.Meta.ID == id {
			return s
		}
	}
	return nil
}

func (a *App) sidebarStatus() string {
	if since, ok := a.recordingShown(); ok {
		return "Recording " + ui.Clock(time.Since(since))
	}
	if r := a.sumRun; r != nil && a.working == nil {
		return fmt.Sprintf("Summarising %d%%", int(r.value()*100))
	}
	return a.statusLine()
}

// voiceMeter is the recording's two sides as one box of moving bars (Home's
// recording card, stacked on its right; the tray panel, side by side).
func (a *App) voiceMeter(stacked bool) ui.Node {
	return ui.VoiceMeter{
		ID:       "home:meter",
		Labels:   [2]string{"You", "Meeting"},
		Bands:    a.voiceBands,
		Smooth:   &a.voiceSmooth,
		Muted:    a.mutedSides(),
		OnToggle: a.toggleMute,
		Stacked:  stacked,
	}
}

func (a *App) mutedSides() [2]bool {
	if a.rec == nil || a.rec.r == nil {
		return [2]bool{}
	}
	return a.rec.r.Muted()
}

func (a *App) toggleMute(side int) {
	if a.rec == nil || a.rec.r == nil {
		return
	}
	if side == 0 {
		next := !a.rec.r.MuteMe()
		a.rec.r.SetMuteMe(next)
		if next {
			logx.Printf("recording: mic muted")
		} else {
			logx.Printf("recording: mic unmuted")
		}
	} else {
		next := !a.rec.r.MuteThem()
		a.rec.r.SetMuteThem(next)
		if next {
			logx.Printf("recording: meeting audio muted")
		} else {
			logx.Printf("recording: meeting audio unmuted")
		}
	}
	a.syncRecordingNotchMuted()
	a.invalidate()
	if a.panel != nil && a.panel.Visible() {
		a.panel.Refresh()
	}
}

// voiceBands are both tracks' latest bands (flat when nothing records).
func (a *App) voiceBands() [2][]float32 {
	var me, them [capture.NBands]float32
	if a.rec != nil && a.rec.r != nil {
		if a.rec.r.Me != nil {
			me = a.rec.r.Me.Bands()
		}
		if a.rec.r.Them != nil {
			them = a.rec.r.Them.Bands()
		}
	}
	return [2][]float32{me[:], them[:]}
}

// peaks samples the recording's peaks at most every 40 ms and shares them
// between the notch and the window (taking a peak resets it).
func (a *App) peaks() (float32, float32) {
	if a.rec == nil {
		return 0, 0
	}
	if time.Since(a.peakAt) >= 40*time.Millisecond {
		a.peak = [2]float32{a.rec.r.Me.TakePeak(), a.rec.r.Them.TakePeak()}
		a.peakAt = time.Now()
	}
	return a.peak[0], a.peak[1]
}

func (a *App) latestReady() *session.Session {
	if a.lastReady != nil {
		return a.lastReady
	}
	for _, s := range a.sessions {
		if s.Meta.State == session.Ready {
			return s
		}
	}
	return nil
}

// preview is a session's transcript text without the header line (cached).
func (a *App) preview(s *session.Session) string {
	if p, ok := a.previews[s.Meta.ID]; ok {
		return p
	}
	text, err := s.Transcript(false)
	if err != nil {
		return ""
	}
	// Drop the header line and the blank line after it.
	if i := strings.Index(text, "\n\n"); i >= 0 && i < 200 {
		text = text[i+2:]
	}
	text = strings.TrimSpace(text)
	a.previews[s.Meta.ID] = text
	return text
}

func (a *App) retranscribe(s *session.Session) {
	s.DiscardLive() // from the beginning
	s.Meta.State, s.Meta.Error, s.Meta.Retries = session.Recorded, "", 0
	_ = s.Save()
	a.forget(s)
	a.jobs.add(s)
	a.invalidate()
}

func (a *App) stateText(s *session.Session) string {
	switch {
	case a.rec != nil && a.rec.sess.Dir == s.Dir:
		return "Recording"
	case a.working != nil && a.working.Dir == s.Dir:
		return fmt.Sprintf("Transcribing %d%%", int(a.progress*100))
	}
	switch s.Meta.State {
	case session.Ready:
		if a.hasSummary(s) {
			return "Summarized"
		}
		return "Transcribed"
	case session.Failed:
		return "Failed"
	case session.Recorded, session.Transcribing:
		return "Waiting"
	}
	return string(s.Meta.State)
}

func sessionTitle(s *session.Session) string {
	if s.Meta.Title != "" {
		return s.Meta.Title
	}
	return defaultTitle(s)
}

func keepAudioDetail() string {
	if m4a.Available() {
		return "Both tracks stay in the session's folder, about 70 MB per hour"
	}
	return "Both tracks stay in the session's folder, about 230 MB per hour"
}

// defaultTitle is a recording's name without one given.
func defaultTitle(s *session.Session) string {
	if s.Meta.Provider != "" {
		return providerName(s.Meta.Provider) + " meeting"
	}
	return "Recording"
}

func sessionWhen(s *session.Session) string {
	t := s.Meta.Started.Format("Mon 2 Jan 2006 · 15:04")
	if !s.Meta.Ended.IsZero() {
		d := s.Meta.Ended.Sub(s.Meta.Started).Round(time.Minute)
		if d < time.Minute {
			t += " · under a minute"
		} else {
			t += fmt.Sprintf(" · %d min", int(d.Minutes()))
		}
	}
	return t
}

// --- settings -----------------------------------------------------------

var languages = []struct{ code, name string }{{"de", "German"}, {"en", "English"}}

func (a *App) languageControl(id string) ui.Node {
	sel := 0
	var names []string
	for i, l := range languages {
		names = append(names, l.name)
		if l.code == a.cfg.Language {
			sel = i
		}
	}
	return ui.Segmented{ID: id, Options: names, Selected: sel, OnSelect: func(i int) { a.setLanguage(languages[i].code) }}
}

var uiScales = []struct {
	pct   int
	label string
}{
	{80, "80%"},
	{100, "100%"},
	{110, "110%"},
	{125, "125%"},
}

func (a *App) uiScaleIndex() int {
	pct := a.cfg.UIScale
	if pct <= 0 {
		pct = 100
	}
	best, bestD := 1, 1000
	for i, s := range uiScales {
		d := s.pct - pct
		if d < 0 {
			d = -d
		}
		if d < bestD {
			best, bestD = i, d
		}
	}
	return best
}

func (a *App) applyUIScale() {
	z := a.cfg.UIScaleFactor()
	if a.win != nil {
		a.win.SetZoom(z)
	}
	if a.notesFloat != nil {
		a.notesFloat.SetZoom(z)
	}
	if a.panel != nil {
		a.panel.SetZoom(z)
	}
	if a.notch != nil {
		a.notch.SetZoom(z)
	}
}

// toggleTheme switches between dark and light mode across every window and
// persists the choice to config.json.
func (a *App) toggleTheme() {
	if a.win != nil {
		a.win.CaptureThemeRipple()
	}
	a.cfg.LightTheme = !a.cfg.LightTheme
	ui.SetTheme(a.cfg.LightTheme)
	if a.win != nil {
		a.win.RefreshTheme()
	}
	if a.notesFloat != nil {
		a.notesFloat.RefreshTheme()
	}
	if a.panel != nil {
		a.panel.RefreshTheme()
	}
	if a.notch != nil {
		a.notch.RefreshTheme()
	}
	a.save()
}

func (a *App) setUIScale(pct int) {
	if pct == 100 {
		pct = 0 // default
	}
	if a.cfg.UIScale == pct {
		a.invalidate()
		return
	}
	a.cfg.UIScale = pct
	a.save()
	a.applyUIScale()
	a.invalidate()
}

func (a *App) uiScaleControl() ui.Node {
	labels := make([]string, len(uiScales))
	for i, s := range uiScales {
		labels[i] = s.label
	}
	sel := a.uiScaleIndex()
	if a.scaleDragOn {
		sel = a.scaleDragIdx
	}
	return ui.StepSlider{
		ID:       "set:uiscale",
		Labels:   labels,
		Selected: sel,
		OnChange: func(i int, done bool) {
			if !done {
				if !a.scaleDragOn || a.scaleDragIdx != i {
					a.scaleDragOn, a.scaleDragIdx = true, i
					a.invalidate()
				}
				return
			}
			a.scaleDragOn = false
			a.setUIScale(uiScales[i].pct)
		},
	}
}

func (a *App) settingsPage() ui.Node {
	var apps []ui.Node
	for _, p := range detect.Providers {
		p := p
		apps = append(apps, ui.Toggle{ID: "app:" + p.ID, Label: p.Name, On: a.cfg.ProviderEnabled(p.ID, p.On), OnChange: func(on bool) {
			if a.cfg.Providers == nil {
				a.cfg.Providers = map[string]bool{}
			}
			a.cfg.Providers[p.ID] = on
			a.save()
			a.invalidate()
		}})
	}
	return ui.VStack{Gap: 12, Items: append([]ui.Node{
		ui.Title("Settings"),
		ui.Space(4),
		ui.Caption("Transcription"),
		ui.Card{Gap: 2, Items: func() []ui.Node {
			items := []ui.Node{
				ui.SettingRow{Label: "Meeting language", Detail: "Transcripts are best when this is set before the meeting", Control: a.languageControl("set:lang")},
				ui.Divider{},
				ui.Group(a.liveSettings()),
				ui.Divider{},
				ui.Group(a.finalSettings()),
				ui.Divider{},
				ui.Group(a.transcribeGPUSettings()),
				ui.Divider{},
				ui.Toggle{ID: "set:speakers", Label: "Tell speakers apart", Detail: "Labels up to eight people on the meeting audio (Speaker 1, 2, …) and on multi-speaker mic recordings (Room 1, 2, …; adds a 109 MB model)", On: a.cfg.Speakers,
					OnChange: func(on bool) {
						a.cfg.Speakers = on
						a.save()
						if on && a.jobs != nil {
							a.jobs.prepare()
						}
						a.invalidate()
					}},
				ui.Divider{},
				ui.Toggle{ID: "set:speakervoices", Label: "Recognize speakers across meetings", Detail: "Saves compact local voiceprints (no audio clips) to suggest or auto-tag returning speakers; downloads a 38 MB voice model when enabled", On: a.cfg.SpeakerVoices,
					OnChange: func(on bool) {
						a.cfg.SpeakerVoices = on
						a.save()
						if on && a.jobs != nil {
							a.jobs.prepare()
						}
						a.invalidate()
					}},
			}
			if a.cfg.SpeakerVoices {
				items = append(items,
					ui.Divider{},
					ui.Toggle{ID: "set:speakerauto", Label: "Auto-tag high-confidence speakers", Detail: "Automatically labels speakers above the confidence threshold; lower matches appear as suggestions", On: a.cfg.SpeakerAutoTag,
						OnChange: func(on bool) {
							a.cfg.SpeakerAutoTag = on
							a.save()
							a.invalidate()
						}},
				)
			}
			return items
		}()},
		ui.Caption("Meeting apps"),
		ui.Card{Gap: 0, Items: append([]ui.Node{
			ui.Toggle{ID: "set:auto", Label: "Record meetings automatically", Detail: "Starts 5 seconds after a meeting is detected, with Cancel in the notch; off: flit asks first", On: a.cfg.AutoRecord,
				OnChange: func(on bool) { a.cfg.AutoRecord = on; a.save(); a.invalidate() }},
			ui.Divider{},
			ui.Caption("Apps that are watched"),
		}, apps...)},
		ui.Group(a.calendarSettings()),
		ui.Caption("Recordings"),
		ui.Card{Gap: 4, Items: []ui.Node{
			ui.Toggle{ID: "set:keep", Label: "Keep recordings after transcription", Detail: keepAudioDetail(), On: a.cfg.KeepAudio,
				OnChange: func(on bool) { a.cfg.KeepAudio = on; a.save(); a.invalidate() }},
			ui.HStack{Items: []ui.Node{ui.Link{ID: "set:recfolder", Glyph: ui.GlyphFolder, Label: "Open recordings folder", OnClick: func() { openFolder(session.Root(a.dataDir)) }}}},
		}},
		ui.Caption("Summaries"),
		ui.Card{Gap: 2, Items: a.summarySettings()},
		ui.Group(a.encryptionSettings()),
		ui.Caption("App"),
		ui.Card{Gap: 4, Items: []ui.Node{
			ui.SettingRow{Label: "Interface scale", Detail: "Scales the window, floating notes, tray popover and notch", Control: a.uiScaleControl()},
			ui.Divider{},
			ui.Toggle{ID: "set:autostart", Label: "Start with Windows", Detail: "flit needs to run to notice meetings", On: install.AutoStartEnabled(), OnChange: func(on bool) {
				if err := install.SetAutoStart(on); err != nil {
					logx.Printf("autostart: %v", err)
				}
				a.invalidate()
			}},
			ui.Divider{},
			ui.Group(a.updateSettings()),
			ui.Divider{},
			ui.SettingRow{Label: "flit " + Version, Detail: "Data in " + shortenPath(a.dataDir), Control: ui.HStack{Gap: 8, Right: true, Items: []ui.Node{
				ui.Button{ID: "set:debug", Label: "Debug", OnClick: func() { a.go_(pageDebug) }},
				ui.Button{ID: "set:log", Label: "Log", OnClick: func() { openFile(logx.Path(a.dataDir)) }},
				ui.Button{ID: "set:data", Label: "Data folder", Glyph: ui.GlyphFolder, OnClick: func() { openFolder(a.dataDir) }},
			}}},
		}},
		ui.Space(8),
	}, a.dangerSection()...)}
}

func shortenPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(strings.ToLower(p), strings.ToLower(home)) {
		return "~" + p[len(home):]
	}
	return p
}

func openFile(path string) {
	if _, err := os.Stat(path); err != nil {
		openFolder(filepath.Dir(path))
		return
	}
	_ = exec.Command("explorer.exe", path).Start() // opens with the default app
}
