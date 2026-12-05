package app

import (
	"os"
	"strings"
	"time"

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
// the audio devices and the encoders takes a second or two; the window
// shows the recording's controls at once meanwhile (homeActions), so the
// trash can discard it before it has even started.
type pendingStart struct {
	c         *detect.Candidate // the detected meeting, nil for a recording by hand
	onStarted func()            // after the recording started (UI thread)
	// Set by the goroutine that opens the recording, before done closes.
	done chan struct{}
	s    *session.Session
	r    *capture.Recording
	err  error
	// discarded: what it opened was stopped and deleted (UI thread).
	discarded bool
}

// recordAudio opens the recording's two tracks and starts capturing them
// (tests replace it).
var recordAudio = capture.Record

// startRecording records the detected meeting c, or everything the PC
// plays when c is nil.
func (a *App) startRecording(c *detect.Candidate) { a.beginRecording(c, nil) }

// beginRecording starts recording, calling onStarted once it runs. What
// is quick happens here; creating the session folder and opening the
// devices happen on a goroutine, and startedRecording finishes on the UI
// thread. Until then a.starting holds it: the controls show at once, and
// the recording can be discarded (abandonStart) before it started.
func (a *App) beginRecording(c *detect.Candidate, onStarted func()) {
	if a.rec != nil || a.starting != nil {
		return
	}
	a.stopCountdown()
	a.clearJoinPrompt()
	a.yieldSummary()
	meta := session.Meta{Language: a.cfg.Language, Model: a.cfg.Model}
	them := capture.Source{Kind: capture.Loopback, DeviceID: a.cfg.OutputID, DeviceName: a.cfg.OutputName}
	if c != nil {
		meta.Provider = c.Provider
		meta.Title = meetingTitle(*c)
		them = capture.Source{Kind: capture.Process, PID: c.Target}
	}
	mic := a.micSource(c)
	meFile, themFile := session.RecordFileNames()
	dataDir := a.dataDir
	p := &pendingStart{c: c, onStarted: onStarted, done: make(chan struct{})}
	open := func() {
		defer close(p.done)
		s, err := session.Create(dataDir, meta)
		if err != nil {
			p.err = err
			return
		}
		p.s = s
		p.r, p.err = recordAudio(s.Dir, meFile, themFile, mic, them,
			func(ev capture.Event) {
				if ev.Err != nil {
					logx.Printf("capture %s: %v", ev.Source, ev.Err)
				} else {
					logx.Printf("capture %s: recording from %s", ev.Source, ev.Device)
				}
			})
	}
	a.starting = p
	a.failed = nil // the last attempt's error goes with a new one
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

// startedRecording finishes starting p on the UI thread: the recording
// runs from now, or it failed, or it was discarded meanwhile.
func (a *App) startedRecording(p *pendingStart) {
	<-p.done
	if a.starting != p { // discarded while it started: cancelled, the meeting ended, quitting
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
	windowTitle := ""
	if c != nil {
		windowTitle = c.Title
	}
	a.matchMeeting(s, time.Time{}, windowTitle)
	s.Meta.ThemSource = "process"
	if r.ThemSource.Kind == capture.Loopback {
		s.Meta.ThemSource = "loopback"
	}
	_ = s.Save()
	a.rec = &recording{sess: s, r: r, started: time.Now(), micID: r.MeSource.DeviceID, meeting: c}
	a.startLive(s)
	if a.devs.names == nil {
		a.loadDevices() // device names for the panel and the window
	}
	if c != nil {
		a.rec.provider = c.Provider
	}
	a.detected = nil
	a.failed = nil
	logx.Printf("recording %s (%s)", s.Meta.ID, s.Meta.ThemSource)
	a.voiceSmooth = ui.MeterSmoother{}
	a.reloadSessions()
	a.noteDevice("me", r.MeSource.DeviceID)
	if r.ThemSource.Kind == capture.Loopback {
		a.noteDevice("them", r.ThemSource.DeviceID)
	}
	a.showRecording()
	a.refresh()
	if p.onStarted != nil {
		p.onStarted()
	}
}

// abandonStart lets go of a recording still being started (why: for the
// log): the window goes back at once, and what the start opens is stopped
// and deleted as soon as it is open (startedRecording).
func (a *App) abandonStart(why string) {
	p := a.starting
	if p == nil {
		return
	}
	a.starting = nil
	if a.confirm == "home:cancel" {
		a.confirm = ""
	}
	logx.Printf("recording discarded before it started (%s)", why)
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
	if p.s == nil {
		return
	}
	listed := a.sessionByID(p.s.Meta.ID) != nil // a reload may have listed it meanwhile
	if err := os.RemoveAll(p.s.Dir); err != nil {
		logx.Printf("deleting a discarded recording: %v", err)
	}
	if listed {
		a.reloadSessions()
	}
}

// stopRecording ends the recording and queues it for transcription.
func (a *App) stopRecording() { a.finishRecording(true) }

func (a *App) finishRecording(transcribe bool) {
	rec := a.rec
	if rec == nil {
		return
	}
	a.rec = nil
	a.saveAllNotes() // what was typed during the meeting
	err := rec.r.Stop()
	a.checkLevels(rec)
	s := rec.sess
	s.Meta.Ended = time.Now()
	s.Meta.State = session.Recorded
	if err != nil {
		logx.Printf("finishing %s: %v", s.Meta.ID, err)
	}
	_ = s.Save()
	logx.Printf("recorded %s: %.0f s", s.Meta.ID, s.Meta.Ended.Sub(s.Meta.Started).Seconds())
	windowTitle := ""
	if rec.meeting != nil {
		windowTitle = rec.meeting.Title
	}
	a.matchMeeting(s, s.Meta.Ended, windowTitle) // with the real length now
	a.reloadSessions()
	if transcribe {
		a.showWorking(true)
		// The transcription goes on from what was transcribed live, once
		// that has stopped.
		// A downloaded update waited for the recording: it starts now, and
		// the new version transcribes the recording (session.Recover).
		a.afterLive(func() { a.jobs.add(s); a.startUpdate() })
	} else {
		a.afterLive(func() {})
		a.syncNotch()
	}
	a.refresh()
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
