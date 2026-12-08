package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/motivated2die/flit/internal/install"
	"github.com/motivated2die/flit/internal/logx"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/speakerid"
	"github.com/motivated2die/flit/internal/sysinfo"
	"github.com/motivated2die/flit/internal/ui"
)

// Cleaning up after flit: the Settings page's danger section frees space
// (old audio, all audio, all recordings, known people/voiceprints, the
// downloaded models) and uninstalls flit. Each action asks for a second click
// first.

// oldAudioAge is when a transcribed recording's audio counts as old.
const oldAudioAge = 30 * 24 * time.Hour

// usage is what the cleanup actions would remove, counted when the
// Settings page opens and after each cleanup (not on every repaint).
type usage struct {
	oldAudio, allAudio, recordings, models           int64
	oldAudioN, allAudioN, recordingsN, peopleN, fpsN int
}

func (a *App) countUsage() {
	a.usage = a.usageCount()()
	a.usageKnown = true
}

// countUsageSoon counts usage off the UI thread (opening Settings walked
// every file of every recording before the page could show) and repaints
// when it is done; the page shows the last count meanwhile. The first count,
// or one without a tray to post back through (tests), is done at once.
func (a *App) countUsageSoon() {
	post := a.postLater()
	if post == nil || !a.usageKnown {
		a.countUsage()
		return
	}
	if a.usageBusy {
		a.usageAgain = true
		return
	}
	a.usageBusy = true
	count := a.usageCount()
	go func() {
		u := count()
		post(func() {
			a.usageBusy = false
			a.usage = u
			if a.usageAgain {
				a.usageAgain = false
				a.countUsageSoon()
			}
			a.invalidate()
		})
	}()
}

// usageCount takes what counting usage needs from the app's state (on the
// UI thread) and returns the counting itself, which only reads the disk.
func (a *App) usageCount() func() usage {
	type rec struct {
		s       *session.Session // only its Dir is read
		ready   bool
		started time.Time
	}
	var recs []rec
	for _, s := range a.sessions {
		if !a.busyWith(s) {
			recs = append(recs, rec{s, s.Meta.State == session.Ready, s.Meta.Started})
		}
	}
	var u usage
	for _, p := range a.peopleLib().People {
		u.peopleN++
		u.fpsN += len(p.Fingerprints)
	}
	models, runtimes := modelsDir(a.dataDir), speakerid.RuntimeRoot(a.dataDir)
	now := time.Now()
	return func() usage {
		for _, r := range recs {
			u.recordings += dirSize(r.s.Dir)
			u.recordingsN++
			audio := audioSize(r.s)
			if audio == 0 || !r.ready {
				continue
			}
			u.allAudio += audio
			u.allAudioN++
			if now.Sub(r.started) > oldAudioAge {
				u.oldAudio += audio
				u.oldAudioN++
			}
		}
		u.models = dirSize(models) + dirSize(runtimes)
		return u
	}
}

func audioSize(s *session.Session) int64 {
	var n int64
	for _, f := range s.AudioFiles() {
		if st, err := os.Stat(s.Path(f)); err == nil {
			n += st.Size()
		}
	}
	return n
}

// busyWith reports whether s is being recorded, transcribed or analysed.
func (a *App) busyWith(s *session.Session) bool {
	return (a.rec != nil && a.rec.sess.Dir == s.Dir) || (a.working != nil && a.working.Dir == s.Dir) || (a.finding != nil && a.finding.Dir == s.Dir)
}

// deleteAudioWhere removes the audio of transcribed recordings that match.
func (a *App) deleteAudioWhere(match func(*session.Session) bool) {
	n := 0
	for _, s := range a.sessions {
		if a.busyWith(s) || s.Meta.State != session.Ready || !match(s) || !a.hasAudio(s) {
			continue
		}
		a.stopPlayer(s)
		for _, f := range s.AudioFiles() {
			if err := os.Remove(s.Path(f)); err != nil && !os.IsNotExist(err) {
				logx.Printf("deleting %s of %s: %v", f, s.Meta.ID, err)
			}
		}
		n++
	}
	logx.Printf("deleted the audio of %d recordings", n)
	a.afterCleanup()
}

// deleteAllRecordings removes every recording not in use.
func (a *App) deleteAllRecordings() {
	n := 0
	for _, s := range a.sessions {
		if a.busyWith(s) {
			continue
		}
		if a.removeSession(s) {
			n++
		}
	}
	a.lastReady = nil
	if a.notch != nil && a.notch.View().Mode == ui.NotchReady {
		a.syncNotch()
	}
	logx.Printf("deleted %d recordings", n)
	a.afterCleanup()
}

