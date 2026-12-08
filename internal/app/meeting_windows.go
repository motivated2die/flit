package app

import (
	"strings"
	"sync"
	"time"

	"github.com/motivated2die/flit/internal/calendar"
	"github.com/motivated2die/flit/internal/capture"
	"github.com/motivated2die/flit/internal/detect"
	"github.com/motivated2die/flit/internal/logx"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/ui"
)

// recording is the meeting being recorded.
type recording struct {
	sess     *session.Session
	r        *capture.Recording
	micID    string            // the microphone asked for ("" = Windows' default)
	meeting  *detect.Candidate // the detected meeting, nil for a recording by hand
	provider string            // "" for a manual recording
	started  time.Time
}

// onMeeting handles detection events on the UI thread.
func (a *App) onMeeting(ev detect.Event) {
	switch ev.Kind {
	case detect.Started:
		logx.Printf("meeting started: %s (pid %d)", ev.Provider, ev.Target)
		if a.rec != nil || a.starting != nil || a.dismissed[ev.Provider] {
			return
		}
		c := ev.Candidate
		a.clearJoinPrompt()
		a.detected = &c
		if a.cfg.AutoRecord {
			a.startCountdown()
		}
		a.showPrompt(c)
	case detect.Ended:
		logx.Printf("meeting ended: %s", ev.Provider)
		delete(a.dismissed, ev.Provider)
		if a.detected != nil && a.detected.Provider == ev.Provider {
			a.detected = nil
			a.stopCountdown()
			if a.notch != nil && a.notch.View().Mode == ui.NotchPrompt {
				a.syncNotch()
			}
		}
		if a.rec != nil && a.rec.provider == ev.Provider {
			a.stopRecording()
		}
		if p := a.starting; p != nil && p.c != nil && p.c.Provider == ev.Provider {
			a.abandonStart("the meeting ended") // nothing of it was recorded yet
		}
	}
	a.refresh()
}

// autoRecordAfter is the countdown before a detected meeting is recorded.
const autoRecordAfter = 5 * time.Second

// startCountdown records the detected meeting after autoRecordAfter unless
// it is cancelled (dismissed), ends, or is recorded by hand first.
func (a *App) startCountdown() {
	a.autoToken++
	token := a.autoToken
	a.autoFrom = time.Now()
	logx.Printf("recording automatically in %v", autoRecordAfter)
	if a.tray == nil {
		return // tests
	}
	time.AfterFunc(autoRecordAfter, func() {
		a.tray.Post(func() {
			if token != a.autoToken || a.autoFrom.IsZero() || a.detected == nil || a.rec != nil {
				return
			}
			a.autoFrom = time.Time{}
			c := *a.detected
			a.startRecording(&c)
		})
	})
}

// stopCountdown cancels an automatic start.
func (a *App) stopCountdown() {
	a.autoToken++
	a.autoFrom = time.Time{}
}

// counting reports whether a detected meeting is about to be recorded.
func (a *App) counting() bool { return !a.autoFrom.IsZero() && a.detected != nil && a.rec == nil }

// pendingStart is a recording being started off the UI thread. Opening
// the audio devices and the encoders takes from tens of milliseconds to a
// second or two; the window shows the recording from the click on
// (homeActions), so its controls move once, at once, and the work done
// when the devices have opened is kept small for the frames it lands in.
type pendingStart struct {
	c         *detect.Candidate // the detected meeting, nil for a recording by hand
	onStarted func()            // after the recording started (UI thread)
	at        time.Time         // the click: the recording's clock runs from it
	title     string            // what the window calls it meanwhile
	// Set by the goroutine that opens the recording, before done closes.
	done chan struct{}
	s    *session.Session
	r    *capture.Recording
	devs *devices // the device names, when they had to be listed
	err  error
	// discarded: what it opened was stopped and deleted (UI thread).
	discarded bool
	// Shared with the goroutine: its folder once made, and whether it was
	// let go of (abandonStart): the folder is then marked at once, by
	// whichever of the two comes second, and the goroutine stops early.
	mu        sync.Mutex
	dir       string
	abandoned bool
}

// letGo reports whether p was let go of, noting dir as its folder first.
func (p *pendingStart) letGo(dir string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if dir != "" {
		p.dir = dir
	}
	return p.abandoned
}

// recordAudio opens the recording's two tracks and starts capturing them
// (tests replace it).
var recordAudio = capture.Record