// deleteModels removes the downloaded models (they download again when
// needed), after stopping an idle engine that holds them open.
func (a *App) deleteModels() {
	if a.working != nil || a.finding != nil {
		return
	}
	if a.jobs != nil {
		a.jobs.releaseEngine()
	}
	if err := os.RemoveAll(modelsDir(a.dataDir)); err != nil {
		logx.Printf("deleting the models: %v", err)
	} else {
		logx.Printf("deleted the downloaded models")
	}
	if err := os.RemoveAll(speakerid.RuntimeRoot(a.dataDir)); err != nil {
		logx.Printf("deleting the voice runtime: %v", err)
	}
	a.afterCleanup()
}

func (a *App) afterCleanup() {
	a.reloadSessions()
	a.countUsage()
	a.invalidate()
}

// uninstall starts the installed flit's uninstaller with the choice made
// in the popover; it quits this flit, then removes the program (and,
// according to mode, personal data or the whole data folder).
func (a *App) uninstall(mode uninstallMode) {
	args := []string{install.UninstallFlag, uninstallConfirmed}
	switch mode {
	case uninstallPersonalOnly:
		args = append(args, uninstallPersonal)
	case uninstallAll:
		args = append(args, uninstallWipe)
	}
	cmd := exec.Command(install.Exe(), args...)
	cmd.Dir = os.TempDir() // not in a folder it is about to delete
	if err := cmd.Start(); err != nil {
		logx.Printf("starting the uninstaller: %v", err)
		return
	}
	a.uninstallAsk = false
	a.invalidate()
}

// askUninstall opens the uninstall popover, keeping the data by default.
func (a *App) askUninstall() {
	a.uninstallAsk, a.uninstallMode = true, uninstallKeep
	a.dataSize = dirSize(a.dataDir)
	a.modelsSize = dirSize(modelsDir(a.dataDir)) +
		dirSize(filepath.Join(a.dataDir, "llm")) +
		dirSize(speakerid.RuntimeRoot(a.dataDir)) +
		dirSize(filepath.Join(a.dataDir, "engine"))
	a.invalidate()
}

// closePopover closes any active modal/dropdown popover (Cancel, Esc, backdrop).
func (a *App) closePopover() {
	if a.uninstallAsk || a.copyMenuOpen || a.notesCopyMenuOpen || a.rotateModal {
		a.uninstallAsk = false
		a.copyMenuOpen = false
		a.notesCopyMenuOpen = false
		if a.rotateModal {
			a.closeRotateModal()
			return
		}
		a.invalidate()
	}
}

// uninstallPopover asks what happens to flit's data when it goes: kept
// (the default, as from Windows' Installed apps), personal data deleted while
// keeping downloaded models/runtimes, or everything deleted.
func (a *App) uninstallPopover() ui.Node {
	totalSize := sysinfo.Bytes(uint64(a.dataSize))
	modelsSize := sysinfo.Bytes(uint64(a.modelsSize))
	personalSize := sysinfo.Bytes(uint64(max(0, a.dataSize-a.modelsSize)))
	mode := a.uninstallMode
	choose := func(m uninstallMode) func() { return func() { a.uninstallMode = m; a.invalidate() } }
	note := "They stay in " + shortenPath(a.dataDir) + ", with the downloaded speech models; installing flit again picks them up."
	action := ui.Button{ID: "uninstall:go", Label: "Uninstall", Primary: true, OnClick: func() { a.uninstall(uninstallKeep) }}
	switch mode {
	case uninstallPersonalOnly:
		note = "Personal data and encryption keys go and can't be brought back. Downloaded models and runtimes stay in " + shortenPath(a.dataDir) + " so reinstalling starts fresh without re-downloading."
		action = ui.Button{ID: "uninstall:go", Label: "Uninstall and delete", Glyph: ui.GlyphDelete, Danger: true, OnClick: func() { a.uninstall(uninstallPersonalOnly) }}
	case uninstallAll:
		note = "Everything flit stored goes, and can't be brought back."
		action = ui.Button{ID: "uninstall:go", Label: "Uninstall and delete", Glyph: ui.GlyphDelete, Danger: true, OnClick: func() { a.uninstall(uninstallAll) }}
	}
	return ui.VStack{Gap: 10, Items: []ui.Node{
		ui.Label{Text: "Uninstall flit", Large: true},
		ui.Para{Text: "This removes the app, its Start Menu entry, its entry in Installed apps and autostart. What should happen to what flit stored?", Muted: true},
		ui.Space(2),
		ui.ChoiceRow{ID: "uninstall:keep", Title: "Keep my recordings", Detail: "Recordings, transcripts and settings stay (" + totalSize + ")", Selected: mode == uninstallKeep, Level: -1, OnClick: choose(uninstallKeep)},
		ui.ChoiceRow{ID: "uninstall:personal", Title: "Delete personal data, keep models", Detail: "Deletes recordings, transcripts, notes, vault key and settings (" + personalSize + "); keeps models and runtimes (" + modelsSize + ")", Selected: mode == uninstallPersonalOnly, Level: -1, OnClick: choose(uninstallPersonalOnly)},
		ui.ChoiceRow{ID: "uninstall:wipe", Title: "Delete everything", Detail: "Recordings, transcripts, models, runtimes and settings (" + totalSize + ")", Selected: mode == uninstallAll, Level: -1, OnClick: choose(uninstallAll)},
		ui.Para{Text: note, Muted: true, Small: true},
		ui.Space(4),
		ui.HStack{Gap: 8, Right: true, Items: []ui.Node{
			ui.Button{ID: "uninstall:cancel", Label: "Cancel", OnClick: a.closePopover},
			action,
		}},
	}}
}