// recordingShown reports whether the window shows a recording: one that
// runs, or one being started (shown the same, from the click on), and
// since when.
func (a *App) recordingShown() (since time.Time, ok bool) {
	switch {
	case a.rec != nil:
		return a.rec.started, true
	case a.starting != nil:
		return a.starting.at, true
	}
	return time.Time{}, false
}

// startRecording records the detected meeting c, or everything the PC
// plays when c is nil.
func (a *App) startRecording(c *detect.Candidate) { a.beginRecording(c, nil) }

// beginRecording starts recording, calling onStarted once it runs. Only
// what is quick happens here; the session folder, the devices and
// encoders, the calendar match, the device names and saving happen on a
// goroutine, and startedRecording swaps the result in on the UI thread.
// Until then a.starting holds it, shown as recording; it can be let go
// of before it started (abandonStart).
func (a *App) beginRecording(c *detect.Candidate, onStarted func()) {
	if a.rec != nil || a.starting != nil {
		return
	}
	a.stopCountdown()
	a.clearJoinPrompt()
	a.lastReady = nil
	a.yieldSummary()
	meta := session.Meta{Language: a.cfg.Language, Model: a.cfg.Model}
	them := capture.Source{Kind: capture.Loopback, DeviceID: a.cfg.OutputID, DeviceName: a.cfg.OutputName}
	windowTitle := ""
	if c != nil {
		meta.Provider = c.Provider
		meta.Title = meetingTitle(*c)
		them = capture.Source{Kind: capture.Process, PID: c.Target}
		windowTitle = c.Title
	}
	mic := a.micSource(c)
	dataDir := a.dataDir
	// What the goroutine needs of the app's state, copied here.
	haveCal := a.cal != nil
	meetings := append([]calendar.Meeting(nil), a.meetings()...)
	names := a.devs.names
	p := &pendingStart{c: c, onStarted: onStarted, at: time.Now(), title: meta.Title, done: make(chan struct{})}
	open := func() {
		defer close(p.done)
		s, err := session.Create(dataDir, meta)
		if err != nil {
			p.err = err
			return
		}
		p.s = s
		if p.letGo(s.Dir) { // let go of already: no devices, hidden at once
			_ = session.MarkDiscarded(s.Dir)
			return
		}
		meFile, themFile := session.RecordFileNames() // probes the encoder the first time
		r, err := recordAudio(s.Dir, meFile, themFile, mic, them,
			func(ev capture.Event) {
				if ev.Err != nil {
					logx.Printf("capture %s: %v", ev.Source, ev.Err)
				} else {
					logx.Printf("capture %s: recording from %s", ev.Source, ev.Device)
				}
			})
		if err != nil {
			p.err = err
			return
		}
		p.r = r
		if p.letGo("") { // let go of meanwhile: nothing more to do, it goes
			return
		}
		if haveCal {
			matchMeetingIn(s, meetings, time.Time{}, windowTitle)
		}
		s.Meta.ThemSource = "process"
		if r.ThemSource.Kind == capture.Loopback {
			s.Meta.ThemSource = "loopback"
		}
		if names == nil { // device names for the panel, the window and the session
			d := listDevices()
			p.devs, names = &d, d.names
		}
		deviceName := func(id string) string {
			if n := names[id]; n != "" {
				return n
			}
			return "Windows' default"
		}
		now := time.Now()
		s.Meta.Devices = append(s.Meta.Devices, session.DeviceUse{Track: "me", Device: deviceName(mic.DeviceID), From: now})
		if r.ThemSource.Kind == capture.Loopback {
			s.Meta.Devices = append(s.Meta.Devices, session.DeviceUse{Track: "them", Device: deviceName(r.ThemSource.DeviceID), From: now})
		}
		_ = s.Save()
	}
	a.starting = p
	a.failed = nil                     // the last attempt's error goes with a new one
	a.voiceSmooth = ui.MeterSmoother{} // the meter shows from the click, at rest
	post := a.postLater()
	if post == nil { // no message loop (tests): at once
		open()
		a.startedRecording(p)
		return
	}
	logx.Printf("starting a recording")
	a.invalidate()
	go func() {
		open()
		post(func() { a.startedRecording(p) })
	}()
}