// dangerSection is the end of the Settings page.
func (a *App) dangerSection() []ui.Node {
	u := a.usage
	none := func(n int) bool { return n == 0 }
	row := func(id, label, detail, button string, empty bool, act func()) ui.Node {
		var control ui.Node = ui.Label{Text: "Nothing to delete", Muted: true, Right: true}
		if !empty {
			control = a.confirmButton(id, button, false, act)
		}
		return ui.SettingRow{Label: label, Detail: detail, Control: control}
	}
	rows := []ui.Node{
		row("clean:old", "Audio older than 30 days",
			fmt.Sprintf("%s of %s; the transcripts stay", sysinfo.Bytes(uint64(u.oldAudio)), plural(u.oldAudioN, "transcribed recording")),
			"Delete", none(u.oldAudioN), func() {
				cutoff := time.Now().Add(-oldAudioAge)
				a.deleteAudioWhere(func(s *session.Session) bool { return s.Meta.Started.Before(cutoff) })
			}),
		ui.Divider{},
		row("clean:audio", "All audio of transcribed recordings",
			fmt.Sprintf("%s of %s; the transcripts stay, but can't be listened to or redone", sysinfo.Bytes(uint64(u.allAudio)), plural(u.allAudioN, "recording")),
			"Delete", none(u.allAudioN), func() { a.deleteAudioWhere(func(*session.Session) bool { return true }) }),
		ui.Divider{},
		row("clean:all", "All recordings and transcripts",
			fmt.Sprintf("%s in %s", sysinfo.Bytes(uint64(u.recordings)), plural(u.recordingsN, "recording")),
			"Delete all", none(u.recordingsN), a.deleteAllRecordings),
		ui.Divider{},
		row("clean:people", "Known people and voiceprints",
			fmt.Sprintf("%s with %s", plural(u.peopleN, "person"), plural(u.fpsN, "voiceprint")),
			"Delete all", none(u.peopleN), a.deleteAllPeople),
		ui.Divider{},
		row("clean:models", "Downloaded speech models",
			sysinfo.Bytes(uint64(u.models))+"; downloaded again for the next transcription",
			"Delete", u.models == 0 || a.working != nil || a.finding != nil || a.matching, a.deleteModels),
	}
	if install.IsInstalledCopy() {
		rows = append(rows, ui.Divider{}, ui.SettingRow{
			Label:   "Uninstall flit",
			Detail:  "Removes the app, its shortcut and autostart; asks whether your recordings stay",
			Control: ui.Button{ID: "clean:uninstall", Label: "Uninstall…", OnClick: a.askUninstall},
		})
	}
	return []ui.Node{ui.Caption("Free up space and uninstall"), ui.Card{Gap: 2, Items: rows}}
}

// removeSession deletes a recording's folder (only ever one inside the
// sessions folder); true if it's gone.
func (a *App) removeSession(s *session.Session) bool {
	root := session.Root(a.dataDir)
	rel, err := filepath.Rel(root, s.Dir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || strings.ContainsAny(rel, `\/`) {
		logx.Printf("not deleting %s: not a session folder", s.Dir)
		return false
	}
	a.stopPlayer(s)
	a.dropNotes(s.Meta.ID)
	// Marked first: nothing lists it again even if a file in it is still
	// held open (a background listing, the search indexer, a virus
	// scanner), when Windows refuses to delete it; then it is removed in
	// the background, and what is left at quitting at the next start.
	if err := session.DeleteDir(s.Dir); err != nil {
		if !session.IsDiscarded(s.Dir) {
			logx.Printf("deleting %s: %v", s.Meta.ID, err)
			return false
		}
		logx.Printf("deleting %s: %v; hidden, removed once let go of", s.Meta.ID, err)
		id, dir := s.Meta.ID, s.Dir
		go func() {
			if err := session.RemoveDir(dir); err != nil {
				logx.Printf("deleting %s: %v; removed at the next start", id, err)
			}
		}()
	}
	a.markGone(s.Dir)
	if a.peopleLib().UnlinkSession(s.Meta.ID) > 0 {
		a.savePeople()
	}
	logx.Printf("deleted %s", s.Meta.ID)
	if a.lastReady != nil && a.lastReady.Dir == s.Dir {
		a.lastReady = nil
		if a.notch != nil && a.notch.View().Mode == ui.NotchReady {
			a.syncNotch()
		}
	}
	a.forget(s)
	return true
}