// startedRecording swaps a started recording in on the UI thread, or
// says why it failed, or cleans up one let go of meanwhile. It does little:
// it usually lands while the recording's controls still move.
func (a *App) startedRecording(p *pendingStart) {
	<-p.done
	if a.starting != p { // let go of while it started: discarded, stopped, the meeting ended, quitting
		a.discardStart(p)
		return
	}
	a.starting = nil
	if p.err != nil {
		a.discardStart(p)
		if a.confirm == "home:cancel" {
			a.confirm = ""
		}
		a.fail("Couldn't start recording", p.err)
		return
	}
	s, r, c := p.s, p.r, p.c
	if p.devs != nil && a.devs.names == nil {
		a.devs = *p.devs
	}
	a.rec = &recording{sess: s, r: r, started: p.at, micID: r.MeSource.DeviceID, meeting: c} // its clock goes on from the click
	if c != nil {
		a.rec.provider = c.Provider
	}
	a.startLive(s)
	a.detected = nil
	a.failed = nil
	logx.Printf("recording %s (%s)", s.Meta.ID, s.Meta.ThemSource)
	a.reloadSessionsSoon()
	a.showRecording()
	a.refresh()
	if p.onStarted != nil {
		p.onStarted()
	}
}

// abandonStart lets go of a recording still being started (why: for the
// log): the window goes back at once, and what the start opens is stopped
// and deleted as soon as it is open (startedRecording). Nothing of it was
// recorded yet, so stopping it to transcribe lets go of it too.
func (a *App) abandonStart(why string) {
	p := a.starting
	if p == nil {
		return
	}
	a.starting = nil
	if a.confirm == "home:cancel" {
		a.confirm = ""
	}
	p.mu.Lock()
	p.abandoned = true
	dir := p.dir
	p.mu.Unlock()
	if dir != "" { // its folder is made already: hidden from every list at once
		if err := session.MarkDiscarded(dir); err != nil {
			logx.Printf("marking a let-go recording discarded: %v", err)
		}
		a.markGone(dir)
	}
	logx.Printf("recording let go of before it started (%s)", why)
	select {
	case <-p.done:
		a.discardStart(p) // already open; its startedRecording finds it discarded
	default:
	}
	a.refresh()
}

// discardStart stops what starting p opened and deletes its folder, once.
func (a *App) discardStart(p *pendingStart) {
	if p.discarded {
		return
	}
	p.discarded = true
	if p.r != nil {
		if err := p.r.Stop(); err != nil {
			logx.Printf("stopping a discarded recording: %v", err)
		}
	}
	if p.s != nil {
		a.removeSession(p.s) // also takes it out of the list if a reload listed it meanwhile
		a.invalidate()
	}
}

// stopRecording ends the recording and queues it for transcription.
func (a *App) stopRecording() {
	if a.rec == nil {
		a.abandonStart("stopped before it started")
		return
	}
	a.finishRecording(true)
}

// How a recording ends (endRecording).
type endMode int

const (
	endTranscribe endMode = iota // queued for transcription
	endKeep                      // kept as recorded (quitting: transcribed at the next start)
	endDiscard                   // thrown away
)

// finishRecording ends the recording: at once in the window, while its
// files are closed off the UI thread (closing the encoders took about
// 100 ms, as the controls moved). transcribe queues it for transcription.
func (a *App) finishRecording(transcribe bool) {
	mode := endKeep
	if transcribe {
		mode = endTranscribe
	}
	a.endRecording(mode, false)
}

// endRecording is finishRecording; wait closes the files before returning
// (quitting). A discarded recording is marked at once, so nothing lists it
// again, and goes from the window at once; its folder is deleted once its
// files are closed and the live transcription let go of it, without a
// calendar match, a save or a reload of the list meanwhile (each opens its
// files: a deletion then failed with them open, and the recording came
// back as a meeting).
func (a *App) endRecording(mode endMode, wait bool) {
	rec := a.rec
	if rec == nil {
		return
	}
	a.rec = nil
	a.saveAllNotes() // what was typed during the meeting
	s := rec.sess
	discard := mode == endDiscard
	if discard {
		if err := session.MarkDiscarded(s.Dir); err != nil {
			logx.Printf("marking %s discarded: %v", s.Meta.ID, err)
		}
		a.markGone(s.Dir) // out of every list from now on, even one being made
	}
	s.Meta.Ended = time.Now()
	s.Meta.State = session.Recorded
	saved := *s // what is saved off the UI thread; s stays the UI's
	closeFiles := func() bool {
		err := rec.r.Stop()
		if err != nil {
			logx.Printf("finishing %s: %v", saved.Meta.ID, err)
		}
		logx.Printf("recorded %s: %.0f s", saved.Meta.ID, saved.Meta.Ended.Sub(saved.Meta.Started).Seconds())
		if discard {
			return false
		}
		_ = saved.Save()
		return micSilent(rec)
	}
	closed := func(silent bool) { // on the UI thread
		if discard {
			a.afterLive(func() { // its files are closed, live transcription let go of them
				a.removeSession(s)
				a.invalidate()
			})
			a.syncNotch()
			a.refresh()
			return
		}
		if silent {
			a.showMessage("Your microphone was silent", "Check the Audio page in flit", true)
		}
		windowTitle := ""
		if rec.meeting != nil {
			windowTitle = rec.meeting.Title
		}
		a.matchMeeting(s, s.Meta.Ended, windowTitle) // with the real length now
		a.reloadSessionsSoon()
		if mode == endTranscribe {
			// The transcription goes on from what was transcribed live, once
			// that has stopped. A downloaded update waited for the recording:
			// it starts now, and the new version transcribes the recording
			// (session.Recover).
			a.afterLive(func() {
				a.jobs.add(s)
				a.startUpdate()
			})
		} else {
			a.afterLive(func() {})
			a.syncNotch()
		}
		a.refresh()
	}
	if mode == endTranscribe {
		a.showWorking(true) // the notch says it at once
	}
	post := a.postLater()
	if wait || post == nil {
		closed(closeFiles())
		return
	}
	a.refresh()
	a.stops.Add(1) // quitting waits for the files to be closed
	go func() {
		silent := closeFiles()
		a.stops.Done()
		post(func() { closed(silent) })
	}()
}

// switchMic moves a running recording to the microphone now chosen.
func (a *App) switchMic() {
	if a.rec == nil {
		return
	}
	src := a.micSource(a.rec.meeting)
	if src.DeviceID == a.rec.r.MeSource.DeviceID {
		return
	}
	if err := a.rec.r.SwitchMic(src); err != nil {
		logx.Printf("switching the microphone: %v", err)
		a.showMessage("Couldn't switch the microphone", err.Error(), true)
		return
	}
	a.rec.micID = src.DeviceID
	a.peak, a.voiceSmooth = [2]float32{}, ui.MeterSmoother{}
	a.noteDevice("me", src.DeviceID)
	logx.Printf("recording %s: microphone switched", a.rec.sess.Meta.ID)
}

// switchOutput moves a recording of the whole output to the output now
// chosen (a meeting app's own audio doesn't depend on it).
func (a *App) switchOutput() {
	if a.rec == nil || a.rec.r.ThemSource.Kind != capture.Loopback {
		return
	}
	src := capture.Source{Kind: capture.Loopback, DeviceID: a.cfg.OutputID, DeviceName: a.cfg.OutputName}
	if src.DeviceID == a.rec.r.ThemSource.DeviceID {
		return
	}
	if err := a.rec.r.SwitchThem(src); err != nil {
		logx.Printf("switching the output: %v", err)
		a.showMessage("Couldn't switch the output", err.Error(), true)
		return
	}
	a.noteDevice("them", src.DeviceID)
}

// noteDevice records in the session which device a track records from now.
func (a *App) noteDevice(track, id string) {
	if a.rec == nil {
		return
	}
	name := a.devs.names[id]
	if name == "" {
		name = "Windows' default"
	}
	s := a.rec.sess
	s.Meta.Devices = append(s.Meta.Devices, session.DeviceUse{Track: track, Device: name, From: time.Now()})
	_ = s.Save()
}

func (a *App) fail(what string, err error) {
	logx.Printf("%s: %v", what, err)
	a.failed = err
	a.showMessage(what, err.Error(), true)
	a.refresh()
}

// meetingTitle is a short name for the session: the browser tab's title
// without the browser's name, else the app's name.
func meetingTitle(c detect.Candidate) string {
	name := providerName(c.Provider) + " meeting"
	t := c.Title
	for _, suffix := range []string{" - Google Chrome", " - Microsoft Edge", " — Mozilla Firefox", " - Brave", " - Opera", " - Vivaldi"} {
		t = strings.TrimSuffix(t, suffix)
	}
	t = strings.TrimSpace(t)
	if t == "" || len([]rune(t)) > 80 {
		return name
	}
	return t
}
